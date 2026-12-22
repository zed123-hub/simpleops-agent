// 对话的状态和逻辑（Vue 组合式函数）。ChatView 和故障详情只负责显示，所有“发生了什么”都在这里处理。
//
// 回答在服务端后台进行，页面只是“看”它：关掉页面、断网、切到别的会话都不会让回答停下，
// 回来打开这个会话时接着看（后端先补发到目前为止的进度，再推后续的）。停止要点“停止”按钮（调停止接口）。
//
// 一次提问时，页面上的变化依次是：
//   1. 立刻显示用户的问题，并放一条“草稿”助手消息；
//   2. 收到 queued：名额满了在排队，草稿显示“排队中，前面还有 N 个”；
//   3. 收到 started：开始回答；收到 retrying：模型繁忙（例如 429 限流）或输出中断，显示“几秒后重试”；
//      等模型时显示“等待模型回应 N 秒”，收到 thinking（思考型模型开始思考）后改成“模型正在思考 N 秒”；
//      收到 thinking_done（这次想完了）把时长累加起来，答复上方留一行“思考了 N 秒”；
//   4. 收到 tool_start / tool_end：在草稿里更新“工作步骤”；
//   5. 收到 answer_delta：把文字追加到草稿正文（逐字出现）；收到 draft_reset：刚才的文字只是中间想法，清空正文；
//      收到 activity：正文里加一行小字提示（同一个 id 是更新那一行）；
//      收到 trace：运行记录多了（或改了）一个节点，交给右侧“协作”页签（features/collab/state.ts）；
//      收到 interjection：有人在回答途中又说了一句（补充、改口、回答询问卡片），作为一条用户消息插在草稿前面；
//   6. 收到 done：用最终答复和来源替换草稿（被停止的答复带“已手动停止”的说明）。
//
// 连接中途断了（没收到 done）：自动重新订阅，后端从头补发进度，草稿清空后重放一遍，不会重复也不会漏。

import { computed, onScopeDispose, ref } from 'vue'
import { askPath, getTurn, interjectTurn, listMessages, stopTurn, turnEventsPath } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { openStream, type StreamEvent } from '../../api/sse'
import type { Activity, ChatAttachment, ConversationMemory, Message, Step, TurnState } from '../../api/types'
import { t } from '../../shared/i18n'
import { collab, collabLoaded, setCollabConversation, traceAdd, traceDetach, traceDone, traceNewTurn, traceReset } from '../collab/state'

/** 一次“看回答”的结果 */
type WatchResult =
  | { kind: 'done' } // 收到了 done，草稿就是最终答复
  | { kind: 'gone' } // 回答在断开的这段时间里结束了（或在别的实例上结束了），要重新载入消息
  | { kind: 'detached' } // 页面切到了别的会话，不用再管
  | { kind: 'rejected'; error: ApiError } // 提问被拒绝（例如会话正在回答上一个问题）

/** 打开一个事件流：onEvent 逐条收到事件，流结束时返回；signal 取消时断开 */
type Opener = (onEvent: (e: StreamEvent) => void, signal: AbortSignal) => Promise<void>

/** “接着写”按钮发出去的那句话：答复写到模型的输出长度上限、后面没写完，让它从断掉的地方接着写 */
export function goOnQuestion(): string {
  return t('接着写：从上一条答复断掉的地方往下写，已经写过的不要重复，也不用重新查。')
}

export function useChat() {
  const messages = ref<Message[]>([])
  /** 记忆摘要：较早的消息已经并进摘要（原消息照常显示，页面在分隔处画一条线） */
  const memory = ref<ConversationMemory | null>(null)
  /** 进行中的回答（谁问的、能不能停）；没有时为 null */
  const turn = ref<TurnState | null>(null)
  /** 这个会话有进行中的回答（自己问的、或者故障会话里别人问的、自动调查的） */
  const sending = ref(false)
  /** 已经点了停止，等后端保存好“已停止”的答复 */
  const stopping = ref(false)
  const error = ref('')
  /** 当前用户能不能停止进行中的回答 */
  const canStop = computed(() => sending.value && !!turn.value?.can_stop)
  /** 有新内容（文字、步骤、小字提示、询问卡片）就变一次，页面据此滚到最新的地方 */
  const progress = computed(() => messages.value.map((m) => m.content.length + (m.steps?.length ?? 0) + (m.activities?.length ?? 0)).join())

  let conversation = 0 // 正在看的会话；没在看时为 0
  let controller: AbortController | null = null // 当前这次“看”的连接；切换会话时断开（回答照常进行）

  /** 断开这次“看”的连接、清掉进行中的状态。后端的回答不受影响。 */
  function disconnect() {
    controller?.abort()
    controller = null
    sending.value = false
    stopping.value = false
    turn.value = null
    traceDetach(conversation)
  }

  /** 不看这个会话了（换会话、离开页面）：断开连接，右侧“协作”页签也不再跟着它。页面卸载时自动调用 */
  function detach() {
    disconnect()
    if (collab.conversationId === conversation) setCollabConversation(0)
    conversation = 0
  }
  onScopeDispose(detach)

  /** 让右侧“协作”页签知道正在看哪个会话；对已解决的子 Agent 说话开了新的一轮时，由这里接着看 */
  function shareWithCollab(conversationId: number) {
    setCollabConversation(conversationId)
    collab.follow = () => {
      if (conversation === conversationId) void load(conversationId).catch((e) => (error.value = (e as Error).message))
    }
  }

  /** 载入某个会话：历史消息、记忆摘要；有进行中的回答就接着看 */
  async function load(conversationId: number) {
    disconnect()
    conversation = conversationId
    shareWithCollab(conversationId)
    error.value = ''
    const data = await listMessages(conversationId)
    if (conversation !== conversationId) return // 载入期间切到了别的会话
    messages.value = data.messages
    memory.value = data.memory
    collabLoaded(conversationId, [...data.messages].reverse().find((m) => m.role === 'assistant')?.id ?? 0, !!data.turn)
    if (data.turn) {
      const question = messages.value[messages.value.length - 1]
      void watchTurn(conversationId, data.turn, question?.role === 'user' ? question : undefined)
    }
  }

  /**
   * 提问。onChanged 在回答开始和结束时各调用一次（用来刷新会话列表：新标题、“回答中”）。
   * attachments 是随问题发送的附件（已经上传好）。返回 false 表示提问没被接受（例如附件已失效），
   * 页面可以把输入的文字和附件放回输入框。
   */
  async function ask(
    conversationId: number,
    question: string,
    onChanged?: () => void,
    attachments: ChatAttachment[] = [],
    options: { forceKnowledge?: boolean; continue?: boolean } = {},
  ): Promise<boolean> {
    if (sending.value || (!question.trim() && !attachments.length)) return false
    conversation = conversationId
    shareWithCollab(conversationId)
    error.value = ''
    messages.value.push({
      id: Date.now(), role: 'user', content: question || t('请看附件。'), created_at: new Date().toISOString(),
      attachments: attachments.length ? attachments : undefined,
    })
    const questionMsg = messages.value[messages.value.length - 1]
    // force_knowledge：答复下面点了“查知识库再答”，第一步必须检索知识库；
    // continue：到上限停下的答复下面点了“接着查”，接着上一轮存下的进度查，查过的不重查
    const body = {
      content: question, attachment_ids: attachments.map((a) => a.id),
      force_knowledge: options.forceKnowledge || undefined, continue: options.continue || undefined,
    }

    let started = false
    const post: Opener = (onEvent, signal) =>
      openStream(askPath(conversationId), { body, signal }, (e) => {
        if (!started) {
          started = true
          traceNewTurn(conversationId)
          onChanged?.()
        }
        onEvent(e)
      })
    // 自己问的，自己能停。
    const mine: TurnState = { id: 0, status: 'running', asked_by: '', started_at: questionMsg.created_at, live: true, can_stop: true }
    const result = await watchTurn(conversationId, mine, questionMsg, post)
    onChanged?.()
    return result !== 'rejected'
  }

  /**
   * 看一个进行中的回答，直到它结束或页面切走。first 是第一次订阅用的连接（提问时就是提问请求本身），
   * 之后断线重连都用“重新订阅”接口。
   */
  async function watchTurn(conversationId: number, state: TurnState | null, question?: Message, first?: Opener): Promise<WatchResult['kind']> {
    const ctl = new AbortController()
    controller = ctl
    sending.value = true
    stopping.value = false
    turn.value = state
    collab.mine = !!state?.can_stop
    messages.value.push(newDraft(state))
    const draft = messages.value[messages.value.length - 1]

    const result = await follow(conversationId, draft, question, ctl.signal, first)
    if (controller !== ctl) return 'detached' // 已经切到别的会话（或重新载入了），这次的结果不用了
    controller = null
    sending.value = false
    stopping.value = false
    turn.value = null

    switch (result.kind) {
      case 'rejected': {
        // 提问没被接受：撤掉刚放上去的问题和草稿。
        messages.value = messages.value.filter((m) => m !== draft && m !== question)
        const code = result.error.data.code
        if (code === 'turn_running') {
          await load(conversationId).catch(() => {}) // 接着看正在进行的那个回答
          error.value = t('这个会话正在回答上一个问题，等它答完再问。')
        } else {
          error.value = result.error.message
        }
        break
      }
      case 'gone':
        await load(conversationId).catch((e) => (error.value = (e as Error).message))
        break
    }
    return result.kind
  }

  /** 订阅回答的进度，断线自动重连。 */
  async function follow(
    conversationId: number,
    draft: Message,
    question: Message | undefined,
    signal: AbortSignal,
    first?: Opener,
  ): Promise<WatchResult> {
    const resubscribe: Opener = (onEvent, sig) => openStream(turnEventsPath(conversationId), { signal: sig }, onEvent)
    let open: Opener = first ?? resubscribe
    let failures = 0
    while (true) {
      let fresh = true
      let finished = false
      try {
        await open((e) => {
          // 每次（重新）订阅，后端都从头补发进度：先清空草稿再重放。
          if (fresh) {
            resetDraft(draft)
            traceReset(conversationId)
            fresh = false
          }
          failures = 0
          if (e.type === 'started') {
            if (question && !question.asked_by) question.asked_by = e.data.asked_by
            if (turn.value) turn.value.status = 'running'
          }
          if (e.type === 'trace') traceAdd(conversationId, e.data)
          else if (e.type === 'interjection') addInterjection(draft, e.data)
          else if (e.type === 'done') traceDone(conversationId, e.data.message_id)
          applyEvent(draft, e)
          if (stopping.value && e.type !== 'done') draft.status_note = t('正在停止，保存停止前查到的结果……')
          if (e.type === 'done') finished = true
        }, signal)
        if (finished) return { kind: 'done' }
      } catch (err) {
        if (signal.aborted) return { kind: 'detached' }
        if (err instanceof ApiError) {
          const code = err.data.code
          if (first && open === first && fresh) return { kind: 'rejected', error: err }
          if (code === 'no_turn') return { kind: 'gone' }
          if (code === 'turn_elsewhere') {
            // 回答在另一台服务上（多实例部署）：没法订阅实时进度，定时查询，结束后重新载入。
            draft.status_note = t('这个回答在另一台服务上进行，完成后会自动显示……')
            await waitUntilFinished(conversationId, signal)
            return signal.aborted ? { kind: 'detached' } : { kind: 'gone' }
          }
          if (err.status === 401 || err.status === 403 || err.status === 404) {
            draft.error = err.message
            return { kind: 'done' }
          }
        }
      }
      if (signal.aborted) return { kind: 'detached' }
      // 没收到 done 连接就断了：网络中断、服务重启，或者页面太慢被后端断开。等一会儿重新订阅。
      failures++
      draft.status_note = t('连接断开，正在重新连接……（回答在服务端照常进行）')
      await sleep(Math.min(1000 * 2 ** (failures - 1), 10_000), signal)
      if (signal.aborted) return { kind: 'detached' }
      open = resubscribe
    }
  }

  /** 定时查询进行中的回答，直到它结束（或页面切走） */
  async function waitUntilFinished(conversationId: number, signal: AbortSignal) {
    while (!signal.aborted) {
      await sleep(3000, signal)
      if (signal.aborted) return
      try {
        const { turn: current } = await getTurn(conversationId)
        if (!current) return
        turn.value = current
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) return
      }
    }
  }

  /**
   * 停止进行中的回答。后端会中断 Agent（正在执行的命令、查询也会取消），
   * 并把停止前已经查到的证据保存成一条“已手动停止”的答复，通过 done 推回来。
   */
  async function stop() {
    if (!sending.value || stopping.value || !conversation) return
    stopping.value = true
    const draft = messages.value[messages.value.length - 1]
    if (draft?.id === -1) draft.status_note = t('正在停止，保存停止前查到的结果……')
    try {
      await stopTurn(conversation)
    } catch (e) {
      stopping.value = false
      if (draft?.id === -1) draft.status_note = undefined
      if (e instanceof ApiError && e.data.code === 'no_turn') return // 刚好答完了
      error.value = (e as Error).message
    }
  }

  /** 回答途中有人又说了一句（插话事件，或者自己刚说的）：作为一条用户消息插在草稿前面，同一条只放一次 */
  function addInterjection(draft: Message, data: { message_id: number; content: string; asked_by?: string }) {
    if (messages.value.some((m) => m.id === data.message_id)) return
    const at = messages.value.indexOf(draft)
    const msg: Message = {
      id: data.message_id, role: 'user', content: data.content, asked_by: data.asked_by, interjection: true, created_at: new Date().toISOString(),
    }
    if (at < 0) messages.value.push(msg)
    else messages.value.splice(at, 0, msg)
  }

  /**
   * 回答途中说一句（补充、改口、“先不查这个”）：主管下一次调用模型前就能看到。
   * 有询问卡片在等时，打的字也算回答了那张卡片。返回 false 表示没送到（错误写在 error 里）。
   */
  async function interject(text: string): Promise<boolean> {
    const content = text.trim()
    if (!sending.value || !content || !conversation) return false
    const conversationId = conversation
    try {
      const { message } = await interjectTurn(conversationId, content)
      const draft = messages.value[messages.value.length - 1]
      if (conversation === conversationId && draft?.id === -1) {
        addInterjection(draft, { message_id: message.id, content: message.content, asked_by: message.asked_by })
      }
      return true
    } catch (e) {
      if (e instanceof ApiError && e.data.code === 'no_live') {
        error.value = t('现在不能插话：回答还在排队，或者已经答完了。答完后直接接着问就行。')
      } else {
        error.value = (e as Error).message
      }
      return false
    }
  }

  return { messages, memory, turn, sending, stopping, canStop, progress, error, load, ask, stop, detach, interject }
}

/** 进行中回答的草稿消息（id 为 -1，答完换成真正的编号） */
function newDraft(state: TurnState | null): Message {
  return {
    id: -1,
    role: 'assistant',
    content: '',
    steps: [],
    created_at: state?.started_at ?? new Date().toISOString(),
    queue_position: state?.status === 'queued' ? state.position || 1 : undefined,
  }
}

/** 重新订阅前清空草稿（后端会从头补发） */
function resetDraft(draft: Message) {
  draft.content = ''
  draft.steps = []
  draft.activities = undefined
  draft.error = undefined
  draft.status_note = undefined
  draft.queue_position = undefined
  draft.wait_since = undefined
  draft.thinking = undefined
  draft.thinking_ms = undefined
}

/**
 * 开始等模型（重新计时）：开始回答、工具都跑完、清空中间想法、自动重试之后，下一步都是等模型。
 * ago 是这条事件发生在多久以前（毫秒）：刷新页面或重新进来时，后端从头补发事件，每条带上 ago_ms，
 * 计时就从事件真正发生的时刻算起，不会从 0 重来。实时收到的事件不带（当作 0）。
 */
function startWaiting(draft: Message, ago?: number) {
  draft.wait_since = since(ago)
  draft.thinking = undefined
}

/** 事件发生的时刻（本机时钟）：现在减去它发生在多久以前 */
function since(ago?: number) {
  return Date.now() - Math.max(ago ?? 0, 0)
}

/** 根据一条事件更新草稿消息 */
function applyEvent(draft: Message, event: StreamEvent) {
  const steps = (draft.steps ??= [])
  switch (event.type) {
    case 'queued':
      // 0 是轮到了（卡片回答后重新排队的，轮到时没有 started 事件）
      if (draft.queue_position && !event.data.position) startWaiting(draft, event.data.ago_ms)
      draft.queue_position = event.data.position || undefined
      break
    case 'started':
      draft.queue_position = undefined
      draft.model_name = event.data.model
      startWaiting(draft, event.data.ago_ms)
      break
    case 'retrying':
      draft.status_note = t('{reason}，{wait_seconds} 秒后自动重试（第 {attempt} 次）', { reason: event.data.reason, wait_seconds: event.data.wait_seconds, attempt: event.data.attempt })
      startWaiting(draft, event.data.ago_ms)
      break
    case 'thinking':
      // 思考内容不显示，只提示“模型正在思考”；接着等第一个字时的计时，不从 0 重来
      draft.thinking = true
      draft.wait_since ??= since(event.data.ago_ms)
      break
    case 'thinking_done':
      // 这次调用想完了（接下来写答复或写工具调用）：时长加进本轮合计，答复上方显示“思考了 N 秒”。
      // 写工具调用这几秒里状态行回到“正在思考……”，不再接着数“模型正在思考”的秒数。
      draft.thinking_ms = (draft.thinking_ms ?? 0) + (event.data.duration_ms ?? 0)
      draft.thinking = undefined
      draft.wait_since = undefined
      break
    case 'notice':
      // 给人看的提醒（本地模型跑得久、用得多），不打断回答；答完后同一句话附在答复末尾，草稿上的就不用了
      draft.notice = event.data.text
      break
    case 'tool_start':
      draft.queue_position = undefined
      draft.status_note = undefined
      draft.wait_since = undefined
      draft.thinking = undefined
      steps.push({ ...(event.data as Step), status: 'running' })
      break
    case 'tool_end': {
      const step = steps.find((s) => s.call_id === event.data.call_id)
      if (step) Object.assign(step, event.data)
      if (!steps.some((s) => s.status === 'running')) startWaiting(draft, event.data.ago_ms)
      break
    }
    case 'answer_delta':
      draft.status_note = undefined
      draft.thinking = undefined
      draft.content += event.data.text
      break
    case 'draft_reset':
      draft.content = ''
      // 草稿里的位置作废了，已有的小字提示挪到正文最前面（和后端一致）
      for (const a of draft.activities ?? []) a.pos = 0
      startWaiting(draft, event.data.ago_ms)
      break
    case 'activity':
      draft.activities = mergeActivity(draft.activities ?? [], event.data as Activity)
      break
    case 'error':
      draft.error = event.data.message
      break
    case 'done':
      draft.id = event.data.message_id
      draft.created_at = new Date().toISOString() // 和后端一样记答完的时间（复制按钮旁边显示）
      draft.content = event.data.content
      draft.sources = event.data.sources
      draft.stopped = event.data.stopped || undefined
      draft.error = event.data.error || draft.error
      draft.model_id = event.data.model_id
      draft.model_name = event.data.model
      draft.input_tokens = event.data.input_tokens
      draft.output_tokens = event.data.output_tokens
      draft.thinking_ms = event.data.thinking_ms || undefined // 以服务端记下的为准（和存进数据库的一致）
      draft.resumable = event.data.resumable || undefined // 到上限停下、存了进度：答复下面显示“接着查”
      // 答完时后端整理了来源（只留用到的，编号从 E1 起重排），回答过程中显示的步骤编号跟着换成新的
      if (event.data.renumbered) {
        const renumbered: Record<string, string> = event.data.renumbered
        for (const step of steps) step.evidence_ids = step.evidence_ids?.map((id) => renumbered[id] ?? id)
      }
      draft.queue_position = undefined
      draft.status_note = undefined
      draft.notice = undefined
      draft.wait_since = undefined
      draft.thinking = undefined
      if (draft.stopped) {
        for (const step of steps) {
          if (step.status === 'running') {
            step.status = 'stopped'
            step.summary = t('已停止，没有结果')
          }
        }
      }
      break
  }
}

/**
 * 把一行小字提示合并进列表：同一个 id 更新那一行（位置留第一次的），没有就加在后面。返回新的列表。
 * 答完以后改某一行（例如撤销一条记忆）也用它。
 */
export function mergeActivity(list: Activity[], next: Activity): Activity[] {
  const { ago_ms: _ago, ...activity } = next as Activity & { ago_ms?: number }
  const i = list.findIndex((a) => a.id === activity.id)
  if (i < 0) return [...list, activity]
  const old = list[i]
  const merged: Activity = { ...old, ...activity, pos: old.pos, ref: activity.ref ?? old.ref, data: activity.data ?? old.data }
  return list.map((a, j) => (j === i ? merged : a))
}

/** 等一段时间；页面切走（signal 取消）时提前结束 */
function sleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms)
    signal.addEventListener(
      'abort',
      () => {
        clearTimeout(timer)
        resolve()
      },
      { once: true },
    )
  })
}

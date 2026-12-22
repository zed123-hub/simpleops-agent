// 多 Agent 协作在页面上的共享状态：正在看的会话、它的子 Agent 名册、进行中回答的运行记录、答完的运行记录（按需从后端取），
// 和右侧“协作”页签现在看到哪里。
//
// 页签跟着正在看的会话走：换会话就回到新会话的名册，不会还停在别的会话的某一轮。
//
// 谁来写：
//   - useChat（features/chat/useChat.ts）载入会话、提问时调用 setCollabConversation、collabLoaded、traceNewTurn，
//     订阅回答时调用 traceReset / traceAdd / traceDone。重新订阅时后端从头补发，所以每次订阅先清空再重放，和草稿消息一样。
//     这几个都带上会话编号：不是正在看的那个会话的一律不理。
//   - 小字提示点开时（AgentActivity.vue、TraceButton.vue）用 openCollab 打开页签，带上是哪条答复。
// 谁来读：右侧“协作”页签（CollabPanel.vue）、会话标题旁的“子 Agent”按钮（TeamButton.vue）、询问卡片（CardActivity.vue）。
//
// 答复的编号：回答进行中草稿是 -1（LIVE），答完才有真正的编号（liveMessageId）。

import { computed, reactive, watch } from 'vue'
import { getAgentRoster, getRunTrace, setAgentPin } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import type { AgentRoster, RunTrace, TraceNode } from '../../api/types'
import { openPanelTab } from '../../shared/panel'
import { groupRoster, refOf } from './roster'
import { LIVE, agentsOf } from './trace'

/** “协作”页签的编号 */
export const COLLAB_TAB = 'agents'

/** 打开“协作”页签时要看什么；不给就是会话的名册 */
export interface CollabTarget {
  /** 哪条答复（LIVE 表示进行中的那条） */
  messageId: number
  /** 要定位的子 Agent（A1……、main、review）；为空看全部 */
  agent?: string
  /** 定位到计划 */
  plan?: boolean
}

/** 页签现在看什么：会话的名册、一轮回答的协作（计划、参与的 Agent）、某个 Agent 的详情（back 是从哪里点进来的，返回时回那里） */
export type CollabView =
  | { kind: 'roster' }
  | { kind: 'turn'; messageId: number }
  | { kind: 'agent'; messageId: number; agent: string; back: 'roster' | 'turn' }

export const collab = reactive({
  /** 正在看的会话；没有打开会话时为 0 */
  conversationId: 0,
  /** 页签现在看到哪里 */
  view: { kind: 'roster' } as CollabView,
  /** 会话的子 Agent 名册；null 表示还没读到 */
  roster: null as AgentRoster | null,
  rosterError: '',
  /** 会话里最近一条答复的编号，没有时为 0（看主管那一轮的计划和经过用） */
  latestId: 0,
  /** 这个会话有进行中、能插话的回答 */
  running: false,
  /** 进行中的那一轮是不是我问的：插话、回答卡片、对子 Agent 说话和“停止”一样只有提问人能做（useChat 按 can_stop 设置） */
  mine: false,
  /** 这个会话现在不能接着问的原因（故障已解决、正在自动调查、任务还在跑），对子 Agent 说话也一样不行；为空就能（followBlocked） */
  blocked: '',
  /** 进行中（或刚答完）那一轮的运行记录节点，按出现的先后 */
  live: [] as TraceNode[],
  /** live 是哪条答复的：进行中为 LIVE，答完换成真正的编号 */
  liveMessageId: LIVE,
  /** 对已解决的子 Agent 说了话、开了新的一轮：等重启自这个引用的子 Agent 出现，就自动进到它 */
  awaiting: '',
  /** 答完的运行记录（按答复编号）：null 表示没有记录或过了保留期，undefined 表示还没取 */
  saved: {} as Record<number, RunTrace | null | undefined>,
  /** 开了新的一轮回答（例如对已解决的子 Agent 说话），让对话页接着看：由 useChat 设置 */
  follow: null as null | (() => void),
})

/** 会话的子 Agent 分成几组（调查中、置顶、已解决、没查完），进行中的那一轮实时算在里面 */
export const rosterGroups = computed(() =>
  groupRoster(collab.roster, { agents: agentsOf(collab.live), messageId: collab.liveMessageId, running: collab.running }),
)
/** 会话里一共派过几个子 Agent（重启的算同一个） */
export const rosterCount = computed(() => Object.values(rosterGroups.value).reduce((n, rows) => n + rows.length, 0))

/** 换了会话（0 表示没有打开会话）：清掉上一个会话的记录，页签回到名册 */
export function setCollabConversation(conversationId: number) {
  if (collab.conversationId === conversationId) return
  Object.assign(collab, {
    conversationId, view: { kind: 'roster' }, roster: null, rosterError: '', latestId: 0,
    running: false, mine: false, blocked: '', live: [], liveMessageId: LIVE, awaiting: '', saved: {}, follow: null,
  })
  rosterRead++ // 还在路上的名册是上一个会话的，不要了
}

/** 故障、任务运行页用：reason 是现在不能接着问的原因（为空就能问），页签里对子 Agent 说话跟着一起开关 */
export function followBlocked(reason: () => string) {
  watch([() => collab.conversationId, reason], ([id, text]) => (collab.blocked = id ? text : ''), { immediate: true })
}

/** 会话的消息载入完了：记下最近一条答复，重新读名册。running 表示有进行中的回答，随后会订阅 */
export function collabLoaded(conversationId: number, latestId: number, running: boolean) {
  if (collab.conversationId !== conversationId) return
  collab.latestId = latestId
  // 断线期间那一轮答完了（没收到 done）：正看着它的换成存好的那条答复
  if (!running && collab.liveMessageId === LIVE) settleLive(latestId)
  void loadRoster()
}

/** 我问了新问题：页签回到名册，看这一轮派了谁 */
export function traceNewTurn(conversationId: number) {
  if (collab.conversationId !== conversationId) return
  collab.view = { kind: 'roster' }
  collab.awaiting = ''
  if (collab.roster) collab.roster.live_pins = []
}

/** 开始（重新）订阅一轮回答：后端会从头补发运行记录 */
export function traceReset(conversationId: number) {
  if (collab.conversationId !== conversationId) return
  collab.running = true
  collab.live = []
  collab.liveMessageId = LIVE
}

/** 收到一个新增或更新的节点（同一个 id 是更新） */
export function traceAdd(conversationId: number, node: TraceNode) {
  if (collab.conversationId !== conversationId) return
  const i = collab.live.findIndex((n) => n.id === node.id)
  if (i < 0) collab.live.push(node)
  else collab.live[i] = node
}

/** 这一轮答完了：记下答复的编号，重新读名册；存好的运行记录（证据编号已换成答复里的）下次看时再取 */
export function traceDone(conversationId: number, messageId: number) {
  if (collab.conversationId !== conversationId) return
  collab.running = false
  collab.awaiting = ''
  if (messageId > 0) {
    collab.latestId = messageId
    delete collab.saved[messageId]
    settleLive(messageId)
  }
  void loadRoster()
}

/** 进行中的那一轮有了答复编号：正看着它的跟着换，之后再问新问题也还停在这一轮 */
function settleLive(messageId: number) {
  if (messageId <= 0) return
  collab.liveMessageId = messageId
  if (collab.view.kind !== 'roster' && collab.view.messageId === LIVE) collab.view = { ...collab.view, messageId }
}

/** 不看进行中的回答了（断开连接）：进行中的状态清掉，记录留着 */
export function traceDetach(conversationId: number) {
  if (collab.conversationId === conversationId) collab.running = false
}

// —— 页签看到哪里 ——

/** 打开右侧“协作”页签，定位到某条答复（的某个子 Agent） */
export function openCollab(target: CollabTarget) {
  openPanelTab(COLLAB_TAB, target)
}

/** 打开右侧“协作”页签，看会话的子 Agent 名册 */
export function openRoster() {
  collab.view = { kind: 'roster' }
  openPanelTab(COLLAB_TAB)
}

/** 对已解决的子 Agent（引用 ref）说了话，开了新的一轮：切到进行中的那一轮，等它出现 */
export function awaitRestart(ref: string) {
  collab.live = []
  collab.liveMessageId = LIVE
  collab.awaiting = ref
  collab.view = { kind: 'turn', messageId: LIVE }
}

// —— 名册和置顶 ——

let rosterRead = 0

/** 重新读会话的名册；同时发了几次的只认最后一次 */
export async function loadRoster() {
  const conversationId = collab.conversationId
  if (!conversationId) return
  const read = ++rosterRead
  try {
    const roster = await getAgentRoster(conversationId)
    if (read !== rosterRead) return
    collab.roster = roster
    collab.rosterError = ''
  } catch (e) {
    if (read === rosterRead) collab.rosterError = (e as Error).message
  }
}

/** 某条答复的某个子 Agent 有没有置顶，改的时候发哪个引用（重启自置顶的，改的是那个置顶的） */
export function pinOf(messageId: number, agentId: string): { ref: string; pinned: boolean; by: string } {
  const row = Object.values(rosterGroups.value)
    .flat()
    .find((r) => r.messageId === messageId && r.agentId === agentId)
  return row ? { ref: row.pinRef, pinned: row.pinned, by: row.pinnedBy } : { ref: refOf(messageId, agentId), pinned: false, by: '' }
}

/** 置顶、取消置顶。没改成时抛出错误，名册照样重新读（例如这一轮刚答完，引用变了） */
export async function setPin(ref: string, pinned: boolean) {
  const conversationId = collab.conversationId
  const read = ++rosterRead
  try {
    const roster = await setAgentPin(conversationId, ref, pinned)
    if (read === rosterRead) collab.roster = roster
    else if (collab.conversationId === conversationId) void loadRoster()
  } catch (e) {
    if (collab.conversationId === conversationId) void loadRoster()
    throw e
  }
}

/** 取一条答完的答复的运行记录（取过就用缓存）。没有记录时为 null */
export async function loadTrace(messageId: number): Promise<RunTrace | null> {
  const cached = collab.saved[messageId]
  if (cached !== undefined) return cached
  const conversationId = collab.conversationId
  try {
    const { trace } = await getRunTrace(conversationId, messageId)
    if (collab.conversationId === conversationId) collab.saved[messageId] = trace
    return trace
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) {
      if (collab.conversationId === conversationId) collab.saved[messageId] = null
      return null
    }
    throw e
  }
}

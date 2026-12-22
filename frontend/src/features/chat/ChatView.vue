<!--
  对话页面：顶部一行、消息列表、底部输入框（正文居中、输入框是一个圆角大框）。
  顶部一行和正文用同一个居中的宽度：左边是会话标题（只在侧栏收起时显示，侧栏展开时那里已经高亮着当前会话，不重复），
  右边是“子 Agent”：主管在这个会话里派过几个、几个在查，点开在右侧看（派过才出现）；
  再右边是“技能”：这个会话用哪些技能（跟随文件夹 / 指定 / 排除），数字是固定使用的个数。最右边是收起 / 展开右侧浏览器。
  （以前标题贴在对话区最左上角，和中间的答复对不齐，又和侧栏重复。）
  输入框底栏：左边选这个会话用的模型，右边是本会话累计的 token（输入 / 输出）。
  回答在服务端后台进行：切到别的会话、关掉页面都不会停，回来接着看；停止要点右下角的停止按钮。
  附件：左下角回形针选文件，也可以把文件拖进输入框或直接粘贴文件；一次粘贴超过 2000 字或 40 行的文字
  自动变成附件（按内容猜语言命名，可以“撤销”放回输入框）。附件先上传解析好，发送时随问题带上编号。
  长会话的较早消息会并进“记忆摘要”（发给模型的是摘要 + 最近的原话），消息列表里在分隔处画一条线，可以点开看摘要。
  开了个人记忆时，助手答复下面有“纠正”按钮（说一句哪里不对，记成这个人的纠正，下一轮起就用上）。
  没有会话或会话还是空的时候：标题和输入框一起放在页面正中，示例问题在输入框下面；
  没选会话时也能直接输入，发送时自动新建会话再提问。
-->
<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { deleteAttachment, getConversationSkills, updateConversation, uploadAttachment } from '../../api/endpoints'
import type { ChatAttachment } from '../../api/types'
import { t } from '../../shared/i18n'
import { IMAGE_ACCEPT, isImageFile, pastedImageName } from '../../shared/images'
import { isLongPaste, pastedFileName } from '../../shared/paste'
import { browserState, openPage, panelAvailable, setVisible } from '../../shared/browser'
import { formatTime } from '../../shared/markdown'
import { formatTokens } from '../../shared/models'
import { toast } from '../../shared/toast'
import { userMemoryOn } from '../../shared/me'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import TeamButton from '../collab/TeamButton.vue'
import ConversationSkills from '../skills/ConversationSkills.vue'
import AttachmentChip from './AttachmentChip.vue'
import MessageItem from './MessageItem.vue'
import ModelPicker from './ModelPicker.vue'
import { goOnQuestion, useChat } from './useChat'

/** ask：别处要在当前会话里问一个问题（首次使用引导第 3 步），n 每变一次问一次 */
const props = defineProps<{
  conversationId: number | null
  title: string
  timezone: string
  modelId: number | null
  ask?: { text: string; n: number } | null
  /** 侧栏收起了：顶部才显示会话标题 */
  sidebarCollapsed?: boolean
}>()
/** sent：发出了一个问题（普通账号第一次登录的小卡片看到这个就收起，免得挡住底部输入框） */
const emit = defineEmits<{ finished: []; sent: []; newChat: []; 'update:modelId': [modelId: number | null] }>()

const { messages, memory, sending, stopping, canStop, progress, error, load, ask, stop, detach, interject } = useChat()
const showMemory = ref(false)
const input = ref('')
const listEl = ref<HTMLElement | null>(null)
const inputEl = ref<HTMLTextAreaElement | null>(null)
const showSkills = ref(false)
const pinnedSkills = ref(0) // 这个会话固定使用的技能个数

// ---- 附件 ----
const MAX_ATTACHMENTS = 10
const MAX_BYTES = 50 * 1024 * 1024
/** 支持的格式（和知识库一样；图片交给图片理解模型识别成文字） */
const ACCEPT = '.md,.markdown,.txt,.log,.csv,.tsv,.json,.yaml,.yml,.xml,.ini,.conf,.cfg,.toml,.properties,.env,' +
  '.sh,.bash,.zsh,.ps1,.bat,.py,.go,.java,.js,.ts,.jsx,.tsx,.vue,.c,.h,.cpp,.cs,.rs,.rb,.php,.pl,.lua,.sql,.tf,.hcl,' +
  '.groovy,.kt,.scala,.swift,.r,.proto,.dockerfile,.docx,.docm,.xlsx,.xlsm,.pptx,.pdf,.drawio,.dio,.drawio.svg,.vsdx,.vsdm,' + IMAGE_ACCEPT

interface Pending {
  key: number
  name: string
  progress?: number // 上传中：0～1
  error?: string
  att?: ChatAttachment // 上传好了
  pastedText?: string // 粘贴生成的：撤销时放回输入框
  thumb?: string // 图片：本地缩略图（blob: 地址，去掉附件时释放）
  controller: AbortController
}
const pending = ref<Pending[]>([])
const dragging = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)
let pendingKey = 0
const uploading = computed(() => pending.value.some((p) => p.progress !== undefined))
const readyAttachments = computed(() => pending.value.filter((p) => p.att).map((p) => p.att as ChatAttachment))
const canSend = computed(
  () => !uploading.value && (!!input.value.trim() || readyAttachments.value.length > 0),
)

/** 已经载入完消息的会话（避免切换会话、消息还没读到时闪一下“空会话”的居中排版） */
const loadedId = ref<number | null>(null)
/** 空状态：没选会话，或会话里还没有消息 → 输入框放到页面正中 */
const isEmpty = computed(
  () => props.conversationId === null || (loadedId.value === props.conversationId && messages.value.length === 0 && !sending.value),
)
/** 没选会话时输入的问题：先新建会话，建好后自动发出 */
const queuedQuestion = ref('')
// 别处要问的问题：会话已经载入完就直接问，还在载入就排上（载入完自动发出）
watch(
  () => props.ask?.n,
  () => {
    const text = props.ask?.text.trim()
    if (!text) return
    if (props.conversationId !== null && loadedId.value === props.conversationId) send(text)
    else queuedQuestion.value = text
  },
)

/** 上传一个文件（粘贴的长文本也变成文件走这里） */
async function addFile(file: File, pastedText?: string) {
  if (props.conversationId === null) return
  if (pending.value.length >= MAX_ATTACHMENTS) {
    toast(t('每条提问最多带 {MAX_ATTACHMENTS} 个附件', { MAX_ATTACHMENTS }))
    return
  }
  if (file.size > MAX_BYTES) {
    toast(t('{name} 超过 50MB', { name: file.name }))
    return
  }
  const item: Pending = { key: ++pendingKey, name: file.name, progress: 0, pastedText, controller: new AbortController() }
  if (isImageFile(file)) item.thumb = URL.createObjectURL(file)
  pending.value.push(item)
  const entry = pending.value[pending.value.length - 1] // 响应式代理
  try {
    entry.att = await uploadAttachment(file, props.conversationId, !!pastedText, (r) => (entry.progress = r), item.controller.signal)
  } catch (e) {
    entry.error = (e as Error).message
  } finally {
    entry.progress = undefined
  }
}

function addFiles(files: FileList | File[] | null | undefined) {
  for (const f of Array.from(files ?? [])) void addFile(f)
}

/** 去掉一个附件：上传中的取消，上传好的在服务器上删掉（还没发出去） */
function removePending(item: Pending, deleteOnServer = true) {
  item.controller.abort()
  if (item.thumb) URL.revokeObjectURL(item.thumb)
  if (item.att && deleteOnServer) deleteAttachment(item.att.id).catch(() => {})
  pending.value = pending.value.filter((p) => p.key !== item.key)
}

/** 撤销粘贴生成的附件：把文字放回输入框 */
async function undoPaste(item: Pending) {
  const text = item.pastedText ?? ''
  removePending(item)
  const el = inputEl.value
  const at = el?.selectionStart ?? input.value.length
  input.value = input.value.slice(0, at) + text + input.value.slice(el?.selectionEnd ?? at)
  autosize()
  await nextTick()
  el?.focus()
}

/** 粘贴：文件直接当附件；超长文字变成附件文件 */
function onPaste(event: ClipboardEvent) {
  const data = event.clipboardData
  if (!data) return
  if (data.files.length) {
    event.preventDefault()
    // 截图在剪贴板里都叫 image.png：换个好认的名字
    addFiles(Array.from(data.files).map((f) => (isImageFile(f) && /^image\.\w+$/i.test(f.name) ? new File([f], pastedImageName(f), { type: f.type }) : f)))
    return
  }
  const text = data.getData('text/plain')
  if (text && isLongPaste(text)) {
    event.preventDefault()
    const name = pastedFileName(text)
    void addFile(new File([text], name, { type: 'text/plain' }), text)
    toast(t('粘贴的内容较长，已变成附件“{name}”，点“撤销”可以放回输入框', { name }))
  }
}

function onDrop(event: DragEvent) {
  dragging.value = false
  if (props.conversationId === null) return
  addFiles(event.dataTransfer?.files)
}

/** 换会话时，没发出去的附件在服务器上删掉（删不掉的 24 小时后自动清理） */
function clearPending() {
  for (const item of pending.value) removePending(item)
  pending.value = []
}

const maskedOf = (a?: ChatAttachment) => (a?.sensitive ?? []).filter((s) => s.masked).reduce((n, s) => n + s.count, 0)

const examples = [
  t('最近一小时 CPU 使用率怎么样？'),
  t('磁盘还剩多少空间？'),
  t('有哪些服务器和中间件？'),
  t('最近一小时系统日志里有没有报错？'),
]

// 切换会话时载入历史消息。
watch(
  () => props.conversationId,
  async (id) => {
    detach() // 只是不看了，原来那个会话的回答在服务端照常进行
    clearPending()
    messages.value = []
    memory.value = null
    showMemory.value = false
    pinnedSkills.value = 0
    loadedId.value = null
    if (id !== null) {
      getConversationSkills(id)
        .then((r) => (pinnedSkills.value = r.skills.filter((s) => s.effect === 'pinned').length))
        .catch(() => {}) // 只是右上角的数字，取不到不影响对话
      try {
        await load(id)
      } catch (e) {
        error.value = (e as Error).message
      }
      loadedId.value = id
      scrollToBottom()
      inputEl.value?.focus()
      if (queuedQuestion.value && messages.value.length === 0) {
        const text = queuedQuestion.value
        queuedQuestion.value = ''
        send(text)
      }
    } else {
      await nextTick()
      inputEl.value?.focus()
    }
  },
  { immediate: true },
)

/** 本会话累计的 token：把每条答复的用量加起来（模型没报告用量的答复算 0） */
const usage = computed(() => {
  let input = 0
  let output = 0
  for (const m of messages.value) {
    input += m.input_tokens ?? 0
    output += m.output_tokens ?? 0
  }
  return { input, output, total: input + output }
})

/** 换这个会话的模型：只影响之后的提问 */
async function changeModel(modelId: number) {
  if (props.conversationId === null) return
  try {
    await updateConversation(props.conversationId, { model_id: modelId })
    emit('update:modelId', modelId || null)
  } catch (e) {
    toast((e as Error).message)
  }
}

// 有新内容时滚动到底部。
watch(progress, scrollToBottom)

async function scrollToBottom() {
  await nextTick()
  listEl.value?.scrollTo({ top: listEl.value.scrollHeight })
}

async function send(text = input.value) {
  if (props.conversationId === null) {
    // 还没有会话：记下问题，新建会话；会话建好、切过来之后（上面的 watch）自动发出。
    if (!text.trim()) return
    queuedQuestion.value = text.trim()
    input.value = ''
    autosize()
    emit('newChat')
    return
  }
  const attachments = readyAttachments.value
  if (sending.value && canStop.value && text.trim()) {
    // 回答途中又说一句：补充、改口、“先不查这个”，主管马上就能看到（附件等答完再发）
    if (attachments.length) return toast(t('回答途中只能补充文字，附件等答完再发'))
    input.value = ''
    autosize()
    if (!(await interject(text.trim()))) {
      input.value = input.value || text
      autosize()
    }
    return
  }
  if (sending.value || uploading.value || (!text.trim() && !attachments.length)) return
  const sentItems = pending.value.filter((p) => p.att)
  input.value = ''
  pending.value = pending.value.filter((p) => !p.att) // 出错的卡片留着，让用户看到原因
  autosize()
  emit('sent') // ask 要等整轮回答完才返回，所以发出时先说一声
  const accepted = await ask(props.conversationId, text.trim(), () => emit('finished'), attachments)
  if (!accepted) {
    // 没被接受（例如会话正在回答上一个问题）：把文字和附件放回去。
    input.value = input.value || text
    pending.value = [...sentItems, ...pending.value]
    autosize()
  }
}

/**
 * “查知识库再答”：答复说知识库里没有、但那一轮没检索时出现。
 * 把那条答复前面的问题原样再问一次，并要求第一步先检索知识库；问题里写全原话，不让模型去猜“上面的问题”是哪个。
 */
async function recheck(messageId: number) {
  if (props.conversationId === null || sending.value) return
  const index = messages.value.findIndex((m) => m.id === messageId)
  const question = [...messages.value.slice(0, index)].reverse().find((m) => m.role === 'user')
  if (!question) return
  await ask(props.conversationId, t('查知识库再答：{question}', { question: question.content }), () => emit('finished'), [], { forceKnowledge: true })
}

/** “接着查”：到上限停下的答复存了进度，开新的一轮接着查，查过的不重查（只能接最近一条答复） */
async function continueTurn() {
  if (props.conversationId === null || sending.value) return
  await ask(props.conversationId, t('接着查'), () => emit('finished'), [], { continue: true })
}

/** “接着写”：答复写到模型的输出长度上限、后面没写完，让它从断掉的地方接着写 */
async function goOn() {
  if (props.conversationId === null || sending.value) return
  await ask(props.conversationId, goOnQuestion(), () => emit('finished'))
}

/** Enter 发送，Shift+Enter 换行（输入法组字时不发送） */
function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    send()
  }
}

/** 输入框随内容自动变高，最多 10 行左右 */
async function autosize() {
  await nextTick()
  const el = inputEl.value
  if (!el) return
  el.style.height = 'auto'
  el.style.height = `${Math.min(el.scrollHeight, 240)}px`
}
</script>

<template>
  <div class="chat" :class="{ empty: isEmpty }">
    <header class="chat-head">
      <div class="head-column">
        <span v-if="sidebarCollapsed && conversationId !== null" class="title" :title="title">{{ title }}</span>
        <span class="spacer"></span>
        <TeamButton v-if="conversationId !== null" :conversation-id="conversationId" />
        <button
          v-if="conversationId !== null"
          class="plain small skills-btn"
          :title="t('这个会话用哪些技能（排查步骤）')"
          @click="showSkills = true"
        >
          <Icon name="book" :size="15" /> {{ t('技能') }}<span v-if="pinnedSkills" class="count">{{ pinnedSkills }}</span>
        </button>
      </div>
      <div class="head-side">
        <button
          v-if="panelAvailable"
          class="icon"
          :class="{ on: browserState.visible }"
          :title="browserState.visible ? t('收起右侧浏览器') : t('展开右侧浏览器')"
          @click="setVisible(!browserState.visible)"
        >
          <Icon name="panel" :size="18" />
        </button>
      </div>
    </header>
    <ConversationSkills
      v-if="showSkills && conversationId !== null"
      :conversation-id="conversationId"
      :title="title"
      @changed="(n) => (pinnedSkills = n)"
      @close="showSkills = false"
    />
    <Modal v-if="showMemory && memory" :title="t('记忆摘要')" width="640px" @close="showMemory = false">
      <p class="muted small memory-meta">
        {{ t('较早的 {folded} 条消息已并进这份摘要', { folded: memory.folded }) }}<template v-if="memory.updated_at">{{ t('（更新于 {v}）', { v: formatTime(memory.updated_at, timezone) }) }}</template>{{ t('。 之后提问时，Agent 读到的是这份摘要加上最近的原话；原消息仍然完整保留在会话里。摘要里的数字是当时查到的，需要最新情况时 Agent 会重新查。') }}
      </p>
      <pre class="memory-text">{{ memory.summary }}</pre>
    </Modal>

    <div ref="listEl" class="message-list">
      <div class="column">
        <div v-if="isEmpty" class="welcome">
          <h1>{{ t('有什么运维问题？') }}</h1>
        </div>
        <template v-for="(message, index) in messages" :key="message.id">
          <MessageItem
            :message="message"
            :running="sending && index === messages.length - 1"
            :timezone="timezone"
            :can-recheck="!sending"
            :conversation-id="conversationId ?? undefined"
            :can-correct="userMemoryOn && !sending"
            :resume="!sending && index === messages.length - 1 ? 'ready' : undefined"
            :can-go-on="!sending && index === messages.length - 1"
            @recheck="recheck"
            @continue="continueTurn"
            @go-on="goOn"
          />
          <button
            v-if="memory && message.id === memory.until_message_id && index < messages.length - 1"
            class="memory-divider"
            :title="t('发给模型的是这份摘要 + 下面最近的原话；上面的原消息不会删除')"
            @click="showMemory = true"
          >
            <span class="line"></span>
            <span class="label">{{ t('以上较早的 {folded} 条已压缩成摘要 · 查看摘要', { folded: memory.folded }) }}</span>
            <span class="line"></span>
          </button>
        </template>
        <p v-if="error" class="error-text">{{ error }}</p>
      </div>
    </div>

    <div class="composer-wrap">
      <div
        class="composer"
        :class="{ dragging }"
        @dragover.prevent="dragging = conversationId !== null"
        @dragleave.self="dragging = false"
        @drop.prevent="onDrop"
      >
        <div v-if="pending.length" class="pending">
          <AttachmentChip
            v-for="item in pending"
            :key="item.key"
            :name="item.name"
            :kind="item.att?.kind"
            :lines="item.att && item.att.format === 'code' ? item.att.line_count : undefined"
            :size="item.att?.size"
            :masked="maskedOf(item.att)"
            :progress="item.progress"
            :error="item.error"
            :undoable="!!item.pastedText"
            :thumb="item.thumb"
            :clickable="!!item.att"
            removable
            @open="item.att && openPage({ kind: 'attachment', attachmentId: item.att.id, name: item.att.name })"
            @remove="removePending(item)"
            @undo="undoPaste(item)"
          />
        </div>
        <div v-if="dragging" class="drop-hint">{{ t('松开鼠标，把文件作为附件') }}</div>
        <textarea
          ref="inputEl"
          v-model="input"
          :placeholder="sending && canStop ? t('回答途中可以补充或改口，例如：先不查这个') : t('问点什么，例如：最近一小时哪台机器负载最高？')"
          rows="1"
          @keydown="onKeydown"
          @input="autosize"
          @paste="onPaste"
        ></textarea>
        <div class="composer-bar">
          <button
            class="icon attach"
            :disabled="conversationId === null"
            :title="t('添加附件（Word、Excel、PPT、PDF、代码、日志、配置、图片……单个最大 50MB；也可以拖进来或直接粘贴截图）')"
            @click="fileInput?.click()"
          >
            <Icon name="paperclip" :size="17" />
          </button>
          <input ref="fileInput" type="file" multiple :accept="ACCEPT" hidden @change="addFiles(($event.target as HTMLInputElement).files); ($event.target as HTMLInputElement).value = ''" />
          <ModelPicker :model-id="modelId" :disabled="conversationId === null || sending" @change="changeModel" />
          <span class="muted small hint">{{ t('Enter 发送 · Shift+Enter 换行') }}</span>
          <span class="spacer"></span>
          <span
            v-if="usage.total"
            class="muted small usage"
            :title="t('本会话累计：输入 {input} tokens，输出 {output} tokens（每次调用模型都会把提示词、历史和工具结果重新算进输入）', { input: usage.input.toLocaleString(), output: usage.output.toLocaleString() })"
          >
            <Icon name="chart" :size="13" /> {{ t('本会话 {v} tokens', { v: formatTokens(usage.total) }) }}
            <span class="split">{{ t('输入 {v} · 输出 {v2}', { v: formatTokens(usage.input), v2: formatTokens(usage.output) }) }}</span>
          </span>
          <button
            v-if="sending && canStop && input.trim()"
            class="round primary"
            :title="t('回答途中补充或改口（例如“先不查这个”），主管下一步就能看到')"
            @click="send()"
          >
            <Icon name="send" :size="16" />
          </button>
          <button
            v-if="sending && canStop"
            class="round stop"
            :disabled="stopping"
            :title="stopping ? t('正在停止……') : t('停止（回答在服务端进行，关掉页面不会停，要停就点这里）')"
            @click="stop"
          >
            <Icon name="stop" :size="14" />
          </button>
          <button v-else-if="sending" class="round" disabled :title="t('正在回答，答完才能继续问')"><span class="spinner"></span></button>
          <button v-else class="round primary" :title="uploading ? t('附件还在上传') : t('发送')" :disabled="!canSend" @click="send()">
            <Icon name="send" :size="16" />
          </button>
        </div>
      </div>
      <div v-if="isEmpty" class="examples">
        <button v-for="text in examples" :key="text" class="example" @click="send(text)">{{ text }}</button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.chat { flex: 1; display: flex; flex-direction: column; min-width: 0; background: var(--color-bg); }
/* 顶部一行分三栏：中间和正文（.column）一样宽、一样的内边距，标题和答复左边对齐、“技能”和答复右边对齐；
   右边一栏放收起 / 展开右侧浏览器，左边一栏空着让中间居中 */
.chat-head { display: grid; grid-template-columns: 1fr minmax(0, var(--chat-width)) 1fr; align-items: center; height: 48px; flex-shrink: 0; }
.head-column { grid-column: 2; display: flex; align-items: center; gap: 8px; min-width: 0; padding: 0 24px; }
.head-side { grid-column: 3; display: flex; justify-content: flex-end; padding-right: 16px; }
.chat-head .title { font-weight: 500; color: var(--color-text-muted); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.chat-head .on { color: var(--color-accent); }
.skills-btn { color: var(--color-text-muted); gap: 5px; }
.skills-btn .count { font-size: 11px; min-width: 16px; padding: 0 4px; border-radius: 999px; background: var(--color-accent-soft); color: var(--color-accent); text-align: center; }
.message-list { flex: 1; overflow: auto; }
.column { max-width: var(--chat-width); margin: 0 auto; padding: 8px 24px 24px; }
.welcome { text-align: center; }
.welcome h1 { font-family: var(--font-serif); font-weight: 500; font-size: 30px; margin: 0 0 4px; }
/* 空状态：标题 + 输入框 + 示例问题作为一组放在页面正中（略靠上一点） */
.chat.empty .message-list { flex: 0 0 auto; overflow: visible; margin-top: auto; }
.chat.empty .column { padding-bottom: 18px; }
.chat.empty .composer-wrap { margin-bottom: auto; padding-bottom: 10vh; }
.examples { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; max-width: var(--chat-width); margin: 16px auto 0; text-align: left; }
.example { background: transparent; border-color: var(--color-border); padding: 10px 14px; border-radius: var(--radius); color: var(--color-text-muted); justify-content: flex-start; white-space: normal; text-align: left; }
.example:hover:not(:disabled) { background: var(--color-surface); color: var(--color-text); }
.example:hover { border-color: var(--color-accent); }
.composer-wrap { padding: 0 24px 18px; }
.composer { max-width: var(--chat-width); margin: 0 auto; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 12px 12px 8px 16px; }
.composer:focus-within { border-color: var(--color-border-strong); }
.composer { position: relative; }
.composer.dragging { border-color: var(--color-accent); border-style: dashed; }
.drop-hint { position: absolute; inset: 0; display: flex; align-items: center; justify-content: center; border-radius: var(--radius-lg); background: var(--color-accent-soft); color: var(--color-accent); font-size: 14px; pointer-events: none; }
.pending { display: flex; flex-wrap: wrap; gap: 6px; margin: 0 0 8px -4px; }
.attach { color: var(--color-text-muted); }
.composer textarea { width: 100%; border: none; box-shadow: none; resize: none; padding: 2px 0; background: transparent; font-size: 15px; line-height: 1.6; max-height: 240px; }
.composer-bar { display: flex; align-items: center; gap: 8px; margin-top: 4px; margin-left: -6px; }
.usage { display: inline-flex; align-items: center; gap: 4px; white-space: nowrap; font-variant-numeric: tabular-nums; }
.usage .split { margin-left: 4px; opacity: 0.85; }
/* 按输入框自己的宽度收起提示（右侧开着内置浏览器时对话栏会变窄） */
.composer { container-type: inline-size; }
.hint, .usage { white-space: nowrap; }
@container (max-width: 700px) { .hint { display: none; } }
@container (max-width: 560px) { .usage .split { display: none; } }
.round { flex: none; width: 32px; height: 32px; padding: 0; justify-content: center; border-radius: 50%; }
.round.stop { background: var(--color-text); border-color: var(--color-text); color: var(--color-bg); }
.round.stop:disabled { opacity: 0.5; }
.spinner { width: 14px; height: 14px; border-radius: 50%; border: 2px solid var(--color-border); border-top-color: var(--color-accent); animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.memory-divider { display: flex; align-items: center; gap: 10px; width: 100%; margin: 4px 0 18px; padding: 4px 0; border: none; background: none; color: var(--color-text-muted); font-size: 12px; cursor: pointer; }
.memory-divider .line { flex: 1; height: 1px; background: var(--color-border); }
.memory-divider:hover { color: var(--color-accent); }
.memory-meta { line-height: 1.7; margin: 0 0 10px; }
.memory-text { white-space: pre-wrap; word-break: break-word; font-family: inherit; font-size: 14px; line-height: 1.7; background: var(--color-surface-2); border-radius: var(--radius); padding: 12px 14px; margin: 0; }
</style>

<!--
  一条消息。
    用户：右侧的灰色圆角块；故障调查会话全队共用，块上方标出是谁问的（show-asker）；块下方是提问时间和“复制”。
    助手：不加气泡，依次是 思考了多久（思考型模型才有）→ 工作步骤 → 正文 → 来源 → 左下角的“复制”按钮、答完的时间、这一轮用的模型和 token。
          回答进行中时显示“排队中”“正在思考”“等待模型回应 N 秒”“模型正在思考 N 秒”，以及模型繁忙重试、正在停止、重新连接等状态提示；
          每次想完，最上面的“思考了 N 秒”就加上这一次的时长，答完以后回看也在。
  正文里的链接点击后在右侧内置浏览器打开，右键可以选择用系统浏览器打开或复制；代码块右上角有“复制”。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import type { ChatAttachment, Message } from '../../api/types'
import { openLink, openPage } from '../../shared/browser'
import { copyText } from '../../shared/clipboard'
import { linkMenu, showContextMenu } from '../../shared/contextMenu'
import { t, tb } from '../../shared/i18n'
import { formatTime, messageTime, renderMarkdown } from '../../shared/markdown'
import { formatTokens } from '../../shared/models'
import { toast } from '../../shared/toast'
import Icon from '../../shared/ui/Icon.vue'
import AttachmentChip from './AttachmentChip.vue'
import ImageLightbox from './ImageLightbox.vue'
import ImageThumb from './ImageThumb.vue'
import SourceList from './SourceList.vue'
import StepList from './StepList.vue'

const props = defineProps<{ message: Message; running: boolean; timezone: string; showAsker?: boolean; canRecheck?: boolean }>()
/** recheck：点了“查知识库再答”（答复说知识库里没有、但本轮没检索时出现） */
const emit = defineEmits<{ recheck: [messageId: number] }>()

const html = computed(() => renderMarkdown(props.message.content, props.message.id))

// —— 等模型时的计时（“等待模型回应 N 秒”“模型正在思考 N 秒”）——
// 思考型模型（例如 GLM-5.3、本地 Qwen3）会先想很久再写，页面一直只写“正在思考……”看起来像卡住了。
// 回答进行中、还没出正文时每秒走一次；工具在跑时 wait_since 为空，显示原来的“正在思考……”。
const now = ref(Date.now())
let clock: ReturnType<typeof setInterval> | undefined
watch(
  () => props.running && !props.message.content && props.message.wait_since != null,
  (ticking) => {
    if (ticking && !clock) {
      now.value = Date.now()
      clock = setInterval(() => (now.value = Date.now()), 1000)
    } else if (!ticking && clock) {
      clearInterval(clock)
      clock = undefined
    }
  },
  { immediate: true },
)
onBeforeUnmount(() => clock && clearInterval(clock))
const waitLabel = computed(() => {
  const since = props.message.wait_since
  if (since == null) return t('正在思考……')
  const seconds = Math.max(0, Math.floor((now.value - since) / 1000))
  if (props.message.thinking) return t('模型正在思考…… {seconds} 秒', { seconds })
  // 头几秒照旧写“正在思考”，免得每次调用模型都闪一下秒数
  return seconds < 5 ? t('正在思考……') : t('等待模型回应…… {seconds} 秒', { seconds })
})
/** 本轮一共思考了多久。“模型正在思考 N 秒”在想完时就消失了，这一行把时长留下来；没有思考过程的模型不显示 */
const thoughtLabel = computed(() => {
  const ms = props.message.thinking_ms
  if (!ms) return ''
  // 和“模型正在思考 N 秒”一样往下取整，想完那一刻两边的秒数对得上
  const total = Math.max(1, Math.floor(ms / 1000))
  const minutes = Math.floor(total / 60)
  return minutes ? t('思考了 {minutes} 分 {seconds} 秒', { minutes, seconds: total % 60 }) : t('思考了 {seconds} 秒', { seconds: total })
})
const tokenTitle = computed(() =>
  props.message.input_tokens || props.message.output_tokens
    ? t('这一轮用 {model_name}，输入 {input}、输出 {output} tokens', { model_name: props.message.model_name, input: (props.message.input_tokens ?? 0).toLocaleString(), output: (props.message.output_tokens ?? 0).toLocaleString() })
    : t('这一轮用 {model_name}（模型没有报告 token 用量）', { model_name: props.message.model_name }),
)
const copied = ref(false)
/** 复制按钮旁边的时间：用户消息是提问时间，助手消息是答完的时间；悬停看完整时间 */
const shownTime = computed(() => messageTime(props.message.created_at, props.timezone))
const timeTitle = computed(() =>
  t(props.message.role === 'user' ? '提问于 {time}（{zone}）' : '答完于 {time}（{zone}）', { time: formatTime(props.message.created_at, props.timezone), zone: props.timezone }),
)
const sourceList = ref<InstanceType<typeof SourceList> | null>(null)

/** 正文区域的点击：代码块“复制”按钮、普通链接、引用标签 [E1]（展开并定位到对应来源） */
async function onBodyClick(event: MouseEvent) {
  const target = event.target as HTMLElement
  const copyButton = target.closest<HTMLButtonElement>('.copy-code')
  if (copyButton) {
    const code = copyButton.closest('.code-block')?.querySelector('code')?.textContent ?? ''
    if (await copyText(code)) {
      copyButton.textContent = t('已复制')
      copyButton.classList.add('copied')
      setTimeout(() => {
        copyButton.textContent = t('复制')
        copyButton.classList.remove('copied')
      }, 1500)
    } else {
      toast(t('复制失败，请手动选择复制'))
    }
    return
  }
  const link = target.closest<HTMLAnchorElement>('a[href]')
  if (!link) return
  event.preventDefault()
  if (link.classList.contains('cite')) {
    // 引用标签 [E1]：来源可能是收起的，先展开对应的来源再滚动过去
    sourceList.value?.reveal(link.textContent?.trim() ?? '')
    return
  }
  openLink(link.getAttribute('href') ?? '')
}

/** 打码的处数 */
const masked = (a: ChatAttachment) => (a.sensitive ?? []).filter((s) => s.masked).reduce((n, s) => n + s.count, 0)

/** 在右侧打开附件 */
function openAttachment(a: ChatAttachment) {
  openPage({ kind: 'attachment', attachmentId: a.id, name: a.name })
}

/** 图片附件显示成缩略图（点开放大），其他附件是卡片 */
const images = computed(() => (props.message.attachments ?? []).filter((a) => a.kind === 'image'))
const files = computed(() => (props.message.attachments ?? []).filter((a) => a.kind !== 'image'))
/** 正在放大查看第几张图，null 表示没打开 */
const viewing = ref<number | null>(null)

/** 正文里链接的右键菜单 */
function onBodyContextMenu(event: MouseEvent) {
  const link = (event.target as HTMLElement).closest<HTMLAnchorElement>('a[href]')
  if (link && !link.classList.contains('cite')) showContextMenu(event, linkMenu(link.getAttribute('href') ?? ''))
}

/** 复制全文：答复正文 + 来源列表（纯文本）；用户消息只复制问题原文 */
async function copyAll() {
  if (props.message.role === 'user') {
    await copyAndMark(props.message.content)
    return
  }
  const lines = [props.message.content.trim()]
  const items = props.message.sources?.items ?? []
  if (items.length) {
    lines.push('', t('来源：'))
    for (const item of items) lines.push(`[${item.id}] ${tb(item.title)}${item.link ? `  ${item.link}` : ''}`)
  } else if (props.message.sources?.unknown) {
    lines.push('', t('来源：未知 —— {v}', { v: tb(props.message.sources.note) }))
  }
  await copyAndMark(lines.join('\n'))
}

/** 复制，按钮上显示 1.5 秒“已复制” */
async function copyAndMark(text: string) {
  if (await copyText(text)) {
    copied.value = true
    setTimeout(() => (copied.value = false), 1500)
  } else {
    toast(t('复制失败，请手动选择复制'))
  }
}
</script>

<template>
  <div class="message" :class="message.role">
    <template v-if="message.role === 'user'">
      <div v-if="showAsker && message.asked_by" class="asker">{{ message.asked_by }}</div>
      <div v-if="images.length" class="images">
        <ImageThumb v-for="(img, i) in images" :key="img.id" :image="img" :height="images.length > 2 ? 96 : 120" @open="viewing = i" />
      </div>
      <ImageLightbox v-if="viewing !== null" :images="images" :start="viewing" @close="viewing = null" />
      <div v-if="files.length" class="attachments">
        <AttachmentChip
          v-for="a in files"
          :key="a.id"
          :name="a.name"
          :kind="a.kind"
          :lines="a.format === 'code' ? a.line_count : undefined"
          :size="a.size"
          :masked="masked(a)"
          clickable
          @open="openAttachment(a)"
        />
      </div>
      <div class="user-block">{{ message.content }}</div>
      <div class="actions user-actions">
        <span v-if="shownTime" class="time" :title="timeTitle">{{ shownTime }}</span>
        <button class="plain small" :title="t('复制问题')" @click="copyAll">
          <Icon :name="copied ? 'check' : 'copy'" :size="14" /> {{ copied ? t('已复制') : t('复制') }}
        </button>
      </div>
    </template>

    <div v-else class="assistant">
      <div v-if="thoughtLabel" class="thought" :title="t('思考型模型每次调用先想一阵，再写答复或决定查什么。这是本轮各次思考加起来的时长（从开始等模型算起，思考内容不显示）。')">
        <Icon name="clock" :size="13" /> {{ thoughtLabel }}
      </div>
      <StepList :steps="message.steps ?? []" :running="running" />
      <div v-if="message.content" class="markdown" v-html="html" @click="onBodyClick" @contextmenu="onBodyContextMenu"></div>
      <div v-else-if="running && message.queue_position" class="thinking" :title="t('同时进行的回答数量有上限（agent.max_concurrent_turns），轮到时自动开始')">
        <span class="dot waiting"></span> {{ t('排队中，前面还有 {queue_position} 个回答……', { queue_position: message.queue_position }) }}
      </div>
      <div v-else-if="running" class="thinking" :title="message.wait_since != null ? t('只要模型还在输出（思考也算）就一直等；连续很久没有任何输出才算断开并自动重试。不想等可以点“停止”。') : undefined">
        <span class="dot"></span> {{ waitLabel }}
      </div>
      <div v-if="running && message.status_note" class="status-note muted small">{{ message.status_note }}</div>
      <div v-if="running && message.notice" class="status-note notice small">{{ message.notice }}</div>
      <div v-if="message.error" class="error-text">{{ t('本轮出错：{error}', { error: message.error }) }}</div>
      <SourceList v-if="message.sources" ref="sourceList" :report="message.sources" :answer="message.content" :message-id="message.id" :timezone="timezone" />
      <div v-if="!running && message.sources?.knowledge_unchecked" class="unchecked small">
        <span>{{ t('这个结论没查知识库：Agent 说知识库里没有，但这一轮并没有检索。') }}</span>
        <button class="small" :disabled="!canRecheck" :title="t('再问一次，第一步先检索知识库（会再花一次 token）')" @click="emit('recheck', message.id)">
          <Icon name="book" :size="13" /> {{ t('查知识库再答') }}
        </button>
      </div>
      <div v-if="!running && message.content" class="actions">
        <button class="plain small" :title="t('复制全文（含来源）')" @click="copyAll">
          <Icon :name="copied ? 'check' : 'copy'" :size="14" /> {{ copied ? t('已复制') : t('复制') }}
        </button>
        <span v-if="shownTime" class="time" :title="timeTitle">{{ shownTime }}</span>
        <span v-if="message.model_name" class="meta" :title="tokenTitle">
          {{ message.model_name }}<template v-if="message.input_tokens || message.output_tokens">
            {{ t('· 输入 {v} · 输出 {v2} tokens', { v: formatTokens(message.input_tokens), v2: formatTokens(message.output_tokens) }) }}</template>
        </span>
      </div>
    </div>
  </div>
</template>

<style scoped>
.message { margin: 18px 0 26px; }
.unchecked { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 8px; margin: 8px 0 2px; padding: 7px 10px;
  border-radius: var(--radius); color: var(--color-empty); background: color-mix(in srgb, var(--color-empty) 8%, var(--color-surface));
  border: 1px solid color-mix(in srgb, var(--color-empty) 35%, var(--color-border)); }
.unchecked span { color: var(--color-text); }
.message.user { display: flex; flex-direction: column; align-items: flex-end; }
.asker { font-size: 12px; color: var(--color-text-muted); margin: 0 4px 4px; }
.attachments { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 6px; max-width: 85%; margin-bottom: 6px; }
.images { display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 6px; max-width: 85%; margin-bottom: 6px; }
.user-block { max-width: 85%; background: var(--color-surface-2); padding: 10px 14px; border-radius: var(--radius-lg); white-space: pre-wrap; line-height: 1.6; font-size: 15px; }
.assistant { min-width: 0; }
.thinking { display: flex; align-items: center; gap: 8px; color: var(--color-text-muted); }
.thought { display: inline-flex; align-items: center; gap: 5px; margin-bottom: 6px; font-size: 12.5px; color: var(--color-text-muted); font-variant-numeric: tabular-nums; }
.dot { width: 8px; height: 8px; border-radius: 50%; background: var(--color-accent); animation: pulse 1.2s ease-in-out infinite; }
.dot.waiting { background: var(--color-text-muted); }
.status-note { margin-top: 6px; }
.notice { color: var(--color-empty); }
@keyframes pulse { 0%, 100% { opacity: 0.3; transform: scale(0.85); } 50% { opacity: 1; transform: scale(1); } }
.actions { display: flex; align-items: center; gap: 4px; margin-top: 8px; margin-left: -8px; }
.meta { font-size: 12px; color: var(--color-text-muted); margin-left: 6px; font-variant-numeric: tabular-nums; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.actions button { color: var(--color-text-muted); padding: 4px 8px; font-size: 12.5px; }
.actions button:hover { color: var(--color-text); }
.time { font-size: 12px; color: var(--color-text-muted); font-variant-numeric: tabular-nums; white-space: nowrap; flex: none; }
.actions .time + .meta::before { content: '·'; margin-right: 6px; }
.assistant .actions .time { margin-left: 2px; }
/* 用户消息：时间和复制在块的右下方，复制按钮靠右对齐块的边缘 */
.user-actions { margin: 4px -8px 0 0; justify-content: flex-end; }
.user-actions .time { margin-right: 2px; }
</style>

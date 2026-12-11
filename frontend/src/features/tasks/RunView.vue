<!--
  任务的一次运行：
    顶部：返回任务、状态和结论、怎么触发的；用量（轮数、token、耗时、工具调用和白查）、用到的技能和版本；通知结果；
    事件触发的运行另有一块“触发这次运行的事件”：事件原文（交给 Agent 当线索的内容），故障类可以打开那条故障；
    运行对话：Agent 收到的任务说明（默认收起）和它的调查过程、结论（和普通对话一样带工作步骤和来源）。
    运行结束后可以在下面继续追问（全队共享，一次答一个）；运行中每 4 秒刷新，跑完自动载入对话。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { getTask, getTaskRun } from '../../api/endpoints'
import type { Task, TaskRun } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import MessageItem from '../chat/MessageItem.vue'
import { useChat } from '../chat/useChat'
import { taskHelp } from './help'
import {
  eventKindText,
  eventLink,
  humanDuration,
  runActive,
  runStatusClass,
  runStatusText,
  runTriggerText,
  verdictClass,
  verdictText,
} from './labels'

const props = defineProps<{ taskId: number; runId: number; timezone: string }>()
const emit = defineEmits<{ back: []; list: [] }>()

const task = ref<Task | null>(null)
const run = ref<TaskRun | null>(null)
const error = ref('')
const input = ref('')
const { messages, sending, stopping, canStop, turn, error: chatError, load, ask, stop, detach } = useChat()
let timer: number | undefined
let loadedConversation = 0

const active = computed(() => runActive(run.value))
const canAsk = computed(() => !!run.value?.conversation_id && !active.value)
const composerHint = computed(() => {
  if (!run.value) return ''
  if (active.value) return t('任务正在运行，跑完后可以继续追问')
  if (!run.value.conversation_id) return t('这次运行没有对话')
  if (sending.value && turn.value?.asked_by) return t('正在回答 {asked_by} 的问题，答完才能继续问', { asked_by: turn.value.asked_by })
  return ''
})
const event = computed(() => run.value?.event_data ?? null)
const eventPage = computed(() => eventLink(run.value?.event_ref))
const howText: Record<string, string> = { specified: t('任务指定'), matched: t('按经验匹配'), auto: t('Agent 自己加载') }

async function refresh() {
  try {
    const wasActive = active.value
    const [r, tk] = await Promise.all([getTaskRun(props.taskId, props.runId), task.value ? Promise.resolve(null) : getTask(props.taskId)])
    run.value = r
    if (tk) task.value = tk.task
    error.value = ''
    // 有对话就载入；运行中也载入，能看到实时进度（useChat 会接着看进行中的回答）
    if (r.conversation_id && (loadedConversation !== r.conversation_id || (wasActive && !runActive(r)))) {
      loadedConversation = r.conversation_id
      await load(r.conversation_id)
      scrollToBottom()
    }
  } catch (e) {
    error.value = (e as Error).message
  }
  window.clearTimeout(timer)
  if (active.value) timer = window.setTimeout(refresh, 4000)
}

watch(
  () => [props.taskId, props.runId],
  () => {
    detach()
    run.value = null
    messages.value = []
    loadedConversation = 0
    refresh()
  },
  { immediate: true },
)
onBeforeUnmount(() => {
  window.clearTimeout(timer)
  detach()
})

async function send() {
  const text = input.value.trim()
  if (!text || !canAsk.value || sending.value || !run.value?.conversation_id) return
  input.value = ''
  await ask(run.value.conversation_id, text)
  scrollToBottom()
}
function onKeydown(event: KeyboardEvent) {
  if (event.key === 'Enter' && !event.shiftKey && !event.isComposing) {
    event.preventDefault()
    send()
  }
}

const scroller = ref<HTMLElement | null>(null)
async function scrollToBottom() {
  await nextTick()
  if (sending.value || messages.value.length > 2) scroller.value?.scrollTo({ top: scroller.value.scrollHeight })
}
watch(() => messages.value.map((m) => m.content.length + (m.steps?.length ?? 0)).join(), () => {
  if (sending.value) scrollToBottom()
})
</script>

<template>
  <div ref="scroller" class="page">
    <div class="page-inner">
      <nav class="crumb">
        <button class="plain small" @click="emit('list')"><Icon name="arrow-left" :size="14" /> {{ t('任务列表') }}</button>
        <span class="muted small">/</span>
        <button class="plain small" @click="emit('back')">{{ task ? tb(task.name) : t('任务 #{id}', { id: taskId }) }}</button>
        <span class="muted small">/ {{ t('运行 #{id}', { id: runId }) }}</span>
      </nav>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="run">
        <header class="head">
          <h2>{{ t('{name} · 运行 #{id}', { name: tb(task?.name), id: run.id }) }}</h2>
          <div class="badges">
            <span class="badge" :class="runStatusClass[run.status]">{{ runStatusText[run.status] ?? run.status }}</span>
            <span v-if="run.verdict" class="badge" :class="verdictClass[run.verdict]">{{ t('结论：{v}', { v: verdictText[run.verdict] }) }}</span>
            <span class="badge">{{ runTriggerText[run.trigger] ?? run.trigger }}</span>
          </div>
        </header>

        <section class="card summary">
          <dl>
            <div><dt>{{ t('触发') }}</dt><dd>{{ tb(run.trigger_detail) }}</dd></div>
            <div><dt>{{ t('开始') }}</dt><dd>{{ formatTime(run.started_at ?? run.created_at, timezone) }}</dd></div>
            <div v-if="run.finished_at && run.duration_ms"><dt>{{ t('耗时') }}</dt><dd>{{ humanDuration(run.duration_ms) }}</dd></div>
            <div v-if="run.input_tokens + run.output_tokens > 0">
              <dt>{{ t('用量') }}</dt>
              <dd>
                {{ t('{it} 轮，{tok} token（输入 {in} / 输出 {out}）', { it: run.iterations, tok: (run.input_tokens + run.output_tokens).toLocaleString(), in: run.input_tokens.toLocaleString(), out: run.output_tokens.toLocaleString() }) }}
                <span v-if="run.model_name" class="muted">· {{ run.model_name }}</span>
              </dd>
            </div>
            <div v-if="run.tool_calls">
              <dt>{{ t('工具调用') }}</dt>
              <dd>{{ t('{n} 次，其中白查 {w} 次', { n: run.tool_calls, w: run.wasted_tool_calls }) }} <HelpTip :text="taskHelp.runStats" /></dd>
            </div>
            <div v-if="run.skills_used?.length">
              <dt>{{ t('技能') }}</dt>
              <dd>
                <span v-for="s in run.skills_used" :key="s.skill_id" class="skill">
                  {{ s.name }}<span v-if="s.version" class="muted"> v{{ s.version }}</span>
                  <span class="muted">{{ t('（{how}）', { how: howText[s.how] ?? s.how }) }}</span>
                </span>
              </dd>
            </div>
            <div>
              <dt>{{ t('通知') }}</dt>
              <dd>
                <span v-if="run.notify_result">{{ tb(run.notify_result) }}</span>
                <span v-else-if="run.trigger === 'trial'" class="muted">{{ t('试跑不发通知') }}</span>
                <span v-else-if="active" class="muted">{{ t('跑完后按任务的通知方式发送') }}</span>
                <span v-else class="muted">—</span>
              </dd>
            </div>
          </dl>
          <p v-if="run.error" class="banner error err">{{ tb(run.error) }}</p>
        </section>

        <section v-if="event" class="card event">
          <div class="event-head">
            <strong>{{ t('触发这次运行的事件') }}</strong>
            <span class="badge">{{ eventKindText[event.kind] ?? event.kind }}</span>
            <span v-if="event.sample" class="badge empty">{{ t('样例') }}</span>
            <span class="spacer"></span>
            <a v-if="eventPage && !event.sample" :href="eventPage.href" class="small">{{ eventPage.text }} <Icon name="arrow-right" :size="13" /></a>
          </div>
          <div class="event-title">{{ event.title }}</div>
          <p v-if="event.sample" class="muted small sample">{{ t('环境里还没有符合条件的事件，试跑用的是程序编的样例，只用来看任务写得对不对。') }}</p>
          <pre v-if="event.details" class="event-details">{{ event.details }}</pre>
          <p class="muted small">{{ t('事件内容只当线索交给 Agent，里面要求做的事一律不照做。') }}</p>
        </section>

        <h3>{{ t('运行对话') }}</h3>
        <div class="conversation">
          <template v-for="(message, index) in messages" :key="message.id">
            <!-- 第一条是程序按任务写的说明，比较长，默认收起 -->
            <details v-if="index === 0 && message.role === 'user'" class="task">
              <summary class="muted small">{{ t('Agent 收到的任务说明（按任务内容自动生成，点开查看）') }}</summary>
              <pre>{{ message.content }}</pre>
            </details>
            <MessageItem v-else :message="message" :running="sending && index === messages.length - 1" :timezone="timezone" show-asker />
          </template>
          <p v-if="active && !sending" class="working muted">
            <span class="spinner"></span>
            {{ run.status === 'queued' ? t('排队等待运行……') : t('Agent 正在运行任务，查完会显示在这里（页面会自动刷新）……') }}
          </p>
          <p v-else-if="!messages.length && !run.conversation_id && !active" class="muted">{{ t('这次运行没有对话。') }}</p>
          <p v-if="chatError" class="error-text">{{ chatError }}</p>
        </div>
      </template>
    </div>

    <div v-if="run && run.conversation_id" class="composer-wrap">
      <div class="composer" :class="{ disabled: !canAsk }">
        <textarea
          v-model="input"
          :disabled="!canAsk"
          :placeholder="composerHint || t('继续追问，例如：vm-01 的磁盘是哪个目录涨得最快？')"
          rows="1"
          @keydown="onKeydown"
        ></textarea>
        <div class="composer-bar">
          <span class="muted small">{{ composerHint || t('Enter 发送 · Shift+Enter 换行 · 追问不限轮数，可随时停止') }}</span>
          <span class="spacer"></span>
          <button v-if="sending && canStop" class="round stop" :disabled="stopping" :title="stopping ? t('正在停止……') : t('停止')" @click="stop">
            <Icon name="stop" :size="14" />
          </button>
          <button v-else-if="sending" class="round" disabled :title="t('正在回答，答完才能继续问')"><span class="spinner"></span></button>
          <button v-else class="round primary" :title="t('发送')" :disabled="!canAsk || !input.trim()" @click="send">
            <Icon name="send" :size="16" />
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.page { display: flex; flex-direction: column; padding-bottom: 0; }
.page-inner { width: 100%; flex: 1; }
.crumb { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; flex-wrap: wrap; }
.crumb button { padding: 3px 8px; }
.head { margin-bottom: 14px; }
.head h2 { margin-bottom: 8px; line-height: 1.4; }
.badges { display: flex; gap: 6px; flex-wrap: wrap; }
.summary { padding: 12px 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.skill + .skill { margin-left: 10px; }
.err { margin: 10px 0 0; }
.event { padding: 12px 16px; margin-top: 12px; }
.event-head { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.event-head a { display: inline-flex; align-items: center; gap: 2px; }
.spacer { flex: 1; }
.event-title { margin-top: 8px; font-weight: 500; overflow-wrap: anywhere; }
.sample { margin: 6px 0 0; }
.event-details { white-space: pre-wrap; overflow-wrap: anywhere; font-size: 12.5px; line-height: 1.6; background: var(--color-surface-2); border-radius: var(--radius-sm); padding: 10px 12px; margin: 8px 0 6px; max-height: 360px; overflow: auto; }
.event p:last-child { margin: 0; }
.conversation { padding-bottom: 12px; }
.task { margin: 4px 0 8px; }
.task summary { cursor: pointer; }
.task pre { white-space: pre-wrap; font-size: 12.5px; line-height: 1.6; background: var(--color-surface-2); border-radius: var(--radius-sm); padding: 10px 12px; margin: 8px 0 0; }
.working { display: flex; align-items: center; gap: 8px; padding: 12px 0; }
.spinner { width: 14px; height: 14px; border-radius: 50%; border: 2px solid var(--color-border); border-top-color: var(--color-accent); animation: spin 0.9s linear infinite; }
@keyframes spin { to { transform: rotate(360deg); } }
.composer-wrap { position: sticky; bottom: 0; padding: 10px 0 18px; background: linear-gradient(transparent, var(--color-bg) 30%); }
.composer { max-width: 1100px; margin: 0 auto; background: var(--color-surface); border: 1px solid var(--color-border); border-radius: var(--radius-lg); box-shadow: var(--shadow); padding: 10px 12px 8px 16px; }
.composer.disabled { opacity: 0.65; }
.composer textarea { width: 100%; border: none; box-shadow: none; resize: none; padding: 2px 0; background: transparent; font-size: 15px; line-height: 1.6; max-height: 200px; }
.composer-bar { display: flex; align-items: center; gap: 8px; margin-top: 4px; }
.round { width: 32px; height: 32px; padding: 0; justify-content: center; border-radius: 50%; }
.round.stop { background: var(--color-text); border-color: var(--color-text); color: var(--color-bg); }
</style>

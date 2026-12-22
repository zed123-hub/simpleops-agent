<!--
  任务的一次运行：
    顶部：返回任务、状态和结论、怎么触发的；往下滑过标题区以后收成一条固定的窄栏（运行编号、状态和结论都还在），
          鼠标停上去展开概要，点一下固定展开（见 StickyBar）；
    概要（RunSummary）：用量（轮数、token、耗时、工具调用和白查）、用到的技能和版本；通知结果；
    事件触发的运行另有一块“触发这次运行的事件”：事件原文（交给 Agent 当线索的内容），故障类可以打开那条故障；
    运行对话：Agent 收到的任务说明（默认收起）和它的调查过程、结论（和普通对话一样带工作步骤、来源和“子 Agent”按钮）。
    运行结束后可以在下面继续追问（全队共享，一次答一个；回答途中能补充、能答询问卡片）；运行中每 4 秒刷新，跑完自动载入对话。
-->
<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { getTask, getTaskRun } from '../../api/endpoints'
import type { Task, TaskRun } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { scopeNav } from '../../shared/scopes'
import EnvTag from '../../shared/ui/EnvTag.vue'
import Icon from '../../shared/ui/Icon.vue'
import StickyBar from '../../shared/ui/StickyBar.vue'
import FollowUpBox from '../chat/FollowUpBox.vue'
import MessageItem from '../chat/MessageItem.vue'
import { useChat } from '../chat/useChat'
import { followBlocked } from '../collab/state'
import TeamButton from '../collab/TeamButton.vue'
import { eventKindText, eventLink, runActive, runStatusClass, runStatusText, runTriggerText, verdictClass, verdictText } from './labels'
import RunSummary from './RunSummary.vue'

const props = defineProps<{ taskId: number; runId: number; timezone: string }>()
const emit = defineEmits<{ back: []; list: [] }>()

const task = ref<Task | null>(null)
const run = ref<TaskRun | null>(null)
const error = ref('')
const { messages, sending, stopping, canStop, progress, turn, error: chatError, load, ask, stop, detach, interject } = useChat()
let timer: number | undefined
let loadedConversation = 0

const active = computed(() => runActive(run.value))
const canAsk = computed(() => !!run.value?.conversation_id && !active.value)
const composerHint = computed(() => {
  if (!run.value) return ''
  if (active.value) return t('任务正在运行，跑完后可以继续追问')
  if (!run.value.conversation_id) return t('这次运行没有对话')
  if (sending.value && !canStop.value && turn.value?.asked_by) return t('正在回答 {asked_by} 的问题，答完才能继续问', { asked_by: turn.value.asked_by })
  return ''
})
followBlocked(() => composerHint.value)
const event = computed(() => run.value?.event_data ?? null)
const eventPage = computed(() => eventLink(run.value?.event_ref))
/** 标题下面的标签：状态、结论、怎么触发的（标题区和窄栏共用） */
const badges = computed(() => {
  const r = run.value
  if (!r) return []
  const list = [{ text: runStatusText[r.status] ?? r.status, cls: runStatusClass[r.status] ?? '' }]
  if (r.verdict) list.push({ text: t('结论：{v}', { v: verdictText[r.verdict] }), cls: verdictClass[r.verdict] ?? '' })
  list.push({ text: runTriggerText[r.trigger] ?? r.trigger, cls: '' })
  return list
})

async function refresh() {
  try {
    const wasActive = active.value
    const [r, tk] = await Promise.all([getTaskRun(props.taskId, props.runId), task.value ? Promise.resolve(null) : getTask(props.taskId)])
    run.value = r
    if (tk) {
      task.value = tk.task
      scopeNav.follow(tk.task)
    }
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
onBeforeUnmount(() => window.clearTimeout(timer))

/** 追问；自己问的还在回答时是补充一句 */
async function send(text: string): Promise<boolean> {
  if (!canAsk.value || !run.value?.conversation_id) return false
  const accepted = sending.value ? await interject(text) : await ask(run.value.conversation_id, text)
  scrollToBottom()
  return accepted
}

const scroller = ref<HTMLElement | null>(null)
/** 标题区（运行编号和标签）：滑过去以后，顶部窄栏接着显示运行编号、状态和结论（见 StickyBar） */
const head = ref<HTMLElement | null>(null)
async function scrollToBottom() {
  await nextTick()
  if (sending.value || messages.value.length > 2) scroller.value?.scrollTo({ top: scroller.value.scrollHeight })
}
watch(progress, () => {
  if (sending.value) scrollToBottom()
})
</script>

<template>
  <div ref="scroller" class="page">
    <div class="page-inner">
      <StickyBar
        :scroller="scroller"
        :head="head"
        :ready="!!run"
        :reset-key="runId"
        :top-label="event ? t('回到顶部看触发这次运行的事件') : ''"
      >
        <!-- 窄栏接上以后，路径最后一节“运行 #N”变成可以展开概要的标题 -->
        <template #crumb="{ active }">
          <button class="plain small" @click="emit('list')"><Icon name="arrow-left" :size="14" /> {{ t('任务列表') }}</button>
          <span class="muted small">/</span>
          <button class="plain small crumb-shrink" :title="task ? tb(task.name) : undefined" @click="emit('back')">
            {{ task ? tb(task.name) : t('任务 #{id}', { id: taskId }) }}
          </button>
          <span class="muted small">/<template v-if="!active"> {{ t('运行 #{id}', { id: runId }) }}</template></span>
        </template>
        <template v-if="run" #title>{{ t('运行 #{id}', { id: runId }) }}</template>
        <template v-if="run && task" #title-extra><span class="muted small">{{ tb(task.name) }}</span></template>
        <template v-if="run" #badges>
          <EnvTag v-if="task" :env="task.environment" /><span v-for="b in badges" :key="b.text" class="badge" :class="b.cls">{{ b.text }}</span>
        </template>
        <template v-if="run" #panel>
          <RunSummary :run="run" :timezone="timezone" :active="active" compact />
          <div v-if="event" class="panel-event">
            <span class="muted small">{{ t('触发这次运行的事件') }}</span>
            <span class="badge">{{ eventKindText[event.kind] ?? event.kind }}</span>
            <span class="event-name">{{ event.title }}</span>
          </div>
        </template>
      </StickyBar>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="run">
        <header ref="head" class="head">
          <h2>{{ t('{name} · 运行 #{id}', { name: tb(task?.name), id: run.id }) }}</h2>
          <div class="badges">
            <EnvTag v-if="task" :env="task.environment" /><span v-for="b in badges" :key="b.text" class="badge" :class="b.cls">{{ b.text }}</span>
          </div>
        </header>

        <RunSummary :run="run" :timezone="timezone" :active="active" />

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

        <h3>{{ t('运行对话') }}<TeamButton v-if="run.conversation_id" :conversation-id="run.conversation_id" /></h3>
        <div class="conversation">
          <template v-for="(message, index) in messages" :key="message.id">
            <!-- 第一条是程序按任务写的说明，比较长，默认收起 -->
            <details v-if="index === 0 && message.role === 'user'" class="task">
              <summary class="muted small">{{ t('Agent 收到的任务说明（按任务内容自动生成，点开查看）') }}</summary>
              <pre>{{ message.content }}</pre>
            </details>
            <MessageItem
              v-else
              :message="message"
              :running="sending && index === messages.length - 1"
              :timezone="timezone"
              :conversation-id="run.conversation_id"
              show-asker
            />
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

    <FollowUpBox
      v-if="run && run.conversation_id"
      :can-ask="canAsk"
      :hint="composerHint"
      :example="t('继续追问，例如：vm-01 的磁盘是哪个目录涨得最快？')"
      :sending="sending"
      :can-stop="canStop"
      :stopping="stopping"
      :send="send"
      @stop="stop"
    />
  </div>
</template>

<style scoped>
.page { display: flex; flex-direction: column; padding-bottom: 0; }
.page-inner { width: 100%; flex: 1; }
.head { margin-bottom: 14px; }
.head h2 { margin-bottom: 8px; line-height: 1.4; }
.badges { display: flex; gap: 6px; flex-wrap: wrap; }
/* 窄栏面板里的触发事件（窄栏本身的样式在 StickyBar） */
.panel-event { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; margin-top: 10px; padding-top: 8px; border-top: 1px solid var(--color-border); }
.panel-event .event-name { overflow-wrap: anywhere; }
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
</style>

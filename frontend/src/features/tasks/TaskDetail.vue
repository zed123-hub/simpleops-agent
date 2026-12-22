<!--
  一个任务的详情：
    顶部：返回列表、名称、状态；按钮 试跑 / 启用 / 暂停 / 立即运行一次 / 编辑 / 删除（运维以上角色，见 TaskActions）；
          往下滑过标题区以后收成一条固定的窄栏（名称、状态、按钮都还在），鼠标停上去展开概要，点一下固定展开（见 StickyBar）；
    待试跑的定时任务、事件任务顶部提示先试跑再启用（事件任务试跑用最近一次符合条件的事件，没有就用样例）；
    内置任务“新故障自动调查”不能试跑、不能立即运行、不能删除，只能改上限、暂停和启用；
    概要：怎么触发、下次运行、通知（什么时候 + 发到哪些渠道）、技能、上限、谁建的；要做的事和结果格式原文；
    运行记录：最近 50 次，点一行看那次运行的对话。有运行在排队或进行中时每 4 秒刷新。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { deleteTask, getTask, listSkills, listTasks, taskAction } from '../../api/endpoints'
import type { Scope, Skill, Task, TaskItem, TaskRun } from '../../api/types'
import { splitError } from '../../shared/errors'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { scopeNav } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import EnvTag from '../../shared/ui/EnvTag.vue'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import StickyBar from '../../shared/ui/StickyBar.vue'
import { taskHelp } from './help'
import {
  describeEvent,
  runActive,
  runStatusClass,
  runStatusText,
  runTriggerText,
  statusClass,
  statusText,
  triggerSummary,
  triggerText,
  usageText,
  verdictClass,
  verdictText,
} from './labels'
import { loadNotifyChoices } from './notifyChoices'
import TaskActions from './TaskActions.vue'
import TaskEditor from './TaskEditor.vue'
import TaskSummary from './TaskSummary.vue'

const props = defineProps<{ id: number; scope: Scope; timezone: string }>()
const emit = defineEmits<{ back: []; openRun: [runId: number] }>()

// 通知渠道的名字（“发到哪里”显示用），有缓存
loadNotifyChoices()

const task = ref<Task | null>(null)
const runs = ref<TaskRun[]>([])
const skills = ref<Skill[]>([])
const error = ref('')
const busy = ref(false)
const showEditor = ref(false)
const confirmDelete = ref(false)
let timer: number | undefined

const anyActive = computed(() => runs.value.some((r) => runActive(r)))
const isEvent = computed(() => task.value?.trigger_kind === 'event')
const builtin = computed(() => !!task.value?.builtin)
/** 同一环境的任务（编辑事件条件选“别的任务”、显示任务名用） */
const siblings = ref<TaskItem[]>([])
const trigger = computed(() => {
  const tk = task.value
  if (!tk) return ''
  if (tk.trigger_kind === 'event' && tk.event_spec?.kind === 'task_finished') {
    return describeEvent(tk.event_spec, { task: siblings.value.find((x) => x.id === tk.event_spec?.task_id)?.name })
  }
  return triggerSummary(tk, props.timezone)
})
/** 名称下面的标签：状态、触发方式、内置（标题区和窄栏共用） */
const badges = computed(() => {
  const tk = task.value
  if (!tk) return []
  const list = [
    { text: statusText[tk.status] ?? tk.status, cls: statusClass[tk.status] ?? '' },
    { text: triggerText[tk.trigger_kind], cls: '' },
  ]
  if (tk.builtin) list.push({ text: t('内置'), cls: '' })
  return list
})
const skillNames = computed(() =>
  (task.value?.skill_ids ?? []).map((id) => skills.value.find((s) => s.id === id)?.name ?? t('技能 #{id}（已删除）', { id })),
)

async function refresh() {
  try {
    const res = await getTask(props.id)
    if (!task.value) scopeNav.follow(res.task)
    task.value = res.task
    runs.value = res.runs
    error.value = ''
  } catch (e) {
    error.value = (e as Error).message
  }
  window.clearTimeout(timer)
  if (anyActive.value) timer = window.setTimeout(refresh, 4000)
}

watch(
  () => props.id,
  () => {
    task.value = null
    runs.value = []
    refresh()
  },
  { immediate: true },
)
listSkills()
  .then((res) => (skills.value = res.skills))
  .catch(() => undefined)
watch(
  () => props.scope,
  () =>
    listTasks(props.scope)
      .then((res) => (siblings.value = res.tasks))
      .catch(() => undefined),
  { immediate: true },
)
onBeforeUnmount(() => window.clearTimeout(timer))

const scroller = ref<HTMLElement | null>(null)
/** 标题区（名称和标签）：滑过去以后，顶部窄栏接着显示名称、状态和按钮（见 StickyBar） */
const head = ref<HTMLElement | null>(null)

async function act(action: 'trial' | 'run' | 'enable' | 'pause') {
  busy.value = true
  try {
    const res = await taskAction(props.id, action)
    const done: Record<typeof action, string> = {
      trial: t('已开始试跑（不发通知），跑完点开看结果'),
      run: t('已开始运行'),
      enable: t('已启用'),
      pause: t('已暂停，不再自动运行'),
    }
    toast(done[action])
    if (res.run && action !== 'enable' && action !== 'pause') emit('openRun', res.run.id)
    else await refresh()
  } catch (e) {
    toast((e as Error).message)
    await refresh()
  } finally {
    busy.value = false
  }
}

async function remove() {
  busy.value = true
  try {
    await deleteTask(props.id)
    toast(t('任务已删除'))
    confirmDelete.value = false
    emit('back')
  } catch (e) {
    toast((e as Error).message)
  } finally {
    busy.value = false
  }
}

function onSaved(saved: Task) {
  showEditor.value = false
  task.value = saved
  refresh()
}
</script>

<template>
  <div ref="scroller" class="page">
    <div class="page-inner">
      <StickyBar :scroller="scroller" :head="head" :ready="!!task" :reset-key="id">
        <template #crumb>
          <button class="plain small" @click="emit('back')"><Icon name="arrow-left" :size="14" /> {{ t('任务列表') }}</button>
          <span class="muted small">/ #{{ id }}</span>
        </template>
        <template v-if="task" #title>{{ tb(task.name) }}</template>
        <template v-if="task" #badges>
          <EnvTag :env="task.environment" /><span v-for="b in badges" :key="b.text" class="badge" :class="b.cls">{{ b.text }}</span>
        </template>
        <template v-if="task" #actions>
          <TaskActions :task="task" :runs="runs" :busy="busy" compact @act="act" @edit="showEditor = true" @remove="confirmDelete = true" />
        </template>
        <template v-if="task" #panel>
          <TaskSummary :task="task" :timezone="timezone" :trigger="trigger" :skill-names="skillNames" compact />
        </template>
      </StickyBar>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="task">
        <header ref="head" class="head">
          <div class="title-block">
            <h2>{{ tb(task.name) }}</h2>
            <div class="badges">
              <EnvTag :env="task.environment" /><span v-for="b in badges" :key="b.text" class="badge" :class="b.cls">{{ b.text }}</span>
            </div>
          </div>
          <TaskActions :task="task" :runs="runs" :busy="busy" @act="act" @edit="showEditor = true" @remove="confirmDelete = true" />
        </header>

        <p v-if="builtin" class="banner">
          {{ task.status === 'paused'
            ? t('这个内置任务已暂停：这个环境的新故障不再自动调查（照样建故障、发“新故障”通知），需要时在故障页面点“开始调查”。')
            : t('这是每个环境自带的任务：新故障建好后自动调查一次。不能删除，只能改上限和每天最多次数，或者暂停。') }}
          <HelpTip :text="taskHelp.builtin" />
        </p>
        <p v-else-if="task.status === 'trial' && isEvent" class="banner">
          {{ t('这个事件任务还没启用：先点“试跑”，用最近一次符合条件的事件跑一次（还没有这类事件就用样例，试跑不发通知），满意了再点“启用”。') }}
          <HelpTip :text="taskHelp.trial" />
        </p>
        <p v-else-if="task.status === 'trial'" class="banner">
          {{ t('这个定时任务还没启用：先点“试跑”看看结果（试跑不发通知），满意了再点“启用”。') }}
          <HelpTip :text="taskHelp.trial" />
        </p>

        <TaskSummary :task="task" :timezone="timezone" :trigger="trigger" :skill-names="skillNames" />

        <h3>{{ t('运行记录') }}</h3>
        <div class="card table-card">
          <table>
            <thead>
              <tr>
                <th>{{ t('运行') }}</th><th>{{ t('状态') }}</th><th>{{ t('结论') }}</th><th>{{ t('用量') }}</th><th>{{ t('通知') }}</th><th>{{ t('时间') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="run in runs" :key="run.id" class="clickable" @click="emit('openRun', run.id)">
                <td class="wide">
                  <a href="#" @click.prevent>#{{ run.id }} {{ runTriggerText[run.trigger] ?? run.trigger }}</a>
                  <div class="muted small">{{ tb(run.trigger_detail) }}</div>
                </td>
                <td class="nowrap">
                  <span class="badge" :class="runStatusClass[run.status]">{{ runStatusText[run.status] ?? run.status }}</span>
                  <div v-if="run.error" class="muted small err" :title="splitError(run.error).reason">{{ splitError(run.error).reason }}</div>
                </td>
                <td><span v-if="run.verdict" class="badge" :class="verdictClass[run.verdict]">{{ verdictText[run.verdict] }}</span></td>
                <td class="nowrap muted small">{{ usageText(run) }}</td>
                <td class="muted small notify" :title="tb(run.notify_result)">{{ tb(run.notify_result) || (run.trigger === 'trial' ? t('试跑不通知') : '') }}</td>
                <td class="nowrap muted small">{{ formatTime(run.created_at, timezone) }}</td>
              </tr>
            </tbody>
          </table>
          <p v-if="!runs.length" class="empty-state muted">{{ t('还没有运行过。') }}</p>
        </div>
      </template>
    </div>

    <TaskEditor
      v-if="showEditor && task"
      :scope="scope"
      :timezone="timezone"
      :defaults="{ max_iterations: task.max_iterations, max_tokens: task.max_tokens, timeout_minutes: task.timeout_minutes, daily_limit: task.daily_limit }"
      :task="task"
      :tasks="siblings"
      @close="showEditor = false"
      @saved="onSaved"
    />
    <Modal v-if="confirmDelete && task" :title="t('删除任务')" width="440px" @close="confirmDelete = false">
      <p>{{ t('删除任务「{name}」？它的运行记录和运行对话会一起删掉，不能恢复。', { name: task.name }) }}</p>
      <template #footer>
        <button @click="confirmDelete = false">{{ t('取消') }}</button>
        <button class="primary danger" :disabled="busy" @click="remove">{{ t('删除') }}</button>
      </template>
    </Modal>
  </div>
</template>

<style scoped>
.head { display: flex; align-items: flex-start; gap: 16px; margin-bottom: 14px; flex-wrap: wrap; }
.title-block { flex: 1; min-width: 260px; }
.head h2 { margin-bottom: 8px; line-height: 1.4; }
.badges { display: flex; gap: 6px; flex-wrap: wrap; }
.banner { display: flex; align-items: center; gap: 4px; }
tr.clickable { cursor: pointer; }
tr.clickable:hover td { background: var(--color-surface-2); }
.err, .notify { max-width: 260px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.err { color: var(--color-error); }
.empty-state { padding: 24px 16px; text-align: center; margin: 0; }
button.primary.danger { background: var(--color-error); border-color: var(--color-error); color: #fff; }
</style>

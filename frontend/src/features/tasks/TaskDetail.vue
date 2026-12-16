<!--
  一个任务的详情：
    顶部：返回列表、名称、状态；按钮 试跑 / 启用 / 暂停 / 立即运行一次 / 编辑 / 删除（运维以上角色）；
    待试跑的定时任务、事件任务顶部提示先试跑再启用（事件任务试跑用最近一次符合条件的事件，没有就用样例）；
    内置任务“新故障自动调查”不能试跑、不能立即运行、不能删除，只能改上限、暂停和启用；
    概要：怎么触发、下次运行、通知、技能、上限、谁建的；要做的事和结果格式原文；
    运行记录：最近 50 次，点一行看那次运行的对话。有运行在排队或进行中时每 4 秒刷新。
-->
<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { deleteTask, getTask, listSkills, listTasks, taskAction } from '../../api/endpoints'
import type { Scope, Skill, Task, TaskItem, TaskRun } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { formatTime } from '../../shared/markdown'
import { canOperate } from '../../shared/me'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { taskHelp } from './help'
import {
  describeEvent,
  notifyText,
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
import TaskEditor from './TaskEditor.vue'

const props = defineProps<{ id: number; scope: Scope; timezone: string }>()
const emit = defineEmits<{ back: []; openRun: [runId: number] }>()

const task = ref<Task | null>(null)
const runs = ref<TaskRun[]>([])
const skills = ref<Skill[]>([])
const error = ref('')
const busy = ref(false)
const showEditor = ref(false)
const confirmDelete = ref(false)
let timer: number | undefined

const anyActive = computed(() => runs.value.some((r) => runActive(r)))
const trialRun = computed(() => runs.value.find((r) => r.id === task.value?.trial_run_id) ?? null)
const isSchedule = computed(() => task.value?.trigger_kind === 'schedule')
const isEvent = computed(() => task.value?.trigger_kind === 'event')
const builtin = computed(() => !!task.value?.builtin)
/** 需要先试跑再启用的：定时任务和事件任务（内置任务除外） */
const needsTrial = computed(() => (isSchedule.value || isEvent.value) && !builtin.value)
const canTrial = computed(() => needsTrial.value)
const canEnable = computed(() => {
  const tk = task.value
  if (!tk) return false
  if (needsTrial.value) return tk.status === 'trial' || tk.status === 'paused'
  return tk.status === 'paused'
})
const enableBlocked = computed(() => {
  const tk = task.value
  if (!tk || !needsTrial.value || tk.status !== 'trial') return ''
  if (!trialRun.value) return t('先试跑一次，看过结果再启用')
  if (runActive(trialRun.value)) return t('试跑还没跑完')
  if (trialRun.value.status === 'failed' || trialRun.value.status === 'skipped') return t('最近一次试跑没有成功，改好后再试跑')
  return ''
})
const canRunNow = computed(() => !!task.value && !builtin.value && !(needsTrial.value && task.value.status === 'trial'))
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
const skillNames = computed(() =>
  (task.value?.skill_ids ?? []).map((id) => skills.value.find((s) => s.id === id)?.name ?? t('技能 #{id}（已删除）', { id })),
)

async function refresh() {
  try {
    const res = await getTask(props.id)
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
  <div class="page">
    <div class="page-inner">
      <nav class="crumb">
        <button class="plain small" @click="emit('back')"><Icon name="arrow-left" :size="14" /> {{ t('任务列表') }}</button>
        <span class="muted small">/ #{{ id }}</span>
      </nav>

      <p v-if="error" class="banner error">{{ error }}</p>

      <template v-if="task">
        <header class="head">
          <div class="title-block">
            <h2>{{ tb(task.name) }}</h2>
            <div class="badges">
              <span class="badge" :class="statusClass[task.status]">{{ statusText[task.status] ?? task.status }}</span>
              <span class="badge">{{ triggerText[task.trigger_kind] }}</span>
              <span v-if="builtin" class="badge">{{ t('内置') }}</span>
            </div>
          </div>
          <div v-if="canOperate" class="actions">
            <button v-if="canTrial" class="plain" :disabled="busy || anyActive" :title="t('和正式运行一样，只是不发通知')" @click="act('trial')">
              <Icon name="refresh" /> {{ t('试跑') }}
            </button>
            <button v-if="canRunNow" class="plain" :disabled="busy || anyActive" @click="act('run')"><Icon name="send" /> {{ t('立即运行一次') }}</button>
            <button v-if="task.status === 'enabled'" class="plain" :disabled="busy" @click="act('pause')"><Icon name="stop" /> {{ t('暂停') }}</button>
            <button v-if="canEnable" class="primary" :disabled="busy || !!enableBlocked" :title="enableBlocked" @click="act('enable')">
              <Icon name="check" /> {{ t('启用') }}
            </button>
            <button class="plain" :disabled="busy" @click="showEditor = true"><Icon name="edit" /> {{ t('编辑') }}</button>
            <button v-if="!builtin" class="plain danger" :disabled="busy" :title="t('删除任务')" @click="confirmDelete = true"><Icon name="trash" /></button>
          </div>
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

        <section class="card summary">
          <dl>
            <div><dt>{{ t('触发') }}</dt><dd>{{ trigger }} <HelpTip v-if="isEvent" :text="taskHelp.event" /></dd></div>
            <div>
              <dt>{{ t('下次运行') }}</dt>
              <dd>
                <template v-if="isEvent">
                  <span class="muted">{{ task.status === 'enabled' ? t('事件发生时') : task.status === 'trial' ? t('试跑并启用后开始') : t('已暂停') }}</span>
                </template>
                <template v-else-if="task.next_run_at">{{ formatTime(task.next_run_at, timezone) }}</template>
                <span v-else class="muted">{{ task.status === 'trial' ? t('试跑并启用后开始') : task.status === 'paused' ? t('已暂停') : '—' }}</span>
              </dd>
            </div>
            <div v-if="builtin"><dt>{{ t('通知') }}</dt><dd>{{ t('按通知规则里的“调查完成”发送') }}</dd></div>
            <div v-else><dt>{{ t('通知') }}</dt><dd>{{ notifyText[task.notify_mode] }} <HelpTip :text="taskHelp.notify" /></dd></div>
            <div><dt>{{ t('技能') }}</dt><dd>{{ skillNames.length ? skillNames.join(t('、')) : t('不固定加载技能') }}</dd></div>
            <div>
              <dt>{{ t('上限') }}</dt>
              <dd>
                {{ t('{it} 轮、{tok} token、{min} 分钟', { it: task.max_iterations, tok: task.max_tokens.toLocaleString(), min: task.timeout_minutes }) +
                  (isSchedule || isEvent ? t('，每天最多 {n} 次', { n: task.daily_limit }) : '') }}
              </dd>
            </div>
            <div v-if="task.cross_env"><dt>{{ t('环境') }}</dt><dd>{{ t('允许查别的环境（环境比对）') }}</dd></div>
            <div><dt>{{ t('建立') }}</dt><dd>{{ t('{who}，{time}', { who: tb(task.created_by), time: formatTime(task.created_at, timezone) }) }}</dd></div>
            <div v-if="task.updated_by && task.updated_at !== task.created_at">
              <dt>{{ t('最近修改') }}</dt><dd>{{ t('{who}，{time}', { who: task.updated_by, time: formatTime(task.updated_at, timezone) }) }}</dd>
            </div>
          </dl>
          <div class="text">
            <div class="muted small">{{ t('要做的事') }}</div>
            <p>{{ tb(task.instructions) }}</p>
          </div>
          <div v-if="task.result_format" class="text">
            <div class="muted small">{{ t('结果格式') }}</div>
            <p>{{ task.result_format }}</p>
          </div>
        </section>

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
                  <div v-if="run.error" class="muted small err" :title="tb(run.error)">{{ tb(run.error) }}</div>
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
.crumb { display: flex; align-items: center; gap: 6px; margin-bottom: 10px; }
.crumb button { padding: 3px 8px; }
.head { display: flex; align-items: flex-start; gap: 16px; margin-bottom: 14px; flex-wrap: wrap; }
.title-block { flex: 1; min-width: 260px; }
.head h2 { margin-bottom: 8px; line-height: 1.4; }
.badges { display: flex; gap: 6px; flex-wrap: wrap; }
.actions { display: flex; gap: 8px; flex-wrap: wrap; }
.banner { display: flex; align-items: center; gap: 4px; }
.summary { padding: 12px 16px; margin-bottom: 16px; }
dl { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 8px 24px; margin: 0; }
dl > div { display: flex; gap: 10px; min-width: 0; }
dt { flex: none; width: 64px; color: var(--color-text-muted); font-size: 13px; }
dd { margin: 0; min-width: 0; overflow-wrap: anywhere; font-size: 13.5px; display: inline-flex; align-items: center; gap: 4px; flex-wrap: wrap; }
.text { margin-top: 12px; padding-top: 10px; border-top: 1px solid var(--color-border); }
.text p { margin: 4px 0 0; white-space: pre-wrap; line-height: 1.7; }
tr.clickable { cursor: pointer; }
tr.clickable:hover td { background: var(--color-surface-2); }
.err, .notify { max-width: 260px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.err { color: var(--color-error); }
.empty-state { padding: 24px 16px; text-align: center; margin: 0; }
button.danger { color: var(--color-error); }
button.primary.danger { background: var(--color-error); border-color: var(--color-error); color: #fff; }
</style>

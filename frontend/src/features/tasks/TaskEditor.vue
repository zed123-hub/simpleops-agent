<!--
  新建 / 修改任务的弹窗。
    名称、要做的事、结果格式、技能；
    触发方式：定时（规则 + 下 3 次运行时间预览，按环境时区）、一次性（立即 / 指定时间）
      或事件触发（新故障 / 恢复后又发生 / 已解决 / 别的任务跑完 / 外部 job 推送）；改的时候不能换触发方式；
    通知：什么时候通知 + 发到哪里（勾哪些渠道，见 TaskNotifyTargets.vue；新建时默认勾网页提醒）；
    运行上限（轮数、token、时长、每天最多次数）：和上面几栏一样带标题，平时只显示现在的值，点“修改”展开输入框。
  一句话起草的草稿也用这个弹窗打开（draft 带模型的说明和还要改的地方），保存前人核对。
  内置任务“新故障自动调查”也用它改，但只能改上限和每天次数。
-->
<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { createTask, listSkills, listTaskHooks, previewSchedule, updateTask } from '../../api/endpoints'
import type { ScheduleEvery, Scope, Skill, Task, TaskDefaults, TaskEventSpec, TaskHook, TaskInput, TaskRun, TaskSchedule } from '../../api/types'
import { t, tb } from '../../shared/i18n'
import { modelState } from '../../shared/models'
import { knownScopes } from '../../shared/scopes'
import { toast } from '../../shared/toast'
import HelpTip from '../../shared/ui/HelpTip.vue'
import Icon from '../../shared/ui/Icon.vue'
import Modal from '../../shared/ui/Modal.vue'
import { taskHelp } from './help'
import { inboxChoiceId, notifyChoices } from './notifyChoices'
import TaskNotifyTargets from './TaskNotifyTargets.vue'
import {
  dailyLimitWarning,
  eventKindOptions,
  fromLocalInput,
  inputFromTask,
  jobStatusOptions,
  limitsText,
  notifyText,
  runsPerDay,
  severityOptions,
  toLocalInput,
  UNLIMITED_TOKENS,
  weekdayOptions,
  zonedText,
} from './labels'

const props = defineProps<{
  scope: Scope
  timezone: string
  defaults: TaskDefaults
  /** 修改时传任务；新建时为空 */
  task?: Task | null
  /** 一句话起草的草稿（新建时） */
  draft?: { input: TaskInput; note: string; issue?: string } | null
  /** 同一环境的任务（“别的任务跑完”时选哪个任务） */
  tasks?: Task[]
}>()
const emit = defineEmits<{ close: []; saved: [task: Task, run: TaskRun | null] }>()

const editing = computed(() => !!props.task)
/** 内置任务只能改上限和每天次数 */
const builtin = computed(() => !!props.task?.builtin)

function blankInput(): TaskInput {
  return {
    name: '',
    instructions: '',
    result_format: '',
    skill_ids: [],
    trigger_kind: 'schedule',
    schedule: { every: 'day', time: '09:00' },
    run_at: null,
    max_iterations: props.defaults.max_iterations,
    max_tokens: props.defaults.max_tokens,
    timeout_minutes: props.defaults.timeout_minutes,
    notify_mode: 'abnormal',
    daily_limit: props.defaults.daily_limit,
  }
}

/** 运行上限的输入框展开了没有（默认收起，只显示现在的值） */
const showLimits = ref(false)

/** “最多 token”输入框：空着就是不限（填 0 也当不限） */
const tokenCap = computed({
  get: () => (form.max_tokens > 0 ? form.max_tokens : ''),
  set: (v: number | string) => (form.max_tokens = Number(v) > 0 ? Number(v) : UNLIMITED_TOKENS),
})
/** 不限 token 时的提醒：任务用默认模型和查询模型，都是本地的就不用提醒 */
const noCapHint = computed(() =>
  form.max_tokens <= 0 && modelState.profiles.some((p) => (p.is_default || p.is_query) && !p.local)
    ? t('没有 token 上限：一次运行用多少只看轮数和时长。模型按 token 收费的话，可能花掉很多。')
    : '',
)

/** 同一项目还有几个别的环境（只有一个环境时不显示“允许查别的环境”） */
const otherEnvs = computed(() => knownScopes.value.filter((s) => s.project_id === props.scope.project_id && s.environment !== props.scope.environment).length)

/** 表单内容：修改时取任务现在的内容，草稿取草稿，否则用默认值；空着的上限补默认值 */
const form = reactive<TaskInput>(initialInput())
function initialInput(): TaskInput {
  const base = blankInput()
  const from = props.task ? inputFromTask(props.task) : props.draft?.input
  if (!from) return base
  return {
    ...base,
    ...from,
    skill_ids: [...(from.skill_ids ?? [])],
    schedule: from.schedule ? { ...from.schedule, weekdays: from.schedule.weekdays ? [...from.schedule.weekdays] : undefined } : base.schedule,
    run_at: from.run_at ?? null,
    max_iterations: from.max_iterations || base.max_iterations,
    max_tokens: from.max_tokens || base.max_tokens,
    timeout_minutes: from.timeout_minutes || base.timeout_minutes,
    daily_limit: from.daily_limit || Math.max(base.daily_limit, from.schedule ? runsPerDay(from.schedule) : 0),
    notify_mode: from.notify_mode || base.notify_mode,
    notify_targets: from.notify_targets?.map((x) => ({ channel_id: x.channel_id, recipients: [...x.recipients] })),
  }
}

// —— 通知发到哪里 ——
// 新建（含一句话起草的草稿）时还没选过：渠道列表读到后默认勾上网页提醒（停用了就一个不勾）。
// 渠道列表读不到时保持不传，后端按同样的默认处理。
watch(
  notifyChoices,
  () => {
    if (form.notify_targets !== undefined || !notifyChoices.value.length) return
    const inbox = notifyChoices.value.find((c) => c.id === inboxChoiceId())
    form.notify_targets = inbox?.enabled ? [{ channel_id: inbox.id, recipients: [] }] : []
  },
  { immediate: true },
)
const schedule = reactive<TaskSchedule>({ every: 'day', time: '09:00', weekdays: [1, 2, 3, 4, 5], day: 1, hours: 6, ...(form.schedule ?? {}) })

// —— 每天最多次数跟着定时规则走 ——
// 选“每 1 小时”一天要跑 24 次，默认的 20 次不够：换规则时自动调到够用，换回来再还原。人自己改过次数就不再动它，只提醒。
const limitTouched = ref(false)
let raisedFrom = 0
watch(
  () => (form.trigger_kind === 'schedule' ? runsPerDay(schedule) : 0),
  (n) => {
    if (limitTouched.value) return
    if (raisedFrom) form.daily_limit = raisedFrom
    raisedFrom = 0
    if (n > form.daily_limit) {
      raisedFrom = form.daily_limit
      form.daily_limit = n
    }
  },
)
const limitWarning = computed(() => (form.trigger_kind === 'schedule' ? dailyLimitWarning(schedule, Number(form.daily_limit)) : ''))
function raiseLimit() {
  form.daily_limit = runsPerDay(schedule)
}

// —— 事件触发 ——
const eventSpec = reactive<Required<TaskEventSpec>>({
  kind: 'incident_new', min_severity: 'warning', alert_name: '', task_id: 0, on: 'abnormal', hook_id: '', job_status: 'failed',
  ...(form.event_spec ?? {}),
} as Required<TaskEventSpec>)
const isIncidentEvent = computed(() => ['incident_new', 'incident_refire', 'incident_resolved'].includes(eventSpec.kind))
/** “别的任务跑完”能选的任务：同一环境的普通任务，不含自己 */
const taskChoices = computed(() => (props.tasks ?? []).filter((x) => !x.builtin && x.id !== props.task?.id))
const hooks = ref<TaskHook[]>([])
const hooksError = ref('')
async function loadHooks() {
  try {
    hooks.value = (await listTaskHooks(props.scope)).hooks
    if (!eventSpec.hook_id && hooks.value.length) eventSpec.hook_id = hooks.value[0].hook_id
  } catch (e) {
    hooksError.value = (e as Error).message
  }
}
watch(
  () => [form.trigger_kind, eventSpec.kind],
  () => {
    if (form.trigger_kind === 'event' && eventSpec.kind === 'job' && !hooks.value.length && !hooksError.value) loadHooks()
    if (form.trigger_kind === 'event' && eventSpec.kind === 'task_finished' && !eventSpec.task_id && taskChoices.value.length) {
      eventSpec.task_id = taskChoices.value[0].id
    }
  },
  { immediate: true },
)
/** 提交给后端的事件条件：只带这种事件用得到的字段 */
function cleanEvent(): TaskEventSpec {
  const sp: TaskEventSpec = { kind: eventSpec.kind }
  if (isIncidentEvent.value) {
    sp.min_severity = eventSpec.min_severity
    sp.alert_name = eventSpec.alert_name.trim()
  } else if (sp.kind === 'task_finished') {
    sp.task_id = Number(eventSpec.task_id) || 0
    sp.on = eventSpec.on
  } else if (sp.kind === 'job') {
    sp.hook_id = eventSpec.hook_id
    sp.job_status = eventSpec.job_status
  }
  return sp
}

/** 一次性：立即运行还是指定时间 */
const onceMode = ref<'now' | 'at'>(form.run_at ? 'at' : 'now')
const runAtInput = ref(form.run_at ? toLocalInput(form.run_at, props.timezone) : defaultRunAt())
function defaultRunAt(): string {
  const next = new Date(Date.now() + 60 * 60 * 1000)
  next.setMinutes(0, 0, 0)
  return toLocalInput(next.toISOString(), props.timezone)
}

// —— 技能 ——
const skills = ref<Skill[]>([])
const skillsError = ref('')
onMounted(async () => {
  try {
    skills.value = (await listSkills()).skills
  } catch (e) {
    skillsError.value = (e as Error).message
  }
})
function toggleSkill(id: number) {
  form.skill_ids = form.skill_ids.includes(id) ? form.skill_ids.filter((x) => x !== id) : [...form.skill_ids, id]
}
/** 列出的技能：启用的，加上任务已经选了但被停用的（看得到才能取消） */
const skillChoices = computed(() => skills.value.filter((s) => s.enabled || form.skill_ids.includes(s.id)))

// —— 定时规则：规则一改，按环境时区预览下 3 次 ——
const everyOptions: { id: ScheduleEvery; name: string }[] = [
  { id: 'day', name: t('每天') },
  { id: 'week', name: t('每周') },
  { id: 'month_day', name: t('每月几号') },
  { id: 'month_workday', name: t('每月第几个工作日') },
  { id: 'hours', name: t('每隔几小时') },
]
const hourOptions = [1, 2, 3, 4, 6, 8, 12]
const minuteOfHour = computed({
  get: () => Number((schedule.time.split(':')[1] ?? '0')),
  set: (m: number) => (schedule.time = `00:${String(Math.min(59, Math.max(0, m || 0))).padStart(2, '0')}`),
})
function toggleWeekday(d: number) {
  const days = schedule.weekdays ?? []
  schedule.weekdays = (days.includes(d) ? days.filter((x) => x !== d) : [...days, d]).sort((a, b) => a - b)
}
/** 提交给后端的规则：只带这种规则用得到的字段 */
function cleanSchedule(): TaskSchedule {
  const s: TaskSchedule = { every: schedule.every, time: schedule.time }
  if (s.every === 'week') s.weekdays = [...(schedule.weekdays ?? [])]
  if (s.every === 'month_day' || s.every === 'month_workday') s.day = Number(schedule.day) || 1
  if (s.every === 'hours') s.hours = Number(schedule.hours) || 1
  return s
}
const preview = ref<{ text: string; next: string[] } | null>(null)
const previewError = ref('')
let previewTimer: number | undefined
watch(
  () => [form.trigger_kind, JSON.stringify(schedule)],
  () => {
    window.clearTimeout(previewTimer)
    if (form.trigger_kind !== 'schedule') return
    previewTimer = window.setTimeout(async () => {
      try {
        const res = await previewSchedule(props.scope, cleanSchedule())
        preview.value = { text: res.text, next: res.next }
        previewError.value = ''
      } catch (e) {
        preview.value = null
        previewError.value = (e as Error).message
      }
    }, 250)
  },
  { immediate: true },
)

// —— 保存 ——
const saving = ref(false)
const error = ref('')
const saveLabel = computed(() => {
  if (saving.value) return t('保存中…')
  if (editing.value) return t('保存')
  if (form.trigger_kind === 'once' && onceMode.value === 'now') return t('保存并立即运行')
  return t('保存')
})

async function save() {
  error.value = ''
  const body: TaskInput = { ...form, skill_ids: [...form.skill_ids], event_spec: null }
  if (builtin.value) delete body.notify_targets
  if (builtin.value) {
    // 内置任务只交上限和每天次数，别的后端也不会改
  } else if (body.trigger_kind === 'schedule') {
    body.schedule = cleanSchedule()
    body.run_at = null
  } else if (body.trigger_kind === 'event') {
    body.schedule = null
    body.run_at = null
    body.event_spec = cleanEvent()
  } else {
    body.schedule = null
    if (onceMode.value === 'at') {
      const iso = fromLocalInput(runAtInput.value, props.timezone)
      if (!iso) {
        error.value = t('请选择运行时间')
        return
      }
      body.run_at = iso
    } else body.run_at = null
  }
  body.max_iterations = Number(body.max_iterations)
  body.max_tokens = Number(body.max_tokens)
  body.timeout_minutes = Number(body.timeout_minutes)
  body.daily_limit = Number(body.daily_limit)
  saving.value = true
  try {
    if (props.task) {
      const saved = await updateTask(props.task.id, body)
      const rescheduled = props.task.status === 'done' && saved.status === 'enabled' && saved.next_run_at
      if (props.task.status !== 'trial' && saved.status === 'trial') toast(t('已保存。改了要做的事、结果格式、技能、上限、“允许查别的环境”或事件条件，任务回到“待试跑”，请重新试跑后启用'))
      else if (rescheduled) toast(t('已保存，已重新安排在 {time} 运行', { time: zonedText(rescheduled, props.timezone) }))
      else toast(t('已保存'))
      emit('saved', saved, null)
    } else {
      const res = await createTask(props.scope, body)
      if (res.warning) toast(tb(res.warning))
      else if (res.run) toast(t('已保存，正在运行'))
      else if (res.task.status === 'trial') toast(t('已保存。先点“试跑”看看结果，满意了再启用'))
      else toast(t('已保存'))
      emit('saved', res.task, res.run)
    }
  } catch (e) {
    error.value = (e as Error).message
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <Modal :title="builtin ? t('修改内置任务') : editing ? t('修改任务') : t('新建任务')" width="700px" @close="emit('close')">
    <div v-if="builtin && task" class="editor">
      <p class="banner">{{ t('内置任务“新故障自动调查”只能改运行上限和每天最多次数；要停掉自动调查，在任务详情里点“暂停”。') }}</p>
      <p class="muted small">{{ t('故障调查的通知不在这里设置，在 资源管理 › 环境 › 通知规则 里按事件选渠道。') }}</p>
      <div class="text-block">
        <div class="muted small">{{ t('它做的事') }}</div>
        <p>{{ tb(task.instructions) }}</p>
      </div>
      <div class="grid">
        <label class="field"><span>{{ t('最多轮数') }}</span><input v-model.number="form.max_iterations" type="number" min="1" max="50" /></label>
        <label class="field"><span>{{ t('最多 token（留空不限）') }}</span><input v-model="tokenCap" type="number" min="1000" max="500000" step="1000" :placeholder="t('不限')" /></label>
        <label class="field"><span>{{ t('最长分钟') }}</span><input v-model.number="form.timeout_minutes" type="number" min="1" max="60" /></label>
        <label class="field">
          <span>{{ t('每天最多自动调查') }} <HelpTip :text="taskHelp.builtinLimit" /></span>
          <input v-model.number="form.daily_limit" type="number" min="1" max="200" />
        </label>
      </div>
      <p v-if="noCapHint" class="muted small no-cap">{{ noCapHint }}</p>
      <p v-if="error" class="banner error">{{ error }}</p>
    </div>
    <div v-else class="editor">
      <p v-if="draft?.issue" class="banner error">{{ t('草稿还需要改：{issue}', { issue: tb(draft.issue) }) }}</p>
      <p v-if="draft?.note" class="banner">{{ t('Agent 的说明：{note}', { note: draft.note }) }}</p>
      <p v-if="editing && task?.status !== 'trial' && task?.trigger_kind === 'schedule'" class="muted small">
        {{ t('改了要做的事、结果格式、技能、上限或“允许查别的环境”，任务会回到“待试跑”；只改名称、时间和通知不影响。') }}
      </p>
      <p v-if="editing && task?.status !== 'trial' && task?.trigger_kind === 'event'" class="muted small">
        {{ t('改了要做的事、结果格式、技能、上限、“允许查别的环境”或事件条件，任务会回到“待试跑”；只改名称和通知不影响。') }}
      </p>

      <label class="field">
        <span>{{ t('名称') }}</span>
        <input v-model="form.name" maxlength="60" :placeholder="t('例如：每日磁盘巡检、月度资源报告')" />
      </label>

      <label class="field">
        <span>{{ t('要做的事') }} <HelpTip :text="taskHelp.instructions" /></span>
        <textarea
          v-model="form.instructions"
          rows="4"
          maxlength="4000"
          :placeholder="t('例如：检查所有主机的磁盘使用率，超过 80% 算异常，列出最大的几个目录')"
        ></textarea>
      </label>

      <label class="field">
        <span>{{ t('结果格式') }} <HelpTip :text="taskHelp.resultFormat" /></span>
        <textarea v-model="form.result_format" rows="2" maxlength="1000" :placeholder="t('可选，例如：先一句话结论，再按主机列表格')"></textarea>
      </label>

      <div class="field">
        <span>{{ t('技能') }} <HelpTip :text="taskHelp.skills" /></span>
        <p v-if="skillsError" class="error-text small">{{ skillsError }}</p>
        <div v-else-if="skillChoices.length" class="chips">
          <label v-for="s in skillChoices" :key="s.id" class="chip" :class="{ on: form.skill_ids.includes(s.id) }" :title="s.description">
            <input type="checkbox" :checked="form.skill_ids.includes(s.id)" @change="toggleSkill(s.id)" />
            {{ s.name }}<span v-if="!s.enabled" class="muted">{{ t('（已停用）') }}</span>
          </label>
        </div>
        <p v-else class="muted small">{{ t('还没有技能，可以在设定 › 技能里添加。不选技能也能运行。') }}</p>
      </div>

      <div class="field">
        <span>{{ t('触发方式') }}</span>
        <div class="seg">
          <label :class="{ on: form.trigger_kind === 'schedule', off: editing }">
            <input v-model="form.trigger_kind" type="radio" value="schedule" :disabled="editing" /> {{ t('定时') }}
          </label>
          <label :class="{ on: form.trigger_kind === 'once', off: editing }">
            <input v-model="form.trigger_kind" type="radio" value="once" :disabled="editing" /> {{ t('一次性') }}
          </label>
          <label :class="{ on: form.trigger_kind === 'event', off: editing }">
            <input v-model="form.trigger_kind" type="radio" value="event" :disabled="editing" /> {{ t('事件触发') }}
          </label>
          <HelpTip :text="taskHelp.event" />
        </div>
      </div>

      <section v-if="form.trigger_kind === 'event'" class="box">
        <div class="row wrap">
          <span class="muted small">{{ t('当') }}</span>
          <select v-model="eventSpec.kind" :aria-label="t('事件')">
            <option v-for="o in eventKindOptions" :key="o.id" :value="o.id">{{ o.name }}</option>
          </select>
          <template v-if="isIncidentEvent">
            <select v-model="eventSpec.min_severity" :aria-label="t('最低级别')">
              <option v-for="o in severityOptions" :key="o.id" :value="o.id">{{ o.name }}</option>
            </select>
            <input v-model="eventSpec.alert_name" class="alert-name" maxlength="200" :placeholder="t('告警名，可选，可用 * 通配，例如 Disk*')" :aria-label="t('告警名')" />
          </template>
          <template v-else-if="eventSpec.kind === 'task_finished'">
            <select v-model.number="eventSpec.task_id" :aria-label="t('哪个任务')">
              <option v-for="x in taskChoices" :key="x.id" :value="x.id">#{{ x.id }} {{ x.name }}</option>
            </select>
            <select v-model="eventSpec.on" :aria-label="t('什么结果')">
              <option value="abnormal">{{ t('结果异常时') }}</option>
              <option value="any">{{ t('每次') }}</option>
            </select>
          </template>
          <template v-else-if="eventSpec.kind === 'job'">
            <select v-model="eventSpec.hook_id" :aria-label="t('推送入口')">
              <option v-for="h in hooks" :key="h.hook_id" :value="h.hook_id">{{ t('{name}（{id}）', { name: h.name, id: h.hook_id }) }}</option>
            </select>
            <select v-model="eventSpec.job_status" :aria-label="t('job 结果')">
              <option v-for="o in jobStatusOptions" :key="o.id" :value="o.id">{{ o.name }}</option>
            </select>
          </template>
          <span class="muted small">{{ t('时运行') }}</span>
        </div>
        <p v-if="eventSpec.kind === 'task_finished' && !taskChoices.length" class="muted small hint">{{ t('这个环境还没有别的任务可选。') }}</p>
        <p v-if="eventSpec.kind === 'job' && hooksError" class="error-text small hint">{{ hooksError }}</p>
        <p v-else-if="eventSpec.kind === 'job' && !hooks.length" class="muted small hint">
          {{ t('还没有推送入口：管理员在任务列表的“推送入口”里新建，把地址和令牌交给项目的发布 / 备份 job。') }}
        </p>
        <p class="muted small hint">{{ t('事件内容（故障、job 结果）会交给 Agent 当线索；新故障等同一批告警到齐再运行。') }}</p>
      </section>

      <section v-if="form.trigger_kind === 'schedule'" class="box">
        <div class="row wrap">
          <select v-model="schedule.every" :aria-label="t('重复方式')">
            <option v-for="o in everyOptions" :key="o.id" :value="o.id">{{ o.name }}</option>
          </select>
          <template v-if="schedule.every === 'month_day'">
            <input v-model.number="schedule.day" type="number" min="1" max="31" class="num" :aria-label="t('几号')" /> {{ t('号') }}
          </template>
          <template v-if="schedule.every === 'month_workday'">
            {{ t('第') }} <input v-model.number="schedule.day" type="number" min="1" max="10" class="num" :aria-label="t('第几个工作日')" /> {{ t('个工作日') }}
          </template>
          <template v-if="schedule.every === 'hours'">
            <select v-model.number="schedule.hours" :aria-label="t('间隔小时')">
              <option v-for="h in hourOptions" :key="h" :value="h">{{ t('每 {h} 小时', { h }) }}</option>
            </select>
            {{ t('第') }} <input v-model.number="minuteOfHour" type="number" min="0" max="59" class="num" :aria-label="t('分钟')" /> {{ t('分') }}
          </template>
          <input v-else v-model="schedule.time" type="time" :aria-label="t('时间')" />
          <HelpTip :text="taskHelp.schedule" />
        </div>
        <div v-if="schedule.every === 'week'" class="row wrap days">
          <label v-for="d in weekdayOptions" :key="d.id" class="chip" :class="{ on: schedule.weekdays?.includes(d.id) }">
            <input type="checkbox" :checked="schedule.weekdays?.includes(d.id)" @change="toggleWeekday(d.id)" /> {{ d.name }}
          </label>
        </div>
        <p v-if="previewError" class="error-text small">{{ previewError }}</p>
        <p v-else-if="preview" class="muted small preview">
          {{ t('下 3 次（{tz}）：', { tz: timezone }) }}{{ preview.next.map((n) => zonedText(n, timezone)).join(t('、')) }}
        </p>
      </section>

      <section v-else-if="form.trigger_kind === 'once'" class="box">
        <div class="row wrap">
          <label class="radio"><input v-model="onceMode" type="radio" value="now" /> {{ editing ? t('不定时间（手动点“立即运行”）') : t('保存后立即运行') }}</label>
          <label class="radio"><input v-model="onceMode" type="radio" value="at" /> {{ t('指定时间') }}</label>
          <input v-if="onceMode === 'at'" v-model="runAtInput" type="datetime-local" :aria-label="t('运行时间')" />
          <span v-if="onceMode === 'at'" class="muted small">{{ timezone }}</span>
        </div>
      </section>

      <div class="field">
        <span>{{ t('通知') }} <HelpTip :text="taskHelp.notify" /></span>
        <div class="row wrap">
          <span class="muted small">{{ t('什么时候') }}</span>
          <select v-model="form.notify_mode" :aria-label="t('什么时候通知')">
            <option value="abnormal">{{ notifyText.abnormal }}</option>
            <option value="always">{{ notifyText.always }}</option>
            <option value="none">{{ notifyText.none }}</option>
          </select>
        </div>
        <div class="notify-to">
          <span class="muted small">{{ t('发到哪里') }}</span>
          <TaskNotifyTargets v-model="form.notify_targets" :muted="form.notify_mode === 'none'" />
        </div>
      </div>

      <label v-if="otherEnvs > 0 || form.cross_env" class="check cross-env">
        <input v-model="form.cross_env" type="checkbox" />
        <span>{{ t('允许查别的环境（环境比对、漂移检查用）') }}</span>
        <HelpTip :text="t('任务没人看着，默认只查自己的环境。打开后可以查同一项目的别的环境（设了“不允许别的环境来查”的除外），每次跨环境查询都记进操作日志。只读，不会改任何环境。')" />
      </label>

      <div class="field">
        <span>{{ t('运行上限') }} <HelpTip :text="taskHelp.limits" /></span>
        <div class="limits-row">
          <span class="limits-value">
            {{ limitsText(form) +
              (form.trigger_kind !== 'once' ? t('，每天最多 {n} 次', { n: form.daily_limit }) : '') }}
          </span>
          <button type="button" class="small" :aria-expanded="showLimits" @click="showLimits = !showLimits">
            <Icon name="edit" :size="13" /> {{ showLimits ? t('收起') : t('修改') }}
          </button>
        </div>
        <div v-if="showLimits" class="grid limits-grid">
          <label class="field"><span>{{ t('最多轮数') }}</span><input v-model.number="form.max_iterations" type="number" min="1" max="50" /></label>
          <label class="field"><span>{{ t('最多 token（留空不限）') }}</span><input v-model="tokenCap" type="number" min="1000" max="500000" step="1000" :placeholder="t('不限')" /></label>
          <label class="field"><span>{{ t('最长分钟') }}</span><input v-model.number="form.timeout_minutes" type="number" min="1" max="60" /></label>
          <label v-if="form.trigger_kind !== 'once'" class="field">
            <span>{{ t('每天最多次数') }}</span><input v-model.number="form.daily_limit" type="number" min="1" max="200" @input="limitTouched = true" />
          </label>
        </div>
        <p v-if="noCapHint" class="muted small no-cap">{{ noCapHint }}</p>
        <p v-if="limitWarning" class="banner limit-warning">
          {{ limitWarning }}
          <button type="button" class="small" @click="raiseLimit">{{ t('改成 {n} 次', { n: runsPerDay(schedule) }) }}</button>
        </p>
      </div>

      <p v-if="error" class="banner error">{{ error }}</p>
    </div>
    <template #footer>
      <button @click="emit('close')">{{ t('取消') }}</button>
      <button class="primary" :disabled="saving || (!builtin && (!form.name.trim() || !form.instructions.trim()))" @click="save">{{ saveLabel }}</button>
    </template>
  </Modal>
</template>

<style scoped>
.cross-env { display: flex; align-items: center; gap: 6px; font-size: 13px; margin: 4px 0 8px; }
.editor { display: flex; flex-direction: column; gap: 12px; }
.field { display: flex; flex-direction: column; gap: 5px; }
.field > span { font-size: 13px; color: var(--color-text-muted); display: inline-flex; align-items: center; gap: 4px; }
.field textarea { resize: vertical; line-height: 1.6; }
.row { display: flex; align-items: center; gap: 8px; }
.wrap { flex-wrap: wrap; }
.chips { display: flex; flex-wrap: wrap; gap: 6px; }
.chip { display: inline-flex; align-items: center; gap: 5px; padding: 3px 10px; border: 1px solid var(--color-border); border-radius: 999px; font-size: 13px; cursor: pointer; }
.chip input { margin: 0; }
.chip.on { border-color: var(--color-accent); background: var(--color-accent-soft); color: var(--color-accent); }
.seg { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.seg label { display: inline-flex; align-items: center; gap: 5px; padding: 4px 12px; border: 1px solid var(--color-border); border-radius: var(--radius-sm); cursor: pointer; font-size: 13.5px; }
.seg label.on { border-color: var(--color-accent); background: var(--color-accent-soft); color: var(--color-accent); }
.seg label.off { cursor: default; opacity: 0.75; }
.seg input { margin: 0; }
.box { border: 1px solid var(--color-border); border-radius: var(--radius-sm); padding: 10px 12px; display: flex; flex-direction: column; gap: 8px; background: var(--color-surface-2); }
.num { width: 64px; }
.days { gap: 6px; }
.limit-warning { margin: 8px 0 0; display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.radio { display: inline-flex; align-items: center; gap: 5px; font-size: 13.5px; }
.preview, .no-cap { margin: 0; }
/* 运行上限：现在的值放在和触发方式一样的框里，右边“修改”按钮，看得出是能改的设置 */
.limits-row {
  display: flex; align-items: center; gap: 10px; padding: 8px 10px 8px 12px;
  border: 1px solid var(--color-border); border-radius: var(--radius-sm); background: var(--color-surface-2);
}
.limits-value { flex: 1; min-width: 0; font-size: 13.5px; }
.limits-row button { display: inline-flex; align-items: center; gap: 4px; flex: none; }
.limits-grid { margin-top: 4px; }
.grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(140px, 1fr)); gap: 10px; margin-top: 10px; }
.alert-name { flex: 1; min-width: 200px; }
.hint { margin: 0; }
.notify-to { display: flex; flex-direction: column; gap: 6px; margin-top: 4px; }
.text-block p { margin: 4px 0 0; white-space: pre-wrap; line-height: 1.7; font-size: 13.5px; }
</style>

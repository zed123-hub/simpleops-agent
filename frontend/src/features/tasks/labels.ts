// 任务页面共用的文字和小工具：状态、触发方式、结论显示成什么字和颜色，定时规则怎么说，时间怎么换算。

import type { Task, TaskEventSpec, TaskInput, TaskRun, TaskSchedule } from '../../api/types'
import { t } from '../../shared/i18n'

/** 任务状态 */
export const statusText: Record<string, string> = {
  trial: t('待试跑'),
  enabled: t('已启用'),
  paused: t('已暂停'),
  done: t('已完成'),
}
export const statusClass: Record<string, string> = { trial: 'empty', enabled: 'ok', paused: '', done: '' }

/** 触发方式 */
export const triggerText: Record<string, string> = { schedule: t('定时'), once: t('一次性'), event: t('事件触发') }

/** 一次运行是怎么来的 */
export const runTriggerText: Record<string, string> = {
  schedule: t('定时'),
  catchup: t('补跑'),
  once: t('一次性'),
  manual: t('手动运行'),
  trial: t('试跑'),
  event: t('事件触发'),
}

/** 运行状态 */
export const runStatusText: Record<string, string> = {
  queued: t('排队中'),
  running: t('运行中'),
  done: t('已完成'),
  limit: t('到达上限'),
  failed: t('出错'),
  skipped: t('没执行'),
}
export const runStatusClass: Record<string, string> = {
  queued: 'running',
  running: 'running',
  done: 'ok',
  limit: 'empty',
  failed: 'error',
  skipped: '',
}

/** 结论（答复第一行的【正常】【异常】【无法判断】） */
export const verdictText: Record<string, string> = { normal: t('正常'), abnormal: t('异常'), unknown: t('无法判断') }
export const verdictClass: Record<string, string> = { normal: 'ok', abnormal: 'error', unknown: 'empty' }

/** 事件种类 */
export const eventKindText: Record<string, string> = {
  incident_new: t('新故障'),
  incident_refire: t('故障恢复后又发生'),
  incident_resolved: t('故障已解决'),
  task_finished: t('别的任务跑完'),
  job: t('外部 job 推送结果'),
}
export const eventKindOptions = Object.entries(eventKindText).map(([id, name]) => ({ id, name }))

/** 故障类事件的级别条件 */
export const severityOptions = [
  { id: '', name: t('任何级别') },
  { id: 'warning', name: t('警告及以上') },
  { id: 'critical', name: t('只要严重') },
]

/** 外部 job 的结果条件 */
export const jobStatusOptions = [
  { id: '', name: t('任何结果') },
  { id: 'failed', name: t('失败时') },
  { id: 'success', name: t('成功时') },
]

/** 事件条件写成一句话，例如“新故障（警告及以上，告警名 Disk*）”。names 给出任务名、推送入口名（有的话） */
export function describeEvent(spec: TaskEventSpec | undefined | null, names: { task?: string; hook?: string } = {}): string {
  if (!spec) return triggerText.event
  const conds: string[] = []
  switch (spec.kind) {
    case 'incident_new':
    case 'incident_refire':
    case 'incident_resolved':
      if (spec.min_severity === 'warning') conds.push(t('警告及以上'))
      if (spec.min_severity === 'critical') conds.push(t('只要严重'))
      if (spec.alert_name) conds.push(t('告警名 {name}', { name: spec.alert_name }))
      break
    case 'task_finished': {
      const name = names.task ?? t('任务 #{id}', { id: spec.task_id ?? 0 })
      conds.push(spec.on === 'any' ? t('{name}，每次', { name }) : t('{name}，结果异常时', { name }))
      break
    }
    case 'job': {
      const name = names.hook ?? spec.hook_id ?? ''
      if (spec.job_status === 'failed') conds.push(t('{name}，失败时', { name }))
      else if (spec.job_status === 'success') conds.push(t('{name}，成功时', { name }))
      else conds.push(name)
      break
    }
  }
  const kind = eventKindText[spec.kind] ?? spec.kind
  return conds.length ? t('{kind}（{cond}）', { kind, cond: conds.join(t('，')) }) : kind
}

/** 触发运行的事件对象能打开的页面：故障 → 故障页，任务运行 → 那次运行（没有返回空） */
export function eventLink(ref: string | undefined): { href: string; text: string } | null {
  const inc = ref?.match(/^incident:(\d+)$/)
  if (inc) return { href: `#/incidents/${inc[1]}`, text: t('打开故障 #{id}', { id: inc[1] }) }
  return null
}

/** 通知方式 */
export const notifyText: Record<string, string> = {
  none: t('不通知'),
  always: t('每次都通知'),
  abnormal: t('只在异常时通知'),
}

/** 一次运行还没结束（页面要定时刷新） */
export const runActive = (run: Pick<TaskRun, 'status'> | undefined | null) => !!run && (run.status === 'queued' || run.status === 'running')

const weekdayNames = ['', t('周一'), t('周二'), t('周三'), t('周四'), t('周五'), t('周六'), t('周日')]
export const weekdayOptions = [1, 2, 3, 4, 5, 6, 7].map((d) => ({ id: d, name: weekdayNames[d] }))

/** 定时规则写成一句话（和后端 task.Schedule.Describe 一致，按界面语言） */
export function describeSchedule(s: TaskSchedule | undefined | null): string {
  if (!s) return ''
  switch (s.every) {
    case 'day':
      return t('每天 {time}', { time: s.time })
    case 'week': {
      const days = s.weekdays ?? []
      if (days.length === 5 && days[0] === 1 && days[4] === 5) return t('每个工作日（周一到周五） {time}', { time: s.time })
      return t('每周{days} {time}', { days: days.map((d) => weekdayNames[d]).join(t('、')), time: s.time })
    }
    case 'month_day':
      return t('每月 {day} 号 {time}', { day: s.day ?? 1, time: s.time })
    case 'month_workday':
      return t('每月第 {day} 个工作日 {time}', { day: s.day ?? 1, time: s.time })
    case 'hours':
      return t('每 {hours} 小时（00:{minute} 起）', { hours: s.hours ?? 1, minute: (s.time.split(':')[1] ?? '00').padStart(2, '0') })
  }
  return s.every
}

/** 任务怎么触发，一句话 */
export function triggerSummary(task: Pick<Task, 'trigger_kind' | 'schedule' | 'run_at' | 'event_spec'>, timezone: string): string {
  if (task.trigger_kind === 'schedule') return describeSchedule(task.schedule)
  if (task.trigger_kind === 'event') return describeEvent(task.event_spec)
  if (task.trigger_kind === 'once') return task.run_at ? t('一次性，{time}', { time: zonedText(task.run_at, timezone) }) : t('一次性，建好后立即运行')
  return triggerText[task.trigger_kind] ?? task.trigger_kind
}

/** 用量：token 数和耗时 */
export function usageText(run: Pick<TaskRun, 'input_tokens' | 'output_tokens' | 'duration_ms'>): string {
  const tokens = run.input_tokens + run.output_tokens
  if (!tokens && !run.duration_ms) return ''
  return t('{tokens} token · {duration}', { tokens: tokens.toLocaleString(), duration: humanDuration(run.duration_ms) })
}

/** 毫秒写成“2 分 5 秒” */
export function humanDuration(ms: number): string {
  const seconds = Math.round(ms / 1000)
  if (seconds < 60) return t('{n} 秒', { n: seconds })
  const minutes = Math.floor(seconds / 60)
  return seconds % 60 ? t('{m} 分 {s} 秒', { m: minutes, s: seconds % 60 }) : t('{m} 分钟', { m: minutes })
}

// —— 时区换算：任务的时间都按环境时区，和浏览器所在时区无关 ——

/** 某个时刻在 timeZone 里的“年-月-日 时:分”各部分 */
function zonedParts(date: Date, timeZone: string) {
  const parts = new Intl.DateTimeFormat('en-US', {
    timeZone, hourCycle: 'h23', year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit',
  }).formatToParts(date)
  const get = (type: string) => parts.find((p) => p.type === type)?.value ?? '00'
  return { y: get('year'), mo: get('month'), d: get('day'), h: get('hour'), mi: get('minute') }
}

/** 时刻写成环境时区的“2026-12-11 09:00” */
export function zonedText(iso: string, timeZone: string): string {
  const p = zonedParts(new Date(iso), timeZone)
  return `${p.y}-${p.mo}-${p.d} ${p.h}:${p.mi}`
}

/** 时刻写成 datetime-local 输入框的值（环境时区） */
export function toLocalInput(iso: string, timeZone: string): string {
  return zonedText(iso, timeZone).replace(' ', 'T')
}

/** datetime-local 输入框的值（环境时区的“2026-12-11T09:00”）换成 ISO 时刻 */
export function fromLocalInput(value: string, timeZone: string): string | null {
  const m = value.match(/^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/)
  if (!m) return null
  const wanted = Date.UTC(+m[1], +m[2] - 1, +m[3], +m[4], +m[5])
  // 先当成 UTC，再按那一刻在环境时区里差多少修正两次（夏令时切换附近也对）
  let guess = wanted
  for (let i = 0; i < 2; i++) {
    const p = zonedParts(new Date(guess), timeZone)
    const shown = Date.UTC(+p.y, +p.mo - 1, +p.d, +p.h, +p.mi)
    guess += wanted - shown
  }
  return new Date(guess).toISOString()
}

/** 定时规则一天最多运行几次（和后端 Schedule.PerDay 一致） */
export const runsPerDay = (s: TaskSchedule) => (s.every === 'hours' && s.hours ? 24 / s.hours : 1)

/** “每天最多次数”不够用时的提醒：规则一天要跑的次数比上限多；够用时为空 */
export function dailyLimitWarning(s: TaskSchedule | null | undefined, limit: number): string {
  const n = s ? runsPerDay(s) : 0
  return n > limit ? t('按这个规则一天要运行 {n} 次，每天最多 {limit} 次不够用，当天多出来的不会运行。', { n, limit }) : ''
}

/** 提交“不限 token”用的值（对应后端 task.unlimitedTokens）：0 已经表示“没填，用默认值”，所以另用 -1 */
export const UNLIMITED_TOKENS = -1

/** 运行上限的一句话：“12 轮、300,000 token、10 分钟”，没设 token 上限时是“12 轮、不限 token、10 分钟” */
export function limitsText(x: Pick<TaskInput, 'max_iterations' | 'max_tokens' | 'timeout_minutes'>): string {
  const tokens = x.max_tokens > 0 ? t('{n} token', { n: x.max_tokens.toLocaleString() }) : t('不限 token')
  return t('{it} 轮、{tok}、{min} 分钟', { it: x.max_iterations, tok: tokens, min: x.timeout_minutes })
}

/** 编辑表单的初始内容：新建用默认值，修改用任务现在的内容 */
export function inputFromTask(task: Task): TaskInput {
  return {
    name: task.name,
    instructions: task.instructions,
    result_format: task.result_format,
    skill_ids: [...(task.skill_ids ?? [])],
    trigger_kind: task.trigger_kind,
    schedule: task.schedule ? { ...task.schedule, weekdays: task.schedule.weekdays ? [...task.schedule.weekdays] : undefined } : null,
    run_at: task.run_at ?? null,
    event_spec: task.event_spec ? { ...task.event_spec } : null,
    max_iterations: task.max_iterations,
    max_tokens: task.max_tokens || UNLIMITED_TOKENS, // 后端存的 0 是不限
    timeout_minutes: task.timeout_minutes,
    cross_env: !!task.cross_env,
    notify_mode: task.notify_mode,
    notify_targets: (task.notify_targets ?? []).map((x) => ({ channel_id: x.channel_id, recipients: [...x.recipients] })),
    daily_limit: task.daily_limit,
  }
}

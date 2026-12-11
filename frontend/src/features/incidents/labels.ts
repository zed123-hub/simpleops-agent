// 故障页面共用的文字和小工具：状态显示成什么字、什么颜色，时间怎么显示。

import type { AlertGroupingRule, Incident, SilenceMatcher } from '../../api/types'
import { t } from '../../shared/i18n'

/** 告警级别 */
export const severityText: Record<string, string> = { critical: t('严重'), warning: t('警告'), info: t('提示') }

/** 级别对应的徽章颜色（复用 main.css 里 .badge 的几种颜色） */
export const severityClass: Record<string, string> = { critical: 'error', warning: 'empty', info: '' }

/** 自动调查状态 */
export const investigationText: Record<string, string> = {
  pending: t('排队中'),
  running: t('调查中'),
  done: t('已调查'),
  failed: t('调查出错'),
  skipped: t('未自动调查'),
}

export const investigationClass: Record<string, string> = {
  pending: 'running',
  running: 'running',
  done: 'ok',
  failed: 'error',
  skipped: '',
}

/** 告警归并规则写成一句话（告警来源卡片、告警接入里显示） */
export function groupingText(g: AlertGroupingRule | undefined): string {
  if (!g) return ''
  if (!g.enabled) return t('不归并：每条不同的告警各建一条故障')
  const wait = g.wait_seconds > 0 ? t('，新故障等 {s} 秒再调查', { s: g.wait_seconds }) : ''
  return t('同一对象 {m} 分钟内的告警归到一条故障', { m: g.window_minutes }) + wait
}

/** 判断“同一对象”看哪些标签（加上分组键） */
export function groupingLabels(g: AlertGroupingRule): string {
  const parts = [...g.labels]
  if (g.use_group_key) parts.push(t('告警系统的分组键'))
  return parts.join(t('、'))
}

/** 告警系统那边的状态 */
export const alertStatusText: Record<string, string> = { firing: t('正在发生'), resolved: t('已恢复') }

/** 正在调查或排队：页面要定时刷新，输入框暂时不能追问 */
export const isInvestigating = (inc: Pick<Incident, 'investigation'>) =>
  inc.investigation === 'pending' || inc.investigation === 'running'

/** 距现在多久，例如“3 分钟前”“2 天前” */
export function ago(iso: string | undefined): string {
  if (!iso) return ''
  const seconds = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000)
  if (seconds < 60) return t('刚刚')
  if (seconds < 3600) return t('{n} 分钟前', { n: Math.floor(seconds / 60) })
  if (seconds < 86400) return t('{n} 小时前', { n: Math.floor(seconds / 3600) })
  return t('{n} 天前', { n: Math.floor(seconds / 86400) })
}

/** 两个时间之间多久，例如“1 小时 20 分钟” */
export function duration(fromIso: string | undefined, toIso: string | undefined): string {
  if (!fromIso || !toIso) return ''
  const minutes = Math.max(0, Math.round((new Date(toIso).getTime() - new Date(fromIso).getTime()) / 60000))
  if (minutes < 60) return t('{minutes} 分钟', { minutes })
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return t('{hours} 小时 {minutes} 分钟', { hours, minutes: minutes % 60 })
  return t('{days} 天 {hours} 小时', { days: Math.floor(hours / 24), hours: hours % 24 })
}

/** 维护静默的条件名。_label 表示“其他标签”，标签名另外填 */
export const matcherNameOptions = [
  { id: 'alertname', name: t('告警名') },
  { id: 'target', name: t('对象') },
  { id: 'severity', name: t('级别') },
  { id: '_label', name: t('其他标签') },
]
const matcherNameText: Record<string, string> = { alertname: t('告警名'), target: t('对象'), severity: t('级别') }

/** 静默条件写成一行，例如“告警名 = Disk*，对象 = vm-01” */
export function describeMatchers(matchers: SilenceMatcher[]): string {
  return matchers.map((m) => t('{name} = {value}', { name: matcherNameText[m.name] ?? m.name, value: m.value })).join(t('，'))
}

/** 维护静默的状态 */
export const silenceStateText: Record<string, string> = {
  pending: t('还没开始'),
  active: t('生效中'),
  expired: t('已到期'),
  cancelled: t('已提前结束'),
}
export const silenceStateClass: Record<string, string> = { pending: 'running', active: 'ok', expired: '', cancelled: '' }

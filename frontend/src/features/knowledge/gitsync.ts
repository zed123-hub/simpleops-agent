// 知识库 Git 同步（docs/design/26）在页面上用的小工具：状态、触发方式、动作的文字和一句话总结。

import type { KBGitRun, KBGitSchedule, KBGitSource } from '../../api/types'
import { t } from '../../shared/i18n'
import { timeText } from './folders'

/** 同步状态徽章：文字和样式 */
export function runBadge(status: string): { label: string; cls: string } {
  switch (status) {
    case 'queued':
      return { label: t('排队中'), cls: 'running' }
    case 'running':
      return { label: t('同步中'), cls: 'running' }
    case 'done':
      return { label: t('成功'), cls: 'ok' }
    case 'partial':
      return { label: t('部分失败'), cls: 'warn' }
    case 'failed':
      return { label: t('失败'), cls: 'error' }
  }
  return { label: t('还没同步过'), cls: 'empty' }
}

export const triggerText = (run: KBGitRun) =>
  ({ schedule: t('定时'), catchup: t('补跑'), manual: run.triggered_by ? t('手动（{by}）', { by: run.triggered_by }) : t('手动') })[run.trigger] ?? run.trigger

export const actionText: Record<string, string> = {
  created: t('新增'),
  updated: t('更新'),
  deleted: t('移进回收站'),
  skipped: t('跳过'),
  failed: t('失败'),
}

/** 一句话总结，例如“新增 2，更新 1，没变 30” */
export function runSummary(run: KBGitRun): string {
  const parts: string[] = []
  const add = (label: string, n: number) => n > 0 && parts.push(`${label} ${n}`)
  add(t('新增'), run.created_count)
  add(t('更新'), run.updated_count)
  add(t('移进回收站'), run.deleted_count)
  add(t('没变'), run.unchanged_count)
  add(t('跳过'), run.skipped_count)
  add(t('失败'), run.failed_count)
  add(t('不收'), run.ignored_count)
  return parts.length ? parts.join(t('，')) : t('没有要同步的文件')
}

const weekdayNames = () => [t('周一'), t('周二'), t('周三'), t('周四'), t('周五'), t('周六'), t('周日')]

/** 同步时间的说法 */
export function scheduleText(s: KBGitSchedule): string {
  if (s.every === 'manual') return t('只手动同步')
  if (s.every === 'week') return t('每周{days} {time}', { days: (s.weekdays ?? []).map((d) => weekdayNames()[d - 1]).join(t('、')), time: s.time ?? '' })
  return t('每天 {time}', { time: s.time ?? '' })
}

/** 来源的一行说明：分支 · 目录 · 同步时间 · 上次同步 */
export function sourceLine(src: KBGitSource): string {
  const parts = [src.branch + (src.path ? ` · ${src.path}` : '')]
  parts.push(src.enabled || src.schedule.every === 'manual' ? scheduleText(src.schedule) : t('定时同步已停用'))
  parts.push(src.last_synced_at ? t('上次同步 {time}', { time: timeText(src.last_synced_at) }) : t('还没同步过'))
  return parts.join(' · ')
}

/** 正在排队或同步 */
export const syncing = (src?: KBGitSource | null) => !!src?.running

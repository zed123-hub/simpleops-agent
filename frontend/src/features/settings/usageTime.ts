// 用量按小时 / 天 / 周 / 月画图时的日期工具。
// 后端只返回有用量的格子，键是格子的开始（按浏览器时区；周从周一开始）：
//   按天 / 周 / 月是 YYYY-MM-DD（那一格的第一天），按小时是 YYYY-MM-DD HH:00。
// 这里按同样的规则把整个时间段的格子列全，没有用量的补 0，图上才看得出“哪天没用”。
import type { UsageBucket, UsagePoint } from '../../api/types'
import { t } from '../../shared/i18n'

/** 用量页的快捷时间段 */
export type UsageRange = 'today' | '7d' | '30d' | '90d' | '1y' | 'all'

const pad = (n: number) => String(n).padStart(2, '0')

/** 本地日期的 YYYY-MM-DD */
export function dayKey(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`
}

/** 格子的键：按小时是 YYYY-MM-DD HH:00，其他是 YYYY-MM-DD（和后端一致） */
export function bucketKey(d: Date, bucket: UsageBucket): string {
  return bucket === 'hour' ? `${dayKey(d)} ${pad(d.getHours())}:00` : dayKey(d)
}

/** 把 YYYY-MM-DD 或 YYYY-MM-DD HH:00 解析成本地时间 */
export function parseKey(key: string): Date {
  const [date, time] = key.split(' ')
  const [y, m, d] = date.split('-').map(Number)
  return new Date(y, m - 1, d, time ? Number(time.slice(0, 2)) : 0)
}

/** 某个时刻所在格子的开始：按小时是整点，按天是当天 0 点，按周是那周的周一，按月是 1 号 */
export function bucketStart(d: Date, bucket: UsageBucket): Date {
  if (bucket === 'hour') return new Date(d.getFullYear(), d.getMonth(), d.getDate(), d.getHours())
  const start = new Date(d.getFullYear(), d.getMonth(), d.getDate())
  if (bucket === 'week') start.setDate(start.getDate() - ((start.getDay() + 6) % 7))
  if (bucket === 'month') start.setDate(1)
  return start
}

function next(d: Date, bucket: UsageBucket): Date {
  const n = new Date(d)
  if (bucket === 'hour') n.setHours(n.getHours() + 1)
  else if (bucket === 'day') n.setDate(n.getDate() + 1)
  else if (bucket === 'week') n.setDate(n.getDate() + 7)
  else n.setMonth(n.getMonth() + 1)
  return n
}

/** 从 from 到 to（都含）之间所有格子的键，最多 2000 个（防止“全部”跨度太大时卡住） */
export function bucketKeys(from: Date, to: Date, bucket: UsageBucket): string[] {
  const keys: string[] = []
  const end = bucketStart(to, bucket).getTime()
  for (let d = bucketStart(from, bucket); d.getTime() <= end && keys.length < 2000; d = next(d, bucket)) keys.push(bucketKey(d, bucket))
  return keys
}

/** 按小时最多看几天（后端也会检查） */
export const MAX_HOUR_DAYS = 31

/** 从 from 到 to 共几天（两头都算） */
export function daysBetween(from: Date, to: Date): number {
  const a = new Date(from.getFullYear(), from.getMonth(), from.getDate())
  const b = new Date(to.getFullYear(), to.getMonth(), to.getDate())
  return Math.round((b.getTime() - a.getTime()) / 86400000) + 1
}

/** 按 keys 列全格子，没有用量的补 0 */
export function fillPoints(points: UsagePoint[], keys: string[]): UsagePoint[] {
  const byDate = new Map(points.map((p) => [p.date, p]))
  return keys.map((date) => byDate.get(date) ?? { date, input_tokens: 0, output_tokens: 0, turns: 0, calls: 0 })
}

/** 坐标轴上的短标签。按小时跨了好几天时带上日期（12/9 14:00），只有一天时只写钟点 */
export function shortLabel(key: string, bucket: UsageBucket, multiDay = false): string {
  const [date, time] = key.split(' ')
  const [y, m, d] = date.split('-')
  if (bucket === 'month') return `${y}-${m}`
  if (bucket === 'hour') return multiDay ? `${Number(m)}/${Number(d)} ${time}` : time
  return `${Number(m)}/${Number(d)}`
}

/** 提示框和表格里的完整写法 */
export function fullLabel(key: string, bucket: UsageBucket): string {
  const [date, time] = key.split(' ')
  const [y, m, d] = date.split('-')
  if (bucket === 'hour') {
    const h = Number(time.slice(0, 2))
    return `${date} ${time}–${pad((h + 1) % 24)}:00`
  }
  if (bucket === 'month') return t('{y} 年 {month} 月', { y, month: Number(m) })
  if (bucket === 'week') {
    const end = parseKey(key)
    end.setDate(end.getDate() + 6)
    return t('{y}-{m}-{d} 那一周（到 {endMonth}/{endDay}）', { y, m, d, endMonth: end.getMonth() + 1, endDay: end.getDate() })
  }
  return `${y}-${m}-${d}`
}

/** CSV 的一格：有逗号、引号、换行时加引号 */
function csvCell(value: string | number): string {
  const text = String(value)
  return /[",\n\r]/.test(text) ? `"${text.replace(/"/g, '""')}"` : text
}

/** 生成 CSV 文本（带 UTF-8 BOM，Excel 打开中文不乱码） */
export function toCSV(rows: (string | number)[][]): string {
  return '﻿' + rows.map((r) => r.map(csvCell).join(',')).join('\r\n') + '\r\n'
}

/** 让浏览器下载一个文本文件 */
export function download(name: string, text: string, type = 'text/csv;charset=utf-8') {
  const url = URL.createObjectURL(new Blob([text], { type }))
  const a = document.createElement('a')
  a.href = url
  a.download = name
  document.body.appendChild(a)
  a.click()
  a.remove()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}

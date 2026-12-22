// 把小字提示（Activity）插进答复正文：按每行的 pos（出现时正文已经写了多少个字），
// 放在那一段写完的地方（pos 之后最近的段落分界处），不会把一段话、一个列表项或一个代码块从中间切开。
// pos 为 0 的放在正文最前面；超过正文长度的放在最后。同一处的几行按出现的先后排。

import type { Activity } from '../api/types'

export type AnswerPart = { kind: 'text'; text: string } | { kind: 'activities'; list: Activity[] }

/** 正文里可以插入的位置（按 Unicode 字符数）：开头、空行之后新一段的开头（代码块里面不算）、结尾 */
export function paragraphBreaks(chars: string[]): number[] {
  const breaks = [0]
  let fence = ''
  let blank = false
  let offset = 0
  const text = chars.join('')
  for (const line of text.split('\n')) {
    const length = Array.from(line).length
    const trimmed = line.trim()
    const marker = /^\s{0,3}(```+|~~~+)/.exec(line)?.[1]
    if (fence) {
      if (marker && marker[0] === fence[0] && marker.length >= fence.length && trimmed === marker) fence = ''
    } else {
      if (blank && trimmed && offset > 0) breaks.push(offset)
      if (marker) fence = marker
    }
    blank = !fence && trimmed === ''
    offset += length + 1 // 加上换行
  }
  breaks.push(chars.length)
  return [...new Set(breaks)].sort((a, b) => a - b)
}

/** 把正文切成几段，小字提示插在段与段之间。没有提示时就是一整段正文 */
export function placeActivities(content: string, activities: Activity[] | undefined): AnswerPart[] {
  if (!activities?.length) return content ? [{ kind: 'text', text: content }] : []
  const chars = Array.from(content)
  const breaks = paragraphBreaks(chars)
  const groups = new Map<number, Activity[]>()
  for (const a of activities) {
    const pos = Math.min(Math.max(a.pos || 0, 0), chars.length)
    const at = breaks.find((b) => b >= pos) ?? chars.length
    groups.set(at, [...(groups.get(at) ?? []), a])
  }
  const parts: AnswerPart[] = []
  let prev = 0
  for (const at of [...groups.keys()].sort((a, b) => a - b)) {
    if (at > prev) parts.push({ kind: 'text', text: chars.slice(prev, at).join('') })
    parts.push({ kind: 'activities', list: groups.get(at)! })
    prev = at
  }
  if (prev < chars.length) parts.push({ kind: 'text', text: chars.slice(prev).join('') })
  return parts
}

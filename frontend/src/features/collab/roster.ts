// 把会话的子 Agent 名册（后端给的，之前的问题里派过的）和进行中这一轮派出的合在一起，分成“协作”页签的几组：
//   调查中 > 置顶 > 已解决 > 没查完（出错、被停掉的），每个子 Agent 只列在最前面的那一组。
//
// 子 Agent 被重启以后是同一个人接着干：重启的那次在查、或者查完了，原来那次就不再列；
// 重启的那次没查完，原来那次照样列着（和后端 chat/roster.go 的规则一样）。
// 都是纯函数，不碰页面状态。

import type { AgentRoster, RosterAgent } from '../../api/types'
import { LIVE, type AgentView } from './trace'

/** 名册里的一行 */
export interface RosterRow {
  /** m42/A1；进行中的这一轮是 A1 */
  ref: string
  /** 哪条答复里的；进行中的这一轮为 LIVE */
  messageId: number
  agentId: string
  title: string
  status: string
  /** 这一行还在查（在进行中的那一轮里） */
  working: boolean
  /** 那一轮的问题、交报告的时间；进行中的那一轮没有 */
  question: string
  answeredAt: string
  steps: number
  tokens: number
  pinned: boolean
  pinnedBy: string
  /** 改置顶时发哪个引用：重启自一个置顶的时，是那个置顶的 */
  pinRef: string
}

export type RosterGroups = Record<'working' | 'pinned' | 'solved' | 'unfinished', RosterRow[]>

/** 进行中（或刚答完、名册还没重新读到）的那一轮 */
export interface LiveTurn {
  agents: AgentView[]
  /** 进行中为 LIVE，答完换成答复的编号 */
  messageId: number
  running: boolean
}

export const refOf = (messageId: number, agentId: string) => (messageId === LIVE ? agentId : `m${messageId}/${agentId}`)

const isWorking = (status: string) => status === 'queued' || status === 'running' || status === 'waiting'

export function groupRoster(roster: AgentRoster | null, live: LiveTurn): RosterGroups {
  const saved = roster?.agents ?? []
  const pinnedRefs = new Map(saved.filter((a) => a.pinned).map((a) => [a.ref, a]))
  const livePins = new Set(roster?.live_pins)

  // 名册里已经有这一轮的了（答完重新读过）：以名册为准
  const turn = saved.some((a) => a.message_id === live.messageId) ? [] : live.agents.filter((a) => a.role === 'sub_agent')
  const inTurn = new Map(turn.map((a) => [refOf(live.messageId, a.id), a]))
  /** 重启的哪一个：同一轮里重启的只写了编号（A1） */
  const before = (a: AgentView) => (a.restartOf ? (/^A\d+$/.test(a.restartOf) ? refOf(live.messageId, a.restartOf) : a.restartOf) : '')

  const replaced = new Set<string>()
  const rows: RosterRow[] = []
  for (const [ref, a] of inTurn) {
    const working = live.running && isWorking(a.status)
    // 沿着“重启的哪一个”往回走：先是这一轮里的，最后是之前问题里的那个。没查完的不算接上，原来那次和它的置顶都不动
    const line = [ref]
    if (working || a.status === 'done') {
      for (let old = before(a); old && !line.includes(old); old = inTurn.has(old) ? before(inTurn.get(old)!) : '') line.push(old)
    }
    line.slice(1).forEach((old) => replaced.add(old))
    const pin = line.find((r) => pinnedRefs.has(r) || livePins.has(inTurn.get(r)?.id ?? ''))
    rows.push({
      ref, messageId: live.messageId, agentId: a.id, title: a.title, status: a.status, working, question: '', answeredAt: '',
      steps: a.steps, tokens: a.tokens, pinned: !!pin, pinnedBy: pinnedRefs.get(pin ?? '')?.pinned_by ?? '', pinRef: pin ?? ref,
    })
  }

  const groups: RosterGroups = { working: [], pinned: [], solved: [], unfinished: [] }
  const shown = rows.filter((r) => !replaced.has(r.ref))
  groups.working = shown.filter((r) => r.working)
  // 这一轮已经交了报告的排在最前，后派的在前（和名册的顺序一样）
  for (const row of [...shown.filter((r) => !r.working).reverse(), ...saved.filter((a) => !replaced.has(a.ref)).map(savedRow)]) {
    if (row.pinned) groups.pinned.push(row)
    else if (row.status === 'done') groups.solved.push(row)
    else groups.unfinished.push(row)
  }
  return groups
}

function savedRow(a: RosterAgent): RosterRow {
  return {
    ref: a.ref, messageId: a.message_id, agentId: a.agent_id, title: a.title, status: a.status, working: false,
    question: a.question ?? '', answeredAt: a.answered_at, steps: a.steps ?? 0, tokens: a.tokens ?? 0,
    pinned: !!a.pinned, pinnedBy: a.pinned_by ?? '', pinRef: a.ref,
  }
}

/** 名册里的一个写成详情要的样子：运行记录过期了（置顶的不跟着清理），只剩派的活和报告可看 */
export function viewOfRoster(a: RosterAgent): AgentView {
  return {
    id: a.agent_id, role: 'sub_agent', title: a.title, status: a.status, brief: a.brief, report: a.report, error: a.error,
    steps: a.steps ?? 0, tokens: a.tokens ?? 0, startMs: 0, restartOf: a.restart_of,
  }
}

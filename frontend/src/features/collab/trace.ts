// 把运行记录的节点（api/types.ts 的 TraceNode）整理成“协作”页签要显示的样子：有哪几个 Agent、各自做了什么。
// 都是纯函数，不碰页面状态。

import type { AgentSnapshot, PlanItem, TraceNode } from '../../api/types'
import { t, tb } from '../../shared/i18n'

/** 进行中回答的草稿编号（答完才有真正的答复编号） */
export const LIVE = -1

/** 页签里的一个 Agent（主管、子 Agent、复核员） */
export interface AgentView {
  /** main / A1 / A2…… / review */
  id: string
  /** supervisor / sub_agent / reviewer */
  role: string
  title: string
  status: string
  model?: string
  /** 派给它的活（子 Agent），或者主管的说明 */
  brief?: string
  report?: string
  error?: string
  steps: number
  tokens: number
  startMs: number
  durationMs?: number
  /** 重启的哪个子 Agent（m42/A1） */
  restartOf?: string
}

/** 节点里的 Agent，按出现的先后；答完存的子 Agent 样子（snapshots）里有完整的报告，优先用它 */
export function agentsOf(nodes: TraceNode[], snapshots?: AgentSnapshot[]): AgentView[] {
  const bySnapshot = new Map((snapshots ?? []).map((s) => [s.id, s]))
  return nodes
    .filter((n) => n.kind === 'agent')
    .map((n) => {
      const snap = bySnapshot.get(n.agent)
      return {
        id: n.agent,
        role: n.role ?? '',
        title: n.title || n.agent,
        status: n.status ?? '',
        model: n.model,
        brief: n.text,
        report: snap?.report || n.report,
        error: snap?.error || n.error,
        steps: n.steps ?? snap?.steps ?? 0,
        tokens: n.tokens ?? snap?.tokens ?? 0,
        startMs: n.start_ms,
        durationMs: n.duration_ms,
        restartOf: n.restart_of,
      }
    })
}

/** 某个 Agent 的经过：它自己的模型调用、工具调用、发出的消息，加上发给它的消息和人对它说的话，按时间排 */
export function timelineOf(nodes: TraceNode[], agentId: string): TraceNode[] {
  return nodes
    .filter((n) => {
      if (n.kind === 'agent') return false
      if (n.agent === agentId) return true
      return n.kind === 'message' && (n.to === agentId || (n.to === 'all' && n.from !== agentId))
    })
    .sort((a, b) => a.start_ms - b.start_ms)
}

/** 某个 Agent 最近查了什么（工具的标题），running 表示还没查完；一次都没查过时为空 */
export function lastStep(nodes: TraceNode[], agentId: string): { title: string; running: boolean } | null {
  const last = [...nodes].reverse().find((n) => n.agent === agentId && n.kind === 'tool')
  return last ? { title: tb(last.title) || last.tool || '', running: last.status === 'running' } : null
}

/** 最后一次列的计划（后端记成“状态：内容”一行一条） */
export function planOf(nodes: TraceNode[]): PlanItem[] {
  const last = [...nodes].reverse().find((n) => n.kind === 'plan')
  if (!last?.text) return []
  return last.text
    .split('\n')
    .map((line) => {
      const i = line.indexOf('：') // i18n-ignore
      return i > 0 ? { status: line.slice(0, i), text: line.slice(i + 1) } : { status: '', text: line }
    })
    .filter((item) => item.text.trim())
}

/** 程序对主管的提醒（发现互相等、拦下派活、引用了不存在的证据……），页签总览里列出来 */
export function notesOf(nodes: TraceNode[]): TraceNode[] {
  return nodes.filter((n) => n.kind === 'note' && n.text)
}

/** 用了几步、多少 token，写成一行小字；都没有时为空 */
export function usageText(a: { steps: number; tokens: number }): string {
  const parts: string[] = []
  if (a.steps) parts.push(t('{n} 步', { n: a.steps }))
  if (a.tokens) parts.push(t('{n} tokens', { n: a.tokens.toLocaleString() }))
  return parts.join(' · ')
}

/** 这一轮派了几个子 Agent（重启的也算） */
export function subAgentCount(agents: AgentView[]): number {
  return agents.filter((a) => a.role === 'sub_agent').length
}

/**
 * Agent 状态写成给人看的字。finished 表示这一轮已经答完：
 * 子 Agent 交了报告、问题也答完了就是“已解决”（子 Agent 按问题临时创建，答完释放，面板里显示已解决）。
 */
export function statusText(agent: Pick<AgentView, 'role' | 'status'>, finished: boolean): string {
  const s = agent.status
  if (agent.role === 'supervisor') {
    if (s === 'running') return finished ? t('已结束') : t('在干活')
    if (s === 'done') return t('已答完')
    if (s === 'stopped') return t('已停止')
    if (s === 'error') return t('出错')
  }
  if (agent.role === 'reviewer') {
    if (s === 'running') return finished ? t('已结束') : t('检查中')
    if (s === 'done') return t('检查完')
    if (s === 'error') return t('出错')
  }
  switch (s) {
    case 'queued':
      return t('排队中')
    case 'running':
      return finished ? t('已结束') : t('查询中')
    case 'waiting':
      return finished ? t('已结束') : t('在等回话')
    case 'done':
      return finished ? t('已解决') : t('已交报告')
    case 'error':
      return t('出错')
    case 'stopped':
      return t('已停掉')
  }
  return tb(s)
}

/** 状态对应的颜色种类（样式里用）：working / done / problem / idle */
export function statusTone(agent: Pick<AgentView, 'status'>, finished: boolean): string {
  switch (agent.status) {
    case 'running':
    case 'queued':
    case 'waiting':
      return finished ? 'idle' : 'working'
    case 'done':
      return 'done'
    case 'error':
      return 'problem'
  }
  return 'idle'
}

/** 谁：main → 主管，user → 你，A1 → 那个子 Agent 的标题 */
export function whoName(id: string | undefined, agents: AgentView[]): string {
  if (!id) return ''
  if (id === 'main') return t('主管')
  if (id === 'user') return t('你')
  if (id === 'all') return t('所有子 Agent')
  if (id === 'review') return t('复核员')
  const a = agents.find((x) => x.id === id)
  return a ? t('「{title}」', { title: a.title }) : id
}

/** 毫秒写成“1.2 秒”“3 分 20 秒” */
export function formatDuration(ms?: number): string {
  if (!ms || ms < 0) return ''
  if (ms < 1000) return t('{n} 毫秒', { n: ms })
  if (ms < 60_000) return t('{n} 秒', { n: (ms / 1000).toFixed(ms < 10_000 ? 1 : 0) })
  const m = Math.floor(ms / 60_000)
  const s = Math.round((ms % 60_000) / 1000)
  return t('{m} 分 {s} 秒', { m, s })
}

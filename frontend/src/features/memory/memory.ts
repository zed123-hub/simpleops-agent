// 个人记忆（docs/design/32）的前端公共部分：类型和状态的名字、右侧“记忆”页签和小字提示的注册。
//
// 记忆按人隔离、严格互不可见：每个人只看得到、改得了自己的记忆；管理员也看不到别人的内容，只看到谁有几条。
// 记忆是用来让回答更合自己习惯的，不是项目事实的来源：现状照样现查，项目事实以知识库为准。

import type { MemoryKind, MemoryStatus } from '../../api/types'
import { t } from '../../shared/i18n'
import { registerActivityKind, registerActivityView, registerPanelTab } from '../../shared/panel'
import MemoryPanel from './MemoryPanel.vue'
import MemoryWriteLine from './MemoryWriteLine.vue'

export const kindLabels: Record<MemoryKind, string> = {
  preference: t('偏好'),
  habit: t('习惯'),
  context: t('我说过的情况'),
  correction: t('纠正'),
}

/** 每一类的说明（写记忆时选类型用） */
export const kindHints: Record<MemoryKind, string> = {
  preference: t('回答的格式、语言、详略、单位、时区；所有环境都用'),
  habit: t('我常用的看法和步骤；所有环境都用'),
  context: t('我负责什么、关注什么、环境背景；只在这个环境用'),
  correction: t('Agent 说错过、正确的说法；只在这个环境用'),
}

export const statusLabels: Record<MemoryStatus, string> = {
  active: t('有效'),
  candidate: t('候选'),
  demoted: t('降权'),
  overturned: t('被推翻'),
}

/** 记忆是怎么来的 */
export function sourceLabel(m: { author: string; user_requested: boolean; kind: string; source_kind: string; source_conversation_id?: number }): string {
  if (m.kind === 'correction' && m.author === 'human' && m.source_kind === 'conversation') return t('我在答复下面点了纠正')
  if (m.author === 'human') return t('我自己写的')
  if (m.user_requested) return t('我在对话里说“记住”')
  if (m.author === 'consolidator') return t('记忆整理员从我的对话里整理的')
  return t('Agent 在对话里记的一笔')
}

/** 整理日志里一条改动的动作名 */
export const actionLabels: Record<string, string> = {
  add: t('新增'),
  keep: t('留下候选'),
  drop: t('不留候选'),
  confirm: t('证实'),
  merge: t('合并'),
  overturn: t('推翻'),
  demote: t('降权'),
  rejected: t('被规则挡下'),
}

/** 整理的状态 */
export const runStatusLabels: Record<string, string> = {
  running: t('正在整理'),
  done: t('整理完了'),
  skipped: t('没有新材料，跳过'),
  limit: t('到上限停下，明晚接着'),
  failed: t('失败'),
}

let registered = false

/** 启动时调用一次：注册右侧“记忆”页签、记忆类小字提示点开去哪、“记住了”提示带撤销按钮 */
export function registerMemoryPanel() {
  if (registered) return
  registered = true
  registerPanelTab({ id: 'memory', title: () => t('记忆'), icon: 'memory', component: MemoryPanel, order: 20 })
  registerActivityKind('memory', 'memory')
  registerActivityView('memory.write', MemoryWriteLine)
}

/** 打开“我的记忆”页（App 启动时填上；右侧面板里的“去我的记忆”用） */
export const memoryNav = { open: () => {} }

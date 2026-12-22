// 多 Agent 协作（设计第 1、2、4 步）的页面注册：右侧“协作”页签、哪些小字提示点开去那里、询问卡片和子 Agent 提示用什么画。

import { t } from '../../shared/i18n'
import { registerActivityKind, registerActivityView, registerPanelTab } from '../../shared/panel'
import AgentActivity from './AgentActivity.vue'
import CardActivity from './CardActivity.vue'
import CollabPanel from './CollabPanel.vue'
import { COLLAB_TAB } from './state'

/** 点开时要告诉“协作”页签是哪条答复的提示（后端 agent/team.go、team_msg.go、desk.go、review.go 发的） */
const AGENT_ACTIVITY_TYPES = ['agent.dispatch', 'agent.message', 'agent.report', 'agent.stop', 'agent.deadlock', 'review', 'plan']

let registered = false

/** 启动时调用一次 */
export function registerCollab() {
  if (registered) return
  registered = true
  // 页签顺序：来源、协作、记忆
  registerPanelTab({ id: COLLAB_TAB, title: () => t('协作'), icon: 'users', component: CollabPanel, order: 10 })
  registerActivityKind('agent', COLLAB_TAB)
  registerActivityKind('plan', COLLAB_TAB)
  for (const type of AGENT_ACTIVITY_TYPES) registerActivityView(type, AgentActivity)
  registerActivityView('card', CardActivity)
}

// 当前登录的是谁、什么角色（GET /api/v1/me）。页面按角色隐藏没有权限的按钮：
//   只读（viewer）：查看、提问；运维（operator）：再加上改知识库、技能、处理故障；管理员（admin）：再加上模型、MCP、操作日志等。
//   用户管理只有根账号 SimpleOps 能用（isRoot）。
// 隐藏按钮只是让界面清爽，真正的权限检查在后端，每个接口都会再查一次。

import { computed, reactive } from 'vue'
import { getMe } from '../api/endpoints'
import type { Me, Role } from '../api/types'
import { t } from './i18n'

const rank: Record<Role, number> = { viewer: 1, operator: 2, admin: 3 }

export const meState = reactive({ me: null as Me | null })

/**
 * 重新读取当前身份（启动时、登录后、改密码后调用）。
 * 读不到时清空（接口返回 401 时 http.ts 会另外发事件让页面回到登录页），并把错误抛给调用方。
 */
export async function reloadMe(): Promise<Me> {
  try {
    meState.me = await getMe()
    return meState.me
  } catch (err) {
    meState.me = null
    throw err
  }
}

/**
 * 个人记忆能不能用：程序开了这项功能（features.user_memory），并且是登录的具体账号
 * （记忆只属于本人；没有账号的安装令牌等用不了）。环境里关没关记忆由后端每次再判断。
 */
export const userMemoryOn = computed(() => !!meState.me?.features?.user_memory && (meState.me?.user_id ?? 0) > 0)

/** 当前账号有没有某个角色的权限 */
export function can(role: Role): boolean {
  const me = meState.me
  return !!me && rank[me.role] >= rank[role]
}

export const canOperate = computed(() => can('operator'))
export const isAdmin = computed(() => can('admin'))
/** 根账号（只有它能管理用户） */
export const isRoot = computed(() => !!meState.me?.root)
/** 运维开发助手（Beta）开着没有：配置 dev_assistant.enabled: false 时关掉，页面上不显示“开发” */
export const devAssistantOn = computed(() => meState.me?.features?.dev_assistant !== false)

export const roleLabels: Record<Role, string> = { viewer: t('只读'), operator: t('运维'), admin: t('管理员') }

/** 各角色能做什么（新建账号时给根账号看） */
export const roleHints: Record<Role, string> = {
  viewer: t('查看页面、提问，不能改任何东西'),
  operator: t('再加上改知识库、技能，处理故障'),
  admin: t('再加上资源登记、模型、工具和 MCP 开关、操作日志'),
}

/** 页面上显示的名字：有显示名用显示名，没有就用用户名 */
export function displayName(me: Pick<Me, 'name' | 'display_name'> | null): string {
  if (!me) return ''
  return me.display_name?.trim() || me.name
}

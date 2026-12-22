/**
 * 资源管理页面的页签。页面顶部的页签、别的页面“去资源管理的某一栏”（例如故障页的“告警接入”、
 * 设定 › 上手检查每行右边的链接）都用这里的 ID。
 * 顺序：项目和环境 › 服务器 › 中间件 › 内置工具 › MCP 接入 › 告警来源。
 * ID 保持不变（hosts 页面上叫“服务器”），别的页面传进来的旧 ID 照样能用。
 */

import { t } from '../../shared/i18n'

export type ResourceSection = 'hosts' | 'middlewares' | 'mcp' | 'builtins' | 'alerts' | 'scopes'

export const resourceSections: { id: ResourceSection; label: string }[] = [
  { id: 'scopes', label: t('项目和环境') },
  { id: 'hosts', label: t('服务器') },
  { id: 'middlewares', label: t('中间件') },
  { id: 'builtins', label: t('内置工具') },
  { id: 'mcp', label: t('MCP 接入') },
  { id: 'alerts', label: t('告警来源') },
]

/** 切到某一栏的请求：n 每次加一，页面只在 n 变了时切换（见 ResourcePanel 的 usedFocus） */
export interface ResourceFocus {
  section: ResourceSection
  n: number
}

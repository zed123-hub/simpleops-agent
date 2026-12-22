// 资源登记里的项目和环境（App 读到后放在这里），来源列表等地方按环境 ID 查名字和颜色用。
// 一套 SimpleOps Agent 只管一个项目，环境 ID 在里面不会重复。

import { ref } from 'vue'
import type { Scope } from '../api/types'

export const knownScopes = ref<Scope[]>([])

/** 按环境 ID 找环境（找不到时为空，例如环境后来删了） */
export const scopeOfEnv = (env: string) => knownScopes.value.find((s) => s.environment === env)

/**
 * 打开的故障、任务、开发单是别的环境的（例如点了通知里的链接）：左侧的环境一起切过去，免得看着这个环境、改的是那个环境。
 * App 接上 scopeNav.follow；环境已经从资源登记里删掉时不切。
 */
export const scopeNav: { follow: (item: Pick<Scope, 'project_id' | 'environment'>) => void } = { follow: () => undefined }

/** 侧栏里选中的环境（App 维护）：右侧面板这类全局组件用它知道“现在在哪个环境” */
export const currentScope = ref<Scope | null>(null)

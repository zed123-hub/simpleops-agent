// 资源登记里的项目和环境（App 读到后放在这里），来源列表等地方按环境 ID 查名字和颜色用。
// 一套 SimpleOps Agent 只管一个项目，环境 ID 在里面不会重复。

import { ref } from 'vue'
import type { Scope } from '../api/types'

export const knownScopes = ref<Scope[]>([])

/** 按环境 ID 找环境（找不到时为空，例如环境后来删了） */
export const scopeOfEnv = (env: string) => knownScopes.value.find((s) => s.environment === env)

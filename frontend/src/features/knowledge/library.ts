// 知识库按环境分库（设计见 docs/design/19-知识库按环境切割.md）的页面小工具：
//   - 库的名字：“开发环境 环境库”“项目通用库”；
//   - 红色环境（用户在环境卡片上选的颜色，一般是生产）和通用库要醒目（放错影响大）。
// 不按文件名、路径里的环境名提醒（项目的环境不一定叫 prd、dev，猜错比不提醒更烦），
// 也不再按名字猜哪个是生产环境（问题 4：颜色由用户自己选）。

import type { KBLibrary, Scope } from '../../api/types'
import { isRedEnv } from '../../shared/envColor'
import { t } from '../../shared/i18n'
import type { EnvOption } from './folders'

/** 是不是要醒目标红的环境（用户把色点选成了红色） */
export const isProduction = (env: EnvOption | undefined) => isRedEnv(env)

/** 环境的显示名：登记里有名字用名字，没有用 ID */
export function envName(environment: string, environments: EnvOption[]): string {
  return environments.find((e) => e.id === environment)?.name || environment
}

/** 库的显示名：环境库用环境的名字（“开发环境 环境库”），通用库是“项目通用库” */
export function libraryName(environment: string, environments: EnvOption[]): string {
  if (!environment) return t('项目通用库')
  const env = environments.find((e) => e.id === environment)
  return t('{v} 环境库', { v: env?.name || environment })
}

/** 导入目标的完整说法：“演示项目 · 开发环境 的环境库”“演示项目 的通用库” */
export function libraryTarget(scope: Scope, lib: KBLibrary, environments: EnvOption[]): string {
  const project = scope.project_name || scope.project_id
  if (!lib.environment) return t('{project} 的通用库', { project })
  const env = environments.find((e) => e.id === lib.environment)
  return t('{project} · {v} 的环境库', { project, v: env?.name || lib.environment })
}

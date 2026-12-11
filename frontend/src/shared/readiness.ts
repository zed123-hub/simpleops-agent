/**
 * 上手检查：回答“这个 Agent 现在能不能用、还缺什么”。
 *   必需（3 项）：对话模型、项目与环境、可查询的数据来源 —— 都是绿色，Agent 就能查问题、带来源回答；
 *   建议（5 项）：向量模型、知识库、告警来源、通知、技能 —— 决定回答和告警处理做得好不好；
 *   可选（2 项）：重排模型、其他账号。
 * 只读现有数据（模型列表、资源登记、知识库统计、技能、告警来源），不额外连接任何东西；
 * 真正去连一遍（调用模型、登录服务器、查 Prometheus、连 MCP）的“全部检查”放在下一版。
 *
 * 两处用：设定 › 上手检查（全部 10 项），对话页顶部的提示（只看必需项，见 requiredProblem）。
 */
import { reactive } from 'vue'
import { getKBSettings, listAlertSources, listResources, listSkills, listUsers } from '../api/endpoints'
import type { KBSettings, ModelProfile, Scope } from '../api/types'
import type { ResourceSection } from '../features/resources/sections'
import type { SettingsSection } from '../features/settings/SettingsView.vue'
import { t } from './i18n'

/** ok 绿：好的；warn 黄：没配，能用但打折扣；error 红：配了但有问题 / 必需项缺失；optional 灰：可选没配 */
export type CheckState = 'ok' | 'warn' | 'error' | 'optional'
export type CheckTier = 'required' | 'suggested' | 'optional'

/** 每行右边的链接打开哪里 */
export type CheckTarget =
  | { page: 'settings'; section: SettingsSection }
  | { page: 'resources'; section: ResourceSection }
  | { page: 'knowledge' }

export interface Check {
  id: string
  tier: CheckTier
  title: string
  state: CheckState
  detail: string
  /** 去修改的地方；没有权限的人不显示 */
  action?: { label: string; target: CheckTarget; adminOnly?: boolean }
}

export const tierLabels: Record<CheckTier, string> = { required: t('必需'), suggested: t('建议'), optional: t('可选') }

/** 资源登记里和“能不能查询”有关的几个数 */
export interface SourceCounts {
  hosts: number
  middlewares: number
  mcp: number
}

/** 对话模型这一项：至少一个真实模型能用 */
export function modelCheck(profiles: ModelProfile[]): Check {
  const usable = profiles.filter((p) => !p.error)
  const real = usable.filter((p) => p.provider !== 'demo')
  const broken = profiles.filter((p) => p.error)
  const def = profiles.find((p) => p.is_default)
  let state: CheckState = 'ok'
  let detail = t('{n} 个可用，默认 {name}', { n: real.length, name: def?.display_name ?? t('未设置') })
  if (!real.length) {
    state = 'error'
    detail = usable.length ? t('只有演示模型，回答不是真实分析') : profiles.length ? t('配置的模型都用不了，需要重新填 key') : t('还没有配置模型')
  } else if (broken.length) {
    detail += t('；{n} 个用不了', { n: broken.length })
  }
  return {
    id: 'model',
    tier: 'required',
    title: t('对话模型'),
    state,
    detail,
    action: { label: t('设定 › 模型'), target: { page: 'settings', section: 'model' } },
  }
}

export function scopeCheck(scope: Scope | null): Check {
  return {
    id: 'scope',
    tier: 'required',
    title: t('项目与环境'),
    state: scope ? 'ok' : 'error',
    detail: scope ? t('当前：{project_name} / {environment_name}', { project_name: scope.project_name, environment_name: scope.environment_name }) : t('还没有登记项目和环境'),
    action: { label: t('资源管理 › 环境与项目'), target: { page: 'resources', section: 'scopes' }, adminOnly: true },
  }
}

export function sourcesCheck(counts: SourceCounts | null): Check {
  const total = counts ? counts.hosts + counts.middlewares + counts.mcp : 0
  return {
    id: 'sources',
    tier: 'required',
    title: t('可查询的数据来源'),
    state: total ? 'ok' : 'error',
    detail: !counts
      ? t('读不到资源登记')
      : total
        ? t('服务器 {hosts} · 中间件 {middlewares} · MCP {mcp}', { hosts: counts.hosts, middlewares: counts.middlewares, mcp: counts.mcp })
        : t('这个环境还没登记服务器、中间件或 MCP：Agent 只能查知识库、回答一般问题，查不了实时状态'),
    action: { label: t('资源管理'), target: { page: 'resources', section: counts?.hosts ? 'mcp' : 'hosts' }, adminOnly: true },
  }
}

/**
 * 对话页顶部提示用：必需项缺了哪一项，返回一句话；都齐了返回空字符串。
 * 只看已经在手上的数据（模型列表在进主界面时就读好了），资源登记由调用方读。
 */
export function requiredProblem(profiles: ModelProfile[], scope: Scope | null, counts: SourceCounts | null): string {
  const model = modelCheck(profiles)
  if (model.state !== 'ok') return t('Agent 还不能真正回答：{detail}', { detail: model.detail })
  if (!scope) return t('Agent 还不能查询：还没有登记项目和环境')
  if (counts && counts.hosts + counts.middlewares + counts.mcp === 0) return t('这个环境还没登记服务器、中间件或 MCP：Agent 只能查知识库、回答一般问题，查不了实时状态')
  return ''
}

/** 设定 › 上手检查 的完整状态 */
export function useReadiness() {
  const state = reactive({ loading: false, checks: [] as Check[] })

  async function load(profiles: ModelProfile[], scope: Scope | null, root: boolean) {
    state.loading = true
    const [resources, kb, skills, alerts, users] = await Promise.allSettled([
      scope ? listResources(scope) : Promise.reject(new Error(t('没有环境'))),
      getKBSettings(),
      listSkills(),
      scope ? listAlertSources(scope) : Promise.reject(new Error(t('没有环境'))),
      root ? listUsers() : Promise.reject(new Error(t('只有根账号能看'))),
    ])
    const res = resources.status === 'fulfilled' ? resources.value : null
    const counts: SourceCounts | null = res
      ? { hosts: res.hosts.length, middlewares: res.middlewares.length, mcp: (res.mcp_servers ?? []).length }
      : null
    const kbs: KBSettings | null = kb.status === 'fulfilled' ? kb.value : null
    const checks: Check[] = [modelCheck(profiles), scopeCheck(scope), sourcesCheck(scope ? counts : null)]

    // —— 建议 ——
    const embedding: Check = {
      id: 'embedding',
      tier: 'suggested',
      title: t('知识库向量模型'),
      state: 'warn',
      detail: t('没配置，只用关键词检索'),
      action: { label: t('设定 › 模型'), target: { page: 'settings', section: 'model' } },
    }
    if (kbs?.active) Object.assign(embedding, { state: 'ok', detail: t('{model} · {dims} 维', { model: kbs.active.model, dims: kbs.active.dims }) })
    else if (kbs?.building) Object.assign(embedding, { state: 'warn', detail: t('正在建向量（{done} / {total}）', { done: kbs.building.done, total: kbs.building.total }) })
    else if (!kbs) Object.assign(embedding, { detail: t('读不到知识库设定') })
    if (kbs?.building?.error) Object.assign(embedding, { state: 'error', detail: t('建向量出错：{error}', { error: kbs.building.error }) })
    checks.push(embedding)

    const docs = kbs?.stats.documents ?? 0
    checks.push({
      id: 'knowledge',
      tier: 'suggested',
      title: t('知识库'),
      state: docs ? 'ok' : 'warn',
      detail: docs ? t('{docs} 篇文档（草稿 {drafts}）', { docs, drafts: kbs?.stats.drafts ?? 0 }) : t('还没有文档，回答只能靠现查'),
      action: { label: t('知识库'), target: { page: 'knowledge' } },
    })

    const sources = res?.alert_sources ?? []
    checks.push({
      id: 'alerts',
      tier: 'suggested',
      title: t('告警来源'),
      state: sources.length ? 'ok' : 'warn',
      detail: sources.length ? t('{n} 个，{auto} 个自动调查', { n: sources.length, auto: sources.filter((s) => s.auto_investigate).length }) : t('没有，监控告警进不来'),
      action: { label: t('资源管理 › 告警来源'), target: { page: 'resources', section: 'alerts' }, adminOnly: true },
    })

    // 按环境的通知规则（资源管理 › 环境卡片），渠道在 设定 › 通知
    const plan = alerts.status === 'fulfilled' ? alerts.value.notify : undefined
    const notify: Check = {
      id: 'notify',
      tier: 'suggested',
      title: t('通知'),
      state: 'warn',
      detail: t('调查结论不发给任何人'),
      action: { label: t('资源管理 › 环境卡片'), target: { page: 'resources', section: 'scopes' }, adminOnly: true },
    }
    const done = plan?.events.investigated ?? []
    if (plan?.problem) Object.assign(notify, { state: 'error', detail: plan.problem })
    else if (done.length) Object.assign(notify, { state: 'ok', detail: t('调查完成后发到 {n} 个渠道', { n: done.length }) })
    else if (plan?.rules) Object.assign(notify, { detail: t('有通知规则，但没有选“调查完成”或渠道已停用') })
    checks.push(notify)

    const skillList = skills.status === 'fulfilled' ? skills.value.skills : []
    const enabledSkills = skillList.filter((s) => s.enabled).length
    checks.push({
      id: 'skills',
      tier: 'suggested',
      title: t('技能'),
      state: enabledSkills ? 'ok' : 'warn',
      detail: enabledSkills ? t('{enabledSkills} 个启用', { enabledSkills }) : t('没有启用的排查步骤'),
      action: { label: t('设定 › 技能'), target: { page: 'settings', section: 'skills' } },
    })

    // —— 可选 ——
    checks.push({
      id: 'rerank',
      tier: 'optional',
      title: t('重排模型'),
      state: kbs?.rerank?.url ? 'ok' : 'optional',
      detail: kbs?.rerank?.url ? kbs.rerank.model : t('没配置'),
      action: { label: t('设定 › 模型'), target: { page: 'settings', section: 'model' } },
    })
    const userList = users.status === 'fulfilled' ? users.value.users : null
    checks.push({
      id: 'users',
      tier: 'optional',
      title: t('其他账号'),
      state: userList && userList.length > 1 ? 'ok' : 'optional',
      detail: userList ? (userList.length > 1 ? t('{v} 个', { v: userList.length - 1 }) : t('只有根账号')) : t('由根账号管理'),
      action: root ? { label: t('设定 › 用户管理'), target: { page: 'settings', section: 'users' } } : undefined,
    })

    state.checks = checks
    state.loading = false
  }

  return { state, load }
}

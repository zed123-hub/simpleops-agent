/**
 * 运维开发助手（开发单）的接口和类型。
 * 单独放一个文件，不往 endpoints.ts / types.ts 里加，免得和主线同时改的文件冲突。
 * 后端见 backend/internal/devwork 和 httpapi/devwork_handler.go，说明见 docs/design/27-运维开发助手.md。
 */
import { downloadFile, request } from './http'
import type { Scope } from './types'

/** 阶段种类：doc 文档、params 参数表、code 自动化代码（第二版） */
export type StageKind = 'doc' | 'params' | 'code'
/** 阶段状态：pending 未开始、drafting Agent 起草中、review 待审阅、final 已定稿 */
export type StageStatus = 'pending' | 'drafting' | 'review' | 'final'
/** 开发单状态：active 进行中、published 已合并进开发资料 */
export type WorkStatus = 'active' | 'published'

/**
 * 检查结果的分组：source 出处和内容（存在版本里）；network 网络、constraint 组织约束、
 * consistency 前后阶段一致（这三组每次打开时按最新的约束和前面阶段现算）
 */
export type DevCheckGroup = 'source' | 'network' | 'constraint' | 'consistency'

/** 检查结果：error 定稿前要处理（或确认后定稿）、warn 提醒、info 说明 */
export interface DevCheck {
  level: 'error' | 'warn' | 'info'
  code: string
  /** 参数表的第几行（从 1 起），没有表示不针对某一行 */
  row?: number
  message: string
  group?: DevCheckGroup
}

/** 出处种类：evidence 来源编号、requirement 需求、stage 前面的阶段、base 现状（合并前就有的值）、pending 待确认、manual 人工填写 */
export type SourceKind = 'evidence' | 'requirement' | 'stage' | 'base' | 'pending' | 'manual'

/** 参数表的一行 */
export interface ParamRow {
  category: string
  name: string
  value: string
  /** 出处，原样显示：[E3]、需求、阶段2、待确认、人写的说明 */
  source: string
  source_kind: SourceKind
  evidence?: string[]
  stage?: number
  note: string
}

export interface DevWork {
  id: number
  project_id: string
  environment: string
  name: string
  requirement: string
  platform: string
  focus: string[]
  owner: string
  status: WorkStatus
  token_limit: number
  tokens_used: number
  /** 上次合并到的库：环境 ID，空字符串是通用库，null 是还没合并过 */
  kb_environment: string | null
  kb_folder_id: number | null
  published_at: string | null
  created_by: string
  updated_by: string
  created_at: string
  updated_at: string
}

export interface DevStageBrief {
  id: number
  seq: number
  name: string
  kind: StageKind
  status: StageStatus
  stale: boolean
  version: number
}

export interface DevWorkSummary extends DevWork {
  stages: DevStageBrief[]
}

export interface DevStage {
  id: number
  work_id: number
  seq: number
  name: string
  kind: StageKind
  status: StageStatus
  /** 前面的阶段重新打开改过，这一段可能要跟着更新 */
  stale: boolean
  stale_reason: string
  template_doc_ids: number[]
  current_version: number
  /** 合并到哪一篇开发资料：类别 ID（空是旧开发单，没有类别）、已有文档（空是新建）、新文档的标题（空用开发单名称） */
  category: string
  target_doc_id: number | null
  target_name: string
  /** 起草时读到的那篇文档的版本号（0 表示不是在它上面改的） */
  target_base_version: number
  gen_mode: '' | 'draft' | 'revise'
  gen_instruction: string
  gen_by: string
  gen_started_at: string | null
  gen_conversation_id: number | null
  last_error: string
  finalized_by: string
  finalized_at: string | null
  kb_document_id: number | null
  created_at: string
  updated_at: string
}

export interface DevStageView extends DevStage {
  /** 类别名（类别被删掉时为空） */
  category_name: string
  /** 合并到的位置，例如“开发资料/01-概要设计/网络概要设计” */
  target_path: string
  can_draft: boolean
  block_reason?: string
  pending: number
  errors: number
  warnings: number
}

export interface DevWorkDetail extends DevWork {
  stages: DevStageView[]
}

export interface DevArtifact {
  id: number
  stage_id: number
  work_id: number
  version: number
  kind: 'doc' | 'params' | 'files'
  content: string
  params?: ParamRow[]
  checks: DevCheck[] | null
  author_kind: 'agent' | 'human'
  author: string
  note: string
  conversation_id: number | null
  message_id: number | null
  input_tokens: number
  output_tokens: number
  created_at: string
}

export interface DevVersionInfo {
  version: number
  author_kind: 'agent' | 'human'
  author: string
  note: string
  conversation_id: number | null
  input_tokens: number
  output_tokens: number
  created_at: string
}

export interface DevStageDetail {
  stage: DevStage
  versions: DevVersionInfo[]
  current: DevArtifact | null
}

export interface DevStageInput {
  /** 已有阶段的 ID，新加的阶段不填 */
  id?: number
  name: string
  kind: StageKind
  template_doc_ids: number[]
  category?: string
  target_doc_id?: number | null
  target_name?: string
}

export interface DevWorkInput {
  name: string
  requirement: string
  platform: string
  focus: string[]
  owner: string
  token_limit: number
  stages: DevStageInput[]
}

export interface DevWorkListResponse {
  works: DevWorkSummary[]
  focus_options: { id: string; label: string }[]
  default_stages: DevStageInput[]
  limits: { max_iterations: number; max_tokens: number; timeout_minutes: number }
  layout: DevLayout
}

/** 开发资料的一个类别（知识库里的一个文件夹）：id 不随改名变化 */
export interface DevCategory {
  id: string
  name: string
  kind: 'doc' | 'params'
}

/** 项目的开发资料结构：根文件夹、放在哪个库（environment 各环境的环境库 / common 项目通用库）、类别 */
export interface DevLayout {
  project_id: string
  root: string
  library: 'environment' | 'common'
  categories: DevCategory[]
  updated_by: string
  updated_at: string
  /** 项目保存过自己的结构（否则是默认的三类） */
  saved: boolean
}

/** 开发资料里的一篇文档 */
export interface DevDoc {
  id: number
  title: string
  version: number
  /** 最近一个版本的说明（合并的写“开发单 #N「名称」…”） */
  note: string
  updated_by: string
  updated_at: string
  /** 导出给 Git 时的路径 */
  file: string
}

export interface DevCategoryDocs extends DevCategory {
  folder_id: number | null
  documents: DevDoc[]
}

/** 一个环境看到的开发资料 */
export interface DevDocs {
  layout: DevLayout
  /** 开发资料所在的库：环境 ID，空字符串是通用库 */
  environment: string
  root_folder_id: number | null
  categories: DevCategoryDocs[]
  /** 根文件夹下不属于任何类别的文档 */
  other: DevDoc[]
}

/** 合并预览里的一个阶段 */
export interface DevMergeTarget {
  stage_id: number
  seq: number
  stage: string
  kind: StageKind
  category: string
  title: string
  path: string
  file: string
  environment: string
  /** 要出新版本的已有文档，null 是新建 */
  document_id: number | null
  current_version: number
  base_version: number
  /** 要人确认的原因（起草后被改过、同名文档已存在……） */
  conflict?: string
  note?: string
}

export interface DevMergePlan {
  environment: string
  root: string
  /** 现在不能合并的原因 */
  blocked?: string
  conflicts: number
  targets: DevMergeTarget[]
}

export interface DevMergeResult {
  work: DevWork
  documents: (DevMergeTarget & { document_id: number; version: number; created: boolean; unchanged: boolean })[]
  /** 建议的 Git 提交说明 */
  commit_message: string
}

export interface DevLayoutResult {
  layout: DevLayout
  /** 知识库里跟着改名的文件夹 */
  renamed: string[]
  /** 没能改名的 */
  warnings: string[]
}

/** 定稿被拦下时（409）返回的问题清单 */
export interface DevConfirm {
  pending: number
  /** 检查出的错误（含违反组织约束） */
  errors: string[]
  /** 和前面阶段、需求对不上的地方（跨阶段一致性检查） */
  mismatches?: string[]
}

/** 组织约束里程序会检查的规则 */
export interface DevRules {
  /** 新划分的网段都必须落在这些网段里；空表示不限 */
  allowed_cidrs: string[]
  /** 已被占用、不能再用的网段 */
  reserved_cidrs: string[]
  /** 不许对 0.0.0.0/0 开放的端口 */
  forbidden_public_ports: number[]
  /** 参数表里必须有的参数名 */
  required_params: string[]
}

/** 一份组织约束：environment 为空是项目通用约束；id 为 0 表示还没写过 */
export interface DevConstraint {
  id: number
  project_id: string
  environment: string
  content: string
  rules: DevRules
  updated_by: string
  created_at: string
  updated_at: string
}

/** 一个环境能看到的两份约束 */
export interface DevConstraints {
  project: DevConstraint
  environment: DevConstraint
}

const base = '/api/v1/dev-works'
const stagePath = (id: number, stage: number) => `${base}/${id}/stages/${stage}`

export const listDevWorks = (scope: Scope) =>
  request<DevWorkListResponse>(`${base}?${new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })}`)

export const getDevWork = (id: number) => request<DevWorkDetail>(`${base}/${id}`)

export const createDevWork = (scope: Scope, input: DevWorkInput) =>
  request<DevWorkDetail>(base, {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, ...input }),
  })

export const updateDevWork = (id: number, input: DevWorkInput) =>
  request<DevWorkDetail>(`${base}/${id}`, { method: 'PUT', body: JSON.stringify(input) })

export const deleteDevWork = (id: number) => request<void>(`${base}/${id}`, { method: 'DELETE' })

/** 合并前的预览：每个阶段合并到哪一篇、哪些要确认 */
export const getDevMergePlan = (id: number) => request<DevMergePlan>(`${base}/${id}/merge-plan`)

/** 合并进开发资料。有要确认的文档时没带 overwrite 抛 ApiError 409，data.plan 是预览 */
export const mergeDevWork = (id: number, overwrite = false) =>
  request<DevMergeResult>(`${base}/${id}/merge`, { method: 'POST', body: JSON.stringify({ overwrite }) })

export const getDevStage = (id: number, stage: number) => request<DevStageDetail>(stagePath(id, stage))

export const getDevArtifact = (id: number, stage: number, version: number) =>
  request<DevArtifact>(`${stagePath(id, stage)}/versions/${version}`)

/** 人工编辑保存成新的一版：baseVersion 是在哪一版上改的（别人刚保存过时后端会拒绝） */
export const saveDevStage = (id: number, stage: number, edit: { base_version: number; content?: string; params?: ParamRow[]; note?: string }) =>
  request<DevArtifact>(`${stagePath(id, stage)}/content`, { method: 'PUT', body: JSON.stringify(edit) })

/** 把要合并到的那篇开发资料的现状存成一版，人直接在上面改（不用 Agent 起草） */
export const startDevStageFromBase = (id: number, stage: number) =>
  request<DevArtifact>(`${stagePath(id, stage)}/start-from-base`, { method: 'POST' })

/** 让 Agent 起草（instruction 是可选的补充要求） */
export const draftDevStage = (id: number, stage: number, instruction = '') =>
  request<DevStage>(`${stagePath(id, stage)}/draft`, { method: 'POST', body: JSON.stringify({ instruction }) })

/** 让 Agent 按意见修改当前版本 */
export const reviseDevStage = (id: number, stage: number, instruction: string) =>
  request<DevStage>(`${stagePath(id, stage)}/revise`, { method: 'POST', body: JSON.stringify({ instruction }) })

export const stopDevStage = (id: number, stage: number) => request<DevStage>(`${stagePath(id, stage)}/stop`, { method: 'POST' })

/** 定稿。还有待确认的参数、检查错误、和前面阶段对不上时抛 ApiError 409，data.confirm 是问题清单，确认后带 acceptIssues 再调 */
export const finalizeDevStage = (id: number, stage: number, acceptIssues = false) =>
  request<DevStage>(`${stagePath(id, stage)}/finalize`, { method: 'POST', body: JSON.stringify({ accept_issues: acceptIssues }) })

export const reopenDevStage = (id: number, stage: number) => request<DevStage>(`${stagePath(id, stage)}/reopen`, { method: 'POST' })

/** 前面的阶段改过后，确认这一段不用跟着改 */
export const keepDevStage = (id: number, stage: number) => request<DevStage>(`${stagePath(id, stage)}/keep`, { method: 'POST' })

/** 参数表导出 CSV（Excel 直接打开） */
export const exportDevParams = (id: number, stage: number, version: number, name: string) =>
  downloadFile(`${stagePath(id, stage)}/versions/${version}/params.csv`, name)

/** 读一个环境的组织约束（项目通用 + 本环境） */
export const getDevConstraints = (scope: Scope) =>
  request<DevConstraints>(`/api/v1/dev-constraints?${new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })}`)

/** 保存一份组织约束：environment 为空字符串是项目通用约束（要管理员） */
export const saveDevConstraints = (projectId: string, environment: string, input: { content: string; rules: DevRules }) =>
  request<DevConstraint>('/api/v1/dev-constraints', {
    method: 'PUT',
    body: JSON.stringify({ project_id: projectId, environment, ...input }),
  })

/** 读项目的开发资料结构 */
export const getDevLayout = (projectId: string) =>
  request<DevLayout>(`/api/v1/dev-layout?${new URLSearchParams({ project_id: projectId })}`)

/** 保存项目的开发资料结构（要管理员）：类别 id 为空表示新加的 */
export const saveDevLayout = (projectId: string, input: { root: string; library: string; categories: DevCategory[] }) =>
  request<DevLayoutResult>('/api/v1/dev-layout', { method: 'PUT', body: JSON.stringify({ project_id: projectId, ...input }) })

/** 按类别列出一个环境看到的开发资料 */
export const getDevDocs = (scope: Scope) =>
  request<DevDocs>(`/api/v1/dev-docs?${new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })}`)

/** 把开发资料打成 zip 下载（解压到 Git 仓库里覆盖后提交） */
export const exportDevDocs = (scope: Scope, name: string) =>
  downloadFile(`/api/v1/dev-docs/export.zip?${new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })}`, name)

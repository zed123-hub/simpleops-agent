// 所有后端接口集中在这里，页面组件只调用这些函数，不直接拼地址。

import { tb, tbFields } from '../shared/i18n'
import { request, uploadWithProgress } from './http'
import type {
  APIToken,
  ChatVisionView,
  KBPlatformInfo,
  KBProject,
  KnowledgeLink,
  KnowledgeBinding,
  KnowledgePlatformInfo,
  KnowledgePlatformInput,
  KnowledgePlatformView,
  GeneratedKeypair,
  HostItem,
  HostProbeResponse,
  InventoryMove,
  MiddlewareProbeResponse,
  OnboardingInfo,
  OnboardingState,
  OnboardingUpdate,
  VendorDocsSettings,
  VendorDocsSettingsValues,
  VendorRequest,
  VendorTestResponse,
  AlertSourceInfo,
  CapabilityKind,
  CapabilityOverview,
  Conversation,
  ConversationSkill,
  Credential,
  MCPProbe,
  MCPServerItem,
  Folder,
  Host,
  Incident,
  IncidentDetail,
  IncidentStatus,
  Info,
  NotifyChannel,
  NotifyChannelInput,
  NotifyEventId,
  NotifyKind,
  NotifyPlan,
  NotifyRule,
  NotifyRulesResponse,
  NotifySummary,
  ProductDocPage,
  RunSettings,
  RunSettingsValues,
  ProductDocsInfo,
  InventoryChange,
  KBCitationState,
  KBDocument,
  KBDocumentView,
  KBEmbeddingInput,
  KBEvalCase,
  KBEvalReport,
  KBFolder,
  KBGitInput,
  KBGitRun,
  KBGitSource,
  KBGitTestResult,
  KBLibrary,
  KBRetrieval,
  KBSaveResult,
  KBSearchMode,
  KBSearchResult,
  KBSettings,
  KBReparseResult,
  KBVisionInput,
  KBVisionTestResult,
  KBVisionView,
  KBStatus,
  KBTrashItem,
  KBUploadResult,
  KBVersion,
  KBVersionFile,
  ChatAttachment,
  SheetView,
  DiagramView,
  Me,
  Role,
  SensitiveMode,
  AuditLog,
  DatabaseInfo,
  DatabaseLocation,
  DatabaseProbe,
  DatabaseSwitchInput,
  Transcript,
  TurnState,
  MCPServer,
  Middleware,
  ModelProfile,
  ModelRequest,
  ModelTestResult,
  Provider,
  Scope,
  Skill,
  Task,
  TaskDefaults,
  TaskDraft,
  TaskInput,
  TaskItem,
  TaskRun,
  TaskSchedule,
  TaskHook,
  Silence,
  SilenceMatcher,
  SkillInput,
  SkillMode,
  UsageBucket,
  UsageSummary,
  UsageTimeline,
  User,
  UserInput,
} from './types'

/** 把项目和环境拼成查询参数 */
function scopeQuery(scope: Pick<Scope, 'project_id' | 'environment'>): string {
  return new URLSearchParams({ project_id: scope.project_id, environment: scope.environment }).toString()
}

// —— 系统与资源 ——

export const getInfo = () => request<Info>('/api/v1/info')

/** 设定 › 并发与重试（管理员）：同时回答上限、模型限流时自动重试几次，保存后立即生效 */
export const getRunSettings = () => request<RunSettings>('/api/v1/settings/runtime')
export const saveRunSettings = (v: RunSettingsValues) =>
  request<RunSettings>('/api/v1/settings/runtime', { method: 'PUT', body: JSON.stringify(v) })

/** 官方文档（使用手册）：是否可用、网上的地址；取一页给右侧预览（只能取目录里的页） */
export const getProductDocsInfo = () => request<ProductDocsInfo>('/api/v1/product-docs')
export const getProductDocPage = (name: string) =>
  request<ProductDocPage>(`/api/v1/product-docs/pages/${encodeURIComponent(name)}`)

export const listScopes = () => request<{ scopes: Scope[] }>('/api/v1/scopes')

export const listResources = (scope: Scope) =>
  request<{
    timezone: string
    hosts: Host[]
    middlewares: Middleware[]
    mcp_servers: MCPServer[]
    alert_sources: AlertSourceInfo[]
  }>(`/api/v1/resources?${scopeQuery(scope)}`)

// —— 会话 ——

export const listConversations = (scope: Scope) =>
  request<{ conversations: Conversation[] }>(`/api/v1/conversations?${scopeQuery(scope)}`)

export const createConversation = (scope: Scope) =>
  request<Conversation>('/api/v1/conversations', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment }),
  })

/** 修改会话：改名传 title；移到文件夹传 folder_id（0 表示移出文件夹）；换模型传 model_id（0 表示跟随默认） */
export const updateConversation = (id: number, change: { title?: string; folder_id?: number; model_id?: number }) =>
  request<Conversation>(`/api/v1/conversations/${id}`, { method: 'PATCH', body: JSON.stringify(change) })

export const deleteConversation = (id: number) => request<void>(`/api/v1/conversations/${id}`, { method: 'DELETE' })

/** 打开会话：全部消息 + 记忆摘要 + 进行中的回答（如果有） */
export const listMessages = (conversationId: number) =>
  request<Transcript>(`/api/v1/conversations/${conversationId}/messages`)

/** 提问接口的地址（流式返回，配合 openStream 使用）。回答在服务端后台进行，断开连接不会停。 */
export const askPath = (conversationId: number) => `/api/v1/conversations/${conversationId}/messages`

/** 接着看进行中的回答：先补发已经发生的事件，再推后续进度（配合 openStream 使用） */
export const turnEventsPath = (conversationId: number) => `/api/v1/conversations/${conversationId}/turn/events`

/** 查询进行中的回答（没有时 turn 为 null） */
export const getTurn = (conversationId: number) =>
  request<{ turn: TurnState | null }>(`/api/v1/conversations/${conversationId}/turn`)

/** 停止进行中的回答（只能停自己问的；故障调查的自动回答由运维及以上角色停） */
export const stopTurn = (conversationId: number) =>
  request<void>(`/api/v1/conversations/${conversationId}/turn/stop`, { method: 'POST' })

// —— 会话文件夹 ——

export const listFolders = (scope: Scope) => request<{ folders: Folder[] }>(`/api/v1/folders?${scopeQuery(scope)}`)

export const createFolder = (scope: Scope, name: string) =>
  request<Folder>('/api/v1/folders', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, name }),
  })

export const renameFolder = (id: number, name: string) =>
  request<Folder>(`/api/v1/folders/${id}`, { method: 'PATCH', body: JSON.stringify({ name }) })

export const deleteFolder = (id: number) => request<void>(`/api/v1/folders/${id}`, { method: 'DELETE' })

// —— 模型设置 ——

export const listProviders = () => request<{ providers: Provider[] }>('/api/v1/model/providers').then(tbFields)

export const listModelProfiles = () => request<{ profiles: ModelProfile[] }>('/api/v1/model/profiles').then(tbFields)

/** 新增模型：后端会先真实调用一次，通过才保存 */
export const createModelProfile = (req: ModelRequest) =>
  request<ModelProfile>('/api/v1/model/profiles', { method: 'POST', body: JSON.stringify(req) })

export const updateModelProfile = (id: number, req: ModelRequest) =>
  request<ModelProfile>(`/api/v1/model/profiles/${id}`, { method: 'PUT', body: JSON.stringify(req) })

export const deleteModelProfile = (id: number) => request<void>(`/api/v1/model/profiles/${id}`, { method: 'DELETE' })

export const setDefaultModel = (id: number) =>
  request<{ profiles: ModelProfile[] }>(`/api/v1/model/profiles/${id}/default`, { method: 'PUT' })

/** token 用量（按模型汇总）。from、to 不传表示不限 */
export function getUsage(from?: Date, to?: Date) {
  const query = new URLSearchParams()
  if (from) query.set('from', toRFC3339(from))
  if (to) query.set('to', toRFC3339(to))
  const text = query.toString()
  return request<UsageSummary>(`/api/v1/usage${text ? '?' + text : ''}`).then(tbFields)
}

/** 按天 / 周 / 月、按模型的 token 用量。“一天”按浏览器所在的时区划分 */
export function getUsageTimeline(bucket: UsageBucket, from?: Date, to?: Date) {
  const query = new URLSearchParams({ bucket, tz: Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' })
  if (from) query.set('from', toRFC3339(from))
  if (to) query.set('to', toRFC3339(to))
  return request<UsageTimeline>(`/api/v1/usage/timeline?${query}`).then(tbFields)
}

/** 带本地时区偏移的 RFC 3339 时间，例如 2026-12-08T00:00:00+09:00 */
function toRFC3339(date: Date): string {
  const pad = (n: number) => String(Math.abs(n)).padStart(2, '0')
  const offset = -date.getTimezoneOffset()
  const sign = offset >= 0 ? '+' : '-'
  return (
    `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}` +
    `T${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}` +
    `${sign}${pad(Math.floor(Math.abs(offset) / 60))}:${pad(Math.abs(offset) % 60)}`
  )
}

export const testModelSettings = (req: ModelRequest) =>
  request<ModelTestResult>('/api/v1/model/test', { method: 'POST', body: JSON.stringify(req) })

export const listRemoteModels = (req: ModelRequest) =>
  request<{ models: string[] }>('/api/v1/model/models', { method: 'POST', body: JSON.stringify(req) })

// —— 资源管理（修改）与凭据 ——

export const getInventory = () =>
  request<{ path: string; writable: boolean; readonly_reason?: string; document: string }>('/api/v1/inventory')

export const replaceInventory = (document: string) =>
  request<{ ok: true }>('/api/v1/inventory', { method: 'PUT', body: document })

export const changeInventory = (change: InventoryChange) =>
  request<{ ok: true }>('/api/v1/inventory/changes', { method: 'POST', body: JSON.stringify(change) })

export const listCredentials = () => request<{ credentials: Credential[] }>('/api/v1/credentials')

/** 用还没保存的 MCP 登记试连一次，列出服务提供的全部工具和默认勾选建议（只给管理员） */
export const probeMCP = (server: MCPServerItem) =>
  request<MCPProbe>('/api/v1/mcp/probe', { method: 'POST', body: JSON.stringify({ server }) })

export const putCredential = (name: string, value: string) =>
  request<Credential>(`/api/v1/credentials/${encodeURIComponent(name)}`, {
    method: 'PUT',
    body: JSON.stringify({ value }),
  })

export const deleteCredential = (name: string) =>
  request<void>(`/api/v1/credentials/${encodeURIComponent(name)}`, { method: 'DELETE' })

// —— 知识库：库（docs/design/19）——
// 查看用查询参数 project_id + environment（空是通用库）；新建、上传要明确说放进哪个库：
// 环境库填 environment，通用库填 common: true（两个都不填后端会拒绝，防止漏了环境悄悄进通用库）。

/** 查询参数：project_id、environment */
function libraryParams(lib: KBLibrary): URLSearchParams {
  return new URLSearchParams({ project_id: lib.project_id, environment: lib.environment })
}

/** 新建、上传时说明放进哪个库 */
function libraryTarget(lib: KBLibrary): { project_id: string; environment?: string; common?: true } {
  return lib.environment ? { project_id: lib.project_id, environment: lib.environment } : { project_id: lib.project_id, common: true }
}

/** 把文档换到别的库（只有管理员）：environment 为空表示通用库；folderId 是目标库里的目录，空表示根目录 */
export const moveKBDocumentLibrary = (id: number, environment: string, folderId: number | null = null) =>
  request<KBDocument>(`/api/v1/knowledge/documents/${id}/library`, {
    method: 'POST',
    body: JSON.stringify({ ...(environment ? { environment } : { common: true }), folder_id: folderId }),
  })

/** 把整个目录（子目录和文档一起）换到别的库的根目录（只有管理员） */
export const moveKBFolderLibrary = (id: number, environment: string) =>
  request<{ folder: KBFolder; documents_moved: number }>(`/api/v1/knowledge/folders/${id}/library`, {
    method: 'POST',
    body: JSON.stringify(environment ? { environment } : { common: true }),
  })

// —— 知识库：Git 同步（docs/design/26）——

/** 一个库里绑定的 Git 来源 */
export const listGitSources = (lib: KBLibrary) =>
  request<{ sources: KBGitSource[] }>(`/api/v1/knowledge/git-sources?${libraryParams(lib)}`)

export const getGitSource = (id: number) => request<KBGitSource>(`/api/v1/knowledge/git-sources/${id}`)

/** 绑定（只有管理员）：绑定已有的空文件夹（folder_id）或在库的根目录新建一个（new_folder），然后马上同步一次 */
export const createGitSource = (lib: KBLibrary, input: KBGitInput) =>
  request<{ source: KBGitSource; run: KBGitRun | null }>('/api/v1/knowledge/git-sources', {
    method: 'POST',
    body: JSON.stringify({ ...libraryTarget(lib), ...input }),
  })

export const updateGitSource = (id: number, input: KBGitInput) =>
  request<KBGitSource>(`/api/v1/knowledge/git-sources/${id}`, { method: 'PUT', body: JSON.stringify(input) })

/** 解除绑定：文件夹变回普通文件夹；trash 为 true 时同步来的文档移进回收站 */
export const deleteGitSource = (id: number, trash: boolean) =>
  request<{ documents_trashed: number }>(`/api/v1/knowledge/git-sources/${id}?trash_documents=${trash ? 1 : 0}`, { method: 'DELETE' })

/** 测试连接：连不上时 ok=false、error 是原因 */
export const testGitSource = (lib: KBLibrary, input: KBGitInput) =>
  request<{ ok: boolean; error?: string; result?: KBGitTestResult }>('/api/v1/knowledge/git-sources/test', {
    method: 'POST',
    body: JSON.stringify({ project_id: lib.project_id, environment: lib.environment, ...input }),
  })

/** 立即同步（运维；通用库里的要管理员） */
export const syncGitSource = (id: number) => request<KBGitRun>(`/api/v1/knowledge/git-sources/${id}/sync`, { method: 'POST' })

export const listGitRuns = (id: number) => request<{ runs: KBGitRun[] }>(`/api/v1/knowledge/git-sources/${id}/runs`)

export const getGitRun = (id: number, runId: number) => request<KBGitRun>(`/api/v1/knowledge/git-sources/${id}/runs/${runId}`)

// —— 知识库：目录 ——

export const listKBFolders = (lib: KBLibrary) =>
  request<{ folders: KBFolder[] }>(`/api/v1/knowledge/folders?${libraryParams(lib)}`)

export const createKBFolder = (lib: KBLibrary, parentId: number | null, name: string) =>
  request<KBFolder>('/api/v1/knowledge/folders', {
    method: 'POST',
    body: JSON.stringify({ ...libraryTarget(lib), parent_id: parentId, name }),
  })

export const renameKBFolder = (id: number, name: string) =>
  request<KBFolder>(`/api/v1/knowledge/folders/${id}`, { method: 'PATCH', body: JSON.stringify({ name }) })

/** 移动目录（parentId 为空表示移到根目录） */
export const moveKBFolder = (id: number, parentId: number | null) =>
  request<KBFolder>(`/api/v1/knowledge/folders/${id}/move`, { method: 'POST', body: JSON.stringify({ parent_id: parentId }) })

/** 删除目录：里面的子目录一起删，文档进回收站。返回进了回收站的文档数 */
export const deleteKBFolder = (id: number) =>
  request<{ documents_moved: number }>(`/api/v1/knowledge/folders/${id}`, { method: 'DELETE' })

// —— 知识库：文档和版本 ——

export interface KBListQuery {
  /** 只列这个目录（null 表示根目录）；不传表示整个库 */
  folderId?: number | null
  q?: string
  status?: KBStatus | ''
  outdated?: boolean
}

export function listKBDocuments(lib: KBLibrary, query: KBListQuery = {}) {
  const params = libraryParams(lib)
  if (query.folderId !== undefined) {
    params.set('in_folder', '1')
    if (query.folderId !== null) params.set('folder_id', String(query.folderId))
  }
  if (query.q?.trim()) params.set('q', query.q.trim())
  if (query.status) params.set('status', query.status)
  if (query.outdated) params.set('outdated', '1')
  return request<{ documents: KBDocument[] }>(`/api/v1/knowledge/documents?${params}`)
}

export const getKBDocument = (id: number) => request<KBDocumentView>(`/api/v1/knowledge/documents/${id}`)

export interface KBNewDocument {
  folder_id: number | null
  title: string
  content: string
  services: string[]
  owner: string
  review_days: number
  note: string
  sensitive: SensitiveMode
}

/** 在页面上新建文档。发现敏感信息且 sensitive 为空时返回 409（ApiError.data.sensitive 是打码后的列表） */
export const createKBDocument = (lib: KBLibrary, doc: KBNewDocument) =>
  request<KBSaveResult>('/api/v1/knowledge/documents', { method: 'POST', body: JSON.stringify({ ...libraryTarget(lib), ...doc }) })

/** 上传文件（可以多个、可以是 zip，zip 里的目录会变成知识库目录）。批量上传时敏感信息默认打码 */
/** 要上传的一个文件；path 是整个文件夹上传时的相对路径（运维资料/应急预案/主库切换.docx），单独选的文件为空。
 * 所有文件共用的最外层目录（这里的“运维资料”）由后端去掉，不在知识库里建这一层。 */
export interface KBUploadFile {
  file: File
  path: string
}

/**
 * 上传到知识库。浏览器会把文件名里的目录去掉，所以相对路径用 paths 按顺序单独传（和 files 一一对应）。
 */
export function uploadKBFiles(
  lib: KBLibrary,
  folderId: number | null,
  files: KBUploadFile[],
  sensitive: SensitiveMode,
  owner: string,
) {
  const form = new FormData()
  for (const f of files) {
    form.append('files', f.file)
    form.append('paths', f.path)
  }
  for (const [key, value] of Object.entries(libraryTarget(lib))) form.append(key, String(value))
  if (folderId !== null) form.append('folder_id', String(folderId))
  form.append('sensitive', sensitive)
  form.append('owner', owner)
  return request<KBUploadResult>('/api/v1/knowledge/upload', { method: 'POST', body: form })
}

/** 保存在线编辑的内容：内容变了才新建版本 */
export const saveKBContent = (id: number, content: string, note: string, sensitive: SensitiveMode) =>
  request<KBSaveResult>(`/api/v1/knowledge/documents/${id}/content`, {
    method: 'PUT',
    body: JSON.stringify({ content, note, sensitive }),
  })

export interface KBMeta {
  title: string
  services: string[]
  owner: string
  review_days: number
}

/** 改标题、适用服务、负责人、核实周期（不新建版本）。换库用 moveKBDocumentLibrary */
export const updateKBMeta = (id: number, meta: KBMeta) =>
  request<KBDocument>(`/api/v1/knowledge/documents/${id}`, { method: 'PATCH', body: JSON.stringify(meta) })

/** 在本库里换目录 */
export const moveKBDocument = (id: number, folderId: number | null) =>
  request<KBDocument>(`/api/v1/knowledge/documents/${id}/move`, { method: 'POST', body: JSON.stringify({ folder_id: folderId }) })

/** 文档的单项操作：verify 标记已核实、publish 发布草稿、reject 驳回草稿（进回收站）、restore 从回收站恢复 */
export const kbDocumentAction = (id: number, action: 'verify' | 'publish' | 'reject' | 'restore') =>
  request<KBDocument>(`/api/v1/knowledge/documents/${id}/${action}`, { method: 'POST' })

/** 删除文档：进回收站，保留期内可以恢复 */
export const deleteKBDocument = (id: number) => request<KBDocument>(`/api/v1/knowledge/documents/${id}`, { method: 'DELETE' })

export const reindexKBDocument = (id: number) =>
  request<{ queued: boolean }>(`/api/v1/knowledge/documents/${id}/reindex`, { method: 'POST' })

/** 按原件重新解析（图片全部重新识别，识别完自动保存新版本） */
export const reparseKBDocument = (id: number) =>
  request<KBReparseResult>(`/api/v1/knowledge/documents/${id}/reparse`, { method: 'POST' })

export const listKBVersions = (id: number) => request<{ versions: KBVersion[] }>(`/api/v1/knowledge/documents/${id}/versions`)

export const getKBVersion = (id: number, versionNo: number) =>
  request<KBVersion>(`/api/v1/knowledge/documents/${id}/versions/${versionNo}`)

/** 把旧版本的内容恢复成一个新版本（不改写历史） */
/** 某一版原件的地址（预览取内容、下载都用它；下载时加 ?download=1，后端记操作日志） */
export const kbVersionFilePath = (id: number, versionNo: number) => `/api/v1/knowledge/documents/${id}/versions/${versionNo}/file`

/** 某一版原件的信息（类型、大小、能不能看） */
export const getKBVersionFile = (id: number, versionNo: number) =>
  request<KBVersionFile>(`/api/v1/knowledge/documents/${id}/versions/${versionNo}/file/info`)

/** Excel 原件的一屏 */
export const getKBVersionSheet = (id: number, versionNo: number, sheet: string, first: number, limit = 200) =>
  request<SheetView>(
    `/api/v1/knowledge/documents/${id}/versions/${versionNo}/sheet?sheet=${encodeURIComponent(sheet)}&first=${first}&limit=${limit}`,
  )

/** draw.io / Visio 原件一页的简图 */
export const getKBVersionDiagram = (id: number, versionNo: number, page: number) =>
  request<DiagramView>(`/api/v1/knowledge/documents/${id}/versions/${versionNo}/diagram?page=${page}`)

export const restoreKBVersion = (id: number, versionNo: number) =>
  request<KBSaveResult>(`/api/v1/knowledge/documents/${id}/versions/${versionNo}/restore`, { method: 'POST' })

export const listKBTrash = (lib: KBLibrary) => request<{ items: KBTrashItem[] }>(`/api/v1/knowledge/trash?${libraryParams(lib)}`)

/** 彻底删除（不能恢复） */
export const purgeKBDocument = (id: number) => request<KBDocument>(`/api/v1/knowledge/trash/${id}`, { method: 'DELETE' })

// —— 知识库：检索、引用状态 ——

export const searchKB = (scope: Scope, query: string, mode: KBSearchMode = '', service = '') =>
  request<KBSearchResult>('/api/v1/knowledge/search', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, service, query, mode }),
  })

/** 被答复引用过的文档现在的状态（来源卡片提示“已更新到第 N 版”“已删除”） */
export const getCitationStates = (documentIds: number[]) =>
  request<{ documents: KBCitationState[] }>('/api/v1/knowledge/citations', {
    method: 'POST',
    body: JSON.stringify({ document_ids: documentIds }),
  })

// —— 设定 › 知识库 ——

export const getKBSettings = () => request<KBSettings>('/api/v1/knowledge/settings').then(tbFields)

export const testKBEmbedding = (input: KBEmbeddingInput) =>
  request<{ dims: number; latency_ms: number }>('/api/v1/knowledge/settings/embedding/test', {
    method: 'POST',
    body: JSON.stringify(input),
  })

/** 保存向量模型：换了模型会在后台重建全部向量，建好后自动切换，期间照常用旧的 */
export const saveKBEmbedding = (input: KBEmbeddingInput) =>
  request<{ rebuild: boolean }>('/api/v1/knowledge/settings/embedding', { method: 'PUT', body: JSON.stringify(input) })

export const disableKBEmbedding = () => request<void>('/api/v1/knowledge/settings/embedding', { method: 'DELETE' })

export const testKBRerank = (input: { url: string; model: string; api_key: string }) =>
  request<{ ok: boolean }>('/api/v1/knowledge/settings/rerank/test', { method: 'POST', body: JSON.stringify(input) })

/** 保存重排模型（clear 为 true 表示不用重排） */
export const saveKBRerank = (input: { url: string; model: string; api_key: string; clear?: boolean }) =>
  request<{ ok: boolean }>('/api/v1/knowledge/settings/rerank', { method: 'PUT', body: JSON.stringify(input) })

/** 用一张带随机数字的测试图片试一次图片理解模型 */
export const testKBVision = (input: KBVisionInput) =>
  request<KBVisionTestResult>('/api/v1/knowledge/settings/vision/test', { method: 'POST', body: JSON.stringify(input) })

/** 保存图片理解模型（先测试，通过才保存；clear=true 表示不用） */
export const saveKBVision = (input: KBVisionInput) =>
  request<KBVisionView>('/api/v1/knowledge/settings/vision', { method: 'PUT', body: JSON.stringify(input) })

/** 把已有文档里没识别过的图片排上识别 */
export const describeKBImages = () =>
  request<{ documents: number }>('/api/v1/knowledge/settings/vision/describe-existing', { method: 'POST' })

export const saveKBRetrieval = (input: KBRetrieval) =>
  request<KBRetrieval>('/api/v1/knowledge/settings/retrieval', { method: 'PUT', body: JSON.stringify(input) })

// —— 检索评估 ——

export const listKBEvalCases = (lib: KBLibrary) => request<{ cases: KBEvalCase[] }>(`/api/v1/knowledge/eval-cases?${libraryParams(lib)}`)

export interface KBEvalCaseInput {
  project_id: string
  environment: string
  question: string
  expected_doc_ids: number[]
  note: string
}

export const createKBEvalCase = (input: KBEvalCaseInput) =>
  request<KBEvalCase>('/api/v1/knowledge/eval-cases', { method: 'POST', body: JSON.stringify(input) })

export const updateKBEvalCase = (id: number, input: KBEvalCaseInput) =>
  request<KBEvalCase>(`/api/v1/knowledge/eval-cases/${id}`, { method: 'PUT', body: JSON.stringify(input) })

export const deleteKBEvalCase = (id: number) => request<void>(`/api/v1/knowledge/eval-cases/${id}`, { method: 'DELETE' })

export const runKBEval = (lib: KBLibrary) => request<KBEvalReport>(`/api/v1/knowledge/eval/run?${libraryParams(lib)}`, { method: 'POST' })

// —— 登录、账号、操作日志、数据库 ——

export const getMe = () => request<Me>('/api/v1/me')

// —— 首次使用引导——
export const getOnboarding = () => request<OnboardingInfo>('/api/v1/me/onboarding')
export const updateOnboarding = (update: OnboardingUpdate) =>
  request<{ state: OnboardingState }>('/api/v1/me/onboarding', { method: 'PUT', body: JSON.stringify(update) })
/** Agent 生成一把 SSH 钥匙：私钥进凭据保管处，只返回公钥（管理员） */
export const createKeypair = (name?: string) =>
  request<GeneratedKeypair>('/api/v1/credentials/keypair', { method: 'POST', body: JSON.stringify(name ? { name } : {}) })
/** 服务器测试连接第一步：只拿主机指纹 */
export const probeHostKey = (address: string, port: number) =>
  request<HostProbeResponse>('/api/v1/hosts/probe', { method: 'POST', body: JSON.stringify({ address, port }) })
/** 服务器测试连接第二步：带着核对过的指纹登录，跑几条查看命令 */
export const probeHost = (host: HostItem) =>
  request<HostProbeResponse>('/api/v1/hosts/probe', { method: 'POST', body: JSON.stringify({ host }) })
/** Prometheus 测试连接 */
export const probeMiddleware = (middleware: Record<string, unknown>) =>
  request<MiddlewareProbeResponse>('/api/v1/middlewares/probe', { method: 'POST', body: JSON.stringify({ middleware }) })
/** 搬服务器（连同勾选的中间件、MCP、告警来源） */
export const moveInventory = (move: InventoryMove) =>
  request<{ ok: true; moved: string[]; alert_source_url: Record<string, string> }>('/api/v1/inventory/move', { method: 'POST', body: JSON.stringify(move) })

// —— 账号（用户管理只有根账号能用）——
export const login = (username: string, password: string) =>
  request<{ token: string; expires_at: string; me: Me }>('/api/v1/auth/login', {
    method: 'POST',
    body: JSON.stringify({ username, password }),
  })
export const logout = () => request<void>('/api/v1/auth/logout', { method: 'POST' })
export const changeMyPassword = (oldPassword: string, newPassword: string) =>
  request<Me>('/api/v1/me/password', { method: 'PUT', body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }) })
export const listUsers = () => request<{ users: User[] }>('/api/v1/users')
export const createUser = (input: UserInput) => request<User>('/api/v1/users', { method: 'POST', body: JSON.stringify(input) })
export const updateUser = (id: number, patch: { display_name?: string; role?: Role; disabled?: boolean }) =>
  request<User>(`/api/v1/users/${id}`, { method: 'PATCH', body: JSON.stringify(patch) })
export const resetUserPassword = (id: number, password: string) =>
  request<User>(`/api/v1/users/${id}/password`, { method: 'PUT', body: JSON.stringify({ password }) })

export interface AuditQuery {
  actor?: string
  action?: string
  from?: Date
  to?: Date
  beforeId?: number
  limit?: number
}

export function listAuditLogs(query: AuditQuery = {}) {
  const params = new URLSearchParams()
  if (query.actor?.trim()) params.set('actor', query.actor.trim())
  if (query.action?.trim()) params.set('action', query.action.trim())
  if (query.from) params.set('from', toRFC3339(query.from))
  if (query.to) params.set('to', toRFC3339(query.to))
  if (query.beforeId) params.set('before_id', String(query.beforeId))
  if (query.limit) params.set('limit', String(query.limit))
  return request<{ logs: AuditLog[] }>(`/api/v1/audit-logs?${params}`)
}

export const getDatabaseInfo = () => request<DatabaseInfo>('/api/v1/database')
// 更换数据库地址：存储位置和进度谁是管理员都能看；测试和切换只有根账号
export const getDatabaseLocation = () => request<DatabaseLocation>('/api/v1/database/switch')
export const testDatabase = (input: DatabaseSwitchInput) =>
  request<DatabaseProbe>('/api/v1/database/test', { method: 'POST', body: JSON.stringify(input) })
export const switchDatabase = (input: DatabaseSwitchInput) =>
  request<DatabaseLocation>('/api/v1/database/switch', { method: 'POST', body: JSON.stringify(input) })

// —— 故障 ——

export function listIncidents(scope: Scope, status: IncidentStatus, q = '') {
  const params = new URLSearchParams({ project_id: scope.project_id, environment: scope.environment, status })
  if (q.trim()) params.set('q', q.trim())
  return request<{ incidents: Incident[] }>(`/api/v1/incidents?${params}`)
}

export const getIncident = (id: number) => request<IncidentDetail>(`/api/v1/incidents/${id}`)

/** 人工确认原因并解决（原因必填）。makeDraft 为 true 时同时生成知识库复盘草稿（审核后才能被检索） */
export const resolveIncident = (id: number, rootCause: string, makeDraft: boolean) =>
  request<Incident>(`/api/v1/incidents/${id}/resolve`, {
    method: 'POST',
    body: JSON.stringify({ root_cause: rootCause, make_draft: makeDraft }),
  })

/** 给已解决的故障生成知识库复盘草稿（“沉淀到知识库”） */
export const draftIncident = (id: number) => request<Incident>(`/api/v1/incidents/${id}/draft`, { method: 'POST' })

/** 人工触发（重新）调查 */
export const investigateIncident = (id: number) =>
  request<Incident>(`/api/v1/incidents/${id}/investigate`, { method: 'POST' })

/** 把一条关联告警拆成新故障（归并猜错时用） */
export const splitIncident = (id: number, alertId: number) =>
  request<{ incident: Incident; created: Incident }>(`/api/v1/incidents/${id}/split`, {
    method: 'POST',
    body: JSON.stringify({ alert_id: alertId }),
  })

/** 把几条故障合并到 targetId（其余的进历史记录） */
export const mergeIncidents = (targetId: number, ids: number[]) =>
  request<Incident>('/api/v1/incidents/merge', {
    method: 'POST',
    body: JSON.stringify({ target_id: targetId, incident_ids: ids }),
  })

/** 环境登记的告警来源和通知对象（故障页面的“接入说明”用） */
export const listAlertSources = (scope: Scope) =>
  request<{ sources: AlertSourceInfo[]; types: string[]; notify?: NotifyPlan }>(
    `/api/v1/alert-sources?${scopeQuery(scope)}`,
  )

// —— 通知渠道（全局，管理员）和按环境的通知规则（docs/design/22） ——

export const getNotifyKinds = () =>
  request<{ kinds: NotifyKind[]; events: { id: NotifyEventId; name: string }[] }>('/api/v1/notify/kinds').then((r) => ({
    kinds: r.kinds.map((k) => ({ ...k, name: tb(k.name), example: k.example ? tb(k.example) : k.example })),
    events: r.events.map((e) => ({ ...e, name: tb(e.name) })),
  }))
export const listNotifyChannels = () =>
  request<{ channels: NotifyChannel[]; summary: NotifySummary }>('/api/v1/notify/channels').then((r) => ({
    ...r,
    channels: r.channels.map((c) => ({ ...c, kind_name: tb(c.kind_name) })),
  }))
export const createNotifyChannel = (input: NotifyChannelInput) =>
  request<NotifyChannel>('/api/v1/notify/channels', { method: 'POST', body: JSON.stringify(input) })
export const updateNotifyChannel = (id: number, input: NotifyChannelInput) =>
  request<NotifyChannel>(`/api/v1/notify/channels/${id}`, { method: 'PUT', body: JSON.stringify(input) })
export const switchNotifyChannel = (id: number, enabled: boolean) =>
  request<NotifyChannel>(`/api/v1/notify/channels/${id}`, { method: 'PATCH', body: JSON.stringify({ enabled }) })
export const deleteNotifyChannel = (id: number) =>
  request<{ deleted: boolean; rules_deleted: number }>(`/api/v1/notify/channels/${id}`, { method: 'DELETE' })
/** 发测试消息：id 是已保存的渠道（表单里没改的机密用已保存的）；发不出去时 ok=false、error 是原因 */
export const testNotifyChannel = (body: { id?: number; channel?: NotifyChannelInput; to?: string[] }) =>
  request<{ ok: boolean; error: string }>('/api/v1/notify/channels/test', { method: 'POST', body: JSON.stringify(body) })
export const getNotifyRules = (scope: Scope) => request<NotifyRulesResponse>(`/api/v1/notify/rules?${scopeQuery(scope)}`)
export const saveNotifyRules = (scope: Scope, rules: NotifyRule[]) =>
  request<NotifyRulesResponse>('/api/v1/notify/rules', {
    method: 'PUT',
    body: JSON.stringify({
      ...scope,
      rules: rules.map((r) => ({ channel_id: r.channel_id, events: r.events, recipients: r.recipients, enabled: r.enabled })),
    }),
  })

// —— 设定：工具开关（只对一个项目环境生效，只能收紧） ——

/** 工具清单和开关。probe 为 true 时后端会连接每个 MCP 服务，检查连接并取回工具说明 */
export const getCapabilities = (scope: Scope, probe = false) =>
  request<CapabilityOverview>(`/api/v1/capabilities?${scopeQuery(scope)}${probe ? '&probe=1' : ''}`)

export const setCapability = (scope: Scope, kind: CapabilityKind, target: string, enabled: boolean) =>
  request<CapabilityOverview>('/api/v1/capabilities', {
    method: 'PUT',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, kind, target, enabled }),
  })

// —— 设定：技能 ——

export const listSkills = () => request<{ skills: Skill[] }>('/api/v1/skills')

export const createSkill = (input: SkillInput) =>
  request<Skill>('/api/v1/skills', { method: 'POST', body: JSON.stringify(input) })

export const updateSkill = (id: number, input: SkillInput) =>
  request<Skill>(`/api/v1/skills/${id}`, { method: 'PUT', body: JSON.stringify(input) })

export const switchSkill = (id: number, enabled: boolean) =>
  request<Skill>(`/api/v1/skills/${id}`, { method: 'PATCH', body: JSON.stringify({ enabled }) })

export const deleteSkill = (id: number) => request<void>(`/api/v1/skills/${id}`, { method: 'DELETE' })

/** 文件夹的默认技能（文件夹里的会话都固定加载） */
export const getFolderSkills = (folderId: number) =>
  request<{ skill_ids: number[] }>(`/api/v1/folders/${folderId}/skills`)

export const setFolderSkills = (folderId: number, skillIds: number[]) =>
  request<{ skill_ids: number[] }>(`/api/v1/folders/${folderId}/skills`, {
    method: 'PUT',
    body: JSON.stringify({ skill_ids: skillIds }),
  })

/** 全部技能在这个会话里的状态 */
export const getConversationSkills = (conversationId: number) =>
  request<{ folder: { id: number; name: string } | null; skills: ConversationSkill[] }>(
    `/api/v1/conversations/${conversationId}/skills`,
  )

export const setConversationSkill = (conversationId: number, skillId: number, mode: SkillMode) =>
  request<{ folder: { id: number; name: string } | null; skills: ConversationSkill[] }>(
    `/api/v1/conversations/${conversationId}/skills/${skillId}`,
    { method: 'PUT', body: JSON.stringify({ mode }) },
  )

// ---- 聊天附件（先传好，提问时带上编号） ----

/** 上传一个附件。conversationId 为空表示新会话还没建好；pasted 表示是粘贴长文本自动生成的 */
export function uploadAttachment(file: File, conversationId: number | null, pasted: boolean, onProgress?: (ratio: number) => void, signal?: AbortSignal) {
  const form = new FormData()
  form.append('file', file)
  if (conversationId) form.append('conversation_id', String(conversationId))
  if (pasted) form.append('pasted', '1')
  return uploadWithProgress<ChatAttachment>('/api/v1/attachments', form, onProgress, signal)
}

/** 附件信息和解析出的文字 */
export const getAttachment = (id: number) => request<ChatAttachment>(`/api/v1/attachments/${id}`)

/** 删掉还没发出去的附件 */
export const deleteAttachment = (id: number) => request<void>(`/api/v1/attachments/${id}`, { method: 'DELETE' })

/** 附件原件的地址 */
export const attachmentFilePath = (id: number) => `/api/v1/attachments/${id}/file`

/** draw.io / Visio 附件一页的简图 */
export const getAttachmentDiagram = (id: number, page: number) => request<DiagramView>(`/api/v1/attachments/${id}/diagram?page=${page}`)

/** Excel 附件的一屏 */
export const getAttachmentSheet = (id: number, sheet: string, first: number, limit = 200) =>
  request<SheetView>(`/api/v1/attachments/${id}/sheet?sheet=${encodeURIComponent(sheet)}&first=${first}&limit=${limit}`)

// ---- 任务（docs/design/23） ----

/** 当前项目环境的任务和默认上限 */
export function listTasks(scope: Scope) {
  const params = new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })
  return request<{ tasks: TaskItem[]; defaults: TaskDefaults }>(`/api/v1/tasks?${params}`)
}

/** 任务和最近的运行 */
export const getTask = (id: number) => request<{ task: Task; runs: TaskRun[] }>(`/api/v1/tasks/${id}`)

/** 一次运行的详情 */
export const getTaskRun = (id: number, runId: number) => request<TaskRun>(`/api/v1/tasks/${id}/runs/${runId}`)

/** 新建任务；一次性任务选“立即”时 run 是马上排队的那次运行 */
export const createTask = (scope: Scope, input: TaskInput) =>
  request<{ task: Task; run: TaskRun | null; warning?: string }>('/api/v1/tasks', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, ...input }),
  })

/** 修改任务（改了要做的事、技能或上限的定时任务回到“待试跑”） */
export const updateTask = (id: number, input: TaskInput) =>
  request<Task>(`/api/v1/tasks/${id}`, { method: 'PUT', body: JSON.stringify(input) })

/** 删除任务（运行记录和运行会话一起删） */
export const deleteTask = (id: number) => request<void>(`/api/v1/tasks/${id}`, { method: 'DELETE' })

/** 试跑、立即运行、启用、暂停 */
export const taskAction = (id: number, action: 'trial' | 'run' | 'enable' | 'pause') =>
  request<{ task: Task | null; run: TaskRun | null }>(`/api/v1/tasks/${id}/${action}`, { method: 'POST' })

/** 定时规则的说法和下 3 次运行时间（按环境时区） */
export const previewSchedule = (scope: Scope, schedule: TaskSchedule) =>
  request<{ text: string; next: string[]; schedule: TaskSchedule }>('/api/v1/tasks/schedule-preview', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, schedule }),
  })

// ---- 事件触发的推送入口、维护静默 ----

/** 环境的外部 job 推送入口（运维能看，不含令牌） */
export function listTaskHooks(scope: Scope) {
  const params = new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })
  return request<{ hooks: TaskHook[] }>(`/api/v1/task-hooks?${params}`)
}

/** 新建推送入口（管理员）。令牌只在这次返回里出现 */
export const createTaskHook = (scope: Scope, hookId: string, name: string) =>
  request<{ hook: TaskHook; token: string; path: string }>('/api/v1/task-hooks', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, hook_id: hookId, name }),
  })

/** 删除推送入口（管理员；还有事件任务用它时不能删） */
export const deleteTaskHook = (id: number) => request<void>(`/api/v1/task-hooks/${id}`, { method: 'DELETE' })

/** 环境的维护静默（生效中和还没开始的在前） */
export function listSilences(scope: Scope) {
  const params = new URLSearchParams({ project_id: scope.project_id, environment: scope.environment })
  return request<{ silences: Silence[] }>(`/api/v1/silences?${params}`)
}

/** 新建维护静默（运维） */
export const createSilence = (
  scope: Pick<Scope, 'project_id' | 'environment'>,
  input: { matchers: SilenceMatcher[]; reason: string; duration_minutes?: number; starts_at?: string; ends_at?: string; from_incident_id?: number },
) =>
  request<Silence>('/api/v1/silences', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, ...input }),
  })

/** 提前结束维护静默（运维） */
export const cancelSilence = (id: number) => request<Silence>(`/api/v1/silences/${id}/cancel`, { method: 'POST' })

/** 一句话起草任务（用默认模型），返回草稿，确认后再保存 */
export const draftTask = (scope: Scope, text: string) =>
  request<TaskDraft>('/api/v1/tasks/draft', {
    method: 'POST',
    body: JSON.stringify({ project_id: scope.project_id, environment: scope.environment, text }),
  })

// —— 联网查官方资料（管理员）——
export const getVendorDocs = () => request<VendorDocsSettings>('/api/v1/settings/vendor-docs')
export const saveVendorDocs = (body: VendorDocsSettingsValues) =>
  request<VendorDocsSettings>('/api/v1/settings/vendor-docs', { method: 'PUT', body: JSON.stringify(body) })
export const testVendorDocs = (body: VendorRequest) =>
  request<VendorTestResponse>('/api/v1/settings/vendor-docs/test', { method: 'POST', body: JSON.stringify(body) })

// ---- 接知识库（Agent 不自带知识库：自家知识库 SimpleOps Knowledge 是另一个程序） ----

/** 侧栏“知识库”跳到哪：接了自家知识库才有地址 */
export const getKnowledgeLink = () => request<KnowledgeLink>('/api/v1/knowledge/platform')

/** 设定 › 知识库：接自家知识库的设置（管理员） */
export const getKnowledgePlatform = () => request<KnowledgePlatformView>('/api/v1/settings/knowledge')

export const testKnowledgePlatform = (input: KnowledgePlatformInput) =>
  request<KnowledgePlatformInfo>('/api/v1/settings/knowledge/test', { method: 'POST', body: JSON.stringify(input) })

export const saveKnowledgePlatform = (input: KnowledgePlatformInput) =>
  request<KnowledgePlatformView>('/api/v1/settings/knowledge', { method: 'PUT', body: JSON.stringify(input) })

/** 侧栏“知识库”页：每个环境查知识库平台的哪个环境库 */
export const getKnowledgeBinding = () => request<KnowledgeBinding>('/api/v1/knowledge/binding')

/** 管理员给一个环境选环境库：library 空 = 默认（同 ID），'-' = 只查通用库 */
export const setKnowledgeLibrary = (environment: string, library: string) =>
  request<{ ok: boolean }>('/api/v1/knowledge/binding/library', { method: 'PUT', body: JSON.stringify({ environment, library }) })

// ---- 聊天图片理解模型（设定 › 模型） ----

export const getChatVision = () => request<ChatVisionView>('/api/v1/settings/vision')

export const testChatVision = (input: KBVisionInput) =>
  request<KBVisionTestResult>('/api/v1/settings/vision/test', { method: 'POST', body: JSON.stringify(input) })

export const saveChatVision = (input: KBVisionInput) =>
  request<ChatVisionView>('/api/v1/settings/vision', { method: 'PUT', body: JSON.stringify(input) })

// ---- 知识库平台自己的接口（knowledge.html 用） ----

export const getKBInfo = () => request<KBPlatformInfo>('/api/v1/info')

export const listKBProjects = () => request<{ projects: KBProject[] }>('/api/v1/projects')

/** 项目和库的增删改：和 Agent 资源登记同一个接口（只有项目和环境两种） */
export const changeKBLibraries = (change: Record<string, unknown>) =>
  request<{ ok: boolean }>('/api/v1/inventory/changes', { method: 'POST', body: JSON.stringify(change) })

export const listAPITokens = () => request<{ tokens: APIToken[] }>('/api/v1/tokens')

/** projects：只允许这些项目（知识库平台被几套 SimpleOps Agent 共用时填；空 = 所有项目） */
export const createAPIToken = (name: string, role: string, projects: string[] = []) =>
  request<{ token: APIToken; raw: string }>('/api/v1/tokens', { method: 'POST', body: JSON.stringify({ name, role, projects }) })

export const revokeAPIToken = (id: number) => request<APIToken>(`/api/v1/tokens/${id}`, { method: 'DELETE' })
/** 删掉一个已作废的令牌记录（还能用的要先作废） */
export const deleteAPITokenRecord = (id: number) => request<void>(`/api/v1/tokens/${id}/record`, { method: 'DELETE' })

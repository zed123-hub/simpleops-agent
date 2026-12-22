// 前后端共用的数据结构。字段名和后端 Go 结构体的 json 标签一一对应。

/** 项目 + 环境 */
export interface Scope {
  project_id: string
  environment: string
  project_name: string
  environment_name: string
  timezone: string
  /** 环境色点的颜色（用户在环境卡片上选）：red / orange / yellow / green / blue / gray，没选为空（灰色） */
  color?: string
  /** 没有人提问时（自动调查、任务）答复用的语言：zh / en，没选为空（中文） */
  answer_language?: string
  /** 环境的说明 */
  description?: string
  /** 项目的说明 */
  project_description?: string
  /** 不允许从别的环境来查这个环境 */
  isolated?: boolean
}

/** 会话 */
export interface Conversation {
  id: number
  project_id: string
  environment: string
  title: string
  folder_id: number | null // 所在文件夹，null 表示“未归类”
  model_id: number | null // 这个会话选的模型，null 表示跟随默认模型
  updated_at: string
  /** 建会话的账号（故障调查会话、脚本建的为 null） */
  owner_id?: number | null
  owner_name?: string | null
  /** 现在有进行中的回答（侧栏显示“回答中”） */
  answering?: boolean
}

/** 会话文件夹 */
export interface Folder {
  id: number
  project_id: string
  environment: string
  name: string
}

/** 一条证据（来源）。对应后端 evidence.Evidence */
export interface Evidence {
  id: string // 例如 "E1"
  kind: 'inventory' | 'prometheus' | 'logs' | 'command' | 'knowledge' | 'mcp' | 'attachment' | 'product_doc' | 'vendor_doc'
  title: string
  target: string // 例如 "demo/dev/vm-01"
  query: string
  /** 查的是同一项目别的环境时才有（跨环境查询），页面上标“来自 XX 环境” */
  environment?: string
  environment_name?: string
  queried_at: string
  range_start?: string
  range_end?: string
  status: 'ok' | 'empty' | 'error' | 'denied'
  summary: string
  detail?: string
  error?: string
  link?: string
  link_label?: string
  /** 知识库证据：引用的是哪篇文档的第几版、第几段 */
  knowledge?: KnowledgeRef
  /** 附件证据：引用的是会话里哪个附件的第几行 */
  attachment?: AttachmentRef
  /** 官方文档证据：SimpleOps 使用手册的哪一页，产品说明，不是本环境的资料 */
  product_doc?: ProductDocRef
  /** 系统在模型回答前自动检索的（现在不再产生，留着显示旧答复） */
  auto?: boolean
  /** 前几轮查到、答复引用过，带到这一轮的（queried_at 是当时的查询时间） */
  reused?: boolean
}

/** 答复引用的官方文档页（对应后端 evidence.ProductDocRef） */
export interface ProductDocRef {
  page: string
  section?: string
  /** 正式版本号，或“开发版” */
  version: string
  source: 'online' | 'local'
  /** GitHub、联网、安装包副本 */
  source_label: string
}

/** 官方文档是否可用（GET /product-docs） */
export interface ProductDocsInfo {
  available: boolean
  version?: string
  /** 手册目录在网上的地址，没配时为空 */
  web_url?: string
}

/** 官方文档的一页（GET /product-docs/pages/:name） */
export interface ProductDocPage {
  name: string
  title: string
  content: string
  headings: string[]
  version: string
  source: 'online' | 'local'
  source_label: string
  url?: string
}

/** 答复引用的附件位置 */
export interface AttachmentRef {
  id: number
  name: string
  kind: string
  start_line: number
  end_line: number
  /** 这几行所在的原件位置（page=3、slide=7……），纯文字为空 */
  locator?: string
}

/** 答复引用的知识库位置（打开旧答复时和文档现在的版本比较） */
export interface KnowledgeRef {
  document_id: number
  version_no: number
  chunk_seq: number
  start_line: number
  end_line: number
  /** 原件里的位置（page=3、slide=7、sheet="容量表" range="A2:E51"），纯文字文档为空 */
  locator?: string
  /** 引用时这篇文档已经超过核实周期 */
  outdated?: boolean
  /** 原件的文件名（带扩展名），可能为空；path 是文档在知识库里的路径，以知识库为根 */
  file_name?: string
  path?: string
  /** 引用时文档所在的库：“dev 环境库”或“通用库” */
  library?: string
}

/** 答复底部的来源区域。对应后端 evidence.SourceReport */
export interface SourceReport {
  items: Evidence[]
  unknown: boolean
  unknown_citations?: string[]
  /** 答复里引用了的编号（没有这个字段的旧答复当作全部引用了） */
  cited?: string[]
  note?: string
  /** 答复说了“知识库里没有”，但本轮没有检索知识库：页面提示一句，给“查知识库再答”按钮 */
  knowledge_unchecked?: boolean
  /** 答复写到了模型一次能输出的长度上限，后面没写完：页面给“接着写” */
  truncated?: boolean
  /** 本轮用到的技能。技能是排查思路，不是事实来源，所以单独列出、不占 E 编号 */
  skills?: SkillUse[]
  /** 接的 MCP 工具多、只给模型目录时，本轮带了完整说明的工具（开头带上的 + 查的过程中加载的） */
  tools?: ToolUse[]
  /** 答复用 [M编号] 引用了的提问人的个人记忆。记忆是他说过的线索，不是证据：不占 E 编号，单独列出 */
  memories?: MemoryUse[]
}

/** 答复引用的一条个人记忆（答复那一刻的内容） */
export interface MemoryUse {
  id: number
  kind: MemoryKind
  content: string
}

/** 个人记忆的四类：偏好、纠正、他说过的情况、习惯 */
export type MemoryKind = 'preference' | 'correction' | 'context' | 'habit'
/** candidate 候选（今晚整理）/ active 有效 / demoted 降权 / overturned 被推翻 */
export type MemoryStatus = 'candidate' | 'active' | 'demoted' | 'overturned'

/** 一条个人记忆（docs/design/32）：只属于 owner，只在他提问时用 */
export interface UserMemory {
  id: number
  project_id: string
  /** 空表示他所有环境都用（偏好、习惯） */
  environment: string
  owner_id: number
  owner_name?: string
  kind: MemoryKind
  content: string
  status: MemoryStatus
  weight: number
  pinned: boolean
  /** human 人 / agent Agent / consolidator 记忆整理员 */
  author: string
  author_name: string
  /** 他在对话里说“记住……”让它记的 */
  user_requested: boolean
  /** conversation / manual / consolidation */
  source_kind: string
  source_conversation_id?: number
  source_message_id?: number
  source_note?: string
  status_reason?: string
  status_by?: string
  status_at?: string
  confirmed_at: string
  created_at: string
  updated_at: string
}

/** 一个环境的记忆开关 */
export interface MemorySettings {
  enabled: boolean
  /** 在记忆页上单独设过（否则是配置的默认值） */
  custom: boolean
  updated_by?: string
  updated_at?: string
}

export interface MemoryList {
  memories: UserMemory[]
  settings: MemorySettings
  limits: { max_per_env: number; max_runes: number }
}

/** 一次整理里的一条改动 */
export interface MemoryRunDetail {
  /** add 新增 / keep 留下候选 / drop 不留候选 / confirm 证实 / merge 合并 / overturn 推翻 / demote 降权 / rejected 被规则挡下 */
  action: string
  memory_id?: number
  /** merge：被并进来的几条 */
  merged?: number[]
  content?: string
  reason?: string
  /** 依据的材料（“他的纠正：…”“他的一次对话（#12）”） */
  sources?: string[]
}

/** 一次整理（每晚或手动） */
export interface MemoryRun {
  id: number
  project_id: string
  environment: string
  owner_id: number
  owner_name?: string
  /** nightly 每晚 / manual 手动 */
  trigger: string
  /** running / done / skipped 没有新材料 / limit 到上限停下 / failed */
  status: string
  model: string
  calls: number
  input_tokens: number
  output_tokens: number
  materials: number
  added: number
  merged: number
  overturned: number
  demoted: number
  confirmed: number
  dropped: number
  details?: MemoryRunDetail[]
  error?: string
  started_by?: string
  started_at: string
  finished_at?: string
}

/** 在一个环境里有记忆的人：管理员只看得到人名和条数，看不到内容 */
export interface MemoryOwner {
  owner_id: number
  owner_name: string
  count: number
}

/** 一次会话压缩：较早的消息并进摘要 */
export interface MemoryFold {
  id: number
  conversation_id: number
  until_message_id: number
  folded: number
  tokens_before: number
  tokens_after: number
  summary: string
  created_at: string
}

/**
 * 本轮带了完整说明的一个 MCP 工具。how：skill（用到的技能里提到）、learned（以前的答复常引用，自动带上）、
 * loaded（查的过程中模型自己加载的）
 */
export interface ToolUse {
  name: string
  label: string
  how: 'skill' | 'learned' | 'loaded'
  why?: string
}

/** 本轮用到的一个技能。how：folder（文件夹默认）、conversation（会话指定）、auto（Agent 按场景自动加载） */
export interface SkillUse {
  id: number
  name: string
  description?: string
  how: 'folder' | 'conversation' | 'auto'
  from?: string
}

/** 本轮调用过的一个工具 */
export interface Step {
  call_id: string
  tool: string
  tool_label: string
  arguments: string
  status?: string
  summary?: string
  evidence_ids?: string[]
}

/**
 * 正文里的一行小字提示（压缩了前面的对话、记住了一条、子 Agent 派活和回话……），见后端 event.Activity。
 * 回答进行中按 id 更新，答完随答复存下来。
 */
export interface Activity {
  id: string
  /** 种类，“领域.动作”：memory.compact / memory.write / memory.recall / memory.consolidated / agent.dispatch …… */
  type: string
  /** out：主管或程序发出的动作（↪）；in：收到的回应（↩） */
  direction: 'out' | 'in' | string
  /** 动作 + 对象 */
  title: string
  /** 简短的状态（已生效、今晚整理、已撤销……），原样显示 */
  status?: string
  /** 点开以后看什么：kind 决定右侧面板打开哪个页签 */
  ref?: ActivityRef
  /** 出现时正文已有多少个字（Unicode 字符数），插在这之后最近的段落分界处（见 shared/activities.ts） */
  pos: number
  /** 各种类自己的附加数据 */
  data?: unknown
}

export interface ActivityRef {
  kind: string
  id: string
}

/** 会话中的一条消息 */
export interface Message {
  id: number
  role: 'user' | 'assistant'
  content: string
  /** 用户消息：谁问的（故障调查会话全队共享，显示提问人；自动调查记为“自动调查”） */
  asked_by?: string
  asked_by_id?: number
  sources?: SourceReport
  steps?: Step[]
  /** 助手消息：正文里的小字提示 */
  activities?: Activity[]
  /** 用户消息：回答途中补充的话（插话、改口、打字回答询问卡片），不是新的问题 */
  interjection?: boolean
  /** 用户消息：点进一个子 Agent 直接对它说的话，对谁说的（“m42/A1 查 db01”） */
  to_agent?: string
  /** 助手消息：到上限停下、存了进度，可以“接着查”（不重查已经查过的） */
  resumable?: boolean
  error?: string
  /** 用户点了“停止”，本轮被中途打断（不算出错） */
  stopped?: boolean
  /** 助手消息：这一轮用的模型和消耗的 token（模型没报告用量时为 0 或没有） */
  model_id?: number
  model_name?: string
  input_tokens?: number
  output_tokens?: number
  /** 助手消息：这一轮模型一共思考了多久（毫秒，思考型模型才有），答复上方显示“思考了 N 秒”。
   *  回答进行中时由 thinking_done 事件累加，答完以服务端记下的为准。 */
  thinking_ms?: number
  created_at: string
  /** 用户消息带的附件 */
  attachments?: ChatAttachment[]
  /** 页面上的临时状态（不来自后端）：排队位置；状态提示（模型繁忙重试、正在停止、重新连接等） */
  queue_position?: number
  status_note?: string
  /** 页面上的临时状态：回答进行中收到的提醒（notice 事件，例如本地模型跑得久），答完后已经附在答复末尾 */
  notice?: string
  /** 页面上的临时状态：在等模型时从什么时候开始等的（毫秒时间戳），用来显示“等待模型回应 / 模型正在思考 N 秒”。
   *  工具在跑、正文在出字时为空。断线重连补发进度时会从补发那一刻重新计时。 */
  wait_since?: number
  /** 页面上的临时状态：模型正在思考（收到 thinking 事件，思考内容不显示） */
  thinking?: boolean
}

/** 会话的记忆摘要：较早的消息并进摘要后，发给模型的是“摘要 + 最近的原话”（原消息照常显示） */
export interface ConversationMemory {
  summary: string
  /** 已经并进摘要的最后一条消息，页面在它后面画分隔线 */
  until_message_id: number
  folded: number
  updated_at?: string
}

/** 进行中的回答（回答在服务端后台进行，关掉页面也不中断） */
export interface TurnState {
  id: number
  status: 'queued' | 'running'
  asked_by: string
  asked_by_id?: number
  started_at: string
  /** 排队时前面还有几个 */
  position?: number
  /** 能订阅实时进度（回答在这台服务上）；为 false 时页面定时刷新 */
  live: boolean
  /** 当前用户能不能停止它 */
  can_stop: boolean
}

/** 打开一个会话时的全部内容 */
export interface Transcript {
  messages: Message[]
  memory: ConversationMemory | null
  turn: TurnState | null
}

/** 资源登记里的主机（不含凭据） */
export interface Host {
  id: string
  ref: string
  name: string
  address: string
  ssh_port: number
  ssh_user: string
  roles: string[] | null
  description: string
  prometheus_labels: Record<string, string> | null
  /** 这台主机的日志在日志系统里的标签 */
  log_labels: Record<string, string> | null
}

/** 资源登记里的中间件（不含凭据） */
export interface Middleware {
  id: string
  ref: string
  type: string
  name: string
  url: string
  description: string
  username?: string
  access: string // Agent 怎么访问它：内置只读查询 / MCP：xxx / 只登记
}

/** 项目方提供的 MCP 接入（不含程序路径、地址和凭据） */
export interface MCPServer {
  id: string
  ref: string
  name: string
  description: string
  transport: 'stdio' | 'http'
  middleware_id?: string
  allowed_tools: string[]
  /** 登记成了知识库：检索工具名 */
  knowledge_search_tool?: string
}

// —— 知识库（设计见 docs/design/12 第 3 节） ——

/** 知识库目录（parent_id 为空表示在根目录下） */
/**
 * 知识库里的一个“库”（docs/design/19）：每个环境一个环境库（只有这个环境查得到），
 * 每个项目一个通用库（environment 为空，项目的所有环境都查得到）。每个库有自己的目录树和回收站。
 */
export interface KBLibrary {
  project_id: string
  /** 环境 ID；空字符串表示项目通用库 */
  environment: string
}

export interface KBFolder {
  id: number
  project_id: string
  /** 所在的库：环境 ID，空表示通用库 */
  environment: string
  parent_id: number | null
  name: string
  /** 从 Git 同步：绑定的文件夹和同步建出的子文件夹都记着来源 ID，页面上只读 */
  sync_source_id?: number | null
  created_by: string
  created_at: string
  updated_at: string
}

/** 文档状态：draft 草稿（例如故障复盘，审核后才能被检索）、published 已发布 */
export type KBStatus = 'draft' | 'published'
/** 索引状态：ok 正常、indexing 正在建索引、partial 只有关键词（向量没算完）、failed 失败 */
export type KBIndexStatus = 'ok' | 'indexing' | 'partial' | 'failed'

/** 知识库文档（列表里的一行） */
export interface KBDocument {
  id: number
  project_id: string
  folder_id: number | null
  title: string
  /** 所在的库：环境 ID（只有这个环境查得到），空表示项目通用库（所有环境都查得到） */
  environment: string
  /** 适用服务，空数组表示不限 */
  services: string[]
  owner: string
  /** 核实周期（天），0 表示用全局默认 */
  review_days: number
  last_verified_at: string | null
  status: KBStatus
  /** upload / editor / incident / git */
  origin: string
  origin_ref: string
  current_version_id: number | null
  pending_version_id: number | null
  index_status: KBIndexStatus
  index_error: string
  created_by: string
  updated_by: string
  created_at: string
  updated_at: string
  deleted_at?: string
  deleted_by?: string
  current_version_no: number
  chunk_count: number
  /** 超过核实周期没有核实（“可能过期”） */
  outdated: boolean
  /** 当前版本原件的类型（没有原件时为空）和正文格式 */
  file_kind?: string
  format?: string
  /** 最新一版上传时的文件名（带扩展名），页面上新建的为空；display_name 是标题带上扩展名（值班手册.docx） */
  file_name?: string
  display_name?: string
  review_due: string | null
  /** 当前版本的向量覆盖；null 表示没配置向量模型，只用关键词检索 */
  vectors: KBVectorCoverage | null
  /** 图片理解的进度（docs/design/18）：none 没有要识别的、pending 排队中、running 识别中、done 识别完、failed 出错 */
  image_status: KBImageStatus
  /** 这一版要识别几张图、识别好了几张 */
  image_total: number
  image_done: number
  image_error: string
}

export type KBImageStatus = 'none' | 'pending' | 'running' | 'done' | 'failed' | ''

/** 文档当前版本的片段在使用中的向量模型里算了多少向量 */
export interface KBVectorCoverage {
  provider: string
  model: string
  embedded: number
  total: number
}

/** 一种敏感信息的数量，以及是否已打码 */
export interface SensitiveCount {
  kind: string
  count: number
  masked: boolean
}

/** 文档的一个版本 */
export interface KBVersion {
  id: number
  document_id: number
  version_no: number
  content?: string
  content_hash: string
  source_name: string
  note: string
  sensitive: SensitiveCount[] | null
  chunk_count: number
  created_by: string
  created_at: string
  /** 这一版的原件（上传的文件）；在页面上编写的文字没有 */
  file_sha256?: string
  /** 原件类型：markdown / code / csv / docx / xlsx / pptx / pdf / image / drawio / visio，没有原件时为空 */
  file_kind: string
  file_size: number
  /** 正文格式：markdown，或 code（代码原文，带行号显示） */
  format: string
  language: string
  /** 正文是按原件解析出来的（上传、图片理解完成、重新解析）；在线编辑过的为 false */
  parsed?: boolean
}

/** 片段在原文里的位置 */
export interface KBChunkRef {
  seq: number
  heading: string
  start_line: number
  end_line: number
  /** 原件里的位置，见 KnowledgeRef.locator */
  locator?: string
}

/** 原件信息（GET /knowledge/documents/:id/versions/:no/file/info） */
export interface KBVersionFile {
  document_id: number
  title: string
  version_no: number
  source_name: string
  sha256: string
  kind: string
  mime: string
  size: number
  /** 文字版打码的处数（原件里是原文） */
  masked: number
}

/** Excel 的一屏（预览画表格用） */
/** draw.io / Visio 原件一页的简图（按原图位置只画方框、文字和连线） */
export interface DiagramView {
  /** 每页的名字 */
  pages: string[]
  /** 这是第几页，从 1 开始 */
  page: number
  nodes: number
  edges: number
  svg: string
}

export interface SheetView {
  sheets: { name: string; hidden: boolean }[]
  sheet: string
  first_row: number
  rows: { row: number; cells: SheetCell[] }[]
  columns: number
  col_widths: number[]
  merges: { r1: number; c1: number; r2: number; c2: number }[]
  more_rows: boolean
}

/** 一个单元格：v 值、b 加粗、bg 底色、c 字色、align 对齐 */
export interface SheetCell {
  v?: string
  b?: boolean
  bg?: string
  c?: string
  align?: string
}

/** 聊天附件（列表里不带 content，单独查看时才有） */
export interface ChatAttachment {
  id: number
  owner_name: string
  conversation_id?: number
  message_id?: number
  name: string
  kind: string
  size: number
  format: string
  language?: string
  content?: string
  line_count: number
  tokens: number
  sensitive: SensitiveCount[] | null
  warnings: string[] | null
  pasted: boolean
  /** 图片附件（kind 为 image）：原图尺寸、谁识别的（例如“DeepSeek · deepseek-flash”） */
  width?: number
  height?: number
  described_by?: string
  created_at: string
}

/** 打开一篇文档时看到的内容（version 是显示的版本：有正在建索引的新版本时是新版本） */
export interface KBDocumentView extends KBDocument {
  folder_path: string[]
  /** 文档在知识库里的路径，以知识库为根：/运维手册/数据库/主库切换.docx（跟着所在目录和文件名算，移动后自动变） */
  path?: string
  version: KBVersion | null
  chunks: KBChunkRef[] | null
  /** 在 Git 同步的文件夹里：正文、位置只能在 Git 上改 */
  synced?: boolean
  /** 同步来的文档的来源：仓库、分支、路径、提交，link 是“在 Git 中打开” */
  git?: KBGitDocInfo
}

// —— 知识库更新策略：Git 同步（docs/design/26）——

export interface KBGitDocInfo {
  source_id: number
  source_name: string
  repo_url: string
  branch: string
  path: string
  commit: string
  link?: string
  synced_at: string
}

/** 被答复引用过的文档现在的状态 */
export interface KBCitationState {
  document_id: number
  title: string
  current_version_no: number
  deleted: boolean
  /** 文档现在所在的库：环境 ID，空表示通用库（老版本后端没有这个字段） */
  environment?: string
}

/** 向量模型（一个“代次”：换模型就是新代次，后台重建完再切换） */
export interface KBGeneration {
  id: number
  provider: string
  base_url: string
  model: string
  dims: number
  batch_size: number
  has_key: boolean
  /** building / active / retired / failed */
  status: string
  total: number
  done: number
  error: string
  created_by: string
  created_at: string
  activated_at: string | null
}

export interface KBEmbeddingPreset {
  id: string
  name: string
  base_url: string
  model: string
  dims: number
  batch_size: number
  send_dims: boolean
  need_key: boolean
  note: string
  /** 本地开源模型（数据不出内网），页面上单独一组 */
  local?: boolean
}

export interface KBRerankPreset {
  id: string
  name: string
  url: string
  model: string
  note?: string
  local?: boolean
}

export interface KBRetrieval {
  top_k: number
  candidates: number
  review_days: number
  purge_days: number
}

/** 设定 › 知识库 */
export interface KBSettings {
  active: KBGeneration | null
  building: KBGeneration | null
  last_failed: KBGeneration | null
  rerank: { url: string; model: string; has_key: boolean }
  retrieval: KBRetrieval
  stats: { documents: number; drafts: number; chunks: number; embeddings: number }
  iterative_scan: boolean
  embedding_providers: KBEmbeddingPreset[]
  rerank_providers: KBRerankPreset[]
  /** 图片理解模型（docs/design/18） */
  vision: KBVisionView
  vision_providers: KBVisionPreset[]
}

export interface KBVisionPreset {
  id: string
  name: string
  base_url: string
  model: string
  need_key: boolean
  note: string
  local?: boolean
}

/** 图片理解模型的现状 */
export interface KBVisionView {
  enabled: boolean
  provider: string
  /** 图片会发送给谁（厂商名，自定义时是接口的域名） */
  vendor: string
  base_url: string
  model: string
  has_key: boolean
  /** 缓存了几张图片的识别结果 */
  cached_images: number
  /** 正在排队或识别的文档、识别出错的文档 */
  pending_docs: number
  failed_docs: number
}

/** 图片理解模型的配置（api_key 留空表示沿用已保存的；clear 为 true 表示不用） */
export interface KBVisionInput {
  provider: string
  base_url: string
  model: string
  api_key: string
  clear?: boolean
}

/** 用测试图片试一次的结果：图里有一个随机 4 位数，模型认对了 found 才是 true */
export interface KBVisionTestResult {
  code: string
  found: boolean
  reply: string
  latency_ms: number
  tokens: number
}

// —— 登录、账号、操作日志、数据库 ——

/** 角色：viewer 只读、operator 运维、admin 管理员 */
export type Role = 'viewer' | 'operator' | 'admin'

/** 当前登录的是谁（GET /api/v1/me） */
export interface Me {
  /** 账号 id；安装令牌和本机开发模式为 0 */
  user_id: number
  /** 登录用户名（操作日志里记的就是它） */
  name: string
  display_name: string
  role: Role
  role_label: string
  /** 根账号 SimpleOps：只有它能管理用户 */
  root: boolean
  /** 还在用初始密码，必须先改密码才能用别的功能 */
  must_change_password: boolean
  /** 服务器上的脚本用安装令牌调用（网页上一般不会出现） */
  install: boolean
  /** 没有配置安装令牌（只适合本机开发，不用登录） */
  dev: boolean
  /** 可以在配置里关掉的功能（旧版本没有这个字段时都算开着） */
  features?: { dev_assistant?: boolean; user_memory?: boolean }
  /** 根账号还在用初始密码（只告诉根账号和管理员）：页面顶部一直显示红色提醒 */
  root_default_password?: boolean
}

/** 一个登录账号（用户管理页面，只有根账号能看） */
export interface User {
  id: number
  username: string
  display_name: string
  role: Role
  is_root: boolean
  must_change_password: boolean
  created_by: string
  created_at: string
  updated_at: string
  password_changed_at: string | null
  last_login_at: string | null
  disabled_at: string | null
}

/** 新建账号时填的内容 */
export interface UserInput {
  username: string
  display_name: string
  role: Role
  /** 初始密码，本人第一次登录后必须改 */
  password: string
}

export interface AuditLog {
  id: number
  at: string
  actor: string
  role: Role
  action: string
  target_type: string
  target_id: string
  summary: string
  detail: unknown
  ip: string
}

export interface DatabaseProblem {
  level: 'fail' | 'warn'
  message: string
}

export interface DatabaseInfo {
  mode: 'builtin' | 'external'
  report: {
    target: string
    server: string
    server_num: number
    encoding: string
    timezone: string
    user: string
    schema: string
    can_create: boolean
    problems: DatabaseProblem[] | null
  }
  latency_ms: number
  migrations: { current: number; latest: number; pending: { version: number; name: string }[] | null } | null
  size_bytes: number
  pool: { max_open: number; open: number; in_use: number; idle: number }
  backup: { at: string; file: string; bytes: number; ok: boolean; message: string; kept: number } | null
  backups: { name: string; bytes: number; at: string }[] | null
  backup_dir: string
  checked_at: string
  /** 存储位置和更换数据库地址的情况 */
  location?: DatabaseLocation
}

/** 一个数据库地址（不含密码） */
export interface DatabaseAddressView {
  install: boolean
  target: string
  user: string
  set_at?: string
  by?: string
}

/** 最近一次更换数据库地址的结果 */
export interface DatabaseSwitchResult {
  at: string
  kind: 'switch' | 'back' | 'install'
  ok: boolean
  from: string
  to: string
  by: string
  message?: string
}

/** 正在进行的切换 */
export interface DatabaseSwitchProgress {
  phase: '' | 'draining' | 'restarting'
  kind?: string
  to?: string
  since?: string
  deadline?: string
  turns: number
  jobs: number
  error?: string
}

/** 现在数据存在哪里（GET /database/switch，GET /database 的 location） */
export interface DatabaseLocation {
  host: string
  port: number
  database: string
  user: string
  target: string
  /** install：安装时的地址；switched：换过的地址 */
  source: 'install' | 'switched'
  set_at?: string
  by?: string
  install_target?: string
  previous?: DatabaseAddressView
  last?: DatabaseSwitchResult
  progress: DatabaseSwitchProgress
}

/** 页面上填的新地址：整串连接串，或分项填 */
export interface DatabaseSwitchInput {
  use?: '' | 'previous'
  url?: string
  host?: string
  port?: number
  database?: string
  user?: string
  password?: string
  sslmode?: string
  root_password?: string
  confirm_database?: string
}

/** 测试新地址的结果 */
export interface DatabaseProbe {
  host: string
  port: number
  database: string
  user: string
  target: string
  connected: boolean
  ok: boolean
  server: string
  latency_ms: number
  problems: DatabaseProblem[]
  schema: { current: number; latest: number; pending: number }
  contents: {
    kind: 'empty' | 'simpleops' | 'other' | ''
    tables: number
    users: number
    documents: number
    conversations: number
    models: number
    incidents: number
    clashes?: string[]
  }
  /** database：同一个库换个连法；identical：和现在一模一样 */
  same: '' | 'database' | 'identical'
  keys: { total: number; readable: number }
}

/** 系统信息 */
/** 设定 › 并发与重试（GET/PUT /settings/runtime，管理员） */
export interface RunSettingsValues {
  max_concurrent_turns: number
  model_retries: number
  /** 不允许主管派子 Agent（回到单 Agent）；默认允许 */
  team_off?: boolean
  /** 同时最多几个子 Agent（1～6），0 或不填表示默认 6 */
  max_sub_agents?: number
  /** 查得多时写答复前不交复核员查结论要点；默认交 */
  review_off?: boolean
}
export interface RunSettings extends RunSettingsValues {
  /** 没在页面上改过时用的值（配置文件 + 程序默认） */
  defaults: RunSettingsValues
  /** 页面上改过 */
  custom: boolean
  running: number
  waiting: number
  updated_by?: string
  updated_at?: string
}

/** 通知渠道（设定 › 通知；docs/design/22）。inbox 是内置的“网页提醒”（docs/design/30） */
export type NotifyKindId = 'inbox' | 'email' | 'feishu' | 'wecom' | 'dingtalk' | 'slack' | 'teams' | 'googlechat' | 'webhook'
/** 环境通知规则里的事件（都是故障的事件；任务结果在每个任务里选通知方式） */
export type NotifyEventId = 'incident_new' | 'investigated' | 'investigated_manual' | 'resolved'
export interface NotifyKind {
  kind: NotifyKindId
  name: string
  /** 地址的样子（输入框提示） */
  example?: string
  /** 能不能填签名密钥（飞书签名校验、钉钉加签、通用 Webhook） */
  sign_secret: boolean
  /** 内置的种类（网页提醒）：不能新建 */
  builtin?: boolean
}
export interface NotifySettings {
  smtp_host?: string
  smtp_port?: number
  smtp_username?: string
  smtp_from?: string
  smtp_tls?: string
}
/** 机密：只写不读，修改时留空表示不改 */
export interface NotifySecret {
  url?: string
  sign_secret?: string
  password?: string
}
export interface NotifyChannel {
  id: number
  name: string
  kind: NotifyKindId
  kind_name: string
  enabled: boolean
  settings: NotifySettings
  /** 打了码的提示，例如 https://open.feishu.cn/…cdef（带签名密钥） */
  secret_hint: string
  last_test_at: string | null
  last_test_error: string
  rule_count: number
  /** 几个任务勾了它 */
  task_count: number
  /** 内置的渠道（网页提醒）：不能删除，没有地址和密码 */
  builtin?: boolean
  /** 保存了签名密钥 */
  sign_secret_set: boolean
  created_by: string
  updated_by: string
  updated_at: string
}
export interface NotifyChannelInput {
  name: string
  kind: NotifyKindId
  enabled?: boolean
  settings: NotifySettings
  secret: NotifySecret
}
/** 设定 › 通知 的全局选项（rc.10） */
export interface NotifyOptions {
  /** 通知里带不带 SimpleOps 页面链接（“打开故障页面”“打开这次运行”），默认不带 */
  include_link: boolean
}
export interface NotifyOptionsView extends NotifyOptions {
  /** config.yaml 的 incidents.public_url：链接用它拼，为空时打开开关也没有链接 */
  public_url: string
  updated_by?: string
  updated_at?: string
}
export interface NotifySummary {
  channels: number
  email_channels: number
  failing_channels: number
}
export interface NotifyRule {
  id?: number
  channel_id: number
  events: NotifyEventId[]
  recipients: string[]
  enabled: boolean
  channel_name?: string
  channel_kind?: NotifyKindId
  channel_enabled?: boolean
}
/** 一个环境每种事件会发到哪里（只算不发） */
export interface NotifyPlan {
  rules: number
  events: Record<NotifyEventId, string[]>
  problem?: string
}
export interface NotifyRulesResponse {
  rules: NotifyRule[]
  plan: NotifyPlan
}
/** 任务勾选的一个通知方式：哪个渠道，邮件渠道再填收件人（docs/design/30） */
export interface NotifyTarget {
  channel_id: number
  recipients: string[]
}
/** 任务编辑页里能勾的渠道：只有名字和种类 */
export interface NotifyChoice {
  id: number
  name: string
  kind: NotifyKindId
  kind_name: string
  enabled: boolean
}

/** 网页提醒（侧栏铃铛）的一条消息 */
export interface InboxMessage {
  id: number
  project_id: string
  environment: string
  /** task_result / incident_new / investigated / resolved / test */
  event: string
  level: 'critical' | 'warning' | 'info' | 'resolved'
  title: string
  summary: string
  /** 点开去哪：站内地址，例如 #/tasks/3/runs/8 */
  route: string
  created_at: string
  read: boolean
}
export interface InboxPage {
  messages: InboxMessage[]
  unread: number
  has_more: boolean
}
export interface InboxStatus {
  unread: number
  latest_id: number
}

// —— 模型设置 ——

/** 厂商目录里推荐的模型版本 */
export interface ModelOption {
  id: string
  label: string
  note?: string
}

/** 模型厂商 */
export interface Provider {
  id: string
  name: string
  base_url: string
  needs_key: boolean
  key_url?: string
  models: ModelOption[]
  extra_fields?: Record<string, unknown>
  note?: string
  /** 本地开源模型（Ollama、vLLM 等跑在自己机器上的服务） */
  local?: boolean
}

/** 配置好的一个模型（后端永远不返回 key 本身）。可以有多个，其中一个是默认 */
export interface ModelProfile {
  id: number
  name: string // 自定义名称，可以为空
  display_name: string // 名称，或“厂商 · 版本”
  provider: string
  provider_name: string
  base_url: string
  model: string
  extra_fields?: Record<string, unknown>
  /** 用哪种接口：空 = Chat Completions，responses = OpenAI Responses 接口 */
  api: string
  api_key_set: boolean
  key_from_config: boolean // key 来自配置文件（set-model-key.sh）
  is_default: boolean
  /** 查询模型：设了时 Agent 查的每一步用它，结论由默认模型或会话选的模型写（只能有一个） */
  is_query: boolean
  /** 模型服务的上下文长度（token），0 表示不知道；本地模型测试时自动查到 */
  context_window: number
  local: boolean
  error?: string // 不为空表示现在用不了（例如 key 解不开），需要编辑后重新填 key
  updated_at: string
}

/** 新增 / 修改 / 测试模型时提交的内容 */
export interface ModelRequest {
  profile_id?: number // 正在编辑的模型，测试连接时用来沿用它的 key
  name: string
  provider: string
  base_url: string
  model: string
  api_key: string // 留空表示沿用已保存的 key（只沿用接口地址相同的模型的 key）
  extra_fields: Record<string, unknown> | null
  /** 空或 chat = Chat Completions，responses = OpenAI Responses 接口 */
  api: string
  make_default?: boolean
  /** 手填的上下文长度（token），0 表示不知道；本地模型测试时能查到的以查到的为准 */
  context_window?: number
}

/** 一个模型在某个时间段的 token 用量。对应后端 usage.ModelUsage */
export interface ModelUsage {
  label: string // “厂商 · 模型”
  provider: string
  model: string
  input_tokens: number
  output_tokens: number
  turns: number // 几轮对话
  calls: number // 调用了几次模型
  estimated_tokens?: number // 输入输出里估算的部分（输出中途断掉、厂商没报用量的调用）
}

/** 用量汇总 */
export interface UsageSummary {
  from?: string
  to?: string
  models: ModelUsage[] // 按总用量从多到少
  total: ModelUsage
}

/** 按小时 / 天 / 周 / 月统计的粒度（只能查 31 天以内） */
export type UsageBucket = 'hour' | 'day' | 'week' | 'month'

/** 一个时间格子里的用量。date 是格子的开始（按请求的时区；周从周一开始）：按天 / 周 / 月是 YYYY-MM-DD，按小时是 YYYY-MM-DD HH:00 */
export interface UsagePoint {
  date: string
  input_tokens: number
  output_tokens: number
  turns: number
  calls: number
}

/** 一个模型的按时间用量；只列有用量的格子，没有用量的日子由页面补 0。对应后端 usage.ModelSeries */
export interface UsageModelSeries {
  label: string
  provider: string
  model: string
  points: UsagePoint[]
}

/** 按时间的用量（GET /api/v1/usage/timeline） */
export interface UsageTimeline {
  bucket: UsageBucket
  timezone: string
  models: UsageModelSeries[]
}

/** “获取模型列表”的结果：先问厂商，取不到再读公开模型目录 models.dev（后端 llm/model_list.go） */
export interface ModelList {
  /** vendor = 厂商接口（这个 key 实际能用的）；catalog = 公开模型目录 */
  source: 'vendor' | 'catalog'
  /** 能用来对话的模型，新的在前 */
  models: ListedModel[]
  /** 不能用来对话的（向量、语音、画图、重排等） */
  others?: string[]
  /** 厂商列表没取到的原因（改用公开目录时） */
  vendor_error?: string
}

export interface ListedModel {
  id: string
  name?: string
  released?: string
  /** 公开目录里标着不支持调用工具 */
  no_tools?: boolean
}

/** “测试连接”的结果 */
export interface ModelTestResult {
  ok: boolean
  latency_ms: number
  reply?: string
  error?: string
  /** 碰到已知的兼容限制、自动改了参数才通过时的说明 */
  adjusted?: string
  /** 自动调整后的完整附加参数和接口（页面据此更新“高级”里的设置，保存时一并提交） */
  extra_fields?: Record<string, unknown>
  api?: string
  /** 从本地模型服务自己的接口查到的信息 */
  runtime?: ModelRuntimeInfo
  /** 能用但要注意的地方（例如上下文长度偏小） */
  warnings?: string[]
  /** 保存时会记下的上下文长度 */
  context_window?: number
}

/** 本地模型服务报告的信息。对应后端 llm.RuntimeInfo */
export interface ModelRuntimeInfo {
  context_length?: number
  max_context_length?: number
  capabilities?: string[]
}

// —— 资源管理 ——

/** 资源种类 */
export type ResourceKind = 'project' | 'environment' | 'host' | 'middleware' | 'mcp_server' | 'alert_source'

/** 一次资源修改 */
export interface InventoryChange {
  op: 'add' | 'update' | 'delete'
  kind: ResourceKind
  project_id?: string
  environment?: string
  id?: string
  item?: unknown
}

/** 网页上交给 Agent 的凭据（只有名字，没有内容） */
export interface Credential {
  name: string
  ref: string
  size: number
  updated_at: string
  /** 哪些地方在用这个凭据（资源登记里的主机、中间件、MCP 接入、告警来源，或某项设定） */
  used_by?: CredentialUse[]
}

/** 用到某个凭据的一处：scope 是“项目/环境”，kind 是 host、middleware、mcp_server、alert_source 或 setting */
export interface CredentialUse {
  scope: string
  kind: string
  id: string
  name?: string
}

/**
 * 资源登记里一个 MCP 接入的完整写法（和后端 inventory.MCPServer 一致），表单编辑用。
 * secret_env / secret_headers 的值是凭据引用；secret_headers 可以写成 "Bearer <引用>"。
 */
export interface MCPServerItem {
  id: string
  name: string
  description?: string
  middleware_id?: string
  transport: 'stdio' | 'http'
  command?: string
  args?: string[]
  env?: Record<string, string>
  secret_env?: Record<string, string>
  url?: string
  headers?: Record<string, string>
  secret_headers?: Record<string, string>
  allowed_tools: string[]
  access?: string
  timeout_seconds?: number
  /** 这是知识库：Agent 把它当知识库查（和自家知识库一起查、结果融合），不把检索工具直接给模型 */
  knowledge?: MCPKnowledge
  [extra: string]: unknown
}

/** 登记成知识库的 MCP：哪个工具是检索、问题放哪个参数 */
export interface MCPKnowledge {
  search_tool: string
  query_arg?: string
  top_k_arg?: string
  extra_args?: Record<string, unknown>
}

/**
 * 试连时看到的一个工具。hint：read_only 服务标注只读、modifies 服务按会改东西标注、
 * destructive 服务标注有破坏性、name_read 服务没标注但看名字像只读、name_other 服务没标注且名字不像只读
 */
export interface MCPProbedTool {
  name: string
  title?: string
  description?: string
  hint: 'read_only' | 'modifies' | 'destructive' | 'name_read' | 'name_other'
  suggested: boolean
}

/** “连接并列出工具”的结果。annotated 为 false 时建议只是按工具名猜的 */
export interface MCPProbe {
  server?: string
  tools: MCPProbedTool[]
  annotated: boolean
  /** 给管理员的提醒代号：own_knowledge = 连的是 SimpleOps 自家知识库平台 */
  notice?: string
}

// —— 故障 ——

/** 故障状态：open 未解决（进行中），resolved 已解决（历史记录） */
export type IncidentStatus = 'open' | 'resolved'

/** 自动调查的状态 */
export type InvestigationStatus = 'pending' | 'running' | 'done' | 'failed' | 'skipped'

/** 一条故障。对应后端 incident.Incident */
export interface Incident {
  id: number
  project_id: string
  environment: string
  source_id: string
  source_type: string
  fingerprint: string
  alert_name: string
  title: string
  severity: 'critical' | 'warning' | 'info'
  target: string
  description: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
  alert_url?: string
  /** 告警系统那边的状态：firing 还在发生，resolved 指标已恢复 */
  alert_status: 'firing' | 'resolved'
  first_seen_at: string
  last_seen_at: string
  alert_resolved_at?: string
  fired_count: number
  /** 这条故障下有几条关联告警（告警归并）；上面的告警字段是其中最严重的那条 */
  alert_count: number
  /** 被人工合并到了哪条故障（合并后这条进历史记录） */
  merged_into?: number
  /** 维护静默期间建的：只记录，不调查、不通知、不触发任务 */
  silence_id?: number
  status: IncidentStatus
  investigation: InvestigationStatus
  conversation_id: number
  summary: string
  investigation_error?: string
  notified_at?: string
  notify_error?: string
  root_cause: string
  resolved_by?: string
  resolved_at?: string
  /** 解决后生成的知识库复盘草稿 */
  kb_document_id?: number
  created_at: string
  updated_at: string
}

/** 故障时间线上的一件事 */
export interface IncidentEvent {
  id: number
  incident_id: number
  kind: string
  message: string
  created_at: string
}

/** 故障下的一条关联告警（告警归并） */
export interface IncidentAlert {
  id: number
  incident_id: number
  source_id: string
  source_type: string
  fingerprint: string
  alert_name: string
  title: string
  severity: 'critical' | 'warning' | 'info'
  target: string
  description?: string
  labels?: Record<string, string>
  alert_url?: string
  group_key?: string
  alert_status: 'firing' | 'resolved'
  first_seen_at: string
  last_seen_at: string
  alert_resolved_at?: string
  fired_count: number
  /** 怎么归进来的，例如“同一机器 10.0.0.5”；建故障的那条为空 */
  matched_by?: string
}

/** 故障详情：故障本身 + 关联告警 + 时间线 */
export interface IncidentDetail extends Incident {
  alerts: IncidentAlert[]
  events: IncidentEvent[]
}

/** 告警归并规则（补齐默认值后的） */
export interface AlertGroupingRule {
  enabled: boolean
  window_minutes: number
  labels: string[]
  use_group_key: boolean
  wait_seconds: number
}

/** 环境登记的一个告警来源（不含令牌） */
export interface AlertSourceInfo {
  id: string
  type: string
  name: string
  description?: string
  webhook_path: string
  auto_investigate: boolean
  grouping: AlertGroupingRule
}

// —— 设定：工具开关 ——

/** 开关种类：内置工具、整个 MCP 接入、MCP 接入里的一个工具 */
export type CapabilityKind = 'builtin_tool' | 'mcp_server' | 'mcp_tool'

/** 一个内置工具及其开关。locked 表示基础工具，不能停用 */
export interface BuiltinTool {
  name: string
  label: string
  description: string
  locked: boolean
  locked_reason?: string
  enabled: boolean
}

/** MCP 接入里的一个工具（来自资源登记的 allowed_tools） */
export interface MCPToolSwitch {
  name: string
  description?: string
  enabled: boolean
}

/** 一个 MCP 接入及其开关；probe 是“检查连接”的结果 */
export interface MCPServerSwitch {
  id: string
  name: string
  description?: string
  transport: string
  access: string
  enabled: boolean
  tools: MCPToolSwitch[]
  probe?: { ok: boolean; error?: string; missing?: string[] }
}

/** 一个项目环境的工具清单。对应后端 capability.Overview */
export interface CapabilityOverview {
  builtins: BuiltinTool[]
  mcp_servers: MCPServerSwitch[]
}

// —— 设定：技能 ——

/** 一个技能：某类问题的排查步骤 */
export interface Skill {
  id: number
  name: string
  /** 适用场景，Agent 靠它判断要不要用 */
  description: string
  /** 排查步骤（Markdown） */
  content: string
  /** 全局开关 */
  enabled: boolean
  /** 版本号：改名称、适用场景或步骤时 +1 */
  version?: number
  updated_by: string
  created_at: string
  updated_at: string
}

/** 新建或修改技能时提交的内容 */
export interface SkillInput {
  name: string
  description: string
  content: string
  enabled?: boolean
  operator?: string
}

/** 会话上对一个技能的设置：跟随（文件夹默认 + 自动匹配）、指定、排除 */
export type SkillMode = 'inherit' | 'include' | 'exclude'

/** 一个技能在某个会话里的状态。effect 是最终效果：固定加载、按场景自动挑、不用 */
export interface ConversationSkill {
  id: number
  name: string
  description: string
  enabled: boolean
  folder_default: boolean
  mode: SkillMode
  effect: 'pinned' | 'auto' | 'off'
}

// —— 任务（docs/design/23） ——

/** 定时规则。对应后端 task.Schedule */
export type ScheduleEvery = 'day' | 'week' | 'month_day' | 'month_workday' | 'hours'
export interface TaskSchedule {
  every: ScheduleEvery
  /** "09:00"；每隔几小时时只用分钟 */
  time: string
  /** 每周：1=周一 … 7=周日 */
  weekdays?: number[]
  /** 每月几号 1～31，或每月第几个工作日 1～10 */
  day?: number
  /** 每隔几小时：1、2、3、4、6、8、12 */
  hours?: number
}

export type TaskTrigger = 'schedule' | 'once' | 'event'
export type TaskStatus = 'trial' | 'enabled' | 'paused' | 'done'
export type TaskNotifyMode = 'none' | 'always' | 'abnormal'
export type TaskRunTrigger = 'schedule' | 'catchup' | 'once' | 'manual' | 'trial' | 'event'
export type TaskRunStatus = 'queued' | 'running' | 'done' | 'limit' | 'failed' | 'skipped'
export type TaskVerdict = '' | 'normal' | 'abnormal' | 'unknown'

/** 事件种类。对应后端 task.Event* */
export type TaskEventKind = 'incident_new' | 'incident_refire' | 'incident_resolved' | 'task_finished' | 'job'

/** 事件任务的条件。对应后端 task.EventSpec，只有和 kind 相关的字段有用 */
export interface TaskEventSpec {
  kind: TaskEventKind
  /** 故障类：最低级别，空 = 任何级别 */
  min_severity?: '' | 'warning' | 'critical'
  /** 故障类：告警名，可以用 * 通配，空 = 任何 */
  alert_name?: string
  /** 别的任务跑完：哪个任务 */
  task_id?: number
  /** 别的任务跑完：abnormal 结果异常时（默认）/ any 每次 */
  on?: '' | 'abnormal' | 'any'
  /** 外部 job：哪个推送入口 */
  hook_id?: string
  /** 外部 job：空 = 任何结果 / failed / success */
  job_status?: '' | 'failed' | 'success'
}

/** 触发一次运行的事件（运行记录上保存的） */
export interface TaskEvent {
  kind: TaskEventKind
  ref: string
  title: string
  severity?: string
  alert_name?: string
  task_id?: number
  result?: string
  hook_id?: string
  job_status?: string
  details: string
  depth?: number
  /** 试跑时环境里还没有这类事件，用的样例 */
  sample?: boolean
}

/** 外部 job 推送入口（不含令牌）。对应后端 task.Hook */
export interface TaskHook {
  id: number
  project_id: string
  environment: string
  hook_id: string
  name: string
  token_hint: string
  last_received_at?: string
  last_payload?: string
  created_by: string
  created_at: string
  /** 用到这个入口的事件任务 */
  used_by: string[]
}

/** 维护静默的一个条件 */
export interface SilenceMatcher {
  name: string
  value: string
}

/** 维护静默。对应后端 incident.Silence */
export interface Silence {
  id: number
  project_id: string
  environment: string
  matchers: SilenceMatcher[]
  reason: string
  starts_at: string
  ends_at: string
  from_incident_id?: number
  matched_count: number
  created_by: string
  created_at: string
  cancelled_at?: string
  cancelled_by?: string
  state: 'pending' | 'active' | 'expired' | 'cancelled'
}

/** 一个任务。对应后端 task.Task */
export interface Task {
  id: number
  project_id: string
  environment: string
  name: string
  instructions: string
  result_format: string
  skill_ids: number[]
  trigger_kind: TaskTrigger
  schedule?: TaskSchedule
  run_at?: string
  event_spec?: TaskEventSpec
  max_iterations: number
  /** 0 = 不限 */
  max_tokens: number
  timeout_minutes: number
  /** 允许查同一项目别的环境（环境比对用） */
  cross_env?: boolean
  /** 什么时候通知 */
  notify_mode: TaskNotifyMode
  /** 发到哪些通知方式（内置任务为空：它的通知按环境的通知规则发） */
  notify_targets: NotifyTarget[]
  daily_limit: number
  status: TaskStatus
  builtin?: string
  owner: string
  next_run_at?: string
  last_run_id?: number
  trial_run_id?: number
  created_by: string
  updated_by: string
  created_at: string
  updated_at: string
}

/** 一次运行用到的技能 */
export interface TaskSkillUsed {
  skill_id: number
  name: string
  version?: number
  how: 'specified' | 'matched' | 'auto'
  fell_back?: boolean
}

/** 任务的一次运行。对应后端 task.Run */
export interface TaskRun {
  id: number
  task_id: number
  trigger: TaskRunTrigger
  trigger_detail: string
  scheduled_for?: string
  requested_by: string
  status: TaskRunStatus
  verdict: TaskVerdict
  instructions?: string
  conversation_id?: number
  answer_message_id?: number
  summary?: string
  error: string
  notified_at?: string
  notify_result: string
  event_kind?: TaskEventKind
  event_ref?: string
  event_data?: TaskEvent
  chain_depth?: number
  model_name: string
  iterations: number
  input_tokens: number
  output_tokens: number
  duration_ms: number
  tool_calls: number
  wasted_tool_calls: number
  skills_used: TaskSkillUsed[]
  created_at: string
  started_at?: string
  finished_at?: string
}

/** 任务列表的一行：任务 + 最近一次运行 */
export interface TaskItem extends Task {
  last_run?: TaskRun
}

/** 任务的默认上限（新建时填好） */
export interface TaskDefaults {
  max_iterations: number
  max_tokens: number
  timeout_minutes: number
  daily_limit: number
}

/** 新建或修改任务时提交的内容。对应后端 task.Input */
export interface TaskInput {
  name: string
  instructions: string
  result_format: string
  skill_ids: number[]
  trigger_kind: TaskTrigger
  schedule?: TaskSchedule | null
  /** 一次性任务：为空表示确认后立即执行 */
  run_at?: string | null
  /** 事件触发的条件 */
  event_spec?: TaskEventSpec | null
  max_iterations: number
  /** 0 = 没填，用默认值；-1 = 不限 */
  max_tokens: number
  timeout_minutes: number
  /** 允许查同一项目别的环境（环境比对用） */
  cross_env?: boolean
  notify_mode: TaskNotifyMode
  /** 发到哪些通知方式；不传时新建用默认（网页提醒）、修改保持原样 */
  notify_targets?: NotifyTarget[]
  daily_limit: number
}

/** 一句话起草的结果 */
export interface TaskDraft {
  input: TaskInput
  /** 模型说的需要核对的地方 */
  note: string
  /** 草稿哪里还不合法，保存前要改 */
  issue?: string
}

// —— 联网查官方资料（后端 internal/vendordocs，docs/design/28）——

/** 漏洞库 OSV.dev 里的一个包 */
export interface VendorOSVPackage {
  ecosystem: string
  name: string
  version?: string
}

/** 一种软件的官方资料来源（内置或管理员加的） */
export interface VendorSource {
  id: string
  name: string
  aliases?: string[]
  github?: string
  tag_format?: string
  changelog?: string
  heading?: string
  prefer_changelog?: boolean
  notes_page?: string
  osv?: VendorOSVPackage[]
  security_page?: string
  homepage?: string
  custom?: boolean
}

export type VendorKind = 'releases' | 'security' | 'versions'

export interface VendorSourceView extends VendorSource {
  enabled: boolean
  hosts: string[]
  kinds: VendorKind[]
}

export interface VendorDocsSettingsValues {
  enabled: boolean
  unattended: boolean
  disabled: string[]
  custom: VendorSource[]
  github_token_ref: string
  proxy_url: string
}

export interface VendorDocsSettings extends VendorDocsSettingsValues {
  sources: VendorSourceView[]
  allowlist: string[]
  updated_by?: string
  updated_at?: string
}

export interface VendorRequest {
  product: string
  kind: VendorKind
  from_version: string
  to_version: string
  keyword: string
}

export interface VendorRelease {
  version: string
  title?: string
  date?: string
  url?: string
  notes?: string
  prerelease?: boolean
}

export interface VendorVuln {
  id: string
  aliases?: string[]
  summary: string
  severity?: string
  fixed?: string[]
  published?: string
  url: string
}

export interface VendorResult {
  product: string
  product_name: string
  kind: VendorKind
  from?: string
  to?: string
  latest?: string
  source_type: string
  releases?: VendorRelease[]
  omitted?: number
  vulns?: VendorVuln[]
  notes?: string[]
  link?: string
  security_page?: string
  fetched: { url: string; cached: boolean; fetched_at: string }[]
}

export interface VendorTestResponse {
  ok: boolean
  error?: string
  result?: VendorResult
}

// —— 首次使用引导（docs/design/16“首次使用引导”）——

export type OnboardingStep = 'welcome' | 'model' | 'host' | 'question' | 'done'
export type SkippableStep = 'model' | 'host' | 'question'

/** 一个账号的引导进度（存在服务器上，换浏览器也接着走） */
export interface OnboardingState {
  step?: OnboardingStep
  skipped?: SkippableStep[]
  started_at?: string
  /** 点了“以后再说”或中途退出：不再自动弹，横幅上留“继续上手引导” */
  dismissed_at?: string
  done_at?: string
  hint_sources_seen?: boolean
  first_visit_seen?: boolean
  /** 升级前就有的账号：系统早就在用了，不自动弹 */
  upgraded?: boolean
}

export interface OnboardingInfo {
  /** false：不是登录账号（本机开发模式），不保存进度 */
  persist: boolean
  state: OnboardingState
  /** Agent 所在机器的主机名（登记这台机器时的默认名字）；只给管理员 */
  hostname?: string
  /** 建只读账号的脚本位置，例如 /usr/share/simpleops-agent/deploy/add-readonly-account.sh；只给管理员 */
  readonly_script?: string
  /** 这台机器的 IPv4 地址：登记别的服务器时，只读账号只允许从这里登录；只给管理员 */
  local_addresses?: string[]
  /** 这套系统第一次有人走完引导的时间（上手检查页显示“开始使用”的日期） */
  started_at?: string
  /** 只给根账号：密码还是安装时的 SimpleOps */
  default_password?: boolean
}

export interface OnboardingUpdate {
  step?: OnboardingStep
  skipped?: SkippableStep[]
  dismissed?: boolean
  hint_sources_seen?: boolean
  first_visit_seen?: boolean
  restart?: boolean
}

/** Agent 生成的 SSH 钥匙：私钥只在服务器上，这里只有公钥 */
export interface GeneratedKeypair {
  name: string
  ref: string
  public_key: string
  fingerprint: string
  readonly_script: string
}

/** 资源登记里一台服务器的完整写法（和后端 inventory.Host 一致），表单编辑用 */
export interface HostItem {
  id: string
  name: string
  address: string
  description?: string
  roles?: string[]
  ssh: {
    port?: number
    user: string
    auth_method: 'private_key' | 'password'
    credential_ref: string
    access?: string
    host_key_fingerprint?: string
    insecure_skip_host_key_check?: boolean
  }
  prometheus_labels?: Record<string, string>
  log_labels?: Record<string, string>
  [key: string]: unknown
}

/** 测试连接失败的原因：code 决定页面上显示哪句说明，message / hint 是后端的中文原话 */
export interface ProbeProblem {
  stage?: string
  code: string
  message: string
  hint?: string
  detail?: string
}

export interface HostProbeResult {
  hostname: string
  uptime_seconds: number
  load1: number
  uptime_text?: string
  identity: string
  root: boolean
  /** 登录账号所在的能提权的组（wheel、sudo、docker……），非空就红字警告 */
  power_groups?: string[]
}

export interface HostProbeResponse {
  ok: boolean
  host_key?: { fingerprint: string; type: string }
  result?: HostProbeResult
  problem?: ProbeProblem
}

/** 资源管理里 Prometheus、日志来源的“试打开链接”：按示例查询和最近 1 小时生成的证据链接 */
export interface MiddlewareLinkPreview {
  ok: boolean
  link?: string
  label?: string
  /** 示例查询（Prometheus 是 up） */
  query?: string
  /** template：按链接模板生成；explore：没有模板，用 Grafana Explore（只读角色打不开） */
  mode?: 'template' | 'explore'
  /** 生成不了的原因：code 为 template（模板写错，detail 是原因）、grafana_missing（detail 是 Grafana 的 ID）、none（什么都没配） */
  problem?: ProbeProblem
}

export interface MiddlewareProbeResponse {
  ok: boolean
  targets?: number
  down?: number
  down_examples?: string[]
  problem?: ProbeProblem
}

/** 搬服务器：服务器 + 勾选的中间件、MCP、告警来源一起搬到另一个环境 */
export interface InventoryMove {
  from_project: string
  from_env: string
  to_project: string
  to_env: string
  host_id: string
  middlewares: string[]
  mcp_servers: string[]
  alert_sources: string[]
}

// ---- 接知识库（Agent 侧） ----

/** 侧栏“知识库”跳到哪 */
export interface KnowledgeLink {
  configured: boolean
  public_url?: string
  version?: string
  error?: string
}

/** 设定 › 知识库：接自家知识库的设置（不含令牌） */
export interface KnowledgePlatformView {
  configured: boolean
  url: string
  has_token: boolean
  token_hint?: string
  /** 用的是 config.yaml 里写的（网页上没保存过） */
  from_config: boolean
  updated_by?: string
  public_url?: string
  version?: string
  role?: string
  error?: string
  /** 选的知识库项目（空 = 自动） */
  project?: string
  /** 令牌能看到的项目 */
  projects?: KBRemoteProject[]
}

export interface KnowledgePlatformInput {
  url: string
  token: string
  /** 对应知识库平台的哪个项目（空 = 自动） */
  project?: string
  clear?: boolean
}

/** 知识库平台上的项目：一个通用库 + 每个环境一个环境库 */
export interface KBRemoteProject {
  id: string
  name: string
  description?: string
  environments: { id: string; name: string; color?: string }[]
}

export interface KnowledgePlatformInfo {
  product: string
  version: string
  public_url: string
  principal: { name: string; role: string; projects?: string[] }
  projects: KBRemoteProject[]
}

/** 一个 Agent 环境在知识库平台上对应的项目和环境库 */
export interface KnowledgeTarget {
  project: string
  /** 环境库 ID；空 = 只查通用库 */
  library: string
  /** 管理员选过（不是按同 ID 自动对上的） */
  chosen?: boolean
  problem?: string
}

/** 侧栏“知识库”页：自家知识库的对应关系 + 各环境登记的别家知识库 */
export interface KnowledgeBinding {
  configured: boolean
  public_url?: string
  error?: string
  project?: KBRemoteProject | null
  targets: Record<string, KnowledgeTarget>
  others: Record<string, { id: string; name: string; tool: string }[]>
}

/** 聊天图片理解模型 */
export interface ChatVisionView {
  enabled: boolean
  provider: string
  vendor: string
  base_url: string
  model: string
  has_key: boolean
  updated_by?: string
  providers: KBVisionPreset[]
}

// —— 多 Agent 协作（后端 agent/trace.go、agent/live.go、chat/collab.go） ——

/** 运行记录里一个节点的种类 */
export type TraceKind = 'agent' | 'model' | 'tool' | 'message' | 'interject' | 'card' | 'plan' | 'note'

/**
 * 运行记录（每轮回答“谁做了什么”的树）里的一个节点。回答进行中由 trace 事件推来（同一个 id 是更新），
 * 答完存下来，GET /conversations/:id/messages/:mid/trace 能取回（保留 30 天）。
 */
export interface TraceNode {
  id: string
  /** 上一级节点（模型调用、工具调用挂在所属 Agent 下面） */
  parent?: string
  kind: TraceKind
  /** 属于哪个 Agent：main（主管）、A1、A2……、review（复核员） */
  agent: string
  /** Agent 节点：supervisor / sub_agent / reviewer */
  role?: string
  /** Agent 节点是按活起的标题，工具节点是工具名 */
  title?: string
  /** Agent 节点：queued / running / waiting / done / error / stopped */
  status?: string
  model?: string
  prompt_version?: string
  input_tokens?: number
  output_tokens?: number
  /** 输入里厂商从提示词缓存读的部分（厂商不报时没有） */
  cached_tokens?: number
  /** 模型返回的思考过程（截断） */
  reasoning?: string
  /** 相对这一轮开始的毫秒数 */
  start_ms: number
  duration_ms?: number
  tool?: string
  call_id?: string
  arguments?: string
  result_chars?: number
  evidence?: string[]
  /** 其中被最终答复引用的（答完才有） */
  cited?: string[]
  /** 消息：谁发给谁（main / A1 / all / user） */
  from?: string
  to?: string
  /** 正文：派活内容、消息、插话、工具结果摘要、程序说明 */
  text?: string
  /** Agent 节点交的报告；出错、被停掉的原因 */
  report?: string
  error?: string
  tokens?: number
  steps?: number
  /** 重启的哪个子 Agent（m42/A1） */
  restart_of?: string
}

/** 答完时一个子 Agent 的样子（重启时按它接着干） */
export interface AgentSnapshot {
  id: string
  title: string
  brief: string
  tools: string[]
  status: string
  report?: string
  error?: string
  steps: number
  tokens: number
  model?: string
  restart_of?: string
}

/** 一条答复的运行记录 */
export interface RunTrace {
  message_id: number
  conversation_id: number
  nodes: TraceNode[]
  agents?: AgentSnapshot[]
  created_at: string
}

/** 会话的子 Agent 名册里的一个：之前的问题里派过的（后端 chat/roster.go） */
export interface RosterAgent {
  /** 引用（m42/A1 = 第 42 条答复里的 A1）：置顶、让它接着干时用 */
  ref: string
  message_id: number
  agent_id: string
  title: string
  /** done / error / stopped */
  status: string
  question?: string
  /** 没置顶的只有开头一段，全文在运行记录里 */
  report?: string
  error?: string
  steps?: number
  tokens?: number
  /** 它是重启的哪一个（m42/A1） */
  restart_of?: string
  answered_at: string
  pinned?: boolean
  pinned_by?: string
  /** 派给它的活，置顶的才带（运行记录过期以后靠它显示） */
  brief?: string
}

/** 会话的子 Agent 名册：置顶的在前，其余最近的在前 */
export interface AgentRoster {
  agents: RosterAgent[]
  /** 进行中的这一轮里已经点了置顶的（A1、A2……），答完存下来 */
  live_pins: string[]
  max_pins: number
}

/** 主管发给人的询问卡片（询问卡片那一行小字提示的 data） */
export interface AgentCard {
  id: string
  question: string
  options: string[]
  recommended: number
  /** 等回答时停着的部分 */
  pauses?: string
  /** waiting / answered / expired */
  status: string
  /** 点了第几个选项（打字回答时为 -1） */
  option: number
  answer?: string
  answered_by?: string
  asked_at: string
  answered_at?: string
}

/** 主管列的计划里的一项（计划那一行小字提示的 data.items） */
export interface PlanItem {
  text: string
  /** 待查 / 在查 / 已确认 / 已排除（后端原样给的中文，显示时用 tb 翻译） */
  status: string
}

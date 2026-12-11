// Package devwork 是“运维开发助手”（docs/design/27-运维开发助手.md）：让 Agent 协助开发运维基础设施（infra）。
//
// 负责人建一张“开发单”，写下这次的需求，从知识库里选已完成的生产资料当“范本”，
// Agent 按范本的结构和写法，一个“阶段”一个阶段地写出交付资料：
//
//	概要设计 → 详细设计 → 参数表 →（自动化代码：下一版）
//
// 每个阶段都是：Agent 起草 → 人审阅（直接改，或者对 Agent 说修改意见，Agent 出新版本）→ 负责人定稿。
// 前一个阶段定稿后才能起草下一个；已定稿的阶段可以重新打开修改，后面的阶段标“需要更新”，由人决定要不要重写。
// 全部定稿后合并进“开发资料”（layout.go、publish.go）：知识库里按类别放的一篇篇文档是项目的现状，
// 开发单只记这一次改动，合并时每个阶段的定稿成为对应类别文档的新版本（没有就新建），下次又能被检索引用、被选成范本。
//
// 几条原则（和 SimpleOps 其它部分一致）：
//   - 默认只读：起草时 Agent 只有只读工具（查主机、监控、知识库），用来核对环境的实际情况；
//     代码阶段将来也只生成、不执行、不推送。
//   - 来源可靠：参数表每个值都要有出处——查到的标来源编号 [E1]，需求里写明的标“需求”，
//     前面阶段定下的标“阶段N”，查不到的标“待确认”并留空，不许编（params.go 逐行检查）。
//   - 省 token：每次起草都是一个新的会话，只带需求、范本对应阶段、前面阶段的定稿，不带整段对话历史；
//     开发单可以设 token 上限，每次起草还受单次上限（DefaultLimits）。
//
// 本包的文件：
//
//	model.go     数据结构（表 dev_works / dev_stages / dev_artifacts）
//	service.go   开发单和阶段的增删改、定稿、重新打开
//	generate.go  起草和按意见修改：排进后台队列、在新会话里让 Agent 写、保存成新版本
//	prompt.go    给 Agent 的说明：各阶段要写的章节（含网络、Kubernetes、Terraform、Ansible）
//	params.go    参数表：从 Agent 的表格里读出每一行、检查出处、排版、导出
//	netcheck.go  网络参数的静态检查（CIDR 写法、网段重叠、子网是否在 VPC 内、对全网开放的端口）
//	constraints.go 组织约束：项目通用和每个环境的全局要求，起草时交给 Agent，检查时按它判断
//	consistency.go 跨阶段一致性：概要设计、详细设计、参数表互相比对，找矛盾和遗漏（不调模型）
//	checks.go    检查结果哪些存库、哪些打开时现算（网络、约束、一致性随约束和前面阶段变化）
//	layout.go    开发资料的类别结构（每个项目一份）、按类别列出现有文档、导出给 Git
//	publish.go   全部定稿后合并进开发资料（每篇出新版本，起草后被人改过的要先确认）
package devwork

import "time"

// 阶段类型（Stage.Kind）。
const (
	KindDoc    = "doc"    // 文档：概要设计、详细设计、测试方案、作业手顺书……（Markdown）
	KindParams = "params" // 参数表：分类、参数、值、出处、说明
	KindCode   = "code"   // 自动化代码：Terraform、Ansible、K8s 清单……（下一版提供，表上已留好位置）
)

// 阶段状态（Stage.Status）。
const (
	StagePending  = "pending"  // 未开始（还没有产物）
	StageDrafting = "drafting" // Agent 正在起草或按意见修改
	StageReview   = "review"   // 待审阅：有产物，等人改或定稿
	StageFinal    = "final"    // 已定稿：这一版锁定
)

// 开发单状态（Work.Status）。
const (
	WorkActive    = "active"    // 进行中
	WorkPublished = "published" // 已合并进开发资料（之后重新打开某个阶段，会回到进行中）
)

// 产物类型（Artifact.Kind）。
const (
	ArtifactDoc    = "doc"
	ArtifactParams = "params"
	ArtifactFiles  = "files" // 代码阶段：一组文件（下一版）
)

// 产物作者（Artifact.AuthorKind）。
const (
	AuthorAgent = "agent"
	AuthorHuman = "human"
)

// 起草方式（Stage.GenMode）。
const (
	GenDraft  = "draft"  // 起草（第一次，或者推倒重写）
	GenRevise = "revise" // 按修改意见改当前版本
)

// 技术范围（Work.Focus）。只用来决定给 Agent 的章节提示和参数分类，不限制别的内容。
const (
	FocusNetwork    = "network"    // 网络：VPC / 子网 / CIDR / 路由 / 安全组 / 防火墙 / 负载均衡 / DNS
	FocusKubernetes = "kubernetes" // Kubernetes：命名空间、工作负载、资源、Ingress / Gateway、存储、RBAC
	FocusTerraform  = "terraform"  // Terraform：provider、state 后端和锁、模块、变量
	FocusAnsible    = "ansible"    // Ansible：inventory 分组、role、变量层次、执行顺序
	FocusCloud      = "cloud"      // 云资源：账号 / 区域、计算、存储、托管数据库、IAM
	FocusMonitoring = "monitoring" // 监控告警：指标、告警规则、看板、日志
)

// FocusOptions 是页面上可以勾选的技术范围（顺序就是页面上的顺序）。
var FocusOptions = []FocusOption{
	{ID: FocusNetwork, Label: "网络"},
	{ID: FocusKubernetes, Label: "Kubernetes"},
	{ID: FocusTerraform, Label: "Terraform"},
	{ID: FocusAnsible, Label: "Ansible"},
	{ID: FocusCloud, Label: "云资源"},
	{ID: FocusMonitoring, Label: "监控告警"},
}

// FocusOption 是一个可勾选的技术范围。
type FocusOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Work 是一张开发单（表 dev_works）。
type Work struct {
	ID          uint     `gorm:"primaryKey" json:"id"`
	ProjectID   string   `json:"project_id"`
	Environment string   `json:"environment"`
	Name        string   `json:"name"`
	Requirement string   `json:"requirement"`
	Platform    string   `json:"platform"`
	Focus       []string `gorm:"serializer:json" json:"focus"`
	Owner       string   `json:"owner"`
	Status      string   `json:"status"`
	TokenLimit  int64    `json:"token_limit"`
	TokensUsed  int64    `json:"tokens_used"`
	// KBEnvironment 是发布到的知识库：环境 ID 是环境库，空字符串是项目通用库；没发布过为 nil。
	KBEnvironment *string    `gorm:"column:kb_environment" json:"kb_environment"`
	KBFolderID    *uint      `gorm:"column:kb_folder_id" json:"kb_folder_id"`
	PublishedAt   *time.Time `json:"published_at"`
	CreatedBy     string     `json:"created_by"`
	UpdatedBy     string     `json:"updated_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// TableName 指定表名。
func (Work) TableName() string { return "dev_works" }

// Stage 是开发单的一个阶段（表 dev_stages）。
type Stage struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	WorkID         uint   `json:"work_id"`
	Seq            int    `json:"seq"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	Status         string `json:"status"`
	Stale          bool   `json:"stale"`
	StaleReason    string `json:"stale_reason"`
	TemplateDocIDs []uint `gorm:"serializer:json" json:"template_doc_ids"`
	CurrentVersion int    `json:"current_version"`
	// 合并到哪一篇开发资料（layout.go）：Category 是类别的 id；TargetDocID 是已有的文档，
	// 为空表示定稿后新建一篇，标题是 TargetName（空时用开发单名称）。选了已有文档时 TargetName 记它的标题。
	// TargetBaseVersion 是起草时读到的那篇文档的版本号（合并时用来发现起草后又有人改过）。
	Category          string `json:"category"`
	TargetDocID       *uint  `json:"target_doc_id"`
	TargetName        string `json:"target_name"`
	TargetBaseVersion int    `json:"target_base_version"`
	// 正在进行的一次起草 / 修改
	GenMode           string     `json:"gen_mode"`
	GenInstruction    string     `json:"gen_instruction"`
	GenBy             string     `json:"gen_by"`
	GenStartedAt      *time.Time `json:"gen_started_at"`
	GenConversationID *uint      `json:"gen_conversation_id"`
	LastError         string     `json:"last_error"`
	FinalizedBy       string     `json:"finalized_by"`
	FinalizedAt       *time.Time `json:"finalized_at"`
	KBDocumentID      *uint      `gorm:"column:kb_document_id" json:"kb_document_id"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// TableName 指定表名。
func (Stage) TableName() string { return "dev_stages" }

// Artifact 是阶段产物的一个版本（表 dev_artifacts）。
type Artifact struct {
	ID      uint   `gorm:"primaryKey" json:"id"`
	StageID uint   `json:"stage_id"`
	WorkID  uint   `json:"work_id"`
	Version int    `json:"version"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
	// Params 是参数表的每一行（只有参数表有，存在 data 列）。
	Params []ParamRow `gorm:"column:data;serializer:json" json:"params,omitempty"`
	// Checks 是程序对这一版的检查结果：参数缺出处、引用了不存在的来源、网络参数有问题等。
	// 库里只存出处这类不会变的；网络、组织约束、跨阶段一致性在读出时现算后合进来（checks.go）。
	Checks         []Check   `gorm:"serializer:json" json:"checks"`
	AuthorKind     string    `json:"author_kind"`
	Author         string    `json:"author"`
	Note           string    `json:"note"`
	ConversationID *uint     `json:"conversation_id"`
	MessageID      *uint     `json:"message_id"`
	InputTokens    int64     `json:"input_tokens"`
	OutputTokens   int64     `json:"output_tokens"`
	CreatedAt      time.Time `json:"created_at"`
}

// TableName 指定表名。
func (Artifact) TableName() string { return "dev_artifacts" }

// 检查结果的级别（Check.Level）。
const (
	LevelError = "error" // 必须处理（例如 CIDR 写错了），否则定稿时会被拦下
	LevelWarn  = "warn"  // 建议处理（例如数据库端口对 0.0.0.0/0 开放）
	LevelInfo  = "info"  // 提示（例如还有几个参数待确认）
)

// Check 是程序对产物的一条检查结果。
type Check struct {
	Level   string `json:"level"`
	Code    string `json:"code"`          // 检查项的标识，例如 cidr_overlap、missing_source
	Row     int    `json:"row,omitempty"` // 参数表的第几行（从 1 起），0 表示不针对某一行
	Message string `json:"message"`
	// Group 是所在的组（checks.go）：读出时按 Code 填上，不存库
	Group string `json:"group,omitempty"`
}

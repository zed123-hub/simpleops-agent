// Package evidence 管理“证据”：Agent 每做一次查询，就留下一条带编号的证据。
//
// 这是“答复来源可靠”的核心：
//
//  1. 工具（查 Prometheus、执行只读命令、检索知识库）每执行一次，
//     就由 Recorder 生成一条证据，编号依次为 E1、E2、E3……
//  2. 工具把证据编号连同结果一起交给大模型，要求模型在答复里用 [E1] 这样的标记注明出处。
//  3. 本轮结束后，由程序（而不是大模型）根据 Recorder 里真实存在的证据生成“来源”列表，
//     附在答复底部。大模型没法编造一条不存在的来源。
//  4. 一条证据都没有时，来源显示“未知”；答复里引用了不存在的编号，也会被标出来。
package evidence

import "time"

// Kind 是证据的种类，也就是“数据从哪里来”。
type Kind string

const (
	KindInventory  Kind = "inventory"  // 资源登记文件
	KindPrometheus Kind = "prometheus" // Prometheus 指标查询
	KindLogs       Kind = "logs"       // 日志查询（Loki 等日志系统）
	KindCommand    Kind = "command"    // 在主机上执行的只读命令
	KindKnowledge  Kind = "knowledge"  // 知识库文档片段
	KindMCP        Kind = "mcp"        // 项目方提供的 MCP 工具
	KindAttachment Kind = "attachment" // 用户在聊天里上传的附件（用户提供的材料，不是实时状态）
	// KindProductDoc 是 SimpleOps 自己的官方文档（使用手册）。它说明产品怎么用，不是本环境的资料，
	// 和知识库（生产资料）严格分开：不算“查过知识库”，沿用时也单独成组。见 productdocs 包。
	KindProductDoc Kind = "product_doc"
	// KindVendorDoc 是联网从软件官方来源取的资料（发布说明、变更记录、漏洞库）。
	// 说明的是软件版本本身，不是本环境的事实；来源面板单独成组。见 vendordocs 包。
	KindVendorDoc Kind = "vendor_doc"
)

// kindText 是证据种类的中文说法。
var kindText = map[Kind]string{
	KindInventory: "资源登记", KindPrometheus: "Prometheus 指标", KindLogs: "日志", KindCommand: "主机只读命令", KindKnowledge: "知识库",
	KindMCP: "MCP 工具", KindAttachment: "聊天附件", KindProductDoc: "SimpleOps 官方文档", KindVendorDoc: "外部官方资料",
}

// KindText 返回证据种类的中文说法（通知里来源只写标题和种类）；不认识的原样返回。
func KindText(k Kind) string {
	if v := kindText[k]; v != "" {
		return v
	}
	return string(k)
}

// Status 是这次查询的结果状态。四种状态要分清，不能把“没查到”当成“正常”。
type Status string

const (
	StatusOK     Status = "ok"     // 查询成功，有数据
	StatusEmpty  Status = "empty"  // 查询成功，但没有数据
	StatusError  Status = "error"  // 查询失败（连不上、超时、语法错误等）
	StatusDenied Status = "denied" // 被只读安全规则拒绝，没有执行
)

// Evidence 是一条证据。字段都面向“人能核对”来设计。
type Evidence struct {
	// ID 是本轮内的编号，例如 "E1"。
	ID   string `json:"id"`
	Kind Kind   `json:"kind"`
	// Title 是一句话说明，例如 "Prometheus 查询：CPU 使用率"。
	Title string `json:"title"`
	// Target 是被查询资源的唯一标识，例如 "demo/dev/vm-01"。
	Target string `json:"target"`
	// Query 是实际执行的内容：PromQL、日志查询语句（LogQL 等）、命令或检索词。
	Query string `json:"query"`
	// QueriedAt 是实际执行查询的时间。
	QueriedAt time.Time `json:"queried_at"`
	// RangeStart / RangeEnd 是查询覆盖的数据时间段（只有时序查询才有）。
	RangeStart *time.Time `json:"range_start,omitempty"`
	RangeEnd   *time.Time `json:"range_end,omitempty"`
	Status     Status     `json:"status"`
	// Summary 是给人看的结果摘要（一两句话）。
	Summary string `json:"summary"`
	// Detail 是原始结果的节选（例如命令输出、文档片段），页面上可以展开核对。
	Detail string `json:"detail,omitempty"`
	// Error 是失败原因（Status 为 error 或 denied 时填写）。
	Error string `json:"error,omitempty"`
	// Environment / EnvironmentName 只在查的是同一项目别的环境时填（跨环境查询），页面上标出“来自 XX 环境”。
	// 查会话所在的环境时为空。
	Environment     string `json:"environment,omitempty"`
	EnvironmentName string `json:"environment_name,omitempty"`
	// Link 是可以点开核对的地址，例如带好时间段的 Grafana 链接。没有就留空。
	Link      string `json:"link,omitempty"`
	LinkLabel string `json:"link_label,omitempty"`
	// Knowledge 是知识库来源的定位信息（只有知识库证据才有）。
	Knowledge *KnowledgeRef `json:"knowledge,omitempty"`
	// Attachment 是聊天附件的定位信息（只有附件证据才有）。
	Attachment *AttachmentRef `json:"attachment,omitempty"`
	// ProductDoc 是官方文档的定位信息（只有官方文档证据才有）。
	ProductDoc *ProductDocRef `json:"product_doc,omitempty"`
	// Auto 为 true 表示这条证据是系统在模型回答前自动检索的。早先每轮自动检索知识库时产生过，
	// 现在不再产生，留着是为了正确显示那段时间的旧答复。
	Auto bool `json:"auto,omitempty"`
	// Reused 为 true 表示这条证据是前几轮查到、答复里引用过，带到本轮的（换成了本轮的编号，QueriedAt 还是当时的查询时间）。
	// 模型凭记忆回答时引用它，来源里标“沿用”；没引用时收起，也不算本轮查过数据。见 chat/carry.go。
	Reused bool `json:"reused,omitempty"`
}

// AttachmentRef 记下引用的是会话里哪个附件的第几行。点开来源时右侧预览这个附件并跳到这几行。
type AttachmentRef struct {
	ID        uint   `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"` // docparse 的 Kind
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	// Locator 是这几行所在的原件位置（PDF 的页、PPT 的幻灯片、Excel 的区域），纯文字为空。
	Locator string `json:"locator,omitempty"`
}

// ProductDocRef 记下引用的是官方文档的哪一页、哪一节、哪个版本、从哪里取的。
// 页面据此显示“SimpleOps 官方文档 · v1.0.0”徽章，点开时显示这一页并提供“在 GitHub 打开”。
type ProductDocRef struct {
	Page    string `json:"page"`              // 页名，例如 resources-mcp；目录是 index
	Section string `json:"section,omitempty"` // 只取了某一节时的小节标题
	Version string `json:"version"`           // 正式版本号，或“开发版”
	// Source 是 online（联网取的）或 local（安装包副本）；SourceLabel 是给人看的说明（GitHub、安装包副本……）。
	Source      string `json:"source"`
	SourceLabel string `json:"source_label"`
}

// KnowledgeRef 记下引用的是哪篇文档的第几版、第几段、第几行。
// 打开旧答复时，页面拿它和文档现在的版本比较，提示“文档已更新到第 N 版”或“文档已删除”，
// 并且能打开当时引用的那一版原文。
type KnowledgeRef struct {
	DocumentID uint `json:"document_id"`
	VersionNo  int  `json:"version_no"`
	ChunkSeq   int  `json:"chunk_seq"`
	StartLine  int  `json:"start_line"`
	EndLine    int  `json:"end_line"`
	// Locator 是原件里的位置（例如 page=3、slide=7、sheet="容量表" range="A2:E51"），
	// 点开来源时预览跳到这里；纯文字文档为空，按行号定位。见 docparse.Locator。
	Locator string `json:"locator,omitempty"`
	// Outdated 表示引用时这篇文档已经超过核实周期（“可能过期”）。
	Outdated bool `json:"outdated,omitempty"`
	// FileName 是原件的文件名（带扩展名），可能为空；Path 是引用时文档在知识库里的路径，
	// 以知识库为根（/运维手册/数据库/主库切换.docx），来源里显示出来。
	FileName string `json:"file_name,omitempty"`
	Path     string `json:"path,omitempty"`
	// Library 是引用时文档所在的库：“dev 环境库”或“通用库”（见 docs/design/19）。
	// 文档以后可能被换库，来源卡片优先显示它现在所在的库。
	Library string `json:"library,omitempty"`
	// Source 是来自哪个知识库：“SimpleOps 知识库”，或资源管理里勾成知识库的 MCP 接入名。
	Source string `json:"source,omitempty"`
	// ExternalID、URL 只有外部知识库（MCP）的命中才有：对方的文档编号和原文地址。
	// 外部知识库的命中 DocumentID 为 0，来源卡片不查引用状态、不在右侧预览，点开就是对方给的地址。
	ExternalID string `json:"external_id,omitempty"`
	URL        string `json:"url,omitempty"`
}

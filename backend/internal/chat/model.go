// Package chat 是“对话”业务：管理会话和消息，把一次提问交给 Agent，再把结果保存下来。
//
// 一次提问（一个“回答”，turns.go）的完整流程：
//
//  1. 确认会话存在、调用者有权使用（普通会话只有主人能用，见 actor.go）；
//  2. 占住这个会话（同一会话同时只答一个问题），保存用户的问题和提问人；
//  3. 在后台排队（全局同时回答的数量有上限，见 gate.go），轮到后开始；
//  4. 准备记忆：较早内容的摘要 + 最近的原话（memory.go），新建证据记录器和本轮专属工具，交给 Agent 运行；
//  5. 根据真实证据生成“来源”，和答复一起保存；推送 done 事件；
//  6. 会话变长时在后台把较早的消息并进摘要。
//
// 回答跑在服务端的后台 goroutine 里，和浏览器的连接无关：页面关掉、网络断开，回答照常进行，
// 回来时重新订阅就能看到完整过程（turns.go 的 Subscribe）。停止要显式调用接口。
package chat

import (
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// Conversation 是一个会话。会话创建时就绑定“项目 + 环境”，之后不能更换，
// 保证同一个会话里的所有提问都只查这个环境的资源。
type Conversation struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	ProjectID   string `gorm:"index;not null" json:"project_id"`
	Environment string `gorm:"index;not null" json:"environment"`
	Title       string `json:"title"`
	// OwnerID 是建会话的账号，普通会话只有它能看、能问。为空表示不属于任何账号
	// （安装令牌、本机开发建的会话，以及故障调查会话：故障归环境，全队共享）。
	OwnerID *uint `json:"owner_id"`
	// OwnerName 是建会话时的用户名（或“安装令牌”“本机开发”“系统”）。
	OwnerName *string `json:"owner_name"`
	// Kind 是会话的用途：chat（左侧会话列表里的普通对话）或 incident（故障的调查会话，在“故障”页面里打开）。
	Kind string `gorm:"index;not null;default:chat" json:"kind"`
	// FolderID 是会话所在的文件夹，为空表示“未归类”。
	FolderID *uint `gorm:"index" json:"folder_id"`
	// ModelID 是这个会话选的模型（llm 包里的模型配置编号），为空表示用默认模型。
	ModelID *uint `gorm:"index" json:"model_id"`
	// 长会话的记忆摘要（memory.go）：较早的消息并进摘要后，发给模型的是“摘要 + 最近的原话”。
	// MemoryUntil 是已经并进摘要的最后一条消息，MemoryFolded 是并进去了多少条。原消息不删。
	MemorySummary   string     `gorm:"not null;default:''" json:"-"`
	MemoryUntil     uint       `gorm:"not null;default:0" json:"-"`
	MemoryFolded    int        `gorm:"not null;default:0" json:"-"`
	MemoryUpdatedAt *time.Time `json:"-"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	// Answering 表示这个会话现在有进行中的回答（列表接口里填，不存数据库）。
	Answering bool `gorm:"-" json:"answering,omitempty"`
}

// 会话用途（Conversation.Kind）。
const (
	KindChat     = "chat"
	KindIncident = "incident"
	KindTask     = "task"    // 任务的一次运行：和故障调查会话一样归环境、全队共享
	KindDevWork  = "devwork" // 运维开发助手的一次起草（docs/design/27）：归环境、全队共享，在“开发”页面打开
)

// shared 判断会话是不是归环境、全队共享的（故障调查、任务运行、开发助手的起草），这类会话不属于任何账号，
// 不出现在左侧会话列表里，在“故障”“任务”“开发”页面打开。
func (c *Conversation) shared() bool {
	return c.Kind == KindIncident || c.Kind == KindTask || c.Kind == KindDevWork
}

// Folder 是会话文件夹（只有一层），属于某个项目环境和某个账号（和会话一样，只有主人能看）。
type Folder struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	ProjectID   string    `gorm:"index;not null" json:"project_id"`
	Environment string    `gorm:"index;not null" json:"environment"`
	Name        string    `gorm:"not null" json:"name"`
	OwnerID     *uint     `json:"owner_id"`
	OwnerName   *string   `json:"owner_name"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// 消息角色。
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
)

// Message 是会话里的一条消息。助手消息额外保存“来源”和“调用过的工具”，
// 以后回看时依然能看到当时查了什么、证据是什么。
type Message struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	ConversationID uint   `gorm:"index;not null" json:"conversation_id"`
	Role           string `gorm:"not null" json:"role"`
	Content        string `gorm:"type:text" json:"content"`
	// 用户消息：谁问的（用户名；自动调查记为“自动调查”）。故障调查会话全队共享，页面上显示提问人。
	AskedBy   string `json:"asked_by,omitempty"`
	AskedByID *uint  `json:"asked_by_id,omitempty"`
	// Sources 和 Steps 以 JSON 形式存在一列里，读写时 Gorm 自动转换。
	Sources *evidence.SourceReport `gorm:"serializer:json;type:text" json:"sources,omitempty"`
	Steps   []agent.Step           `gorm:"serializer:json;type:text" json:"steps,omitempty"`
	// Activities 是助手消息正文里的小字提示（记忆压缩、记住了一条、子 Agent 派活……），回答过程中按 ID 合并，答完存下来。
	Activities []event.Activity `gorm:"serializer:json;type:jsonb" json:"activities,omitempty"`
	// Error 记录本轮失败的原因（例如模型服务不可用），页面上如实显示。
	Error string `json:"error,omitempty"`
	// Stopped 表示本轮被中途打断：有人点了“停止”，或者服务重启。不算出错。
	Stopped bool `json:"stopped,omitempty"`
	// 助手消息：这一轮用的模型和消耗的 token（模型没报告用量时为 0）。
	ModelID      *uint  `json:"model_id,omitempty"`
	ModelName    string `json:"model_name,omitempty"`
	InputTokens  int    `json:"input_tokens,omitempty"`
	OutputTokens int    `json:"output_tokens,omitempty"`
	// ThinkingMS 是这一轮模型一共思考了多久（毫秒），页面在答复上方显示“思考了 N 秒”；没有思考过程时为 0。
	ThinkingMS int64 `gorm:"column:thinking_ms;not null;default:0" json:"thinking_ms,omitempty"`
	// Interjection 表示这条用户消息是回答途中又说的一句（补充、改口、回答询问卡片），夹在问题和答复之间（collab.go）。
	Interjection bool `gorm:"not null;default:false" json:"interjection,omitempty"`
	// ToAgent 是用户点进一个子 Agent 直接对它说的话：对谁说的（“m42/A1 查 db01”），页面上显示“→ 查 db01”。
	ToAgent string `gorm:"not null;default:''" json:"to_agent,omitempty"`
	// Resumable 表示这条阶段性答复存了进度（到上限停下的），页面上显示“接着查”。
	Resumable bool      `gorm:"not null;default:false" json:"resumable,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Attachments 是用户消息带的附件（不含正文），列消息时从 chat_attachments 读出来。
	Attachments []Attachment `gorm:"-" json:"attachments,omitempty"`
	// SeenBy 是答完那一刻谁的页面正看着这一轮（用户名），不存库：没在看的人要不要提醒，由它决定（unseen.go）。
	SeenBy []string `gorm:"-" json:"-"`
}

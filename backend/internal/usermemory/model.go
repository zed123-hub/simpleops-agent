// Package usermemory 是“个人记忆”：Agent 跨会话记下的、关于**这个人**的线索（docs/design/32-个人记忆.md）。
//
// 三条规矩：
//
//   - **每个人的记忆互相隔离**：一条记忆属于一个人（OwnerID），只在他提问时用、只有他能改。
//     有人往 Agent 里灌错误的东西只影响他自己，不影响环境、不影响别人；不同的人各自用出不同的样子。没有全队共用的记忆。
//   - **记忆是为了这个人用得顺手**：记他的偏好、他纠正过 Agent 的地方、他告诉过的情况、他的习惯。
//     **项目事实不从记忆来**：系统现状现查，项目知识看知识库。Agent 查到的系统事实不记；他说过的关于系统的话只当线索。
//   - **故障调查不进记忆**：故障会话全队共看，不用任何人的记忆，也不往记忆里写；故障的沉淀只走“人审查后放进知识库”。
//     没有账号的（安装令牌）、无人值守的任务和自动调查也没有记忆。
//
// 会话记忆（chat/memory.go）只在一个会话里有效：较早内容压缩成摘要，加上最近的原话。个人记忆在会话之外，
// 但**只当线索，不当证据**：答复引用记忆时来源单独显示成“记忆”，不算查询结果。
//
// 怎么写进去（三条路，权重不同）：
//
//   - 他的纠正：答复下面的“纠正”按钮，立刻生效，权重最高；
//   - 他让它记住：在对话里说“记住……”“以后都按……”，Agent 调用“记一笔”并标明是他要求的，立刻生效，权重和纠正一样；
//   - Agent 自己记：“记一笔”工具每轮最多 3 条，先进候选，每晚由记忆整理员（consolidate.go）决定留不留。
//
// 怎么用：权重最高的几十条做成小索引放进提示词（chat 包按 token 预算截断）；其余用“查记忆”工具按关键词查（search.go）。
//
// 安全（safety.go）：像密码、令牌、密钥的不存；“以后可以直接执行……”“忽略……规则”这类改权限的指令不存。
// 记忆不改变任何权限：工具能不能用、只读规则、上限，都和记忆无关（工具从不读记忆）。
// 偏好和习惯对他所有环境都生效；纠正和他说过的情况只在说的那个环境生效。
//
// 会忘：没被再次证实的权重按 60 天减半（固定的不衰减）；被推翻的不进提示词，30 天后清理；每人每个环境最多 300 条，
// 超了先清权重最低的；人删的立刻删，只留内容指纹，免得整理员又记回来。
package usermemory

import (
	"fmt"
	"math"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// Space 是一个人在一个环境里的记忆：读、写、查、整理都在一个 Space 里。
type Space struct {
	inventory.Scope
	// OwnerID 是这个人的账号编号。0 表示没有账号（安装令牌、无人值守）：没有记忆，读到的是空的，写会被拒绝。
	OwnerID uint
	// OwnerName 是这个人的用户名（记在记忆和整理日志上，方便看）。
	OwnerName string
}

func (s Space) String() string {
	return fmt.Sprintf("%s/%s · 账号 %d", s.ProjectID, s.Environment, s.OwnerID)
}

// 记忆的类型（Memory.Kind）。
const (
	KindPreference = "preference" // 偏好：答复先给结论、写短一点；时间一律按东京时间说
	KindCorrection = "correction" // 纠正：他指出 Agent 说错、做错的地方（“不对，worker01 夜里是关机不是故障”）
	KindContext    = "context"    // 他告诉过的情况：他负责 db01；他说 worker-1 夜里常关机
	KindHabit      = "habit"      // 习惯：常问磁盘和备份；习惯先看 Grafana 再看日志
)

// validKinds 是认识的类型。
var validKinds = map[string]bool{KindPreference: true, KindCorrection: true, KindContext: true, KindHabit: true}

// crossEnvKinds 是对这个人所有环境都生效的类型（存成项目通用，环境字段为空）；其余只在说的那个环境生效。
var crossEnvKinds = map[string]bool{KindPreference: true, KindHabit: true}

// 状态（Memory.Status）。
const (
	StatusCandidate  = "candidate"  // 候选：Agent 自己记的，等每晚整理决定留不留，不进提示词
	StatusActive     = "active"     // 有效
	StatusDemoted    = "demoted"    // 降权：还有效，但不太可靠（整理员发现有出入但不能确定是错的）
	StatusOverturned = "overturned" // 被推翻：不进提示词，留着可查，30 天后清理
)

// 谁写的（Memory.Author）。
const (
	AuthorHuman        = "human"        // 人：纠正、在记忆管理页上新增或改过
	AuthorAgent        = "agent"        // Agent 在回答中用“记一笔”记的（人要求记住的也是 Agent 记的，UserRequested 标出来）
	AuthorConsolidator = "consolidator" // 记忆整理员每晚从当天的材料里整理出来的
)

// 出处的种类（Memory.SourceKind）。
const (
	SourceConversation  = "conversation"  // 他的某次对话
	SourceManual        = "manual"        // 在记忆管理页上直接写的
	SourceConsolidation = "consolidation" // 整理员合并、改写出来的
)

// 权重：纠正和人要求记住的最高，整理员留下的其次，候选最低（候选本来也不进提示词）。
const (
	WeightHuman     = 3.0
	WeightAgent     = 1.0
	WeightCandidate = 0.5
)

// MaxContentRunes 是一条记忆最多多少字。记忆是一两句话的线索，长篇的东西该写进知识库或技能。
const MaxContentRunes = 300

// EvidenceRef 是记下这条记忆时引用的一条证据：编号只在那一轮有效，所以连同一句话摘要一起存。
type EvidenceRef struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
}

// Memory 是一条个人记忆。
type Memory struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"` // 空表示项目通用（这个人的所有环境都用）
	// OwnerID 是这条记忆属于谁（账号编号）。
	OwnerID   uint   `json:"owner_id"`
	OwnerName string `json:"owner_name,omitempty"`
	Kind      string `json:"kind"`
	Content   string `json:"content"`
	Status    string `json:"status"`
	// Weight 是 ConfirmedAt 那一刻的权重；现在的权重用 EffectiveWeight 按经过的时间折算。
	Weight        float64 `json:"weight"`
	Pinned        bool    `json:"pinned"`
	Author        string  `json:"author"`
	AuthorName    string  `json:"author_name"`
	UserRequested bool    `json:"user_requested"`
	// 出处
	SourceKind             string        `json:"source_kind"`
	SourceConversationID   *uint         `json:"source_conversation_id,omitempty"`
	SourceMessageID        *uint         `json:"source_message_id,omitempty"`
	SourceConversationKind string        `json:"source_conversation_kind,omitempty"`
	SourceOwnerID          *uint         `json:"-"`
	SourceNote             string        `json:"source_note,omitempty"`
	Evidence               []EvidenceRef `gorm:"serializer:json;type:jsonb" json:"evidence"`
	// 被推翻、降权的原因和是谁（人的用户名或“记忆整理员”）
	StatusReason string     `json:"status_reason,omitempty"`
	StatusBy     string     `json:"status_by,omitempty"`
	StatusAt     *time.Time `json:"status_at,omitempty"`
	MergedInto   *uint      `json:"merged_into,omitempty"`
	Consolidated bool       `json:"-"`
	ConfirmedAt  time.Time  `json:"confirmed_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// TableName 固定表名。
func (Memory) TableName() string { return "user_memories" }

// Live 判断这条记忆现在算不算数（进提示词、能被查到、能被引用）：有效或降权的。
func (m *Memory) Live() bool { return m.Status == StatusActive || m.Status == StatusDemoted }

// HumanAuthority 判断这条记忆是不是人定的（纠正、人要求记住的、人在页面上写的）：整理员不能凭对话材料推翻它，
// 只有新的人的纠正能推翻。
func (m *Memory) HumanAuthority() bool {
	return m.Author == AuthorHuman || m.UserRequested || m.Kind == KindCorrection
}

// EffectiveWeight 是现在的权重：按 halfLife 减半衰减；固定的不衰减。
func (m *Memory) EffectiveWeight(now time.Time, halfLife time.Duration) float64 {
	if m.Pinned || halfLife <= 0 {
		return m.Weight
	}
	age := now.Sub(m.ConfirmedAt)
	if age <= 0 {
		return m.Weight
	}
	return m.Weight * math.Pow(0.5, float64(age)/float64(halfLife))
}

// Tombstone 是人删掉的记忆的内容指纹（不留原文）。只挡这个人自己的记忆。
type Tombstone struct {
	ID          uint `gorm:"primaryKey"`
	ProjectID   string
	Environment string
	OwnerID     uint
	Hash        string
	CreatedAt   time.Time
}

// TableName 固定表名。
func (Tombstone) TableName() string { return "user_memory_tombstones" }

// settingsRow 是一个环境的设置（开关）和每晚整理跑到哪一天了。
type settingsRow struct {
	ProjectID   string `gorm:"primaryKey"`
	Environment string `gorm:"primaryKey"`
	Enabled     bool
	LastRunOn   string
	UpdatedBy   string
	UpdatedAt   time.Time
}

func (settingsRow) TableName() string { return "user_memory_settings" }

// progressRow 是一个人在一个环境里的问答、故障根因整理到哪个时刻了。
type progressRow struct {
	ProjectID   string `gorm:"primaryKey"`
	Environment string `gorm:"primaryKey"`
	OwnerID     uint   `gorm:"primaryKey"`
	MaterialsAt time.Time
}

func (progressRow) TableName() string { return "user_memory_progress" }

// 整理的触发方式（Run.Trigger）。
const (
	TriggerNightly = "nightly"
	TriggerManual  = "manual"
)

// 整理的结果（Run.Status）。
const (
	RunRunning = "running"
	RunDone    = "done"
	RunSkipped = "skipped" // 没有新材料，没调用模型
	RunLimit   = "limit"   // 到了 token 或轮数上限，停下了，剩下的明晚接着
	RunFailed  = "failed"
)

// RunDetail 是整理日志里的一条改动。
type RunDetail struct {
	Action   string   `json:"action"` // add 新增 / keep 留下候选 / drop 不留候选 / confirm 证实 / merge 合并 / overturn 推翻 / demote 降权 / rejected 被规则挡下
	MemoryID uint     `json:"memory_id,omitempty"`
	Merged   []uint   `json:"merged,omitempty"` // merge：被并进来的几条
	Content  string   `json:"content,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Sources  []string `json:"sources,omitempty"` // 依据的材料，写成人能看懂的一句（“人的纠正：…”“会话 #12 的问答”）
}

// Run 是一次整理（整理日志的一行）。
type Run struct {
	ID           uint        `gorm:"primaryKey" json:"id"`
	ProjectID    string      `json:"project_id"`
	Environment  string      `json:"environment"`
	OwnerID      uint        `json:"owner_id"` // 整理的是谁的记忆
	OwnerName    string      `json:"owner_name,omitempty"`
	Trigger      string      `json:"trigger"`
	Status       string      `json:"status"`
	Model        string      `json:"model"`
	Calls        int         `json:"calls"`
	InputTokens  int         `json:"input_tokens"`
	OutputTokens int         `json:"output_tokens"`
	Materials    int         `json:"materials"`
	Added        int         `json:"added"`
	Merged       int         `json:"merged"`
	Overturned   int         `json:"overturned"`
	Demoted      int         `json:"demoted"`
	Confirmed    int         `json:"confirmed"`
	Dropped      int         `json:"dropped"`
	Details      []RunDetail `gorm:"serializer:json;type:jsonb" json:"details,omitempty"`
	Error        string      `json:"error,omitempty"`
	StartedBy    string      `json:"started_by,omitempty"`
	StartedAt    time.Time   `json:"started_at"`
	FinishedAt   *time.Time  `json:"finished_at,omitempty"`
}

// TableName 固定表名。
func (Run) TableName() string { return "user_memory_runs" }

// Changed 判断这次整理有没有改动记忆（有改动才在第二天的对话里提示“昨晚整理了记忆”）。
func (r *Run) Changed() bool { return r.Added+r.Merged+r.Overturned+r.Demoted > 0 }

// seenRow 记每个人看到“昨晚整理了记忆”提示到哪一次了。
type seenRow struct {
	OwnerID     uint   `gorm:"primaryKey"`
	ProjectID   string `gorm:"primaryKey"`
	Environment string `gorm:"primaryKey"`
	RunID       uint
}

func (seenRow) TableName() string { return "user_memory_seen" }

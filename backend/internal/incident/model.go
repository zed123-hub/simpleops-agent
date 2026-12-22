// Package incident 是“故障”：把告警变成一条条故障记录，自动调查，通知负责人，最后由人确认原因后关闭。
//
// 一条故障的一生：
//
//	告警（firing）到达 ──▶ 新建故障（未解决） ──▶ 自动调查（没人看着，有轮数和 token 上限）
//	                                            └─▶ 把调查结论发给项目负责人（邮件，以后加飞书）
//	同一告警再次到达 ──▶ 记在同一条故障上（次数 +1），不重复调查
//	同一对象的别的告警 ──▶ 10 分钟内归到同一条故障（关联告警），一起调查、只发一封结论（见 group.go）
//	告警系统报告恢复 ──▶ 故障上标“告警已恢复”，但仍是“未解决”
//	人在页面上点“解决”并填写原因 ──▶ 故障进入历史记录
//	维护静默期间的告警 ──▶ 建故障只记录，不调查、不通知、不触发任务（见 silence.go）
//
// 自动调查由每个环境的内置任务“新故障自动调查”控制开关、上限和每天次数，每次调查在任务页记一条运行；
// 新故障、恢复后又发生、已解决还会触发条件符合的事件任务（见 tasks.go）。
//
// 为什么告警恢复了也不自动关闭：告警恢复只说明指标回到了阈值以内，
// 真正的原因（例如“定时任务把 CPU 打满”）需要人确认并写下来，以后遇到同样的事可以参考。
package incident

import (
	"time"
)

// 故障状态。
const (
	StatusOpen     = "open"     // 未解决：在“进行中”列表
	StatusResolved = "resolved" // 已解决：在“历史记录”列表
)

// 调查状态。
const (
	InvestigationPending = "pending" // 排队等调查
	InvestigationRunning = "running" // 正在调查
	InvestigationDone    = "done"    // 调查完成
	InvestigationFailed  = "failed"  // 调查出错
	InvestigationSkipped = "skipped" // 没有自动调查：告警来源设置了不自动调查、内置任务暂停、到了每天上限、维护静默
)

// Incident 是一条故障记录。
type Incident struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	ProjectID   string `gorm:"index;not null" json:"project_id"`
	Environment string `gorm:"index;not null" json:"environment"`

	// —— 来自告警 ——
	SourceID    string            `json:"source_id"`   // 告警来源 ID（资源登记里的 alert_sources[].id）
	SourceType  string            `json:"source_type"` // alertmanager / grafana / generic
	Fingerprint string            `gorm:"index" json:"fingerprint"`
	AlertName   string            `json:"alert_name"`
	Title       string            `json:"title"` // 列表里显示的标题：告警的一句话说明，没有就用告警名
	Severity    string            `gorm:"index" json:"severity"`
	Target      string            `json:"target"`
	Description string            `json:"description"`
	Labels      map[string]string `gorm:"serializer:json;type:text" json:"labels,omitempty"`
	Annotations map[string]string `gorm:"serializer:json;type:text" json:"annotations,omitempty"`
	AlertURL    string            `json:"alert_url,omitempty"`
	// AlertStatus 是告警系统那边的状态：firing（还在发生）或 resolved（指标已恢复）。
	AlertStatus     string     `json:"alert_status"`
	FirstSeenAt     time.Time  `gorm:"index" json:"first_seen_at"`
	LastSeenAt      time.Time  `gorm:"index" json:"last_seen_at"`
	AlertResolvedAt *time.Time `json:"alert_resolved_at,omitempty"`
	// FiredCount 是收到“正在发生”通知的次数（多条关联告警时是合计）。
	FiredCount int `json:"fired_count"`
	// AlertCount 是这条故障下有几条关联告警（告警归并）。上面的告警字段是其中最严重的那条。
	AlertCount int `gorm:"default:1" json:"alert_count"`
	// MergedInto 不为空表示这条故障被人工合并到了另一条故障（合并后进历史记录，告警挪到那条故障下）。
	MergedInto *uint `json:"merged_into,omitempty"`
	// SilenceID 不为空表示这条故障是维护静默期间建的：只记录，不调查、不通知、不触发任务。
	SilenceID *uint `json:"silence_id,omitempty"`
	// LastRefireAt 是上次算作“恢复后又发生”的时间（自动重新调查和事件任务按它限频）。
	LastRefireAt *time.Time `json:"-"`

	// —— 调查 ——
	Status         string `gorm:"index;not null" json:"status"` // open / resolved
	Investigation  string `json:"investigation"`                // pending / running / done / failed / skipped
	ConversationID uint   `json:"conversation_id"`              // 调查会话，点开故障看到的就是它
	// Summary 是自动调查的结论（Agent 答复的全文），也是通知邮件的正文。
	Summary string `gorm:"type:text" json:"summary"`
	// InvestigationError 是调查失败的原因。
	InvestigationError string `json:"investigation_error,omitempty"`

	// —— 通知 ——
	NotifiedAt  *time.Time `json:"notified_at,omitempty"`
	NotifyError string     `json:"notify_error,omitempty"`

	// —— 人工确认 ——
	RootCause  string     `gorm:"type:text" json:"root_cause"` // 点“解决”时必须填写的故障原因
	ResolvedBy string     `json:"resolved_by,omitempty"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	// KBDocumentID 是解决后生成的知识库复盘草稿（为空表示还没生成）。
	KBDocumentID *uint `gorm:"column:kb_document_id" json:"kb_document_id,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// 事件种类（Event.Kind）。
const (
	EventCreated              = "created"               // 收到告警，新建故障
	EventFiredAgain           = "fired_again"           // 恢复后又发生了
	EventAlertResolved        = "alert_resolved"        // 告警系统报告指标恢复
	EventInvestigationStarted = "investigation_started" // 开始自动调查
	EventInvestigationDone    = "investigation_done"    // 调查完成
	EventInvestigationFailed  = "investigation_failed"  // 调查出错
	EventNotified             = "notified"              // 已通知负责人
	EventNotifyFailed         = "notify_failed"         // 通知失败
	EventNotifySkipped        = "notify_skipped"        // 按规则不发（手动调查完成、规则里没勾“手动调查完成”）
	EventResolved             = "resolved"              // 人工确认原因，故障解决
	EventDraftCreated         = "draft_created"         // 生成了知识库复盘草稿
	EventDraftFailed          = "draft_failed"          // 生成知识库草稿失败
	EventAlertMerged          = "alert_merged"          // 同一对象的别的告警归并进来
	EventEscalated            = "escalated"             // 级别升高了，会（再）调查
	EventEscalatedOnly        = "escalated_only"        // 级别升高了，但设置为不自动调查，只通知
	EventAlertRecovered       = "alert_recovered"       // 多条关联告警中的一条恢复了（其余还在报）
	EventSplit                = "split"                 // 有人把一条关联告警拆成了新故障
	EventMerged               = "merged"                // 有人把几条故障合并成一条
	EventInvestigationSkipped = "investigation_skipped" // 没有自动调查（告警来源设置了不自动调查、内置任务暂停、到了每天上限）
	EventSilenced             = "silenced"              // 维护静默期间收到的告警，只记录
	EventTasksTriggered       = "tasks_triggered"       // 触发了事件任务
)

// Event 是故障时间线上的一件事，页面上按时间顺序显示。
type Event struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	IncidentID uint      `gorm:"index;not null" json:"incident_id"`
	Kind       string    `json:"kind"`
	Message    string    `gorm:"type:text" json:"message"`
	CreatedAt  time.Time `json:"created_at"`
}

// TableName 指定表名（表结构见 storage/migrations/0001_init.sql）。
func (Event) TableName() string { return "incident_events" }

// RelatedAlert 是故障下的一条关联告警（告警归并）。一条故障至少有一条（建故障的那条）。
//
// 同一来源、同一指纹的告警在未解决的故障里只能有一条（唯一索引 incident_alerts_open，Active 为 true 的行），
// 反复推送只加次数；故障解决后 Active 变成 false，同一告警再来会建新故障。
type RelatedAlert struct {
	ID          uint              `gorm:"primaryKey" json:"id"`
	IncidentID  uint              `gorm:"index;not null" json:"incident_id"`
	ProjectID   string            `json:"-"`
	Environment string            `json:"-"`
	SourceID    string            `json:"source_id"`
	SourceType  string            `json:"source_type"`
	Fingerprint string            `json:"fingerprint"`
	AlertName   string            `json:"alert_name"`
	Title       string            `json:"title"`
	Severity    string            `json:"severity"`
	Target      string            `json:"target"`
	Description string            `json:"description,omitempty"`
	Labels      map[string]string `gorm:"serializer:json;type:text" json:"labels,omitempty"`
	Annotations map[string]string `gorm:"serializer:json;type:text" json:"annotations,omitempty"`
	AlertURL    string            `json:"alert_url,omitempty"`
	// GroupKey 是告警系统的分组键（Alertmanager groupKey），归并时相同也算同一对象。
	GroupKey        string     `json:"group_key,omitempty"`
	AlertStatus     string     `json:"alert_status"`
	FirstSeenAt     time.Time  `json:"first_seen_at"`
	LastSeenAt      time.Time  `json:"last_seen_at"`
	AlertResolvedAt *time.Time `json:"alert_resolved_at,omitempty"`
	FiredCount      int        `json:"fired_count"`
	// MatchedBy 说明这条告警是怎么归进来的，例如“同一机器 10.0.0.5”。建故障的那条为空。
	MatchedBy string `json:"matched_by,omitempty"`
	// Active 表示所在的故障还没解决（唯一索引只管 Active 的行）。
	Active    bool      `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName 指定表名（表结构见 storage/migrations/0016_incident_alerts.sql）。
func (RelatedAlert) TableName() string { return "incident_alerts" }

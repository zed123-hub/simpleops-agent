// Package task 是“任务”（docs/design/23-任务.md）：让 Agent 在某个时机、在某个环境里用只读工具查一件事，
// 把结论存下来，需要时发到任务自己勾选的通知方式（docs/design/30-任务通知与网页提醒.md）。
//
// 一个任务由四部分组成：什么时候做（触发）、做什么（说明 + 可选技能 + 结果格式）、
// 做的时候能用多少（轮数、token、时长三项上限）、结果给谁（运行记录 + 什么时候通知 + 发到哪些通知方式）。
// 触发有三种：定时、一次性，事件触发（新故障、故障恢复后又发生、故障已解决、
// 别的任务跑完、外部 job 推送结果，见 event.go）。每个环境还有一个内置任务“新故障自动调查”（见 builtin.go）。
//
// 任务全部按无人值守处理：只给只读工具（和对话、故障调查同一套），必须有上限，
// 定时任务先试跑一次、人看过结果再启用，每个任务每天自动运行有次数上限。
package task

import (
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 触发方式（Task.TriggerKind）。
const (
	TriggerSchedule = "schedule" // 定时
	TriggerOnce     = "once"     // 一次性：立即，或者指定一个时间
	TriggerEvent    = "event"    // 事件触发（见 event.go）
)

// 任务状态（Task.Status）。
const (
	StatusTrial   = "trial"   // 待试跑：定时 / 事件任务新建、或者改了要做的事 / 上限 / 事件条件之后，试跑过、人看过结果才能启用
	StatusEnabled = "enabled" // 已启用：按时机自动运行（一次性任务：等着到点运行）
	StatusPaused  = "paused"  // 已暂停
	StatusDone    = "done"    // 已完成：一次性任务跑完了
)

// 通知开关（Task.NotifyMode）。
const (
	NotifyNone     = "none"     // 不通知，在页面上看
	NotifyAlways   = "always"   // 每次都通知
	NotifyAbnormal = "abnormal" // 只在异常、无法判断、失败、到达上限时通知
)

// Task 是一个任务（表 tasks）。
type Task struct {
	ID           uint       `gorm:"primaryKey" json:"id"`
	ProjectID    string     `json:"project_id"`
	Environment  string     `json:"environment"`
	Name         string     `json:"name"`
	Instructions string     `json:"instructions"`
	ResultFormat string     `json:"result_format"`
	SkillIDs     []uint     `gorm:"serializer:json" json:"skill_ids"`
	TriggerKind  string     `json:"trigger_kind"`
	Schedule     *Schedule  `gorm:"serializer:json" json:"schedule,omitempty"`
	RunAt        *time.Time `json:"run_at,omitempty"`
	// EventSpec 是事件触发的条件，只有事件任务有。
	EventSpec      *EventSpec `gorm:"serializer:json" json:"event_spec,omitempty"`
	MaxIterations  int        `json:"max_iterations"`
	MaxTokens      int        `json:"max_tokens"`
	TimeoutMinutes int        `json:"timeout_minutes"`
	// CrossEnv 为 true 表示允许查同一项目别的环境（环境比对、漂移检查用）。没人看着的回答默认只查自己的环境。
	CrossEnv bool `json:"cross_env"`
	// AllowedTools 只能在只读工具里再收紧（这一版只存，执行时还不收紧）。
	AllowedTools []string `gorm:"serializer:json" json:"allowed_tools,omitempty"`
	// NotifyMode 是什么时候通知（每次 / 只在异常时 / 不通知），NotifyTargets 是发到哪里：
	// 任务自己勾选的通知方式（“设定 › 通知”里配好的渠道，网页提醒是内置的一个），没勾就不发。
	// 内置任务“新故障自动调查”不用 NotifyTargets，它的通知就是故障通知（按环境的通知规则发）。
	NotifyMode    string          `json:"notify_mode"`
	NotifyTargets []notify.Target `gorm:"serializer:json" json:"notify_targets"`
	DailyLimit    int             `json:"daily_limit"`
	Status        string          `json:"status"`
	Builtin       string          `json:"builtin,omitempty"` // 内置任务的标识（BuiltinInvestigation），空表示普通任务
	Owner         string          `json:"owner"`
	NextRunAt     *time.Time      `json:"next_run_at,omitempty"`
	LastRunID     *uint           `json:"last_run_id,omitempty"`
	TrialRunID    *uint           `json:"trial_run_id,omitempty"`
	CreatedBy     string          `json:"created_by"`
	UpdatedBy     string          `json:"updated_by"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// 运行的触发原因（Run.Trigger）。
const (
	RunSchedule = "schedule" // 定时到点
	RunCatchup  = "catchup"  // 补跑：服务停机错过了，开机后只补跑最近一次
	RunOnce     = "once"     // 一次性任务
	RunManual   = "manual"   // 有人点了“立即运行一次”
	RunTrial    = "trial"    // 试跑（不发通知）
	RunEvent    = "event"    // 事件触发
)

// 运行状态（Run.Status）。
const (
	RunQueued  = "queued"
	RunRunning = "running"
	RunDone    = "done"    // 正常跑完
	RunLimit   = "limit"   // 到达轮数 / token / 时长上限，给的是阶段性结论
	RunFailed  = "failed"  // 出错
	RunSkipped = "skipped" // 没执行（例如到达每日次数上限）
)

// 结论判断（Run.Verdict），来自结论的第一行【正常】【异常】【无法判断】。
const (
	VerdictNormal   = "normal"
	VerdictAbnormal = "abnormal"
	VerdictUnknown  = "unknown"
)

// SkillUsed 是一次运行用到的一个技能（预留给“调查经验沉淀”比较用）。
type SkillUsed struct {
	SkillID  uint   `json:"skill_id"`
	Name     string `json:"name"`
	Version  int    `json:"version,omitempty"`
	How      string `json:"how"`                 // specified 任务指定 / matched 按签名匹配（以后）/ auto 模型自己加载
	FellBack bool   `json:"fell_back,omitempty"` // 匹配的技能没查出结果、退回通用调查（以后）
}

// Run 是任务的一次运行（表 task_runs）。
type Run struct {
	ID              uint       `gorm:"primaryKey" json:"id"`
	TaskID          uint       `json:"task_id"`
	ProjectID       string     `json:"project_id"`
	Environment     string     `json:"environment"`
	Trigger         string     `json:"trigger"`
	TriggerDetail   string     `json:"trigger_detail"`
	ScheduledFor    *time.Time `json:"scheduled_for,omitempty"`
	RequestedBy     string     `json:"requested_by"`
	Status          string     `json:"status"`
	Verdict         string     `json:"verdict"`
	Instructions    string     `json:"instructions"`
	ConversationID  *uint      `json:"conversation_id,omitempty"`
	AnswerMessageID *uint      `json:"answer_message_id,omitempty"`
	Summary         string     `json:"summary"`
	Error           string     `json:"error"`
	NotifiedAt      *time.Time `json:"notified_at,omitempty"`
	NotifyResult    string     `json:"notify_result"`
	// 事件触发的运行：哪个事件、事件当时的内容（试跑时可能是样例）、“任务跑完”连着触发了几层。
	EventKind  string `json:"event_kind,omitempty"`
	EventRef   string `json:"event_ref,omitempty"`
	EventData  *Event `gorm:"serializer:json" json:"event_data,omitempty"`
	ChainDepth int    `json:"chain_depth,omitempty"`
	// 以下是统计（“调查经验沉淀”预留：同类问题越查越快、越查越省要靠它们比较）。
	Signature       string      `json:"signature"`
	ModelName       string      `json:"model_name"`
	Iterations      int         `json:"iterations"`
	InputTokens     int         `json:"input_tokens"`
	OutputTokens    int         `json:"output_tokens"`
	DurationMS      int64       `gorm:"column:duration_ms" json:"duration_ms"`
	ToolCalls       int         `json:"tool_calls"`
	WastedToolCalls int         `json:"wasted_tool_calls"`
	TimeToRootCause *int64      `json:"time_to_root_cause,omitempty"`
	SkillsUsed      []SkillUsed `gorm:"serializer:json" json:"skills_used"`
	HumanVerdict    *string     `json:"human_verdict,omitempty"`
	CreatedAt       time.Time   `json:"created_at"`
	StartedAt       *time.Time  `json:"started_at,omitempty"`
	FinishedAt      *time.Time  `json:"finished_at,omitempty"`
}

// TableName 指定表名。
func (Run) TableName() string { return "task_runs" }

// finished 判断运行是不是已经结束了（成功、到上限、失败、没执行）。
func (r *Run) finished() bool {
	return r.Status == RunDone || r.Status == RunLimit || r.Status == RunFailed || r.Status == RunSkipped
}

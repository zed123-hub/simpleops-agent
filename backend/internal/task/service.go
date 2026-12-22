package task

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
)

// 本文件是任务的增删改、启停、试跑和立即运行。执行一次运行见 run.go，定时调度见 scheduler.go，
// 事件触发见 event.go，外部 job 推送入口见 hooks.go，内置任务“新故障自动调查”见 builtin.go。

// 错误。
var (
	ErrNotFound = errors.New("任务不存在")
	ErrInvalid  = errors.New("任务设置不合法")
	ErrBusy     = errors.New("这个任务正在运行（或排队），等它跑完再操作")
	ErrState    = errors.New("任务现在的状态不能这样操作")
)

// 长度和上限的范围。
const (
	maxNameRunes         = 60
	maxInstructionsRunes = 4000
	maxFormatRunes       = 1000
	maxSkills            = 10
	maxIterationsLimit   = 50
	maxTokensLimit       = 500000
	maxTimeoutMinutes    = 60
	maxDailyLimit        = 200
	defaultDailyLimit    = 20
	recentRuns           = 50 // 详情页列最近几次运行
)

// unlimitedTokens 是页面提交的“不限 token”（“最多 token”留空）。0 已经表示“没填，用默认值”（模板、一句话起草都这么传），
// 所以另用 -1；存进数据库的是 0，和 agent.Limits.MaxTokens 的 0 一个意思。
const unlimitedTokens = -1

// Asker 是运行任务需要的对话能力（chat.Service 提供，测试时可以替换）。
type Asker interface {
	CreateTaskConversation(ctx context.Context, scope inventory.Scope, title string, skillIDs []uint) (*chat.Conversation, error)
	AskWithLimits(ctx context.Context, conversationID uint, question string, sink event.Sink, limits agent.Limits) (*chat.Message, error)
	DeleteTaskConversations(ctx context.Context, ids []uint) (int, error)
	// Answering 判断一个会话是不是还在回答；答完不到 grace 的也算（运行记录可能正在保存）。
	Answering(ctx context.Context, conversationID uint, grace time.Duration) (bool, error)
	// UsesLocalModel 表示这个会话会用本地模型：不按时长掐断、不限 token，只提醒（agent.WithTimeLimit）。
	UsesLocalModel(ctx context.Context, conversationID uint) bool
}

// Notifier 把任务结果发到任务勾选的通知方式（notify.Service）。为 nil 时不发。
type Notifier interface {
	// DispatchTo 发到指定的几个渠道，返回每个渠道的结果。
	DispatchTo(ctx context.Context, projectID, environment string, targets []notify.Target, m notify.Message) []notify.Delivery
	// CleanTargets 检查、整理任务勾选的通知方式（渠道要存在、邮件要有收件人、同一渠道合并）。
	CleanTargets(ctx context.Context, targets []notify.Target) ([]notify.Target, error)
	// DefaultTargets 是新任务没指定时默认勾的通知方式（网页提醒）。
	DefaultTargets(ctx context.Context) []notify.Target
	// Remind 只在 user 的网页提醒里留一条（追问答完了、他不在页面上，见 RemindAsker），返回留没留。
	Remind(ctx context.Context, projectID, environment, user string, m notify.Message) (bool, error)
}

// LinkSwitch 是 notify.Service 的“通知里带不带 SimpleOps 链接”（设定 › 通知）。
// 通知服务没实现它时（例如测试里的假通知）照旧按有没有 PublicURL 决定。
type LinkSwitch interface {
	IncludeLink(ctx context.Context) bool
}

// SkillChecker 确认任务指定的技能都存在、列出现有技能（skill.Service 提供）。
type SkillChecker interface {
	Exist(ctx context.Context, ids []uint) error
	List(ctx context.Context) ([]skill.Skill, error)
}

// Defaults 是新任务三项上限的默认值（取故障调查的设置，config.yaml 的 incidents 段）。
type Defaults struct {
	MaxIterations  int
	MaxTokens      int
	TimeoutMinutes int
}

// Config 是任务服务的设置。
type Config struct {
	Defaults Defaults
	// PublicURL 是网页地址，通知里“打开这次运行”的链接用它拼出来；为空时通知里没有链接。
	PublicURL string
	// Queue 是后台任务队列，每次运行排一个 task.run。
	Queue jobs.Queue
	// Tick 是调度器多久看一次有没有到点的任务（默认 30 秒）。
	Tick time.Duration
	// Matcher 按签名和环境找调查技能（“调查经验沉淀”预留，现在不匹配任何技能）。
	Matcher SkillMatcher
	// Completer 把一句话填成任务草稿（为空时不提供“一句话建任务”）。
	Completer Completer
	// Events 是故障服务提供的事件帮助（刷新故障事件内容、试跑时找最近一次故障），用 SetEventSource 接上。
	Events EventSource
}

// Service 管理任务。
type Service struct {
	db          *gorm.DB
	inventory   *inventory.Inventory
	asker       Asker
	notifier    Notifier
	skills      SkillChecker
	cfg         Config
	worker      *jobs.Worker     // 定时 / 一次性任务的处理器
	eventWorker *jobs.Worker     // 事件任务的处理器（事件来得急，不和跑得久的月报排在一起）
	now         func() time.Time // 测试时可以换成固定时间
}

// JobRun 是“运行一次任务”的后台任务种类。
const JobRun = "task.run"

type runPayload struct {
	RunID uint `json:"run_id"`
}

// NewService 创建任务服务。notifier、skills 可以为 nil。
func NewService(db *gorm.DB, inv *inventory.Inventory, asker Asker, notifier Notifier, skills SkillChecker, cfg Config) *Service {
	if cfg.Tick <= 0 {
		cfg.Tick = 30 * time.Second
	}
	if cfg.Matcher == nil {
		cfg.Matcher = NoMatcher{}
	}
	if cfg.Defaults.MaxIterations <= 0 {
		cfg.Defaults.MaxIterations = 12
	}
	if cfg.Defaults.MaxTokens <= 0 {
		cfg.Defaults.MaxTokens = 300000 // 和 config.DefaultMaxTokens 一致；只管外部模型，本地模型不限
	}
	if cfg.Defaults.TimeoutMinutes <= 0 {
		cfg.Defaults.TimeoutMinutes = 10
	}
	s := &Service{db: db, inventory: inv, asker: asker, notifier: notifier, skills: skills, cfg: cfg, now: time.Now}
	if cfg.Queue != nil {
		// 任务单独一个处理器：月报跑得久也不会挡住故障调查（故障调查有自己的处理器）。
		s.worker = &jobs.Worker{Name: "任务", Queue: cfg.Queue, Handlers: map[string]jobs.Handler{JobRun: s.handleRun}}
		s.eventWorker = &jobs.Worker{Name: "事件任务", Queue: cfg.Queue, Handlers: map[string]jobs.Handler{JobRunEvent: s.handleRun}}
	}
	return s
}

// SetEventSource 接上故障服务（故障服务也要用任务服务，所以两边建好后再互相接上）。
func (s *Service) SetEventSource(src EventSource) { s.cfg.Events = src }

// DefaultLimits 返回新任务三项上限的默认值（页面新建任务时预填）。
func (s *Service) DefaultLimits() Defaults { return s.cfg.Defaults }

// Input 是新建或修改任务时页面提交的内容。
type Input struct {
	Name           string     `json:"name"`
	Instructions   string     `json:"instructions"`
	ResultFormat   string     `json:"result_format"`
	SkillIDs       []uint     `json:"skill_ids"`
	TriggerKind    string     `json:"trigger_kind"`
	Schedule       *Schedule  `json:"schedule"`
	RunAt          *time.Time `json:"run_at"`     // 一次性：为空表示确认后立即执行
	EventSpec      *EventSpec `json:"event_spec"` // 事件触发的条件
	MaxIterations  int        `json:"max_iterations"`
	MaxTokens      int        `json:"max_tokens"` // 0 = 没填，用默认值；-1 = 不限（unlimitedTokens）
	TimeoutMinutes int        `json:"timeout_minutes"`
	CrossEnv       bool       `json:"cross_env"` // 允许查别的环境（环境比对用）
	NotifyMode     string     `json:"notify_mode"`
	// NotifyTargets 是发到哪些通知方式。不传（null）时：新建用默认（网页提醒），修改保持原样；传空数组表示一个都不发。
	NotifyTargets *[]notify.Target `json:"notify_targets"`
	DailyLimit    int              `json:"daily_limit"`
}

// fill 校验页面提交的内容，写进 t。上限没填的用默认值。
func (s *Service) fill(ctx context.Context, t *Task, in Input) error {
	name := strings.TrimSpace(in.Name)
	instr := strings.TrimSpace(in.Instructions)
	format := strings.TrimSpace(in.ResultFormat)
	switch {
	case name == "":
		return fmt.Errorf("%w：名称不能为空", ErrInvalid)
	case utf8.RuneCountInString(name) > maxNameRunes || strings.ContainsAny(name, "\r\n"):
		return fmt.Errorf("%w：名称最多 %d 个字，不能换行", ErrInvalid, maxNameRunes)
	case instr == "":
		return fmt.Errorf("%w：要做的事不能为空，写清楚查什么、看哪些指标", ErrInvalid)
	case utf8.RuneCountInString(instr) > maxInstructionsRunes:
		return fmt.Errorf("%w：要做的事最多 %d 个字，排查步骤很长的话写成技能再指定", ErrInvalid, maxInstructionsRunes)
	case utf8.RuneCountInString(format) > maxFormatRunes:
		return fmt.Errorf("%w：结果格式最多 %d 个字", ErrInvalid, maxFormatRunes)
	case len(in.SkillIDs) > maxSkills:
		return fmt.Errorf("%w：最多指定 %d 个技能", ErrInvalid, maxSkills)
	}
	ids := uniqueIDs(in.SkillIDs)
	if len(ids) > 0 && s.skills != nil {
		if err := s.skills.Exist(ctx, ids); err != nil {
			return fmt.Errorf("%w：%v", ErrInvalid, err)
		}
	}

	pick := func(v, def, hi int, what string) (int, error) {
		if v == 0 {
			v = def
		}
		if v < 1 || v > hi {
			return 0, fmt.Errorf("%w：%s只能是 1～%d", ErrInvalid, what, hi)
		}
		return v, nil
	}
	var err error
	if t.MaxIterations, err = pick(in.MaxIterations, s.cfg.Defaults.MaxIterations, maxIterationsLimit, "最多轮数"); err != nil {
		return err
	}
	if t.TimeoutMinutes, err = pick(in.TimeoutMinutes, s.cfg.Defaults.TimeoutMinutes, maxTimeoutMinutes, "最长分钟数"); err != nil {
		return err
	}
	daily := defaultDailyLimit
	if in.TriggerKind == TriggerSchedule && in.Schedule != nil {
		daily = max(daily, in.Schedule.PerDay()) // 每小时一次的任务一天要跑 24 次，默认的上限要够用
	}
	if t.DailyLimit, err = pick(in.DailyLimit, daily, maxDailyLimit, "每天最多运行次数"); err != nil {
		return err
	}
	if t.MaxTokens, err = pickTokens(in.MaxTokens, s.cfg.Defaults.MaxTokens); err != nil {
		return err
	}
	t.CrossEnv = in.CrossEnv

	switch in.NotifyMode {
	case "":
		t.NotifyMode = NotifyAbnormal
	case NotifyNone, NotifyAlways, NotifyAbnormal:
		t.NotifyMode = in.NotifyMode
	default:
		return fmt.Errorf("%w：什么时候通知只能是 none、always、abnormal", ErrInvalid)
	}
	if err := s.fillTargets(ctx, t, in.NotifyTargets); err != nil {
		return err
	}

	switch in.TriggerKind {
	case TriggerSchedule:
		if in.Schedule == nil {
			return fmt.Errorf("%w：定时任务要选什么时候运行", ErrInvalid)
		}
		sched := *in.Schedule
		if err := sched.Validate(); err != nil {
			return err
		}
		t.Schedule, t.RunAt = &sched, nil
	case TriggerOnce:
		t.Schedule = nil
		if in.RunAt != nil {
			at := in.RunAt.UTC().Truncate(time.Minute)
			unchanged := t.ID != 0 && t.RunAt != nil && t.RunAt.Equal(at) // 只改别的内容时，原来的时间过去了也能保存
			if !unchanged && at.Before(s.now().Add(-time.Minute)) {
				return fmt.Errorf("%w：指定的时间已经过去了；要马上执行就选“立即”", ErrInvalid)
			}
			if at.After(s.now().AddDate(1, 0, 0)) {
				return fmt.Errorf("%w：一次性任务最多提前一年安排", ErrInvalid)
			}
			t.RunAt = &at
		} else {
			t.RunAt = nil
		}
	case TriggerEvent:
		sp, err := s.checkSpec(ctx, inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment}, in.EventSpec, t.ID)
		if err != nil {
			return err
		}
		t.EventSpec, t.Schedule, t.RunAt = sp, nil, nil
	default:
		return fmt.Errorf("%w：触发方式只能是 schedule（定时）、once（一次性）或 event（事件触发）", ErrInvalid)
	}
	t.TriggerKind = in.TriggerKind
	t.Name, t.Instructions, t.ResultFormat, t.SkillIDs = name, instr, format, ids
	return nil
}

// pickTokens 校验“最多 token”，返回要存的值：没填（0）用 def，不限（-1）存 0。
//
// token 上限可以不设：它只管按 token 收钱的外部模型，用本地模型的人用不着。不设时照样有轮数（最多 50）、
// 时长（最多 60 分钟）、子 Agent（每个 6 步、一轮两批）和每天最多次数兜住，不会一直跑。
func pickTokens(v, def int) (int, error) {
	switch {
	case v == unlimitedTokens:
		return 0, nil
	case v == 0:
		return def, nil
	case v < 1000 || v > maxTokensLimit:
		return 0, fmt.Errorf("%w：最多 token 只能是 1000～%d，不想限就留空", ErrInvalid, maxTokensLimit)
	}
	return v, nil
}

// fillTargets 写进任务的通知方式：传了就检查后替换；没传时新任务用默认（网页提醒），已有任务保持原样。
func (s *Service) fillTargets(ctx context.Context, t *Task, in *[]notify.Target) error {
	switch {
	case in != nil && s.notifier != nil:
		targets, err := s.notifier.CleanTargets(ctx, *in)
		if err != nil {
			return fmt.Errorf("%w：%v", ErrInvalid, strings.TrimPrefix(err.Error(), notify.ErrInvalid.Error()+"："))
		}
		t.NotifyTargets = targets
	case in != nil: // 没有通知服务（测试）：原样存
		t.NotifyTargets = *in
	case t.ID == 0 && s.notifier != nil:
		t.NotifyTargets = s.notifier.DefaultTargets(ctx)
	}
	if t.NotifyTargets == nil {
		t.NotifyTargets = []notify.Target{}
	}
	return nil
}

// location 返回环境的时区，找不到时用服务器本地时区。
func (s *Service) location(projectID, environment string) *time.Location {
	if loc, err := s.inventory.Location(inventory.Scope{ProjectID: projectID, Environment: environment}); err == nil {
		return loc
	}
	return time.Local
}

// Create 新建任务。定时、事件任务先是“待试跑”；一次性任务直接启用：选了“立即”的马上开始运行（返回这次运行）。
func (s *Service) Create(ctx context.Context, scope inventory.Scope, in Input, by string) (*Task, *Run, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, nil, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	t := &Task{ProjectID: scope.ProjectID, Environment: scope.Environment, Owner: by, CreatedBy: by, UpdatedBy: by}
	if err := s.fill(ctx, t, in); err != nil {
		return nil, nil, err
	}
	if t.TriggerKind == TriggerSchedule || t.TriggerKind == TriggerEvent {
		t.Status = StatusTrial
	} else {
		t.Status = StatusEnabled
		t.NextRunAt = t.RunAt
	}
	if err := s.db.WithContext(ctx).Create(t).Error; err != nil {
		return nil, nil, fmt.Errorf("保存任务失败: %w", err)
	}
	if t.TriggerKind == TriggerOnce && t.RunAt == nil {
		run, err := s.start(ctx, t, RunOnce, "一次性任务，确认后立即执行", by, nil, nil)
		return t, run, err
	}
	return t, nil, nil
}

// Update 修改任务。改了要做的事、技能、上限或事件条件的定时 / 事件任务回到“待试跑”（要重新试跑、看过结果再启用）；
// 只改名称、时间、通知的，状态不变（已启用的按新时间算下次运行）。触发方式不能改。
// 一次性任务跑完以后改成新的时间，就重新启用，到点再跑一次。
// 内置任务只能改三项上限和每天次数（见 updateBuiltin）。
func (s *Service) Update(ctx context.Context, id uint, in Input, by string) (*Task, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Builtin != "" {
		return s.updateBuiltin(ctx, t, in, by)
	}
	if in.TriggerKind != t.TriggerKind {
		return nil, fmt.Errorf("%w：触发方式不能改（定时 / 一次性 / 事件触发），可以新建一个任务", ErrInvalid)
	}
	old := *t
	if err := s.fill(ctx, t, in); err != nil {
		return nil, err
	}
	t.UpdatedBy = by
	contentChanged := old.Instructions != t.Instructions || old.ResultFormat != t.ResultFormat ||
		!sameIDs(old.SkillIDs, t.SkillIDs) || old.MaxIterations != t.MaxIterations ||
		old.MaxTokens != t.MaxTokens || old.TimeoutMinutes != t.TimeoutMinutes || old.CrossEnv != t.CrossEnv
	loc := s.location(t.ProjectID, t.Environment)
	switch t.TriggerKind {
	case TriggerSchedule:
		if contentChanged && t.Status != StatusTrial {
			t.Status, t.NextRunAt = StatusTrial, nil
		}
		if t.Status == StatusEnabled {
			next := t.Schedule.Next(s.now(), loc)
			t.NextRunAt = &next
		}
	case TriggerEvent:
		if (contentChanged || !sameSpec(old.EventSpec, t.EventSpec)) && t.Status != StatusTrial {
			t.Status = StatusTrial
		}
	case TriggerOnce:
		moved := t.RunAt != nil && (old.RunAt == nil || !old.RunAt.Equal(*t.RunAt))
		if t.Status == StatusDone && moved {
			t.Status = StatusEnabled
		}
		if t.Status == StatusEnabled {
			if t.RunAt == nil {
				return nil, fmt.Errorf("%w：还没运行的一次性任务要指定时间；要马上执行，保存后点“立即运行一次”", ErrInvalid)
			}
			if moved {
				t.NextRunAt = t.RunAt
			}
		}
	}
	// Select("*") 让空值（例如 next_run_at 清空）也写进去。
	if err := s.db.WithContext(ctx).Select("*").Omit("created_at").Updates(t).Error; err != nil {
		return nil, fmt.Errorf("保存任务失败: %w", err)
	}
	return t, nil
}

// Delete 删除任务和它的全部运行记录、运行会话。正在运行时不能删；内置任务不能删（不需要时暂停）；
// 被别的事件任务当作“跑完就触发”的任务也不能删（先改那个任务）。
func (s *Service) Delete(ctx context.Context, id uint) (*Task, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Builtin != "" {
		return nil, fmt.Errorf("%w：内置任务不能删除，不需要时点“暂停”", ErrState)
	}
	if users := s.tasksWatching(ctx, t); len(users) > 0 {
		return nil, fmt.Errorf("%w：任务 %s 设成了“这个任务跑完就触发”，先改掉它们再删", ErrState, strings.Join(users, "、"))
	}
	if busy, err := s.busy(ctx, id); err != nil {
		return nil, err
	} else if busy {
		return nil, ErrBusy
	}
	var convIDs []uint
	s.db.WithContext(ctx).Model(&Run{}).Where("task_id = ? AND conversation_id IS NOT NULL", id).Pluck("conversation_id", &convIDs)
	if err := s.db.WithContext(ctx).Delete(&Task{}, id).Error; err != nil { // 运行记录随外键一起删
		return nil, fmt.Errorf("删除任务失败: %w", err)
	}
	if len(convIDs) > 0 && s.asker != nil {
		if _, err := s.asker.DeleteTaskConversations(ctx, convIDs); err != nil {
			log.Printf("任务 #%d：删除运行会话失败：%v", id, err)
		}
	}
	return t, nil
}

// Trial 试跑一次定时 / 事件任务：照常执行，但不发通知，结果给人看过再决定启用。
// 事件任务试跑用最近一次符合条件的真实事件；环境里还没发生过时用一条样例（问题里写明是样例）。
func (s *Service) Trial(ctx context.Context, id uint, by string) (*Run, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case t.Builtin != "":
		return nil, fmt.Errorf("%w：内置任务由新故障触发，不用试跑；要再查一次，在故障页面点“重新调查”", ErrState)
	case t.TriggerKind == TriggerEvent:
		ev := s.sampleEvent(ctx, t)
		detail := "试跑（不发通知），用最近一次事件：" + ev.Title
		if ev.Sample {
			detail = "试跑（不发通知），环境里还没有这类事件，用的样例"
		}
		return s.start(ctx, t, RunTrial, detail, by, nil, &ev)
	case t.TriggerKind != TriggerSchedule:
		return nil, fmt.Errorf("%w：只有定时、事件任务需要试跑，一次性任务点“立即运行一次”", ErrState)
	}
	return s.start(ctx, t, RunTrial, "试跑（不发通知）", by, nil, nil)
}

// RunNow 立即运行一次（按任务的通知开关通知）。待试跑的定时任务要先试跑。
func (s *Service) RunNow(ctx context.Context, id uint, by string) (*Run, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Builtin != "" {
		return nil, fmt.Errorf("%w：内置任务由新故障触发；要再查一次，在故障页面点“重新调查”", ErrState)
	}
	if t.TriggerKind != TriggerOnce && t.Status == StatusTrial {
		return nil, fmt.Errorf("%w：这个任务还没试跑，先点“试跑”看看结果", ErrState)
	}
	var ev *Event
	if t.TriggerKind == TriggerEvent {
		sample := s.sampleEvent(ctx, t)
		ev = &sample
	}
	return s.start(ctx, t, RunManual, by+" 手动运行", by, nil, ev)
}

// Enable 启用任务。定时、事件任务要试跑过（最近一次试跑跑完、没有出错）；一次性任务要还没到点；内置任务直接启用。
func (s *Service) Enable(ctx context.Context, id uint, by string) (*Task, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	updates := map[string]any{"status": StatusEnabled, "updated_by": by}
	switch {
	case t.Status == StatusEnabled:
		return t, nil
	case s.environmentGone(t):
		return nil, fmt.Errorf("%w：%s", ErrState, environmentGoneText)
	case t.Builtin != "":
	case t.TriggerKind == TriggerSchedule || t.TriggerKind == TriggerEvent:
		if t.TrialRunID == nil {
			return nil, fmt.Errorf("%w：先试跑一次，看过结果再启用", ErrState)
		}
		trial, err := s.GetRun(ctx, *t.TrialRunID)
		if err != nil {
			return nil, fmt.Errorf("%w：先试跑一次，看过结果再启用", ErrState)
		}
		switch trial.Status {
		case RunQueued, RunRunning:
			return nil, fmt.Errorf("%w：试跑还没跑完，看过结果再启用", ErrState)
		case RunFailed, RunSkipped:
			return nil, fmt.Errorf("%w：最近一次试跑没有成功（%s），改好后再试跑一次", ErrState, agent.ErrorSummary(trial.Error))
		}
		if t.TriggerKind == TriggerSchedule {
			updates["next_run_at"] = t.Schedule.Next(s.now(), s.location(t.ProjectID, t.Environment))
		}
	case t.TriggerKind == TriggerOnce:
		if t.Status == StatusDone {
			return nil, fmt.Errorf("%w：一次性任务已经跑完了；要再跑一次，编辑改个新的时间，或者点“立即运行一次”", ErrState)
		}
		if t.RunAt == nil || !t.RunAt.After(s.now()) {
			return nil, fmt.Errorf("%w：指定的时间已经过去了，编辑改个时间再启用，或者点“立即运行一次”", ErrState)
		}
		updates["next_run_at"] = *t.RunAt
	}
	if err := s.db.WithContext(ctx).Model(&Task{}).Where("id = ?", id).Updates(updates).Error; err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// Pause 暂停任务：不再自动运行，可以随时再启用。已经在跑的这次照常跑完。
func (s *Service) Pause(ctx context.Context, id uint, by string) (*Task, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Status != StatusEnabled {
		return nil, fmt.Errorf("%w：只有已启用的任务能暂停", ErrState)
	}
	err = s.db.WithContext(ctx).Model(&Task{}).Where("id = ?", id).
		Updates(map[string]any{"status": StatusPaused, "next_run_at": nil, "updated_by": by}).Error
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// environmentGoneText 是任务的环境已经不在资源登记里时的说明。
const environmentGoneText = "这个环境已经从资源登记里删掉了，任务不再运行；把环境加回来以后可以重新启用"

// environmentGone 判断任务的环境是不是已经从资源登记里删掉了。
func (s *Service) environmentGone(t *Task) bool {
	_, err := s.inventory.Environment(inventory.Scope{ProjectID: t.ProjectID, Environment: t.Environment})
	return err != nil
}

// PauseRemoved 在环境从资源登记里删掉以后调用：暂停它启用中的任务，返回暂停了几个。
// 不暂停的话到点还会照样运行，页面上又已经看不到这个环境的任务。环境加回来以后可以重新启用。
// 内置的“新故障自动调查”不动：告警来源跟着环境一起没了，它不会再触发；环境加回来时应该照常自动调查。
func (s *Service) PauseRemoved(ctx context.Context, scope inventory.Scope, by string) (int, error) {
	res := s.db.WithContext(ctx).Model(&Task{}).
		Where("project_id = ? AND environment = ? AND status = ? AND builtin = ''", scope.ProjectID, scope.Environment, StatusEnabled).
		Updates(map[string]any{"status": StatusPaused, "next_run_at": nil, "updated_by": by})
	return int(res.RowsAffected), res.Error
}

// Get 取一个任务。
func (s *Service) Get(ctx context.Context, id uint) (*Task, error) {
	var t Task
	err := s.db.WithContext(ctx).First(&t, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &t, err
}

// GetRun 取一次运行。
func (s *Service) GetRun(ctx context.Context, id uint) (*Run, error) {
	var r Run
	err := s.db.WithContext(ctx).First(&r, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w：运行记录 #%d 不存在", ErrNotFound, id)
	}
	return &r, err
}

// Item 是任务列表里的一行：任务加上最近一次运行。
type Item struct {
	Task
	LastRun *Run `json:"last_run,omitempty"`
}

// List 列出一个项目环境的任务（内置的在前，然后按新建时间倒序）。环境还没有内置任务时先建好。
func (s *Service) List(ctx context.Context, scope inventory.Scope) ([]Item, error) {
	if _, err := s.ensureBuiltin(ctx, scope); err != nil {
		log.Printf("任务：准备 %s 的内置任务失败：%v", scope.ResourceRef(""), err)
	}
	var tasks []Task
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment).
		Order("builtin DESC, id DESC").Limit(500).Find(&tasks).Error; err != nil {
		return nil, err
	}
	var lastIDs []uint
	for _, t := range tasks {
		if t.LastRunID != nil {
			lastIDs = append(lastIDs, *t.LastRunID)
		}
	}
	runs := map[uint]*Run{}
	if len(lastIDs) > 0 {
		var list []Run
		s.db.WithContext(ctx).Omit("summary", "instructions").Where("id IN ?", lastIDs).Find(&list)
		for i := range list {
			runs[list[i].ID] = &list[i]
		}
	}
	items := make([]Item, 0, len(tasks))
	for _, t := range tasks {
		item := Item{Task: t}
		if t.LastRunID != nil {
			item.LastRun = runs[*t.LastRunID]
		}
		items = append(items, item)
	}
	return items, nil
}

// Runs 列出任务最近的运行（新的在前，不含结论全文）。
func (s *Service) Runs(ctx context.Context, taskID uint) ([]Run, error) {
	list := []Run{}
	err := s.db.WithContext(ctx).Omit("summary", "instructions").Where("task_id = ?", taskID).
		Order("id DESC").Limit(recentRuns).Find(&list).Error
	return list, err
}

// busy 判断任务是不是有排队中或运行中的运行。
func (s *Service) busy(ctx context.Context, taskID uint) (bool, error) {
	var n int64
	err := s.db.WithContext(ctx).Model(&Run{}).Where("task_id = ? AND status IN ?", taskID, []string{RunQueued, RunRunning}).Count(&n).Error
	return n > 0, err
}

// start 建一条运行记录并排进队列。同一个任务同时只跑一次。ev 是事件任务这次用的事件（试跑、手动运行时）。
func (s *Service) start(ctx context.Context, t *Task, trigger, detail, by string, scheduledFor *time.Time, ev *Event) (*Run, error) {
	if s.cfg.Queue == nil {
		return nil, errors.New("没有后台任务队列，不能运行任务")
	}
	if s.environmentGone(t) {
		return nil, fmt.Errorf("%w：%s", ErrState, environmentGoneText)
	}
	if busy, err := s.busy(ctx, t.ID); err != nil {
		return nil, err
	} else if busy {
		return nil, ErrBusy
	}
	run := s.newRun(t, trigger, detail, by, scheduledFor)
	if ev != nil {
		run = s.newEventRun(t, trigger, detail, by, *ev)
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if t.TriggerKind == TriggerOnce {
			// 还没到点的一次性任务被手动提前跑了：不再按原定时间跑。和建运行记录一起做：
			// 跑完时看“还有没有安排下次运行”决定算不算已完成（finishRun），放到排队以后做就可能晚了。
			if err := tx.Model(&Task{}).Where("id = ?", t.ID).Update("next_run_at", nil).Error; err != nil {
				return err
			}
		}
		return tx.Create(run).Error
	})
	if err != nil {
		return nil, fmt.Errorf("保存运行记录失败: %w", err)
	}
	if err := s.enqueueAfter(ctx, t, run, 0); err != nil {
		return run, err
	}
	return run, nil
}

// newRun 准备一条排队中的运行记录（还没保存）。
func (s *Service) newRun(t *Task, trigger, detail, by string, scheduledFor *time.Time) *Run {
	return &Run{
		TaskID: t.ID, ProjectID: t.ProjectID, Environment: t.Environment,
		Trigger: trigger, TriggerDetail: detail, RequestedBy: by, ScheduledFor: scheduledFor,
		Status: RunQueued, Instructions: t.Instructions, Signature: fmt.Sprintf("task:%d", t.ID),
		SkillsUsed: []SkillUsed{},
	}
}

// lockDue 在事务里锁住到点的任务（多个实例同时调度也只有一个拿到）。
func lockDue(tx *gorm.DB, now time.Time) ([]Task, error) {
	var due []Task
	err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
		Where("status = ? AND next_run_at IS NOT NULL AND next_run_at <= ? AND trigger_kind IN ?",
			StatusEnabled, now, []string{TriggerSchedule, TriggerOnce}).
		Order("next_run_at").Limit(50).Find(&due).Error
	return due, err
}

func uniqueIDs(ids []uint) []uint {
	seen := map[uint]bool{}
	out := []uint{}
	for _, id := range ids {
		if id != 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// sameSpec 比较两个事件条件是否一样。
func sameSpec(a, b *EventSpec) bool {
	switch {
	case a == nil || b == nil:
		return a == b
	default:
		return *a == *b
	}
}

// tasksWatching 列出“t 跑完就触发”的事件任务（名称），删除 t 前要先改掉它们。
func (s *Service) tasksWatching(ctx context.Context, t *Task) []string {
	var list []Task
	s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND trigger_kind = ?", t.ProjectID, t.Environment, TriggerEvent).Find(&list)
	var names []string
	for _, o := range list {
		if o.EventSpec != nil && o.EventSpec.Kind == EventTaskFinished && o.EventSpec.TaskID == t.ID {
			names = append(names, fmt.Sprintf("#%d「%s」", o.ID, o.Name))
		}
	}
	return names
}

func sameIDs(a, b []uint) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Draft 把一句话填成任务草稿（不保存）。
func (s *Service) Draft(ctx context.Context, scope inventory.Scope, text string) (*Draft, error) {
	if s.cfg.Completer == nil {
		return nil, errors.New("没有配置模型，不能用一句话建任务，直接填表单吧")
	}
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	var infos []SkillInfo
	if s.skills != nil {
		list, err := s.skills.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, sk := range list {
			if sk.Enabled {
				infos = append(infos, SkillInfo{ID: sk.ID, Name: sk.Name, Description: sk.Description})
			}
		}
	}
	return DraftFromText(ctx, s.cfg.Completer, scope, s.location(scope.ProjectID, scope.Environment), s.now(), text, infos)
}

// Preview 返回定时规则的人话说法和接下来 n 次运行时间（页面让人核对）。
func (s *Service) Preview(scope inventory.Scope, sched Schedule, n int) (string, []time.Time, error) {
	if err := sched.Validate(); err != nil {
		return "", nil, err
	}
	return sched.Describe(), sched.NextN(s.now(), s.location(scope.ProjectID, scope.Environment), n), nil
}

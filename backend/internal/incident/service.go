package incident

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/background"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/task"
	"github.com/zed123-hub/simpleops-agent/internal/toolhabit"
)

// ErrNotFound 表示故障不存在。
var ErrNotFound = errors.New("故障不存在")

// Asker 是调查需要的对话能力（由 chat.Service 提供，测试时可以替换）。
type Asker interface {
	CreateIncidentConversation(ctx context.Context, scope inventory.Scope, title string) (*chat.Conversation, error)
	AskWithLimits(ctx context.Context, conversationID uint, question string, sink event.Sink, limits agent.Limits) (*chat.Message, error)
	// UsesLocalModel 表示这个会话会用本地模型：不按时长掐断、不限 token，只提醒（agent.WithTimeLimit）。
	UsesLocalModel(ctx context.Context, conversationID uint) bool
}

// Notifier 按环境的通知规则把通知发出去（notify.Service）。为 nil 时不发通知，只在时间线上记一笔。
type Notifier interface {
	Dispatch(ctx context.Context, projectID, environment string, m notify.Message) []notify.Delivery
	// Remind 只在网页提醒里留一条，不看通知规则。user 是给谁看（空 = 所有登录的人），返回留没留。
	Remind(ctx context.Context, projectID, environment, user string, m notify.Message) (bool, error)
}

// Config 是自动调查的设置。
type Config struct {
	// Limits 是自动调查默认的轮数和 token 上限（内置任务能改，token 上限可以留空）。没人看着，到了上限给阶段性结论。
	Limits agent.Limits
	// Timeout 是一次自动调查最长多久。
	Timeout time.Duration
	// PublicURL 是 Agent 网页的地址（例如 http://192.0.2.10:18800），通知里的故障链接用它拼出来。
	PublicURL string
	// Queue 是后台任务队列：调查任务排在数据库的任务表里，Agent 重启也不会丢。为空时不能自动调查。
	Queue jobs.Queue
	// Drafts 把已解决的故障写成知识库草稿（为空时不提供“生成知识库草稿”）。
	Drafts DraftWriter
	// RefireCooldown：告警恢复后又发生时，距这条故障上次开始调查超过这么久，就重新调查一次并发通知
	// （config.yaml 的 incidents.refire_reinvestigate_hours，默认 4 小时）。0 表示不自动重新调查，只记次数。
	RefireCooldown time.Duration
}

// DraftWriter 把已解决的故障写成知识库里的复盘草稿（knowledge.Platform 经知识库平台的接口实现）。
// 草稿不会被检索到，运维审核发布后才进知识库（见 docs/design/12 4.5 节）。
type DraftWriter interface {
	// environment 是故障所在的环境：草稿放进这个环境的环境库。
	CreateIncidentDraft(ctx context.Context, projectID, environment, title, content, originRef, by string) (uint, error)
}

// JobInvestigate 是“自动调查一条故障”的后台任务种类。
const JobInvestigate = "incident.investigate"

type investigatePayload struct {
	IncidentID uint `json:"incident_id"`
	// Reason 是这次为什么调查：空 = 新故障，ReasonRefire / ReasonManual 见下。调查问题和邮件里会写出来。
	Reason string `json:"reason,omitempty"`
	// By 是在页面上点“开始调查 / 重新调查”的人（自动调查为空），记在内置任务的运行记录上。
	By string `json:"by,omitempty"`
}

// 重新调查的原因（investigatePayload.Reason）。
const (
	ReasonRefire = "refire" // 告警恢复后又发生了
	ReasonManual = "manual" // 有人在页面上点了“重新调查”
)

// investigationRun 是一次调查的背景：这条故障第几次调查、为什么。
type investigationRun struct {
	Round  int    // 第几次调查，从 1 开始
	Reason string // 见 ReasonRefire / ReasonManual / ReasonEscalated，新故障为空
	By     string // 在页面上点调查的人（ReasonManual），自动调查为空
	// seenBy 是调查完那一刻谁的页面正看着（chat.Message.SeenBy）：点的人一直看着就不用再提醒他。
	seenBy []string
	// seen 是这次调查读告警时时间线到哪一条为止：在它之后才升高级别的，这次调查没赶上（escalatedSince）。
	seen uint
	// From、Next 只在通知“级别升高”时有：原来的级别、接下来怎么办。
	From, Next string
	// Skipped 只在通知“新故障”时有：为什么没有自动调查；为空就是会调查。
	Skipped string
}

// Service 管理故障：接收告警、排队调查、通知、人工解决。
type Service struct {
	db        *gorm.DB
	inventory *inventory.Inventory
	asker     Asker
	notifier  Notifier
	cfg       Config
	tasks     Tasks // 内置任务和事件任务，为 nil 时照旧按配置自动调查

	ingestMu sync.Mutex // 同一个进程里同时到达的告警逐个处理；多个进程之间靠唯一索引兜底
	worker   *jobs.Worker
}

// NewService 创建故障服务。notifier 可以为 nil（不发通知，只在时间线上记一笔）。
func NewService(db *gorm.DB, inv *inventory.Inventory, asker Asker, notifier Notifier, cfg Config) *Service {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Minute
	}
	s := &Service{db: db, inventory: inv, asker: asker, notifier: notifier, cfg: cfg}
	if cfg.Queue != nil {
		s.worker = &jobs.Worker{Name: "故障调查", Queue: cfg.Queue, Handlers: map[string]jobs.Handler{JobInvestigate: s.handleInvestigate}}
	}
	return s
}

// Start 启动后台调查：一个处理器从任务表里取调查任务，一次只调查一条故障
// （虚拟机资源有限，也避免同时对同一批机器发很多命令）。
// 还在“待调查”却没有排队任务的故障（例如从旧版本升级过来的）补排一次。ctx 取消后停止。
func (s *Service) Start(ctx context.Context) {
	if s.worker == nil {
		log.Printf("提示：没有任务队列，告警不会自动调查")
		return
	}
	// 以前的版本里，排队时就被解决、合并的故障会一直停在“排队中”，这里改过来。
	s.db.WithContext(ctx).Model(&Incident{}).Where("status = ? AND investigation = ?", StatusResolved, InvestigationPending).
		UpdateColumn("investigation", leaveQueue)
	var pending []uint
	s.db.WithContext(ctx).Model(&Incident{}).Where("status = ? AND investigation IN ?", StatusOpen,
		[]string{InvestigationPending, InvestigationRunning}).Order("id").Pluck("id", &pending)
	for _, id := range pending {
		s.enqueue(ctx, id, "", "", 0)
	}
	s.worker.Start(ctx)
}

// enqueue 把故障排进调查队列（同一条故障排队中只会有一个任务）。reason、by 见 investigatePayload。
// delay 是过多久再开始调查：新故障等同一批告警到齐（告警归并的 wait_seconds），人工点的不等。
func (s *Service) enqueue(ctx context.Context, id uint, reason, by string, delay time.Duration) {
	if s.cfg.Queue == nil {
		log.Printf("故障 #%d：没有任务队列，不能自动调查", id)
		return
	}
	// 调查会花 token、对机器执行命令，失败了不自动重试，由人决定是否“重新调查”。
	err := s.cfg.Queue.Enqueue(ctx, JobInvestigate, investigatePayload{IncidentID: id, Reason: reason, By: by},
		jobs.Dedupe(fmt.Sprintf("incident:%d", id)), jobs.MaxAttempts(1), jobs.Delay(delay))
	if err != nil {
		log.Printf("故障 #%d：排调查任务失败（%v），稍后可以在页面上点“重新调查”", id, err)
		return
	}
	if s.worker != nil {
		s.worker.Wake()
	}
}

// handleInvestigate 执行一个调查任务。
func (s *Service) handleInvestigate(ctx context.Context, job *jobs.Job) error {
	var p investigatePayload
	if err := job.Decode(&p); err != nil {
		return jobs.Permanent(err)
	}
	s.investigate(ctx, p.IncidentID, p.Reason, p.By)
	return nil
}

// IngestResult 是一次告警推送的处理结果。
type IngestResult struct {
	Received int    `json:"received"` // 收到几条告警
	Created  []uint `json:"created"`  // 新建的故障
	Merged   []uint `json:"merged"`   // 归并到已有故障下的（同一对象的别的告警）
	Updated  []uint `json:"updated"`  // 记到已有故障上的（同一告警重复推送、恢复）
	Ignored  int    `json:"ignored"`  // 忽略的（例如没有对应故障的“已恢复”通知）
	Silenced []uint `json:"silenced"` // 命中维护静默的（上面几类里的，只记录不调查、不通知）
}

// Ingest 处理一个告警来源推来的一批告警：
//
//	同一告警（同一来源、同一指纹）已经在未解决的故障里 ──▶ 记次数 / 标记恢复（markFiredAgain / markAlertResolved）
//	新告警，能归到近期同一对象的故障 ──────────────────▶ 挂成关联告警（attach，见 group.go）
//	新告警，归不进去 ──────────────────────────────────▶ 新建故障（create）
func (s *Service) Ingest(ctx context.Context, scope inventory.Scope, source inventory.AlertSource, alerts []alerting.Alert) (*IngestResult, error) {
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()

	result := &IngestResult{Received: len(alerts), Created: []uint{}, Merged: []uint{}, Updated: []uint{}, Silenced: []uint{}}
	// 同一批里严重的先处理：故障一建好就是最高的级别，不会先通知“警告”、紧接着又通知“级别升高”。
	alerts = slices.Clone(alerts)
	slices.SortStableFunc(alerts, func(a, b alerting.Alert) int { return severityRank(b.Severity) - severityRank(a.Severity) })
	silences := s.activeSilences(ctx, scope) // 维护静默：这批告警里命中的只记录
	for _, a := range alerts {
		var sil *Silence
		if a.Status != alerting.StatusResolved && len(silences) > 0 {
			sil = s.silenceFor(ctx, silences, a.Name, a.Severity, a.Target, a.Labels)
		}
		existing, found, err := s.findActiveAlert(ctx, scope, source.ID, a.Fingerprint)
		if err != nil {
			return nil, err
		}

		if !found && a.Status != alerting.StatusResolved {
			id, merged, err := s.attachOrCreate(ctx, scope, source, a, sil)
			if err == nil {
				if merged {
					result.Merged = append(result.Merged, id)
				} else {
					result.Created = append(result.Created, id)
				}
				if sil != nil {
					result.Silenced = append(result.Silenced, id)
				}
				continue
			}
			if !storage.IsUniqueViolation(err) {
				return nil, err
			}
			// 另一个实例刚好记了同一条告警（唯一索引 incident_alerts_open 拦住了重复）：当作重复推送处理。
			if existing, found, err = s.findActiveAlert(ctx, scope, source.ID, a.Fingerprint); err != nil || !found {
				return nil, fmt.Errorf("查询故障失败: %v", err)
			}
		}

		switch {
		case a.Status == alerting.StatusResolved && !found:
			result.Ignored++ // 没有对应的未解决故障（可能已经人工解决了），不用处理
		case a.Status == alerting.StatusResolved:
			if err := s.markAlertResolved(ctx, existing, a); err != nil {
				return nil, err
			}
			result.Updated = append(result.Updated, existing.IncidentID)
		default:
			if err := s.markFiredAgain(ctx, existing, source, a, sil); err != nil {
				return nil, err
			}
			result.Updated = append(result.Updated, existing.IncidentID)
			if sil != nil {
				result.Silenced = append(result.Silenced, existing.IncidentID)
			}
		}
	}
	return result, nil
}

// findActiveAlert 找未解决故障里同一来源、同一指纹的告警。
func (s *Service) findActiveAlert(ctx context.Context, scope inventory.Scope, sourceID, fingerprint string) (*RelatedAlert, bool, error) {
	var ra RelatedAlert
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ? AND source_id = ? AND fingerprint = ? AND active",
			scope.ProjectID, scope.Environment, sourceID, fingerprint).
		Order("id DESC").First(&ra).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("查询故障失败: %w", err)
	}
	return &ra, true, nil
}

// attachOrCreate 按告警来源的归并规则，把新告警挂到近期同一对象的故障下，归不进去就新建故障。
// 返回故障编号和是不是归并到了已有故障。sil 是这条告警命中的维护静默（没有为 nil）。
func (s *Service) attachOrCreate(ctx context.Context, scope inventory.Scope, source inventory.AlertSource, a alerting.Alert, sil *Silence) (uint, bool, error) {
	rule := source.GroupingRule()
	if rule.Enabled {
		inc, why, err := s.findGroup(ctx, scope, rule, a, sil != nil)
		if err != nil {
			return 0, false, err
		}
		if inc != nil {
			return inc.ID, true, s.attach(ctx, inc, source, a, why, sil)
		}
	}
	inc, err := s.create(ctx, scope, source, a, rule.Wait, sil)
	if err != nil {
		return 0, false, err
	}
	return inc.ID, false, nil
}

// create 为一条新告警建故障，按告警来源的设置和内置任务“新故障自动调查”决定是否自动调查，
// 再把“新故障”交给事件任务。wait 是等多久再开始调查（让同一批告警到齐，见告警归并）。
// sil 不为空表示命中了维护静默：只记录，不调查、不通知、不触发任务。
func (s *Service) create(ctx context.Context, scope inventory.Scope, source inventory.AlertSource, a alerting.Alert, wait time.Duration, sil *Silence) (*Incident, error) {
	title := a.Summary
	if title == "" {
		title = a.Name
	}
	inc := &Incident{
		ProjectID: scope.ProjectID, Environment: scope.Environment,
		SourceID: source.ID, SourceType: source.Type, Fingerprint: a.Fingerprint,
		AlertName: a.Name, Title: truncate(title, 200), Severity: a.Severity, Target: a.Target,
		Description: a.Description, Labels: a.Labels, Annotations: a.Annotations, AlertURL: a.URL,
		AlertStatus: alerting.StatusFiring, FirstSeenAt: a.StartsAt, LastSeenAt: time.Now(), FiredCount: 1, AlertCount: 1,
		Status: StatusOpen, Investigation: InvestigationPending,
	}
	skipNote := ""
	switch {
	case sil != nil:
		inc.Investigation, inc.SilenceID = InvestigationSkipped, &sil.ID
	case !source.ShouldInvestigate():
		inc.Investigation = InvestigationSkipped
		skipNote = "告警来源设置为不自动调查，可以在页面上点“开始调查”"
	case s.tasks != nil:
		if ok, why := s.tasks.AutoInvestigation(ctx, scope); !ok {
			inc.Investigation, skipNote = InvestigationSkipped, why
		}
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(inc).Error; err != nil {
			return err
		}
		return tx.Create(newRelatedAlert(inc.ID, scope, source, a, "")).Error
	})
	if err != nil {
		if storage.IsUniqueViolation(err) {
			return nil, err // 交给调用方按“已有故障”处理
		}
		return nil, fmt.Errorf("保存故障失败: %w", err)
	}
	note := fmt.Sprintf("收到告警 %s（%s，来源 %s）：%s", a.Name, sevName(a.Severity), source.Name, title)
	if inc.Investigation == InvestigationPending && wait > 0 {
		note += fmt.Sprintf("。等 %s让同一批告警到齐，再开始调查", humanWait(wait))
	}
	s.addEvent(ctx, inc.ID, EventCreated, note)
	if sil != nil {
		s.addEvent(ctx, inc.ID, EventSilenced, s.silenceNote(sil, scope)+"。需要时可以在页面上点“开始调查”")
		return inc, nil
	}
	skipped := skipNote
	if inc.Investigation == InvestigationPending && s.tasks != nil {
		skipped = s.tasks.InvestigationLimitReached(ctx, scope) // 照样排队：轮到时内置任务不让调查，并记一条没执行的运行
	}
	s.notifyLater(ctx, *inc, notify.EventNew, skipped)
	if inc.Investigation == InvestigationPending {
		s.enqueue(ctx, inc.ID, "", "", wait)
	} else {
		s.addEvent(ctx, inc.ID, EventInvestigationSkipped, skipNote)
	}
	s.emit(ctx, inc, task.EventIncidentNew, wait)
	return inc, nil
}

// humanWait 把等待时间写成“60 秒”“2 分钟”。
func humanWait(d time.Duration) string {
	if d < 2*time.Minute || d%time.Minute != 0 {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	return fmt.Sprintf("%d 分钟", int(d.Minutes()))
}

// markFiredAgain 同一告警再次到达：记次数（告警自己和故障合计都加 1）。
// 告警系统一直在报（还没恢复）时只记次数；之前报过“已恢复”又发生了，记一笔“再次发生”。
// 故障下所有告警都恢复过、现在又有告警发生时，按 shouldReinvestigate 决定要不要重新调查（调查完照常发通知），
// 隔够了时间（refireDue）还交给“故障恢复后又发生”的事件任务；
// 故障里还有别的告警一直在报时，只记一笔，不重新调查（故障本来就没好）。sil 是命中的维护静默（只记次数）。
// 同一条告警自己变严重了（通用 JSON 里 id 不变、级别从 warning 变成 critical）：告警和故障跟着升级，按级别升高处理（escalate）。
func (s *Service) markFiredAgain(ctx context.Context, ra *RelatedAlert, source inventory.AlertSource, a alerting.Alert, sil *Silence) error {
	inc, err := s.get(ctx, ra.IncidentID)
	if err != nil {
		return err
	}
	now := time.Now()
	alertUpdates := map[string]any{"last_seen_at": now, "fired_count": gorm.Expr("fired_count + 1")}
	updates := map[string]any{"last_seen_at": now, "fired_count": gorm.Expr("fired_count + 1")}
	before := *inc // 下面的 Updates 会改 inc
	reinvestigate, refired := false, false
	if ra.AlertStatus == alerting.StatusResolved {
		alertUpdates["alert_status"], alertUpdates["alert_resolved_at"] = alerting.StatusFiring, nil
	}
	scope := inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}
	worse := newRelatedAlert(inc.ID, scope, source, a, ra.MatchedBy)
	if severityRank(a.Severity) > severityRank(ra.Severity) {
		alertUpdates["severity"], alertUpdates["title"], alertUpdates["description"] = worse.Severity, worse.Title, worse.Description
		alertUpdates["labels"], alertUpdates["annotations"] = jsonText(worse.Labels), jsonText(worse.Annotations)
		if sil != nil {
			s.addEvent(ctx, inc.ID, EventSilenced, fmt.Sprintf("告警 %s 变严重了（%s → %s）。%s。故障的级别先不变，静默结束后还在报就通知、重新调查",
				ra.AlertName, sevName(ra.Severity), sevName(a.Severity), s.silenceNote(sil, scope)))
		}
	}
	// 故障的级别单独和故障比，不看这条告警上次是什么级别：静默期间变严重的，那时故障的级别没跟着改，
	// 静默结束后它还在报，到这里才算升高。
	escalated := sil == nil && severityRank(a.Severity) > severityRank(inc.Severity)
	if escalated {
		for k, v := range primaryFields(*worse) {
			updates[k] = v
		}
	}
	switch {
	case inc.AlertStatus == alerting.StatusResolved:
		updates["alert_status"] = alerting.StatusFiring
		updates["alert_resolved_at"] = nil
		note := "告警恢复后再次发生"
		if inc.AlertCount > 1 {
			note = fmt.Sprintf("告警 %s 恢复后再次发生", ra.AlertName)
		}
		if due, _ := s.refireDue(ctx, inc); due && sil == nil {
			refired = true
			updates["last_refire_at"] = now
		}
		if sil != nil {
			note += "（" + s.silenceNote(sil, scope) + "）"
		} else if ok, why := s.shouldReinvestigate(ctx, inc, source); ok {
			reinvestigate = true
			updates["investigation"] = InvestigationPending
			updates["investigation_error"] = ""
			note += "，重新调查（调查完通知负责人）"
		} else {
			note += "（" + why + "）"
		}
		s.addEvent(ctx, inc.ID, EventFiredAgain, note)
	case ra.AlertStatus == alerting.StatusResolved:
		s.addEvent(ctx, inc.ID, EventFiredAgain, fmt.Sprintf("告警 %s 恢复后再次发生（这条故障还有别的告警一直在报，不重新调查）", ra.AlertName))
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(ra).Updates(alertUpdates).Error; err != nil {
			return err
		}
		return tx.Model(inc).Updates(updates).Error
	})
	if err != nil {
		return err
	}
	if reinvestigate {
		s.enqueue(ctx, inc.ID, ReasonRefire, "", source.GroupingRule().Wait)
		before.Investigation = InvestigationPending
	}
	if escalated {
		s.escalate(ctx, &before, source, a.Severity, fmt.Sprintf("告警 %s 变严重了", ra.AlertName))
	}
	if refired {
		inc.AlertStatus, inc.AlertResolvedAt = alerting.StatusFiring, nil
		s.emit(ctx, inc, task.EventIncidentRefire, source.GroupingRule().Wait)
	}
	return nil
}

// shouldReinvestigate 判断告警恢复后又发生时要不要重新调查：能自动调查（canReinvestigate）、
// 现在没在调查或排队、隔够了时间（refireDue）。不调查时返回写在时间线上的原因。
// 同一故障反复“恢复—又发生”（例如内存在阈值上下来回）时，最多每 RefireCooldown 调查一次，省 token 也不刷屏。
func (s *Service) shouldReinvestigate(ctx context.Context, inc *Incident, source inventory.AlertSource) (bool, string) {
	if ok, why := s.canReinvestigate(ctx, inc, source); !ok {
		return false, why
	}
	if inc.Investigation == InvestigationPending || inc.Investigation == InvestigationRunning {
		return false, "正在调查或排队中"
	}
	return s.refireDue(ctx, inc)
}

// canReinvestigate 判断设置上允不允许自动重新调查：开了这个功能、告警来源允许自动调查、
// 内置任务“新故障自动调查”没暂停。不允许时返回写在时间线上的原因。
func (s *Service) canReinvestigate(ctx context.Context, inc *Incident, source inventory.AlertSource) (bool, string) {
	const manual = "需要时在故障页面点“重新调查”"
	switch {
	case s.cfg.RefireCooldown <= 0:
		return false, "设置为不自动重新调查，" + manual
	case !source.ShouldInvestigate():
		return false, "告警来源设置为不自动调查，" + manual
	}
	if s.tasks != nil {
		if ok, why := s.tasks.AutoInvestigation(ctx, inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}); !ok {
			return false, why
		}
	}
	return true, ""
}

// refireDue 判断这条故障距上次开始调查（或上次算作“恢复后又发生”）是不是超过了 RefireCooldown。
// 没超过时返回写在时间线上的原因。
func (s *Service) refireDue(ctx context.Context, inc *Incident) (bool, string) {
	const manual = "需要时在故障页面点“重新调查”"
	if s.cfg.RefireCooldown <= 0 {
		return false, "设置为不自动重新调查，" + manual
	}
	last := inc.CreatedAt
	var started []time.Time
	s.db.WithContext(ctx).Model(&Event{}).Where("incident_id = ? AND kind = ?", inc.ID, EventInvestigationStarted).
		Order("created_at DESC").Limit(1).Pluck("created_at", &started)
	if len(started) == 1 {
		last = started[0]
	}
	if inc.LastRefireAt != nil && inc.LastRefireAt.After(last) {
		last = *inc.LastRefireAt
	}
	if since := time.Since(last); since < s.cfg.RefireCooldown {
		ago := "才过了 " + humanDuration(since)
		if since < time.Minute {
			ago = "不到 1 分钟"
		}
		return false, fmt.Sprintf("距上次调查%s，同一故障每 %s最多自动调查一次，%s",
			ago, humanDuration(s.cfg.RefireCooldown), manual)
	}
	return true, ""
}

// humanDuration 把时长写成“3 小时 20 分钟”“15 分钟”这样。
func humanDuration(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	switch {
	case m < 1:
		return "不到 1 分钟"
	case m < 60:
		return fmt.Sprintf("%d 分钟", m)
	case m%60 == 0:
		return fmt.Sprintf("%d 小时", m/60)
	default:
		return fmt.Sprintf("%d 小时 %d 分钟", m/60, m%60)
	}
}

// markAlertResolved 告警系统报告一条告警的指标恢复。故障下的告警全都恢复了，故障才标“告警已恢复”；
// 故障仍是“未解决”，等人确认原因。
func (s *Service) markAlertResolved(ctx context.Context, ra *RelatedAlert, a alerting.Alert) error {
	if ra.AlertStatus == alerting.StatusResolved {
		return nil // 重复的恢复通知
	}
	resolvedAt := time.Now()
	if a.EndsAt != nil {
		resolvedAt = *a.EndsAt
	}
	if err := s.db.WithContext(ctx).Model(ra).Updates(map[string]any{
		"alert_status": alerting.StatusResolved, "alert_resolved_at": resolvedAt, "last_seen_at": time.Now(),
	}).Error; err != nil {
		return err
	}
	var firing int64
	s.db.WithContext(ctx).Model(&RelatedAlert{}).
		Where("incident_id = ? AND alert_status <> ?", ra.IncidentID, alerting.StatusResolved).Count(&firing)
	if firing > 0 {
		s.addEvent(ctx, ra.IncidentID, EventAlertRecovered, fmt.Sprintf("告警 %s 已恢复（这条故障还有 %d 条告警在报）", ra.AlertName, firing))
		return s.db.WithContext(ctx).Model(&Incident{ID: ra.IncidentID}).Update("last_seen_at", time.Now()).Error
	}
	msg := "告警系统报告指标已恢复。故障原因确认后请点“解决”并填写原因。"
	var count int64
	s.db.WithContext(ctx).Model(&RelatedAlert{}).Where("incident_id = ?", ra.IncidentID).Count(&count)
	if count > 1 {
		msg = fmt.Sprintf("这条故障的 %d 条告警都已恢复。故障原因确认后请点“解决”并填写原因。", count)
	}
	s.addEvent(ctx, ra.IncidentID, EventAlertResolved, msg)
	return s.db.WithContext(ctx).Model(&Incident{ID: ra.IncidentID}).Updates(map[string]any{
		"alert_status": alerting.StatusResolved, "alert_resolved_at": resolvedAt, "last_seen_at": time.Now(),
	}).Error
}

// Investigate 人工触发（重新）调查。正在调查时不重复排队。by 是点按钮的人。
// 人点的调查不看内置任务暂停没有、也不受每天上限（人决定要查就查）。
func (s *Service) Investigate(ctx context.Context, id uint, by string) (*Incident, error) {
	inc, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if inc.Status != StatusOpen {
		return inc, errors.New("这条故障已经解决了，不再调查；同样的告警再次发生会新建一条故障")
	}
	if inc.Investigation == InvestigationRunning || inc.Investigation == InvestigationPending {
		return inc, errors.New("这条故障已经在调查或排队中")
	}
	if err := s.db.WithContext(ctx).Model(inc).Updates(map[string]any{
		"investigation": InvestigationPending, "investigation_error": "",
	}).Error; err != nil {
		return nil, err
	}
	inc.Investigation = InvestigationPending
	s.enqueue(ctx, inc.ID, ReasonManual, by, 0)
	return inc, nil
}

// investigate 自动调查一条故障：在它的调查会话里向 Agent 提问（带上限），保存结论，再通知负责人。
// reason 是这次为什么调查（新故障为空，见 ReasonRefire / ReasonManual），by 是点按钮的人。
// 接了任务服务时，先问内置任务“新故障自动调查”能不能调查、用多大的上限，并在任务页记一条运行。
func (s *Service) investigate(ctx context.Context, id uint, reason, by string) {
	inc, err := s.get(ctx, id)
	// 已解决、已经调查完（例如重复的任务）的不再调查。
	if err != nil || inc.Status != StatusOpen ||
		(inc.Investigation != InvestigationPending && inc.Investigation != InvestigationRunning) {
		return
	}
	scope := inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}
	var before int64
	s.db.WithContext(ctx).Model(&Event{}).Where("incident_id = ? AND kind = ?", inc.ID, EventInvestigationStarted).Count(&before)
	run := investigationRun{Round: int(before) + 1, Reason: reason, By: by, seen: s.lastEvent(ctx, inc.ID)}
	alerts, _ := s.alertsOf(ctx, inc.ID)

	limits, timeout := s.cfg.Limits, s.cfg.Timeout
	var runID uint
	if s.tasks != nil {
		detail := fmt.Sprintf("故障 #%d：%s", inc.ID, run.label())
		if reason == ReasonManual && by != "" {
			detail = fmt.Sprintf("故障 #%d：%s 在故障页面点了调查（%s）", inc.ID, operatorName(by), run.label())
		}
		plan, err := s.tasks.BeginInvestigation(ctx, scope, s.incidentEvent(inc, alerts, eventKindFor(reason)), detail, reason == ReasonManual, by)
		switch {
		case err != nil:
			log.Printf("故障 #%d：读内置任务失败（按配置的上限调查）：%v", inc.ID, err)
		case !plan.Allowed:
			s.db.WithContext(ctx).Model(inc).Updates(map[string]any{"investigation": InvestigationSkipped, "investigation_error": ""})
			s.addEvent(ctx, inc.ID, EventInvestigationSkipped, plan.Reason)
			return
		default:
			limits, timeout, runID = plan.Limits, plan.Timeout, plan.RunID
		}
	}

	if inc.ConversationID == 0 {
		conv, err := s.asker.CreateIncidentConversation(ctx, scope, fmt.Sprintf("故障 #%d：%s", inc.ID, inc.Title))
		if err != nil {
			err = fmt.Errorf("新建调查会话失败: %w", err)
			if s.tasks != nil {
				s.tasks.FinishInvestigation(ctx, runID, 0, nil, 0, err)
			}
			s.finishInvestigation(ctx, inc, run, "", nil, err)
			return
		}
		inc.ConversationID = conv.ID
		s.db.WithContext(ctx).Model(inc).Update("conversation_id", conv.ID)
	}
	s.db.WithContext(ctx).Model(inc).Update("investigation", InvestigationRunning)
	// 本地模型不限 token、不按时长掐断（跑得久只提醒），轮数照常；外部模型三项上限都生效。
	local := s.asker.UsesLocalModel(ctx, inc.ConversationID)
	s.addEvent(ctx, inc.ID, EventInvestigationStarted, "开始"+run.label()+"："+limitsText(limits, timeout, local))
	// 准备期间（问内置任务、建会话）可能又归并进来告警，再读一次，这次就带上它们。先记时间线到哪了、再读告警：
	// 正好在这中间进来的最多多查一次，不会漏。
	run.seen = s.lastEvent(ctx, inc.ID)
	if fresh, err := s.get(ctx, inc.ID); err == nil {
		inc = fresh
	}
	if latest, err := s.alertsOf(ctx, inc.ID); err == nil {
		alerts = latest
	}

	runCtx, cancel := agent.WithTimeLimit(ctx, timeout, local)
	defer cancel()
	// 按告警名学工具习惯：这些告警以前的调查答复引用过的工具，这次开头就带上（toolhabit 包）
	runCtx = toolhabit.WithKeys(runCtx, alertKeys(inc, alerts)...)
	question := buildQuestion(inc, alerts, run, s.location(scope))
	calls := 0
	sink := func(e event.Event) {
		if e.Type == event.TypeDone {
			if d, ok := e.Data.(event.Done); ok {
				calls = d.Calls
			}
		}
	}
	reply, runErr := s.asker.AskWithLimits(runCtx, inc.ConversationID, question, sink, limits)
	runErr = agent.TimeLimitError(runCtx, runErr)
	if s.tasks != nil {
		taskErr := runErr
		if taskErr == nil && reply != nil && reply.Error != "" {
			taskErr = errors.New(reply.Error)
		}
		s.tasks.FinishInvestigation(ctx, runID, inc.ConversationID, reply, calls, taskErr)
	}
	answer := ""
	var sources *evidence.SourceReport
	if reply != nil {
		answer, sources, run.seenBy = reply.Content, reply.Sources, reply.SeenBy
	}
	if runErr == nil && reply != nil && reply.Error != "" {
		runErr = errors.New(reply.Error)
	}
	s.finishInvestigation(ctx, inc, run, answer, sources, runErr)
}

// limitsText 是时间线上写的这次调查的上限：“最多 12 轮、300000 token、10 分钟”；token 上限留空时写“不限 token”。
func limitsText(l agent.Limits, timeout time.Duration, local bool) string {
	if local {
		return fmt.Sprintf("最多 %d 轮（本地模型：不限 token、不按时长掐断，跑得久会提醒）", l.MaxIterations)
	}
	usage := "不限 token"
	if l.MaxTokens > 0 {
		usage = fmt.Sprintf("%d token", l.MaxTokens)
	}
	return fmt.Sprintf("最多 %d 轮、%s、%.4g 分钟", l.MaxIterations, usage, timeout.Minutes())
}

// alertKeys 是这条故障下全部告警名对应的“同类问题”（toolhabit.AlertKey），去重。
func alertKeys(inc *Incident, alerts []RelatedAlert) []string {
	seen := map[string]bool{}
	var keys []string
	add := func(name string) {
		if name = strings.TrimSpace(name); name != "" && !seen[name] {
			seen[name] = true
			keys = append(keys, toolhabit.AlertKey(name))
		}
	}
	add(inc.AlertName)
	for _, a := range alerts {
		add(a.AlertName)
	}
	return keys
}

// finishInvestigation 保存调查结果并通知负责人（调查失败也通知，负责人至少要知道出了告警）。
// sources 是结论引用的来源，跟着结论一起发出去。
func (s *Service) finishInvestigation(ctx context.Context, inc *Incident, run investigationRun, answer string, sources *evidence.SourceReport, runErr error) {
	updates := map[string]any{"summary": answer, "investigation": InvestigationDone, "investigation_error": ""}
	if runErr != nil {
		updates["investigation"] = InvestigationFailed
		updates["investigation_error"] = runErr.Error()
		s.addEvent(ctx, inc.ID, EventInvestigationFailed, "自动调查出错："+agent.ErrorSummary(runErr.Error()))
	} else {
		s.addEvent(ctx, inc.ID, EventInvestigationDone, "自动调查完成")
	}
	s.db.WithContext(ctx).Model(inc).Updates(updates)
	// 调查期间被人合并到了别的故障：结论留在这条故障上，不再发通知（告警已经挪到那条故障下）。
	if fresh, err := s.get(ctx, inc.ID); err == nil && fresh.MergedInto != nil {
		s.addEvent(ctx, inc.ID, EventNotifyFailed, fmt.Sprintf("调查期间这条故障被合并到了 #%d，不再发通知", *fresh.MergedInto))
		return
	} else if err == nil {
		inc = fresh
	}
	// 调查期间来了更严重的告警，没赶上这次：再查一次。先排队再发通知，发通知慢的时候页面上也看得到“排队中”。
	// 从读告警那时算起：没走到“开始调查”就失败的（例如环境刚被删掉），之前升高的那次不会让它一直重来。
	if s.escalatedSince(ctx, inc.ID, run.seen) {
		s.requeue(ctx, inc.ID, ReasonEscalated, 0)
	}
	s.notify(ctx, inc, notify.EventInvestigated, run, sources)
}

// notifyEscalated 在后台通知“这条故障的级别升高了”。走“新故障”的通知规则：要的是同一批马上得知道的人。
// from 是原来的级别，next 是接下来怎么办（重新调查、一起调查、为什么不调查）。
func (s *Service) notifyEscalated(ctx context.Context, inc Incident, from, next string) {
	bg := context.WithoutCancel(ctx)
	background.Go(bg, "发故障级别升高的通知", func() {
		s.notify(bg, &inc, notify.EventNew, investigationRun{Round: 1, Reason: ReasonEscalated, From: from, Next: next}, nil)
	})
}

// notifyLater 在后台发通知（新故障、已解决）：不让收告警、点“解决”的请求等着发消息。
// skipped 是新故障没有自动调查的原因（会调查时为空）。
func (s *Service) notifyLater(ctx context.Context, inc Incident, event, skipped string) {
	bg := context.WithoutCancel(ctx)
	background.Go(bg, "发故障通知", func() { s.notify(bg, &inc, event, investigationRun{Round: 1, Skipped: skipped}, nil) })
}

// notify 按环境的通知规则发通知，每个渠道的结果记在时间线上。
// “调查完成”还要记在故障上（notified_at / notify_error，列表和详情里显示）；没有规则时也记一笔，提醒去配置。
// 新故障、已解决没有规则就不发，也不记。
func (s *Service) notify(ctx context.Context, inc *Incident, event string, run investigationRun, sources *evidence.SourceReport) {
	scope := inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}
	what := eventName[event]
	escalated := event == notify.EventNew && run.Reason == ReasonEscalated
	if escalated {
		what = "级别升高"
	}
	if s.notifier == nil {
		if event == notify.EventInvestigated {
			problem := "没有配置通知，没有发送"
			s.addEvent(ctx, inc.ID, EventNotifyFailed, problem)
			s.db.WithContext(ctx).Model(inc).Update("notify_error", problem)
		}
		return
	}

	alerts, _ := s.alertsOf(ctx, inc.ID)
	notice := Notice{Scope: scope, Incident: *inc, Alerts: alerts, Sources: sources, Link: s.noticeLink(ctx, inc.ID), Round: run.Round, Reason: run.Reason, From: run.From, Next: run.Next, Skipped: run.Skipped}
	if project, err := s.inventory.Project(scope.ProjectID); err == nil {
		notice.ProjectName = project.Name
	}
	if env, err := s.inventory.Environment(scope); err == nil {
		notice.EnvironmentName = env.Name
		notice.Location, _ = time.LoadLocation(env.Timezone)
	}
	sendCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	message := buildMessage(event, notice)
	// 有人在页面上点的调查：只发给勾了“手动调查完成”的规则（点的人就在页面上看着结论，默认不往群里发）。
	manual := event == notify.EventInvestigated && run.Reason == ReasonManual
	if manual {
		message.RuleEvent = notify.EventInvestigatedManual
		what = "手动调查完成"
	}
	deliveries := s.notifier.Dispatch(sendCtx, scope.ProjectID, scope.Environment, message)
	if event == notify.EventInvestigated {
		s.remindInvestigated(ctx, inc, run, what, message, deliveries)
	}

	if len(deliveries) == 0 {
		if escalated {
			s.addEvent(ctx, inc.ID, EventNotifySkipped,
				"级别升高：通知规则里没有勾“新故障”，没有发通知（要发的话在 资源管理 › 环境 › 通知规则 里勾上）")
			return
		}
		if manual {
			// 这是按规则不发，不是出错：只在时间线上记一笔，不改故障上的通知状态（之前自动调查发过的照旧显示）。
			s.addEvent(ctx, inc.ID, EventNotifySkipped,
				"手动调查完成：通知规则里没有勾“手动调查完成”，没有往外发通知（要发的话在 资源管理 › 环境 › 通知规则 里勾上）")
			return
		}
		if event == notify.EventInvestigated {
			problem := "这个环境没有设置“调查完成”的通知规则（资源管理 › 环境 › 通知规则），没有往外发通知"
			s.addEvent(ctx, inc.ID, EventNotifyFailed, problem)
			s.db.WithContext(ctx).Model(inc).Update("notify_error", problem)
		}
		return
	}
	var sent, failed []string
	for _, d := range deliveries {
		if d.OK() {
			sent = append(sent, d.Label())
		} else {
			failed = append(failed, d.Label()+"："+d.Error)
		}
	}
	if len(sent) > 0 {
		s.addEvent(ctx, inc.ID, EventNotified, fmt.Sprintf("已通知（%s）：%s", what, strings.Join(sent, "；")))
	}
	for _, f := range failed {
		s.addEvent(ctx, inc.ID, EventNotifyFailed, fmt.Sprintf("通知失败（%s）：%s", what, f))
	}
	if event != notify.EventInvestigated {
		return
	}
	updates := map[string]any{"notify_error": ""}
	if len(failed) > 0 {
		updates["notify_error"] = "通知失败：" + strings.Join(failed, "；")
	}
	if len(sent) > 0 {
		updates["notified_at"] = time.Now()
	}
	s.db.WithContext(ctx).Model(inc).Updates(updates)
}

// remindInvestigated 把“调查完成”也放进网页提醒，不看通知规则：飞书、邮件叫的是负责人，网页提醒给可能漏看的人（docs/design/30）。
// 人点的调查只提醒他，他一直看着就不用；自动调查没有提问的人，提醒所有登录的人。规则已经发到网页提醒的（sent）不再重复。
func (s *Service) remindInvestigated(ctx context.Context, inc *Incident, run investigationRun, what string, m notify.Message, sent []notify.Delivery) {
	if slices.ContainsFunc(sent, func(d notify.Delivery) bool { return d.Kind == notify.KindInbox && d.OK() }) {
		return
	}
	user, who := "", "所有登录的人"
	if run.Reason == ReasonManual && run.By != "" && !access.IsScript(run.By) {
		if slices.Contains(run.seenBy, run.By) {
			return
		}
		user, who = run.By, run.By
	}
	left, err := s.notifier.Remind(ctx, inc.ProjectID, inc.Environment, user, m)
	if err != nil {
		log.Printf("故障 #%d：留网页提醒失败：%v", inc.ID, err)
	}
	if left {
		s.addEvent(ctx, inc.ID, EventNotified, fmt.Sprintf("已通知（%s）：网页提醒 → %s", what, who))
	}
}

// RemindAsker 在网页提醒里告诉提问的人：故障页里他追问的答完了，或者有询问卡片在等他回答（chat.SetUnseenHook，他不在页面上时才来）。
func (s *Service) RemindAsker(ctx context.Context, u chat.Unseen) {
	if s.notifier == nil {
		return
	}
	var inc Incident
	err := s.db.WithContext(ctx).Where("conversation_id = ?", u.ConversationID).Take(&inc).Error
	if err == nil {
		_, err = s.notifier.Remind(ctx, inc.ProjectID, inc.Environment, u.User, notify.Followup{
			Subject: fmt.Sprintf("故障 #%d", inc.ID), Name: displayTitle(inc), Route: fmt.Sprintf("#/incidents/%d", inc.ID),
			Question: u.Question, Answer: u.Answer, Error: agent.ErrorSummary(u.Error),
		}.Message())
	}
	if err != nil {
		log.Printf("会话 #%d 的追问答完了，网页提醒没留成：%v", u.ConversationID, err)
	}
}

// ResolveRequest 是人工解决故障时填写的内容。
type ResolveRequest struct {
	RootCause  string // 故障原因，必须填写
	ResolvedBy string
	// MakeDraft 为 true 时，同时在知识库“故障复盘”目录里生成一篇草稿（审核后才会被检索到）。
	MakeDraft bool
}

// leaveQueue 是故障解决、合并时“调查状态”怎么变：还在排队的不会再查了，查过一次的算已调查，没查过的算没有调查；
// 其他状态不变（正在调查的让它查完）。
var leaveQueue = gorm.Expr(`CASE WHEN investigation <> 'pending' THEN investigation WHEN summary <> '' THEN 'done' ELSE 'skipped' END`)

// Resolve 人工确认原因，把故障标记为已解决（进入历史记录）。原因必须填写。
func (s *Service) Resolve(ctx context.Context, id uint, req ResolveRequest) (*Incident, error) {
	rootCause := strings.TrimSpace(req.RootCause)
	if utf8.RuneCountInString(rootCause) < 2 {
		return nil, errors.New("请填写故障原因（至少 2 个字），方便以后遇到同样的问题时参考")
	}
	if utf8.RuneCountInString(rootCause) > 5000 {
		return nil, errors.New("故障原因最多 5000 字")
	}
	inc, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if inc.Status == StatusResolved {
		return nil, errors.New("这条故障已经解决过了")
	}
	now := time.Now()
	resolvedBy := strings.TrimSpace(req.ResolvedBy)
	if resolvedBy == "" {
		resolvedBy = "网页用户"
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(inc).Updates(map[string]any{
			"status": StatusResolved, "root_cause": rootCause, "resolved_by": resolvedBy, "resolved_at": now,
			"investigation": leaveQueue,
		}).Error; err != nil {
			return err
		}
		// 故障解决后它的告警不再占着“未解决”的位置：同一告警再来会建新故障。
		return tx.Model(&RelatedAlert{}).Where("incident_id = ?", inc.ID).Update("active", false).Error
	})
	if err != nil {
		return nil, fmt.Errorf("保存失败: %w", err)
	}
	s.addEvent(ctx, inc.ID, EventResolved, fmt.Sprintf("%s 确认原因并解决：%s", resolvedBy, truncate(rootCause, 200)))
	resolved := *inc
	resolved.Status, resolved.RootCause, resolved.ResolvedBy, resolved.ResolvedAt = StatusResolved, rootCause, resolvedBy, &now
	s.notifyLater(ctx, resolved, notify.EventResolved, "")
	if resolved.MergedInto == nil {
		s.emit(ctx, &resolved, task.EventIncidentResolved, 0)
	}
	if req.MakeDraft && s.draftsReady(ctx) {
		// 生成草稿失败不影响“已解决”，时间线上记一笔，之后可以在详情里再点“沉淀到知识库”。
		if _, err := s.MakeDraft(ctx, id, resolvedBy); err != nil {
			s.addEvent(ctx, inc.ID, EventDraftFailed, "生成知识库草稿失败："+err.Error())
		}
	}
	return s.get(ctx, id)
}

// draftsReady 说明能不能生成复盘草稿：草稿写进自家知识库平台，没接（或只接了别人的知识库）时不能。
// 解决故障时勾了“生成复盘草稿”但没接自家知识库，就跳过，不在时间线上记一条“失败”。
func (s *Service) draftsReady(ctx context.Context) bool {
	if s.cfg.Drafts == nil {
		return false
	}
	if c, ok := s.cfg.Drafts.(interface{ Configured(context.Context) bool }); ok {
		return c.Configured(ctx)
	}
	return true
}

// MakeDraft 把已解决的故障写成知识库草稿，返回草稿的文档 ID。已经生成过就不重复生成。
func (s *Service) MakeDraft(ctx context.Context, id uint, by string) (*Incident, error) {
	if !s.draftsReady(ctx) {
		return nil, errors.New("复盘草稿要写进 SimpleOps 知识库：先在“设定 › 知识库”接上自家知识库平台")
	}
	inc, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	if inc.Status != StatusResolved {
		return nil, errors.New("故障解决（填写原因）之后才能沉淀到知识库")
	}
	if inc.KBDocumentID != nil {
		return nil, fmt.Errorf("已经生成过知识库草稿（文档 #%d）", *inc.KBDocumentID)
	}
	content := buildDraft(inc, s.location(inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}), s.link(inc.ID))
	docID, err := s.cfg.Drafts.CreateIncidentDraft(ctx, inc.ProjectID, inc.Environment, "故障复盘："+inc.Title, content,
		fmt.Sprintf("incident:%d", inc.ID), by)
	if err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Model(inc).Update("kb_document_id", docID).Error; err != nil {
		return nil, err
	}
	s.addEvent(ctx, inc.ID, EventDraftCreated, fmt.Sprintf("已在知识库“故障复盘”目录生成草稿（文档 #%d），审核发布后才会被检索到", docID))
	return s.get(ctx, id)
}

// ListFilter 是故障列表的筛选条件。
type ListFilter struct {
	Scope  inventory.Scope
	Status string // open / resolved，空表示全部
	Query  string // 按标题、告警名、对象模糊搜索；“#12”“12”也按故障编号找
	Limit  int    // 一次最多几条，默认 200、最多 500
	Offset int    // 跳过前面几条（分页）
}

// List 列出故障，最近有动静的在前；同时返回符合条件的一共有几条（列表只是其中一页）。
func (s *Service) List(ctx context.Context, f ListFilter) ([]Incident, int64, error) {
	q := s.db.WithContext(ctx).Model(&Incident{}).Where("project_id = ? AND environment = ?", f.Scope.ProjectID, f.Scope.Environment)
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if kw := strings.TrimSpace(f.Query); kw != "" {
		like := "%" + kw + "%"
		// “#12”“12”这样的编号直接按故障号找（邮件标题里有编号）
		if id, err := strconv.ParseUint(strings.TrimPrefix(kw, "#"), 10, 32); err == nil {
			q = q.Where("id = ? OR title ILIKE ? OR alert_name ILIKE ? OR target ILIKE ?", id, like, like, like)
		} else {
			q = q.Where("title ILIKE ? OR alert_name ILIKE ? OR target ILIKE ? OR root_cause ILIKE ?", like, like, like, like)
		}
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	var total int64
	if err := q.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	// 时间一样的按编号排，翻页时不会重复或漏掉。
	order := "last_seen_at DESC, id DESC"
	if f.Status == StatusResolved {
		order = "resolved_at DESC, id DESC"
	}
	list := []Incident{}
	err := q.Session(&gorm.Session{}).Order(order).Limit(f.Limit).Offset(max(f.Offset, 0)).Find(&list).Error
	return list, total, err
}

// Detail 是故障详情：故障本身、关联告警和时间线。
type Detail struct {
	Incident
	Alerts []RelatedAlert `json:"alerts"`
	Events []Event        `json:"events"`
}

// Get 返回故障详情。
func (s *Service) Get(ctx context.Context, id uint) (*Detail, error) {
	inc, err := s.get(ctx, id)
	if err != nil {
		return nil, err
	}
	events := []Event{}
	s.db.WithContext(ctx).Where("incident_id = ?", id).Order("id").Find(&events)
	alerts, err := s.alertsOf(ctx, id)
	if err != nil {
		return nil, err
	}
	return &Detail{Incident: *inc, Alerts: alerts, Events: events}, nil
}

func (s *Service) get(ctx context.Context, id uint) (*Incident, error) {
	var inc Incident
	if err := s.db.WithContext(ctx).First(&inc, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &inc, nil
}

func (s *Service) addEvent(ctx context.Context, incidentID uint, kind, message string) {
	if err := s.db.WithContext(ctx).Create(&Event{IncidentID: incidentID, Kind: kind, Message: message}).Error; err != nil {
		log.Printf("故障 #%d：记录事件失败：%v", incidentID, err)
	}
}

// location 返回环境的时区，找不到时用服务器本地时区。
func (s *Service) location(scope inventory.Scope) *time.Location {
	if loc, err := s.inventory.Location(scope); err == nil {
		return loc
	}
	return time.Local
}

// LinkSwitch 是 notify.Service 的“通知里带不带 SimpleOps 链接”（设定 › 通知）。
// 通知服务没实现它时（例如测试里的假通知）照旧按有没有 PublicURL 决定。
type LinkSwitch interface {
	IncludeLink(ctx context.Context) bool
}

// noticeLink 是通知里放的故障页面地址：“设定 › 通知”里没打开“通知里带 SimpleOps 链接”时为空
// （默认不带：外网、手机上打不开内网地址，也不把访问地址发出去）。复盘草稿等站内用途仍用 link。
func (s *Service) noticeLink(ctx context.Context, id uint) string {
	if sw, ok := s.notifier.(LinkSwitch); ok && !sw.IncludeLink(ctx) {
		return ""
	}
	return s.link(id)
}

// link 返回故障页面的完整地址，没有配置 PublicURL 时为空。
func (s *Service) link(id uint) string {
	if s.cfg.PublicURL == "" {
		return ""
	}
	return fmt.Sprintf("%s/#/incidents/%d", strings.TrimRight(s.cfg.PublicURL, "/"), id)
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

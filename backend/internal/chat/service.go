package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/background"
	"github.com/zed123-hub/simpleops-agent/internal/capability"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/filestore"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/toolhabit"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// ErrNotFound 表示会话不存在（或者不是调用者能用的，见 actor.go）。
var ErrNotFound = errors.New("会话不存在")

// Service 提供会话的创建、查询和提问。
type Service struct {
	db        *gorm.DB
	inventory *inventory.Inventory
	runner    *agent.Runner
	toolDeps  tools.Deps
	limits    agent.Limits // 每轮的上限；网页会话有人看着，传零值表示不限
	settings  Settings
	opts      Options
	memory    MemoryConfig
	files     *filestore.Store // 附件原件（attachments.go）

	turns *turnRegistry // 进行中的回答（turns.go）
	gate  *gate         // 全局同时回答的名额（gate.go）

	baseMu  sync.Mutex
	baseCtx context.Context // 服务的生命周期：后台回答从它派生，服务停止时一起取消

	foldMu  sync.Mutex
	folding map[uint]bool // 正在压缩记忆的会话

	team teamSettings // 多 Agent 的设置（collab.go）

	unseen func(ctx context.Context, u Unseen) // 提问的人不在页面上时告诉他（unseen.go）；为空时不提醒
}

// Settings 是“设定”页面里影响每轮对话的配置。某一项为空表示不用这项功能（全部工具可用、没有技能、不记用量）。
type Settings struct {
	Capabilities *capability.Service // 工具开关
	Skills       *skill.Service      // 技能
	Usage        *usage.Service      // token 用量记录
}

// Options 是对话服务的运行参数（来自 config.yaml 的 agent 段）。
type Options struct {
	// Memory 是记忆的设置：最近原话留多少、摘要多长（memory.go）。
	Memory MemoryConfig
	// MaxConcurrentTurns 是全局同时进行的回答最多几个，多出来的排队（gate.go）。0 表示不限。
	MaxConcurrentTurns int
	// ToolResultTokens 是一次回答里工具结果累计超过多少 token 时，把较早的工具结果换成摘要（agent/compact.go）。0 表示不压缩。
	ToolResultTokens int
	// UnattendedToolResultTokens 是从头到尾没人看着的回答（任务、故障自动调查）用的同一个门槛，比 ToolResultTokens 小；0 表示不另设。
	UnattendedToolResultTokens int
	// Files 保存聊天附件的原件（和知识库共用一份，同一个文件只存一次）；为空时用 db 新建一个。
	Files *filestore.Store
	// Images 识别聊天里发的图片（chatvision）；为空时不收图片附件。
	Images ImageDescriber
	// Unwatched 是网页回答在页面关掉后（没人看着）的上限：轮数、token（token 只管外部模型）。
	// 有人看着时不限；页面关掉超过 unwatchedGrace 以后才生效（见 webLimits）。零值表示页面关了也不限。
	Unwatched agent.Limits
	// ToolCatalog 是按需带工具说明（rc.12，docs/design/29）：本轮 MCP 工具超过 Over 个时只给模型一份目录，
	// 开头最多带 Preload 个预选工具的完整说明。Over 为 0 表示一直全部带上。
	ToolCatalog ToolCatalogOptions
	// Habits 记下每类问题用了哪些工具，下次开头就带上（toolhabit 包）；为空时不学，只按技能预选。
	Habits     *toolhabit.Store
	UserMemory *usermemory.Service
}

// ToolCatalogOptions 是按需带工具说明的设置（config.yaml 的 agent.tool_catalog）。
type ToolCatalogOptions struct {
	Over    int
	Preload int
}

// unwatchedGrace 是页面断开多久才算“没人看着”。刷新页面、切到别的会话、网络抖一下都会短暂断开，不算关掉页面。
const unwatchedGrace = 60 * time.Second

// NewService 创建对话服务。limits 是每轮对话的上限，零值表示不限（网页会话就是这样，用户可以随时停止）。
func NewService(db *gorm.DB, inv *inventory.Inventory, runner *agent.Runner, toolDeps tools.Deps,
	opts Options, limits agent.Limits, settings Settings) *Service {
	files := opts.Files
	if files == nil {
		files = filestore.New(db, filestore.ChatAttachments)
	}
	return &Service{db: db, inventory: inv, runner: runner, toolDeps: toolDeps, files: files,
		limits: limits, settings: settings, opts: opts, memory: opts.Memory.withDefaults(),
		turns: newTurnRegistry(db), gate: newGate(opts.MaxConcurrentTurns),
		baseCtx: context.Background(), folding: map[uint]bool{}}
}

// SetMaxConcurrentTurns 改全局同时回答的上限，立即生效（设定 › 并发与重试，见 runsettings）。
func (s *Service) SetMaxConcurrentTurns(n int) { s.gate.setLimit(n) }

// AcquireSlot 领一个全局并发名额（和网页提问、故障调查共用），排队时阻塞。知识库图片理解每识别一张图领一次。
func (s *Service) AcquireSlot(ctx context.Context) (release func(), err error) {
	release, _, err = s.gate.acquire(ctx, nil)
	return release, err
}

// QueueStats 返回正在回答和排队的数量。
func (s *Service) QueueStats() (running, waiting int) { return s.gate.stats() }

// Start 在服务启动时调用：后台回答以 ctx 为生命周期（服务停止时一起取消，保存“已中断”的答复），
// 并定时收尾已经中断的回答（例如上次服务异常退出时留下的）。
func (s *Service) Start(ctx context.Context) {
	s.baseMu.Lock()
	s.baseCtx = ctx
	s.baseMu.Unlock()
	background.Go(ctx, "收尾中断的回答", func() { s.turns.sweep(ctx) })
	background.Go(ctx, "清理附件原件", func() { s.cleanFiles(ctx) })
}

// fileCleanInterval 是清理附件原件的间隔（没发出去超过 24 小时的附件、没人引用的原件）。
const fileCleanInterval = 6 * time.Hour

// cleanFiles 定时清理聊天附件的原件（以前由知识库的定期清理顺带做，知识库拆出去以后 Agent 自己做）。
func (s *Service) cleanFiles(ctx context.Context) {
	ticker := time.NewTicker(fileCleanInterval)
	defer ticker.Stop()
	for {
		if n, err := s.files.GC(ctx); err != nil && ctx.Err() == nil {
			log.Printf("清理附件原件失败：%v", err)
		} else if n > 0 {
			log.Printf("清理了 %d 个没人用的附件原件", n)
		}
		s.cleanTraces(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Wait 等本实例上的回答和后台任务保存完（服务停止时调用），最多等 timeout。
func (s *Service) Wait(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		s.turns.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		log.Printf("警告：还有回答没保存完，不再等待")
	}
}

// baseContext 返回服务的生命周期 context。
func (s *Service) baseContext() context.Context {
	s.baseMu.Lock()
	defer s.baseMu.Unlock()
	return s.baseCtx
}

// stoppedNote 是有人点了“停止”时附在答复后面的说明。
const stoppedNote = "> 已手动停止。下面的来源是停止前已经查到的结果。"

// interruptedNote 是服务停止、重启时附在答复后面的说明。
const interruptedNote = "> 服务正在停止或重启，这次回答被中断。下面的来源是中断前已经查到的结果，可以重新提问。"

// StartTurn 网页提问：占住会话、保存问题，然后在后台回答，立即返回。
// 之后用 Subscribe 看进度（可以随时断开、重新订阅），用 Stop 停止。
// 会话正在回答上一个问题时返回 ErrTurnRunning。attachmentIDs 是随问题发送的附件（先用 UploadAttachment 传好）。
func (s *Service) StartTurn(ctx context.Context, a Actor, conversationID uint, question string, attachmentIDs ...uint) (*TurnState, error) {
	t, err := s.startTurn(ctx, a, conversationID, question, AskOptions{AttachmentIDs: attachmentIDs}, nil)
	if err != nil {
		return nil, err
	}
	return t.state(), nil
}

// StartAndSubscribe 网页提问用：开始回答，并在回答开始跑之前就订阅好进度。
// 这样即使回答很快就结束（例如模型立刻报错），这个连接也一定能收到 done，不会扑空。
func (s *Service) StartAndSubscribe(ctx context.Context, a Actor, conversationID uint, question string, opts AskOptions) (
	[]event.Event, <-chan event.Event, func(), error) {
	var (
		snapshot    []event.Event
		events      <-chan event.Event
		unsubscribe func()
	)
	_, err := s.startTurn(ctx, a, conversationID, question, opts, func(t *liveTurn) {
		snapshot, events, unsubscribe, _ = t.subscribe(t.askedBy, true) // 提问的人自己在看；刚登记、还没开始跑，不会失败
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return snapshot, events, unsubscribe, nil
}

// AskOptions 是网页提问时除了问题以外的选项。
type AskOptions struct {
	// AttachmentIDs 是随问题发送的附件（先用 UploadAttachment 传好）。
	AttachmentIDs []uint
	// ForceKnowledge 表示第一步必须检索知识库：用户点了答复下面的“查知识库再答”。
	ForceKnowledge bool
	// Continue 表示用户点了阶段性答复下面的“接着查”：从上次存的进度接着走，查过的不重查（collab.go）。
	Continue bool
	// RestartAgent 是用户点进之前问题里的一个子 Agent 直接对它说话（例如 "m42/A1"）：这一轮一开始就按上次的进度重启它。
	RestartAgent string
}

// startTurn 占住会话、保存问题（并把附件绑定到这条提问上），然后在后台回答。beforeRun 在回答开始跑之前调用（可以为 nil）。
func (s *Service) startTurn(ctx context.Context, a Actor, conversationID uint, question string, opts AskOptions,
	beforeRun func(*liveTurn)) (*liveTurn, error) {
	attachmentIDs := opts.AttachmentIDs
	question = strings.TrimSpace(question)
	if question == "" && len(attachmentIDs) > 0 {
		question = attachmentOnlyQuestion // 只发了附件、没写问题
	}
	if question == "" {
		return nil, errors.New("问题不能为空")
	}
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	if err := s.checkAttachments(ctx, a, conv, attachmentIDs); err != nil {
		return nil, err
	}
	if opts.Continue { // 先确认有进度可以接着查，没有就不占会话
		if _, err := s.loadCheckpoint(ctx, conv.ID); err != nil {
			return nil, err
		}
	}
	turnCtx, cancel := context.WithCancelCause(s.baseContext())
	// 网页回答有人看着：回答途中能插话、回答询问卡片、对子 Agent 说话（collab.go）
	t, msg, err := s.turns.begin(ctx, conv, a, question, attachmentIDs, cancel, agent.NewLive())
	if err != nil {
		cancel(nil)
		return nil, err
	}
	s.renameIfNew(ctx, conv, question)
	t.forceKnowledge = opts.ForceKnowledge
	t.resume, t.restartRef = opts.Continue, opts.RestartAgent
	if ref := opts.RestartAgent; ref != "" {
		// 提问上记下是对哪个子 Agent 说的（页面显示“→ 对「查 db01」说”）。开始回答前就记好，页面接着看这一轮时读得到
		to := ref
		if p, err := s.priorAgent(ctx, conv.ID, ref); err == nil {
			to = strings.TrimSpace(ref + " " + p.Agent.Title)
		}
		if err := s.db.WithContext(ctx).Model(msg).Update("to_agent", to).Error; err != nil {
			log.Printf("会话 #%d：记下对哪个子 Agent 说的失败（不影响回答）：%v", conv.ID, err)
		}
	}
	if beforeRun != nil {
		beforeRun(t)
	}
	limits := s.webLimits(t)
	s.turns.wg.Add(1)
	background.Go(turnCtx, fmt.Sprintf("网页回答（会话 #%d）", conv.ID), func() {
		defer s.turns.wg.Done()
		defer cancel(nil)
		reply, _ := s.run(turnCtx, t, conv, msg, limits, nil) // 结果和错误都已经保存在答复里、推送给了页面
		s.tellAnswered(turnCtx, t, conv, reply)
	})
	return t, nil
}

// webLimits 返回网页回答的上限：有人看着时不限（只算能停止这一轮的人，见 liveTurn.subs）；
// 页面关掉超过 unwatchedGrace 以后按 opts.Unwatched 限，
// 到顶时给阶段性答复（agent.Limits.Unattended）。又有人打开看时，上限随之不再生效。
func (s *Service) webLimits(t *liveTurn) agent.Limits {
	u := s.opts.Unwatched
	if s.limits.AlwaysUnattended() || (u.MaxIterations <= 0 && u.MaxTokens <= 0) {
		return s.limits
	}
	limits := s.limits
	limits.MaxIterations, limits.MaxTokens = u.MaxIterations, u.MaxTokens
	limits.Unattended = func() bool { return t.unwatched(unwatchedGrace) }
	return limits
}

// teamWatched 告诉子 Agent 现在有没有人看着（agent.TeamOptions.Watched）。网页回答有人看着时子 Agent 不限步数、
// 消息条数和派活批数，和主管一样；页面关掉 unwatchedGrace 以后（和主管的上限同一个时刻，webLimits）
// 回到原来的上限。从头到尾没人看着的回答（任务、故障自动调查）返回 nil：子 Agent 一直按上限。
func teamWatched(t *liveTurn, unattended bool) func() bool {
	if unattended {
		return nil
	}
	return func() bool { return !t.unwatched(unwatchedGrace) }
}

// UsesLocalModel 告诉任务、故障调查、开发助手：这个会话这次会不会用本地模型（agent.ModelChoice.Local）。
// 本地模型跑得慢、不按 token 收钱，没人看着时不按时长掐断、也不限 token，只提醒；轮数上限照常。
func (s *Service) UsesLocalModel(ctx context.Context, conversationID uint) bool {
	var conv Conversation
	if err := s.db.WithContext(ctx).Select("id", "model_id").First(&conv, conversationID).Error; err != nil {
		return false
	}
	return s.runner.Pick(modelIDOf(&conv)).Local
}

// Ask 提问并等它答完（同步版本，测试和命令行工具用）。过程中的进度通过 sink 推送；返回保存好的助手消息。
func (s *Service) Ask(ctx context.Context, a Actor, conversationID uint, question string, sink event.Sink) (*Message, error) {
	return s.askAndWait(ctx, a, conversationID, question, sink, s.limits, false)
}

// AskWithLimits 以“自动调查”的身份提问并等它答完，本轮使用指定的上限。
// 没人看着的场景（例如收到告警后自动调查）用它，必须给出轮数上限（token 上限可以不设），到了上限给阶段性答复。
// 会话正好在回答别人的追问时，等它答完再问（直到 ctx 超时）。
func (s *Service) AskWithLimits(ctx context.Context, conversationID uint, question string, sink event.Sink, limits agent.Limits) (*Message, error) {
	limits.Background = true // 从头到尾没人看着：不管设没设上限，工具照样收紧、子 Agent 照样有上限
	return s.askAndWait(ctx, SystemActor, conversationID, question, sink, limits, true)
}

// askAndWait 在调用者的 goroutine 里跑完一个回答。wait 为 true 时，会话被占着就等。
func (s *Service) askAndWait(ctx context.Context, a Actor, conversationID uint, question string,
	sink event.Sink, limits agent.Limits, wait bool) (*Message, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return nil, errors.New("问题不能为空")
	}
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	turnCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	for {
		t, msg, err := s.turns.begin(ctx, conv, a, question, nil, cancel, nil)
		if err == nil {
			s.renameIfNew(ctx, conv, question)
			s.turns.wg.Add(1)
			defer s.turns.wg.Done()
			return s.run(turnCtx, t, conv, msg, limits, sink)
		}
		if !wait || !errors.Is(err, ErrTurnRunning) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("等会话空闲时超时：%w", ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
}

// Subscribe 订阅会话里进行中的回答：先返回到目前为止的全部进度事件，之后的事件从 channel 里来，
// 回答结束（推送 done 之后）channel 被关闭。不看了要调用返回的 unsubscribe。
// 没有进行中的回答返回 ErrNoTurn；回答在别的实例上返回 ErrTurnElsewhere。
func (s *Service) Subscribe(ctx context.Context, a Actor, conversationID uint) ([]event.Event, <-chan event.Event, func(), error) {
	if _, err := s.conversationFor(ctx, a, conversationID); err != nil {
		return nil, nil, nil, err
	}
	if t := s.turns.local(conversationID); t != nil {
		name, _ := a.askedBy()
		return t.subscribe(name, a.canStop(t.askedByID))
	}
	state, err := s.turns.state(ctx, conversationID)
	if err != nil {
		return nil, nil, nil, err
	}
	if state != nil {
		return nil, nil, nil, ErrTurnElsewhere
	}
	return nil, nil, nil, ErrNoTurn
}

// Stop 停止会话里进行中的回答（只能停自己问的，规则见 actor.go）。
// 停止后回答会把已经查到的证据保存成一条“已手动停止”的答复，订阅者照常收到 done。
func (s *Service) Stop(ctx context.Context, a Actor, conversationID uint) error {
	if _, err := s.conversationFor(ctx, a, conversationID); err != nil {
		return err
	}
	return s.turns.requestStop(ctx, a, conversationID)
}

// CurrentTurn 返回会话里进行中的回答，没有时返回 nil。
func (s *Service) CurrentTurn(ctx context.Context, a Actor, conversationID uint) (*TurnState, error) {
	if _, err := s.conversationFor(ctx, a, conversationID); err != nil {
		return nil, err
	}
	state, err := s.turns.state(ctx, conversationID)
	if state != nil {
		state.CanStop = a.canStop(state.AskedByID)
	}
	return state, err
}

// run 跑一个已经登记好的回答：排队、准备记忆和工具、运行 Agent、保存答复、结束登记。
// extra 是额外的事件接收者（自动调查、测试用），可以为 nil。
//
// 即使 Agent 中途失败，也会保存一条带错误原因和已有证据的助手消息，
// 让用户知道“查到了哪些、在哪一步失败了”。
func (s *Service) run(ctx context.Context, t *liveTurn, conv *Conversation, question *Message,
	limits agent.Limits, extra event.Sink) (*Message, error) {
	publish := func(e event.Event) {
		t.publish(e)
		if extra != nil {
			extra(e)
		}
	}
	// 回答期间定时写心跳、查看别的实例发来的停止请求。
	watchCtx, stopWatch := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWatch()
	go s.turns.watch(watchCtx, t)

	reply := &Message{ConversationID: conv.ID, Role: RoleAssistant}
	var choice agent.ModelChoice
	var spent agent.Usage
	var items []evidence.Evidence
	var skills []evidence.SkillUse
	var runErr error

	// 第 1 步：排队领名额（全局同时回答的数量有上限）。排队时被停止，就不开始了。
	release, _, err := s.gate.acquire(ctx, func(pos int) {
		publish(event.Event{Type: event.TypeQueued, Data: event.Queued{Position: pos}})
	})
	if err != nil {
		reply.Content = "> 还在排队时就停止了，没有开始回答。"
		return s.finish(ctx, t, conv, reply, choice, spent, nil, nil, err, publish)
	}
	// 卡片没人回答、别的活都干完、整轮停下来等人时先让出名额（agent.Live.Pause），等到回答再排队领回来
	slot := &pauseSlot{release: release}
	defer slot.releaseNow()
	if t.live != nil {
		asking := func() { s.tellAsking(ctx, t, conv) } // 提问的人不在页面上：提醒他有卡片在等他
		t.live.Asked, t.live.Pause = asking, s.livePause(ctx, slot, publish, asking)
		t.live.AllowCard = s.allowCard(t.askedByID)
	}
	s.turns.markRunning(ctx, t)

	// 第 2 步：本轮用会话选的模型（没选、或选的模型已删除时用默认模型），开始时定下来，中途换模型只影响下一轮。
	choice = s.runner.Pick(modelIDOf(conv))
	// 设定里指定了查询模型时，查的每一步用它，写结论还用 choice（agent/phased.go）。
	t.queryModel = s.runner.PickQuery(choice)
	publish(event.Event{Type: event.TypeStarted, Data: event.Started{
		ConversationID: conv.ID, Model: choice.Name, ModelID: choice.ID, AskedBy: t.askedBy}})
	// 上一轮之后压缩过会话：答复开头提示一次（folds.go）
	s.showCompaction(ctx, conv.ID, publish)

	// 第 3 步：准备项目环境、记忆（摘要 + 最近原话）、证据记录器和本轮工具（按资源管理里的工具开关和设定里的技能），运行 Agent。
	scope := inventory.Scope{ProjectID: conv.ProjectID, Environment: conv.Environment}
	recorder := evidence.NewRecorder()
	// 运行记录（谁派了谁、每次调用模型和工具、往来消息），回答中推给页面，答完存进 run_traces（collab.go）
	t.trace = agent.NewTrace(publish)
	// 点了“接着查”：上次的证据按原来的顺序先放回来，编号和上次一样
	var checkpoint *checkpointRow
	if t.resume {
		if cp, err := s.loadCheckpoint(ctx, conv.ID); err == nil {
			checkpoint = cp
			seedCheckpointEvidence(recorder, cp)
		}
	}
	var imageSteps []agent.Step
	var turnTools *tools.Toolset
	result, runErr := func() (result *agent.TurnResult, err error) {
		// 模型适配、工具、MCP 里哪里出了程序错误（panic）都只算这一轮出错：记下堆栈、照常保存答复，
		// 不能让整个服务退出（后台回答和自动调查都在单独的 goroutine 里跑）。
		// Eino 自己会把模型、工具节点里的 panic 变成带完整堆栈的错误，也一样只写日志、给页面一句短话。
		defer func() {
			if r := recover(); r != nil {
				log.Printf("会话 #%d：回答时程序出错（panic）：%v\n%s", conv.ID, r, debug.Stack())
				result, err = nil, errInternal
			} else if err != nil && strings.Contains(err.Error(), "panic error") {
				log.Printf("会话 #%d：回答时程序出错（panic）：%v", conv.ID, err)
				err = errInternal
			}
		}()
		project, env, err := s.lookupScope(scope)
		if err != nil {
			return nil, err
		}
		// 记忆：摘要、最近原话，以及最近几条答复引用过的资料（登记成本轮的证据，见 carry.go）。
		memory, history, err := s.memoryContext(ctx, conv, question.ID, recorder, s.recentBudget(choice))
		if err != nil {
			return nil, err
		}
		turn, skillPrompt, err := s.prepareTurn(ctx, conv, scope, question.Content, recorder)
		if err != nil {
			return nil, err
		}
		// 个人记忆：只在个人会话里、只用提问人自己的（usermemory.go）。小索引接在会话记忆后面，加上记一笔、查记忆两个工具。
		if t.memory = s.turnMemoryFor(ctx, conv, t, limits, question, publish); t.memory != nil {
			memory += t.memory.indexPrompt(ctx)
			t.memory.showConsolidation(ctx)
			turn.Memory = t.memory
		}
		// 从头到尾没人看着的回答（任务、故障自动调查）：联网查官方资料要在设定里单独允许，
		// 也只查自己的环境（任务打开了“允许查别的环境”时除外，见 tools/crossenv.go）。
		// 网页回答页面关了才有上限，问的人还是那个人，工具照旧。
		turn.Unattended = limits.AlwaysUnattended()
		turn.CrossEnv = limits.CrossEnv
		turn.Actor, turn.ConversationID = t.askedBy, conv.ID
		if turn.Actor == "" {
			turn.Actor = unattendedActor(conv.Kind)
		}
		// 本轮带的图片这时才识别，把问话交给图片理解模型重点看；每张图是一个“识别图片”步骤。
		imageSteps = s.describeTurnImages(ctx, conv, question, publish)
		// 本轮附件的内容接在问题后面，会话里全部附件列进系统提示词，模型可以用 read_attachment 读。
		questionText, attachments, docs, err := s.attachmentContext(ctx, conv, question, recorder)
		if err != nil {
			return nil, err
		}
		turn.Attachments = docs
		turnTools, err = tools.Build(ctx, s.toolDeps, turn)
		if err != nil {
			return nil, err
		}
		// 接的 MCP 工具多时只给模型一份目录，开头带上技能里提到的、按过去同类问题学到的工具（toolhabits.go）
		s.useToolCatalog(ctx, conv.ID, scope, turnTools)
		attachmentOnly := question.Content == attachmentOnlyQuestion
		if attachmentOnly {
			// 只发了附件：当新话题，先说附件是什么、问要做什么
			questionText = attachmentOnlyNote + strings.TrimPrefix(questionText, attachmentOnlyQuestion)
		}
		// 答复的语言：有人提问时跟着提问的语言走（界面语言只在看不出时兜底）；没人提问时按环境的设定。
		language := agent.AnswerLanguage{Language: t.language, FollowQuestion: !turn.Unattended}
		if turn.Unattended {
			language.Language = env.AnswerLanguage
		}
		probe := s.probeKnowledge(ctx, scope, question.Content, turnTools.Knowledge)
		input := agent.TurnInput{
			Project: project, Env: env, Scope: scope,
			History: history, Question: questionText, Tools: turnTools, Skills: skillPrompt, Limits: limits, Model: choice,
			QueryModel:  t.queryModel,
			Attachments: attachments,
			Knowledge:   probe.hint(),
			Memory:      memory, ToolResultTokens: s.toolResultTokens(turn.Unattended),
			Language: language,
			Team:     s.teamOptions(ctx, conv, question, t.restartRef, t.askedBy),
			Live:     t.live, Trace: t.trace, Recorder: recorder,
		}
		input.Team.Watched = teamWatched(t, turn.Unattended)
		if checkpoint != nil {
			input.Resume = &checkpoint.Checkpoint
		}
		// 有迹象要查知识库 / 官方手册时，第一步就查（lookup.go）。无人值守的任务、自动调查照旧由模型自己决定。
		if !turn.Unattended {
			var reason string
			input.ForceTools, reason = s.decideLookup(ctx, lookupInput{
				conversationID: conv.ID, questionID: question.ID, question: question.Content, forceKnowledge: t.forceKnowledge,
				knowledge: turnTools.Knowledge, productDocs: turnTools.ProductDocs, probe: probe, carried: recorder.All(),
			})
			if len(input.ForceTools) > 0 {
				log.Printf("会话 #%d：第一步先查 %s（%s）", conv.ID, strings.Join(input.ForceTools, "、"), reason)
			}
		}
		result, err = s.runner.Run(ctx, input, publish)
		// 没查知识库就说“知识库里没有”：答复照常保存，页面提示一句、给“查知识库再答”按钮（不再清屏重答）。
		if err == nil && result != nil && !result.Partial && !attachmentOnly &&
			s.answeredWithoutKnowledge(result.Answer, recorder.All(), turnTools.Knowledge) {
			log.Printf("会话 #%d：答复说知识库里没有，但本轮没有检索，提示用户可以查知识库再答", conv.ID)
			t.knowledgeUnchecked = true
		}
		return result, err
	}()
	reply.Steps = imageSteps
	t.result = result
	if result != nil {
		reply.Content = result.Answer
		reply.Steps = append(imageSteps, result.Steps...)
		spent = result.Usage
		if result.Notice != "" { // 本地模型跑得久、用得多的提醒（agent/notice.go）
			reply.Content = strings.TrimSpace(reply.Content + "\n\n> " + result.Notice)
		}
	}
	items, skills = recorder.All(), recorder.Skills()
	if turnTools != nil {
		t.toolUses = turnTools.ToolUses()
	}
	saved, err := s.finish(ctx, t, conv, reply, choice, spent, items, skills, runErr, publish)
	// 记下这次用了哪些工具、答复引用了哪些，下次同类问题开头就带上（toolhabits.go）
	s.learnTools(ctx, scope, turnTools, saved, err)
	return saved, err
}

// errInternal 是回答中途程序出错（panic）时给页面看的说明；堆栈只写服务日志，不放进答复。
var errInternal = errors.New("SimpleOps 内部出错，这次回答中断了（详情在服务日志里）")

// finish 根据真实证据生成来源、保存答复、记用量、推送 done、结束登记，然后在后台检查要不要压缩记忆。
// 停止、出错前用掉的 token 也照样记下。
func (s *Service) finish(ctx context.Context, t *liveTurn, conv *Conversation, reply *Message, choice agent.ModelChoice,
	spent agent.Usage, items []evidence.Evidence, skills []evidence.SkillUse, runErr error, publish event.Sink) (*Message, error) {
	reply.ModelName = choice.Name
	if choice.ID != 0 {
		reply.ModelID = &choice.ID
	}
	reply.InputTokens, reply.OutputTokens = spent.InputTokens, spent.OutputTokens
	reply.ThinkingMS = spent.Thinking.Milliseconds()
	status := TurnDone
	switch {
	case runErr != nil && errors.Is(context.Cause(ctx), errStopped):
		// 有人点了“停止”：Agent 随之中断（正在执行的命令、查询也会取消）。
		// 这是用户的选择，不算出错；已经查到的证据照常保存，方便回看。
		reply.Stopped, runErr, status = true, nil, TurnStopped
		reply.Content = strings.TrimSpace(reply.Content + "\n\n" + stoppedNote)
	case runErr != nil && errors.Is(ctx.Err(), context.Canceled):
		// 服务正在停止：同样保存已经查到的结果，说明是被中断的。
		reply.Stopped, runErr, status = true, nil, TurnStopped
		reply.Content = strings.TrimSpace(reply.Content + "\n\n" + interruptedNote)
	case runErr != nil:
		reply.Error = runErr.Error()
	}
	if partial := t.result != nil && t.result.Partial; reply.Stopped || partial {
		for i := range reply.Steps {
			if reply.Steps[i].Status == "" { // 停止时还没执行完的工具
				reply.Steps[i].Status, reply.Steps[i].Summary = "stopped", "已停止，没有结果"
			}
		}
		items = markCanceled(items, reply.Stopped)
	}
	// 模型合写的编号（[E1、E2]、【E1】）先统一成 [E1][E2]，下面整理编号、核对来源只认这种写法（evidence/citation.go）
	reply.Content = evidence.NormalizeCitations(reply.Content, items)
	// 来源只留本轮用到的、编号从 E1 起重排（沿用了没用上的去掉），正文和步骤里的编号跟着换（evidence/renumber.go）
	allItems := items // 重排前的全部证据：存进度时要按原来的编号存（collab.go）
	items, renumbered := evidence.Renumber(items, reply.Content)
	reply.Content = evidence.RewriteCitations(reply.Content, renumbered)
	for i := range reply.Steps {
		reply.Steps[i].EvidenceIDs = evidence.RewriteIDs(reply.Steps[i].EvidenceIDs, renumbered)
	}
	// 答复里的 [M编号]：提问人自己现在还算数的记忆才留下，单独列进来源（不算证据），用到了在开头提示一句（usermemory.go）
	var memories []evidence.MemoryUse
	reply.Content, memories = t.memory.cite(ctx, reply.Content)
	showRecall(publish, memories)
	report := evidence.BuildReport(items, reply.Content)
	report.Memories = memories
	report.Skills = skills
	report.Tools = t.toolUses
	report.KnowledgeUnchecked = t.knowledgeUnchecked
	report.Truncated = t.result != nil && t.result.Truncated
	reply.Sources = &report
	// 答复以外、答完还看得到的文字里的编号也跟着换：小字提示、询问卡片，下面存的运行记录、置顶的报告
	recite := func(text string) string { return evidence.RewriteNotes(text, allItems, renumbered) }
	t.reciteActivities(publish, recite)
	reply.Activities = t.activitySnapshot()

	// 用独立的 context 保存：即使回答被停止、服务正在停止，也把已有结果存下来。
	save := context.WithoutCancel(ctx)
	if err := s.db.WithContext(save).Create(reply).Error; err != nil {
		s.turns.end(t, TurnFailed, 0)
		publish(event.Event{Type: event.TypeError, Data: event.Error{Message: "保存答复失败：" + err.Error()}})
		return nil, fmt.Errorf("保存答复失败: %w", err)
	}
	s.db.WithContext(save).Model(conv).Update("updated_at", reply.CreatedAt)
	traced := s.saveTrace(save, conv, reply, t.trace, t.result, allItems, renumbered, recite)
	s.settlePins(save, conv, reply, t, traced) // 在推送 done 之前：页面收到 done 重新读名册时已经是新的
	// 设了查询模型时按两个模型分开记：写结论的模型记总数扣掉查询的部分，查询模型单独一条。
	s.recordUsage(save, conv, choice, spent.Answer(), conv.Kind)
	if spent.Query.Calls > 0 {
		s.recordUsage(save, conv, t.queryModel, agent.Usage{
			InputTokens: spent.Query.InputTokens, OutputTokens: spent.Query.OutputTokens, Calls: spent.Query.Calls,
			EstimatedTokens: spent.Query.EstimatedTokens}, conv.Kind)
	}

	if runErr != nil {
		publish(event.Event{Type: event.TypeError, Data: event.Error{Message: runErr.Error()}})
	}
	reply.SeenBy = t.viewers() // 推送 done 之前记：页面收到以后就断开了
	publish(event.Event{Type: event.TypeDone, Data: event.Done{
		MessageID: reply.ID, Content: reply.Content, Sources: report, Stopped: reply.Stopped, Error: reply.Error,
		Model: choice.Name, ModelID: choice.ID, InputTokens: spent.InputTokens, OutputTokens: spent.OutputTokens,
		Calls: spent.Calls, ThinkingMS: reply.ThinkingMS, Renumbered: changedIDs(renumbered), Resumable: reply.Resumable,
	}})
	s.turns.end(t, status, reply.ID)
	s.scheduleFold(conv.ID)
	return reply, runErr
}

// changedIDs 返回编号有变化的那部分对照（页面据此把回答过程中显示的步骤编号换成新的），都没变时为 nil。
func changedIDs(ids map[string]string) map[string]string {
	var out map[string]string
	for old, now := range ids {
		if old != now {
			if out == nil {
				out = map[string]string{}
			}
			out[old] = now
		}
	}
	return out
}

// recordUsage 把一次模型调用的用量记进用量表（删会话也不会丢）。kind 是 chat、incident 或 memory（记忆摘要）。
// 记录失败只写日志，不影响答复。
func (s *Service) recordUsage(ctx context.Context, conv *Conversation, choice agent.ModelChoice, spent agent.Usage, kind string) {
	if s.settings.Usage == nil {
		return
	}
	err := s.settings.Usage.Add(ctx, usage.Record{
		ModelID: choice.ID, Provider: choice.Provider, Model: choice.Version,
		ProjectID: conv.ProjectID, Environment: conv.Environment, ConversationID: conv.ID, Kind: kind,
		InputTokens: spent.InputTokens, OutputTokens: spent.OutputTokens, Calls: spent.Calls, EstimatedTokens: spent.EstimatedTokens,
	})
	if err != nil {
		log.Printf("警告：%v", err)
	}
}

// modelIDOf 返回会话选的模型编号，0 表示没选（用默认模型）。
func modelIDOf(conv *Conversation) uint {
	if conv.ModelID == nil {
		return 0
	}
	return *conv.ModelID
}

// prepareTurn 读取工具开关（资源管理）和技能（设定），组装本轮工具的参数，并生成提示词里“技能”那一段
// （question 用来把和问题相关的候选技能标出来）。
// 固定加载的技能这时就记进“用到的技能”；自动匹配的技能等 Agent 调用 load_skill 时再记。
func (s *Service) prepareTurn(ctx context.Context, conv *Conversation, scope inventory.Scope,
	question string, recorder *evidence.Recorder) (tools.Turn, string, error) {
	turn := tools.Turn{Scope: scope, Recorder: recorder}
	if s.settings.Capabilities != nil {
		// 跨环境查询时按那个环境的工具开关（那边停用的工具这边也不能用）
		turn.SwitchesFor = func(ctx context.Context, other inventory.Scope) (tools.Switches, error) {
			return s.settings.Capabilities.Load(ctx, other)
		}
		switches, err := s.settings.Capabilities.Load(ctx, scope)
		if err != nil {
			return turn, "", err
		}
		turn.Switches = switches
	}
	if s.settings.Skills == nil {
		return turn, "", nil
	}
	target, err := s.SkillTarget(ctx, conv.ID)
	if err != nil {
		return turn, "", err
	}
	plan, err := s.settings.Skills.Resolve(ctx, target)
	if err != nil {
		return turn, "", fmt.Errorf("读取技能失败: %w", err)
	}
	plan.RecordPinned(recorder)
	turn.Skills = plan.LoadableDocs()
	turn.Pinned = plan.PinnedDocs()
	return turn, plan.PromptSection(question), nil
}

// SkillTarget 返回计算会话技能需要的信息：会话 ID、所在文件夹及文件夹名。
func (s *Service) SkillTarget(ctx context.Context, conversationID uint) (skill.Target, error) {
	conv, err := s.getConversation(ctx, conversationID)
	if err != nil {
		return skill.Target{}, err
	}
	target := skill.Target{ConversationID: conv.ID, FolderID: conv.FolderID}
	if conv.FolderID != nil {
		if folder, err := s.getFolder(ctx, *conv.FolderID); err == nil {
			target.FolderName = folder.Name
		}
	}
	return target, nil
}

// markCanceled 把停下来时还没查完、被取消的查询改成好懂的说法（byUser：有人点了停止；否则是到了上限），
// 不然来源里会显示一长串带 context canceled 的连接错误，看起来像是系统出了故障。
func markCanceled(items []evidence.Evidence, byUser bool) []evidence.Evidence {
	summary, reason := "用户停止时这次查询还没完成，没有结果", "已手动停止，查询被取消"
	if !byUser {
		summary, reason = "到上限停下时这次查询还没完成，没有结果", "到了这次运行的上限，查询被取消"
	}
	for i := range items {
		if items[i].Status == evidence.StatusError && strings.Contains(items[i].Error, context.Canceled.Error()) {
			items[i].Summary, items[i].Error = summary, reason
		}
	}
	return items
}

// getConversation 按 ID 读取会话。
func (s *Service) getConversation(ctx context.Context, id uint) (*Conversation, error) {
	var conv Conversation
	if err := s.db.WithContext(ctx).First(&conv, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &conv, nil
}

// lookupScope 从资源登记里找到项目和环境（提示词需要它们的名称和资源清单）。
func (s *Service) lookupScope(scope inventory.Scope) (*inventory.Project, *inventory.Environment, error) {
	env, err := s.inventory.Environment(scope)
	if err != nil {
		return nil, nil, err
	}
	project, err := s.inventory.Project(scope.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	return project, env, nil
}

// evidenceRefPattern 匹配答复里的证据编号，例如 [E3]。
var evidenceRefPattern = regexp.MustCompile(`\s?\[E\d+\]`)

// stripEvidenceRefs 去掉文字里的证据编号。
func stripEvidenceRefs(text string) string {
	return evidenceRefPattern.ReplaceAllString(text, "")
}

// renameIfNew 用第一个问题作为会话标题，方便在列表里找到。
func (s *Service) renameIfNew(ctx context.Context, conv *Conversation, question string) {
	if !isDefaultTitle(conv.Title) {
		return
	}
	title := question
	if utf8.RuneCountInString(title) > 30 {
		title = string([]rune(title)[:30]) + "…"
	}
	conv.Title = title
	s.db.WithContext(ctx).Model(conv).Update("title", title)
}

// unattendedActor 是没人提问时（任务、自动调查、开发助手）记进操作日志的“谁”。
func unattendedActor(kind string) string {
	switch kind {
	case KindIncident:
		return "故障自动调查"
	case KindTask:
		return "任务"
	case KindDevWork:
		return "开发助手"
	}
	return "系统"
}

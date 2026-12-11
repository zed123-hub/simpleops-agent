// Package app 负责“组装”：按配置创建各个模块，并把它们连接起来。
//
// 依赖关系一目了然地写在 New 里，从上到下就是启动顺序：
//
//	配置 → 资源登记 → 数据库（自检、迁移）→ 任务队列 → 知识库 → 大模型 → Agent → 工具依赖
//	→ 对话服务 → 故障与通知 → 任务 → 开发助手 → 资源编辑与凭据 → 令牌与操作日志 → HTTP 路由
//
// 其他包互相之间不直接创建对方，全部由这里注入，方便测试时替换。
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/capability"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/credstore"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/devwork"
	"github.com/zed123-hub/simpleops-agent/internal/httpapi"
	"github.com/zed123-hub/simpleops-agent/internal/incident"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/kbsync"
	"github.com/zed123-hub/simpleops-agent/internal/llm"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/runsettings"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/task"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
	"github.com/zed123-hub/simpleops-agent/internal/webui"
)

// App 是组装好的整个后端服务。
type App struct {
	config       *config.Config
	server       *http.Server
	mcp          *mcpclient.Manager
	db           *storage.Database
	chat         *chat.Service       // 后台回答、收尾中断的回答在 Run 里启动
	incidents    *incident.Service   // 后台自动调查在 Run 里启动
	tasks        *task.Service       // 任务的调度和处理器在 Run 里启动
	gitSync      *kbsync.Service     // 知识库 Git 同步的定时器和处理器在 Run 里启动
	devWorks     *devwork.Service    // 开发助手的起草处理器在 Run 里启动
	vendorDocs   *vendordocs.Service // 联网查官方资料：Run 里启动每天清一次过期缓存
	knowledge    *rag.Service
	kbWorker     *jobs.Worker  // 知识库的后台任务（建索引、换向量模型、定期清理）
	visionWorker *jobs.Worker  // 知识库图片理解（逐张识别文档里的图片）
	restart      chan struct{} // 更换数据库地址时关闭：Run 停好服务后返回 ErrRestart
}

// Version 是程序版本，打包时可以用 -ldflags "-X github.com/zed123-hub/simpleops-agent/internal/app.Version=..." 写入。
var Version = "dev"

// ErrRestart 表示服务要原地重启（更换数据库地址时）：Run 停好服务后返回它，main 收到后重新执行自己。
var ErrRestart = errors.New("服务需要重启")

// trialError 表示用待试的新数据库地址没能启动（原因已经记进 data_dir/database.json）。
type trialError struct{ reason string }

func (e *trialError) Error() string { return e.reason }

// New 读取配置文件并组装所有模块。
// 有待试的新数据库地址（网页上刚确认更换）时先用它组装；不成功就记下原因，用原来的地址再组装一次——自动换回。
func New(ctx context.Context, configPath string) (*App, error) {
	a, err := newApp(ctx, configPath)
	var te *trialError
	if errors.As(err, &te) {
		log.Printf("数据库：新地址没换成，已换回原来的地址。原因：%s", te.reason)
		return newApp(ctx, configPath)
	}
	return a, err
}

func newApp(ctx context.Context, configPath string) (_ *App, err error) {
	// 1. 服务配置
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	//    安装令牌在这里先读：没有令牌又监听别的机器能连的地址，直接拒绝启动（docs/design/04）。
	installToken, err := secretref.ResolveOptional(cfg.Server.AccessTokenRef)
	if err != nil {
		return nil, fmt.Errorf("读取安装令牌失败: %w", err)
	}
	if err := config.CheckListenToken(cfg.Server.Listen, installToken != ""); err != nil {
		return nil, err
	}

	// 2. 资源登记（校验不通过直接拒绝启动，避免带着错误配置运行）
	inv, err := inventory.Load(cfg.Inventory.Path)
	if err != nil {
		return nil, err
	}

	// 3. 数据库：选地址（网页上换过的优先于安装时的 db_url；有待试的新地址先试它，见 dbswitch）→
	//    连接 → 自检（版本、编码、pgvector，不满足就拒绝启动）→ 执行迁移脚本 → 再确认表结构
	store, err := dbswitch.NewStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	start, err := dbswitch.Prepare(store, cfg.Database.ConnString)
	if err != nil {
		return nil, err
	}
	if start.Notice != "" {
		log.Printf("数据库：新地址没换成，已换回原来的地址。原因：%s", start.Notice)
	}
	if start.Trial != nil {
		log.Printf("数据库：试用新地址 %s（原来是 %s）", start.Addr.Target, start.From.Target)
	}
	db, report, err := openDatabase(ctx, cfg, start.Conn, start.Trial != nil)
	if err != nil {
		if start.Trial != nil {
			start.Fail(err)
			return nil, &trialError{start.Notice}
		}
		return nil, err
	}
	//    后面任何一步失败都关掉数据库；在试新地址时记下原因，New 会用原来的地址重来。
	defer func() {
		if err != nil {
			db.Close()
			if start.Trial != nil {
				start.Fail(err)
				err = &trialError{start.Notice}
			}
		}
	}()
	var switcher *dbswitch.Switcher // 第 10 步创建；任务队列先用它判断“正在换库，暂停取新任务”

	// 4. 任务队列与知识库
	//    后台任务都排在数据库的任务表里（Agent 重启不丢、多实例不重复），不需要另外的消息队列。
	//    知识库单独一个处理器，避免一次很长的故障调查挡住建索引。
	pgQueue := jobs.NewPGQueue(db.Gorm)
	queue := &jobs.HoldableQueue{PGQueue: pgQueue, Hold: func() bool { return switcher.Switching() }}
	sealer, err := secretbox.New(cfg.DataDir) // 和对话模型共用 secret.key 加密 key
	if err != nil {
		return nil, err
	}
	knowledgeService := rag.NewService(rag.Options{
		DB: db.Gorm, Queue: queue, Sealer: sealer, Features: report.Features(), Logger: slog.Default(),
	})
	kbWorker := &jobs.Worker{Name: "知识库", Queue: queue, Handlers: knowledgeService.JobHandlers()}
	knowledgeService.SetWake(kbWorker.Wake)
	//    图片理解单独一个处理器：一篇文档几十张图要识别好一会儿，不能挡住建索引（docs/design/18）。
	visionWorker := &jobs.Worker{Name: "图片理解", Queue: queue, Handlers: knowledgeService.VisionJobHandlers()}

	// 5. 大模型与 Agent（网页上可以配多个模型，每个会话选自己的；Runner 每轮对话开始时向 llm 服务要模型）
	models, err := llm.NewService(ctx, db.Gorm, cfg)
	if err != nil {
		return nil, err
	}
	runner := agent.NewRunner(models, cfg.Model.Streaming)

	// 6. 工具依赖（所有对话共用；每轮对话再绑定自己的项目环境和证据记录器）
	//    MCP 连接在第一次用到时才建立，服务退出时统一关闭。
	mcpManager := mcpclient.NewManager(Version, nil)
	productDocs, err := newProductDocs(cfg)
	if err != nil {
		return nil, err
	}
	// 联网查官方资料（默认关）：按实际版本从软件官方来源读发布说明和漏洞，只发软件名和版本号
	vendorDocs, err := vendordocs.New(ctx, db.Gorm, vendordocs.Config{UserAgent: "SimpleOps-Agent/" + Version})
	if err != nil {
		return nil, err
	}
	toolDeps := tools.Deps{
		Inventory:         inv,
		SSH:               sshexec.NewExecutor(cfg.CommandTimeout(), cfg.SSH.MaxOutputBytes, cfg.SSH.MaxConcurrentPerHost),
		Knowledge:         knowledgeService,
		MCP:               mcpManager,
		ProductDocs:       productDocs,
		VendorDocs:        vendorDocs,
		PrometheusTimeout: 20 * time.Second,
		LogTimeout:        30 * time.Second,
	}

	// 7. 设定（工具开关、技能）与对话服务
	//    网页会话有人看着，不设轮数和 token 上限（agent.Limits 零值），用户可以随时点“停止”。
	//    每轮对话开始时按资源管理里的开关决定装哪些工具，按三层规则决定用哪些技能。
	capabilities := capability.NewService(db.Gorm, inv)
	capabilities.VendorDocsOn = func() bool { return vendorDocs.Available(false) }
	skills := skill.NewService(db.Gorm)
	usageService := usage.NewService(db.Gorm) // 每轮对话的 token 用量，删会话也保留
	//    回答在后台进行（浏览器断开不中断），全局同时回答的数量有上限，长会话的较早内容压缩成摘要（docs/design/14）。
	chatService := chat.NewService(db.Gorm, inv, runner, toolDeps, chat.Options{
		Memory:             chat.MemoryConfig{RecentTokens: cfg.Agent.Memory.RecentTokens, SummaryChars: cfg.Agent.Memory.SummaryChars},
		MaxConcurrentTurns: cfg.Agent.MaxConcurrentTurns,
		ToolResultTokens:   cfg.Agent.Memory.ToolResultTokens,
		Files:              knowledgeService.Files(), // 附件原件和知识库原件存在一起，同一个文件只存一次
		Images:             knowledgeService,         // 对话里发的图片交给知识库的图片理解模型识别（共用设置和缓存）
	}, agent.Limits{}, chat.Settings{Capabilities: capabilities, Skills: skills, Usage: usageService})
	//    知识库图片理解每识别一张图也从全局并发名额里领一个，用量记成“知识库图片理解”。
	knowledgeService.SetVisionRuntime(rag.VisionRuntime{Gate: chatService.AcquireSlot, Usage: usageService, Wake: visionWorker.Wake})
	//    同时回答上限、模型限流重试次数：管理员可在“设定 › 并发与重试”里改，立即生效；没改过时用 config.yaml 的值。
	runSettings, err := runsettings.New(ctx, db.Gorm, cfg.Agent.MaxConcurrentTurns, runsettings.Appliers{
		SetMaxConcurrentTurns: chatService.SetMaxConcurrentTurns,
		SetModelRetries:       llm.SetMaxRetries,
		QueueStats:            chatService.QueueStats,
	})
	if err != nil {
		return nil, err
	}

	// 8. 故障与通知
	//    告警进来后自动调查，没人看着，所以用配置里的轮数、token 和时间上限；新故障、调查完、解决时由程序
	//    按环境的通知规则发到渠道（邮件、飞书、企业微信、钉钉等，设定 › 通知），发通知不是模型能调用的工具，
	//    模型始终只读。解决时可以生成知识库复盘草稿（审核后才进检索）。
	notifier := notify.NewService(db.Gorm, sealer)
	incidentService := incident.NewService(db.Gorm, inv, chatService, notifier, incident.Config{
		Limits:    agent.Limits{MaxIterations: cfg.Incidents.MaxIterations, MaxTokens: cfg.Incidents.MaxTokens},
		Timeout:   cfg.IncidentTimeout(),
		PublicURL: cfg.Incidents.PublicURL,
		Queue:     queue,
		Drafts:    knowledgeService,
		// 告警恢复后又发生：距上次调查超过这么久就重新调查并发通知（同一故障最多这么久一次）
		RefireCooldown: cfg.RefireCooldown(),
	})

	// 8b. 任务：定时 / 一次性，让 Agent 在指定时间用只读工具查一件事，结果按通知规则发给负责人。
	//     没人看着，三项上限默认取故障调查的设置；单独一个后台处理器，跑得久的报告不挡故障调查。
	taskService := task.NewService(db.Gorm, inv, chatService, notifier, skills, task.Config{
		Defaults: task.Defaults{
			MaxIterations: cfg.Incidents.MaxIterations, MaxTokens: cfg.Incidents.MaxTokens,
			TimeoutMinutes: int(cfg.IncidentTimeout() / time.Minute),
		},
		PublicURL: cfg.Incidents.PublicURL,
		Queue:     queue,
		Completer: chatService,
	})
	// 故障和任务互相接上——自动调查归内置任务“新故障自动调查”管（开关、上限、每天次数、运行记录），
	// 新故障 / 恢复后又发生 / 已解决交给事件任务；任务那边刷新故障事件、试跑找最近一次故障从故障服务拿。
	incidentService.SetTasks(taskService)
	taskService.SetEventSource(incidentService)

	// 8c. 知识库更新策略：文件夹绑定 Git 仓库目录，定时（默认每天 03:00）或手动同步，单向导入。
	//     纯 Go 的 git 库浅克隆，不用装 git、不调用模型；单独一个处理器，大仓库第一次同步不挡建索引。
	gitSync := kbsync.NewService(db.Gorm, knowledgeService, inv, notifier, queue, kbsync.Config{
		WorkDir:   filepath.Join(cfg.DataDir, "tmp", "kbsync"),
		PublicURL: cfg.Incidents.PublicURL,
	})

	// 8d. 运维开发助手（docs/design/27）：开发单 → Agent 按知识库里的范本逐个阶段起草（只读工具核对环境）→
	//     人审阅、定稿 → 发布进知识库。每次起草排进后台队列，单独一个处理器，上限见 devwork.DefaultLimits。
	//     Beta：dev_assistant.enabled: false 时不建，网页上没有“开发”入口、接口不提供。
	var devWorks *devwork.Service
	if cfg.DevAssistant.On() {
		devWorks = devwork.NewService(db.Gorm, inv, chatService, knowledgeService, devwork.Config{Queue: queue})
		devWorks.SetSources(chatService)
	}

	// 9. 资源编辑与凭据：网页上改了登记后，关掉旧的 MCP 连接，下次用到时按新配置重连。
	editor := inventory.NewEditor(inv, cfg.Inventory.Path, mcpManager.Close)
	if err := editor.Writable(); err != nil {
		log.Printf("提示：资源登记不可写（%v），网页上只能查看，不能增删改", err)
	}
	credentials := credstore.New(filepath.Join(cfg.DataDir, "credentials"))

	// 10. 账号与操作日志：网页用账号密码登录，根账号 SimpleOps 管理用户；安装时生成的令牌只给服务器上的脚本用。
	// 安装令牌在第 1 步已读好。没有安装令牌时是本机开发模式：不用登录（都当根账号），但用户管理和操作日志照常可用。
	if installToken == "" {
		log.Printf("警告：没有配置安装令牌（server.access_token_ref），网页不用登录，只适合本机开发（只监听本机地址时才允许这样启动）")
	}
	accessService := access.NewService(db.Gorm, installToken)
	created, err := accessService.EnsureRoot(ctx)
	if err != nil {
		return nil, fmt.Errorf("准备根账号失败: %w", err)
	}
	if created {
		log.Printf("已创建根账号 %s（密码 %s）：只有它能管理用户", access.RootUsername, access.DefaultRootPassword)
	}

	// 10b. 更换数据库地址：根账号在网页上测试、切换；切换时等正在进行的回答和后台任务（最多 1 分钟），
	//      记下新地址后原地重启，启动时先试新地址，不成功自动换回（dbswitch）。
	restart := make(chan struct{})
	var restartOnce sync.Once
	switcher = &dbswitch.Switcher{
		Store: store, DB: db, Conn: start.Conn, Addr: start.Addr, Install: cfg.Database.ConnString,
		Busy: func(ctx context.Context) (int, int) {
			running, waiting := chatService.QueueStats()
			jobsRunning, _ := pgQueue.RunningHere(ctx)
			return running + waiting, jobsRunning
		},
		Restart: func() { restartOnce.Do(func() { close(restart) }) },
	}

	// 11. HTTP 接口
	web := webFiles(cfg.Server.WebDir)
	router := httpapi.NewRouter(&httpapi.Handlers{
		Chat:         chatService,
		Knowledge:    knowledgeService,
		GitSync:      gitSync,
		Inventory:    inv,
		Editor:       editor,
		Credentials:  credentials,
		Models:       models,
		Usage:        usageService,
		Incidents:    incidentService,
		Tasks:        taskService,
		DevWorks:     devWorks,
		Capabilities: capabilities,
		Skills:       skills,
		MCP:          mcpManager,
		Notify:       notifier,
		Access:       accessService,
		Database:     &dbswitch.Inspector{Base: &storage.Inspector{DB: db, Mode: cfg.Database.Mode, BackupDir: cfg.Database.BackupDir}, Switcher: switcher},
		DBSwitch:     switcher,
		ProductDocs:  productDocs,
		RunSettings:  runSettings,
		VendorDocs:   vendorDocs,
		Web:          web,
		// 只认配置里的反向代理发来的 X-Forwarded-For
		TrustedProxies: cfg.Server.TrustedProxies,
	})

	// 新地址试成了：记成现在的地址，原来的留作“上一个”；最近一次切换的结果写进（现在这个库的）操作日志。
	if err := start.Commit(); err != nil {
		return nil, fmt.Errorf("记下新数据库地址失败: %w", err)
	}
	switcher.Addr = start.Addr // 带上刚记下的更换时间和人（还没开始接请求）
	recordSwitchResult(ctx, accessService, start)
	modelName := models.DefaultName()
	log.Printf("默认模型：%s（共配置 %d 个）；资源登记：%s（%d 个项目环境）", modelName, len(models.List()), cfg.Inventory.Path, len(inv.Scopes()))
	return &App{
		config:       cfg,
		mcp:          mcpManager,
		db:           db,
		chat:         chatService,
		incidents:    incidentService,
		tasks:        taskService,
		gitSync:      gitSync,
		devWorks:     devWorks,
		vendorDocs:   vendorDocs,
		knowledge:    knowledgeService,
		kbWorker:     kbWorker,
		visionWorker: visionWorker,
		restart:      restart,
		server: &http.Server{
			Addr:              cfg.Server.Listen,
			Handler:           router,
			ReadHeaderTimeout: 10 * time.Second,
			// 不设置 WriteTimeout：一次提问可能持续几十秒，SSE 需要长时间保持连接。
		},
	}, nil
}

// Run 启动 HTTP 服务，直到 ctx 被取消（例如收到 Ctrl+C 或 systemctl stop）。
// 更换数据库地址时（a.restart 关闭）同样停好服务，然后返回 ErrRestart。
func (a *App) Run(parent context.Context) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer a.db.Close()
	defer a.mcp.Close()
	a.chat.Start(ctx)
	a.incidents.Start(ctx)
	a.tasks.Start(ctx)
	a.gitSync.Start(ctx)
	if a.devWorks != nil {
		a.devWorks.Start(ctx)
	}
	a.vendorDocs.Start(ctx)
	a.kbWorker.Start(ctx)
	a.visionWorker.Start(ctx)
	if err := a.knowledge.ScheduleMaintenance(ctx); err != nil {
		log.Printf("警告：排知识库定期清理任务失败：%v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("SimpleOps %s 已启动，监听 %s", Version, a.config.Server.Listen)
		errCh <- a.server.ListenAndServe()
	}()

	restarting := false
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Printf("正在停止服务……")
	case <-a.restart:
		restarting = true
		log.Printf("更换数据库地址：正在重启服务……")
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	err := a.server.Shutdown(shutdownCtx)
	// 后台回答随 ctx 一起取消，等它们把“已中断”的答复保存好再关数据库。
	cancel()
	a.chat.Wait(5 * time.Second)
	if restarting {
		return ErrRestart
	}
	return err
}

// openDatabase 连接数据库并做启动自检，然后执行还没执行过的迁移脚本。
// 任何“不满足”的问题都拒绝启动，并用大白话说明怎么处理；“建议处理”的问题只打日志。
// trial 为 true 表示在试网页上刚换的新地址：连不上只等 15 秒（之后自动换回原来的地址）。
func openDatabase(ctx context.Context, cfg *config.Config, connString string, trial bool) (*storage.Database, *storage.Report, error) {
	wait := 60 * time.Second // 和内置数据库同时启动时，等它准备好
	if trial {
		wait = 15 * time.Second
	}
	db, err := storage.Open(ctx, connString, storage.Options{
		MaxOpenConns: cfg.Database.MaxOpenConns,
		MaxIdleConns: cfg.Database.MaxIdleConns,
		WaitFor:      wait,
	})
	if err != nil {
		return nil, nil, err
	}
	storage.EnsureVector(ctx, db)
	report := storage.Check(ctx, db)
	if report.Failed() {
		db.Close()
		return nil, nil, fmt.Errorf("数据库自检没有通过（%s）：\n%s", report.Target, report.FailureText())
	}
	applied, err := storage.Migrate(ctx, db)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	for _, m := range applied {
		log.Printf("数据库：已执行迁移脚本 %04d_%s", m.Version, m.Name)
	}
	storage.CheckSchema(ctx, db, report)
	if report.Failed() {
		db.Close()
		return nil, nil, fmt.Errorf("数据库表结构检查没有通过：\n%s", report.FailureText())
	}
	var warnings []string
	for _, p := range report.Problems {
		if p.Level == storage.LevelWarn {
			warnings = append(warnings, p.Message)
		}
	}
	if len(warnings) > 0 {
		log.Printf("数据库提示：%s", strings.Join(warnings, "；"))
	}
	log.Printf("数据库：%s（%s，pgvector %s，%s 模式）", report.Target, report.Server, report.VectorVersion, cfg.Database.Mode)
	return db, report, nil
}

// ResetRootPassword 把根账号的密码重置回初始密码 SimpleOps（忘记密码时在服务器上执行
// simpleops-server -reset-root-password，deploy/reset-root-password.sh 包了这一步）。
// 根账号的全部登录随之作废。不启动服务，不影响正在运行的服务。
func ResetRootPassword(ctx context.Context, configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	conn, _, err := dbswitch.ActiveConn(cfg.DataDir, cfg.Database.ConnString)
	if err != nil {
		return err
	}
	db, _, err := openDatabase(ctx, cfg, conn, false)
	if err != nil {
		return err
	}
	defer db.Close()
	return access.NewService(db.Gorm, "").ResetRoot(ctx)
}

// webFiles 决定网页从哪来：配置了 server.web_dir 且目录存在就读这个目录（开发时改了前端不用重新编译后端），
// 否则用编进程序的那一份。都没有时返回 nil，只提供接口。
func webFiles(dir string) fs.FS {
	if dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			log.Printf("网页：读目录 %s（server.web_dir）", dir)
			return os.DirFS(dir)
		}
		log.Printf("网页：server.web_dir 指向的目录 %s 不存在，改用编进程序的网页", dir)
	}
	web := webui.Files()
	if web == nil {
		log.Printf("网页：这个程序没有编进网页（先 make web 再编译），只提供接口")
	}
	return web
}

// DBSwitchCommand 是 simpleops-server -db-switch：服务器上的 switch-db.sh 调用（网页进不去时更换数据库地址），返回退出码。
func DBSwitchCommand(ctx context.Context, configPath, cmd, confirmDB string, in io.Reader, out io.Writer) int {
	cfg, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintln(out, "失败："+err.Error())
		return 1
	}
	store, err := dbswitch.NewStore(cfg.DataDir)
	if err != nil {
		fmt.Fprintln(out, "失败："+err.Error())
		return 1
	}
	cli := &dbswitch.CLI{Store: store, Install: cfg.Database.ConnString, In: in, Out: out, By: "服务器上的 switch-db.sh"}
	return cli.Run(ctx, cmd, confirmDB)
}

// recordSwitchResult 把最近一次更换数据库地址的结果写进操作日志（成功写进新库，没换成写进原来的库）。
func recordSwitchResult(ctx context.Context, svc *access.Service, start *dbswitch.Startup) {
	r := start.Unlogged()
	if r == nil {
		return
	}
	var summary string
	switch {
	case r.OK && r.Kind == dbswitch.KindBack:
		summary = fmt.Sprintf("数据库地址换回上一个：%s → %s", r.From, r.To)
	case r.OK:
		summary = fmt.Sprintf("数据库地址从 %s 换到 %s", r.From, r.To)
	default:
		summary = fmt.Sprintf("更换数据库地址没成功（%s → %s），已自动换回原来的地址", r.From, r.To)
	}
	err := svc.Record(ctx, access.Entry{
		At: r.At, Actor: r.By, Role: access.RoleAdmin, Action: "database.switch", TargetType: "database",
		TargetID: r.To, Summary: summary, IP: r.IP,
	}, map[string]any{"kind": r.Kind, "ok": r.OK, "from": r.From, "to": r.To, "reason": r.Message})
	if err != nil {
		log.Printf("写操作日志失败：%v", err)
		return
	}
	start.MarkLogged()
}

// newProductDocs 按配置创建官方文档的来源（Agent 的 read_simpleops_docs 和页面的“使用手册”、来源预览用）。
// 关掉了，或者既没填联网地址、安装包里也没有副本时返回 nil，Agent 就没有这个工具。
// 官方文档不进知识库，和生产资料严格分开，见 productdocs 包。
func newProductDocs(cfg *config.Config) (*productdocs.Docs, error) {
	pc := cfg.ProductDocs
	if !pc.Enabled {
		log.Printf("官方文档：配置里关掉了（product_docs.enabled: false）")
		return nil, nil
	}
	docs, err := productdocs.New(productdocs.Config{
		BaseURL: pc.BaseURL, WebURL: pc.WebURL, LocalDir: pc.LocalDir, Offline: pc.Offline,
		Timeout: cfg.ProductDocsTimeout(), Version: Version,
	})
	if err != nil {
		return nil, err
	}
	if !docs.Available() {
		log.Printf("官方文档：没有联网地址，%s 下也没有副本，Agent 不提供 read_simpleops_docs", pc.LocalDir)
		return nil, nil
	}
	log.Printf("官方文档：%s", docs.Describe())
	return docs, nil
}

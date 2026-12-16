// Package kbapp 组装知识库平台（SimpleOps Knowledge，程序 simpleops-knowledge）。
//
// 知识库平台和 SimpleOps Agent 是两个程序：各自安装、各自的数据库、各自的网页和账号。
// Agent 经 MCP 检索它、经它的接口发布复盘和开发资料；别的 Agent、工具也可以用接口令牌经 MCP 接它。
//
//	配置 → 项目和库（libraries.json）→ 数据库（自检要 pgvector、迁移用知识库自己的一套）→ 任务队列
//	→ 知识库（建索引、图片理解、定期清理）→ Git 同步 → 账号与接口令牌 → MCP → HTTP 路由
package kbapp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/httpapi"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/kbmcp"
	"github.com/zed123-hub/simpleops-agent/internal/kbstore"
	"github.com/zed123-hub/simpleops-agent/internal/kbsync"
	"github.com/zed123-hub/simpleops-agent/internal/kbwebui"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
)

// Version 是程序版本，打包时用 -ldflags "-X github.com/zed123-hub/simpleops-agent/internal/kbapp.Version=..." 写入。
var Version = "dev"

// App 是组装好的知识库平台。
type App struct {
	cfg          *config.Config
	db           *storage.Database
	server       *http.Server
	knowledge    *rag.Service
	gitSync      *kbsync.Service
	kbWorker     *jobs.Worker
	visionWorker *jobs.Worker
	setup        bool          // 还没接数据库：只提供网页和接数据库的接口
	restart      chan struct{} // 网页上保存了数据库地址时关闭：Run 停好服务后返回 ErrRestart
}

// ErrRestart 表示服务要原地重启（网页上刚接好数据库）：Run 停好服务后返回它，main 收到后重新执行自己。
var ErrRestart = errors.New("服务需要重启")

// defaultLibraries 是第一次启动时建的“项目和库”：默认项目 + 默认环境，ID 和 SimpleOps Agent 新装时的一样
// （都是 default），两边不用设置就能对上。管理员在网页“项目和库”里改名、加项目和环境。
const defaultLibraries = `{
  "version": 1,
  "projects": [
    {
      "id": "default",
      "name": "默认项目",
      "environments": [
        {"id": "default", "name": "默认环境", "timezone": "UTC", "hosts": [], "middlewares": []}
      ]
    }
  ]
}
`

// trialError 表示用待试的新数据库地址没能启动（原因已经记进 data_dir/database.json）。
type trialError struct{ reason string }

func (e *trialError) Error() string { return e.reason }

// New 读取配置并组装所有模块。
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
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	installToken, err := secretref.ResolveOptional(cfg.Server.AccessTokenRef)
	if err != nil {
		return nil, fmt.Errorf("读取安装令牌失败: %w", err)
	}
	if err := config.CheckListenToken(cfg.Server.Listen, installToken != ""); err != nil {
		return nil, err
	}

	// 项目和库：和 Agent 的资源登记同一种格式，只有项目和环境。第一次启动时没有就建一个默认项目。
	libPath := cfg.Inventory.Path
	if err := ensureLibraries(libPath); err != nil {
		return nil, err
	}
	inv, err := inventory.Load(libPath)
	if err != nil {
		return nil, err
	}
	editor := inventory.NewEditor(inv, libPath, nil)

	//    数据库：网页上接过、换过的（data_dir/database.json）优先，其次是配置里写的地址；都没有就先只提供网页，
	//    管理员用默认管理员登录后在第一页填数据库地址（见 internal/dbsetup）。有待试的新地址先试它（dbswitch）。
	store, err := dbswitch.NewStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	start, err := dbswitch.Prepare(store, cfg.Database.ConnString)
	if errors.Is(err, config.ErrNoDatabase) {
		return newSetupApp(cfg, store, installToken), nil
	}
	if err != nil {
		return nil, err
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
	var switcher *dbswitch.Switcher // 后面创建；任务队列先用它判断“正在换库，暂停取新任务”

	pgQueue := jobs.NewPGQueue(db.Gorm)
	queue := &jobs.HoldableQueue{PGQueue: pgQueue, Hold: func() bool { return switcher.Switching() }}
	sealer, err := secretbox.New(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	knowledgeService := rag.NewService(rag.Options{
		DB: db.Gorm, Queue: queue, Sealer: sealer, Features: report.Features(), Logger: slog.Default(),
	})
	kbWorker := &jobs.Worker{Name: "知识库", Queue: queue, Handlers: knowledgeService.JobHandlers()}
	knowledgeService.SetWake(kbWorker.Wake)
	visionWorker := &jobs.Worker{Name: "图片理解", Queue: queue, Handlers: knowledgeService.VisionJobHandlers()}
	usageService := usage.NewService(db.Gorm)
	knowledgeService.SetVisionRuntime(rag.VisionRuntime{Usage: usageService, Wake: visionWorker.Wake})

	// Git 同步：文件夹绑定 Git 仓库目录，定时或手动同步（同步失败的通知先不做：知识库平台没有通知渠道）。
	gitSync := kbsync.NewService(db.Gorm, knowledgeService, inv, nil, queue, kbsync.Config{
		WorkDir:   filepath.Join(cfg.DataDir, "tmp", "kbsync"),
		PublicURL: cfg.Server.PublicURL,
	})

	if installToken == "" {
		log.Printf("警告：没有配置安装令牌（server.access_token_ref），网页不用登录，只适合本机开发")
	}
	accessService := access.NewService(db.Gorm, installToken)
	created, err := accessService.EnsureRoot(ctx)
	if err != nil {
		return nil, fmt.Errorf("准备根账号失败: %w", err)
	}
	if created {
		log.Printf("已创建根账号 %s（密码 %s）：只有它能管理用户", access.RootUsername, access.DefaultRootPassword)
	}

	// 更换数据库地址：和 Agent 一样，根账号在网页上测试、切换；切换时等正在执行的后台任务（最多 1 分钟），
	// 记下新地址后原地重启，启动时先试新地址，不成功自动换回（dbswitch）。
	restart := make(chan struct{})
	var restartOnce sync.Once
	switcher = &dbswitch.Switcher{
		Store: store, DB: db, Conn: start.Conn, Addr: start.Addr, Install: cfg.Database.ConnString,
		Program: dbswitch.Program{
			Name: "SimpleOps Knowledge", Database: storage.KnowledgeDatabase, NeedVector: true, Set: kbstore.Migrations,
		},
		Busy: func(ctx context.Context) (int, int) {
			running, _ := pgQueue.RunningHere(ctx)
			return 0, running
		},
		Restart: func() { restartOnce.Do(func() { close(restart) }) },
	}

	set := kbstore.Migrations
	router := httpapi.NewKnowledgeRouter(&httpapi.Handlers{
		Knowledge: knowledgeService,
		GitSync:   gitSync,
		KB: &httpapi.KnowledgeSite{
			Version: Version, PublicURL: cfg.Server.PublicURL,
			MCP: kbmcp.Handler(kbmcp.Deps{Knowledge: knowledgeService, Inventory: inv, PublicURL: cfg.Server.PublicURL, Version: Version}),
		},
		Inventory: inv,
		Editor:    editor,
		Usage:     usageService,
		Access:    accessService,
		Database: &dbswitch.Inspector{
			Base:     &storage.Inspector{DB: db, Mode: cfg.Database.Mode, BackupDir: cfg.Database.BackupDir, Set: &set},
			Switcher: switcher,
		},
		DBSwitch:       switcher,
		Web:            webFiles(cfg.Server.WebDir),
		TrustedProxies: cfg.Server.TrustedProxies,
	})
	// 新地址试成了：记成现在的地址，原来的留作“上一个”；最近一次切换的结果写进（现在这个库的）操作日志。
	if err := start.Commit(); err != nil {
		return nil, fmt.Errorf("记下新数据库地址失败: %w", err)
	}
	switcher.Addr = start.Addr
	dbswitch.RecordResult(ctx, accessService, start)
	log.Printf("项目和库：%s（%d 个项目）", libPath, len(inv.Projects()))
	return &App{
		cfg: cfg, db: db, knowledge: knowledgeService, gitSync: gitSync, kbWorker: kbWorker, visionWorker: visionWorker,
		restart: restart,
		server:  &http.Server{Addr: cfg.Server.Listen, Handler: router, ReadHeaderTimeout: 10 * time.Second},
	}, nil
}

// Run 启动服务，直到 ctx 被取消。更换数据库地址时（a.restart 关闭）同样停好服务，然后返回 ErrRestart。
func (a *App) Run(parent context.Context) error {
	if a.setup {
		return a.runSetup(parent)
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer a.db.Close()
	a.kbWorker.Start(ctx)
	a.visionWorker.Start(ctx)
	a.gitSync.Start(ctx)
	if err := a.knowledge.ScheduleMaintenance(ctx); err != nil {
		log.Printf("警告：排知识库定期清理任务失败：%v", err)
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("SimpleOps Knowledge %s 已启动，监听 %s（MCP：/mcp）", Version, a.cfg.Server.Listen)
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
	cancel() // 后台任务随 ctx 一起停
	if restarting {
		return ErrRestart
	}
	return err
}

// ResetRootPassword 把根账号的密码恢复成初始密码（忘记密码时在服务器上执行 simpleops-knowledge -reset-root-password）。
func ResetRootPassword(ctx context.Context, configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	conn, _, err := dbswitch.ActiveConn(cfg.DataDir, cfg.Database.ConnString)
	if errors.Is(err, config.ErrNoDatabase) {
		return errors.New("还没有接数据库，账号还不存在：直接用默认管理员 SimpleOps / SimpleOps 登录网页，在第一页接数据库")
	}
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

// openDatabase 连接知识库平台的数据库：自检（要 pgvector，没装但能自动启用就启用）→ 执行知识库自己的迁移脚本 → 再确认表结构。
// trial 为 true 表示在试网页上刚换的新地址：连不上只等 15 秒（之后自动换回原来的地址）。
func openDatabase(ctx context.Context, cfg *config.Config, conn string, trial bool) (*storage.Database, *storage.Report, error) {
	wait := 60 * time.Second
	if trial {
		wait = 15 * time.Second
	}
	db, err := storage.Open(ctx, conn, storage.Options{
		MaxOpenConns: cfg.Database.MaxOpenConns, MaxIdleConns: cfg.Database.MaxIdleConns, WaitFor: wait,
		Database: storage.KnowledgeDatabase,
	})
	if err != nil {
		return nil, nil, err
	}
	storage.EnsureVector(ctx, db)
	report := storage.CheckVector(ctx, db)
	if report.Failed() {
		db.Close()
		return nil, nil, fmt.Errorf("数据库自检没有通过（%s）：\n%s", report.Target, report.FailureText())
	}
	applied, err := kbstore.Migrations.Migrate(ctx, db)
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	for _, m := range applied {
		log.Printf("数据库：已执行迁移脚本 %04d_%s", m.Version, m.Name)
	}
	storage.CheckSchemaSet(ctx, db, report, kbstore.Migrations)
	if report.Failed() {
		db.Close()
		return nil, nil, fmt.Errorf("数据库表结构检查没有通过：\n%s", report.FailureText())
	}
	log.Printf("数据库：%s（%s，pgvector %s）", report.Target, report.Server, report.VectorVersion)
	return db, report, nil
}

// ensureLibraries 第一次启动时建“项目和库”文件（一个默认项目）。
func ensureLibraries(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("读取项目和库 %s 失败: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("建目录 %s 失败: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(defaultLibraries), 0o640); err != nil {
		return fmt.Errorf("建项目和库 %s 失败: %w", path, err)
	}
	log.Printf("项目和库：第一次启动，建了 %s（默认项目和默认环境，到网页“项目和库”里改）", path)
	return nil
}

// webFiles 决定网页从哪来：配置了 server.web_dir 且目录存在就读这个目录，否则用编进程序的那一份。
func webFiles(dir string) fs.FS {
	if dir != "" {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			log.Printf("网页：读目录 %s（server.web_dir）", dir)
			return os.DirFS(dir)
		}
		log.Printf("网页：server.web_dir 指向的目录 %s 不存在，改用编进程序的网页", dir)
	}
	web := kbwebui.Files()
	if web == nil {
		log.Printf("网页：这个程序没有编进网页（先 make web 再编译），只提供接口")
	}
	return web
}

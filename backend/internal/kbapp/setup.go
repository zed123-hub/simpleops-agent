package kbapp

import (
	"context"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/dbsetup"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/httpapi"
	"github.com/zed123-hub/simpleops-agent/internal/kbstore"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// newSetupApp 组装“还没接数据库”时的服务：只有网页和接数据库的几个接口（见 httpapi.NewSetupRouter）。
// 知识库平台用自己的库 simpleops_knowledge（要 pgvector），和 Agent 填同一个数据库服务的地址也是两个库。
func newSetupApp(cfg *config.Config, store *dbswitch.Store, installToken string) *App {
	restart := make(chan struct{})
	var once sync.Once
	svc := &dbsetup.Service{
		Product:      "simpleops-knowledge",
		Name:         "SimpleOps Knowledge",
		Version:      Version,
		Database:     storage.KnowledgeDatabase,
		NeedVector:   true,
		Set:          kbstore.Migrations,
		Store:        store,
		InstallToken: installToken,
		Restart:      func() { once.Do(func() { close(restart) }) },
	}
	router := httpapi.NewSetupRouter(svc, webFiles(cfg.Server.WebDir), cfg.Server.TrustedProxies)
	return &App{
		cfg:     cfg,
		setup:   true,
		restart: restart,
		server:  &http.Server{Addr: cfg.Server.Listen, Handler: router, ReadHeaderTimeout: 10 * time.Second},
	}
}

// runSetup 是 Run 在“还没接数据库”时的样子。
func (a *App) runSetup(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		log.Printf("SimpleOps Knowledge %s 已启动（还没有接数据库），监听 %s。用浏览器打开网页，用默认管理员登录后填数据库地址", Version, a.cfg.Server.Listen)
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
		log.Printf("数据库地址已保存：正在重启服务……")
	}
	shutdownCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	err := a.server.Shutdown(shutdownCtx)
	if restarting {
		return ErrRestart
	}
	return err
}

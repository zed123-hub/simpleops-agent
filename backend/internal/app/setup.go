package app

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
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// newSetupApp 组装“还没接数据库”时的服务：只有网页和接数据库的几个接口（见 httpapi.NewSetupRouter）。
// 管理员在网页上保存数据库地址后，Run 返回 ErrRestart，main 原地重启，用这个地址正常启动。
func newSetupApp(cfg *config.Config, store *dbswitch.Store, installToken string) *App {
	restart := make(chan struct{})
	var once sync.Once
	svc := &dbsetup.Service{
		Product:      "simpleops-agent",
		Name:         "SimpleOps Agent",
		Version:      Version,
		Database:     storage.AgentDatabase,
		Set:          storage.AgentSet,
		Store:        store,
		InstallToken: installToken,
		Restart:      func() { once.Do(func() { close(restart) }) },
	}
	router := httpapi.NewSetupRouter(svc, webFiles(cfg.Server.WebDir), cfg.Server.TrustedProxies)
	return &App{
		config:  cfg,
		setup:   true,
		restart: restart,
		server: &http.Server{
			Addr:              cfg.Server.Listen,
			Handler:           router,
			ReadHeaderTimeout: 10 * time.Second,
		},
	}
}

// runSetup 是 Run 在“还没接数据库”时的样子：只提供网页和接数据库的接口。
func (a *App) runSetup(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		log.Printf("SimpleOps %s 已启动（还没有接数据库），监听 %s。用浏览器打开网页，用默认管理员登录后填数据库地址", Version, a.config.Server.Listen)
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

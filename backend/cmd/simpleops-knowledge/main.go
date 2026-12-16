// simpleops-knowledge 是 SimpleOps Knowledge（知识库平台）的服务入口。
//
// 知识库平台和 SimpleOps Agent 是两个程序，可以装在不同机器上、各用各的数据库（也可以同一个 PostgreSQL 里建两个库）。
//
// 用法：
//
//	simpleops-knowledge -config /etc/simpleops-knowledge/config.yaml
//	simpleops-knowledge -config ... -reset-root-password   忘记根账号密码时，重置回初始密码 SimpleOps
//
// 启动后：
//   - 网页：http://<监听地址>/（知识库、设定、项目和库、接口令牌、用户、操作日志）
//   - MCP：http://<监听地址>/mcp（search + fetch，要接口令牌）
//   - 接口：http://<监听地址>/api/v1/...
//   - 健康检查：http://<监听地址>/healthz
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/zed123-hub/simpleops-agent/internal/kbapp"
)

func main() {
	configPath := flag.String("config", "configs/knowledge.yaml", "服务配置文件路径")
	resetRoot := flag.Bool("reset-root-password", false, "把根账号 SimpleOps 的密码恢复成 SimpleOps（不启动服务）")
	flag.Parse()

	if *resetRoot {
		if err := kbapp.ResetRootPassword(context.Background(), *configPath); err != nil {
			log.Fatalf("重置失败：%v", err)
		}
		log.Printf("根账号 SimpleOps 的密码已恢复成 SimpleOps，原来的登录全部作废")
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	application, err := kbapp.New(ctx, *configPath)
	if err != nil {
		log.Fatalf("启动失败：%v", err)
	}
	err = application.Run(ctx)
	if errors.Is(err, kbapp.ErrRestart) {
		reexec()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("运行出错：%v", err)
	}
}

// reexec 原地重新执行自己（网页上刚接好数据库）：进程号不变，systemd 看来服务一直在运行。
// 执行不了（例如程序文件刚被升级替换）时以退出码 75 退出，由 systemd 的 Restart=on-failure 拉起来。
func reexec() {
	exe, err := os.Executable()
	if err == nil {
		log.Printf("重新启动……")
		err = syscall.Exec(exe, os.Args, os.Environ())
	}
	log.Printf("原地重启失败（%v），退出后由 systemd 重新拉起", err)
	os.Exit(75)
}

// simpleops-server 是 SimpleOps Agent 的后端服务入口。
//
// 用法：
//
//	simpleops-server -config configs/config.yaml
//	simpleops-server -config configs/config.yaml -reset-root-password   忘记根账号密码时，重置回初始密码 SimpleOps
//	simpleops-server -config configs/config.yaml -db-switch status       更换数据库地址（deploy/switch-db.sh 调用，网页进不去时用）
//	simpleops-check -config configs/config.yaml -probe                   预检：同一个程序换个名字启动（也可以写 simpleops-server check …），见 internal/precheck
//
// 启动后：
//   - 网页（如果配置了 server.web_dir）：http://<监听地址>/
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
	"path/filepath"
	"syscall"

	"github.com/zed123-hub/simpleops-agent/internal/app"
	"github.com/zed123-hub/simpleops-agent/internal/precheck"
)

func main() {
	if args, ok := precheckArgs(os.Args); ok {
		os.Exit(precheck.Main(args))
	}

	configPath := flag.String("config", "configs/config.yaml", "服务配置文件路径")
	resetRoot := flag.Bool("reset-root-password", false, "把根账号 SimpleOps 的密码恢复成 SimpleOps（不启动服务）")
	dbSwitch := flag.String("db-switch", "", "更换数据库地址：status / test / stage / back / install / wait（不启动服务，见 deploy/switch-db.sh）")
	confirmDB := flag.String("confirm-db", "", "和 -db-switch stage/back 一起用：手动输入新库的库名确认")
	flag.Parse()

	if *dbSwitch != "" {
		os.Exit(app.DBSwitchCommand(context.Background(), *configPath, *dbSwitch, *confirmDB, os.Stdin, os.Stdout))
	}

	if *resetRoot {
		if err := app.ResetRootPassword(context.Background(), *configPath); err != nil {
			log.Fatalf("重置失败：%v", err)
		}
		log.Printf("根账号 SimpleOps 的密码已恢复成 SimpleOps，原来的登录全部作废")
		return
	}

	// 收到 Ctrl+C 或 systemctl stop 发出的 SIGTERM 时，优雅地停止服务。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	application, err := app.New(ctx, *configPath)
	if err != nil {
		log.Fatalf("启动失败：%v", err)
	}
	err = application.Run(ctx)
	if errors.Is(err, app.ErrRestart) {
		reexec()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("运行出错：%v", err)
	}
}

// precheckArgs 判断这次启动是不是要做预检（用 simpleops-check 这个名字启动，或者第一个参数是 check），是的话返回后面的参数。
func precheckArgs(argv []string) ([]string, bool) {
	switch {
	case filepath.Base(argv[0]) == "simpleops-check":
		return argv[1:], true
	case len(argv) > 1 && argv[1] == "check":
		return argv[2:], true
	}
	return nil, false
}

// reexec 原地重新执行自己（更换数据库地址后）：进程号不变，systemd 看来服务一直在运行。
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

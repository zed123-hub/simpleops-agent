package app

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/config"
)

// 本文件是 HTTP 服务本身的设置：超时、HTTPS，以及启动时对“对外监听”的提醒。
//
// 超时怎么定（docs/design/04 “网页本身的防护”）：
//   - 读请求头最多 10 秒（ReadHeaderTimeout）：防止有人慢慢发请求头，把连接一直占着。
//   - 连接空闲最多 2 分钟（IdleTimeout）：浏览器保持的空闲连接到点就关。
//   - 读请求体的时限不在这里设，由 httpapi 的中间件按接口设（普通接口 1 分钟、上传附件 10 分钟，见 httpapi/limits.go）。
//     原因：Go 的 http.Server.ReadTimeout 对整个连接生效，请求体读完以后还在算，到点会把请求的 context 取消，
//     问模型、测试 MCP 这类要等一两分钟才返回的接口会被误伤。
//   - 不设写超时（WriteTimeout）：回答是 SSE 逐字推送，一次可能持续几十分钟；
//     起草任务、测试模型连接这类接口也要等模型写完才返回。
const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 1 << 20
)

// newHTTPServer 按配置创建 HTTP 服务。
func newHTTPServer(cfg *config.Config, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// serve 开始提供服务：配了证书（server.tls）走 HTTPS，否则 HTTP。阻塞到服务停止，正常停止时返回 nil。
func serve(cfg *config.Config, server *http.Server) error {
	var err error
	if cfg.Server.TLS.Enabled() {
		err = server.ListenAndServeTLS(cfg.Server.TLS.CertFile, cfg.Server.TLS.KeyFile)
	} else {
		err = server.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// scheme 返回日志里写的协议名。
func scheme(cfg *config.Config) string {
	if cfg.Server.TLS.Enabled() {
		return "https"
	}
	return "http"
}

// warnPlainHTTP 在别的机器能连、又没配 HTTPS 时提醒一次：登录密码、会话令牌会明文走网络。
// 前面放了做 HTTPS 的反向代理时可以不管这条（代理和 Agent 之间一般在同一台机器或内网）。
func warnPlainHTTP(cfg *config.Config) {
	if cfg.Server.TLS.Enabled() || config.LoopbackListen(cfg.Server.Listen) {
		return
	}
	log.Printf("提醒：网页和接口是明文 HTTP（监听 %s），登录密码会明文走网络。对外提供时请在 config.yaml 填 server.tls 的证书，"+
		"或者放在做 HTTPS 的反向代理（Nginx、Caddy、负载均衡）后面", cfg.Server.Listen)
}

// rootPasswordChecker 是“根账号还在用初始密码吗”（access.Service 实现）。
type rootPasswordChecker interface {
	RootUsesDefaultPassword(ctx context.Context) (bool, error)
}

// warnDefaultPassword 在别的机器能连、根账号又还是初始密码时，启动日志里打一条醒目的警告。
// 不强制改（用户定的），页面顶部也会一直提醒，见 httpapi 的 GET /me。
func warnDefaultPassword(ctx context.Context, cfg *config.Config, accounts rootPasswordChecker) {
	if config.LoopbackListen(cfg.Server.Listen) {
		return
	}
	def, err := accounts.RootUsesDefaultPassword(ctx)
	if err != nil || !def {
		return
	}
	log.Printf("！！！警告：根账号 SimpleOps 还在用初始密码，而网页监听的是别的机器也能连的地址（%s）。"+
		"知道初始密码的人都能登录并管理用户：请尽快用根账号登录网页，在左下角头像菜单里修改密码。", cfg.Server.Listen)
}

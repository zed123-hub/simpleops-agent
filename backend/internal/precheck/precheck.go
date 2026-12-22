// Package precheck 是部署前的“预检”（命令 simpleops-check）：检查配置和资源登记是否正确、凭据是否就位、
// 登记的主机、中间件和 MCP 接入能不能连上。它只读，不修改任何东西。
//
// 项目管理者把账号交给 Agent、登记好资源之后，用它确认 Agent 真的能用。
//
// 用法：
//
//	simpleops-check -config configs/config.yaml          检查文件、凭据和数据库
//	simpleops-check -config configs/config.yaml -probe   另外实际连接每台主机和中间件
//	simpleops-check db -config configs/config.yaml       只检查数据库（版本、表结构、备份）
//
// 每项检查输出一行：[通过] / [提示] / [警告] / [失败]，最后汇总。有失败时退出码为 1。
//
// simpleops-check 和服务是同一个程序：安装包里它是指向 simpleops-server 的链接，程序看自己是用哪个名字启动的
// （cmd/simpleops-server/main.go）。以前是单独一个程序，里面九成代码和服务一样，白占 17 MB。
package precheck

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/prometheus"
	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// checker 记录检查结果。
type checker struct{ failed, warned int }

func (c *checker) pass(format string, args ...any) { fmt.Printf("[通过] "+format+"\n", args...) }
func (c *checker) warn(format string, args ...any) {
	c.warned++
	fmt.Printf("[警告] "+format+"\n", args...)
}

// note 打印一条不算警告的提示（例如新装时还没填模型 Key，这是正常的）。
func (c *checker) note(format string, args ...any) { fmt.Printf("[提示] "+format+"\n", args...) }
func (c *checker) fail(format string, args ...any) {
	c.failed++
	fmt.Printf("[失败] "+format+"\n", args...)
}

// Main 执行一次预检，args 是命令名后面的参数，返回退出码（有失败时是 1）。
func Main(args []string) int {
	if len(args) > 0 && args[0] == "db" {
		return dbMain(args[1:])
	}
	fs := flag.NewFlagSet("simpleops-check", flag.ExitOnError)
	configPath := fs.String("config", "configs/config.yaml", "服务配置文件路径")
	probe := fs.Bool("probe", false, "实际连接登记的主机和中间件")
	_ = fs.Parse(args) // ExitOnError：写错参数时已经打印用法并退出

	c := &checker{}
	cfg, err := config.Load(*configPath)
	if err != nil {
		c.fail("服务配置：%v", err)
		return 1
	}
	c.pass("服务配置 %s", *configPath)

	if cfg.Model.Provider == "openai_compatible" {
		if _, err := secretref.Resolve(cfg.Model.APIKeyRef); err != nil {
			// 模型平时在网页上添加（存在数据库里），config.yaml 的 model 段只在数据库里一个模型都没有时导入一次，
			// 所以这里没有 Key 不算问题，新装时更是正常的。
			c.note("配置文件里没有模型 API Key（%s）：模型在网页上手引导第 1 步或“设定 › 模型”里添加，已经加过就不用管这一行", cfg.Model.APIKeyRef)
		} else {
			c.pass("模型 API Key 已就位（%s，模型 %s）", cfg.Model.APIKeyRef, cfg.Model.Model)
		}
	} else {
		c.warn("当前使用演示模型（model.provider=demo），答复不是真实大模型的分析")
	}
	if cfg.Server.AccessTokenRef == "" {
		if err := config.CheckListenToken(cfg.Server.Listen, false); err != nil {
			c.fail("%v", err)
		} else {
			c.warn("没有配置安装令牌，网页不用登录，只适合本机开发（监听 %s）", cfg.Server.Listen)
		}
	} else if _, err := secretref.Resolve(cfg.Server.AccessTokenRef); err != nil {
		c.fail("安装令牌（%s）：%v", cfg.Server.AccessTokenRef, err)
	}

	checkDatabase(c, cfg, false)

	inv, err := inventory.Load(cfg.Inventory.Path)
	if err != nil {
		c.fail("资源登记：%v", err)
		return 1
	}
	c.pass("资源登记 %s", cfg.Inventory.Path)

	for _, summary := range inv.Scopes() {
		checkEnvironment(c, inv, summary.Scope, *probe)
	}

	code := c.summary()
	if !*probe {
		fmt.Println("提示：加上 -probe 可以实际连接每台主机和中间件。")
	}
	return code
}

// summary 打印汇总，返回退出码。
func (c *checker) summary() int {
	fmt.Printf("\n检查完成：%d 项失败，%d 项警告。\n", c.failed, c.warned)
	if c.failed > 0 {
		return 1
	}
	return 0
}

// checkEnvironment 检查一个环境里的所有主机和中间件。
func checkEnvironment(c *checker, inv *inventory.Inventory, scope inventory.Scope, probe bool) {
	env, _ := inv.Environment(scope)
	ctx := context.Background()

	for i := range env.Hosts {
		host := &env.Hosts[i]
		ref := scope.ResourceRef(host.ID)
		if _, err := secretref.Resolve(host.SSH.CredentialRef); err != nil {
			c.fail("%s SSH 凭据：%v", ref, err)
			continue
		}
		if host.SSH.InsecureSkipHostKeyCheck {
			c.warn("%s 没有校验主机指纹（insecure_skip_host_key_check），只适合开发环境", ref)
		}
		if !probe {
			c.pass("%s SSH 凭据已就位", ref)
			continue
		}

		// 先拿主机指纹，方便管理员核对后填进登记。
		fingerprint, err := sshexec.FetchHostKeyFingerprint(ctx, host.Address, host.SSH.SSHPort())
		if err != nil {
			c.fail("%s 连接 SSH：%v", ref, err)
			continue
		}
		if host.SSH.HostKeyFingerprint != "" && host.SSH.HostKeyFingerprint != fingerprint {
			c.fail("%s 主机指纹不符：登记 %s，实际 %s", ref, host.SSH.HostKeyFingerprint, fingerprint)
			continue
		}
		c.pass("%s 主机指纹 %s", ref, fingerprint)

		// 再用只读账号执行一条最简单的命令，确认能登录。
		executor := sshexec.NewExecutor(15*time.Second, 4096, 1)
		result, err := executor.Run(ctx, host, "id")
		if err != nil {
			c.fail("%s 用 %s 登录执行命令：%v", ref, host.SSH.User, err)
			continue
		}
		identity := strings.TrimSpace(result.Stdout)
		if strings.HasPrefix(identity, "uid=0(") {
			c.warn("%s 登录账号是 root，请项目管理者改为专用只读账号（参考 docs/examples/create-readonly-ssh-user.sh）", ref)
		} else if groups := sshexec.PowerGroups(identity); len(groups) > 0 {
			c.warn("%s 登录账号在 %s 组里，能用 sudo 提权或等同 root，请改为专用只读账号（参考 docs/examples/create-readonly-ssh-user.sh）",
				ref, strings.Join(groups, "、"))
		} else {
			c.pass("%s 只读账号登录正常：%s", ref, identity)
		}
	}

	for _, mw := range env.Middlewares {
		ref := scope.ResourceRef(mw.ID)
		if mw.Auth.CredentialRef != "" {
			if _, err := secretref.Resolve(mw.Auth.CredentialRef); err != nil {
				c.fail("%s 凭据：%v", ref, err)
				continue
			}
		}
		if !probe || mw.URL == "" {
			c.pass("%s（%s）登记正常", ref, mw.Type)
			continue
		}
		checkMiddleware(c, ref, mw)
	}

	// 告警来源：令牌要能读到，否则监控系统推来的告警会被一律拒绝。
	for _, source := range env.AlertSources {
		ref := scope.ResourceRef(source.ID)
		if token, err := secretref.Resolve(source.TokenRef); err != nil || strings.TrimSpace(token) == "" {
			c.fail("%s 告警来源令牌（%s）：%v", ref, source.TokenRef, err)
		} else {
			c.pass("%s 告警来源（%s）令牌已就位，推送地址 /api/v1/alerts/%s/%s/%s",
				ref, source.Type, scope.ProjectID, scope.Environment, source.ID)
		}
	}
	// 通知规则存在数据库里（资源管理 › 环境卡片 › 通知规则），这里不连库检查，只提醒旧写法。

	for _, server := range env.MCPServers {
		checkMCPServer(c, scope.ResourceRef(server.ID), server, probe)
	}
}

// checkMCPServer 检查一个 MCP 接入：凭据是否就位；-probe 时实际连接并列出允许的工具。
func checkMCPServer(c *checker, ref string, server inventory.MCPServer, probe bool) {
	for name, credRef := range server.SecretEnv {
		if _, err := secretref.Resolve(credRef); err != nil {
			c.fail("%s secret_env.%s：%v", ref, name, err)
			return
		}
	}
	for name, value := range server.SecretHeaders {
		// 值可以写成“Bearer <引用>”，只解析引用部分（和 mcpclient 发请求时一样）。
		_, credRef := inventory.SplitSecretHeader(value)
		if _, err := secretref.Resolve(credRef); err != nil {
			c.fail("%s secret_headers.%s：%v", ref, name, err)
			return
		}
	}
	if !probe {
		c.pass("%s MCP 接入登记正常（允许 %d 个工具）", ref, len(server.AllowedTools))
		return
	}

	manager := mcpclient.NewManager("simpleops-check", nil)
	defer manager.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	tools, missing, err := manager.Tools(ctx, ref, server)
	if err != nil {
		c.fail("%s 连接 MCP：%v", ref, err)
		return
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
		// MCP 服务自己声明的“只读”标记仅供参考，不能代替只读账号；没有声明时提醒管理者确认。
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			c.warn("%s 的工具 %s 没有声明自己是只读的，请确认它不会修改数据", ref, tool.Name)
		}
	}
	if len(missing) > 0 {
		c.warn("%s 没有提供这些登记允许的工具：%s", ref, strings.Join(missing, "、"))
	}
	c.pass("%s MCP 连接正常，可调用的工具：%s", ref, strings.Join(names, "、"))
}

// checkMiddleware 实际访问一个中间件。
func checkMiddleware(c *checker, ref string, mw inventory.Middleware) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	switch mw.Type {
	case inventory.MiddlewarePrometheus:
		auth := prometheus.Auth{}
		if secret, _ := secretref.ResolveOptional(mw.Auth.CredentialRef); secret != "" {
			if mw.Auth.Method == "bearer" {
				auth.BearerToken = secret
			} else {
				auth.Username, auth.Password = mw.Auth.Username, secret
			}
		}
		if err := prometheus.NewClient(mw.URL, auth, 10*time.Second).Ping(ctx); err != nil {
			c.fail("%s Prometheus 查询：%v", ref, err)
			return
		}
		c.pass("%s Prometheus 可以查询", ref)
	default:
		// 其它登记了网址的中间件：只确认网址能打开（Grafana 有 /api/health）。
		target := strings.TrimRight(mw.URL, "/")
		if mw.Type == inventory.MiddlewareGrafana {
			target += "/api/health"
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			c.fail("%s 访问 %s：%v", ref, target, err)
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			c.warn("%s 访问 %s 返回 HTTP %d", ref, target, resp.StatusCode)
			return
		}
		c.pass("%s 可以访问（HTTP %d）", ref, resp.StatusCode)
	}
}

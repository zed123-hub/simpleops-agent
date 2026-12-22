package httpapi

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/connector/prometheus"
	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// 首次使用引导（设计见 docs/design/16“首次使用引导”）用到的接口：
//   - GET/PUT /me/onboarding：自己的引导进度（任何登录的人；普通账号只用来记“小卡片看过了”）；
//   - POST /credentials/keypair：Agent 自己生成一把 SSH 钥匙，私钥进凭据保管处，只返回公钥（管理员）；
//   - POST /hosts/probe：服务器“测试连接”，先拿指纹给人核对，再用只读账号跑几条查看命令（管理员）；
//   - POST /middlewares/probe：Prometheus“测试连接”，查一次 up 看有多少监控对象（管理员）；
//   - POST /inventory/move：搬服务器（连同勾选的中间件、MCP 服务、告警来源），见 inventory/move.go（管理员）。
// 后面四个都会写操作日志；测试连接连不上也返回 200（ok=false + 白话原因），页面照样显示，日志照样记。

// readonlyScript 是建只读账号的脚本名（安装包 deploy/ 里），引导第 2 步给管理员一条运行它的命令。
const readonlyScript = "add-readonly-account.sh"

// deployDir 是安装后脚本所在的目录（三种安装包都一样），引导里给管理员的命令用它拼出来。
const deployDir = "/usr/share/simpleops-agent/deploy"

// localAddresses 返回这台服务器的非回环 IPv4 地址：登记别的服务器时，只读账号要限定“只允许从 Agent 这台机器登录”。
func localAddresses() []string {
	list := []string{}
	ifaces, err := net.Interfaces()
	if err != nil {
		return list
	}
	for _, iface := range ifaces {
		if virtualInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && !ipNet.IP.IsLoopback() && ipNet.IP.To4() != nil && !ipNet.IP.IsLinkLocalUnicast() {
				list = append(list, ipNet.IP.String())
			}
		}
	}
	return list
}

// virtualInterfacePrefixes 是容器和虚拟化软件建的网卡（docker0、k3s 的 cni0 / flannel.1 等）。
// 它们的地址从别的机器连不到，列出来只会让人选错，所以不列（和 install.sh 打印网址时的规则一样）。
var virtualInterfacePrefixes = []string{"docker", "br-", "veth", "cni", "podman", "virbr", "flannel", "cali", "vxlan", "kube", "lxc"}

func virtualInterface(name string) bool {
	for _, p := range virtualInterfacePrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// getMyOnboarding GET /me/onboarding：自己的引导进度，加上引导页面要用的几样东西。
func (h *Handlers) getMyOnboarding(c *gin.Context) {
	p := principalOf(c)
	hostname, _ := os.Hostname()
	resp := gin.H{
		"persist": false,
		"state":   access.Onboarding{Upgraded: true, FirstVisitSeen: true}, // 不是账号（安装令牌、开发模式）：不自动弹
	}
	// 主机名、脚本路径、本机地址只有登记服务器时要用，只给管理员；普通账号只看到一张小卡片。
	if p.Role.Allows(access.RoleAdmin) {
		resp["hostname"] = hostname
		resp["readonly_script"] = deployDir + "/" + readonlyScript
		resp["local_addresses"] = localAddresses()
	}
	if h.Access == nil || p.UserID == 0 {
		c.JSON(http.StatusOK, resp)
		return
	}
	ctx := c.Request.Context()
	state, err := h.Access.Onboarding(ctx, p.UserID)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, err.Error())
		return
	}
	resp["persist"], resp["state"] = true, state
	if started, err := h.Access.FirstOnboardingDone(ctx); err == nil && started != nil {
		resp["started_at"] = started
	}
	// 只告诉根账号自己：密码还是不是安装时的 SimpleOps（欢迎页提醒一句，不强制改）。
	if p.Root {
		if def, err := h.Access.RootUsesDefaultPassword(ctx); err == nil {
			resp["default_password"] = def
		}
	}
	c.JSON(http.StatusOK, resp)
}

// putMyOnboarding PUT /me/onboarding：记下走到哪一步、跳过了哪几步、点了“以后再说”。走完时写一条操作日志。
func (h *Handlers) putMyOnboarding(c *gin.Context) {
	if !h.accessReady(c) {
		return
	}
	var req access.OnboardingUpdate
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式不对")
		return
	}
	p := principalOf(c)
	state, finished, err := h.Access.UpdateOnboarding(c.Request.Context(), p.UserID, req)
	if err != nil { // 包括不是登录账号（安装令牌、开发模式）的 access.ErrNoAccount
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	c.Set(ctxAudited, true) // 每走一步不记日志，只记“走完了”
	if finished {
		summary := "走完首次使用引导，开始使用 SimpleOps Agent"
		if len(state.Skipped) > 0 {
			summary += "（跳过了：" + strings.Join(state.Skipped, "、") + "）"
		}
		h.audit(c, "onboarding.done", "user", strconv.Itoa(int(p.UserID)), summary, nil)
	}
	c.JSON(http.StatusOK, gin.H{"state": state})
}

// keyCommentPattern 是公钥末尾说明里允许的字符（主机名里别的字符换成 -），保证命令里不用加引号。
var keyCommentPattern = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// keypairRequest 是生成钥匙的请求：name 是凭据名（不填自动起，例如 ssh-key-20261211-103000）。
type keypairRequest struct {
	Name string `json:"name"`
}

// createKeypair POST /credentials/keypair：生成一把 ed25519 钥匙。
// 私钥直接写进凭据保管处（只写不读），不经过页面、不写日志；返回公钥、凭据引用和建只读账号的脚本位置。
func (h *Handlers) createKeypair(c *gin.Context) {
	if h.Credentials == nil {
		errorJSON(c, http.StatusServiceUnavailable, "没有启用凭据保管")
		return
	}
	var req keypairRequest
	if c.Request.ContentLength != 0 { // 可以什么都不传
		if err := c.ShouldBindJSON(&req); err != nil {
			errorJSON(c, http.StatusBadRequest, "请求格式不对")
			return
		}
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "ssh-key-" + time.Now().Format("20060102-150405")
	}
	if h.Credentials.Exists(name) {
		errorJSON(c, http.StatusConflict, fmt.Sprintf("已经有叫 %s 的凭据了，换个名字（生成钥匙不会覆盖已有的凭据）", name))
		return
	}
	hostname, _ := os.Hostname()
	comment := "simpleops-agent@" + strings.Trim(keyCommentPattern.ReplaceAllString(hostname, "-"), "-")
	pair, err := sshexec.GenerateKeyPair(comment)
	if err != nil {
		errorJSON(c, http.StatusInternalServerError, "生成钥匙失败："+err.Error())
		return
	}
	info, err := h.Credentials.Put(name, pair.PrivatePEM)
	if err != nil {
		errorJSON(c, http.StatusBadRequest, err.Error())
		return
	}
	h.audit(c, "credentials.keypair.create", "credential", name,
		fmt.Sprintf("生成 SSH 钥匙 %s（公钥指纹 %s）", name, pair.Fingerprint), nil)
	c.JSON(http.StatusOK, gin.H{
		"name": info.Name, "ref": info.Ref, "public_key": pair.AuthorizedKey, "fingerprint": pair.Fingerprint,
		"readonly_script": deployDir + "/" + readonlyScript,
	})
}

// hostProbeRequest 是服务器“测试连接”的请求：
//   - 只填 address、port：第一步，只拿主机指纹给人核对；
//   - 带上 host（含 ssh 账号、凭据引用和核对过的 host_key_fingerprint）：第二步，登录跑几条查看命令。
type hostProbeRequest struct {
	Address string          `json:"address"`
	Port    int             `json:"port"`
	Host    *inventory.Host `json:"host"`
}

// probeHost POST /hosts/probe：服务器测试连接（引导第 2 步、资源页的服务器表单共用）。
func (h *Handlers) probeHost(c *gin.Context) {
	var req hostProbeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 40*time.Second)
	defer cancel()

	if req.Host == nil {
		address, port := strings.TrimSpace(req.Address), req.Port
		if port == 0 {
			port = 22
		}
		if address == "" || port < 1 || port > 65535 {
			errorJSON(c, http.StatusBadRequest, "请填写地址和端口")
			return
		}
		key, err := sshexec.FetchHostKey(ctx, address, port)
		h.audit(c, "hosts.probe.fingerprint", "host", address,
			fmt.Sprintf("测试连接 %s：获取主机指纹（%s）", net.JoinHostPort(address, strconv.Itoa(port)), probeOutcome(err)), nil)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "problem": sshexec.Explain(err, address, port, "")})
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true, "host_key": key})
		return
	}

	host := *req.Host
	host.Address = strings.TrimSpace(host.Address)
	switch {
	case host.Address == "" || host.SSH.User == "":
		errorJSON(c, http.StatusBadRequest, "请填写地址和登录账号")
		return
	case host.SSH.AuthMethod != "private_key" && host.SSH.AuthMethod != "password":
		errorJSON(c, http.StatusBadRequest, "认证方式只能是私钥或密码")
		return
	case host.SSH.HostKeyFingerprint == "" && !host.SSH.InsecureSkipHostKeyCheck:
		errorJSON(c, http.StatusBadRequest, "请先核对主机指纹")
		return
	}
	if err := secretref.Validate(host.SSH.CredentialRef); err != nil {
		errorJSON(c, http.StatusBadRequest, "凭据引用不对："+err.Error())
		return
	}
	port := host.SSH.SSHPort()
	executor := sshexec.NewExecutor(15*time.Second, 4096, 1)
	result, err := executor.Probe(ctx, &host)
	h.audit(c, "hosts.probe", "host", host.ID,
		fmt.Sprintf("测试连接服务器 %s（账号 %s）：%s", net.JoinHostPort(host.Address, strconv.Itoa(port)), host.SSH.User, probeOutcome(err)), nil)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "problem": sshexec.Explain(err, host.Address, port, host.SSH.User)})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "result": result})
}

// probeOutcome 是操作日志里的结果说明（只写成功或失败的白话原因，不写原始错误里的细节）。
func probeOutcome(err error) string {
	if err == nil {
		return "成功"
	}
	return "失败"
}

// middlewareProbeRequest 是中间件“测试连接”的请求：一份还没保存的中间件登记。
type middlewareProbeRequest struct {
	Middleware inventory.Middleware `json:"middleware"`
}

// middlewareProblem 是中间件测试连接失败时的白话说明。
type middlewareProblem struct {
	Code    string `json:"code"` // credential / auth / not_found / not_prometheus / refused / dns / timeout / tls / unknown
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// probeMiddleware POST /middlewares/probe：Prometheus 测试连接，查一次 up，返回有多少监控对象、几个是 down。
func (h *Handlers) probeMiddleware(c *gin.Context) {
	var req middlewareProbeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	mw := req.Middleware
	if mw.Type != inventory.MiddlewarePrometheus {
		errorJSON(c, http.StatusBadRequest, "目前只有 Prometheus 能测试连接")
		return
	}
	if !strings.HasPrefix(mw.URL, "http://") && !strings.HasPrefix(mw.URL, "https://") {
		errorJSON(c, http.StatusBadRequest, "请填写完整的地址，例如 http://127.0.0.1:9090")
		return
	}
	var auth prometheus.Auth
	if mw.Auth.Method == "basic" || mw.Auth.Method == "bearer" {
		secret, err := secretref.Resolve(mw.Auth.CredentialRef)
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"ok": false, "problem": middlewareProblem{
				Code: "credential", Message: "账号的凭据读不到", Hint: "重新填一次密码或令牌。", Detail: err.Error()}})
			return
		}
		if mw.Auth.Method == "bearer" {
			auth.BearerToken = secret
		} else {
			auth.Username, auth.Password = mw.Auth.Username, secret
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	series, err := prometheus.NewClient(mw.URL, auth, 10*time.Second).QueryInstant(ctx, "up", time.Now())
	h.audit(c, "middlewares.probe", "middleware", mw.ID, fmt.Sprintf("测试连接 Prometheus %s：%s", mw.URL, probeOutcome(err)), nil)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "problem": explainPrometheus(err)})
		return
	}
	down, downCount := []string{}, 0
	for _, s := range series {
		if len(s.Samples) == 0 || s.Samples[0].Value != 0 {
			continue
		}
		downCount++
		if len(down) < 5 {
			down = append(down, strings.TrimSpace(s.Labels["job"]+" "+s.Labels["instance"]))
		}
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "targets": len(series), "down": downCount, "down_examples": down})
}

// explainPrometheus 把 Prometheus 查询的错误翻译成白话。
func explainPrometheus(err error) middlewareProblem {
	text := err.Error()
	p := middlewareProblem{Detail: text}
	switch {
	case strings.Contains(text, "HTTP 401") || strings.Contains(text, "HTTP 403"):
		p.Code, p.Message, p.Hint = "auth", "地址对了，但账号或令牌不对", "检查认证方式和凭据。"
	case strings.Contains(text, "HTTP 404"):
		p.Code, p.Message, p.Hint = "not_found", "这个地址上没有 Prometheus 的查询接口", "地址只填到端口（例如 http://127.0.0.1:9090），后面不用加 /graph；有前缀的话带上前缀。"
	case strings.Contains(text, "无法解析"):
		p.Code, p.Message, p.Hint = "not_prometheus", "这个地址返回的不是 Prometheus 的数据", "确认地址指向 Prometheus，而不是 Grafana 或别的网页。"
	case strings.Contains(text, "connection refused"):
		p.Code, p.Message, p.Hint = "refused", "连得到这台机器，但端口上没有服务", "确认 Prometheus 在运行、端口填对了（默认 9090）。"
	case strings.Contains(text, "no such host"):
		p.Code, p.Message, p.Hint = "dns", "找不到这个主机名", "检查地址有没有写错。"
	case strings.Contains(text, "Timeout") || strings.Contains(text, "deadline exceeded") || strings.Contains(text, "timeout"):
		p.Code, p.Message, p.Hint = "timeout", "连接超时", "地址不对，或者防火墙挡住了。"
	case strings.Contains(text, "certificate"):
		p.Code, p.Message, p.Hint = "tls", "HTTPS 证书校验没通过", "证书是自签的话，请改用内网的 http 地址，或者让管理员换成受信任的证书。"
	default:
		p.Code, p.Message = "unknown", "连不上 Prometheus"
	}
	return p
}

// moveInventory POST /inventory/move：把一台服务器连同勾选的中间件、MCP 服务、告警来源搬到另一个环境（一次性保存）。
func (h *Handlers) moveInventory(c *gin.Context) {
	if h.Editor == nil {
		errorJSON(c, http.StatusServiceUnavailable, "资源登记不可修改")
		return
	}
	var req inventory.Move
	if err := c.ShouldBindJSON(&req); err != nil {
		errorJSON(c, http.StatusBadRequest, "请求格式错误："+err.Error())
		return
	}
	result, err := h.Editor.Move(req)
	if err != nil {
		h.respondInventoryChange(c, h.Inventory.Scopes(), err)
		return
	}
	h.auditStdioMCP(c, result.StdioMCP)
	h.audit(c, "inventory.move", "host", req.HostID, fmt.Sprintf("把 %s 从 %s/%s 搬到 %s/%s",
		strings.Join(result.Moved, "、"), req.FromProject, req.FromEnv, req.ToProject, req.ToEnv), nil)
	log.Printf("资源登记：%s 从 %s/%s 搬到 %s/%s", strings.Join(result.Moved, "、"), req.FromProject, req.FromEnv, req.ToProject, req.ToEnv)
	c.JSON(http.StatusOK, gin.H{"ok": true, "moved": result.Moved, "alert_source_url": result.AlertSourceURL, "scopes": h.Inventory.Scopes()})
}

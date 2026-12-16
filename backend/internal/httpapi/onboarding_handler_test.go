package httpapi

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/credstore"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// onboardingInventory 是新装时的登记：只有默认项目、默认环境，什么资源都没有；另有一个 shop/prod 用来测搬迁。
const onboardingInventory = `{
  "version": 1,
  "projects": [
    {"id": "default", "name": "默认项目", "environments": [{"id": "default", "name": "默认环境", "timezone": "Asia/Tokyo", "hosts": [], "middlewares": []}]},
    {"id": "shop", "name": "商城", "environments": [{"id": "prod", "name": "生产", "timezone": "Asia/Tokyo", "hosts": [], "middlewares": []}]}
  ]
}`

type onboardingEnv struct {
	router    http.Handler
	access    *access.Service
	credDir   string
	invPath   string
	rootToken string
}

func newOnboardingEnv(t *testing.T) onboardingEnv {
	t.Helper()
	dir := t.TempDir()
	invPath := filepath.Join(dir, "inventory.json")
	if err := os.WriteFile(invPath, []byte(onboardingInventory), 0o640); err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Load(invPath)
	if err != nil {
		t.Fatal(err)
	}
	svc := access.NewService(storagetest.Gorm(t), "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	credDir := filepath.Join(dir, "credentials")
	router := NewRouter(&Handlers{
		Inventory: inv, Editor: inventory.NewEditor(inv, invPath, nil), Access: svc, Credentials: credstore.New(credDir),
	})
	code, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	if code != http.StatusOK {
		t.Fatalf("根账号登录：%d %v", code, out)
	}
	return onboardingEnv{router: router, access: svc, credDir: credDir, invPath: invPath, rootToken: out["token"].(string)}
}

// 新装系统的根账号：空进度、提醒默认密码；走一步记一步，“以后再说”、重新打开、走完（写操作日志）都按账号存在服务器上。
func TestOnboardingProgress(t *testing.T) {
	env := newOnboardingEnv(t)
	tok := env.rootToken

	code, out := callAs(t, env.router, tok, http.MethodGet, "/api/v1/me/onboarding", "")
	if code != http.StatusOK || out["persist"] != true || out["default_password"] != true {
		t.Fatalf("新装系统：应能保存进度、提醒默认密码：%d %v", code, out)
	}
	if state := out["state"].(map[string]any); len(state) != 0 {
		t.Fatalf("新装系统的根账号应该是空进度（会自动弹引导）：%v", state)
	}
	if !strings.HasSuffix(out["readonly_script"].(string), "/add-readonly-account.sh") {
		t.Fatalf("应该给出建只读账号的脚本位置：%v", out["readonly_script"])
	}

	code, out = callAs(t, env.router, tok, http.MethodPut, "/api/v1/me/onboarding", `{"step":"model"}`)
	state := out["state"].(map[string]any)
	if code != http.StatusOK || state["step"] != "model" || state["started_at"] == nil {
		t.Fatalf("记下走到第 1 步：%d %v", code, out)
	}
	code, out = callAs(t, env.router, tok, http.MethodPut, "/api/v1/me/onboarding", `{"dismissed":true}`)
	if state := out["state"].(map[string]any); code != http.StatusOK || state["dismissed_at"] == nil || state["step"] != "model" {
		t.Fatalf("中途退出：记下时间，步骤保留（横幅上“继续上手引导”）：%d %v", code, out)
	}
	code, out = callAs(t, env.router, tok, http.MethodPut, "/api/v1/me/onboarding", `{"restart":true}`)
	if state := out["state"].(map[string]any); code != http.StatusOK || state["dismissed_at"] != nil || state["step"] != "welcome" {
		t.Fatalf("重新打开：从欢迎页开始：%d %v", code, out)
	}

	for _, bad := range []string{`{"step":"nope"}`, `{"skipped":["welcome"]}`} {
		if code, out := callAs(t, env.router, tok, http.MethodPut, "/api/v1/me/onboarding", bad); code != http.StatusBadRequest {
			t.Fatalf("%s 应该 400：%d %v", bad, code, out)
		}
	}

	code, out = callAs(t, env.router, tok, http.MethodPut, "/api/v1/me/onboarding", `{"step":"done","skipped":["host","host"]}`)
	state = out["state"].(map[string]any)
	if code != http.StatusOK || state["done_at"] == nil || len(state["skipped"].([]any)) != 1 {
		t.Fatalf("走完：记下完成时间，跳过的步骤去重：%d %v", code, out)
	}
	logs, _ := env.access.ListLogs(context.Background(), access.LogFilter{Action: "onboarding."})
	if len(logs) != 1 || !strings.Contains(logs[0].Summary, "开始使用 SimpleOps Agent") {
		t.Fatalf("走完应写一条操作日志，而且只写一条：%+v", logs)
	}
	// 再提交一次 done 不会重复记。
	callAs(t, env.router, tok, http.MethodPut, "/api/v1/me/onboarding", `{"step":"done"}`)
	if logs, _ := env.access.ListLogs(context.Background(), access.LogFilter{Action: "onboarding."}); len(logs) != 1 {
		t.Fatalf("重复提交 done 不应再记日志：%d 条", len(logs))
	}
	if _, out := callAs(t, env.router, tok, http.MethodGet, "/api/v1/me/onboarding", ""); out["started_at"] == nil {
		t.Fatalf("上手检查页要显示“开始使用”的日期：%v", out)
	}

	// 安装令牌（脚本）不是账号：读到的是“不弹”，写入被拒绝。
	if _, out := callAs(t, env.router, "install-secret", http.MethodGet, "/api/v1/me/onboarding", ""); out["persist"] != false {
		t.Fatalf("安装令牌不保存进度：%v", out)
	}
	if code, _ := callAs(t, env.router, "install-secret", http.MethodPut, "/api/v1/me/onboarding", `{"step":"model"}`); code != http.StatusBadRequest {
		t.Fatalf("安装令牌写进度应该 400：%d", code)
	}
}

// 生成钥匙：私钥只进凭据保管处（600），返回里只有公钥；同名不覆盖；只读账号不能生成。
func TestCreateKeypair(t *testing.T) {
	env := newOnboardingEnv(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/credentials/keypair", strings.NewReader(`{"name":"simpleops-local"}`))
	req.Header.Set("Authorization", "Bearer "+env.rootToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("生成钥匙：%d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "PRIVATE KEY") || strings.Contains(body, "BEGIN OPENSSH") {
		t.Fatal("返回里不能有私钥")
	}
	if !strings.Contains(body, `"public_key":"ssh-ed25519 `) || !strings.Contains(body, `"ref":"file:`) {
		t.Fatalf("应返回公钥和凭据引用：%s", body)
	}
	info, err := os.Stat(filepath.Join(env.credDir, "simpleops-local"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("私钥应以 600 存进凭据保管处：%v %v", info, err)
	}
	if code, _ := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/credentials/keypair", `{"name":"simpleops-local"}`); code != http.StatusConflict {
		t.Fatalf("同名凭据不能被覆盖，应该 409：%d", code)
	}
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/credentials/keypair", ""); code != http.StatusOK || !strings.HasPrefix(out["name"].(string), "ssh-key-") {
		t.Fatalf("不传名字时自动起名：%d %v", code, out)
	}
	logs, _ := env.access.ListLogs(context.Background(), access.LogFilter{Action: "credentials.keypair"})
	if len(logs) != 2 || strings.Contains(logs[0].Summary, "PRIVATE") {
		t.Fatalf("生成钥匙要写操作日志（不含私钥）：%+v", logs)
	}

	// 只读账号：403。
	if _, err := env.access.CreateUser(context.Background(), access.UserInput{Username: "viewer1", Password: "Viewer-pass-1", Role: access.RoleViewer}, "SimpleOps"); err != nil {
		t.Fatal(err)
	}
	_, login := call(t, env.router, http.MethodPost, "/api/v1/auth/login", `{"username":"viewer1","password":"Viewer-pass-1"}`)
	viewer, _ := login["token"].(string)
	callAs(t, env.router, viewer, http.MethodPut, "/api/v1/me/password", `{"old_password":"Viewer-pass-1","new_password":"Viewer-pass-2x"}`)
	if code, _ := callAs(t, env.router, viewer, http.MethodPost, "/api/v1/credentials/keypair", ""); code != http.StatusForbidden {
		t.Fatalf("只读账号不能生成钥匙：%d", code)
	}
	if code, _ := callAs(t, env.router, viewer, http.MethodPost, "/api/v1/hosts/probe", `{"address":"127.0.0.1"}`); code != http.StatusForbidden {
		t.Fatalf("只读账号不能测试连接：%d", code)
	}
	if code, out := callAs(t, env.router, viewer, http.MethodPut, "/api/v1/me/onboarding", `{"first_visit_seen":true}`); code != http.StatusOK || out["state"].(map[string]any)["first_visit_seen"] != true {
		t.Fatalf("普通账号能记“小卡片看过了”：%d %v", code, out)
	}
	if _, out := callAs(t, env.router, viewer, http.MethodGet, "/api/v1/me/onboarding", ""); out["local_addresses"] != nil || out["hostname"] != nil || out["readonly_script"] != nil || out["default_password"] != nil {
		t.Fatalf("普通账号不该拿到本机地址、主机名、脚本位置、默认密码提醒：%v", out)
	}
}

// 测试连接：服务器端口没开、Prometheus 有 1 个 down，都返回 200 + 白话结果，并写操作日志。
func TestProbeEndpoints(t *testing.T) {
	env := newOnboardingEnv(t)

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/hosts/probe", `{"address":"127.0.0.1","port":`+strconv.Itoa(port)+`}`)
	if code != http.StatusOK || out["ok"] != false {
		t.Fatalf("端口没开：200 + ok=false：%d %v", code, out)
	}
	if p := out["problem"].(map[string]any); p["stage"] != "network" || !strings.Contains(p["message"].(string), "没有 SSH 服务") {
		t.Fatalf("应该说端口上没有 SSH 服务：%v", p)
	}
	if code, _ := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/hosts/probe",
		`{"host":{"id":"x","address":"127.0.0.1","ssh":{"user":"simpleops_ro","auth_method":"private_key","credential_ref":"file:/nope"}}}`); code != http.StatusBadRequest {
		t.Fatalf("没核对指纹不能登录测试：%d", code)
	}

	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != "up" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"job":"node","instance":"127.0.0.1:9100"},"value":[1700000000,"1"]},
			{"metric":{"job":"mysql","instance":"10.0.0.9:9104"},"value":[1700000000,"0"]}]}}`))
	}))
	defer prom.Close()
	code, out = callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/middlewares/probe",
		`{"middleware":{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"`+prom.URL+`"}}`)
	if code != http.StatusOK || out["ok"] != true || out["targets"] != float64(2) || out["down"] != float64(1) {
		t.Fatalf("Prometheus：2 个监控对象、1 个 down：%d %v", code, out)
	}
	if ex := out["down_examples"].([]any); len(ex) != 1 || ex[0] != "mysql 10.0.0.9:9104" {
		t.Fatalf("down 的例子：%v", ex)
	}
	code, out = callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/middlewares/probe",
		`{"middleware":{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"`+prom.URL+`/prefix"}}`)
	if code != http.StatusOK || out["ok"] != false || !strings.Contains(out["problem"].(map[string]any)["message"].(string), "没有 Prometheus") {
		t.Fatalf("地址不对应该说“这个地址上没有 Prometheus 的查询接口”：%d %v", code, out)
	}
	logs, _ := env.access.ListLogs(context.Background(), access.LogFilter{Action: "hosts.probe"})
	mlogs, _ := env.access.ListLogs(context.Background(), access.LogFilter{Action: "middlewares.probe"})
	if len(logs) != 1 || len(mlogs) != 2 {
		t.Fatalf("测试连接要写操作日志：服务器 %d 条、Prometheus %d 条", len(logs), len(mlogs))
	}
}

// 搬服务器：成功时返回搬了什么，失败时 400 + 全部问题，并写操作日志。
func TestMoveEndpoint(t *testing.T) {
	env := newOnboardingEnv(t)
	host := `{"op":"add","kind":"host","project_id":"default","environment":"default","item":{"id":"simpleops-01","name":"simpleops-01","address":"127.0.0.1",
		"ssh":{"user":"simpleops_ro","auth_method":"private_key","credential_ref":"file:/tmp/k","host_key_fingerprint":"SHA256:abc"}}}`
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/changes", host); code != http.StatusOK {
		t.Fatalf("登记这台机器：%d %v", code, out)
	}
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/move",
		`{"from_project":"default","from_env":"default","to_project":"shop","to_env":"prod","host_id":"nope"}`); code != http.StatusBadRequest || out["problems"] == nil {
		t.Fatalf("搬不存在的服务器：400 + 问题：%d %v", code, out)
	}
	code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/move",
		`{"from_project":"default","from_env":"default","to_project":"shop","to_env":"prod","host_id":"simpleops-01"}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("搬服务器：%d %v", code, out)
	}
	raw, _ := os.ReadFile(env.invPath)
	saved, err := inventory.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := saved.Host(inventory.Scope{ProjectID: "shop", Environment: "prod"}, "simpleops-01"); err != nil {
		t.Fatalf("文件里服务器应该在 shop/prod：%v", err)
	}
	logs, _ := env.access.ListLogs(context.Background(), access.LogFilter{Action: "inventory.move"})
	if len(logs) != 1 || !strings.Contains(logs[0].Summary, "default/default 搬到 shop/prod") {
		t.Fatalf("搬迁要写操作日志：%+v", logs)
	}
}

// 凭据列表带“谁在用”：MCP 接入引用了的显示出来，没人用的 used_by 是空数组。
func TestCredentialListShowsUsers(t *testing.T) {
	env := newOnboardingEnv(t)
	tok := env.rootToken
	code, kbTok := callAs(t, env.router, tok, http.MethodPut, "/api/v1/credentials/kb-token", `{"value":"sok_x"}`)
	if code != http.StatusOK {
		t.Fatalf("存凭据：%d %v", code, kbTok)
	}
	if code, out := callAs(t, env.router, tok, http.MethodPut, "/api/v1/credentials/spare", `{"value":"y"}`); code != http.StatusOK {
		t.Fatalf("存凭据：%d %v", code, out)
	}
	item := fmt.Sprintf(`{"id":"kb","name":"知识库","transport":"http","url":"http://127.0.0.1:18900/mcp","secret_headers":{"Authorization":"Bearer %s"},"allowed_tools":["search"]}`, kbTok["ref"])
	if code, out := callAs(t, env.router, tok, http.MethodPost, "/api/v1/inventory/changes",
		`{"op":"add","kind":"mcp_server","project_id":"default","environment":"default","item":`+item+`}`); code != http.StatusOK {
		t.Fatalf("登记 MCP 接入：%d %v", code, out)
	}
	_, out := callAs(t, env.router, tok, http.MethodGet, "/api/v1/credentials", "")
	got := map[string][]any{}
	for _, c := range out["credentials"].([]any) {
		row := c.(map[string]any)
		got[row["name"].(string)] = row["used_by"].([]any)
	}
	if u := got["kb-token"]; len(u) != 1 || u[0].(map[string]any)["id"] != "kb" || u[0].(map[string]any)["kind"] != "mcp_server" {
		t.Fatalf("kb-token 应显示被 MCP 接入 kb 在用：%v", got)
	}
	if u, ok := got["spare"]; !ok || len(u) != 0 {
		t.Fatalf("spare 没人用，used_by 应是空数组：%v", got)
	}
}

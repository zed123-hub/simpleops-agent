package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 子 Agent 名册和置顶的接口：自己的会话能看、能置顶；别人的一律 404；没登录 401；请求写错 400；查过的原始结果不返回。
func TestRosterEndpoints(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	ctx := context.Background()
	if _, err := svc.EnsureRoot(ctx); err != nil {
		t.Fatal(err)
	}
	runner := agent.NewRunner(agent.FixedModel(agent.NewDemoModel(), "demo"), false)
	chatService := chat.NewService(db, inv, runner, tools.Deps{Inventory: inv}, chat.Options{}, agent.Limits{}, chat.Settings{})
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, Chat: chatService})
	login := func(user, pass string) string {
		_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, user, pass))
		token, _ := out["token"].(string)
		return token
	}
	root := login("SimpleOps", "SimpleOps")
	tokens := map[string]string{}
	for _, user := range []string{"alice", "bob"} { // 都是只读角色：能提问的人就能置顶
		callAs(t, router, root, http.MethodPost, "/api/v1/users", fmt.Sprintf(`{"username":%q,"role":"viewer","password":"Init-pass1"}`, user))
		tokens[user] = login(user, "Init-pass1")
		callAs(t, router, tokens[user], http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Next-pass-2"}`)
	}
	_, conv := callAs(t, router, tokens["alice"], http.MethodPost, "/api/v1/conversations", `{"project_id":"demo","environment":"dev"}`)
	path := fmt.Sprintf("/api/v1/conversations/%v/agents", conv["id"])
	id := uint(conv["id"].(float64))
	reply := &chat.Message{ConversationID: id, Role: chat.RoleAssistant, Content: "答复"}
	if err := db.Create(reply).Error; err != nil {
		t.Fatal(err)
	}
	snap := agent.AgentSnapshot{ID: "A1", Title: "查 db01", Brief: "你的活：查 db01", Status: "done", Report: "正常"}
	if err := db.Create(&chat.RunTrace{MessageID: reply.ID, ConversationID: id, Agents: []agent.AgentSnapshot{snap}}).Error; err != nil {
		t.Fatal(err)
	}
	// rc.19 以前的运行记录里还存着查过的原始结果
	if err := db.Exec(`UPDATE run_traces SET agents = jsonb_set(agents, '{0,records}', '[{"tool":"check_host","content":"raw-tool-output"}]')`).Error; err != nil {
		t.Fatal(err)
	}
	pin := fmt.Sprintf(`{"agent":"m%d/A1","pinned":true}`, reply.ID)

	code, out := callAs(t, router, tokens["alice"], http.MethodGet, path, "")
	if code != http.StatusOK || len(out["agents"].([]any)) != 1 || out["max_pins"] != float64(10) || len(out["live_pins"].([]any)) != 0 {
		t.Fatalf("名册：%d %v", code, out)
	}
	code, out = callAs(t, router, tokens["alice"], http.MethodPut, path+"/pin", pin)
	first, _ := out["agents"].([]any)[0].(map[string]any)
	if code != http.StatusOK || first["pinned"] != true || first["pinned_by"] != "alice" || first["brief"] != "你的活：查 db01" {
		t.Fatalf("置顶后应返回改完的名册：%d %v", code, out)
	}
	if strings.Contains(fmt.Sprint(out), "raw-tool-output") {
		t.Fatalf("不能返回查过的原始结果：%v", out)
	}
	for name, c := range map[string]struct {
		token, method, path, body string
		want                      int
	}{
		"别人看":        {tokens["bob"], http.MethodGet, path, "", http.StatusNotFound},
		"别人置顶":       {tokens["bob"], http.MethodPut, path + "/pin", pin, http.StatusNotFound},
		"没登录":        {"", http.MethodGet, path, "", http.StatusUnauthorized},
		"没写 agent":   {tokens["alice"], http.MethodPut, path + "/pin", `{"pinned":true}`, http.StatusBadRequest},
		"没写 pinned":  {tokens["alice"], http.MethodPut, path + "/pin", `{"agent":"m1/A1"}`, http.StatusBadRequest},
		"没有这个":       {tokens["alice"], http.MethodPut, path + "/pin", `{"agent":"m1/A7","pinned":true}`, http.StatusBadRequest},
		"这一轮没在回答":    {tokens["alice"], http.MethodPut, path + "/pin", `{"agent":"A1","pinned":true}`, http.StatusConflict},
		"会话编号不对":     {tokens["alice"], http.MethodGet, "/api/v1/conversations/abc/agents", "", http.StatusBadRequest},
		"安装令牌能看所有会话": {"install-secret", http.MethodGet, path, "", http.StatusOK},
	} {
		if code, out := callAs(t, router, c.token, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s：应返回 %d，得到 %d %v", name, c.want, code, out)
		}
	}
}

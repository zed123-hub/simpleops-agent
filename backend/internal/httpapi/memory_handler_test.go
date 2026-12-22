package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// 个人记忆的接口（docs/design/32）：每个人只能看、改自己的记忆（只读角色也有记忆）；
// 管理员能看别人的、不能改；只有管理员能按环境开关；安装令牌不是账号，没有记忆；凭据不收。
func TestMemoryEndpointsArePerUser(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, UserMemory: usermemory.New(db, usermemory.Config{})})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	login := func(name, role string) string {
		callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"`+name+`","role":"`+role+`","password":"Init-pass1"}`)
		_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"`+name+`","password":"Init-pass1"}`)
		token := out["token"].(string)
		callAs(t, router, token, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"`+name+`-Pass-2"}`)
		return token
	}
	viewer := login("zhaoliu", "viewer")
	ops := login("wangwu", "operator")
	_, me := callAs(t, router, viewer, http.MethodGet, "/api/v1/me", "")
	rawID, _ := json.Marshal(me["user_id"])
	viewerID := string(rawID)
	const q = "?project_id=demo&environment=dev"

	// 只读账号也能写自己的记忆；偏好对所有环境都有用
	code, out := callAs(t, router, viewer, http.MethodPost, "/api/v1/memories"+q, `{"kind":"preference","content":"回答先给结论"}`)
	if code != http.StatusOK {
		t.Fatalf("写自己的记忆：%d %v", code, out)
	}
	mem := out["Memory"].(map[string]any)
	memID := jsonID(mem)
	if mem["environment"] != "" || mem["status"] != "active" {
		t.Fatalf("自己写的偏好应立刻生效、对所有环境都有用：%v", mem)
	}
	code, list := callAs(t, router, viewer, http.MethodGet, "/api/v1/memories"+q, "")
	if code != http.StatusOK || len(list["memories"].([]any)) != 1 {
		t.Fatalf("看自己的记忆：%d %v", code, list)
	}

	// 别人看不到、改不了、删不了
	if _, list := callAs(t, router, ops, http.MethodGet, "/api/v1/memories"+q, ""); len(list["memories"].([]any)) != 0 {
		t.Fatalf("别人看不到我的记忆：%v", list)
	}
	if code, _ := callAs(t, router, ops, http.MethodPatch, "/api/v1/memories/"+memID+"?project_id=demo", `{"content":"乱改"}`); code != http.StatusNotFound {
		t.Fatalf("别人改我的记忆应当作不存在：%d", code)
	}
	if code, _ := callAs(t, router, ops, http.MethodGet, "/api/v1/memories"+q+"&owner_id="+viewerID, ""); code != http.StatusForbidden {
		t.Fatalf("不能带 owner_id 看别人的记忆：%d", code)
	}
	if code, _ := callAs(t, router, ops, http.MethodGet, "/api/v1/memories/"+memID+"?project_id=demo", ""); code != http.StatusNotFound {
		t.Fatalf("别人的一条记忆应当作不存在：%d", code)
	}

	// 严格互不可见：管理员也看不到别人的记忆内容和整理日志，改不了、删不了
	if code, _ := callAs(t, router, admin, http.MethodGet, "/api/v1/memories"+q+"&owner_id="+viewerID, ""); code != http.StatusForbidden {
		t.Fatalf("管理员也不能看别人的记忆：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodGet, "/api/v1/memories/"+memID+"?project_id=demo", ""); code != http.StatusNotFound {
		t.Fatalf("管理员看别人的一条记忆应当作不存在：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodGet, "/api/v1/memories/runs"+q+"&owner_id="+viewerID, ""); code != http.StatusForbidden {
		t.Fatalf("管理员也不能看别人的整理日志：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodPost, "/api/v1/memories"+q+"&owner_id="+viewerID, `{"content":"替他记一条"}`); code != http.StatusForbidden {
		t.Fatalf("管理员不能替别人写记忆：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodDelete, "/api/v1/memories/"+memID+"?project_id=demo", ""); code != http.StatusNotFound {
		t.Fatalf("管理员不能删别人的记忆：%d", code)
	}
	if _, list := callAs(t, router, admin, http.MethodGet, "/api/v1/memories"+q, ""); len(list["memories"].([]any)) != 0 {
		t.Fatalf("管理员自己的列表里不该有别人的记忆：%v", list)
	}
	code, owners := callAs(t, router, admin, http.MethodGet, "/api/v1/memories/owners"+q, "")
	raw, _ := json.Marshal(owners)
	if code != http.StatusOK || !strings.Contains(string(raw), `"owner_name":"zhaoliu"`) || strings.Contains(string(raw), "回答先给结论") {
		t.Fatalf("管理员看谁有记忆（不带内容）：%d %s", code, raw)
	}
	if code, _ := callAs(t, router, viewer, http.MethodGet, "/api/v1/memories/owners"+q, ""); code != http.StatusForbidden {
		t.Fatalf("只有管理员能看谁有记忆：%d", code)
	}

	// 凭据不收；安装令牌不是账号
	if code, _ := callAs(t, router, viewer, http.MethodPost, "/api/v1/memories"+q, `{"content":"数据库密码是 Xk9pQ2vLm8"}`); code != http.StatusBadRequest {
		t.Fatalf("凭据不能进记忆：%d", code)
	}
	if code, _ := callAs(t, router, "install-secret", http.MethodGet, "/api/v1/memories"+q, ""); code != http.StatusBadRequest {
		t.Fatalf("安装令牌不是账号，没有记忆：%d", code)
	}

	// 开关只有管理员能改
	if code, _ := callAs(t, router, ops, http.MethodPut, "/api/v1/memories/settings"+q, `{"enabled":false}`); code != http.StatusForbidden {
		t.Fatalf("不是管理员不能关记忆：%d", code)
	}
	if code, out := callAs(t, router, admin, http.MethodPut, "/api/v1/memories/settings"+q, `{"enabled":false}`); code != http.StatusOK || out["enabled"] != false {
		t.Fatalf("管理员关掉这个环境的记忆：%d %v", code, out)
	}

	// 自己删：立刻删
	if code, _ := callAs(t, router, viewer, http.MethodDelete, "/api/v1/memories/"+memID+"?project_id=demo", ""); code != http.StatusNoContent {
		t.Fatalf("删自己的记忆：%d", code)
	}
	if _, list := callAs(t, router, viewer, http.MethodGet, "/api/v1/memories"+q, ""); len(list["memories"].([]any)) != 0 {
		t.Fatalf("删掉的不再出现：%v", list)
	}
}

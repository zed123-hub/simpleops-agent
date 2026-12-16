package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

const twoProjectLibraries = `{"version": 1, "projects": [
  {"id": "demo", "name": "演示", "environments": [{"id": "dev", "name": "开发", "timezone": "UTC", "hosts": [], "middlewares": []}]},
  {"id": "shop", "name": "商城", "environments": [{"id": "prod", "name": "生产", "timezone": "UTC", "hosts": [], "middlewares": []}]}
]}`

// 一个知识库平台给几套 Agent 共用：令牌限定了项目，只能看、写自己的项目，也只能用检索和写入那几个接口。
func TestTokenLimitedToProjects(t *testing.T) {
	inv, err := inventory.Parse([]byte(twoProjectLibraries))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.GormKnowledge(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kb := rag.NewService(rag.Options{DB: db, Queue: jobs.NewPGQueue(db), Sealer: sealer})
	router := NewKnowledgeRouter(&Handlers{Inventory: inv, Access: svc, Knowledge: kb, KB: &KnowledgeSite{Version: "test"}})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	code, doc := callAs(t, router, admin, http.MethodPost, "/api/v1/knowledge/documents", `{"project_id":"demo","environment":"dev","title":"demo 手册","content":"内容"}`)
	if code != http.StatusCreated {
		t.Fatalf("建文档失败：%d %v", code, doc)
	}
	demoDoc := doc["document"].(map[string]any)["id"]

	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/tokens", `{"name":"x","role":"operator","projects":["nope"]}`); code != http.StatusBadRequest {
		t.Fatalf("不存在的项目应该拒绝：%d %v", code, out)
	}
	code, created := callAs(t, router, admin, http.MethodPost, "/api/v1/tokens", `{"name":"商城的 Agent","role":"operator","projects":["shop"]}`)
	if code != http.StatusCreated {
		t.Fatalf("建令牌失败：%d %v", code, created)
	}
	shop := created["raw"].(string)
	_, created = callAs(t, router, admin, http.MethodPost, "/api/v1/tokens", `{"name":"不限","role":"viewer"}`)
	all := created["raw"].(string)

	// 平台信息和项目列表只有 shop
	_, info := callAs(t, router, shop, http.MethodGet, "/api/v1/info", "")
	if ps := info["projects"].([]any); len(ps) != 1 || ps[0].(map[string]any)["id"] != "shop" {
		t.Fatalf("限定 shop 的令牌应该只看到 shop：%v", info["projects"])
	}
	_, info = callAs(t, router, all, http.MethodGet, "/api/v1/info", "")
	if ps := info["projects"].([]any); len(ps) != 2 {
		t.Fatalf("不限的令牌应该看到两个项目：%v", info["projects"])
	}

	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodGet, "/api/v1/knowledge/documents?project_id=demo&environment=dev", "", http.StatusForbidden},
		{http.MethodGet, "/api/v1/knowledge/documents?project_id=shop&environment=prod", "", http.StatusOK},
		{http.MethodGet, fmt.Sprintf("/api/v1/knowledge/documents/%v", demoDoc), "", http.StatusForbidden},
		{http.MethodGet, "/api/v1/knowledge/trash", "", http.StatusForbidden}, // 不在允许的接口里
		{http.MethodPost, "/api/v1/knowledge/integration/documents", `{"project_id":"demo","environment":"dev","title":"a","content":"a","origin":"devwork"}`, http.StatusForbidden},
		{http.MethodPost, "/api/v1/knowledge/integration/documents", `{"project_id":"shop","environment":"prod","title":"a","content":"a","origin":"devwork"}`, http.StatusCreated},
	} {
		if code, out := callAs(t, router, shop, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s %s：想要 %d，得到 %d %v", c.method, c.path, c.want, code, out)
		}
	}
	if code, out := callAs(t, router, all, http.MethodGet, fmt.Sprintf("/api/v1/knowledge/documents/%v", demoDoc), ""); code != http.StatusOK {
		t.Fatalf("不限的令牌应该能看 demo 的文档：%d %v", code, out)
	}
}

// 接口令牌：还能用的不能直接删记录（要先作废），作废后可以从列表里删掉。
func TestDeleteRevokedToken(t *testing.T) {
	db := storagetest.GormKnowledge(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	inv, err := inventory.Parse([]byte(twoProjectLibraries))
	if err != nil {
		t.Fatal(err)
	}
	router := NewKnowledgeRouter(&Handlers{Inventory: inv, Access: svc, KB: &KnowledgeSite{Version: "test"}})
	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	_, created := callAs(t, router, admin, http.MethodPost, "/api/v1/tokens", `{"name":"试用","role":"viewer"}`)
	id := int(created["token"].(map[string]any)["id"].(float64))
	path := fmt.Sprintf("/api/v1/tokens/%d", id)

	if code, _ := callAs(t, router, admin, http.MethodDelete, path+"/record", ""); code != http.StatusConflict {
		t.Fatalf("还能用的令牌不能直接删记录：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodDelete, path, ""); code != http.StatusOK {
		t.Fatalf("作废失败：%d", code)
	}
	if code, _ := callAs(t, router, admin, http.MethodDelete, path+"/record", ""); code != http.StatusNoContent {
		t.Fatalf("作废后应能删记录：%d", code)
	}
	_, list := callAs(t, router, admin, http.MethodGet, "/api/v1/tokens", "")
	if tokens := list["tokens"].([]any); len(tokens) != 0 {
		t.Fatalf("删掉后列表应为空：%v", tokens)
	}
	if code, _ := callAs(t, router, admin, http.MethodDelete, path+"/record", ""); code != http.StatusNotFound {
		t.Fatalf("删过的再删应是 404：%d", code)
	}
}

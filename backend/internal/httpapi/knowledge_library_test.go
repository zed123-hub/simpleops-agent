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

// 按环境分库（docs/design/19）：新建要明确放进哪个库；通用库只有管理员能改；换库只有管理员能做。
func TestKnowledgeLibraryPermissions(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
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
	router := NewKnowledgeRouter(&Handlers{Inventory: inv, Access: svc, Knowledge: kb})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"wangwu","role":"operator","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"wangwu","password":"Init-pass1"}`)
	operator := out["token"].(string)
	callAs(t, router, operator, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Wangwu-pass-2"}`)

	create := func(token, body string) (int, map[string]any) {
		t.Helper()
		return callAs(t, router, token, http.MethodPost, "/api/v1/knowledge/documents", body)
	}

	// 没说放进哪个库、环境不存在、两个都填：都拒绝。
	for _, body := range []string{
		`{"project_id":"demo","title":"a","content":"a"}`,
		`{"project_id":"demo","environment":"nope","title":"a","content":"a"}`,
		`{"project_id":"demo","environment":"dev","common":true,"title":"a","content":"a"}`,
	} {
		if code, out := create(admin, body); code != http.StatusBadRequest {
			t.Fatalf("应该拒绝 %s：%d %v", body, code, out)
		}
	}

	// 运维能写环境库，不能写通用库；管理员都能。
	code, devDoc := create(operator, `{"project_id":"demo","environment":"dev","title":"dev 手册","content":"dev 内容"}`)
	if code != http.StatusCreated {
		t.Fatalf("运维应该能写 dev 环境库：%d %v", code, devDoc)
	}
	if code, out := create(operator, `{"project_id":"demo","common":true,"title":"通用","content":"通用内容"}`); code != http.StatusForbidden {
		t.Fatalf("运维不能写通用库：%d %v", code, out)
	}
	code, commonDoc := create(admin, `{"project_id":"demo","common":true,"title":"通用","content":"通用内容"}`)
	if code != http.StatusCreated {
		t.Fatalf("管理员能写通用库：%d %v", code, commonDoc)
	}
	commonID := commonDoc["document"].(map[string]any)["id"]
	devID := devDoc["document"].(map[string]any)["id"]

	// 改已有文档：通用库里的运维改不了，环境库里的可以。
	path := fmt.Sprintf("/api/v1/knowledge/documents/%v", commonID)
	if code, out := callAs(t, router, operator, http.MethodPatch, path, `{"title":"改名"}`); code != http.StatusForbidden {
		t.Fatalf("运维不能改通用库的文档：%d %v", code, out)
	}
	if code, out := callAs(t, router, operator, http.MethodDelete, path, ""); code != http.StatusForbidden {
		t.Fatalf("运维不能删通用库的文档：%d %v", code, out)
	}
	if code, out := callAs(t, router, operator, http.MethodPatch, fmt.Sprintf("/api/v1/knowledge/documents/%v", devID), `{"title":"dev 手册 v2"}`); code != http.StatusOK {
		t.Fatalf("运维能改环境库的文档：%d %v", code, out)
	}

	// 目录：同样的规则。
	code, folder := callAs(t, router, admin, http.MethodPost, "/api/v1/knowledge/folders", `{"project_id":"demo","common":true,"name":"通用目录"}`)
	if code != http.StatusCreated {
		t.Fatalf("管理员建通用库目录：%d %v", code, folder)
	}
	if code, out := callAs(t, router, operator, http.MethodDelete, fmt.Sprintf("/api/v1/knowledge/folders/%v", folder["id"]), ""); code != http.StatusForbidden {
		t.Fatalf("运维不能删通用库的目录：%d %v", code, out)
	}
	if _, list := callAs(t, router, operator, http.MethodGet, "/api/v1/knowledge/folders?project_id=demo&environment=dev", ""); len(list["folders"].([]any)) != 0 {
		t.Fatalf("dev 库里不该有通用库的目录：%v", list)
	}

	// 换库只有管理员能做；换完后来源卡片查到的是现在的库。
	movePath := fmt.Sprintf("/api/v1/knowledge/documents/%v/library", devID)
	if code, _ := callAs(t, router, operator, http.MethodPost, movePath, `{"common":true}`); code != http.StatusForbidden {
		t.Fatalf("运维不能换库：%d", code)
	}
	if code, out := callAs(t, router, admin, http.MethodPost, movePath, `{"common":true}`); code != http.StatusOK || out["environment"] != "" {
		t.Fatalf("管理员把文档换到通用库：%d %v", code, out)
	}
	_, states := callAs(t, router, admin, http.MethodPost, "/api/v1/knowledge/citations", fmt.Sprintf(`{"document_ids":[%v]}`, devID))
	if docs := states["documents"].([]any); len(docs) != 1 || docs[0].(map[string]any)["environment"] != "" {
		t.Fatalf("引用状态要带上现在的库：%v", states)
	}
}

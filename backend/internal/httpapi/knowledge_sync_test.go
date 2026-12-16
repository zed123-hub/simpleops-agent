package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/kbsync"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 知识库 Git 同步：绑定/修改只有管理员，立即同步运维可以；同步来的文件夹和文档在页面上只读。
func TestKnowledgeGitSyncGuards(t *testing.T) {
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
	// 队列传 nil：排的同步不会真去连仓库。
	gs := kbsync.NewService(db, kb, inv, nil, nil, kbsync.Config{WorkDir: t.TempDir()})
	router := NewKnowledgeRouter(&Handlers{Inventory: inv, Access: svc, Knowledge: kb, GitSync: gs})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"wangwu","role":"operator","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"wangwu","password":"Init-pass1"}`)
	operator := out["token"].(string)
	callAs(t, router, operator, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Wangwu-pass-2"}`)

	body := `{"project_id":"demo","environment":"dev","new_folder":"设计资料","repo_url":"https://git.example.com/a/docs.git","path":"设计"}`
	if code, out := callAs(t, router, operator, http.MethodPost, "/api/v1/knowledge/git-sources", body); code != http.StatusForbidden {
		t.Fatalf("运维不能绑定 Git：%d %v", code, out)
	}
	code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/knowledge/git-sources", body)
	if code != http.StatusCreated {
		t.Fatalf("管理员绑定：%d %v", code, out)
	}
	src := out["source"].(map[string]any)
	srcID, rootID := src["id"], src["folder_id"]
	if out["run"] == nil || src["name"] != "docs/设计" {
		t.Fatalf("绑定后排第一次同步、默认名称：%v", out)
	}
	if code, out := callAs(t, router, admin, http.MethodPost, "/api/v1/knowledge/git-sources",
		`{"project_id":"demo","environment":"dev","new_folder":"x","repo_url":"https://u:p@git.example.com/a.git"}`); code != http.StatusBadRequest {
		t.Fatalf("地址里带令牌要拒绝：%d %v", code, out)
	}
	code, out = callAs(t, router, admin, http.MethodGet, "/api/v1/knowledge/git-sources?project_id=demo&environment=dev", "")
	if list := out["sources"].([]any); code != http.StatusOK || len(list) != 1 || list[0].(map[string]any)["running"] == nil {
		t.Fatalf("来源列表带上排队中的同步：%d %v", code, out)
	}
	syncPath := fmt.Sprintf("/api/v1/knowledge/git-sources/%v/sync", srcID)
	if code, out := callAs(t, router, operator, http.MethodPost, syncPath, ""); code != http.StatusConflict {
		t.Fatalf("已经在排队时再点立即同步：%d %v", code, out)
	}
	db.Exec(`UPDATE kb_sync_runs SET status = 'done'`)
	if code, out := callAs(t, router, operator, http.MethodPost, syncPath, ""); code != http.StatusAccepted {
		t.Fatalf("运维能立即同步：%d %v", code, out)
	}

	// 模拟同步进来一篇文档（建出子文件夹“网络”）。
	root := uint(rootID.(float64))
	item, err := kb.ImportSynced(context.Background(), rag.SyncedFile{Library: rag.Library{ProjectID: "demo", Environment: "dev"},
		RootFolderID: root, SourceID: uint(srcID.(float64)), Path: "网络/vpc.md", Data: []byte("# VPC\n"), By: "Git 同步"})
	if err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf("/api/v1/knowledge/documents/%d", item.DocumentID)
	_, view := callAs(t, router, operator, http.MethodGet, doc, "")
	if view["synced"] != true || view["origin"] != "git" {
		t.Fatalf("文档详情标出只读：%v", view)
	}
	sub := uint(view["folder_id"].(float64))

	conflict := []struct{ method, path, body string }{
		{http.MethodPut, doc + "/content", `{"content":"改"}`},
		{http.MethodPost, doc + "/move", `{"folder_id":null}`},
		{http.MethodDelete, doc, ""},
		{http.MethodPost, "/api/v1/knowledge/documents", fmt.Sprintf(`{"project_id":"demo","environment":"dev","folder_id":%d,"title":"手写","content":"x"}`, sub)},
		{http.MethodPost, "/api/v1/knowledge/folders", fmt.Sprintf(`{"project_id":"demo","environment":"dev","parent_id":%d,"name":"子"}`, root)},
		{http.MethodPatch, fmt.Sprintf("/api/v1/knowledge/folders/%d", sub), `{"name":"改名"}`},
		{http.MethodDelete, fmt.Sprintf("/api/v1/knowledge/folders/%d", root), ""},
	}
	for _, c := range conflict {
		if code, out := callAs(t, router, operator, c.method, c.path, c.body); code != http.StatusConflict || out["synced"] != true {
			t.Errorf("%s %s 应该拒绝（只读）：%d %v", c.method, c.path, code, out)
		}
	}
	// 说明信息照常改；绑定的那一层可以改名。
	if code, out := callAs(t, router, operator, http.MethodPatch, doc, `{"title":"VPC","owner":"张三"}`); code != http.StatusOK {
		t.Fatalf("负责人可以改：%d %v", code, out)
	}
	if code, out := callAs(t, router, operator, http.MethodPatch, fmt.Sprintf("/api/v1/knowledge/folders/%d", root), `{"name":"设计书"}`); code != http.StatusOK {
		t.Fatalf("绑定的文件夹可以改名：%d %v", code, out)
	}

	// 解除绑定后变回普通的。
	if code, out := callAs(t, router, operator, http.MethodDelete, fmt.Sprintf("/api/v1/knowledge/git-sources/%v", srcID), ""); code != http.StatusForbidden {
		t.Fatalf("运维不能解除绑定：%d %v", code, out)
	}
	db.Exec(`UPDATE kb_sync_runs SET status = 'done'`)
	if code, out := callAs(t, router, admin, http.MethodDelete, fmt.Sprintf("/api/v1/knowledge/git-sources/%v", srcID), ""); code != http.StatusOK {
		t.Fatalf("解除绑定：%d %v", code, out)
	}
	if code, out := callAs(t, router, operator, http.MethodPut, doc+"/content", `{"content":"现在能改了"}`); code != http.StatusOK {
		t.Fatalf("解除后能改：%d %v", code, out)
	}
}

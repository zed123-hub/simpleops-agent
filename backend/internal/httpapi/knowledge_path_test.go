package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 整个文件夹上传时浏览器把文件名里的目录去掉，相对路径用 paths 字段按顺序单独传，
// 所选文件夹那一层（最外层）不建目录；文档列表返回带扩展名的显示名，文档详情返回以知识库为根的路径。
func TestKnowledgeUploadFolder(t *testing.T) {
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
	root := out["token"].(string)

	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	w.WriteField("project_id", "demo")
	w.WriteField("environment", "dev")
	for _, f := range []struct{ rel, content string }{
		{"运维资料/值班/交接班.md", "# 交接班\n\n交接时检查告警。\n"},
		{"运维资料/值班/夜班/巡检.md", "# 巡检\n\n每两小时巡检一次。\n"},
	} {
		part, _ := w.CreateFormFile("files", f.rel) // 浏览器实际只给文件名，服务端也只取文件名
		part.Write([]byte(f.content))
		w.WriteField("paths", f.rel)
	}
	w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/knowledge/upload", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+root)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("上传失败：%d %s", rec.Code, rec.Body.String())
	}
	res := map[string]any{}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if counts := res["counts"].(map[string]any); counts["created"] != float64(2) {
		t.Fatalf("应该新建 2 篇：%v", res)
	}

	if _, common := callAs(t, router, root, http.MethodGet, "/api/v1/knowledge/documents?project_id=demo", ""); len(common["documents"].([]any)) != 0 {
		t.Fatalf("传进 dev 环境库的文档不该出现在通用库：%v", common)
	}
	code, list := callAs(t, router, root, http.MethodGet, "/api/v1/knowledge/documents?project_id=demo&environment=dev", "")
	docs, _ := list["documents"].([]any)
	if code != http.StatusOK || len(docs) != 2 {
		t.Fatalf("文档列表：%d %v", code, list)
	}
	var patrolID any
	for _, d := range docs {
		m := d.(map[string]any)
		if m["title"] == "巡检" {
			patrolID = m["id"]
			if m["display_name"] != "巡检.md" || m["file_name"] != "巡检.md" {
				t.Fatalf("巡检的显示名不对：%v", m)
			}
		}
	}
	path := fmt.Sprintf("/api/v1/knowledge/documents/%v", patrolID)
	code, view := callAs(t, router, root, http.MethodGet, path, "")
	if code != http.StatusOK || fmt.Sprint(view["folder_path"]) != "[值班 夜班]" || view["path"] != "/值班/夜班/巡检.md" {
		t.Fatalf("所选文件夹那一层不建，应该是 /值班/夜班/巡检.md：%d %v %v", code, view["folder_path"], view["path"])
	}
}

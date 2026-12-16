package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 原件接口：上传 → 原件信息 / 内容 / 下载（记操作日志）/ Excel 一屏；
// 文字版打过码的原件只有运维及以上能看；内容不变时浏览器缓存直接用（304）。
func TestKnowledgeFileEndpoints(t *testing.T) {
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
	callAs(t, router, root, http.MethodPost, "/api/v1/users", `{"username":"lisi","role":"viewer","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"lisi","password":"Init-pass1"}`)
	viewer := out["token"].(string)
	callAs(t, router, viewer, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Lisi-pass-2"}`)

	xlsx, err := os.ReadFile("../docparse/testdata/capacity.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	upload := func(files map[string][]byte) map[string]any {
		var body bytes.Buffer
		w := multipart.NewWriter(&body)
		w.WriteField("project_id", "demo")
		w.WriteField("common", "true") // 根账号是管理员，可以放进通用库
		w.WriteField("sensitive", "mask")
		for name, data := range files {
			part, _ := w.CreateFormFile("files", name)
			part.Write(data)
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
		out := map[string]any{}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	drawio := []byte(`<mxfile><diagram name="网络拓扑"><mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/>
<mxCell id="a" value="web-01" vertex="1" parent="1"><mxGeometry x="0" y="0" width="80" height="40" as="geometry"/></mxCell>
<mxCell id="b" value="db-01" vertex="1" parent="1"><mxGeometry x="200" y="0" width="80" height="40" as="geometry"/></mxCell>
<mxCell id="c" value="JDBC" edge="1" parent="1" source="a" target="b"><mxGeometry relative="1" as="geometry"/></mxCell>
</root></mxGraphModel></diagram></mxfile>`)
	res := upload(map[string][]byte{"容量表.xlsx": xlsx, "密码.md": []byte("# 连接\n\npassword=Sup3rSecret99\n"), "网络拓扑.drawio": drawio})
	ids := map[string]any{}
	for _, item := range res["items"].([]any) {
		m := item.(map[string]any)
		ids[m["name"].(string)] = m["document_id"]
	}
	xlsxPath := fmt.Sprintf("/api/v1/knowledge/documents/%v/versions/1", ids["容量表.xlsx"])
	secretPath := fmt.Sprintf("/api/v1/knowledge/documents/%v/versions/1", ids["密码.md"])
	drawioPath := fmt.Sprintf("/api/v1/knowledge/documents/%v/versions/1", ids["网络拓扑.drawio"])

	// 原件信息：只读角色也能看没打码的原件。
	if code, info := callAs(t, router, viewer, http.MethodGet, xlsxPath+"/file/info", ""); code != http.StatusOK || info["kind"] != "xlsx" {
		t.Fatalf("原件信息：%d %v", code, info)
	}
	// 下载：文件名、类型、长度、安全头，内容一字不差；记操作日志。
	req := httptest.NewRequest(http.MethodGet, xlsxPath+"/file?download=1", nil)
	req.Header.Set("Authorization", "Bearer "+viewer)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	h := rec.Header()
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), xlsx) ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") || !strings.Contains(h.Get("Content-Disposition"), "%E5%AE%B9%E9%87%8F") ||
		h.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox") ||
		h.Get("Content-Length") != fmt.Sprint(len(xlsx)) {
		t.Fatalf("下载原件不对：%d %v", rec.Code, h)
	}
	// 同一个原件再取：带 ETag 时 304，不再传内容。
	req = httptest.NewRequest(http.MethodGet, xlsxPath+"/file", nil)
	req.Header.Set("Authorization", "Bearer "+viewer)
	req.Header.Set("If-None-Match", h.Get("ETag"))
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("内容没变时应该 304：%d", rec.Code)
	}
	_, logs := callAs(t, router, root, http.MethodGet, "/api/v1/audit-logs?action=knowledge.file", "")
	if entries, _ := logs["logs"].([]any); len(entries) != 1 || !strings.Contains(fmt.Sprint(entries[0]), "容量表.xlsx") {
		t.Fatalf("下载原件应该记一条操作日志：%v", logs)
	}

	// Excel 一屏。
	code, sheet := callAs(t, router, viewer, http.MethodGet, xlsxPath+"/sheet?first=1&limit=5", "")
	if code != http.StatusOK || sheet["sheet"] != "容量表" || len(sheet["rows"].([]any)) != 5 {
		t.Fatalf("Excel 一屏：%d %v", code, sheet)
	}

	// draw.io 简图：只读角色也能看；不是图时 400。
	code, view := callAs(t, router, viewer, http.MethodGet, drawioPath+"/diagram?page=1", "")
	if code != http.StatusOK || view["nodes"] != float64(2) || view["edges"] != float64(1) ||
		!strings.Contains(fmt.Sprint(view["svg"]), "JDBC") || fmt.Sprint(view["pages"]) != "[网络拓扑]" {
		t.Fatalf("draw.io 简图：%d %v", code, view)
	}
	if code, info := callAs(t, router, viewer, http.MethodGet, drawioPath+"/file/info", ""); code != http.StatusOK || info["kind"] != "drawio" {
		t.Fatalf("draw.io 原件信息：%d %v", code, info)
	}
	if code, _ := callAs(t, router, viewer, http.MethodGet, xlsxPath+"/diagram", ""); code != http.StatusBadRequest {
		t.Fatalf("不是图时看简图应该 400，实际 %d", code)
	}

	// 打过码的原件：只读角色 403，运维及以上能看（原件里是原文）。
	if code, out := callAs(t, router, viewer, http.MethodGet, secretPath+"/file", ""); code != http.StatusForbidden || !strings.Contains(fmt.Sprint(out["error"]), "敏感信息") {
		t.Fatalf("只读角色不应看到含敏感信息的原件：%d %v", code, out)
	}
	req = httptest.NewRequest(http.MethodGet, secretPath+"/file", nil)
	req.Header.Set("Authorization", "Bearer "+root)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Fatalf("文字类原件应该按纯文字给出：%d %v", rec.Code, rec.Header())
	}
	if code, _ := callAs(t, router, root, http.MethodGet, secretPath+"/sheet", ""); code != http.StatusBadRequest {
		t.Fatalf("不是 Excel 时按工作表查看应该 400，实际 %d", code)
	}
}

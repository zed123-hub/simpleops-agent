package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
)

// newTestDocs 在临时目录放一份安装包副本（只读副本，不联网）。
func newTestDocs(t *testing.T) *productdocs.Docs {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"index.md":         "# SimpleOps 使用手册\n\n- [MCP 接入](resources-mcp.md)：接 GitHub、GitLab。\n",
		"resources-mcp.md": "# MCP 接入\n\n## 模板\n\n示例地址 https://192.0.2.10/mcp。\n\n## 凭据\n\n从下拉框选。\n",
	}
	for name, body := range files {
		path := filepath.Join(dir, "zh", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	docs, err := productdocs.New(productdocs.Config{LocalDir: dir, Version: "v0.8.2"})
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

func buildDocsToolset(t *testing.T, docs *productdocs.Docs, sw Switches) (*Toolset, *evidence.Recorder) {
	t.Helper()
	inv, err := inventory.Parse([]byte(mcpTestInventory))
	if err != nil {
		t.Fatal(err)
	}
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv, ProductDocs: docs},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder, Switches: sw})
	if err != nil {
		t.Fatal(err)
	}
	return ts, recorder
}

func callDocs(t *testing.T, ts *Toolset, args string) Output {
	t.Helper()
	tl := findTool(t, ts, NameReadSimpleOpsDocs)
	if tl == nil {
		t.Fatal("应提供 read_simpleops_docs")
	}
	raw, err := tl.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var out Output
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReadSimpleOpsDocsRecordsProductDocEvidence(t *testing.T) {
	ts, recorder := buildDocsToolset(t, newTestDocs(t), nil)
	if !ts.ProductDocs {
		t.Fatal("提供了工具时 Toolset.ProductDocs 应为 true（提示词据此加规则）")
	}

	out := callDocs(t, ts, `{}`)
	data, _ := json.Marshal(out.Data)
	if out.Status != "ok" || !strings.Contains(string(data), `"page":"resources-mcp"`) {
		t.Fatalf("不带页名应返回目录和可取的页：%s", data)
	}

	out = callDocs(t, ts, `{"page":"resources-mcp","section":"模板"}`)
	data, _ = json.Marshal(out.Data)
	for _, want := range []string{"192.0.2.10", "不是当前环境的资料", `"version":"v0.8.2"`, `"source":"安装包副本"`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("结果里应有 %q：%s", want, data)
		}
	}
	if strings.Contains(string(data), "从下拉框选") {
		t.Fatalf("指定小节时只返回那一节：%s", data)
	}
	items := recorder.All()
	last := items[len(items)-1]
	if last.Kind != evidence.KindProductDoc || last.ProductDoc == nil || last.ProductDoc.Page != "resources-mcp" ||
		last.ProductDoc.Section != "模板" || last.Title != "SimpleOps 官方文档：MCP 接入 › 模板" || last.Summary != "v0.8.2 · 安装包副本" {
		t.Fatalf("应记一条官方文档证据：%+v", last)
	}

	out = callDocs(t, ts, `{"page":"../../etc/passwd"}`)
	data, _ = json.Marshal(out.Data)
	if out.Status != "error" || !strings.Contains(out.Summary, "目录里没有") || !strings.Contains(string(data), "resources-mcp") {
		t.Fatalf("目录里没有的页要拒绝，并把目录交给模型重选：%+v %s", out, data)
	}
}

func TestReadSimpleOpsDocsOnlyWhenAvailableAndEnabled(t *testing.T) {
	ts, _ := buildDocsToolset(t, nil, nil)
	if findTool(t, ts, NameReadSimpleOpsDocs) != nil || ts.ProductDocs || len(ts.Disabled) != 0 {
		t.Fatal("没有官方文档来源时不提供工具，也不算停用")
	}
	empty, err := productdocs.New(productdocs.Config{LocalDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if ts, _ = buildDocsToolset(t, empty, nil); findTool(t, ts, NameReadSimpleOpsDocs) != nil {
		t.Fatal("副本目录里没有目录页、也没填联网地址时不提供工具")
	}
	ts, _ = buildDocsToolset(t, newTestDocs(t), fakeSwitches{builtins: map[string]bool{NameReadSimpleOpsDocs: true}})
	if findTool(t, ts, NameReadSimpleOpsDocs) != nil || ts.ProductDocs || len(ts.Disabled) != 1 {
		t.Fatalf("资源管理里停用后不交给模型，并写进提示词的停用列表：%v", ts.Disabled)
	}
}

package credstore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

func TestPutListDelete(t *testing.T) {
	store := New(t.TempDir())

	info, err := store.Put("grafana_token", "  glsa_secret_value \n")
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	// 写进去的凭据能通过引用读出来（Agent 用的就是这条路）。
	value, err := secretref.Resolve(info.Ref)
	if err != nil || value != "glsa_secret_value" {
		t.Fatalf("通过引用读取应得到去掉空白的原值，得到 %q, %v", value, err)
	}
	stat, _ := os.Stat(strings.TrimPrefix(info.Ref, "file:"))
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("凭据文件权限应为 600，实际 %v", stat.Mode().Perm())
	}

	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].Name != "grafana_token" {
		t.Fatalf("列表应只有一个凭据，得到 %v, %v", list, err)
	}
	// 列表的 JSON 里绝不能出现凭据内容。
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), "glsa_secret_value") {
		t.Fatal("列表里不应包含凭据内容")
	}

	if err := store.Delete("grafana_token"); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if err := store.Delete("grafana_token"); err != ErrNotFound {
		t.Fatalf("重复删除应返回 ErrNotFound，得到 %v", err)
	}
}

func TestRejectsBadNames(t *testing.T) {
	dir := t.TempDir()
	store := New(filepath.Join(dir, "credentials"))
	for _, name := range []string{"../escape", "a/b", ".hidden", "", strings.Repeat("x", 65)} {
		if _, err := store.Put(name, "v"); err == nil {
			t.Errorf("凭据名 %q 应被拒绝", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); err == nil {
		t.Fatal("不应写到凭据目录外面")
	}
	if _, err := store.Put("empty", "   "); err == nil {
		t.Fatal("空内容应被拒绝")
	}
}

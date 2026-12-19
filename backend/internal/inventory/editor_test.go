package inventory

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newTestEditor 把 validJSON 写进临时目录，返回编辑器、登记和文件路径。
func newTestEditor(t *testing.T) (*Editor, *Inventory, string, *int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "inventory.json")
	if err := os.WriteFile(path, []byte(validJSON), 0o640); err != nil {
		t.Fatal(err)
	}
	inv, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	return NewEditor(inv, path, func() { changes++ }), inv, path, &changes
}

var devScope = Scope{ProjectID: "demo", Environment: "dev"}

const newHost = `{"id": "vm-02", "name": "第二台", "address": "192.0.2.11",
  "ssh": {"user": "simpleops_ro", "auth_method": "private_key",
          "credential_ref": "file:/etc/simpleops/keys/simpleops_ro", "host_key_fingerprint": "SHA256:def"}}`

func TestEditorAddUpdateDeleteHost(t *testing.T) {
	editor, inv, path, changes := newTestEditor(t)

	// 新增
	_, err := editor.Apply(Change{Op: OpAdd, Kind: KindHost, ProjectID: "demo", Environment: "dev", Item: []byte(newHost)})
	if err != nil {
		t.Fatalf("新增主机失败: %v", err)
	}
	if _, err := inv.Host(devScope, "vm-02"); err != nil {
		t.Fatalf("新增后内存里的登记应立即生效: %v", err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("保存后的文件应能重新加载: %v", err)
	}
	if _, err := reloaded.Host(devScope, "vm-02"); err != nil {
		t.Fatalf("新增的主机应写进文件: %v", err)
	}

	// 修改
	updated := strings.Replace(newHost, "第二台", "第二台（改名）", 1)
	_, err = editor.Apply(Change{Op: OpUpdate, Kind: KindHost, ProjectID: "demo", Environment: "dev", ID: "vm-02", Item: []byte(updated)})
	if err != nil {
		t.Fatalf("修改主机失败: %v", err)
	}
	if host, _ := inv.Host(devScope, "vm-02"); host.Name != "第二台（改名）" {
		t.Fatalf("修改没有生效，名字是 %q", host.Name)
	}

	// 删除
	if _, err := editor.Apply(Change{Op: OpDelete, Kind: KindHost, ProjectID: "demo", Environment: "dev", ID: "vm-02"}); err != nil {
		t.Fatalf("删除主机失败: %v", err)
	}
	if _, err := inv.Host(devScope, "vm-02"); err == nil {
		t.Fatal("删除后不应再找到主机")
	}

	if *changes != 3 {
		t.Fatalf("每次成功修改都应通知一次，实际 %d 次", *changes)
	}
	backups, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "inventory-backups", "inventory-*.json"))
	if len(backups) != 3 {
		t.Fatalf("每次修改前都应备份一份，实际 %d 份", len(backups))
	}
}

func TestEditorRejectsBadChanges(t *testing.T) {
	editor, inv, path, changes := newTestEditor(t)
	before, _ := os.ReadFile(path)

	cases := map[string]Change{
		"ID 重复":   {Op: OpAdd, Kind: KindHost, ProjectID: "demo", Environment: "dev", Item: []byte(strings.Replace(newHost, "vm-02", "vm-01", 1))},
		"修改时改 ID": {Op: OpUpdate, Kind: KindHost, ProjectID: "demo", Environment: "dev", ID: "vm-01", Item: []byte(newHost)},
		"未知字段（例如明文密码）": {Op: OpAdd, Kind: KindHost, ProjectID: "demo", Environment: "dev",
			Item: []byte(strings.Replace(newHost, `"name"`, `"password": "x", "name"`, 1))},
		"校验不通过（地址为空）": {Op: OpAdd, Kind: KindHost, ProjectID: "demo", Environment: "dev",
			Item: []byte(strings.Replace(newHost, "192.0.2.11", "", 1))},
		"删除被引用的 Grafana": {Op: OpDelete, Kind: KindMiddleware, ProjectID: "demo", Environment: "dev", ID: "grafana"},
		"环境不存在":          {Op: OpAdd, Kind: KindHost, ProjectID: "demo", Environment: "prod", Item: []byte(newHost)},
		"种类不对":           {Op: OpAdd, Kind: "database", ProjectID: "demo", Environment: "dev", Item: []byte(newHost)},
	}
	for name, change := range cases {
		_, err := editor.Apply(change)
		var validation *ValidationError
		if !errors.As(err, &validation) || len(validation.Problems) == 0 {
			t.Errorf("%s：应返回带问题列表的校验错误，实际 %v", name, err)
		}
	}

	after, _ := os.ReadFile(path)
	if string(before) != string(after) || *changes != 0 {
		t.Fatal("修改失败时不应改动文件，也不应发出通知")
	}
	if _, err := inv.Host(devScope, "vm-01"); err != nil {
		t.Fatal("修改失败时内存里的登记应保持原样")
	}
}

func TestEditorReplaceAll(t *testing.T) {
	editor, inv, _, _ := newTestEditor(t)

	if _, err := editor.ReplaceAll([]byte(`{"version": 1, "projects": []}`)); err == nil {
		t.Fatal("没有项目的登记应被拒绝")
	}
	doc, err := editor.Document()
	if err != nil {
		t.Fatal(err)
	}
	renamed := strings.Replace(string(doc), "演示项目", "演示项目（新）", 1)
	if _, err := editor.ReplaceAll([]byte(renamed)); err != nil {
		t.Fatalf("替换完整登记失败: %v", err)
	}
	if project, _ := inv.Project("demo"); project.Name != "演示项目（新）" {
		t.Fatalf("替换后应立即生效，项目名是 %q", project.Name)
	}
}

// 一套 Agent 只管一个项目：不能新增项目、不能改项目 ID、不能删掉最后一个；改名字和描述可以。
func TestEditorSingleProject(t *testing.T) {
	editor, inv, _, _ := newTestEditor(t)
	editor.SingleProject = true
	if len(inv.Projects()) != 1 {
		t.Fatalf("测试数据应该只有一个项目，现在 %d 个", len(inv.Projects()))
	}

	_, err := editor.Apply(Change{Op: OpAdd, Kind: KindProject, Item: []byte(`{"id": "other", "name": "别的项目", "environments": []}`)})
	if err == nil || !strings.Contains(err.Error(), "只管一个项目") {
		t.Fatalf("新增第二个项目应被拒绝：%v", err)
	}
	if _, err := editor.Apply(Change{Op: OpDelete, Kind: KindProject, ID: "demo"}); err == nil {
		t.Fatalf("删掉唯一的项目应被拒绝：%v", err)
	}
	doc, _ := editor.Document()
	if _, err := editor.ReplaceAll([]byte(strings.Replace(string(doc), `"id": "demo"`, `"id": "demo2"`, 1))); err == nil || !strings.Contains(err.Error(), "ID 建好后不能改") {
		t.Fatalf("改项目 ID 应被拒绝：%v", err)
	}
	renamed := strings.Replace(string(doc), "演示项目", "支付系统", 1)
	if _, err := editor.ReplaceAll([]byte(renamed)); err != nil {
		t.Fatalf("改项目名字应该可以：%v", err)
	}
	if project, _ := inv.Project("demo"); project.Name != "支付系统" {
		t.Fatalf("改名没生效：%q", project.Name)
	}
}

// 以前的版本留下的多项目登记：可以删到一个，不能再加。
func TestCheckSingleProjectLegacy(t *testing.T) {
	two := File{Projects: []Project{{ID: "a"}, {ID: "b"}}}
	if msg := checkSingleProject(two, File{Projects: []Project{{ID: "a"}}}); msg != "" {
		t.Fatalf("删到一个应该可以：%s", msg)
	}
	if msg := checkSingleProject(two, two); msg != "" {
		t.Fatalf("不动项目、只改别的应该可以：%s", msg)
	}
	if msg := checkSingleProject(two, File{Projects: []Project{{ID: "a"}, {ID: "b"}, {ID: "c"}}}); msg == "" {
		t.Fatal("再加一个应该被拒绝")
	}
}

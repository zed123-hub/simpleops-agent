package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestSharedFilesConfirmed 是真正起作用的检查：共有文件改了、名单没更新时失败，
// 提醒改的人到另一个仓库看看。
func TestSharedFilesConfirmed(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..") // 测试在自己的包目录里运行
	changed, err := changedFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) > 0 {
		t.Error(reminder(changed))
	}
}

// repo 在临时目录里摆一个仓库。
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"backend", "frontend/src", "deploy", filepath.Dir(listFile)} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files[listFile] = files[listFile] + "" // 没给名单时是空的
	for name, text := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func rewrite(t *testing.T, root, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func changedIn(t *testing.T, root string) []string {
	t.Helper()
	changed, err := changedFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

const queue = "package jobs\n\nimport \"github.com/zed123-hub/simpleops-agent/internal/background\"\n\nfunc claim() {}\nfunc complete() {}\nfunc fail() {}\n"

func TestCompareFindsSharedFilesAndLaterChangesAreReported(t *testing.T) {
	ours := repo(t, map[string]string{
		"backend/jobs/jobs.go":      queue,
		"backend/jobs/jobs_test.go": "package jobs\n",
		"backend/agent/runner.go":   "package agent\n",
		"backend/app/app.go":        "package app\nfunc agentOnly() {}\nfunc moreAgent() {}\n",
		"frontend/src/theme.ts":     "const KEY = 'agent-theme'\nexport function a() {}\nexport function b() {}\nexport function c() {}\nexport function d() {}\n",
	})
	theirs := repo(t, map[string]string{
		"backend/jobs/jobs.go":      strings.ReplaceAll(queue, "simpleops-agent", "simpleops-knowledge"),
		"backend/jobs/jobs_test.go": "package jobs\n",
		"backend/app/app.go":        "package app\nfunc knowledgeOnly() {}\nfunc moreKnowledge() {}\n",
		"frontend/src/theme.ts":     "const KEY = 'kb-theme'\nexport function a() {}\nexport function b() {}\nexport function c() {}\nexport function d() {}\n",
	})
	if err := compare(ours, theirs, true); err != nil {
		t.Fatal(err)
	}
	list, err := readList(ours)
	if err != nil {
		t.Fatal(err)
	}
	// 只在一边有的、同名但写的是两回事的、测试，都不算共有
	want := []string{"backend/jobs/jobs.go", "frontend/src/theme.ts"}
	if got := sortedNames(list); !slices.Equal(got, want) {
		t.Fatalf("名单是 %v，应该是 %v", got, want)
	}
	if changed := changedIn(t, ours); len(changed) != 0 {
		t.Fatalf("刚更新完名单，不该有改过的：%v", changed)
	}

	// Windows 上检出时换行变成 CRLF，不算改过
	rewrite(t, ours, "backend/jobs/jobs.go", strings.ReplaceAll(queue, "\n", "\r\n"))
	if changed := changedIn(t, ours); len(changed) != 0 {
		t.Fatalf("只有换行符不同也被当成改过：%v", changed)
	}

	// 真改了一行、删了一个文件：都要提醒
	rewrite(t, ours, "backend/jobs/jobs.go", queue+"func abandon() {}\n")
	if err := os.Remove(filepath.Join(ours, "frontend/src/theme.ts")); err != nil {
		t.Fatal(err)
	}
	if got, want := changedIn(t, ours), []string{"backend/jobs/jobs.go", "frontend/src/theme.ts（文件不见了）"}; !slices.Equal(got, want) {
		t.Fatalf("改过的是 %v，应该是 %v", got, want)
	}

	// 确认以后不再提醒，删掉的文件从名单里去掉
	if err := updateList(ours); err != nil {
		t.Fatal(err)
	}
	if changed := changedIn(t, ours); len(changed) != 0 {
		t.Fatalf("更新名单后还在提醒：%v", changed)
	}
	if list, _ = readList(ours); len(list) != 1 {
		t.Fatalf("删掉的文件还在名单里：%v", list)
	}
}

func TestDifferentLines(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"one line\ntwo line\n", "one line\ntwo line\n", 0},
		{"one line\ntwo line\n", "one line\nTWO line\n", 2},
		{"one line\ntwo line\n", "one line\n", 1},
		{"one line\ntwo line\n", "two line\none line\n", 1}, // 顺序不同也不是同一份
	} {
		if got := differentLines([]byte(c.a), []byte(c.b)); got != c.want {
			t.Errorf("differentLines(%q, %q) = %d，应该是 %d", c.a, c.b, got, c.want)
		}
	}
}

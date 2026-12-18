// Package prompttest 是提示词快照测试的小工具：把拼好的提示词和 testdata/prompt-golden/ 下的快照逐字比较。
//
// 改了 internal/prompts 里的提示词之后，快照测试会失败；确认改动符合预期后用
//
//	go test ./... -update-prompts
//
// 重新生成快照，评审时看快照文件的 diff，就能看到模型最终收到的提示词变了什么。
package prompttest

import (
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update-prompts", false, "重新生成提示词快照（testdata/prompt-golden/）")

// Golden 比较 got 和快照 testdata/prompt-golden/<name>.txt；带 -update-prompts 时改写快照。
func Golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "prompt-golden", name+".txt")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读不到快照 %s（第一次运行请加 -update-prompts 生成）：%v", path, err)
	}
	if string(want) != got {
		t.Errorf("提示词和快照 %s 不一致（改提示词是有意的话，加 -update-prompts 重新生成）：\n%s", path, firstDiff(string(want), got))
	}
}

// firstDiff 指出第一处不同的行，方便定位。
func firstDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl || i >= len(w) || i >= len(g) {
			return "第 " + strconv.Itoa(i+1) + " 行\n快照：" + quote(wl, i < len(w)) + "\n现在：" + quote(gl, i < len(g))
		}
	}
	return "（只有行尾不同）"
}

func quote(s string, ok bool) string {
	if !ok {
		return "（没有这一行）"
	}
	return "「" + s + "」"
}

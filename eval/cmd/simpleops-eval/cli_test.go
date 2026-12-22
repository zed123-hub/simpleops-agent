package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"simpleops-eval/internal/testutil"
)

// TestCLIAgainstFakes 用假 SimpleOps 和假 Prometheus 把 check、run 两个命令按 env/live.yaml 走一遍：
// http 体检、第一次登录改密码、参考值、复核材料。不连真环境、不调用模型。
func TestCLIAgainstFakes(t *testing.T) {
	fake := testutil.NewFakeSimpleOps(func(q string, _ []uint) testutil.Reply {
		return testutil.Reply{Answer: "没有 db-2 这台机器，资源登记里只有 4 台 [E1]。", Tokens: [2]int{30000, 800},
			Steps: []testutil.Step{{Tool: "list_resources", IDs: []string{"E1"}}},
			Items: []testutil.Item{{ID: "E1", Kind: "inventory", Title: "资源登记", Summary: "k8s-1 k8s-2 db-1 ops-1"}}}
	})
	defer fake.Server.Close()
	fake.MustChange = true
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"2"]}]}}`))
	}))
	defer prom.Close()
	tmp := t.TempDir()
	pw := filepath.Join(tmp, "password.txt")
	_ = os.WriteFile(pw, []byte("\ufeffsecret \r\n"), 0o600) // 记事本存的文件可能带 BOM、粘贴可能带空格和 \r\n
	raw, _ := os.ReadFile("../../env/live.yaml")
	prof := strings.NewReplacer("http://simpleops.example.com:18800", fake.Server.URL, "http://prometheus.example.com", prom.URL,
		"eval-password.txt", pw, "results_dir: results", "results_dir: "+filepath.Join(tmp, "results")).Replace(string(raw))
	pp := filepath.Join(tmp, "p.yaml")
	_ = os.WriteFile(pp, []byte(prof), 0o600)
	if err := cmdCheck(context.Background(), []string{"-dir", "../..", "-profile", pp}); err != nil {
		t.Fatalf("check: %v", err)
	}
	if err := cmdRun(context.Background(), []string{"-dir", "../..", "-profile", pp, "-only", "C1,B1", "-label", "smoke", "-no-retry"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if newPW, _ := os.ReadFile(pw); strings.TrimSpace(string(newPW)) != fake.Password || fake.Password == "secret" {
		t.Fatalf("第一次登录后密码文件应该换成服务端的新密码")
	}
	packs, _ := filepath.Glob(filepath.Join(tmp, "results", "*", "review-pack.md"))
	if len(packs) != 1 {
		t.Fatalf("应该生成一份复核材料：%v", packs)
	}
	md, _ := os.ReadFile(packs[0])
	for _, want := range []string{"db-2 服务器的磁盘还剩多少", "list_resources", "storefront 可用副本数", "{} = 2"} {
		if !strings.Contains(string(md), want) {
			t.Errorf("复核材料里应该有 %q", want)
		}
	}
}

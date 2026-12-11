package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// loginFrom 用指定的 X-Forwarded-For 登录（httptest 的连接地址固定是 192.0.2.1）。
func loginFrom(router http.Handler, forwarded, password string) int {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
		strings.NewReader(`{"username":"SimpleOps","password":"`+password+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
		req.Header.Set("X-Real-IP", forwarded)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec.Code
}

// M2：默认不认 X-Forwarded-For——每次换一个伪造的来源也绕不过登录限速，操作日志记的是真实连接地址；
// 只有 server.trusted_proxies 里的反向代理发来的请求才认这个头。
func TestForwardedForOnlyFromTrustedProxies(t *testing.T) {
	ctx := context.Background()
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	svc := access.NewService(storagetest.Gorm(t), "install-secret")
	if _, err := svc.EnsureRoot(ctx); err != nil {
		t.Fatal(err)
	}
	router := NewRouter(&Handlers{Inventory: inv, Access: svc})
	for i := 1; i <= 5; i++ {
		if code := loginFrom(router, fmt.Sprintf("10.9.9.%d", i), "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次输错应该 401，得到 %d", i, code)
		}
	}
	if code := loginFrom(router, "10.9.9.99", "SimpleOps"); code != http.StatusTooManyRequests {
		t.Fatalf("换了伪造的来源也应该还在锁定中（429），得到 %d", code)
	}
	logs, _ := svc.ListLogs(ctx, access.LogFilter{})
	if len(logs) == 0 {
		t.Fatal("登录失败应该记操作日志")
	}
	for _, l := range logs {
		if l.IP != "192.0.2.1" {
			t.Fatalf("操作日志应该记真实连接地址 192.0.2.1，不是伪造的：%+v", l)
		}
	}

	// 配了可信代理：从代理来的请求认 X-Forwarded-For。
	svc2 := access.NewService(storagetest.Gorm(t), "install-secret")
	svc2.EnsureRoot(ctx)
	proxied := NewRouter(&Handlers{Inventory: inv, Access: svc2, TrustedProxies: []string{"192.0.2.0/24"}})
	loginFrom(proxied, "203.0.113.7", "wrong")
	logs, _ = svc2.ListLogs(ctx, access.LogFilter{})
	if len(logs) != 1 || logs[0].IP != "203.0.113.7" {
		t.Fatalf("可信代理转发的请求应该记用户的地址：%+v", logs)
	}
}

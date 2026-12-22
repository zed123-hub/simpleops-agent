package toolhabit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

var (
	scope = inventory.Scope{ProjectID: "acme", Environment: "lab"}
	other = inventory.Scope{ProjectID: "acme", Environment: "prod"}
	all   = []string{"mcp_k8s__pods_get", "mcp_k8s__events_list", "mcp_grafana__search_dashboards", "mcp_github__list_commits"}
)

func names(uses []evidence.ToolUse) []string {
	var out []string
	for _, u := range uses {
		out = append(out, u.Name)
	}
	return out
}

// 同一个告警调查了几次，答复引用过的工具下次开头就带上；没引用的不带；别的环境、别的告警不受影响。
func TestLearnThenPick(t *testing.T) {
	ctx := context.Background()
	s := New(storagetest.Gorm(t))
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	if picks, err := s.Pick(ctx, scope, []string{AlertKey("KubePodCrashLooping")}, all, 8); err != nil || len(picks) != 0 {
		t.Fatalf("还没有记录时不该预选：%v %v", picks, err)
	}
	pod := []string{AlertKey("KubePodCrashLooping")}
	for i := 0; i < 2; i++ {
		err := s.Learn(ctx, scope, pod, Outcome{
			Called: []string{"mcp_k8s__pods_get", "mcp_k8s__events_list", "mcp_github__list_commits"},
			Cited:  []string{"mcp_k8s__pods_get", "mcp_k8s__events_list"},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	picks, err := s.Pick(ctx, scope, pod, all, 8)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names(picks), ",")
	if got != "mcp_k8s__events_list,mcp_k8s__pods_get" {
		t.Fatalf("应只预选答复引用过的两个工具：%s", got)
	}
	if picks[0].How != evidence.ToolFromLearned || !strings.Contains(picks[0].Why, "同类告警以前的调查引用过 2 次") {
		t.Fatalf("应写明为什么带它：%+v", picks[0])
	}
	// 别的告警：同类没有记录，环境里全部回答的记录被引用了 2 次，够兜底（最多补 limit/2 个）
	picks, _ = s.Pick(ctx, scope, []string{AlertKey("NodeDiskFull")}, all, 2)
	if len(picks) != 1 || !strings.Contains(picks[0].Why, "这个环境里的答复常用") {
		t.Fatalf("别的告警只用环境里的常用工具兜底、最多 limit/2 个：%+v", picks)
	}
	// 别的环境一个都不带
	if picks, _ := s.Pick(ctx, other, pod, all, 8); len(picks) != 0 {
		t.Fatalf("别的环境不该带：%+v", picks)
	}
	// 本轮没有这个工具（接入停用了）就不带
	if picks, _ := s.Pick(ctx, scope, pod, []string{"mcp_grafana__search_dashboards"}, 8); len(picks) != 0 {
		t.Fatalf("候选里没有的工具不该带：%+v", picks)
	}
}

// 会忘：时间久了分数衰减；开头带上了却没调用，分数乘 0.7，降到门槛以下就不再带。
func TestHabitsFade(t *testing.T) {
	ctx := context.Background()
	s := New(storagetest.Gorm(t))
	now := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	key := []string{TaskKey(7)}
	if err := s.Learn(ctx, scope, key, Outcome{Called: []string{"mcp_k8s__pods_get"}, Cited: []string{"mcp_k8s__pods_get"}}); err != nil {
		t.Fatal(err)
	}
	picks, _ := s.Pick(ctx, scope, key, all, 8)
	if len(picks) != 1 || !strings.Contains(picks[0].Why, "这个任务以前的运行") {
		t.Fatalf("任务的运行也要学：%+v", picks)
	}
	// 30 天后分数减半（1 → 0.5），还够门槛；60 天后 0.25，不再带
	now = now.Add(30 * 24 * time.Hour)
	if picks, _ := s.Pick(ctx, scope, key, all, 8); len(picks) != 1 {
		t.Fatalf("30 天后应还带着：%+v", picks)
	}
	now = now.Add(30 * 24 * time.Hour)
	if picks, _ := s.Pick(ctx, scope, key, all, 8); len(picks) != 0 {
		t.Fatalf("60 天没再用应该忘掉：%+v", picks)
	}

	// 带上了却没调用：1 → 0.7 → 0.49，第二次没调用后低于门槛
	now = now.Add(time.Hour)
	if err := s.Learn(ctx, scope, key, Outcome{Called: []string{"mcp_k8s__events_list"}, Cited: []string{"mcp_k8s__events_list"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Learn(ctx, scope, key, Outcome{Preloaded: []string{"mcp_k8s__events_list"}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range mustPick(t, s, key) {
		if p.Name == "mcp_k8s__events_list" {
			t.Fatalf("两次带上都没用，应该不再带：%+v", p)
		}
	}
	var h Habit
	s.db.Where("key = ? AND tool = ?", TaskKey(7), "mcp_k8s__events_list").First(&h)
	if h.Cited != 1 || h.Calls != 1 || h.Score > 0.5 {
		t.Fatalf("没调用不该加次数，分数应乘了两次 0.7：%+v", h)
	}
}

func mustPick(t *testing.T, s *Store, keys []string) []evidence.ToolUse {
	t.Helper()
	picks, err := s.Pick(context.Background(), scope, keys, all, 8)
	if err != nil {
		t.Fatal(err)
	}
	return picks
}

func TestKeysInContext(t *testing.T) {
	ctx := WithKeys(context.Background(), AlertKey("A"))
	ctx = WithKeys(ctx, AlertKey("B"))
	if got := strings.Join(KeysFrom(ctx), ","); got != "alert:A,alert:B" {
		t.Fatalf("context 里的键：%s", got)
	}
	if got := cleanKeys([]string{"", "*", "alert:", "alert:A", "alert:A"}); strings.Join(got, ",") != "alert:A" {
		t.Fatalf("应去掉空的、重复的、KeyAll：%v", got)
	}
}

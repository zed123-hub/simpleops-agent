package incident

// 独立交叉审查（rc.18 的 21 条修复）写的反例测试：修好之前全部失败。

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// hookAsker 可以替换“新建调查会话”这一步。
type hookAsker struct {
	*fakeAsker
	create func(n int64, next func() (*chat.Conversation, error)) (*chat.Conversation, error)
	calls  atomic.Int64
}

func (h *hookAsker) CreateIncidentConversation(ctx context.Context, s inventory.Scope, title string) (*chat.Conversation, error) {
	return h.create(h.calls.Add(1), func() (*chat.Conversation, error) { return h.fakeAsker.CreateIncidentConversation(ctx, s, title) })
}

func critical(fp, name string) alerting.Alert {
	a := portDown(alerting.StatusFiring)
	a.Fingerprint, a.Name, a.Severity = fp, name, alerting.SeverityCritical
	labels := map[string]string{}
	for k, v := range a.Labels {
		labels[k] = v
	}
	labels["alertname"] = name
	a.Labels = labels
	return a
}

// I2：故障还在排队时级别升高过，轮到调查时建会话就失败（例如环境刚被删掉、库出错），还没走到“开始调查”。
// 应该怎样：失败一次就停；现在 finishInvestigation 认为“升高的那条没赶上”，马上重来，停不下来，每次都发“调查没有完成”的通知。
func TestCrossReviewI2EscalationDoesNotLoopOnFailure(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	h := &hookAsker{fakeAsker: env.asker, create: func(int64, func() (*chat.Conversation, error)) (*chat.Conversation, error) {
		return nil, errors.New("环境不存在：demo/dev")
	}}
	env.service.asker = h
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	env.ingest(t, "am", critical("fp-port", "PortDown")) // 还在排队：说好“和这条故障的其他告警一起调查”
	env.service.Start(ctx)
	time.Sleep(3 * time.Second)
	n := h.calls.Load()
	d, _ := env.service.Get(ctx, id)
	t.Logf("3 秒内试了 %d 次；时间线 %d 条；“调查没有完成”通知 %d 条", n, len(d.Events), env.notifier.count())
	if n > 2 {
		t.Errorf("只来了两条告警，失败的调查 3 秒内自动重来了 %d 次，停不下来", n)
	}
}

// I1a：静默的严重告警先归进警告故障，把故障级别抬成“严重”；随后没静默的严重告警归进来，级别“没升高”，不通知也不重查。
func TestCrossReviewI1SilencedCriticalHidesRealOne(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	env.done(t, id, 1)
	if _, err := env.service.CreateSilence(ctx, env.scope, SilenceInput{Matchers: []Matcher{{Name: "alertname", Value: "Planned"}},
		Reason: "计划内维护", DurationMinutes: 60}, "ops"); err != nil {
		t.Fatal(err)
	}
	env.ingest(t, "am", critical("fp-planned", "Planned"))
	time.Sleep(300 * time.Millisecond)
	if len(env.escalatedNotices()) != 0 || env.asked() != 1 {
		t.Fatalf("测试前提：静默的告警不通知、不调查")
	}
	if d, _ := env.service.Get(ctx, id); d.Severity != alerting.SeverityWarning || d.AlertCount != 2 {
		t.Fatalf("静默的告警照样归并，故障的级别不变：%s，%d 条告警", d.Severity, d.AlertCount)
	}
	res := env.ingest(t, "am", critical("fp-real", "PortDown"))
	time.Sleep(1500 * time.Millisecond)
	d, _ := env.service.Get(ctx, id)
	t.Logf("归并结果 %+v；故障级别 %s；级别升高通知 %d 条；调查 %d 次", res, d.Severity, len(env.escalatedNotices()), env.asked())
	if d, _ := env.service.Get(ctx, id); d.Severity != alerting.SeverityCritical || env.asked() != 2 {
		t.Errorf("真的严重告警来了，故障要升成严重、重新调查：%s，调查 %d 次", d.Severity, env.asked())
	}
	if len(res.Created) == 0 && len(env.escalatedNotices()) != 1 {
		t.Error("没静默的严重告警归进警告故障，没有任何通知，也没有重新调查：没人知道")
	}
}

// I1b：同一条告警在静默期间从警告升到严重；静默提前结束后还在报严重：应该通知。
func TestCrossReviewI1EscalatedWhileSilenced(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	env.done(t, id, 1)
	sl, err := env.service.CreateSilence(ctx, env.scope, SilenceInput{Matchers: []Matcher{{Name: "alertname", Value: "DemoHostCPUHigh"}},
		Reason: "计划内维护", DurationMinutes: 60}, "ops")
	if err != nil {
		t.Fatal(err)
	}
	up := cpuHigh(alerting.StatusFiring)
	up.Severity = alerting.SeverityCritical
	env.ingest(t, "am", up)
	if _, err := env.service.CancelSilence(ctx, sl.ID, "ops"); err != nil {
		t.Fatal(err)
	}
	env.ingest(t, "am", up)
	env.ingest(t, "am", up)
	time.Sleep(1500 * time.Millisecond)
	d, _ := env.service.Get(ctx, id)
	t.Logf("故障级别 %s；级别升高通知 %d 条；调查 %d 次", d.Severity, len(env.escalatedNotices()), env.asked())
	if n := len(env.escalatedNotices()); n != 1 || env.asked() != 2 {
		t.Errorf("静默结束后还在报严重，要通知一次、重新调查一次（之后再报不重复）：通知 %d 条，调查 %d 次", n, env.asked())
	}
}

// I3：调查已经读完告警、还没写下“开始调查”时，严重告警归进来：这次的问题里没有它，之后也不再查。
func TestCrossReviewI3EscalationInStartWindow(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	h := &hookAsker{fakeAsker: env.asker}
	h.create = func(n int64, next func() (*chat.Conversation, error)) (*chat.Conversation, error) {
		if n == 1 {
			env.ingest(t, "am", critical("fp-port", "PortDown"))
		}
		return next()
	}
	env.service.asker = h
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	env.ingest(t, "am", cpuHigh(alerting.StatusFiring))
	waitFor(t, func() bool { return env.asked() >= 1 })
	time.Sleep(1500 * time.Millisecond)
	env.asker.mu.Lock()
	defer env.asker.mu.Unlock()
	seen := false
	for _, q := range env.asker.questions {
		seen = seen || strings.Contains(q, "PortDown")
	}
	t.Logf("调查了 %d 次，问题里带上严重告警：%v", len(env.asker.questions), seen)
	if !seen {
		t.Error("严重告警在开始调查的一瞬间归进来，哪次调查都没带上它")
	}
	if len(env.asker.questions) != 1 {
		t.Errorf("这次已经带上了，不用再查一次：查了 %d 次", len(env.asker.questions))
	}
}

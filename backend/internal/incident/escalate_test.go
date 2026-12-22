package incident

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// 本文件测“严重告警不能没人知道”。

// escalatedNotices 是“级别升高”的通知。
func (e *testEnv) escalatedNotices() []notify.Message {
	var out []notify.Message
	for _, n := range e.notifier.events(notify.EventNew) {
		if strings.Contains(n.msg.Title, "级别升高") {
			out = append(out, n.msg)
		}
	}
	return out
}

func (e *testEnv) asked() int {
	e.asker.mu.Lock()
	defer e.asker.mu.Unlock()
	return len(e.asker.questions)
}

func (e *testEnv) done(t *testing.T, id uint, asked int) *Detail {
	t.Helper()
	var d *Detail
	waitFor(t, func() bool {
		d, _ = e.service.Get(context.Background(), id)
		return d.Investigation == InvestigationDone && e.asked() == asked
	})
	return d
}

// 警告刚查完，同一台机器又来严重告警：默认 4 小时间隔下也马上通知、重新调查；同一条告警反复推送不再多发。
func TestEscalationNotifiesAndReinvestigates(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	env.done(t, id, 1)

	for range 3 {
		env.ingest(t, "am", portDown(alerting.StatusFiring))
	}
	d := env.done(t, id, 2)
	waitFor(t, func() bool { return len(env.escalatedNotices()) == 1 && env.notifier.count() == 2 })
	msg := env.escalatedNotices()[0]
	if !strings.HasPrefix(msg.Title, "[SimpleOps 故障 #1 · 级别升高][严重] ") || !strings.Contains(msg.Intro, "警告 → 严重") || !strings.Contains(msg.Intro, "重新调查") {
		t.Errorf("级别升高的通知不对：%s / %s", msg.Title, msg.Intro)
	}
	if !hasEvent(d.Events, EventEscalated, "级别比原来高（警告 → 严重），重新调查") {
		t.Errorf("时间线要写清楚从什么级别升到什么级别：%+v", d.Events)
	}
	if !strings.Contains(env.asker.questions[1], "归并进了级别更高的告警") {
		t.Errorf("重新调查的问题要说明原因：%s", env.asker.questions[1])
	}
	time.Sleep(200 * time.Millisecond)
	if len(env.escalatedNotices()) != 1 || env.asked() != 2 {
		t.Errorf("同一条告警反复推送不该再通知、再调查：通知 %d 调查 %d", len(env.escalatedNotices()), env.asked())
	}
}

// 不能自动调查时（来源关掉、整个功能关掉、内置任务暂停）：不调查，但通知照发，写明为什么没查。
func TestEscalationNotifiesWithoutInvestigation(t *testing.T) {
	for name, c := range map[string]struct {
		source   string
		cooldown time.Duration
		paused   bool
		why      string
	}{
		"来源不自动调查": {"manual", time.Hour, false, "告警来源设置为不自动调查"},
		"关掉重新调查":  {"am", 0, false, "设置为不自动重新调查"},
		"内置任务暂停":  {"am", time.Hour, true, "已暂停"},
	} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			env.service.cfg.RefireCooldown = c.cooldown
			tasks := &fakeTasks{allowed: true}
			env.service.SetTasks(tasks)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env.service.Start(ctx)
			id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
			env.done(t, id, 1)
			tasks.mu.Lock()
			tasks.allowed = !c.paused
			tasks.mu.Unlock()

			env.ingest(t, c.source, portDown(alerting.StatusFiring))
			waitFor(t, func() bool { return len(env.escalatedNotices()) == 1 })
			if intro := env.escalatedNotices()[0].Intro; !strings.Contains(intro, c.why) {
				t.Errorf("通知要写明为什么没查：%s", intro)
			}
			time.Sleep(200 * time.Millisecond)
			d, _ := env.service.Get(ctx, id)
			if env.asked() != 1 || d.Investigation != InvestigationDone || !hasEvent(d.Events, EventEscalatedOnly, c.why) {
				t.Errorf("不该调查，时间线要写原因：调查 %d 次 %+v", env.asked(), d.Events)
			}
		})
	}
}

// slowAsker 的第一次调查会一直等到 release。
type slowAsker struct {
	*fakeAsker
	started, release chan struct{}
}

func (f *slowAsker) AskWithLimits(ctx context.Context, id uint, q string, sink event.Sink, l agent.Limits) (*chat.Message, error) {
	if f.started != nil {
		close(f.started)
		f.started = nil
		<-f.release
	}
	return f.fakeAsker.AskWithLimits(ctx, id, q, sink, l)
}

// 正在调查时来了更严重的：马上通知，这次查完再查一次，只多查一次。
func TestEscalationDuringInvestigation(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	started := make(chan struct{})
	slow := &slowAsker{fakeAsker: env.asker, started: started, release: make(chan struct{})}
	env.service.asker = slow
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	<-started
	env.ingest(t, "am", portDown(alerting.StatusFiring))
	waitFor(t, func() bool { return len(env.escalatedNotices()) == 1 })
	if env.asked() != 0 {
		t.Fatal("第一次调查还没结束，不该开始第二次")
	}
	close(slow.release)
	d := env.done(t, id, 2)
	if !hasEvent(d.Events, EventEscalated, "这次调查结束后再查一次") {
		t.Errorf("时间线要写明会再查一次：%+v", d.Events)
	}
	time.Sleep(300 * time.Millisecond)
	if env.asked() != 2 {
		t.Errorf("应该只多查一次，实际 %d 次", env.asked())
	}
}

// 静默期间建的故障不收没有静默的告警：严重告警单独建故障，照常通知、调查；命中静默的照旧归进去。
func TestUnsilencedAlertNotSwallowedBySilence(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	if _, err := env.service.CreateSilence(ctx, env.scope, SilenceInput{
		Matchers: []Matcher{{"alertname", "DemoHostCPUHigh"}}, Reason: "storefront 发布", DurationMinutes: 30}, "张三"); err != nil {
		t.Fatal(err)
	}
	quiet := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	res := env.ingest(t, "am", portDown(alerting.StatusFiring))
	if len(res.Created) != 1 || len(res.Merged) != 0 {
		t.Fatalf("没静默的告警应单独建故障：%+v", res)
	}
	d := env.done(t, res.Created[0], 1)
	waitFor(t, func() bool { return env.notifier.count() == 1 && len(env.notifier.events(notify.EventNew)) == 1 })
	if d.SilenceID != nil || d.Severity != alerting.SeverityCritical {
		t.Errorf("新故障不该带静默：%+v", d.Incident)
	}
	other := cpuHigh(alerting.StatusFiring)
	other.Fingerprint = "fp-cpu-2"
	if res := env.ingest(t, "am", other); len(res.Merged) != 1 {
		t.Errorf("命中静默的告警照旧归并：%+v", res)
	}
	if q, _ := env.service.Get(ctx, quiet); q.Investigation != InvestigationSkipped {
		t.Errorf("静默的故障不调查：%s", q.Investigation)
	}
}

// 同一条告警（id 不变）从警告变成严重：故障跟着升级，通知并重新调查；命中静默时不通知。
func TestSameAlertGetsWorse(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	a := otherHost()
	a.Severity = alerting.SeverityWarning
	id := env.ingest(t, "nogroup", a).Created[0]
	env.done(t, id, 1)
	a.Severity, a.Summary = alerting.SeverityCritical, "磁盘写满了"
	env.ingest(t, "nogroup", a)
	waitFor(t, func() bool { return len(env.escalatedNotices()) == 1 })
	d := env.done(t, id, 2)
	if d.Severity != alerting.SeverityCritical || d.Title != "磁盘写满了" || d.Alerts[0].Severity != alerting.SeverityCritical || d.AlertCount != 1 {
		t.Errorf("故障和告警都要升级：%+v %+v", d.Incident, d.Alerts)
	}
}

// 同一批里警告在前、严重在后：建故障时就是严重，只发一次“新故障”。
func TestBatchStartsWithWorst(t *testing.T) {
	env := newTestEnv(t)
	res := env.ingest(t, "am", cpuHigh(alerting.StatusFiring), portDown(alerting.StatusFiring))
	d, _ := env.service.Get(context.Background(), res.Created[0])
	waitFor(t, func() bool { return len(env.notifier.events(notify.EventNew)) == 1 })
	time.Sleep(100 * time.Millisecond)
	if d.Severity != alerting.SeverityCritical || d.AlertCount != 2 || len(env.escalatedNotices()) != 0 {
		t.Errorf("同一批告警不该再发“级别升高”：%+v 升高通知 %d", d.Incident, len(env.escalatedNotices()))
	}
}

// 还在排队就解决、合并：不再停在“排队中”；已解决的不能再点调查；旧版本留下的启动时改过来。
func TestResolvedLeavesQueue(t *testing.T) {
	env := newTestEnv(t) // 没有 Start：调查一直排着
	ctx := context.Background()
	id := env.ingest(t, "am", portDown(alerting.StatusFiring)).Created[0]
	inc, err := env.service.Resolve(ctx, id, ResolveRequest{RootCause: "误报，已确认"})
	if err != nil || inc.Investigation != InvestigationSkipped {
		t.Fatalf("没查过就解决应是“未自动调查”：%v %+v", err, inc)
	}
	if _, err := env.service.Investigate(ctx, id, "张三"); err == nil {
		t.Error("已解决的故障不能再排调查")
	}
	if d, _ := env.service.Get(ctx, id); d.Investigation != InvestigationSkipped {
		t.Errorf("被拒绝后状态不该变：%s", d.Investigation)
	}

	a := env.ingest(t, "nogroup", portDown(alerting.StatusFiring)).Created[0]
	b := env.ingest(t, "nogroup", cpuHigh(alerting.StatusFiring)).Created[0]
	env.service.db.Model(&Incident{}).Where("id = ?", b).Update("summary", "上次的结论")
	if _, err := env.service.Merge(ctx, a, []uint{b}, "李四"); err != nil {
		t.Fatal(err)
	}
	if d, _ := env.service.Get(ctx, b); d.Investigation != InvestigationDone {
		t.Errorf("查过一次、排着重新调查的，合并后应是“已调查”：%s", d.Investigation)
	}

	env.service.db.Model(&Incident{}).Where("id = ?", id).Update("investigation", InvestigationPending)
	started, cancel := context.WithCancel(ctx)
	defer cancel()
	env.service.Start(started)
	if d, _ := env.service.Get(ctx, id); d.Investigation != InvestigationSkipped {
		t.Errorf("旧版本留下的“排队中”启动时应改过来：%s", d.Investigation)
	}
}

// 列表分页：total 是真实总数，翻页不重复、不漏。
func TestListPages(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := time.Now()
	var rows []Incident
	for range 230 {
		rows = append(rows, Incident{ProjectID: "demo", Environment: "dev", Title: "测试", Status: StatusOpen, Investigation: InvestigationDone,
			FirstSeenAt: now, LastSeenAt: now}) // 时间全一样，只能靠编号分先后
	}
	if err := env.service.db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	seen := map[uint]bool{}
	for offset := 0; offset < 300; offset += 100 {
		list, total, err := env.service.List(ctx, ListFilter{Scope: env.scope, Status: StatusOpen, Limit: 100, Offset: offset})
		if err != nil || total != 230 {
			t.Fatalf("总数应是 230：%d %v", total, err)
		}
		for _, inc := range list {
			seen[inc.ID] = true
		}
	}
	if len(seen) != 230 {
		t.Errorf("三页合起来应正好 230 条，得到 %d", len(seen))
	}
}

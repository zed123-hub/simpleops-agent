package incident

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 静默条件：告警名、对象、标签，* 通配、不区分大小写，全部符合才算命中。
func TestSilenceMatches(t *testing.T) {
	sl := Silence{Matchers: []Matcher{{"alertname", "demo*"}, {"instance", "192.0.2.10:*"}}}
	labels := map[string]string{"instance": "192.0.2.10:9100"}
	if !sl.matches("DemoHostCPUHigh", "warning", "", labels) {
		t.Error("告警名和标签都符合，应命中")
	}
	if sl.matches("NodeDown", "warning", "", labels) {
		t.Error("告警名不符合不应命中")
	}
	if sl.matches("DemoHostCPUHigh", "warning", "", map[string]string{"instance": "10.0.0.9:9100"}) {
		t.Error("标签不符合不应命中")
	}
	target := Silence{Matchers: []Matcher{{"target", "*:30080/healthz"}, {"severity", "critical"}}}
	if !target.matches("DemoAppPortDown", "critical", "http://192.0.2.10:30080/healthz", nil) {
		t.Error("对象和级别符合应命中")
	}
	if (&Silence{}).matches("x", "", "", nil) {
		t.Error("没有条件的静默不应命中任何告警")
	}
}

// 新建静默的校验：原因必填、条件不能全是 *、不能超过 7 天、结束时间要在后面。
func TestCreateSilenceValidation(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	ok := SilenceInput{Matchers: []Matcher{{"alertname", "DemoAppPortDown"}}, Reason: "storefront 发布", DurationMinutes: 60}
	bad := map[string]SilenceInput{
		"没写原因":   {Matchers: ok.Matchers, DurationMinutes: 60},
		"没有条件":   {Reason: "发布", DurationMinutes: 60},
		"条件全是 *": {Matchers: []Matcher{{"alertname", "*"}, {"instance", "**"}}, Reason: "发布", DurationMinutes: 60},
		"超过 7 天": {Matchers: ok.Matchers, Reason: "发布", DurationMinutes: 8 * 24 * 60},
		"没选多久":   {Matchers: ok.Matchers, Reason: "发布"},
		"条件名不对":  {Matchers: []Matcher{{"bad name", "x"}}, Reason: "发布", DurationMinutes: 60},
		"重复条件":   {Matchers: []Matcher{{"alertname", "a"}, {"alertname", "b"}}, Reason: "发布", DurationMinutes: 60},
	}
	for name, in := range bad {
		if _, err := env.service.CreateSilence(ctx, env.scope, in, "张三"); err == nil {
			t.Errorf("%s：应拒绝", name)
		}
	}
	sl, err := env.service.CreateSilence(ctx, env.scope, ok, "张三")
	if err != nil || sl.State != SilenceActive || sl.EndsAt.Sub(sl.StartsAt) != time.Hour {
		t.Fatalf("应建好生效中的静默：%+v %v", sl, err)
	}
	later := time.Now().Add(2 * time.Hour)
	pending, err := env.service.CreateSilence(ctx, env.scope, SilenceInput{Matchers: ok.Matchers, Reason: "晚上维护", StartsAt: &later, DurationMinutes: 30}, "张三")
	if err != nil || pending.State != SilencePending {
		t.Fatalf("提前安排的静默应是“还没开始”：%+v %v", pending, err)
	}
	list, _ := env.service.ListSilences(ctx, env.scope)
	if len(list) != 2 {
		t.Fatalf("应列出 2 条：%+v", list)
	}
	if _, err := env.service.CancelSilence(ctx, sl.ID, "李四"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CancelSilence(ctx, sl.ID, "李四"); err == nil {
		t.Error("已经结束的静默不能再结束")
	}
	list, _ = env.service.ListSilences(ctx, env.scope)
	if list[0].ID != pending.ID || list[1].State != SilenceCancelled || list[1].CancelledBy != "李四" {
		t.Errorf("还没结束的排前面，提前结束的记下是谁：%+v", list)
	}
}

// 静默期间：新告警照样建故障，但不调查、不通知、不触发任务；恢复后又发生也不重新调查；
// 结束静默后新告警照常处理。
func TestSilenceSuppressesInvestigation(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = time.Millisecond
	tasks := &fakeTasks{allowed: true}
	env.service.SetTasks(tasks)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	sl, err := env.service.CreateSilence(ctx, env.scope, SilenceInput{
		Matchers: []Matcher{{"alertname", "DemoAppPortDown"}}, Reason: "storefront 发布", DurationMinutes: 30,
	}, "张三")
	if err != nil {
		t.Fatal(err)
	}
	res := env.ingest(t, "am", portDown(alerting.StatusFiring))
	if len(res.Created) != 1 || len(res.Silenced) != 1 {
		t.Fatalf("应建故障并标出命中静默：%+v", res)
	}
	id := res.Created[0]
	time.Sleep(200 * time.Millisecond)
	d, _ := env.service.Get(ctx, id)
	if d.SilenceID == nil || *d.SilenceID != sl.ID || d.Investigation != InvestigationSkipped {
		t.Fatalf("静默期间的故障不调查：%+v", d.Incident)
	}
	if len(env.notifier.events(notify.EventNew)) != 0 || len(env.asker.questions) != 0 || tasks.emitted() != 0 {
		t.Fatalf("静默期间不通知、不调查、不触发任务：通知 %d 提问 %d 事件 %d", len(env.notifier.events(notify.EventNew)), len(env.asker.questions), tasks.emitted())
	}
	if !strings.Contains(d.Events[len(d.Events)-1].Message, "维护静默 #") {
		t.Errorf("时间线应写明命中静默：%+v", d.Events)
	}
	// 恢复后又发生：只记次数
	env.ingest(t, "am", portDown(alerting.StatusResolved))
	env.ingest(t, "am", portDown(alerting.StatusFiring))
	d, _ = env.service.Get(ctx, id)
	if d.Investigation != InvestigationSkipped || !strings.Contains(d.Events[len(d.Events)-1].Message, "维护静默") {
		t.Errorf("静默期间恢复后又发生不重新调查：%s %+v", d.Investigation, d.Events[len(d.Events)-1])
	}
	list, _ := env.service.ListSilences(ctx, env.scope)
	if list[0].MatchedCount != 2 {
		t.Errorf("命中次数应是 2：%+v", list[0])
	}

	// 提前结束静默，别的告警照常建故障、调查、通知、触发事件任务
	if _, err := env.service.CancelSilence(ctx, sl.ID, "张三"); err != nil {
		t.Fatal(err)
	}
	other := env.ingest(t, "nogroup", otherHost()).Created[0]
	waitFor(t, func() bool { d, _ := env.service.Get(ctx, other); return d.Investigation == InvestigationDone })
	if len(env.notifier.events(notify.EventNew)) != 1 || tasks.emitted() != 1 {
		t.Errorf("结束静默后照常通知、触发事件任务：通知 %d 事件 %d", len(env.notifier.events(notify.EventNew)), tasks.emitted())
	}
}

// fakeTasks 代替任务服务：记下事件和调查，allowed 决定内置任务是不是启用。
type fakeTasks struct {
	mu       sync.Mutex
	allowed  bool
	usedUp   string // 今天的次数用完了的原因
	events   []task.Event
	begins   []bool // 每次调查是不是人点的
	bys      []string
	finished []uint
}

func (f *fakeTasks) Emit(_ context.Context, ev task.Event) (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, ev)
	return 1, 0
}

func (f *fakeTasks) AutoInvestigation(context.Context, inventory.Scope) (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.allowed {
		return false, "内置任务“新故障自动调查”已暂停"
	}
	return true, ""
}

func (f *fakeTasks) InvestigationLimitReached(context.Context, inventory.Scope) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usedUp
}

func (f *fakeTasks) BeginInvestigation(_ context.Context, _ inventory.Scope, _ task.Event, _ string, manual bool, by string) (task.InvestigationPlan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.begins = append(f.begins, manual)
	f.bys = append(f.bys, by)
	if !manual && !f.allowed {
		return task.InvestigationPlan{Allowed: false, Reason: "今天已经自动调查了 50 次"}, nil
	}
	return task.InvestigationPlan{Allowed: true, RunID: uint(len(f.begins)), Timeout: time.Minute,
		Limits: agent.Limits{MaxIterations: 5, MaxTokens: 5000}}, nil
}

func (f *fakeTasks) FinishInvestigation(_ context.Context, runID, _ uint, _ *chat.Message, _ int, _ error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, runID)
}

func (f *fakeTasks) emitted() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.events)
}

// “新故障”通知说清楚会不会自动调查；不会的写真正的原因，不能都说成“告警来源设置为不自动调查”，也不能次数用完了还说会调查。
func TestNewIncidentNoticeTellsWhyNotInvestigated(t *testing.T) {
	cases := map[string]struct {
		source string
		tasks  *fakeTasks
		want   string
	}{
		"会调查":     {"nogroup", &fakeTasks{allowed: true}, "会自动调查"},
		"来源不自动调查": {"manual", &fakeTasks{allowed: true}, "没有自动调查：告警来源设置为不自动调查"},
		"内置任务暂停":  {"nogroup", &fakeTasks{}, "没有自动调查：内置任务“新故障自动调查”已暂停"},
		"今天次数用完":  {"nogroup", &fakeTasks{allowed: true, usedUp: "今天已经自动调查了 50 次"}, "没有自动调查：今天已经自动调查了 50 次"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			env.service.SetTasks(c.tasks)
			env.ingest(t, c.source, otherHost())
			waitFor(t, func() bool { return len(env.notifier.events(notify.EventNew)) == 1 })
			if intro := env.notifier.events(notify.EventNew)[0].msg.Intro; !strings.Contains(intro, c.want) {
				t.Errorf("要写 %q：%s", c.want, intro)
			}
		})
	}
}

// 接了任务服务：新故障交给事件任务（带上等待时间）、调查用内置任务给的上限并记运行；
// 内置任务暂停时新故障不排队调查，人点“开始调查”照样查；解决时交出“故障已解决”。
func TestIncidentTasks(t *testing.T) {
	env := newTestEnv(t)
	tasks := &fakeTasks{allowed: true}
	env.service.SetTasks(tasks)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	id := env.ingest(t, "am", portDown(alerting.StatusFiring)).Created[0]
	waitFor(t, func() bool { d, _ := env.service.Get(ctx, id); return d.Investigation == InvestigationDone })
	tasks.mu.Lock()
	if len(tasks.events) != 1 || tasks.events[0].Kind != task.EventIncidentNew || tasks.events[0].Ref != "incident:1" ||
		!strings.Contains(tasks.events[0].Details, "DemoAppPortDown") || len(tasks.begins) != 1 || tasks.begins[0] || len(tasks.finished) != 1 {
		t.Errorf("新故障应交出事件、按内置任务调查：%+v %v %v", tasks.events, tasks.begins, tasks.finished)
	}
	tasks.mu.Unlock()
	env.asker.mu.Lock()
	if env.asker.limits[0].MaxIterations != 5 { // 假任务服务给的是 5 轮，不是配置的 12 轮
		t.Errorf("调查应用内置任务给的上限：%+v", env.asker.limits[0])
	}
	env.asker.mu.Unlock()
	d, _ := env.service.Get(ctx, id)
	if !hasEvent(d.Events, EventTasksTriggered, "触发了 1 个事件任务") {
		t.Errorf("时间线应记下触发了事件任务：%+v", d.Events)
	}

	// 内置任务暂停：新故障不排队，时间线写原因
	tasks.mu.Lock()
	tasks.allowed = false
	tasks.mu.Unlock()
	other := env.ingest(t, "nogroup", otherHost()).Created[0]
	d, _ = env.service.Get(ctx, other)
	if d.Investigation != InvestigationSkipped || !hasEvent(d.Events, EventInvestigationSkipped, "已暂停") {
		t.Fatalf("暂停时不自动调查：%s %+v", d.Investigation, d.Events)
	}
	// 人点“开始调查”：不看暂停
	if _, err := env.service.Investigate(ctx, other, "李四"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { d, _ := env.service.Get(ctx, other); return d.Investigation == InvestigationDone })
	tasks.mu.Lock()
	if last := len(tasks.begins) - 1; !tasks.begins[last] || tasks.bys[last] != "李四" {
		t.Errorf("人点的调查应标明是谁：%v %v", tasks.begins, tasks.bys)
	}
	tasks.mu.Unlock()

	// 解决：交出“故障已解决”（带原因）
	if _, err := env.service.Resolve(ctx, id, ResolveRequest{RootCause: "发布时把端口改错了", ResolvedBy: "王五"}); err != nil {
		t.Fatal(err)
	}
	tasks.mu.Lock()
	last := tasks.events[len(tasks.events)-1]
	tasks.mu.Unlock()
	if last.Kind != task.EventIncidentResolved || !strings.Contains(last.Details, "发布时把端口改错了") {
		t.Errorf("解决时应交出“故障已解决”：%+v", last)
	}
}

func hasEvent(events []Event, kind, text string) bool {
	for _, e := range events {
		if e.Kind == kind && strings.Contains(e.Message, text) {
			return true
		}
	}
	return false
}

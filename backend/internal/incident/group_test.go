package incident

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// cpuHigh 是同一台机器（192.0.2.10）上的另一条告警，用来和 portDown 归并。
func cpuHigh(status string) alerting.Alert {
	return alerting.Alert{
		Fingerprint: "fp-cpu", Name: "DemoHostCPUHigh", Status: status, Severity: alerting.SeverityWarning,
		Summary: "192.0.2.10:9100 CPU 使用率超过 90%", Target: "192.0.2.10:9100",
		Labels: map[string]string{"alertname": "DemoHostCPUHigh", "instance": "192.0.2.10:9100"}, StartsAt: time.Now(),
	}
}

// otherHost 是另一台机器上的告警，不应归并。
func otherHost() alerting.Alert {
	return alerting.Alert{
		Fingerprint: "fp-other", Name: "DemoHostDiskHigh", Status: alerting.StatusFiring, Severity: alerting.SeverityWarning,
		Summary: "10.0.0.9 磁盘超过 90%", Labels: map[string]string{"instance": "10.0.0.9:9100"}, StartsAt: time.Now(),
	}
}

func (e *testEnv) ingest(t *testing.T, source string, alerts ...alerting.Alert) *IngestResult {
	t.Helper()
	res, err := e.service.Ingest(context.Background(), e.scope, e.source(t, source), alerts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestHostOf(t *testing.T) {
	cases := map[string]string{
		"192.0.2.10:9100":                       "192.0.2.10",
		"http://192.0.2.10:30080/healthz":       "192.0.2.10",
		"https://user:pw@Storefront.demo/x?y=1": "storefront.demo",
		"[::1]:9100":                            "::1",
		"node-01":                               "node-01",
		"":                                      "",
	}
	for in, want := range cases {
		if got := hostOf(in); got != want {
			t.Errorf("hostOf(%q) = %q，应为 %q", in, got, want)
		}
	}
	rule := inventory.AlertSource{}.GroupingRule()
	keys := objectKeys(map[string]string{"namespace": "demo-shop", "service": "storefront"}, "", "gk-1", rule)
	if keys["label:namespace+service=demo-shop/storefront"] == "" || keys["group:gk-1"] == "" || len(keys) != 2 {
		t.Errorf("namespace+service 和分组键都应算对象：%v", keys)
	}
	if keys := objectKeys(map[string]string{"service": "storefront"}, "", "", rule); len(keys) != 0 {
		t.Errorf("namespace+service 缺一个就不算：%v", keys)
	}
}

// 同一台机器上的两条告警归到一条故障：只调查一次（问题里有两条告警），只发一封调查结论（标题写“等 2 条告警”）；
// 别的机器的告警单独建故障。
func TestGroupSameHost(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	first := env.ingest(t, "am", portDown(alerting.StatusFiring))
	second := env.ingest(t, "am", cpuHigh(alerting.StatusFiring))
	other := env.ingest(t, "am", otherHost())
	if len(first.Created) != 1 || len(second.Merged) != 1 || second.Merged[0] != first.Created[0] || len(other.Created) != 1 {
		t.Fatalf("同一机器应归并、别的机器应新建：%+v %+v %+v", first, second, other)
	}
	id := first.Created[0]
	d, _ := env.service.Get(ctx, id)
	if d.AlertCount != 2 || d.FiredCount != 2 || d.Severity != alerting.SeverityCritical || len(d.Alerts) != 2 ||
		d.Alerts[0].AlertName != "DemoAppPortDown" || d.Alerts[1].MatchedBy != "同一机器 192.0.2.10" {
		t.Fatalf("归并后故障汇总不对：%+v alerts=%+v", d.Incident, d.Alerts)
	}
	if last := d.Events[len(d.Events)-1]; last.Kind != EventAlertMerged || !strings.Contains(last.Message, "同一机器 192.0.2.10") ||
		!strings.Contains(last.Message, "一起调查") {
		t.Errorf("时间线应写明归并原因：%+v", last)
	}

	// 现在才开始调查（相当于等了 60 秒）：一次调查带上两条告警
	env.service.Start(ctx)
	waitFor(t, func() bool { return env.notifier.count() == 2 })
	env.asker.mu.Lock()
	questions := append([]string(nil), env.asker.questions...)
	env.asker.mu.Unlock()
	var q string
	for _, x := range questions {
		if strings.Contains(x, "#1") {
			q = x
		}
	}
	if len(questions) != 2 || !strings.Contains(q, "刚收到 2 条告警") || !strings.Contains(q, "DemoHostCPUHigh") ||
		!strings.Contains(q, "是不是同一个原因") {
		t.Errorf("调查问题应列出两条告警：%v", questions)
	}
	var notice notify.Message
	for _, n := range env.notifier.events(notify.EventInvestigated) {
		if strings.Contains(n.msg.Title, "#1]") {
			notice = n.msg
		}
	}
	if !strings.Contains(notice.Title, "等 2 条告警") || !strings.Contains(notice.Email.Text, "关联告警：2 条：DemoAppPortDown（严重") ||
		notice.Data["alert_count"] != 2 {
		t.Errorf("调查结论应列出全部关联告警：%s\n%s", notice.Title, notice.Email.Text)
	}
	// 新故障通知：只有建故障时一封，归并进来的不另发
	if n := len(env.notifier.events(notify.EventNew)); n != 2 {
		t.Errorf("新故障通知应只有 2 封（两条故障各一封），实际 %d", n)
	}
}

// 超过归并窗口、关掉归并的告警来源都不归并；跨告警来源（Grafana 报同一台机器）、分组键相同的会归并。
func TestGroupRules(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	id := env.ingest(t, "am", portDown(alerting.StatusFiring)).Created[0]

	// Grafana 报同一台机器：按 Grafana 来源的规则（5 分钟窗口）归到 Alertmanager 那条故障
	if res := env.ingest(t, "grafana", cpuHigh(alerting.StatusFiring)); len(res.Merged) != 1 || res.Merged[0] != id {
		t.Errorf("跨来源同一机器应归并：%+v", res)
	}
	// 关掉归并的来源：同一台机器也新建
	noGroup := cpuHigh(alerting.StatusFiring)
	noGroup.Fingerprint = "fp-cpu-generic"
	if res := env.ingest(t, "nogroup", noGroup); len(res.Created) != 1 {
		t.Errorf("关掉归并时应新建故障：%+v", res)
	}
	// 分组键相同：不同机器也归并
	grouped := otherHost()
	grouped.GroupKey = "{}:{alertname=\"DemoAppPortDown\"}"
	env.service.db.Model(&RelatedAlert{}).Where("incident_id = ? AND fingerprint = ?", id, "fp-port").Update("group_key", grouped.GroupKey)
	if res := env.ingest(t, "am", grouped); len(res.Merged) != 1 {
		t.Errorf("分组键相同应归并：%+v", res)
	}
	d, _ := env.service.Get(ctx, id)
	if d.AlertCount != 3 || !strings.Contains(d.Events[len(d.Events)-1].Message, "分组键相同") {
		t.Errorf("应有 3 条关联告警，最后一条按分组键归并：%d %+v", d.AlertCount, d.Events[len(d.Events)-1])
	}

	// 故障新建超过 10 分钟：不再归并
	env.service.db.Model(&Incident{}).Where("status = ?", StatusOpen).Update("created_at", time.Now().Add(-11*time.Minute))
	late := cpuHigh(alerting.StatusFiring)
	late.Fingerprint = "fp-cpu-late"
	if res := env.ingest(t, "am", late); len(res.Created) != 1 {
		t.Errorf("超过窗口应新建故障：%+v", res)
	}
}

// 新故障按 wait_seconds 等一会儿再调查：调查任务的执行时间往后推。
func TestGroupWaitDelaysInvestigation(t *testing.T) {
	env := newTestEnv(t)
	src := env.source(t, "am")
	wait := 60
	src.Grouping = &inventory.AlertGrouping{WaitSeconds: &wait}
	res, err := env.service.Ingest(context.Background(), env.scope, src, []alerting.Alert{portDown(alerting.StatusFiring)})
	if err != nil {
		t.Fatal(err)
	}
	var delay float64
	env.service.db.Raw(`SELECT EXTRACT(EPOCH FROM run_after - now()) FROM jobs WHERE kind = ?`, JobInvestigate).Scan(&delay)
	if delay < 50 || delay > 61 {
		t.Errorf("调查应在约 60 秒后开始，实际 %.0f 秒", delay)
	}
	d, _ := env.service.Get(context.Background(), res.Created[0])
	if !strings.Contains(d.Events[0].Message, "等 60 秒让同一批告警到齐") {
		t.Errorf("时间线应写明要等多久：%+v", d.Events[0])
	}
}

// 调查结束后才归并进来的告警：不另发通知；级别更高时不看间隔、马上重新调查，邮件标题写“新增告警”
// （以前按间隔算，默认设置下永远不会重新调查）。
func TestGroupAfterInvestigation(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	// 先来一条 warning（CPU），调查完
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	waitFor(t, func() bool { return env.notifier.count() == 1 })
	waitFor(t, func() bool { d, _ := env.service.Get(ctx, id); return d.Investigation == InvestigationDone })

	// 同级别的别的告警归并进来：不调查、不通知
	same := otherHost()
	same.Labels = map[string]string{"instance": "192.0.2.10:9100", "mountpoint": "/"}
	env.ingest(t, "am", same)
	time.Sleep(200 * time.Millisecond)
	if env.notifier.count() != 1 {
		t.Fatalf("同级别的告警归并后不应再通知")
	}
	d, _ := env.service.Get(ctx, id)
	if !strings.Contains(d.Events[len(d.Events)-1].Message, "不单独调查、不另发通知") {
		t.Errorf("时间线应写明不再通知：%+v", d.Events[len(d.Events)-1])
	}

	// 级别更高（critical），离上次调查不到 1 小时也重新调查，故障标题级别跟着变
	env.ingest(t, "am", portDown(alerting.StatusFiring))
	d, _ = env.service.Get(ctx, id)
	if d.Severity != alerting.SeverityCritical || d.Title != "应用 storefront 的端口无法访问" {
		t.Fatalf("级别更高时故障标题级别跟着变：%+v", d.Incident)
	}
	waitFor(t, func() bool { return env.notifier.count() == 2 })
	notice := env.notifier.events(notify.EventInvestigated)[1].msg
	if !strings.HasPrefix(notice.Email.Subject, "[SimpleOps 故障 #1 · 新增告警][严重] ") || !strings.Contains(notice.Email.Subject, "等 3 条告警") {
		t.Errorf("新增告警重新调查的邮件标题不对：%s", notice.Email.Subject)
	}
	env.asker.mu.Lock()
	q := env.asker.questions[1]
	env.asker.mu.Unlock()
	if !strings.Contains(q, "归并进了级别更高的告警") {
		t.Errorf("重新调查的问题应说明原因：%s", q)
	}
}

// 多条关联告警：恢复一条时故障仍在报；全部恢复才标“告警已恢复”；之后再发生按间隔规则处理。
func TestGroupPartialRecovery(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	id := env.ingest(t, "am", portDown(alerting.StatusFiring)).Created[0]
	env.ingest(t, "am", cpuHigh(alerting.StatusFiring))

	env.ingest(t, "am", cpuHigh(alerting.StatusResolved))
	d, _ := env.service.Get(ctx, id)
	if d.AlertStatus != alerting.StatusFiring || d.Events[len(d.Events)-1].Kind != EventAlertRecovered {
		t.Fatalf("还有告警在报时故障应仍是正在发生：%s %+v", d.AlertStatus, d.Events[len(d.Events)-1])
	}
	// 恢复的那条又发生：故障本来就没好，只记一笔
	env.ingest(t, "am", cpuHigh(alerting.StatusFiring))
	d, _ = env.service.Get(ctx, id)
	if last := d.Events[len(d.Events)-1]; last.Kind != EventFiredAgain || !strings.Contains(last.Message, "还有别的告警一直在报") || d.FiredCount != 3 {
		t.Errorf("恢复后又发生（其他告警还在报）应只记一笔：%+v count=%d", last, d.FiredCount)
	}

	env.ingest(t, "am", cpuHigh(alerting.StatusResolved), portDown(alerting.StatusResolved))
	d, _ = env.service.Get(ctx, id)
	if d.AlertStatus != alerting.StatusResolved || !strings.Contains(d.Events[len(d.Events)-1].Message, "2 条告警都已恢复") {
		t.Errorf("全部恢复后故障应标告警已恢复：%s %+v", d.AlertStatus, d.Events[len(d.Events)-1])
	}
}

// 告警来源设置为不自动调查：拆出来的故障时间线记“没有自动调查”，不能记成“调查完成”。
func TestSplitWithoutAutoInvestigation(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	id := env.ingest(t, "manual", cpuHigh(alerting.StatusFiring), portDown(alerting.StatusFiring)).Created[0]
	d, _ := env.service.Get(ctx, id)
	res, err := env.service.Split(ctx, id, d.Alerts[0].ID, "张三")
	if err != nil {
		t.Fatal(err)
	}
	created, _ := env.service.Get(ctx, res.Created.ID)
	if created.Investigation != InvestigationSkipped || !hasEvent(created.Events, EventInvestigationSkipped, "不自动调查") ||
		hasEvent(created.Events, EventInvestigationDone, "") {
		t.Errorf("没有自动调查的不能记成调查完成：%s %+v", created.Investigation, created.Events)
	}
}

// 拆分：一条关联告警变成新故障（会调查），原故障重新汇总；合并：告警挪回去，被合并的进历史记录。
func TestSplitAndMerge(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	env.ingest(t, "am", portDown(alerting.StatusFiring))
	d, _ := env.service.Get(ctx, id)
	if d.Severity != alerting.SeverityCritical || d.AlertCount != 2 {
		t.Fatalf("归并更严重的告警后故障应升级：%+v", d.Incident)
	}
	var portAlert RelatedAlert
	for _, a := range d.Alerts {
		if a.AlertName == "DemoAppPortDown" {
			portAlert = a
		}
	}

	if _, err := env.service.Split(ctx, id, 9999, "张三"); err == nil {
		t.Error("不属于这条故障的告警不能拆")
	}
	res, err := env.service.Split(ctx, id, portAlert.ID, "张三")
	if err != nil {
		t.Fatal(err)
	}
	if res.Incident.AlertCount != 1 || res.Incident.Severity != alerting.SeverityWarning || res.Incident.AlertName != "DemoHostCPUHigh" ||
		res.Created.AlertName != "DemoAppPortDown" || res.Created.AlertCount != 1 || res.Created.Investigation != InvestigationPending {
		t.Fatalf("拆分结果不对：%+v / %+v", res.Incident, res.Created)
	}
	if _, err := env.service.Split(ctx, id, d.Alerts[1].ID, "张三"); err == nil {
		t.Error("只剩一条告警时不能再拆")
	}
	old, _ := env.service.Get(ctx, id)
	// 级别升高的通知在后台发，它那条记录可能写在拆分后面，所以不看是不是最后一条
	if !slices.ContainsFunc(old.Events, func(e Event) bool {
		return e.Kind == EventSplit && strings.Contains(e.Message, "张三 把告警 DemoAppPortDown")
	}) {
		t.Errorf("时间线应记拆分：%+v", old.Events)
	}
	// 拆出来的故障会调查（没有等待）
	env.service.Start(ctx)
	waitFor(t, func() bool { d, _ := env.service.Get(ctx, res.Created.ID); return d.Investigation == InvestigationDone })

	// 合并回去
	if _, err := env.service.Merge(ctx, id, []uint{id}, "李四"); err == nil {
		t.Error("只选一条时不能合并")
	}
	merged, err := env.service.Merge(ctx, id, []uint{res.Created.ID}, "李四")
	if err != nil {
		t.Fatal(err)
	}
	if merged.AlertCount != 2 || merged.Severity != alerting.SeverityCritical || merged.FiredCount != 2 {
		t.Errorf("合并后应有 2 条告警、级别严重：%+v", merged)
	}
	gone, _ := env.service.Get(ctx, res.Created.ID)
	if gone.Status != StatusResolved || gone.MergedInto == nil || *gone.MergedInto != id || gone.RootCause != "已合并到故障 #1" {
		t.Errorf("被合并的故障应进历史记录：%+v", gone.Incident)
	}
	// 合并后同一告警再推送：记在目标故障上
	if res := env.ingest(t, "am", portDown(alerting.StatusFiring)); len(res.Updated) != 1 || res.Updated[0] != id {
		t.Errorf("合并后的告警再来应记到目标故障：%+v", res)
	}
	if _, err := env.service.Merge(ctx, id, []uint{res.Created.ID}, "李四"); err == nil {
		t.Error("已解决的故障不能再合并")
	}
}

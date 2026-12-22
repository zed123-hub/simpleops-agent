package incident

import (
	"context"
	"fmt"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// fakeAsker 代替 chat.Service：记下问题，返回固定答复。
type fakeAsker struct {
	mu        sync.Mutex
	nextID    uint
	questions []string
	limits    []agent.Limits
	answer    string
	seenBy    []string // 答完那一刻谁的页面正看着
}

func (f *fakeAsker) CreateIncidentConversation(_ context.Context, _ inventory.Scope, title string) (*chat.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	return &chat.Conversation{ID: f.nextID, Title: title, Kind: chat.KindIncident}, nil
}

func (f *fakeAsker) UsesLocalModel(context.Context, uint) bool { return false }

func (f *fakeAsker) AskWithLimits(_ context.Context, _ uint, question string, _ event.Sink, limits agent.Limits) (*chat.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.questions = append(f.questions, question)
	f.limits = append(f.limits, limits)
	return &chat.Message{Content: f.answer, SeenBy: f.seenBy, Sources: &evidence.SourceReport{Items: []evidence.Evidence{{
		ID: "E1", Kind: evidence.KindCommand, Title: "命令：kubectl get deploy storefront", Status: evidence.StatusOK,
		Query: "kubectl -n demo-shop get deploy storefront", QueriedAt: time.Now(),
		Link: "http://grafana.local:3000/d/demo",
	}}}}, nil
}

// sentNotice 是假通知服务收到的一次发送。
type sentNotice struct {
	msg notify.Message
}

// fakeNotifier 记下发出的通知。它模拟环境里只有一条规则：调查完成发邮件给 owner@example.com。
// manual 为 true 时这条规则也勾了“手动调查完成”；默认没勾，人点的调查按规则不发。
type fakeNotifier struct {
	mu     sync.Mutex
	sent   []sentNotice
	manual bool
	// linkOff 模拟“设定 › 通知”里没打开“通知里带 SimpleOps 链接”（真服务的默认）。
	// 这里默认带，方便其他测试核对链接。
	linkOff bool
	// inbox 为 true 时那条规则发到网页提醒；reminders 是另外在网页提醒里留的（Remind），remindOff 模拟网页提醒停用了。
	inbox     bool
	reminders []reminder
	remindOff bool
}

// reminder 是一条网页提醒：给谁看、内容。
type reminder struct {
	user string
	msg  notify.Message
}

func (f *fakeNotifier) Remind(_ context.Context, _, _, user string, m notify.Message) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.remindOff {
		return false, nil
	}
	f.reminders = append(f.reminders, reminder{user, m})
	return true, nil
}

func (f *fakeNotifier) IncludeLink(context.Context) bool { return !f.linkOff }

func (f *fakeNotifier) Dispatch(_ context.Context, _, _ string, m notify.Message) []notify.Delivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentNotice{msg: m})
	if m.Event != notify.EventInvestigated || (m.RuleEvent == notify.EventInvestigatedManual && !f.manual) {
		return nil
	}
	if f.inbox {
		return []notify.Delivery{{ChannelID: 2, ChannelName: "网页提醒", Kind: notify.KindInbox}}
	}
	return []notify.Delivery{{ChannelID: 1, ChannelName: "测试邮件", Kind: notify.KindEmail, Recipients: []string{"owner@example.com"}}}
}

// events 返回某个事件的全部通知。
func (f *fakeNotifier) events(event string) []sentNotice {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sentNotice
	for _, n := range f.sent {
		if n.msg.Event == event {
			out = append(out, n)
		}
	}
	return out
}

// count 是“调查完成”的通知数。
func (f *fakeNotifier) count() int { return len(f.events(notify.EventInvestigated)) }

const testInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo",
    "hosts": [{"id": "vm-01", "name": "虚拟机", "address": "127.0.0.1",
      "ssh": {"user": "simpleops_ro", "auth_method": "password", "credential_ref": "env:NOT_SET",
              "insecure_skip_host_key_check": true}}],
    "alert_sources": [
      {"id": "am", "type": "alertmanager", "name": "演示 Alertmanager", "token_ref": "env:TEST_ALERT_TOKEN",
       "grouping": {"wait_seconds": 0}},
      {"id": "grafana", "type": "grafana", "name": "Grafana 告警", "token_ref": "env:TEST_ALERT_TOKEN",
       "grouping": {"wait_seconds": 0, "window_minutes": 5}},
      {"id": "nogroup", "type": "generic", "name": "不归并", "token_ref": "env:TEST_ALERT_TOKEN",
       "grouping": {"disabled": true}},
      {"id": "manual", "type": "generic", "name": "只记录", "token_ref": "env:TEST_ALERT_TOKEN", "auto_investigate": false}
    ]
  }]}]}`

type testEnv struct {
	service  *Service
	asker    *fakeAsker
	notifier *fakeNotifier
	inv      *inventory.Inventory
	scope    inventory.Scope
	drafts   *fakeDrafts
}

// fakeDrafts 记下生成的知识库草稿。
type fakeDrafts struct {
	titles, contents []string
}

func (f *fakeDrafts) CreateIncidentDraft(_ context.Context, _, _, title, content, _, _ string) (uint, error) {
	f.titles = append(f.titles, title)
	f.contents = append(f.contents, content)
	return uint(len(f.titles)), nil
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	inv, err := inventory.Parse([]byte(testInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	asker := &fakeAsker{answer: "结论：storefront 副本数为 0，端口无法访问 [E1]。"}
	notifier := &fakeNotifier{}
	drafts := &fakeDrafts{}
	svc := NewService(db, inv, asker, notifier, Config{
		Limits:    agent.Limits{MaxIterations: 12, MaxTokens: 80000},
		Timeout:   time.Minute,
		PublicURL: "http://agent.local:18800/",
		Queue:     jobs.NewPGQueue(db),
		Drafts:    drafts,
	})
	return &testEnv{service: svc, asker: asker, notifier: notifier, inv: inv, drafts: drafts,
		scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}}
}

func (e *testEnv) source(t *testing.T, id string) inventory.AlertSource {
	t.Helper()
	s, err := e.inv.AlertSource(e.scope, id)
	if err != nil {
		t.Fatal(err)
	}
	return *s
}

func portDown(status string) alerting.Alert {
	return alerting.Alert{
		Fingerprint: "fp-port", Name: "DemoAppPortDown", Status: status, Severity: alerting.SeverityCritical,
		Summary: "应用 storefront 的端口无法访问", Target: "http://192.0.2.10:30080/healthz",
		Labels: map[string]string{"alertname": "DemoAppPortDown"}, StartsAt: time.Now().Add(-time.Minute),
	}
}

// 时间线上写的上限：token 上限留空时写“不限 token”，别的上限照写。
func TestLimitsText(t *testing.T) {
	for _, c := range []struct {
		l     agent.Limits
		local bool
		want  string
	}{
		{agent.Limits{MaxIterations: 12, MaxTokens: 300000}, false, "最多 12 轮、300000 token、10 分钟"},
		{agent.Limits{MaxIterations: 12}, false, "最多 12 轮、不限 token、10 分钟"},
		{agent.Limits{MaxIterations: 12}, true, "最多 12 轮（本地模型：不限 token、不按时长掐断，跑得久会提醒）"},
	} {
		if got := limitsText(c.l, 10*time.Minute, c.local); got != c.want {
			t.Errorf("应写 %q，实际 %q", c.want, got)
		}
	}
}

// 同一告警多次到达只建一条故障；恢复通知只做标记，不关闭故障；没有对应故障的恢复通知被忽略。
func TestIngestDeduplicates(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	src := env.source(t, "am")

	first, err := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(alerting.StatusFiring)})
	if err != nil || len(first.Created) != 1 {
		t.Fatalf("第一次应新建 1 条故障：%+v %v", first, err)
	}
	id := first.Created[0]

	again, _ := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(alerting.StatusFiring)})
	if len(again.Created) != 0 || len(again.Updated) != 1 || again.Updated[0] != id {
		t.Fatalf("再次到达应记到同一条故障上：%+v", again)
	}

	resolved, _ := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(alerting.StatusResolved)})
	if len(resolved.Updated) != 1 {
		t.Fatalf("恢复通知应更新故障：%+v", resolved)
	}
	detail, err := env.service.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != StatusOpen || detail.AlertStatus != alerting.StatusResolved || detail.FiredCount != 2 {
		t.Errorf("告警恢复后故障应仍未解决、标记已恢复、次数 2：status=%s alert=%s count=%d",
			detail.Status, detail.AlertStatus, detail.FiredCount)
	}

	other := portDown(alerting.StatusResolved)
	other.Fingerprint = "fp-unknown"
	ignored, _ := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{other})
	if ignored.Ignored != 1 {
		t.Errorf("没有对应故障的恢复通知应被忽略：%+v", ignored)
	}
}

// 新故障自动调查：问题里带告警内容，用的是有上限的 Limits，调查完发通知，链接指向故障页面。
func TestInvestigateAndNotify(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	res, err := env.service.Ingest(ctx, env.scope, env.source(t, "am"), []alerting.Alert{portDown(alerting.StatusFiring)})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Created[0]
	// 等到通知时间写进数据库（发完通知才写），这时调查流程已经全部结束。
	var detail *Detail
	waitFor(t, func() bool {
		detail, _ = env.service.Get(ctx, id)
		return detail.NotifiedAt != nil
	})

	if detail.Investigation != InvestigationDone || !strings.Contains(detail.Summary, "副本数为 0") || detail.ConversationID == 0 {
		t.Errorf("调查结果没保存：%+v", detail.Incident)
	}
	if len(env.asker.questions) != 1 || !strings.Contains(env.asker.questions[0], "DemoAppPortDown") {
		t.Errorf("调查问题应包含告警名：%v", env.asker.questions)
	}
	if env.asker.limits[0].MaxIterations != 12 || env.asker.limits[0].MaxTokens != 80000 {
		t.Errorf("自动调查必须带上限：%+v", env.asker.limits[0])
	}
	sent := env.notifier.events(notify.EventInvestigated)[0]
	notice := sent.msg
	if notice.Link != "http://agent.local:18800/#/incidents/1" || notice.Title != "[SimpleOps 故障 #1][严重] 应用 storefront 的端口无法访问" ||
		!strings.HasPrefix(notice.Meta, "演示项目 / 开发环境 · 告警 DemoAppPortDown（严重）") || notice.Ref != "故障 #1" || notice.Email == nil {
		t.Errorf("通知内容不对：%+v", notice)
	}
	subject, text, html := notice.Email.Subject, notice.Email.Text, notice.Email.HTML
	if strings.Contains(notice.Body, "[E1]") || !strings.Contains(notice.Body, "副本数为 0") || notice.BodyTitle != "调查结论" {
		t.Errorf("群机器人看的结论应去掉 [E1]：%q", notice.Body)
	}
	if last := detail.Events[len(detail.Events)-1]; last.Kind != EventNotified || !strings.Contains(last.Message, "已通知（调查完成）：邮件「测试邮件」 → owner@example.com") {
		t.Errorf("时间线应写明发到了哪里：%+v", last)
	}
	// 收到告警时还发了“新故障”通知（这里没有规则，假服务只记下内容）
	waitFor(t, func() bool { return len(env.notifier.events(notify.EventNew)) == 1 })
	if m := env.notifier.events(notify.EventNew)[0].msg; !strings.HasPrefix(m.Title, "[SimpleOps 故障 #1 · 新故障][严重] ") || m.Level != notify.LevelCritical {
		t.Errorf("新故障通知不对：%+v", m)
	}
	if !strings.HasPrefix(subject, "[SimpleOps 故障 #1][严重] ") {
		t.Errorf("邮件标题最前面要有故障编号：%s", subject)
	}
	if !strings.Contains(env.asker.questions[0], "故障编号：#1") || strings.Contains(env.asker.questions[0], "第 2 次") {
		t.Errorf("第一次调查的问题不对：%s", env.asker.questions[0])
	}
	if !strings.Contains(subject, "严重") || !strings.Contains(text, "副本数为 0") || !strings.Contains(html, notice.Link) {
		t.Errorf("邮件内容不对：\n%s\n%s", subject, text)
	}
	// 结论里引用了 [E1]，邮件里要列出这条来源：只写标题、种类、状态（不带查询内容和链接）。
	if !strings.Contains(text, "[E1] 命令：kubectl get deploy storefront（主机只读命令，成功") ||
		!strings.Contains(html, "主机只读命令，成功") || !strings.Contains(text, "故障页面的“来源”里查看") {
		t.Errorf("邮件里没有列出来源：\n%s", text)
	}
	// 通知里不能有内部系统的真实地址：Grafana 链接、查询内容、对象的 http:// 地址都不出现，只留 SimpleOps 故障页面。
	for _, leak := range []string{"grafana.local", "kubectl -n demo-shop", "http://192.0.2.10"} {
		if strings.Contains(text, leak) || strings.Contains(html, leak) || strings.Contains(notice.Body, leak) {
			t.Errorf("通知里不该出现 %q：\n%s\n%s", leak, text, html)
		}
	}
	if !strings.Contains(text, "对象：192.0.2.10:30080/healthz") {
		t.Errorf("对象是地址时只留主机、端口和路径：\n%s", text)
	}
}

// 告警来源设置不自动调查时只建记录，不调查也不发通知。
func TestNoAutoInvestigate(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	res, _ := env.service.Ingest(ctx, env.scope, env.source(t, "manual"), []alerting.Alert{portDown(alerting.StatusFiring)})
	detail, _ := env.service.Get(ctx, res.Created[0])
	if detail.Investigation != InvestigationSkipped {
		t.Errorf("应标记为不自动调查，实际 %s", detail.Investigation)
	}
	time.Sleep(100 * time.Millisecond)
	if len(env.asker.questions) != 0 || env.notifier.count() != 0 {
		t.Error("不应调查或通知")
	}

	// 人工点“开始调查”之后才调查。
	if _, err := env.service.Investigate(ctx, detail.ID, "张三"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return env.notifier.count() == 1 })
}

// 人在页面上点的调查按“手动调查完成”匹配规则：没勾就不发，只在时间线记一笔，不算通知失败；勾了才发。
func TestManualInvestigationNotifyRule(t *testing.T) {
	env := newTestEnv(t)
	env.asker.seenBy = []string{"张三"} // 点的人一直在页面上看着，不用另外在网页提醒里留
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	res, _ := env.service.Ingest(ctx, env.scope, env.source(t, "manual"), []alerting.Alert{portDown(alerting.StatusFiring)})
	id := res.Created[0]
	if _, err := env.service.Investigate(ctx, id, "张三"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		d, _ := env.service.Get(ctx, id)
		return hasEvent(d.Events, EventNotifySkipped, "手动调查完成")
	})
	d, _ := env.service.Get(ctx, id)
	if d.NotifyError != "" || d.NotifiedAt != nil || hasEvent(d.Events, EventNotified, "") {
		t.Errorf("按规则不发不算失败，也不算已通知：%q %v", d.NotifyError, d.NotifiedAt)
	}
	sent := env.notifier.events(notify.EventInvestigated)
	if len(sent) != 1 || sent[0].msg.RuleEvent != notify.EventInvestigatedManual {
		t.Fatalf("应按“手动调查完成”去匹配规则：%+v", sent)
	}

	// 规则勾上“手动调查完成”：再点一次就发，时间线写明是手动的。
	env.notifier.mu.Lock()
	env.notifier.manual = true
	env.notifier.mu.Unlock()
	if _, err := env.service.Investigate(ctx, id, "张三"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		d, _ := env.service.Get(ctx, id)
		return hasEvent(d.Events, EventNotified, "手动调查完成")
	})
	if d, _ := env.service.Get(ctx, id); d.NotifiedAt == nil {
		t.Error("发出去之后应记下通知时间")
	}
}

// 调查完还在网页提醒里留一条，不看通知规则：自动调查给所有登录的人；人点的只给他，他一直看着就不用。规则已经发到网页提醒的不重复。
func TestInvestigationReminder(t *testing.T) {
	cases := []struct {
		name   string
		by     string // 在页面上点调查的人，空 = 告警来了自动调查
		seenBy []string
		inbox  bool // 通知规则就是发到网页提醒
		off    bool // 网页提醒停用了
		want   []string
		line   string // 时间线上写给谁
	}{
		{name: "自动调查", want: []string{""}, line: "已通知（调查完成）：网页提醒 → 所有登录的人"},
		{name: "自动调查，有人在看", seenBy: []string{"张三"}, want: []string{""}, line: "网页提醒 → 所有登录的人"},
		{name: "自动调查，规则已经发到网页提醒", inbox: true},
		{name: "自动调查，网页提醒停用", off: true},
		{name: "人点的，走开了", by: "张三", want: []string{"张三"}, line: "已通知（手动调查完成）：网页提醒 → 张三"},
		{name: "人点的，只有别人在看", by: "张三", seenBy: []string{"李四"}, want: []string{"张三"}, line: "网页提醒 → 张三"},
		{name: "人点的，一直看着", by: "张三", seenBy: []string{"李四", "张三"}},
		{name: "脚本点的，没有人在等，当自动调查", by: "安装令牌（巡检脚本）", want: []string{""}, line: "网页提醒 → 所有登录的人"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := newTestEnv(t)
			env.asker.seenBy, env.notifier.inbox, env.notifier.remindOff = c.seenBy, c.inbox, c.off
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env.service.Start(ctx)
			source := "am"
			if c.by != "" {
				source = "manual"
			}
			res, err := env.service.Ingest(ctx, env.scope, env.source(t, source), []alerting.Alert{portDown(alerting.StatusFiring)})
			if err != nil {
				t.Fatal(err)
			}
			id := res.Created[0]
			if c.by != "" {
				if _, err := env.service.Investigate(ctx, id, c.by); err != nil {
					t.Fatal(err)
				}
			}
			var d *Detail
			waitFor(t, func() bool { // 按规则发（或不发）的那一笔最后写
				d, _ = env.service.Get(ctx, id)
				return d.NotifiedAt != nil || hasEvent(d.Events, EventNotifySkipped, "手动调查完成")
			})
			env.notifier.mu.Lock()
			defer env.notifier.mu.Unlock()
			var got []string
			for _, r := range env.notifier.reminders {
				got = append(got, r.user)
				if r.msg.Event != notify.EventInvestigated || r.msg.Route != fmt.Sprintf("#/incidents/%d", id) || !strings.Contains(r.msg.Body, "副本数为 0") {
					t.Errorf("提醒里应是调查结论，点开去这条故障：%+v", r.msg)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("提醒给了 %q，应为 %q", got, c.want)
			}
			if c.line != "" && !hasEvent(d.Events, EventNotified, c.line) || c.line == "" && hasEvent(d.Events, EventNotified, "网页提醒 → ") {
				t.Errorf("时间线应写 %q：%+v", c.line, d.Events)
			}
		})
	}
}

// 故障页里的追问答完了而提问的人不在：按会话找到故障，只提醒他，点开回到这条故障。不认识的会话什么都不做。
func TestRemindAsker(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	res, _ := env.service.Ingest(ctx, env.scope, env.source(t, "manual"), []alerting.Alert{portDown(alerting.StatusFiring)})
	id := res.Created[0]
	env.service.db.Model(&Incident{}).Where("id = ?", id).Update("conversation_id", 42)

	env.service.RemindAsker(ctx, chat.Unseen{ConversationID: 42, Kind: chat.KindIncident, User: "张三", Answer: "已经恢复了 [E1]"})
	env.service.RemindAsker(ctx, chat.Unseen{ConversationID: 43, Kind: chat.KindIncident, User: "张三", Answer: "别的会话"})
	if len(env.notifier.reminders) != 1 {
		t.Fatalf("应只提醒一次：%+v", env.notifier.reminders)
	}
	got := env.notifier.reminders[0]
	want := fmt.Sprintf("故障 #%d · 有新答复 · 应用 storefront 的端口无法访问", id)
	if got.user != "张三" || got.msg.Title != want || got.msg.Route != fmt.Sprintf("#/incidents/%d", id) || got.msg.Body != "已经恢复了 [E1]" {
		t.Errorf("提醒的内容不对：%+v", got)
	}
}

// 解决必须填原因；解决后进入历史，同一告警再来会新建一条故障。
func TestResolve(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	src := env.source(t, "manual")
	res, _ := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(alerting.StatusFiring)})
	id := res.Created[0]

	if _, err := env.service.Resolve(ctx, id, ResolveRequest{RootCause: " "}); err == nil {
		t.Error("原因为空时应拒绝")
	}
	inc, err := env.service.Resolve(ctx, id, ResolveRequest{RootCause: "发布时把 storefront 副本数改成了 0", MakeDraft: true})
	if err != nil {
		t.Fatal(err)
	}
	if inc.Status != StatusResolved || inc.ResolvedAt == nil || inc.ResolvedBy == "" {
		t.Errorf("解决后状态不对：%+v", inc)
	}
	// 勾选“生成知识库草稿”：草稿里有告警和根因，并记下草稿的文档 ID；不能重复生成。
	if inc.KBDocumentID == nil || len(env.drafts.contents) != 1 ||
		!strings.Contains(env.drafts.contents[0], "DemoAppPortDown") || !strings.Contains(env.drafts.contents[0], "副本数改成了 0") {
		t.Errorf("应该生成知识库草稿：%+v %v", inc.KBDocumentID, env.drafts.contents)
	}
	if _, err := env.service.MakeDraft(ctx, id, "张三"); err == nil {
		t.Error("不应重复生成草稿")
	}
	// 解决后发“已解决”通知（后台发），正文是填写的原因。
	waitFor(t, func() bool { return len(env.notifier.events(notify.EventResolved)) == 1 })
	if m := env.notifier.events(notify.EventResolved)[0].msg; !strings.Contains(m.Title, "· 已解决]") ||
		m.Body != "发布时把 storefront 副本数改成了 0" || m.Level != notify.LevelResolved || m.Data["root_cause"] == nil {
		t.Errorf("已解决通知不对：%+v", m)
	}
	if _, err := env.service.Resolve(ctx, id, ResolveRequest{RootCause: "再解决一次"}); err == nil {
		t.Error("不应重复解决")
	}

	open, openTotal, _ := env.service.List(ctx, ListFilter{Scope: env.scope, Status: StatusOpen})
	history, _, _ := env.service.List(ctx, ListFilter{Scope: env.scope, Status: StatusResolved, Query: "副本数"})
	if len(open) != 0 || openTotal != 0 || len(history) != 1 {
		t.Errorf("进行中应为 0、历史应为 1（按原因能搜到）：%d %d", len(open), len(history))
	}

	again, _ := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(alerting.StatusFiring)})
	if len(again.Created) != 1 || again.Created[0] == id {
		t.Errorf("已解决的故障不应被复用：%+v", again)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待超时")
}

// 邮件里的结论按 Markdown 排版，夹带的原始 HTML 不会原样输出。
func TestMarkdownToHTML(t *testing.T) {
	out := notify.MarkdownToHTML("**结论**：副本数为 0 [E1]\n\n```promql\nup == 0\n```\n\n<script>alert(1)</script>")
	if !strings.Contains(out, "<strong>结论</strong>") || !strings.Contains(out, "<pre style=") || strings.Contains(out, "<script>") {
		t.Errorf("Markdown 转换不对：%s", out)
	}
}

// 告警恢复后又发生：距上次调查超过 RefireCooldown 才重新调查并发通知（问题和邮件写明第几次、为什么）；
// 没超过只记一笔原因；告警一直在报（中间没恢复）只记次数。
func TestRefireReinvestigates(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	src := env.source(t, "am")
	ingest := func(status string) {
		t.Helper()
		if _, err := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(status)}); err != nil {
			t.Fatal(err)
		}
	}

	ingest(alerting.StatusFiring)
	waitFor(t, func() bool { return env.notifier.count() == 1 })
	waitFor(t, func() bool { d, _ := env.service.Get(ctx, 1); return d.Investigation == InvestigationDone })

	// 一直在报（没恢复过）：只加次数
	ingest(alerting.StatusFiring)
	// 恢复后马上又发生：不到 1 小时，不重新调查
	ingest(alerting.StatusResolved)
	ingest(alerting.StatusFiring)
	d, _ := env.service.Get(ctx, 1)
	if d.Investigation != InvestigationDone || d.FiredCount != 3 {
		t.Fatalf("不到间隔不应重新调查：investigation=%s count=%d", d.Investigation, d.FiredCount)
	}
	if last := d.Events[len(d.Events)-1]; last.Kind != EventFiredAgain || !strings.Contains(last.Message, "同一故障每 1 小时最多自动调查一次") {
		t.Errorf("时间线应写明为什么没重新调查：%+v", last)
	}

	// 把上次开始调查的时间挪到 2 小时前，再来一次“恢复—又发生”：重新调查并发通知
	env.service.db.Model(&Event{}).Where("incident_id = ? AND kind = ?", 1, EventInvestigationStarted).
		Update("created_at", time.Now().Add(-2*time.Hour))
	ingest(alerting.StatusResolved)
	ingest(alerting.StatusFiring)
	waitFor(t, func() bool { return env.notifier.count() == 2 })

	env.asker.mu.Lock()
	q := env.asker.questions[1]
	env.asker.mu.Unlock()
	if len(env.asker.questions) != 2 || !strings.Contains(q, "第 2 次") || !strings.Contains(q, "又发生了") || !strings.Contains(q, "不要直接沿用上次的结论") {
		t.Errorf("重新调查的问题不对：%s", q)
	}
	notice := env.notifier.events(notify.EventInvestigated)[1].msg
	if notice.Data["round"] != 2 {
		t.Errorf("通知应标明第 2 次：%+v", notice.Data)
	}
	subject, text := notice.Email.Subject, notice.Email.Text
	if !strings.HasPrefix(subject, "[SimpleOps 故障 #1 · 再次发生][严重] ") || !strings.Contains(text, "第 2 次调查（告警恢复后又发生）") {
		t.Errorf("重新调查的邮件不对：\n%s\n%s", subject, text)
	}

	// 按编号搜索
	for _, kw := range []string{"#1", "1"} {
		list, _, err := env.service.List(ctx, ListFilter{Scope: env.scope, Query: kw})
		if err != nil || len(list) != 1 || list[0].ID != 1 {
			t.Errorf("按编号 %q 应找到故障 #1：%v %v", kw, list, err)
		}
	}
}

// RefireCooldown 为 0（配置写 0）时，恢复后又发生也不自动重新调查。
func TestRefireDisabled(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	src := env.source(t, "am")
	for _, st := range []string{alerting.StatusFiring, alerting.StatusResolved, alerting.StatusFiring} {
		if _, err := env.service.Ingest(ctx, env.scope, src, []alerting.Alert{portDown(st)}); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := env.service.Get(ctx, 1)
	if last := d.Events[len(d.Events)-1]; last.Kind != EventFiredAgain || !strings.Contains(last.Message, "不自动重新调查") {
		t.Errorf("关掉时应写明不自动重新调查：%+v", last)
	}
}

// “设定 › 通知”没打开“通知里带 SimpleOps 链接”（默认）：通知、邮件里都没有故障页面的地址，
// 结论照常发，邮件里也不留“故障页面：”“打开故障页面”这样的空行。
func TestNoticeWithoutSiteLink(t *testing.T) {
	env := newTestEnv(t)
	env.notifier.linkOff = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)

	res, err := env.service.Ingest(ctx, env.scope, env.source(t, "am"), []alerting.Alert{portDown(alerting.StatusFiring)})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		detail, _ := env.service.Get(ctx, res.Created[0])
		return detail.NotifiedAt != nil
	})
	for _, event := range []string{notify.EventNew, notify.EventInvestigated} {
		for _, n := range env.notifier.events(event) {
			m := n.msg
			if m.Link != "" {
				t.Errorf("%s 通知不该带链接：%q", event, m.Link)
			}
			if link, _ := m.Data["link"].(string); link != "" {
				t.Errorf("%s 通知的结构化内容不该带链接：%q", event, link)
			}
			if m.Email != nil && (strings.Contains(m.Email.Text, "agent.local") || strings.Contains(m.Email.HTML, "agent.local") ||
				strings.Contains(m.Email.Text, "故障页面：") || strings.Contains(m.Email.HTML, "打开故障页面</a>")) {
				t.Errorf("%s 邮件里不该有故障页面的地址：\n%s", event, m.Email.Text)
			}
		}
	}
	sent := env.notifier.events(notify.EventInvestigated)
	if len(sent) != 1 || !strings.Contains(sent[0].msg.Body, "副本数为 0") {
		t.Fatalf("结论应照常发出：%+v", sent)
	}
}

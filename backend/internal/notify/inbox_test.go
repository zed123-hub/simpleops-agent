package notify

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

// inboxChannel 返回安装时就有的内置渠道“网页提醒”。
func inboxChannel(t *testing.T, s *Service) Channel {
	t.Helper()
	var ch Channel
	if err := s.db.Where("kind = ?", KindInbox).Take(&ch).Error; err != nil {
		t.Fatalf("迁移应建好内置渠道“网页提醒”：%v", err)
	}
	return ch
}

// 内置渠道：只有一个，不能新建、不能删，能改名、停用；不算进“上手检查”的渠道数。
func TestInboxChannelIsBuiltin(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	ctx := context.Background()
	ch := inboxChannel(t, s)
	if ch.Name != "网页提醒" || !ch.Enabled {
		t.Errorf("内置渠道默认叫“网页提醒”、启用：%+v", ch)
	}
	if _, err := s.CreateChannel(ctx, ChannelInput{Name: "再来一个", Kind: KindInbox}, "admin"); err == nil {
		t.Error("网页提醒不能再建第二个")
	}
	if _, err := s.DeleteChannel(ctx, ch.ID); err == nil || !strings.Contains(err.Error(), "不能删除") {
		t.Errorf("网页提醒不能删除：%v", err)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, ChannelInput{Name: "站内消息"}, "admin"); err != nil {
		t.Errorf("网页提醒可以改名：%v", err)
	}
	if got := s.Summarize(ctx); got.Channels != 0 {
		t.Errorf("上手检查只算往外发的渠道：%+v", got)
	}
	for _, e := range Events {
		if e.ID == EventTaskResult {
			t.Error("环境的通知规则里不应再有“任务结果”")
		}
	}
}

// 任务的通知方式：渠道要存在、同一渠道合并、邮件要收件人、别的渠道去掉收件人；默认只勾网页提醒。
func TestCleanTargets(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	ctx := context.Background()
	inbox := inboxChannel(t, s)
	feishu, err := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	mail, err := s.CreateChannel(ctx, ChannelInput{Name: "QQ 邮箱", Kind: KindEmail,
		Settings: ChannelSettings{SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPUsername: "bot@example.com"},
		Secret:   ChannelSecret{Password: "pw"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.CleanTargets(ctx, []Target{
		{ChannelID: feishu.ID, Recipients: []string{"a@example.com"}},
		{ChannelID: mail.ID, Recipients: []string{"a@example.com"}},
		{ChannelID: mail.ID, Recipients: []string{"A@example.com", "b@example.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got[0].Recipients) != 0 || strings.Join(got[1].Recipients, ",") != "a@example.com,b@example.com" {
		t.Errorf("同一渠道应合并、群机器人去掉收件人：%+v", got)
	}
	if _, err := s.CleanTargets(ctx, []Target{{ChannelID: mail.ID}}); err == nil {
		t.Error("邮件没有收件人应拒绝")
	}
	if _, err := s.CleanTargets(ctx, []Target{{ChannelID: 9999}}); err == nil {
		t.Error("不存在的渠道应拒绝")
	}
	if got, err := s.CleanTargets(ctx, nil); err != nil || got == nil || len(got) != 0 {
		t.Errorf("一个都不勾是允许的（空数组）：%+v %v", got, err)
	}
	if def := s.DefaultTargets(ctx); len(def) != 1 || def[0].ChannelID != inbox.ID {
		t.Errorf("新任务默认只勾网页提醒：%+v", def)
	}
	choices, _ := s.Choices(ctx)
	if len(choices) != 3 || choices[0].Kind != KindInbox {
		t.Errorf("可选渠道网页提醒排最前：%+v", choices)
	}
	if _, err := s.SetEnabled(ctx, inbox.ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	if def := s.DefaultTargets(ctx); len(def) != 0 {
		t.Errorf("网页提醒停用后新任务默认不勾：%+v", def)
	}
}

// 删除渠道：勾了它的任务把它从通知方式里去掉，别的渠道留着；渠道列表数得出几个任务在用。
func TestDeleteChannelCleansTasks(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	ctx := context.Background()
	inbox := inboxChannel(t, s)
	feishu, _ := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL}}, "admin")
	targets := `[{"channel_id": ` + itoa(inbox.ID) + `, "recipients": []}, {"channel_id": ` + itoa(feishu.ID) + `, "recipients": []}]`
	if err := s.db.Exec(`INSERT INTO tasks (project_id, environment, name, instructions, trigger_kind, status, max_iterations, max_tokens,
		timeout_minutes, notify_targets) VALUES ('demo', 'dev', '巡检', '查磁盘', 'schedule', 'trial', 12, 80000, 10, ?::jsonb)`, targets).Error; err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListChannels(ctx)
	for _, c := range list {
		if c.TaskCount != 1 {
			t.Errorf("渠道「%s」应有 1 个任务在用：%d", c.Name, c.TaskCount)
		}
	}
	d, err := s.DeleteChannel(ctx, feishu.ID)
	if err != nil || d.Tasks != 1 {
		t.Fatalf("删除渠道应改掉 1 个任务：%+v %v", d, err)
	}
	var left string
	s.db.Raw(`SELECT notify_targets::text FROM tasks`).Scan(&left)
	if strings.Contains(left, `"channel_id": `+itoa(feishu.ID)) || !strings.Contains(left, `"channel_id": `+itoa(inbox.ID)) {
		t.Errorf("任务里只应去掉被删的渠道：%s", left)
	}
}

func itoa(id uint) string { return strconv.FormatUint(uint64(id), 10) }

// 发到任务勾选的渠道：网页提醒存进库，群机器人照常发；停用、删掉的渠道各写一条原因。
func TestDispatchToTargets(t *testing.T) {
	rec := &recorder{reply: `{"code":0,"msg":"success"}`}
	s, _ := newTestService(t, rec)
	ctx := context.Background()
	inbox := inboxChannel(t, s)
	feishu, _ := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL}}, "admin")
	off, _ := s.CreateChannel(ctx, ChannelInput{Name: "停用的群", Kind: KindSlack, Secret: ChannelSecret{URL: "https://hooks.slack.com/services/x"}}, "admin")
	if _, err := s.SetEnabled(ctx, off.ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	m := Message{Event: EventTaskResult, Title: "[SimpleOps 任务 #3][异常] 每日巡检（演示 / 开发）", Level: LevelWarning,
		Body: "## 结论\n**vm-01** 磁盘 92%，见 [看板](http://10.0.0.5:3000/d/x)", Route: "#/tasks/3/runs/8"}
	got := s.DispatchTo(ctx, "demo", "dev", []Target{{ChannelID: inbox.ID}, {ChannelID: feishu.ID}, {ChannelID: off.ID}, {ChannelID: 9999}}, m)
	if len(got) != 4 || !got[0].OK() || !got[1].OK() || got[2].OK() || got[3].OK() {
		t.Fatalf("网页提醒、飞书应成功，停用和删掉的各一条原因：%+v", got)
	}
	if rec.count() != 1 {
		t.Errorf("只有飞书往外发：%d", rec.count())
	}
	page, err := s.Inbox(ctx, "ops1", 0, 0)
	if err != nil || len(page.Messages) != 1 {
		t.Fatalf("网页提醒应存了一条：%+v %v", page, err)
	}
	msg := page.Messages[0]
	if msg.Title != "任务 #3 · 异常 · 每日巡检" || msg.Route != "#/tasks/3/runs/8" || msg.ProjectID != "demo" ||
		msg.Environment != "dev" || msg.Level != LevelWarning || msg.Event != EventTaskResult {
		t.Errorf("网页提醒的内容不对：%+v", msg)
	}
	if msg.Summary != "vm-01 磁盘 92%，见 看板" {
		t.Errorf("正文去掉 Markdown 记号：%q", msg.Summary)
	}
	if msg.Read || page.Unread != 1 {
		t.Errorf("新消息应是未读：%+v", page)
	}
}

// 故障的通知规则也能选网页提醒；测试消息也进铃铛。
func TestInboxFromRulesAndTest(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	ctx := context.Background()
	inbox := inboxChannel(t, s)
	if _, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{{ChannelID: inbox.ID, Events: []string{EventNew, EventTaskResult}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	rules, _ := s.Rules(ctx, "demo", "dev")
	if len(rules) != 1 || strings.Join(rules[0].Events, ",") != EventNew {
		t.Errorf("规则里的“任务结果”应被去掉：%+v", rules)
	}
	got := s.Dispatch(ctx, "demo", "dev", Message{Event: EventNew, Title: "[SimpleOps 故障 #12 · 新故障][严重] 磁盘快满了（演示 / 开发）",
		Fields: []Field{{"告警", "DiskFull"}, {"对象", "vm-01"}}, Route: "#/incidents/12"})
	if len(got) != 1 || !got[0].OK() {
		t.Fatalf("新故障应发到网页提醒：%+v", got)
	}
	if problem, err := s.TestChannel(ctx, TestInput{ID: inbox.ID}, "admin"); err != nil || problem != "" {
		t.Fatalf("网页提醒的测试消息：%q %v", problem, err)
	}
	page, _ := s.Inbox(ctx, "ops1", 0, 0)
	if len(page.Messages) != 2 || page.Messages[0].Title != "测试消息" || page.Messages[1].Title != "故障 #12 · 新故障 · 严重 · 磁盘快满了" ||
		page.Messages[1].Summary != "告警：DiskFull\n对象：vm-01" {
		t.Errorf("铃铛里应有新故障和测试消息：%+v", page.Messages)
	}
}

// 已读：每个人各管各的；点开一条只标那一条；全部已读后再来的新消息仍是未读；
// 第一次打开时一天前的旧消息算已读，最近一天的算未读。
func TestInboxReadState(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	post := func(title string, at time.Time) {
		now = at
		if err := s.postInbox(ctx, Message{Event: EventTaskResult, Title: title}); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	post("两天前", base.Add(-48*time.Hour))
	post("一小时前", base.Add(-time.Hour))
	post("刚才", base)

	st, err := s.InboxStatus(ctx, "ops1")
	if err != nil || st.Unread != 2 {
		t.Fatalf("第一次打开：最近一天的 2 条未读：%+v %v", st, err)
	}
	page, _ := s.Inbox(ctx, "ops1", 0, 2)
	if len(page.Messages) != 2 || !page.HasMore || page.Messages[0].Title != "刚才" {
		t.Fatalf("分页、最新在前：%+v", page)
	}
	if more, _ := s.Inbox(ctx, "ops1", page.Messages[1].ID, 2); len(more.Messages) != 1 || !more.Messages[0].Read || more.HasMore {
		t.Errorf("下一页是两天前那条，算已读：%+v", more)
	}

	unread, err := s.MarkInboxRead(ctx, "ops1", []uint{page.Messages[0].ID, 99999})
	if err != nil || unread != 1 {
		t.Fatalf("点开一条后剩 1 条未读（不存在的编号忽略）：%d %v", unread, err)
	}
	if st, _ := s.InboxStatus(ctx, "admin"); st.Unread != 2 {
		t.Errorf("别人的已读状态不受影响：%+v", st)
	}
	if err := s.MarkInboxAllRead(ctx, "ops1"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.InboxStatus(ctx, "ops1"); st.Unread != 0 {
		t.Errorf("全部已读后没有未读：%+v", st)
	}
	post("全部已读之后", base.Add(time.Minute))
	if st, _ := s.InboxStatus(ctx, "ops1"); st.Unread != 1 || st.LatestID == 0 {
		t.Errorf("之后来的新消息是未读：%+v", st)
	}
	if _, err := s.InboxStatus(ctx, ""); err == nil {
		t.Error("不知道是谁时不能看")
	}

	// 超过 90 天的消息在存新消息时删掉
	post("很久以后", base.Add(100*24*time.Hour))
	if p, _ := s.Inbox(ctx, "ops1", 0, 50); len(p.Messages) != 1 {
		t.Errorf("90 天前的应已删掉：%d 条", len(p.Messages))
	}
}

// 只给一个人的提醒（Remind）：别人看不到、数不到、也标不了已读；给所有人的照样都看得到。
func TestRemindIsPersonal(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	ctx := context.Background()
	remind := func(user, title string) bool {
		t.Helper()
		left, err := s.Remind(ctx, "demo", "dev", user, Message{Event: EventAnswered, Title: title, Route: "#/incidents/3"})
		if err != nil {
			t.Fatal(err)
		}
		return left
	}
	if !remind("", "给所有人") || !remind("zhangsan", "只给张三") {
		t.Fatal("应留下两条")
	}
	mine, _ := s.Inbox(ctx, "zhangsan", 0, 0)
	if len(mine.Messages) != 2 || mine.Unread != 2 || mine.Messages[0].Title != "只给张三" || mine.Messages[0].Environment != "dev" {
		t.Fatalf("张三看得到自己的和给所有人的：%+v", mine)
	}
	personal := mine.Messages[0].ID

	theirs, _ := s.Inbox(ctx, "lisi", 0, 0)
	if len(theirs.Messages) != 1 || theirs.Unread != 1 || theirs.Messages[0].Title != "给所有人" {
		t.Fatalf("李四看不到只给张三的：%+v", theirs)
	}
	if st, _ := s.InboxStatus(ctx, "lisi"); st.Unread != 1 || st.LatestID != theirs.Messages[0].ID {
		t.Fatalf("李四的未读数、最新编号也不该算上它：%+v", st)
	}
	if _, err := s.MarkInboxRead(ctx, "lisi", []uint{personal}); err != nil {
		t.Fatal(err)
	}
	var marks int64
	s.db.Model(&inboxRead{}).Where("message_id = ?", personal).Count(&marks)
	if marks != 0 {
		t.Fatal("李四标不了只给张三的那条")
	}
	if err := s.MarkInboxAllRead(ctx, "lisi"); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.InboxStatus(ctx, "zhangsan"); st.Unread != 2 || st.LatestID != personal {
		t.Fatalf("李四全部已读不影响张三：%+v", st)
	}
	if n, err := s.MarkInboxRead(ctx, "zhangsan", []uint{personal}); err != nil || n != 1 {
		t.Fatalf("张三点开自己那条：剩 %d 条未读，%v", n, err)
	}

	// 服务器上的脚本不会来网页上看：不留；网页提醒停用了：谁的都不留。
	if remind("安装令牌（部署检查）", "给脚本") {
		t.Error("脚本问的不用留提醒")
	}
	if _, err := s.SetEnabled(ctx, inboxChannel(t, s).ID, false, "admin"); err != nil {
		t.Fatal(err)
	}
	if remind("zhangsan", "停用以后") || remind("", "停用以后") {
		t.Error("网页提醒停用后不该再留")
	}
	if page, _ := s.Inbox(ctx, "zhangsan", 0, 0); len(page.Messages) != 2 {
		t.Errorf("应还是 2 条：%+v", page.Messages)
	}
}

// 追问的提醒怎么写：答完了、到上限停下的、没答成、在等人回答卡片。
func TestFollowupMessage(t *testing.T) {
	base := Followup{Subject: "故障 #3", Name: "HighCPU", Route: "#/incidents/3"}
	cases := []struct {
		name  string
		edit  func(f *Followup)
		title string
		body  string
		level string
		event string
	}{
		{"答完了", func(f *Followup) { f.Answer = "## 结论\n已经**恢复** [E1]\n\n## 依据\n查了 3 台" },
			"故障 #3 · 有新答复 · HighCPU", "已经恢复", LevelInfo, EventAnswered},
		{"到上限停下的", func(f *Followup) {
			f.Answer = "> 本轮查询已达到 token 上限（300000），下面是根据已有证据写的**阶段性答复**。\n\n还没查完"
		}, "故障 #3 · 有新答复 · HighCPU", "（到达 token 上限（300000），下面是阶段性结论）\n\n还没查完", LevelWarning, EventAnswered},
		{"没答成", func(f *Followup) { f.Error = "模型服务不可用" },
			"故障 #3 · 回答出错 · HighCPU", "模型服务不可用", LevelWarning, EventAnswered},
		{"等人回答", func(f *Followup) { f.Question = "要不要查备库？" },
			"故障 #3 · 等你回答 · HighCPU", "要不要查备库？", LevelWarning, EventAsking},
	}
	for _, c := range cases {
		f := base
		c.edit(&f)
		m := f.Message()
		if inboxTitle(m.Title) != c.title || inboxSummary(m) != c.body || m.Level != c.level || m.Event != c.event || m.Route != "#/incidents/3" {
			t.Errorf("%s：标题 %q，正文 %q，级别 %s，事件 %s", c.name, inboxTitle(m.Title), inboxSummary(m), m.Level, m.Event)
		}
	}
}

func TestInboxTitle(t *testing.T) {
	cases := map[string]string{
		"[SimpleOps 任务 #3][异常] 每日巡检（演示 / 开发）":     "任务 #3 · 异常 · 每日巡检",
		"[SimpleOps 故障 #12 · 已解决] 磁盘快满了（演示 / 开发）": "故障 #12 · 已解决 · 磁盘快满了",
		"[SimpleOps 任务 #4][正常] 巡检（每天）（演示 / 开发）":   "任务 #4 · 正常 · 巡检（每天）",
		"[SimpleOps] 测试消息": "测试消息",
		"没有前缀的标题":          "没有前缀的标题",
	}
	for in, want := range cases {
		if got := inboxTitle(in); got != want {
			t.Errorf("inboxTitle(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// 列表里的摘要和群聊一样只取结论那一段（表格、后面的小节不要），再去掉 Markdown 记号：引用块的“> ”、加粗、链接。
func TestInboxSummary(t *testing.T) {
	m := Message{Body: "## 结论\n> 磁盘 **正常**，见 [面板](https://grafana.example.com/d/1)\n> 第二行\n\n| 主机 | 磁盘 |\n|---|---|\n| vm-01 | 40% |\n\n## 依据\n查了 3 台"}
	want := "磁盘 正常，见 面板\n第二行"
	if got := inboxSummary(m); got != want {
		t.Errorf("inboxSummary = %q，应为 %q", got, want)
	}
	if got := inboxSummary(Message{Fields: []Field{{Name: "告警", Value: "DiskFull"}, {Name: "空的", Value: ""}}}); got != "告警：DiskFull" {
		t.Errorf("没有正文时用字段，得到 %q", got)
	}
}

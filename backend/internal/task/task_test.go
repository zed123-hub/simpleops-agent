package task

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

func tokyo(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// 定时规则：每天、每周、每月几号（小月按月底）、每月第几个工作日、每隔几小时，以及不合法的规则。
func TestScheduleNext(t *testing.T) {
	loc := tokyo(t)
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name  string
		s     Schedule
		after string
		want  []string
		text  string
	}{
		{"每天", Schedule{Every: EveryDay, Time: "09:00"}, "2026-12-10 08:59", []string{"2026-12-10 09:00", "2026-12-11 09:00"}, "每天 09:00"},
		{"每天已过点", Schedule{Every: EveryDay, Time: "09:00"}, "2026-12-10 09:00", []string{"2026-12-11 09:00"}, "每天 09:00"},
		{"每周一三", Schedule{Every: EveryWeek, Time: "08:30", Weekdays: []int{3, 1, 3}}, "2026-12-10 10:00",
			[]string{"2026-12-14 08:30", "2026-12-16 08:30", "2026-12-21 08:30"}, "每周周一、周三 08:30"},
		{"工作日", Schedule{Every: EveryWeek, Time: "08:30", Weekdays: []int{1, 2, 3, 4, 5}}, "2026-12-11 09:00",
			[]string{"2026-12-14 08:30"}, "每个工作日（周一到周五） 08:30"},
		{"每月31号", Schedule{Every: EveryMonthDay, Time: "07:00", Day: 31}, "2027-01-31 08:00",
			[]string{"2027-02-28 07:00", "2027-03-31 07:00"}, "每月 31 号 07:00"},
		// 2027-01-01 是周五，第 1 个工作日就是 1 号；2027-05-01 是周六，第 1 个工作日是 5 月 3 日（周一）
		{"每月第1个工作日", Schedule{Every: EveryMonthWorkday, Time: "09:00", Day: 1}, "2026-12-10 10:00",
			[]string{"2027-01-01 09:00", "2027-02-01 09:00"}, "每月第 1 个工作日 09:00"},
		{"五月第1个工作日", Schedule{Every: EveryMonthWorkday, Time: "09:00", Day: 1}, "2027-04-02 10:00",
			[]string{"2027-05-03 09:00"}, "每月第 1 个工作日 09:00"},
		{"每6小时", Schedule{Every: EveryHours, Hours: 6, Time: "00:15"}, "2026-12-10 13:00",
			[]string{"2026-12-10 18:15", "2026-12-11 00:15", "2026-12-11 06:15"}, "每 6 小时（00:15 起）"},
	}
	for _, c := range cases {
		s := c.s
		if err := s.Validate(); err != nil {
			t.Fatalf("%s：规则应合法：%v", c.name, err)
		}
		got := s.NextN(at(c.after), loc, len(c.want))
		for i, w := range c.want {
			if i >= len(got) || !got[i].Equal(at(w)) {
				t.Errorf("%s：第 %d 次应为 %s，实际 %v", c.name, i+1, w, got)
				break
			}
		}
		if s.Describe() != c.text {
			t.Errorf("%s：说法应为 %q，实际 %q", c.name, c.text, s.Describe())
		}
	}
	bad := []Schedule{
		{Every: EveryDay, Time: "25:00"}, {Every: EveryWeek, Time: "09:00"}, {Every: EveryMonthDay, Time: "09:00", Day: 32},
		{Every: EveryMonthWorkday, Time: "09:00", Day: 0}, {Every: EveryHours, Time: "00:00", Hours: 5}, {Every: "minute", Time: "09:00"},
	}
	for _, b := range bad {
		if err := b.Validate(); err == nil {
			t.Errorf("规则 %+v 应该不合法", b)
		}
	}
}

// 结论第一行的【正常】【异常】【无法判断】；阶段性答复的提示跳过；读不出来返回空。
func TestParseVerdict(t *testing.T) {
	cases := map[string]string{
		"【正常】磁盘都在 70% 以下":               VerdictNormal,
		"**【异常】** vm-01 磁盘 92%":         VerdictAbnormal,
		"## 【无法判断】\nPrometheus 连不上":     VerdictUnknown,
		"> 本轮查询已达到步数上限……\n\n【异常】内存 95%": VerdictAbnormal,
		"结论如下：\n一切正常\n没问题\n【正常】":        "",
		"": "",
	}
	for in, want := range cases {
		if got := parseVerdict(in); got != want {
			t.Errorf("parseVerdict(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// ---- 带数据库的测试 ----

// fakeAsker 代替 chat.Service：记下问题，按 answer 返回结论。
type fakeAsker struct {
	mu        sync.Mutex
	nextID    uint
	questions []string
	limits    []agent.Limits
	skills    [][]uint
	deleted   []uint
	answer    string
	answering uint // 正在回答的会话
}

func (f *fakeAsker) CreateTaskConversation(_ context.Context, _ inventory.Scope, title string, skillIDs []uint) (*chat.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.skills = append(f.skills, skillIDs)
	return &chat.Conversation{ID: f.nextID, Title: title, Kind: chat.KindTask}, nil
}

func (f *fakeAsker) Answering(_ context.Context, id uint, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return id == f.answering && id != 0, nil
}

func (f *fakeAsker) UsesLocalModel(context.Context, uint) bool { return false }

func (f *fakeAsker) AskWithLimits(_ context.Context, _ uint, question string, sink event.Sink, limits agent.Limits) (*chat.Message, error) {
	f.mu.Lock()
	f.questions = append(f.questions, question)
	f.limits = append(f.limits, limits)
	answer := f.answer
	f.mu.Unlock()
	sink(event.Event{Type: event.TypeDone, Data: event.Done{Calls: 3}})
	return &chat.Message{ID: 99, Content: answer, ModelName: "演示模型", InputTokens: 1200, OutputTokens: 300,
		Steps: []agent.Step{
			{Tool: "query_prometheus", Status: "ok", EvidenceIDs: []string{"E1"}},
			{Tool: "query_prometheus", Status: "empty", EvidenceIDs: []string{"E2"}},
			{Tool: "load_skill", Status: "ok"},
		},
		Sources: &evidence.SourceReport{Cited: []string{"E1"},
			Skills: []evidence.SkillUse{{ID: 7, Name: "磁盘巡检", How: evidence.SkillFromConversation, Version: 2}}},
	}, nil
}

func (f *fakeAsker) DeleteTaskConversations(_ context.Context, ids []uint) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, ids...)
	return len(ids), nil
}

// fakeNotifier 记下发出的通知，“任务结果”算发送成功。
type fakeNotifier struct {
	mu      sync.Mutex
	sent    []notify.Message
	targets [][]notify.Target // 每次发到哪些渠道
	// linkOff 模拟“设定 › 通知”里没打开“通知里带 SimpleOps 链接”（真服务的默认）；这里默认带。
	linkOff bool
	// reminders 是在网页提醒里留的（Remind），users 是各给谁看。
	reminders []notify.Message
	users     []string
}

func (f *fakeNotifier) Remind(_ context.Context, _, _, user string, m notify.Message) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reminders, f.users = append(f.reminders, m), append(f.users, user)
	return true, nil
}

func (f *fakeNotifier) IncludeLink(context.Context) bool { return !f.linkOff }

func (f *fakeNotifier) DispatchTo(_ context.Context, _, _ string, targets []notify.Target, m notify.Message) []notify.Delivery {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	f.targets = append(f.targets, targets)
	return []notify.Delivery{{ChannelID: 1, ChannelName: "运维群", Kind: notify.KindFeishu}}
}

// CleanTargets 只认 1 号（网页提醒）和 2 号（飞书群）渠道。
func (f *fakeNotifier) CleanTargets(_ context.Context, in []notify.Target) ([]notify.Target, error) {
	for _, t := range in {
		if t.ChannelID != 1 && t.ChannelID != 2 {
			return nil, fmt.Errorf("%w：渠道 #%d 不存在", notify.ErrInvalid, t.ChannelID)
		}
	}
	return in, nil
}

// DefaultTargets 模拟默认勾网页提醒（1 号渠道）。
func (f *fakeNotifier) DefaultTargets(context.Context) []notify.Target {
	return []notify.Target{{ChannelID: 1, Recipients: []string{}}}
}

func (f *fakeNotifier) messages() []notify.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]notify.Message{}, f.sent...)
}

// fakeSkills 代替技能服务：只有 7 号技能。
type fakeSkills struct{}

func (fakeSkills) Exist(_ context.Context, ids []uint) error {
	for _, id := range ids {
		if id != 7 {
			return skill.ErrNotFound
		}
	}
	return nil
}

func (fakeSkills) List(context.Context) ([]skill.Skill, error) {
	return []skill.Skill{{ID: 7, Name: "磁盘巡检", Description: "磁盘使用率巡检", Enabled: true}}, nil
}

const testInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo"
  }]}]}`

type testEnv struct {
	svc      *Service
	asker    *fakeAsker
	notifier *fakeNotifier
	scope    inventory.Scope
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	inv, err := inventory.Parse([]byte(testInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	asker := &fakeAsker{answer: "【正常】磁盘都在 70% 以下 [E1]"}
	notifier := &fakeNotifier{}
	svc := NewService(db, inv, asker, notifier, fakeSkills{}, Config{
		Defaults:  Defaults{MaxIterations: 12, MaxTokens: 80000, TimeoutMinutes: 10},
		PublicURL: "http://agent.local:18800/",
		Queue:     jobs.NewPGQueue(db),
		Tick:      time.Hour, // 测试里手动调 dispatchDue
	})
	return &testEnv{svc: svc, asker: asker, notifier: notifier, scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func dailyInput() Input {
	return Input{Name: "每日磁盘巡检", Instructions: "检查所有主机的磁盘使用率，超过 80% 算异常", SkillIDs: []uint{7},
		TriggerKind: TriggerSchedule, Schedule: &Schedule{Every: EveryDay, Time: "08:30"}}
}

// “最多 token”：不填用默认，-1（页面上留空）是不限、存成 0，运行时真的不限 token、轮数照旧；超出范围的报错。
func TestTokenCapOptional(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)

	in := Input{Name: "现在查一下", Instructions: "查磁盘", TriggerKind: TriggerOnce, MaxTokens: unlimitedTokens}
	created, run, err := env.svc.Create(ctx, env.scope, in, "ops1")
	if err != nil || created.MaxTokens != 0 || created.MaxIterations != 12 {
		t.Fatalf("留空应存成不限，轮数照默认：%+v %v", created, err)
	}
	waitFor(t, "跑完", func() bool { r, _ := env.svc.GetRun(ctx, run.ID); return r.finished() })
	env.asker.mu.Lock()
	got := env.asker.limits[0]
	env.asker.mu.Unlock()
	if got.MaxTokens != 0 || got.MaxIterations != 12 {
		t.Fatalf("运行时应不限 token、轮数照旧：%+v", got)
	}

	in.MaxTokens = 0
	if created, _, err := env.svc.Create(ctx, env.scope, in, "ops1"); err != nil || created.MaxTokens != 80000 {
		t.Fatalf("没填用默认值：%+v %v", created, err)
	}
	for _, bad := range []int{-2, 1, 999, maxTokensLimit + 1} {
		in.MaxTokens = bad
		if _, _, err := env.svc.Create(ctx, env.scope, in, "ops1"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "留空") {
			t.Fatalf("%d 不在范围里，应报错并说明可以留空：%v", bad, err)
		}
	}
}

// 定时任务：新建是待试跑，不试跑不能启用；试跑不发通知；启用后算出下次时间；
// 改了要做的事回到待试跑，只改名称和时间状态不变。
func TestScheduleTaskLifecycle(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)

	task, run, err := env.svc.Create(ctx, env.scope, dailyInput(), "ops1")
	if err != nil || run != nil {
		t.Fatalf("新建定时任务失败：%v %+v", err, run)
	}
	if task.Status != StatusTrial || task.MaxIterations != 12 || task.MaxTokens != 80000 || task.NotifyMode != NotifyAbnormal || task.DailyLimit != 20 {
		t.Fatalf("新建的定时任务应待试跑、上限取默认：%+v", task)
	}
	if _, err := env.svc.Enable(ctx, task.ID, "ops1"); err == nil {
		t.Fatal("没试跑不应能启用")
	}
	if _, err := env.svc.RunNow(ctx, task.ID, "ops1"); err == nil {
		t.Fatal("没试跑不应能立即运行")
	}
	if _, _, err := env.svc.Create(ctx, env.scope, Input{Name: "x", Instructions: "y", TriggerKind: TriggerSchedule,
		Schedule: &Schedule{Every: EveryDay, Time: "09:00"}, SkillIDs: []uint{8}}, "ops1"); err == nil {
		t.Fatal("指定不存在的技能应报错")
	}

	trial, err := env.svc.Trial(ctx, task.ID, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "试跑跑完", func() bool { r, _ := env.svc.GetRun(ctx, trial.ID); return r.finished() })
	r, _ := env.svc.GetRun(ctx, trial.ID)
	if r.Status != RunDone || r.Verdict != VerdictNormal || r.Iterations != 3 || r.ToolCalls != 2 || r.WastedToolCalls != 1 ||
		r.InputTokens != 1200 || r.Signature != "task:1" || r.ConversationID == nil || r.AnswerMessageID == nil ||
		len(r.SkillsUsed) != 1 || r.SkillsUsed[0].Version != 2 || r.SkillsUsed[0].How != "specified" {
		t.Fatalf("试跑记录不对：%+v", r)
	}
	if len(env.notifier.messages()) != 0 {
		t.Fatal("试跑不应发通知")
	}
	if env.asker.skills[0][0] != 7 || env.asker.limits[0].MaxIterations != 12 {
		t.Fatalf("运行会话应固定加载任务指定的技能、用任务的上限：%v %v", env.asker.skills, env.asker.limits)
	}
	q := env.asker.questions[0]
	if !strings.Contains(q, "每日磁盘巡检") || !strings.Contains(q, "【正常】") || !strings.Contains(q, "上个月") || !strings.Contains(q, "超过 80%") {
		t.Errorf("问题里应有任务名、判断标记、时间段和要做的事：%s", q)
	}

	enabled, err := env.svc.Enable(ctx, task.ID, "ops1")
	if err != nil || enabled.Status != StatusEnabled || enabled.NextRunAt == nil || !enabled.NextRunAt.After(time.Now()) {
		t.Fatalf("试跑后应能启用并算出下次时间：%+v %v", enabled, err)
	}
	if enabled.NextRunAt.In(tokyo(t)).Format("15:04") != "08:30" {
		t.Errorf("下次运行应按环境时区 08:30：%v", enabled.NextRunAt.In(tokyo(t)))
	}

	in := dailyInput()
	in.Name, in.Schedule = "每日磁盘巡检（改名）", &Schedule{Every: EveryDay, Time: "09:15"}
	updated, err := env.svc.Update(ctx, task.ID, in, "ops2")
	if err != nil || updated.Status != StatusEnabled || updated.NextRunAt.In(tokyo(t)).Format("15:04") != "09:15" {
		t.Fatalf("只改名称和时间应保持启用、按新时间算：%+v %v", updated, err)
	}
	in.Instructions = "检查所有主机的磁盘使用率，超过 85% 算异常"
	updated, err = env.svc.Update(ctx, task.ID, in, "ops2")
	if err != nil || updated.Status != StatusTrial || updated.NextRunAt != nil {
		t.Fatalf("改了要做的事应回到待试跑：%+v %v", updated, err)
	}
	in.TriggerKind = TriggerOnce
	if _, err := env.svc.Update(ctx, task.ID, in, "ops2"); err == nil {
		t.Fatal("触发方式不能改")
	}

	// 删除：运行记录和运行会话一起删
	if _, err := env.svc.Delete(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.GetRun(ctx, trial.ID); err == nil {
		t.Error("删除任务后运行记录应一起删掉")
	}
	if len(env.asker.deleted) != 1 || env.asker.deleted[0] != *r.ConversationID {
		t.Errorf("删除任务应删掉运行会话：%v", env.asker.deleted)
	}
}

// 一次性任务：选“立即”马上运行，跑完“已完成”；只在异常时通知：结论是异常就发“任务结果”。
func TestOnceTaskNotifiesAbnormal(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)
	env.asker.answer = "【异常】vm-01 的 / 分区 92% [E1]"

	task, run, err := env.svc.Create(ctx, env.scope, Input{Name: "最近变更排查", Instructions: "查过去 24 小时的部署和配置改动",
		TriggerKind: TriggerOnce, NotifyMode: NotifyAbnormal, MaxIterations: 5}, "ops1")
	if err != nil || run == nil || run.Trigger != RunOnce {
		t.Fatalf("立即执行的一次性任务应马上排队：%v %+v", err, run)
	}
	waitFor(t, "一次性任务跑完", func() bool { r, _ := env.svc.GetRun(ctx, run.ID); return r.finished() && r.NotifyResult != "" })
	r, _ := env.svc.GetRun(ctx, run.ID)
	if r.Verdict != VerdictAbnormal || !strings.HasPrefix(r.NotifyResult, "已通知") || r.NotifiedAt == nil {
		t.Fatalf("异常结论应通知并记下结果：%+v", r)
	}
	got, _ := env.svc.Get(ctx, task.ID)
	if got.Status != StatusDone || got.NextRunAt != nil {
		t.Errorf("一次性任务跑完应为已完成：%+v", got)
	}
	msgs := env.notifier.messages()
	if len(msgs) != 1 || msgs[0].Event != notify.EventTaskResult || msgs[0].Title != "[SimpleOps 任务 #1] 异常 · 最近变更排查" ||
		!strings.HasPrefix(msgs[0].Meta, "演示项目 / 开发环境 · 一次性 · ") || msgs[0].Ref != "任务 #1 · 运行 #1" ||
		msgs[0].Email == nil || !strings.HasPrefix(msgs[0].Email.Subject, "[SimpleOps 任务 #1] 异常 · 最近变更排查（演示项目 / 开发环境）") ||
		msgs[0].Link != "http://agent.local:18800/#/tasks/1/runs/1" || msgs[0].Level != notify.LevelWarning {
		t.Fatalf("通知内容不对：%+v", msgs)
	}
	if env.asker.limits[0].MaxIterations != 5 {
		t.Errorf("应使用任务自己的轮数上限：%+v", env.asker.limits)
	}

	// 已完成的一次性任务还能手动再跑一次；结论正常、只在异常时通知：不发
	env.asker.answer = "【正常】过去 24 小时没有变更"
	again, err := env.svc.RunNow(ctx, task.ID, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "再跑一次", func() bool { r, _ := env.svc.GetRun(ctx, again.ID); return r.finished() && r.NotifyResult != "" })
	time.Sleep(100 * time.Millisecond)
	if len(env.notifier.messages()) != 1 {
		t.Error("正常结论在“只在异常时通知”下不应发通知")
	}
	if r, _ := env.svc.GetRun(ctx, again.ID); !strings.Contains(r.NotifyResult, "结论正常") {
		t.Errorf("没发通知也应写明原因：%q", r.NotifyResult)
	}
	if _, _, err := env.svc.Create(ctx, env.scope, Input{Name: "过去", Instructions: "x", TriggerKind: TriggerOnce,
		RunAt: ptr(time.Now().Add(-time.Hour))}, "ops1"); err == nil {
		t.Error("指定的时间已经过去应报错")
	}
}

// 任务运行页里的追问答完了而提问的人不在：只提醒他，点开回到那次运行。不认识的会话什么都不做。
func TestRemindAsker(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)
	_, run, err := env.svc.Create(ctx, env.scope, Input{Name: "最近变更排查", Instructions: "查部署", TriggerKind: TriggerOnce, NotifyMode: NotifyNone}, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "跑完", func() bool { r, _ := env.svc.GetRun(ctx, run.ID); return r.finished() && r.NotifyResult != "" })
	r, _ := env.svc.GetRun(ctx, run.ID)

	env.svc.RemindAsker(ctx, chat.Unseen{ConversationID: *r.ConversationID, Kind: chat.KindTask, User: "ops1", Question: "要不要看上周的？"})
	env.svc.RemindAsker(ctx, chat.Unseen{ConversationID: 9999, Kind: chat.KindTask, User: "ops1", Answer: "别的会话"})
	env.notifier.mu.Lock()
	defer env.notifier.mu.Unlock()
	if len(env.notifier.reminders) != 1 || env.notifier.users[0] != "ops1" {
		t.Fatalf("应只提醒 ops1 一次：%+v", env.notifier.reminders)
	}
	m := env.notifier.reminders[0]
	if m.Title != fmt.Sprintf("任务 #%d · 等你回答 · 最近变更排查", r.TaskID) || m.Route != fmt.Sprintf("#/tasks/%d/runs/%d", r.TaskID, r.ID) || m.Body != "要不要看上周的？" {
		t.Errorf("提醒的内容不对：%+v", m)
	}
}

// 调度：错过很久的只补跑最近一次（标“补跑”），下次时间往后算；到达每日上限的记“没执行”；
// 指定时间的一次性任务到点运行。
func TestDispatchDue(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	task, _, err := env.svc.Create(ctx, env.scope, dailyInput(), "ops1")
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-26 * time.Hour)
	env.svc.db.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"status": StatusEnabled, "next_run_at": past})
	n, err := env.svc.dispatchDue(ctx)
	if err != nil || n != 1 {
		t.Fatalf("应排 1 次运行：%d %v", n, err)
	}
	var runs []Run
	env.svc.db.Where("task_id = ?", task.ID).Find(&runs)
	if len(runs) != 1 || runs[0].Trigger != RunCatchup || !strings.Contains(runs[0].TriggerDetail, "补跑") || runs[0].Status != RunQueued {
		t.Fatalf("错过的定时任务应只补跑一次：%+v", runs)
	}
	got, _ := env.svc.Get(ctx, task.ID)
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) || got.LastRunID == nil || *got.LastRunID != runs[0].ID {
		t.Fatalf("下次时间应往后算、记下最近一次运行：%+v", got)
	}
	// 上一次还在排队：到点了也跳过
	env.svc.db.Model(&Task{}).Where("id = ?", task.ID).Update("next_run_at", time.Now().Add(-time.Minute))
	if n, _ := env.svc.dispatchDue(ctx); n != 0 {
		t.Fatal("上一次没跑完时不应再排")
	}
	// 每日上限：已经自动跑了 1 次，上限 1
	env.svc.db.Model(&Run{}).Where("task_id = ? AND status = ?", task.ID, RunQueued).Update("status", RunDone)
	env.svc.db.Model(&Task{}).Where("id = ?", task.ID).Updates(map[string]any{"daily_limit": 1, "next_run_at": time.Now().Add(-time.Minute)})
	if n, _ := env.svc.dispatchDue(ctx); n != 0 {
		t.Fatal("到达每日上限不应再排")
	}
	var skipped []Run
	env.svc.db.Where("task_id = ? AND status = ?", task.ID, RunSkipped).Order("id").Find(&skipped)
	if len(skipped) != 2 || !strings.Contains(skipped[1].Error, "每天最多 1 次") || !strings.Contains(skipped[0].Error, "还没结束") {
		t.Fatalf("跳过的运行应记下原因：%+v", skipped)
	}

	// 指定时间的一次性任务
	soon := time.Now().Add(2 * time.Minute)
	once, _, err := env.svc.Create(ctx, env.scope, Input{Name: "明早检查", Instructions: "检查证书", TriggerKind: TriggerOnce, RunAt: &soon}, "ops1")
	if err != nil || once.Status != StatusEnabled || once.NextRunAt == nil {
		t.Fatalf("指定时间的一次性任务应等着到点：%+v %v", once, err)
	}
	if n, _ := env.svc.dispatchDue(ctx); n != 0 {
		t.Fatal("还没到点不应运行")
	}
	env.svc.now = func() time.Time { return time.Now().Add(3 * time.Minute) }
	if n, _ := env.svc.dispatchDue(ctx); n != 1 {
		t.Fatal("到点应运行")
	}
	got, _ = env.svc.Get(ctx, once.ID)
	if got.NextRunAt != nil {
		t.Error("一次性任务排上之后不应再有下次时间")
	}
}

// 一句话建任务：从模型回答里取出 JSON（带代码块也行），技能按名字找，时间按环境时区。
func TestParseDraft(t *testing.T) {
	loc := tokyo(t)
	skills := []SkillInfo{{ID: 7, Name: "磁盘巡检"}}
	out := "```json\n" + `{"name":"月度报告","instructions":"统计上个月 CPU 和网络收发","trigger_kind":"schedule",
"schedule":{"every":"month_workday","time":"09:00","day":1},"notify_mode":"always","skills":["磁盘巡检","不存在"],"note":"时间是我选的"}` + "\n```"
	d, err := parseDraft(out, loc, skills)
	if err != nil || d.Issue != "" || d.Input.Schedule.Every != EveryMonthWorkday || d.Input.NotifyMode != NotifyAlways ||
		len(d.Input.SkillIDs) != 1 || d.Input.SkillIDs[0] != 7 || d.Note != "时间是我选的" {
		t.Fatalf("草稿解析不对：%+v %v", d, err)
	}
	d, err = parseDraft(`{"name":"查变更","instructions":"查","trigger_kind":"once","run_at":"2026-12-11 09:00","notify_mode":"bogus"}`, loc, skills)
	if err != nil || d.Input.RunAt == nil || d.Input.RunAt.In(loc).Format("2006-01-02 15:04") != "2026-12-11 09:00" || d.Input.NotifyMode != NotifyAbnormal {
		t.Fatalf("一次性草稿解析不对：%+v %v", d, err)
	}
	d, _ = parseDraft(`{"name":"x","instructions":"y","trigger_kind":"schedule","schedule":{"every":"day","time":"9点"}}`, loc, skills)
	if d.Issue == "" {
		t.Error("时间不合法应在 issue 里说明")
	}
	if _, err := parseDraft("我不知道", loc, skills); err == nil {
		t.Error("没有 JSON 应报错")
	}
}

func ptr[T any](v T) *T { return &v }

// “设定 › 通知”没打开“通知里带 SimpleOps 链接”（默认）：任务结果的通知不带“打开这次运行”。
func TestTaskNoticeWithoutSiteLink(t *testing.T) {
	env := newTestEnv(t)
	env.notifier.linkOff = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)
	env.asker.answer = "【异常】vm-01 的 / 分区 92% [E1]"

	_, run, err := env.svc.Create(ctx, env.scope, Input{Name: "磁盘巡检", Instructions: "看各分区用量",
		TriggerKind: TriggerOnce, NotifyMode: NotifyAlways, MaxIterations: 5}, "ops1")
	if err != nil || run == nil {
		t.Fatalf("创建任务失败：%v", err)
	}
	waitFor(t, "任务跑完", func() bool { r, _ := env.svc.GetRun(ctx, run.ID); return r.finished() && r.NotifyResult != "" })
	msgs := env.notifier.messages()
	if len(msgs) != 1 || msgs[0].Link != "" || !strings.Contains(msgs[0].Body, "92%") {
		t.Fatalf("通知应照常发出、但不带链接：%+v", msgs)
	}
	if mail := msgs[0].Email; mail == nil || strings.Contains(mail.HTML, "agent.local") || strings.Contains(mail.Text, "agent.local") {
		t.Errorf("邮件里也不带链接：%+v", mail)
	}
}

// 任务通知的排版：短标题、群聊概要行、阶段性提示挪到概要和邮件里、邮件 HTML 把表格画成表格。
func TestTaskMessageLayout(t *testing.T) {
	env := newTestEnv(t)
	task := &Task{ID: 2, Name: "4台主机24小时资源使用率查询", ProjectID: "demo", Environment: "dev", NotifyMode: NotifyAlways}
	run := &Run{ID: 7, TaskID: 2, Trigger: RunOnce, TriggerDetail: "一次性任务，确认后立即执行", Status: RunLimit, Verdict: VerdictAbnormal,
		ToolCalls: 7, DurationMS: (7*60 + 54) * 1000, InputTokens: 60000, OutputTokens: 6724,
		Summary: "> 本轮查询已达到token 上限（30000），下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。需要的话可以接着追问。\n\n" +
			"【异常】\n\n**结论**：worker-1 内存最高 92.4% [E2]。\n\n| 主机 | 内存最高 |\n|---|---|\n| worker-1 | 92.4% |"}
	m := env.svc.buildMessage(task, run, "")
	if m.Title != "[SimpleOps 任务 #2] 异常（阶段性） · 4台主机24小时资源使用率查询" {
		t.Errorf("标题：%s", m.Title)
	}
	if m.Meta != "演示项目 / 开发环境 · 一次性 · 7 次查询 · 用时 7 分 54 秒 · 66,724 token\n到达 token 上限（30000），下面是阶段性结论" {
		t.Errorf("概要行：%q", m.Meta)
	}
	if strings.Contains(m.Body, "本轮查询已达到") || !strings.HasPrefix(m.Body, "【异常】") {
		t.Errorf("正文去掉阶段性提示（通用 Webhook 拿到的完整结论里判断照旧留着）：%q", m.Body)
	}
	mail := m.Email
	if mail == nil || mail.Subject != "[SimpleOps 任务 #2] 异常（阶段性） · 4台主机24小时资源使用率查询（演示项目 / 开发环境）" {
		t.Fatalf("邮件标题带环境：%+v", mail)
	}
	for _, want := range []string{"<table", "<td style=\"border:1px solid #e3dfd3\">worker-1</td>", "到达 token 上限（30000），下面是阶段性结论", "66,724 token"} {
		if !strings.Contains(mail.HTML, want) {
			t.Errorf("邮件 HTML 里应有 %s：%s", want, mail.HTML)
		}
	}
	for _, bad := range []string{"【异常】", "[E2]", "结论</strong>：", "&gt; 本轮"} {
		if strings.Contains(mail.HTML, bad) {
			t.Errorf("邮件 HTML 里不该有 %s：%s", bad, mail.HTML)
		}
	}
	if !strings.Contains(mail.Text, "======== 结论 ========") || !strings.Contains(mail.Text, "| worker-1 | 92.4% |") {
		t.Errorf("纯文本邮件照样有完整结论：%s", mail.Text)
	}
	if got := thousands(1234567); got != "1,234,567" || thousands(999) != "999" {
		t.Errorf("千分位：%s", got)
	}
}

// 通知方式：新建没指定时默认勾网页提醒；修改时不传保持原样、传空数组表示一个都不发（运行记录写明原因）；
// 勾了不存在的渠道拒绝；发通知时发到任务勾选的渠道。
func TestTaskNotifyTargets(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.svc.Start(ctx)

	in := Input{Name: "磁盘检查", Instructions: "查磁盘", TriggerKind: TriggerOnce, NotifyMode: NotifyAlways, RunAt: ptr(time.Now().Add(time.Hour))}
	task, _, err := env.svc.Create(ctx, env.scope, in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if len(task.NotifyTargets) != 1 || task.NotifyTargets[0].ChannelID != 1 {
		t.Fatalf("新任务默认勾网页提醒：%+v", task.NotifyTargets)
	}

	in.NotifyTargets = &[]notify.Target{{ChannelID: 9}}
	if _, err := env.svc.Update(ctx, task.ID, in, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Errorf("勾了不存在的渠道应拒绝：%v", err)
	}
	in.NotifyTargets = &[]notify.Target{{ChannelID: 1}, {ChannelID: 2}}
	if got, err := env.svc.Update(ctx, task.ID, in, "ops1"); err != nil || len(got.NotifyTargets) != 2 {
		t.Fatalf("改成发网页提醒和飞书群：%+v %v", got, err)
	}
	in.NotifyTargets = nil
	if got, err := env.svc.Update(ctx, task.ID, in, "ops1"); err != nil || len(got.NotifyTargets) != 2 {
		t.Fatalf("不传通知方式时保持原样：%+v %v", got, err)
	}
	run, err := env.svc.RunNow(ctx, task.ID, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "运行完", func() bool { r, _ := env.svc.GetRun(ctx, run.ID); return r.finished() && r.NotifyResult != "" })
	env.notifier.mu.Lock()
	sentTo := env.notifier.targets[len(env.notifier.targets)-1]
	msg := env.notifier.sent[len(env.notifier.sent)-1]
	env.notifier.mu.Unlock()
	if len(sentTo) != 2 || sentTo[1].ChannelID != 2 {
		t.Errorf("应发到任务勾选的两个渠道：%+v", sentTo)
	}
	if msg.Route != fmt.Sprintf("#/tasks/%d/runs/%d", task.ID, run.ID) {
		t.Errorf("网页提醒点开要跳到这次运行：%q", msg.Route)
	}

	in.NotifyTargets = &[]notify.Target{}
	if got, err := env.svc.Update(ctx, task.ID, in, "ops1"); err != nil || got.NotifyTargets == nil || len(got.NotifyTargets) != 0 {
		t.Fatalf("传空数组表示一个都不发：%+v %v", got, err)
	}
	before := len(env.notifier.messages())
	run, err = env.svc.RunNow(ctx, task.ID, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "运行完", func() bool { r, _ := env.svc.GetRun(ctx, run.ID); return r.finished() && r.NotifyResult != "" })
	if r, _ := env.svc.GetRun(ctx, run.ID); !strings.Contains(r.NotifyResult, "没有勾选通知方式") || len(env.notifier.messages()) != before {
		t.Errorf("没勾通知方式不发，并写明原因：%q", r.NotifyResult)
	}
}

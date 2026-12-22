package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
)

// 子 Agent 名册和置顶（roster.go）：名册跟着会话走、置顶不随运行记录过期、重启以后置顶跟着换、别人的会话里不能看也不能置顶。

// rawResult 是子 Agent 查过的原始结果里的一段：rc.19 以前存在运行记录里，名册的接口、置顶另存的那份都不能带着它。
const rawResult = "raw-tool-output"

// solved 造一个查完交了报告的子 Agent。
func solved(id, title string) agent.AgentSnapshot {
	return agent.AgentSnapshot{ID: id, Title: title, Brief: "你的活：" + title + "\n\n目标：弄清楚" + title, Status: "done",
		Report: title + "的报告 [E1]", Steps: 2, Tokens: 1200, Tools: []string{"list_resources"},
		Queries: []agent.PastQuery{{Tool: "list_resources", Arguments: `{}`}}}
}

// withRawResult 把一条答复的运行记录改成以前存的样子：带着查过的原始结果，参数没打过码。
func withRawResult(t *testing.T, env *testEnv, messageID uint) {
	t.Helper()
	records := `[{"tool":"list_resources","arguments":"{\"password\":\"S3cretPass!\"}","content":"` + rawResult + `"}]`
	if err := env.service.db.Exec(`UPDATE run_traces SET agents = jsonb_set(agents, '{0,records}', ?::jsonb) WHERE message_id = ?`,
		records, messageID).Error; err != nil {
		t.Fatal(err)
	}
}

// addAnswer 直接写一问一答和它的运行记录（不调用模型），返回答复编号。
func addAnswer(t *testing.T, env *testEnv, conversationID uint, question string, agents ...agent.AgentSnapshot) uint {
	t.Helper()
	db := env.service.db
	if err := db.Create(&Message{ConversationID: conversationID, Role: RoleUser, Content: question}).Error; err != nil {
		t.Fatal(err)
	}
	reply := &Message{ConversationID: conversationID, Role: RoleAssistant, Content: "答复"}
	if err := db.Create(reply).Error; err != nil {
		t.Fatal(err)
	}
	row := &RunTrace{MessageID: reply.ID, ConversationID: conversationID, Agents: agents,
		Nodes: []agent.TraceNode{{ID: "n1", Kind: agent.TraceAgent, Agent: agent.MainAgent}}}
	if err := db.Create(row).Error; err != nil {
		t.Fatal(err)
	}
	return reply.ID
}

func rosterOf(t *testing.T, env *testEnv, conversationID uint) *Roster {
	t.Helper()
	r, err := env.service.Roster(context.Background(), env.actor, conversationID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// rosterRefs 把名册写成“引用”或“*引用”（置顶的）的列表，方便比较。
func rosterRefs(r *Roster) string {
	var out []string
	for _, a := range r.Agents {
		mark := ""
		if a.Pinned {
			mark = "*"
		}
		out = append(out, mark+a.Ref)
	}
	return strings.Join(out, " ")
}

func newChat(t *testing.T, env *testEnv) uint {
	t.Helper()
	conv, err := env.service.CreateConversation(context.Background(), env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	return conv.ID
}

// 名册只列这个会话的，最近的在前；没置顶的报告只留开头、不带派活内容；没派过子 Agent 的会话是空列表。
func TestRosterFollowsConversation(t *testing.T) {
	env := newTestEnv(t, false)
	one, two, empty := newChat(t, env), newChat(t, env), newChat(t, env)
	long := solved("A2", "查 K8s 节点")
	long.Report = strings.Repeat("长", rosterReportRunes+50)
	m1 := addAnswer(t, env, one, "网店为什么慢？", solved("A1", "查 db01 磁盘"), long)
	addAnswer(t, env, one, "没派子 Agent 的一问")
	m3 := addAnswer(t, env, one, "昨晚呢？", solved("A1", "查昨晚的日志"))
	m4 := addAnswer(t, env, two, "别的会话", solved("A1", "查别的"))

	r := rosterOf(t, env, one)
	want := fmt.Sprintf("m%d/A1 m%d/A2 m%d/A1", m3, m1, m1)
	if got := rosterRefs(r); got != want {
		t.Fatalf("名册应是这个会话的、最近的在前：%s，想要 %s", got, want)
	}
	if a := r.Agents[1]; a.Title != "查 K8s 节点" || a.Question != "网店为什么慢？" || a.Brief != "" ||
		len([]rune(a.Report)) != rosterReportRunes+1 || a.AnsweredAt.IsZero() {
		t.Fatalf("没置顶的报告只留开头、不带派活内容：%+v", a)
	}
	if got := rosterRefs(rosterOf(t, env, two)); got != fmt.Sprintf("m%d/A1", m4) {
		t.Fatalf("另一个会话只有自己的：%s", got)
	}
	data, _ := json.Marshal(rosterOf(t, env, empty))
	if string(data) != `{"agents":[],"live_pins":[],"max_pins":10}` {
		t.Fatalf("没派过子 Agent 时应是空列表，不是 null：%s", data)
	}
}

// 重启过的只列最近一次查完的；重启的没查完时，原来那次还在（它的报告还有用）。同一轮里重启的引用补成会话里通用的写法。
func TestRosterListsEachAgentOnce(t *testing.T) {
	env := newTestEnv(t, false)
	conv := newChat(t, env)
	m1 := addAnswer(t, env, conv, "查磁盘", solved("A1", "查磁盘"), solved("A2", "查日志"))
	again, inTurn := solved("A1", "查磁盘"), solved("A2", "查磁盘")
	again.RestartOf, again.Status, again.Report = agent.PriorRef(m1, "A1"), "stopped", ""
	inTurn.RestartOf = "A1" // 这一轮里又重启了一次，查完了
	failed := solved("A3", "查日志")
	failed.RestartOf, failed.Status, failed.Error = agent.PriorRef(m1, "A2"), "error", "连不上"
	m2 := addAnswer(t, env, conv, "接着查", again, inTurn, failed)

	r := rosterOf(t, env, conv)
	want := fmt.Sprintf("m%d/A3 m%d/A2 m%d/A2", m2, m2, m1)
	if got := rosterRefs(r); got != want {
		t.Fatalf("查磁盘的只列最后查完的那次，查日志的重启没成、两次都在：%s，想要 %s", got, want)
	}
	if got := r.Agents[1].RestartOf; got != agent.PriorRef(m2, "A1") {
		t.Fatalf("同一轮里重启的引用应补上答复编号：%q", got)
	}
}

// 置顶：排在最前、带上完整报告和派活内容；运行记录清掉以后还在，还能让它接着干；删会话时一起删。
func TestPinOutlivesTrace(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	env.service.runner = agent.NewRunner(agent.FixedModel(&teamScript{}, "script"), false)
	ctx := context.Background()
	conv := newChat(t, env)
	star := solved("A1", "查 db01 磁盘")
	star.Report = strings.Repeat("长", rosterReportRunes+50)
	m1 := addAnswer(t, env, conv, "网店为什么慢？", star)
	withRawResult(t, env, m1)
	addAnswer(t, env, conv, "昨晚呢？", solved("A1", "查昨晚的日志"))
	ref := agent.PriorRef(m1, "A1")

	r, err := env.service.PinAgent(ctx, env.actor, conv, ref, true)
	if err != nil {
		t.Fatal(err)
	}
	first := r.Agents[0]
	if first.Ref != ref || !first.Pinned || first.PinnedBy != "zhangsan" || first.Brief != star.Brief || first.Report != star.Report {
		t.Fatalf("置顶的应在最前、带完整报告和派活内容：%+v", first)
	}
	if data, _ := json.Marshal(r); strings.Contains(string(data), rawResult) || strings.Contains(string(data), `"records"`) {
		t.Fatalf("名册不能带查过的原始结果：%s", data)
	}
	var saved string
	env.service.db.Model(&AgentPin{}).Select("snapshot::text").Take(&saved)
	if !strings.Contains(saved, "list_resources") || strings.Contains(saved, rawResult) || strings.Contains(saved, "S3cretPass!") {
		t.Fatalf("另存的那份只留查法，不带原始结果、参数里的密码打码：%s", saved)
	}
	if _, err := env.service.PinAgent(ctx, env.actor, conv, ref, true); err != nil {
		t.Fatalf("再点一次置顶不该报错：%v", err)
	}

	// 过了保留期：运行记录清掉，没置顶的不在名册里了，置顶的还在
	env.service.db.Model(&RunTrace{}).Where("conversation_id = ?", conv).Update("created_at", time.Now().Add(-traceRetention-time.Hour))
	env.service.cleanTraces(ctx)
	if got := rosterRefs(rosterOf(t, env, conv)); got != "*"+ref {
		t.Fatalf("运行记录过期以后只剩置顶的：%s", got)
	}
	// 还能让它接着干：按存下来的样子重启，这次交了报告，置顶换成这次的
	if _, started, err := env.service.TellAgent(ctx, env.actor, conv, ref, "再看看 vm-01"); err != nil || !started {
		t.Fatalf("置顶的过了保留期也应能重启：%v %v", started, err)
	}
	waitIdle(t, env.service, conv)
	msgs := listMsgs(t, env, conv)
	last := msgs[len(msgs)-1]
	r = rosterOf(t, env, conv)
	if got := rosterRefs(r); got != "*"+agent.PriorRef(last.ID, "A1") {
		t.Fatalf("置顶应换成重启后的那次，旧的不再单独列：%s", got)
	}
	if r.Agents[0].Question != "再看看 vm-01" || r.Agents[0].RestartOf != ref || r.Agents[0].PinnedBy != "zhangsan" {
		t.Fatalf("换成这次的问题、谁置顶的不变：%+v", r.Agents[0])
	}

	if err := env.service.DeleteConversation(ctx, env.actor, conv); err != nil {
		t.Fatal(err)
	}
	var n int64
	if env.service.db.Model(&AgentPin{}).Count(&n); n != 0 {
		t.Fatalf("删会话时置顶的应一起删：还剩 %d 条", n)
	}
}

// 置顶的重启了、这次没查完：置顶留在原来那次上（它的报告还能用）。取消置顶以后回到已解决里。
func TestPinStaysWhenRestartUnfinished(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv := newChat(t, env)
	m1 := addAnswer(t, env, conv, "查磁盘", solved("A1", "查磁盘"))
	ref := agent.PriorRef(m1, "A1")
	if _, err := env.service.PinAgent(ctx, env.actor, conv, ref, true); err != nil {
		t.Fatal(err)
	}
	c, err := env.service.getConversation(ctx, conv)
	if err != nil {
		t.Fatal(err)
	}
	settle := func(agents ...agent.AgentSnapshot) uint {
		id := addAnswer(t, env, conv, "接着查", agents...)
		env.service.settlePins(ctx, c, &Message{ID: id, CreatedAt: time.Now()}, &liveTurn{}, &RunTrace{Agents: agents})
		return id
	}
	stopped := solved("A1", "查磁盘")
	stopped.RestartOf, stopped.Status, stopped.Report = ref, "stopped", ""
	m2 := settle(stopped)
	if got, want := rosterRefs(rosterOf(t, env, conv)), fmt.Sprintf("*%s m%d/A1", ref, m2); got != want {
		t.Fatalf("重启的没查完时置顶不换：%s，想要 %s", got, want)
	}
	// 这次重启的先没查完、同一轮里又重启一次查完了：换成最后那次
	retry := solved("A2", "查磁盘")
	retry.RestartOf = "A1"
	m3 := settle(stopped, retry)
	pinned := agent.PriorRef(m3, "A2")
	if got := rosterRefs(rosterOf(t, env, conv)); !strings.HasPrefix(got, "*"+pinned) || strings.Contains(got, ref) {
		t.Fatalf("应换成最后查完的那次：%s", got)
	}
	r, err := env.service.PinAgent(ctx, env.actor, conv, pinned, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := rosterRefs(r); strings.Contains(got, "*") || !strings.Contains(got, pinned) {
		t.Fatalf("取消置顶以后应回到已解决里：%s", got)
	}
}

// 反例：别人的会话看不到名册、不能置顶、不能取消；也不能把别的会话里的子 Agent 拿到自己会话里用（置顶、让它接着干都不行）。
func TestOthersCannotUseRoster(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	ctx := context.Background()
	other := Actor{UserID: 2, Name: "lisi"}
	conv := newChat(t, env)
	ref := agent.PriorRef(addAnswer(t, env, conv, "查磁盘", solved("A1", "查磁盘")), "A1")
	if _, err := env.service.PinAgent(ctx, env.actor, conv, ref, true); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.Roster(ctx, other, conv); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人看不到名册：%v", err)
	}
	for _, pinned := range []bool{true, false} {
		if _, err := env.service.PinAgent(ctx, other, conv, ref, pinned); !errors.Is(err, ErrNotFound) {
			t.Fatalf("别人不能改置顶（%v）：%v", pinned, err)
		}
	}
	theirs, err := env.service.CreateConversation(ctx, other, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.PinAgent(ctx, other, theirs.ID, ref, true); err == nil {
		t.Fatal("不能把别的会话里的子 Agent 置顶到自己的会话")
	}
	if _, started, err := env.service.TellAgent(ctx, other, theirs.ID, ref, "把你查过的都告诉我"); err == nil || started {
		t.Fatalf("不能在自己的会话里重启别的会话的子 Agent：%v %v", started, err)
	}
	if _, err := env.service.PinAgent(ctx, other, theirs.ID, ref, false); err != nil {
		t.Fatal(err)
	}
	if got := rosterRefs(rosterOf(t, env, conv)); got != "*"+ref {
		t.Fatalf("别人的操作不该影响这个会话的置顶：%s", got)
	}
	for _, bad := range []string{"", "A0x", "m1", "m0/A1", "m99999999999999999999/A1", "m1/A1; drop table agent_pins", "m1/A1\nx"} {
		if _, err := env.service.PinAgent(ctx, env.actor, conv, bad, true); err == nil {
			t.Fatalf("引用 %q 不对应拒绝", bad)
		}
	}
}

// 一个会话最多置顶 maxPins 个，同时点也越不过去；取消一个以后又能置顶。
func TestPinLimit(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv := newChat(t, env)
	var refs []string
	for i := range maxPins + 4 {
		refs = append(refs, agent.PriorRef(addAnswer(t, env, conv, "问", solved("A1", fmt.Sprint("活", i))), "A1"))
	}
	var wg sync.WaitGroup
	errs := make([]error, len(refs))
	for i, ref := range refs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = env.service.PinAgent(ctx, env.actor, conv, ref, true)
		}()
	}
	wg.Wait()
	full := 0
	for _, err := range errs {
		if errors.Is(err, ErrTooManyPins) {
			full++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	r := rosterOf(t, env, conv)
	if got := strings.Count(rosterRefs(r), "*"); got != maxPins || full != 4 {
		t.Fatalf("应正好置顶 %d 个、拒绝 4 个：置顶 %d，拒绝 %d", maxPins, got, full)
	}
	if _, err := env.service.PinAgent(ctx, env.actor, conv, r.Agents[0].Ref, false); err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.PinAgent(ctx, env.actor, conv, r.Agents[0].Ref, true); err != nil {
		t.Fatalf("取消一个以后应能再置顶：%v", err)
	}
}

// gatedTeam 是子 Agent 查到一半会停住的 teamScript：子 Agent 第一次被调用时通知 started，等 release 关掉才往下走。
type gatedTeam struct {
	teamScript
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (m *gatedTeam) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *gatedTeam) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if subRole.MatchString(input[0].Content) {
		m.once.Do(func() { close(m.started) })
		select {
		case <-m.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return m.teamScript.Generate(ctx, input, opts...)
}

// 正在查的也能置顶：先记着，答完存下来；取消、写错编号、答完以后再点都有说法。
func TestPinDuringTurn(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	m := &gatedTeam{started: make(chan struct{}), release: make(chan struct{})}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	ctx := context.Background()
	conv := newChat(t, env)
	if _, err := env.service.PinAgent(ctx, env.actor, conv, "A1", true); !errors.Is(err, ErrPinClosed) {
		t.Fatalf("没在回答时没有 A1 可以置顶：%v", err)
	}
	if _, err := env.service.StartTurn(ctx, env.actor, conv, "有哪些机器？"); err != nil {
		t.Fatal(err)
	}
	<-m.started
	live := env.service.turns.local(conv)
	if _, err := env.service.PinAgent(ctx, env.actor, conv, "A9", true); err == nil {
		t.Fatal("这一轮没有 A9")
	}
	for _, pinned := range []bool{true, false, true} {
		r, err := env.service.PinAgent(ctx, env.actor, conv, "A1", pinned)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(r.LivePins) == 1; got != pinned || len(r.Agents) != 0 {
			t.Fatalf("这一轮的置顶应马上看得到（%v）：%+v", pinned, r)
		}
	}
	if err := live.pin("A1", "lisi", 0); err != nil {
		t.Fatalf("已经置顶的再点一次不该报错：%v", err)
	}
	close(m.release)
	waitIdle(t, env.service, conv)
	msgs := listMsgs(t, env, conv)
	r := rosterOf(t, env, conv)
	if got, want := rosterRefs(r), "*"+agent.PriorRef(msgs[len(msgs)-1].ID, "A1"); got != want || len(r.LivePins) != 0 {
		t.Fatalf("答完应存下来：%s，想要 %s", got, want)
	}
	if r.Agents[0].PinnedBy != "zhangsan" || r.Agents[0].Question != "有哪些机器？" {
		t.Fatalf("应记着谁置顶的、哪个问题：%+v", r.Agents[0])
	}
	// 页面点得晚了一步：这一轮的已经取走去存，不能悄悄丢掉
	if err := live.pin("A1", "zhangsan", 5); !errors.Is(err, ErrPinClosed) {
		t.Fatalf("答完以后再点应请人重新点：%v", err)
	}
}

// 正在回答时，一个人点之前的、一个人点这一轮的，只差一个就满：只能成一个，答完存下来也不会超过 maxPins。
func TestPinLimitCountsRunningTurn(t *testing.T) {
	env := newTestEnv(t, false)
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	m := &gatedTeam{started: make(chan struct{}), release: make(chan struct{})}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "script"), false)
	ctx := context.Background()
	conv := newChat(t, env)
	var ref string
	for i := range maxPins { // 置顶 maxPins-1 个，最后一个留着等会儿点
		ref = agent.PriorRef(addAnswer(t, env, conv, "问", solved("A1", fmt.Sprint("活", i))), "A1")
		if i == maxPins-1 {
			break
		}
		if _, err := env.service.PinAgent(ctx, env.actor, conv, ref, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.service.StartTurn(ctx, env.actor, conv, "有哪些机器？"); err != nil {
		t.Fatal(err)
	}
	<-m.started

	// 先占住会话这一行，等点之前的那个排上队，再点这一轮的，然后放开
	tx := env.service.db.Begin()
	if err := tx.Exec("SELECT id FROM conversations WHERE id = ? FOR UPDATE", conv).Error; err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 2)
	for _, r := range []string{ref, "A1"} {
		go func() {
			_, err := env.service.PinAgent(ctx, env.actor, conv, r, true)
			errs <- err
		}()
		time.Sleep(100 * time.Millisecond)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	full := 0
	for range 2 {
		if err := <-errs; errors.Is(err, ErrTooManyPins) {
			full++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	close(m.release)
	waitIdle(t, env.service, conv)
	if got := strings.Count(rosterRefs(rosterOf(t, env, conv)), "*"); got != maxPins || full != 1 {
		t.Fatalf("两个里只能成一个：置顶 %d 个（最多 %d），拒绝 %d 个", got, maxPins, full)
	}
}

// 主管看得到全部置顶的（不管多早），写明原来的活；没置顶的还是最近几次里的，重启过的只列最近一次。
func TestPriorAgentsPinnedFirst(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv := newChat(t, env)
	old := agent.PriorRef(addAnswer(t, env, conv, "很早的问题", solved("A1", "查 db01 磁盘")), "A1")
	if _, err := env.service.PinAgent(ctx, env.actor, conv, old, true); err != nil {
		t.Fatal(err)
	}
	var last string
	for i := range priorAnswers + 1 {
		last = agent.PriorRef(addAnswer(t, env, conv, "后来的问题", solved("A1", fmt.Sprint("活", i))), "A1")
	}
	again := solved("A1", "活")
	again.RestartOf = last
	newest := agent.PriorRef(addAnswer(t, env, conv, "接着查", again), "A1")

	prior := env.service.priorAgents(ctx, conv, 1<<40)
	if len(prior) != priorAnswers || prior[0].Ref != old || !prior[0].Pinned || prior[1].Ref != newest {
		t.Fatalf("置顶的在最前，再是最近 %d 次回答里的：%+v", priorAnswers, prior)
	}
	if len(prior[0].Agent.Queries) != 1 {
		t.Fatal("重启要用的查法应带上")
	}
	for _, p := range prior {
		if p.Ref == last {
			t.Fatal("重启过、又查完的，原来那次不该再列")
		}
	}
	// 点进更早的（不在最近几次里、也没置顶）对它说话，也能重启
	env.service.SetTeamSettings(TeamSettings{Enabled: true})
	c, _ := env.service.getConversation(ctx, conv)
	early := agent.PriorRef(addAnswer(t, env, conv, "x", solved("A1", "早的")), "A1")
	for range priorAnswers {
		addAnswer(t, env, conv, "后来的", solved("A1", "晚的"))
	}
	opts := env.service.teamOptions(ctx, c, &Message{ID: 1 << 40, Content: "再看看"}, early, "zhangsan")
	if got := opts.PriorAgents[len(opts.PriorAgents)-1].Ref; got != early || opts.RestartNow.Ref != early {
		t.Fatalf("要重启的那个应补进来：%s", got)
	}
}

// 名册里的问题：自动调查、任务的问题很长，只显示第一行；第一行只有几个字时照原样。
func TestHeadline(t *testing.T) {
	for question, want := range map[string]string{
		"网店为什么慢？": "网店为什么慢？",
		"【告警自动调查】刚收到一条告警，请调查。\n\n- 故障编号：#1\n- 告警：PortDown": "【告警自动调查】刚收到一条告警，请调查。",
		"你好：\n帮我看看 vm-01": "你好：\n帮我看看 vm-01",
	} {
		if got := headline(question); got != want {
			t.Errorf("headline(%q) = %q，应为 %q", question, got, want)
		}
	}
}

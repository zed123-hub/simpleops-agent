package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
)

// 本文件是第 1 轮安全审查以后补的测试（审查写的反例测试在 zz_review_round1_test.go）。

// F2：子 Agent 的额度每一次调用都查，包括第一次；领到 0 就是 0，不是“不限”。上限暂不生效（有人看着）时照常放行。
func TestSubAgentGuardChecksEveryCall(t *testing.T) {
	input := []*schema.Message{schema.SystemMessage(strings.Repeat("系统提示", 500)), schema.UserMessage("查 db01")}
	zero := &budgetGuard{max: 0, perCall: true}
	if _, err := zero.before(input, 0); !errors.Is(err, errTokenBudget) {
		t.Fatalf("领到 0 额度的子 Agent 第一次调用也不该放行：%v", err)
	}
	watched := &budgetGuard{max: 0, perCall: true, active: func() bool { return false }}
	if _, err := watched.before(input, 0); err != nil {
		t.Fatalf("有人看着时上限不生效，应放行：%v", err)
	}
	small := &budgetGuard{max: 3000, perCall: true}
	if _, err := small.before(input, 0); !errors.Is(err, errTokenBudget) {
		t.Fatalf("放不下“这一次的输入 + 一步输出”就不调用：%v", err)
	}
	// 剩下的少于 stepCapBelow 时，这一次的输出限制在剩下的额度里（剩得多时不传 max_tokens，和主管一样）
	ok := &budgetGuard{max: 15000, perCall: true}
	limit, err := ok.before(input, 0)
	if err != nil {
		t.Fatalf("放得下应放行：%v", err)
	}
	if limit <= 0 || limit > 15000-ok.estimateInput(input) {
		t.Fatalf("输出应限制在剩下的额度里：%d", limit)
	}
	ok.record(&schema.TokenUsage{PromptTokens: 12000, CompletionTokens: 1000, TotalTokens: 13000}, false, false)
	if _, err := ok.before(input, 0); !errors.Is(err, errTokenBudget) {
		t.Fatalf("用到快满时下一次不该放行：%v", err)
	}
}

// F2：每个子 Agent 至少领 2 万；平均分不够时，只要不超过剩下的一半就按 2 万给，再不够（上限生效时）就不派。
func TestReserveFloor(t *testing.T) {
	g := &budgetGuard{max: 100000}
	if n, ok := g.reserve(6, minAgentTokens); !ok || n != minAgentTokens {
		t.Fatalf("平均分只有 1.6 万时应按 2 万给：%d %v", n, ok)
	}
	g.used = 70000 // 剩 1 万
	if n, ok := g.reserve(1, minAgentTokens); ok {
		t.Fatalf("剩 1 万不够一个子 Agent，上限生效时不该派：领到 %d", n)
	}
	watched := &budgetGuard{max: 100000, used: 90000, active: func() bool { return false }}
	if n, ok := watched.reserve(1, minAgentTokens); !ok || n != 10000 {
		t.Fatalf("有人看着时照样派，领到多少算多少：%d %v", n, ok)
	}
	if n, ok := (&budgetGuard{}).reserve(3, minAgentTokens); !ok || n != 0 {
		t.Fatalf("不限 token 时不用领额度：%d %v", n, ok)
	}
}

// F3：同一个之前问题里的子 Agent，一轮只能重启一次（再说话用 message_agent），重启也受“最多两批”管。
func TestPriorAgentRestartedOncePerTurn(t *testing.T) {
	ht := newHostTool()
	prior := []PriorAgent{{Ref: "m42/A1", Question: "db01？", Agent: AgentSnapshot{
		ID: "A1", Title: "查 db01", Brief: "你的活：查 db01", Tools: []string{"check_host"}, Status: agentDone, Report: "正常"}}}
	var second string
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if strings.HasPrefix(role, "A") {
			return say("报告：完成")
		}
		switch n {
		case 1:
			return call("m1", tc(NameRestartAgent, `{"agent":"m42/A1","instruction":"再看看"}`), tc(NameWaitAgents, `{"seconds":5}`))
		case 2:
			return call("m2", tc(NameRestartAgent, `{"agent":"m42/A1","instruction":"再看看昨晚"}`))
		case 3:
			if last := input[len(input)-1]; last.Role == schema.Tool {
				second = last.Content
			}
		}
		return say("完成")
	})
	in := teamInput(m, ht, NewLive())
	in.Team.PriorAgents = prior
	res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Agents) != 1 {
		t.Fatalf("同一个子 Agent 一轮只能重启一次：起了 %d 个", len(res.Agents))
	}
	if !strings.Contains(second, "已经重启过了") {
		t.Fatalf("第二次重启应告诉主管为什么不行：%q", second)
	}
}

// F4：重启之前问题里的子 Agent 时，它收到的上次报告里的证据编号改写成“上次的 E1”，写明上次是什么时候查的、值要重新查。
func TestRestartBriefMarksOldEvidence(t *testing.T) {
	src := AgentSnapshot{ID: "A1", Title: "查 db01", Brief: "你的活：查 db01", Report: "db01 正常 [E1]，磁盘 80% [E2]。"}
	from := &PriorAgent{Ref: "m42/A1", At: time.Date(2026, 12, 20, 9, 30, 0, 0, time.UTC)}
	brief := restartBrief(src, "再看看昨晚", "alice", from)
	if strings.Contains(brief, "[E1]") || strings.Contains(brief, "[E2]") || !strings.Contains(brief, "（上次的 E1）") {
		t.Fatalf("上次报告里的证据编号应改写：%s", brief)
	}
	if !strings.Contains(brief, "12-20 09:30") || !strings.Contains(brief, "都重新查") {
		t.Fatalf("应写明上次是什么时候查的、值要重新查：%s", brief)
	}
	same := restartBrief(src, "接着查", "主管", nil)
	if !strings.Contains(same, "[E1]") {
		t.Fatalf("同一轮里重启，证据编号仍然有效，不该改：%s", same)
	}
}

// F10：答复写好以后询问卡片一直没人回答、到时限结束：保留答复，不再调用任何模型（包括复核员）。
func TestNoReviewAfterCardTimeout(t *testing.T) {
	old := cardWaitLimit
	cardWaitLimit = 300 * time.Millisecond
	t.Cleanup(func() { cardWaitLimit = old })
	ht := newHostTool()
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "review" {
			return say(`{"ok": true}`)
		}
		if n == 1 {
			calls := [][2]string{tc(NameAskUser, `{"question":"要不要连 web01 一起查？","options":["要","不要"],"recommended":0}`)}
			for i := 1; i <= reviewMinSteps; i++ {
				calls = append(calls, tc("check_host", fmt.Sprintf(`{"host":"db0%d"}`, i)))
			}
			return call("m1", calls...)
		}
		if n == 2 {
			return say("db01～db03 都正常 [E1]。web01 要不要查等你回答。")
		}
		return say("不该走到这里")
	})
	in := teamInput(m, ht, NewLive())
	in.Team.Review = true
	res, err := NewRunner(nil, false).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if m.count("review") != 0 || m.count("main") != 2 {
		t.Fatalf("卡片超时后不该再调用模型：review %d main %d", m.count("review"), m.count("main"))
	}
	if !strings.Contains(res.Answer, "都正常") {
		t.Fatalf("应保留写好的答复：%q", res.Answer)
	}
}

// 运行记录要保留 30 天：思考、参数、文字里的密码令牌先打码再存、再推给页面。
func TestTraceMasksSecrets(t *testing.T) {
	tr := NewTrace(nil)
	id := tr.Add(TraceNode{Kind: TraceTool, Arguments: `{"cmd":"mysql -p","password":"S3cretPass!"}`,
		Reasoning: "用户贴了 token=abcd1234efgh 这个令牌"})
	tr.Update(id, func(n *TraceNode) { n.Text = "连接串 postgres://app:Hunter2pw@db01:5432/app" })
	for _, n := range tr.Nodes() {
		joined := n.Arguments + n.Reasoning + n.Text
		for _, secret := range []string{"S3cretPass!", "abcd1234efgh", "Hunter2pw"} {
			if strings.Contains(joined, secret) {
				t.Fatalf("运行记录里不该有机密原文 %q：%+v", secret, n)
			}
		}
	}
}

// 查询缓存的键保留数字原文：按 float64 解析会把两个不同的大数当成同一个参数。
func TestCacheKeyKeepsLargeNumbers(t *testing.T) {
	a := canonicalArguments(`{"id": 9007199254740993, "host": "db01"}`)
	b := canonicalArguments(`{"host":"db01","id":9007199254740992}`)
	if a == b {
		t.Fatalf("不同的大数不该算同样的参数：%s", a)
	}
	if canonicalArguments(`{"host":"db01", "id":1}`) != canonicalArguments(`{"id":1,"host":"db01"}`) {
		t.Fatal("只是键的顺序、空格不同应算同样的参数")
	}
}

// F5：这一轮查到的结果只在一段时间内复用（停着等卡片很久以后，“现在”的查询要重查）；续查放进来的上一段结果不过期。
func TestCacheEntriesExpire(t *testing.T) {
	old := cacheFreshFor
	cacheFreshFor = 20 * time.Millisecond
	t.Cleanup(func() { cacheFreshFor = old })
	c := newQueryCache()
	runs := 0
	run := func() (string, error) { runs++; return `{"status":"ok","summary":"cpu 30%"}`, nil }
	ctx := context.Background()
	_, _, _ = c.do(ctx, "check_host", `{"host":"db01"}`, run)
	if _, note, _ := c.do(ctx, "check_host", `{"host":"db01"}`, run); runs != 1 || note == "" {
		t.Fatalf("刚查过的应直接复用：执行 %d 次", runs)
	}
	time.Sleep(40 * time.Millisecond)
	if _, note, _ := c.do(ctx, "check_host", `{"host":"db01"}`, run); runs != 2 || note != "" {
		t.Fatalf("过了复用时间应重新查：执行 %d 次 %q", runs, note)
	}
	c.seed("check_host", `{"host":"web01"}`, `{"status":"ok","summary":"上一段查的"}`, "上一段调查已经查过")
	time.Sleep(40 * time.Millisecond)
	if _, note, _ := c.do(ctx, "check_host", `{"host":"web01"}`, run); runs != 2 || note == "" {
		t.Fatalf("续查放进来的上一段结果不过期：执行 %d 次", runs)
	}
}

// 第 2 轮 N5：提示词里之前子 Agent 的报告要点，证据编号也改写成“上次的 E1”。
func TestPriorAgentsListRewritesEvidence(t *testing.T) {
	text := formatPriorAgents([]PriorAgent{{Ref: "m42/A1", Question: "db01？", Agent: AgentSnapshot{
		ID: "A1", Title: "查 db01", Status: agentDone, Report: "db01 磁盘 80% [E2]。"}}})
	if strings.Contains(text, "[E2]") || !strings.Contains(text, "（上次的 E2）") {
		t.Fatalf("报告要点里的旧证据编号应改写：%s", text)
	}
}

// 第 2 轮 N6：续查时告诉主管上一轮是什么时候查的，隔得久了提醒“那时的值不一定是现在的值”。
func TestResumePromptSaysWhen(t *testing.T) {
	cp := &Checkpoint{Question: "db01 为什么慢？", Reason: "token 上限（3 万）", At: time.Now().Add(-72 * time.Hour)}
	p := cp.prompt()
	if !strings.Contains(p, "约 3 天前") || !strings.Contains(p, "不一定是现在的值") {
		t.Fatalf("应写明上一轮是几天前查的：%s", p)
	}
	fresh := (&Checkpoint{Question: "q", Reason: "r", At: time.Now().Add(-10 * time.Minute)}).prompt()
	if strings.Contains(fresh, "不一定是现在的值") {
		t.Fatalf("刚停下的不用提醒：%s", fresh)
	}
}

// 第 2 轮 N8：子 Agent 的报告、出错原因存进运行记录前也打码（可能抄了用户自己打的密码）。
func TestAgentReportMasked(t *testing.T) {
	tr := NewTrace(nil)
	id := tr.Add(TraceNode{Kind: TraceAgent, Title: "查 db01"})
	tr.Update(id, func(n *TraceNode) {
		n.Report = "用户给的 password=Hunter2pw 能登上"
		n.Error = "token=abcd1234efgh 过期"
	})
	for _, n := range tr.Nodes() {
		if strings.Contains(n.Report+n.Error, "Hunter2pw") || strings.Contains(n.Report+n.Error, "abcd1234efgh") {
			t.Fatalf("报告和出错原因里不该有机密原文：%+v", n)
		}
	}
	tm := &team{}
	snap := tm.snapshotLocked(&subAgent{id: "A1", title: "查 db01", brief: "密码: Hunter2pw", report: "password=Hunter2pw"})
	if strings.Contains(snap.Brief+snap.Report, "Hunter2pw") {
		t.Fatalf("存进运行记录的派活和报告不该有机密原文：%+v", snap)
	}
}

// 第 2 轮复核：子 Agent 最后一次输出被长度上限截断、又没调工具时，半截文字不当报告，由程序按查到的结果列。
func TestTruncatedReportListedByProgram(t *testing.T) {
	ht := newHostTool()
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			if n == 1 {
				return call("a1", tc("check_host", `{"host":"db01"}`))
			}
			msg := say("db01 的磁盘看起来")
			msg.ResponseMeta = &schema.ResponseMeta{FinishReason: "length"}
			return msg
		}
		if n == 1 {
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"g"}`), tc(NameWaitAgents, `{"seconds":5}`))
		}
		return say("结论")
	})
	res, err := NewRunner(nil, false).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Agents) != 1 || strings.Contains(res.Agents[0].Report, "看起来") || !strings.Contains(res.Agents[0].Report, "输出长度上限") {
		t.Fatalf("半截报告应换成程序列的结果：%+v", res.Agents)
	}
}

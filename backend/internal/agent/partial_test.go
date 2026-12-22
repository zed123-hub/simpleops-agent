package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// 查询结果放不下时先保最后查到的：最后几次带原文，更早的留一行摘要（带证据编号），不再从后面丢。
func TestPartialKeepsLatestResults(t *testing.T) {
	var records []toolRecord
	for i := 1; i <= 30; i++ {
		records = append(records, toolRecord{label: "执行只读命令", arguments: `{}`, content: fmt.Sprintf(
			`{"evidence_ids":["E%d"],"status":"ok","summary":"第%d步摘要","data":"原文%d开头%s"}`, i, i, i, strings.Repeat("中文日志", 700))})
	}
	got := partialPrompt("到上限了", records, partialResultTokens)
	if !strings.Contains(got, "原文30开头") || !strings.Contains(got, "原文29开头") {
		t.Fatal("最后查到的结果要带原文")
	}
	if strings.Contains(got, "原文1开头") || !strings.Contains(got, "第1步摘要") || !strings.Contains(got, `["E1"]`) {
		t.Fatal("放不下的早期结果要留摘要和证据编号")
	}
	if strings.Contains(got, "省略了") {
		t.Fatal("摘要都放得下时一次都不能丢")
	}
	if n := estimateText(got); n > partialResultTokens+1000 {
		t.Fatalf("超出预算：%d", n)
	}
	// 每次 3000 字的中文结果：以前按字节算，一次就占 9000，只放得下 4 次；现在按 token 算放得下 6 次
	if n := strings.Count(got, "开头中文日志"); n != 6 {
		t.Fatalf("带了 %d 次原文，应为 6", n)
	}

	// 预算小到连摘要都放不下：从最早的丢，写明丢了几次
	small := partialPrompt("到上限了", records, 300)
	if !strings.Contains(small, "第30步摘要") || strings.Contains(small, "第1步摘要") || !strings.Contains(small, "次查询结果太长，省略了") {
		t.Fatalf("应从最早的开始丢：%s", small)
	}
}

// 快到 token 上限时，结果带得少一点，把写结论的额度留出来。
func TestPartialLeavesRoomForAnswer(t *testing.T) {
	guard := newBudgetGuard(30000)
	guard.used = 15000
	base := []*schema.Message{schema.UserMessage("为什么慢？")}
	if room := guard.resultRoom(base, 0); room > 30000-15000-reserveAnswerOutput || room < minPartialResults {
		t.Fatalf("要给结论留 %d：%d", reserveAnswerOutput, room)
	}
	var none *budgetGuard
	if room := none.resultRoom(base, 0); room != partialResultTokens {
		t.Fatalf("没有上限时用默认的：%d", room)
	}
	if room := none.resultRoom(base, 6000); room != 6000 {
		t.Fatalf("本地模型上下文短时按它的来：%d", room)
	}
}

// breakingScript 是写到一半就断的 scriptModel：主管要写答复（不带工具调用）时断，整理阶段性答复时（没有工具）写完。
type breakingScript struct{ *scriptModel }

func (m breakingScript) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m breakingScript) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	names := callTools(nil, opts)
	msg := m.next(input, names)
	if roleOf(input) != "main" || len(msg.ToolCalls) > 0 || names == nil {
		return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
	}
	sr, sw := schema.Pipe[*schema.Message](2)
	sw.Send(schema.AssistantMessage("写到一半", nil), nil)
	sw.Send(nil, idleErr{})
	sw.Close()
	return sr, nil
}

// 主管写答复时一直断线：整理阶段性答复要带上子 Agent 查到的结果，不能只带主管自己查的（这里主管一次都没查）。
func TestGiveUpAfterBreakKeepsSubAgentResults(t *testing.T) {
	withFastResume(t, 1)
	ht := newHostTool()
	m := breakingScript{newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			return subAgentChecks(role, n, "db01")
		}
		switch {
		case n == 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"g"}`))
		case contentHas(input, "交了报告") || contentHas(input, "不能再调用任何工具") || n > maxScriptWaits:
			return say("db01 正常 [E1]。")
		default:
			return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":5}`))
		}
	})}
	res, err := NewRunner(nil, true).Run(context.Background(), teamInput(m, ht, NewLive()), (&sinkLog{}).sink)
	if err == nil || !res.Partial || !strings.Contains(res.Answer, "db01 正常 [E1]") {
		t.Fatalf("应给出阶段性答复：%v %+v", err, res)
	}
	if last := m.lastInput("main"); !strings.Contains(last, "子 Agent「查 db01」") || !strings.Contains(last, `"evidence_ids":["E1"]`) {
		t.Fatalf("整理答复时没带上子 Agent 查到的结果：%s", last)
	}
}

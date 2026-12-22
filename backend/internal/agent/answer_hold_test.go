package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 主管写的中间想法不推给页面（hold.go）。rc.18 上用户看到的“主管说一半的话就没了，
// 并且重新生成”，是主管收到最后一份报告后先写了约 500 token、同一条消息又调用了工具，页面上写出来的那段被清掉。
// 改之前的代码上这两条都会失败（那段字先推给页面、再清掉）。

// answerText 把推给页面的答复文字拼起来；resetAfterText 表示有没有“写出字以后又清掉”。
func answerText(log *sinkLog) (text string, deltas int, resetAfterText bool) {
	log.mu.Lock()
	defer log.mu.Unlock()
	var b strings.Builder
	for _, e := range log.events {
		switch e.Type {
		case event.TypeAnswerDelta:
			b.WriteString(e.Data.(event.AnswerDelta).Text)
			deltas++
		case event.TypeDraftReset:
			if b.Len() > 0 {
				resetAfterText = true
			}
		}
	}
	return b.String(), deltas, resetAfterText
}

// 收完报告、还没交复核时，主管先写了一段、同一步交复核：那段字不推给页面；复核通过以后写的答复照样边写边显示。
func TestInterimTextBeforeReviewNotShown(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		switch role {
		case "review":
			return say(`{"ok": true}`)
		case "A1":
			if n == 1 {
				return call("a1", tc("check_host", `{"host":"db01"}`))
			}
			return say("db01 磁盘 80% [E1]。")
		}
		switch n {
		case 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"看 db01","tools":["check_host"]}`))
		case 2:
			return call("m2", tc(NameWaitAgents, `{"seconds":10}`))
		case 3:
			msg := call("m3", tc(NameReviewFindings, `{"points":["db01 磁盘 80% [E1]"]}`))
			msg.Content = "中间想法：报告都收到了，先整理一下结论再交复核。"
			return msg
		}
		return say("最终答复：db01 磁盘用了 80% [E1]。")
	})
	m.chunked = true
	in := teamInput(m, newHostTool(), NewLive())
	in.Team.Review = true
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), in, log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if m.count("review") != 1 {
		t.Fatalf("应交复核一次：%d", m.count("review"))
	}
	text, deltas, reset := answerText(log)
	if strings.Contains(text, "中间想法") || reset {
		t.Fatalf("交复核那一步写的字不该推给页面、再清掉：%q（清过：%v）", text, reset)
	}
	if text != res.Answer || !strings.HasPrefix(text, "最终答复") {
		t.Fatalf("页面上应只出现最终答复：%q / %q", text, res.Answer)
	}
	if deltas < 2 {
		t.Fatalf("复核通过以后写的答复应边写边显示（分段推），只推了 %d 段", deltas)
	}
}

// 子 Agent 还在查时主管就写了答复：先不推，等报告到了带着它重写，页面上只出现重写后的那一份，不会写出来又清掉。
func TestAnswerWhileAgentRunningShownOnce(t *testing.T) {
	var m *scriptModel
	m = newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role == "A1" {
			// 等主管写完第一份答复（第 2 次调用模型）再交报告
			for m.count("main") < 2 {
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
			return say("db01 磁盘 80%。")
		}
		switch n {
		case 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"看 db01"}`))
		case 2:
			return say("先写的答复：db01 还在查。")
		}
		return say("最终答复：db01 磁盘用了 80%。")
	})
	m.chunked = true
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), teamInput(m, newHostTool(), NewLive()), log.sink)
	if err != nil {
		t.Fatal(err)
	}
	text, _, reset := answerText(log)
	if strings.Contains(text, "先写的答复") || reset {
		t.Fatalf("子 Agent 还在查时写的答复不该先推给页面、再清掉：%q（清过：%v）", text, reset)
	}
	if text != res.Answer || !strings.HasPrefix(text, "最终答复") {
		t.Fatalf("页面上应只出现带上报告的答复：%q / %q", text, res.Answer)
	}
}

// 没有子 Agent、不用复核的简单问题：照样边写边显示（不攒着）。
func TestPlainAnswerStillStreams(t *testing.T) {
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		return say("db01 正常，没有发现问题。")
	})
	m.chunked = true
	log := &sinkLog{}
	in := teamInput(m, newHostTool(), NewLive())
	in.Team.Review = true
	res, err := NewRunner(nil, true).Run(context.Background(), in, log.sink)
	if err != nil {
		t.Fatal(err)
	}
	text, deltas, _ := answerText(log)
	if text != res.Answer || deltas < 2 {
		t.Fatalf("简单问题的答复应分段推给页面：%d 段，%q", deltas, text)
	}
}

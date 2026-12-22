package agent

// 独立安全审查（有人看着时子 Agent 不限步数、消息和批数）写的测试，照“应该怎样”写。
// 用来钉住“页面一关，放开的东西都收得住”，以后改这块时不至于悄悄丢掉。

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/schema"
)

// 页面开着时 6 个子 Agent 都在无限地查（每步换一台主机，不会被重复查询拦下），主管一直等。
// 页面一关：查过 6 步的下一步就不再调用模型，由程序替它们交报告；主管收齐报告写答复，这一轮结束。
// 关掉以后每个子 Agent 最多再调用一次（关的那一刻已经过了步数检查、正在调用的那次）。
func TestWatchedReviewRunawayStopsWhenPageCloses(t *testing.T) {
	const agents = 6
	var watched atomic.Bool
	watched.Store(true)
	var mu sync.Mutex
	calls := map[string]int{}
	atClose := map[string]int{}
	closed := false
	m := newScript(func(role string, n int, input []*schema.Message) *schema.Message {
		if role != "main" {
			mu.Lock()
			calls[role] = n
			if !closed && len(calls) == agents {
				all := true
				for _, c := range calls {
					if c < 10 {
						all = false
					}
				}
				if all { // 6 个都查过 10 步了：关掉页面
					closed = true
					for r, c := range calls {
						atClose[r] = c
					}
					watched.Store(false)
				}
			}
			mu.Unlock()
			return call(fmt.Sprintf("%s-%d", role, n), tc("check_host", fmt.Sprintf(`{"host":"%s-h%d"}`, role, n)))
		}
		switch {
		case n == 1:
			var list [][2]string
			for i := 1; i <= agents; i++ {
				list = append(list, tc(NameDispatchAgent, fmt.Sprintf(`{"title":"活%d","goal":"g","tools":["check_host"]}`, i)))
			}
			return call("m1", list...)
		case strings.Count(allContent(input), "交了报告") >= agents:
			return say("完成。")
		case n > maxScriptWaits:
			return say("没等到报告。")
		}
		return call(fmt.Sprintf("m%d", n), tc(NameWaitAgents, `{"seconds":10}`))
	})
	done := make(chan struct{})
	var res *TurnResult
	var err error
	go func() {
		defer close(done)
		res, err = NewRunner(nil, false).Run(context.Background(), watchedInput(m, watched.Load), (&sinkLog{}).sink)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("页面关掉以后这一轮没有结束：放开的子 Agent 收不住")
	}
	if err != nil {
		t.Fatal(err)
	}
	if res.Answer != "完成。" {
		t.Fatalf("页面关掉以后应收齐 %d 份（程序代交的）报告再写答复：%q", agents, res.Answer)
	}
	mu.Lock()
	defer mu.Unlock()
	if !closed {
		t.Fatal("没走到关页面那一步")
	}
	for r, end := range calls {
		if end > atClose[r]+1 {
			t.Errorf("%s：关页面时已经调用 %d 次，之后又调用到第 %d 次（最多应再 1 次）", r, atClose[r], end)
		}
	}
}

// allContent 把输入里所有消息的文字接在一起（主管收到的报告可能分在几条里）。
func allContent(input []*schema.Message) string {
	var b strings.Builder
	for _, msg := range input {
		b.WriteString(msg.Content)
		b.WriteString("\n")
	}
	return b.String()
}

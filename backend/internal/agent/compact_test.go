package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
)

// 工具结果累计超过预算时，较早的换成摘要（保留状态、摘要、证据编号），最近几次保留原文。
func TestToolResultCompactor(t *testing.T) {
	c := newToolResultCompactor(1000, nil).(*toolResultCompactor)
	state := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.UserMessage("查一下")}}
	for i := 1; i <= 8; i++ {
		content := fmt.Sprintf(`{"evidence_ids":["E%d"],"status":"ok","summary":"第 %d 次","data":"%s"}`, i, i, strings.Repeat("x", 2000))
		state.Messages = append(state.Messages, schema.ToolMessage(content, fmt.Sprintf("call_%d", i)))
	}
	original := state.Messages[1].Content

	_, next, err := c.BeforeModelRewriteState(context.Background(), state, nil)
	if err != nil {
		t.Fatal(err)
	}
	if state.Messages[1].Content != original {
		t.Fatal("不应改动原来的消息（可能被别处引用）")
	}
	compacted := 0
	for i, m := range next.Messages[1:] {
		if strings.Contains(m.Content, compactedMarker) {
			compacted++
			if !strings.Contains(m.Content, fmt.Sprintf(`"E%d"`, i+1)) || !strings.Contains(m.Content, "第 ") {
				t.Fatalf("压缩后应保留证据编号和摘要，得到 %s", m.Content)
			}
		}
	}
	if compacted == 0 || compacted > 8-keepRecentToolResults {
		t.Fatalf("应压缩较早的工具结果、保留最近 %d 次，实际压缩 %d 次", keepRecentToolResults, compacted)
	}
	for _, m := range next.Messages[len(next.Messages)-keepRecentToolResults:] {
		if strings.Contains(m.Content, compactedMarker) {
			t.Fatal("最近几次工具结果应保留原文")
		}
	}

	// 没超预算：原样返回。
	small := &adk.ChatModelAgentState{Messages: []*schema.Message{schema.ToolMessage(`{"status":"ok"}`, "c")}}
	if _, out, _ := c.BeforeModelRewriteState(context.Background(), small, nil); out != small {
		t.Fatal("没超预算时不应改动")
	}
}

func TestEstimateTokens(t *testing.T) {
	if got := EstimateTokens("abcdefgh"); got != 2 {
		t.Fatalf("8 个英文字符约 2 个 token，得到 %d", got)
	}
	if got := EstimateTokens("磁盘满了"); got != 4 {
		t.Fatalf("4 个汉字按 4 个 token 算，得到 %d", got)
	}
}

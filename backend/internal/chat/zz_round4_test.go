package chat

import (
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 停下来时没查完的查询，来源里要写成“还没完成”，不能把原始的连接错误显示给人看。HTTP 客户端把取消的原因写进错误里，
// 所以原因的文字里要带着 context canceled（子 Agent 那两种原因在 agent 包的 zz_round4_test.go 里测）。
func TestRound4MarkCanceledKnowsReasons(t *testing.T) {
	for name, reason := range map[string]string{"没写原因": "context canceled", "有人点停止": agent.ErrStoppedByUser.Error()} {
		text := `Get "http://prom:9090/api/v1/query": ` + reason
		got := markCanceled([]evidence.Evidence{{Status: evidence.StatusError, Error: text}}, true)[0]
		if got.Error == text {
			t.Errorf("%s：没认出来，来源里照原样显示：%s", name, got.Error)
		}
	}
}

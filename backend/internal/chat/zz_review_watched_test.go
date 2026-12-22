package chat

// 独立安全审查写的测试（照“应该怎样”写）：
// 从头到尾没人看着的回答（任务、故障自动调查、开发助手，都走 AskWithLimits、上限是正数）一定拿不到 Watched，
// 子 Agent 一直按 6 步、5 条、两批；就算有人在网页上打开这个会话看，也不放开。

import (
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

func TestWatchedReviewUnattendedNeverWatched(t *testing.T) {
	// 任务（轮数 1～50、token 1000～50 万或者不限）、故障自动调查（配置里必须大于 0）、开发助手（不写时用默认值）给的上限
	for _, l := range []agent.Limits{
		{MaxIterations: 12, MaxTokens: 300000},
		{MaxIterations: 1, MaxTokens: 1000},
		{MaxIterations: 10},
		{Background: true}, // 任务的 token 上限可以留空：没人看着是单独标的，不靠上限推断
	} {
		if !l.AlwaysUnattended() {
			t.Fatalf("%+v 应算从头到尾没人看着", l)
		}
		// 有人正在网页上看这个回答
		lt := &liveTurn{subs: map[chan event.Event]bool{make(chan event.Event, 1): true}, lastWatched: time.Now()}
		if teamWatched(lt, l.AlwaysUnattended()) != nil {
			t.Fatalf("%+v：没人看着的回答不该有 Watched（有人打开页面看也不放开）", l)
		}
	}
}

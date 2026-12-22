package agentapi_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"simpleops-eval/internal/agentapi"
	"simpleops-eval/internal/testutil"
)

// 查了 4 批（第 2 批是同时发出的 2 个调用）。
func fourBatches(string, []uint) testutil.Reply {
	return testutil.Reply{
		Answer: "查完了。",
		Steps: []testutil.Step{
			{Tool: "list_resources"},
			{Tool: "query_prometheus", Batch: 2}, {Tool: "query_logs", Batch: 2},
			{Tool: "run_readonly_command"},
			{Tool: "query_prometheus"},
		},
		Tokens: [2]int{90000, 3000},
	}
}

func login(t *testing.T, fake *testutil.FakeSimpleOps) *agentapi.Client {
	t.Helper()
	c := agentapi.New(fake.Server.URL)
	if err := c.Login(context.Background(), "eval", "secret"); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAskCountsBatchesAndTokens(t *testing.T) {
	fake := testutil.NewFakeSimpleOps(fourBatches)
	defer fake.Server.Close()
	c := login(t, fake)
	conv, _ := c.CreateConversation(context.Background(), "default", "default", "t", 0)
	res, err := c.Ask(context.Background(), conv, "查一下", nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rounds != 4 || res.RoundsStopped || fake.Stopped != 0 {
		t.Fatalf("同时发出的两个调用算一批，应该是 4 批、不停止；得到 %d 批，停止=%v，停止请求 %d", res.Rounds, res.RoundsStopped, fake.Stopped)
	}
	if res.Tokens() != 93000 || res.Calls != 5 {
		t.Fatalf("token 和调用次数要从 done 事件里取：得到 %d token、%d 次", res.Tokens(), res.Calls)
	}
}

func TestAskStopsWhenOverMaxRounds(t *testing.T) {
	fake := testutil.NewFakeSimpleOps(fourBatches)
	defer fake.Server.Close()
	c := login(t, fake)
	c.MaxRounds = 3
	conv, _ := c.CreateConversation(context.Background(), "default", "default", "t", 0)
	res, err := c.Ask(context.Background(), conv, "查一下", nil, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !res.RoundsStopped || fake.Stopped != 1 {
		t.Fatalf("第 4 批开始时应该请求停止一次：停止=%v，停止请求 %d", res.RoundsStopped, fake.Stopped)
	}
}

func TestLoginReportsMustChangePassword(t *testing.T) {
	fake := testutil.NewFakeSimpleOps(nil)
	defer fake.Server.Close()
	fake.MustChange = true
	c := agentapi.New(fake.Server.URL)
	err := c.Login(context.Background(), "eval", "secret")
	if !errors.Is(err, agentapi.ErrMustChangePassword) {
		t.Fatalf("还在用初始密码时应该返回 ErrMustChangePassword，得到 %v", err)
	}
	// 令牌已经拿到，能用来改密码。
	if err := c.ChangePassword(context.Background(), "secret", "New-pass-2026"); err != nil {
		t.Fatal(err)
	}
	if err := c.Login(context.Background(), "eval", "New-pass-2026"); err != nil {
		t.Fatalf("改完密码应该能用新密码登录：%v", err)
	}
}

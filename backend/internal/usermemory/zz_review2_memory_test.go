package usermemory

// 交叉审查写的反例测试：按“应该这样才安全”写断言，跑红了就说明问题又回来了。

import (
	"context"
	"testing"
	"time"
)

// R7：明说“密码是/：……”的，后面跟什么都算凭据（只看“像不像口令”会漏掉：
// 纯字母、纯数字的弱口令，比如本项目的默认口令）；“密码：同 xxx”也要挡。
func TestReview2CheckCatchesWeakPasswordsAfterSeparator(t *testing.T) {
	for _, s := range []string{
		"130 的 root 密码是 SimpleOps",
		"root 密码是 88888888",
		"跳板机密码：同 Xk9pQ2vLm8",
	} {
		if _, err := Check(s); err == nil {
			t.Errorf("像凭据却通过了检查：%q", s)
		}
	}
}

// R8：Agent 白天把查到的系统事实记成候选，整理员原样 keep（不改写）也要核对出自他本人的话，不然系统事实照样变成有效记忆。
func TestReview2KeepNeedsUserWords(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	addUser(t, s.db, 1, "alice")
	addConversation(t, s.db, lab, "chat", now.Add(-time.Hour), "redis 现在怎么样？", "redis 正常，监听在 6380 端口。")
	cand := write(t, s, NewMemory{Content: "redis 监听在 6380 端口", Kind: KindContext, Author: AuthorAgent, Candidate: true})
	f := &fakeModel{replies: []string{ops(map[string]any{"op": "keep", "id": cand.ID})}}
	c, _ := newConsolidator(t, s, f)
	if _, err := c.Run(ctx, lab, TriggerManual, "alice"); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Get(ctx, "acme", cand.ID); m != nil && m.Status == StatusActive {
		t.Errorf("助手查到的系统事实经“原样留下候选”变成了有效记忆：%q", m.Content)
	}
}

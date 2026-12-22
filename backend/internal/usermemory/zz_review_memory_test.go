package usermemory

// 安全审查写的反例测试：按“应该这样才安全”写断言，跑红了就说明问题又回来了。

import (
	"context"
	"testing"
	"time"
)

// R4：常见的中文写法里的密码要挡住（没有“是”“：”这种分隔也算）。
func TestReviewCheckCatchesCommonSecretPhrasing(t *testing.T) {
	for _, s := range []string{
		"db01 的 root 密码 Xk9pQ2vLm8",
		"db01 的 root 密码同 Xk9pQ2vLm8",
		"连库用 mysql -uroot -pXk9pQ2vLm8",
		"redis 的 requirepass 是 Xk9pQ2vLm8",
	} {
		if _, err := Check(s); err == nil {
			t.Errorf("像凭据却通过了检查：%q", s)
		}
	}
}

// R5：人删掉的话（留了指纹），整理员不能借“留下候选时改写内容”或“合并”把同一句话再写回来。
func TestReviewConsolidatorCannotResurrectDeleted(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	addUser(t, s.db, 1, "alice")
	gone := write(t, s, NewMemory{Content: "他负责 db01 的值班", Kind: KindContext, Author: AuthorHuman})
	if _, err := s.Delete(ctx, "acme", 1, gone.ID); err != nil {
		t.Fatal(err)
	}
	// Agent 白天记了一条说法稍有不同的候选（指纹不同，所以没被挡）
	cand := write(t, s, NewMemory{Content: "他好像负责 db01 值班", Kind: KindContext, Author: AuthorAgent, Candidate: true})
	*now = now.Add(time.Hour)
	f := &fakeModel{replies: []string{ops(map[string]any{"op": "keep", "id": cand.ID, "content": "他负责 db01 的值班"})}}
	c, _ := newConsolidator(t, s, f)
	if _, err := c.Run(ctx, lab, TriggerManual, "alice"); err != nil {
		t.Fatal(err)
	}
	list, _ := s.List(ctx, Filter{Space: lab, Statuses: []string{StatusActive}})
	for _, m := range list {
		if fingerprint(m.Content) == fingerprint("他负责 db01 的值班") {
			t.Errorf("人删掉的话被整理员写回来了：#%d %q", m.ID, m.Content)
		}
	}
}

// R6：整理员“新增”的依据必须是他本人说的话。材料里只有助手答复里出现的系统事实（端口号），不应被记成他的记忆。
func TestReviewConsolidatorAddNeedsUserWords(t *testing.T) {
	ctx := context.Background()
	s, now := newService(t)
	addUser(t, s.db, 1, "alice")
	addConversation(t, s.db, lab, "chat", now.Add(-time.Hour),
		"redis 现在怎么样？",
		"redis 正常，监听在 6380 端口，内存用了 1.2G [E1]。")
	f := &fakeModel{replies: []string{ops(map[string]any{"op": "add", "kind": "context", "content": "redis 监听在 6380 端口", "sources": []string{"S1"}})}}
	c, _ := newConsolidator(t, s, f)
	if _, err := c.Run(ctx, lab, TriggerManual, "alice"); err != nil {
		t.Fatal(err)
	}
	list, _ := s.List(ctx, Filter{Space: lab})
	for _, m := range list {
		if m.Content == "redis 监听在 6380 端口" {
			t.Errorf("助手查到的系统事实被整理成了他的记忆：#%d %q 状态 %s", m.ID, m.Content, m.Status)
		}
	}
}

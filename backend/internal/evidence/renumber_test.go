package evidence

import (
	"reflect"
	"testing"
	"time"
)

// 答完整理来源：沿用了没引用的去掉，本轮自己查的排前面，引用了的沿用资料排后面，编号从 E1 起连续，正文跟着换。
func TestRenumberKeepsWhatThisTurnUsed(t *testing.T) {
	items := []Evidence{
		{ID: "E1", Kind: KindKnowledge, Reused: true, Status: StatusOK},  // 沿用、答复引用了
		{ID: "E2", Kind: KindPrometheus, Reused: true, Status: StatusOK}, // 沿用、没引用 → 去掉
		{ID: "E3", Kind: KindCommand, Status: StatusOK},                  // 本轮查的、引用了
		{ID: "E4", Kind: KindCommand, Status: StatusError},               // 本轮查的、没引用 → 留着（页面标“未引用”）
	}
	answer := "磁盘 91% [E3]，按手册要先扩容 [E1]，另见 [E9]。"
	out, ids := Renumber(items, answer)
	if len(out) != 3 || out[0].Kind != KindCommand || out[0].ID != "E1" || out[1].ID != "E2" || out[1].Status != StatusError ||
		out[2].Kind != KindKnowledge || out[2].ID != "E3" || !out[2].Reused {
		t.Fatalf("整理后的顺序或编号不对：%+v", out)
	}
	if want := map[string]string{"E3": "E1", "E4": "E2", "E1": "E3"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("对照不对：%v", ids)
	}
	if got := RewriteCitations(answer, ids); got != "磁盘 91% [E1]，按手册要先扩容 [E3]，另见 [E9]。" {
		t.Fatalf("正文编号换错了（不存在的 [E9] 要原样留着）：%q", got)
	}
	if got := RewriteIDs([]string{"E4", "E2", "E3"}, ids); !reflect.DeepEqual(got, []string{"E2", "E1"}) {
		t.Fatalf("步骤编号换错了：%v", got)
	}
	report := BuildReport(out, RewriteCitations(answer, ids))
	if report.Unknown || !reflect.DeepEqual(report.Cited, []string{"E1", "E3"}) || !reflect.DeepEqual(report.UnknownCitations, []string{"E9"}) {
		t.Fatalf("整理后生成的来源不对：%+v", report)
	}

	// 没有沿用资料时什么都不变
	plain := []Evidence{{ID: "E1", Kind: KindCommand}, {ID: "E2", Kind: KindPrometheus}}
	out, ids = Renumber(plain, "x [E2]")
	if !reflect.DeepEqual(out, plain) || ids["E1"] != "E1" || ids["E2"] != "E2" {
		t.Fatalf("没有沿用资料时不应该变：%+v %v", out, ids)
	}
}

// 答复以外的文字（子 Agent 的报告和消息、询问卡片）跟着来源换编号：合写的拆开再换；沿用了、答复没引用的那条已经不在来源里，
// 去掉编号，不能留着指到别的来源；本轮没有的编号、不是引用的写法都不动。
func TestRewriteNotes(t *testing.T) {
	items := []Evidence{
		{ID: "E1", Kind: KindKnowledge, Reused: true, Status: StatusOK},  // 沿用、答复引用了 → E3
		{ID: "E2", Kind: KindPrometheus, Reused: true, Status: StatusOK}, // 沿用、没引用 → 去掉
		{ID: "E3", Kind: KindCommand, Status: StatusOK},                  // 本轮查的 → E1
		{ID: "E4", Kind: KindCommand, Status: StatusOK},                  // 本轮查的 → E2
	}
	_, ids := Renumber(items, "磁盘 91% [E3][E4]，按手册要扩容 [E1]。")
	for text, want := range map[string]string{
		"磁盘 91% [E3,E4]，手册写了 [E1]。":         "磁盘 91% [E1][E2]，手册写了 [E3]。",
		"磁盘 91%（E3、E4）":                     "磁盘 91%[E1][E2]",
		"上周 85% [E2]，现在 91%[E3]":            "上周 85%，现在 91%[E1]",
		"[E1-E4] 都看过":                       "[E3][E1][E2] 都看过",
		"另见 [E9]，上次的在（上次的 E3），机型是 E4 [E30]": "另见 [E9]，上次的在（上次的 E3），机型是 E4 [E30]",
		`{"question":"磁盘 91% [E3]，先查哪个？"}`:  `{"question":"磁盘 91% [E1]，先查哪个？"}`,
		"没有编号": "没有编号",
	} {
		if got := RewriteNotes(text, items, ids); got != want {
			t.Errorf("%q 应换成 %q，得到 %q", text, want, got)
		}
	}
}

// 同一段资料一轮里只编一个号：两次检索命中同一段返回同一条；之前带过来的这次又查到了，改成本轮查到的。
func TestRecorderMergesSameSource(t *testing.T) {
	r := NewRecorder()
	now := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	old := now.Add(-time.Hour)
	chunk := func() *KnowledgeRef { return &KnowledgeRef{DocumentID: 8, VersionNo: 2, ChunkSeq: 3} }

	carried := r.Add(Evidence{Kind: KindKnowledge, Status: StatusOK, Reused: true, QueriedAt: old, Knowledge: chunk()})
	first := r.Add(Evidence{Kind: KindKnowledge, Status: StatusOK, Query: "swap", Knowledge: chunk()})
	again := r.Add(Evidence{Kind: KindKnowledge, Status: StatusOK, Query: "swappiness", Knowledge: chunk()})
	other := r.Add(Evidence{Kind: KindKnowledge, Status: StatusOK, Knowledge: &KnowledgeRef{DocumentID: 8, VersionNo: 2, ChunkSeq: 4}})
	cmd1 := r.Add(Evidence{Kind: KindCommand, Status: StatusOK, Query: "free -m"})
	cmd2 := r.Add(Evidence{Kind: KindCommand, Status: StatusOK, Query: "free -m"})

	if carried.ID != "E1" || first.ID != "E1" || again.ID != "E1" || other.ID != "E2" {
		t.Fatalf("同一段应该是同一个编号：%s %s %s %s", carried.ID, first.ID, again.ID, other.ID)
	}
	if first.Reused || !first.QueriedAt.Equal(now) {
		t.Fatalf("沿用的这次又查到了，应改成本轮查到的：%+v", first)
	}
	if cmd1.ID == cmd2.ID {
		t.Fatal("命令每次的结果可能不同，不合并")
	}
	if n := len(r.All()); n != 4 {
		t.Fatalf("应该只有 4 条证据，实际 %d", n)
	}
}

package evidence

import (
	"reflect"
	"testing"
)

// 模型合写、换括号写的编号统一成 [E1][E2]；和编号无关的括号、代码里的不动。
func TestNormalizeCitations(t *testing.T) {
	items := []Evidence{{ID: "E1"}, {ID: "E2"}, {ID: "E3"}, {ID: "E4"}}
	for in, want := range map[string]string{
		"磁盘 91% [E1]。":               "磁盘 91% [E1]。",
		"磁盘 91% [E1,E2]。":            "磁盘 91% [E1][E2]。",
		"磁盘 91% [E1、E2]。":            "磁盘 91% [E1][E2]。",
		"磁盘 91% [E1， E2 和 E4]。":      "磁盘 91% [E1][E2][E4]。",
		"磁盘 91% [E1, 2]。":            "磁盘 91% [E1][E2]。",
		"磁盘 91% [E2-E4]。":            "磁盘 91% [E2][E3][E4]。",
		"磁盘 91% [E2~4]。":             "磁盘 91% [E2][E3][E4]。",
		"磁盘 91% [E1 E3]。":            "磁盘 91% [E1][E3]。",
		"磁盘 91% [E1, E1]。":           "磁盘 91% [E1]。",
		"磁盘 91% [E1、M3]。":            "磁盘 91% [E1][M3]。",
		"磁盘 91%【E1】。":                "磁盘 91%[E1]。",
		"磁盘 91%（E1、E2）。":             "磁盘 91%[E1][E2]。",
		"磁盘 91% (E1)。":               "磁盘 91% [E1]。",
		"编了一个 [E1, E9]。":             "编了一个 [E1][E9]。", // 不存在的编号也拆开，后面会提示来源未知
		"范围写反 [E4-E1]，太大 [E1-E900]。": "范围写反 [E4][E1]，太大 [E1][E900]。",
		// 下面这些不是在标来源，原样留着
		"报错代码（E77）、【E88】":            "报错代码（E77）、【E88】",
		"型号 (E3-1230)":               "型号 (E3-1230)",
		"型号（E1-3）、（E2~4）":            "型号（E1-3）、（E2~4）", // 编号都有也不动：换错了找不回原文
		"接口 [E1/0/1]、(E1/2)、[E1|2]":  "接口 [E1/0/1]、(E1/2)、[E1|2]",
		"只对上一个（E1、E9）":               "只对上一个（E1、E9）",
		"都写全了（E1-E3）、[E1/E2]":        "都写全了[E1][E2][E3]、[E1][E2]",
		"省了字母（E1、2）":                 "省了字母[E1][E2]",
		"见 [E1 的说明]":                 "见 [E1 的说明]",
		"[E1 2]":                     "[E1 2]",
		"行内 `a[E1,E2]` 不动 [E1,E2]":   "行内 `a[E1,E2]` 不动 [E1][E2]",
		"```\n[E1,E2]\n```\n[E1,E2]": "```\n[E1,E2]\n```\n[E1][E2]",
		"一个反引号 ` 后面 [E1,E2]":         "一个反引号 ` 后面 [E1][E2]",
	} {
		if got := NormalizeCitations(in, items); got != want {
			t.Errorf("%q\n得到 %q\n应该 %q", in, got, want)
		}
	}
}

// 续问时编号会重排（沿用的资料没用上就去掉）：合写的编号也要跟着换，不然点开是别的来源。
func TestMergedCitationsFollowRenumber(t *testing.T) {
	items := []Evidence{
		{ID: "E1", Kind: KindKnowledge, Reused: true, Status: StatusOK},
		{ID: "E2", Kind: KindKnowledge, Reused: true, Status: StatusOK},
		{ID: "E3", Kind: KindCommand, Status: StatusOK},
		{ID: "E4", Kind: KindCommand, Status: StatusOK},
	}
	answer := NormalizeCitations("磁盘快满了 [E3,E4]，手册要求先扩容 【E2】。", items)
	kept, ids := Renumber(items, answer)
	answer = RewriteCitations(answer, ids)
	if answer != "磁盘快满了 [E1][E2]，手册要求先扩容 [E3]。" {
		t.Fatalf("编号没跟着换：%q", answer)
	}
	if report := BuildReport(kept, answer); !reflect.DeepEqual(report.Cited, []string{"E1", "E2", "E3"}) || len(report.UnknownCitations) > 0 {
		t.Fatalf("来源不对：%+v", report)
	}
}

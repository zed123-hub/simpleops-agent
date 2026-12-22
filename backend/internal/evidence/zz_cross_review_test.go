package evidence

// 独立交叉审查（rc.18 的 21 条修复）写的反例测试：修好之前失败。

import "testing"

// C1：交换机接口名、型号写在圆括号里，数字碰巧是本轮的编号时，被拆成来源编号，改掉了事实。
func TestCrossReviewC1InterfaceNames(t *testing.T) {
	var items []Evidence
	for _, id := range []string{"E1", "E2", "E3", "E4"} {
		items = append(items, Evidence{ID: id})
	}
	for _, text := range []string{
		"上联口（E1/0/1）丢包 3% [E2]。",
		"核心交换机的 (E1/0/24) 灯不亮 [E2]。",
		"接口 [E1/0/1] 的入流量正常 [E2]。",
		"链路（E1/1）带宽 2 Mbps [E2]。",
		"光模块（E3-14）收光弱 [E2]。",
	} {
		if got := NormalizeCitations(text, items); got != text {
			t.Errorf("不是引用，不该改：\n  原文 %s\n  改成 %s", text, got)
		}
	}
	// 一行里就闭合的 ``` 不该让后面整篇都不统一
	text := "```kubectl get po``` 看过了。\n\n副本正常 [E1, E2]。"
	want := "```kubectl get po``` 看过了。\n\n副本正常 [E1][E2]。"
	if got := NormalizeCitations(text, items); got != want {
		t.Errorf("同一行闭合的代码后面没有统一写法：%s", got)
	}
}

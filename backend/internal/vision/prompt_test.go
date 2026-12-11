package vision

import "testing"

// 本地视觉模型把思考过程写在正文里时，只留图片内容。
func TestNormalizeStripsThinking(t *testing.T) {
	cases := map[string]string{
		"<think>\n图里好像是一张表\n</think>\n\n| 主机 | CPU |": "| 主机 | CPU |",
		"先看看左上角</think>告警列表截图":                        "告警列表截图",
		"<think>没想完": "",
		"普通的识别结果":    "普通的识别结果",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Fatalf("Normalize(%q) = %q，应为 %q", in, got, want)
		}
	}
}

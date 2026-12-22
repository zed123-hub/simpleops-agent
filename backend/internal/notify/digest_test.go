package notify

import (
	"strings"
	"testing"
	"time"
)

// taskSummary 像 rc.14 飞书截图里那种任务结论：【异常】开头、“结论：”、表格、后面还有几个小节和 [E] 编号。
const taskSummary = `【异常】

**结论**：4 台主机过去 24 小时里，worker-1 内存最高到 92.4%（12-20 14:29）[E2]，超过 90% 的阈值；其余 3 台正常。

| 主机 | CPU 最高 | 内存最高 | 磁盘最高 |
|---|---|---|---|
| control-1 | 38.2% | 71.5% | 52.0% |
| worker-1 | 64.1% | 92.4% | 47.3% |

> 注意：worker-1 在 14:22 前关机，那段时间没有数据。

### 依据

- 内存：max_over_time 子查询 [E2]

| 时段 | 内存 |
|---|---|
| 14:00 | 88% |

### 建议

1. 看一下 worker-1 上内存占用最高的 Pod。`

// 群聊正文：去掉【异常】“结论：”[E2]，表格不发，第二个小标题起不发，引用的“>”去掉，最后说明完整结果在哪里看。
func TestDigestTaskSummary(t *testing.T) {
	d := digestBody(taskSummary)
	if !d.Cut || d.Tables != 2 {
		t.Errorf("两张表都没发、后面还有内容：%+v", d)
	}
	for _, bad := range []string{"【异常】", "结论", "[E2]", "|", ">", "依据", "建议"} {
		if strings.Contains(d.Text, bad) {
			t.Errorf("群聊正文里不该有 %q：%s", bad, d.Text)
		}
	}
	if !strings.HasPrefix(d.Text, "4 台主机过去 24 小时里") || !strings.Contains(d.Text, "注意：worker-1 在 14:22 前关机") {
		t.Errorf("结论那一段应原样保留：%s", d.Text)
	}

	m := Message{Body: taskSummary, Ref: "任务 #2 · 运行 #1"}
	if got := m.chatBody(); !strings.HasSuffix(got, "（完整结果和 2 张表格请在 SimpleOps 打开「任务 #2 · 运行 #1」查看）") {
		t.Errorf("没有链接时按 Ref 说明在哪里看：%s", got)
	}
	m.Link, m.LinkText = "http://soa.local/#/tasks/2/runs/1", "打开这次运行"
	if got := m.chatBody(); !strings.HasSuffix(got, "（完整结果和 2 张表格请点下面的“打开这次运行”查看）") {
		t.Errorf("有链接时指向按钮：%s", got)
	}
}

// 短结论原样发，不加“完整结果”的说明；开头不是“结论”的小标题留着（加粗）。
func TestDigestShort(t *testing.T) {
	m := Message{Body: "【正常】过去 24 小时没有变更。"}
	if got := m.chatBody(); got != "过去 24 小时没有变更。" {
		t.Errorf("短结论原样发：%q", got)
	}
	d := digestBody("## 原因\n磁盘被日志写满。\n\n## 处理\n清理了日志。")
	if d.Text != "**原因**\n\n磁盘被日志写满。" || !d.Cut {
		t.Errorf("第一个小节留小标题，第二个小节不发：%+v", d)
	}
	// 只有表格：正文只剩说明
	m = Message{Body: "| a | b |\n|---|---|\n| 1 | 2 |"}
	if got := m.chatBody(); got != "（完整结果和 1 张表格请在 SimpleOps 里查看）" {
		t.Errorf("只有表格时只发说明：%q", got)
	}
	// 以 | 开头但没有分隔行的不是表格
	if d := digestBody("| 这只是一行字"); d.Text != "| 这只是一行字" || d.Tables != 0 {
		t.Errorf("没有分隔行的不算表格：%+v", d)
	}
}

// 太长时按句子截断，截在代码块中间要补上结尾。
func TestDigestCut(t *testing.T) {
	d := digestBody(strings.Repeat("磁盘满了。", 300))
	if !d.Cut || !strings.HasSuffix(d.Text, "满了。……") || len([]rune(d.Text)) > chatDigestRunes+2 {
		t.Errorf("应按句子截断：%d 字 %q", len([]rune(d.Text)), d.Text[len(d.Text)-30:])
	}
	d = digestBody("```\n" + strings.Repeat("line\n", 300) + "```")
	if strings.Count(d.Text, "```")%2 != 0 {
		t.Errorf("截在代码块中间要补上结尾：%q", d.Text[len(d.Text)-20:])
	}
}

// CleanBody：去掉【正常】等判断（只看开头几行）、开头的“结论：”和 [E] 编号，表格留着。
func TestCleanBody(t *testing.T) {
	cases := map[string]string{
		"【异常】\n\n**结论**：磁盘 92% [E1]\n\n| a |\n|---|": "磁盘 92%\n\n| a |\n|---|",
		"**【无法判断】** 没有数据":                            "没有数据",
		"结论：一切正常":                                    "一切正常",
		"> 提示\n\n【正常】没有变更":                           "> 提示\n\n没有变更",
		"第一行\n第二行\n第三行\n【异常】第四行":                     "第一行\n第二行\n第三行\n【异常】第四行",
	}
	for in, want := range cases {
		if got := CleanBody(in); got != want {
			t.Errorf("CleanBody(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// SplitPartial：阶段性答复开头的引用提示换成一句短的。
func TestSplitPartial(t *testing.T) {
	note, rest := SplitPartial("> 本轮查询已达到token 上限（30000），下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。需要的话可以接着追问。\n\n【异常】内存偏高")
	if note != "到达 token 上限（30000），下面是阶段性结论" || rest != "【异常】内存偏高" {
		t.Errorf("SplitPartial = %q / %q", note, rest)
	}
	note, _ = SplitPartial("> 模型输出多次中断（结束原因 length），下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。\n\n正文")
	if note != "模型输出多次中断（结束原因 length），下面是阶段性结论" {
		t.Errorf("中断的提示：%q", note)
	}
	for _, in := range []string{"【正常】没事", "> 注意：只是引用\n\n正文"} {
		if note, rest := SplitPartial(in); note != "" || rest != in {
			t.Errorf("不是阶段性答复时原样返回：%q → %q / %q", in, note, rest)
		}
	}
}

// 邮件 HTML：表格画成表格（带内联样式），原始 HTML 不原样输出。
func TestMarkdownToHTML(t *testing.T) {
	out := MarkdownToHTML("| 主机 | 内存 |\n|---|---|\n| vm-01 | 92% |\n\n<script>alert(1)</script>")
	for _, want := range []string{`<table cellpadding="5"`, `<th style="border:1px solid #e3dfd3`, `<td style="border:1px solid #e3dfd3">vm-01</td>`} {
		if !strings.Contains(out, want) {
			t.Errorf("邮件 HTML 里应有 %s：%s", want, out)
		}
	}
	if strings.Contains(out, "<script>") {
		t.Errorf("原始 HTML 不能原样输出：%s", out)
	}
}

// 有概要（Meta）时，各家群聊只显示概要、不显示说明和字段；通用 Webhook 照旧带说明和字段。
func TestMetaReplacesFields(t *testing.T) {
	m := sample()
	m.Meta = "演示项目 / 开发 · 告警 PortDown（严重）\n到达 token 上限，下面是阶段性结论"
	payloads := map[string]any{
		"飞书":          feishuPayload(m, "", time.Unix(0, 0)),
		"企业微信":        wecomPayload(m),
		"钉钉":          dingtalkPayload(m),
		"Slack":       slackPayload(m),
		"Teams":       teamsPayload(m),
		"Google Chat": googleChatPayload(m),
	}
	for name, p := range payloads {
		js := toJSON(t, p)
		if !strings.Contains(js, "告警 PortDown（严重）") || !strings.Contains(js, "到达 token 上限，下面是阶段性结论") {
			t.Errorf("%s 应显示概要：%s", name, js)
		}
		if strings.Contains(js, m.Intro) || strings.Contains(js, "#7 storefront 端口不通") {
			t.Errorf("%s 有概要时不显示说明和字段：%s", name, js)
		}
	}
	g := toJSON(t, genericPayload(m, time.Unix(0, 0)))
	if !strings.Contains(g, m.Intro) || !strings.Contains(g, "#7 storefront 端口不通") {
		t.Errorf("通用 Webhook 照旧带说明和字段：%s", g)
	}
}

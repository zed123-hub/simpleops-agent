package notify

import (
	"context"
	"strings"
	"testing"
)

const site = "http://agent.local:18800/#/incidents/7"

// 正文里的地址：只留 SimpleOps 自己的页面，其他换成“（链接已隐藏）”，Markdown 链接留文字。
func TestStripLinks(t *testing.T) {
	cases := []struct{ in, want string }{
		{"见 [Grafana 看板](http://10.0.0.5:3000/d/abc?from=now-1h)。", "见 Grafana 看板（链接已隐藏）。"},
		{"打开 http://10.0.0.5:9090/graph?g0.expr=up 看", "打开 （链接已隐藏） 看"},
		{"地址 https://grafana.internal/d/x，请核对。", "地址 （链接已隐藏），请核对。"},
		{"see http://prom.local:9090/graph.", "see （链接已隐藏）."},
		{"（http://10.0.0.5/a）", "（（链接已隐藏））"},
		{"<https://mcp.internal/sse>", "（链接已隐藏）"},
		{"<https://grafana.internal/d/1|看板>", "看板（链接已隐藏）"},
		{"![截图](https://img.internal/a.png)", "截图（链接已隐藏）"},
		{"[http://10.0.0.5/x](http://10.0.0.5/x)", "（链接已隐藏）"},
		{"ssh://root@10.0.0.5:22 和 grpc://10.0.0.6:9000", "（链接已隐藏） 和 （链接已隐藏）"},
		{"[//cdn.internal/x](//cdn.internal/x)", "（链接已隐藏）"},
		// SimpleOps 自己的页面留着；借前缀冒充的不算
		{"[故障 #3](http://agent.local:18800/#/incidents/3)", "[故障 #3](http://agent.local:18800/#/incidents/3)"},
		{"http://agent.local:18800/#/tasks/1/runs/2", "http://agent.local:18800/#/tasks/1/runs/2"},
		{"http://agent.local:18800.evil.net/x", "（链接已隐藏）"},
		{"http://agent.local:1880/x", "（链接已隐藏）"},
		// IP 隐藏、端口和主机名留着；时间、版本号、MAC 不算 IP；相对链接不动
		{"vm-01（192.0.2.10:9100）磁盘 92%", "vm-01（（IP 已隐藏）:9100）磁盘 92%"},
		{"web01.example.com:30080/healthz 不通", "web01.example.com:30080/healthz 不通"},
		{"对象 10.0.0.5 和 fe80::1、[2001:db8::8a2e:370:7334]:443", "对象 （IP 已隐藏） 和 （IP 已隐藏）、[（IP 已隐藏）]:443"},
		{"2001:0db8:0000:0000:0000:ff00:0042:8329 不通", "（IP 已隐藏） 不通"},
		{"开始时间 2026-12-10 16:20:48 JST，v0.9.2，比例 1:2:3", "开始时间 2026-12-10 16:20:48 JST，v0.9.2，比例 1:2:3"},
		{"网卡 aa:bb:cc:dd:ee:ff", "网卡 aa:bb:cc:dd:ee:ff"},
		{"ip-10-0-0-5.ec2.internal 重启", "ip-10-0-0-5.ec2.internal 重启"},
		{"[手册](resources.md#告警)", "[手册](resources.md#告警)"},
	}
	for _, c := range cases {
		if got := StripLinks(c.in, site); got != c.want {
			t.Errorf("StripLinks(%q)\n得到 %q\n应为 %q", c.in, got, c.want)
		}
	}
	// SimpleOps 自己的地址是 IP 时，链接里的 IP 不动（链接要能打开），正文里的同一个 IP 照样隐藏
	ipSite := "http://192.0.2.10:18800/#/incidents/7"
	if got := StripLinks("打开 http://192.0.2.10:18800/#/incidents/3 ，主机 192.0.2.10", ipSite); got != "打开 http://192.0.2.10:18800/#/incidents/3 ，主机 （IP 已隐藏）" {
		t.Errorf("SimpleOps 链接里的 IP 应保留：%q", got)
	}
	// 没配置 public_url（没有 SimpleOps 链接）时全部隐藏
	if got := StripLinks("http://agent.local:18800/#/incidents/3", ""); got != LinkHidden {
		t.Errorf("没有 SimpleOps 地址时应全部隐藏：%q", got)
	}
}

// 发送前整条消息过一遍：字段、正文、邮件纯文本和 HTML、Webhook 结构化内容都处理，原消息不改。
func TestMessageWithoutLinks(t *testing.T) {
	m := sample()
	m.Fields = append(m.Fields, Field{"告警说明", "详见 http://10.0.0.5:3000/d/x"}, Field{"对象", "10.0.0.7:9100"})
	m.Email = &Mail{
		Subject: m.Title,
		Text:    "结论见 http://grafana.internal/d/1\n故障页面：" + m.Link,
		HTML: `<p><a href="` + m.Link + `">打开故障页面</a></p><p><a href="http://grafana.internal/d/1" style="x">看板</a>` +
			`<img src="https://img.internal/a.png" alt="a"> 原文 https://prom.internal/graph</p>`,
	}
	m.Data = map[string]any{"id": 7, "summary": "见 https://grafana.internal/d/1", "link": m.Link,
		"alerts": []map[string]any{{"title": "探测 http://10.0.0.5:30080/healthz 失败"}}}

	out := m.withoutLinks()
	all := toJSON(t, out.Data) + out.Body + out.Email.Text + out.Email.HTML
	for _, f := range out.Fields {
		all += f.Value
	}
	for _, leak := range []string{"grafana", "10.0.0.5", "10.0.0.7", "img.internal", "prom.internal"} {
		if strings.Contains(all, leak) {
			t.Errorf("发送前应去掉 %q：%s", leak, all)
		}
	}
	if out.Link != m.Link || !strings.Contains(out.Email.HTML, `<a href="`+m.Link+`">打开故障页面</a>`) ||
		!strings.Contains(out.Email.HTML, "看板（链接已隐藏）") || out.Data["link"] != m.Link {
		t.Errorf("SimpleOps 页面链接要留下，外部链接留文字：%+v\n%s", out.Data, out.Email.HTML)
	}
	if out.Fields[4].Value != "（IP 已隐藏）:9100" {
		t.Errorf("对象里的 IP 应隐藏、端口留着：%q", out.Fields[4].Value)
	}
	if !strings.Contains(out.Body, "见 Grafana（链接已隐藏）。") {
		t.Errorf("正文：%q", out.Body)
	}
	// 原消息不变（同一条消息会并发发给多个渠道）
	if !strings.Contains(m.Body, "grafana.local") || !strings.Contains(m.Data["summary"].(string), "grafana") ||
		!strings.Contains(m.Email.HTML, "grafana") || !strings.Contains(m.Fields[3].Value, "10.0.0.5") {
		t.Error("withoutLinks 不应改原来的消息")
	}
	// 自身地址解析不出主机时不发 Link
	if bad := (Message{Link: "#/incidents/7"}).withoutLinks(); bad.Link != "" {
		t.Errorf("相对地址不应当作 SimpleOps 链接发出：%q", bad.Link)
	}
}

// 真正发出去的内容（群机器人、邮件、通用 Webhook）里都没有外部地址。
func TestDispatchHidesLinks(t *testing.T) {
	rec := &recorder{reply: `{"code":0,"msg":"success"}`}
	s, mails := newTestService(t, rec)
	ctx := context.Background()
	feishu, _ := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL}}, "admin")
	hook, _ := s.CreateChannel(ctx, ChannelInput{Name: "工单", Kind: KindWebhook, Secret: ChannelSecret{URL: "https://hooks.example.com/simpleops"}}, "admin")
	email, _ := s.CreateChannel(ctx, ChannelInput{Name: "邮箱", Kind: KindEmail,
		Settings: ChannelSettings{SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPUsername: "bot@example.com"},
		Secret:   ChannelSecret{Password: "pw"}}, "admin")
	if _, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{
		{ChannelID: feishu.ID, Events: []string{EventInvestigated}},
		{ChannelID: hook.ID, Events: []string{EventInvestigated}},
		{ChannelID: email.ID, Events: []string{EventInvestigated}, Recipients: []string{"a@example.com"}},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	m := sample()
	m.Data["summary"] = m.Body
	got := s.Dispatch(ctx, "demo", "dev", m)
	if len(got) != 3 {
		t.Fatalf("应发 3 个渠道：%+v", got)
	}
	sent := strings.Join(rec.bodies, "\n")
	for _, mc := range *mails {
		sent += mc.m.Subject + mc.m.Text + mc.m.HTML
	}
	if strings.Contains(sent, "grafana.local") || !strings.Contains(sent, LinkHidden) || !strings.Contains(sent, "agent.local/#/incidents/7") {
		t.Errorf("发出的内容里不应有外部地址，SimpleOps 链接要在：%s", sent)
	}
}

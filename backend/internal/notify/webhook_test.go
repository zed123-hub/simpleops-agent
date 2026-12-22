package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// sample 是测试用的一条“调查完成”通知。
func sample() Message {
	return Message{
		Event: EventInvestigated, Title: "[SimpleOps 故障 #7][严重] storefront 端口不通（演示项目 / 开发）", Level: LevelCritical,
		Intro:     "SimpleOps 收到告警并做了自动调查。",
		Fields:    []Field{{"故障", "#7 storefront 端口不通"}, {"对象", "vm-01"}, {"空的不显示", ""}},
		BodyTitle: "调查结论", Body: "## 结论\n副本数为 **0**，见 [Grafana](https://grafana.local/d/1)。",
		Link: "http://agent.local/#/incidents/7", Footer: "确认原因后请点“解决”。",
		Data: map[string]any{"id": 7},
	}
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// 飞书：卡片、按级别上色、按钮；签名 = Base64(HMAC-SHA256(key = 时间戳 + "\n" + 密钥, 空内容))。
func TestFeishuPayload(t *testing.T) {
	now := time.Unix(1700000000, 0)
	p := feishuPayload(sample(), "SEC123", now)
	js := toJSON(t, p)
	for _, want := range []string{`"msg_type":"interactive"`, `"template":"red"`, `"tag":"button"`, `"url":"http://agent.local/#/incidents/7"`, `**调查结论**\n副本数为`} {
		if !strings.Contains(js, want) {
			t.Errorf("飞书卡片里应有 %s：%s", want, js)
		}
	}
	if strings.Contains(js, "空的不显示") || strings.Contains(js, "## 结论") || strings.Contains(js, "**结论**") {
		t.Errorf("空字段不显示、正文开头的“结论”小标题不重复：%s", js)
	}
	mac := hmac.New(sha256.New, []byte("1700000000\nSEC123"))
	if p["timestamp"] != "1700000000" || p["sign"] != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Errorf("飞书签名不对：%v %v", p["timestamp"], p["sign"])
	}
	if _, ok := feishuPayload(sample(), "", now)["sign"]; ok {
		t.Error("没有密钥时不带签名")
	}
}

// 钉钉加签：地址后面加毫秒时间戳和 URL 编码的签名。
func TestDingTalkSignedURL(t *testing.T) {
	now := time.UnixMilli(1700000000123)
	got, err := signedURL("https://oapi.dingtalk.com/robot/send?access_token=abc", "SECxyz", now)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	mac := hmac.New(sha256.New, []byte("SECxyz"))
	mac.Write([]byte("1700000000123\nSECxyz"))
	if u.Query().Get("access_token") != "abc" || u.Query().Get("timestamp") != "1700000000123" ||
		u.Query().Get("sign") != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Errorf("钉钉签名地址不对：%s", got)
	}
	js := toJSON(t, dingtalkPayload(sample()))
	if !strings.Contains(js, `"msgtype":"markdown"`) || !strings.Contains(js, `"title":"[SimpleOps 故障 #7]`) {
		t.Errorf("钉钉消息不对：%s", js)
	}
}

// 企业微信：正文只发结论一段（按句子截断）；整条再按字节限长，截断不切坏汉字。
func TestWeComPayloadCut(t *testing.T) {
	m := sample()
	m.Body = strings.Repeat("磁盘满了。", 2000)
	content := wecomPayload(m)["markdown"].(map[string]any)["content"].(string)
	if len(content) > wecomMaxBytes || !utf8.ValidString(content) || !strings.Contains(content, "满了。……") ||
		!strings.Contains(content, "完整结果请点下面的“打开故障页面”查看") {
		t.Errorf("企业微信正文应按句子截断并说明完整结果在哪里看：%d 字节 %s", len(content), content)
	}
	if !strings.Contains(content, `<font color="warning">[SimpleOps 故障 #7]`) {
		t.Errorf("标题应上色：%.120s", content)
	}
	// 页脚之类不截的部分太长时，整条照样截到 4000 字节以内
	m.Footer = strings.Repeat("页脚很长。", 600)
	content = wecomPayload(m)["markdown"].(map[string]any)["content"].(string)
	if len(content) > wecomMaxBytes || !utf8.ValidString(content) || !strings.Contains(content, "完整内容请打开 SimpleOps 页面") {
		t.Errorf("企业微信内容应截到 %d 字节以内且是完整 UTF-8：%d 字节", wecomMaxBytes, len(content))
	}
}

// Slack / Google Chat：*加粗*、<地址|文字>。
func TestSlackAndGoogleChat(t *testing.T) {
	js := toJSON(t, slackPayload(sample()))
	for _, want := range []string{`"type":"header"`, `*调查结论*`, "\\u003chttps://grafana.local/d/1|Grafana\\u003e", `"type":"button"`} {
		if !strings.Contains(js, want) {
			t.Errorf("Slack 消息里应有 %s：%s", want, js)
		}
	}
	text := googleChatPayload(sample())["text"].(string)
	if !strings.Contains(text, "*[SimpleOps 故障 #7]") || !strings.Contains(text, "<http://agent.local/#/incidents/7|打开故障页面>") {
		t.Errorf("Google Chat 消息不对：%s", text)
	}
}

// Teams：工作流要的 message + 自适应卡片附件。
func TestTeamsPayload(t *testing.T) {
	js := toJSON(t, teamsPayload(sample()))
	for _, want := range []string{`"type":"message"`, `"contentType":"application/vnd.microsoft.card.adaptive"`, `"type":"AdaptiveCard"`,
		`"type":"FactSet"`, `"type":"Action.OpenUrl"`, `"color":"Attention"`} {
		if !strings.Contains(js, want) {
			t.Errorf("Teams 卡片里应有 %s：%s", want, js)
		}
	}
}

// 通用 Webhook：结构化 JSON，正文不截断。
func TestGenericPayload(t *testing.T) {
	m := sample()
	m.Body = strings.Repeat("长", 5000)
	p := genericPayload(m, time.Unix(0, 0))
	if p["event"] != EventInvestigated || p["event_name"] != "调查完成" || p["body"] != m.Body || p["source"] != "simpleops" {
		t.Errorf("通用 Webhook 内容不对：%v", p)
	}
}

// 地址要像这种渠道的；提示里看不出完整地址。
func TestCheckURLAndHint(t *testing.T) {
	cases := []struct {
		kind, url string
		ok        bool
	}{
		{KindFeishu, "https://open.feishu.cn/open-apis/bot/v2/hook/abc", true},
		{KindFeishu, "https://open.larksuite.com/open-apis/bot/v2/hook/abc", true},
		{KindFeishu, "https://oapi.dingtalk.com/robot/send?access_token=x", false},
		{KindFeishu, "http://open.feishu.cn/open-apis/bot/v2/hook/abc", false},
		{KindWeCom, "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=k", true},
		{KindDingTalk, "https://oapi.dingtalk.com/robot/send?access_token=x", true},
		{KindSlack, "https://hooks.slack.com/services/T/B/x", true},
		{KindSlack, "https://evil.example.com/hooks.slack.com", false},
		{KindTeams, "https://prod-01.westus.logic.azure.com:443/workflows/abc/triggers/manual/paths/invoke?sig=x", true},
		{KindTeams, "https://default1234.environment.api.powerplatform.com/powerautomate/automations/direct/workflows/abc", true},
		{KindTeams, "https://outlook.office.com/webhook/abc", false},
		{KindGoogleChat, "https://chat.googleapis.com/v1/spaces/AAA/messages?key=k&token=t", true},
		{KindWebhook, "http://10.0.0.5:8080/hook", true},
		{KindWebhook, "ftp://x/y", false},
	}
	for _, c := range cases {
		info, _ := kindInfo(c.kind)
		if err := checkURL(info, c.url); (err == nil) != c.ok {
			t.Errorf("%s %s：期望通过=%v，得到 %v", c.kind, c.url, c.ok, err)
		}
	}
	hint := secretHint(KindFeishu, ChannelSecret{URL: "https://open.feishu.cn/open-apis/bot/v2/hook/0123456789abcdef", SignSecret: "s"})
	if hint != "https://open.feishu.cn/…cdef（带签名密钥）" {
		t.Errorf("提示不对：%s", hint)
	}
}

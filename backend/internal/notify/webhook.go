package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 群机器人和 Webhook 的发送。每种渠道一个 payload 函数，把 Message 排成对方要的 JSON；
// 发送、签名、看返回结果在 postWebhook 里统一处理。各家格式见 docs/design/22 第 3 节。
//
// 地址里带着令牌，所以出错时绝不把地址写进错误信息（Go 的 url.Error 默认会带上地址，这里专门去掉）。

// 群里只发结论那一段（m.chatBody，见 digest.go），完整结果在邮件和 SimpleOps 页面。
// 下面是各家的硬上限：企业微信按字节限 4096，Slack 一个 section 最多 3000 字。
const (
	wecomMaxBytes  = 4000
	slackTextRunes = 2900
)

// metaLines 是概要（Message.Meta）的各行。
func (m Message) metaLines() []string {
	var lines []string
	for _, l := range strings.Split(m.Meta, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

// webhookPayload 按渠道种类生成要 POST 的 JSON。now 用于签名的时间戳。
func webhookPayload(kind string, m Message, secret ChannelSecret, now time.Time) (any, error) {
	switch kind {
	case KindFeishu:
		return feishuPayload(m, secret.SignSecret, now), nil
	case KindWeCom:
		return wecomPayload(m), nil
	case KindDingTalk:
		return dingtalkPayload(m), nil
	case KindSlack:
		return slackPayload(m), nil
	case KindTeams:
		return teamsPayload(m), nil
	case KindGoogleChat:
		return googleChatPayload(m), nil
	case KindWebhook:
		return genericPayload(m, now), nil
	}
	return nil, fmt.Errorf("不认识的渠道种类 %q", kind)
}

// feishuColors 是飞书卡片标题栏的颜色。
var feishuColors = map[string]string{LevelCritical: "red", LevelWarning: "orange", LevelInfo: "blue", LevelResolved: "green"}

// feishuPayload 飞书群机器人：消息卡片（标题栏按级别上色，概要灰色小字或字段两列，正文 Markdown，底部按钮打开故障页面）。
// 开了“签名校验”时，timestamp + "\n" + 密钥 作为 HMAC-SHA256 的密钥、对空内容签名，Base64 后放在 sign 字段。
func feishuPayload(m Message, signSecret string, now time.Time) map[string]any {
	elements := []map[string]any{}
	if m.Meta != "" {
		// 概要用灰色小字（note）。note 里的多个元素会排在同一行，所以多行概要放进一个元素、用换行分开
		elements = append(elements, map[string]any{"tag": "note", "elements": []map[string]any{
			{"tag": "plain_text", "content": strings.Join(m.metaLines(), "\n")}}})
	} else {
		if m.Intro != "" {
			elements = append(elements, map[string]any{"tag": "div", "text": map[string]any{"tag": "lark_md", "content": m.Intro}})
		}
		var fields []map[string]any
		for _, f := range m.Fields {
			if f.Value != "" {
				fields = append(fields, map[string]any{"is_short": true,
					"text": map[string]any{"tag": "lark_md", "content": "**" + f.Name + "**\n" + f.Value}})
			}
		}
		if len(fields) > 0 {
			elements = append(elements, map[string]any{"tag": "div", "fields": fields})
		}
	}
	if m.Body != "" {
		content := simpleMarkdown(m.chatBody())
		if m.BodyTitle != "" {
			content = "**" + m.BodyTitle + "**\n" + content
		}
		elements = append(elements, map[string]any{"tag": "hr"}, map[string]any{"tag": "markdown", "content": content})
	}
	if m.Link != "" {
		elements = append(elements, map[string]any{"tag": "action", "actions": []map[string]any{{
			"tag": "button", "type": "primary", "url": m.Link,
			"text": map[string]any{"tag": "plain_text", "content": m.linkText()},
		}}})
	}
	if m.Footer != "" {
		elements = append(elements, map[string]any{"tag": "note", "elements": []map[string]any{{"tag": "plain_text", "content": m.Footer}}})
	}
	body := map[string]any{
		"msg_type": "interactive",
		"card": map[string]any{
			"config":   map[string]any{"wide_screen_mode": true},
			"header":   map[string]any{"title": map[string]any{"tag": "plain_text", "content": m.Title}, "template": feishuColors[m.Level]},
			"elements": elements,
		},
	}
	if signSecret != "" {
		ts := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(ts+"\n"+signSecret))
		body["timestamp"] = ts
		body["sign"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	return body
}

// wecomColors 是企业微信 Markdown 里标题行的颜色（只有 info 绿、comment 灰、warning 橙红三种）。
var wecomColors = map[string]string{LevelCritical: "warning", LevelWarning: "warning", LevelInfo: "comment", LevelResolved: "info"}

// wecomPayload 企业微信群机器人：markdown 消息（最长 4096 字节）。
func wecomPayload(m Message) map[string]any {
	var b strings.Builder
	fmt.Fprintf(&b, "### <font color=\"%s\">%s</font>\n", wecomColors[m.Level], m.Title)
	if m.Meta != "" {
		for _, l := range m.metaLines() {
			fmt.Fprintf(&b, "> <font color=\"comment\">%s</font>\n", l)
		}
	} else {
		if m.Intro != "" {
			b.WriteString("> " + m.Intro + "\n")
		}
		for _, f := range m.Fields {
			if f.Value != "" {
				fmt.Fprintf(&b, "> %s：<font color=\"comment\">%s</font>\n", f.Name, f.Value)
			}
		}
	}
	if m.Link != "" {
		fmt.Fprintf(&b, "\n[%s](%s)\n", m.linkText(), m.Link)
	}
	if m.Body != "" {
		b.WriteString("\n")
		if m.BodyTitle != "" {
			b.WriteString("**" + m.BodyTitle + "**\n")
		}
		b.WriteString(m.chatBody() + "\n")
	}
	if m.Footer != "" {
		fmt.Fprintf(&b, "\n<font color=\"comment\">%s</font>", m.Footer)
	}
	return map[string]any{"msgtype": "markdown", "markdown": map[string]any{"content": cutBytes(b.String(), wecomMaxBytes)}}
}

// dingtalkPayload 钉钉群机器人：markdown 消息。title 是通知栏里显示的那行。签名放在地址上（见 signedURL）。
func dingtalkPayload(m Message) map[string]any {
	var b strings.Builder
	b.WriteString("#### " + m.Title + "\n\n")
	if m.Meta != "" {
		b.WriteString("> " + strings.Join(m.metaLines(), "\n>\n> ") + "\n\n")
	} else {
		if m.Intro != "" {
			b.WriteString(m.Intro + "\n\n")
		}
		for _, f := range m.Fields {
			if f.Value != "" {
				fmt.Fprintf(&b, "- **%s**：%s\n", f.Name, f.Value)
			}
		}
	}
	if m.Body != "" {
		b.WriteString("\n")
		if m.BodyTitle != "" {
			b.WriteString("**" + m.BodyTitle + "**\n\n")
		}
		b.WriteString(simpleMarkdown(m.chatBody()) + "\n")
	}
	if m.Link != "" {
		fmt.Fprintf(&b, "\n[%s](%s)\n", m.linkText(), m.Link)
	}
	if m.Footer != "" {
		b.WriteString("\n> " + m.Footer + "\n")
	}
	return map[string]any{"msgtype": "markdown", "markdown": map[string]any{"title": m.Title, "text": b.String()}}
}

// slackPayload Slack Incoming Webhook：Block Kit（标题、字段、正文、按钮），text 是通知预览里的文字。
func slackPayload(m Message) map[string]any {
	blocks := []map[string]any{{"type": "header", "text": map[string]any{"type": "plain_text", "text": cutPlain(m.Title, 150)}}}
	if m.Meta != "" {
		blocks = append(blocks, map[string]any{"type": "context", "elements": []map[string]any{
			{"type": "mrkdwn", "text": cutPlain(strings.Join(m.metaLines(), "\n"), slackTextRunes)}}})
	} else {
		if m.Intro != "" {
			blocks = append(blocks, map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": m.Intro}})
		}
		var fields []map[string]any
		for _, f := range m.Fields {
			if f.Value != "" && len(fields) < 10 { // 一个 section 最多 10 个字段
				fields = append(fields, map[string]any{"type": "mrkdwn", "text": "*" + f.Name + "*\n" + cutPlain(f.Value, 1900)})
			}
		}
		if len(fields) > 0 {
			blocks = append(blocks, map[string]any{"type": "section", "fields": fields})
		}
	}
	if m.Body != "" {
		text := slackMarkdown(m.chatBody())
		if m.BodyTitle != "" {
			text = "*" + m.BodyTitle + "*\n" + text
		}
		blocks = append(blocks, map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": cutPlain(text, slackTextRunes)}})
	}
	if m.Link != "" {
		blocks = append(blocks, map[string]any{"type": "actions", "elements": []map[string]any{{
			"type": "button", "url": m.Link, "text": map[string]any{"type": "plain_text", "text": m.linkText()},
		}}})
	}
	if m.Footer != "" {
		blocks = append(blocks, map[string]any{"type": "context", "elements": []map[string]any{{"type": "mrkdwn", "text": m.Footer}}})
	}
	return map[string]any{"text": m.Title, "blocks": blocks}
}

// teamsColors 是 Teams 自适应卡片标题的颜色。
var teamsColors = map[string]string{LevelCritical: "Attention", LevelWarning: "Warning", LevelInfo: "Accent", LevelResolved: "Good"}

// teamsPayload Teams 工作流（Workflows 的“收到 Teams Webhook 请求时”）：自适应卡片（Adaptive Card 1.4），整体不超过 28KB。
func teamsPayload(m Message) map[string]any {
	body := []map[string]any{{"type": "TextBlock", "text": m.Title, "weight": "Bolder", "size": "Medium", "wrap": true, "color": teamsColors[m.Level]}}
	if m.Meta != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": strings.Join(m.metaLines(), "\n\n"), "wrap": true, "isSubtle": true, "size": "Small", "spacing": "None"})
	} else {
		if m.Intro != "" {
			body = append(body, map[string]any{"type": "TextBlock", "text": m.Intro, "wrap": true, "isSubtle": true})
		}
		var facts []map[string]any
		for _, f := range m.Fields {
			if f.Value != "" {
				facts = append(facts, map[string]any{"title": f.Name, "value": f.Value})
			}
		}
		if len(facts) > 0 {
			body = append(body, map[string]any{"type": "FactSet", "facts": facts})
		}
	}
	if m.Body != "" {
		if m.BodyTitle != "" {
			body = append(body, map[string]any{"type": "TextBlock", "text": m.BodyTitle, "weight": "Bolder", "wrap": true, "spacing": "Medium"})
		}
		body = append(body, map[string]any{"type": "TextBlock", "text": simpleMarkdown(m.chatBody()), "wrap": true})
	}
	if m.Footer != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": m.Footer, "wrap": true, "isSubtle": true, "size": "Small"})
	}
	card := map[string]any{
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.4",
		"body": body, "msteams": map[string]any{"width": "Full"},
	}
	if m.Link != "" {
		card["actions"] = []map[string]any{{"type": "Action.OpenUrl", "title": m.linkText(), "url": m.Link}}
	}
	return map[string]any{"type": "message", "attachments": []map[string]any{{
		"contentType": "application/vnd.microsoft.card.adaptive", "content": card,
	}}}
}

// googleChatPayload Google Chat Webhook：文字消息（*加粗*、<地址|文字>）。
func googleChatPayload(m Message) map[string]any {
	var b strings.Builder
	b.WriteString("*" + m.Title + "*\n")
	if m.Meta != "" {
		for _, l := range m.metaLines() {
			b.WriteString("_" + l + "_\n")
		}
	} else {
		if m.Intro != "" {
			b.WriteString(m.Intro + "\n")
		}
		for _, f := range m.Fields {
			if f.Value != "" {
				fmt.Fprintf(&b, "%s：%s\n", f.Name, f.Value)
			}
		}
	}
	if m.Body != "" {
		b.WriteString("\n")
		if m.BodyTitle != "" {
			b.WriteString("*" + m.BodyTitle + "*\n")
		}
		b.WriteString(slackMarkdown(m.chatBody()) + "\n")
	}
	if m.Link != "" {
		fmt.Fprintf(&b, "\n<%s|%s>\n", m.Link, m.linkText())
	}
	if m.Footer != "" {
		b.WriteString("\n_" + m.Footer + "_")
	}
	return map[string]any{"text": b.String()}
}

// genericPayload 通用 Webhook：结构化 JSON，正文不截断，故障的详细字段放在 incident 里。
func genericPayload(m Message, now time.Time) map[string]any {
	name := m.Event
	for _, e := range Events {
		if e.ID == m.Event {
			name = e.Name
		}
	}
	if m.Event == EventTest {
		name = "测试消息"
	}
	fields := m.Fields
	if fields == nil {
		fields = []Field{}
	}
	payload := map[string]any{
		"source": "simpleops", "event": m.Event, "event_name": name, "test": m.Event == EventTest,
		"title": m.Title, "level": m.Level, "intro": m.Intro, "fields": fields,
		"body_title": m.BodyTitle, "body": m.Body, "link": m.Link,
		"sent_at": now.UTC().Format(time.RFC3339),
	}
	// 结构化内容：故障的放在 incident 字段，任务结果放在 task 字段。
	if m.Event == EventTaskResult {
		payload["task"] = m.Data
	} else {
		payload["incident"] = m.Data
	}
	return payload
}

// cutPlain 截断不需要说明的短文字（标题、字段）。
func cutPlain(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// signedURL 钉钉“加签”：地址后面加 timestamp（毫秒）和 sign（timestamp + "\n" + 密钥 用密钥做 HMAC-SHA256，Base64 后 URL 编码）。
func signedURL(raw, secret string, now time.Time) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("地址格式不对")
	}
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	q := u.Query()
	q.Set("timestamp", ts)
	q.Set("sign", base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// postWebhook 把消息发到群机器人 / Webhook，并按各家的返回格式判断成没成功。
// 网络出错、对方返回 429 或 5xx 时等 2 秒重试一次。
func postWebhook(ctx context.Context, client *http.Client, kind string, secret ChannelSecret, m Message, now time.Time) error {
	payload, err := webhookPayload(kind, m, secret, now)
	if err != nil {
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	target := secret.URL
	if kind == KindDingTalk && secret.SignSecret != "" {
		if target, err = signedURL(target, secret.SignSecret, now); err != nil {
			return err
		}
	}
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return lastErr
			case <-time.After(2 * time.Second):
			}
		}
		retry, err := postOnce(ctx, client, kind, target, body, secret.SignSecret, now)
		if err == nil {
			return nil
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return lastErr
}

// postOnce 发一次。返回的 retry 表示值不值得再试一次（网络问题、限流、对方服务出错）。
func postOnce(ctx context.Context, client *http.Client, kind, target string, body []byte, signSecret string, now time.Time) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("地址格式不对")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "SimpleOps-Notify")
	if kind == KindWebhook && signSecret != "" {
		// 通用 Webhook 的签名：HMAC-SHA256(密钥, 时间戳 + "." + 请求体)，十六进制。接收方用同一个密钥验证，并拒绝太旧的时间戳。
		ts := strconv.FormatInt(now.Unix(), 10)
		mac := hmac.New(sha256.New, []byte(signSecret))
		mac.Write([]byte(ts + "."))
		mac.Write(body)
		req.Header.Set("X-SimpleOps-Timestamp", ts)
		req.Header.Set("X-SimpleOps-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return true, hideURL(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return true, fmt.Errorf("对方返回 HTTP %d：%s", resp.StatusCode, brief(raw))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Errorf("对方返回 HTTP %d：%s", resp.StatusCode, brief(raw))
	}
	return false, checkReply(kind, raw)
}

// checkReply 看返回内容：飞书、企业微信、钉钉即使出错也返回 HTTP 200，错误码在 JSON 里。
func checkReply(kind string, raw []byte) error {
	switch kind {
	case KindFeishu:
		var r struct {
			Code *int   `json:"code"`
			Msg  string `json:"msg"`
		}
		if json.Unmarshal(raw, &r) == nil && r.Code != nil && *r.Code != 0 {
			return fmt.Errorf("飞书返回错误 %d：%s%s", *r.Code, r.Msg, feishuHint(*r.Code))
		}
	case KindWeCom, KindDingTalk:
		var r struct {
			ErrCode *int   `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if json.Unmarshal(raw, &r) == nil && r.ErrCode != nil && *r.ErrCode != 0 {
			hint := ""
			if kind == KindDingTalk && *r.ErrCode == 310000 {
				hint = "（钉钉安全设置没通过：用“自定义关键词”时请填 SimpleOps，用“加签”时请把密钥填进签名密钥）"
			}
			return fmt.Errorf("%s返回错误 %d：%s%s", KindName(kind), *r.ErrCode, r.ErrMsg, hint)
		}
	}
	return nil
}

// feishuHint 是飞书常见错误码的说明。
func feishuHint(code int) string {
	switch code {
	case 19021:
		return "（签名校验没通过：请检查签名密钥，或服务器时间是否准确）"
	case 19024:
		return "（关键词校验没通过：安全设置里的自定义关键词请填 SimpleOps）"
	case 19022:
		return "（IP 不在白名单里：请把 SimpleOps 服务器的出口 IP 加进机器人安全设置）"
	}
	return ""
}

// brief 截取对方返回内容的开头，写进错误信息。
func brief(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "（没有内容）"
	}
	return cutPlain(s, 200)
}

// hideURL 去掉错误信息里的地址（地址里带令牌）。
func hideURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if errors.Is(ue.Err, context.DeadlineExceeded) || ue.Timeout() {
			return errors.New("连接超时，请检查服务器能不能访问这个地址")
		}
		return fmt.Errorf("连接失败：%v", ue.Err)
	}
	return err
}

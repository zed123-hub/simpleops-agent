package notify

import (
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// 渠道种类（设计见 docs/design/22-告警通知渠道.md）。第一批 8 种：邮件 + 7 种群机器人 / Webhook，
// 再加一个内置的“网页提醒”（docs/design/30-任务通知与网页提醒.md，见 inbox.go）。
const (
	KindInbox      = "inbox" // 网页提醒：内置、只有一个，消息存在 SimpleOps 自己的库里，网页铃铛显示未读
	KindEmail      = "email"
	KindFeishu     = "feishu"
	KindWeCom      = "wecom"
	KindDingTalk   = "dingtalk"
	KindSlack      = "slack"
	KindTeams      = "teams"
	KindGoogleChat = "googlechat"
	KindWebhook    = "webhook"
)

// KindInfo 说明一种渠道：页面上的名字、地址该长什么样、支不支持签名密钥。
type KindInfo struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Example 是地址的样子（页面输入框的提示）。
	Example string `json:"example,omitempty"`
	// SignSecret 为 true 时可以填签名密钥：飞书“签名校验”、钉钉“加签”、通用 Webhook 的 HMAC 签名。
	SignSecret bool `json:"sign_secret"`
	// Builtin 为 true 表示内置的种类（网页提醒）：安装时就有一个，页面上不能新建、不能删除。
	Builtin bool `json:"builtin,omitempty"`
	// hosts 是允许的地址主机（后缀匹配）；为空表示不限（只有通用 Webhook）。
	hosts []string
	// pathPrefix 是地址路径必须的开头（为空不检查）。
	pathPrefix string
}

// Kinds 是支持的渠道种类，顺序就是页面上的顺序。
var Kinds = []KindInfo{
	{Kind: KindInbox, Name: "网页提醒", Builtin: true},
	{Kind: KindEmail, Name: "邮件"},
	{Kind: KindFeishu, Name: "飞书群机器人", Example: "https://open.feishu.cn/open-apis/bot/v2/hook/…", SignSecret: true,
		hosts: []string{"open.feishu.cn", "open.larksuite.com"}, pathPrefix: "/open-apis/bot/v2/hook/"},
	{Kind: KindWeCom, Name: "企业微信群机器人", Example: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…",
		hosts: []string{"qyapi.weixin.qq.com"}, pathPrefix: "/cgi-bin/webhook/send"},
	{Kind: KindDingTalk, Name: "钉钉群机器人", Example: "https://oapi.dingtalk.com/robot/send?access_token=…", SignSecret: true,
		hosts: []string{"oapi.dingtalk.com"}, pathPrefix: "/robot/send"},
	{Kind: KindSlack, Name: "Slack", Example: "https://hooks.slack.com/services/…",
		hosts: []string{"hooks.slack.com"}},
	// Teams 的旧版“传入 Webhook”（Office 365 连接器）2026 年 5 月已停用，现在用 Workflows 应用生成的地址。
	{Kind: KindTeams, Name: "Microsoft Teams（工作流）", Example: "https://…logic.azure.com/workflows/… 或 https://…api.powerplatform.com/…",
		hosts: []string{"logic.azure.com", "powerplatform.com"}},
	{Kind: KindGoogleChat, Name: "Google Chat", Example: "https://chat.googleapis.com/v1/spaces/…/messages?key=…&token=…",
		hosts: []string{"chat.googleapis.com"}, pathPrefix: "/v1/spaces/"},
	{Kind: KindWebhook, Name: "通用 Webhook", Example: "https://你的系统/接收地址", SignSecret: true},
}

// kindInfo 按种类找说明。
func kindInfo(kind string) (KindInfo, bool) {
	for _, k := range Kinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return KindInfo{}, false
}

// KindName 返回种类的中文名，不认识的原样返回。
func KindName(kind string) string {
	if k, ok := kindInfo(kind); ok {
		return k.Name
	}
	return kind
}

// Channel 是 notify_channels 表的一行：通知发到哪里。机密部分加密存在 SecretSealed，接口不返回。
type Channel struct {
	ID            uint            `gorm:"primaryKey" json:"id"`
	Name          string          `json:"name"`
	Kind          string          `json:"kind"`
	Enabled       bool            `json:"enabled"`
	Settings      ChannelSettings `gorm:"serializer:json" json:"settings"`
	SecretSealed  string          `json:"-"`
	SecretHint    string          `json:"secret_hint"`
	LastTestAt    *time.Time      `json:"last_test_at"`
	LastTestError string          `json:"last_test_error"`
	CreatedBy     string          `json:"created_by"`
	UpdatedBy     string          `json:"updated_by"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// TableName 指定表名。
func (Channel) TableName() string { return "notify_channels" }

// ChannelSettings 是渠道里不含机密的设置。现在只有邮件用到。
type ChannelSettings struct {
	SMTPHost     string `json:"smtp_host,omitempty"`
	SMTPPort     int    `json:"smtp_port,omitempty"`
	SMTPUsername string `json:"smtp_username,omitempty"`
	SMTPFrom     string `json:"smtp_from,omitempty"` // 发件人地址，不填用账号
	SMTPTLS      string `json:"smtp_tls,omitempty"`  // starttls / tls / none，不填按端口推断
}

// ChannelSecret 是加密保存的部分。
type ChannelSecret struct {
	// URL 是群机器人 / Webhook 的地址。地址里带着令牌（谁拿到都能往群里发消息），所以算机密。
	URL string `json:"url,omitempty"`
	// SignSecret 是飞书“签名校验”、钉钉“加签”的密钥，或通用 Webhook 的 HMAC 签名密钥（可选）。
	SignSecret string `json:"sign_secret,omitempty"`
	// Password 是邮件 SMTP 的密码或授权码。
	Password string `json:"password,omitempty"`
}

// ChannelInput 是新建、修改渠道时页面交来的内容。修改时机密字段留空表示不改。
type ChannelInput struct {
	Name     string          `json:"name"`
	Kind     string          `json:"kind"`
	Enabled  *bool           `json:"enabled"`
	Settings ChannelSettings `json:"settings"`
	Secret   ChannelSecret   `json:"secret"`
}

// ErrInvalid 表示提交的渠道或规则不合法（返回 400）。
var ErrInvalid = errors.New("设置不合法")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w：%s", ErrInvalid, fmt.Sprintf(format, args...))
}

// normalize 整理并检查渠道（old 为修改前的机密，新建时为空）：返回整理后的设置和合并后的机密。
func normalize(in ChannelInput, old ChannelSecret) (ChannelInput, ChannelSecret, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 40 {
		return in, old, invalid("渠道名称要填写，最多 40 个字")
	}
	info, ok := kindInfo(in.Kind)
	if !ok {
		return in, old, invalid("不认识的渠道种类 %q", in.Kind)
	}
	if in.Kind == KindInbox {
		// 网页提醒只有名字和开关，没有地址、密码这些设置。
		in.Settings = ChannelSettings{}
		return in, ChannelSecret{}, nil
	}
	secret := old
	if v := strings.TrimSpace(in.Secret.URL); v != "" {
		secret.URL = v
	}
	if v := strings.TrimSpace(in.Secret.SignSecret); v != "" {
		secret.SignSecret = v
	}
	if in.Secret.Password != "" {
		secret.Password = in.Secret.Password
	}

	if in.Kind == KindEmail {
		s := &in.Settings
		s.SMTPHost, s.SMTPUsername, s.SMTPFrom = strings.TrimSpace(s.SMTPHost), strings.TrimSpace(s.SMTPUsername), strings.TrimSpace(s.SMTPFrom)
		s.SMTPTLS = strings.TrimSpace(strings.ToLower(s.SMTPTLS))
		if s.SMTPHost == "" || s.SMTPPort <= 0 || s.SMTPPort > 65535 {
			return in, old, invalid("邮件要填写 SMTP 服务器和端口（例如 smtp.qq.com、465）")
		}
		from := s.SMTPFrom
		if from == "" {
			from = s.SMTPUsername
		}
		if _, err := mail.ParseAddress(from); err != nil {
			return in, old, invalid("发件人地址 %q 不像邮箱（不填时用账号）", from)
		}
		if s.SMTPTLS != "" && s.SMTPTLS != TLSStartTLS && s.SMTPTLS != TLSImplicit && s.SMTPTLS != TLSNone {
			return in, old, invalid("加密方式只能是 starttls、tls 或 none")
		}
		if s.SMTPUsername != "" && secret.Password == "" {
			return in, old, invalid("填了账号就要填密码或授权码")
		}
		secret.URL, secret.SignSecret = "", ""
		return in, secret, nil
	}

	in.Settings = ChannelSettings{}
	secret.Password = ""
	if secret.URL == "" {
		return in, old, invalid("要填写%s的地址", info.Name)
	}
	if err := checkURL(info, secret.URL); err != nil {
		return in, old, err
	}
	if !info.SignSecret {
		secret.SignSecret = ""
	}
	return in, secret, nil
}

// checkURL 检查地址像不像这种渠道的：粘错了地址（例如把钉钉的贴进飞书）当场就能发现。
func checkURL(info KindInfo, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return invalid("地址不完整，要以 https:// 开头")
	}
	if info.Kind == KindWebhook {
		if u.Scheme != "https" && u.Scheme != "http" {
			return invalid("地址要以 http:// 或 https:// 开头")
		}
		return nil
	}
	if u.Scheme != "https" {
		return invalid("%s的地址要以 https:// 开头", info.Name)
	}
	host := strings.ToLower(u.Hostname())
	matched := false
	for _, h := range info.hosts {
		if host == h || strings.HasSuffix(host, "."+h) {
			matched = true
		}
	}
	if !matched || (info.pathPrefix != "" && !strings.HasPrefix(u.Path, info.pathPrefix)) {
		return invalid("这不像%s的地址，应该像 %s", info.Name, info.Example)
	}
	return nil
}

// secretHint 生成页面上显示的提示：协议和主机 + 末尾 4 个字符，认得出是哪个，但还原不出地址。
func secretHint(kind string, s ChannelSecret) string {
	if kind == KindEmail {
		if s.Password != "" {
			return "已保存密码"
		}
		return ""
	}
	u, err := url.Parse(s.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	tail := s.URL
	if n := len(tail); n > 4 {
		tail = tail[n-4:]
	}
	hint := u.Scheme + "://" + u.Host + "/…" + tail
	if s.SignSecret != "" {
		hint += "（带签名密钥）"
	}
	return hint
}

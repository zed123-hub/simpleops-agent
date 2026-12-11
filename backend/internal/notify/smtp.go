// Package notify 负责把故障通知发给人（设计见 docs/design/22-告警通知渠道.md）：
//
//   - channel.go：渠道（邮件、飞书 / 企业微信 / 钉钉群机器人、Slack、Teams 工作流、Google Chat、通用 Webhook）；
//   - message.go：一条通知的内容（故障模块填好，各渠道自己排版）；
//   - webhook.go：群机器人和 Webhook 的消息格式、签名、发送；
//   - smtp.go：发邮件；
//   - service.go：渠道和按环境的通知规则存在数据库里，按规则把通知发出去。
//
// 发信账号、群机器人属于部署 SimpleOps 的人（不是被运维的项目），在“设定 › 通知”里配置，机密加密存库。
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// SMTP 连接方式。
const (
	TLSStartTLS = "starttls" // 先明文连接再升级加密，一般是 587 端口
	TLSImplicit = "tls"      // 一连上就是加密的，一般是 465 端口
	TLSNone     = "none"     // 不加密，只适合本机的邮件中继
)

// SMTPConfig 是发信账号。
type SMTPConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string // 发件人地址，不填用 Username
	TLS      string // starttls / tls / none，不填按端口推断（465 → tls，其它 → starttls）
	Timeout  time.Duration
}

// Mail 是一封邮件。HTML 可以为空（只发纯文本）。
type Mail struct {
	To      []string
	Subject string
	Text    string
	HTML    string
}

// Mailer 通过 SMTP 发邮件。
type Mailer struct {
	cfg SMTPConfig
}

// NewMailer 检查配置并创建 Mailer。
func NewMailer(cfg SMTPConfig) (*Mailer, error) {
	if cfg.Host == "" || cfg.Port <= 0 {
		return nil, errors.New("notify.smtp 需要填写 host 和 port")
	}
	if cfg.From == "" {
		cfg.From = cfg.Username
	}
	if _, err := mail.ParseAddress(cfg.From); err != nil {
		return nil, fmt.Errorf("发件人地址 %q 无效：%w", cfg.From, err)
	}
	if cfg.TLS == "" {
		cfg.TLS = TLSStartTLS
		if cfg.Port == 465 {
			cfg.TLS = TLSImplicit
		}
	}
	if cfg.TLS != TLSStartTLS && cfg.TLS != TLSImplicit && cfg.TLS != TLSNone {
		return nil, fmt.Errorf("notify.smtp.tls 只能是 starttls、tls 或 none，当前是 %q", cfg.TLS)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	return &Mailer{cfg: cfg}, nil
}

// Send 发送一封邮件。
func (m *Mailer) Send(ctx context.Context, msg Mail) error {
	if len(msg.To) == 0 {
		return errors.New("没有收件人")
	}
	for _, to := range msg.To {
		if _, err := mail.ParseAddress(to); err != nil {
			return fmt.Errorf("收件人地址 %q 无效", to)
		}
	}
	body, err := buildMessage(m.cfg.From, msg)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, m.cfg.Timeout)
	defer cancel()
	addr := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	dialer := &net.Dialer{}
	var conn net.Conn
	if m.cfg.TLS == TLSImplicit {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: &tls.Config{ServerName: m.cfg.Host}}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("连接邮件服务器 %s 失败：%w", addr, err)
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	client, err := smtp.NewClient(conn, m.cfg.Host)
	if err != nil {
		conn.Close()
		return fmt.Errorf("邮件服务器握手失败：%w", err)
	}
	defer client.Close()

	if m.cfg.TLS == TLSStartTLS {
		if err := client.StartTLS(&tls.Config{ServerName: m.cfg.Host}); err != nil {
			return fmt.Errorf("STARTTLS 失败：%w", err)
		}
	}
	if m.cfg.Username != "" {
		// PlainAuth 只允许在加密连接或本机上发送密码，TLSNone 连远程服务器时会拒绝，这是有意的。
		if err := client.Auth(smtp.PlainAuth("", m.cfg.Username, m.cfg.Password, m.cfg.Host)); err != nil {
			return fmt.Errorf("邮箱登录失败（检查用户名和授权码）：%w", err)
		}
	}
	if err := client.Mail(addressOnly(m.cfg.From)); err != nil {
		return fmt.Errorf("发件人被拒绝：%w", err)
	}
	for _, to := range msg.To {
		if err := client.Rcpt(addressOnly(to)); err != nil {
			return fmt.Errorf("收件人 %s 被拒绝：%w", to, err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("发送邮件内容失败：%w", err)
	}
	if _, err := w.Write(body); err != nil {
		return fmt.Errorf("发送邮件内容失败：%w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("邮件服务器没有接受这封邮件：%w", err)
	}
	return client.Quit()
}

// addressOnly 从 "名字 <a@b.com>" 里取出 a@b.com。
func addressOnly(s string) string {
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address
	}
	return s
}

// buildMessage 生成 MIME 邮件：纯文本 + HTML 两个版本，中文标题按 RFC 2047 编码。
func buildMessage(from string, msg Mail) ([]byte, error) {
	var buf bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&buf, "%s: %s\r\n", k, v) }
	sender, err := mail.ParseAddress(from)
	if err != nil {
		return nil, fmt.Errorf("发件人地址 %q 无效：%w", from, err)
	}
	header("From", sender.String()) // 发件人名字是中文时会自动编码
	header("To", strings.Join(msg.To, ", "))
	header("Subject", mime.BEncoding.Encode("UTF-8", msg.Subject))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", messageID(sender.Address)) // 没有 Message-ID 的邮件容易被当成垃圾邮件
	header("MIME-Version", "1.0")

	if msg.HTML == "" {
		header("Content-Type", `text/plain; charset="UTF-8"`)
		header("Content-Transfer-Encoding", "base64")
		buf.WriteString("\r\n")
		writeBase64(&buf, msg.Text)
		return buf.Bytes(), nil
	}

	mw := multipart.NewWriter(&buf)
	header("Content-Type", fmt.Sprintf(`multipart/alternative; boundary="%s"`, mw.Boundary()))
	buf.WriteString("\r\n")
	for _, part := range []struct{ typ, content string }{
		{`text/plain; charset="UTF-8"`, msg.Text},
		{`text/html; charset="UTF-8"`, msg.HTML},
	} {
		w, err := mw.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {part.typ},
			"Content-Transfer-Encoding": {"base64"},
		})
		if err != nil {
			return nil, err
		}
		var b bytes.Buffer
		writeBase64(&b, part.content)
		if _, err := w.Write(b.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// messageID 生成邮件的唯一编号，例如 <1733650000123456789.a1b2c3d4@example.com>。
func messageID(senderAddress string) string {
	domain := "simpleops-agent.local"
	if at := strings.LastIndex(senderAddress, "@"); at >= 0 && at < len(senderAddress)-1 {
		domain = senderAddress[at+1:]
	}
	random := make([]byte, 4)
	_, _ = rand.Read(random)
	return fmt.Sprintf("<%d.%x@%s>", time.Now().UnixNano(), random, domain)
}

// writeBase64 按每行 76 个字符写入 base64 编码的正文。
func writeBase64(buf *bytes.Buffer, s string) {
	encoded := base64.StdEncoding.EncodeToString([]byte(s))
	for len(encoded) > 76 {
		buf.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	buf.WriteString(encoded + "\r\n")
}

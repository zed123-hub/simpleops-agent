package notify

import (
	"bufio"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeSMTP 是一个只会收信的最小 SMTP 服务（不加密），把收到的邮件原文和登录信息交给测试检查。
type fakeSMTP struct {
	addr     string
	received chan string // 邮件原文
	auth     chan string // AUTH PLAIN 的内容（解码后）
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &fakeSMTP{addr: ln.Addr().String(), received: make(chan string, 1), auth: make(chan string, 1)}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		reply := func(s string) { io.WriteString(conn, s+"\r\n") }
		reply("220 fake ESMTP")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				reply("250-fake")
				reply("250 AUTH PLAIN")
			case strings.HasPrefix(cmd, "AUTH PLAIN"):
				decoded, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(cmd, "AUTH PLAIN")))
				f.auth <- string(decoded)
				reply("235 ok")
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				reply("250 ok")
			case cmd == "DATA":
				reply("354 go ahead")
				var data strings.Builder
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					data.WriteString(l)
				}
				f.received <- data.String()
				reply("250 queued")
			case cmd == "QUIT":
				reply("221 bye")
				return
			default:
				reply("250 ok")
			}
		}
	}()
	return f
}

func TestSendMail(t *testing.T) {
	server := startFakeSMTP(t)
	host, portText, _ := net.SplitHostPort(server.addr)
	port, _ := strconv.Atoi(portText)
	mailer, err := NewMailer(SMTPConfig{
		Host: host, Port: port, Username: "sender@example.com", Password: "app-password",
		From: "SimpleOps 助手 <sender@example.com>", TLS: TLSNone, Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	err = mailer.Send(context.Background(), Mail{
		To: []string{"owner@example.com"}, Subject: "[SimpleOps 故障 #2][严重] 应用端口无法访问",
		Text: "结论：storefront 副本数为 0。", HTML: "<p>结论：storefront 副本数为 0。</p>",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 本机连接允许不加密登录（PlainAuth 的规则），用户名和密码要原样送到。
	if auth := <-server.auth; auth != "\x00sender@example.com\x00app-password" {
		t.Errorf("登录信息不对：%q", auth)
	}

	msg, err := mail.ReadMessage(strings.NewReader(<-server.received))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if subject != "[SimpleOps 故障 #2][严重] 应用端口无法访问" {
		t.Errorf("标题不对：%q", subject)
	}
	from, err := msg.Header.AddressList("From")
	if err != nil || from[0].Name != "SimpleOps 助手" || from[0].Address != "sender@example.com" {
		t.Errorf("发件人不对：%v %v", from, err)
	}
	if id := msg.Header.Get("Message-ID"); !strings.HasSuffix(id, "@example.com>") {
		t.Errorf("Message-ID 不对：%q", id)
	}

	// 两个版本：纯文本和 HTML，都是 base64 编码的 UTF-8。
	_, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	parts := multipart.NewReader(msg.Body, params["boundary"])
	var bodies []string
	for {
		part, err := parts.NextPart()
		if err != nil {
			break
		}
		raw, _ := io.ReadAll(part)
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(string(raw), "\r\n", ""))
		if err != nil {
			t.Fatalf("正文不是 base64：%v", err)
		}
		bodies = append(bodies, string(decoded))
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], "副本数为 0") || !strings.HasPrefix(bodies[1], "<p>") {
		t.Errorf("正文不对：%q", bodies)
	}
}

func TestNewMailerDefaults(t *testing.T) {
	m, err := NewMailer(SMTPConfig{Host: "smtp.qq.com", Port: 465, Username: "a@qq.com"})
	if err != nil {
		t.Fatal(err)
	}
	if m.cfg.TLS != TLSImplicit || m.cfg.From != "a@qq.com" {
		t.Errorf("465 端口应推断为 tls，发件人默认用用户名：%+v", m.cfg)
	}
	if _, err := NewMailer(SMTPConfig{Host: "smtp.qq.com", Port: 587, From: "不是邮箱"}); err == nil {
		t.Error("发件人地址无效时应报错")
	}
}

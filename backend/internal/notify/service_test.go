package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// recorder 是假的群机器人服务：记下收到的请求，按 reply 返回。
type recorder struct {
	mu     sync.Mutex
	bodies []string
	paths  []string
	header []http.Header
	reply  string
	status int
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	raw, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.bodies = append(r.bodies, string(raw))
	r.paths = append(r.paths, req.URL.RequestURI())
	r.header = append(r.header, req.Header.Clone())
	reply, status := r.reply, r.status
	r.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, reply)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bodies)
}

// redirect 把所有请求转到测试服务器（地址检查要求是真实的飞书、钉钉域名，发送时再换成本地）。
type redirect struct{ target *url.URL }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req.URL.Scheme, req.URL.Host = r.target.Scheme, r.target.Host
	return http.DefaultTransport.RoundTrip(req)
}

type mailCall struct {
	cfg SMTPConfig
	m   Mail
}

func newTestService(t *testing.T, rec *recorder) (*Service, *[]mailCall) {
	t.Helper()
	db := storagetest.Gorm(t)
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(db, sealer)
	srv := httptest.NewServer(rec)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	s.SetHTTPClient(&http.Client{Transport: redirect{target}})
	var mu sync.Mutex
	mails := &[]mailCall{}
	s.SetMailSender(func(_ context.Context, cfg SMTPConfig, m Mail) error {
		mu.Lock()
		defer mu.Unlock()
		*mails = append(*mails, mailCall{cfg, m})
		return nil
	})
	return s, mails
}

const feishuURL = "https://open.feishu.cn/open-apis/bot/v2/hook/token-secret-1234"

// 渠道：机密加密保存、接口不返回；修改时留空不改；地址不对拒绝；名称不能重复；删除时规则一起删。
func TestChannelCRUD(t *testing.T) {
	rec := &recorder{reply: `{"code":0,"msg":"success"}`}
	s, _ := newTestService(t, rec)
	ctx := context.Background()

	if _, err := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: "https://oapi.dingtalk.com/robot/send?access_token=x"}}, "admin"); err == nil {
		t.Fatal("飞书渠道填了钉钉地址应拒绝")
	}
	ch, err := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL, SignSecret: "SEC"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindSlack, Secret: ChannelSecret{URL: "https://hooks.slack.com/services/x"}}, "admin"); err == nil {
		t.Error("名称重复应拒绝")
	}
	list, _ := s.ListChannels(ctx)
	js, _ := json.Marshal(list)
	// 第一个是安装时就有的内置渠道“网页提醒”
	if len(list) != 2 || list[0].Kind != KindInbox || !list[0].Builtin || strings.Contains(string(js), "token-secret") ||
		strings.Contains(string(js), "SEC\"") || list[1].SecretHint == "" {
		t.Errorf("列表不能带地址和密钥：%s", js)
	}
	// 只改名字：地址和签名密钥保留
	if _, err := s.UpdateChannel(ctx, ch.ID, ChannelInput{Name: "运维值班群"}, "admin"); err != nil {
		t.Fatal(err)
	}
	_, secret, _ := s.channel(ctx, ch.ID)
	if secret.URL != feishuURL || secret.SignSecret != "SEC" {
		t.Errorf("修改时机密留空应保留：%+v", secret)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, ChannelInput{Name: "x", Kind: KindSlack}, "admin"); err == nil {
		t.Error("种类不能改")
	}

	if _, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{{ChannelID: ch.ID, Events: []string{EventNew}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	d, err := s.DeleteChannel(ctx, ch.ID)
	if err != nil || d.Rules != 1 {
		t.Errorf("删除渠道应一起删掉 1 条规则：%d %v", d.Rules, err)
	}
	if rules, _ := s.Rules(ctx, "demo", "dev"); len(rules) != 0 {
		t.Errorf("规则应已删除：%+v", rules)
	}
}

// 规则：按事件发，同一渠道只发一次、邮件收件人合并；停用的渠道和规则不发；结果逐个返回。
func TestDispatchByRules(t *testing.T) {
	rec := &recorder{reply: `{"code":0,"msg":"success"}`}
	s, mails := newTestService(t, rec)
	ctx := context.Background()
	feishu, _ := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL}}, "admin")
	email, _ := s.CreateChannel(ctx, ChannelInput{Name: "QQ 邮箱", Kind: KindEmail,
		Settings: ChannelSettings{SMTPHost: "smtp.qq.com", SMTPPort: 465, SMTPUsername: "bot@example.com"},
		Secret:   ChannelSecret{Password: "pw"}}, "admin")
	off := false
	slack, _ := s.CreateChannel(ctx, ChannelInput{Name: "Slack", Kind: KindSlack, Enabled: &off, Secret: ChannelSecret{URL: "https://hooks.slack.com/services/x"}}, "admin")

	if _, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{{ChannelID: email.ID, Events: []string{EventInvestigated}}}, "admin"); err == nil {
		t.Error("邮件规则没有收件人应拒绝")
	}
	if _, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{{ChannelID: feishu.ID, Events: []string{"bogus"}}}, "admin"); err == nil {
		t.Error("没有有效事件应拒绝")
	}
	rules, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{
		{ChannelID: feishu.ID, Events: []string{EventNew, EventInvestigated, EventResolved}},
		{ChannelID: email.ID, Events: []string{EventInvestigated}, Recipients: []string{"a@example.com"}},
		{ChannelID: email.ID, Events: []string{EventInvestigated, EventResolved}, Recipients: []string{"A@example.com", "b@example.com"}},
		{ChannelID: slack.ID, Events: []string{EventInvestigated}},
	}, "admin")
	if err != nil || len(rules) != 4 || rules[0].ChannelName != "运维群" || rules[3].ChannelEnabled {
		t.Fatalf("保存规则：%+v %v", rules, err)
	}

	got := s.Dispatch(ctx, "demo", "dev", sample())
	if len(got) != 2 || !got[0].OK() || !got[1].OK() {
		t.Fatalf("调查完成应发飞书和邮件各一次（停用的 Slack 不发）：%+v", got)
	}
	if len(*mails) != 1 || strings.Join((*mails)[0].m.To, ",") != "a@example.com,b@example.com" || (*mails)[0].cfg.Password != "pw" {
		t.Errorf("邮件收件人应合并去重：%+v", *mails)
	}
	if rec.count() != 1 || !strings.Contains(rec.bodies[0], `"msg_type":"interactive"`) || rec.paths[0] != "/open-apis/bot/v2/hook/token-secret-1234" {
		t.Errorf("飞书应收到卡片：%v %v", rec.paths, rec.bodies)
	}
	if got[0].Label() != "飞书群机器人「运维群」" || got[1].Label() != "邮件「QQ 邮箱」 → a@example.com、b@example.com" {
		t.Errorf("时间线写法不对：%q %q", got[0].Label(), got[1].Label())
	}

	newMsg := sample()
	newMsg.Event = EventNew
	if got := s.Dispatch(ctx, "demo", "dev", newMsg); len(got) != 1 || got[0].Kind != KindFeishu {
		t.Errorf("新故障只发飞书：%+v", got)
	}
	if got := s.Dispatch(ctx, "demo", "stg", sample()); len(got) != 0 {
		t.Errorf("别的环境没有规则，不发：%+v", got)
	}

	// 飞书返回错误码（HTTP 仍是 200）：算失败，并给出说明
	rec.mu.Lock()
	rec.reply = `{"code":19024,"msg":"Key Words Not Found"}`
	rec.mu.Unlock()
	got = s.Dispatch(ctx, "demo", "dev", newMsg)
	if len(got) != 1 || got[0].OK() || !strings.Contains(got[0].Error, "关键词") {
		t.Errorf("飞书错误码应算失败并说明：%+v", got)
	}
}

// RuleEvent 只换匹配规则用的事件：人点的调查按“手动调查完成”找规则，发出去的内容和 Webhook 里的 event 不变。
func TestDispatchByRuleEvent(t *testing.T) {
	rec := &recorder{reply: `{"code":0,"msg":"success"}`}
	s, _ := newTestService(t, rec)
	ctx := context.Background()
	feishu, _ := s.CreateChannel(ctx, ChannelInput{Name: "运维群", Kind: KindFeishu, Secret: ChannelSecret{URL: feishuURL}}, "admin")
	hook, _ := s.CreateChannel(ctx, ChannelInput{Name: "工单", Kind: KindWebhook, Secret: ChannelSecret{URL: "https://hooks.example.com/soa"}}, "admin")
	rules, err := s.SaveRules(ctx, "demo", "dev", []RuleInput{
		{ChannelID: feishu.ID, Events: []string{EventInvestigated}},
		{ChannelID: hook.ID, Events: []string{EventInvestigatedManual, EventInvestigated}},
	}, "admin")
	if err != nil || len(rules) != 2 || strings.Join(rules[1].Events, ",") != EventInvestigated+","+EventInvestigatedManual {
		t.Fatalf("规则应能选“手动调查完成”，并按页面顺序排：%+v %v", rules, err)
	}

	manual := sample()
	manual.RuleEvent = EventInvestigatedManual
	got := s.Dispatch(ctx, "demo", "dev", manual)
	if len(got) != 1 || got[0].Kind != KindWebhook || !got[0].OK() {
		t.Fatalf("手动调查只发勾了“手动调查完成”的规则：%+v", got)
	}
	if rec.count() != 1 || !strings.Contains(rec.bodies[0], `"event":"investigated"`) {
		t.Errorf("Webhook 里的 event 仍是 investigated：%v", rec.bodies)
	}
	if got := s.Dispatch(ctx, "demo", "dev", sample()); len(got) != 2 {
		t.Errorf("自动调查照旧按“调查完成”发两处：%+v", got)
	}
	if plan := s.Plan(ctx, "demo", "dev"); len(plan.Events[EventInvestigatedManual]) != 1 || len(plan.Events[EventInvestigated]) != 2 {
		t.Errorf("发送预览要分开算：%+v", plan.Events)
	}
}

// 发测试消息：用表单里的设置（不保存），结果记在已保存的渠道上；出错时不泄露地址里的令牌。
func TestTestChannel(t *testing.T) {
	rec := &recorder{status: http.StatusBadRequest, reply: "invalid_payload"}
	s, mails := newTestService(t, rec)
	ctx := context.Background()
	ch, _ := s.CreateChannel(ctx, ChannelInput{Name: "Slack", Kind: KindSlack, Secret: ChannelSecret{URL: "https://hooks.slack.com/services/T/B/tok3n"}}, "admin")
	problem, err := s.TestChannel(ctx, TestInput{ID: ch.ID}, "admin")
	if err != nil || !strings.Contains(problem, "HTTP 400") || strings.Contains(problem, "tok3n") {
		t.Errorf("测试失败应返回原因且不带令牌：%q %v", problem, err)
	}
	_, saved, _ := s.channel(ctx, ch.ID)
	_ = saved
	list, _ := s.ListChannels(ctx)
	if got := list[len(list)-1]; got.LastTestAt == nil || got.LastTestError == "" { // list[0] 是内置的网页提醒
		t.Errorf("测试结果应记在渠道上：%+v", got)
	}

	// 连不上的地址：错误里不能出现地址（地址里带令牌）
	s.SetHTTPClient(&http.Client{})
	problem, _ = s.TestChannel(ctx, TestInput{Channel: ChannelInput{Kind: KindWebhook, Secret: ChannelSecret{URL: "http://127.0.0.1:1/hook?token=leak-me"}}}, "admin")
	if problem == "" || strings.Contains(problem, "leak-me") {
		t.Errorf("连接失败的原因不能带地址：%q", problem)
	}

	if _, err := s.TestChannel(ctx, TestInput{Channel: ChannelInput{Kind: KindEmail,
		Settings: ChannelSettings{SMTPHost: "smtp.example.com", SMTPPort: 587, SMTPUsername: "bot@example.com"}, Secret: ChannelSecret{Password: "x"}}}, "admin"); err == nil {
		t.Error("测试邮件没有收件人应拒绝")
	}
	problem, err = s.TestChannel(ctx, TestInput{Channel: ChannelInput{Kind: KindEmail,
		Settings: ChannelSettings{SMTPHost: "smtp.example.com", SMTPPort: 587, SMTPUsername: "bot@example.com"}, Secret: ChannelSecret{Password: "x"}},
		To: []string{"me@example.com"}}, "admin")
	if err != nil || problem != "" || len(*mails) != 1 || !strings.Contains((*mails)[0].m.Subject, "测试消息") {
		t.Errorf("测试邮件应发出：%q %v %+v", problem, err, *mails)
	}
}

// 通用 Webhook 带签名：X-SimpleOps-Signature = sha256=HMAC(密钥, 时间戳 + "." + 请求体)。
func TestGenericWebhookSignature(t *testing.T) {
	rec := &recorder{}
	s, _ := newTestService(t, rec)
	ctx := context.Background()
	ch, err := s.CreateChannel(ctx, ChannelInput{Name: "自建系统", Kind: KindWebhook, Secret: ChannelSecret{URL: "https://hooks.example.com/in", SignSecret: "k"}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if problem, _ := s.TestChannel(ctx, TestInput{ID: ch.ID}, "admin"); problem != "" {
		t.Fatal(problem)
	}
	h := rec.header[0]
	if !strings.HasPrefix(h.Get("X-SimpleOps-Signature"), "sha256=") || h.Get("X-SimpleOps-Timestamp") == "" ||
		!strings.Contains(rec.bodies[0], `"event":"test"`) {
		t.Errorf("通用 Webhook 应带签名头：%v %s", h, rec.bodies[0])
	}
}

// 全局选项：默认不带 SimpleOps 链接；保存后立即按新的值，页面能看到 public_url 和谁改的。
func TestNotifyOptions(t *testing.T) {
	s, _ := newTestService(t, &recorder{})
	s.SetPublicURL("http://agent.example.com:18800")
	ctx := context.Background()
	if s.IncludeLink(ctx) {
		t.Fatal("默认应不带链接")
	}
	view, err := s.OptionsView(ctx)
	if err != nil || view.IncludeLink || view.PublicURL != "http://agent.example.com:18800" || view.UpdatedAt != nil {
		t.Fatalf("默认选项不对：%+v %v", view, err)
	}
	view, err = s.SaveOptions(ctx, Options{IncludeLink: true}, "admin")
	if err != nil || !view.IncludeLink || view.UpdatedBy != "admin" || view.UpdatedAt == nil || !s.IncludeLink(ctx) {
		t.Fatalf("保存后应带链接：%+v %v", view, err)
	}
	if _, err := s.SaveOptions(ctx, Options{IncludeLink: false}, "ops"); err != nil || s.IncludeLink(ctx) {
		t.Fatalf("再关掉应不带：%v", err)
	}
}

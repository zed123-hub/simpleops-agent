package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
)

// Service 管理通知渠道（全局）和通知规则（按环境），把故障通知按规则发出去、把任务结果发到任务勾选的渠道。
//
//   - 渠道（通知方式）在“设定 › 通知”里配置，只有管理员能改；机密（地址、签名密钥、SMTP 密码）用 secret.key 加密存库，
//     接口只返回提示。配好渠道不代表会发：用不用由故障的通知规则、任务自己的设置决定。
//     还有一个内置渠道“网页提醒”（inbox.go）：消息存在库里，网页铃铛显示未读。
//   - 故障：规则在“资源管理”的环境卡片里配置：哪些事件（新故障 / 调查完成 / 已解决）发到哪些渠道，邮件渠道再填收件人（Dispatch）；
//   - 任务：每个任务在自己的编辑页里勾选发到哪些渠道（Target），按任务的“什么时候通知”发（DispatchTo）；
//   - 通知由程序直接发，不给 Agent 当工具（Agent 不能自己往群里发消息）。
type Service struct {
	db     *gorm.DB
	sealer *secretbox.Sealer
	client *http.Client
	now    func() time.Time
	// sendMail 发一封邮件（测试时换成假的）。
	sendMail func(ctx context.Context, cfg SMTPConfig, m Mail) error
	// publicURL 是 config.yaml 的 incidents.public_url，“设定 › 通知”里提示链接从哪里来（见 options.go）。
	publicURL string
}

// NewService 创建通知服务。
func NewService(db *gorm.DB, sealer *secretbox.Sealer) *Service {
	return &Service{
		db: db, sealer: sealer, now: time.Now,
		client: &http.Client{Timeout: 15 * time.Second},
		sendMail: func(ctx context.Context, cfg SMTPConfig, m Mail) error {
			mailer, err := NewMailer(cfg)
			if err != nil {
				return err
			}
			return mailer.Send(ctx, m)
		},
	}
}

// SetHTTPClient 换掉发 Webhook 用的 HTTP 客户端（测试用）。
func (s *Service) SetHTTPClient(c *http.Client) { s.client = c }

// SetMailSender 换掉发邮件的函数（测试用）。
func (s *Service) SetMailSender(f func(ctx context.Context, cfg SMTPConfig, m Mail) error) {
	s.sendMail = f
}

// ErrNotFound 表示渠道不存在。
var ErrNotFound = errors.New("通知渠道不存在")

// ChannelView 是返回给页面的渠道：不含机密，加上种类名称、有几条规则和几个任务在用它。
type ChannelView struct {
	Channel
	KindName  string `json:"kind_name"`
	RuleCount int64  `json:"rule_count"`
	TaskCount int64  `json:"task_count"`
	// Builtin 表示内置的渠道（网页提醒）：不能删除、没有地址和密码。
	Builtin bool `json:"builtin,omitempty"`
	// SignSecretSet 表示保存了签名密钥（编辑时提示“留空表示沿用”）。
	SignSecretSet bool `json:"sign_secret_set"`
}

// ListChannels 列出全部渠道（按种类、名称排序）。
func (s *Service) ListChannels(ctx context.Context) ([]ChannelView, error) {
	var rows []Channel
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	counts := map[uint]int64{}
	var cs []struct {
		ChannelID uint
		N         int64
	}
	s.db.WithContext(ctx).Model(&Rule{}).Select("channel_id, count(*) AS n").Group("channel_id").Scan(&cs)
	for _, c := range cs {
		counts[c.ChannelID] = c.N
	}
	tasks := s.taskCounts(ctx)
	out := make([]ChannelView, 0, len(rows))
	for _, r := range rows {
		secret, _ := s.open(r.SecretSealed)
		out = append(out, ChannelView{Channel: r, KindName: KindName(r.Kind), RuleCount: counts[r.ID], TaskCount: tasks[r.ID],
			Builtin: r.Kind == KindInbox, SignSecretSet: secret.SignSecret != ""})
	}
	return out, nil
}

// taskCounts 数每个渠道被几个任务勾选了。任务的 notify_targets 由 task 包写，这里只读来数数（删渠道时也在这里清理，见 DeleteChannel）。
func (s *Service) taskCounts(ctx context.Context) map[uint]int64 {
	var rows []struct {
		ChannelID uint
		N         int64
	}
	s.db.WithContext(ctx).Raw(`SELECT (e->>'channel_id')::bigint AS channel_id, count(*) AS n
		FROM tasks, jsonb_array_elements(tasks.notify_targets) AS e
		WHERE jsonb_typeof(tasks.notify_targets) = 'array' GROUP BY 1`).Scan(&rows)
	out := map[uint]int64{}
	for _, r := range rows {
		out[r.ChannelID] = r.N
	}
	return out
}

// channel 读一个渠道和它解密后的机密。
func (s *Service) channel(ctx context.Context, id uint) (*Channel, ChannelSecret, error) {
	var ch Channel
	err := s.db.WithContext(ctx).First(&ch, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ChannelSecret{}, ErrNotFound
	}
	if err != nil {
		return nil, ChannelSecret{}, err
	}
	secret, err := s.open(ch.SecretSealed)
	return &ch, secret, err
}

func (s *Service) open(sealed string) (ChannelSecret, error) {
	var secret ChannelSecret
	if sealed == "" {
		return secret, nil
	}
	plain, err := s.sealer.Open(sealed)
	if err != nil {
		return secret, fmt.Errorf("渠道的机密解不开（secret.key 可能换过），请重新填写地址或密码：%w", err)
	}
	if err := json.Unmarshal([]byte(plain), &secret); err != nil {
		return secret, fmt.Errorf("渠道的机密已损坏，请重新填写：%w", err)
	}
	return secret, nil
}

func (s *Service) seal(secret ChannelSecret) (string, error) {
	raw, err := json.Marshal(secret)
	if err != nil {
		return "", err
	}
	return s.sealer.Seal(string(raw))
}

// CreateChannel 新建渠道。网页提醒是内置的，只有安装时建的那一个。
func (s *Service) CreateChannel(ctx context.Context, in ChannelInput, by string) (*Channel, error) {
	if in.Kind == KindInbox {
		return nil, invalid("网页提醒是内置的，已经有一个了，不用再建")
	}
	in, secret, err := normalize(in, ChannelSecret{})
	if err != nil {
		return nil, err
	}
	sealed, err := s.seal(secret)
	if err != nil {
		return nil, err
	}
	ch := Channel{
		Name: in.Name, Kind: in.Kind, Enabled: in.Enabled == nil || *in.Enabled, Settings: in.Settings,
		SecretSealed: sealed, SecretHint: secretHint(in.Kind, secret), CreatedBy: by, UpdatedBy: by,
	}
	if err := s.db.WithContext(ctx).Create(&ch).Error; err != nil {
		return nil, duplicateName(err, in.Name)
	}
	return &ch, nil
}

// UpdateChannel 修改渠道。种类不能改（规则里的收件人是按种类填的）；机密字段留空表示不改。
func (s *Service) UpdateChannel(ctx context.Context, id uint, in ChannelInput, by string) (*Channel, error) {
	// 机密解不开（secret.key 换过）时当作没有旧机密：地址、密码要重新填写。
	ch, old, err := s.channel(ctx, id)
	if ch == nil {
		return nil, err
	}
	if in.Kind != "" && in.Kind != ch.Kind {
		return nil, invalid("渠道种类不能修改，请新建一个渠道")
	}
	in.Kind = ch.Kind
	in, secret, err := normalize(in, old)
	if err != nil {
		return nil, err
	}
	sealed, err := s.seal(secret)
	if err != nil {
		return nil, err
	}
	ch.Name, ch.Settings, ch.SecretSealed, ch.SecretHint, ch.UpdatedBy = in.Name, in.Settings, sealed, secretHint(ch.Kind, secret), by
	if in.Enabled != nil {
		ch.Enabled = *in.Enabled
	}
	if err := s.db.WithContext(ctx).Save(ch).Error; err != nil {
		return nil, duplicateName(err, in.Name)
	}
	return ch, nil
}

// SetEnabled 停用或启用渠道（停用后规则保留，但不再往这里发）。
func (s *Service) SetEnabled(ctx context.Context, id uint, enabled bool, by string) (*Channel, error) {
	res := s.db.WithContext(ctx).Model(&Channel{}).Where("id = ?", id).
		Updates(map[string]any{"enabled": enabled, "updated_by": by, "updated_at": s.now()})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, ErrNotFound
	}
	ch, _, err := s.channel(ctx, id)
	return ch, err
}

// Deleted 是删除渠道的结果：删掉的渠道、连带删掉的规则数、从几个任务的通知方式里去掉了它。
type Deleted struct {
	Channel *Channel
	Rules   int64
	Tasks   int64
}

// DeleteChannel 删除渠道：用到它的规则一起删掉，勾了它的任务把它从通知方式里去掉。内置的网页提醒不能删（可以停用）。
func (s *Service) DeleteChannel(ctx context.Context, id uint) (Deleted, error) {
	var ch Channel
	if err := s.db.WithContext(ctx).First(&ch, id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return Deleted{}, ErrNotFound
	} else if err != nil {
		return Deleted{}, err
	}
	if ch.Kind == KindInbox {
		return Deleted{}, invalid("网页提醒是内置的，不能删除；不想用时点“停用”")
	}
	out := Deleted{Channel: &ch}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("channel_id = ?", id).Delete(&Rule{})
		if res.Error != nil {
			return res.Error
		}
		out.Rules = res.RowsAffected
		// 任务的 notify_targets 是 JSON 数组：去掉 channel_id 等于它的那一项。
		res = tx.Exec(`UPDATE tasks SET notify_targets = COALESCE(
				(SELECT jsonb_agg(e) FROM jsonb_array_elements(tasks.notify_targets) AS e WHERE (e->>'channel_id')::bigint <> ?), '[]'::jsonb)
			WHERE notify_targets @> jsonb_build_array(jsonb_build_object('channel_id', ?::bigint))`, id, id)
		if res.Error != nil {
			return res.Error
		}
		out.Tasks = res.RowsAffected
		return tx.Delete(&Channel{}, id).Error
	})
	return out, err
}

// duplicateName 把名称重复的数据库错误换成看得懂的话。
func duplicateName(err error, name string) error {
	if err != nil && strings.Contains(err.Error(), "notify_channels_name") {
		return invalid("已经有叫“%s”的渠道了，换个名字", name)
	}
	return err
}

// TestInput 是“发测试消息”：ID 不为 0 时用已保存的渠道，表单里改过的设置和新填的机密覆盖上去（不保存）。
type TestInput struct {
	ID      uint         `json:"id"`
	Channel ChannelInput `json:"channel"`
	To      []string     `json:"to"` // 邮件渠道的测试收件人
}

// TestChannel 发一条测试消息，返回错误原因（成功为空）。测试的是已保存的渠道时，把结果记在渠道上。
func (s *Service) TestChannel(ctx context.Context, in TestInput, by string) (string, error) {
	var old ChannelSecret
	var saved *Channel
	if in.ID != 0 {
		ch, secret, err := s.channel(ctx, in.ID)
		if ch == nil {
			return "", err
		}
		saved, old = ch, secret
		if in.Channel.Kind == "" {
			in.Channel = ChannelInput{Name: ch.Name, Kind: ch.Kind, Settings: ch.Settings}
		}
		if in.Channel.Kind != ch.Kind {
			return "", invalid("渠道种类不能修改")
		}
	}
	if strings.TrimSpace(in.Channel.Name) == "" {
		in.Channel.Name = "测试"
	}
	ch, secret, err := normalize(in.Channel, old)
	if err != nil {
		return "", err
	}
	to, err := cleanRecipients(in.To)
	if err != nil {
		return "", err
	}
	if ch.Kind == KindEmail && len(to) == 0 {
		return "", invalid("测试邮件要填一个收件人")
	}
	msg := testMessage(ch.Name, by, s.now())
	sendCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	problem := ""
	if err := s.send(sendCtx, ch.Kind, ch.Settings, secret, msg, to); err != nil {
		problem = err.Error()
	}
	if saved != nil {
		now := s.now()
		s.db.WithContext(ctx).Model(&Channel{}).Where("id = ?", saved.ID).
			Updates(map[string]any{"last_test_at": now, "last_test_error": problem})
	}
	return problem, nil
}

// testMessage 是测试消息的内容。
func testMessage(name, by string, now time.Time) Message {
	fields := []Field{{"渠道", name}, {"发送时间", now.Format("2006-01-02 15:04:05 MST")}}
	if by != "" {
		fields = append(fields, Field{"谁点的测试", by})
	}
	m := Message{
		Event: EventTest, Title: "[SimpleOps] 测试消息", Level: LevelInfo,
		Intro:  "这是 SimpleOps 发的测试消息：收到它说明这个渠道配置正确。",
		Fields: fields,
		Footer: "以后环境里出了故障，会按“资源管理 › 环境 › 通知规则”发到这里。",
	}
	m.Email = &Mail{Subject: m.Title, Text: m.plainText()}
	return m
}

// send 按渠道种类发出一条消息。
// 网页提醒存进库里（inbox.go）；往外发的渠道发之前去掉 SimpleOps 自己页面以外的真实链接（见 links.go），
// 所有往外发的渠道、所有事件都经过这里。
func (s *Service) send(ctx context.Context, kind string, settings ChannelSettings, secret ChannelSecret, m Message, to []string) error {
	if kind == KindInbox {
		return s.postInbox(ctx, m)
	}
	m = m.withoutLinks()
	if kind == KindEmail {
		if len(to) == 0 {
			return errors.New("没有收件人")
		}
		cfg := SMTPConfig{Host: settings.SMTPHost, Port: settings.SMTPPort, Username: settings.SMTPUsername,
			Password: secret.Password, From: settings.SMTPFrom, TLS: settings.SMTPTLS}
		return s.sendMail(ctx, cfg, m.mail(to))
	}
	return postWebhook(ctx, s.client, kind, secret, m, s.now())
}

// cleanRecipients 去掉空白和重复，检查是不是邮箱。
func cleanRecipients(list []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range list {
		v := strings.TrimSpace(raw)
		if v == "" || seen[strings.ToLower(v)] {
			continue
		}
		if a, err := mail.ParseAddress(v); err != nil || a.Address != v {
			return nil, invalid("%q 不像邮箱地址", v)
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
	}
	return out, nil
}

// Rule 是 notify_rules 表的一行：这个环境的哪些事件发到哪个渠道。
type Rule struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	ProjectID   string    `json:"project_id"`
	Environment string    `json:"environment"`
	ChannelID   uint      `json:"channel_id"`
	Events      []string  `gorm:"serializer:json" json:"events"`
	Recipients  []string  `gorm:"serializer:json" json:"recipients"`
	Enabled     bool      `json:"enabled"`
	Position    int       `json:"-"`
	UpdatedBy   string    `json:"updated_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TableName 指定表名。
func (Rule) TableName() string { return "notify_rules" }

// RuleView 是返回给页面的规则：带上渠道的名字、种类和是否停用。
type RuleView struct {
	Rule
	ChannelName    string `json:"channel_name"`
	ChannelKind    string `json:"channel_kind"`
	ChannelEnabled bool   `json:"channel_enabled"`
}

// RuleInput 是页面交来的一条规则。
type RuleInput struct {
	ChannelID  uint     `json:"channel_id"`
	Events     []string `json:"events"`
	Recipients []string `json:"recipients"`
	Enabled    *bool    `json:"enabled"`
}

// Rules 返回一个环境的通知规则（按页面上的顺序）。
func (s *Service) Rules(ctx context.Context, projectID, environment string) ([]RuleView, error) {
	var rules []Rule
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", projectID, environment).
		Order("position, id").Find(&rules).Error; err != nil {
		return nil, err
	}
	var channels []Channel
	if err := s.db.WithContext(ctx).Find(&channels).Error; err != nil {
		return nil, err
	}
	byID := map[uint]Channel{}
	for _, c := range channels {
		byID[c.ID] = c
	}
	out := make([]RuleView, 0, len(rules))
	for _, r := range rules {
		c := byID[r.ChannelID]
		out = append(out, RuleView{Rule: r, ChannelName: c.Name, ChannelKind: c.Kind, ChannelEnabled: c.Enabled})
	}
	return out, nil
}

// SaveRules 用页面交来的列表整体替换一个环境的规则（在一个事务里）。
func (s *Service) SaveRules(ctx context.Context, projectID, environment string, in []RuleInput, by string) ([]RuleView, error) {
	if projectID == "" || environment == "" {
		return nil, invalid("要指定项目和环境")
	}
	if len(in) > 30 {
		return nil, invalid("一个环境最多 30 条通知规则")
	}
	var channels []Channel
	if err := s.db.WithContext(ctx).Find(&channels).Error; err != nil {
		return nil, err
	}
	byID := map[uint]Channel{}
	for _, c := range channels {
		byID[c.ID] = c
	}
	rows := make([]Rule, 0, len(in))
	for i, r := range in {
		c, ok := byID[r.ChannelID]
		if !ok {
			return nil, invalid("第 %d 条规则选的渠道不存在（可能刚被删除），请刷新", i+1)
		}
		events := cleanEvents(r.Events)
		if len(events) == 0 {
			return nil, invalid("第 %d 条规则（%s）至少要选一个事件", i+1, c.Name)
		}
		recipients, err := cleanRecipients(r.Recipients)
		if err != nil {
			return nil, err
		}
		if c.Kind == KindEmail && len(recipients) == 0 {
			return nil, invalid("第 %d 条规则（%s）是邮件渠道，要填收件人", i+1, c.Name)
		}
		if c.Kind != KindEmail {
			recipients = []string{} // 群机器人发到它自己的群
		}
		if len(recipients) > 50 {
			return nil, invalid("一条规则最多 50 个收件人")
		}
		rows = append(rows, Rule{ProjectID: projectID, Environment: environment, ChannelID: c.ID, Events: events,
			Recipients: recipients, Enabled: r.Enabled == nil || *r.Enabled, Position: i, UpdatedBy: by})
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("project_id = ? AND environment = ?", projectID, environment).Delete(&Rule{}).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.Create(&rows).Error
	})
	if err != nil {
		return nil, err
	}
	return s.Rules(ctx, projectID, environment)
}

// cleanEvents 去掉不认识的和重复的事件，按固定顺序排列。
func cleanEvents(events []string) []string {
	want := map[string]bool{}
	for _, e := range events {
		if validEvent(e) {
			want[e] = true
		}
	}
	var out []string
	for _, e := range Events {
		if want[e.ID] {
			out = append(out, e.ID)
		}
	}
	return out
}

// Delivery 是一次通知发到一个渠道的结果，写进故障时间线。
type Delivery struct {
	ChannelID   uint     `json:"channel_id"`
	ChannelName string   `json:"channel_name"`
	Kind        string   `json:"kind"`
	Recipients  []string `json:"recipients,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// OK 表示发成功了。
func (d Delivery) OK() bool { return d.Error == "" }

// Label 是时间线上的写法：“飞书群机器人「运维群」”“邮件「QQ 邮箱」→ a@x、b@y”。
func (d Delivery) Label() string {
	if d.Kind == KindInbox {
		return d.ChannelName // 内置的网页提醒名字就是种类，不写成“网页提醒「网页提醒」”
	}
	label := fmt.Sprintf("%s「%s」", KindName(d.Kind), d.ChannelName)
	if len(d.Recipients) > 0 {
		label += " → " + strings.Join(d.Recipients, "、")
	}
	return label
}

// target 是一次发送的目标：一个渠道 + 收件人（同一个渠道出现在几条规则里只发一次，收件人合并）。
type target struct {
	channel    Channel
	recipients []string
}

// Dispatch 按环境的规则发出一条故障通知，返回每个渠道的结果（没有匹配的规则时为空）。
func (s *Service) Dispatch(ctx context.Context, projectID, environment string, m Message) []Delivery {
	ruleEvent := m.RuleEvent
	if ruleEvent == "" {
		ruleEvent = m.Event
	}
	targets, problem := s.targets(ctx, projectID, environment, ruleEvent)
	if problem != nil {
		return []Delivery{*problem}
	}
	m.projectID, m.environment = projectID, environment
	return s.deliver(ctx, targets, m)
}

// deliver 同时发到几个渠道（每个渠道最多等 45 秒），返回每个渠道的结果。
func (s *Service) deliver(ctx context.Context, targets []target, m Message) []Delivery {
	if len(targets) == 0 {
		return nil
	}
	out := make([]Delivery, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		out[i] = Delivery{ChannelID: t.channel.ID, ChannelName: t.channel.Name, Kind: t.channel.Kind, Recipients: t.recipients}
		wg.Add(1)
		go func(i int, t target) {
			defer wg.Done()
			secret, err := s.open(t.channel.SecretSealed)
			if err == nil {
				sendCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
				err = s.send(sendCtx, t.channel.Kind, t.channel.Settings, secret, m, t.recipients)
				cancel()
			}
			if err != nil {
				out[i].Error = err.Error()
			}
		}(i, t)
	}
	wg.Wait()
	return out
}

// targets 算出这次要发到哪些渠道。
func (s *Service) targets(ctx context.Context, projectID, environment, event string) ([]target, *Delivery) {
	var rules []Rule
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", projectID, environment).
		Order("position, id").Find(&rules).Error; err != nil {
		return nil, &Delivery{Error: "读取通知规则失败：" + err.Error()}
	}
	var channels []Channel
	if err := s.db.WithContext(ctx).Where("enabled").Order("id").Find(&channels).Error; err != nil {
		return nil, &Delivery{Error: "读取通知渠道失败：" + err.Error()}
	}
	enabled := map[uint]Channel{}
	for _, c := range channels {
		enabled[c.ID] = c
	}

	byChannel := map[uint]*target{}
	var order []uint
	for _, r := range rules {
		c, ok := enabled[r.ChannelID]
		if !r.Enabled || !ok || !contains(r.Events, event) {
			continue
		}
		t := byChannel[c.ID]
		if t == nil {
			t = &target{channel: c}
			byChannel[c.ID] = t
			order = append(order, c.ID)
		}
		t.recipients = mergeRecipients(t.recipients, r.Recipients)
	}
	out := make([]target, 0, len(order))
	for _, id := range order {
		out = append(out, *byChannel[id])
	}
	return out, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// mergeRecipients 合并收件人（不分大小写去重，保持原来的顺序）。
func mergeRecipients(a, b []string) []string {
	seen := map[string]bool{}
	for _, x := range a {
		seen[strings.ToLower(x)] = true
	}
	for _, x := range b {
		if !seen[strings.ToLower(x)] {
			seen[strings.ToLower(x)] = true
			a = append(a, x)
		}
	}
	return a
}

// Plan 说明一个环境的每种事件会发到哪里（只算不发），给上手检查、故障页的接入说明和环境卡片用。
type Plan struct {
	Rules int `json:"rules"` // 这个环境的规则数（含停用的）
	// Events 是事件 → 会发到的渠道（Delivery.Label 的写法）；没有的事件为空列表。
	Events map[string][]string `json:"events"`
	// Problem 是算不出来的原因（例如读规则失败）。
	Problem string `json:"problem,omitempty"`
}

// Plan 算出一个环境每种事件会发到哪里。
func (s *Service) Plan(ctx context.Context, projectID, environment string) Plan {
	var n int64
	s.db.WithContext(ctx).Model(&Rule{}).Where("project_id = ? AND environment = ?", projectID, environment).Count(&n)
	plan := Plan{Rules: int(n), Events: map[string][]string{}}
	for _, e := range Events {
		labels := []string{}
		targets, problem := s.targets(ctx, projectID, environment, e.ID)
		if problem != nil && plan.Problem == "" {
			plan.Problem = problem.Error
		}
		for _, t := range targets {
			labels = append(labels, Delivery{ChannelName: t.channel.Name, Kind: t.channel.Kind, Recipients: t.recipients}.Label())
		}
		plan.Events[e.ID] = labels
	}
	return plan
}

// Summary 是“上手检查”和环境卡片用的概况（只算往外发的渠道，内置的网页提醒不算）。
type Summary struct {
	Channels        int `json:"channels"`         // 启用的渠道数
	EmailChannels   int `json:"email_channels"`   // 启用的邮件渠道数
	FailingChannels int `json:"failing_channels"` // 最近一次测试失败的渠道数
}

// Summarize 统计渠道概况。
func (s *Service) Summarize(ctx context.Context) Summary {
	var rows []Channel
	s.db.WithContext(ctx).Where("enabled AND kind <> ?", KindInbox).Find(&rows)
	var sum Summary
	for _, r := range rows {
		sum.Channels++
		if r.Kind == KindEmail {
			sum.EmailChannels++
		}
		if r.LastTestError != "" {
			sum.FailingChannels++
		}
	}
	return sum
}

// RuleCounts 返回每个环境（"项目/环境"）有几条启用的规则（资源管理的环境列表用）。
func (s *Service) RuleCounts(ctx context.Context) map[string]int {
	var rows []struct {
		ProjectID, Environment string
		N                      int
	}
	s.db.WithContext(ctx).Model(&Rule{}).Where("enabled").
		Select("project_id, environment, count(*) AS n").Group("project_id, environment").Scan(&rows)
	out := map[string]int{}
	for _, r := range rows {
		out[r.ProjectID+"/"+r.Environment] = r.N
	}
	return out
}

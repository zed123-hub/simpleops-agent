package notify

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/access"
)

// 本文件是内置渠道“网页提醒”（kind = inbox，docs/design/30-任务通知与网页提醒.md）：
// 消息不往外发，存在 SimpleOps 自己的库里；网页侧栏的铃铛显示未读数，像聊天软件一样点开就算已读。
//
//   - 谁能看到：任务结果、通知规则发来的，所有登录的账号都能看到（一套 SimpleOps 只管一个项目）；
//     Remind 可以只留给一个人（recipient），别人看不到、也数不到。每个人有自己的已读状态。
//   - 已读怎么记：inbox_cursors 记每个人“读到哪一条”（这条和更早的都算已读，“全部标为已读”只改它），
//     inbox_reads 记“读到哪”之后单条点开过的。第一次打开时“读到哪”从一天前开始算，
//     新账号不会一上来就看到一堆旧的未读，最近一天的照样提醒。
//   - 存多久：inboxKeep（90 天），每次存新消息时顺手删掉更早的。
//   - 内容：标题去掉给群机器人关键词用的 “[SimpleOps …]” 写法；正文只留开头一段，完整内容点开页面看。
//     消息只在 SimpleOps 自己的页面里显示，不用像群聊、邮件那样隐藏地址和 IP。

const (
	inboxKeep         = 90 * 24 * time.Hour
	inboxFirstLook    = 24 * time.Hour // 第一次打开时，最近这么久的消息算未读
	inboxSummaryRunes = 400
	inboxPageMax      = 100
)

// InboxMessage 是 inbox_messages 表的一行：一条网页提醒。
type InboxMessage struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	Event       string `json:"event"`
	Level       string `json:"level"`
	Title       string `json:"title"`
	Summary     string `json:"summary"`
	Route       string `json:"route"`
	// Recipient 是只给谁看（登录的用户名），空 = 所有登录的人。读的时候一律走 inboxFor。
	Recipient string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	// Read 表示看的这个人已经读过（不存库，按 inbox_cursors / inbox_reads 算出来）。
	Read bool `gorm:"-" json:"read"`
}

// TableName 指定表名。
func (InboxMessage) TableName() string { return "inbox_messages" }

type inboxCursor struct {
	UserName    string `gorm:"primaryKey"`
	ReadThrough uint
	UpdatedAt   time.Time
}

func (inboxCursor) TableName() string { return "inbox_cursors" }

type inboxRead struct {
	UserName  string `gorm:"primaryKey"`
	MessageID uint   `gorm:"primaryKey"`
	ReadAt    time.Time
}

func (inboxRead) TableName() string { return "inbox_reads" }

// postInbox 把一条通知存成网页提醒。m.projectID / m.environment 由 Dispatch、DispatchTo 填好（测试消息为空）。
func (s *Service) postInbox(ctx context.Context, m Message) error {
	row := InboxMessage{
		ProjectID: m.projectID, Environment: m.environment, Event: m.Event, Level: m.Level,
		Title: inboxTitle(m.Title), Summary: inboxSummary(m), Route: m.Route, Recipient: m.recipient, CreatedAt: s.now(),
	}
	if row.Level == "" {
		row.Level = LevelInfo
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return fmt.Errorf("保存网页提醒失败：%w", err)
	}
	// 顺手删掉存了超过 90 天的（有 created_at 索引，很快）。删不掉不影响这条消息。
	s.db.WithContext(ctx).Where("created_at < ?", s.now().Add(-inboxKeep)).Delete(&InboxMessage{})
	return nil
}

// Remind 只在网页提醒里留一条，不看通知规则、也不往外发：提示容易漏看的事（故障页里的追问答完了、自动调查查完了）。
// user 是登录的用户名，只有这个人看得到；为空时所有登录的人都看得到。返回留没留：
// 网页提醒停用了、user 是服务器上的脚本（不会来网页上看）时不留。
func (s *Service) Remind(ctx context.Context, projectID, environment, user string, m Message) (bool, error) {
	if access.IsScript(user) {
		return false, nil
	}
	var on int64
	if err := s.db.WithContext(ctx).Model(&Channel{}).Where("kind = ? AND enabled", KindInbox).Count(&on).Error; err != nil || on == 0 {
		return false, err
	}
	m.projectID, m.environment, m.recipient = projectID, environment, user
	if err := s.postInbox(ctx, m); err != nil {
		return false, err
	}
	return true, nil
}

// Followup 是故障、任务运行页的对话里提问的人没看到的事：答完了，或者有询问卡片在等他回答。
type Followup struct {
	Subject  string // 在哪里：“故障 #3”“任务 #2”
	Name     string // 告警名、任务名
	Route    string // 点开去哪一页
	Question string // 在等他回答的询问卡片上的问题；为空表示答完了
	Answer   string // 答复正文
	Error    string // 没答成的原因
}

// Message 把它写成一条网页提醒（给 Remind 用）：“故障 #3 · 有新答复 · HighCPU”，下面是结论那一段。
func (f Followup) Message() Message {
	m := Message{Event: EventAnswered, Level: LevelInfo, Route: f.Route}
	what := "有新答复"
	switch {
	case f.Question != "":
		m.Event, m.Level, what, m.Body = EventAsking, LevelWarning, "等你回答", f.Question
	case f.Error != "":
		m.Level, what, m.Body = LevelWarning, "回答出错", f.Error
	default:
		var partial string
		if partial, m.Body = SplitPartial(f.Answer); partial != "" {
			m.Level, m.Body = LevelWarning, "（"+partial+"）\n\n"+m.Body
		}
	}
	m.Title = f.Subject + " · " + what + " · " + f.Name
	return m
}

// inboxTitle 去掉标题开头给群机器人关键词用的 “[SimpleOps …]”，以及结尾的“（项目 / 环境）”
// （列表里每条下面单独写着环境）：
// “[SimpleOps 任务 #3] 异常 · 每日巡检” → “任务 #3 · 异常 · 每日巡检”；
// 旧写法“[SimpleOps 任务 #3][异常] 每日巡检（演示 / 开发）”也是同样的结果。
func inboxTitle(title string) string {
	t := strings.TrimSpace(title)
	switch {
	case strings.HasPrefix(t, "[SimpleOps] "):
		t = strings.TrimPrefix(t, "[SimpleOps] ")
	case strings.HasPrefix(t, "[SimpleOps "):
		t = strings.TrimPrefix(t, "[SimpleOps ")
		t = strings.ReplaceAll(t, "][", " · ")
		t = strings.Replace(t, "] ", " · ", 1)
		t = strings.TrimSuffix(t, "]")
	}
	if loc := inboxScopeSuffix.FindStringIndex(t); loc != nil && loc[0] > 0 {
		t = strings.TrimSpace(t[:loc[0]])
	}
	return t
}

var (
	// 通知标题结尾的“（项目 / 环境）”（task/notice.go、incident/notice.go 都这样写）
	inboxScopeSuffix = regexp.MustCompile(`（[^（）]+ / [^（）]+）$`)
	// 引用块开头的“> ”（任务结论常以引用开头）
	inboxQuote  = regexp.MustCompile(`(?m)^>\s?`)
	inboxBold   = regexp.MustCompile(`\*\*(.+?)\*\*`)
	inboxMDLink = regexp.MustCompile(`\[([^\]\n]+)\]\([^)\s]+\)`)
	inboxBlank  = regexp.MustCompile(`\n{3,}`)
)

// inboxSummary 是网页提醒列表里显示的一段正文：有正文（结论、解决原因）用结论那一段（digestBody），
// 没有（新故障）就用前几行“名称：内容”。去掉 Markdown 记号，最多 inboxSummaryRunes 个字。
func inboxSummary(m Message) string {
	// 和群聊一样只取结论那一段：表格、后面的小节不放进列表（点开就是完整内容）
	text := digestBody(m.Body).Text
	if text == "" {
		var lines []string
		for _, f := range m.Fields {
			if f.Value != "" && len(lines) < 4 {
				lines = append(lines, f.Name+"："+f.Value)
			}
		}
		text = strings.Join(lines, "\n")
	}
	text = mdHeading.ReplaceAllString(text, "$1")
	text = inboxQuote.ReplaceAllString(text, "")
	text = inboxBold.ReplaceAllString(text, "$1")
	text = inboxMDLink.ReplaceAllString(text, "$1")
	text = inboxBlank.ReplaceAllString(text, "\n\n")
	if utf8.RuneCountInString(text) > inboxSummaryRunes {
		text = strings.TrimRight(string([]rune(text)[:inboxSummaryRunes]), " \n") + "……"
	}
	return text
}

// InboxPage 是铃铛弹出的列表：最新的在前。
type InboxPage struct {
	Messages []InboxMessage `json:"messages"`
	Unread   int64          `json:"unread"`
	HasMore  bool           `json:"has_more"`
}

// InboxStatus 是页面每隔一会儿问一次的“有几条未读、最新一条是几号”（很轻，不带消息内容）。
type InboxStatus struct {
	Unread   int64 `json:"unread"`
	LatestID uint  `json:"latest_id"`
}

// ErrNoUser 表示不知道是谁在看（网页提醒要按人记已读）。
var ErrNoUser = errors.New("不知道是哪个账号，网页提醒要登录后看")

// readThrough 返回这个人“读到哪一条”；第一次来时建一行，从一天前开始算（见文件开头）。
func (s *Service) readThrough(ctx context.Context, user string) (uint, error) {
	if user == "" {
		return 0, ErrNoUser
	}
	var cur inboxCursor
	err := s.db.WithContext(ctx).Where("user_name = ?", user).Take(&cur).Error
	if err == nil {
		return cur.ReadThrough, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, err
	}
	var start uint
	s.db.WithContext(ctx).Model(&InboxMessage{}).Where("created_at < ?", s.now().Add(-inboxFirstLook)).
		Select("COALESCE(max(id), 0)").Scan(&start)
	cur = inboxCursor{UserName: user, ReadThrough: start, UpdatedAt: s.now()}
	// 同一个人两个标签页同时第一次打开：只留先建的那行。
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&cur).Error; err != nil {
		return 0, err
	}
	err = s.db.WithContext(ctx).Where("user_name = ?", user).Take(&cur).Error
	return cur.ReadThrough, err
}

// inboxFor 是这个人看得到的消息：给所有人的，和只给他的。
func (s *Service) inboxFor(ctx context.Context, user string) *gorm.DB {
	return s.db.WithContext(ctx).Model(&InboxMessage{}).Where("recipient IN ?", []string{"", user})
}

// unreadQuery 是“这个人没读过的消息”：在“读到哪”之后，也没单条点开过。
func (s *Service) unreadQuery(ctx context.Context, user string, through uint) *gorm.DB {
	return s.inboxFor(ctx, user).
		Where("id > ?", through).
		Where("NOT EXISTS (SELECT 1 FROM inbox_reads r WHERE r.user_name = ? AND r.message_id = inbox_messages.id)", user)
}

// InboxStatus 返回未读数和最新一条的编号（页面据此决定要不要弹提示、刷新列表）。
func (s *Service) InboxStatus(ctx context.Context, user string) (InboxStatus, error) {
	through, err := s.readThrough(ctx, user)
	if err != nil {
		return InboxStatus{}, err
	}
	var st InboxStatus
	if err := s.unreadQuery(ctx, user, through).Count(&st.Unread).Error; err != nil {
		return st, err
	}
	err = s.inboxFor(ctx, user).Select("COALESCE(max(id), 0)").Scan(&st.LatestID).Error
	return st, err
}

// Inbox 返回一页网页提醒（编号小于 before 的，before 为 0 表示从最新的开始），每条标上这个人读没读过。
func (s *Service) Inbox(ctx context.Context, user string, before uint, limit int) (InboxPage, error) {
	through, err := s.readThrough(ctx, user)
	if err != nil {
		return InboxPage{}, err
	}
	if limit <= 0 || limit > inboxPageMax {
		limit = 30
	}
	q := s.inboxFor(ctx, user).Order("id DESC").Limit(limit + 1)
	if before > 0 {
		q = q.Where("id < ?", before)
	}
	var rows []InboxMessage
	if err := q.Find(&rows).Error; err != nil {
		return InboxPage{}, err
	}
	page := InboxPage{Messages: rows}
	if len(rows) > limit {
		page.Messages, page.HasMore = rows[:limit], true
	}
	// 标出读过的：“读到哪”及以前的都算读过，之后的看 inbox_reads。
	var ids []uint
	for _, m := range page.Messages {
		if m.ID > through {
			ids = append(ids, m.ID)
		}
	}
	read := map[uint]bool{}
	if len(ids) > 0 {
		var got []uint
		s.db.WithContext(ctx).Model(&inboxRead{}).Where("user_name = ? AND message_id IN ?", user, ids).Pluck("message_id", &got)
		for _, id := range got {
			read[id] = true
		}
	}
	for i := range page.Messages {
		page.Messages[i].Read = page.Messages[i].ID <= through || read[page.Messages[i].ID]
	}
	if page.Messages == nil {
		page.Messages = []InboxMessage{}
	}
	err = s.unreadQuery(ctx, user, through).Count(&page.Unread).Error
	return page, err
}

// MarkInboxRead 把几条消息标成这个人已读（点开一条时），返回剩下的未读数。
func (s *Service) MarkInboxRead(ctx context.Context, user string, ids []uint) (int64, error) {
	through, err := s.readThrough(ctx, user)
	if err != nil {
		return 0, err
	}
	if len(ids) > inboxPageMax {
		return 0, invalid("一次最多标记 %d 条", inboxPageMax)
	}
	var rows []inboxRead
	for _, id := range ids {
		if id > through {
			rows = append(rows, inboxRead{UserName: user, MessageID: id, ReadAt: s.now()})
		}
	}
	if len(rows) > 0 {
		// 只记他看得到、确实存在的消息（外键会拦住不存在的编号，这里先筛掉，免得整批失败）。
		var exist []uint
		s.inboxFor(ctx, user).Where("id IN ?", idsOf(rows)).Pluck("id", &exist)
		keep := map[uint]bool{}
		for _, id := range exist {
			keep[id] = true
		}
		var valid []inboxRead
		for _, r := range rows {
			if keep[r.MessageID] {
				valid = append(valid, r)
			}
		}
		if len(valid) > 0 {
			if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&valid).Error; err != nil {
				return 0, err
			}
		}
	}
	var unread int64
	err = s.unreadQuery(ctx, user, through).Count(&unread).Error
	return unread, err
}

func idsOf(rows []inboxRead) []uint {
	out := make([]uint, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.MessageID)
	}
	return out
}

// MarkInboxAllRead 把现在所有的消息标成这个人已读：“读到哪”挪到最新一条，单条已读的记录用不着了，删掉。
func (s *Service) MarkInboxAllRead(ctx context.Context, user string) error {
	if _, err := s.readThrough(ctx, user); err != nil {
		return err
	}
	var latest uint
	if err := s.inboxFor(ctx, user).Select("COALESCE(max(id), 0)").Scan(&latest).Error; err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&inboxCursor{}).Where("user_name = ? AND read_through < ?", user, latest).
			Updates(map[string]any{"read_through": latest, "updated_at": s.now()}).Error; err != nil {
			return err
		}
		return tx.Where("user_name = ? AND message_id <= ?", user, latest).Delete(&inboxRead{}).Error
	})
}

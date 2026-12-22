package usermemory

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// ErrNotFound 表示记忆不存在（或不在这个项目里）。
var ErrNotFound = errors.New("这条记忆不存在")

// ErrDeletedBefore 表示同一句话以前被人删掉了：Agent 和整理员不能再记回来（人自己再写一次可以）。
var ErrDeletedBefore = fmt.Errorf("%w：同样的话以前被人删掉了，不再记回来", ErrRejected)

// ErrNoOwner 表示没有归属人：记忆按人隔离，没有账号的（安装令牌、无人值守）没有记忆。
var ErrNoOwner = errors.New("记忆按人分开存，没有登录账号就没有记忆")

// Config 是个人记忆的设置（config.yaml 的 agent.user_memory）。零值的项用默认值。
type Config struct {
	// DefaultOff 为 true 时，环境没在记忆管理页上单独设过就不开（默认开）。
	DefaultOff bool
	// MaxPerEnv 是每个人在每个环境最多多少条（候选也算），超了先清权重最低的。默认 300。
	MaxPerEnv int
	// HalfLife 是没被再次证实的记忆权重减半要多久。默认 60 天。
	HalfLife time.Duration
	// OverturnedKeep 是被推翻的记忆、人删掉的指纹留多久。默认 30 天。
	OverturnedKeep time.Duration
	// CandidateKeep 是整理员看过、没留下也没扔掉的候选留多久（人可以在记忆管理页上手动采纳）。默认 7 天。
	CandidateKeep time.Duration
	// NotesPerTurn 是一轮回答里“记一笔”最多记几条。默认 3。
	NotesPerTurn int
	// Hour 是每晚整理在环境时区的几点开始（1～23）。不填（0）是 3 点；想在零点整理写 24。
	Hour int
	// RunMaxTokens 是一次整理最多用多少 token（输入 + 输出）。默认 5 万。
	RunMaxTokens int
	// RunMaxCalls 是一次整理最多调用几次模型。默认 6。
	RunMaxCalls int
	// LocalMaxCalls、LocalMaxDuration 是用本地模型整理时的上限：本地模型不按 token 限，
	// 只限调用次数（默认 30）和一次整理最长跑多久（默认 2 小时），防止卡住空转。
	LocalMaxCalls    int
	LocalMaxDuration time.Duration
}

// withDefaults 补上默认值。
func (c Config) withDefaults() Config {
	if c.MaxPerEnv <= 0 {
		c.MaxPerEnv = 300
	}
	if c.HalfLife <= 0 {
		c.HalfLife = 60 * 24 * time.Hour
	}
	if c.OverturnedKeep <= 0 {
		c.OverturnedKeep = 30 * 24 * time.Hour
	}
	if c.CandidateKeep <= 0 {
		c.CandidateKeep = 7 * 24 * time.Hour
	}
	if c.NotesPerTurn <= 0 {
		c.NotesPerTurn = 3
	}
	switch {
	case c.Hour == 24:
		c.Hour = 0
	case c.Hour <= 0 || c.Hour > 24:
		c.Hour = 3
	}
	if c.RunMaxTokens <= 0 {
		c.RunMaxTokens = 50000
	}
	if c.RunMaxCalls <= 0 {
		c.RunMaxCalls = 6
	}
	if c.LocalMaxCalls <= 0 {
		c.LocalMaxCalls = 30
	}
	if c.LocalMaxDuration <= 0 {
		c.LocalMaxDuration = 2 * time.Hour
	}
	return c
}

// Service 是个人记忆的读写。
type Service struct {
	db  *gorm.DB
	cfg Config
	now func() time.Time
}

// New 创建个人记忆服务。
func New(db *gorm.DB, cfg Config) *Service {
	return &Service{db: db, cfg: cfg.withDefaults(), now: time.Now}
}

// Config 返回补过默认值的设置。
func (s *Service) Config() Config { return s.cfg }

// SetClock 换掉取当前时间的函数（测试用）。
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// ---------- 开关 ----------

// Settings 是一个环境的记忆设置，记忆管理页上显示。
type Settings struct {
	Enabled   bool       `json:"enabled"`
	Custom    bool       `json:"custom"` // 在记忆管理页上单独设过（否则是配置的默认值）
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Settings 读一个环境的设置。
func (s *Service) Settings(ctx context.Context, scope inventory.Scope) (Settings, error) {
	var row settingsRow
	err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Settings{Enabled: !s.cfg.DefaultOff}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("读取个人记忆设置失败: %w", err)
	}
	// 只被整理进度建出来、没人改过开关的行，updated_by 为空，仍按默认值
	if row.UpdatedBy == "" {
		return Settings{Enabled: !s.cfg.DefaultOff}, nil
	}
	at := row.UpdatedAt
	return Settings{Enabled: row.Enabled, Custom: true, UpdatedBy: row.UpdatedBy, UpdatedAt: &at}, nil
}

// Enabled 判断这个环境用不用个人记忆。读不出设置时当作关（宁可少用，不出错）。
func (s *Service) Enabled(ctx context.Context, scope inventory.Scope) bool {
	if s == nil {
		return false
	}
	st, err := s.Settings(ctx, scope)
	return err == nil && st.Enabled
}

// SetEnabled 打开或关闭一个环境的个人记忆（管理员在记忆管理页上操作）。关掉只是不用：已有的记忆不删。
func (s *Service) SetEnabled(ctx context.Context, scope inventory.Scope, on bool, by string) error {
	if by == "" {
		by = "系统"
	}
	row := settingsRow{ProjectID: scope.ProjectID, Environment: scope.Environment, Enabled: on, UpdatedBy: by, UpdatedAt: s.now()}
	return s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "project_id"}, {Name: "environment"}},
		DoUpdates: clause.AssignmentColumns([]string{"enabled", "updated_by", "updated_at"}),
	}).Create(&row).Error
}

// ---------- 写入 ----------

// Source 是一条记忆的出处。
type Source struct {
	Kind             string // SourceConversation 等
	ConversationID   uint
	MessageID        uint
	ConversationKind string // chat 是个人会话
	OwnerID          *uint  // 个人会话的主人：原文链接只有本人能开
	Note             string // 主动记忆时人的原话、故障编号
}

// NewMemory 是要写的一条记忆。
type NewMemory struct {
	// Space 是写进谁的、哪个环境的记忆。
	Space Space
	// Common 为 true 表示项目通用（环境字段存空）。只有人在记忆管理页上能写项目通用的记忆；
	// Agent 和整理员只写会话所在的环境（在 A 环境学到的只写进 A）。
	Common        bool
	Kind          string
	Content       string
	Author        string
	AuthorName    string
	UserRequested bool // 人在对话里让它记住的：立刻生效，权重和纠正一样
	Candidate     bool // 进候选（Agent 自己记的）
	Source        Source
	Evidence      []EvidenceRef
}

// WriteResult 是写入的结果。
type WriteResult struct {
	Memory *Memory
	// Existing 为 true 表示同一句话已经记过了：没有新建，只把原来那条的“最后证实”更新到现在（候选被人要求记住时转成有效）。
	Existing bool
}

// Write 写一条记忆：先过 Check（像凭据、像指令的拒绝），人删过的同一句话 Agent 不能再记回来，
// 已经有同一句话时不重复记，只更新证实时间。写完按条数上限清理。
func (s *Service) Write(ctx context.Context, in NewMemory) (*WriteResult, error) {
	content, err := Check(in.Content)
	if err != nil {
		return nil, err
	}
	kind := strings.TrimSpace(in.Kind)
	if !validKinds[kind] {
		kind = KindContext
	}
	if in.Space.OwnerID == 0 {
		return nil, ErrNoOwner
	}
	owner := in.Space.OwnerID
	env := in.Space.Environment
	// 偏好、习惯对他所有环境生效，但只限出自他本人的：人写的、他要求记住的（内容核对过）、整理员从他的话里整理的。
	// Agent 自己记的候选先只落当前环境（被带偏的一句话不能一下子对所有环境生效）。
	if in.Common || (crossEnvKinds[kind] && (in.Author != AuthorAgent || in.UserRequested)) {
		env = ""
	}
	human := in.Author == AuthorHuman
	hash := fingerprint(content)
	now := s.now()

	var out *WriteResult
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var tomb Tombstone
		err := tx.Where("project_id = ? AND environment = ? AND owner_id = ? AND hash = ?", in.Space.ProjectID, env, owner, hash).Take(&tomb).Error
		switch {
		case err == nil && !human && !in.UserRequested:
			return ErrDeletedBefore
		case err == nil:
			// 人自己又写了一次：以人为准，去掉指纹
			if err := tx.Delete(&tomb).Error; err != nil {
				return err
			}
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}

		// 同一句话已经记过（没被推翻）：不重复记
		var same []Memory
		if err := tx.Where("project_id = ? AND environment = ? AND owner_id = ? AND status <> ?", in.Space.ProjectID, env, owner, StatusOverturned).
			Find(&same).Error; err != nil {
			return err
		}
		for i := range same {
			if fingerprint(same[i].Content) != hash {
				continue
			}
			m := &same[i]
			updates := map[string]any{"confirmed_at": now, "updated_at": now}
			if !in.Candidate && m.Status == StatusCandidate {
				updates["status"] = StatusActive
			}
			if w := weightFor(in); w > m.Weight {
				updates["weight"] = w
			}
			if in.UserRequested {
				updates["user_requested"] = true
			}
			if err := tx.Model(m).Updates(updates).Error; err != nil {
				return err
			}
			if err := tx.First(m, m.ID).Error; err != nil {
				return err
			}
			out = &WriteResult{Memory: m, Existing: true}
			return nil
		}

		m := &Memory{
			ProjectID: in.Space.ProjectID, Environment: env, OwnerID: owner, OwnerName: in.Space.OwnerName, Kind: kind, Content: content,
			Status: StatusActive, Weight: weightFor(in), Author: in.Author, AuthorName: in.AuthorName,
			UserRequested: in.UserRequested, SourceKind: in.Source.Kind, SourceConversationKind: in.Source.ConversationKind,
			SourceOwnerID: in.Source.OwnerID, SourceNote: clipRunes(strings.TrimSpace(in.Source.Note), 500),
			Evidence: in.Evidence, ConfirmedAt: now, CreatedAt: now, UpdatedAt: now,
			// 人在记忆管理页上写的项目通用记忆不用整理员再看；纠正、人要求记住的、候选都要看一次
			Consolidated: in.Common,
		}
		if m.Evidence == nil {
			m.Evidence = []EvidenceRef{}
		}
		if in.Candidate {
			m.Status = StatusCandidate
		}
		if in.Source.ConversationID != 0 {
			id := in.Source.ConversationID
			m.SourceConversationID = &id
		}
		if in.Source.MessageID != 0 {
			id := in.Source.MessageID
			m.SourceMessageID = &id
		}
		if err := tx.Create(m).Error; err != nil {
			return fmt.Errorf("保存记忆失败: %w", err)
		}
		out = &WriteResult{Memory: m}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !out.Existing {
		if err := s.Prune(ctx, Space{Scope: inventory.Scope{ProjectID: in.Space.ProjectID, Environment: env}, OwnerID: owner}); err != nil {
			return out, err
		}
	}
	return out, nil
}

// DeletedBefore 判断同一句话是不是被他删过（还留着指纹）：整理员改写候选、合并出的新内容也不能是删过的话。
func (s *Service) DeletedBefore(ctx context.Context, sp Space, content string) (bool, error) {
	var n int64
	err := s.db.WithContext(ctx).Model(&Tombstone{}).
		Where("project_id = ? AND environment IN (?, '') AND owner_id = ? AND hash = ?", sp.ProjectID, sp.Environment, sp.OwnerID, fingerprint(content)).
		Count(&n).Error
	return n > 0, err
}

// weightFor 是新记忆的权重。
func weightFor(in NewMemory) float64 {
	switch {
	case in.Candidate:
		return WeightCandidate
	case in.Author == AuthorHuman || in.UserRequested || in.Kind == KindCorrection:
		return WeightHuman
	default:
		return WeightAgent
	}
}

// ---------- 读取 ----------

// visible 是一个人在一个环境里能用的记忆：他自己的，这个环境的加上项目通用的。别人的记忆永远不在里面。
func (s *Service) visible(tx *gorm.DB, sp Space) *gorm.DB {
	return tx.Where("project_id = ? AND owner_id = ? AND (environment = ? OR environment = '')",
		sp.ProjectID, sp.OwnerID, sp.Environment)
}

// Index 返回放进提示词小索引的候选：这个环境和项目通用的有效、降权记忆，固定的在前，其余按现在的权重从高到低，最多 limit 条。
// 最终放几条由调用方按 token 预算截断（chat 包）。
func (s *Service) Index(ctx context.Context, sp Space, limit int) ([]Memory, error) {
	if sp.OwnerID == 0 {
		return nil, nil
	}
	var list []Memory
	if err := s.visible(s.db.WithContext(ctx), sp).Where("status IN ?", []string{StatusActive, StatusDemoted}).
		Find(&list).Error; err != nil {
		return nil, fmt.Errorf("读取个人记忆失败: %w", err)
	}
	now := s.now()
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Pinned != list[j].Pinned {
			return list[i].Pinned
		}
		wi, wj := list[i].EffectiveWeight(now, s.cfg.HalfLife), list[j].EffectiveWeight(now, s.cfg.HalfLife)
		if wi != wj {
			return wi > wj
		}
		// 权重一样时：这个环境的比项目通用的具体，排前面；再按最近证实、后记的在前
		if (list[i].Environment == "") != (list[j].Environment == "") {
			return list[i].Environment != ""
		}
		if !list[i].ConfirmedAt.Equal(list[j].ConfirmedAt) {
			return list[i].ConfirmedAt.After(list[j].ConfirmedAt)
		}
		return list[i].ID > list[j].ID
	})
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

// Search 按关键词查这个环境（和项目通用）的有效、降权记忆，最多 limit 条。
func (s *Service) Search(ctx context.Context, sp Space, query string, limit int) ([]Hit, error) {
	if sp.OwnerID == 0 {
		return nil, nil
	}
	var list []Memory
	if err := s.visible(s.db.WithContext(ctx), sp).Where("status IN ?", []string{StatusActive, StatusDemoted}).
		Find(&list).Error; err != nil {
		return nil, fmt.Errorf("查个人记忆失败: %w", err)
	}
	return rank(list, query, limit, s.now(), s.cfg.HalfLife), nil
}

// Lookup 按编号取这个人在这个环境能用的记忆（答复里引用了 [M12] 时用）：别人的、别的环境的、不算数的（候选、被推翻）、
// 删掉的都不返回。
func (s *Service) Lookup(ctx context.Context, sp Space, ids []uint) ([]Memory, error) {
	if len(ids) == 0 || sp.OwnerID == 0 {
		return nil, nil
	}
	var list []Memory
	if err := s.visible(s.db.WithContext(ctx), sp).Where("id IN ? AND status IN ?", ids, []string{StatusActive, StatusDemoted}).
		Find(&list).Error; err != nil {
		return nil, fmt.Errorf("读取个人记忆失败: %w", err)
	}
	return list, nil
}

// Filter 是记忆管理页的筛选条件。
type Filter struct {
	// Space 是谁的、哪个环境的记忆（管理员看别人的时候是那个人的）。
	Space    Space
	Statuses []string // 空表示全部
	Query    string
	Limit    int
}

// List 列出一个人的记忆（记忆管理页）：这个环境和项目通用的，按状态筛选、按关键词查。
func (s *Service) List(ctx context.Context, f Filter) ([]Memory, error) {
	q := s.visible(s.db.WithContext(ctx), f.Space)
	if len(f.Statuses) > 0 {
		q = q.Where("status IN ?", f.Statuses)
	}
	var list []Memory
	if err := q.Order("pinned DESC, confirmed_at DESC, id DESC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("读取个人记忆失败: %w", err)
	}
	if strings.TrimSpace(f.Query) != "" {
		hits := rank(list, f.Query, f.Limit, s.now(), s.cfg.HalfLife)
		list = list[:0]
		for _, h := range hits {
			list = append(list, h.Memory)
		}
	}
	if f.Limit > 0 && len(list) > f.Limit {
		list = list[:f.Limit]
	}
	return list, nil
}

// Owner 是在一个环境里有记忆的一个人：管理员只看得到人名和条数，看不到内容（严格互不可见）。
type Owner struct {
	OwnerID   uint   `json:"owner_id"`
	OwnerName string `json:"owner_name"`
	Count     int    `json:"count"`
}

// Owners 列出在这个环境（含项目通用）有记忆的人和各有几条（不含被推翻的）。只给管理员的查看用，看不到内容。
func (s *Service) Owners(ctx context.Context, scope inventory.Scope) ([]Owner, error) {
	var out []Owner
	err := s.db.WithContext(ctx).Model(&Memory{}).
		Select("owner_id, max(owner_name) AS owner_name, count(*) AS count").
		Where("project_id = ? AND (environment = ? OR environment = '') AND status <> ?", scope.ProjectID, scope.Environment, StatusOverturned).
		Group("owner_id").Order("owner_id").Scan(&out).Error
	return out, err
}

// Get 取一条记忆（必须是这个项目的）。
func (s *Service) Get(ctx context.Context, projectID string, id uint) (*Memory, error) {
	var m Memory
	err := s.db.WithContext(ctx).Where("project_id = ?", projectID).Take(&m, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// Owned 取一条属于 ownerID 的记忆：别人的当作不存在（只有本人能改自己的记忆）。
func (s *Service) Owned(ctx context.Context, projectID string, ownerID, id uint) (*Memory, error) {
	m, err := s.Get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if ownerID == 0 || m.OwnerID != ownerID {
		return nil, ErrNotFound
	}
	return m, nil
}

// ByMessages 取出处是这些消息的记忆（对话里显示“收到纠正”“记住了”的小字提示用），按消息编号分组。
func (s *Service) ByMessages(ctx context.Context, projectID string, messageIDs []uint) (map[uint][]Memory, error) {
	out := map[uint][]Memory{}
	if len(messageIDs) == 0 {
		return out, nil
	}
	var list []Memory
	if err := s.db.WithContext(ctx).Where("project_id = ? AND source_message_id IN ?", projectID, messageIDs).
		Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	for _, m := range list {
		out[*m.SourceMessageID] = append(out[*m.SourceMessageID], m)
	}
	return out, nil
}

// ---------- 人在记忆管理页上的操作 ----------

// Edit 是人改一条记忆。
type Edit struct {
	Content *string
	Kind    *string
	Pinned  *bool
}

// Update 改一条记忆的内容、类型或固定。人改过就算人证实过：权重升到人的权重、证实时间更新。
func (s *Service) Update(ctx context.Context, projectID string, ownerID, id uint, e Edit, by string) (*Memory, error) {
	m, err := s.Owned(ctx, projectID, ownerID, id)
	if err != nil {
		return nil, err
	}
	updates := map[string]any{"updated_at": s.now()}
	if e.Content != nil || e.Kind != nil {
		if e.Content != nil {
			content, err := Check(*e.Content)
			if err != nil {
				return nil, err
			}
			updates["content"] = content
		}
		if e.Kind != nil {
			if !validKinds[*e.Kind] {
				return nil, fmt.Errorf("%w：不认识的类型 %q", ErrRejected, *e.Kind)
			}
			updates["kind"] = *e.Kind
		}
		updates["confirmed_at"] = s.now()
		updates["status_by"] = by
		if m.Weight < WeightHuman {
			updates["weight"] = WeightHuman
		}
	}
	if e.Pinned != nil {
		updates["pinned"] = *e.Pinned
	}
	if err := s.db.WithContext(ctx).Model(m).Updates(updates).Error; err != nil {
		return nil, err
	}
	return s.Get(ctx, projectID, id)
}

// Adopt 把一条候选转成有效（人觉得它对，不用等整理）。
func (s *Service) Adopt(ctx context.Context, projectID string, ownerID, id uint, by string) (*Memory, error) {
	m, err := s.Owned(ctx, projectID, ownerID, id)
	if err != nil {
		return nil, err
	}
	if m.Status != StatusCandidate {
		return m, nil
	}
	now := s.now()
	if err := s.db.WithContext(ctx).Model(m).Updates(map[string]any{
		"status": StatusActive, "weight": WeightHuman, "confirmed_at": now, "updated_at": now, "status_by": by,
	}).Error; err != nil {
		return nil, err
	}
	return s.Get(ctx, projectID, id)
}

// MarkWrong 人标“这条不对”：推翻它（不进提示词、留着可查、30 天后清理）。
func (s *Service) MarkWrong(ctx context.Context, projectID string, ownerID, id uint, reason, by string) (*Memory, error) {
	m, err := s.Owned(ctx, projectID, ownerID, id)
	if err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "人标了“这条不对”"
	}
	now := s.now()
	if err := s.db.WithContext(ctx).Model(m).Updates(map[string]any{
		"status": StatusOverturned, "status_reason": clipRunes(reason, 300), "status_by": by, "status_at": now, "updated_at": now,
	}).Error; err != nil {
		return nil, err
	}
	return s.Get(ctx, projectID, id)
}

// Delete 删掉一条记忆，立刻删、不留原文，只留内容指纹（30 天），免得整理员又从别的材料里把同一句话记回来。
// 对话里小字提示上的“撤销”也走这里。
func (s *Service) Delete(ctx context.Context, projectID string, ownerID, id uint) (*Memory, error) {
	m, err := s.Owned(ctx, projectID, ownerID, id)
	if err != nil {
		return nil, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		tomb := Tombstone{ProjectID: m.ProjectID, Environment: m.Environment, OwnerID: m.OwnerID, Hash: fingerprint(m.Content), CreatedAt: s.now()}
		if err := tx.Create(&tomb).Error; err != nil {
			return err
		}
		// 合并进它的旧记忆指向它，一起删掉（它们的内容已经在这一条里）
		if err := tx.Where("merged_into = ?", m.ID).Delete(&Memory{}).Error; err != nil {
			return err
		}
		return tx.Delete(m).Error
	})
	if err != nil {
		return nil, fmt.Errorf("删除记忆失败: %w", err)
	}
	return m, nil
}

// ---------- 遗忘 ----------

// Prune 清理一个人在一个环境的记忆：被推翻超过 30 天的、整理员看过却没留下的旧候选、过期的指纹；
// 条数超过上限时删掉权重最低的（固定的不删）。
func (s *Service) Prune(ctx context.Context, sp Space) error {
	now := s.now()
	db := s.db.WithContext(ctx)
	where := "project_id = ? AND environment = ? AND owner_id = ?"
	if err := db.Where(where+" AND status = ? AND status_at < ?", sp.ProjectID, sp.Environment, sp.OwnerID, StatusOverturned,
		now.Add(-s.cfg.OverturnedKeep)).Delete(&Memory{}).Error; err != nil {
		return err
	}
	if err := db.Where(where+" AND status = ? AND consolidated AND created_at < ?", sp.ProjectID, sp.Environment, sp.OwnerID,
		StatusCandidate, now.Add(-s.cfg.CandidateKeep)).Delete(&Memory{}).Error; err != nil {
		return err
	}
	if err := db.Where(where+" AND created_at < ?", sp.ProjectID, sp.Environment, sp.OwnerID, now.Add(-s.cfg.OverturnedKeep)).
		Delete(&Tombstone{}).Error; err != nil {
		return err
	}
	var list []Memory
	if err := db.Where(where+" AND status <> ?", sp.ProjectID, sp.Environment, sp.OwnerID, StatusOverturned).Find(&list).Error; err != nil {
		return err
	}
	if len(list) <= s.cfg.MaxPerEnv {
		return nil
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Pinned != list[j].Pinned {
			return !list[i].Pinned // 固定的排最后，最后才轮到
		}
		return list[i].EffectiveWeight(now, s.cfg.HalfLife) < list[j].EffectiveWeight(now, s.cfg.HalfLife)
	})
	var drop []uint
	for _, m := range list[:len(list)-s.cfg.MaxPerEnv] {
		if m.Pinned {
			break
		}
		drop = append(drop, m.ID)
	}
	if len(drop) == 0 {
		return nil
	}
	return db.Where("id IN ?", drop).Delete(&Memory{}).Error
}

// ---------- 整理日志 ----------

// Runs 列出一个人在一个环境最近的整理日志（不带每条改动的明细）。
func (s *Service) Runs(ctx context.Context, sp Space, limit int) ([]Run, error) {
	if limit <= 0 {
		limit = 30
	}
	var list []Run
	err := s.db.WithContext(ctx).Omit("details").
		Where("project_id = ? AND environment = ? AND owner_id = ?", sp.ProjectID, sp.Environment, sp.OwnerID).
		Order("id DESC").Limit(limit).Find(&list).Error
	return list, err
}

// GetRun 取一次整理（带明细），必须是这个项目的。
func (s *Service) GetRun(ctx context.Context, projectID string, id uint) (*Run, error) {
	var r Run
	err := s.db.WithContext(ctx).Where("project_id = ?", projectID).Take(&r, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &r, err
}

// unseenWindow 是“昨晚整理了记忆”提示最多提示多久以前的整理：太久以前的就不提了。
const unseenWindow = 36 * time.Hour

// TakeUnseenRun 取这个人还没看过的、最近一次有改动的整理（第二天第一次对话开头提示一次），并记下已看过。没有时返回 nil。
func (s *Service) TakeUnseenRun(ctx context.Context, sp Space) (*Run, error) {
	if sp.OwnerID == 0 {
		return nil, nil
	}
	var run Run
	err := s.db.WithContext(ctx).Omit("details").
		Where("project_id = ? AND environment = ? AND owner_id = ? AND status IN ? AND started_at > ? AND (added + merged + overturned + demoted) > 0",
			sp.ProjectID, sp.Environment, sp.OwnerID, []string{RunDone, RunLimit}, s.now().Add(-unseenWindow)).
		Order("id DESC").Take(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	row := seenRow{OwnerID: sp.OwnerID, ProjectID: sp.ProjectID, Environment: sp.Environment, RunID: run.ID}
	res := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "owner_id"}, {Name: "project_id"}, {Name: "environment"}},
		DoUpdates: clause.AssignmentColumns([]string{"run_id"}),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "user_memory_seen.run_id < ?", Vars: []any{run.ID}}}},
	}).Create(&row)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 { // 已经看过这一次了
		return nil, nil
	}
	return &run, nil
}

// clipRunes 截到 n 个字。
func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

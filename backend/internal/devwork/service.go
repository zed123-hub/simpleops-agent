package devwork

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// 本文件是开发单和阶段的管理：新建、修改、删除，阶段的人工编辑、定稿、重新打开。
// 起草见 generate.go，合并进开发资料见 publish.go，开发资料的类别结构见 layout.go。

// 错误。接口层按它们换成 HTTP 状态码。
var (
	ErrNotFound = errors.New("开发单或阶段不存在")
	ErrInvalid  = errors.New("填写的内容不对")
	ErrState    = errors.New("现在不能这样做")
	ErrBusy     = errors.New("Agent 正在起草")
	ErrConflict = errors.New("内容已经被别人更新")
	ErrBudget   = errors.New("开发单的 token 已经用完")
)

// ConfirmError 表示定稿前有需要人确认的问题（还有参数待确认、检查出错误、和前面阶段对不上）。
// 页面显示这些问题，人确认后带上 accept_issues 再定稿一次。
type ConfirmError struct {
	Pending    int      // 待确认的参数个数
	Errors     []string // 检查出的错误（含违反组织约束）
	Mismatches []string // 和前面阶段、需求对不上的地方（跨阶段一致性检查的警告）
}

func (e *ConfirmError) Error() string {
	var parts []string
	if e.Pending > 0 {
		parts = append(parts, fmt.Sprintf("还有 %d 个参数待确认", e.Pending))
	}
	if len(e.Errors) > 0 {
		parts = append(parts, fmt.Sprintf("检查出 %d 个错误", len(e.Errors)))
	}
	if len(e.Mismatches) > 0 {
		parts = append(parts, fmt.Sprintf("有 %d 处和前面阶段对不上", len(e.Mismatches)))
	}
	return strings.Join(parts, "，") + "，确认仍然定稿吗？"
}

// Asker 在新会话里让 Agent 起草（chat.Service 提供）。
type Asker interface {
	CreateDevWorkConversation(ctx context.Context, scope inventory.Scope, title string) (*chat.Conversation, error)
	AskWithLimits(ctx context.Context, conversationID uint, question string, sink event.Sink, limits agent.Limits) (*chat.Message, error)
	Stop(ctx context.Context, a chat.Actor, conversationID uint) error
	DeleteDevWorkConversations(ctx context.Context, ids []uint) (int, error)
	// UsesLocalModel 表示这个会话会用本地模型：不按时长掐断、不限 token，只提醒（agent.WithTimeLimit）。
	UsesLocalModel(ctx context.Context, conversationID uint) bool
}

// Knowledge 是自家知识库（knowledge.Platform 经知识库平台的接口提供）：读范本和现状、按类别列出开发资料、合并定稿。
type Knowledge interface {
	GetDocument(ctx context.Context, docID uint) (*kbapi.DocumentView, error)
	CreateDocument(ctx context.Context, in kbapi.DocumentInput) (*kbapi.SaveResult, error)
	SaveContent(ctx context.Context, docID uint, in kbapi.ContentInput) (*kbapi.SaveResult, error)
	ListDocuments(ctx context.Context, f kbapi.ListFilter) ([]kbapi.DocumentSummary, error)
	ListVersions(ctx context.Context, docID uint) ([]kbapi.Version, error)
	ListFolders(ctx context.Context, lib kbapi.Library) ([]kbapi.Folder, error)
	CreateFolder(ctx context.Context, lib kbapi.Library, parentID *uint, name, by string) (*kbapi.Folder, error)
	RenameFolder(ctx context.Context, id uint, name string) (*kbapi.Folder, error)
}

// Limits 是每次起草的上限（起草在后台跑，没人盯着 Agent 查环境，必须有上限）。
type Limits struct {
	MaxIterations  int
	MaxTokens      int
	TimeoutMinutes int
}

// DefaultLimits 是每次起草的默认上限。起草一份文档要带上需求、范本和前面阶段的定稿，再查几轮环境，
// 比一次故障调查的输入长得多，所以 token 给得比故障调查（默认 8 万）宽一些；轮数给得少一些，
// 起草主要是写，不是查。整张开发单还可以另设 token 上限。
var DefaultLimits = Limits{MaxIterations: 10, MaxTokens: 150000, TimeoutMinutes: 15}

// Config 是开发助手的设置。
type Config struct {
	Limits Limits
	Queue  jobs.Queue // 起草排进后台队列（服务重启不丢；单独一个处理器，不挡故障调查）
}

// Service 是运维开发助手。
type Service struct {
	db        *gorm.DB
	inventory *inventory.Inventory
	asker     Asker
	knowledge Knowledge
	sources   SourceReader // 发布时读起草答复的来源（可以为空）
	cfg       Config
	worker    *jobs.Worker
	now       func() time.Time
}

// NewService 创建开发助手。
func NewService(db *gorm.DB, inv *inventory.Inventory, asker Asker, knowledge Knowledge, cfg Config) *Service {
	if cfg.Limits.MaxIterations <= 0 {
		cfg.Limits.MaxIterations = DefaultLimits.MaxIterations
	}
	if cfg.Limits.MaxTokens <= 0 {
		cfg.Limits.MaxTokens = DefaultLimits.MaxTokens
	}
	if cfg.Limits.TimeoutMinutes <= 0 {
		cfg.Limits.TimeoutMinutes = DefaultLimits.TimeoutMinutes
	}
	s := &Service{db: db, inventory: inv, asker: asker, knowledge: knowledge, cfg: cfg, now: time.Now}
	if cfg.Queue != nil {
		s.worker = &jobs.Worker{Name: "开发助手", Queue: cfg.Queue, Handlers: map[string]jobs.Handler{jobGenerate: s.handleGenerate}}
	}
	return s
}

// Start 启动起草的后台处理器，并把服务重启前中断的起草标出来。
func (s *Service) Start(ctx context.Context) {
	if n, err := s.recoverInterrupted(ctx); err != nil {
		log.Printf("开发助手：检查中断的起草失败：%v", err)
	} else if n > 0 {
		log.Printf("开发助手：%d 个阶段的起草在服务重启时中断了，已标出", n)
	}
	if s.worker != nil {
		s.worker.Start(ctx)
	}
}

// DefaultLimits 返回每次起草的上限（页面上显示）。
func (s *Service) DefaultLimits() Limits { return s.cfg.Limits }

// ---- 开发单 ----

// StageInput 是新建 / 修改开发单时的一个阶段。ID 为 0 表示新加的阶段。
// Category、TargetDocID、TargetName 是合并到哪一篇开发资料（见 Stage 的同名字段）。
type StageInput struct {
	ID             uint   `json:"id"`
	Name           string `json:"name"`
	Kind           string `json:"kind"`
	TemplateDocIDs []uint `json:"template_doc_ids"`
	Category       string `json:"category"`
	TargetDocID    *uint  `json:"target_doc_id"`
	TargetName     string `json:"target_name"`
}

// WorkInput 是新建 / 修改开发单时填写的内容。
type WorkInput struct {
	Name        string       `json:"name"`
	Requirement string       `json:"requirement"`
	Platform    string       `json:"platform"`
	Focus       []string     `json:"focus"`
	Owner       string       `json:"owner"`
	TokenLimit  int64        `json:"token_limit"`
	Stages      []StageInput `json:"stages"`
}

// WorkSummary 是开发单列表里的一行：开发单和各阶段的进度。
type WorkSummary struct {
	Work
	Stages []StageBrief `json:"stages"`
}

// StageBrief 是列表里显示的阶段进度。
type StageBrief struct {
	ID      uint   `json:"id"`
	Seq     int    `json:"seq"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Status  string `json:"status"`
	Stale   bool   `json:"stale"`
	Version int    `json:"version"`
}

// WorkDetail 是打开一张开发单看到的内容。
type WorkDetail struct {
	Work
	Stages []StageView `json:"stages"`
}

// StageView 是开发单详情里的一个阶段：阶段本身和当前版本的概况。
type StageView struct {
	Stage
	// CategoryName 是类别的名字（类别已经从结构里删掉时为空）；TargetPath 是合并到的位置，例如“开发资料/01-概要设计/网络概要设计”
	CategoryName string `json:"category_name"`
	TargetPath   string `json:"target_path"`
	CanDraft     bool   `json:"can_draft"`              // 前面的阶段都定稿了，可以起草
	BlockReason  string `json:"block_reason,omitempty"` // 不能起草的原因
	Pending      int    `json:"pending"`                // 当前版本待确认的参数个数
	Errors       int    `json:"errors"`                 // 当前版本检查出的错误个数
	Warnings     int    `json:"warnings"`
}

// List 列出一个项目环境的开发单，最近更新的在前。
func (s *Service) List(ctx context.Context, scope inventory.Scope) ([]WorkSummary, error) {
	var works []Work
	if err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment).
		Order("updated_at DESC, id DESC").Find(&works).Error; err != nil {
		return nil, err
	}
	out := make([]WorkSummary, 0, len(works))
	if len(works) == 0 {
		return out, nil
	}
	ids := make([]uint, len(works))
	for i, w := range works {
		ids[i] = w.ID
	}
	var stages []Stage
	if err := s.db.WithContext(ctx).Where("work_id IN ?", ids).Order("work_id, seq").Find(&stages).Error; err != nil {
		return nil, err
	}
	byWork := map[uint][]StageBrief{}
	for _, st := range stages {
		byWork[st.WorkID] = append(byWork[st.WorkID], StageBrief{ID: st.ID, Seq: st.Seq, Name: st.Name, Kind: st.Kind,
			Status: st.Status, Stale: st.Stale, Version: st.CurrentVersion})
	}
	for _, w := range works {
		out = append(out, WorkSummary{Work: w, Stages: append([]StageBrief{}, byWork[w.ID]...)})
	}
	return out, nil
}

// Get 打开一张开发单。
func (s *Service) Get(ctx context.Context, id uint) (*WorkDetail, error) {
	w, err := s.getWork(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	stages, err := s.stages(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	cc, err := s.newCheckContext(ctx, s.db, w, stages)
	if err != nil {
		return nil, err
	}
	layout, err := s.GetLayout(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	d := &WorkDetail{Work: *w}
	for i := range stages {
		view := StageView{Stage: stages[i]}
		view.CategoryName, view.TargetPath = targetPath(layout, w, &stages[i])
		view.CanDraft, view.BlockReason = draftable(stages, i)
		if a := cc.current[stages[i].ID]; a != nil {
			view.Pending = countPending(a.Params)
			for _, c := range mergeChecks(a.Checks, cc.live(i, a)) {
				switch c.Level {
				case LevelError:
					view.Errors++
				case LevelWarn:
					view.Warnings++
				}
			}
		}
		d.Stages = append(d.Stages, view)
	}
	return d, nil
}

// draftable 判断第 i 个阶段现在能不能起草：前面的阶段都已定稿、没有“需要更新”，自己不在起草中、没定稿。
func draftable(stages []Stage, i int) (bool, string) {
	st := stages[i]
	if st.Kind == KindCode {
		return false, "自动化代码阶段在下一版提供"
	}
	switch st.Status {
	case StageDrafting:
		return false, "Agent 正在起草"
	case StageFinal:
		return false, "已定稿，要修改先重新打开"
	}
	for _, prev := range stages[:i] {
		if prev.Status != StageFinal {
			return false, fmt.Sprintf("先定稿阶段 %d「%s」", prev.Seq, prev.Name)
		}
		if prev.Stale {
			return false, fmt.Sprintf("阶段 %d「%s」需要更新，先处理它", prev.Seq, prev.Name)
		}
	}
	return true, ""
}

// Create 新建开发单。没填阶段时按开发资料的类别各建一个阶段（layout.go）。
func (s *Service) Create(ctx context.Context, scope inventory.Scope, in WorkInput, by string) (*WorkDetail, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	layout, err := s.GetLayout(ctx, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	if len(in.Stages) == 0 {
		in.Stages = layout.DefaultStages()
	}
	w := &Work{ProjectID: scope.ProjectID, Environment: scope.Environment, Status: WorkActive, CreatedBy: by, UpdatedBy: by}
	if err := applyWorkInput(w, in, by); err != nil {
		return nil, err
	}
	if err := s.checkTemplates(ctx, w.ProjectID, in.Stages); err != nil {
		return nil, err
	}
	if in.Stages, err = s.checkTargets(ctx, w, layout, in.Stages); err != nil {
		return nil, err
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(w).Error; err != nil {
			return err
		}
		for i, si := range in.Stages {
			st, err := newStage(w.ID, i+1, si)
			if err != nil {
				return err
			}
			if err := tx.Create(st).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, w.ID)
}

// Update 修改开发单：名称、需求、范围、负责人、token 上限，以及阶段（改名、换范本、增删和调整还没开始的阶段）。
// 已经有产物的阶段不能删、不能挪位置（它们总是排在最前面，因为阶段只能按顺序起草）。
func (s *Service) Update(ctx context.Context, id uint, in WorkInput, by string) (*WorkDetail, error) {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		w, err := s.lockWork(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := applyWorkInput(w, in, by); err != nil {
			return err
		}
		if err := s.checkTemplates(ctx, w.ProjectID, in.Stages); err != nil {
			return err
		}
		if err := tx.Select("name", "requirement", "platform", "focus", "owner", "token_limit", "updated_by", "updated_at").
			Updates(w).Error; err != nil {
			return err
		}
		if len(in.Stages) == 0 {
			return nil // 没传阶段：阶段不变
		}
		layout, err := s.loadLayout(ctx, tx, w.ProjectID)
		if err != nil {
			return err
		}
		return s.updateStages(ctx, tx, w, layout, in.Stages)
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// updateStages 按页面传来的阶段列表更新阶段。
func (s *Service) updateStages(ctx context.Context, tx *gorm.DB, w *Work, layout *Layout, inputs []StageInput) error {
	workID := w.ID
	var existing []Stage
	if err := tx.Where("work_id = ?", workID).Order("seq").Find(&existing).Error; err != nil {
		return err
	}
	byID := map[uint]*Stage{}
	var started []uint // 已经开始（有产物或正在起草）的阶段，按顺序
	for i := range existing {
		byID[existing[i].ID] = &existing[i]
		if existing[i].CurrentVersion > 0 || existing[i].Status != StagePending {
			started = append(started, existing[i].ID)
		}
	}
	for i := range inputs { // 已有阶段没传种类：沿用原来的（合并目标要按种类检查）
		if st, ok := byID[inputs[i].ID]; ok && inputs[i].Kind == "" {
			inputs[i].Kind = st.Kind
		}
	}
	inputs, err := s.checkTargets(ctx, w, layout, inputs)
	if err != nil {
		return err
	}
	kept := map[uint]bool{}
	for i, si := range inputs {
		if si.ID == 0 {
			continue
		}
		st, ok := byID[si.ID]
		if !ok {
			return fmt.Errorf("%w：阶段 #%d 不属于这张开发单", ErrInvalid, si.ID)
		}
		if kept[si.ID] {
			return fmt.Errorf("%w：阶段「%s」重复了", ErrInvalid, st.Name)
		}
		kept[si.ID] = true
		if i < len(started) && started[i] != si.ID || i >= len(started) && contains(started, si.ID) {
			return fmt.Errorf("%w：阶段「%s」已经开始了，不能调整它的位置", ErrInvalid, st.Name)
		}
	}
	for _, id := range started {
		if !kept[id] {
			return fmt.Errorf("%w：阶段「%s」已经有内容了，不能删除", ErrInvalid, byID[id].Name)
		}
	}
	// 先把序号挪开，避免和唯一约束 (work_id, seq) 冲突
	if err := tx.Model(&Stage{}).Where("work_id = ?", workID).Update("seq", gorm.Expr("seq + 1000")).Error; err != nil {
		return err
	}
	for _, st := range existing {
		if !kept[st.ID] {
			if err := tx.Delete(&Stage{}, st.ID).Error; err != nil {
				return err
			}
		}
	}
	for i, si := range inputs {
		if si.ID == 0 {
			st, err := newStage(workID, i+1, si)
			if err != nil {
				return err
			}
			if err := tx.Create(st).Error; err != nil {
				return err
			}
			continue
		}
		st := byID[si.ID]
		name := strings.TrimSpace(si.Name)
		if err := checkStageName(name); err != nil {
			return err
		}
		if si.Kind != "" && si.Kind != st.Kind {
			return fmt.Errorf("%w：阶段「%s」的类型不能改", ErrInvalid, st.Name)
		}
		updates := map[string]any{"seq": i + 1, "name": name, "updated_at": time.Now()}
		if st.Status != StageFinal { // 定稿了的阶段范本不再有用，不改
			updates["template_doc_ids"] = jsonIDs(si.TemplateDocIDs)
		}
		if targetChanged(st, si) {
			if st.Status == StageFinal || st.Status == StageDrafting {
				return fmt.Errorf("%w：阶段「%s」%s，不能换合并到的文档；要换先重新打开", ErrInvalid, st.Name, stageStatusText(st.Status))
			}
			updates["category"], updates["target_name"], updates["target_base_version"] = si.Category, si.TargetName, 0
			updates["target_doc_id"] = nullableID(si.TargetDocID)
			if st.CurrentVersion > 0 {
				updates["stale"], updates["stale_reason"] = true,
					"合并到的文档换了：现在的版本是按原来的文档写的，建议重新起草（会读新文档的现状）"
			}
		} else if si.TargetDocID != nil && si.TargetName != st.TargetName {
			updates["target_name"] = si.TargetName // 文档在知识库里改了标题
		}
		if err := tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(updates).Error; err != nil {
			return err
		}
	}
	return nil
}

// Delete 删除开发单、它的阶段、产物和起草会话。正在起草时不能删。已经发布进知识库的文档不动。
func (s *Service) Delete(ctx context.Context, id uint) (*Work, error) {
	w, err := s.getWork(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	stages, err := s.stages(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	for _, st := range stages {
		if st.Status == StageDrafting {
			return nil, fmt.Errorf("%w：阶段「%s」正在起草，先停止再删除", ErrBusy, st.Name)
		}
	}
	convs, err := s.conversationIDs(ctx, id)
	if err != nil {
		return nil, err
	}
	// 阶段、产物随外键一起删掉（ON DELETE CASCADE）
	if err := s.db.WithContext(ctx).Delete(&Work{}, id).Error; err != nil {
		return nil, err
	}
	if len(convs) > 0 && s.asker != nil {
		if _, err := s.asker.DeleteDevWorkConversations(context.WithoutCancel(ctx), convs); err != nil {
			log.Printf("开发单 #%d：删除起草会话失败：%v", id, err)
		}
	}
	return w, nil
}

// conversationIDs 是开发单用过的全部起草会话。
func (s *Service) conversationIDs(ctx context.Context, workID uint) ([]uint, error) {
	var ids []uint
	if err := s.db.WithContext(ctx).Model(&Artifact{}).Where("work_id = ? AND conversation_id IS NOT NULL", workID).
		Distinct().Pluck("conversation_id", &ids).Error; err != nil {
		return nil, err
	}
	var gen []uint
	if err := s.db.WithContext(ctx).Model(&Stage{}).Where("work_id = ? AND gen_conversation_id IS NOT NULL", workID).
		Pluck("gen_conversation_id", &gen).Error; err != nil {
		return nil, err
	}
	for _, id := range gen {
		if !contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// applyWorkInput 校验并填入开发单的基本信息。
func applyWorkInput(w *Work, in WorkInput, by string) error {
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return fmt.Errorf("%w：名称必填，最多 100 个字", ErrInvalid)
	}
	req := strings.TrimSpace(in.Requirement)
	if req == "" {
		return fmt.Errorf("%w：需求说明必填：写清楚要做什么、做到什么程度、有哪些限制", ErrInvalid)
	}
	if utf8.RuneCountInString(req) > 20000 {
		return fmt.Errorf("%w：需求说明最多 20000 个字，更长的资料放进知识库当范本", ErrInvalid)
	}
	platform := strings.TrimSpace(in.Platform)
	if utf8.RuneCountInString(platform) > 200 {
		return fmt.Errorf("%w：目标平台最多 200 个字", ErrInvalid)
	}
	var focus []string
	for _, f := range in.Focus {
		ok := false
		for _, opt := range FocusOptions {
			if opt.ID == f {
				ok = true
			}
		}
		if !ok {
			return fmt.Errorf("%w：不认识的技术范围 %q", ErrInvalid, f)
		}
		if !containsString(focus, f) {
			focus = append(focus, f)
		}
	}
	if in.TokenLimit < 0 {
		return fmt.Errorf("%w：token 上限不能是负数（0 表示不限）", ErrInvalid)
	}
	owner := strings.TrimSpace(in.Owner)
	if owner == "" {
		owner = by
	}
	if utf8.RuneCountInString(owner) > 100 {
		return fmt.Errorf("%w：负责人最多 100 个字", ErrInvalid)
	}
	if focus == nil {
		focus = []string{}
	}
	w.Name, w.Requirement, w.Platform, w.Focus, w.Owner, w.TokenLimit, w.UpdatedBy = name, req, platform, focus, owner, in.TokenLimit, by
	w.UpdatedAt = time.Now()
	return nil
}

// newStage 校验并生成一个新阶段。
func newStage(workID uint, seq int, in StageInput) (*Stage, error) {
	name := strings.TrimSpace(in.Name)
	if err := checkStageName(name); err != nil {
		return nil, err
	}
	switch in.Kind {
	case KindDoc, KindParams:
	case KindCode:
		return nil, fmt.Errorf("%w：自动化代码阶段在下一版提供", ErrInvalid)
	default:
		return nil, fmt.Errorf("%w：阶段「%s」的类型不对（文档 doc 或参数表 params）", ErrInvalid, name)
	}
	ids := in.TemplateDocIDs
	if ids == nil {
		ids = []uint{}
	}
	return &Stage{WorkID: workID, Seq: seq, Name: name, Kind: in.Kind, Status: StagePending, TemplateDocIDs: ids,
		Category: in.Category, TargetDocID: in.TargetDocID, TargetName: in.TargetName}, nil
}

func checkStageName(name string) error {
	if name == "" || utf8.RuneCountInString(name) > 50 {
		return fmt.Errorf("%w：阶段名称必填，最多 50 个字", ErrInvalid)
	}
	return nil
}

// checkTemplates 确认范本文档存在、属于同一个项目（环境库或通用库都可以）、没被删除。
func (s *Service) checkTemplates(ctx context.Context, projectID string, stages []StageInput) error {
	if len(stages) > 12 {
		return fmt.Errorf("%w：阶段最多 12 个", ErrInvalid)
	}
	for _, st := range stages {
		if len(st.TemplateDocIDs) > 10 {
			return fmt.Errorf("%w：每个阶段最多选 10 篇范本", ErrInvalid)
		}
		for _, id := range st.TemplateDocIDs {
			if s.knowledge == nil {
				return fmt.Errorf("%w：没有知识库，不能选范本", ErrInvalid)
			}
			doc, err := s.knowledge.GetDocument(ctx, id)
			if err != nil {
				return fmt.Errorf("%w：范本文档 #%d 不存在或已删除", ErrInvalid, id)
			}
			if doc.ProjectID != projectID {
				return fmt.Errorf("%w：范本文档 #%d 不属于这个项目", ErrInvalid, id)
			}
		}
	}
	return nil
}

// ---- 阶段 ----

// StageDetail 是打开一个阶段看到的内容：阶段、全部版本（不含正文）、当前版本全文。
type StageDetail struct {
	Stage    Stage         `json:"stage"`
	Versions []VersionInfo `json:"versions"`
	Current  *Artifact     `json:"current"`
}

// VersionInfo 是版本列表里的一行。
type VersionInfo struct {
	Version        int       `json:"version"`
	AuthorKind     string    `json:"author_kind"`
	Author         string    `json:"author"`
	Note           string    `json:"note"`
	ConversationID *uint     `json:"conversation_id"`
	InputTokens    int64     `json:"input_tokens"`
	OutputTokens   int64     `json:"output_tokens"`
	CreatedAt      time.Time `json:"created_at"`
}

// GetStage 打开开发单的一个阶段。
func (s *Service) GetStage(ctx context.Context, workID, stageID uint) (*StageDetail, error) {
	st, err := s.getStage(ctx, s.db, workID, stageID)
	if err != nil {
		return nil, err
	}
	var arts []Artifact
	if err := s.db.WithContext(ctx).Select("version", "author_kind", "author", "note", "conversation_id", "input_tokens", "output_tokens", "created_at").
		Where("stage_id = ?", stageID).Order("version DESC").Find(&arts).Error; err != nil {
		return nil, err
	}
	d := &StageDetail{Stage: *st, Versions: make([]VersionInfo, 0, len(arts))}
	for _, a := range arts {
		d.Versions = append(d.Versions, VersionInfo{Version: a.Version, AuthorKind: a.AuthorKind, Author: a.Author, Note: a.Note,
			ConversationID: a.ConversationID, InputTokens: a.InputTokens, OutputTokens: a.OutputTokens, CreatedAt: a.CreatedAt})
	}
	if st.CurrentVersion > 0 {
		if d.Current, err = s.GetArtifact(ctx, workID, stageID, st.CurrentVersion); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// GetArtifact 读阶段产物的某一版。检查结果里的网络、组织约束、跨阶段一致性按现在的约束和前面阶段重算（checks.go）。
func (s *Service) GetArtifact(ctx context.Context, workID, stageID uint, version int) (*Artifact, error) {
	a, err := s.getArtifact(ctx, s.db, workID, stageID, version)
	if err != nil {
		return nil, err
	}
	if err := s.withLiveChecks(ctx, workID, stageID, a); err != nil {
		return nil, err
	}
	return a, nil
}

// getArtifact 读阶段产物的某一版（只有库里存的检查结果）。
func (s *Service) getArtifact(ctx context.Context, db *gorm.DB, workID, stageID uint, version int) (*Artifact, error) {
	var a Artifact
	err := db.WithContext(ctx).Where("work_id = ? AND stage_id = ? AND version = ?", workID, stageID, version).First(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w：没有第 %d 版", ErrNotFound, version)
	}
	if err != nil {
		return nil, err
	}
	if a.Checks == nil {
		a.Checks = []Check{}
	}
	return &a, nil
}

// EditInput 是人直接编辑保存的内容：文档阶段填 Content，参数表填 Params。
type EditInput struct {
	BaseVersion int        `json:"base_version"` // 在哪一版上改的：不是当前版本时拒绝保存（别人刚保存过）
	Content     string     `json:"content"`
	Params      []ParamRow `json:"params"`
	Note        string     `json:"note"`
}

// SaveEdit 保存人直接编辑的内容，成为新的一版。阶段要能编辑：前面的阶段都已定稿，自己不在起草中、没定稿。
func (s *Service) SaveEdit(ctx context.Context, workID, stageID uint, in EditInput, by string) (*Artifact, error) {
	var saved *Artifact
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := s.lockWork(ctx, tx, workID); err != nil {
			return err
		}
		stages, err := s.stages(ctx, tx, workID)
		if err != nil {
			return err
		}
		i := indexOf(stages, stageID)
		if i < 0 {
			return ErrNotFound
		}
		if ok, reason := draftable(stages, i); !ok {
			return fmt.Errorf("%w：%s", ErrState, reason)
		}
		st := stages[i]
		if in.BaseVersion != st.CurrentVersion {
			return fmt.Errorf("%w：你是在第 %d 版上改的，现在已经是第 %d 版了，刷新后再改", ErrConflict, in.BaseVersion, st.CurrentVersion)
		}
		a := &Artifact{StageID: st.ID, WorkID: workID, Version: st.CurrentVersion + 1, AuthorKind: AuthorHuman, Author: by,
			Note: strings.TrimSpace(in.Note)}
		if utf8.RuneCountInString(a.Note) > 500 {
			return fmt.Errorf("%w：修改说明最多 500 个字", ErrInvalid)
		}
		switch st.Kind {
		case KindParams:
			if len(in.Params) == 0 && strings.TrimSpace(in.Content) != "" {
				in.Params = ParseParamTable(in.Content)
			}
			if len(in.Params) > 2000 {
				return fmt.Errorf("%w：参数表最多 2000 行", ErrInvalid)
			}
			rows, checks := normalizeParams(in.Params, normalizeOptions{Author: by, StageNames: finalNames(stages[:i])})
			a.Kind, a.Params, a.Checks = ArtifactParams, rows, checks
			a.Content = RenderParams(st.Name, rows)
		default:
			content := strings.TrimSpace(in.Content)
			if content == "" {
				return fmt.Errorf("%w：内容不能为空", ErrInvalid)
			}
			if utf8.RuneCountInString(content) > 200000 {
				return fmt.Errorf("%w：内容最多 20 万字", ErrInvalid)
			}
			a.Kind, a.Content, a.Checks = ArtifactDoc, content, []Check{}
		}
		if a.Checks == nil {
			a.Checks = []Check{}
		}
		if err := tx.Create(a).Error; err != nil {
			return err
		}
		if err := tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(map[string]any{
			"current_version": a.Version, "status": StageReview, "stale": false, "stale_reason": "", "last_error": "", "updated_at": s.now(),
		}).Error; err != nil {
			return err
		}
		saved = a
		return touchWork(tx, workID, by)
	})
	if err != nil {
		return nil, err
	}
	if err := s.withLiveChecks(ctx, workID, stageID, saved); err != nil {
		return nil, err
	}
	return saved, nil
}

// StartFromBase 把阶段要合并到的那篇开发资料的现状存成新的一版（算人写的），人直接在上面改，不用 Agent 起草。
// 记下读到的版本号：合并时那篇文档有了更新的版本，就知道之后又有人改过。
func (s *Service) StartFromBase(ctx context.Context, workID, stageID uint, by string) (*Artifact, error) {
	if s.knowledge == nil {
		return nil, fmt.Errorf("%w：没有知识库", ErrState)
	}
	var saved *Artifact
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		w, err := s.lockWork(ctx, tx, workID)
		if err != nil {
			return err
		}
		stages, err := s.stages(ctx, tx, workID)
		if err != nil {
			return err
		}
		i := indexOf(stages, stageID)
		if i < 0 {
			return ErrNotFound
		}
		if ok, reason := draftable(stages, i); !ok {
			return fmt.Errorf("%w：%s", ErrState, reason)
		}
		st := stages[i]
		if st.TargetDocID == nil {
			return fmt.Errorf("%w：阶段「%s」合并到一篇新文档，没有现状可以开始", ErrState, st.Name)
		}
		doc, err := s.knowledge.GetDocument(ctx, *st.TargetDocID)
		if err != nil || doc.Version == nil || doc.ProjectID != w.ProjectID {
			return fmt.Errorf("%w：要合并到的文档 #%d 已删除或读不到，请在开发单设置里重新选", ErrInvalid, *st.TargetDocID)
		}
		content := baseContent(doc.Version.Content, st.Kind)
		a := &Artifact{StageID: st.ID, WorkID: workID, Version: st.CurrentVersion + 1, AuthorKind: AuthorHuman, Author: by,
			Note: fmt.Sprintf("从开发资料「%s」第 %d 版开始", doc.Title, doc.Version.VersionNo)}
		if st.Kind == KindParams {
			rows := ParseParamTable(content)
			if len(rows) == 0 {
				return fmt.Errorf("%w：「%s」里没有找到参数表（分类 | 参数 | 值 | 出处 | 说明），请自己写第一版", ErrInvalid, doc.Title)
			}
			rows, checks := normalizeParams(rows, normalizeOptions{Author: by, StageNames: finalNames(stages[:i]), HasBase: true})
			a.Kind, a.Params, a.Checks, a.Content = ArtifactParams, rows, checks, RenderParams(st.Name, rows)
		} else {
			if strings.TrimSpace(content) == "" {
				return fmt.Errorf("%w：「%s」是空的，请自己写第一版", ErrInvalid, doc.Title)
			}
			a.Kind, a.Content, a.Checks = ArtifactDoc, content, []Check{}
		}
		if a.Checks == nil {
			a.Checks = []Check{}
		}
		if err := tx.Create(a).Error; err != nil {
			return err
		}
		if err := tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(map[string]any{
			"current_version": a.Version, "status": StageReview, "stale": false, "stale_reason": "", "last_error": "",
			"target_base_version": doc.Version.VersionNo, "updated_at": s.now(),
		}).Error; err != nil {
			return err
		}
		saved = a
		return touchWork(tx, workID, by)
	})
	if err != nil {
		return nil, err
	}
	if err := s.withLiveChecks(ctx, workID, stageID, saved); err != nil {
		return nil, err
	}
	return saved, nil
}

// Finalize 定稿阶段的当前版本。前面的阶段要都已定稿；还有待确认的参数、检查出错误、
// 或者和前面阶段对不上时（按现在的约束和前面阶段重算），返回 ConfirmError，人确认后带 acceptIssues 再调一次。
func (s *Service) Finalize(ctx context.Context, workID, stageID uint, acceptIssues bool, by string) (*Stage, error) {
	var out *Stage
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		w, err := s.lockWork(ctx, tx, workID)
		if err != nil {
			return err
		}
		stages, err := s.stages(ctx, tx, workID)
		if err != nil {
			return err
		}
		i := indexOf(stages, stageID)
		if i < 0 {
			return ErrNotFound
		}
		st := stages[i]
		if st.Status != StageReview || st.CurrentVersion == 0 {
			return fmt.Errorf("%w：阶段「%s」现在没有待审阅的版本", ErrState, st.Name)
		}
		for _, prev := range stages[:i] {
			if prev.Status != StageFinal || prev.Stale {
				return fmt.Errorf("%w：先定稿阶段 %d「%s」", ErrState, prev.Seq, prev.Name)
			}
		}
		var a Artifact
		if err := tx.Where("stage_id = ? AND version = ?", st.ID, st.CurrentVersion).First(&a).Error; err != nil {
			return err
		}
		if !acceptIssues {
			cc, err := s.newCheckContext(ctx, tx, w, stages)
			if err != nil {
				return err
			}
			ce := &ConfirmError{Pending: countPending(a.Params)}
			ce.Errors, ce.Mismatches = confirmIssues(mergeChecks(a.Checks, cc.live(i, &a)))
			if ce.Pending > 0 || len(ce.Errors) > 0 || len(ce.Mismatches) > 0 {
				return ce
			}
		}
		now := s.now()
		if err := tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(map[string]any{
			"status": StageFinal, "stale": false, "stale_reason": "", "finalized_by": by, "finalized_at": now, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		st.Status, st.Stale, st.StaleReason, st.FinalizedBy, st.FinalizedAt = StageFinal, false, "", by, &now
		out = &st
		return touchWork(tx, workID, by)
	})
	return out, err
}

// Reopen 重新打开已定稿的阶段（回到待审阅，可以再改、再让 Agent 修改）。
// 后面已经有内容的阶段标“需要更新”，由人决定让 Agent 重写还是保持不变，不自动覆盖。
func (s *Service) Reopen(ctx context.Context, workID, stageID uint, by string) (*Stage, int, error) {
	var (
		out    *Stage
		marked int
	)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		w, err := s.lockWork(ctx, tx, workID)
		if err != nil {
			return err
		}
		stages, err := s.stages(ctx, tx, workID)
		if err != nil {
			return err
		}
		i := indexOf(stages, stageID)
		if i < 0 {
			return ErrNotFound
		}
		st := stages[i]
		if st.Status != StageFinal {
			return fmt.Errorf("%w：阶段「%s」还没定稿，直接改就行", ErrState, st.Name)
		}
		for _, next := range stages[i+1:] {
			if next.Status == StageDrafting {
				return fmt.Errorf("%w：阶段「%s」正在起草，等它完成或先停止", ErrBusy, next.Name)
			}
		}
		now := s.now()
		if err := tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(map[string]any{
			"status": StageReview, "finalized_by": "", "finalized_at": nil, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		reason := fmt.Sprintf("阶段 %d「%s」定稿后又重新打开修改（%s，%s）", st.Seq, st.Name, by, now.Format("01-02 15:04"))
		res := tx.Model(&Stage{}).Where("work_id = ? AND seq > ? AND current_version > 0", workID, st.Seq).
			Updates(map[string]any{"stale": true, "stale_reason": reason, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		marked = int(res.RowsAffected)
		if w.Status == WorkPublished {
			if err := tx.Model(&Work{}).Where("id = ?", workID).Update("status", WorkActive).Error; err != nil {
				return err
			}
		}
		st.Status, st.FinalizedBy, st.FinalizedAt = StageReview, "", nil
		out = &st
		return touchWork(tx, workID, by)
	})
	return out, marked, err
}

// KeepAsIs 人看过“需要更新”的阶段，认为不用改：去掉标记。
func (s *Service) KeepAsIs(ctx context.Context, workID, stageID uint, by string) (*Stage, error) {
	st, err := s.getStage(ctx, s.db, workID, stageID)
	if err != nil {
		return nil, err
	}
	if !st.Stale {
		return st, nil
	}
	if err := s.db.WithContext(ctx).Model(&Stage{}).Where("id = ?", st.ID).
		Updates(map[string]any{"stale": false, "stale_reason": "", "updated_at": s.now()}).Error; err != nil {
		return nil, err
	}
	st.Stale, st.StaleReason = false, ""
	_ = touchWork(s.db.WithContext(ctx), workID, by)
	return st, nil
}

// ---- 公用 ----

func (s *Service) getWork(ctx context.Context, db *gorm.DB, id uint) (*Work, error) {
	var w Work
	err := db.WithContext(ctx).First(&w, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if w.Focus == nil {
		w.Focus = []string{}
	}
	return &w, nil
}

// lockWork 在事务里锁住开发单（同一张开发单的修改、定稿、起草排队一个一个来）。
func (s *Service) lockWork(ctx context.Context, tx *gorm.DB, id uint) (*Work, error) {
	var w Work
	err := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).First(&w, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &w, err
}

func (s *Service) stages(ctx context.Context, db *gorm.DB, workID uint) ([]Stage, error) {
	var list []Stage
	err := db.WithContext(ctx).Where("work_id = ?", workID).Order("seq").Find(&list).Error
	for i := range list {
		if list[i].TemplateDocIDs == nil {
			list[i].TemplateDocIDs = []uint{}
		}
	}
	return list, err
}

func (s *Service) getStage(ctx context.Context, db *gorm.DB, workID, stageID uint) (*Stage, error) {
	var st Stage
	err := db.WithContext(ctx).Where("id = ? AND work_id = ?", stageID, workID).First(&st).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if st.TemplateDocIDs == nil {
		st.TemplateDocIDs = []uint{}
	}
	return &st, err
}

// currentArtifacts 读各阶段的当前版本（正文、参数和存下来的检查结果：算待确认、错误个数，做跨阶段比对）。
func (s *Service) currentArtifacts(ctx context.Context, db *gorm.DB, stages []Stage) (map[uint]*Artifact, error) {
	out := map[uint]*Artifact{}
	for _, st := range stages {
		if st.CurrentVersion == 0 {
			continue
		}
		var a Artifact
		err := db.WithContext(ctx).Select("id", "stage_id", "version", "kind", "content", "data", "checks").
			Where("stage_id = ? AND version = ?", st.ID, st.CurrentVersion).First(&a).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		if err == nil {
			out[st.ID] = &a
		}
	}
	return out, nil
}

// touchWork 记下开发单最后修改的人和时间（列表按最近更新排序）。
func touchWork(tx *gorm.DB, workID uint, by string) error {
	return tx.Model(&Work{}).Where("id = ?", workID).Updates(map[string]any{"updated_by": by, "updated_at": time.Now()}).Error
}

// finalNames 是一组阶段里已定稿的：序号 → 名称（参数表认“阶段N”出处用）。
func finalNames(stages []Stage) map[int]string {
	out := map[int]string{}
	for _, st := range stages {
		if st.Status == StageFinal {
			out[st.Seq] = st.Name
		}
	}
	return out
}

func indexOf(stages []Stage, id uint) int {
	for i := range stages {
		if stages[i].ID == id {
			return i
		}
	}
	return -1
}

func contains(ids []uint, id uint) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// jsonIDs 把编号列表转成存进 text 列的 JSON（Updates 用 map 时不走 serializer）。
func jsonIDs(ids []uint) string {
	if len(ids) == 0 {
		return "[]"
	}
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

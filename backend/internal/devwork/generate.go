package devwork

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// 本文件是起草和按意见修改：
//
//  1. 页面点“起草”或发修改意见 → 检查能不能起草（前面的阶段都定稿了、token 没用完）→ 阶段标“起草中”，
//     排一个后台任务（服务重启不丢），马上返回；
//  2. 后台处理器取到任务 → 新建一个起草会话（kind = devwork，全队共享，页面上能实时看 Agent 查了什么）→
//     拼好说明（prompt.go）→ 在单次上限内让 Agent 写（只读工具）；
//  3. 写完：文档直接存成新版本；参数表逐行检查出处（params.go）、检查网络参数（netcheck.go）后存成新版本；
//     失败、停止、到达上限都如实记下，已经用掉的 token 照样算进开发单。
//
// 阶段选了合并到已有的开发资料（layout.go）时，起草读那篇文档的现状交给 Agent，让它在现状上改、输出完整文档，
// 并记下读到的版本号：合并时那篇文档有了更新的版本，说明起草后又有人改过（publish.go 会先让人确认）。

// jobGenerate 是后台队列里起草任务的种类。
const jobGenerate = "devwork.generate"

// generatePayload 是起草任务的内容。Token 是阶段 gen_started_at 的微秒数：对不上说明这个任务过期了
// （例如排队时被停止、又重新起草），直接跳过。
type generatePayload struct {
	StageID uint  `json:"stage_id"`
	Token   int64 `json:"token"`
}

const maxInstructionRunes = 2000

// Draft 让 Agent 起草阶段（第一次起草，或者推倒重写）。instruction 是可选的补充要求。
func (s *Service) Draft(ctx context.Context, workID, stageID uint, instruction, by string) (*Stage, error) {
	return s.startGenerate(ctx, workID, stageID, GenDraft, instruction, by)
}

// Revise 让 Agent 按修改意见改当前版本，出新的一版。
func (s *Service) Revise(ctx context.Context, workID, stageID uint, instruction, by string) (*Stage, error) {
	return s.startGenerate(ctx, workID, stageID, GenRevise, instruction, by)
}

func (s *Service) startGenerate(ctx context.Context, workID, stageID uint, mode, instruction, by string) (*Stage, error) {
	instruction = strings.TrimSpace(instruction)
	if mode == GenRevise && instruction == "" {
		return nil, fmt.Errorf("%w：写下修改意见，例如“超时改成 30 秒”“第 3 节按范本拆成两节”", ErrInvalid)
	}
	if utf8.RuneCountInString(instruction) > maxInstructionRunes {
		return nil, fmt.Errorf("%w：要求最多 %d 个字", ErrInvalid, maxInstructionRunes)
	}
	if s.cfg.Queue == nil || s.asker == nil {
		return nil, errors.New("开发助手没有接上后台队列或对话服务")
	}
	var (
		out   *Stage
		token int64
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
		if ok, reason := draftable(stages, i); !ok {
			if stages[i].Status == StageDrafting {
				return fmt.Errorf("%w：%s", ErrBusy, reason)
			}
			return fmt.Errorf("%w：%s", ErrState, reason)
		}
		st := stages[i]
		if mode == GenRevise && st.CurrentVersion == 0 {
			return fmt.Errorf("%w：还没有版本，先起草", ErrState)
		}
		if w.TokenLimit > 0 && w.TokensUsed >= w.TokenLimit {
			return fmt.Errorf("%w：上限 %d，已用 %d。可以在开发单设置里调高上限", ErrBudget, w.TokenLimit, w.TokensUsed)
		}
		now := s.now().Truncate(time.Microsecond) // 数据库只存到微秒，任务里的 Token 要和库里的一致
		token = now.UnixMicro()
		if err := tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(map[string]any{
			"status": StageDrafting, "gen_mode": mode, "gen_instruction": instruction, "gen_by": by,
			"gen_started_at": now, "gen_conversation_id": nil, "last_error": "", "updated_at": now,
		}).Error; err != nil {
			return err
		}
		st.Status, st.GenMode, st.GenInstruction, st.GenBy, st.GenStartedAt, st.GenConversationID, st.LastError =
			StageDrafting, mode, instruction, by, &now, nil, ""
		out = &st
		return touchWork(tx, workID, by)
	})
	if err != nil {
		return nil, err
	}
	if err := s.cfg.Queue.Enqueue(ctx, jobGenerate, generatePayload{StageID: stageID, Token: token},
		jobs.Dedupe(fmt.Sprintf("devwork:%d:%d", stageID, token)), jobs.MaxAttempts(1)); err != nil {
		s.endGeneration(context.WithoutCancel(ctx), out, token, nil, fmt.Errorf("排进后台队列失败：%v", err))
		return nil, fmt.Errorf("排进后台队列失败: %w", err)
	}
	if s.worker != nil {
		s.worker.Wake()
	}
	return out, nil
}

// Stop 停止正在进行的起草。还在排队就直接取消；已经开始就停止 Agent（已用掉的 token 照算，不出新版本）。
func (s *Service) Stop(ctx context.Context, workID, stageID uint, by string) (*Stage, error) {
	st, err := s.getStage(ctx, s.db, workID, stageID)
	if err != nil {
		return nil, err
	}
	if st.Status != StageDrafting || st.GenStartedAt == nil {
		return nil, fmt.Errorf("%w：阶段「%s」没有在起草", ErrState, st.Name)
	}
	if st.GenConversationID == nil {
		// 还没开始：直接取消，队列里的任务取到时发现 Token 对不上就跳过
		s.endGeneration(ctx, st, st.GenStartedAt.UnixMicro(), nil, fmt.Errorf("%s 取消了这次起草", by))
		return s.getStage(ctx, s.db, workID, stageID)
	}
	if err := s.asker.Stop(ctx, chat.SystemActor, *st.GenConversationID); err != nil && !errors.Is(err, chat.ErrNoTurn) {
		return nil, err
	}
	return st, nil
}

// handleGenerate 是后台队列里起草任务的处理函数。
func (s *Service) handleGenerate(ctx context.Context, job *jobs.Job) error {
	var p generatePayload
	if err := job.Decode(&p); err != nil {
		return jobs.Permanent(err)
	}
	var st Stage
	err := s.db.WithContext(ctx).First(&st, p.StageID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil // 开发单已经删了
	}
	if err != nil {
		return err
	}
	if st.Status != StageDrafting || st.GenStartedAt == nil || st.GenStartedAt.UnixMicro() != p.Token {
		return nil // 过期的任务：已经停止、取消，或者又重新起草了
	}
	if st.GenConversationID != nil {
		// 上次执行到一半服务重启了（队列租约过期后又交给我们）：记成中断，不再重跑，免得重复花 token
		s.endGeneration(ctx, &st, p.Token, nil, errors.New("服务重启，这次起草中断了，可以重新起草"))
		return nil
	}
	s.generate(ctx, &st, p.Token)
	return nil
}

// generate 跑完一次起草（出错也会把阶段恢复原状并记下原因）。
func (s *Service) generate(ctx context.Context, st *Stage, token int64) {
	w, err := s.getWork(ctx, s.db, st.WorkID)
	if err != nil {
		s.endGeneration(ctx, st, token, nil, err)
		return
	}
	stages, err := s.stages(ctx, s.db, st.WorkID)
	if err != nil {
		s.endGeneration(ctx, st, token, nil, err)
		return
	}
	i := indexOf(stages, st.ID)
	if i < 0 {
		return
	}
	in, notes, err := s.collect(ctx, w, stages, i)
	if err != nil {
		s.endGeneration(ctx, st, token, nil, err)
		return
	}

	scope := inventory.Scope{ProjectID: w.ProjectID, Environment: w.Environment}
	action := "起草"
	if st.GenMode == GenRevise {
		action = "修改"
	}
	conv, err := s.asker.CreateDevWorkConversation(ctx, scope, fmt.Sprintf("开发单 #%d · %s · %s", w.ID, st.Name, action))
	if err != nil {
		s.endGeneration(ctx, st, token, nil, fmt.Errorf("新建起草会话失败: %w", err))
		return
	}
	res := s.db.WithContext(ctx).Model(&Stage{}).
		Where("id = ? AND status = ? AND gen_started_at = ?", st.ID, StageDrafting, time.UnixMicro(token)).
		Update("gen_conversation_id", conv.ID)
	if res.Error != nil || res.RowsAffected == 0 {
		// 刚才被取消了（或者开发单删了）：不再起草
		_, _ = s.asker.DeleteDevWorkConversations(context.WithoutCancel(ctx), []uint{conv.ID})
		return
	}

	limits := agent.Limits{MaxIterations: s.cfg.Limits.MaxIterations, MaxTokens: s.cfg.Limits.MaxTokens}
	if w.TokenLimit > 0 {
		limits.MaxTokens = int(min(int64(limits.MaxTokens), max(w.TokenLimit-w.TokensUsed, 1)))
	}
	runCtx, cancel := agent.WithTimeLimit(ctx, time.Duration(s.cfg.Limits.TimeoutMinutes)*time.Minute, s.asker.UsesLocalModel(ctx, conv.ID))
	defer cancel()
	reply, runErr := s.asker.AskWithLimits(runCtx, conv.ID, buildPrompt(in), func(event.Event) {}, limits)
	switch {
	case runErr == nil && reply == nil:
		runErr = errors.New("Agent 没有答复")
	case runErr == nil && reply.Error != "":
		runErr = errors.New(reply.Error)
	case runErr == nil && reply.Stopped:
		runErr = errors.New("已停止，没有生成新版本")
	}
	if runErr != nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		runErr = fmt.Errorf("到达时长上限（%d 分钟）还没写完：%w", s.cfg.Limits.TimeoutMinutes, runErr)
	}
	if runErr != nil {
		s.endGeneration(ctx, st, token, reply, runErr)
		return
	}
	s.saveGenerated(ctx, st, token, stages[:i], conv.ID, reply, notes, in.BaseVersion)
}

// collect 准备一次起草的材料：组织约束、前面定稿的阶段、范本和要合并到的那篇开发资料的现状（起草时）或当前版本（修改时）。
// notes 是给人看的提示（例如范本已被删除，这次没用上）。
func (s *Service) collect(ctx context.Context, w *Work, stages []Stage, i int) (promptInput, []Check, error) {
	st := stages[i]
	in := promptInput{Work: w, Stage: &st, StageCount: len(stages), Mode: st.GenMode, Instruction: st.GenInstruction,
		HasBase: st.TargetDocID != nil}
	var notes []Check
	layout, err := s.GetLayout(ctx, w.ProjectID)
	if err != nil {
		return in, nil, fmt.Errorf("读开发资料的类别失败: %w", err)
	}
	_, in.TargetPath = targetPath(layout, w, &st)
	eff, err := s.effectiveConstraints(ctx, s.db, w.ProjectID, w.Environment)
	if err != nil {
		return in, nil, fmt.Errorf("读组织约束失败: %w", err)
	}
	in.Constraints = eff.Text
	for _, prev := range stages[:i] {
		a, err := s.getArtifact(ctx, s.db, w.ID, prev.ID, prev.CurrentVersion)
		if err != nil {
			return in, nil, fmt.Errorf("读阶段「%s」的定稿失败: %w", prev.Name, err)
		}
		in.Prior = append(in.Prior, priorStage{Seq: prev.Seq, Name: prev.Name, Version: prev.CurrentVersion, Content: a.Content})
	}
	if st.GenMode == GenRevise {
		a, err := s.getArtifact(ctx, s.db, w.ID, st.ID, st.CurrentVersion)
		if err != nil {
			return in, nil, fmt.Errorf("读当前版本失败: %w", err)
		}
		in.Current, in.CurrentVer = a.Content, a.Version
		return in, nil, nil
	}
	if st.TargetDocID != nil && s.knowledge != nil {
		doc, err := s.knowledge.GetDocument(ctx, *st.TargetDocID)
		if err != nil || doc.Version == nil || doc.ProjectID != w.ProjectID {
			in.HasBase = false
			notes = append(notes, Check{Level: LevelWarn, Code: "base_missing",
				Message: fmt.Sprintf("要合并到的文档 #%d 已删除或读不到，这次按新文档写；合并时会新建一篇", *st.TargetDocID)})
		} else {
			in.Base, in.BaseVersion = baseContent(doc.Version.Content, st.Kind), doc.Version.VersionNo
			if utf8.RuneCountInString(in.Base) > maxBaseChars {
				notes = append(notes, Check{Level: LevelWarn, Code: "base_truncated",
					Message: fmt.Sprintf("现状文档太长，只交给 Agent 前 %d 个字：后面的部分可能被漏掉，定稿前请对照知识库里的第 %d 版核对", maxBaseChars, in.BaseVersion)})
			}
		}
	}
	for _, id := range st.TemplateDocIDs {
		if s.knowledge == nil {
			break
		}
		doc, err := s.knowledge.GetDocument(ctx, id)
		if err != nil || doc.Version == nil || doc.ProjectID != w.ProjectID {
			notes = append(notes, Check{Level: LevelInfo, Code: "template_missing", Message: fmt.Sprintf("范本文档 #%d 已删除或读不到，这次没用上", id)})
			continue
		}
		in.Templates = append(in.Templates, templateDoc{ID: id, Title: doc.Title, Path: doc.Path, Content: doc.Version.Content})
	}
	return in, notes, nil
}

// saveGenerated 把 Agent 的答复存成新版本。
// baseVersion 是起草时读到的现状文档的版本号（没有现状时为 0），起草（不是按意见修改）成功时记到阶段上。
func (s *Service) saveGenerated(ctx context.Context, st *Stage, token int64, prior []Stage, convID uint, reply *chat.Message, notes []Check, baseVersion int) {
	a := &Artifact{StageID: st.ID, WorkID: st.WorkID, AuthorKind: AuthorAgent, Author: st.GenBy, ConversationID: &convID,
		InputTokens: int64(reply.InputTokens), OutputTokens: int64(reply.OutputTokens)}
	if reply.ID != 0 {
		id := reply.ID
		a.MessageID = &id
	}
	switch {
	case st.GenMode == GenRevise:
		a.Note = "按意见修改：" + st.GenInstruction
	case st.GenInstruction != "":
		a.Note = "Agent 起草，补充要求：" + st.GenInstruction
	default:
		a.Note = "Agent 起草"
	}
	var checks []Check
	if strings.HasPrefix(strings.TrimSpace(reply.Content), agent.PartialPrefix) {
		checks = append(checks, Check{Level: LevelWarn, Code: "partial",
			Message: "Agent 到达了上限（轮数或 token），内容可能不完整：可以看起草过程，补充修改意见或重新起草"})
	}
	switch st.Kind {
	case KindParams:
		rows := ParseParamTable(reply.Content)
		if len(rows) == 0 {
			s.endGeneration(ctx, st, token, reply, errors.New("Agent 没有按格式输出参数表（没找到“分类 | 参数 | 值 | 出处 | 说明”这样的表格），可以看起草过程后重新起草"))
			return
		}
		evidence := map[string]bool{}
		if reply.Sources != nil {
			for _, item := range reply.Sources.Items {
				evidence[item.ID] = true
			}
		}
		rows, rowChecks := normalizeParams(rows, normalizeOptions{ByAgent: true, Evidence: evidence, StageNames: finalNames(prior),
			HasBase: st.TargetDocID != nil})
		a.Kind, a.Params, a.Content = ArtifactParams, rows, RenderParams(st.Name, rows)
		checks = append(checks, rowChecks...) // 网络、组织约束、一致性打开时现算（checks.go），不存
	default:
		content := CleanDocument(reply.Content)
		if content == "" {
			s.endGeneration(ctx, st, token, reply, errors.New("Agent 没有写出内容，可以看起草过程后重新起草"))
			return
		}
		a.Kind, a.Content = ArtifactDoc, content
		if reply.Sources != nil && len(reply.Sources.UnknownCitations) > 0 {
			checks = append(checks, Check{Level: LevelWarn, Code: "unknown_evidence",
				Message: fmt.Sprintf("正文引用的 %s 在这次起草的来源里不存在，相关内容的来源未知", strings.Join(reply.Sources.UnknownCitations, "、"))})
		}
	}
	a.Checks = append(checks, notes...)
	if a.Checks == nil {
		a.Checks = []Check{}
	}

	err := s.db.WithContext(context.WithoutCancel(ctx)).Transaction(func(tx *gorm.DB) error {
		if err := addTokens(tx, st.WorkID, a.InputTokens+a.OutputTokens); err != nil {
			return err
		}
		var cur Stage
		if err := tx.Where("id = ? AND status = ? AND gen_started_at = ?", st.ID, StageDrafting, time.UnixMicro(token)).
			First(&cur).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil // 起草期间被取消了：token 照算，不出新版本
			}
			return err
		}
		a.Version = cur.CurrentVersion + 1
		if err := tx.Create(a).Error; err != nil {
			return err
		}
		updates := map[string]any{
			"current_version": a.Version, "status": StageReview, "stale": false, "stale_reason": "", "last_error": "",
			"gen_mode": "", "gen_instruction": "", "gen_started_at": nil, "updated_at": s.now(),
		}
		if st.GenMode == GenDraft {
			updates["target_base_version"] = baseVersion
		}
		return tx.Model(&Stage{}).Where("id = ?", st.ID).Updates(updates).Error
	})
	if err != nil {
		log.Printf("开发助手：保存阶段 #%d 的起草结果失败：%v", st.ID, err)
		s.endGeneration(ctx, st, token, nil, fmt.Errorf("保存起草结果失败: %w", err))
	}
}

// endGeneration 结束一次没有出新版本的起草：阶段回到原来的状态（有版本是待审阅，没有是未开始），记下原因；
// reply 不为空时把它用掉的 token 算进开发单。起草会话保留，页面上能看过程。
func (s *Service) endGeneration(ctx context.Context, st *Stage, token int64, reply *chat.Message, cause error) {
	ctx = context.WithoutCancel(ctx)
	msg := ""
	if cause != nil {
		msg = cause.Error()
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if reply != nil {
			if err := addTokens(tx, st.WorkID, int64(reply.InputTokens+reply.OutputTokens)); err != nil {
				return err
			}
		}
		q := tx.Model(&Stage{}).Where("id = ? AND status = ?", st.ID, StageDrafting)
		if token == 0 {
			q = q.Where("gen_started_at IS NULL") // 极端情况：开始时间丢了（recoverInterrupted）
		} else {
			q = q.Where("gen_started_at = ?", time.UnixMicro(token))
		}
		return q.Updates(map[string]any{
			"status":     gorm.Expr("CASE WHEN current_version > 0 THEN ? ELSE ? END", StageReview, StagePending),
			"last_error": msg, "gen_mode": "", "gen_instruction": "", "gen_started_at": nil, "updated_at": s.now(),
		}).Error
	})
	if err != nil {
		log.Printf("开发助手：恢复阶段 #%d 的状态失败：%v", st.ID, err)
	}
}

// addTokens 把用掉的 token 算进开发单。
func addTokens(tx *gorm.DB, workID uint, n int64) error {
	if n <= 0 {
		return nil
	}
	return tx.Model(&Work{}).Where("id = ?", workID).Update("tokens_used", gorm.Expr("tokens_used + ?", n)).Error
}

// recoverInterrupted 把很久以前开始、一直停在“起草中”的阶段标成中断（队列任务丢了的极端情况）。
// 正常的重启中断由队列重新交回任务时处理（handleGenerate）。
func (s *Service) recoverInterrupted(ctx context.Context) (int, error) {
	cutoff := s.now().Add(-time.Duration(s.cfg.Limits.TimeoutMinutes)*time.Minute - 45*time.Minute)
	var stuck []Stage
	if err := s.db.WithContext(ctx).Where("status = ? AND (gen_started_at IS NULL OR gen_started_at < ?)", StageDrafting, cutoff).
		Find(&stuck).Error; err != nil {
		return 0, err
	}
	for i := range stuck {
		token := int64(0)
		if stuck[i].GenStartedAt != nil {
			token = stuck[i].GenStartedAt.UnixMicro()
		}
		s.endGeneration(ctx, &stuck[i], token, nil, errors.New("服务重启，这次起草中断了，可以重新起草"))
	}
	return len(stuck), nil
}

// CleanDocument 整理 Agent 写的文档：去掉正文前的开场白（第一个标题之前的几句话）、
// 整篇包在 ```markdown 代码块里时拆掉代码块。没有标题时原样返回。
func CleanDocument(content string) string {
	s := strings.TrimSpace(content)
	if strings.HasPrefix(s, "```") {
		if nl := strings.Index(s, "\n"); nl > 0 && strings.HasSuffix(s, "```") {
			lang := strings.TrimSpace(strings.Trim(s[:nl], "`"))
			if lang == "" || lang == "markdown" || lang == "md" {
				s = strings.TrimSpace(strings.TrimSuffix(s[nl+1:], "```"))
			}
		}
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			prefix := strings.Join(lines[:i], "\n")
			if i > 0 && utf8.RuneCountInString(prefix) <= 600 && !strings.Contains(prefix, "|") {
				return strings.TrimSpace(strings.Join(lines[i:], "\n"))
			}
			break
		}
	}
	return s
}

// maxBaseChars 是交给 Agent 的现状文档的长度上限（按字符数）。
const maxBaseChars = 40000

var (
	provenanceLine = regexp.MustCompile(`(?m)^> (最近一次修改：|由 SimpleOps 运维开发助手生成).*\n?`)
	inlineCitation = regexp.MustCompile(` ?\[E\d+\]`)
	blankLines     = regexp.MustCompile(`\n{3,}`)
)

// sourcesHeading 是合并时附在文末的来源一节的开头（publish.go 的 sourcesSection）。
const sourcesHeading = "## 来源\n\n起草时 Agent 用只读工具查到的结果："

// baseContent 把知识库里的开发资料整理成交给 Agent 的现状：去掉合并时加的说明行、文末的来源一节和 [E编号]
// （那些编号属于以前那次起草，这次起草的来源编号重新从 E1 开始）。参数表的出处统一改成“现状”（待确认的不变）。
func baseContent(content, kind string) string {
	s := strings.TrimSpace(content)
	if i := strings.Index(s, sourcesHeading); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	s = provenanceLine.ReplaceAllString(s, "")
	if kind == KindParams {
		if rows := ParseParamTable(s); len(rows) > 0 {
			for i := range rows {
				if k, _, _ := classifySource(rows[i].Source, nil); k != SourcePending {
					rows[i].Source = BaseText
				}
			}
			title := ""
			if first, _, _ := strings.Cut(s, "\n"); strings.HasPrefix(first, "# ") {
				title = strings.TrimSpace(strings.TrimPrefix(first, "# "))
			}
			return strings.TrimSpace(RenderParams(title, rows))
		}
	}
	s = inlineCitation.ReplaceAllString(s, "")
	return strings.TrimSpace(blankLines.ReplaceAllString(s, "\n\n"))
}

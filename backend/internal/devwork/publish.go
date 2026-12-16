package devwork

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// 本文件是“合并进开发资料”（以前叫“发布进知识库”，每次复制出一套新文档）。全部阶段定稿后，
// 每个阶段的定稿成为它选的那篇开发资料的新版本（layout.go 的两层结构）：
//
//   - 合并到哪：阶段选的类别文件夹（开发资料/01-概要设计/）里的已有文档，或者新建一篇（标题是阶段填的，没填用开发单名称）；
//     文件夹不存在时自动建。旧的开发单（没有类别）照旧：更新上次发布的那篇，没有就放在开发资料根文件夹里。
//   - 每篇出一个新版本，不复制；版本说明都写“开发单 #N「名称」”，一张开发单正好是一次改动，对应一次 Git 提交（MergeResult.CommitMessage）。
//   - 两种情况要人先确认（PlanMerge 列出来，确认后带 overwrite 再合并）：起草后那篇文档又被人改过（现在的版本比起草时读到的新），
//     或者要新建的标题在文件夹里已经有一篇。被覆盖的那一版留在知识库的版本历史里，随时可以看、可以恢复。
//   - 每个阶段都已经人工确认过，所以直接成为正式版本，不再走复盘草稿那样的审核；
//   - 正文开头注明最近一次是哪张开发单、谁定稿的；正文里的 [E编号] 在知识库里没有对应的来源，所以在文末附上“来源”一节；
//   - 合并前照知识库的规则打码敏感信息（密码、密钥）。
//
// 知识库没有跨文档的事务：合并前先把能检查的都检查完（定稿、类别、冲突），再一篇一篇写；
// 中途失败时已经合并的几篇记在阶段上，修好后再合并一次，内容没变的不会重复出版本。

// OriginDevWork 是开发助手合并的知识库文档的来源标记。
const OriginDevWork = "devwork"

// SourceReader 读起草答复的来源（chat.Service 提供），合并时把 [E编号] 换成文末的来源说明。
type SourceReader interface {
	MessageSources(ctx context.Context, messageID uint) (*evidence.SourceReport, error)
}

// SetSources 接上来源读取（app 组装时调用；为空时合并的文档不附来源一节）。
func (s *Service) SetSources(r SourceReader) { s.sources = r }

// MergeTarget 是一个阶段合并到哪一篇。
type MergeTarget struct {
	StageID  uint   `json:"stage_id"`
	Seq      int    `json:"seq"`
	Stage    string `json:"stage"`
	Kind     string `json:"kind"`
	Category string `json:"category"` // 类别名（旧开发单没有类别时为空）
	Title    string `json:"title"`
	Path     string `json:"path"` // 在知识库里的位置：开发资料/01-概要设计/网络概要设计
	File     string `json:"file"` // 导出给 Git 时的路径：开发资料/01-概要设计/网络概要设计.md
	// Environment 是写进哪个库：环境 ID，空字符串是通用库
	Environment string `json:"environment"`
	// DocumentID 是要出新版本的已有文档，为空表示新建
	DocumentID     *uint `json:"document_id"`
	CurrentVersion int   `json:"current_version"` // 已有文档现在的版本号
	BaseVersion    int   `json:"base_version"`    // 起草时读到的版本号（0 表示不是在它上面改的）
	// Conflict 不为空表示要人确认才能合并（起草后被人改过、同名文档已存在……）
	Conflict string `json:"conflict,omitempty"`
	// Note 是给人看的说明（例如原来选的文档已经删了，会新建一篇）
	Note string `json:"note,omitempty"`

	folderID *uint // 新建时放进的文件夹（已知时）
}

// MergePlan 是合并前的预览：每个阶段合并到哪一篇、哪些要确认。
type MergePlan struct {
	Environment string        `json:"environment"` // 开发资料所在的库（新建的文档放这里）：环境 ID，空字符串是通用库
	Root        string        `json:"root"`
	Blocked     string        `json:"blocked,omitempty"` // 现在不能合并的原因（还有阶段没定稿、类别被删了……）
	Conflicts   int           `json:"conflicts"`         // 要确认的篇数
	Targets     []MergeTarget `json:"targets"`
}

// MergeInput 是合并时的选择。
type MergeInput struct {
	// Overwrite：预览里列出的要确认的几篇，确认仍然合并（被覆盖的那一版留在版本历史里）
	Overwrite bool `json:"overwrite"`
}

// MergedDoc 是合并结果里的一篇文档。
type MergedDoc struct {
	MergeTarget
	DocumentID uint `json:"document_id"`
	Version    int  `json:"version"`   // 合并后的版本号
	Created    bool `json:"created"`   // 新建的
	Unchanged  bool `json:"unchanged"` // 和现在的内容一样，没有出新版本
}

// MergeResult 是合并的结果。
type MergeResult struct {
	Work      Work        `json:"work"`
	Documents []MergedDoc `json:"documents"`
	// CommitMessage 是建议的 Git 提交说明：导出开发资料覆盖到仓库后，用它提交一次
	CommitMessage string `json:"commit_message"`
}

// MergeConflictError 表示有要人确认的文档（接口层返回 409 和预览）。
type MergeConflictError struct{ Plan *MergePlan }

func (e *MergeConflictError) Error() string {
	return fmt.Sprintf("有 %d 篇开发资料在起草后被改过或已经存在，确认后再合并", e.Plan.Conflicts)
}

// PlanMerge 列出每个阶段合并到哪一篇、哪些要确认（页面上合并前先看这个）。
func (s *Service) PlanMerge(ctx context.Context, workID uint) (*MergePlan, error) {
	if s.knowledge == nil {
		return nil, errors.New("没有知识库，不能合并")
	}
	w, err := s.getWork(ctx, s.db, workID)
	if err != nil {
		return nil, err
	}
	stages, err := s.stages(ctx, s.db, workID)
	if err != nil {
		return nil, err
	}
	layout, err := s.GetLayout(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	lib := kbapi.Library{ProjectID: w.ProjectID, Environment: layout.libraryFor(w.Environment)}
	plan := &MergePlan{Environment: lib.Environment, Root: layout.Root, Targets: []MergeTarget{}}
	if len(stages) == 0 {
		plan.Blocked = "开发单没有阶段"
	}
	folders, err := s.knowledge.ListFolders(ctx, lib)
	if err != nil {
		return nil, err
	}
	root := findFolder(folders, nil, layout.Root)
	for i := range stages {
		st := &stages[i]
		if plan.Blocked == "" && (st.Status != StageFinal || st.Stale) {
			plan.Blocked = fmt.Sprintf("阶段 %d「%s」还没定稿（或需要更新），全部定稿后才能合并", st.Seq, st.Name)
		}
		t, err := s.planTarget(ctx, w, layout, lib, folders, root, st)
		if err != nil {
			return nil, err
		}
		if t.Conflict != "" {
			plan.Conflicts++
		}
		if t.Category == "" && st.Category != "" && plan.Blocked == "" {
			plan.Blocked = fmt.Sprintf("阶段「%s」选的类别已经从开发资料的类别里删掉了，请在开发单设置里重新选", st.Name)
		}
		plan.Targets = append(plan.Targets, t)
	}
	return plan, nil
}

// planTarget 定一个阶段合并到哪一篇。
func (s *Service) planTarget(ctx context.Context, w *Work, layout *Layout, lib kbapi.Library, folders []kbapi.Folder,
	root *kbapi.Folder, st *Stage) (MergeTarget, error) {
	t := MergeTarget{StageID: st.ID, Seq: st.Seq, Stage: st.Name, Kind: st.Kind, Environment: lib.Environment, BaseVersion: st.TargetBaseVersion}
	var (
		dir    string        // 新建时的位置（开发资料/01-概要设计）
		folder *kbapi.Folder // 新建时放进的文件夹（还没建时为空）
	)
	if st.Category == "" {
		dir, folder, t.Title = layout.Root, root, legacyTitle(w, st)
	} else {
		c := layout.category(st.Category)
		if c == nil {
			t.Title = newDocTitle(w, st.TargetName)
			return t, nil // PlanMerge 报“类别被删了”
		}
		t.Category, dir, t.Title = c.Name, layout.Root+"/"+c.Name, newDocTitle(w, st.TargetName)
		if root != nil {
			folder = findFolder(folders, &root.ID, c.Name)
		}
	}
	// 已有的文档：阶段选的（或上次合并新建的），旧开发单是上次发布的那篇
	docID := st.TargetDocID
	if docID == nil {
		docID = st.KBDocumentID
	}
	if docID != nil {
		doc, err := s.knowledge.GetDocument(ctx, *docID)
		if err == nil && doc.Version != nil && doc.ProjectID == w.ProjectID {
			id := doc.ID
			t.DocumentID, t.CurrentVersion, t.Title, t.Environment = &id, doc.Version.VersionNo, doc.Title, doc.Environment
			t.Path = strings.Join(append(append([]string{}, doc.FolderPath...), doc.Title), "/")
			t.File = exportPath(strings.Join(doc.FolderPath, "/"), doc.Title, st.Kind)
			if st.TargetDocID != nil {
				switch {
				case st.TargetBaseVersion == 0:
					t.Conflict = fmt.Sprintf("这一版不是在这篇文档的现状上写的（起草时没有读它），合并会把现在的第 %d 版整篇换掉", t.CurrentVersion)
				case t.CurrentVersion != st.TargetBaseVersion:
					t.Conflict = fmt.Sprintf("起草时读的是第 %d 版，现在已经是第 %d 版%s：合并会盖掉这期间的修改",
						st.TargetBaseVersion, t.CurrentVersion, s.lastChange(ctx, id))
				}
			}
			return t, nil
		}
		if st.TargetDocID != nil {
			t.Note = fmt.Sprintf("原来选的文档 #%d 已经删除或读不到，会新建一篇", *docID)
		}
	}
	// 新建：同一个文件夹里已经有同名文档时，要人确认（确认后作为那篇的新版本，不建第二篇同名的）
	t.Path = dir + "/" + t.Title
	t.File = exportPath(dir, t.Title, st.Kind)
	if folder != nil {
		t.folderID = &folder.ID
		docs, err := s.knowledge.ListDocuments(ctx, kbapi.ListFilter{Library: lib, InFolder: true, FolderID: &folder.ID})
		if err != nil {
			return t, err
		}
		for _, d := range docs {
			if d.Title == t.Title {
				id := d.ID
				t.DocumentID, t.CurrentVersion = &id, d.CurrentVersionNo
				if versions, err := s.knowledge.ListVersions(ctx, id); err == nil && len(versions) > 0 {
					t.CurrentVersion = versions[0].VersionNo
				}
				t.Conflict = fmt.Sprintf("「%s」里已经有一篇「%s」（第 %d 版），这一版是按新文档写的：合并会把它整篇换掉%s",
					path.Base(dir), t.Title, t.CurrentVersion, s.lastChange(ctx, id))
				break
			}
		}
	}
	return t, nil
}

// lastChange 说明文档最近一个版本是谁、因为什么改的（冲突提示用）。
func (s *Service) lastChange(ctx context.Context, docID uint) string {
	versions, err := s.knowledge.ListVersions(ctx, docID)
	if err != nil || len(versions) == 0 {
		return ""
	}
	v := versions[0]
	note := v.Note
	if utf8.RuneCountInString(note) > 60 {
		note = string([]rune(note)[:60]) + "…"
	}
	if note == "" {
		return fmt.Sprintf("（最近一次由 %s 在 %s 修改）", v.CreatedBy, v.CreatedAt.Format("01-02 15:04"))
	}
	return fmt.Sprintf("（最近一次由 %s 在 %s 修改：%s）", v.CreatedBy, v.CreatedAt.Format("01-02 15:04"), note)
}

// Merge 把全部定稿合并进开发资料。预览里有要确认的文档时，没带 Overwrite 返回 MergeConflictError。
func (s *Service) Merge(ctx context.Context, workID uint, in MergeInput, by string) (*MergeResult, error) {
	plan, err := s.PlanMerge(ctx, workID)
	if err != nil {
		return nil, err
	}
	if plan.Blocked != "" {
		return nil, fmt.Errorf("%w：%s", ErrState, plan.Blocked)
	}
	if plan.Conflicts > 0 && !in.Overwrite {
		return nil, &MergeConflictError{Plan: plan}
	}
	w, err := s.getWork(ctx, s.db, workID)
	if err != nil {
		return nil, err
	}
	stages, err := s.stages(ctx, s.db, workID)
	if err != nil {
		return nil, err
	}
	layout, err := s.GetLayout(ctx, w.ProjectID)
	if err != nil {
		return nil, err
	}
	lib := kbapi.Library{ProjectID: w.ProjectID, Environment: plan.Environment}
	var rootID *uint
	folderOf := func(t MergeTarget) (*uint, error) { // 新建时放进的文件夹：不存在就建
		if t.folderID != nil {
			return t.folderID, nil
		}
		if rootID == nil {
			id, err := s.ensureFolder(ctx, lib, nil, layout.Root, by)
			if err != nil {
				return nil, fmt.Errorf("建开发资料文件夹「%s」失败: %w", layout.Root, err)
			}
			rootID = &id
		}
		if t.Category == "" {
			return rootID, nil
		}
		id, err := s.ensureFolder(ctx, lib, rootID, t.Category, by)
		if err != nil {
			return nil, fmt.Errorf("建类别文件夹「%s」失败: %w", t.Category, err)
		}
		return &id, nil
	}

	result := &MergeResult{Documents: []MergedDoc{}}
	for _, t := range plan.Targets {
		i := indexOf(stages, t.StageID)
		if i < 0 {
			return nil, fmt.Errorf("%w：阶段刚被改过，请刷新后再合并", ErrConflict)
		}
		st := &stages[i]
		a, err := s.getArtifact(ctx, s.db, workID, st.ID, st.CurrentVersion)
		if err != nil {
			return nil, err
		}
		content := s.mergedContent(ctx, w, st, a, t.Title)
		note := fmt.Sprintf("开发单 #%d「%s」：阶段「%s」第 %d 版定稿", w.ID, w.Name, st.Name, a.Version)
		doc := MergedDoc{MergeTarget: t}
		if t.DocumentID != nil {
			saved, err := s.knowledge.SaveContent(ctx, *t.DocumentID, kbapi.ContentInput{
				Content: content, Note: note, Sensitive: kbapi.SensitiveMask, By: by,
			})
			if err != nil {
				return nil, fmt.Errorf("合并「%s」（阶段「%s」）失败: %w", t.Path, st.Name, err)
			}
			doc.DocumentID, doc.Unchanged, doc.Version = saved.Document.ID, saved.Unchanged, t.CurrentVersion
			if saved.Version != nil {
				doc.Version = saved.Version.VersionNo
			}
		} else {
			folderID, err := folderOf(t)
			if err != nil {
				return nil, err
			}
			saved, err := s.knowledge.CreateDocument(ctx, kbapi.DocumentInput{
				ProjectID: w.ProjectID, Environment: lib.Environment, FolderID: folderID, Title: t.Title, Owner: w.Owner, Content: content,
				Origin: OriginDevWork, OriginRef: fmt.Sprintf("devwork:%d/stage:%d", w.ID, st.ID), Note: note,
				Sensitive: kbapi.SensitiveMask, By: by,
			})
			if err != nil {
				return nil, fmt.Errorf("新建「%s」（阶段「%s」）失败: %w", t.Path, st.Name, err)
			}
			doc.DocumentID, doc.Created, doc.Version = saved.Document.ID, true, 1
			if saved.Version != nil {
				doc.Version = saved.Version.VersionNo
			}
		}
		// 记下合并到的文档和合并后的版本：再合并（重新打开改过之后）时更新同一篇，期间有人改过也能发现
		updates := map[string]any{"kb_document_id": doc.DocumentID, "target_doc_id": doc.DocumentID, "target_name": t.Title,
			"target_base_version": doc.Version, "updated_at": s.now()}
		if err := s.db.WithContext(ctx).Model(&Stage{}).Where("id = ?", st.ID).Updates(updates).Error; err != nil {
			return nil, err
		}
		result.Documents = append(result.Documents, doc)
	}
	now := s.now()
	workUpdates := map[string]any{"status": WorkPublished, "kb_environment": lib.Environment, "published_at": now,
		"updated_by": by, "updated_at": now}
	if rootID != nil {
		workUpdates["kb_folder_id"] = *rootID
	}
	if err := s.db.WithContext(ctx).Model(&Work{}).Where("id = ?", workID).Updates(workUpdates).Error; err != nil {
		return nil, err
	}
	w2, err := s.getWork(ctx, s.db, workID)
	if err != nil {
		return nil, err
	}
	result.Work = *w2
	result.CommitMessage = commitMessage(w2, result.Documents)
	return result, nil
}

// ensureFolder 找到或新建 parentID 下名叫 name 的文件夹。
func (s *Service) ensureFolder(ctx context.Context, lib kbapi.Library, parentID *uint, name, by string) (uint, error) {
	folders, err := s.knowledge.ListFolders(ctx, lib)
	if err != nil {
		return 0, err
	}
	if f := findFolder(folders, parentID, name); f != nil {
		return f.ID, nil
	}
	f, err := s.knowledge.CreateFolder(ctx, lib, parentID, name, by)
	if errors.Is(err, kbapi.ErrNameTaken) { // 同时有人建了
		if folders, err = s.knowledge.ListFolders(ctx, lib); err == nil {
			if f := findFolder(folders, parentID, name); f != nil {
				return f.ID, nil
			}
		}
		return 0, kbapi.ErrNameTaken
	}
	if err != nil {
		return 0, err
	}
	return f.ID, nil
}

// commitMessage 是建议的 Git 提交说明：一张开发单一次提交，列出改了哪几个文件。
func commitMessage(w *Work, docs []MergedDoc) string {
	var b strings.Builder
	fmt.Fprintf(&b, "开发单 #%d：%s\n\n", w.ID, w.Name)
	changed := 0
	for _, d := range docs {
		switch {
		case d.Unchanged:
			continue
		case d.Created:
			fmt.Fprintf(&b, "- 新建 %s\n", d.File)
		default:
			fmt.Fprintf(&b, "- 更新 %s（第 %d 版）\n", d.File, d.Version)
		}
		changed++
	}
	if changed == 0 {
		b.WriteString("- 内容没有变化\n")
	}
	req, _, _ := strings.Cut(strings.TrimSpace(w.Requirement), "\n")
	if utf8.RuneCountInString(req) > 80 {
		req = string([]rune(req)[:80]) + "…"
	}
	fmt.Fprintf(&b, "\n需求：%s\n负责人：%s\n", req, w.Owner)
	return b.String()
}

// mergedContent 是合并进开发资料的正文：标题、最近一次是哪张开发单改的、定稿正文、引用到的来源。
func (s *Service) mergedContent(ctx context.Context, w *Work, st *Stage, a *Artifact, title string) string {
	body := strings.TrimSpace(a.Content)
	// 正文自己的一级标题去掉（用文档的标题）
	if first, rest, ok := strings.Cut(body, "\n"); ok && strings.HasPrefix(first, "# ") {
		body = strings.TrimSpace(rest)
	} else if strings.HasPrefix(body, "# ") && !strings.Contains(body, "\n") {
		body = ""
	}
	finalized := ""
	if st.FinalizedAt != nil {
		finalized = st.FinalizedAt.Format("2006-01-02")
	}
	var b strings.Builder
	b.WriteString("# " + title + "\n\n")
	fmt.Fprintf(&b, "> 最近一次修改：开发单 #%d「%s」阶段 %d「%s」第 %d 版，%s 由 %s 定稿。由 SimpleOps 运维开发助手生成。",
		w.ID, w.Name, st.Seq, st.Name, a.Version, finalized, st.FinalizedBy)
	if a.Kind == ArtifactParams {
		b.WriteString("出处一列：[E编号] 见文末来源，“需求”指那张开发单的需求说明，“阶段N”指那张开发单第 N 个阶段的定稿，“现状”指合并前就有的值。")
	}
	b.WriteString("\n\n")
	b.WriteString(body)
	b.WriteString("\n")
	if src := s.sourcesSection(ctx, st.ID, a); src != "" {
		b.WriteString("\n" + src)
	}
	return b.String()
}

var citation = regexp.MustCompile(`\[(E\d+)\]`)

// sourcesSection 列出正文里引用到的来源。人改过的版本沿用它之前最近一次 Agent 起草的来源。
func (s *Service) sourcesSection(ctx context.Context, stageID uint, a *Artifact) string {
	if s.sources == nil {
		return ""
	}
	cited := map[string]bool{}
	for _, m := range citation.FindAllStringSubmatch(a.Content, -1) {
		cited[m[1]] = true
	}
	if len(cited) == 0 {
		return ""
	}
	msgID := a.MessageID
	if msgID == nil {
		var prev Artifact
		err := s.db.WithContext(ctx).Where("stage_id = ? AND version <= ? AND message_id IS NOT NULL", stageID, a.Version).
			Order("version DESC").First(&prev).Error
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return ""
			}
			return ""
		}
		msgID = prev.MessageID
	}
	report, err := s.sources.MessageSources(ctx, *msgID)
	if err != nil || report == nil {
		return ""
	}
	var b strings.Builder
	for _, item := range report.Items {
		if !cited[item.ID] {
			continue
		}
		fmt.Fprintf(&b, "- [%s] %s", item.ID, item.Title)
		var extra []string
		if item.Target != "" {
			extra = append(extra, item.Target)
		}
		if !item.QueriedAt.IsZero() {
			extra = append(extra, item.QueriedAt.Format("2006-01-02 15:04")+" 查询")
		}
		if len(extra) > 0 {
			fmt.Fprintf(&b, "（%s）", strings.Join(extra, "，"))
		}
		if item.Summary != "" {
			b.WriteString("：" + item.Summary)
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return ""
	}
	return sourcesHeading + "\n\n" + b.String()
}

func truncateTitle(s string) string {
	r := []rune(s)
	if len(r) <= 190 {
		return s
	}
	return string(r[:189]) + "…"
}

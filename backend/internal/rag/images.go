package rag

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/vision"
)

// 图片理解的后台处理（docs/design/18）。
//
// 上传时只做不花钱的事：解析文字、给图片编号，已经识别过的图（按内容 SHA-256 缓存在 kb_image_texts）直接放回原位置，
// 没识别过的写“等待图片理解”，然后排一个 kb.describe_images 任务。任务在单独的处理器里跑（不挡住建索引）：
//  1. 按原件重新解析，把还没有结果的图片缩小后存到临时目录（解析完就释放原件，不占着内存）；
//  2. 一张一张送去识别：每张都从全局并发名额里领一个（和网页提问、故障调查共用），识别结果写缓存，记用量；
//  3. 全部识别完，再按原件解析一次，这次每张图都有文字了，保存成文档的新版本（备注“图片理解：识别了 N 张图片”）。
//     保存时文档最新的版本必须还是开始时那一版，否则说明有人上传了新文件或编辑了正文，这次作废（缓存留着，下次直接用）。
//
// 一次任务最多跑 20 分钟，没做完就把自己再排一次接着做（已识别的在缓存里，不会重复花钱）。

// JobDescribeImages 是“识别一篇文档里的图片”的后台任务种类。
const JobDescribeImages = "kb.describe_images"

// UsageKindImage 是用量记录里“知识库图片理解”的种类。
const UsageKindImage = "kb_image"

// imageJobSlice 是一次任务最多跑多久，超过了就排一个新任务接着做。
const imageJobSlice = 20 * time.Minute

type imagesPayload struct {
	DocumentID uint `json:"document_id"`
	VersionID  uint `json:"version_id"`
	// Since 不为零时（“重新解析”），只认这个时间以后识别的结果，之前缓存的结果重新识别。
	Since time.Time `json:"since"`
}

func imagesDedupe(docID, versionID uint) jobs.Option {
	return jobs.Dedupe(fmt.Sprintf("img:%d:%d", docID, versionID))
}

// VisionRuntime 是图片理解要用到的外部能力（由 app 在创建对话服务后设置）。
type VisionRuntime struct {
	// Gate 领一个全局并发名额（和网页提问、故障调查共用），领到后必须调用 release。为空表示不限。
	Gate func(ctx context.Context) (release func(), err error)
	// Usage 记录用量，为空时不记。
	Usage *usage.Service
	// Wake 叫醒图片理解的后台处理器。
	Wake func()
}

// SetVisionRuntime 设置图片理解要用到的外部能力。
func (s *Service) SetVisionRuntime(rt VisionRuntime) { s.visionRT = rt }

// VisionJobHandlers 返回图片理解的后台任务处理函数（单独一个处理器，不和建索引排在一起）。
func (s *Service) VisionJobHandlers() map[string]jobs.Handler {
	return map[string]jobs.Handler{JobDescribeImages: s.handleDescribeImages}
}

// imageOptions 是上传时解析图片的方式：配置了图片理解模型时给图片编号、用已缓存的结果，否则只留占位。
func (s *Service) imageOptions(ctx context.Context) docparse.ImageOptions {
	if !s.VisionEnabled(ctx) {
		return docparse.ImageOptions{}
	}
	return docparse.ImageOptions{Enabled: true, Text: s.cachedImageText(ctx, time.Time{})}
}

// cachedImageText 按图片内容查已识别的文字；since 不为零时只认那以后识别的。
func (s *Service) cachedImageText(ctx context.Context, since time.Time) func(sha string) (string, bool) {
	return func(sha string) (string, bool) {
		q := s.db.WithContext(ctx).Table("kb_image_texts").Where("sha256 = ?", sha)
		if !since.IsZero() {
			q = q.Where("created_at >= ?", since)
		}
		var texts []string
		if err := q.Limit(1).Pluck("text", &texts).Error; err != nil || len(texts) == 0 {
			return "", false
		}
		return texts[0], true
	}
}

// queueImages 把文档标成“图片排队中”，排一个识别任务。
func (s *Service) queueImages(ctx context.Context, docID, versionID uint, total int, since time.Time) error {
	if err := s.db.WithContext(ctx).Model(&Document{}).Where("id = ?", docID).Updates(map[string]any{
		"image_status": ImagePending, "image_total": total, "image_done": 0, "image_error": "",
	}).Error; err != nil {
		return err
	}
	return s.enqueueImages(ctx, imagesPayload{DocumentID: docID, VersionID: versionID, Since: since})
}

func (s *Service) enqueueImages(ctx context.Context, p imagesPayload) error {
	if err := s.queue.Enqueue(ctx, JobDescribeImages, p, imagesDedupe(p.DocumentID, p.VersionID), jobs.MaxAttempts(3)); err != nil {
		return err
	}
	if s.visionRT.Wake != nil {
		s.visionRT.Wake()
	}
	return nil
}

// setImageState 更新文档的图片识别进度。
func (s *Service) setImageState(ctx context.Context, docID uint, fields map[string]any) {
	if err := s.db.WithContext(ctx).Model(&Document{}).Where("id = ?", docID).Updates(fields).Error; err != nil {
		s.log.Warn("更新图片识别进度失败", "document_id", docID, "error", err)
	}
}

// pendingImage 是一张等着识别的图片（已经缩小、存在临时目录）。
type pendingImage struct {
	ref  docparse.ImageRef
	path string
	mime string
	err  error // 处理图片时出的错（例如太大），不送识别
}

func (s *Service) handleDescribeImages(ctx context.Context, job *jobs.Job) error {
	var p imagesPayload
	if err := job.Decode(&p); err != nil {
		return nil // 参数坏了，重试也没用
	}
	doc, err := s.findDocument(ctx, p.DocumentID, false)
	if errors.Is(err, ErrDocumentNotFound) {
		return nil // 文档删了
	}
	if err != nil {
		return err
	}
	if latest := latestVersionID(doc); latest == nil || *latest != p.VersionID {
		s.markSuperseded(ctx, doc) // 已经有更新的版本
		return nil
	}
	cfg, err := s.savedVision(ctx)
	if err != nil || cfg == nil {
		msg := "图片理解模型已经关掉了，重新配置后点“重新解析”"
		if err != nil {
			msg = err.Error()
		}
		s.setImageState(ctx, doc.ID, map[string]any{"image_status": ImageFailed, "image_error": msg})
		return nil
	}
	var v Version
	if err := s.db.WithContext(ctx).Select("id", "source_name", "file_sha256", "file_kind", "file_size", "format", "language", "sensitive").
		First(&v, p.VersionID).Error; err != nil {
		return err
	}
	if v.FileSHA256 == nil {
		s.setImageState(ctx, doc.ID, map[string]any{"image_status": ImageNone, "image_error": ""})
		return nil
	}

	dir, err := os.MkdirTemp("", "simpleops-images-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	// 1. 找出还没有结果的图片，缩小后存进临时目录。
	pending, err := s.collectImages(ctx, &v, p.Since, dir)
	if err != nil {
		s.setImageState(ctx, doc.ID, map[string]any{"image_status": ImageFailed, "image_error": err.Error()})
		return nil
	}
	s.setImageState(ctx, doc.ID, map[string]any{"image_status": ImageRunning, "image_total": len(pending), "image_done": 0})

	// 2. 一张一张识别。
	started := time.Now()
	client := cfg.client()
	done, failed, consecutive := 0, 0, 0
	var lastErr error
	lookup := s.cachedImageText(ctx, p.Since)
	for _, img := range pending {
		if _, ok := lookup(img.ref.SHA256); ok {
			done++ // 别的文档里的同一张图刚识别过
			continue
		}
		if img.err != nil {
			failed, lastErr = failed+1, img.err
			continue
		}
		if time.Since(started) > imageJobSlice {
			// 跑太久了：排一个新任务接着做（识别好的已经在缓存里）。
			if err := s.enqueueImages(ctx, p); err != nil {
				return err
			}
			return nil
		}
		if err := s.describeOne(ctx, client, cfg, doc, img); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			failed, lastErr = failed+1, err
			consecutive++
			s.setImageState(ctx, doc.ID, map[string]any{"image_error": err.Error()})
			if consecutive >= 3 {
				break // 连着失败三张：多半是 key、额度或网络的问题，别把剩下的都试一遍
			}
			continue
		}
		consecutive = 0
		done++
		s.setImageState(ctx, doc.ID, map[string]any{"image_done": done})
	}
	if failed > 0 && job.Attempts < job.MaxAttempts {
		// 还能重试：等任务队列过一会儿再跑一次（识别好的不会重复花钱）。
		s.setImageState(ctx, doc.ID, map[string]any{"image_error": fmt.Sprintf("有 %d 张没识别成功，稍后自动重试：%v", failed, lastErr)})
		return fmt.Errorf("有 %d 张图片没识别成功：%w", failed, lastErr)
	}

	// 3. 按原件再解析一次（这次每张图都有文字了），保存成新版本。
	if err := s.saveDescribed(ctx, doc, &v, p, done); err != nil {
		if errors.Is(err, ErrSuperseded) {
			s.markSuperseded(ctx, doc) // 识别的这段时间里有人改过文档
			return nil
		}
		return err
	}
	state := map[string]any{"image_status": ImageDone, "image_done": done, "image_error": ""}
	if len(pending) == 0 {
		state["image_status"] = ImageNone // 没有要识别的图（例如“识别已有文档里的图片”排上的文档里没有图）
	}
	if failed > 0 {
		state["image_status"] = ImageFailed
		state["image_error"] = fmt.Sprintf("有 %d 张图片没识别成功（可以点“重新解析”再试）：%v", failed, lastErr)
	}
	s.setImageState(ctx, doc.ID, state)
	return nil
}

// markSuperseded 处理“识别完之前文档已经有了更新的版本”：
// 新版本是重新上传的原件时，它自己排了识别任务，状态归它管；
// 是在线编辑的版本时，不覆盖别人的修改，标成出错并提示可以按原件重新解析。
func (s *Service) markSuperseded(ctx context.Context, doc *Document) {
	var latest Document
	if err := s.db.WithContext(ctx).Select("id", "current_version_id", "pending_version_id").First(&latest, doc.ID).Error; err != nil {
		return
	}
	id := latestVersionID(&latest)
	if id == nil {
		return
	}
	var v Version
	if err := s.db.WithContext(ctx).Select("id", "parsed").First(&v, *id).Error; err != nil || v.Parsed {
		return
	}
	s.setImageState(ctx, doc.ID, map[string]any{
		"image_status": ImageFailed,
		"image_error":  "识别完之前文档已经在线编辑过，没有自动覆盖你的修改；要用图片识别结果，点“重新解析”按原件重建内容",
	})
}

// collectImages 按原件解析，把还没有识别结果的图片缩小后存进临时目录。
func (s *Service) collectImages(ctx context.Context, v *Version, since time.Time, dir string) ([]pendingImage, error) {
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	data, _, err := s.files.ReadAll(ctx, *v.FileSHA256, MaxFileBytes)
	if err != nil {
		return nil, fmt.Errorf("读取原件失败：%w", err)
	}
	var pending []pendingImage
	collect := func(ref docparse.ImageRef, raw []byte) {
		item := pendingImage{ref: ref}
		img, err := vision.Prepare(raw)
		if err != nil {
			item.err = fmt.Errorf("图 %d：%w", ref.No, err)
			pending = append(pending, item)
			return
		}
		item.path, item.mime = filepath.Join(dir, fmt.Sprintf("%d", ref.No)), img.MIME
		if err := os.WriteFile(item.path, img.Data, 0o600); err != nil {
			item.err = err
		}
		pending = append(pending, item)
	}
	_, err = docparse.Parse(v.SourceName, data, docparse.Limits{
		MaxContentBytes: MaxContentBytes,
		Images:          docparse.ImageOptions{Enabled: true, Text: s.cachedImageText(ctx, since), Collect: collect},
	})
	if err != nil {
		return nil, fmt.Errorf("重新解析原件失败：%w", err)
	}
	return pending, nil
}

// describeOne 识别一张图片：领并发名额 → 调模型 → 写缓存 → 记用量。
func (s *Service) describeOne(ctx context.Context, client *vision.Client, cfg *visionConfig, doc *Document, img pendingImage) error {
	data, err := os.ReadFile(img.path)
	if err != nil {
		return err
	}
	if s.visionRT.Gate != nil {
		release, err := s.visionRT.Gate(ctx)
		if err != nil {
			return err
		}
		defer release()
	}
	res, err := client.Describe(ctx, &vision.Image{Data: data, MIME: img.mime}, imageHint(doc.Title, img.ref))
	if err != nil {
		return fmt.Errorf("图 %d：%w", img.ref.No, err)
	}
	row := map[string]any{
		"sha256": img.ref.SHA256, "text": res.Text, "provider": cfg.settings.Provider, "model": cfg.settings.Model,
		"width": img.ref.Width, "height": img.ref.Height, "input_tokens": res.InputTokens, "output_tokens": res.OutputTokens,
		"created_at": s.now(),
	}
	if err := s.db.WithContext(ctx).Table("kb_image_texts").Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "sha256"}},
		DoUpdates: clause.AssignmentColumns([]string{"text", "provider", "model", "width", "height", "input_tokens", "output_tokens", "created_at"}),
	}).Create(row).Error; err != nil {
		return err
	}
	if s.visionRT.Usage != nil {
		if err := s.visionRT.Usage.Add(ctx, usage.Record{
			Provider: vendorName(cfg.settings.Provider, cfg.settings.BaseURL), Model: cfg.settings.Model,
			ProjectID: doc.ProjectID, Kind: UsageKindImage,
			InputTokens: res.InputTokens, OutputTokens: res.OutputTokens, Calls: 1,
		}); err != nil {
			s.log.Warn("记录图片理解用量失败", "error", err)
		}
	}
	return nil
}

// imageHint 告诉模型图片的来历（文档名、位置、原文里的说明），帮它理解上下文。
func imageHint(title string, ref docparse.ImageRef) string {
	var b strings.Builder
	b.WriteString("图片来自知识库文档《" + title + "》")
	if ref.Where != "" {
		b.WriteString("的" + ref.Where)
	}
	b.WriteString("。")
	if ref.Label != "" {
		b.WriteString("原文里的说明：" + ref.Label + "。")
	}
	return b.String()
}

// saveDescribed 按原件再解析一次（图片文字都从缓存来），保存成文档的新版本。
func (s *Service) saveDescribed(ctx context.Context, doc *Document, v *Version, p imagesPayload, recognized int) error {
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return err
	}
	data, _, err := s.files.ReadAll(ctx, *v.FileSHA256, MaxFileBytes)
	if err != nil {
		release()
		return fmt.Errorf("读取原件失败：%w", err)
	}
	parsed, err := docparse.Parse(v.SourceName, data, docparse.Limits{
		MaxContentBytes: MaxContentBytes,
		Images:          docparse.ImageOptions{Enabled: true, Text: s.cachedImageText(ctx, p.Since)},
	})
	release()
	if err != nil {
		return fmt.Errorf("重新解析原件失败：%w", err)
	}
	// 敏感信息：上一版是用户选了“仍然保存原文”的，照旧保留；否则打码（识别出的文字也要查）。
	mode := SensitiveMask
	for _, c := range v.Sensitive {
		if !c.Masked && c.Count > 0 {
			mode = SensitiveKeep
		}
	}
	_, err = s.SaveContent(ctx, doc.ID, ContentInput{
		Content: parsed.Content, SourceName: v.SourceName, Note: fmt.Sprintf("图片理解：识别了 %d 张图片", recognized),
		Sensitive: mode, By: "图片理解", Upload: true, Parsed: true, System: true,
		File:   &FileInfo{SHA256: *v.FileSHA256, Kind: v.FileKind, Size: v.FileSize},
		Format: parsed.Format, Language: parsed.Language, BaseVersionID: &p.VersionID,
	})
	return err
}

// ReparseResult 是“重新解析”的结果。
type ReparseResult struct {
	ImagesPending int  `json:"images_pending"` // 要在后台识别的图片张数（识别完自动保存成新版本）
	Saved         bool `json:"saved"`          // 已经直接保存了新版本（没有要识别的图片时）
	Unchanged     bool `json:"unchanged"`      // 解析出来和现在的正文一样
}

// Reparse 按原件重新解析一篇文档：图片全部重新识别（不用以前缓存的结果），识别完自动保存成新版本。
// 在线编辑过的正文也会被原件解析出的内容替换（旧版本在历史里可以恢复）。
func (s *Service) Reparse(ctx context.Context, docID uint, by string) (*ReparseResult, error) {
	doc, err := s.findDocument(ctx, docID, false)
	if err != nil {
		return nil, err
	}
	latest := latestVersionID(doc)
	if latest == nil {
		return nil, ErrNoFile
	}
	var v Version
	if err := s.db.WithContext(ctx).Select("id", "source_name", "file_sha256", "file_kind", "file_size", "sensitive").
		First(&v, *latest).Error; err != nil {
		return nil, err
	}
	if v.FileSHA256 == nil {
		return nil, ErrNoFile
	}
	since := s.now()
	opts := docparse.ImageOptions{}
	if s.VisionEnabled(ctx) {
		opts = docparse.ImageOptions{Enabled: true, Text: s.cachedImageText(ctx, since)}
	}
	release, err := docparse.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	data, _, err := s.files.ReadAll(ctx, *v.FileSHA256, MaxFileBytes)
	if err != nil {
		release()
		return nil, fmt.Errorf("读取原件失败：%w", err)
	}
	parsed, err := docparse.Parse(v.SourceName, data, docparse.Limits{MaxContentBytes: MaxContentBytes, Images: opts})
	release()
	if err != nil {
		return nil, err
	}
	if parsed.ImagesPending > 0 {
		// 有图片要识别：先不动现在的正文，识别完由后台任务保存新版本。
		if err := s.queueImages(ctx, doc.ID, v.ID, parsed.ImagesPending, since); err != nil {
			return nil, err
		}
		return &ReparseResult{ImagesPending: parsed.ImagesPending}, nil
	}
	mode := SensitiveMask
	for _, c := range v.Sensitive {
		if !c.Masked && c.Count > 0 {
			mode = SensitiveKeep
		}
	}
	saved, err := s.SaveContent(ctx, doc.ID, ContentInput{
		Content: parsed.Content, SourceName: v.SourceName, Note: "按原件重新解析", Sensitive: mode, By: by,
		Upload: true, Parsed: true, File: &FileInfo{SHA256: *v.FileSHA256, Kind: v.FileKind, Size: v.FileSize},
		Format: parsed.Format, Language: parsed.Language,
	})
	if err != nil {
		return nil, err
	}
	s.settleImages(ctx, doc.ID, len(parsed.ImageRefs))
	return &ReparseResult{Saved: !saved.Unchanged, Unchanged: saved.Unchanged}, nil
}

// settleImages 记下“这一版没有要等的图片”：recognized 张图都已经有识别结果（来自缓存）时标成识别完，
// 没有图（或没打开图片理解，图片只留了占位）时标成 none，“识别已有文档里的图片”会再处理它。
func (s *Service) settleImages(ctx context.Context, docID uint, recognized int) {
	state := map[string]any{"image_status": ImageNone, "image_total": 0, "image_done": 0, "image_error": ""}
	if recognized > 0 {
		state["image_status"], state["image_total"], state["image_done"] = ImageDone, recognized, recognized
	}
	s.setImageState(ctx, docID, state)
}

// DescribeExisting 把已有文档里没识别的图片排上识别（配置图片理解模型以后，在设定页点一次）。
// 只处理 Word / PPT / Excel / PDF / 图片、正文是按原件解析出来的（没有在线编辑过的）文档；
// 已经在排队、识别中或这一版已经识别完的跳过。返回排上的文档篇数（每篇有没有要识别的图，任务里才知道）。
func (s *Service) DescribeExisting(ctx context.Context) (int, error) {
	if !s.VisionEnabled(ctx) {
		return 0, fmt.Errorf("%w：请先配置图片理解模型", ErrInvalid)
	}
	type row struct {
		DocID     uint
		VersionID uint
	}
	var rows []row
	err := s.db.WithContext(ctx).Raw(`
		SELECT d.id AS doc_id, v.id AS version_id
		FROM kb_documents d JOIN kb_versions v ON v.id = COALESCE(d.pending_version_id, d.current_version_id)
		WHERE d.deleted_at IS NULL AND d.image_status NOT IN ('pending', 'running', 'done')
		  AND v.parsed AND v.file_sha256 IS NOT NULL AND v.file_kind IN ?`,
		[]string{docparse.KindDocx, docparse.KindPptx, docparse.KindXlsx, docparse.KindPDF, docparse.KindImage}).Scan(&rows).Error
	if err != nil {
		return 0, err
	}
	for _, r := range rows {
		if err := s.queueImages(ctx, r.DocID, r.VersionID, 0, time.Time{}); err != nil {
			return 0, err
		}
	}
	return len(rows), nil
}

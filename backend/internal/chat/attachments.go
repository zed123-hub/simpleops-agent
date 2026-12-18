package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/chatvision"
	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/filestore"
	"github.com/zed123-hub/simpleops-agent/internal/fileview"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 聊天附件（设计见 docs/design/15）：
//
//   - 上传：复用知识库的解析（docparse）和原件存储（filestore），解析出的文字默认打码后保存；
//     这时附件还没发出去（message_id 为空），只有上传的人能看、能删，24 小时没发出去的定期清理；
//   - 提问：问题带上附件编号，保存问题时把附件绑定到这条提问上，之后能看这个会话的人都能看；
//   - 交给模型：本轮附件的内容（合计约 3 万 token 以内）接在问题后面，每个附件记一条证据；
//     之前轮次的附件只在系统提示词里列出名字，模型需要时用 read_attachment 按行读，不重复花 token；
//   - 删会话时附件一起删，原件没人引用后由定期清理删掉。
//
// 附件不进知识库。粘贴的长文本由页面变成文件再上传（pasted 为 true），走同一条路。
//
// 图片（见 docs/design/18 第 7 节）：上传时交给图片理解模型识别（和知识库同一个设置、同一份识别结果缓存），
// 识别出的文字就是附件的正文，之后和其他附件一样交给对话模型；对话模型看不到图片本身，提示词里会说明。
// 没配置图片理解模型时不收图片。

// 附件的上限。
const (
	MaxAttachmentBytes     = fileview.MaxFileBytes // 单个 50MB，和知识库一样
	MaxAttachmentsPerAsk   = 10                    // 每条提问最多 10 个
	attachmentPromptTokens = 30000                 // 本轮附件合计放进问题里的上限，超出的部分模型用 read_attachment 读
)

// ErrAttachmentNotFound 表示附件不存在，或者不是调用者能看的。
var ErrAttachmentNotFound = errors.New("附件不存在")

// ErrAttachmentImage 表示发了图片，但还没有配置图片理解模型。
var ErrAttachmentImage = errors.New("对话里发图片要先由管理员在“设定 › 模型”里配置图片理解模型：图片交给它识别成文字，再交给对话模型")

// UsageKindImage 是用量记录里“对话图片理解”的种类（和 chat、incident、memory 并列）。
const UsageKindImage = "chat_image"

// ImageDescriber 识别聊天里发的图片（chatvision：“设定 › 模型”里的图片理解模型）。
type ImageDescriber interface {
	DescribeImage(ctx context.Context, req chatvision.DescribeRequest) (*chatvision.ImageDescription, error)
	// VisionEnabled 是否配置了图片理解模型（没配置时不收图片附件）。
	VisionEnabled(ctx context.Context) bool
}

// Attachment 是一个聊天附件（表 chat_attachments）。
type Attachment struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OwnerID        *uint  `json:"-"`
	OwnerName      string `json:"owner_name"`
	ConversationID *uint  `json:"conversation_id,omitempty"`
	MessageID      *uint  `json:"message_id,omitempty"`
	Name           string `json:"name"`
	Kind           string `json:"kind"` // docparse 的 Kind
	Size           int64  `json:"size"`
	FileSHA256     string `gorm:"column:file_sha256" json:"-"`
	Format         string `json:"format"`             // markdown / code
	Language       string `json:"language,omitempty"` // 代码的语言
	// Content 是解析出的文字（已经按设置打码），发给模型的就是它。列表里不带，单独查看时才返回。
	Content   string                     `json:"content,omitempty"`
	LineCount int                        `json:"line_count"`
	Tokens    int                        `json:"tokens"` // 估算的 token 数
	Sensitive []sensitive.SensitiveCount `gorm:"serializer:json" json:"sensitive"`
	Warnings  []string                   `gorm:"serializer:json" json:"warnings"`
	Pasted    bool                       `json:"pasted"` // 粘贴长文本自动生成的
	// 图片附件（kind 为 image）：原图尺寸、谁识别的（例如“DeepSeek · deepseek-flash”）。
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	DescribedBy string `json:"described_by,omitempty"`
	// SensitiveMode 是上传时选的敏感信息处理方式（keep 保留原文，其他打码）。
	// 图片附件发送时才识别，识别结果按它打码，所以要记下来。
	SensitiveMode string    `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
}

// TableName 指定表名。
func (Attachment) TableName() string { return "chat_attachments" }

// attachmentColumns 是不含正文的列（列表、绑定检查用，正文可能有几 MB）。
var attachmentColumns = []string{"id", "owner_id", "owner_name", "conversation_id", "message_id", "name", "kind", "size",
	"file_sha256", "format", "language", "line_count", "tokens", "sensitive", "warnings", "pasted",
	"width", "height", "described_by", "sensitive_mode", "created_at"}

// AttachmentInput 是一次附件上传。
type AttachmentInput struct {
	// ConversationID 是要发到哪个会话（可以为空：新会话还没建好时先传附件）。
	ConversationID *uint
	Name           string
	File           fileview.UploadedFile // 内容：Data 或 Source（按位置读的临时文件）
	Pasted         bool
	// Sensitive 是敏感信息的处理方式：keep 保留原文，其他都打码（默认）。
	Sensitive string
}

// UploadAttachment 解析并保存一个附件，返回保存好的附件（不含正文）。
// 不支持的类型、解析失败返回带原因的错误，页面直接显示。
func (s *Service) UploadAttachment(ctx context.Context, a Actor, in AttachmentInput) (*Attachment, error) {
	if in.ConversationID != nil {
		if _, err := s.conversationFor(ctx, a, *in.ConversationID); err != nil {
			return nil, err
		}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, errors.New("附件没有文件名")
	}
	if in.File.Size > MaxAttachmentBytes || int64(len(in.File.Data)) > MaxAttachmentBytes {
		return nil, fmt.Errorf("%s 超过 %dMB", name, MaxAttachmentBytes>>20)
	}
	// 一次只解析一个文件（内存预算），和知识库上传共用名额。
	acquired, err := docparse.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	var once sync.Once
	release := func() { once.Do(acquired) } // 只能还一次（多还会占掉别人的名额）
	defer release()
	data, err := in.File.Bytes()
	if err != nil {
		return nil, err
	}
	var att *Attachment
	if docparse.IsImage(name, data) {
		release() // 识别图片可能要排队、要十几秒：不占着解析名额
		att, err = s.imageAttachment(ctx, in, name, data)
	} else {
		att, err = s.parsedAttachment(ctx, in, name, data)
	}
	if err != nil {
		return nil, err
	}
	ownerID, ownerName := a.ownerFields()
	att.OwnerID, att.OwnerName, att.ConversationID = ownerID, *ownerName, in.ConversationID
	att.Name, att.Size, att.Pasted = name, int64(len(data)), in.Pasted
	att.LineCount, att.Tokens = strings.Count(att.Content, "\n")+1, agent.EstimateTokens(att.Content)
	if att.Warnings == nil {
		att.Warnings = []string{}
	}
	if err := s.db.WithContext(ctx).Create(att).Error; err != nil {
		return nil, err
	}
	att.Content = ""
	return att, nil
}

// parsedAttachment 解析一个文件附件（文档、表格、代码……），保存原件。
func (s *Service) parsedAttachment(ctx context.Context, in AttachmentInput, name string, data []byte) (*Attachment, error) {
	parsed, err := docparse.Parse(name, data, docparse.Limits{MaxContentBytes: fileview.MaxContentBytes})
	if err != nil {
		return nil, err
	}
	content, found := sensitive.ApplySensitive(parsed.Content, in.Sensitive)
	sum, err := s.files.Put(ctx, nil, data, parsed.Kind, parsed.MIME)
	if err != nil {
		return nil, fmt.Errorf("保存附件失败：%w", err)
	}
	return &Attachment{Kind: parsed.Kind, FileSHA256: sum, Format: parsed.Format, Language: parsed.Language,
		Content: content, Sensitive: found, Warnings: parsed.Warnings}, nil
}

// imageAttachment 处理一张图片附件：检查格式、保存原件，不识别。
// 粘贴或上传图片时只存图和尺寸（页面显示缩略图），点发送时才交给图片理解模型识别，并把这一句问话交给它重点看
// （describeTurnImages）；没发出去就撤销的图不花 token。
func (s *Service) imageAttachment(ctx context.Context, in AttachmentInput, name string, data []byte) (*Attachment, error) {
	if s.opts.Images == nil || !s.opts.Images.VisionEnabled(ctx) {
		return nil, ErrAttachmentImage
	}
	info, err := docparse.CheckImage(name, data)
	if err != nil {
		return nil, err
	}
	sum, err := s.files.Put(ctx, nil, data, docparse.KindImage, info.MIME)
	if err != nil {
		return nil, fmt.Errorf("保存附件失败：%w", err)
	}
	return &Attachment{Kind: docparse.KindImage, FileSHA256: sum, Format: docparse.FormatMarkdown,
		Sensitive: []sensitive.SensitiveCount{}, Width: info.Width, Height: info.Height, SensitiveMode: in.Sensitive}, nil
}

// imagePending：图片附件还没识别（发送前，或者发送时识别失败了）。
func (a *Attachment) imagePending() bool {
	return a.Kind == docparse.KindImage && a.DescribedBy == ""
}

// maxFocusRunes 是交给图片理解模型的问话最多多少字。
const maxFocusRunes = 300

// describeTurnImages 识别本轮提问带的、还没识别的图片（发送时才识别）：
// 交给图片理解模型时带上这一句问话让它重点看；识别结果按上传时选的方式打码后存回附件，
// 后面追问同一张图直接用存下的结果，不再识别（同一张图片在别处识别过的，图片理解按 sha256 缓存也不再花 token）。
// 每张图在页面上显示成一个步骤“识别图片”。识别失败不让整轮失败：原因记在附件的提醒里，问题里注明没识别出来。
func (s *Service) describeTurnImages(ctx context.Context, conv *Conversation, question *Message, publish event.Sink) []agent.Step {
	if s.opts.Images == nil {
		return nil
	}
	var list []Attachment
	if err := s.db.WithContext(ctx).Select(attachmentColumns).
		Where("conversation_id = ? AND message_id = ? AND kind = ? AND described_by = ''", conv.ID, question.ID, docparse.KindImage).
		Order("id").Find(&list).Error; err != nil || len(list) == 0 {
		return nil
	}
	focus := ""
	if q := strings.TrimSpace(question.Content); q != "" && q != attachmentOnlyQuestion {
		focus = truncateRunes(q, maxFocusRunes)
	}
	var steps []agent.Step
	for i := range list {
		att := &list[i]
		step := agent.Step{CallID: fmt.Sprintf("image-%d", att.ID), Tool: "describe_image", ToolLabel: "识别图片：" + att.Name}
		publish(event.Event{Type: event.TypeToolStart, Data: event.ToolStart{CallID: step.CallID, Tool: step.Tool, ToolLabel: step.ToolLabel}})
		step.Status, step.Summary = s.describeImage(ctx, conv, att, focus)
		publish(event.Event{Type: event.TypeToolEnd, Data: event.ToolEnd{
			CallID: step.CallID, Tool: step.Tool, ToolLabel: step.ToolLabel, Status: step.Status, Summary: step.Summary}})
		steps = append(steps, step)
	}
	return steps
}

// describeImage 识别一张图片附件并存回，返回步骤的状态和摘要。
func (s *Service) describeImage(ctx context.Context, conv *Conversation, att *Attachment, focus string) (string, string) {
	data, _, err := s.files.ReadAll(ctx, att.FileSHA256, MaxAttachmentBytes)
	if err == nil {
		hint := prompts.Render("chat/image-hint.tmpl", map[string]string{"Name": att.Name, "Focus": focus})
		var desc *chatvision.ImageDescription
		// InTurn：这一轮回答已经占着一个全局并发名额，识别图片不再另领（否则名额为 1 时自己等自己）
		desc, err = s.opts.Images.DescribeImage(ctx, chatvision.DescribeRequest{Data: data, UsageKind: UsageKindImage, Hint: hint,
			ProjectID: conv.ProjectID, Environment: conv.Environment, ConversationID: conv.ID, InTurn: true})
		if err == nil {
			content, found := sensitive.ApplySensitive(desc.Text, att.SensitiveMode)
			by := desc.Vendor
			if desc.Model != "" {
				by = strings.TrimPrefix(by+" · "+desc.Model, " · ")
			}
			if by == "" {
				by = "图片理解模型"
			}
			att.Content, att.Sensitive, att.DescribedBy = content, found, by
			att.LineCount, att.Tokens = strings.Count(content, "\n")+1, agent.EstimateTokens(content)
			// 用结构体更新：sensitive 是 JSON 列，要经过 Gorm 的序列化
			if err = s.db.WithContext(ctx).Model(att).Select("content", "sensitive", "described_by", "line_count", "tokens").
				Updates(att).Error; err == nil {
				return string(evidence.StatusOK), "由 " + by + " 识别"
			}
		}
	}
	if errors.Is(err, chatvision.ErrNotConfigured) {
		err = ErrAttachmentImage
	}
	reason := "图片识别失败：" + err.Error()
	log.Printf("会话 #%d：附件 #%d %s", conv.ID, att.ID, reason)
	att.Warnings = append(att.Warnings, reason)
	s.db.WithContext(ctx).Model(att).Select("warnings").Updates(att)
	return string(evidence.StatusError), reason
}

// GetAttachment 读一个附件（含正文）。没发出去的只有上传的人能看；发出去的，能看这个会话的人都能看。
func (s *Service) GetAttachment(ctx context.Context, a Actor, id uint) (*Attachment, error) {
	var att Attachment
	if err := s.db.WithContext(ctx).First(&att, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAttachmentNotFound
		}
		return nil, err
	}
	if !s.canSeeAttachment(ctx, a, &att) {
		return nil, ErrAttachmentNotFound
	}
	return &att, nil
}

// canSeeAttachment 判断这个人能不能看这个附件。
func (s *Service) canSeeAttachment(ctx context.Context, a Actor, att *Attachment) bool {
	if att.MessageID == nil || att.ConversationID == nil {
		return a.All || a.owns(att.OwnerID) || (a.UserID == 0 && att.OwnerID == nil && a.Name == att.OwnerName)
	}
	_, err := s.conversationFor(ctx, a, *att.ConversationID)
	return err == nil
}

// DeleteAttachment 删掉一个还没发出去的附件（页面上点了附件卡片上的“×”或“撤销”）。发出去的附件随会话一起删。
func (s *Service) DeleteAttachment(ctx context.Context, a Actor, id uint) error {
	att, err := s.GetAttachment(ctx, a, id)
	if err != nil {
		return err
	}
	if att.MessageID != nil {
		return errors.New("已经发出去的附件不能单独删除，删会话时会一起删")
	}
	return s.db.WithContext(ctx).Delete(&Attachment{}, id).Error
}

// AttachmentFile 返回附件原件的读取信息（预览、下载用）。
func (s *Service) AttachmentFile(ctx context.Context, a Actor, id uint) (*Attachment, *filestore.Store, error) {
	att, err := s.GetAttachment(ctx, a, id)
	if err != nil {
		return nil, nil, err
	}
	return att, s.files, nil
}

// AttachmentSheet 读 Excel 附件的一屏（预览用）。
func (s *Service) AttachmentSheet(ctx context.Context, a Actor, id uint, sheet string, first, limit int) (*docparse.SheetView, error) {
	att, err := s.GetAttachment(ctx, a, id)
	if err != nil {
		return nil, err
	}
	return fileview.ReadSheet(ctx, s.files, att.FileSHA256, att.Kind, sheet, first, limit)
}

// AttachmentDiagram 读 draw.io / Visio 附件里一页的简图（预览用）。
func (s *Service) AttachmentDiagram(ctx context.Context, a Actor, id uint, page int) (*docparse.DiagramView, error) {
	att, err := s.GetAttachment(ctx, a, id)
	if err != nil {
		return nil, err
	}
	return fileview.ReadDiagram(ctx, s.files, att.FileSHA256, att.Kind, page)
}

// checkAttachments 提问前检查要带的附件：最多 10 个、都还没发出去、是这个人传的、没指定别的会话。
func (s *Service) checkAttachments(ctx context.Context, a Actor, conv *Conversation, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	if len(ids) > MaxAttachmentsPerAsk {
		return fmt.Errorf("每条提问最多带 %d 个附件", MaxAttachmentsPerAsk)
	}
	var list []Attachment
	if err := s.db.WithContext(ctx).Select(attachmentColumns).Where("id IN ?", ids).Find(&list).Error; err != nil {
		return err
	}
	if len(list) != len(uniqueIDs(ids)) {
		return ErrAttachmentNotFound
	}
	for i := range list {
		att := &list[i]
		if att.MessageID != nil {
			return fmt.Errorf("附件 %s 已经发过了，请重新上传", att.Name)
		}
		if att.ConversationID != nil && *att.ConversationID != conv.ID {
			return ErrAttachmentNotFound
		}
		if !s.canSeeAttachment(ctx, a, att) {
			return ErrAttachmentNotFound
		}
	}
	return nil
}

// bindAttachments 把附件绑定到刚保存的提问上（在 turns.begin 的事务里调用）。
func bindAttachments(tx *gorm.DB, conversationID, messageID uint, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	res := tx.Model(&Attachment{}).Where("id IN ? AND message_id IS NULL", ids).
		Updates(map[string]any{"conversation_id": conversationID, "message_id": messageID})
	if res.Error != nil {
		return res.Error
	}
	if int(res.RowsAffected) != len(uniqueIDs(ids)) {
		return errors.New("附件已经被发送或删除，请重新上传")
	}
	return nil
}

func uniqueIDs(ids []uint) map[uint]bool {
	out := make(map[uint]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// attachmentsByMessage 读一批消息的附件（不含正文），按消息分组，消息列表显示附件卡片用。
func (s *Service) attachmentsByMessage(ctx context.Context, conversationID uint) (map[uint][]Attachment, error) {
	var list []Attachment
	if err := s.db.WithContext(ctx).Select(attachmentColumns).
		Where("conversation_id = ? AND message_id IS NOT NULL", conversationID).Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	out := map[uint][]Attachment{}
	for _, att := range list {
		out[*att.MessageID] = append(out[*att.MessageID], att)
	}
	return out, nil
}

// attachmentContext 准备本轮和附件有关的内容：
//   - question：问题 + 本轮附件的内容（每行带行号，合计约 3 万 token 以内），每个附件记一条证据；
//   - listing：系统提示词里“本会话的附件”一段（会话里全部附件的清单），没有附件时为空；
//   - docs：read_attachment 能读的附件。
func (s *Service) attachmentContext(ctx context.Context, conv *Conversation, question *Message,
	recorder *evidence.Recorder) (string, string, []tools.AttachmentDoc, error) {
	var list []Attachment
	if err := s.db.WithContext(ctx).Select(attachmentColumns).
		Where("conversation_id = ? AND message_id IS NOT NULL AND message_id <= ?", conv.ID, question.ID).
		Order("id").Find(&list).Error; err != nil {
		return "", "", nil, fmt.Errorf("读取附件失败: %w", err)
	}
	if len(list) == 0 {
		return question.Content, "", nil, nil
	}
	docs := make([]tools.AttachmentDoc, 0, len(list))
	var listing struct{ Items []listedAttachment }
	for _, att := range list {
		id := att.ID
		doc := tools.AttachmentDoc{ID: att.ID, Name: att.Name, Kind: att.Kind, Language: att.Language, Lines: att.LineCount,
			Load: func(ctx context.Context) (string, error) { return s.attachmentContent(ctx, id) }}
		docs = append(docs, doc)
		listing.Items = append(listing.Items, listedAttachment{Key: doc.Key(), Name: att.Name, Kind: kindLabel(att.Kind, att.Language),
			Lines: att.LineCount, Masked: maskedNote(att.Sensitive), ThisTurn: *att.MessageID == question.ID})
	}

	var inline struct{ Items []inlineAttachment }
	budget := attachmentPromptTokens
	for _, doc := range docs {
		att := findAttachment(list, doc.ID)
		if *att.MessageID != question.ID {
			continue
		}
		item := inlineAttachment{Key: doc.Key(), Name: att.Name, Lines: att.LineCount}
		if att.imagePending() {
			// 发送时识别失败了：如实告诉模型，不让它猜图里有什么
			reason := "图片没有识别出来"
			if len(att.Warnings) > 0 {
				reason = att.Warnings[len(att.Warnings)-1]
			}
			item.Pending, item.Reason = true, reason
			item.Evidence = recorder.Add(attachmentEvidence(att, 0, 0, "", reason)).ID
			inline.Items = append(inline.Items, item)
			continue
		}
		content, err := doc.Load(ctx)
		if err != nil {
			return "", "", nil, err
		}
		slice := tools.SliceLines(content, 1, att.LineCount, att.LineCount, max(budget, 0)*2)
		used := agent.EstimateTokens(slice.Numbered)
		if budget <= 0 || slice.Numbered == "" {
			item.Skipped = true
			item.Evidence = recorder.Add(attachmentEvidence(att, 0, 0, "", "内容没有放进问题（本轮附件太多），需要时用 read_attachment 读取")).ID
			inline.Items = append(inline.Items, item)
			continue
		}
		// 按 token 再收紧一次（SliceLines 按字数截，英文代码的 token 比字数少）。
		for used > budget && slice.To > slice.From {
			slice = tools.SliceLines(content, 1, slice.From+(slice.To-slice.From)*3/4, att.LineCount, budget*2)
			used = agent.EstimateTokens(slice.Numbered)
		}
		budget -= used
		summary := fmt.Sprintf("全文 %d 行", att.LineCount)
		if slice.To < att.LineCount {
			summary = fmt.Sprintf("前 %d 行（共 %d 行）", slice.To, att.LineCount)
		}
		if att.Kind == docparse.KindImage {
			summary = "图片的识别结果（" + strings.TrimSpace(att.DescribedBy+" 识别") + "）"
		}
		item.Evidence = recorder.Add(attachmentEvidence(att, slice.From, slice.To, slice.Plain, summary)).ID
		item.Kind = kindLabel(att.Kind, att.Language)
		item.Image, item.Width, item.Height, item.DescribedBy = att.Kind == docparse.KindImage, att.Width, att.Height, describedByNote(att.DescribedBy)
		item.Masked = strings.TrimPrefix(maskedNote(att.Sensitive), "，")
		item.Language, item.Numbered = att.Language, slice.Numbered
		item.Truncated, item.Shown, item.Next = slice.To < att.LineCount, slice.To, slice.To+1
		inline.Items = append(inline.Items, item)
	}
	questionText := question.Content
	if len(inline.Items) > 0 {
		questionText += prompts.Render("chat/attachments-question.tmpl", inline)
	}
	return questionText, prompts.Render("chat/attachments-listing.tmpl", listing), docs, nil
}

// listedAttachment 是系统提示词“本会话的附件”里的一行（prompts/chat/attachments-listing.tmpl）。
type listedAttachment struct {
	Key, Name, Kind string
	Lines           int
	Masked          string // 例如“，已打码 1 处”，没打码为空
	ThisTurn        bool   // 本轮上传的（否则是之前的提问带的）
}

// inlineAttachment 是接在问题后面的一个本轮附件（prompts/chat/attachments-question.tmpl）。
type inlineAttachment struct {
	Key, Name, Evidence string
	Lines               int
	Pending             bool // 图片发送时没识别出来，Reason 是原因
	Reason              string
	Skipped             bool // 本轮附件太多，内容没放进来
	Kind                string
	Image               bool // 图片：下面是识别结果
	Width, Height       int
	DescribedBy         string // 例如“（智谱 · glm-4.6v）”
	Masked              string // 例如“已打码 1 处”
	Language, Numbered  string // 代码块的语言、带行号的内容
	Truncated           bool   // 只放了前 Shown 行，后面的从第 Next 行读
	Shown, Next         int
}

// attachmentEvidence 是“本轮附件放进了问题”的证据。
func attachmentEvidence(att *Attachment, from, to int, detail, summary string) evidence.Evidence {
	item := evidence.Evidence{
		Kind: evidence.KindAttachment, Title: "附件：" + att.Name, Query: fmt.Sprintf("A%d", att.ID),
		Status: evidence.StatusOK, Summary: summary, Detail: truncateRunes(detail, 4000),
		Attachment: &evidence.AttachmentRef{ID: att.ID, Name: att.Name, Kind: att.Kind, StartLine: from, EndLine: to},
	}
	if to == 0 {
		item.Status = evidence.StatusEmpty
	}
	return item
}

func findAttachment(list []Attachment, id uint) *Attachment {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

// attachmentContent 读附件的正文。
func (s *Service) attachmentContent(ctx context.Context, id uint) (string, error) {
	var content string
	err := s.db.WithContext(ctx).Model(&Attachment{}).Where("id = ?", id).Pluck("content", &content).Error
	return content, err
}

// kindLabel 是附件类型的说法，例如“bash 代码”“Word 文档的文字版”。
func kindLabel(kind, language string) string {
	switch kind {
	case docparse.KindCode:
		if language != "" {
			return language + " 代码"
		}
		return "代码或纯文字"
	case docparse.KindDocx:
		return "Word 文档的文字版"
	case docparse.KindXlsx:
		return "Excel 表格的文字版"
	case docparse.KindPptx:
		return "PPT 的文字版"
	case docparse.KindPDF:
		return "PDF 的文字版"
	case docparse.KindCSV:
		return "CSV 表格"
	case docparse.KindImage:
		return "图片的识别结果"
	case docparse.KindDrawio:
		return "draw.io 图的文字版（节点和连线）"
	case docparse.KindVisio:
		return "Visio 图的文字版（节点和连线）"
	default:
		return "文字"
	}
}

// maskedNote 是“已打码 N 处”的说明，没有打码时为空。
func maskedNote(counts []sensitive.SensitiveCount) string {
	n := 0
	for _, c := range counts {
		if c.Masked {
			n += c.Count
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("，已打码 %d 处", n)
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "……"
}

// describedByNote 是“（DeepSeek · deepseek-flash）”这样的说明，不知道是谁识别的时为空。
func describedByNote(by string) string {
	if by == "" {
		return ""
	}
	return "（" + by + "）"
}

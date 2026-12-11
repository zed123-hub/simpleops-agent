package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/vision"
)

// 识别一张单独的图片（聊天里发的图片，见 docs/design/18 第 7 节）。
// 和知识库共用图片理解模型的设置和识别结果缓存（kb_image_texts，按图片内容的 SHA-256）：
// 同一张截图先发在对话里、后来又放进知识库（或者反过来），只识别一次。

// ErrVisionNotConfigured 表示还没有配置图片理解模型。
var ErrVisionNotConfigured = errors.New("还没有配置图片理解模型")

// DescribeRequest 是一次单独图片的识别。
type DescribeRequest struct {
	Data []byte // 原始图片
	Hint string // 图片的来历，帮模型理解上下文，例如“用户在运维对话里发的截图《xx.png》”
	// 用量记在哪里：项目环境、会话、种类（例如 chat_image）。
	ProjectID      string
	Environment    string
	ConversationID uint
	UsageKind      string
	// InTurn：调用方是一轮对话回答（对话里的图片点发送时才识别），这一轮已经占着一个全局并发名额，
	// 不再另领：否则名额只有 1 个（或几轮同时识别图片把名额占满）时，回答会一直等它自己占着的名额。
	InTurn bool
}

// ImageDescription 是识别结果。
type ImageDescription struct {
	Text   string // 整理过的识别结果（vision.Normalize），按固定格式：图片类型、描述、图里的文字、流程图
	Vendor string // 图片发给了谁（厂商名，自定义接口是域名）
	Model  string
	Cached bool // 用的是以前的识别结果（没有再调用模型）
}

// VisionVendor 返回图片会发给谁和模型名；没配置时 ok 为 false。
func (s *Service) VisionVendor(ctx context.Context) (vendor, model string, ok bool) {
	cfg, err := s.savedVision(ctx)
	if err != nil || cfg == nil {
		return "", "", false
	}
	return vendorName(cfg.settings.Provider, cfg.settings.BaseURL), cfg.settings.Model, true
}

// DescribeImage 识别一张图片：有缓存直接用；没有就缩小图片 → 领全局并发名额（InTurn 时不领）→ 调模型 → 写缓存 → 记用量。
// 没配置图片理解模型时返回 ErrVisionNotConfigured。
func (s *Service) DescribeImage(ctx context.Context, req DescribeRequest) (*ImageDescription, error) {
	cfg, err := s.savedVision(ctx)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, ErrVisionNotConfigured
	}
	sum := sha256.Sum256(req.Data)
	sha := hex.EncodeToString(sum[:])
	vendor := vendorName(cfg.settings.Provider, cfg.settings.BaseURL)

	var cached struct {
		Text     string
		Provider string
		Model    string
	}
	err = s.db.WithContext(ctx).Table("kb_image_texts").Select("text", "provider", "model").
		Where("sha256 = ?", sha).Take(&cached).Error
	switch {
	case err == nil && cached.Text != "":
		return &ImageDescription{Text: cached.Text, Vendor: vendorName(cached.Provider, ""), Model: cached.Model, Cached: true}, nil
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, err
	}

	img, err := vision.Prepare(req.Data)
	if err != nil {
		return nil, err
	}
	if s.visionRT.Gate != nil && !req.InTurn {
		release, err := s.visionRT.Gate(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	res, err := cfg.client().Describe(ctx, img, req.Hint)
	if err != nil {
		return nil, err
	}
	row := map[string]any{
		"sha256": sha, "text": res.Text, "provider": cfg.settings.Provider, "model": cfg.settings.Model,
		"width": img.Width, "height": img.Height, "input_tokens": res.InputTokens, "output_tokens": res.OutputTokens,
		"created_at": s.now(),
	}
	if err := s.db.WithContext(ctx).Table("kb_image_texts").Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "sha256"}},
		DoUpdates: clause.AssignmentColumns([]string{"text", "provider", "model", "width", "height", "input_tokens", "output_tokens", "created_at"}),
	}).Create(row).Error; err != nil {
		s.log.Warn("保存图片识别结果失败", "error", err)
	}
	if s.visionRT.Usage != nil {
		if err := s.visionRT.Usage.Add(ctx, usage.Record{
			Provider: vendor, Model: cfg.settings.Model,
			ProjectID: req.ProjectID, Environment: req.Environment, ConversationID: req.ConversationID, Kind: req.UsageKind,
			InputTokens: res.InputTokens, OutputTokens: res.OutputTokens, Calls: 1,
		}); err != nil {
			s.log.Warn("记录图片理解用量失败", "error", err)
		}
	}
	return &ImageDescription{Text: res.Text, Vendor: vendor, Model: cfg.settings.Model}, nil
}

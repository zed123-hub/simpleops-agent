package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/vision"
)

// “设定 › 模型 › 图片理解模型”（docs/design/18）：和向量模型一样一张卡片。
//   - 默认不配置：不配置时图片不会发给任何厂商，单独的图片和扫描件不能导入，文件里的图片只留“[图片]”占位；
//   - 选哪家由配置的人定，卡片上写明“图片会发送给 X”；
//   - 保存前先用测试图片真实调用一次（图里有随机数字，模型认对了才算能用）。

// VisionPreset 是“图片理解模型”厂商下拉框的一项（厂商列表在 internal/vision，Agent 的聊天图片也用）。
type VisionPreset = vision.Preset

var visionProviders = vision.Providers

// visionPreset 按 ID 找厂商预设，找不到时当作“其他”。
func visionPreset(id string) VisionPreset { return vision.PresetByID(id) }

// VisionSettings 是保存下来的图片理解模型设置（key 单独加密存在 vision_key_cipher）。
type VisionSettings struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
}

// VisionView 是给页面看的图片理解模型设置（不含 key）。
type VisionView struct {
	Enabled  bool   `json:"enabled"`
	Provider string `json:"provider"`
	Vendor   string `json:"vendor"` // 图片会发送给谁（厂商名，自定义时是接口的域名）
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
	HasKey   bool   `json:"has_key"`
	// 识别情况：缓存了多少张图的结果、有多少篇文档在排队或识别中、多少篇出错。
	CachedImages int64 `json:"cached_images"`
	PendingDocs  int64 `json:"pending_docs"`
	FailedDocs   int64 `json:"failed_docs"`
}

// VisionInput 是页面上填写的图片理解模型设置。
type VisionInput struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
	APIKey   string `json:"api_key"` // 留空表示沿用已保存的 key（接口地址相同时）
	Clear    bool   `json:"clear"`   // 为 true 表示不用图片理解模型
}

// visionView 读图片理解模型的设置和识别情况。
func (s *Service) visionView(ctx context.Context, row *settingsRow) (VisionView, error) {
	v := row.Vision
	view := VisionView{Provider: v.Provider, BaseURL: v.BaseURL, Model: v.Model, HasKey: row.VisionKeyCipher != ""}
	view.Enabled = v.Provider != "" && v.BaseURL != "" && v.Model != ""
	if view.Enabled {
		view.Vendor = vendorName(v.Provider, v.BaseURL)
	}
	db := s.db.WithContext(ctx)
	if err := db.Table("kb_image_texts").Count(&view.CachedImages).Error; err != nil {
		return view, err
	}
	if err := db.Model(&Document{}).Where("deleted_at IS NULL AND image_status IN ?", []string{ImagePending, ImageRunning}).
		Count(&view.PendingDocs).Error; err != nil {
		return view, err
	}
	err := db.Model(&Document{}).Where("deleted_at IS NULL AND image_status = ?", ImageFailed).Count(&view.FailedDocs).Error
	return view, err
}

// vendorName 是“图片会发送给 X”里的 X：预设厂商用名字，其他用接口的域名。
func vendorName(provider, baseURL string) string { return vision.VendorName(provider, baseURL) }

// visionConfig 是检查过的图片理解模型设置（key 已解密）。
type visionConfig struct {
	settings VisionSettings
	key      string
}

func (c visionConfig) client() *vision.Client {
	p := visionPreset(c.settings.Provider)
	return vision.NewClient(p.Config(c.settings.BaseURL, c.settings.Model, c.key))
}

// TestVision 用填写的设置识别一张测试图片（图里有随机数字），确认模型能看图。
func (s *Service) TestVision(ctx context.Context, in VisionInput) (*vision.TestResult, error) {
	cfg, err := s.resolveVision(ctx, in)
	if err != nil {
		return nil, err
	}
	return cfg.client().Test(ctx)
}

// SaveVision 保存（或清除）图片理解模型。保存前先测试一次。
func (s *Service) SaveVision(ctx context.Context, in VisionInput, by string) (*VisionView, error) {
	updates := map[string]any{"updated_by": by, "updated_at": s.now()}
	if in.Clear {
		updates["vision"] = `{}`
		updates["vision_key_cipher"] = ""
	} else {
		cfg, err := s.resolveVision(ctx, in)
		if err != nil {
			return nil, err
		}
		if _, err := cfg.client().Test(ctx); err != nil {
			return nil, err
		}
		cipher := ""
		if cfg.key != "" {
			if cipher, err = s.sealer.Seal(cfg.key); err != nil {
				return nil, err
			}
		}
		updates["vision"] = gorm.Expr("?::jsonb", mustJSON(cfg.settings))
		updates["vision_key_cipher"] = cipher
	}
	if err := s.db.WithContext(ctx).Model(&settingsRow{}).Where("id = 1").Updates(updates).Error; err != nil {
		return nil, err
	}
	row, err := s.settingsRow(ctx)
	if err != nil {
		return nil, err
	}
	view, err := s.visionView(ctx, row)
	return &view, err
}

// resolveVision 检查页面填写的设置；key 留空时沿用接口地址相同的已保存 key。
func (s *Service) resolveVision(ctx context.Context, in VisionInput) (visionConfig, error) {
	preset := visionPreset(in.Provider)
	cfg := visionConfig{
		settings: VisionSettings{
			Provider: preset.ID,
			BaseURL:  strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
			Model:    strings.TrimSpace(in.Model),
		},
		key: strings.TrimSpace(in.APIKey),
	}
	if err := checkHTTPURL(cfg.settings.BaseURL, "接口地址"); err != nil {
		return cfg, err
	}
	if cfg.settings.Model == "" {
		return cfg, fmt.Errorf("%w：请填写模型名", ErrInvalid)
	}
	if cfg.key == "" {
		row, err := s.settingsRow(ctx)
		if err != nil {
			return cfg, err
		}
		if row.Vision.BaseURL == cfg.settings.BaseURL && row.VisionKeyCipher != "" {
			key, err := s.sealer.Open(row.VisionKeyCipher)
			if err != nil {
				return cfg, errors.New("已保存的 key 无法解密（secret.key 可能换过），请重新填写 key")
			}
			cfg.key = key
		}
	}
	if preset.NeedKey && cfg.key == "" {
		return cfg, fmt.Errorf("%w：请填写 API Key", ErrInvalid)
	}
	return cfg, nil
}

// savedVision 返回已保存的图片理解模型；没配置时返回 nil。
func (s *Service) savedVision(ctx context.Context) (*visionConfig, error) {
	row, err := s.settingsRow(ctx)
	if err != nil {
		return nil, err
	}
	v := row.Vision
	if v.Provider == "" || v.BaseURL == "" || v.Model == "" {
		return nil, nil
	}
	cfg := &visionConfig{settings: v}
	if row.VisionKeyCipher != "" {
		if cfg.key, err = s.sealer.Open(row.VisionKeyCipher); err != nil {
			return nil, errors.New("图片理解模型的 key 无法解密，请在“设定 › 模型”里重新填写")
		}
	}
	return cfg, nil
}

// VisionEnabled 返回是否配置了图片理解模型（聊天附件据此决定收不收图片）。查询出错时当作没配置。
func (s *Service) VisionEnabled(ctx context.Context) bool {
	cfg, err := s.savedVision(ctx)
	return err == nil && cfg != nil
}

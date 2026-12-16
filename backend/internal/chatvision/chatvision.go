// Package chatvision 识别聊天里发的图片：图片先交给“图片理解模型”变成文字，再交给对话模型。
//
// 以前这个设置和知识库共用；知识库拆成独立平台以后，Agent 在“设定 › 模型”里有自己的图片理解模型，
// 知识库平台另配一个识别文档里的图片。两边可以选同一家、同一个模型。
//
// 设置存在 app_settings 表 name='chat_vision' 的一行里，key 用 secret.key 加密。
//   - 默认不配置：不配置时图片不会发给任何厂商，聊天里也不收图片附件；
//   - 选哪家由配置的人定，卡片上写明“图片会发送给 X”；
//   - 保存前先用测试图片真实调用一次（图里有随机数字，模型认对了才算能用）。
package chatvision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/vision"
)

// ErrNotConfigured 表示还没有配置图片理解模型。
var ErrNotConfigured = errors.New("还没有配置图片理解模型")

// ErrInvalid 表示页面填的设置不对。
var ErrInvalid = errors.New("参数不对")

const rowName = "chat_vision"

// saved 是存下来的设置。
type saved struct {
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	KeyCipher string `json:"key_cipher,omitempty"`
}

func (s saved) enabled() bool { return s.Provider != "" && s.BaseURL != "" && s.Model != "" }

// View 是给页面看的设置（不含 key）。
type View struct {
	Enabled   bool            `json:"enabled"`
	Provider  string          `json:"provider"`
	Vendor    string          `json:"vendor"` // 图片会发送给谁（厂商名，自定义时是接口的域名）
	BaseURL   string          `json:"base_url"`
	Model     string          `json:"model"`
	HasKey    bool            `json:"has_key"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	Providers []vision.Preset `json:"providers"`
}

// Input 是页面上填写的设置。
type Input struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
	APIKey   string `json:"api_key"` // 留空表示沿用已保存的 key（接口地址相同时）
	Clear    bool   `json:"clear"`   // 为 true 表示不用图片理解模型
}

// DescribeRequest 是一次图片识别。
type DescribeRequest struct {
	Data []byte // 原始图片
	Hint string // 图片的来历，帮模型理解上下文，例如“用户在运维对话里发的截图《xx.png》”
	// 用量记在哪里：项目环境、会话、种类（例如 chat_image）。
	ProjectID      string
	Environment    string
	ConversationID uint
	UsageKind      string
	// InTurn：调用方是一轮对话回答，这一轮已经占着一个全局并发名额，不再另领
	// （否则名额只有 1 个时，回答会一直等它自己占着的名额）。
	InTurn bool
}

// ImageDescription 是识别结果。
type ImageDescription struct {
	Text   string // 整理过的识别结果（vision.Normalize）
	Vendor string // 图片发给了谁
	Model  string
}

// Gate 领一个全局并发名额，返回归还函数（和对话共用同时回答上限）。
type Gate func(ctx context.Context) (func(), error)

// Service 读写聊天图片理解模型的设置，并识别图片。
type Service struct {
	db     *gorm.DB
	sealer *secretbox.Sealer
	gate   Gate
	usage  *usage.Service
	log    *slog.Logger
	now    func() time.Time
}

// New 创建服务。
func New(db *gorm.DB, sealer *secretbox.Sealer, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{db: db, sealer: sealer, log: logger, now: func() time.Time { return time.Now().UTC() }}
}

// SetRuntime 设置并发名额和用量记录（对话服务建好以后才有）。
func (s *Service) SetRuntime(gate Gate, u *usage.Service) {
	s.gate, s.usage = gate, u
}

// row 是 app_settings 表的一行。
type row struct {
	Name      string `gorm:"primaryKey"`
	Value     []byte `gorm:"type:jsonb"`
	UpdatedBy string
	UpdatedAt time.Time
}

func (row) TableName() string { return "app_settings" }

func (s *Service) load(ctx context.Context) (saved, string, error) {
	var rows []row
	if err := s.db.WithContext(ctx).Where("name = ?", rowName).Limit(1).Find(&rows).Error; err != nil {
		return saved{}, "", err
	}
	if len(rows) == 0 {
		return saved{}, "", nil
	}
	var v saved
	if err := json.Unmarshal(rows[0].Value, &v); err != nil {
		return saved{}, "", nil
	}
	return v, rows[0].UpdatedBy, nil
}

// View 返回给页面看的设置。
func (s *Service) View(ctx context.Context) (*View, error) {
	v, by, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	view := &View{Provider: v.Provider, BaseURL: v.BaseURL, Model: v.Model, HasKey: v.KeyCipher != "",
		Enabled: v.enabled(), UpdatedBy: by, Providers: vision.Providers}
	if view.Enabled {
		view.Vendor = vision.VendorName(v.Provider, v.BaseURL)
	}
	return view, nil
}

// config 是检查过的设置（key 已解密）。
type config struct {
	settings saved
	key      string
}

func (c config) client() *vision.Client {
	return vision.NewClient(vision.PresetByID(c.settings.Provider).Config(c.settings.BaseURL, c.settings.Model, c.key))
}

// Test 用填写的设置识别一张测试图片（图里有随机数字），确认模型能看图。
func (s *Service) Test(ctx context.Context, in Input) (*vision.TestResult, error) {
	cfg, err := s.resolve(ctx, in)
	if err != nil {
		return nil, err
	}
	return cfg.client().Test(ctx)
}

// Save 保存（或清除）设置。保存前先测试一次。
func (s *Service) Save(ctx context.Context, in Input, by string) (*View, error) {
	value := saved{}
	if !in.Clear {
		cfg, err := s.resolve(ctx, in)
		if err != nil {
			return nil, err
		}
		if _, err := cfg.client().Test(ctx); err != nil {
			return nil, err
		}
		value = cfg.settings
		value.KeyCipher = ""
		if cfg.key != "" {
			if value.KeyCipher, err = s.sealer.Seal(cfg.key); err != nil {
				return nil, err
			}
		}
	}
	body, _ := json.Marshal(value)
	r := row{Name: rowName, Value: body, UpdatedBy: by, UpdatedAt: s.now()}
	if err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_by", "updated_at"}),
	}).Create(&r).Error; err != nil {
		return nil, err
	}
	return s.View(ctx)
}

// resolve 检查页面填写的设置；key 留空时沿用接口地址相同的已保存 key。
func (s *Service) resolve(ctx context.Context, in Input) (config, error) {
	preset := vision.PresetByID(in.Provider)
	cfg := config{
		settings: saved{
			Provider: preset.ID,
			BaseURL:  strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
			Model:    strings.TrimSpace(in.Model),
		},
		key: strings.TrimSpace(in.APIKey),
	}
	u, err := url.Parse(cfg.settings.BaseURL)
	if cfg.settings.BaseURL == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return cfg, fmt.Errorf("%w：接口地址要填完整的 http(s) 地址", ErrInvalid)
	}
	if cfg.settings.Model == "" {
		return cfg, fmt.Errorf("%w：请填写模型名", ErrInvalid)
	}
	if cfg.key == "" {
		old, _, err := s.load(ctx)
		if err != nil {
			return cfg, err
		}
		if old.BaseURL == cfg.settings.BaseURL && old.KeyCipher != "" {
			key, err := s.sealer.Open(old.KeyCipher)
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

// current 返回已保存的设置；没配置时返回 nil。
func (s *Service) current(ctx context.Context) (*config, error) {
	v, _, err := s.load(ctx)
	if err != nil || !v.enabled() {
		return nil, err
	}
	cfg := &config{settings: v}
	if v.KeyCipher != "" {
		if cfg.key, err = s.sealer.Open(v.KeyCipher); err != nil {
			return nil, errors.New("图片理解模型的 key 无法解密，请在“设定 › 模型”里重新填写")
		}
	}
	return cfg, nil
}

// VisionEnabled 返回是否配置了图片理解模型（聊天附件据此决定收不收图片）。查询出错时当作没配置。
func (s *Service) VisionEnabled(ctx context.Context) bool {
	cfg, err := s.current(ctx)
	return err == nil && cfg != nil
}

// DescribeImage 识别一张图片：缩小图片 → 领全局并发名额（InTurn 时不领）→ 调模型 → 记用量。
// 没配置图片理解模型时返回 ErrNotConfigured。
func (s *Service) DescribeImage(ctx context.Context, req DescribeRequest) (*ImageDescription, error) {
	cfg, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, ErrNotConfigured
	}
	img, err := vision.Prepare(req.Data)
	if err != nil {
		return nil, err
	}
	if s.gate != nil && !req.InTurn {
		release, err := s.gate(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	res, err := cfg.client().Describe(ctx, img, req.Hint)
	if err != nil {
		return nil, err
	}
	vendor := vision.VendorName(cfg.settings.Provider, cfg.settings.BaseURL)
	if s.usage != nil {
		if err := s.usage.Add(ctx, usage.Record{
			Provider: vendor, Model: cfg.settings.Model,
			ProjectID: req.ProjectID, Environment: req.Environment, ConversationID: req.ConversationID, Kind: req.UsageKind,
			InputTokens: res.InputTokens, OutputTokens: res.OutputTokens, Calls: 1,
		}); err != nil {
			s.log.Warn("记录图片理解用量失败", "error", err)
		}
	}
	return &ImageDescription{Text: res.Text, Vendor: vendor, Model: cfg.settings.Model}, nil
}

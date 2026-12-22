package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm/clause"
)

// Options 是“设定 › 通知”最上面的全局选项，对所有渠道、所有事件都生效。
// 存在 app_settings 表 name='notify' 的一行里（和运行设置共用这张表）；没有这一行时全按默认值。
type Options struct {
	// IncludeLink：通知里带不带 SimpleOps 自己页面的链接（“打开故障页面”“打开这次运行”）。
	// 默认不带：群聊和邮件常常在外网、手机上看，内网地址点开也打不开，还把访问地址发了出去。
	// 看通知的人按标题里的编号（故障 #12、任务 #3）在 SimpleOps 里找到对应页面。
	// 打开后，也只有 config.yaml 配了 incidents.public_url 才拼得出链接。
	IncludeLink bool `json:"include_link"`
}

// OptionsView 是 GET 返回给页面的内容。
type OptionsView struct {
	Options
	// PublicURL 是 config.yaml 的 incidents.public_url：链接用它拼出来，为空时打开开关也没有链接。
	PublicURL string     `json:"public_url"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

const optionsRowName = "notify"

// optionsRow 是 app_settings 表的一行。
type optionsRow struct {
	Name      string `gorm:"primaryKey"`
	Value     []byte `gorm:"type:jsonb"`
	UpdatedBy string
	UpdatedAt time.Time
}

func (optionsRow) TableName() string { return "app_settings" }

// SetPublicURL 记下 config.yaml 的 incidents.public_url（页面上提示用；链接本身由故障、任务服务拼）。
func (s *Service) SetPublicURL(u string) { s.publicURL = u }

// Options 读出现在的全局选项。通知不常发，每次直接读库，不做缓存；读失败按默认值（不带链接）。
func (s *Service) Options(ctx context.Context) Options {
	v, _ := s.loadOptions(ctx)
	return v.Options
}

// IncludeLink 表示通知里要不要带 SimpleOps 页面的链接（故障、任务服务拼链接前问它）。
func (s *Service) IncludeLink(ctx context.Context) bool {
	return s.Options(ctx).IncludeLink
}

// OptionsView 返回给页面看的选项。
func (s *Service) OptionsView(ctx context.Context) (OptionsView, error) {
	return s.loadOptions(ctx)
}

func (s *Service) loadOptions(ctx context.Context) (OptionsView, error) {
	view := OptionsView{PublicURL: s.publicURL}
	var rows []optionsRow
	if err := s.db.WithContext(ctx).Where("name = ?", optionsRowName).Limit(1).Find(&rows).Error; err != nil {
		return view, fmt.Errorf("读取通知选项失败: %w", err)
	}
	if len(rows) == 1 {
		var saved Options
		if err := json.Unmarshal(rows[0].Value, &saved); err == nil {
			at := rows[0].UpdatedAt
			view.Options, view.UpdatedBy, view.UpdatedAt = saved, rows[0].UpdatedBy, &at
		}
	}
	return view, nil
}

// SaveOptions 保存全局选项，下一条通知就按新的发。
func (s *Service) SaveOptions(ctx context.Context, o Options, by string) (OptionsView, error) {
	body, _ := json.Marshal(o)
	err := s.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_by", "updated_at"}),
	}).Create(&optionsRow{Name: optionsRowName, Value: body, UpdatedBy: by, UpdatedAt: s.now()}).Error
	if err != nil {
		return OptionsView{}, fmt.Errorf("保存通知选项失败: %w", err)
	}
	return s.loadOptions(ctx)
}

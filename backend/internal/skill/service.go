package skill

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
)

// 本文件是技能的增删改查，以及文件夹、会话上的技能设置。
// 文件夹、会话被删除时，它们的技能设置由 chat 包在同一个事务里删掉。

// 错误。
var (
	ErrNotFound = errors.New("技能不存在")
	ErrInvalid  = errors.New("技能内容不合法")
)

// 长度上限。正文固定加载时会整段写进提示词，太长会挤占模型的上下文。
const (
	maxNameRunes        = 40
	maxDescriptionRunes = 300
	maxContentRunes     = 8000
)

// Service 管理技能。
type Service struct {
	db *gorm.DB
}

// NewService 创建技能服务。
func NewService(db *gorm.DB) *Service {
	return &Service{db: db}
}

// Input 是新建或修改技能时页面提交的内容。
type Input struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Enabled     *bool  `json:"enabled"` // 新建时不填等于启用；修改时不填表示不变
	Operator    string `json:"operator"`
}

// List 列出全部技能，按名字排序。
func (s *Service) List(ctx context.Context) ([]Skill, error) {
	list := []Skill{}
	err := s.db.WithContext(ctx).Order("name").Find(&list).Error
	return list, err
}

// Get 取一个技能。
func (s *Service) Get(ctx context.Context, id uint) (*Skill, error) {
	var sk Skill
	err := s.db.WithContext(ctx).First(&sk, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &sk, err
}

// Create 新建技能。
func (s *Service) Create(ctx context.Context, in Input) (*Skill, error) {
	sk := &Skill{Enabled: true, Version: 1, Kind: "general", Status: "active"}
	if in.Enabled != nil {
		sk.Enabled = *in.Enabled
	}
	if err := s.fill(ctx, sk, in); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Create(sk).Error; err != nil {
		return nil, fmt.Errorf("保存技能失败: %w", err)
	}
	return sk, nil
}

// Update 修改技能的名字、适用场景、正文和开关。
func (s *Service) Update(ctx context.Context, id uint, in Input) (*Skill, error) {
	sk, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Enabled != nil {
		sk.Enabled = *in.Enabled
	}
	old := *sk
	if err := s.fill(ctx, sk, in); err != nil {
		return nil, err
	}
	// 内容变了才升版本（只改开关不算）：先把旧内容存成快照，再保存新内容。
	changed := old.Name != sk.Name || old.Description != sk.Description || old.Content != sk.Content
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if changed {
			snapshot := Version{SkillID: old.ID, Version: max(old.Version, 1), Name: old.Name, Description: old.Description,
				Content: old.Content, UpdatedBy: old.UpdatedBy, SavedAt: time.Now()}
			if err := tx.Save(&snapshot).Error; err != nil {
				return err
			}
			sk.Version = max(old.Version, 1) + 1
		}
		// Select("*") 让 false 的 Enabled 也能写进去（Gorm 默认会跳过零值）。
		return tx.Select("*").Updates(sk).Error
	})
	if err != nil {
		return nil, fmt.Errorf("保存技能失败: %w", err)
	}
	return sk, nil
}

// Versions 列出技能的旧版本（新的在前），不含当前版本。
func (s *Service) Versions(ctx context.Context, id uint) ([]Version, error) {
	list := []Version{}
	err := s.db.WithContext(ctx).Where("skill_id = ?", id).Order("version DESC").Find(&list).Error
	return list, err
}

// SetEnabled 只改全局开关。
func (s *Service) SetEnabled(ctx context.Context, id uint, enabled bool, operator string) (*Skill, error) {
	sk, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	err = s.db.WithContext(ctx).Model(sk).Updates(map[string]any{
		"enabled": enabled, "updated_by": strings.TrimSpace(operator),
	}).Error
	if err != nil {
		return nil, fmt.Errorf("保存技能失败: %w", err)
	}
	sk.Enabled = enabled
	return sk, nil
}

// Delete 删除技能，连同文件夹、会话上对它的设置一起删掉。
// 以前答复里记下的“用到的技能”保留（那是历史记录），只是点不开了。
func (s *Service) Delete(ctx context.Context, id uint) error {
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("skill_id = ?", id).Delete(&FolderSkill{}).Error; err != nil {
			return err
		}
		if err := tx.Where("skill_id = ?", id).Delete(&ConversationSkill{}).Error; err != nil {
			return err
		}
		return tx.Delete(&Skill{}, id).Error
	})
}

// fill 校验页面提交的内容并写进 sk。
func (s *Service) fill(ctx context.Context, sk *Skill, in Input) error {
	name := strings.TrimSpace(in.Name)
	desc := strings.TrimSpace(in.Description)
	content := strings.TrimSpace(in.Content)
	switch {
	case name == "":
		return fmt.Errorf("%w：名字不能为空", ErrInvalid)
	case utf8.RuneCountInString(name) > maxNameRunes:
		return fmt.Errorf("%w：名字最多 %d 个字", ErrInvalid, maxNameRunes)
	case strings.ContainsAny(name, "\n\r\t"):
		return fmt.Errorf("%w：名字不能换行", ErrInvalid)
	case desc == "":
		return fmt.Errorf("%w：适用场景不能为空，Agent 靠它判断什么时候用这个技能", ErrInvalid)
	case utf8.RuneCountInString(desc) > maxDescriptionRunes:
		return fmt.Errorf("%w：适用场景最多 %d 个字", ErrInvalid, maxDescriptionRunes)
	case content == "":
		return fmt.Errorf("%w：排查步骤不能为空", ErrInvalid)
	case utf8.RuneCountInString(content) > maxContentRunes:
		return fmt.Errorf("%w：排查步骤最多 %d 个字，太长会挤占模型的上下文，可以拆成几个技能", ErrInvalid, maxContentRunes)
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&Skill{}).Where("name = ? AND id <> ?", name, sk.ID).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("%w：已经有叫「%s」的技能了", ErrInvalid, name)
	}
	sk.Name, sk.Description, sk.Content = name, desc, content
	sk.UpdatedBy = strings.TrimSpace(in.Operator)
	return nil
}

// FolderSkillIDs 返回文件夹的默认技能。
func (s *Service) FolderSkillIDs(ctx context.Context, folderID uint) ([]uint, error) {
	ids := []uint{}
	err := s.db.WithContext(ctx).Model(&FolderSkill{}).Where("folder_id = ?", folderID).
		Order("skill_id").Pluck("skill_id", &ids).Error
	return ids, err
}

// SetFolderSkills 把文件夹的默认技能整体换成 skillIDs。
func (s *Service) SetFolderSkills(ctx context.Context, folderID uint, skillIDs []uint) error {
	if err := s.checkExist(ctx, skillIDs); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("folder_id = ?", folderID).Delete(&FolderSkill{}).Error; err != nil {
			return err
		}
		for _, id := range uniqueIDs(skillIDs) {
			if err := tx.Create(&FolderSkill{FolderID: folderID, SkillID: id}).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ConversationModes 返回会话上对各技能的设置：技能 ID → include / exclude。
func (s *Service) ConversationModes(ctx context.Context, conversationID uint) (map[uint]string, error) {
	var rows []ConversationSkill
	if err := s.db.WithContext(ctx).Where("conversation_id = ?", conversationID).Find(&rows).Error; err != nil {
		return nil, err
	}
	modes := map[uint]string{}
	for _, r := range rows {
		modes[r.SkillID] = r.Mode
	}
	return modes, nil
}

// SetConversationMode 设置会话对某个技能的态度：指定、排除，或跟随（删除设置）。
func (s *Service) SetConversationMode(ctx context.Context, conversationID, skillID uint, mode string) error {
	if _, err := s.Get(ctx, skillID); err != nil {
		return err
	}
	db := s.db.WithContext(ctx)
	switch mode {
	case ModeInherit:
		return db.Where("conversation_id = ? AND skill_id = ?", conversationID, skillID).Delete(&ConversationSkill{}).Error
	case ModeInclude, ModeExclude:
		row := ConversationSkill{ConversationID: conversationID, SkillID: skillID, Mode: mode}
		return db.Save(&row).Error
	default:
		return fmt.Errorf("%w：不认识的设置 %q（只能是 include、exclude、inherit）", ErrInvalid, mode)
	}
}

// Exist 确认这些技能都存在（任务指定技能时校验）。
func (s *Service) Exist(ctx context.Context, ids []uint) error { return s.checkExist(ctx, ids) }

// checkExist 确认这些技能都存在。
func (s *Service) checkExist(ctx context.Context, ids []uint) error {
	ids = uniqueIDs(ids)
	if len(ids) == 0 {
		return nil
	}
	var count int64
	if err := s.db.WithContext(ctx).Model(&Skill{}).Where("id IN ?", ids).Count(&count).Error; err != nil {
		return err
	}
	if int(count) != len(ids) {
		return ErrNotFound
	}
	return nil
}

// uniqueIDs 去掉重复的 ID，保持原顺序。
func uniqueIDs(ids []uint) []uint {
	seen := map[uint]bool{}
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

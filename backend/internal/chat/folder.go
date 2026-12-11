package chat

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
)

// 本文件是会话文件夹：像文件夹一样把会话分组管理。
// 文件夹只有一层，属于某个项目环境和某个账号（只有主人能看）；删除文件夹时，里面的会话移回“未归类”，不会被删除。

// ErrFolderNotFound 表示文件夹不存在。
var ErrFolderNotFound = errors.New("文件夹不存在")

// CreateFolder 新建文件夹，主人是调用者。同一个人在同一个项目环境里的文件夹不能重名。
func (s *Service) CreateFolder(ctx context.Context, a Actor, scope inventory.Scope, name string) (*Folder, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, err
	}
	name, err := cleanName(name, "文件夹名")
	if err != nil {
		return nil, err
	}
	ownerID, ownerName := a.ownerFields()
	if err := s.checkFolderNameFree(ctx, scope, ownerID, name, 0); err != nil {
		return nil, err
	}
	folder := &Folder{ProjectID: scope.ProjectID, Environment: scope.Environment, Name: name, OwnerID: ownerID, OwnerName: ownerName}
	if err := s.db.WithContext(ctx).Create(folder).Error; err != nil {
		return nil, fmt.Errorf("保存文件夹失败: %w", err)
	}
	return folder, nil
}

// ListFolders 列出调用者在项目环境里的文件夹，按名字排序（安装令牌、本机开发列出全部）。
func (s *Service) ListFolders(ctx context.Context, a Actor, scope inventory.Scope) ([]Folder, error) {
	list := []Folder{}
	q := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment)
	if !a.All {
		q = q.Where("owner_id = ?", a.UserID)
	}
	err := q.Order("name").Find(&list).Error
	return list, err
}

// RenameFolder 修改文件夹名。
func (s *Service) RenameFolder(ctx context.Context, a Actor, id uint, name string) (*Folder, error) {
	name, err := cleanName(name, "文件夹名")
	if err != nil {
		return nil, err
	}
	folder, err := s.folderFor(ctx, a, id)
	if err != nil {
		return nil, err
	}
	scope := inventory.Scope{ProjectID: folder.ProjectID, Environment: folder.Environment}
	if err := s.checkFolderNameFree(ctx, scope, folder.OwnerID, name, folder.ID); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Model(folder).Update("name", name).Error; err != nil {
		return nil, fmt.Errorf("修改文件夹名失败: %w", err)
	}
	return folder, nil
}

// DeleteFolder 删除文件夹。里面的会话移回“未归类”，不会被删除。
func (s *Service) DeleteFolder(ctx context.Context, a Actor, id uint) error {
	if _, err := s.folderFor(ctx, a, id); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Conversation{}).Where("folder_id = ?", id).UpdateColumn("folder_id", nil).Error; err != nil {
			return fmt.Errorf("移出文件夹里的会话失败: %w", err)
		}
		// 文件夹的默认技能设置一起删掉（技能本身不动）。
		if s.settings.Skills != nil {
			if err := tx.Where("folder_id = ?", id).Delete(&skill.FolderSkill{}).Error; err != nil {
				return fmt.Errorf("删除文件夹的默认技能失败: %w", err)
			}
		}
		if err := tx.Delete(&Folder{}, id).Error; err != nil {
			return fmt.Errorf("删除文件夹失败: %w", err)
		}
		return nil
	})
}

// getFolder 按 ID 读取文件夹。
func (s *Service) getFolder(ctx context.Context, id uint) (*Folder, error) {
	var folder Folder
	if err := s.db.WithContext(ctx).First(&folder, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrFolderNotFound
		}
		return nil, err
	}
	return &folder, nil
}

// checkFolderNameFree 检查同一个人在同一项目环境里是否已有同名文件夹（exceptID 是正在改名的文件夹自己）。
func (s *Service) checkFolderNameFree(ctx context.Context, scope inventory.Scope, ownerID *uint, name string, exceptID uint) error {
	var count int64
	q := s.db.WithContext(ctx).Model(&Folder{}).
		Where("project_id = ? AND environment = ? AND name = ? AND id <> ?", scope.ProjectID, scope.Environment, name, exceptID)
	if ownerID == nil {
		q = q.Where("owner_id IS NULL")
	} else {
		q = q.Where("owner_id = ?", *ownerID)
	}
	err := q.Count(&count).Error
	if err != nil {
		return err
	}
	if count > 0 {
		return fmt.Errorf("已经有名为“%s”的文件夹", name)
	}
	return nil
}

// GetFolder 取一个文件夹并检查权限（设定文件夹默认技能时用来确认文件夹存在、是自己的）。
func (s *Service) GetFolder(ctx context.Context, a Actor, id uint) (*Folder, error) {
	return s.folderFor(ctx, a, id)
}

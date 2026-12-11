package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// 目录树（见 docs/design/12 3.8 节）：每个库一棵（环境库、项目通用库各一棵，见 docs/design/19），目录可以新建、改名、移动、删除。
// 删除目录会把里面的子目录一起删掉、文档一起放进回收站；文档恢复时如果原目录已删除，放回根目录。
// 目录只能在本库里移动；整个目录换到别的库用 MoveFolderToLibrary（只有管理员能做）。

// FolderIncidents 是程序自动建的目录名：已解决故障生成的复盘草稿放这里。
const FolderIncidents = "故障复盘"

const maxFolderNameRunes = 100

// ListFolders 列出一个库的全部目录（不含已删除的），页面自己拼成树。
func (s *Service) ListFolders(ctx context.Context, lib Library) ([]Folder, error) {
	var folders []Folder
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ? AND deleted_at IS NULL", lib.ProjectID, lib.Environment).
		Order("name").Find(&folders).Error
	return folders, err
}

// CreateFolder 在库的 parentID 下新建目录（parentID 为空表示库的根目录）。
func (s *Service) CreateFolder(ctx context.Context, lib Library, parentID *uint, name, by string) (*Folder, error) {
	name, err := cleanFolderName(name)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(lib.ProjectID) == "" {
		return nil, fmt.Errorf("%w：没有指定项目", ErrInvalid)
	}
	folder := Folder{ProjectID: lib.ProjectID, Environment: lib.Environment, ParentID: parentID, Name: name, CreatedBy: by}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if parentID != nil {
			if _, err := loadFolder(tx, &lib, *parentID); err != nil {
				return err
			}
		}
		return tx.Create(&folder).Error
	})
	if storage.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return &folder, nil
}

// RenameFolder 给目录改名。
func (s *Service) RenameFolder(ctx context.Context, id uint, name string) (*Folder, error) {
	name, err := cleanFolderName(name)
	if err != nil {
		return nil, err
	}
	var folder Folder
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := loadFolder(tx, nil, id)
		if err != nil {
			return err
		}
		folder = *f
		folder.Name = name
		return tx.Model(&folder).Updates(map[string]any{"name": name, "updated_at": s.now()}).Error
	})
	if storage.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return &folder, nil
}

// MoveFolder 在本库里把目录移到 newParent 下（为空表示移到库的根目录）。不能移到自己或自己的子目录里。
func (s *Service) MoveFolder(ctx context.Context, id uint, newParent *uint) (*Folder, error) {
	var folder Folder
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := loadFolder(tx, nil, id)
		if err != nil {
			return err
		}
		folder = *f
		lib := folder.Library()
		if newParent != nil {
			// 从新的父目录一路往上走到根，路上遇到自己就说明会形成环。
			cursor := newParent
			for depth := 0; cursor != nil; depth++ {
				if *cursor == id {
					return fmt.Errorf("%w：不能把目录移到它自己或它的子目录里", ErrInvalid)
				}
				parent, err := loadFolder(tx, &lib, *cursor) // 别的库里的目录当成不存在
				if err != nil {
					return err
				}
				if depth > 100 {
					return fmt.Errorf("%w：目录层级太深", ErrInvalid)
				}
				cursor = parent.ParentID
			}
		}
		folder.ParentID = newParent
		return tx.Model(&folder).Updates(map[string]any{"parent_id": newParent, "updated_at": s.now()}).Error
	})
	if storage.IsUniqueViolation(err) {
		return nil, ErrNameTaken
	}
	if err != nil {
		return nil, err
	}
	return &folder, nil
}

// DeleteFolder 删除目录和它下面的全部子目录，里面的文档进回收站。返回放进回收站的文档数。
func (s *Service) DeleteFolder(ctx context.Context, id uint, by string) (int64, error) {
	var moved int64
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := loadFolder(tx, nil, id); err != nil {
			return err
		}
		ids, err := folderTree(tx, id, false)
		if err != nil {
			return err
		}
		now := s.now()
		res := tx.Model(&Document{}).
			Where("folder_id IN ? AND deleted_at IS NULL", ids).
			Updates(map[string]any{"deleted_at": now, "deleted_by": by})
		if res.Error != nil {
			return res.Error
		}
		moved = res.RowsAffected
		return tx.Model(&Folder{}).Where("id IN ?", ids).Updates(map[string]any{"deleted_at": now, "updated_at": now}).Error
	})
	return moved, err
}

// folderTree 用递归查询找出目录和它的全部子目录；withDeleted 为 true 时连已删除的子目录也算。
func folderTree(tx *gorm.DB, id uint, withDeleted bool) ([]uint, error) {
	cond := " AND f.deleted_at IS NULL"
	if withDeleted {
		cond = ""
	}
	var ids []uint
	err := tx.Raw(`
		WITH RECURSIVE tree AS (
			SELECT id FROM kb_folders WHERE id = ?
			UNION ALL
			SELECT f.id FROM kb_folders f JOIN tree t ON f.parent_id = t.id WHERE true`+cond+`
		)
		SELECT id FROM tree`, id).Scan(&ids).Error
	return ids, err
}

// ensureFolderPath 在库里找到或建出一串目录（例如 zip 里的 "应急预案/数据库"），返回最后一级的 ID。
// path 为空时返回 parent 本身。
func (s *Service) ensureFolderPath(tx *gorm.DB, lib Library, parent *uint, path []string, by string) (*uint, error) {
	current := parent
	for _, raw := range path {
		name, err := cleanFolderName(raw)
		if err != nil {
			return nil, err
		}
		var existing Folder
		q := tx.Where("project_id = ? AND environment = ? AND name = ? AND deleted_at IS NULL", lib.ProjectID, lib.Environment, name)
		if current == nil {
			q = q.Where("parent_id IS NULL")
		} else {
			q = q.Where("parent_id = ?", *current)
		}
		err = q.First(&existing).Error
		switch {
		case err == nil:
			id := existing.ID
			current = &id
		case errors.Is(err, gorm.ErrRecordNotFound):
			folder := Folder{ProjectID: lib.ProjectID, Environment: lib.Environment, ParentID: current, Name: name, CreatedBy: by}
			if err := tx.Create(&folder).Error; err != nil {
				return nil, err
			}
			id := folder.ID
			current = &id
		default:
			return nil, err
		}
	}
	return current, nil
}

// folderPath 返回目录从根开始的名字，例如 ["应急预案", "数据库"]，用于页面显示位置。
func (s *Service) folderPath(ctx context.Context, id *uint) ([]string, error) {
	names := []string{} // 未归类时返回 []（不是 null），网页直接用 .length
	for depth := 0; id != nil && depth < 100; depth++ {
		var f Folder
		if err := s.db.WithContext(ctx).First(&f, *id).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				break
			}
			return nil, err
		}
		names = append([]string{f.Name}, names...)
		id = f.ParentID
	}
	return names, nil
}

// folderPaths 一次读出项目的全部目录，返回 目录 ID → 目录路径（从根开始的目录名）。检索结果算知识库路径用：
// 一个项目的目录一般只有几十个，一次读完比逐个往上找省查询。
func (s *Service) folderPaths(ctx context.Context, projectID string) (map[uint][]string, error) {
	var all []Folder
	if err := s.db.WithContext(ctx).Select("id", "parent_id", "name").
		Where("project_id = ? AND deleted_at IS NULL", projectID).Find(&all).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint]Folder, len(all))
	for _, f := range all {
		byID[f.ID] = f
	}
	paths := make(map[uint][]string, len(all))
	for _, f := range all {
		var names []string
		for cur, depth := f, 0; depth < 100; depth++ {
			names = append([]string{cur.Name}, names...)
			parent, ok := byID[ptrValue(cur.ParentID)]
			if cur.ParentID == nil || !ok {
				break
			}
			cur = parent
		}
		paths[f.ID] = names
	}
	return paths, nil
}

// KBPath 是文档在知识库里的路径，以知识库为根：KBPath(["运维手册", "数据库"], "主库切换.docx") = "/运维手册/数据库/主库切换.docx"。
func KBPath(folders []string, name string) string {
	return "/" + strings.Join(append(append([]string{}, folders...), name), "/")
}

// loadFolder 读一个没删除的目录；lib 不为空时还要求在这个库里（别的库的目录当成不存在）。
func loadFolder(tx *gorm.DB, lib *Library, id uint) (*Folder, error) {
	var f Folder
	q := tx.Where("id = ? AND deleted_at IS NULL", id)
	if lib != nil {
		q = q.Where("project_id = ? AND environment = ?", lib.ProjectID, lib.Environment)
	}
	if err := q.First(&f).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrFolderNotFound
		}
		return nil, err
	}
	return &f, nil
}

// cleanFolderName 检查目录名：不能为空、不能含斜杠、不超过 100 字。
func cleanFolderName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", fmt.Errorf("%w：目录名不能为空", ErrInvalid)
	case strings.ContainsAny(name, `/\`):
		return "", fmt.Errorf("%w：目录名里不能有斜杠", ErrInvalid)
	case utf8.RuneCountInString(name) > maxFolderNameRunes:
		return "", fmt.Errorf("%w：目录名不能超过 %d 个字", ErrInvalid, maxFolderNameRunes)
	}
	return name, nil
}

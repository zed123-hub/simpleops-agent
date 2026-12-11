package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// 库（见 docs/design/19-知识库按环境切割.md 和 model.go 的 Library）：每个环境一个环境库、每个项目一个通用库。
// 这里是跨库的操作：查一篇文档或一个目录在哪个库（接口层按它检查权限：通用库只有管理员能改），
// 以及把文档或整个目录换到另一个库（只有管理员能做，页面上要先确认）。
// 库内的操作都在 folders.go、documents.go、upload.go 里，它们只在同一个库里找目录和同名文档。

// DocumentLibrary 返回文档所在的库（回收站里的也算）。
func (s *Service) DocumentLibrary(ctx context.Context, docID uint) (Library, error) {
	var doc Document
	if err := s.db.WithContext(ctx).Select("project_id", "environment").First(&doc, docID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Library{}, ErrDocumentNotFound
		}
		return Library{}, err
	}
	return doc.Library(), nil
}

// FolderLibrary 返回目录所在的库。
func (s *Service) FolderLibrary(ctx context.Context, id uint) (Library, error) {
	f, err := loadFolder(s.db.WithContext(ctx), nil, id)
	if err != nil {
		return Library{}, err
	}
	return f.Library(), nil
}

// MoveDocumentToLibrary 把文档换到同项目的另一个库，放进那个库的 folderID 目录（为空表示根目录）。
// 历史版本、向量都跟着走；以前答复里的来源链接照样能打开，打开后显示它现在所在的库。
func (s *Service) MoveDocumentToLibrary(ctx context.Context, docID uint, environment string, folderID *uint, by string) (*Document, error) {
	var doc Document
	environment = strings.TrimSpace(environment)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND deleted_at IS NULL", docID).First(&doc).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrDocumentNotFound
			}
			return err
		}
		if doc.Environment == environment {
			return fmt.Errorf("%w：文档已经在%s里", ErrInvalid, LibraryLabel(environment))
		}
		target := Library{ProjectID: doc.ProjectID, Environment: environment}
		if folderID != nil {
			if _, err := loadFolder(tx, &target, *folderID); err != nil {
				return err
			}
		}
		doc.Environment, doc.FolderID, doc.UpdatedBy = environment, folderID, by
		return tx.Model(&doc).Updates(map[string]any{
			"environment": environment, "folder_id": folderID, "updated_by": by, "updated_at": s.now(),
		}).Error
	})
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

// MoveFolderToLibrary 把整个目录（连同子目录和里面的文档，回收站里的也算）换到同项目的另一个库，放在那个库的根目录下。
// 只有管理员能做（接口层检查）。返回移过去的文档数（不含回收站里的）。
func (s *Service) MoveFolderToLibrary(ctx context.Context, id uint, environment, by string) (*Folder, int64, error) {
	var (
		folder Folder
		moved  int64
	)
	environment = strings.TrimSpace(environment)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		f, err := loadFolder(tx, nil, id)
		if err != nil {
			return err
		}
		folder = *f
		if folder.Environment == environment {
			return fmt.Errorf("%w：目录已经在%s里", ErrInvalid, LibraryLabel(environment))
		}
		ids, err := folderTree(tx, id, true)
		if err != nil {
			return err
		}
		now := s.now()
		if err := tx.Model(&Folder{}).Where("id = ?", id).
			Updates(map[string]any{"parent_id": nil, "updated_at": now}).Error; err != nil {
			return err
		}
		if err := tx.Model(&Folder{}).Where("id IN ?", ids).
			Updates(map[string]any{"environment": environment, "updated_at": now}).Error; err != nil {
			return err
		}
		res := tx.Model(&Document{}).Where("folder_id IN ?", ids).
			Updates(map[string]any{"environment": environment, "updated_by": by, "updated_at": now})
		if res.Error != nil {
			return res.Error
		}
		if err := tx.Model(&Document{}).Where("folder_id IN ? AND deleted_at IS NULL", ids).Count(&moved).Error; err != nil {
			return err
		}
		folder.Environment, folder.ParentID = environment, nil
		return nil
	})
	if storage.IsUniqueViolation(err) {
		return nil, 0, fmt.Errorf("%w（%s的根目录下），请先改名", ErrNameTaken, LibraryLabel(environment))
	}
	if err != nil {
		return nil, 0, err
	}
	return &folder, moved, nil
}

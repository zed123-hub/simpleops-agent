// Package filestore 保存上传的原文件（知识库原件、聊天附件），存在 PostgreSQL 里。
//
// 表结构见 storage/migrations/0008_files.sql（Agent）和 kbstore/migrations/0001_init.sql（知识库平台）：
//   - 按内容的 sha256 去重，同一个文件只存一份；
//   - 内容按每 1MB 一块存（stored_file_parts），读的时候一块一块地写给调用方，
//     50MB 的文件也只占约 1MB 内存（Agent 常装在内存不大的机器上）。
//
// 引用原件的表由创建时传入的 Owner 说明：Agent 里是 chat_attachments，知识库平台里是 kb_versions。
// 两个程序各有各的数据库，互不引用。没有任何地方引用、且存了超过 1 小时的原件，由定期清理删掉（GC）。
package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PartSize 是每块的大小。
const PartSize = 1 << 20

// ErrNotFound 表示原件不存在（可能已经被清理）。
var ErrNotFound = errors.New("原件不存在")

// File 是一个原件的信息（不含内容）。
type File struct {
	SHA256    string    `gorm:"column:sha256;primaryKey" json:"sha256"`
	Size      int64     `json:"size"`
	Kind      string    `json:"kind"`
	MIME      string    `gorm:"column:mime" json:"mime"`
	PartCount int       `json:"part_count"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName 指定表名。
func (File) TableName() string { return "stored_files" }

type part struct {
	SHA256 string `gorm:"column:sha256;primaryKey"`
	Seq    int    `gorm:"primaryKey"`
	Data   []byte
}

func (part) TableName() string { return "stored_file_parts" }

// Owner 说明一张引用原件的表：表名和存 sha256 的列名。
type Owner struct {
	Table  string
	Column string
}

// 两个程序各自引用原件的表。
var (
	// ChatAttachments 是 Agent 的聊天附件。
	ChatAttachments = Owner{Table: "chat_attachments", Column: "file_sha256"}
	// KBVersions 是知识库平台的文档版本。
	KBVersions = Owner{Table: "kb_versions", Column: "file_sha256"}
)

// Store 读写原件。
type Store struct {
	db     *gorm.DB
	owners []Owner
}

// New 创建原件存储。owners 是本数据库里引用原件的表；不传时 GC 什么都不删（不知道谁在用，就不敢删）。
func New(db *gorm.DB, owners ...Owner) *Store { return &Store{db: db, owners: owners} }

// Hash 返回内容的 sha256（十六进制）。
func Hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Put 保存一个原件，返回它的 sha256。已经存过同样内容时不重复写，只刷新时间（免得刚好被定期清理删掉）。
// tx 可以是调用方的事务（和引用它的那一行一起提交），为 nil 时自己开一个事务：
// 原件信息和内容块一起提交，不会留下“有记录、内容不全”的原件。
func (s *Store) Put(ctx context.Context, tx *gorm.DB, data []byte, kind, mime string) (string, error) {
	if tx == nil {
		var sum string
		err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var err error
			sum, err = s.put(tx, data, kind, mime)
			return err
		})
		return sum, err
	}
	return s.put(tx.WithContext(ctx), data, kind, mime)
}

func (s *Store) put(tx *gorm.DB, data []byte, kind, mime string) (string, error) {
	sum := Hash(data)
	touched := tx.Model(&File{}).Where("sha256 = ?", sum).Update("created_at", time.Now())
	if touched.Error != nil {
		return "", touched.Error
	}
	if touched.RowsAffected > 0 {
		return sum, nil // 已经存过
	}
	parts := (len(data) + PartSize - 1) / PartSize
	if parts == 0 {
		parts = 1 // 空文件也存一块空的，读的时候统一处理
	}
	file := File{SHA256: sum, Size: int64(len(data)), Kind: kind, MIME: mime, PartCount: parts}
	// 并发上传同一个文件时，后来的那个会等先来的事务提交，然后什么都不做。
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&file)
	if res.Error != nil {
		return "", res.Error
	}
	if res.RowsAffected == 0 {
		return sum, nil
	}
	for i := 0; i < parts; i++ {
		start, end := i*PartSize, min((i+1)*PartSize, len(data))
		chunk := data[start:end]
		if chunk == nil {
			chunk = []byte{} // 空文件：存一块空内容（列不允许 NULL）
		}
		if err := tx.Create(&part{SHA256: sum, Seq: i, Data: chunk}).Error; err != nil {
			return "", err
		}
	}
	return sum, nil
}

// Info 返回原件的信息。
func (s *Store) Info(ctx context.Context, sum string) (*File, error) {
	var f File
	err := s.db.WithContext(ctx).Where("sha256 = ?", sum).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// WriteTo 把原件内容按顺序写给 w（一次只从数据库取一块）。
func (s *Store) WriteTo(ctx context.Context, sum string, w io.Writer) (*File, error) {
	f, err := s.Info(ctx, sum)
	if err != nil {
		return nil, err
	}
	for i := 0; i < f.PartCount; i++ {
		var p part
		if err := s.db.WithContext(ctx).Where("sha256 = ? AND seq = ?", sum, i).First(&p).Error; err != nil {
			return nil, fmt.Errorf("读取原件第 %d 块失败：%w", i+1, err)
		}
		if _, err := w.Write(p.Data); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// ReadAll 把原件读进内存（解析、预览 Excel 时用）。超过 max 字节时报错。
func (s *Store) ReadAll(ctx context.Context, sum string, max int64) ([]byte, *File, error) {
	f, err := s.Info(ctx, sum)
	if err != nil {
		return nil, nil, err
	}
	if max > 0 && f.Size > max {
		return nil, nil, fmt.Errorf("原件太大（%d MB）", f.Size>>20)
	}
	buf := make([]byte, 0, f.Size)
	w := &appendWriter{buf: buf}
	if _, err := s.WriteTo(ctx, sum, w); err != nil {
		return nil, nil, err
	}
	return w.buf, f, nil
}

type appendWriter struct{ buf []byte }

func (a *appendWriter) Write(p []byte) (int, error) {
	a.buf = append(a.buf, p...)
	return len(p), nil
}

// 清理的保留时间。
const (
	// 上传了但没发出去的聊天附件（关掉了页面、点了删除）保留 24 小时。
	keepUnsentAttachments = 24 * time.Hour
	// 刚存进来的原件可能还在等引用它的那一行提交，1 小时内不删。
	keepFreshFiles = time.Hour
)

// GC 清理：删掉过期的未发送聊天附件（Agent 才有），再删掉没有任何地方引用的原件。返回删掉的原件个数。
func (s *Store) GC(ctx context.Context) (int64, error) {
	if len(s.owners) == 0 {
		return 0, nil
	}
	db := s.db.WithContext(ctx)
	now := time.Now()
	where := "f.created_at < ?"
	for _, o := range s.owners {
		if o == ChatAttachments {
			if err := db.Exec(`DELETE FROM chat_attachments WHERE message_id IS NULL AND created_at < ?`,
				now.Add(-keepUnsentAttachments)).Error; err != nil {
				return 0, err
			}
		}
		// 表名和列名只来自本包的常量，不来自用户输入。
		where += fmt.Sprintf(" AND NOT EXISTS (SELECT 1 FROM %s o WHERE o.%s = f.sha256)", o.Table, o.Column)
	}
	res := db.Exec("DELETE FROM stored_files f WHERE "+where, now.Add(-keepFreshFiles))
	return res.RowsAffected, res.Error
}

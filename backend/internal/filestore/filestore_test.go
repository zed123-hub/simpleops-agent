package filestore

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

func TestPutReadDedupeGC(t *testing.T) {
	db := storagetest.Open(t)
	store := New(db.Gorm, ChatAttachments)
	ctx := context.Background()

	// 2.5MB：分成 3 块
	data := bytes.Repeat([]byte("0123456789"), 256*1024)
	data = append(data, []byte("尾巴")...)
	sum, err := store.Put(ctx, nil, data, "code", "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if sum != Hash(data) {
		t.Fatalf("sha256 不对")
	}
	info, err := store.Info(ctx, sum)
	if err != nil || info.PartCount != 3 || info.Size != int64(len(data)) {
		t.Fatalf("信息不对：%+v %v", info, err)
	}
	// 再存一次：不重复写
	if again, err := store.Put(ctx, nil, data, "code", "text/plain"); err != nil || again != sum {
		t.Fatalf("重复存：%s %v", again, err)
	}
	var parts int64
	db.Gorm.Table("stored_file_parts").Where("sha256 = ?", sum).Count(&parts)
	if parts != 3 {
		t.Fatalf("应该只有 3 块，实际 %d", parts)
	}
	var buf bytes.Buffer
	if _, err := store.WriteTo(ctx, sum, &buf); err != nil || !bytes.Equal(buf.Bytes(), data) {
		t.Fatalf("读回来的内容不一样：%v", err)
	}
	if _, _, err := store.ReadAll(ctx, sum, 1<<20); err == nil {
		t.Fatal("超过上限应该报错")
	}
	if got, _, err := store.ReadAll(ctx, sum, 0); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("ReadAll：%v", err)
	}
	if _, err := store.Info(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的原件：%v", err)
	}

	// 空文件
	empty, err := store.Put(ctx, nil, nil, "markdown", "text/markdown")
	if err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if _, err := store.WriteTo(ctx, empty, &buf); err != nil || buf.Len() != 0 {
		t.Fatalf("空文件：%v", err)
	}

	// GC：刚存的不删；存了 2 小时、没人引用的删掉；被聊天附件引用的留着。
	if n, err := store.GC(ctx); err != nil || n != 0 {
		t.Fatalf("刚存的不应该删：%d %v", n, err)
	}
	db.Gorm.Exec(`UPDATE stored_files SET created_at = now() - interval '2 hours'`)
	db.Gorm.Exec(`INSERT INTO chat_attachments (name, kind, size, file_sha256, content, message_id) VALUES ('a.txt', 'code', 1, ?, 'x', 1)`, empty)
	n, err := store.GC(ctx)
	if err != nil || n != 1 {
		t.Fatalf("应该删掉 1 个没人引用的原件：%d %v", n, err)
	}
	if _, err := store.Info(ctx, sum); !errors.Is(err, ErrNotFound) {
		t.Fatal("没人引用的原件应该被删掉")
	}
	if _, err := store.Info(ctx, empty); err != nil {
		t.Fatal("被附件引用的原件不应该删")
	}
	// 没发出去、超过 24 小时的附件被删，随后它的原件也能被清理
	db.Gorm.Exec(`UPDATE chat_attachments SET message_id = NULL, created_at = now() - interval '25 hours'`)
	if n, err := store.GC(ctx); err != nil || n != 1 {
		t.Fatalf("过期未发送附件和它的原件应该被清理：%d %v", n, err)
	}
}

package storage_test

import (
	"context"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

func TestMigrationsAreNumberedAndParse(t *testing.T) {
	list, err := storage.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 4 || list[0].Name != "init" {
		t.Fatalf("迁移脚本列表不对: %+v", list)
	}
}

func TestMigrateIsIdempotentAndCheckPasses(t *testing.T) {
	db := storagetest.Open(t) // 已经执行过一次全部迁移
	ctx := context.Background()

	again, err := storage.Migrate(ctx, db)
	if err != nil || len(again) != 0 {
		t.Fatalf("第二次迁移应该什么都不做: %v %v", again, err)
	}
	status, err := storage.MigrationStatus(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if status.Current != status.Latest || len(status.Pending) != 0 || len(status.Changed) != 0 {
		t.Fatalf("表结构版本不对: %+v", status)
	}

	report := storage.Check(ctx, db)
	storage.CheckSchema(ctx, db, report)
	if report.Failed() {
		t.Fatalf("自检不应失败: %s", report.FailureText())
	}
	if report.Encoding != "UTF8" || report.TimeZone != "UTC" || report.VectorVersion == "" {
		t.Fatalf("自检信息不对: %+v", report)
	}
}

func TestChangedMigrationIsDetected(t *testing.T) {
	db := storagetest.Open(t)
	ctx := context.Background()
	if _, err := db.SQL.ExecContext(ctx, `UPDATE schema_migrations SET checksum = 'x' WHERE version = 2`); err != nil {
		t.Fatal(err)
	}
	report := storage.Check(ctx, db)
	storage.CheckSchema(ctx, db, report)
	if !report.Failed() {
		t.Fatal("脚本被改过时应该拒绝启动")
	}
	if _, err := storage.Migrate(ctx, db); err == nil {
		t.Fatal("脚本被改过时迁移应该报错")
	}
}

func TestNewerSchemaIsRejected(t *testing.T) {
	db := storagetest.Open(t)
	ctx := context.Background()
	db.SQL.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, checksum) VALUES (999, 'future', 'x')`)
	report := storage.Check(ctx, db)
	storage.CheckSchema(ctx, db, report)
	if !report.Failed() {
		t.Fatal("数据库表结构比程序新时应该拒绝启动")
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	db := storagetest.Open(t)
	ctx := context.Background()
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO audit_logs (actor, role, action, summary) VALUES ('a', 'admin', 'x', 'y')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SQL.ExecContext(ctx, `DELETE FROM audit_logs`); err == nil {
		t.Fatal("操作日志不应能删除")
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		v, min string
		want   bool
	}{
		{"0.8.7", "0.8.2", true}, {"0.8.2", "0.8.2", true}, {"0.8.1", "0.8.2", false},
		{"0.10.0", "0.8.2", true}, {"0.6.0", "0.6.0", true}, {"", "0.6.0", false}, {"1.0", "0.8.2", true},
	}
	for _, c := range cases {
		if got := storage.VersionAtLeast(c.v, c.min); got != c.want {
			t.Errorf("VersionAtLeast(%q, %q) = %v", c.v, c.min, got)
		}
	}
}

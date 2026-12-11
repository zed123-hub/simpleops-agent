package storage_test

import (
	"context"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// TestMigrateOnboarding 检查 0024：升级前就有的账号标成 upgraded（不弹引导、不弹小卡片），之后新建的账号是空进度。
func TestMigrateOnboarding(t *testing.T) {
	db := storagetest.OpenAt(t, 23)
	ctx := context.Background()
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO users (username, password_hash, role, is_root) VALUES ('SimpleOps', 'x', 'admin', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var upgraded, seen bool
	if err := db.SQL.QueryRowContext(ctx, `SELECT (onboarding->>'upgraded')::bool, (onboarding->>'first_visit_seen')::bool FROM users WHERE username = 'SimpleOps'`).
		Scan(&upgraded, &seen); err != nil || !upgraded || !seen {
		t.Fatalf("升级前就有的账号应标成 upgraded：%v %v %v", upgraded, seen, err)
	}
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO users (username, password_hash, role) VALUES ('newbie', 'x', 'viewer')`); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.SQL.QueryRowContext(ctx, `SELECT onboarding::text FROM users WHERE username = 'newbie'`).Scan(&raw); err != nil || raw != "{}" {
		t.Fatalf("新账号应该是空进度：%q %v", raw, err)
	}
}

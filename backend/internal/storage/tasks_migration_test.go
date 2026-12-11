package storage_test

import (
	"context"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// TestMigrateTasks 检查 0017：已有技能补上版本 1、类型 general、状态 active；任务删了运行记录跟着删。
func TestMigrateTasks(t *testing.T) {
	db := storagetest.OpenAt(t, 16)
	ctx := context.Background()
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO skills (name, description, content, enabled, created_at, updated_at)
		VALUES ('磁盘排查', '磁盘满', 'df -h', true, now(), now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var version int
	var kind, status string
	if err := db.SQL.QueryRowContext(ctx, `SELECT version, kind, status FROM skills WHERE name = '磁盘排查'`).Scan(&version, &kind, &status); err != nil {
		t.Fatal(err)
	}
	if version != 1 || kind != "general" || status != "active" {
		t.Errorf("已有技能应补默认值：%d %s %s", version, kind, status)
	}
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO tasks (id, project_id, environment, name, instructions, trigger_kind, status,
			max_iterations, max_tokens, timeout_minutes, created_at, updated_at)
		VALUES (1, 'demo', 'dev', '巡检', '查磁盘', 'schedule', 'trial', 12, 80000, 10, now(), now());
		INSERT INTO task_runs (task_id, project_id, environment, trigger, status, created_at) VALUES (1, 'demo', 'dev', 'trial', 'done', now())`); err != nil {
		t.Fatal(err)
	}
	var notify string
	var daily int
	if err := db.SQL.QueryRowContext(ctx, `SELECT notify_mode, daily_limit FROM tasks WHERE id = 1`).Scan(&notify, &daily); err != nil ||
		notify != "abnormal" || daily != 20 {
		t.Errorf("任务默认只在异常时通知、每天最多 20 次：%s %d %v", notify, daily, err)
	}
	if _, err := db.SQL.ExecContext(ctx, `DELETE FROM tasks WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	var runs int
	if err := db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM task_runs`).Scan(&runs); err != nil || runs != 0 {
		t.Errorf("删任务应连运行记录一起删：%d %v", runs, err)
	}
}

package storage_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// TestMigrateTaskNotifyTargets 检查 0030：建内置渠道“网页提醒”（重名时改叫“网页提醒（内置）”）；
// 老任务照旧发（勾上原来环境规则里“任务结果”发到的渠道，收件人合并）再加网页提醒；
// 内置任务、不通知的任务不勾；规则里去掉“任务结果”，只剩它的规则删掉。
func TestMigrateTaskNotifyTargets(t *testing.T) {
	db := storagetest.OpenAt(t, 29)
	ctx := context.Background()
	exec := func(q string) {
		t.Helper()
		if _, err := db.SQL.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO notify_channels (id, name, kind) VALUES (11, '运维群', 'feishu'), (12, 'QQ 邮箱', 'email'), (13, '网页提醒', 'webhook'), (14, 'Slack', 'slack')`)
	exec(`INSERT INTO notify_rules (id, project_id, environment, channel_id, events, recipients, enabled, position) VALUES
		(1, 'demo', 'dev', 11, '["incident_new","task_result"]', '[]', true, 0),
		(2, 'demo', 'dev', 12, '["task_result"]', '["a@example.com"]', true, 1),
		(3, 'demo', 'dev', 12, '["task_result","resolved"]', '["b@example.com","a@example.com"]', true, 2),
		(4, 'demo', 'dev', 14, '["task_result"]', '[]', false, 3),
		(5, 'demo', 'dev', 13, '["investigated"]', '[]', true, 4)`)
	exec(`INSERT INTO tasks (id, project_id, environment, name, instructions, trigger_kind, status, max_iterations, max_tokens, timeout_minutes, notify_mode, builtin) VALUES
		(1, 'demo', 'dev', '巡检', '查磁盘', 'schedule', 'enabled', 12, 80000, 10, 'abnormal', ''),
		(2, 'demo', 'dev', '安静的任务', '查内存', 'schedule', 'enabled', 12, 80000, 10, 'none', ''),
		(3, 'demo', 'dev', '新故障自动调查', '调查', 'event', 'enabled', 12, 80000, 10, 'always', 'investigation'),
		(4, 'demo', 'stg', '预发巡检', '查磁盘', 'schedule', 'enabled', 12, 80000, 10, 'always', '')`)

	if _, err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	var inboxID int
	var inboxName string
	if err := db.SQL.QueryRowContext(ctx, `SELECT id, name FROM notify_channels WHERE kind = 'inbox'`).Scan(&inboxID, &inboxName); err != nil {
		t.Fatal(err)
	}
	if inboxName != "网页提醒（内置）" {
		t.Errorf("已有同名渠道时内置的应改名：%s", inboxName)
	}
	same := func(id int, want string) {
		t.Helper()
		var ok bool
		var got string
		if err := db.SQL.QueryRowContext(ctx, `SELECT notify_targets = $2::jsonb, notify_targets::text FROM tasks WHERE id = $1`, id, want).Scan(&ok, &got); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Errorf("任务 #%d 的通知方式应为 %s，实际 %s", id, want, got)
		}
	}
	inbox := `{"channel_id": ` + strconv.Itoa(inboxID) + `, "recipients": []}`
	same(1, `[{"channel_id": 11, "recipients": []}, {"channel_id": 12, "recipients": ["a@example.com", "b@example.com"]}, `+inbox+`]`)
	same(2, `[]`)
	same(3, `[]`)
	same(4, `[`+inbox+`]`)

	rows, err := db.SQL.QueryContext(ctx, `SELECT id, events::text FROM notify_rules ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[int]string{}
	for rows.Next() {
		var id int
		var events string
		if err := rows.Scan(&id, &events); err != nil {
			t.Fatal(err)
		}
		got[id] = events
	}
	want := map[int]string{1: `["incident_new"]`, 3: `["resolved"]`, 5: `["investigated"]`}
	if len(got) != len(want) {
		t.Errorf("只剩“任务结果”的规则应删掉：%v", got)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("规则 #%d 的事件应为 %s，实际 %s", id, w, got[id])
		}
	}
}

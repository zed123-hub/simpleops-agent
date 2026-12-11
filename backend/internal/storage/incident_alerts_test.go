package storage_test

import (
	"context"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// TestMigrateIncidentAlerts 检查 0016 把已有的故障各变成一条关联告警：未解决的占着唯一约束，已解决的不占；
// 旧的 incidents_open_alert 索引换成 incident_alerts_open。
func TestMigrateIncidentAlerts(t *testing.T) {
	db := storagetest.OpenAt(t, 15)
	ctx := context.Background()
	exec := func(sql string, args ...any) error {
		t.Helper()
		_, err := db.SQL.ExecContext(ctx, sql, args...)
		return err
	}
	if err := exec(`INSERT INTO incidents (id, project_id, environment, source_id, source_type, fingerprint, alert_name, title,
			severity, target, labels, alert_status, first_seen_at, last_seen_at, fired_count, status, created_at) VALUES
		(1, 'demo', 'dev', 'am', 'alertmanager', 'fp-a', 'DemoAppPortDown', '端口挂了', 'critical', 'http://x:8080', '{"instance":"x:8080"}',
		 'firing', now(), now(), 3, 'open', now()),
		(2, 'demo', 'dev', 'am', 'alertmanager', 'fp-a', 'DemoAppPortDown', '端口挂了', 'critical', '', NULL,
		 'resolved', now(), now(), 1, 'resolved', now() - interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`SELECT setval(pg_get_serial_sequence('incidents', 'id'), 100)`); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	var n, active, fired int
	var labels string
	if err := db.SQL.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE active),
			max(fired_count) FILTER (WHERE incident_id = 1), max(labels) FILTER (WHERE incident_id = 1) FROM incident_alerts`).
		Scan(&n, &active, &fired, &labels); err != nil {
		t.Fatal(err)
	}
	if n != 2 || active != 1 || fired != 3 || labels != `{"instance":"x:8080"}` {
		t.Errorf("回填不对：%d 条，%d 条未解决，次数 %d，标签 %s", n, active, fired, labels)
	}
	var count int
	if err := db.SQL.QueryRowContext(ctx, `SELECT alert_count FROM incidents WHERE id = 1`).Scan(&count); err != nil || count != 1 {
		t.Errorf("alert_count 默认应为 1：%d %v", count, err)
	}
	// 同一来源同一指纹在未解决的故障里只能有一条
	if err := exec(`INSERT INTO incident_alerts (incident_id, project_id, environment, source_id, fingerprint)
		VALUES (1, 'demo', 'dev', 'am', 'fp-a')`); !storage.IsUniqueViolation(err) {
		t.Errorf("应被唯一约束拦住：%v", err)
	}
	// 以前的唯一索引去掉了：同一指纹可以有两条未解决的故障记录（由关联告警表管）
	if err := exec(`INSERT INTO incidents (project_id, environment, source_id, fingerprint, status) VALUES ('demo', 'dev', 'am', 'fp-a', 'open')`); err != nil {
		t.Errorf("incidents 上不应再有唯一索引：%v", err)
	}
}

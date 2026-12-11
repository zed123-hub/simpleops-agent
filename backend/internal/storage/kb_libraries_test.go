package storage_test

import (
	"context"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// TestMigrateKBLibraries 检查 0013 把旧的“适用环境”换成“库”：
// 单环境 → 环境库，多环境 → 每个环境一份，所有环境 → 通用库，故障复盘 → 故障的环境；目录跟着文档在各个库里各有一份。
func TestMigrateKBLibraries(t *testing.T) {
	db := storagetest.OpenAt(t, 12)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.SQL.ExecContext(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}

	// 目录：/运维手册/数据库（dev 和 prd 都有文档、通用库也有）、/空目录、/故障复盘
	exec(`INSERT INTO kb_folders (id, project_id, parent_id, name) VALUES
		(1, 'demo', NULL, '运维手册'), (2, 'demo', 1, '数据库'), (3, 'demo', NULL, '空目录'), (4, 'demo', NULL, '故障复盘')`)
	// 文档：
	//   10 所有环境、在 /运维手册        → 通用库
	//   11 只适用 dev、在 /运维手册/数据库 → dev
	//   12 适用 prd 和 dev、在 /运维手册/数据库，有 2 个版本 → prd 保留原文档，dev 复制一份（只有当前版本）
	//   13 故障复盘草稿（故障在 stg）      → stg
	//   14 只适用 prd、在回收站           → prd（仍在回收站）
	exec(`INSERT INTO kb_documents (id, project_id, folder_id, title, environments, status, origin, origin_ref, deleted_at) VALUES
		(10, 'demo', 1, '值班手册', '[]', 'published', 'upload', '', NULL),
		(11, 'demo', 2, 'dev 主库', '["dev"]', 'published', 'upload', '', NULL),
		(12, 'demo', 2, '主库切换', '["prd","dev"]', 'published', 'upload', '', NULL),
		(13, 'demo', 4, '故障复盘：磁盘满', '[]', 'draft', 'incident', 'incident:7', NULL),
		(14, 'demo', NULL, '旧的生产文档', '["prd"]', 'published', 'upload', '', now())`)
	exec(`INSERT INTO incidents (id, project_id, environment, status, kb_document_id) VALUES (7, 'demo', 'stg', 'resolved', 13)`)
	exec(`INSERT INTO kb_versions (id, document_id, version_no, content, content_hash) VALUES
		(100, 12, 1, '旧内容', 'h1'), (101, 12, 2, '新内容', 'h2')`)
	exec(`INSERT INTO kb_chunks (version_id, document_id, seq, content, content_hash, search_tokens) VALUES
		(101, 12, 1, '新内容', 'c1', to_tsvector('simple', '新内容'))`)
	exec(`UPDATE kb_documents SET current_version_id = 101 WHERE id = 12`)

	// 上面直接写了 ID，把自增序列往后挪，迁移里新建的行才不会撞号。
	for _, table := range []string{"kb_folders", "kb_documents", "kb_versions"} {
		exec(`SELECT setval(pg_get_serial_sequence('` + table + `', 'id'), 1000)`)
	}

	if _, err := storage.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	envOf := func(id int) string {
		t.Helper()
		var env string
		if err := db.SQL.QueryRowContext(ctx, `SELECT environment FROM kb_documents WHERE id = $1`, id).Scan(&env); err != nil {
			t.Fatal(err)
		}
		return env
	}
	for id, want := range map[int]string{10: "", 11: "dev", 12: "prd", 13: "stg", 14: "prd"} {
		if got := envOf(id); got != want {
			t.Errorf("文档 #%d 应该在 %q 库，实际 %q", id, want, got)
		}
	}

	// 多环境文档在 dev 复制了一份：只有当前版本（第 1 版）、片段跟着复制、目录是 dev 库里的“数据库”。
	var copyID, copyVer, copyFolder, chunks int
	var content string
	if err := db.SQL.QueryRowContext(ctx, `
		SELECT d.id, d.current_version_id, d.folder_id, v.content,
		       (SELECT count(*) FROM kb_chunks c WHERE c.version_id = v.id AND c.document_id = d.id)
		FROM kb_documents d JOIN kb_versions v ON v.id = d.current_version_id
		WHERE d.title = '主库切换' AND d.environment = 'dev'`).Scan(&copyID, &copyVer, &copyFolder, &content, &chunks); err != nil {
		t.Fatalf("dev 库里没有复制出来的《主库切换》: %v", err)
	}
	var versions int
	db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM kb_versions WHERE document_id = $1`, copyID).Scan(&versions)
	if content != "新内容" || chunks != 1 || versions != 1 {
		t.Errorf("复制的文档应该只有当前版本和它的片段：内容 %q、片段 %d、版本 %d", content, chunks, versions)
	}

	// 目录：每个库各一棵树。
	type folder struct {
		id     int
		parent *int
		env    string
	}
	folderIn := func(name, env string) folder {
		t.Helper()
		var f folder
		if err := db.SQL.QueryRowContext(ctx, `SELECT id, parent_id, environment FROM kb_folders WHERE name = $1 AND environment = $2`,
			name, env).Scan(&f.id, &f.parent, &f.env); err != nil {
			t.Fatalf("%q 库里没有目录 %s: %v", env, name, err)
		}
		return f
	}
	commonManual := folderIn("运维手册", "")
	if commonManual.id != 1 {
		t.Errorf("通用库里有文档的目录应该保留原来那一行，实际 #%d", commonManual.id)
	}
	for _, env := range []string{"dev", "prd"} {
		manual, db2 := folderIn("运维手册", env), folderIn("数据库", env)
		if db2.parent == nil || *db2.parent != manual.id {
			t.Errorf("%s 库里“数据库”的上级应该是 %s 库里的“运维手册”", env, env)
		}
	}
	if devDB := folderIn("数据库", "dev"); devDB.id != copyFolder || envOf(11) != "dev" {
		t.Errorf("dev 的文档应该放进 dev 库里的“数据库”目录")
	}
	var folderOf11 int
	db.SQL.QueryRowContext(ctx, `SELECT folder_id FROM kb_documents WHERE id = 11`).Scan(&folderOf11)
	if folderOf11 != folderIn("数据库", "dev").id {
		t.Errorf("文档 #11 的目录没有换成 dev 库里的: %d", folderOf11)
	}
	var folderOf12 int
	db.SQL.QueryRowContext(ctx, `SELECT folder_id FROM kb_documents WHERE id = 12`).Scan(&folderOf12)
	if folderOf12 != folderIn("数据库", "prd").id {
		t.Errorf("文档 #12 的目录没有换成 prd 库里的: %d", folderOf12)
	}
	// “数据库”目录在通用库里没有文档：原来那一行给了排在前面的 dev，通用库里不再有它。
	var n int
	db.SQL.QueryRowContext(ctx, `SELECT count(*) FROM kb_folders WHERE name = '数据库' AND environment = ''`).Scan(&n)
	if n != 0 {
		t.Errorf("通用库里不该有“数据库”目录（里面没有通用的文档）")
	}
	if f := folderIn("空目录", ""); f.parent != nil {
		t.Errorf("空目录应该留在通用库根目录")
	}
	if f := folderIn("故障复盘", "stg"); f.id != 4 {
		t.Errorf("只在 stg 有文档的目录应该整个归 stg（保留原来那一行），实际 #%d", f.id)
	}

	// 新的重名约束按库区分：不同库的根目录下可以同名，同一个库里不行。
	exec(`INSERT INTO kb_folders (project_id, parent_id, name, environment) VALUES ('demo', NULL, '空目录', 'dev')`)
	if _, err := db.SQL.ExecContext(ctx, `INSERT INTO kb_folders (project_id, parent_id, name, environment) VALUES ('demo', NULL, '空目录', '')`); err == nil {
		t.Errorf("同一个库的同一目录下不该允许重名")
	}
}

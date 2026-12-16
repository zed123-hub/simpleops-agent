// Package kbstore 是知识库平台（simpleops-knowledge）自己的数据库：迁移脚本在 migrations/，
// 和 Agent 的数据库完全分开（可以在同一个 PostgreSQL 里建两个库，也可以放在不同的服务器上）。
//
// 只有知识库平台需要 pgvector；只装 Agent 时数据库里没有任何知识库的表。
package kbstore

import (
	"embed"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

//go:embed migrations/*.sql
var files embed.FS

// Migrations 是知识库平台的迁移脚本。
var Migrations = storage.Set{Name: "simpleops-knowledge", FS: files, Dir: "migrations"}

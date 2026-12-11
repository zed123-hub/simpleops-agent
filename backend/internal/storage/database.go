// Package storage 负责连接 PostgreSQL、启动自检和表结构迁移。
//
// 各业务模块自己定义要存的表（例如 chat.Message、incident.Incident），
// 表结构由本包 migrations/ 目录里带版本号的 SQL 脚本建立（见 migrate.go），
// 这里不包含任何业务逻辑。设计说明见 docs/design/12-RAG知识库与数据库设计.md。
//
// 启动时的顺序（app 包调用）：
//
//	Open（连上，最多等 60 秒）→ EnsureVector（没装 pgvector 就尝试装）→ Check（版本、字符集、权限……）→ Migrate（建表）
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Options 是连接池设置。
type Options struct {
	MaxOpenConns int
	MaxIdleConns int
	// WaitFor 是连不上时最多等多久（内置数据库刚启动时需要几秒）。0 表示只试一次。
	WaitFor time.Duration
	// SearchPath 不为空时设置会话的 search_path（只给测试用：每个测试用自己的 schema）。
	SearchPath string
}

// Database 是打开的数据库：Gorm 用来做日常增删改查，Target 是连的是哪里（不含密码，可以打印）。
type Database struct {
	Gorm   *gorm.DB
	SQL    *sql.DB
	Target string
	// Host、Port、Name、User 是 Target 拆开的各项（“知识库 › 设置”的存储位置卡片分开显示）。
	Host string
	Port int
	Name string
	User string
	conn *pgx.ConnConfig // 建 LISTEN 专用连接时用
}

// Open 连接 PostgreSQL。
//
// 每个连接都把会话时区设成 UTC：所有时间列都是 timestamptz，存取都按绝对时间，
// 和数据库服务器所在时区无关；显示时再按资源登记里各环境的时区换算。
func Open(ctx context.Context, connString string, opts Options) (*Database, error) {
	if strings.TrimSpace(connString) == "" {
		return nil, errors.New("数据库连接串为空")
	}
	connConfig, err := pgx.ParseConfig(connString)
	if err != nil {
		// 解析错误里可能带着连接串原文（含密码），不原样返回。
		return nil, errors.New("数据库连接串格式不对：应该是 postgres://用户:密码@主机:端口/库名 或 host=… user=… dbname=… 的写法")
	}
	connConfig.RuntimeParams["timezone"] = "UTC"
	connConfig.RuntimeParams["application_name"] = "simpleops-agent"
	if opts.SearchPath != "" {
		connConfig.RuntimeParams["search_path"] = opts.SearchPath
	}
	target := fmt.Sprintf("%s:%d/%s", connConfig.Host, connConfig.Port, connConfig.Database)

	sqlDB := stdlib.OpenDB(*connConfig)
	if opts.MaxOpenConns > 0 {
		sqlDB.SetMaxOpenConns(opts.MaxOpenConns)
	}
	if opts.MaxIdleConns > 0 {
		sqlDB.SetMaxIdleConns(opts.MaxIdleConns)
	}
	sqlDB.SetConnMaxIdleTime(5 * time.Minute)

	if err := waitReady(ctx, sqlDB, opts.WaitFor); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("连不上数据库 %s：%s。内置数据库请看 systemctl status simpleops-postgres；"+
			"外部数据库请确认地址、端口、防火墙和账号密码", target, plainError(err))
	}

	gormDB, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{
		// 只记慢查询和真正的错误；“没找到记录”是正常的业务结果（例如还没配置向量模型），不当错误刷日志。
		Logger: logger.New(log.New(os.Stderr, "", log.LstdFlags), logger.Config{
			SlowThreshold:             500 * time.Millisecond,
			LogLevel:                  logger.Warn,
			IgnoreRecordNotFoundError: true,
		}),
		// 时间一律按 UTC 生成，和会话时区一致。
		NowFunc: func() time.Time { return time.Now().UTC() },
	})
	if err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("初始化数据库访问失败: %w", err)
	}
	return &Database{
		Gorm: gormDB, SQL: sqlDB, Target: target, conn: connConfig,
		Host: connConfig.Host, Port: int(connConfig.Port), Name: connConfig.Database, User: connConfig.User,
	}, nil
}

// Close 关闭连接池。
func (d *Database) Close() error { return d.SQL.Close() }

// waitReady 反复尝试连接，直到成功或超时。
func waitReady(ctx context.Context, db *sql.DB, waitFor time.Duration) error {
	deadline := time.Now().Add(waitFor)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := db.PingContext(pingCtx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// plainError 去掉 pgx 错误里重复的前缀，只留最有用的一句（例如 connection refused）。
func plainError(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && i+2 < len(msg) {
		return msg[i+2:]
	}
	return msg
}

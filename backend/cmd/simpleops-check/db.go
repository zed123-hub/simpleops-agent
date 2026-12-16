package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// dbMain 是 `simpleops-check db`：只检查数据库（版本、编码、时区、pgvector、表结构版本、备份），
// 和网页“设定 › 数据库”看到的是同一份自检结果。只读，不执行迁移。
func dbMain(args []string) {
	fs := flag.NewFlagSet("db", flag.ExitOnError)
	configPath := fs.String("config", "configs/config.yaml", "服务配置文件路径")
	fs.Parse(args)

	c := &checker{}
	cfg, err := config.Load(*configPath)
	if err != nil {
		c.fail("服务配置：%v", err)
		os.Exit(1)
	}
	checkDatabase(c, cfg, true)
	fmt.Printf("\n检查完成：%d 项失败，%d 项警告。\n", c.failed, c.warned)
	if c.failed > 0 {
		os.Exit(1)
	}
}

// checkDatabase 连接数据库并做自检。verbose 为 true 时多打印版本、大小、备份等信息。
func checkDatabase(c *checker, cfg *config.Config, verbose bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// 网页上换过数据库地址时（data_dir/database.json），检查换过的那个库，和服务连的一致。
	connString, addr, err := dbswitch.ActiveConn(cfg.DataDir, cfg.Database.ConnString)
	if errors.Is(err, config.ErrNoDatabase) {
		// 程序和数据库是分开的：安装时不接数据库，装好后在网页上接。这不算失败。
		c.note("还没有接数据库：用浏览器打开网页，用默认管理员 SimpleOps / SimpleOps 登录，第一页填数据库地址")
		return
	}
	if err != nil {
		c.fail("数据库连接串（%s）：%v", cfg.Database.URLRef, err)
		return
	}
	if !addr.Install {
		c.pass("用的是网页上接的数据库地址 %s（加密存在 %s/database.json）", addr.Target, cfg.DataDir)
	}
	db, err := storage.Open(ctx, connString, storage.Options{MaxOpenConns: 2, Database: storage.AgentDatabase})
	if err != nil {
		c.fail("数据库：%v", err)
		return
	}
	defer db.Close()

	inspector := &storage.Inspector{DB: db, Mode: cfg.Database.Mode, BackupDir: cfg.Database.BackupDir, Candidate: true}
	raw, _ := inspector.Info(ctx)
	info := raw.(*storage.Info)
	r := info.Report
	c.pass("数据库 %s 能连上（%s模式，往返 %d 毫秒）", r.Target, modeLabel(info.Mode), info.LatencyMS)
	if verbose {
		fmt.Printf("       版本 %s，编码 %s，会话时区 %s，账号 %s，schema %s\n", r.Server, r.Encoding, r.TimeZone, r.User, r.Schema)
		vector := r.VectorVersion
		if vector == "" {
			vector = "未安装（服务器上可安装的版本：" + orDash(r.VectorOnDisk) + "）"
		}
		fmt.Printf("       pgvector %s，数据库大小 %.1f MB\n", vector, float64(info.SizeBytes)/(1<<20))
		if m := info.Migrations; m != nil {
			fmt.Printf("       表结构版本 %d（程序自带到 %d）\n", m.Current, m.Latest)
		}
	}
	for _, p := range r.Problems {
		if p.Level == storage.LevelFail {
			c.fail("%s", p.Message)
		} else {
			c.warn("%s", p.Message)
		}
	}
	if m := info.Migrations; m != nil && len(m.Pending) > 0 && !r.Failed() {
		c.warn("有 %d 个迁移脚本还没执行，Agent 下次启动时会自动执行", len(m.Pending))
	}

	if info.Mode == config.DatabaseBuiltin && addr.Install {
		switch b := info.Backup; {
		case b == nil:
			c.warn("还没有备份记录（内置数据库每天 03:30 自动备份到 %s）", info.BackupDir)
		case !b.OK:
			c.fail("最近一次备份失败（%s）：%s", b.At.Local().Format("2006-01-02 15:04"), b.Message)
		case time.Since(b.At) > 36*time.Hour:
			c.warn("最近一次备份是 %s，已经超过 36 小时，请检查 simpleops-db-backup.timer", b.At.Local().Format("2006-01-02 15:04"))
		default:
			c.pass("最近一次备份 %s（%s，%.1f MB，共保留 %d 份）", b.At.Local().Format("2006-01-02 15:04"), b.File, float64(b.Bytes)/(1<<20), b.Kept)
		}
	}
}

func modeLabel(mode string) string {
	if mode == config.DatabaseBuiltin {
		return "内置"
	}
	return "外部"
}

func orDash(s string) string {
	if s == "" {
		return "无"
	}
	return s
}

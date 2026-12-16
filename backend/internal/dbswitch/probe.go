package dbswitch

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// Probe 是测试一个候选地址的结果：能不能换、新库里有什么、换过去会怎样。只读，不改动那个库。
type Probe struct {
	Described
	Connected     bool              `json:"connected"`
	OK            bool              `json:"ok"` // 能换过去：连得上，也没有“必须处理”的问题
	Server        string            `json:"server"`
	VectorVersion string            `json:"vector_version"`
	LatencyMS     int64             `json:"latency_ms"`
	Problems      []storage.Problem `json:"problems"`
	Schema        SchemaInfo        `json:"schema"`
	Contents      Contents          `json:"contents"`
	// Same：""＝别的库；"database"＝就是现在这个库，只是换个连法（例如从 IP 换成集群的 VIP），数据不变；
	// "identical"＝和现在的连接串一模一样，不用换。
	Same string   `json:"same"`
	Keys KeyCheck `json:"keys"`
}

// SchemaInfo 是新库的表结构版本。
type SchemaInfo struct {
	Current int `json:"current"` // 新库执行到第几个迁移脚本（空库是 0）
	Latest  int `json:"latest"`  // 程序自带到第几个
	Pending int `json:"pending"` // 换过去时要执行几个
}

// 新库里有什么。
const (
	ContentsEmpty     = "empty"     // 空库
	ContentsSimpleOps = "simpleops" // 已经有 SimpleOps 的数据
	ContentsOther     = "other"     // 有别的程序的表
)

// Contents 是新库里有什么。
type Contents struct {
	Kind          string   `json:"kind"`
	Tables        int      `json:"tables"`
	Users         int64    `json:"users"`
	Documents     int64    `json:"documents"`
	Conversations int64    `json:"conversations"`
	Models        int64    `json:"models"`
	Incidents     int64    `json:"incidents"`
	Clashes       []string `json:"clashes,omitempty"` // 别的程序的表里和 SimpleOps 同名的
	// Sibling 不为空：这是另一个 SimpleOps 程序的库（知识库平台的库给了 Agent，或者反过来），不能用。
	Sibling string `json:"sibling,omitempty"`
}

// KeyCheck 是新库里加密存的 Key（模型、向量/重排/图片模型、通知渠道）用本机的 secret.key 能解开几个。
// 解不开的说明那个库是另一台 Agent 用过的：换过去后要在页面上重新填。
type KeyCheck struct {
	Total    int `json:"total"`
	Readable int `json:"readable"`
}

// Current 是现在连着的库（判断“是不是同一个库”用）。DB 为空时不判断。
type Current struct {
	DB   *storage.Database
	Conn string
}

func (p *Probe) fail(format string, args ...any) {
	p.Problems = append(p.Problems, storage.Problem{Level: storage.LevelFail, Message: fmt.Sprintf(format, args...)})
}

func (p *Probe) warn(format string, args ...any) {
	p.Problems = append(p.Problems, storage.Problem{Level: storage.LevelWarn, Message: fmt.Sprintf(format, args...)})
}

// RunProbe 按 Agent 的库测试 conn，见 RunProbeFor。
func RunProbe(ctx context.Context, conn string, cur Current, sealer *secretbox.Sealer) *Probe {
	return RunProbeFor(ctx, AgentProgram, conn, cur, sealer)
}

// RunProbeFor 用临时连接测试 conn 能不能给 prog 用：启动自检（版本、字符集、建表权限，知识库平台还有 pgvector）、
// 表结构版本、库里有什么（是不是另一个程序的库）、是不是现在这个库、Key 能不能解开。最多 20 秒。sealer 为空时不检查 Key。
func RunProbeFor(ctx context.Context, prog Program, conn string, cur Current, sealer *secretbox.Sealer) *Probe {
	p := &Probe{Problems: []storage.Problem{}}
	d, err := Describe(conn)
	if err != nil {
		p.fail("%s", err.Error())
		return p
	}
	p.Described = d
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	db, err := storage.Open(ctx, conn, storage.Options{MaxOpenConns: 2, MaxIdleConns: 1, Database: prog.Database})
	if err != nil {
		p.fail("%s", Scrub(err.Error(), conn))
		return p
	}
	defer db.Close()
	p.Connected = true

	var r *storage.Report
	if prog.NeedVector {
		storage.EnsureVector(ctx, db)
		r = storage.CheckCandidateVector(ctx, db)
	} else {
		r = storage.CheckCandidate(ctx, db)
	}
	storage.CheckSchemaSet(ctx, db, r, prog.Set)
	p.Server, p.VectorVersion, p.LatencyMS = r.Server, r.VectorVersion, r.Latency.Milliseconds()
	p.Problems = append(p.Problems, r.Problems...)
	if status, err := prog.Set.Status(ctx, db); err == nil {
		p.Schema = SchemaInfo{Current: status.Current, Latest: status.Latest, Pending: len(status.Pending)}
	}

	p.Contents = inspectContents(ctx, db, prog)
	switch c := p.Contents; {
	case c.Sibling != "":
		p.fail("这个库是 %s 的库。%s 要用自己的库（默认库名 %s），请换一个库名。", c.Sibling, prog.Name, prog.Database)
	case c.Kind == ContentsOther && len(c.Clashes) > 0:
		p.fail("这个库里已经有别的程序的表，其中 %s 和 %s 要建的表同名，换过去会出错。请给 %s 单独建一个空库。",
			strings.Join(c.Clashes, "、"), prog.Name, prog.Name)
	case c.Kind == ContentsOther:
		p.warn("这个库里已经有 %d 张别的程序的表（不是 %s 建的）。能用，但建议给 %s 单独一个库，备份和权限都好管。", c.Tables, prog.Name, prog.Name)
	}

	if cur.DB != nil {
		if same, err := sameDatabase(ctx, cur.DB, db); err == nil && same {
			p.Same = "database"
			if strings.TrimSpace(conn) == strings.TrimSpace(cur.Conn) {
				p.Same = "identical"
				p.fail("这就是现在用的地址，不用换。")
			}
		}
	}
	if sealer != nil && p.Same == "" && p.Contents.Kind == ContentsSimpleOps {
		p.Keys = checkKeys(ctx, db, sealer)
	}
	p.OK = true
	for _, pr := range p.Problems {
		if pr.Level == storage.LevelFail {
			p.OK = false
		}
	}
	return p
}

// inspectContents 看新库（当前 schema）里有什么。查询出错（例如老版本没有某张表）就当 0。
// 两个程序的标志表：Agent 有会话表，知识库平台有知识库文档表、没有会话表。
func inspectContents(ctx context.Context, db *storage.Database, prog Program) Contents {
	var c Contents
	var tables []string
	rows, err := db.SQL.QueryContext(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = current_schema() ORDER BY tablename`)
	if err == nil {
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				tables = append(tables, name)
			}
		}
		rows.Close()
	}
	c.Tables = len(tables)
	has := map[string]bool{}
	for _, name := range tables {
		has[name] = true
	}
	agentDB := has["conversations"]
	kbDB := has["kb_documents"] && !has["conversations"]
	switch {
	case len(tables) == 0:
		c.Kind = ContentsEmpty
	case prog.NeedVector && agentDB:
		c.Kind, c.Sibling = ContentsOther, AgentProgram.Name
	case !prog.NeedVector && kbDB:
		c.Kind, c.Sibling = ContentsOther, "SimpleOps Knowledge（知识库平台）"
	case has["schema_migrations"]:
		c.Kind = ContentsSimpleOps
		count := func(q string) int64 {
			var n int64
			db.SQL.QueryRowContext(ctx, q).Scan(&n)
			return n
		}
		c.Users = count(`SELECT count(*) FROM users`)
		c.Documents = count(`SELECT count(*) FROM kb_documents WHERE deleted_at IS NULL`)
		c.Conversations = count(`SELECT count(*) FROM conversations`)
		c.Models = count(`SELECT count(*) FROM model_profiles`)
		c.Incidents = count(`SELECT count(*) FROM incidents`)
	default:
		c.Kind = ContentsOther
		ours, _ := prog.Set.TableNames()
		for _, name := range ours {
			if has[name] {
				c.Clashes = append(c.Clashes, name)
			}
		}
	}
	return c
}

// identity 是一个库（加 schema）的身份：数据库服务的启动时间 + 库的 oid + schema。
// 同一个库换个地址（IP、域名、VIP、连接池）连，身份不变。
func identity(ctx context.Context, db *storage.Database) (string, error) {
	var id string
	err := db.SQL.QueryRowContext(ctx, `
		SELECT pg_postmaster_start_time()::text || '/' ||
		       (SELECT oid FROM pg_database WHERE datname = current_database())::text || '/' ||
		       current_database() || '/' || current_schema()`).Scan(&id)
	return id, err
}

func sameDatabase(ctx context.Context, a, b *storage.Database) (bool, error) {
	x, err := identity(ctx, a)
	if err != nil {
		return false, err
	}
	y, err := identity(ctx, b)
	if err != nil {
		return false, err
	}
	return x == y, nil
}

// keyQueries 是新库里加密存 Key 的地方（目前的全部）。
var keyQueries = []string{
	`SELECT api_key_cipher FROM model_profiles WHERE coalesce(api_key_cipher, '') <> '' LIMIT 20`,
	`SELECT api_key_cipher FROM kb_generations WHERE api_key_cipher <> '' LIMIT 20`,
	`SELECT rerank_key_cipher FROM kb_settings WHERE rerank_key_cipher <> ''`,
	`SELECT vision_key_cipher FROM kb_settings WHERE vision_key_cipher <> ''`,
	`SELECT secret_sealed FROM notify_channels WHERE secret_sealed <> '' LIMIT 20`,
}

// checkKeys 试着用本机的 secret.key 解开新库里的 Key（只解不显示）。
func checkKeys(ctx context.Context, db *storage.Database, sealer *secretbox.Sealer) KeyCheck {
	var k KeyCheck
	for _, q := range keyQueries {
		rows, err := db.SQL.QueryContext(ctx, q)
		if err != nil {
			continue
		}
		for rows.Next() {
			var sealed string
			if rows.Scan(&sealed) != nil {
				continue
			}
			k.Total++
			if _, err := sealer.Open(sealed); err == nil {
				k.Readable++
			}
		}
		rows.Close()
	}
	return k
}

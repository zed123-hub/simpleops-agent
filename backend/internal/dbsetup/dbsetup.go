// Package dbsetup 是“还没接数据库”时的那一步：程序和数据库是分开的，安装时不碰数据库，
// 程序装好就能启动；管理员用默认管理员账号登录网页后，第一页填数据库地址、专属账号和密码，
// 测试连接，保存。保存后程序原地重启，用这个地址建自己的库（没有时）和表，进入正常使用。
//
// Agent 和知识库平台都用它，各自建各自的库（simpleops / simpleops_knowledge）：
// 两个程序填同一个数据库服务的地址，就是同一个 PostgreSQL 里两个库；填不同地址就是分开放。
//
// 地址加密存在 data_dir/database.json（和网页上“更换数据库地址”是同一个文件，见 dbswitch），
// 所以服务账号自己就能写，不用 root。自动部署（Docker、K8s、Ansible）可以照旧在配置里写 url_ref，
// 写了就不会进这一步。
package dbsetup

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/dbswitch"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// Service 是接数据库这一步的全部逻辑（HTTP 接口在 httpapi/setup_router.go）。
type Service struct {
	Product    string      // simpleops-agent / simpleops-knowledge（/healthz 里返回，安装脚本认它）
	Name       string      // 页面上显示的名字：SimpleOps Agent / SimpleOps Knowledge
	Version    string      // 程序版本
	Database   string      // 程序自己的库名（地址里没写库名时用它，没有就建）
	NeedVector bool        // 知识库平台要 pgvector
	Set        storage.Set // 程序自己的迁移脚本（看库里已经执行到第几个）
	Store      *dbswitch.Store
	// InstallToken 是安装令牌：服务器上的脚本也可以用它代替登录（自动化用）。
	InstallToken string
	// Restart 在地址保存好之后调用：程序停好服务、原地重启，用新地址正常启动。
	Restart func()

	mu       sync.Mutex
	sessions map[string]time.Time // 登录得到的令牌 → 过期时间
	fails    map[string]*failRecord
	saved    bool
	now      func() time.Time
}

type failRecord struct {
	count int
	until time.Time
}

// 登录试错的限制：同一个来源连续错 5 次，锁 5 分钟。
const (
	maxFails    = 5
	lockFor     = 5 * time.Minute
	sessionLife = 2 * time.Hour
)

// ErrLocked 表示试错太多，暂时不让登录。
var ErrLocked = errors.New("密码错太多次了，请 5 分钟后再试")

// ErrBadLogin 表示账号或密码不对。
var ErrBadLogin = errors.New("账号或密码不对。还没接数据库时只能用默认管理员登录（账号 SimpleOps，密码见安装说明）")

func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Login 只认默认管理员（根账号的初始账号密码）：还没接数据库，账号表还不存在。
// 成功返回一个令牌，2 小时内有效，只能用来接数据库。
func (s *Service) Login(username, password, from string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails == nil {
		s.fails = map[string]*failRecord{}
		s.sessions = map[string]time.Time{}
	}
	now := s.clock()
	if f := s.fails[from]; f != nil && now.Before(f.until) {
		return "", ErrLocked
	}
	okUser := strings.EqualFold(strings.TrimSpace(username), access.RootUsername)
	okPass := subtle.ConstantTimeCompare([]byte(password), []byte(access.DefaultRootPassword)) == 1
	if !okUser || !okPass {
		f := s.fails[from]
		if f == nil {
			f = &failRecord{}
			s.fails[from] = f
		}
		f.count++
		if f.count >= maxFails {
			f.count, f.until = 0, now.Add(lockFor)
		}
		return "", ErrBadLogin
	}
	delete(s.fails, from)
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := "setup_" + hex.EncodeToString(buf)
	for t, exp := range s.sessions { // 顺手清掉过期的
		if now.After(exp) {
			delete(s.sessions, t)
		}
	}
	s.sessions[token] = now.Add(sessionLife)
	return token, nil
}

// Authorized 判断请求带的令牌能不能接数据库：登录得到的令牌，或者安装令牌。
func (s *Service) Authorized(token string) bool {
	token = strings.TrimSpace(token)
	if token == "" {
		return false
	}
	if s.InstallToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.InstallToken)) == 1 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.sessions[token]
	return ok && s.clock().Before(exp)
}

// Contents 是库里已经有什么。
const (
	ContentsEmpty = "empty" // 空库（或刚建的库）
	ContentsOurs  = "ours"  // 已经有这个程序的数据：接着用
	ContentsOther = "other" // 有别的程序的表
)

// Result 是一次测试连接的结果（不含密码）。
type Result struct {
	OK            bool              `json:"ok"` // 能用：连得上，也没有“必须处理”的问题
	Connected     bool              `json:"connected"`
	Target        string            `json:"target"` // 主机:端口/库名
	User          string            `json:"user"`
	Server        string            `json:"server"`
	VectorVersion string            `json:"vector_version,omitempty"`
	Created       bool              `json:"created"` // 库是这次测试时新建的
	Contents      string            `json:"contents"`
	Tables        int               `json:"tables"`
	SchemaCurrent int               `json:"schema_current"` // 库里已经执行到第几个迁移脚本
	SchemaLatest  int               `json:"schema_latest"`
	Problems      []storage.Problem `json:"problems"`
}

func (r *Result) fail(format string, args ...any) {
	r.Problems = append(r.Problems, storage.Problem{Level: storage.LevelFail, Message: fmt.Sprintf(format, args...)})
}

func (r *Result) warn(format string, args ...any) {
	r.Problems = append(r.Problems, storage.Problem{Level: storage.LevelWarn, Message: fmt.Sprintf(format, args...)})
}

// ConnString 把页面上填的东西拼成连接串：库名不填（分项填写或整串里没写库名）就用程序自己的库名。
func (s *Service) ConnString(in dbswitch.Input) (string, error) {
	conn, err := in.ConnStringFor(s.Database)
	if err != nil {
		return "", err
	}
	return withDatabase(conn, s.Database), nil
}

// withDatabase 给没写库名的连接串补上库名（保存下来的地址和页面上显示的库名就是实际用的那个）。
func withDatabase(conn, database string) string {
	cfg, err := pgx.ParseConfig(conn)
	if err != nil || cfg.Database != "" {
		return conn
	}
	if strings.HasPrefix(conn, "postgres://") || strings.HasPrefix(conn, "postgresql://") {
		if u, err := url.Parse(conn); err == nil {
			u.Path = "/" + database
			return u.String()
		}
		return conn
	}
	return conn + " dbname=" + database
}

// Test 用临时连接试这个地址：连上（库不存在就用这个账号建）→ 自检（版本、字符集、建表权限，知识库还要 pgvector）
// → 看库里已经有什么。最多 30 秒，不保存任何东西。
func (s *Service) Test(ctx context.Context, conn string) *Result {
	r := &Result{Problems: []storage.Problem{}}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	existed := s.databaseExists(ctx, conn)
	db, err := storage.Open(ctx, conn, storage.Options{MaxOpenConns: 2, MaxIdleConns: 1, Database: s.Database})
	if err != nil {
		r.fail("%s", dbswitch.Scrub(err.Error(), conn))
		return r
	}
	defer db.Close()
	r.Connected, r.Target, r.User = true, db.Target, db.User
	r.Created = existed == "no"

	var report *storage.Report
	if s.NeedVector {
		storage.EnsureVector(ctx, db)
		report = storage.CheckCandidateVector(ctx, db)
	} else {
		report = storage.CheckCandidate(ctx, db)
	}
	r.Server, r.VectorVersion = report.Server, report.VectorVersion
	r.Problems = append(r.Problems, report.Problems...)
	if status, err := s.Set.Status(ctx, db); err == nil {
		r.SchemaCurrent, r.SchemaLatest = status.Current, status.Latest
	}
	s.inspect(ctx, db, r)

	r.OK = true
	for _, p := range r.Problems {
		if p.Level == storage.LevelFail {
			r.OK = false
		}
	}
	return r
}

// databaseExists 在建库之前看一眼库在不在（只为了告诉用户“这次新建了库”）：yes / no / 空（看不了）。
func (s *Service) databaseExists(ctx context.Context, conn string) string {
	db, err := storage.Open(ctx, conn, storage.Options{MaxOpenConns: 1})
	if err == nil {
		db.Close()
		return "yes"
	}
	if strings.Contains(err.Error(), "上没有库") {
		return "no"
	}
	return ""
}

// inspect 看库里有什么：空库、已经是这个程序的库（接着用），还是别的程序（包括另一个 SimpleOps 程序）的库。
func (s *Service) inspect(ctx context.Context, db *storage.Database, r *Result) {
	has := map[string]bool{}
	rows, err := db.SQL.QueryContext(ctx, `SELECT tablename FROM pg_tables WHERE schemaname = current_schema()`)
	if err == nil {
		for rows.Next() {
			var name string
			if rows.Scan(&name) == nil {
				has[name] = true
			}
		}
		rows.Close()
	}
	r.Tables = len(has)
	// 两个程序的标志表：Agent 有会话表，知识库平台有知识库文档表、没有会话表。
	agentDB := has["conversations"]
	kbDB := has["kb_documents"] && !has["conversations"]
	switch {
	case len(has) == 0:
		r.Contents = ContentsEmpty
	case s.NeedVector && agentDB:
		r.Contents = ContentsOther
		r.fail("这个库是 SimpleOps Agent 的库。知识库平台要用自己的库：库名不填（自动用 %s），或者填另一个库名。", s.Database)
	case !s.NeedVector && kbDB:
		r.Contents = ContentsOther
		r.fail("这个库是 SimpleOps Knowledge（知识库平台）的库。Agent 要用自己的库：库名不填（自动用 %s），或者填另一个库名。", s.Database)
	case has["schema_migrations"]:
		r.Contents = ContentsOurs
		r.warn("这个库里已经有 %s 的数据（%d 张表），保存后接着用这些数据。里面加密保存的 Key（模型、通知渠道等）"+
			"要用原来那台机器 data_dir 里的 secret.key 才能解开；解不开的在网页上重新填一遍就行。", s.Name, len(has))
	default:
		r.Contents = ContentsOther
		r.warn("这个库里已经有 %d 张别的程序的表。能用，但建议给 %s 单独一个库：库名不填就会自动建 %s。", len(has), s.Name, s.Database)
	}
}

// Save 再测一遍，能用就把地址加密记进 data_dir/database.json，然后让程序重启。
func (s *Service) Save(ctx context.Context, conn string) (*Result, error) {
	s.mu.Lock()
	if s.saved {
		s.mu.Unlock()
		return nil, errors.New("已经保存过了，程序正在重启，请稍等后刷新页面")
	}
	s.mu.Unlock()
	r := s.Test(ctx, conn)
	if !r.OK {
		return r, nil
	}
	addr, err := s.Store.Seal(conn)
	if err != nil {
		return nil, fmt.Errorf("保存数据库地址失败：%w", err)
	}
	addr.SetAt, addr.By = time.Now().UTC(), access.RootUsername+"（首次接数据库）"
	if _, err := s.Store.Update(func(st *dbswitch.State) error {
		st.Active, st.Trial = &addr, nil
		return nil
	}); err != nil {
		return nil, fmt.Errorf("保存数据库地址失败：%w", err)
	}
	s.mu.Lock()
	s.saved = true
	s.mu.Unlock()
	if s.Restart != nil {
		// 等回答发出去再重启。
		go func() {
			time.Sleep(500 * time.Millisecond)
			s.Restart()
		}()
	}
	return r, nil
}

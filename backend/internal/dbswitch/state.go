// Package dbswitch 管程序自己的数据库地址存在哪、从哪来，以及“在网页上更换数据库地址”（整个库换地址）。
// Agent 和知识库平台各用各的库，各自的数据目录里各有一份，互不影响。
//
// 地址从哪里来（优先级从高到低）：
//  1. data_dir/database.json 里的 active：第一次在网页上接的地址（dbsetup），或之后网页上（或服务器上的
//     switch-db.sh）换过的地址，连接串用 secret.key 加密；
//  2. config.yaml 的 database.url_ref：自动化部署时写的地址（例如 /etc/simpleops-agent/credentials/db_url）。
//
// 两处都没有时，程序以“接数据库”模式启动（见 dbsetup）。
//
// 为什么不直接改 db_url：那个文件是 root:simpleops-agent 640，服务又以 ProtectSystem=full 运行，自己写不了；
// data_dir 是服务唯一可写的地方。安装时的地址一直留着，随时可以用 switch-db.sh install 回去。
//
// 切换的过程（设计见 docs/design/12 2.11 节）：
//
//	测试（临时连接，不改动新库）→ 确认（根账号密码 + 手输库名）→ 等正在进行的回答和后台任务（最多 1 分钟）→
//	记下 trial → 服务重启 → 启动时先用 trial 的地址连接、自检、迁移、组装 →
//	成功：trial 变成 active，原来的地址留作 previous（“换回上一个”）；
//	失败：记下原因，用原来的地址照常启动（自动换回），页面上显示原因。
//
// 网页不复制数据：要把数据带过去，先在服务器上导出导入（手册“更换数据库地址”一节），再来换地址。
package dbswitch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// StateFile 是 data_dir 里记录换过的地址的文件名（权限 600，连接串加密）。
const StateFile = "database.json"

// 切换的种类。
const (
	KindSwitch  = "switch"  // 换到新地址
	KindBack    = "back"    // 换回上一个
	KindInstall = "install" // 回到安装时的地址（switch-db.sh install）
)

// Address 是一个数据库地址。Target、User 可以显示；连接串（含密码）只以加密形式存在 Sealed 里。
type Address struct {
	// Install 表示安装时的地址（config.yaml 的 url_ref）：连接串不另存，用的时候现读。
	Install bool      `json:"install,omitempty"`
	Sealed  string    `json:"sealed,omitempty"`
	Target  string    `json:"target"` // 主机:端口/库名
	User    string    `json:"user,omitempty"`
	SetAt   time.Time `json:"set_at,omitempty"`
	By      string    `json:"by,omitempty"`
}

// View 是给页面看的地址（不带加密的连接串）。
type View struct {
	Install bool       `json:"install"`
	Target  string     `json:"target"`
	User    string     `json:"user"`
	SetAt   *time.Time `json:"set_at,omitempty"`
	By      string     `json:"by,omitempty"`
}

// View 去掉连接串，只留可以显示的部分。
func (a *Address) View() *View {
	if a == nil {
		return nil
	}
	v := &View{Install: a.Install, Target: a.Target, User: a.User, By: a.By}
	if !a.SetAt.IsZero() {
		at := a.SetAt
		v.SetAt = &at
	}
	return v
}

// Trial 是确认了、等重启时试的新地址。
type Trial struct {
	To       Address   `json:"to"`
	Kind     string    `json:"kind"`
	By       string    `json:"by"`
	IP       string    `json:"ip,omitempty"`
	At       time.Time `json:"at"`
	Attempts int       `json:"attempts"` // 启动时试过几次：试到一半程序退出了，下次启动就不再试
}

// Result 是最近一次切换的结果（页面上显示；写进操作日志后 Logged 为 true）。
type Result struct {
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	OK      bool      `json:"ok"`
	From    string    `json:"from"`
	To      string    `json:"to"`
	By      string    `json:"by"`
	IP      string    `json:"ip,omitempty"`
	Message string    `json:"message,omitempty"` // 失败的原因（不含密码）
	Logged  bool      `json:"logged"`
}

// State 是 database.json 的内容。
type State struct {
	Active   *Address `json:"active,omitempty"`   // 换过的地址；空表示用安装时的
	Previous *Address `json:"previous,omitempty"` // 上一个地址（“换回上一个”）
	Trial    *Trial   `json:"trial,omitempty"`    // 等重启时试的地址
	Last     *Result  `json:"last,omitempty"`
}

// Store 读写 data_dir/database.json。
type Store struct {
	dataDir string
	path    string
	mu      sync.Mutex
	sealer  *secretbox.Sealer
}

// NewStore 创建 Store。不会马上读密钥：没换过地址时（大多数情况）根本用不到 secret.key，
// 也就不会在 root 执行 simpleops-check 时替服务生成一个它读不了的密钥文件。
func NewStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, errors.New("没有配置 data_dir：更换数据库地址要把新地址加密存在数据目录里")
	}
	return &Store{dataDir: dataDir, path: filepath.Join(dataDir, StateFile)}, nil
}

// Path 返回状态文件的位置。
func (s *Store) Path() string { return s.path }

func (s *Store) box() (*secretbox.Sealer, error) {
	if s.sealer == nil {
		sealer, err := secretbox.New(s.dataDir)
		if err != nil {
			return nil, err
		}
		s.sealer = sealer
	}
	return s.sealer, nil
}

// Sealer 返回 data_dir 的加密器（测试新库里的 Key 能不能解开时用）。
func (s *Store) Sealer() (*secretbox.Sealer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.box()
}

// Load 读状态；文件不存在时返回空状态（一直用安装时的地址）。
func (s *Store) Load() (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (s *Store) load() (State, error) {
	var st State
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, fmt.Errorf("读取 %s 失败: %w", s.path, err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s 内容坏了（%v）：可以用 switch-db.sh install 回到安装时的地址", s.path, err)
	}
	return st, nil
}

// Update 读出状态、修改、写回（先写临时文件再改名，不会留下写了一半的文件）。
func (s *Store) Update(fn func(*State) error) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return st, err
	}
	if err := fn(&st); err != nil {
		return st, err
	}
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return st, err
	}
	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return st, fmt.Errorf("写 %s 失败: %w", tmp, err)
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()
		return st, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return st, err
	}
	if err := f.Close(); err != nil {
		return st, err
	}
	return st, os.Rename(tmp, s.path)
}

// Seal 把连接串加密成一个地址（By、SetAt 由调用方填）。
func (s *Store) Seal(conn string) (Address, error) {
	d, err := Describe(conn)
	if err != nil {
		return Address{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	box, err := s.box()
	if err != nil {
		return Address{}, err
	}
	sealed, err := box.Seal(conn)
	if err != nil {
		return Address{}, err
	}
	return Address{Sealed: sealed, Target: d.Target, User: d.User}, nil
}

// Conn 返回地址的连接串：安装时的地址现读 install，换过的解密。
func (s *Store) Conn(a Address, install func() (string, error)) (string, error) {
	if a.Install {
		return install()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	box, err := s.box()
	if err != nil {
		return "", err
	}
	conn, err := box.Open(a.Sealed)
	if err != nil {
		return "", fmt.Errorf("换过的数据库地址（%s）解不开：数据目录里的 secret.key 可能被换过。"+
			"可以在服务器上执行 bash /usr/share/simpleops-agent/deploy/switch-db.sh install 回到安装时的地址", a.Target)
	}
	return conn, nil
}

// InstallAddress 描述安装时的地址。
func InstallAddress(install func() (string, error)) (Address, error) {
	conn, err := install()
	if err != nil {
		return Address{}, err
	}
	d, err := Describe(conn)
	if err != nil {
		return Address{}, err
	}
	return Address{Install: true, Target: d.Target, User: d.User}, nil
}

// Resolve 返回现在该用的连接串和地址：换过的（active）优先，没有就用安装时的。
func (s *Store) Resolve(st State, install func() (string, error)) (string, Address, error) {
	if st.Active != nil {
		conn, err := s.Conn(*st.Active, install)
		return conn, *st.Active, err
	}
	conn, err := install()
	if err != nil {
		return "", Address{}, err
	}
	addr, err := InstallAddress(func() (string, error) { return conn, nil })
	return conn, addr, err
}

// Described 是连接串里可以显示的部分。
type Described struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	User     string `json:"user"`
	Target   string `json:"target"`
	password string
}

// Describe 解析连接串，返回主机、端口、库名、账号（不含密码）。
func Describe(conn string) (Described, error) {
	cfg, err := pgx.ParseConfig(strings.TrimSpace(conn))
	if err != nil || cfg.Host == "" {
		// 解析错误里可能带着连接串原文（含密码），不原样返回。
		return Described{}, errors.New("连接串格式不对：应该是 postgres://账号:密码@主机:端口/库名?sslmode=disable 或 host=… port=… user=… password=… dbname=… 的写法")
	}
	if cfg.Database == "" {
		cfg.Database = storage.AgentDatabase // 没写库名：连接时用 Agent 自己的库名（没有就自动建）
	}
	return Described{
		Host: cfg.Host, Port: int(cfg.Port), Database: cfg.Database, User: cfg.User,
		Target:   fmt.Sprintf("%s:%d/%s", cfg.Host, cfg.Port, cfg.Database),
		password: cfg.Password,
	}, nil
}

// Scrub 把消息里可能出现的密码换成 ***（错误原因要显示在页面上、写进操作日志）。
func Scrub(message, conn string) string {
	d, err := Describe(conn)
	if err == nil && len(d.password) >= 3 {
		message = strings.ReplaceAll(message, d.password, "***")
	}
	if conn = strings.TrimSpace(conn); conn != "" {
		message = strings.ReplaceAll(message, conn, d.Target)
	}
	return message
}

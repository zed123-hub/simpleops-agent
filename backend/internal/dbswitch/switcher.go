package dbswitch

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// 切换进行到哪一步。
const (
	PhaseDraining   = "draining"   // 等正在进行的回答和后台任务结束
	PhaseRestarting = "restarting" // 正在重启
)

// ErrBusy 表示已经在切换了。
var ErrBusy = errors.New("正在更换数据库地址，请等这次完成")

// ErrNoPrevious 表示没有“上一个地址”。
var ErrNoPrevious = errors.New("还没有换过数据库地址，没有上一个地址可以换回")

// Progress 是正在进行的切换（页面每秒查一次）。
type Progress struct {
	Phase    string     `json:"phase"` // "" 表示没在切换
	Kind     string     `json:"kind,omitempty"`
	To       string     `json:"to,omitempty"`
	Since    *time.Time `json:"since,omitempty"`
	Deadline *time.Time `json:"deadline,omitempty"` // 最多等到什么时候（之后不再等，直接重启）
	Turns    int        `json:"turns"`              // 还在进行的回答（含排队）
	Jobs     int        `json:"jobs"`               // 还在执行的后台任务（建索引、图片理解、故障调查……）
	Error    string     `json:"error,omitempty"`    // 没能开始重启的原因
}

// Switcher 是运行中的服务里负责切换的部分（页面上的测试、切换、换回上一个）。
type Switcher struct {
	Store   *Store
	DB      *storage.Database // 现在连着的库
	Conn    string            // 现在的连接串（只用来判断“和现在一模一样”，不外传）
	Addr    Address           // 现在的地址
	Install func() (string, error)
	// Busy 返回本实例上还在进行的回答和后台任务数。
	Busy func(ctx context.Context) (turns, jobs int)
	// Restart 让服务重启（app 包：停止接口和后台任务、保存好答复后，重新执行自己）。
	Restart func()
	// MaxWait 是最多等正在进行的工作多久（默认 1 分钟）。
	MaxWait time.Duration
	// Program 是哪个程序的库（不填是 Agent；知识库平台填它自己的库名、迁移脚本，要 pgvector）。
	Program Program

	mu   sync.Mutex
	prog Progress
}

// Switching 表示正在切换（这期间不接新的提问，后台任务不取新任务）。
func (s *Switcher) Switching() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prog.Phase != ""
}

// Progress 返回切换进度。
func (s *Switcher) Progress() Progress {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prog
}

// Candidate 返回要测试或切换的地址：use 为 "previous" 时是上一个地址，否则是页面上填的新地址。
// 新地址还没加密（Sealed 为空），Begin 时再加密。
func (s *Switcher) Candidate(use string, in Input) (string, Address, error) {
	if use == "previous" {
		st, err := s.Store.Load()
		if err != nil {
			return "", Address{}, err
		}
		if st.Previous == nil {
			return "", Address{}, ErrNoPrevious
		}
		conn, err := s.Store.Conn(*st.Previous, s.Install)
		if err != nil {
			return "", Address{}, err
		}
		return conn, *st.Previous, nil
	}
	conn, err := in.ConnString()
	if err != nil {
		return "", Address{}, err
	}
	d, err := Describe(conn)
	if err != nil {
		return "", Address{}, err
	}
	return conn, Address{Target: d.Target, User: d.User}, nil
}

// Test 用临时连接测试 conn（只读）。
func (s *Switcher) Test(ctx context.Context, conn string) *Probe {
	sealer, _ := s.Store.Sealer()
	return RunProbeFor(ctx, s.program(), conn, Current{DB: s.DB, Conn: s.Conn}, sealer)
}

// Begin 开始切换：等正在进行的回答和后台任务（最多 MaxWait），记下 trial，然后重启。
// 调用方（接口）已经测试过地址、核对过根账号密码和库名。立即返回，进度看 Progress。
func (s *Switcher) Begin(kind, conn string, to Address, by, ip string) error {
	if !to.Install && to.Sealed == "" {
		sealed, err := s.Store.Seal(conn)
		if err != nil {
			return err
		}
		to = sealed
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.prog.Phase != "" {
		return ErrBusy
	}
	wait := s.MaxWait
	if wait <= 0 {
		wait = time.Minute
	}
	now := time.Now().UTC()
	deadline := now.Add(wait)
	s.prog = Progress{Phase: PhaseDraining, Kind: kind, To: to.Target, Since: &now, Deadline: &deadline}
	go s.drain(Trial{To: to, Kind: kind, By: by, IP: ip, At: now}, deadline)
	return nil
}

func (s *Switcher) drain(t Trial, deadline time.Time) {
	for {
		turns, jobs := 0, 0
		if s.Busy != nil {
			turns, jobs = s.Busy(context.Background())
		}
		s.mu.Lock()
		s.prog.Turns, s.prog.Jobs = turns, jobs
		s.mu.Unlock()
		if turns+jobs == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Second)
	}
	if _, err := s.Store.Update(func(st *State) error {
		st.Trial = &t
		return nil
	}); err != nil {
		s.mu.Lock()
		s.prog = Progress{Error: "记下新地址失败，没有切换：" + err.Error()}
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	s.prog.Phase = PhaseRestarting
	s.mu.Unlock()
	if s.Restart != nil {
		s.Restart()
	}
}

// Location 是“现在数据存在哪里”：页面上的存储位置卡片和“设定 › 数据库”用。
type Location struct {
	Described
	Source        string     `json:"source"` // install：安装时的地址；switched：换过的地址
	SetAt         *time.Time `json:"set_at,omitempty"`
	By            string     `json:"by,omitempty"`
	InstallTarget string     `json:"install_target,omitempty"` // 安装时的地址（换过时显示）
	Previous      *View      `json:"previous,omitempty"`
	Last          *Result    `json:"last,omitempty"`
	Progress      Progress   `json:"progress"`
}

// Location 返回现在的存储位置和切换情况。
func (s *Switcher) Location() Location {
	loc := Location{Source: "install", Progress: s.Progress()}
	if s.DB != nil {
		loc.Described = Described{Host: s.DB.Host, Port: s.DB.Port, Database: s.DB.Name, User: s.DB.User, Target: s.DB.Target}
	}
	if !s.Addr.Install {
		loc.Source = "switched"
		if v := s.Addr.View(); v != nil {
			loc.SetAt, loc.By = v.SetAt, v.By
		}
		if install, err := InstallAddress(s.Install); err == nil {
			loc.InstallTarget = install.Target
		}
	}
	if st, err := s.Store.Load(); err == nil {
		loc.Previous = st.Previous.View()
		loc.Last = st.Last
	}
	return loc
}

// Inspector 在 storage.Inspector 的数据库信息上加上存储位置（GET /database）。
type Inspector struct {
	Base     *storage.Inspector
	Switcher *Switcher
}

// Info 是 GET /database 的内容。
type Info struct {
	*storage.Info
	Location Location `json:"location"`
}

// Info 做一次自检并收集信息。
func (i *Inspector) Info(ctx context.Context) (any, error) {
	raw, err := i.Base.Info(ctx)
	if err != nil {
		return nil, err
	}
	return &Info{Info: raw.(*storage.Info), Location: i.Switcher.Location()}, nil
}

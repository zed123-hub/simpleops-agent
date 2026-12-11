package dbswitch

import (
	"fmt"
	"time"
)

// Startup 是服务启动时选好的数据库地址。有待试的新地址（trial）时先用它；
// 试不成（连不上、自检或迁移不过、组装失败）就调 Fail，回到原来的地址照常启动。
type Startup struct {
	store    *Store
	Conn     string  // 这次用哪个连接串
	Addr     Address // 这次用的地址
	Trial    *Trial  // 这次在试的新地址；nil 表示照常启动
	From     Address // 试新地址之前在用的地址
	fromConn string  // 它的连接串（试不成时回到这里）
	Notice   string  // 新地址没试成的原因（启动日志里打出来）
	now      func() time.Time
}

// Prepare 读 database.json，决定这次用哪个地址。
// 试新地址前先把 Attempts 记成 1：要是试到一半程序退出了（被系统停掉、内存不够），下次启动就不再试，直接换回。
func Prepare(store *Store, install func() (string, error)) (*Startup, error) {
	st, err := store.Load()
	if err != nil {
		return nil, err
	}
	conn, addr, err := store.Resolve(st, install)
	if err != nil {
		return nil, err
	}
	s := &Startup{store: store, Conn: conn, Addr: addr, From: addr, fromConn: conn, now: func() time.Time { return time.Now().UTC() }}
	t := st.Trial
	if t == nil {
		return s, nil
	}
	if t.Attempts >= 1 {
		s.record(*t, false, "上次用新地址启动时程序中途退出了（可能被系统停掉或内存不够），已换回原来的地址")
		return s, nil
	}
	trialConn, err := store.Conn(t.To, install)
	if err != nil {
		s.record(*t, false, err.Error())
		return s, nil
	}
	if _, err := store.Update(func(st *State) error {
		if st.Trial != nil {
			st.Trial.Attempts++
		}
		return nil
	}); err != nil {
		return nil, err
	}
	s.Trial, s.Conn, s.Addr = t, trialConn, t.To
	return s, nil
}

// Fail 新地址没试成：记下原因（去掉密码），回到原来的地址。
func (s *Startup) Fail(cause error) {
	if s.Trial == nil {
		return
	}
	msg := Scrub(Scrub(cause.Error(), s.Conn), s.fromConn)
	s.record(*s.Trial, false, msg)
	s.Trial, s.Conn, s.Addr = nil, s.fromConn, s.From
}

// Commit 新地址试成了：它变成现在的地址，原来的留作“上一个”（页面上的“换回上一个”）。
func (s *Startup) Commit() error {
	if s.Trial == nil {
		return nil
	}
	t := *s.Trial
	now := s.now()
	_, err := s.store.Update(func(st *State) error {
		prev := s.From
		st.Previous = &prev
		to := t.To
		to.SetAt, to.By = now, t.By
		if to.Install {
			st.Active = nil
		} else {
			st.Active = &to
		}
		st.Trial = nil
		st.Last = &Result{At: now, Kind: t.Kind, OK: true, From: s.From.Target, To: t.To.Target, By: t.By, IP: t.IP}
		return nil
	})
	if err == nil {
		s.Addr = t.To
		s.Addr.SetAt, s.Addr.By = now, t.By
	}
	s.Trial = nil
	return err
}

func (s *Startup) record(t Trial, ok bool, msg string) {
	s.Notice = msg
	_, err := s.store.Update(func(st *State) error {
		st.Trial = nil
		st.Last = &Result{At: s.now(), Kind: t.Kind, OK: ok, From: s.From.Target, To: t.To.Target, By: t.By, IP: t.IP, Message: msg}
		return nil
	})
	if err != nil {
		s.Notice += fmt.Sprintf("（另外，写 %s 失败：%v）", s.store.Path(), err)
	}
}

// Unlogged 返回还没写进操作日志的最近一次结果（启动完成后写进现在连着的库的操作日志）。
func (s *Startup) Unlogged() *Result {
	st, err := s.store.Load()
	if err != nil || st.Last == nil || st.Last.Logged {
		return nil
	}
	return st.Last
}

// MarkLogged 标记最近一次结果已写进操作日志。
func (s *Startup) MarkLogged() error {
	_, err := s.store.Update(func(st *State) error {
		if st.Last != nil {
			st.Last.Logged = true
		}
		return nil
	})
	return err
}

// ActiveConn 返回现在该用的连接串（不处理待试的新地址）：给 reset-root-password、simpleops-check 这类服务器上的命令用，
// 让它们和服务连的是同一个库。
func ActiveConn(dataDir string, install func() (string, error)) (string, Address, error) {
	if dataDir == "" {
		conn, err := install()
		if err != nil {
			return "", Address{}, err
		}
		addr, err := InstallAddress(func() (string, error) { return conn, nil })
		return conn, addr, err
	}
	store, err := NewStore(dataDir)
	if err != nil {
		return "", Address{}, err
	}
	st, err := store.Load()
	if err != nil {
		return "", Address{}, err
	}
	return store.Resolve(st, install)
}

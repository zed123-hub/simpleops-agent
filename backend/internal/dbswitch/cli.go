package dbswitch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// CLI 是服务器上 deploy/switch-db.sh 调用的命令（simpleops-server -db-switch <命令>），网页进不去时用。
// 和网页走同一套：测试 → 手输库名确认 → 记下 trial → （脚本）重启服务 → 启动时试新地址，不成功自动换回。
// 能在服务器上以 root 执行脚本的人本来就管着这台机器，所以这里不再要根账号密码。
//
//	status            现在用的库、安装时的地址、上一个地址、最近一次切换
//	test              从标准输入读连接串，只测试
//	stage             从标准输入读连接串，测试通过且 -confirm-db 和库名一致时记下，重启服务后生效
//	back              记下“换回上一个”（-confirm-db 填上一个地址的库名）
//	install           直接回到安装时的地址（/etc/simpleops-agent/credentials/db_url），重启服务后生效
//	wait              等重启后的结果（最多 2 分钟），成功退出码 0
type CLI struct {
	Store   *Store
	Install func() (string, error)
	In      io.Reader
	Out     io.Writer
	By      string
	Wait    time.Duration
}

// Run 执行一个命令，返回退出码。
func (c *CLI) Run(ctx context.Context, cmd, confirmDB string) int {
	var err error
	switch cmd {
	case "status":
		err = c.status()
	case "test":
		err = c.test(ctx)
	case "stage":
		err = c.stage(ctx, confirmDB, false)
	case "back":
		err = c.stage(ctx, confirmDB, true)
	case "install":
		err = c.useInstall()
	case "wait":
		err = c.waitResult(ctx)
	default:
		err = fmt.Errorf("不认识的命令 %q：可用 status、test、stage、back、install、wait", cmd)
	}
	if err != nil {
		fmt.Fprintln(c.Out, "失败："+err.Error())
		return 1
	}
	return 0
}

func (c *CLI) printf(format string, args ...any) { fmt.Fprintf(c.Out, format+"\n", args...) }

func when(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") }

func (c *CLI) status() error {
	st, err := c.Store.Load()
	if err != nil {
		return err
	}
	install, installErr := InstallAddress(c.Install)
	if st.Active != nil {
		c.printf("现在用的库：%s（账号 %s）· 换过的地址，%s 由 %s 换", st.Active.Target, st.Active.User, when(st.Active.SetAt), st.Active.By)
		if installErr == nil {
			c.printf("安装时的地址：%s（switch-db.sh install 可以回去）", install.Target)
		}
	} else if installErr == nil {
		c.printf("现在用的库：%s（账号 %s）· 安装时的地址", install.Target, install.User)
	} else {
		c.printf("安装时的地址读不出来：%v", installErr)
	}
	if st.Previous != nil {
		c.printf("上一个地址：%s（switch-db.sh back 可以换回）", st.Previous.Target)
	}
	if st.Trial != nil {
		c.printf("等重启后生效：%s（%s 由 %s 确认）", st.Trial.To.Target, when(st.Trial.At), st.Trial.By)
	}
	if r := st.Last; r != nil {
		if r.OK {
			c.printf("最近一次切换：%s 成功，%s → %s", when(r.At), r.From, r.To)
		} else {
			c.printf("最近一次切换：%s 没成功（%s → %s），已自动换回。原因：%s", when(r.At), r.From, r.To, r.Message)
		}
	}
	return nil
}

func (c *CLI) readConn() (string, error) {
	line, err := bufio.NewReader(c.In).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "", errors.New("没有读到连接串")
	}
	return line, nil
}

// probe 测试 conn；能连上现在的库时顺便判断是不是同一个库。
func (c *CLI) probe(ctx context.Context) (string, *Probe, error) {
	conn, err := c.readConn()
	if err != nil {
		return "", nil, err
	}
	return conn, c.probeConn(ctx, conn), nil
}

func (c *CLI) probeConn(ctx context.Context, conn string) *Probe {
	var cur Current
	if curConn, _, err := ActiveConn(c.Store.dataDir, c.Install); err == nil {
		openCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if db, err := storage.Open(openCtx, curConn, storage.Options{MaxOpenConns: 1}); err == nil {
			defer db.Close()
			cur = Current{DB: db, Conn: curConn}
		}
		cancel()
	}
	sealer, _ := c.Store.Sealer()
	p := RunProbe(ctx, conn, cur, sealer)
	c.printProbe(p)
	return p
}

func (c *CLI) printProbe(p *Probe) {
	if p.Connected {
		c.printf("新地址：%s（账号 %s），%s，pgvector %s，一次查询 %d ms", p.Target, p.User, p.Server, orDash(p.VectorVersion), p.LatencyMS)
	}
	switch p.Contents.Kind {
	case ContentsEmpty:
		c.printf("库里有什么：空库。换过去后只有根账号 SimpleOps（密码 SimpleOps），模型、知识库、会话都要重新来。")
	case ContentsSimpleOps:
		c.printf("库里有什么：已有 SimpleOps 数据——账号 %d、知识库文档 %d、会话 %d、模型 %d、故障 %d；表结构版本 %d（程序到 %d）。",
			p.Contents.Users, p.Contents.Documents, p.Contents.Conversations, p.Contents.Models, p.Contents.Incidents, p.Schema.Current, p.Schema.Latest)
	case ContentsOther:
		c.printf("库里有什么：%d 张别的程序的表。", p.Contents.Tables)
	}
	if p.Same == "database" {
		c.printf("这就是现在用的库，只是换个连法：数据不变。")
	}
	if p.Keys.Total > p.Keys.Readable {
		c.printf("注意：库里 %d 个加密的 Key 有 %d 个用这台机器的 secret.key 解不开（是另一台 Agent 存的），换过去后要在网页上重新填。",
			p.Keys.Total, p.Keys.Total-p.Keys.Readable)
	}
	for _, pr := range p.Problems {
		label := "建议处理"
		if pr.Level == storage.LevelFail {
			label = "必须处理"
		}
		c.printf("%s：%s", label, pr.Message)
	}
	if p.OK {
		c.printf("测试通过。")
	} else {
		c.printf("测试没通过，不能换到这个地址。")
	}
}

func orDash(s string) string {
	if s == "" {
		return "（未启用）"
	}
	return s
}

func (c *CLI) test(ctx context.Context) error {
	_, p, err := c.probe(ctx)
	if err != nil {
		return err
	}
	if !p.OK {
		return errors.New("测试没通过")
	}
	return nil
}

func (c *CLI) stage(ctx context.Context, confirmDB string, back bool) error {
	var conn string
	var to Address
	kind := KindSwitch
	if back {
		st, err := c.Store.Load()
		if err != nil {
			return err
		}
		if st.Previous == nil {
			return ErrNoPrevious
		}
		if conn, err = c.Store.Conn(*st.Previous, c.Install); err != nil {
			return err
		}
		to, kind = *st.Previous, KindBack
	} else {
		var err error
		if conn, err = c.readConn(); err != nil {
			return err
		}
	}
	p := c.probeConn(ctx, conn)
	if !p.OK {
		return errors.New("测试没通过，没有记下")
	}
	if strings.TrimSpace(confirmDB) != p.Database {
		return fmt.Errorf("库名对不上：确认时要输入新库的库名 %s", p.Database)
	}
	if !back {
		sealed, err := c.Store.Seal(conn)
		if err != nil {
			return err
		}
		to = sealed
	}
	_, err := c.Store.Update(func(st *State) error {
		st.Trial = &Trial{To: to, Kind: kind, By: c.By, At: time.Now().UTC()}
		return nil
	})
	if err != nil {
		return err
	}
	c.printf("已记下：重启服务后先试 %s，不成功会自动换回现在的地址。", p.Target)
	return nil
}

func (c *CLI) useInstall() error {
	install, err := InstallAddress(c.Install)
	if err != nil {
		return err
	}
	_, err = c.Store.Update(func(st *State) error {
		if st.Active == nil && st.Trial == nil {
			return errors.New("现在用的就是安装时的地址，不用换")
		}
		from := install.Target
		if st.Active != nil {
			from = st.Active.Target
			prev := *st.Active
			st.Previous = &prev
		}
		st.Active, st.Trial = nil, nil
		st.Last = &Result{At: time.Now().UTC(), Kind: KindInstall, OK: true, From: from, To: install.Target, By: c.By}
		return nil
	})
	if err != nil {
		return err
	}
	c.printf("已改回安装时的地址 %s，重启服务后生效。", install.Target)
	return nil
}

func (c *CLI) waitResult(ctx context.Context) error {
	wait := c.Wait
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for {
		st, err := c.Store.Load()
		if err != nil {
			return err
		}
		if st.Trial == nil { // 服务启动时试完了（成功或换回），trial 就清掉了
			c.status()
			if st.Last != nil && !st.Last.OK {
				return errors.New("没换成，服务已用原来的地址启动")
			}
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("等了 2 分钟服务还没试完新地址：请看 journalctl -u simpleops-agent -n 50")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

package sshexec

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件测“SSH 卡住时不能把 Agent 一起卡住”：对方接了连接却在某一步不再回应时，
// Run 必须在命令时限内返回（生产上时限是 30 秒，这里用 1 秒，断言 5 秒内一定回来）。

// hangStage 是假 SSH 服务在哪一步装死。
type hangStage int

const (
	hangHandshake hangStage = iota // 接了 TCP 连接，一个字都不说
	hangSession                    // 登录成功，但不回应建会话的请求
	hangCommand                    // 会话建好、命令也收下了，但命令永远不结束
)

// startHangingServer 起一个只在本机监听的假 SSH 服务，在 stage 那一步装死。返回地址和端口。
func startHangingServer(t *testing.T, stage hangStage) (string, int) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) { return nil, nil },
	}
	config.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			if stage == hangHandshake {
				continue // 不握手，连接一直挂着
			}
			go serveHanging(conn, config, stage)
		}
	}()
	addr := listener.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func serveHanging(conn net.Conn, config *ssh.ServerConfig, stage hangStage) {
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	if stage == hangSession {
		return // 不读 chans：客户端建会话的请求永远等不到回应
	}
	for nc := range chans {
		ch, requests, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range requests {
				_ = req.Reply(req.Type == "exec", nil) // 收下命令，但永远不发退出码、不关会话
			}
		}()
		_ = ch
	}
}

func hangingHost(t *testing.T, address string, port int) *inventory.Host {
	t.Setenv("SIMPLEOPS_TEST_HANG_PASSWORD", "x")
	return &inventory.Host{
		Address: address,
		SSH: inventory.SSHLogin{
			Port: port, User: "simpleops_ro", AuthMethod: "password",
			CredentialRef: "env:SIMPLEOPS_TEST_HANG_PASSWORD", InsecureSkipHostKeyCheck: true,
		},
	}
}

func TestRunReturnsWhenServerHangs(t *testing.T) {
	stages := map[string]hangStage{"握手时": hangHandshake, "建会话时": hangSession, "执行命令时": hangCommand}
	for name, stage := range stages {
		t.Run(name, func(t *testing.T) {
			address, port := startHangingServer(t, stage)
			e := NewExecutor(time.Second, 1024, 1)
			started := time.Now()
			_, err := e.Run(context.Background(), hangingHost(t, address, port), "uptime")
			elapsed := time.Since(started)
			if err == nil {
				t.Fatal("对方装死时应该报错")
			}
			if elapsed > 5*time.Second {
				t.Fatalf("对方%s装死，Run 用了 %s 才返回（时限 1 秒）", name, elapsed)
			}
			if !strings.Contains(err.Error(), "超时") {
				t.Fatalf("错误里应说明是超时：%v", err)
			}
		})
	}
}

// 用户点了“停止”（ctx 被取消）时，就算还没到命令时限也要马上返回。
func TestRunReturnsWhenCanceled(t *testing.T) {
	address, port := startHangingServer(t, hangSession)
	e := NewExecutor(time.Minute, 1024, 1)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	started := time.Now()
	if _, err := e.Run(ctx, hangingHost(t, address, port), "uptime"); err == nil {
		t.Fatal("取消后应该报错")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("取消后 Run 用了 %s 才返回", elapsed)
	}
}

// 拿主机指纹时对方不说话，也要按 ctx 返回，不能等满 10 秒。
func TestFetchHostKeyHonorsContext(t *testing.T) {
	address, port := startHangingServer(t, hangHandshake)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := FetchHostKey(ctx, address, port); err == nil {
		t.Fatal("对方不说话时应该报错")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("FetchHostKey 用了 %s 才返回：%s", elapsed, net.JoinHostPort(address, strconv.Itoa(port)))
	}
}

package sshexec

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// testSSHServer 是测试用的 SSH 服务：只认 allowed 这把公钥，exec 请求按 outputs 回答，退出码 0。
type testSSHServer struct {
	addr        string
	fingerprint string
	commands    []string // 收到过的命令
}

func startTestSSHServer(t *testing.T, allowed ssh.PublicKey, outputs map[string]string) *testSSHServer {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) == string(allowed.Marshal()) {
				return nil, nil
			}
			return nil, os.ErrPermission
		},
	}
	config.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	srv := &testSSHServer{addr: ln.Addr().String(), fingerprint: ssh.FingerprintSHA256(signer.PublicKey())}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.serve(conn, config, outputs)
		}
	}()
	return srv
}

func (s *testSSHServer) serve(conn net.Conn, config *ssh.ServerConfig, outputs map[string]string) {
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChan := range chans {
		ch, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for req := range requests {
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				command := string(req.Payload[4:])
				s.commands = append(s.commands, command)
				req.Reply(true, nil)
				ch.Write([]byte(outputs[command]))
				status := make([]byte, 4)
				binary.BigEndian.PutUint32(status, 0)
				ch.SendRequest("exit-status", false, status)
				return
			}
		}()
	}
}

// writeKey 把私钥写进临时文件，返回 file: 引用。
func writeKey(t *testing.T, pem string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(pem), 0o600); err != nil {
		t.Fatal(err)
	}
	return "file:" + path
}

func splitAddr(t *testing.T, addr string) (string, int) {
	t.Helper()
	host, port, _ := net.SplitHostPort(addr)
	p, _ := net.LookupPort("tcp", port)
	return host, p
}

// 生成的钥匙：私钥能被解析、和公钥对得上；公钥一行里没有需要加引号的字符。
func TestGenerateKeyPair(t *testing.T) {
	pair, err := GenerateKeyPair("simpleops-agent@simpleops-01")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey([]byte(pair.PrivatePEM))
	if err != nil {
		t.Fatalf("生成的私钥应能解析：%v", err)
	}
	if got := ssh.FingerprintSHA256(signer.PublicKey()); got != pair.Fingerprint {
		t.Fatalf("私钥和公钥指纹对不上：%s / %s", got, pair.Fingerprint)
	}
	if !strings.HasPrefix(pair.AuthorizedKey, "ssh-ed25519 ") || !strings.HasSuffix(pair.AuthorizedKey, " simpleops-agent@simpleops-01") {
		t.Fatalf("公钥一行的格式不对：%q", pair.AuthorizedKey)
	}
	if strings.ContainsAny(pair.AuthorizedKey, "'\"$`\\;&|") {
		t.Fatalf("公钥里不应有需要加引号的字符：%q", pair.AuthorizedKey)
	}
	if strings.Contains(pair.AuthorizedKey, "PRIVATE") {
		t.Fatal("公钥里不能有私钥内容")
	}
}

// 测试连接的两步：先拿指纹核对，再用钥匙登录跑查看命令；钥匙不对、指纹不对、端口没开都给出白话原因。
func TestProbeHost(t *testing.T) {
	pair, _ := GenerateKeyPair("simpleops-agent@test")
	signer, _ := ssh.ParsePrivateKey([]byte(pair.PrivatePEM))
	srv := startTestSSHServer(t, signer.PublicKey(), map[string]string{
		"hostname":                       "simpleops-01\n",
		"cat /proc/uptime /proc/loadavg": "1987200.00 100.00\n0.40 0.30 0.20 1/100 1234\n",
		"id":                             "uid=1001(simpleops_ro) gid=1001(simpleops_ro) groups=1001(simpleops_ro)\n",
	})
	address, port := splitAddr(t, srv.addr)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 第一步：只拿指纹。
	key, err := FetchHostKey(ctx, address, port)
	if err != nil {
		t.Fatalf("拿指纹失败：%v", err)
	}
	if key.Fingerprint != srv.fingerprint || key.Type != "ssh-ed25519" {
		t.Fatalf("指纹或类型不对：%+v，应为 %s", key, srv.fingerprint)
	}

	// 第二步：带着核对过的指纹登录。
	host := &inventory.Host{ID: "simpleops-01", Address: address, SSH: inventory.SSHLogin{
		Port: port, User: "simpleops_ro", AuthMethod: "private_key",
		CredentialRef: writeKey(t, pair.PrivatePEM), HostKeyFingerprint: key.Fingerprint,
	}}
	executor := NewExecutor(10*time.Second, 4096, 1)
	result, err := executor.Probe(ctx, host)
	if err != nil {
		t.Fatalf("测试连接应该成功：%v", err)
	}
	if result.Hostname != "simpleops-01" || int(result.UptimeSeconds/86400) != 23 || result.Load1 != 0.4 || result.Root {
		t.Fatalf("结果不对：%+v", result)
	}
	for _, command := range srv.commands {
		if err := CheckReadOnly(command); err != nil {
			t.Fatalf("测试连接只能跑只读命令，%q 不是：%v", command, err)
		}
	}

	// 钥匙不对：账号还没建好 / 公钥没加。
	other, _ := GenerateKeyPair("someone-else")
	wrongKey := *host
	wrongKey.SSH.CredentialRef = writeKey(t, other.PrivatePEM)
	_, err = executor.Probe(ctx, &wrongKey)
	if err == nil {
		t.Fatal("钥匙不对时应该失败")
	}
	if p := Explain(err, address, port, "simpleops_ro"); p.Stage != "auth" || !strings.Contains(p.Message, "simpleops_ro") {
		t.Fatalf("钥匙不对应该说“登录被拒绝”：%+v", p)
	}

	// 指纹不对：机器被换了或者地址指错了。
	wrongFP := *host
	wrongFP.SSH.HostKeyFingerprint = "SHA256:not-this-one"
	_, err = executor.Probe(ctx, &wrongFP)
	if p := Explain(err, address, port, "simpleops_ro"); err == nil || p.Stage != "host_key" {
		t.Fatalf("指纹不对应该说“指纹不一样”：%v %+v", err, p)
	}

	// 端口没开。
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	_, closedPort := splitAddr(t, ln.Addr().String())
	ln.Close()
	_, err = FetchHostKey(ctx, "127.0.0.1", closedPort)
	if p := Explain(err, "127.0.0.1", closedPort, ""); err == nil || p.Stage != "network" || !strings.Contains(p.Message, "没有 SSH 服务") {
		t.Fatalf("端口没开应该说“端口上没有 SSH 服务”：%v %+v", err, p)
	}

	// 只读规则拦下的命令根本不会发出去，Explain 也说得清楚。
	_, err = executor.Run(ctx, host, "rm -rf /tmp/x")
	if p := Explain(err, address, port, "simpleops_ro"); err == nil || p.Stage != "command" {
		t.Fatalf("写命令应该被只读规则拦下：%v %+v", err, p)
	}
}

// 端口开着但不说 SSH（例如填成了网页端口）：握手不会一直卡住。
func TestFetchHostKeyNotSSH(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
			conn.Close()
		}
	}()
	address, port := splitAddr(t, ln.Addr().String())
	start := time.Now()
	_, err = FetchHostKey(context.Background(), address, port)
	if err == nil {
		t.Fatal("不是 SSH 的端口不应该拿到指纹")
	}
	if time.Since(start) > 12*time.Second {
		t.Fatal("握手不应卡住")
	}
	if p := Explain(err, address, port, ""); p.Stage != "ssh" {
		t.Fatalf("应该说“不是 SSH 服务”或“断开”：%+v", p)
	}
}

// 测试连接要认出能提权的账号：在 wheel、sudo、docker 这类组里就是“能改东西”的账号。
func TestParsePowerGroups(t *testing.T) {
	cases := map[string][]string{
		"uid=1001(simpleops_ro) gid=1001(simpleops_ro) groups=1001(simpleops_ro)":                    nil,
		"uid=1000(ops) gid=1000(ops) groups=1000(ops),10(wheel)":                                     {"wheel"},
		"uid=1000(ops) gid=1000(ops) groups=1000(ops),27(sudo),999(docker) context=unconfined_u:...": {"sudo", "docker"},
		"uid=0(root) gid=0(root) groups=0(root)":                                                     {"root"},
		"uid=1000 gid=1000 groups=1000,10":                                                           nil,
		"uid=1000(ops) gid=1000(ops) groups=":                                                        nil,
		"":                                                                                           nil,
	}
	for identity, want := range cases {
		got := PowerGroups(identity)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("PowerGroups(%q) = %v，应为 %v", identity, got, want)
		}
	}
}

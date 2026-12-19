// Package sshexec 通过 SSH 在登记过的主机上执行只读命令。
//
// 和 prometheus 包一样，它只负责“连上去、执行、拿回结果”，不知道大模型的存在。
// 每次执行前都会先过一遍只读规则（readonly_policy.go），没有绕过规则的执行入口。
package sshexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
	"github.com/zed123-hub/simpleops-agent/internal/textclean"
)

// preferredHostKeyAlgorithms 规定握手时优先使用哪种主机公钥。
// 固定顺序（ED25519 优先）是为了让“登记的指纹”和“实际看到的指纹”始终对应同一把主机公钥，
// 管理员用 ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 就能查到要登记的指纹。
var preferredHostKeyAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
}

// Executor 负责执行只读命令。它本身不保存连接，每次执行都新建、用完即关，
// 这样不会有长期挂着的连接，也不会在多台主机之间串用。
//
// 同一台主机同时执行的命令数有上限（maxPerHost）：大模型经常一次并行发出好几条命令，
// 在内存紧张的小机器上一起跑（例如几条 kubectl describe），会互相拖慢到超时，还会加重机器负担。
// 超出上限的命令排队等待，排队时间不算进单条命令的执行时限。
type Executor struct {
	commandTimeout time.Duration // 单条命令最长执行时间
	maxOutputBytes int           // 输出最多保留多少字节
	maxPerHost     int           // 同一台主机最多同时执行几条命令

	mu    sync.Mutex
	slots map[string]chan struct{} // 主机地址 → 执行名额
}

// NewExecutor 创建执行器。maxPerHost 小于 1 时按 1 处理。
func NewExecutor(commandTimeout time.Duration, maxOutputBytes, maxPerHost int) *Executor {
	return &Executor{
		commandTimeout: commandTimeout,
		maxOutputBytes: maxOutputBytes,
		maxPerHost:     max(maxPerHost, 1),
		slots:          map[string]chan struct{}{},
	}
}

// acquire 占用主机的一个执行名额，返回释放函数。ctx 结束（用户取消）时放弃等待。
func (e *Executor) acquire(ctx context.Context, host *inventory.Host) (func(), error) {
	key := net.JoinHostPort(host.Address, strconv.Itoa(host.SSH.SSHPort()))
	e.mu.Lock()
	slot, ok := e.slots[key]
	if !ok {
		slot = make(chan struct{}, e.maxPerHost)
		e.slots[key] = slot
	}
	e.mu.Unlock()

	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("等待执行名额时被取消: %w", ctx.Err())
	}
}

// Result 是一条命令的执行结果。退出码不为 0 不算“执行失败”，
// 而是命令本身的结果（例如 grep 没找到返回 1），由上层如实展示。
type Result struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Duration  time.Duration
	Truncated bool // 输出是否因过长被截断
}

// Run 在主机上执行一条只读命令。
//
// 返回的错误分两类：
//   - *PolicyError：命令被只读规则拒绝，根本没有发出去；
//   - 其他错误：连接、认证、超时等问题。
func (e *Executor) Run(ctx context.Context, host *inventory.Host, command string) (Result, error) {
	if err := CheckReadOnly(command); err != nil {
		return Result{}, err
	}

	release, err := e.acquire(ctx, host)
	if err != nil {
		return Result{}, err
	}
	defer release()

	// 从连接、登录、建会话、执行到读完输出，整个过程共用一个时限（ssh.command_timeout_seconds）。
	ctx, cancel := context.WithTimeout(ctx, e.commandTimeout)
	defer cancel()
	timedOut := func() error { return fmt.Errorf("命令执行超时或被取消（上限 %s）", e.commandTimeout) }

	client, err := dial(ctx, host)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, timedOut()
		}
		return Result{}, err
	}
	defer client.Close()
	// 到时限或被取消时强制关掉连接：不管卡在建会话、执行命令还是读输出，都会立刻返回，远端命令也随之结束。
	// 以前只盯着“执行命令”这一步，对方接了连接却不回应建会话的请求时，会一直卡住。
	stopWatch := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopWatch()

	session, err := client.NewSession()
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, timedOut()
		}
		return Result{}, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer session.Close()

	stdout := &limitedBuffer{limit: e.maxOutputBytes}
	stderr := &limitedBuffer{limit: e.maxOutputBytes}
	session.Stdout = stdout
	session.Stderr = stderr

	started := time.Now()
	runErr := session.Run(command)
	if runErr != nil && ctx.Err() != nil {
		return Result{}, timedOut()
	}

	// 输出里可能有二进制内容（例如 kubectl logs 一个往 /dev/zero 读写的容器会吐出大量 NUL），
	// 统一换成“[N 个不可打印字节]”，后面的证据、页面和大模型拿到的都是能看的文字。
	result := Result{
		Stdout:    textclean.Printable(stdout.String()),
		Stderr:    textclean.Printable(stderr.String()),
		Duration:  time.Since(started),
		Truncated: stdout.truncated || stderr.truncated,
	}

	var exitErr *ssh.ExitError
	switch {
	case runErr == nil:
		result.ExitCode = 0
	case errors.As(runErr, &exitErr):
		result.ExitCode = exitErr.ExitStatus()
	default:
		return result, fmt.Errorf("执行命令出错: %w", runErr)
	}
	return result, nil
}

// dial 建立 SSH 连接：解析凭据、校验主机指纹、完成登录。
func dial(ctx context.Context, host *inventory.Host) (*ssh.Client, error) {
	auth, err := authMethods(host.SSH)
	if err != nil {
		return nil, err
	}

	config := &ssh.ClientConfig{
		User:              host.SSH.User,
		Auth:              auth,
		HostKeyCallback:   hostKeyCallback(host.SSH),
		HostKeyAlgorithms: preferredHostKeyAlgorithms,
		Timeout:           10 * time.Second,
	}

	address := net.JoinHostPort(host.Address, strconv.Itoa(host.SSH.SSHPort()))
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败（网络不通或端口未开放）: %w", address, err)
	}
	// 握手期间 ctx 结束（命令时限到了、用户点了停止）就关掉连接，握手立刻失败返回。握手完成后由调用方接着盯。
	stopWatch := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopWatch()

	// 握手（含登录）不能无限等：端口开着但不是 SSH、或者对方一直不说话时，到期限就放弃。握手完成后取消期限。
	deadline := time.Now().Add(config.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, address, config)
	if err != nil {
		_ = conn.Close()
		var netErr net.Error
		if ctx.Err() != nil || (errors.As(err, &netErr) && netErr.Timeout()) {
			return nil, fmt.Errorf("SSH 握手超时：%s 没有回应（端口上可能不是 SSH 服务，或者对方卡住了）: %w", address, err)
		}
		return nil, fmt.Errorf("SSH 登录 %s 失败（主机指纹不符或认证失败）: %w", address, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(sshConn, chans, reqs), nil
}

// authMethods 根据登记的认证方式准备登录凭据。凭据只在内存里使用，不落日志。
func authMethods(login inventory.SSHLogin) ([]ssh.AuthMethod, error) {
	secret, err := secretref.Resolve(login.CredentialRef)
	if err != nil {
		return nil, fmt.Errorf("读取 SSH 凭据失败: %w", err)
	}

	switch login.AuthMethod {
	case "private_key":
		signer, err := ssh.ParsePrivateKey([]byte(secret))
		if err != nil {
			return nil, fmt.Errorf("SSH 私钥无法解析（是否带了密码短语？）: %w", err)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	case "password":
		// 有些服务器关闭了 password 方式、只开 keyboard-interactive，两种都提供。
		answer := func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = secret
			}
			return answers, nil
		}
		return []ssh.AuthMethod{ssh.Password(secret), ssh.KeyboardInteractive(answer)}, nil
	default:
		return nil, fmt.Errorf("不支持的认证方式 %q", login.AuthMethod)
	}
}

// hostKeyCallback 校验主机公钥指纹，确认连上的是登记的那台机器。
func hostKeyCallback(login inventory.SSHLogin) ssh.HostKeyCallback {
	if login.InsecureSkipHostKeyCheck {
		return ssh.InsecureIgnoreHostKey() // 仅限开发环境，登记校验时已提示
	}
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		actual := ssh.FingerprintSHA256(key)
		if actual != login.HostKeyFingerprint {
			return fmt.Errorf("主机指纹不符：登记的是 %s，实际是 %s（机器可能被替换或重装）",
				login.HostKeyFingerprint, actual)
		}
		return nil
	}
}

// FetchHostKeyFingerprint 只做 SSH 握手的第一步，拿到主机公钥指纹，不登录。
// 供 simpleops-check 使用：管理员核对后把指纹填进资源登记。
func FetchHostKeyFingerprint(ctx context.Context, address string, port int) (string, error) {
	key, err := FetchHostKey(ctx, address, port)
	return key.Fingerprint, err
}

// HostKey 是主机公钥的指纹（SHA256:...）和类型（ssh-ed25519 等）。
type HostKey struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
}

// FetchHostKey 只做 SSH 握手的第一步，拿到主机公钥，不登录（网页上“测试连接”第一步给人核对的就是它）。
func FetchHostKey(ctx context.Context, address string, port int) (HostKey, error) {
	var got HostKey
	errGotKey := errors.New("已获取主机指纹")

	config := &ssh.ClientConfig{
		User: "simpleops-probe",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got = HostKey{Fingerprint: ssh.FingerprintSHA256(key), Type: key.Type()}
			return errGotKey // 故意中断握手，不进行登录
		},
		HostKeyAlgorithms: preferredHostKeyAlgorithms,
		Timeout:           10 * time.Second,
	}

	target := net.JoinHostPort(address, strconv.Itoa(port))
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return HostKey{}, fmt.Errorf("连接 %s 失败: %w", target, err)
	}
	defer conn.Close()
	// 对方端口开着但不是 SSH（或者一直不说话）时，握手会一直等：给它一个期限，ctx 结束时也立刻关掉。
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	stopWatch := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopWatch()

	_, _, _, err = ssh.NewClientConn(conn, target, config)
	if got.Fingerprint != "" {
		return got, nil
	}
	return HostKey{}, fmt.Errorf("没有拿到主机指纹: %w", err)
}

// limitedBuffer 是有容量上限的缓冲区：超过上限的内容直接丢弃，并记下“已截断”。
// 丢弃而不是报错，是为了不让远端命令因为写不进去而卡住。
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	room := b.limit - b.buf.Len()
	if room <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > room {
		b.buf.Write(p[:room])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) String() string { return b.buf.String() }

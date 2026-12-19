package sshexec

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/crypto/ssh"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 网页上的“测试连接”（首次使用引导第 2 步和资源页的服务器表单共用）。
//
// 分两步：先只拿主机指纹给人核对（FetchHostKey），核对后带着指纹真正登录，
// 用只读账号跑几条最简单的查看命令（同样经过只读规则），确认“连得上、登得进、命令能跑”。

// ProbeResult 是测试连接的结果，页面据此显示“连上了：simpleops-01，已运行 23 天，负载 0.4”。
type ProbeResult struct {
	Hostname      string  `json:"hostname"`
	UptimeSeconds float64 `json:"uptime_seconds"` // 0 表示没读到（不是 Linux），看 UptimeText
	Load1         float64 `json:"load1"`
	UptimeText    string  `json:"uptime_text,omitempty"`
	Identity      string  `json:"identity"` // id 命令的输出，例如 uid=1001(simpleops_ro) gid=1001(simpleops_ro) groups=...
	Root          bool    `json:"root"`     // 登录账号是 root：能用，但应该换成只读账号
	// PowerGroups 是登录账号所在的“管理员组”（wheel、sudo、docker……）：在这些组里就能提权或等同 root，
	// 只读就只剩 SimpleOps 这一侧的规则在挡。页面看到非空就显示红色警告，请换成系统级只读账号。
	PowerGroups []string `json:"power_groups,omitempty"`
}

// powerGroups 是能提权或等同 root 的用户组：
// wheel / sudo / admin 是常见发行版默认能 sudo 的组；docker、lxd 能起特权容器，disk 能直接读写磁盘，都等同 root。
// 只看组、不去执行 sudo：执行失败的 sudo 会在对方服务器上记安全日志、甚至发邮件给管理员，惊动人；
// 而且 sudo 本来就在死命令门里。通过 /etc/sudoers 单独给账号授权的情况这里看不出来，所以文档要求用专门建的只读账号。
var powerGroups = map[string]bool{"root": true, "wheel": true, "sudo": true, "admin": true, "docker": true, "lxd": true, "disk": true}

// PowerGroups 从 id 命令的输出里找出管理员组（测试连接和 simpleops-check -probe 共用），例如
// "uid=1001(ops) gid=1001(ops) groups=1001(ops),10(wheel)" → [wheel]。
func PowerGroups(identity string) []string {
	_, list, ok := strings.Cut(identity, "groups=")
	fields := strings.Fields(list)
	if !ok || len(fields) == 0 {
		return nil
	}
	var found []string
	for _, item := range strings.Split(fields[0], ",") {
		// 每一项是 “数字(组名)”；没有组名时只有数字，跳过。
		open, end := strings.IndexByte(item, '('), strings.LastIndexByte(item, ')')
		if open < 0 || end <= open {
			continue
		}
		if name := item[open+1 : end]; powerGroups[name] {
			found = append(found, name)
		}
	}
	return found
}

// Probe 用登记的账号登录主机，跑 hostname、cat /proc/uptime /proc/loadavg、id 三条只读命令。
func (e *Executor) Probe(ctx context.Context, host *inventory.Host) (ProbeResult, error) {
	var result ProbeResult
	name, err := e.Run(ctx, host, "hostname")
	if err != nil {
		return result, err
	}
	result.Hostname = strings.TrimSpace(name.Stdout)

	if r, err := e.Run(ctx, host, "cat /proc/uptime /proc/loadavg"); err == nil && r.ExitCode == 0 {
		lines := strings.Split(strings.TrimSpace(r.Stdout), "\n")
		if len(lines) >= 2 {
			result.UptimeSeconds = firstNumber(lines[0])
			result.Load1 = firstNumber(lines[1])
		}
	}
	if result.UptimeSeconds == 0 {
		// 不是 Linux（没有 /proc）：退回 uptime 命令的原文。
		if r, err := e.Run(ctx, host, "uptime"); err == nil {
			result.UptimeText = strings.TrimSpace(r.Stdout)
		}
	}
	if r, err := e.Run(ctx, host, "id"); err == nil {
		result.Identity = strings.TrimSpace(r.Stdout)
		result.Root = strings.HasPrefix(result.Identity, "uid=0(")
		result.PowerGroups = PowerGroups(result.Identity)
	}
	return result, nil
}

// firstNumber 取一行里的第一个数，例如 "1987654.12 3456.78" → 1987654.12。
func firstNumber(line string) float64 {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(fields[0], 64)
	return v
}

// Problem 是测试连接失败时给人看的说明：哪一步不通（Stage）、具体原因（Code，页面按它显示当前语言的说明）、
// 白话原因（Message）、怎么办（Hint），原始错误放 Detail 备查。
type Problem struct {
	Stage   string `json:"stage"` // network / ssh / auth / host_key / credential / command
	Code    string `json:"code"`  // dns / refused / unreachable / timeout / credential_missing / key_unparsable / host_key_changed / auth / ssh_closed / not_ssh / policy / unknown
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// Explain 把连接、登录时的错误翻译成白话。address、port、user 用在说明里。
func Explain(err error, address string, port int, user string) Problem {
	target := net.JoinHostPort(address, strconv.Itoa(port))
	p := Problem{Detail: err.Error()}
	text := err.Error()
	var dnsErr *net.DNSError
	var netErr net.Error
	var policyErr *PolicyError
	switch {
	case errors.As(err, &policyErr):
		p.Stage, p.Code, p.Message = "command", "policy", "命令被只读规则拦下了："+policyErr.Reason
	case errors.As(err, &dnsErr):
		p.Stage, p.Code, p.Message = "network", "dns", "找不到主机名 "+address
		p.Hint = "检查地址有没有写错；用 IP 地址也可以。"
	case errors.Is(err, syscall.ECONNREFUSED):
		p.Stage, p.Code, p.Message = "network", "refused", "连得到这台机器，但 "+strconv.Itoa(port)+" 端口没有 SSH 服务"
		p.Hint = "确认 sshd 在运行（systemctl status sshd），端口有没有填对。"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		p.Stage, p.Code, p.Message = "network", "unreachable", "网络不通，到不了 "+address
		p.Hint = "检查地址，以及 Agent 这台服务器和它之间的网络、路由。"
	case strings.Contains(text, "读取 SSH 凭据失败"):
		p.Stage, p.Code, p.Message = "credential", "credential_missing", "钥匙文件读不到了"
		p.Hint = "重新生成一把钥匙，或者重新上传私钥。"
	case strings.Contains(text, "私钥无法解析"):
		p.Stage, p.Code, p.Message = "credential", "key_unparsable", "这把私钥读不了"
		p.Hint = "私钥不能带密码短语；也可以让 Agent 生成一把新的。"
	case strings.Contains(text, "主机指纹不符："): // hostKeyCallback 的原话；dial 外层的“主机指纹不符或认证失败”不算
		p.Stage, p.Code, p.Message = "host_key", "host_key_changed", "主机指纹和刚才核对的不一样"
		p.Hint = "机器可能刚重装过，或者地址指向了别的机器。重新点“测试连接”核对指纹。"
	case strings.Contains(text, "unable to authenticate") || strings.Contains(text, "no supported methods remain"):
		p.Stage, p.Code, p.Message = "auth", "auth", "SSH 登录被拒绝：账号 "+user+" 还没建好，或者公钥还没加进去"
		p.Hint = "在那台机器上用 root 运行页面上的那条命令，然后再测一次。"
	case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded), strings.Contains(text, "超时"):
		p.Stage, p.Code, p.Message = "network", "timeout", "连接 "+target+" 超时"
		p.Hint = "地址不对、机器没开，或者防火墙挡住了这个端口。"
	case strings.Contains(text, "handshake failed") || strings.Contains(text, "EOF") || strings.Contains(text, "connection reset"):
		p.Stage, p.Code, p.Message = "ssh", "ssh_closed", "SSH 服务没让登录就断开了"
		p.Hint = "可能是 sshd 限制了账号或来源地址（AllowUsers、AllowGroups、hosts.deny），或者这个端口上不是 SSH。"
	case strings.Contains(text, "没有拿到主机指纹"):
		p.Stage, p.Code, p.Message = "ssh", "not_ssh", "这个端口上好像不是 SSH 服务"
		p.Hint = "确认端口号；SSH 默认是 22。"
	default:
		p.Stage, p.Code, p.Message = "ssh", "unknown", "连接失败"
	}
	return p
}

// KeyPair 是 Agent 自己生成的一把 SSH 钥匙：私钥只交给凭据保管处（只写不读），页面上只给公钥。
type KeyPair struct {
	PrivatePEM    string // OpenSSH 格式的私钥，只在内存里经过一次，不返回给页面、不写日志
	AuthorizedKey string // 一行公钥，例如 "ssh-ed25519 AAAA... simpleops-agent@simpleops-01"
	Fingerprint   string // 公钥指纹 SHA256:...
}

// GenerateKeyPair 生成一把 ed25519 钥匙。comment 写在公钥末尾，方便在 authorized_keys 里认出是谁的。
func GenerateKeyPair(comment string) (KeyPair, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return KeyPair{}, err
	}
	block, err := ssh.MarshalPrivateKey(private, comment)
	if err != nil {
		return KeyPair{}, err
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		return KeyPair{}, err
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic)))
	if comment != "" {
		line += " " + comment
	}
	return KeyPair{
		PrivatePEM:    string(pem.EncodeToMemory(block)),
		AuthorizedKey: line,
		Fingerprint:   ssh.FingerprintSHA256(sshPublic),
	}, nil
}

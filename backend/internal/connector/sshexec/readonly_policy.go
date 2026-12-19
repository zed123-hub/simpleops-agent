package sshexec

import (
	"fmt"
	"path"
	"strings"
)

// 本文件是“只读命令规则”：在命令发往服务器之前，先在 SimpleOps 这一侧检查一遍。
//
// 安全分两道防线：
//
//	第一道（最重要）：目标服务器上的专用只读账号（例如 simpleops_ro）。
//	    它没有 sudo、不能写业务目录，就算命令被绕过也改不了东西。
//	    这道防线由项目管理者创建账号时配置（参考 docs/examples/create-readonly-ssh-user.sh），Agent 不会自己建账号。
//	第二道：本文件的命令白名单。只放行查看类命令，拒绝一切重定向、命令拼接和变量展开。
//	    它挡住大模型“手滑”写出的危险命令，并给出能看懂的拒绝原因。
//
// 规则采用“白名单”：不在名单里的命令一律拒绝。要放行新命令，在 commandRules 里加一行。

// maxCommandLength 是命令的最大长度，过长的命令通常不是正常的查看操作。
const maxCommandLength = 1000

// commandRule 描述一个命令在什么情况下可以执行。字段都为空表示“直接放行”。
type commandRule struct {
	// subcommands 非空时，第一个非选项参数必须在其中，例如 systemctl 只允许 status、show 等。
	subcommands []string
	// allowNoSubcommand 为 true 时，不带子命令也可以（例如单独执行 timedatectl）。
	allowNoSubcommand bool
	// deniedFlags 是禁止出现的选项，例如 tail 的 -f（会一直挂着不退出）。
	deniedFlags []string
	// deniedArgs 是禁止出现的参数（整词匹配），例如 ip 的 add / del。
	deniedArgs []string
	// requiredFlag 非空时必须带上这个选项，例如 top 必须带 -b（批处理模式）。
	requiredFlag string
	// maxPositional 大于 0 时，限制非选项参数的个数。
	maxPositional int
	// valueFlags 是“后面跟一个值”的选项，例如 kubectl 的 -n demo-shop。
	// 判断子命令时会跳过这些值，所以 kubectl -n demo-shop get pods 里的子命令是 get，而不是 demo-shop。
	// 写法和 kubectl 自己的解析一致：-n demo-shop、-n=demo-shop、--namespace demo-shop、-ndemo-shop 都认得。
	valueFlags []string
	// check 是少数命令需要的特殊检查，返回非 nil 表示拒绝。
	check func(args []string) error
}

// commandRules 是允许执行的命令清单。
var commandRules = map[string]commandRule{
	// —— 系统概况 ——
	"uptime": {}, "uname": {}, "whoami": {}, "id": {}, "nproc": {}, "arch": {},
	"lscpu": {}, "lsblk": {}, "lsmem": {}, "free": {}, "vmstat": {}, "iostat": {}, "mpstat": {},
	"sar": {deniedFlags: []string{"-o"}}, // -o 文件：把采样结果写进文件
	"w":   {}, "who": {}, "last": {},
	"hostname":    {maxPositional: -1, deniedFlags: []string{"-F", "--file", "-b", "--boot"}}, // 带参数或 -F 文件会改主机名，所以只允许查看类选项（-1 表示不允许任何参数）
	"date":        {deniedFlags: []string{"-s", "--set"}, valueFlags: dateValueFlags, check: checkDateShowOnly},
	"hostnamectl": {subcommands: []string{"status"}, allowNoSubcommand: true, deniedFlags: otherMachineFlags},
	"timedatectl": {subcommands: []string{"status", "show"}, allowNoSubcommand: true, deniedFlags: otherMachineFlags,
		valueFlags: []string{"-p", "--property"}},

	// —— 磁盘与文件（只看不改） ——
	"df": {}, "du": {}, "ls": {}, "stat": {}, "cat": {}, "head": {}, "wc": {},
	"file": {deniedFlags: []string{"-C", "--compile"}}, // -C 会在当前目录写 magic.mgc
	"grep": {}, "egrep": {}, "zgrep": {}, "zcat": {}, "cut": {}, "tr": {}, "column": {},
	"tail": {deniedFlags: []string{"-f", "-F", "--follow"}},
	"sort": {deniedFlags: []string{"-o", "--output", "--compress-program"}}, // --compress-program 会执行指定的程序
	"uniq": {maxPositional: 1},                                              // uniq 的第二个参数是输出文件，会写文件
	"find": {deniedFlags: []string{"-exec", "-execdir", "-ok", "-okdir", "-delete",
		"-fprint", "-fprint0", "-fprintf", "-fls"}},

	// —— 进程与网络 ——
	"ps": {}, "pgrep": {}, "netstat": {}, "lsof": {},
	"pidstat": {deniedFlags: []string{"-e"}},                           // -e 程序：启动并监控一个程序
	"ss":      {deniedFlags: []string{"-K", "--kill", "-D", "--diag"}}, // -K 关掉连接，-D 把原始数据写进文件
	"top":     {requiredFlag: "-b"},                                    // 不带 -b 会进入交互界面，永远不退出
	"ip": {
		subcommands: []string{"addr", "address", "a", "link", "l", "route", "r", "neigh", "n", "rule"},
		deniedArgs:  []string{"add", "del", "delete", "set", "flush", "change", "replace", "append"},
		check:       checkIPNoBatch,
	},

	// —— 服务与日志 ——
	"systemctl": {subcommands: []string{"status", "is-active", "is-enabled", "is-failed",
		"list-units", "list-unit-files", "list-timers", "show", "cat"},
		deniedFlags: append([]string{"--root", "--image"}, otherMachineFlags...),
		valueFlags:  []string{"-t", "--type", "-p", "--property", "-P", "-n", "--lines", "-o", "--output", "--state"}},
	"journalctl": {deniedFlags: []string{"-f", "--follow", "--rotate", "--flush", "--sync", "--cursor-file",
		"--vacuum-size", "--vacuum-time", "--vacuum-files", "--relinquish-var",
		"--smart-relinquish-var", "--setup-keys", "--update-catalog"}},
	"dmesg": {deniedFlags: []string{"-c", "-C", "--clear", "--read-clear", "-n", "--console-level",
		"-D", "--console-off", "-E", "--console-on", "-w", "--follow"}},

	// —— 软件包（只查询） ——
	"rpm":        {check: checkRPMQueryOnly},
	"dpkg":       {check: checkDpkgQueryOnly},
	"dpkg-query": {},

	// —— Kubernetes（只读子命令；Secret 一律不看） ——
	// 只读账号的 RBAC 权限本来就看不到 Secret，这里再挡一次，并禁止换身份、换集群、换凭据的选项。
	// -n demo-shop 这类选项写在子命令前后都可以（kubectl -n demo-shop describe pod x 是很常见的写法）。
	"kubectl": {
		subcommands: []string{"get", "describe", "logs", "top", "version", "cluster-info",
			"api-resources", "events", "explain"},
		valueFlags: []string{"-n", "--namespace", "-l", "--selector", "-o", "--output", "-c", "--container",
			"-L", "--label-columns", "--field-selector", "--sort-by", "--tail", "--since", "--since-time",
			"--request-timeout", "--chunk-size", "--limit-bytes", "--max-log-requests", "--template"},
		deniedFlags: []string{"-w", "--watch", "-f", "--follow",
			"--raw", "--kubeconfig", "--context", "--cluster", "--user", "--server",
			"--token", "--as", "--as-group", "--as-uid", "--username", "--password",
			"--client-key", "--client-certificate", "--insecure-skip-tls-verify"},
		check: checkKubectlNoSecrets,
	},
}

// otherMachineFlags 是 systemd 系列命令“换一台机器执行”的选项：-H 用户@主机 会从被查的服务器再连到别的机器，
// -M 进本机的容器。Agent 只查登记过的这一台，要查别的机器就把它登记进来。
var otherMachineFlags = []string{"-H", "--host", "-M", "--machine"}

// dateValueFlags 是 date 后面跟一个值的选项（要显示的时间、参照的文件），它们的值不算“要设置的时间”。
var dateValueFlags = []string{"-d", "--date", "-f", "--file", "-r", "--reference"}

// sensitivePaths 是不允许出现在命令里的敏感路径片段。
// 正常情况下只读账号本来就读不到这些文件，这里再挡一次，并给出明确提示。
var sensitivePaths = []string{
	"/etc/shadow", "/etc/gshadow", "/etc/sudoers", "id_rsa", "id_ed25519", "id_ecdsa",
	"/etc/simpleops", "/var/lib/simpleops-agent", // SimpleOps 自己的凭据和数据（单机部署时和业务在同一台机器）
	"/etc/rancher", "k3s.yaml", // k3s 的管理员 kubeconfig
}

// sensitiveDirs 是不允许出现在路径里的目录名（按路径的一段整体匹配）。
// 例如 .kube 能挡住 ~/.kube/config 和 .kube/config，但不会误伤 app.kubernetes.io 这样的标签。
var sensitiveDirs = []string{".ssh", ".kube"}

// PolicyError 表示命令被只读规则拒绝。上层据此把证据状态记为“已拒绝执行”。
type PolicyError struct {
	Reason string
}

func (e *PolicyError) Error() string { return "命令被只读规则拒绝：" + e.Reason }

// denied 是创建 PolicyError 的简写。
func denied(format string, args ...any) error {
	return &PolicyError{Reason: fmt.Sprintf(format, args...)}
}

// CheckReadOnly 检查一条命令能否执行。可以执行时返回 nil。
//
// 支持用管道 | 把多个查看命令连起来，例如：
//
//	journalctl -u nginx --since "1 hour ago" | grep -i error | tail -n 50
//
// 每一段都必须是白名单里的命令。
func CheckReadOnly(command string) error {
	command = strings.TrimSpace(command)
	if command == "" {
		return denied("命令为空")
	}
	if len(command) > maxCommandLength {
		return denied("命令过长（超过 %d 个字符）", maxCommandLength)
	}
	// 先过死命令门（deadly.go）：危险命令不管白名单怎么写都拒绝。
	if err := checkDeadly(command); err != nil {
		return err
	}

	segments, err := splitPipeline(command)
	if err != nil {
		return err
	}
	for _, words := range segments {
		if err := checkSegment(words); err != nil {
			return err
		}
	}
	return nil
}

// checkSegment 检查管道中的一段命令。
func checkSegment(words []word) error {
	args := make([]string, len(words))
	for i, w := range words {
		args[i] = w.text
	}
	name := args[0]
	rule, ok := commandRules[name]
	if !ok || strings.Contains(name, "/") || words[0].hasGlob() {
		return denied("命令 %q 不在只读白名单里（只能用查看类命令，且不能带路径）", name)
	}

	for _, w := range words[1:] {
		if err := checkShellExpansion(w); err != nil {
			return err
		}
		if w.hasGlob() && !globListsOnly[name] {
			if err := checkGlob(w); err != nil {
				return err
			}
		}
	}
	for _, arg := range args[1:] {
		// 原样和规范化以后各比一次：/etc/./shadow、/etc//shadow、/etc/x/../shadow 读的都是 /etc/shadow。
		normalized := normalizePath(arg)
		for _, sensitive := range sensitivePaths {
			if strings.Contains(arg, sensitive) || strings.Contains(normalized, sensitive) {
				return denied("不能访问敏感路径 %q", sensitive)
			}
		}
		for _, segment := range strings.Split(arg, "/") {
			if contains(sensitiveDirs, segment) {
				return denied("不能访问敏感目录 %q（里面是登录凭据）", segment)
			}
		}
		for _, word := range rule.deniedArgs {
			if arg == word {
				return denied("%s 不允许使用参数 %q（可能修改系统或泄露机密）", name, word)
			}
		}
	}
	for _, flag := range rule.deniedFlags {
		if hasFlag(args[1:], flag, rule.valueFlags) {
			return denied("%s 不允许使用选项 %s", name, flag)
		}
	}
	if rule.requiredFlag != "" && !hasFlag(args[1:], rule.requiredFlag, rule.valueFlags) {
		return denied("%s 必须带上 %s 选项", name, rule.requiredFlag)
	}

	positional := positionalArgs(args[1:], rule.valueFlags)
	if len(rule.subcommands) > 0 {
		if len(positional) == 0 {
			if !rule.allowNoSubcommand {
				return denied("%s 需要子命令，可用：%s", name, strings.Join(rule.subcommands, " / "))
			}
		} else if !contains(rule.subcommands, positional[0]) {
			return denied("%s 只允许这些子命令：%s",
				name, strings.Join(rule.subcommands, " / "))
		}
	}
	if rule.maxPositional < 0 && len(positional) > 0 {
		return denied("%s 只允许带选项，不允许带参数", name)
	}
	if rule.maxPositional > 0 && len(positional) > rule.maxPositional {
		return denied("%s 最多带 %d 个参数", name, rule.maxPositional)
	}
	if rule.check != nil {
		return rule.check(args[1:])
	}
	return nil
}

// —— shell 展开：通配符、花括号、~ ——
//
// 引号外的 * ? [ ] 会被 shell 换成匹配到的文件名，{a,b} 会被拆成几个参数，开头的 ~ 会换成主目录。
// 这些都发生在我们检查之后，所以“看到的参数”和“实际执行的参数”可能不一样：
// cat /etc/sh*dow 字面上不含 /etc/shadow，执行时却会读它。规则：
//   - 花括号展开（{a,b}、{1..3}）和 ~ 展开一律不允许，需要时把它放进单引号；
//     不构成展开的花括号可以用，例如 kubectl 的 jsonpath={.items[*].metadata.name}；
//   - 只列名字、大小的命令（ls、du、stat、file、wc、find、df）可以随便用通配符，它们不输出文件内容；
//     kubectl 的参数不是本机文件，也不检查；
//   - 其它命令（cat、grep、tail 等会输出内容的）通配符只能写在路径的最后一段，
//     而且这一段不能匹配到敏感文件名（见 sensitiveNames），例如 /var/log/*.log 可以，/etc/sh*dow、/root/.ss*/* 不行。

// globListsOnly 是通配符随便用的命令：只输出文件名、大小、行数，不输出内容（kubectl 的参数不是本机文件）。
var globListsOnly = map[string]bool{"ls": true, "du": true, "df": true, "stat": true, "file": true, "wc": true, "find": true, "kubectl": true}

// sensitiveName 是通配符不能匹配到的文件名：dir 为空表示在哪个目录都算。
type sensitiveName struct{ dir, name string }

// sensitiveNames 和上面的 sensitivePaths、sensitiveDirs 对应：字面写出来会被拒绝的，用通配符也不能匹配到。
var sensitiveNames = []sensitiveName{
	{"/etc", "shadow"}, {"/etc", "shadow-"}, {"/etc", "gshadow"}, {"/etc", "gshadow-"},
	{"/etc", "sudoers"}, {"/etc", "sudoers.d"}, {"/etc", "simpleops"}, {"/etc", "simpleops-agent"}, {"/etc", "rancher"},
	{"/var/lib", "simpleops-agent"}, {"/etc/rancher", "k3s"}, {"/etc/rancher/k3s", "k3s.yaml"},
	{"", "id_rsa"}, {"", "id_ed25519"}, {"", "id_ecdsa"}, {"", "id_dsa"}, {"", "k3s.yaml"},
	{"", ".ssh"}, {"", ".kube"},
}

// word 是拆好的一个参数。unquoted[i] 表示 text 的第 i 个字节是不是写在引号外（shell 只展开引号外的字符）。
type word struct {
	text     string
	unquoted []bool
}

// isMeta 判断第 i 个字节是不是引号外的某个字符。
func (w word) isMeta(i int, chars string) bool {
	return w.unquoted[i] && strings.IndexByte(chars, w.text[i]) >= 0
}

// hasGlob 判断参数里有没有引号外的通配符。
func (w word) hasGlob() bool {
	for i := range w.text {
		if w.isMeta(i, "*?[") {
			return true
		}
	}
	return false
}

// checkShellExpansion 拒绝花括号展开和 ~ 展开。
func checkShellExpansion(w word) error {
	depth := 0
	for i := 0; i < len(w.text); i++ {
		switch {
		case w.isMeta(i, "~") && (i == 0 || w.isMeta(i-1, "=:")):
			return denied("不能用 ~（会换成主目录），请写完整路径，或者放进单引号")
		case w.isMeta(i, "{"):
			depth++
		case w.isMeta(i, "}") && depth > 0:
			depth--
		case depth > 0 && (w.isMeta(i, ",") || (w.isMeta(i, ".") && i+1 < len(w.text) && w.isMeta(i+1, "."))):
			return denied("不能用花括号展开（%s 会被拆成几个参数），需要时放进单引号", w.text)
		}
	}
	return nil
}

// checkGlob 检查会输出内容的命令里的通配符：只能在路径最后一段，且不能匹配到敏感文件名。
func checkGlob(w word) error {
	slash := strings.LastIndexByte(w.text, '/')
	for i := 0; i < slash; i++ {
		if w.isMeta(i, "*?[") {
			return denied("通配符只能写在路径的最后一段（%s），请把目录写完整", w.text)
		}
	}
	dir := ""
	if slash >= 0 {
		dir = path.Clean("/" + w.text[:slash])
		if !strings.HasPrefix(w.text, "/") {
			dir = "" // 相对路径不知道实际在哪个目录，按“哪个目录都算”检查
		}
	}
	// 最后一段换成 path.Match 的写法：引号里的 * ? [ ] \ 是普通字符，要转义。
	var pattern strings.Builder
	for i := slash + 1; i < len(w.text); i++ {
		if !w.unquoted[i] && strings.IndexByte("*?[]\\", w.text[i]) >= 0 {
			pattern.WriteByte('\\')
		}
		pattern.WriteByte(w.text[i])
	}
	for _, s := range sensitiveNames {
		if s.dir != "" && dir != "" && s.dir != dir {
			continue
		}
		if globMatches(pattern.String(), s.name) {
			return denied("通配符 %s 可能匹配到敏感文件 %s，请写得更具体（例如 *.log）", w.text, s.name)
		}
	}
	return nil
}

// globMatches 按 shell 的规则判断通配符能不能匹配到这个名字：以 . 开头的名字只有通配符也以 . 开头才匹配。
// 通配符写错（例如 [ 没闭合）时 shell 会原样当文字，这里按“可能匹配”处理，宁可拒绝。
func globMatches(pattern, name string) bool {
	if strings.HasPrefix(name, ".") && !strings.HasPrefix(pattern, ".") {
		return false
	}
	ok, err := path.Match(pattern, name)
	return ok || err != nil
}

// hasFlag 判断参数里是否出现某个选项。三种写法分别处理：
//
//	长选项  --follow      ：完全相同，或写成 --follow=xxx
//	短选项  -f            ：出现在任意短选项组合里也算，例如 -fn 100 里包含 -f
//	单横线长选项 -exec    ：find 的写法，要求完全相同
//
// valueFlags 里的选项后面跟的是值，不是选项：-n -f 里的 -f 是命名空间的名字；
// 短选项组合遇到带值的选项就停，例如 -owide 是 -o wide，不包含 -w。
func hasFlag(args []string, flag string, valueFlags []string) bool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case strings.HasPrefix(flag, "--"):
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				return true
			}
		case len(flag) == 2:
			if isShortFlagGroup(arg) && shortGroupContains(arg, flag[1], valueFlags) {
				return true
			}
		default:
			if arg == flag {
				return true
			}
		}
		// 跳过这个选项的值。值以 - 开头时不跳过，宁可把它当选项再检查一遍，也不放过可疑写法。
		if contains(valueFlags, arg) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			i++
		}
	}
	return false
}

// shortGroupContains 判断短选项组合（例如 -fn、-owide）里是否包含某个短选项。
// 遇到带值的短选项（例如 -o）就停：后面的字母是它的值，不是别的选项。
func shortGroupContains(arg string, letter byte, valueFlags []string) bool {
	for j := 1; j < len(arg); j++ {
		if arg[j] == '=' {
			return false
		}
		if arg[j] == letter {
			return true
		}
		if contains(valueFlags, "-"+string(arg[j])) {
			return false
		}
	}
	return false
}

// isShortFlagGroup 判断参数是不是短选项（组合），例如 -f、-fn。
func isShortFlagGroup(arg string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-'
}

// positionalArgs 返回不以 - 开头的参数（子命令、文件名等）。
// valueFlags 里的选项如果和值分开写（-n demo-shop），它后面那个参数是值，不算位置参数。
func positionalArgs(args []string, valueFlags []string) []string {
	var result []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			if contains(valueFlags, arg) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++ // 跳过这个选项的值
			}
			continue
		}
		result = append(result, arg)
	}
	return result
}

// normalizePath 把参数里的路径写法规范化：去掉 /./ 和多余的 /，把 x/../ 消掉。不含 / 的参数原样返回。
// --file=/etc/./shadow 这种“选项=路径”的写法也适用（规范化只动 / 之间的部分）。
func normalizePath(arg string) string {
	if !strings.Contains(arg, "/") {
		return arg
	}
	return path.Clean(arg)
}

// checkDateShowOnly 只允许 date 查看时间：不带选项的参数只能是 +格式（例如 +%F）。
// date 010203042026 这种写法是在设置系统时间。
func checkDateShowOnly(args []string) error {
	for _, arg := range positionalArgs(args, dateValueFlags) {
		if !strings.HasPrefix(arg, "+") {
			return denied("date 只能查看时间，参数只能是 +格式（例如 +%%F）；%q 会被当成要设置的时间", arg)
		}
	}
	return nil
}

// checkRPMQueryOnly 只允许 rpm 的查询用法，例如 rpm -qa、rpm -qi nginx。
// 查询也能执行程序：--pipe 把输出交给一个命令，--eval / --define 里的 %(命令) 宏会被执行，
// --macros / --rcfile / --load 会载入可能带这种宏的文件，所以都不允许。
func checkRPMQueryOnly(args []string) error {
	if len(args) == 0 || !(strings.HasPrefix(args[0], "-q") || args[0] == "--query") {
		return denied("rpm 只允许查询（第一个参数必须是 -q 开头，例如 rpm -qa）")
	}
	for _, arg := range args {
		switch arg {
		case "-e", "-i", "-U", "-F", "--erase", "--install", "--upgrade", "--freshen", "--import",
			"--rebuilddb", "--initdb", "--setperms", "--setugids", "--restore":
			return denied("rpm 不允许使用 %s", arg)
		}
		if strings.Contains(arg, "%(") || strings.Contains(strings.ToLower(arg), "%{lua") {
			return denied("rpm 的参数里不能有 %%( 或 %%{lua 宏（会执行命令）")
		}
	}
	for _, flag := range []string{"--pipe", "--eval", "--define", "--undefine", "--predefine", "--macros", "--rcfile", "--load", "-E", "-D"} {
		if hasFlag(args, flag, nil) {
			return denied("rpm 不允许使用 %s（可能执行命令或载入宏文件）", flag)
		}
	}
	return nil
}

// checkIPNoBatch 拒绝 ip -batch 文件（从文件里读命令执行，里面可以有 link set、route add 等写操作）。
// ip 认选项的缩写：-b、-ba、-batch、--batch 都是 -batch；-br 是 -brief（只显示简表），要放行。
func checkIPNoBatch(args []string) error {
	for _, arg := range args {
		opt := arg
		if strings.HasPrefix(opt, "--") {
			opt = opt[1:]
		}
		if len(opt) >= 2 && strings.HasPrefix("-batch", opt) {
			return denied("ip 不允许使用 -batch（会从文件里读命令执行）")
		}
	}
	return nil
}

// checkKubectlNoSecrets 拒绝任何提到 Secret 的 kubectl 参数，
// 包括 secret、secrets、secret/名字、secrets.v1 等写法（不区分大小写）。
func checkKubectlNoSecrets(args []string) error {
	for _, arg := range args {
		if strings.Contains(strings.ToLower(arg), "secret") {
			return denied("kubectl 不允许查看 Secret（参数 %q）", arg)
		}
	}
	return nil
}

// checkDpkgQueryOnly 只允许 dpkg 的查询用法，例如 dpkg -l、dpkg -s nginx。
func checkDpkgQueryOnly(args []string) error {
	allowed := []string{"-l", "-s", "-L", "-S", "-p", "--list", "--status", "--listfiles", "--search", "--print-avail"}
	if len(args) == 0 || !contains(allowed, args[0]) {
		return denied("dpkg 只允许查询（第一个参数必须是 %s 之一）", strings.Join(allowed, " "))
	}
	return nil
}

// contains 判断字符串是否在列表中。
func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// splitPipeline 把命令按管道符拆成若干段，每段再拆成参数，同时拒绝危险的 shell 写法。
//
// 规则（为了让“我们看到的”和“shell 实际执行的”完全一致，故意写得很严格）：
//   - 单引号里的内容原样保留，shell 对单引号内不做任何解释，所以里面什么字符都可以；
//   - 双引号里不允许 $ ` \（它们在 shell 里会触发变量展开、命令替换或转义）；
//   - 引号外不允许 ; & > < ` $ ( ) \ 以及换行，也就是禁止命令拼接、重定向、后台执行、
//     变量展开和命令替换；
//   - 引号外的 | 是管道分隔符，不允许出现 || 或空段；
//   - 每个参数记下哪些字符写在引号外，通配符、花括号、~ 的检查要用（见 checkShellExpansion、checkGlob）。
func splitPipeline(command string) ([][]word, error) {
	var (
		segments [][]word
		args     []word
		current  strings.Builder
		unquoted []bool
		inArg    bool // 当前是否正在拼一个参数（用来区分空字符串参数 '' 和没有参数）
		quote    rune // 当前所在的引号：0 表示不在引号里
	)
	write := func(ch rune, outside bool) {
		n, _ := current.WriteRune(ch)
		for i := 0; i < n; i++ {
			unquoted = append(unquoted, outside)
		}
	}
	finishArg := func() {
		if inArg {
			args = append(args, word{text: current.String(), unquoted: unquoted})
			current.Reset()
			unquoted = nil
			inArg = false
		}
	}
	finishSegment := func() error {
		finishArg()
		if len(args) == 0 {
			return denied("管道符 | 两边必须都有命令")
		}
		segments = append(segments, args)
		args = nil
		return nil
	}

	for _, ch := range command {
		if ch == '\n' || ch == '\r' {
			return nil, denied("命令里不能换行，一次只能执行一条命令")
		}
		switch quote {
		case '\'':
			if ch == '\'' {
				quote = 0
			} else {
				write(ch, false)
			}
			continue
		case '"':
			switch ch {
			case '"':
				quote = 0
			case '$', '`', '\\':
				return nil, denied("双引号里不能使用 %q（会被 shell 展开），需要时请改用单引号", ch)
			default:
				write(ch, false)
			}
			continue
		}

		// 以下是引号外的字符。
		switch ch {
		case '\'', '"':
			quote = ch
			inArg = true
		case ' ', '\t':
			finishArg()
		case '|':
			if err := finishSegment(); err != nil {
				return nil, err
			}
		case ';', '&', '>', '<', '`', '$', '(', ')', '\\':
			return nil, denied("不能使用 %q：只读模式禁止命令拼接、重定向、后台执行和变量展开", ch)
		default:
			write(ch, true)
			inArg = true
		}
	}
	if quote != 0 {
		return nil, denied("引号没有闭合")
	}
	if err := finishSegment(); err != nil {
		return nil, err
	}
	return segments, nil
}

package sshexec

import (
	"path"
	"strings"
)

// 本文件是“死命令门”：删除、格式化、关机、提权、改权限、写文件这类命令，在 SimpleOps 这一侧永远拒绝，不看白名单。
//
// 只读的防线一共三道（docs/design/04）：
//
//	第一道（最重要）：目标服务器上给 SimpleOps 的系统级只读账号——没有 sudo、不能写业务目录、不是 root。
//	    就算命令被绕过，这个账号也改不了东西。测试连接时会检查账号是不是 root、在不在 sudo 组（probe.go）。
//	第二道：本文件的死命令门。和白名单分开写、先于白名单检查：哪天有人往白名单里加命令加错了，
//	    或者白名单的解析有漏洞，这些命令也照样过不去。
//	第三道：命令白名单（readonly_policy.go），只放行查看类命令。
//
// 死命令门故意写得简单、宁可误拦：自己拆一遍命令（不复用白名单的解析），找出每一段真正要执行的命令名，
// 和危险命令名单比对；常见的“借壳”写法（xargs rm、env rm、timeout 5 rm、find -exec）也会往后看。
// 被拦下时原因写清楚，模型看到后会换一种查法。

// deadlyCommands 是永远不执行的命令：删除和格式化、关机重启、杀进程、改权限和属主、写文件、
// 提权和换身份、改账号、定时任务（留后门）、防火墙和内核设置、shell 和解释器（能执行任意代码）。
var deadlyCommands = map[string]string{
	"rm": "删除文件", "rmdir": "删除目录", "unlink": "删除文件", "shred": "粉碎文件", "wipefs": "抹掉磁盘签名",
	"mkfs": "格式化磁盘", "mke2fs": "格式化磁盘", "mkswap": "格式化交换分区",
	"fdisk": "改分区表", "sfdisk": "改分区表", "gdisk": "改分区表", "parted": "改分区表", "dd": "直接读写磁盘",
	"truncate": "截断文件", "tee": "写文件", "mv": "移动文件", "cp": "复制文件", "ln": "建链接", "install": "写文件",
	"shutdown": "关机", "reboot": "重启", "halt": "关机", "poweroff": "关机", "init": "切换运行级别", "telinit": "切换运行级别",
	"kill": "杀进程", "killall": "杀进程", "pkill": "杀进程",
	"chmod": "改权限", "chown": "改属主", "chgrp": "改属组", "chattr": "改文件属性", "setfacl": "改访问控制",
	"sudo": "提权", "su": "换身份", "doas": "提权", "pkexec": "提权", "runuser": "换身份",
	"passwd": "改密码", "chpasswd": "改密码", "useradd": "加账号", "userdel": "删账号", "usermod": "改账号",
	"groupadd": "加用户组", "groupdel": "删用户组", "gpasswd": "改用户组", "visudo": "改 sudo 规则",
	"crontab": "改定时任务", "at": "排定时任务", "batch": "排定时任务",
	"iptables": "改防火墙", "ip6tables": "改防火墙", "nft": "改防火墙", "firewall-cmd": "改防火墙", "ufw": "改防火墙",
	"mount": "挂载", "umount": "卸载", "swapon": "开交换分区", "swapoff": "关交换分区",
	"sysctl": "改内核参数", "modprobe": "加载内核模块", "insmod": "加载内核模块", "rmmod": "卸载内核模块",
	"sh": "执行 shell", "bash": "执行 shell", "zsh": "执行 shell", "dash": "执行 shell", "ksh": "执行 shell",
	"csh": "执行 shell", "tcsh": "执行 shell", "fish": "执行 shell", "busybox": "执行任意命令",
	"eval": "执行任意命令", "exec": "执行任意命令", "source": "执行脚本", ".": "执行脚本",
	"python": "执行脚本", "python3": "执行脚本", "perl": "执行脚本", "ruby": "执行脚本", "node": "执行脚本",
	"php": "执行脚本", "lua": "执行脚本",
}

// deadlyPrefixes 是按前缀认的危险命令（mkfs.ext4、mkfs.xfs……）。
var deadlyPrefixes = map[string]string{"mkfs.": "格式化磁盘"}

// launchers 是“把后面的词当命令执行”的壳：它们后面出现的危险命令名也算。
var launchers = map[string]bool{
	"xargs": true, "env": true, "nice": true, "nohup": true, "timeout": true, "watch": true, "time": true,
	"command": true, "stdbuf": true, "ionice": true, "chroot": true, "nsenter": true, "setsid": true,
	"strace": true, "ltrace": true, "flock": true, "unbuffer": true,
}

// deadlyVerbs 是一些管理工具的“改东西”的子命令：这些工具本身能用来查看，但带上这些子命令就是在改环境。
var deadlyVerbs = map[string][]string{
	"kubectl": {"delete", "apply", "create", "replace", "edit", "patch", "scale", "autoscale", "rollout",
		"set", "label", "annotate", "taint", "drain", "cordon", "uncordon", "exec", "cp", "attach", "run",
		"expose", "debug", "port-forward", "proxy"},
	"systemctl": {"start", "stop", "restart", "reload", "try-restart", "reload-or-restart", "kill", "enable", "disable",
		"reenable", "mask", "unmask", "isolate", "set-default", "set-property", "edit", "daemon-reload",
		"reset-failed", "poweroff", "reboot", "halt", "suspend", "hibernate", "kexec", "rescue", "emergency"},
	"service": {"start", "stop", "restart", "reload", "force-reload", "try-restart"},
	"docker": {"rm", "rmi", "kill", "stop", "restart", "start", "exec", "run", "create", "pause", "unpause",
		"update", "prune", "cp", "commit", "push", "load", "import", "connect", "disconnect"},
	"helm": {"install", "upgrade", "uninstall", "delete", "rollback"},
}

// 这些和 docker 是同一类工具，规则一样。
func init() {
	for _, name := range []string{"podman", "nerdctl", "crictl"} {
		deadlyVerbs[name] = deadlyVerbs["docker"]
	}
	deadlyVerbs["oc"] = deadlyVerbs["kubectl"]
}

// findActions 是 find 里会执行别的命令、或者删除文件的动作。
var findActions = map[string]bool{"-exec": true, "-execdir": true, "-ok": true, "-okdir": true, "-delete": true}

// checkDeadly 检查命令里有没有死命令。有就返回 *PolicyError。
func checkDeadly(command string) error {
	segments, err := deadlySegments(command)
	if err != nil {
		return err
	}
	for _, words := range segments {
		if err := checkDeadlySegment(words); err != nil {
			return err
		}
	}
	return nil
}

// checkDeadlySegment 检查一段命令（管道、分号、&& 隔开的一段）。
func checkDeadlySegment(words []string) error {
	// 跳过开头的 FOO=bar（给命令设环境变量），剩下的第一个词才是要执行的命令。
	for len(words) > 0 && isAssignment(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return nil
	}
	name := commandName(words[0])
	if why := deadlyReason(name); why != "" {
		return deadlyError(name, why)
	}
	switch {
	case launchers[name]:
		// xargs rm、env rm、timeout 5 rm……：后面任何一个词是危险命令都拒绝（宁可误拦，
		// 例如 xargs grep kill 也会被拦）。“.” 是 shell 内置命令，这些壳执行不了它，作为参数时多半是路径，跳过。
		for _, w := range words[1:] {
			if n := commandName(w); n != "." && deadlyReason(n) != "" {
				return deadlyError(n, deadlyReason(n))
			}
		}
	case name == "find":
		for _, w := range words[1:] {
			if findActions[w] {
				return denied("find 的 %s 会执行别的命令或删除文件，SimpleOps 永远不会执行", w)
			}
		}
	}
	if verbs, ok := deadlyVerbs[name]; ok {
		for _, w := range words[1:] {
			for _, v := range verbs {
				if w == v {
					return denied("%s %s 会改动环境，SimpleOps 永远不会执行（不看白名单）", name, v)
				}
			}
		}
	}
	return nil
}

// deadlyReason 返回命令名为什么危险，不危险时返回空。
func deadlyReason(name string) string {
	if why, ok := deadlyCommands[name]; ok {
		return why
	}
	for prefix, why := range deadlyPrefixes {
		if strings.HasPrefix(name, prefix) {
			return why
		}
	}
	return ""
}

func deadlyError(name, why string) error {
	return denied("%s 是危险命令（%s），SimpleOps 永远不会执行它（不看白名单）", name, why)
}

// commandName 取命令名：去掉路径（/usr/bin/rm → rm）和开头的反斜杠（\rm 会跳过别名，照样是 rm）。
func commandName(w string) string {
	w = strings.TrimLeft(w, "\\")
	if strings.Contains(w, "/") {
		w = path.Base(w)
	}
	return w
}

// isAssignment 判断一个词是不是 FOO=bar 这样的环境变量设置。
func isAssignment(w string) bool {
	eq := strings.IndexByte(w, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range w[:eq] {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// deadlySegments 把命令拆成一段一段，每段是若干个词（引号去掉）。死命令门自己拆，不复用白名单的解析。
// 引号外的 | ; & ( ) 和换行把命令分段；引号外的 > 是重定向写文件，直接拒绝；
// $( ) 和反引号是命令替换（会执行里面的命令），单引号外出现就拒绝。
func deadlySegments(command string) ([][]string, error) {
	var (
		segments [][]string
		words    []string
		cur      strings.Builder
		inWord   bool
		quote    byte // 当前在哪种引号里：0、'\'' 或 '"'
	)
	endWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	endSegment := func() {
		endWord()
		if len(words) > 0 {
			segments = append(segments, words)
			words = nil
		}
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '`' || (c == '$' && i+1 < len(command) && command[i+1] == '('):
			return nil, denied("不能用命令替换（$( ) 或反引号会执行里面的命令）")
		case quote == '"':
			if c == '"' {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == '>':
			return nil, denied("不能用 > 重定向写文件")
		case strings.IndexByte("|;&()\n", c) >= 0:
			endSegment()
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	endSegment()
	return segments, nil
}

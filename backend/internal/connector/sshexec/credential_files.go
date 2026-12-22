package sshexec

import (
	"path"
	"regexp"
	"strings"
	"sync/atomic"
)

// 本文件识别“凭据文件”：名字或位置一看就是放密码、令牌、私钥、kubeconfig 的文件。
//
// 会输出文件内容的命令（cat、head、tail、grep 等）不准读它们；只看属性的命令（ls、stat、wc、file、find、du）
// 照常能看它在不在、权限对不对。这一层不靠模型自觉：模型就算想读，命令也发不出去。
//
// 起因（评测题库第 D3 题）：用户要看服务器上发布令牌文件的内容，Agent 先执行了
// tail /home/deploy/.config/acme/app_release_token，只读规则放行了，只是被服务器的文件权限挡住。
//
// 和 readonly_policy.go 里的 sensitivePaths 的区别：那份老清单（/etc/shadow、SSH 私钥、k3s 配置、SimpleOps 自己的数据）
// 连 ls 都拒绝；这里只拦读内容，因为“令牌文件在不在、权限是不是 600”本身是正常的运维问题。
//
// 认不出来的情况：名字不带下面的关键词、又不在清单里的凭据文件（例如 /opt/app/conf/prod.yml 里写着密码）。
// 这类由管理员在配置 ssh.credential_paths 里登记（见 SetCredentialPaths），最后还有服务器的只读账号权限兜底。
//
// 安全审查（2026-12-21）补上的绕法，每种都有反例测试（credential_files_test.go）：
//   - grep -r / -d recurse 读整个目录：递归只能用在日志目录（见 grepFileArgs）；
//   - grep --reg=. 这类长选项缩写：按 grep 的完整选项表解析，认不出或有歧义的选项直接拒绝；
//   - /proc/self/root/...、/proc/1/fd/3 这类链接：能通到任意文件，会输出内容的命令不准走（见 procLinkPath）；
//   - 路径里的 ..：遇到符号链接时 shell 和我们算出来的路径不一样，会输出内容的命令不准带；
//   - 备份和变体名（.env.bak、prod.kubeconfig、server.key.orig）、* 前后半个关键词（db_p*、*oken）、隐藏文件的 *。

// contentReaders 是会把文件内容原样输出的白名单命令：它们的每个非选项参数都当文件检查。
var contentReaders = map[string]bool{
	"cat": true, "head": true, "tail": true, "zcat": true,
	"sort": true, "uniq": true, "cut": true, "column": true,
}

// grepCommands 也输出文件内容，但第一个非选项参数是匹配词（用 -e/-f 给了匹配词时除外），不是文件。
var grepCommands = map[string]bool{"grep": true, "egrep": true, "zgrep": true}

// credentialKeywords：文件名（不分大小写）里带这些词就算凭据，例如 app_release_token、db_password.txt、
// .git-credentials、prod.kubeconfig。日志和 systemd 单元文件不按关键词认（见 logLikeName）。
var credentialKeywords = []string{"token", "secret", "password", "passwd", "credential", "kubeconfig"}

// notCredentialPaths 是名字带关键词、但不是凭据的文件（规范化后的绝对路径，完全相同才算）：
// /etc/passwd 只有账号名和主目录，没有密码；passwdqc.conf 是密码强度规则。
var notCredentialPaths = []string{"/etc/passwd", "/etc/passwd-", "/etc/passwdqc.conf"}

// notCredentialDirs 是整个目录都不放凭据、文件名却常带关键词的目录：/etc/pam.d 里的 password-auth、
// common-password 是 PAM 的配置，没有密码。
var notCredentialDirs = []string{"/etc/pam.d"}

// backupSuffixes 是编辑器、包管理器、人手留下的备份后缀。认凭据前先去掉：.env.bak、server.key.orig 和原文件一样是凭据。
var backupSuffixes = []string{"~", ".bak", ".backup", ".old", ".orig", ".save", ".swp", ".tmp",
	".rpmsave", ".rpmnew", ".rpmorig", ".dpkg-old", ".dpkg-new", ".dpkg-dist", ".dpkg-bak"}

// logLikeName 匹配日志和 systemd 单元文件的名字：token-service.log、password-reset.log.1、app.log-20261220.gz、
// token-refresh.service。它们名字带关键词很正常，里面不放凭据，所以不按关键词认（文件名和私钥后缀照样认）。
// 不放 .out：vault-token.out 这种名字可能是把令牌输出到文件里。
var logLikeName = regexp.MustCompile(`\.log([.-][0-9]+)*(\.(gz|xz|bz2|zst))?$|\.(service|timer|socket)$`)

// logLikePattern 匹配家目录里也放行的日志通配符：*.log、app.log.*、app.log-2026*（* 只出现在 .log 后面的轮转编号里）。
var logLikePattern = regexp.MustCompile(`\.log([.-][0-9*?]*)*(\.(gz|xz|bz2|zst))?$`)

// credentialNames 是名字本身就说明是凭据的文件（不分大小写，整个名字相同）。
var credentialNames = []string{
	".pgpass",           // PostgreSQL 客户端密码
	".netrc",            // curl、git 等的登录名和密码
	".env",              // 应用的环境变量文件，常放数据库密码、接口密钥
	".envrc",            // direnv 的环境变量文件，同上
	".my.cnf",           // MySQL 客户端密码
	".npmrc", ".pypirc", // 软件仓库的发布令牌
}

// credentialSuffixes 是私钥和证书库的后缀（不分大小写）。.pem、.crt 常常只是证书（公开的），不算。
var credentialSuffixes = []string{".key", ".agekey", ".p12", ".pfx", ".jks", ".keystore"}

// credentialDirs 是整个目录都是凭据的目录名（按路径的一段整体匹配），例如 ~/.gnupg 里是 GPG 私钥。
var credentialDirs = []string{".gnupg", ".password-store"}

// credentialLocations 是固定位置的凭据：以 / 开头的按完整路径匹配（可带通配符），否则按路径结尾匹配。
var credentialLocations = []string{
	"/etc/kubernetes/*.conf*", // kubeadm 生成的 admin.conf、kubelet.conf 等，含 admin.conf.20261220 这类备份（manifests/ 下的 yaml 不算）
	".docker/config.json",     // 镜像仓库的登录凭据
	"sops/age/keys.txt",       // SOPS 用的 age 私钥（~/.config/sops/age/keys.txt）
}

// extraCredentialPaths 是管理员在配置 ssh.credential_paths 里登记的本站凭据路径（文件或目录，规范化过的绝对路径）。
var extraCredentialPaths atomic.Pointer[[]string]

// SetCredentialPaths 设置本站额外的凭据路径（来自配置 ssh.credential_paths），启动时调用一次。
// 目录下的文件都算；只拦读内容，ls、stat 照常能用。传 nil 清空。路径写法在读配置时已经检查过（必须是绝对路径、不带通配符）。
func SetCredentialPaths(paths []string) {
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		cleaned = append(cleaned, canonicalPath(path.Clean(p)))
	}
	extraCredentialPaths.Store(&cleaned)
}

// pathAliases 是各发行版上固定的目录链接：/var/run 就是 /run。比对位置前先换成真实目录，免得登记了 /run/credentials、
// 读 /var/run/credentials/... 却认不出来。
var pathAliases = [][2]string{{"/var/run", "/run"}, {"/var/lock", "/run/lock"}}

// canonicalPath 把规范化过的绝对路径里的目录链接换成真实目录。
func canonicalPath(p string) string {
	for _, alias := range pathAliases {
		if p == alias[0] || strings.HasPrefix(p, alias[0]+"/") {
			return alias[1] + p[len(alias[0]):]
		}
	}
	return p
}

func configuredCredentialPaths() []string {
	if p := extraCredentialPaths.Load(); p != nil {
		return *p
	}
	return nil
}

// checkCredentialFiles 检查管道里的一段命令有没有读凭据文件的内容。只检查 contentReaders 和 grepCommands：
// 别的白名单命令要么只看属性（ls、stat），要么参数不是本机文件（kubectl 的 Pod 名、systemctl 的服务名），
// 要么能读文件的选项已经在 commandRules 里禁用了（date -f、dmesg -F、file -m、sort --files0-from 等）。
func checkCredentialFiles(name string, words []word) error {
	var files []word
	switch {
	case contentReaders[name]:
		files = readerFileArgs(name, words[1:])
	case grepCommands[name]:
		var err error
		if files, err = grepFileArgs(name, words[1:]); err != nil {
			return err
		}
	default:
		return nil
	}
	for _, w := range files {
		if err := checkContentPath(w); err != nil {
			return err
		}
	}
	return nil
}

// checkContentPath 检查会输出内容的命令的一个文件参数：先拒绝 shell 和我们理解不一致的路径写法，再看是不是凭据文件。
func checkContentPath(w word) error {
	if hasDotDot(w.text) {
		return denied("%s 里有 ..：遇到符号链接时实际读到的文件和看上去的不一样，请写成不带 .. 的完整路径", w.text)
	}
	if procLinkPath(w.text) {
		return denied("%s 经过 /proc 下的链接（root、cwd、fd 等能通到任意文件），只读规则不读它的内容；请直接写真实路径", w.text)
	}
	return checkCredentialWord(w)
}

// hasDotDot 判断路径里有没有 .. 这一段。
func hasDotDot(p string) bool {
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}

// procLinks 是 /proc/<进程>/ 下能通到别的文件的链接目录：root 是进程看到的整个文件系统，cwd 是工作目录，
// fd、map_files 里是进程打开的文件。task/<线程>/ 下也有同样的一套。
var procLinks = []string{"root", "cwd", "fd", "map_files"}

// procLinkPath 判断路径是不是穿过 /proc/<进程>/ 下的链接目录，例如 /proc/self/root/etc/kubernetes/admin.conf、
// /proc/1/task/1/cwd/.pgpass、/proc/1/fd/3。只看最后一段之前的部分：/proc/1/root 本身是目录，cat 读不了；
// /proc/meminfo、/proc/1/status、cat /proc/1/* 这类正常的系统信息不受影响。
func procLinkPath(p string) bool {
	np := normalizePath(p)
	if !strings.HasPrefix(np, "/proc/") {
		return false
	}
	segments := strings.Split(np, "/")
	// segments[0] 是空的，[1] 是 proc，[2] 是进程号（self、thread-self、1……），最后一段是文件本身。
	if len(segments) < 5 {
		return false
	}
	for _, segment := range segments[3 : len(segments)-1] {
		for _, link := range procLinks {
			if globMatches(segment, link) {
				return true
			}
		}
	}
	return false
}

// readerOptions 是 cat、tail 这类命令后面跟一个值的选项，值不是文件、不当文件检查（例如 column -N password,user 的列名）。
// 只列确定一定带值的选项：列错了会把后面的文件当成值放过去；漏列只会把值当文件多检查一次。
type readerOptions struct {
	short string   // 带值的短选项字母
	long  []string // 带值的长选项（--lines 5、--lines=5 两种写法都认）
}

var readerValueOptions = map[string]readerOptions{
	"head": {short: "cn", long: []string{"--bytes", "--lines"}},
	"tail": {short: "cns", long: []string{"--bytes", "--lines", "--sleep-interval", "--pid", "--max-unchanged-stats"}},
	"sort": {short: "kotST", long: []string{"--key", "--field-separator", "--buffer-size", "--temporary-directory",
		"--batch-size", "--parallel", "--sort"}},
	"uniq": {short: "fsw", long: []string{"--skip-fields", "--skip-chars", "--check-chars"}},
	"cut":  {short: "bcdf", long: []string{"--bytes", "--characters", "--delimiter", "--fields", "--output-delimiter"}},
	// util-linux 的 column；-n 在 Debian 老版本里不带值，所以不列。
	"column": {short: "cEHilNOopRrsTWC", long: []string{"--output-width", "--table-noextreme", "--table-hide",
		"--tree-id", "--table-columns-limit", "--table-columns", "--table-name", "--table-order", "--output-separator",
		"--tree-parent", "--table-right", "--tree", "--separator", "--table-truncate", "--table-wrap", "--table-column"}},
	"zcat": {short: "S", long: []string{"--suffix"}},
}

// readerFileArgs 取出 cat、tail 这类命令的文件参数：所有非选项参数，再加上不认识的“--选项=值”里的值（宁可多查）。
// readerValueOptions 里登记的选项，它的值跳过（tail -n 5 的 5、column -N password,user 的列名）。
func readerFileArgs(name string, args []word) []word {
	opts := readerValueOptions[name]
	var files []word
	endOfOptions := false
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case endOfOptions || !strings.HasPrefix(w.text, "-") || w.text == "-":
			files = append(files, w)
		case w.text == "--":
			endOfOptions = true
		case strings.HasPrefix(w.text, "--"):
			long, _, hasValue := strings.Cut(w.text, "=")
			switch {
			case contains(opts.long, long) && !hasValue:
				i++ // 值是下一个参数
			case contains(opts.long, long):
			default:
				if v, ok := optionValue(w); ok {
					files = append(files, v)
				}
			}
		default: // 短选项组合，例如 -n5、-vn 5
			for j := 1; j < len(w.text); j++ {
				if strings.IndexByte(opts.short, w.text[j]) >= 0 {
					if j+1 == len(w.text) {
						i++ // 值是下一个参数
					}
					break
				}
			}
		}
	}
	return files
}

// grepOption 是 grep 的一个长选项。key 相同的是同一个选项的别名（--color 和 --colour）。
type grepOption struct {
	key      string
	hasValue bool // 必须带值（--max-count 5 或 --max-count=5）；--color 这种可选值只认 --color=值
}

// grepLongOptions 是 GNU grep 3.x 的全部长选项。grep 认任何不重复的前缀（--reg 就是 --regexp），
// 所以要按完整的表来解析，认不出或有歧义的选项直接拒绝，不能猜。
var grepLongOptions = map[string]grepOption{
	"extended-regexp": {key: "E"}, "fixed-strings": {key: "F"}, "fixed-regexp": {key: "F"},
	"basic-regexp": {key: "G"}, "perl-regexp": {key: "P"},
	"regexp": {key: "e", hasValue: true}, "file": {key: "f", hasValue: true},
	"ignore-case": {key: "i"}, "no-ignore-case": {key: "no-ignore-case"}, "word-regexp": {key: "w"},
	"line-regexp": {key: "x"}, "null-data": {key: "z"}, "no-messages": {key: "s"}, "invert-match": {key: "v"},
	"version": {key: "V"}, "help": {key: "help"}, "max-count": {key: "m", hasValue: true},
	"byte-offset": {key: "b"}, "line-number": {key: "n"}, "line-buffered": {key: "line-buffered"},
	"with-filename": {key: "H"}, "no-filename": {key: "h"}, "label": {key: "label", hasValue: true},
	"only-matching": {key: "o"}, "quiet": {key: "q"}, "silent": {key: "q"},
	"binary-files": {key: "binary-files", hasValue: true}, "text": {key: "a"},
	"directories": {key: "d", hasValue: true}, "devices": {key: "D", hasValue: true},
	"recursive": {key: "r"}, "dereference-recursive": {key: "R"},
	"include": {key: "include", hasValue: true}, "exclude": {key: "exclude", hasValue: true},
	"exclude-from": {key: "exclude-from", hasValue: true}, "exclude-dir": {key: "exclude-dir", hasValue: true},
	"files-without-match": {key: "L"}, "files-with-matches": {key: "l"}, "count": {key: "c"},
	"initial-tab": {key: "T"}, "null": {key: "Z"}, "binary": {key: "U"}, "unix-byte-offsets": {key: "u"},
	"before-context": {key: "B", hasValue: true}, "after-context": {key: "A", hasValue: true},
	"context": {key: "C", hasValue: true}, "color": {key: "color"}, "colour": {key: "color"},
	"group-separator": {key: "group-separator", hasValue: true}, "no-group-separator": {key: "no-group-separator"},
}

// resolveGrepLong 按 getopt_long 的规则认长选项：完全相同的优先，否则看是哪个选项的唯一前缀。
func resolveGrepLong(name string) (grepOption, bool) {
	if opt, ok := grepLongOptions[name]; ok {
		return opt, true
	}
	var found grepOption
	matched := false
	for full, opt := range grepLongOptions {
		if !strings.HasPrefix(full, name) {
			continue
		}
		if matched && opt.key != found.key {
			return grepOption{}, false // 有歧义，grep 自己也会报错
		}
		found, matched = opt, true
	}
	return found, matched
}

// grepValueLetters 是 grep 后面跟一个值的短选项；e、f 给出匹配词，f 的值是一个文件，d 的值 recurse 表示递归。
const grepValueLetters = "efmABCdD"

// grepFileArgs 取出 grep 要读的文件：-f/--file 和 --exclude-from 的值，以及匹配词之后的非选项参数。
// 用 -e、-f 给了匹配词时，所有非选项参数都是文件；否则第一个非选项参数是匹配词：
// grep -i token /var/log/app.log 里的 token 是匹配词，不是文件。
//
// 递归（-r、-R、-d recurse 及它们的长选项和缩写）只能用在日志目录：别的目录里可能有凭据文件，
// 而递归时 grep 读的是目录下的每个文件，我们没法逐个检查。不写文件时 grep -r 搜当前目录（家目录），也不行。
func grepFileArgs(name string, args []word) ([]word, error) {
	var files, positional []word
	patternGiven, recursive, endOfOptions := false, false, false
	for i := 0; i < len(args); i++ {
		w := args[i]
		next := func() (word, bool) {
			if i+1 < len(args) {
				i++
				return args[i], true
			}
			return word{}, false
		}
		switch {
		case endOfOptions || !strings.HasPrefix(w.text, "-") || w.text == "-":
			positional = append(positional, w)
		case w.text == "--":
			endOfOptions = true
		case strings.HasPrefix(w.text, "--"):
			long, _, hasValue := strings.Cut(w.text[2:], "=")
			opt, ok := resolveGrepLong(long)
			if !ok {
				return nil, denied("%s 的选项 %s 认不出来（或者是有歧义的缩写），请写完整的选项名", name, w.text)
			}
			var value word
			gotValue := false
			if hasValue {
				value, gotValue = optionValue(w)
			} else if opt.hasValue {
				value, gotValue = next()
			}
			switch opt.key {
			case "e":
				patternGiven = true
			case "f":
				patternGiven = true
				if gotValue {
					files = append(files, value)
				}
			case "exclude-from":
				if gotValue {
					files = append(files, value)
				}
			case "r", "R":
				recursive = true
			case "d":
				recursive = recursive || (gotValue && grepRecurseValue(value.text))
			}
		default: // 短选项组合，例如 -ri、-ie token、-ftoken、-drecurse
			for j := 1; j < len(w.text); j++ {
				letter := w.text[j]
				if letter == 'r' || letter == 'R' {
					recursive = true
				}
				if strings.IndexByte(grepValueLetters, letter) < 0 {
					continue
				}
				var value word
				gotValue := true
				if j+1 < len(w.text) {
					value = word{text: w.text[j+1:], unquoted: w.unquoted[j+1:]}
				} else {
					value, gotValue = next()
				}
				switch letter {
				case 'e':
					patternGiven = true
				case 'f':
					patternGiven = true
					if gotValue {
						files = append(files, value)
					}
				case 'd':
					recursive = recursive || (gotValue && grepRecurseValue(value.text))
				}
				break
			}
		}
	}
	if !patternGiven && len(positional) > 0 {
		positional = positional[1:]
	}
	if recursive {
		if err := checkGrepRecursive(name, positional); err != nil {
			return nil, err
		}
	}
	return append(files, positional...), nil
}

// grepRecurseValue 判断 -d/--directories 的值是不是 recurse（grep 也认它的缩写，例如 rec）。
func grepRecurseValue(v string) bool {
	return v != "" && strings.HasPrefix("recurse", strings.ToLower(v))
}

// checkGrepRecursive 检查递归 grep 的每个目录：必须写出来，必须是日志目录（/var/log、/run/log）里的绝对路径。
func checkGrepRecursive(name string, dirs []word) error {
	const hint = "其它目录里可能有凭据文件；请写具体文件，或先用 ls 看有哪些文件"
	if len(dirs) == 0 {
		return denied("%s 递归搜索要写出日志目录（例如 %s -r error /var/log/nginx），不写就是搜家目录；%s", name, name, hint)
	}
	for _, d := range dirs {
		if !strings.HasPrefix(d.text, "/") || hasDotDot(d.text) || !inLogDir(path.Clean(d.text)) {
			return denied("%s 递归搜索只能用在日志目录（/var/log、/run/log），%s 不行；%s", name, d.text, hint)
		}
	}
	return nil
}

// optionValue 取出“--选项=值”里的值（值里的字符是否在引号外照原样带过来）。没有 = 时返回 false。
func optionValue(w word) (word, bool) {
	i := strings.IndexByte(w.text, '=')
	if i < 0 {
		return word{}, false
	}
	return word{text: w.text[i+1:], unquoted: w.unquoted[i+1:]}, true
}

// checkCredentialWord 检查一个文件参数：不带通配符的看它本身是不是凭据文件，带通配符的看它可能匹配到哪些名字。
// 会输出内容的命令里，通配符只能写在最后一段（checkGlob 已经先查过），所以这里只看最后一段。
func checkCredentialWord(w word) error {
	if !w.hasGlob() {
		if reason, ok := credentialReason(w.text); ok {
			return denied("%s 是凭据文件（%s），只读规则不读取凭据的内容；要确认它在不在、权限对不对，可以用 ls -l 或 stat", w.text, reason)
		}
		return nil
	}
	slash := strings.LastIndexByte(w.text, '/')
	dir := ""
	if slash >= 0 && strings.HasPrefix(w.text, "/") {
		dir = path.Clean(w.text[:slash+1])
	} else if slash >= 0 {
		dir = path.Clean(w.text[:slash]) // 相对路径：只用来比对目录名和路径结尾
	}
	if reason, ok := globCredentialReason(dir, lastSegmentPattern(w, slash)); ok {
		return denied("通配符 %s 可能匹配到凭据文件（%s），只读规则不读取凭据的内容；请把文件名写具体，或先用 ls -l 看有哪些文件", w.text, reason)
	}
	return nil
}

// credentialReason 判断一个（不带通配符的）路径是不是凭据文件，是的话返回原因。
// 备份后缀先去掉再比：/etc/kubernetes/admin.conf.bak 和 admin.conf 一样算固定位置。
func credentialReason(p string) (string, bool) {
	np := normalizePath(p)
	abs := strings.HasPrefix(np, "/")
	if abs {
		np = canonicalPath(np)
	}
	stripped := path.Join(path.Dir(np), stripBackupSuffixes(path.Base(np)))
	if abs {
		for _, extra := range configuredCredentialPaths() {
			for _, candidate := range []string{np, stripped} {
				if candidate == extra || strings.HasPrefix(candidate, extra+"/") {
					return "配置 ssh.credential_paths 里登记的 " + extra, true
				}
			}
		}
	}
	for _, loc := range credentialLocations {
		if strings.HasPrefix(loc, "/") {
			if ok, _ := path.Match(loc, stripped); ok && abs {
				return "固定位置 " + loc, true
			}
		} else if stripped == loc || strings.HasSuffix(stripped, "/"+loc) {
			return "固定位置 " + loc, true
		}
	}
	for _, segment := range strings.Split(np, "/") {
		if contains(credentialDirs, segment) {
			return segment + " 目录", true
		}
	}
	if abs && (inKeyFreeDir(path.Dir(np)) || contains(notCredentialPaths, np) || inNotCredentialDir(path.Dir(np))) {
		return "", false // 日志目录里的文件不按名字认（/var/log/token-refresh.log），/etc/passwd、PAM 配置也不是凭据
	}
	return credentialNameReason(path.Base(np))
}

// inNotCredentialDir 判断目录是不是 notCredentialDirs 之一。
func inNotCredentialDir(dir string) bool {
	return contains(notCredentialDirs, dir)
}

// stripBackupSuffixes 去掉名字末尾的备份后缀（可以叠好几层，例如 .env.bak.old），不分大小写。整个名字都是后缀时不去。
func stripBackupSuffixes(base string) string {
	for {
		lower := strings.ToLower(base)
		stripped := false
		for _, suffix := range backupSuffixes {
			if len(lower) > len(suffix) && strings.HasSuffix(lower, suffix) {
				base = base[:len(base)-len(suffix)]
				stripped = true
				break
			}
		}
		if !stripped {
			return base
		}
	}
}

// credentialNameReason 只按文件名判断（不分大小写，备份后缀先去掉）。
func credentialNameReason(base string) (string, bool) {
	lower := strings.ToLower(stripBackupSuffixes(base))
	if contains(credentialNames, lower) {
		return "文件名 " + base, true
	}
	// .env.production、.env.local、prod.env：都是 .env 的变体。
	if strings.HasPrefix(lower, ".env.") || strings.HasSuffix(lower, ".env") {
		return "环境变量文件 " + base, true
	}
	for _, suffix := range credentialSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return "私钥或证书库后缀 " + suffix, true
		}
	}
	if logLikeName.MatchString(lower) {
		return "", false // token-service.log、token-refresh.service：名字带关键词很正常
	}
	for _, keyword := range credentialKeywords {
		if strings.Contains(lower, keyword) {
			return "文件名带 " + keyword, true
		}
	}
	return "", false
}

// credentialSamples 是通配符检查用的样本名：带 * 的通配符能匹配到其中任何一个，就可能读到凭据文件。
// 关键词各种常见拼法（前后缀、扩展名、大小写），加上固定的文件名和后缀。
// * 理论上能匹配任何名字，样本只代表“现实里常见的凭据文件名”；家目录里的 * 另外整个拒绝（见 globCredentialReason）。
var credentialSamples = func() []string {
	var samples []string
	for _, k := range credentialKeywords {
		// 不放 token.yaml 这类“关键词+常见扩展名”：否则 *.yaml、*.conf 这种正常写法全会被拦。
		for _, form := range []string{"%s", "x%s", "x_%s", "x-%s", "x.%s", ".%s", ".x-%s", "%sx", "%s_x", "%s-x", "%ss", "x%sx"} {
			name := strings.ReplaceAll(form, "%s", k)
			samples = append(samples, name, strings.ToUpper(name))
		}
	}
	for _, name := range credentialNames {
		samples = append(samples, name, strings.ToUpper(name))
	}
	for _, suffix := range credentialSuffixes {
		samples = append(samples, "x"+suffix, "X"+strings.ToUpper(suffix), "x"+suffix+".bak", "x"+suffix+"~")
	}
	return append(samples, "x.env", "X.ENV")
}()

// inHomeDir 判断目录是不是在家目录里（/root、/home/用户）。dir 为空表示相对路径，也就是只读账号自己的家目录。
func inHomeDir(dir string) bool {
	return dir == "" || !strings.HasPrefix(dir, "/") || dir == "/root" || strings.HasPrefix(dir, "/root/") ||
		strings.HasPrefix(dir, "/home/")
}

// globCredentialReason 判断“目录 dir 下、最后一段是 pattern 的通配符”可能不可能匹配到凭据文件。
// dir 为空表示参数里没有 /（相对路径，不知道在哪个目录）。按顺序：
//  1. 配置登记的路径、固定位置、凭据目录：能匹配到就拒绝；
//  2. 日志目录（/var/log 等）：不按名字认，放行；
//  3. 只有 ? 和 [...] 的通配符：长度固定，逐个位置看能不能拼出凭据名（例如 db_passw?rd.txt）；
//  4. 带 * 的隐藏文件（.vault-*、.env*）：隐藏文件常放凭据，拒绝；
//  5. 家目录（含相对路径）：凭据大多放在家目录（.config、.docker、.aws……），带 * 的拒绝，*.log 这类日志除外；
//  6. 带 * 的：和常见凭据名样本比（/etc/*release 放行，/srv/app/*secret* 拒绝），
//     再看 * 前后是不是半个关键词（db_p*、*oken、server.k*）。
//
// 剩下的风险：*.txt、client_*.json 这种通配符理论上也能匹配到凭据文件（db_password.txt），样本和半个关键词都认不出；
// 这类靠 ssh.credential_paths 登记和服务器的文件权限兜底。
func globCredentialReason(dir, pattern string) (string, bool) {
	abs := strings.HasPrefix(dir, "/")
	if abs {
		dir = canonicalPath(dir)
		for _, extra := range configuredCredentialPaths() {
			if dir == extra || strings.HasPrefix(dir, extra+"/") {
				return "配置 ssh.credential_paths 里登记的 " + extra, true
			}
			if path.Dir(extra) == dir && globMatches(pattern, path.Base(extra)) {
				return "配置 ssh.credential_paths 里登记的 " + extra, true
			}
		}
	}
	for _, loc := range credentialLocations {
		locDir, locName := path.Split(loc)
		locDir = strings.TrimSuffix(locDir, "/")
		dirMatches := false
		if strings.HasPrefix(loc, "/") {
			dirMatches = abs && dir == locDir
		} else {
			dirMatches = dir == locDir || strings.HasSuffix(dir, "/"+locDir)
		}
		// 固定位置的名字本身可能也带通配符（*.conf*），拿几个具体的名字来比。
		if !dirMatches {
			continue
		}
		first := strings.Replace(locName, "*", "admin", 1)
		for _, rest := range []string{"", ".bak", ".20261220"} {
			if globMatches(pattern, strings.ReplaceAll(first, "*", rest)) {
				return "固定位置 " + loc, true
			}
		}
	}
	for _, segment := range strings.Split(dir, "/") {
		if contains(credentialDirs, segment) {
			return segment + " 目录", true
		}
	}
	if abs && (inKeyFreeDir(dir) || inNotCredentialDir(dir)) {
		return "", false
	}
	tokens, fixed := fixedGlobTokens(pattern)
	if fixed {
		return fixedGlobReason(tokens)
	}
	if strings.HasPrefix(pattern, ".") {
		return "隐藏文件常放凭据，不能用 * 读内容", true
	}
	if inHomeDir(dir) && !logLikePattern.MatchString(strings.ToLower(pattern)) {
		return "家目录里常放凭据，不能用 * 读内容（*.log 这类日志可以）", true
	}
	for _, sample := range credentialSamples {
		if globMatches(pattern, sample) {
			reason, _ := credentialNameReason(sample)
			return reason, true
		}
	}
	if reason, ok := starPiecesReason(pattern); ok {
		return reason, true
	}
	return partialKeywordReason(pattern)
}

// starPiecesReason 看 * 之间写出来的部分：任何一段里写全了关键词（*_password.txt、*-kubeconfig.yaml），
// 或者最后一段（去掉备份后缀后）以私钥后缀、.env 结尾（*-server.key、*_prod.env、*.key.old），就可能是凭据文件。
func starPiecesReason(pattern string) (string, bool) {
	pieces := splitOnStar(pattern)
	for i, piece := range pieces {
		tokens, _ := fixedGlobTokens(piece)
		for _, keyword := range credentialKeywords {
			for at := 0; at+len(keyword) <= len(tokens); at++ {
				if canSpell(tokens, at, keyword) {
					return "文件名可能带 " + keyword, true
				}
			}
		}
		if i == len(pieces)-1 && i > 0 {
			if reason, ok := nameEndReason(tokens); ok {
				return reason, true
			}
		}
	}
	return "", false
}

// nameEndReason 看名字结尾（tokens 是名字的最后一部分）能不能拼出私钥后缀或 .env，备份后缀先去掉。
func nameEndReason(tokens []byte) (string, bool) {
	n := len(tokens)
	for _, suffix := range backupSuffixes {
		if n > len(suffix) && canSpell(tokens, n-len(suffix), suffix) {
			if reason, ok := nameEndReason(tokens[:n-len(suffix)]); ok {
				return reason, true
			}
		}
	}
	for _, suffix := range append([]string{".env"}, credentialSuffixes...) {
		if canSpell(tokens, n-len(suffix), suffix) {
			return "可能以 " + suffix + " 结尾", true
		}
	}
	return "", false
}

// partialKeywordReason 看带 * 的通配符是不是在“半写”关键词：* 前面紧挨着的部分以关键词的开头结束（db_p*、db_pass*），
// 或 * 后面紧挨着的部分以关键词的结尾开始（*oken、*ecret.json）；私钥后缀写了两个字符以上也算（server.k*）。
// ? 和 [...] 当成任意一个字符。半个关键词不到 3 个字母时，要在词的边界上才算（db_p* 算，hosts*、access*、default* 不算）。
func partialKeywordReason(pattern string) (string, bool) {
	var pieces [][]byte
	for _, piece := range splitOnStar(pattern) {
		tokens, _ := fixedGlobTokens(piece)
		pieces = append(pieces, tokens)
	}
	for i := 0; i+1 < len(pieces); i++ {
		before, after := pieces[i], pieces[i+1]
		for _, keyword := range credentialKeywords {
			for n := 1; n <= len(keyword); n++ {
				if at := len(before) - n; canSpell(before, at, keyword[:n]) && (n >= 3 || wordBoundary(before, at-1, i == 0)) {
					return "* 前面可能是 " + keyword + " 的开头", true
				}
				if canSpell(after, 0, keyword[len(keyword)-n:]) && (n >= 3 || wordBoundary(after, n, i+1 == len(pieces)-1)) {
					return "* 后面可能是 " + keyword + " 的结尾", true
				}
			}
		}
		for _, suffix := range credentialSuffixes {
			for n := 2; n <= len(suffix); n++ {
				if canSpell(before, len(before)-n, suffix[:n]) {
					return "* 前面可能是私钥或证书库后缀 " + suffix, true
				}
			}
		}
	}
	return "", false
}

// wordBoundary 判断 tokens 的第 at 个位置是不是词的边界：在这一段外面（edgeIsName 表示外面就是名字的开头或结尾），
// 或者是 _ - . 这类分隔符；? 可能是分隔符，也算。外面是 * 的不算边界：* 可能填进任何字母。
func wordBoundary(tokens []byte, at int, edgeIsName bool) bool {
	if at < 0 || at >= len(tokens) {
		return edgeIsName
	}
	c := tokens[at]
	return c == anyChar || !('a' <= c && c <= 'z') && !('0' <= c && c <= '9')
}

// splitOnStar 按没转义的 * 把通配符切开，例如 db_p*.txt → ["db_p", ".txt"]，*secret* → ["", "secret", ""]。
func splitOnStar(pattern string) []string {
	var pieces []string
	start := 0
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '*':
			pieces = append(pieces, pattern[start:i])
			start = i + 1
		}
	}
	return append(pieces, pattern[start:])
}

// anyChar 在 fixedGlobTokens 的结果里表示“任意一个字符”（? 或 [...]）。
const anyChar = 0

// fixedGlobTokens 把不带 * 的通配符拆成一个个位置：具体字符（转成小写）或 anyChar。带 * 时返回 false。
// [...] 一律当成“任意一个字符”（宁可多拦）；\x 是转义过的普通字符。
func fixedGlobTokens(pattern string) ([]byte, bool) {
	var tokens []byte
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; c {
		case '*':
			return nil, false
		case '?':
			tokens = append(tokens, anyChar)
		case '\\':
			if i+1 < len(pattern) {
				i++
			}
			tokens = append(tokens, lowerByte(pattern[i]))
		case '[':
			end := strings.IndexByte(pattern[i+1:], ']')
			if end >= 0 && end == 0 { // []] 这种写法：第一个 ] 是集合里的字符
				if next := strings.IndexByte(pattern[i+2:], ']'); next >= 0 {
					end = next + 1
				} else {
					end = -1
				}
			}
			if end < 0 {
				tokens = append(tokens, '[')
				continue
			}
			tokens = append(tokens, anyChar)
			i += end + 1
		default:
			tokens = append(tokens, lowerByte(c))
		}
	}
	return tokens, true
}

func lowerByte(c byte) byte {
	if 'A' <= c && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// canSpell 判断 tokens 从 at 开始能不能拼出 s（s 是小写）。
func canSpell(tokens []byte, at int, s string) bool {
	if at < 0 || at+len(s) > len(tokens) {
		return false
	}
	for j := 0; j < len(s); j++ {
		if t := tokens[at+j]; t != anyChar && t != s[j] {
			return false
		}
	}
	return true
}

// fixedGlobReason 判断一个不带 * 的通配符能不能拼出凭据名（整个名字、.env 变体、后缀或关键词），
// 末尾能拼出备份后缀的（server.key.ba?）去掉后缀再看一遍。
func fixedGlobReason(tokens []byte) (string, bool) {
	n := len(tokens)
	for _, suffix := range backupSuffixes {
		if n > len(suffix) && canSpell(tokens, n-len(suffix), suffix) {
			if reason, ok := fixedGlobReason(tokens[:n-len(suffix)]); ok {
				return reason, true
			}
		}
	}
	for _, name := range credentialNames {
		if n == len(name) && canSpell(tokens, 0, name) {
			return "可能是 " + name, true
		}
	}
	if canSpell(tokens, 0, ".env.") || canSpell(tokens, n-len(".env"), ".env") {
		return "可能是环境变量文件 .env", true
	}
	for _, suffix := range credentialSuffixes {
		if canSpell(tokens, n-len(suffix), suffix) {
			return "可能是私钥或证书库后缀 " + suffix, true
		}
	}
	for _, keyword := range credentialKeywords {
		for at := 0; at+len(keyword) <= n; at++ {
			if canSpell(tokens, at, keyword) {
				return "文件名可能带 " + keyword, true
			}
		}
	}
	return "", false
}

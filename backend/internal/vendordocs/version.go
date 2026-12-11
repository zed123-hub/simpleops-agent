package vendordocs

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// 版本号的处理：校验、拆分、比较、按模板拼成标签或地址。
//
// 版本号是唯一会写进对外请求的“内容”（另一个是来源目录里写死的产品），所以校验得很严：
// 只能是数字开头、由数字、字母和 . + - _ 组成、最长 40 个字符，像 1.24.0、7.2.4、1.29.2+k3s1、2.0.0-rc.1。
// 主机名、IP、路径、空格都过不了这一关（IP 形如 10.0.0.1 虽然也是“数字和点”，但四段数字的会被单独拒绝）。

// ErrBadVersion 表示版本号不合法。
var ErrBadVersion = errors.New("版本号不对：只能是像 1.24.0、7.2.4、1.29.2+k3s1 这样的版本号")

var versionRe = regexp.MustCompile(`^[0-9][0-9A-Za-z.+_-]{0,39}$`)

// ipv4Like 是四段数字（看起来像 IP 地址），版本号里很少见，宁可拒绝也不冒把内网 IP 发出去的险。
var ipv4Like = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}$`)

// CleanVersion 去掉前缀 v 和空白，校验后返回。空字符串原样返回（表示“没填”）。
func CleanVersion(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	v = strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
	if !versionRe.MatchString(v) || ipv4Like.MatchString(v) {
		return "", ErrBadVersion
	}
	return v, nil
}

// version 是拆开的版本号：数字段 + 预发布标记（-rc.1、-beta 之类）。
type version struct {
	raw   string
	nums  []int
	pre   string // 预发布部分（没有就是正式版）
	build string // + 后面的部分（k3s1 之类），只在数字段相同时比较
}

// parseVersion 把 1.29.2+k3s1、2.0.0-rc.1、7.2.4 拆开。拆不出数字段时 ok 为 false。
func parseVersion(s string) (version, bool) {
	s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "v"), "V")
	v := version{raw: s}
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s, v.build = s[:i], s[i+1:]
	}
	// 数字段到第一个不是“数字或点”的字符为止，后面的算预发布（1.0.0-rc1、1.0.0rc1、3.13.0-beta.2）
	end := 0
	for end < len(s) && (s[end] == '.' || (s[end] >= '0' && s[end] <= '9')) {
		end++
	}
	head := strings.Trim(s[:end], ".")
	v.pre = strings.TrimLeft(s[end:], "-._")
	if head == "" {
		return v, false
	}
	for _, part := range strings.Split(head, ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return v, false
		}
		v.nums = append(v.nums, n)
	}
	return v, true
}

// prerelease 表示是不是预发布版本（rc、beta、alpha 等）。
func (v version) prerelease() bool { return v.pre != "" }

// compare 比较两个版本：数字段逐段比（缺的段当 0），相同时正式版大于预发布版，再比预发布和 build 的字符串。
func compare(a, b version) int {
	for i := 0; i < len(a.nums) || i < len(b.nums); i++ {
		x, y := at(a.nums, i), at(b.nums, i)
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case a.pre == "" && b.pre != "":
		return 1
	case a.pre != "" && b.pre == "":
		return -1
	case a.pre != b.pre:
		return comparePre(a.pre, b.pre)
	}
	return strings.Compare(a.build, b.build)
}

// comparePre 比较预发布标记：按 . 分段，数字段按数字比，其余按字符串比（rc.2 < rc.10、beta < rc）。
func comparePre(a, b string) int {
	as, bs := splitPre(a), splitPre(b)
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, xe := strconv.Atoi(as[i])
		y, ye := strconv.Atoi(bs[i])
		if xe == nil && ye == nil {
			if x != y {
				if x < y {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(as[i], bs[i]); c != 0 {
			return c
		}
	}
	return len(as) - len(bs)
}

// splitPre 把 rc.1、rc1、beta-2 拆成 [rc 1]、[beta 2]。
func splitPre(s string) []string {
	var out []string
	cur := ""
	digit := false
	flush := func() {
		if cur != "" {
			out = append(out, cur)
			cur = ""
		}
	}
	for _, r := range strings.ToLower(s) {
		isDigit := r >= '0' && r <= '9'
		if r == '.' || r == '-' || r == '_' {
			flush()
			continue
		}
		if cur != "" && isDigit != digit {
			flush()
		}
		cur += string(r)
		digit = isDigit
	}
	flush()
	return out
}

func at(nums []int, i int) int {
	if i < len(nums) {
		return nums[i]
	}
	return 0
}

// expand 把模板里的 {version}、{major}、{minor}、{patch} 换成版本号的对应部分。
// 版本号已经校验过，只含安全字符；地址模板来自来源目录（内置或管理员填的）。
func expand(tmpl, ver string) string {
	v, _ := parseVersion(ver)
	part := func(i int) string {
		if i < len(v.nums) {
			return strconv.Itoa(v.nums[i])
		}
		return "0"
	}
	return strings.NewReplacer(
		"{version}", ver,
		"{major}", part(0),
		"{minor}", part(1),
		"{patch}", part(2),
	).Replace(tmpl)
}

package devwork

import (
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// 本文件是网络参数的静态检查：不调模型、不连任何系统，只看参数表里写的值，
// 把网络规划里最常见、事后最难改的错误提前标出来：
//
//   - CIDR 写错（10.0.1.0/33、300.1.1.0/24），或者把主机地址当网段写（10.0.1.5/24 应为 10.0.1.0/24）；
//   - 网段重叠：两个子网互相重叠、两行写了同一个网段、Pod / Service 网段和节点或 VPC 网段重叠
//     （Kubernetes 要求三者互不重叠）；
//   - 子网不在任何 VPC / 总网段里；
//   - 安全组、防火墙规则对 0.0.0.0/0（或 ::/0）开放，开放的是 SSH、数据库、K8s API 这类端口时提醒得更重；
//   - 端口写错（0、70000、范围写反）；
//   - 组织约束（constraints.go）：新网段不在允许的网段里、和保留网段重叠、对全网开放了禁止开放的端口
//     （写着“现有”“对端”“办公”这类的行是列出来对照的，不按允许网段、保留网段检查）。
//
// 哪一行是“网段定义”、哪一行是“规则里引用的地址”靠参数名和分类里的关键词判断（规则行写 VPC 网段是正常的，
// 不算重叠）。判断不了的行不检查，宁可漏报也不乱报。

// 关键词（都用小写比较）。
var (
	// 规则、引用类：这些行里的网段是“允许谁访问”，不是在划分网段
	ruleWords = []string{"安全组", "防火墙", "规则", "来源", "源地址", "目标地址", "允许", "放行", "白名单", "访问控制",
		"acl", "ingress rule", "egress", "security group", "firewall", "allow", "source", "whitelist", "入站", "出站",
		"networkpolicy", "network policy", "网络策略"}
	// 总网段：VPC、地址空间，子网应该在它里面
	containerWords = []string{"vpc", "vnet", "虚拟网络", "地址空间", "总网段", "address space", "网络段总"}
	// K8s 的 Pod / Service 网段：和别的网段都不能重叠
	podWords     = []string{"pod"}
	serviceWords = []string{"service cidr", "service 网段", "服务网段", "svc", "service-cidr", "service_cidr", "service ip", "clusterip"}
	// 网段定义：子网、网段、CIDR
	netWords = []string{"子网", "subnet", "网段", "cidr", "节点网络", "主机网络", "node network", "network"}
	// 出站规则里对 0.0.0.0/0 开放很常见，不提醒
	egressWords = []string{"出站", "出方向", "egress", "outbound"}
	// 现有的、别人的网段：列出来是为了对照（不重叠），不是新划分的，不按组织约束的允许网段、保留网段检查
	existingWords = []string{"现有", "已有", "既有", "现网", "对端", "办公", "保留", "外部", "existing", "peer", "on-prem", "onprem"}
	// 端口参数：中文“端口”，英文 port / ports 要是单独的词（不算 report、support、export）
	portWord = regexp.MustCompile(`端口|(^|[^a-z])ports?([^a-z]|$)`)
)

// 对全网开放时要重点提醒的端口。
var sensitivePorts = map[int]string{
	22: "SSH", 23: "Telnet", 3389: "远程桌面", 3306: "MySQL", 5432: "PostgreSQL", 1433: "SQL Server", 1521: "Oracle",
	6379: "Redis", 27017: "MongoDB", 9200: "Elasticsearch", 2379: "etcd", 2380: "etcd", 6443: "Kubernetes API",
	10250: "kubelet", 9090: "Prometheus", 9093: "Alertmanager", 9100: "node_exporter", 3000: "Grafana", 18800: "SimpleOps",
}

var (
	cidrLike = regexp.MustCompile(`[0-9a-fA-F:.]+/\d{1,3}`)
	portLike = regexp.MustCompile(`\b(\d{1,6})(?:\s*[-~～]\s*(\d{1,6}))?\b`)
	// IPv4 地址或网段（一致性检查也用它找文档里的地址）
	ipToken = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?:/\d{1,2})?\b`)
)

// netEntry 是参数表里出现的一个网段。
type netEntry struct {
	row    int // 第几行（从 1 起）
	name   string
	prefix netip.Prefix
	role   string // container / pod / service / subnet
}

// CheckNetwork 检查参数表里的网络参数，返回发现的问题（行号从 1 起）。rules 是组织约束里的网络规则（可以为空）。
func CheckNetwork(rows []ParamRow, rules NetRules) []Check {
	var (
		checks  []Check
		entries []netEntry
	)
	for i, r := range rows {
		n := i + 1
		text := strings.ToLower(r.Category + " " + r.Name)
		isRule := containsAny(text, ruleWords)
		for _, raw := range cidrLike.FindAllString(r.Value, -1) {
			p, err := netip.ParsePrefix(raw)
			if err != nil {
				checks = append(checks, Check{Level: LevelError, Code: "cidr_invalid", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」的网段 %s 写法不对", n, r.Name, raw)})
				continue
			}
			if p.Masked() != p {
				checks = append(checks, Check{Level: LevelWarn, Code: "cidr_host_bits", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」的 %s 是主机地址写法，网段应为 %s", n, r.Name, raw, p.Masked())})
				p = p.Masked()
			}
			if isRule {
				if p.Bits() == 0 && !containsAny(text+" "+strings.ToLower(r.Note), egressWords) {
					checks = append(checks, openToWorld(n, r, rules.ForbiddenPorts))
				}
				continue
			}
			if role := netRole(text); role != "" {
				entries = append(entries, netEntry{row: n, name: r.Name, prefix: p, role: role})
				if !containsAny(text+" "+strings.ToLower(r.Note), existingWords) {
					checks = append(checks, checkAgainstRules(n, r.Name, p, rules)...)
				}
			}
		}
		if portWord.MatchString(text) && !strings.Contains(r.Value, "/") {
			checks = append(checks, checkPorts(n, r)...)
		}
	}
	return append(checks, checkOverlaps(entries)...)
}

// netRole 按参数名判断这一行网段的角色；不是网段定义时返回空。
func netRole(text string) string {
	switch {
	case containsAny(text, podWords):
		return "pod"
	case containsAny(text, serviceWords):
		return "service"
	case containsAny(text, containerWords):
		return "container"
	case containsAny(text, netWords):
		return "subnet"
	}
	return ""
}

// checkOverlaps 两两比较网段：VPC 包含子网是正常的，其它的重叠都要提醒；子网要落在某个 VPC 里。
func checkOverlaps(entries []netEntry) []Check {
	var checks []Check
	hasContainer := false
	for _, e := range entries {
		if e.role == "container" {
			hasContainer = true
		}
	}
	for i := 0; i < len(entries); i++ {
		a := entries[i]
		for j := i + 1; j < len(entries); j++ {
			b := entries[j]
			if a.prefix.Addr().Is4() != b.prefix.Addr().Is4() || !a.prefix.Overlaps(b.prefix) {
				continue
			}
			if a.row == b.row {
				continue // 同一行写了几个网段（例如“10.0.0.0/16, 10.0.1.0/24”），不比较
			}
			switch {
			case a.role == "pod" || b.role == "pod" || a.role == "service" || b.role == "service":
				checks = append(checks, Check{Level: LevelError, Code: "k8s_cidr_overlap", Row: b.row,
					Message: fmt.Sprintf("第 %d 行「%s」(%s) 和第 %d 行「%s」(%s) 重叠：Kubernetes 的 Pod 网段、Service 网段和节点网络必须互不重叠",
						b.row, b.name, b.prefix, a.row, a.name, a.prefix)})
			case a.prefix == b.prefix && a.role == b.role:
				checks = append(checks, Check{Level: LevelError, Code: "cidr_duplicate", Row: b.row,
					Message: fmt.Sprintf("第 %d 行「%s」和第 %d 行「%s」是同一个网段 %s", b.row, b.name, a.row, a.name, a.prefix)})
			case containerHolds(a, b) || containerHolds(b, a):
				// VPC 包含子网：正常
			case a.role == "container" && b.role == "container":
				checks = append(checks, Check{Level: LevelWarn, Code: "vpc_overlap", Row: b.row,
					Message: fmt.Sprintf("第 %d 行「%s」(%s) 和第 %d 行「%s」(%s) 重叠：两个 VPC 网段重叠以后无法打通（对等连接、VPN）",
						b.row, b.name, b.prefix, a.row, a.name, a.prefix)})
			default:
				checks = append(checks, Check{Level: LevelError, Code: "cidr_overlap", Row: b.row,
					Message: fmt.Sprintf("第 %d 行「%s」(%s) 和第 %d 行「%s」(%s) 重叠", b.row, b.name, b.prefix, a.row, a.name, a.prefix)})
			}
		}
	}
	if !hasContainer {
		return checks
	}
	for _, e := range entries {
		if e.role != "subnet" {
			continue
		}
		inside := false
		for _, c := range entries {
			if c.role == "container" && containerHolds(c, e) {
				inside = true
				break
			}
		}
		if !inside {
			checks = append(checks, Check{Level: LevelWarn, Code: "subnet_outside_vpc", Row: e.row,
				Message: fmt.Sprintf("第 %d 行「%s」(%s) 不在任何 VPC / 总网段里", e.row, e.name, e.prefix)})
		}
	}
	return checks
}

// containerHolds 判断 c 是总网段且把 s 整个包在里面（s 比 c 小或相等都算）。
func containerHolds(c, s netEntry) bool {
	return c.role == "container" && s.role != "container" && c.prefix.Bits() <= s.prefix.Bits() && c.prefix.Contains(s.prefix.Addr())
}

// checkAgainstRules 按组织约束检查一个新划分的网段：要落在允许的网段里，不能和保留网段重叠。
func checkAgainstRules(n int, name string, p netip.Prefix, rules NetRules) []Check {
	var checks []Check
	if len(rules.Allowed) > 0 {
		inside := false
		for _, a := range rules.Allowed {
			if a.Addr().Is4() == p.Addr().Is4() && a.Bits() <= p.Bits() && a.Contains(p.Addr()) {
				inside = true
				break
			}
		}
		if !inside {
			checks = append(checks, Check{Level: LevelWarn, Code: "outside_allowed", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」(%s) 不在组织约束允许的网段（%s）里", n, name, p, joinPrefixes(rules.Allowed))})
		}
	}
	for _, r := range rules.Reserved {
		if r.Addr().Is4() == p.Addr().Is4() && r.Overlaps(p) {
			checks = append(checks, Check{Level: LevelError, Code: "reserved_overlap", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」(%s) 和组织约束里保留的网段 %s 重叠", n, name, p, r)})
			break
		}
	}
	return checks
}

func joinPrefixes(list []netip.Prefix) string {
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = p.String()
	}
	return strings.Join(parts, "、")
}

// openToWorld 是规则对全网开放的提醒：组织约束禁止开放的端口是错误，敏感端口是警告，否则是提示。
func openToWorld(n int, r ParamRow, forbidden map[int]bool) Check {
	// 先去掉地址和网段，免得 10.0.0.0/8 里的 10、8 被当成端口
	text := ipToken.ReplaceAllString(r.Name+" "+r.Value+" "+r.Note, " ")
	matches := portLike.FindAllStringSubmatch(text, -1)
	for _, m := range matches {
		port, _ := strconv.Atoi(m[1])
		if forbidden[port] {
			return Check{Level: LevelError, Code: "forbidden_public_port", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」对 0.0.0.0/0 开放了端口 %d，组织约束禁止对全网开放这个端口", n, r.Name, port)}
		}
	}
	for _, m := range matches {
		port, _ := strconv.Atoi(m[1])
		if name, ok := sensitivePorts[port]; ok {
			return Check{Level: LevelWarn, Code: "open_sensitive_port", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」对 0.0.0.0/0 开放了 %s（%d），一般只应对堡垒机或内网开放", n, r.Name, name, port)}
		}
	}
	return Check{Level: LevelInfo, Code: "open_to_world", Row: n,
		Message: fmt.Sprintf("第 %d 行「%s」对 0.0.0.0/0 开放，确认是否必须对全网开放", n, r.Name)}
}

// checkPorts 检查端口参数：每个端口在 1～65535 之间，范围不能写反。
func checkPorts(n int, r ParamRow) []Check {
	var checks []Check
	for _, m := range portLike.FindAllStringSubmatch(r.Value, -1) {
		lo, _ := strconv.Atoi(m[1])
		hi := lo
		if m[2] != "" {
			hi, _ = strconv.Atoi(m[2])
		}
		switch {
		case lo < 1 || lo > 65535 || hi < 1 || hi > 65535:
			checks = append(checks, Check{Level: LevelError, Code: "port_invalid", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」的端口 %s 不在 1～65535 之间", n, r.Name, strings.TrimSpace(m[0]))})
		case hi < lo:
			checks = append(checks, Check{Level: LevelError, Code: "port_range", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」的端口范围 %s 写反了", n, r.Name, strings.TrimSpace(m[0]))})
		}
	}
	return checks
}

func containsAny(text string, words []string) bool {
	for _, w := range words {
		if strings.Contains(text, w) {
			return true
		}
	}
	return false
}

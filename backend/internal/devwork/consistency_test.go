package devwork

import (
	"net/netip"
	"strings"
	"testing"
)

// 一致性检查用的两份前面阶段。
var (
	overviewDoc = stageDoc{Seq: 1, Name: "概要设计", Kind: ArtifactDoc, Content: `# 概要设计

- 节点网段：192.168.10.0/24
- **Pod 网段**：10.244.0.0/16

网络插件用 Calico，负载均衡用 MetalLB，VIP 192.168.10.20，子网掩码 255.255.255.0。
控制面节点 master01 192.168.10.10/24，对外只开放 0.0.0.0/0 的 443。`}
	detailDoc = stageDoc{Seq: 2, Name: "详细设计", Kind: ArtifactDoc, Content: `# 详细设计

## 子网划分

| 名称 | CIDR | 说明 |
| --- | --- | --- |
| 节点 | 192.168.10.0/24 | |
| Service | 10.96.0.0/12 | |

Kubernetes 版本 v1.36.7，容器运行时 containerd。`}
)

func codesByRow(checks []Check) map[string][]int {
	got := map[string][]int{}
	for _, c := range checks {
		got[c.Code] = append(got[c.Code], c.Row)
	}
	return got
}

// 参数表和前面阶段比对：值对不上、出处里找不到、前面写了参数表里没有、组件没有参数。
func TestCheckConsistencyParams(t *testing.T) {
	rows := []ParamRow{
		{Category: "网络", Name: "节点网段", Value: "192.168.10.0/24", SourceKind: SourceStage, Stage: 2},              // 1 一致
		{Category: "Kubernetes", Name: "Pod 网段", Value: "10.250.0.0/16", SourceKind: SourceStage, Stage: 1},      // 2 和阶段 1 对不上
		{Category: "Kubernetes", Name: "Service CIDR", Value: "10.96.0.0/12", SourceKind: SourceStage, Stage: 2}, // 3 一致
		{Category: "Kubernetes", Name: "版本", Value: "1.36.7", SourceKind: SourceStage, Stage: 2},                 // 4 v1.36.7 算找到
		{Category: "主机", Name: "master01 地址", Value: "192.168.10.10", SourceKind: SourceStage, Stage: 1},         // 5 地址/掩码里的地址算找到
		{Category: "主机", Name: "OS", Value: "Rocky Linux 9.4", SourceKind: SourceRequirement},                    // 6 需求里没有 9.4
		{Category: "Kubernetes", Name: "运行时", Value: "containerd 2.0.5", SourceKind: SourceStage, Stage: 2},      // 7 阶段 2 没写版本
		{Category: "Kubernetes", Name: "命名空间", Value: "", SourceKind: SourcePending, Note: "Agent 建议值：shop"},     // 8 待确认不查
		{Category: "主机", Name: "NTP", Value: "ntp.example.com", SourceKind: SourceManual},                        // 9 人工填写不查
		{Category: "网络", Name: "安全组来源", Value: "0.0.0.0/0", SourceKind: SourceStage, Stage: 1, Note: "端口 443"},   // 10 0.0.0.0/0 不比
	}
	cur := stageDoc{Seq: 3, Name: "参数表", Kind: ArtifactParams, Params: rows}
	checks := CheckConsistency(cur, []stageDoc{overviewDoc, detailDoc}, "新建 K8s 集群，节点用 Rocky Linux 9", NetRules{})
	got := codesByRow(checks)
	expect := map[string][]int{
		"value_conflict":            {2},
		"requirement_value_missing": {6},
		"stage_value_missing":       {7},
		"design_value_missing":      {0},
		"component_missing":         {0},
	}
	for code, want := range expect {
		if fmtInts(got[code]) != fmtInts(want) {
			t.Errorf("%s 应在第 %v 行，实际 %v", code, want, got[code])
		}
	}
	for code := range got {
		if _, ok := expect[code]; !ok {
			t.Errorf("不应有 %s：%+v", code, checks)
		}
	}
	msgs := map[string]string{}
	for _, c := range checks {
		msgs[c.Code] = c.Message
	}
	for code, want := range map[string]string{
		"value_conflict":            "第 2 行「Pod 网段」是 10.250.0.0/16，阶段 1「概要设计」里写的是 10.244.0.0/16",
		"requirement_value_missing": "需求说明里找不到 9.4",
		"stage_value_missing":       "阶段 2「详细设计」里找不到 2.0.5",
		"design_value_missing":      "阶段 1「概要设计」里的 10.244.0.0/16、192.168.10.20 在参数表里没有出现",
		"component_missing":         "阶段 1「概要设计」提到了 calico、metallb",
	} {
		if !strings.Contains(msgs[code], want) {
			t.Errorf("%s 的说明应含 %q：%s", code, want, msgs[code])
		}
	}

	// 组织约束里的网段在前面阶段出现是在讲背景，不算遗漏
	rules := NetRules{Reserved: []netip.Prefix{netip.MustParsePrefix("10.244.0.0/16")}}
	for _, c := range CheckConsistency(cur, []stageDoc{overviewDoc, detailDoc}, "", rules) {
		if c.Code == "design_value_missing" && strings.Contains(c.Message, "10.244.0.0/16") {
			t.Errorf("约束里的网段不应算遗漏：%s", c.Message)
		}
	}
}

// 文档和前面的文档比对：同名的值对不上是警告；前面写的地址这一版没提到是提示。第一个阶段不比。
func TestCheckConsistencyDocs(t *testing.T) {
	cur := stageDoc{Seq: 2, Name: "详细设计", Kind: ArtifactDoc, Content: "| 名称 | 网段 |\n| --- | --- |\n| 节点 | 192.168.10.0/24 |\n| Pod | 10.245.0.0/16 |"}
	checks := CheckConsistency(cur, []stageDoc{overviewDoc}, "", NetRules{})
	got := codesByRow(checks)
	if len(got["value_conflict"]) != 1 || len(got["prior_value_missing"]) != 1 || len(checks) != 2 {
		t.Fatalf("应有 1 个值对不上、1 个没提到：%+v", checks)
	}
	if !strings.Contains(checks[0].Message, "「Pod」这一版写的是 10.245.0.0/16，阶段 1「概要设计」里写的是 10.244.0.0/16") || checks[0].Level != LevelWarn {
		t.Errorf("值对不上的说明不对：%+v", checks[0])
	}
	if checks[1].Level != LevelInfo || !strings.Contains(checks[1].Message, "192.168.10.20、192.168.10.10") {
		t.Errorf("没提到的地址应按出现顺序列出（地址/掩码记地址）：%+v", checks[1])
	}
	if c := CheckConsistency(overviewDoc, nil, "", NetRules{}); len(c) != 0 {
		t.Errorf("第一个文档阶段没有可比的：%+v", c)
	}
}

// 名字统一写法：去掉空格、括号、加粗和“网段 / CIDR / 地址 / IP”后缀；vip 不去 ip；序号列不算名字。
func TestNormLabel(t *testing.T) {
	cases := map[string]string{
		"Pod 网段（Calico）":   "pod",
		"**Service CIDR**": "service",
		"节点 IP":            "节点",
		"VIP":              "vip",
		"负载均衡 VIP 地址":      "负载均衡vip",
		"节点网络":             "节点",
		"1":                "",
		"网段":               "网段",
	}
	for in, want := range cases {
		if got := normLabel(in); got != want {
			t.Errorf("normLabel(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// 组织约束的网络规则：不在允许网段里是警告，和保留网段重叠是错误，禁止开放的端口是错误；“现有”网段不按约束查。
func TestCheckNetworkRules(t *testing.T) {
	rules := mergeConstraints(&Constraint{Rules: Rules{AllowedCIDRs: []string{"10.0.0.0/8"}, ReservedCIDRs: []string{"10.20.4.0/22"},
		ForbiddenPublicPorts: []int{22}}}).Net
	rows := []ParamRow{
		{Category: "网络", Name: "子网 A", Value: "10.20.1.0/24"},                      // 1 正常
		{Category: "网络", Name: "子网 B", Value: "172.31.1.0/24"},                     // 2 不在允许网段里
		{Category: "网络", Name: "子网 C", Value: "10.20.5.0/24"},                      // 3 和保留网段重叠
		{Category: "网络", Name: "现有办公网段", Value: "192.168.100.0/24"},                // 4 现有的，不查约束
		{Category: "网络", Name: "安全组：SSH 入站来源", Value: "0.0.0.0/0", Note: "端口 22"},  // 5 禁止开放
		{Category: "网络", Name: "安全组：HTTPS 入站来源", Value: "0.0.0.0/0", Note: "443"},  // 6 一般提示
		{Category: "网络", Name: "安全组：内网访问来源", Value: "10.0.0.0/8", Note: "端口 5432"}, // 7 不是全网
	}
	got := codesByRow(CheckNetwork(rows, rules))
	expect := map[string][]int{"outside_allowed": {2}, "reserved_overlap": {3}, "forbidden_public_port": {5}, "open_to_world": {6}}
	for code, want := range expect {
		if fmtInts(got[code]) != fmtInts(want) {
			t.Errorf("%s 应在第 %v 行，实际 %v", code, want, got[code])
		}
	}
	for code := range got {
		if _, ok := expect[code]; !ok {
			t.Errorf("不应有 %s：%v", code, got[code])
		}
	}
}

// 两份约束合在一起：说明都带上，规则取并集；规则整理成统一写法，写错的拒绝。
func TestConstraintsMergeAndClean(t *testing.T) {
	eff := mergeConstraints(
		&Constraint{Content: "主机名统一用 demo- 前缀", Rules: Rules{AllowedCIDRs: []string{"10.0.0.0/8"}, ForbiddenPublicPorts: []int{22, 3306}}},
		&Constraint{Environment: "prod", Content: "生产只用 3 个可用区", Rules: Rules{AllowedCIDRs: []string{"10.0.0.0/8", "172.16.0.0/12"},
			ForbiddenPublicPorts: []int{22}, RequiredParams: []string{"NTP 服务器"}}},
	)
	for _, want := range []string{"### 项目通用约束\n\n主机名统一用 demo- 前缀", "### 本环境（prod）的约束\n\n生产只用 3 个可用区",
		"只能在这些网段里：10.0.0.0/8、172.16.0.0/12", "不许对 0.0.0.0/0 开放这些端口：22、3306", "必须包含这些参数（没有依据也要列出来写“待确认”）：NTP 服务器"} {
		if !strings.Contains(eff.Text, want) {
			t.Errorf("合并后的说明应含 %q：%s", want, eff.Text)
		}
	}
	if len(eff.Net.Allowed) != 2 || len(eff.Net.ForbiddenPorts) != 2 || len(eff.Required) != 1 {
		t.Errorf("规则应取并集：%+v", eff)
	}
	if empty := mergeConstraints(&Constraint{Rules: emptyRules()}); empty.Text != "" {
		t.Errorf("没有约束时说明应为空：%q", empty.Text)
	}

	r, err := cleanRules(Rules{AllowedCIDRs: []string{" 10.1.2.3/16 ", "10.1.0.0/16", ""}, ForbiddenPublicPorts: []int{3306, 22, 22},
		RequiredParams: []string{" DNS ", "DNS"}})
	if err != nil || fmtStrings(r.AllowedCIDRs) != "[10.1.0.0/16]" || fmtInts(r.ForbiddenPublicPorts) != "[22 3306]" ||
		fmtStrings(r.RequiredParams) != "[DNS]" || r.ReservedCIDRs == nil {
		t.Errorf("规则整理不对：%+v %v", r, err)
	}
	for _, bad := range []Rules{{ReservedCIDRs: []string{"10.0.0.300/24"}}, {ForbiddenPublicPorts: []int{70000}},
		{RequiredParams: []string{strings.Repeat("长", 101)}}} {
		if _, err := cleanRules(bad); err == nil {
			t.Errorf("应拒绝：%+v", bad)
		}
	}
}

// 必须有的参数：名字统一写法后比较，参数表里的名字包含要求的名字也算有；待确认的行也算有。
func TestCheckRequired(t *testing.T) {
	rows := []ParamRow{{Name: "NTP 服务器地址", SourceKind: SourcePending}, {Name: "DNS"}}
	checks := checkRequired(rows, []string{"NTP 服务器", "dns", "备份保留天数"})
	if len(checks) != 1 || checks[0].Level != LevelError || !strings.Contains(checks[0].Message, "「备份保留天数」") {
		t.Fatalf("应只缺备份保留天数：%+v", checks)
	}
}

// 合并检查结果：存下来的旧网络检查以现算的为准；都标上分组；定稿要确认的是错误和一致性警告。
func TestMergeChecks(t *testing.T) {
	stored := []Check{{Level: LevelInfo, Code: "pending"}, {Level: LevelError, Code: "cidr_overlap", Message: "旧的"}}
	live := []Check{{Level: LevelError, Code: "reserved_overlap", Message: "保留"}, {Level: LevelWarn, Code: "value_conflict", Message: "对不上"},
		{Level: LevelInfo, Code: "component_missing", Message: "组件"}, {Level: LevelWarn, Code: "open_sensitive_port", Message: "敏感"}}
	merged := mergeChecks(stored, live)
	if len(merged) != 5 || merged[0].Group != GroupSource || merged[1].Group != GroupConstraint || merged[2].Group != GroupConsistency ||
		merged[4].Group != GroupNetwork {
		t.Fatalf("合并不对：%+v", merged)
	}
	errs, mismatches := confirmIssues(merged)
	if fmtStrings(errs) != "[保留]" || fmtStrings(mismatches) != "[对不上]" {
		t.Errorf("定稿要确认的不对：%v %v", errs, mismatches)
	}
}

func fmtStrings(v []string) string { return "[" + strings.Join(v, " ") + "]" }

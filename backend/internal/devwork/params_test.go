package devwork

import (
	"fmt"
	"strings"
	"testing"
)

// 参数表：认表头（中英文）、跳过别的表格、处理 \| 和加粗反引号、分组标题行。
func TestParseParamTable(t *testing.T) {
	md := `# 参数表

先说明一下（这张不是参数表）：

| 主机 | IP |
| --- | --- |
| vm-01 | 10.0.0.1 |

| 分类 | 参数 | 值 | 出处 | 说明 |
| :--- | --- | --- | --- | --- |
| **网络** |  |  |  |  |
| 网络 | VPC CIDR | ` + "`10.20.0.0/16`" + ` | 需求 | 全部网段 |
| 网络 | 私有子网 A | 10.20.1.0/24 | 阶段2 | a \| b |
| Kubernetes | 副本数 | 3 | [E2] | <br>多可用区 |

| Category | Parameter | Value | Source | Note |
|---|---|---|---|---|
| Ansible | 并发数 | — | 待确认 | |
`
	rows := ParseParamTable(md)
	if len(rows) != 4 {
		t.Fatalf("应读出 4 行，实际 %d：%+v", len(rows), rows)
	}
	if rows[0].Value != "10.20.0.0/16" || rows[0].Source != "需求" {
		t.Errorf("反引号应去掉：%+v", rows[0])
	}
	if rows[1].Note != "a | b" {
		t.Errorf("\\| 应还原成竖线：%q", rows[1].Note)
	}
	if rows[2].Source != "[E2]" || rows[2].Note != "多可用区" {
		t.Errorf("第 3 行不对：%+v", rows[2])
	}
	if rows[3].Category != "Ansible" || rows[3].Value != "" || rows[3].Source != "待确认" {
		t.Errorf("英文表头、— 当作空：%+v", rows[3])
	}
}

// Agent 写的行：严格检查出处，不合规的值挪到说明、改成待确认。人填的行可以写别的出处。
func TestNormalizeParamsByAgent(t *testing.T) {
	rows := []ParamRow{
		{Category: "网络", Name: "VPC CIDR", Value: "10.20.0.0/16", Source: "需求"},
		{Category: "主机", Name: "OS 版本", Value: "Rocky 9.4", Source: "[E1]"},
		{Category: "主机", Name: "内核", Value: "5.14", Source: "E9"},               // 来源不存在
		{Category: "网络", Name: "私有子网 A", Value: "10.20.1.0/24", Source: "阶段 2"}, // 已定稿阶段
		{Category: "网络", Name: "私有子网 B", Value: "10.20.2.0/24", Source: "详细设计"}, // 直接写阶段名
		{Category: "网络", Name: "NAT 网关", Value: "nat-123", Source: "阶段3"},       // 不是已定稿阶段
		{Category: "Kubernetes", Name: "副本数", Value: "3", Source: "经验值"},        // 不认的出处
		{Category: "Kubernetes", Name: "命名空间", Value: "shop", Source: ""},       // 没写出处
		{Category: "Ansible", Name: "并发数", Value: "10", Source: "待确认"},          // 待确认却填了值
		{Category: "Ansible", Name: "用户", Value: "", Source: "TBD"},
	}
	out, checks := normalizeParams(rows, normalizeOptions{
		ByAgent: true, Evidence: map[string]bool{"E1": true}, StageNames: map[int]string{1: "概要设计", 2: "详细设计"},
	})
	want := []struct {
		kind, value, source string
	}{
		{SourceRequirement, "10.20.0.0/16", "需求"},
		{SourceEvidence, "Rocky 9.4", "[E1]"},
		{SourcePending, "", PendingText},
		{SourceStage, "10.20.1.0/24", "阶段 2"},
		{SourceStage, "10.20.2.0/24", "详细设计"},
		{SourcePending, "", PendingText},
		{SourcePending, "", PendingText},
		{SourcePending, "", PendingText},
		{SourcePending, "", PendingText},
		{SourcePending, "", PendingText},
	}
	for i, w := range want {
		r := out[i]
		if r.SourceKind != w.kind || r.Value != w.value || r.Source != w.source {
			t.Errorf("第 %d 行应为 %+v，实际 %+v", i+1, w, r)
		}
	}
	if out[3].Stage != 2 || out[4].Stage != 2 || len(out[1].Evidence) != 1 || out[1].Evidence[0] != "E1" {
		t.Errorf("阶段序号、来源编号没记对：%+v %+v %+v", out[1], out[3], out[4])
	}
	if !strings.Contains(out[2].Note, "5.14") || !strings.Contains(out[6].Note, "Agent 给的值（无出处）：3") ||
		!strings.Contains(out[8].Note, "Agent 建议值：10") {
		t.Errorf("被清空的值应挪到说明里：%q / %q / %q", out[2].Note, out[6].Note, out[8].Note)
	}
	codes := map[string]int{}
	for _, c := range checks {
		codes[c.Code]++
	}
	if codes["unknown_evidence"] != 1 || codes["unknown_stage"] != 1 || codes["missing_source"] != 2 || codes["pending"] != 1 {
		t.Errorf("检查结果不对：%+v", checks)
	}

	// 人填的：出处随便写，没写记“人工填写（名字）”；[E9] 不查（人自己负责）
	human, _ := normalizeParams([]ParamRow{
		{Name: "副本数", Value: "3", Source: "张三确认"}, {Name: "命名空间", Value: "shop"}, {Name: "内核", Value: "5.14", Source: "[E9]"},
	}, normalizeOptions{Author: "ops1"})
	if human[0].SourceKind != SourceManual || human[1].Source != "人工填写（ops1）" || human[2].SourceKind != SourceEvidence {
		t.Errorf("人填的行不对：%+v", human)
	}
}

// 排版和导出：竖线、换行转义；CSV 带 BOM、防公式注入。
func TestRenderAndCSV(t *testing.T) {
	rows := []ParamRow{{Category: "网络", Name: "规则", Value: "a|b", Source: "需求", Note: "第一行\n第二行"}, {Name: "公式", Value: "=1+1", Source: "需求"}}
	md := RenderParams("参数表", rows)
	if !strings.Contains(md, `a\|b`) || !strings.Contains(md, "第一行<br>第二行") {
		t.Errorf("排版不对：%s", md)
	}
	back := ParseParamTable(md)
	if len(back) != 2 || back[0].Value != "a|b" {
		t.Errorf("排好的表应能原样读回：%+v", back)
	}
	csv := string(ParamsCSV(rows))
	if !strings.HasPrefix(csv, "\xEF\xBB\xBF分类,参数,值,出处,说明") || !strings.Contains(csv, "'=1+1") {
		t.Errorf("CSV 不对：%q", csv)
	}
}

// 网络检查：写法错误、主机地址、重叠、K8s 网段、子网不在 VPC 里、对全网开放、端口。
func TestCheckNetwork(t *testing.T) {
	rows := []ParamRow{
		{Category: "网络", Name: "VPC CIDR", Value: "10.20.0.0/16"},                 // 1
		{Category: "网络", Name: "私有子网 A", Value: "10.20.1.0/24"},                   // 2 在 VPC 里，正常
		{Category: "网络", Name: "私有子网 B", Value: "10.20.1.128/25"},                 // 3 和 A 重叠
		{Category: "网络", Name: "数据子网", Value: "10.30.1.0/24"},                     // 4 不在 VPC 里
		{Category: "网络", Name: "公有子网", Value: "10.20.300.0/24"},                   // 5 写法错误
		{Category: "网络", Name: "管理子网", Value: "10.20.9.5/24"},                     // 6 主机地址写法
		{Category: "Kubernetes", Name: "Pod 网段", Value: "10.20.128.0/17"},         // 7 和 VPC 重叠
		{Category: "Kubernetes", Name: "Service 网段", Value: "10.96.0.0/12"},       // 8 正常
		{Category: "网络", Name: "安全组：SSH 入站来源", Value: "0.0.0.0/0", Note: "端口 22"}, // 9 敏感端口
		{Category: "网络", Name: "安全组：HTTPS 入站来源", Value: "0.0.0.0/0", Note: "443"}, // 10 一般提示
		{Category: "网络", Name: "安全组出站规则", Value: "0.0.0.0/0"},                     // 11 出站不提醒
		{Category: "网络", Name: "安全组：内网访问来源", Value: "10.20.0.0/16"},               // 12 引用 VPC，不算重叠
		{Category: "网络", Name: "NodePort 端口范围", Value: "30000-32767"},             // 13 正常
		{Category: "网络", Name: "健康检查端口", Value: "70000"},                          // 14 端口错误
		{Category: "网络", Name: "监听端口范围", Value: "9000-8000"},                      // 15 范围写反
		{Category: "监控", Name: "report interval", Value: "99999"},                 // 16 不是端口
	}
	checks := CheckNetwork(rows, NetRules{})
	got := map[string][]int{}
	for _, c := range checks {
		got[c.Code] = append(got[c.Code], c.Row)
	}
	expect := map[string][]int{
		"cidr_overlap":        {3},
		"subnet_outside_vpc":  {4},
		"cidr_invalid":        {5},
		"cidr_host_bits":      {6},
		"k8s_cidr_overlap":    {7},
		"open_sensitive_port": {9},
		"open_to_world":       {10},
		"port_invalid":        {14},
		"port_range":          {15},
	}
	for code, rowsWant := range expect {
		if fmtInts(got[code]) != fmtInts(rowsWant) {
			t.Errorf("%s 应在第 %v 行，实际 %v", code, rowsWant, got[code])
		}
	}
	for code := range got {
		if _, ok := expect[code]; !ok {
			t.Errorf("不应有 %s：%v（%+v）", code, got[code], checks)
		}
	}
}

func fmtInts(v []int) string { return fmt.Sprint(v) }

// 文档整理：去掉开场白、拆掉整篇的代码块；没有标题时原样返回；开场白里有表格时不去。
func TestCleanDocument(t *testing.T) {
	cases := map[string]string{
		"好的，下面是概要设计：\n\n# 概要设计\n\n正文":  "# 概要设计\n\n正文",
		"```markdown\n# 详细设计\n内容\n```": "# 详细设计\n内容",
		"没有标题的正文":                      "没有标题的正文",
		"| a | b |\n# 标题":              "| a | b |\n# 标题",
	}
	for in, want := range cases {
		if got := CleanDocument(in); got != want {
			t.Errorf("CleanDocument(%q) = %q，应为 %q", in, got, want)
		}
	}
}

// 提问：起草带范本、章节提示（按技术范围）和规则；修改不带范本，带当前版本和修改意见。
func TestBuildPrompt(t *testing.T) {
	w := &Work{ID: 7, Name: "新集群网络", Requirement: "给 demo-shop 新建一个 K8s 集群", Platform: "AWS 东京", Focus: []string{FocusNetwork, FocusKubernetes}}
	st := &Stage{ID: 2, Seq: 2, Name: "详细设计", Kind: KindDoc}
	draft := buildPrompt(promptInput{Work: w, Stage: st, StageCount: 3, Mode: GenDraft,
		Templates: []templateDoc{{ID: 45, Title: "旧集群详细设计", Content: "# 旧集群\n10.0.0.0/16"}},
		Prior:     []priorStage{{Seq: 1, Name: "概要设计", Version: 3, Content: "# 概要\n用 EKS"}}})
	for _, want := range []string{"阶段 2/3「详细设计」", "AWS 东京", "网络、Kubernetes", "阶段 1「概要设计」（v3，已定稿）",
		"范本「旧集群详细设计」（知识库文档 #45）", "安全组 / 防火墙规则表", "NetworkPolicy", "不写明文"} {
		if !strings.Contains(draft, want) {
			t.Errorf("起草的提问里应有 %q", want)
		}
	}
	if strings.Contains(draft, "Terraform 详细") {
		t.Error("没选 Terraform，不应有 Terraform 的章节提示")
	}
	revise := buildPrompt(promptInput{Work: w, Stage: st, StageCount: 3, Mode: GenRevise, Instruction: "超时改成 30 秒",
		Templates: []templateDoc{{ID: 45, Title: "旧集群详细设计", Content: "x"}}, Current: "# 详细设计 v2", CurrentVer: 2})
	if strings.Contains(revise, "范本「") || !strings.Contains(revise, "超时改成 30 秒") || !strings.Contains(revise, "当前版本（v2）") {
		t.Errorf("修改的提问不对：%s", revise)
	}
	params := buildPrompt(promptInput{Work: w, Stage: &Stage{Seq: 3, Name: "参数表", Kind: KindParams}, StageCount: 3, Mode: GenDraft,
		Prior: []priorStage{{Seq: 1, Name: "概要设计"}, {Seq: 2, Name: "详细设计"}}})
	if !strings.Contains(params, "| 分类 | 参数 | 值 | 出处 | 说明 |") || !strings.Contains(params, "阶段1、阶段2") {
		t.Errorf("参数表的提问应有固定表头和可用的阶段：%s", params)
	}
	long := truncate(strings.Repeat("字", 50), 10)
	if !strings.Contains(long, "后面还有 40 个字") {
		t.Errorf("截断说明不对：%s", long)
	}
}

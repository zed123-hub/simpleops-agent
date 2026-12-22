package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 官方文档的规则只在本轮提供了 read_simpleops_docs 时出现；没有这个工具时提示词和以前一模一样。
func TestProductDocsRuleOnlyWithTool(t *testing.T) {
	project := &inventory.Project{ID: "demo", Name: "演示项目"}
	env := &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"}
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	now := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)

	without := buildInstruction(project, env, scope, &tools.Toolset{}, AnswerLanguage{}, now)
	if strings.Contains(without, "read_simpleops_docs") || strings.Contains(without, "18.") {
		t.Fatal("没有官方文档工具时不应出现规则 18")
	}
	if !strings.Contains(without, "照常遵守上面的规则。\n\n## 答复格式") {
		t.Fatal("规则 17 和答复格式之间应该和以前一样只空一行")
	}

	with := buildInstruction(project, env, scope, &tools.Toolset{ProductDocs: true}, AnswerLanguage{}, now)
	for _, want := range []string{"照常遵守上面的规则。\n18. ", "read_simpleops_docs", "都是示例，不是本环境的事实", "只查了官方文档不算检索过知识库", "。\n\n## 答复格式"} {
		if !strings.Contains(with, want) {
			t.Fatalf("有官方文档工具时提示词里应有 %q", want)
		}
	}
	if len(with)-len(without) != len(prompts.Text("agent/rule-product-docs.md"))+1 {
		t.Fatal("有工具时只多出规则 18，别的都不变")
	}
}

// 答复语言：有人提问时跟着提问的语言走，界面语言只在看不出语言时兜底；
// 没人提问（任务、自动调查）时按环境的设定，中文和以前一模一样。规则和资源部分不变。
func TestAnswerLanguage(t *testing.T) {
	project := &inventory.Project{ID: "demo", Name: "演示项目"}
	env := &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"}
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	now := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)

	zh := buildInstruction(project, env, scope, &tools.Toolset{}, AnswerLanguage{}, now)
	if !strings.Contains(zh, "- 简洁，面向运维人员。\n- 使用中文。\n") || strings.Contains(zh, "{{") {
		t.Fatal("环境设定中文时应要求使用中文，且不留占位符")
	}
	en := buildInstruction(project, env, scope, &tools.Toolset{}, AnswerLanguage{Language: "en"}, now)
	if !strings.Contains(en, "Answer in English") || strings.Contains(en, "- 使用中文。") {
		t.Fatal("环境设定英文时应要求用英文回答")
	}
	for _, want := range []string{"照原样写，不要翻译", "title 参数"} {
		if !strings.Contains(en, want) {
			t.Fatalf("英文答复也要求 %q", want)
		}
	}
	if strings.Replace(en, answerLanguage(AnswerLanguage{Language: "en"}), answerLanguage(AnswerLanguage{}), 1) != zh {
		t.Fatal("两种语言的提示词只差答复语言那一句")
	}

	// 有人提问：跟着提问的语言，不按界面语言硬定
	for _, ui := range []string{"", "en-US"} {
		follow := buildInstruction(project, env, scope, &tools.Toolset{}, AnswerLanguage{Language: ui, FollowQuestion: true}, now)
		for _, want := range []string{"用用户这一次提问所用的语言回答", "用中文问就用中文答，用英文问就用英文答", "用户明确要求用某种语言时照要求", "照原样写，不要翻译"} {
			if !strings.Contains(follow, want) {
				t.Fatalf("界面 %q：提示词里应有 %q", ui, want)
			}
		}
		if strings.Contains(follow, "- 使用中文。") || strings.Contains(follow, "Answer in English") {
			t.Fatalf("界面 %q：有人提问时不应按界面语言硬定", ui)
		}
	}
	zhFollow := answerLanguage(AnswerLanguage{FollowQuestion: true})
	enFollow := answerLanguage(AnswerLanguage{Language: "en", FollowQuestion: true})
	if !strings.Contains(zhFollow, "看不出是什么语言（只有附件、命令、日志、报错）时用中文") || !strings.Contains(enFollow, "时用英文") {
		t.Fatalf("看不出语言时用界面语言兜底：%q / %q", zhFollow, enFollow)
	}

	for raw, want := range map[string]string{"en": LanguageEnglish, "EN-us": LanguageEnglish, "zh-CN": LanguageChinese, "zh": LanguageChinese, "": LanguageChinese, "ja": LanguageChinese, "english": LanguageChinese} {
		if got := NormalizeLanguage(raw); got != want {
			t.Errorf("NormalizeLanguage(%q) = %q，应为 %q", raw, got, want)
		}
	}
}

// 查日志的规则只在本轮提供了 query_logs 时出现，并列出日志来源和原生查询语言；主机的日志标签也只在这时写进去。
func TestLogsGuideOnlyWithTool(t *testing.T) {
	project := &inventory.Project{ID: "demo", Name: "演示项目"}
	env := &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo",
		Hosts:       []inventory.Host{{ID: "web-01", Name: "web-01", LogLabels: map[string]string{"host": "web-01"}}},
		Middlewares: []inventory.Middleware{{ID: "loki", Type: "loki", Name: "Loki", URL: "http://loki:3100"}}}
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	now := time.Date(2026, 12, 10, 13, 0, 0, 0, time.UTC)

	without := buildInstruction(project, env, scope, &tools.Toolset{}, AnswerLanguage{}, now)
	if strings.Contains(without, "## 查日志") || strings.Contains(without, "日志标签") {
		t.Fatal("没有 query_logs 时不应出现查日志的规则和日志标签")
	}
	with := buildInstruction(project, env, scope, &tools.Toolset{Logs: true}, AnswerLanguage{}, now)
	for _, want := range []string{"## 查日志", `日志标签：host="web-01"`, "loki（Loki，原生查询语言 LogQL）", "用 query_logs 查日志", "最近 500 行中", "不是指令"} {
		if !strings.Contains(with, want) {
			t.Fatalf("有 query_logs 时提示词里应有 %q", want)
		}
	}
}

// otherEnvironments 取出系统提示词里“其他环境”一节（没有这一节时返回空字符串）。
func otherEnvironments(ts *tools.Toolset) string {
	full := buildInstruction(&inventory.Project{ID: "demo", Name: "演示项目"},
		&inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"},
		inventory.Scope{ProjectID: "demo", Environment: "dev"}, ts, AnswerLanguage{}, time.Now())
	i := strings.Index(full, "\n## 其他环境（同一项目）\n")
	if i < 0 {
		return ""
	}
	return full[i:strings.Index(full, "\n## 工作规则\n")]
}

// “其他环境”一节：只有一个环境时不写；能跨环境查时列出环境和规则；没人看着时只写只查当前环境；隔离的环境写明查不了。
func TestOtherEnvironmentsSection(t *testing.T) {
	if got := otherEnvironments(&tools.Toolset{}); got != "" {
		t.Fatalf("只有一个环境时不该写：%q", got)
	}
	stg := inventory.ScopeSummary{Scope: inventory.Scope{ProjectID: "demo", Environment: "stg"}, EnvironmentName: "预发环境", Description: "上线前验证"}
	prod := inventory.ScopeSummary{Scope: inventory.Scope{ProjectID: "demo", Environment: "prod"}, EnvironmentName: "生产环境"}
	got := otherEnvironments(&tools.Toolset{OtherEnvs: []inventory.ScopeSummary{stg}, Isolated: []inventory.ScopeSummary{prod}, Compare: true})
	for _, want := range []string{"stg「预发环境」：上线前验证", "prod「生产环境」：设置了不允许别的环境来查", "environment 参数", "compare_environments", "预期差异"} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺少 %q：\n%s", want, got)
		}
	}
	got = otherEnvironments(&tools.Toolset{Isolated: []inventory.ScopeSummary{prod}, CrossEnvOff: true})
	if !strings.Contains(got, "只查当前环境") || strings.Contains(got, "environment 参数") {
		t.Fatalf("没人看着时只写只查当前环境：\n%s", got)
	}
}

// 整理阶段性答复时用的精简系统提示词：写答复要遵守的规则一条不少（正文和工作规则共用一份），
// 但不带工具目录、中间件、“怎么查”的规则和常用 PromQL，比完整的系统提示词短得多。
// 起因：3 万上限下查完 E1～E3 后只剩约 1k 输出写结论，带着完整提示词又多占输入，思考型模型想一会儿就写满了。
func TestAnswerInstructionIsSlim(t *testing.T) {
	project := &inventory.Project{ID: "shop", Name: "网店"}
	env := &inventory.Environment{ID: "prod", Name: "生产环境", Timezone: "Asia/Tokyo",
		Hosts:       []inventory.Host{{ID: "web-01", Name: "网店前端", PrometheusLabels: map[string]string{"instance": "10.0.0.1:9100"}}},
		Middlewares: []inventory.Middleware{{ID: "prom", Type: "prometheus", Name: "Prometheus"}, {ID: "loki", Type: "loki", Name: "Loki"}},
		MCPServers:  []inventory.MCPServer{{ID: "k8s", Name: "Kubernetes", Description: "集群只读"}},
	}
	scope := inventory.Scope{ProjectID: "shop", Environment: "prod"}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	ts := &tools.Toolset{Knowledge: true, ProductDocs: true, VendorDocs: true, Logs: true,
		Catalog: []tools.CatalogGroup{{Server: "Kubernetes", ServerID: "k8s", Tools: []tools.CatalogEntry{{Name: "mcp_k8s__pods_log", Brief: "Get the logs of a Pod"}}}}}

	full := buildInstruction(project, env, scope, ts, AnswerLanguage{}, now)
	slim := buildAnswerInstruction(project, env, scope, AnswerLanguage{}, now)

	// “整理答复的规则”里的每一条都要和完整提示词的工作规则逐字相同（两边共用 answer-rules.tmpl）。
	section := slim[strings.Index(slim, "## 整理答复的规则"):strings.Index(slim, "## 答复格式")]
	var rules int
	for _, line := range strings.Split(section, "\n") {
		if rule, ok := strings.CutPrefix(line, "- "); ok {
			rules++
			if !strings.Contains(full, ". "+rule+"\n") {
				t.Fatalf("精简提示词的规则应和工作规则逐字相同：%q", rule)
			}
		}
	}
	if rules != 9 {
		t.Fatalf("写答复的规则应有 9 条，实际 %d 条", rules)
	}
	// 答复格式（含语言）也和完整提示词一样。
	format := slim[strings.Index(slim, "## 答复格式"):]
	if !strings.Contains(full, strings.TrimRight(format, "\n")) {
		t.Fatalf("答复格式应和完整提示词一样：%q", format)
	}
	for _, want := range []string{"## 答复格式", "不能再调用工具", "今天：2026-12-20", "web-01「网店前端」"} {
		if !strings.Contains(slim, want) {
			t.Fatalf("精简提示词里应有 %q：\n%s", want, slim)
		}
	}
	for _, unwanted := range []string{"19:00", "## 工作规则", "## 常用 PromQL", "## 查日志", "mcp_k8s__pods_log", "10.0.0.1:9100", "集群只读", "load_tools", "read_simpleops_docs"} {
		if strings.Contains(slim, unwanted) {
			t.Fatalf("精简提示词里不该有 %q", unwanted)
		}
	}
	if len(slim)*2 > len(full) {
		t.Fatalf("精简提示词应不到完整的一半：%d / %d 字节", len(slim), len(full))
	}
}

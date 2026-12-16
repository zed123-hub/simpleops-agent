package tools

// compare_environments：在几个环境的对应主机上执行同一条只读命令，把输出对齐比较。
//
// 用途是环境比对和漂移检查（用户 12-14 的需求）：例如 dev-web01 和 stg-web01 的配置，
// 除了环境名这类本来就该不同的地方，其余应该一样，除非设计书（参数表）指定了不同。
// 配置文件动辄几百行，让模型自己逐行对很容易看漏，所以由这个工具先做确定的比较：
//   - 每台主机照常走 run_readonly_command 的规矩（只读白名单、输出打码、按环境的凭据），各留一条证据；
//   - 比较前把各自的环境 ID、环境名、主机 ID、主机名、地址换成占位符，环境名不同这类差异不算；
//   - 可以给几个正则去掉每次都会变的行（时间戳、PID）；
//   - 以第一台为基准，给出每台和它的逐行差异（- 基准有、+ 这台有）。
// 哪些差异是参数表里指定的“预期差异”、哪些是漂移，由模型对照知识库里的参数表判断（提示词里的规则）。

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// NameCompareEnvironments 是环境比对工具的名字。它跟着 run_readonly_command 的开关走（停用只读命令时也不提供）。
const NameCompareEnvironments = "compare_environments"

func init() { builtinLabels[NameCompareEnvironments] = "环境比对" }

// 比较的规模上限：主机数、每台参与比较的行数、给模型看的差异行数。
const (
	maxCompareTargets   = 4
	maxCompareLines     = 2000
	maxDiffLinesToModel = 120
)

type compareTarget struct {
	Environment string `json:"environment" jsonschema_description:"环境 ID（当前环境也要写）"`
	HostID      string `json:"host_id" jsonschema_description:"这个环境里的主机 ID（用 list_resources 带 environment 参数查）"`
}

type compareInput struct {
	Command string          `json:"command" jsonschema_description:"在每台主机上执行的同一条只读命令，例如 cat /etc/nginx/nginx.conf、sysctl -a、rpm -qa | sort、ls -l /opt/app"`
	Targets []compareTarget `json:"targets" jsonschema_description:"要比较的 2～4 台主机（通常是不同环境里同一角色的主机），第一台是基准"`
	Ignore  []string        `json:"ignore,omitempty" jsonschema_description:"可选。比较前去掉匹配这些正则的行，用于每次都会变的内容，例如时间戳、PID"`
	Title   string          `json:"title,omitempty" jsonschema_description:"用一句话说明比的是什么（和答复用同一种语言），例如：比较 dev 和 stg 的 nginx 配置。会显示在来源列表里"`
}

// compareResult 是一台主机的执行结果（输出本身不给模型，只给差异）。
type compareResult struct {
	Target     string `json:"target"` // 项目/环境/主机
	EvidenceID string `json:"evidence_id"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exit_code,omitempty"`
	Lines      int    `json:"lines,omitempty"`
	Error      string `json:"error,omitempty"`
}

// compareDiff 是一台主机和基准的差异。
type compareDiff struct {
	Against      string `json:"against"`
	Same         bool   `json:"same"`
	ChangedLines int    `json:"changed_lines"`
	Diff         string `json:"diff,omitempty"` // 每行以 - （只有基准有）或 + （只有这台有）开头
	Truncated    bool   `json:"truncated,omitempty"`
}

func newCompareEnvironmentsTool(rc *runContext) (tool.BaseTool, error) {
	return utils.InferTool(NameCompareEnvironments,
		"环境比对：在 2～4 个环境的对应主机上执行同一条只读命令，比较前把环境名、主机名、地址换成占位符，"+
			"返回每台和第一台（基准）的逐行差异。比较配置文件、内核参数、软件版本、目录内容时用它，比自己逐行对准确。"+
			"命令要求和 run_readonly_command 一样（只读白名单）。",
		func(ctx context.Context, in compareInput) (Output, error) {
			return rc.compareEnvironments(ctx, in), nil
		})
}

// compareEnvironments 在每台主机上执行命令（各留一条证据），再比较输出，留一条“环境比对”的证据。
func (rc *runContext) compareEnvironments(ctx context.Context, in compareInput) Output {
	summary := evidence.Evidence{Kind: evidence.KindCommand, Title: firstNonEmpty(in.Title, "环境比对"), Query: in.Command,
		Target: rc.scope.String()}
	fail := func(msg string) Output {
		summary.Status, summary.Error, summary.Summary = evidence.StatusError, msg, "没有比较："+msg
		return rc.record(summary, nil)
	}
	if len(in.Targets) < 2 || len(in.Targets) > maxCompareTargets {
		return fail(fmt.Sprintf("要比较 2～%d 台主机", maxCompareTargets))
	}
	var ignore []*regexp.Regexp
	for _, p := range in.Ignore {
		re, err := regexp.Compile(p)
		if err != nil {
			return fail(fmt.Sprintf("忽略规则 %q 不是有效的正则：%v", p, err))
		}
		ignore = append(ignore, re)
	}

	out := Output{Status: string(evidence.StatusOK)}
	results := make([]compareResult, 0, len(in.Targets))
	texts := make([][]string, len(in.Targets))
	ok := make([]bool, len(in.Targets))
	targets := make([]string, len(in.Targets))
	for i, tg := range in.Targets {
		env := firstNonEmpty(strings.TrimSpace(tg.Environment), rc.home.Environment)
		targets[i] = inventory.Scope{ProjectID: rc.home.ProjectID, Environment: env}.ResourceRef(tg.HostID)
		there, denied := rc.enter(ctx, env, NameRunCommand, evidence.Evidence{
			Kind: evidence.KindCommand, Title: firstNonEmpty(in.Title, "环境比对"), Query: in.Command, Target: targets[i]})
		if denied != nil {
			out.EvidenceIDs = append(out.EvidenceIDs, denied.EvidenceIDs...)
			results = append(results, compareResult{Target: targets[i], EvidenceID: first(denied.EvidenceIDs), Status: denied.Status, Error: denied.Summary})
			continue
		}
		item, res := there.execCommand(ctx, runCommandInput{HostID: tg.HostID, Command: in.Command, Title: in.Title})
		saved := there.add(item)
		there.done(ctx, NameCompareEnvironments, Output{Status: string(saved.Status)}, tg.HostID+": "+in.Command)
		out.EvidenceIDs = append(out.EvidenceIDs, saved.ID)
		r := compareResult{Target: targets[i], EvidenceID: saved.ID, Status: string(saved.Status), Error: saved.Error}
		if res != nil {
			r.ExitCode = res.ExitCode
			texts[i] = normalizeForCompare(res.Stdout, there.placeholders(tg.HostID), ignore)
			r.Lines, ok[i] = len(texts[i]), true
		}
		results = append(results, r)
	}

	diffs := []compareDiff{}
	var detail strings.Builder
	same, differ, changed := 0, 0, 0
	if ok[0] {
		for i := 1; i < len(texts); i++ {
			if !ok[i] {
				continue
			}
			lines := diffLines(texts[0], texts[i])
			d := compareDiff{Against: targets[i], Same: len(lines) == 0, ChangedLines: len(lines)}
			if d.Same {
				same++
			} else {
				differ++
				changed += len(lines)
				shown := lines
				if len(shown) > maxDiffLinesToModel {
					shown, d.Truncated = shown[:maxDiffLinesToModel], true
				}
				d.Diff = strings.Join(shown, "\n")
				fmt.Fprintf(&detail, "== %s 和 %s ==\n%s\n", targets[0], targets[i], strings.Join(lines, "\n"))
			}
			diffs = append(diffs, d)
		}
	}
	switch {
	case !ok[0]:
		summary.Status, summary.Summary = evidence.StatusError, "基准主机没有执行成功，没法比较"
	case same+differ == 0:
		summary.Status, summary.Summary = evidence.StatusError, "别的主机都没有执行成功，没法比较"
	case differ == 0:
		summary.Status, summary.Summary = evidence.StatusOK, fmt.Sprintf("%d 台主机和基准 %s 完全一致（环境名、主机名、地址已换成占位符）", same, targets[0])
	default:
		summary.Status, summary.Summary = evidence.StatusOK,
			fmt.Sprintf("和基准 %s 比：%d 台一致，%d 台有差异，共 %d 行不同", targets[0], same, differ, changed)
	}
	summary.Target = strings.Join(targets, " ↔ ")
	summary.Detail = truncate(detail.String(), maxDetailForHuman)
	saved := rc.add(summary)
	out.EvidenceIDs = append([]string{saved.ID}, out.EvidenceIDs...)
	out.Status, out.Summary = string(saved.Status), saved.Summary
	out.Data = map[string]any{
		"baseline": targets[0], "results": results, "diffs": diffs,
		"normalized": "比较前把各自的环境 ID、环境名、主机 ID、主机名、地址换成了 <ENV> <ENV_NAME> <HOST> <HOST_NAME> <HOST_ADDR>；- 开头的行只有基准有，+ 开头的行只有这台有",
	}
	return out
}

func first(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

// placeholders 是比较前要换成占位符的词：环境 ID、环境名、主机 ID、主机名、地址（长的先换）。
func (rc *runContext) placeholders(hostID string) [][2]string {
	var out [][2]string
	add := func(word, ph string) {
		if w := strings.TrimSpace(word); len(w) >= 2 {
			out = append(out, [2]string{w, ph})
		}
	}
	if host, err := rc.deps.Inventory.Host(rc.scope, hostID); err == nil {
		add(host.Address, "<HOST_ADDR>")
		add(host.Name, "<HOST_NAME>")
		add(host.ID, "<HOST>")
	}
	if env, err := rc.deps.Inventory.Environment(rc.scope); err == nil {
		add(env.Name, "<ENV_NAME>")
	}
	add(rc.scope.Environment, "<ENV>")
	return out
}

// normalizeForCompare 把输出切成行：去掉行尾空白和空行、换占位符（只换完整的词，dev 不会换掉 device 里的 dev）、去掉要忽略的行。
func normalizeForCompare(text string, words [][2]string, ignore []*regexp.Regexp) []string {
	reps := make([]*regexp.Regexp, len(words))
	for i, w := range words {
		reps[i] = regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(w[0]) + `($|[^A-Za-z0-9_])`)
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if strings.TrimSpace(line) == "" || matchesAny(line, ignore) {
			continue
		}
		for i, re := range reps {
			// 两个相邻的词共用一个分隔符时一次换不全，多换一遍
			for range 2 {
				line = re.ReplaceAllString(line, "${1}"+words[i][1]+"${2}")
			}
		}
		out = append(out, line)
		if len(out) >= maxCompareLines {
			out = append(out, "…（超过 "+fmt.Sprint(maxCompareLines)+" 行，后面没有比较）")
			break
		}
	}
	return out
}

func matchesAny(line string, res []*regexp.Regexp) bool {
	for _, re := range res {
		if re.MatchString(line) {
			return true
		}
	}
	return false
}

// diffLines 逐行比较 a 和 b（最长公共子序列），返回差异：- 只有 a 有，+ 只有 b 有，按出现顺序。一样时为空。
func diffLines(a, b []string) []string {
	// 去掉相同的开头和结尾，中间部分做最长公共子序列
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	x, y := a[start:endA], b[start:endB]
	n, m := len(x), len(y)
	// lcs[i][j] 是 x[i:] 和 y[j:] 的最长公共子序列长度（最多 2000×2000，uint16 够用）
	lcs := make([][]uint16, n+1)
	for i := range lcs {
		lcs[i] = make([]uint16, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && x[i] == y[j]:
			i++
			j++
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, "- "+x[i])
			i++
		default:
			out = append(out, "+ "+y[j])
			j++
		}
	}
	return out
}

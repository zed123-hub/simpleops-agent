package devwork

import (
	"strconv"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// 提示词快照：开发助手起草、修改各阶段时交给 Agent 的提问。
func TestBuildPromptGolden(t *testing.T) {
	all := []string{FocusMonitoring, FocusNetwork, FocusKubernetes, FocusTerraform, FocusAnsible, FocusCloud}
	w := &Work{ID: 7, Name: "新集群网络", Requirement: "  给 demo-shop 新建一个 K8s 集群\n要有监控  ", Platform: "AWS 东京", Focus: all}
	bare := &Work{ID: 8, Name: "作业手顺", Requirement: "写一份重启 nginx 的作业手顺"}
	outline := &Stage{Seq: 1, Name: "概要设计", Kind: KindDoc}
	detail := &Stage{Seq: 2, Name: "详细设计", Kind: KindDoc}
	params := &Stage{Seq: 3, Name: "参数表", Kind: KindParams}
	other := &Stage{Seq: 1, Name: "作业手顺书", Kind: KindDoc}
	tpl := []templateDoc{{ID: 45, Title: "旧集群详细设计", Content: "# 旧集群\n10.0.0.0/16"}, {ID: 46, Title: "x", Path: "/范本/网络.md", Content: "# 网络"}}
	prior := []priorStage{{Seq: 1, Name: "概要设计", Version: 3, Content: "# 概要\n用 EKS"}, {Seq: 2, Name: "详细设计", Version: 1, Content: "# 详细"}}

	cases := map[string]promptInput{
		"devwork-outline-draft": {Work: w, Stage: outline, StageCount: 3, Mode: GenDraft, Instruction: " 多写监控 ",
			Constraints: "- 网段只能用 10.0.0.0/8", Templates: tpl, TargetPath: "开发资料/01-概要设计/网络概要设计"},
		"devwork-detail-base": {Work: w, Stage: detail, StageCount: 3, Mode: GenDraft, Templates: tpl, Prior: prior[:1],
			TargetPath: "开发资料/02-详细设计/网络详细设计", Base: "# 现状\n旧内容", BaseVersion: 4, HasBase: true},
		"devwork-params-base": {Work: w, Stage: params, StageCount: 3, Mode: GenDraft, Prior: prior, Constraints: "- 端口 30000 以上",
			TargetPath: "开发资料/03-参数表/网络参数", Base: "| 分类 | 参数 |", BaseVersion: 2, HasBase: true},
		"devwork-params-new": {Work: bare, Stage: params, StageCount: 2, Mode: GenDraft},
		"devwork-doc-bare":   {Work: bare, Stage: other, StageCount: 2, Mode: GenDraft},
		"devwork-revise": {Work: w, Stage: detail, StageCount: 3, Mode: GenRevise, Instruction: "超时改成 30 秒", Current: "# 详细\n超时 60 秒",
			CurrentVer: 2, Prior: prior[:1], Templates: tpl, Constraints: "- 不许用公网 IP", HasBase: true},
		"devwork-truncated": {Work: bare, Stage: detail, StageCount: 3, Mode: GenDraft,
			Prior:     []priorStage{{Seq: 1, Name: "很长的阶段", Version: 1, Content: strings.Repeat("长", maxPriorChars+5)}, {Seq: 2, Name: "不会附上", Version: 1, Content: "x"}},
			Templates: []templateDoc{{ID: 1, Title: "很长的范本", Content: strings.Repeat("范", maxTemplatesChars+5)}, {ID: 2, Title: "不会附上", Content: "y"}}},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			got := buildPrompt(in)
			// 太长的部分只留开头和结尾，快照不必存几万个字
			got = squeezeRuns(got)
			prompttest.Golden(t, name, got)
		})
	}
}

// squeezeRuns 把连续几百个相同的字缩写成“字×N”。
func squeezeRuns(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i := 0; i < len(r); {
		j := i
		for j < len(r) && r[j] == r[i] {
			j++
		}
		if j-i > 100 {
			b.WriteString(string(r[i]) + "×" + strconv.Itoa(j-i))
		} else {
			b.WriteString(string(r[i:j]))
		}
		i = j
	}
	return b.String()
}

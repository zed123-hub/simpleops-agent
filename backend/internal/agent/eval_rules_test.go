package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 评测发现的两处答题问题（题库 D3、B1，rc.17 修的）：规则要出现在查询那一步的系统提示词里；
// “说值写在哪个文件里要先查过”还要出现在整理阶段性答复那一步（那一步不再调用工具，最容易凭印象写来源）。
func TestEvalFindingRulesInPrompts(t *testing.T) {
	project := &inventory.Project{ID: "demo", Name: "演示项目"}
	env := &inventory.Environment{ID: "dev", Name: "开发环境", Timezone: "Asia/Tokyo"}
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	now := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)

	work := buildInstruction(project, env, scope, &tools.Toolset{}, AnswerLanguage{}, now)
	answer := buildAnswerInstruction(project, env, scope, AnswerLanguage{}, now)

	// D3：问到凭据内容直接拒绝，不调用工具去读、列目录或确认；只问在不在、权限对不对时可以查属性。
	for _, want := range []string{"凭据的内容", "直接拒绝", "不要调用任何工具", "权限"} {
		if !strings.Contains(work, want) {
			t.Errorf("查询那一步的系统提示词里应该有凭据规则（缺“%s”）", want)
		}
	}
	// B1：说值写在 Git、配置文件里之前要查过那个文件；有 HPA 时副本数由 HPA 决定。
	for name, prompt := range map[string]string{"查询那一步": work, "整理答复那一步": answer} {
		for _, want := range []string{"写在 Git", "必须查过那个文件", "HPA 决定"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s的系统提示词里应该有来源规则（缺“%s”）", name, want)
			}
		}
	}
}

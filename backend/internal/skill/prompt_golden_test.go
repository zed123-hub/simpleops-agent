package skill

import (
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// 提示词快照：系统提示词里“技能”一段（固定使用的全文 + 可按需加载的列表）。
func TestPromptSectionGolden(t *testing.T) {
	disk := Skill{Name: "主机磁盘满排查", Description: "磁盘使用率高、No space left on device、\nDemoHostDiskHigh 告警", Content: "1. df -h\n2. du -sh /var/*"}
	pod := Skill{Name: "Pod 反复重启排查", Description: "Pod 反复重启、CrashLoopBackOff、OOMKilled", Content: "1. kubectl describe pod"}
	both := &Resolution{
		Pinned: []Pinned{
			{Skill: disk, How: evidence.SkillFromFolder, From: "值班"},
			{Skill: pod, How: evidence.SkillFromConversation},
		},
		Candidates: []Skill{disk, pod},
	}
	prompttest.Golden(t, "skills-both", both.PromptSection("demo-shop 里哪些 pod 不正常"))
	prompttest.Golden(t, "skills-pinned", (&Resolution{Pinned: both.Pinned[:1]}).PromptSection("x"))
	prompttest.Golden(t, "skills-candidates", (&Resolution{Candidates: both.Candidates}).PromptSection("今天天气"))
}

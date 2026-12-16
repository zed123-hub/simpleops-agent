package main

import (
	"os/exec"
	"strings"
	"testing"
)

// 知识库平台（simpleops-knowledge）是另一个程序，有自己的数据库和网页。Agent 只经 MCP 和知识库平台的公开接口
// 用它（internal/knowledge），所以知识库平台的组装、数据库迁移和网页不能被编进 Agent。
// 这个测试守住这条边界：哪天有人在 Agent 里直接用了这些包，这里会失败，提醒改走 knowledge 包。
func TestAgentDoesNotLinkKnowledgePlatform(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("没有 go 命令，跳过")
	}
	out, err := exec.Command(goBin, "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list 失败：%v", err)
	}
	deps := strings.Fields(string(out))
	for _, forbidden := range []string{"/internal/kbapp", "/internal/kbstore", "/internal/kbwebui"} {
		for _, d := range deps {
			if strings.HasSuffix(d, forbidden) {
				t.Errorf("Agent 编进了知识库平台的包 %s：Agent 要经 internal/knowledge（MCP 和公开接口）用知识库", d)
			}
		}
	}
}

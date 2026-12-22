package chat

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// 提示词快照：对话里拼进提示词的几段（记忆摘要、沿用的资料、知识库提示、附件），逐字和 testdata/prompt-golden/ 比较。
func TestChatPromptGolden(t *testing.T) {
	prompttest.Golden(t, "memory-summary", memoryPrompt("  用户在查 web07 磁盘。\n截至 12-09 10:20 /var 92%。 "))

	loc := time.FixedZone("JST", 9*3600)
	at := time.Date(2026, 12, 9, 1, 20, 0, 0, time.UTC)
	fold := []Message{
		{Role: RoleUser, AskedBy: "alice", Content: "web07 磁盘怎么样？", CreatedAt: at},
		{Role: RoleAssistant, Content: "/var 使用率 **92%** [E1][E2]。", CreatedAt: at.Add(time.Minute)},
		{Role: RoleUser, Content: strings.Repeat("长", foldMessageChars+10), CreatedAt: at.Add(2 * time.Minute)},
	}
	prompttest.Golden(t, "memory-fold-first", foldPrompt("", fold[:2], 800, loc))
	prompttest.Golden(t, "memory-fold-merge", foldPrompt("  旧摘要第一条\n旧摘要第二条 ", fold, 1200, loc))
	prompttest.Golden(t, "memory-fold-system", foldSystemPrompt)

	queried := time.Date(2026, 12, 9, 8, 3, 0, 0, time.UTC)
	kb := evidence.Evidence{ID: "E1", Kind: evidence.KindKnowledge, Title: "知识库：主机清单", Status: evidence.StatusOK,
		Summary: "⚠ 可能过期。第 1 版，主机清单!A3:H22：| web07 | 91% |", Detail: "| 主机名 | 磁盘使用率 |\n| web07 | 91% |", QueriedAt: queried,
		Knowledge: &evidence.KnowledgeRef{DocumentID: 8, VersionNo: 1, ChunkSeq: 1, Path: "/运维手册/主机清单.xlsx"}}
	prom := evidence.Evidence{ID: "E2", Kind: evidence.KindPrometheus, Title: "CPU 使用率", Status: evidence.StatusOK,
		Query: "node_load1", Summary: "最新 33%", QueriedAt: queried}
	doc := evidence.Evidence{ID: "E3", Kind: evidence.KindProductDoc, Title: "SimpleOps 官方文档：MCP 接入", Status: evidence.StatusOK,
		Summary: "v0.8.2 · GitHub", Detail: "在资源管理里选模板。", QueriedAt: queried,
		ProductDoc: &evidence.ProductDocRef{Page: "resources-mcp", Version: "v0.8.2", Source: "online", SourceLabel: "GitHub"}}
	att := evidence.Evidence{ID: "E4", Kind: evidence.KindAttachment, Title: "附件：deploy.sh", Status: evidence.StatusOK,
		Summary: "全文 5 行", Detail: "#!/bin/bash", QueriedAt: queried}
	reply := Message{ID: 4, Role: RoleAssistant, Content: "CPU [E2]，web07 [E1]，文档 [E3]，脚本 [E4]。",
		Sources: &evidence.SourceReport{Items: []evidence.Evidence{kb, prom, doc, att}, Cited: []string{"E2", "E1", "E3", "E4"}}}
	older := Message{ID: 2, Role: RoleAssistant, Content: "web07 [E1]。",
		Sources: &evidence.SourceReport{Items: []evidence.Evidence{kb}, Cited: []string{"E1"}}}
	carried := carryEvidence([]Message{reply, {ID: 3, Role: RoleUser}, older}, evidence.NewRecorder(), loc)
	prompttest.Golden(t, "carried-evidence", carried.Prompt)

	probe := &knowledgeProbe{titles: []string{"值班手册", "主机清单"}}
	prompttest.Golden(t, "knowledge-hint", probe.hint())
	prompttest.Golden(t, "attachment-only-note", attachmentOnlyNote)
}

// attachmentKeys 把附件编号（A12）换成固定的写法，快照不受数据库自增编号影响。
var attachmentKeys = regexp.MustCompile(`\bA\d+\b`)

// promptSection 取出系统提示词里以 heading 开头的一节（到下一个二级标题为止）。
func promptSection(system, heading string) string {
	i := strings.Index(system, heading)
	if i < 0 {
		return ""
	}
	rest := system[i:]
	if j := strings.Index(rest[len(heading):], "\n## "); j >= 0 {
		rest = rest[:len(heading)+j]
	}
	return rest
}

func goldenAttachments(t *testing.T, name, text string) {
	t.Helper()
	text = clockLine.ReplaceAllString(text, "当前时间：（每次不同）")
	prompttest.Golden(t, name, attachmentKeys.ReplaceAllString(text, "A#"))
}

// clockLine 是接在问题后面的当前时间（agent.clockNote），每次运行都不一样，快照里换成固定的字。
var clockLine = regexp.MustCompile(`当前时间：\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}（[^）]*）`)

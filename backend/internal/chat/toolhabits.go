package chat

import (
	"context"
	"log"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/toolhabit"
)

// 本文件是对话服务里“按需带工具说明”的两头（docs/design/29-按需带工具说明.md，rc.12）：
//
//   - 开头（useToolCatalog）：本轮 MCP 工具多时只给模型一份目录，开头带上按过去同类问题学到的工具
//     （固定加载的技能里提到的工具由 tools.UseCatalog 自己加上）；
//   - 结束（learnTools）：记下这次调用了哪些 MCP 工具、答复引用了哪些，下次同类问题开头就带上。
//
// “同类问题”由调用的地方放在 context 里（toolhabit.WithKeys）：故障调查按告警名、任务按任务；网页对话没有，
// 只用这个环境里全部回答的记录。

// useToolCatalog 在本轮 MCP 工具超过设置的数量时启用工具目录。
func (s *Service) useToolCatalog(ctx context.Context, conversationID uint, scope inventory.Scope, ts *tools.Toolset) {
	opts := s.opts.ToolCatalog
	candidates := ts.MCPToolNames()
	if opts.Over <= 0 || len(candidates) <= opts.Over {
		return
	}
	var preload []evidence.ToolUse
	if s.opts.Habits != nil {
		picks, err := s.opts.Habits.Pick(ctx, scope, toolhabit.KeysFrom(ctx), candidates, opts.Preload)
		if err != nil {
			log.Printf("会话 #%d：读工具使用记录失败（这次开头不按记录预选）：%v", conversationID, err)
		}
		preload = picks
	}
	if !ts.UseCatalog(opts.Over, preload) {
		return
	}
	names := make([]string, 0, len(ts.Preloaded))
	for _, p := range ts.Preloaded {
		names = append(names, p.Name)
	}
	log.Printf("会话 #%d：接了 %d 个 MCP 工具，只给目录；开头带完整说明的 %d 个：%s",
		conversationID, len(candidates), len(names), strings.Join(names, "、"))
}

// learnTools 在回答保存后记下用了哪些 MCP 工具。出错、停止的回答，和程序直接列出结果的阶段性答复（每条都带编号，
// 算不上“答复引用了”）不记。只是记录，失败了写日志，不影响回答。
func (s *Service) learnTools(ctx context.Context, scope inventory.Scope, ts *tools.Toolset, reply *Message, runErr error) {
	if s.opts.Habits == nil || ts == nil || reply == nil || runErr != nil || reply.Error != "" || reply.Stopped ||
		agent.IsListedAnswer(reply.Content) {
		return
	}
	mcp := map[string]bool{}
	for _, name := range ts.MCPToolNames() {
		mcp[name] = true
	}
	if len(mcp) == 0 {
		return
	}
	cited := map[string]bool{}
	if reply.Sources != nil {
		for _, id := range reply.Sources.Cited {
			cited[id] = true
		}
	}
	var o toolhabit.Outcome
	for _, step := range reply.Steps {
		if !mcp[step.Tool] {
			continue
		}
		o.Called = append(o.Called, step.Tool)
		for _, id := range step.EvidenceIDs {
			if cited[id] {
				o.Cited = append(o.Cited, step.Tool)
				break
			}
		}
	}
	for _, p := range ts.Preloaded {
		if p.How == evidence.ToolFromLearned {
			o.Preloaded = append(o.Preloaded, p.Name)
		}
	}
	if err := s.opts.Habits.Learn(context.WithoutCancel(ctx), scope, toolhabit.KeysFrom(ctx), o); err != nil {
		log.Printf("会话 #%d：记工具使用记录失败：%v", reply.ConversationID, err)
	}
}

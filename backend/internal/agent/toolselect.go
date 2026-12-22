package agent

import (
	"context"
	"sync"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
)

// toolSelector 在每次调用模型前，按本轮的工具目录（tools/catalog.go）筛掉还只在目录里的工具说明：
// 交给模型的只有内置工具、开头预选的 MCP 工具和模型已经用 load_tools 加载的。
//
// 模型没先加载、直接调用了目录里的工具时，Eino 的工具节点照样执行（全部工具都注册了）；
// 这里把它标成已加载，下一次调用带上完整说明，参数不对时模型能看着改。
//
// Eino 把改过的 state.ToolInfos 留到下一次调用，所以这里自己记着完整的工具说明（第一次见到的全部），
// 每次都从完整的筛：加载了的工具能加回来，顺序和完整列表一致。
type toolSelector struct {
	*adk.BaseChatModelAgentMiddleware
	ts *tools.Toolset

	mu  sync.Mutex
	all []*schema.ToolInfo // 见过的全部工具说明，按第一次见到的顺序
}

// newToolSelector 在本轮启用了工具目录时返回筛选器，否则返回 nil。
func newToolSelector(ts *tools.Toolset) *toolSelector {
	if !ts.CatalogActive() {
		return nil
	}
	return &toolSelector{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, ts: ts}
}

// BeforeModelRewriteState 筛工具说明。
func (s *toolSelector) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	for _, m := range state.Messages {
		if m != nil && m.Role == schema.Assistant {
			for _, call := range m.ToolCalls {
				s.ts.MarkLoaded(call.Function.Name)
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	known := make(map[string]bool, len(s.all))
	for _, info := range s.all {
		known[info.Name] = true
	}
	for _, info := range state.ToolInfos {
		if info != nil && !known[info.Name] {
			known[info.Name] = true
			s.all = append(s.all, info)
		}
	}
	kept := make([]*schema.ToolInfo, 0, len(s.all))
	for _, info := range s.all {
		if s.ts.Sent(info.Name) {
			kept = append(kept, info)
		}
	}
	state.ToolInfos = kept
	return ctx, state, nil
}

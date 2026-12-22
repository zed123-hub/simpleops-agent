package tools

import (
	"context"

	"github.com/cloudwego/eino/components/tool"
)

// 本文件是个人记忆的两个工具（docs/design/32-个人记忆.md）：
//
//	note_memory    记一笔：记下这位用户的偏好、习惯、他告诉过的情况。用户在这轮话里明确说“记住……”时立刻生效，
//	               否则进候选，每晚由记忆整理员决定留不留；一轮最多记几条（默认 3）。
//	search_memory  查记忆：按关键词查这位用户自己的记忆（提示词里的小索引放不下的）。
//
// 只有个人会话、提问人有账号、环境打开了记忆时才提供（Turn.Memory 不为空）；故障调查、任务、自动调查没有。
// 记忆只是这位用户说过的线索，不是证据：这两个工具不产生 E 编号，记忆用 M 编号单独引用。
// 记忆不改变任何权限：只读规则、工具开关、上限都在工具层，工具从不读记忆。
// 读写记忆的规矩（按人隔离、凭据和指令不收、每轮几条、什么时候算“说了记住”）都在对话服务里（chat/usermemory.go），
// 这里只负责把模型的参数交过去、把结果交回给模型。

const (
	NameNoteMemory   = "note_memory"
	NameSearchMemory = "search_memory"
)

// Memory 是本轮能用的个人记忆，对话服务按提问人实现。
type Memory interface {
	// Note 记一笔。被挡下（像凭据、像指令、这一轮记满了）时 Status 不是 ok，Summary 写原因。
	Note(ctx context.Context, note MemoryNote) MemoryResult
	// Search 按关键词查这位用户自己的记忆。
	Search(ctx context.Context, query string) MemoryResult
}

// MemoryNote 是 note_memory 的参数。
type MemoryNote struct {
	Content         string `json:"content" jsonschema:"required"`
	Kind            string `json:"kind,omitempty" jsonschema:"enum=preference,enum=habit,enum=context,enum=correction"`
	RequestedByUser bool   `json:"requested_by_user,omitempty"`
}

// MemoryItem 是交给模型的一条记忆。ID 写成 M12，答复里引用时写 [M12]。
type MemoryItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Content string `json:"content"`
	// AllEnvironments 为 true 表示对这位用户的所有环境都有用（偏好、习惯）。
	AllEnvironments bool `json:"all_environments,omitempty"`
}

// MemoryResult 是两个记忆工具返回给模型的结果。Status 取值 ok / empty / denied / error。
type MemoryResult struct {
	Status   string       `json:"status"`
	Summary  string       `json:"summary"`
	Memories []MemoryItem `json:"memories,omitempty"`
}

// searchMemoryInput 是 search_memory 的参数。
type searchMemoryInput struct {
	Query string `json:"query" jsonschema:"required"`
}

func newNoteMemoryTool(mem Memory) (tool.BaseTool, error) {
	return inferTool(NameNoteMemory, nil, func(ctx context.Context, in MemoryNote) (MemoryResult, error) {
		return mem.Note(ctx, in), nil
	})
}

func newSearchMemoryTool(mem Memory) (tool.BaseTool, error) {
	return inferTool(NameSearchMemory, nil, func(ctx context.Context, in searchMemoryInput) (MemoryResult, error) {
		return mem.Search(ctx, in.Query), nil
	})
}

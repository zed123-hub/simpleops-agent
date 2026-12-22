package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"strings"
	"sync"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 本文件处理模型调错工具的情况：写了不存在的工具名，或者参数不是合法的 JSON（小模型、输出被截断时常见）。
//
// Eino 默认把这两种都当成运行出错，整轮回答就此中断，前面查到的全白费。这里改成当作这一次工具调用的结果告诉模型，
// 它看到以后多半会改对再调，或者换个工具；连着 maxWrongRounds 轮都改不过来才停（wrongCallStopper）。
// 参数类型对不上由各工具自己处理（tools/describe.go）。
//
// 工具自己出错（返回错误、程序崩溃）也一样：只算这一次没查成（toolFailures），不结束整轮。

// 对不存在的工具，Eino 只把处理结果交给模型，不推“工具有结果了”的事件，所以主管和子 Agent 的循环看到这样的调用时
// 自己把步骤（运行记录）标成没有执行（missingTool），不然页面上那一步会一直转圈。

// maxListedTools 是提示“可以用的工具”时最多列几个名字：接的 MCP 工具多时全列出来太长。
const maxListedTools = 40

// unknownToolHandler 生成“模型调了不存在的工具”时的处理：把能用的工具名告诉它，名字像的排在前面。
func unknownToolHandler(ctx context.Context, list []tool.BaseTool, ts *tools.Toolset) func(context.Context, string, string) (string, error) {
	infos := toolInfos(ctx, list)
	return func(_ context.Context, name, _ string) (string, error) {
		log.Printf("模型调了不存在的工具 %s，已提醒它换一个", name)
		var names []string
		for _, info := range infos {
			if ts.Sent(info.Name) { // 还只在目录里的不列，下面另外提一句
				names = append(names, info.Name)
			}
		}
		notice := fmt.Sprintf("没有 %s 这个工具，这次没有执行。只能用 available 里列出的工具，名字要一字不差。", name)
		if ts.CatalogActive() {
			notice += "其他 MCP 工具在工具目录里，先用 load_tools 加载。"
		}
		listed := similarFirst(names, name)
		if len(listed) > maxListedTools {
			listed = listed[:maxListedTools]
		}
		out := missingTool(name)
		out.Data = map[string]any{"notice": notice, "available": listed}
		return jsonText(out), nil
	}
}

// toolNames 列出一组工具的名字。
func toolNames(ctx context.Context, list []tool.BaseTool) map[string]bool {
	names := map[string]bool{}
	for _, info := range toolInfos(ctx, list) {
		names[info.Name] = true
	}
	return names
}

// missingTool 是调了不存在的工具时，步骤和运行记录里写的结果。
func missingTool(name string) tools.Output {
	return tools.Output{EvidenceIDs: []string{}, Status: string(evidence.StatusDenied), Summary: fmt.Sprintf("没有 %s 这个工具，没有执行", name)}
}

// toolFailures 把工具自己的错误（返回错误、panic）变成这一次的结果告诉模型，主管和子 Agent 都套。工具一般自己处理查询失败，
// 走到这里的是没料到的错：Eino 会因此中断整轮，前面查到的、别的子 Agent 正在查的全白费（真遇到过：主管查的一个比例是 NaN，
// 三个子 Agent 跟着全停）。整轮已经停了、卡片没人回答要收尾的，照常返回错误。
func toolFailures() compose.ToolMiddleware {
	return compose.ToolMiddleware{Invokable: func(next compose.InvokableToolEndpoint) compose.InvokableToolEndpoint {
		return func(ctx context.Context, in *compose.ToolInput) (out *compose.ToolOutput, err error) {
			defer func() {
				if r := recover(); r != nil {
					what, _ := sensitive.MaskSecrets(fmt.Sprint(r))
					log.Printf("工具 %s 程序出错（panic）：%s\n%s", in.Name, what, debug.Stack())
					out, err = failedTool(in.Name, "程序内部出错"), nil
				}
			}()
			out, err = next(ctx, in)
			if err == nil || ctx.Err() != nil || errors.Is(err, errCardTimeout) {
				return out, err
			}
			reason, _ := sensitive.MaskSecrets(err.Error()) // 先打码再截短：截在密码中间就认不出来了
			log.Printf("工具 %s 出错，这一次按没查成处理：%s", in.Name, reason)
			return failedTool(in.Name, truncateRunes(oneLine(reason), 300)), nil
		}
	}}
}

// failedTool 是工具自己出错时交给模型的结果。
func failedTool(name, reason string) *compose.ToolOutput {
	return &compose.ToolOutput{Result: jsonText(tools.Output{EvidenceIDs: []string{}, Status: string(evidence.StatusError),
		Summary: "SimpleOps 处理这个工具时出错，这次没有查成",
		Data: map[string]string{"error": reason,
			"notice": "这次没有查到结果，不是被查的系统有问题。换个参数或换个工具再查；还是不行就在答复里写明 " + name + " 没有查成。"}})}
}

// maxWrongRounds 是连续几轮一个工具都没叫对就停下来。告诉它哪里错了还改不过来，多半是这个模型不会用工具；
// 有人看着的网页回答不限轮数，不停的话会一直转下去、一直花 token。
const maxWrongRounds = 5

// errWrongCalls 表示模型连着 maxWrongRounds 轮都没叫对工具，不再调用它。
var errWrongCalls = errors.New("连续叫错工具")

// wrongCallStopper 数模型连着几轮一个工具都没叫对（工具不存在，或者参数写坏了），到 maxWrongRounds 就不让再调用模型，
// 由 Runner 收尾。中间叫对一次就重新数。一轮回答用一个。
type wrongCallStopper struct {
	*adk.BaseChatModelAgentMiddleware
	existing map[string]bool // 有哪些工具

	mu     sync.Mutex
	rounds int
	last   string // 最后一次叫的工具
}

func newWrongCallStopper(existing map[string]bool) *wrongCallStopper {
	return &wrongCallStopper{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}, existing: existing}
}

// BeforeModelRewriteState 在调用模型前检查：叫错的轮数到了就返回 errWrongCalls。
func (w *wrongCallStopper) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rounds >= maxWrongRounds {
		return ctx, state, errWrongCalls
	}
	return ctx, state, nil
}

// AfterModelRewriteState 看模型刚输出的那条（最后一条）里的工具叫对了没有。
func (w *wrongCallStopper) AfterModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	if n := len(state.Messages); n > 0 && state.Messages[n-1] != nil {
		msg := state.Messages[n-1]
		w.mu.Lock()
		if w.allWrong(msg) {
			w.rounds++
			w.last = msg.ToolCalls[0].Function.Name
		} else {
			w.rounds = 0
		}
		w.mu.Unlock()
	}
	return ctx, state, nil
}

// allWrong 判断一次输出里的工具是不是全都叫错了。没写参数不算叫错：有的工具本来就不要参数，模型会留空。
func (w *wrongCallStopper) allWrong(msg *schema.Message) bool {
	for _, call := range msg.ToolCalls {
		args := call.Function.Arguments
		if w.existing[call.Function.Name] && (strings.TrimSpace(args) == "" || validArguments(args)) {
			return false
		}
	}
	return len(msg.ToolCalls) > 0
}

// explain 是什么都没查到就停下时给人看的原因。
func (w *wrongCallStopper) explain() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return &ExplainedError{
		Reason: fmt.Sprintf("模型连续 %d 次都没叫对工具（最后一次叫的是 %s），已经停下", maxWrongRounds, w.last),
		Advice: "可以再问一次；还是这样的话，换一个工具用得好的模型",
	}
}

// similarFirst 把和 name 有相同单词的工具名排在前面（例如 prometheus_query 和 query_prometheus），其余保持原来的顺序。
func similarFirst(names []string, name string) []string {
	words := map[string]bool{}
	for _, w := range toolWords(name) {
		words[w] = true
	}
	score := func(candidate string) int {
		n := 0
		for _, w := range toolWords(candidate) {
			if words[w] {
				n++
			}
		}
		return n
	}
	out := append([]string(nil), names...)
	sort.SliceStable(out, func(i, j int) bool { return score(out[i]) > score(out[j]) })
	return out
}

func toolWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '_' || r == '-' || r == '.' || r == ':' || r == ' ' })
}

// argsFixer 在每次调用模型前，把历史里不是合法 JSON 的工具参数换成 {}。
//
// 模型看工具结果就知道上一次参数写错了，不需要原文；而不少服务（例如 vLLM 的对话模板）会解析历史里的工具参数，
// 解析不了就拒绝整个请求，一次写错会让后面每次调用都失败。
type argsFixer struct {
	*adk.BaseChatModelAgentMiddleware
}

func newArgsFixer() adk.ChatModelAgentMiddleware {
	return &argsFixer{BaseChatModelAgentMiddleware: &adk.BaseChatModelAgentMiddleware{}}
}

// BeforeModelRewriteState 换掉写坏的参数。只复制要改的消息：原消息可能被别处引用。
func (*argsFixer) BeforeModelRewriteState(ctx context.Context, state *adk.ChatModelAgentState,
	_ *adk.ModelContext) (context.Context, *adk.ChatModelAgentState, error) {
	var messages []*schema.Message
	for i, m := range state.Messages {
		if m == nil || !hasBadArguments(m) {
			continue
		}
		fixed := *m
		fixed.ToolCalls = append([]schema.ToolCall(nil), m.ToolCalls...)
		for j := range fixed.ToolCalls {
			if !validArguments(fixed.ToolCalls[j].Function.Arguments) {
				fixed.ToolCalls[j].Function.Arguments = "{}"
			}
		}
		if messages == nil {
			messages = append([]*schema.Message(nil), state.Messages...)
		}
		messages[i] = &fixed
	}
	if messages == nil {
		return ctx, state, nil
	}
	next := *state
	next.Messages = messages
	return ctx, &next, nil
}

func hasBadArguments(m *schema.Message) bool {
	for _, call := range m.ToolCalls {
		if !validArguments(call.Function.Arguments) {
			return true
		}
	}
	return false
}

// validArguments 判断工具参数是不是一个 JSON 对象。
func validArguments(arguments string) bool {
	var v map[string]json.RawMessage
	return json.Unmarshal([]byte(arguments), &v) == nil && v != nil
}

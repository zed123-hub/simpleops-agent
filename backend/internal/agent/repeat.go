package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"

	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 本文件是“重复调用检测”：模型偶尔会陷进死循环，用完全相同的参数一遍遍调同一个工具，白白烧 token。
//
// 做法：同一个工具用完全相同的参数连续调用到第 repeatLimit 次时，这次不再执行，
// 工具结果换成一句提醒（“结果不会变，请换个思路”）。不中断回答：模型看到提醒后多半会换参数、换工具，或者直接作答。
// 换了参数、换了工具就重新数。
//
// 为什么不执行：工具都是只读查询，几秒之内同样的参数查出来的结果和前两次一样，执行了也只是多一份一样的结果。
// 有人看着的会话，人随时可以停止；没人看着时还有轮数上限兜底（见 Limits）。

// repeatLimit 是连续第几次相同调用时不再执行。
const repeatLimit = 3

// repeatGuard 记着本轮上一次工具调用（工具名 + 规范化以后的参数）和它连续出现了几次。一轮回答用一个。
type repeatGuard struct {
	mu    sync.Mutex
	last  string
	count int
}

// observe 记下一次调用，返回它是连续第几次（第一次是 1）。
func (g *repeatGuard) observe(name, arguments string) int {
	key := name + "\x00" + canonicalArguments(arguments)
	g.mu.Lock()
	defer g.mu.Unlock()
	if key == g.last {
		g.count++
	} else {
		g.last, g.count = key, 1
	}
	return g.count
}

// canonicalArguments 把参数 JSON 规范化（键排序、去掉空白），这样只是键的顺序、空格不同也算同样的参数。
// 不是合法的 JSON 时按去掉首尾空白的原文比较。
func canonicalArguments(arguments string) string {
	// 用 UseNumber 保留数字原文：按 float64 解析时 9007199254740993 和 9007199254740992 会变成同一个数，
	// 查询缓存的键就分不开两个不同的参数了。
	var v any
	dec := json.NewDecoder(strings.NewReader(arguments))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil || dec.More() {
		return strings.TrimSpace(arguments)
	}
	out, err := json.Marshal(v) // encoding/json 输出对象时按键排序
	if err != nil {
		return strings.TrimSpace(arguments)
	}
	return string(out)
}

// repeatGuardTool 是套了重复调用检测的工具。
type repeatGuardTool struct {
	tool.InvokableTool
	name  string
	guard *repeatGuard
}

// InvokableRun 连续第 repeatLimit 次以上的相同调用不执行，返回提醒；其余照常执行。
func (t *repeatGuardTool) InvokableRun(ctx context.Context, arguments string, opts ...tool.Option) (string, error) {
	if n := t.guard.observe(t.name, arguments); n >= repeatLimit {
		log.Printf("模型连续第 %d 次用同样的参数调用 %s，这次没有执行，提醒它换个思路", n, t.name)
		return repeatedCallResult(t.name, n), nil
	}
	return t.InvokableTool.InvokableRun(ctx, arguments, opts...)
}

// repeatedCallResult 是没有执行的那次调用的工具结果：状态记成“已拒绝执行”，页面的步骤里能看到原因。
func repeatedCallResult(name string, n int) string {
	out, _ := json.Marshal(tools.Output{
		EvidenceIDs: []string{},
		Status:      string(evidence.StatusDenied),
		Summary:     fmt.Sprintf("和前面连续 %d 次的调用完全相同，没有再执行", n-1),
		Data: map[string]string{
			"notice": fmt.Sprintf("这是连续第 %d 次用完全相同的参数调用 %s，结果不会和前几次不同，所以这次没有执行。"+
				"请换个思路：换参数或换工具查别的方面，或者根据已经查到的结果直接作答。", n, name),
		},
	})
	return string(out)
}

// guardRepeats 给本轮的工具都套上同一个重复调用检测。拿不到名字的工具原样保留。
func guardRepeats(ctx context.Context, list []tool.BaseTool) []tool.BaseTool {
	guard := &repeatGuard{}
	out := make([]tool.BaseTool, len(list))
	for i, bt := range list {
		out[i] = bt
		invokable, ok := bt.(tool.InvokableTool)
		if !ok {
			continue
		}
		info, err := bt.Info(ctx)
		if err != nil || info == nil {
			continue
		}
		out[i] = &repeatGuardTool{InvokableTool: invokable, name: info.Name, guard: guard}
	}
	return out
}

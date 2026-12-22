package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// catalogInventory 登记了一个 MCP 接入（假服务的 get_alerts、failing_query 两个工具）。
const catalogInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo", "hosts": [], "middlewares": [],
    "mcp_servers": [{"id": "monitor-mcp", "name": "监控 MCP", "transport": "stdio", "command": "/bin/fake",
      "allowed_tools": ["get_alerts", "failing_query"]}]
  }]}]
}`

// catalogModel 记下每次调用带了哪些工具说明，并按脚本走：第一次加载 get_alerts（同一步还查了资源登记），
// 第二次调用 get_alerts，第三次写答复。
type catalogModel struct {
	mu    sync.Mutex
	tools [][]string // 每次调用带的工具名
	sizes []int      // 每次调用带的工具说明的估算量
}

func (m *catalogModel) next(input []*schema.Message, opts []model.Option) *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	infos := model.GetCommonOptions(nil, opts...).Tools
	var names []string
	for _, info := range infos {
		names = append(names, info.Name)
	}
	m.tools = append(m.tools, names)
	m.sizes = append(m.sizes, estimateTools(infos))
	call := func(id, name, args string) schema.ToolCall {
		return schema.ToolCall{ID: id, Function: schema.FunctionCall{Name: name, Arguments: args}}
	}
	var msg *schema.Message
	switch len(m.tools) {
	case 1:
		msg = schema.AssistantMessage("", []schema.ToolCall{
			call("c1", tools.NameLoadTools, `{"names":["mcp_monitor-mcp__get_alerts"]}`),
			call("c2", tools.NameListResources, `{}`),
		})
	case 2: // 加载过的 get_alerts，加上没加载、照目录直接调用的 failing_query
		msg = schema.AssistantMessage("", []schema.ToolCall{
			call("c3", "mcp_monitor-mcp__get_alerts", `{}`),
			call("c4", "mcp_monitor-mcp__failing_query", `{}`),
		})
	default:
		msg = schema.AssistantMessage("现在有 2 条告警 [E2]。", nil)
	}
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 1000, CompletionTokens: 50}}
	return msg
}

func (m *catalogModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.next(input, opts), nil
}

func (m *catalogModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{m.next(input, opts)}), nil
}

func (m *catalogModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

// 启用目录时：第一次调用只带内置工具和 load_tools（目录写在系统提示词里），加载以后下一次才带上那个 MCP 工具，
// 没加载的一直不带；系统提示词里有目录。
func TestCatalogSendsOnlyLoadedTools(t *testing.T) {
	inv, err := inventory.Parse([]byte(catalogInventory))
	if err != nil {
		t.Fatal(err)
	}
	manager := mcpclient.NewManager("test", (&mcptest.Fake{}).Dialer())
	t.Cleanup(manager.Close)
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	ts, err := tools.Build(context.Background(), tools.Deps{Inventory: inv, MCP: manager},
		tools.Turn{Scope: scope, Recorder: evidence.NewRecorder()})
	if err != nil {
		t.Fatal(err)
	}
	if !ts.UseCatalog(1, nil) {
		t.Fatal("应启用目录")
	}
	project, err := inv.Project(scope.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	env, err := inv.Environment(scope)
	if err != nil {
		t.Fatal(err)
	}
	m := &catalogModel{}
	res, err := NewRunner(nil, true).Run(context.Background(), TurnInput{
		Project: project, Env: env, Scope: scope, Question: "现在有哪些告警？", Tools: ts,
		Model: ModelChoice{Name: "测试模型", Model: m},
	}, (&sinkLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.tools) != 3 || !strings.Contains(res.Answer, "2 条告警") {
		t.Fatalf("应调用三次模型并给出答复：%d 次，%q", len(m.tools), res.Answer)
	}
	has := func(call int, name string) bool {
		for _, n := range m.tools[call] {
			if n == name {
				return true
			}
		}
		return false
	}
	const get, failing = "mcp_monitor-mcp__get_alerts", "mcp_monitor-mcp__failing_query"
	if has(0, get) || has(0, failing) || !has(0, tools.NameLoadTools) || !has(0, tools.NameListResources) {
		t.Fatalf("第一次只带内置工具和 load_tools：%v", m.tools[0])
	}
	if !has(1, get) || has(1, failing) {
		t.Fatalf("第 2 次应带上加载了的 get_alerts、不带没加载的：%v", m.tools[1])
	}
	if !has(2, get) || !has(2, failing) {
		t.Fatalf("直接调用过的 failing_query 下一次也带上完整说明：%v", m.tools[2])
	}
	steps := map[string]string{}
	for _, st := range res.Steps {
		steps[st.Tool] = st.Status
	}
	if steps[failing] != "error" || steps[get] != "ok" {
		t.Fatalf("没加载就直接调用的工具也照样执行（假服务的 failing_query 总是返回错误）：%v", steps)
	}
	if m.sizes[1] <= m.sizes[0] {
		t.Fatalf("加载以后带的工具说明应变多：%v", m.sizes)
	}
	instruction := buildInstruction(project, env, scope, ts, AnswerLanguage{}, time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC))
	if !strings.Contains(instruction, "## 按需加载的工具") || !strings.Contains(instruction, "- "+failing+"：总是失败") {
		t.Fatalf("系统提示词里应有目录：\n%s", instruction)
	}
	if got := fmt.Sprint(ts.Loaded()); got != "["+get+" "+failing+"]" {
		t.Fatalf("应记下加载了 get_alerts：%s", got)
	}
}

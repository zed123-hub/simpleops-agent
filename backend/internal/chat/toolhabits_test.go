package chat

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient/mcptest"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/toolhabit"
)

const getAlertsTool = "mcp_monitor-mcp__get_alerts"

// alertsModel 每轮都先调用 get_alerts（没加载也照目录直接调用），拿到结果后写答复并引用 [E1]。
// 记下每轮第一次调用模型时带了哪些工具说明。
type alertsModel struct {
	mu    sync.Mutex
	first [][]string
}

func (m *alertsModel) next(input []*schema.Message, opts []model.Option) *schema.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	var msg *schema.Message
	if last := input[len(input)-1]; last.Role == schema.Tool {
		msg = schema.AssistantMessage("现在有 2 条告警 [E1]。", nil)
	} else {
		var names []string
		for _, info := range model.GetCommonOptions(nil, opts...).Tools {
			names = append(names, info.Name)
		}
		m.first = append(m.first, names)
		msg = schema.AssistantMessage("", []schema.ToolCall{{ID: "c1", Function: schema.FunctionCall{Name: getAlertsTool, Arguments: `{}`}}})
	}
	msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{PromptTokens: 500, CompletionTokens: 20}}
	return msg
}

func (m *alertsModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	return m.next(input, opts), nil
}

func (m *alertsModel) Stream(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	return schema.StreamReaderFromArray([]*schema.Message{m.next(input, opts)}), nil
}

func (m *alertsModel) WithTools([]*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *alertsModel) sentAtStart(turn int, name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.first[turn] {
		if n == name {
			return true
		}
	}
	return false
}

// 同一个告警第一次调查时 get_alerts 只在目录里（模型直接调用了它）；答复引用了它的结果，
// 第二次调查一开头就带上它的完整说明，来源里写明是按以前的调查学到的。
func TestIncidentLearnsWhichToolsToPreload(t *testing.T) {
	inv, err := inventory.Parse([]byte(`{
	  "version": 1,
	  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
	    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo", "hosts": [], "middlewares": [],
	    "mcp_servers": [{"id": "monitor-mcp", "name": "监控 MCP", "transport": "stdio", "command": "/bin/fake",
	      "allowed_tools": ["get_alerts", "failing_query"]}]
	  }]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	manager := mcpclient.NewManager("test", (&mcptest.Fake{}).Dialer())
	t.Cleanup(manager.Close)
	m := &alertsModel{}
	runner := agent.NewRunner(agent.FixedModel(m, "alerts"), true)
	s := NewService(db, inv, runner, tools.Deps{Inventory: inv, MCP: manager}, Options{
		ToolCatalog: ToolCatalogOptions{Over: 1, Preload: 8},
		Habits:      toolhabit.New(db),
	}, agent.Limits{}, Settings{})
	scope := inventory.Scope{ProjectID: "demo", Environment: "dev"}
	ctx := toolhabit.WithKeys(context.Background(), toolhabit.AlertKey("HighCPU"))
	limits := agent.Limits{MaxIterations: 5, MaxTokens: 100000}

	investigate := func() *Message {
		t.Helper()
		conv, err := s.CreateIncidentConversation(ctx, scope, "故障 #1：HighCPU")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := s.AskWithLimits(ctx, conv.ID, "【告警自动调查】HighCPU", nil, limits)
		if err != nil || reply.Error != "" {
			t.Fatalf("调查失败：%v %s", err, reply.Error)
		}
		return reply
	}

	first := investigate()
	if m.sentAtStart(0, getAlertsTool) {
		t.Fatal("第一次调查还没有记录，get_alerts 应只在目录里")
	}
	if uses := first.Sources.Tools; len(uses) != 1 || uses[0].Name != getAlertsTool || uses[0].How != evidence.ToolFromLoaded {
		t.Fatalf("第一次的来源里应写着 get_alerts 是查的过程中加载的：%+v", first.Sources.Tools)
	}

	second := investigate()
	if !m.sentAtStart(1, getAlertsTool) {
		t.Fatalf("第二次调查一开头就该带上 get_alerts：%v", m.first[1])
	}
	uses := second.Sources.Tools
	if len(uses) != 1 || uses[0].How != evidence.ToolFromLearned || !strings.Contains(uses[0].Why, "同类告警以前的调查引用过 1 次") {
		t.Fatalf("来源里应写明是按以前的调查学到的：%+v", uses)
	}
}

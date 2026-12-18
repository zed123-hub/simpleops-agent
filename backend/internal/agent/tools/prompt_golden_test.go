package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// 提示词快照：每个内置工具交给模型的名字、说明和参数说明（JSON Schema），逐字和 testdata/prompt-golden/ 比较。
func TestToolInfoGolden(t *testing.T) {
	ctx := context.Background()
	rc := &runContext{deps: Deps{VendorDocs: newTestVendorDocs(t, vendordocs.Settings{Enabled: true})}}
	must := func(tl tool.BaseTool, err error) tool.BaseTool {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return tl
	}
	all := []tool.BaseTool{
		must(newListResourcesTool(rc)),
		must(newQueryPrometheusTool(rc)),
		must(newQueryLogsTool(rc)),
		must(newRunCommandTool(rc)),
		must(newSearchKnowledgeTool(rc)),
		must(newReadSimpleOpsDocsTool(rc)),
		must(newLookupVendorDocsTool(rc)),
		must(newCompareEnvironmentsTool(rc)),
		newLoadSkillTool(rc, []SkillDoc{{ID: 1, Name: "主机磁盘满排查"}, {ID: 2, Name: "Pod 反复重启排查"}}),
		newReadAttachmentTool(rc, []AttachmentDoc{{ID: 12, Name: "deploy.sh"}, {ID: 13, Name: "值班手册.docx"}}),
		&mcpTool{name: "mcp_gmcp__search_dashboards", server: inventory.MCPServer{ID: "gmcp", Name: "Grafana MCP"},
			tool: &mcp.Tool{Name: "search_dashboards", Description: strings.Repeat("查看板。", 300),
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}}},
	}
	for _, tl := range all {
		info, err := tl.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		params, err := info.ParamsOneOf.ToJSONSchema()
		if err != nil {
			t.Fatal(err)
		}
		schemaJSON, err := json.MarshalIndent(params, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		prompttest.Golden(t, "tool-"+info.Name, info.Name+"\n\n"+info.Desc+"\n\n"+string(schemaJSON)+"\n")
	}
}

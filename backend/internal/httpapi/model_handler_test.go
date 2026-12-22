package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/llm"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
)

// 多个模型的增删、设默认、会话选模型、用量统计接口。模型都用演示模型，不连外部服务。
func TestModelProfileAndUsageEndpoints(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	models, err := llm.NewService(ctx, db, &config.Config{DataDir: dir, Model: config.ModelConfig{Provider: "demo", TimeoutSeconds: 5}})
	if err != nil {
		t.Fatal(err)
	}
	usages := usage.NewService(db)
	chatService := chat.NewService(db, inv, agent.NewRunner(models, false), tools.Deps{Inventory: inv}, chat.Options{}, agent.Limits{},
		chat.Settings{Usage: usages})
	router := NewRouter(&Handlers{Inventory: inv, Chat: chatService, Models: models, Usage: usages})

	// 第一次启动导入了配置文件里的模型（演示模型），它是默认。
	_, out := call(t, router, http.MethodGet, "/api/v1/model/profiles", "")
	if list := out["profiles"].([]any); len(list) != 1 || list[0].(map[string]any)["is_default"] != true {
		t.Fatalf("应有一个默认模型：%v", out)
	}

	// 新增第二个，设为默认；返回里不能有 key。
	code, created := call(t, router, http.MethodPost, "/api/v1/model/profiles", `{"name":"备用演示","provider":"demo","make_default":true}`)
	if code != http.StatusCreated || created["is_default"] != true || created["display_name"] != "备用演示" {
		t.Fatalf("新增模型：%d %v", code, created)
	}
	if _, has := created["api_key"]; has {
		t.Fatal("接口不能返回 key")
	}
	secondID := jsonID(created)

	// 查询模型：设一个、只能有一个；取消后都不是。不存在的模型 404。
	code, out = call(t, router, http.MethodPut, "/api/v1/model/profiles/"+secondID+"/query", "")
	queries := 0
	for _, p := range out["profiles"].([]any) {
		if p.(map[string]any)["is_query"] == true {
			queries++
		}
	}
	if code != http.StatusOK || queries != 1 {
		t.Fatalf("设查询模型：%d %v", code, out)
	}
	code, out = call(t, router, http.MethodDelete, "/api/v1/model/query", "")
	for _, p := range out["profiles"].([]any) {
		if code != http.StatusOK || p.(map[string]any)["is_query"] == true {
			t.Fatalf("取消查询模型：%d %v", code, out)
		}
	}
	if code, _ := call(t, router, http.MethodPut, "/api/v1/model/profiles/99/query", ""); code != http.StatusNotFound {
		t.Fatalf("不存在的模型设查询模型应 404，得到 %d", code)
	}

	// 会话选模型：不存在的模型 404；选第 1 个；0 表示跟随默认。
	_, conv := call(t, router, http.MethodPost, "/api/v1/conversations", `{"project_id":"demo","environment":"dev"}`)
	convPath := "/api/v1/conversations/" + jsonID(conv)
	if code, _ := call(t, router, http.MethodPatch, convPath, `{"model_id":99}`); code != http.StatusNotFound {
		t.Fatalf("选不存在的模型应 404，得到 %d", code)
	}
	if code, out := call(t, router, http.MethodPatch, convPath, `{"model_id":1}`); code != http.StatusOK || out["model_id"] != float64(1) {
		t.Fatalf("选模型：%d %v", code, out)
	}

	// 删除 1 号模型：会话改回跟随默认（model_id 为空）。
	if code, out := call(t, router, http.MethodDelete, "/api/v1/model/profiles/1", ""); code != http.StatusNoContent {
		t.Fatalf("删除模型：%d %v", code, out)
	}
	_, list := call(t, router, http.MethodGet, "/api/v1/conversations?project_id=demo&environment=dev", "")
	if first := list["conversations"].([]any)[0].(map[string]any); first["model_id"] != nil {
		t.Fatalf("模型删除后会话应跟随默认：%v", first)
	}
	// 删默认模型要带上新的默认：不带 409，带了才删，默认换成选的那个。
	_, third := call(t, router, http.MethodPost, "/api/v1/model/profiles", `{"name":"第三个","provider":"demo"}`)
	if code, _ := call(t, router, http.MethodDelete, "/api/v1/model/profiles/"+secondID, ""); code != http.StatusConflict {
		t.Fatalf("删默认模型没选新的默认应 409，得到 %d", code)
	}
	if code, out := call(t, router, http.MethodDelete, "/api/v1/model/profiles/"+secondID+"?new_default="+jsonID(third), ""); code != http.StatusNoContent {
		t.Fatalf("选好新的默认以后删除：%d %v", code, out)
	}
	_, out = call(t, router, http.MethodGet, "/api/v1/model/profiles", "")
	if left := out["profiles"].([]any); len(left) != 1 || left[0].(map[string]any)["display_name"] != "第三个" || left[0].(map[string]any)["is_default"] != true {
		t.Fatalf("默认应换成第三个：%v", out)
	}
	secondID = jsonID(third)
	// 只剩一个时不能删。
	if code, _ := call(t, router, http.MethodDelete, "/api/v1/model/profiles/"+secondID, ""); code != http.StatusBadRequest {
		t.Fatalf("最后一个模型不能删，得到 %d", code)
	}

	// 用量：记两条，按模型汇总；时间格式不对 400。
	usages.Add(ctx, usage.Record{Provider: "DeepSeek", Model: "deepseek-flash", InputTokens: 1200, OutputTokens: 80, Calls: 2})
	usages.Add(ctx, usage.Record{Provider: "DeepSeek", Model: "deepseek-flash", InputTokens: 800, OutputTokens: 20, Calls: 1})
	code, out = call(t, router, http.MethodGet, "/api/v1/usage?from=2026-01-01T00:00:00%2B09:00", "")
	rows := out["models"].([]any)
	if code != http.StatusOK || len(rows) != 1 {
		t.Fatalf("用量汇总：%d %v", code, out)
	}
	row := rows[0].(map[string]any)
	if row["label"] != "DeepSeek · deepseek-flash" || row["input_tokens"] != float64(2000) || row["output_tokens"] != float64(100) || row["turns"] != float64(2) {
		t.Fatalf("用量汇总不对：%v", row)
	}
	if code, out := call(t, router, http.MethodGet, "/api/v1/usage?from=yesterday", ""); code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "RFC 3339") {
		t.Fatalf("时间格式不对应返回 400：%d %v", code, out)
	}

	// 按天的用量，给每个模型的折叠卡片画图
	code, out = call(t, router, http.MethodGet, "/api/v1/usage/timeline?bucket=day&tz=Asia/Tokyo", "")
	series := out["models"].([]any)
	if code != http.StatusOK || len(series) != 1 || out["timezone"] != "Asia/Tokyo" {
		t.Fatalf("按天用量：%d %v", code, out)
	}
	points := series[0].(map[string]any)["points"].([]any)
	if len(points) == 0 || points[0].(map[string]any)["date"] == "" {
		t.Fatalf("按天用量没有日期：%v", series[0])
	}
	if code, out := call(t, router, http.MethodGet, "/api/v1/usage/timeline?bucket=hour", ""); code != http.StatusBadRequest {
		t.Fatalf("按小时不给开始时间应返回 400，得到 %d %s", code, out)
	}
	if code, out := call(t, router, http.MethodGet, "/api/v1/usage/timeline?bucket=hour&from="+time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339), ""); code != http.StatusOK {
		t.Fatalf("按小时查两天应返回 200，得到 %d %s", code, out)
	}
	if code, out := call(t, router, http.MethodGet, "/api/v1/usage/timeline?bucket=year", ""); code != http.StatusBadRequest {
		t.Fatalf("粒度不对应返回 400：%d %v", code, out)
	}
	if code, out := call(t, router, http.MethodGet, "/api/v1/usage/timeline?tz=Nowhere/City", ""); code != http.StatusBadRequest {
		t.Fatalf("时区不对应返回 400：%d %v", code, out)
	}
}

package httpapi

import (
	"encoding/json"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/capability"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
)

// newSettingsRouter 组装带设定接口的路由（对话服务只用来管理会话和文件夹，不提问）。
func newSettingsRouter(t *testing.T) http.Handler {
	t.Helper()
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	caps, skills := capability.NewService(db, inv), skill.NewService(db)
	chatService := chat.NewService(db, inv, nil, tools.Deps{Inventory: inv}, chat.Options{}, agent.Limits{},
		chat.Settings{Capabilities: caps, Skills: skills})
	return NewRouter(&Handlers{Inventory: inv, Chat: chatService, Capabilities: caps, Skills: skills})
}

// call 发一个 JSON 请求，返回状态码和解析后的结果。
func call(t *testing.T, router http.Handler, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestSettingsEndpoints(t *testing.T) {
	router := newSettingsRouter(t)

	// 工具开关
	code, out := call(t, router, http.MethodPut, "/api/v1/capabilities",
		`{"project_id":"demo","environment":"dev","kind":"builtin_tool","target":"run_readonly_command","enabled":false}`)
	if code != http.StatusOK {
		t.Fatalf("停用工具：%d %v", code, out)
	}
	builtins := out["builtins"].([]any)
	if cmd := builtins[2].(map[string]any); cmd["name"] != "run_readonly_command" || cmd["enabled"] != false {
		t.Fatalf("只读命令应显示为停用：%v", cmd)
	}
	if code, out := call(t, router, http.MethodPut, "/api/v1/capabilities",
		`{"project_id":"demo","environment":"dev","kind":"builtin_tool","target":"list_resources","enabled":false}`); code != http.StatusBadRequest {
		t.Fatalf("基础工具不能停用：%d %v", code, out)
	}

	// 技能增改启停
	code, out = call(t, router, http.MethodPost, "/api/v1/skills", `{"name":"磁盘排查","description":"磁盘满","content":"df -h"}`)
	if code != http.StatusCreated || out["enabled"] != true {
		t.Fatalf("新建技能：%d %v", code, out)
	}
	if code, _ := call(t, router, http.MethodPost, "/api/v1/skills", `{"name":"磁盘排查","description":"x","content":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("重名应返回 400，得到 %d", code)
	}
	if code, out := call(t, router, http.MethodPatch, "/api/v1/skills/1", `{"enabled":false}`); code != http.StatusOK || out["enabled"] != false {
		t.Fatalf("停用技能：%d %v", code, out)
	}
	_, _ = call(t, router, http.MethodPatch, "/api/v1/skills/1", `{"enabled":true}`)
	if code, _ := call(t, router, http.MethodPut, "/api/v1/skills/9", `{"name":"x","description":"x","content":"x"}`); code != http.StatusNotFound {
		t.Fatalf("不存在的技能应返回 404，得到 %d", code)
	}

	// 文件夹默认技能 → 会话继承 → 会话里排除
	_, folder := call(t, router, http.MethodPost, "/api/v1/folders", `{"project_id":"demo","environment":"dev","name":"存储"}`)
	_, conv := call(t, router, http.MethodPost, "/api/v1/conversations", `{"project_id":"demo","environment":"dev"}`)
	folderPath := "/api/v1/folders/" + jsonID(folder) + "/skills"
	convPath := "/api/v1/conversations/" + jsonID(conv)
	if code, out := call(t, router, http.MethodPut, folderPath, `{"skill_ids":[1]}`); code != http.StatusOK || len(out["skill_ids"].([]any)) != 1 {
		t.Fatalf("设置文件夹默认技能：%d %v", code, out)
	}
	_, _ = call(t, router, http.MethodPatch, convPath, `{"folder_id":`+jsonID(folder)+`}`)

	_, view := call(t, router, http.MethodGet, convPath+"/skills", "")
	first := view["skills"].([]any)[0].(map[string]any)
	if first["folder_default"] != true || first["effect"] != "pinned" || view["folder"].(map[string]any)["name"] != "存储" {
		t.Fatalf("会话应继承文件夹默认技能：%v", view)
	}
	_, view = call(t, router, http.MethodPut, convPath+"/skills/1", `{"mode":"exclude"}`)
	if first := view["skills"].([]any)[0].(map[string]any); first["effect"] != "off" || first["mode"] != "exclude" {
		t.Fatalf("排除后应不再使用：%v", view)
	}
	if code, _ := call(t, router, http.MethodPut, convPath+"/skills/1", `{"mode":"always"}`); code != http.StatusBadRequest {
		t.Fatalf("不认识的 mode 应返回 400，得到 %d", code)
	}

	// 删除技能
	if code, _ := call(t, router, http.MethodDelete, "/api/v1/skills/1", ""); code != http.StatusNoContent {
		t.Fatalf("删除技能应返回 204，得到 %d", code)
	}
	if _, out := call(t, router, http.MethodGet, folderPath, ""); len(out["skill_ids"].([]any)) != 0 {
		t.Fatalf("删除技能后文件夹设置应清掉：%v", out)
	}
}

// jsonID 取出返回结果里的 id，转成路径里用的字符串。
func jsonID(obj map[string]any) string {
	raw, _ := json.Marshal(obj["id"])
	return string(raw)
}

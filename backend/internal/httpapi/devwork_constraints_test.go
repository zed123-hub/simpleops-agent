package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/access"
	"github.com/zed123-hub/simpleops-agent/internal/devwork"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 开发助手的组织约束（docs/design/27 第 7 节）：所有人能看；运维能改本环境约束；项目通用约束只有管理员能改。
func TestDevConstraintsPermissions(t *testing.T) {
	inv, err := inventory.Parse([]byte(webhookInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	svc := access.NewService(db, "install-secret")
	if _, err := svc.EnsureRoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	works := devwork.NewService(db, inv, nil, nil, devwork.Config{})
	router := NewRouter(&Handlers{Inventory: inv, Access: svc, DevWorks: works})

	_, out := call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"SimpleOps","password":"SimpleOps"}`)
	admin := out["token"].(string)
	callAs(t, router, admin, http.MethodPost, "/api/v1/users", `{"username":"wangwu","role":"operator","password":"Init-pass1"}`)
	_, out = call(t, router, http.MethodPost, "/api/v1/auth/login", `{"username":"wangwu","password":"Init-pass1"}`)
	operator := out["token"].(string)
	callAs(t, router, operator, http.MethodPut, "/api/v1/me/password", `{"old_password":"Init-pass1","new_password":"Wangwu-pass-2"}`)

	envBody := `{"project_id":"demo","environment":"dev","content":"网段从 10.0.0.0/8 里分","rules":{"allowed_cidrs":["10.1.2.3/8"],"forbidden_public_ports":[22]}}`
	if code, out := callAs(t, router, operator, http.MethodPut, "/api/v1/dev-constraints", envBody); code != http.StatusOK {
		t.Fatalf("运维应该能改本环境约束：%d %v", code, out)
	}
	projectBody := `{"project_id":"demo","environment":"","rules":{"required_params":["NTP 服务器"]}}`
	if code, out := callAs(t, router, operator, http.MethodPut, "/api/v1/dev-constraints", projectBody); code != http.StatusForbidden {
		t.Fatalf("运维不能改项目通用约束：%d %v", code, out)
	}
	if code, out := callAs(t, router, admin, http.MethodPut, "/api/v1/dev-constraints", projectBody); code != http.StatusOK {
		t.Fatalf("管理员能改项目通用约束：%d %v", code, out)
	}
	if code, out := callAs(t, router, admin, http.MethodPut, "/api/v1/dev-constraints", `{"project_id":"demo","environment":"dev","rules":{"reserved_cidrs":["10.0.0.300/24"]}}`); code != http.StatusBadRequest {
		t.Fatalf("写错的网段应该是 400：%d %v", code, out)
	}

	code, got := callAs(t, router, operator, http.MethodGet, "/api/v1/dev-constraints?project_id=demo&environment=dev", "")
	if code != http.StatusOK {
		t.Fatalf("读约束失败：%d %v", code, got)
	}
	env := got["environment"].(map[string]any)
	rules := env["rules"].(map[string]any)
	if env["updated_by"] != "wangwu" || rules["allowed_cidrs"].([]any)[0] != "10.0.0.0/8" ||
		got["project"].(map[string]any)["rules"].(map[string]any)["required_params"].([]any)[0] != "NTP 服务器" {
		t.Errorf("读出的约束不对：%v", got)
	}
}

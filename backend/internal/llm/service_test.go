package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

const testKey = "sk-test-1234567890"

// fakeOpenAI 是一个假的“兼容 OpenAI 接口”的模型服务：key 对了才回答。
func fakeOpenAI(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprintf(w, `{"error":{"message":"Authentication Fails, your api key %s is invalid"}}`,
				strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"model-b"},{"id":"model-a"}]}`)
		case "/v1/chat/completions":
			fmt.Fprint(w, `{"id":"1","object":"chat.completion","created":1,"model":"model-a",
				"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// newTestService 用临时数据库和演示模型配置创建服务。
func newTestService(t *testing.T, db *gorm.DB, dataDir string) *Service {
	t.Helper()
	cfg := &config.Config{DataDir: dataDir, Model: config.ModelConfig{Provider: "demo", TimeoutSeconds: 10}}
	service, err := NewService(context.Background(), db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// openTestDB 建一个临时数据库并建好本模块的表。
func openTestDB(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	dir := t.TempDir()
	db := storagetest.Gorm(t)
	return db, dir
}

func TestFirstStartImportsConfigModel(t *testing.T) {
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)
	list := service.List()
	if len(list) != 1 || list[0].Provider != ProviderDemo || !list[0].IsDefault {
		t.Fatalf("第一次启动应把配置文件里的模型导入为默认模型，得到 %+v", list)
	}
	if choice := service.Pick(0); choice.Model == nil || choice.ID != list[0].ID {
		t.Fatalf("Pick(0) 应返回默认模型，得到 %+v", choice)
	}
}

// 新装还没填 key：服务照样启动，模型列表为空（引导第 1 步去添加），提问时说明没有可用的模型；
// 之后写好 key 再启动，列表仍为空就导入。
func TestFirstStartWithoutKey(t *testing.T) {
	db, dir := openTestDB(t)
	cfg := &config.Config{DataDir: dir, Model: config.ModelConfig{Provider: "openai_compatible",
		BaseURL: "https://api.deepseek.com", Model: "deepseek-flash", APIKeyRef: "env:SIMPLEOPS_TEST_NO_SUCH_KEY", TimeoutSeconds: 10}}
	service, err := NewService(context.Background(), db, cfg)
	if err != nil {
		t.Fatalf("没有 key 也要能启动：%v", err)
	}
	if list := service.List(); len(list) != 0 {
		t.Fatalf("没有 key 时不导入一个用不了的模型：%+v", list)
	}
	if choice := service.Pick(0); choice.Model != nil {
		t.Fatalf("没有可用的模型时 Pick 不应返回模型：%+v", choice)
	}

	t.Setenv("SIMPLEOPS_TEST_NO_SUCH_KEY", "sk-test")
	service, err = NewService(context.Background(), db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if list := service.List(); len(list) != 1 || !list[0].KeyFromConfig {
		t.Fatalf("写好 key 再启动应导入配置文件里的模型：%+v", list)
	}
}

func TestProfilesKeepKeysSecretAndScoped(t *testing.T) {
	ctx := context.Background()
	fake := fakeOpenAI(t)
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)
	demoID := service.List()[0].ID

	// key 错误：测试不通过，不保存，错误信息里不能出现 key。
	_, err := service.Create(ctx, Request{Provider: ProviderCustom, BaseURL: fake.URL + "/v1/", Model: "model-a", APIKey: "sk-wrong-key-999"})
	if err == nil || strings.Contains(err.Error(), "sk-wrong-key-999") {
		t.Fatalf("错误的 key 应保存失败，且错误信息不含 key，得到 %v", err)
	}
	if len(service.List()) != 1 {
		t.Fatal("测试没通过时不应保存")
	}

	// key 正确：新增成功，不是默认（没要求设为默认）。
	a, err := service.Create(ctx, Request{Name: "主力", Provider: ProviderCustom, BaseURL: fake.URL + "/v1/", Model: "model-a", APIKey: testKey})
	if err != nil {
		t.Fatalf("新增失败: %v", err)
	}
	if a.DisplayName != "主力" || !a.APIKeySet || a.IsDefault || a.BaseURL != fake.URL+"/v1" {
		t.Fatalf("新增后的模型不对: %+v", a)
	}
	if choice := service.Pick(a.ID); choice.ID != a.ID || choice.Version != "model-a" || choice.Name != "主力" {
		t.Fatalf("Pick 应返回选中的模型，得到 %+v", choice)
	}
	if choice := service.Pick(0); choice.ID != demoID {
		t.Fatalf("没选模型时应用默认模型，得到 %+v", choice)
	}

	// 数据库里只有密文。
	var row profileRow
	db.First(&row, a.ID)
	if row.APIKeyCipher == "" || strings.Contains(row.APIKeyCipher, testKey) {
		t.Fatal("数据库里应只保存加密后的 key")
	}

	// 同一个地址的第二个模型：不填 key 可以沿用第一个模型的 key。
	b, err := service.Create(ctx, Request{Provider: ProviderCustom, BaseURL: fake.URL + "/v1", Model: "model-b", MakeDefault: true})
	if err != nil {
		t.Fatalf("地址相同时应沿用已保存的 key: %v", err)
	}
	if !b.IsDefault || service.Pick(0).ID != b.ID {
		t.Fatal("MakeDefault 的模型应成为默认")
	}
	// 换了地址：不填 key 必须拒绝，防止把已保存的 key 发到别的服务器。
	if _, err := service.Update(ctx, a.ID, Request{Provider: ProviderCustom, BaseURL: "http://evil.example/v1", Model: "x"}); err == nil {
		t.Fatal("换了接口地址却不填 key，应被拒绝")
	}
	if result := service.Test(ctx, Request{ProfileID: a.ID, Provider: ProviderCustom, BaseURL: "http://evil.example/v1", Model: "x"}); result.OK || strings.Contains(result.Error, testKey) {
		t.Fatalf("测试连接换地址也不能沿用 key，得到 %+v", result)
	}

	// 修改：清空名称、换版本，key 沿用。
	updated, err := service.Update(ctx, a.ID, Request{Provider: ProviderCustom, BaseURL: fake.URL + "/v1", Model: "model-b"})
	if err != nil || updated.Name != "" || updated.Model != "model-b" || !updated.APIKeySet {
		t.Fatalf("修改失败或结果不对: %+v %v", updated, err)
	}

	// 重启后（新建服务）从数据库恢复，默认模型不变，key 能解密并正常使用。
	restarted := newTestService(t, db, dir)
	if len(restarted.List()) != 3 || restarted.Pick(0).ID != b.ID {
		t.Fatalf("重启后应恢复全部模型和默认模型，得到 %+v", restarted.List())
	}
	models, err := restarted.ListModels(ctx, Request{ProfileID: a.ID, Provider: ProviderCustom, BaseURL: fake.URL + "/v1"})
	if err != nil || strings.Join(models, ",") != "model-a,model-b" {
		t.Fatalf("应能用恢复的 key 获取模型列表，得到 %v %v", models, err)
	}
}

func TestDeleteKeepsOneUsableAndMovesDefault(t *testing.T) {
	ctx := context.Background()
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)
	first := service.List()[0].ID

	if err := service.Delete(ctx, first); err == nil {
		t.Fatal("只剩一个模型时不能删除")
	}
	second, err := service.Create(ctx, Request{Name: "另一个演示", Provider: ProviderDemo})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Delete(ctx, first); err != nil {
		t.Fatalf("还有别的模型时应能删除默认模型: %v", err)
	}
	list := service.List()
	if len(list) != 1 || list[0].ID != second.ID || !list[0].IsDefault {
		t.Fatalf("删掉默认模型后，剩下的应成为默认，得到 %+v", list)
	}
	if choice := service.Pick(first); choice.ID != second.ID {
		t.Fatal("选的模型被删后应改用默认模型")
	}
	if err := service.Usable(first); err == nil {
		t.Fatal("删掉的模型不能再被会话选中")
	}
}

func TestTestDoesNotSave(t *testing.T) {
	fake := fakeOpenAI(t)
	db, dir := openTestDB(t)
	service := newTestService(t, db, dir)

	result := service.Test(context.Background(), Request{Provider: ProviderCustom, BaseURL: fake.URL + "/v1", Model: "model-a", APIKey: testKey})
	if !result.OK || result.Reply != "OK" {
		t.Fatalf("测试连接应成功，得到 %+v", result)
	}
	if len(service.List()) != 1 {
		t.Fatal("测试连接不应保存设置")
	}
	if result := service.Test(context.Background(), Request{Provider: "no-such"}); result.OK {
		t.Fatal("不认识的厂商应测试失败")
	}
}

package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/config"
)

// fakeVendor 是厂商的 GET /models：status 不是 200 时模拟“没有列表接口”或 key 不对。
func fakeVendor(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v4/models" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeCatalog 是 models.dev 的 api.json（只放用得到的字段），hits 数被取了几次。
func fakeCatalog(t *testing.T, zaiAPI string, hits *int32) *httptest.Server {
	t.Helper()
	body := `{
	  "zhipuai": {"api": "https://open.bigmodel.cn/api/paas/v4", "models": {
	    "glm-5.4":       {"name": "GLM-5.4", "tool_call": true, "release_date": "2026-11-23", "modalities": {"output": ["text"]}},
	    "glm-5.3":       {"name": "GLM-5.3", "tool_call": true, "release_date": "2026-08-01"},
	    "glm-5.3-flash": {"name": "GLM-5.3 Flash", "tool_call": true, "release_date": "2026-08-01"},
	    "glm-4":         {"name": "GLM-4", "tool_call": true, "release_date": "2024-01-16", "status": "deprecated"},
	    "cogview-5":     {"name": "CogView-5", "tool_call": false, "release_date": "2026-03-01", "modalities": {"output": ["image"]}},
	    "glm-5-chat":    {"name": "GLM-5 Chat", "tool_call": false, "release_date": "2026-01-01"}
	  }},
	  "zai": {"api": "` + zaiAPI + `", "models": {
	    "glm-5.4": {"name": "GLM-5.4", "tool_call": true, "release_date": "2026-11-23"}
	  }}
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func listService(catalogURL string) *Service {
	return &Service{cfg: &config.Config{Model: config.ModelConfig{CatalogURL: catalogURL}}}
}

func ids(models []ListedModel) string {
	out := make([]string, len(models))
	for i, m := range models {
		out[i] = m.ID
	}
	return strings.Join(out, ",")
}

// 厂商有列表接口：以厂商为准，能对话的新的在前（按厂商给的创建时间），向量、画图这类放进 Others。
func TestListModelsFromVendor(t *testing.T) {
	vendor := fakeVendor(t, 200, `{"data":[
	  {"id":"glm-5.3","created":1754000000},{"id":"embedding-3","created":1700000000},
	  {"id":"glm-5.4","created":1763900000},{"id":"cogview-5"},{"id":"glm-5.3-flash","created":1754000000}]}`)
	list, err := listService("off").ListModels(context.Background(),
		Request{Provider: "zhipu", BaseURL: vendor.URL + "/v4", APIKey: "k-123456"})
	if err != nil {
		t.Fatal(err)
	}
	if list.Source != sourceVendor || list.VendorError != "" {
		t.Fatalf("应来自厂商：%+v", list)
	}
	if got := ids(list.Models); got != "glm-5.4,glm-5.3-flash,glm-5.3" {
		t.Fatalf("能对话的模型应按创建时间新的在前，同时间按版本号：%s", got)
	}
	if strings.Join(list.Others, ",") != "cogview-5,embedding-3" {
		t.Fatalf("向量、画图模型应放进 Others：%v", list.Others)
	}
}

// 还没填 key：不问厂商，直接读公开目录（按厂商 ID 找到 zhipuai），只列能调用工具、没下线的对话模型。
func TestListModelsFallsBackToCatalogWithoutKey(t *testing.T) {
	var hits int32
	catalog := fakeCatalog(t, "https://api.z.ai/api/paas/v4", &hits)
	svc := listService(catalog.URL)
	list, err := svc.ListModels(context.Background(), Request{Provider: "zhipu"})
	if err != nil {
		t.Fatal(err)
	}
	if list.Source != sourceCatalog || !strings.Contains(list.VendorError, "API Key") {
		t.Fatalf("没填 key 时应读公开目录并说明原因：%+v", list)
	}
	if got := ids(list.Models); got != "glm-5.4,glm-5.3-flash,glm-5.3" {
		t.Fatalf("应按发布日期新的在前，下线的不列：%s", got)
	}
	if list.Models[0].Name != "GLM-5.4" || list.Models[0].Released != "2026-11-23" {
		t.Fatalf("应带上目录里的显示名和发布日期：%+v", list.Models[0])
	}
	if strings.Join(list.Others, ",") != "cogview-5,glm-5-chat" {
		t.Fatalf("画图模型、不能调用工具的模型应放进 Others：%v", list.Others)
	}
	// 目录缓存起来，12 小时内不再下载。
	if _, err := svc.ListModels(context.Background(), Request{Provider: "zhipu"}); err != nil || atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("目录应只下载一次：hits=%d err=%v", hits, err)
	}
}

// 厂商没有列表接口（404）：按接口地址在目录里找（用户把智谱的地址改成 z.ai 时找到的是 z.ai 那一家）。
func TestListModelsCatalogMatchesBaseURL(t *testing.T) {
	vendor := fakeVendor(t, 404, `{}`)
	var hits int32
	catalog := fakeCatalog(t, vendor.URL+"/v4", &hits)
	list, err := listService(catalog.URL).ListModels(context.Background(),
		Request{Provider: "zhipu", BaseURL: vendor.URL + "/v4/", APIKey: "k-123456"})
	if err != nil {
		t.Fatal(err)
	}
	if list.Source != sourceCatalog || ids(list.Models) != "glm-5.4" || !strings.Contains(list.VendorError, "404") {
		t.Fatalf("应按接口地址找到 zai，并说明厂商列表为什么没取到：%+v", list)
	}
}

// 两边都取不到：报错里两个原因都写上，页面退回内置的常用版本。本地服务只问它自己，不读目录。
func TestListModelsErrors(t *testing.T) {
	vendor := fakeVendor(t, 401, `{}`)
	_, err := listService("off").ListModels(context.Background(), Request{Provider: "zhipu", BaseURL: vendor.URL + "/v4", APIKey: "k-123456"})
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "model.catalog_url: off") {
		t.Fatalf("目录关掉时应报两个原因：%v", err)
	}
	var hits int32
	catalog := fakeCatalog(t, "", &hits)
	_, err = listService(catalog.URL).ListModels(context.Background(), Request{Provider: "ollama", BaseURL: vendor.URL + "/v4"})
	if err == nil || !strings.Contains(err.Error(), "401") || atomic.LoadInt32(&hits) != 0 {
		t.Fatalf("本地服务取不到时不该读目录：%v hits=%d", err, hits)
	}
}

// 目录已经取到时，厂商列表里的模型补上发布日期；目录里标着不能调用工具的排到最后。
func TestVendorListUsesCachedCatalog(t *testing.T) {
	var hits int32
	catalog := fakeCatalog(t, "", &hits)
	svc := listService(catalog.URL)
	if _, err := svc.ListModels(context.Background(), Request{Provider: "zhipu"}); err != nil { // 先把目录取下来
		t.Fatal(err)
	}
	vendor := fakeVendor(t, 200, `{"data":[{"id":"glm-5-chat"},{"id":"glm-5.3"},{"id":"glm-5.4"},{"id":"glm-6-preview"}]}`)
	list, err := svc.ListModels(context.Background(), Request{Provider: "zhipu", BaseURL: vendor.URL + "/v4", APIKey: "k-123456"})
	if err != nil {
		t.Fatal(err)
	}
	// 厂商没给创建时间：按版本号（目录里还没有的新模型也排在前面）；目录里标着不能调工具的最后。
	if got := ids(list.Models); got != "glm-6-preview,glm-5.4,glm-5.3,glm-5-chat" {
		t.Fatalf("排序不对：%s", got)
	}
	if !list.Models[3].NoTools || list.Models[1].Released != "2026-11-23" || list.Models[0].Released != "" {
		t.Fatalf("应带上目录里的信息：%+v", list.Models)
	}
}

func TestNaturalLess(t *testing.T) {
	for _, c := range [][2]string{{"glm-5.9", "glm-5.10"}, {"qwen3", "qwen3.8"}, {"a1b", "a1c"}, {"kimi-k3", "kimi-k3.1-pro"}} {
		if !naturalLess(c[0], c[1]) || naturalLess(c[1], c[0]) {
			t.Fatalf("%s 应排在 %s 前面", c[0], c[1])
		}
	}
}

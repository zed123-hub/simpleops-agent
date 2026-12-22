package mcpclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// fakeKnowledgePlatform 模拟知识库平台：/healthz 不要登录，/mcp 要 Bearer 令牌（只认 sok_good）。
// own=false 时模拟别家的服务：没有 /healthz，MCP 名字也不同。
func fakeKnowledgePlatform(t *testing.T, own bool) *httptest.Server {
	t.Helper()
	name := "other-kb"
	if own {
		name = ownKnowledgeProduct
	}
	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "test"}, nil)
	type in struct {
		Query string `json:"query"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "search", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}}, func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	verify := func(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		if token != "sok_good" {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{}, nil
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})(inner))
	if own {
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","product":"simpleops-knowledge"}`))
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func probeHTTP(t *testing.T, url string, headers map[string]string) (*Probed, error) {
	t.Helper()
	m := NewManager("test", nil)
	defer m.Close()
	return m.Probe(context.Background(), inventory.MCPServer{
		ID: "kb", Name: "KB", Transport: inventory.MCPTransportHTTP, URL: url, SecretHeaders: headers,
	})
}

// 没带令牌连自家知识库平台：报 401 的白话说明，并指出这是知识库平台、令牌在哪里发、推荐走设定。
func TestProbeExplainsUnauthorizedOnOwnKnowledge(t *testing.T) {
	srv := fakeKnowledgePlatform(t, true)
	_, err := probeHTTP(t, srv.URL+"/mcp", nil)
	if err == nil {
		t.Fatal("没带令牌应连不上")
	}
	msg := err.Error()
	for _, want := range []string{"401", "Authorization", "前面加 Bearer", "SimpleOps 知识库平台", "设定 › 接口令牌", "设定 › 知识库"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("说明里应有 %q：%s", want, msg)
		}
	}
	if strings.Contains(msg, "MCP 地址是") {
		t.Fatalf("地址本来就对，不该再提示地址：%s", msg)
	}
}

// 只填了平台根地址：提示正确的 MCP 地址。
func TestProbeSuggestsOwnKnowledgeMCPURL(t *testing.T) {
	srv := fakeKnowledgePlatform(t, true)
	_, err := probeHTTP(t, srv.URL+"/", nil)
	if err == nil || !strings.Contains(err.Error(), "MCP 地址是 "+srv.URL+"/mcp") {
		t.Fatalf("应提示正确的 MCP 地址：%v", err)
	}
}

// 带对令牌：连上，并给出“这是自家知识库平台”的提醒代号。
func TestProbeMarksOwnKnowledge(t *testing.T) {
	srv := fakeKnowledgePlatform(t, true)
	t.Setenv("SIMPLEOPS_TEST_KB_TOKEN", "sok_good")
	probed, err := probeHTTP(t, srv.URL+"/mcp", map[string]string{"Authorization": "Bearer env:SIMPLEOPS_TEST_KB_TOKEN"})
	if err != nil {
		t.Fatalf("带对令牌应连上：%v", err)
	}
	if probed.Notice != NoticeOwnKnowledge || len(probed.Tools) != 1 {
		t.Fatalf("应标出自家知识库平台：%+v", probed)
	}
}

// 别家的服务 401：只给通用说明，不提知识库平台；连上后也没有提醒。
func TestProbeUnauthorizedOnOtherServer(t *testing.T) {
	srv := fakeKnowledgePlatform(t, false)
	_, err := probeHTTP(t, srv.URL+"/mcp", nil)
	if err == nil || !strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "知识库平台") {
		t.Fatalf("应只有通用的 401 说明：%v", err)
	}
	t.Setenv("SIMPLEOPS_TEST_KB_TOKEN", "sok_good")
	probed, err := probeHTTP(t, srv.URL+"/mcp", map[string]string{"Authorization": "Bearer env:SIMPLEOPS_TEST_KB_TOKEN"})
	if err != nil || probed.Notice != "" {
		t.Fatalf("别家的服务不该有提醒：%+v %v", probed, err)
	}
}

// 说明里保留原始错误，方便排查。
func TestExplainConnectErrorKeepsCause(t *testing.T) {
	cause := errors.New(`calling "initialize": sending "initialize": Not Found`)
	err := explainConnectError(cause, "http://x/mcp", "")
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "404") {
		t.Fatalf("应包含 404 说明和原始错误：%v", err)
	}
	if got := explainConnectError(errors.New("dial tcp: refused"), "http://x/mcp", "").Error(); got != "连接失败: dial tcp: refused" {
		t.Fatalf("认不出来的错误原样返回：%s", got)
	}
}

// Package mcpclient 连接项目方提供的 MCP 服务（Model Context Protocol）。
//
// 为什么用 MCP：每个项目用的中间件不一样（Grafana、CloudWatch、Loki……），
// Agent 不可能、也不应该内置所有中间件的接入代码。项目方（或中间件厂商）提供 MCP 服务，
// 管理者把它登记到资源登记的 mcp_servers 里，Agent 就能按统一的方式调用。
//
// 安全约束（这个包负责其中的 1、2，第 3 条由项目管理者保证）：
//  1. 只暴露 allowed_tools 里逐个列出的工具，调用前再检查一次；
//  2. 启动 MCP 程序时只传最基本的环境变量和登记的变量，
//     Agent 自己的模型 Key、安装令牌不会泄露给 MCP 程序；
//  3. 交给 MCP 服务的账号是项目管理者创建的只读账号。
package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// ErrNotAllowed 表示要调用的工具不在允许列表里。
var ErrNotAllowed = errors.New("不在允许列表里")

// connectTimeout 是建立连接（含启动程序、握手、列出工具）的最长时间。
const connectTimeout = 30 * time.Second

// Dialer 根据登记信息创建 MCP 传输层。正式运行用 TransportFor，测试时可以换成内存传输。
type Dialer func(server inventory.MCPServer) (mcp.Transport, error)

// Manager 管理所有 MCP 连接：第一次用到时才连接，之后复用；连接出错后下次自动重连。
// 可以被多个对话同时使用。
type Manager struct {
	client *mcp.Client
	dial   Dialer

	mu       sync.Mutex
	sessions map[string]*connection // 键是资源唯一标识，例如 "demo/dev/grafana-mcp"
}

// connection 是一个已建立的 MCP 连接，以及这个服务上“允许调用且确实存在”的工具。
type connection struct {
	session *mcp.ClientSession
	tools   []*mcp.Tool
	missing []string // 登记了允许，但服务端并没有提供的工具名
}

// NewManager 创建连接管理器。dial 传 nil 时使用 TransportFor。
func NewManager(version string, dial Dialer) *Manager {
	if dial == nil {
		dial = TransportFor
	}
	return &Manager{
		client:   mcp.NewClient(&mcp.Implementation{Name: "simpleops-agent", Version: version}, nil),
		dial:     dial,
		sessions: map[string]*connection{},
	}
}

// Tools 返回某个 MCP 接入上允许调用的工具，以及登记了但服务端没有提供的工具名。
func (m *Manager) Tools(ctx context.Context, ref string, server inventory.MCPServer) ([]*mcp.Tool, []string, error) {
	conn, err := m.connect(ctx, ref, server)
	if err != nil {
		return nil, nil, err
	}
	return conn.tools, conn.missing, nil
}

// Call 调用一个工具。工具不在允许列表里时直接拒绝，不会发给 MCP 服务。
func (m *Manager) Call(ctx context.Context, ref string, server inventory.MCPServer, name string, args map[string]any) (*mcp.CallToolResult, error) {
	if !isAllowed(server, name) {
		return nil, fmt.Errorf("工具 %q %w（%s 的 allowed_tools），不能调用", name, ErrNotAllowed, ref)
	}
	conn, err := m.connect(ctx, ref, server)
	if err != nil {
		return nil, err
	}
	result, err := conn.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		// 协议层面的错误（连接断开、程序退出等）：丢弃这个连接，下次调用时重连。
		// 工具自身的失败不走这里，而是 result.IsError = true。
		if ctx.Err() == nil {
			m.drop(ref, conn)
		}
		return nil, fmt.Errorf("调用 MCP 工具失败: %w", err)
	}
	return result, nil
}

// Close 关闭所有连接（stdio 方式会结束对应的 MCP 程序）。服务退出时调用。
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for ref, conn := range m.sessions {
		_ = conn.session.Close()
		delete(m.sessions, ref)
	}
}

// connect 返回已有连接，没有就新建。新建时会列出工具并按允许列表过滤。
func (m *Manager) connect(ctx context.Context, ref string, server inventory.MCPServer) (*connection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if conn, ok := m.sessions[ref]; ok {
		return conn, nil
	}

	transport, err := m.dial(server)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	session, err := m.client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("连接 MCP 服务 %s 失败: %w", ref, err)
	}
	conn := &connection{session: session}
	available := map[string]bool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			_ = session.Close()
			return nil, fmt.Errorf("列出 %s 的工具失败: %w", ref, err)
		}
		available[tool.Name] = true
		if isAllowed(server, tool.Name) {
			conn.tools = append(conn.tools, tool)
		}
	}
	for _, name := range server.AllowedTools {
		if !available[name] {
			conn.missing = append(conn.missing, name)
		}
	}
	m.sessions[ref] = conn
	return conn, nil
}

// drop 丢弃一个出错的连接（如果它还是当前连接）。
func (m *Manager) drop(ref string, conn *connection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[ref] == conn {
		_ = conn.session.Close()
		delete(m.sessions, ref)
	}
}

// isAllowed 判断工具是否在允许列表里。
func isAllowed(server inventory.MCPServer, name string) bool {
	for _, allowed := range server.AllowedTools {
		if allowed == name {
			return true
		}
	}
	return false
}

// TransportFor 根据登记信息创建真实的传输层。凭据在这里才从引用中读取。
func TransportFor(server inventory.MCPServer) (mcp.Transport, error) {
	switch server.Transport {
	case inventory.MCPTransportStdio:
		env, err := childEnv(server)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(server.Command, server.Args...)
		cmd.Env = env
		// 不接 MCP 程序的标准错误输出：其中可能带有它收到的凭据。
		return &mcp.CommandTransport{Command: cmd}, nil

	case inventory.MCPTransportHTTP:
		headers, err := requestHeaders(server)
		if err != nil {
			return nil, err
		}
		return &mcp.StreamableClientTransport{
			Endpoint: server.URL,
			HTTPClient: &http.Client{
				Transport: &headerTransport{base: http.DefaultTransport, headers: headers},
			},
			// Agent 只做“一问一答”式的调用，不需要服务端主动推送。
			DisableStandaloneSSE: true,
		}, nil

	default:
		return nil, fmt.Errorf("不支持的 transport %q", server.Transport)
	}
}

// inheritedEnv 是从 Agent 进程继承给 MCP 程序的环境变量，只有最基本的几个。
// 其它变量（包括 Agent 自己的模型 Key、安装令牌）一律不传。
var inheritedEnv = []string{"PATH", "HOME", "LANG", "LC_ALL", "TZ", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// childEnv 组装 MCP 程序的环境变量：基本变量 + 登记的 env + 解析后的 secret_env。
func childEnv(server inventory.MCPServer) ([]string, error) {
	var env []string
	for _, name := range inheritedEnv {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	for name, value := range server.Env {
		env = append(env, name+"="+value)
	}
	for name, ref := range server.SecretEnv {
		value, err := secretref.Resolve(ref)
		if err != nil {
			return nil, fmt.Errorf("读取 secret_env.%s 失败: %w", name, err)
		}
		env = append(env, name+"="+value)
	}
	return env, nil
}

// requestHeaders 组装 HTTP 请求头：登记的 headers + 解析后的 secret_headers。
func requestHeaders(server inventory.MCPServer) (http.Header, error) {
	headers := http.Header{}
	for name, value := range server.Headers {
		headers.Set(name, value)
	}
	for name, raw := range server.SecretHeaders {
		prefix, ref := inventory.SplitSecretHeader(raw)
		value, err := secretref.Resolve(ref)
		if err != nil {
			return nil, fmt.Errorf("读取 secret_headers.%s 失败: %w", name, err)
		}
		headers.Set(name, prefix+value)
	}
	return headers, nil
}

// headerTransport 给每个请求加上固定的请求头（例如认证令牌）。
type headerTransport struct {
	base    http.RoundTripper
	headers http.Header
}

func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, values := range t.headers {
		req.Header[name] = values
	}
	return t.base.RoundTrip(req)
}

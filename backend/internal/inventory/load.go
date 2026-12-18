package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/linktemplate"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// Inventory 是加载并校验过的资源登记，提供按标识查找的方法。
//
// 可以被多个请求同时使用。网页上修改登记时（见 editor.go），会先校验一份全新的 File，
// 再整体换上去；正在进行的对话手里拿着的还是旧的那份，不会读到改了一半的数据。
type Inventory struct {
	file atomic.Pointer[File]
}

// current 返回当前生效的登记内容。调用方只读，不能修改。
func (inv *Inventory) current() *File { return inv.file.Load() }

// newInventory 用一份已经校验过的 File 创建 Inventory。
func newInventory(file File) *Inventory {
	inv := &Inventory{}
	inv.file.Store(&file)
	return inv
}

// idPattern 规定 ID 的写法：小写字母或数字开头，后面可以有小写字母、数字、- _ .
// 这样 ID 放进链接、日志、命令参数里都不会出问题。
var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Load 读取资源登记文件，并做完整校验。
// 校验不通过时会一次性列出所有问题，方便一次改完。
func Load(path string) (*Inventory, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取资源登记文件 %s 失败: %w", path, err)
	}
	return Parse(raw)
}

// Parse 从 JSON 内容解析资源登记。测试时可以直接传字符串。
func Parse(raw []byte) (*Inventory, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	// 不认识的字段直接报错：既能发现拼写错误，也能拦住有人加一个 "password" 字段写明文。
	decoder.DisallowUnknownFields()

	var file File
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("资源登记 JSON 格式错误: %w", err)
	}
	if problems := validate(file); len(problems) > 0 {
		return nil, fmt.Errorf("资源登记校验失败:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return newInventory(file), nil
}

// validate 检查整个登记文件，返回所有发现的问题。
func validate(file File) []string {
	var problems []string
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if file.Version != 1 {
		report("version 必须是 1，当前是 %d", file.Version)
	}
	if len(file.Projects) == 0 {
		report("至少需要登记一个项目")
	}

	projectIDs := map[string]bool{}
	for _, project := range file.Projects {
		if !idPattern.MatchString(project.ID) {
			report("项目 ID %q 写法不对（只能用小写字母、数字和 - _ .）", project.ID)
		}
		if projectIDs[project.ID] {
			report("项目 ID %q 重复", project.ID)
		}
		projectIDs[project.ID] = true

		envIDs := map[string]bool{}
		for _, env := range project.Environments {
			scope := Scope{ProjectID: project.ID, Environment: env.ID}
			if !idPattern.MatchString(env.ID) {
				report("%s: 环境 ID 写法不对", scope)
			}
			if envIDs[env.ID] {
				report("%s: 环境 ID 重复", scope)
			}
			envIDs[env.ID] = true
			if _, err := time.LoadLocation(env.Timezone); err != nil || env.Timezone == "" {
				report("%s: timezone %q 无效，请填写如 Asia/Tokyo、Asia/Shanghai", scope, env.Timezone)
			}
			if !ValidEnvColor(env.Color) {
				report("%s: color %q 不认识，只能填 red、orange、yellow、green、blue、gray（或不填）", scope, env.Color)
			}
			if env.AnswerLanguage != "" && env.AnswerLanguage != "zh" && env.AnswerLanguage != "en" {
				report("%s: answer_language %q 不认识，只能填 zh 或 en（或不填）", scope, env.AnswerLanguage)
			}
			problems = append(problems, validateEnvironment(scope, env)...)
		}
	}
	return problems
}

// validateEnvironment 检查一个环境里的主机、中间件、MCP 服务、告警来源和通知。
func validateEnvironment(scope Scope, env Environment) []string {
	var problems []string
	report := func(resourceID, format string, args ...any) {
		problems = append(problems, scope.ResourceRef(resourceID)+": "+fmt.Sprintf(format, args...))
	}

	// 同一环境里主机、中间件、MCP 服务、告警来源共用一个 ID 空间，保证「项目/环境/ID」唯一。
	seen := map[string]bool{}
	checkID := func(id string) {
		if !idPattern.MatchString(id) {
			report(id, "ID 写法不对（只能用小写字母、数字和 - _ .）")
		}
		if seen[id] {
			report(id, "ID 在同一环境里重复（主机、中间件、MCP 服务、告警来源不能同名）")
		}
		seen[id] = true
	}

	for _, host := range env.Hosts {
		checkID(host.ID)
		if host.Address == "" {
			report(host.ID, "address 不能为空")
		}
		if host.SSH.User == "" {
			report(host.ID, "ssh.user 不能为空")
		}
		if host.SSH.Port < 0 || host.SSH.Port > 65535 {
			report(host.ID, "ssh.port 超出范围")
		}
		if host.SSH.AuthMethod != "password" && host.SSH.AuthMethod != "private_key" {
			report(host.ID, "ssh.auth_method 只能是 password 或 private_key")
		}
		if err := secretref.Validate(host.SSH.CredentialRef); err != nil {
			report(host.ID, "ssh.credential_ref: %v", err)
		}
		if host.SSH.HostKeyFingerprint == "" && !host.SSH.InsecureSkipHostKeyCheck {
			report(host.ID, "请填写 ssh.host_key_fingerprint（可用 simpleops-check -probe 获取），"+
				"或在开发环境临时设置 insecure_skip_host_key_check: true")
		}
		if host.SSH.HostKeyFingerprint != "" && !strings.HasPrefix(host.SSH.HostKeyFingerprint, "SHA256:") {
			report(host.ID, "ssh.host_key_fingerprint 应以 SHA256: 开头")
		}
		if err := validateAccess(host.SSH.Access); err != nil {
			report(host.ID, "ssh.access: %v", err)
		}
	}

	grafanaIDs := map[string]bool{}
	middlewareIDs := map[string]bool{}
	for _, mw := range env.Middlewares {
		middlewareIDs[mw.ID] = true
		if mw.Type == MiddlewareGrafana {
			grafanaIDs[mw.ID] = true
		}
	}

	for _, mw := range env.Middlewares {
		checkID(mw.ID)
		if !idPattern.MatchString(mw.Type) {
			report(mw.ID, "type %q 写法不对，请用小写英文，例如 prometheus、grafana、cloudwatch", mw.Type)
		}
		if mw.Name == "" {
			report(mw.ID, "name 不能为空")
		}
		// prometheus 和日志来源（loki 等）由 Agent 内置查询，必须有地址；grafana 用来生成链接，至少要有一个地址。
		switch {
		case mw.BuiltinQuery() && mw.URL == "":
			report(mw.ID, "%s 类型必须填写 url（Agent 后端访问它的地址）", mw.Type)
		case mw.Type == MiddlewareGrafana && mw.URL == "" && mw.BrowserURL == "":
			report(mw.ID, "grafana 类型至少要填写 url 或 browser_url，用来生成来源链接")
		}
		if mw.URL != "" && !isFullURL(mw.URL) {
			report(mw.ID, "url %q 不是完整网址（需要 http:// 或 https:// 开头）", mw.URL)
		}
		if mw.BrowserURL != "" && !isFullURL(mw.BrowserURL) {
			report(mw.ID, "browser_url %q 不是完整网址", mw.BrowserURL)
		}
		if err := validateWebAuth(mw.Auth); err != nil {
			report(mw.ID, "auth: %v", err)
		}
		if mw.TenantID != "" && mw.Type != MiddlewareLoki {
			report(mw.ID, "只有 loki 类型可以填写 tenant_id")
		}
		if mw.GrafanaLink != nil {
			if !mw.BuiltinQuery() {
				report(mw.ID, "只有 prometheus、loki 类型可以填写 grafana_link")
			}
			if !grafanaIDs[mw.GrafanaLink.GrafanaID] {
				report(mw.ID, "grafana_link.grafana_id %q 在本环境里没有登记为 grafana 类型", mw.GrafanaLink.GrafanaID)
			}
			if mw.GrafanaLink.DatasourceUID == "" {
				report(mw.ID, "grafana_link.datasource_uid 不能为空")
			}
		}
		if mw.LinkTemplate != "" {
			if !mw.BuiltinQuery() {
				report(mw.ID, "只有 prometheus、loki 类型可以填写 link_template")
			}
			if err := linktemplate.Validate(mw.LinkTemplate, mw.GrafanaLink != nil); err != nil {
				report(mw.ID, "link_template：%v", err)
			}
		}
	}

	for _, server := range env.MCPServers {
		checkID(server.ID)
		for _, problem := range validateMCPServer(server, middlewareIDs) {
			report(server.ID, "%s", problem)
		}
	}

	for _, source := range env.AlertSources {
		checkID(source.ID)
		if !slices.Contains(alerting.Types(), source.Type) {
			report(source.ID, "告警来源 type 只能是 %s，当前是 %q", strings.Join(alerting.Types(), "、"), source.Type)
		}
		if source.Name == "" {
			report(source.ID, "name 不能为空")
		}
		if source.MiddlewareID != "" && !middlewareIDs[source.MiddlewareID] {
			report(source.ID, "middleware_id %q 在本环境里没有登记", source.MiddlewareID)
		}
		if err := secretref.Validate(source.TokenRef); err != nil {
			report(source.ID, "token_ref: %v（告警来源必须有令牌，防止伪造告警）", err)
		}
		for _, problem := range validateGrouping(source.Grouping) {
			report(source.ID, "%s", problem)
		}
	}

	return problems
}

// envNamePattern 是环境变量名的写法；headerNamePattern 是 HTTP 请求头名的写法。
var (
	envNamePattern    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	headerNamePattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// validateMCPServer 检查一个 MCP 接入的配置：连接部分（见 ValidateMCPConnection）+ 中间件、允许的工具、权限和超时。
func validateMCPServer(server MCPServer, middlewareIDs map[string]bool) []string {
	problems := ValidateMCPConnection(server)
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	if server.MiddlewareID != "" && !middlewareIDs[server.MiddlewareID] {
		report("middleware_id %q 在本环境里没有登记", server.MiddlewareID)
	}

	// 允许的工具必须逐个列出：MCP 服务可能带有写操作，不能默认全部放开。
	if len(server.AllowedTools) == 0 {
		report("allowed_tools 不能为空：先点“连接并列出工具”勾选，或者逐个列出允许 Agent 调用的只读工具")
	}
	seenTools := map[string]bool{}
	for _, name := range server.AllowedTools {
		if !mcpToolNamePattern.MatchString(name) {
			report("allowed_tools 里的 %q 不是有效的工具名（不支持通配符）", name)
		}
		if seenTools[name] {
			report("allowed_tools 里的 %q 重复", name)
		}
		seenTools[name] = true
	}
	if err := validateAccess(server.Access); err != nil {
		report("access: %v", err)
	}
	if server.TimeoutSeconds < 0 || server.TimeoutSeconds > 300 {
		report("timeout_seconds 应在 1 到 300 之间")
	}
	if k := server.Knowledge; k != nil {
		switch {
		case k.SearchTool == "":
			report("knowledge.search_tool 没选：勾了“这是知识库”，要从允许的工具里选一个检索工具")
		case !seenTools[k.SearchTool]:
			report("knowledge.search_tool %q 要是 allowed_tools 里的一个工具", k.SearchTool)
		}
		for _, arg := range []string{k.QueryArg, k.TopKArg} {
			if arg != "" && !mcpToolNamePattern.MatchString(arg) {
				report("knowledge 里的参数名 %q 不对", arg)
			}
		}
	}
	return problems
}

// ValidateMCPConnection 只检查 MCP 接入的连接部分：名字、连接方式、地址或命令、变量和请求头、凭据引用的写法。
// 不检查 allowed_tools——页面上“连接并列出工具”时还没选工具，先用它校验再试连。
func ValidateMCPConnection(server MCPServer) []string {
	var problems []string
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if server.Name == "" {
		report("name 不能为空")
	}
	switch server.Transport {
	case MCPTransportStdio:
		if !filepath.IsAbs(server.Command) {
			report("stdio 方式的 command 必须是绝对路径，例如 /usr/local/bin/mcp-grafana")
		}
		if server.URL != "" || len(server.Headers) > 0 || len(server.SecretHeaders) > 0 {
			report("stdio 方式不需要 url / headers / secret_headers")
		}
	case MCPTransportHTTP:
		if !isFullURL(server.URL) {
			report("http 方式的 url %q 不是完整网址", server.URL)
		}
		if server.Command != "" || len(server.Args) > 0 || len(server.Env) > 0 || len(server.SecretEnv) > 0 {
			report("http 方式不需要 command / args / env / secret_env")
		}
	default:
		report("transport 只能是 stdio 或 http，当前是 %q", server.Transport)
	}

	for name := range server.Env {
		if !envNamePattern.MatchString(name) {
			report("env 里的变量名 %q 写法不对", name)
		}
	}
	for name, ref := range server.SecretEnv {
		if !envNamePattern.MatchString(name) {
			report("secret_env 里的变量名 %q 写法不对", name)
		}
		if _, dup := server.Env[name]; dup {
			report("变量 %q 同时出现在 env 和 secret_env 里", name)
		}
		if err := secretref.Validate(ref); err != nil {
			report("secret_env.%s: %v", name, err)
		}
	}
	for name := range server.Headers {
		if !headerNamePattern.MatchString(name) {
			report("headers 里的请求头 %q 写法不对", name)
		}
	}
	for name, value := range server.SecretHeaders {
		if !headerNamePattern.MatchString(name) {
			report("secret_headers 里的请求头 %q 写法不对", name)
		}
		_, ref := SplitSecretHeader(value)
		if err := secretref.Validate(ref); err != nil {
			report("secret_headers.%s: %v", name, err)
		}
	}
	return problems
}

// mcpToolNamePattern 是 MCP 工具名的写法（MCP 规范允许字母、数字、_ - .）。
var mcpToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

// validateAccess 检查账号权限级别。第一版只支持只读。
func validateAccess(access string) error {
	if access == "" || access == AccessReadOnly {
		return nil
	}
	return fmt.Errorf("第一版只支持 %q，当前是 %q", AccessReadOnly, access)
}

// isFullURL 判断是不是 http:// 或 https:// 开头的完整网址。
func isFullURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

// validateWebAuth 检查中间件的认证配置是否自洽。
func validateWebAuth(auth WebAuth) error {
	switch auth.Method {
	case "", "none":
		if auth.Username != "" || auth.CredentialRef != "" {
			return errors.New("method 为 none 时不需要 username / credential_ref")
		}
		return nil
	case "basic":
		if auth.Username == "" {
			return errors.New("basic 认证需要填写 username")
		}
		return secretref.Validate(auth.CredentialRef)
	case "bearer":
		return secretref.Validate(auth.CredentialRef)
	default:
		return fmt.Errorf("method 只能是 none / basic / bearer，当前是 %q", auth.Method)
	}
}

// EnvColors 是环境色点可以选的颜色。
var EnvColors = []string{"red", "orange", "yellow", "green", "blue", "gray"}

// ValidEnvColor：空（没选，按灰色）或 EnvColors 里的一种。
func ValidEnvColor(color string) bool {
	if color == "" {
		return true
	}
	for _, c := range EnvColors {
		if c == color {
			return true
		}
	}
	return false
}

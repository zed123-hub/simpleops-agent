// Package inventory 是“资源登记”：Agent 能看到、能访问的一切资源都在这里登记。
//
// 核心原则：中间件和账号都属于被运维的项目，不属于 Agent。
// Agent 不安装任何中间件、不创建任何账号；项目管理者为 Agent 建好只读账号，
// 把“有哪些资源、怎么访问、用哪个账号”登记在这里，Agent 才能使用。
//
// 资源登记是一个 JSON 文件（默认 configs/inventory.json），层级是：
//
//	项目（project）
//	└── 环境（environment，例如 dev / prod）
//	    ├── 主机（hosts）：服务器名、IP、SSH 只读账号（Agent 内置 SSH 接入）
//	    ├── 中间件（middlewares）：项目在用的 Prometheus、Grafana、CloudWatch 等
//	    ├── MCP 服务（mcp_servers）：项目方提供的 MCP 接入，Agent 只调用允许的工具
//	    ├── 告警来源（alert_sources）：项目的监控系统往 Agent 推送告警的入口
//	    └── 通知（notifications）：故障调查完成后通知谁（项目负责人的邮箱等）
//
// 唯一标识：任何资源都用「项目/环境/资源ID」三段来唯一定位，例如 "demo/dev/vm-01"。
// Agent 只能访问登记过的资源，不能根据告警里的 IP 临时去连。
//
// 凭据：文件里只写凭据引用（env:变量名 或 file:路径），不写明文密码，见 secretref 包。
package inventory

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// File 是整个资源登记文件。
type File struct {
	// Version 是登记格式的版本号，目前固定为 1。以后格式变化时用来做兼容。
	Version  int       `json:"version"`
	Projects []Project `json:"projects"`
}

// Project 是一个被运维的项目（一套业务系统）。
type Project struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Description  string        `json:"description,omitempty"`
	Environments []Environment `json:"environments"`
}

// Environment 是项目下的一个环境。不同环境的资源和凭据互相隔离。
type Environment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Description 是这个环境的说明（给人看，也会告诉 Agent，例如“生产，两台 web 一台 db”）。
	Description string `json:"description,omitempty"`
	// Timezone 是这个环境的时区（IANA 名称，例如 "Asia/Tokyo"）。
	// Agent 理解“昨天下午三点”这类时间、展示查询时间时都用它。
	Timezone string `json:"timezone"`
	// Color 是页面上环境名前面色点的颜色（用户自己选）：red、orange、yellow、green、blue、gray，不填按灰色。
	// 只是提示，不影响权限；知识库上传框只有红色环境才醒目标红。
	Color string `json:"color,omitempty"`
	// AnswerLanguage 是没有人提问时（故障自动调查、任务）答复用的语言：zh（默认）或 en。
	// 有人提问时答复跟着提问的语言走，不看这一项。
	AnswerLanguage string `json:"answer_language,omitempty"`
	// Isolated 为 true 时不允许从别的环境来查这个环境（知识库和实时状态都不行），只能切到这个环境里问。
	// 默认可以跨环境查：查看不改动，凭据、写入、无人值守仍然只在各自的环境里。
	Isolated    bool         `json:"isolated,omitempty"`
	Hosts       []Host       `json:"hosts"`
	Middlewares []Middleware `json:"middlewares"`
	// MCPServers 是项目方提供的 MCP 接入（可选）。
	MCPServers []MCPServer `json:"mcp_servers,omitempty"`
	// AlertSources 是项目的监控系统向 Agent 推送告警的入口（可选）。
	// 收到告警后 Agent 会建故障记录、自动调查，并按这个环境的通知规则通知负责人
	// （规则在网页“资源管理 › 环境卡片 › 通知规则”里设置，存在数据库里，不在登记文件里）。
	AlertSources []AlertSource `json:"alert_sources,omitempty"`
}

// AccessReadOnly 是账号的权限级别：只读。
// 第一版只支持只读；以后项目管理者提供“可操作”的账号时，在这里增加新的级别，
// 并且执行前必须经过人工确认。
const AccessReadOnly = "read_only"

// Host 是一台可以通过 SSH 只读访问的服务器。
type Host struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Address     string   `json:"address"`
	Description string   `json:"description,omitempty"`
	Roles       []string `json:"roles,omitempty"`
	SSH         SSHLogin `json:"ssh"`
	// PrometheusLabels 是这台主机在 Prometheus 里的标签，例如
	// {"instance": "192.0.2.10:9100", "job": "node"}。
	// Agent 写 PromQL 时用它来筛选这台机器的指标。
	PrometheusLabels map[string]string `json:"prometheus_labels,omitempty"`
	// LogLabels 是这台主机的日志在日志系统里的标签或字段，例如 Loki 里的 {"host": "web-01"}
	// （由项目的日志采集程序 Alloy / Promtail 决定）。Agent 查日志时用它来筛选这台机器的日志。
	LogLabels map[string]string `json:"log_labels,omitempty"`
}

// SSHLogin 是登录主机用的账号，由项目管理者创建后登记（Agent 不会自己创建账号）。
type SSHLogin struct {
	Port int    `json:"port"`
	User string `json:"user"`
	// AuthMethod 可选 "password"（密码）或 "private_key"（私钥，推荐）。
	AuthMethod string `json:"auth_method"`
	// CredentialRef 指向密码或私钥内容，例如 "env:SIMPLEOPS_SSH_VM01_PASSWORD"
	// 或 "file:/etc/simpleops-agent/credentials/vm-01_ed25519"。
	CredentialRef string `json:"credential_ref"`
	// Access 是这个账号的权限级别，不填等于 "read_only"。第一版只接受 read_only。
	Access string `json:"access,omitempty"`
	// HostKeyFingerprint 是主机公钥指纹（形如 "SHA256:xxxx"）。
	// 用来确认连上的确实是这台机器，防止被冒充。可用 simpleops-check -probe 获取。
	HostKeyFingerprint string `json:"host_key_fingerprint,omitempty"`
	// InsecureSkipHostKeyCheck 为 true 时不校验主机指纹。只允许在开发环境临时使用。
	InsecureSkipHostKeyCheck bool `json:"insecure_skip_host_key_check,omitempty"`
}

// 有特殊用途的中间件类型。type 可以写任何名字（例如 cloudwatch、elasticsearch），
// 下面几种 Agent 会额外使用：
//   - prometheus：Prometheus 的查询接口是通用标准，Agent 内置了只读查询，需要填写 url；
//   - 日志来源（LogSourceTypes，目前只有 loki）：Agent 内置了只读的日志查询（query_logs），需要填写 url。
//     每种日志系统一个适配器（logsource 包），以后加 CloudWatch Logs、Elasticsearch 等只需新增适配器；
//   - grafana：只用来给证据生成“在 Grafana 中打开”的链接，Agent 不调用它的接口。
//
// 其它类型只是登记“项目里有这个东西”，让 Agent 知道；要让 Agent 真正查询它，
// 由项目方提供对应的 MCP 服务，登记在 mcp_servers 里。
const (
	MiddlewarePrometheus = "prometheus"
	MiddlewareLoki       = "loki"
	MiddlewareGrafana    = "grafana"
)

// LogSourceTypes 是有内置日志查询适配器的中间件类型（和 logsource 包里注册的适配器一一对应）。
var LogSourceTypes = []string{MiddlewareLoki}

// IsLogSource 表示这个中间件是 Agent 能直接查询的日志来源。
func (mw Middleware) IsLogSource() bool {
	for _, t := range LogSourceTypes {
		if mw.Type == t {
			return true
		}
	}
	return false
}

// BuiltinQuery 表示 Agent 对这种中间件有内置的只读查询（prometheus 和日志来源）。
func (mw Middleware) BuiltinQuery() bool {
	return mw.Type == MiddlewarePrometheus || mw.IsLogSource()
}

// Middleware 是项目在用的一个中间件，例如 Prometheus、Grafana、CloudWatch。
type Middleware struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`
	// URL 是 Agent 后端访问它用的地址。prometheus、loki 类型必填，其它类型可选。
	URL string `json:"url,omitempty"`
	// BrowserURL 是给人在浏览器里点开的地址，用于生成来源链接。
	// 后端用内网地址、人用另一个地址（例如跳板机转发）时填写；不填就用 URL。
	BrowserURL  string `json:"browser_url,omitempty"`
	Description string `json:"description,omitempty"`
	// Auth 是 Agent 内置查询用的只读账号（prometheus、loki 类型会用到）。
	// 账号由项目管理者创建，不填表示不需要认证。
	Auth WebAuth `json:"auth,omitempty"`
	// TenantID 只对 Loki 有意义：多租户 Loki 的租户名，查询时放在 X-Scope-OrgID 请求头里。单租户不填。
	TenantID string `json:"tenant_id,omitempty"`
	// OrgID 只对 Grafana 有意义，生成链接时使用，默认 1。
	OrgID int `json:"org_id,omitempty"`
	// GrafanaLink 只对 Prometheus 和 Loki 有意义：说明项目的 Grafana 里哪个数据源对应它，
	// 没填 link_template 时用来给证据生成带时间段的 Explore 链接（Grafana 12 起 Explore 要 Editor 或 Admin 角色）。
	GrafanaLink *GrafanaLink `json:"grafana_link,omitempty"`
	// LinkTemplate 只对 Prometheus 和日志来源有意义：证据旁边“在 … 中打开”的链接模板，
	// 指向只读角色也能打开的查看页面（例如带“查询语句”变量的 Grafana 看板、Prometheus 自带页面）。
	// Agent 把查询语句和时间段填进占位符（{query}、{from_ms}、{to_ms} 等，见 linktemplate 包）。
	// 填了就优先用它；不填时有 grafana_link 就生成 Explore 链接，都没有就不附链接。
	LinkTemplate string `json:"link_template,omitempty"`
}

// WebAuth 是访问网页类中间件的认证方式。
type WebAuth struct {
	// Method 可选 "none"（不需要认证，默认）、"basic"（用户名 + 密码）、"bearer"（令牌）。
	Method        string `json:"method,omitempty"`
	Username      string `json:"username,omitempty"`
	CredentialRef string `json:"credential_ref,omitempty"`
}

// GrafanaLink 把一个 Prometheus（或 Loki）和项目 Grafana 里对应的数据源关联起来。
type GrafanaLink struct {
	// GrafanaID 是同一环境里登记的 Grafana 中间件 ID。
	GrafanaID string `json:"grafana_id"`
	// DatasourceUID 是这个 Prometheus（或 Loki）在 Grafana 中的数据源 UID
	// （Grafana → Connections → Data sources → 点开数据源，地址栏里的那串字符）。
	DatasourceUID string `json:"datasource_uid"`
}

// MCP 服务的连接方式。
const (
	// MCPTransportStdio：Agent 在本机启动一个 MCP 程序，通过标准输入输出通信。
	MCPTransportStdio = "stdio"
	// MCPTransportHTTP：连接一个已经在运行的 MCP 服务（Streamable HTTP）。
	MCPTransportHTTP = "http"
)

// MCPServer 是项目方提供的一个 MCP 接入，例如 Grafana MCP、CloudWatch MCP。
//
// MCP 服务本身能做的事可能很多（包括写操作），所以必须在 allowed_tools 里
// 逐个列出允许 Agent 调用的只读工具；没列出的工具 Agent 看不到、也调不了。
// 同时，交给 MCP 服务的账号也应该是项目管理者创建的只读账号，两道保险。
type MCPServer struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// MiddlewareID 可选，说明它对应本环境登记的哪个中间件，只用于展示。
	MiddlewareID string `json:"middleware_id,omitempty"`
	// Transport 是连接方式：stdio 或 http。
	Transport string `json:"transport"`

	// —— stdio 方式 ——
	// Command 是 MCP 程序的绝对路径，Args 是启动参数。
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	// Env 是传给 MCP 程序的普通环境变量（例如 GRAFANA_URL）。
	Env map[string]string `json:"env,omitempty"`
	// SecretEnv 是传给 MCP 程序的敏感环境变量，值写凭据引用，
	// 例如 {"GRAFANA_SERVICE_ACCOUNT_TOKEN": "env:SIMPLEOPS_GRAFANA_TOKEN"}。
	SecretEnv map[string]string `json:"secret_env,omitempty"`

	// —— http 方式 ——
	// URL 是 MCP 服务地址，例如 http://127.0.0.1:8000/mcp。
	URL string `json:"url,omitempty"`
	// Headers 是普通请求头，SecretHeaders 的值写凭据引用，例如 {"Authorization": "Bearer file:/var/lib/simpleops-agent/credentials/github-token"}：
	// 引用前面可以带 "Bearer "，凭据里只存令牌本身；不带时引用的内容要自己包含 "Bearer " 前缀（旧写法）。见 SplitSecretHeader。
	Headers       map[string]string `json:"headers,omitempty"`
	SecretHeaders map[string]string `json:"secret_headers,omitempty"`

	// AllowedTools 是允许 Agent 调用的工具名，必须逐个列出，不支持通配符。
	AllowedTools []string `json:"allowed_tools"`
	// Access 是这个接入的权限级别，不填等于 "read_only"。第一版只接受 read_only。
	Access string `json:"access,omitempty"`
	// TimeoutSeconds 是单次工具调用的超时，默认 30 秒。
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
	// Knowledge 不为空表示这个 MCP 接入是一个知识库（RAGFlow、WeKnora、Onyx 等自带 MCP 检索的知识库）：
	// Agent 的“查知识库”会调用它的检索工具，结果和自家知识库的合在一起；检索工具不再单独作为一个工具给模型。
	Knowledge *MCPKnowledge `json:"knowledge,omitempty"`
}

// MCPKnowledge 说明怎么把一个 MCP 接入当知识库查。各家的检索工具名、参数名不一样，所以要写明。
type MCPKnowledge struct {
	// SearchTool 是检索工具，必须也写在 allowed_tools 里。例如 search、ragflow_retrieval、search_indexed_documents。
	SearchTool string `json:"search_tool"`
	// QueryArg 是问题放进哪个参数，不填是 query（RAGFlow 是 question）。
	QueryArg string `json:"query_arg,omitempty"`
	// TopKArg 是“最多返回几条”的参数名（可选，例如 top_k、limit），不填就不传。
	TopKArg string `json:"top_k_arg,omitempty"`
	// ExtraArgs 是每次都带上的固定参数，例如 RAGFlow 的 {"dataset_ids": ["..."]}。
	ExtraArgs map[string]any `json:"extra_args,omitempty"`
}

// secretHeaderPrefixes 是 secret_headers 的值里允许写在凭据引用前面的固定前缀。
var secretHeaderPrefixes = []string{"Bearer "}

// SplitSecretHeader 把 secret_headers 的一个值拆成固定前缀和凭据引用：
//
//	"Bearer file:/var/lib/simpleops-agent/credentials/github-token" → ("Bearer ", "file:/var/lib/…/github-token")
//	"env:SIMPLEOPS_MCP_TOKEN"                                        → ("", "env:SIMPLEOPS_MCP_TOKEN")
//
// 这样凭据里只需要存令牌本身，网页上交凭据时不用记得加 "Bearer "。
func SplitSecretHeader(value string) (prefix, ref string) {
	for _, p := range secretHeaderPrefixes {
		if strings.HasPrefix(value, p) {
			return p, strings.TrimPrefix(value, p)
		}
	}
	return "", value
}

// AlertSource 是一个告警来源：项目的监控系统（Alertmanager、Grafana、自己的脚本……）
// 通过 webhook 把告警推给 Agent，地址是
//
//	POST /api/v1/alerts/{项目ID}/{环境ID}/{告警来源ID}
//	Authorization: Bearer <令牌>
//
// 不同监控系统的请求格式不同，type 决定用哪个适配器解析（见 alerting 包）。
// 令牌由项目管理者生成，一份交给监控系统，一份交给 Agent（token_ref 指向它）。
type AlertSource struct {
	ID string `json:"id"`
	// Type 是告警系统的种类：alertmanager、grafana、generic（通用 JSON）。
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// MiddlewareID 可选，说明它对应本环境登记的哪个中间件（例如 alertmanager），只用于展示。
	MiddlewareID string `json:"middleware_id,omitempty"`
	// TokenRef 是 webhook 令牌的凭据引用，例如 "file:/etc/simpleops-agent/credentials/alert_webhook_token"。
	// 请求没有带对令牌时一律拒绝，防止别人伪造告警让 Agent 去“调查”。
	TokenRef string `json:"token_ref"`
	// AutoInvestigate 收到新告警时是否自动调查，不填等于 true。
	// 设成 false 时只建故障记录，由人在“故障”页面里点开再问。
	AutoInvestigate *bool `json:"auto_investigate,omitempty"`
	// Grouping 是告警归并规则，不填用默认规则：同一环境 10 分钟内、同一对象的告警归到一条故障，
	// 新故障等 60 秒再调查。见 AlertGrouping 和 docs/design/09“告警归并”。
	Grouping *AlertGrouping `json:"grouping,omitempty"`
}

// ShouldInvestigate 返回这个告警来源的新告警是否自动调查（默认是）。
func (s AlertSource) ShouldInvestigate() bool {
	return s.AutoInvestigate == nil || *s.AutoInvestigate
}

// AlertGrouping 是告警归并规则：同一根因引起的多条告警（一台机器挂了，端口、探针、Pod 就绪一起报）
// 归到同一条故障，只调查一次、只发一封调查结论。
//
//	"grouping": {"window_minutes": 10, "labels": ["instance", "host", "node", "namespace+service"], "wait_seconds": 60}
//
// 新告警到达时，先看同一环境里 window_minutes 分钟内新建、还没解决的故障，
// 有和它“同一对象”的告警（labels 里任何一项相同，或 Alertmanager 分组键相同）就挂到那条故障下，不新建故障。
// 规则用的是新告警所属告警来源的设置，所以 Grafana 和 Alertmanager 报同一台机器也能归到一起。
type AlertGrouping struct {
	// Disabled 为 true 时不归并：每条不同的告警各建一条故障（同一告警反复推送照旧只记次数）。
	Disabled bool `json:"disabled,omitempty"`
	// WindowMinutes 是归并窗口：故障新建后多少分钟内进来的同对象告警归到它下面。不填为 10，范围 1–1440。
	WindowMinutes int `json:"window_minutes,omitempty"`
	// Labels 是判断“同一对象”看哪些标签。一项可以是一个标签名，也可以用 + 连起来表示几个标签都相同才算
	// （例如 namespace+service）。instance、host、hostname、node、nodename 按机器比较：
	// 去掉协议、端口和路径，所以 10.0.0.5:9100 和 http://10.0.0.5:8080/healthz 算同一台机器。
	// 不填为 DefaultGroupingLabels。
	Labels []string `json:"labels,omitempty"`
	// IgnoreGroupKey 为 true 时不看 Alertmanager / Grafana 的分组键（groupKey）。
	IgnoreGroupKey bool `json:"ignore_group_key,omitempty"`
	// WaitSeconds 是新故障建好后等多久再开始自动调查，让同一批告警到齐、一起交给 Agent。
	// 不填为 60（关掉归并时为 0），范围 0–600。
	WaitSeconds *int `json:"wait_seconds,omitempty"`
}

// DefaultGroupingLabels 是默认判断“同一对象”看的标签。
var DefaultGroupingLabels = []string{"instance", "host", "node", "namespace+service"}

// 归并规则的默认值和范围。
const (
	DefaultGroupingWindow = 10 * time.Minute
	DefaultGroupingWait   = 60 * time.Second
	MaxGroupingWindowMin  = 1440
	MaxGroupingWaitSec    = 600
)

// GroupingRule 是补齐默认值后的归并规则。
type GroupingRule struct {
	Enabled     bool          // 是否归并
	Window      time.Duration // 归并窗口
	Labels      []string      // 判断同一对象的标签
	UseGroupKey bool          // 分组键相同也算同一对象
	Wait        time.Duration // 新故障等多久再调查
}

// GroupingRule 返回这个告警来源的归并规则（没写的项用默认值）。
func (s AlertSource) GroupingRule() GroupingRule {
	g := AlertGrouping{}
	if s.Grouping != nil {
		g = *s.Grouping
	}
	rule := GroupingRule{Enabled: !g.Disabled, Window: DefaultGroupingWindow, Labels: DefaultGroupingLabels,
		UseGroupKey: !g.IgnoreGroupKey, Wait: DefaultGroupingWait}
	if g.WindowMinutes > 0 {
		rule.Window = time.Duration(g.WindowMinutes) * time.Minute
	}
	if len(g.Labels) > 0 {
		rule.Labels = g.Labels
	}
	switch {
	case g.WaitSeconds != nil:
		rule.Wait = time.Duration(*g.WaitSeconds) * time.Second
	case g.Disabled:
		rule.Wait = 0 // 不归并时没有要等的同一批告警
	}
	return rule
}

// groupingLabelPattern 是 labels 里一项的写法：标签名，或用 + 连起来的几个标签名。
var groupingLabelPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\+[A-Za-z_][A-Za-z0-9_]*)*$`)

// validateGrouping 检查归并规则，返回问题列表。
func validateGrouping(g *AlertGrouping) []string {
	if g == nil {
		return nil
	}
	var problems []string
	if g.WindowMinutes < 0 || g.WindowMinutes > MaxGroupingWindowMin {
		problems = append(problems, fmt.Sprintf("grouping.window_minutes 要在 1–%d 之间（不填为 10）", MaxGroupingWindowMin))
	}
	if g.WaitSeconds != nil && (*g.WaitSeconds < 0 || *g.WaitSeconds > MaxGroupingWaitSec) {
		problems = append(problems, fmt.Sprintf("grouping.wait_seconds 要在 0–%d 之间（不填为 60）", MaxGroupingWaitSec))
	}
	if len(g.Labels) > 10 {
		problems = append(problems, "grouping.labels 最多 10 项")
	}
	for _, l := range g.Labels {
		if !groupingLabelPattern.MatchString(l) {
			problems = append(problems, fmt.Sprintf("grouping.labels 里的 %q 不是标签名（可以用 + 连起来，例如 namespace+service）", l))
		}
	}
	return problems
}

// Scope 是“项目 + 环境”，一次对话只能在一个 Scope 里查资源。
type Scope struct {
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
}

// String 返回 "项目/环境"，例如 "demo/dev"。
func (s Scope) String() string {
	return fmt.Sprintf("%s/%s", s.ProjectID, s.Environment)
}

// ResourceRef 返回某个资源的唯一标识，例如 "demo/dev/vm-01"。
func (s Scope) ResourceRef(resourceID string) string {
	return fmt.Sprintf("%s/%s/%s", s.ProjectID, s.Environment, resourceID)
}

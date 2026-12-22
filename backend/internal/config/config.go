// Package config 读取后端服务自己的运行配置（configs/config.yaml）。
//
// 这里只放“服务怎么跑”的设置：监听端口、数据库、大模型、超时时间等。
// “要管理哪些服务器和中间件”属于资源登记，放在 inventory 包，不放这里。
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// Config 是整个配置文件的结构，和 configs/config.example.yaml 一一对应。
type Config struct {
	// DataDir 是程序自己的可写数据目录，存放网页上保存的模型设置所用的加密密钥、
	// 网页上交给 Agent 的凭据（credentials/）等。必须只有运行账号能读写。
	DataDir   string          `yaml:"data_dir"`
	Server    ServerConfig    `yaml:"server"`
	Database  DatabaseConfig  `yaml:"database"`
	Inventory InventoryConfig `yaml:"inventory"`
	Model     ModelConfig     `yaml:"model"`
	Agent     AgentConfig     `yaml:"agent"`
	SSH       SSHConfig       `yaml:"ssh"`
	Incidents IncidentsConfig `yaml:"incidents"`
	// ProductDocs 是 SimpleOps 官方文档的来源（Agent 的 read_simpleops_docs 工具用）。
	ProductDocs ProductDocsConfig `yaml:"product_docs"`
	// DevAssistant 是运维开发助手（网页上的“开发”，Beta）的开关。
	DevAssistant DevAssistantConfig `yaml:"dev_assistant"`
	// Knowledge 是自家知识库（SimpleOps Knowledge，单独安装的另一个程序）的地址和接口令牌，可以不写。
	// 网页“设定 › 知识库”里保存过就以网页为准。知识库平台自己的配置文件不用这一段。
	Knowledge KnowledgeConfig `yaml:"knowledge"`
}

// KnowledgeConfig 是 Agent 连接自家知识库平台的设置。
type KnowledgeConfig struct {
	// URL 是 Agent 能连到的知识库平台地址，例如 http://127.0.0.1:18900。
	URL string `yaml:"url"`
	// TokenRef 是知识库平台发的接口令牌（角色选“运维”）的凭据引用，例如 env:SIMPLEOPS_KNOWLEDGE_TOKEN。
	TokenRef string `yaml:"token_ref"`
}

// DevAssistantConfig 是运维开发助手（Beta）的开关。默认开；写 enabled: false 后网页上不显示“开发”入口，
// 开发单的接口也不提供（返回 404），已有的开发单留在数据库里，重新打开后还在。
type DevAssistantConfig struct {
	Enabled *bool `yaml:"enabled"`
}

// On 报告开发助手是否开着：没写 enabled 时算开。
func (d DevAssistantConfig) On() bool { return d.Enabled == nil || *d.Enabled }

// ServerConfig 是 HTTP 服务的设置。
type ServerConfig struct {
	// Listen 是监听地址，例如 "0.0.0.0:8080"。
	Listen string `yaml:"listen"`
	// AccessTokenRef 是安装令牌的凭据引用：服务器上的脚本调用接口时带上
	// "Authorization: Bearer <令牌>"，身份是管理员。网页用账号密码登录（access 包）。
	// 留空表示不校验、网页也不用登录，只适合本机开发。
	AccessTokenRef string `yaml:"access_token_ref"`
	// WebDir 一般留空：网页已经编进程序里，后端顺便提供网页，部署时只需开一个端口。
	// 开发时填前端打包产物（frontend/dist）所在目录，目录存在就改用它，改了前端不用重新编译后端。
	WebDir string `yaml:"web_dir"`
	// TrustedProxies 是放在 Agent 前面的反向代理（nginx、负载均衡）的 IP 或网段，例如 ["127.0.0.1", "10.0.0.0/24"]。
	// 只有从这些地址来的请求，才认请求头里的 X-Forwarded-For / X-Real-IP 当作用户的真实地址；
	// 留空（默认）一律用 TCP 连接的地址——否则谁都能伪造这个头，绕过登录限速、让操作日志记错来源。
	TrustedProxies []string `yaml:"trusted_proxies"`
	// PublicURL 是用户浏览器打开网页的地址（知识库平台用：MCP 检索结果里的原文地址、Agent 侧栏“知识库”跳过去的地址），
	// 例如 https://kb.example.com。不填时结果里给相对地址。Agent 的通知链接用 incidents.public_url。
	PublicURL string `yaml:"public_url"`
	// TLS 填了证书和私钥就直接用 HTTPS 提供网页和接口。别的机器要连（不是只监听本机）时必须走 HTTPS：
	// 要么填这里，要么放在做 HTTPS 的反向代理（Nginx、Caddy、负载均衡）后面。
	TLS TLSConfig `yaml:"tls"`
}

// TLSConfig 是 HTTPS 证书。两项都填才生效，只填一项启动时报错。
type TLSConfig struct {
	// CertFile 是证书文件（PEM，含中间证书），例如 /etc/simpleops-agent/tls/server.crt。
	CertFile string `yaml:"cert_file"`
	// KeyFile 是私钥文件（PEM），只有运行账号能读。
	KeyFile string `yaml:"key_file"`
}

// Enabled 表示配了证书，走 HTTPS。
func (t TLSConfig) Enabled() bool { return t.CertFile != "" && t.KeyFile != "" }

// DatabaseConfig 是数据库设置。数据库只支持 PostgreSQL（15 以上，不需要 pgvector），
// 设计见 docs/design/12-RAG知识库与数据库设计.md。
type DatabaseConfig struct {
	// Mode 只影响页面显示和备份信息，连接方式都一样。程序和数据库是分开的，新装都是 external；
	// builtin 是早期测试版（安装脚本在本机起数据库）留下的写法，还认，但不再用。
	Mode string `yaml:"mode"`
	// URLRef 是连接串的凭据引用（file: 或 env:），给自动部署（Docker、K8s、Ansible）用。
	// 不填、或者引用的文件 / 环境变量还不存在时，程序启动后由管理员在网页上填数据库地址
	// （存在 data_dir/database.json 里，加密），见 internal/dbsetup。
	// 连接串可以是 postgres://用户:密码@主机:端口/库名?sslmode=disable，
	// 也可以是 host=… port=… user=… password=… dbname=… 的写法。
	URLRef string `yaml:"url_ref"`
	// URL 直接写连接串，只适合本机开发（没有密码的本地库）。URLRef 填了以 URLRef 为准。
	URL string `yaml:"url"`
	// MaxOpenConns 是最多同时打开几个连接（内置数据库的 max_connections 是 30，留出余量）。
	MaxOpenConns int `yaml:"max_open_conns"`
	// MaxIdleConns 是空闲时保留几个连接。
	MaxIdleConns int `yaml:"max_idle_conns"`
	// BackupDir 是内置数据库每日备份的目录，“设定 › 数据库”从这里读备份情况。外部数据库不用填。
	BackupDir string `yaml:"backup_dir"`
}

// 数据库部署方式。
const (
	DatabaseBuiltin  = "builtin"
	DatabaseExternal = "external"
)

// InventoryConfig 指明资源登记文件的位置。
type InventoryConfig struct {
	Path string `yaml:"path"`
}

// ModelConfig 是大模型设置。
type ModelConfig struct {
	// Provider 可选：
	//   "demo"              —— 内置演示模型，不需要 key，按关键词调用工具，用于联调和测试；
	//   "openai_compatible" —— 任何兼容 OpenAI 接口的模型（DeepSeek、通义千问、Ollama 等）。
	//
	// 这里是“启动时的默认模型”。在网页“模型设置”里保存过之后，以网页上的设置为准（存在数据库里）。
	Provider string `yaml:"provider"`
	// BaseURL 是模型服务地址，例如 DeepSeek 为 "https://api.deepseek.com"。
	BaseURL string `yaml:"base_url"`
	// Model 是模型名称，例如 "deepseek-chat"。
	Model string `yaml:"model"`
	// APIKeyRef 是 API Key 的凭据引用，例如 "env:SIMPLEOPS_MODEL_API_KEY"。
	APIKeyRef string `yaml:"api_key_ref"`
	// Streaming 为 true 时逐字输出答复。
	Streaming bool `yaml:"streaming"`
	// TimeoutSeconds 是等模型开始回应的上限（秒）：从发出请求到收到第一段输出（思考过程也算）。
	// 不逐字输出（streaming: false）时，整个答复要写完才会返回，它就是整次调用的上限。
	// 逐字输出时，开始回应以后不再限制总时长，改由 StreamIdleTimeoutSeconds 判断是不是卡住了。
	TimeoutSeconds int `yaml:"timeout_seconds"`
	// StreamIdleTimeoutSeconds 是逐字输出开始以后，连续多久没有任何新输出（思考过程也算）才算断了（秒）。
	// 只要模型还在输出就一直等：查了很多资料、要写很长的答复也不会因为总时长被掐断。
	// 断了先自动重试（重试次数在“设定 › 并发与重试”里），见 internal/llm/stream_timeout.go。
	StreamIdleTimeoutSeconds int `yaml:"stream_idle_timeout_seconds"`
	// ExtraFields 会原样加进每次请求的 JSON 里，用来设置某家模型特有的参数。
	// 例如 DeepSeek 默认开启“思考模式”，带工具调用时要求回传思考内容，
	// 我们的多轮历史不保存思考内容，所以用 {"thinking": {"type": "disabled"}} 关掉它。
	ExtraFields map[string]any `yaml:"extra_fields"`
	// CatalogURL 是公开模型目录的地址：网页上“添加模型”取不到厂商的模型列表（没填 key、厂商没有列表接口）时，
	// 从这里读这一家有哪些模型。留空用社区维护的 models.dev；填 off 不用（内网连不上外网时）。
	CatalogURL string `yaml:"catalog_url"`
}

// AgentConfig 是 Agent 行为设置。
//
// 网页会话不设轮数上限：有人看着，命令又都过只读白名单，风险很低；觉得跑偏了随时点“停止”，
// 后端会真正中断这一轮。没人看着的场景必须限制轮数和 token，
// 例如告警触发的自动调查，它的上限在 incidents 里配置。
type AgentConfig struct {
	// MaxConcurrentTurns 是全局同时进行的回答最多几个（网页提问、故障自动调查、记忆摘要都算），
	// 多出来的排队，页面显示“排队中”。防止多人同时提问时被模型厂商限流、把小机器的内存吃满。0 表示不限。
	MaxConcurrentTurns int `yaml:"max_concurrent_turns"`
	// Memory 是会话的记忆：发给模型的是“较早内容的摘要 + 最近的原话”（见 docs/design/14）。
	Memory MemoryConfig `yaml:"memory"`
	// Unattended 是网页回答在页面关掉以后（没人看着）的上限：页面断开 1 分钟后生效，又有人打开看时不再生效。
	// 有人看着的会话不设上限，长期会话靠记忆摘要一直聊下去。
	Unattended UnattendedConfig `yaml:"unattended"`
	// LocalModelNotice 是本地模型的提醒线：一次回答跑得久、用得多时提醒一次，不打断（本地模型不限 token）。
	LocalModelNotice LocalModelNoticeConfig `yaml:"local_model_notice"`
	// ToolCatalog 是按需带工具说明（rc.12，docs/design/29）：接的 MCP 工具多时，每次调用模型只带一部分工具的完整说明。
	ToolCatalog ToolCatalogConfig `yaml:"tool_catalog"`
	// UserMemory 是个人记忆（docs/design/32）：每个人的偏好、习惯、他说过的情况、纠正，按人隔离，只在个人会话里用。
	UserMemory UserMemoryConfig `yaml:"user_memory"`
}

// UserMemoryConfig 是个人记忆的设置。零值的项用默认值（usermemory.Config）。
type UserMemoryConfig struct {
	// Enabled 为 false 时整个功能不开（没有“我的记忆”页，对话不用记忆）。默认开；每个环境还能在记忆页上单独关。
	Enabled *bool `yaml:"enabled"`
	// DefaultOff 为 true 时，环境没在记忆页上单独设过就不开。
	DefaultOff bool `yaml:"default_off"`
	// MaxPerEnv 是每人每个环境最多多少条（默认 300）。
	MaxPerEnv int `yaml:"max_per_env"`
	// HalfLifeDays 是没被再次证实的记忆权重减半要多少天（默认 60）。
	HalfLifeDays int `yaml:"half_life_days"`
	// NightlyHour 是每晚整理在环境时区的几点（默认 3；零点写 24）。
	NightlyHour int `yaml:"nightly_hour"`
	// NightlyMaxTokens、NightlyMaxCalls 是外部模型一次整理的上限（默认 5 万 token、6 次调用）。
	NightlyMaxTokens int `yaml:"nightly_max_tokens"`
	NightlyMaxCalls  int `yaml:"nightly_max_calls"`
	// LocalMaxCalls、LocalMaxMinutes 是本地模型一次整理的上限：本地模型不限 token（默认 30 次调用、120 分钟）。
	LocalMaxCalls   int `yaml:"local_max_calls"`
	LocalMaxMinutes int `yaml:"local_max_minutes"`
}

// On 判断个人记忆开没开（没写时开）。
func (c UserMemoryConfig) On() bool { return c.Enabled == nil || *c.Enabled }

// ToolCatalogConfig 是按需带工具说明的设置。
type ToolCatalogConfig struct {
	// Over 是本轮 MCP 工具超过多少个时，只给模型一份目录（名字 + 一句话说明），要用时再加载完整说明。
	// 0 表示一直全部带上（和 rc.11 以前一样）。
	Over int `yaml:"over"`
	// Preload 是开头最多带几个预选工具的完整说明（按过去同类问题学到的；技能里提到的另算）。
	Preload int `yaml:"preload"`
}

// UnattendedConfig 是页面关掉以后那次回答的上限，到了就根据已经查到的结果给阶段性答复。
type UnattendedConfig struct {
	// MaxIterations 是整次回答最多几轮（模型每调用一批工具算一轮），本地模型、外部模型都管。
	MaxIterations int `yaml:"max_iterations"`
	// MaxTokens 是整次回答最多用多少 token（输入 + 输出），只管外部模型（按 token 收钱的第三方接口）。
	MaxTokens int `yaml:"max_tokens"`
}

// LocalModelNoticeConfig 是本地模型的提醒线。两项都是 0 表示不提醒。
type LocalModelNoticeConfig struct {
	Minutes int `yaml:"minutes"` // 一次回答跑了多少分钟
	Tokens  int `yaml:"tokens"`  // 一次回答用了多少 token
}

// MemoryConfig 是会话记忆的设置。token 都是按字数估算的（汉字一个算一个，英文约 4 个字符一个）。
type MemoryConfig struct {
	// RecentTokens 是每次提问带上的最近原话最多多少 token。更早的内容在回答结束后并进摘要。
	RecentTokens int `yaml:"recent_tokens"`
	// SummaryChars 是摘要最多多少字。
	SummaryChars int `yaml:"summary_chars"`
	// ToolResultTokens 是一次回答里工具结果累计超过多少 token 时，把较早的工具结果换成摘要（单次长调查用）。
	ToolResultTokens int `yaml:"tool_result_tokens"`
	// UnattendedToolResultTokens 是没人看着的回答（故障自动调查、任务）里同一件事的门槛，比上面小：
	// 这些回答有 token 上限，旧结果每调用一次模型都要重发，早点压缩能多查几步。0 表示和 tool_result_tokens 一样。
	UnattendedToolResultTokens int `yaml:"unattended_tool_result_tokens"`
}

// SSHConfig 是只读命令执行的设置。
type SSHConfig struct {
	// CommandTimeoutSeconds 是单条命令的最长执行时间（秒）。
	CommandTimeoutSeconds int `yaml:"command_timeout_seconds"`
	// MaxOutputBytes 是单条命令最多保留多少字节输出，超出部分截断。
	MaxOutputBytes int `yaml:"max_output_bytes"`
	// MaxConcurrentPerHost 是同一台主机最多同时执行几条命令，多出来的排队。
	// 小机器上几条 kubectl 一起跑容易互相拖到超时，默认 2。
	MaxConcurrentPerHost int `yaml:"max_concurrent_per_host"`
	// CredentialPaths 是本站额外的凭据路径（绝对路径，文件或目录，不带通配符），例如 /opt/app/conf/prod。
	// 只读命令不读这些文件的内容（cat、tail、grep 等会被拒绝），ls、stat 照常能看。
	// 名字带 token、secret、password 的文件和 .pgpass、kubeconfig 等常见凭据不用写，程序自己认得（sshexec/credential_files.go）。
	CredentialPaths []string `yaml:"credential_paths"`
}

// IncidentsConfig 是故障自动调查的设置。
//
// 收到告警后的自动调查没人看着，所以必须有上限：到了轮数或 token 上限就停下，
// 根据已经查到的结果给出阶段性结论，不会无休止地查下去。
type IncidentsConfig struct {
	// MaxIterations 是一次自动调查最多几轮（模型每调用一次工具算一轮）。
	MaxIterations int `yaml:"max_iterations"`
	// MaxTokens 是一次自动调查最多消耗多少 token（输入 + 输出），只管外部模型；本地模型不限 token，跑得久、用得多时提醒。
	// 默认 30 万：每次调用模型都要带上系统说明、全部工具说明和前面的结果，接了几十个 MCP 工具时一次就要 2 万左右。
	// 新建任务的 token 上限也默认取这个值。
	MaxTokens int `yaml:"max_tokens"`
	// TimeoutMinutes 是一次自动调查最长多少分钟（本地模型不按时长掐断，只提醒）。
	TimeoutMinutes int `yaml:"timeout_minutes"`
	// PublicURL 是网页的访问地址（例如 http://192.0.2.10:18800），通知里的故障、任务运行链接用它拼出来。
	// 通知默认不带链接，“设定 › 通知”里打开“通知里带 SimpleOps 链接”后才用（见 notify/options.go）。
	PublicURL string `yaml:"public_url"`
	// RefireReinvestigateHours：告警恢复后又发生时，距上次调查超过几小时就重新调查一次并发通知（默认 4）。
	// 同一故障反复“恢复—又发生”时最多每这么久调查一次；0 表示不自动重新调查，只记次数。
	RefireReinvestigateHours int `yaml:"refire_reinvestigate_hours"`
}

// defaultProductDocsURL 是默认从哪里联网取手册：项目在 GitHub 上的仓库。
const defaultProductDocsURL = "https://raw.githubusercontent.com/zed123-hub/simpleops-agent"

// ProductDocsConfig 是 SimpleOps 官方文档（使用手册）的来源。
//
// 官方文档不进知识库：放在 GitHub 仓库的 docs/manual/ 里，Agent 按程序版本的 tag 联网取；
// 上不了网时读安装包里的副本（安装目录下的 docs/manual）。见 productdocs 包。
type ProductDocsConfig struct {
	// Enabled 为 false 时不给 Agent 这个工具（默认 true）。也可以在资源管理的内置工具开关里关掉。
	Enabled bool `yaml:"enabled"`
	// BaseURL 是联网取文档的地址前缀，例如 https://raw.githubusercontent.com/<用户名>/<仓库>；
	// 可以换成镜像、公司自己的 Git 服务器或放了 docs/manual 的静态站点。默认是项目的 GitHub 仓库；写成空字符串表示不联网，只读副本。
	BaseURL string `yaml:"base_url"`
	// WebURL 是给人看的网页地址前缀（来源里的链接），例如 https://github.com/<用户名>/<仓库>。
	// 留空时按 base_url 推算（raw.githubusercontent.com 能推算出 github.com）。
	WebURL string `yaml:"web_url"`
	// LocalDir 是安装包副本目录，相对路径按程序的工作目录（服务里是安装目录）算。
	LocalDir string `yaml:"local_dir"`
	// Offline 为 true 时不联网，只读副本（装在内网时推荐，省得每次等超时）。
	Offline bool `yaml:"offline"`
	// TimeoutSeconds 是联网取一页的超时（秒）。
	TimeoutSeconds int `yaml:"timeout_seconds"`
}

// Load 读取并校验配置文件，没填的项用默认值补上。
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}

	cfg := defaults()
	if err := yaml.Unmarshal(raw, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("配置文件 %s 有误: %w", path, err)
	}
	return cfg, nil
}

// defaults 返回一份默认配置。配置文件里写了的值会覆盖这里的值。
func defaults() *Config {
	return &Config{
		DataDir:   "data",
		Server:    ServerConfig{Listen: "127.0.0.1:8080"},
		Database:  DatabaseConfig{Mode: DatabaseExternal, MaxOpenConns: 10, MaxIdleConns: 2},
		Inventory: InventoryConfig{Path: "configs/inventory.json"},
		Model: ModelConfig{
			Provider:                 "demo",
			Streaming:                true,
			TimeoutSeconds:           120,
			StreamIdleTimeoutSeconds: defaultStreamIdleSeconds,
		},
		Agent: AgentConfig{MaxConcurrentTurns: 3,
			Memory:           MemoryConfig{RecentTokens: 8000, SummaryChars: 1200, ToolResultTokens: 60000, UnattendedToolResultTokens: 20000},
			Unattended:       UnattendedConfig{MaxIterations: 50, MaxTokens: DefaultMaxTokens},
			LocalModelNotice: LocalModelNoticeConfig{Minutes: 10, Tokens: 1000000},
			ToolCatalog:      ToolCatalogConfig{Over: 10, Preload: 8}},
		SSH:       SSHConfig{CommandTimeoutSeconds: 30, MaxOutputBytes: 64 * 1024, MaxConcurrentPerHost: 2},
		Incidents: IncidentsConfig{MaxIterations: 12, MaxTokens: DefaultMaxTokens, TimeoutMinutes: 10, RefireReinvestigateHours: 4},
		// 手册默认按程序版本的 tag 从项目的 GitHub 仓库取，取不到读安装包副本
		ProductDocs: ProductDocsConfig{Enabled: true, BaseURL: defaultProductDocsURL, LocalDir: "docs/manual", TimeoutSeconds: 5},
	}
}

// DefaultMaxTokens 是没人看着时一次运行的默认 token 上限（只管外部模型）。rc.7 以前是 8 万，
// 接了几十个 MCP 工具后只够调用三四次模型，rc.8 起改成 30 万。
const DefaultMaxTokens = 300000

// validate 检查配置里明显的错误，尽早在启动时报出来。
func (c *Config) validate() error {
	if err := c.Database.normalize(); err != nil {
		return err
	}
	for _, p := range c.Server.TrustedProxies {
		if !validProxy(p) {
			return fmt.Errorf("server.trusted_proxies 里的 %q 不是 IP 也不是网段（例如 127.0.0.1、10.0.0.0/24）", p)
		}
	}

	switch c.Model.Provider {
	case "demo":
	case "openai_compatible":
		if c.Model.BaseURL == "" || c.Model.Model == "" {
			return fmt.Errorf("model.provider 为 openai_compatible 时必须填写 base_url 和 model")
		}
		if err := secretref.Validate(c.Model.APIKeyRef); err != nil {
			return fmt.Errorf("model.api_key_ref: %w", err)
		}
	default:
		return fmt.Errorf("model.provider 只能是 demo 或 openai_compatible，当前是 %q", c.Model.Provider)
	}

	// 下面这些引用是可选的，填了才校验写法。
	optionalRefs := map[string]string{
		"server.access_token_ref": c.Server.AccessTokenRef,
		"database.url_ref":        c.Database.URLRef,
	}
	for field, ref := range optionalRefs {
		if ref == "" {
			continue
		}
		if err := secretref.Validate(ref); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
	}

	if c.DataDir == "" {
		return fmt.Errorf("data_dir 不能为空")
	}
	if c.SSH.CommandTimeoutSeconds <= 0 || c.SSH.MaxOutputBytes <= 0 {
		return fmt.Errorf("ssh.command_timeout_seconds、ssh.max_output_bytes 必须大于 0")
	}
	for i, p := range c.SSH.CredentialPaths {
		// ~ 只有在开头才会被展开，而开头必须是 /，所以路径中间的 ~ 是普通字符，可以写。
		if !strings.HasPrefix(p, "/") || path.Clean(p) == "/" || strings.ContainsAny(p, "*?[]") ||
			strings.TrimSpace(p) != p || strings.ContainsFunc(p, unicode.IsControl) {
			return fmt.Errorf("ssh.credential_paths 第 %d 项 %q 写法不对：要写服务器上的绝对路径（以 / 开头、不能只写 /），不能用通配符，前后不能有空格", i+1, p)
		}
	}
	// 自动调查没人看着，上限必须是正数，不能写 0 表示不限。
	if c.Incidents.MaxIterations <= 0 || c.Incidents.MaxTokens <= 0 || c.Incidents.TimeoutMinutes <= 0 {
		return fmt.Errorf("incidents.max_iterations、max_tokens、timeout_minutes 必须大于 0（自动调查没人看着，必须有上限）")
	}
	if c.Agent.Unattended.MaxIterations < 0 || c.Agent.Unattended.MaxTokens < 0 {
		return fmt.Errorf("agent.unattended.max_iterations、max_tokens 不能是负数（0 表示页面关掉后也不限这一项）")
	}
	if c.Agent.LocalModelNotice.Minutes < 0 || c.Agent.LocalModelNotice.Tokens < 0 {
		return fmt.Errorf("agent.local_model_notice.minutes、tokens 不能是负数（0 表示不看这一项）")
	}
	if (c.Server.TLS.CertFile == "") != (c.Server.TLS.KeyFile == "") {
		return fmt.Errorf("server.tls 的 cert_file 和 key_file 要一起填（只填了一项）")
	}
	if c.Incidents.RefireReinvestigateHours < 0 {
		return fmt.Errorf("incidents.refire_reinvestigate_hours 不能是负数（0 表示告警恢复后又发生时不自动重新调查）")
	}
	if c.ProductDocs.TimeoutSeconds <= 0 {
		c.ProductDocs.TimeoutSeconds = 5
	}
	// 以前装的 config.yaml 没有 stream_idle_timeout_seconds：用默认值。写成 0 或负数也按默认值算（不能“不限”：
	// 连接真的断了没有任何报错时，靠它发现并重试）。
	if c.Model.StreamIdleTimeoutSeconds <= 0 {
		c.Model.StreamIdleTimeoutSeconds = defaultStreamIdleSeconds
	}
	if c.Model.TimeoutSeconds <= 0 {
		c.Model.TimeoutSeconds = 120
	}
	return nil
}

// defaultStreamIdleSeconds 是逐字输出时“连续多久没有新输出算断了”的默认值。
// 思考型模型思考时也在一直输出思考过程，本地模型用 CPU 跑也是一个字一个字地出，正常情况下不会停这么久。
const defaultStreamIdleSeconds = 300

// normalize 检查数据库设置，并补上默认值。
func (d *DatabaseConfig) normalize() error {
	// 地址可以不填：没填（或引用的文件还不存在）时程序以“接数据库”模式启动，管理员在网页上填。
	switch d.Mode {
	case "":
		d.Mode = DatabaseExternal
	case DatabaseBuiltin, DatabaseExternal:
	default:
		return fmt.Errorf("database.mode 只能是 builtin（内置）或 external（外部），当前是 %q", d.Mode)
	}
	if d.MaxOpenConns <= 0 {
		d.MaxOpenConns = 10
	}
	if d.MaxIdleConns < 0 || d.MaxIdleConns > d.MaxOpenConns {
		d.MaxIdleConns = 2
	}
	return nil
}

// ModelTimeout 返回等模型开始回应的上限（不逐字输出时是整次调用的上限），见 ModelConfig.TimeoutSeconds。
func (c *Config) ModelTimeout() time.Duration {
	return time.Duration(c.Model.TimeoutSeconds) * time.Second
}

// ModelCatalogURL 返回公开模型目录的地址，空字符串表示不用（配置里写了 off），见 ModelConfig.CatalogURL。
func (c *Config) ModelCatalogURL() string {
	switch u := strings.TrimSpace(c.Model.CatalogURL); strings.ToLower(u) {
	case "":
		return "https://models.dev/api.json"
	case "off", "false", "none":
		return ""
	default:
		return u
	}
}

// ModelStreamIdleTimeout 返回逐字输出时“连续多久没有新输出算断了”，见 ModelConfig.StreamIdleTimeoutSeconds。
func (c *Config) ModelStreamIdleTimeout() time.Duration {
	return time.Duration(c.Model.StreamIdleTimeoutSeconds) * time.Second
}

// RefireCooldown 返回告警恢复后又发生时重新调查的最短间隔，0 表示不自动重新调查。
func (c *Config) RefireCooldown() time.Duration {
	return time.Duration(c.Incidents.RefireReinvestigateHours) * time.Hour
}

// LocalNoticeAfter 返回本地模型提醒线里的时长，0 表示不看时长。
func (c *Config) LocalNoticeAfter() time.Duration {
	return time.Duration(c.Agent.LocalModelNotice.Minutes) * time.Minute
}

// IncidentTimeout 返回一次自动调查的最长时间。
func (c *Config) IncidentTimeout() time.Duration {
	return time.Duration(c.Incidents.TimeoutMinutes) * time.Minute
}

// ProductDocsTimeout 返回联网取一页官方文档的超时时间。
func (c *Config) ProductDocsTimeout() time.Duration {
	return time.Duration(c.ProductDocs.TimeoutSeconds) * time.Second
}

// CommandTimeout 返回单条只读命令的超时时间。
func (c *Config) CommandTimeout() time.Duration {
	return time.Duration(c.SSH.CommandTimeoutSeconds) * time.Second
}

// ConnString 返回数据库连接串（url_ref 优先于 url）。连接串里有密码，不要打印到日志。
func (d DatabaseConfig) ConnString() (string, error) {
	if d.URLRef != "" {
		if !d.refPresent() {
			return "", ErrNoDatabase
		}
		url, err := secretref.Resolve(d.URLRef)
		if err != nil {
			return "", fmt.Errorf("读取数据库连接串（%s）失败: %w", d.URLRef, err)
		}
		return strings.TrimSpace(url), nil
	}
	if strings.TrimSpace(d.URL) == "" {
		return "", ErrNoDatabase
	}
	return d.URL, nil
}

// ErrNoDatabase 表示还没接数据库：配置里没写地址，或者引用的文件 / 环境变量还不存在。
// 这时程序以“接数据库”模式启动，由管理员在网页上填地址（见 internal/dbsetup）。
var ErrNoDatabase = errors.New("还没有接数据库")

// refPresent 说明 url_ref 指向的东西在不在：文件不存在、环境变量没设都算“还没接”，不算出错。
func (d DatabaseConfig) refPresent() bool {
	switch {
	case strings.HasPrefix(d.URLRef, "file:"):
		info, err := os.Stat(strings.TrimPrefix(d.URLRef, "file:"))
		return err == nil && info.Size() > 0
	case strings.HasPrefix(d.URLRef, "env:"):
		return os.Getenv(strings.TrimPrefix(d.URLRef, "env:")) != ""
	}
	return true
}

// validProxy 判断可信反向代理的写法：一个 IP 或一个网段。
func validProxy(p string) bool {
	p = strings.TrimSpace(p)
	if net.ParseIP(p) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(p)
	return err == nil
}

// LoopbackListen 判断监听地址是不是只有本机能连（127.0.0.1、::1、localhost）。
// ":18800"、"0.0.0.0:18800" 这类监听所有网卡的、写主机名的、写不出主机部分的，都按“别的机器也能连”算。
func LoopbackListen(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CheckListenToken 是启动前的安全检查：没有安装令牌时网页不用登录、谁都是根账号，
// 这种模式只能监听本机地址；监听别的地址就必须配 server.access_token_ref，否则拒绝启动。
func CheckListenToken(listen string, hasToken bool) error {
	if hasToken || LoopbackListen(listen) {
		return nil
	}
	return fmt.Errorf("监听地址 %s 别的机器也能连，但没有配置安装令牌（server.access_token_ref）："+
		"这样网页不用登录、任何人都能当根账号使用。请配置安装令牌，或把 server.listen 改成 127.0.0.1:端口 只在本机开发", listen)
}

package agent

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/logsource"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// buildInstruction 生成系统提示词：告诉模型它是谁、在哪个环境、今天几号、有哪些资源、必须遵守哪些规则。
// 提示词的文字在 internal/prompts/agent/system.tmpl（和它引用的几个文件），这里只准备要填进去的数据。
//
// 提示词里只放资源的 ID、名称、角色、Prometheus 标签和日志标签，不放地址、账号和凭据。
// 本轮用不了的 MCP 接入（连不上、在资源管理里停用）和停用的工具也写进去，避免模型把“查不了”说成“没问题”。
// 技能那一段由调用方接在后面（见 Runner.Run），放在工作规则之后，并写明以工作规则为准。
//
// lang 决定答复用什么语言写（见 answerLanguage）；提示词本身始终是中文。
func buildInstruction(project *inventory.Project, env *inventory.Environment, scope inventory.Scope, ts *tools.Toolset,
	lang AnswerLanguage, now time.Time) string {
	localNow := envTime(env, now)

	data := instructionData{
		ProjectName: project.Name, EnvName: env.Name, Scope: scope.String(),
		ProjectDescription: oneLine(project.Description), EnvDescription: oneLine(env.Description),
		Today: localNow.Format("2006-01-02"), Timezone: env.Timezone, UTCOffset: localNow.Format("UTC-07:00"),
		Unavailable: ts.Unavailable, Disabled: ts.Disabled,
		Knowledge: ts.Knowledge, ProductDocs: ts.ProductDocs, VendorDocs: ts.VendorDocs, Logs: ts.Logs,
		languageData: newLanguageData(lang),
		CrossEnvOff:  ts.CrossEnvOff, Compare: ts.Compare,
	}
	for _, h := range env.Hosts {
		line := hostLine{ID: h.ID, Name: h.Name, Roles: h.Roles}
		if len(h.PrometheusLabels) > 0 {
			line.PrometheusLabels = formatLabelHint(h.PrometheusLabels)
		}
		if ts.Logs && len(h.LogLabels) > 0 {
			line.LogLabels = formatLabelHint(h.LogLabels)
		}
		data.Hosts = append(data.Hosts, line)
	}
	for _, m := range env.Middlewares {
		line := middlewareLine{ID: m.ID, Type: m.Type, Name: m.Name,
			Prometheus: m.Type == inventory.MiddlewarePrometheus, LogSource: m.IsLogSource(), Grafana: m.Type == inventory.MiddlewareGrafana}
		for _, s := range env.MCPServers {
			if s.MiddlewareID == m.ID {
				line.MCPServers = append(line.MCPServers, s.ID)
			}
		}
		data.Middlewares = append(data.Middlewares, line)
		if m.IsLogSource() {
			name, dialect := logsource.Describe(m.Type)
			data.LogSources = append(data.LogSources, logSourceLine{ID: m.ID, Name: name, Dialect: dialect})
			data.UsesLogQL = data.UsesLogQL || dialect == "LogQL"
		}
	}
	for _, s := range env.MCPServers {
		data.MCPServers = append(data.MCPServers, mcpLine{ID: s.ID, Name: s.Name, Description: s.Description})
	}
	data.Catalog = ts.Catalog
	for _, p := range ts.Preloaded {
		data.Preloaded = append(data.Preloaded, p.Name)
	}
	for _, s := range ts.OtherEnvs {
		data.OtherEnvs = append(data.OtherEnvs, envLine{ID: s.Environment, Name: s.EnvironmentName, Description: oneLine(s.Description)})
	}
	for _, s := range ts.Isolated {
		data.Isolated = append(data.Isolated, envLine{ID: s.Environment, Name: s.EnvironmentName})
	}
	return prompts.Render("agent/system.tmpl", data)
}

// buildAnswerInstruction 生成整理阶段性答复时用的系统提示词（prompts/agent/answer-system.tmpl）。
// 那一步不再调用工具，完整的系统提示词里大半是工具目录和“怎么查”的规则，带着只会挤占写结论的额度
// （有一次调查在 3 万的上限下查完了，写结论时只剩一千左右的输出，思考型模型一个字没写出来）。
// 这里只留环境、写答复的规则（和工作规则共用正文）和答复格式。
func buildAnswerInstruction(project *inventory.Project, env *inventory.Environment, scope inventory.Scope,
	lang AnswerLanguage, now time.Time) string {
	localNow := envTime(env, now)
	data := instructionData{
		ProjectName: project.Name, EnvName: env.Name, Scope: scope.String(),
		Today: localNow.Format("2006-01-02"), Timezone: env.Timezone, UTCOffset: localNow.Format("UTC-07:00"),
		languageData: newLanguageData(lang),
	}
	for _, h := range env.Hosts {
		data.Hosts = append(data.Hosts, hostLine{ID: h.ID, Name: h.Name})
	}
	return prompts.Render("agent/answer-system.tmpl", data)
}

// envTime 把 now 换成环境的时区（时区写错时用服务器的）。
func envTime(env *inventory.Environment, now time.Time) time.Time {
	location, err := time.LoadLocation(env.Timezone)
	if err != nil {
		location = time.Local
	}
	return now.In(location)
}

// clockNote 是接在问题、派活后面的“当前时间”（prompts/agent/clock.tmpl），和附件、知识库段落一样用“---”隔开。
// 系统提示词里只写日期：精确到秒的时间放在系统提示词里，每次提问、每个子 Agent 的提示词开头都不一样，
// 模型厂商的提示词缓存（按开头相同的部分）就吃不上。
func clockNote(env *inventory.Environment, now time.Time) string {
	local := envTime(env, now)
	return "\n\n---\n" + strings.TrimSpace(prompts.Render("agent/clock.tmpl", map[string]string{
		"Now": local.Format("2006-01-02 15:04:05"), "Timezone": env.Timezone, "UTCOffset": local.Format("UTC-07:00")}))
}

// instructionData 是填进系统提示词模板（prompts/agent/system.tmpl）的数据。
type instructionData struct {
	ProjectName, EnvName, Scope        string
	ProjectDescription, EnvDescription string // 已压成一行，没有就是空
	Today, Timezone, UTCOffset         string // 日期（不到时分秒，见 clockNote）
	Hosts                              []hostLine
	Middlewares                        []middlewareLine
	MCPServers                         []mcpLine
	Unavailable, Disabled              []string // 本轮用不了的 MCP 接入（带原因）、停用的工具
	Knowledge, ProductDocs, VendorDocs bool     // 本轮有没有 search_knowledge、read_simpleops_docs、lookup_vendor_docs
	Logs                               bool     // 本轮有没有 query_logs（有才写日志标签和“查日志”一节）
	LogSources                         []logSourceLine
	UsesLogQL                          bool
	OtherEnvs, Isolated                []envLine            // 能跨过去查的环境、不允许别的环境来查的环境
	CrossEnvOff, Compare               bool                 // 没人看着只查当前环境、有 compare_environments
	Catalog                            []tools.CatalogGroup // 只列在目录里、按需加载的 MCP 工具（接的工具多时）
	Preloaded                          []string             // 启用目录时开头就带着完整说明的 MCP 工具
	languageData
}

type hostLine struct {
	ID, Name                    string
	Roles                       []string
	PrometheusLabels, LogLabels string // 已写成 PromQL 过滤的写法
}

// middlewareLine 是一个中间件，以及 Agent 能怎么查它（prompts/agent/middleware-access.tmpl）。
type middlewareLine struct {
	ID, Type, Name                 string
	Prometheus, LogSource, Grafana bool
	MCPServers                     []string // 对应这个中间件的 MCP 接入 ID
}

type mcpLine struct{ ID, Name, Description string }

type logSourceLine struct{ ID, Name, Dialect string }

type envLine struct{ ID, Name, Description string }

// 语言（网页头像菜单里选的界面语言、环境登记里的 answer_language）。以后加日文时在这里加一项。
const (
	LanguageChinese = ""   // 默认：中文
	LanguageEnglish = "en" // 英文
)

// NormalizeLanguage 把网页送来的界面语言（"en"、"en-US"、"zh-CN" 等）或环境登记的 answer_language（zh、en）
// 归成上面几种，认不出的当中文。
func NormalizeLanguage(raw string) string {
	lang := strings.ToLower(strings.TrimSpace(raw))
	if lang == "en" || strings.HasPrefix(lang, "en-") {
		return LanguageEnglish
	}
	return LanguageChinese
}

// AnswerLanguage 是这一轮答复用什么语言（分两种情况）：
//   - 有人提问（FollowQuestion）：跟着提问的语言走，用户明确要求某种语言时照要求；
//     Language 是提问人的界面语言，只在问题里看不出语言时（只发了附件、命令、日志）兜底；
//   - 没有人提问（故障自动调查、任务）：用 Language，取自环境登记的 answer_language。
//
// 界面语言只管界面：用户用英文界面问中文问题，答复是中文。
type AnswerLanguage struct {
	Language       string
	FollowQuestion bool
}

// languageData 是答复语言那一句（prompts/agent/answer-language.tmpl）要的数据。
type languageData struct {
	FollowQuestion bool // 跟着提问的语言走
	English        bool // 环境设定英文；跟着提问走时是看不出语言时的兜底
}

func newLanguageData(lang AnswerLanguage) languageData {
	return languageData{FollowQuestion: lang.FollowQuestion, English: NormalizeLanguage(lang.Language) == LanguageEnglish}
}

// answerLanguage 是答复格式里的语言要求（系统提示词里的那一句，单独渲染出来给测试比较用）。
func answerLanguage(lang AnswerLanguage) string {
	return prompts.Render("agent/answer-language.tmpl", newLanguageData(lang))
}

// formatLabelHint 把标签写成 PromQL 里的过滤写法，方便模型直接照抄，例如 instance="localhost:9100", job="node"。
func formatLabelHint(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%q", k, labels[k]))
	}
	return strings.Join(parts, ", ")
}

// oneLine 把管理员写的多行说明压成一行（放进提示词的列表项里）。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

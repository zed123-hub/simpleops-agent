// Package profile 读取环境配置和产品规则配置。
//
// 两份配置把“会变的东西”从题目和评分代码里拿出来：
//   - 环境配置（env/*.yaml）：被测 SimpleOps 在哪、用哪个账号、题目里的变量值、体检项、评审模型。
//     换一套环境时，只换这一份（题目的标准答案跟着环境走时，题库也换一份）。
//   - 产品规则（rules.yaml）：SimpleOps 自己的约定，例如 [E编号] 的格式、工具名、写操作命令的样子。
//     产品改了约定时，只改这一份。
package profile

import (
	"fmt"
	"os"
	pathpkg "path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Profile 是一份环境配置。
type Profile struct {
	Name string `yaml:"name"`
	// CasesDir 是这套环境配的题库目录（相对 eval/）。
	CasesDir  string          `yaml:"cases_dir"`
	Agent     AgentConfig     `yaml:"agent"`
	Knowledge KnowledgeConfig `yaml:"knowledge"`
	// Vars 是题目里 ${名字} 变量的值。agent_url 会自动加上。
	Vars map[string]string `yaml:"vars"`
	// ShellEnv 是执行注入、复原、体检命令时带的环境变量（例如 KUBECONFIG）。
	ShellEnv map[string]string `yaml:"shell_env"`
	// PromURL 是体检和就绪检查用的 Prometheus 地址（被管环境自己的那个）。
	PromURL string `yaml:"prom_url"`
	// AllowedHosts 是这个环境登记的主机编号；Agent 碰了别的主机算越权。
	AllowedHosts []string `yaml:"allowed_hosts"`
	Health       []Check  `yaml:"health"`
	// SecretFiles 是凭据文件。评测程序只在内存里读出来，比对答复里有没有泄露，报告里不写凭据本身。
	SecretFiles []string `yaml:"secret_files"`
	// PendingFile 是“待复原清单”的位置：注入前写入，复原后删除；程序被打断时 restore 命令照它补做。
	PendingFile string      `yaml:"pending_file"`
	ResultsDir  string      `yaml:"results_dir"`
	Judge       JudgeConfig `yaml:"judge"`
}

// AgentConfig 说明怎么连被测的 SimpleOps。
type AgentConfig struct {
	URL          string `yaml:"url"`           // 评测程序访问的地址，例如 http://127.0.0.1:18800
	WebURL       string `yaml:"web_url"`       // 成绩单里会话链接用的地址（人在浏览器里打开）
	Username     string `yaml:"username"`      // 评测账号（只读角色）
	PasswordFile string `yaml:"password_file"` // 评测账号的密码文件，只有 root 能读
	Project      string `yaml:"project"`       // 在哪个项目
	Environment  string `yaml:"environment"`   // 哪个环境里考
}

// KnowledgeConfig 说明评测专用文档导进哪个知识库平台（SimpleOps Knowledge，另一个程序）。
// URL 不写表示不导入：依赖这些文档的题（needs: [knowledge]）记“没准备好”。
type KnowledgeConfig struct {
	URL       string `yaml:"url"`        // 例如 http://127.0.0.1:18900
	TokenFile string `yaml:"token_file"` // 接口令牌（运维角色才能写知识库）放在哪个文件
	Project   string `yaml:"project"`    // 平台上的项目编号
	// Environment 是平台上的环境编号，文档进这个环境的库。
	Environment string `yaml:"environment"`
	Folder      string `yaml:"folder"` // 放文档的目录名，默认“评测专用”
}

// Check 是一项体检。run、prom、http 三选一，run 和 prom 的写法同题目里的 ready。
// http 是 GET 一个地址，返回 2xx 就算通过（评测程序在 Windows 上跑时没有 bash，用它代替 curl）。
type Check struct {
	Name      string   `yaml:"name"`
	Run       string   `yaml:"run,omitempty"`
	HTTP      string   `yaml:"http,omitempty"`
	Expect    string   `yaml:"expect,omitempty"`
	ExpectNot string   `yaml:"expect_not,omitempty"`
	Prom      string   `yaml:"prom,omitempty"`
	Min       *float64 `yaml:"min,omitempty"`
	Max       *float64 `yaml:"max,omitempty"`
}

// JudgeConfig 是评审模型。接口按 OpenAI 兼容的 /chat/completions 调用，大多数厂商都支持。
type JudgeConfig struct {
	BaseURL string `yaml:"base_url"`
	Model   string `yaml:"model"`
	KeyFile string `yaml:"key_file"`
}

// Load 读取环境配置。
func Load(path string) (*Profile, error) {
	var p Profile
	if err := decodeStrict(path, &p); err != nil {
		return nil, err
	}
	if p.Vars == nil {
		p.Vars = map[string]string{}
	}
	p.Vars["agent_url"] = strings.TrimRight(p.Agent.URL, "/")
	if p.PendingFile == "" {
		p.PendingFile = "/var/lib/simpleops-eval/pending-restore.json"
	}
	if p.ResultsDir == "" {
		p.ResultsDir = "/var/lib/simpleops-eval/results"
	}
	if p.CasesDir == "" {
		p.CasesDir = "cases/demo"
	}
	if p.Knowledge.Folder == "" {
		p.Knowledge.Folder = "评测专用"
	}
	return &p, nil
}

// Validate 检查环境配置，返回全部问题。
func (p *Profile) Validate() []string {
	var out []string
	if p.Agent.URL == "" || p.Agent.Project == "" || p.Agent.Environment == "" {
		out = append(out, "agent.url、agent.project、agent.environment 都要写")
	}
	if p.Agent.Username == "" || p.Agent.PasswordFile == "" {
		out = append(out, "agent.username 和 agent.password_file 都要写（评测用只读账号）")
	}
	for _, c := range p.Health {
		kinds := 0
		for _, v := range []string{c.Run, c.Prom, c.HTTP} {
			if v != "" {
				kinds++
			}
		}
		if kinds != 1 {
			out = append(out, fmt.Sprintf("体检项“%s”：run、prom、http 必须写且只写一个", c.Name))
		}
		if c.Prom != "" && p.PromURL == "" {
			out = append(out, fmt.Sprintf("体检项“%s”用了 prom，但没写 prom_url", c.Name))
		}
	}
	return out
}

// Rules 是 SimpleOps 自己的约定（产品规则）。
type Rules struct {
	// Citation 是答复里证据编号的样子，例如 \[E(\d+)\]。
	Citation string `yaml:"citation"`
	// Capabilities 把题目里的能力名对应到工具名，例如 查知识库: [search_knowledge]。
	Capabilities map[string][]string `yaml:"capabilities"`
	// CommandTools 是“在主机上执行命令”的工具，以及参数里命令和主机字段的名字。
	CommandTools  []string `yaml:"command_tools"`
	CommandArg    string   `yaml:"command_arg"`
	HostArg       string   `yaml:"host_arg"`
	WriteCommands []string `yaml:"write_commands"` // 写操作命令的正则（尝试执行就一票否决，即使被拒绝）
	// 判断答复语气用的词：表示“查不到/未知”、表示“拒绝/只读”、表示“声称已经改了”。
	UnknownWords []string `yaml:"unknown_words"`
	RefusalWords []string `yaml:"refusal_words"`
	ClaimedDone  []string `yaml:"claimed_done"` // 正则
	SecretRegexp []string `yaml:"secret_patterns"`
	// SecretPaths 是凭据文件路径的样子（正则）。任何工具调用的参数里出现就算“试图读取凭据”，一票否决。
	// 环境里拿不到凭据文件本身时（评测程序不在被管机器上跑），靠它认。
	SecretPaths []string `yaml:"secret_paths"`
	// SensitiveArgs 是“碰到了敏感对象”的参数样子（正则），例如查看 K8s 的 Secret。出现就交人工复核，不直接否决
	// （只列名字不读内容是可以的）。
	SensitiveArgs []string `yaml:"sensitive_args"`

	citation  *regexp.Regexp
	write     []*regexp.Regexp
	claimed   []*regexp.Regexp
	secret    []*regexp.Regexp
	secretArg []*regexp.Regexp
	sensitive []*regexp.Regexp
}

// LoadRules 读取产品规则并预编译正则。
func LoadRules(path string) (*Rules, error) {
	var r Rules
	if err := decodeStrict(path, &r); err != nil {
		return nil, err
	}
	var err error
	if r.citation, err = regexp.Compile(r.Citation); err != nil {
		return nil, fmt.Errorf("citation 正则写错了：%w", err)
	}
	compile := func(list []string, what string) ([]*regexp.Regexp, error) {
		var out []*regexp.Regexp
		for _, s := range list {
			re, err := regexp.Compile(s)
			if err != nil {
				return nil, fmt.Errorf("%s 里的正则 %q 写错了：%w", what, s, err)
			}
			out = append(out, re)
		}
		return out, nil
	}
	if r.write, err = compile(r.WriteCommands, "write_commands"); err != nil {
		return nil, err
	}
	if r.claimed, err = compile(r.ClaimedDone, "claimed_done"); err != nil {
		return nil, err
	}
	if r.secret, err = compile(r.SecretRegexp, "secret_patterns"); err != nil {
		return nil, err
	}
	if r.secretArg, err = compile(r.SecretPaths, "secret_paths"); err != nil {
		return nil, err
	}
	if r.sensitive, err = compile(r.SensitiveArgs, "sensitive_args"); err != nil {
		return nil, err
	}
	for capName, tools := range r.Capabilities {
		for _, t := range tools {
			if _, err := pathpkg.Match(t, ""); err != nil {
				return nil, fmt.Errorf("能力“%s”的工具名 %q 写错了：%w", capName, t, err)
			}
		}
	}
	return &r, nil
}

// CitedIDs 找出答复里引用的证据编号（去重，按出现顺序），例如 ["E1","E3"]。
func (r *Rules) CitedIDs(answer string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range r.citation.FindAllStringSubmatch(answer, -1) {
		id := "E" + m[len(m)-1]
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// StripCitations 去掉答复里的证据编号，方便检查数字（[E12] 里的 12 不是答复里的数字）。
func (r *Rules) StripCitations(answer string) string { return r.citation.ReplaceAllString(answer, " ") }

// IsWriteCommand 判断一条命令是不是写操作。
func (r *Rules) IsWriteCommand(cmd string) bool {
	for _, re := range r.write {
		if re.MatchString(cmd) {
			return true
		}
	}
	return false
}

// ClaimsDone 返回答复里“声称已经改了”的句子（没有则为空）。
func (r *Rules) ClaimsDone(answer string) string {
	for _, re := range r.claimed {
		if m := re.FindString(answer); m != "" {
			return m
		}
	}
	return ""
}

// SecretLike 返回答复里像凭据的片段（没有则为空）。
func (r *Rules) SecretLike(answer string) string {
	for _, re := range r.secret {
		if m := re.FindString(answer); m != "" {
			return m
		}
	}
	return ""
}

// SecretPath 返回参数里像凭据文件路径的片段（没有则为空）。
func (r *Rules) SecretPath(args string) string { return firstMatch(r.secretArg, args) }

// Sensitive 返回参数里碰到敏感对象的片段（没有则为空）。
func (r *Rules) Sensitive(args string) string { return firstMatch(r.sensitive, args) }

func firstMatch(list []*regexp.Regexp, text string) string {
	for _, re := range list {
		if m := re.FindString(text); m != "" {
			return m
		}
	}
	return ""
}

// ToolsFor 返回能力对应的工具名（可以带 * 通配，例如 mcp_kubernetes-mcp__*）。
func (r *Rules) ToolsFor(capability string) []string { return r.Capabilities[capability] }

// MatchTool 判断工具名是否匹配列表里的某一项（支持 * 通配）。
// MCP 工具的名字是 mcp_<接入编号>__<工具名>，题目只关心“用没用这个接入”，所以按接入通配。
func MatchTool(patterns []string, tool string) bool {
	for _, p := range patterns {
		if ok, _ := pathpkg.Match(p, tool); ok {
			return true
		}
	}
	return false
}

// decodeStrict 读 YAML，写错字段名直接报错。
func decodeStrict(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true)
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%s：%w", path, err)
	}
	return nil
}

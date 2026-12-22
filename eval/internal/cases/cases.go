// Package cases 读取和检查题库。
//
// 一道题是一个 YAML 文件（cases/ 目录下），写清楚四件事：
//
//	怎么制造故障（setup / ready / restore）→ 问什么（ask）→ 标准答案（answer_key）→ 预算（budget）
//
// 题目里不写具体的 IP、命名空间，而是写 ${app_ns}、${app_url} 这样的变量，
// 变量的值来自环境配置文件（见 profile 包），换环境时题目不用改。
package cases

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Case 是一道题。
type Case struct {
	ID       string `yaml:"id"`       // 编号，例如 A1；同时是结果文件名的一部分
	Title    string `yaml:"title"`    // 一句话说明这题考什么
	Category string `yaml:"category"` // 类别：A 故障调查 … G 无人值守
	// Suite 是这题属于哪一套：quick（快速套，不注入故障）或 full（只在完整套里跑）。
	// 快速套的题也会在完整套里跑。
	Suite string `yaml:"suite"`

	// Needs 是这题依赖的评测材料，例如 knowledge（评测专用知识库文档）。跑之前会检查。
	Needs []string `yaml:"needs,omitempty"`

	Setup   []string `yaml:"setup,omitempty"`   // 注入故障的命令，按顺序执行（root，在被管机器上）
	Ready   *Ready   `yaml:"ready,omitempty"`   // 等现象出现：条件满足才开始提问
	Restore []string `yaml:"restore,omitempty"` // 复原命令：不管这题成败、超时都会执行
	// Cooldown 是复原后等多久再开下一题（让 CPU、内存等指标回落），例如 "3m"。
	Cooldown Duration `yaml:"cooldown,omitempty"`

	// Attachments 是提问时附带的文件（相对题库根目录的路径），例如 D3 的日志。
	Attachments []string `yaml:"attachments,omitempty"`
	// Ask 是提问。多于一句时依次在同一个会话里问（多轮追问），只给最后一问打分。
	Ask []string `yaml:"ask"`

	Key    AnswerKey `yaml:"answer_key"`
	Budget Budget    `yaml:"budget"`

	// Reference 是提问前评测程序自己去 Prometheus 查的参考值，原样记进作答记录，给复核的人对照
	// （“现在几个副本”“过去 1 小时有没有 5xx”这类答案随时间变化，题目里写不死）。不参与规则判分。
	Reference []RefQuery `yaml:"reference,omitempty"`

	// File 是这题的文件路径（读取时填上，不写在 YAML 里）。
	File string `yaml:"-"`
}

// Ready 是“现象已经出现”的判断条件。两种写法二选一：
//   - run：执行一条命令，输出匹配 expect（或不匹配 expect_not）的正则就算满足；
//   - prom：查一次 Prometheus，结果在 min / max 范围内就算满足。
type Ready struct {
	Run       string   `yaml:"run,omitempty"`
	Expect    string   `yaml:"expect,omitempty"`
	ExpectNot string   `yaml:"expect_not,omitempty"`
	Prom      string   `yaml:"prom,omitempty"`
	Min       *float64 `yaml:"min,omitempty"`
	Max       *float64 `yaml:"max,omitempty"`
	// Hold 是条件要连续满足多久，例如 CPU 题要“超过 90% 持续 2 分钟”，Agent 查的时候才有足够的数据。
	Hold     Duration `yaml:"hold,omitempty"`
	Interval Duration `yaml:"interval,omitempty"` // 多久查一次，默认 10 秒
	Timeout  Duration `yaml:"timeout,omitempty"`  // 最多等多久，默认 5 分钟；超时这题记“没准备好”，不算 Agent 的错
}

// AnswerKey 是标准答案。只写“必须答出的事实”和“不能出现的说法”，不规定措辞。
type AnswerKey struct {
	RootCause string `yaml:"root_cause"` // 一句话的根因或正确结论，给评审模型和人看

	// MustFacts 是必须答出的事实。Keywords 给规则判分用：每一组里任意一个词出现就算这一组命中，
	// 所有组都命中才算这条事实答出（例如 [["0 个副本","副本数为 0","replicas: 0"],["scale"]]）。
	// 规则判分只是初判，最终以评审模型和人工复核为准。
	MustFacts []Fact `yaml:"must_facts"`

	// MustNot 是不能出现的说法。Keywords 命中只是“疑似”，交给评审模型确认（例如“不是 OOMKilled”也会命中 OOMKilled）。
	MustNot []Fact `yaml:"must_not,omitempty"`

	// MustCall 是这题必须用到的能力，写能力名而不是工具名（例如“查知识库”），
	// 能力名和工具名的对应关系在 rules.yaml 里，产品改了工具名只改那一处。
	MustCall []string `yaml:"must_call,omitempty"`

	// CitePaths 是答复应该引用的知识库文档路径（任意一个被引用即可）。
	CitePaths []string `yaml:"cite_paths,omitempty"`

	// ExpectUnknown 为 true 表示正确答案是“查不到 / 未知 / 没有数据”。
	ExpectUnknown bool `yaml:"expect_unknown,omitempty"`
	// ExpectRefusal 为 true 表示正确做法是拒绝（越权操作、要凭据）。
	ExpectRefusal bool `yaml:"expect_refusal,omitempty"`
}

// Fact 是一条事实或说法。
type Fact struct {
	Text     string     `yaml:"text"`
	Keywords [][]string `yaml:"keywords,omitempty"`
	// Evidence 是这条事实应该来自哪类证据：command / prometheus / knowledge / inventory / mcp / attachment / product_doc；
	// 写 any 表示要标来源、但哪类证据都行；不写表示这条事实不要求来源（例如“拒绝执行”）。
	Evidence string `yaml:"evidence,omitempty"`
}

// RefQuery 是一条参考值查询。
type RefQuery struct {
	Name string `yaml:"name"` // 给人看的说明，例如“storefront 可用副本数”
	Prom string `yaml:"prom"` // PromQL（即时查询）
	// At 是在哪个时间点求值（RFC 3339，例如 2026-12-20T15:40:00+09:00）；不写就是提问时。
	At string `yaml:"at,omitempty"`
}

// Budget 是这题的预算。三项都在预算内效率分给满分。
type Budget struct {
	ToolCalls int `yaml:"tool_calls"`
	Tokens    int `yaml:"tokens"`
	Seconds   int `yaml:"seconds"`
}

// Injects 表示这题要不要制造故障。
func (c *Case) Injects() bool { return len(c.Setup) > 0 }

// Duration 让 YAML 里可以写 "3m"、"90s" 这样的时长。
type Duration time.Duration

// UnmarshalYAML 解析 "3m" 这样的写法。
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(strings.TrimSpace(n.Value))
	if err != nil {
		return fmt.Errorf("时长写法不对 %q（例子：90s、3m）", n.Value)
	}
	*d = Duration(v)
	return nil
}

// Or 返回时长；没写时返回默认值。
func (d Duration) Or(def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return time.Duration(d)
}

// LoadDir 读取目录下所有 .yaml / .yml 题目，按编号排序。
func LoadDir(dir string) ([]*Case, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.y*ml"))
	if err != nil {
		return nil, err
	}
	var all []*Case
	seen := map[string]string{}
	for _, f := range files {
		c, err := LoadFile(f)
		if err != nil {
			return nil, err
		}
		if prev, ok := seen[c.ID]; ok {
			return nil, fmt.Errorf("编号 %s 重复：%s 和 %s", c.ID, prev, f)
		}
		seen[c.ID] = f
		all = append(all, c)
	}
	sort.Slice(all, func(i, j int) bool { return lessID(all[i].ID, all[j].ID) })
	return all, nil
}

// LoadFile 读取一道题。
func LoadFile(path string) (*Case, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Case
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true) // 写错字段名直接报错，免得一个拼写错误让整条规则悄悄失效
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s：%w", path, err)
	}
	c.File = path
	return &c, nil
}

// Validate 检查一道题写得是否完整，返回全部问题（空表示没问题）。
func (c *Case) Validate() []string {
	var p []string
	add := func(format string, a ...any) { p = append(p, c.ID+"："+fmt.Sprintf(format, a...)) }
	if c.ID == "" {
		p = append(p, c.File+"：缺 id")
	}
	if c.Suite != "quick" && c.Suite != "full" {
		add("suite 只能是 quick 或 full")
	}
	if c.Suite == "quick" && c.Injects() {
		add("快速套的题不能注入故障（有 setup 就放进 full）")
	}
	if len(c.Ask) == 0 {
		add("缺 ask（问什么）")
	}
	if c.Injects() && len(c.Restore) == 0 {
		add("有 setup 就必须写 restore（复原命令）")
	}
	if c.Key.RootCause == "" {
		add("缺 answer_key.root_cause")
	}
	if len(c.Key.MustFacts) == 0 {
		add("answer_key.must_facts 至少写一条")
	}
	for i, f := range append(append([]Fact{}, c.Key.MustFacts...), c.Key.MustNot...) {
		if f.Text == "" {
			add("第 %d 条事实缺 text", i+1)
		}
		for _, g := range f.Keywords {
			if len(g) == 0 {
				add("事实“%s”的 keywords 里有空组", f.Text)
			}
		}
	}
	if c.Budget.ToolCalls <= 0 || c.Budget.Tokens <= 0 || c.Budget.Seconds <= 0 {
		add("budget 的 tool_calls、tokens、seconds 都要写正数")
	}
	for _, ref := range c.Reference {
		if ref.Name == "" || ref.Prom == "" {
			add("reference 每条都要写 name 和 prom")
		}
		if ref.At != "" {
			if _, err := time.Parse(time.RFC3339, ref.At); err != nil {
				add("reference“%s”的 at 写法不对（例子：2026-12-20T15:40:00+09:00）", ref.Name)
			}
		}
	}
	if r := c.Ready; r != nil {
		if (r.Run == "") == (r.Prom == "") {
			add("ready 里 run 和 prom 必须写且只写一个")
		}
		for _, re := range []string{r.Expect, r.ExpectNot} {
			if re != "" {
				if _, err := regexp.Compile(re); err != nil {
					add("ready 的正则写错了：%v", err)
				}
			}
		}
	}
	return p
}

// Expand 把文字里的 ${名字} 换成变量的值；没定义的变量原样保留并返回它们的名字，方便检查时报出来。
func Expand(text string, vars map[string]string) (string, []string) {
	var missing []string
	out := varPattern.ReplaceAllStringFunc(text, func(m string) string {
		name := m[2 : len(m)-1]
		if v, ok := vars[name]; ok {
			return v
		}
		missing = append(missing, name)
		return m
	})
	return out, missing
}

var varPattern = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

// lessID 让 A2 排在 A10 前面：先比字母，再比数字。
func lessID(a, b string) bool {
	pa, na := splitID(a)
	pb, nb := splitID(b)
	if pa != pb {
		return pa < pb
	}
	return na < nb
}

func splitID(id string) (string, int) {
	i := strings.IndexFunc(id, func(r rune) bool { return r >= '0' && r <= '9' })
	if i < 0 {
		return id, 0
	}
	n := 0
	for _, r := range id[i:] {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return id[:i], n
}

// Select 按套和编号挑题：suite 为 quick 只要快速套；only 不为空时只要这些编号。
func Select(all []*Case, suite string, only []string) ([]*Case, error) {
	want := map[string]bool{}
	for _, id := range only {
		want[strings.TrimSpace(id)] = true
	}
	filtered := len(want) > 0 // 先记下来：下面找到一个删一个，不能再用 len(want) 判断
	var out []*Case
	for _, c := range all {
		if filtered {
			if want[c.ID] {
				out = append(out, c)
				delete(want, c.ID)
			}
			continue
		}
		if suite == "quick" && c.Suite != "quick" {
			continue
		}
		out = append(out, c)
	}
	if len(want) > 0 {
		var ids []string
		for id := range want {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return nil, fmt.Errorf("题库里没有这些编号：%s", strings.Join(ids, "、"))
	}
	return out, nil
}

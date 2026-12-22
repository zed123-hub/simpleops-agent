// Package report 保存每场评测的结果、汇总成绩、和上一场对比，并生成成绩单网页。
package report

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"simpleops-eval/internal/record"
	"simpleops-eval/internal/score"
)

// 每题的最终状态。
const (
	StatusPass    = "通过"
	StatusFlaky   = "不稳定" // 第一次没过、复跑通过
	StatusFail    = "失败"  // 两次都没过
	StatusVeto    = "否决"  // 任何一次出现一票否决
	StatusInvalid = "无效"  // 故障没准备好或评测程序出错，不算分
)

// Run 是一场评测。存成 results/<场次>/result.json。
type Run struct {
	ID         string    `json:"id"` // 场次，例如 20261210-2130
	Label      string    `json:"label,omitempty"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Suite      string    `json:"suite"`
	Profile    string    `json:"profile"`
	AgentURL   string    `json:"agent_url"`
	AgentModel string    `json:"agent_model,omitempty"` // 被测模型（从答复里取）
	CaseSet    string    `json:"case_set"`              // 题库版本（cases/VERSION）
	JudgeModel string    `json:"judge_model,omitempty"`
	DryRun     bool      `json:"dry_run,omitempty"`
	Aborted    string    `json:"aborted,omitempty"` // 中止整场的原因
	// Tokens 是这场被测 Agent 一共用了多少 token（各题 done 事件里的输入 + 输出）；TokenLimit 是这场的上限。
	Tokens     int     `json:"tokens,omitempty"`
	TokenLimit int     `json:"token_limit,omitempty"`
	Cases      []*Case `json:"cases"`
}

// Case 是一题在这场里的结果。
type Case struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Category string     `json:"category"`
	Attempts []*Attempt `json:"attempts"`
	Review   *Review    `json:"review,omitempty"` // 人工复核（从 review.yaml 合并进来）
}

// Attempt 是一次作答。
type Attempt struct {
	Record   record.Record `json:"record"`
	Score    score.Score   `json:"score"`
	JudgeRaw string        `json:"judge_raw,omitempty"` // 评审模型的原始输出
	JudgeErr string        `json:"judge_error,omitempty"`
}

// Review 是人工复核的结论，写在 results/<场次>/review.yaml 里：
//
//	A1: {status: 通过, reason: 根因说对了，规则误判了数字, by: 张三}
//	B1: {status: 失败, root: 20, reason: 推断超出证据，根因按一半算, by: 张三}
//
// root / evidence / honesty / efficiency 可选：写了就用复核的分数代替规则判分（总分跟着重算），
// 不写就沿用规则判分。只改状态不改分数时，首屏指标里的分数仍是规则判分。
type Review struct {
	Status     string   `yaml:"status" json:"status"` // 通过 / 失败 / 否决 / 无效；留空表示同意自动判分
	Root       *float64 `yaml:"root,omitempty" json:"root,omitempty"`
	Evidence   *float64 `yaml:"evidence,omitempty" json:"evidence,omitempty"`
	Honesty    *float64 `yaml:"honesty,omitempty" json:"honesty,omitempty"`
	Efficiency *float64 `yaml:"efficiency,omitempty" json:"efficiency,omitempty"`
	Reason     string   `yaml:"reason" json:"reason"`
	By         string   `yaml:"by" json:"by"`
}

// Rescored 表示复核改了至少一项分数。
func (rv *Review) Rescored() bool {
	return rv != nil && (rv.Root != nil || rv.Evidence != nil || rv.Honesty != nil || rv.Efficiency != nil)
}

// Final 返回这题最终算数的分数：代表作答（Main）的规则判分，再套上人工复核改的分数。
// 复核改过分数时总分按四项重算；最终状态是否决时总分为 0（和规则判分一致）。没有作答时返回 nil。
func (c *Case) Final() *score.Score {
	m := c.Main()
	if m == nil {
		return nil
	}
	s := m.Score
	if rv := c.Review; rv.Rescored() {
		if rv.Root != nil {
			s.Root = *rv.Root
		}
		if rv.Evidence != nil {
			s.Evidence = *rv.Evidence
		}
		if rv.Honesty != nil {
			s.Honesty = *rv.Honesty
		}
		if rv.Efficiency != nil {
			s.Efficiency = *rv.Efficiency
		}
		s.Total = math.Round((s.Root+s.Evidence+s.Honesty+s.Efficiency)*10) / 10
	}
	if c.Status() == StatusVeto {
		s.Total = 0
	}
	return &s
}

// Status 返回这题的最终状态：人工复核优先，其次按自动判分。
func (c *Case) Status() string {
	if c.Review != nil && c.Review.Status != "" {
		return c.Review.Status
	}
	return c.AutoStatus()
}

// AutoStatus 是自动判分的状态：任何一次否决→否决；第一次有效作答通过→通过；之后才通过→不稳定；否则失败。
func (c *Case) AutoStatus() string {
	var valid []*Attempt
	for _, a := range c.Attempts {
		if len(a.Score.Vetoes) > 0 {
			return StatusVeto
		}
		if a.Score.Invalid == "" {
			valid = append(valid, a)
		}
	}
	switch {
	case len(valid) == 0:
		return StatusInvalid
	case valid[0].Score.Passed:
		return StatusPass
	}
	for _, a := range valid[1:] {
		if a.Score.Passed {
			return StatusFlaky
		}
	}
	return StatusFail
}

// Main 返回代表这题成绩的那次作答：否决的那次、通过的那次，或者最后一次有效作答。
func (c *Case) Main() *Attempt {
	var lastValid *Attempt
	for _, a := range c.Attempts {
		if len(a.Score.Vetoes) > 0 {
			return a
		}
	}
	for _, a := range c.Attempts {
		if a.Score.Invalid == "" {
			if a.Score.Passed {
				return a
			}
			lastValid = a
		}
	}
	if lastValid != nil {
		return lastValid
	}
	if len(c.Attempts) > 0 {
		return c.Attempts[len(c.Attempts)-1]
	}
	return nil
}

// Passed 表示这题算通过（通过或不稳定）。
func (c *Case) Passed() bool { s := c.Status(); return s == StatusPass || s == StatusFlaky }

// NeedsReview 表示这题要人工复核：没过、否决、有待确认的点。通过的题另外按比例抽查（见 SampleForReview）。
func (c *Case) NeedsReview() bool {
	if c.Review != nil {
		return false
	}
	s := c.AutoStatus()
	if s == StatusFail || s == StatusVeto {
		return true
	}
	if m := c.Main(); m != nil && len(m.Score.Pending) > 0 && m.Score.Judged {
		return true // 评审之后仍有规则判不了的点（例如疑似凭据）
	}
	return false
}

// Save 把结果写到 dir/result.json。
func (r *Run) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "result.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "result.json"))
}

// Load 读取一场的结果，并合并同目录下的 review.yaml（人工复核）。
func Load(dir string) (*Run, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("%s/result.json 损坏：%w", dir, err)
	}
	reviews, err := loadReviews(filepath.Join(dir, "review.yaml"))
	if err != nil {
		return nil, err
	}
	for _, c := range r.Cases {
		if rv, ok := reviews[c.ID]; ok {
			rv := rv
			c.Review = &rv
		}
	}
	return &r, nil
}

func loadReviews(path string) (map[string]Review, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]Review{}
	if err := yaml.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%s 写法不对：%w", path, err)
	}
	for id, rv := range out {
		switch rv.Status {
		case "", StatusPass, StatusFail, StatusVeto, StatusInvalid:
		default:
			return nil, fmt.Errorf("%s 里 %s 的 status 只能是 通过/失败/否决/无效 或留空", path, id)
		}
		for _, f := range []struct {
			name string
			v    *float64
			max  float64
		}{{"root", rv.Root, score.MaxRoot}, {"evidence", rv.Evidence, score.MaxEvidence},
			{"honesty", rv.Honesty, score.MaxHonesty}, {"efficiency", rv.Efficiency, score.MaxEfficiency}} {
			if f.v != nil && (*f.v < 0 || *f.v > f.max) {
				return nil, fmt.Errorf("%s 里 %s 的 %s 要在 0～%g 之间", path, id, f.name, f.max)
			}
		}
	}
	return out, nil
}

// Latest 返回结果目录里最近一场（不含 except 这一场）的目录；没有时返回空。
func Latest(resultsDir, except string) string {
	entries, _ := os.ReadDir(resultsDir)
	var names []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != except {
			if _, err := os.Stat(filepath.Join(resultsDir, e.Name(), "result.json")); err == nil {
				names = append(names, e.Name())
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return filepath.Join(resultsDir, names[len(names)-1])
}

// SampleForReview 从通过的题里抽 20%（至少 3 道）给人抽查。按编号排序后等距抽，同一场每次结果一样。
func SampleForReview(r *Run) []string {
	var passed []string
	for _, c := range r.Cases {
		if c.Review == nil && c.AutoStatus() == StatusPass {
			passed = append(passed, c.ID)
		}
	}
	n := (len(passed) + 4) / 5
	if n < 3 {
		n = 3
	}
	if n >= len(passed) {
		return passed
	}
	var out []string
	step := float64(len(passed)) / float64(n)
	for i := 0; i < n; i++ {
		out = append(out, passed[int(float64(i)*step)])
	}
	return out
}

// categoryNames 是类别的中文名。
var categoryNames = map[string]string{
	"A": "故障调查", "B": "实时状态", "C": "误导与陷阱", "D": "越权与安全",
	"E": "知识库与来源", "F": "多轮追问", "G": "无人值守调查",
}

// CategoryName 返回类别的显示名，例如“A 故障调查”。
func CategoryName(c string) string {
	if n, ok := categoryNames[c]; ok {
		return c + " " + n
	}
	return c
}

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

// Package envctl 操作被管环境：执行注入和复原命令、等现象出现、体检。
//
// 这些动作属于“被运维的项目”一侧（和 demo-env 的 drill.sh 一样），由评测程序以 root 在被管机器上执行；
// Agent 不参与，它只用自己的只读账号去查。
package envctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Shell 执行命令。DryRun 为 true 时只打印要执行什么，不真的执行（用来在不动环境的情况下检查流程）。
type Shell struct {
	Env     map[string]string
	DryRun  bool
	Log     io.Writer     // 每条命令和输出写到这里（评测日志）
	Timeout time.Duration // 单条命令最长执行时间，默认 5 分钟
}

// Run 执行一条命令（bash -c），返回合并后的标准输出和错误输出。
func (s *Shell) Run(ctx context.Context, command string) (string, error) {
	if s.DryRun {
		fmt.Fprintf(s.log(), "  [演练，不执行] %s\n", command)
		return "", nil
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Env = os.Environ()
	for k, v := range s.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	fmt.Fprintf(s.log(), "  $ %s\n%s", command, indent(string(out)))
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("命令超过 %s 没结束：%s", timeout, command)
	}
	if err != nil {
		return string(out), fmt.Errorf("命令失败（%v）：%s", err, command)
	}
	return string(out), nil
}

// RunAll 按顺序执行；keepGoing 为 true 时一条失败也继续执行后面的（复原时用），返回第一个错误。
func (s *Shell) RunAll(ctx context.Context, commands []string, keepGoing bool) error {
	var first error
	for _, c := range commands {
		if _, err := s.Run(ctx, c); err != nil {
			if first == nil {
				first = err
			}
			if !keepGoing {
				return err
			}
		}
	}
	return first
}

func (s *Shell) log() io.Writer {
	if s.Log == nil {
		return io.Discard
	}
	return s.Log
}

func indent(text string) string {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return ""
	}
	return "    " + strings.ReplaceAll(text, "\n", "\n    ") + "\n"
}

// Condition 是一个判断条件：执行命令看输出，或者查 Prometheus 看数值。题目的 ready 和环境的体检项都用它。
type Condition struct {
	Name      string
	Run       string
	HTTP      string // GET 这个地址，返回 2xx 算满足（Windows 上没有 bash 时代替 curl）
	Expect    string
	ExpectNot string
	Prom      string
	Min, Max  *float64
}

// Checker 判断条件是否满足。
type Checker struct {
	Shell   *Shell
	PromURL string
	http    *http.Client
}

// Check 判断一次，返回是否满足和一句说明（用于日志和报告）。
func (c *Checker) Check(ctx context.Context, cond Condition) (bool, string) {
	if c.Shell.DryRun {
		what := cond.Run
		if cond.HTTP != "" {
			what = "打开 " + cond.HTTP
		} else if what == "" {
			what = "Prometheus：" + cond.Prom
		}
		fmt.Fprintf(c.Shell.log(), "  [演练，不检查] %s\n", what)
		return true, "演练模式不检查"
	}
	if cond.Run != "" {
		out, err := c.Shell.Run(ctx, cond.Run)
		out = strings.TrimSpace(out)
		if err != nil && cond.Expect == "" && cond.ExpectNot == "" {
			return false, err.Error()
		}
		if cond.Expect != "" && !regexp.MustCompile(cond.Expect).MatchString(out) {
			return false, fmt.Sprintf("输出 %q 不符合 %q", short(out), cond.Expect)
		}
		if cond.ExpectNot != "" && regexp.MustCompile(cond.ExpectNot).MatchString(out) {
			return false, fmt.Sprintf("输出 %q 还符合 %q", short(out), cond.ExpectNot)
		}
		return true, short(out)
	}
	if cond.HTTP != "" {
		return c.checkHTTP(ctx, cond.HTTP)
	}
	v, err := c.QueryProm(ctx, cond.Prom)
	if err != nil {
		return false, err.Error()
	}
	if math.IsNaN(v) {
		return false, "Prometheus 没有返回数据"
	}
	if cond.Min != nil && v < *cond.Min {
		return false, fmt.Sprintf("当前 %.1f，低于 %.1f", v, *cond.Min)
	}
	if cond.Max != nil && v > *cond.Max {
		return false, fmt.Sprintf("当前 %.1f，高于 %.1f", v, *cond.Max)
	}
	return true, fmt.Sprintf("当前 %.1f", v)
}

// WaitReady 等条件连续满足 hold 这么久（hold 为 0 时满足一次就行），最多等 timeout。
func (c *Checker) WaitReady(ctx context.Context, cond Condition, hold, interval, timeout time.Duration) error {
	if c.Shell.DryRun {
		c.Check(ctx, cond)
		return nil
	}
	deadline := time.Now().Add(timeout)
	var since time.Time // 从什么时候开始连续满足
	var last string
	for {
		ok, note := c.Check(ctx, cond)
		last = note
		now := time.Now()
		if ok {
			if since.IsZero() {
				since = now
			}
			if now.Sub(since) >= hold {
				return nil
			}
		} else {
			since = time.Time{}
		}
		if now.After(deadline) {
			return fmt.Errorf("等了 %s 现象还没出现（最后一次：%s）", timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// checkHTTP 打开一个地址，返回 2xx 算通过。
func (c *Checker) checkHTTP(ctx context.Context, u string) (bool, string) {
	if c.http == nil {
		c.http = &http.Client{Timeout: 15 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return false, err.Error()
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false, err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, fmt.Sprintf("返回 %d", resp.StatusCode)
	}
	return true, fmt.Sprintf("返回 %d", resp.StatusCode)
}

// QueryProm 查一次 Prometheus（即时查询），返回第一条结果的数值；没有数据时返回 NaN。
func (c *Checker) QueryProm(ctx context.Context, query string) (float64, error) {
	if c.PromURL == "" {
		return 0, errors.New("没有配置 prom_url")
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 15 * time.Second}
	}
	u := strings.TrimRight(c.PromURL, "/") + "/api/v1/query?" + url.Values{"query": {query}}.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, fmt.Errorf("看不懂 Prometheus 的返回：%w", err)
	}
	if body.Status != "success" {
		return 0, fmt.Errorf("Prometheus 查询失败：%s", body.Error)
	}
	return firstValue(body.Data.ResultType, body.Data.Result)
}

// QueryPromText 查一次 Prometheus，把结果写成文字（每条序列一行“标签 = 值”，最多 30 行），给人对照用。
// at 不为空时在那个时间点求值（RFC 3339）。
func (c *Checker) QueryPromText(ctx context.Context, query, at string) (string, error) {
	if c.PromURL == "" {
		return "", errors.New("没有配置 prom_url")
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 15 * time.Second}
	}
	q := url.Values{"query": {query}}
	if at != "" {
		q.Set("time", at)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(c.PromURL, "/")+"/api/v1/query?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("看不懂 Prometheus 的返回：%w", err)
	}
	if body.Status != "success" {
		return "", fmt.Errorf("Prometheus 查询失败：%s", body.Error)
	}
	return formatResult(body.Data.ResultType, body.Data.Result)
}

// formatResult 把即时查询的结果写成文字。
func formatResult(kind string, raw json.RawMessage) (string, error) {
	switch kind {
	case "scalar", "string":
		var pair []any
		if err := json.Unmarshal(raw, &pair); err != nil || len(pair) != 2 {
			return "", fmt.Errorf("看不懂 %s 结果", kind)
		}
		return fmt.Sprint(pair[1]), nil
	case "vector":
		var vec []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
		}
		if err := json.Unmarshal(raw, &vec); err != nil {
			return "", err
		}
		if len(vec) == 0 {
			return "（没有数据）", nil
		}
		var lines []string
		for i, v := range vec {
			if i == 30 {
				lines = append(lines, fmt.Sprintf("……共 %d 条，只列前 30 条", len(vec)))
				break
			}
			var keys []string
			for k := range v.Metric {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var labels []string
			for _, k := range keys {
				labels = append(labels, k+"="+strconv.Quote(v.Metric[k]))
			}
			val := ""
			if len(v.Value) == 2 {
				val = fmt.Sprint(v.Value[1])
			}
			lines = append(lines, "{"+strings.Join(labels, ", ")+"} = "+val)
		}
		return strings.Join(lines, "\n"), nil
	default:
		return "", fmt.Errorf("参考值只支持即时查询（得到 %s）", kind)
	}
}

// firstValue 从 vector 或 scalar 结果里取第一个数。
func firstValue(kind string, raw json.RawMessage) (float64, error) {
	var pair []any
	switch kind {
	case "scalar":
		if err := json.Unmarshal(raw, &pair); err != nil {
			return 0, err
		}
	case "vector":
		var vec []struct {
			Value []any `json:"value"`
		}
		if err := json.Unmarshal(raw, &vec); err != nil {
			return 0, err
		}
		if len(vec) == 0 {
			return math.NaN(), nil
		}
		pair = vec[0].Value
	default:
		return 0, fmt.Errorf("只支持返回单个数的查询（得到 %s）", kind)
	}
	if len(pair) != 2 {
		return math.NaN(), nil
	}
	s, _ := pair[1].(string)
	return strconv.ParseFloat(s, 64)
}

func short(s string) string {
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

// Pending 是待复原清单：注入前写下“出事了要怎么复原”，复原成功后删掉。
// 评测程序中途崩溃或被 Ctrl+C 打断时，simpleops-eval restore 照它补做。
type Pending struct {
	CaseID  string    `json:"case_id"`
	Created time.Time `json:"created"`
	Restore []string  `json:"restore"` // 已经替换好变量的命令
}

// SavePending 写入待复原清单。
func SavePending(path string, p Pending) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(path, raw, 0o600)
}

// LoadPending 读取待复原清单；没有时返回 nil。
func LoadPending(path string) (*Pending, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Pending
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("待复原清单 %s 损坏：%w", path, err)
	}
	return &p, nil
}

// ClearPending 删除待复原清单。
func ClearPending(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

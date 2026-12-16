// Package sensitive 检测和打码敏感信息（密码、密钥、令牌、个人信息）。
//
// Agent（命令输出、监控和日志结果、MCP 返回、聊天附件）和知识库平台（导入和保存文档）都用它，
// 所以单独成包，不依赖任何一边。
package sensitive

import (
	"regexp"
	"sort"
	"strings"
)

// 导入和保存文档时检测敏感信息（见 docs/design/12 4.3 节）。
//
// 发现后由用户选择：打码后保存（推荐）/ 仍然保存 / 取消。批量和 zip 导入默认打码。
// 检测结果只记类型和数量，不记原文；返回给页面的预览也是打过码的。

// 敏感信息的处理方式。
const (
	SensitiveAsk  = ""     // 发现了就先问用户（返回 *SensitiveError）
	SensitiveMask = "mask" // 打码后保存
	SensitiveKeep = "keep" // 用户确认仍然保存原文
)

// SensitiveCount 是检测到的某类敏感信息的数量（不记原文）。
type SensitiveCount struct {
	Kind   string `json:"kind"`
	Count  int    `json:"count"`
	Masked bool   `json:"masked"` // 是否已打码
}

// Finding 是检测到的一处敏感信息。
type Finding struct {
	Line    int    `json:"line"`    // 第几行（从 1 开始）
	Kind    string `json:"kind"`    // 类型，例如“密码”“私钥”
	Preview string `json:"preview"` // 打码后的那一行（截短），方便用户确认是哪里
}

// SensitiveError 表示内容里有敏感信息，需要用户决定怎么处理。
type SensitiveError struct {
	Findings []Finding
}

func (e *SensitiveError) Error() string {
	return "内容里可能有密码、密钥等敏感信息，请选择打码后保存、仍然保存或取消"
}

// sensitiveRule 是一条检测规则。secret 是正则里要打码的分组号（0 表示整段）。
type sensitiveRule struct {
	kind   string
	re     *regexp.Regexp
	secret int
	// valid 不为 nil 时再做一次校验（例如身份证校验位），减少误报。
	valid func(s string) bool
	// personal 为 true 表示是个人信息（手机号、身份证号）。工具输出打码时不用这类规则：
	// 命令和监控输出里满是长数字（字节数、时间戳），按手机号打码会把真实数值改掉。
	personal bool
}

var sensitiveRules = []sensitiveRule{
	{kind: "私钥", re: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{kind: "云厂商 AccessKey", re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b|\bLTAI[0-9A-Za-z]{12,30}\b`)},
	{kind: "API Key", re: regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{20,}|\bgh[pousr]_[A-Za-z0-9]{30,}\b|\bxox[baprs]-[A-Za-z0-9-]{10,}\b|\bAIza[0-9A-Za-z_\-]{35}\b|\bglpat-[A-Za-z0-9_\-]{20,}\b`)},
	{kind: "JWT 令牌", re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{kind: "连接串里的密码", re: regexp.MustCompile(`\b[a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@]+:([^\s@/]+)@`), secret: 1, valid: notPlaceholder},
	{kind: "密码或令牌", re: regexp.MustCompile(`(?i)(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|secret[_-]?key|密码|口令|令牌)["']?\s*[:=：]\s*["']?([^\s"'，,;；]{4,})`), secret: 1, valid: notPlaceholder},
	{kind: "手机号（个人信息）", re: regexp.MustCompile(`(?:^|[^\d])(1[3-9]\d{9})(?:[^\d]|$)`), secret: 1, personal: true},
	{kind: "身份证号（个人信息）", re: regexp.MustCompile(`(?:^|[^\dXx])(\d{17}[\dXx])(?:[^\dXx]|$)`), secret: 1, valid: validChineseID, personal: true},
}

// placeholders 是文档里常见的“示意值”，不算敏感信息。
var placeholders = []string{"***", "xxx", "<", "${", "{{", "your", "changeme", "example", "示例", "你的", "******", "null", "none", "true", "false"}

func notPlaceholder(v string) bool {
	lower := strings.ToLower(v)
	for _, p := range placeholders {
		if strings.Contains(lower, p) {
			return false
		}
	}
	return strings.Trim(v, "*.") != ""
}

// validChineseID 校验 18 位身份证号的校验位。
func validChineseID(id string) bool {
	if len(id) != 18 {
		return false
	}
	weights := []int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	checks := "10X98765432"
	sum := 0
	for i := 0; i < 17; i++ {
		sum += int(id[i]-'0') * weights[i]
	}
	return strings.ToUpper(id[17:]) == string(checks[sum%11])
}

// span 是内容里要打码的一段（字节位置）。
type span struct {
	start, end int
	kind       string
}

// DetectSensitive 检测内容里的敏感信息，返回发现的位置和打码后的内容。
func DetectSensitive(content string) ([]Finding, string) {
	return detect(content, true)
}

// MaskSecrets 给工具输出打码：命令输出、Prometheus 标签、MCP 结果交给模型和页面之前先过一遍，
// 只打密码、令牌、私钥、AccessKey 这类机密，不打手机号、身份证号（输出里的长数字多是字节数、时间戳）。
// 返回打码后的文字和打码的处数。
func MaskSecrets(content string) (string, int) {
	if content == "" {
		return content, 0
	}
	findings, masked := detect(content, false)
	return masked, len(findings)
}

// detect 是 DetectSensitive 和 MaskSecrets 共用的检测；personal 为 false 时跳过个人信息规则。
func detect(content string, personal bool) ([]Finding, string) {
	var spans []span
	for _, rule := range sensitiveRules {
		if rule.personal && !personal {
			continue
		}
		for _, m := range rule.re.FindAllStringSubmatchIndex(content, -1) {
			start, end := m[0], m[1]
			if rule.secret > 0 {
				start, end = m[2*rule.secret], m[2*rule.secret+1]
			}
			if start < 0 {
				continue
			}
			if rule.valid != nil && !rule.valid(content[start:end]) {
				continue
			}
			spans = append(spans, span{start, end, rule.kind})
		}
	}
	if len(spans) == 0 {
		return nil, content
	}

	// 去掉重叠的（例如私钥块里的内容又被别的规则命中），保留先出现、范围大的。
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	var kept []span
	for _, s := range spans {
		if len(kept) > 0 && s.start < kept[len(kept)-1].end {
			continue
		}
		kept = append(kept, s)
	}

	// 从后往前替换，前面的位置不会变。
	masked := content
	for i := len(kept) - 1; i >= 0; i-- {
		s := kept[i]
		masked = masked[:s.start] + maskValue(content[s.start:s.end], s.kind) + masked[s.end:]
	}

	maskedLines := strings.Split(masked, "\n")
	var findings []Finding
	for _, s := range kept {
		line := strings.Count(content[:s.start], "\n") + 1
		preview := ""
		if line-1 < len(maskedLines) {
			preview = truncateRunes(strings.TrimSpace(maskedLines[line-1]), 80)
		}
		findings = append(findings, Finding{Line: line, Kind: s.kind, Preview: preview})
	}
	return findings, masked
}

// maskValue 打码：私钥整块换掉；其它保留前 2～4 个字符，方便认出是哪个，其余换成星号。
func maskValue(v, kind string) string {
	if kind == "私钥" {
		return "-----BEGIN PRIVATE KEY-----\n[私钥已打码]\n-----END PRIVATE KEY-----"
	}
	keep := 2
	if strings.HasPrefix(v, "sk-") || strings.HasPrefix(v, "gh") || strings.HasPrefix(v, "AKIA") || strings.HasPrefix(v, "LTAI") {
		keep = 4
	}
	r := []rune(v)
	if len(r) <= keep {
		return "******"
	}
	return string(r[:keep]) + "******"
}

// countFindings 把发现的问题按类型汇总，存进版本记录（只记类型和数量）。
func countFindings(findings []Finding, masked bool) []SensitiveCount {
	counts := map[string]int{}
	var order []string
	for _, f := range findings {
		if counts[f.Kind] == 0 {
			order = append(order, f.Kind)
		}
		counts[f.Kind]++
	}
	out := make([]SensitiveCount, 0, len(order))
	for _, k := range order {
		out = append(out, SensitiveCount{Kind: k, Count: counts[k], Masked: masked})
	}
	return out
}

// applySensitivePolicy 按处理方式处理内容：返回要保存的内容和要记录的检测结果。
// mode 为 SensitiveAsk 且发现了敏感信息时返回 *SensitiveError。
func ApplyPolicy(content, mode string) (string, []SensitiveCount, error) {
	findings, masked := DetectSensitive(content)
	if len(findings) == 0 {
		return content, []SensitiveCount{}, nil
	}
	switch mode {
	case SensitiveMask:
		return masked, countFindings(findings, true), nil
	case SensitiveKeep:
		return content, countFindings(findings, false), nil
	default:
		return "", nil, &SensitiveError{Findings: findings}
	}
}

// ApplySensitive 按处理方式处理一段文字，聊天附件也用这套规则：keep 保留原文，其他值都按打码处理。
// 返回处理后的文字和检测结果（只有类型和数量）。
func ApplySensitive(content, mode string) (string, []SensitiveCount) {
	if mode != SensitiveKeep {
		mode = SensitiveMask
	}
	out, counts, _ := ApplyPolicy(content, mode)
	return out, counts
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

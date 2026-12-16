package rag

import "github.com/zed123-hub/simpleops-agent/internal/sensitive"

// 敏感信息检测在 internal/sensitive（Agent 也用）。这里起几个别名，知识库里的代码照旧写法不变。

// 敏感信息的处理方式。
const (
	SensitiveAsk  = sensitive.SensitiveAsk
	SensitiveMask = sensitive.SensitiveMask
	SensitiveKeep = sensitive.SensitiveKeep
)

type (
	// SensitiveCount 是一个版本里检测到的某类敏感信息的数量（不记原文）。
	SensitiveCount = sensitive.SensitiveCount
	// Finding 是检测到的一处敏感信息。
	Finding = sensitive.Finding
	// SensitiveError 表示内容里有敏感信息，需要用户决定怎么处理。
	SensitiveError = sensitive.SensitiveError
)

// DetectSensitive 检测敏感信息，返回发现的地方和打码后的全文。
func DetectSensitive(content string) ([]Finding, string) { return sensitive.DetectSensitive(content) }

// ApplySensitive 按处理方式打码（不问用户）。
func ApplySensitive(content, mode string) (string, []SensitiveCount) {
	return sensitive.ApplySensitive(content, mode)
}

func applySensitivePolicy(content, mode string) (string, []SensitiveCount, error) {
	return sensitive.ApplyPolicy(content, mode)
}

// truncateRunes 按字符截短。
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// MaskSecrets 给工具输出打码（不含个人信息规则），返回打码后的文字和打码的处数。
func MaskSecrets(content string) (string, int) { return sensitive.MaskSecrets(content) }

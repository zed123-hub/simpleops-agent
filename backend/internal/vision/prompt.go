package vision

import (
	"strings"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// systemPrompt 让模型按固定格式输出（prompts/vision/system.md）。格式用加粗的小标题而不是 Markdown 标题：
// 识别结果要插进文档中间，用 # 标题会打乱文档原来的目录和切块。
var systemPrompt = prompts.Text("vision/system.md")

// userPrompt 是随图片一起发的说明（prompts/vision/user.tmpl）：图片从哪来、原文里的说明文字，帮模型理解上下文。
func userPrompt(hint string) string {
	return prompts.Render("vision/user.tmpl", map[string]string{"Hint": strings.TrimSpace(hint)})
}

// maxTextRunes 是一张图的识别结果最多保留多少字（扫描页正文较长，留得宽一些）。
const maxTextRunes = 20000

// Normalize 整理模型的输出，让它能安全地插进文档：
//   - 去掉整段包着的 ```markdown 代码块外壳；
//   - 代码块外的 # 标题改成加粗（不打乱文档的标题层级）；
//   - 去掉多余的空行，太长的截断。
func Normalize(text string) string {
	text = strings.TrimSpace(strings.ReplaceAll(stripThink(text), "\r\n", "\n"))
	for _, fence := range []string{"```markdown\n", "```md\n", "```\n"} {
		if strings.HasPrefix(text, fence) && strings.HasSuffix(text, "```") {
			text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, fence), "```"))
			break
		}
	}
	lines := strings.Split(text, "\n")
	inCode := false
	blank := 0
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
		}
		if !inCode && strings.HasPrefix(trimmed, "#") {
			if title := strings.TrimSpace(strings.TrimLeft(trimmed, "#")); title != "" {
				line = "**" + strings.Trim(title, "*") + "**"
			}
		}
		if !inCode && trimmed == "" {
			blank++
			if blank > 1 {
				continue
			}
		} else {
			blank = 0
		}
		out = append(out, line)
	}
	if inCode {
		out = append(out, "```") // 模型的代码块没闭合：补上，免得后面的正文都变成代码
	}
	text = strings.TrimSpace(strings.Join(out, "\n"))
	if utf8.RuneCountInString(text) > maxTextRunes {
		runes := []rune(text)
		text = string(runes[:maxTextRunes])
		if strings.Count(text, "```")%2 == 1 {
			text += "\n```" // 截在代码块中间：补上结尾
		}
		text += "\n\n（识别结果太长，后面的部分没有保留）"
	}
	return text
}

// stripThink 去掉思考过程：本地开源的视觉模型（例如 Qwen3-VL 的思考版）在服务没开推理解析时，
// 会把 <think>……</think> 写在正文前面，不能当成图片内容存进知识库。也处理开头的 <think> 被模板吃掉、只剩 </think> 的情况。
func stripThink(text string) string {
	for {
		i := strings.Index(text, "<think>")
		if i < 0 {
			break
		}
		j := strings.Index(text[i:], "</think>")
		if j < 0 {
			return text[:i] // 没想完就结束了：后面都是思考过程
		}
		text = text[:i] + text[i+j+len("</think>"):]
	}
	if i := strings.Index(text, "</think>"); i >= 0 {
		text = text[i+len("</think>"):]
	}
	return text
}

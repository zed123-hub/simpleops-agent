package vision

import (
	"strings"
	"unicode/utf8"
)

// systemPrompt 让模型按固定格式输出。格式用加粗的小标题而不是 Markdown 标题：
// 识别结果要插进文档中间，用 # 标题会打乱文档原来的目录和切块。
const systemPrompt = `你是运维知识库的“图片理解”助手。把用户给的一张图片转成可以检索的文字。
严格按下面的格式输出，没有内容的部分整段省略，不要输出格式以外的任何话：

**图片类型**：从“截图、照片、架构图、流程图、拓扑图、时序图、表格、监控图表、文档扫描页、其他”里选一个，可以补充几个字。
**描述**：用 2～5 句话说明图片表达了什么：关键对象、数值、状态、趋势、异常。只写图里看得到的，不要猜测图外的信息。
**图里的文字**：按阅读顺序原样抄下图里的所有文字，保留原来的语言，不要翻译、不要改写；表格用 Markdown 表格；看不清的地方写“[看不清]”。文档扫描页要完整抄下全部正文。
**流程图**：只有流程图、架构图、拓扑图、时序图才写这一部分：用一个 mermaid 代码块（` + "```mermaid" + `）画出节点和连线，节点文字和图里一致。`

// userPrompt 是随图片一起发的说明：图片从哪来、原文里的说明文字，帮模型理解上下文。
func userPrompt(hint string) string {
	if strings.TrimSpace(hint) == "" {
		return "请按格式识别这张图片。"
	}
	return "请按格式识别这张图片。" + strings.TrimSpace(hint)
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

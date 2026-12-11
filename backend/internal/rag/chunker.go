package rag

import (
	"strings"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// maxChunkRunes 是每段的大致字数上限。太长检索不准，太短会把一个完整步骤切断。
// 这是初始值，用检索评估（eval.go）比较后可以调整。
const maxChunkRunes = 800

// hardLimitRunes 是一段的硬上限：没有空行的大段文字（例如贴进来的长日志）、超长代码块，
// 到这个长度也要切开，否则向量模型一次放不下（常见上限约 8000 token）。
const hardLimitRunes = 3000

// chunkContent 按正文格式切块：代码按代码的规则切，其余按 Markdown 切。
// 最后把单行就超长的段（压缩过的 JS、一行的 JSON 导出）再按字数切开，保证每段都放得进向量模型。
func chunkContent(content, format string) []Chunk {
	var chunks []Chunk
	if format == docparse.FormatCode {
		chunks = splitCode(content)
	} else {
		chunks = splitIntoChunks(content)
	}
	return splitOversized(chunks)
}

// splitOversized 把超过 hardLimitRunes 的段按字数切成几段，行号、章节、位置照旧（它们都在同一行里）。
func splitOversized(chunks []Chunk) []Chunk {
	out := make([]Chunk, 0, len(chunks))
	for _, c := range chunks {
		if utf8.RuneCountInString(c.Content) <= hardLimitRunes {
			out = append(out, c)
			continue
		}
		runes := []rune(c.Content)
		for start := 0; start < len(runes); start += hardLimitRunes {
			piece := c
			piece.Content = string(runes[start:min(start+hardLimitRunes, len(runes))])
			out = append(out, piece)
		}
	}
	for i := range out {
		out[i].Seq = i + 1
	}
	return out
}

// headingPath 把标题层级连成 "故障处理 > 磁盘满"，跳级留下的空位不显示
// （例如 PPT、Excel 解析出来的内容从 ## 开始，没有一级标题）。
func headingPath(headings []string) string {
	parts := make([]string, 0, len(headings))
	for _, h := range headings {
		if h != "" {
			parts = append(parts, h)
		}
	}
	return strings.Join(parts, " > ")
}

// splitIntoChunks 把 Markdown / 纯文本切成若干段。
//
// 切分规则（尽量让一段是一个完整的意思）：
//  1. 遇到 Markdown 标题（# 开头）就开始新的一段，并记住所在章节；
//  2. 同一章节内按空行分段，累计超过 maxChunkRunes 时再切一刀；
//  3. 代码块（``` 包围）不从中间切断，因为命令和它的说明要放在一起；
//  4. 但任何一段超过 hardLimitRunes 都在行尾切开；
//  5. 遇到位置标记（<!-- @loc page=3 -->，Word/Excel/PPT/PDF 解析时加的）开始新的一段，
//     之后的片段都记下这个位置，直到下一个标记。标记行本身不进片段。
func splitIntoChunks(content string) []Chunk {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")

	var (
		chunks    []Chunk
		headings  []string // 当前所在的标题层级，例如 ["故障处理", "磁盘满"]
		buffer    []string // 当前段落累积的行
		startLine int      // 当前段落的起始行号（从 1 开始）
		inCode    bool     // 是否在代码块里
		locator   string   // 当前所在的原件位置（位置标记）
	)

	flush := func(endLine int) {
		text := strings.TrimSpace(strings.Join(buffer, "\n"))
		if text != "" {
			chunks = append(chunks, Chunk{
				Seq:       len(chunks) + 1,
				Heading:   headingPath(headings),
				Content:   text,
				StartLine: startLine,
				EndLine:   endLine,
				Locator:   locator,
			})
		}
		buffer = nil
		startLine = 0
	}

	for i, line := range lines {
		lineNo := i + 1
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
		}

		// 规则 5：位置标记开启新段落。
		if !inCode && strings.HasPrefix(trimmed, "<!-- @loc ") {
			if loc, ok := docparse.ParseMarker(trimmed); ok {
				flush(lineNo - 1)
				locator = loc.String()
				continue
			}
		}

		// 规则 1：标题开启新段落。
		if !inCode && strings.HasPrefix(trimmed, "#") {
			if level, title := parseHeading(trimmed); level > 0 {
				flush(lineNo - 1)
				if level <= len(headings) {
					headings = headings[:level-1]
				}
				for len(headings) < level-1 {
					headings = append(headings, "") // 跳级标题（例如 # 后直接 ###）时补空位
				}
				headings = append(headings, title)
				continue
			}
		}

		if startLine == 0 {
			if trimmed == "" {
				continue // 段首的空行不要
			}
			startLine = lineNo
		}
		buffer = append(buffer, line)

		// 规则 2：空行处检查长度，超过上限就切一刀（代码块内不切，规则 3）。
		size := runeCount(buffer)
		if !inCode && trimmed == "" && size >= maxChunkRunes {
			flush(lineNo)
		} else if size >= hardLimitRunes { // 规则 4
			flush(lineNo)
		}
	}
	flush(len(lines))
	return chunks
}

// parseHeading 解析 Markdown 标题行，返回级别（# 的个数）和标题文字。
// 不是合法标题时（例如 "#hashtag"）返回级别 0。
func parseHeading(line string) (int, string) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, ""
	}
	return level, strings.TrimSpace(line[level:])
}

// runeCount 统计若干行的总字数（按字符而不是字节，中文一个字算一个；换行也算一个字）。
func runeCount(lines []string) int {
	total := 0
	for _, line := range lines {
		total += utf8.RuneCountInString(line) + 1
	}
	return total
}

// splitCode 把代码文件切成若干段（每段记下起止行号，引用时写“第 20–48 行”）：
//   - 累计超过 maxChunkRunes 后，在空行处、或下一行是顶格写的新定义（函数、类、YAML 顶层键）之前切开，
//     尽量不把一个函数切成两半；
//   - 超过 hardLimitRunes 时不管在哪都切开；
//   - 每段的“章节”取段里第一行顶格写的代码（例如 func main() {），来源里能看出是哪个函数。
func splitCode(content string) []Chunk {
	lines := strings.Split(content, "\n")
	var (
		chunks    []Chunk
		buffer    []string
		startLine int
	)
	flush := func(endLine int) {
		text := strings.TrimRight(strings.Join(buffer, "\n"), " \t\n")
		if strings.TrimSpace(text) != "" {
			chunks = append(chunks, Chunk{
				Seq:       len(chunks) + 1,
				Heading:   codeHeading(buffer),
				Content:   text,
				StartLine: startLine,
				EndLine:   endLine,
			})
		}
		buffer, startLine = nil, 0
	}
	for i, line := range lines {
		lineNo := i + 1
		if startLine == 0 {
			if strings.TrimSpace(line) == "" {
				continue
			}
			startLine = lineNo
		}
		buffer = append(buffer, line)
		size := runeCount(buffer)
		nextTopLevel := i+1 < len(lines) && isTopLevelLine(lines[i+1])
		if size >= maxChunkRunes && (strings.TrimSpace(line) == "" || nextTopLevel) {
			flush(lineNo)
		} else if size >= hardLimitRunes {
			flush(lineNo)
		}
	}
	flush(len(lines))
	return chunks
}

// isTopLevelLine 判断一行是不是顶格写的新内容（不是缩进、不是右括号、不是空行）。
func isTopLevelLine(line string) bool {
	if line == "" || line[0] == ' ' || line[0] == '\t' {
		return false
	}
	switch line[0] {
	case '}', ')', ']':
		return false
	}
	return true
}

// codeHeading 取段里第一行顶格写的、不是注释的代码，最多 60 个字。
func codeHeading(lines []string) string {
	for _, line := range lines {
		if !isTopLevelLine(line) {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "--") ||
			strings.HasPrefix(trimmed, "/*") || strings.HasPrefix(trimmed, "*") {
			continue
		}
		if utf8.RuneCountInString(trimmed) > 60 {
			trimmed = string([]rune(trimmed)[:60]) + "…"
		}
		return trimmed
	}
	return ""
}

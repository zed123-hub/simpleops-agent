package docparse

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 纯文字、代码、CSV。

// DecodeText 把字节转成文字：UTF-8 直接用（去掉 BOM）；带 BOM 的 UTF-16 按 UTF-16 解码；
// 否则按 GB18030 解码（中文 Windows 记事本常见的编码）；都不对时报错。换行统一成 \n。
func DecodeText(data []byte) (string, error) {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		data = data[3:]
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		return normalizeNewlines(decodeUTF16(data)), nil
	}
	if utf8.Valid(data) {
		return normalizeNewlines(string(data)), nil
	}
	decoded, err := simplifiedchinese.GB18030.NewDecoder().Bytes(data)
	if err != nil || !utf8.Valid(decoded) || bytes.ContainsRune(decoded, utf8.RuneError) {
		return "", errors.New("不是文本文件，或者编码无法识别（请存成 UTF-8）")
	}
	return normalizeNewlines(string(decoded)), nil
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

func decodeUTF16(data []byte) string {
	bigEndian := data[0] == 0xFE
	data = data[2:]
	units := make([]uint16, 0, len(data)/2)
	for i := 0; i+1 < len(data); i += 2 {
		if bigEndian {
			units = append(units, uint16(data[i])<<8|uint16(data[i+1]))
		} else {
			units = append(units, uint16(data[i+1])<<8|uint16(data[i]))
		}
	}
	return string(utf16.Decode(units))
}

// parseText 解析纯文字、代码、CSV。
func parseText(name, kind string, data []byte, limits Limits) (*Result, error) {
	text, err := DecodeText(data)
	if err != nil {
		return nil, err
	}
	switch kind {
	case KindMarkdown:
		return &Result{Format: FormatMarkdown, Content: text}, nil
	case KindCSV:
		return parseCSV(name, text, limits)
	}
	return &Result{Format: FormatCode, Language: LanguageOf(name), Content: text}, nil
}

// codeLanguages 是扩展名 → 语言名（和 Markdown 代码块的语言名一致，前端按它高亮）。
var codeLanguages = map[string]string{
	".go": "go", ".py": "python", ".java": "java", ".js": "javascript", ".mjs": "javascript", ".cjs": "javascript",
	".ts": "typescript", ".tsx": "tsx", ".jsx": "jsx", ".vue": "vue", ".c": "c", ".h": "c", ".cpp": "cpp", ".cc": "cpp",
	".cxx": "cpp", ".hpp": "cpp", ".cs": "csharp", ".rs": "rust", ".rb": "ruby", ".php": "php", ".kt": "kotlin",
	".kts": "kotlin", ".swift": "swift", ".scala": "scala", ".lua": "lua", ".pl": "perl", ".r": "r", ".sql": "sql",
	".sh": "bash", ".bash": "bash", ".zsh": "bash", ".ksh": "bash", ".ps1": "powershell", ".psm1": "powershell",
	".bat": "bat", ".cmd": "bat", ".yml": "yaml", ".yaml": "yaml", ".json": "json", ".jsonl": "json",
	".toml": "toml", ".ini": "ini", ".conf": "ini", ".cfg": "ini", ".cnf": "ini", ".properties": "properties",
	".env": "bash", ".xml": "xml", ".html": "html", ".htm": "html", ".css": "css", ".scss": "scss", ".less": "less",
	".tf": "hcl", ".hcl": "hcl", ".proto": "protobuf", ".gradle": "groovy", ".groovy": "groovy",
	".dockerfile": "dockerfile", ".mk": "makefile", ".log": "log", ".diff": "diff", ".patch": "diff",
	".j2": "jinja", ".tpl": "go-template", ".service": "ini", ".timer": "ini", ".repo": "ini",
}

// specialNames 是没有扩展名但有固定名字的文件。
var specialNames = map[string]string{
	"dockerfile": "dockerfile", "containerfile": "dockerfile", "makefile": "makefile", "jenkinsfile": "groovy",
	"vagrantfile": "ruby", "gemfile": "ruby", "crontab": "bash", "nginx.conf": "nginx", ".bashrc": "bash",
	".bash_profile": "bash", ".profile": "bash", ".gitignore": "gitignore",
}

// LanguageOf 按文件名猜代码的语言，猜不出时返回空。
func LanguageOf(name string) string {
	base := strings.ToLower(path.Base(strings.ReplaceAll(name, `\`, "/")))
	if lang, ok := specialNames[base]; ok {
		return lang
	}
	if strings.HasPrefix(base, "dockerfile") {
		return "dockerfile"
	}
	return codeLanguages[path.Ext(base)]
}

// 表格按“表头 + 一批行”分块，每块是一个单独的 Markdown 表格，前面加位置标记。
// 表头每块都重复一遍，检索出来的片段能看懂。
const (
	tableBlockRows  = 20   // 一块最多多少行（小一些检索更准，点来源时高亮的范围也更小）
	tableBlockRunes = 1000 // 一块最多多少字（行很宽时按字数提前分块）
	maxTableColumns = 60   // 最多读多少列
)

// parseCSV 把 CSV / TSV 转成 Markdown 表格。
func parseCSV(name, text string, limits Limits) (*Result, error) {
	reader := csv.NewReader(strings.NewReader(text))
	if strings.EqualFold(path.Ext(name), ".tsv") {
		reader.Comma = '\t'
	}
	reader.FieldsPerRecord = -1 // 每行列数可以不一样
	reader.LazyQuotes = true
	res := &Result{Format: FormatMarkdown}
	var rows [][]string
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("CSV 格式有误：%v", err)
		}
		if len(rows) >= limits.MaxSheetRows+1 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("行数太多，只导入了前 %d 行", limits.MaxSheetRows))
			break
		}
		rows = append(rows, record)
	}
	tb := newTableWriter(TitleFromFileName(name), "")
	for i, row := range rows {
		tb.addRow(i+1, row)
	}
	res.Content = tb.finish()
	if tb.truncatedCols {
		res.Warnings = append(res.Warnings, fmt.Sprintf("列数太多，只导入了前 %d 列", maxTableColumns))
	}
	return res, nil
}

// TitleFromFileName 去掉目录和扩展名，作为标题。
func TitleFromFileName(name string) string {
	base := path.Base(strings.ReplaceAll(name, `\`, "/"))
	return strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
}

// tableWriter 把一张表（第一行非空行当表头）写成分块的 Markdown 表格。
// sheet 不为空时（Excel）位置标记写工作表和单元格范围；为空时（CSV）写行号范围。
type tableWriter struct {
	title         string
	sheet         string
	header        []string
	headerRow     int
	rows          [][]string
	rowNos        []int
	width         int
	out           strings.Builder
	truncatedCols bool
	captions      []string // 表头上面的标题行（例如合并单元格写的“××清单（12 月巡检）”）
}

func nonEmptyCount(cells []string) int {
	n := 0
	for _, c := range cells {
		if strings.TrimSpace(c) != "" {
			n++
		}
	}
	return n
}

func firstNonEmpty(cells []string) string {
	for _, c := range cells {
		if c = strings.TrimSpace(c); c != "" {
			return c
		}
	}
	return ""
}

func newTableWriter(title, sheet string) *tableWriter {
	return &tableWriter{title: title, sheet: sheet}
}

// addRow 加一行（rowNo 是原表里的行号，从 1 开始）。全空的行跳过。
func (t *tableWriter) addRow(rowNo int, cells []string) {
	cells = trimTrailingEmpty(cells)
	if len(cells) == 0 {
		return
	}
	if len(cells) > maxTableColumns {
		cells = cells[:maxTableColumns]
		t.truncatedCols = true
	}
	if t.header == nil {
		t.header, t.headerRow = cells, rowNo
		t.width = len(cells)
		return
	}
	// 第一行只有一个格子有字、下一行有好几列：第一行是表格标题，不是表头。
	// 标题写在表格上面，真正的表头每块都重复，切开的后几块也看得懂每列是什么。
	if len(t.rows) == 0 && t.out.Len() == 0 && nonEmptyCount(t.header) == 1 && nonEmptyCount(cells) >= 2 {
		t.captions = append(t.captions, firstNonEmpty(t.header))
		t.header, t.headerRow = cells, rowNo
		t.width = len(cells)
		return
	}
	if len(cells) > t.width {
		t.width = len(cells)
	}
	t.rows = append(t.rows, cells)
	t.rowNos = append(t.rowNos, rowNo)
	if len(t.rows) >= tableBlockRows || t.pendingRunes() >= tableBlockRunes {
		t.flush()
	}
}

func (t *tableWriter) pendingRunes() int {
	n := 0
	for _, row := range t.rows {
		for _, c := range row {
			n += utf8.RuneCountInString(c) + 3
		}
	}
	return n
}

// flush 把攒着的行写成一块表格。
func (t *tableWriter) flush() {
	if t.header == nil {
		return
	}
	if len(t.rows) == 0 && t.out.Len() > 0 {
		return // 只有表头、前面已经写过块了
	}
	first, last := t.headerRow, t.headerRow
	if len(t.rowNos) > 0 {
		first, last = t.rowNos[0], t.rowNos[len(t.rowNos)-1]
	}
	loc := Locator{Rows: fmt.Sprintf("%d-%d", first, last)}
	if t.sheet != "" {
		loc = Locator{Sheet: t.sheet, Range: fmt.Sprintf("A%d:%s%d", first, ColumnName(t.width), last)}
	}
	t.out.WriteString(loc.Marker())
	t.out.WriteString("\n")
	for _, c := range t.captions {
		t.out.WriteString("**" + c + "**\n\n")
	}
	t.captions = nil
	writeMarkdownTable(&t.out, t.header, t.rows, t.width)
	t.out.WriteString("\n")
	t.rows, t.rowNos = nil, nil
}

func (t *tableWriter) finish() string {
	t.flush()
	return t.out.String()
}

// writeMarkdownTable 写一个 Markdown 表格（header 为表头）。
func writeMarkdownTable(out *strings.Builder, header []string, rows [][]string, width int) {
	if width < len(header) {
		width = len(header)
	}
	if width == 0 {
		return
	}
	writeRow := func(cells []string) {
		out.WriteString("|")
		for i := 0; i < width; i++ {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			out.WriteString(" ")
			out.WriteString(escapeCell(cell))
			out.WriteString(" |")
		}
		out.WriteString("\n")
	}
	writeRow(header)
	out.WriteString("|")
	for i := 0; i < width; i++ {
		out.WriteString(" --- |")
	}
	out.WriteString("\n")
	for _, row := range rows {
		writeRow(row)
	}
}

// escapeCell 让单元格内容能放进 Markdown 表格：竖线转义、换行换成 <br>。
func escapeCell(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\n", "<br>")
}

func trimTrailingEmpty(cells []string) []string {
	end := len(cells)
	for end > 0 && strings.TrimSpace(cells[end-1]) == "" {
		end--
	}
	return cells[:end]
}

// ColumnName 把列号（从 1 开始）转成 Excel 的列名：1→A，27→AA。
func ColumnName(n int) string {
	if n < 1 {
		n = 1
	}
	name := ""
	for n > 0 {
		n--
		name = string(rune('A'+n%26)) + name
		n /= 26
	}
	return name
}

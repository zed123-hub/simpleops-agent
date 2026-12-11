package devwork

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 本文件是参数表：从 Agent 输出的 Markdown 表格里读出每一行，检查每个值的出处，再排成统一的表格。
//
// 参数表的列固定为：分类 | 参数 | 值 | 出处 | 说明。出处只认这几种写法：
//
//	[E3]     这次起草时用只读工具查到的（来源编号，和对话里的来源一样，可以点开核对）
//	需求     开发单的需求说明里写明的
//	阶段2    前面已经定稿的阶段里定下的（例如详细设计里定了子网划分）
//	现状     要合并到的那篇参数表里原来就有的值（只有阶段选了已有的开发资料时才认，见 layout.go）
//	待确认   查不到、也没人定过：值留空，等人填
//
// “不让 Agent 编”是由程序保证的，不只靠提示词：Agent 写的行如果出处为空、写法不认识、引用了这次起草里
// 并不存在的来源编号，或者写着“待确认”却填了值，程序会把值挪到说明里（“Agent 给的值（无出处）：…”），
// 值留空、出处改成“待确认”，并在检查结果里说明。人自己填的行可以写别的出处（例如“CMDB”“张三确认”），
// 没写时记成“人工填写”。

// 出处的种类（ParamRow.SourceKind）。
const (
	SourceEvidence    = "evidence"    // 来源编号 [E1]
	SourceRequirement = "requirement" // 需求说明
	SourceStage       = "stage"       // 前面定稿的阶段
	SourcePending     = "pending"     // 待确认
	SourceManual      = "manual"      // 人填的，出处是人写的说明
	SourceBase        = "base"        // 现状：合并前那篇参数表里就有的值
)

// PendingText 是“待确认”的统一写法。
const PendingText = "待确认"

// BaseText 是“现状”的统一写法。
const BaseText = "现状"

// ParamRow 是参数表的一行。
type ParamRow struct {
	Category   string   `json:"category"`           // 分类：网络、Kubernetes、Terraform……
	Name       string   `json:"name"`               // 参数名
	Value      string   `json:"value"`              // 值（待确认时为空）
	Source     string   `json:"source"`             // 出处，原样显示：[E3]、需求、阶段2、待确认、人写的说明
	SourceKind string   `json:"source_kind"`        // 出处的种类（上面的常量）
	Evidence   []string `json:"evidence,omitempty"` // 出处里的来源编号，例如 ["E3"]
	Stage      int      `json:"stage,omitempty"`    // 出处是第几个阶段
	Note       string   `json:"note"`               // 说明
}

// paramColumns 是表头里认得的列名（中英文都认，Agent 偶尔会写成英文）。
var paramColumns = map[string][]string{
	"category": {"分类", "类别", "类型", "category"},
	"name":     {"参数", "参数名", "名称", "项目", "parameter", "name", "key"},
	"value":    {"值", "取值", "参数值", "设定值", "value"},
	"source":   {"出处", "来源", "依据", "source"},
	"note":     {"说明", "备注", "用途", "note", "notes", "description"},
}

var (
	evidenceRef = regexp.MustCompile(`\[?\b(E\d+)\b\]?`)
	stageRef    = regexp.MustCompile(`阶段\s*(\d+)`)
)

// ParseParamTable 从 Markdown 里找出参数表（表头含“参数”“值”“出处”三列的表格），读出全部行。
// 一份答复里有几张这样的表（例如按分类分开写）都读出来，顺序不变。找不到时返回空。
func ParseParamTable(markdown string) []ParamRow {
	var (
		rows    []ParamRow
		columns map[string]int // 当前表格里各列的位置；nil 表示不在参数表里
		header  []string       // 上一行（可能是表头）
	)
	for _, raw := range strings.Split(markdown, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "|") {
			columns, header = nil, nil
			continue
		}
		cells := splitRow(line)
		if isSeparator(cells) {
			if header != nil {
				columns = mapColumns(header)
			}
			header = nil
			continue
		}
		if columns == nil {
			header = cells
			continue
		}
		row := ParamRow{
			Category: cell(cells, columns, "category"),
			Name:     cell(cells, columns, "name"),
			Value:    cell(cells, columns, "value"),
			Source:   cell(cells, columns, "source"),
			Note:     cell(cells, columns, "note"),
		}
		if row.Name == "" && row.Value == "" {
			continue // 空行、分组标题行
		}
		rows = append(rows, row)
	}
	return rows
}

// splitRow 把“| a | b \| c |”拆成单元格（\| 是单元格里的竖线）。
func splitRow(line string) []string {
	line = strings.TrimPrefix(strings.TrimSuffix(line, "|"), "|")
	var (
		cells []string
		cur   strings.Builder
	)
	for i := 0; i < len(line); i++ {
		switch {
		case line[i] == '\\' && i+1 < len(line) && line[i+1] == '|':
			cur.WriteByte('|')
			i++
		case line[i] == '|':
			cells = append(cells, cleanCell(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(line[i])
		}
	}
	return append(cells, cleanCell(cur.String()))
}

// cleanCell 去掉单元格两边的空白、整格的加粗和反引号、<br> 换行。
func cleanCell(s string) string {
	s = strings.ReplaceAll(s, "<br>", " ")
	s = strings.ReplaceAll(s, "<br/>", " ")
	s = strings.TrimSpace(s)
	for _, mark := range []string{"**", "`"} {
		if len(s) > 2*len(mark) && strings.HasPrefix(s, mark) && strings.HasSuffix(s, mark) &&
			!strings.Contains(s[len(mark):len(s)-len(mark)], mark) {
			s = strings.TrimSpace(s[len(mark) : len(s)-len(mark)])
		}
	}
	if s == "-" || s == "—" || s == "–" {
		return ""
	}
	return s
}

func isSeparator(cells []string) bool {
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.Trim(c, ":- ")
		if c != "" {
			return false
		}
	}
	return true
}

// mapColumns 按表头找出各列的位置；缺“参数”“值”“出处”任何一列就不是参数表。
func mapColumns(header []string) map[string]int {
	found := map[string]int{}
	for i, h := range header {
		h = strings.ToLower(strings.TrimSpace(h))
		for key, names := range paramColumns {
			if _, done := found[key]; done {
				continue
			}
			for _, n := range names {
				if h == n {
					found[key] = i
				}
			}
		}
	}
	for _, need := range []string{"name", "value", "source"} {
		if _, ok := found[need]; !ok {
			return nil
		}
	}
	return found
}

func cell(cells []string, columns map[string]int, key string) string {
	i, ok := columns[key]
	if !ok || i >= len(cells) {
		return ""
	}
	return cells[i]
}

// normalizeOptions 是检查出处时需要知道的情况。
type normalizeOptions struct {
	ByAgent    bool            // Agent 写的（严格检查），否则是人改的
	Author     string          // 人改时的用户名
	Evidence   map[string]bool // 这次起草实际产生的来源编号（Agent 写的才有）
	StageNames map[int]string  // 前面已经定稿的阶段：序号 → 名称
	HasBase    bool            // 阶段合并到已有的参数表：Agent 可以写出处“现状”
}

// normalizeParams 逐行认出处，处理不合规的行，返回整理好的行和检查结果（行号从 1 起）。
func normalizeParams(rows []ParamRow, opt normalizeOptions) ([]ParamRow, []Check) {
	var checks []Check
	out := make([]ParamRow, 0, len(rows))
	for i, r := range rows {
		n := i + 1
		r.Category, r.Name = strings.TrimSpace(r.Category), strings.TrimSpace(r.Name)
		r.Value, r.Source, r.Note = strings.TrimSpace(r.Value), strings.TrimSpace(r.Source), strings.TrimSpace(r.Note)
		r.Evidence, r.Stage, r.SourceKind = nil, 0, ""
		if r.Name == "" {
			checks = append(checks, Check{Level: LevelWarn, Code: "missing_name", Row: n, Message: fmt.Sprintf("第 %d 行没有参数名", n)})
		}
		kind, evidence, stage := classifySource(r.Source, opt.StageNames)
		switch {
		case kind == SourcePending:
			r.SourceKind, r.Source = SourcePending, PendingText
			if r.Value != "" && opt.ByAgent {
				// 写着待确认却填了值：值挪到说明里当参考，留空等人填
				r.Note = joinNote(r.Note, "Agent 建议值："+r.Value)
				r.Value = ""
			}
		case kind == SourceEvidence:
			var missing []string
			for _, id := range evidence {
				if opt.ByAgent && !opt.Evidence[id] {
					missing = append(missing, id)
				}
			}
			if len(missing) > 0 {
				checks = append(checks, Check{Level: LevelWarn, Code: "unknown_evidence", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」引用的 %s 在这次起草的来源里不存在，已改成待确认", n, r.Name, strings.Join(missing, "、"))})
				r = toPending(r, "Agent 给的值（来源不存在）：")
				break
			}
			r.SourceKind, r.Evidence = SourceEvidence, evidence
		case kind == SourceRequirement:
			r.SourceKind = SourceRequirement
		case kind == SourceBase:
			if opt.ByAgent && !opt.HasBase {
				checks = append(checks, Check{Level: LevelWarn, Code: "unknown_base", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」的出处是现状，但这个阶段不是在已有的参数表上改的，已改成待确认", n, r.Name)})
				r = toPending(r, "Agent 给的值（没有现状可依）：")
				break
			}
			r.SourceKind, r.Source = SourceBase, BaseText
		case kind == SourceStage:
			if _, ok := opt.StageNames[stage]; !ok && opt.ByAgent {
				checks = append(checks, Check{Level: LevelWarn, Code: "unknown_stage", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」的出处是阶段 %d，但它不是前面已经定稿的阶段，已改成待确认", n, r.Name, stage)})
				r = toPending(r, "Agent 给的值（出处阶段不对）：")
				break
			}
			r.SourceKind, r.Stage = SourceStage, stage
		case opt.ByAgent:
			// Agent 没写出处、或者写成了“范本”“经验值”这类不认的出处：一律当作没有根据
			reason := "没有写出处"
			if r.Source != "" {
				reason = fmt.Sprintf("出处「%s」不是来源编号、需求、阶段或待确认", r.Source)
			}
			if r.Value != "" {
				checks = append(checks, Check{Level: LevelWarn, Code: "missing_source", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」%s，值已挪到说明里，改成待确认", n, r.Name, reason)})
			}
			r = toPending(r, "Agent 给的值（无出处）：")
		default:
			// 人填的：出处写什么都行，没写就记“人工填写”
			r.SourceKind = SourceManual
			if r.Source == "" {
				r.Source = "人工填写"
				if opt.Author != "" {
					r.Source = "人工填写（" + opt.Author + "）"
				}
			}
		}
		if r.SourceKind != SourcePending && r.Value == "" {
			checks = append(checks, Check{Level: LevelWarn, Code: "empty_value", Row: n,
				Message: fmt.Sprintf("第 %d 行「%s」有出处但没有值", n, r.Name)})
		}
		out = append(out, r)
	}
	if pending := countPending(out); pending > 0 {
		checks = append(checks, Check{Level: LevelInfo, Code: "pending", Message: fmt.Sprintf("还有 %d 个参数待确认", pending)})
	}
	return out, checks
}

// toPending 把一行改成待确认：原来的值（如果有）加上说明挪到“说明”里。
func toPending(r ParamRow, label string) ParamRow {
	if r.Value != "" {
		r.Note = joinNote(r.Note, label+r.Value)
	}
	r.Value, r.Source, r.SourceKind, r.Evidence, r.Stage = "", PendingText, SourcePending, nil, 0
	return r
}

func joinNote(note, extra string) string {
	if note == "" {
		return extra
	}
	return note + "；" + extra
}

// classifySource 认出处的写法，返回种类、来源编号、阶段序号。认不出返回空种类。
func classifySource(source string, stageNames map[int]string) (kind string, evidence []string, stage int) {
	s := strings.TrimSpace(source)
	if s == "" {
		return "", nil, 0
	}
	lower := strings.ToLower(s)
	if strings.Contains(s, "待确认") || strings.Contains(s, "未确认") || strings.Contains(lower, "tbd") || strings.Contains(s, "待定") {
		return SourcePending, nil, 0
	}
	if m := evidenceRef.FindAllStringSubmatch(s, -1); len(m) > 0 {
		seen := map[string]bool{}
		for _, x := range m {
			if !seen[x[1]] {
				seen[x[1]] = true
				evidence = append(evidence, x[1])
			}
		}
		return SourceEvidence, evidence, 0
	}
	if strings.Contains(s, "需求") || lower == "requirement" {
		return SourceRequirement, nil, 0
	}
	if strings.HasPrefix(s, BaseText) || lower == "base" || lower == "current" {
		return SourceBase, nil, 0
	}
	if m := stageRef.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		return SourceStage, nil, n
	}
	for seq, name := range stageNames { // 直接写阶段名，例如“详细设计”
		if name != "" && strings.Contains(s, name) {
			return SourceStage, nil, seq
		}
	}
	return "", nil, 0
}

func countPending(rows []ParamRow) int {
	n := 0
	for _, r := range rows {
		if r.SourceKind == SourcePending {
			n++
		}
	}
	return n
}

// RenderParams 把参数行排成 Markdown（标题 + 一张表），存成产物正文、发布进知识库都用它。
func RenderParams(title string, rows []ParamRow) string {
	var b strings.Builder
	if title != "" {
		fmt.Fprintf(&b, "# %s\n\n", title)
	}
	b.WriteString("| 分类 | 参数 | 值 | 出处 | 说明 |\n| --- | --- | --- | --- | --- |\n")
	for _, r := range rows {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", escapeCell(r.Category), escapeCell(r.Name), escapeCell(r.Value),
			escapeCell(r.Source), escapeCell(r.Note))
	}
	return b.String()
}

func escapeCell(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "<br>")
	return strings.ReplaceAll(s, "|", `\|`)
}

// ParamsCSV 把参数表导出成 CSV（带 UTF-8 BOM，Excel 直接打开不乱码）。
func ParamsCSV(rows []ParamRow) []byte {
	var buf bytes.Buffer
	buf.WriteString("\xEF\xBB\xBF") // UTF-8 BOM
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"分类", "参数", "值", "出处", "说明"})
	for _, r := range rows {
		_ = w.Write([]string{csvSafe(r.Category), csvSafe(r.Name), csvSafe(r.Value), csvSafe(r.Source), csvSafe(r.Note)})
	}
	w.Flush()
	return buf.Bytes()
}

// csvSafe 防止单元格被 Excel 当成公式执行（以 = + - @ 开头的前面加一个单引号）。
// 负数、CIDR 之类以 - 开头的正常值很少见，加了单引号 Excel 里也照样显示。
func csvSafe(s string) string {
	if s == "" {
		return s
	}
	if r, _ := utf8.DecodeRuneInString(s); strings.ContainsRune("=+-@\t\r", r) {
		return "'" + s
	}
	return s
}

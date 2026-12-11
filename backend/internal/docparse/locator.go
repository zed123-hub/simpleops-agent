package docparse

import (
	"fmt"
	"strconv"
	"strings"
)

// 位置标记：解析结果里单独一行的 HTML 注释，记下下面这块内容在原件里的位置。
//
//	<!-- @loc page=3 -->                         PDF 第 3 页
//	<!-- @loc slide=7 -->                        PPT 第 7 张幻灯片
//	<!-- @loc sheet="容量表" range="A2:E51" -->  Excel 工作表和单元格范围
//	<!-- @loc rows=2-51 -->                      CSV 第 2–51 行
//
// 选 HTML 注释是因为：Markdown 显示时看不见（页面渲染会去掉注释）；在线编辑时看得见、能保留；
// 恢复旧版本、重新建索引时从正文里就能重新读出位置，不用另存一份。
// 切块时每遇到一个标记就开始新的一段，并把位置记在片段上（rag/chunker.go）。

const markerPrefix = "<!-- @loc "

// Locator 是原件里的一个位置。全为空表示没有位置信息（例如 Markdown、代码，按行号定位）。
type Locator struct {
	Page  int    // PDF 页码，从 1 开始
	Slide int    // 幻灯片序号，从 1 开始
	Sheet string // Excel 工作表名
	Range string // Excel 单元格范围，例如 A2:E51
	Rows  string // CSV 行号范围，例如 2-51
}

// IsZero 判断有没有位置信息。
func (l Locator) IsZero() bool { return l == Locator{} }

// String 返回存进数据库的形式，例如 `page=3`、`sheet="容量表" range="A2:E51"`。
func (l Locator) String() string {
	var parts []string
	if l.Page > 0 {
		parts = append(parts, "page="+strconv.Itoa(l.Page))
	}
	if l.Slide > 0 {
		parts = append(parts, "slide="+strconv.Itoa(l.Slide))
	}
	if l.Sheet != "" {
		parts = append(parts, "sheet="+strconv.Quote(l.Sheet))
	}
	if l.Range != "" {
		parts = append(parts, "range="+strconv.Quote(l.Range))
	}
	if l.Rows != "" {
		parts = append(parts, "rows="+l.Rows)
	}
	return strings.Join(parts, " ")
}

// Marker 返回位置标记行（不含换行）。
func (l Locator) Marker() string {
	return markerPrefix + l.String() + " -->"
}

// Label 返回给人看的位置，例如“第 3 页”“第 7 张幻灯片”“容量表!A2:E51”“第 2–51 行”。
func (l Locator) Label() string {
	switch {
	case l.Page > 0:
		return fmt.Sprintf("第 %d 页", l.Page)
	case l.Slide > 0:
		return fmt.Sprintf("第 %d 张幻灯片", l.Slide)
	case l.Sheet != "" && l.Range != "":
		return l.Sheet + "!" + l.Range
	case l.Sheet != "":
		return "工作表 " + l.Sheet
	case l.Rows != "":
		return "第 " + strings.Replace(l.Rows, "-", "–", 1) + " 行"
	}
	return ""
}

// ParseMarker 判断一行是不是位置标记，是的话返回位置。
func ParseMarker(line string) (Locator, bool) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, markerPrefix) || !strings.HasSuffix(line, "-->") {
		return Locator{}, false
	}
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(line, markerPrefix), "-->"))
	loc, err := ParseLocator(body)
	if err != nil {
		return Locator{}, false
	}
	return loc, true
}

// ParseLocator 解析 String() 的结果。空字符串返回空位置。
func ParseLocator(s string) (Locator, error) {
	var loc Locator
	s = strings.TrimSpace(s)
	for s != "" {
		eq := strings.IndexByte(s, '=')
		if eq <= 0 {
			return Locator{}, fmt.Errorf("位置格式不对：%q", s)
		}
		key := s[:eq]
		s = s[eq+1:]
		var value string
		if strings.HasPrefix(s, `"`) {
			quoted, err := strconv.QuotedPrefix(s)
			if err != nil {
				return Locator{}, fmt.Errorf("位置格式不对：%v", err)
			}
			value, _ = strconv.Unquote(quoted)
			s = s[len(quoted):]
		} else {
			end := strings.IndexByte(s, ' ')
			if end < 0 {
				end = len(s)
			}
			value, s = s[:end], s[end:]
		}
		s = strings.TrimLeft(s, " ")
		switch key {
		case "page":
			loc.Page, _ = strconv.Atoi(value)
		case "slide":
			loc.Slide, _ = strconv.Atoi(value)
		case "sheet":
			loc.Sheet = value
		case "range":
			loc.Range = value
		case "rows":
			loc.Rows = value
		}
	}
	return loc, nil
}

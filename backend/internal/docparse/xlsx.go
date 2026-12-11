package docparse

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/xuri/excelize/v2"
)

// Excel（.xlsx）：用 excelize 逐行读（不把整张表一次读进内存），每个工作表一节，
// 第一行非空行当表头（只有一个格子有字的标题行写在表格上面，下一行才是表头），按“表头 + 一批行”切成多个 Markdown 表格，
// 每块前面的位置标记写工作表和单元格范围。
// 单元格取显示出来的值（套用数字格式；公式取上次计算的结果）。隐藏的工作表也导入，标题上注明。

func openWorkbook(data []byte, limits Limits) (*excelize.File, error) {
	f, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{
		UnzipSizeLimit:    limits.MaxUnzipBytes,
		UnzipXMLSizeLimit: 16 << 20, // 超过 16MB 的工作表先解压到临时文件，不全放内存
	})
	if err != nil {
		if errors.Is(err, excelize.ErrWorkbookPassword) || strings.Contains(err.Error(), "password") {
			return nil, ErrEncrypted
		}
		if strings.Contains(err.Error(), "size") {
			return nil, errors.New("文件解压后太大（可能是压缩炸弹），已拒绝")
		}
		return nil, errors.New("Excel 文件已损坏，无法打开")
	}
	return f, nil
}

func parseXlsx(data []byte, limits Limits, imgs *imageCollector) (*Result, error) {
	f, err := openWorkbook(data, limits.withDefaults())
	if err != nil {
		return nil, err
	}
	defer f.Close()

	res := &Result{Format: FormatMarkdown}
	var out strings.Builder
	truncatedCols := false
	for _, sheet := range f.GetSheetList() {
		title := "工作表：" + sheet
		if visible, err := f.GetSheetVisible(sheet); err == nil && !visible {
			title += "（隐藏）"
		}
		tb := newTableWriter(sheet, sheet)
		rows, err := f.Rows(sheet)
		if err != nil {
			continue // 图表工作表等没有单元格的表
		}
		rowNo, kept := 0, 0
		for rows.Next() {
			rowNo++
			if kept >= limits.MaxSheetRows {
				res.Warnings = append(res.Warnings, fmt.Sprintf("工作表“%s”行数太多，只导入了前 %d 行", sheet, limits.MaxSheetRows))
				break
			}
			cells, err := rows.Columns()
			if err != nil {
				break
			}
			if len(trimTrailingEmpty(cells)) > 0 {
				kept++
			}
			tb.addRow(rowNo, cells)
		}
		rows.Close()
		body := tb.finish()
		pictures := xlsxPictures(f, sheet, imgs, res)
		if strings.TrimSpace(body) == "" && pictures == "" {
			continue
		}
		truncatedCols = truncatedCols || tb.truncatedCols
		out.WriteString("## " + title + "\n\n")
		out.WriteString(body)
		out.WriteString("\n")
		out.WriteString(pictures)
	}
	if truncatedCols {
		res.Warnings = append(res.Warnings, fmt.Sprintf("有的工作表列数太多，只导入了前 %d 列", maxTableColumns))
	}
	res.Content = out.String()
	return res, nil
}

// xlsxPictures 读工作表里的图片（只在配置了图片理解模型时读）：每张图一段，前面是单元格位置标记，
// 放在工作表的表格后面。
func xlsxPictures(f *excelize.File, sheet string, imgs *imageCollector, res *Result) string {
	if imgs == nil || !imgs.opts.Enabled {
		return ""
	}
	cells, err := f.GetPictureCells(sheet)
	if err != nil || len(cells) == 0 {
		return ""
	}
	sortCells(cells)
	var out strings.Builder
	for _, cell := range cells {
		pics, err := f.GetPictures(sheet, cell)
		if err != nil {
			continue
		}
		for _, pic := range pics {
			res.Images++
			label := ""
			if pic.Format != nil {
				label = imageLabel(pic.Format.AltText, pic.Format.Name)
			}
			data := pic.File
			text, _ := imgs.add(label, "工作表 "+sheet+" "+cell, func() ([]byte, error) { return data, nil })
			out.WriteString(Locator{Sheet: sheet, Range: cell}.Marker() + "\n")
			out.WriteString("单元格 " + cell + " 的图片：" + text + "\n\n")
		}
	}
	return out.String()
}

// sortCells 按行、再按列给单元格名排序（A2 在 B1 后面）。
func sortCells(cells []string) {
	sort.SliceStable(cells, func(i, j int) bool {
		ci, ri, _ := excelize.CellNameToCoordinates(cells[i])
		cj, rj, _ := excelize.CellNameToCoordinates(cells[j])
		if ri != rj {
			return ri < rj
		}
		return ci < cj
	})
}

// ---- 预览：把一个工作表的一部分读成 JSON，网页画成表格 ----

// SheetView 是预览用的一屏工作表。
type SheetView struct {
	Sheets    []SheetInfo  `json:"sheets"`     // 全部工作表
	Sheet     string       `json:"sheet"`      // 当前工作表
	FirstRow  int          `json:"first_row"`  // 这一屏从第几行开始（从 1 开始）
	Rows      []SheetRow   `json:"rows"`       // 行（没有内容的行也占位，保持行号连续）
	Columns   int          `json:"columns"`    // 列数
	ColWidths []float64    `json:"col_widths"` // 每列宽度（Excel 的字符宽度）
	Merges    []SheetMerge `json:"merges"`     // 这一屏里的合并单元格
	MoreRows  bool         `json:"more_rows"`  // 下面还有没有行
}

// SheetInfo 是一个工作表的名字和大小。
type SheetInfo struct {
	Name   string `json:"name"`
	Hidden bool   `json:"hidden"`
}

// SheetRow 是一行。
type SheetRow struct {
	Row   int         `json:"row"`
	Cells []SheetCell `json:"cells"`
}

// SheetCell 是一个单元格：显示的值和少量样式（粗体、底色、字色、对齐）。
type SheetCell struct {
	Value string `json:"v,omitempty"`
	Bold  bool   `json:"b,omitempty"`
	Fill  string `json:"bg,omitempty"`    // 底色，#RRGGBB
	Color string `json:"c,omitempty"`     // 字色，#RRGGBB
	Align string `json:"align,omitempty"` // left / center / right
}

// SheetMerge 是一个合并单元格范围（行列都从 1 开始）。
type SheetMerge struct {
	FromRow int `json:"r1"`
	FromCol int `json:"c1"`
	ToRow   int `json:"r2"`
	ToCol   int `json:"c2"`
}

const (
	maxViewRows    = 1000
	maxViewColumns = 100
)

// ReadSheetView 读一个工作表从 firstRow 开始的 limit 行（预览用）。sheet 为空时读第一个工作表。
func ReadSheetView(data []byte, sheet string, firstRow, limit int) (*SheetView, error) {
	f, err := openWorkbook(data, DefaultLimits)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if firstRow < 1 {
		firstRow = 1
	}
	if limit <= 0 || limit > maxViewRows {
		limit = maxViewRows
	}
	view := &SheetView{FirstRow: firstRow, Rows: []SheetRow{}, Merges: []SheetMerge{}}
	for _, name := range f.GetSheetList() {
		visible, _ := f.GetSheetVisible(name)
		view.Sheets = append(view.Sheets, SheetInfo{Name: name, Hidden: !visible})
	}
	if sheet == "" && len(view.Sheets) > 0 {
		sheet = view.Sheets[0].Name
	}
	if idx, err := f.GetSheetIndex(sheet); err != nil || idx < 0 {
		return nil, fmt.Errorf("没有工作表“%s”", sheet)
	}
	view.Sheet = sheet

	rows, err := f.Rows(sheet)
	if err != nil {
		return view, nil
	}
	defer rows.Close()
	styleCache := map[int]SheetCell{}
	rowNo := 0
	for rows.Next() {
		rowNo++
		if rowNo < firstRow {
			continue
		}
		if rowNo >= firstRow+limit {
			view.MoreRows = true
			break
		}
		values, err := rows.Columns()
		if err != nil {
			break
		}
		if len(values) > maxViewColumns {
			values = values[:maxViewColumns]
		}
		row := SheetRow{Row: rowNo, Cells: make([]SheetCell, len(values))}
		for i, v := range values {
			cell := SheetCell{Value: v}
			name, _ := excelize.CoordinatesToCellName(i+1, rowNo)
			if styleID, err := f.GetCellStyle(sheet, name); err == nil && styleID > 0 {
				st, ok := styleCache[styleID]
				if !ok {
					st = cellStyle(f, styleID)
					styleCache[styleID] = st
				}
				cell.Bold, cell.Fill, cell.Color, cell.Align = st.Bold, st.Fill, st.Color, st.Align
			}
			row.Cells[i] = cell
		}
		view.Columns = max(view.Columns, len(trimTrailingEmpty(values)))
		view.Rows = append(view.Rows, row)
	}
	lastRow := firstRow + len(view.Rows) - 1
	if merges, err := f.GetMergeCells(sheet); err == nil {
		for _, m := range merges {
			c1, r1, err1 := excelize.CellNameToCoordinates(m.GetStartAxis())
			c2, r2, err2 := excelize.CellNameToCoordinates(m.GetEndAxis())
			if err1 != nil || err2 != nil || r2 < firstRow || r1 > lastRow {
				continue
			}
			view.Merges = append(view.Merges, SheetMerge{FromRow: r1, FromCol: c1, ToRow: r2, ToCol: c2})
			view.Columns = max(view.Columns, min(c2, maxViewColumns))
		}
	}
	for c := 1; c <= view.Columns; c++ {
		width, err := f.GetColWidth(sheet, ColumnName(c))
		if err != nil {
			width = 9
		}
		view.ColWidths = append(view.ColWidths, width)
	}
	return view, nil
}

// cellStyle 取样式里预览用得到的部分。
func cellStyle(f *excelize.File, styleID int) SheetCell {
	st, err := f.GetStyle(styleID)
	if err != nil || st == nil {
		return SheetCell{}
	}
	var out SheetCell
	if st.Font != nil {
		out.Bold = st.Font.Bold
		out.Color = hexColor(st.Font.Color)
	}
	if st.Fill.Type == "pattern" && st.Fill.Pattern == 1 && len(st.Fill.Color) > 0 {
		out.Fill = hexColor(st.Fill.Color[0])
	}
	if st.Alignment != nil {
		switch st.Alignment.Horizontal {
		case "center", "centerContinuous":
			out.Align = "center"
		case "right":
			out.Align = "right"
		}
	}
	return out
}

// hexColor 把 excelize 的颜色（RRGGBB 或 AARRGGBB）转成 #RRGGBB；主题色等取不到具体值的返回空。
func hexColor(c string) string {
	c = strings.TrimPrefix(strings.TrimSpace(c), "#")
	if len(c) == 8 {
		c = c[2:]
	}
	if len(c) != 6 {
		return ""
	}
	for _, ch := range c {
		if !strings.ContainsRune("0123456789abcdefABCDEF", ch) {
			return ""
		}
	}
	return "#" + strings.ToUpper(c)
}

package docparse

import (
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// Word（.docx）：读 word/document.xml，按顺序转成 Markdown。
//   - 标题：段落样式是“标题 1～9 / Heading 1～9 / Title”，或样式里设了大纲级别；
//   - 列表：带编号属性的段落，按 numbering.xml 区分“• 项目符号”和“1. 编号”；
//   - 表格：转成 Markdown 表格（第一行当表头；合并单元格补空格；表格里套表格时把文字摊平）；
//   - 图片：原位置留“[图片：说明]”；配置了图片理解模型时编号“图 N”，识别出的文字放在这一段后面（images.go）；
//   - 修订里被删掉的文字（w:delText）和域代码（w:instrText）不要。
// 页眉页脚、批注、脚注暂不导入。

// docxBlock 是正文里的一块：段落或表格。
type docxBlock struct {
	paragraph *docxParagraph
	table     [][]string
}

type docxParagraph struct {
	style  string
	numID  string
	level  int
	text   strings.Builder
	extras []string // 段落里的文本框等单独的文字，放在段落后面
}

func parseDocx(data []byte, limits Limits, imgs *imageCollector) (*Result, error) {
	pkg, err := openPackage(data, limits)
	if err != nil {
		return nil, err
	}
	styles, styleNums := docxStyles(pkg)
	numbering := docxNumbering(pkg)
	images := 0
	blocks, err := docxBody(pkg, &images, imgs)
	if err != nil {
		return nil, err
	}

	// 文档里用了“标题（Title）”样式时，它占 # 一级，“标题 1”降为 ##。
	hasTitle := false
	for _, b := range blocks {
		if b.paragraph != nil && strings.TrimSpace(b.paragraph.text.String()) != "" && isTitleStyle(styles, b.paragraph.style) {
			hasTitle = true
			break
		}
	}

	var out strings.Builder
	counters := map[string]int{} // 编号列表的计数：numId/级别 → 当前序号
	lastList := ""
	endList := func() { // 列表结束后空一行，后面的标题、表格、段落才不会粘在列表上
		if lastList != "" {
			out.WriteString("\n")
			lastList = ""
		}
	}
	for _, b := range blocks {
		if b.table != nil {
			endList()
			if len(b.table) > 0 {
				width := 0
				for _, row := range b.table {
					width = max(width, len(row))
				}
				writeMarkdownTable(&out, b.table[0], b.table[1:], width)
				out.WriteString("\n")
			}
			continue
		}
		p := b.paragraph
		if p.numID == "" {
			// 列表样式（例如“列表编号”）把编号写在样式里，段落本身不带编号属性
			if n, ok := styleNums[p.style]; ok {
				p.numID, p.level = n.numID, n.level
			}
		}
		text := strings.TrimSpace(p.text.String())
		if text != "" {
			level, isHeading := styles[p.style]
			switch {
			case isHeading && level == 0: // Title
				endList()
				out.WriteString("# " + collapseSpaces(text) + "\n\n")
			case isHeading:
				endList()
				if hasTitle {
					level++
				}
				out.WriteString(strings.Repeat("#", min(level, 6)) + " " + collapseSpaces(text) + "\n\n")
			case p.numID != "" && p.numID != "0":
				key := p.numID + "/" + strconv.Itoa(p.level)
				if lastList == "" {
					// 新的一串列表，序号从头开始（同一个 numId 中间隔了正文也算新的一串，Word 一般也这样显示）
					for k := range counters {
						if strings.HasPrefix(k, p.numID+"/") {
							delete(counters, k)
						}
					}
				}
				indent := strings.Repeat("  ", p.level)
				if numbering[key] == "bullet" {
					out.WriteString(indent + "- " + text + "\n")
				} else {
					counters[key]++
					out.WriteString(fmt.Sprintf("%s%d. %s\n", indent, counters[key], text))
				}
				lastList = p.numID
			default:
				endList()
				out.WriteString(text + "\n\n")
			}
		}
		for _, extra := range p.extras {
			if extra = strings.TrimSpace(extra); extra != "" {
				out.WriteString(extra + "\n\n")
			}
		}
	}
	return &Result{Format: FormatMarkdown, Content: out.String(), Images: images}, nil
}

// docxBody 按顺序读出正文里的段落和表格。
func docxBody(pkg *ooxmlPackage, images *int, imgs *imageCollector) ([]docxBlock, error) {
	dec, done, err := pkg.decoder("word/document.xml")
	if err != nil {
		return nil, err
	}
	defer done()
	rels := pkg.rels("word/document.xml")
	// drawing 是正在读的 w:drawing 里的图片：wp:docPr（说明文字）在前，a:blip（指向图片文件）在后。
	var drawing *imageSlot

	type cellCtx struct {
		rows [][]string
		row  []string
		cell []string
	}
	var (
		blocks []docxBlock
		paras  []*docxParagraph // 打开着的段落（文本框里的段落会嵌套在外层段落里）
		tables []*cellCtx       // 打开着的表格（表格可以嵌套）
		inPPr  bool
	)
	current := func() *docxParagraph {
		if len(paras) == 0 {
			return nil
		}
		return paras[len(paras)-1]
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				tables = append(tables, &cellCtx{})
			case "tr":
				if n := len(tables); n > 0 {
					tables[n-1].row = nil
				}
			case "tc":
				if n := len(tables); n > 0 {
					tables[n-1].cell = nil
				}
			case "gridSpan": // 横向合并的单元格：补上空格，保持列对齐
				if n := len(tables); n > 0 {
					if span, _ := strconv.Atoi(attr(t, "val")); span > 1 {
						tables[n-1].row = append(tables[n-1].row, make([]string, span-1)...)
					}
				}
			case "p":
				paras = append(paras, &docxParagraph{})
			case "pPr":
				inPPr = true
			case "pStyle":
				if p := current(); p != nil && inPPr {
					p.style = attr(t, "val")
				}
			case "numId":
				if p := current(); p != nil && inPPr {
					p.numID = attr(t, "val")
				}
			case "ilvl":
				if p := current(); p != nil && inPPr {
					p.level, _ = strconv.Atoi(attr(t, "val"))
				}
			case "t":
				text := readText(dec)
				if p := current(); p != nil {
					p.text.WriteString(text)
				}
			case "tab":
				if p := current(); p != nil && !inPPr {
					p.text.WriteString("\t")
				}
			case "br", "cr":
				if p := current(); p != nil {
					p.text.WriteString("\n")
				}
			case "docPr": // 图片（w:drawing 里的 wp:docPr 带说明文字）
				*images++
				text, slot := imgs.add(imageLabel(attr(t, "descr"), attr(t, "title")), "", nil)
				drawing = slot
				if p := current(); p != nil {
					p.text.WriteString(text)
				}
			case "blip": // 图片文件的引用（r:embed）；图表、SmartArt 没有它，只留占位
				if drawing != nil && drawing.load == nil {
					drawing.load = pkg.loader(rels, relAttr(t, "embed"))
				}
			case "imagedata": // 旧式 VML 图片
				*images++
				text, _ := imgs.add(attr(t, "title"), "", pkg.loader(rels, relAttr(t, "id")))
				if p := current(); p != nil {
					p.text.WriteString(text)
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "drawing":
				drawing = nil
			case "pPr":
				inPPr = false
			case "p":
				p := current()
				if p == nil {
					continue
				}
				paras = paras[:len(paras)-1]
				if outer := current(); outer != nil {
					// 文本框里的段落：放到外层段落后面
					outer.extras = append(outer.extras, p.text.String())
					outer.extras = append(outer.extras, p.extras...)
					continue
				}
				if n := len(tables); n > 0 {
					tc := tables[n-1]
					text := collapseSpaces(p.text.String())
					if text != "" {
						tc.cell = append(tc.cell, text)
					}
					for _, e := range p.extras {
						if e = collapseSpaces(e); e != "" {
							tc.cell = append(tc.cell, e)
						}
					}
					continue
				}
				blocks = append(blocks, docxBlock{paragraph: p})
			case "tc":
				if n := len(tables); n > 0 {
					tc := tables[n-1]
					tc.row = append(tc.row, strings.Join(tc.cell, "\n"))
					tc.cell = nil
				}
			case "tr":
				if n := len(tables); n > 0 {
					tc := tables[n-1]
					tc.rows = append(tc.rows, tc.row)
					tc.row = nil
				}
			case "tbl":
				n := len(tables)
				if n == 0 {
					continue
				}
				tc := tables[n-1]
				tables = tables[:n-1]
				if n > 1 {
					// 表格里套的表格：把文字摊平放进外层单元格
					outer := tables[n-2]
					for _, row := range tc.rows {
						outer.cell = append(outer.cell, strings.Join(row, " / "))
					}
					continue
				}
				blocks = append(blocks, docxBlock{table: tc.rows})
			}
		}
	}
	return blocks, nil
}

// imageLabel 取图片的说明文字：先用替代文字（descr），没有时用标题。
func imageLabel(descr, title string) string {
	label := strings.TrimSpace(descr)
	if label == "" {
		label = strings.TrimSpace(title)
	}
	return collapseSpaces(label)
}

// styleNum 是列表样式里写的编号。
type styleNum struct {
	numID string
	level int
}

// docxStyles 读 styles.xml，返回：样式 ID → 标题级别（Title 为 0，“标题 1”为 1……），
// 以及样式 ID → 样式里自带的列表编号。
// 中文版 Word 的样式 ID 常常是数字（例如 "1"），但样式名内部仍是英文 "heading 1"；
// 也有的样式没叫 heading，只在段落属性里设了大纲级别（outlineLvl），一样当标题。
func docxStyles(pkg *ooxmlPackage) (map[string]int, map[string]styleNum) {
	out := map[string]int{}
	nums := map[string]styleNum{}
	defer func() {
		// 文档里常见的默认样式 ID 也认一下（styles.xml 缺失或不规范时）
		for i := 1; i <= 9; i++ {
			if _, ok := out["Heading"+strconv.Itoa(i)]; !ok {
				out["Heading"+strconv.Itoa(i)] = i
			}
		}
		if _, ok := out["Title"]; !ok {
			out["Title"] = 0
		}
	}()
	if !pkg.has("word/styles.xml") {
		return out, nums
	}
	dec, done, err := pkg.decoder("word/styles.xml")
	if err != nil {
		return out, nums
	}
	defer done()
	var id string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "style":
			id = attr(se, "styleId")
		case "name":
			if level, ok := headingLevelFromName(attr(se, "val")); ok && id != "" {
				out[id] = level
			}
		case "outlineLvl":
			if lvl, err := strconv.Atoi(attr(se, "val")); err == nil && lvl < 9 && id != "" {
				if _, set := out[id]; !set {
					out[id] = lvl + 1
				}
			}
		case "numId":
			if id != "" {
				n := nums[id]
				n.numID = attr(se, "val")
				nums[id] = n
			}
		case "ilvl":
			if id != "" {
				n := nums[id]
				n.level, _ = strconv.Atoi(attr(se, "val"))
				nums[id] = n
			}
		}
	}
	for id, n := range nums {
		if n.numID == "" || n.numID == "0" {
			delete(nums, id)
		}
	}
	return out, nums
}

func headingLevelFromName(name string) (int, bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "title" || lower == "标题" {
		return 0, true
	}
	for _, prefix := range []string{"heading ", "标题 "} {
		if strings.HasPrefix(lower, prefix) {
			if n, err := strconv.Atoi(strings.TrimSpace(lower[len(prefix):])); err == nil && n >= 1 && n <= 9 {
				return n, true
			}
		}
	}
	return 0, false
}

func isTitleStyle(styles map[string]int, style string) bool {
	level, ok := styles[style]
	return ok && level == 0
}

// docxNumbering 读 numbering.xml：“numId/级别” → 格式（bullet、decimal……）。
func docxNumbering(pkg *ooxmlPackage) map[string]string {
	out := map[string]string{}
	if !pkg.has("word/numbering.xml") {
		return out
	}
	dec, done, err := pkg.decoder("word/numbering.xml")
	if err != nil {
		return out
	}
	defer done()
	abstract := map[string]map[int]string{} // abstractNumId → 级别 → 格式
	numToAbstract := map[string]string{}
	var (
		absID, numID string
		level        int
		inNum        bool
	)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch se := tok.(type) {
		case xml.StartElement:
			switch se.Name.Local {
			case "abstractNum":
				absID, inNum = attr(se, "abstractNumId"), false
				abstract[absID] = map[int]string{}
			case "num":
				numID, inNum = attr(se, "numId"), true
			case "abstractNumId":
				if inNum {
					numToAbstract[numID] = attr(se, "val")
				}
			case "lvl":
				level, _ = strconv.Atoi(attr(se, "ilvl"))
			case "numFmt":
				if !inNum && abstract[absID] != nil {
					abstract[absID][level] = attr(se, "val")
				}
			}
		case xml.EndElement:
			if se.Name.Local == "num" {
				inNum = false
			}
		}
	}
	for num, abs := range numToAbstract {
		for lvl, format := range abstract[abs] {
			out[num+"/"+strconv.Itoa(lvl)] = format
		}
	}
	return out
}

package docparse

import (
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// PowerPoint（.pptx）：按 presentation.xml 里的顺序读每张幻灯片，每张一节：
//
//	<!-- @loc slide=3 -->
//	## 第 3 张：标题
//	正文（按段落，缩进级别转成列表）
//	表格转成 Markdown 表格
//	> 备注：演讲者备注
//
// 图片在原位置留“[图片：说明]”（配置了图片理解模型时编号“图 N”并放上识别出的文字，见 images.go）。
// 隐藏的幻灯片也导入，标题上注明。

func parsePptx(data []byte, limits Limits, imgs *imageCollector) (*Result, error) {
	pkg, err := openPackage(data, limits)
	if err != nil {
		return nil, err
	}
	slides, err := pptxSlideOrder(pkg)
	if err != nil {
		return nil, err
	}
	res := &Result{Format: FormatMarkdown}
	var out strings.Builder
	for i, part := range slides {
		slide, err := pptxReadSlide(pkg, part, false, imgs, fmt.Sprintf("第 %d 张幻灯片", i+1))
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("第 %d 张幻灯片读取失败，已跳过", i+1))
			continue
		}
		res.Images += slide.images
		heading := fmt.Sprintf("第 %d 张", i+1)
		if slide.title != "" {
			heading += "：" + slide.title
		}
		if slide.hidden {
			heading += "（隐藏）"
		}
		out.WriteString(Locator{Slide: i + 1}.Marker() + "\n")
		out.WriteString("## " + heading + "\n\n")
		if body := strings.TrimSpace(slide.body.String()); body != "" {
			out.WriteString(body + "\n\n")
		}
		if notes := pptxNotes(pkg, part); notes != "" {
			out.WriteString("> 备注：" + strings.ReplaceAll(notes, "\n", "\n> ") + "\n\n")
		}
	}
	res.Content = out.String()
	return res, nil
}

// pptxSlideOrder 返回幻灯片部件的路径，按放映顺序。
func pptxSlideOrder(pkg *ooxmlPackage) ([]string, error) {
	rels := pkg.rels("ppt/presentation.xml")
	dec, done, err := pkg.decoder("ppt/presentation.xml")
	if err != nil {
		return nil, err
	}
	defer done()
	var slides []string
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "sldId" {
			if rel, ok := rels[relAttr(se, "id")]; ok && pkg.has(rel.Target) {
				slides = append(slides, rel.Target)
			}
		}
	}
	return slides, nil
}

type pptxSlide struct {
	title  string
	hidden bool
	images int
	body   strings.Builder
}

// pptxReadSlide 读一张幻灯片（或备注页，notes 为 true 时只要正文占位符里的文字）。
// where 是图片的位置说明（“第 3 张幻灯片”）。
func pptxReadSlide(pkg *ooxmlPackage, part string, notes bool, imgs *imageCollector, where string) (*pptxSlide, error) {
	dec, done, err := pkg.decoder(part)
	if err != nil {
		return nil, err
	}
	defer done()
	rels := pkg.rels(part)
	slide := &pptxSlide{}
	var (
		phType    string // 当前形状的占位符类型（title / ctrTitle / body / sldNum……）
		inShape   bool   // 在 p:sp 里
		paragraph strings.Builder
		level     int
		shapeText []string // 当前形状的段落
		table     [][]string
		row       []string
		cell      []string
		inTable   bool
	)
	flushShape := func() {
		text := shapeText
		shapeText = nil
		if notes && phType != "body" {
			return
		}
		if !notes && (phType == "title" || phType == "ctrTitle") && slide.title == "" {
			slide.title = collapseSpaces(strings.Join(text, " "))
			return
		}
		if phType == "sldNum" || phType == "dt" || phType == "ftr" {
			return // 页码、日期、页脚
		}
		for _, line := range text {
			slide.body.WriteString(line + "\n")
		}
		if len(text) > 0 {
			slide.body.WriteString("\n")
		}
	}
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "sld":
				slide.hidden = attr(t, "show") == "0"
			case "sp":
				inShape, phType, shapeText = true, "", nil
			case "ph":
				if inShape {
					phType = attr(t, "type")
					if phType == "" {
						phType = "body" // 没写类型的占位符默认是正文
					}
				}
			case "tbl":
				inTable, table = true, nil
			case "tr":
				row = nil
			case "tc":
				cell = nil
			case "p":
				paragraph.Reset()
				level = 0
			case "pPr":
				level, _ = strconv.Atoi(attr(t, "lvl"))
			case "t":
				paragraph.WriteString(readText(dec))
			case "br":
				paragraph.WriteString(" ")
			case "pic":
				slide.images++
				label, embed := pptxPicture(dec)
				line, _ := imgs.add(label, where, pkg.loader(rels, embed))
				if inShape {
					shapeText = append(shapeText, line)
				} else {
					slide.body.WriteString(line + "\n\n")
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "p":
				text := strings.TrimSpace(paragraph.String())
				if text == "" {
					continue
				}
				if inTable {
					cell = append(cell, text)
				} else if inShape {
					if level > 0 || (phType == "body" && !notes) {
						text = strings.Repeat("  ", level) + "- " + text
					}
					shapeText = append(shapeText, text)
				}
			case "tc":
				row = append(row, strings.Join(cell, " "))
			case "tr":
				table = append(table, row)
			case "tbl":
				inTable = false
				if len(table) > 0 {
					width := 0
					for _, r := range table {
						width = max(width, len(r))
					}
					var b strings.Builder
					writeMarkdownTable(&b, table[0], table[1:], width)
					slide.body.WriteString(b.String() + "\n")
				}
			case "sp":
				flushShape()
				inShape = false
			}
		}
	}
	return slide, nil
}

// pptxNotes 读幻灯片的演讲者备注。
func pptxNotes(pkg *ooxmlPackage, slidePart string) string {
	for _, rel := range pkg.rels(slidePart) {
		if strings.HasSuffix(rel.Type, "/notesSlide") && pkg.has(rel.Target) {
			notes, err := pptxReadSlide(pkg, rel.Target, true, nil, "")
			if err != nil {
				return ""
			}
			lines := strings.Split(strings.TrimSpace(notes.body.String()), "\n")
			var kept []string
			for _, l := range lines {
				if l = strings.TrimSpace(l); l != "" {
					kept = append(kept, l)
				}
			}
			return strings.Join(kept, "\n")
		}
	}
	return ""
}

// pptxPicture 读一个 p:pic，返回说明文字（p:nvPicPr/p:cNvPr 的 descr / title）和图片文件的关系 ID（a:blip 的 r:embed），
// 读到图片结束为止。
func pptxPicture(dec *xml.Decoder) (label, embed string) {
	found := false
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			switch {
			case !found && t.Name.Local == "cNvPr":
				label, found = imageLabel(attr(t, "descr"), attr(t, "title")), true
			case embed == "" && t.Name.Local == "blip":
				embed = relAttr(t, "embed")
			}
		case xml.EndElement:
			depth--
		}
	}
	return label, embed
}

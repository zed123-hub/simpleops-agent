package docparse

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/carlos7ags/folio/reader"
)

// PDF：取文字层；页里的图片（包括扫描件整页的图）在配置了图片理解模型时编号“图 N”，
// 识别出的文字放在这一页的文字后面（pdf_images.go、images.go）。没配置时扫描件没法导入。
//
// PDF 里没有“段落”“标题”的概念，只有一个个画在某个坐标上的字。这里按坐标重新拼成行：
//  1. 同一高度（相差不到半个字高）的字算一行，行内按横坐标排，字距大的地方补空格；
//  2. 行距明显变大的地方空一行（分段）；
//  3. 字号明显比正文大的短行当标题（最大的字号是 #，依次 ## ###）；带结构标签的 PDF 直接用 H1～H6；
//  4. 每页都出现的同一行（页眉、页脚）和单独的页码行去掉。
// 每页前面加位置标记 <!-- @loc page=N -->，引用时能跳到那一页。
//
// 用的是纯 Go 的 folio（github.com/carlos7ags/folio，Apache-2.0）。
// 试过 PDFium 的 WebAssembly 版本，文字最准，但解析时要占近 300MB 内存，内存不大的机器上放不下。

type pdfLine struct {
	text   string
	y      float64 // 基线高度（PDF 坐标，越大越靠上）
	height float64 // 字高（≈ 字号）
	tag    string  // 结构标签（H1……），没有时为空
}

func parsePDF(data []byte, limits Limits, imgs *imageCollector) (*Result, error) {
	doc, err := reader.ParseWithOptions(data, reader.ReadOptions{
		MemoryLimits: reader.MemoryLimits{MaxStreamSize: 64 << 20},
	})
	if err != nil {
		if errors.Is(err, reader.ErrInvalidPassword) || errors.Is(err, reader.ErrUnsupportedEncryption) {
			return nil, ErrEncrypted
		}
		return nil, errors.New("PDF 文件已损坏，无法打开")
	}
	res := &Result{Format: FormatMarkdown}
	pageCount := doc.PageCount()
	if pageCount > limits.MaxPDFPages {
		res.Warnings = append(res.Warnings, fmt.Sprintf("页数太多，只导入了前 %d 页", limits.MaxPDFPages))
		pageCount = limits.MaxPDFPages
	}

	pages := make([][]pdfLine, pageCount)
	pageImages := make([]string, pageCount) // 每页图片的标记（配置了图片理解模型时）
	textPages, imagePages := 0, 0
	withImages := imgs != nil && imgs.opts.Enabled
	for i := 0; i < pageCount; i++ {
		page, err := doc.Page(i)
		if err != nil {
			continue
		}
		images, _ := page.ImageRefs()
		res.Images += len(images)
		if withImages {
			pageImages[i] = pdfImageMarkers(doc, i, images, imgs)
			if pageImages[i] != "" {
				imagePages++
			}
		}
		spans, err := page.TextSpans()
		if err != nil {
			continue
		}
		pages[i] = pdfLines(spans)
		if len(pages[i]) > 0 {
			textPages++
		}
	}
	if textPages == 0 && imagePages == 0 {
		return nil, ErrNoTextLayer
	}
	if !withImages {
		if empty := pageCount - textPages; empty > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("有 %d 页没有文字层（可能是扫描页或整页图片），配置图片理解模型后才能识别这些页", empty))
		}
	}

	repeated := pdfRepeatedLines(pages)
	levels := pdfHeadingLevels(pages)
	var out strings.Builder
	for i, lines := range pages {
		if len(lines) == 0 && pageImages[i] == "" {
			continue
		}
		out.WriteString(Locator{Page: i + 1}.Marker() + "\n")
		var prev *pdfLine
		for j := range lines {
			line := &lines[j]
			if repeated[line.text] || pageNumberLine.MatchString(line.text) {
				continue
			}
			if level := pdfHeadingLevel(line, levels); level > 0 {
				if prev != nil {
					out.WriteString("\n")
				}
				out.WriteString(strings.Repeat("#", level) + " " + line.text + "\n\n")
				prev = nil
				continue
			}
			// 和上一行的距离超过 1.6 倍行高时分段
			if prev != nil && prev.y-line.y > math.Max(prev.height, line.height)*1.6 {
				out.WriteString("\n")
			}
			out.WriteString(line.text + "\n")
			prev = line
		}
		out.WriteString("\n")
		out.WriteString(pageImages[i])
	}
	res.Content = out.String()
	return res, nil
}

// pdfImageMarkers 登记一页上画的图片（同名的只算一次），返回放在这一页文字后面的标记（每张图一段）。
func pdfImageMarkers(doc *reader.PdfReader, index int, images []reader.ImageRef, imgs *imageCollector) string {
	page := &pdfPageImages{doc: doc, index: index}
	seen := map[string]bool{}
	var out strings.Builder
	where := fmt.Sprintf("第 %d 页", index+1)
	for _, ref := range images {
		if ref.Inline || seen[ref.Name] {
			continue // 内嵌在内容流里的小图（一般是图标）不读
		}
		seen[ref.Name] = true
		text, _ := imgs.add("", where, page.loader(ref.Name))
		out.WriteString(text + "\n\n")
	}
	return out.String()
}

// pdfLines 把一页上的字按坐标拼成行（从上到下）。
func pdfLines(spans []reader.TextSpan) []pdfLine {
	var visible []reader.TextSpan
	for _, s := range spans {
		// 只有空格的片段也留着：有的 PDF 把中英文之间的空格单独画出来
		if s.Visible && s.Text != "" {
			visible = append(visible, s)
		}
	}
	if !hasText(visible) {
		return nil
	}
	// 先按高度从上到下排，再把高度相近的归成一行。
	sort.SliceStable(visible, func(i, j int) bool { return visible[i].Y > visible[j].Y })
	type group struct {
		y, height float64
		spans     []reader.TextSpan
	}
	var groups []*group
	for _, s := range visible {
		h := s.Height
		if h <= 0 {
			h = 10
		}
		if n := len(groups); n > 0 {
			g := groups[n-1]
			if math.Abs(g.y-s.Y) <= math.Max(g.height, h)*0.5 {
				g.spans = append(g.spans, s)
				g.height = math.Max(g.height, h)
				continue
			}
		}
		groups = append(groups, &group{y: s.Y, height: h, spans: []reader.TextSpan{s}})
	}
	lines := make([]pdfLine, 0, len(groups))
	for _, g := range groups {
		sort.SliceStable(g.spans, func(i, j int) bool { return g.spans[i].X < g.spans[j].X })
		var b strings.Builder
		prevEnd := math.Inf(-1)
		tag := ""
		for _, s := range g.spans {
			// 字距超过约 1/4 个字宽就补空格（中文字之间没有间距；表格单元格之间、中英文之间有）
			threshold := g.height * 0.25
			if s.SpaceWidth > 0 {
				threshold = math.Min(threshold, s.SpaceWidth*0.5)
			}
			if b.Len() > 0 && s.X-prevEnd > threshold && !strings.HasSuffix(b.String(), " ") && !strings.HasPrefix(s.Text, " ") {
				b.WriteString(" ")
			}
			b.WriteString(s.Text)
			prevEnd = s.X + s.Width
			if tag == "" && len(s.Tag) == 2 && s.Tag[0] == 'H' && s.Tag[1] >= '1' && s.Tag[1] <= '6' {
				tag = s.Tag
			}
		}
		text := collapseSpaces(b.String())
		if text != "" {
			lines = append(lines, pdfLine{text: text, y: g.y, height: g.height, tag: tag})
		}
	}
	return lines
}

// pageNumberLine 匹配单独的页码行：“3”“- 3 -”“第 3 页”“3 / 10”“Page 3”。
var pageNumberLine = regexp.MustCompile(`^(?i)(第\s*\d+\s*页(\s*共\s*\d+\s*页)?|-?\s*\d+\s*-?|\d+\s*/\s*\d+|page\s+\d+(\s+of\s+\d+)?)$`)

// pdfRepeatedLines 找出在大多数页上都出现的行（页眉、页脚、水印文字）。页数少于 3 时不判断。
func pdfRepeatedLines(pages [][]pdfLine) map[string]bool {
	out := map[string]bool{}
	textPages := 0
	count := map[string]int{}
	for _, lines := range pages {
		if len(lines) == 0 {
			continue
		}
		textPages++
		seen := map[string]bool{}
		for _, l := range lines {
			if !seen[l.text] {
				seen[l.text] = true
				count[l.text]++
			}
		}
	}
	if textPages < 3 {
		return out
	}
	for text, n := range count {
		if n*2 > textPages && utf8.RuneCountInString(text) <= 80 {
			out[text] = true
		}
	}
	return out
}

// pdfHeadingLevels 统计正文字号，返回比正文大的几档字号（从大到小，最多 3 档）。
func pdfHeadingLevels(pages [][]pdfLine) []float64 {
	weight := map[float64]int{} // 字号（取一位小数）→ 字数
	for _, lines := range pages {
		for _, l := range lines {
			weight[math.Round(l.height*10)/10] += utf8.RuneCountInString(l.text)
		}
	}
	body, most := 0.0, -1
	for size, n := range weight {
		if n > most || (n == most && size < body) {
			body, most = size, n
		}
	}
	var bigger []float64
	for size := range weight {
		if size >= body*1.15 {
			bigger = append(bigger, size)
		}
	}
	sort.Sort(sort.Reverse(sort.Float64Slice(bigger)))
	if len(bigger) > 3 {
		bigger = bigger[:3]
	}
	return bigger
}

// pdfHeadingLevel 判断一行是不是标题，是的话返回级别（1～3；结构标签 H1～H6 直接用）。
func pdfHeadingLevel(line *pdfLine, levels []float64) int {
	if line.tag != "" {
		return int(line.tag[1] - '0')
	}
	if utf8.RuneCountInString(line.text) > 60 {
		return 0 // 太长的不是标题
	}
	size := math.Round(line.height*10) / 10
	for i, s := range levels {
		if size >= s {
			return i + 1
		}
	}
	return 0
}

func hasText(spans []reader.TextSpan) bool {
	for _, s := range spans {
		if strings.TrimSpace(s.Text) != "" {
			return true
		}
	}
	return false
}

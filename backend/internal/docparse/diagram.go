package docparse

import (
	"fmt"
	"html"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// 流程图、拓扑图（draw.io、Visio）的公共部分。
//
// 这两种文件里本来就存着结构：每个框（节点）的文字、形状、所在容器、自定义属性，每条线（连线）连着哪两个框。
// 直接读出来比交给图片模型“看图猜”准确得多，也不用配置图片理解模型、不花 token。
// 读出来的结构用两种方式给出去（设计见 docs/design/20-流程图和拓扑图.md）：
//
//   - 文字版（入库检索、给对话模型看）：每页一节，列出节点、连线和其它文字，见 markdown()；
//   - 简图（右侧预览“原样”页签）：按原图的位置只画方框、文字和连线，见 sketchSVG()。颜色、图标以原件为准。

// diagram 是读出来的一张图（可能有多页）。
type diagram struct {
	Tool  string // 来自哪个软件：draw.io / Visio
	Pages []*diagramPage
}

// diagramPage 是图里的一页。
type diagramPage struct {
	Name       string
	Background bool           // Visio 的背景页
	Nodes      []*diagramNode // 节点和容器，按文件里的顺序（也是简图的叠放顺序）
	Edges      []*diagramEdge
	Texts      []*diagramNode // 只有文字、不是节点的框（draw.io 的文字样式）
	byID       map[string]*diagramNode
}

// diagramNode 是一个框。
type diagramNode struct {
	ID        string
	Label     string // 框里的文字（多行用换行分开）
	Type      string // 形状的说法：圆柱、菱形、aws4.ec2、服务器……；普通矩形为空
	Shape     string // 简图里怎么画：rect / ellipse / rhombus / cylinder
	Parent    string // 所在容器（或分组）的 ID，顶层为空
	Container bool   // 是不是容器（泳道、带标题的分组、Visio 容器）
	Props     []diagramProp
	X, Y      float64 // 页面上的绝对位置（左上角，y 向下）
	W, H      float64
	unnamed   int // 没有文字但要列出时的编号（“未命名节点 3”）
}

// diagramProp 是节点的自定义属性（draw.io 的“编辑数据”、Visio 的“形状数据”）。
type diagramProp struct{ Name, Value string }

// diagramEdge 是一条连线。
type diagramEdge struct {
	ID     string
	Source string // 起点节点的 ID，没连到节点时为空
	Target string // 终点节点的 ID，没连到节点时为空
	Label  string
	Arrow  string         // → ↔ —（— 表示没画箭头或看不出方向）
	Points []diagramPoint // 简图用：拐点
	// 没连到节点的一端在页面上的位置（简图用）
	SourcePoint, TargetPoint *diagramPoint
}

type diagramPoint struct{ X, Y float64 }

const (
	arrowForward  = "→"
	arrowBoth     = "↔"
	arrowNone     = "—"
	arrowBackward = "←" // 只在读文件时用，整理后都换成 →
)

// geometryNodeLimit：一页超过这么多个框时，不再按位置推断连线端点、容器（这几步是两两比较，框太多会很慢）。
const geometryNodeLimit = 3000

func newDiagramPage(name string) *diagramPage {
	return &diagramPage{Name: name, byID: map[string]*diagramNode{}}
}

// pointForward 把“只有起点有箭头”（←）的连线掉个头，统一写成 →。
func (e *diagramEdge) pointForward() {
	if e.Arrow != arrowBackward {
		return
	}
	e.Source, e.Target = e.Target, e.Source
	e.SourcePoint, e.TargetPoint = e.TargetPoint, e.SourcePoint
	for i, j := 0, len(e.Points)-1; i < j; i, j = i+1, j-1 {
		e.Points[i], e.Points[j] = e.Points[j], e.Points[i]
	}
	e.Arrow = arrowForward
}

func (p *diagramPage) addNode(n *diagramNode) {
	p.Nodes = append(p.Nodes, n)
	p.byID[n.ID] = n
}

// finish 整理一页：
//   - 去掉指向不存在节点的端点；
//   - 没粘到节点、但端点落在某个框上的线，按位置算连着那个框（手画的图常常只是把线拖到框边上，没有粘住）；
//   - 带文字的大框把别的框整个围在里面（例如画了个“Server Farm”区域，把服务器图标摆进去），也当容器；
//   - 没有归属的框，中心落在某个容器里就算在那个容器里（容器和框没有建立父子关系时，按位置判断）；
//   - 给要列出的未命名节点编号。
func (p *diagramPage) finish() {
	geometry := len(p.Nodes) <= geometryNodeLimit
	for _, e := range p.Edges {
		if p.byID[e.Source] == nil {
			e.Source = ""
			if e.SourcePoint != nil && geometry {
				e.Source = p.nodeAt(*e.SourcePoint)
			}
		}
		if p.byID[e.Target] == nil {
			e.Target = ""
			if e.TargetPoint != nil && geometry {
				e.Target = p.nodeAt(*e.TargetPoint)
			}
		}
	}
	for _, c := range p.Nodes {
		if !geometry || c.Container || c.Label == "" {
			continue
		}
		for _, n := range p.Nodes {
			if n != c && n.W > 0 && n.H > 0 && c.W*c.H >= 2*n.W*n.H && encloses(c, n) {
				c.Container = true
				break
			}
		}
	}
	for _, n := range p.Nodes {
		if !geometry || n.Parent != "" {
			continue
		}
		var best *diagramNode
		for _, c := range p.Nodes {
			if c == n || !c.Container || !inside(center(n), c, 0) || c.W*c.H <= n.W*n.H {
				continue
			}
			if best == nil || c.W*c.H < best.W*best.H {
				best = c
			}
		}
		if best != nil {
			n.Parent = best.ID
		}
	}
	n := 0
	for _, node := range p.listedNodes() {
		if node.Label == "" {
			n++
			node.unnamed = n
		}
	}
}

// nodeAt 返回端点所在的框（边框外 8 像素以内也算），有几个时取最小的；容器不算（线头落在容器里多半是连里面的东西）。
func (p *diagramPage) nodeAt(pt diagramPoint) string {
	var best *diagramNode
	for _, n := range p.Nodes {
		if n.Container || n.W <= 0 || n.H <= 0 || !inside(pt, n, 8) {
			continue
		}
		if best == nil || n.W*n.H < best.W*best.H {
			best = n
		}
	}
	if best == nil {
		return ""
	}
	return best.ID
}

// encloses 判断框 n 是不是整个在 c 里面。
func encloses(c, n *diagramNode) bool {
	return n.X >= c.X && n.Y >= c.Y && n.X+n.W <= c.X+c.W && n.Y+n.H <= c.Y+c.H
}

func inside(pt diagramPoint, n *diagramNode, margin float64) bool {
	return pt.X >= n.X-margin && pt.X <= n.X+n.W+margin && pt.Y >= n.Y-margin && pt.Y <= n.Y+n.H+margin
}

// connected 返回连着连线的节点 ID。
func (p *diagramPage) connected() map[string]bool {
	out := map[string]bool{}
	for _, e := range p.Edges {
		out[e.Source], out[e.Target] = true, true
	}
	delete(out, "")
	return out
}

// listedNodes 返回文字版里要列出的节点：有文字的、连着线的、有自定义属性的；
// 没文字、没连线、没属性的框多半是装饰（背景色块、边框），只在简图里画。
func (p *diagramPage) listedNodes() []*diagramNode {
	linked := p.connected()
	var out []*diagramNode
	for _, n := range p.Nodes {
		if n.Label != "" || linked[n.ID] || len(n.Props) > 0 {
			out = append(out, n)
		}
	}
	return out
}

// listedEdges 返回文字版里要列出的连线：至少一头连着节点，或者线上有文字；两头都悬空的线多半是装饰，只在简图里画。
func (p *diagramPage) listedEdges() []*diagramEdge {
	var out []*diagramEdge
	for _, e := range p.Edges {
		if e.Source == e.Target && e.Label == "" { // 两头都悬空，或首尾连在同一个框上又没写字
			continue
		}
		out = append(out, e)
	}
	return out
}

// name 是节点在文字版里的叫法：多行文字用“ / ”连起来；没有文字时叫“未命名节点 N（形状）”。
func (p *diagramPage) name(id string) string {
	n := p.byID[id]
	if n == nil {
		return "（没连到节点）"
	}
	if n.Label != "" {
		return oneLine(n.Label)
	}
	s := fmt.Sprintf("未命名节点 %d", n.unnamed)
	if n.Type != "" {
		s += "（" + n.Type + "）"
	}
	return s
}

// containerPath 返回节点所在的容器路径，例如“VPC-A › 子网 1”；没有文字的分组不算。
func (p *diagramPage) containerPath(n *diagramNode) string {
	var names []string
	seen := map[string]bool{}
	for id := n.Parent; id != "" && !seen[id]; {
		seen[id] = true
		parent := p.byID[id]
		if parent == nil {
			break
		}
		if parent.Label != "" {
			names = append([]string{oneLine(parent.Label)}, names...)
		}
		id = parent.Parent
	}
	return strings.Join(names, " › ")
}

func (p *diagramPage) empty() bool {
	return len(p.Nodes) == 0 && len(p.Edges) == 0 && len(p.Texts) == 0
}

// markdown 生成文字版：每页一节，前面放位置标记（第几页），引用时能跳到那一页的简图。
//
//	<!-- @loc page=1 -->
//	## 第 1 页：网络拓扑
//	draw.io 图，6 个节点、5 条连线（从文件里直接读出）。
//	### 节点
//	- **web-01**（在“VPC-A › 子网 1”里）IP：10.0.0.11
//	### 连线
//	- web-01 → db-01：JDBC 3306
//	### 其它文字
//	- 生产环境网络图 v2
func (d *diagram) markdown() string {
	var out strings.Builder
	for i, p := range d.Pages {
		out.WriteString(Locator{Page: i + 1}.Marker() + "\n")
		heading := fmt.Sprintf("第 %d 页", i+1)
		if name := strings.TrimSpace(p.Name); name != "" {
			heading += "：" + oneLine(name)
		}
		if p.Background {
			heading += "（背景页）"
		}
		out.WriteString("## " + heading + "\n\n")
		if p.empty() {
			out.WriteString("（这一页是空的）\n\n")
			continue
		}
		nodes, edges := p.listedNodes(), p.listedEdges()
		fmt.Fprintf(&out, "%s 图，%d 个节点、%d 条连线（从文件里直接读出）。\n\n", d.Tool, len(nodes), len(edges))
		if len(nodes) > 0 {
			out.WriteString("### 节点\n\n")
			for _, n := range nodes {
				out.WriteString("- " + p.nodeLine(n) + "\n")
			}
			out.WriteString("\n")
		}
		if len(edges) > 0 {
			out.WriteString("### 连线\n\n")
			for _, e := range edges {
				line := p.name(e.Source) + " " + e.Arrow + " " + p.name(e.Target)
				if e.Label != "" {
					line += "：" + oneLine(e.Label)
				}
				out.WriteString("- " + line + "\n")
			}
			out.WriteString("\n")
		}
		if len(p.Texts) > 0 {
			out.WriteString("### 其它文字\n\n")
			for _, t := range p.Texts {
				out.WriteString("- " + oneLine(t.Label) + "\n")
			}
			out.WriteString("\n")
		}
	}
	return out.String()
}

// nodeLine 是节点在列表里的一行：名字（形状；在哪个容器里）属性。
func (p *diagramPage) nodeLine(n *diagramNode) string {
	line := "**" + escapeMarkdownInline(p.name(n.ID)) + "**"
	var notes []string
	if n.Container {
		count := 0
		for _, c := range p.Nodes {
			if c.Parent == n.ID {
				count++
			}
		}
		if count > 0 {
			notes = append(notes, fmt.Sprintf("容器，里面 %d 个框", count))
		} else {
			notes = append(notes, "容器")
		}
	} else if n.Type != "" && n.Label != "" {
		notes = append(notes, n.Type)
	}
	if path := p.containerPath(n); path != "" {
		notes = append(notes, "在“"+path+"”里")
	}
	if len(notes) > 0 {
		line += "（" + strings.Join(notes, "；") + "）"
	}
	if len(n.Props) > 0 {
		var props []string
		for _, prop := range n.Props {
			props = append(props, oneLine(prop.Name)+"："+oneLine(prop.Value))
		}
		line += " " + strings.Join(props, "；")
	}
	return line
}

// oneLine 把多行文字连成一行（“ / ”分开），去掉多余空白。
func oneLine(s string) string {
	var parts []string
	for _, l := range strings.Split(s, "\n") {
		if l = collapseSpaces(l); l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, " / ")
}

func escapeMarkdownInline(s string) string {
	return strings.NewReplacer(`*`, `\*`, `_`, `\_`, "`", "\\`").Replace(s)
}

// ---- 框里的文字：draw.io 的 HTML 标签 ----

var (
	reLineBreakTag = regexp.MustCompile(`(?i)<br\s*/?>|</(div|p|li|h[1-6]|tr)>`)
	reAnyTag       = regexp.MustCompile(`(?s)<[^>]*>`)
)

// htmlLabelText 把 draw.io 的 HTML 文字（html=1 时）变成纯文字：换行标签变换行，其余标签去掉，实体解码。
func htmlLabelText(s string) string {
	s = reLineBreakTag.ReplaceAllString(s, "\n")
	s = reAnyTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return cleanLabel(s)
}

// cleanLabel 去掉每行首尾空白和空行（Visio 的段落换行符 U+2028 也算换行）。
func cleanLabel(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", " ", "\n", " ", "\n", " ", " ").Replace(s)
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// ---- 简图 ----

// sketchSVG 按原图位置画一页简图：容器画虚线框，节点画方框（椭圆、菱形、圆柱按形状），连线画折线加箭头。
// 这张 SVG 只在页面里当图片显示（<img>），里面的文字都转义过，不会执行任何东西。
func (p *diagramPage) sketchSVG() string {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	grow := func(x, y float64) {
		minX, minY = math.Min(minX, x), math.Min(minY, y)
		maxX, maxY = math.Max(maxX, x), math.Max(maxY, y)
	}
	for _, n := range append(append([]*diagramNode{}, p.Nodes...), p.Texts...) {
		grow(n.X, n.Y)
		grow(n.X+n.W, n.Y+n.H)
	}
	for _, e := range p.Edges {
		for _, pt := range e.Points {
			grow(pt.X, pt.Y)
		}
		for _, pt := range []*diagramPoint{e.SourcePoint, e.TargetPoint} {
			if pt != nil {
				grow(pt.X, pt.Y)
			}
		}
	}
	if math.IsInf(minX, 1) {
		minX, minY, maxX, maxY = 0, 0, 200, 80
	}
	const pad = 24.0
	minX, minY, maxX, maxY = minX-pad, minY-pad, maxX+pad, maxY+pad
	w, h := maxX-minX, maxY-minY

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="%s %s %s %s" width="%s" height="%s" font-family="sans-serif" font-size="12">`,
		num(minX), num(minY), num(w), num(h), num(w), num(h))
	b.WriteString(`<defs><marker id="a" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto-start-reverse">` +
		`<path d="M0,0L10,5L0,10z" fill="#555"/></marker></defs>`)
	fmt.Fprintf(&b, `<rect x="%s" y="%s" width="%s" height="%s" fill="#fff"/>`, num(minX), num(minY), num(w), num(h))
	// 先画容器和“垫在底下的大框”（把别的框围在里面的），再画连线，最后画其余节点和文字（节点盖住连线的端头）。
	// 大框要是最后画，会把里面的连线盖住。
	background := map[*diagramNode]bool{}
	for _, c := range p.Nodes {
		if c.Container {
			background[c] = true
			continue
		}
		if len(p.Nodes) > geometryNodeLimit {
			continue
		}
		for _, n := range p.Nodes {
			if n != c && encloses(c, n) && c.W*c.H > n.W*n.H {
				background[c] = true
				break
			}
		}
	}
	for _, n := range p.Nodes {
		if background[n] && !n.Container {
			sketchNode(&b, n)
		}
		if n.Container {
			fmt.Fprintf(&b, `<rect x="%s" y="%s" width="%s" height="%s" rx="6" fill="#f6f7f9" stroke="#9aa3ad" stroke-dasharray="6 4"/>`,
				num(n.X), num(n.Y), num(n.W), num(n.H))
			if n.Label != "" {
				fmt.Fprintf(&b, `<text x="%s" y="%s" fill="#444" font-weight="bold">%s</text>`, num(n.X+8), num(n.Y+16), xmlText(truncRunes(oneLine(n.Label), 60)))
			}
		}
	}
	for _, e := range p.Edges {
		p.sketchEdge(&b, e)
	}
	for _, n := range p.Nodes {
		if !background[n] {
			sketchNode(&b, n)
		}
	}
	for _, t := range p.Texts {
		sketchLabel(&b, t.Label, t.X+t.W/2, t.Y+t.H/2, "#333")
	}
	b.WriteString(`</svg>`)
	return b.String()
}

func (p *diagramPage) sketchEdge(b *strings.Builder, e *diagramEdge) {
	src, dst := p.byID[e.Source], p.byID[e.Target]
	var pts []diagramPoint
	// 起点：连着节点时从节点边上出发（朝下一个点的方向），否则用记下的端点
	next := func(i int) (diagramPoint, bool) {
		switch {
		case i < len(e.Points):
			return e.Points[i], true
		case dst != nil:
			return center(dst), true
		case e.TargetPoint != nil:
			return *e.TargetPoint, true
		}
		return diagramPoint{}, false
	}
	switch {
	case src != nil:
		if toward, ok := next(0); ok {
			pts = append(pts, borderPoint(src, toward))
		}
	case e.SourcePoint != nil:
		pts = append(pts, *e.SourcePoint)
	}
	pts = append(pts, e.Points...)
	switch {
	case dst != nil:
		from := center(dst)
		if len(pts) > 0 {
			from = pts[len(pts)-1]
		} else if src != nil {
			from = center(src)
		}
		pts = append(pts, borderPoint(dst, from))
	case e.TargetPoint != nil:
		pts = append(pts, *e.TargetPoint)
	}
	if len(pts) < 2 {
		return
	}
	var d strings.Builder
	for i, pt := range pts {
		if i == 0 {
			d.WriteString("M")
		} else {
			d.WriteString("L")
		}
		d.WriteString(num(pt.X) + "," + num(pt.Y))
	}
	markers := ""
	switch e.Arrow {
	case arrowForward:
		markers = ` marker-end="url(#a)"`
	case arrowBoth:
		markers = ` marker-start="url(#a)" marker-end="url(#a)"`
	}
	fmt.Fprintf(b, `<path d="%s" fill="none" stroke="#555" stroke-width="1.5"%s/>`, d.String(), markers)
	if e.Label != "" {
		mid := midpoint(pts)
		sketchLabel(b, e.Label, mid.X, mid.Y, "#1f5fbf")
	}
}

func sketchNode(b *strings.Builder, n *diagramNode) {
	x, y, w, h := num(n.X), num(n.Y), num(n.W), num(n.H)
	const style = `fill="#fff" stroke="#3b4a5a" stroke-width="1.2"`
	switch n.Shape {
	case "ellipse":
		fmt.Fprintf(b, `<ellipse cx="%s" cy="%s" rx="%s" ry="%s" %s/>`, num(n.X+n.W/2), num(n.Y+n.H/2), num(n.W/2), num(n.H/2), style)
	case "rhombus":
		fmt.Fprintf(b, `<path d="M%s,%sL%s,%sL%s,%sL%s,%sz" %s/>`,
			num(n.X+n.W/2), y, num(n.X+n.W), num(n.Y+n.H/2), num(n.X+n.W/2), num(n.Y+n.H), x, num(n.Y+n.H/2), style)
	case "cylinder":
		ry := math.Min(n.H/6, 12)
		fmt.Fprintf(b, `<path d="M%s,%sv%sa%s,%s 0 0 0 %s,0v-%sa%s,%s 0 0 0 -%s,0z" %s/>`,
			x, num(n.Y+ry), num(n.H-2*ry), num(n.W/2), num(ry), w, num(n.H-2*ry), num(n.W/2), num(ry), w, style)
		fmt.Fprintf(b, `<path d="M%s,%sa%s,%s 0 0 0 %s,0" fill="none" stroke="#3b4a5a" stroke-width="1.2"/>`, x, num(n.Y+ry), num(n.W/2), num(ry), w)
	default:
		fmt.Fprintf(b, `<rect x="%s" y="%s" width="%s" height="%s" rx="4" %s/>`, x, y, w, h, style)
	}
	switch {
	case n.Label != "":
		sketchLabel(b, n.Label, n.X+n.W/2, n.Y+n.H/2, "#1b2733")
	case n.Type != "": // 没有文字的图标（例如 AWS 图标）：写上形状名，灰色
		sketchLabel(b, n.Type, n.X+n.W/2, n.Y+n.H/2, "#8a94a0")
	}
}

// sketchLabel 在 (cx, cy) 居中写多行文字，带白色描边，压在线上也看得清。
func sketchLabel(b *strings.Builder, label string, cx, cy float64, color string) {
	lines := strings.Split(label, "\n")
	if len(lines) > 6 {
		lines = append(lines[:5], "…")
	}
	const lineHeight = 15.0
	top := cy - lineHeight*float64(len(lines)-1)/2
	fmt.Fprintf(b, `<text text-anchor="middle" dominant-baseline="middle" fill="%s" stroke="#fff" stroke-width="3" paint-order="stroke">`, color)
	for i, l := range lines {
		fmt.Fprintf(b, `<tspan x="%s" y="%s">%s</tspan>`, num(cx), num(top+float64(i)*lineHeight), xmlText(truncRunes(l, 40)))
	}
	b.WriteString(`</text>`)
}

func center(n *diagramNode) diagramPoint { return diagramPoint{n.X + n.W/2, n.Y + n.H/2} }

// borderPoint 返回从节点中心朝 toward 方向射出时和节点边框的交点（连线从边上出发，不从中心）。
func borderPoint(n *diagramNode, toward diagramPoint) diagramPoint {
	c := center(n)
	dx, dy := toward.X-c.X, toward.Y-c.Y
	if dx == 0 && dy == 0 || n.W == 0 || n.H == 0 {
		return c
	}
	scale := math.Inf(1)
	if dx != 0 {
		scale = math.Min(scale, (n.W/2)/math.Abs(dx))
	}
	if dy != 0 {
		scale = math.Min(scale, (n.H/2)/math.Abs(dy))
	}
	if scale > 1 { // 目标点在节点里面
		return c
	}
	return diagramPoint{c.X + dx*scale, c.Y + dy*scale}
}

// midpoint 返回折线长度一半处的点（连线文字放这里）。
func midpoint(pts []diagramPoint) diagramPoint {
	total := 0.0
	for i := 1; i < len(pts); i++ {
		total += math.Hypot(pts[i].X-pts[i-1].X, pts[i].Y-pts[i-1].Y)
	}
	half := total / 2
	for i := 1; i < len(pts); i++ {
		seg := math.Hypot(pts[i].X-pts[i-1].X, pts[i].Y-pts[i-1].Y)
		if seg >= half && seg > 0 {
			t := half / seg
			return diagramPoint{pts[i-1].X + (pts[i].X-pts[i-1].X)*t, pts[i-1].Y + (pts[i].Y-pts[i-1].Y)*t}
		}
		half -= seg
	}
	return pts[0]
}

func num(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "0"
	}
	return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64)
}

func xmlText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '&':
			b.WriteString("&amp;")
		case r == '"':
			b.WriteString("&quot;")
		case r < 0x20 && r != '\t':
			// XML 里不允许的控制字符，丢掉
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func truncRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// ---- 预览接口 ----

// DiagramView 是预览用的一页简图。
type DiagramView struct {
	Pages []string `json:"pages"` // 每页的名字
	Page  int      `json:"page"`  // 这是第几页，从 1 开始
	Nodes int      `json:"nodes"` // 这一页列出的节点数
	Edges int      `json:"edges"` // 这一页的连线数
	SVG   string   `json:"svg"`
}

// ReadDiagramView 读 draw.io / Visio 原件里第 page 页（从 1 开始，超出范围时取第 1 页）的简图。
func ReadDiagramView(kind string, data []byte, page int) (*DiagramView, error) {
	var (
		d   *diagram
		err error
	)
	switch kind {
	case KindDrawio:
		d, err = readDrawio(data, DefaultLimits)
	case KindVisio:
		d, err = readVisio(data, DefaultLimits)
	default:
		return nil, fmt.Errorf("只有 draw.io / Visio 文件能看简图")
	}
	if err != nil {
		return nil, err
	}
	if len(d.Pages) == 0 {
		return nil, ErrEmpty
	}
	if page < 1 || page > len(d.Pages) {
		page = 1
	}
	view := &DiagramView{Page: page}
	for i, p := range d.Pages {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = fmt.Sprintf("第 %d 页", i+1)
		}
		view.Pages = append(view.Pages, oneLine(name))
	}
	p := d.Pages[page-1]
	view.Nodes, view.Edges = len(p.listedNodes()), len(p.listedEdges())
	view.SVG = p.sketchSVG()
	return view, nil
}

// diagramResult 把读出来的图变成解析结果。
func diagramResult(d *diagram) (*Result, error) {
	content := d.markdown()
	res := &Result{Format: FormatMarkdown, Content: content}
	nodes, edges := 0, 0
	for _, p := range d.Pages {
		nodes += len(p.listedNodes())
		edges += len(p.listedEdges())
	}
	if nodes == 0 && edges == 0 {
		hasText := false
		for _, p := range d.Pages {
			hasText = hasText || len(p.Texts) > 0
		}
		if !hasText {
			return nil, ErrEmpty
		}
	}
	return res, nil
}

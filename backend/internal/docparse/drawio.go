package docparse

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// draw.io（diagrams.net）：.drawio / .dio 文件，导出的 .xml，以及导出时勾了“包含图表副本”的 .drawio.png / .drawio.svg。
//
// 文件结构：
//
//	<mxfile>
//	  <diagram name="网络拓扑">                     一页
//	    <mxGraphModel><root>
//	      <mxCell id="0"/> <mxCell id="1" parent="0"/>   图层
//	      <mxCell id="2" value="web-01" style="rounded=1;html=1;" vertex="1" parent="1">
//	        <mxGeometry x="40" y="60" width="120" height="60" as="geometry"/>
//	      </mxCell>
//	      <object label="db-01" ip="10.0.0.21" id="3"><mxCell vertex="1" .../></object>   带自定义属性的节点
//	      <mxCell id="4" value="JDBC" edge="1" source="2" target="3" parent="1">...</mxCell>  连线
//	    </root></mxGraphModel>
//	  </diagram>
//	</mxfile>
//
// 老版本默认把每页压缩存放：<diagram> 里是 base64(deflate(encodeURIComponent(XML)))。
// PNG 把整个 mxfile 放在名为 mxfile 的文字块（tEXt/zTXt/iTXt）里；SVG 放在根元素的 content 属性里。
// 坐标：子节点相对父容器，连线的拐点相对连线所在的容器，这里都换成页面上的绝对位置。

// drawioExts 是 draw.io 自己的扩展名。
var drawioExts = setOf(".drawio", ".dio")

// looksLikeDrawioXML 判断文本开头是不是 draw.io 的 XML（导出成 .xml 的图按内容认）。
func looksLikeDrawioXML(data []byte) bool {
	head := data
	if len(head) > 4096 {
		head = head[:4096]
	}
	return bytes.Contains(head, []byte("<mxfile")) || bytes.Contains(head, []byte("<mxGraphModel"))
}

// embeddedDrawio 找 PNG / SVG 里带的 draw.io 图数据，没有时返回 false。
func embeddedDrawio(data []byte) ([]byte, bool) {
	if bytes.HasPrefix(data, magicPNG) {
		return pngDrawio(data)
	}
	head := data
	if len(head) > 4096 {
		head = head[:4096]
	}
	if bytes.Contains(head, []byte("<svg")) && bytes.Contains(data, []byte("mxfile")) {
		return svgDrawio(data)
	}
	return nil, false
}

// pngDrawio 读 PNG 里名为 mxfile 的文字块。
func pngDrawio(data []byte) ([]byte, bool) {
	pos := len(magicPNG)
	for pos+8 <= len(data) {
		size := int(binary.BigEndian.Uint32(data[pos:]))
		typ := string(data[pos+4 : pos+8])
		start, end := pos+8, pos+8+size
		if size < 0 || end > len(data) {
			return nil, false
		}
		chunk := data[start:end]
		pos = end + 4 // 跳过 CRC
		if typ == "IEND" {
			break
		}
		if typ != "tEXt" && typ != "zTXt" && typ != "iTXt" {
			continue
		}
		key, rest, ok := bytes.Cut(chunk, []byte{0})
		if !ok || (string(key) != "mxfile" && string(key) != "mxGraphModel") {
			continue
		}
		var text []byte
		switch typ {
		case "tEXt":
			text = rest
		case "zTXt": // 压缩方式 1 字节 + zlib 数据
			if len(rest) < 1 {
				continue
			}
			text = inflateLimited(zlibReader(rest[1:]))
		case "iTXt": // 压缩标志、压缩方式、语言标签\0、翻译后的关键字\0、文字
			if len(rest) < 2 {
				continue
			}
			compressed := rest[0] == 1
			parts := bytes.SplitN(rest[2:], []byte{0}, 3)
			if len(parts) < 3 {
				continue
			}
			text = parts[2]
			if compressed {
				text = inflateLimited(zlibReader(text))
			}
		}
		if model := decodeDrawioText(text); model != nil {
			return model, true
		}
	}
	return nil, false
}

// svgDrawio 读 SVG 根元素的 content 属性。
func svgDrawio(data []byte) ([]byte, bool) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		if se, ok := tok.(xml.StartElement); ok {
			if se.Name.Local != "svg" {
				return nil, false
			}
			if model := decodeDrawioText([]byte(attr(se, "content"))); model != nil {
				return model, true
			}
			return nil, false
		}
	}
}

// decodeDrawioText 认出 mxfile 文字：直接是 XML，或 URL 编码过，或 base64。不是 draw.io 数据时返回 nil。
func decodeDrawioText(text []byte) []byte {
	s := strings.TrimSpace(string(text))
	if s == "" {
		return nil
	}
	if !strings.HasPrefix(s, "<") {
		if unescaped, err := url.PathUnescape(s); err == nil && strings.HasPrefix(strings.TrimSpace(unescaped), "<") {
			s = unescaped
		} else if raw, err := base64.StdEncoding.DecodeString(s); err == nil && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("<")) {
			s = string(raw)
		}
	}
	if !looksLikeDrawioXML([]byte(s)) {
		return nil
	}
	return []byte(strings.TrimSpace(s))
}

func zlibReader(b []byte) io.Reader {
	r, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return bytes.NewReader(nil)
	}
	return r
}

// inflateLimited 读解压后的数据，最多 maxPartBytes（防压缩炸弹）；超出或出错时返回 nil。
func inflateLimited(r io.Reader) []byte {
	out, err := io.ReadAll(io.LimitReader(r, maxPartBytes+1))
	if err != nil || len(out) > maxPartBytes {
		return nil
	}
	return out
}

// parseDrawio 解析 draw.io 文件，data 可以是 .drawio 的 XML，也可以是带图数据的 PNG / SVG。
func parseDrawio(data []byte, limits Limits) (*Result, error) {
	d, err := readDrawio(data, limits)
	if err != nil {
		return nil, err
	}
	res, err := diagramResult(d)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, magicPNG) {
		res.MIME = "image/png"
	}
	return res, nil
}

var errNotDrawio = errors.New("不是 draw.io 文件（没找到 mxfile / mxGraphModel）")

// readDrawio 读出 draw.io 图的每一页。
func readDrawio(data []byte, limits Limits) (*diagram, error) {
	if model, ok := embeddedDrawio(data); ok {
		data = model
	} else if bytes.HasPrefix(data, magicPNG) {
		return nil, errNotDrawio
	} else {
		text, err := DecodeText(data)
		if err != nil {
			return nil, err
		}
		data = []byte(text)
	}
	if !looksLikeDrawioXML(data) {
		return nil, errNotDrawio
	}
	d := &diagram{Tool: "draw.io"}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("draw.io 文件已损坏，XML 读不出来")
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch se.Name.Local {
		case "diagram":
			var page struct {
				Name  string `xml:"name,attr"`
				Inner []byte `xml:",innerxml"`
			}
			if err := dec.DecodeElement(&page, &se); err != nil {
				return nil, errors.New("draw.io 文件已损坏，XML 读不出来")
			}
			model, err := drawioPageModel(page.Inner)
			if err != nil {
				return nil, fmt.Errorf("draw.io 第 %d 页（%s）读不出来：%w", len(d.Pages)+1, page.Name, err)
			}
			p, err := parseGraphModel(page.Name, model)
			if err != nil {
				return nil, err
			}
			d.Pages = append(d.Pages, p)
		case "mxGraphModel": // 没有 mxfile 外壳，整个文件就是一页
			var raw struct {
				Inner []byte `xml:",innerxml"`
			}
			if err := dec.DecodeElement(&raw, &se); err != nil {
				return nil, errors.New("draw.io 文件已损坏，XML 读不出来")
			}
			p, err := parseGraphModel("", append(append([]byte("<mxGraphModel>"), raw.Inner...), "</mxGraphModel>"...))
			if err != nil {
				return nil, err
			}
			d.Pages = append(d.Pages, p)
		}
	}
	if len(d.Pages) == 0 {
		return nil, ErrEmpty
	}
	for _, p := range d.Pages {
		p.finish()
	}
	return d, nil
}

// drawioPageModel 取出一页的 mxGraphModel：没压缩时就是里面的 XML，压缩时先 base64、再 inflate、再 URL 解码。
func drawioPageModel(inner []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(inner)
	if bytes.HasPrefix(trimmed, []byte("<")) {
		return trimmed, nil
	}
	if len(trimmed) == 0 {
		return []byte("<mxGraphModel><root/></mxGraphModel>"), nil
	}
	raw, err := base64.StdEncoding.DecodeString(string(bytes.Join(bytes.Fields(trimmed), nil)))
	if err != nil {
		return nil, errors.New("压缩的页面数据不是 base64")
	}
	out := inflateLimited(flate.NewReader(bytes.NewReader(raw)))
	if out == nil {
		return nil, errors.New("压缩的页面数据解不开，或解开后太大")
	}
	s := string(out)
	if !strings.HasPrefix(strings.TrimSpace(s), "<") {
		if unescaped, err := url.PathUnescape(s); err == nil {
			s = unescaped
		}
	}
	return []byte(s), nil
}

// mxCell 是一个单元：节点、连线、图层，或连线上的文字。
type mxCell struct {
	ID       string      `xml:"id,attr"`
	Value    string      `xml:"value,attr"`
	Style    string      `xml:"style,attr"`
	Vertex   string      `xml:"vertex,attr"`
	Edge     string      `xml:"edge,attr"`
	Parent   string      `xml:"parent,attr"`
	Source   string      `xml:"source,attr"`
	Target   string      `xml:"target,attr"`
	Geometry *mxGeometry `xml:"mxGeometry"`
}

type mxGeometry struct {
	X        string    `xml:"x,attr"`
	Y        string    `xml:"y,attr"`
	Width    string    `xml:"width,attr"`
	Height   string    `xml:"height,attr"`
	Relative string    `xml:"relative,attr"`
	Points   []mxPoint `xml:"Array>mxPoint"`
	Ends     []mxPoint `xml:"mxPoint"` // as="sourcePoint" / "targetPoint"
}

type mxPoint struct {
	X  string `xml:"x,attr"`
	Y  string `xml:"y,attr"`
	As string `xml:"as,attr"`
}

// drawioCell 是 root 下的一项：mxCell，或包着 mxCell 的 object / UserObject（带自定义属性）。
type drawioCell struct {
	mxCell
	label  string // object 的 label 属性（有 object 时用它，不用 mxCell 的 value）
	props  []diagramProp
	object bool
}

// parseGraphModel 读一页 mxGraphModel。
func parseGraphModel(name string, model []byte) (*diagramPage, error) {
	dec := xml.NewDecoder(bytes.NewReader(model))
	dec.Strict = false
	var cells []*drawioCell
	inRoot := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("draw.io 页面数据已损坏，XML 读不出来")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Local == "root":
				inRoot = true
			case !inRoot:
			case t.Name.Local == "mxCell":
				var c mxCell
				if err := dec.DecodeElement(&c, &t); err != nil {
					return nil, errors.New("draw.io 页面数据已损坏，XML 读不出来")
				}
				cells = append(cells, &drawioCell{mxCell: c})
			default: // object / UserObject，或其它包装元素
				var obj struct {
					Attrs []xml.Attr `xml:",any,attr"`
					Cell  mxCell     `xml:"mxCell"`
				}
				if err := dec.DecodeElement(&obj, &t); err != nil {
					return nil, errors.New("draw.io 页面数据已损坏，XML 读不出来")
				}
				cells = append(cells, drawioObject(obj.Attrs, obj.Cell))
			}
		case xml.EndElement:
			if t.Name.Local == "root" {
				inRoot = false
			}
		}
	}
	return buildDrawioPage(name, cells), nil
}

// drawioObject 把 object / UserObject 的属性分成：ID、文字、自定义属性。
func drawioObject(attrs []xml.Attr, cell mxCell) *drawioCell {
	c := &drawioCell{mxCell: cell, object: true}
	for _, a := range attrs {
		switch a.Name.Local {
		case "id":
			c.ID = a.Value
		case "label":
			c.label = a.Value
		case "placeholders", "tags":
		case "tooltip":
			if strings.TrimSpace(a.Value) != "" {
				c.props = append(c.props, diagramProp{"提示", a.Value})
			}
		case "link":
			if strings.TrimSpace(a.Value) != "" && !strings.HasPrefix(a.Value, "data:") {
				c.props = append(c.props, diagramProp{"链接", a.Value})
			}
		default:
			if strings.TrimSpace(a.Value) != "" {
				c.props = append(c.props, diagramProp{a.Name.Local, a.Value})
			}
		}
	}
	return c
}

// drawioStyle 解析 style 字符串：“rounded=1;whiteSpace=wrap;html=1;”。第一个不带“=”的词是基础样式（ellipse、text、swimlane……）。
func drawioStyle(s string) (base string, kv map[string]string) {
	kv = map[string]string{}
	for i, part := range strings.Split(s, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if k, v, ok := strings.Cut(part, "="); ok {
			kv[k] = v
		} else if i == 0 {
			base = part
		}
	}
	return base, kv
}

// 常见形状的说法；其余直接用 draw.io 的名字（去掉 mxgraph. 前缀），例如 aws4.ec2、cisco.routers.router。
var drawioShapeNames = map[string]string{
	"ellipse": "椭圆", "doubleEllipse": "椭圆", "rhombus": "菱形", "cylinder": "圆柱", "cylinder3": "圆柱",
	"datastore": "圆柱", "cloud": "云", "actor": "人形", "umlActor": "人形", "hexagon": "六边形",
	"triangle": "三角形", "parallelogram": "平行四边形", "trapezoid": "梯形", "document": "文档",
	"process": "流程框", "note": "便签", "card": "卡片", "image": "图片", "step": "步骤", "callout": "标注",
}

// drawioShape 返回形状的说法和简图里的画法。
func drawioShape(base string, kv map[string]string) (typ, shape string) {
	name := kv["shape"]
	if name == "" {
		name = base
	}
	if icon := kv["resIcon"]; icon != "" { // AWS / Azure 等图标：mxgraph.aws4.resourceIcon;resIcon=mxgraph.aws4.ec2
		name = icon
	}
	if img := kv["image"]; img != "" && (name == "" || name == "image" || name == "label") {
		// 图片节点：用图片文件名当说法，例如 img/lib/clip_art/computers/Server_Tower_128x128.png → Server Tower
		name = "image"
		if !strings.HasPrefix(img, "data:") {
			if base := imageBaseName(img); base != "" {
				return base, "rect"
			}
		}
	}
	name = strings.TrimPrefix(name, "mxgraph.")
	switch name {
	case "ellipse", "doubleEllipse", "umlActor", "actor":
		shape = "ellipse"
	case "rhombus":
		shape = "rhombus"
	case "cylinder", "cylinder3", "datastore":
		shape = "cylinder"
	default:
		shape = "rect"
		if strings.Contains(strings.ToLower(name), "database") {
			shape = "cylinder"
		}
	}
	switch name {
	case "", "rect", "rectangle", "label", "text", "group", "swimlane", "edgeLabel":
		return "", shape
	}
	if cn, ok := drawioShapeNames[name]; ok {
		return cn, shape
	}
	return name, shape
}

// buildDrawioPage 把单元整理成节点、连线、文字。
func buildDrawioPage(name string, cells []*drawioCell) *diagramPage {
	p := newDiagramPage(name)
	byID := map[string]*drawioCell{}
	for _, c := range cells {
		byID[c.ID] = c
	}
	label := func(c *drawioCell) string {
		text := c.Value
		if c.object {
			text = c.label
		}
		_, kv := drawioStyle(c.Style)
		if kv["html"] == "1" || strings.Contains(text, "<") {
			return htmlLabelText(text)
		}
		return cleanLabel(text)
	}
	isVertex := func(c *drawioCell) bool { return c != nil && c.Vertex == "1" }
	isEdge := func(c *drawioCell) bool { return c != nil && c.Edge == "1" }

	// 绝对位置：节点的坐标相对父节点（父是图层时就是页面坐标）
	type offset struct{ x, y float64 }
	origin := map[string]offset{}
	var originOf func(id string, depth int) offset
	originOf = func(id string, depth int) offset {
		if o, ok := origin[id]; ok {
			return o
		}
		c := byID[id]
		if !isVertex(c) || c.Geometry == nil || depth > 50 {
			return offset{}
		}
		parent := originOf(c.Parent, depth+1)
		o := offset{parent.x + atof(c.Geometry.X), parent.y + atof(c.Geometry.Y)}
		origin[id] = o
		return o
	}

	linked := map[string]bool{}
	for _, c := range cells {
		if isEdge(c) {
			linked[c.Source], linked[c.Target] = true, true
		}
	}
	edgeLabels := map[string][]string{}
	for _, c := range cells {
		if isVertex(c) && isEdge(byID[c.Parent]) { // 连线上单独的文字块
			if l := label(c); l != "" {
				edgeLabels[c.Parent] = append(edgeLabels[c.Parent], l)
			}
		}
	}
	// 有子节点的节点：泳道、容器、分组
	hasChildren := map[string]bool{}
	for _, c := range cells {
		if isVertex(c) && isVertex(byID[c.Parent]) {
			hasChildren[c.Parent] = true
		}
	}

	for _, c := range cells {
		switch {
		case isVertex(c):
			if isEdge(byID[c.Parent]) {
				continue
			}
			base, kv := drawioStyle(c.Style)
			o := originOf(c.ID, 0)
			n := &diagramNode{ID: c.ID, Label: label(c), Props: c.props, X: o.x, Y: o.y}
			if c.Geometry != nil {
				n.W, n.H = atof(c.Geometry.Width), atof(c.Geometry.Height)
			}
			if parent := byID[c.Parent]; isVertex(parent) {
				n.Parent = c.Parent
			}
			n.Type, n.Shape = drawioShape(base, kv)
			n.Container = base == "swimlane" || kv["swimlane"] != "" || kv["container"] == "1" ||
				(hasChildren[c.ID] && (base == "group" || n.Label != ""))
			if base == "group" && n.Label == "" {
				// 没有文字的分组只是把几个框绑在一起，不画也不列，子节点的位置照样换算
				p.byID[n.ID] = n
				continue
			}
			if base == "text" && !n.Container && len(n.Props) == 0 && !linked[c.ID] {
				if n.Label != "" {
					p.Texts = append(p.Texts, n)
				}
				continue
			}
			p.addNode(n)
		case isEdge(c):
			_, kv := drawioStyle(c.Style)
			e := &diagramEdge{ID: c.ID, Source: c.Source, Target: c.Target, Arrow: drawioArrow(kv)}
			labels := []string{}
			if l := label(c); l != "" {
				labels = append(labels, l)
			}
			labels = append(labels, edgeLabels[c.ID]...)
			e.Label = strings.Join(labels, "；")
			o := originOf(c.Parent, 0)
			if g := c.Geometry; g != nil {
				for _, pt := range g.Points {
					e.Points = append(e.Points, diagramPoint{o.x + atof(pt.X), o.y + atof(pt.Y)})
				}
				for _, pt := range g.Ends {
					point := &diagramPoint{o.x + atof(pt.X), o.y + atof(pt.Y)}
					switch pt.As {
					case "sourcePoint":
						e.SourcePoint = point
					case "targetPoint":
						e.TargetPoint = point
					}
				}
			}
			e.pointForward()
			p.Edges = append(p.Edges, e)
		}
	}
	// 连线的端点连在“没有文字的分组”上时，按分组本身算；分组不列出，所以换成空（简图照样画到分组位置）
	for _, e := range p.Edges {
		for _, end := range []*string{&e.Source, &e.Target} {
			if n := p.byID[*end]; n != nil && !containsNode(p.Nodes, n) {
				if n.W > 0 {
					pt := center(n)
					if end == &e.Source && e.SourcePoint == nil {
						e.SourcePoint = &pt
					} else if end == &e.Target && e.TargetPoint == nil {
						e.TargetPoint = &pt
					}
				}
				*end = ""
			}
		}
	}
	for id, n := range p.byID {
		if !containsNode(p.Nodes, n) {
			delete(p.byID, id)
		}
	}
	// 父节点是没有文字的分组时，改挂到分组的上一级
	for _, n := range p.Nodes {
		for n.Parent != "" && p.byID[n.Parent] == nil {
			parent := byID[n.Parent]
			if parent == nil || !isVertex(byID[parent.Parent]) {
				n.Parent = ""
				break
			}
			n.Parent = parent.Parent
		}
	}
	return p
}

var reIconSize = regexp.MustCompile(`[_-]?\d+x\d+$`)

// imageBaseName 从图片地址取出可读的名字：去掉目录、扩展名、尺寸后缀，下划线换空格。
func imageBaseName(src string) string {
	base := path.Base(strings.SplitN(src, "?", 2)[0])
	base = strings.TrimSuffix(base, path.Ext(base))
	base = reIconSize.ReplaceAllString(base, "")
	base = strings.TrimSpace(strings.NewReplacer("_", " ", "%20", " ").Replace(base))
	if len([]rune(base)) > 40 {
		return ""
	}
	return base
}

func containsNode(list []*diagramNode, n *diagramNode) bool {
	for _, x := range list {
		if x == n {
			return true
		}
	}
	return false
}

// drawioArrow 看连线两头有没有箭头：draw.io 默认终点有箭头、起点没有。
func drawioArrow(kv map[string]string) string {
	end := kv["endArrow"] != "none"
	start := kv["startArrow"] != "" && kv["startArrow"] != "none"
	switch {
	case start && end:
		return arrowBoth
	case end:
		return arrowForward
	case start:
		return arrowBackward
	}
	return arrowNone
}

func atof(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return 0
	}
	return f
}

package docparse

import (
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// Visio（.vsdx / .vsdm）：和 Word、Excel 一样是 zip 包里一堆 XML。
//
//	visio/document.xml          样式表（线条样式里定义了箭头）
//	visio/pages/pages.xml       页面列表（名字、是不是背景页、纸张大小），按关系指向 page1.xml……
//	visio/pages/pageN.xml       <Shapes> 每个形状：文字 <Text>、单元格 <Cell N="PinX" V="..."/>、
//	                            形状数据 <Section N="Property">、组合里的子形状 <Shapes>；
//	                            <Connects> 连接线的两头粘在哪个形状上（FromCell=BeginX / EndX）
//	visio/masters/masters.xml   主控形状（模具里的“服务器”“动态连接线”……），形状没写的单元格和文字从这里继承
//
// 坐标单位是英寸、y 向上；组合里的子形状相对组合的左下角。这里换成像素（×96）、y 向下。
// 旧版二进制的 .vsd 不支持（ErrLegacyVisio），请用 Visio 另存为 .vsdx。

// ErrLegacyVisio 表示旧版 Visio 文件。
var ErrLegacyVisio = errors.New("旧版 Visio 格式（.vsd）不支持，请用 Visio 另存为 .vsdx 后再上传")

const visioPixelsPerInch = 96

type vsdCell struct {
	N string `xml:"N,attr"`
	V string `xml:"V,attr"`
}

type vsdRow struct {
	N     string    `xml:"N,attr"`
	IX    string    `xml:"IX,attr"`
	Cells []vsdCell `xml:"Cell"`
}

type vsdSection struct {
	N    string   `xml:"N,attr"`
	Rows []vsdRow `xml:"Row"`
}

type vsdText struct {
	Inner []byte `xml:",innerxml"`
}

type vsdShape struct {
	ID          string       `xml:"ID,attr"`
	Name        string       `xml:"Name,attr"`
	NameU       string       `xml:"NameU,attr"`
	Type        string       `xml:"Type,attr"`
	Master      string       `xml:"Master,attr"`
	MasterShape string       `xml:"MasterShape,attr"`
	LineStyle   string       `xml:"LineStyle,attr"`
	Cells       []vsdCell    `xml:"Cell"`
	Sections    []vsdSection `xml:"Section"`
	Text        *vsdText     `xml:"Text"`
	Shapes      []vsdShape   `xml:"Shapes>Shape"`
}

type vsdConnect struct {
	FromSheet string `xml:"FromSheet,attr"`
	FromCell  string `xml:"FromCell,attr"`
	ToSheet   string `xml:"ToSheet,attr"`
}

type vsdStyle struct {
	ID        string    `xml:"ID,attr"`
	LineStyle string    `xml:"LineStyle,attr"`
	Cells     []vsdCell `xml:"Cell"`
}

func (s *vsdShape) cell(n string) (string, bool) {
	if s == nil {
		return "", false
	}
	for _, c := range s.Cells {
		if c.N == n {
			return c.V, true
		}
	}
	return "", false
}

func (s *vsdShape) section(n string) *vsdSection {
	if s == nil {
		return nil
	}
	for i := range s.Sections {
		if s.Sections[i].N == n {
			return &s.Sections[i]
		}
	}
	return nil
}

func (r *vsdRow) cell(n string) string {
	for _, c := range r.Cells {
		if c.N == n {
			return c.V
		}
	}
	return ""
}

// visioMaster 是一个主控形状：名字和它的形状（按 ID）。
type visioMaster struct {
	Name   string
	shapes map[string]*vsdShape
	top    *vsdShape // 第一个顶层形状：实例没写 MasterShape 时继承它
}

// visioReader 是读一个 .vsdx 时的上下文。
type visioReader struct {
	pkg     *ooxmlPackage
	styles  map[string]*vsdStyle
	masters map[string]*visioMaster
}

func parseVisio(data []byte, limits Limits) (*Result, error) {
	d, err := readVisio(data, limits)
	if err != nil {
		return nil, err
	}
	return diagramResult(d)
}

// readVisio 读出 Visio 图的每一页。
func readVisio(data []byte, limits Limits) (*diagram, error) {
	pkg, err := openPackage(data, limits)
	if err != nil {
		return nil, err
	}
	if !pkg.has("visio/document.xml") {
		return nil, errors.New("不是 Visio 文件（缺少 visio/document.xml）")
	}
	r := &visioReader{pkg: pkg, styles: map[string]*vsdStyle{}, masters: map[string]*visioMaster{}}
	r.readStyles()
	r.readMasters()

	const pagesPart = "visio/pages/pages.xml"
	var list struct {
		Pages []struct {
			Name       string    `xml:"Name,attr"`
			NameU      string    `xml:"NameU,attr"`
			Background string    `xml:"Background,attr"`
			Cells      []vsdCell `xml:"PageSheet>Cell"`
			Rel        struct {
				Attrs []xml.Attr `xml:",any,attr"`
			} `xml:"Rel"`
		} `xml:"Page"`
	}
	if err := r.decode(pagesPart, &list); err != nil {
		return nil, err
	}
	rels := pkg.rels(pagesPart)
	d := &diagram{Tool: "Visio"}
	for i, pg := range list.Pages {
		name := firstNonEmpty([]string{pg.Name, pg.NameU})
		rel, ok := rels[relIDOf(pg.Rel.Attrs)]
		if !ok || !pkg.has(rel.Target) {
			continue
		}
		page := newDiagramPage(name)
		page.Background = pg.Background == "1"
		height := 0.0
		for _, c := range pg.Cells {
			if c.N == "PageHeight" {
				height = atof(c.V) * visioPixelsPerInch
			}
		}
		if err := r.readPage(rel.Target, page, height); err != nil {
			return nil, fmt.Errorf("Visio 第 %d 页（%s）读不出来：%w", i+1, name, err)
		}
		page.finish()
		d.Pages = append(d.Pages, page)
	}
	if len(d.Pages) == 0 {
		return nil, ErrEmpty
	}
	return d, nil
}

func relIDOf(attrs []xml.Attr) string {
	for _, a := range attrs {
		if a.Name.Local == "id" {
			return a.Value
		}
	}
	return ""
}

func (r *visioReader) decode(part string, v any) error {
	dec, closeFn, err := r.pkg.decoder(part)
	if err != nil {
		return err
	}
	defer closeFn()
	if err := dec.Decode(v); err != nil {
		return errors.New("Visio 文件已损坏，" + part + " 读不出来")
	}
	return nil
}

// readStyles 读样式表（只为了箭头）；读不出来时当作没有样式。
func (r *visioReader) readStyles() {
	var doc struct {
		Styles []vsdStyle `xml:"StyleSheets>StyleSheet"`
	}
	if r.decode("visio/document.xml", &doc) != nil {
		return
	}
	for i := range doc.Styles {
		r.styles[doc.Styles[i].ID] = &doc.Styles[i]
	}
}

// readMasters 读主控形状；读不出来的跳过（形状照样读，只是少了继承来的名字、尺寸和文字）。
func (r *visioReader) readMasters() {
	const mastersPart = "visio/masters/masters.xml"
	if !r.pkg.has(mastersPart) {
		return
	}
	var list struct {
		Masters []struct {
			ID    string `xml:"ID,attr"`
			Name  string `xml:"Name,attr"`
			NameU string `xml:"NameU,attr"`
			Rel   struct {
				Attrs []xml.Attr `xml:",any,attr"`
			} `xml:"Rel"`
		} `xml:"Master"`
	}
	if r.decode(mastersPart, &list) != nil {
		return
	}
	rels := r.pkg.rels(mastersPart)
	for _, m := range list.Masters {
		master := &visioMaster{Name: firstNonEmpty([]string{m.Name, m.NameU}), shapes: map[string]*vsdShape{}}
		r.masters[m.ID] = master
		rel, ok := rels[relIDOf(m.Rel.Attrs)]
		if !ok || !r.pkg.has(rel.Target) {
			continue
		}
		var contents struct {
			Shapes []vsdShape `xml:"Shapes>Shape"`
		}
		if r.decode(rel.Target, &contents) != nil {
			continue
		}
		var index func(list []vsdShape)
		index = func(list []vsdShape) {
			for i := range list {
				master.shapes[list[i].ID] = &list[i]
				index(list[i].Shapes)
			}
		}
		index(contents.Shapes)
		if len(contents.Shapes) > 0 {
			master.top = &contents.Shapes[0]
		}
	}
}

// visioShape 是一个页面形状加上它继承的主控形状。
type visioShape struct {
	*vsdShape
	master   *visioMaster
	inherits *vsdShape // 主控里对应的形状
}

func (r *visioReader) resolve(s *vsdShape, masterID string, top bool) visioShape {
	if s.Master != "" {
		masterID = s.Master
	}
	vs := visioShape{vsdShape: s, master: r.masters[masterID]}
	if vs.master != nil {
		if s.MasterShape != "" {
			vs.inherits = vs.master.shapes[s.MasterShape]
		} else if top || s.Master != "" {
			vs.inherits = vs.master.top
		}
	}
	return vs
}

// get 取单元格：先看形状本身，再看主控形状。
func (s visioShape) get(n string) (string, bool) {
	if v, ok := s.cell(n); ok {
		return v, true
	}
	return s.inherits.cell(n)
}

func (s visioShape) num(n string) (float64, bool) {
	v, ok := s.get(n)
	if !ok {
		return 0, false
	}
	return atof(v), true
}

// styleCell 顺着线条样式找单元格（箭头一般定义在“连接线”样式里）。
func (r *visioReader) styleCell(id, n string) (string, bool) {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		st := r.styles[id]
		if st == nil {
			return "", false
		}
		for _, c := range st.Cells {
			if c.N == n {
				return c.V, true
			}
		}
		if st.LineStyle == id {
			break
		}
		id = st.LineStyle
	}
	return "", false
}

// arrowCell 取箭头单元格：形状 → 主控形状 → 形状的线条样式 → 主控形状的线条样式。
func (r *visioReader) arrowCell(s visioShape, n string) (string, bool) {
	if v, ok := s.get(n); ok {
		return v, true
	}
	if v, ok := r.styleCell(s.LineStyle, n); ok {
		return v, true
	}
	if s.inherits != nil {
		return r.styleCell(s.inherits.LineStyle, n)
	}
	return "", false
}

var reNameSuffix = regexp.MustCompile(`\.\d+$`)

// typeName 是形状的说法：主控形状的名字（“服务器”“数据库”），没有主控时用形状名（去掉“.12”这种编号，“Sheet”不算）。
func (s visioShape) typeName() string {
	name := ""
	if s.master != nil {
		name = s.master.Name
	}
	if name == "" {
		name = firstNonEmpty([]string{s.Name, s.NameU})
	}
	name = strings.TrimSpace(reNameSuffix.ReplaceAllString(name, ""))
	switch strings.ToLower(name) {
	case "sheet", "rectangle", "矩形", "group", "组合":
		return ""
	}
	return name
}

// text 取形状里的文字（包括字段的值）；形状没写时用主控形状的文字。
func (s visioShape) text() string {
	t := s.Text
	if t == nil && s.inherits != nil {
		t = s.inherits.Text
	}
	if t == nil {
		return ""
	}
	return cleanLabel(innerText(t.Inner))
}

// innerText 取一段 XML 里所有的文字（<cp/> <pp/> 这些格式标记去掉，<fld> 里的字段值保留）。
func innerText(inner []byte) string {
	dec := xml.NewDecoder(strings.NewReader("<t>" + string(inner) + "</t>"))
	dec.Strict = false
	var b strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if cd, ok := tok.(xml.CharData); ok {
			b.Write(cd)
		}
	}
	return b.String()
}

// props 取形状数据：主控里的行打底，形状自己的行覆盖；名字用“标签”，没有标签用行名；空值不要。
func (s visioShape) props() []diagramProp {
	type entry struct{ label, value string }
	var order []string
	rows := map[string]*entry{}
	add := func(sec *vsdSection) {
		if sec == nil {
			return
		}
		for i := range sec.Rows {
			row := &sec.Rows[i]
			key := row.N
			if key == "" {
				key = row.IX
			}
			e := rows[key]
			if e == nil {
				e = &entry{}
				rows[key] = e
				order = append(order, key)
			}
			if l := row.cell("Label"); l != "" {
				e.label = l
			}
			if v, ok := cellValue(row, "Value"); ok {
				e.value = v
			}
		}
	}
	add(s.inherits.section("Property"))
	add(s.section("Property"))
	var out []diagramProp
	for _, key := range order {
		e := rows[key]
		value := strings.TrimSpace(e.value)
		if value == "" {
			continue
		}
		label := strings.TrimSpace(e.label)
		if label == "" {
			label = strings.TrimPrefix(key, "Prop.")
		}
		out = append(out, diagramProp{label, value})
	}
	return out
}

func cellValue(r *vsdRow, n string) (string, bool) {
	for _, c := range r.Cells {
		if c.N == n {
			return c.V, true
		}
	}
	return "", false
}

// isContainer 看形状是不是 Visio 的“容器”（User.msvStructureType = Container）。
func (s visioShape) isContainer() bool {
	for _, sec := range []*vsdSection{s.section("User"), s.inherits.section("User")} {
		if sec == nil {
			continue
		}
		for i := range sec.Rows {
			if sec.Rows[i].N == "msvStructureType" && strings.Trim(sec.Rows[i].cell("Value"), `"`) == "Container" {
				return true
			}
		}
	}
	return false
}

// is1D 看形状是不是线（有起点、终点）。
func (s visioShape) is1D() bool {
	_, begin := s.get("BeginX")
	_, end := s.get("EndX")
	return begin && end
}

// pageState 是读一页时的中间结果。
type pageState struct {
	page       *diagramPage
	alias      map[string]string // 组合里的零件 → 组合本身（连接线粘在零件上时算组合）
	connectors map[string]*diagramEdge
}

func (r *visioReader) readPage(part string, page *diagramPage, height float64) error {
	var contents struct {
		Shapes   []vsdShape   `xml:"Shapes>Shape"`
		Connects []vsdConnect `xml:"Connects>Connect"`
	}
	if err := r.decode(part, &contents); err != nil {
		return err
	}
	connectorIDs := map[string]bool{}
	for _, c := range contents.Connects {
		if c.FromCell == "BeginX" || c.FromCell == "EndX" {
			connectorIDs[c.FromSheet] = true
		}
	}
	st := &pageState{page: page, alias: map[string]string{}, connectors: map[string]*diagramEdge{}}
	r.addShapes(st, contents.Shapes, "", 0, 0, "", true, connectorIDs)

	for _, c := range contents.Connects {
		e := st.connectors[c.FromSheet]
		if e == nil {
			continue
		}
		target := c.ToSheet
		if a, ok := st.alias[target]; ok {
			target = a
		}
		switch c.FromCell {
		case "BeginX":
			e.Source = target
		case "EndX":
			e.Target = target
		}
	}
	// y 翻转：Visio 的 y 向上，页面高度没写时按最高的形状算
	if height <= 0 {
		for _, n := range page.Nodes {
			height = math.Max(height, n.Y+n.H)
		}
		for _, e := range page.Edges {
			for _, p := range []*diagramPoint{e.SourcePoint, e.TargetPoint} {
				if p != nil {
					height = math.Max(height, p.Y)
				}
			}
		}
	}
	for _, n := range page.Nodes {
		n.Y = height - (n.Y + n.H)
	}
	for _, e := range page.Edges {
		for _, p := range []*diagramPoint{e.SourcePoint, e.TargetPoint} {
			if p != nil {
				p.Y = height - p.Y
			}
		}
		e.pointForward()
	}
	return nil
}

// addShapes 把一组形状加进页面。ox、oy 是所在组合的左下角（页面坐标，y 向上）。
func (r *visioReader) addShapes(st *pageState, shapes []vsdShape, parent string, ox, oy float64, masterID string, top bool, connectorIDs map[string]bool) {
	for i := range shapes {
		s := r.resolve(&shapes[i], masterID, top)
		childMaster := masterID
		if s.Master != "" {
			childMaster = s.Master
		}
		if connectorIDs[s.ID] || (s.is1D() && len(s.Shapes) == 0) {
			st.page.Edges = append(st.page.Edges, r.connector(st, s, ox, oy))
			continue
		}
		w, _ := s.num("Width")
		h, _ := s.num("Height")
		pinX, _ := s.num("PinX")
		pinY, _ := s.num("PinY")
		locX, ok := s.num("LocPinX")
		if !ok {
			locX = w / 2
		}
		locY, ok := s.num("LocPinY")
		if !ok {
			locY = h / 2
		}
		left, bottom := ox+(pinX-locX), oy+(pinY-locY)
		n := &diagramNode{
			ID: s.ID, Label: s.text(), Type: s.typeName(), Shape: visioDrawShape(s.typeName()), Parent: parent,
			Props: s.props(), X: left * visioPixelsPerInch, Y: bottom * visioPixelsPerInch,
			W: w * visioPixelsPerInch, H: h * visioPixelsPerInch,
		}
		n.Container = s.isContainer() // Visio 容器不是组合：成员在 finish 里按位置判断
		if len(s.Shapes) == 0 {
			st.page.addNode(n)
			continue
		}
		// 组合：零件里有文字或数据时，零件单独列出（组合有文字就当容器，没文字就不出现）；
		// 否则整个组合算一个节点（模具里的服务器、数据库图标多半是几个零件拼的，文字在组合上）。
		if meaningfulShapes(r, shapes[i].Shapes, childMaster) {
			childParent := parent
			if n.Label != "" || n.Container {
				n.Container = true
				st.page.addNode(n)
				childParent = n.ID
			}
			r.addShapes(st, shapes[i].Shapes, childParent, left, bottom, childMaster, false, connectorIDs)
			continue
		}
		st.page.addNode(n)
		var alias func(list []vsdShape)
		alias = func(list []vsdShape) {
			for j := range list {
				st.alias[list[j].ID] = n.ID
				alias(list[j].Shapes)
			}
		}
		alias(shapes[i].Shapes)
	}
}

// meaningfulShapes 判断组合的零件里有没有带文字或形状数据的（有的话零件要单独列出）。
func meaningfulShapes(r *visioReader, shapes []vsdShape, masterID string) bool {
	for i := range shapes {
		s := r.resolve(&shapes[i], masterID, false)
		if s.is1D() {
			continue
		}
		if s.text() != "" || len(s.props()) > 0 || meaningfulShapes(r, shapes[i].Shapes, masterID) {
			return true
		}
	}
	return false
}

// connector 把一条线变成连线：两头先记下位置（没粘到形状时简图画到这里），粘在哪个形状上等读完 Connects 再填。
func (r *visioReader) connector(st *pageState, s visioShape, ox, oy float64) *diagramEdge {
	bx, _ := s.num("BeginX")
	by, _ := s.num("BeginY")
	ex, _ := s.num("EndX")
	ey, _ := s.num("EndY")
	e := &diagramEdge{
		ID:          s.ID,
		Label:       s.text(),
		SourcePoint: &diagramPoint{(ox + bx) * visioPixelsPerInch, (oy + by) * visioPixelsPerInch},
		TargetPoint: &diagramPoint{(ox + ex) * visioPixelsPerInch, (oy + ey) * visioPixelsPerInch},
	}
	begin, beginKnown := r.arrowCell(s, "BeginArrow")
	end, endKnown := r.arrowCell(s, "EndArrow")
	hasBegin := beginKnown && begin != "" && begin != "0"
	hasEnd := endKnown && end != "" && end != "0"
	switch {
	case hasBegin && hasEnd:
		e.Arrow = arrowBoth
	case hasEnd:
		e.Arrow = arrowForward
	case hasBegin:
		e.Arrow = arrowBackward
	default:
		e.Arrow = arrowNone
	}
	st.connectors[s.ID] = e
	return e
}

// visioDrawShape 按主控形状的名字猜简图里怎么画（只影响简图）。
func visioDrawShape(typ string) string {
	lower := strings.ToLower(typ)
	switch {
	case strings.Contains(lower, "database") || strings.Contains(typ, "数据库") || strings.Contains(lower, "cylinder") || strings.Contains(typ, "圆柱"):
		return "cylinder"
	case strings.Contains(lower, "decision") || strings.Contains(lower, "diamond") || strings.Contains(typ, "判定") || strings.Contains(typ, "菱形"):
		return "rhombus"
	case strings.Contains(lower, "ellipse") || strings.Contains(lower, "circle") || strings.Contains(typ, "椭圆") || strings.Contains(typ, "圆形"):
		return "ellipse"
	}
	return "rect"
}

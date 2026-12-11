package docparse

import (
	"bytes"
	"compress/flate"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"html"
	"image"
	"image/png"
	"net/url"
	"strings"
	"testing"
)

// drawioPage1 是一页网络拓扑：VPC 容器里两台主机，外面一个负载均衡，几条连线，一个文字框、一个装饰色块、一个没文字的分组。
const drawioPage1 = `<mxGraphModel dx="1000" dy="600"><root>
  <mxCell id="0"/>
  <mxCell id="1" parent="0"/>
  <mxCell id="vpc" value="VPC-A" style="swimlane;whiteSpace=wrap;html=1;" vertex="1" parent="1">
    <mxGeometry x="200" y="40" width="400" height="300" as="geometry"/>
  </mxCell>
  <mxCell id="web" value="&lt;div&gt;web-01&lt;/div&gt;&lt;div&gt;10.0.0.11&lt;/div&gt;" style="rounded=1;whiteSpace=wrap;html=1;" vertex="1" parent="vpc">
    <mxGeometry x="40" y="60" width="120" height="60" as="geometry"/>
  </mxCell>
  <object label="db-01" ip="10.0.0.21" owner="DBA 王强" id="db">
    <mxCell style="shape=cylinder3;whiteSpace=wrap;html=1;" vertex="1" parent="vpc">
      <mxGeometry x="240" y="180" width="80" height="90" as="geometry"/>
    </mxCell>
  </object>
  <mxCell id="lb" value="LB &amp;amp; WAF" style="ellipse;whiteSpace=wrap;html=1;" vertex="1" parent="1">
    <mxGeometry x="20" y="100" width="100" height="60" as="geometry"/>
  </mxCell>
  <mxCell id="e1" value="HTTPS&lt;br&gt;443" style="edgeStyle=orthogonalEdgeStyle;html=1;" edge="1" parent="1" source="lb" target="web">
    <mxGeometry relative="1" as="geometry"><Array as="points"><mxPoint x="160" y="130"/></Array></mxGeometry>
  </mxCell>
  <mxCell id="e2" style="html=1;" edge="1" parent="vpc" source="web" target="db">
    <mxGeometry relative="1" as="geometry"/>
  </mxCell>
  <mxCell id="e2l" value="JDBC 3306" style="edgeLabel;html=1;" vertex="1" connectable="0" parent="e2">
    <mxGeometry x="-0.1" relative="1" as="geometry"/>
  </mxCell>
  <mxCell id="e3" style="endArrow=none;html=1;" edge="1" parent="1" source="lb" target="mon">
    <mxGeometry relative="1" as="geometry"/>
  </mxCell>
  <mxCell id="mon" value="" style="shape=mxgraph.aws4.resourceIcon;resIcon=mxgraph.aws4.cloudwatch;" vertex="1" parent="1">
    <mxGeometry x="20" y="300" width="60" height="60" as="geometry"/>
  </mxCell>
  <mxCell id="e4" style="endArrow=none;startArrow=classic;html=1;" edge="1" parent="1" source="mon" target="grp-a">
    <mxGeometry relative="1" as="geometry"/>
  </mxCell>
  <mxCell id="loose" style="html=1;" edge="1" parent="1">
    <mxGeometry relative="1" as="geometry"><mxPoint x="10" y="10" as="sourcePoint"/><mxPoint x="50" y="10" as="targetPoint"/></mxGeometry>
  </mxCell>
  <mxCell id="title" value="生产环境网络图 v2" style="text;html=1;" vertex="1" parent="1">
    <mxGeometry x="20" y="0" width="200" height="30" as="geometry"/>
  </mxCell>
  <mxCell id="deco" value="" style="rounded=0;fillColor=#eeeeee;" vertex="1" parent="1">
    <mxGeometry x="700" y="0" width="50" height="50" as="geometry"/>
  </mxCell>
  <mxCell id="grp" value="" style="group" vertex="1" connectable="0" parent="1">
    <mxGeometry x="700" y="200" width="200" height="60" as="geometry"/>
  </mxCell>
  <mxCell id="grp-a" value="cache-01" style="rounded=0;html=1;" vertex="1" parent="grp">
    <mxGeometry width="80" height="60" as="geometry"/>
  </mxCell>
  <mxCell id="grp-b" value="cache-02" style="rounded=0;html=1;" vertex="1" parent="grp">
    <mxGeometry x="120" width="80" height="60" as="geometry"/>
  </mxCell>
</root></mxGraphModel>`

const drawioPage2 = `<mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/>
  <mxCell id="a" value="开始" style="ellipse;" vertex="1" parent="1"><mxGeometry x="0" y="0" width="80" height="40" as="geometry"/></mxCell>
  <mxCell id="b" value="磁盘超过 90%？" style="rhombus;" vertex="1" parent="1"><mxGeometry x="0" y="100" width="120" height="80" as="geometry"/></mxCell>
  <mxCell id="c" edge="1" parent="1" source="a" target="b"><mxGeometry relative="1" as="geometry"/></mxCell>
</root></mxGraphModel>`

// compressDrawio 按 draw.io 老版本的方式压缩一页：encodeURIComponent → deflate → base64。
func compressDrawio(t *testing.T, xmlText string) string {
	t.Helper()
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(strings.ReplaceAll(url.QueryEscape(xmlText), "+", "%20")))
	w.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func drawioFile(t *testing.T) string {
	return `<mxfile host="app.diagrams.net"><diagram id="p1" name="网络拓扑">` + drawioPage1 +
		`</diagram><diagram id="p2" name="磁盘满处理流程">` + compressDrawio(t, drawioPage2) + `</diagram></mxfile>`
}

func TestParseDrawio(t *testing.T) {
	res, err := Parse("网络拓扑.drawio", []byte(drawioFile(t)), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindDrawio || res.Format != FormatMarkdown || !IsBinaryKind(res.Kind) {
		t.Fatalf("类型不对：%+v", res)
	}
	c := res.Content
	t.Log(c)
	mustContain(t, c,
		"<!-- @loc page=1 -->", "## 第 1 页：网络拓扑", "draw.io 图，",
		"- **VPC-A**（容器，里面 2 个框）",
		"- **web-01 / 10.0.0.11**（在“VPC-A”里）",
		"- **db-01**（圆柱；在“VPC-A”里） ip：10.0.0.21；owner：DBA 王强",
		"- **LB & WAF**（椭圆）",
		"- **未命名节点 1（aws4.cloudwatch）**",
		"- **cache-01**", "- **cache-02**",
		"- LB & WAF → web-01 / 10.0.0.11：HTTPS / 443",
		"- web-01 / 10.0.0.11 → db-01：JDBC 3306",
		"- LB & WAF — 未命名节点 1（aws4.cloudwatch）",
		"- cache-01 → 未命名节点 1（aws4.cloudwatch）", // 只有起点有箭头：掉头写成 →
		"### 其它文字", "- 生产环境网络图 v2",
		"<!-- @loc page=2 -->", "## 第 2 页：磁盘满处理流程", "- 开始 → 磁盘超过 90%？", "**磁盘超过 90%？**（菱形）",
	)
	for _, bad := range []string{"deco", "没连到节点", "cache-01**（在"} {
		if strings.Contains(c, bad) {
			t.Errorf("不该出现 %q（装饰色块、两头都没连的线、没文字的分组不列）", bad)
		}
	}
	// 每页按位置标记切开，引用时能跳到那一页
	if loc, ok := ParseMarker("<!-- @loc page=2 -->"); !ok || loc.Label() != "第 2 页" {
		t.Errorf("位置标记：%+v", loc)
	}
}

func TestDrawioSketch(t *testing.T) {
	view, err := ReadDiagramView(KindDrawio, []byte(drawioFile(t)), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Pages) != 2 || view.Pages[0] != "网络拓扑" || view.Page != 1 || view.Edges != 4 {
		t.Fatalf("简图信息：%+v", view)
	}
	svg := view.SVG
	mustContain(t, svg, `<svg xmlns="http://www.w3.org/2000/svg"`, "LB &amp; WAF", "web-01", "JDBC 3306", "marker-end", "stroke-dasharray")
	if strings.Contains(svg, "<script") || strings.Contains(svg, "LB & WAF") {
		t.Error("文字要转义")
	}
	// web-01 的绝对位置 = VPC 的位置 + 自己的相对位置
	mustContain(t, svg, `x="240" y="100" width="120" height="60"`)
	if view2, err := ReadDiagramView(KindDrawio, []byte(drawioFile(t)), 9); err != nil || view2.Page != 1 {
		t.Errorf("超出范围应该回到第 1 页：%+v %v", view2, err)
	}
	if _, err := ReadDiagramView(KindPDF, nil, 1); err == nil {
		t.Error("不是图的类型应该报错")
	}
}

// pngWithText 生成一张小 PNG，在 IEND 前面插一个文字块。
func pngWithText(t *testing.T, key, value string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	iend := bytes.LastIndex(data, []byte("IEND")) - 4
	payload := append([]byte(key+"\x00"), value...)
	chunk := make([]byte, 8, 12+len(payload))
	binary.BigEndian.PutUint32(chunk, uint32(len(payload)))
	copy(chunk[4:], "tEXt")
	chunk = append(chunk, payload...)
	crc := crc32.ChecksumIEEE(chunk[4:])
	chunk = binary.BigEndian.AppendUint32(chunk, crc)
	return append(append(append([]byte{}, data[:iend]...), chunk...), data[iend:]...)
}

func TestDrawioPNGAndSVG(t *testing.T) {
	file := drawioFile(t)
	pngData := pngWithText(t, "mxfile", url.PathEscape(file))
	if IsImage("网络拓扑.drawio.png", pngData) {
		t.Error("带图数据的 PNG 不应该当图片交给图片模型")
	}
	res, err := Parse("网络拓扑.drawio.png", pngData, Limits{}) // 没配置图片理解模型也能读
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindDrawio || res.MIME != "image/png" {
		t.Fatalf("PNG：%+v", res)
	}
	mustContain(t, res.Content, "- web-01 / 10.0.0.11 → db-01：JDBC 3306")

	// 普通 PNG 照旧是图片
	plain := pngWithText(t, "Software", "x")
	if !IsImage("a.png", plain) {
		t.Error("普通 PNG 应该还是图片")
	}
	if _, err := Parse("a.png", plain, Limits{}); !errors.Is(err, ErrImage) {
		t.Errorf("没配置图片理解模型时普通图片应该拒绝：%v", err)
	}

	svg := `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" content="` + html.EscapeString(file) + `"><rect/></svg>`
	res, err = Parse("网络拓扑.drawio.svg", []byte(svg), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindDrawio {
		t.Fatalf("SVG：%+v", res)
	}
	mustContain(t, res.Content, "## 第 2 页：磁盘满处理流程")
	if _, err := Parse("icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`), Limits{}); !errors.Is(err, ErrImageFormat) {
		t.Errorf("普通 SVG 照旧不支持：%v", err)
	}
}

func TestDetectDiagram(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		kind string
		err  error
	}{
		{"a.drawio", []byte(drawioFile(t)), KindDrawio, nil},
		{"a.dio", []byte("<mxfile><diagram/></mxfile>"), KindDrawio, nil},
		{"export.xml", []byte(`<?xml version="1.0"?><mxfile><diagram name="x"></diagram></mxfile>`), KindDrawio, nil},
		{"config.xml", []byte(`<config><a/></config>`), KindCode, nil},
		{"old.vsd", append(append([]byte{}, magicOLE...), make([]byte, 64)...), "", ErrLegacyVisio},
		{"a.vsdx", zipOf(t, map[string]string{"visio/document.xml": "<VisioDocument/>"}), KindVisio, nil},
	}
	for _, c := range cases {
		kind, err := Detect(c.name, c.data)
		if kind != c.kind || (c.err != nil && !errors.Is(err, c.err)) || (c.err == nil && err != nil) {
			t.Errorf("%s：得到 %q %v，应为 %q %v", c.name, kind, err, c.kind, c.err)
		}
	}
	if _, err := Parse("bad.drawio", []byte("hello"), Limits{}); err == nil {
		t.Error("不是 draw.io 内容应该报错")
	}
}

// visioFiles 是一个最小的 .vsdx：一个容器“VPC-A”，里面两台服务器（模具里的组合形状，文字和形状数据在组合上），
// 外面一个 LB，两条动态连接线（箭头来自“连接线”样式），其中一条粘在服务器组合的零件上。
func visioFiles() map[string]string {
	rels := func(items ...string) string {
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
		for i, target := range items {
			b.WriteString(`<Relationship Id="rId` + string(rune('1'+i)) + `" Type="x" Target="` + target + `"/>`)
		}
		b.WriteString(`</Relationships>`)
		return b.String()
	}
	const ns = `xmlns="http://schemas.microsoft.com/office/visio/2012/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	server := func(id, x, text, ip, partID string) string {
		return `<Shape ID="` + id + `" Type="Group" Master="2">
  <Cell N="PinX" V="` + x + `"/><Cell N="PinY" V="4"/>
  <Section N="Property"><Row N="IP"><Cell N="Value" V="` + ip + `"/></Row></Section>
  <Text><cp IX="0"/>` + text + `</Text>
  <Shapes><Shape ID="` + partID + `" MasterShape="11"/><Shape ID="` + partID + `0" MasterShape="12"/></Shapes>
</Shape>`
	}
	return map[string]string{
		"visio/document.xml": `<?xml version="1.0"?><VisioDocument ` + ns + `><StyleSheets>
  <StyleSheet ID="0" NameU="No Style"><Cell N="EndArrow" V="0"/><Cell N="BeginArrow" V="0"/></StyleSheet>
  <StyleSheet ID="3" NameU="Connector" LineStyle="0"><Cell N="EndArrow" V="13"/></StyleSheet>
</StyleSheets></VisioDocument>`,
		"visio/pages/pages.xml": `<?xml version="1.0"?><Pages ` + ns + `>
  <Page ID="0" NameU="Page-1" Name="生产网络"><PageSheet><Cell N="PageWidth" V="11"/><Cell N="PageHeight" V="8.5"/></PageSheet><Rel r:id="rId1"/></Page>
  <Page ID="4" NameU="Background-1" Name="背景" Background="1"><Rel r:id="rId2"/></Page>
</Pages>`,
		"visio/pages/_rels/pages.xml.rels": rels("page1.xml", "page2.xml"),
		"visio/pages/page1.xml": `<?xml version="1.0"?><PageContents ` + ns + `><Shapes>
  <Shape ID="1" Master="4"><Cell N="PinX" V="5"/><Cell N="PinY" V="4"/><Cell N="Width" V="6"/><Cell N="Height" V="4"/>
    <Section N="User"><Row N="msvStructureType"><Cell N="Value" V="Container"/></Row></Section><Text>VPC-A</Text></Shape>
  ` + server("2", "3.5", "web-01", "10.0.0.11", "21") + `
  ` + server("3", "6.5", "db-01", "10.0.0.21", "31") + `
  <Shape ID="5"><Cell N="PinX" V="1"/><Cell N="PinY" V="7.5"/><Cell N="Width" V="1"/><Cell N="Height" V="0.5"/><Text>LB<pp IX="0"/>
入口</Text></Shape>
  <Shape ID="6" Master="5" LineStyle="3"><Cell N="BeginX" V="1"/><Cell N="BeginY" V="7.25"/><Cell N="EndX" V="3.5"/><Cell N="EndY" V="4.5"/></Shape>
  <Shape ID="7" Master="5" LineStyle="3"><Cell N="BeginX" V="4"/><Cell N="BeginY" V="4"/><Cell N="EndX" V="6"/><Cell N="EndY" V="4"/><Cell N="BeginArrow" V="4"/><Text>JDBC 3306</Text></Shape>
  <Shape ID="8"><Cell N="BeginX" V="9"/><Cell N="BeginY" V="1"/><Cell N="EndX" V="10"/><Cell N="EndY" V="1"/></Shape>
</Shapes><Connects>
  <Connect FromSheet="6" FromCell="BeginX" ToSheet="5" ToCell="PinX"/>
  <Connect FromSheet="6" FromCell="EndX" ToSheet="21" ToCell="Connections.X1"/>
  <Connect FromSheet="7" FromCell="BeginX" ToSheet="2" ToCell="PinX"/>
  <Connect FromSheet="7" FromCell="EndX" ToSheet="3" ToCell="PinX"/>
</Connects></PageContents>`,
		"visio/pages/page2.xml": `<?xml version="1.0"?><PageContents ` + ns + `><Shapes>
  <Shape ID="1"><Cell N="PinX" V="10"/><Cell N="PinY" V="0.5"/><Cell N="Width" V="2"/><Cell N="Height" V="0.4"/><Text>机密 · 运维部</Text></Shape>
</Shapes></PageContents>`,
		"visio/masters/masters.xml": `<?xml version="1.0"?><Masters ` + ns + `>
  <Master ID="2" NameU="Server" Name="服务器"><Rel r:id="rId1"/></Master>
  <Master ID="4" NameU="Container 1" Name="容器 1"><Rel r:id="rId2"/></Master>
  <Master ID="5" NameU="Dynamic connector" Name="动态连接线"><Rel r:id="rId3"/></Master>
</Masters>`,
		"visio/masters/_rels/masters.xml.rels": rels("master1.xml", "master2.xml", "master3.xml"),
		"visio/masters/master1.xml": `<?xml version="1.0"?><MasterContents ` + ns + `><Shapes>
  <Shape ID="10" Type="Group"><Cell N="Width" V="1"/><Cell N="Height" V="1"/><Cell N="LocPinX" V="0.5"/><Cell N="LocPinY" V="0.5"/>
    <Section N="Property"><Row N="IP"><Cell N="Label" V="IP 地址"/><Cell N="Value" V=""/></Row><Row N="Owner"><Cell N="Label" V="负责人"/><Cell N="Value" V="运维组"/></Row></Section>
    <Shapes><Shape ID="11"><Cell N="PinX" V="0.5"/><Cell N="PinY" V="0.5"/><Cell N="Width" V="1"/><Cell N="Height" V="1"/></Shape>
    <Shape ID="12"><Cell N="PinX" V="0.5"/><Cell N="PinY" V="0.2"/><Cell N="Width" V="0.8"/><Cell N="Height" V="0.1"/></Shape></Shapes>
  </Shape></Shapes></MasterContents>`,
		"visio/masters/master2.xml": `<?xml version="1.0"?><MasterContents ` + ns + `><Shapes><Shape ID="1"><Cell N="Width" V="3"/><Cell N="Height" V="2"/></Shape></Shapes></MasterContents>`,
		"visio/masters/master3.xml": `<?xml version="1.0"?><MasterContents ` + ns + `><Shapes><Shape ID="1" LineStyle="3"><Cell N="BeginX" V="0"/><Cell N="EndX" V="1"/></Shape></Shapes></MasterContents>`,
	}
}

func TestParseVisio(t *testing.T) {
	data := zipOf(t, visioFiles())
	res, err := Parse("生产网络.vsdx", data, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindVisio || res.MIME != "application/vnd.ms-visio.drawing.main+xml" {
		t.Fatalf("类型不对：%+v", res)
	}
	c := res.Content
	t.Log(c)
	mustContain(t, c,
		"## 第 1 页：生产网络", "Visio 图，4 个节点、2 条连线",
		"- **VPC-A**（容器，里面 2 个框）",
		"- **web-01**（服务器；在“VPC-A”里） IP 地址：10.0.0.11；负责人：运维组",
		"- **db-01**（服务器；在“VPC-A”里） IP 地址：10.0.0.21",
		"- **LB / 入口**",
		"- LB / 入口 → web-01",         // 粘在服务器零件上的线算到服务器上；箭头来自“连接线”样式
		"- web-01 ↔ db-01：JDBC 3306", // 自己写了起点箭头
		"## 第 2 页：背景（背景页）", "- **机密 · 运维部**",
	)
	if strings.Contains(c, "没连到节点") {
		t.Error("两头都没粘、也没文字的线不列")
	}
	view, err := ReadDiagramView(KindVisio, data, 1)
	if err != nil {
		t.Fatal(err)
	}
	// LB：PinX 1、PinY 7.5、宽 1、高 0.5 英寸，页面高 8.5 → 左上角 (0.5, 0.75) 英寸 = (48, 72) 像素
	mustContain(t, view.SVG, `x="48" y="72" width="96" height="48"`, "web-01", "JDBC 3306")
	if view.Pages[1] != "背景" {
		t.Errorf("页名：%v", view.Pages)
	}
}

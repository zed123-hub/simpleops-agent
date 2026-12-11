package docparse

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
)

// 测试用的 Office / PDF 文件在 testdata 里，由 testdata/gen_fixtures.py 生成（PDF 是用 LibreOffice 把 docx 转出来的）。

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustContain(t *testing.T, content string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(content, p) {
			t.Errorf("结果里应该有 %q，实际：\n%s", p, content)
		}
	}
}

// 上传的文字可能是 GB18030（Windows 记事本的默认编码）：要能解码，换行统一成 \n；二进制内容报错。
func TestDecodeTextGB18030(t *testing.T) {
	gbk, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("磁盘满了\r\n清理日志"))
	text, err := DecodeText(gbk)
	if err != nil || text != "磁盘满了\n清理日志" {
		t.Fatalf("GB18030 文本应该能解码：%q %v", text, err)
	}
	if _, err := DecodeText([]byte{0x89, 'P', 'N', 'G', 0, 0, 0xff, 0xfe, 0x00}); err == nil {
		t.Fatal("二进制文件应该报错")
	}
}

func TestDetect(t *testing.T) {
	gbk, _ := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte("磁盘满了怎么办"))
	notOOXML := zipOf(t, map[string]string{"a.txt": "hello"})
	cases := []struct {
		name string
		data []byte
		kind string
		err  string // 错误里应该有的字
	}{
		{"说明.md", []byte("# 标题"), KindMarkdown, ""},
		{"记事.txt", gbk, KindMarkdown, ""},
		{"hosts.csv", []byte("a,b\n1,2"), KindCSV, ""},
		{"deploy.sh", []byte("#!/bin/bash\necho hi"), KindCode, ""},
		{"my.cnf", []byte("[mysqld]\nport=3306"), KindCode, ""},
		{"README", []byte("plain text"), KindCode, ""},
		{"值班手册.docx", fixture(t, "handbook.docx"), KindDocx, ""},
		{"容量.xlsx", fixture(t, "capacity.xlsx"), KindXlsx, ""},
		{"拓扑.pptx", fixture(t, "topology.pptx"), KindPptx, ""},
		{"手册.pdf", fixture(t, "handbook.pdf"), KindPDF, ""},
		{"假文档.docx", fixture(t, "handbook.pdf"), "", "扩展名和内容对不上"},
		{"假文档.pdf", fixture(t, "handbook.docx"), "", "扩展名和内容对不上"},
		{"压缩包.docx", notOOXML, "", "zip 压缩包"},
		{"文字.docx", []byte("only text"), "", "扩展名和内容对不上"},
		{"旧版.doc", []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1, 0, 0}, "", "另存为"},
		{"截图.png", []byte("\x89PNG\r\n\x1a\n...."), "", "图片理解模型"},
		{"程序.txt", []byte("MZ\x90\x00\x03"), "", "不支持的文件类型"},
		{"二进制.dat", []byte("abc\x00def"), "", "不支持的文件类型"},
	}
	for _, c := range cases {
		kind, err := Detect(c.name, c.data)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s：应该报错（含“%s”），实际 kind=%q err=%v", c.name, c.err, kind, err)
			}
			continue
		}
		if err != nil || kind != c.kind {
			t.Errorf("%s：应该是 %s，实际 %q（%v）", c.name, c.kind, kind, err)
		}
	}
}

func TestParseDocx(t *testing.T) {
	res, err := Parse("值班手册.docx", fixture(t, "handbook.docx"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != KindDocx || res.Format != FormatMarkdown {
		t.Fatalf("类型不对：%+v", res)
	}
	mustContain(t, res.Content,
		"# 值班手册\n", "## 1 磁盘满处理\n", "### 1.1 常用命令\n",
		"1. 登录主机执行 du -sh /var/*\n2. 清理 7 天前的日志\n\n",
		"| 命令 | 作用 | 风险 |", "| journalctl --vacuum-time=7d | 清日志 | 低 |",
		"数据库负责人：张三")
}

func TestParseXlsx(t *testing.T) {
	res, err := Parse("容量.xlsx", fixture(t, "capacity.xlsx"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Content,
		"## 工作表：容量表\n", `<!-- @loc sheet="容量表" range="A2:`, "| web001 | 10.0.0.1 | 4 | 8 | 0.305 |",
		"| web120 |", "## 工作表：说明", "本表每周一更新")
	// 每块都重复表头
	if n := strings.Count(res.Content, "| 主机 | IP |"); n < 3 {
		t.Errorf("120 行应该分成多块、每块重复表头，实际表头出现 %d 次", n)
	}
	// 位置标记能解析，范围从第 2 行开始
	for _, line := range strings.Split(res.Content, "\n") {
		if loc, ok := ParseMarker(line); ok {
			if loc.Sheet == "" || !strings.HasPrefix(loc.Range, "A") {
				t.Errorf("位置标记不对：%q → %+v", line, loc)
			}
		}
	}
}

func TestParseXlsxRowLimit(t *testing.T) {
	res, err := Parse("容量.xlsx", fixture(t, "capacity.xlsx"), Limits{MaxSheetRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(res.Warnings, ""), "只导入了前 10 行") {
		t.Errorf("应该提示只导入了前 10 行：%v", res.Warnings)
	}
	if strings.Contains(res.Content, "web020") {
		t.Error("超过行数上限的行不应该导入")
	}
}

func TestParsePptx(t *testing.T) {
	res, err := Parse("拓扑.pptx", fixture(t, "topology.pptx"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Content,
		"<!-- @loc slide=1 -->\n## 第 1 张：网络拓扑", "<!-- @loc slide=2 -->\n## 第 2 张：核心交换机",
		"- 两台核心交换机做堆叠", "> 备注：讲到这里要提醒：堆叠线不能拔。",
		"<!-- @loc slide=3 -->", "| 10.0.0.0/24 | Web |")
}

func TestParsePDF(t *testing.T) {
	res, err := Parse("手册.pdf", fixture(t, "handbook.pdf"), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Content,
		"<!-- @loc page=1 -->", "# 值班手册", "磁盘满处理",
		"当 /var 使用率超过 90% 时，先确认是哪个目录占用最多。", "1. 登录主机执行 du -sh /var/*",
		"数据库负责人：张三，电话 13800000000。")
}

func TestParseCode(t *testing.T) {
	src := "#!/bin/bash\nset -e\necho ok\n"
	res, err := Parse("deploy.sh", []byte(src), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Format != FormatCode || res.Language != "bash" || res.Content != src {
		t.Fatalf("代码应该原样保留并认出语言：%+v", res)
	}
	for name, lang := range map[string]string{"Dockerfile": "dockerfile", "app.PY": "python", "x.yaml": "yaml", "a.unknown": ""} {
		if got := LanguageOf(name); got != lang {
			t.Errorf("LanguageOf(%q) = %q，应该是 %q", name, got, lang)
		}
	}
}

func TestParseCSV(t *testing.T) {
	var b strings.Builder
	b.WriteString("主机,IP\n")
	for i := 1; i <= 120; i++ {
		fmt.Fprintf(&b, "web%03d,10.0.0.%d\n", i, i)
	}
	res, err := Parse("hosts.csv", []byte(b.String()), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Content, "<!-- @loc rows=2-21 -->\n| 主机 | IP |", "<!-- @loc rows=22-41 -->", "<!-- @loc rows=102-121 -->", "| web120 | 10.0.0.120 |")
}

func TestParseTruncates(t *testing.T) {
	text := strings.Repeat("一行文字\n", 1000)
	res, err := Parse("big.txt", []byte(text), Limits{MaxContentBytes: 1 << 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) > 1<<10 || !strings.HasSuffix(res.Content, "一行文字") || len(res.Warnings) == 0 {
		t.Errorf("应该在行尾截断并提示：len=%d warnings=%v", len(res.Content), res.Warnings)
	}
}

func TestZipBombRejected(t *testing.T) {
	huge := strings.Repeat(" ", 2<<20)
	data := zipOf(t, map[string]string{
		"[Content_Types].xml": "<Types/>",
		"word/document.xml":   `<w:document xmlns:w="w"><w:body>` + huge + `</w:body></w:document>`,
	})
	_, err := Parse("炸弹.docx", data, Limits{MaxUnzipBytes: 1 << 20})
	if err == nil || !strings.Contains(err.Error(), "压缩炸弹") {
		t.Fatalf("解压后超过上限应该拒绝，实际：%v", err)
	}
}

func TestEmptyFile(t *testing.T) {
	if _, err := Parse("空.txt", []byte("   \n"), Limits{}); !errors.Is(err, ErrEmpty) {
		t.Fatalf("空文件应该报 ErrEmpty，实际：%v", err)
	}
}

func TestLocator(t *testing.T) {
	cases := []struct {
		loc   Locator
		str   string
		label string
	}{
		{Locator{Page: 3}, "page=3", "第 3 页"},
		{Locator{Slide: 7}, "slide=7", "第 7 张幻灯片"},
		{Locator{Sheet: `容量 "表"`, Range: "A2:E51"}, `sheet="容量 \"表\"" range="A2:E51"`, `容量 "表"!A2:E51`},
		{Locator{Rows: "2-51"}, "rows=2-51", "第 2–51 行"},
		{Locator{}, "", ""},
	}
	for _, c := range cases {
		if got := c.loc.String(); got != c.str {
			t.Errorf("String() = %q，应该是 %q", got, c.str)
		}
		if got := c.loc.Label(); got != c.label {
			t.Errorf("Label() = %q，应该是 %q", got, c.label)
		}
		back, err := ParseLocator(c.str)
		if err != nil || back != c.loc {
			t.Errorf("ParseLocator(%q) = %+v, %v", c.str, back, err)
		}
		if !c.loc.IsZero() {
			if back, ok := ParseMarker("  " + c.loc.Marker() + " "); !ok || back != c.loc {
				t.Errorf("ParseMarker(%q) = %+v, %v", c.loc.Marker(), back, ok)
			}
		}
	}
	if _, ok := ParseMarker("<!-- 普通注释 -->"); ok {
		t.Error("普通注释不是位置标记")
	}
}

func TestReadSheetView(t *testing.T) {
	data := fixture(t, "capacity.xlsx")
	view, err := ReadSheetView(data, "", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if view.Sheet != "容量表" || len(view.Sheets) != 2 || len(view.Rows) != 10 || !view.MoreRows || view.Columns != 6 || len(view.ColWidths) != 6 {
		t.Fatalf("预览不对：sheet=%s sheets=%d rows=%d more=%v cols=%d widths=%d",
			view.Sheet, len(view.Sheets), len(view.Rows), view.MoreRows, view.Columns, len(view.ColWidths))
	}
	if view.Rows[0].Cells[0].Value != "主机" || view.Rows[1].Cells[1].Value != "10.0.0.1" {
		t.Errorf("单元格不对：%+v", view.Rows[:2])
	}
	view, err = ReadSheetView(data, "容量表", 115, 100)
	if err != nil || view.FirstRow != 115 || len(view.Rows) != 7 || view.MoreRows {
		t.Fatalf("从第 115 行读：%+v %v", view, err)
	}
	if _, err := ReadSheetView(data, "不存在", 1, 10); err == nil {
		t.Error("不存在的工作表应该报错")
	}
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(body))
	}
	w.Close()
	return buf.Bytes()
}

// 表头上面有一行标题（Excel 里常见的合并单元格“××清单”）：标题写在表格上面，下一行才是表头，每块都重复真正的表头。
func TestTableCaptionRow(t *testing.T) {
	var b strings.Builder
	b.WriteString("主机清单（12 月巡检）,,\n主机,IP,磁盘\n")
	for i := 1; i <= 80; i++ {
		fmt.Fprintf(&b, "web%03d,10.0.0.%d,%d%%\n", i, i, 30+i%50)
	}
	res, err := Parse("hosts.csv", []byte(b.String()), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, res.Content, "<!-- @loc rows=3-22 -->\n**主机清单（12 月巡检）**\n\n| 主机 | IP | 磁盘 |", "<!-- @loc rows=63-82 -->\n| 主机 | IP | 磁盘 |")
	if strings.Count(res.Content, "主机清单（12 月巡检）") != 1 {
		t.Errorf("标题只写一次：\n%s", res.Content)
	}
}

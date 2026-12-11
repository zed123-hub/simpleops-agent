package rag

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
)

// 多格式上传（见 docs/design/15）：Office/PDF/代码解析入库、原件保存、按原件位置切块和引用。

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "docparse", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const deployScript = "#!/bin/bash\n# 部署脚本：拉代码、编译、重启服务\nset -e\n\nbuild() {\n  go build ./...\n}\n\nrestart() {\n  systemctl restart order\n}\n\nbuild\nrestart\n"

func TestUploadOfficeAndCode(t *testing.T) {
	e := newTestEnv(t)
	files := []UploadedFile{
		{Name: "值班手册.docx", Data: readFixture(t, "handbook.docx")},
		{Name: "容量表.xlsx", Data: readFixture(t, "capacity.xlsx")},
		{Name: "网络拓扑.pptx", Data: readFixture(t, "topology.pptx")},
		{Name: "值班手册（打印版）.pdf", Data: readFixture(t, "handbook.pdf")},
		{Name: "deploy.sh", Data: []byte(deployScript)},
		// 旧版 Office（OLE 文件头）和改了扩展名的文件要跳过并说明原因。
		{Name: "旧报告.doc", Data: append([]byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}, make([]byte, 600)...)},
		{Name: "假装的.docx", Data: []byte("这其实是一段纯文字")},
	}
	// 用 Source（按位置读）交文件，和网页上传走同一条路。
	for i := range files {
		if strings.HasSuffix(files[i].Name, ".pptx") {
			files[i] = UploadedFile{Name: files[i].Name, Source: bytes.NewReader(files[i].Data), Size: int64(len(files[i].Data))}
		}
	}
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: files, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Counts[UploadCreated] != 5 || res.Counts[UploadSkipped] != 2 {
		t.Fatalf("应该新建 5 篇、跳过 2 个：%+v", res)
	}
	byName := map[string]UploadItem{}
	for _, item := range res.Items {
		byName[item.Name] = item
	}
	if r := byName["旧报告.doc"].Reason; !strings.Contains(r, ".docx") {
		t.Errorf("旧版 Office 应该提示另存为新格式：%q", r)
	}
	if r := byName["假装的.docx"].Reason; !strings.Contains(r, "扩展名") {
		t.Errorf("扩展名和内容对不上应该说明原因：%q", r)
	}
	if byName["容量表.xlsx"].Kind != docparse.KindXlsx || byName["deploy.sh"].Kind != docparse.KindCode {
		t.Errorf("上传结果里应该写明认出的类型：%+v", res.Items)
	}
	// PDF 里有手机号：批量上传默认打码。
	if pdf := byName["值班手册（打印版）.pdf"]; len(pdf.Sensitive) == 0 || !pdf.Sensitive[0].Masked {
		t.Errorf("PDF 里的手机号应该被打码：%+v", pdf)
	}

	// 每种格式的切块都带原件里的位置。
	wantLocator := map[string]string{"容量表.xlsx": `sheet="容量表"`, "网络拓扑.pptx": "slide=2", "值班手册（打印版）.pdf": "page=1"}
	for name, want := range wantLocator {
		view, err := e.svc.GetDocument(e.ctx, byName[name].DocumentID)
		if err != nil {
			t.Fatal(err)
		}
		if view.Version.FileSHA256 == nil || view.FileKind == "" {
			t.Errorf("%s：版本应该记下原件：%+v", name, view.Version)
		}
		found := false
		for _, c := range view.Chunks {
			if strings.Contains(c.Locator, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s：切块里应该有位置 %s：%+v", name, want, view.Chunks)
		}
		if strings.Contains(view.Version.Content, "<!-- @loc") == false {
			t.Errorf("%s：文字版里应该保留位置标记（页面显示时隐藏）", name)
		}
	}
	script, _ := e.svc.GetDocument(e.ctx, byName["deploy.sh"].DocumentID)
	if script.Title != "deploy.sh" || script.Version.Format != docparse.FormatCode || script.Version.Language != "bash" ||
		script.Version.Content != deployScript {
		t.Errorf("代码文件应该原样保存、标题带扩展名、记下语言：%+v", script.Version)
	}

	// 原件：信息、内容逐字节一致、Excel 一屏。
	xlsx := byName["容量表.xlsx"]
	f, err := e.svc.GetVersionFile(e.ctx, xlsx.DocumentID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != docparse.KindXlsx || f.Size != int64(len(files[1].Data)) || f.SourceName != "容量表.xlsx" {
		t.Errorf("原件信息不对：%+v", f)
	}
	var buf bytes.Buffer
	if err := e.svc.WriteFile(e.ctx, f.SHA256, &buf); err != nil || !bytes.Equal(buf.Bytes(), files[1].Data) {
		t.Fatalf("读回的原件应该和上传的一模一样：%v", err)
	}
	sheet, err := e.svc.SheetView(e.ctx, f, "", 1, 20)
	if err != nil || sheet.Sheet != "容量表" || len(sheet.Rows) != 20 || !sheet.MoreRows {
		t.Fatalf("Excel 预览应该给出第一个工作表的前 20 行：%+v %v", sheet, err)
	}
	if pdf, _ := e.svc.GetVersionFile(e.ctx, byName["值班手册（打印版）.pdf"].DocumentID, 1); pdf == nil || pdf.Masked == 0 {
		t.Errorf("文字版打过码时，原件信息里要写明（原件没打码）：%+v", pdf)
	}
	if _, err := e.svc.GetVersionFile(e.ctx, byName["值班手册.docx"].DocumentID, 9); err != ErrVersionNotFound {
		t.Errorf("不存在的版本应该返回 ErrVersionNotFound，实际 %v", err)
	}

	// 在线改 Word 的文字版：新版本仍指向同一个原件。
	docx := byName["值班手册.docx"]
	first, _ := e.svc.GetDocument(e.ctx, docx.DocumentID)
	edited, err := e.svc.SaveContent(e.ctx, docx.DocumentID, ContentInput{
		Content: first.Version.Content + "\n补充：周末值班加一人。\n", Note: "改正文", By: "张三",
	})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Version.FileSHA256 == nil || *edited.Version.FileSHA256 != *first.Version.FileSHA256 || edited.Version.FileKind != docparse.KindDocx {
		t.Errorf("改 Word 的文字版后仍应指向原来的原件：%+v", edited.Version)
	}
	// 再上传一样的 Word：内容和原件都没变 → 不变；恢复第 1 版：原件跟着第 1 版。
	again, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{{Name: "值班手册.docx", Data: files[0].Data}}, Sensitive: SensitiveMask})
	if err != nil || again.Items[0].Action != UploadUpdated {
		t.Fatalf("上传同一个 Word（第 2 版是手改过的）应该存成新版本：%+v %v", again, err)
	}
	restored, err := e.svc.RestoreVersion(e.ctx, docx.DocumentID, 2, "张三")
	if err != nil || restored.Version.FileSHA256 == nil || restored.Version.FileKind != docparse.KindDocx {
		t.Fatalf("恢复旧版本时原件也要跟着恢复：%+v %v", restored, err)
	}

	// 检索命中 PPT 的片段，带上幻灯片位置。
	hits := e.search(t, Query{Text: "核心交换机 堆叠", TopK: 3}).Hits
	if len(hits) == 0 || hits[0].Locator == "" || hits[0].FileKind != docparse.KindPptx {
		t.Fatalf("检索结果应该带原件位置：%+v", hits)
	}
}

func TestUploadZipWithOffice(t *testing.T) {
	e := newTestEnv(t)
	zipData := buildZip(t, map[string]string{
		"手册/值班手册.docx": string(readFixture(t, "handbook.docx")),
		"手册/拓扑.pptx":   string(readFixture(t, "topology.pptx")),
		"截图/告警.png":    "\x89PNG\r\n\x1a\nxxxx",
		"视频/演示.mp4":    "xxxx",
	})
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"},
		Files: []UploadedFile{{Name: "资料.zip", Source: bytes.NewReader(zipData), Size: int64(len(zipData))}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Counts[UploadCreated] != 2 || res.Counts[UploadSkipped] != 2 {
		t.Fatalf("zip 里 2 个 Office 文件应该导入、图片和视频跳过：%+v", res)
	}
}

func TestSplitCode(t *testing.T) {
	var b strings.Builder
	b.WriteString("package main\n\nimport \"fmt\"\n\n")
	for i := 1; i <= 6; i++ {
		fmt.Fprintf(&b, "// step%d 做第 %d 步\nfunc step%d() {\n", i, i, i)
		for j := 0; j < 12; j++ {
			fmt.Fprintf(&b, "\tfmt.Println(\"第 %d 步的第 %d 行输出，内容稍微长一点\")\n", i, j)
		}
		b.WriteString("}\n\n")
	}
	chunks := chunkContent(b.String(), docparse.FormatCode)
	if len(chunks) < 3 {
		t.Fatalf("长代码应该切成多段，实际 %d 段", len(chunks))
	}
	lines := strings.Split(b.String(), "\n")
	for _, c := range chunks {
		// 每段都从函数（或注释、package）开始，不会从函数中间切开。
		if first := lines[c.StartLine-1]; strings.HasPrefix(first, "\t") || strings.HasPrefix(first, "}") {
			t.Errorf("第 %d 段从函数中间开始：%q", c.Seq, first)
		}
		if c.Heading == "" || strings.HasPrefix(c.Heading, "//") {
			t.Errorf("第 %d 段应该用第一行代码当标题，实际 %q", c.Seq, c.Heading)
		}
	}
	// 一行就超长（压缩过的 JS）也要切开。
	long := chunkContent(strings.Repeat("a", hardLimitRunes*2+10), docparse.FormatCode)
	if len(long) != 3 || long[2].StartLine != 1 || long[2].Seq != 3 {
		t.Errorf("单行超长应该按字数切成 3 段：%d 段", len(long))
	}
}

func TestChunkLocators(t *testing.T) {
	content := "# 拓扑\n\n<!-- @loc slide=1 -->\n## 第 1 张：总览\n\n两台核心交换机。\n\n<!-- @loc slide=2 -->\n## 第 2 张：接入\n\n接入层 48 口。\n\n```\n<!-- @loc slide=9 -->\n```\n"
	chunks := chunkContent(content, docparse.FormatMarkdown)
	var locs []string
	for _, c := range chunks {
		locs = append(locs, c.Locator)
		if strings.Contains(c.Content, "<!-- @loc slide=1") || strings.Contains(c.Content, "<!-- @loc slide=2") {
			t.Errorf("位置标记那一行不应该进切块内容：%q", c.Content)
		}
	}
	if strings.Join(locs, ",") != "slide=1,slide=2" { // 只有标题的“# 拓扑”不单独成段
		t.Errorf("切块位置不对（代码块里的标记不算）：%q", locs)
	}
}

// 同名不同类型（手册.docx 和 手册.pdf）是两份文档，不互相覆盖；同类型再传才算新版本。
func TestUploadSameNameDifferentKind(t *testing.T) {
	e := newTestEnv(t)
	upload := func(files ...UploadedFile) *UploadResult {
		t.Helper()
		res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: files, By: "张三", Sensitive: SensitiveKeep})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := upload(UploadedFile{Name: "手册.docx", Data: readFixture(t, "handbook.docx")},
		UploadedFile{Name: "手册.pdf", Data: readFixture(t, "handbook.pdf")})
	if res.Counts[UploadCreated] != 2 {
		t.Fatalf("同名不同类型应该新建两篇：%+v", res.Items)
	}
	pdfID := res.Items[1].DocumentID
	pdf, err := e.svc.GetDocument(e.ctx, pdfID)
	if err != nil {
		t.Fatal(err)
	}
	if pdf.Document.Title != "手册.pdf" {
		t.Errorf("第二份应该用带扩展名的标题：%q", pdf.Document.Title)
	}
	// 再传一次 PDF：找到“手册.pdf”这篇（内容没变）；再传 Word：更新“手册”这篇。
	again := upload(UploadedFile{Name: "手册.pdf", Data: readFixture(t, "handbook.pdf")})
	if again.Items[0].DocumentID != pdfID || again.Items[0].Action != UploadUnchanged {
		t.Errorf("再传 PDF 应该落到同一篇且内容不变：%+v", again.Items[0])
	}
	word := upload(UploadedFile{Name: "手册.docx", Data: readFixture(t, "handbook.docx")})
	if word.Items[0].DocumentID != res.Items[0].DocumentID {
		t.Errorf("再传 Word 应该落到“手册”这篇：%+v", word.Items[0])
	}
	// 纯文字照旧：手册.md 和已有的“手册”（Word）不是一类，新建“手册.md”。
	md := upload(UploadedFile{Name: "手册.md", Data: []byte("# 手册\n\n文字版")})
	if md.Items[0].Action != UploadCreated {
		t.Errorf("Markdown 不应该覆盖 Word 文档：%+v", md.Items[0])
	}
}

// PPT、Excel 解析出的内容从 ## 开始：章节路径里不要出现空的一级标题（" > 第 1 张"）。
func TestHeadingPathSkipsEmptyLevels(t *testing.T) {
	chunks := splitIntoChunks("<!-- @loc slide=1 -->\n## 第 1 张：网络拓扑\n\n2026 年 12 月\n")
	if len(chunks) != 1 || chunks[0].Heading != "第 1 张：网络拓扑" {
		t.Fatalf("章节路径不对：%+v", chunks)
	}
}

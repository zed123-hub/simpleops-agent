package docparse

import (
	"errors"
	"strings"
	"testing"
)

// ---- 文件里的图片：编号、送去识别、识别结果回填（docs/design/18） ----

// collectAll 打开图片理解，记下每张送去识别的图片。text 里有的 SHA-256 当作已经识别过。
func collectAll(text map[string]string) (ImageOptions, *[]ImageRef) {
	var refs []ImageRef
	return ImageOptions{
		Enabled: true,
		Text: func(sha string) (string, bool) {
			t, ok := text[sha]
			return t, ok
		},
		Collect: func(ref ImageRef, data []byte) {
			if len(data) == 0 {
				panic("送去识别的图片是空的")
			}
			refs = append(refs, ref)
		},
	}, &refs
}

func TestPptxImages(t *testing.T) {
	data := fixture(t, "images.pptx")
	opts, refs := collectAll(nil)
	res, err := Parse("images.pptx", data, Limits{Images: opts})
	if err != nil {
		t.Fatal(err)
	}
	if len(*refs) != 2 || res.ImagesPending != 2 {
		t.Fatalf("两张不同的图（一张出现两次）应该送 2 张：%+v", *refs)
	}
	if (*refs)[0].Where != "第 2 张幻灯片" || (*refs)[1].Where != "第 3 张幻灯片" {
		t.Errorf("位置不对：%+v", *refs)
	}
	for _, want := range []string{"[图 1：拓扑图 · 等待图片理解]", "[同图 1]", "[图 2"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("应该有 %q：%q", want, res.Content)
		}
	}

	// 识别过之后再解析：结果插在图片所在的段落后面。
	known := map[string]string{(*refs)[0].SHA256: "**描述**：两台交换机。", (*refs)[1].SHA256: "**描述**：红色告警框。"}
	opts, again := collectAll(known)
	res, err = Parse("images.pptx", data, Limits{Images: opts})
	if err != nil {
		t.Fatal(err)
	}
	if len(*again) != 0 || res.ImagesPending != 0 {
		t.Fatalf("都识别过了不该再送：%+v", *again)
	}
	for _, want := range []string{"**图 1 · 图片理解**", "两台交换机", "**图 2 · 图片理解**", "红色告警框"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("应该有 %q：%q", want, res.Content)
		}
	}
	if strings.Count(res.Content, "两台交换机") != 1 {
		t.Errorf("同一张图的识别结果只放一次：%q", res.Content)
	}
}

func TestXlsxImages(t *testing.T) {
	opts, refs := collectAll(nil)
	res, err := Parse("images.xlsx", fixture(t, "images.xlsx"), Limits{Images: opts})
	if err != nil {
		t.Fatal(err)
	}
	if len(*refs) != 1 || !strings.Contains(res.Content, "单元格 B3 的图片") || !strings.Contains(res.Content, "[图 1") {
		t.Fatalf("B3 的图片应该送去识别：%+v %q", *refs, res.Content)
	}
	// 没打开图片理解时，Excel 和以前一样不提图片。
	res, err = Parse("images.xlsx", fixture(t, "images.xlsx"), Limits{})
	if err != nil || strings.Contains(res.Content, "图片") {
		t.Fatalf("没打开图片理解时不该多出图片：%q %v", res.Content, err)
	}
}

func TestScannedPDF(t *testing.T) {
	data := fixture(t, "scanned.pdf")
	// 没打开图片理解：第 1 页只有图片也照样导入，只留占位。
	res, err := Parse("scanned.pdf", data, Limits{})
	if err != nil {
		t.Fatalf("有图片的 PDF 不该当成没有文字层：%v", err)
	}
	if !strings.Contains(res.Content, "Inspection record") {
		t.Errorf("第 2 页的文字应该在：%q", res.Content)
	}

	opts, refs := collectAll(nil)
	res, err = Parse("scanned.pdf", data, Limits{Images: opts})
	if err != nil {
		t.Fatal(err)
	}
	if len(*refs) != 2 {
		t.Fatalf("JPEG 扫描页和第 2 页的 PNG 都应该送去识别：%+v", *refs)
	}
	if (*refs)[0].Format != "jpeg" || (*refs)[0].Where != "第 1 页" || (*refs)[1].Where != "第 2 页" {
		t.Errorf("格式或位置不对：%+v", *refs)
	}
	if !strings.Contains(res.Content, "[图 1") || !strings.Contains(res.Content, "[图 2") {
		t.Errorf("每页的图片要编号：%q", res.Content)
	}
}

func TestStandaloneImage(t *testing.T) {
	data := fixture(t, "images.pptx") // 借 PPT 里的图片字节不方便，直接用解析出的第一张
	opts, refs := collectAll(nil)
	var raw []byte
	opts.Collect = func(ref ImageRef, b []byte) {
		*refs = append(*refs, ref)
		if raw == nil {
			raw = append([]byte(nil), b...)
		}
	}
	if _, err := Parse("images.pptx", data, Limits{Images: opts}); err != nil || raw == nil {
		t.Fatalf("取不到图片：%v", err)
	}
	if !IsImage("截图.png", raw) {
		t.Fatal("PNG 应该认成图片")
	}
	if _, err := Parse("截图.png", raw, Limits{}); err != ErrImage {
		t.Fatalf("没打开图片理解应该拒绝：%v", err)
	}
	opts2, refs2 := collectAll(nil)
	res, err := Parse("截图.png", raw, Limits{Images: opts2})
	if err != nil || res.Kind != KindImage || len(*refs2) != 1 || !strings.Contains(res.Content, "等待图片理解") {
		t.Fatalf("单独的图片应该送去识别：%+v %v", res, err)
	}
	opts3, _ := collectAll(map[string]string{(*refs2)[0].SHA256: "**描述**：一张示意图。"})
	res, err = Parse("截图.png", raw, Limits{Images: opts3})
	if err != nil || strings.TrimSpace(res.Content) != "**描述**：一张示意图。" {
		t.Fatalf("识别过的图片正文就是识别结果：%q %v", res.Content, err)
	}
	if _, err := Parse("截图.png", []byte("not a png"), Limits{Images: opts3}); err == nil {
		t.Fatal("坏图片应该报错")
	}

	// CheckImage（对话里发的图片）：认出格式和尺寸；SVG 提示转格式；扩展名是图片但内容不是时报不符。
	info, err := CheckImage("截图.png", raw)
	if err != nil || info.Width <= 0 || info.Height <= 0 || !strings.HasPrefix(info.MIME, "image/") {
		t.Fatalf("CheckImage：%+v %v", info, err)
	}
	if _, err := CheckImage("架构.svg", []byte("<svg/>")); err != ErrImageFormat {
		t.Fatalf("SVG 应该返回 ErrImageFormat：%v", err)
	}
	var mismatch *MismatchError
	if _, err := CheckImage("截图.png", []byte("hello")); !errors.As(err, &mismatch) {
		t.Fatalf("内容不是图片应该返回 MismatchError：%v", err)
	}
}

func TestMeaningfulLabel(t *testing.T) {
	for in, want := range map[string]string{
		"网络拓扑": "网络拓扑", "拓扑.png": "拓扑", "image.png": "", "图片 3": "", "Picture 12": "",
		"IMG_2034.JPG": "", "屏幕截图 2026": "", " 机房布线图 ": "机房布线图", "图片说明：主备切换": "图片说明：主备切换",
	} {
		if got := meaningfulLabel(in); got != want {
			t.Errorf("meaningfulLabel(%q) = %q，应该是 %q", in, got, want)
		}
	}
}

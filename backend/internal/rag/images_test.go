package rag

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
)

// ---- 图片理解：上传 → 后台逐张识别 → 自动保存新版本（docs/design/18） ----

// fakeVision 是假的图片理解模型（OpenAI 兼容 /chat/completions），按收到的顺序编号回答。
type fakeVision struct {
	server *httptest.Server
	calls  atomic.Int32
	reply  string // 回答的正文（%d 换成第几次调用）
}

func newFakeVision(t *testing.T, reply string) *fakeVision {
	f := &fakeVision{reply: reply}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if len(req.Messages) != 2 || !strings.Contains(string(req.Messages[1].Content), "data:image/") {
			http.Error(w, `{"error":{"message":"没有收到图片"}}`, http.StatusBadRequest)
			return
		}
		f.calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": f.reply}}},
			"usage":   map[string]any{"prompt_tokens": 800, "completion_tokens": 120},
		})
	}))
	t.Cleanup(f.server.Close)
	return f
}

// enableVision 直接把图片理解模型写进设置（真实保存要过测试图片，假模型认不出数字）。
func (e *testEnv) enableVision(t *testing.T, baseURL string) {
	t.Helper()
	if err := e.db.Exec(`UPDATE kb_settings SET vision = ?::jsonb WHERE id = 1`,
		mustJSON(VisionSettings{Provider: "custom", BaseURL: baseURL, Model: "fake-vl"})).Error; err != nil {
		t.Fatal(err)
	}
	e.svc.SetVisionRuntime(VisionRuntime{Usage: usage.NewService(e.db)})
}

// drainImages 把排着的图片识别任务全部执行完。
func (e *testEnv) drainImages(t *testing.T) {
	t.Helper()
	handlers := e.svc.VisionJobHandlers()
	for i := 0; i < 20; i++ {
		job, err := e.queue.Claim(e.ctx, []string{JobDescribeImages}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			return
		}
		if err := handlers[job.Kind](e.ctx, job); err != nil {
			t.Fatalf("图片识别任务失败: %v", err)
		}
		if err := e.queue.Complete(e.ctx, job.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// testPNG 画一张 w×h 的图（seed 不同，图片内容就不同）。
func testPNG(t *testing.T, w, h int, seed uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x) + seed, uint8(y), seed, 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// docxWithImages 拼一个最小的 Word 文档：一张拓扑图（出现两次）和一个小图标。
func docxWithImages(t *testing.T, topology, icon []byte) []byte {
	t.Helper()
	drawing := func(id, descr, rel string) string {
		return `<w:p><w:r><w:drawing><wp:inline><wp:docPr id="` + id + `" name="图片" descr="` + descr + `"/>` +
			`<a:graphic><a:graphicData><pic:pic><pic:blipFill><a:blip r:embed="` + rel + `"/></pic:blipFill></pic:pic></a:graphicData></a:graphic>` +
			`</wp:inline></w:drawing></w:r></w:p>`
	}
	doc := `<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"
 xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"
 xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"
 xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"
 xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><w:body>
<w:p><w:r><w:t>网络结构如下图所示。</w:t></w:r></w:p>` +
		drawing("1", "网络拓扑", "rId5") +
		`<w:p><w:r><w:t>附录里再贴一次。</w:t></w:r></w:p>` +
		drawing("2", "", "rId5") + drawing("3", "图标", "rId6") +
		`</w:body></w:document>`
	rels := `<?xml version="1.0" encoding="UTF-8"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
<Relationship Id="rId5" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/image1.png"/>
<Relationship Id="rId6" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/image2.png"/>
</Relationships>`
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range map[string][]byte{
		"[Content_Types].xml":          []byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`),
		"word/document.xml":            []byte(doc),
		"word/_rels/document.xml.rels": []byte(rels),
		"word/media/image1.png":        topology,
		"word/media/image2.png":        icon,
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func latestContent(t *testing.T, e *testEnv, docID uint) (Version, Document) {
	t.Helper()
	var doc Document
	if err := e.db.First(&doc, docID).Error; err != nil {
		t.Fatal(err)
	}
	var v Version
	if err := e.db.First(&v, *latestVersionID(&doc)).Error; err != nil {
		t.Fatal(err)
	}
	return v, doc
}

func TestImagesWithoutVisionKeepPlaceholders(t *testing.T) {
	data := docxWithImages(t, testPNG(t, 320, 200, 1), testPNG(t, 16, 16, 2))
	res, err := docparse.Parse("网络.docx", data, docparse.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "[图片：网络拓扑]") || strings.Contains(res.Content, "图 1") || res.Images != 3 {
		t.Fatalf("没配置图片理解模型时应该和第一期一样只留占位：%q", res.Content)
	}
	if _, err := docparse.Parse("截图.png", testPNG(t, 100, 100, 3), docparse.Limits{}); err != docparse.ErrImage {
		t.Fatalf("没配置图片理解模型时单独的图片应该拒绝：%v", err)
	}
}

func TestUploadImagesDescribedInBackground(t *testing.T) {
	e := newTestEnv(t)
	fake := newFakeVision(t, "**图片类型**：拓扑图\n\n# 图里的文字\n\nweb-01 → db-01，管理口令 password=Sup3rSecret99")
	e.enableVision(t, fake.server.URL)

	data := docxWithImages(t, testPNG(t, 320, 200, 1), testPNG(t, 16, 16, 2))
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{{Name: "网络.docx", Data: data}}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	item := res.Items[0]
	if item.Action != UploadCreated || item.ImagesPending != 1 {
		t.Fatalf("同一张图出现两次只算一张、小图标不算，应该 1 张待识别：%+v", item)
	}
	v1, doc := latestContent(t, e, item.DocumentID)
	for _, want := range []string{"[图 1：网络拓扑 · 等待图片理解]", "[同图 1]", "[图片：图标]"} {
		if !strings.Contains(v1.Content, want) {
			t.Errorf("第 1 版应该有 %q：%q", want, v1.Content)
		}
	}
	if doc.ImageStatus != ImagePending || doc.ImageTotal != 1 {
		t.Fatalf("文档应该标成图片排队中：%+v", doc)
	}

	e.drainImages(t)
	v2, doc := latestContent(t, e, item.DocumentID)
	if fake.calls.Load() != 1 {
		t.Fatalf("应该只调用一次模型，实际 %d 次", fake.calls.Load())
	}
	if v2.VersionNo != 2 || !strings.HasPrefix(v2.Note, "图片理解") || !v2.Parsed {
		t.Fatalf("识别完应该自动保存第 2 版：%+v", v2)
	}
	for _, want := range []string{"[图 1：网络拓扑]", "**图 1 · 图片理解**", "web-01 → db-01", "**图里的文字**"} {
		if !strings.Contains(v2.Content, want) {
			t.Errorf("第 2 版应该有 %q：%q", want, v2.Content)
		}
	}
	if strings.Contains(v2.Content, "Sup3rSecret99") {
		t.Errorf("识别出的口令应该打码：%q", v2.Content)
	}
	// 识别结果插在“这一段”后面，不在句子中间。
	if i, j := strings.Index(v2.Content, "[图 1：网络拓扑]"), strings.Index(v2.Content, "**图 1 · 图片理解**"); i < 0 || j < i {
		t.Errorf("识别结果应该在图片位置后面：%q", v2.Content)
	}
	if doc.ImageStatus != ImageDone || doc.ImageDone != 1 || doc.LastVerifiedAt == nil {
		t.Fatalf("文档应该标成识别完成：%+v", doc)
	}
	var kinds []string
	e.db.Table("token_usage").Pluck("kind", &kinds)
	if len(kinds) != 1 || kinds[0] != UsageKindImage {
		t.Errorf("用量应该记一条知识库图片理解：%v", kinds)
	}

	// 同一个文件再传一次（缓存里的识别结果有口令，单个文件要选打码）：内容不变，不再调用模型。
	res, err = e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{{Name: "网络.docx", Data: data}}, Sensitive: SensitiveMask, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].Action != UploadUnchanged || res.Items[0].ImagesPending != 0 {
		t.Fatalf("同一个文件再传应该不变：%+v", res.Items[0])
	}

	// 重新解析：图片重新识别（不用缓存），结果一样时不新建版本。
	rp, err := e.svc.Reparse(e.ctx, item.DocumentID, "李四")
	if err != nil {
		t.Fatal(err)
	}
	if rp.ImagesPending != 1 {
		t.Fatalf("重新解析应该把图片排上重新识别：%+v", rp)
	}
	e.drainImages(t)
	if fake.calls.Load() != 2 {
		t.Fatalf("重新解析应该再调用一次模型，实际 %d 次", fake.calls.Load())
	}
	if v3, _ := latestContent(t, e, item.DocumentID); v3.VersionNo != 2 {
		t.Errorf("识别结果没变时不该新建版本：第 %d 版", v3.VersionNo)
	}
}

func TestUploadStandaloneImage(t *testing.T) {
	e := newTestEnv(t)
	fake := newFakeVision(t, "**图片类型**：监控图表\n**描述**：CPU 使用率在 14:00 冲到 95%。")
	e.enableVision(t, fake.server.URL)
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{
		{Name: "CPU 告警截图.png", Data: testPNG(t, 640, 360, 9)},
		{Name: "图标.svg", Data: []byte("<svg/>")},
	}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].Kind != docparse.KindImage || res.Items[0].ImagesPending != 1 {
		t.Fatalf("单独的图片应该建成文档并排上识别：%+v", res.Items[0])
	}
	if res.Items[1].Action != UploadSkipped {
		t.Fatalf("SVG 应该跳过：%+v", res.Items[1])
	}
	e.drainImages(t)
	v, _ := latestContent(t, e, res.Items[0].DocumentID)
	if !strings.Contains(v.Content, "CPU 使用率在 14:00 冲到 95%") || strings.Contains(v.Content, "图 1") {
		t.Fatalf("单独的图片正文就是识别出的文字：%q", v.Content)
	}
	if v.FileKind != docparse.KindImage {
		t.Errorf("原件类型应该是 image：%q", v.FileKind)
	}
}

func TestDescribeExistingDocuments(t *testing.T) {
	e := newTestEnv(t)
	data := docxWithImages(t, testPNG(t, 320, 200, 1), testPNG(t, 16, 16, 2))
	// 先在没配置图片理解模型时上传：只有占位。
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{{Name: "网络.docx", Data: data}}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	fake := newFakeVision(t, "**描述**：两台服务器之间一条连线。")
	e.enableVision(t, fake.server.URL)
	n, err := e.svc.DescribeExisting(e.ctx)
	if err != nil || n != 1 {
		t.Fatalf("应该排上 1 篇：%d %v", n, err)
	}
	e.drainImages(t)
	v, doc := latestContent(t, e, res.Items[0].DocumentID)
	if !strings.Contains(v.Content, "两台服务器之间一条连线") || doc.ImageStatus != ImageDone {
		t.Fatalf("已有文档里的图片应该识别并保存新版本：%q %+v", v.Content, doc)
	}
}

func TestImagesDoNotOverwriteOnlineEdit(t *testing.T) {
	e := newTestEnv(t)
	fake := newFakeVision(t, "**描述**：一张拓扑图。")
	e.enableVision(t, fake.server.URL)
	data := docxWithImages(t, testPNG(t, 320, 200, 1), testPNG(t, 16, 16, 2))
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{{Name: "网络.docx", Data: data}}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	id := res.Items[0].DocumentID
	// 识别之前有人在线改了正文。
	if _, err := e.svc.SaveContent(e.ctx, id, ContentInput{Content: "# 网络\n\n我手动写的说明。", By: "李四", Note: "在线编辑"}); err != nil {
		t.Fatal(err)
	}
	e.drainImages(t)
	v, doc := latestContent(t, e, id)
	if v.Note != "在线编辑" || v.Parsed {
		t.Fatalf("图片理解不该盖掉在线编辑：%+v", v)
	}
	if doc.ImageStatus != ImageFailed || !strings.Contains(doc.ImageError, "重新解析") {
		t.Fatalf("应该提示可以按原件重新解析：%+v", doc)
	}
	// 用户点“重新解析”：按原件重建，图片排上识别，识别完保存。
	rp, err := e.svc.Reparse(e.ctx, id, "李四")
	if err != nil || rp.ImagesPending != 1 {
		t.Fatalf("重新解析应该排上 1 张图：%+v %v", rp, err)
	}
	e.drainImages(t)
	v, doc = latestContent(t, e, id)
	if !strings.Contains(v.Content, "一张拓扑图") || doc.ImageStatus != ImageDone {
		t.Fatalf("重新解析后应该有识别结果：%q %+v", v.Content, doc)
	}
}

// TestDescribeImageSharesCache 检查单独识别一张图（对话里发的图片）：没配置时报错；
// 识别结果写进和知识库共用的缓存，同一张图再发、或者放进知识库都不再调用模型；用量记在调用方给的种类和会话下。
func TestDescribeImageSharesCache(t *testing.T) {
	e := newTestEnv(t)
	shot := testPNG(t, 300, 48, 21)
	if _, err := e.svc.DescribeImage(e.ctx, DescribeRequest{Data: shot}); !errors.Is(err, ErrVisionNotConfigured) {
		t.Fatalf("没配置图片理解模型应该返回 ErrVisionNotConfigured：%v", err)
	}
	fake := newFakeVision(t, "**图片类型**：截图\n**描述**：nginx 502。")
	e.enableVision(t, fake.server.URL)
	if vendor, model, ok := e.svc.VisionVendor(e.ctx); !ok || model != "fake-vl" || vendor == "" {
		t.Fatalf("VisionVendor：%q %q %v", vendor, model, ok)
	}
	req := DescribeRequest{Data: shot, Hint: "用户在对话里发的截图", ProjectID: "demo", Environment: "dev", ConversationID: 7, UsageKind: "chat_image"}
	first, err := e.svc.DescribeImage(e.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Cached || !strings.Contains(first.Text, "nginx 502") || first.Model != "fake-vl" || fake.calls.Load() != 1 {
		t.Fatalf("第一次应该调用模型：%+v（调用 %d 次）", first, fake.calls.Load())
	}
	again, err := e.svc.DescribeImage(e.ctx, req)
	if err != nil || !again.Cached || again.Text != first.Text || fake.calls.Load() != 1 {
		t.Fatalf("同一张图第二次应该用缓存：%+v %v（调用 %d 次）", again, err, fake.calls.Load())
	}
	var rec usage.Record
	if err := e.db.Where("kind = ?", "chat_image").Take(&rec).Error; err != nil || rec.ConversationID != 7 || rec.Environment != "dev" || rec.Calls != 1 {
		t.Fatalf("用量应该记一条 chat_image（会话 7）：%+v %v", rec, err)
	}
	// 同一张图放进知识库：直接用缓存，不排识别。
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo", Environment: "dev"},
		Files: []UploadedFile{{Name: "502.png", Data: shot}}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].ImagesPending != 0 || fake.calls.Load() != 1 {
		t.Fatalf("对话里识别过的图放进知识库不应再识别：%+v（调用 %d 次）", res.Items[0], fake.calls.Load())
	}
	v, _ := latestContent(t, e, res.Items[0].DocumentID)
	if !strings.Contains(v.Content, "nginx 502") {
		t.Fatalf("知识库里的图片正文应该是缓存的识别结果：%q", v.Content)
	}
}

// 对话回答中识别本轮的图片（发送时才识别）：这一轮已经占着全局并发名额，InTurn 时不能再领，
// 否则名额只有 1 个时回答会一直等它自己占着的名额（本地回归测试里真的卡住过）。
func TestDescribeImageInTurnSkipsGate(t *testing.T) {
	e := newTestEnv(t)
	fake := newFakeVision(t, "**图片类型**：截图\n**描述**：磁盘满。")
	e.enableVision(t, fake.server.URL)
	gateCalls := 0
	e.svc.SetVisionRuntime(VisionRuntime{Usage: usage.NewService(e.db), Gate: func(ctx context.Context) (func(), error) {
		gateCalls++
		<-ctx.Done() // 名额全被占着：领名额的会一直等到超时
		return nil, ctx.Err()
	}})
	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	res, err := e.svc.DescribeImage(ctx, DescribeRequest{Data: testPNG(t, 300, 48, 33), UsageKind: "chat_image", InTurn: true})
	if err != nil || !strings.Contains(res.Text, "磁盘满") || gateCalls != 0 {
		t.Fatalf("InTurn 时不应领名额、应直接识别：%+v %v（领名额 %d 次）", res, err, gateCalls)
	}
	// 不在一轮回答里（例如别的后台调用）照旧要领名额：名额占满时等到超时
	short, cancel2 := context.WithTimeout(e.ctx, 200*time.Millisecond)
	defer cancel2()
	if _, err := e.svc.DescribeImage(short, DescribeRequest{Data: testPNG(t, 300, 48, 34), UsageKind: "chat_image"}); err == nil || gateCalls != 1 {
		t.Fatalf("不在回答里时应该领名额并等到超时：%v（领名额 %d 次）", err, gateCalls)
	}
}

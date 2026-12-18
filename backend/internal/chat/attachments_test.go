package chat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/chatvision"
	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/fileview"
)

// attachModel 记下每次交给它的系统提示词、最后一条用户消息、工具名和历史；
// readKey 不为空时，第一次思考先调用 read_attachment 读第 2-3 行，再给出答复。
type attachModel struct {
	readKey string
	system  string
	user    string
	history []*schema.Message
	tools   []string
	results []string
}

func (m *attachModel) WithTools(infos []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	m.tools = nil
	for _, info := range infos {
		m.tools = append(m.tools, info.Name)
	}
	return m, nil
}

func (m *attachModel) Generate(_ context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	if common := model.GetCommonOptions(nil, opts...); len(common.Tools) > 0 {
		m.tools = nil
		for _, info := range common.Tools {
			m.tools = append(m.tools, info.Name)
		}
	}
	m.system = input[0].Content
	m.history = input
	var toolDone bool
	for _, msg := range input {
		switch msg.Role {
		case schema.User:
			m.user = msg.Content
			toolDone = false
		case schema.Tool:
			m.results = append(m.results, msg.Content)
			toolDone = true
		}
	}
	if m.readKey != "" && !toolDone {
		call := schema.ToolCall{ID: "call_1", Type: "function", Function: schema.FunctionCall{
			Name: tools.NameReadAttachment, Arguments: fmt.Sprintf(`{"attachment":%q,"from_line":2,"to_line":3}`, m.readKey)}}
		return schema.AssistantMessage("", []schema.ToolCall{call}), nil
	}
	return schema.AssistantMessage("看过附件了 [E1]。", nil), nil
}

func (m *attachModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

const attachScript = "#!/bin/bash\n# 发布脚本\nexport DB_PASSWORD=Sup3rSecret99\nsystemctl restart order\n"

// 聊天附件：上传（解析、打码）→ 随提问发送（内容进本轮问题、记证据）→ 下一轮只列清单、用 read_attachment 读 →
// 权限跟着会话走 → 删会话一起删。
func TestChatAttachments(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := &attachModel{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "attach"), false)
	other := Actor{UserID: 2, Name: "lisi"}

	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	script, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{
		Name: "deploy.sh", File: fileview.UploadedFile{Data: []byte(attachScript)}})
	if err != nil {
		t.Fatal(err)
	}
	if script.Kind != docparse.KindCode || script.Language != "bash" || script.LineCount != 5 || len(script.Sensitive) == 0 || !script.Sensitive[0].Masked {
		t.Fatalf("脚本附件应该认出语言、默认打码：%+v", script)
	}
	docx, err := os.ReadFile("../docparse/testdata/handbook.docx")
	if err != nil {
		t.Fatal(err)
	}
	manual, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{
		ConversationID: &conv.ID, Name: "值班手册.docx", File: fileview.UploadedFile{Data: docx}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{
		Name: "截图.png", File: fileview.UploadedFile{Data: []byte("\x89PNG\r\n\x1a\nxxxx")}}); !errors.Is(err, ErrAttachmentImage) {
		t.Fatalf("没有图片理解模型时不收图片，应该返回 ErrAttachmentImage：%v", err)
	}
	// 还没发出去的附件只有上传的人能看。
	if _, err := env.service.GetAttachment(ctx, other, script.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("别人不应看到没发出去的附件：%v", err)
	}
	if _, err := env.service.UploadAttachment(ctx, other, AttachmentInput{ConversationID: &conv.ID, Name: "x.txt",
		File: fileview.UploadedFile{Data: []byte("x")}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不能往别人的会话里传附件：%v", err)
	}

	// 第 1 轮：只发附件、不写问题。
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "", script.ID, manual.ID); err != nil {
		t.Fatal(err)
	}
	env.service.Wait(5 * time.Second)
	keyScript, keyManual := fmt.Sprintf("A%d", script.ID), fmt.Sprintf("A%d", manual.ID)
	for _, want := range []string{"（用户这次只发了附件，没有写问题。）", "### 附件 " + keyScript + "：deploy.sh [E1]", "1: #!/bin/bash", "4: systemctl restart order",
		"### 附件 " + keyManual + "：值班手册.docx [E2]", "已打码"} {
		if !strings.Contains(m.user, want) {
			t.Fatalf("本轮附件的内容应该接在问题后面（缺 %q）：\n%s", want, m.user)
		}
	}
	if strings.Contains(m.user, "Sup3rSecret99") {
		t.Fatal("发给模型的附件内容应该已经打码")
	}
	goldenAttachments(t, "attachments-turn1-question", m.user)
	goldenAttachments(t, "attachments-turn1-listing", promptSection(m.system, "\n## 本会话的附件\n"))
	if !strings.Contains(m.system, "## 本会话的附件") || !strings.Contains(m.system, keyScript+"：deploy.sh（bash 代码，5 行") ||
		!strings.Contains(m.system, "规则") || !containsString(m.tools, tools.NameReadAttachment) {
		t.Fatalf("系统提示词应该列出附件、提供 read_attachment：tools=%v\n%s", m.tools, m.system)
	}
	transcript, err := env.service.ListMessages(ctx, env.actor, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	question, reply := transcript.Messages[0], transcript.Messages[1]
	if len(question.Attachments) != 2 || question.Attachments[0].Content != "" || question.Content != "请看附件。" {
		t.Fatalf("提问应该带两个附件（列表里不带正文）：%+v", question)
	}
	if reply.Sources == nil || len(reply.Sources.Items) != 2 || reply.Sources.Items[0].Kind != evidence.KindAttachment ||
		reply.Sources.Items[0].Attachment == nil || reply.Sources.Items[0].Attachment.EndLine != 5 {
		t.Fatalf("本轮附件应该记成证据（附件、行号）：%+v", reply.Sources)
	}
	// 发过的附件不能再发、不能单独删；会话是私有的，别人看不到里面的附件。
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "再看看", script.ID); err == nil {
		t.Fatal("发过的附件不能再发一次")
	}
	if err := env.service.DeleteAttachment(ctx, env.actor, script.ID); err == nil {
		t.Fatal("发出去的附件不能单独删除")
	}
	if _, err := env.service.GetAttachment(ctx, other, script.ID); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatalf("别人不应看到别人会话里的附件：%v", err)
	}
	if att, err := env.service.GetAttachment(ctx, env.actor, script.ID); err != nil || !strings.Contains(att.Content, "systemctl") {
		t.Fatalf("主人能看附件全文：%+v %v", att, err)
	}

	// 第 2 轮：附件内容不再进问题，历史里注明带过附件，模型用 read_attachment 读第 2-3 行。
	m.readKey = keyScript
	m.results = nil
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "第 3 行是干什么的？"); err != nil {
		t.Fatal(err)
	}
	env.service.Wait(5 * time.Second)
	if strings.Contains(m.user, "#!/bin/bash") {
		t.Fatalf("之前轮次的附件内容不应该再放进问题：%s", m.user)
	}
	if first := m.history[1].Content; !strings.Contains(first, "（这条提问带了附件："+keyScript+" deploy.sh、") {
		t.Fatalf("历史里的提问应该注明带了哪些附件：%q", first)
	}
	if len(m.results) == 0 || !strings.Contains(m.results[0], `2: # 发布脚本\n3: export DB_PASSWORD=`) || strings.Contains(m.results[0], "Sup3rSecret99") {
		t.Fatalf("read_attachment 应该按行号返回打码后的内容：%v", m.results)
	}

	// 没发出去的附件可以删；删会话时附件一起删。
	spare, _ := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{Name: "note.txt", File: fileview.UploadedFile{Data: []byte("备注")}})
	if err := env.service.DeleteAttachment(ctx, env.actor, spare.ID); err != nil {
		t.Fatalf("没发出去的附件应该能删：%v", err)
	}
	if err := env.service.DeleteConversation(ctx, env.actor, conv.ID); err != nil {
		t.Fatal(err)
	}
	var left int64
	env.service.db.Model(&Attachment{}).Count(&left)
	if left != 0 {
		t.Fatalf("删会话后附件应该一起删掉，还剩 %d 个", left)
	}
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

// fakeDescriber 是假的图片识别（知识库服务的替身），记下收到的请求。
type fakeDescriber struct {
	text     string
	err      error
	disabled bool // 没配置图片理解模型
	reqs     []chatvision.DescribeRequest
}

func (f *fakeDescriber) VisionEnabled(context.Context) bool { return !f.disabled }

func (f *fakeDescriber) DescribeImage(_ context.Context, req chatvision.DescribeRequest) (*chatvision.ImageDescription, error) {
	f.reqs = append(f.reqs, req)
	if f.err != nil {
		return nil, f.err
	}
	return &chatvision.ImageDescription{Text: f.text, Vendor: "假厂商", Model: "fake-vl"}, nil
}

// testPNG 画一张 w×h 的 PNG。
func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 80, 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestChatImageAttachment 检查对话里发图片：粘贴、上传时只存图，点发送才交给图片理解模型识别，
// 并把这一句问话交给它重点看；识别结果打码后接在问题后面，告诉对话模型它看不到图片本身；追问同一张图不再识别。
func TestChatImageAttachment(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := &attachModel{}
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "attach"), false)
	describer := &fakeDescriber{text: "**图片类型**：截图\n**描述**：nginx 报 502。\n**图里的文字**：\nupstream timed out\npassword=Sup3rSecret99"}
	env.service.opts.Images = describer

	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	shot := testPNG(t, 320, 40) // 很扁的报错截图：对话里不按“太小当图标”跳过
	att, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{
		ConversationID: &conv.ID, Name: "报错截图.png", File: fileview.UploadedFile{Data: shot}})
	if err != nil {
		t.Fatal(err)
	}
	if att.Kind != docparse.KindImage || att.Width != 320 || att.Height != 40 || att.DescribedBy != "" || len(describer.reqs) != 0 {
		t.Fatalf("上传时只存图和尺寸，不识别：%+v %d", att, len(describer.reqs))
	}

	// 格式不支持、没配置图片理解模型：都给出看得懂的原因。
	if _, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{Name: "架构.svg",
		File: fileview.UploadedFile{Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)}}); !errors.Is(err, docparse.ErrImageFormat) {
		t.Fatalf("SVG 应该提示转成 PNG：%v", err)
	}
	// draw.io 图：直接读出节点和连线，不交给图片理解模型。
	calls := len(describer.reqs)
	diagram, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{Name: "网络拓扑.drawio", File: fileview.UploadedFile{Data: []byte(
		`<mxfile><diagram name="拓扑"><mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/>` +
			`<mxCell id="a" value="web-01" vertex="1" parent="1"><mxGeometry width="80" height="40" as="geometry"/></mxCell>` +
			`<mxCell id="b" value="db-01" vertex="1" parent="1"><mxGeometry x="200" width="80" height="40" as="geometry"/></mxCell>` +
			`<mxCell id="c" edge="1" parent="1" source="a" target="b"><mxGeometry relative="1" as="geometry"/></mxCell>` +
			`</root></mxGraphModel></diagram></mxfile>`)}})
	if err != nil || diagram.Kind != docparse.KindDrawio || len(describer.reqs) != calls {
		t.Fatalf("draw.io 附件：%+v %v", diagram, err)
	}
	if full, _ := env.service.GetAttachment(ctx, env.actor, diagram.ID); !strings.Contains(full.Content, "- web-01 → db-01") {
		t.Fatalf("draw.io 附件的文字版：%q", full.Content)
	}
	if view, err := env.service.AttachmentDiagram(ctx, env.actor, diagram.ID, 1); err != nil || view.Edges != 1 || !strings.Contains(view.SVG, "db-01") {
		t.Fatalf("draw.io 附件的简图：%+v %v", view, err)
	}
	if _, err := env.service.AttachmentDiagram(ctx, env.actor, att.ID, 1); err == nil {
		t.Fatal("图片附件不能看简图")
	}

	describer.disabled = true
	if _, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{Name: "b.png",
		File: fileview.UploadedFile{Data: testPNG(t, 100, 100)}}); !errors.Is(err, ErrAttachmentImage) {
		t.Fatalf("没配置图片理解模型应该返回 ErrAttachmentImage：%v", err)
	}
	describer.disabled = false

	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "这个报错怎么处理？", att.ID); err != nil {
		t.Fatal(err)
	}
	env.service.Wait(5 * time.Second)
	if len(describer.reqs) != 1 || describer.reqs[0].ConversationID != conv.ID || describer.reqs[0].ProjectID != env.scope.ProjectID ||
		describer.reqs[0].UsageKind != UsageKindImage || !strings.Contains(describer.reqs[0].Hint, "报错截图.png") ||
		!strings.Contains(describer.reqs[0].Hint, "用户随图片问：「这个报错怎么处理？」") {
		t.Fatalf("发送时才识别，请求带会话和项目（记用量）、图片的来历和这一句问话：%+v", describer.reqs)
	}
	full, err := env.service.GetAttachment(ctx, env.actor, att.ID)
	if err != nil || full.DescribedBy != "假厂商 · fake-vl" || strings.Contains(full.Content, "Sup3rSecret99") ||
		!strings.Contains(full.Content, "upstream timed out") || len(full.Sensitive) == 0 || !full.Sensitive[0].Masked {
		t.Fatalf("识别结果存回附件，默认打码：%+v %v", full, err)
	}
	key := fmt.Sprintf("A%d", att.ID)
	for _, want := range []string{"### 附件 " + key + "：报错截图.png [E1]（图片的识别结果）", "这是一张图片，320×40",
		"你看不到图片本身", "图片理解模型（假厂商 · fake-vl）", "upstream timed out"} {
		if !strings.Contains(m.user, want) {
			t.Fatalf("图片的识别结果应该接在问题后面（缺 %q）：\n%s", want, m.user)
		}
	}
	if strings.Contains(m.user, "Sup3rSecret99") {
		t.Fatal("发给模型的识别结果应该已经打码")
	}
	goldenAttachments(t, "attachments-image-question", m.user)
	goldenAttachments(t, "attachments-image-hint", describer.reqs[0].Hint)
	if !strings.Contains(m.system, key+"：报错截图.png（图片的识别结果") {
		t.Fatalf("系统提示词的附件清单应该写明是图片的识别结果：\n%s", m.system)
	}
	transcript, err := env.service.ListMessages(ctx, env.actor, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	q := transcript.Messages[0]
	if len(q.Attachments) != 1 || q.Attachments[0].Width != 320 || q.Attachments[0].DescribedBy == "" {
		t.Fatalf("消息列表里的图片附件要带尺寸和识别者（页面排缩略图）：%+v", q.Attachments)
	}
	reply := transcript.Messages[1]
	if reply.Sources == nil || len(reply.Sources.Items) == 0 || !strings.Contains(reply.Sources.Items[0].Summary, "图片的识别结果（假厂商 · fake-vl 识别）") {
		t.Fatalf("证据摘要应该写明是图片的识别结果：%+v", reply.Sources)
	}
	if len(reply.Steps) == 0 || reply.Steps[0].ToolLabel != "识别图片：报错截图.png" || reply.Steps[0].Status != "ok" {
		t.Fatalf("识别图片是答复的第一个步骤：%+v", reply.Steps)
	}

	// 追问同一张图：不再识别
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "图里的时间是几点？"); err != nil {
		t.Fatal(err)
	}
	env.service.Wait(5 * time.Second)
	if len(describer.reqs) != 1 {
		t.Fatalf("追问同一张图不应再识别：%d 次", len(describer.reqs))
	}

	// 发送时识别失败：照常回答，问题里如实写明没识别出来
	describer.err = errors.New("模型服务 503")
	broken, err := env.service.UploadAttachment(ctx, env.actor, AttachmentInput{
		ConversationID: &conv.ID, Name: "监控图.png", File: fileview.UploadedFile{Data: testPNG(t, 200, 120)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "这张图说明什么？", broken.ID); err != nil {
		t.Fatal(err)
	}
	env.service.Wait(5 * time.Second)
	if !strings.Contains(m.user, "图片识别失败：模型服务 503") || !strings.Contains(m.user, "不要猜图里有什么") {
		t.Fatalf("识别失败要如实告诉模型：\n%s", m.user)
	}
	goldenAttachments(t, "attachments-image-failed", m.user)
	last := lastAssistant(t, env, conv.ID)
	if last.Error != "" || len(last.Steps) == 0 || last.Steps[0].Status != "error" {
		t.Fatalf("识别失败不让整轮失败，步骤里标出错：%+v", last)
	}
	describer.err = nil
}

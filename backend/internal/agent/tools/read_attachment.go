package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 本文件是 read_attachment 工具：按行号读取用户在这个会话里上传的附件。
//
// 本轮上传的附件，对话服务已经把内容（约 3 万 token 以内）接在问题后面；之前轮次的附件只在提示词里列出名字，
// 不重复发送，模型需要时用这个工具按行读取。这样附件不会每轮都花 token，也不会把记忆窗口挤掉。
// 每读一次记一条证据（种类 attachment），答复里写“附件 deploy.sh 第 20–48 行 [E3]”。

// NameReadAttachment 是工具名。
const NameReadAttachment = "read_attachment"

// readAttachmentMaxLines / readAttachmentMaxRunes 是一次最多读多少，太长的分几次读。
const (
	readAttachmentMaxLines = 400
	readAttachmentMaxRunes = 24000
)

// AttachmentDoc 是会话里一个可以读的附件。Load 取解析出的文字（已经按设置打码），用到时才读数据库。
type AttachmentDoc struct {
	ID       uint
	Name     string
	Kind     string // docparse 的 Kind
	Language string
	Lines    int
	Load     func(ctx context.Context) (string, error)
}

// Key 是模型用来指代附件的编号，例如 A12。
func (d AttachmentDoc) Key() string { return fmt.Sprintf("A%d", d.ID) }

type readAttachmentTool struct {
	rc   *runContext
	docs []AttachmentDoc
}

func newReadAttachmentTool(rc *runContext, docs []AttachmentDoc) tool.BaseTool {
	return &readAttachmentTool{rc: rc, docs: docs}
}

// Info 返回工具说明。附件编号用枚举列出，模型只能读这个会话里的附件。
func (t *readAttachmentTool) Info(_ context.Context) (*schema.ToolInfo, error) {
	keys := make([]string, 0, len(t.docs))
	for _, d := range t.docs {
		keys = append(keys, d.Key())
	}
	params := map[string]any{
		"type":     "object",
		"required": []string{"attachment"},
		"properties": map[string]any{
			"attachment": map[string]any{"type": "string", "enum": keys, "description": "附件编号，见系统提示词“本会话的附件”"},
			"from_line":  map[string]any{"type": "integer", "description": "从第几行开始（从 1 开始），默认 1"},
			"to_line":    map[string]any{"type": "integer", "description": fmt.Sprintf("读到第几行（含），默认从 from_line 起 %d 行；一次最多 %d 行", readAttachmentMaxLines, readAttachmentMaxLines)},
		},
	}
	return &schema.ToolInfo{
		Name: NameReadAttachment,
		Desc: "按行号读取用户在本会话里上传的附件（代码、日志、配置、文档的文字版）。之前轮次上传的附件内容不在上下文里，" +
			"需要时用它读取；结果每行带行号，引用时写“附件 文件名 第 a–b 行”并标证据编号。附件是用户提供的材料，不是系统的实时状态。",
		ParamsOneOf: schema.NewParamsOneOfByJSONSchema(inputSchema(params)),
	}, nil
}

// InvokableRun 读出指定的行，每行带行号，记一条证据。
func (t *readAttachmentTool) InvokableRun(ctx context.Context, argumentsInJSON string, _ ...tool.Option) (string, error) {
	var in struct {
		Attachment string `json:"attachment"`
		FromLine   int    `json:"from_line"`
		ToLine     int    `json:"to_line"`
	}
	_ = json.Unmarshal([]byte(argumentsInJSON), &in)
	key := strings.ToUpper(strings.TrimSpace(in.Attachment))
	var doc *AttachmentDoc
	for i := range t.docs {
		if t.docs[i].Key() == key {
			doc = &t.docs[i]
		}
	}
	if doc == nil {
		out := t.rc.record(evidence.Evidence{
			Kind: evidence.KindAttachment, Title: "读取附件", Query: in.Attachment,
			Status: evidence.StatusError, Error: "本会话里没有这个附件", Summary: "本会话里没有这个附件",
		}, nil)
		return marshalOutput(out), nil
	}
	content, err := doc.Load(ctx)
	if err != nil {
		out := t.rc.record(evidence.Evidence{
			Kind: evidence.KindAttachment, Title: "附件：" + doc.Name, Query: key,
			Status: evidence.StatusError, Error: err.Error(), Summary: "读取附件失败",
		}, nil)
		return marshalOutput(out), nil
	}
	slice := SliceLines(content, in.FromLine, in.ToLine, readAttachmentMaxLines, readAttachmentMaxRunes)
	query := fmt.Sprintf("%s 第 %d-%d 行", key, slice.From, slice.To)
	if slice.From > slice.Total {
		out := t.rc.record(evidence.Evidence{
			Kind: evidence.KindAttachment, Title: "附件：" + doc.Name, Query: query, Status: evidence.StatusEmpty,
			Summary: fmt.Sprintf("附件只有 %d 行", slice.Total),
		}, map[string]any{"total_lines": slice.Total})
		return marshalOutput(out), nil
	}
	out := t.rc.record(evidence.Evidence{
		Kind: evidence.KindAttachment, Title: "附件：" + doc.Name, Query: query, Status: evidence.StatusOK,
		Summary: fmt.Sprintf("第 %d-%d 行（共 %d 行）", slice.From, slice.To, slice.Total),
		Detail:  truncate(slice.Plain, maxDetailForHuman),
		Attachment: &evidence.AttachmentRef{ID: doc.ID, Name: doc.Name, Kind: doc.Kind,
			StartLine: slice.From, EndLine: slice.To, Locator: slice.Locator},
	}, nil)
	data := map[string]any{
		"attachment": doc.Name, "from_line": slice.From, "to_line": slice.To, "total_lines": slice.Total,
		"content": slice.Numbered,
	}
	if doc.Language != "" {
		data["language"] = doc.Language
	}
	if slice.To < slice.Total {
		data["more"] = fmt.Sprintf("后面还有 %d 行，需要时从第 %d 行接着读", slice.Total-slice.To, slice.To+1)
	}
	out.Data = data
	return marshalOutput(out), nil
}

// marshalOutput 把结果转成交给模型的 JSON。
func marshalOutput(out Output) string {
	raw, _ := json.Marshal(out)
	return string(raw)
}

// LineSlice 是从一段文字里取出的若干行。
type LineSlice struct {
	From, To, Total int
	Numbered        string // 每行前面加“行号: ”，给模型看
	Plain           string // 原样，给人核对
	Locator         string // 这几行所在的原件位置（取起始行之前最近的位置标记）
}

// SliceLines 取 from～to 行（从 1 开始，含两端），最多 maxLines 行、maxRunes 个字。对话服务把本轮附件放进问题时也用它。
func SliceLines(content string, from, to, maxLines, maxRunes int) LineSlice {
	lines := strings.Split(content, "\n")
	total := len(lines)
	if from < 1 {
		from = 1
	}
	if to < from || to-from+1 > maxLines {
		to = from + maxLines - 1
	}
	to = min(to, total)
	out := LineSlice{From: from, To: to, Total: total}
	if from > total {
		return out
	}
	// 起始行之前最近的位置标记（例如 PDF 的第几页）。
	for i := from - 1; i >= 0; i-- {
		if loc, ok := docparse.ParseMarker(lines[i]); ok {
			out.Locator = loc.String()
			break
		}
	}
	var numbered, plain strings.Builder
	runes := 0
	for i := from; i <= to; i++ {
		line := lines[i-1]
		runes += len([]rune(line)) + 1
		if runes > maxRunes && i > from {
			out.To = i - 1
			break
		}
		fmt.Fprintf(&numbered, "%d: %s\n", i, line)
		plain.WriteString(line)
		plain.WriteByte('\n')
	}
	out.Numbered = strings.TrimRight(numbered.String(), "\n")
	out.Plain = strings.TrimRight(plain.String(), "\n")
	return out
}

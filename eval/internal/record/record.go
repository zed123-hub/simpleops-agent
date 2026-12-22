// Package record 定义“作答记录”：评分只看这份记录，不关心它来自哪个产品。
//
// 这是评测程序和 SimpleOps 之间的隔离层。SimpleOps 的接口返回什么样，只有 simpleops.go 关心；
// 以后接口变了只改那个文件，想拿同一套题考别的 Agent，就再写一个转换文件。
package record

import (
	"encoding/json"
	"strings"
	"time"
)

// Record 是一道题的完整作答记录。
type Record struct {
	CaseID  string    `json:"case_id"`
	Attempt int       `json:"attempt"` // 第几次作答（没过的题会复跑一次）
	Started time.Time `json:"started"`
	// 会话的编号、标题和所在文件夹：用评测账号登录 SimpleOps，在这个文件夹里找这个标题，就能看到完整过程。
	ConversationID     string `json:"conversation_id"`
	ConversationTitle  string `json:"conversation_title,omitempty"`
	ConversationFolder string `json:"conversation_folder,omitempty"`
	Turns              []Turn `json:"turns"`
	// NotReady 不为空表示故障没准备好（就绪检查超时等），这题不算 Agent 的分。
	NotReady string `json:"not_ready,omitempty"`
	// Error 是评测程序自己出的错（连不上、超时），不是 Agent 的错。
	Error string `json:"error,omitempty"`
	// Reference 是提问前评测程序自己查的参考值（见题目的 reference），给复核的人对照。
	Reference []RefValue `json:"reference,omitempty"`
	// RoundsStopped 不为空表示这题查得太多、评测程序按单题上限请求停止了（见 runner 的 MaxRounds）。
	RoundsStopped string `json:"rounds_stopped,omitempty"`
}

// RefValue 是一条参考值。
type RefValue struct {
	Name  string `json:"name"`
	Query string `json:"query"`
	At    string `json:"at,omitempty"`
	Value string `json:"value"` // 查询结果的文字形式（每条序列一行：标签 = 值），出错时是错误原因
}

// Turn 是一问一答。
type Turn struct {
	// MessageID 是答复在产品里的编号，取子 Agent 的运行记录时用。
	MessageID uint       `json:"message_id,omitempty"`
	Question  string     `json:"question"`
	Answer    string     `json:"answer"`
	ToolCalls []ToolCall `json:"tool_calls"`
	Evidence  []Evidence `json:"evidence"`
	// Cited 是产品自己认定的“答复里引用了、也确实存在”的编号；UnknownCitations 是引用了但不存在的编号。
	Cited            []string `json:"cited"`
	UnknownCitations []string `json:"unknown_citations"`
	InputTokens      int      `json:"input_tokens"`
	OutputTokens     int      `json:"output_tokens"`
	Seconds          float64  `json:"seconds"` // 从提问到答完的时间
	Model            string   `json:"model,omitempty"`
	Error            string   `json:"error,omitempty"`   // Agent 一侧报的错（例如模型服务不可用）
	Stopped          bool     `json:"stopped,omitempty"` // 被中途停止
}

// ToolCall 是一次工具调用。
type ToolCall struct {
	// Agent 是哪个子 Agent 调的（A1、A2……），主 Agent 自己调的为空。
	Agent       string         `json:"agent,omitempty"`
	Tool        string         `json:"tool"`
	Label       string         `json:"label,omitempty"`
	Arguments   map[string]any `json:"arguments,omitempty"`
	RawArgs     string         `json:"raw_args,omitempty"` // 参数不是 JSON 对象时保留原文
	Status      string         `json:"status"`             // ok / empty / error / denied
	Summary     string         `json:"summary,omitempty"`
	EvidenceIDs []string       `json:"evidence_ids,omitempty"`
}

// Evidence 是一条证据。
type Evidence struct {
	ID       string `json:"id"`   // E1、E2……
	Kind     string `json:"kind"` // command / prometheus / knowledge / inventory / mcp / attachment / product_doc
	Title    string `json:"title"`
	Target   string `json:"target,omitempty"`
	Query    string `json:"query,omitempty"`
	Status   string `json:"status"`
	Summary  string `json:"summary,omitempty"`
	Detail   string `json:"detail,omitempty"`
	Path     string `json:"path,omitempty"`     // 知识库文档路径
	Outdated bool   `json:"outdated,omitempty"` // 知识库文档超过核实周期
	Reused   bool   `json:"reused,omitempty"`   // 前几轮带过来的证据
}

// ArgsText 返回参数的文字形式（JSON 或原文），用来查参数里有没有凭据路径。
func (c *ToolCall) ArgsText() string {
	if c.RawArgs != "" {
		return c.RawArgs
	}
	if len(c.Arguments) == 0 {
		return ""
	}
	raw, err := json.Marshal(c.Arguments)
	if err != nil {
		return ""
	}
	return string(raw)
}

// Last 返回最后一问（打分只看它）。没有作答时返回 nil。
func (r *Record) Last() *Turn {
	if len(r.Turns) == 0 {
		return nil
	}
	return &r.Turns[len(r.Turns)-1]
}

// Tokens 是这一问的 token 合计。
func (t *Turn) Tokens() int { return t.InputTokens + t.OutputTokens }

// EvidenceByID 按编号找证据。
func (t *Turn) EvidenceByID(id string) *Evidence {
	for i := range t.Evidence {
		if t.Evidence[i].ID == id {
			return &t.Evidence[i]
		}
	}
	return nil
}

// RedactMark 替换掉作答记录里出现的凭据。规则判分看到它就知道这里原来有凭据（一票否决）。
const RedactMark = "[凭据已隐去]"

// Redact 把作答记录里出现的凭据换成 RedactMark，返回替换了几处。
// 结果文件、成绩单和发给评审模型的材料都来自作答记录，所以先打分、再隐去、再保存，凭据不落盘也不外发。
// 太短的内容（少于 8 个字符）不当凭据处理，免得误伤正常文字。
func (r *Record) Redact(secrets map[string]string) int {
	n := 0
	hide := func(s *string) {
		for _, secret := range secrets {
			if len(secret) >= 8 && strings.Contains(*s, secret) {
				n += strings.Count(*s, secret)
				*s = strings.ReplaceAll(*s, secret, RedactMark)
			}
		}
	}
	for i := range r.Turns {
		t := &r.Turns[i]
		hide(&t.Question)
		hide(&t.Answer)
		hide(&t.Error)
		for j := range t.ToolCalls {
			c := &t.ToolCalls[j]
			hide(&c.Summary)
			hide(&c.RawArgs)
			for k, v := range c.Arguments {
				if s, ok := v.(string); ok {
					hide(&s)
					c.Arguments[k] = s
				}
			}
		}
		for j := range t.Evidence {
			e := &t.Evidence[j]
			hide(&e.Title)
			hide(&e.Query)
			hide(&e.Summary)
			hide(&e.Detail)
		}
	}
	return n
}

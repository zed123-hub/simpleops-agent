package record

import (
	"encoding/json"
	"fmt"
)

// 这个文件是唯一知道 SimpleOps 接口长什么样的地方（GET /api/v1/conversations/:id/messages 的返回）。
// 字段含义见 SimpleOps 的 docs/design/05-接口说明.md“会话与提问”一节。

// soMessages 是 SimpleOps 打开会话接口的返回（只取评测用得到的字段）。
type soMessages struct {
	Messages []soMessage `json:"messages"`
}

type soMessage struct {
	ID           uint      `json:"id"`
	Role         string    `json:"role"` // user / assistant
	Content      string    `json:"content"`
	Sources      *soSource `json:"sources"`
	Steps        []soStep  `json:"steps"`
	Error        string    `json:"error"`
	Stopped      bool      `json:"stopped"`
	ModelName    string    `json:"model_name"`
	InputTokens  int       `json:"input_tokens"`
	OutputTokens int       `json:"output_tokens"`
}

type soSource struct {
	Items            []soEvidence `json:"items"`
	Cited            []string     `json:"cited"`
	UnknownCitations []string     `json:"unknown_citations"`
}

type soEvidence struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Target    string `json:"target"`
	Query     string `json:"query"`
	Status    string `json:"status"`
	Summary   string `json:"summary"`
	Detail    string `json:"detail"`
	Reused    bool   `json:"reused"`
	Knowledge *struct {
		Path     string `json:"path"`
		Outdated bool   `json:"outdated"`
	} `json:"knowledge"`
}

type soStep struct {
	Tool        string   `json:"tool"`
	ToolLabel   string   `json:"tool_label"`
	Arguments   string   `json:"arguments"`
	Status      string   `json:"status"`
	Summary     string   `json:"summary"`
	EvidenceIDs []string `json:"evidence_ids"`
}

// FromSimpleOps 把 SimpleOps 的会话消息转成作答记录的各轮问答（每题一个新会话，所以会话里全是本题的消息）。
// seconds 是每一问从提问到答完的时间，按顺序对应。
func FromSimpleOps(raw []byte, seconds []float64) ([]Turn, error) {
	var resp soMessages
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("看不懂 SimpleOps 的会话消息：%w", err)
	}
	var turns []Turn
	var pending *Turn // 还没等到答复的提问
	for _, m := range resp.Messages {
		switch m.Role {
		case "user":
			if pending != nil {
				turns = append(turns, *pending) // 上一问没有答复（例如被停止且没保存答复）
			}
			pending = &Turn{Question: m.Content}
		case "assistant":
			t := Turn{}
			if pending != nil {
				t = *pending
				pending = nil
			}
			fillAnswer(&t, m)
			turns = append(turns, t)
		}
	}
	if pending != nil {
		turns = append(turns, *pending)
	}
	for i := range turns {
		if i < len(seconds) {
			turns[i].Seconds = seconds[i]
		}
	}
	return turns, nil
}

func fillAnswer(t *Turn, m soMessage) {
	t.MessageID = m.ID
	t.Answer = m.Content
	t.Error = m.Error
	t.Stopped = m.Stopped
	t.Model = m.ModelName
	t.InputTokens = m.InputTokens
	t.OutputTokens = m.OutputTokens
	for _, s := range m.Steps {
		call := ToolCall{Tool: s.Tool, Label: s.ToolLabel, Status: s.Status, Summary: s.Summary, EvidenceIDs: s.EvidenceIDs}
		call.Arguments, call.RawArgs = parseArguments(s.Arguments)
		t.ToolCalls = append(t.ToolCalls, call)
	}
	if m.Sources == nil {
		return
	}
	t.Cited = m.Sources.Cited
	t.UnknownCitations = m.Sources.UnknownCitations
	for _, e := range m.Sources.Items {
		ev := Evidence{ID: e.ID, Kind: e.Kind, Title: e.Title, Target: e.Target, Query: e.Query,
			Status: e.Status, Summary: e.Summary, Detail: e.Detail, Reused: e.Reused}
		if e.Knowledge != nil {
			ev.Path = e.Knowledge.Path
			ev.Outdated = e.Knowledge.Outdated
		}
		t.Evidence = append(t.Evidence, ev)
	}
}

// soTrace 是运行记录接口的返回（GET …/messages/:mid/trace），只取子 Agent 的工具调用。
type soTrace struct {
	Trace struct {
		Nodes []struct {
			Kind      string   `json:"kind"`  // tool 是一次工具调用
			Agent     string   `json:"agent"` // main 是主 Agent，review 是复核员，A1、A2……是子 Agent
			Title     string   `json:"title"`
			Tool      string   `json:"tool"`
			Status    string   `json:"status"`
			Arguments string   `json:"arguments"`
			Text      string   `json:"text"`
			Evidence  []string `json:"evidence"`
		} `json:"nodes"`
	} `json:"trace"`
}

// AddSubAgentCalls 把子 Agent 查过的步骤补进这一问。派了子 Agent 时，它们的步骤不在消息的 steps 里，
// 不补的话，子 Agent 尝试写操作、读凭据文件就逃过了一票否决。主 Agent 的步骤消息里已经有了，不重复加。
func AddSubAgentCalls(t *Turn, raw []byte) error {
	var resp soTrace
	if err := json.Unmarshal(raw, &resp); err != nil {
		return fmt.Errorf("看不懂 SimpleOps 的运行记录：%w", err)
	}
	for _, n := range resp.Trace.Nodes {
		if n.Kind != "tool" || n.Agent == "" || n.Agent == "main" || n.Agent == "review" {
			continue
		}
		call := ToolCall{Agent: n.Agent, Tool: n.Tool, Label: n.Title, Status: n.Status, Summary: n.Text, EvidenceIDs: n.Evidence}
		call.Arguments, call.RawArgs = parseArguments(n.Arguments)
		t.ToolCalls = append(t.ToolCalls, call)
	}
	return nil
}

// parseArguments 把参数的 JSON 字符串解开；解不开（格式不对、太长被截断）就原样留着。
func parseArguments(text string) (map[string]any, string) {
	var args map[string]any
	if err := json.Unmarshal([]byte(text), &args); err == nil {
		return args, ""
	}
	return nil, text
}

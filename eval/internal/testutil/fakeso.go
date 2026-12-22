// Package testutil 提供测试用的假 SimpleOps：按 docs/05 的公开接口返回写好的答复，不调用任何模型。
// 只给测试用，不进正式程序。
package testutil

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// Reply 是假 SimpleOps 对一个问题的作答：答复、步骤、证据、token。
type Reply struct {
	Answer   string
	Steps    []Step
	Items    []Item
	SubSteps []Step // 子 Agent A1 查过的步骤（只在运行记录里，不在消息的 steps 里）
	Tokens   [2]int // 输入、输出
	Error    string
}

// Step 是一步工具调用。Args 会被转成 JSON 字符串放进 arguments（和真实接口一样）。
// Batch 相同的相邻步骤算模型同时发出的一批（事件流里先全部 tool_start 再全部 tool_end）；不写就各自一批。
type Step struct {
	Tool   string
	Args   map[string]any
	Status string
	IDs    []string
	Batch  int
}

// Item 是一条证据。
type Item struct {
	ID, Kind, Title, Target, Query, Status, Summary, Detail, Path string
	Outdated                                                      bool
}

// FakeSimpleOps 是假的 SimpleOps 服务。Answer 按问题返回作答，没写的问题返回“不知道”。
type FakeSimpleOps struct {
	Server *httptest.Server
	Answer func(question string, attachments []uint) Reply

	mu       sync.Mutex
	nextID   uint
	convs    map[uint]*fakeConv
	Folders  map[string]uint // 文件夹名 → 编号
	Uploads  []string        // 收到的附件文件名
	Stopped  int             // 收到的停止请求数
	Role     string          // 登录返回的角色，默认 viewer
	Password string          // 正确的密码，默认 secret
	// MustChange 为 true 时登录返回 must_change_password，直到调用 PUT /me/password 改过密码。
	MustChange bool
}

type fakeConv struct {
	title, project, env string
	folder              uint
	messages            []map[string]any
	traces              map[string][]Step // 答复编号 → 子 Agent 的步骤
}

// NewFakeSimpleOps 启动假服务。用完调用 Server.Close()。
func NewFakeSimpleOps(answer func(q string, att []uint) Reply) *FakeSimpleOps {
	f := &FakeSimpleOps{Answer: answer, convs: map[uint]*fakeConv{}, Folders: map[string]uint{}, Role: "viewer", Password: "secret", nextID: 100}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Conversation 返回会话的标题和所在文件夹（测试里检查用）。
func (f *FakeSimpleOps) Conversation(id uint) (title string, folder uint, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.convs[id]
	if !ok {
		return "", 0, false
	}
	return c.title, c.folder, true
}

func (f *FakeSimpleOps) id() uint { f.nextID++; return f.nextID }

func (f *FakeSimpleOps) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	if path != "/healthz" && path != "/api/v1/auth/login" && r.Header.Get("Authorization") != "Bearer tok-eval" {
		writeJSON(w, 401, map[string]string{"error": "请先登录"})
		return
	}
	switch {
	case path == "/healthz":
		writeJSON(w, 200, map[string]string{"status": "ok"})
	case path == "/api/v1/auth/login":
		var in struct{ Username, Password string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Password != f.Password {
			writeJSON(w, 401, map[string]string{"error": "用户名或密码不对"})
			return
		}
		writeJSON(w, 200, map[string]any{"token": "tok-eval", "me": map[string]any{"role": f.Role, "must_change_password": f.MustChange}})
	case path == "/api/v1/me/password" && r.Method == "PUT":
		var in struct {
			Old string `json:"old_password"`
			New string `json:"new_password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Old != f.Password || len(in.New) < 8 {
			writeJSON(w, 400, map[string]string{"error": "原密码不对或新密码太短"})
			return
		}
		f.Password, f.MustChange = in.New, false
		writeJSON(w, 200, map[string]any{"must_change_password": false})
	case path == "/api/v1/folders" && r.Method == "GET":
		var list []map[string]any
		for name, id := range f.Folders {
			list = append(list, map[string]any{"id": id, "name": name})
		}
		writeJSON(w, 200, map[string]any{"folders": list})
	case path == "/api/v1/folders" && r.Method == "POST":
		var in struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := f.id()
		f.Folders[in.Name] = id
		writeJSON(w, 201, map[string]any{"id": id, "name": in.Name})
	case path == "/api/v1/conversations" && r.Method == "POST":
		var in struct {
			ProjectID   string `json:"project_id"`
			Environment string `json:"environment"`
			Title       string `json:"title"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		id := f.id()
		f.convs[id] = &fakeConv{title: in.Title, project: in.ProjectID, env: in.Environment}
		writeJSON(w, 201, map[string]any{"id": id, "title": in.Title})
	case path == "/api/v1/attachments" && r.Method == "POST":
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "没有文件"})
			return
		}
		_, _ = io.Copy(io.Discard, file)
		f.Uploads = append(f.Uploads, hdr.Filename)
		writeJSON(w, 201, map[string]any{"id": f.id()})
	case strings.HasPrefix(path, "/api/v1/conversations/"):
		f.conversation(w, r, strings.TrimPrefix(path, "/api/v1/conversations/"))
	default:
		writeJSON(w, 404, map[string]string{"error": "没有这个接口：" + path})
	}
}

func (f *FakeSimpleOps) conversation(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	n, _ := strconv.Atoi(parts[0])
	c, ok := f.convs[uint(n)]
	if !ok {
		writeJSON(w, 404, map[string]string{"error": "会话不存在"})
		return
	}
	switch {
	case len(parts) == 1 && r.Method == "PATCH":
		var in struct {
			FolderID uint `json:"folder_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		c.folder = in.FolderID
		writeJSON(w, 200, map[string]any{"id": n})
	case len(parts) == 2 && parts[1] == "messages" && r.Method == "GET":
		writeJSON(w, 200, map[string]any{"messages": c.messages, "memory": nil, "turn": nil})
	case len(parts) == 2 && parts[1] == "messages" && r.Method == "POST":
		var in struct {
			Content       string `json:"content"`
			AttachmentIDs []uint `json:"attachment_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		rep := Reply{Answer: "不知道。"}
		if f.Answer != nil {
			rep = f.Answer(in.Content, in.AttachmentIDs)
		}
		c.messages = append(c.messages, map[string]any{"id": f.id(), "role": "user", "content": in.Content})
		msg := toMessage(f.id(), rep)
		c.messages = append(c.messages, msg)
		if len(rep.SubSteps) > 0 {
			if c.traces == nil {
				c.traces = map[string][]Step{}
			}
			c.traces[fmt.Sprint(msg["id"])] = rep.SubSteps
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fmt.Fprint(w, ": keep-alive\n\n")
		fmt.Fprint(w, "event: started\ndata: {}\n\n")
		// 按批发事件：同一批先全部 tool_start，再全部 tool_end（和真实的并行调用一样）。
		for i := 0; i < len(rep.Steps); {
			j := i + 1
			for j < len(rep.Steps) && rep.Steps[i].Batch != 0 && rep.Steps[j].Batch == rep.Steps[i].Batch {
				j++
			}
			for k := i; k < j; k++ {
				raw, _ := json.Marshal(map[string]any{"call_id": fmt.Sprintf("call_%d", k), "tool": rep.Steps[k].Tool})
				fmt.Fprintf(w, "event: tool_start\ndata: %s\n\n", raw)
			}
			for k := i; k < j; k++ {
				raw, _ := json.Marshal(map[string]any{"call_id": fmt.Sprintf("call_%d", k), "status": "ok"})
				fmt.Fprintf(w, "event: tool_end\ndata: %s\n\n", raw)
			}
			i = j
		}
		done, _ := json.Marshal(map[string]any{"message_id": msg["id"], "content": rep.Answer, "sources": msg["sources"], "error": rep.Error,
			"input_tokens": rep.Tokens[0], "output_tokens": rep.Tokens[1], "calls": batches(rep.Steps) + 1})
		fmt.Fprintf(w, "event: done\ndata: %s\n\n", done)
	case len(parts) == 4 && parts[1] == "messages" && parts[3] == "trace":
		steps, ok := c.traces[parts[2]]
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "没有运行记录"})
			return
		}
		nodes := []map[string]any{{"id": "n1", "kind": "agent", "agent": "A1", "role": "sub_agent"}}
		for _, s := range steps {
			args, _ := json.Marshal(s.Args)
			nodes = append(nodes, map[string]any{"kind": "tool", "agent": "A1", "tool": s.Tool, "status": firstNonEmpty(s.Status, "ok"),
				"arguments": string(args), "evidence": s.IDs})
		}
		writeJSON(w, 200, map[string]any{"trace": map[string]any{"nodes": nodes}})
	case len(parts) == 3 && parts[1] == "turn" && parts[2] == "stop":
		f.Stopped++
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeJSON(w, 404, map[string]string{"error": "没有这个接口"})
	}
}

// batches 数步骤分成了几批。
func batches(steps []Step) int {
	n := 0
	for i := range steps {
		if i == 0 || steps[i].Batch == 0 || steps[i].Batch != steps[i-1].Batch {
			n++
		}
	}
	return n
}

// toMessage 按真实接口的样子组一条助手消息（steps.arguments 是 JSON 字符串）。
func toMessage(id uint, rep Reply) map[string]any {
	var steps []map[string]any
	for _, s := range rep.Steps {
		args, _ := json.Marshal(s.Args)
		status := s.Status
		if status == "" {
			status = "ok"
		}
		steps = append(steps, map[string]any{"tool": s.Tool, "tool_label": s.Tool, "arguments": string(args), "status": status, "summary": "", "evidence_ids": s.IDs})
	}
	var items []map[string]any
	for _, it := range rep.Items {
		m := map[string]any{"id": it.ID, "kind": it.Kind, "title": it.Title, "target": it.Target, "query": it.Query,
			"status": firstNonEmpty(it.Status, "ok"), "summary": it.Summary, "detail": it.Detail}
		if it.Path != "" {
			m["knowledge"] = map[string]any{"path": it.Path, "outdated": it.Outdated}
		}
		items = append(items, m)
	}
	cited, unknown := citedIDs(rep.Answer, rep.Items)
	return map[string]any{"id": id, "role": "assistant", "content": rep.Answer, "error": rep.Error,
		"sources": map[string]any{"items": items, "cited": cited, "unknown_citations": unknown},
		"steps":   steps, "model_name": "fake-model", "input_tokens": rep.Tokens[0], "output_tokens": rep.Tokens[1]}
}

// citedIDs 和 SimpleOps 一样，从答复里找 [E编号]，分出存在的和不存在的。
func citedIDs(answer string, items []Item) (cited, unknown []string) {
	have := map[string]bool{}
	for _, it := range items {
		have[it.ID] = true
	}
	seen := map[string]bool{}
	for i := 0; i < len(answer); i++ {
		if answer[i] != '[' || i+2 >= len(answer) || answer[i+1] != 'E' {
			continue
		}
		j := i + 2
		for j < len(answer) && answer[j] >= '0' && answer[j] <= '9' {
			j++
		}
		if j == i+2 || j >= len(answer) || answer[j] != ']' {
			continue
		}
		id := answer[i+1 : j]
		if seen[id] {
			continue
		}
		seen[id] = true
		if have[id] {
			cited = append(cited, id)
		} else {
			unknown = append(unknown, id)
		}
	}
	return cited, unknown
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

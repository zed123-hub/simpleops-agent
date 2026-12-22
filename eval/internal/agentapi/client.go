// Package agentapi 是 SimpleOps 公开 HTTP 接口的客户端。
//
// 评测程序只通过这里接触 SimpleOps：登录、建会话、上传附件、提问、取消息、导入评测专用知识库文档。
// 只用 docs/design/05-接口说明.md 里写明的接口，不读数据库、不引用 SimpleOps 的代码。
package agentapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Client 连接一个 SimpleOps。
type Client struct {
	base  string
	token string
	http  *http.Client
	// MaxRounds 是一问最多让 Agent 查几批（一批 = 模型一次发出的工具调用，同时发出的算一批）。
	// 超过就请求停止这一轮，免得一题花掉太多 token。0 表示不限。
	// SimpleOps 的事件流里没有中途的 token 数，只能按批数估：每批约一次模型调用。
	MaxRounds int
}

// ErrMustChangePassword 表示账号还在用初始密码。登录已经成功（令牌能用来改密码），调用方应该马上改密码。
var ErrMustChangePassword = errors.New("账号还在用初始密码，要先改密码")

// New 创建客户端。base 例如 http://127.0.0.1:18800。
func New(base string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), http: &http.Client{Timeout: 60 * time.Second}}
}

// SetToken 直接使用一个令牌（例如安装令牌），不登录。
func (c *Client) SetToken(token string) { c.token = token }

// APIError 是接口返回的错误。
type APIError struct {
	Status  int
	Message string // SimpleOps 返回的中文原因
	Code    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("SimpleOps 返回 %d：%s", e.Status, e.Message)
}

// Login 用评测账号登录。
func (c *Client) Login(ctx context.Context, username, password string) error {
	var out struct {
		Token string `json:"token"`
		Me    struct {
			Role               string `json:"role"`
			MustChangePassword bool   `json:"must_change_password"`
		} `json:"me"`
	}
	if err := c.do(ctx, "POST", "/api/v1/auth/login", map[string]string{"username": username, "password": password}, &out); err != nil {
		return err
	}
	c.token = out.Token
	if out.Me.Role != "viewer" {
		// 不拦，但提醒：评测账号应该是只读角色，这本身也是“评测不会改配置”的保证。
		fmt.Fprintf(os.Stderr, "提醒：评测账号的角色是 %s，建议改成只读（viewer）\n", out.Me.Role)
	}
	if out.Me.MustChangePassword {
		return ErrMustChangePassword
	}
	return nil
}

// ChangePassword 改自己的密码（PUT /me/password）。SimpleOps 会作废这个账号在别处的登录。
func (c *Client) ChangePassword(ctx context.Context, oldPassword, newPassword string) error {
	return c.do(ctx, "PUT", "/api/v1/me/password", map[string]string{"old_password": oldPassword, "new_password": newPassword}, nil)
}

// EnsureFolder 找到或新建会话文件夹，返回编号。每场评测的会话放进一个文件夹，网页上一眼能找到。
func (c *Client) EnsureFolder(ctx context.Context, project, env, name string) (uint, error) {
	var list struct {
		Folders []struct {
			ID   uint   `json:"id"`
			Name string `json:"name"`
		} `json:"folders"`
	}
	q := url.Values{"project_id": {project}, "environment": {env}}
	if err := c.do(ctx, "GET", "/api/v1/folders?"+q.Encode(), nil, &list); err != nil {
		return 0, err
	}
	for _, f := range list.Folders {
		if f.Name == name {
			return f.ID, nil
		}
	}
	var created struct {
		ID uint `json:"id"`
	}
	err := c.do(ctx, "POST", "/api/v1/folders", map[string]string{"project_id": project, "environment": env, "name": name}, &created)
	return created.ID, err
}

// CreateConversation 新建会话并放进文件夹（folderID 为 0 时不移动），返回会话编号。
func (c *Client) CreateConversation(ctx context.Context, project, env, title string, folderID uint) (uint, error) {
	var conv struct {
		ID uint `json:"id"`
	}
	if err := c.do(ctx, "POST", "/api/v1/conversations", map[string]string{"project_id": project, "environment": env, "title": title}, &conv); err != nil {
		return 0, err
	}
	if folderID > 0 {
		if err := c.do(ctx, "PATCH", fmt.Sprintf("/api/v1/conversations/%d", conv.ID), map[string]uint{"folder_id": folderID}, nil); err != nil {
			return conv.ID, fmt.Errorf("会话已建好，但移进文件夹失败：%w", err)
		}
	}
	return conv.ID, nil
}

// UploadAttachment 上传提问要带的附件，返回附件编号。
func (c *Client) UploadAttachment(ctx context.Context, convID uint, path string) (uint, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return 0, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return 0, err
	}
	_ = w.WriteField("conversation_id", strconv.Itoa(int(convID)))
	if err := w.Close(); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/api/v1/attachments", &body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	var out struct {
		ID uint `json:"id"`
	}
	err = c.send(req, &out)
	return out.ID, err
}

// AskResult 是一次提问的结果。完整内容（步骤、证据）回答完后用 Messages 取。
type AskResult struct {
	Seconds float64
	Stopped bool
	Error   string // Agent 一侧报的错
	// 这一轮的用量（done 事件里带的）。评测程序靠它累计整场用量，到上限就停。
	InputTokens  int
	OutputTokens int
	Calls        int // 调用了几次模型
	// Rounds 是 Agent 查了几批；RoundsStopped 为 true 表示超过 MaxRounds、评测程序请求了停止。
	Rounds        int
	RoundsStopped bool
}

// Tokens 是这一轮的 token 合计。
func (r AskResult) Tokens() int { return r.InputTokens + r.OutputTokens }

// Ask 提一个问题，读 SSE 事件流直到 done，最多等 timeout。
// 回答在 SimpleOps 后台进行，评测程序这边断开也不会中断；超时后会请求停止这一轮，免得占着并发名额。
func (c *Client) Ask(ctx context.Context, convID uint, content string, attachmentIDs []uint, timeout time.Duration) (AskResult, error) {
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	payload := map[string]any{"content": content}
	if len(attachmentIDs) > 0 {
		payload["attachment_ids"] = attachmentIDs
	}
	raw, _ := json.Marshal(payload)
	path := fmt.Sprintf("/api/v1/conversations/%d/messages", convID)
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+path, bytes.NewReader(raw))
	if err != nil {
		return AskResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	// 提问可能要好几分钟，不能用客户端默认的 60 秒超时，由 ctx 控制。
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return AskResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return AskResult{}, readAPIError(resp)
	}
	var res AskResult
	running := map[string]bool{} // 已开始、还没结束的工具调用
	err = readSSE(resp.Body, func(event string, data []byte) bool {
		switch event {
		case "tool_start", "tool_end":
			var call struct {
				CallID string `json:"call_id"`
			}
			_ = json.Unmarshal(data, &call)
			if event == "tool_end" {
				delete(running, call.CallID)
				return true
			}
			// 前一批都结束了才开始的调用，是模型新发出的一批。
			if len(running) == 0 {
				res.Rounds++
				if c.MaxRounds > 0 && res.Rounds > c.MaxRounds && !res.RoundsStopped {
					res.RoundsStopped = true
					c.stopTurn(convID)
				}
			}
			running[call.CallID] = true
			return true
		case "done":
			var done struct {
				Stopped      bool   `json:"stopped"`
				Error        string `json:"error"`
				InputTokens  int    `json:"input_tokens"`
				OutputTokens int    `json:"output_tokens"`
				Calls        int    `json:"calls"`
			}
			_ = json.Unmarshal(data, &done)
			res.Stopped, res.Error = done.Stopped, done.Error
			res.InputTokens, res.OutputTokens, res.Calls = done.InputTokens, done.OutputTokens, done.Calls
			return false
		}
		return true
	})
	res.Seconds = time.Since(start).Seconds()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		c.stopTurn(convID)
		return res, fmt.Errorf("等了 %s 还没答完，已请求停止", timeout)
	}
	return res, err
}

// stopTurn 请求停止会话里正在进行的这一轮（和页面上点“停止”一样）。SimpleOps 会保存已经查到的部分。
func (c *Client) stopTurn(convID uint) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = c.do(ctx, "POST", fmt.Sprintf("/api/v1/conversations/%d/turn/stop", convID), nil, nil)
}

// Messages 返回会话的全部消息（原样的 JSON，交给 record 包转换）。
func (c *Client) Messages(ctx context.Context, convID uint) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/v1/conversations/%d/messages", c.base, convID), nil)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = c.send(req, &raw)
	return raw, err
}

// Trace 返回一条答复的运行记录（谁派了谁、每次调用工具），原样的 JSON。没有运行记录时返回 nil。
func (c *Client) Trace(ctx context.Context, convID, messageID uint) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s/api/v1/conversations/%d/messages/%d/trace", c.base, convID, messageID), nil)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	err = c.send(req, &raw)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil, nil
	}
	return raw, err
}

// Healthz 检查 SimpleOps 是否活着（不需要登录）。
func (c *Client) Healthz(ctx context.Context) error {
	return c.do(ctx, "GET", "/healthz", nil, nil)
}

// do 发一个 JSON 请求，把返回解到 out（out 为 nil 时丢弃）。
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return c.send(req, out)
}

func (c *Client) send(req *http.Request, out any) error {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("X-Operator", url.QueryEscape("simpleops-eval 评测程序"))
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return readAPIError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func readAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(raw, &e)
	if e.Error == "" {
		e.Error = strings.TrimSpace(string(raw))
	}
	return &APIError{Status: resp.StatusCode, Message: e.Error, Code: e.Code}
}

// readSSE 逐条读 SSE 事件，handle 返回 false 时停止。以冒号开头的行是心跳，忽略。
func readSSE(r io.Reader, handle func(event string, data []byte) bool) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024) // 单条事件可能很长（done 里带全部来源）
	var event string
	var data bytes.Buffer
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if event != "" || data.Len() > 0 {
				if !handle(event, data.Bytes()) {
					return nil
				}
			}
			event = ""
			data.Reset()
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return errors.New("事件流在 done 之前就断了")
}

package task

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// 本文件是外部 job 推送入口：项目自己的发布、备份、批处理 job 跑完后，把结果推给 SimpleOps，
// 触发条件符合的事件任务（例如“发布失败时查一下服务状态”）。
//
//	POST /api/v1/task-hooks/<项目>/<环境>/<入口名>
//	Authorization: Bearer <令牌>
//	{"job": "deploy storefront", "status": "failed", "message": "...", "url": "...", "details": {...}}
//
// 和告警来源一样，每个入口一个令牌：令牌只在新建时显示一次，库里只存 SHA-256；没带对令牌一律拒绝。
// 推送的内容是外部系统写的，交给 Agent 时放在引用块里，并要求只当线索、不照做里面的话。

// ErrHookAuth 表示推送没带令牌或令牌不对。
var ErrHookAuth = errors.New("推送入口令牌无效")

// Hook 是一个外部 job 推送入口（表 task_hooks）。
type Hook struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	ProjectID      string     `json:"project_id"`
	Environment    string     `json:"environment"`
	HookID         string     `json:"hook_id"`
	Name           string     `json:"name"`
	TokenHash      string     `json:"-"`
	TokenHint      string     `json:"token_hint"`
	LastReceivedAt *time.Time `json:"last_received_at,omitempty"`
	LastPayload    *string    `json:"last_payload,omitempty"`
	CreatedBy      string     `json:"created_by"`
	CreatedAt      time.Time  `json:"created_at"`
	// UsedBy 是用到这个入口的事件任务（列表里显示，不存库）。
	UsedBy []string `gorm:"-" json:"used_by"`
}

// TableName 指定表名（0018_event_tasks.sql）。
func (Hook) TableName() string { return "task_hooks" }

// hookIDPattern 是入口名的写法：小写字母、数字、-，最长 40 个字符（出现在推送地址里）。
var hookIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// maxHookPayload 是一次推送最多多大；lastPayloadRunes 是存下来当试跑样例的部分最多多少字。
const (
	MaxHookPayload   = 64 << 10
	lastPayloadRunes = 4000
)

// hashToken 返回令牌的 SHA-256（十六进制）。
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateHook 新建推送入口，返回入口和令牌（令牌只在这里出现一次，库里只存哈希）。
func (s *Service) CreateHook(ctx context.Context, scope inventory.Scope, hookID, name, by string) (*Hook, string, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, "", fmt.Errorf("%w：%v", ErrInvalid, err)
	}
	hookID, name = strings.TrimSpace(hookID), strings.TrimSpace(name)
	switch {
	case !hookIDPattern.MatchString(hookID):
		return nil, "", fmt.Errorf("%w：入口名只能用小写字母、数字和 -，以字母或数字开头，最长 40 个字符（会出现在推送地址里）", ErrInvalid)
	case name == "" || utf8.RuneCountInString(name) > maxNameRunes || strings.ContainsAny(name, "\r\n"):
		return nil, "", fmt.Errorf("%w：名称不能为空，最多 %d 个字", ErrInvalid, maxNameRunes)
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	token := "sohk_" + base64.RawURLEncoding.EncodeToString(raw)
	h := &Hook{
		ProjectID: scope.ProjectID, Environment: scope.Environment, HookID: hookID, Name: name,
		TokenHash: hashToken(token), TokenHint: token[len(token)-4:], CreatedBy: by, UsedBy: []string{},
	}
	if err := s.db.WithContext(ctx).Create(h).Error; err != nil {
		if storage.IsUniqueViolation(err) {
			return nil, "", fmt.Errorf("%w：这个环境里已经有入口名“%s”了", ErrInvalid, hookID)
		}
		return nil, "", fmt.Errorf("保存推送入口失败: %w", err)
	}
	return h, token, nil
}

// ListHooks 列出环境的推送入口（不含令牌），带上用到它的事件任务。
func (s *Service) ListHooks(ctx context.Context, scope inventory.Scope) ([]Hook, error) {
	list := []Hook{}
	if err := s.db.WithContext(ctx).Omit("token_hash").Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment).
		Order("hook_id").Find(&list).Error; err != nil {
		return nil, err
	}
	used := s.hookUsers(ctx, scope)
	for i := range list {
		list[i].UsedBy = used[list[i].HookID]
		if list[i].UsedBy == nil {
			list[i].UsedBy = []string{}
		}
	}
	return list, nil
}

// hookUsers 返回 入口名 → 用到它的事件任务（“#3「发布失败时检查」”）。
func (s *Service) hookUsers(ctx context.Context, scope inventory.Scope) map[string][]string {
	var tasks []Task
	s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND trigger_kind = ?", scope.ProjectID, scope.Environment, TriggerEvent).
		Order("id").Find(&tasks)
	out := map[string][]string{}
	for _, t := range tasks {
		if t.EventSpec != nil && t.EventSpec.Kind == EventJob {
			out[t.EventSpec.HookID] = append(out[t.EventSpec.HookID], fmt.Sprintf("#%d「%s」", t.ID, t.Name))
		}
	}
	return out
}

// DeleteHook 删除推送入口。还有事件任务用它时不能删（先改掉那些任务）。
func (s *Service) DeleteHook(ctx context.Context, id uint) (*Hook, error) {
	var h Hook
	if err := s.db.WithContext(ctx).First(&h, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w：推送入口 #%d 不存在", ErrNotFound, id)
		}
		return nil, err
	}
	scope := inventory.Scope{ProjectID: h.ProjectID, Environment: h.Environment}
	if users := s.hookUsers(ctx, scope)[h.HookID]; len(users) > 0 {
		return nil, fmt.Errorf("%w：任务 %s 还在用这个入口，先改掉它们再删", ErrState, strings.Join(users, "、"))
	}
	if err := s.db.WithContext(ctx).Delete(&Hook{}, id).Error; err != nil {
		return nil, err
	}
	return &h, nil
}

// hookByID 按入口名找推送入口。
func (s *Service) hookByID(ctx context.Context, scope inventory.Scope, hookID string) (*Hook, error) {
	var h Hook
	err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND hook_id = ?", scope.ProjectID, scope.Environment, hookID).First(&h).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("%w：推送入口“%s”不存在", ErrNotFound, hookID)
	}
	return &h, err
}

// JobPayload 是外部 job 推送的内容。只有 status 有固定含义，别的都只是给 Agent 看的线索。
type JobPayload struct {
	Job        string          `json:"job"`                   // job 名称，例如“deploy storefront”
	Status     string          `json:"status"`                // success / failed（也认 succeeded、ok、error、failure 等写法）
	Message    string          `json:"message,omitempty"`     // 一句话结果或报错
	URL        string          `json:"url,omitempty"`         // job 的日志 / 流水线地址
	StartedAt  string          `json:"started_at,omitempty"`  // 开始时间（原样保存）
	FinishedAt string          `json:"finished_at,omitempty"` // 结束时间（原样保存）
	Details    json.RawMessage `json:"details,omitempty"`     // 其它内容（任意 JSON），截短后交给 Agent
}

// normalizeJobStatus 把各种写法的结果归成 success / failed / other。
func normalizeJobStatus(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "success", "succeeded", "successful", "ok", "passed", "pass", "done", "completed", "0":
		return "success"
	case "failed", "failure", "fail", "error", "errored", "broken", "aborted", "timeout", "timed_out", "cancelled", "canceled":
		return "failed"
	}
	return "other"
}

// jobStatusName 是 job 结果的中文。
func jobStatusName(st string) string {
	switch st {
	case "success":
		return "成功"
	case "failed":
		return "失败"
	}
	return "其他"
}

// ReceiveHook 处理一次外部 job 推送：核对令牌、记下这次内容（试跑当样例），再交给条件符合的事件任务。
// 返回排上队和没执行（上一次没跑完、到了每天上限）的次数。
func (s *Service) ReceiveHook(ctx context.Context, scope inventory.Scope, hookID, token string, body []byte) (*Hook, int, int, error) {
	h, err := s.hookByID(ctx, scope, hookID)
	if err != nil {
		return nil, 0, 0, err
	}
	if token == "" || subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(h.TokenHash)) != 1 {
		return nil, 0, 0, ErrHookAuth
	}
	var p JobPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, 0, 0, fmt.Errorf("%w：推送内容要是 JSON，例如 {\"job\":\"deploy\",\"status\":\"failed\",\"message\":\"...\"}：%v", ErrInvalid, err)
	}
	if strings.TrimSpace(p.Status) == "" {
		return nil, 0, 0, fmt.Errorf("%w：推送内容缺少 status（success / failed）", ErrInvalid)
	}
	now := s.now()
	stored := cutText(string(body), lastPayloadRunes)
	s.db.WithContext(ctx).Model(&Hook{}).Where("id = ?", h.ID).Updates(map[string]any{"last_received_at": now, "last_payload": stored})
	h.LastReceivedAt, h.LastPayload = &now, &stored
	queued, skipped := s.Emit(ctx, hookEvent(h, p))
	return h, queued, skipped, nil
}

// hookEvent 把一次推送写成“外部 job 推送结果”事件。
func hookEvent(h *Hook, p JobPayload) Event {
	status := normalizeJobStatus(p.Status)
	job := strings.TrimSpace(p.Job)
	if job == "" {
		job = h.Name
	}
	job = cutText(oneLine(job), 100)
	var d strings.Builder
	fmt.Fprintf(&d, "- 推送入口：%s（%s）\n- job：%s\n- 结果：%s（推送里写的是 %s）\n", h.Name, h.HookID, job, jobStatusName(status), cutText(oneLine(p.Status), 40))
	if p.Message != "" {
		fmt.Fprintf(&d, "- 说明：%s\n", cutText(oneLine(p.Message), 1000))
	}
	if p.StartedAt != "" || p.FinishedAt != "" {
		fmt.Fprintf(&d, "- 时间：%s ～ %s\n", cutText(oneLine(p.StartedAt), 40), cutText(oneLine(p.FinishedAt), 40))
	}
	if p.URL != "" {
		fmt.Fprintf(&d, "- 地址：%s\n", cutText(oneLine(p.URL), 300))
	}
	if len(p.Details) > 0 && string(p.Details) != "null" {
		fmt.Fprintf(&d, "- 其它内容：%s\n", cutText(oneLine(compactJSON(p.Details)), 2000))
	}
	return Event{
		Kind: EventJob, ProjectID: h.ProjectID, Environment: h.Environment, Ref: "hook:" + h.HookID,
		Title:  fmt.Sprintf("推送入口「%s」：%s（%s）", h.Name, job, jobStatusName(status)),
		HookID: h.HookID, JobStatus: status, Details: d.String(),
	}
}

// oneLine 把换行换成空格（推送内容放进一行列表项里，不能借换行冒充别的内容）。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// compactJSON 把 JSON 压成一行，键按字母排（解析不了就原样返回）。
func compactJSON(raw json.RawMessage) string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	if m, ok := v.(map[string]any); ok {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			b, _ := json.Marshal(m[k])
			parts = append(parts, fmt.Sprintf("%q: %s", k, b))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

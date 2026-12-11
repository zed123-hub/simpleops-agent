package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件是“一句话建任务”：任务页顶部输入一句话（例如“每月第一个工作日把上个月 CPU 和网络收发做成报告发给我”），
// 让模型把表单填好。草稿不会保存，人在表单里核对、改好后点保存才建任务（定时任务照常要先试跑）。

// Completer 用默认模型做一次不带工具的问答（chat.Service 提供）。
type Completer interface {
	Complete(ctx context.Context, scope inventory.Scope, system, user, kind string) (string, error)
}

// SkillInfo 是给模型参考的技能（名字和适用场景）。
type SkillInfo struct {
	ID          uint
	Name        string
	Description string
}

// Draft 是模型填好的表单，以及需要人核对的地方。
type Draft struct {
	Input Input  `json:"input"`
	Note  string `json:"note"`            // 模型说的需要核对的地方
	Issue string `json:"issue,omitempty"` // 草稿哪里还不合法（例如时间没说清），保存前要改
}

// ErrDraft 表示模型没给出能用的草稿。
var ErrDraft = errors.New("没能把这句话填成任务")

const maxDraftRunes = 500

const draftSystem = `你是 SimpleOps 的任务助手，负责把运维人员的一句话填成“任务草稿”。任务由 Agent 用只读工具（查监控、只读命令、知识库等）在指定时间查一件事，结论按通知规则发给负责人。
只输出一个 JSON 对象，不要任何解释或代码块标记。字段：
{
  "name": "任务名称，20 字以内",
  "instructions": "要做的事：写清楚查什么对象、哪些指标、什么时间段、什么算异常（阈值），分条写",
  "result_format": "结果格式（可以为空字符串）",
  "trigger_kind": "schedule（定时，反复运行）或 once（一次性）",
  "schedule": {"every": "day | week | month_day | month_workday | hours", "time": "HH:MM", "weekdays": [1-7，周一=1], "day": 几号或第几个工作日, "hours": 每隔几小时(1,2,3,4,6,8,12)},
  "run_at": "一次性任务的执行时间 YYYY-MM-DD HH:MM（环境时区）；立即执行写空字符串",
  "notify_mode": "none（不通知）| always（每次都通知）| abnormal（只在异常或失败时通知）",
  "skills": ["要指定的技能名，只能从下面列出的技能里选，没有合适的就空数组"],
  "note": "需要人核对的地方（例如你猜的时间、阈值），一两句话；没有就空字符串"
}
规则：
- 报告类（“做成报告发给我”）用 always；巡检类（“有问题再告诉我”）用 abnormal；临时查一下用 once 且 run_at 为空、notify_mode 为 none。
- 没说时间的定时任务：报告默认 09:00，巡检默认 08:30，并在 note 里说明是你选的。
- “每月第一个工作日”用 month_workday、day=1；“每个工作日”用 week、weekdays=[1,2,3,4,5]。
- 不要编造不存在的技能，不要写修改类操作（重启、删除、扩容），任务只读。`

// DraftFromText 把一句话交给模型填成任务草稿。skills 是现有的技能（模型只能从中挑）。
func DraftFromText(ctx context.Context, c Completer, scope inventory.Scope, loc *time.Location, now time.Time,
	text string, skills []SkillInfo) (*Draft, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, fmt.Errorf("%w：先写一句话，说明什么时候、查什么、结果给谁", ErrInvalid)
	}
	if utf8.RuneCountInString(text) > maxDraftRunes {
		return nil, fmt.Errorf("%w：一句话最多 %d 个字，更长的说明直接填表单", ErrInvalid, maxDraftRunes)
	}
	var b strings.Builder
	b.WriteString(timeContext(now, loc))
	b.WriteString("\n现有技能：\n")
	if len(skills) == 0 {
		b.WriteString("（没有）\n")
	}
	for i, sk := range skills {
		if i >= 40 {
			break
		}
		fmt.Fprintf(&b, "- %s：%s\n", sk.Name, sk.Description)
	}
	b.WriteString("\n这句话是：\n")
	b.WriteString(text)

	out, err := c.Complete(ctx, scope, draftSystem, b.String(), chat.UsageKindTaskDraft)
	if err != nil {
		return nil, err
	}
	return parseDraft(out, loc, skills)
}

// draftJSON 是模型输出的格式。
type draftJSON struct {
	Name         string    `json:"name"`
	Instructions string    `json:"instructions"`
	ResultFormat string    `json:"result_format"`
	TriggerKind  string    `json:"trigger_kind"`
	Schedule     *Schedule `json:"schedule"`
	RunAt        string    `json:"run_at"`
	NotifyMode   string    `json:"notify_mode"`
	Skills       []string  `json:"skills"`
	Note         string    `json:"note"`
}

// parseDraft 从模型的回答里取出 JSON，换成表单内容。技能按名字找；时间按环境时区解析。
func parseDraft(out string, loc *time.Location, skills []SkillInfo) (*Draft, error) {
	start, end := strings.Index(out, "{"), strings.LastIndex(out, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("%w：模型没有按格式回答，直接填表单吧", ErrDraft)
	}
	var d draftJSON
	if err := json.Unmarshal([]byte(out[start:end+1]), &d); err != nil {
		return nil, fmt.Errorf("%w：模型的回答不是合法的 JSON，直接填表单吧", ErrDraft)
	}
	draft := &Draft{Note: strings.TrimSpace(d.Note)}
	in := &draft.Input
	in.Name, in.Instructions, in.ResultFormat = strings.TrimSpace(d.Name), strings.TrimSpace(d.Instructions), strings.TrimSpace(d.ResultFormat)
	in.NotifyMode = d.NotifyMode
	if in.NotifyMode != NotifyNone && in.NotifyMode != NotifyAlways && in.NotifyMode != NotifyAbnormal {
		in.NotifyMode = NotifyAbnormal
	}
	in.TriggerKind = d.TriggerKind
	var issues []string
	switch d.TriggerKind {
	case TriggerSchedule:
		if d.Schedule == nil {
			issues = append(issues, "没说清什么时候运行")
		} else {
			sched := *d.Schedule
			if err := sched.Validate(); err != nil {
				issues = append(issues, err.Error())
			}
			in.Schedule = &sched
		}
	case TriggerOnce:
		if at := strings.TrimSpace(d.RunAt); at != "" {
			t, err := time.ParseInLocation("2006-01-02 15:04", at, loc)
			if err != nil {
				issues = append(issues, "执行时间没写对："+at)
			} else {
				in.RunAt = &t
			}
		}
	default:
		in.TriggerKind = TriggerOnce
		issues = append(issues, "没看出是定时还是一次性，先按一次性填了")
	}
	byName := map[string]uint{}
	for _, sk := range skills {
		byName[sk.Name] = sk.ID
	}
	for _, name := range d.Skills {
		if id, ok := byName[strings.TrimSpace(name)]; ok {
			in.SkillIDs = append(in.SkillIDs, id)
		}
	}
	in.SkillIDs = uniqueIDs(in.SkillIDs)
	if in.Name == "" || in.Instructions == "" {
		issues = append(issues, "名称或要做的事没填出来")
	}
	draft.Issue = strings.Join(issues, "；")
	return draft, nil
}

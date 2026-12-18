package task

import (
	"context"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// recordingCompleter 记下交给模型的系统提示词和问题，回一个固定的草稿。
type recordingCompleter struct{ system, user string }

func (c *recordingCompleter) Complete(_ context.Context, _ inventory.Scope, system, user, _ string) (string, error) {
	c.system, c.user = system, user
	return `{"name":"每日磁盘巡检","instructions":"查磁盘","trigger_kind":"once","notify_mode":"none"}`, nil
}

// 提示词快照：任务运行时交给 Agent 的问题、一句话建任务的提示词、内置任务的说明。
func TestTaskPromptGolden(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Tokyo")
	now := time.Date(2026, 12, 9, 1, 30, 0, 0, time.UTC) // 东京周三 10:30

	plain := &Task{Name: "每日磁盘巡检", Instructions: "1. 查所有主机的磁盘使用率\n2. 超过 85% 算异常"}
	prompttest.Golden(t, "task-question-plain", buildQuestion(plain, &Run{TriggerDetail: "定时：每天 09:00"}, now, loc))

	withAll := &Task{Name: "故障后复查", Instructions: "复查故障对象", ResultFormat: "表格：对象、数值、判断", SkillIDs: []uint{3}}
	ev := &Event{Kind: EventIncidentNew, Title: "故障 #5「磁盘使用率超过 90%」（严重）", Details: "web-01 /var 93%\n持续 10 分钟\n"}
	prompttest.Golden(t, "task-question-event", buildQuestion(withAll, &Run{TriggerDetail: "事件：新故障", EventData: ev}, now, loc))

	sample := *ev
	sample.Sample = true
	prompttest.Golden(t, "task-question-sample", buildQuestion(plain, &Run{TriggerDetail: "试跑", EventData: &sample}, now, loc))

	c := &recordingCompleter{}
	if _, err := DraftFromText(context.Background(), c, inventory.Scope{ProjectID: "demo", Environment: "dev"}, loc, now,
		"每天早上看看磁盘，有问题告诉我", []SkillInfo{{ID: 1, Name: "主机磁盘满排查", Description: "磁盘使用率高"}}); err != nil {
		t.Fatal(err)
	}
	prompttest.Golden(t, "task-draft-system", c.system)
	prompttest.Golden(t, "task-draft-user", c.user)
	if _, err := DraftFromText(context.Background(), c, inventory.Scope{}, loc, now, "明天下午三点查一下 CPU", nil); err != nil {
		t.Fatal(err)
	}
	prompttest.Golden(t, "task-draft-user-noskills", c.user)
	prompttest.Golden(t, "task-builtin-instructions", investigationInstructions)
}

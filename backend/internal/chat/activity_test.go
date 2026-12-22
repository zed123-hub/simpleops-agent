package chat

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

func activityOf(t *testing.T, e event.Event) event.Activity {
	t.Helper()
	a, ok := e.Data.(event.Activity)
	if !ok || e.Type != event.TypeActivity {
		t.Fatalf("不是小字提示事件：%+v", e)
	}
	return a
}

// 进行中的回答：小字提示按出现时的正文长度定位置，同一个 ID 再发只更新状态（位置不变），
// 补发记录里同一行只留最新一条；清空草稿时文字去掉、提示留着并挪到最前面。
func TestLiveTurnMergesActivities(t *testing.T) {
	lt := &liveTurn{subs: map[chan event.Event]bool{}}
	lt.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{ID: "fold", Type: "memory.compact", Title: "压缩了前面的对话", Pos: event.PosStart}})
	lt.publish(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "先查一下"}})
	lt.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{ID: "a1", Type: "agent.dispatch", Title: "派活：查日志", Status: "查询中",
		Ref: &event.ActivityRef{Kind: "agent", ID: "1"}, Pos: 999}})
	lt.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{ID: "a1", Type: "agent.dispatch", Title: "派活：查日志", Status: "已交报告",
		Data: json.RawMessage(`{"n":1}`)}})
	got := lt.activitySnapshot()
	if len(got) != 2 || got[0].Pos != 0 || got[1].Pos != 4 || got[1].Status != "已交报告" || got[1].Ref == nil || string(got[1].Data) != `{"n":1}` {
		t.Fatalf("合并结果不对：%+v", got)
	}
	count := 0
	for _, e := range lt.log {
		if e.Type == event.TypeActivity && activityOf(t, e).ID == "a1" {
			count++
			if activityOf(t, e).Status != "已交报告" {
				t.Fatalf("补发记录里应是最新状态：%+v", e)
			}
		}
	}
	if count != 1 {
		t.Fatalf("补发记录里同一行只留一条：%d", count)
	}

	lt.publish(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "，再说"}})
	lt.publish(event.Event{Type: event.TypeDraftReset, Data: struct{}{}})
	for _, e := range lt.log {
		if e.Type == event.TypeAnswerDelta {
			t.Fatalf("清空草稿后不该再补发文字：%+v", e)
		}
	}
	if got := lt.activitySnapshot(); len(got) != 2 || got[1].Pos != 0 {
		t.Fatalf("清空草稿后提示应挪到正文最前面：%+v", got)
	}
	lt.publish(event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: "结论：正常"}})
	lt.publish(event.Event{Type: event.TypeActivity, Data: event.Activity{ID: "r1", Type: "memory.recall", Title: "用到 2 条项目记忆"}})
	if got := lt.activitySnapshot(); len(got) != 3 || got[2].Pos != 5 {
		t.Fatalf("新提示按当时的正文长度（字数）定位置：%+v", got)
	}
}

// 答完以后改某一行：存进那条答复，读消息时带回来；别的会话的、用户消息的都改不了。
func TestSetMessageActivity(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "系统正常吗", nil)
	if err != nil {
		t.Fatal(err)
	}
	write := event.Activity{ID: "m7", Type: "memory.write", Direction: event.DirectionOut, Title: "收到纠正：redis 改成 6380 了", Status: "已生效",
		Ref: &event.ActivityRef{Kind: "memory", ID: "7"}, Pos: len([]rune(reply.Content))}
	if _, err := env.service.SetMessageActivity(ctx, conv.ID, reply.ID, write); err != nil {
		t.Fatal(err)
	}
	undo := write
	undo.Status, undo.Pos, undo.Ref = "已撤销", 0, nil
	merged, err := env.service.SetMessageActivity(ctx, conv.ID, reply.ID, undo)
	if err != nil || merged.Status != "已撤销" || merged.Pos != write.Pos || merged.Ref == nil {
		t.Fatalf("更新应保留位置和点开的对象：%+v %v", merged, err)
	}
	transcript, err := env.service.ListMessages(ctx, env.actor, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := transcript.Messages[len(transcript.Messages)-1]
	if len(last.Activities) != 1 || last.Activities[0].Status != "已撤销" {
		t.Fatalf("读消息时应带回小字提示：%+v", last.Activities)
	}
	question := transcript.Messages[len(transcript.Messages)-2]
	if _, err := env.service.SetMessageActivity(ctx, conv.ID, question.ID, write); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("用户消息上不能加：%v", err)
	}
	if _, err := env.service.SetMessageActivity(ctx, conv.ID+1, reply.ID, write); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("别的会话的消息改不了：%v", err)
	}
}

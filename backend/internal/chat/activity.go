package chat

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 本文件是答复正文里的“小字提示”（activities）在答完以后的修改。
//
// 回答进行中，提示通过 activity 事件推给页面，liveTurn 按 ID 合并（turns.go），答完随答复存进 messages.activities。
// 答完以后还会变的（例如撤销一条记忆、给答复点了纠正），用 SetMessageActivity 改存下来的那一列；
// 页面改的是自己手上的那份（接口返回新的一行），刷新后从消息里读到同样的结果。

// ErrMessageNotFound 表示消息不存在（或者不是这个会话的）。
var ErrMessageNotFound = errors.New("消息不存在")

// SetMessageActivity 把一行小字提示合并进一条已经存下来的助手消息：ID 已有就更新（位置不变），没有就加在后面。
// 新加的一行 Pos 填 event.PosStart 表示放在正文最前面，其余按调用方给的位置（例如正文末尾）。
// 多个请求同时改同一条消息时按行锁排队，不会互相覆盖。返回合并后的这一行。
func (s *Service) SetMessageActivity(ctx context.Context, conversationID, messageID uint, a event.Activity) (event.Activity, error) {
	if a.ID == "" {
		return a, errors.New("小字提示缺少 ID")
	}
	if a.Pos == event.PosStart || a.Pos < 0 {
		a.Pos = 0
	}
	var merged event.Activity
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var msg Message
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "activities").
			Where("id = ? AND conversation_id = ? AND role = ?", messageID, conversationID, RoleAssistant).
			Take(&msg).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrMessageNotFound
		}
		if err != nil {
			return err
		}
		msg.Activities = event.MergeActivity(msg.Activities, a)
		for _, x := range msg.Activities {
			if x.ID == a.ID {
				merged = x
			}
		}
		return tx.Model(&Message{ID: msg.ID}).Select("activities").Updates(&Message{Activities: msg.Activities}).Error
	})
	if err != nil && !errors.Is(err, ErrMessageNotFound) {
		return merged, fmt.Errorf("保存小字提示失败: %w", err)
	}
	return merged, err
}

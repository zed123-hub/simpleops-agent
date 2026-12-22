package chat

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// 本文件是会话压缩的记录（迁移 0033 的 conversation_memory_folds）。
//
// 会话变长以后，较早的消息在回答结束后压缩进摘要（memory.go 的 foldMemory），会话上只存最新的一份摘要。
// 每次压缩都要在对话里看得到：每压缩一次记一行，下一条答复开头显示一条小字提示
// “压缩了前面的对话 · 摘要已更新”，点开在右侧“记忆”页签看那一次的摘要和压缩前后的 token。
// 会话压缩不是个人记忆，故障调查、任务的会话一样提示。

// MemoryFold 是一次会话压缩。
type MemoryFold struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	ConversationID uint      `json:"conversation_id"`
	UntilMessageID uint      `json:"until_message_id"` // 并到哪条消息为止
	Folded         int       `json:"folded"`           // 这次并进去几条
	TokensBefore   int       `json:"tokens_before"`    // 压缩前（这几条加上原来的摘要）约多少 token
	TokensAfter    int       `json:"tokens_after"`     // 压缩后的摘要约多少 token
	Summary        string    `json:"summary"`
	Shown          bool      `json:"-"` // 已经在某条答复里提示过
	CreatedAt      time.Time `json:"created_at"`
}

// TableName 固定表名。
func (MemoryFold) TableName() string { return "conversation_memory_folds" }

// recordFold 记下一次压缩。失败只写日志：摘要已经存好了，少一条提示不影响回答。
func (s *Service) recordFold(ctx context.Context, f MemoryFold) {
	if err := s.db.WithContext(ctx).Create(&f).Error; err != nil {
		log.Printf("会话 #%d：记录这次压缩失败：%v", f.ConversationID, err)
	}
}

// showCompaction 上一轮之后压缩过会话时，在这一轮答复开头提示一次（有几次没提示过的只提示最新的一次）。
func (s *Service) showCompaction(ctx context.Context, conversationID uint, publish event.Sink) {
	var folds []MemoryFold
	if err := s.db.WithContext(ctx).Where("conversation_id = ? AND shown = false", conversationID).
		Order("id").Find(&folds).Error; err != nil || len(folds) == 0 {
		return
	}
	ids := make([]uint, 0, len(folds))
	for _, f := range folds {
		ids = append(ids, f.ID)
	}
	if err := s.db.WithContext(ctx).Model(&MemoryFold{}).Where("id IN ?", ids).Update("shown", true).Error; err != nil {
		log.Printf("会话 #%d：标记压缩已提示失败：%v", conversationID, err)
		return
	}
	last := folds[len(folds)-1]
	publish(event.Event{Type: event.TypeActivity, Data: event.Activity{
		ID: fmt.Sprintf("memory-fold-%d", last.ID), Type: activityMemoryCompact, Direction: event.DirectionOut,
		Title: "压缩了前面的对话", Status: "摘要已更新",
		// fold:会话:压缩记录（右侧“记忆”页签按它取详情）
		Ref: &event.ActivityRef{Kind: activityRefMemory, ID: fmt.Sprintf("fold:%d:%d", conversationID, last.ID)}, Pos: event.PosStart,
	}})
}

// ErrFoldNotFound 表示没有这次压缩（或不是这个会话的）。
var ErrFoldNotFound = errors.New("没有这次压缩记录")

// GetFold 取一次压缩的详情（右侧“记忆”页签里看）。能看这个会话的人才能看。
func (s *Service) GetFold(ctx context.Context, a Actor, conversationID, foldID uint) (*MemoryFold, error) {
	if _, err := s.conversationFor(ctx, a, conversationID); err != nil {
		return nil, err
	}
	var f MemoryFold
	err := s.db.WithContext(ctx).Where("id = ? AND conversation_id = ?", foldID, conversationID).Take(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrFoldNotFound
	}
	return &f, err
}

package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 本文件是运维开发助手（devwork 包，docs/design/27）用到的会话功能：每次起草新建一个会话，
// 起草完从答复里读来源（发布进知识库时把 [E编号] 换成文末的来源说明），删除开发单时一起删掉会话。
// 起草会话和故障调查、任务运行的会话一样归环境、全队共享，不出现在左侧会话列表里。

// CreateDevWorkConversation 为开发单的一次起草新建会话。
func (s *Service) CreateDevWorkConversation(ctx context.Context, scope inventory.Scope, title string) (*Conversation, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "开发助手"
	}
	if utf8.RuneCountInString(title) > maxTitleLength {
		title = string([]rune(title)[:maxTitleLength-1]) + "…"
	}
	name := "开发助手"
	conv := &Conversation{ProjectID: scope.ProjectID, Environment: scope.Environment, Title: title, Kind: KindDevWork, OwnerName: &name}
	if err := s.db.WithContext(ctx).Create(conv).Error; err != nil {
		return nil, fmt.Errorf("保存会话失败: %w", err)
	}
	return conv, nil
}

// DeleteDevWorkConversations 删除开发单的起草会话（删除开发单时调用）。正在回答的跳过，返回删掉了几个。
func (s *Service) DeleteDevWorkConversations(ctx context.Context, ids []uint) (int, error) {
	n := 0
	for _, id := range ids {
		conv, err := s.getConversation(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return n, err
		}
		if conv.Kind != KindDevWork {
			continue
		}
		if err := s.deleteConversation(ctx, id); err != nil {
			if errors.Is(err, ErrTurnRunning) {
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// MessageSources 读一条答复的来源（只给开发助手的起草会话用）。
func (s *Service) MessageSources(ctx context.Context, messageID uint) (*evidence.SourceReport, error) {
	var msg Message
	err := s.db.WithContext(ctx).Select("id", "conversation_id", "sources").First(&msg, messageID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	conv, err := s.getConversation(ctx, msg.ConversationID)
	if err != nil {
		return nil, err
	}
	if conv.Kind != KindDevWork {
		return nil, ErrNotFound
	}
	return msg.Sources, nil
}

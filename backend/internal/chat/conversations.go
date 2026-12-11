package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/skill"
)

// 本文件是会话的管理：新建、列出、改名、移动到文件夹、删除。
// 每个方法都带调用者（Actor），普通会话只有主人能用，规则见 actor.go。

// maxTitleLength 是会话标题和文件夹名的最大字数。
const maxTitleLength = 100

// DefaultTitle 是没给标题时新会话的标题（和侧栏入口“新对话”一致）。
// 第一次提问后会改成问题本身（renameIfNew）。
const DefaultTitle = "新对话"

// isDefaultTitle 判断标题是不是默认标题（还没问过问题、也没人改过名）。
func isDefaultTitle(title string) bool {
	return title == DefaultTitle
}

// CreateConversation 新建一个普通会话，主人是调用者。项目环境必须在资源登记里存在。
func (s *Service) CreateConversation(ctx context.Context, a Actor, scope inventory.Scope, title string) (*Conversation, error) {
	return s.createConversation(ctx, a, scope, title, KindChat)
}

// CreateIncidentConversation 为一个故障新建调查会话。它不出现在左侧会话列表里，在“故障”页面打开；
// 不属于任何账号（故障归环境，全队共享）。
func (s *Service) CreateIncidentConversation(ctx context.Context, scope inventory.Scope, title string) (*Conversation, error) {
	return s.createConversation(ctx, SystemActor, scope, title, KindIncident)
}

// CreateTaskConversation 为任务的一次运行新建会话。和故障调查会话一样不属于任何账号、全队共享，
// 在“任务”页面打开。skillIDs 是任务指定的技能，在这个会话里固定加载（和页面上“本会话指定”一样）。
func (s *Service) CreateTaskConversation(ctx context.Context, scope inventory.Scope, title string, skillIDs []uint) (*Conversation, error) {
	conv, err := s.createConversation(ctx, SystemActor, scope, title, KindTask)
	if err != nil {
		return nil, err
	}
	if s.settings.Skills != nil {
		for _, id := range skillIDs {
			// 技能后来被删掉了就跳过，任务照样跑（运行记录里看得出没用上）。
			if err := s.settings.Skills.SetConversationMode(ctx, conv.ID, id, skill.ModeInclude); err != nil && !errors.Is(err, skill.ErrNotFound) {
				return nil, fmt.Errorf("给任务会话指定技能失败: %w", err)
			}
		}
	}
	return conv, nil
}

// DeleteTaskConversations 删除任务运行的会话（删除任务时调用）。正在回答的跳过，返回删掉了几个。
func (s *Service) DeleteTaskConversations(ctx context.Context, ids []uint) (int, error) {
	n := 0
	for _, id := range ids {
		conv, err := s.getConversation(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return n, err
		}
		if conv.Kind != KindTask {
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

func (s *Service) createConversation(ctx context.Context, a Actor, scope inventory.Scope, title, kind string) (*Conversation, error) {
	if _, err := s.inventory.Environment(scope); err != nil {
		return nil, err
	}
	if strings.TrimSpace(title) == "" {
		title = DefaultTitle
	}
	if utf8.RuneCountInString(title) > maxTitleLength {
		title = string([]rune(title)[:maxTitleLength-1]) + "…"
	}
	conv := &Conversation{ProjectID: scope.ProjectID, Environment: scope.Environment, Title: title, Kind: kind}
	if kind == KindIncident || kind == KindTask {
		name := "系统"
		conv.OwnerName = &name
	} else {
		conv.OwnerID, conv.OwnerName = a.ownerFields()
	}
	if err := s.db.WithContext(ctx).Create(conv).Error; err != nil {
		return nil, fmt.Errorf("保存会话失败: %w", err)
	}
	return conv, nil
}

// ListConversations 列出调用者在某个项目环境的普通会话，最近活跃的在前。页面按 folder_id 分组显示。
// 只列自己的（安装令牌、本机开发列出全部）；故障的调查会话不在这里列出（在“故障”页面里看）。
// 有进行中回答的会话标上 Answering，侧栏显示“回答中”。
func (s *Service) ListConversations(ctx context.Context, a Actor, scope inventory.Scope) ([]Conversation, error) {
	list := []Conversation{}
	q := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ? AND kind = ?", scope.ProjectID, scope.Environment, KindChat)
	if !a.All {
		q = q.Where("owner_id = ?", a.UserID)
	}
	if err := q.Order("updated_at DESC").Limit(500).Find(&list).Error; err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return list, nil
	}
	ids := make([]uint, len(list))
	for i := range list {
		ids[i] = list[i].ID
	}
	var busy []uint
	if err := s.db.WithContext(ctx).Model(&Turn{}).Where("conversation_id IN ? AND status IN ?", ids, activeStatuses).
		Pluck("conversation_id", &busy).Error; err != nil {
		return nil, err
	}
	answering := map[uint]bool{}
	for _, id := range busy {
		answering[id] = true
	}
	for i := range list {
		list[i].Answering = answering[list[i].ID]
	}
	return list, nil
}

// Memory 是会话的记忆摘要（页面上“较早的 N 条已压缩成摘要”）。
type Memory struct {
	Summary string `json:"summary"`
	// UntilMessageID 是已经并进摘要的最后一条消息；页面在它后面画一条分隔线。
	UntilMessageID uint       `json:"until_message_id"`
	Folded         int        `json:"folded"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
}

// Transcript 是打开一个会话时页面需要的全部内容：消息、记忆摘要、进行中的回答。
type Transcript struct {
	Messages []Message  `json:"messages"`
	Memory   *Memory    `json:"memory"` // 还没有摘要时为 null
	Turn     *TurnState `json:"turn"`   // 没有进行中的回答时为 null
}

// ListMessages 返回会话的全部消息（按时间顺序），以及记忆摘要和进行中的回答。
func (s *Service) ListMessages(ctx context.Context, a Actor, conversationID uint) (*Transcript, error) {
	conv, err := s.conversationFor(ctx, a, conversationID)
	if err != nil {
		return nil, err
	}
	out := &Transcript{Messages: []Message{}}
	if err := s.db.WithContext(ctx).Where("conversation_id = ?", conversationID).Order("id").Find(&out.Messages).Error; err != nil {
		return nil, err
	}
	attachments, err := s.attachmentsByMessage(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	for i := range out.Messages {
		out.Messages[i].Attachments = attachments[out.Messages[i].ID]
	}
	if conv.MemoryFolded > 0 && conv.MemorySummary != "" {
		out.Memory = &Memory{Summary: conv.MemorySummary, UntilMessageID: conv.MemoryUntil,
			Folded: conv.MemoryFolded, UpdatedAt: conv.MemoryUpdatedAt}
	}
	out.Turn, err = s.turns.state(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if out.Turn != nil {
		out.Turn.CanStop = a.canStop(out.Turn.AskedByID)
	}
	return out, nil
}

// RenameConversation 修改会话标题。
func (s *Service) RenameConversation(ctx context.Context, a Actor, id uint, title string) (*Conversation, error) {
	title, err := cleanName(title, "会话标题")
	if err != nil {
		return nil, err
	}
	conv, err := s.conversationFor(ctx, a, id)
	if err != nil {
		return nil, err
	}
	// 用 UpdateColumn：只改标题，不刷新 updated_at，会话在列表里的位置不变。
	if err := s.db.WithContext(ctx).Model(conv).UpdateColumn("title", title).Error; err != nil {
		return nil, fmt.Errorf("修改会话标题失败: %w", err)
	}
	return conv, nil
}

// MoveConversation 把会话移到文件夹里。folderID 为 0 表示移出文件夹（放回“未归类”）。
// 文件夹必须和会话属于同一个项目环境、同一个主人。
func (s *Service) MoveConversation(ctx context.Context, a Actor, id uint, folderID uint) (*Conversation, error) {
	conv, err := s.conversationFor(ctx, a, id)
	if err != nil {
		return nil, err
	}
	var target *uint
	if folderID != 0 {
		folder, err := s.folderFor(ctx, a, folderID)
		if err != nil {
			return nil, err
		}
		if folder.ProjectID != conv.ProjectID || folder.Environment != conv.Environment {
			return nil, errors.New("文件夹和会话不属于同一个项目环境")
		}
		if !sameOwner(folder.OwnerID, conv.OwnerID) {
			return nil, errors.New("只能移到自己的文件夹里")
		}
		target = &folder.ID
	}
	if err := s.db.WithContext(ctx).Model(conv).UpdateColumn("folder_id", target).Error; err != nil {
		return nil, fmt.Errorf("移动会话失败: %w", err)
	}
	conv.FolderID = target
	return conv, nil
}

// SetConversationModel 设置会话用哪个模型，modelID 为 0 表示跟随默认模型。
// 模型是否存在、能不能用由调用方（接口层，问 llm 服务）先检查。只影响之后的提问，不改动已有答复。
func (s *Service) SetConversationModel(ctx context.Context, a Actor, id uint, modelID uint) (*Conversation, error) {
	conv, err := s.conversationFor(ctx, a, id)
	if err != nil {
		return nil, err
	}
	var target *uint
	if modelID != 0 {
		target = &modelID
	}
	// UpdateColumn：不刷新 updated_at，会话在列表里的位置不变。
	if err := s.db.WithContext(ctx).Model(conv).UpdateColumn("model_id", target).Error; err != nil {
		return nil, fmt.Errorf("设置会话模型失败: %w", err)
	}
	conv.ModelID = target
	return conv, nil
}

// ForgetModel 在模型配置被删除后调用：选了它的会话改回跟随默认模型。
func (s *Service) ForgetModel(ctx context.Context, modelID uint) error {
	return s.db.WithContext(ctx).Model(&Conversation{}).Where("model_id = ?", modelID).
		UpdateColumn("model_id", nil).Error
}

// DeleteConversation 删除会话和它的全部消息（不能恢复）。正在回答的会话不能删，先停止。
func (s *Service) DeleteConversation(ctx context.Context, a Actor, id uint) error {
	conv, err := s.conversationFor(ctx, a, id)
	if err != nil {
		return err
	}
	if conv.Kind == KindIncident {
		return errors.New("故障的调查会话不能单独删除")
	}
	if conv.Kind == KindTask {
		return errors.New("任务的运行会话不能单独删除，删除任务时一起删掉")
	}
	if conv.Kind == KindDevWork {
		return errors.New("开发助手的起草会话不能单独删除，删除开发单时一起删掉")
	}
	return s.deleteConversation(ctx, id)
}

// deleteConversation 删除会话和它的全部消息、回答记录、附件、技能设置（不检查权限）。
func (s *Service) deleteConversation(ctx context.Context, id uint) error {
	if state, err := s.turns.state(ctx, id); err != nil {
		return err
	} else if state != nil {
		return ErrTurnRunning
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("conversation_id = ?", id).Delete(&Turn{}).Error; err != nil {
			return fmt.Errorf("删除会话的回答记录失败: %w", err)
		}
		if err := tx.Where("conversation_id = ?", id).Delete(&Message{}).Error; err != nil {
			return fmt.Errorf("删除会话消息失败: %w", err)
		}
		// 附件一起删；原件没人引用后由定期清理删掉。
		if err := tx.Where("conversation_id = ?", id).Delete(&Attachment{}).Error; err != nil {
			return fmt.Errorf("删除会话附件失败: %w", err)
		}
		// 会话上指定、排除的技能设置一起删掉（技能本身不动）。
		if s.settings.Skills != nil {
			if err := tx.Where("conversation_id = ?", id).Delete(&skill.ConversationSkill{}).Error; err != nil {
				return fmt.Errorf("删除会话的技能设置失败: %w", err)
			}
		}
		if err := tx.Delete(&Conversation{}, id).Error; err != nil {
			return fmt.Errorf("删除会话失败: %w", err)
		}
		return nil
	})
}

// sameOwner 判断两个主人是否相同（都为空也算相同：安装令牌、本机开发建的）。
func sameOwner(a, b *uint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// cleanName 去掉首尾空白，并检查不为空、不过长。what 用在错误提示里。
func cleanName(name, what string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%s不能为空", what)
	}
	if utf8.RuneCountInString(name) > maxTitleLength {
		return "", fmt.Errorf("%s最多 %d 个字", what, maxTitleLength)
	}
	return name, nil
}

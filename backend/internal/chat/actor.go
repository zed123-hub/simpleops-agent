package chat

import (
	"context"
)

// 本文件是“谁能用哪个会话”。规则：
//
//   - 普通会话和会话文件夹属于建它的账号，只有主人能看、能提问、改名、移动、删除；
//     别的账号（包括管理员）在列表里看不到，按编号直接访问也当作不存在（返回 404，不透露有这个会话）；
//   - 故障调查会话归环境，全队共享：谁都能看、能追问，每条提问记下是谁问的；
//   - 服务器上的脚本（安装令牌）和本机开发模式能看所有会话（它们本来就是管理员身份，脚本要做部署检查）；
//   - 停止回答：只能停自己问的；自动调查发起的回答，运维及以上的账号可以停（见 turns.go 的 Stop）。
//
// 暂不做群聊和共享会话。个人记忆见 usermemory.go；运维事实放资源登记和知识库，团队共享、能核实来源。

// Actor 是调用对话服务的人。接口层按登录信息填写，故障自动调查用 SystemActor。
type Actor struct {
	// UserID 是登录的账号。0 表示不是账号：安装令牌、本机开发或系统（自动调查）。
	UserID uint
	// Name 是记在会话主人、提问人上的名字：用户名；安装令牌时是“安装令牌”（可带脚本说明）。
	Name string
	// All 表示能看所有会话（安装令牌、本机开发、系统）。
	All bool
	// CanStopSystem 表示能停止自动调查发起的回答（运维及以上）。
	CanStopSystem bool
	// Language 是提问人网页的界面语言（agent.NormalizeLanguage 归一过），本轮答复用这种语言写；为空表示中文。
	// 自动调查没有界面语言，用中文。
	Language string
}

// SystemActor 是故障自动调查用的身份：不属于任何账号，提问人记为“自动调查”。
var SystemActor = Actor{Name: "自动调查", All: true, CanStopSystem: true}

// ownerFields 返回新建会话、文件夹时要记的主人。不是账号时 owner_id 为空，只记名字。
func (a Actor) ownerFields() (*uint, *string) {
	name := a.Name
	if name == "" {
		name = "系统"
	}
	if a.UserID == 0 {
		return nil, &name
	}
	id := a.UserID
	return &id, &name
}

// askedBy 返回记在提问上的提问人。
func (a Actor) askedBy() (string, *uint) {
	name := a.Name
	if name == "" {
		name = "系统"
	}
	if a.UserID == 0 {
		return name, nil
	}
	id := a.UserID
	return name, &id
}

// owns 判断 ownerID 是不是这个账号。
func (a Actor) owns(ownerID *uint) bool {
	return a.UserID != 0 && ownerID != nil && *ownerID == a.UserID
}

// canUse 判断这个人能不能使用这个会话（查看、提问、改设置）。
func (a Actor) canUse(conv *Conversation) bool {
	return a.All || conv.shared() || a.owns(conv.OwnerID)
}

// canUseFolder 判断这个人能不能使用这个文件夹。
func (a Actor) canUseFolder(f *Folder) bool {
	return a.All || a.owns(f.OwnerID)
}

// conversationFor 读取会话并检查权限：会话不存在、或者不是这个人能用的，都返回 ErrNotFound。
func (s *Service) conversationFor(ctx context.Context, a Actor, id uint) (*Conversation, error) {
	conv, err := s.getConversation(ctx, id)
	if err != nil {
		return nil, err
	}
	if !a.canUse(conv) {
		return nil, ErrNotFound
	}
	return conv, nil
}

// folderFor 读取文件夹并检查权限。
func (s *Service) folderFor(ctx context.Context, a Actor, id uint) (*Folder, error) {
	folder, err := s.getFolder(ctx, id)
	if err != nil {
		return nil, err
	}
	if !a.canUseFolder(folder) {
		return nil, ErrFolderNotFound
	}
	return folder, nil
}

// CheckAccess 确认这个人能使用这个会话（会话技能等接口先调它）。
func (s *Service) CheckAccess(ctx context.Context, a Actor, conversationID uint) error {
	_, err := s.conversationFor(ctx, a, conversationID)
	return err
}

// CheckFolderAccess 确认这个人能使用这个文件夹（文件夹默认技能等接口先调它）。
func (s *Service) CheckFolderAccess(ctx context.Context, a Actor, folderID uint) error {
	_, err := s.folderFor(ctx, a, folderID)
	return err
}

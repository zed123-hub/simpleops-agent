package chat

import (
	"context"
	"errors"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

func TestRenameMoveAndDeleteConversation(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()

	conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if err != nil {
		t.Fatal(err)
	}
	if conv.Title != DefaultTitle {
		t.Fatalf("没给标题时应叫“%s”，得到 %q", DefaultTitle, conv.Title)
	}
	if _, err := env.service.Ask(ctx, env.actor, conv.ID, "你好", func(event.Event) {}); err != nil {
		t.Fatal(err)
	}
	if list, _ := env.service.ListConversations(ctx, env.actor, env.scope); len(list) != 1 || list[0].Title != "你好" {
		t.Fatalf("第一次提问后标题应改成问题，得到 %+v", list)
	}

	// 改名
	if _, err := env.service.RenameConversation(ctx, env.actor, conv.ID, "  CPU 排查  "); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	if _, err := env.service.RenameConversation(ctx, env.actor, conv.ID, "   "); err == nil {
		t.Fatal("空标题应被拒绝")
	}

	// 移进文件夹，再移出
	folder, err := env.service.CreateFolder(ctx, env.actor, env.scope, "日常巡检")
	if err != nil {
		t.Fatal(err)
	}
	moved, err := env.service.MoveConversation(ctx, env.actor, conv.ID, folder.ID)
	if err != nil || moved.FolderID == nil || *moved.FolderID != folder.ID {
		t.Fatalf("移进文件夹失败: %v %v", moved, err)
	}
	list, _ := env.service.ListConversations(ctx, env.actor, env.scope)
	if len(list) != 1 || list[0].Title != "CPU 排查" || list[0].FolderID == nil {
		t.Fatalf("列表里应看到新标题和文件夹，得到 %+v", list)
	}
	if moved, _ = env.service.MoveConversation(ctx, env.actor, conv.ID, 0); moved.FolderID != nil {
		t.Fatal("folder_id 为 0 应移出文件夹")
	}

	// 删除：消息一起删掉
	if err := env.service.DeleteConversation(ctx, env.actor, conv.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := env.service.ListMessages(ctx, env.actor, conv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后会话应不存在，得到 %v", err)
	}
	var left int64
	env.service.db.Model(&Message{}).Where("conversation_id = ?", conv.ID).Count(&left)
	if left != 0 {
		t.Fatalf("删除会话应同时删除消息，还剩 %d 条", left)
	}
}

func TestFolders(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()

	folder, err := env.service.CreateFolder(ctx, env.actor, env.scope, "故障复盘")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.service.CreateFolder(ctx, env.actor, env.scope, "故障复盘"); err == nil {
		t.Fatal("同名文件夹应被拒绝")
	}
	if _, err := env.service.CreateFolder(ctx, env.actor, inventory.Scope{ProjectID: "demo", Environment: "prod"}, "x"); err == nil {
		t.Fatal("不存在的环境不能建文件夹")
	}
	if _, err := env.service.RenameFolder(ctx, env.actor, folder.ID, "故障复盘 2026"); err != nil {
		t.Fatalf("文件夹改名失败: %v", err)
	}

	// 删除文件夹：里面的会话回到“未归类”，不被删除。
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "某次故障")
	if _, err := env.service.MoveConversation(ctx, env.actor, conv.ID, folder.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.service.DeleteFolder(ctx, env.actor, folder.ID); err != nil {
		t.Fatalf("删除文件夹失败: %v", err)
	}
	list, _ := env.service.ListConversations(ctx, env.actor, env.scope)
	if len(list) != 1 || list[0].FolderID != nil {
		t.Fatalf("删除文件夹后会话应保留并回到未归类，得到 %+v", list)
	}
	folders, _ := env.service.ListFolders(ctx, env.actor, env.scope)
	if len(folders) != 0 {
		t.Fatalf("文件夹应已删除，还剩 %d 个", len(folders))
	}
	if _, err := env.service.MoveConversation(ctx, env.actor, conv.ID, folder.ID); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("移到已删除的文件夹应报 ErrFolderNotFound，得到 %v", err)
	}
}

// 任务的运行会话：全队共享、不出现在侧栏、不能单独删，删除任务时一起删。
func TestTaskConversations(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	other := Actor{UserID: 2, Name: "lisi"}

	conv, err := env.service.CreateTaskConversation(ctx, env.scope, "任务「巡检」· 12-10 08:30", []uint{999})
	if err != nil || conv.Kind != KindTask || conv.OwnerName == nil || *conv.OwnerName != "系统" {
		t.Fatalf("运行会话应由系统建、不存在的技能忽略：%+v %v", conv, err)
	}
	if list, _ := env.service.ListConversations(ctx, env.actor, env.scope); len(list) != 0 {
		t.Fatalf("运行会话不应出现在侧栏：%+v", list)
	}
	if _, err := env.service.Ask(ctx, other, conv.ID, "再看一下 vm-01", func(event.Event) {}); err != nil {
		t.Fatalf("运行会话应全队可追问：%v", err)
	}
	if err := env.service.DeleteConversation(ctx, env.actor, conv.ID); err == nil {
		t.Fatal("运行会话不应能单独删除")
	}
	if n, err := env.service.DeleteTaskConversations(ctx, []uint{conv.ID, 12345}); err != nil || n != 1 {
		t.Fatalf("删除任务时应删掉运行会话：%d %v", n, err)
	}
	if _, err := env.service.ListMessages(ctx, env.actor, conv.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("运行会话应已删除：%v", err)
	}
}

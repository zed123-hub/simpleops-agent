package rag

import (
	"errors"
	"testing"
)

// 按环境分库（docs/design/19）：目录、同名文档、回收站、评估都只在本库里；检索是本环境库 + 通用库。

var (
	commonLib = Library{ProjectID: "demo"}
	devLib    = Library{ProjectID: "demo", Environment: "dev"}
	prodLib   = Library{ProjectID: "demo", Environment: "prod"}
)

func TestLibraryFoldersAreSeparate(t *testing.T) {
	e := newTestEnv(t)
	commonPlans, err := e.svc.CreateFolder(e.ctx, commonLib, nil, "应急预案", "张三")
	if err != nil {
		t.Fatal(err)
	}
	devPlans, err := e.svc.CreateFolder(e.ctx, devLib, nil, "应急预案", "张三")
	if err != nil {
		t.Fatalf("不同库的根目录下应该可以同名: %v", err)
	}
	if _, err := e.svc.CreateFolder(e.ctx, devLib, nil, "应急预案", "张三"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("同一个库里不能重名: %v", err)
	}
	if folders, _ := e.svc.ListFolders(e.ctx, devLib); len(folders) != 1 || folders[0].ID != devPlans.ID {
		t.Fatalf("dev 库只该列出自己的目录: %+v", folders)
	}

	// 别的库的目录当成不存在：不能在它下面建子目录、放文档，也不能把目录移过去。
	if _, err := e.svc.CreateFolder(e.ctx, devLib, &commonPlans.ID, "数据库", "张三"); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("不能在别的库的目录下建子目录: %v", err)
	}
	_, err = e.svc.CreateDocument(e.ctx, DocumentInput{ProjectID: "demo", Environment: "dev", FolderID: &commonPlans.ID, Title: "x", Content: "x"})
	if !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("不能把文档放进别的库的目录: %v", err)
	}
	if _, err := e.svc.MoveFolder(e.ctx, devPlans.ID, &commonPlans.ID); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("目录只能在本库里移动: %v", err)
	}
	doc := e.create(t, DocumentInput{Environment: "dev", Title: "dev 文档", Content: "内容"})
	if _, err := e.svc.MoveDocument(e.ctx, doc.Document.ID, &commonPlans.ID, "张三"); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("文档只能在本库里换目录: %v", err)
	}
}

func TestLibraryUploadAndTrash(t *testing.T) {
	e := newTestEnv(t)
	upload := func(lib Library, content string) UploadItem {
		t.Helper()
		res, err := e.svc.Upload(e.ctx, UploadRequest{Library: lib, Files: []UploadedFile{
			{Name: "值班手册.md", Data: []byte(content)},
		}, By: "张三"})
		if err != nil || len(res.Items) != 1 {
			t.Fatalf("上传失败: %+v %v", res, err)
		}
		return res.Items[0]
	}
	common := upload(commonLib, "# 值班\n通用版本")
	dev := upload(devLib, "# 值班\ndev 版本")
	if common.Action != UploadCreated || dev.Action != UploadCreated || common.DocumentID == dev.DocumentID {
		t.Fatalf("不同库里的同名文档是两篇: %+v %+v", common, dev)
	}
	if again := upload(devLib, "# 值班\ndev 第二版"); again.Action != UploadUpdated || again.DocumentID != dev.DocumentID {
		t.Fatalf("同一个库里同名同目录的是新版本: %+v", again)
	}
	// 回收站按库分。
	if _, err := e.svc.DeleteDocument(e.ctx, dev.DocumentID, "张三"); err != nil {
		t.Fatal(err)
	}
	if trash, _ := e.svc.ListTrash(e.ctx, devLib); len(trash) != 1 {
		t.Fatalf("dev 回收站应该有 1 篇: %+v", trash)
	}
	if trash, _ := e.svc.ListTrash(e.ctx, commonLib); len(trash) != 0 {
		t.Fatalf("通用库回收站应该是空的: %+v", trash)
	}
	if docs, _ := e.svc.ListDocuments(e.ctx, ListFilter{Library: commonLib}); len(docs) != 1 || docs[0].ID != common.DocumentID {
		t.Fatalf("通用库只列自己的文档: %+v", docs)
	}
}

func TestSearchPrefersEnvironmentLibrary(t *testing.T) {
	e := newTestEnv(t)
	shared := e.create(t, DocumentInput{Title: "磁盘满处理", Content: "磁盘满时清理日志。"})
	devDoc := e.create(t, DocumentInput{Environment: "dev", Title: "磁盘满处理", Content: "磁盘满时清理日志。"})
	e.create(t, DocumentInput{Environment: "prod", Title: "磁盘满处理", Content: "磁盘满时清理日志。"})

	hits := e.search(t, Query{Environment: "dev", Text: "磁盘满", Mode: ModeKeyword}).Hits
	if len(hits) != 2 || hits[0].DocumentID != devDoc.Document.ID || hits[1].DocumentID != shared.Document.ID {
		t.Fatalf("同样相关时 dev 环境库排在通用库前面，prod 的查不到: %+v", hits)
	}
	if hits[0].Environment != "dev" || hits[1].Environment != "" {
		t.Fatalf("命中要带上所在的库: %q %q", hits[0].Environment, hits[1].Environment)
	}
}

func TestMoveBetweenLibraries(t *testing.T) {
	e := newTestEnv(t)
	doc := e.create(t, DocumentInput{Title: "主库切换", Content: "主库切换步骤。"})
	moved, err := e.svc.MoveDocumentToLibrary(e.ctx, doc.Document.ID, "prod", nil, "管理员")
	if err != nil || moved.Environment != "prod" {
		t.Fatalf("换库失败: %+v %v", moved, err)
	}
	if got := titles(e.search(t, Query{Environment: "dev", Text: "主库切换"}).Hits); len(got) != 0 {
		t.Fatalf("换到 prod 后 dev 不该查到: %v", got)
	}
	if got := titles(e.search(t, Query{Environment: "prod", Text: "主库切换"}).Hits); len(got) != 1 {
		t.Fatalf("prod 应该查到: %v", got)
	}
	states, _ := e.svc.CitationStatus(e.ctx, []uint{doc.Document.ID})
	if len(states) != 1 || states[0].Environment != "prod" {
		t.Fatalf("引用状态要显示文档现在所在的库: %+v", states)
	}
	if _, err := e.svc.MoveDocumentToLibrary(e.ctx, doc.Document.ID, "prod", nil, "管理员"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("已经在目标库里应该报错: %v", err)
	}

	// 整个目录换库：子目录、文档（含回收站里的）一起走，放到目标库的根目录。
	top, _ := e.svc.CreateFolder(e.ctx, commonLib, nil, "运维手册", "张三")
	sub, _ := e.svc.CreateFolder(e.ctx, commonLib, &top.ID, "数据库", "张三")
	live := e.create(t, DocumentInput{FolderID: &sub.ID, Title: "备份", Content: "每天备份。"})
	trashed := e.create(t, DocumentInput{FolderID: &top.ID, Title: "旧手册", Content: "旧内容。"})
	e.svc.DeleteDocument(e.ctx, trashed.Document.ID, "张三")
	folder, count, err := e.svc.MoveFolderToLibrary(e.ctx, top.ID, "dev", "管理员")
	if err != nil || folder.Environment != "dev" || count != 1 {
		t.Fatalf("目录换库失败: %+v %d %v", folder, count, err)
	}
	for _, id := range []uint{live.Document.ID, trashed.Document.ID} {
		if lib, _ := e.svc.DocumentLibrary(e.ctx, id); lib.Environment != "dev" {
			t.Fatalf("文档 #%d 应该跟着目录到 dev: %+v", id, lib)
		}
	}
	if lib, _ := e.svc.FolderLibrary(e.ctx, sub.ID); lib.Environment != "dev" {
		t.Fatalf("子目录应该跟着到 dev: %+v", lib)
	}
	if trash, _ := e.svc.ListTrash(e.ctx, devLib); len(trash) != 1 {
		t.Fatalf("回收站里的文档也跟着换库: %+v", trash)
	}

	// 目标库根目录下有同名目录时不能移。
	e.svc.CreateFolder(e.ctx, commonLib, nil, "运维手册", "张三")
	other, _ := e.svc.ListFolders(e.ctx, commonLib)
	if _, _, err := e.svc.MoveFolderToLibrary(e.ctx, other[0].ID, "dev", "管理员"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("目标库里有同名目录应该报错: %v", err)
	}
}

func TestIncidentDraftGoesToItsEnvironment(t *testing.T) {
	e := newTestEnv(t)
	id, err := e.svc.CreateIncidentDraft(e.ctx, "demo", "prod", "故障复盘：磁盘满", "## 原因\n日志没轮转", "incident:1", "系统")
	if err != nil {
		t.Fatal(err)
	}
	lib, _ := e.svc.DocumentLibrary(e.ctx, id)
	folders, _ := e.svc.ListFolders(e.ctx, prodLib)
	if lib != prodLib || len(folders) != 1 || folders[0].Name != FolderIncidents {
		t.Fatalf("复盘草稿应该进 prod 环境库的“故障复盘”目录: %+v %+v", lib, folders)
	}
}

package rag

import (
	"testing"
)

// 知识库 Git 同步：同步来的文件夹只读，批量上传按相对路径落进去也不行；导入走 ImportSynced。
func TestSyncedFolderUploadAndImport(t *testing.T) {
	e := newTestEnv(t)
	root, err := e.svc.CreateFolder(e.ctx, devLib, nil, "设计资料", "张三")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.BindSyncFolder(e.ctx, devLib, root.ID, 7); err != nil {
		t.Fatal(err)
	}
	item, err := e.svc.ImportSynced(e.ctx, SyncedFile{Library: devLib, RootFolderID: root.ID, SourceID: 7,
		Path: "网络/vpc.md", Data: []byte("# VPC\n\n10.0.0.0/16\n"), Commit: "0123456789abcdef", By: "Git 同步"})
	if err != nil || item.Action != UploadCreated {
		t.Fatalf("导入: %+v %v", item, err)
	}
	doc, _ := e.svc.GetDocument(e.ctx, item.DocumentID)
	if doc.Origin != OriginGit || doc.OriginRef != "7:网络/vpc.md" || doc.Path != "/设计资料/网络/vpc.md" {
		t.Fatalf("同步来的文档: %+v %s", doc.Document, doc.Path)
	}
	if doc.Version == nil || doc.Version.Note == "" {
		t.Fatalf("版本说明写上提交号: %+v", doc.Version)
	}
	sub := *doc.FolderID
	if synced, _ := e.svc.SyncedFolder(e.ctx, sub); synced == nil || *synced != 7 {
		t.Fatal("同步建出的子文件夹也要标上来源")
	}
	if in, _ := e.svc.InSyncedTree(e.ctx, sub); !in {
		t.Fatal("子文件夹在同步树里")
	}

	// 内容没变：不加版本；变了：新版本。
	id := item.DocumentID
	item, _ = e.svc.ImportSynced(e.ctx, SyncedFile{Library: devLib, RootFolderID: root.ID, SourceID: 7,
		Path: "网络/vpc.md", Data: []byte("# VPC\n\n10.0.0.0/16\n"), DocumentID: &id, By: "Git 同步"})
	if item.Action != UploadUnchanged {
		t.Fatalf("内容没变: %+v", item)
	}
	item, _ = e.svc.ImportSynced(e.ctx, SyncedFile{Library: devLib, RootFolderID: root.ID, SourceID: 7,
		Path: "网络/vpc.md", Data: []byte("# VPC\n\n10.1.0.0/16\n"), DocumentID: &id, By: "Git 同步"})
	if item.Action != UploadUpdated || item.DocumentID != id {
		t.Fatalf("内容变了: %+v", item)
	}
	// 不支持的类型：跳过并说明原因。
	item, _ = e.svc.ImportSynced(e.ctx, SyncedFile{Library: devLib, RootFolderID: root.ID, SourceID: 7,
		Path: "旧.doc", Data: []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1, 0, 0, 0, 0}, By: "Git 同步"})
	if item.Action != UploadSkipped || item.Reason == "" {
		t.Fatalf("不支持的类型: %+v", item)
	}

	// 文件夹上传：外层目录名碰巧是同步文件夹，文件不能落进去。
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: devLib, Files: []UploadedFile{
		{Name: "手写.md", RelPath: "上传/设计资料/网络/手写.md", Data: []byte("# 手写\n")},
		{Name: "手写.md", RelPath: "上传/别的/手写.md", Data: []byte("# 手写\n")},
	}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Items[0].Action != UploadSkipped || res.Items[0].Reason != ErrSynced.Error() || res.Items[1].Action != UploadCreated {
		t.Fatalf("上传进同步文件夹应跳过: %+v", res.Items)
	}

	// 已经有文档的文件夹不能绑定；解除绑定后变回普通文件夹，可选移进回收站。
	other, _ := e.svc.CreateFolder(e.ctx, devLib, nil, "别的", "张三")
	folders, _ := e.svc.ListFolders(e.ctx, devLib)
	for _, f := range folders {
		if f.Name == "别的" {
			other = &f
		}
	}
	if err := e.svc.BindSyncFolder(e.ctx, devLib, other.ID, 8); err == nil {
		t.Fatal("有文档的文件夹不能绑定")
	}
	if err := e.svc.BindSyncFolder(e.ctx, devLib, sub, 8); err == nil {
		t.Fatal("同步文件夹里面不能再绑定")
	}
	moved, err := e.svc.UnbindSyncFolder(e.ctx, root.ID, 7, true, "张三", nil)
	if err != nil || moved != 1 {
		t.Fatalf("解除并移进回收站: %d %v", moved, err)
	}
	if has, _ := e.svc.TreeHasSynced(e.ctx, root.ID); has {
		t.Fatal("解除后不再是同步文件夹")
	}
}

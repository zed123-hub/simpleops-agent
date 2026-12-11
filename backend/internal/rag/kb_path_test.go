package rag

import (
	"strings"
	"testing"
)

// 知识库显示带扩展名的文件名；文档的路径以知识库为根（目录 + 文件名），
// 上传整个文件夹或项目目录打的 zip 时，所有文件共用的最外层目录不建成知识库目录。

func TestDisplayNameAndPathHelpers(t *testing.T) {
	cases := []struct{ title, source, want string }{
		{"值班手册", "值班手册.docx", "值班手册.docx"},
		{"主库切换", "应急预案/数据库/主库切换.md", "主库切换.md"},
		{"手册.pdf", "手册.pdf", "手册.pdf"},          // 同名不同类型的第二份，标题已经带扩展名
		{"deploy.sh", "deploy.sh", "deploy.sh"}, // 代码文件的标题本来就带扩展名
		{"在线新建", "", "在线新建.md"},                 // 没有原件的是 Markdown
		{"runbook.txt", "", "runbook.txt"},      // 标题自己带了扩展名就不再加
		{"v1.2 发布说明", "", "v1.2 发布说明.md"},       // “.2 发布说明”不像扩展名
	}
	for _, c := range cases {
		if got := DisplayName(c.title, c.source); got != c.want {
			t.Errorf("DisplayName(%q, %q) = %q，应该是 %q", c.title, c.source, got, c.want)
		}
	}
	if got := KBPath([]string{"运维手册", "数据库"}, "主库切换.docx"); got != "/运维手册/数据库/主库切换.docx" {
		t.Errorf("KBPath = %q", got)
	}
	if got := KBPath(nil, "a.md"); got != "/a.md" {
		t.Errorf("未归类文档的路径应该是 /a.md：%q", got)
	}
	tops := []struct {
		names []string
		want  string
	}{
		{[]string{"项目/docs/a.md", "项目/b.md"}, "项目/"},
		{[]string{"项目/docs/a.md", "其它/b.md"}, ""},   // 最外层不止一个目录
		{[]string{"项目/docs/a.md", "readme.md"}, ""}, // 有文件直接放在最外层
		{nil, ""},
	}
	for _, c := range tops {
		if got := commonTopDir(c.names); got != c.want {
			t.Errorf("commonTopDir(%q) = %q，应该是 %q", c.names, got, c.want)
		}
	}
	for rel, want := range map[string]string{
		"运维资料/应急预案/a.md": "运维资料/应急预案/a.md",
		`运维资料\a.md`:      "运维资料/a.md",
		"../etc/passwd":  "",
		"C:/x/a.md":      "",
		"a//b.md":        "",
	} {
		if got := CleanRelativePath(rel); got != want {
			t.Errorf("CleanRelativePath(%q) = %q，应该是 %q", rel, got, want)
		}
	}
}

func TestUploadFolderAndZipUseKnowledgeBaseAsRoot(t *testing.T) {
	e := newTestEnv(t)
	// 项目目录打的 zip：所有文件都在“demo-shop/”下面，这一层不建目录；包里的软件包不解开、不导入。
	zipData := buildZip(t, map[string]string{
		"demo-shop/数据库/主库切换.md":      "# 主库切换\n主库切换步骤：先停写。\n",
		"demo-shop/README.md":        "# 说明\n项目说明。\n",
		"demo-shop/pkg/tool-1.2.zip": "PK",
		"demo-shop/.git/config":      "x",
	})
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{
		// 整个文件夹上传：相对路径单独给，最外层“运维资料”不建目录。
		{Name: "磁盘满处理.md", Data: []byte(diskDoc), RelPath: "运维资料/应急预案/磁盘满处理.md"},
		{Name: "Pod 反复重启排查.md", Data: []byte(podDoc), RelPath: "运维资料/Pod 反复重启排查.md"},
		{Name: "demo-shop.zip", Data: zipData},
	}, By: "张三"})
	if err != nil || res.Counts[UploadCreated] != 4 {
		t.Fatalf("应该新建 4 篇：%+v %v", res, err)
	}
	var skippedPkg bool
	for _, item := range res.Items {
		if item.Action == UploadSkipped && strings.HasSuffix(item.Name, "tool-1.2.zip") && strings.Contains(item.Reason, "不再解开") {
			skippedPkg = true
		}
	}
	if !skippedPkg {
		t.Fatalf("zip 里的软件包应该跳过并说明原因：%+v", res.Items)
	}
	docs, err := e.svc.ListDocuments(e.ctx, ListFilter{Library: Library{ProjectID: "demo"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{ // 标题 → 知识库路径
		"磁盘满处理":      "/应急预案/磁盘满处理.md",
		"Pod 反复重启排查": "/Pod 反复重启排查.md",
		"主库切换":       "/数据库/主库切换.md",
		"说明":         "/README.md",
	}
	byTitle := map[string]DocumentSummary{}
	for _, d := range docs {
		byTitle[d.Title] = d
	}
	if len(byTitle) != 4 {
		t.Fatalf("应该有 4 篇：%v", docs)
	}
	for title, path := range want {
		d, ok := byTitle[title]
		if title == "说明" {
			d, ok = byTitle["README"]
		}
		if !ok {
			t.Fatalf("没有《%s》", title)
		}
		view, err := e.svc.GetDocument(e.ctx, d.ID)
		if err != nil || view.Path != path {
			t.Errorf("《%s》的知识库路径应该是 %q：%q %v", title, path, view.Path, err)
		}
	}
	folders, _ := e.svc.ListFolders(e.ctx, Library{ProjectID: "demo"})
	for _, f := range folders {
		if f.Name == "运维资料" || f.Name == "demo-shop" || f.Name == "pkg" {
			t.Errorf("最外层目录和只有软件包的目录不应该建出来：%s", f.Name)
		}
	}

	// 检索结果带文件名和知识库路径（给模型、来源用）；文档移动后路径跟着变。
	hits := e.search(t, Query{Text: "磁盘"}).Hits
	if len(hits) == 0 || hits[0].FileName != "磁盘满处理.md" || hits[0].Path != "/应急预案/磁盘满处理.md" {
		t.Fatalf("检索结果应该带文件名和知识库路径：%+v", hits)
	}
	if _, err := e.svc.MoveDocument(e.ctx, hits[0].DocumentID, nil, "张三"); err != nil {
		t.Fatal(err)
	}
	if hits = e.search(t, Query{Text: "磁盘"}).Hits; hits[0].Path != "/磁盘满处理.md" {
		t.Fatalf("移到根目录后路径应该是 /磁盘满处理.md：%q", hits[0].Path)
	}

	// 在线编辑：新版本沿用文件名。
	pod := byTitle["Pod 反复重启排查"]
	if _, err := e.svc.SaveContent(e.ctx, pod.ID, ContentInput{Content: podDoc + "\n补充。\n", By: "李四"}); err != nil {
		t.Fatal(err)
	}
	if view, _ := e.svc.GetDocument(e.ctx, pod.ID); view.FileName != "Pod 反复重启排查.md" || view.DisplayName != "Pod 反复重启排查.md" {
		t.Fatalf("在线编辑后的新版本应该沿用文件名：%+v", view.DocumentSummary)
	}
}

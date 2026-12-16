package devwork

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
)

// seed 在内存知识库里建好文件夹（按路径）和一篇文档，返回文档编号。
func (k *fakeKnowledge) seed(t *testing.T, lib kbapi.Library, dir []string, title, content string) uint {
	t.Helper()
	ctx := context.Background()
	var parent *uint
	for _, name := range dir {
		folders, _ := k.ListFolders(ctx, lib)
		if f := findFolder(folders, parent, name); f != nil {
			id := f.ID
			parent = &id
			continue
		}
		f, err := k.CreateFolder(ctx, lib, parent, name, "admin")
		if err != nil {
			t.Fatal(err)
		}
		parent = &f.ID
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	id := k.nextDoc
	k.nextDoc++
	k.put(id, lib, parent, title, content)
	return id
}

const mergedOutline = `# 网络概要设计

> 最近一次修改：开发单 #1「旧改动」阶段 1「概要设计」第 2 版，2026-12-01 由 ops2 定稿。由 SimpleOps 运维开发助手生成。

## 现状

内网 10.0.0.0/16 [E3]。

## 网络规划

保留原有内网。

## 来源

起草时 Agent 用只读工具查到的结果：

- [E3] 只读命令：ip route
`

const mergedParams = `# 网络参数表

> 最近一次修改：开发单 #1「旧改动」阶段 3「参数表」第 1 版，2026-12-01 由 ops2 定稿。由 SimpleOps 运维开发助手生成。

| 分类 | 参数 | 值 | 出处 | 说明 |
| --- | --- | --- | --- | --- |
| 网络 | VPC 网段 | 10.0.0.0/16 | [E2] | |
| 网络 | DMZ 网段 | 10.0.8.0/24 | 需求 | |
| 网络 | NTP 服务器 |  | 待确认 | |
`

const paramsOnBase = `# 网络参数表

| 分类 | 参数 | 值 | 出处 | 说明 |
| --- | --- | --- | --- | --- |
| 网络 | VPC 网段 | 10.0.0.0/16 | 现状 | |
| 网络 | DMZ 网段 | 10.0.9.0/24 | 需求 | 原值：10.0.8.0/24 |
| 网络 | NTP 服务器 |  | 待确认 | |
| 主机 | OS 版本 | Rocky Linux 9.4 | [E1] | |
`

// 开发资料按类别管理走一遍：默认类别 → 新开发单按类别建阶段 → 选合并目标（检查种类、库、重复）→
// 起草时读现状（去掉合并说明、来源和旧的来源编号；参数表出处改成“现状”）→ 起草后知识库里被人改过，合并前要确认 →
// 合并：已有的出新版本、新的建在类别文件夹里 → 再合并不重复出版本 → 导出给 Git（参数表是 YAML）→ 改类别名，文件夹跟着改。
func TestDevDocsLayoutAndMerge(t *testing.T) {
	env := newTestEnv(t,
		"# 网络概要设计\n\n## 现状\n\n内网 10.0.0.0/16，新增 DMZ 子网 [E1]。\n\n## 网络规划\n\n保留原有内网。",
		"# 网络详细设计\n\n## 子网\n\n| 名称 | CIDR |\n| --- | --- |\n| DMZ | 10.0.9.0/24 |",
		paramsOnBase,
		"# 另一个概要\n\n内容。",
	)
	ctx := context.Background()
	devLib := kbapi.Library{ProjectID: "demo", Environment: "dev"}
	outlineID := env.kb.seed(t, devLib, []string{"开发资料", "01-概要设计"}, "网络概要设计", mergedOutline)
	paramsID := env.kb.seed(t, devLib, []string{"开发资料", "03-参数表"}, "网络参数表", mergedParams)

	layout, err := env.svc.GetLayout(ctx, "demo")
	if err != nil || layout.Saved || len(layout.Categories) != 3 || layout.Library != LibraryEnvironment {
		t.Fatalf("没保存过应是默认结构：%+v %v", layout, err)
	}
	docs, err := env.svc.ListDevDocs(ctx, env.scope)
	if err != nil {
		t.Fatal(err)
	}
	if docs.Environment != "dev" || len(docs.Categories[0].Documents) != 1 || docs.Categories[1].FolderID != nil ||
		docs.Categories[0].Documents[0].File != "开发资料/01-概要设计/网络概要设计.md" ||
		docs.Categories[2].Documents[0].File != "开发资料/03-参数表/网络参数表.yaml" {
		t.Fatalf("按类别列出的开发资料不对：%+v", docs)
	}

	// 新开发单没填阶段：每个类别一个阶段
	in := workInput()
	in.Stages = nil
	d, err := env.svc.Create(ctx, env.scope, in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Stages) != 3 || d.Stages[0].Name != "概要设计" || d.Stages[0].Category != "outline" || d.Stages[2].Kind != KindParams ||
		d.Stages[1].TargetPath != "开发资料/02-详细设计/demo-shop 新集群" || d.Stages[1].CategoryName != "02-详细设计" {
		t.Fatalf("按类别建的阶段不对：%+v", d.Stages)
	}
	s1, s2, s3 := d.Stages[0].ID, d.Stages[1].ID, d.Stages[2].ID
	stagesWith := func(edit func(st []StageInput)) WorkInput {
		w := workInput()
		w.Stages = []StageInput{
			{ID: s1, Name: "概要设计", Kind: KindDoc, Category: "outline", TargetDocID: &outlineID},
			{ID: s2, Name: "详细设计", Kind: KindDoc, Category: "detail", TargetName: "网络详细设计"},
			{ID: s3, Name: "参数表", Kind: KindParams, Category: "params", TargetDocID: &paramsID},
		}
		edit(w.Stages)
		return w
	}
	other, common := uint(46), uint(45)
	for name, bad := range map[string]WorkInput{
		"参数表放进文档类别": stagesWith(func(st []StageInput) { st[2].Category = "outline" }),
		"别的项目的文档":   stagesWith(func(st []StageInput) { st[0].TargetDocID = &other }),
		"别的库里的文档":   stagesWith(func(st []StageInput) { st[0].TargetDocID = &common }),
		"两个阶段同一篇":   stagesWith(func(st []StageInput) { st[1].TargetDocID, st[1].TargetName = &outlineID, "" }),
		"不存在的类别":    stagesWith(func(st []StageInput) { st[1].Category = "nope" }),
	} {
		if _, err := env.svc.Update(ctx, d.ID, bad, "ops1"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s应拒绝：%v", name, err)
		}
	}
	d, err = env.svc.Update(ctx, d.ID, stagesWith(func([]StageInput) {}), "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if d.Stages[0].TargetName != "网络概要设计" || d.Stages[0].TargetPath != "开发资料/01-概要设计/网络概要设计" {
		t.Fatalf("选了已有文档应记下它的标题：%+v", d.Stages[0])
	}

	// 阶段 1：起草时读现状
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	q := env.asker.questions[0]
	if !strings.Contains(q, "## 现状：开发资料「开发资料/01-概要设计/网络概要设计」（知识库第 1 版）") || !strings.Contains(q, "内网 10.0.0.0/16。") ||
		strings.Contains(q, "[E3]") || strings.Contains(q, "最近一次修改") || strings.Contains(q, "起草时 Agent 用只读工具查到的结果") ||
		!strings.Contains(q, "定稿后它会成为开发资料「开发资料/01-概要设计/网络概要设计」的新版本") {
		t.Fatalf("起草提问里的现状不对：%s", q)
	}
	if v := env.stage(t, d.ID, 1); v.TargetBaseVersion != 1 {
		t.Fatalf("应记下起草时读到的版本：%+v", v.Stage)
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s1, true, "ops1"); err != nil {
		t.Fatal(err)
	}
	// 阶段 2：新文档，没有现状
	if _, err := env.svc.Draft(ctx, d.ID, s2, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	if q := env.asker.questions[1]; strings.Contains(q, "## 现状：开发资料") || !strings.Contains(q, "作为一篇新文档放进开发资料「开发资料/02-详细设计/网络详细设计」") {
		t.Fatalf("新文档的起草提问不对：%s", q)
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s2, true, "ops1"); err != nil {
		t.Fatal(err)
	}
	// 阶段 3：参数表的现状出处统一成“现状”，Agent 可以写“现状”
	if _, err := env.svc.Draft(ctx, d.ID, s3, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	q = env.asker.questions[2]
	if !strings.Contains(q, "| 网络 | VPC 网段 | 10.0.0.0/16 | 现状 |  |") || !strings.Contains(q, "| 网络 | NTP 服务器 |  | 待确认 |  |") ||
		!strings.Contains(q, "写“现状”") || strings.Contains(q, "[E2]") {
		t.Fatalf("参数表的现状不对：%s", q)
	}
	st3, err := env.svc.GetStage(ctx, d.ID, s3)
	if err != nil {
		t.Fatal(err)
	}
	if rows := st3.Current.Params; len(rows) != 4 || rows[0].SourceKind != SourceBase || rows[0].Value != "10.0.0.0/16" || rows[1].SourceKind != SourceRequirement {
		t.Fatalf("“现状”出处应被接受：%+v", rows)
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s3, true, "ops1"); err != nil {
		t.Fatal(err)
	}

	// 起草后有人在知识库里改了概要设计：合并前要确认
	env.kb.edit(outlineID, "# 网络概要设计\n\n人工补充了一节。", "ops2", "补充值班联系人")
	plan, err := env.svc.PlanMerge(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Blocked != "" || plan.Conflicts != 1 || !strings.Contains(plan.Targets[0].Conflict, "起草时读的是第 1 版，现在已经是第 2 版") ||
		!strings.Contains(plan.Targets[0].Conflict, "补充值班联系人") || plan.Targets[1].DocumentID != nil ||
		plan.Targets[1].Path != "开发资料/02-详细设计/网络详细设计" || plan.Targets[2].Conflict != "" {
		t.Fatalf("合并预览不对：%+v", plan)
	}
	var conflict *MergeConflictError
	if _, err := env.svc.Merge(ctx, d.ID, MergeInput{}, "ops1"); !errors.As(err, &conflict) {
		t.Fatalf("有冲突时没确认应拒绝：%v", err)
	}
	res, err := env.svc.Merge(ctx, d.ID, MergeInput{Overwrite: true}, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Documents[0].Version != 3 || !res.Documents[1].Created || res.Documents[2].Version != 2 {
		t.Fatalf("合并结果不对：%+v", res.Documents)
	}
	outline := env.kb.docs[outlineID].versions[2]
	if !strings.HasPrefix(outline.Content, "# 网络概要设计\n\n> 最近一次修改：开发单 #") || !strings.Contains(outline.Content, "新增 DMZ 子网 [E1]") ||
		!strings.Contains(outline.Note, "：阶段「概要设计」第 1 版定稿") || !strings.Contains(outline.Content, sourcesHeading) {
		t.Fatalf("合并进的新版本不对：%+v", outline)
	}
	if detail := env.kb.docIn("dev", "开发资料/02-详细设计/网络详细设计"); detail == nil || !strings.HasPrefix(detail.versions[0].Content, "# 网络详细设计\n") {
		t.Fatalf("新文档应建在类别文件夹里")
	}
	if !strings.Contains(res.CommitMessage, "- 更新 开发资料/01-概要设计/网络概要设计.md（第 3 版）") ||
		!strings.Contains(res.CommitMessage, "- 新建 开发资料/02-详细设计/网络详细设计.md") ||
		!strings.Contains(res.CommitMessage, "- 更新 开发资料/03-参数表/网络参数表.yaml（第 2 版）") {
		t.Errorf("建议的提交说明不对：%s", res.CommitMessage)
	}
	if v := env.stage(t, d.ID, 2); v.TargetDocID == nil || v.TargetBaseVersion != 1 || v.KBDocumentID == nil {
		t.Fatalf("合并后应记下新建的文档和版本：%+v", v.Stage)
	}
	// 再合并：没有冲突，内容没变不出新版本
	again, err := env.svc.Merge(ctx, d.ID, MergeInput{}, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	for _, doc := range again.Documents {
		if !doc.Unchanged {
			t.Errorf("再合并不应出新版本：%+v", doc)
		}
	}

	// 导出给 Git：文档是 .md，参数表是 YAML
	data, name, err := env.svc.ExportDevDocs(ctx, env.scope)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		files[f.Name] = string(b)
	}
	if name != "dev-docs-demo-dev.zip" || len(files) != 3 || files["开发资料/01-概要设计/网络概要设计.md"] != outline.Content {
		t.Fatalf("导出的文件不对：%s %v", name, keys(files))
	}
	var exported struct {
		Title  string         `yaml:"title"`
		Params []paramRowYAML `yaml:"params"`
	}
	y := files["开发资料/03-参数表/网络参数表.yaml"]
	if err := yaml.Unmarshal([]byte(y), &exported); err != nil || !strings.HasPrefix(y, "# 由 SimpleOps") ||
		exported.Title != "网络参数表" || len(exported.Params) != 4 || exported.Params[0].Source != "现状" || exported.Params[1].Value != "10.0.9.0/24" {
		t.Fatalf("参数表 YAML 不对：%v\n%s", err, y)
	}

	// 第二张开发单：要新建的标题已经有了 → 预览里要确认；起草后换了合并目标 → 标“需要更新”；定稿后不能换
	w2in := workInput()
	w2in.Name = "第二张"
	w2in.Stages = []StageInput{
		{Name: "概要设计", Kind: KindDoc, Category: "outline", TargetDocID: &outlineID},
		{Name: "详细设计", Kind: KindDoc, Category: "detail", TargetName: "网络详细设计"},
	}
	w2, err := env.svc.Create(ctx, env.scope, w2in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	plan2, err := env.svc.PlanMerge(ctx, w2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if plan2.Blocked == "" || plan2.Conflicts != 2 || !strings.Contains(plan2.Targets[1].Conflict, "「02-详细设计」里已经有一篇「网络详细设计」") ||
		plan2.Targets[1].DocumentID == nil || !strings.Contains(plan2.Targets[0].Conflict, "起草时没有读它") {
		t.Fatalf("第二张开发单的预览不对：%+v", plan2)
	}
	if _, err := env.svc.Draft(ctx, w2.ID, w2.Stages[0].ID, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	w2in.Stages[0].ID, w2in.Stages[1].ID = w2.Stages[0].ID, w2.Stages[1].ID
	w2in.Stages[0].TargetDocID, w2in.Stages[0].TargetName = nil, "新的概要"
	if _, err := env.svc.Update(ctx, w2.ID, w2in, "ops1"); err != nil {
		t.Fatal(err)
	}
	if v := env.stage(t, w2.ID, 1); !v.Stale || !strings.Contains(v.StaleReason, "合并到的文档换了") || v.TargetBaseVersion != 0 || v.TargetDocID != nil {
		t.Fatalf("换了合并目标应标“需要更新”：%+v", v.Stage)
	}
	if _, err := env.svc.StartFromBase(ctx, w2.ID, w2.Stages[0].ID, "ops1"); !errors.Is(err, ErrState) {
		t.Fatalf("合并到新文档的阶段不应能从现状开始：%v", err)
	}
	if _, err := env.svc.Finalize(ctx, w2.ID, w2.Stages[0].ID, true, "ops1"); err != nil {
		t.Fatal(err)
	}
	w2in.Stages[0].TargetName = "又换了"
	if _, err := env.svc.Update(ctx, w2.ID, w2in, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("定稿后不应能换合并目标：%v", err)
	}

	// 第三张：不让 Agent 起草，人从现状开始改：记下读到的版本，合并时没有冲突
	w3in := workInput()
	w3in.Name = "第三张"
	w3in.Stages = []StageInput{{Name: "参数表", Kind: KindParams, Category: "params", TargetDocID: &paramsID}}
	w3, err := env.svc.Create(ctx, env.scope, w3in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	a3, err := env.svc.StartFromBase(ctx, w3.ID, w3.Stages[0].ID, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if a3.AuthorKind != AuthorHuman || len(a3.Params) != 4 || a3.Params[0].SourceKind != SourceBase || !strings.Contains(a3.Note, "第 2 版开始") {
		t.Fatalf("从现状开始的版本不对：%+v", a3)
	}
	if _, err := env.svc.Finalize(ctx, w3.ID, w3.Stages[0].ID, true, "ops1"); err != nil {
		t.Fatal(err)
	}
	if plan3, err := env.svc.PlanMerge(ctx, w3.ID); err != nil || plan3.Conflicts != 0 || plan3.Targets[0].BaseVersion != 2 {
		t.Fatalf("从现状开始的不应有冲突：%+v %v", plan3, err)
	}

	// 改类别：改名的类别在知识库里的文件夹跟着改，新类别分配 ID，已经在用的类别不能换种类
	saved, err := env.svc.SaveLayout(ctx, "demo", LayoutInput{Root: "开发资料", Categories: []Category{
		{ID: "outline", Name: "01-基本设计", Kind: KindDoc},
		{ID: "detail", Name: "02-详细设计", Kind: KindDoc},
		{ID: "params", Name: "03-参数表", Kind: KindParams},
		{Name: "04-测试方案", Kind: KindDoc},
	}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Layout.Saved || saved.Layout.Categories[3].ID != "c1" || len(saved.Renamed) != 1 ||
		saved.Renamed[0] != "dev 环境库：开发资料/01-概要设计 → 开发资料/01-基本设计" || env.kb.docIn("dev", "开发资料/01-基本设计/网络概要设计") == nil {
		t.Fatalf("改类别名的结果不对：%+v", saved)
	}
	if d, _ := env.svc.Get(ctx, d.ID); d.Stages[0].CategoryName != "01-基本设计" {
		t.Errorf("阶段记的是类别 ID，改名后应显示新名字：%+v", d.Stages[0])
	}
	for name, bad := range map[string]LayoutInput{
		"换种类":   {Categories: []Category{{ID: "params", Name: "03-参数表", Kind: KindDoc}}},
		"重名":    {Categories: []Category{{Name: "A", Kind: KindDoc}, {Name: "A", Kind: KindDoc}}},
		"库不对":   {Library: "other", Categories: []Category{{Name: "A", Kind: KindDoc}}},
		"名字带斜杠": {Categories: []Category{{Name: "A/B", Kind: KindDoc}}},
		"没有类别":  {},
	} {
		if _, err := env.svc.SaveLayout(ctx, "demo", bad, "admin"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s应拒绝：%v", name, err)
		}
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestBaseContentAndStageName(t *testing.T) {
	doc := baseContent(mergedOutline, KindDoc)
	if strings.Contains(doc, "[E3]") || strings.Contains(doc, "最近一次修改") || strings.Contains(doc, "## 来源") ||
		!strings.HasPrefix(doc, "# 网络概要设计\n\n## 现状") || !strings.HasSuffix(doc, "保留原有内网。") {
		t.Errorf("文档的现状不对：%q", doc)
	}
	params := baseContent(mergedParams, KindParams)
	if !strings.HasPrefix(params, "# 网络参数表") || strings.Count(params, "| 现状 |") != 2 || !strings.Contains(params, "| 待确认 |") {
		t.Errorf("参数表的现状不对：%s", params)
	}
	for name, want := range map[string]string{"01-概要设计": "概要设计", "2. 详细设计": "详细设计", "参数表": "参数表", "03": "03"} {
		if got := (Category{Name: name}).StageName(); got != want {
			t.Errorf("%s → %s，应为 %s", name, got, want)
		}
	}
	if safeFileName(`a/b:c?. `) != "a-b-c-" {
		t.Errorf("文件名不对：%q", safeFileName(`a/b:c?. `))
	}
}

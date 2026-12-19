package devwork

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// ---- 带数据库的测试：用假的 Agent 和假的知识库，不调用真实模型 ----

// fakeAsker 代替 chat.Service：记下每次的提问，按顺序返回准备好的答复。
type fakeAsker struct {
	mu        sync.Mutex
	nextID    uint
	questions []string
	limits    []agent.Limits
	answers   []string // 依次返回；用完后重复最后一个
	stopped   []uint
	deleted   []uint
}

func (f *fakeAsker) CreateDevWorkConversation(_ context.Context, _ inventory.Scope, title string) (*chat.Conversation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	return &chat.Conversation{ID: f.nextID, Title: title, Kind: chat.KindDevWork}, nil
}

func (f *fakeAsker) UsesLocalModel(context.Context, uint) bool { return false }

func (f *fakeAsker) AskWithLimits(_ context.Context, convID uint, question string, _ event.Sink, limits agent.Limits) (*chat.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.questions = append(f.questions, question)
	f.limits = append(f.limits, limits)
	answer := f.answers[min(len(f.questions), len(f.answers))-1]
	return &chat.Message{ID: 100 + convID, ConversationID: convID, Content: answer, InputTokens: 1200, OutputTokens: 300,
		Sources: &evidence.SourceReport{Items: []evidence.Evidence{
			{ID: "E1", Title: "只读命令：cat /etc/os-release", Target: "demo/dev/vm-01", QueriedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)},
		}, Cited: []string{"E1"}},
	}, nil
}

func (f *fakeAsker) Stop(_ context.Context, _ chat.Actor, convID uint) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stopped = append(f.stopped, convID)
	return nil
}

func (f *fakeAsker) DeleteDevWorkConversations(_ context.Context, ids []uint) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, ids...)
	return len(ids), nil
}

func (f *fakeAsker) MessageSources(_ context.Context, id uint) (*evidence.SourceReport, error) {
	return &evidence.SourceReport{Items: []evidence.Evidence{
		{ID: "E1", Title: "只读命令：cat /etc/os-release", Target: "demo/dev/vm-01", Summary: "Rocky Linux 9.4"},
		{ID: "E2", Title: "没被引用的查询"},
	}}, nil
}

// fakeKnowledge 是放在内存里的知识库：文件夹、文档和版本。45 号是 demo 项目通用库“范本”文件夹里的范本，46 号属于别的项目。
type fakeKnowledge struct {
	mu         sync.Mutex
	nextDoc    uint
	nextFolder uint
	docs       map[uint]*fakeDoc
	folders    []kbapi.Folder
	created    []kbapi.DocumentInput
	saved      map[uint][]kbapi.ContentInput
}

type fakeDoc struct {
	kbapi.Document
	versions []kbapi.Version // 旧的在前
}

func newFakeKnowledge() *fakeKnowledge {
	k := &fakeKnowledge{nextDoc: 1000, nextFolder: 1, docs: map[uint]*fakeDoc{}, saved: map[uint][]kbapi.ContentInput{}}
	f, _ := k.CreateFolder(context.Background(), kbapi.Library{ProjectID: "demo"}, nil, "范本", "admin")
	k.put(45, kbapi.Library{ProjectID: "demo"}, &f.ID, "旧集群详细设计", "# 旧集群详细设计\n## 子网划分\n| 名称 | CIDR |")
	k.put(46, kbapi.Library{ProjectID: "other"}, nil, "别的项目", "x")
	return k
}

func (k *fakeKnowledge) put(id uint, lib kbapi.Library, folderID *uint, title, content string) *fakeDoc {
	d := &fakeDoc{Document: kbapi.Document{ID: id, ProjectID: lib.ProjectID, Environment: lib.Environment, FolderID: folderID, Title: title}}
	d.versions = []kbapi.Version{{DocumentID: id, VersionNo: 1, Content: content, Note: "上传", CreatedBy: "admin", CreatedAt: time.Now()}}
	k.docs[id] = d
	return d
}

// edit 模拟有人在知识库页面上改了文档（出一个新版本）。
func (k *fakeKnowledge) edit(id uint, content, by, note string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d := k.docs[id]
	d.versions = append(d.versions, kbapi.Version{DocumentID: id, VersionNo: len(d.versions) + 1, Content: content, Note: note,
		CreatedBy: by, CreatedAt: time.Now()})
}

func (k *fakeKnowledge) folderPath(id *uint) []string {
	var out []string
	for id != nil {
		var next *uint
		for _, f := range k.folders {
			if f.ID == *id {
				out = append([]string{f.Name}, out...)
				next = f.ParentID
			}
		}
		id = next
	}
	return out
}

func (k *fakeKnowledge) GetDocument(_ context.Context, id uint) (*kbapi.DocumentView, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d, ok := k.docs[id]
	if !ok {
		return nil, errors.New("文档不存在")
	}
	v := d.versions[len(d.versions)-1]
	path := k.folderPath(d.FolderID)
	return &kbapi.DocumentView{DocumentSummary: kbapi.DocumentSummary{Document: d.Document, CurrentVersionNo: v.VersionNo},
		FolderPath: path, Path: kbapi.KBPath(path, d.Title+".md"), Version: &v}, nil
}

func (k *fakeKnowledge) CreateDocument(_ context.Context, in kbapi.DocumentInput) (*kbapi.SaveResult, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, d := range k.docs {
		if d.ProjectID == in.ProjectID && d.Environment == in.Environment && sameID(d.FolderID, in.FolderID) && d.Title == in.Title {
			return nil, errors.New("同一个文件夹里已经有同名文档") // 合并应该先发现，不该走到这里
		}
	}
	k.created = append(k.created, in)
	id := k.nextDoc
	k.nextDoc++
	d := k.put(id, kbapi.Library{ProjectID: in.ProjectID, Environment: in.Environment}, in.FolderID, in.Title, in.Content)
	d.versions[0].Note, d.versions[0].CreatedBy = in.Note, in.By
	return &kbapi.SaveResult{Document: d.Document, Version: &d.versions[0]}, nil
}

func (k *fakeKnowledge) SaveContent(_ context.Context, id uint, in kbapi.ContentInput) (*kbapi.SaveResult, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d, ok := k.docs[id]
	if !ok {
		return nil, errors.New("文档不存在")
	}
	k.saved[id] = append(k.saved[id], in)
	if d.versions[len(d.versions)-1].Content == in.Content {
		return &kbapi.SaveResult{Document: d.Document, Unchanged: true}, nil
	}
	d.versions = append(d.versions, kbapi.Version{DocumentID: id, VersionNo: len(d.versions) + 1, Content: in.Content, Note: in.Note,
		CreatedBy: in.By, CreatedAt: time.Now()})
	return &kbapi.SaveResult{Document: d.Document, Version: &d.versions[len(d.versions)-1]}, nil
}

func (k *fakeKnowledge) ListDocuments(_ context.Context, f kbapi.ListFilter) ([]kbapi.DocumentSummary, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []kbapi.DocumentSummary
	for _, d := range k.docs {
		if d.ProjectID != f.ProjectID || d.Environment != f.Environment || f.InFolder && !sameID(d.FolderID, f.FolderID) {
			continue
		}
		out = append(out, kbapi.DocumentSummary{Document: d.Document, CurrentVersionNo: len(d.versions)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	return out, nil
}

func (k *fakeKnowledge) ListVersions(_ context.Context, id uint) ([]kbapi.Version, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d, ok := k.docs[id]
	if !ok {
		return nil, errors.New("文档不存在")
	}
	out := make([]kbapi.Version, 0, len(d.versions))
	for i := len(d.versions) - 1; i >= 0; i-- {
		out = append(out, d.versions[i])
	}
	return out, nil
}

func (k *fakeKnowledge) ListFolders(_ context.Context, lib kbapi.Library) ([]kbapi.Folder, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []kbapi.Folder
	for _, f := range k.folders {
		if f.ProjectID == lib.ProjectID && f.Environment == lib.Environment {
			out = append(out, f)
		}
	}
	return out, nil
}

func (k *fakeKnowledge) CreateFolder(_ context.Context, lib kbapi.Library, parentID *uint, name, by string) (*kbapi.Folder, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, f := range k.folders {
		if f.ProjectID == lib.ProjectID && f.Environment == lib.Environment && sameID(f.ParentID, parentID) && f.Name == name {
			return nil, kbapi.ErrNameTaken
		}
	}
	f := kbapi.Folder{ID: k.nextFolder, ProjectID: lib.ProjectID, Environment: lib.Environment, ParentID: parentID, Name: name, CreatedBy: by}
	k.nextFolder++
	k.folders = append(k.folders, f)
	return &f, nil
}

func (k *fakeKnowledge) RenameFolder(_ context.Context, id uint, name string) (*kbapi.Folder, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for i := range k.folders {
		if k.folders[i].ID == id {
			k.folders[i].Name = name
			f := k.folders[i]
			return &f, nil
		}
	}
	return nil, errors.New("目录不存在")
}

// docIn 找某个库里某个路径（文件夹/…/标题）的文档。
func (k *fakeKnowledge) docIn(env, path string) *fakeDoc {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, d := range k.docs {
		if d.Environment == env && strings.Join(append(k.folderPath(d.FolderID), d.Title), "/") == path {
			return d
		}
	}
	return nil
}

func sameID(a, b *uint) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

const testInventory = `{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [
    {"id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo"},
    {"id": "prod", "name": "生产环境", "timezone": "Asia/Tokyo"}
  ]}]}`

type testEnv struct {
	svc   *Service
	asker *fakeAsker
	kb    *fakeKnowledge
	queue *jobs.PGQueue
	scope inventory.Scope
}

func newTestEnv(t *testing.T, answers ...string) *testEnv {
	t.Helper()
	inv, err := inventory.Parse([]byte(testInventory))
	if err != nil {
		t.Fatal(err)
	}
	db := storagetest.Gorm(t)
	asker := &fakeAsker{answers: answers}
	kb := newFakeKnowledge()
	queue := jobs.NewPGQueue(db)
	svc := NewService(db, inv, asker, kb, Config{Queue: queue})
	svc.SetSources(asker)
	return &testEnv{svc: svc, asker: asker, kb: kb, queue: queue, scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}}
}

// runJobs 把队列里的起草任务一个个交给处理函数（测试里不启动后台处理器，结果是确定的）。
func (e *testEnv) runJobs(t *testing.T) int {
	t.Helper()
	ctx := context.Background()
	n := 0
	for {
		job, err := e.queue.Claim(ctx, []string{jobGenerate}, "test")
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			return n
		}
		if err := e.svc.handleGenerate(ctx, job); err != nil {
			t.Fatalf("处理起草任务失败：%v", err)
		}
		_ = e.queue.Complete(ctx, job.ID)
		n++
	}
}

func (e *testEnv) stage(t *testing.T, workID uint, seq int) StageView {
	t.Helper()
	d, err := e.svc.Get(context.Background(), workID)
	if err != nil {
		t.Fatal(err)
	}
	return d.Stages[seq-1]
}

func workInput() WorkInput {
	return WorkInput{
		Name: "demo-shop 新集群", Requirement: "给 demo-shop 新建一个 Kubernetes 集群，网段和现有内网不冲突",
		Platform: "本地 VMware + kubeadm", Focus: []string{FocusNetwork, FocusKubernetes, FocusAnsible},
		Stages: []StageInput{
			{Name: "概要设计", Kind: KindDoc},
			{Name: "详细设计", Kind: KindDoc, TemplateDocIDs: []uint{45}},
			{Name: "参数表", Kind: KindParams},
		},
	}
}

const paramsAnswer = `好的，参数表如下：

# 参数表

| 分类 | 参数 | 值 | 出处 | 说明 |
| --- | --- | --- | --- | --- |
| 主机 | OS 版本 | Rocky Linux 9.4 | [E1] | |
| 网络 | 节点网段 | 192.168.10.0/24 | 需求 | |
| Kubernetes | Pod 网段 | 192.168.0.0/16 | 阶段2 | 和节点网段重叠 |
| Kubernetes | 版本 | 1.36.7 | 阶段1 | |
| Ansible | 并发数 | 10 | | |
| Kubernetes | 命名空间 | shop | [E5] | |
`

// 完整走一遍：新建 → 按顺序起草、定稿 → 参数表检查出处和网络 → 待确认要确认才能定稿 →
// 重新打开前面的阶段，后面的标“需要更新” → 全部定稿后合并进开发资料（带来源），再合并更新原文档。
func TestDevWorkFlow(t *testing.T) {
	env := newTestEnv(t,
		"好的，下面是概要设计。\n\n# 概要设计\n\n现有节点是 Rocky Linux 9.4 [E1]。",
		"# 详细设计\n\n## 子网划分\n\n| 名称 | CIDR |\n| --- | --- |\n| 节点 | 192.168.10.0/24 |",
		paramsAnswer,
		"# 概要设计\n\n改过的概要 [E1]。",
	)
	ctx := context.Background()

	// 范本要属于同一个项目
	bad := workInput()
	bad.Stages[1].TemplateDocIDs = []uint{46}
	if _, err := env.svc.Create(ctx, env.scope, bad, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("别的项目的范本应拒绝：%v", err)
	}
	code := workInput()
	code.Stages = append(code.Stages, StageInput{Name: "自动化代码", Kind: KindCode})
	if _, err := env.svc.Create(ctx, env.scope, code, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("代码阶段这一版应拒绝：%v", err)
	}

	d, err := env.svc.Create(ctx, env.scope, workInput(), "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if d.Owner != "ops1" || len(d.Stages) != 3 || !d.Stages[0].CanDraft || d.Stages[1].CanDraft {
		t.Fatalf("新建的开发单不对：%+v", d)
	}
	s1, s2, s3 := d.Stages[0].ID, d.Stages[1].ID, d.Stages[2].ID

	// 阶段 2 要等阶段 1 定稿
	if _, err := env.svc.Draft(ctx, d.ID, s2, "", "ops1"); !errors.Is(err, ErrState) {
		t.Fatalf("前面没定稿不应能起草：%v", err)
	}
	// 阶段 1：起草 → 待审阅；开场白去掉了
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); !errors.Is(err, ErrBusy) {
		t.Fatalf("起草中不应能再起草：%v", err)
	}
	if n := env.runJobs(t); n != 1 {
		t.Fatalf("应有 1 个起草任务，实际 %d", n)
	}
	st1, err := env.svc.GetStage(ctx, d.ID, s1)
	if err != nil {
		t.Fatal(err)
	}
	if st1.Stage.Status != StageReview || st1.Current == nil || !strings.HasPrefix(st1.Current.Content, "# 概要设计") ||
		st1.Current.AuthorKind != AuthorAgent || st1.Current.MessageID == nil || st1.Current.InputTokens != 1200 {
		t.Fatalf("起草结果不对：%+v %+v", st1.Stage, st1.Current)
	}
	if env.asker.limits[0].MaxIterations != DefaultLimits.MaxIterations || env.asker.limits[0].MaxTokens != DefaultLimits.MaxTokens {
		t.Errorf("单次上限应取默认值：%+v", env.asker.limits[0])
	}
	// 人在第 1 版上改，保存成第 2 版；拿旧版本号再保存会冲突
	if _, err := env.svc.SaveEdit(ctx, d.ID, s1, EditInput{BaseVersion: 1, Content: "# 概要设计\n\n人改过 [E1]。", Note: "补一句"}, "ops2"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.SaveEdit(ctx, d.ID, s1, EditInput{BaseVersion: 1, Content: "x"}, "ops3"); !errors.Is(err, ErrConflict) {
		t.Fatalf("旧版本上保存应冲突：%v", err)
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s1, false, "ops1"); err != nil {
		t.Fatal(err)
	}

	// 阶段 2：提问里带范本和阶段 1 的定稿（第 2 版，人改过的）
	if _, err := env.svc.Draft(ctx, d.ID, s2, "按范本写", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	q := env.asker.questions[1]
	if !strings.Contains(q, "范本「/范本/旧集群详细设计.md」（知识库文档 #45）") || !strings.Contains(q, "人改过") || !strings.Contains(q, "按范本写") {
		t.Fatalf("阶段 2 的提问应带范本、阶段 1 的定稿和补充要求：%s", q)
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s2, false, "ops1"); err != nil {
		t.Fatal(err)
	}

	// 阶段 3：参数表
	if _, err := env.svc.Draft(ctx, d.ID, s3, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	st3, err := env.svc.GetStage(ctx, d.ID, s3)
	if err != nil {
		t.Fatal(err)
	}
	a := st3.Current
	if a == nil || a.Kind != ArtifactParams || len(a.Params) != 6 {
		t.Fatalf("参数表应读出 6 行：%+v", a)
	}
	if a.Params[0].SourceKind != SourceEvidence || a.Params[2].SourceKind != SourceStage || a.Params[3].SourceKind != SourceStage ||
		a.Params[4].SourceKind != SourcePending || a.Params[5].SourceKind != SourcePending {
		t.Fatalf("出处没认对：%+v", a.Params)
	}
	codes := map[string]string{}
	for _, c := range a.Checks {
		codes[c.Code] = c.Group
	}
	if codes["k8s_cidr_overlap"] != GroupNetwork || codes["unknown_evidence"] != GroupSource || codes["missing_source"] == "" || codes["pending"] == "" {
		t.Fatalf("检查结果应有网段重叠、来源不存在、缺出处、待确认（带分组）：%+v", a.Checks)
	}
	// 跨阶段一致性：Pod 网段、版本标了阶段出处但那个阶段里没有；节点网段标了需求但需求里没写
	if codes["stage_value_missing"] != GroupConsistency || codes["requirement_value_missing"] != GroupConsistency {
		t.Fatalf("应查出出处里找不到的值：%+v", a.Checks)
	}
	var stored Artifact
	env.svc.db.Where("stage_id = ? AND version = 1", s3).First(&stored)
	for _, c := range stored.Checks {
		if checkGroup(c.Code) != GroupSource {
			t.Errorf("网络、约束、一致性是现算的，不应存进库：%+v", c)
		}
	}
	if !strings.Contains(env.asker.questions[2], "阶段1、阶段2") {
		t.Error("参数表的提问应列出可用的阶段")
	}
	// 有待确认和错误：先返回问题清单，确认后才定稿
	_, err = env.svc.Finalize(ctx, d.ID, s3, false, "ops1")
	var ce *ConfirmError
	if !errors.As(err, &ce) || ce.Pending != 2 || len(ce.Errors) != 1 || len(ce.Mismatches) != 3 {
		t.Fatalf("应要求确认（2 个待确认、1 个错误、3 处对不上）：%v %+v", err, ce)
	}
	// 人把参数补全、改掉重叠的网段、出处改对，保存后再定稿就不用确认
	rows := a.Params
	rows[1].Source = "阶段2"
	rows[2].Value, rows[2].Source = "10.244.0.0/16", "张三确认"
	rows[3].Source = "李四确认"
	rows[4].Value, rows[4].Source = "10", "张三确认"
	rows[5].Value, rows[5].Source = "shop", "需求"
	saved, err := env.svc.SaveEdit(ctx, d.ID, s3, EditInput{BaseVersion: 1, Params: rows}, "ops2")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range saved.Checks {
		if c.Level != LevelInfo {
			t.Errorf("改好以后不应再有警告和错误：%+v", c)
		}
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s3, false, "ops1"); err != nil {
		t.Fatalf("补全后应能直接定稿：%v", err)
	}

	// 重新打开阶段 1：后面两个阶段标“需要更新”，不能发布
	if _, marked, err := env.svc.Reopen(ctx, d.ID, s1, "ops1"); err != nil || marked != 2 {
		t.Fatalf("重新打开应标出 2 个阶段：%d %v", marked, err)
	}
	if v := env.stage(t, d.ID, 3); !v.Stale || v.Status != StageFinal {
		t.Fatalf("阶段 3 应是已定稿 + 需要更新：%+v", v.Stage)
	}
	if _, err := env.svc.Merge(ctx, d.ID, MergeInput{}, "ops1"); !errors.Is(err, ErrState) {
		t.Fatalf("没全部定稿不应能合并：%v", err)
	}
	// 让 Agent 按意见修改阶段 1：提问里带当前版本和修改意见，不带范本
	if _, err := env.svc.Revise(ctx, d.ID, s1, "", "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("修改意见为空应拒绝：%v", err)
	}
	if _, err := env.svc.Revise(ctx, d.ID, s1, "补充回退方案", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	if q := env.asker.questions[3]; !strings.Contains(q, "补充回退方案") || !strings.Contains(q, "当前版本（v2）") || strings.Contains(q, "## 范本") {
		t.Fatalf("修改的提问不对：%s", q)
	}
	if _, err := env.svc.Finalize(ctx, d.ID, s1, false, "ops1"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Draft(ctx, d.ID, s2, "", "ops1"); !errors.Is(err, ErrState) {
		t.Fatalf("已定稿的阶段不应能直接起草：%v", err)
	}
	for _, id := range []uint{s2, s3} {
		if _, err := env.svc.KeepAsIs(ctx, d.ID, id, "ops1"); err != nil {
			t.Fatal(err)
		}
	}

	// 合并：这张开发单的阶段没选类别（和早先没有类别的开发单一样），3 篇文档放进环境库的“开发资料”根文件夹；
	// 正文带定稿说明和引用到的来源
	res, err := env.svc.Merge(ctx, d.ID, MergeInput{}, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Documents) != 3 || res.Work.Status != WorkPublished || res.Work.KBEnvironment == nil || *res.Work.KBEnvironment != "dev" {
		t.Fatalf("合并结果不对：%+v", res)
	}
	first := env.kb.created[0]
	if first.Origin != OriginDevWork || first.Environment != "dev" || first.Owner != "ops1" || first.Draft ||
		first.Sensitive != kbapi.SensitiveMask || first.Title != "demo-shop 新集群 · 概要设计" {
		t.Fatalf("合并的文档属性不对：%+v", first)
	}
	if env.kb.docIn("dev", "开发资料/demo-shop 新集群 · 概要设计") == nil || res.Documents[0].File != "开发资料/demo-shop 新集群 · 概要设计.md" {
		t.Fatalf("没有类别的阶段应放在开发资料根文件夹：%+v", res.Documents[0])
	}
	if !strings.HasPrefix(res.CommitMessage, "开发单 #") || !strings.Contains(res.CommitMessage, "- 新建 开发资料/demo-shop 新集群 · 参数表.yaml") {
		t.Errorf("建议的提交说明不对：%s", res.CommitMessage)
	}
	if !strings.Contains(first.Content, "第 3 版") || !strings.Contains(first.Content, "## 来源") ||
		!strings.Contains(first.Content, "[E1] 只读命令：cat /etc/os-release") || strings.Contains(first.Content, "没被引用的查询") {
		t.Fatalf("发布的正文不对：%s", first.Content)
	}
	if strings.Count(first.Content, "# demo-shop") != 1 || strings.Contains(first.Content, "\n# 概要设计") {
		t.Errorf("正文自己的一级标题应换成统一标题：%s", first.Content)
	}
	if !strings.Contains(env.kb.created[2].Content, "| 分类 | 参数 | 值 | 出处 | 说明 |") {
		t.Errorf("参数表应以表格发布：%s", env.kb.created[2].Content)
	}
	// 再合并：更新原来的文档，不重复新建；内容没变不出新版本，也不算冲突
	again, err := env.svc.Merge(ctx, d.ID, MergeInput{}, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	if len(env.kb.created) != 3 || len(env.kb.saved[1000]) != 1 || !again.Documents[0].Unchanged {
		t.Fatalf("再合并应更新原文档：新建 %d 篇，更新 %+v", len(env.kb.created), env.kb.saved)
	}

	// 删除：起草会话一起删
	if _, err := env.svc.Delete(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if len(env.asker.deleted) != 4 {
		t.Errorf("应删掉 4 个起草会话：%v", env.asker.deleted)
	}
	if _, err := env.svc.Get(ctx, d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删掉后应找不到：%v", err)
	}
}

// token 上限：用完后不能再起草；单次上限不超过剩下的额度。
func TestDevWorkBudget(t *testing.T) {
	env := newTestEnv(t, "# 概要设计\n内容")
	ctx := context.Background()
	in := workInput()
	in.TokenLimit = 2000
	d, err := env.svc.Create(ctx, env.scope, in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	s1 := d.Stages[0].ID
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	if env.asker.limits[0].MaxTokens != 2000 {
		t.Errorf("单次上限应收紧到剩下的 2000：%+v", env.asker.limits[0])
	}
	if _, err := env.svc.Revise(ctx, d.ID, s1, "再改改", "ops1"); err != nil {
		t.Fatal(err) // 用了 1500，还剩 500
	}
	env.runJobs(t)
	if env.asker.limits[1].MaxTokens != 500 {
		t.Errorf("第二次单次上限应为 500：%+v", env.asker.limits[1])
	}
	if _, err := env.svc.Revise(ctx, d.ID, s1, "再改改", "ops1"); !errors.Is(err, ErrBudget) {
		t.Fatalf("用完后应拒绝：%v", err)
	}
	w, _ := env.svc.Get(ctx, d.ID)
	if w.TokensUsed != 3000 {
		t.Errorf("已用应为 3000：%d", w.TokensUsed)
	}
}

// 停止：排队中直接取消（任务取到时跳过）；已经开始的交给对话服务停止；
// 服务重启中断的起草不再重跑；参数表没按格式输出时不出新版本、token 照算。
func TestDevWorkStopAndFailures(t *testing.T) {
	env := newTestEnv(t, "没有表格的回答")
	ctx := context.Background()
	in := workInput()
	in.Stages = []StageInput{{Name: "参数表", Kind: KindParams}}
	d, err := env.svc.Create(ctx, env.scope, in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	s1 := d.Stages[0].ID

	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	st, err := env.svc.Stop(ctx, d.ID, s1, "ops1")
	if err != nil || st.Status != StagePending || !strings.Contains(st.LastError, "取消") {
		t.Fatalf("排队中停止应直接取消：%+v %v", st, err)
	}
	env.runJobs(t)
	if len(env.asker.questions) != 0 {
		t.Fatal("取消后的任务不应再起草")
	}

	// 参数表没按格式：不出版本，记原因，token 照算
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	v := env.stage(t, d.ID, 1)
	if v.Status != StagePending || v.CurrentVersion != 0 || !strings.Contains(v.LastError, "没有按格式输出参数表") || v.GenConversationID == nil {
		t.Fatalf("没按格式应失败并保留会话：%+v", v.Stage)
	}
	w, _ := env.svc.Get(ctx, d.ID)
	if w.TokensUsed != 1500 {
		t.Errorf("失败的起草 token 也要算：%d", w.TokensUsed)
	}

	// 服务重启：任务被重新交回时，阶段已经有起草会话 → 记成中断，不再调用 Agent
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.svc.db.Model(&Stage{}).Where("id = ?", s1).Update("gen_conversation_id", 77)
	if _, err := env.svc.Stop(ctx, d.ID, s1, "ops1"); err != nil || len(env.asker.stopped) != 1 || env.asker.stopped[0] != 77 {
		t.Fatalf("已经开始的起草应交给对话服务停止：%v %v", err, env.asker.stopped)
	}
	asked := len(env.asker.questions)
	env.runJobs(t)
	v = env.stage(t, d.ID, 1)
	if len(env.asker.questions) != asked || v.Status != StagePending || !strings.Contains(v.LastError, "中断") {
		t.Fatalf("重启中断的起草不应重跑：%+v", v.Stage)
	}
}

// 修改阶段列表：已经开始的阶段不能删、不能挪；还没开始的可以加、删、调顺序、改名、换范本。
func TestDevWorkUpdateStages(t *testing.T) {
	env := newTestEnv(t, "# 概要设计\n内容")
	ctx := context.Background()
	d, err := env.svc.Create(ctx, env.scope, workInput(), "ops1")
	if err != nil {
		t.Fatal(err)
	}
	s1, s2, s3 := d.Stages[0].ID, d.Stages[1].ID, d.Stages[2].ID
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)

	in := workInput()
	in.Stages = []StageInput{{ID: s2, Name: "详细设计"}, {ID: s1, Name: "概要设计"}, {ID: s3, Name: "参数表"}}
	if _, err := env.svc.Update(ctx, d.ID, in, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("已开始的阶段不能挪位置：%v", err)
	}
	in.Stages = []StageInput{{ID: s2, Name: "详细设计"}, {ID: s3, Name: "参数表"}}
	if _, err := env.svc.Update(ctx, d.ID, in, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("已开始的阶段不能删：%v", err)
	}
	in.Name = "改名后的开发单"
	in.Stages = []StageInput{
		{ID: s1, Name: "基本设计"},
		{Name: "测试方案", Kind: KindDoc},
		{ID: s3, Name: "参数表", TemplateDocIDs: []uint{45}},
	}
	d2, err := env.svc.Update(ctx, d.ID, in, "ops2")
	if err != nil {
		t.Fatal(err)
	}
	if d2.Name != "改名后的开发单" || len(d2.Stages) != 3 || d2.Stages[0].Name != "基本设计" || d2.Stages[1].Name != "测试方案" ||
		d2.Stages[2].ID != s3 || d2.Stages[2].Seq != 3 || len(d2.Stages[2].TemplateDocIDs) != 1 || d2.Stages[0].CurrentVersion != 1 {
		t.Fatalf("阶段调整不对：%+v", d2.Stages)
	}
	if d2.UpdatedBy != "ops2" {
		t.Errorf("应记下修改人：%s", d2.UpdatedBy)
	}
	list, err := env.svc.List(ctx, env.scope)
	if err != nil || len(list) != 1 || len(list[0].Stages) != 3 {
		t.Fatalf("列表不对：%+v %v", list, err)
	}
	if other, _ := env.svc.List(ctx, inventory.Scope{ProjectID: "demo", Environment: "prod"}); len(other) != 0 {
		t.Errorf("别的环境不应看到：%+v", other)
	}
}

// 组织约束：项目通用约束和本环境约束合在一起交给 Agent；参数表按约束检查；
// 改了约束，打开阶段时检查结果马上按新规则重算，不用重新起草；定稿时违反约束要确认。
func TestDevWorkConstraints(t *testing.T) {
	env := newTestEnv(t, paramsAnswer)
	ctx := context.Background()

	if _, err := env.svc.SaveConstraints(ctx, "demo", "nope", ConstraintInput{}, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("不存在的环境应拒绝：%v", err)
	}
	if _, err := env.svc.SaveConstraints(ctx, "demo", "dev", ConstraintInput{Rules: Rules{AllowedCIDRs: []string{"10.0.0.0/33"}}}, "ops1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("写错的网段应拒绝：%v", err)
	}
	if _, err := env.svc.SaveConstraints(ctx, "demo", "", ConstraintInput{Content: "主机名统一用 demo- 前缀",
		Rules: Rules{RequiredParams: []string{"NTP 服务器"}}}, "admin"); err != nil {
		t.Fatal(err)
	}
	envRules := ConstraintInput{Content: "开发环境的网段从 10.0.0.0/8 里分", Rules: Rules{AllowedCIDRs: []string{"10.0.0.0/8"}, ReservedCIDRs: []string{"192.168.0.0/16"}}}
	if _, err := env.svc.SaveConstraints(ctx, "demo", "dev", envRules, "ops1"); err != nil {
		t.Fatal(err)
	}
	cs, err := env.svc.GetConstraints(ctx, env.scope)
	if err != nil || cs.Project.Content != "主机名统一用 demo- 前缀" || cs.Environment.UpdatedBy != "ops1" ||
		fmtStrings(cs.Environment.Rules.ReservedCIDRs) != "[192.168.0.0/16]" || cs.Project.Rules.AllowedCIDRs == nil {
		t.Fatalf("读出的约束不对：%+v %v", cs, err)
	}
	if other, _ := env.svc.GetConstraints(ctx, inventory.Scope{ProjectID: "demo", Environment: "prod"}); other.Environment.ID != 0 || other.Project.ID == 0 {
		t.Errorf("别的环境只应看到项目通用约束：%+v", other)
	}

	in := workInput()
	in.Stages = []StageInput{{Name: "参数表", Kind: KindParams}}
	d, err := env.svc.Create(ctx, env.scope, in, "ops1")
	if err != nil {
		t.Fatal(err)
	}
	s1 := d.Stages[0].ID
	if _, err := env.svc.Draft(ctx, d.ID, s1, "", "ops1"); err != nil {
		t.Fatal(err)
	}
	env.runJobs(t)
	q := env.asker.questions[0]
	for _, want := range []string{"## 组织约束（必须遵守）", "### 项目通用约束\n\n主机名统一用 demo- 前缀", "### 本环境（dev）的约束",
		"只能在这些网段里：10.0.0.0/8", "必须包含这些参数", "约束要求必须有的参数都要列出来"} {
		if !strings.Contains(q, want) {
			t.Errorf("提问里应有 %q：%s", want, q)
		}
	}

	groups := func() map[string]string {
		t.Helper()
		st, err := env.svc.GetStage(ctx, d.ID, s1)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, c := range st.Current.Checks {
			out[c.Code] = c.Group
		}
		return out
	}
	got := groups()
	// 节点网段 192.168.10.0/24 和保留网段重叠、不在允许网段里（Pod 网段的出处阶段不存在，已改待确认）；没有 NTP 服务器
	if got["reserved_overlap"] != GroupConstraint || got["outside_allowed"] != GroupConstraint || got["required_missing"] != GroupConstraint {
		t.Fatalf("应按约束查出问题：%+v", got)
	}
	if v := env.stage(t, d.ID, 1); v.Errors != 2 {
		t.Errorf("开发单上的错误数应算上约束：%+v", v)
	}
	_, err = env.svc.Finalize(ctx, d.ID, s1, false, "ops1")
	var ce *ConfirmError
	if !errors.As(err, &ce) || !strings.Contains(strings.Join(ce.Errors, "\n"), "保留的网段 192.168.0.0/16") {
		t.Fatalf("违反约束定稿要确认：%v", err)
	}

	// 改约束：去掉保留网段、允许网段改成 192.168.0.0/16。不用重新起草，打开时就是新结果
	envRules.Rules = Rules{AllowedCIDRs: []string{"192.168.0.0/16"}}
	if _, err := env.svc.SaveConstraints(ctx, "demo", "dev", envRules, "ops1"); err != nil {
		t.Fatal(err)
	}
	got = groups()
	if _, ok := got["reserved_overlap"]; ok {
		t.Errorf("去掉保留网段后不应再报重叠：%+v", got)
	}
	if _, ok := got["outside_allowed"]; ok {
		t.Errorf("网段都在新的允许网段里：%+v", got)
	}
	if got["required_missing"] == "" {
		t.Errorf("项目通用约束还在，仍缺 NTP 服务器：%+v", got)
	}
}

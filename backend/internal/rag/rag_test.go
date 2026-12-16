package rag

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"math"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// ---- 测试用的假向量模型和重排模型 ----

// fakeModels 是一个假的 OpenAI 兼容接口：/embeddings 按词袋哈希生成向量（用词相近的文字向量也相近），
// /rerank 按问题和文档共有的词数排序。
type fakeModels struct {
	server      *httptest.Server
	dims        int // 请求里没带 dimensions 时返回的维度
	embedCalls  atomic.Int32
	rerankCalls atomic.Int32
	fail        atomic.Bool // 为 true 时 /embeddings 返回 401
}

func newFakeModels(t *testing.T, dims int) *fakeModels {
	f := &fakeModels{dims: dims}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		f.embedCalls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-key" || f.fail.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"message":"invalid api key test-key"}}`))
			return
		}
		var req embedRequest
		json.NewDecoder(r.Body).Decode(&req)
		dims := f.dims
		if req.Dimensions > 0 {
			dims = req.Dimensions
		}
		var resp embedResponse
		for i, text := range req.Input {
			resp.Data = append(resp.Data, struct {
				Index     int       `json:"index"`
				Embedding []float32 `json:"embedding"`
			}{Index: i, Embedding: bagOfWords(text, dims)})
		}
		json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/v1/rerank", func(w http.ResponseWriter, r *http.Request) {
		f.rerankCalls.Add(1)
		var req rerankRequest
		json.NewDecoder(r.Body).Decode(&req)
		query := map[string]bool{}
		for _, t := range tokenize(req.Query) {
			query[t] = true
		}
		var resp rerankResponse
		for i, d := range req.Documents {
			score := 0.0
			for _, t := range tokenize(d) {
				if query[t] {
					score++
				}
			}
			resp.Results = append(resp.Results, struct {
				Index          int     `json:"index"`
				RelevanceScore float64 `json:"relevance_score"`
			}{i, score})
		}
		sort.SliceStable(resp.Results, func(i, j int) bool { return resp.Results[i].RelevanceScore > resp.Results[j].RelevanceScore })
		if len(resp.Results) > req.TopN {
			resp.Results = resp.Results[:req.TopN]
		}
		json.NewEncoder(w).Encode(resp)
	})
	f.server = httptest.NewServer(mux)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakeModels) baseURL() string { return f.server.URL + "/v1" }

// bagOfWords 把文字的词哈希到各维度上，再归一化。
func bagOfWords(text string, dims int) []float32 {
	v := make([]float32, dims)
	for _, t := range tokenize(text) {
		h := fnv.New32a()
		h.Write([]byte(t))
		v[int(h.Sum32())%dims]++
	}
	var norm float64
	for _, x := range v {
		norm += float64(x * x)
	}
	if norm == 0 {
		v[0] = 1
		return v
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(norm))
	}
	return v
}

// ---- 测试环境 ----

type testEnv struct {
	svc   *Service
	db    *gorm.DB
	queue *jobs.PGQueue
	ctx   context.Context
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	db := storagetest.GormKnowledge(t)
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	queue := jobs.NewPGQueue(db)
	svc := NewService(Options{
		DB: db, Queue: queue, Sealer: sealer,
		// 本机测试库是 pgvector 0.6.0：没有迭代扫描，建索引时关并行。
		Features: storage.Features{IterativeScan: false, AvoidParallelBuild: true},
	})
	return &testEnv{svc: svc, db: db, queue: queue, ctx: context.Background()}
}

// drain 把现在能执行的后台任务全部执行完（模拟 jobs.Worker）。
func (e *testEnv) drain(t *testing.T) {
	t.Helper()
	handlers := e.svc.JobHandlers()
	kinds := []string{JobIndexDocument, JobBuildGeneration, JobMaintain}
	for i := 0; i < 100; i++ {
		job, err := e.queue.Claim(e.ctx, kinds, "test")
		if err != nil {
			t.Fatal(err)
		}
		if job == nil {
			return
		}
		if err := handlers[job.Kind](e.ctx, job); err != nil {
			t.Fatalf("任务 %s 失败: %v", job.Kind, err)
		}
		e.queue.Complete(e.ctx, job.ID)
	}
	t.Fatal("任务一直执行不完")
}

func (e *testEnv) create(t *testing.T, in DocumentInput) *SaveResult {
	t.Helper()
	if in.ProjectID == "" {
		in.ProjectID = "demo"
	}
	res, err := e.svc.CreateDocument(e.ctx, in)
	if err != nil {
		t.Fatalf("新建文档失败: %v", err)
	}
	return res
}

func (e *testEnv) search(t *testing.T, q Query) *Result {
	t.Helper()
	if q.ProjectID == "" {
		q.ProjectID = "demo"
	}
	res, err := e.svc.Search(e.ctx, q)
	if err != nil {
		t.Fatalf("检索失败: %v", err)
	}
	return res
}

func titles(hits []Hit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.Title)
	}
	return out
}

const diskDoc = "# 磁盘满处理\n\n## 先确认\n\n用 df -h 看哪个分区满了，再用 du -sh /var/log/* 找大文件。\n\n## 清理\n\n清理 /var/log 下的旧日志，确认磁盘使用率下降到 80% 以下。\n"
const podDoc = "# Pod 反复重启排查\n\n先看 kubectl describe pod 的事件，再看 kubectl logs --previous。OOMKilled 说明内存不够。\n"

// ---- 目录 ----

func TestFolders(t *testing.T) {
	e := newTestEnv(t)
	plans, err := e.svc.CreateFolder(e.ctx, Library{ProjectID: "demo"}, nil, "应急预案", "张三")
	if err != nil {
		t.Fatal(err)
	}
	db, _ := e.svc.CreateFolder(e.ctx, Library{ProjectID: "demo"}, &plans.ID, "数据库", "张三")
	if _, err := e.svc.CreateFolder(e.ctx, Library{ProjectID: "demo"}, nil, "应急预案", "张三"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("同名目录应该报 ErrNameTaken，实际 %v", err)
	}
	if _, err := e.svc.CreateFolder(e.ctx, Library{ProjectID: "demo"}, nil, "a/b", "张三"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("带斜杠的目录名应该被拒绝，实际 %v", err)
	}
	if _, err := e.svc.MoveFolder(e.ctx, plans.ID, &db.ID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("移到自己的子目录里应该被拒绝，实际 %v", err)
	}
	doc := e.create(t, DocumentInput{FolderID: &db.ID, Title: "主库切换", Content: "主库挂了按这个步骤切换。"})

	moved, err := e.svc.DeleteFolder(e.ctx, plans.ID, "张三")
	if err != nil || moved != 1 {
		t.Fatalf("删除目录应该把 1 篇文档放进回收站，实际 %d，%v", moved, err)
	}
	folders, _ := e.svc.ListFolders(e.ctx, Library{ProjectID: "demo"})
	if len(folders) != 0 {
		t.Fatalf("子目录应该一起删除，还剩 %d 个", len(folders))
	}
	restored, err := e.svc.RestoreDocument(e.ctx, doc.Document.ID, "张三")
	if err != nil || restored.FolderID != nil {
		t.Fatalf("原目录已删除时应该恢复到根目录：%+v %v", restored, err)
	}
}

// ---- 文档、版本、关键词检索（没有向量模型） ----

func TestDocumentLifecycleKeywordOnly(t *testing.T) {
	e := newTestEnv(t)
	created := e.create(t, DocumentInput{Title: "磁盘满处理", Content: diskDoc, Owner: "张三", By: "张三"})
	doc := created.Document
	if doc.CurrentVersionID == nil || doc.PendingVersionID != nil || doc.IndexStatus != IndexOK {
		t.Fatalf("没有向量模型时新版本应该立刻生效：%+v", doc)
	}
	if view, _ := e.svc.GetDocument(e.ctx, doc.ID); view.Vectors != nil {
		t.Fatalf("没有向量模型时不应该返回向量覆盖：%+v", view.Vectors)
	}
	e.create(t, DocumentInput{Title: "Pod 反复重启排查", Content: podDoc})

	res := e.search(t, Query{Text: "磁盘满了怎么清理日志"})
	if len(res.Hits) == 0 || res.Hits[0].Title != "磁盘满处理" {
		t.Fatalf("关键词检索第一条应该是磁盘满处理，实际 %v", titles(res.Hits))
	}
	if res.Mode != ModeKeyword || len(res.Notes) == 0 {
		t.Fatalf("没有向量模型时应该说明只用了关键词：%+v", res)
	}
	if h := res.Hits[0]; h.VersionNo != 1 || h.StartLine == 0 || h.Heading == "" {
		t.Fatalf("命中片段应该带版本号、行号和章节：%+v", h)
	}
	if res := e.search(t, Query{Text: "OOMKilled"}); len(res.Hits) == 0 || res.Hits[0].Title != "Pod 反复重启排查" {
		t.Fatalf("英文词也要能检索到，实际 %v", titles(res.Hits))
	}

	// 内容没变：不新建版本。
	same, err := e.svc.SaveContent(e.ctx, doc.ID, ContentInput{Content: strings.ReplaceAll(diskDoc, "\n", "\r\n"), By: "李四"})
	if err != nil || !same.Unchanged {
		t.Fatalf("内容一样（只差换行符）应该不新建版本：%+v %v", same, err)
	}
	// 改了内容：第 2 版立刻生效，检索到新内容。
	v2, err := e.svc.SaveContent(e.ctx, doc.ID, ContentInput{Content: diskDoc + "\n## 预防\n\n给 logrotate 配置按天轮转。\n", Note: "加预防", By: "李四"})
	if err != nil || v2.Version.VersionNo != 2 {
		t.Fatalf("应该新建第 2 版：%+v %v", v2, err)
	}
	if res := e.search(t, Query{Text: "logrotate"}); len(res.Hits) != 1 || res.Hits[0].VersionNo != 2 {
		t.Fatalf("应该检索到第 2 版的内容：%+v", res.Hits)
	}
	// 只保留当前版本的片段。
	var versionsWithChunks int64
	e.db.Raw(`SELECT count(DISTINCT version_id) FROM kb_chunks WHERE document_id = ?`, doc.ID).Scan(&versionsWithChunks)
	if versionsWithChunks != 1 {
		t.Fatalf("旧版本的片段应该删掉，现在有 %d 个版本的片段", versionsWithChunks)
	}

	// 恢复第 1 版 = 新建第 3 版。
	v3, err := e.svc.RestoreVersion(e.ctx, doc.ID, 1, "李四")
	if err != nil || v3.Version.VersionNo != 3 || v3.Version.ContentHash != created.Version.ContentHash {
		t.Fatalf("恢复第 1 版应该新建内容相同的第 3 版：%+v %v", v3, err)
	}
	versions, _ := e.svc.ListVersions(e.ctx, doc.ID)
	if len(versions) != 3 || versions[0].VersionNo != 3 || versions[0].Content != "" {
		t.Fatalf("版本列表应该有 3 个、新的在前、不带正文：%+v", versions)
	}

	// 改标题会更新关键词（标题权重最高）。
	if _, err := e.svc.UpdateMeta(e.ctx, doc.ID, MetaInput{Title: "存储空间告急手册", Owner: "张三"}); err != nil {
		t.Fatal(err)
	}
	if res := e.search(t, Query{Text: "存储空间告急"}); len(res.Hits) == 0 || res.Hits[0].DocumentID != doc.ID {
		t.Fatalf("改标题后用新标题应该能检索到：%v", titles(res.Hits))
	}

	// 删除：从检索里消失；恢复后回来；引用状态显示已删除 / 当前版本号。
	e.svc.DeleteDocument(e.ctx, doc.ID, "李四")
	if res := e.search(t, Query{Text: "磁盘"}); len(res.Hits) != 0 {
		t.Fatalf("删除后不应该再检索到：%v", titles(res.Hits))
	}
	states, _ := e.svc.CitationStatus(e.ctx, []uint{doc.ID, 999})
	if !states[0].Deleted || !states[1].Deleted {
		t.Fatalf("回收站里和彻底删除的文档都应该显示已删除：%+v", states)
	}
	trash, _ := e.svc.ListTrash(e.ctx, Library{ProjectID: "demo"})
	if len(trash) != 1 || trash[0].PurgeAt.Before(time.Now().Add(29*24*time.Hour)) {
		t.Fatalf("回收站应该有 1 篇，30 天后清理：%+v", trash)
	}
	e.svc.RestoreDocument(e.ctx, doc.ID, "李四")
	states, _ = e.svc.CitationStatus(e.ctx, []uint{doc.ID})
	if states[0].Deleted || states[0].CurrentVersionNo != 3 {
		t.Fatalf("恢复后应该是第 3 版、没删除：%+v", states)
	}

	// 彻底删除只能对回收站里的文档。
	if _, err := e.svc.PurgeDocument(e.ctx, doc.ID); !errors.Is(err, ErrDocumentNotFound) {
		t.Fatalf("不在回收站的文档不能彻底删除：%v", err)
	}
	e.svc.DeleteDocument(e.ctx, doc.ID, "李四")
	if _, err := e.svc.PurgeDocument(e.ctx, doc.ID); err != nil {
		t.Fatal(err)
	}
	var left int64
	e.db.Raw(`SELECT count(*) FROM kb_versions WHERE document_id = ?`, doc.ID).Scan(&left)
	if left != 0 {
		t.Fatalf("彻底删除后版本应该一起删掉，还剩 %d 个", left)
	}
}

func TestScopeFiltersAndDrafts(t *testing.T) {
	e := newTestEnv(t)
	e.create(t, DocumentInput{Title: "生产环境磁盘", Content: "生产环境磁盘满时先扩容。", Environment: "prod"})
	e.create(t, DocumentInput{Title: "订单服务磁盘", Content: "订单服务磁盘满时清理导出文件。", Services: []string{"order"}})
	e.create(t, DocumentInput{Title: "通用磁盘", Content: "磁盘满时清理日志。"})
	e.create(t, DocumentInput{ProjectID: "other", Title: "别的项目磁盘", Content: "磁盘满时找运维。"})
	draft := e.create(t, DocumentInput{Title: "磁盘故障复盘", Content: "磁盘满导致服务不可用的复盘。", Draft: true, Origin: OriginIncident, Environment: "dev"})

	got := titles(e.search(t, Query{Environment: "dev", Text: "磁盘满"}).Hits)
	if strings.Join(sortedCopy(got), ",") != "订单服务磁盘,通用磁盘" {
		t.Fatalf("dev 环境应该只看到通用库的文档（别的环境库、草稿和别的项目都不算），实际 %v", got)
	}
	got = titles(e.search(t, Query{Environment: "prod", Service: "payment", Text: "磁盘满"}).Hits)
	if strings.Join(sortedCopy(got), ",") != "生产环境磁盘,通用磁盘" {
		t.Fatalf("prod + payment 应该看到 prod 环境库和通用库的文档，实际 %v", got)
	}
	got = titles(e.search(t, Query{Text: "磁盘满"}).Hits)
	if strings.Join(sortedCopy(got), ",") != "订单服务磁盘,通用磁盘" {
		t.Fatalf("没有环境时只能查通用库，实际 %v", got)
	}

	if _, err := e.svc.PublishDraft(e.ctx, draft.Document.ID, "张三"); err != nil {
		t.Fatal(err)
	}
	got = titles(e.search(t, Query{Environment: "dev", Text: "复盘"}).Hits)
	if len(got) != 1 || got[0] != "磁盘故障复盘" {
		t.Fatalf("草稿发布后应该能在它的环境库检索到，实际 %v", got)
	}
	if got = titles(e.search(t, Query{Environment: "prod", Text: "复盘"}).Hits); len(got) != 0 {
		t.Fatalf("dev 环境库的文档 prod 不该查到，实际 %v", got)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func TestSensitiveContent(t *testing.T) {
	e := newTestEnv(t)
	content := "连接方式：\npassword=Sup3rSecret!\n"
	_, err := e.svc.CreateDocument(e.ctx, DocumentInput{ProjectID: "demo", Title: "数据库连接", Content: content})
	var sensitive *SensitiveError
	if !errors.As(err, &sensitive) || len(sensitive.Findings) == 0 || strings.Contains(sensitive.Findings[0].Preview, "Sup3rSecret") {
		t.Fatalf("应该返回打码后的敏感信息列表：%v", err)
	}
	res, err := e.svc.CreateDocument(e.ctx, DocumentInput{ProjectID: "demo", Title: "数据库连接", Content: content, Sensitive: SensitiveMask})
	if err != nil || strings.Contains(res.Version.Content, "Sup3rSecret") || len(res.Sensitive) == 0 || !res.Sensitive[0].Masked {
		t.Fatalf("选择打码后保存的内容里不应该有密码：%+v %v", res, err)
	}
}

func TestUploadBatchAndZip(t *testing.T) {
	e := newTestEnv(t)
	zipData := buildZip(t, map[string]string{
		"应急预案/磁盘满处理.md":    diskDoc,
		"应急预案/数据库/主库切换.md": "主库切换步骤。\ntoken: abcdefghijklmnop1234\n",
		"图片/架构.png":        "png",
	})
	res, err := e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{
		{Name: "预案.zip", Data: zipData},
		{Name: `C:\docs\Pod 反复重启排查.md`, Data: []byte(podDoc)},
	}, By: "张三"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Counts[UploadCreated] != 3 || res.Counts[UploadSkipped] != 1 {
		t.Fatalf("应该新建 3 篇、跳过 1 个：%+v", res)
	}
	for _, item := range res.Items {
		if strings.HasSuffix(item.Name, "主库切换.md") && (len(item.Sensitive) == 0 || !item.Sensitive[0].Masked) {
			t.Fatalf("批量导入发现敏感信息时应该默认打码：%+v", item)
		}
	}
	folders, _ := e.svc.ListFolders(e.ctx, Library{ProjectID: "demo"})
	if len(folders) != 2 {
		t.Fatalf("zip 里的目录应该建成 2 个知识库目录，实际 %d 个", len(folders))
	}

	// 再传一次同名文件：存为新版本，内容一样的不变。
	res, err = e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{
		{Name: "Pod 反复重启排查.md", Data: []byte(podDoc + "\n补充：看 events。\n")},
	}, By: "张三"})
	if err != nil || res.Counts[UploadUpdated] != 1 || res.Items[0].VersionNo != 2 {
		t.Fatalf("同名文件应该保存为第 2 版：%+v %v", res, err)
	}
	// 单个文件有敏感信息、没有选择处理方式：返回 SensitiveError 让页面问用户。
	_, err = e.svc.Upload(e.ctx, UploadRequest{Library: Library{ProjectID: "demo"}, Files: []UploadedFile{
		{Name: "密钥.md", Data: []byte("password=abc12345678\n")},
	}})
	var sensitive *SensitiveError
	if !errors.As(err, &sensitive) {
		t.Fatalf("单个文件应该返回 SensitiveError，实际 %v", err)
	}
}

// ---- 向量模型：建代次、增量索引、切换模型、混合检索和重排 ----

func TestEmbeddingGenerationsAndHybridSearch(t *testing.T) {
	e := newTestEnv(t)
	models := newFakeModels(t, 16)
	disk := e.create(t, DocumentInput{Title: "磁盘满处理", Content: diskDoc})
	e.create(t, DocumentInput{Title: "Pod 反复重启排查", Content: podDoc})

	// 维度填错：保存前的测试就会发现（硅基流动这类不支持自选维度，返回模型自带的 16 维）。
	if _, err := e.svc.SaveEmbedding(e.ctx, EmbeddingInput{Provider: "siliconflow", BaseURL: models.baseURL(), Model: "m1", Dims: 8, APIKey: "test-key"}, "admin"); err == nil {
		t.Fatal("维度和模型返回的不一致时应该报错")
	}
	// key 错误：报错里不能带 key。
	if _, err := e.svc.SaveEmbedding(e.ctx, EmbeddingInput{Provider: "custom", BaseURL: models.baseURL(), Model: "m1", APIKey: "wrong"}, "admin"); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("key 错误应该报错且不带 key：%v", err)
	}

	saved, err := e.svc.SaveEmbedding(e.ctx, EmbeddingInput{Provider: "custom", BaseURL: models.baseURL(), Model: "m1", APIKey: "test-key"}, "admin")
	if err != nil || !saved.Rebuild || saved.Generation.Dims != 16 || saved.Generation.Status != GenBuilding {
		t.Fatalf("第一次配置应该新建一个 16 维的建设中代次：%+v %v", saved, err)
	}
	// 建设期间检索照常（只用关键词）。
	if res := e.search(t, Query{Text: "磁盘"}); res.Mode != ModeKeyword || len(res.Hits) == 0 {
		t.Fatalf("建设期间应该照常用关键词检索：%+v", res)
	}
	e.drain(t)
	settings, _ := e.svc.Settings(e.ctx)
	if settings.Active == nil || settings.Building != nil || settings.Active.Done != settings.Active.Total || settings.Stats.Embeddings == 0 {
		t.Fatalf("建完后应该切换为使用中：%+v", settings)
	}
	// 页面上能看到每篇文档的向量覆盖：建完后全部片段都有向量。
	if view, _ := e.svc.GetDocument(e.ctx, disk.Document.ID); view.Vectors == nil || view.Vectors.Model != "m1" ||
		view.Vectors.Total == 0 || view.Vectors.Embedded != view.Vectors.Total {
		t.Fatalf("建完后文档的向量应该齐全：%+v", view.Vectors)
	}
	var indexes int64
	e.db.Raw(`SELECT count(*) FROM pg_indexes WHERE indexname = ?`, vectorIndexName(settings.Active.ID)).Scan(&indexes)
	if indexes != 1 {
		t.Fatal("应该给代次建好 HNSW 索引")
	}

	// 混合检索：两路都命中的排在前面。
	res := e.search(t, Query{Text: "磁盘使用率下降"})
	if res.Mode != ModeHybrid || len(res.Hits) == 0 || res.Hits[0].DocumentID != disk.Document.ID {
		t.Fatalf("混合检索第一条应该是磁盘满处理：%+v", res)
	}
	if strings.Join(res.Hits[0].MatchedBy, ",") != "keyword,vector" {
		t.Fatalf("第一条应该是两路都命中：%v", res.Hits[0].MatchedBy)
	}
	vecOnly := e.search(t, Query{Text: "kubectl describe pod", Mode: ModeVector})
	if len(vecOnly.Hits) == 0 || vecOnly.Hits[0].Title != "Pod 反复重启排查" {
		t.Fatalf("只用向量也应该找到：%v", titles(vecOnly.Hits))
	}

	// 保存新内容：在算完向量之前，检索到的仍是旧版本；算完后一起切换。
	callsBefore := models.embedCalls.Load()
	v2, err := e.svc.SaveContent(e.ctx, disk.Document.ID, ContentInput{Content: diskDoc + "\n## 预防\n\n配置 logrotate。\n", By: "李四"})
	if err != nil || v2.Document.IndexStatus != IndexPending || v2.Document.PendingVersionID == nil {
		t.Fatalf("有向量模型时新版本应该先挂起：%+v %v", v2, err)
	}
	if res := e.search(t, Query{Text: "logrotate", Mode: ModeKeyword}); len(res.Hits) != 0 {
		t.Fatalf("切换前不应该检索到新内容：%v", titles(res.Hits))
	}
	e.drain(t)
	// 增量：没变的片段复用向量，这次只给新增的那一段算了向量（1 次调用）。
	if calls := models.embedCalls.Load() - callsBefore; calls != 1 {
		t.Fatalf("只应该给新片段算一次向量，实际调用 %d 次", calls)
	}
	if res := e.search(t, Query{Text: "logrotate"}); len(res.Hits) == 0 || res.Hits[0].VersionNo != 2 {
		t.Fatalf("切换后应该检索到第 2 版：%+v", res.Hits)
	}

	// 向量模型出错：版本照样切换，标“向量未建好”，检索退回关键词。
	models.fail.Store(true)
	v3, _ := e.svc.SaveContent(e.ctx, disk.Document.ID, ContentInput{Content: diskDoc + "\n## 新增\n\n扩容磁盘。\n", By: "李四"})
	e.drain(t)
	view, _ := e.svc.GetDocument(e.ctx, disk.Document.ID)
	if view.IndexStatus != IndexKeywords || view.CurrentVersionNo != 3 || strings.Contains(view.IndexError, "test-key") {
		t.Fatalf("向量模型出错时应该照样切换并标出原因（不带 key）：%+v", view.Document)
	}
	if v := view.Vectors; v == nil || v.Embedded >= v.Total {
		t.Fatalf("新增的片段没算出向量，覆盖数应该少于片段数：%+v", v)
	}
	if res := e.search(t, Query{Text: "扩容"}); len(res.Hits) == 0 || res.Mode != ModeKeyword {
		t.Fatalf("向量模型出错时应该退回关键词检索：%+v", res)
	}
	models.fail.Store(false)
	if err := e.svc.RetryIndex(e.ctx, v3.Document.ID); err != nil {
		t.Fatal(err)
	}
	e.drain(t)
	view, _ = e.svc.GetDocument(e.ctx, disk.Document.ID)
	if view.IndexStatus != IndexOK || view.Vectors.Embedded != view.Vectors.Total {
		t.Fatalf("重试成功后应该恢复正常：%+v %+v", view.Document, view.Vectors)
	}

	// 只改 key：不重建。换维度：新建代次，建完切换，旧代次退役。
	same, err := e.svc.SaveEmbedding(e.ctx, EmbeddingInput{Provider: "custom", BaseURL: models.baseURL(), Model: "m1"}, "admin")
	if err != nil || same.Rebuild {
		t.Fatalf("模型没变（key 沿用）不应该重建：%+v %v", same, err)
	}
	changed, err := e.svc.SaveEmbedding(e.ctx, EmbeddingInput{Provider: "openai", BaseURL: models.baseURL(), Model: "m2", Dims: 32}, "admin")
	if err != nil || !changed.Rebuild || changed.Generation.Dims != 32 {
		t.Fatalf("换模型应该重建：%+v %v", changed, err)
	}
	if res := e.search(t, Query{Text: "磁盘使用率下降"}); res.Mode != ModeHybrid {
		t.Fatalf("重建期间应该继续用旧代次做混合检索：%+v", res)
	}
	e.drain(t)
	settings, _ = e.svc.Settings(e.ctx)
	if settings.Active == nil || settings.Active.ID != changed.Generation.ID || settings.Active.Dims != 32 {
		t.Fatalf("应该切换到新代次：%+v", settings.Active)
	}
	if res := e.search(t, Query{Text: "磁盘使用率下降"}); res.Mode != ModeHybrid || res.Hits[0].DocumentID != disk.Document.ID {
		t.Fatalf("新代次的混合检索：%+v", res)
	}

	// 重排：配置后默认检索会重排；重排服务挂了退回融合结果。
	if err := e.svc.SaveRerank(e.ctx, RerankInput{URL: models.server.URL + "/v1/rerank", Model: "r1", APIKey: "test-key"}, "admin"); err != nil {
		t.Fatal(err)
	}
	res = e.search(t, Query{Text: "Pod 重启 OOMKilled"})
	if len(res.Hits) == 0 || res.Hits[0].Title != "Pod 反复重启排查" || res.Hits[0].MatchedBy[len(res.Hits[0].MatchedBy)-1] != "rerank" {
		t.Fatalf("应该经过重排：%+v", res.Hits)
	}

	// 检索评估：四种方式都可用，命中率 100%。
	e.svc.CreateEvalCase(e.ctx, EvalCaseInput{ProjectID: "demo", Question: "磁盘满了怎么办", ExpectedDocIDs: []uint{disk.Document.ID}}, "admin")
	report, err := e.svc.RunEval(e.ctx, Library{ProjectID: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range report.Modes {
		// 假向量模型只是词袋哈希，只用向量时排名不一定第一，只要求前 5 里有。
		if !m.Available || m.HitRate != 1 || (m.Mode != ModeVector && m.MRR != 1) {
			t.Fatalf("%s 应该可用且都找到：%+v", m.Label, m)
		}
	}

	// 停用向量模型：只用关键词。
	if err := e.svc.DisableEmbedding(e.ctx); err != nil {
		t.Fatal(err)
	}
	if res := e.search(t, Query{Text: "磁盘", Mode: ModeHybrid}); res.Mode != ModeKeyword {
		t.Fatalf("停用后应该只用关键词：%+v", res)
	}
	if docs, _ := e.svc.ListDocuments(e.ctx, ListFilter{Library: Library{ProjectID: "demo"}}); len(docs) == 0 || docs[0].Vectors != nil {
		t.Fatalf("停用后列表不应该再显示向量覆盖：%+v", docs)
	}
}

func TestMaintainPurgesExpired(t *testing.T) {
	e := newTestEnv(t)
	doc := e.create(t, DocumentInput{Title: "旧文档", Content: "很久以前的内容。"})
	e.svc.DeleteDocument(e.ctx, doc.Document.ID, "张三")
	e.db.Exec(`UPDATE kb_documents SET deleted_at = now() - interval '31 days' WHERE id = ?`, doc.Document.ID)
	if err := e.svc.maintain(e.ctx); err != nil {
		t.Fatal(err)
	}
	var left int64
	e.db.Raw(`SELECT count(*) FROM kb_documents`).Scan(&left)
	if left != 0 {
		t.Fatal("回收站里超过 30 天的文档应该被彻底删除")
	}
	if err := e.svc.ScheduleMaintenance(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.svc.ScheduleMaintenance(e.ctx)
	var queued int64
	e.db.Raw(`SELECT count(*) FROM jobs WHERE kind = ? AND status = 'queued'`, JobMaintain).Scan(&queued)
	if queued != 1 {
		t.Fatalf("定期清理只应该排一个，实际 %d 个", queued)
	}
}

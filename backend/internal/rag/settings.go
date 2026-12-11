package rag

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/jobs"
)

// “设定 › 知识库”（见 docs/design/12 3.5、3.9 节）：向量模型、重排模型、检索参数。
//
// 向量模型的设置跟着“索引代次”走：
//   - 只改 key 或每批段数：直接改使用中的代次，不用重算；
//   - 改了接口地址、模型或维度：新建一个“建设中”的代次，后台把全部文档重新算一遍向量，
//     算完后在一个事务里切换，期间检索继续用旧代次。

// ProviderPreset 是页面上“厂商”下拉框的一项，选了以后自动填好接口地址、模型和维度。
type ProviderPreset struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	Dims      int    `json:"dims"`
	BatchSize int    `json:"batch_size"`
	// SendDims 表示这家的接口支持 dimensions 参数（可以自选维度）。不支持的按模型自带的维度。
	SendDims bool   `json:"send_dims"`
	NeedKey  bool   `json:"need_key"`
	Note     string `json:"note"`
	// Local 表示本地开源模型（跑在自己的机器上，数据不出内网），页面上单独分一组。
	Local bool `json:"local,omitempty"`
}

// 向量模型厂商（2026-12 按各家官方文档核实，见 docs/design/12 参考来源）。
var embeddingProviders = []ProviderPreset{
	{ID: "bailian", Name: "阿里云百炼", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1",
		Model: "text-embedding-v4", Dims: 1024, BatchSize: 10, SendDims: true, NeedKey: true,
		Note: "推荐。维度可选 64～2048，一次最多 10 段"},
	{ID: "zhipu", Name: "智谱", BaseURL: "https://open.bigmodel.cn/api/paas/v4",
		Model: "embedding-3", Dims: 1024, BatchSize: 64, SendDims: true, NeedKey: true,
		Note: "维度可选 256、512、1024（2048 超过向量索引 2000 维的上限，不能用）；同一个 key 也能用智谱的重排"},
	{ID: "siliconflow", Name: "硅基流动", BaseURL: "https://api.siliconflow.cn/v1",
		Model: "BAAI/bge-m3", Dims: 1024, BatchSize: 32, NeedKey: true,
		Note: "维度由模型决定"},
	{ID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1",
		Model: "text-embedding-3-small", Dims: 1536, BatchSize: 64, SendDims: true, NeedKey: true,
		Note: "国内访问需要代理"},
	// 本地开源模型（2026-12 按各项目官方文档整理）：地址是服务装在 SimpleOps 同一台机器时的默认地址。
	{ID: "ollama", Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1",
		Model: "bge-m3", Dims: 1024, BatchSize: 10, Local: true,
		Note: "先执行 ollama pull bge-m3；用 CPU 也能跑，约需 1.5GB 内存（演示虚拟机放不下）"},
	{ID: "vllm", Name: "vLLM", BaseURL: "http://127.0.0.1:8000/v1",
		Model: "BAAI/bge-m3", Dims: 1024, BatchSize: 32, Local: true,
		Note: "用 vllm serve BAAI/bge-m3 单独起一个服务（向量模型和对话模型不能是同一个进程），端口别和对话模型冲突"},
	{ID: "xinference", Name: "Xinference", BaseURL: "http://127.0.0.1:9997/v1",
		Model: "bge-m3", Dims: 1024, BatchSize: 32, Local: true,
		Note: "模型名填启动 embedding 模型时的 Model UID"},
	{ID: "lmstudio", Name: "LM Studio", BaseURL: "http://127.0.0.1:1234/v1", BatchSize: 10, Local: true,
		Note: "在 LM Studio 里加载一个 embedding 模型，模型名点“获取模型列表”或照抄 LM Studio 里的名字；维度按模型返回的为准"},
	{ID: "llamacpp", Name: "llama.cpp（llama-server）", BaseURL: "http://127.0.0.1:8080/v1", BatchSize: 10, Local: true,
		Note: "用 embedding 模型的 GGUF 单独启动 llama-server，加 --embeddings；维度按模型返回的为准"},
	{ID: "custom", Name: "其他（OpenAI 兼容接口）", BatchSize: 10,
		Note: "接口要兼容 OpenAI 的 /embeddings；维度按模型返回的为准"},
}

// RerankPreset 是重排模型的预设。
type RerankPreset struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	URL   string `json:"url"`
	Model string `json:"model"`
	Note  string `json:"note,omitempty"`
	Local bool   `json:"local,omitempty"`
}

var rerankProviders = []RerankPreset{
	{ID: "bailian", Name: "阿里云百炼", URL: "https://dashscope.aliyuncs.com/compatible-api/v1/reranks", Model: "qwen3-rerank"},
	{ID: "siliconflow", Name: "硅基流动", URL: "https://api.siliconflow.cn/v1/rerank", Model: "BAAI/bge-reranker-v2-m3"},
	// 智谱：和向量模型 embedding-3 用同一个 key（open.bigmodel.cn 的 API Key），一次最多 128 段。
	{ID: "zhipu", Name: "智谱", URL: "https://open.bigmodel.cn/api/paas/v4/rerank", Model: "rerank"},
	// 本地：三家的 /v1/rerank 都是 {model, query, documents, top_n} → {results: [{index, relevance_score}]}。Ollama 没有重排接口。
	{ID: "vllm", Name: "vLLM", URL: "http://127.0.0.1:8000/v1/rerank", Model: "BAAI/bge-reranker-v2-m3", Local: true,
		Note: "用 vllm serve BAAI/bge-reranker-v2-m3 单独起一个服务"},
	{ID: "xinference", Name: "Xinference", URL: "http://127.0.0.1:9997/v1/rerank", Model: "bge-reranker-v2-m3", Local: true,
		Note: "模型名填启动 rerank 模型时的 Model UID"},
	{ID: "llamacpp", Name: "llama.cpp（llama-server）", URL: "http://127.0.0.1:8080/v1/rerank", Model: "bge-reranker-v2-m3", Local: true,
		Note: "用重排模型的 GGUF 单独启动 llama-server，加 --reranking"},
	{ID: "custom", Name: "其他（{model, query, documents, top_n} 格式）"},
}

// providerPreset 按 ID 找厂商预设，找不到时当作“其他”。
func providerPreset(id string) ProviderPreset {
	for _, p := range embeddingProviders {
		if p.ID == id {
			return p
		}
	}
	return embeddingProviders[len(embeddingProviders)-1]
}

// GenerationView 是给页面看的索引代次（不含 key）。
type GenerationView struct {
	ID          uint       `json:"id"`
	Provider    string     `json:"provider"`
	BaseURL     string     `json:"base_url"`
	Model       string     `json:"model"`
	Dims        int        `json:"dims"`
	BatchSize   int        `json:"batch_size"`
	HasKey      bool       `json:"has_key"`
	Status      string     `json:"status"`
	Total       int        `json:"total"`
	Done        int        `json:"done"`
	Error       string     `json:"error"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	ActivatedAt *time.Time `json:"activated_at"`
}

func viewGeneration(g *Generation) *GenerationView {
	if g == nil {
		return nil
	}
	return &GenerationView{
		ID: g.ID, Provider: g.Provider, BaseURL: g.BaseURL, Model: g.Model, Dims: g.Dims, BatchSize: g.BatchSize,
		HasKey: g.APIKeyCipher != "", Status: g.Status, Total: g.Total, Done: g.Done, Error: g.Error,
		CreatedBy: g.CreatedBy, CreatedAt: g.CreatedAt, ActivatedAt: g.ActivatedAt,
	}
}

// RerankView 是给页面看的重排设置（不含 key）。
type RerankView struct {
	URL    string `json:"url"`
	Model  string `json:"model"`
	HasKey bool   `json:"has_key"`
}

// Stats 是知识库的规模。
type Stats struct {
	Documents  int64 `json:"documents"`
	Drafts     int64 `json:"drafts"`
	Chunks     int64 `json:"chunks"`
	Embeddings int64 `json:"embeddings"` // 使用中的代次里的向量数
}

// SettingsView 是“设定 › 知识库”页面的全部内容。
type SettingsView struct {
	Active             *GenerationView   `json:"active"`      // 使用中的向量模型，为空表示只用关键词检索
	Building           *GenerationView   `json:"building"`    // 正在重建的新向量模型
	LastFailed         *GenerationView   `json:"last_failed"` // 最近一次失败的重建（只在比使用中的新时显示）
	Rerank             RerankView        `json:"rerank"`
	Vision             VisionView        `json:"vision"` // 图片理解模型（vision.go）
	Retrieval          RetrievalSettings `json:"retrieval"`
	Stats              Stats             `json:"stats"`
	IterativeScan      bool              `json:"iterative_scan"` // pgvector 是否支持迭代索引扫描
	EmbeddingProviders []ProviderPreset  `json:"embedding_providers"`
	RerankProviders    []RerankPreset    `json:"rerank_providers"`
	VisionProviders    []VisionPreset    `json:"vision_providers"`
}

// Settings 读“设定 › 知识库”的全部内容。
func (s *Service) Settings(ctx context.Context) (*SettingsView, error) {
	db := s.db.WithContext(ctx)
	view := &SettingsView{
		IterativeScan:      s.features.IterativeScan,
		EmbeddingProviders: embeddingProviders,
		RerankProviders:    rerankProviders,
		VisionProviders:    visionProviders,
	}
	active, err := s.generationByStatus(ctx, GenActive)
	if err != nil {
		return nil, err
	}
	building, err := s.generationByStatus(ctx, GenBuilding)
	if err != nil {
		return nil, err
	}
	view.Active, view.Building = viewGeneration(active), viewGeneration(building)
	if failed, err := s.generationByStatus(ctx, GenFailed); err != nil {
		return nil, err
	} else if failed != nil && (active == nil || failed.CreatedAt.After(active.CreatedAt)) {
		view.LastFailed = viewGeneration(failed)
	}

	row, err := s.settingsRow(ctx)
	if err != nil {
		return nil, err
	}
	view.Rerank = RerankView{URL: row.Rerank.URL, Model: row.Rerank.Model, HasKey: row.RerankKeyCipher != ""}
	if view.Vision, err = s.visionView(ctx, row); err != nil {
		return nil, err
	}
	view.Retrieval = row.Retrieval.withDefaults()

	if err := db.Model(&Document{}).Where("deleted_at IS NULL AND status = ?", StatusPublished).Count(&view.Stats.Documents).Error; err != nil {
		return nil, err
	}
	if err := db.Model(&Document{}).Where("deleted_at IS NULL AND status = ?", StatusDraft).Count(&view.Stats.Drafts).Error; err != nil {
		return nil, err
	}
	if err := db.Raw(`SELECT count(*) FROM kb_chunks c JOIN kb_documents d ON d.current_version_id = c.version_id
		WHERE d.deleted_at IS NULL`).Scan(&view.Stats.Chunks).Error; err != nil {
		return nil, err
	}
	if active != nil {
		if err := db.Model(&struct{}{}).Table("kb_embeddings").Where("generation_id = ?", active.ID).
			Count(&view.Stats.Embeddings).Error; err != nil {
			return nil, err
		}
	}
	return view, nil
}

// EmbeddingInput 是页面上填写的向量模型设置。
type EmbeddingInput struct {
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	Dims      int    `json:"dims"`       // 0 表示用模型返回的维度
	BatchSize int    `json:"batch_size"` // 0 表示用厂商的默认值
	APIKey    string `json:"api_key"`    // 留空表示沿用已保存的 key（接口地址相同时）
}

// EmbeddingTest 是测试向量模型的结果。
type EmbeddingTest struct {
	Dims      int   `json:"dims"`
	LatencyMS int64 `json:"latency_ms"`
}

// SaveEmbeddingResult 是保存向量模型的结果。
type SaveEmbeddingResult struct {
	Generation GenerationView `json:"generation"`
	// Rebuild 为 true 表示要把全部文档重新算一遍向量（换了模型或维度），后台进行。
	Rebuild bool `json:"rebuild"`
}

// TestEmbedding 用填写的设置算一段文字的向量，确认能用，并返回实际维度。
func (s *Service) TestEmbedding(ctx context.Context, in EmbeddingInput) (*EmbeddingTest, error) {
	cfg, err := s.resolveEmbedding(ctx, in)
	if err != nil {
		return nil, err
	}
	return testEmbedding(ctx, cfg, in.Dims)
}

// SaveEmbedding 保存向量模型。保存前会先测试一次，确认能用、维度对得上。
func (s *Service) SaveEmbedding(ctx context.Context, in EmbeddingInput, by string) (*SaveEmbeddingResult, error) {
	cfg, err := s.resolveEmbedding(ctx, in)
	if err != nil {
		return nil, err
	}
	test, err := testEmbedding(ctx, cfg, in.Dims)
	if err != nil {
		return nil, err
	}
	cipher := ""
	if cfg.key != "" {
		if cipher, err = s.sealer.Seal(cfg.key); err != nil {
			return nil, err
		}
	}
	var (
		result SaveEmbeddingResult
		queue  uint
	)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var gens []Generation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("status IN ?", []string{GenActive, GenBuilding}).Find(&gens).Error; err != nil {
			return err
		}
		for i := range gens {
			g := &gens[i]
			if g.BaseURL == cfg.baseURL && g.Model == cfg.model && g.Dims == test.Dims {
				// 模型和维度没变：只更新 key 和每批段数，不用重算。
				if err := tx.Model(g).Updates(map[string]any{
					"provider": cfg.provider, "api_key_cipher": cipher, "batch_size": cfg.batchSize, "error": "",
				}).Error; err != nil {
					return err
				}
				g.Provider, g.APIKeyCipher, g.BatchSize, g.Error = cfg.provider, cipher, cfg.batchSize, ""
				result.Generation = *viewGeneration(g)
				if g.Status == GenBuilding {
					queue = g.ID // 可能是因为 key 不对卡住了，换了 key 再排一次
				}
				// 回到了使用中的设置：取消正在建设的其他代次。
				if g.Status == GenActive {
					if err := cancelBuilding(tx, s.now()); err != nil {
						return err
					}
				}
				return nil
			}
		}
		// 换了模型或维度：取消正在建设的代次，新建一个。
		if err := cancelBuilding(tx, s.now()); err != nil {
			return err
		}
		gen := Generation{
			Provider: cfg.provider, BaseURL: cfg.baseURL, Model: cfg.model, Dims: test.Dims,
			BatchSize: cfg.batchSize, APIKeyCipher: cipher, Status: GenBuilding, CreatedBy: by,
		}
		if err := tx.Create(&gen).Error; err != nil {
			return err
		}
		result.Generation, result.Rebuild, queue = *viewGeneration(&gen), true, gen.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	if queue != 0 {
		if err := s.enqueue(ctx, JobBuildGeneration, generationPayload{GenerationID: queue},
			jobs.Dedupe(fmt.Sprintf("gen:%d", queue)), jobs.MaxAttempts(5)); err != nil {
			return nil, err
		}
	}
	return &result, nil
}

// DisableEmbedding 停用向量模型，只用关键词检索。
func (s *Service) DisableEmbedding(ctx context.Context) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := s.now()
		if err := cancelBuilding(tx, now); err != nil {
			return err
		}
		if err := tx.Model(&Generation{}).Where("status = ?", GenActive).
			Updates(map[string]any{"status": GenRetired, "retired_at": now}).Error; err != nil {
			return err
		}
		// 没有向量模型时只用关键词是正常状态，不再标“向量未建好”。
		return tx.Model(&Document{}).Where("index_status = ?", IndexKeywords).
			Updates(map[string]any{"index_status": IndexOK, "index_error": ""}).Error
	})
}

// cancelBuilding 把正在建设的代次标成失败（被新的设置取代）。后台任务发现状态变了会自己停下。
func cancelBuilding(tx *gorm.DB, now time.Time) error {
	return tx.Model(&Generation{}).Where("status = ?", GenBuilding).
		Updates(map[string]any{"status": GenFailed, "error": "被新的设置取代", "retired_at": now}).Error
}

// RerankInput 是页面上填写的重排模型设置。
type RerankInput struct {
	URL    string `json:"url"`
	Model  string `json:"model"`
	APIKey string `json:"api_key"` // 留空表示沿用已保存的 key（地址相同时）
	Clear  bool   `json:"clear"`   // 为 true 表示不用重排模型
}

// TestRerank 用填写的设置重排两段示例文字，确认能用。
func (s *Service) TestRerank(ctx context.Context, in RerankInput) error {
	cfg, err := s.resolveRerank(ctx, in)
	if err != nil {
		return err
	}
	_, err = newRerankClient(cfg).Rerank(ctx, "磁盘满了怎么办",
		[]string{"清理 /var/log 下的旧日志，确认磁盘使用率下降。", "Pod 反复重启时先看 kubectl describe 的事件。"}, 2)
	return err
}

// SaveRerank 保存（或清除）重排模型。保存前先测试一次。
func (s *Service) SaveRerank(ctx context.Context, in RerankInput, by string) error {
	updates := map[string]any{"updated_by": by, "updated_at": s.now()}
	if in.Clear {
		updates["rerank"] = `{}`
		updates["rerank_key_cipher"] = ""
	} else {
		cfg, err := s.resolveRerank(ctx, in)
		if err != nil {
			return err
		}
		if err := s.TestRerank(ctx, in); err != nil {
			return err
		}
		cipher := ""
		if cfg.APIKey != "" {
			if cipher, err = s.sealer.Seal(cfg.APIKey); err != nil {
				return err
			}
		}
		updates["rerank"] = gorm.Expr("?::jsonb", mustJSON(RerankSettings{URL: cfg.URL, Model: cfg.Model}))
		updates["rerank_key_cipher"] = cipher
	}
	return s.db.WithContext(ctx).Model(&settingsRow{}).Where("id = 1").Updates(updates).Error
}

// SaveRetrieval 保存检索参数。
func (s *Service) SaveRetrieval(ctx context.Context, r RetrievalSettings, by string) (RetrievalSettings, error) {
	switch {
	case r.TopK < 1 || r.TopK > 10:
		return r, fmt.Errorf("%w：最终返回段数要在 1～10 之间", ErrInvalid)
	case r.Candidates < 5 || r.Candidates > 100:
		return r, fmt.Errorf("%w：每路候选数要在 5～100 之间", ErrInvalid)
	case r.ReviewDays < 7 || r.ReviewDays > 3650:
		return r, fmt.Errorf("%w：核实周期要在 7～3650 天之间", ErrInvalid)
	case r.PurgeDays < 1 || r.PurgeDays > 365:
		return r, fmt.Errorf("%w：回收站保留天数要在 1～365 之间", ErrInvalid)
	}
	err := s.db.WithContext(ctx).Model(&settingsRow{}).Where("id = 1").Updates(map[string]any{
		"retrieval": gorm.Expr("?::jsonb", mustJSON(r)), "updated_by": by, "updated_at": s.now(),
	}).Error
	return r, err
}

// ---- 内部函数 ----

// embeddingConfig 是检查过的向量模型设置（key 已解密）。
type embeddingConfig struct {
	provider  string
	baseURL   string
	model     string
	batchSize int
	sendDims  bool
	key       string
}

func (c embeddingConfig) client(dims int) *embedClient {
	cfg := EmbedConfig{BaseURL: c.baseURL, Model: c.model, APIKey: c.key, BatchSize: c.batchSize}
	if c.sendDims {
		cfg.Dims = dims
	}
	return newEmbedClient(cfg)
}

// resolveEmbedding 检查页面填写的设置；key 留空时沿用接口地址相同的已保存 key。
func (s *Service) resolveEmbedding(ctx context.Context, in EmbeddingInput) (embeddingConfig, error) {
	preset := providerPreset(in.Provider)
	cfg := embeddingConfig{
		provider:  preset.ID,
		baseURL:   strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"),
		model:     strings.TrimSpace(in.Model),
		batchSize: in.BatchSize,
		sendDims:  preset.SendDims,
		key:       strings.TrimSpace(in.APIKey),
	}
	if cfg.batchSize <= 0 {
		cfg.batchSize = preset.BatchSize
	}
	if cfg.batchSize > 100 {
		return cfg, fmt.Errorf("%w：每批段数不能超过 100", ErrInvalid)
	}
	if err := checkHTTPURL(cfg.baseURL, "接口地址"); err != nil {
		return cfg, err
	}
	if cfg.model == "" {
		return cfg, fmt.Errorf("%w：请填写模型名", ErrInvalid)
	}
	if in.Dims < 0 || in.Dims > 2000 {
		return cfg, fmt.Errorf("%w：维度要在 1～2000 之间（HNSW 索引最多 2000 维）", ErrInvalid)
	}
	if cfg.key == "" {
		var gens []Generation
		if err := s.db.WithContext(ctx).Where("status IN ? AND base_url = ? AND api_key_cipher <> ''",
			[]string{GenActive, GenBuilding}, cfg.baseURL).Order("id DESC").Find(&gens).Error; err != nil {
			return cfg, err
		}
		if len(gens) > 0 {
			key, err := s.sealer.Open(gens[0].APIKeyCipher)
			if err != nil {
				return cfg, errors.New("已保存的 key 无法解密（secret.key 可能换过），请重新填写 key")
			}
			cfg.key = key
		}
	}
	if preset.NeedKey && cfg.key == "" {
		return cfg, fmt.Errorf("%w：请填写 API Key", ErrInvalid)
	}
	return cfg, nil
}

// testEmbedding 算一段文字的向量，检查维度。
func testEmbedding(ctx context.Context, cfg embeddingConfig, wantDims int) (*EmbeddingTest, error) {
	start := time.Now()
	vectors, err := cfg.client(wantDims).Embed(ctx, []string{"连接测试：磁盘使用率超过 90% 时怎么处理"})
	if err != nil {
		return nil, err
	}
	got := len(vectors[0])
	if wantDims > 0 && got != wantDims {
		return nil, fmt.Errorf("这个模型返回的向量是 %d 维，和填写的 %d 维不一致（这家接口可能不支持自选维度，请把维度留空或改成 %d）", got, wantDims, got)
	}
	if got > 2000 {
		return nil, fmt.Errorf("这个模型的向量是 %d 维，超过了 HNSW 索引的上限 2000 维，请选能自选维度的模型并填 1024", got)
	}
	return &EmbeddingTest{Dims: got, LatencyMS: time.Since(start).Milliseconds()}, nil
}

// resolveRerank 检查重排设置；key 留空时沿用地址相同的已保存 key。
func (s *Service) resolveRerank(ctx context.Context, in RerankInput) (RerankConfig, error) {
	cfg := RerankConfig{URL: strings.TrimSpace(in.URL), Model: strings.TrimSpace(in.Model), APIKey: strings.TrimSpace(in.APIKey)}
	if err := checkHTTPURL(cfg.URL, "重排接口地址"); err != nil {
		return cfg, err
	}
	if cfg.Model == "" {
		return cfg, fmt.Errorf("%w：请填写重排模型名", ErrInvalid)
	}
	if cfg.APIKey == "" {
		row, err := s.settingsRow(ctx)
		if err != nil {
			return cfg, err
		}
		if row.Rerank.URL == cfg.URL && row.RerankKeyCipher != "" {
			key, err := s.sealer.Open(row.RerankKeyCipher)
			if err != nil {
				return cfg, errors.New("已保存的重排 key 无法解密，请重新填写 key")
			}
			cfg.APIKey = key
		}
	}
	return cfg, nil
}

// rerankConfig 返回已保存的重排设置；没配置时返回 nil。
func (s *Service) rerankConfig(ctx context.Context) (*RerankConfig, error) {
	row, err := s.settingsRow(ctx)
	if err != nil {
		return nil, err
	}
	if row.Rerank.URL == "" || row.Rerank.Model == "" {
		return nil, nil
	}
	cfg := &RerankConfig{URL: row.Rerank.URL, Model: row.Rerank.Model}
	if row.RerankKeyCipher != "" {
		if cfg.APIKey, err = s.sealer.Open(row.RerankKeyCipher); err != nil {
			return nil, errors.New("重排模型的 key 无法解密，请在“设定 › 知识库”里重新填写")
		}
	}
	return cfg, nil
}

// embeddingFor 返回某个代次的向量模型客户端（key 已解密）。
func (s *Service) embeddingFor(g *Generation) (*embedClient, error) {
	cfg := embeddingConfig{
		provider: g.Provider, baseURL: g.BaseURL, model: g.Model, batchSize: g.BatchSize,
		sendDims: providerPreset(g.Provider).SendDims,
	}
	if g.APIKeyCipher != "" {
		key, err := s.sealer.Open(g.APIKeyCipher)
		if err != nil {
			return nil, errors.New("向量模型的 key 无法解密，请在“设定 › 知识库”里重新填写")
		}
		cfg.key = key
	}
	return cfg.client(g.Dims), nil
}

// retrieval 返回检索参数（没填的用默认值）。
func (s *Service) retrieval(ctx context.Context) (RetrievalSettings, error) {
	row, err := s.settingsRow(ctx)
	if err != nil {
		return RetrievalSettings{}, err
	}
	return row.Retrieval.withDefaults(), nil
}

func (s *Service) settingsRow(ctx context.Context) (*settingsRow, error) {
	var row settingsRow
	if err := s.db.WithContext(ctx).First(&row, 1).Error; err != nil {
		return nil, fmt.Errorf("读取知识库设置失败: %w", err)
	}
	return &row, nil
}

// generationByStatus 返回某个状态下最新的代次，没有时返回 nil。
func (s *Service) generationByStatus(ctx context.Context, status string) (*Generation, error) {
	var g Generation
	err := s.db.WithContext(ctx).Where("status = ?", status).Order("id DESC").First(&g).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// hasActiveGeneration 返回是否有使用中的向量模型（查询出错时当作没有）。
func (s *Service) hasActiveGeneration(ctx context.Context) bool {
	g, err := s.generationByStatus(ctx, GenActive)
	return err == nil && g != nil
}

// checkHTTPURL 检查地址是 http(s) 开头的完整地址。
func checkHTTPURL(raw, label string) error {
	u, err := url.Parse(raw)
	if raw == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w：%s要填完整的 http(s) 地址", ErrInvalid, label)
	}
	return nil
}

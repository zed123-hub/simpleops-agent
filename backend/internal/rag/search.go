package rag

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 混合检索（见 docs/design/12 3.6 节）：
//
//	问题 ─┬─ 关键词检索：前 N 段 ─┐
//	      └─ 向量检索：  前 N 段 ─┴─ 融合（RRF）→ 前 20 段 ─ 重排（可选）→ 前 K 段
//
// 两路都先按 项目 / 库 / 服务 / 当前版本 / 未删除 / 已发布 过滤。库：当前环境的环境库 + 项目通用库（见 docs/design/19），
// 同样相关时环境库的排在前面，每个命中片段都带着它来自哪个库。
// 向量模型或重排模型出问题时退回能用的方式，并在结果里说明，不影响回答。

// Mode 是检索方式。
type Mode string

const (
	ModeAuto         Mode = ""              // 默认：混合；配置了重排模型时再重排
	ModeKeyword      Mode = "keyword"       // 只用关键词
	ModeVector       Mode = "vector"        // 只用向量
	ModeHybrid       Mode = "hybrid"        // 关键词 + 向量，融合排序
	ModeHybridRerank Mode = "hybrid_rerank" // 混合后再用重排模型排序
)

// 融合时每路排名的平滑常数（RRF 论文推荐 60），以及送去重排的段数。
const (
	rrfK      = 60
	rerankMax = 20
)

// Query 是一次检索。
type Query struct {
	ProjectID string
	// Environment 是提问所在的环境：查这个环境的环境库和项目通用库。为空时只查通用库（别的环境的库一律查不到）。
	Environment string
	Service     string // 为空表示不按服务过滤
	Text        string
	TopK        int // 0 表示用设置里的默认值
	Mode        Mode
}

// Hit 是一个命中的片段，带上引用需要的全部信息（文档、版本、行号）。
type Hit struct {
	ChunkID    uint   `json:"chunk_id"`
	DocumentID uint   `json:"document_id"`
	VersionID  uint   `json:"version_id"`
	VersionNo  int    `json:"version_no"`
	Seq        int    `json:"seq"`
	Title      string `json:"title"`
	Heading    string `json:"heading"`
	Content    string `json:"content"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Locator    string `json:"locator,omitempty"`  // 原件里的位置（页、幻灯片、工作表区域），见 docparse.Locator
	Format     string `json:"format,omitempty"`   // markdown / code
	Language   string `json:"language,omitempty"` // 代码的语言
	FileKind   string `json:"file_kind,omitempty"`
	FileName   string `json:"file_name,omitempty"` // 原件的文件名（带扩展名），在页面上新建的文档为空
	// Path 是文档在知识库里的路径，以知识库为根：/运维手册/数据库/主库切换.docx（目录 + 带扩展名的名字）。
	Path string `json:"path"`
	// Environment 是片段所在的库：环境 ID 是那个环境的环境库，空是项目通用库（来源卡片上显示“dev 环境库”“通用库”）。
	Environment    string     `json:"environment"`
	Score          float64    `json:"score"`               // 融合分数或重排相关度，只在同一次检索里可比
	MatchedBy      []string   `json:"matched_by" gorm:"-"` // keyword / vector / rerank
	Owner          string     `json:"owner"`
	LastVerifiedAt *time.Time `json:"last_verified_at"`
	Outdated       bool       `json:"outdated"` // 超过核实周期没有核实（“可能过期”）
}

// Result 是检索结果。
type Result struct {
	Hits  []Hit    `json:"hits"`
	Mode  Mode     `json:"mode"`  // 实际用的方式（出问题时可能退回关键词）
	Notes []string `json:"notes"` // 给人看的说明，例如“没有配置向量模型，只用了关键词检索”
}

// Searcher 是检索接口。Agent 只依赖它，以后知识库拆成独立服务时换一个走 HTTP 的实现即可。
type Searcher interface {
	Search(ctx context.Context, q Query) (*Result, error)
}

var _ Searcher = (*Service)(nil)

// Search 按问题检索知识库。
func (s *Service) Search(ctx context.Context, q Query) (*Result, error) {
	return s.search(ctx, q, nil)
}

// queryVectors 缓存问题的向量（检索评估时同一个问题要按几种方式查，不必重复算）。
type queryVectors map[string][]float32

func (s *Service) search(ctx context.Context, q Query, cache queryVectors) (*Result, error) {
	settings, err := s.retrieval(ctx)
	if err != nil {
		return nil, err
	}
	topK := q.TopK
	if topK <= 0 {
		topK = settings.TopK
	}
	topK = min(topK, rerankMax)
	result := &Result{Hits: []Hit{}, Notes: []string{}, Mode: q.Mode}
	text := strings.TrimSpace(q.Text)
	if text == "" || q.ProjectID == "" {
		return result, nil
	}

	var lists []rankedList
	wantKeyword := q.Mode != ModeVector
	wantVector := q.Mode != ModeKeyword

	if wantKeyword {
		ids, err := s.keywordSearch(ctx, q, text, settings.Candidates)
		if err != nil {
			return nil, err
		}
		lists = append(lists, rankedList{name: "keyword", ids: ids})
	}
	if wantVector {
		ids, note, err := s.vectorSearch(ctx, q, text, settings.Candidates, cache)
		if err != nil {
			return nil, err
		}
		if note != "" {
			result.Notes = append(result.Notes, note)
			if q.Mode == ModeVector {
				return result, nil // 明确要求只用向量却用不了：返回空结果和原因
			}
			result.Mode = ModeKeyword
		} else {
			lists = append(lists, rankedList{name: "vector", ids: ids})
		}
	}

	fused := fuseRRF(lists)
	if len(fused) > rerankMax {
		fused = fused[:rerankMax]
	}
	hits, err := s.loadHits(ctx, fused, settings.ReviewDays)
	if err != nil {
		return nil, err
	}

	// 重排：默认方式下配置了就用；明确要求“混合 + 重排”时没配置要说明。
	if (q.Mode == ModeAuto || q.Mode == ModeHybridRerank) && len(hits) > 1 {
		reranked, note := s.rerank(ctx, text, hits, topK)
		switch {
		case reranked != nil:
			hits = reranked
			if result.Mode == ModeAuto {
				result.Mode = ModeHybridRerank // 页面上“实际方式”要如实显示用了重排
			}
		case note != "":
			result.Notes = append(result.Notes, note)
		case q.Mode == ModeHybridRerank:
			result.Notes = append(result.Notes, "没有配置重排模型，用的是融合排序的结果")
		}
	}
	preferEnvironmentLibrary(hits)
	if len(hits) > topK {
		hits = hits[:topK]
	}
	result.Hits = hits
	if result.Mode == ModeAuto {
		result.Mode = ModeHybrid
	}
	return result, nil
}

// rankedList 是一路检索按相关度排好的片段 ID。
type rankedList struct {
	name string
	ids  []uint
}

// fusedChunk 是融合后的一个片段。
type fusedChunk struct {
	id        uint
	score     float64
	matchedBy []string
}

// fuseRRF 倒数排名融合：每路里排第 r 名得 1/(60+r) 分，加起来排序。两路都靠前的排最前，
// 不需要调两种分数的权重。
func fuseRRF(lists []rankedList) []fusedChunk {
	byID := map[uint]*fusedChunk{}
	var order []uint
	for _, list := range lists {
		for rank, id := range list.ids {
			f, ok := byID[id]
			if !ok {
				f = &fusedChunk{id: id}
				byID[id] = f
				order = append(order, id)
			}
			f.score += 1.0 / float64(rrfK+rank+1)
			f.matchedBy = append(f.matchedBy, list.name)
		}
	}
	out := make([]fusedChunk, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].score > out[j].score })
	return out
}

// preferEnvironmentLibrary 把分数相同的命中里环境库的排到通用库前面（只调换分数完全相同的，不改变相关度的顺序）。
func preferEnvironmentLibrary(hits []Hit) {
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Environment != "" && hits[j].Environment == ""
	})
}

// scopeFilter 生成过滤条件：项目、库、服务、未删除、已发布（d 是 kb_documents 的别名）。
// 库：当前环境的环境库和项目通用库；没有环境时只有通用库。适用服务为空数组表示“全部适用”。
func scopeFilter(q Query) (string, []any) {
	where := "d.project_id = ? AND d.environment IN (?, '') AND d.deleted_at IS NULL AND d.status = 'published'"
	args := []any{q.ProjectID, q.Environment}
	if q.Service != "" {
		where += " AND (d.services = '[]'::jsonb OR d.services @> jsonb_build_array(?::text))"
		args = append(args, q.Service)
	}
	return where, args
}

// keywordSearch 用 tsvector + GIN 索引按关键词检索，ts_rank_cd 打分（标题里的词权重最高）。
func (s *Service) keywordSearch(ctx context.Context, q Query, text string, limit int) ([]uint, error) {
	tsquery := buildTSQuery(text)
	if tsquery == "" {
		return nil, nil
	}
	where, args := scopeFilter(q)
	var ids []uint
	err := s.db.WithContext(ctx).Raw(`
		SELECT c.id FROM kb_chunks c
		JOIN kb_documents d ON d.current_version_id = c.version_id
		CROSS JOIN CAST(? AS tsquery) AS query
		WHERE c.search_tokens @@ query AND `+where+`
		ORDER BY ts_rank_cd(c.search_tokens, query) DESC, d.environment = '', c.id
		LIMIT ?`, append(append([]any{tsquery}, args...), limit)...).Scan(&ids).Error
	if err != nil {
		return nil, fmt.Errorf("关键词检索失败: %w", err)
	}
	return ids, nil
}

// vectorSearch 用使用中的向量模型算问题的向量，按余弦距离找最近的片段。
// 返回的 note 不为空表示这一路用不了（没配置或调用失败），调用方退回关键词检索。
func (s *Service) vectorSearch(ctx context.Context, q Query, text string, limit int, cache queryVectors) ([]uint, string, error) {
	g, err := s.generationByStatus(ctx, GenActive)
	if err != nil {
		return nil, "", err
	}
	if g == nil {
		return nil, "没有配置向量模型，只用了关键词检索", nil
	}
	vec, ok := cache[text]
	if !ok {
		client, err := s.embeddingFor(g)
		if err == nil {
			var vectors [][]float32
			if vectors, err = client.Embed(ctx, []string{text}); err == nil {
				vec = vectors[0]
			}
		}
		if err != nil {
			s.log.Warn("知识库向量检索失败，退回关键词检索", "error", err)
			return nil, "向量检索失败（" + truncateRunes(err.Error(), 120) + "），只用了关键词检索", nil
		}
		if cache != nil {
			cache[text] = vec
		}
	}
	if len(vec) != g.Dims {
		return nil, fmt.Sprintf("向量模型返回了 %d 维，设置的是 %d 维，只用了关键词检索", len(vec), g.Dims), nil
	}

	where, args := scopeFilter(q)
	// 代次 ID 和维度是程序生成的整数，直接写进 SQL，查询才能用上这个代次的部分索引。
	expr := fmt.Sprintf("(e.embedding::vector(%d)) <=> CAST(? AS vector(%d))", g.Dims, g.Dims)
	var ids []uint
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var sql string
		var params []any
		if s.features.IterativeScan {
			// pgvector ≥ 0.8.0：带过滤条件时让索引扫描一直扫到取够数量（宽松顺序，外层再按距离排一次）。
			if err := tx.Exec("SET LOCAL hnsw.iterative_scan = relaxed_order").Error; err != nil {
				return err
			}
			sql = fmt.Sprintf(`
				WITH r AS MATERIALIZED (
					SELECT c.id, %s AS distance
					FROM kb_embeddings e
					JOIN kb_chunks c ON c.content_hash = e.content_hash
					JOIN kb_documents d ON d.current_version_id = c.version_id
					WHERE e.generation_id = %d AND %s
					ORDER BY distance LIMIT ?
				)
				SELECT id FROM r ORDER BY distance, id`, expr, g.ID, where)
			params = append(append([]any{vectorLiteral(vec)}, args...), limit)
		} else {
			// pgvector < 0.8.0 没有迭代扫描：先在这个代次里多取一些最近的，再过滤。
			overfetch := min(max(limit*10, 200), 1000)
			if err := tx.Exec(fmt.Sprintf("SET LOCAL hnsw.ef_search = %d", overfetch)).Error; err != nil {
				return err
			}
			sql = fmt.Sprintf(`
				WITH nn AS MATERIALIZED (
					SELECT e.content_hash, %s AS distance
					FROM kb_embeddings e
					WHERE e.generation_id = %d
					ORDER BY %s LIMIT ?
				)
				SELECT c.id FROM nn
				JOIN kb_chunks c ON c.content_hash = nn.content_hash
				JOIN kb_documents d ON d.current_version_id = c.version_id
				WHERE %s
				ORDER BY nn.distance, c.id LIMIT ?`, expr, g.ID, expr, where)
			lit := vectorLiteral(vec)
			params = append(append([]any{lit, lit, overfetch}, args...), limit)
		}
		return tx.Raw(sql, params...).Scan(&ids).Error
	})
	if err != nil {
		return nil, "", fmt.Errorf("向量检索失败: %w", err)
	}
	return ids, "", nil
}

// loadHits 读出片段的内容和所属文档，按融合顺序返回。
func (s *Service) loadHits(ctx context.Context, fused []fusedChunk, defaultReviewDays int) ([]Hit, error) {
	if len(fused) == 0 {
		return []Hit{}, nil
	}
	ids := make([]uint, len(fused))
	for i, f := range fused {
		ids[i] = f.id
	}
	var rows []struct {
		Hit
		ProjectID  string
		FolderID   *uint
		ReviewDays int
		Status     string
		CreatedAt  time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`
		SELECT c.id AS chunk_id, c.document_id, c.version_id, v.version_no, c.seq, c.heading, c.content,
		       c.start_line, c.end_line, c.locator, v.format, v.language, v.file_kind,
		       v.source_name AS file_name, d.project_id, d.environment, d.folder_id,
		       d.title, d.owner, d.last_verified_at, d.review_days, d.status, d.created_at
		FROM kb_chunks c
		JOIN kb_versions v ON v.id = c.version_id
		JOIN kb_documents d ON d.id = c.document_id
		WHERE c.id IN ?`, ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	byID := map[uint]int{}
	folders := map[string]map[uint][]string{} // 项目 → 目录 ID → 目录路径
	for i, r := range rows {
		byID[r.ChunkID] = i
		if _, ok := folders[r.ProjectID]; !ok {
			paths, err := s.folderPaths(ctx, r.ProjectID)
			if err != nil {
				return nil, err
			}
			folders[r.ProjectID] = paths
		}
	}
	now := s.now()
	hits := make([]Hit, 0, len(fused))
	for _, f := range fused {
		i, ok := byID[f.id]
		if !ok {
			continue // 刚好被删掉了
		}
		r := rows[i]
		h := r.Hit
		h.FileName = FileName(h.FileName) // source_name 可能带着上传时文件夹/压缩包里的目录，只留文件名
		h.Path = KBPath(folders[r.ProjectID][ptrValue(r.FolderID)], DisplayName(h.Title, h.FileName))
		h.Score = f.score
		h.MatchedBy = f.matchedBy
		due := reviewDue(Document{CreatedAt: r.CreatedAt, LastVerifiedAt: r.LastVerifiedAt, ReviewDays: r.ReviewDays}, defaultReviewDays)
		h.Outdated = now.After(due)
		hits = append(hits, h)
	}
	return hits, nil
}

// rerank 用重排模型给候选片段重新排序。没配置时返回 (nil, "")；失败时返回 (nil, 说明)。
func (s *Service) rerank(ctx context.Context, question string, hits []Hit, topK int) ([]Hit, string) {
	cfg, err := s.rerankConfig(ctx)
	if err != nil {
		return nil, err.Error() + "，用的是融合排序的结果"
	}
	if cfg == nil {
		return nil, ""
	}
	docs := make([]string, len(hits))
	for i, h := range hits {
		docs[i] = h.Title + "\n" + embedText(h.Heading, h.Content)
	}
	results, err := newRerankClient(*cfg).Rerank(ctx, question, docs, topK)
	if err != nil {
		s.log.Warn("重排失败，用融合排序的结果", "error", err)
		return nil, "重排失败（" + truncateRunes(err.Error(), 120) + "），用的是融合排序的结果"
	}
	out := make([]Hit, 0, len(results))
	for _, r := range results {
		h := hits[r.Index]
		h.Score = r.Score
		h.MatchedBy = append(append([]string{}, h.MatchedBy...), "rerank")
		out = append(out, h)
	}
	return out, ""
}

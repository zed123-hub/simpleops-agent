// Package knowledge 是 Agent 这一侧的“知识源层”：Agent 不自带知识库，只通过 MCP 查知识库。
//
//	模型只看到一个工具 search_knowledge
//	        │
//	       Hub ──┬── 自家知识库（SimpleOps Knowledge，另一个程序，见 platform.go）：MCP search（扩展信息在 metadata）
//	             └── 资源管理里登记、勾了“这是知识库”的 MCP 接入（RAGFlow、WeKnora、Onyx……，见 mcpsource.go）
//	                 每个环境自己登记，只查当前环境的
//
// 几个来源同时查（各有超时），结果按排名融合（RRF）。一个来源出错不影响别的来源，出错的写进说明。
// 围绕知识库的功能（来源预览、精确引用、版本、可能过期、复盘草稿、开发资料发布）只有自家知识库有；
// 外部知识库只提供检索，来源卡片上显示它给的标题、原文地址。
package knowledge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/connector/mcpclient"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbmcp"
)

// Mode 是检索方式。
type Mode string

const (
	ModeAuto    Mode = ""        // 默认（自家库是混合检索，可能再重排）
	ModeKeyword Mode = "keyword" // 只用关键词：不调用向量模型，很快（提问前的粗查用）
)

// Query 是一次检索。
type Query struct {
	ProjectID   string
	Environment string
	Service     string // 为空表示不按服务过滤（只有自家库支持）
	Text        string
	TopK        int // 0 表示用默认值
	Mode        Mode
	// OnlyOwn 为 true 时只查自家知识库（提问前的粗查：不能为了它去调外部服务）。
	OnlyOwn bool
}

// Hit 是一个命中的片段。
type Hit struct {
	SourceID   string // 来源：OwnSourceID，或 "mcp:<MCP 接入 ID>"
	SourceName string // 给人看的来源名：“SimpleOps 知识库”或 MCP 接入的名字
	ID         string // 来源里的文档编号
	Title      string
	URL        string // 原文地址（外部库给的；自家库是知识库平台网页上的地址）
	Content    string
	Score      float64
	UpdatedAt  *time.Time
	// Own 是自家知识库的扩展信息（版本、行号、原件位置、库、可能过期……）；外部库为空。
	Own *kbmcp.HitMeta
}

// Result 是检索结果。
type Result struct {
	Hits  []Hit
	Notes []string // 给人看的说明，例如“外部知识库 xx 检索失败”
}

// Searcher 是检索接口（search_knowledge 工具和提问前的粗查用它）。
type Searcher interface {
	Search(ctx context.Context, q Query) (*Result, error)
	// Available 说明当前环境有没有可查的知识库（没有时不给模型这个工具）。
	Available(ctx context.Context, scope inventory.Scope) bool
}

// ErrNoSource 表示当前环境没有接任何知识库。
var ErrNoSource = errors.New("没有接知识库：在“设定 › 知识库”里接自家知识库，或在资源管理里把知识库的 MCP 接入勾成“这是知识库”")

// OwnSourceID 是自家知识库的来源 ID。
const OwnSourceID = "simpleops"

// 每个来源的检索超时，以及多个来源合并时默认留几段。
const (
	sourceTimeout = 20 * time.Second
	defaultTopK   = 6
	rrfK          = 60
)

// source 是一个能检索的知识库。
type source interface {
	id() string
	name() string
	search(ctx context.Context, q Query) ([]Hit, []string, error)
}

// Hub 汇总当前环境能查的所有知识库。
type Hub struct {
	Platform  *Platform // 自家知识库（为 nil 或没配置时不查）
	Inventory *inventory.Inventory
	MCP       *mcpclient.Manager // 外部知识库的 MCP 连接（和其他 MCP 工具共用）
	Log       *slog.Logger
}

var _ Searcher = (*Hub)(nil)

// sources 列出当前环境要查的知识库。
func (h *Hub) sources(ctx context.Context, scope inventory.Scope, onlyOwn bool) []source {
	var list []source
	if h.Platform != nil && h.Platform.Configured(ctx) {
		list = append(list, &ownSource{p: h.Platform})
	}
	if onlyOwn || h.Inventory == nil || h.MCP == nil {
		return list
	}
	servers, err := h.Inventory.MCPServers(scope)
	if err != nil {
		return list
	}
	for _, s := range servers {
		if s.Knowledge != nil && s.Knowledge.SearchTool != "" {
			list = append(list, &mcpSource{mgr: h.MCP, scope: scope, server: s})
		}
	}
	return list
}

// Available 说明当前环境有没有可查的知识库。
func (h *Hub) Available(ctx context.Context, scope inventory.Scope) bool {
	return len(h.sources(ctx, scope, false)) > 0
}

// Search 同时查当前环境的所有知识库，按排名融合。
func (h *Hub) Search(ctx context.Context, q Query) (*Result, error) {
	scope := inventory.Scope{ProjectID: q.ProjectID, Environment: q.Environment}
	sources := h.sources(ctx, scope, q.OnlyOwn)
	if len(sources) == 0 {
		return nil, ErrNoSource
	}
	type answer struct {
		hits  []Hit
		notes []string
		err   error
	}
	answers := make([]answer, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, cancel := context.WithTimeout(ctx, sourceTimeout)
			defer cancel()
			hits, notes, err := src.search(sctx, q)
			answers[i] = answer{hits: hits, notes: notes, err: err}
		}()
	}
	wg.Wait()

	res := &Result{}
	var lists [][]Hit
	failed := 0
	for i, a := range answers {
		res.Notes = append(res.Notes, a.notes...)
		if a.err != nil {
			failed++
			res.Notes = append(res.Notes, fmt.Sprintf("%s 检索失败：%v", sources[i].name(), a.err))
			if h.Log != nil {
				h.Log.Warn("知识库检索失败", "source", sources[i].id(), "error", a.err)
			}
			continue
		}
		lists = append(lists, a.hits)
	}
	if failed == len(sources) {
		return nil, fmt.Errorf("%s", strings.Join(res.Notes, "；"))
	}
	if len(lists) == 1 {
		res.Hits = lists[0]
		return res, nil
	}
	limit := q.TopK
	if limit <= 0 {
		limit = defaultTopK
	}
	res.Hits = fuse(lists, limit)
	return res, nil
}

// fuse 用 RRF 合并几个来源各自排好序的结果：每段的分数 = Σ 1/(rrfK + 名次)。同分时自家库在前（列表顺序）。
func fuse(lists [][]Hit, limit int) []Hit {
	type scored struct {
		hit   Hit
		score float64
		order int
	}
	var all []scored
	for li, list := range lists {
		for rank, hit := range list {
			all = append(all, scored{hit: hit, score: 1 / float64(rrfK+rank+1), order: li*1000 + rank})
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].order < all[j].order
	})
	out := make([]Hit, 0, min(limit, len(all)))
	for _, s := range all {
		if len(out) == limit {
			break
		}
		s.hit.Score = s.score
		out = append(out, s.hit)
	}
	return out
}

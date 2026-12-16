// Package knowledgetest 给测试用：把一个本地的 rag.Service 当成“自家知识库”接给 Agent，
// 不用真的起知识库平台和 MCP。结果的形状和经 MCP 拿到的一样（Own 里是 kbmcp.HitMeta）。
package knowledgetest

import (
	"context"
	"strconv"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbmcp"
	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// Searcher 用本地 rag.Service 检索。
type Searcher struct {
	KB *rag.Service
}

var _ knowledge.Searcher = Searcher{}

// Available 总是可用。
func (s Searcher) Available(context.Context, inventory.Scope) bool { return true }

// Search 直接调 rag.Service.Search，转成 knowledge.Hit。
func (s Searcher) Search(ctx context.Context, q knowledge.Query) (*knowledge.Result, error) {
	res, err := s.KB.Search(ctx, rag.Query{
		ProjectID: q.ProjectID, Environment: q.Environment, Service: q.Service, Text: q.Text, TopK: q.TopK, Mode: rag.Mode(q.Mode),
	})
	if err != nil {
		return nil, err
	}
	out := &knowledge.Result{Notes: res.Notes}
	for _, h := range res.Hits {
		meta := kbmcp.HitMeta{Hit: h, Project: q.ProjectID, Library: rag.LibraryLabel(h.Environment)}
		out.Hits = append(out.Hits, knowledge.Hit{
			SourceID: knowledge.OwnSourceID, SourceName: knowledge.OwnSourceName, ID: strconv.FormatUint(uint64(h.DocumentID), 10),
			Title: rag.DisplayName(h.Title, h.FileName), Content: h.Content, Score: h.Score, UpdatedAt: h.LastVerifiedAt, Own: &meta,
		})
	}
	return out, nil
}

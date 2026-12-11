package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/zed123-hub/simpleops-agent/internal/docparse"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// searchKnowledgeInput 是 search_knowledge 的参数。
type searchKnowledgeInput struct {
	Query   string `json:"query" jsonschema_description:"检索词或问题，例如：磁盘满了怎么处理、crond.service、OOMKilled"`
	Service string `json:"service,omitempty" jsonschema_description:"可选。只看适用于某个服务的文档，例如 order、nginx；不确定时不要填"`
	TopK    int    `json:"top_k,omitempty" jsonschema_description:"最多返回几段，默认按知识库设置（一般 5 段），最大 8"`
}

// knowledgeHit 是返回给模型的一个命中片段。
type knowledgeHit struct {
	EvidenceID string `json:"evidence_id"`
	Document   string `json:"document"` // 标题带扩展名，例如 值班手册.docx
	// Path 是文档在知识库里的路径，以知识库为根，例如 /运维手册/数据库/主库切换.docx。
	Path string `json:"path"`
	// Library 是文档所在的库：“dev 环境库”（只对当前环境有效）或“通用库”（项目的所有环境通用）。
	Library string `json:"library"`
	Version string `json:"version"`
	Heading string `json:"heading,omitempty"`
	// Position 是引用位置：Office/PDF 是原件里的页、幻灯片或工作表区域，文字和代码是行号。
	Position string `json:"position"`
	Language string `json:"language,omitempty"` // 代码文件的语言
	Content  string `json:"content"`
	// Warning 不为空表示这篇文档超过核实周期没有核实，可能过期，引用时要说明。
	Warning string `json:"warning,omitempty"`
}

// outdatedWarning 是“可能过期”的提示，模型引用时要转告用户（见提示词规则 14）。
const outdatedWarning = "这篇文档已超过核实周期没有核实，内容可能过期"

// newSearchKnowledgeTool 创建“检索知识库”工具。
func newSearchKnowledgeTool(rc *runContext) (tool.BaseTool, error) {
	return utils.InferTool(NameSearchKnowledge,
		"在本项目的知识库（运维手册、架构说明、已审核的故障复盘等）里检索相关段落。"+
			"问到处理步骤、项目约定、架构、历史经验时使用。每个命中段落都有自己的证据编号。"+
			"只查当前环境的环境库和项目通用库（library 字段说明来自哪个库），别的环境的资料查不到；"+
			"环境库和通用库说法不一致时以环境库为准。",
		func(ctx context.Context, in searchKnowledgeInput) (Output, error) {
			return rc.searchKnowledge(ctx, in), nil
		})
}

// searchKnowledge 通过 rag.Searcher 检索（关键词 + 向量混合，可能再重排），每个命中片段记一条证据。
func (rc *runContext) searchKnowledge(ctx context.Context, in searchKnowledgeInput) Output {
	target := rc.scope.ResourceRef("knowledge")
	query := in.Query
	if in.Service != "" {
		query += "（服务：" + in.Service + "）"
	}
	if rc.deps.Knowledge == nil {
		return rc.record(evidence.Evidence{
			Kind: evidence.KindKnowledge, Title: "知识库检索", Target: target, Query: query,
			Status: evidence.StatusError, Error: "知识库未启用", Summary: "知识库未启用",
		}, nil)
	}
	topK := min(in.TopK, 8)

	res, err := rc.deps.Knowledge.Search(ctx, rag.Query{
		ProjectID:   rc.scope.ProjectID,
		Environment: rc.scope.Environment,
		Service:     strings.TrimSpace(in.Service),
		Text:        in.Query,
		TopK:        topK,
	})
	if err != nil {
		return rc.record(evidence.Evidence{
			Kind: evidence.KindKnowledge, Title: "知识库检索", Target: target, Query: query,
			Status: evidence.StatusError, Error: err.Error(), Summary: "知识库检索失败",
		}, nil)
	}
	if len(res.Hits) == 0 {
		return rc.record(evidence.Evidence{
			Kind: evidence.KindKnowledge, Title: "知识库检索", Target: target, Query: query,
			Status: evidence.StatusEmpty, Summary: "知识库里没有找到相关内容（可能尚未导入相关文档）",
		}, map[string]any{"hits": []knowledgeHit{}, "notes": res.Notes})
	}

	hits := rc.recordHits(res.Hits, query, target)
	output := Output{Status: string(evidence.StatusOK), Summary: fmt.Sprintf("找到 %d 段相关内容", len(res.Hits))}
	for _, h := range hits {
		output.EvidenceIDs = append(output.EvidenceIDs, h.EvidenceID)
	}
	output.Data = map[string]any{"hits": hits, "notes": res.Notes}
	return output
}

// maxHitRunes 是每个命中片段给模型看的最多字数。比分段的上限（表格一块约 1000 字加表头）宽一些，
// 不然表格块最后几行会被截掉，模型看不到、也就答不出来。
const maxHitRunes = 2500

// recordHits 给每个命中片段记一条证据，返回给模型看的命中列表。
func (rc *runContext) recordHits(found []rag.Hit, query, target string) []knowledgeHit {
	hits := make([]knowledgeHit, 0, len(found))
	for _, h := range found {
		position := hitPosition(h)
		name := rag.DisplayName(h.Title, h.FileName)
		displayTitle := "知识库：" + name
		if heading := headingBelowTitle(h.Title, h.Heading); heading != "" {
			displayTitle += " › " + heading
		}
		summary := fmt.Sprintf("第 %d 版，%s：%s", h.VersionNo, position, truncate(h.Content, 120))
		if h.Outdated {
			summary = "⚠ 可能过期。" + summary
		}
		saved := rc.recorder.Add(evidence.Evidence{
			Kind:      evidence.KindKnowledge,
			Title:     displayTitle,
			Target:    target,
			Query:     query,
			Status:    evidence.StatusOK,
			Summary:   summary,
			Detail:    truncate(h.Content, maxDetailForHuman),
			Link:      fmt.Sprintf("/knowledge/%d?v=%d#chunk-%d", h.DocumentID, h.VersionNo, h.Seq),
			LinkLabel: "打开原文",
			Knowledge: &evidence.KnowledgeRef{
				DocumentID: h.DocumentID, VersionNo: h.VersionNo, ChunkSeq: h.Seq,
				StartLine: h.StartLine, EndLine: h.EndLine, Locator: h.Locator, Outdated: h.Outdated,
				FileName: h.FileName, Path: h.Path, Library: rag.LibraryLabel(h.Environment),
			},
		})
		hit := knowledgeHit{
			EvidenceID: saved.ID, Document: name, Path: h.Path, Library: rag.LibraryLabel(h.Environment),
			Version: fmt.Sprintf("第 %d 版", h.VersionNo),
			Heading: h.Heading, Position: position, Language: h.Language, Content: truncate(h.Content, maxHitRunes),
		}
		if h.Outdated {
			hit.Warning = outdatedWarning
		}
		hits = append(hits, hit)
	}
	return hits
}

// hitPosition 是给人和模型看的引用位置：
//   - Office/PDF 有原件位置时用它（“第 3 页”“第 7 张幻灯片”“容量表!A2:E51”）；
//   - Word 没有页码概念（分页取决于排版），行号指的是解析出的文字版，写明“文字版”；
//   - 文字和代码就是原文的行号。
func hitPosition(h rag.Hit) string {
	if loc, err := docparse.ParseLocator(h.Locator); err == nil && !loc.IsZero() {
		return loc.Label()
	}
	if docparse.IsBinaryKind(h.FileKind) {
		return fmt.Sprintf("文字版第 %d-%d 行", h.StartLine, h.EndLine)
	}
	return fmt.Sprintf("第 %d-%d 行", h.StartLine, h.EndLine)
}

// headingBelowTitle 去掉标题路径里和文档标题重复的一级标题（文档一般以“# 文档标题”开头），
// 来源里显示“主机磁盘满处理 › 找大文件”，而不是“主机磁盘满处理 › 主机磁盘满处理 > 找大文件”。
func headingBelowTitle(title, heading string) string {
	if heading == title {
		return ""
	}
	return strings.TrimPrefix(heading, title+" > ")
}

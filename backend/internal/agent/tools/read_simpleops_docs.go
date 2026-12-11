package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
)

// NameReadSimpleOpsDocs 是“查 SimpleOps 官方文档”工具的名字。
const NameReadSimpleOpsDocs = "read_simpleops_docs"

// 官方文档只说明产品怎么用。这句话跟着每次结果交给模型（提示词规则 18 也写了），避免把手册里的示例当成本环境的事实。
const productDocNotice = "这是 SimpleOps 产品的官方使用说明，不是当前环境的资料：里面的主机、IP、端口、配置都是示例，" +
	"不能拿来回答本环境的状态；本环境的事实要用 search_knowledge 和实时工具查。"

// maxDocRunes 是一页交给模型的最多字数，超过时截断并列出小节，让模型按小节再取。
const maxDocRunes = 12000

// readDocsInput 是 read_simpleops_docs 的参数。
type readDocsInput struct {
	Page    string `json:"page,omitempty" jsonschema_description:"目录里的页名，例如 resources-mcp。不填返回目录，先不填看目录再选页"`
	Section string `json:"section,omitempty" jsonschema_description:"可选。只取这一页里标题包含这几个字的小节，页面太长时用"`
}

// productDocResult 是返回给模型的结果。
type productDocResult struct {
	EvidenceID string `json:"evidence_id,omitempty"`
	Notice     string `json:"notice"`
	Page       string `json:"page"`
	Title      string `json:"title"`
	Version    string `json:"version"`
	Source     string `json:"source"`
	URL        string `json:"url,omitempty"`
	// Pages 只在返回目录时有：可以取的页名和标题。
	Pages    []productdocs.Entry `json:"pages,omitempty"`
	Headings []string            `json:"headings,omitempty"`
	Content  string              `json:"content"`
}

// newReadSimpleOpsDocsTool 创建“查 SimpleOps 官方文档”工具。只在配置了来源时提供（见 Build）。
func newReadSimpleOpsDocsTool(rc *runContext) (tool.BaseTool, error) {
	return utils.InferTool(NameReadSimpleOpsDocs,
		"查 SimpleOps（你所在的这个运维助手产品）的官方使用手册：某个功能在哪、怎么配置、"+
			"为什么这样设计、页面上的提示或报错是什么意思。只在用户问 SimpleOps 本身怎么用时使用；"+
			"问本环境的事实、处理办法用 search_knowledge 和实时工具。先不带 page 调用看目录，再按目录里的页名取正文。",
		func(ctx context.Context, in readDocsInput) (Output, error) {
			return rc.readSimpleOpsDocs(ctx, in), nil
		})
}

// readSimpleOpsDocs 取目录或一页，记一条 product_doc 证据。
func (rc *runContext) readSimpleOpsDocs(ctx context.Context, in readDocsInput) Output {
	docs := rc.deps.ProductDocs
	name := strings.TrimSpace(in.Page)
	if name == "" {
		name = productdocs.IndexPage
	}
	query := name
	if in.Section != "" {
		query += " › " + strings.TrimSpace(in.Section)
	}
	base := evidence.Evidence{Kind: evidence.KindProductDoc, Title: "SimpleOps 官方文档", Target: "simpleops/docs", Query: query}

	if docs == nil {
		base.Status, base.Summary, base.Error = evidence.StatusError, "官方文档未启用", "官方文档未启用"
		return rc.record(base, nil)
	}
	page, index, err := docs.Page(ctx, name)
	if err != nil {
		base.Status, base.Error = evidence.StatusError, err.Error()
		data := map[string]any{"notice": productDocNotice}
		if errors.Is(err, productdocs.ErrUnknownPage) {
			base.Summary = fmt.Sprintf("官方文档目录里没有“%s”这一页", name)
			if index != nil {
				data["pages"] = index.Entries // 让模型从目录里重新选
			}
		} else {
			base.Summary = "查不到 SimpleOps 官方文档"
			if link := docs.WebIndexURL(); link != "" {
				data["url"] = link // 让模型告诉用户可以自己去看
			}
		}
		return rc.record(base, data)
	}

	content, section := page.Content, ""
	if in.Section != "" {
		if part, ok := productdocs.Section(page.Content, in.Section); ok {
			content, section = part, strings.TrimSpace(in.Section)
		}
	}
	sourceLabel := docs.SourceLabel(page)
	title := "SimpleOps 官方文档：" + page.Title
	if page.Name == productdocs.IndexPage {
		title = "SimpleOps 官方文档：目录"
	}
	if section != "" {
		title += " › " + section
	}
	linkLabel := "打开原文"
	if sourceLabel == "GitHub" {
		linkLabel = "在 GitHub 打开"
	}
	base.Title = title
	base.Status = evidence.StatusOK
	base.Summary = fmt.Sprintf("%s · %s", page.Version, sourceLabel)
	base.Detail = truncate(content, maxDetailForHuman)
	base.Link, base.LinkLabel = page.URL, linkLabel
	base.ProductDoc = &evidence.ProductDocRef{
		Page: page.Name, Section: section, Version: page.Version, Source: page.Source, SourceLabel: sourceLabel,
	}
	saved := rc.recorder.Add(base)

	result := productDocResult{
		EvidenceID: saved.ID, Notice: productDocNotice, Page: page.Name, Title: page.Title,
		Version: page.Version, Source: sourceLabel, URL: page.URL, Content: truncate(content, maxDocRunes),
	}
	if page.Name == productdocs.IndexPage {
		result.Pages = index.Entries
	} else if section == "" && len([]rune(content)) > maxDocRunes {
		result.Headings = page.Headings // 太长被截断时，告诉模型可以按小节取
	}
	return Output{EvidenceIDs: []string{saved.ID}, Status: string(saved.Status), Summary: saved.Summary, Data: result}
}

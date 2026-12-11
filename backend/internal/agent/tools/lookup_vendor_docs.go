package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// NameLookupVendorDocs 是“查外部官方资料”工具的名字（见 vendordocs 包）。
// 只在“设定 › 联网资料”打开时提供；无人值守（任务、故障自动调查）还要单独打开。
const NameLookupVendorDocs = "lookup_vendor_docs"

// vendorDocNotice 跟着每次结果交给模型（提示词也有一条规则）：官方资料说的是软件本身，不是本环境的事实。
const vendorDocNotice = "这是软件官方发布的资料（发布说明 / 变更记录 / 漏洞库），说明的是这个软件版本本身，不是当前环境的事实：" +
	"环境里的实际版本、配置、是否受影响要用实时工具查；答复里把“官方资料怎么说”和“环境里查到什么”分开写。"

// vendorDocsInput 是 lookup_vendor_docs 的参数。只有 product 和版本号会用来拼官方网站的地址，keyword 只在本地筛选。
type vendorDocsInput struct {
	Product     string `json:"product" jsonschema:"required" jsonschema_description:"软件，写来源目录里的编号（见工具说明里的列表），例如 nginx、redis、postgresql"`
	Kind        string `json:"kind,omitempty" jsonschema:"enum=releases,enum=security,enum=versions" jsonschema_description:"releases：from_version 之后到 to_version 之间每个版本的发布说明（默认）；security：影响 from_version 的已知漏洞；versions：最近的正式版本列表"`
	FromVersion string `json:"from_version,omitempty" jsonschema_description:"环境里实际在跑的版本（先用命令或指标查清楚，例如 nginx -v 显示 1.24.0 就写 1.24.0）。只写版本号"`
	ToVersion   string `json:"to_version,omitempty" jsonschema_description:"要升级到的目标版本，不填是最新正式版。只写版本号"`
	Keyword     string `json:"keyword,omitempty" jsonschema_description:"可选。只看发布说明里提到这些词的段落（空格分开几个词），例如 TLS 或 breaking deprecated。只在本地筛选，不会发出去"`
}

// newLookupVendorDocsTool 创建“查外部官方资料”工具。工具说明里列出可以查的软件。
func newLookupVendorDocsTool(rc *runContext) (tool.BaseTool, error) {
	var names []string
	for _, src := range rc.deps.VendorDocs.Enabled() {
		item := src.ID
		if !strings.EqualFold(src.Name, src.ID) {
			item += "（" + src.Name + "）"
		}
		names = append(names, item)
	}
	desc := "按版本查软件的官方发布资料：两个版本之间的发布说明和变更、某个版本的已知漏洞、最新版本是多少。" +
		"用于中间件升级前的评估、版本差异、已知问题和漏洞（内部资料可能过时）。先用实时工具查清环境里的实际版本再调用；" +
		"只从官方来源按固定地址读（GitHub Releases、变更记录、发布说明页、OSV.dev 漏洞库），发出去的只有软件名和版本号。" +
		"可以查的软件：" + strings.Join(names, "、") + "。"
	return utils.InferTool(NameLookupVendorDocs, desc, func(ctx context.Context, in vendorDocsInput) (Output, error) {
		return rc.lookupVendorDocs(ctx, in), nil
	})
}

// lookupVendorDocs 查一次，记一条 vendor_doc 证据。
func (rc *runContext) lookupVendorDocs(ctx context.Context, in vendorDocsInput) Output {
	req := vendordocs.Request{
		Product: in.Product, Kind: vendordocs.Kind(strings.TrimSpace(in.Kind)),
		FromVersion: in.FromVersion, ToVersion: in.ToVersion, Keyword: in.Keyword,
	}
	query := strings.TrimSpace(in.Product) + " " + kindLabel(req.Kind) + " " + versionRange(in.FromVersion, in.ToVersion)
	if k := strings.TrimSpace(in.Keyword); k != "" {
		query += "（本地筛选：" + k + "）"
	}
	base := evidence.Evidence{Kind: evidence.KindVendorDoc, Title: "外部官方资料", Target: "vendor/" + strings.TrimSpace(in.Product), Query: strings.TrimSpace(query)}
	if rc.deps.VendorDocs == nil {
		base.Status, base.Summary, base.Error = evidence.StatusError, "联网查官方资料没有打开", "联网查官方资料没有打开"
		return rc.record(base, nil)
	}
	res, err := rc.deps.VendorDocs.Lookup(ctx, req)
	if err != nil {
		base.Status, base.Error = evidence.StatusError, err.Error()
		base.Summary = "没有取到官方资料"
		if errors.Is(err, vendordocs.ErrBadVersion) || errors.Is(err, vendordocs.ErrUnknownProduct) {
			base.Status, base.Summary = evidence.StatusDenied, "参数不对，没有出站"
		}
		return rc.record(base, map[string]any{"notice": vendorDocNotice, "error": err.Error()})
	}

	base.Target = "vendor/" + res.Product
	base.Title = vendorTitle(res)
	base.Link, base.LinkLabel = res.Link, "打开官方原文"
	base.Status = evidence.StatusOK
	switch res.Kind {
	case vendordocs.KindSecurity:
		if len(res.Vulns) == 0 {
			base.Status = evidence.StatusEmpty
			base.Summary = res.SourceType + "：没有查到影响这个版本的记录（不代表没有漏洞）"
		} else {
			base.Summary = fmt.Sprintf("%s：%d 条影响 %s 的记录", res.SourceType, len(res.Vulns), res.From)
		}
	case vendordocs.KindVersions:
		base.Summary = fmt.Sprintf("%s：最新正式版 %s", res.SourceType, nonEmptyStr(res.Latest, "未知"))
	default:
		if len(res.Releases) == 0 {
			base.Status = evidence.StatusEmpty
		}
		base.Summary = fmt.Sprintf("%s：%d 个版本的发布说明", res.SourceType, len(res.Releases))
		if res.Latest != "" {
			base.Summary += "（最新正式版 " + res.Latest + "）"
		}
	}
	base.Detail = truncate(vendorDetail(res), maxDetailForHuman)
	saved := rc.recorder.Add(base)

	// 给模型的结果：去掉读过的地址（证据里有，省 token）
	data := map[string]any{
		"evidence_id": saved.ID, "notice": vendorDocNotice, "product": res.ProductName, "kind": res.Kind,
		"from": res.From, "to": res.To, "latest": res.Latest, "source": res.SourceType,
	}
	if len(res.Releases) > 0 {
		data["releases"] = res.Releases
	}
	if res.Kind == vendordocs.KindSecurity {
		data["vulns"] = res.Vulns
		data["security_page"] = res.SecurityPage
	}
	if res.Omitted > 0 {
		data["omitted"] = res.Omitted
	}
	if len(res.Notes) > 0 {
		data["notes"] = res.Notes
	}
	return Output{EvidenceIDs: []string{saved.ID}, Status: string(saved.Status), Summary: saved.Summary, Data: data}
}

func kindLabel(k vendordocs.Kind) string {
	switch k {
	case vendordocs.KindSecurity:
		return "已知漏洞"
	case vendordocs.KindVersions:
		return "最近版本"
	}
	return "发布说明"
}

func versionRange(from, to string) string {
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	switch {
	case from != "" && to != "":
		return from + " → " + to
	case from != "":
		return from + " → 最新"
	}
	return to
}

// vendorTitle 例如“外部官方资料：NGINX 1.24.0 → 1.27.3 发布说明”。
func vendorTitle(r *vendordocs.Result) string {
	t := "外部官方资料：" + r.ProductName
	switch r.Kind {
	case vendordocs.KindSecurity:
		return t + " " + r.From + " 已知漏洞"
	case vendordocs.KindVersions:
		return t + " 最近版本"
	}
	if r.From != "" {
		return t + " " + r.From + " → " + r.To + " 发布说明"
	}
	return t + " " + r.To + " 发布说明"
}

// vendorDetail 是给人核对的节选：每个版本的标题和说明开头，或每条漏洞；最后列出读过的地址。
func vendorDetail(r *vendordocs.Result) string {
	var b strings.Builder
	for _, rel := range r.Releases {
		fmt.Fprintf(&b, "## %s", rel.Version)
		if rel.Date != "" {
			b.WriteString("（" + rel.Date + "）")
		}
		b.WriteString("\n")
		if rel.Notes != "" {
			b.WriteString(truncate(rel.Notes, 600) + "\n")
		}
		b.WriteString("\n")
	}
	for _, v := range r.Vulns {
		fmt.Fprintf(&b, "- %s", v.ID)
		if len(v.Aliases) > 0 {
			b.WriteString("（" + strings.Join(v.Aliases, "、") + "）")
		}
		if v.Severity != "" {
			b.WriteString(" [" + v.Severity + "]")
		}
		b.WriteString(" " + v.Summary)
		if len(v.Fixed) > 0 {
			b.WriteString("；修复版本 " + strings.Join(v.Fixed, "、"))
		}
		b.WriteString("\n")
	}
	for _, n := range r.Notes {
		b.WriteString("说明：" + n + "\n")
	}
	if len(r.Fetched) > 0 {
		b.WriteString("\n读过的官方地址：\n")
		for _, f := range r.Fetched {
			state := "刚取回"
			if f.Cached {
				state = "缓存，" + f.FetchedAt.Format("01-02 15:04") + " 取回"
			}
			fmt.Fprintf(&b, "- %s（%s）\n", f.URL, state)
		}
	}
	return strings.TrimSpace(b.String())
}

func nonEmptyStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

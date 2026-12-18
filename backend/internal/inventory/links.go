package inventory

import (
	"net/url"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/linktemplate"
)

// 本文件生成证据旁边“在 … 中打开”的链接（设计见 docs/design/03-答复来源规则.md“证据链接”）：
//  1. 登记了 link_template：按模板填好查询语句和时间段，指向项目方准备的只读查看页面；
//  2. 没有模板、登记了 grafana_link：生成 Grafana Explore 链接（Grafana 12 起要 Editor 或 Admin 角色才进得去）；
//  3. 都没有：不附链接。

// Link 的显示文字。
const (
	linkLabelGrafana = "在 Grafana 中打开（已选好时间段）"
	linkLabelGeneric = "打开查看页面（已选好时间段）"
)

// SourceLink 给一条来自 source（Prometheus 或日志来源）的证据生成查看链接。
// exploreType 是这种来源在 Grafana Explore 里的数据源类型（prometheus、loki；没有对应类型时为空，就不生成 Explore 链接）。
// 生成不了时返回两个空字符串。
func (inv *Inventory) SourceLink(scope Scope, source *Middleware, exploreType, expr string, from, to time.Time) (link, label string) {
	if strings.TrimSpace(source.LinkTemplate) != "" {
		values := linktemplate.Values{Query: expr, From: from, To: to}
		if source.GrafanaLink != nil {
			values.DatasourceUID = source.GrafanaLink.DatasourceUID
		}
		link = linktemplate.Render(source.LinkTemplate, values)
		return link, inv.linkLabel(scope, link)
	}
	if exploreType == "" {
		return "", ""
	}
	grafana, datasourceUID := inv.GrafanaFor(scope, source)
	if grafana == nil {
		return "", ""
	}
	link, err := evidence.GrafanaExploreLinkFor(exploreType, grafana.LinkBaseURL(), grafana.GrafanaOrgID(), datasourceUID, expr, from, to)
	if err != nil {
		return "", ""
	}
	return link, linkLabelGrafana
}

// linkLabel 给模板生成的链接配显示文字：链接落在本环境登记的哪个中间件的地址下，就写“在 它的名字 中打开”。
// 地址最长匹配的优先（同一台机器上不同路径的两个软件也能分清）；都对不上时用通用的文字。
func (inv *Inventory) linkLabel(scope Scope, link string) string {
	target, err := url.Parse(link)
	if err != nil {
		return linkLabelGeneric
	}
	env, err := inv.Environment(scope)
	if err != nil {
		return linkLabelGeneric
	}
	name, longest := "", -1
	for _, mw := range env.Middlewares {
		base, err := url.Parse(strings.TrimRight(mw.LinkBaseURL(), "/"))
		if err != nil || base.Host == "" || !strings.EqualFold(base.Host, target.Host) || base.Scheme != target.Scheme {
			continue
		}
		if !strings.HasPrefix(target.Path+"/", base.Path+"/") || len(base.Path) <= longest {
			continue
		}
		name, longest = mw.Name, len(base.Path)
	}
	if name == "" {
		return linkLabelGeneric
	}
	return "在 " + name + " 中打开（已选好时间段）"
}

// Package linktemplate 把登记里的“链接模板”填成给人打开的查看链接。
//
// 证据旁边的“在 … 中打开”链接，原来只会生成 Grafana Explore 的地址。可是 Explore 在 Grafana 12 起
// 只有 Editor、Admin 能进，只读角色（Viewer、匿名）点开会被转回首页；别的监控软件也各有各的
// 地址格式和权限。所以中间件登记里可以写一个链接模板（link_template），由项目管理者指向
// 只读角色能打开的页面（例如一个带“查询语句”变量的看板），Agent 只负责把查询语句和时间段填进去：
//
//	https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}
//
// 占位符见 Placeholders。填进去的值一律做 URL 编码，所以模型写的查询语句改不了链接指向哪里；
// 校验时还要求占位符不能写在协议和主机部分（见 Validate）。
// 设计见 docs/design/03-答复来源规则.md“证据链接”。
package linktemplate

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Values 是填进模板的值。
type Values struct {
	// Query 是查询语句（PromQL、LogQL 等）。
	Query string
	// From、To 是时间段。
	From, To time.Time
	// DatasourceUID 是登记里 grafana_link.datasource_uid（没填 grafana_link 时为空）。
	DatasourceUID string
}

// Placeholder 是一个占位符和它的说明（登记页、文档、报错里都列这张表）。
type Placeholder struct {
	Name string
	Desc string
}

// Placeholders 是模板里能用的占位符。
var Placeholders = []Placeholder{
	{"query", "查询语句（PromQL、LogQL 等）"},
	{"from_ms", "开始时间，毫秒时间戳（Grafana 的 from）"},
	{"to_ms", "结束时间，毫秒时间戳（Grafana 的 to）"},
	{"from", "开始时间，UTC，RFC 3339 格式，例如 2026-12-18T15:00:00Z"},
	{"to", "结束时间，UTC，RFC 3339 格式"},
	{"range_s", "时间段长度，秒（Prometheus 自带页面的 range_input 写成 {range_s}s）"},
	{"datasource_uid", "grafana_link 里的数据源 UID（要先填 grafana_link）"},
}

// placeholderPattern 匹配 {名字}。只认小写字母和下划线，所以模板里别的花括号（例如 JSON）不受影响。
var placeholderPattern = regexp.MustCompile(`\{([a-z_]+)\}`)

// value 返回一个占位符的值；不认识的占位符返回 false。
func (v Values) value(name string) (string, bool) {
	switch name {
	case "query":
		return v.Query, true
	case "from_ms":
		return strconv.FormatInt(v.From.UnixMilli(), 10), true
	case "to_ms":
		return strconv.FormatInt(v.To.UnixMilli(), 10), true
	case "from":
		return v.From.UTC().Format(time.RFC3339), true
	case "to":
		return v.To.UTC().Format(time.RFC3339), true
	case "range_s":
		return strconv.FormatInt(int64(v.To.Sub(v.From).Seconds()), 10), true
	case "datasource_uid":
		return v.DatasourceUID, true
	}
	return "", false
}

// Render 把占位符换成 URL 编码后的值。不认识的占位符原样保留（登记时 Validate 已经拦下）。
func Render(template string, v Values) string {
	return placeholderPattern.ReplaceAllStringFunc(strings.TrimSpace(template), func(match string) string {
		value, ok := v.value(match[1 : len(match)-1])
		if !ok {
			return match
		}
		return escape(value)
	})
}

// escape 做 URL 编码。空格编成 %20 而不是 +：放在 # 后面（Kibana 这类单页应用的地址）也能被正确还原。
func escape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// Uses 表示模板里用到了某个占位符。
func Uses(template, name string) bool {
	return strings.Contains(template, "{"+name+"}")
}

// Validate 检查一个链接模板：
//   - 只能用 Placeholders 里的占位符；用了 {datasource_uid} 就必须有 grafana_link；
//   - 填好后是完整的 http(s) 地址；
//   - 占位符不能写在协议和主机部分（否则查询语句能决定链接打开哪个网站）。
func Validate(template string, hasDatasource bool) error {
	template = strings.TrimSpace(template)
	if template == "" {
		return fmt.Errorf("不能为空")
	}
	var unknown []string
	for _, m := range placeholderPattern.FindAllStringSubmatch(template, -1) {
		if _, ok := (Values{}).value(m[1]); !ok {
			unknown = append(unknown, m[0])
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("不认识 %s，能用的占位符：%s", strings.Join(unknown, "、"), names())
	}
	if Uses(template, "datasource_uid") && !hasDatasource {
		return fmt.Errorf("用了 {datasource_uid}，但没有填 grafana_link（数据源 UID 从那里取）")
	}

	// 用两组不同的值各填一次：协议或主机变了，说明占位符写在了不该写的地方。
	end := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	a, err := parseLink(Render(template, Values{Query: "up", From: end.Add(-time.Hour), To: end, DatasourceUID: "a"}))
	if err != nil {
		return err
	}
	b, err := parseLink(Render(template, Values{Query: "down", From: end.Add(-2 * time.Hour), To: end.Add(time.Hour), DatasourceUID: "b"}))
	if err != nil {
		return err
	}
	if a.Scheme != b.Scheme || a.Host != b.Host {
		return fmt.Errorf("占位符不能写在协议和主机部分（例如 https://{query}/），网址要写死")
	}
	return nil
}

// parseLink 解析填好的链接，要求是完整的 http(s) 地址。
func parseLink(link string) (*url.URL, error) {
	u, err := url.Parse(link)
	if err != nil {
		return nil, fmt.Errorf("填好后不是有效的网址：%v", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("要写完整的网址（http:// 或 https:// 开头）")
	}
	return u, nil
}

// names 返回 "{query}、{from_ms}、…"。
func names() string {
	list := make([]string, len(Placeholders))
	for i, p := range Placeholders {
		list[i] = "{" + p.Name + "}"
	}
	return strings.Join(list, "、")
}

package inventory

import (
	"strings"
	"testing"
	"time"
)

var linkScope = Scope{ProjectID: "demo", Environment: "dev"}

// withTemplate 在 validJSON 的 Prometheus 上加一个链接模板。
func withTemplate(tpl string) string {
	return strings.Replace(validJSON,
		`"grafana_link": {"grafana_id": "grafana", "datasource_uid": "prom"}}`,
		`"grafana_link": {"grafana_id": "grafana", "datasource_uid": "prom"}, "link_template": `+quote(tpl)+`}`, 1)
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

func TestSourceLinkTemplateFirst(t *testing.T) {
	// Grafana 的登记地址是 http://192.0.2.10:3000，模板指向它的看板：显示文字用 Grafana 的名字。
	inv, err := Parse([]byte(withTemplate("http://192.0.2.10:3000/d/simpleops-query/?orgId=1&var-ds={datasource_uid}&var-expr={query}&from={from_ms}&to={to_ms}")))
	if err != nil {
		t.Fatalf("合法的模板不应报错：%v", err)
	}
	prom, _ := inv.Prometheus(linkScope, "")
	end := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	link, label := inv.SourceLink(linkScope, prom, "prometheus", `up{job="x"}`, end.Add(-time.Hour), end)
	want := "http://192.0.2.10:3000/d/simpleops-query/?orgId=1&var-ds=prom&var-expr=up%7Bjob%3D%22x%22%7D&from=1797602400000&to=1797606000000"
	if link != want {
		t.Fatalf("链接不对：\n得到 %s\n应为 %s", link, want)
	}
	if label != "在 Grafana 中打开（已选好时间段）" {
		t.Fatalf("显示文字应带上 Grafana 的名字，得到 %q", label)
	}
}

func TestSourceLinkTemplateOtherSite(t *testing.T) {
	// 模板指向没登记的地址：链接照样生成，显示文字用通用的。
	inv, err := Parse([]byte(withTemplate("https://viewer.example.com/q?expr={query}")))
	if err != nil {
		t.Fatal(err)
	}
	prom, _ := inv.Prometheus(linkScope, "")
	link, label := inv.SourceLink(linkScope, prom, "prometheus", "up", time.Now().Add(-time.Hour), time.Now())
	if link != "https://viewer.example.com/q?expr=up" || label != "打开查看页面（已选好时间段）" {
		t.Fatalf("得到 %q %q", link, label)
	}
}

func TestSourceLinkFallsBackToExplore(t *testing.T) {
	inv, _ := Parse([]byte(validJSON))
	prom, _ := inv.Prometheus(linkScope, "")
	link, label := inv.SourceLink(linkScope, prom, "prometheus", "up", time.Now().Add(-time.Hour), time.Now())
	if !strings.HasPrefix(link, "http://192.0.2.10:3000/explore?") || label != "在 Grafana 中打开（已选好时间段）" {
		t.Fatalf("没有模板时应生成 Explore 链接，得到 %q %q", link, label)
	}
	// 没有对应的 Explore 数据源类型、也没有模板：不附链接。
	if link, _ := inv.SourceLink(linkScope, prom, "", "up", time.Now().Add(-time.Hour), time.Now()); link != "" {
		t.Fatalf("不应生成链接，得到 %q", link)
	}
	// 什么都没登记：不附链接。
	bare := &Middleware{ID: "p2", Type: MiddlewarePrometheus, URL: "http://192.0.2.11:9090"}
	if link, _ := inv.SourceLink(linkScope, bare, "prometheus", "up", time.Now().Add(-time.Hour), time.Now()); link != "" {
		t.Fatalf("不应生成链接，得到 %q", link)
	}
}

func TestLinkTemplateValidation(t *testing.T) {
	cases := map[string]string{
		"https://{query}.example.com/":                         "协议和主机",
		"https://g.example.com/?q={expr}":                      "不认识 {expr}",
		"/d/q/?var-expr={query}":                               "完整的网址",
		"https://g.example.com/?q={query}&ds={datasource_uid}": "", // 有 grafana_link，可以用 {datasource_uid}
	}
	for tpl, wantPart := range cases {
		_, err := Parse([]byte(withTemplate(tpl)))
		if wantPart == "" {
			if err != nil {
				t.Errorf("%s：不应报错，得到 %v", tpl, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "link_template") || !strings.Contains(err.Error(), wantPart) {
			t.Errorf("%s：应报含 %q 的错，得到 %v", tpl, wantPart, err)
		}
	}

	// 没有 grafana_link 时不能用 {datasource_uid}。
	noLink := strings.Replace(validJSON,
		`"grafana_link": {"grafana_id": "grafana", "datasource_uid": "prom"}}`,
		`"link_template": "https://g.example.com/?ds={datasource_uid}"}`, 1)
	if _, err := Parse([]byte(noLink)); err == nil || !strings.Contains(err.Error(), "grafana_link") {
		t.Errorf("没有 grafana_link 却用 {datasource_uid} 应报错，得到 %v", err)
	}

	// 只有 prometheus 和日志来源能填。
	onGrafana := strings.Replace(validJSON, `"url": "http://192.0.2.10:3000",`,
		`"url": "http://192.0.2.10:3000", "link_template": "https://g.example.com/?q={query}",`, 1)
	if _, err := Parse([]byte(onGrafana)); err == nil || !strings.Contains(err.Error(), "只有 prometheus、loki 类型可以填写 link_template") {
		t.Errorf("grafana 类型填 link_template 应报错，得到 %v", err)
	}
}

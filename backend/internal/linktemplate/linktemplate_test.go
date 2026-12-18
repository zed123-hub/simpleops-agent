package linktemplate

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

var (
	testEnd   = time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	testStart = testEnd.Add(-time.Hour)
)

func TestRenderGrafanaDashboard(t *testing.T) {
	tpl := "https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}"
	link := Render(tpl, Values{Query: `sum(rate(http_requests_total{job="shop", code=~"5.."}[5m])) by (pod)`, From: testStart, To: testEnd})

	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "grafana.example.com" || u.Path != "/d/simpleops-query/" {
		t.Fatalf("地址变了：%s", link)
	}
	q := u.Query()
	if got := q.Get("var-expr"); got != `sum(rate(http_requests_total{job="shop", code=~"5.."}[5m])) by (pod)` {
		t.Fatalf("查询语句还原不对：%q", got)
	}
	if q.Get("from") != "1797602400000" || q.Get("to") != "1797606000000" || q.Get("orgId") != "1" {
		t.Fatalf("时间或 orgId 不对：%v", q)
	}
	if strings.Contains(link, "+") {
		t.Fatalf("空格应编成 %%20：%s", link)
	}
}

func TestRenderPrometheusUI(t *testing.T) {
	tpl := "http://prometheus.example.com:9090/query?g0.expr={query}&g0.tab=graph&g0.range_input={range_s}s&g0.end_input={to}"
	link := Render(tpl, Values{Query: "up == 0", From: testStart, To: testEnd})
	q, _ := url.Parse(link)
	if got := q.Query(); got.Get("g0.expr") != "up == 0" || got.Get("g0.range_input") != "3600s" || got.Get("g0.end_input") != "2026-12-18T15:00:00Z" {
		t.Fatalf("Prometheus 自带页面的参数不对：%v", got)
	}
}

// 查询语句里的 & # / ? 都被编码，改不了链接的去向，也加不出新的参数。
func TestRenderEscapesQuery(t *testing.T) {
	tpl := "https://grafana.example.com/d/q/?var-expr={query}"
	link := Render(tpl, Values{Query: `up&orgId=2#/evil?x=https://other.example/`})
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "grafana.example.com" || u.Fragment != "" || len(u.Query()) != 1 {
		t.Fatalf("查询语句改动了链接：%s", link)
	}
	if u.Query().Get("var-expr") != `up&orgId=2#/evil?x=https://other.example/` {
		t.Fatalf("查询语句还原不对：%s", link)
	}
}

func TestRenderDatasourceAndUnknown(t *testing.T) {
	link := Render("https://g.example.com/d/q/?var-ds={datasource_uid}&x={unknown}", Values{DatasourceUID: "prom 1"})
	if link != "https://g.example.com/d/q/?var-ds=prom%201&x={unknown}" {
		t.Fatalf("结果不对：%s", link)
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name     string
		tpl      string
		hasDS    bool
		wantPart string // 空 = 应该通过
	}{
		{"看板", "https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}", false, ""},
		{"Kibana 风格放在 # 后面", "https://kibana.example.com/app/discover#/?_g=(time:(from:'{from}',to:'{to}'))", false, ""},
		{"带数据源", "https://g.example.com/d/q/?var-ds={datasource_uid}&var-expr={query}", true, ""},
		{"空", "  ", false, "不能为空"},
		{"不认识的占位符", "https://g.example.com/?q={expr}", false, "不认识 {expr}"},
		{"没有 grafana_link 却用数据源", "https://g.example.com/?ds={datasource_uid}", false, "grafana_link"},
		{"相对地址", "/d/q/?var-expr={query}", false, "完整的网址"},
		{"别的协议", "javascript:alert({query})", false, "完整的网址"},
		{"主机里有占位符", "https://{query}.example.com/", false, "协议和主机"},
		{"主机后面直接接占位符", "https://grafana.example.com{query}", false, ""},
	}
	for _, c := range cases {
		err := Validate(c.tpl, c.hasDS)
		switch {
		case c.name == "主机后面直接接占位符":
			if err == nil {
				t.Errorf("%s：应该报错", c.name)
			}
		case c.wantPart == "" && err != nil:
			t.Errorf("%s：不应报错，得到 %v", c.name, err)
		case c.wantPart != "" && (err == nil || !strings.Contains(err.Error(), c.wantPart)):
			t.Errorf("%s：应报含 %q 的错，得到 %v", c.name, c.wantPart, err)
		}
	}
}

package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// “试打开链接”：按模板生成示例链接；模板有错、什么都没配时说清楚原因；Explore 链接提醒只读角色打不开。
func TestMiddlewareLinkPreview(t *testing.T) {
	env := newOnboardingEnv(t)
	preview := func(middleware string) (int, map[string]any) {
		return callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/middlewares/link-preview",
			`{"project_id":"default","environment":"default","middleware":`+middleware+`}`)
	}

	code, out := preview(`{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"http://127.0.0.1:9090",
		"link_template":"https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}"}`)
	if code != http.StatusOK || out["ok"] != true || !strings.HasPrefix(out["link"].(string), "https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr=up&from=") {
		t.Fatalf("应按模板生成示例链接：%d %v", code, out)
	}
	if out["label"] != "打开查看页面（已选好时间段）" || out["mode"] != "template" {
		t.Fatalf("没登记那个地址的中间件时用通用文字，模板链接不提醒：%v", out)
	}

	code, out = preview(`{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"http://127.0.0.1:9090","link_template":"https://{query}.example.com/"}`)
	if code != http.StatusOK || out["ok"] != false || problem(out)["code"] != "template" || !strings.Contains(problem(out)["detail"].(string), "协议和主机") {
		t.Fatalf("模板有错应说明原因：%d %v", code, out)
	}

	code, out = preview(`{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"http://127.0.0.1:9090"}`)
	if code != http.StatusOK || out["ok"] != false || problem(out)["code"] != "none" {
		t.Fatalf("什么都没配应说明不带链接：%d %v", code, out)
	}

	code, out = preview(`{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"http://127.0.0.1:9090","grafana_link":{"grafana_id":"grafana","datasource_uid":"prom"}}`)
	if code != http.StatusOK || out["ok"] != false || problem(out)["code"] != "grafana_missing" || problem(out)["detail"] != "grafana" {
		t.Fatalf("grafana_link 指向没登记的 Grafana 应说明：%d %v", code, out)
	}

	// 登记一个 Grafana 之后，没有模板就生成 Explore 链接，并提醒只读角色打不开。
	if code, out := callAs(t, env.router, env.rootToken, http.MethodPost, "/api/v1/inventory/changes",
		`{"op":"add","kind":"middleware","project_id":"default","environment":"default","item":{"id":"grafana","type":"grafana","name":"项目 Grafana","url":"http://127.0.0.1:3000"}}`); code != http.StatusOK {
		t.Fatalf("登记 Grafana：%d %v", code, out)
	}
	code, out = preview(`{"id":"loki","type":"loki","name":"Loki","url":"http://127.0.0.1:3100","grafana_link":{"grafana_id":"grafana","datasource_uid":"loki-uid"}}`)
	if code != http.StatusOK || out["ok"] != true || !strings.Contains(out["link"].(string), "/explore?") || out["mode"] != "explore" {
		t.Fatalf("Explore 链接要提醒只读角色打不开：%d %v", code, out)
	}
	// 模板指向登记过的 Grafana：显示文字用它的名字。
	code, out = preview(`{"id":"prometheus","type":"prometheus","name":"Prometheus","url":"http://127.0.0.1:9090","link_template":"http://127.0.0.1:3000/d/q/?var-expr={query}"}`)
	if code != http.StatusOK || out["label"] != "在 项目 Grafana 中打开（已选好时间段）" {
		t.Fatalf("显示文字应带上 Grafana 的名字：%d %v", code, out)
	}

	if code, _ := preview(`{"id":"grafana","type":"grafana","name":"Grafana","url":"http://127.0.0.1:3000"}`); code != http.StatusBadRequest {
		t.Fatalf("grafana 类型没有证据链接：%d", code)
	}
}

// problem 取出响应里的 problem 对象。
func problem(out map[string]any) map[string]any {
	p, _ := out["problem"].(map[string]any)
	return p
}

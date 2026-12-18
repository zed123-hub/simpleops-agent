package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// fakeLoki 模拟 Loki 的三个只读接口，记下收到的查询和请求头。
type fakeLoki struct {
	mu      sync.Mutex
	queries []string
	auth    string
	tenant  string
	lines   []string // 日志查询返回的行（从新到旧）
	empty   bool     // 日志查询返回空
	bad     bool     // 返回 400 纯文本
}

func (f *fakeLoki) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("只能用 GET，收到 %s %s", r.Method, r.URL.Path)
		}
		f.mu.Lock()
		f.auth, f.tenant = r.Header.Get("Authorization"), r.Header.Get("X-Scope-OrgID")
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/loki/api/v1/labels":
			fmt.Fprint(w, `{"status":"success","data":["app","host","level"]}`)
		case strings.HasPrefix(r.URL.Path, "/loki/api/v1/label/"):
			fmt.Fprint(w, `{"status":"success","data":["web-01","web-02"]}`)
		case r.URL.Path == "/loki/api/v1/query_range":
			q := r.URL.Query().Get("query")
			f.mu.Lock()
			f.queries = append(f.queries, q)
			f.mu.Unlock()
			if f.bad {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, "parse error at line 1, col 5: syntax error")
				return
			}
			if strings.HasPrefix(q, "sum by") {
				now := time.Now().Unix()
				fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"host":"web-01"},"values":[[%d,"3"],[%d,"12"]]}]}}`, now-300, now)
				return
			}
			if f.empty {
				fmt.Fprint(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
				return
			}
			var values []string
			base := time.Now().UnixNano()
			for i, line := range f.lines {
				b, _ := json.Marshal(line)
				values = append(values, fmt.Sprintf(`["%s",%s]`, strconv.FormatInt(base-int64(i)*int64(time.Second), 10), b))
			}
			fmt.Fprintf(w, `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"app":"api","host":"web-01"},"values":[%s]}]}}`,
				strings.Join(values, ","))
		default:
			t.Errorf("不该调用 %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

// buildLogsToolset 登记一个 Loki（bearer 令牌、租户、Grafana 链接）并组装工具。
func buildLogsToolset(t *testing.T, fake *fakeLoki) (*Toolset, *evidence.Recorder) {
	t.Helper()
	return buildLogsToolsetWith(t, fake, "")
}

// buildLogsToolsetWith 和 buildLogsToolset 一样，extra 是加在 Loki 登记里的字段（例如 link_template）。
func buildLogsToolsetWith(t *testing.T, fake *fakeLoki, extra string) (*Toolset, *evidence.Recorder) {
	t.Helper()
	srv := httptest.NewServer(fake.handler(t))
	t.Cleanup(srv.Close)
	t.Setenv("SIMPLEOPS_TEST_LOKI_TOKEN", "loki-test-token")
	inv, err := inventory.Parse([]byte(fmt.Sprintf(`{
  "version": 1,
  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo",
    "hosts": [{"id": "web-01", "name": "web-01", "address": "10.0.0.1", "ssh": {"user": "ro", "auth_method": "password", "credential_ref": "env:X", "insecure_skip_host_key_check": true}, "log_labels": {"host": "web-01"}}],
    "middlewares": [
      {"id": "grafana", "type": "grafana", "name": "Grafana", "url": "http://grafana.example:3000"},
      {"id": "loki", "type": "loki", "name": "Loki", "url": %q, "tenant_id": "team-a",
       "auth": {"method": "bearer", "credential_ref": "env:SIMPLEOPS_TEST_LOKI_TOKEN"},
       "grafana_link": {"grafana_id": "grafana", "datasource_uid": "loki-uid"}%s}
    ]
  }]}]
}`, srv.URL, extra)))
	if err != nil {
		t.Fatal(err)
	}
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder})
	if err != nil {
		t.Fatal(err)
	}
	return ts, recorder
}

func callLogs(t *testing.T, ts *Toolset, args string) Output {
	t.Helper()
	tl := findTool(t, ts, NameQueryLogs)
	if tl == nil {
		t.Fatal("登记了 Loki 时应提供 query_logs")
	}
	raw, err := tl.InvokableRun(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	var out Output
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestQueryLogsSummarizesAndMasks(t *testing.T) {
	fake := &fakeLoki{}
	for i := 0; i < 30; i++ {
		fake.lines = append(fake.lines, fmt.Sprintf("2026-12-10T09:%02d:01Z ERROR upstream 10.0.3.%d:8080 connection refused after %dms", i, i, 100+i))
	}
	fake.lines = append(fake.lines, "INFO GET /health 200", "WARN slow query took 1532ms",
		"ERROR db login failed password=Sup3rSecret! for user app")
	ts, recorder := buildLogsToolset(t, fake)
	if !ts.Logs {
		t.Fatal("Toolset.Logs 应为 true，提示词据此加上查日志的规则")
	}

	out := callLogs(t, ts, `{"labels":{"host":"web-01"},"contains":["refused"],"level":"error","title":"web-01 错误日志"}`)
	if out.Status != "ok" {
		t.Fatalf("应查到日志：%+v", out)
	}
	if got := fake.queries[0]; got != `{host="web-01"} |~ "(?i)refused" |~ "(?i)\\b(error|err|fatal|panic|crit|critical|emerg|exception|traceback)\\b"` {
		t.Fatalf("翻译出的 LogQL 不对：%s", got)
	}
	if fake.auth != "Bearer loki-test-token" || fake.tenant != "team-a" {
		t.Fatalf("应带上令牌和租户头：%q %q", fake.auth, fake.tenant)
	}
	ev := recorder.All()[0]
	if ev.Kind != evidence.KindLogs || ev.Query != fake.queries[0] || ev.Target != "demo/dev/loki" {
		t.Fatalf("证据应记下实际执行的 LogQL 和来源：%+v", ev)
	}
	if !strings.Contains(ev.Link, "/explore?") || !strings.Contains(ev.Link, "loki-uid") || !strings.Contains(ev.Link, "%22type%22%3A%22loki%22") {
		t.Fatalf("应生成 Loki 数据源的 Grafana Explore 链接：%s", ev.Link)
	}
	data, _ := json.Marshal(out.Data)
	text := string(data)
	if strings.Contains(text, "Sup3rSecret") || strings.Contains(ev.Detail, "Sup3rSecret") {
		t.Fatal("日志里的密码应打码后再交给模型和页面")
	}
	if strings.Contains(text, "loki-test-token") {
		t.Fatal("令牌不能出现在结果里")
	}
	var parsed struct {
		Summary logSummary `json:"summary"`
	}
	_ = json.Unmarshal(data, &parsed)
	s := parsed.Summary
	if s.Lines != 33 || s.Levels["error"] != 31 || s.Levels["warn"] != 1 {
		t.Fatalf("行数和级别统计不对：%+v", s)
	}
	// 30 行 connection refused 只是 IP、端口、毫秒数和时间不同，应归成一种，次数 30，排在最前
	if len(s.Patterns) == 0 || s.Patterns[0].Count != 30 || !strings.Contains(s.Patterns[0].Pattern, "<ip>") {
		t.Fatalf("相似的行应归在一起：%+v", s.Patterns)
	}
	if len(s.Recent) != maxRecentLines || s.Recent[0].Stream != "" {
		t.Fatalf("应附上最近 %d 行原文（只有一个日志流时不重复写标签）：%+v", maxRecentLines, s.Recent)
	}
	if !strings.Contains(out.Summary, "共 33 行") || !strings.Contains(out.Summary, "错误 31 行") {
		t.Fatalf("摘要不对：%s", out.Summary)
	}
}

func TestQueryLogsEmptyGivesLabelHints(t *testing.T) {
	ts, recorder := buildLogsToolset(t, &fakeLoki{empty: true})
	out := callLogs(t, ts, `{"labels":{"host":"web-9"}}`)
	if out.Status != "empty" {
		t.Fatalf("没有日志应为 empty：%+v", out)
	}
	data, _ := json.Marshal(out.Data)
	if !strings.Contains(string(data), `"names":["app","host","level"]`) || !strings.Contains(string(data), `"host":["web-01","web-02"]`) {
		t.Fatalf("查不到时应列出可用的标签和值：%s", data)
	}
	if ev := recorder.All()[0]; !strings.Contains(ev.Detail, "host 的值：web-01、web-02") {
		t.Fatalf("来源详情里也要写上可用的标签：%q", ev.Detail)
	}
}

func TestQueryLogsCountAndNative(t *testing.T) {
	fake := &fakeLoki{lines: []string{"x"}}
	ts, _ := buildLogsToolset(t, fake)

	out := callLogs(t, ts, `{"labels":{"host":"web-01"},"level":"error","mode":"count","start":"now-6h"}`)
	if out.Status != "ok" || !strings.HasPrefix(fake.queries[0], `sum by (host) (count_over_time({host="web-01"} |~`) {
		t.Fatalf("统计应翻译成 count_over_time：%s %+v", fake.queries[0], out)
	}
	if !strings.Contains(out.Summary, "最新 12") {
		t.Fatalf("统计结果应给出最新值：%s", out.Summary)
	}

	out = callLogs(t, ts, `{"query":"{app=\"api\"} | json | status >= 500","labels":{"host":"ignored"}}`)
	if out.Status != "ok" || fake.queries[1] != `{app="api"} | json | status >= 500` {
		t.Fatalf("原生查询应原样执行：%s", fake.queries[1])
	}
}

func TestQueryLogsErrors(t *testing.T) {
	ts, recorder := buildLogsToolset(t, &fakeLoki{bad: true})
	out := callLogs(t, ts, `{"query":"{app=}"}`)
	if out.Status != "error" || !strings.Contains(out.Summary, "syntax error") {
		t.Fatalf("Loki 的纯文本报错应原样带给模型：%+v", out)
	}
	for _, c := range []struct{ args, want string }{
		{`{"contains":["x"]}`, "至少要给一个标签条件"},
		{`{"labels":{"host":"a"},"start":"now-8d"}`, "最长 7 天"},
		{`{"labels":{"host":"a"},"mode":"tail"}`, "mode 只能是"},
		{`{"labels":{"host":"a"},"source_id":"grafana"}`, "不是能直接查询的日志来源"},
	} {
		if out := callLogs(t, ts, c.args); out.Status != "error" || !strings.Contains(out.Summary, c.want) {
			t.Errorf("%s 应报错含 %q：%+v", c.args, c.want, out)
		}
	}
	if n := len(recorder.All()); n != 5 {
		t.Fatalf("失败也要留证据，应有 5 条，得到 %d", n)
	}
}

// 没登记日志来源的环境不提供 query_logs，也不算“停用”。
func TestQueryLogsOnlyWithLogSource(t *testing.T) {
	ts, _, _ := buildMCPTestToolset(t)
	if findTool(t, ts, NameQueryLogs) != nil || ts.Logs {
		t.Fatal("没登记日志来源时不应提供 query_logs")
	}
	for _, d := range ts.Disabled {
		if strings.Contains(d, NameQueryLogs) {
			t.Fatal("没登记日志来源不算停用")
		}
	}
}

func TestLogPatternOf(t *testing.T) {
	cases := map[string]string{
		"2026-12-10T09:01:02.123Z ERROR upstream 10.0.3.4:8080 refused after 120ms": "<时间> ERROR upstream <ip> refused after <n>",
		"request 3f2a9c1e-7b4d-4c2a-9e1f-0a1b2c3d4e5f took 0.5s":                    "request <uuid> took <n>",
		"commit 3f9a2c7e1b pushed":                                                  "commit <hex> pushed",
		"decade added faced":                                                        "decade added faced", // 全是 a–f 字母的英文单词不当成十六进制
		"user abc logged in":                                                        "user abc logged in",
	}
	for in, want := range cases {
		if got := logPatternOf(in); got != want {
			t.Errorf("logPatternOf(%q) = %q，应为 %q", in, got, want)
		}
	}
	if logLevelOf(map[string]string{"level": "warning"}, "ERROR x") != "warn" {
		t.Error("有级别标签时以标签为准")
	}
	if logLevelOf(nil, "java.lang.NullPointerException at Foo") != "" {
		// 单词边界：NullPointerException 不是独立的 exception 一词，不算错误；这类靠级别标签或 level 过滤
		t.Error("不应把类名里的 Exception 当成独立关键字")
	}
	if logLevelOf(nil, "panic: runtime error") != "error" || logLevelOf(nil, "WARN disk 91%") != "warn" {
		t.Error("关键字判断级别不对")
	}
}

// 登记了 link_template 时，证据链接按模板指向只读看板，不再是 Explore。
func TestQueryLogsLinkTemplate(t *testing.T) {
	fake := &fakeLoki{lines: []string{"ERROR boom"}}
	ts, recorder := buildLogsToolsetWith(t, fake,
		`, "link_template": "http://grafana.example:3000/d/simpleops-logs/?orgId=1&var-ds={datasource_uid}&var-expr={query}&from={from_ms}&to={to_ms}"`)
	out := callLogs(t, ts, `{"labels":{"host":"web-01"},"title":"web-01 日志"}`)
	if out.Status != "ok" {
		t.Fatalf("应查到日志：%+v", out)
	}
	ev := recorder.All()[0]
	want := "http://grafana.example:3000/d/simpleops-logs/?orgId=1&var-ds=loki-uid&var-expr=" + url.QueryEscape(fake.queries[0])
	if !strings.HasPrefix(ev.Link, strings.ReplaceAll(want, "+", "%20")+"&from=") || strings.Contains(ev.Link, "/explore") {
		t.Fatalf("应按模板生成看板链接：%s", ev.Link)
	}
	if ev.LinkLabel != "在 Grafana 中打开（已选好时间段）" {
		t.Fatalf("显示文字应带上 Grafana 的名字：%q", ev.LinkLabel)
	}
}

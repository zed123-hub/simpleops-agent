package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 真遇到过：主管查一个比例（分母为 0），Prometheus 返回 NaN，结果写不成 JSON，整轮回答报错。
// NaN、无穷大要照实交给模型，并说明是什么意思；它们不参与排序、最高最低这些统计。
func TestPrometheusNaNAndInf(t *testing.T) {
	now := time.Now().Unix()
	replies := map[string]string{
		"ratio": `"resultType":"vector","result":[
			{"metric":{"svc":"idle"},"value":[1700000000,"NaN"]},
			{"metric":{"svc":"cart"},"value":[1700000000,"0.25"]},
			{"metric":{"svc":"pay"},"value":[1700000000,"+Inf"]},
			{"metric":{"svc":"order"},"value":[1700000000,"0.5"]}]`,
		"neginf": `"resultType":"scalar","result":[1700000000,"-Inf"]`,
		"range": fmt.Sprintf(`"resultType":"matrix","result":[
			{"metric":{"svc":"cart"},"values":[[%d,"1"],[%d,"3"],[%d,"NaN"]]},
			{"metric":{"svc":"idle"},"values":[[%d,"NaN"],[%d,"NaN"]]}]`, now-120, now-60, now, now-60, now),
		"fine": `"resultType":"vector","result":[{"metric":{},"value":[1700000000,"1"]}]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"status":"success","data":{%s}}`, replies[r.Form.Get("query")])
	}))
	t.Cleanup(srv.Close)
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: crossEnvInventory(t, srv.URL)},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(args string) (text string, series []map[string]any) {
		t.Helper()
		out := callTool(t, ts, NameQueryPrometheus, args)
		if out.Status != "ok" {
			t.Fatalf("%s：查询是成功的：%+v", args, out)
		}
		raw, _ := json.Marshal(out.Data)
		var data struct{ Series []map[string]any }
		if err := json.Unmarshal(raw, &data); err != nil {
			t.Fatal(err)
		}
		return string(raw), data.Series
	}

	text, series := ask(`{"promql":"ratio"}`)
	var order []string
	for _, s := range series {
		order = append(order, fmt.Sprintf("%v=%v", s["labels"], s["latest"]))
	}
	if got := strings.Join(order, " "); got != `{svc="pay"}=+Inf {svc="order"}=0.5 {svc="cart"}=0.25 {svc="idle"}=NaN` {
		t.Errorf("数值照实写、NaN 排最后：%s", got)
	}
	if !strings.Contains(text, "分母") || !strings.Contains(text, "不等于 0") {
		t.Errorf("要告诉模型 NaN 是什么意思：%s", text)
	}
	if _, series = ask(`{"promql":"neginf"}`); len(series) != 1 || series[0]["latest"] != "-Inf" {
		t.Errorf("负无穷也照实写：%v", series)
	}

	text, series = ask(`{"promql":"range","start":"now-5m"}`)
	if len(series) != 2 || series[0]["latest"] != "NaN" || series[0]["max"] != 3.0 || series[0]["min"] != 1.0 || series[0]["avg"] != 2.0 {
		t.Errorf("最后一个点是 NaN 时，最高最低平均照样按有数的点算：%s", text)
	}
	if text, _ = ask(`{"promql":"fine"}`); strings.Contains(text, "NaN") {
		t.Errorf("没有 NaN 时不提：%s", text)
	}
	if detail := recorder.All()[0].Detail; !strings.Contains(detail, `{svc="idle"} = NaN`) {
		t.Errorf("来源里也照实写：%s", detail)
	}
}

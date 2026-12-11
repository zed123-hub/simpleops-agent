package prometheus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// newFakePrometheus 启动一个假的 Prometheus，按路径返回固定 JSON。
func newFakePrometheus(t *testing.T, responses map[string]string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := responses[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestQueryInstantParsesVector(t *testing.T) {
	server := newFakePrometheus(t, map[string]string{
		"/api/v1/query": `{"status":"success","data":{"resultType":"vector","result":[
			{"metric":{"instance":"vm-01:9100"},"value":[1765000000.5,"12.5"]}]}}`,
	})
	client := NewClient(server.URL, Auth{}, 5*time.Second)

	series, err := client.QueryInstant(context.Background(), "up", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(series) != 1 || series[0].Samples[0].Value != 12.5 || series[0].Labels["instance"] != "vm-01:9100" {
		t.Fatalf("解析结果不对: %+v", series)
	}
}

func TestQueryRangeParsesMatrix(t *testing.T) {
	server := newFakePrometheus(t, map[string]string{
		"/api/v1/query_range": `{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{},"values":[[1765000000,"1"],[1765000060,"NaN"]]}]}}`,
	})
	client := NewClient(server.URL, Auth{}, 5*time.Second)

	series, err := client.QueryRange(context.Background(), "up", time.Now().Add(-time.Hour), time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(series[0].Samples) != 2 {
		t.Fatalf("应有 2 个点，得到 %d", len(series[0].Samples))
	}
}

func TestQueryErrorIsReported(t *testing.T) {
	server := newFakePrometheus(t, map[string]string{
		"/api/v1/query": `{"status":"error","errorType":"bad_data","error":"parse error"}`,
	})
	client := NewClient(server.URL, Auth{}, 5*time.Second)

	if _, err := client.QueryInstant(context.Background(), "up{", time.Now()); err == nil {
		t.Fatal("PromQL 写错时应返回错误")
	}
}

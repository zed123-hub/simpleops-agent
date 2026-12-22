package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 参数写坏、类型不对时当作这次调用的结果告诉模型（不返回错误，返回错误会中断整轮）；什么都没写按没有参数算。
func TestBadArgumentsBecomeResult(t *testing.T) {
	ran := 0
	inner, err := inferTool(NameQueryPrometheus, nil, func(context.Context, queryPrometheusInput) (Output, error) {
		ran++
		return Output{Status: "ok", Summary: "查到了"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(args string) Output {
		t.Helper()
		text, err := inner.InvokableRun(context.Background(), args)
		if err != nil {
			t.Fatalf("%q：不应该返回错误：%v", args, err)
		}
		var out Output
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for args, want := range map[string]string{
		`{"promql": "up`: "不是合法的 JSON",
		`查一下 up`:         "不是合法的 JSON",
		`{"promql": 1}`:  "参数 promql 的类型不对：要写成 string，给的是 number",
		`["up"]`:         "不是合法的 JSON 对象",
	} {
		if out := run(args); out.Status != string(evidence.StatusError) || !strings.Contains(out.Summary, want) {
			t.Errorf("%q：%+v", args, out)
		}
	}
	if ran != 0 {
		t.Fatal("参数不对时不能执行")
	}
	if out := run(""); out.Status != "ok" || ran != 1 {
		t.Fatalf("没写参数按 {} 算：%+v", out)
	}
}

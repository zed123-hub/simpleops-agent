package logsource

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

func TestBuildLogQL(t *testing.T) {
	cases := []struct {
		name string
		q    Query
		want string
		err  string
	}{
		{"只有标签", Query{Labels: map[string]string{"host": "web-01", "app": "api"}}, `{app="api", host="web-01"}`, ""},
		{"关键字按字面、不区分大小写", Query{Labels: map[string]string{"app": "api"}, Contains: []string{"a.b(c)", " "}},
			`{app="api"} |~ "(?i)a\\.b\\(c\\)"`, ""},
		{"错误级别", Query{Labels: map[string]string{"app": "api"}, Level: "error"},
			`{app="api"} |~ "(?i)\\b(error|err|fatal|panic|crit|critical|emerg|exception|traceback)\\b"`, ""},
		{"统计", Query{Labels: map[string]string{"host": "web-01"}, Contains: []string{"timeout"}, Count: true, Step: 5 * time.Minute},
			`sum by (host) (count_over_time({host="web-01"} |~ "(?i)timeout" [300s]))`, ""},
		{"标签值里的引号要转义", Query{Labels: map[string]string{"job": `a"b`}}, `{job="a\"b"}`, ""},
		{"原生查询原样用", Query{Native: ` {job="x"} |= "y" `, Labels: map[string]string{"host": "ignored"}}, `{job="x"} |= "y"`, ""},
		{"没有标签", Query{Contains: []string{"x"}}, "", "至少要给一个标签条件"},
		{"标签名不对", Query{Labels: map[string]string{"bad-name": "x"}}, "", "写法不对"},
		{"级别不对", Query{Labels: map[string]string{"a": "b"}, Level: "debug"}, "", "level 只能是"},
	}
	for _, c := range cases {
		got, err := BuildLogQL(c.q)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s：应报错含 %q，实际 %v", c.name, c.err, err)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s：\n得到 %s（%v）\n应为 %s", c.name, got, err, c.want)
		}
	}
}

// 登记里认的日志来源类型要和这里实现的适配器一一对应，不然会出现“能登记但查不了”或反过来。
func TestTypesMatchInventory(t *testing.T) {
	want := slices.Clone(inventory.LogSourceTypes)
	slices.Sort(want)
	if got := Types(); !slices.Equal(got, want) {
		t.Fatalf("适配器 %v 和 inventory.LogSourceTypes %v 不一致", got, want)
	}
	if _, err := New(Config{Type: "cloudwatch"}); err == nil || !strings.Contains(err.Error(), "MCP") {
		t.Fatalf("不支持的类型应提示走 MCP：%v", err)
	}
	if name, dialect := Describe("loki"); name != "Loki" || dialect != "LogQL" {
		t.Fatalf("Describe(loki) = %s %s", name, dialect)
	}
}

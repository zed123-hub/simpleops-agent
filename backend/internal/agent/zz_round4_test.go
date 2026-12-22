package agent

// 审查时写的反例测试：工具崩溃后同一个查询不能卡住、停下时没查完的查询要认得出是被取消的、
// 续查时分得清子 Agent 为什么停、错误原文先打码再截短。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// crashOnceTool 第一次调用时崩溃，之后正常。
type crashOnceTool struct {
	calls atomic.Int32
	delay time.Duration
}

func (*crashOnceTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "query_metrics", Desc: "查指标"}, nil
}

func (t *crashOnceTool) InvokableRun(context.Context, string, ...tool.Option) (string, error) {
	if t.calls.Add(1) == 1 {
		time.Sleep(t.delay)
		panic("index out of range")
	}
	return jsonText(tools.Output{EvidenceIDs: []string{}, Status: string(evidence.StatusOK), Summary: "正常"}), nil
}

// 一个工具崩溃以后，主管用同样的参数再查一次：应该重新查，不能一直卡住。
func TestRound4RetryAfterPanicDoesNotHang(t *testing.T) {
	m := newScript(func(_ string, n int, _ []*schema.Message) *schema.Message {
		if n <= 2 {
			return call("m"+strings.Repeat("x", n), tc("query_metrics", `{"q":"a"}`))
		}
		return say("正常。")
	})
	in := teamInput(m, newHostTool(), NewLive())
	bad := &crashOnceTool{}
	in.Tools.Tools = append(in.Tools.Tools, bad)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := NewRunner(nil, true).Run(ctx, in, (&sinkLog{}).sink)
	if err != nil {
		t.Fatalf("工具崩溃后用同样的参数再查，整轮卡住了（5 秒后由测试掐断），工具只执行了 %d 次：%v", bad.calls.Load(), err)
	}
	if res.Answer != "正常。" {
		t.Fatalf("%q", res.Answer)
	}
}

// 子 Agent 正等着主管同一个查询的结果，那次查询崩溃了：子 Agent 应该自己再查，不能一直等。
func TestRound4WaiterAfterPanicDoesNotHang(t *testing.T) {
	m := newScript(func(role string, n int, _ []*schema.Message) *schema.Message {
		if role != "main" {
			if n == 1 {
				return call(role, tc("query_metrics", `{"q":"a"}`))
			}
			return say("正常。")
		}
		switch n {
		case 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查指标","goal":"g","tools":["query_metrics"]}`), tc("query_metrics", `{"q":"a"}`))
		case 2:
			return call("m2", tc(NameWaitAgents, `{"seconds":2}`))
		}
		return say("好了。")
	})
	in := teamInput(m, newHostTool(), NewLive())
	in.Tools.Tools = append(in.Tools.Tools, &crashOnceTool{delay: 300 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if _, err := NewRunner(nil, true).Run(ctx, in, (&sinkLog{}).sink); err != nil {
		t.Fatalf("子 Agent 一直在等那次崩溃的查询，整轮结束不了（6 秒后由测试掐断）：%v", err)
	}
}

// 错误原文里的密码要先打码再截短，不能因为正好截在密码中间就漏出来。
func TestRound4ErrorTextMaskedBeforeCut(t *testing.T) {
	pad := strings.Repeat("x", 250) + " "
	for name, c := range map[string][2]string{
		"连接串": {pad + "postgres://soa:SuperSecretPassw0rd-SuperSecretPassw0rd@db01:5432/x", "SuperSecret"},
		"私钥":  {"load key: -----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBg" + strings.Repeat("kqhkiG9w0", 60) + "\n-----END PRIVATE KEY-----", "MIIEvQIBADANBg"},
		"令牌":  {pad + strings.Repeat("y", 30) + " sk-abcdefghijklmnopqrstuvwxyz0123456789", "sk-abcdefgh"},
	} {
		in := teamInput(newScript(func(_ string, n int, input []*schema.Message) *schema.Message {
			if n == 1 {
				return call("m1", tc("bad", `{}`))
			}
			if got := input[len(input)-1].Content; strings.Contains(got, c[1]) {
				t.Errorf("%s：交给模型的错误原文里有没打码的：%s", name, got)
			}
			return say("好")
		}), newHostTool(), nil)
		in.Tools.Tools = append(in.Tools.Tools, &errTool{errors.New(c[0])})
		if _, err := NewRunner(nil, true).Run(context.Background(), in, (&sinkLog{}).sink); err != nil {
			t.Fatal(err)
		}
	}
}

type errTool struct{ err error }

func (*errTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "bad", Desc: "x"}, nil
}
func (t *errTool) InvokableRun(context.Context, string, ...tool.Option) (string, error) {
	return "", t.err
}

// httpTool 真的发一次 HTTP 查询，失败时和 query_prometheus 一样把错误记进证据。
type httpTool struct {
	url string
	rec *evidence.Recorder
}

func (*httpTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: "slow_query", Desc: "慢查询"}, nil
}

func (t *httpTool) InvokableRun(ctx context.Context, _ string, _ ...tool.Option) (string, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, t.url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	item := evidence.Evidence{Kind: evidence.KindPrometheus, Title: "慢查询", Status: evidence.StatusOK}
	if err != nil {
		item.Status, item.Error, item.Summary = evidence.StatusError, err.Error(), "查询未完成："+err.Error()
	}
	saved := t.rec.Add(item)
	return jsonText(tools.Output{EvidenceIDs: []string{saved.ID}, Status: string(saved.Status), Summary: saved.Summary}), nil
}

// 到上限停下时，子 Agent 正在进行的查询被取消。对话服务靠错误里的 context canceled 认出它、换成
// “到上限停下时这次查询还没完成”（chat.markCanceled），来源里才不会像出了故障。
func TestRound4StoppedQueryStillLooksCanceled(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	ht := newHostTool()
	m := newScript(func(role string, n int, _ []*schema.Message) *schema.Message {
		if role != "main" {
			return call(role, tc("slow_query", `{}`))
		}
		if n == 1 {
			return call("m1", tc(NameDispatchAgent, `{"title":"查 db01","goal":"g","tools":["slow_query"]}`))
		}
		time.Sleep(200 * time.Millisecond)
		return call("m2", tc("check_host", `{"host":"db01"}`))
	})
	in := teamInput(m, ht, nil)
	in.Limits.MaxIterations = 2
	in.Tools.Tools = append(in.Tools.Tools, &httpTool{url: srv.URL, rec: ht.recorder})
	if _, err := NewRunner(nil, true).Run(context.Background(), in, (&sinkLog{}).sink); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range ht.recorder.All() {
		if e.Status == evidence.StatusError {
			found = true
			t.Logf("证据里的错误：%s", e.Error)
			if !strings.Contains(e.Error, context.Canceled.Error()) {
				t.Errorf("chat.markCanceled 认不出这是被取消的，来源里会照原样显示成查询失败：%s", e.Error)
			}
		}
	}
	if !found {
		t.Fatal("测试前提：要有一次没查完的查询")
	}
}

// 到上限存进度、之后“接着查”时，主管要分得清：哪个是上一轮特意停掉的（例如用户说先不查），哪个是到上限才没查完、还要接着查的。
func TestRound4CheckpointTellsWhyStopped(t *testing.T) {
	m := newScript(func(role string, n int, _ []*schema.Message) *schema.Message {
		if role != "main" {
			return call(role, tc("slow_query", `{}`))
		}
		switch n {
		case 1:
			return call("m1", tc(NameDispatchAgent, `{"title":"查网络","goal":"g","tools":["slow_query"]}`))
		case 2:
			return call("m2", tc(NameDispatchAgent, `{"title":"查 db01","goal":"g","tools":["slow_query"]}`))
		case 3:
			return call("m3", tc(NameStopAgent, `{"agent":"A1","reason":"用户说先不查网络"}`))
		}
		return call("m4", tc("check_host", `{"host":"db01"}`))
	})
	in := teamInput(m, newHostTool(), nil)
	in.Limits.MaxIterations = 4
	in.Tools.Tools = append(in.Tools.Tools, &slowQueryTool{})
	res, err := NewRunner(nil, true).Run(context.Background(), in, (&sinkLog{}).sink)
	if err != nil || res.Checkpoint == nil {
		t.Fatalf("测试前提：到步数上限要存进度：%v", err)
	}
	prompt := res.Checkpoint.prompt()
	var lines []string
	for _, l := range strings.Split(prompt, "\n") {
		if strings.Contains(l, "「查网络」") || strings.Contains(l, "「查 db01」") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("%v", lines)
	}
	t.Logf("续查时主管看到的：\n%s", strings.Join(lines, "\n"))
	if strings.ReplaceAll(lines[0], "查网络", "") == strings.ReplaceAll(lines[1], "查 db01", "") {
		t.Error("两个子 Agent 写得一模一样，主管看不出 db01 是到上限才没查完的")
	}
}

// 有人点停止时，主管正在进行的查询也一样（rc.18 就有的老问题：取消的原因是“已手动停止”，HTTP 客户端把它写进错误里）。
func TestRound4UserStopQueryStillLooksCanceled(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	ht := newHostTool()
	m := newScript(func(string, int, []*schema.Message) *schema.Message { return call("m1", tc("slow_query", `{}`)) })
	in := teamInput(m, ht, nil)
	in.Tools.Tools = append(in.Tools.Tools, &httpTool{url: srv.URL, rec: ht.recorder})
	ctx, cancel := context.WithCancelCause(context.Background())
	time.AfterFunc(200*time.Millisecond, func() { cancel(ErrStoppedByUser) })
	_, _ = NewRunner(nil, true).Run(ctx, in, (&sinkLog{}).sink)
	time.Sleep(100 * time.Millisecond)
	for _, e := range ht.recorder.All() {
		if !strings.Contains(e.Error, context.Canceled.Error()) {
			t.Errorf("chat.markCanceled 认不出：%s", e.Error)
		}
	}
}

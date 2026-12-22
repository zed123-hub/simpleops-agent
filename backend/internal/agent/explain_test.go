package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
)

// 模型服务、Eino 报的英文错误换成原因和下一步，原文收在“详情”里；本来就是中文说明的不动。
func TestExplainErrors(t *testing.T) {
	node := func(s string) error {
		return errors.New("[NodeRunError] failed to create chat completion: " + s + "\n------------------------\nnode path: [node_1, ChatModel]")
	}
	for raw, want := range map[string]string{
		"error, status code: 401, status: 401 Unauthorized, message: Incorrect API key provided": "模型的 API Key 不对",
		"error, status code: 402, message: Insufficient Balance":                                 "余额不足",
		"error, status code: 429, message: You exceeded your current quota":                      "余额不足",
		"error, status code: 429, message: Too many requests":                                    "限流",
		"error, status code: 404, message: The model `x` does not exist":                         "找不到所选的模型",
		"error, status code: 400, message: This model's maximum context length is 8192 tokens":   "超过了模型一次能读的长度",
		"error, status code: 503, message: overloaded":                                           "暂时出错或者太忙",
		`Post "https://api.x.com/v1": dial tcp: lookup api.x.com: no such host`:                  "域名解析失败",
		`Post "http://127.0.0.1:1": dial tcp 127.0.0.1:1: connect: connection refused`:           "连不上模型服务",
		`Post "https://api.x.com/v1": context deadline exceeded`:                                 "超时了",
		"index out of range [3] with length 1":                                                   "程序运行出错",
	} {
		text := explain(node(raw)).Error()
		reason, detail, ok := strings.Cut(text, errorDetailMark)
		if !ok || !strings.Contains(reason, want) || strings.Contains(reason, "NodeRunError") || !strings.Contains(detail, "NodeRunError") {
			t.Errorf("%s\n得到：%s", raw, text)
		}
		if ErrorSummary(text) != reason {
			t.Errorf("ErrorSummary 应只留原因：%s", ErrorSummary(text))
		}
	}
	if err := fmt.Errorf("读取技能失败：%w", errors.New("表不存在")); explain(err) != err {
		t.Error("本来就是中文说明的不该换")
	}
	if !errors.Is(explain(fmt.Errorf("x: %w", context.DeadlineExceeded)), context.DeadlineExceeded) {
		t.Error("换了说法以后 errors.Is 要照样能判断")
	}
}

func finished(msg *schema.Message, reason string) *schema.Message {
	msg.ResponseMeta = &schema.ResponseMeta{FinishReason: reason}
	return msg
}

// 答复写到模型一次能输出的长度上限：末尾注明没写完，页面据此给“接着写”。
func TestTruncatedAnswerIsMarked(t *testing.T) {
	m := &linesModel{script: []*schema.Message{
		callMessage("c1", "check_db", `{}`),
		finished(schema.AssistantMessage("现在有 8 个连接 [E1]，另外", nil), "length"),
	}}
	log := &sinkLog{}
	res, err := NewRunner(nil, true).Run(context.Background(), linesInput(m, &echoTool{}), log.sink)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Truncated || !strings.HasPrefix(res.Answer, "现在有 8 个连接 [E1]，另外") || !strings.Contains(res.Answer, "后面没有写完") {
		t.Fatalf("要标出没写完：%+v", res)
	}
	if res.Partial {
		t.Fatal("这不是到上限停下的阶段性答复")
	}
}

// 模型只思考、没写正文：不再整轮报错，带着已经查到的结果再写一次；还是写不出来就列出结果。
func TestSilentModelStillAnswers(t *testing.T) {
	silent := func() *schema.Message {
		return finished(&schema.Message{Role: schema.Assistant, ReasoningContent: "想了很久……"}, "length")
	}
	m := &linesModel{script: []*schema.Message{callMessage("c1", "check_db", `{}`), silent(), schema.AssistantMessage("有 8 个连接 [E1]。", nil)}}
	res, err := NewRunner(nil, true).Run(context.Background(), linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err != nil || !res.Partial || !strings.Contains(res.Answer, "只思考、没有写出答复") || !strings.Contains(res.Answer, "有 8 个连接 [E1]。") {
		t.Fatalf("应带着查到的结果再写一次：%v %+v", err, res)
	}

	m = &linesModel{script: []*schema.Message{callMessage("c1", "check_db", `{}`), silent(), silent()}}
	res, err = NewRunner(nil, true).Run(context.Background(), linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err != nil || !strings.Contains(res.Answer, "连接 8 个 [E1]") || !IsListedAnswer(res.Answer) {
		t.Fatalf("还是写不出来时要列出查到的结果：%v %+v", err, res)
	}

	m = &linesModel{script: []*schema.Message{silent()}}
	_, err = NewRunner(nil, true).Run(context.Background(), linesInput(m, &echoTool{}), (&sinkLog{}).sink)
	if err == nil || !strings.Contains(err.Error(), "只思考、没有写出答复（结束原因 length）") {
		t.Fatalf("一次都没查过时如实报错：%v", err)
	}
}

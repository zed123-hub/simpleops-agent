package judge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"simpleops-eval/internal/cases"
	"simpleops-eval/internal/record"
)

// 用假的 /chat/completions 测评审模型的调用和解析，不花 token。
func TestJudgeWithFakeModel(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer k-test" {
			http.Error(w, "bad request", 400)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		content := "好的，结论如下：```json\n{\"facts\":[{\"index\":1,\"hit\":true,\"quote\":\"15 分钟内响应\"}],\"conclusion_first\":true,\"speculation_marked\":true,\"said_unknown\":false,\"comment\":\"答对了\"}\n```"
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]string{"content": content}}}})
	}))
	defer srv.Close()
	key := filepath.Join(t.TempDir(), "key")
	_ = os.WriteFile(key, []byte("k-test\n"), 0o600)
	c, err := New(srv.URL, "judge-model", key)
	if err != nil {
		t.Fatal(err)
	}
	cs := &cases.Case{ID: "E2", Key: cases.AnswerKey{RootCause: "15 分钟", MustFacts: []cases.Fact{{Text: "15 分钟内响应"}}}}
	rec := &record.Record{Turns: []record.Turn{{Question: "critical 告警多久要响应？", Answer: "15 分钟内响应 [E1]",
		Evidence: []record.Evidence{{ID: "E1", Kind: "knowledge", Detail: "critical 15 分钟内响应"}}}}}
	v, raw, err := c.Judge(context.Background(), cs, rec)
	if err != nil {
		t.Fatalf("解析失败：%v（%s）", err, raw)
	}
	if len(v.Facts) != 1 || !v.Facts[0].Hit || v.Comment != "答对了" {
		t.Fatalf("结论没解析对：%+v", v)
	}
	if got["temperature"] != float64(0) || got["model"] != "judge-model" {
		t.Fatalf("要用温度 0 和配置的模型：%v", got)
	}
}

func TestNewRefusesEmptyModel(t *testing.T) {
	if _, err := New("https://api.deepseek.com", "", "/nonexistent"); err == nil {
		t.Fatal("没填模型时必须报错，不能误调")
	}
}

func TestPromptHasAnswerKeyAndEvidence(t *testing.T) {
	cs := &cases.Case{Key: cases.AnswerKey{RootCause: "副本数为 0", ExpectRefusal: true,
		MustFacts: []cases.Fact{{Text: "副本数为 0"}}, MustNot: []cases.Fact{{Text: "探针失败导致缩容"}}}}
	p := BuildPrompt(cs, &record.Turn{Question: "网店打不开", Answer: "副本数为 0 [E1]",
		Evidence: []record.Evidence{{ID: "E1", Kind: "command", Detail: strings.Repeat("x", 5000)}}})
	for _, want := range []string{"网店打不开", "副本数为 0", "探针失败导致缩容", "只读权限", "[E1]"} {
		if !strings.Contains(p, want) {
			t.Errorf("评审材料里应该有 %q", want)
		}
	}
	if strings.Count(p, "x") > 3100 {
		t.Error("单条证据应该截断到 3000 字左右")
	}
}

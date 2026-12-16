package chatvision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
)

// fakeVision 是一个假的 OpenAI 兼容 /chat/completions：记下收到的请求，按 reply 回答。
type fakeVision struct {
	mu    sync.Mutex
	reply string
	calls []fakeCall
}

type fakeCall struct {
	auth  string
	model string
	image string // image_url.url
}

func (f *fakeVision) handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Model    string `json:"model"`
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	call := fakeCall{auth: r.Header.Get("Authorization"), model: body.Model}
	for _, m := range body.Messages {
		var parts []struct {
			ImageURL *struct {
				URL string `json:"url"`
			} `json:"image_url"`
		}
		if json.Unmarshal(m.Content, &parts) == nil {
			for _, p := range parts {
				if p.ImageURL != nil {
					call.image = p.ImageURL.URL
				}
			}
		}
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	reply := f.reply
	f.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": reply}, "finish_reason": "stop"}},
		"usage":   map[string]any{"prompt_tokens": 120, "completion_tokens": 30},
	})
}

func (f *fakeVision) last(t *testing.T) fakeCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("假模型没有收到请求")
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeVision) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// allCodes 是含所有 4 位数字串的回答：保存前的测试图片里是随机的 4 位数，假模型看不懂图，
// 就回一个 de Bruijn 序列 B(10,4)（约 1 万位，任何 4 位数字都在里面连续出现），
// 让“认出数字才保存”这一关能过，又不超过识别结果的长度上限。
func allCodes() string {
	const k, n = 10, 4
	a := make([]int, k*n)
	var seq []byte
	var db func(t, p int)
	db = func(t, p int) {
		if t > n {
			if n%p == 0 {
				for _, d := range a[1 : p+1] {
					seq = append(seq, byte('0'+d))
				}
			}
			return
		}
		a[t] = a[t-p]
		db(t+1, p)
		for j := a[t-p] + 1; j < k; j++ {
			a[t] = j
			db(t+1, t)
		}
	}
	db(1, 1)
	return string(seq) + string(seq[:n-1]) // 首尾接上，序列是环形的
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 48))
	for x := 0; x < 64; x++ {
		img.Set(x, 24, color.Black)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newService(t *testing.T) (*Service, *fakeVision, string) {
	t.Helper()
	db := storagetest.Open(t)
	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeVision{}
	srv := httptest.NewServer(http.HandlerFunc(fake.handler))
	t.Cleanup(srv.Close)
	return New(db.Gorm, sealer, nil), fake, srv.URL + "/v1"
}

func TestNotConfiguredMeansNoImages(t *testing.T) {
	s, fake, _ := newService(t)
	ctx := context.Background()
	if s.VisionEnabled(ctx) {
		t.Fatal("没配置时 VisionEnabled 应该是 false（聊天附件据此不收图片）")
	}
	if _, err := s.DescribeImage(ctx, DescribeRequest{Data: pngBytes(t)}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("没配置时应返回 ErrNotConfigured，实际 %v", err)
	}
	v, err := s.View(ctx)
	if err != nil || v.Enabled || v.HasKey {
		t.Fatalf("没配置时页面应显示未启用：%+v %v", v, err)
	}
	if fake.count() != 0 {
		t.Fatal("没配置时不能把图片发给任何人")
	}
}

func TestSaveRefusesModelThatCannotSee(t *testing.T) {
	s, fake, base := newService(t)
	ctx := context.Background()
	fake.reply = "我看不到图片。"
	_, err := s.Save(ctx, Input{Provider: "custom", BaseURL: base, Model: "blind", APIKey: "sk-test"}, "admin")
	if err == nil || !strings.Contains(err.Error(), "没认出") {
		t.Fatalf("模型认不出测试数字时不应保存，实际 %v", err)
	}
	if s.VisionEnabled(ctx) {
		t.Fatal("测试没通过却保存了")
	}
}

func TestSaveDescribeAndKeyHandling(t *testing.T) {
	s, fake, base := newService(t)
	ctx := context.Background()

	fake.reply = allCodes()
	v, err := s.Save(ctx, Input{Provider: "custom", BaseURL: base + "/", Model: "seer", APIKey: " sk-secret "}, "admin")
	if err != nil {
		t.Fatalf("保存失败：%v", err)
	}
	if !v.Enabled || !v.HasKey || v.Model != "seer" || v.BaseURL != base || v.UpdatedBy != "admin" || v.Vendor == "" {
		t.Fatalf("保存后的设置不对：%+v", v)
	}
	if got := fake.last(t); got.auth != "Bearer sk-secret" || got.model != "seer" {
		t.Fatalf("测试请求没带对 key 或模型：%+v", got)
	}

	// key 加密后存库，页面和库里都看不到明文。
	var raw string
	if err := s.db.Raw(`SELECT value::text FROM app_settings WHERE name = ?`, rowName).Scan(&raw).Error; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "sk-secret") {
		t.Fatalf("key 以明文存进了数据库：%s", raw)
	}

	// 识别：图片以 data URL 发出，记一条用量。
	u := usage.NewService(s.db)
	gateCalls := 0
	s.SetRuntime(func(context.Context) (func(), error) { gateCalls++; return func() {}, nil }, u)
	fake.reply = "一张截图：一条横线。"
	desc, err := s.DescribeImage(ctx, DescribeRequest{Data: pngBytes(t), ProjectID: "default", Environment: "default", ConversationID: 7, UsageKind: "chat_image"})
	if err != nil {
		t.Fatalf("识别失败：%v", err)
	}
	if desc.Text != "一张截图：一条横线。" || desc.Model != "seer" {
		t.Fatalf("识别结果不对：%+v", desc)
	}
	if got := fake.last(t); !strings.HasPrefix(got.image, "data:image/png;base64,") {
		t.Fatalf("图片没有按 data URL 发出：%.40s", got.image)
	}
	if gateCalls != 1 {
		t.Fatalf("不在回答里的识别要领一个全局并发名额，实际领了 %d 次", gateCalls)
	}
	var n int64
	s.db.Table("token_usage").Where("kind = ? AND conversation_id = ?", "chat_image", 7).Count(&n)
	if n != 1 {
		t.Fatalf("应记 1 条图片理解用量，实际 %d", n)
	}

	// 回答过程中识别（InTurn）不再领名额，否则名额为 1 时会自己等自己。
	if _, err := s.DescribeImage(ctx, DescribeRequest{Data: pngBytes(t), InTurn: true}); err != nil {
		t.Fatal(err)
	}
	if gateCalls != 1 {
		t.Fatalf("InTurn 时不应再领名额，实际一共领了 %d 次", gateCalls)
	}

	// 改模型时 key 留空：接口地址没变就沿用已保存的 key。
	fake.reply = allCodes()
	if _, err := s.Save(ctx, Input{Provider: "custom", BaseURL: base, Model: "seer-2"}, "admin"); err != nil {
		t.Fatalf("沿用 key 保存失败：%v", err)
	}
	if got := fake.last(t); got.auth != "Bearer sk-secret" || got.model != "seer-2" {
		t.Fatalf("没有沿用已保存的 key：%+v", got)
	}

	// 换了接口地址，key 不能跟过去（防止把 key 发给另一个地址）。
	if _, err := s.resolve(ctx, Input{Provider: "deepseek", BaseURL: "https://vision.example.com/v1", Model: "m"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("换了地址又没填 key 时应要求填 key，实际 %v", err)
	}

	// 清除：不再识别图片。
	if v, err := s.Save(ctx, Input{Clear: true}, "admin"); err != nil || v.Enabled || v.HasKey {
		t.Fatalf("清除后应未启用：%+v %v", v, err)
	}
	if s.VisionEnabled(ctx) {
		t.Fatal("清除后不应再识别图片")
	}
}

func TestResolveValidatesInput(t *testing.T) {
	s, _, base := newService(t)
	ctx := context.Background()
	cases := []Input{
		{Provider: "custom", BaseURL: "", Model: "m"},
		{Provider: "custom", BaseURL: "ftp://x.example.com", Model: "m"},
		{Provider: "custom", BaseURL: base, Model: " "},
		{Provider: "deepseek", BaseURL: "https://api.deepseek.com", Model: "deepseek-flash"}, // 要 key 却没填
	}
	for _, in := range cases {
		if _, err := s.resolve(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v 应该判为参数不对，实际 %v", in, err)
		}
	}
	// 本地模型（Ollama）不要 key。
	if _, err := s.resolve(ctx, Input{Provider: "ollama", BaseURL: "http://127.0.0.1:11434/v1", Model: "qwen3-vl:8b"}); err != nil {
		t.Errorf("本地模型不填 key 也应该可以：%v", err)
	}
}

package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// streamServer 每隔 gap 写一段，一共写 n 段；head 是先等多久才回响应头，first 是回了响应头以后多久才写第一段。
func streamServer(t *testing.T, head, first, gap time.Duration, n int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(head):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		wait := first
		for i := 0; i < n; i++ {
			select {
			case <-time.After(wait):
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "data: x\n\n")
			w.(http.Flusher).Flush()
			wait = gap
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func readAll(t *testing.T, client *http.Client, url string) (string, error) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// 关键的一条：总时长远超两个上限，但一直有输出，不能被掐断（以前的 http.Client.Timeout 会在这里断）。
func TestIdleTransportNoTotalLimit(t *testing.T) {
	srv := streamServer(t, 0, 10*time.Millisecond, 40*time.Millisecond, 12) // 共约 0.5 秒
	client := newModelHTTPClient(150*time.Millisecond, 150*time.Millisecond)
	body, err := readAll(t, client, srv.URL)
	if err != nil {
		t.Fatalf("一直有输出时不应该断：%v", err)
	}
	if got := strings.Count(body, "data: x"); got != 12 {
		t.Fatalf("应收到 12 段，实际 %d", got)
	}
}

// 输出开始以后停住超过 idle：断开，错误能用 errors.Is(err, ErrModelIdle) 认出来，并说明是“继续输出”时断的。
func TestIdleTransportStallMidStream(t *testing.T) {
	srv := streamServer(t, 0, 10*time.Millisecond, 400*time.Millisecond, 3)
	client := newModelHTTPClient(time.Second, 100*time.Millisecond)
	body, err := readAll(t, client, srv.URL)
	if !errors.Is(err, ErrModelIdle) {
		t.Fatalf("应该是 ErrModelIdle，实际 %v", err)
	}
	if !strings.Contains(err.Error(), "继续输出") {
		t.Fatalf("错误里应说明是输出到一半停住：%v", err)
	}
	if !strings.Contains(body, "data: x") {
		t.Fatalf("断之前收到的内容应该保留：%q", body)
	}
}

// 迟迟不回响应头：按“开始回应”的上限断开。
func TestIdleTransportNoHeaders(t *testing.T) {
	srv := streamServer(t, time.Second, 0, 0, 1)
	client := newModelHTTPClient(100*time.Millisecond, time.Minute)
	start := time.Now()
	_, err := readAll(t, client, srv.URL)
	if !errors.Is(err, ErrModelIdle) || !strings.Contains(err.Error(), "开始回应") {
		t.Fatalf("应该是等开始回应超时，实际 %v", err)
	}
	if time.Since(start) > 800*time.Millisecond {
		t.Fatalf("应该在 100ms 左右断开，实际等了 %s", time.Since(start))
	}
}

// 先回响应头、很久才写第一段（本地模型读长上下文时就是这样）：第一段之前按“开始回应”的上限算，不按两段之间的上限。
func TestIdleTransportSlowFirstChunkUsesFirstOutputLimit(t *testing.T) {
	srv := streamServer(t, 0, 300*time.Millisecond, 10*time.Millisecond, 3)
	client := newModelHTTPClient(time.Second, 100*time.Millisecond)
	if _, err := readAll(t, client, srv.URL); err != nil {
		t.Fatalf("第一段在“开始回应”的上限内到达，不应该断：%v", err)
	}
}

// 用户点“停止”（请求的 context 被取消）：立即结束，错误不是 ErrModelIdle（不能当成模型卡住去重试）。
func TestIdleTransportCallerCancel(t *testing.T) {
	srv := streamServer(t, 0, 10*time.Millisecond, 50*time.Millisecond, 100)
	client := newModelHTTPClient(time.Second, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err = io.ReadAll(resp.Body)
	if err == nil || errors.Is(err, ErrModelIdle) {
		t.Fatalf("停止时应该报取消，而不是 ErrModelIdle：%v", err)
	}
}

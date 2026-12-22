package jobs

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

func TestEnqueueDedupesAndClaimIsExclusive(t *testing.T) {
	db := storagetest.Gorm(t)
	q := NewPGQueue(db)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if err := q.Enqueue(ctx, "demo.task", map[string]int{"n": i}, Dedupe("obj-1")); err != nil {
			t.Fatal(err)
		}
	}
	q.Enqueue(ctx, "demo.task", map[string]int{"n": 9}, Dedupe("obj-2"))
	var queued int64
	db.Raw(`SELECT count(*) FROM jobs WHERE status = 'queued'`).Scan(&queued)
	if queued != 2 {
		t.Fatalf("同一对象排队中应该只有一个，实际排队 %d 个", queued)
	}

	first, err := q.Claim(ctx, []string{"demo.task"}, "w1")
	if err != nil || first == nil {
		t.Fatalf("应该取到任务: %v", err)
	}
	second, _ := q.Claim(ctx, []string{"demo.task"}, "w2")
	if second == nil || second.ID == first.ID {
		t.Fatal("两个实例不应取到同一个任务")
	}
	third, _ := q.Claim(ctx, []string{"demo.task"}, "w3")
	if third != nil {
		t.Fatal("没有任务时应返回 nil")
	}
	// 执行中的对象可以再排一个（执行完要再做一次的情况，例如文档又改了）。
	if err := q.Enqueue(ctx, "demo.task", map[string]int{"n": 1}, Dedupe("obj-1")); err != nil {
		t.Fatal(err)
	}
	var payload struct{ N int }
	first.Decode(&payload)
	if payload.N != 0 {
		t.Fatalf("任务参数不对: %+v", payload)
	}
}

func TestFailRetriesThenGivesUp(t *testing.T) {
	db := storagetest.Gorm(t)
	q := NewPGQueue(db)
	ctx := context.Background()
	q.Enqueue(ctx, "demo.flaky", nil, MaxAttempts(2))

	job, _ := q.Claim(ctx, []string{"demo.flaky"}, "w")
	q.Fail(ctx, job.ID, errors.New("第一次失败"))
	var status string
	db.Raw(`SELECT status FROM jobs WHERE id = ?`, job.ID).Scan(&status)
	if status != StatusQueued {
		t.Fatalf("还有重试次数时应重新排队，实际 %s", status)
	}
	// 退避期间取不到。
	if again, _ := q.Claim(ctx, []string{"demo.flaky"}, "w"); again != nil {
		t.Fatal("退避期间不应被取走")
	}
	db.Exec(`UPDATE jobs SET run_after = now() WHERE id = ?`, job.ID)
	job, _ = q.Claim(ctx, []string{"demo.flaky"}, "w")
	q.Fail(ctx, job.ID, errors.New("第二次失败"))
	var lastError string
	db.Raw(`SELECT status, last_error FROM jobs WHERE id = ?`, job.ID).Row().Scan(&status, &lastError)
	if status != StatusFailed || lastError != "第二次失败" {
		t.Fatalf("超过次数应标记失败: %s %s", status, lastError)
	}
}

func TestExpiredLeaseIsTakenOver(t *testing.T) {
	db := storagetest.Gorm(t)
	q := NewPGQueue(db)
	q.Lease = time.Second
	ctx := context.Background()
	q.Enqueue(ctx, "demo.long", nil)
	job, _ := q.Claim(ctx, []string{"demo.long"}, "crashed")
	db.Exec(`UPDATE jobs SET locked_at = now() - interval '1 minute' WHERE id = ?`, job.ID)
	again, _ := q.Claim(ctx, []string{"demo.long"}, "w2")
	if again == nil || again.ID != job.ID || again.Attempts != 2 {
		t.Fatalf("租约过期的任务应被接手: %+v", again)
	}
}

// Active：排队中、执行中的算还在，做完的、没排过的不算。
func TestActive(t *testing.T) {
	q := NewPGQueue(storagetest.Gorm(t))
	ctx := context.Background()
	check := func(when string, want bool) {
		t.Helper()
		if got, err := q.Active(ctx, "demo.task", "obj-1"); err != nil || got != want {
			t.Fatalf("%s：应为 %v，得到 %v %v", when, want, got, err)
		}
	}
	check("没排过", false)
	if err := q.Enqueue(ctx, "demo.task", nil, Dedupe("obj-1"), Delay(time.Hour)); err != nil {
		t.Fatal(err)
	}
	check("排队中（延后执行）", true)
	q.db.Exec(`UPDATE jobs SET run_after = now()`)
	job, err := q.Claim(ctx, []string{"demo.task"}, "w1")
	if err != nil || job == nil {
		t.Fatal(err)
	}
	check("执行中", true)
	if err := q.Complete(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	check("做完了", false)
}

func TestWorkerRunsHandlers(t *testing.T) {
	db := storagetest.Gorm(t)
	q := NewPGQueue(db)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var ran atomic.Int32
	w := &Worker{Name: "测试", Queue: q, Poll: 50 * time.Millisecond, Handlers: map[string]Handler{
		"demo.ok":   func(ctx context.Context, job *Job) error { ran.Add(1); return nil },
		"demo.gone": func(ctx context.Context, job *Job) error { return Permanent(errors.New("对象已删除")) },
		"demo.boom": func(ctx context.Context, job *Job) error { panic("出错了") },
	}}
	w.Start(ctx)
	q.Enqueue(ctx, "demo.ok", nil)
	q.Enqueue(ctx, "demo.gone", nil)
	q.Enqueue(ctx, "demo.boom", nil, MaxAttempts(1))
	w.Wake()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var open int64
		db.Raw(`SELECT count(*) FROM jobs WHERE status IN ('queued', 'running')`).Scan(&open)
		if open == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ran.Load() != 1 {
		t.Fatalf("demo.ok 应执行一次，实际 %d", ran.Load())
	}
	var failed int64
	db.Raw(`SELECT count(*) FROM jobs WHERE status = 'failed'`).Scan(&failed)
	if failed != 2 {
		t.Fatalf("不必重试的失败和 panic 都应标记失败，实际 %d 个", failed)
	}
}

// 任务做完了、结果却没写进库（例如数据库断了一下）：要在日志里留下记录。
// 这时任务还是“执行中”，租约到期会再执行一次，没有这条日志就查不出为什么重复。
func TestUnsavedResultIsLogged(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	for _, result := range []error{nil, errors.New("模型没有回应"), Permanent(errors.New("对象已删除"))} {
		logs.Reset()
		w := &Worker{Name: "测试", Queue: brokenQueue{}, Handlers: map[string]Handler{
			"demo": func(context.Context, *Job) error { return result },
		}}
		w.runOne(context.Background(), []string{"demo"}, "w1")
		if !strings.Contains(logs.String(), "没写进数据库") || !strings.Contains(logs.String(), "数据库断了") {
			t.Errorf("任务结果是 %v 时应记下没写进库的原因，日志：%s", result, logs.String())
		}
	}
}

// brokenQueue 能取到任务，但结果写不进库。
type brokenQueue struct{}

var errBroken = errors.New("数据库断了")

func (brokenQueue) Enqueue(context.Context, string, any, ...Option) error { return errBroken }
func (brokenQueue) Claim(context.Context, []string, string) (*Job, error) {
	return &Job{ID: 7, Kind: "demo", Attempts: 1}, nil
}
func (brokenQueue) Complete(context.Context, int64) error       { return errBroken }
func (brokenQueue) Fail(context.Context, int64, error) error    { return errBroken }
func (brokenQueue) Abandon(context.Context, int64, error) error { return errBroken }
func (brokenQueue) Active(context.Context, string, string) (bool, error) {
	return false, errBroken
}

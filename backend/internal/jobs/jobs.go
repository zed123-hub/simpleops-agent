// Package jobs 是后台任务队列：要排队慢慢做的事（告警自动调查、知识库建索引、定期清理）都放进来。
//
// 现在用 PostgreSQL 的 jobs 表实现（不需要另装 Redis 或消息队列）：
//   - 取任务用 SELECT … FOR UPDATE SKIP LOCKED，多个实例同时取也不会取到同一个；
//   - 同一种任务的同一个对象（dedupe_key）排队中最多一个，重复排队会被合并；
//   - 执行中的任务有租约，实例崩了，超过租约后别的实例会接手；
//   - 失败按次数退避重试，超过上限标记失败，原因留在 last_error 里。
//
// 业务代码只依赖 Queue 接口，以后真要换成消息队列，只换实现。
package jobs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/background"
)

// Job 是一条任务。
type Job struct {
	ID          int64     `json:"id"`
	Kind        string    `json:"kind"`
	Payload     []byte    `json:"-"`
	DedupeKey   string    `json:"dedupe_key"`
	Status      string    `json:"status"`
	Attempts    int       `json:"attempts"`
	MaxAttempts int       `json:"max_attempts"`
	LastError   string    `json:"last_error"`
	CreatedAt   time.Time `json:"created_at"`
}

// Decode 把任务参数解析到 v。
func (j *Job) Decode(v any) error { return json.Unmarshal(j.Payload, v) }

// 任务状态。
const (
	StatusQueued  = "queued"
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
)

// Queue 是任务队列的接口。
type Queue interface {
	// Enqueue 排一个任务。dedupe 不为空时，同一种任务里已经有相同 dedupe 在排队，就不再重复排。
	Enqueue(ctx context.Context, kind string, payload any, opts ...Option) error
	// Claim 取一个可以执行的任务（没有时返回 nil, nil），取到后由调用方执行，再调 Complete 或 Fail。
	Claim(ctx context.Context, kinds []string, worker string) (*Job, error)
	// Complete 标记任务完成。
	Complete(ctx context.Context, id int64) error
	// Fail 记录失败：还有重试次数就按退避时间重新排队，否则标记为失败。
	Fail(ctx context.Context, id int64, cause error) error
	// Abandon 标记失败且不再重试（例如要处理的对象已经被删除）。
	Abandon(ctx context.Context, id int64, cause error) error
	// Active 返回某个对象（Dedupe 键）的任务还在不在排队或执行。业务记录写着“排队中”、队列里却没有它时，说明排队那一刻服务断了。
	Active(ctx context.Context, kind, dedupe string) (bool, error)
}

// Option 是排队时的可选设置。
type Option func(*enqueueOptions)

type enqueueOptions struct {
	dedupe      string
	maxAttempts int
	delay       time.Duration
}

// Dedupe 设置去重键，例如故障 ID、文档版本 ID。
func Dedupe(key string) Option { return func(o *enqueueOptions) { o.dedupe = key } }

// MaxAttempts 设置最多尝试几次（默认 3）。
func MaxAttempts(n int) Option { return func(o *enqueueOptions) { o.maxAttempts = n } }

// Delay 让任务过一段时间再执行。
func Delay(d time.Duration) Option { return func(o *enqueueOptions) { o.delay = d } }

// PGQueue 是基于 PostgreSQL jobs 表的实现。
type PGQueue struct {
	db *gorm.DB
	// Lease 是租约时长：执行中的任务超过这个时间没完成，视为执行它的实例已经崩了，可以被别人接手。
	// 要比最长的任务（例如故障调查的超时时间）长。
	Lease time.Duration
}

// NewPGQueue 创建队列。
func NewPGQueue(db *gorm.DB) *PGQueue { return &PGQueue{db: db, Lease: 30 * time.Minute} }

var _ Queue = (*PGQueue)(nil)

// Enqueue 排一个任务。
func (q *PGQueue) Enqueue(ctx context.Context, kind string, payload any, opts ...Option) error {
	o := enqueueOptions{maxAttempts: 3}
	for _, opt := range opts {
		opt(&o)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("任务参数无法序列化: %w", err)
	}
	// 去重靠部分唯一索引 jobs_dedupe：冲突时什么都不做（已经有一个在排队）。
	return q.db.WithContext(ctx).Exec(`
		INSERT INTO jobs (kind, payload, dedupe_key, max_attempts, run_after)
		VALUES (?, ?::jsonb, ?, ?, now() + make_interval(secs => ?))
		ON CONFLICT (kind, dedupe_key) WHERE dedupe_key <> '' AND status = 'queued' DO NOTHING`,
		kind, string(body), o.dedupe, o.maxAttempts, o.delay.Seconds()).Error
}

// Claim 取一个任务：排队中且到了执行时间的，或者执行中但租约已过期的。
func (q *PGQueue) Claim(ctx context.Context, kinds []string, worker string) (*Job, error) {
	var job Job
	err := q.db.WithContext(ctx).Raw(`
		UPDATE jobs SET status = 'running', locked_by = ?, locked_at = now(), attempts = attempts + 1, updated_at = now()
		WHERE id = (
			SELECT id FROM jobs
			WHERE kind IN ? AND (
				(status = 'queued' AND run_after <= now()) OR
				(status = 'running' AND locked_at < now() - make_interval(secs => ?))
			)
			ORDER BY run_after, id
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING id, kind, payload, dedupe_key, status, attempts, max_attempts, last_error, created_at`,
		worker, kinds, q.Lease.Seconds()).Scan(&job).Error
	if err != nil {
		return nil, err
	}
	if job.ID == 0 {
		return nil, nil
	}
	return &job, nil
}

// Complete 标记任务完成。
func (q *PGQueue) Complete(ctx context.Context, id int64) error {
	return q.db.WithContext(ctx).Exec(`
		UPDATE jobs SET status = 'done', finished_at = now(), updated_at = now(), last_error = '' WHERE id = ?`, id).Error
}

// Fail 记录失败并决定是否重试：第 n 次失败后等 n² × 30 秒再试。
func (q *PGQueue) Fail(ctx context.Context, id int64, cause error) error {
	msg := "未知错误"
	if cause != nil {
		msg = cause.Error()
	}
	return q.db.WithContext(ctx).Exec(`
		UPDATE jobs SET
			status      = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'queued' END,
			finished_at = CASE WHEN attempts >= max_attempts THEN now() END,
			run_after   = now() + make_interval(secs => attempts * attempts * 30),
			last_error  = ?, locked_by = '', updated_at = now()
		WHERE id = ?`, truncate(msg, 2000), id).Error
}

// Abandon 标记失败且不再重试。
func (q *PGQueue) Abandon(ctx context.Context, id int64, cause error) error {
	return q.db.WithContext(ctx).Exec(`
		UPDATE jobs SET status = 'failed', finished_at = now(), last_error = ?, locked_by = '', updated_at = now() WHERE id = ?`,
		truncate(cause.Error(), 2000), id).Error
}

// Active 返回某个对象的任务还在不在排队或执行。
func (q *PGQueue) Active(ctx context.Context, kind, dedupe string) (bool, error) {
	var active bool
	err := q.db.WithContext(ctx).Raw(`
		SELECT EXISTS (SELECT 1 FROM jobs WHERE kind = ? AND dedupe_key = ? AND status IN ('queued', 'running'))`,
		kind, dedupe).Scan(&active).Error
	return active, err
}

// Cleanup 删除一段时间以前已经结束（完成或失败）的任务，定期清理时调用。
func (q *PGQueue) Cleanup(ctx context.Context, olderThan time.Duration) (int64, error) {
	res := q.db.WithContext(ctx).Exec(`DELETE FROM jobs WHERE status IN ('done', 'failed') AND finished_at < now() - make_interval(secs => ?)`,
		olderThan.Seconds())
	return res.RowsAffected, res.Error
}

// Handler 执行一种任务。返回错误表示失败（会按规则重试）；返回 Permanent(err) 表示不必重试。
type Handler func(ctx context.Context, job *Job) error

// permanentError 包装“重试也没用”的错误，例如对象已经被删除。
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent 标记一个不必重试的错误。
func Permanent(err error) error { return permanentError{err} }

// Worker 在后台不停地取任务、执行。一个 Worker 一次只执行一个任务：
// 默认按小机器来，故障调查、建索引都一个一个来。需要并行时多建几个 Worker。
type Worker struct {
	Name     string             // 日志里显示的名字，例如“故障调查”
	Queue    Queue              // 从哪个队列取
	Handlers map[string]Handler // 任务种类 → 处理函数
	Poll     time.Duration      // 没有任务时多久再看一次（默认 2 秒）
	wake     chan struct{}
	once     sync.Once
}

// Wake 让 Worker 立刻去取任务（刚排了任务时调用，不用等下一次轮询）。
func (w *Worker) Wake() {
	w.init()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *Worker) init() { w.once.Do(func() { w.wake = make(chan struct{}, 1) }) }

// Start 在后台运行，直到 ctx 取消。
func (w *Worker) Start(ctx context.Context) {
	w.init()
	if w.Poll <= 0 {
		w.Poll = 2 * time.Second
	}
	kinds := make([]string, 0, len(w.Handlers))
	for kind := range w.Handlers {
		kinds = append(kinds, kind)
	}
	workerID := LocalWorkerPrefix() + w.Name

	// 登记成后台工作：服务停止时等手上这个任务收好尾（例如把运行记录记成中断）再关数据库。
	background.Go(ctx, "后台处理器："+w.Name, func() {
		for {
			// 有任务就一直做，做完了再等。
			for ctx.Err() == nil && w.runOne(ctx, kinds, workerID) {
			}
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
			case <-time.After(w.Poll):
			}
		}
	})
}

// runOne 取一个任务并执行，返回是否取到了任务。
func (w *Worker) runOne(ctx context.Context, kinds []string, workerID string) bool {
	job, err := w.Queue.Claim(ctx, kinds, workerID)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("后台任务（%s）：取任务失败：%v", w.Name, err)
		}
		return false
	}
	if job == nil {
		return false
	}
	err = w.safeRun(ctx, job)
	// 服务正在停止：不记失败，留给下次启动（租约过期后）重新执行。
	if ctx.Err() != nil {
		return false
	}
	done := context.WithoutCancel(ctx)
	var markErr error
	switch {
	case err == nil:
		markErr = w.Queue.Complete(done, job.ID)
	case errors.As(err, new(permanentError)):
		log.Printf("后台任务 #%d（%s）失败，不再重试：%v", job.ID, job.Kind, err)
		markErr = w.Queue.Abandon(done, job.ID, err)
	default:
		log.Printf("后台任务 #%d（%s）第 %d 次失败：%v", job.ID, job.Kind, job.Attempts, err)
		markErr = w.Queue.Fail(done, job.ID, err)
	}
	// 结果没写进库时，任务还是“执行中”，租约到期后会被再执行一次：留下记录，重复执行时查得到原因。
	if markErr != nil {
		log.Printf("后台任务 #%d（%s）的结果没写进数据库，租约到期后可能会再执行一次：%v", job.ID, job.Kind, markErr)
	}
	return true
}

// safeRun 执行任务，处理函数 panic 时当作失败，不让整个 Worker 停掉。
func (w *Worker) safeRun(ctx context.Context, job *Job) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("处理函数出错（panic）: %v", r)
		}
	}()
	handler := w.Handlers[job.Kind]
	if handler == nil {
		return Permanent(fmt.Errorf("没有处理 %s 的函数", job.Kind))
	}
	return handler(ctx, job)
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// processTag 区分同一个进程号的前后两次运行（更换数据库地址后服务原地重新执行自己，进程号不变）。
var processTag = func() string {
	b := make([]byte, 3)
	rand.Read(b)
	return hex.EncodeToString(b)
}()

// LocalWorkerPrefix 是本次运行的后台处理器名字前缀“主机/进程号-随机串/”，任务表 locked_by 里记的就是它加处理器名。
func LocalWorkerPrefix() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s/%d-%s/", host, os.Getpid(), processTag)
}

// RunningHere 数一下本次运行的处理器正在执行的任务（更换数据库地址前等它们做完）。
func (q *PGQueue) RunningHere(ctx context.Context) (int, error) {
	var n int
	err := q.db.WithContext(ctx).Raw(`SELECT count(*) FROM jobs WHERE status = 'running' AND locked_by LIKE ?`,
		strings.ReplaceAll(LocalWorkerPrefix(), "_", `\_`)+"%").Scan(&n).Error
	return n, err
}

// HoldableQueue 给队列加一个“暂停取新任务”的开关：Hold() 为 true 时 Claim 不取任务（排任务、完成、失败照常）。
// 更换数据库地址时用（dbswitch）：等正在执行的任务做完，不再开始新的，然后重启。
type HoldableQueue struct {
	*PGQueue
	Hold func() bool
}

// Claim 暂停时不取任务。
func (q *HoldableQueue) Claim(ctx context.Context, kinds []string, worker string) (*Job, error) {
	if q.Hold != nil && q.Hold() {
		return nil, nil
	}
	return q.PGQueue.Claim(ctx, kinds, worker)
}

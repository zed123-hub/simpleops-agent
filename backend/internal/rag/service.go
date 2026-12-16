package rag

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/filestore"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// 业务错误。接口层按它们决定 HTTP 状态码（不存在 404、冲突 409、其余 400），
// 错误文字直接给页面显示，所以都写成用户看得懂的中文。
var (
	ErrFolderNotFound   = errors.New("目录不存在")
	ErrDocumentNotFound = errors.New("文档不存在")
	ErrVersionNotFound  = errors.New("版本不存在")
	ErrNameTaken        = errors.New("同一个目录下已经有这个名字")
	ErrInvalid          = errors.New("参数不对")
)

// Options 是创建知识库服务需要的依赖。
type Options struct {
	DB     *gorm.DB
	Queue  jobs.Queue        // 建索引、换向量模型、定期清理都走任务表
	Sealer *secretbox.Sealer // 加密向量模型和重排模型的 key（和对话模型共用 secret.key）
	// Features 由启动自检按 pgvector 版本决定（见 storage.Report.Features）。
	Features storage.Features
	// Files 保存上传的原件；为空时用 DB 新建一个。
	Files  *filestore.Store
	Logger *slog.Logger
}

// Service 是知识库服务：目录、文档、版本、索引、检索、设置、评估都挂在它上面，
// 按功能分在不同文件里（folders.go、documents.go、indexer.go、search.go、settings.go、eval.go）。
type Service struct {
	db       *gorm.DB
	queue    jobs.Queue
	sealer   *secretbox.Sealer
	features storage.Features
	files    *filestore.Store
	log      *slog.Logger
	// wake 在排了新任务后叫醒后台任务处理器，不用等下一次轮询（可以为空）。
	wake func()
	// visionRT 是图片理解要用的并发名额、用量记录和它自己的处理器（images.go）。
	visionRT VisionRuntime
	// now 返回当前时间，测试时可以替换。
	now func() time.Time
}

// NewService 创建知识库服务。
func NewService(opts Options) *Service {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	files := opts.Files
	if files == nil {
		files = filestore.New(opts.DB, filestore.KBVersions)
	}
	return &Service{
		db:       opts.DB,
		files:    files,
		queue:    opts.Queue,
		sealer:   opts.Sealer,
		features: opts.Features,
		log:      logger,
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// SetWake 设置“有新任务”时的回调，一般是后台任务处理器的 Wake。
func (s *Service) SetWake(wake func()) { s.wake = wake }

// enqueue 排一个后台任务并叫醒处理器。
func (s *Service) enqueue(ctx context.Context, kind string, payload any, opts ...jobs.Option) error {
	if err := s.queue.Enqueue(ctx, kind, payload, opts...); err != nil {
		return err
	}
	if s.wake != nil {
		s.wake()
	}
	return nil
}

// mustJSON 把设置写成 JSON 文字（存 jsonb 列）。这里的类型都是普通结构体，不会序列化失败。
func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

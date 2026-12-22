package llm

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// ErrNotFound 表示模型配置不存在。
var ErrNotFound = errors.New("模型不存在")

// ErrNeedDefault 表示要删的是默认模型，还没选删除后用哪个当默认。
var ErrNeedDefault = errors.New("这是默认模型，先选好删除后用哪个当默认模型")

// active 是一个已经创建好客户端的模型（对应一条 model_profiles，或配置文件兜底）。
type active struct {
	id            uint // 0 表示配置文件兜底，不在数据库里
	name          string
	model         model.ToolCallingChatModel // 为 nil 表示用不了，原因见 err
	err           string
	provider      Provider
	baseURL       string
	modelID       string
	extraFields   map[string]any
	api           string // 空 = Chat Completions，APIResponses = OpenAI Responses 接口
	apiKey        string // 只在内存里，绝不返回给页面、不写日志
	keyFromConfig bool
	isDefault     bool
	isQuery       bool // 查询模型（见 profileRow.IsQuery）
	updatedAt     time.Time
	// contextWindow 是模型服务的上下文长度（token），0 表示不知道（云端大模型一般都够长，不用管）。
	// 本地模型测试连接时自动查，也可以在页面上手填；对话时据此缩小记忆和工具结果的预算。
	contextWindow int
}

// usable 表示这个模型现在能用。
func (a *active) usable() bool { return a != nil && a.model != nil }

// choice 转成 Agent 需要的 ModelChoice。a 为 nil（一个能用的模型都没有）时 Model 为空，Agent 会报错说明。
func (a *active) choice() agent.ModelChoice {
	if a == nil {
		return agent.ModelChoice{Name: "没有可用的模型"}
	}
	return agent.ModelChoice{
		ID: a.id, Name: displayName(a.name, a.provider, a.modelID),
		Provider: providerLabel(a.provider), Version: a.modelID, Model: a.model, ContextWindow: a.contextWindow,
		Local: a.provider.Local,
	}
}

// view 转成页面看的样子（不含 key）。
func (a *active) view() ProfileView {
	return ProfileView{
		ID: a.id, Name: a.name, DisplayName: displayName(a.name, a.provider, a.modelID),
		Provider: a.provider.ID, ProviderName: a.provider.Name, BaseURL: a.baseURL, Model: a.modelID,
		ExtraFields: a.extraFields, API: a.api, APIKeySet: a.apiKey != "", KeyFromConfig: a.keyFromConfig,
		IsDefault: a.isDefault, IsQuery: a.isQuery, Error: a.err, UpdatedAt: a.updatedAt, ContextWindow: a.contextWindow, Local: a.provider.Local,
	}
}

// Service 管理网页上配置的多个模型，并实现 agent.ModelSource（每轮对话开始时按会话选的模型取）。
type Service struct {
	db      *gorm.DB
	cfg     *config.Config
	sealer  *secretbox.Sealer
	timeout time.Duration // 等模型开始回应的上限（config model.timeout_seconds），见 stream_timeout.go
	idle    time.Duration // 输出开始以后两段输出之间的上限（config model.stream_idle_timeout_seconds）

	mu       sync.RWMutex
	profiles []*active // 按 ID 从小到大
	// fallback 只在“一个能用的模型都没有”时才有：用配置文件里的模型兜底，保证服务能启动。
	fallback *active

	// modelCatalog 是公开模型目录（models.dev）的缓存，获取模型列表时用，见 model_list.go。
	catalogOnce  sync.Once
	modelCatalog *modelCatalog
}

// NewService 读取模型配置并创建客户端。第一次启动（表为空）时导入配置文件里的模型。
// 个别模型读不出来（例如密钥文件丢了）不阻止启动：页面上标出原因，等人重新填 key。
func NewService(ctx context.Context, db *gorm.DB, cfg *config.Config) (*Service, error) {
	s := &Service{db: db, cfg: cfg, timeout: cfg.ModelTimeout(), idle: cfg.ModelStreamIdleTimeout()}
	seal, err := secretbox.New(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("准备 API Key 加密密钥失败: %w", err)
	}
	s.sealer = seal

	rows, err := s.loadRows(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		row, imported, err := s.importFirst(ctx)
		if err != nil {
			return nil, err
		}
		if imported {
			rows = []profileRow{row}
		}
	}

	for _, row := range rows {
		a := s.fromRow(ctx, row)
		if a.err != "" {
			log.Printf("警告：模型“%s”暂时用不了（%s），请在“设定 › 模型”里重新填写 key", a.view().DisplayName, a.err)
		}
		s.profiles = append(s.profiles, a)
	}
	s.ensureDefault(ctx)

	if s.firstUsable() == nil {
		// 新装还没填 key 时也要能启动：网页上的首次使用引导第 1 步就是接模型。
		// 配置文件里的模型也用不了时不兜底，提问时会说明“没有可用的模型”。
		if s.fallback, err = s.fromConfig(ctx); err != nil {
			s.fallback = nil
			log.Printf("提示：还没有能用的模型（%v），请在网页“设定 › 模型”或首次使用引导里添加", err)
		} else {
			log.Printf("警告：网页上配置的模型都用不了，暂时改用配置文件里的模型")
		}
	}
	return s, nil
}

// loadRows 读出全部模型配置。
func (s *Service) loadRows(ctx context.Context) ([]profileRow, error) {
	var rows []profileRow
	if err := s.db.WithContext(ctx).Order("id").Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("读取模型配置失败: %w", err)
	}
	return rows, nil
}

// importFirst 在表为空时把配置文件的 model 部分建成第一个模型。
// 读不到 key（新装还没填 key）时不导入，返回 imported=false：
// 模型列表保持为空，上手检查和首次使用引导显示“还没有配置模型”，而不是一个用不了的模型；
// 以后用 set-model-key.sh 写好 key 再重启，列表仍为空，就会导入。
func (s *Service) importFirst(ctx context.Context) (profileRow, bool, error) {
	var row profileRow
	mc := s.cfg.Model
	if mc.Provider == "demo" {
		row = profileRow{Provider: ProviderDemo, Model: "demo"}
	} else if _, err := secretref.Resolve(mc.APIKeyRef); err != nil {
		log.Printf("配置文件里的模型还没有 key（%v），先不导入；可以在网页上添加模型", err)
		return profileRow{}, false, nil
	} else {
		row = profileRow{Provider: providerByBaseURL(mc.BaseURL).ID, BaseURL: normalizeBaseURL(mc.BaseURL),
			Model: mc.Model, ExtraFields: mc.ExtraFields, KeyFromConfig: true}
	}
	row.IsDefault = true
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return profileRow{}, false, fmt.Errorf("保存模型配置失败: %w", err)
	}
	log.Printf("已把配置文件里的模型导入为第一个模型")
	return row, true, nil
}

// ensureDefault 在启动时发现没有默认模型的话，把第一个能用的设为默认。
// 默认模型只是暂时用不了（例如 key 读不出来）时不改动，Pick 会临时改用别的模型。
func (s *Service) ensureDefault(ctx context.Context) {
	s.mu.RLock()
	hasDefault, first := s.defaultProfile() != nil, s.firstUsable()
	s.mu.RUnlock()
	if hasDefault || first == nil {
		return
	}
	if err := s.markDefault(ctx, first.id); err != nil {
		log.Printf("警告：设置默认模型失败：%v", err)
	}
}

// ---- 给 Agent 和对话用 ----

// Pick 返回指定 ID 的模型；id 为 0、不存在或用不了时返回默认模型（实现 agent.ModelSource）。
// 返回的模型包了一层 adaptiveModel：对话中碰到已知的兼容限制会自动修好（见 compat.go）。
func (s *Service) Pick(id uint) agent.ModelChoice {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id != 0 {
		if a := s.find(id); a.usable() {
			return s.choiceOf(a)
		}
	}
	if d := s.defaultProfile(); d.usable() {
		return s.choiceOf(d)
	}
	if first := s.firstUsable(); first != nil {
		return s.choiceOf(first)
	}
	return s.choiceOf(s.fallback)
}

// choiceOf 转成 Agent 需要的 ModelChoice，真实模型外面包上 adaptiveModel（演示模型不用包）。
func (s *Service) choiceOf(a *active) agent.ModelChoice {
	choice := a.choice()
	if a.usable() && a.provider.ID != ProviderDemo {
		choice.Model = &adaptiveModel{svc: s, id: a.id, inner: a.model}
	}
	return choice
}

// QueryChoice 返回查询模型（查的过程用它，写结论用 answerID 那个模型），没设、用不了、或者就是 answerID 本身时
// 返回零值（Model 为 nil），这一轮只用一个模型。
func (s *Service) QueryChoice(answerID uint) agent.ModelChoice {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, a := range s.profiles {
		if a.isQuery && a.usable() && a.id != answerID {
			return s.choiceOf(a)
		}
	}
	return agent.ModelChoice{}
}

// SetQuery 把一个能用的模型设为查询模型（只能有一个）。
func (s *Service) SetQuery(ctx context.Context, id uint) error {
	if err := s.Usable(id); err != nil {
		return err
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&profileRow{}).Where("is_query = ?", true).Update("is_query", false).Error; err != nil {
			return err
		}
		return tx.Model(&profileRow{}).Where("id = ?", id).Update("is_query", true).Error
	})
	if err != nil {
		return fmt.Errorf("设置查询模型失败: %w", err)
	}
	s.mu.Lock()
	for _, a := range s.profiles {
		a.isQuery = a.id == id
	}
	s.mu.Unlock()
	return nil
}

// ClearQuery 取消查询模型：之后每一轮都只用一个模型（和以前一样）。
func (s *Service) ClearQuery(ctx context.Context) error {
	if err := s.db.WithContext(ctx).Model(&profileRow{}).Where("is_query = ?", true).Update("is_query", false).Error; err != nil {
		return fmt.Errorf("取消查询模型失败: %w", err)
	}
	s.mu.Lock()
	for _, a := range s.profiles {
		a.isQuery = false
	}
	s.mu.Unlock()
	return nil
}

// Usable 检查会话要选的模型是否存在、能用。
func (s *Service) Usable(id uint) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a := s.find(id)
	if a == nil {
		return ErrNotFound
	}
	if !a.usable() {
		return fmt.Errorf("这个模型现在用不了：%s", a.err)
	}
	return nil
}

// DefaultName 返回默认模型的显示名。
func (s *Service) DefaultName() string {
	return s.Pick(0).Name
}

// List 返回全部模型配置（不含 key）。
func (s *Service) List() []ProfileView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	views := make([]ProfileView, 0, len(s.profiles))
	for _, a := range s.profiles {
		views = append(views, a.view())
	}
	return views
}

// ---- 增删改 ----

// Create 新增一个模型：先真实调用一次确认能用，再保存。第一个模型、或 MakeDefault 时设为默认。
func (s *Service) Create(ctx context.Context, req Request) (ProfileView, error) {
	next, err := s.resolve(ctx, req, 0)
	if err != nil {
		return ProfileView{}, err
	}
	if err := s.checkWorks(ctx, next); err != nil {
		return ProfileView{}, err
	}
	row, err := s.toRow(next)
	if err != nil {
		return ProfileView{}, err
	}
	if err := s.db.WithContext(ctx).Create(&row).Error; err != nil {
		return ProfileView{}, fmt.Errorf("保存模型失败: %w", err)
	}
	next.id, next.updatedAt = row.ID, row.UpdatedAt

	s.mu.Lock()
	s.profiles = append(s.profiles, next)
	s.fallback = nil // 有能用的模型了，不再需要兜底
	makeDefault := req.MakeDefault || s.defaultProfile() == nil
	s.mu.Unlock()
	if makeDefault {
		if err := s.markDefault(ctx, row.ID); err != nil {
			return ProfileView{}, err
		}
	}
	log.Printf("已新增模型 %s（%s）", next.view().DisplayName, next.baseURL)
	return s.viewOf(row.ID)
}

// Update 修改一个模型：同样先测试，通过后保存并立即生效（下一次提问就用新设置）。
func (s *Service) Update(ctx context.Context, id uint, req Request) (ProfileView, error) {
	s.mu.RLock()
	old := s.find(id)
	s.mu.RUnlock()
	if old == nil {
		return ProfileView{}, ErrNotFound
	}
	next, err := s.resolve(ctx, req, id)
	if err != nil {
		return ProfileView{}, err
	}
	if err := s.checkWorks(ctx, next); err != nil {
		return ProfileView{}, err
	}
	row, err := s.toRow(next)
	if err != nil {
		return ProfileView{}, err
	}
	row.ID, row.IsDefault, row.IsQuery = id, old.isDefault, old.isQuery
	// Select("*")：把清空的字段（例如名称、密文）也写回去；Omit 保留创建时间。
	if err := s.db.WithContext(ctx).Model(&row).Select("*").Omit("created_at").Updates(&row).Error; err != nil {
		return ProfileView{}, fmt.Errorf("保存模型失败: %w", err)
	}
	next.id, next.isDefault, next.isQuery, next.updatedAt = id, old.isDefault, old.isQuery, time.Now()

	s.mu.Lock()
	for i, a := range s.profiles {
		if a.id == id {
			s.profiles[i] = next
		}
	}
	s.fallback = nil
	s.mu.Unlock()
	log.Printf("已修改模型 %s（%s）", next.view().DisplayName, next.baseURL)
	return s.viewOf(id)
}

// Delete 删除一个模型。至少要留一个能用的模型。选了这个模型的会话之后自动改用默认模型（由调用方清掉会话上的选择）。
//
// 删的是默认模型时，newDefault 是删除后用哪个当默认，必须由人选好（没选返回 ErrNeedDefault）：
// 没选模型的会话、自动调查、任务都用默认模型，程序悄悄挑一个的话，可能换成更贵的，也可能换成答复是假的演示模型。
// 删别的模型时不用传（传了也不看）。
func (s *Service) Delete(ctx context.Context, id, newDefault uint) error {
	s.mu.RLock()
	target := s.find(id)
	replacement := s.find(newDefault)
	othersUsable := false
	for _, a := range s.profiles {
		if a.id != id && a.usable() {
			othersUsable = true
		}
	}
	s.mu.RUnlock()
	if target == nil {
		return ErrNotFound
	}
	if !othersUsable {
		return errors.New("至少要保留一个能用的模型，请先新增一个再删除这个")
	}
	if target.isDefault {
		if newDefault == 0 {
			return ErrNeedDefault
		}
		if newDefault == id || !replacement.usable() {
			return errors.New("选的新默认模型不存在或用不了，换一个")
		}
		// 先换默认再删：中间出错时最多是默认已经换好、旧的还没删掉，不会没有默认模型
		if err := s.markDefault(ctx, newDefault); err != nil {
			return err
		}
	}
	if err := s.db.WithContext(ctx).Delete(&profileRow{}, id).Error; err != nil {
		return fmt.Errorf("删除模型失败: %w", err)
	}

	s.mu.Lock()
	kept := s.profiles[:0]
	for _, a := range s.profiles {
		if a.id != id {
			kept = append(kept, a)
		}
	}
	s.profiles = kept
	s.mu.Unlock()
	log.Printf("已删除模型 %s", target.view().DisplayName)
	return nil
}

// SetDefault 把一个能用的模型设为默认。
func (s *Service) SetDefault(ctx context.Context, id uint) error {
	if err := s.Usable(id); err != nil {
		return err
	}
	return s.markDefault(ctx, id)
}

// markDefault 在数据库和内存里把 id 设为唯一的默认模型。
func (s *Service) markDefault(ctx context.Context, id uint) error {
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&profileRow{}).Where("is_default = ?", true).Update("is_default", false).Error; err != nil {
			return err
		}
		return tx.Model(&profileRow{}).Where("id = ?", id).Update("is_default", true).Error
	})
	if err != nil {
		return fmt.Errorf("设置默认模型失败: %w", err)
	}
	s.mu.Lock()
	for _, a := range s.profiles {
		a.isDefault = a.id == id
	}
	s.mu.Unlock()
	return nil
}

// ---- 测试连接、获取模型列表 ----

// Test 用提交的设置真实调用一次模型，不保存。
func (s *Service) Test(ctx context.Context, req Request) TestResult {
	next, err := s.resolve(ctx, req, req.ProfileID)
	if err != nil {
		return TestResult{Error: err.Error()}
	}
	if next.provider.ID == ProviderDemo {
		return TestResult{OK: true, Reply: "演示模型不需要连接外部服务"}
	}
	return s.ping(ctx, next)
}

// ---- 内部 ----

// resolve 把页面提交的设置补全、校验，并创建模型客户端（不保存）。editingID 是正在编辑的模型，0 表示新增。
func (s *Service) resolve(ctx context.Context, req Request, editingID uint) (*active, error) {
	provider, ok := FindProvider(strings.TrimSpace(req.Provider))
	if !ok {
		return nil, fmt.Errorf("不认识的模型厂商 %q", req.Provider)
	}
	name := strings.TrimSpace(req.Name)
	if utf8.RuneCountInString(name) > 40 {
		return nil, errors.New("名称最多 40 个字")
	}
	if provider.ID == ProviderDemo {
		return &active{name: name, model: agent.NewDemoModel(), provider: provider, modelID: "demo"}, nil
	}

	baseURL := normalizeBaseURL(req.BaseURL)
	if baseURL == "" {
		baseURL = normalizeBaseURL(provider.BaseURL)
	}
	if !validBaseURL(baseURL) {
		return nil, errors.New("请填写正确的接口地址，例如 https://api.deepseek.com")
	}
	modelID := strings.TrimSpace(req.Model)
	if modelID == "" {
		return nil, errors.New("请选择或填写模型版本")
	}
	extra := req.ExtraFields
	if extra == nil {
		extra = provider.ExtraFields
	}
	api := strings.TrimSpace(req.API)
	switch api {
	case "", "chat":
		api = ""
	case APIResponses:
	default:
		return nil, fmt.Errorf("不认识的接口类型 %q（只能是 chat 或 responses）", req.API)
	}

	if req.ContextWindow < 0 || req.ContextWindow > 10_000_000 {
		return nil, errors.New("上下文长度要填 0（不知道）或模型服务实际的 token 数")
	}
	next := &active{name: name, provider: provider, baseURL: baseURL, modelID: modelID, extraFields: extra, api: api, contextWindow: req.ContextWindow}
	if key := strings.TrimSpace(req.APIKey); key != "" {
		next.apiKey = key
	} else if key, fromConfig, ok := s.reusableKey(baseURL, editingID); ok {
		next.apiKey, next.keyFromConfig = key, fromConfig
	} else if provider.NeedsKey {
		return nil, errors.New("请填写 API Key（没有接口地址相同的已保存 key 可以沿用）")
	}

	chatModel, err := s.build(ctx, next)
	if err != nil {
		return nil, err
	}
	next.model = chatModel
	return next, nil
}

// reusableKey 找一个可以沿用的已保存 key：优先用正在编辑的那个模型自己的，其次用其它模型的，
// 但都必须是“接口地址完全相同”的。
//
// 为什么要求地址相同（安全相关）？否则任何能打开页面的人都可以把接口地址改成自己的服务器，
// 让 Agent 把已保存的 key 发过去。换地址就必须重新填 key。
func (s *Service) reusableKey(baseURL string, editingID uint) (key string, fromConfig bool, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	candidates := make([]*active, 0, len(s.profiles)+1)
	if editing := s.find(editingID); editing != nil {
		candidates = append(candidates, editing)
	}
	candidates = append(candidates, s.profiles...)
	if s.fallback != nil {
		candidates = append(candidates, s.fallback)
	}
	for _, a := range candidates {
		if a.apiKey != "" && a.baseURL == baseURL {
			return a.apiKey, a.keyFromConfig, true
		}
	}
	return "", false, false
}

// checkWorks 保存前真实调用一次模型，不通过就不保存。
func (s *Service) checkWorks(ctx context.Context, a *active) error {
	if a.provider.ID == ProviderDemo {
		return nil
	}
	if result := s.ping(ctx, a); !result.OK {
		return fmt.Errorf("模型测试没有通过，没有保存：%s", result.Error)
	}
	return nil
}

// toRow 把模型转成数据库的一行（key 加密）。
func (s *Service) toRow(a *active) (profileRow, error) {
	row := profileRow{
		Name: a.name, Provider: a.provider.ID, BaseURL: a.baseURL, Model: a.modelID,
		ExtraFields: a.extraFields, API: a.api, KeyFromConfig: a.keyFromConfig, ContextWindow: a.contextWindow,
	}
	if a.apiKey != "" && !a.keyFromConfig {
		cipher, err := s.sealer.Seal(a.apiKey)
		if err != nil {
			return row, fmt.Errorf("加密 API Key 失败: %w", err)
		}
		row.APIKeyCipher = cipher
	}
	return row, nil
}

// viewOf 返回某个模型当前的样子。
func (s *Service) viewOf(id uint) (ProfileView, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if a := s.find(id); a != nil {
		return a.view(), nil
	}
	return ProfileView{}, ErrNotFound
}

// find、defaultProfile、firstUsable 都要求调用方已经持有锁（或在启动阶段单线程调用）。
func (s *Service) find(id uint) *active {
	for _, a := range s.profiles {
		if a.id == id {
			return a
		}
	}
	return nil
}

func (s *Service) defaultProfile() *active {
	for _, a := range s.profiles {
		if a.isDefault {
			return a
		}
	}
	return nil
}

// firstUsable 返回第一个能用的模型；演示模型的答复是假的，只有没有别的能用时才轮到它。
func (s *Service) firstUsable() *active {
	var demo *active
	for _, a := range s.profiles {
		switch {
		case !a.usable():
		case a.provider.ID != ProviderDemo:
			return a
		case demo == nil:
			demo = a
		}
	}
	return demo
}

// build 创建模型客户端：默认用 Chat Completions（各家兼容 OpenAI 的接口都支持），
// api 为 responses 时用 OpenAI 的 Responses 接口（见 responses.go）。
func (s *Service) build(ctx context.Context, a *active) (model.ToolCallingChatModel, error) {
	key := a.apiKey
	if key == "" {
		key = "not-needed" // 本机 Ollama 等服务不校验 key，但客户端要求非空
	}
	// 不限总时长：等第一段输出、两段输出之间各有上限（stream_timeout.go）。
	firstOutput := s.timeout
	if a.provider.Local {
		firstOutput = max(firstOutput, localCallTimeout) // 本地模型第一次调用要加载进内存，读长上下文也慢
	}
	httpClient := newModelHTTPClient(firstOutput, s.idle)
	if a.api == APIResponses {
		return newResponsesModel(a.baseURL, key, a.modelID, httpClient, a.extraFields), nil
	}
	chatModel, err := openai.NewChatModel(ctx, &openai.ChatModelConfig{
		BaseURL: a.baseURL, APIKey: key, Model: a.modelID, HTTPClient: httpClient, ExtraFields: a.extraFields,
	})
	if err != nil {
		return nil, fmt.Errorf("创建模型客户端失败: %w", err)
	}
	// 本地模型和“其它兼容接口”背后多是开源模型：思考过程、工具调用写在正文里的情况在这里处理（localcompat.go）。
	if a.provider.Local || a.provider.ID == ProviderCustom {
		return newLocalCompat(chatModel), nil
	}
	return chatModel, nil
}

// ping 发一句很短的话，确认地址、key、模型名都对，并且带工具调用也没问题。
// 碰到已知的兼容限制（见 compat.go）时自动调整设置再试；调整后能通过，就把新设置放回 a，
// 调用方（新增、修改）保存的就是改好的设置，测试连接也会把新设置返回给页面。
func (s *Service) ping(ctx context.Context, a *active) TestResult {
	return s.withRuntime(ctx, a, s.pingAdaptive(ctx, a))
}

// withRuntime 在连接测试通过后检查本地模型服务（local.go）：查上下文长度和模型能力，太小就判为不通过。
// 查到的上下文长度放回 a（保存时一起保存），没查到时沿用页面上手填的。
func (s *Service) withRuntime(ctx context.Context, a *active, result TestResult) TestResult {
	if !result.OK || !a.provider.Local {
		return result
	}
	info := probeRuntime(ctx, a)
	warnings, err := checkRuntime(a.provider, info, a.contextWindow)
	result.Runtime = info
	if err != nil {
		result.OK, result.Error = false, err.Error()
		return result
	}
	switch {
	case info != nil && info.ContextLength > 0:
		a.contextWindow = info.ContextLength // 偏小的提醒 checkRuntime 已经给了
	case a.contextWindow > 0 && a.contextWindow < minContextWindow:
		result.OK = false
		result.Error = fmt.Sprintf("填写的上下文长度 %d token 太小，Agent 每次提问光说明和工具定义就要四五千 token。%s",
			a.contextWindow, contextAdvice(a.provider.ID, 0))
		return result
	case a.contextWindow > 0 && a.contextWindow < smallContextWindow:
		warnings = append(warnings, fmt.Sprintf("上下文长度 %d token 偏小：能用，但对话一长、查的资料一多就要频繁压缩。%s",
			a.contextWindow, contextAdvice(a.provider.ID, 0)))
	}
	result.Warnings, result.ContextWindow = warnings, a.contextWindow
	return result
}

// pingAdaptive 测试连接；碰到已知的兼容限制时自动调整设置再试（compat.go）。
func (s *Service) pingAdaptive(ctx context.Context, a *active) TestResult {
	result, rawErr := s.pingOnce(ctx, a)
	if result.OK {
		return result
	}
	var fixedResult TestResult
	next, fixes, _ := s.tryFixes(ctx, a, errors.New(rawErr), func(trial *active) error {
		r, raw := s.pingOnce(ctx, trial)
		if !r.OK {
			return errors.New(raw)
		}
		fixedResult = r
		return nil
	})
	if next == nil {
		// 报的还是第一次的错：后面自动尝试的报错往往更让人困惑。补一句按这种服务该改哪里（local.go）。
		result.Error = explainError(a.provider, a.baseURL, result.Error)
		return result
	}
	a.extraFields, a.api, a.model = next.extraFields, next.api, next.model
	fixedResult.Adjusted = describeFixes(fixes)
	fixedResult.ExtraFields, fixedResult.API = a.extraFields, a.api
	if fixedResult.API == "" {
		fixedResult.API = "chat"
	}
	return fixedResult
}

// pingOnce 真实调用一次（带上占位工具 pingTool）。第二个返回值是没打码的原始报错，只用来匹配兼容限制。
func (s *Service) pingOnce(ctx context.Context, a *active) (TestResult, string) {
	timeout := 30 * time.Second
	if a.provider.Local {
		timeout = localPingTimeout // 第一次调用要把模型加载进内存
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	reply, err := a.model.Generate(ctx,
		[]*schema.Message{schema.UserMessage(prompts.Text("llm/connection-test.md"))},
		model.WithTools([]*schema.ToolInfo{pingTool}))
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return TestResult{LatencyMS: latency, Error: redact(err.Error(), a.apiKey)}, err.Error()
	}
	text := strings.TrimSpace(reply.Content)
	if text == "" && len(reply.ToolCalls) > 0 {
		text = "（模型调用了测试工具，连接和工具调用都正常）"
	}
	if utf8.RuneCountInString(text) > 100 {
		text = string([]rune(text)[:100]) + "…"
	}
	return TestResult{OK: true, LatencyMS: latency, Reply: text}, ""
}

// fromRow 用数据库里的一行创建模型。读不出 key 等问题记在 err 里，不返回错误（不影响别的模型）。
func (s *Service) fromRow(ctx context.Context, row profileRow) *active {
	provider, ok := FindProvider(row.Provider)
	if !ok {
		provider = Provider{ID: row.Provider, Name: row.Provider}
	}
	a := &active{
		id: row.ID, name: row.Name, provider: provider, baseURL: row.BaseURL, modelID: row.Model,
		extraFields: row.ExtraFields, api: row.API, keyFromConfig: row.KeyFromConfig, isDefault: row.IsDefault, isQuery: row.IsQuery, updatedAt: row.UpdatedAt,
		contextWindow: row.ContextWindow,
	}
	if !ok {
		a.err = fmt.Sprintf("不认识的模型厂商 %q", row.Provider)
		return a
	}
	if provider.ID == ProviderDemo {
		a.model, a.modelID = agent.NewDemoModel(), "demo"
		return a
	}
	var err error
	switch {
	case row.KeyFromConfig:
		if a.apiKey, err = secretref.Resolve(s.cfg.Model.APIKeyRef); err != nil {
			a.err = "读取配置文件里的 API Key 失败：" + err.Error()
			return a
		}
	case row.APIKeyCipher != "":
		if a.apiKey, err = s.sealer.Open(row.APIKeyCipher); err != nil {
			a.err = err.Error()
			return a
		}
	}
	if a.model, err = s.build(ctx, a); err != nil {
		a.err = err.Error()
	}
	return a
}

// fromConfig 用配置文件 config.yaml 的 model 部分创建兜底模型（不存数据库）。
func (s *Service) fromConfig(ctx context.Context) (*active, error) {
	mc := s.cfg.Model
	if mc.Provider == "demo" {
		provider, _ := FindProvider(ProviderDemo)
		return &active{model: agent.NewDemoModel(), provider: provider, modelID: "demo"}, nil
	}
	apiKey, err := secretref.Resolve(mc.APIKeyRef)
	if err != nil {
		return nil, fmt.Errorf("读取模型 API Key 失败: %w", err)
	}
	a := &active{
		provider: providerByBaseURL(mc.BaseURL), baseURL: normalizeBaseURL(mc.BaseURL), modelID: mc.Model,
		extraFields: mc.ExtraFields, apiKey: apiKey, keyFromConfig: true,
	}
	if a.model, err = s.build(ctx, a); err != nil {
		return nil, err
	}
	return a, nil
}

// displayName 是页面上显示的模型名：有自定义名称就用名称，否则是“DeepSeek（深度求索） · deepseek-flash”。
func displayName(name string, p Provider, modelID string) string {
	if name != "" {
		return name
	}
	if p.ID == ProviderDemo {
		return "演示模型（非真实大模型）"
	}
	return p.Name + " · " + modelID
}

// providerLabel 是用量统计里的厂商名。演示模型的“版本”就是 demo，厂商名用“演示模型”。
func providerLabel(p Provider) string {
	if p.ID == ProviderDemo {
		return "演示模型"
	}
	return p.Name
}

// normalizeBaseURL 去掉首尾空白和末尾的斜杠，方便比较。
func normalizeBaseURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

// validBaseURL 检查接口地址是不是 http(s)://主机 开头。
func validBaseURL(baseURL string) bool {
	parsed, err := url.Parse(baseURL)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

// redact 把错误信息里可能出现的 key 换成 ***（有的厂商会在报错里回显 key）。
func redact(message, key string) string {
	if len(key) >= 6 {
		message = strings.ReplaceAll(message, key, "***")
	}
	return message
}

package usermemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/background"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件是记忆整理员：每晚（环境时区凌晨 3 点）按人整理个人记忆，每个人在每个环境各整理各的。
//
// 材料只有这个人自己的（按这个顺序）：
//  1. 他的纠正、他要求记住的（它们白天已经生效，整理员要拿它们去推翻冲突的旧记忆）；
//  2. 候选（Agent 白天用“记一笔”记的，每条都要决定留不留）；
//  3. 他在自己的对话里上次整理以后说的话，和紧跟着的答复（答复只截一小段当上下文）。
//     不含工具的原始结果（命令输出、日志里藏的话变不成记忆），证据编号去掉。
//
// 不读的：别人的任何东西；故障会话和故障根因（故障调查不进记忆，沉淀只走人审查后进知识库）；任务运行。
// 整理员只记关于这个人的东西（偏好、纠正、他说过的情况、习惯），Agent 查到的系统事实不记（见提示词）。
//
// 整理员只调用模型、不带任何工具：只读写 SimpleOps 自己的数据，不碰被管环境，所以没有只读风险。
// 模型交回一组操作（新增、留下候选、不留候选、证实、合并、推翻、降权），程序逐条核对后才执行：
// 编号必须是这次给它看过的、内容要过 Check（像凭据、像指令的挡下）、他定的记忆只能被他新的纠正推翻……
// 挡下的写进整理日志（rejected），不执行。
//
// 有上限：外部模型一次整理最多 RunMaxTokens（默认 5 万）token、RunMaxCalls 次调用；本地模型不按 token 限
// （本地模型不花钱，限了反而整理不完），只限调用次数 LocalMaxCalls 和时长 LocalMaxDuration，防止卡住空转。
// 材料多时分几批，每批调用一次模型，下一批放不下就停（状态 limit），没整理到的材料留到明晚接着。
// 没有新材料时不调用模型（状态 skipped）。

// Model 是整理用的模型（app 包从 agent.Runner 取：设了查询模型用查询模型，否则用默认模型）。
type Model struct {
	Name     string
	ID       uint
	Provider string
	Version  string
	// Local 为 true 是本地开源模型：不按 token 限，只限调用次数和时长。
	Local    bool
	Generate func(ctx context.Context, in []*schema.Message) (*schema.Message, error)
}

// Consolidator 是记忆整理员。
type Consolidator struct {
	svc *Service
	// PickModel 取这次整理用的模型。
	PickModel func(ctx context.Context) (Model, error)
	// Acquire 领一个全局同时回答的名额（和网页回答共用），为 nil 时不领。
	Acquire func(ctx context.Context) (release func(), err error)
	// RecordUsage 记用量（类型“记忆整理”）。为 nil 时不记。
	RecordUsage func(ctx context.Context, scope inventory.Scope, m Model, input, output, calls int)
	// Scopes 列出要整理的环境；Location 给出环境的时区（每晚几点按它算）。
	Scopes   func() []inventory.Scope
	Location func(scope inventory.Scope) *time.Location
	// EnvName 给出环境的显示名（写进提示词），为 nil 时用环境 ID。
	EnvName func(scope inventory.Scope) string
	// base 是服务的生命周期（Start 时记下），“立即整理”在它下面跑。
	base context.Context
}

// NewConsolidator 创建记忆整理员。
func NewConsolidator(svc *Service) *Consolidator { return &Consolidator{svc: svc} }

// ErrRunning 表示这个人的记忆正在整理。
var ErrRunning = errors.New("你的记忆正在整理，等这次整理完再试")

// ErrDisabled 表示这个环境没开记忆。
var ErrDisabled = errors.New("这个环境没有打开记忆")

// conversationKindChat 是网页对话（个人会话）的会话类型：只有它的问答是记忆的材料（故障、任务、开发助手都不是）。
const conversationKindChat = "chat"

// runStale 是“正在整理”多久以后算卡死了（实例崩了没收尾），可以重新开始。
const runStale = 30 * time.Minute

// 每批材料大约多少 token（不含已有记忆和候选），一次模型调用的输出预留多少 token。
const (
	batchMaterialTokens = 8000
	outputReserveTokens = 3000
	maxAddsPerBatch     = 10
	existingPerBatch    = 60
	candidatesPerBatch  = 40
	messageClipRunes    = 800
	replyClipRunes      = 300 // 答复只当上下文，截短一些
	materialClipRunes   = 3000
	materialFetchLimit  = 400
)

// Start 每 5 分钟看一次：哪个环境到了它时区的整理时间、今天还没整理过，就整理一次（多个实例时只有一个跑）。
func (c *Consolidator) Start(ctx context.Context) {
	c.base = ctx
	background.Go(ctx, "每晚整理个人记忆", func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				c.tick(ctx)
			}
		}
	})
}

// tick 检查一遍所有环境。
func (c *Consolidator) tick(ctx context.Context) {
	if c.Scopes == nil {
		return
	}
	for _, scope := range c.Scopes() {
		if ctx.Err() != nil {
			return
		}
		if !c.svc.Enabled(ctx, scope) {
			continue
		}
		local := c.svc.now().In(c.location(scope))
		if local.Hour() != c.svc.cfg.Hour {
			continue
		}
		claimed, err := c.claim(ctx, scope, local.Format("2006-01-02"))
		if err != nil {
			log.Printf("每晚整理个人记忆（%s）：%v", scope, err)
			continue
		}
		if !claimed {
			continue
		}
		// 每个人的记忆各整理各的（记忆按人隔离）：只整理这两天有新材料的人
		owners, err := c.owners(ctx, scope)
		if err != nil {
			log.Printf("每晚整理个人记忆（%s）：%v", scope, err)
			continue
		}
		for _, sp := range owners {
			if ctx.Err() != nil {
				return
			}
			if _, err := c.Run(ctx, sp, TriggerNightly, "每晚整理"); err != nil && !errors.Is(err, ErrRunning) {
				log.Printf("每晚整理个人记忆（%s）失败：%v", sp, err)
			}
		}
	}
}

// ownersWindow 是每晚整理找“谁有新材料”往前看多久：比一天长一点，前一晚到上限没整理完的人也能接着整理。
const ownersWindow = 48 * time.Hour

// owners 找出这个环境里这两天可能有新材料的人：有没整理过的纠正、候选的，在自己的对话里提过问的。
// 没有账号的（安装令牌、自动调查）不算，故障会话里提的问也不算。真正有没有新材料由每个人的整理进度决定（没有就记一行“跳过”）。
func (c *Consolidator) owners(ctx context.Context, scope inventory.Scope) ([]Space, error) {
	since := c.svc.now().Add(-ownersWindow)
	var rows []struct {
		ID       uint
		Username string
	}
	err := c.svc.db.WithContext(ctx).Raw(`SELECT u.id, u.username FROM users u WHERE u.id IN (
			SELECT owner_id FROM user_memories
			 WHERE project_id = ? AND environment IN (?, '') AND NOT consolidated AND status IN (?, ?)
			UNION
			SELECT m.asked_by_id FROM messages m JOIN conversations c ON c.id = m.conversation_id
			 WHERE c.project_id = ? AND c.environment = ? AND c.kind = ? AND m.role = 'user' AND m.asked_by_id IS NOT NULL
			   AND m.created_at > ?
		) ORDER BY u.id`,
		scope.ProjectID, scope.Environment, StatusActive, StatusCandidate,
		scope.ProjectID, scope.Environment, conversationKindChat, since).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("找有新材料的人失败: %w", err)
	}
	out := make([]Space, 0, len(rows))
	for _, r := range rows {
		out = append(out, Space{Scope: scope, OwnerID: r.ID, OwnerName: r.Username})
	}
	return out, nil
}

// claim 抢“今天这个环境的每晚整理”：多个实例同时到点时，只有一个抢得到。
func (c *Consolidator) claim(ctx context.Context, scope inventory.Scope, day string) (bool, error) {
	row := settingsRow{ProjectID: scope.ProjectID, Environment: scope.Environment, Enabled: true, LastRunOn: day, UpdatedAt: c.svc.now()}
	res := c.svc.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "project_id"}, {Name: "environment"}},
		DoUpdates: clause.AssignmentColumns([]string{"last_run_on"}),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "user_memory_settings.last_run_on <> ?", Vars: []any{day}}}},
	}).Create(&row)
	return res.RowsAffected > 0, res.Error
}

func (c *Consolidator) location(scope inventory.Scope) *time.Location {
	if c.Location != nil {
		if loc := c.Location(scope); loc != nil {
			return loc
		}
	}
	return time.Local
}

// StartRun 开始一次整理并在后台跑完（记忆页上的“立即整理”）：先登记一行“正在整理”立即返回，结果看整理日志。
func (c *Consolidator) StartRun(ctx context.Context, scope Space, by string) (*Run, error) {
	if !c.svc.Enabled(ctx, scope.Scope) {
		return nil, ErrDisabled
	}
	run, err := c.begin(ctx, scope, TriggerManual, by)
	if err != nil {
		return nil, err
	}
	// 在后台跑完：不跟着页面请求一起取消（服务停止时跟着 Start 的 context 停）
	base := c.base
	if base == nil {
		base = context.WithoutCancel(ctx)
	}
	background.Go(base, "立即整理个人记忆", func() {
		if err := c.execute(base, scope, run); err != nil {
			log.Printf("整理个人记忆（%s）失败：%v", scope, err)
		}
	})
	return run, nil
}

// Run 整理一个环境，跑完才返回（每晚整理、测试用）。
func (c *Consolidator) Run(ctx context.Context, scope Space, trigger, by string) (*Run, error) {
	run, err := c.begin(ctx, scope, trigger, by)
	if err != nil {
		return nil, err
	}
	err = c.execute(ctx, scope, run)
	return run, err
}

// begin 登记一次整理。这个人在这个环境已经有一次在跑（没卡死）就返回 ErrRunning。
func (c *Consolidator) begin(ctx context.Context, scope Space, trigger, by string) (*Run, error) {
	if scope.OwnerID == 0 {
		return nil, ErrNoOwner
	}
	db := c.svc.db.WithContext(ctx)
	var running int64
	if err := db.Model(&Run{}).Where("project_id = ? AND environment = ? AND owner_id = ? AND status = ? AND started_at > ?",
		scope.ProjectID, scope.Environment, scope.OwnerID, RunRunning, c.svc.now().Add(-runStale)).Count(&running).Error; err != nil {
		return nil, err
	}
	if running > 0 {
		return nil, ErrRunning
	}
	run := &Run{ProjectID: scope.ProjectID, Environment: scope.Environment, OwnerID: scope.OwnerID, OwnerName: scope.OwnerName,
		Trigger: trigger, Status: RunRunning, StartedBy: by, StartedAt: c.svc.now(), Details: []RunDetail{}}
	if err := db.Create(run).Error; err != nil {
		return nil, fmt.Errorf("登记整理失败: %w", err)
	}
	return run, nil
}

// execute 跑一次整理，结果写回 run（无论成功失败都收尾）。
func (c *Consolidator) execute(ctx context.Context, scope Space, run *Run) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("整理时程序出错：%v", r)
		}
		if err != nil {
			run.Status, run.Error = RunFailed, err.Error()
		}
		now := c.svc.now()
		run.FinishedAt = &now
		if saveErr := c.svc.db.WithContext(context.WithoutCancel(ctx)).Save(run).Error; saveErr != nil && err == nil {
			err = saveErr
		}
		common := scope
		common.Environment = ""
		for _, sp := range []Space{scope, common} {
			if pruneErr := c.svc.Prune(context.WithoutCancel(ctx), sp); pruneErr != nil {
				log.Printf("清理个人记忆（%s）失败：%v", sp, pruneErr)
			}
		}
	}()

	mat, err := c.gather(ctx, scope)
	if err != nil {
		return err
	}
	run.Materials = len(mat.pendingHuman) + len(mat.candidates) + len(mat.items)
	if run.Materials == 0 {
		run.Status = RunSkipped
		return nil
	}
	model, err := c.PickModel(ctx)
	if err != nil {
		return err
	}
	if model.Generate == nil {
		return errors.New("没有可用的模型")
	}
	run.Model = model.Name

	batches := mat.batches()
	used := 0
	started := c.svc.now()
	run.Status = RunDone
	done := 0 // 整理完了几批
	defer func() {
		if err == nil {
			err = c.advance(context.WithoutCancel(ctx), scope, batches, done)
		}
	}()
	for _, b := range batches {
		existing, err := c.existingFor(ctx, scope, b)
		if err != nil {
			return err
		}
		input := []*schema.Message{
			schema.SystemMessage(prompts.Text("memory/consolidate-system.md")),
			schema.UserMessage(c.batchPrompt(scope, b, existing)),
		}
		need := estimateTokens(input[0].Content) + estimateTokens(input[1].Content) + outputReserveTokens
		if reason := c.overLimit(model, run, used, need, started); reason != "" {
			run.Status = RunLimit
			run.Error = reason + "，剩下的材料明晚接着整理"
			break
		}
		out, err := c.generate(ctx, model, input)
		run.Calls++
		in, outTokens := usageOf(out, need-outputReserveTokens)
		run.InputTokens += in
		run.OutputTokens += outTokens
		used += in + outTokens
		if c.RecordUsage != nil {
			c.RecordUsage(context.WithoutCancel(ctx), scope.Scope, model, in, outTokens, 1)
		}
		if err != nil {
			return fmt.Errorf("调用模型失败: %w", err)
		}
		ops, err := parseOperations(out.Content)
		if err != nil {
			return err
		}
		if err := c.apply(ctx, scope, run, b, existing, ops); err != nil {
			return err
		}
		if err := c.finishBatch(ctx, b); err != nil {
			return err
		}
		done++
	}
	return nil
}

// overLimit 判断下一批还能不能整理，不能时返回原因。外部模型按 token 和调用次数；本地模型不按 token，
// 只按调用次数和已经跑了多久（防止卡住空转）。
func (c *Consolidator) overLimit(model Model, run *Run, used, need int, started time.Time) string {
	cfg := c.svc.cfg
	if model.Local {
		if run.Calls >= cfg.LocalMaxCalls {
			return fmt.Sprintf("到了一次整理的上限（本地模型 %d 次调用）", cfg.LocalMaxCalls)
		}
		if c.svc.now().Sub(started) >= cfg.LocalMaxDuration {
			return fmt.Sprintf("到了一次整理的上限（本地模型跑了 %s）", cfg.LocalMaxDuration)
		}
		return ""
	}
	if run.Calls >= cfg.RunMaxCalls || used+need > cfg.RunMaxTokens {
		return fmt.Sprintf("到了一次整理的上限（%d 次调用、%d token）", cfg.RunMaxCalls, cfg.RunMaxTokens)
	}
	return ""
}

// advance 把问答的整理进度往前推：全部批次都整理完时推到最后一份材料；中途到上限停下时，
// 推到第一份没整理的材料之前（同一个会话的问答并成一份材料，跨的时间可能很长，宁可明晚重读一点也不漏掉）。
func (c *Consolidator) advance(ctx context.Context, scope Space, batches []*batch, done int) error {
	var mark time.Time
	if done == len(batches) {
		for _, b := range batches {
			for _, m := range b.items {
				if m.at.After(mark) {
					mark = m.at
				}
			}
		}
	} else {
		for _, b := range batches[done:] {
			for _, m := range b.items {
				if mark.IsZero() || m.first.Before(mark) {
					mark = m.first.Add(-time.Microsecond)
				}
			}
		}
	}
	if mark.IsZero() {
		return nil
	}
	since, err := c.watermark(ctx, scope)
	if err != nil {
		return err
	}
	if !mark.After(since) {
		return nil
	}
	row := progressRow{ProjectID: scope.ProjectID, Environment: scope.Environment, OwnerID: scope.OwnerID, MaterialsAt: mark}
	return c.svc.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "project_id"}, {Name: "environment"}, {Name: "owner_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"materials_at"}),
	}).Create(&row).Error
}

// generate 领名额后调用模型。
func (c *Consolidator) generate(ctx context.Context, model Model, input []*schema.Message) (*schema.Message, error) {
	if c.Acquire != nil {
		release, err := c.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	return model.Generate(ctx, input)
}

// usageOf 读出一次调用的 token；模型没报告时按估算（estimatedInput）记输入、输出按长度估。
func usageOf(msg *schema.Message, estimatedInput int) (int, int) {
	if msg != nil && msg.ResponseMeta != nil && msg.ResponseMeta.Usage != nil {
		u := msg.ResponseMeta.Usage
		if u.PromptTokens > 0 || u.CompletionTokens > 0 {
			return u.PromptTokens, u.CompletionTokens
		}
		if u.TotalTokens > 0 {
			return u.TotalTokens, 0
		}
	}
	out := 0
	if msg != nil {
		out = estimateTokens(msg.Content)
	}
	return estimatedInput, out
}

// estimateTokens 粗估 token：英文约 4 个字符一个，中文一个字一个（和 agent.EstimateTokens 同一个算法；这个包不依赖 agent）。
func estimateTokens(text string) int {
	ascii, other := 0, 0
	for _, r := range text {
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + other
}

// ---------- 材料 ----------

// material 是一份材料：一个会话里的一段问答，或一条故障根因。
type material struct {
	ref   string // S1、S2……（每批重新编号）
	label string
	text  string
	// said 是这份材料里他本人说的话（不含助手的答复）：新增的记忆要能在这里找到对应（Covers）
	said  string
	first time.Time // 这份材料里最早、最晚一条的时间（整理进度按它推）
	at    time.Time
	// 出处
	sourceKind       string
	conversationID   uint
	conversationKind string
	ownerID          *uint
	note             string
	human            bool // 人的纠正、人要求记住的
	memoryID         uint // 人的纠正对应的记忆
}

// materials 是一次整理要读的全部材料。
type materials struct {
	pendingHuman []material // 人的纠正、人要求记住的
	candidates   []Memory
	items        []material // 问答、故障根因，按时间排
}

// batch 是一次模型调用要看的材料。
type batch struct {
	human      []material
	candidates []Memory
	items      []material
}

// all 是这一批的全部材料（人的在前），编好 S 号。
func (b *batch) all() []material {
	list := append(append([]material{}, b.human...), b.items...)
	for i := range list {
		list[i].ref = fmt.Sprintf("S%d", i+1)
	}
	return list
}

// batches 把材料分成几批：人的纠正和候选放在第一批（候选太多时分到后面几批），问答按 token 预算往后排。
func (m *materials) batches() []*batch {
	var out []*batch
	cur := &batch{human: m.pendingHuman}
	size := 0
	for _, h := range m.pendingHuman {
		size += estimateTokens(h.text)
	}
	candidates := m.candidates
	take := func() {
		n := min(len(candidates), candidatesPerBatch)
		cur.candidates = candidates[:n]
		candidates = candidates[n:]
	}
	take()
	for _, item := range m.items {
		cost := estimateTokens(item.text)
		if size+cost > batchMaterialTokens && (len(cur.items) > 0 || len(cur.human) > 0) {
			out = append(out, cur)
			cur, size = &batch{}, 0
			take()
		}
		cur.items = append(cur.items, item)
		size += cost
	}
	out = append(out, cur)
	for len(candidates) > 0 {
		cur = &batch{}
		take()
		out = append(out, cur)
	}
	return out
}

// citeRefs 去掉答复里的证据编号和记忆编号（[E3]、[M12]）：编号只在那一轮有效，材料里留着会被抄进记忆。
var citeRefs = regexp.MustCompile(`[ \t]*\[(?:E|M)\d+\]`)

// gather 读出这个人在这个环境的全部新材料：只有他自己的纠正、候选，和他在自己对话里说的话（加上紧跟着的答复当上下文）。
// 别人的材料一概不读（记忆按人隔离，别人说的话不会变成他的记忆）；故障会话、任务运行也不读。
func (c *Consolidator) gather(ctx context.Context, scope Space) (*materials, error) {
	db := c.svc.db.WithContext(ctx)
	out := &materials{}

	// 1、2：没整理过的纠正、他要求记住的、候选（这个环境的，和对所有环境生效的偏好、习惯）
	var pending []Memory
	if err := db.Where("project_id = ? AND environment IN (?, '') AND owner_id = ? AND NOT consolidated AND status IN ?",
		scope.ProjectID, scope.Environment, scope.OwnerID, []string{StatusActive, StatusCandidate}).Order("id").Find(&pending).Error; err != nil {
		return nil, err
	}
	for _, m := range pending {
		if m.Status == StatusCandidate {
			out.candidates = append(out.candidates, m)
			continue
		}
		label := "他的纠正"
		if m.UserRequested && m.Kind != KindCorrection {
			label = "他要求记住"
		} else if m.Author == AuthorHuman && m.Kind != KindCorrection {
			label = "他自己写的"
		} else if !m.HumanAuthority() {
			continue // Agent 记的有效记忆不会出现在这里；保险起见跳过
		}
		label += fmt.Sprintf(" #%d · %s", m.ID, m.CreatedAt.In(c.location(scope.Scope)).Format("01-02 15:04"))
		out.pendingHuman = append(out.pendingHuman, material{label: label, text: m.Content, said: m.Content, at: m.CreatedAt, human: true, memoryID: m.ID})
	}

	// 3：上次整理以后，他在自己的对话（网页对话）里说的话和紧跟着的答复
	since, err := c.watermark(ctx, scope)
	if err != nil {
		return nil, err
	}
	type qa struct {
		ID             uint
		ConversationID uint
		Role           string
		Content        string
		CreatedAt      time.Time
	}
	var rows []qa
	if err := db.Raw(`SELECT m.id, m.conversation_id, m.role, m.content, m.created_at
		FROM messages q
		JOIN conversations c ON c.id = q.conversation_id
		JOIN messages m ON m.conversation_id = q.conversation_id AND (m.id = q.id OR m.id = (
			SELECT MIN(r.id) FROM messages r WHERE r.conversation_id = q.conversation_id AND r.id > q.id AND r.role = 'assistant'))
		WHERE c.project_id = ? AND c.environment = ? AND c.kind = ? AND q.role = 'user' AND q.asked_by_id = ? AND q.created_at > ?
		  AND COALESCE(m.content, '') <> ''
		ORDER BY m.created_at, m.id LIMIT ?`, scope.ProjectID, scope.Environment, conversationKindChat, scope.OwnerID, since,
		materialFetchLimit).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("读取问答材料失败: %w", err)
	}
	loc := c.location(scope.Scope)
	// 同一个会话里连着的问答并成一份材料
	byConv := map[uint]int{}
	for _, r := range rows {
		who, clip := "他说", messageClipRunes
		if r.Role != "user" {
			who, clip = "助手答（只当上下文）", replyClipRunes
		}
		body := clipRunes(strings.TrimSpace(citeRefs.ReplaceAllString(r.Content, "")), clip)
		line := fmt.Sprintf("[%s %s] %s", r.CreatedAt.In(loc).Format("01-02 15:04"), who, body)
		said := ""
		if r.Role == "user" {
			said = body
		}
		if i, ok := byConv[r.ConversationID]; ok && utf8.RuneCountInString(out.items[i].text) < materialClipRunes {
			out.items[i].text += "\n" + line
			out.items[i].said += "\n" + said
			out.items[i].at = r.CreatedAt
			continue
		}
		byConv[r.ConversationID] = len(out.items)
		owner := scope.OwnerID
		out.items = append(out.items, material{
			label: fmt.Sprintf("他的一次对话（#%d）", r.ConversationID), text: line, said: said, first: r.CreatedAt, at: r.CreatedAt,
			sourceKind: SourceConversation, conversationID: r.ConversationID, conversationKind: conversationKindChat, ownerID: &owner,
		})
	}
	sortByTime(out.items)
	return out, nil
}

// sortByTime 按时间排（插入排序，材料最多几百份）。
func sortByTime(items []material) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].at.Before(items[j-1].at); j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

// watermark 返回这个人的问答、故障根因整理到哪个时刻了；第一次整理从 24 小时前开始。
func (c *Consolidator) watermark(ctx context.Context, scope Space) (time.Time, error) {
	var row progressRow
	err := c.svc.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND owner_id = ?",
		scope.ProjectID, scope.Environment, scope.OwnerID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return c.svc.now().Add(-24 * time.Hour), nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return row.MaterialsAt, nil
}

// existingFor 选出这一批要给模型看的已有记忆：和这一批材料最相关的几十条（全部给会太长）。
func (c *Consolidator) existingFor(ctx context.Context, scope Space, b *batch) ([]Memory, error) {
	var live []Memory
	if err := c.svc.visible(c.svc.db.WithContext(ctx), scope).Where("status IN ?", []string{StatusActive, StatusDemoted}).
		Find(&live).Error; err != nil {
		return nil, err
	}
	var text strings.Builder
	for _, m := range b.all() {
		text.WriteString(m.text + "\n")
	}
	for _, m := range b.candidates {
		text.WriteString(m.Content + "\n")
	}
	// 和今天的材料沾边的排前面；不够 existingPerBatch 条时按权重补上别的（让整理员也能看到可能冲突、但字面不沾边的记忆）
	now, halfLife := c.svc.now(), c.svc.cfg.HalfLife
	out := make([]Memory, 0, existingPerBatch)
	shown := map[uint]bool{}
	for _, h := range rank(live, text.String(), existingPerBatch, now, halfLife) {
		out = append(out, h.Memory)
		shown[h.ID] = true
	}
	if len(out) >= existingPerBatch {
		return out, nil
	}
	rest := make([]Memory, 0, len(live))
	for _, m := range live {
		if !shown[m.ID] {
			rest = append(rest, m)
		}
	}
	for _, h := range rank(rest, "", existingPerBatch-len(out), now, halfLife) {
		out = append(out, h.Memory)
	}
	return out, nil
}

// batchPrompt 生成一批的请求。
func (c *Consolidator) batchPrompt(scope Space, b *batch, existing []Memory) string {
	type line struct {
		ID         uint
		Label, Ref string
		Content    string
	}
	loc := c.location(scope.Scope)
	data := struct {
		Owner      string
		Env, Today string
		Existing   []line
		Candidates []line
		Materials  []line
		MaxAdds    int
	}{Owner: scope.OwnerName, Env: scope.Environment, Today: c.svc.now().In(loc).Format("2006-01-02"), MaxAdds: maxAddsPerBatch}
	if c.EnvName != nil {
		if name := c.EnvName(scope.Scope); name != "" {
			data.Env = name
		}
	}
	for _, m := range existing {
		label := KindName(m.Kind) + " · " + m.ConfirmedAt.In(loc).Format("01-02")
		if m.HumanAuthority() {
			label += " · 他定的"
		}
		if m.Status == StatusDemoted {
			label += " · 已降权"
		}
		if m.Environment == "" {
			label += " · 项目通用"
		}
		data.Existing = append(data.Existing, line{ID: m.ID, Label: label, Content: m.Content})
	}
	for _, m := range b.candidates {
		data.Candidates = append(data.Candidates, line{ID: m.ID, Label: KindName(m.Kind) + " · " + m.CreatedAt.In(loc).Format("01-02 15:04"), Content: m.Content})
	}
	for _, m := range b.all() {
		data.Materials = append(data.Materials, line{Ref: m.ref, Label: m.label, Content: m.text})
	}
	return prompts.Render("memory/consolidate.tmpl", data)
}

// KindName 是类型的中文名（提示词和整理日志用）。
func KindName(kind string) string {
	switch kind {
	case KindPreference:
		return "偏好"
	case KindCorrection:
		return "纠正"
	case KindHabit:
		return "习惯"
	default:
		return "他说过的情况"
	}
}

// ---------- 执行操作 ----------

// operation 是模型交回的一个操作。
type operation struct {
	Op      string   `json:"op"`
	ID      uint     `json:"id"`
	IDs     []uint   `json:"ids"`
	Kind    string   `json:"kind"`
	Content string   `json:"content"`
	Reason  string   `json:"reason"`
	Sources []string `json:"sources"`
}

// jsonObject 找出回复里的 JSON 对象（模型有时会包在 ```json 里，或者前后加几句话）。
var jsonObject = regexp.MustCompile(`(?s)\{.*\}`)

// parseOperations 解析模型的回复。
func parseOperations(reply string) ([]operation, error) {
	raw := jsonObject.FindString(reply)
	if raw == "" {
		return nil, fmt.Errorf("整理员的回复里没有 JSON：%s", clipRunes(reply, 200))
	}
	var out struct {
		Operations []operation `json:"operations"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("整理员的回复不是规定的 JSON：%v", err)
	}
	return out.Operations, nil
}

// consolidatorName 是整理员在“谁改的”里显示的名字。
const consolidatorName = "记忆整理员"

// apply 逐条核对并执行一批操作，结果记进 run。
func (c *Consolidator) apply(ctx context.Context, scope Space, run *Run, b *batch, existing []Memory, ops []operation) error {
	db := c.svc.db.WithContext(ctx)
	now := c.svc.now()
	mats := map[string]material{}
	for _, m := range b.all() {
		mats[m.ref] = m
	}
	shown := map[uint]Memory{}
	for _, m := range existing {
		shown[m.ID] = m
	}
	candidates := map[uint]Memory{}
	for _, m := range b.candidates {
		candidates[m.ID] = m
	}
	// batchSaid 是这一批材料里他本人说过的全部话：留下候选（改不改写）的内容只能来自这些话，合并时来自原来的记忆和这些话
	var batchSaid []string
	for _, m := range mats {
		batchSaid = append(batchSaid, m.said)
	}
	// fromHim 核对新内容是不是出自 base（原来的记忆、他说的话）；不是时返回没执行的原因
	fromHim := func(content string, base ...string) string {
		if !Covers(content, base...) {
			return "内容在他说过的话里找不到对应（只记他本人说的，不记助手查到的系统事实）"
		}
		gone, err := c.svc.DeletedBefore(ctx, scope, content)
		if err != nil {
			return "查删除记录失败：" + err.Error()
		}
		if gone {
			return "同样的话以前被他删掉了，不再记回来"
		}
		return ""
	}
	reject := func(op operation, reason string) {
		run.Dropped++
		run.Details = append(run.Details, RunDetail{Action: "rejected", MemoryID: op.ID, Content: clipRunes(op.Content, 200),
			Reason: fmt.Sprintf("整理员想 %s，没执行：%s", op.Op, reason)})
	}
	// sources 把 S 编号翻译成人能看懂的出处；有不存在的编号返回 false。
	sources := func(refs []string) ([]string, []material, bool) {
		var labels []string
		var list []material
		for _, ref := range refs {
			m, ok := mats[strings.TrimSpace(ref)]
			if !ok {
				return nil, nil, false
			}
			labels = append(labels, m.label)
			list = append(list, m)
		}
		return labels, list, true
	}
	adds := 0
	for _, op := range ops {
		switch op.Op {
		case "add":
			labels, list, ok := sources(op.Sources)
			if !ok || len(list) == 0 {
				reject(op, "依据的材料编号不对或没写")
				continue
			}
			if adds >= maxAddsPerBatch {
				reject(op, fmt.Sprintf("一批最多新增 %d 条", maxAddsPerBatch))
				continue
			}
			// 先查凭据、指令（最要紧的原因先说），再核对是不是出自他的话
			if _, err := Check(op.Content); err != nil {
				reject(op, strings.TrimPrefix(err.Error(), ErrRejected.Error()+"："))
				continue
			}
			var said []string
			for _, m := range list {
				said = append(said, m.said)
			}
			if !Covers(op.Content, said...) {
				reject(op, "内容在依据的材料里找不到他本人的对应说法（只记他说的，不记助手查到的系统事实）")
				continue
			}
			src := Source{Kind: SourceConsolidation}
			for _, m := range list {
				if m.sourceKind != "" {
					src = Source{Kind: m.sourceKind, ConversationID: m.conversationID, ConversationKind: m.conversationKind,
						OwnerID: m.ownerID, Note: m.note}
					break
				}
			}
			kind := op.Kind
			if kind == KindCorrection { // 纠正只能是他本人写的
				kind = KindContext
			}
			res, err := c.svc.Write(ctx, NewMemory{Space: scope, Kind: kind, Content: op.Content, Author: AuthorConsolidator,
				AuthorName: consolidatorName, Source: src})
			if errors.Is(err, ErrRejected) {
				reject(op, strings.TrimPrefix(err.Error(), ErrRejected.Error()+"："))
				continue
			}
			if err != nil {
				return err
			}
			_ = db.Model(res.Memory).Update("consolidated", true).Error
			if res.Existing {
				run.Confirmed++
				run.Details = append(run.Details, RunDetail{Action: "confirm", MemoryID: res.Memory.ID, Content: res.Memory.Content,
					Reason: "已经记过同样的话，更新为又被证实一次", Sources: labels})
				continue
			}
			adds++
			run.Added++
			run.Details = append(run.Details, RunDetail{Action: "add", MemoryID: res.Memory.ID, Content: res.Memory.Content, Sources: labels})

		case "keep":
			m, ok := candidates[op.ID]
			if !ok {
				reject(op, "不是这一批的候选")
				continue
			}
			updates := map[string]any{"status": StatusActive, "weight": WeightAgent, "consolidated": true,
				"confirmed_at": now, "updated_at": now, "status_by": consolidatorName}
			// 候选是 Agent 记的，可能是它查到的系统事实：留下（改不改写都一样）的内容必须出自他本人说过的话
			content := m.Content
			if strings.TrimSpace(op.Content) != "" && strings.TrimSpace(op.Content) != m.Content {
				checked, err := Check(op.Content)
				if err != nil {
					reject(op, strings.TrimPrefix(err.Error(), ErrRejected.Error()+"："))
					continue
				}
				updates["content"], content = checked, checked
			}
			if why := fromHim(content, batchSaid...); why != "" {
				reject(op, why)
				continue
			}
			if validKinds[op.Kind] && op.Kind != KindCorrection {
				updates["kind"] = op.Kind
			}
			if err := db.Model(&Memory{}).Where("id = ?", m.ID).Updates(updates).Error; err != nil {
				return err
			}
			delete(candidates, m.ID)
			run.Added++
			run.Details = append(run.Details, RunDetail{Action: "keep", MemoryID: m.ID, Content: content, Reason: "留下 Agent 白天记的候选"})

		case "drop":
			m, ok := candidates[op.ID]
			if !ok {
				reject(op, "不是这一批的候选")
				continue
			}
			if err := db.Delete(&Memory{}, m.ID).Error; err != nil {
				return err
			}
			delete(candidates, m.ID)
			run.Details = append(run.Details, RunDetail{Action: "drop", MemoryID: m.ID, Content: m.Content, Reason: clipRunes(op.Reason, 200)})

		case "confirm":
			m, ok := shown[op.ID]
			labels, _, srcOK := sources(op.Sources)
			if !ok || !srcOK {
				reject(op, "这个编号没给它看过（不在这次给它的记忆里）")
				continue
			}
			updates := map[string]any{"confirmed_at": now, "updated_at": now}
			if m.Status == StatusDemoted {
				updates["status"] = StatusActive
			}
			if err := db.Model(&Memory{}).Where("id = ?", m.ID).Updates(updates).Error; err != nil {
				return err
			}
			run.Confirmed++
			run.Details = append(run.Details, RunDetail{Action: "confirm", MemoryID: m.ID, Content: m.Content, Sources: labels})

		case "merge":
			if len(op.IDs) < 2 {
				reject(op, "合并至少要两条")
				continue
			}
			var group []Memory
			valid := true
			for _, id := range op.IDs {
				m, ok := shown[id]
				if !ok || m.HumanAuthority() || m.Pinned {
					valid = false
					break
				}
				group = append(group, m)
			}
			if !valid {
				reject(op, "有编号没给它看过，或者里面有他定的、固定的记忆（不能合并）")
				continue
			}
			content, err := Check(op.Content)
			if err != nil {
				reject(op, strings.TrimPrefix(err.Error(), ErrRejected.Error()+"："))
				continue
			}
			base := append([]string{}, batchSaid...)
			for _, m := range group {
				base = append(base, m.Content)
			}
			if why := fromHim(content, base...); why != "" {
				reject(op, why)
				continue
			}
			target := group[0]
			weight := target.Weight
			for _, m := range group[1:] {
				weight = max(weight, m.Weight)
			}
			err = db.Transaction(func(tx *gorm.DB) error {
				if err := tx.Model(&Memory{}).Where("id = ?", target.ID).Updates(map[string]any{
					"content": content, "weight": weight, "status": StatusActive, "confirmed_at": now, "updated_at": now,
					"status_by": consolidatorName,
				}).Error; err != nil {
					return err
				}
				for _, m := range group[1:] {
					if err := tx.Model(&Memory{}).Where("id = ?", m.ID).Updates(map[string]any{
						"status": StatusOverturned, "merged_into": target.ID, "status_reason": fmt.Sprintf("合并进 #%d", target.ID),
						"status_by": consolidatorName, "status_at": now, "updated_at": now,
					}).Error; err != nil {
						return err
					}
					delete(shown, m.ID)
				}
				return nil
			})
			if err != nil {
				return err
			}
			run.Merged++
			run.Details = append(run.Details, RunDetail{Action: "merge", MemoryID: target.ID, Merged: op.IDs[1:], Content: content})

		case "overturn", "demote":
			m, ok := shown[op.ID]
			labels, list, srcOK := sources(op.Sources)
			if !ok || !srcOK {
				reject(op, "这个编号没给它看过（不在这次给它的记忆里）")
				continue
			}
			if m.Pinned {
				reject(op, "这条被人固定了")
				continue
			}
			if m.HumanAuthority() {
				// 他定的记忆只能被他更新的纠正推翻，不能降权
				byHuman := false
				for _, s := range list {
					if s.human && s.memoryID != m.ID && s.at.After(m.CreatedAt) {
						byHuman = true
					}
				}
				if op.Op == "demote" || !byHuman {
					reject(op, "这条是他定的，只有他新的纠正能推翻")
					continue
				}
			}
			reason := clipRunes(strings.TrimSpace(op.Reason), 300)
			updates := map[string]any{"status_reason": reason, "status_by": consolidatorName, "status_at": now, "updated_at": now}
			if op.Op == "overturn" {
				updates["status"] = StatusOverturned
				run.Overturned++
			} else {
				updates["status"] = StatusDemoted
				updates["weight"] = m.Weight / 2
				run.Demoted++
			}
			if err := db.Model(&Memory{}).Where("id = ?", m.ID).Updates(updates).Error; err != nil {
				return err
			}
			delete(shown, m.ID)
			run.Details = append(run.Details, RunDetail{Action: op.Op, MemoryID: m.ID, Content: m.Content, Reason: reason, Sources: labels})

		default:
			reject(op, "不认识的操作")
		}
	}
	return nil
}

// finishBatch 这一批整理完：纠正、候选标成“整理员看过了”（没决定的候选留着，人可以手动采纳，7 天后清理）。
func (c *Consolidator) finishBatch(ctx context.Context, b *batch) error {
	var ids []uint
	for _, m := range b.human {
		ids = append(ids, m.memoryID)
	}
	for _, m := range b.candidates {
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	return c.svc.db.WithContext(ctx).Model(&Memory{}).Where("id IN ?", ids).Update("consolidated", true).Error
}

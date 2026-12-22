package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// 本文件是“回答”（turn）：一次提问从排队、开始、到保存答复的全过程。
//
// 回答跑在服务端的后台 goroutine 里，和浏览器的连接无关：
//   - 页面关掉、网络断开都不会中断回答；回来时重新订阅（Subscribe），先补发到目前为止的全部进度，再接着推送新的；
//   - 停止要显式调用 Stop（页面上的“停止”按钮），只能停自己问的；
//   - 同一个会话同时只能有一个进行中的回答：conversation_turns 表上的部分唯一索引保证，多个实例之间也成立。
//
// 进度事件放在内存里（liveTurn.log），所以只有跑这个回答的实例能推送实时进度；
// 多实例部署时页面落到别的实例上，会收到 ErrTurnElsewhere，改为定时刷新，回答结束后照样看到完整结果。
//
// 实例崩溃时内存里的回答没了，但表里还是“进行中”。每个回答定时写心跳，
// 心跳太久没更新（或者同一台机器上那个进程已经不在了）就判定中断：写一条“回答中断”的答复，会话恢复可用。

// 回答的状态（conversation_turns.status）。
const (
	TurnQueued      = "queued"      // 在排队（全局同时回答的数量满了）
	TurnRunning     = "running"     // 正在回答
	TurnDone        = "done"        // 答完了（包括出错的：错误写在答复里）
	TurnStopped     = "stopped"     // 有人点了停止，或者服务重启
	TurnFailed      = "failed"      // 没能保存答复（很少见）
	TurnInterrupted = "interrupted" // 跑它的实例崩溃了，没有保存结果
)

// activeStatuses 是“进行中”的状态。
var activeStatuses = []string{TurnQueued, TurnRunning}

var (
	// ErrTurnRunning 表示这个会话正在回答上一个问题。
	ErrTurnRunning = errors.New("这个会话正在回答上一个问题，等它答完或先停止再问")
	// ErrNoTurn 表示这个会话没有进行中的回答。
	ErrNoTurn = errors.New("这个会话没有进行中的回答")
	// ErrTurnElsewhere 表示回答在另一个服务实例上跑，这里拿不到实时进度（页面改为定时刷新）。
	ErrTurnElsewhere = errors.New("这个回答在另一个服务实例上进行，稍后刷新查看结果")
	// ErrStopForbidden 表示不能停止别人问的问题。
	ErrStopForbidden = errors.New("只能停止自己问的问题")
)

// errStopped 是“有人点了停止”时取消回答用的原因，用来和服务重启区分。
var errStopped = agent.ErrStoppedByUser

// 心跳：多久写一次、多久没写算中断；停止请求多久查一次（只在多实例时有用，本实例的停止是立即生效的）。
const (
	heartbeatEvery  = 10 * time.Second
	staleAfter      = 45 * time.Second
	stopCheckEvery  = 2 * time.Second
	sweepEvery      = 30 * time.Second
	subscriberQueue = 512 // 每个订阅者最多积压多少条事件，超过就断开它（页面会重新订阅）
)

// Turn 是 conversation_turns 表的一行。
type Turn struct {
	ID                uint `gorm:"primaryKey"`
	ConversationID    uint
	Status            string
	AskedBy           string
	AskedByID         *uint
	QuestionMessageID *uint
	ReplyMessageID    *uint
	StopRequested     bool
	Instance          string
	HeartbeatAt       time.Time
	CreatedAt         time.Time
	FinishedAt        *time.Time
}

// TableName 指定表名。
func (Turn) TableName() string { return "conversation_turns" }

// TurnState 是页面看到的“进行中的回答”。
type TurnState struct {
	ID        uint      `json:"id"`
	Status    string    `json:"status"` // queued / running
	AskedBy   string    `json:"asked_by"`
	AskedByID *uint     `json:"asked_by_id,omitempty"`
	StartedAt time.Time `json:"started_at"`
	// Position 是排队时前面还有几个（只有本实例上的回答才知道）。
	Position int `json:"position,omitempty"`
	// Live 表示回答在本实例上，可以订阅实时进度；为 false 时页面定时刷新。
	Live bool `json:"live"`
	// CanStop 表示当前用户能不能停止它（自己问的；自动调查发起的，运维及以上可以停）。
	CanStop bool `json:"can_stop"`
}

// canStop 判断这个人能不能停止这个回答。
func (a Actor) canStop(askedByID *uint) bool {
	if a.All {
		return true
	}
	if askedByID == nil { // 自动调查、脚本发起的
		return a.CanStopSystem
	}
	return a.owns(askedByID)
}

// ---------- 本实例上的回答（内存） ----------

// liveTurn 是本实例上进行中的一个回答：保存到目前为止的进度事件，推送给订阅的页面。
type liveTurn struct {
	id             uint
	conversationID uint
	askedBy        string
	askedByID      *uint
	language       string // 提问人的界面语言：问题里看不出语言时答复用它（见 Actor.Language）
	startedAt      time.Time
	// forceKnowledge：用户点了“查知识库再答”，第一步必须检索知识库。
	forceKnowledge bool
	// knowledgeUnchecked：答复说了“知识库里没有”，但本轮没有检索知识库，来源里标出来。只在跑回答的 goroutine 里读写。
	knowledgeUnchecked bool
	// toolUses：接的 MCP 工具多、只给模型目录时，本轮带了完整说明的工具（开头预选的 + 模型加载的），记进来源。同上只在一个 goroutine 里读写。
	toolUses []evidence.ToolUse
	// queryModel：设定里指定了查询模型时，本轮查的过程用的模型（agent/phased.go），用量分开记。同上只在一个 goroutine 里读写。
	queryModel agent.ModelChoice
	// memory：本轮用的个人记忆（个人会话、有账号、环境打开了记忆时才有，usermemory.go）。同上只在一个 goroutine 里读写。
	memory *turnMemory
	cancel context.CancelCauseFunc
	// live 是回答途中从页面来的话（插话、回答卡片、对子 Agent 说话）；没人看着的回答为 nil（collab.go）。
	live *agent.Live
	// trace 是本轮的运行记录；result 是 Runner 的结果（答完存运行记录、进度用）。都只在跑回答的 goroutine 里写。
	trace  *agent.Trace
	result *agent.TurnResult
	// resume：用户点了“接着查”；restartRef：用户点进之前的子 Agent 对它说话（collab.go）。
	resume     bool
	restartRef string
	// traces 是运行记录节点的最新样子（同一个节点更新时替换，不越攒越多），单独放、不进 log：
	// 草稿清空时 log 会删改，节点不受影响。traceIndex 是节点编号 → 下标。都由 mu 保护。
	traces     []event.Event
	traceIndex map[string]int

	mu       sync.Mutex
	status   string
	position int
	log      []event.Event // 到目前为止的事件（连续的文字片段合并成一条，省内存）
	// activities 是本轮的小字提示（按 ID 合并），答完随答复存进 messages.activities。
	activities []event.Activity
	// draftRunes 是正文草稿目前有多少个字（新的小字提示按它定插在正文哪里）。清空草稿时归零。
	draftRunes int
	// pins 是这一轮里点了置顶的子 Agent（编号 → 谁点的），答完存下来；pinsClosed 是已经取走去存了，之后不再收（roster.go）。
	pins       map[string]string
	pinsClosed bool
	// subs 是正在看的页面；值为 true 表示看的人能停止这一轮（提问人，见 Actor.canStop），只有这种才算“有人看着”：
	// 共享会话里同事开着页面停不了它，不能让上限因此一直不生效。
	subs map[chan event.Event]bool
	// names 是这些页面各是谁开的（登录的用户名），答完、等卡片时用来判断提问的人在不在看（unseen.go）。
	names map[chan event.Event]string
	// toldCards 是已经提醒过提问人的询问卡片，每张只提醒一次（unseen.go）。
	toldCards []string
	finished  bool
	// lastWatched 是最后一个能停止这一轮的人的页面断开的时间（还没人看过时是开始时间）。有这样的页面在看时不用它。
	// 没人看着超过一段时间，页面关掉后的上限才生效（见 unwatched）。
	lastWatched time.Time
}

// unwatched 返回这个回答是不是已经没人看着超过 grace 了：没有能停止它的人在看（见 subs），
// 并且最后一个这样的页面断开已经超过 grace。
// 留 grace 是因为刷新页面、网络抖一下、切到别的会话再切回来都会短暂断开，这些不算“关掉页面”。
func (t *liveTurn) unwatched(grace time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.watchedLocked() && time.Since(t.lastWatched) >= grace
}

// watchedLocked 返回现在有没有能停止这一轮的人在看。调用方持有锁。
func (t *liveTurn) watchedLocked() bool {
	for _, canStop := range t.subs {
		if canStop {
			return true
		}
	}
	return false
}

// dropSub 断开一个订阅者。能停止这一轮的人里最后一个断开时记下时间。调用方持有锁。
func (t *liveTurn) dropSub(ch chan event.Event) {
	canStop := t.subs[ch]
	delete(t.subs, ch)
	delete(t.names, ch)
	close(ch)
	if canStop && !t.watchedLocked() {
		t.lastWatched = time.Now()
	}
}

// publish 记下一条事件并推给所有订阅者。订阅者积压太多（页面卡住或网络很慢）就断开它，页面会重新订阅补齐。
func (t *liveTurn) publish(e event.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	switch e.Type {
	case event.TypeQueued:
		if q, ok := e.Data.(event.Queued); ok {
			t.position = q.Position
		}
		t.replaceLast(event.TypeQueued, e)
	case event.TypeStarted:
		t.status, t.position = TurnRunning, 0
		t.log = append(t.log, e)
	case event.TypeAnswerDelta:
		if d, ok := e.Data.(event.AnswerDelta); ok {
			t.draftRunes += utf8.RuneCountInString(d.Text)
		}
		t.appendDelta(e)
	case event.TypeDraftReset:
		// 之前的文字只是中间想法：从记录里去掉，补发时就不用再发“清空”了。
		t.dropDraft()
	case event.TypeActivity:
		a, ok := e.Data.(event.Activity)
		if !ok {
			return
		}
		e.Data = t.mergeActivity(a)
		t.log = append(t.log, e)
	case event.TypeRetrying:
		t.replaceLast(event.TypeRetrying, e)
	case event.TypeThinking:
		// 每次调用模型最多一条；补发时只要最近的一条（页面据此显示“模型正在思考”）
		t.replaceLast(event.TypeThinking, e)
	case event.TypeTrace:
		// 同一个节点改了好几次（开始 → 结束）：补发时只要最新的
		n, ok := e.Data.(agent.TraceNode)
		if !ok {
			return
		}
		if t.traceIndex == nil {
			t.traceIndex = map[string]int{}
		}
		if i, seen := t.traceIndex[n.ID]; seen {
			t.traces[i] = e
		} else {
			t.traceIndex[n.ID] = len(t.traces)
			t.traces = append(t.traces, e)
		}
	case event.TypeThinkingDone:
		// 每次调用模型最多一条，全部留着：补发时页面把它们加起来显示“思考了 N 秒”
		t.log = append(t.log, e)
	default:
		t.log = append(t.log, e)
	}
	for ch := range t.subs {
		select {
		case ch <- e:
		default:
			t.dropSub(ch)
		}
	}
}

// dropDraft 清空草稿：去掉到目前为止的全部文字片段，和正看着的页面收到“清空”时一样。
// 不能只看最后一段：写到一半有人插话、弹出询问卡片时文字会被隔成几段，漏掉的那段刷新页面后又会冒出来。
// 小字提示、插话这些留着，小字提示挪到正文最前面。调用方持有锁。
func (t *liveTurn) dropDraft() {
	t.log = slices.DeleteFunc(t.log, func(e event.Event) bool { return e.Type == event.TypeAnswerDelta })
	t.draftRunes = 0
	// 草稿里的位置都作废了：已有的小字提示都放到正文最前面（补发的事件里也一样）
	for i := range t.activities {
		t.activities[i].Pos = 0
	}
	for i := range t.log {
		if a, ok := t.log[i].Data.(event.Activity); ok && t.log[i].Type == event.TypeActivity {
			a.Pos = 0
			t.log[i].Data = a
		}
	}
}

// mergeActivity 把一行小字提示合并进本轮：新的一行按当时的正文长度定位置，已有的按 ID 更新；
// 记录里同一行只留最新的一条事件（补发时页面直接拿到最新状态）。返回合并后的这一行。调用方持有锁。
func (t *liveTurn) mergeActivity(a event.Activity) event.Activity {
	if a.Pos == event.PosStart {
		a.Pos = 0
	} else {
		a.Pos = t.draftRunes
	}
	t.activities = event.MergeActivity(t.activities, a)
	for _, merged := range t.activities {
		if merged.ID == a.ID {
			a = merged
			break
		}
	}
	for i := len(t.log) - 1; i >= 0; i-- {
		if old, ok := t.log[i].Data.(event.Activity); ok && t.log[i].Type == event.TypeActivity && old.ID == a.ID {
			t.log = append(t.log[:i], t.log[i+1:]...)
			break
		}
	}
	return a
}

// activitySnapshot 返回本轮到目前为止的小字提示（副本），答完时存进答复。
func (t *liveTurn) activitySnapshot() []event.Activity {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]event.Activity(nil), t.activities...)
}

// reciteActivities 答完整理来源以后，把小字提示、询问卡片里的证据编号用 recite 换成答复里的；正开着的页面跟着更新这几行。
// Data 直接当文字换：编号前后没有引号，换完还是合法的 JSON。
func (t *liveTurn) reciteActivities(publish event.Sink, recite func(string) string) {
	for _, a := range t.activitySnapshot() {
		title, data := recite(a.Title), recite(string(a.Data))
		if title == a.Title && data == string(a.Data) {
			continue
		}
		a.Title, a.Data = title, json.RawMessage(data)
		publish(event.Event{Type: event.TypeActivity, Data: a})
	}
}

// appendDelta 把文字片段接到上一条文字后面（逐字输出时片段很多，合并后补发更快）。
func (t *liveTurn) appendDelta(e event.Event) {
	if n := len(t.log); n > 0 && t.log[n-1].Type == event.TypeAnswerDelta {
		prev, _ := t.log[n-1].Data.(event.AnswerDelta)
		next, _ := e.Data.(event.AnswerDelta)
		t.log[n-1] = event.Event{Type: event.TypeAnswerDelta, Data: event.AnswerDelta{Text: prev.Text + next.Text}}
		return
	}
	t.log = append(t.log, e)
}

// replaceLast 同一类状态事件（排队位置、重试提示）只保留最新一条。
func (t *liveTurn) replaceLast(typ event.Type, e event.Event) {
	for i := len(t.log) - 1; i >= 0; i-- {
		if t.log[i].Type == typ {
			t.log = append(t.log[:i], t.log[i+1:]...)
			break
		}
	}
	t.log = append(t.log, e)
}

// viewers 返回现在谁的页面正看着这一轮（同一个人开几个页面会出现几次）。
func (t *liveTurn) viewers() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Collect(maps.Values(t.names))
}

// subscribe 返回到目前为止的事件，并开始接收之后的事件。两步在同一把锁里完成，不会漏也不会重复。
// name 是谁在看；canStop 表示他能不能停止这一轮（Actor.canStop）：只有能停的人在看才算“有人看着”（unwatched）。
func (t *liveTurn) subscribe(name string, canStop bool) ([]event.Event, <-chan event.Event, func(), error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.finished {
		return nil, nil, nil, ErrNoTurn
	}
	// 运行记录节点放在后面（页面按节点编号合并，顺序无所谓）
	snapshot := append(append([]event.Event(nil), t.log...), t.traces...)
	// 补发的事件带上“过去了多久”，页面上的计时接着原来的时间算（刷新、重新进入页面时不从 0 重来）
	now := time.Now()
	for i := range snapshot {
		if !snapshot[i].At.IsZero() {
			snapshot[i].AgoMS = max(now.Sub(snapshot[i].At).Milliseconds(), 0)
		}
	}
	ch := make(chan event.Event, subscriberQueue)
	t.subs[ch] = canStop
	if t.names == nil {
		t.names = map[chan event.Event]string{}
	}
	t.names[ch] = name
	unsubscribe := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if _, ok := t.subs[ch]; ok {
			t.dropSub(ch)
		}
	}
	return snapshot, ch, unsubscribe, nil
}

// finish 回答结束：断开所有订阅者（结束前已经推送过 done）。
func (t *liveTurn) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finished = true
	for ch := range t.subs {
		close(ch)
	}
	t.subs, t.names = nil, nil
}

// state 返回页面看到的状态。
func (t *liveTurn) state() *TurnState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return &TurnState{ID: t.id, Status: t.status, AskedBy: t.askedBy, AskedByID: t.askedByID,
		StartedAt: t.startedAt, Position: t.position, Live: true}
}

// ---------- 回答的登记（数据库 + 内存） ----------

// turnRegistry 管理所有回答：数据库里的锁和状态，本实例上的内存进度。
type turnRegistry struct {
	db       *gorm.DB
	instance string // 主机名/进程号

	mu   sync.Mutex
	live map[uint]*liveTurn // 会话编号 → 本实例上进行中的回答
	wg   sync.WaitGroup     // 本实例上还没结束的回答和后台任务，服务停止时等它们保存完
}

func newTurnRegistry(db *gorm.DB) *turnRegistry {
	host, _ := os.Hostname()
	return &turnRegistry{db: db, instance: fmt.Sprintf("%s/%d", host, os.Getpid()), live: map[uint]*liveTurn{}}
}

// cardWaiting 数本实例上有询问卡片在等回答的回答：这个人问的有几个、一共几个。
func (r *turnRegistry) cardWaiting(askedByID *uint) (mine, total int) {
	r.mu.Lock()
	turns := make([]*liveTurn, 0, len(r.live))
	for _, t := range r.live {
		turns = append(turns, t)
	}
	r.mu.Unlock()
	for _, t := range turns {
		if t.live == nil || t.live.WaitingCards() == 0 {
			continue
		}
		total++
		if askedByID != nil && t.askedByID != nil && *t.askedByID == *askedByID {
			mine++
		}
	}
	return mine, total
}

// begin 占住会话并保存问题：在一个事务里插入回答记录（唯一索引保证同一会话只有一个进行中的）、保存用户的问题。
// 会话被一个已经中断的回答占着（心跳太久没更新）时，先把它收尾再占。
// cancel 用来停止这个回答（Stop 时以 errStopped 为原因调用）。
//
// live 是网页回答从页面来的输入（插话、卡片），没人看着的回答为 nil。登记之前就放进去：别的回答会读它（cardWaiting）。
func (r *turnRegistry) begin(ctx context.Context, conv *Conversation, a Actor, question string, attachmentIDs []uint,
	cancel context.CancelCauseFunc, live *agent.Live) (*liveTurn, *Message, error) {
	for attempt := 0; attempt < 2; attempt++ {
		t, msg, err := r.tryBegin(ctx, conv, a, question, attachmentIDs, cancel, live)
		if err == nil {
			return t, msg, nil
		}
		if !errors.Is(err, ErrTurnRunning) || attempt > 0 {
			return nil, nil, err
		}
		// 会话被占着：看看占着它的回答是不是已经中断了。
		if cleaned, cerr := r.reapConversation(ctx, conv.ID); cerr != nil || !cleaned {
			return nil, nil, err
		}
	}
	return nil, nil, ErrTurnRunning
}

func (r *turnRegistry) tryBegin(ctx context.Context, conv *Conversation, a Actor, question string, attachmentIDs []uint,
	cancel context.CancelCauseFunc, live *agent.Live) (*liveTurn, *Message, error) {
	askedBy, askedByID := a.askedBy()
	now := time.Now()
	row := &Turn{ConversationID: conv.ID, Status: TurnQueued, AskedBy: askedBy, AskedByID: askedByID,
		Instance: r.instance, HeartbeatAt: now, CreatedAt: now}
	msg := &Message{ConversationID: conv.ID, Role: RoleUser, Content: question, AskedBy: askedBy, AskedByID: askedByID}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(row).Error; err != nil {
			if storage.IsUniqueViolation(err) {
				return ErrTurnRunning
			}
			return fmt.Errorf("登记回答失败: %w", err)
		}
		if err := tx.Create(msg).Error; err != nil {
			return fmt.Errorf("保存问题失败: %w", err)
		}
		if err := bindAttachments(tx, conv.ID, msg.ID, attachmentIDs); err != nil {
			return err
		}
		return tx.Model(row).UpdateColumn("question_message_id", msg.ID).Error
	})
	if err != nil {
		return nil, nil, err
	}
	t := &liveTurn{id: row.ID, conversationID: conv.ID, askedBy: askedBy, askedByID: askedByID, language: a.Language,
		startedAt: now, status: TurnQueued, cancel: cancel, subs: map[chan event.Event]bool{}, lastWatched: now, live: live}
	r.mu.Lock()
	r.live[conv.ID] = t
	r.mu.Unlock()
	return t, msg, nil
}

// markRunning 排到了，开始回答。
func (r *turnRegistry) markRunning(ctx context.Context, t *liveTurn) {
	r.db.WithContext(ctx).Model(&Turn{}).Where("id = ?", t.id).
		UpdateColumns(map[string]any{"status": TurnRunning, "heartbeat_at": time.Now()})
}

// end 回答结束：记下最终状态和答复编号，从内存里拿掉，断开订阅者。
// 先写数据库再拿掉内存：页面这时重新载入，要么还看得到进行中，要么已经看得到答复，不会两头落空。
func (r *turnRegistry) end(t *liveTurn, status string, replyID uint) {
	updates := map[string]any{"status": status, "finished_at": time.Now()}
	if replyID != 0 {
		updates["reply_message_id"] = replyID
	}
	if err := r.db.Model(&Turn{}).Where("id = ?", t.id).UpdateColumns(updates).Error; err != nil {
		log.Printf("警告：更新回答 #%d 的状态失败：%v", t.id, err)
	}
	r.mu.Lock()
	if r.live[t.conversationID] == t {
		delete(r.live, t.conversationID)
	}
	r.mu.Unlock()
	t.finish()
}

// local 返回本实例上这个会话进行中的回答。
func (r *turnRegistry) local(conversationID uint) *liveTurn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.live[conversationID]
}

// active 读数据库里这个会话进行中的回答，没有时返回 nil。
func (r *turnRegistry) active(ctx context.Context, conversationID uint) (*Turn, error) {
	var row Turn
	err := r.db.WithContext(ctx).Where("conversation_id = ? AND status IN ?", conversationID, activeStatuses).
		Order("id DESC").Limit(1).Find(&row).Error
	if err != nil {
		return nil, err
	}
	if row.ID == 0 {
		return nil, nil
	}
	return &row, nil
}

// state 返回这个会话进行中的回答，没有时返回 nil。
func (r *turnRegistry) state(ctx context.Context, conversationID uint) (*TurnState, error) {
	if t := r.local(conversationID); t != nil {
		return t.state(), nil
	}
	row, err := r.active(ctx, conversationID)
	if err != nil || row == nil {
		return nil, err
	}
	if r.stale(row) {
		// 已经中断但还没被收尾：顺手收尾，页面上就不会一直显示“回答中”。
		if cleaned, _ := r.reapConversation(ctx, conversationID); cleaned {
			return nil, nil
		}
	}
	return &TurnState{ID: row.ID, Status: row.Status, AskedBy: row.AskedBy, AskedByID: row.AskedByID, StartedAt: row.CreatedAt}, nil
}

// requestStop 停止一个回答：记下停止请求（别的实例上的回答靠它停），本实例上的立即取消。
func (r *turnRegistry) requestStop(ctx context.Context, a Actor, conversationID uint) error {
	row, err := r.active(ctx, conversationID)
	if err != nil {
		return err
	}
	if row == nil {
		return ErrNoTurn
	}
	if !a.canStop(row.AskedByID) {
		return ErrStopForbidden
	}
	if err := r.db.WithContext(ctx).Model(&Turn{}).Where("id = ?", row.ID).UpdateColumn("stop_requested", true).Error; err != nil {
		return fmt.Errorf("记录停止请求失败: %w", err)
	}
	if t := r.local(conversationID); t != nil && t.id == row.ID {
		t.cancel(errStopped)
	}
	return nil
}

// watch 在回答进行期间定时写心跳、查看有没有别的实例发来的停止请求。回答结束（ctx 取消）时退出。
func (r *turnRegistry) watch(ctx context.Context, t *liveTurn) {
	stopTicker := time.NewTicker(stopCheckEvery)
	defer stopTicker.Stop()
	lastBeat := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-stopTicker.C:
			updates := map[string]any{}
			if now.Sub(lastBeat) >= heartbeatEvery {
				updates["heartbeat_at"], lastBeat = now, now
			}
			if len(updates) > 0 {
				r.db.WithContext(ctx).Model(&Turn{}).Where("id = ?", t.id).UpdateColumns(updates)
			}
			var stop bool
			if err := r.db.WithContext(ctx).Model(&Turn{}).Where("id = ?", t.id).
				Pluck("stop_requested", &stop).Error; err == nil && stop {
				t.cancel(errStopped)
			}
		}
	}
}

// stale 判断一个进行中的回答是不是已经中断了：本实例上没有它，并且
// 心跳太久没更新，或者它所在的进程就在这台机器上、但已经不在了（服务重启后马上就能判断，不用等心跳超时）。
func (r *turnRegistry) stale(row *Turn) bool {
	if t := r.local(row.ConversationID); t != nil && t.id == row.ID {
		return false
	}
	if time.Since(row.HeartbeatAt) > staleAfter {
		return true
	}
	host, pid := splitInstance(row.Instance)
	myHost, _ := os.Hostname()
	return host == myHost && pid > 0 && !processAlive(pid)
}

// reapConversation 把这个会话上已经中断的回答收尾，返回是否收了尾。
func (r *turnRegistry) reapConversation(ctx context.Context, conversationID uint) (bool, error) {
	row, err := r.active(ctx, conversationID)
	if err != nil || row == nil {
		return false, err
	}
	if !r.stale(row) {
		return false, nil
	}
	return r.interrupt(ctx, row)
}

// Answering 判断一个会话是不是还在回答；答完不到 grace 的也算（调用方可能正在保存结果），中断的不算。
func (s *Service) Answering(ctx context.Context, conversationID uint, grace time.Duration) (bool, error) {
	if _, err := s.turns.reapConversation(ctx, conversationID); err != nil {
		return false, err
	}
	var n int64
	err := s.db.WithContext(ctx).Model(&Turn{}).Where("conversation_id = ? AND (status IN ? OR (status <> ? AND finished_at > ?))",
		conversationID, activeStatuses, TurnInterrupted, time.Now().Add(-grace)).Count(&n).Error
	return n > 0, err
}

// interrupt 把一个已经中断的回答收尾：状态改成 interrupted，写一条说明的答复。
// 用带条件的更新，多个实例同时发现时只有一个会写答复。
func (r *turnRegistry) interrupt(ctx context.Context, row *Turn) (bool, error) {
	done := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		res := tx.Model(&Turn{}).Where("id = ? AND status IN ?", row.ID, activeStatuses).
			UpdateColumns(map[string]any{"status": TurnInterrupted, "finished_at": now})
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error
		}
		reply := &Message{ConversationID: row.ConversationID, Role: RoleAssistant, Stopped: true,
			Error: "这次回答中断了：服务重启或异常退出，没有保存到结果。请重新提问。"}
		if err := tx.Create(reply).Error; err != nil {
			return err
		}
		done = true
		return tx.Model(&Turn{}).Where("id = ?", row.ID).UpdateColumn("reply_message_id", reply.ID).Error
	})
	if done {
		log.Printf("回答 #%d（会话 #%d，%s 问的）已中断，已收尾", row.ID, row.ConversationID, row.AskedBy)
	}
	return done, err
}

// sweep 定时检查所有进行中的回答，收尾已经中断的。服务启动时先检查一次。
func (r *turnRegistry) sweep(ctx context.Context) {
	reapAll := func() {
		var rows []Turn
		if err := r.db.WithContext(ctx).Where("status IN ?", activeStatuses).Find(&rows).Error; err != nil {
			return
		}
		for i := range rows {
			if r.stale(&rows[i]) {
				if _, err := r.interrupt(ctx, &rows[i]); err != nil && ctx.Err() == nil {
					log.Printf("警告：收尾中断的回答 #%d 失败：%v", rows[i].ID, err)
				}
			}
		}
	}
	reapAll()
	ticker := time.NewTicker(sweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reapAll()
		}
	}
}

// splitInstance 把“主机名/进程号”拆开。
func splitInstance(instance string) (string, int) {
	i := strings.LastIndex(instance, "/")
	if i < 0 {
		return instance, 0
	}
	pid, _ := strconv.Atoi(instance[i+1:])
	return instance[:i], pid
}

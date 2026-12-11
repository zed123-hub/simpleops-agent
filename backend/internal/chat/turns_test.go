package chat

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/event"
)

// blockingModel 是一个“想多久就多久”的假模型：每次调用先通知 started，再等 release 关闭（或回答被停止），
// 然后直接给出最终答复。用来把回答卡在进行中，测试排队、并发和停止。
type blockingModel struct {
	started chan string // 每次调用时送出最后一条用户消息
	release chan struct{}
	answer  string
}

func newBlockingModel() *blockingModel {
	return &blockingModel{started: make(chan string, 16), release: make(chan struct{}), answer: "好了。"}
}

func (m *blockingModel) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *blockingModel) Generate(ctx context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.started <- input[len(input)-1].Content
	select {
	case <-m.release:
		return schema.AssistantMessage(m.answer, nil), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *blockingModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// useBlocking 把测试环境换成 blockingModel，并设定全局同时回答的名额。
func (env *testEnv) useBlocking(limit int) *blockingModel {
	m := newBlockingModel()
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "block"), false)
	env.service.gate = newGate(limit)
	return m
}

// waitIdle 等会话里的回答结束。
func waitIdle(t *testing.T, s *Service, conversationID uint) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if state, err := s.turns.state(context.Background(), conversationID); err == nil && state == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("会话 #%d 的回答 10 秒内没有结束", conversationID)
}

// 普通会话只有主人能用：别人看不到、按编号访问也当作不存在；故障调查会话全队共享；安装令牌能看全部。
func TestConversationsBelongToOwner(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	other := Actor{UserID: 2, Name: "lisi"}
	script := Actor{Name: "安装令牌", All: true}

	mine, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "我的")
	if mine.OwnerID == nil || *mine.OwnerID != 1 || mine.OwnerName == nil || *mine.OwnerName != "zhangsan" {
		t.Fatalf("会话应记下主人，得到 %+v", mine)
	}
	if list, _ := env.service.ListConversations(ctx, other, env.scope); len(list) != 0 {
		t.Fatalf("别人不应看到我的会话，得到 %+v", list)
	}
	if _, err := env.service.ListMessages(ctx, other, mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人按编号打开应当作不存在，得到 %v", err)
	}
	if _, err := env.service.StartTurn(ctx, other, mine.ID, "偷偷问一句"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人不能在我的会话里提问，得到 %v", err)
	}
	if err := env.service.DeleteConversation(ctx, other, mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人不能删我的会话，得到 %v", err)
	}
	if list, _ := env.service.ListConversations(ctx, script, env.scope); len(list) != 1 {
		t.Fatalf("安装令牌应能看到全部会话，得到 %+v", list)
	}

	// 文件夹也一样：别人看不到，也不能把会话移进别人的文件夹。
	folder, _ := env.service.CreateFolder(ctx, env.actor, env.scope, "巡检")
	if folders, _ := env.service.ListFolders(ctx, other, env.scope); len(folders) != 0 {
		t.Fatalf("别人不应看到我的文件夹，得到 %+v", folders)
	}
	if _, err := env.service.CreateFolder(ctx, other, env.scope, "巡检"); err != nil {
		t.Fatalf("不同的人可以有同名文件夹：%v", err)
	}
	theirs, _ := env.service.CreateConversation(ctx, other, env.scope, "他的")
	if _, err := env.service.MoveConversation(ctx, other, theirs.ID, folder.ID); !errors.Is(err, ErrFolderNotFound) {
		t.Fatalf("不能移进别人的文件夹，得到 %v", err)
	}

	// 故障调查会话：谁都能看、能追问，提问人记下来。
	inc, _ := env.service.CreateIncidentConversation(ctx, env.scope, "故障 #1")
	reply, err := env.service.Ask(ctx, other, inc.ID, "你好", func(event.Event) {})
	if err != nil {
		t.Fatalf("故障调查会话应全队共享：%v", err)
	}
	transcript, _ := env.service.ListMessages(ctx, env.actor, inc.ID)
	if len(transcript.Messages) != 2 || transcript.Messages[0].AskedBy != "lisi" || reply.Role != RoleAssistant {
		t.Fatalf("应记下提问人 lisi，得到 %+v", transcript.Messages)
	}
}

// 同一个会话同时只答一个问题；回答在后台进行，订阅能补发进度；答完可以接着问。
func TestOneTurnPerConversation(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := env.useBlocking(0)
	env.service.Start(ctx)
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "第一个问题"); err != nil {
		t.Fatal(err)
	}
	<-m.started
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "第二个问题"); !errors.Is(err, ErrTurnRunning) {
		t.Fatalf("回答进行中再问应被拒绝，得到 %v", err)
	}
	state, _ := env.service.CurrentTurn(ctx, env.actor, conv.ID)
	if state == nil || state.Status != TurnRunning || !state.Live || !state.CanStop || state.AskedBy != "zhangsan" {
		t.Fatalf("应看到进行中的回答，得到 %+v", state)
	}

	// 中途订阅：先补发到目前为止的事件（至少有 started），答完后 channel 关闭，最后一条是 done。
	snapshot, events, unsubscribe, err := env.service.Subscribe(ctx, env.actor, conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubscribe()
	if len(snapshot) == 0 || snapshot[0].Type != event.TypeStarted {
		t.Fatalf("补发的事件应从 started 开始，得到 %+v", snapshot)
	}
	close(m.release)
	var last event.Event
	for e := range events {
		last = e
	}
	if last.Type != event.TypeDone {
		t.Fatalf("最后一条事件应是 done，得到 %+v", last)
	}
	waitIdle(t, env.service, conv.ID)

	if _, _, _, err := env.service.Subscribe(ctx, env.actor, conv.ID); !errors.Is(err, ErrNoTurn) {
		t.Fatalf("答完后订阅应返回 ErrNoTurn，得到 %v", err)
	}
	if _, err := env.service.StartTurn(ctx, env.actor, conv.ID, "第二个问题"); err != nil {
		t.Fatalf("答完后应能接着问：%v", err)
	}
	waitIdle(t, env.service, conv.ID)
	transcript, _ := env.service.ListMessages(ctx, env.actor, conv.ID)
	if len(transcript.Messages) != 4 || transcript.Turn != nil {
		t.Fatalf("应有两问两答、没有进行中的回答，得到 %d 条 %+v", len(transcript.Messages), transcript.Turn)
	}
}

// 停止：只能停自己问的；自动调查发起的，运维及以上可以停。停止后保存“已手动停止”的答复。
func TestStopTurnPermissions(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := env.useBlocking(0)
	env.service.Start(ctx)
	inc, _ := env.service.CreateIncidentConversation(ctx, env.scope, "故障 #2")
	other := Actor{UserID: 2, Name: "lisi"}

	if _, err := env.service.StartTurn(ctx, env.actor, inc.ID, "帮我看看"); err != nil {
		t.Fatal(err)
	}
	<-m.started
	if err := env.service.Stop(ctx, other, inc.ID); !errors.Is(err, ErrStopForbidden) {
		t.Fatalf("不能停止别人问的问题，得到 %v", err)
	}
	if err := env.service.Stop(ctx, env.actor, inc.ID); err != nil {
		t.Fatalf("自己问的应能停止：%v", err)
	}
	waitIdle(t, env.service, inc.ID)
	transcript, _ := env.service.ListMessages(ctx, env.actor, inc.ID)
	last := transcript.Messages[len(transcript.Messages)-1]
	if !last.Stopped || !strings.Contains(last.Content, "已手动停止") {
		t.Fatalf("应保存已停止的答复，得到 %+v", last)
	}

	// 自动调查发起的回答：只读角色不能停，运维可以停。
	done := make(chan error, 1)
	go func() {
		_, err := env.service.AskWithLimits(ctx, inc.ID, "自动调查", func(event.Event) {}, agent.Limits{MaxIterations: 3, MaxTokens: 1000})
		done <- err
	}()
	<-m.started
	if err := env.service.Stop(ctx, Actor{UserID: 3, Name: "viewer"}, inc.ID); !errors.Is(err, ErrStopForbidden) {
		t.Fatalf("只读角色不能停自动调查，得到 %v", err)
	}
	if err := env.service.Stop(ctx, Actor{UserID: 4, Name: "ops", CanStopSystem: true}, inc.ID); err != nil {
		t.Fatalf("运维应能停止自动调查：%v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("被停止的自动调查不应报错：%v", err)
	}
}

// 全局名额满了时排队，页面收到 queued（前面还有几个），轮到后开始。
func TestTurnsQueueWhenBusy(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	m := env.useBlocking(1)
	env.service.Start(ctx)
	a, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "a")
	b, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "b")

	env.service.StartTurn(ctx, env.actor, a.ID, "先问")
	<-m.started
	env.service.StartTurn(ctx, env.actor, b.ID, "后问")
	var state *TurnState
	for i := 0; i < 100; i++ {
		if state, _ = env.service.CurrentTurn(ctx, env.actor, b.ID); state != nil && state.Position == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if state == nil || state.Status != TurnQueued || state.Position != 1 {
		t.Fatalf("第二个回答应在排队、前面还有 1 个，得到 %+v", state)
	}
	snapshot, _, unsubscribe, _ := env.service.Subscribe(ctx, env.actor, b.ID)
	unsubscribe()
	if len(snapshot) != 1 || snapshot[0].Type != event.TypeQueued {
		t.Fatalf("排队时补发的应是 queued，得到 %+v", snapshot)
	}
	close(m.release)
	waitIdle(t, env.service, a.ID)
	waitIdle(t, env.service, b.ID)
	if running, waiting := env.service.gate.stats(); running != 0 || waiting != 0 {
		t.Fatalf("答完后名额应全部归还，得到 running=%d waiting=%d", running, waiting)
	}
}

// 实例崩溃留下的“进行中”回答：心跳超时后收尾，写一条“回答中断”的答复，会话恢复可用。
func TestStaleTurnIsReaped(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	env.service.db.Create(&Turn{ConversationID: conv.ID, Status: TurnRunning, AskedBy: "zhangsan",
		Instance: "another-host/123", HeartbeatAt: time.Now().Add(-time.Minute), CreatedAt: time.Now().Add(-time.Minute)})

	if _, err := env.service.Ask(ctx, env.actor, conv.ID, "还在吗", func(event.Event) {}); err != nil {
		t.Fatalf("中断的回答应被收尾，之后能正常提问：%v", err)
	}
	transcript, _ := env.service.ListMessages(ctx, env.actor, conv.ID)
	if len(transcript.Messages) != 3 || !strings.Contains(transcript.Messages[0].Error, "中断") {
		t.Fatalf("应先有一条“回答中断”的答复，再是新的一问一答，得到 %+v", transcript.Messages)
	}
	var statuses []string
	env.service.db.Model(&Turn{}).Where("conversation_id = ?", conv.ID).Order("id").Pluck("status", &statuses)
	if len(statuses) != 2 || statuses[0] != TurnInterrupted || statuses[1] != TurnDone {
		t.Fatalf("回答记录的状态不对：%v", statuses)
	}
}

// gate 的名额先来先得，放弃排队的人不占名额。
func TestGateIsFIFO(t *testing.T) {
	g := newGate(1)
	release, _, _ := g.acquire(context.Background(), nil)
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	ready := make(chan struct{})
	cancelled, cancel := context.WithCancel(context.Background())
	for i := 1; i <= 3; i++ {
		ctx := context.Background()
		if i == 2 {
			ctx = cancelled
		}
		wg.Add(1)
		go func(i int, ctx context.Context) {
			defer wg.Done()
			r, _, err := g.acquire(ctx, func(int) {})
			if err != nil {
				return
			}
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			r()
		}(i, ctx)
		for { // 等它排进队，保证顺序
			if _, waiting := g.stats(); waiting == i {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	close(ready)
	cancel() // 第 2 个放弃排队
	for {
		if _, waiting := g.stats(); waiting == 2 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	release()
	wg.Wait()
	if len(order) != 2 || order[0] != 1 || order[1] != 3 {
		t.Fatalf("应按先来后到、跳过放弃的人，得到 %v", order)
	}
	if running, waiting := g.stats(); running != 0 || waiting != 0 {
		t.Fatalf("名额应全部归还，得到 %d %d", running, waiting)
	}
}

// 管理员改名额：调大马上放排队的人进来；调小不打断正在回答的，等降到新名额以下才放下一个。
func TestGateSetLimit(t *testing.T) {
	g := newGate(1)
	first, _, _ := g.acquire(context.Background(), nil)
	got := make(chan func(), 3)
	for i := 0; i < 3; i++ {
		go func() {
			r, _, err := g.acquire(context.Background(), nil)
			if err == nil {
				got <- r
			}
		}()
	}
	waitFor := func(running, waiting int) {
		t.Helper()
		for i := 0; i < 2000; i++ {
			if r, w := g.stats(); r == running && w == waiting {
				return
			}
			time.Sleep(time.Millisecond)
		}
		r, w := g.stats()
		t.Fatalf("应为 %d 个在回答、%d 个排队，实际 %d、%d", running, waiting, r, w)
	}
	waitFor(1, 3)

	g.setLimit(3) // 调大：放两个进来
	waitFor(3, 1)
	a, b := <-got, <-got

	g.setLimit(1) // 调小：3 个在回答的不打断
	waitFor(3, 1)
	first() // 3 → 2，仍超过名额，不放人
	waitFor(2, 1)
	a() // 2 → 1，等于名额，仍不放人
	waitFor(1, 1)
	b() // 归还时正好在名额内：转交给排队的人
	waitFor(1, 0)
	(<-got)()
	waitFor(0, 0)
}

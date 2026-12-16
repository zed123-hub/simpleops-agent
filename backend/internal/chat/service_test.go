package chat

// 这是“最小闭环”的端到端测试：
// 用演示模型 + 假的 Prometheus + 临时 SQLite，完整跑一遍
// “提问 → Eino Agent 调用工具 → 生成证据 → 答复底部附上来源”，并检查每个环节。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/knowledge/knowledgetest"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/event"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/jobs"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
	"github.com/zed123-hub/simpleops-agent/internal/secretbox"
)

// testEnv 是测试用的一整套服务。
type testEnv struct {
	service   *Service
	knowledge *rag.Service
	scope     inventory.Scope
	actor     Actor // 测试里提问的人（账号 1）
}

// newTestEnv 组装测试环境。streaming 控制演示模型是否逐字输出。
func newTestEnv(t *testing.T, streaming bool) *testEnv {
	t.Helper()

	// 假的 Prometheus：任何区间查询都返回一条 CPU 序列。
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().Unix()
		fmt.Fprintf(w, `{"status":"success","data":{"resultType":"matrix","result":[
			{"metric":{"instance":"localhost:9100"},"values":[[%d,"10"],[%d,"42.5"],[%d,"20"]]}]}}`,
			now-120, now-60, now)
	}))
	t.Cleanup(prom.Close)

	inv, err := inventory.Parse([]byte(fmt.Sprintf(`{
	  "version": 1,
	  "projects": [{"id": "demo", "name": "演示项目", "environments": [{
	    "id": "dev", "name": "开发环境", "timezone": "Asia/Tokyo",
	    "hosts": [{"id": "vm-01", "name": "虚拟机", "address": "127.0.0.1",
	      "ssh": {"user": "simpleops_ro", "auth_method": "password", "credential_ref": "env:NOT_SET",
	              "insecure_skip_host_key_check": true}}],
	    "middlewares": [
	      {"id": "prometheus", "type": "prometheus", "name": "Prometheus", "url": %q,
	       "auth": {"method": "none"}, "grafana_link": {"grafana_id": "grafana", "datasource_uid": "prom"}},
	      {"id": "grafana", "type": "grafana", "name": "Grafana", "url": "http://grafana.local:3000",
	       "auth": {"method": "none"}}
	    ]}]}]}`, prom.URL)))
	if err != nil {
		t.Fatal(err)
	}

	db := storagetest.Gorm(t)

	sealer, err := secretbox.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// 自家知识库在另一个程序、另一个数据库里：测试里用本地的 rag.Service（知识库自己的库）代替，经 knowledgetest 接给 Agent。
	kbDB := storagetest.GormKnowledge(t)
	knowledgeService := rag.NewService(rag.Options{DB: kbDB, Queue: jobs.NewPGQueue(kbDB), Sealer: sealer})
	deps := tools.Deps{
		Inventory:         inv,
		SSH:               sshexec.NewExecutor(5*time.Second, 64*1024, 2),
		Knowledge:         knowledgetest.Searcher{KB: knowledgeService},
		PrometheusTimeout: 5 * time.Second,
	}
	runner := agent.NewRunner(agent.FixedModel(agent.NewDemoModel(), "demo"), streaming)
	return &testEnv{
		service:   NewService(db, inv, runner, deps, Options{}, agent.Limits{}, Settings{}),
		knowledge: knowledgeService,
		scope:     inventory.Scope{ProjectID: "demo", Environment: "dev"},
		actor:     Actor{UserID: 1, Name: "zhangsan", CanStopSystem: true},
	}
}

// eventLog 收集推送出来的事件（工具可能并发执行，所以加锁）。
type eventLog struct {
	mu     sync.Mutex
	events []event.Event
}

func (l *eventLog) sink(e event.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}

func (l *eventLog) types() []event.Type {
	l.mu.Lock()
	defer l.mu.Unlock()
	var result []event.Type
	for _, e := range l.events {
		result = append(result, e.Type)
	}
	return result
}

func TestAskMetricsQuestionProducesEvidenceAndGrafanaLink(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			env := newTestEnv(t, streaming)
			ctx := context.Background()
			conv, err := env.service.CreateConversation(ctx, env.actor, env.scope, "")
			if err != nil {
				t.Fatal(err)
			}

			log := &eventLog{}
			reply, err := env.service.Ask(ctx, env.actor, conv.ID, "最近一小时 CPU 使用率怎么样？", log.sink)
			if err != nil {
				t.Fatalf("提问失败: %v", err)
			}

			// 事件顺序：开始 → 工具开始 → 工具结束 → … → 结束。
			types := log.types()
			if types[0] != event.TypeStarted || types[len(types)-1] != event.TypeDone {
				t.Fatalf("事件顺序不对: %v", types)
			}
			if !containsType(types, event.TypeToolStart) || !containsType(types, event.TypeToolEnd) {
				t.Fatalf("应有工具调用事件: %v", types)
			}

			// 来源由程序根据真实证据生成。
			sources := reply.Sources
			if sources == nil || sources.Unknown || len(sources.Items) != 1 {
				t.Fatalf("应有 1 条证据，得到 %+v", sources)
			}
			item := sources.Items[0]
			if item.ID != "E1" || item.Status != "ok" || item.Target != "demo/dev/prometheus" {
				t.Fatalf("证据内容不对: %+v", item)
			}
			if item.RangeStart == nil || item.RangeEnd == nil {
				t.Fatal("区间查询的证据应记录时间段")
			}
			if !strings.HasPrefix(item.Link, "http://grafana.local:3000/explore?") {
				t.Fatalf("应生成 Grafana 链接，得到 %q", item.Link)
			}
			if !strings.Contains(item.Summary, "42.5") {
				t.Fatalf("摘要应包含最大值 42.5，得到 %q", item.Summary)
			}
			if !strings.Contains(reply.Content, "[E1]") {
				t.Fatalf("答复应引用 [E1]，得到 %q", reply.Content)
			}

			// 消息已保存，可以回看。
			transcript, _ := env.service.ListMessages(ctx, env.actor, conv.ID)
			messages := transcript.Messages
			if len(messages) != 2 || messages[1].Sources == nil || len(messages[1].Steps) != 1 {
				t.Fatalf("应保存问题和带来源的答复，得到 %+v", messages)
			}
		})
	}
}

func TestAskWithoutToolsMarksSourcesUnknown(t *testing.T) {
	env := newTestEnv(t, true)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "你好", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if !reply.Sources.Unknown {
		t.Fatalf("没有查询任何数据时，来源应为“未知”，得到 %+v", reply.Sources)
	}
}

func TestAskKnowledgeQuestionLinksToDocument(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	_, err := env.knowledge.CreateDocument(ctx, rag.DocumentInput{
		ProjectID: "demo", Title: "运维手册",
		Content: "# 磁盘满\n\n先用 df -h 找到满的分区，再用 du -sh 找大文件。\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "磁盘满了怎么处理？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Sources.Items) == 0 || !strings.HasPrefix(reply.Sources.Items[0].Link, "/knowledge/") {
		t.Fatalf("知识库来源应带原文链接，得到 %+v", reply.Sources.Items)
	}
	if ref := reply.Sources.Items[0].Knowledge; ref == nil || ref.VersionNo != 1 || ref.StartLine == 0 {
		t.Fatalf("知识库来源应记下文档版本和行号，得到 %+v", ref)
	}
}

func TestAskCommandFailureIsReportedNotHidden(t *testing.T) {
	// 主机的 SSH 凭据没有配置：命令执行失败，但这轮对话不应中断，失败要出现在来源里。
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "磁盘还剩多少空间？", (&eventLog{}).sink)
	if err != nil {
		t.Fatal(err)
	}
	items := reply.Sources.Items
	if len(items) != 2 || items[1].Status != "error" || items[1].Error == "" {
		t.Fatalf("第二条证据应是失败的命令执行并带原因，得到 %+v", items)
	}
}

func containsType(types []event.Type, want event.Type) bool {
	for _, t := range types {
		if t == want {
			return true
		}
	}
	return false
}

// loopModel 是一个“停不下来”的假模型：每次都要求再查一次资源清单。
//   - 收到“上限”的提示（这时程序不再提供工具）时，写阶段性答复；
//   - finishAfter > 0 时，调用这么多次工具后给出最终答复；
//   - tokensPerCall 是每次报告的 token 用量；
//   - onCall 在每次调用时执行（用来模拟用户中途点“停止”）。
type loopModel struct {
	// mu 保护 calls：达到上限时 Eino 那边的调用可能还没退出，阶段性答复又在另一个协程里调用模型。
	mu            sync.Mutex
	calls         int
	finishAfter   int
	tokensPerCall int
	onCall        func(n int) error
}

func (m *loopModel) WithTools(_ []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	return m, nil
}

func (m *loopModel) Generate(ctx context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	m.mu.Lock()
	m.calls++
	n := m.calls
	m.mu.Unlock()
	if m.onCall != nil {
		if err := m.onCall(n); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	last := input[len(input)-1]
	if last.Role == schema.User && strings.Contains(last.Content, "上限") {
		if !strings.Contains(last.Content, "E1") {
			return nil, fmt.Errorf("阶段性答复的提示里应带上已查到的结果，得到 %q", last.Content)
		}
		return schema.AssistantMessage("已查到资源清单 [E1]，其余未能确认。", nil), nil
	}
	if m.finishAfter > 0 && n > m.finishAfter {
		return schema.AssistantMessage("查完了 [E1]。", nil), nil
	}
	call := schema.ToolCall{ID: fmt.Sprintf("call_%d", n), Type: "function",
		Function: schema.FunctionCall{Name: tools.NameListResources, Arguments: `{}`}}
	msg := schema.AssistantMessage("", []schema.ToolCall{call})
	if m.tokensPerCall > 0 {
		msg.ResponseMeta = &schema.ResponseMeta{Usage: &schema.TokenUsage{TotalTokens: m.tokensPerCall}}
	}
	return msg, nil
}

func (m *loopModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

// useModel 把测试环境换成指定的模型和上限。
func (env *testEnv) useModel(m *loopModel, streaming bool, limits agent.Limits) {
	env.service.runner = agent.NewRunner(agent.FixedModel(m, "loop"), streaming)
	env.service.limits = limits
}

func TestAskReachingLimitsGivesPartialAnswer(t *testing.T) {
	cases := map[string]struct {
		model  *loopModel
		limits agent.Limits
		reason string
	}{
		"步数上限":     {&loopModel{}, agent.Limits{MaxIterations: 3}, "步数上限（3 轮）"},
		"token 上限": {&loopModel{tokensPerCall: 100}, agent.Limits{MaxTokens: 250}, "token 上限（250）"},
	}
	for name, c := range cases {
		for _, streaming := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/streaming=%v", name, streaming), func(t *testing.T) {
				env := newTestEnv(t, streaming)
				env.useModel(&loopModel{tokensPerCall: c.model.tokensPerCall}, streaming, c.limits)
				ctx := context.Background()
				conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

				log := &eventLog{}
				reply, err := env.service.Ask(ctx, env.actor, conv.ID, "demo-shop 里哪些 Pod 不正常？", log.sink)
				if err != nil {
					t.Fatalf("达到上限不应报错: %v", err)
				}
				if reply.Error != "" {
					t.Fatalf("达到上限不应记为出错，得到 %q", reply.Error)
				}
				if !strings.Contains(reply.Content, c.reason) || !strings.Contains(reply.Content, "阶段性答复") ||
					!strings.Contains(reply.Content, "[E1]") {
					t.Fatalf("应给出注明原因、带引用的阶段性答复，得到 %q", reply.Content)
				}
				if reply.Sources == nil || reply.Sources.Unknown || len(reply.Sources.Items) == 0 {
					t.Fatalf("已查到的证据应出现在来源里，得到 %+v", reply.Sources)
				}
				if types := log.types(); types[len(types)-1] != event.TypeDone {
					t.Fatalf("最后一个事件应是 done，得到 %v", types)
				}
				// token 上限调用前检查：第 1 次查询用了 100，第 2 次调用前估算放不下“这一次 + 整理答复”，
				// 不再调用；整理答复的额度也不够，程序直接列出查到的结果，不调用模型。累计 100，不超过 250。
				if c.limits.MaxTokens > 0 {
					if used := reply.InputTokens + reply.OutputTokens; used != 100 {
						t.Fatalf("token 上限应在第 2 次调用前停下，一共用 100，得到 %d", used)
					}
					if !strings.Contains(reply.Content, "未经模型分析") {
						t.Fatalf("额度不够整理答复时应直接列出结果，得到 %q", reply.Content)
					}
				}
			})
		}
	}
}

// 网页会话默认不限轮数：超过 Eino 默认的 20 轮也能正常结束。
func TestAskWithoutLimitsRunsPastDefaultIterations(t *testing.T) {
	env := newTestEnv(t, false)
	env.useModel(&loopModel{finishAfter: 25}, false, agent.Limits{})
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")

	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "多查几次", (&eventLog{}).sink)
	if err != nil {
		t.Fatalf("不限轮数时不应报错: %v", err)
	}
	if reply.Content != "查完了 [E1]。" || len(reply.Steps) != 25 {
		t.Fatalf("应调用 25 次工具后正常答复，得到 %q，%d 步", reply.Content, len(reply.Steps))
	}
}

// 用户点“停止”（调用 Stop）：Agent 应立刻停下，已查到的证据照常保存，不算出错。
func TestAskStoppedByUserKeepsEvidence(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	var conv *Conversation
	m := &loopModel{onCall: func(n int) error {
		if n == 3 { // 第 3 次思考时用户点了停止
			if err := env.service.Stop(context.Background(), env.actor, conv.ID); err != nil {
				t.Errorf("停止失败: %v", err)
			}
			return context.Canceled
		}
		return nil
	}}
	env.useModel(m, false, agent.Limits{})
	conv, _ = env.service.CreateConversation(context.Background(), env.actor, env.scope, "")

	reply, err := env.service.Ask(ctx, env.actor, conv.ID, "demo-shop 里哪些 Pod 不正常？", (&eventLog{}).sink)
	if err != nil {
		t.Fatalf("用户停止不应算出错: %v", err)
	}
	if !reply.Stopped || reply.Error != "" || !strings.Contains(reply.Content, "已手动停止") {
		t.Fatalf("应标记为已停止，得到 stopped=%v error=%q content=%q", reply.Stopped, reply.Error, reply.Content)
	}
	if m.calls != 3 {
		t.Fatalf("停止后不应再调用模型，实际调用了 %d 次", m.calls)
	}
	if len(reply.Sources.Items) != 2 {
		t.Fatalf("停止前查到的 2 条证据应保存，得到 %+v", reply.Sources.Items)
	}
	transcript, _ := env.service.ListMessages(context.Background(), env.actor, conv.ID)
	messages := transcript.Messages
	if len(messages) != 2 || !messages[1].Stopped {
		t.Fatalf("应保存带“已停止”标记的答复，得到 %+v", messages)
	}
}

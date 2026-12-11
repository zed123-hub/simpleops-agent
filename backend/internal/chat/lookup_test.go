package chat

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/productdocs"
)

// 从问题里取出“X 是什么 / 在哪 / 怎么处理”里的 X；不是这种问法、X 是指代词时取不到。
func TestAskedSubject(t *testing.T) {
	cases := map[string]string{
		"yite 是什么":                   "yite",
		"请问 yite 是什么？":               "yite",
		"yite是什么东西":                  "yite",
		"备份脚本在哪":                     "备份脚本",
		"订单服务的配置放在哪里？":               "订单服务的配置",
		"nginx 502 怎么处理":             "nginx 502",
		"磁盘满了怎么办？":                   "磁盘满了",
		"What is yite?":              "yite",
		"where is the backup script": "backup script",
		"how to fix nginx 502":       "nginx 502",
		"这是什么":                       "",
		"它在哪":                        "",
		"你是什么":                       "",
		"最近一小时 CPU 使用率怎么样？":          "",
		"帮我看看 web-01 的磁盘":            "",
	}
	for question, want := range cases {
		if got := askedSubject(question); got != want {
			t.Errorf("%q：得到 %q，应为 %q", question, got, want)
		}
	}
}

// 问题里拿来比标题的词：英文整词、中文相邻两个字，虚词不算。
func TestQuestionTermsAndTitleMatch(t *testing.T) {
	terms := questionTerms("主机磁盘满了怎么办？yrite 是什么")
	for _, want := range []string{"主机", "磁盘", "yrite"} {
		found := false
		for _, term := range terms {
			if term == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("应该有 %q：%v", want, terms)
		}
	}
	for _, bad := range []string{"满了", "怎么", "么办", "是什"} {
		for _, term := range terms {
			if term == bad {
				t.Fatalf("虚词组 %q 不该拿来比标题：%v", bad, terms)
			}
		}
	}
	if !titleHasTerm("使用说明（yrite）.txt", questionTerms("yrite 是什么")) {
		t.Fatal("标题里有 yrite 应该算对得上")
	}
	if titleHasTerm("值班手册.docx", questionTerms("yite 是什么")) {
		t.Fatal("标题里没有问的词，不算对得上")
	}
}

// 判断是不是在问 SimpleOps 本身：点名产品；手册目录里的标题或较长的关键词；问用法 + 手册关键词。
// 环境里也常见的词（知识库、Prometheus）单独出现不算。
func TestAsksAboutProduct(t *testing.T) {
	env := newTestEnv(t, false)
	docs, err := productdocs.New(productdocs.Config{LocalDir: "../../../docs/manual", Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	env.service.toolDeps.ProductDocs = docs
	ctx := context.Background()
	cases := map[string]bool{
		"安全与数据去向是怎么样的？":             true,  // 手册页标题
		"上手检查里还缺什么":                 true,  // 较长的关键词
		"SimpleOps 能接飞书吗":           true,  // 点名产品
		"Prometheus 在哪里配置":          true,  // 问用法 + 关键词
		"知识库怎么上传 zip":               true,  // 问用法 + 关键词
		"知识库里有没有讲过发布窗口":             false, // 环境问题
		"web-01 的 Prometheus 指标正常吗": false,
		"yite 是什么":                  false,
		"磁盘满了怎么处理":                  false,
	}
	for question, want := range cases {
		if got := env.service.asksAboutProduct(ctx, question); got != want {
			t.Errorf("%q：得到 %v，应为 %v", question, got, want)
		}
	}
}

// 第一步强制查什么：有迹象才强制；本会话查过就不再强制；两类都有时都查；只发附件什么都不强制。
func TestDecideLookup(t *testing.T) {
	env := newTestEnv(t, false)
	docs, err := productdocs.New(productdocs.Config{LocalDir: "../../../docs/manual", Offline: true})
	if err != nil {
		t.Fatal(err)
	}
	env.service.toolDeps.ProductDocs = docs
	ctx := context.Background()
	kb, manual := tools.NameSearchKnowledge, tools.NameReadSimpleOpsDocs
	base := lookupInput{knowledge: true, productDocs: true}
	with := func(question string, change func(*lookupInput)) lookupInput {
		in := base
		in.question = question
		if change != nil {
			change(&in)
		}
		return in
	}
	matched := &knowledgeProbe{docIDs: []uint{7}, titleMatch: true}
	cases := []struct {
		name string
		in   lookupInput
		want []string
	}{
		{"问 X 是什么、没查过", with("yite 是什么", nil), []string{kb}},
		{"没有迹象", with("最近一小时 CPU 使用率怎么样？", nil), nil},
		{"标题对得上", with("主机磁盘满处理", func(in *lookupInput) { in.probe = matched }), []string{kb}},
		{"标题对得上但本会话带着这篇", with("主机磁盘满处理", func(in *lookupInput) {
			in.probe = matched
			in.carried = []evidence.Evidence{{Kind: evidence.KindKnowledge, Reused: true, Knowledge: &evidence.KnowledgeRef{DocumentID: 7}}}
		}), nil},
		{"带过来的资料里写着 X", with("yite 是什么", func(in *lookupInput) {
			in.carried = []evidence.Evidence{{Kind: evidence.KindKnowledge, Reused: true, Title: "知识库：使用说明", Detail: "yite 是内部发布工具"}}
		}), nil},
		{"问手册", with("安全与数据去向是怎么样的？", nil), []string{manual}},
		{"问产品怎么配置", with("Prometheus 在哪里配置", nil), []string{manual}},
		{"两类都沾", with("安全与数据去向是怎么样的？", func(in *lookupInput) { in.probe = matched }), []string{kb, manual}},
		{"点名产品时“在哪”只查手册", with("SimpleOps 的维护静默在哪", nil), []string{manual}},
		{"手册工具没开", with("安全与数据去向是怎么样的？", func(in *lookupInput) { in.productDocs = false }), nil},
		{"知识库停用", with("yite 是什么", func(in *lookupInput) { in.knowledge = false }), nil},
		{"点了查知识库再答", with("查知识库再答：发布窗口", func(in *lookupInput) { in.forceKnowledge = true }), []string{kb}},
		{"只发附件", with(attachmentOnlyQuestion, func(in *lookupInput) { in.forceKnowledge = true }), nil},
	}
	for _, c := range cases {
		got, reason := env.service.decideLookup(ctx, c.in)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s：得到 %v（%s），应为 %v", c.name, got, reason, c.want)
		}
		if len(got) > 0 && strings.TrimSpace(reason) == "" {
			t.Errorf("%s：强制时要写原因", c.name)
		}
	}
}

// 本会话之前的答复里检索过 X（检索词带着 X）就不再强制。
func TestSearchedBeforeLooksAtEarlierReplies(t *testing.T) {
	env := newTestEnv(t, false)
	ctx := context.Background()
	conv, _ := env.service.CreateConversation(ctx, env.actor, env.scope, "")
	if _, err := env.service.Ask(ctx, env.actor, conv.ID, "yite 是什么", (&eventLog{}).sink); err != nil {
		t.Fatal(err)
	}
	first := lastAssistant(t, env, conv.ID)
	if len(first.Steps) == 0 || first.Steps[0].Tool != tools.NameSearchKnowledge {
		t.Fatalf("第一次问应该先检索知识库：%+v", first.Steps)
	}
	in := lookupInput{conversationID: conv.ID, questionID: first.ID + 1, question: "yite 是什么", knowledge: true}
	if got, _ := env.service.decideLookup(ctx, in); got != nil {
		t.Fatalf("同一会话再问 yite，上一轮检索过了，不再强制：%v", got)
	}
}

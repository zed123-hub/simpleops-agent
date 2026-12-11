package chat

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

// 第一步要不要强制查。
//
// 原则：先决定查不查再答，不答完再推翻；有迹象才强制，没有迹象照旧由模型自己决定，不每轮硬塞。
//
//	迹象                                                      第一步
//	粗查碰上的知识库文档标题和问题对得上（本会话还没带着这些文档）     search_knowledge
//	问“X 是什么 / 在哪 / 怎么处理”，本会话还没查过 X                  search_knowledge
//	问到 SimpleOps 本身：点名产品、手册目录里的标题、“怎么配置”+手册关键词  read_simpleops_docs
//	用户点了“查知识库再答”                                          search_knowledge
//
// 两类都有时两样都查（先知识库、再手册）。只发附件时什么都不强制（当新话题，见 attachmentOnlyNote）。
// 强制用的是模型接口的 tool_choice 指定函数（agent/forced.go），接口不支持时退回让模型自己决定。

// lookupInput 是做决定要用的材料。
type lookupInput struct {
	conversationID uint
	questionID     uint
	question       string // 用户写的原话（不含附件内容）
	forceKnowledge bool   // 用户点了“查知识库再答”
	knowledge      bool   // 本轮能用 search_knowledge
	productDocs    bool   // 本轮能用 read_simpleops_docs
	probe          *knowledgeProbe
	carried        []evidence.Evidence // 本轮已经登记的证据（含前几轮带过来的）
}

// decideLookup 决定本轮前几次调用模型时必须调用哪些工具，返回工具名（按顺序）和原因（写日志用）。
func (s *Service) decideLookup(ctx context.Context, in lookupInput) ([]string, string) {
	question := strings.TrimSpace(in.question)
	if question == "" || question == attachmentOnlyQuestion {
		return nil, ""
	}
	var force []string
	var reasons []string

	product := in.productDocs && s.asksAboutProduct(ctx, question)
	if in.knowledge {
		switch {
		case in.forceKnowledge:
			force, reasons = append(force, tools.NameSearchKnowledge), append(reasons, "用户要求查知识库再答")
		case in.probe != nil && in.probe.titleMatch && !allCarried(in.probe.docIDs, in.carried):
			force, reasons = append(force, tools.NameSearchKnowledge), append(reasons, "问题和知识库文档标题对得上")
		default:
			// 点名问产品（“SimpleOps 的静默在哪”）时，“X 在哪”说的是产品功能，只查手册。
			if subject := askedSubject(question); subject != "" && !(product && productNamed.MatchString(question)) &&
				!s.searchedBefore(ctx, in, subject) {
				force, reasons = append(force, tools.NameSearchKnowledge), append(reasons, "问“"+subject+"”，本会话还没查过")
			}
		}
	}
	if product {
		force, reasons = append(force, tools.NameReadSimpleOpsDocs), append(reasons, "问到 SimpleOps 本身")
	}
	return force, strings.Join(reasons, "；")
}

// —— 问“X 是什么 / 在哪 / 怎么处理” ——

// subjectPatterns 从问题里取出问的是什么（X）。只认整句就是这种问法的，夹在长问题里的不算。
var subjectPatterns = []*regexp.Regexp{
	regexp.MustCompile(`^(?:请问|问一下|问下|想问一下|我想知道|想知道|帮我查一下|帮我查查|帮我看看|查一下|查查|你知道|那么|那)?[，,\s]*` +
		`(.+?)\s*(?:到底|究竟)?(?:是什么东西|是什么意思|是什么|是啥|是干什么的|是做什么的|指的是什么|指什么|` +
		`在哪里|在哪儿|在哪|放在哪里|放在哪|放哪了|怎么处理|如何处理|怎么办|怎么解决|如何解决|怎么排查|如何排查)` +
		`[吗呢呀啊]?[？?。！!\s]*$`),
	regexp.MustCompile(`(?i)^(?:what(?:'s| is| are| does)|where(?:'s| is| are| can i find| do i find)|` +
		`how (?:do i|to|can i|should i|do we|should we) (?:handle|fix|deal with|resolve|troubleshoot))\s+` +
		`(?:the\s+|a\s+|an\s+|our\s+)?(.+?)(?:\s+mean)?[?.!\s]*$`),
}

// vagueSubjects 是指代上文的说法：问的是什么要看上下文，不能拿来判断“本会话查没查过”。
var vagueSubjects = regexp.MustCompile(`^(?:这|那|它|这个|那个|这些|那些|这是|那是|上面的?|刚才的?|你|我|他|她|it|this|that|these|those|you)$`)

// askedSubject 取出“X 是什么 / 在哪 / 怎么处理”里的 X；不是这种问法、X 太长或是指代词时返回空。
func askedSubject(question string) string {
	for _, p := range subjectPatterns {
		m := p.FindStringSubmatch(strings.TrimSpace(question))
		if m == nil {
			continue
		}
		subject := strings.TrimSpace(strings.Trim(m[1], "「」“”\"'《》`"))
		subject = strings.TrimSuffix(strings.TrimSuffix(subject, "的"), " ")
		n := len([]rune(subject))
		if n == 0 || n > 40 || vagueSubjects.MatchString(strings.ToLower(subject)) {
			return ""
		}
		return subject
	}
	return ""
}

// searchedBefore 判断本会话是不是已经查过 X：带到本轮的知识库资料里写着 X，
// 或者最近的答复里用 search_knowledge 检索时检索词带着 X。
func (s *Service) searchedBefore(ctx context.Context, in lookupInput, subject string) bool {
	needle := strings.ToLower(subject)
	for _, item := range in.carried {
		if item.Kind == evidence.KindKnowledge &&
			strings.Contains(strings.ToLower(item.Title+"\n"+item.Query+"\n"+item.Summary+"\n"+item.Detail), needle) {
			return true
		}
	}
	var replies []Message
	if err := s.db.WithContext(ctx).Select("id", "steps", "sources").
		Where("conversation_id = ? AND role = ? AND id < ?", in.conversationID, RoleAssistant, in.questionID).
		Order("id DESC").Limit(30).Find(&replies).Error; err != nil {
		return false // 读不到就当没查过：多查一次总比没查强
	}
	for _, m := range replies {
		for _, step := range m.Steps {
			if step.Tool == tools.NameSearchKnowledge && strings.Contains(strings.ToLower(step.Arguments), needle) {
				return true
			}
		}
		if m.Sources == nil {
			continue
		}
		for _, item := range m.Sources.Items {
			if item.Kind == evidence.KindKnowledge && !item.Reused && strings.Contains(strings.ToLower(item.Query), needle) {
				return true
			}
		}
	}
	return false
}

// allCarried：粗查碰上的文档都已经在本轮的证据里（前几轮查过、带过来了），不用再强制检索。
func allCarried(docIDs []uint, carried []evidence.Evidence) bool {
	have := map[uint]bool{}
	for _, item := range carried {
		if item.Kind == evidence.KindKnowledge && item.Knowledge != nil {
			have[item.Knowledge.DocumentID] = true
		}
	}
	for _, id := range docIDs {
		if !have[id] {
			return false
		}
	}
	return len(docIDs) > 0
}

// —— 问题和文档标题对不对得上 ——

// functionRunes 是虚词、疑问词里的字：含这些字的两字组不拿来比标题（“怎么”“满了”“是什”都不算）。
const functionRunes = "的了吗呢吧啊呀是在有和与及或么什怎哪这那我你他她它们个一下不没要会能可就都也还又很把被给对从到让请吧"

// questionTerms 取出问题里拿来比标题的词：英文、数字按整词（3 个字符以上），中文按相邻两个字。
func questionTerms(question string) []string {
	var terms []string
	seen := map[string]bool{}
	add := func(term string) {
		if !seen[term] {
			seen[term] = true
			terms = append(terms, term)
		}
	}
	lower := strings.ToLower(question)
	for _, word := range regexp.MustCompile(`[a-z0-9][a-z0-9._-]{2,}`).FindAllString(lower, -1) {
		if !englishStopWords[word] {
			add(word)
		}
	}
	var run []rune
	flush := func() {
		for i := 0; i+1 < len(run); i++ {
			if !strings.ContainsRune(functionRunes, run[i]) && !strings.ContainsRune(functionRunes, run[i+1]) {
				add(string(run[i : i+2]))
			}
		}
		run = run[:0]
	}
	for _, r := range lower {
		if unicode.Is(unicode.Han, r) {
			run = append(run, r)
			continue
		}
		flush()
	}
	flush()
	return terms
}

// englishStopWords 是英文问题里常见、不拿来比标题的词。
var englishStopWords = map[string]bool{
	"the": true, "and": true, "for": true, "what": true, "where": true, "how": true, "does": true, "are": true,
	"with": true, "from": true, "this": true, "that": true, "our": true, "can": true, "should": true, "about": true,
	"why": true, "when": true, "which": true, "who": true, "there": true, "have": true, "has": true, "you": true,
}

// titleHasTerm：标题（不分大小写）里出现了问题里的某个词。
func titleHasTerm(title string, terms []string) bool {
	title = strings.ToLower(title)
	for _, term := range terms {
		if strings.Contains(title, term) {
			return true
		}
	}
	return false
}

// —— 问到 SimpleOps 本身 ——

// productNamed 匹配点名问产品本身的说法。
var productNamed = regexp.MustCompile(`(?i)simple\s?ops|\bsoa\b|这个(?:系统|平台|软件|产品)|本(?:系统|平台|软件|产品)|你们的?(?:系统|平台|软件|产品)|(?:使用|产品|操作)手册`)

// usagePhrase 匹配“怎么用 / 在哪设置 / 是什么意思”这类问用法的说法，要和手册关键词一起出现才算问产品。
var usagePhrase = regexp.MustCompile(`怎么用|如何使用|怎么使用|` +
	`(?:怎么|如何|怎样)(?:配置|设置|开启|打开|关闭|关掉|启用|停用|添加|新增|登记|接入|上传|导入|导出|删除|修改|切换|查看|设定|配)|` +
	`在哪(?:里|儿)?(?:设置|配置|改|看|找|开|关|打开|添加|新增|登记)|` +
	`(?:入口|页面|按钮|菜单|开关|选项|设置项)(?:在哪|在什么地方)|是什么意思|什么意思|为什么(?:显示|提示|报)|支持(?:哪些|什么)|` +
	`(?i)\bhow (?:do|can) i\b|\bhow to\b|\bwhere (?:do|can) i\b|\bwhat does\b.*\bmean\b`)

// vocabularyTimeout 是取手册目录词表的时限：先读安装包里的副本，正常不到 1 毫秒；只有没有副本时才联网。
const vocabularyTimeout = 2 * time.Second

// asksAboutProduct 判断问题是不是在问 SimpleOps 本身怎么用：点名产品；手册目录里的页标题或较长的关键词原样出现；
// 或者“怎么配置 / 在哪设置 / 什么意思”这类问法 + 手册关键词。
func (s *Service) asksAboutProduct(ctx context.Context, question string) bool {
	if productNamed.MatchString(question) {
		return true
	}
	if s.toolDeps.ProductDocs == nil {
		return false
	}
	vctx, cancel := context.WithTimeout(ctx, vocabularyTimeout)
	defer cancel()
	vocab, err := s.toolDeps.ProductDocs.Vocabulary(vctx)
	if err != nil {
		return false
	}
	lower := strings.ToLower(question)
	usage := usagePhrase.MatchString(question)
	for _, word := range append(append([]string{}, vocab.Titles...), vocab.Keywords...) {
		if !containsWord(lower, strings.ToLower(word)) {
			continue
		}
		if usage || distinctive(word) {
			return true
		}
	}
	return false
}

// distinctive：手册里的词够不够特别，单独出现就算在问产品。四个字以上、带中文的才算（“上手检查”“安全与数据去向”“通知渠道”），
// “知识库”“故障”“Prometheus”这种环境问题里也常见的词要和问用法的说法一起出现才算。
func distinctive(word string) bool {
	han := false
	for _, r := range word {
		if unicode.Is(unicode.Han, r) {
			han = true
			break
		}
	}
	return han && len([]rune(word)) >= 4
}

// containsWord：text 里有没有 word。纯英文、数字的词按整词比（“mcp”不算“mcpx”里的），其余按包含比。
func containsWord(text, word string) bool {
	if word == "" {
		return false
	}
	if !regexp.MustCompile(`^[a-z0-9._ -]+$`).MatchString(word) {
		return strings.Contains(text, word)
	}
	pattern := `(?:^|[^a-z0-9_])` + regexp.QuoteMeta(word) + `(?:$|[^a-z0-9_])`
	return regexp.MustCompile(pattern).MatchString(text)
}

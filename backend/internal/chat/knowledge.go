package chat

import (
	"context"
	"regexp"
	"strings"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/rag"
)

// 模型什么时候查知识库（由模型按需检索，先决定查不查再答，不答完再推翻，见 docs/design/12）：
//
//   - 不每轮硬塞。前几轮引用过的资料会带到这一轮（见 carry.go），记忆里有的直接引用；
//   - 记忆里没有的必须先检索（提示词规则 15）。问题的关键词碰上了知识库里的文档时，提示词里列出标题提醒它（probeKnowledge）；
//   - 有迹象时第一步强制检索（lookup.go）：碰上的文档标题和问题对得上，或者问“X 是什么 / 在哪 / 怎么处理”而本会话没查过 X；
//   - 兜底：本轮没检索就说“知识库里没有”时不再清屏重答，答复照常保存，页面在下面提示“这个结论没查知识库”，
//     给一个“查知识库再答”按钮，点了才花 token（answeredWithoutKnowledge，在 service.run 里）。

// attachmentOnlyQuestion 是只发了附件、没写问题时记下的问题。
const attachmentOnlyQuestion = "请看附件。"

// attachmentOnlyNote 是只发了附件时交给模型的话（代替“请看附件。”）：
// 当成新话题，说清楚附件是什么、问用户要做什么，不要接着上一轮的问题自己猜。
const attachmentOnlyNote = "（用户这次只发了附件，没有写问题。）请把它当成一个新话题：先用几句话说清楚附件是什么、有哪些要点，" +
	"然后问用户想用它做什么。不要猜用户的意图，不要接着回答之前的问题，也不要调用工具去查。" +
	"如果上一轮还有没答完、没查完的问题，最后问一句要不要接着处理那个问题。"

// 知识库提示最多列几篇文档。
const maxHintDocuments = 3

// knowledgeProbe 是按问题的关键词在知识库里粗查一次的结果。
type knowledgeProbe struct {
	titles     []string // 显示名，最多 maxHintDocuments 篇
	docIDs     []uint
	titleMatch bool // 有文档的标题和问题对得上（问题里的词出现在标题里）
}

// probeKnowledge 用问题在知识库里粗查一次（只用关键词，只查本地数据库：不调用向量模型、不记证据、不进来源）。
// 知识库没启用、检索工具在资源管理里被停用、只发了附件、没查到或查询出错时返回 nil。
func (s *Service) probeKnowledge(ctx context.Context, scope inventory.Scope, question string, switches tools.Switches) *knowledgeProbe {
	if !s.knowledgeEnabled(switches) {
		return nil
	}
	question = strings.TrimSpace(question)
	if question == "" || question == attachmentOnlyQuestion {
		return nil
	}
	res, err := s.toolDeps.Knowledge.Search(ctx, rag.Query{
		ProjectID: scope.ProjectID, Environment: scope.Environment, Text: question, TopK: 8, Mode: rag.ModeKeyword,
	})
	if err != nil || res == nil {
		return nil
	}
	probe := &knowledgeProbe{}
	terms := questionTerms(question)
	seen := map[uint]bool{}
	for _, h := range res.Hits {
		if seen[h.DocumentID] || len(probe.docIDs) == maxHintDocuments {
			continue
		}
		seen[h.DocumentID] = true
		name := rag.DisplayName(h.Title, h.FileName)
		probe.titles = append(probe.titles, "- 《"+name+"》")
		probe.docIDs = append(probe.docIDs, h.DocumentID)
		if titleHasTerm(name, terms) {
			probe.titleMatch = true
		}
	}
	if len(probe.docIDs) == 0 {
		return nil
	}
	return probe
}

// hint 是系统提示词里“知识库里可能相关的文档”那一段，提醒模型检索、读原文后再回答。
func (p *knowledgeProbe) hint() string {
	if p == nil || len(p.titles) == 0 {
		return ""
	}
	return "\n## 知识库里可能相关的文档\n" +
		"按问题的关键词粗略匹配到下面这些文档（只是标题，还没有读原文）：\n" + strings.Join(p.titles, "\n") + "\n" +
		"“本会话之前查到的资料”里已经有答案时直接引用它；没有就先用 search_knowledge 检索并阅读原文，相关的以文档为准并标注 [E编号]。" +
		"不相关就忽略，也不要在答复里提到这段提示。\n"
}

// knowledgeEnabled：知识库启用了，并且检索工具没有在资源管理里被停用。
func (s *Service) knowledgeEnabled(switches tools.Switches) bool {
	return s.toolDeps.Knowledge != nil && (switches == nil || !switches.BuiltinDisabled(tools.NameSearchKnowledge))
}

// noKnowledgePattern 匹配答复里“知识库里没有”一类的说法（英文界面时答复是英文，也认英文说法）。
var noKnowledgePattern = regexp.MustCompile(`知识库(里|中|内)?(并)?(没有|没找到|未找到|找不到|查不到|未收录|没有收录)|没有(找到)?(任何)?相关(的)?(文档|资料|记录)` +
	`|(?i)knowledge base (has|contains|includes) no\b|(?i)\bno (relevant|related|matching) (documents?|docs|records?|information|entries)\b` +
	`|(?i)\b(not|nothing) (found|available|documented) in the knowledge base` +
	`|(?i)\b(couldn't|could not|didn't|did not|can't|cannot) find (any(thing)? )?(relevant |related )?(documents?|docs|information|records?|anything)? ?(in|on) the knowledge base`)

// answeredWithoutKnowledge 判断答复是不是没查知识库就下了结论：答复说了“知识库里没有”，
// 但本轮没有用 search_knowledge 检索过（沿用的旧资料不算）。是的话页面提示一句、给“查知识库再答”按钮。
func (s *Service) answeredWithoutKnowledge(answer string, items []evidence.Evidence, switches tools.Switches) bool {
	if !s.knowledgeEnabled(switches) || !noKnowledgePattern.MatchString(answer) {
		return false
	}
	for _, item := range items {
		if item.Kind == evidence.KindKnowledge && !item.Reused && !item.Auto {
			return false // 本轮检索过（有命中或没命中都会记一条）
		}
	}
	return true
}

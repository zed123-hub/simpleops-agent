package skill

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件按三层规则算出一个会话本轮用哪些技能，并生成写进系统提示词的那一段。

// Target 是要算技能的会话。
type Target struct {
	ConversationID uint
	FolderID       *uint  // 会话所在文件夹，为空表示未归类（故障调查会话也没有文件夹）
	FolderName     string // 文件夹名，显示“文件夹「xx」默认”用
}

// Pinned 是一个固定加载的技能，以及它是怎么来的。
type Pinned struct {
	Skill Skill
	How   string // evidence.SkillFromFolder 或 evidence.SkillFromConversation
	From  string // 文件夹名
}

// Resolution 是一个会话本轮的技能安排。
type Resolution struct {
	// Pinned 是固定加载的技能：全文写进提示词。
	Pinned []Pinned
	// Candidates 是自动匹配的候选：只把名字和适用场景告诉 Agent，需要时用 load_skill 加载。
	Candidates []Skill
}

// Resolve 按三层规则算出会话本轮的技能：
//
//	固定加载 = （文件夹默认 ∪ 会话指定）− 会话排除，且必须全局启用
//	自动候选 = 其余全局启用的技能 − 会话排除
func (s *Service) Resolve(ctx context.Context, t Target) (*Resolution, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	folderDefault := map[uint]bool{}
	if t.FolderID != nil {
		ids, err := s.FolderSkillIDs(ctx, *t.FolderID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			folderDefault[id] = true
		}
	}
	modes, err := s.ConversationModes(ctx, t.ConversationID)
	if err != nil {
		return nil, err
	}

	res := &Resolution{}
	for _, sk := range all {
		if !sk.Enabled || modes[sk.ID] == ModeExclude {
			continue
		}
		switch {
		case modes[sk.ID] == ModeInclude:
			res.Pinned = append(res.Pinned, Pinned{Skill: sk, How: evidence.SkillFromConversation})
		case folderDefault[sk.ID]:
			res.Pinned = append(res.Pinned, Pinned{Skill: sk, How: evidence.SkillFromFolder, From: t.FolderName})
		default:
			res.Candidates = append(res.Candidates, sk)
		}
	}
	return res, nil
}

// RecordPinned 把固定加载的技能记进本轮“用到的技能”。自动匹配的技能在 load_skill 被调用时才记。
func (r *Resolution) RecordPinned(recorder *evidence.Recorder) {
	for _, p := range r.Pinned {
		recorder.UseSkill(evidence.SkillUse{
			ID: p.Skill.ID, Name: p.Skill.Name, Description: p.Skill.Description, How: p.How, From: p.From,
			Version: p.Skill.Version,
		})
	}
}

// LoadableDocs 返回交给 load_skill 工具的候选技能。
func (r *Resolution) LoadableDocs() []tools.SkillDoc {
	docs := make([]tools.SkillDoc, 0, len(r.Candidates))
	for _, sk := range r.Candidates {
		docs = append(docs, tools.SkillDoc{ID: sk.ID, Name: sk.Name, Description: sk.Description, Content: sk.Content, Version: sk.Version})
	}
	return docs
}

// PinnedDocs 返回固定加载的技能（全文已经写进提示词）：接的 MCP 工具多、只给模型目录时，正文里提到的工具开头就带上。
func (r *Resolution) PinnedDocs() []tools.SkillDoc {
	docs := make([]tools.SkillDoc, 0, len(r.Pinned))
	for _, p := range r.Pinned {
		docs = append(docs, tools.SkillDoc{ID: p.Skill.ID, Name: p.Skill.Name, Description: p.Skill.Description, Content: p.Skill.Content, Version: p.Skill.Version})
	}
	return docs
}

// PromptSection 生成写进系统提示词的“技能”一段（文字在 prompts/skill/section.tmpl）；没有任何技能时返回空字符串。
// question 是本轮的问题，用来把“可能相关”的候选标出来、排在前面（见 relatedTerms）。
func (r *Resolution) PromptSection(question string) string {
	if r == nil || (len(r.Pinned) == 0 && len(r.Candidates) == 0) {
		return ""
	}
	type pinned struct{ Name, How, Description, Content string }
	type candidate struct {
		Name, Description string
		Terms             []string // 问题里命中的词；有就标“和本轮问题相关”
	}
	var data struct {
		Pinned     []pinned
		Candidates []candidate
	}
	for _, p := range r.Pinned {
		data.Pinned = append(data.Pinned, pinned{Name: p.Skill.Name, How: evidence.SkillHowText(evidence.SkillUse{How: p.How, From: p.From}),
			Description: p.Skill.Description, Content: p.Skill.Content})
	}
	related, others := splitRelated(r.Candidates, question)
	for _, c := range related {
		data.Candidates = append(data.Candidates, candidate{Name: c.skill.Name, Description: oneLine(c.skill.Description), Terms: c.terms})
	}
	for _, sk := range others {
		data.Candidates = append(data.Candidates, candidate{Name: sk.Name, Description: oneLine(sk.Description)})
	}
	return prompts.Render("skill/section.tmpl", data)
}

// relatedSkill 是一个和本轮问题相关的候选技能，以及问题里命中的词。
type relatedSkill struct {
	skill Skill
	terms []string
}

// splitRelated 把候选技能分成“和问题相关”和“其它”两组，各自保持原来的顺序。
func splitRelated(candidates []Skill, question string) (related []relatedSkill, others []Skill) {
	for _, sk := range candidates {
		if terms := relatedTerms(question, sk); len(terms) > 0 {
			related = append(related, relatedSkill{skill: sk, terms: terms})
		} else {
			others = append(others, sk)
		}
	}
	return related, others
}

// genericTerms 是太泛的词，几乎每个问题都会出现，不能用来判断相关（例如告警调查的问题都带“告警”）。
var genericTerms = map[string]bool{
	"告警": true, "排查": true, "问题": true, "故障": true, "异常": true, "主机": true, "服务": true,
	"机器": true, "失败": true, "错误": true, "查看": true, "检查": true, "使用率": true,
	"the": true, "and": true, "for": true, "not": true, "with": true,
}

// relatedTerms 找出技能的名字和适用场景里，哪些词在问题里出现了（不分大小写）。
//
// 这只是给模型的提示，不是硬规则：模型仍然自己决定加载哪个技能。
// 做法很简单：把名字和适用场景按标点、空格切成词，例如“Pod 反复重启、CrashLoopBackOff”切出
// Pod、反复重启、CrashLoopBackOff，再看问题里有没有这些词：
//   - 中文词至少 2 个字，在问题里出现就算命中；
//   - 英文词至少 3 个字母，而且要从一个单词的开头匹配（Pod 能命中 pods，space 不会命中 namespace）；
//   - 太泛的词（genericTerms）不算。
func relatedTerms(question string, sk Skill) []string {
	q := strings.ToLower(question)
	seen := map[string]bool{}
	var hits []string
	split := func(r rune) bool {
		return strings.ContainsRune(" \t\n、，,。；;：:/（）()【】[]「」“”\"'|", r)
	}
	for _, term := range strings.FieldsFunc(sk.Name+" "+sk.Description, split) {
		key := strings.ToLower(term)
		if seen[key] || genericTerms[key] {
			continue
		}
		seen[key] = true
		if isASCII(key) {
			if len(key) >= 3 && containsWordStart(q, key) {
				hits = append(hits, term)
			}
		} else if utf8.RuneCountInString(key) >= 2 && strings.Contains(q, key) {
			hits = append(hits, term)
		}
	}
	return hits
}

// containsWordStart 报告 word 是否在 text 里某个单词的开头出现（前一个字符不是字母或数字）。
func containsWordStart(text, word string) bool {
	for start := 0; ; {
		i := strings.Index(text[start:], word)
		if i < 0 {
			return false
		}
		pos := start + i
		if pos == 0 || !isAlnum(text[pos-1]) {
			return true
		}
		start = pos + 1
	}
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// oneLine 把多行文字压成一行。
func oneLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// ConversationSkillView 是会话技能面板里的一行：一个技能在这个会话里是什么状态。
type ConversationSkillView struct {
	ID            uint   `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	Enabled       bool   `json:"enabled"`        // 全局开关
	FolderDefault bool   `json:"folder_default"` // 是否是所在文件夹的默认技能
	// Mode 是会话上的设置：inherit（跟随）、include（指定）、exclude（排除）。
	Mode string `json:"mode"`
	// Effect 是最终效果：pinned（固定加载）、auto（Agent 按场景自己挑）、off（不用）。
	Effect string `json:"effect"`
}

// 技能在会话里的最终效果（ConversationSkillView.Effect）。
const (
	EffectPinned = "pinned"
	EffectAuto   = "auto"
	EffectOff    = "off"
)

// ConversationView 列出全部技能在这个会话里的状态，供页面上的技能面板显示。
func (s *Service) ConversationView(ctx context.Context, t Target) ([]ConversationSkillView, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	folderDefault := map[uint]bool{}
	if t.FolderID != nil {
		ids, err := s.FolderSkillIDs(ctx, *t.FolderID)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			folderDefault[id] = true
		}
	}
	modes, err := s.ConversationModes(ctx, t.ConversationID)
	if err != nil {
		return nil, err
	}
	views := make([]ConversationSkillView, 0, len(all))
	for _, sk := range all {
		v := ConversationSkillView{
			ID: sk.ID, Name: sk.Name, Description: sk.Description, Enabled: sk.Enabled,
			FolderDefault: folderDefault[sk.ID], Mode: ModeInherit,
		}
		if m, ok := modes[sk.ID]; ok {
			v.Mode = m
		}
		switch {
		case !sk.Enabled || v.Mode == ModeExclude:
			v.Effect = EffectOff
		case v.Mode == ModeInclude || v.FolderDefault:
			v.Effect = EffectPinned
		default:
			v.Effect = EffectAuto
		}
		views = append(views, v)
	}
	return views, nil
}

package chat

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件把前几轮答复里引用过的资料带到这一轮。
//
// 要做到的效果：第一次查过知识库，第二次问的又落在记忆里，模型可以凭记忆回答，但也要标来源。
// 以前交给模型的历史只有问答文字（[E编号] 也去掉了），模型凭记忆回答就没有来源可标，
// 还会把“前面答复里出现过的”当成知识库的全部内容，没聊过的就说“知识库里没有”。
//
// 现在：最近几轮答复里引用过的证据（知识库段落、附件、查询结果）重新登记成本轮的证据（标记 Reused，
// 查询时间还是当时的），内容写进系统提示词“本会话之前查到的资料”一段；历史答复里的旧编号换成本轮的编号。
// 模型凭记忆回答时引用这些编号，来源里显示“沿用”和当时的查询时间；记忆里没有的，规则要求它先检索（见 knowledge.go）。
// 指标、命令结果是当时的值，提示词里写明查询时间，模型要说明“截至几点”，问现状仍然要重新查（规则 1）。

const (
	maxCarriedReplies = 3    // 只看最近几条答复
	maxCarriedItems   = 8    // 最多带几条
	carriedKBRunes    = 1500 // 每条知识库段落、附件放进提示词的最多字数
	carriedDataRunes  = 600  // 每条查询结果放进提示词的最多字数
)

// carriedEvidence 是带到本轮的资料。
type carriedEvidence struct {
	// Prompt 是系统提示词里“本会话之前查到的资料”一段，没有带任何资料时为空。
	Prompt string
	// Refs 是每条历史答复（按消息 ID）里旧编号到本轮编号的对照，例如 {"E1": "E3"}。
	Refs map[uint]map[string]string
}

// citationRef 匹配答复里的引用标记。
var citationRef = regexp.MustCompile(`\[(E\d+)\]`)

// carryEvidence 从最近的消息（newestFirst：从新到旧）里挑出答复引用过的证据，登记到本轮的记录器。
func carryEvidence(newestFirst []Message, recorder *evidence.Recorder, loc *time.Location) carriedEvidence {
	out := carriedEvidence{Refs: map[uint]map[string]string{}}
	if recorder == nil {
		return out
	}
	if loc == nil {
		loc = time.Local
	}
	type entry struct {
		item  evidence.Evidence
		turns string // 例如“上一轮”
	}
	var added []entry
	byKey := map[string]string{} // 同一份资料只登记一次
	replies := 0
	for _, msg := range newestFirst {
		if msg.Role != RoleAssistant || msg.Sources == nil {
			continue
		}
		replies++
		if replies > maxCarriedReplies {
			break
		}
		items := map[string]evidence.Evidence{}
		for _, item := range msg.Sources.Items {
			items[item.ID] = item
		}
		refs := map[string]string{}
		for _, id := range citedIDs(msg) {
			item, ok := items[id]
			if !ok || item.Status != evidence.StatusOK {
				continue
			}
			key := carryKey(item)
			if newID, ok := byKey[key]; ok {
				refs[id] = newID
				continue
			}
			if len(added) >= maxCarriedItems {
				continue
			}
			item.ID, item.Reused, item.Auto = "", true, false
			saved := recorder.Add(item) // QueriedAt 不为零，保留当时的查询时间
			byKey[key] = saved.ID
			refs[id] = saved.ID
			added = append(added, entry{item: saved, turns: turnsAgo(replies)})
		}
		if len(refs) > 0 {
			out.Refs[msg.ID] = refs
		}
	}
	if len(added) == 0 {
		return out
	}

	// 官方文档是产品说明，不是本环境的资料：排在后面单独成组，不和生产资料编在一起
	var data struct{ Items, Docs []carriedItem }
	for _, e := range added {
		if e.item.Kind == evidence.KindProductDoc {
			data.Docs = append(data.Docs, newCarriedItem(e.item, e.turns, loc))
			continue
		}
		data.Items = append(data.Items, newCarriedItem(e.item, e.turns, loc))
	}
	out.Prompt = prompts.Render("chat/carried-evidence.tmpl", data)
	return out
}

// carriedItem 是写进提示词的一条沿用的资料（prompts/chat/carried-evidence.tmpl）。
type carriedItem struct {
	ID, Title, Turns, When string
	// Document 为 true 是知识库、附件、官方文档这类内容不会自己变的资料，Body 是正文；
	// 否则是查询结果，Query 是查询，Body 是当时的结果。
	Document   bool
	HasLocator bool   // 知识库：摘要里有位置（Locator）
	Locator    string // 例如“第 1 版，主机清单!A3:H22”
	Path       string // 知识库路径
	ProductDoc bool   // 官方文档：DocSummary 是版本和来源，例如“v1.0.0 · GitHub”
	DocSummary string
	Query      string
	Body       string
}

func newCarriedItem(item evidence.Evidence, turns string, loc *time.Location) carriedItem {
	c := carriedItem{ID: item.ID, Title: item.Title, Turns: turns, When: item.QueriedAt.In(loc).Format("15:04")}
	switch item.Kind {
	case evidence.KindKnowledge, evidence.KindAttachment, evidence.KindProductDoc:
		c.Document = true
		if item.Summary != "" && item.Kind == evidence.KindKnowledge {
			// 摘要开头是“第 N 版，位置：……”，只取位置部分
			if head, _, ok := strings.Cut(item.Summary, "："); ok {
				c.HasLocator, c.Locator = true, strings.TrimPrefix(head, "⚠ 可能过期。")
			}
		}
		if item.Knowledge != nil {
			c.Path = item.Knowledge.Path
		}
		if item.ProductDoc != nil {
			c.ProductDoc, c.DocSummary = true, item.Summary
		}
		c.Body = truncateRunes(firstNonEmptyText(item.Detail, item.Summary), carriedKBRunes)
	default:
		c.Query = truncateRunes(item.Query, 300)
		c.Body = truncateRunes(firstNonEmptyText(item.Detail, item.Summary), carriedDataRunes)
	}
	return c
}

// citedIDs 是一条答复引用过的编号：来源里记着（Cited）；没记的旧答复从正文里找。
func citedIDs(msg Message) []string {
	if msg.Sources.Cited != nil {
		return msg.Sources.Cited
	}
	var ids []string
	seen := map[string]bool{}
	for _, m := range citationRef.FindAllStringSubmatch(msg.Content, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			ids = append(ids, m[1])
		}
	}
	return ids
}

// carryKey 判断两条证据是不是同一份资料：知识库按文档、版本、段落；附件按附件和行号；其它按查询和查询时间。
func carryKey(item evidence.Evidence) string {
	switch {
	case item.Knowledge != nil:
		k := item.Knowledge
		return fmt.Sprintf("kb:%d:%d:%d", k.DocumentID, k.VersionNo, k.ChunkSeq)
	case item.Attachment != nil:
		a := item.Attachment
		return fmt.Sprintf("att:%d:%d-%d", a.ID, a.StartLine, a.EndLine)
	default:
		return fmt.Sprintf("%s:%s:%s:%d", item.Kind, item.Target, item.Query, item.QueriedAt.UnixNano())
	}
}

// remapEvidenceRefs 把历史答复里的旧编号换成本轮的编号；没有带过来的编号去掉。
func remapEvidenceRefs(text string, refs map[string]string) string {
	text = citationRef.ReplaceAllStringFunc(text, func(m string) string {
		if newID, ok := refs[m[1:len(m)-1]]; ok {
			return "[" + newID + "]"
		}
		return "\x00" // 先做记号，下面连同前面的空格一起去掉
	})
	return strings.ReplaceAll(strings.ReplaceAll(text, " \x00", ""), "\x00", "")
}

func turnsAgo(n int) string {
	if n == 1 {
		return "上一轮"
	}
	return fmt.Sprintf("%d 轮前", n)
}

func firstNonEmptyText(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

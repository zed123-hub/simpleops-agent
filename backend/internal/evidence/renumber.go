package evidence

import (
	"fmt"
	"regexp"
	"strings"
)

// 本文件在一轮答完以后整理来源：只留下这一轮用到的，编号从 E1 起重新连续编。
//
// 为什么要整理：前几轮引用过的资料会带到这一轮（chat/carry.go，标“沿用”），它们在模型开始回答前就登记了，
// 占掉 E1～E8 这些编号，本轮自己查的只能从 E9 编起；答复没用上的沿用资料还留在来源里（收起来的“之前查到、本轮没有用上的资料”）。
// 用户看到的就是“来源 1 条，编号 E9，另有 8 条之前查到的没用上”。
//
// 整理规则：
//   - 沿用的资料，答复引用了才留下，没引用的去掉；
//   - 本轮自己查的全部留下（没引用的页面上标“未引用”），排在前面，按查询顺序；引用了的沿用资料排在后面；
//   - 编号按这个顺序从 E1 起重编，答复正文里的 [E编号] 和步骤里的编号跟着换；
//   - 答复以外、答完还看得到的文字也跟着换（RewriteNotes）：子 Agent 的报告和消息、询问卡片、小字提示。
//
// 只在答完时整理一次：回答过程中页面上显示的还是原来的编号，答完（done）时换成整理后的。

// citationInText 匹配正文里的引用标记，例如 [E1]、[E12]。
var citationInText = regexp.MustCompile(`\[(E\d+)\]`)

// Renumber 按上面的规则整理本轮证据，返回整理后的证据和“旧编号 → 新编号”的对照（去掉的不在里面）。
// 证据没有变化（没有沿用资料、编号本来就连续）时，对照里每个编号都对应自己。
func Renumber(items []Evidence, answer string) ([]Evidence, map[string]string) {
	cited := map[string]bool{}
	for _, m := range citationInText.FindAllStringSubmatch(answer, -1) {
		cited[m[1]] = true
	}
	var own, reused []Evidence
	for _, item := range items {
		switch {
		case !item.carried():
			own = append(own, item)
		case cited[item.ID]:
			reused = append(reused, item)
		}
	}
	kept := append(own, reused...)
	ids := make(map[string]string, len(kept))
	out := make([]Evidence, len(kept))
	for i, item := range kept {
		newID := fmt.Sprintf("E%d", i+1)
		ids[item.ID] = newID
		item.ID = newID
		out[i] = item
	}
	return out, ids
}

// RewriteCitations 按对照把正文里的 [E编号] 换成新编号。对照里没有的编号（本轮根本不存在的）原样留着，
// 来源区域照样会把它标成“引用了不存在的编号”；它比本轮任何编号都大，不会和新编号撞上。
func RewriteCitations(text string, ids map[string]string) string {
	return citationInText.ReplaceAllStringFunc(text, func(m string) string {
		if newID, ok := ids[m[1:len(m)-1]]; ok {
			return "[" + newID + "]"
		}
		return m
	})
}

// noteCitation 匹配答复以外的文字里的引用标记，连同前面的一个空格（去掉编号时一起去掉）。
var noteCitation = regexp.MustCompile(` ?\[(E\d+)\]`)

// RewriteNotes 按对照换答复以外的文字里的 [E编号]：子 Agent 的报告、派活、消息，询问卡片。items 是整理前的全部证据。
// 合写的编号先拆开再换（NormalizeCitations）。
//
// 和答复正文不同，这些文字可能引用了沿用的资料、答复却没引用：那条已经从来源里去掉，没有新编号。
// 原样留着会和新编号撞上、指到别的来源，所以去掉编号，只留文字。本轮根本没有的编号原样留着（撞不上，见 RewriteCitations）。
func RewriteNotes(text string, items []Evidence, ids map[string]string) string {
	registered := make(map[string]bool, len(items))
	for _, item := range items {
		registered[item.ID] = true
	}
	return noteCitation.ReplaceAllStringFunc(NormalizeCitations(text, items), func(m string) string {
		id := strings.Trim(m, " []")
		if newID, ok := ids[id]; ok {
			return strings.Replace(m, id, newID, 1)
		}
		if registered[id] {
			return ""
		}
		return m
	})
}

// RewriteIDs 按对照换一组编号（步骤里记的证据编号），对照里没有的去掉。
func RewriteIDs(list []string, ids map[string]string) []string {
	out := make([]string, 0, len(list))
	for _, id := range list {
		if newID, ok := ids[id]; ok {
			out = append(out, newID)
		}
	}
	return out
}

package agent

import (
	"encoding/json"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent/tools"
	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 本文件决定整理阶段性答复时把哪些查询结果带给模型。
//
// 结果太多时全带会超过模型的上下文，也贵。查得越往后越接近答案，所以放不下时先保最后查到的：
// 每次查询至少留一行摘要（状态、摘要、证据编号，照样能引用），再从最后一次往前把摘要换成原文，直到放满。
// 以前按字节从头放、放满就丢掉后面的：丢的正好是最关键的那几次。

const (
	partialResultTokens = 20000 // 查询结果一共最多带多少 token（按 estimateText 估算）
	partialRecordChars  = 3000  // 每次结果的原文最多带多少字
	partialSummaryChars = 300   // 只留摘要时，摘要最多多少字
	partialArgsChars    = 500   // 每次查询的参数最多带多少字
	// minPartialResults 是额度很紧时查询结果也要留的量：连摘要都放不下就没法写结论了（放不下时由 answerFromRecords 改为程序列结果）。
	minPartialResults = 1500
)

// resultRoom 返回整理答复时查询结果最多带多少 token：默认 partialResultTokens，本地模型上下文短时按 limit，
// 有 token 上限时再扣到放得下“这次的输入 + 写结论的输出”，免得带得太多、反而没有额度写结论。base 是查询结果以外的输入。
func (g *budgetGuard) resultRoom(base []*schema.Message, limit int) int {
	room := partialResultTokens
	if limit > 0 {
		room = min(room, limit)
	}
	if maxTokens := g.tokenCap(); maxTokens > 0 {
		room = min(room, maxTokens-g.Used()-g.EstimateInput(base)-reserveAnswerOutput)
	}
	return max(room, minPartialResults)
}

// partialRecord 是写进提示词的一次查询。
type partialRecord struct {
	N                         int
	Label, Arguments, Content string
	Short                     bool // 放不下原文，Content 只是摘要
}

// partialPrompt 把本轮的工具结果写成一段提示，要求模型只根据这些结果作答（文字在 prompts/agent/partial-answer.tmpl）。
// situation 是“为什么不能再查了”，例如“本轮查询已经达到步数上限（20 轮）”；查询结果一共最多带 budget 个 token。
func partialPrompt(situation string, records []toolRecord, budget int) string {
	fitted, omitted := fitRecords(records, budget)
	return prompts.Render("agent/partial-answer.tmpl", struct {
		Situation string
		Records   []partialRecord
		Omitted   int
	}{situation, fitted, omitted})
}

// fitRecords 挑出带哪些结果、带原文还是摘要。连摘要都放不下时从最早的开始丢，omitted 是丢了几次。
func fitRecords(records []toolRecord, budget int) (kept []partialRecord, omitted int) {
	short := make([]partialRecord, len(records))
	cost := make([]int, len(records))
	total := 0
	for i, rec := range records {
		short[i] = partialRecord{N: i + 1, Label: rec.label, Arguments: truncateRunes(rec.arguments, partialArgsChars),
			Content: recordSummary(rec.content), Short: true}
		cost[i] = 10 + estimateText(rec.label) + estimateText(short[i].Arguments) + estimateText(short[i].Content)
		total += cost[i]
	}
	for omitted < len(records)-1 && total > budget {
		total -= cost[omitted]
		omitted++
	}
	for i := len(records) - 1; i >= omitted; i-- {
		full := truncateRunes(records[i].content, partialRecordChars)
		if extra := estimateText(full) - estimateText(short[i].Content); total+extra <= budget {
			short[i].Content, short[i].Short = full, false
			total += extra
		}
	}
	return short[omitted:], omitted
}

// recordSummary 把一次工具结果缩成状态、摘要和证据编号；看不懂格式时取开头一段。
func recordSummary(content string) string {
	var out tools.Output
	if json.Unmarshal([]byte(content), &out) != nil || out.Status == "" {
		return truncateRunes(content, partialSummaryChars)
	}
	return jsonText(map[string]any{"evidence_ids": out.EvidenceIDs, "status": out.Status,
		"summary": truncateRunes(out.Summary, partialSummaryChars)})
}

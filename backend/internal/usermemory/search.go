package usermemory

import (
	"sort"
	"strings"
	"time"
	"unicode"
)

// 本文件是“查记忆”的关键词匹配。
//
// 设计上说的“全文检索、不靠向量”：记忆每个环境最多 300 条、每条一两句话，全部读出来在程序里打分比数据库全文检索更合适——
// PostgreSQL 自带的全文检索不会切中文，装中文分词插件又要动数据库服务器（程序不改数据库服务器的配置，见 CONTRIBUTING）。
// 打分方法：问题和记忆都切成“词”——英文、数字、主机名、路径按连续的字母数字切；中文按相邻两个字切（“磁盘写满”→ 磁盘、盘写、写满）——
// 记忆里出现了几个问题里的词就得几分，再按现在的权重稍微加一点，权重高、最近证实过的排前面。

// isWordRune 判断一个字符算不算“词”的一部分（字母、数字、汉字，以及主机名、路径、版本号里常见的 . - _ /）。
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' || r == '/'
}

// isHan 判断是不是汉字（中日韩统一表意文字）。
func isHan(r rune) bool { return unicode.Is(unicode.Han, r) }

// terms 把一段文字切成去重后的词。
func terms(text string) map[string]bool {
	out := map[string]bool{}
	var latin []rune
	var han []rune
	flushLatin := func() {
		word := strings.Trim(string(latin), ".-_/")
		if len([]rune(word)) >= 2 {
			out[word] = true
		}
		latin = latin[:0]
	}
	flushHan := func() {
		switch {
		case len(han) == 1:
			out[string(han)] = true
		case len(han) > 1:
			for i := 0; i+1 < len(han); i++ {
				out[string(han[i:i+2])] = true
			}
		}
		han = han[:0]
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case isHan(r):
			flushLatin()
			han = append(han, r)
		case isWordRune(r):
			flushHan()
			latin = append(latin, r)
		default:
			flushLatin()
			flushHan()
		}
	}
	flushLatin()
	flushHan()
	return out
}

// Hit 是查记忆的一条结果。
type Hit struct {
	Memory
	Score float64 `json:"score"`
}

// rank 给一批记忆按问题打分，返回得分大于 0 的前 limit 条。query 为空时按现在的权重排。
func rank(list []Memory, query string, limit int, now time.Time, halfLife time.Duration) []Hit {
	want := terms(query)
	hits := make([]Hit, 0, len(list))
	for _, m := range list {
		weight := m.EffectiveWeight(now, halfLife)
		if len(want) == 0 {
			hits = append(hits, Hit{Memory: m, Score: weight})
			continue
		}
		have := terms(m.Content)
		matched := 0
		for w := range want {
			if have[w] {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		// 匹配上的词数为主，权重只用来在词数相同时排先后（权重最高 3，乘 0.1 不会盖过多匹配一个词）
		hits = append(hits, Hit{Memory: m, Score: float64(matched) + 0.1*weight})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ConfirmedAt.After(hits[j].ConfirmedAt)
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

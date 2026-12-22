package usermemory

import (
	"strings"
	"unicode"
)

// 本文件核对“这条记忆是不是出自他自己的话”：主动记忆（他说“记住……”）和整理员新增的记忆，
// 内容都要能在他本人说的话里找到对应。只靠提示词嘱咐模型不够：日志、知识库、工具结果里藏的话
// 能把模型带偏，所以程序再核对一遍，对不上的不让它算“他说的”。
//
// 核对方法很朴素：把内容拆成词（汉字一个字一个词，英文和数字连在一起的一串算一个词，去掉标点和
// 我、他、的、了这类虚词），看有多大比例的词在他的原话里出现过。允许换个说法（“我负责”记成“他负责”、
// 改个语序），但不允许冒出原话里没有的东西。

// CoverMin 是“出自他的话”的门槛：内容里至少这么多比例的词要在他的原话里出现过。
const CoverMin = 0.6

// coverStopwords 是核对时不算的字：人称、虚词。换人称（我→他）、加减虚词不影响结果。
var coverStopwords = map[string]bool{
	"我": true, "你": true, "他": true, "她": true, "它": true, "们": true, "用": true, "户": true,
	"的": true, "了": true, "是": true, "在": true, "和": true, "与": true, "要": true, "都": true,
	"就": true, "也": true, "请": true, "把": true, "被": true, "这": true, "那": true, "个": true,
	"i": true, "me": true, "my": true, "you": true, "he": true, "she": true, "user": true, "the": true,
	"a": true, "an": true, "to": true, "is": true, "are": true, "of": true, "and": true, "in": true,
}

// coverTokens 把文字拆成核对用的词。
func coverTokens(text string) []string {
	var out []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			if w := word.String(); !coverStopwords[w] {
				out = append(out, w)
			}
			word.Reset()
		}
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r)), r == '_', r == '-' && word.Len() > 0, r == '.' && word.Len() > 0:
			word.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flush()
			if s := string(r); !coverStopwords[s] {
				out = append(out, s)
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			// 其它文字（假名、全角字母等）也一个字一个词
			flush()
			out = append(out, string(r))
		default:
			flush()
		}
	}
	flush()
	// 英文词尾的 . 和 -（句号、连字符）不算
	for i, w := range out {
		out[i] = strings.TrimRight(w, ".-")
	}
	return out
}

// Coverage 是 content 里的词有多大比例在 sources（他的原话）里出现过，0～1。内容里没有可核对的词时返回 0。
func Coverage(content string, sources ...string) float64 {
	words := coverTokens(content)
	if len(words) == 0 {
		return 0
	}
	have := map[string]bool{}
	for _, s := range sources {
		for _, w := range coverTokens(s) {
			have[w] = true
		}
	}
	hit := 0
	for _, w := range words {
		if have[w] {
			hit++
		}
	}
	return float64(hit) / float64(len(words))
}

// Covers 判断 content 是不是出自 sources（他的原话）：Coverage 达到 CoverMin。
func Covers(content string, sources ...string) bool {
	return Coverage(content, sources...) >= CoverMin
}

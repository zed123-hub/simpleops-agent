package agent

import "unicode/utf8"

// EstimateTokens 粗略估算一段文字有多少 token，用来决定“近期原话留多少”“工具结果要不要压缩”。
//
// 各家模型的分词不同，这里不追求准确，只求偏保守（宁可多估）：
// 英文、数字、符号大约 4 个字符一个 token；汉字等非 ASCII 字符按一个字一个 token 算
// （多数中文模型实际是 0.6～1 个，按 1 算留出余量）。
func EstimateTokens(text string) int {
	ascii, other := 0, 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r < utf8.RuneSelf {
			ascii++
		} else {
			other++
		}
		i += size
	}
	return (ascii+3)/4 + other
}

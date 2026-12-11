// Package textclean 把外部系统返回的文字整理成能安全显示、能交给大模型的样子。
//
// 命令输出和 MCP 结果里可能混着二进制内容，例如 memory-hog 这类程序跑 tail /dev/zero，
// kubectl logs 会吐出成千上万个 NUL 字节。原样显示是一长串方块，不会换行，还会白白占用大模型的上下文。
// 这里把它们压缩成一句说明，例如“[4096 个不可打印字节]”，其余正常文字原样保留。
package textclean

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Printable 把不可打印的内容替换成说明：
//   - 换行、制表符照常保留；回车（\r）直接去掉，避免 Windows 风格换行在页面上显示成怪字符；
//   - NUL 等控制字符、非法的 UTF-8 字节，连续的一段合并成一个“[N 个不可打印字节]”。
func Printable(text string) string {
	if isClean(text) {
		return text // 绝大多数输出都是干净的，直接返回，不复制
	}
	var b strings.Builder
	b.Grow(len(text))
	bad := 0 // 当前这段连续不可打印内容的字节数
	flush := func() {
		if bad > 0 {
			fmt.Fprintf(&b, "[%d 个不可打印字节]", bad)
			bad = 0
		}
	}
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == '\r':
			// 去掉，不计数
		case r == '\n' || r == '\t':
			flush()
			b.WriteRune(r)
		case (r == utf8.RuneError && size == 1) || !unicode.IsPrint(r):
			bad += size
		default:
			flush()
			b.WriteRune(r)
		}
		i += size
	}
	flush()
	return b.String()
}

// isClean 判断文字里是否全是可打印字符（以及换行、制表符）。
func isClean(text string) bool {
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r == '\r' || (r == utf8.RuneError && size == 1) || (!unicode.IsPrint(r) && r != '\n' && r != '\t') {
			return false
		}
		i += size
	}
	return true
}

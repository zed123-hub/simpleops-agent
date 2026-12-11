package textclean

import (
	"strings"
	"testing"
)

func TestPrintable(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"干净的文字原样返回": {"NAME READY\nweb-1 1/1\t中文", "NAME READY\nweb-1 1/1\t中文"},
		"连续 NUL 合并": {"开始加载缓存数据\n" + strings.Repeat("\x00", 4096), "开始加载缓存数据\n[4096 个不可打印字节]"},
		"控制字符夹在中间":  {"a\x01\x02b", "a[2 个不可打印字节]b"},
		"非法 UTF-8":  {"ok\xff\xfeend", "ok[2 个不可打印字节]end"},
		"回车去掉":      {"line1\r\nline2\r\n", "line1\nline2\n"},
		"空字符串":      {"", ""},
	}
	for name, c := range cases {
		if got := Printable(c.in); got != c.want {
			t.Errorf("%s：得到 %q，期望 %q", name, got, c.want)
		}
	}
}

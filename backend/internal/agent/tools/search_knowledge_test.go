package tools

import "testing"

func TestHeadingBelowTitle(t *testing.T) {
	cases := []struct{ title, heading, want string }{
		{"主机磁盘满处理", "主机磁盘满处理", ""},
		{"主机磁盘满处理", "主机磁盘满处理 > 找大文件", "找大文件"},
		{"主机磁盘满处理", "处理建议", "处理建议"},
		{"主机磁盘满处理", "", ""},
	}
	for _, c := range cases {
		if got := headingBelowTitle(c.title, c.heading); got != c.want {
			t.Errorf("headingBelowTitle(%q, %q) = %q, want %q", c.title, c.heading, got, c.want)
		}
	}
}

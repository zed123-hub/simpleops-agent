package main

import (
	"slices"
	"testing"
)

// simpleops-check 是指向 simpleops-server 的链接：用这个名字启动就做预检，不会把服务启动起来。
func TestPrecheckArgs(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		args []string
		ok   bool
	}{
		{[]string{"/usr/bin/simpleops-check", "-config", "c.yaml", "-probe"}, []string{"-config", "c.yaml", "-probe"}, true},
		{[]string{"simpleops-check", "db"}, []string{"db"}, true},
		{[]string{"simpleops-check"}, nil, true},
		{[]string{"simpleops-server", "check", "db", "-config", "c.yaml"}, []string{"db", "-config", "c.yaml"}, true},
		{[]string{"/usr/bin/simpleops-server", "-config", "c.yaml"}, nil, false},
		{[]string{"simpleops-server"}, nil, false},
	} {
		args, ok := precheckArgs(tc.argv)
		if ok != tc.ok || !slices.Equal(args, tc.args) {
			t.Errorf("%v：应是 %v %v，得到 %v %v", tc.argv, tc.args, tc.ok, args, ok)
		}
	}
}

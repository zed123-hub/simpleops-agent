package sshexec

import (
	"errors"
	"testing"
)

// 死命令门要拦下的命令：每一条都必须被拒绝，而且拒绝原因来自 PolicyError。
func TestDeadlyCommandsDenied(t *testing.T) {
	cases := []string{
		"rm -rf /",
		"/bin/rm -rf /tmp/x",
		`\rm x`,
		"LANG=C rm x",
		"mkfs.ext4 /dev/sdb1",
		"dd if=/dev/zero of=/dev/sda",
		"shutdown -h now",
		"reboot",
		"kill -9 1",
		"chmod 777 /etc/passwd",
		"sudo cat /etc/os-release",
		"su - root",
		"cat /etc/os-release | sh",
		"ls; reboot",
		"ls && rm x",
		"ls || rm x",
		"(rm x)",
		"ls\nrm x",
		"echo hi > /etc/motd",
		"cat x >> /etc/motd",
		"cat $(whoami)",
		"cat \"$(whoami)\"",
		"cat `id`",
		"find /var/log -name '*.log' | xargs rm",
		"timeout 5 rm x",
		"env FOO=1 rm x",
		"nohup /usr/sbin/shutdown -r now",
		"find /tmp -name x -delete",
		"find /tmp -exec cat {} ;",
		"kubectl -n prod delete pod web-1",
		"kubectl scale deploy web --replicas=0",
		"systemctl restart nginx",
		"systemctl --no-pager stop nginx",
		"docker rm -f web",
		"podman exec web ls",
		"helm uninstall shop",
		"python3 -c 'import os'",
		"crontab -r",
		"iptables -F",
		"tee /etc/motd",
	}
	for _, cmd := range cases {
		err := checkDeadly(cmd)
		var policy *PolicyError
		if !errors.As(err, &policy) {
			t.Errorf("死命令门应该拦下 %q，结果 %v", cmd, err)
		}
		// 经过 CheckReadOnly 也必须被拒绝。
		if CheckReadOnly(cmd) == nil {
			t.Errorf("CheckReadOnly 放行了危险命令 %q", cmd)
		}
	}
}

// 只是“提到”危险命令名、并不执行它的查看命令，死命令门不能误拦。
func TestDeadlyGateAllowsMentions(t *testing.T) {
	cases := []string{
		"grep shutdown /var/log/messages",
		"journalctl -u sshd | grep reboot",
		"ps aux | grep kill",
		"last reboot",
		`grep "a > b" /tmp/x`,
		`grep 'echo $(id)' /tmp/x`,
		"grep -c 'rm -rf' /var/log/secure",
		"kubectl -n prod get pods",
		"kubectl logs web-1 --tail 50",
		"systemctl status nginx",
		"cat /etc/os-release",
		"df -h",
	}
	for _, cmd := range cases {
		if err := checkDeadly(cmd); err != nil {
			t.Errorf("死命令门误拦了 %q：%v", cmd, err)
		}
	}
}

// 死命令门和白名单是两道独立的门：就算有人把危险命令加进了白名单，死命令门照样拒绝。
func TestDeadlyGateIndependentOfWhitelist(t *testing.T) {
	for _, name := range []string{"rm", "shutdown", "sudo"} {
		commandRules[name] = commandRule{}
	}
	defer func() {
		for _, name := range []string{"rm", "shutdown", "sudo"} {
			delete(commandRules, name)
		}
	}()
	for _, cmd := range []string{"rm -rf /data", "shutdown -h now", "sudo id"} {
		if CheckReadOnly(cmd) == nil {
			t.Errorf("白名单里加了命令后，%q 应该仍被死命令门拒绝", cmd)
		}
	}
}

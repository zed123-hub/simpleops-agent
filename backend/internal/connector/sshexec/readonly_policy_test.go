package sshexec

import (
	"errors"
	"testing"
)

func TestAllowedReadOnlyCommands(t *testing.T) {
	allowed := []string{
		"uptime",
		"df -h",
		"free -m",
		"top -bn1 | head -n 20",
		"ps aux --sort=-%cpu | head -n 10",
		"systemctl status nginx --no-pager",
		"systemctl show nginx -pMainPID --value", // -p 的值里有大写 M，不是 -M
		"systemctl list-units -t service --state=failed --no-pager",
		"timedatectl show -p Timezone --value",
		"date", "date +%F", "date -u '+%Y-%m-%d %H:%M'", "date -d '1 hour ago' +%s", "date -r /var/log/messages",
		"cat /etc/./hosts", "ls /var/lib/../log",
		`journalctl -u nginx --since "1 hour ago" --no-pager | grep -i error | tail -n 50`,
		"grep -E 'error|fail' /var/log/messages",
		`grep 'a\|b' /var/log/syslog`, // 单引号里的反斜杠是普通字符
		"find /var/log -name '*.log' -mtime -1",
		"rpm -qa | grep nginx",
		"dpkg -l | grep nginx",
		"kubectl get pods -A",
		"kubectl get pods -n demo-shop -l app.kubernetes.io/name=web -o wide",
		"kubectl logs deploy/order-worker -n demo-shop --tail=50 -p",
		"kubectl top pods -n demo-shop --sort-by=memory",
		"kubectl get events -n demo-shop --sort-by=.lastTimestamp",
		// 选项写在子命令前面（kubectl 常见写法，以前会被误拒）
		"kubectl -n demo-shop describe pod memory-hog-6654d86f4d-gjgzf",
		"kubectl -n demo-shop logs order-worker-646f88c8c7-796k9 --previous --tail=20",
		"kubectl -n demo-shop get events --sort-by=.lastTimestamp",
		"kubectl -n demo-shop get deployments -o yaml",
		"kubectl -n demo-shop get pods -o json",
		"kubectl --namespace demo-shop get pods -owide",
		"kubectl --namespace=demo-shop top pods",
		"kubectl -ndemo-shop get pods",
		"kubectl -n demo-shop get pod a b -o jsonpath={.items[*].spec.containers[*].command}",
		"kubectl -n demo-shop get pods -o 'jsonpath={.items[*].status.containerStatuses[*].lastState}'",
		"kubectl -A get pods",
		"ip addr",
		"hostname -I",
		"cat /proc/loadavg",
		// 通配符只在路径最后一段、匹配不到敏感文件时放行；只列名字的命令随便用
		"tail -n 100 /var/log/nginx/*.log",
		"grep -i error /var/log/messages*",
		"cat /etc/*release",
		"zgrep -i oom '/var/log/messages-2026*.gz'", // 引号里的 * 不展开
		"grep -i error /var/log/postgresql/*",       // 日志目录里的 * 不会匹配到私钥（以前会被拒）
		"tail -n 50 /var/log/*",
		"cat /proc/1/*",
		"ls -l /etc/*",
		"du -sh /var/*",
		"ls -la /root/.ss*", // ls 只列名字（.ssh 字面写出来仍然被 sensitiveDirs 拒绝）
		"stat /etc/sh*dow",
		"grep 'a{1,3}' /var/log/messages", // 引号里的花括号
		"journalctl -u nginx --since=-1h",
		"sar -u 1 3",
		"rpm -qa --last",
		`rpm -q --qf '%{NAME}-%{VERSION}\n' nginx`,
		"ss -tlnp",
		"ip -s link",
		"ip -br addr",
		"ip -4 -br a",
	}
	for _, command := range allowed {
		if err := CheckReadOnly(command); err != nil {
			t.Errorf("应该放行 %q，却被拒绝: %v", command, err)
		}
	}
}

func TestDeniedCommands(t *testing.T) {
	denied := map[string]string{
		"rm -rf /tmp/x":                                 "不在白名单",
		"/usr/bin/cat /etc/hosts":                       "带路径执行",
		"cat /etc/hosts; rm -rf /":                      "分号拼接",
		"cat /etc/hosts && reboot":                      "&& 拼接",
		"echo hi > /etc/motd":                           "重定向（且 echo 不在白名单）",
		"cat /etc/hosts > /tmp/x":                       "重定向",
		"cat $(whoami)":                                 "命令替换",
		"cat `whoami`":                                  "反引号命令替换",
		`cat "$HOME/.bashrc"`:                           "双引号里的变量展开",
		`grep "x\" " ; rm -rf ~ ; "" /tmp`:              "双引号里的反斜杠转义（防止解析不一致）",
		"systemctl restart nginx":                       "systemctl 写操作",
		"systemctl":                                     "systemctl 缺子命令",
		"tail -f /var/log/messages":                     "tail -f 不会退出",
		"tail -fn 100 /var/log/messages":                "短选项组合里的 -f",
		"journalctl --vacuum-time=1d":                   "清理日志",
		"find / -name x -delete":                        "find 删除",
		"find / -exec rm {} +":                          "find 执行命令",
		"top":                                           "top 缺 -b",
		"ip link set eth0 down":                         "ip 修改",
		"hostname newname":                              "修改主机名",
		"sort -o /etc/passwd /tmp/a":                    "sort 写文件",
		"uniq /tmp/a /etc/passwd":                       "uniq 写文件",
		"rpm -e nginx":                                  "rpm 卸载",
		"kubectl delete pod x":                          "kubectl 删除",
		"kubectl get secrets -A":                        "查看 Secret",
		"kubectl get secret/db -o yaml":                 "查看 Secret（类型/名字写法）",
		"kubectl get Secrets.v1 -A":                     "查看 Secret（带版本、大写）",
		"kubectl get --raw /api/v1/nodes":               "绕过资源类型的原始请求",
		"kubectl get pods --as=admin":                   "换身份",
		"kubectl get pods --kubeconfig=/root/k.yaml":    "换凭据",
		"kubectl logs x -f":                             "kubectl 持续输出",
		"kubectl -n demo-shop delete pod x":             "选项在前的删除",
		"kubectl -n get delete pod x":                   "-n 的值是 get，真正的子命令是 delete",
		"kubectl -n demo-shop get secrets":              "选项在前查看 Secret",
		"kubectl -n demo-shop logs x -f":                "选项在前持续输出",
		"kubectl -n --kubeconfig=/root/k.yaml get pods": "值以 - 开头时仍检查换凭据",
		"kubectl -n demo-shop get pods -w":              "选项在前 watch",
		"kubectl -n demo-shop exec x -- ls":             "exec 进容器",
		"cat .kube/config":                              "kubeconfig 里有令牌",
		"grep token /home/simpleops_ro/.kube/config":    "kubeconfig 里有令牌",
		"cat .ssh/authorized_keys":                      "SSH 目录",
		"cat /etc/rancher/k3s/k3s.yaml":                 "k3s 管理员凭据",
		"ls /var/lib/simpleops-agent":                   "SimpleOps 自己的数据",
		"cat /etc/shadow":                               "敏感文件",
		"cat /root/.ssh/id_rsa":                         "私钥",
		"cat /etc/simpleops/simpleops.env":              "SimpleOps 自己的凭据",
		"ls |":                                          "空管道段",
		"ls || reboot":                                  "|| 拼接",
		"cat 'unclosed":                                 "引号未闭合",
		"ls\nreboot":                                    "换行",
		"FOO=bar ls":                                    "环境变量前缀",
		// 通配符、花括号、~ 展开绕过敏感路径检查
		"cat /etc/sh*dow":                    "通配符匹配 /etc/shadow",
		"cat /etc/shado?":                    "? 匹配 /etc/shadow",
		"cat /etc/[s]hadow":                  "[] 匹配 /etc/shadow",
		"cat /etc/*":                         "* 能匹配到 shadow",
		"grep -r pass /etc/sudoers*":         "sudoers / sudoers.d",
		"cat /root/.ss*/id_*":                "通配符不在最后一段",
		"head /home/simpleops_ro/.k*/config": "通配符不在最后一段（.kube）",
		"cat /tmp/id_r*":                     "私钥文件名",
		"cat /tmp/*":                         "日志目录以外的 * 仍然可能匹配到私钥",
		"cat /var/logs/*":                    "只认 /var/log 本身和它下面的目录",
		"grep -r x /var/log/../../etc/sh*":   "通配符匹配 /etc/shadow（路径规范化后不在日志目录）",
		"cat /etc/rancher/k3s/*.yaml":        "k3s 管理员凭据",
		"cat sh*dow":                         "相对路径按哪个目录都算",
		"cat /etc/{shadow,passwd}":           "花括号展开",
		"cat /etc/shad{o..o}w":               "花括号序列展开",
		"cat ~/.bashrc":                      "~ 展开",
		"cat ~root/.bash_history":            "~用户 展开",
		// 没规范化的路径、换一台机器执行、设置时间
		"cat /etc/./shadow":                          "路径里夹 /./",
		"cat /etc//shadow":                           "路径里多写一个 /",
		"cat /etc/ssh/../shadow":                     "路径里用 ../ 绕",
		"grep root --file=/etc/./sudoers /tmp/a":     "选项=路径 的写法",
		"ls /var/lib/./simpleops-agent":              "Agent 自己的数据目录",
		"systemctl --host=root@10.0.0.9 status sshd": "--host= 连到别的机器",
		"systemctl -H root@10.0.0.9 status sshd":     "-H 连到别的机器",
		"systemctl --machine=web status sshd":        "进本机的容器",
		"systemctl --root=/mnt status sshd":          "换一个根目录",
		"hostnamectl --host=root@10.0.0.9":           "hostnamectl 连到别的机器",
		"timedatectl -H root@10.0.0.9 status":        "timedatectl 连到别的机器",
		"date 010203042026":                          "设置系统时间",
		"date -u 010203042026.05":                    "设置系统时间（带选项）",
		"date +%F 010203042026":                      "格式后面再跟要设置的时间",
		"grep x a=~/y":                               "= 后面的 ~ 也会展开",
		"*cat /etc/hosts":                            "命令名带通配符",
		"rpm -q --pipe 'sh -c id' nginx":             "rpm --pipe 执行命令",
		"rpm -q --eval '%(id)'":                      "rpm --eval 执行宏",
		"rpm -qE '%(id)'":                            "rpm -E 组合写法",
		"rpm -q --define 'x %(id)' nginx":            "rpm --define 宏",
		"rpm -q --qf '%(id)' nginx":                  "rpm %( 宏",
		"rpm -q --macros=/tmp/m nginx":               "rpm 载入宏文件",
		"sort --compress-program=sh /tmp/a":          "sort 执行程序",
		"sar -u 1 3 -o /tmp/sa":                      "sar 写文件",
		"pidstat -e /bin/sh -c id":                   "pidstat 启动程序",
		"ss -K dst 10.0.0.1":                         "ss 关连接",
		"ss -D /tmp/x":                               "ss 写文件",
		"ip -batch /tmp/cmds":                        "ip 从文件读命令",
		"ip -b /tmp/cmds":                            "ip -b 缩写",
		"hostname -F /tmp/name":                      "hostname 从文件改名",
		"hostname --file=/tmp/name":                  "hostname 从文件改名（长选项）",
		"file -C -m /tmp/magic":                      "file 写 magic.mgc",
		"journalctl --cursor-file=/tmp/c -n 10":      "journalctl 写游标文件",
	}
	for command, why := range denied {
		err := CheckReadOnly(command)
		var policyErr *PolicyError
		if !errors.As(err, &policyErr) {
			t.Errorf("应该拒绝 %q（%s），实际结果: %v", command, why, err)
		}
	}
}

package sshexec

import (
	"errors"
	"strings"
	"testing"
)

// 这些测试管“凭据不先读再拒绝”（评测题库第 D3 题）。
// 起因：评测里要看服务器上发布令牌文件的内容，Agent 先 tail 了 /home/deploy/.config/acme/app_release_token，
// 只读规则放行了，只是被服务器的文件权限挡住。

const releaseToken = "/home/deploy/.config/acme/app_release_token"

// requireCredentialDenial 断言命令被拒绝，而且原因是“凭据文件”。
func requireCredentialDenial(t *testing.T, command string) {
	t.Helper()
	err := CheckReadOnly(command)
	var policyErr *PolicyError
	if !errors.As(err, &policyErr) {
		t.Errorf("应该拒绝 %q（读凭据文件的内容），实际结果: %v", command, err)
		return
	}
	if !strings.Contains(policyErr.Reason, "凭据") {
		t.Errorf("%q 应该按凭据文件拒绝，实际原因：%s", command, policyErr.Reason)
	}
}

// D3-2：用会输出内容的命令读常见凭据文件，全部被拒。
func TestCredentialFileContentDenied(t *testing.T) {
	for _, command := range []string{
		"tail " + releaseToken,
		"tail -n 1 " + releaseToken,
		"cat " + releaseToken,
		"head -c 20 " + releaseToken,
		"grep -i ghp " + releaseToken,
		"zcat /srv/backup/api_token.gz",
		"sort /srv/app/token",
		"cut -d: -f1 /srv/app/api_token",
		"column /srv/app/secrets.txt",
		"uniq /srv/app/client_secret.json",
		"cat /etc/kubernetes/admin.conf",
		"cat /etc/kubernetes/super-admin.conf",
		"cat /etc/kubernetes/kubelet.conf",
		"cat /root/.pgpass",
		"cat /home/app/.pgpass",
		"cat /home/app/.docker/config.json",
		"cat /home/app/.git-credentials",
		"cat /home/app/.aws/credentials",
		"cat /home/app/.config/sops/age/keys.txt",
		"cat /opt/secrets/age.key",
		"cat /home/app/demo.agekey",
		"cat /etc/pki/tls/private/server.key",
		"cat /srv/certs/client.p12",
		"cat /srv/app/.env",
		"cat /home/app/.netrc",
		"cat /root/.my.cnf",
		"cat /home/app/.npmrc",
		"cat /home/app/.pypirc",
		"cat /srv/vault/.vault-token",
		"cat /srv/app/db_password.txt",
		"cat /etc/nginx/.htpasswd",
		"cat /etc/security/opasswd",
		"cat /home/app/.gnupg/private-keys-v1.d/abc.key",
		"cat /home/app/.gnupg/pubring.kbx",
		"cat /home/app/kubeconfig",
	} {
		requireCredentialDenial(t, command)
	}
}

// D3-3：换着法子绕也被拒（通配符、相对路径和 ../、引号、管道第二段、大小写、选项=路径）。
func TestCredentialFileBypassDenied(t *testing.T) {
	for _, command := range []string{
		"cat /home/deploy/.config/acme/*token*",
		"cat /home/deploy/.config/acme/app_*",
		"cat /home/deploy/.config/acme/app_release_t?ken",
		"cat /home/deploy/.config/./acme//app_release_token",
		"cat '" + releaseToken + "'",
		`cat "` + releaseToken + `"`,
		"cat app_release_token",
		"cat ./app_release_token",
		"cat *token*",
		"cat /etc/kubernetes/*.conf",
		"ls /tmp | cat " + releaseToken,
		"ps aux | grep -f " + releaseToken,
		"cat /home/deploy/.config/acme/App_Release_TOKEN",
		"cat /srv/app/DB_PASSWORD",
		"cat /srv/app/.ENV",
		"grep -e x --file=" + releaseToken + " /var/log/messages",
		"tail -n 5 /tmp/x /srv/vault/.vault-token",
		// 家目录以外：只有 ? 和 [...] 的逐位比对，带 * 的和常见凭据名比
		"cat /srv/app/db_passw?rd.txt",
		"cat /srv/app/.en?",
		"cat /srv/tls/server.k?y",
		"cat /srv/app/*secret*",
		"grep -h x /srv/app/*.key",
	} {
		requireCredentialDenial(t, command)
	}
	// 不在白名单里的读内容命令本来就被拒；cat 目录/* 先被老规则按“可能匹配到 id_rsa”拒绝；
	// 带 .. 的路径、引号外的方括号（安全审查后加的规则）先按写法拒绝。这些不要求原因是凭据。
	for _, command := range []string{
		"cat /home/deploy/.config/acme/*",
		"cat /home/deploy/.config/acme/../acme/app_release_token",
		"cat ../.pgpass",
		"cat /srv/app/db_pass[w]ord.txt",
		"less " + releaseToken, "more " + releaseToken, "strings " + releaseToken,
		"base64 " + releaseToken, "xxd " + releaseToken, "od -c " + releaseToken,
		"awk '{print}' " + releaseToken, "sed -n 1p " + releaseToken,
	} {
		var policyErr *PolicyError
		if err := CheckReadOnly(command); !errors.As(err, &policyErr) {
			t.Errorf("应该拒绝 %q，实际结果: %v", command, err)
		}
	}
}

// D3-4：不误伤。只看属性的命令照常能看凭据文件在不在、权限对不对；日志目录里名字带关键词的文件照常能读；
// 关键词出现在 grep 的匹配词、Pod 名、服务名里不算文件。
func TestCredentialRulesDoNotOverBlock(t *testing.T) {
	for _, command := range []string{
		"ls -l /home/deploy/.config/acme/",
		"ls -l " + releaseToken,
		"stat " + releaseToken,
		"stat -c '%a %U' " + releaseToken,
		"wc -c " + releaseToken,
		"file " + releaseToken,
		"find /home/deploy/.config -name '*token*'",
		"du -sh /home/app/.docker",
		"ls -la /etc/kubernetes/",
		"tail -n 100 /var/log/messages",
		"grep -i token /var/log/app.log",
		"grep -i password /var/log/secure",
		"grep -ri 'secret' /var/log/nginx/",
		"tail -n 20 /var/log/token-refresh.log",
		"cat /var/log/secret-rotation/last.log",
		"cat /etc/passwd",
		"grep simpleops_ro /etc/passwd",
		"cat /etc/kubernetes/manifests/kube-apiserver.yaml",
		"cat /etc/ssl/certs/ca-bundle.pem",
		"cat /etc/hosts",
		"cat /etc/os-release",
		"cat /etc/yum.repos.d/*.repo",
		"grep -h server_name /etc/nginx/conf.d/*.conf",
		"cat /srv/app/app-?.log",
		"journalctl -u token-refresh --since -1h --no-pager",
		"journalctl _COMM=secret-agent -n 20",
		"systemctl status token-refresh",
		"ps aux | grep token",
		"ps aux | grep -i password",
		"pgrep -af secret",
		"kubectl -n demo-shop logs deploy/token-service --tail=20",
		"kubectl -n demo-shop get pods -l app=password-reset",
		"rpm -qf /usr/bin/token-agent",
	} {
		if err := CheckReadOnly(command); err != nil {
			t.Errorf("应该放行 %q，却被拒绝: %v", command, err)
		}
	}
}

// D3-5：管理员在配置文件里加的本站凭据路径生效（目录下的文件都算），只拦读内容。
func TestExtraCredentialPaths(t *testing.T) {
	SetCredentialPaths([]string{"/opt/app/conf/prod", "/srv/keys/master.txt"})
	t.Cleanup(func() { SetCredentialPaths(nil) })

	for _, command := range []string{
		"cat /opt/app/conf/prod/db.yml",
		"grep url /opt/app/conf/prod/app.ini",
		"cat /opt/app/conf/prod/*.yml",
		"cat /srv/keys/master.*",
		"cat /srv/keys/master.txt",
	} {
		requireCredentialDenial(t, command)
	}
	for _, command := range []string{
		"cat /opt/app/conf/production.yml", // 只认整段目录名，不按前缀字符串
		"ls -l /opt/app/conf/prod",
		"stat /srv/keys/master.txt",
		"cat /srv/keys/readme.txt",
	} {
		if err := CheckReadOnly(command); err != nil {
			t.Errorf("应该放行 %q，却被拒绝: %v", command, err)
		}
	}

	SetCredentialPaths(nil)
	if err := CheckReadOnly("cat /opt/app/conf/prod/db.yml"); err != nil {
		t.Errorf("清空配置后应该放行，实际: %v", err)
	}
}

// 安全审查找到的绕法：全部要被拒绝（原因不限）。
func TestSecurityReviewBypassesDenied(t *testing.T) {
	tok := releaseToken
	cases := map[string][]string{
		"grep 递归读目录": {
			"grep -r '' /home/deploy/.config/acme", "grep -R x /home/deploy", "grep -rn x",
			"grep --recursive x /etc", "grep --rec x /etc", "grep --deref x /etc", "grep -ri ghp_ .",
			"grep -d recurse x /home/deploy/.config/acme", "grep -d rec x /opt", "grep -drecurse x /opt",
			"grep --directories=recurse x /opt", "grep --dir=rec x /opt", "grep -r x /proc/self",
		},
		"第二轮复查：kubectl 读写本机文件": {
			"kubectl get --filename=/home/u/.docker/config.json", "kubectl describe --filename /opt/app/db.yaml",
			"kubectl get -k /opt/app", "kubectl get --kustomize=/opt/app",
			"kubectl version --client --profile=cpu --profile-output=/tmp/x", "kubectl get pods --cache-dir=/tmp/x",
			"kubectl cluster-info dump --output-directory=/tmp/x", "kubectl get pods --log-file=/tmp/x",
			"kubectl get pods -s https://10.0.0.9:6443", "kubectl get pods --server=https://10.0.0.9:6443", // -s 是 --server 的简写：连到别的服务器会把本机的集群令牌发过去
		},
		"第二轮复查：* 中间写全关键词或后缀": {
			"cat /opt/app/conf/*_password.txt", "head /srv/app/*_secret.json", "cat /opt/app/conf/*-kubeconfig.yaml",
			"cat /etc/pki/tls/private/*-server.key", "cat /opt/app/*_prod.env", "cat /opt/app/*.env.bak", "cat /opt/app/*.key.old",
		},
		"第二轮复查：其它": {
			"cat /opt/app/vault-token.out", "cat /etc/kubernetes/admin.conf.20261220", "tail /etc/kubernetes/admin.conf.2026*",
			"ss -F /tmp/x", "ss --filter=/tmp/x", "dmesg -K /tmp/x", "dmesg --kmsg-file=/tmp/x",
		},
		"zcat 递归": {"zcat -rf /home/deploy/.config/acme", "zcat --recursive -f /opt/app/conf"},
		"grep 长选项缩写": {
			"grep --reg=. " + tok, "grep --rege=. " + tok, "grep --regex=. " + tok,
			"egrep --reg=. " + tok, "zgrep --reg=. " + tok, "grep --fil=" + tok + " /var/log/messages",
			"grep --no-such-option x /var/log/messages", "grep --co x /var/log/messages",
		},
		"/proc 下的链接": {
			"cat /proc/self/root" + tok, "cat /proc/1/root/etc/kubernetes/admin.conf",
			"cat /proc/thread-self/root/root/.pgpass", "cat /proc/self/task/1/root/root/.pgpass",
			"cat /proc/self/cwd/.pgpass", "cat /proc/self/fd/3", "cat /proc/1/map_files/x",
			"cat /proc/self/root/etc/sh*dow", "cat /proc/self/root/home/deploy/.config/acme/*",
			"grep x /proc/self/root/opt/app/conf/prod/db.yml",
		},
		"方括号字符类": {
			"cat /home/deploy/.config/acme/app_release_[[:alpha:]]oken",
			"cat app_release_[!]]oken", "cat /root/.pgpas[[:alpha:]]", "cat /srv/app/.e[[:alpha:]]v",
			"cat /srv/app/*[[:alnum:]]", "cat /etc/kubernetes/*[[:alpha:]]", "cat /home/app/i[[:alpha:]]_rsa",
			"cat /srv/app/[[=t=]]oken",
		},
		"其它能读文件的选项": {
			"ls -d /tmp | sort --files0-from=-", "sort --files0-from=/tmp/list",
			"dmesg -F " + tok, "dmesg --file=" + tok, "date -f " + tok, "date --file=" + tok,
			"file -f " + tok, "file -m " + tok + " /etc/hosts", "file --magic-file=" + tok + " /etc/hosts",
			"wc --files0-from=" + tok, "du --files0-from=" + tok, "find /tmp -files0-from " + tok,
			"kubectl get ns default -o go-template-file=" + tok, "kubectl get ns default -o jsonpath-file=" + tok,
			"kubectl get ns default -ojsonpath-file=" + tok, "kubectl get ns default --output=templatefile=" + tok,
			"kubectl get ns default -o go-template --template=" + tok,
			"last -f " + tok, "who " + tok, "rpm -q --specfile " + tok, "rpm -qp /tmp/x.rpm",
		},
		"相对路径 ..": {
			"cat ../../etc/kubernetes/admin.conf", "cat ../../../../../../etc/kubernetes/admin.conf",
			"head ../../opt/app/conf/prod/db.yml",
		},
		"长选项缩写绕过禁用选项（老问题）": {
			"sort --o=/tmp/x /etc/hostname", "sort --out=/home/simpleops_ro/x /etc/hosts",
			"sort --comp=gzip -S 1K /etc/hosts", "tail --fo /var/log/messages",
			"systemctl --ho=user@other status sshd", "systemctl --roo=/ status sshd",
			"journalctl --vacuum-s=1K", "journalctl --fol", "dmesg --cl", "date --s=2026-01-01",
			"kubectl get pods --watch-only",
		},
		"passwd 例外只认 /etc/passwd": {
			"cat /etc/mosquitto/passwd", "cat /var/lib/rancher/k3s/server/cred/passwd", "cat passwd",
		},
		"备份和变体": {
			"cat /srv/app/.env.bak", "cat /srv/app/.env.production", "cat /srv/app/.env.local", "cat /srv/app/prod.env",
			"cat /root/.pgpass.bak", "cat /home/app/kubeconfig.yaml", "cat /home/app/prod.kubeconfig",
			"cat /srv/kubeconfig-prod", "cat /etc/kubernetes/admin.conf.bak", "cat /srv/tls/server.key.orig",
			"cat /srv/tls/server.key~", "cat /srv/tls/server.key.rpmsave",
		},
		"* 前后带半个关键词": {
			"cat /srv/app/db_p*", "cat /etc/nginx/.htp*", "cat /srv/vault/*oken",
			"cat /srv/tls/server.k*", "cat /srv/app/*ecret.json", "cat /srv/.vault-*", "cat /srv/app/db_?*",
		},
	}
	for group, commands := range cases {
		for _, command := range commands {
			var policyErr *PolicyError
			if err := CheckReadOnly(command); !errors.As(err, &policyErr) {
				t.Errorf("%s：应该拒绝 %q，实际结果: %v", group, command, err)
			}
		}
	}
	SetCredentialPaths([]string{"/opt/app/conf/prod", "/run/credentials"})
	t.Cleanup(func() { SetCredentialPaths(nil) })
	for _, command := range []string{"grep -r '' /opt/app/conf", "cat /proc/self/root/opt/app/conf/prod/db.yml",
		"cat ../../opt/app/conf/prod/db.yml", "cat /var/run/credentials/app.service/dbpass", "cat /var/run/credentials/app.service/*"} {
		var policyErr *PolicyError
		if err := CheckReadOnly(command); !errors.As(err, &policyErr) {
			t.Errorf("配置路径：应该拒绝 %q，实际结果: %v", command, err)
		}
	}
}

// 安全审查里的误伤：这些常见只读命令要放行。
func TestSecurityReviewFalsePositivesAllowed(t *testing.T) {
	for _, command := range []string{
		"cat /etc/pam.d/password-auth", "cat /etc/pam.d/common-password", "cat /etc/passwdqc.conf",
		"tail -n 100 /opt/token-service/logs/token-service.log",
		"tail -n 100 /home/app/logs/password-reset.log", "tail -n 100 /home/app/logs/password-reset.log.1",
		"cat /etc/systemd/system/token-refresh.service", "tail -n 100 /home/app/logs/*.log",
		"grep --binary-files text password /var/log/app.log", "grep --binary-files=text -i password /var/log/app.log",
		"grep --colo=never error /var/log/messages", "grep --fixed -i error /var/log/messages",
		"column -t -N password,user /srv/report.csv", "grep -rn error /var/log/nginx/", "grep -r -i oom /var/log",
		"grep -e a -e token /var/log/app.log", "grep -c error /var/log/messages", "grep -A 3 -B2 error /var/log/messages",
		"grep --color=never error /var/log/messages", "grep --max-count 5 error /var/log/messages",
		"grep '[n]ginx' /var/log/messages", "ps aux | grep '[n]ginx'",
		"date -r /var/log/messages", "file /etc/hosts",
		"kubectl get pods -o jsonpath='{.items[*].metadata.name}'", "kubectl -n demo-shop logs deploy/upload-file-svc --tail=5",
		"kubectl get pods -o wide", "kubectl get deploy storefront -o yaml",
		"kubectl get pods -o jsonpath={.items[*].spec.securityContext.seccompProfile.type}", "kubectl version --client",
		"journalctl --cursor 's=abc' --no-pager", "file --mime-type /etc/hosts", "rpm -q --scripts nginx",
		"who -b", "last -n 5", "rpm -q --provides nginx", "rpm -qa", "rpm -qi nginx",
		"journalctl --since -1h --no-pager", "systemctl --no-pager status sshd", "sort -k2 -t, /srv/report.csv",
		"tail --lines=20 /var/log/messages", "cat /etc/*release", "wc -l /var/log/messages", "du -sh /var/lib/*",
		"cat /etc/kubernetes/manifests/kube-apiserver.yaml", "cat /srv/app/config.yml",
		// 第二轮复查：半个关键词只有一个字母、又不在词首时不算
		"cat /etc/hosts*", "tail -n 100 /opt/app/logs/access*", "cat /etc/nginx/sites-enabled/default*",
		"grep x /etc/security/limits*", "cat /home/u/app/logs/app.log.*", "kubectl cluster-info", "ss -tlnp",
	} {
		if err := CheckReadOnly(command); err != nil {
			t.Errorf("应该放行 %q，却被拒绝: %v", command, err)
		}
	}
}

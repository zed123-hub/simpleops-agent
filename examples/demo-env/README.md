# demo-env：演示用的“被运维项目”

这个目录**不属于 SimpleOps Agent**，Agent 的安装包里也没有它。

它在一台 Linux 机器上模拟一个“被运维的项目”：项目有自己的 Grafana、自己的 Kubernetes（k3s）和几个测试应用，
项目管理者再按 [docs/给项目管理者.md](../../docs/给项目管理者.md) 的方式为 Agent 建只读账号、登记资源。
这样就能在一台虚拟机上完整演示“Agent 只读接入项目已有的中间件”。

| 目录 / 文件 | 扮演的角色 | 内容 |
| --- | --- | --- |
| `grafana/run-demo-grafana.sh` | 项目自己的 Grafana | 容器 `demo-grafana`，端口 3000，匿名只读访问，允许被内嵌显示 |
| `grafana/provisioning/` | 项目管理者配置的 Grafana | Prometheus 和 Alertmanager 数据源 + 三个看板：“vm-01 主机概览”“Demo Shop 应用与告警”“SimpleOps 查询（PromQL）” |
| `grafana/create-viewer-token.sh` | 管理者给 Agent 建账号 | Viewer 角色的服务账号，令牌直接交给 Agent（不显示） |
| `grafana/install-mcp-grafana.sh` | 管理者提供 MCP 服务 | 安装 Grafana 官方的 mcp-grafana（校验哈希） |
| `k3s/install-k3s.sh` | 项目自己的 Kubernetes | 单独的一套 k3s（服务名 k3s-simpleops，数据目录与其它安装分开） |
| `k3s/demo-shop.yaml` | 项目的应用 | 命名空间 demo-shop：正常的 web、cache，以及几个故意出问题的应用供排查练习 |
| `k3s/grant-readonly.sh` | 管理者给 Agent 建账号 | 只读 ServiceAccount（看不到 Secret），kubeconfig 放到只读账号 simpleops_ro 名下 |
| `inventory.demo.json` | 管理者写的资源登记 | 登记主机、Prometheus、Grafana 和 Grafana MCP |
| `app/` | 项目的业务应用 | `storefront` 网店前台（NodePort 30080，有 `/metrics`）和模拟顾客访问的 `shopper` |
| `monitoring/` | 项目自己的监控和告警 | `demo-prometheus`（9190）、`demo-alertmanager`（9193）、`demo-blackbox`（9115）三个容器，5 类告警规则，中文告警邮件 |
| `setup-mail.sh` | 一键设置演示告警的发信（推荐） | 用你自己的两个邮箱模拟发信和收信：只填发信邮箱、授权码、收件人，先试发成功再写入演示告警 |
| `monitoring/set-smtp.sh` | 管理者配置发信账号（只配演示告警） | 你自己输入 SMTP 密码或授权码，只写进 600 权限的文件，不显示 |
| `alerting/drill.sh` | 告警演练 | 安全地制造五类告警，时间到自动恢复 |
| `alerting/send-test-alert.sh` | 测试通知 | 直接给 Alertmanager 发一条测试告警，确认邮件能收到 |
| `alerting/connect-simpleops-agent.sh` | 管理者把告警接到 Agent | 生成推送令牌（不显示）分别交给 Agent 和 Alertmanager，在 Agent 里登记告警来源，Alertmanager 加一个推给 Agent 的接收者 |
| `knowledge/docs/` | 项目自己的运维文档 | 架构说明、storefront 手册、磁盘满 / 内存高 / Pod 反复重启的排查、告警分级，共 6 篇 Markdown |
| `knowledge/seed-knowledge.py` | 管理者把文档交给知识库平台 | 打包上传到另外安装的知识库平台 SimpleOps Knowledge（按目录建好，负责人“演示项目负责人”，疑似密码自动打码），再建 10 道检索评估题（`eval-cases.json`）；重复运行时内容没变的文档会跳过 |

先在虚拟机上装好 SimpleOps Agent（演示登记要换掉它的整个资源登记，请用一套新装的），再建只读账号 `simpleops_ro`、把私钥交给 Agent
（下面的 `k3s/grant-readonly.sh` 和 `inventory.demo.json` 都用它）。root，在本目录执行：

```bash
ssh-keygen -t ed25519 -N "" -C simpleops-agent -f ./simpleops_ro_ed25519
bash ../../deploy/add-readonly-account.sh "$(cat simpleops_ro_ed25519.pub)"
bash ../../deploy/set-credential.sh simpleops_ro_ed25519 < ./simpleops_ro_ed25519 && rm simpleops_ro_ed25519
```

执行顺序（root，在虚拟机上）：

```bash
bash grafana/run-demo-grafana.sh
bash grafana/install-mcp-grafana.sh
bash grafana/create-viewer-token.sh
bash k3s/install-k3s.sh
kubectl --kubeconfig /etc/rancher/k3s-simpleops/k3s.yaml apply -f k3s/demo-shop.yaml
bash k3s/grant-readonly.sh
```

第二部分：业务应用、监控和告警：

```bash
bash app/install-app.sh                                   # storefront + shopper
OWNER_EMAIL=负责人邮箱 bash monitoring/run-demo-monitoring.sh # Prometheus / Alertmanager / blackbox
bash grafana/update-provisioning.sh                       # Grafana 改用 demo-prometheus，加“Demo Shop 应用与告警”看板
```

发告警邮件需要一个能发信的邮箱账号（SMTP）。不用自己搭邮件服务器，用你自己的两个邮箱就行：一个发、一个收。
在演示机器上自己执行，授权码由你输入，不会显示在屏幕上：

```bash
sudo bash setup-mail.sh
```

它只问三样：发信邮箱（Gmail / QQ / 163 / 126 自动填服务器，其它邮箱手工填）、发信邮箱的授权码（Gmail 是“应用专用密码”）、收件人。
先真的发一封“【SimpleOps 演示】发信测试”，发不出去什么都不改；发成功后写入演示告警（demo-alertmanager），
最后可以发一条测试告警走一遍完整流程。只想单独改发信设置时，也可以用 `monitoring/set-smtp.sh`。

第三部分：把告警接到 SimpleOps Agent（Agent 自动调查，把结论发给负责人）。先按下面[把演示登记交给 Agent](#把演示登记交给-agent)做完，登记里没有 demo/dev 环境时脚本会停下：

```bash
bash alerting/connect-simpleops-agent.sh      # 令牌、登记、Alertmanager 接收者，一次做完
bash alerting/send-test-alert.sh          # 发一条测试告警，Agent 的“故障”页面会出现一条故障
```

Agent 发调查结论用的是 Agent 自己的通知设置，和演示告警分开：在 Agent 网页“设定 › 通知”里加一个邮件渠道
（可以用同一个发信邮箱和授权码），再到“资源管理”里 demo/dev 环境卡片上设通知规则（调查完成 → 这个渠道 → 负责人邮箱）。

所以每条告警负责人会收到两封邮件：一封是 Alertmanager 发的告警本身，一封是 Agent 调查后的结论（带来源；要带故障页面链接，在“设定 › 通知”里打开“通知里带 SimpleOps 链接”）。

第四部分（可选）：把示例文档交给知识库平台。先在平台的“项目和库”里建好项目 `demo` 和环境 `dev`，再在装了平台的机器上执行（安装令牌从平台的配置里读，不显示）：

```bash
bash -c 'set -a; source /etc/simpleops-knowledge/knowledge.env; exec python3 knowledge/seed-knowledge.py'
```

## 告警

| 告警 | 条件 | 级别 | 演练方法 |
| --- | --- | --- | --- |
| `DemoAppPortDown` 应用端口挂了 | blackbox 探测 `storefront /healthz` 连续 1 分钟失败 | critical | `drill.sh port`：storefront 缩到 0 个副本 |
| `DemoHostCPUHigh` CPU 高 | CPU 使用率 > 90% 持续 2 分钟 | warning | `drill.sh cpu`：每个核一个 nice 19 空循环 |
| `DemoHostMemoryHigh` 内存高 | 1 − MemAvailable/MemTotal > 90% 持续 2 分钟 | warning | `drill.sh memory`：逐步占用到约 92%，始终留 150 MB |
| `DemoHostDiskHigh` 磁盘满 | 任一实际分区使用率 > 90% 持续 2 分钟 | warning | `drill.sh disk`：临时 256 MB 数据盘写到 95% |
| `DemoHostNetworkHigh` 网络负载高 | 任一网卡（不含 lo、veth）收或发 > 10 MB/s 持续 2 分钟 | warning | `drill.sh network`：从 storefront 下载，经过 k3s 网桥 cni0 |

- 阈值写在 `monitoring/rules/demo-alerts.yml` 的表达式里，改完重新执行 `run-demo-monitoring.sh`（会先用 `promtool` 检查规则，再热加载）。
- 演练：`bash alerting/drill.sh <port|cpu|memory|disk|network> [分钟]`，时间到自动恢复，`bash alerting/drill.sh stop` 立即结束。
  规则大多要“持续 2 分钟”，所以开始后 2～4 分钟才触发，负责人会先后收到“告警”和“已恢复”两封邮件。
- 告警邮件是中文的（模板 `monitoring/templates/email.tmpl`），同一类告警 30 秒内的合并成一封，没恢复的 4 小时提醒一次。
- 查看：Prometheus `http://<本机地址>:9190/alerts`，Alertmanager `http://<本机地址>:9193`，Grafana 看板“Demo Shop 应用与告警”。
  脚本默认用本机第一个 IP（`hostname -I`）当浏览器访问的地址，可以用环境变量 `PUBLIC_HOST` / `APP_HOST` / `PUBLIC_URL` 指定。

## 把演示登记交给 Agent

第一、二部分装好后，用 `inventory.demo.json` 替换 Agent 的登记文件（先备份原来的），检查一遍再重启。里面浏览器打开用的地址 `192.0.2.10` 和
主机指纹 `SHA256:AAAA…` 是占位的，下面的 `sed` 换成这台机器的（浏览器访问用的不是第一个 IP 时自己改）：

```bash
cp /var/lib/simpleops-agent/inventory.json /var/lib/simpleops-agent/inventory.json.bak.$(date +%Y%m%d%H%M%S)
IP=$(hostname -I | awk '{print $1}')
FP=$(ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $2}')
sed -e "s/192\.0\.2\.10/$IP/g" -e "s#SHA256:A*\"#$FP\"#" inventory.demo.json > /tmp/inventory.json
install -m 640 -o simpleops-agent -g simpleops-agent /tmp/inventory.json /var/lib/simpleops-agent/inventory.json
sudo runuser -u simpleops-agent -- bash -c 'set -a; source /etc/simpleops-agent/simpleops.env; set +a; exec /usr/bin/simpleops-check -config /etc/simpleops-agent/config.yaml -probe'
systemctl restart simpleops-agent
```

不能在网页“资源管理 › 编辑完整 JSON”里粘贴：一套 Agent 只管一个项目，项目 ID 建好后在网页上不能改，新装的是 `default`，演示登记是 `demo`。
换过一次以后，再改就可以用网页。

`simpleops-check -probe` 会真的启动一次 mcp-grafana，列出它提供的工具；`allowed_tools` 里有、但 mcp-grafana 没提供的工具会给出警告。
这时还没做第三部分，会报告警来源的令牌读不到，做完第三部分就好了。

## 几点说明

- **kubectl**：k3s 自带的 kubectl 在没设 `KUBECONFIG` 时会优先读 `/etc/rancher/k3s/k3s.yaml`（另一套 k3s 的管理员配置）。
  `install-k3s.sh` 把 `/usr/local/bin/kubectl` 换成一个小包装：当前用户有 `~/.kube/config` 就用自己的。
  恢复原样：`ln -sf k3s /usr/local/bin/kubectl`。root 操作演示集群时用 `export KUBECONFIG=/etc/rancher/k3s-simpleops/k3s.yaml`。
- **故意的故障**：`order-worker`（连不上数据库，反复重启）、`report-api`（镜像拉不下来）、`memory-hog`（内存超过 32Mi 上限被杀，OOMKilled）。
  可以问 Agent：“demo-shop 里哪些 Pod 不正常，为什么？”
- **内置浏览器**：Grafana 开了匿名只读访问和 `allow_embedding`，所以证据里的 Grafana 链接能在 Agent 页面右侧直接打开。
  真实项目里是否开放匿名访问由项目管理者决定；不开放时右侧面板会显示 Grafana 登录页，或者用“在系统默认浏览器打开”。
- **主机指标要有 node_exporter（9100）**：演示项目的 Prometheus 只**读取**本机 node_exporter 的指标。机器上没有的话
  先装一个（例如 `apt install prometheus-node-exporter` 或 `dnf install node_exporter`），
  否则 CPU、内存、磁盘、网络四类告警不会触发。机器上已有的监控（例如 GitLab 自带的 Prometheus 9090、Alertmanager 9093）不动。
- **卸载演示环境**：`docker rm -f demo-prometheus demo-alertmanager demo-blackbox && docker volume rm demo-prometheus-data demo-alertmanager-data && rm -rf /opt/demo-env/monitoring`；
  `kubectl -n demo-shop delete deploy storefront shopper svc storefront cm storefront-code`；`docker rm -f demo-grafana && docker volume rm demo-grafana-data`；
  `/usr/local/bin/k3s-simpleops-uninstall.sh`（机器上还有别的 k3s 服务时，它只删自己的服务，不动共用的 k3s 程序和别的数据），
  再 `rm -rf /var/lib/rancher/k3s-simpleops /etc/rancher/k3s-simpleops`；
  `rm /usr/local/bin/mcp-grafana /etc/simpleops-agent/credentials/grafana_viewer_token`。

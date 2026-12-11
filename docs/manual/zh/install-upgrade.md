# 安装、升级与备份

SimpleOps 只安装它自己：一个后端服务（网页编在程序里）和它的数据库，不安装任何中间件。

## 安装

安装包在 GitHub 仓库的 Releases 页面，按系统选一种。下面以 x86_64（amd64）为例，ARM 机器把文件名里的 `amd64` 换成 `arm64`。

| 系统 | 安装包 | 怎么装 |
| --- | --- | --- |
| RHEL、Rocky、AlmaLinux、openEuler 等 | `simpleops-agent-linux-amd64.rpm` | `sudo dnf install ./simpleops-agent-linux-amd64.rpm`，再运行 `sudo simpleops-agent-setup` |
| Debian、Ubuntu | `simpleops-agent-linux-amd64.deb` | `sudo apt install ./simpleops-agent-linux-amd64.deb`，再运行 `sudo simpleops-agent-setup` |
| 其他带 systemd 的 Linux | `simpleops-agent-linux-amd64.tar.gz` | 解压后在解压出的目录里运行 `sudo bash deploy/install.sh` |
| 容器 | 仓库里的 `deploy/docker/docker-compose.yml` | `docker compose up -d`，文件开头写了可以改的几项 |

rpm 和 deb 只负责放文件，装包时不能提问，所以装完要再运行一次 `simpleops-agent-setup` 完成设置；tar 包的 `install.sh` 做的是同一件事。设置过程：

1. 建运行服务的系统账号 `simpleops-agent`（已有就跳过）。
2. 按提示选择数据库：
   - **内置**：在本机用容器跑一个 PostgreSQL（只听 127.0.0.1:15432），每天 03:30 自动备份、保留 7 份。适合单机和演示。
   - **外部**：填你们已有的 PostgreSQL 连接串，高可用和备份由你们负责。要求 PostgreSQL 15 以上并装好 pgvector 扩展。安装脚本会先连一次这个库做体检（和 `simpleops-check db` 一样）：连不上、版本太低、字符集不是 UTF8、pgvector 既没装也启用不了等必须改的问题，脚本会列出原因并停下，不会显示“完成”；改好后再运行一次 `install.sh` 就行。只是建议改的问题（例如 pgvector 版本偏旧）会列出来，安装照常继续。
3. 写好配置、启动服务。服务名是 `simpleops-agent`，默认端口 18800。最后打印网页地址（按本机的 IP 和端口），用浏览器打开，用根账号 `SimpleOps` 登录，第一次登录会自动打开上手引导（见[快速上手](quickstart.md)）。
4. **正式使用前先改根账号密码**：登录后点左下角头像 › 修改密码。设置结束时也会提醒这一句。根账号还在用初始密码时，网页上不能更换数据库地址。

安装时不需要准备大模型的 API Key：没有 Key 服务也照常启动，Key 在上手引导第 1 步里填。新装的资源登记只有一个空的“默认项目 / 默认环境”（时区取这台机器的时区），Agent 所在的这台机器在引导第 2 步登记。

开着 firewalld 或 ufw 时，安装脚本会打印放行端口的命令，但不会自己改防火墙，需要的话自己运行。

| 内容 | 位置 |
| --- | --- |
| 程序 | `/usr/bin/simpleops-server`、`/usr/bin/simpleops-check`、`/usr/bin/simpleops-agent-setup` |
| 脚本、配置模板、这份手册的副本 | `/usr/share/simpleops-agent/` |
| 服务配置、安装令牌、脚本交来的凭据 | `/etc/simpleops-agent/`（`config.yaml`、`simpleops.env`、`credentials/`） |
| 数据（资源登记、网页交来的凭据、加密密钥） | `/var/lib/simpleops-agent/` |
| 内置数据库的备份 | `/var/lib/simpleops-agent/backups/` |

服务用专门的系统账号 `simpleops-agent` 运行，不用 root。

## 网络受限时安装

国内网络、或者装在不能上外网的内网时，安装过程里要联网的只有两处：下载安装包（GitHub），和内置数据库第一次启动时拉 PostgreSQL 镜像（Docker Hub）。程序本身启动、升级都不联网。

**安装包下载慢或下不了**：在能访问 GitHub 的电脑上从 Releases 页面下载，拷到服务器上再装，例如 `sudo dnf install ./simpleops-agent-linux-amd64.rpm`。每个版本都附了 `checksums.txt`，拷过去后可以用 `sha256sum -c checksums.txt --ignore-missing` 核对。

**拉不到数据库镜像**（安装时报“下载镜像失败”）：任选一种，然后重新运行 `sudo simpleops-agent-setup`。

- 用 Releases 里的离线镜像包：下载和机器架构对应的 `simpleops-postgres-image-linux-amd64.tar.gz`（ARM 是 `arm64`；它就是 `pgvector/pgvector:0.8.7-pg18` 镜像的原样导出），拷到服务器上导入：

  ```bash
  sudo docker load -i simpleops-postgres-image-linux-amd64.tar.gz    # 用 Podman 就是 sudo podman load -i …
  ```

  导入后安装脚本发现本机已有镜像，就不再下载。离线包的校验值在同一个 Release 的 `offline-images.sha256` 里。
- 给 Docker 配镜像加速：在 `/etc/docker/daemon.json` 的 `registry-mirrors` 里写你们公司或云厂商提供的加速地址，重启 Docker。
- 用公司自己的镜像仓库：把 `pgvector/pgvector:0.8.7-pg18` 推到你们的仓库（例如 Harbor），安装时指定地址：`sudo SIMPLEOPS_PG_IMAGE=registry.example.com/library/pgvector:0.8.7-pg18 simpleops-agent-setup`。只在第一次安装时生效。

**容器方式**：同一个 Release 里还有 `simpleops-agent-image-linux-amd64.tar.gz`（Agent 自己的镜像），和数据库离线包一起 `docker load` 之后，再 `docker compose up -d`。

**装好以后**：

- 使用手册默认从 GitHub 读，连不上时读安装包里的副本。机器上不了外网时，在 `config.yaml` 里写 `product_docs: {offline: true}`，省得每次先等联网超时（见下面“官方文档的来源”）。
- 大模型：DeepSeek、通义千问、Kimi、智谱等国内服务直接能用；完全不出内网就接本地模型（见[模型与用量](models.md)）。
- “联网查官方资料”要访问各个软件的官方网站，默认是关着的；上不了外网时保持关闭（见[设定、账号与外观](settings.md)）。

## 配 HTTPS

SimpleOps 自己只提供 HTTP。要用 HTTPS（域名、证书），放在 Nginx 或 Caddy 后面，按下面四步做。

**1. 让 SimpleOps 只听本机**，免得有人绕过代理直接用 HTTP 访问。改 `/etc/simpleops-agent/config.yaml`：

```yaml
server:
  listen: "127.0.0.1:18800"
  trusted_proxies: ["127.0.0.1"]     # 认代理转发来的真实地址，登录次数限制和操作日志才对（见“安全与数据去向”）
incidents:
  public_url: "https://ops.example.com"   # 通知里“打开故障页面”的链接，换成 HTTPS 的地址
```

改完 `sudo systemctl restart simpleops-agent`。防火墙上原来为 18800 开的口子可以关掉。

**2. 配 Nginx**（证书路径换成你们自己的）：

```nginx
server {
    listen 443 ssl;
    server_name ops.example.com;
    ssl_certificate     /etc/nginx/certs/ops.example.com.crt;
    ssl_certificate_key /etc/nginx/certs/ops.example.com.key;

    client_max_body_size 210m;        # 知识库一次最多上传 200MB

    location / {
        proxy_pass http://127.0.0.1:18800;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;          # 答复是边查边推的，不能攒到最后才发
        proxy_read_timeout 600s;      # 一次调查可能要好几分钟
    }
}

server {
    listen 80;
    server_name ops.example.com;
    return 301 https://$host$request_uri;
}
```

`proxy_buffering off` 和 `proxy_read_timeout` 不能省：少了前者，答复要等全部查完才一下子出来；后者太短（Nginx 默认 60 秒），查得久的问题会中途断开（回答在服务器上照常进行，刷新页面能接着看，但体验不好）。`client_max_body_size` 太小时，上传大文件会报 413。

**或者配 Caddy**（自动申请和续期证书，不用另外处理证书）：

```
ops.example.com {
    reverse_proxy 127.0.0.1:18800
}
```

Caddy 默认不缓冲答复、不限上传大小、不设读超时，不用另外加设置。

**3. 告警推送地址改成 HTTPS**：监控系统（Alertmanager 等）推告警的地址换成 `https://ops.example.com/api/v1/alerts/<项目>/<环境>/<告警来源>`。证书是你们自己签的时，要在监控系统那边配好信任这个证书。

**4. 检查**：用 HTTPS 地址打开网页、登录、问一个问题，答复应该一边查一边出来；“设定 › 操作日志”里你的登录记录显示的是你电脑的地址，不是 `127.0.0.1`。

容器方式：把 `docker-compose.yml` 里的端口改成 `"127.0.0.1:18800:18800"`，代理照样连 `127.0.0.1:18800`。这时 SimpleOps 看到的来源地址是 Docker 网络的网关，`trusted_proxies` 要写这个网关地址（`docker network inspect <网络名>` 里的 `Gateway`）。

## 升级

- rpm / deb：下载新版本的包，用和安装时一样的命令再装一次。装包时会自动更新服务并重启，不用再运行 `simpleops-agent-setup`。
- tar 包：解压新版本，再运行一次 `sudo bash deploy/install.sh`。
- 容器：`docker compose pull && docker compose up -d`。

升级会保留 `config.yaml`、资源登记、凭据和数据库，数据库表结构的变化在服务启动时自动执行。

升级前建议先备份数据库（内置数据库：`bash /usr/share/simpleops-agent/deploy/backup-db.sh pre-upgrade`）。有的版本改了数据库表结构，旧程序会拒绝在新表结构上启动，这时回退要同时恢复旧程序和升级前的备份。

## 备份和恢复

- 内置数据库每天自动备份；“设定 › 数据库”能看到最近的备份。
- 恢复用 `bash /usr/share/simpleops-agent/deploy/restore-db.sh <备份文件>`，会停服务、恢复、再启动。页面上不提供恢复按钮。
- 外部数据库由你们自己的备份方案负责。

## 更换数据库地址

数据库换了机器、换成集群给的 VIP，或者从内置数据库换到你们自己的 PostgreSQL 时，不用重装，在网页上换地址就行。知识库和其他数据（账号、对话、故障、模型设置等）在同一个库里，所以是**整库一起换**，知识库跟着换。

**谁能换**：只有根账号 `SimpleOps`，而且要先改掉初始密码。管理员能看到现在用的是哪个库，但看不到更换按钮。

**在哪换**：“知识库 › 设置 › 存储位置”或“设定 › 数据库”，点“更换数据库地址”：

1. **填新地址**：主机（IP、域名或集群的 VIP）、端口、库名、账号、密码，也可以切到“连接串”整条粘贴。点“测试”：按启动时的标准体检一遍（能不能连上、版本、字符集、pgvector），并报告这个库里有什么——空库、SimpleOps 的数据（账号、知识库文档、对话、模型、故障各多少）、还是别的系统的表（和 SimpleOps 的表重名会列出来，不能换）。**测试只读，不会改新库。**
2. **确认**：页面列出换过去会怎样（例如空库会建一个新的根账号、所有人要重新登录），再输一次根账号密码，并手动输入新库的库名（不能粘贴），防止手滑。
3. **重启**：服务先等正在回答的问题和正在跑的后台任务做完（最多 1 分钟，这期间新提问会提示稍后再试），然后自己重启，启动时先试新地址：
   - 成功：用新库里的账号重新登录。
   - 连不上、建表失败、启动超时：**自动换回原来的地址**，页面上显示没换成的原因，原来的登录还有效。

换过之后，“存储位置”卡片上显示“换过的地址（谁、什么时候换的）”，并有“换回上一个”按钮。每次更换（成功、失败）都记在操作日志里（换到哪个库就记在哪个库），不记密码。

几件要知道的事：

- **网页不复制数据**。要把现在的数据带过去，先按下面“把数据带到新库”导出、导入，再来换地址。
- 新地址用数据目录里的 `secret.key` 加密后存在 `/var/lib/simpleops-agent/database.json`，优先于安装时写的地址；安装时的地址不改，随时能回去。
- 换到另一套 SimpleOps 用过的库时，那个库里的模型 API Key、通知渠道密钥是用那一套的 `secret.key` 加密的，这边解不开，要重新填；测试时会提示有几个解不开。
- 换到空库会新建根账号 `SimpleOps`（初始密码）。要在网页上“换回上一个”，得先把新库里根账号的初始密码改掉；或者在服务器上用下面的命令换回。
- 内置数据库的每日备份只备份内置数据库：换到外部库之后，备份由你们的数据库管理员负责。

**网页进不去时用命令行**（root 执行，和网页走同一套：测试 → 手输库名确认 → 重启 → 不成功自动换回；连接串在提示时输入，不显示）：

```bash
bash /usr/share/simpleops-agent/deploy/switch-db.sh status    # 现在用的库、安装时的地址、上一个地址、最近一次更换
bash /usr/share/simpleops-agent/deploy/switch-db.sh test      # 只测试一个新地址
bash /usr/share/simpleops-agent/deploy/switch-db.sh switch    # 换到新地址
bash /usr/share/simpleops-agent/deploy/switch-db.sh back      # 换回上一个地址
bash /usr/share/simpleops-agent/deploy/switch-db.sh install   # 回到安装时的地址
```

### 把数据带到新库

最好在没人用的时候做：导出之后、换地址之前新写进去的数据不会带过去。

1. **导出现在的库**：
   - 内置数据库：`bash /usr/share/simpleops-agent/deploy/backup-db.sh before-switch`，文件在 `/var/lib/simpleops-agent/backups/simpleops-<时间>-before-switch.dump`。
   - 外部数据库：`pg_dump -Fc -d '<现在的连接串>' -f simpleops.dump`。
2. **准备新库**：由数据库管理员建好库（UTF8）和账号，并在新库里启用 pgvector（要有权限的账号执行一次）：

   ```bash
   psql '<新库连接串（管理员账号）>' -c 'CREATE EXTENSION IF NOT EXISTS vector'
   ```

3. **导入**（`pg_restore` 用 16 及以上版本的客户端）：

   ```bash
   pg_restore --no-owner --no-privileges --no-comments --exit-on-error -d '<新库连接串>' <导出的文件>
   ```

   `--no-owner --no-privileges` 让表归新库的账号所有；`--no-comments` 跳过扩展上的注释（普通账号改不了，不跳过会报 `must be owner of extension vector`，不影响数据）。
4. 在网页上更换数据库地址：测试结果应显示“SimpleOps 的数据”，账号、知识库文档、对话的数量和原来对得上；同一台服务器上的数据目录没变，API Key 都能解开。

## 部署后自检

```bash
sudo runuser -u simpleops-agent -- bash -c 'set -a; source /etc/simpleops-agent/simpleops.env; \
  exec /usr/bin/simpleops-check -config /etc/simpleops-agent/config.yaml -probe'
```

`simpleops-check` 检查配置、凭据和每个登记资源的连通性；`simpleops-check db` 体检数据库。

## 官方文档的来源

Agent 回答“SimpleOps 怎么用”时，按程序版本去 GitHub 上的项目仓库取这份手册，只请求手册页面，不带任何环境信息；连不上时读安装包带的副本（`/usr/share/simpleops-agent/docs/manual`）。装在内网的机器可以在 `config.yaml` 里写 `offline: true` 只读副本，省得每次先等联网超时；也可以把地址换成镜像：

```yaml
product_docs:
  base_url: "https://raw.githubusercontent.com/zed123-hub/simpleops-agent"   # 默认值，可以换成镜像或公司自己的 Git 服务器
  offline: false
```

## 卸载

- rpm / deb：`sudo dnf remove simpleops-agent` 或 `sudo apt remove simpleops-agent`。会停掉服务、删掉程序；配置、凭据和数据留着，卸载结束时会列出它们在哪、怎么手动删。
- tar 包：`sudo bash /usr/share/simpleops-agent/deploy/uninstall.sh`。加 `--purge` 会连数据和凭据一起删。

卸载不会删除项目管理者为 SimpleOps 建的账号，那些账号请在你们那边删除或禁用。用的是外部数据库时，库里的数据由数据库管理员处理。

# 安装、升级与备份

**先说清楚一件事：SimpleOps 的程序和数据库是分开的，和一般的应用程序一样。**

- SimpleOps Agent 和知识库平台 SimpleOps Knowledge 各是一个程序，各用一个 PostgreSQL 库（Agent 用 `simpleops`，知识库平台用 `simpleops_knowledge`）。
- 安装时只装程序，**不装数据库，也不问数据库**。程序装好就能启动；第一次打开网页，用默认管理员登录，第一页就是“连接数据库”：填数据库服务的地址、专属账号和密码，测试，保存，程序自己建库、建表。
- 数据库放在哪是你们定的：生产环境推荐数据库单独一台（或用你们已有的 PostgreSQL 集群）；Agent 和知识库平台也可以各放一台。两个程序填同一个数据库服务的地址，就是同一个 PostgreSQL 里两个库，互不影响。
- 单机试用也一样：先在这台机器上装一个 PostgreSQL（下面“准备数据库”有可以直接复制的命令），再装程序。
- 数据库的备份、高可用由数据库那边负责，SimpleOps 不替你们管。

SimpleOps 不安装任何中间件（Grafana、Prometheus……），它们属于被管理的项目，按地址和只读账号接入。

## 准备数据库

要求：PostgreSQL 15 以上，字符集 UTF8。知识库平台还要 pgvector 扩展（0.6.0 以上，建议 0.8.2 以上）；Agent 不需要 pgvector。

### 已经有 PostgreSQL

请数据库管理员给每个程序建一个专属账号。最省事的做法是连库一起建好，程序就不需要建库权限：

```sql
-- Agent
CREATE ROLE simpleops LOGIN PASSWORD '换成你们自己的密码';
CREATE DATABASE simpleops OWNER simpleops ENCODING 'UTF8' TEMPLATE template0;

-- 知识库平台（不装知识库平台就不用建）
CREATE ROLE simpleops_kb LOGIN PASSWORD '换成另一个密码';
CREATE DATABASE simpleops_knowledge OWNER simpleops_kb ENCODING 'UTF8' TEMPLATE template0;
\c simpleops_knowledge
CREATE EXTENSION IF NOT EXISTS vector;   -- pgvector 要超级用户启用一次
```

也可以只建账号、给它建库权限（`CREATE ROLE simpleops LOGIN CREATEDB PASSWORD '…';`），库由程序在“测试连接”时自己建。知识库平台用这种方式时，库建好后还是要超级用户在库里执行一次 `CREATE EXTENSION vector;`，测试结果里会提示。

数据库在别的机器上时，记得在数据库那边放行程序所在机器：`postgresql.conf` 的 `listen_addresses`、`pg_hba.conf` 加一行 `host  <库名>  <账号>  <程序机器的 IP>/32  scram-sha-256`，改完 `reload`。

### 单机试用：自己装一个

任选一种。装好后照上面建账号（在本机用 `sudo -u postgres psql` 进去执行），程序里填主机 `127.0.0.1`、端口 `5432`。

- RHEL、Rocky、AlmaLinux 8～10（系统自带的软件源）。命令最少，云服务器通常走云厂商的镜像，国内也快：

  ```bash
  sudo dnf module install -y postgresql:16/server   # 10 没有模块，改成 sudo dnf install -y postgresql-server
  sudo dnf install -y pgvector                      # 只有装知识库平台才要；8 的软件源里没有，要装的话整段改用下面的 PostgreSQL 官方仓库
  sudo postgresql-setup --initdb
  sudo sed -i -E 's/^(host\s+all\s+all\s+\S+\s+)\S+$/\1scram-sha-256/' /var/lib/pgsql/data/pg_hba.conf   # 默认是 ident，用密码连不上
  sudo systemctl enable --now postgresql
  ```

- RHEL、Rocky、AlmaLinux 9（PostgreSQL 官方仓库；8 把下面地址里的 `EL-9` 换成 `EL-8`）：

  ```bash
  sudo dnf install -y https://download.postgresql.org/pub/repos/yum/reporpms/EL-9-x86_64/pgdg-redhat-repo-latest.noarch.rpm
  sudo dnf -qy module disable postgresql
  sudo dnf install -y postgresql17-server pgvector_17
  sudo /usr/pgsql-17/bin/postgresql-17-setup initdb
  sudo systemctl enable --now postgresql-17
  ```

- Debian、Ubuntu（PostgreSQL 官方仓库）：

  ```bash
  sudo apt install -y postgresql-common
  sudo /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh -y
  sudo apt install -y postgresql-17 postgresql-17-pgvector
  ```

- 有 Docker 或 Podman：

  ```bash
  sudo docker run -d --name postgres --restart unless-stopped \
    -e POSTGRES_PASSWORD='换成超级用户的密码' -p 127.0.0.1:5432:5432 \
    -v /var/lib/postgres-data:/var/lib/postgresql pgvector/pgvector:0.8.7-pg18
  sudo docker exec -it postgres psql -U postgres     # 进去建账号
  ```

不装知识库平台时，前三种去掉 `pgvector` 那个包也行。测试连接时如果报 `ident` 或 `peer` 认证失败，把 `pg_hba.conf` 里 `127.0.0.1/32` 那一行的认证方式改成 `scram-sha-256`，再 `sudo systemctl reload postgresql-17`（系统自带的软件源和 Debian、Ubuntu 是 `postgresql`）。

## 安装

安装包在 GitHub 仓库的 Releases 页面，按系统选一种。下面以 x86_64（amd64）为例，ARM 机器把文件名里的 `amd64` 换成 `arm64`。

| 系统 | 安装包 | 怎么装 |
| --- | --- | --- |
| RHEL、Rocky、AlmaLinux、openEuler 等 | `simpleops-agent-linux-amd64.rpm` | `sudo dnf install ./simpleops-agent-linux-amd64.rpm`，再运行 `sudo simpleops-agent-setup` |
| Debian、Ubuntu | `simpleops-agent-linux-amd64.deb` | `sudo apt install ./simpleops-agent-linux-amd64.deb`，再运行 `sudo simpleops-agent-setup` |
| 其他带 systemd 的 Linux | `simpleops-agent-linux-amd64.tar.gz` | 解压后在解压出的目录里运行 `sudo bash deploy/install.sh` |
| 容器 | 仓库里的 `deploy/docker/docker-compose.yml` 和 `init-env.sh`（Releases 里也有） | 两个文件放同一个目录，先 `sh init-env.sh`（随机生成数据库密码写进 `.env`），再 `docker compose up -d`（它把 Agent 和一个 PostgreSQL 容器一起起好）。默认拉 `latest`，它只跟正式版：装预发布版要先在 `.env` 里写一行 `SIMPLEOPS_VERSION=<版本标签>`。其他可以改的几项写在文件开头 |

rpm 和 deb 只负责放文件，所以装完要再运行一次 `simpleops-agent-setup` 完成设置；tar 包的 `install.sh` 做的是同一件事。设置过程不提任何问题：

1. 建运行服务的系统账号 `simpleops-agent`（已有就跳过）。
2. 写好配置、生成安装令牌（只给服务器上的脚本用）。
3. 装好 systemd 服务并启动。服务名是 `simpleops-agent`，默认端口 18800。没接数据库、没有大模型的 API Key 都照常启动。最后打印网页地址。

然后用浏览器打开这个地址：

1. **连接数据库**：用默认管理员登录（用户名 `SimpleOps`，密码 `SimpleOps`），填数据库的主机、端口、账号、密码（库名不填就用 `simpleops`），点“测试连接”。测试会说清楚连不连得上、版本够不够、库在不在（不在就用这个账号建）、库里有什么；有必须处理的问题时保存按钮是灰的。通过后点“保存并启动”，程序原地重启、建表，几秒后回到登录页。
2. **首次使用引导**：再用 `SimpleOps` / `SimpleOps` 登录，自动打开上手引导（接模型、登记这台机器、问第一个问题，见[快速上手](quickstart.md)）。
3. **正式使用前先改默认管理员的密码**：登录后点左下角头像 › 修改密码。注意：还没接数据库时，知道默认密码的人都能打开“连接数据库”这一页，所以装好后尽快接好数据库、改密码。

数据库地址用数据目录里的 `secret.key` 加密后存在 `/var/lib/simpleops-agent/database.json`。以后要换地址，在“设定 › 数据库”里换（见下面“更换数据库地址”）。

**自动化部署**（Ansible 等）想跳过网页上接数据库那一步：把连接串交给安装命令，它会写进 `/etc/simpleops-agent/credentials/db_url`（只有 root 能改），服务启动时直接用它：

```bash
sudo SIMPLEOPS_DB_URL='postgres://simpleops:密码@db01.example.com:5432/simpleops?sslmode=require' simpleops-agent-setup
```

新装的资源登记只有一个空的“默认项目 / 默认环境”（时区取这台机器的时区），Agent 所在的这台机器在引导第 2 步登记。开着 firewalld 或 ufw 时，安装脚本会打印放行端口的命令，但不会自己改防火墙。

| 内容 | 位置 |
| --- | --- |
| 程序 | `/usr/bin/simpleops-server`、`/usr/bin/simpleops-agent-setup`，预检命令 `/usr/bin/simpleops-check`（指向 `simpleops-server` 的链接） |
| 脚本、配置模板、这份手册的副本 | `/usr/share/simpleops-agent/` |
| 服务配置、安装令牌、脚本交来的凭据 | `/etc/simpleops-agent/`（`config.yaml`、`simpleops.env`、`credentials/`） |
| 数据（资源登记、网页交来的凭据、加密密钥、数据库地址） | `/var/lib/simpleops-agent/` |

服务用专门的系统账号 `simpleops-agent` 运行，不用 root。

### 用命令一次装完

已经按上面在本机装好 PostgreSQL（Docker、Podman 装的不适用，脚本要用本机的 `postgres` 账号）、把安装包下载到了 `/root`，想不打开网页就接好数据库，可以用下面的脚本（RHEL 系；Debian、Ubuntu 把 `dnf` 换成 `apt`、`.rpm` 换成 `.deb`）。已经在网页上接过数据库的不要用：脚本会给数据库账号换新密码，网页上存的旧密码就连不上了。数据库密码随机生成，只写进 Agent 的配置，中途出错改好后可以重跑：

```bash
sudo tee /root/simpleops-agent-install.sh >/dev/null <<'EOF'
set -e; cd /
sql() { runuser -u postgres -- psql -v ON_ERROR_STOP=1 -qAt "$@"; }
PW=$(tr -dc A-Za-z0-9 </dev/urandom | head -c 24)
[ -n "$(sql -c "SELECT 1 FROM pg_roles WHERE rolname='simpleops'")" ] || sql -c "CREATE ROLE simpleops LOGIN"
[ -n "$(sql -c "SELECT 1 FROM pg_database WHERE datname='simpleops'")" ] || sql -c "CREATE DATABASE simpleops OWNER simpleops ENCODING 'UTF8' TEMPLATE template0"
sql -c "ALTER ROLE simpleops PASSWORD '$PW'"
dnf install -y /root/simpleops-agent-linux-amd64.rpm
SIMPLEOPS_DB_URL="postgres://simpleops:${PW}@127.0.0.1:5432/simpleops?sslmode=disable" PUBLIC_URL=http://127.0.0.1:18800 simpleops-agent-setup
EOF
sudo bash /root/simpleops-agent-install.sh
```

请像这样写成脚本文件再运行，不要把命令一行一行贴进终端：换了窗口，变量里的密码就没有了，数据库里的密码和配置里的会对不上。`PUBLIC_URL` 是浏览器打开它的地址，按实际情况改。

### 装在有公网地址的云服务器上

安装命令打印的是云服务器的内网地址，在你的电脑上打不开。**不要直接对公网开放端口**：默认密码是公开的，HTTP 又是明文，拿到管理员账号的人能改设定、读资料，还能通过登记 MCP 在这台服务器上运行程序。两种做法选一种：

**SSH 隧道**（一个人用，最省事）：让 Agent 只听本机。在 `/etc/simpleops-agent/config.yaml` 的 `server` 下面只改这一行，别的行留着不动（删掉 `access_token_ref` 的话，网页就不用登录了）：

```yaml
server:
  listen: "127.0.0.1:18800"
```

`sudo systemctl restart simpleops-agent` 之后，在你的电脑上开一条隧道，窗口不要关，再打开 `http://127.0.0.1:18800`：

```bash
ssh -L 18800:127.0.0.1:18800 <用户>@<服务器公网地址>
```

**直接用公网地址打开**（几个人用，或者要用手机看）：先通过隧道登录，改掉默认密码；再按下面的[配 HTTPS](#配-https)配好证书；最后在云厂商的防火墙或安全组里放行 HTTPS 的端口，来源只填你们自己的公网地址，不要留空或填 `0.0.0.0/0`。你的公网地址变了以后会打不开，回控制台更新来源就行。

### 装知识库平台（可选）

不装它 Agent 也能完整使用；也可以接你们已有的知识库（在“资源管理”里登记成 MCP、勾“这是知识库”）。知识库平台是另一个程序，自己的网页、账号和数据库（库 `simpleops_knowledge`，要 pgvector），可以和 Agent 装在同一台机器，也可以分开。

- **安装包**在它自己的仓库 [zed123-hub/simpleops-knowledge](https://github.com/zed123-hub/simpleops-knowledge/releases) 的 Releases 里（`simpleops-knowledge-linux-amd64.rpm`、`.deb`、`.tar.gz`），请装 Agent 那个版本配套的版本：从 v1.0.0-rc.5 起两边的版本号分开走，[更新说明](../../../CHANGELOG.md)里每个 Agent 版本都写明配哪个知识库版本（例如 Agent v1.0.0-rc.20 配知识库平台 v1.0.0-rc.7）。v1.0.0-rc.3 及以前在本仓库的 Releases 里，从 v1.0.0-rc.4 起搬了过去，包名、服务名都没变。
- **怎么装**：和 Agent 一样，装完运行 `sudo simpleops-knowledge-setup`，打开网页（默认端口 18900）先“连接数据库”，再用 `SimpleOps` / `SimpleOps` 登录。详细步骤见知识库平台手册的[安装、升级与备份](https://github.com/zed123-hub/simpleops-knowledge/blob/main/docs/manual/zh/install-upgrade.md)。
- **接到 Agent**：在知识库平台“设定 › 接口令牌”发一个“运维”角色的令牌，再到 Agent“设定 › 知识库”填平台的地址和这个令牌，测试通过后选对应平台上的哪个项目（见[知识库](knowledge.md)）。第一次安装时就接了数据库、Agent 也装在同一台机器上时，`simpleops-knowledge-setup` 会自动接好；升级时不动 Agent 的设置。
- 知识库平台没有容器镜像；Agent 用容器方式跑时，知识库平台照样用安装包装在宿主机或别的机器上。

## 网络受限时安装

国内网络、或者装在不能上外网的内网时，安装过程里要联网的只有下载安装包（GitHub）。程序本身启动、升级都不联网，数据库也是你们自己准备的。

**安装包下载慢**：内地服务器直连 GitHub 能通，但往往很慢，实测一个 27 MB 的安装包下载了 11 分钟。用能接着下的方式下载，断了重新运行同一条命令；已经下完时再运行会报 416，不是出错：

```bash
V=v1.0.0-rc.20     # 换成要装的版本
curl -fL -C - -O https://github.com/zed123-hub/simpleops-agent/releases/download/$V/simpleops-agent-linux-amd64.rpm
curl -fLO https://github.com/zed123-hub/simpleops-agent/releases/download/$V/checksums.txt
sha256sum -c checksums.txt --ignore-missing      # 要看到 OK
sudo dnf install -y ./simpleops-agent-linux-amd64.rpm
```

**或者在自己的电脑上下载再传过去**（服务器不能上外网时也用这个办法）：从 Releases 页面下载安装包和 `checksums.txt`，用 `scp` 传到服务器，核对、安装的命令同上：

```bash
scp simpleops-agent-linux-amd64.rpm checksums.txt <用户>@<服务器地址>:
```

**容器方式拉不到镜像**：Releases 里有 `simpleops-agent-image-linux-amd64.tar.gz`（Agent 的镜像）和 `simpleops-postgres-image-linux-amd64.tar.gz`（`docker-compose.yml` 用的 `pgvector/pgvector:0.8.7-pg18` 镜像的原样导出），拷到服务器上 `sudo docker load -i …`（Podman 是 `podman load -i`）导入后再 `docker compose up -d`。校验值在同一个 Release 的 `offline-images.sha256` 里。也可以在 `/etc/docker/daemon.json` 的 `registry-mirrors` 里配镜像加速。

**装好以后**：

- 使用手册默认从 GitHub 读，连不上时读安装包里的副本。机器上不了外网时，在 `config.yaml` 里写 `product_docs: {offline: true}`，省得每次先等联网超时（见下面“官方文档的来源”）。
- 大模型：DeepSeek、通义千问、Kimi、智谱等国内服务直接能用；完全不出内网就接本地模型（见[模型与用量](models.md)）。
- 添加模型时，还没填 API Key 或厂商没有模型列表接口，会去读公开模型目录 models.dev；上不了外网时取不到，只列内置的几个常用版本，不影响别的。不想让它去连，在 `config.yaml` 的 `model` 段写 `catalog_url: off`。
- “联网查官方资料”要访问各个软件的官方网站，默认是关着的；上不了外网时保持关闭（见[设定、账号与外观](settings.md#联网资料)）。

## 配 HTTPS

**别的电脑要访问 SimpleOps 时必须走 HTTPS**，否则登录密码和会话令牌在网络上是明文，同一网络里的人都能看到。对外监听又是明文 HTTP 时，启动日志会提醒。两种做法选一种。

### 直接给 SimpleOps 配证书

最简单：把证书和私钥放到服务器上，在 `/etc/simpleops-agent/config.yaml` 里填上，SimpleOps 自己提供 HTTPS（内网自签的证书也可以，浏览器要信任它）：

```yaml
server:
  listen: "0.0.0.0:18800"
  tls:
    cert_file: "/etc/simpleops-agent/tls/server.crt"   # PEM，含中间证书
    key_file: "/etc/simpleops-agent/tls/server.key"    # PEM
incidents:
  public_url: "https://ops.example.com:18800"   # 通知里“打开故障页面”的链接，换成 HTTPS 的地址（通知默认不带链接，见“设定 › 通知”）
```

私钥只让服务账号能读：`sudo chown root:simpleops-agent server.key && sudo chmod 640 server.key`。两项要一起填，只填一项服务会拒绝启动。改完 `sudo systemctl restart simpleops-agent`，用 `https://<服务器地址>:18800` 打开；告警推送地址也换成 `https://`。

容器方式：把证书和私钥写进数据卷（这样写进去的文件归容器里的服务账号，只有它能读），在数据卷里的 `config.yaml` 填 `/var/lib/simpleops-agent/tls/…`，再 `docker compose restart agent`：

```bash
docker compose exec agent mkdir -p /var/lib/simpleops-agent/tls
for f in server.crt server.key; do
  docker compose exec -T agent sh -c "umask 077; cat > /var/lib/simpleops-agent/tls/$f" < "$f"
done
```

### 放在反向代理后面

已经有 Nginx、Caddy 或负载均衡，或者要用 443 端口和自动续期的证书，就放在它们后面，按下面四步做。

**1. 让 SimpleOps 只听本机**，免得有人绕过代理直接用 HTTP 访问。在 `/etc/simpleops-agent/config.yaml` 里只改或加上这几行，别的行留着不动（删掉 `access_token_ref` 的话，网页就不用登录了）：

```yaml
server:
  listen: "127.0.0.1:18800"
  trusted_proxies: ["127.0.0.1"]     # 认代理转发来的真实地址，登录次数限制和操作日志才对（见“安全与数据去向”）
incidents:
  public_url: "https://ops.example.com"   # 通知里“打开故障页面”的链接，换成 HTTPS 的地址（通知默认不带链接，见“设定 › 通知”）
```

改完 `sudo systemctl restart simpleops-agent`。防火墙上原来为 18800 开的口子可以关掉。

**2. 配 Nginx**（证书路径换成你们自己的）：

```nginx
server {
    listen 443 ssl;
    server_name ops.example.com;
    ssl_certificate     /etc/nginx/certs/ops.example.com.crt;
    ssl_certificate_key /etc/nginx/certs/ops.example.com.key;

    client_max_body_size 60m;         # 聊天附件单个最大 50MB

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
- 容器：`docker compose pull && docker compose up -d`；`.env` 里用 `SIMPLEOPS_VERSION` 固定了版本的，先改成新版本。如果顺便换了新版本的 `docker-compose.yml`（rc.8 起不再带固定的数据库密码），先在同一个目录运行一次 `sh init-env.sh`：它看到已有的数据库会写回旧密码，服务照常连上，并告诉你怎么换成自己的密码。

升级会保留 `config.yaml`、资源登记、凭据、数据库地址和库里的数据，数据库表结构的变化在服务启动时自动执行。接了知识库平台的，按更新说明里写的配套版本决定要不要升级平台（下载地址见上面“装知识库平台”，装法和 Agent 一样）。

升级前建议先备份数据库（见下一节）。有的版本改了数据库表结构，旧程序会拒绝在新表结构上启动，这时回退要同时恢复旧程序和升级前的备份。

## 备份和恢复

数据库是你们的，备份按你们数据库的方案做；SimpleOps 不在本机另做备份。没有现成方案时，最简单的是每天 `pg_dump` 一次：

```bash
pg_dump -Fc -d 'postgres://simpleops:密码@db01.example.com:5432/simpleops' -f simpleops-$(date +%Y%m%d).dump
```

知识库平台的库 `simpleops_knowledge` 和它数据目录里要备份的文件，见知识库平台手册的[安装、升级与备份](https://github.com/zed123-hub/simpleops-knowledge/blob/main/docs/manual/zh/install-upgrade.md)。

恢复：先停服务（`systemctl stop simpleops-agent`），用 `pg_restore --clean --if-exists --no-owner -d '<连接串>' <备份文件>` 恢复，再启动。

除了数据库，还要备份这台机器上的两个目录：数据目录 `/var/lib/simpleops-agent/`（资源登记 `inventory.json`、网页交来的凭据 `credentials/`、加密密钥 `secret.key`、数据库地址 `database.json`）和 `/etc/simpleops-agent/`（服务配置、脚本交来的凭据）。它们都不在数据库里；其中 `secret.key` 最要紧：模型 API Key、通知渠道密钥、数据库地址都是用它加密的，丢了只能在网页上重新填。容器方式这些都在 `agent-data` 数据卷里。

## 更换数据库地址

数据库换了机器、换成集群给的 VIP 时，不用重装，在 Agent 网页上换地址就行。账号、对话、故障、模型设置等都在同一个库里，**整库一起换**。（知识库平台用自己的库，不受影响；它在自己的网页上用同样的方法换，见知识库平台手册的[安装、升级与备份](https://github.com/zed123-hub/simpleops-knowledge/blob/main/docs/manual/zh/install-upgrade.md)。）

**谁能换**：只有根账号 `SimpleOps`，而且要先改掉初始密码。管理员能看到现在用的是哪个库，但看不到更换按钮。

**在哪换**：“设定 › 数据库”，点“更换数据库地址”：

1. **填新地址**：主机（IP、域名或集群的 VIP）、端口、库名、账号、密码，也可以切到“连接串”整条粘贴。库名不填就用 `simpleops`，库不存在时用这个账号建。点“测试”：按启动时的标准体检一遍（能不能连上、版本、字符集），并报告这个库里有什么——空库、SimpleOps 的数据（账号、对话、模型、故障各多少）、还是别的系统的表（和 SimpleOps 的表重名会列出来，不能换）。**测试不会改新库里的数据。**
2. **确认**：页面列出换过去会怎样（例如空库会建一个新的根账号、所有人要重新登录），再输一次根账号密码，并手动输入新库的库名（不能粘贴），防止手滑。
3. **重启**：服务先等正在回答的问题和正在跑的后台任务做完（最多 1 分钟，这期间新提问会提示稍后再试），然后自己重启，启动时先试新地址：
   - 成功：用新库里的账号重新登录。
   - 连不上、建表失败、启动超时：**自动换回原来的地址**，页面上显示没换成的原因，原来的登录还有效。

换过之后，“地址”卡片上显示这个地址是谁、什么时候换的，并有“换回上一个”按钮。每次更换（成功、失败）都记在操作日志里（换到哪个库就记在哪个库），不记密码。

几件要知道的事：

- **网页不复制数据**。要把现在的数据带过去，先按下面“把数据带到新库”导出、导入，再来换地址。
- 新地址用数据目录里的 `secret.key` 加密后存在 `/var/lib/simpleops-agent/database.json`。安装时用 `SIMPLEOPS_DB_URL` 写过地址的，那个地址不改，随时能回去。
- 换到另一套 SimpleOps 用过的库时，那个库里的模型 API Key、通知渠道密钥是用那一套的 `secret.key` 加密的，这边解不开，要重新填；测试时会提示有几个解不开。
- 换到空库会新建根账号 `SimpleOps`（初始密码）。要在网页上“换回上一个”，得先把新库里根账号的初始密码改掉；或者在服务器上用下面的命令换回。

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

1. **导出现在的库**：`pg_dump -Fc -d '<现在的连接串>' -f simpleops.dump`。
2. **准备新库**：由数据库管理员建好库（UTF8）和账号（见上面“准备数据库”）。

3. **导入**（`pg_restore` 用 16 及以上版本的客户端）：

   ```bash
   pg_restore --no-owner --no-privileges --no-comments --exit-on-error -d '<新库连接串>' <导出的文件>
   ```

   `--no-owner --no-privileges` 让表归新库的账号所有；`--no-comments` 跳过扩展上的注释（从旧版本带过来的库里可能有 vector 扩展，普通账号改不了它的注释，不跳过会报 `must be owner of extension vector`，不影响数据）。
4. 在网页上更换数据库地址：测试结果应显示“SimpleOps 的数据”，账号、对话的数量和原来对得上；同一台服务器上的数据目录没变，API Key 都能解开。

## 部署后自检

```bash
sudo runuser -u simpleops-agent -- bash -c 'set -a; source /etc/simpleops-agent/simpleops.env; \
  exec /usr/bin/simpleops-check -config /etc/simpleops-agent/config.yaml -probe'
```

`simpleops-check` 检查配置、凭据和每个登记资源的连通性；`simpleops-check db -config …` 只体检数据库（还没接数据库时只提示，不算失败）。

容器方式：`docker compose exec agent simpleops-check -config /var/lib/simpleops-agent/config.yaml -probe`。

## 官方文档的来源

Agent 回答“SimpleOps 怎么用”时，按程序版本去 GitHub 上的项目仓库取这份手册，只请求手册页面，不带任何环境信息；连不上时读安装包带的副本（`/usr/share/simpleops-agent/docs/manual`）。装在内网的机器可以在 `config.yaml` 里写 `offline: true` 只读副本，省得每次先等联网超时；也可以把地址换成镜像：

```yaml
product_docs:
  base_url: "https://raw.githubusercontent.com/zed123-hub/simpleops-agent"   # 默认值，可以换成镜像或公司自己的 Git 服务器
  offline: false
```

## 卸载

- rpm / deb：`sudo dnf remove simpleops-agent` 或 `sudo apt remove simpleops-agent`。会停掉服务、删掉程序；配置、凭据和数据目录留着，卸载结束时会列出它们在哪、怎么手动删。
- tar 包：`sudo bash /usr/share/simpleops-agent/deploy/uninstall.sh`。加 `--purge` 会连配置、凭据和本机的数据目录一起删。
- 知识库平台一样：`simpleops-knowledge` 包，或 `/usr/share/simpleops-knowledge/deploy/uninstall.sh [--purge]`（见它自己的手册）。

卸载不会连到数据库删东西：库 `simpleops`、`simpleops_knowledge` 留着，不要了由数据库管理员删（`DROP DATABASE …;`）。卸载也不会删除项目管理者为 SimpleOps 建的账号，那些账号请在你们那边删除或禁用。

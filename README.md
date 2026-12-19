<div align="center">

# SimpleOps Agent

**越用越懂你项目的开源运维智能体**

[![License](https://img.shields.io/badge/license-Apache%202.0-blue.svg)](LICENSE)
[![CI](https://github.com/zed123-hub/simpleops-agent/actions/workflows/ci.yml/badge.svg)](https://github.com/zed123-hub/simpleops-agent/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/zed123-hub/simpleops-agent?include_prereleases)](https://github.com/zed123-hub/simpleops-agent/releases)

</div>

## 为什么需要它

告警来了，能很快定位问题的，往往只有熟悉这个项目的那一两位老工程师。
换成新人，或者把问题丢给通用 AI，都要从头查起：该看哪台机器、哪个面板、哪份文档，又慢又费钱。
查出来的结论还不一定可靠，没人说得清它依据的是什么。

## SimpleOps 怎么做

**1. 收到告警自动调查，结论附证据和来源。**
它自己去查指标、看服务器、翻项目文档，把结论发到邮件或团队群里。结论里每个事实都标着出处，点开就能核对。

**2. 项目的经验留下来，下次接着用。**
故障解决后，调查结论和人确认的原因整理成复盘，经人审核后进入这个项目的知识库；常见问题的排查步骤可以写成技能。
下次遇到同类问题，它从这些经验出发，不用从头查。

**3. 默认只读，自己部署。**
只用你交给它的只读账号，什么也改不了；删除、重启、提权这类命令在代码里永远拒绝，不靠模型自觉。它装在你自己的服务器上，资料和记录都存在你自己的数据库里；要让数据完全不出内网，可以接本地模型。

## 它做了什么

1. 监控系统推来一条“磁盘使用率超过 90%”的告警，故障页出现一条新故障。
2. Agent 自动开始调查：查这台机器的磁盘指标，登录上去看哪个目录占得多，翻知识库里的《磁盘满处理》。
3. 几分钟后你收到结论：原因是什么、依据哪几条数据、建议怎么处理。每条依据都带编号和来源，能点开看到当时执行的命令和结果。

平时也可以直接问。下面是在演示环境里问“最近一小时这台服务器的 CPU、内存和磁盘怎么样？”得到的真实回答（模型 DeepSeek）：它查了 14 步，结论里的每个数字都带着编号。

![一个带编号依据的回答](docs/images/chat-answer.png)

回答下面的“来源”列出每条依据：知识库里的哪一段、哪条 Prometheus 查询、哪条只读命令。知识库的段落能打开原文，指标能在 Grafana 里按当时的时间段打开。

![回答的来源列表](docs/images/chat-sources.png)

## 快速开始

### 需要什么

- 一台 Linux 服务器（x86_64），内存 2GB 以上。
- 一个 PostgreSQL（15 以上，字符集 UTF8），和一个给 SimpleOps 的专属账号。SimpleOps 和一般的应用程序一样，**程序和数据库是分开的**：安装时不装数据库，装好后在网页上填数据库地址。可以用你们已有的 PostgreSQL，单机试用就先在这台机器上装一个，命令见[准备数据库](docs/manual/zh/install-upgrade.md#准备数据库)。
- 一个大模型的 API Key（DeepSeek、通义千问、Kimi、智谱、OpenAI，或任何兼容 OpenAI 接口的服务），或者一个本地模型（Ollama、vLLM 等）。还没有也能先装，用内置的演示模型看界面。

### 安装

> **现在只有预发布版本 v1.0.0-rc.9。** 正式版 v1.0.0 发布之前，下面命令里的 `latest/download` 要换成 `download/v1.0.0-rc.9`，例如 `https://github.com/zed123-hub/simpleops-agent/releases/download/v1.0.0-rc.9/simpleops-agent-linux-amd64.rpm`；Docker 方式还要在 docker-compose.yml 同一个目录的 `.env` 文件里写一行 `SIMPLEOPS_VERSION=v1.0.0-rc.9`。

RHEL、Rocky、AlmaLinux、openEuler 等：

```bash
sudo dnf install -y https://github.com/zed123-hub/simpleops-agent/releases/latest/download/simpleops-agent-linux-amd64.rpm
sudo simpleops-agent-setup
```

Debian、Ubuntu：

```bash
curl -LO https://github.com/zed123-hub/simpleops-agent/releases/latest/download/simpleops-agent-linux-amd64.deb
sudo apt install -y ./simpleops-agent-linux-amd64.deb
sudo simpleops-agent-setup
```

Docker：

```bash
curl -LO https://github.com/zed123-hub/simpleops-agent/releases/latest/download/docker-compose.yml
curl -LO https://github.com/zed123-hub/simpleops-agent/releases/latest/download/init-env.sh
sh init-env.sh
docker compose up -d
```

`simpleops-agent-setup` 不提问，启动服务后打印出网址。ARM 服务器把文件名里的 `amd64` 换成 `arm64`。Docker 方式会把 Agent 和一个 PostgreSQL 容器一起起好；`init-env.sh` 在第一次启动前随机生成数据库密码，写进同一目录的 `.env`（不运行它 `docker compose` 会报错提示）。
其他发行版用 `simpleops-agent-linux-amd64.tar.gz`，解压后运行 `sudo bash deploy/install.sh`。

### 第一次打开

用浏览器打开打印出来的网址（默认是 `http://<服务器地址>:18800`），用默认管理员登录：用户名 `SimpleOps`，密码 `SimpleOps`。
第一页是“连接数据库”：填 PostgreSQL 的地址、账号、密码，测试连接，保存（库 `simpleops` 由程序自己建），程序重启后再登录一次。
然后跟着上手引导走三步：接上模型，登记 Agent 所在的这台机器，问第一个问题。Docker 方式的数据库已经接好，登录后直接进引导。

> 默认密码是公开的。还在用它时，管理员登录后页面顶部会一直显示红条。试用可以不改，放到真实环境之前请先在左下角头像菜单里改掉。其他注意事项见 [SECURITY.md](SECURITY.md)。

### 知识库平台（可选）

项目文档、运维手册和复盘放在知识库平台 [SimpleOps Knowledge](https://github.com/zed123-hub/simpleops-knowledge) 里，Agent 回答和调查时会去查。它是另一个程序，在自己的仓库里发布，有自己的网页和账号，要一个装了 pgvector 的 PostgreSQL 库。版本号和 Agent 分开走，Agent 每个版本的[更新说明](CHANGELOG.md)里写明配哪个知识库版本（现在是 Agent v1.0.0-rc.9 配知识库 v1.0.0-rc.5）。
不装它 Agent 也能完整使用；已有知识库（RAGFlow、Dify 等）的，也可以经 MCP 接进来。装法和怎么接到 Agent 见[装知识库平台](docs/manual/zh/install-upgrade.md#装知识库平台可选)。

[快速上手](docs/manual/zh/quickstart.md) · [使用手册](docs/manual/zh/index.md) · [怎么给它只读账号](docs/给项目管理者.md) · [安全与数据去向](docs/manual/zh/security.md)

## 目前的状态

v1.0 是第一个公开版本，在 Linux x86_64 上验证过。下面几项开发时只用模拟服务测过，还没有在真实环境里充分验证，遇到问题请提 Issue：

- 本地开源模型（Ollama、vLLM、Xinference、LM Studio、llama.cpp）
- Loki 日志查询

开发助手（协助起草概要设计、详细设计、参数表）是 Beta，以后的版本里界面和用法可能会改；不用的话可以[在配置里关掉](docs/manual/zh/devworks.md#关掉开发助手)。

用按 token 收钱的外部模型时，自动调查和任务每次有 token 上限（自动调查默认 30 万，网页上可改），到了就根据已经查到的结果给出阶段性答复；本地模型不限 token，跑得久时提醒一次。

别的电脑要访问时请用 HTTPS：在 `config.yaml` 的 `server.tls` 里填证书和私钥，或者放在 Nginx、Caddy 等反向代理后面，见[配 HTTPS](docs/manual/zh/install-upgrade.md#配-https)。

## 文档

- [使用手册](docs/manual/zh/index.md)：安装、接入资源、知识库、故障、任务、模型、账号
- [架构总览](docs/架构总览.md)：一次提问和一条告警是怎么走完的，每个模块做什么
- [扩展指南](docs/扩展指南.md)：加一种告警来源、日志来源、通知渠道、模型厂商；哪些东西在 v1.x 里保持不变
- [更新说明](CHANGELOG.md)

## 参与

问题和建议请提 [Issue](https://github.com/zed123-hub/simpleops-agent/issues)，想改代码先看 [CONTRIBUTING.md](CONTRIBUTING.md)。安全问题请按 [SECURITY.md](SECURITY.md) 走私密报告。

## 许可证

[Apache License 2.0](LICENSE)

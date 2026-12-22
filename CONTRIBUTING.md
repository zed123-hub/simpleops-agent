# 参与贡献

> **In English:** issues and pull requests in English are welcome. This guide is in Chinese; the essentials are: open an issue before larger changes, run `make test`, `make lint` and `npm run build` (in `frontend/`) before you submit, never include real addresses, accounts or keys, and report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

谢谢你愿意花时间。这个项目的理念是 **Simple**：拿到就能用，代码和结构让人一看就懂。提交改动时请也按这个标准来。

## 先聊再写

- 发现问题：先搜一下 Issue 里有没有，再按模板提。安全问题不要发 Issue，走 [SECURITY.md](SECURITY.md)。
- 想加功能或改设计：先开一个 Issue 说清楚要解决什么问题，免得写完了方向不对。
- 小修小补（错别字、文档、明显的 bug）可以直接发 PR。

## 准备开发环境

需要 Go 1.26 以上、Node.js 20.19 以上，以及一个 PostgreSQL（15 以上，Agent 不需要 pgvector）。知识库平台 SimpleOps Knowledge 在自己的仓库 [zed123-hub/simpleops-knowledge](https://github.com/zed123-hub/simpleops-knowledge) 里开发，要连着它调试时照那边的 CONTRIBUTING.md 另外跑一个。数据库用容器最省事：

```bash
docker run -d --name simpleops-pg-dev -p 127.0.0.1:15432:5432 \
  -e POSTGRES_USER=simpleops -e POSTGRES_DB=simpleops -e POSTGRES_PASSWORD=dev \
  pgvector/pgvector:0.8.7-pg18
export SIMPLEOPS_DATABASE_URL='postgres://simpleops:dev@127.0.0.1:15432/simpleops?sslmode=disable'
```

跑起来：

```bash
cp configs/config.example.yaml configs/config.yaml
cp configs/inventory.example.json configs/inventory.json
make dev        # Agent 后端，默认用演示模型，不需要 API Key
make web-dev    # 另开一个终端：Agent 前端开发服务器
```

不设数据库地址也能启动：程序停在“连接数据库”页，用默认管理员 SimpleOps / SimpleOps 登录后在网页上填。想试这一步就别设上面的环境变量。

## 跑测试

```bash
SIMPLEOPS_TEST_DATABASE_URL="$SIMPLEOPS_DATABASE_URL" make test   # 后端：go vet + go test
make lint                                                  # 后端代码检查：golangci-lint（要先装，见下）
cd frontend && npm ci && npm run build                     # 前端：翻译检查 + 类型检查 + 构建
```

- 代码检查用 [golangci-lint](https://github.com/golangci/golangci-lint/releases)，版本和 CI 一致（`.github/workflows/ci.yml` 里 `golangci-lint-action` 的 `version`）。开了 errcheck（返回的错误要处理）、staticcheck、gosec（安全检查）等，设置和“看过、按设计如此”的例外都在 `backend/.golangci.yml`，每条例外都写了原因。
- CI 跑测试时带 `-race`（数据竞争检测）。改了并发相关的代码（后台回答、调查、任务、通知），本机也请用 `cd backend && go test -race ./...` 跑一遍。

- 后端每个测试建自己的 schema，跑完删掉，不会弄脏开发库。不设 `SIMPLEOPS_TEST_DATABASE_URL` 时，用到数据库的测试会跳过，所以提 PR 前请设上再跑一遍。
- 交给模型的提示词都在 `backend/internal/prompts/`，每段一个文件。改了提示词，提示词快照测试会失败：确认是有意的改动后执行 `make prompts-update` 重新生成快照，和提示词一起提交；评审时看快照的 diff 就知道模型收到的内容变了什么。详见那里的 `README.md`。
- 界面文字有中英两套。加了中文文字就要在 `frontend/src/locales/en.ts` 里补英文，否则 `npm run build` 的翻译检查不过。
- README 有中英两份：`README.md`（英文，默认显示）和 `README.zh-CN.md`。改了一份，另一份也要改；安装命令里的版本号每次发版一起换，发版的流水线会检查。
- `eval/` 是评测题库和评测程序，单独的 Go 模块，不进安装包。改了它：`cd eval && go vet ./... && go test ./...`，再用 `go run ./cmd/simpleops-eval validate -profile env/demo.yaml` 检查题目格式（`env/live.yaml` 也跑一遍）。
- 每个 PR 都会由 GitHub Actions 再跑一遍这些检查（见 `.github/workflows/ci.yml`）。

## 代码约定

- **注释写“为什么”**。读代码的人看得出这行在做什么，看不出为什么这样做。注释用中文，写给第一次读这段代码的人。
- Go 代码用 `gofmt` 格式化，`go vet` 和 `make lint` 不能有告警。确实要例外的，写进 `backend/.golangci.yml` 并注明原因，不在代码里随手加 `//nolint`。包都放在 `backend/internal/` 下，一个包只做一件事。
- 报错信息写给使用者看：发生了什么、怎么改，不要只抛一个内部错误。
- 表结构变更只加新的迁移脚本（`backend/internal/storage/migrations/`），已经发布的脚本不能改。
- 涉及“Agent 能执行什么”的改动（只读命令规则、工具、MCP）必须带测试，并在 PR 里说明为什么仍然是只读的。
- 不要提交真实的地址、主机指纹、账号、密钥。示例地址用文档专用网段 `192.0.2.0/24`，示例域名用 `example.com`。
- 加了或升级了依赖，重新生成第三方许可清单并一起提交：`cd backend && go run ./internal/tools/licenses`（要先在 `frontend` 里 `npm ci`）。新依赖请选 MIT、BSD、Apache-2.0 这类宽松许可证的。

- **知识库是另一个程序。** 写 Agent 的功能时：不接任何知识库也要完整能用；只经 `knowledge` 包（背后是 MCP 和知识库平台的公开接口）用知识库，不连知识库平台的库；只有自家知识库才有的能力（复盘草稿、开发资料发布、来源预览、行号和版本），先判断接没接，没接就隐藏或跳过，不报错。用到的接口字段写在 `contract/` 里，要改时两个仓库一起改。详见[架构总览](docs/架构总览.md)的“写 Agent 功能时怎么对待知识库”。
- **和 SimpleOps Knowledge 共有的代码，两边一起改。** 两个仓库是从一个程序拆出来的，账号、数据库、任务队列、文件解析、界面组件等 120 来个文件两边各有一份，记在 `backend/internal/tools/sharedfiles/shared.txt`。改了其中一个，`go test ./...` 会失败并列出是哪个文件：先看另一个仓库的同名文件要不要做同样的修改，再运行 `cd backend && go run ./internal/tools/sharedfiles -update`，把 `shared.txt` 一起提交。两个仓库都在手边时，加 `-other <另一个仓库的目录>` 能列出两边现在差在哪。
- 程序和数据库是分开的：不要在程序或安装脚本里装数据库、改数据库服务器的配置。程序只用管理员给的账号建自己的库和表。

想加一种告警来源、日志来源、通知渠道或模型厂商，照 [扩展指南](docs/扩展指南.md) 做，每种都有一个最小例子。

## 提交和 PR

- 一个 PR 只做一件事。提交说明写清“改了什么、为什么”，例如 `告警：Grafana 适配器支持多条告警合并推送`。
- PR 描述按模板填：解决的问题、怎么验证的、有没有界面变化（有就贴截图）。
- 用户看得到的变化，请在 `CHANGELOG.md` 的“未发布”一节加一行。
- 你提交的内容按本仓库的 [Apache License 2.0](LICENSE) 授权，不需要另外签协议。

## 版本是怎么发的

- 对外版本号按 `v主.次.修` 走，从 v1.0.0 开始。
- 公开仓库的 `main` 在每次发版时更新，两次发版之间合并的 PR 会带进下一个版本，并写进更新说明、署上你的名字。
- 每个版本都有 rpm、deb、tar 包，挂在 GitHub Releases 上；Docker 镜像推到 `ghcr.io/zed123-hub/simpleops-agent`。

## 哪些东西在 v1.x 里保持不变

写扩展或对接脚本时可以放心依赖的部分，列在 [扩展指南](docs/扩展指南.md) 的“稳定性说明”里。简单说：资源登记文件的格式、通用告警 JSON、通用 Webhook 通知的格式、技能文件的格式、配置文件的键，在 v1.x 里只增不改。HTTP 接口和 Go 包目前不做承诺。

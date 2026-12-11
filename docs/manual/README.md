# SimpleOps 使用手册（写法说明）

这个目录是 SimpleOps 的官方使用手册，给用户在 GitHub 上看，也给 Agent 的 `read_simpleops_docs` 工具按版本查（见 docs/design/17）。板块和名字按页面上的写（docs/design/16）。

## 目录结构

```
docs/manual/
  zh/
    index.md          目录：Agent 先读它
    quickstart.md     每页一个功能
    ...
  en/                 开源后再加
```

`zh/index.md` 一出现，Agent 就会提供这个工具。新加一页时，同一个提交里把它加进目录。

## 目录页的写法

每页一行 Markdown 链接，后面跟一句说明和关键词，例如：

```markdown
- [MCP 接入](resources-mcp.md)：在资源管理里接 GitHub、GitLab、Grafana 等 MCP 服务。关键词：MCP、GitHub、凭据
```

- 链接目标是同目录下的 `<页名>.md`，页名只用小写字母、数字、连字符。
- 不在目录里的页 Agent 取不到。

## 正文的写法

- 第一行是 `# 页标题`，小节用 `##`、`###`（页面太长时 Agent 按小节取）。
- 示例里的地址只用文档专用的：IP 用 192.0.2.x、198.51.100.x、203.0.113.x，域名用 example.com，主机名用 `demo-` 开头。不能出现真实环境的地址。
- 写的是“这一版程序”的样子；功能改了，同一个提交里改手册。

## 提交前检查

`backend/internal/productdocs/manual_test.go` 会检查这里的手册，`go test ./internal/productdocs` 跑一下即可：

- 目录里每一项都有文件，每个文件都在目录里，页名合规；
- 每页有一级标题，单页不超过 512 KB，是 UTF-8 文字；
- 页面之间的链接指向存在的页，链接文字和那一页的标题一致（改了标题要同步改链接）；
- IP 只有 192.0.2.x、198.51.100.x、203.0.113.x、127.0.0.1、0.0.0.0；网址主机只有 example.com（及子域名）、github.com、raw.githubusercontent.com、api.githubcopilot.com、localhost；邮箱只有 @example.com；
- 按安装包的方式（只读副本）能读出目录和每一页。

主机名用 `demo-` 开头这一条检查不了，靠写的人自己注意。

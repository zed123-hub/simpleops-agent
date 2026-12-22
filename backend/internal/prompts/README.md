# 提示词（prompts）

SimpleOps 交给模型的提示词都在这个文件夹里，每段一个文件。想知道模型收到了什么、想改某条规则，从这里找，不用翻 Go 代码。

文件用 `go:embed` 打包进程序，运行时不读磁盘；改了文件要重新编译才生效。

## 改提示词的步骤

1. 在下面的表里找到文件，直接改。
2. 跑测试：`make test`。提示词快照测试会失败，并打印第一处不同。
3. 确认是有意的改动后，执行 `make prompts-update` 重新生成快照（要设 `SIMPLEOPS_TEST_DATABASE_URL`，和 `make test` 一样）。
4. 提示词文件和快照（各包的 `testdata/prompt-golden/*.txt`）一起提交。评审时看快照的 diff，就是模型最终收到的内容变了什么。

## 两种文件

| 扩展名 | 用法 | Go 里怎么取 |
| --- | --- | --- |
| `.md` | 原样使用的文字 | `prompts.Text("agent/description.md")` |
| `.tmpl` | Go 模板（[text/template](https://pkg.go.dev/text/template)），有要按情况填的部分：环境名、主机列表、开关 | `prompts.Render("agent/system.tmpl", data)` |

- 文件名带目录，例如 `agent/system.tmpl`。
- **文件末尾的一个换行不算内容**（编辑器保存时都会加），读的时候去掉；其余空格、空行都原样交给模型。
- 模板里可以引用别的文件：`{{template "agent/work-rules.tmpl" .}}` 引用模板，`{{text "agent/rule-kb-drift.md"}}` 引用 `.md`。
- 模板里额外能用的函数：`text`（取 `.md`）、`join`（`strings.Join`）、`counter`（给列表编号，见下）。
- 模板用到 data 里没有的字段会直接报错（`missingkey=error`），不会悄悄填成空。传 `map` 时要把模板里用到的键都放进去。

### 模板里怎么控制空行

模板最容易出错的是空行。这里的模板大多用同一种写法：**每一节以换行开头，用 `{{-` 吃掉上一行末尾的换行**。

```
{{- if .Hosts}}

## 主机
{{- range .Hosts}}
- {{.}}
{{- end}}
{{- end}}
```

- `{{-` 会吃掉它前面的所有空白（包括空行），`-}}` 会吃掉它后面的所有空白。
- 需要保留一个换行、又不想被后面的 `{{-` 吃掉时，写一个注释当锚：`{{/* 空一行 */}}`。
- 内容需要以换行结尾时，最后一行写 `{{/* 以换行结尾 */}}`（文件本身仍然只以一个换行结尾）。
- 文件开头的注释说明这个模板是干什么的、谁传数据。

### 编号连续的列表

有的规则看情况才写，编号仍要连续，用 `counter`：

```
{{- $n := counter -}}
{{$n.Next}}. 第一条
{{- if .X}}
{{$n.Next}}. 看情况才写的一条
{{- end}}
```

`{{$n.Set 13}}` 表示接着从 14 编（不输出内容）。

## 工具说明（tools/）

每个内置工具一个文件 `tools/<工具名>.md`（说明里有要填的部分时是 `.tmpl`），格式：

```
工具说明（可以多段）

## 参数

- 参数名：参数说明
- 参数名：参数说明
```

- 参数名就是 JSON 里的字段名。嵌套的字段（例如数组里每一项的字段）也按字段名写。
- 工具代码用 `inferTool`（`agent/tools/describe.go`）把说明填进参数 schema：**代码里有、文件里没写的参数，或者文件里写了、代码里没有的参数，启动时就报错**，所以改参数名要两边一起改。
- 没有参数的工具不写“## 参数”一节。
- `tools/mcp-tool.tmpl` 不是内置工具，是 MCP 工具说明前面加的“哪个 MCP 服务提供的”。

## 文件一览

### agent/ — 对话和调查的系统提示词

| 文件 | 内容 | 谁用 |
| --- | --- | --- |
| `system.tmpl` | 系统提示词的骨架：身份、当前环境、主机、中间件、MCP、停用的工具，再依次接下面各节 | `agent/prompt.go` `buildInstruction` |
| `middleware-access.tmpl` | 中间件怎么查（Prometheus、日志、其他） | `system.tmpl` |
| `tool-catalog.tmpl` | “按需加载的工具”一节：MCP 工具多时只列名字和一句话说明 | `system.tmpl` |
| `other-environments.tmpl` | 同一项目里的其他环境，跨环境查询和环境比对的规则 | `system.tmpl` |
| `rule-cross-env.md`、`rule-compare.md` | 跨环境查询、环境比对的规则 | `other-environments.tmpl` |
| `work-rules.tmpl` | 工作规则（编号的那一串：先查再答、数字照抄、引用格式……） | `system.tmpl` |
| `answer-rules.tmpl` | 和写答复有关的工作规则正文、答复格式的核心几行（只定义子模板，两处共用，改一处两边都变） | `work-rules.tmpl`、`answer-format.tmpl`、`answer-system.tmpl` |
| `rule-product-docs.md` | 规则 18：SimpleOps 官方文档不是本环境的事实 | `system.tmpl`（只在提供了工具时） |
| `rule-vendor-docs.md` | 规则 19：外部官方资料怎么用 | `system.tmpl`（同上） |
| `rule-kb-drift.md` | 核对知识库和实际环境是否一致时怎么查、怎么写 | `system.tmpl`（接了知识库时） |
| `answer-format.tmpl` | 答复格式 | `system.tmpl` |
| `answer-language.tmpl` | 答复用什么语言 | `answer-format.tmpl`；`agent/prompt.go` `answerLanguage` |
| `keep-original.md` | 命令、路径、报错、工具输出照原样写，不翻译 | `answer-language.tmpl` |
| `logs-guide.tmpl` | “## 查日志”一节：本环境的日志来源和原生查询语言 | `system.tmpl`（登记了日志来源时） |
| `partial-answer.tmpl` | 到上限或输出中断时，让模型根据已查到的结果整理阶段性答复 | `agent/partial.go` `partialPrompt` |
| `answer-system.tmpl` | 整理阶段性答复那一步用的精简系统提示词：只有环境、写答复的规则和格式，没有工具目录和“怎么查” | `agent/prompt.go` `buildAnswerInstruction` |
| `compacted-note.md` | 工具结果太多时，较早的结果换成的提示 | `agent/compact.go` |
| `clock.tmpl` | 当前时间，接在问题和派活后面（系统提示词里只写日期，提示词缓存才吃得上） | `agent/prompt.go` `clockNote` |
| `team.tmpl` | 多 Agent 和人机协作的规则：派活、询问卡片、交复核，接在主管的系统提示词后面 | `agent/collab.go` |
| `sub-agent.tmpl` | 子 Agent 的身份和干活、写报告的规则 | `agent/collab.go` |
| `review-system.md`、`review-input.tmpl` | 复核员的系统提示词和材料（问题、结论要点、证据摘要） | `agent/review.go` |
| `resume.tmpl` | 到上限停下后点“接着查”时，接在主管的系统提示词后面 | `agent/resume.go` |
| `description.md` | Agent 的一句话描述（Eino ADK 的 Agent 要填） | `agent/runner.go`、`agent/team_agent.go` |

### chat/ — 网页对话每一轮附加的内容

| 文件 | 内容 | 谁用 |
| --- | --- | --- |
| `memory-summary.tmpl` | 会话摘要那一节 | `chat/memory.go` |
| `memory-fold-system.md`、`memory-fold.tmpl` | 把较早的消息压缩进摘要（系统提示词和请求） | `chat/memory.go` `foldPrompt` |
| `history-attachments.tmpl` | 历史消息里带过的附件 | `chat/memory.go` |
| `carried-evidence.tmpl` | “本会话之前查到的资料” | `chat/carry.go` |
| `knowledge-hint.tmpl` | 关键词粗查到的可能相关的文档标题 | `chat/knowledge.go` |
| `attachment-only.md` | 只发了附件没写问题时补的一句 | `chat/knowledge.go` |
| `attachments-listing.tmpl`、`attachments-question.tmpl` | 本轮附件的清单和内容 | `chat/attachments.go` |
| `image-hint.tmpl` | 交给图片理解模型时，用户问题里和图片相关的提示 | `chat/attachments.go` |
| `user-memory.tmpl` | 提问人的个人记忆小索引（只当线索、现状现查、用到标 [M编号]） | `chat/usermemory.go` |

### tools/ — 内置工具的说明

| 文件 | 工具 |
| --- | --- |
| `list_resources.md` | 列出本环境登记的资源 |
| `run_readonly_command.md` | 在主机上执行只读命令 |
| `query_prometheus.md` | 查 Prometheus |
| `query_logs.md` | 查日志（Loki 等） |
| `search_knowledge.md` | 检索知识库 |
| `read_simpleops_docs.md` | 查 SimpleOps 官方文档 |
| `lookup_vendor_docs.tmpl` | 查软件官方资料（列出能查的软件） |
| `compare_environments.md` | 比较几个环境 |
| `load_skill.md` | 加载技能全文 |
| `load_tools.md` | 加载目录里工具的完整说明 |
| `read_attachment.tmpl` | 读附件（填每次最多读几行） |
| `note_memory.md` | 记一笔（个人记忆：偏好、习惯、他说过的情况、纠正） |
| `search_memory.md` | 查这位用户自己的记忆 |
| `dispatch_agent.md`、`wait_agents.md`、`message_agent.md`、`stop_agent.md`、`restart_agent.md` | 主管派子 Agent、等报告、带话、停掉、重启 |
| `send_message.md`、`wait_reply.md` | 子 Agent 之间发消息、等回复 |
| `ask_user.md` | 给用户发询问卡片 |
| `update_plan.md` | 列出、更新调查计划 |
| `review_findings.md` | 写答复前把结论要点交给复核员 |
| `mcp-tool.tmpl` | MCP 工具说明的前缀 |

### memory/ — 个人记忆

| 文件 | 内容 | 谁用 |
| --- | --- | --- |
| `consolidate-system.md`、`consolidate.tmpl` | 每晚整理一个人的个人记忆（系统提示词和请求：已有记忆、候选、他当天说的话、怎么合并推翻） | `usermemory/consolidate.go` |

### 其他

| 文件 | 内容 | 谁用 |
| --- | --- | --- |
| `skill/section.tmpl` | 系统提示词里的技能一节（固定加载的、可能相关的候选） | `skill/resolve.go` `PromptSection` |
| `task/question.tmpl` | 任务运行时交给 Agent 的问题 | `task/run.go` |
| `task/time-context.tmpl` | 现在的时间、时区（任务和起草共用） | `question.tmpl`、`draft-user.tmpl` |
| `task/draft-system.md`、`task/draft-user.tmpl` | 一句话起草任务 | `task/draft.go` |
| `task/builtin-investigation.md` | 内置任务“新故障自动调查”的说明 | `task/builtin.go` |
| `incident/investigation.tmpl` | 告警自动调查、重新调查、手动调查的问题 | `incident/notice.go` |
| `devwork/prompt.tmpl` | 开发助手起草、修改一个阶段 | `devwork/prompt.go` |
| `devwork/stage-guide.tmpl`、`devwork/rules.tmpl` | 各阶段的章节提示、每次都带的规则 | `prompt.tmpl` |
| `vision/system.md`、`vision/user.tmpl` | 图片理解模型 | `vision/prompt.go` |
| `llm/connection-test.md` | “设定 › 模型”里测试连接时发的一句话 | `llm/service.go` |

## 什么还留在代码里

- **拼装逻辑**：哪一节什么时候出现、列表怎么排、截断到多长，由各包的 Go 代码准备成 data，模板只管写法。
- **几个字的标签**：故障级别名（`sevName`）、类型名（`kindLabel`）、“已打码”之类的短语，和代码逻辑绑在一起，搬出来反而难读。
- **工具执行结果里的文字**（“查询成功，但没有数据”等）：它们是工具的输出，不是提示词。
- **给人看的文字**：界面文字在前端 `locales/`，报错和日志在代码里。
- `llm/compat.go` 的 `pingTool`：检测模型是否支持工具调用用的假工具，不是交给 Agent 的。

## 测试

- 各包的提示词快照测试（`prompt_golden_test.go`）：用固定的数据拼出完整提示词，和 `testdata/prompt-golden/` 下的快照逐字比较。覆盖每个模板的主要分支。
- 本包的 `prompts_test.go`：每个文件都有人用、每处引用都有文件、文件格式统一（恰好一个换行结尾、没有 `\r` 和行尾空格）、工具说明都能解析。

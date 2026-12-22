# 接口约定样例

`knowledge-api.json` 是 SimpleOps Agent 和知识库平台之间来回传的数据样例：

| 键 | 接口 |
|---|---|
| `info` | `GET /api/v1/info` |
| `mcp_search_input` / `mcp_search_output` | MCP 工具 `search`（`/mcp`） |
| `mcp_fetch_input` / `mcp_fetch_output` | MCP 工具 `fetch` |
| `document` | `GET /api/v1/knowledge/documents/:id` |
| `documents` | `GET /api/v1/knowledge/documents` |
| `versions` | `GET /api/v1/knowledge/documents/:id/versions` |
| `folders` / `folder` | `GET /api/v1/knowledge/folders`，新建、改名目录的回答 |
| `create_document_request` / `save_result` | `POST /api/v1/knowledge/integration/documents` |
| `save_content_request` / `save_result` | `PUT /api/v1/knowledge/integration/documents/:id/content` |
| `create_folder_request` / `rename_folder_request` | `POST`、`PATCH /api/v1/knowledge/integration/folders` |
| `incident_draft_request` / `incident_draft_response` | `POST /api/v1/knowledge/integration/incident-drafts` |
| `error` / `sensitive_error` / `error_messages` | 出错时的回答；Agent 按 `error_messages` 里的原文认出是哪种错 |

两个仓库（simpleops-agent、simpleops-knowledge）各放一份**一模一样**的这个文件：

- 知识库平台的 `backend/internal/httpapi/contract_test.go`：样例里的每个字段平台都认识，平台回答里的每个字段样例里都有；
- Agent 的 `backend/internal/kbapi/contract_test.go`：Agent 解析回答时用到的字段和样例一致，发出的请求和样例一致。

另外，Agent 的网页打开知识库文档（来源预览、开发助手选范本）时，Agent 把下面这些只读请求原样转给知识库平台、回答原样转回浏览器，
格式由两边的网页代码约定，不在这份样例里：`GET /api/v1/knowledge/folders`、`/documents`、`/documents/:id`、`/documents/:id/versions`、
`/documents/:id/versions/:no`（以及它的 `/file`、`/file/info`、`/sheet`、`/diagram`）和 `POST /api/v1/knowledge/citations`。改这些接口时也要一起看 Agent 的网页。

改接口字段时：先改这个文件，两边测试都改到通过，再把文件复制到另一个仓库。两个仓库的版本号是分开的：Agent 每个版本的更新说明里写明配哪个知识库平台版本，配套的两个版本按同一份样例测过。

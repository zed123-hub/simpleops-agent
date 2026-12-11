// MCP 接入表单的模板：选一个模板把常用的值填好，再改成自己的地址、选凭据、连接后勾选工具。
// 模板里不预先写 allowed_tools：连接之后按服务的标注勾选只读工具，比写死的名单更不容易过时。
// 各家 MCP 的地址和参数会变，模板说明里写了去哪里核对。

import type { MCPServerItem } from '../../api/types'
import { t } from '../../shared/i18n'

export interface MCPTemplate {
  key: string
  label: string
  /** 选中后显示在表单上方的说明：令牌怎么建、要什么权限、有什么前提 */
  hint: string
  value: MCPServerItem
  /** 认证用的凭据填到哪：http 的请求头名，或 stdio 的环境变量名；空表示不需要 */
  secretName?: string
  /** 请求头的值前面加 "Bearer " */
  bearer?: boolean
}

export const mcpTemplates: MCPTemplate[] = [
  {
    key: 'github',
    label: t('GitHub（官方远程，只读）'),
    hint:
      t('GitHub 官方的远程 MCP，地址末尾的 /readonly 让服务只提供只读工具，X-MCP-Toolsets 选要哪几组（仓库、PR、Actions……）。') +
      t('令牌在 GitHub 的 Settings › Developer settings › Fine-grained tokens 新建，只选要查的仓库，Contents、Pull requests、Actions、Metadata 都选 Read-only。') +
      t('建好后在下面“新增凭据”里交给 Agent（只存令牌本身，不用带 Bearer）。GitHub Enterprise Server 的地址不同，以 GitHub 文档为准。'),
    secretName: 'Authorization',
    bearer: true,
    value: {
      id: 'github',
      name: 'GitHub',
      description: t('GitHub 官方远程 MCP（只读模式），查代码、提交、PR 和 Actions 运行结果。令牌是只读的 fine-grained token。'),
      transport: 'http',
      url: 'https://api.githubcopilot.com/mcp/readonly',
      headers: { 'X-MCP-Toolsets': 'repos,pull_requests,actions' },
      allowed_tools: [],
      timeout_seconds: 30,
    },
  },
  {
    key: 'gitlab',
    label: t('GitLab（自带 MCP）'),
    hint:
      t('较新的 GitLab 自带 MCP 服务，地址是 https://你的GitLab/api/v4/mcp，管理员要先在实例设置里允许 MCP。') +
      t('令牌用细粒度个人访问令牌（权限里选 MCP 工具）；旧的经典令牌、项目令牌可能连不上，这时改用下面的“GitLab（社区版程序）”。') +
      t('支持的版本和权限以 GitLab 文档为准。'),
    secretName: 'Authorization',
    bearer: true,
    value: {
      id: 'gitlab',
      name: 'GitLab',
      description: t('GitLab 自带的 MCP 服务，查代码、提交、合并请求和流水线。'),
      transport: 'http',
      url: 'https://gitlab.example.com/api/v4/mcp',
      allowed_tools: [],
      timeout_seconds: 30,
    },
  },
  {
    key: 'gitlab-community',
    label: t('GitLab（社区版程序）'),
    hint:
      t('旧版本 GitLab 也能用的社区版 MCP 程序（npm 包 @zereight/mcp-gitlab），由管理员在 Agent 这台机器上安装 Node.js 后执行 npm i -g @zereight/mcp-gitlab，') +
      t('再把下面的程序路径改成实际位置（which zereight-mcp-gitlab）。GITLAB_PERMISSION_MODE=readonly 让它只提供只读工具。') +
      t('令牌用 read_api 权限的项目访问令牌或个人令牌。'),
    secretName: 'GITLAB_PERSONAL_ACCESS_TOKEN',
    value: {
      id: 'gitlab',
      name: 'GitLab',
      description: t('GitLab 社区版 MCP 程序（只读模式），查代码、提交、合并请求和流水线。'),
      transport: 'stdio',
      command: '/usr/local/bin/zereight-mcp-gitlab',
      env: { GITLAB_API_URL: 'http://gitlab.example.com/api/v4', GITLAB_PERMISSION_MODE: 'readonly', GITLAB_TOOLSETS: 'core,pipelines' },
      allowed_tools: [],
      timeout_seconds: 30,
    },
  },
  {
    key: 'grafana',
    label: t('Grafana（官方程序）'),
    hint:
      t('Grafana 官方 MCP 程序 mcp-grafana，由管理员装在 Agent 这台机器上。--disable-write 关掉写操作；') +
      t('令牌用 Viewer 角色的服务账号令牌。'),
    secretName: 'GRAFANA_SERVICE_ACCOUNT_TOKEN',
    value: {
      id: 'grafana-mcp',
      name: 'Grafana MCP',
      description: t('Grafana 官方 MCP 服务，用 Viewer 角色的服务账号运行，并加了 --disable-write。'),
      transport: 'stdio',
      command: '/usr/local/bin/mcp-grafana',
      args: ['--disable-write'],
      env: { GRAFANA_URL: 'http://10.0.1.5:3000' },
      allowed_tools: [],
      timeout_seconds: 30,
    },
  },
  {
    key: 'http',
    label: t('其他 HTTP 服务'),
    hint: t('已经在运行的 MCP 服务（Streamable HTTP）。需要认证就在下面选凭据；请求头名和是否加 Bearer 按对方要求填。'),
    secretName: 'Authorization',
    bearer: true,
    value: { id: '', name: '', transport: 'http', url: 'http://', allowed_tools: [], timeout_seconds: 30 },
  },
  {
    key: 'stdio',
    label: t('其他本机程序'),
    hint: t('Agent 在本机启动的 MCP 程序（stdio），程序要由管理员装好，路径写绝对路径。令牌通过环境变量传给它。'),
    value: { id: '', name: '', transport: 'stdio', command: '/usr/local/bin/', allowed_tools: [], timeout_seconds: 30 },
  },
]

/** 工具标注在页面上的说明和样式 */
export const hintInfo: Record<string, { label: string; cls: string; title: string }> = {
  read_only: { label: t('只读'), cls: 'ok', title: t('服务标注这个工具只读，不会改东西') },
  name_read: { label: t('看名字像只读'), cls: 'running', title: t('服务没有标注，按工具名猜的，请看说明确认') },
  modifies: { label: t('会改东西'), cls: 'warn', title: t('服务标注了别的工具只读、这个没有，按会改东西处理') },
  destructive: { label: t('有破坏性'), cls: 'error', title: t('服务标注这个工具会删除或覆盖数据') },
  name_other: { label: t('可能会改东西'), cls: 'warn', title: t('服务没有标注，看名字不像只读，请看说明确认') },
}

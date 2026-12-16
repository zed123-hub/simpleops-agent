/**
 * 资源管理页面的“?”说明文字（显示见 shared/ui/HelpTip.vue）。
 * 说明集中写在这里：改一处全站生效，以后做多语言也只需要换这个文件。
 * 反引号包住的部分显示成代码；\n 换行。
 */

import { t } from '../../shared/i18n'

export const resourceHelp = {
  page:
    t('这一页登记的东西只对左侧栏选中的环境生效，Agent 只能访问这里登记的资源。\n') +
    t('中间件和账号都属于被运维的项目：Agent 不安装中间件、不创建账号，只使用项目管理者登记给它的只读账号。\n') +
    t('每个资源用「项目/环境/ID」唯一标识。修改保存后立即生效，旧的登记文件会自动备份到数据目录的 inventory-backups/。'),
  envColor: t('环境名前面色点的颜色，在左侧栏的环境选择和知识库里显示，方便一眼分清环境。选红色的环境（一般是生产）在知识库上传时会醒目标红。没选是灰色。'),
  answerLanguage: t('没有人提问时（故障自动调查、任务）答复用什么语言。有人提问时，答复跟着提问的语言走，不看这一项。'),
  credentials: t('把私钥、令牌、密码交给 Agent。只能写入，不能查看；登记资源时用 `file:` 引用它们。'),
  document: t('高级用法：一次修改整个登记文件（所有项目和环境）。保存前会完整校验，有问题什么都不改。'),
  hosts: t('Agent 用只读 SSH 账号登录这些服务器执行白名单里的命令；Prometheus 标签和日志标签用来把服务器和监控指标、日志对上。\n登记格式里这一类叫 `hosts`。'),
  middlewares:
    t('Prometheus 由 Agent 的内置工具“查询 Prometheus”直接查询，Loki 由“查询日志”直接查询；Grafana 只用来打开证据链接；CloudWatch 等其他中间件只登记，实际查询走项目方提供的 MCP。'),
  mcp:
    t('项目方提供的 MCP 服务（Grafana、CloudWatch、GitHub 等）。每张卡片是一个接入，点标题展开工具列表：\n') +
    t('· 列的是登记时勾选“允许调用”的工具，要增减工具点“编辑”，连接后重新勾选；\n') +
    t('· 右上角开关暂停整个接入，工具旁的开关临时停用单个工具，都只对这个环境生效；\n') +
    t('· “检查连接”会真的连一次每个 MCP 服务，看能不能连上、登记的工具是否还在。'),
  mcpTools: t('登记时勾选允许 Agent 调用的工具。开关只能在这个范围内停用，不能打开没勾选的工具。'),
  builtins:
    t('Agent 自带的只读工具。开关只对这个环境生效，只能收紧：停用后这个环境的对话里 Agent 就看不到这个工具，需要时会说明“这项查询已停用”。\n') +
    t('只读命令能执行哪些命令由白名单决定，这里只能整体停用，不能放宽。\n') +
    t('工具是程序自带的（不用另接 MCP），查的对象要在上面登记：只读命令登录“服务器”，查询 Prometheus 和查询日志用“中间件”里登记的 Prometheus、Loki。'),
  alertSources:
    t('监控系统（Alertmanager、Grafana 等）把告警推给 Agent 的入口，一个来源一张卡片。故障通知发给谁在“项目和环境”的环境卡片里设置（通知规则）。\n') +
    t('每个告警来源有自己的推送地址和令牌。监控系统请求时带上 `Authorization: Bearer 令牌`（只能填用户名密码的系统，可以把令牌当密码用 Basic 认证）。\n') +
    t('令牌由项目管理者在服务器上生成，网页上不显示。其他系统（CloudWatch、Zabbix 等）可以先转成通用 JSON 推送，格式见 docs/design/09-告警接入与故障.md。\n') +
    t('告警归并：同一环境里 10 分钟内、同一对象（instance / host / node 按机器比较，或 namespace+service 相同）的告警归到一条故障，新故障等 60 秒再调查。要改在 JSON 里写 `grouping`，关掉写 `"grouping": {"disabled": true}`。'),
  notifyRules:
    t('这个环境出了故障时通知谁：每条规则选一个渠道和事件（新故障、调查完成、已解决），邮件渠道再填收件人。同一个渠道出现在几条规则里只发一次，收件人合并。\n') +
    t('渠道（邮件、飞书、企业微信、钉钉、Slack、Teams、Google Chat、通用 Webhook）在“设定 › 通知”里添加，对所有环境通用。只有管理员能改规则，改完点“保存规则”。\n') +
    t('通知由程序发出，发送结果写在故障的时间线上；Agent（模型）不能发通知。'),
  scopes:
    t('一套 SimpleOps Agent 只管一个项目（安装时建好，之后只能改名字和说明），项目下可以有多个环境。下面是左侧栏当前选中的环境，切换环境用左侧栏。环境卡片里设置故障通知发到哪里（通知规则）。\n') +
    t('新增、编辑都有表单；切到“JSON（高级）”时，JSON 里包含它下面的全部资源，保存时整体替换。'),
  isolated: t('默认可以在别的环境里问这个环境的情况：Agent 用这个环境自己登记的只读账号去查，只看不改，回答里标明是哪个环境的。勾上“不允许别的环境来查”后，只能切到这个环境再问。'),
}

/** MCP 接入表单（McpServerForm）的栏目说明 */
export const mcpFormHelp = {
  knowledge:
    t('别人的知识库（RAGFlow、WeKnora、Onyx，或把知识库发布成 MCP 的 Dify、FastGPT 应用）勾这里。\n') +
    t('勾了以后 Agent 回答问题时把它当知识库查：和自家知识库（设定 › 知识库）一起查、按相关度合在一起，来源标出是哪个库；检索工具不再单独给模型调用。\n') +
    t('别人的知识库只能查，不能看原件预览、版本和行号，故障复盘、开发资料也不会写进去。'),
  knowledgeTool: t('哪个工具是检索。各家名字不同：RAGFlow 是 ragflow_retrieval，Onyx 是 search_indexed_documents，SimpleOps 知识库和 OpenAI 约定是 search。要先勾在“允许 Agent 调用的工具”里。'),
  knowledgeQuery: t('问题放进哪个参数，不填是 query（RAGFlow 是 question）。看工具说明里的参数名。'),
  knowledgeTopK: t('“最多返回几条”的参数名，例如 top_k、limit。不填就不传，由知识库自己决定。'),
  knowledgeExtra: t('每次检索都带上的固定参数，例如 RAGFlow 要指定查哪几个知识库：{"dataset_ids": ["…"]}；SimpleOps 知识库平台要指定项目和环境库：{"project": "default", "environment": "dev"}。不填就不带。'),
  id: t('这个接入在当前环境里的唯一标识，只能用英文、数字和 . _ -，保存后不能改。证据和操作日志里用它指代这个接入。'),
  description: t('给人看，也会告诉 Agent 这个接入是做什么的，Agent 靠它判断什么时候用这里的工具。写清楚能查什么，例如“查 Grafana 仪表盘和告警规则”。'),
  middleware: t('可以不选。选了之后，这个接入查到的证据会附上对应中间件的链接（例如 Grafana 地址），方便点开核对。'),
  transport:
    t('HTTP：项目方已经在运行的 MCP 服务，填地址就行。\n本机程序（stdio）：Agent 在本机启动一个 MCP 程序并通过标准输入输出和它通信，程序要由管理员事先装好。'),
  url: t('MCP 服务的 Streamable HTTP 地址，通常以 `/mcp` 结尾。'),
  secretHeaders:
    t('需要令牌的服务在这里加请求头，值从“凭据”里选，令牌本身不写进登记文件。\n勾“前面加 Bearer”时实际发出的是 `Authorization: Bearer 令牌`。\n选“手动填写”后直接粘贴令牌也行：会自动存成凭据并选中。'),
  headers: t('不含敏感信息的请求头，例如 GitHub 的 `X-MCP-Toolsets`（选择开放哪些工具组）。令牌请放在上面的“认证”里。'),
  command: t('MCP 程序的绝对路径，例如 `/usr/local/bin/grafana-mcp`。程序由管理员装好，Agent 不会自己下载安装。'),
  args: t('启动程序时带的参数，每行一个，例如 `--disable-write`（让程序只开放只读工具）。'),
  env: t('启动程序时设置的环境变量，只放不敏感的值（地址、区域等）。'),
  secretEnv: t('值从“凭据”里取的环境变量，例如令牌、密钥。登记文件里只记引用，不记内容。'),
  newCredential: t('内容只保存在服务端（文件权限 600），保存后任何人都看不到，包括这个页面。名字只能用英文、数字和 . _ -。'),
  timeout: t('Agent 调用这个接入的单个工具最多等多少秒，超时算这次查询失败。'),
  access: t('目前只支持只读接入：令牌请用只读的，工具也只勾只读的。以后支持可操作账号时会在这里选。'),
  tools:
    t('点“连接并列出工具”，会用上面填的内容（还没保存）连一次服务，列出它提供的全部工具；服务标注只读的默认勾上。\n') +
    t('只有勾上的工具 Agent 才能调用。勾了会改东西的工具时，下面会给出警告。'),
}

/** 凭据弹窗（CredentialManager）的说明 */
export const credentialHelp = {
  lead:
    t('项目管理者为 Agent 创建只读账号后，在这里把私钥、令牌或密码交给 Agent。\n') +
    t('内容保存在服务器的数据目录里（文件权限 600，只有 Agent 的运行账号能读），任何页面和接口都不会再显示它。\n') +
    t('保存后把引用填进资源登记，例如 `"credential_ref": "file:…"`；MCP 表单里可以直接从下拉框选。'),
  serverFiles: t('管理员直接放在服务器上的凭据文件（例如 /etc/simpleops-agent/credentials/）不在这里列出，登记时手动写 `file:` 引用即可。'),
}

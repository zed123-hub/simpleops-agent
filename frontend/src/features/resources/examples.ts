// 资源编辑器里的示例和字段说明。点“示例”会把对应的 JSON 填进编辑框，改成实际的值再保存。
//
// 规则提醒（后端会再校验一遍）：
//   - ID 只能用小写字母、数字和 - _ .，在同一环境里不能重复；
//   - 凭据只写“引用”（file:路径 或 env:变量名），不能写明文密码；
//     私钥、令牌可以先在“凭据”里交给 Agent，再把得到的引用粘贴进来。

import type { ResourceKind } from '../../api/types'
import { t } from '../../shared/i18n'

export interface Example {
  label: string
  value: unknown
}

export interface KindInfo {
  label: string
  /** 新增到哪里：在页面上提示用户 */
  where: 'environment' | 'project' | 'top'
  examples: Example[]
  /** 字段说明：[字段, 说明] */
  fields: [string, string][]
}

const sshExample = {
  id: 'web-01',
  name: t('Web 服务器 1'),
  address: '10.0.1.11',
  description: t('Nginx + 应用服务，CentOS 7'),
  roles: ['nginx', 'app'],
  ssh: {
    port: 22,
    user: 'simpleops_ro',
    auth_method: 'private_key',
    credential_ref: 'file:/var/lib/simpleops-agent/credentials/web-01_ed25519',
    access: 'read_only',
    host_key_fingerprint: t('SHA256:在目标机执行 ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub 得到'),
  },
  prometheus_labels: { instance: '10.0.1.11:9100', job: 'node' },
  log_labels: { host: 'web-01' },
}

export const kinds: Record<ResourceKind, KindInfo> = {
  host: {
    label: t('服务器'),
    where: 'environment',
    examples: [
      { label: t('Linux 服务器（私钥登录，推荐）'), value: sshExample },
      {
        label: t('Linux 服务器（密码登录）'),
        value: {
          ...sshExample,
          id: 'db-01',
          name: t('数据库服务器'),
          address: '10.0.1.21',
          description: t('PostgreSQL 主库'),
          roles: ['postgres'],
          ssh: { ...sshExample.ssh, auth_method: 'password', credential_ref: 'file:/var/lib/simpleops-agent/credentials/db-01_password' },
          prometheus_labels: { instance: '10.0.1.21:9100', job: 'node' },
          log_labels: { host: 'db-01' },
        },
      },
    ],
    fields: [
      ['id', t('服务器标识，例如 web-01。证据里用「项目/环境/ID」指向它')],
      ['address', t('Agent 用来 SSH 登录的 IP 或域名')],
      ['ssh.user', t('项目管理者为 Agent 建的只读账号（不要用 root）')],
      ['ssh.auth_method', t('private_key（推荐）或 password')],
      ['ssh.credential_ref', t('私钥或密码的引用：file:路径 或 env:变量名。可在“凭据”里上传后复制引用')],
      ['ssh.host_key_fingerprint', t('服务器的主机公钥指纹，防止连到冒充的机器。可用 simpleops-check -probe 获取')],
      ['prometheus_labels', t('这台机器在 Prometheus 里的标签，Agent 写 PromQL 时用来筛选')],
      ['log_labels', t('这台机器的日志在日志系统（Loki 等）里的标签，Agent 查日志时用来筛选，由日志采集程序决定')],
    ],
  },
  middleware: {
    label: t('中间件'),
    where: 'environment',
    examples: [
      {
        label: t('Prometheus（带只读账号）'),
        value: {
          id: 'prometheus',
          type: 'prometheus',
          name: 'Prometheus',
          url: 'http://10.0.1.5:9090',
          description: t('项目的 Prometheus，Agent 用内置的只读查询访问。'),
          auth: { method: 'basic', username: 'simpleops_ro', credential_ref: 'file:/var/lib/simpleops-agent/credentials/prometheus_password' },
          grafana_link: { grafana_id: 'grafana', datasource_uid: t('Grafana 里这个数据源的 UID') },
          link_template: 'https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}',
        },
      },
      {
        label: t('Loki 日志（带只读账号）'),
        value: {
          id: 'loki',
          type: 'loki',
          name: 'Loki',
          url: 'http://10.0.1.5:3100',
          description: t('项目的日志系统，Agent 用内置的“查询日志”只读访问。'),
          auth: { method: 'basic', username: 'simpleops_ro', credential_ref: 'file:/var/lib/simpleops-agent/credentials/loki_password' },
          tenant_id: '',
          grafana_link: { grafana_id: 'grafana', datasource_uid: t('Grafana 里这个数据源的 UID') },
          link_template: 'https://grafana.example.com/d/simpleops-logs/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}',
        },
      },
      {
        label: t('Grafana（证据链接在这里打开）'),
        value: {
          id: 'grafana',
          type: 'grafana',
          name: 'Grafana',
          url: 'http://10.0.1.5:3000',
          browser_url: 'https://grafana.example.com',
          description: t('项目的 Grafana。证据里的图表链接打开这里；要让 Agent 查询看板，再登记 Grafana MCP。'),
          org_id: 1,
        },
      },
      {
        label: t('CloudWatch 等云服务（只登记，经 MCP 查询）'),
        value: {
          id: 'cloudwatch',
          type: 'cloudwatch',
          name: t('AWS CloudWatch（ap-northeast-1）'),
          description: t('RDS、ALB 等云资源的指标和日志，通过 MCP 接入 cloudwatch-mcp 查询。'),
        },
      },
    ],
    fields: [
      ['type', t('任意名字。prometheus、loki 会用内置查询；grafana 用来生成证据链接；其它类型只登记，要查询请接 MCP')],
      ['url', t('Agent 后端访问它的地址（prometheus、loki 必填）')],
      ['browser_url', t('给人在浏览器打开的地址，后端地址和人用的地址不同时填写')],
      ['auth', t('只读账号：method 为 none / basic / bearer，credential_ref 写引用')],
      ['tenant_id', t('仅 Loki：多租户时的租户名（X-Scope-OrgID），单租户留空')],
      ['grafana_link', t('仅 Prometheus 和 Loki：对应项目 Grafana 里哪个数据源。没填 link_template 时用它生成 Explore 链接（Grafana 12 起要 Editor 角色）')],
      ['link_template', t('仅 Prometheus 和 Loki：证据链接的模板，指向只读角色能打开的页面。占位符 {query}（查询语句）、{from_ms} {to_ms}（毫秒）、{from} {to}（UTC 时间）、{range_s}（秒）、{datasource_uid}。SimpleOps 附带的 Grafana 查询看板见 examples/grafana/')],
    ],
  },
  mcp_server: {
    label: t('MCP 服务'),
    where: 'environment',
    examples: [
      {
        label: t('Grafana MCP（本机程序 stdio）'),
        value: {
          id: 'grafana-mcp',
          name: 'Grafana MCP',
          description: t('Grafana 官方 MCP 服务，用 Viewer 角色的服务账号运行，并加了 --disable-write。'),
          middleware_id: 'grafana',
          transport: 'stdio',
          command: '/usr/local/bin/mcp-grafana',
          args: ['--disable-write'],
          env: { GRAFANA_URL: 'http://10.0.1.5:3000' },
          secret_env: { GRAFANA_SERVICE_ACCOUNT_TOKEN: 'file:/var/lib/simpleops-agent/credentials/grafana_viewer_token' },
          allowed_tools: ['search_dashboards', 'get_dashboard_summary', 'get_dashboard_by_uid', 'list_datasources', 'alerting_rules_read', 'generate_deeplink'],
          access: 'read_only',
          timeout_seconds: 30,
        },
      },
      {
        label: t('GitHub 官方远程 MCP（只读）'),
        value: {
          id: 'github',
          name: 'GitHub',
          description: t('GitHub 官方远程 MCP（只读模式），查代码、提交、PR 和 Actions 运行结果。令牌是只读的 fine-grained token。'),
          transport: 'http',
          url: 'https://api.githubcopilot.com/mcp/readonly',
          headers: { 'X-MCP-Toolsets': 'repos,pull_requests,actions' },
          secret_headers: { Authorization: 'Bearer file:/var/lib/simpleops-agent/credentials/github-token' },
          allowed_tools: ['get_file_contents', 'search_code', 'list_commits', 'get_commit', 'list_pull_requests'], // 以表单里“连接并列出工具”看到的为准
        },
      },
      {
        label: t('已在运行的 MCP 服务（HTTP）'),
        value: {
          id: 'cmdb-mcp',
          name: t('公司 CMDB'),
          description: t('公司内部的 MCP 服务（Streamable HTTP），查询资产归属和负责人。'),
          transport: 'http',
          url: 'http://10.0.1.8:8000/mcp',
          secret_headers: { Authorization: 'Bearer file:/var/lib/simpleops-agent/credentials/cmdb_token' },
          allowed_tools: ['get_asset', 'get_owner'],
        },
      },
    ],
    fields: [
      ['transport', t('stdio：Agent 在本机启动 MCP 程序；http：连接已经在运行的 MCP 服务')],
      ['command / args', t('stdio 时的程序绝对路径和参数')],
      ['env / secret_env', t('传给程序的环境变量；secret_env 的值写凭据引用')],
      ['url / headers / secret_headers', t('http 时的地址和请求头；secret_headers 的值写凭据引用，可以写成 "Bearer file:…"，凭据里只存令牌')],
      ['allowed_tools', t('允许 Agent 调用的工具，必须逐个列出，不能用通配符。只放只读工具')],
      ['middleware_id', t('对应的中间件（可选），证据会附上这个中间件的链接')],
    ],
  },
  alert_source: {
    label: t('告警来源'),
    where: 'environment',
    examples: [
      {
        label: 'Prometheus Alertmanager',
        value: {
          id: 'alertmanager',
          type: 'alertmanager',
          name: t('项目的 Alertmanager'),
          description: t('项目 Prometheus 的告警，由 Alertmanager 的 webhook 推送。'),
          middleware_id: 'alertmanager',
          token_ref: 'file:/etc/simpleops-agent/credentials/alert_webhook_alertmanager',
          grouping: { window_minutes: 10, labels: ['instance', 'host', 'node', 'namespace+service'], wait_seconds: 60 },
        },
      },
      {
        label: t('Grafana 告警（Contact point 选 Webhook）'),
        value: {
          id: 'grafana-alerts',
          type: 'grafana',
          name: t('Grafana 告警'),
          middleware_id: 'grafana',
          token_ref: 'file:/etc/simpleops-agent/credentials/alert_webhook_grafana',
        },
      },
      {
        label: t('通用 JSON（其他系统转换后推送，只记录不自动调查）'),
        value: {
          id: 'custom',
          type: 'generic',
          name: t('自建巡检脚本'),
          description: t('格式见 docs/design/09-告警接入与故障.md'),
          token_ref: 'file:/etc/simpleops-agent/credentials/alert_webhook_custom',
          auto_investigate: false,
        },
      },
    ],
    fields: [
      ['type', t('alertmanager / grafana / generic（通用 JSON）。其他系统可以先转成通用 JSON')],
      ['token_ref', t('推送令牌的引用。监控系统推送时带 Authorization: Bearer 令牌，没带对一律拒绝')],
      ['auto_investigate', t('收到新告警是否自动调查，不填等于 true；false 时只建故障记录')],
      ['grouping', t('告警归并（可不填，用默认值）：window_minutes 分钟内同一对象的告警归到一条故障（默认 10）；labels 判断同一对象看哪些标签，instance/host/node 按机器比较，namespace+service 表示两个都相同（默认这四项）；wait_seconds 新故障等多久再调查（默认 60）；ignore_group_key 不看告警系统的分组键；disabled: true 关掉归并')],
      [t('推送地址'), t('POST /api/v1/alerts/项目/环境/告警来源id，保存后在“故障 → 告警接入”里可以复制')],
      [t('通知对象'), t('调查结论发给谁在环境卡片的“通知规则”里设置，不写在登记文件里')],
    ],
  },
  environment: {
    label: t('环境'),
    where: 'project',
    examples: [
      {
        label: t('新环境（例如 prod）'),
        value: { id: 'prod', name: t('生产环境'), timezone: 'Asia/Shanghai', hosts: [], middlewares: [] },
      },
    ],
    fields: [
      ['id', t('环境标识，例如 dev、staging、prod')],
      ['timezone', t('IANA 时区名，例如 Asia/Shanghai、Asia/Tokyo。Agent 理解“昨天下午三点”时用它')],
      ['color', t('可选，环境色点的颜色：red、orange、yellow、green、blue、gray，不填是灰色。红色环境在知识库上传时醒目标红')],
      ['answer_language', t('可选，没有人提问时（自动调查、任务）答复的语言：zh（默认）或 en')],
      ['hosts / middlewares', t('可以先留空，保存后再逐个新增')],
    ],
  },
  project: {
    label: t('项目'),
    where: 'top',
    examples: [
      {
        label: t('新项目（含一个环境）'),
        value: {
          id: 'shop',
          name: t('电商平台'),
          description: t('订单、支付、商品服务'),
          environments: [{ id: 'prod', name: t('生产环境'), timezone: 'Asia/Shanghai', hosts: [], middlewares: [] }],
        },
      },
    ],
    fields: [
      ['id', t('项目标识')],
      ['environments', t('至少一个环境')],
    ],
  },
}

/** 格式化 JSON（两个空格缩进） */
export const pretty = (value: unknown) => JSON.stringify(value, null, 2)

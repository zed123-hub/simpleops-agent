# 给证据链接用的 Grafana 查询看板

SimpleOps 证据旁边的“在 … 中打开”链接，要让**只读的人**（Grafana 的 Viewer 角色、匿名访问）也能打开。
Grafana 12 起 Explore 只有 Editor、Admin 能进，所以这里提供两个只读的查询看板。证据链接把查询语句填进看板变量 `expr`，把时间段填进 `from`、`to`：

| 文件 | 看板 uid | 用在 | 内容 |
| --- | --- | --- | --- |
| `simpleops-query.json` | `simpleops-query` | Prometheus | 时间段内的曲线，加上时间段结束时的当前值表格 |
| `simpleops-logs.json` | `simpleops-logs` | Loki | 日志行；如果是 `count_over_time` 这类统计查询，看“统计”面板（这时“日志”面板没有数据是正常的） |

## 用法

1. 把 JSON 导入项目的 Grafana：在网页上导入（Dashboards → New → Import），或者用 provisioning、sidecar 加载。看板 uid 不要改。
2. 在 SimpleOps 资源管理里修改 Prometheus（或 Loki）的登记，填 `link_template`。编辑框下面“证据链接”里点“Grafana 查询看板”，会自动填好：

   ```text
   https://grafana.example.com/d/simpleops-query/?orgId=1&var-expr={query}&from={from_ms}&to={to_ms}
   ```

3. 点“试打开”，用只读账号打开生成的链接，能看到图表就说明配好了。

## 说明

- 两个看板都有“数据源”变量 `ds`，默认用 Grafana 里同类型的默认数据源。有多个 Prometheus 时，在模板后面加 `&var-ds={datasource_uid}`，并填好 `grafana_link`。
- 查询语句用 `${expr:raw}` 代入，Grafana 不会给它加转义，PromQL 和 LogQL 里的引号、反斜杠都照原样保留。
- 只读的人可以改查询语句和时间段来看，但保存不了。看板以这里的 JSON 为准。
- 看板上不放说明文字，打开就是图表；说明都在这份 README 和看板的描述（description）里。
- 权限由 Grafana 管：每个人用自己的账号打开（企业里一般走单点登录，按用户组分配 Viewer 角色）。链接里只有查询语句和时间段，没有任何凭据。

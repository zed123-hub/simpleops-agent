# Demo Shop 架构

Demo Shop 是演示用的网店项目，部署在单台虚拟机 vm-01 上，以后会扩展为三台。

## 组件

| 组件 | 跑在哪里 | 端口 | 说明 |
| --- | --- | --- | --- |
| storefront | k3s，命名空间 demo-shop | NodePort 30080 | 网店前台（Python），有 /healthz 和 /metrics |
| shopper | k3s，命名空间 demo-shop | — | 模拟顾客，持续访问 storefront |
| web | k3s，命名空间 demo-shop | 80（集群内） | nginx，2 个副本 |
| cache | k3s，命名空间 demo-shop | 6379（集群内） | redis，1 个副本 |
| order-worker | k3s，命名空间 demo-shop | — | 订单处理，依赖数据库 orders-db |
| report-api | k3s，命名空间 demo-shop | — | 报表接口，镜像在私有仓库 |

## 监控

- 项目自己的 Prometheus：demo-prometheus，端口 9190；
- Alertmanager：demo-alertmanager，端口 9193，告警邮件发给项目负责人；
- blackbox 探测：demo-blackbox，端口 9115，每 15 秒探测一次 storefront 的 /healthz；
- Grafana：demo-grafana，端口 3000，看板“vm-01 主机概览”和“Demo Shop 应用与告警”。

GitLab 自带的 Prometheus（9090）和 Alertmanager（9093）属于 GitLab，不要改动。

## Kubernetes

项目自己的 k3s 服务名是 k3s-simpleops，kubeconfig 在 /etc/rancher/k3s-simpleops/k3s.yaml。
运维 Agent 用的是只读 ServiceAccount，看不到 Secret。

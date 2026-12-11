# storefront 网店前台

## 基本情况

- 命名空间 demo-shop，Deployment storefront，1 个副本；
- 对外端口 NodePort 30080，例如 http://192.0.2.10:30080/；
- 健康检查 GET /healthz，返回 200 表示正常；
- 指标 GET /metrics：请求数、耗时、订单数。

## 告警 DemoAppPortDown（应用端口无法访问）

blackbox 连续 1 分钟探测 /healthz 失败就会告警，级别 critical，要马上处理。

排查顺序：

1. 看 Pod 状态：`kubectl -n demo-shop get pods -l app=storefront`
2. Pod 不是 Running 时看原因：`kubectl -n demo-shop describe pod <pod名>`，重点看 Events 和 Last State；
3. Pod 是 Running 但探测失败：看日志 `kubectl -n demo-shop logs deploy/storefront --tail=100`；
4. 确认 Service 和端口：`kubectl -n demo-shop get svc storefront`，NodePort 应该是 30080；
5. 副本数被改成 0（发布失误时出现过）：`kubectl -n demo-shop get deploy storefront` 看 READY。

## 恢复

副本数被改成 0 时，由有权限的运维人员执行 `kubectl -n demo-shop scale deploy storefront --replicas=1`。
Agent 只有只读权限，只能给出建议，不会自己执行。

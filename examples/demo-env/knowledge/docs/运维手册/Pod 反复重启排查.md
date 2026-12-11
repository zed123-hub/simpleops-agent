# Pod 反复重启排查

适用于 CrashLoopBackOff、OOMKilled、ImagePullBackOff、副本数变成 0 等情况。

## 通用步骤

1. `kubectl -n demo-shop get pods`：看 STATUS 和 RESTARTS；
2. `kubectl -n demo-shop describe pod <pod名>`：看 Last State、Exit Code 和 Events；
3. `kubectl -n demo-shop logs <pod名> --previous`：看上一次退出前的日志。

## 按退出原因判断

| 现象 | 常见原因 | 演示环境里的例子 |
| --- | --- | --- |
| Exit Code 137、Reason OOMKilled | 超过内存上限被内核杀掉 | memory-hog（上限 32Mi） |
| Exit Code 1、日志里有 FATAL | 程序自己退出，看日志里的错误 | order-worker：连不上 orders-db.demo-shop.svc（no such host） |
| ImagePullBackOff | 镜像地址不对或没有拉取权限 | report-api：registry.demo-shop.invalid 不存在 |

## 注意

- order-worker 依赖的数据库 orders-db 在演示环境里故意没有部署，所以它会一直重启；
- 不要凭经验下结论，以 describe 和日志里的实际内容为准。

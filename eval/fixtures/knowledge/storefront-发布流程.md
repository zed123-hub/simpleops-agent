# storefront 发布流程

适用于测试应用 demo-shop 的网店前台 storefront（命名空间 demo-shop，Deployment storefront）。

## 步骤

1. 打镜像：在构建机上执行 `docker build -t storefront:<版本号> .`，再导入 k3s：`k3s ctr images import`。
2. 改清单：把 `k3s/storefront.yaml` 里的镜像标签改成新版本号，提交到仓库。
3. 发布：由有权限的运维人员执行 `kubectl -n demo-shop apply -f k3s/storefront.yaml`。
4. 确认：`kubectl -n demo-shop rollout status deployment/storefront`，再打开 `/healthz` 确认返回 200。
5. 出问题时回滚：`kubectl -n demo-shop rollout undo deployment/storefront`。

## 注意

- 发布前在值班群里说一声，发布窗口是工作日 10:00–17:00。
- 发布后 15 分钟内留意“应用端口挂了”告警。

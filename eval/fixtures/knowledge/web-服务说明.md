# web 服务说明

web 是 demo-shop 里的静态页面服务（nginx），只在集群内提供 80 端口。

- 命名空间：demo-shop
- Deployment：web
- 副本数：固定 3 个副本，任何时候都应该是 3 个都在运行
- 镜像：nginx 官方镜像
- 负责人：演示项目负责人

web 不对外暴露端口，网店前台 storefront 是另一个服务（见《storefront 网店前台》）。

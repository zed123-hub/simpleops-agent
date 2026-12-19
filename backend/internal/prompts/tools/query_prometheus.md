在当前环境登记的 Prometheus 上执行只读 PromQL 查询。只填 end（或都不填）是瞬时查询；填了 start 是区间查询，返回每条序列的最新值、最小值、最大值（及出现时间）和平均值。有多条序列时，所有序列都相同的标签只在 common_labels 里写一次，每条序列的 labels 只写不一样的部分。

## 参数

- promql：要执行的 PromQL 表达式
- start：区间查询的开始时间。支持 RFC3339（如 2026-12-07T15:00:00+09:00）或相对时间（如 now-1h）。留空表示只查一个时间点
- end：区间查询的结束时间，或瞬时查询的时间点。写法同 start，留空表示现在
- step：区间查询的采样间隔，如 60s、5m。留空时自动选择
- datasource_id：要查询的 Prometheus 的 ID。环境里只有一个 Prometheus 时可以不填
- title：用一句话说明这次查的是什么（和答复用同一种语言），例如：vm-01 的 CPU 使用率。会显示在来源列表里
- environment：可选。查同一项目别的环境的 Prometheus 时填那个环境的 ID，不填就是当前环境

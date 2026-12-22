通过 SSH 在已登记的主机上执行一条只读命令（查看系统状态、进程、磁盘、服务、日志等）。只有白名单里的查看类命令会被执行，例如 uptime、df -h、free -m、top -bn1、ps aux、systemctl status 服务名、journalctl -u 服务名 --since "1 hour ago" --no-pager、tail -n 100 文件、grep。凭据文件（名字带 token、secret、password，或 .pgpass、kubeconfig、*.key 等）只能用 ls -l、stat 看在不在、权限对不对，读内容会被拒绝；grep -r 递归只能搜 /var/log 这类日志目录。命令被拒绝时会返回原因，请换一种只读写法。

## 参数

- host_id：要执行命令的主机 ID（来自 list_resources）
- command：要执行的只读命令。可以用管道 | 连接多个查看命令；不能用 ; && > < $() 等写法。正则等特殊字符请放在单引号里
- title：用一句话说明执行目的（和答复用同一种语言），例如：查看 vm-01 的磁盘使用情况。会显示在来源列表里
- environment：可选。主机在同一项目别的环境时填那个环境的 ID，不填就是当前环境

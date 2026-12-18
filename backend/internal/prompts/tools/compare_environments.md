环境比对：在 2～4 个环境的对应主机上执行同一条只读命令，比较前把环境名、主机名、地址换成占位符，返回每台和第一台（基准）的逐行差异。比较配置文件、内核参数、软件版本、目录内容时用它，比自己逐行对准确。命令要求和 run_readonly_command 一样（只读白名单）。

## 参数

- command：在每台主机上执行的同一条只读命令，例如 cat /etc/nginx/nginx.conf、sysctl -a、rpm -qa | sort、ls -l /opt/app
- targets：要比较的 2～4 台主机（通常是不同环境里同一角色的主机），第一台是基准
- environment：环境 ID（当前环境也要写）
- host_id：这个环境里的主机 ID（用 list_resources 带 environment 参数查）
- ignore：可选。比较前去掉匹配这些正则的行，用于每次都会变的内容，例如时间戳、PID
- title：用一句话说明比的是什么（和答复用同一种语言），例如：比较 dev 和 stg 的 nginx 配置。会显示在来源列表里

#!/bin/sh
# 第一次用 Docker Compose 启动 SimpleOps Agent 之前运行一次：生成随机的数据库密码，写进同一目录的 .env。
#
#   sh init-env.sh
#   docker compose up -d
#
# docker-compose.yml 不再带默认的数据库密码（以前是固定的 simpleops-compose-default，谁都知道），
# 没有 .env 里的 SIMPLEOPS_DB_PASSWORD 时 docker compose 会直接报错、提示先运行本脚本。
#
# 已经设过就什么都不改，可以放心重复运行。
# 从旧版本升级、数据库早就建好了的：数据库的密码只在第一次建库时写进去，之后改 .env 不会改库里的密码。
# 本脚本看到已有的数据库数据卷时，会写回旧的默认密码让服务照常连上，并提示你怎么换成自己的密码。
set -eu
cd "$(dirname "$0")"

if [ -f .env ] && grep -q '^SIMPLEOPS_DB_PASSWORD=.' .env; then
  echo "SIMPLEOPS_DB_PASSWORD 已经在 .env 里了，不用再生成。"
  exit 0
fi

# 数据卷的名字是 “Compose 项目名_db-data”，项目名默认就是这个目录的名字（docker compose 会转成小写、去掉特殊字符）。
project="${COMPOSE_PROJECT_NAME:-$(basename "$(pwd)" | tr 'A-Z' 'a-z' | tr -cd 'a-z0-9_-')}"
if command -v docker >/dev/null 2>&1 && docker volume inspect "${project}_db-data" >/dev/null 2>&1; then
  echo "SIMPLEOPS_DB_PASSWORD=simpleops-compose-default" >> .env
  cat <<'EOF'
发现已有的数据库数据卷（从旧版本升级）：库里的密码还是旧的默认密码，已把它写进 .env，服务可以照常启动。
想换成自己的密码（数据库端口没有对外开放，不换也只有 Agent 容器连得到）：
  docker compose exec db psql -U simpleops -d simpleops -c "ALTER USER simpleops PASSWORD '新密码'"
然后把 .env 里的 SIMPLEOPS_DB_PASSWORD 改成同一个新密码，再 docker compose up -d。新密码只用字母和数字。
EOF
  exit 0
fi

# 24 个字母和数字（约 140 位随机性）。只用字母和数字，放进数据库连接地址里不用转义。
password="$(LC_ALL=C tr -dc 'A-Za-z0-9' < /dev/urandom | head -c 24)"
(umask 077; echo "SIMPLEOPS_DB_PASSWORD=$password" >> .env)
echo "已生成随机的数据库密码，写在 $(pwd)/.env 里。接着运行：docker compose up -d"

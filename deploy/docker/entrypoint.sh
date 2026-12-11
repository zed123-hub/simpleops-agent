#!/bin/sh
# 容器的启动脚本。第一次启动时在数据卷里准备好三样东西，然后启动服务：
#   config.yaml     服务配置：从镜像里的模板复制，之后归你改，换镜像不覆盖
#   inventory.json  资源登记：只有“默认项目 / 默认环境”，打开网页后按引导登记
#   access_token    安装令牌：随机生成。只给脚本调用接口用，网页用账号密码登录
set -eu
umask 027

DATA=/var/lib/simpleops-agent
SHARE=/usr/share/simpleops-agent

if [ ! -f "$DATA/config.yaml" ]; then
  cp "$SHARE/configs/config.default.yaml" "$DATA/config.yaml"
  # 容器不知道外面用什么地址访问它，通知里的链接前缀要用环境变量 PUBLIC_URL 告诉它。
  if [ -n "${PUBLIC_URL:-}" ]; then
    sed -i "s#^\( *public_url: *\)\"[^\"]*\"#\1\"$PUBLIC_URL\"#" "$DATA/config.yaml"
  fi
fi

if [ ! -f "$DATA/inventory.json" ]; then
  cp "$SHARE/configs/inventory.default.json" "$DATA/inventory.json"
  # 默认环境的时区跟着容器的 TZ 走（没设就是 UTC），以后可以在网页上改。
  if printf '%s' "${TZ:-}" | grep -Eq '^[A-Za-z_]+(/[A-Za-z0-9_+-]+)+$'; then
    sed -i "s#\"timezone\": \"UTC\"#\"timezone\": \"$TZ\"#" "$DATA/inventory.json"
  fi
fi

if [ ! -s "$DATA/access_token" ]; then
  (umask 077; head -c 24 /dev/urandom | base64 | tr -d '/+=\n' > "$DATA/access_token")
fi

exec /usr/bin/simpleops-server -config "$DATA/config.yaml" "$@"

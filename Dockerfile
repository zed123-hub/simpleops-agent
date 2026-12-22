# syntax=docker/dockerfile:1
# SimpleOps Agent 的容器镜像。
#
#   本地构建：docker build -t simpleops-agent .
#   一条命令跑起来（带它自己的数据库）：见 deploy/docker/docker-compose.yml
#
# 分三步：打包前端 → 编译后端（网页一起编进程序）→ 把程序放进一个小的运行镜像。
# 前两步跑在构建机自己的架构上（Go 直接交叉编译），所以同时出 amd64 和 arm64 也不慢。

# ---- 1. 前端：打包成静态文件 ----
FROM --platform=$BUILDPLATFORM node:22-alpine AS web
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

# ---- 2. 后端：编译成不依赖系统库的程序 ----
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
ARG TARGETOS
ARG TARGETARCH
# 版本号要和发布标签一模一样（v1.2.3），程序按它去取同一版本的使用手册。
ARG VERSION=dev
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
# 网页编进程序：把上一步打包好的前端放到 webui 包里再编译。
COPY --from=web /src/frontend/dist ./internal/webui/dist
# -tags timetzdata：把时区数据编进程序，运行镜像里就不用另装 tzdata（登记里的环境时区要用）。
# nomsgpack：不带用不到的 MessagePack 编解码，程序小 6 MB（和 .goreleaser.yaml 一致）。
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -tags timetzdata,nomsgpack \
      -ldflags "-s -w -X github.com/zed123-hub/simpleops-agent/internal/app.Version=$VERSION" \
      -o /out/simpleops-server ./cmd/simpleops-server \
 && ln -s simpleops-server /out/simpleops-check

# ---- 3. 运行镜像 ----
FROM alpine:3.25
# 不用再装别的软件包：验证 HTTPS 证书用的根证书 alpine 自带，时区数据已经编进程序。
# apk upgrade：基础镜像发布后 alpine 修过的安全问题（例如 busybox）在构建时补上，CI 的镜像扫描会检查。
# 再建一个运行服务的普通账号和它的数据目录。
RUN apk upgrade --no-cache \
 && addgroup -S -g 10001 simpleops-agent \
 && adduser -S -D -H -u 10001 -G simpleops-agent simpleops-agent \
 && install -d -o simpleops-agent -g simpleops-agent /var/lib/simpleops-agent

# simpleops-check 是指向 simpleops-server 的链接：预检和服务是同一个程序。整个目录一起复制，链接才不会变成又一份程序。
COPY --from=build /out/ /usr/bin/
# 使用手册的副本：上不了网时，Agent 回答“这个功能怎么用”读的是它。
COPY docs/manual /usr/share/simpleops-agent/docs/manual
COPY deploy/docker/config.yaml /usr/share/simpleops-agent/configs/config.default.yaml
COPY configs/inventory.default.json /usr/share/simpleops-agent/configs/inventory.default.json
COPY deploy/docker/entrypoint.sh /usr/share/simpleops-agent/entrypoint.sh
COPY LICENSE NOTICE THIRD_PARTY_LICENSES /usr/share/simpleops-agent/

# 用普通账号运行。配置、资源登记、加密的 Key 都在这个数据卷里，换镜像不会丢。
USER simpleops-agent
WORKDIR /usr/share/simpleops-agent
VOLUME /var/lib/simpleops-agent
EXPOSE 18800
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s \
  CMD wget -q -O /dev/null http://127.0.0.1:18800/healthz || wget -q --no-check-certificate -O /dev/null https://127.0.0.1:18800/healthz || exit 1
ENTRYPOINT ["/bin/sh", "/usr/share/simpleops-agent/entrypoint.sh"]

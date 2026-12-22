# SimpleOps Agent 常用命令。在项目根目录执行 make <目标>。
#
#   make test      运行后端测试（需要 PostgreSQL：设置 SIMPLEOPS_TEST_DATABASE_URL，见 internal/storage/storagetest）
#   make lint      后端代码检查（golangci-lint，设置在 backend/.golangci.yml；要先装 golangci-lint，版本见 CI）
#   make prompts-update   改了 backend/internal/prompts 里的提示词后，重新生成提示词快照（见那里的 README.md）
#   make build     打包前端并编译后端（当前系统）：simpleops-server（网页编在里面），预检命令 simpleops-check 是指向它的链接
#   make dev       本机开发：启动 Agent 后端（演示模型）；前端另开终端执行 make web-dev
#   make package   试打 Linux 安装包（tar.gz、rpm、deb）到 dist/，需要先装 GoReleaser
#   make tar VERSION=v1.2.3   不用 GoReleaser 打一个 tar.gz（linux/amd64），内部测试部署用
#
# 知识库平台 SimpleOps Knowledge 在自己的仓库（zed123-hub/simpleops-knowledge）里开发。

.PHONY: test lint prompts-update build backend web web-dev dev package tar clean

test:
	cd backend && go vet ./... && go test ./...

lint:
	cd backend && golangci-lint run ./...

# 发布用的编译选项（.goreleaser.yaml、Dockerfile 里写的一样）：
# timetzdata 把时区数据编进程序；nomsgpack 不带 Gin 的 MessagePack 编解码（没有接口用它），程序小 6 MB。
RELEASE_TAGS = timetzdata,nomsgpack

# 提示词快照在用到提示词的各个包的 testdata/prompt-golden/ 下。只有这些包认 -update-prompts 参数，所以按包列出来。
# chat 包的附件快照要连数据库才会跑，和 make test 一样要设 SIMPLEOPS_TEST_DATABASE_URL。
PROMPT_PKGS = ./internal/agent/... ./internal/chat ./internal/devwork ./internal/incident ./internal/skill ./internal/task ./internal/vision

prompts-update:
	cd backend && go test -count=1 $(PROMPT_PKGS) -update-prompts && go test -count=1 ./internal/prompts $(PROMPT_PKGS)

backend:
	cd backend && go build -tags $(RELEASE_TAGS) -o ../bin/simpleops-server ./cmd/simpleops-server
	ln -sfn simpleops-server bin/simpleops-check

# 打包前端，再复制到后端：frontend/dist → internal/webui（编进 simpleops-server）。占位文件 .gitkeep 留着。
web:
	cd frontend && npm ci --no-audit --no-fund && npm run build
	find backend/internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
	cp -r frontend/dist/. backend/internal/webui/dist/

build: web backend

# 本机开发：需要先 cp configs/config.example.yaml configs/config.yaml，
# 并 cp configs/inventory.example.json configs/inventory.json（按实际情况修改），
# 再准备一个 PostgreSQL（15 以上），连接串写进环境变量 SIMPLEOPS_DATABASE_URL（或第一次打开网页时在“连接数据库”页填）。
dev: backend
	./bin/simpleops-server -config configs/config.yaml

web-dev:
	cd frontend && npm run dev

# 试打安装包（tar.gz、rpm、deb，amd64 和 arm64），不发布。需要先装 GoReleaser：https://goreleaser.com/install/
# 正式发布不在本机打：推一个 v1.2.3 这样的标签，由 .github/workflows/release.yml 构建并挂到 GitHub Releases。
package:
	goreleaser release --snapshot --clean --skip=publish
	@echo "安装包在 dist/ 下"

# tar.gz 的内容和 GoReleaser 打出来的一样（程序在最上层，deploy/install.sh 认这个位置）。
VERSION ?= dev
GOFLAGS_TAR = -trimpath -tags $(RELEASE_TAGS)
MOD = github.com/zed123-hub/simpleops-agent/internal
tar: web
	rm -rf dist/tar && mkdir -p dist/tar/simpleops-agent-linux-amd64
	cd backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS_TAR) -ldflags "-s -w -X $(MOD)/app.Version=$(VERSION)" \
		-o ../dist/tar/simpleops-agent-linux-amd64/simpleops-server ./cmd/simpleops-server
	A=dist/tar/simpleops-agent-linux-amd64; mkdir -p $$A/deploy $$A/docs $$A/configs \
		&& cp -r deploy/*.sh deploy/*.service deploy/docker deploy/packaging $$A/deploy/ \
		&& cp -r docs/manual $$A/docs/ \
		&& cp configs/config.default.yaml configs/inventory.default.json configs/inventory.full-example.json $$A/configs/ \
		&& cp LICENSE NOTICE THIRD_PARTY_LICENSES README.md README.zh-CN.md CHANGELOG.md $$A/
	cd dist/tar && tar czf simpleops-agent-linux-amd64.tar.gz simpleops-agent-linux-amd64 && sha256sum *.tar.gz
	@echo "安装包在 dist/tar/ 下"

clean:
	rm -rf bin dist frontend/dist
	find backend/internal/webui/dist -mindepth 1 ! -name .gitkeep -delete

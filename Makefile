# SimpleOps Agent 常用命令。在项目根目录执行 make <目标>。
#
#   make test      运行后端测试（需要 PostgreSQL + pgvector：设置 SIMPLEOPS_TEST_DATABASE_URL，见 internal/storage/storagetest）
#   make build     打包前端并编译后端（当前系统）：simpleops-server（Agent）和 simpleops-knowledge（知识库平台），各带各的网页
#   make dev       本机开发：启动 Agent 后端（演示模型）；前端另开终端执行 make web-dev
#   make dev-knowledge  本机开发：启动知识库平台后端；前端另开终端执行 make web-dev-knowledge
#   make package   试打 Linux 安装包（tar.gz、rpm、deb）到 dist/，需要先装 GoReleaser
#   make tar VERSION=v1.2.3   不用 GoReleaser 打两个 tar.gz（linux/amd64）：Agent 和知识库平台，内部测试部署用

.PHONY: test build backend web web-dev web-dev-knowledge dev dev-knowledge package tar clean

test:
	cd backend && go vet ./... && go test ./...

backend:
	cd backend && go build -o ../bin/simpleops-server ./cmd/simpleops-server && go build -o ../bin/simpleops-check ./cmd/simpleops-check \
		&& go build -o ../bin/simpleops-knowledge ./cmd/simpleops-knowledge

# 打包前端（Agent 和知识库平台两套网页），再复制到后端：frontend/dist → internal/webui（simpleops-server），
# frontend/dist-knowledge → internal/kbwebui（simpleops-knowledge）。占位文件 .gitkeep 留着。
web:
	cd frontend && npm ci --no-audit --no-fund && npm run build
	find backend/internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
	cp -r frontend/dist/. backend/internal/webui/dist/
	find backend/internal/kbwebui/dist -mindepth 1 ! -name .gitkeep -delete
	cp -r frontend/dist-knowledge/. backend/internal/kbwebui/dist/

build: web backend

# 本机开发：需要先 cp configs/config.example.yaml configs/config.yaml，
# 并 cp configs/inventory.example.json configs/inventory.json（按实际情况修改），
# 再准备一个装了 pgvector 的 PostgreSQL，连接串写进环境变量 SIMPLEOPS_DATABASE_URL（或配置里的 database.url）。
dev: backend
	./bin/simpleops-server -config configs/config.yaml

web-dev:
	cd frontend && npm run dev

# 知识库平台：cp configs/knowledge.example.yaml configs/knowledge.yaml（按实际修改），PostgreSQL 要装 pgvector。
dev-knowledge: backend
	./bin/simpleops-knowledge -config configs/knowledge.yaml

web-dev-knowledge:
	cd frontend && npm run dev:knowledge

# 试打安装包（tar.gz、rpm、deb，amd64 和 arm64），不发布。需要先装 GoReleaser：https://goreleaser.com/install/
# 正式发布不在本机打：推一个 v1.2.3 这样的标签，由 .github/workflows/release.yml 构建并挂到 GitHub Releases。
package:
	goreleaser release --snapshot --clean --skip=publish
	@echo "安装包在 dist/ 下"

# 两个 tar.gz 的内容和 GoReleaser 打出来的一样（程序在最上层，deploy/install.sh 认这个位置）。
VERSION ?= dev
GOFLAGS_TAR = -trimpath -tags timetzdata
MOD = github.com/zed123-hub/simpleops-agent/internal
tar: web
	rm -rf dist/tar && mkdir -p dist/tar/simpleops-agent-linux-amd64 dist/tar/simpleops-knowledge-linux-amd64
	cd backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS_TAR) -ldflags "-s -w -X $(MOD)/app.Version=$(VERSION)" \
		-o ../dist/tar/simpleops-agent-linux-amd64/simpleops-server ./cmd/simpleops-server
	cd backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS_TAR) -ldflags "-s -w -X $(MOD)/app.Version=$(VERSION)" \
		-o ../dist/tar/simpleops-agent-linux-amd64/simpleops-check ./cmd/simpleops-check
	cd backend && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS_TAR) -ldflags "-s -w -X $(MOD)/kbapp.Version=$(VERSION)" \
		-o ../dist/tar/simpleops-knowledge-linux-amd64/simpleops-knowledge ./cmd/simpleops-knowledge
	A=dist/tar/simpleops-agent-linux-amd64; mkdir -p $$A/deploy $$A/docs $$A/configs \
		&& cp -r deploy/*.sh deploy/*.service deploy/docker deploy/packaging $$A/deploy/ \
		&& cp -r docs/manual $$A/docs/ \
		&& cp configs/config.default.yaml configs/inventory.default.json configs/inventory.full-example.json $$A/configs/ \
		&& cp LICENSE NOTICE THIRD_PARTY_LICENSES README.md CHANGELOG.md $$A/
	K=dist/tar/simpleops-knowledge-linux-amd64; mkdir -p $$K/configs \
		&& cp -r deploy/knowledge $$K/deploy \
		&& cp configs/knowledge.default.yaml $$K/configs/ \
		&& cp LICENSE NOTICE THIRD_PARTY_LICENSES README.md CHANGELOG.md $$K/
	cd dist/tar && tar czf simpleops-agent-linux-amd64.tar.gz simpleops-agent-linux-amd64 \
		&& tar czf simpleops-knowledge-linux-amd64.tar.gz simpleops-knowledge-linux-amd64 && sha256sum *.tar.gz
	@echo "两个安装包在 dist/tar/ 下"

clean:
	rm -rf bin dist frontend/dist frontend/dist-knowledge
	find backend/internal/kbwebui/dist -mindepth 1 ! -name .gitkeep -delete
	find backend/internal/webui/dist -mindepth 1 ! -name .gitkeep -delete

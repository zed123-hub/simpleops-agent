# SimpleOps Agent 常用命令。在项目根目录执行 make <目标>。
#
#   make test      运行后端测试（需要 PostgreSQL + pgvector：设置 SIMPLEOPS_TEST_DATABASE_URL，见 internal/storage/storagetest）
#   make build     打包前端并编译后端（当前系统），网页编进 simpleops-server
#   make dev       本机开发：启动后端（演示模型）；前端另开终端执行 make web-dev
#   make package   试打 Linux 安装包（tar.gz、rpm、deb）到 dist/，需要先装 GoReleaser

.PHONY: test build backend web web-dev dev package clean

test:
	cd backend && go vet ./... && go test ./...

backend:
	cd backend && go build -o ../bin/simpleops-server ./cmd/simpleops-server && go build -o ../bin/simpleops-check ./cmd/simpleops-check

# 打包前端，再复制一份到后端的 webui 包里：之后编译出来的 simpleops-server 自带网页（占位文件 .gitkeep 留着）。
web:
	cd frontend && npm ci && npm run build
	find backend/internal/webui/dist -mindepth 1 ! -name .gitkeep -delete
	cp -r frontend/dist/. backend/internal/webui/dist/

build: web backend

# 本机开发：需要先 cp configs/config.example.yaml configs/config.yaml，
# 并 cp configs/inventory.example.json configs/inventory.json（按实际情况修改），
# 再准备一个装了 pgvector 的 PostgreSQL，连接串写进环境变量 SIMPLEOPS_DATABASE_URL（或配置里的 database.url）。
dev: backend
	./bin/simpleops-server -config configs/config.yaml

web-dev:
	cd frontend && npm run dev

# 试打安装包（tar.gz、rpm、deb，amd64 和 arm64），不发布。需要先装 GoReleaser：https://goreleaser.com/install/
# 正式发布不在本机打：推一个 v1.2.3 这样的标签，由 .github/workflows/release.yml 构建并挂到 GitHub Releases。
package:
	goreleaser release --snapshot --clean --skip=publish
	@echo "安装包在 dist/ 下"

clean:
	rm -rf bin dist frontend/dist
	find backend/internal/webui/dist -mindepth 1 ! -name .gitkeep -delete

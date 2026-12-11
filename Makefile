# GoePay 开发常用命令。`make help` 查看全部目标。

GO      ?= go
BIN     ?= bin/goepay
COMPOSE ?= docker compose -f deploy/docker-compose.dev.yml
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GOFILES := cmd internal migrations
# IP 归属地离线库（ip2region，Apache-2.0 OR MIT）：make ipdb 下载到 IPDB_DIR，可用 IPDB_BASE 指向镜像或固定版本
IPDB_DIR  ?= data
IPDB_BASE ?= https://raw.githubusercontent.com/lionsoul2014/ip2region/master/data

.DEFAULT_GOAL := help
.PHONY: help web all build test test-race lint fmt migrate run worker dev-up dev-down tidy ipdb licenses web-test

help: ## 显示帮助
	@grep -hE '^[a-zA-Z_-]+:.*## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*## "} {printf "  %-10s %s\n", $$1, $$2}'

web: ## 构建管理后台与商户中心前端（输出到 internal/webui/dist，由 build 内嵌）
	pnpm -C web install --frozen-lockfile
	pnpm -C web build

all: web build ## 构建前端并编译完整二进制

build: ## 编译单一二进制到 bin/goepay（未执行 make web 时前端为占位页）
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o $(BIN) ./cmd/goepay

test: ## 运行全部测试（需要 make dev-up 启动的 PostgreSQL；数据库不可达时相关测试会跳过）
	$(GO) test ./...

test-race: ## 带竞态检测运行全部测试
	$(GO) test -race ./...

lint: ## 格式检查 + go vet
	@out="$$(gofmt -l $(GOFILES))"; if [ -n "$$out" ]; then echo "以下文件需要 gofmt："; echo "$$out"; exit 1; fi
	$(GO) vet ./...

fmt: ## 格式化 Go 代码
	gofmt -w $(GOFILES)

migrate: ## 执行数据库迁移
	$(GO) run ./cmd/goepay migrate

run: ## 本地启动（HTTP + 后台任务同进程）
	$(GO) run ./cmd/goepay server --with-worker

worker: ## 单独启动后台任务进程
	$(GO) run ./cmd/goepay worker

dev-up: ## 启动本地依赖（PostgreSQL、Redis，仅绑定 127.0.0.1）
	$(COMPOSE) up -d --wait

dev-down: ## 停止本地依赖（保留数据卷）
	$(COMPOSE) down

licenses: ## 重新生成 THIRD_PARTY_LICENSES.md（需要已执行 pnpm -C web install；新增 / 升级依赖后运行并提交）
	scripts/gen-third-party-licenses.sh

web-test: ## 运行前端单元测试（vitest）
	pnpm -C web test

tidy: ## 整理 go.mod（-e：模块缓存不完整或离线时不中断）
	$(GO) mod tidy -e

ipdb: ## 下载 ip2region 的 IPv4 / IPv6 离线库到 data/（订单省份与地区统计用，约 50 MB）
	@mkdir -p $(IPDB_DIR)
	@for f in ip2region_v4.xdb ip2region_v6.xdb; do \
		echo "下载 $$f ..."; \
		curl -fSL --retry 3 -o "$(IPDB_DIR)/$$f.part" "$(IPDB_BASE)/$$f" || exit 1; \
		size=$$(wc -c < "$(IPDB_DIR)/$$f.part"); \
		if [ "$$size" -lt 1048576 ]; then echo "$$f 大小异常（$$size 字节），未替换现有文件"; exit 1; fi; \
		mv -f "$(IPDB_DIR)/$$f.part" "$(IPDB_DIR)/$$f"; \
	done
	@echo "完成：$(IPDB_DIR)/ip2region_v4.xdb、$(IPDB_DIR)/ip2region_v6.xdb（重启服务后生效）"

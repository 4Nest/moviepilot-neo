SHELL := /bin/zsh
APP_NAME := mp-neo
MODULE := github.com/4Nest/moviepilot-neo-go
VERSION ?= v2.0.0-go
BUILD_SHA := $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w \
	-X '$(MODULE)/internal/config.AppVersion=$(VERSION)' \
	-X '$(MODULE)/internal/config.BuildSHA=$(BUILD_SHA)' \
	-X '$(MODULE)/internal/config.BuildTime=$(BUILD_TIME)'

.PHONY: all build build-all build-linux build-plugins build-plugins-linux test test-sdk test-arch test-race clean web-build unraid-hot unraid-hot-plugins unraid-hot-full

UNRAID_HOST ?= unraid
UNRAID_CONTAINER ?= moviepilot-neo
UNRAID_CONFIG_DIR ?= /mnt/user/appdata/moviepilot-neo/config

all: build

build-all: build build-plugins

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(APP_NAME) ./cmd/mp-neo

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(APP_NAME)-linux-amd64 ./cmd/mp-neo

build-plugins:
	@mkdir -p bin/plugins/EmbyUserManager bin/plugins/SeedCleaner
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/plugins/EmbyUserManager/embyusermanager ./plugins/embyusermanager
	cp plugins/embyusermanager/manifest.yaml bin/plugins/EmbyUserManager/
	@if [ -d plugins/embyusermanager/ui/dist ]; then mkdir -p bin/plugins/EmbyUserManager/ui && cp -R plugins/embyusermanager/ui/dist bin/plugins/EmbyUserManager/ui/; fi
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/plugins/SeedCleaner/seedcleaner ./plugins/seedcleaner
	cp plugins/seedcleaner/manifest.yaml bin/plugins/SeedCleaner/
	@if [ -d plugins/seedcleaner/ui/dist ]; then mkdir -p bin/plugins/SeedCleaner/ui && cp -R plugins/seedcleaner/ui/dist bin/plugins/SeedCleaner/ui/; fi

build-plugins-linux:
	@mkdir -p bin/plugins-linux-amd64/EmbyUserManager bin/plugins-linux-amd64/SeedCleaner
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o bin/plugins-linux-amd64/EmbyUserManager/embyusermanager ./plugins/embyusermanager
	cp plugins/embyusermanager/manifest.yaml bin/plugins-linux-amd64/EmbyUserManager/
	@if [ -d plugins/embyusermanager/ui/dist ]; then mkdir -p bin/plugins-linux-amd64/EmbyUserManager/ui && cp -R plugins/embyusermanager/ui/dist bin/plugins-linux-amd64/EmbyUserManager/ui/; fi
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o bin/plugins-linux-amd64/SeedCleaner/seedcleaner ./plugins/seedcleaner
	cp plugins/seedcleaner/manifest.yaml bin/plugins-linux-amd64/SeedCleaner/
	@if [ -d plugins/seedcleaner/ui/dist ]; then mkdir -p bin/plugins-linux-amd64/SeedCleaner/ui && cp -R plugins/seedcleaner/ui/dist bin/plugins-linux-amd64/SeedCleaner/ui/; fi

test-sdk:
	cd pkg/pluginsdk && CGO_ENABLED=0 go test -race -count=1 ./...

test: test-sdk
	CGO_ENABLED=0 go test ./internal/... ./cmd/...

test-arch:
	CGO_ENABLED=0 go test -v ./internal -run TestArchitecture

test-race: test-sdk
	CGO_ENABLED=0 go test -race ./internal/... ./cmd/mp-neo/...

web-build:
	cd web && pnpm install --frozen-lockfile && pnpm build

unraid-hot:
	@if [ ! -f web/dist/index.html ] || [ -n "$$(find web/src -newer web/dist/index.html -print -quit 2>/dev/null)" ]; then \
		echo "[unraid-hot] 检测到前端变更或缺少 dist，先构建 web/dist..."; \
		cd web && pnpm build; \
	fi
	$(MAKE) build-linux
	@echo "[unraid-hot] 正在流式推送 bin/$(APP_NAME)-linux-amd64 至 $(UNRAID_HOST):$(UNRAID_CONTAINER)..."
	@gzip -1 -c bin/$(APP_NAME)-linux-amd64 | ssh $(UNRAID_HOST) 'set -e; gzip -dc > /tmp/mp-neo-hot.bin && chmod 755 /tmp/mp-neo-hot.bin && docker cp /tmp/mp-neo-hot.bin $(UNRAID_CONTAINER):/app/mp-neo && rm -f /tmp/mp-neo-hot.bin && docker restart $(UNRAID_CONTAINER) >/dev/null'
	@echo "[unraid-hot] 容器已重启，等待服务就绪..."
	@for i in $$(seq 1 20); do \
		if ssh $(UNRAID_HOST) "curl -sf http://127.0.0.1:4500/api/v1/system/version >/dev/null 2>&1 || curl -sf http://127.0.0.1:4500/healthz >/dev/null 2>&1"; then \
			echo "[unraid-hot] 服务就绪（耗时 $${i}s）"; \
			exit 0; \
		fi; \
		sleep 1; \
	done; \
	ssh $(UNRAID_HOST) "docker ps --filter name=$(UNRAID_CONTAINER) --format '{{.Names}} {{.Status}}'"

unraid-hot-plugins: build-plugins-linux
	@echo "[unraid-hot-plugins] 正在同步内置插件至 $(UNRAID_HOST):$(UNRAID_CONFIG_DIR)/plugins/..."
	@tar -C bin/plugins-linux-amd64 -cf - . | ssh $(UNRAID_HOST) 'set -e; tar -C $(UNRAID_CONFIG_DIR)/plugins -xf - && chown -R 99:100 $(UNRAID_CONFIG_DIR)/plugins/EmbyUserManager $(UNRAID_CONFIG_DIR)/plugins/SeedCleaner 2>/dev/null || true'
	@ssh $(UNRAID_HOST) 'docker restart $(UNRAID_CONTAINER) >/dev/null'
	@echo "[unraid-hot-plugins] 插件已同步并重启 $(UNRAID_CONTAINER)"

unraid-hot-full:
	cd web && pnpm build
	cd plugins/embyusermanager/ui && npm run build
	cd plugins/seedcleaner/ui && npm run build
	$(MAKE) unraid-hot-plugins
	$(MAKE) unraid-hot

clean:
	rm -rf bin/

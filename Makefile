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

.PHONY: all build build-all build-linux build-plugins build-plugins-linux test test-sdk test-arch test-race clean web-build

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

clean:
	rm -rf bin/

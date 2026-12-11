# syntax=docker/dockerfile:1.7

# ==================== Stage 1: 前端构建（存在 web/package.json 时自动编译 React 19 SPA） ====================
FROM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/ ./
RUN if [ -f package.json ]; then \
      corepack enable && pnpm install --frozen-lockfile && pnpm build; \
    else \
      mkdir -p dist; \
    fi

# ==================== Stage 2: 纯 Go 无 CGO 单静态二进制构建 ====================
FROM golang:1.27-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
COPY pkg/pluginsdk/go.mod pkg/pluginsdk/go.sum ./pkg/pluginsdk/
RUN go mod download
COPY . .
COPY --from=web-builder /src/web/dist ./web/dist

ARG VERSION=v2.0.0-go
ARG BUILD_SHA=docker
ARG BUILD_TIME=unknown
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X 'github.com/4Nest/moviepilot-neo-go/internal/config.AppVersion=${VERSION}' -X 'github.com/4Nest/moviepilot-neo-go/internal/config.BuildSHA=${BUILD_SHA}' -X 'github.com/4Nest/moviepilot-neo-go/internal/config.BuildTime=${BUILD_TIME}'" \
    -o /out/mp-neo ./cmd/mp-neo \
    && mkdir -p /out/plugins-builtin/EmbyUserManager /out/plugins-builtin/SeedCleaner \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/plugins-builtin/EmbyUserManager/embyusermanager ./plugins/embyusermanager \
    && cp plugins/embyusermanager/manifest.yaml /out/plugins-builtin/EmbyUserManager/ \
    && (test -d plugins/embyusermanager/ui/dist && mkdir -p /out/plugins-builtin/EmbyUserManager/ui && cp -R plugins/embyusermanager/ui/dist /out/plugins-builtin/EmbyUserManager/ui/ || true) \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/plugins-builtin/SeedCleaner/seedcleaner ./plugins/seedcleaner \
    && cp plugins/seedcleaner/manifest.yaml /out/plugins-builtin/SeedCleaner/ \
    && (test -d plugins/seedcleaner/ui/dist && mkdir -p /out/plugins-builtin/SeedCleaner/ui && cp -R plugins/seedcleaner/ui/dist /out/plugins-builtin/SeedCleaner/ui/ || true)

# ==================== Stage 3: Unraid 兼容精简运行镜像 ====================
FROM alpine:3.21

RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    mediainfo \
    ffmpeg \
    su-exec \
    shadow \
    && rm -rf /var/cache/apk/*

ENV TZ=Asia/Shanghai \
    PUID=0 \
    PGID=0 \
    UMASK=022 \
    HOST=0.0.0.0 \
    PORT=3001 \
    CONFIG_DIR=/config

WORKDIR /app
COPY --from=go-builder /out/mp-neo /app/mp-neo
COPY --from=go-builder /out/plugins-builtin /app/plugins-builtin

# 轻量 Unraid 兼容入口脚本：支持 PUID / PGID / UMASK 权限映射、默认插件包按需初始化与 SIGTERM 信号直传（exec PID 1）
RUN cat <<'EOF' > /entrypoint.sh && chmod +x /entrypoint.sh
#!/bin/sh
set -e

umask "${UMASK:-022}"
mkdir -p "${CONFIG_DIR:-/config}/plugins"

for pdir in /app/plugins-builtin/*; do
    [ -d "$pdir" ] || continue
    pname="$(basename "$pdir")"
    if [ ! -d "${CONFIG_DIR:-/config}/plugins/${pname}" ]; then
        cp -R "$pdir" "${CONFIG_DIR:-/config}/plugins/${pname}"
    fi
done

if [ "${PUID:-0}" != "0" ] || [ "${PGID:-0}" != "0" ]; then
    GROUP_NAME="mpneo"
    USER_NAME="mpneo"
    if ! getent group "${PGID}" >/dev/null 2>&1; then
        addgroup -g "${PGID}" "${GROUP_NAME}"
    else
        GROUP_NAME="$(getent group "${PGID}" | cut -d: -f1)"
    fi
    if ! getent passwd "${PUID}" >/dev/null 2>&1; then
        adduser -D -H -u "${PUID}" -G "${GROUP_NAME}" "${USER_NAME}"
    else
        USER_NAME="$(getent passwd "${PUID}" | cut -d: -f1)"
    fi
    chown -R "${PUID}:${PGID}" "${CONFIG_DIR:-/config}" 2>/dev/null || true
    exec su-exec "${PUID}:${PGID}" /app/mp-neo "$@"
fi

exec /app/mp-neo "$@"
EOF

EXPOSE 3001
VOLUME ["/config"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://127.0.0.1:${PORT:-3001}/healthz >/dev/null 2>&1 || exit 1

ENTRYPOINT ["/entrypoint.sh"]

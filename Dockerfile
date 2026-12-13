# syntax=docker/dockerfile:1.7

# ==================== Stage 1: 前端与内置官方插件 UI 构建 ====================
FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/pnpm-lock.yaml web/pnpm-workspace.yaml ./
RUN corepack enable && corepack prepare pnpm@10.28.2 --activate && pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

# 复用 web/node_modules/vite 构建官方内置插件 ESM（EmbyUserManager / SeedCleaner）
WORKDIR /src
COPY plugins/embyusermanager/ui ./plugins/embyusermanager/ui
COPY plugins/seedcleaner/ui ./plugins/seedcleaner/ui
RUN cd /src/plugins/embyusermanager/ui && npm run build \
 && cd /src/plugins/seedcleaner/ui && npm run build

# ==================== Stage 2: 纯 Go 无 CGO 单静态二进制构建 ====================
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS go-builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src
COPY go.mod go.sum ./
COPY pkg/pluginsdk/go.mod pkg/pluginsdk/go.sum ./pkg/pluginsdk/
RUN go mod download
COPY . .
COPY --from=web-builder /src/web/dist ./web/dist
COPY --from=web-builder /src/plugins/embyusermanager/ui/dist ./plugins/embyusermanager/ui/dist
COPY --from=web-builder /src/plugins/seedcleaner/ui/dist ./plugins/seedcleaner/ui/dist

ARG VERSION=v2.0.0-go
ARG BUILD_SHA=docker
ARG BUILD_TIME=unknown
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags="-s -w -X 'github.com/4Nest/moviepilot-neo-go/internal/config.AppVersion=${VERSION}' -X 'github.com/4Nest/moviepilot-neo-go/internal/config.BuildSHA=${BUILD_SHA}' -X 'github.com/4Nest/moviepilot-neo-go/internal/config.BuildTime=${BUILD_TIME}'" \
    -o /out/mp-neo ./cmd/mp-neo \
    && mkdir -p /out/plugins-builtin/EmbyUserManager /out/plugins-builtin/SeedCleaner \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/plugins-builtin/EmbyUserManager/embyusermanager ./plugins/embyusermanager \
    && cp plugins/embyusermanager/manifest.yaml /out/plugins-builtin/EmbyUserManager/ \
    && mkdir -p /out/plugins-builtin/EmbyUserManager/ui && cp -R plugins/embyusermanager/ui/dist /out/plugins-builtin/EmbyUserManager/ui/ \
    && printf '%s\n' "${VERSION}-${BUILD_SHA}" > /out/plugins-builtin/EmbyUserManager/.builtin-rev \
    && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/plugins-builtin/SeedCleaner/seedcleaner ./plugins/seedcleaner \
    && cp plugins/seedcleaner/manifest.yaml /out/plugins-builtin/SeedCleaner/ \
    && mkdir -p /out/plugins-builtin/SeedCleaner/ui && cp -R plugins/seedcleaner/ui/dist /out/plugins-builtin/SeedCleaner/ui/ \
    && printf '%s\n' "${VERSION}-${BUILD_SHA}" > /out/plugins-builtin/SeedCleaner/.builtin-rev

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
    PORT=3000 \
    CONFIG_DIR=/config \
    GOMEMLIMIT=384MiB \
    GOGC=100

WORKDIR /app
COPY --from=go-builder /out/mp-neo /app/mp-neo
COPY --from=go-builder /out/plugins-builtin /app/plugins-builtin

# Unraid 兼容入口脚本：
# 1. 自动清理旧 Python 模板残留的无效 LD_PRELOAD（如 libjemalloc.so）；
# 2. 兼容老模板 NGINX_PORT（如 Unraid host 模式 NGINX_PORT=4500 / PORT=4501 时优先监听 NGINX_PORT）；
# 3. 内置官方插件按版本自动同步二进制/清单/UI（不覆盖插件数据）；
# 4. 轻量 PUID/PGID 权限修正（避免对数 GB 旧配置缓存全量 chown -R 拖慢启动）与 PID 1 信号直传。
RUN cat <<'EOF' > /entrypoint.sh && chmod +x /entrypoint.sh
#!/bin/sh
set -e

if [ -n "${LD_PRELOAD:-}" ] && [ ! -f "${LD_PRELOAD}" ]; then
    unset LD_PRELOAD
fi

if [ -n "${MP_NEO_PORT:-}" ]; then
    export PORT="${MP_NEO_PORT}"
elif [ -n "${NGINX_PORT:-}" ]; then
    export PORT="${NGINX_PORT}"
elif [ -z "${PORT:-}" ]; then
    export PORT="3000"
fi

umask "${UMASK:-022}"
CFG_DIR="${CONFIG_DIR:-/config}"
mkdir -p "${CFG_DIR}/plugins" "${CFG_DIR}/logs"

for pdir in /app/plugins-builtin/*; do
    [ -d "$pdir" ] || continue
    pname="$(basename "$pdir")"
    dst="${CFG_DIR}/plugins/${pname}"
    src_rev="$(cat "${pdir}/.builtin-rev" 2>/dev/null || echo dev)"
    dst_rev="$(cat "${dst}/.builtin-rev" 2>/dev/null || echo '')"
    if [ ! -d "$dst" ] || [ "$src_rev" != "$dst_rev" ]; then
        mkdir -p "${dst}/ui"
        rm -rf "${dst}/ui/dist"
        cp -R "${pdir}/." "${dst}/"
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
    chown "${PUID}:${PGID}" "${CFG_DIR}" "${CFG_DIR}/plugins" "${CFG_DIR}/logs" 2>/dev/null || true
    for pdir in /app/plugins-builtin/*; do
        [ -d "$pdir" ] || continue
        pname="$(basename "$pdir")"
        chown -R "${PUID}:${PGID}" "${CFG_DIR}/plugins/${pname}" 2>/dev/null || true
    done
    exec su-exec "${PUID}:${PGID}" /app/mp-neo "$@"
fi

exec /app/mp-neo "$@"
EOF

EXPOSE 3000
VOLUME ["/config"]

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD sh -c 'P="${MP_NEO_PORT:-${NGINX_PORT:-${PORT:-3000}}}"; wget -qO- "http://127.0.0.1:${P}/healthz" >/dev/null 2>&1' || exit 1

ENTRYPOINT ["/entrypoint.sh"]

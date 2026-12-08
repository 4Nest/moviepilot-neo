FROM python:3.12.13-slim-bookworm AS base


# 准备软件包
FROM base AS prepare_package

ENV LANG="C.UTF-8" \
    TZ="Asia/Shanghai" \
    HOME="/moviepilot" \
    CONFIG_DIR="/config" \
    TERM="xterm" \
    DISPLAY=:987 \
    PUID=0 \
    PGID=0 \
    UMASK=000 \
    VENV_PATH="/opt/venv"

ENV PATH="${VENV_PATH}/bin:${PATH}"

RUN apt-get update && apt-get install -y --no-install-recommends \
    nginx \
    gettext-base \
    locales \
    procps \
    gosu \
    bash \
    ca-certificates \
    curl \
    wget \
    git \
    gh \
    busybox \
    tini \
    cron \
    jq \
    ripgrep \
    less \
    unzip \
    fuse3 \
    rsync \
    openssh-client \
    sshpass \
    iproute2 \
    netcat-openbsd \
    lsof \
    nano \
    unar \
    mediainfo \
    libatomic1 \
    libjemalloc2 \
    && dpkg-reconfigure --frontend noninteractive tzdata \
    && curl https://rclone.org/install.sh | bash \
    && ln -s /usr/lib/*-linux-gnu/libjemalloc.so.2 /usr/local/lib/libjemalloc.so \
    && apt-get autoremove -y \
    && apt-get clean \
    && rm -rf \
    /tmp/* \
    /var/lib/apt/lists/* \
    /var/tmp/*


# 准备 python 环境
FROM base AS prepare_venv

# 设置环境变量
ENV LANG="C.UTF-8" \
    TZ="Asia/Shanghai" \
    VENV_PATH="/opt/venv"

ENV PATH="${VENV_PATH}/bin:${PATH}"

# 安装系统构建依赖
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential \
    curl \
    busybox \
    jq \
    wget

# 安装 Python 构建依赖并创建虚拟环境
WORKDIR /app
COPY requirements.in requirements.in
COPY scripts/uv-pip-compat.sh /usr/local/bin/uv-pip-compat
RUN python3 -m venv ${VENV_PATH} \
    && env UV_INSTALL_DIR=/usr/local/bin sh -c "$(curl -LsSf https://astral.sh/uv/install.sh)" \
    && chmod +x /usr/local/bin/uv-pip-compat \
    && ln -sf /usr/local/bin/uv ${VENV_PATH}/bin/uv \
    && ln -sf /usr/local/bin/uv-pip-compat ${VENV_PATH}/bin/pip \
    && ln -sf /usr/local/bin/uv-pip-compat ${VENV_PATH}/bin/pip3 \
    && ln -sf /usr/local/bin/uv-pip-compat ${VENV_PATH}/bin/pip3.12 \
    && ln -sf /usr/local/bin/uv-pip-compat ${VENV_PATH}/bin/pip-compile \
    && ln -sf /usr/local/bin/uv-pip-compat ${VENV_PATH}/bin/pip-sync \
    && mkdir -p /tmp/wheels \
    && ARCH=$(uname -m) \
    && if [ "${ARCH}" = "aarch64" ] || [ "${ARCH}" = "arm64" ]; then \
         WHEEL_ARCH="aarch64"; \
       else \
         WHEEL_ARCH="x86_64"; \
       fi \
    && RUST_VERSION="0.2.9+neo.10" \
    && RUST_TAG="v${RUST_VERSION}" \
    && RUST_VERSION_ENCODED=$(printf '%s' "${RUST_VERSION}" | sed 's/+/%2B/g') \
    && RUST_FALLBACK_NAME="moviepilot_rust-${RUST_VERSION}-cp311-abi3-manylinux2014_${WHEEL_ARCH}.manylinux_2_17_${WHEEL_ARCH}.whl" \
    && RUST_FALLBACK_URL="https://github.com/4Nest/MoviePilot-Rust/releases/download/v${RUST_VERSION_ENCODED}/moviepilot_rust-${RUST_VERSION_ENCODED}-cp311-abi3-manylinux2014_${WHEEL_ARCH}.manylinux_2_17_${WHEEL_ARCH}.whl" \
    && RUST_ASSET_NAME="" \
    && RUST_ASSET_URL="" \
    && if RUST_RELEASE_JSON=$(curl -fsSL "https://api.github.com/repos/4Nest/MoviePilot-Rust/releases/tags/${RUST_TAG}"); then \
         RUST_ASSET_NAME=$(printf '%s' "${RUST_RELEASE_JSON}" | jq -r --arg arch "${WHEEL_ARCH}" '.assets[] | select(.name | test("cp311.*manylinux_2_17_" + $arch)) | .name' | head -n 1); \
         RUST_ASSET_URL=$(printf '%s' "${RUST_RELEASE_JSON}" | jq -r --arg arch "${WHEEL_ARCH}" '.assets[] | select(.name | test("cp311.*manylinux_2_17_" + $arch)) | .url' | head -n 1); \
       fi \
    && if [ -n "${RUST_ASSET_NAME}" ] && [ "${RUST_ASSET_NAME}" != "null" ] && [ -n "${RUST_ASSET_URL}" ] && [ "${RUST_ASSET_URL}" != "null" ]; then \
         curl -fsSL --retry 6 --retry-delay 5 --retry-all-errors -H "Accept: application/octet-stream" "${RUST_ASSET_URL}" -o "/tmp/wheels/${RUST_ASSET_NAME}" \
         || curl -fsSL --retry 6 --retry-delay 5 --retry-all-errors "${RUST_FALLBACK_URL}" -o "/tmp/wheels/${RUST_FALLBACK_NAME}"; \
       else \
         curl -fsSL --retry 6 --retry-delay 5 --retry-all-errors "${RUST_FALLBACK_URL}" -o "/tmp/wheels/${RUST_FALLBACK_NAME}"; \
       fi \
    && sed 's|^--find-links .*|--find-links /tmp/wheels|' requirements.in > /tmp/requirements-local.in \
    && pip-compile --emit-find-links /tmp/requirements-local.in -o requirements.txt \
    && pip install -r requirements.txt \
    && rm -rf /tmp/wheels /tmp/requirements-local.in \
    && python -c 'import moviepilot_rust as m; assert m.BT_PT_RECOGNITION_REVISION >= 8, "missing Neo subtitle recognition fixes"'

# 下载准备代码
FROM prepare_package AS prepare_code

WORKDIR /app

COPY . .
# 前端构建使用 commit SHA 命名的不可变 Release 资产，防止同版本 dist.zip 重建竞态。
ARG FRONTEND_REPO=4Nest/moviepilot-neo-frontend
ARG FRONTEND_DIST_ASSET=dist.zip
ARG FRONTEND_DIST_TAG=unknown
RUN echo "frontend dist tag: ${FRONTEND_DIST_TAG}" \
    && FRONTEND_VERSION=$(sed -n "s/^FRONTEND_VERSION\s*=\s*'\([^']*\)'/\1/p" /app/version.py) \
    && ASSET_API_URL=$(curl -fsSL "https://api.github.com/repos/${FRONTEND_REPO}/releases/tags/${FRONTEND_VERSION}" | jq -r --arg name "${FRONTEND_DIST_ASSET}" '.assets[] | select(.name == $name) | .url' | head -n 1) \
    && if [ -n "${ASSET_API_URL}" ] && [ "${ASSET_API_URL}" != "null" ]; then \
         curl -fsSL --retry 6 --retry-delay 5 --retry-all-errors -H "Accept: application/octet-stream" "${ASSET_API_URL}" -o /tmp/frontend-dist.zip; \
       else \
         curl -fsSL --retry 12 --retry-delay 10 --retry-all-errors "https://github.com/${FRONTEND_REPO}/releases/download/${FRONTEND_VERSION}/${FRONTEND_DIST_ASSET}" -o /tmp/frontend-dist.zip; \
       fi \
    && busybox unzip -d / /tmp/frontend-dist.zip \
    && rm -f /tmp/frontend-dist.zip \
    && mv /dist /public \
    && curl -sL "https://github.com/jxxghp/MoviePilot-Plugins/archive/refs/heads/main.zip" | busybox unzip -d /tmp - \
    && mv -f /tmp/MoviePilot-Plugins-main/plugins.v2/* /app/app/plugins/ \
    && cat /tmp/MoviePilot-Plugins-main/package.json | jq -r 'to_entries[] | select(.value.v2 == true) | .key' | awk '{print tolower($0)}' | \
    while read -r i; do if [ ! -d "/app/app/plugins/$i" ]; then mv "/tmp/MoviePilot-Plugins-main/plugins/$i" "/app/app/plugins/"; else echo "跳过 $i"; fi; done \
    && curl -sL "https://raw.githubusercontent.com/jxxghp/MoviePilot-Resources/main/resources.v2/user.sites.v2.bin" -o /app/app/helper/user.sites.v2.bin \
    && python_ver=$(python3 -c 'import sys; print(f"cpython-{sys.version_info.major}{sys.version_info.minor}")') \
    && ARCH=$(uname -m) \
    && if [ "$ARCH" = "aarch64" ]; then SUFFIX="aarch64-linux-gnu"; else SUFFIX="x86_64-linux-gnu"; fi \
    && curl -sL "https://raw.githubusercontent.com/jxxghp/MoviePilot-Resources/main/resources.v2/sites.${python_ver}-${SUFFIX}.so" -o "/app/app/helper/sites.${python_ver}-${SUFFIX}.so"

# final 阶段: 安装运行时依赖和配置最终镜像
FROM prepare_package AS final

ARG BACKEND_BUILD_SHA=unknown
ARG FRONTEND_BUILD_SHA=unknown
ARG BUILD_CHANNEL=unknown
ARG BUILD_TIME=unknown
ENV LD_PRELOAD="/usr/local/lib/libjemalloc.so" \
    MOVIEPILOT_DOCKER_KEEPALIVE_ON_FAILURE="true" \
    MOVIEPILOT_BACKEND_BUILD_SHA="${BACKEND_BUILD_SHA}" \
    MOVIEPILOT_FRONTEND_BUILD_SHA="${FRONTEND_BUILD_SHA}" \
    MOVIEPILOT_BUILD_CHANNEL="${BUILD_CHANNEL}" \
    MOVIEPILOT_BUILD_TIME="${BUILD_TIME}"

# 引入支持 amr 编码的静态 ffmpeg
COPY --from=mwader/static-ffmpeg:8.1.1 /ffmpeg /usr/local/bin/
COPY --from=mwader/static-ffmpeg:8.1.1 /ffprobe /usr/local/bin/

# python 环境
COPY --from=prepare_venv --chmod=777 ${VENV_PATH} ${VENV_PATH}
COPY --from=prepare_venv /usr/local/bin/uv /usr/local/bin/uv
COPY --from=prepare_venv /usr/local/bin/uv-pip-compat /usr/local/bin/uv-pip-compat

# 浏览器运行依赖
RUN playwright install-deps chromium \
    && apt-get autoremove -y \
    && apt-get clean \
    && rm -rf \
    /tmp/* \
    /var/lib/apt/lists/* \
    /var/tmp/*

# 准备运行代码
WORKDIR /app

COPY --from=prepare_code /app /app
COPY --from=prepare_code /public /public

RUN cp -f /app/docker/nginx.common.conf /etc/nginx/common.conf \
    && cp -f /app/docker/nginx.template.conf /etc/nginx/nginx.template.conf \
    && cp -f /app/docker/update.sh /usr/local/bin/mp_update.sh \
    && cp -f /app/docker/entrypoint.sh /entrypoint.sh \
    && cp -f /app/docker/docker_http_proxy.conf /etc/nginx/docker_http_proxy.conf \
    && printf '%s\n' '#!/usr/bin/env bash' 'set -euo pipefail' 'cd /app' 'exec "${VENV_PATH:-/opt/venv}/bin/python3" -m app.cli "$@"' > /usr/local/bin/moviepilot \
    && chmod +x /entrypoint.sh /usr/local/bin/mp_update.sh /usr/local/bin/moviepilot \
    && mkdir -p ${HOME} \
    && groupadd -r moviepilot -g 918 \
    && useradd -r moviepilot -g moviepilot -d ${HOME} -s /bin/bash -u 918 \
    && python_ver=$(python3 -V | awk '{print $2}') \
    && echo "/app/" > ${VENV_PATH}/lib/python${python_ver%.*}/site-packages/app.pth \
    && echo 'fs.inotify.max_user_watches=5242880' >> /etc/sysctl.conf \
    && echo 'fs.inotify.max_user_instances=5242880' >> /etc/sysctl.conf \
    && echo "zh_CN.UTF-8 UTF-8" >> /etc/locale.gen \
    && locale-gen zh_CN.UTF-8

EXPOSE 3000
VOLUME [ "${CONFIG_DIR}" ]
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 CMD curl -fsS "http://127.0.0.1:${PORT:-3001}/api/v1/system/global?token=moviepilot" >/dev/null || exit 1
ENTRYPOINT [ "/usr/bin/tini", "-g", "--", "/entrypoint.sh" ]

from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]
WORKFLOW = ROOT / ".github/workflows/build-custom.yml"
DOCKERFILE = ROOT / "docker/Dockerfile"


def test_neo_image_waits_for_commit_pinned_frontend_asset() -> None:
    """NEO 镜像必须等待并绑定前端 beta 当前提交的不可变资产。"""
    workflow = WORKFLOW.read_text(encoding="utf-8")

    assert 'gh api "repos/${FRONTEND_REPO}/commits/beta"' in workflow
    assert 'frontend_asset="dist-${frontend_sha}.zip"' in workflow
    # 必须跟随 302 校验最终 CDN 地址,否则资产已建立但 CDN 未同步时会误判就绪
    assert 'curl -fsSIL "$frontend_asset_url"' in workflow
    assert "FRONTEND_DIST_ASSET=${{ steps.frontend.outputs.asset }}" in workflow
    assert "FRONTEND_DIST_TAG=${{ steps.frontend.outputs.sha }}" in workflow


def test_docker_frontend_download_fails_closed() -> None:
    """前端资产缺失或下载失败时镜像构建必须失败，不能嵌入旧页面。"""
    dockerfile = DOCKERFILE.read_text(encoding="utf-8")

    assert "ARG FRONTEND_DIST_ASSET=dist.zip" in dockerfile
    assert "releases/download/${FRONTEND_VERSION}/${FRONTEND_DIST_ASSET}" in dockerfile
    assert "curl -fsSL" in dockerfile
    assert "-o /tmp/frontend-dist.zip" in dockerfile


def test_neo_image_publishes_clean_manifest_to_ghcr_and_dockerhub() -> None:
    """镜像构建必须同步支持 amd64/arm64、禁用 provenance/sbom 索引包装并同步推送 GHCR 与 Docker Hub。"""
    workflow = WORKFLOW.read_text(encoding="utf-8")

    assert "docker/setup-qemu-action@v3" in workflow
    assert "linux/amd64" in workflow
    assert "linux/arm64" in workflow
    assert "provenance: false" in workflow
    assert "sbom: false" in workflow
    assert "${DOCKER_USERNAME}/moviepilot-neo" in workflow
    assert "images: ${{ steps.dockerhub.outputs.images }}" in workflow
    assert "org.opencontainers.image.version=${{ steps.identity.outputs.version }}" in workflow
    assert "docker buildx imagetools create" not in workflow


def test_docker_rust_wheel_download_has_direct_url_fallback() -> None:
    """Dockerfile 拉取 Rust wheel 须按架构匹配 x86_64/aarch64，并在匿名 GitHub API 失败时具备确定命名的直链兜底。"""
    dockerfile = DOCKERFILE.read_text(encoding="utf-8")

    assert 'RUST_VERSION="0.2.9+neo.10"' in dockerfile
    assert 'WHEEL_ARCH="aarch64"' in dockerfile
    assert 'WHEEL_ARCH="x86_64"' in dockerfile
    assert "api.github.com/repos/4Nest/MoviePilot-Rust/releases/tags/${RUST_TAG}" in dockerfile
    assert (
        "releases/download/v${RUST_VERSION_ENCODED}/"
        "moviepilot_rust-${RUST_VERSION_ENCODED}-cp311-abi3-"
        "manylinux2014_${WHEEL_ARCH}.manylinux_2_17_${WHEEL_ARCH}.whl"
    ) in dockerfile
    assert "RUST_FALLBACK_URL" in dockerfile

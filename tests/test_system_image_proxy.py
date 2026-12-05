import asyncio
import io
from unittest.mock import AsyncMock, Mock, patch

import pytest
from PIL import Image

from app.api.endpoints import system as system_endpoint
from app.helper.image import ImageHelper


def _image_bytes(image_format: str, trailing: bytes = b"") -> bytes:
    buffer = io.BytesIO()
    Image.new("RGB", (2, 2), color=(32, 96, 160)).save(buffer, format=image_format)
    return buffer.getvalue() + trailing


@pytest.mark.parametrize(
    ("image_format", "expected_mime"),
    [
        ("PNG", "image/png"),
        ("JPEG", "image/jpeg"),
        ("GIF", "image/gif"),
        ("WEBP", "image/webp"),
        ("PCX", "image/x-pcx"),
        ("PPM", "image/x-portable-anymap"),
    ],
)
def test_get_image_mime_type_uses_pillow_detected_format(
    image_format: str,
    expected_mime: str,
):
    assert ImageHelper.get_image_mime_type(_image_bytes(image_format)) == expected_mime


def test_get_image_mime_type_rejects_non_image_pillow_mime():
    assert ImageHelper.get_image_mime_type(_image_bytes("EPS")) is None


def test_get_image_mime_type_rejects_scriptable_svg_mime():
    with patch.dict(Image.MIME, {"PNG": "image/svg+xml"}):
        assert ImageHelper.get_image_mime_type(_image_bytes("PNG")) is None


def test_fetch_image_with_mime_type_only_reads_cached_format_header():
    content = _image_bytes("PNG")
    image_helper = ImageHelper()

    with patch.object(
        image_helper.file_cache,
        "get",
        return_value=content,
    ), patch.object(
        image_helper,
        "get_image_mime_type",
        return_value="image/png",
    ) as get_mime_type:
        result = image_helper.fetch_image_with_mime_type(
            "https://images.example/wallpaper.png"
        )

    assert result == (content, "image/png")
    get_mime_type.assert_called_once_with(content, verify=False)


def test_fetch_image_with_mime_type_validates_network_content_once():
    content = _image_bytes("PNG")
    image_helper = ImageHelper()
    response = Mock(status_code=200, content=content)
    request = Mock()
    request.get_res.return_value = response

    with patch.object(
        image_helper.file_cache,
        "get",
        return_value=None,
    ), patch.object(
        image_helper.file_cache,
        "set",
    ), patch(
        "app.helper.image.RequestUtils",
        return_value=request,
    ), patch.object(
        image_helper,
        "get_image_mime_type",
        return_value="image/png",
    ) as get_mime_type:
        result = image_helper.fetch_image_with_mime_type(
            "https://images.example/wallpaper.png"
        )

    assert result == (content, "image/png")
    get_mime_type.assert_called_once_with(content)


def test_async_fetch_image_with_mime_type_only_reads_cached_format_header():
    content = _image_bytes("PNG")
    image_helper = ImageHelper()

    with patch.object(
        image_helper.async_file_cache,
        "get",
        new=AsyncMock(return_value=content),
    ), patch.object(
        image_helper,
        "get_image_mime_type",
        return_value="image/png",
    ) as get_mime_type:
        result = asyncio.run(
            image_helper.async_fetch_image_with_mime_type(
                "https://images.example/wallpaper.png"
            )
        )

    assert result == (content, "image/png")
    get_mime_type.assert_called_once_with(content, verify=False)


def test_async_fetch_image_with_mime_type_validates_network_content_once():
    content = _image_bytes("PNG")
    image_helper = ImageHelper()
    response = Mock(status_code=200, content=content)
    request = Mock()
    request.get_res = AsyncMock(return_value=response)

    with patch.object(
        image_helper.async_file_cache,
        "get",
        new=AsyncMock(return_value=None),
    ), patch.object(
        image_helper.async_file_cache,
        "set",
        new=AsyncMock(),
    ), patch(
        "app.helper.image.AsyncRequestUtils",
        return_value=request,
    ), patch.object(
        image_helper,
        "get_image_mime_type",
        return_value="image/png",
    ) as get_mime_type:
        result = asyncio.run(
            image_helper.async_fetch_image_with_mime_type(
                "https://images.example/wallpaper.png"
            )
        )

    assert result == (content, "image/png")
    get_mime_type.assert_called_once_with(content)


def test_fetch_image_does_not_trust_active_url_suffix():
    content = _image_bytes("PNG", b"<script>window.xss = true</script>")
    image_helper = Mock()
    image_helper.async_fetch_image_with_mime_type = AsyncMock(
        return_value=(content, "image/png")
    )

    with patch.object(
        system_endpoint.SecurityUtils,
        "is_safe_image_url_async",
        new=AsyncMock(return_value=True),
    ), patch.object(system_endpoint, "ImageHelper", return_value=image_helper):
        response = asyncio.run(
            system_endpoint.fetch_image(
                url="https://images.example/wallpaper.html",
                allowed_domains={"images.example"},
            )
        )

    assert response is not None
    assert response.headers["content-type"] == "image/png"
    assert response.headers["x-content-type-options"] == "nosniff"
    assert response.body == content


def test_fetch_image_rejects_unverified_content():
    image_helper = Mock()
    image_helper.async_fetch_image_with_mime_type = AsyncMock(return_value=None)

    with patch.object(
        system_endpoint.SecurityUtils,
        "is_safe_image_url_async",
        new=AsyncMock(return_value=True),
    ), patch.object(system_endpoint, "ImageHelper", return_value=image_helper):
        response = asyncio.run(
            system_endpoint.fetch_image(
                url="https://images.example/wallpaper.png",
                allowed_domains={"images.example"},
            )
        )

    assert response is None


def test_fetch_image_adds_nosniff_to_not_modified_response():
    content = _image_bytes("JPEG")
    image_helper = Mock()
    image_helper.async_fetch_image_with_mime_type = AsyncMock(
        return_value=(content, "image/jpeg")
    )
    etag = system_endpoint.HashUtils.md5(content)

    with patch.object(
        system_endpoint.SecurityUtils,
        "is_safe_image_url_async",
        new=AsyncMock(return_value=True),
    ), patch.object(system_endpoint, "ImageHelper", return_value=image_helper):
        response = asyncio.run(
            system_endpoint.fetch_image(
                url="https://images.example/wallpaper.jpg",
                if_none_match=etag,
                allowed_domains={"images.example"},
            )
        )

    assert response is not None
    assert response.status_code == 304
    assert response.headers["content-type"] == "image/jpeg"
    assert response.headers["x-content-type-options"] == "nosniff"


def test_plex_and_ugreen_image_headers_strict_same_origin():
    """Plex 与绿联仅对严格同源图片 URL 注入服务端鉴权头，非同源或默认排除域名绝不注入。"""
    from types import SimpleNamespace

    from cryptography.hazmat.primitives import serialization
    from cryptography.hazmat.primitives.asymmetric import rsa

    from app.modules.plex import PlexModule
    from app.modules.plex.plex import Plex
    from app.modules.ugreen import UgreenModule
    from app.modules.ugreen.api import Api as UgreenApi
    from app.modules.ugreen.crypto import UgreenCrypto
    from app.modules.ugreen.ugreen import Ugreen

    # 1. Plex：同源（含默认端口归一化与自定义 play_host）注入 X-Plex-Token
    plex = Plex.__new__(Plex)
    plex._host = "http://plex.local:32400/"
    plex._playhost = "https://plex.example.com/"
    plex._token = "plex-secret-token"

    assert plex.get_image_headers("http://plex.local:32400/library/metadata/1/thumb/2") == {
        "X-Plex-Token": "plex-secret-token"
    }
    # 忽略 https 默认端口 443 差异
    assert plex.get_image_headers("https://plex.example.com:443/library/metadata/1/art") == {
        "X-Plex-Token": "plex-secret-token"
    }
    # 非同源（不同端口、不同协议、不同主机、userinfo）全部拒绝
    for bad_url in (
        "https://plex.local:32400/library/metadata/1/thumb",
        "http://plex.local:8096/library/metadata/1/thumb",
        "http://plex.local.evil.com:32400/library/metadata/1/thumb",
        "http://user:pass@plex.local:32400/library/metadata/1/thumb",
        "https://image.tmdb.org/t/p/w500/poster.jpg",
    ):
        assert plex.get_image_headers(bad_url) is None

    # play_host 为官方 app.plex.tv 时严禁注入本地服务器 token
    plex._playhost = "https://app.plex.tv/"
    assert plex.get_image_headers("https://app.plex.tv/library/metadata/1/thumb") is None

    plex_mod = PlexModule.__new__(PlexModule)
    plex_mod.get_instances = Mock(return_value={"main": plex})
    plex_mod.get_instance = Mock(return_value=plex)
    assert plex_mod.mediaserver_image_headers(
        server=None, image_url="http://plex.local:32400/library/metadata/9/thumb"
    ) == {"X-Plex-Token": "plex-secret-token"}
    assert (
        plex_mod.mediaserver_image_headers(
            server=None, image_url="https://evil.example/thumb.jpg"
        )
        is None
    )

    # 2. 绿联（真实加密 Api + session cookie）：同源注入完整加密鉴权头与同源 cookie，非同源拒绝
    private_key = rsa.generate_private_key(public_exponent=65537, key_size=2048)
    public_pem = (
        private_key.public_key()
        .public_bytes(
            encoding=serialization.Encoding.PEM,
            format=serialization.PublicFormat.SubjectPublicKeyInfo,
        )
        .decode("utf-8")
    )
    ug_api = UgreenApi(host="http://ugreen.local:9999")
    ug_api._token = "ug-session-token"
    ug_api._static_token = "ug-static-token"
    ug_api._crypto = UgreenCrypto(public_key=public_pem, token="ug-session-token", client_id="cid-1")
    ug_api._session.cookies.set("ug_sid", "cookie-val")

    ug = Ugreen.__new__(Ugreen)
    ug._host = "http://ugreen.local:9999"
    ug._playhost = "https://nas.example.com"
    ug._api = ug_api

    same_origin_url = "http://ugreen.local:9999/ugreen/v2/video/getImaStream?app_name=web&name=a.jpg&size=1"
    ug_headers = ug.get_image_headers(same_origin_url)
    assert ug_headers is not None
    assert ug_headers["X-Ugreen-Token"]
    assert ug_headers["X-Ugreen-Security-Key"] == UgreenCrypto.build_security_key("ug-session-token")
    assert ug_headers["X-Ugreen-Security-Code"]
    assert "Accept" not in ug_headers
    assert ug.get_image_cookies(same_origin_url) == {"ug_sid": "cookie-val"}

    # play_host 默认端口归一化匹配
    assert ug.get_image_headers("https://nas.example.com:443/ugreen/v2/video/getImaStream?name=a.jpg") is not None

    # 非同源（含 scraper.ugnas.com、不同端口、第三方站点）严禁注入头和 cookie
    for foreign_url in (
        "https://scraper.ugnas.com/poster.jpg",
        "http://ugreen.local:8080/ugreen/v2/video/getImaStream",
        "https://evil.example/poster.jpg",
    ):
        assert ug.get_image_headers(foreign_url) is None
        assert ug.get_image_cookies(foreign_url) is None

    # 轻量桩 Api（无 _crypto）同样仅对同源返回基础 Token 头
    ug_lite = Ugreen.__new__(Ugreen)
    ug_lite._host = "http://ug-lite.local:80"
    ug_lite._playhost = None
    ug_lite._api = SimpleNamespace(host="http://ug-lite.local", token="lite-tok", static_token=None)
    assert ug_lite.get_image_headers("http://ug-lite.local/ugreen/v2/video/getImaStream") == {
        "X-Ugreen-Token": "lite-tok",
        "X-Ugreen-Security-Key": UgreenCrypto.build_security_key("lite-tok"),
    }
    assert ug_lite.get_image_headers("https://other.local/a.jpg") is None

    ug_mod = UgreenModule.__new__(UgreenModule)
    ug_mod.get_instances = Mock(return_value={"nas": ug})
    ug_mod.get_instance = Mock(return_value=ug)
    assert ug_mod.mediaserver_image_headers(server=None, image_url=same_origin_url) is not None
    assert (
        ug_mod.mediaserver_image_headers(server=None, image_url="https://other.example/img.jpg")
        is None
    )


def test_proxy_img_injects_mediaserver_headers_without_url_credentials():
    """proxy_img 应为签名后的无凭据媒体服务器图片在服务端注入同源鉴权头。"""
    content = _image_bytes("PNG")
    raw_url = "http://192.168.1.20:32400/library/metadata/1/thumb/2"
    signed_url = system_endpoint.SecurityUtils.sign_url(raw_url)
    image_helper = Mock()
    image_helper.async_fetch_image_with_mime_type = AsyncMock(
        return_value=(content, "image/png")
    )
    chain_mock = Mock()
    chain_mock.get_image_headers.return_value = {"X-Plex-Token": "plex-secret"}
    chain_mock.get_image_cookies.return_value = None

    with patch.object(
        system_endpoint, "MediaServerChain", return_value=chain_mock
    ), patch.object(system_endpoint, "ImageHelper", return_value=image_helper):
        resp = asyncio.run(
            system_endpoint.proxy_img(
                imgurl=signed_url,
                proxy=False,
                cache=False,
                use_cookies=False,
            )
        )

    assert resp is not None
    assert resp.status_code == 200
    assert resp.body == content
    chain_mock.get_image_headers.assert_called_once_with(server=None, image_url=raw_url)
    image_helper.async_fetch_image_with_mime_type.assert_awaited_once_with(
        url=raw_url,
        proxy=False,
        use_cache=False,
        cookies=None,
        headers={"X-Plex-Token": "plex-secret"},
    )


def test_image_helper_cross_origin_redirect_strips_sensitive_auth_headers():
    """同步与异步图片请求遇 302 跨源重定向时必须剥离敏感认证头与 Cookie，同源重定向保留。"""
    content = _image_bytes("PNG")
    helper = ImageHelper()
    sensitive_headers = {
        "Authorization": "Bearer top-secret",
        "X-Plex-Token": "plex-secret",
        "X-Emby-Token": "emby-secret",
        "X-MediaBrowser-Token": "mb-secret",
        "X-Ugreen-Token": "ug-secret",
        "X-Ugreen-Security-Key": "ug-key",
        "X-Ugreen-Security-Code": "ug-code",
        "Cookie": "sid=secret",
        "X-Custom-Safe": "keep-me",
    }

    # 1. 同步 302 跨源重定向：第一跳携带鉴权头，第二跳跨源全部剥离敏感头和 cookies
    sync_calls: list[dict] = []

    class _FakeSyncReq:
        def __init__(self, **kwargs):
            self.kwargs = kwargs

        def get_res(self, url, **_kw):
            sync_calls.append({"url": url, "kwargs": dict(self.kwargs)})
            if len(sync_calls) == 1:
                return Mock(
                    status_code=302,
                    headers={"Location": "https://images.tmdb.org/t/p/w500/final.png"},
                )
            return Mock(status_code=200, content=content, headers={})

    with patch("app.helper.image.RequestUtils", _FakeSyncReq), patch(
        "app.helper.image.SecurityUtils.is_safe_url", return_value=True
    ):
        sync_res = helper.fetch_image_with_mime_type(
            "https://plex.example.com/library/metadata/1/thumb",
            use_cache=False,
            cookies={"sid": "c1"},
            headers=sensitive_headers,
        )

    assert sync_res == (content, "image/png")
    assert len(sync_calls) == 2
    first_headers = sync_calls[0]["kwargs"]["headers"]
    assert first_headers["X-Plex-Token"] == "plex-secret"
    assert first_headers["X-Ugreen-Token"] == "ug-secret"
    assert first_headers["User-Agent"]
    assert first_headers["Accept"]
    second_headers = sync_calls[1]["kwargs"]["headers"]
    assert sync_calls[1]["kwargs"]["cookies"] is None
    for secret_header in (
        "Authorization",
        "X-Plex-Token",
        "X-Emby-Token",
        "X-MediaBrowser-Token",
        "X-Ugreen-Token",
        "X-Ugreen-Security-Key",
        "X-Ugreen-Security-Code",
        "Cookie",
    ):
        assert secret_header not in second_headers
    assert second_headers.get("X-Custom-Safe") == "keep-me"

    # 2. 异步 302 先同源后跨源：同源保留鉴权头，跨源立即剥离敏感头和 cookies
    async_calls: list[dict] = []

    class _FakeAsyncReq:
        def __init__(self, **kwargs):
            self.kwargs = kwargs

        async def get_res(self, url, **_kw):
            async_calls.append({"url": url, "kwargs": dict(self.kwargs)})
            if len(async_calls) == 1:
                return Mock(
                    status_code=302,
                    headers={"Location": "https://plex.example.com:443/library/metadata/1/thumb/2"},
                    aclose=AsyncMock(),
                )
            if len(async_calls) == 2:
                return Mock(
                    status_code=302,
                    headers={"Location": "https://images.tmdb.org/t/p/original/final.png"},
                    aclose=AsyncMock(),
                )
            return Mock(status_code=200, content=content, headers={}, aclose=AsyncMock())

    with patch("app.helper.image.AsyncRequestUtils", _FakeAsyncReq), patch(
        "app.helper.image.SecurityUtils.is_safe_image_url_async",
        new=AsyncMock(return_value=True),
    ):
        async_res = asyncio.run(
            helper.async_fetch_image_with_mime_type(
                "https://plex.example.com/library/metadata/1/thumb",
                use_cache=False,
                cookies={"sid": "c2"},
                headers=sensitive_headers,
            )
        )

    assert async_res == (content, "image/png")
    assert len(async_calls) == 3
    # 第 2 跳（https://plex.example.com -> https://plex.example.com:443 同源）保留鉴权头
    assert async_calls[1]["kwargs"]["headers"]["X-Plex-Token"] == "plex-secret"
    assert async_calls[1]["kwargs"]["cookies"] == {"sid": "c2"}
    # 第 3 跳（跨源到 images.tmdb.org）彻底剥离所有敏感头与 cookies
    third_headers = async_calls[2]["kwargs"]["headers"]
    assert async_calls[2]["kwargs"]["cookies"] is None
    for secret_header in (
        "Authorization",
        "X-Plex-Token",
        "X-Emby-Token",
        "X-MediaBrowser-Token",
        "X-Ugreen-Token",
        "X-Ugreen-Security-Key",
        "X-Ugreen-Security-Code",
        "Cookie",
    ):
        assert secret_header not in third_headers
    assert third_headers.get("X-Custom-Safe") == "keep-me"

    # 3. 携带自定义鉴权头时严禁走 GITHUB_PROXY 镜像站
    with patch.object(system_endpoint.settings, "GITHUB_PROXY", "https://mirror.example/"):
        assert (
            ImageHelper._build_github_mirror_url(
                "https://raw.githubusercontent.com/u/r/main/a.png",
                cookies=None,
                headers={"Authorization": "Bearer secret"},
            )
            is None
        )

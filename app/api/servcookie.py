from collections import deque
import hmac
import json
import re
import threading
import time
import zlib
from typing import Annotated, Callable, Any, Dict, Optional

import aiofiles
from anyio import Path as AsyncPath
from fastapi import APIRouter, Body, Depends, Header, HTTPException, Path, Request, Response, status
from fastapi.responses import PlainTextResponse
from fastapi.routing import APIRoute

from app import schemas
from app.core.config import settings
from app.core.security import get_client_ip
from app.log import logger
from app.utils.crypto import CryptoJsUtils, HashUtils
from app.utils.security import SecurityUtils

# CookieCloud 请求体大小与流式解压上限，防止 Gzip 炸弹与大文件写盘 DoS
_MAX_COMPRESSED_BODY_BYTES = 10 * 1024 * 1024
_MAX_DECOMPRESSED_BODY_BYTES = 20 * 1024 * 1024
_DECOMPRESS_CHUNK_SIZE = 64 * 1024
_HTTP_413_STATUS = getattr(status, "HTTP_413_CONTENT_TOO_LARGE", 413)
_VALID_COOKIE_UUID_PATTERN = re.compile(r"^[a-zA-Z0-9_-]{5,128}$")
_UPDATE_RATE_WINDOW_SECONDS = 60.0
_UPDATE_RATE_MAX_REQUESTS = 30
_UNAUTH_WARNING_INTERVAL_SECONDS = 3600.0

_cookie_rate_lock = threading.Lock()
_cookie_update_requests: dict[str, deque[float]] = {}
_last_unauth_warning_at = 0.0


def reset_cookiecloud_rate_limits() -> None:
    """重置本地 CookieCloud 上传限流状态（供单元测试隔离）。"""
    with _cookie_rate_lock:
        _cookie_update_requests.clear()


def _decompress_gzip_bounded(raw_body: bytes, max_bytes: int = _MAX_DECOMPRESSED_BODY_BYTES) -> bytes:
    """
    流式限制最大输出字节数的 Gzip 解压，彻底阻断 Gzip 炸弹内存耗尽攻击。
    """
    decompressor = zlib.decompressobj(16 + zlib.MAX_WBITS)
    output_chunks: list[bytes] = []
    total_size = 0
    view = memoryview(raw_body)
    offset = 0
    try:
        while offset < len(view):
            remaining = max_bytes - total_size
            if remaining <= 0:
                raise HTTPException(
                    status_code=_HTTP_413_STATUS,
                    detail="请求体解压后超过大小上限",
                )
            in_chunk = bytes(view[offset : offset + _DECOMPRESS_CHUNK_SIZE])
            offset += len(in_chunk)
            out_chunk = decompressor.decompress(in_chunk, remaining + 1)
            total_size += len(out_chunk)
            if total_size > max_bytes:
                raise HTTPException(
                    status_code=_HTTP_413_STATUS,
                    detail="请求体解压后超过大小上限",
                )
            if out_chunk:
                output_chunks.append(out_chunk)
            while decompressor.unconsumed_tail:
                remaining = max_bytes - total_size
                if remaining <= 0:
                    raise HTTPException(
                        status_code=_HTTP_413_STATUS,
                        detail="请求体解压后超过大小上限",
                    )
                out_chunk = decompressor.decompress(decompressor.unconsumed_tail, remaining + 1)
                total_size += len(out_chunk)
                if total_size > max_bytes:
                    raise HTTPException(
                        status_code=_HTTP_413_STATUS,
                        detail="请求体解压后超过大小上限",
                    )
                if out_chunk:
                    output_chunks.append(out_chunk)
        tail = decompressor.flush()
        total_size += len(tail)
        if total_size > max_bytes:
            raise HTTPException(
                status_code=_HTTP_413_STATUS,
                detail="请求体解压后超过大小上限",
            )
        if tail:
            output_chunks.append(tail)
    except HTTPException:
        raise
    except zlib.error as err:
        raise HTTPException(
            status_code=status.HTTP_400_BAD_REQUEST,
            detail="无效的 gzip 压缩请求体",
        ) from err
    return b"".join(output_chunks)


class GzipRequest(Request):
    async def body(self) -> bytes:
        if not hasattr(self, "_body"):
            is_gzip = any(
                "gzip" in header_val.lower()
                for header_val in self.headers.getlist("Content-Encoding")
            )
            max_raw = _MAX_COMPRESSED_BODY_BYTES if is_gzip else _MAX_DECOMPRESSED_BODY_BYTES
            raw_content_length = self.headers.get("content-length")
            if raw_content_length is not None:
                try:
                    if int(raw_content_length) > max_raw:
                        raise HTTPException(
                            status_code=_HTTP_413_STATUS,
                            detail="CookieCloud 请求体超过大小上限",
                        )
                except ValueError as err:
                    raise HTTPException(
                        status_code=status.HTTP_400_BAD_REQUEST,
                        detail="无效的 Content-Length",
                    ) from err

            chunks: list[bytes] = []
            total = 0
            async for chunk in self.stream():
                if not chunk:
                    continue
                total += len(chunk)
                if total > max_raw:
                    raise HTTPException(
                        status_code=_HTTP_413_STATUS,
                        detail="CookieCloud 请求体超过大小上限",
                    )
                chunks.append(chunk)
            body = b"".join(chunks)
            if is_gzip:
                body = _decompress_gzip_bounded(body, _MAX_DECOMPRESSED_BODY_BYTES)
            self._body = body  # noqa
        return self._body


class GzipRoute(APIRoute):
    def get_route_handler(self) -> Callable:
        original_route_handler = super().get_route_handler()

        async def custom_route_handler(request: Request) -> Response:
            request = GzipRequest(request.scope, request.receive)
            return await original_route_handler(request)

        return custom_route_handler


async def verify_server_enabled():
    """
    校验CookieCloud服务路由是否打开
    """
    if not settings.COOKIECLOUD_ENABLE_LOCAL:
        raise HTTPException(status_code=400, detail="本地CookieCloud服务器未启用")
    return True


async def verify_update_auth(
    request: Request,
    x_cookiecloud_auth: Annotated[
        Optional[str], Header(alias="X-CookieCloud-Auth")
    ] = None,
):
    """
    校验CookieCloud上传接口的共享认证头，并执行按来源 IP 的上传速率限制。
    """
    global _last_unauth_warning_at  # pylint: disable=global-statement
    client_ip = get_client_ip(request)
    now = time.monotonic()
    cutoff = now - _UPDATE_RATE_WINDOW_SECONDS
    with _cookie_rate_lock:
        bucket = _cookie_update_requests.setdefault(client_ip, deque())
        while bucket and bucket[0] <= cutoff:
            bucket.popleft()
        if len(bucket) >= _UPDATE_RATE_MAX_REQUESTS:
            retry_after = max(1, int(_UPDATE_RATE_WINDOW_SECONDS - (now - bucket[0])))
            raise HTTPException(
                status_code=status.HTTP_429_TOO_MANY_REQUESTS,
                detail="CookieCloud 上传过于频繁，请稍后再试",
                headers={"Retry-After": str(retry_after)},
            )
        bucket.append(now)

    expected_header = (settings.COOKIECLOUD_AUTH_HEADER or "").strip()
    if not expected_header:
        if now - _last_unauth_warning_at >= _UNAUTH_WARNING_INTERVAL_SECONDS:
            _last_unauth_warning_at = now
            logger.warning(
                "本地 CookieCloud 服务未配置 COOKIECLOUD_AUTH_HEADER，上传接口处于无鉴权兼容模式，建议尽快配置认证密钥"
            )
        return True

    provided_header = (x_cookiecloud_auth or "").strip()
    if not hmac.compare_digest(provided_header, expected_header):
        raise HTTPException(status_code=403, detail="CookieCloud认证失败")
    return True


cookie_router = APIRouter(
    route_class=GzipRoute,
    tags=["servcookie"],
    dependencies=[Depends(verify_server_enabled)],
)


@cookie_router.get("/", response_class=PlainTextResponse)
async def get_root():
    return "Hello MoviePilot! COOKIECLOUD API ROOT = /cookiecloud"


@cookie_router.post("/", response_class=PlainTextResponse)
async def post_root():
    return "Hello MoviePilot! COOKIECLOUD API ROOT = /cookiecloud"


async def _resolve_safe_cookie_file(uuid: str) -> AsyncPath:
    """校验 UUID 格式并解析落在 COOKIE_PATH 内的安全文件路径。"""
    if not uuid or not _VALID_COOKIE_UUID_PATTERN.fullmatch(uuid):
        raise HTTPException(status_code=400, detail="无效的 CookieCloud UUID")
    base_dir = AsyncPath(settings.COOKIE_PATH)
    file_path = base_dir / f"{uuid}.json"
    if not await SecurityUtils.async_is_safe_path(
        base_path=base_dir,
        user_path=file_path,
        allowed_suffixes={".json"},
    ):
        raise HTTPException(status_code=400, detail="无效的 CookieCloud 文件路径")
    return file_path


@cookie_router.post("/update", dependencies=[Depends(verify_update_auth)])
async def update_cookie(req: schemas.CookieData):
    """
    上传Cookie数据
    """
    file_path = await _resolve_safe_cookie_file(req.uuid)
    content = json.dumps({"encrypted": req.encrypted})
    if len(content.encode("utf-8")) > _MAX_DECOMPRESSED_BODY_BYTES:
        raise HTTPException(
            status_code=_HTTP_413_STATUS,
            detail="CookieCloud 数据超过大小上限",
        )
    async with aiofiles.open(file_path, encoding="utf-8", mode="w") as file:
        await file.write(content)
    async with aiofiles.open(file_path, encoding="utf-8", errors="replace", mode="r") as file:
        read_content = await file.read()
    if read_content == content:
        return {"action": "done"}
    else:
        return {"action": "error"}


async def load_encrypt_data(uuid: str) -> Dict[str, Any]:
    """
    加载本地加密原始数据
    """
    file_path = await _resolve_safe_cookie_file(uuid)

    # 检查文件是否存在（必须 await anyio.Path.exists()，否则协程对象永真并触发 500）
    if not await file_path.exists():
        raise HTTPException(status_code=404, detail="Item not found")

    # 读取文件
    async with aiofiles.open(file_path, encoding="utf-8", errors="replace", mode="r") as file:
        read_content = await file.read()
    data = json.loads(read_content.encode("utf-8"))
    return data


def get_decrypted_cookie_data(
    uuid: str, password: str, encrypted: str
) -> Optional[Dict[str, Any]]:
    """
    加载本地加密数据并解密为Cookie
    """
    combined_string = f"{uuid}-{password}"
    aes_key = HashUtils.md5(combined_string)[:16].encode("utf-8")

    if encrypted:
        try:
            decrypted_data = CryptoJsUtils.decrypt(encrypted, aes_key).decode("utf-8")
            decrypted_data = json.loads(decrypted_data)
            if "cookie_data" in decrypted_data:
                return decrypted_data
        except Exception as e:
            logger.error(f"解密Cookie数据失败：{str(e)}")
            return None
    else:
        return None


@cookie_router.get("/get/{uuid}")
async def get_cookie(
    uuid: Annotated[str, Path(min_length=5, pattern="^[a-zA-Z0-9]+$")],
):
    """
    GET 下载加密数据
    """
    return await load_encrypt_data(uuid)


@cookie_router.post("/get/{uuid}")
async def post_cookie(
    uuid: Annotated[str, Path(min_length=5, pattern="^[a-zA-Z0-9]+$")],
    request: Optional[schemas.CookiePassword] = Body(None),
):
    """
    POST 下载加密数据
    """
    data = await load_encrypt_data(uuid)
    if request is not None:
        return get_decrypted_cookie_data(uuid, request.password, data["encrypted"])
    else:
        return data

from collections import deque
import hashlib
import hmac
import threading
import time
from typing import Any, Annotated, Optional

from fastapi import APIRouter, BackgroundTasks, Depends, Header, HTTPException, Query, Request, status

from app import schemas
from app.chain.webhook import WebhookChain
from app.core.config import settings
from app.core.security import get_client_ip
from app.log import logger

router = APIRouter()

# Webhook 请求体大小上限（2MB），防止超大载荷占满内存
_MAX_WEBHOOK_BODY_BYTES = 2 * 1024 * 1024
# 仅在显式 form / multipart Content-Type 时解析表单
_FORM_CONTENT_TYPES = ("application/x-www-form-urlencoded", "multipart/form-data")
# 短窗口事件去重与按 IP 速率限制参数
_WEBHOOK_DEDUP_WINDOW_SECONDS = 2.0
_WEBHOOK_DEDUP_MAX_ENTRIES = 1024
_WEBHOOK_RATE_WINDOW_SECONDS = 60.0
_WEBHOOK_RATE_MAX_REQUESTS = 120

_webhook_guard_lock = threading.Lock()
_webhook_recent_digests: dict[str, float] = {}
_webhook_ip_requests: dict[str, deque[float]] = {}


def reset_webhook_guard_state() -> None:
    """重置 Webhook 限流与去重状态（供单元测试隔离）。"""
    with _webhook_guard_lock:
        _webhook_recent_digests.clear()
        _webhook_ip_requests.clear()


def _verify_webhook_secret(
    token: Annotated[Optional[str], Query(alias="token")] = None,
    x_webhook_token: Annotated[Optional[str], Header(alias="X-Webhook-Token")] = None,
    x_api_key: Annotated[Optional[str], Header(alias="X-API-KEY")] = None,
) -> str:
    """
    校验 Webhook 鉴权凭据（使用恒定时间比对）。

    优先接受请求头 `X-Webhook-Token` / `X-API-KEY`，并向后兼容媒体服务器常用的
    `?token=...` 查询参数。
    """
    provided = (x_webhook_token or x_api_key or token or "").strip()
    expected = (settings.API_TOKEN or "").strip()
    if not provided or not expected or not hmac.compare_digest(provided, expected):
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="Webhook token 校验不通过",
        )
    return provided


def _check_webhook_rate_limit(client_ip: str) -> None:
    """按来源 IP 执行滑动窗口限流，防止 Webhook 洪水攻击打满后台任务队列。"""
    now = time.monotonic()
    cutoff = now - _WEBHOOK_RATE_WINDOW_SECONDS
    with _webhook_guard_lock:
        bucket = _webhook_ip_requests.setdefault(client_ip, deque())
        while bucket and bucket[0] <= cutoff:
            bucket.popleft()
        if len(bucket) >= _WEBHOOK_RATE_MAX_REQUESTS:
            retry_after = max(1, int(_WEBHOOK_RATE_WINDOW_SECONDS - (now - bucket[0])))
            raise HTTPException(
                status_code=status.HTTP_429_TOO_MANY_REQUESTS,
                detail="Webhook 请求过于频繁，请稍后重试",
                headers={"Retry-After": str(retry_after)},
            )
        bucket.append(now)


def _is_duplicate_webhook_event(
    source: str,
    body: bytes,
    query_items: list[tuple[str, str]],
) -> bool:
    """对短窗口内完全相同的非空 Webhook 载荷执行去重防重放。"""
    if not body:
        return False
    hasher = hashlib.sha256()
    hasher.update(source.encode("utf-8", errors="ignore"))
    hasher.update(b"\x00")
    for k, v in sorted(query_items):
        if k.lower() in {"token", "apikey"}:
            continue
        hasher.update(f"{k}={v}&".encode("utf-8", errors="ignore"))
    hasher.update(b"\x00")
    hasher.update(body)
    digest = hasher.hexdigest()

    now = time.monotonic()
    with _webhook_guard_lock:
        expired = [k for k, ts in _webhook_recent_digests.items() if now - ts >= _WEBHOOK_DEDUP_WINDOW_SECONDS]
        for k in expired:
            _webhook_recent_digests.pop(k, None)
        last_seen = _webhook_recent_digests.get(digest)
        if last_seen is not None and now - last_seen < _WEBHOOK_DEDUP_WINDOW_SECONDS:
            return True
        if len(_webhook_recent_digests) >= _WEBHOOK_DEDUP_MAX_ENTRIES:
            _webhook_recent_digests.pop(next(iter(_webhook_recent_digests)))
        _webhook_recent_digests[digest] = now
    return False


_HTTP_413_STATUS = getattr(status, "HTTP_413_CONTENT_TOO_LARGE", 413)


async def _read_bounded_body(request: Request, max_bytes: Optional[int] = None) -> bytes:
    """
    流式读取并严格限制请求体字节数，防止超大请求体引发 OOM DoS。
    """
    limit = _MAX_WEBHOOK_BODY_BYTES if max_bytes is None else max_bytes
    raw_content_length = request.headers.get("content-length")
    if raw_content_length is not None:
        try:
            if int(raw_content_length) > limit:
                raise HTTPException(
                    status_code=_HTTP_413_STATUS,
                    detail=f"Webhook 请求体超过大小上限（{limit} 字节）",
                )
        except ValueError:
            raise HTTPException(
                status_code=status.HTTP_400_BAD_REQUEST,
                detail="无效的 Content-Length 请求头",
            )

    chunks: list[bytes] = []
    total = 0
    async for chunk in request.stream():
        if not chunk:
            continue
        total += len(chunk)
        if total > limit:
            raise HTTPException(
                status_code=_HTTP_413_STATUS,
                detail=f"Webhook 请求体超过大小上限（{limit} 字节）",
            )
        chunks.append(chunk)
    body = b"".join(chunks)
    # 缓存到 request._body，供后续可能的 request.form() 安全复用而不再重新读流
    request._body = body  # pylint: disable=protected-access
    return body


def _is_form_content_type(request: Request) -> bool:
    """判断请求 Content-Type 是否为需要表单解析的类型。"""
    content_type = (request.headers.get("content-type") or "").split(";", 1)[0].strip().lower()
    return content_type in _FORM_CONTENT_TYPES


def start_webhook_chain(body: Any, form: Any, args: Any):
    """
    启动链式任务
    """
    WebhookChain().message(body=body, form=form, args=args)


@router.post("/", summary="Webhook消息响应", response_model=schemas.Response)
async def webhook_message(
    background_tasks: BackgroundTasks,
    request: Request,
    _: Annotated[str, Depends(_verify_webhook_secret)],
) -> Any:
    """
    Webhook响应，支持请求头 X-Webhook-Token / X-API-KEY 或查询参数 token=API_TOKEN&source=媒体服务器名
    """
    _check_webhook_rate_limit(get_client_ip(request))
    body = await _read_bounded_body(request)
    form = None
    if _is_form_content_type(request):
        try:
            form = await request.form()
        except Exception as err:
            logger.warning(f"Webhook 表单载荷解析失败：{err}")
            raise HTTPException(
                status_code=status.HTTP_400_BAD_REQUEST,
                detail="无效的表单请求体",
            ) from err
    args = request.query_params
    source = str(args.get("source") or "")
    if _is_duplicate_webhook_event(source, body, list(args.multi_items())):
        return schemas.Response(success=True, message="重复事件已忽略")
    background_tasks.add_task(start_webhook_chain, body, form, args)
    return schemas.Response(success=True)


@router.get("/", summary="Webhook消息响应", response_model=schemas.Response)
async def webhook_message_get(
    background_tasks: BackgroundTasks,
    request: Request,
    _: Annotated[str, Depends(_verify_webhook_secret)],
) -> Any:
    """
    Webhook响应，支持请求头 X-Webhook-Token / X-API-KEY 或查询参数 token=API_TOKEN&source=媒体服务器名
    """
    _check_webhook_rate_limit(get_client_ip(request))
    args = request.query_params
    background_tasks.add_task(start_webhook_chain, None, None, args)
    return schemas.Response(success=True)

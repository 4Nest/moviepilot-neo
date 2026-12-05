import json
import re
from typing import Any, Awaitable, Callable

from fastapi import FastAPI, HTTPException, Request, Response
from fastapi.middleware.cors import CORSMiddleware
from fastapi.responses import JSONResponse

from app.api.apiv2_utils import OPENAPI_V2_PATH, V2ResponseMiddleware
from app.core.config import settings
from app.helper.locale import LocaleHelper
from app.log import new_trace_id, reset_log_context, set_log_context
from app.startup.lifecycle import lifespan
from version import APP_VERSION

_SAFE_REQUEST_ID_RE = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")


def _extract_request_trace_id(request: Request) -> str:
    """从 X-Request-ID 请求头提取合法链路追踪 ID，缺失或非法时生成 8 位短十六进制 ID。"""
    raw = (request.headers.get("x-request-id") or "").strip()
    if raw and _SAFE_REQUEST_ID_RE.fullmatch(raw):
        return raw
    return new_trace_id()


def _get_http_exception_message(detail: Any) -> str:
    """将 HTTPException 的 detail 转换为统一消息文本。"""
    if isinstance(detail, str) and detail:
        return detail
    if detail is None:
        return "请求失败"
    try:
        return json.dumps(detail, ensure_ascii=False)
    except TypeError:
        return str(detail)


async def localized_http_exception_handler(
        _request: Request,
        exc: HTTPException,
) -> JSONResponse:
    """
    将 HTTPException 响应统一封装为 Response 结构并保留原始错误消息。

    :param _request: 当前 HTTP 请求
    :param exc: FastAPI HTTP 异常
    :return: 统一 JSON 错误响应
    """
    message = _get_http_exception_message(exc.detail)
    return JSONResponse(
        status_code=exc.status_code,
        content={
            "success": False,
            "message": message,
            "data": {},
        },
        headers=exc.headers,
    )


def _resolve_cors_policy() -> tuple[list[str], bool]:
    """
    解析安全的 CORS 来源与凭据策略。

    当 ALLOWED_HOSTS 包含通配符 "*" 或为空时，必须关闭 allow_credentials，
    避免 Starlette CORSMiddleware 反射任意 Origin 并允许跨站附带 Cookie；
    仅在显式配置白名单来源列表时启用 allow_credentials=True。
    """
    raw_hosts = [
        str(host).strip()
        for host in (settings.ALLOWED_HOSTS or [])
        if str(host).strip()
    ]
    if not raw_hosts or "*" in raw_hosts:
        return ["*"], False
    return raw_hosts, True


def create_app() -> FastAPI:
    """
    创建并配置 FastAPI 应用实例。
    """
    _app = FastAPI(
        title=settings.PROJECT_NAME,
        version=APP_VERSION,
        openapi_url=OPENAPI_V2_PATH,
        lifespan=lifespan
    )

    @_app.get(f"{settings.API_V1_STR}/openapi.json", include_in_schema=False)
    def get_v1_openapi_schema() -> dict[str, Any]:
        """保留旧版 OpenAPI 地址并返回当前完整接口文档。"""
        return _app.openapi()

    _app.add_exception_handler(HTTPException, localized_http_exception_handler)

    # 配置 CORS 中间件
    allow_origins, allow_credentials = _resolve_cors_policy()
    _app.add_middleware(
        CORSMiddleware,  # noqa
        allow_origins=allow_origins,
        allow_credentials=allow_credentials,
        allow_methods=["*"],
        allow_headers=["*"],
    )
    _app.add_middleware(V2ResponseMiddleware)

    @_app.middleware("http")
    async def log_trace_context_middleware(
            request: Request,
            call_next: Callable[[Request], Awaitable[Response]],
    ) -> Response:
        """
        为每个 HTTP 请求绑定短链路追踪 ID（支持读取与透传 X-Request-ID）。
        """
        trace_id = _extract_request_trace_id(request)
        log_token = set_log_context(trace_id=trace_id)
        try:
            response = await call_next(request)
            response.headers.setdefault("X-Request-ID", trace_id)
            return response
        finally:
            reset_log_context(log_token)

    @_app.middleware("http")
    async def locale_context_middleware(
            request: Request,
            call_next: Callable[[Request], Awaitable[Response]],
    ) -> Response:
        """
        为每个请求设置后端多语言上下文。
        """
        token = LocaleHelper.set_current_locale(
            LocaleHelper.get_locale_from_request(request)
        )
        try:
            return await call_next(request)
        finally:
            LocaleHelper.reset_current_locale(token)

    return _app


# 创建 FastAPI 应用实例
app = create_app()

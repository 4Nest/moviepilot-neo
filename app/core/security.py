import base64
from collections import deque
import datetime
import hashlib
import hmac
import json
import os
import threading
import time
import traceback
from datetime import timedelta
from typing import Any, Union, Annotated, Optional

import jwt
from Crypto.Cipher import AES
from Crypto.Util.Padding import pad, unpad
from cryptography.fernet import Fernet
from fastapi import HTTPException, status, Security, Request, Response
from fastapi.security import OAuth2PasswordBearer, APIKeyHeader, APIKeyQuery, APIKeyCookie
from passlib.context import CryptContext

from app import schemas
from app.core.cache import cached
from app.core.config import settings
from app.log import logger

pwd_context = CryptContext(schemes=["bcrypt"], deprecated="auto")
ALGORITHM = "HS256"

# OAuth2PasswordBearer 用于 JWT Token 认证
oauth2_scheme_manual_error = OAuth2PasswordBearer(
    auto_error=False,  # 禁用自动错误处理，用以支持API令牌鉴权
    tokenUrl=f"{settings.API_V1_STR}/login/access-token"
)

# RESOURCE TOKEN 通过 Cookie 认证
resource_token_cookie = APIKeyCookie(name=settings.PROJECT_NAME, auto_error=False, scheme_name="resource_token_cookie")

# API TOKEN 通过 QUERY 认证
api_token_query = APIKeyQuery(name="token", auto_error=False, scheme_name="api_token_query")

# API KEY 通过 Header 认证
api_key_header = APIKeyHeader(name="X-API-KEY", auto_error=False, scheme_name="api_key_header")

# API KEY 通过 QUERY 认证
api_key_query = APIKeyQuery(name="apikey", auto_error=False, scheme_name="api_key_query")



def __get_api_token(
        token_query: Annotated[str | None, Security(api_token_query)] = None
) -> str | None:
    """
    从 URL 查询参数中获取 API Token
    :param token_query: 从 URL 中的 `token` 查询参数获取 API Token
    :return: 返回获取到的 API Token，若无则返回 None
    """
    return token_query


def __get_api_key(
        key_query: Annotated[str | None, Security(api_key_query)] = None,
        key_header: Annotated[str | None, Security(api_key_header)] = None
) -> str | None:
    """
    从 URL 查询参数或请求头部获取 API Key，优先使用请求头
    :param key_query: URL 中的 `apikey` 查询参数
    :param key_header: 请求头中的 `X-API-KEY` 参数
    :return: 返回从 URL 或请求头中获取的 API Key，若无则返回 None
    """
    return key_header or key_query # 首选请求头


@cached(maxsize=1, ttl=600)
def __create_superuser_token_payload() -> schemas.TokenPayload:
    """
    创建管理员用户的TokenPayload

    :return: 管理员TokenPayload
    """
    # 延迟导入
    # pylint: disable=import-outside-toplevel
    # pylint: disable=no-name-in-module
    from app.db.user_oper import UserOper
    from app.helper.sites import SitesHelper  # noqa

    user = UserOper().get_by_name(settings.SUPERUSER)
    if not user or not user.is_superuser:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="用户权限不足",
        )
    return schemas.TokenPayload(
        sub=user.id,
        username=user.name,
        super_user=user.is_superuser,
        level=SitesHelper().auth_level,
        purpose="authentication",
    )


# JWT 改密/主动吊销时间戳（按 user_id 内存索引，并辅以 UserConfig 持久化）
_USER_TOKEN_REVOKED_LOCK = threading.Lock()
_USER_TOKEN_REVOKED_BEFORE: dict[int, float] = {}
_PASSWORD_UPDATED_AT_CONFIG_KEY = "__password_updated_at__"


class AuthRateLimiter:
    """
    认证与 MFA 端点的线程安全滑动窗口限流器，同时按客户端 IP 与账号维度防爆破。
    """

    def __init__(
        self,
        *,
        window_seconds: int = 300,
        max_account_failures: int = 8,
        max_ip_failures: int = 25,
        max_buckets: int = 4096,
    ) -> None:
        self._window_seconds = window_seconds
        self._max_account_failures = max_account_failures
        self._max_ip_failures = max_ip_failures
        self._max_buckets = max_buckets
        self._lock = threading.Lock()
        self._failures: dict[tuple[str, str, str], deque[float]] = {}

    def _prune_bucket(self, bucket: deque[float], now: float) -> None:
        cutoff = now - self._window_seconds
        while bucket and bucket[0] <= cutoff:
            bucket.popleft()

    def _evict_if_needed(self, now: float) -> None:
        if len(self._failures) < self._max_buckets:
            return
        stale_keys = []
        for bucket_key, bucket in self._failures.items():
            self._prune_bucket(bucket, now)
            if not bucket:
                stale_keys.append(bucket_key)
        for stale_key in stale_keys:
            self._failures.pop(stale_key, None)
        while len(self._failures) >= self._max_buckets:
            self._failures.pop(next(iter(self._failures)))

    def check(
        self,
        scope: str,
        *,
        client_ip: Optional[str] = None,
        account: Optional[str] = None,
    ) -> None:
        """若任一维度达到失败阈值则抛出 HTTP 429 阻止继续尝试。"""
        now = time.monotonic()
        retry_after = 0
        with self._lock:
            checks = []
            if client_ip:
                checks.append((("ip", scope, str(client_ip)), self._max_ip_failures))
            if account:
                checks.append((("account", scope, str(account).lower()), self._max_account_failures))
            for key, limit in checks:
                bucket = self._failures.get(key)
                if not bucket:
                    continue
                self._prune_bucket(bucket, now)
                if not bucket:
                    self._failures.pop(key, None)
                    continue
                if len(bucket) >= limit:
                    remaining = max(1, int(self._window_seconds - (now - bucket[0])))
                    retry_after = max(retry_after, remaining)
        if retry_after > 0:
            raise HTTPException(
                status_code=status.HTTP_429_TOO_MANY_REQUESTS,
                detail="尝试过于频繁，请稍后再试",
                headers={"Retry-After": str(retry_after)},
            )

    def record_failure(
        self,
        scope: str,
        *,
        client_ip: Optional[str] = None,
        account: Optional[str] = None,
    ) -> None:
        """记录一次失败的认证或二次验证尝试。"""
        now = time.monotonic()
        with self._lock:
            self._evict_if_needed(now)
            keys = []
            if client_ip:
                keys.append(("ip", scope, str(client_ip)))
            if account:
                keys.append(("account", scope, str(account).lower()))
            for key in keys:
                bucket = self._failures.setdefault(key, deque())
                self._prune_bucket(bucket, now)
                bucket.append(now)

    def record_success(
        self,
        scope: str,
        *,
        client_ip: Optional[str] = None,
        account: Optional[str] = None,
    ) -> None:
        """认证成功后清理对应账号维度的失败计数（保留 IP 维度防分布式撞库）。"""
        del client_ip
        if not account:
            return
        with self._lock:
            self._failures.pop(("account", scope, str(account).lower()), None)

    def reset(self) -> None:
        """清空全部限流计数（用于单元测试隔离）。"""
        with self._lock:
            self._failures.clear()


auth_rate_limiter = AuthRateLimiter()


def reset_auth_rate_limits() -> None:
    """重置全局认证限流状态（供单元测试使用）。"""
    auth_rate_limiter.reset()


def get_client_ip(request: Optional[Request]) -> str:
    """提取请求来源 IP，仅在直连客户端不可用时回退 unknown。"""
    if request is None:
        return "unknown"
    client = getattr(request, "client", None)
    host = getattr(client, "host", None)
    return str(host) if host else "unknown"


def compute_password_fingerprint(hashed_password: Optional[str]) -> Optional[str]:
    """
    基于 SECRET_KEY 与用户密码哈希派生定长 HMAC 指纹，用于改密后自动吊销旧 JWT。
    """
    if not hashed_password:
        return None
    return hmac.new(
        settings.SECRET_KEY.encode("utf-8"),
        str(hashed_password).encode("utf-8"),
        hashlib.sha256,
    ).hexdigest()[:16]


def revoke_user_tokens(
    user_id: Optional[int],
    username: Optional[str] = None,
    *,
    revoked_before: Optional[float] = None,
) -> float:
    """
    记录用户改密或安全吊销时间戳，所有签发早于该时刻的旧令牌立即失效。
    """
    timestamp = float(
        revoked_before
        if revoked_before is not None
        else datetime.datetime.now(datetime.UTC).timestamp()
    )
    if user_id is not None:
        with _USER_TOKEN_REVOKED_LOCK:
            _USER_TOKEN_REVOKED_BEFORE[int(user_id)] = timestamp
    if username:
        try:
            # 延迟导入避免循环依赖
            from app.db.userconfig_oper import UserConfigOper

            UserConfigOper().set(
                username=username,
                key=_PASSWORD_UPDATED_AT_CONFIG_KEY,
                value=timestamp,
            )
        except Exception as err:
            logger.debug(f"持久化用户令牌吊销时间失败: {err}")
    return timestamp


def get_user_token_revoked_before(
    user_id: Optional[int],
    username: Optional[str] = None,
) -> Optional[float]:
    """
    查询用户最新的令牌吊销时间戳（内存缓存优先，未命中时回查 UserConfig 持久化值）。
    """
    if user_id is not None:
        with _USER_TOKEN_REVOKED_LOCK:
            cached_ts = _USER_TOKEN_REVOKED_BEFORE.get(int(user_id))
        if cached_ts is not None:
            return cached_ts
    if username:
        try:
            from app.db.userconfig_oper import UserConfigOper

            persisted = UserConfigOper().get(
                username=username,
                key=_PASSWORD_UPDATED_AT_CONFIG_KEY,
            )
            if persisted is not None:
                ts = float(persisted)
                if user_id is not None:
                    with _USER_TOKEN_REVOKED_LOCK:
                        _USER_TOKEN_REVOKED_BEFORE[int(user_id)] = ts
                return ts
        except Exception as err:
            logger.debug(f"读取用户令牌吊销时间失败: {err}")
    return None


def reset_user_token_revocations() -> None:
    """清空内存中的用户令牌吊销记录（供单元测试隔离）。"""
    with _USER_TOKEN_REVOKED_LOCK:
        _USER_TOKEN_REVOKED_BEFORE.clear()


def create_access_token(
        userid: Union[str, Any],
        username: str,
        super_user: Optional[bool] = False,
        expires_delta: Optional[timedelta] = None,
        level: Optional[int] = 1,
        purpose: Optional[str] = "authentication",
        pwd_ver: Optional[str] = None,
) -> str:
    """
    创建 JWT 访问令牌，包含用户 ID、用户名、是否为超级用户以及权限等级
    :param userid: 用户的唯一标识符，通常是字符串或整数
    :param username: 用户名，用于标识用户的账户名
    :param super_user: 是否为超级用户，默认值为 False
    :param expires_delta: 令牌的有效期时长，如果不提供则根据用途使用默认过期时间
    :param level: 用户的权限级别，默认为 1
    :param purpose: 令牌的用途，"authentication" 或 "resource"
    :param pwd_ver: 可选的密码指纹版本，用于在改密后自动吊销旧令牌
    :return: 编码后的 JWT 令牌字符串
    :raises ValueError: 如果 expires_delta 为负数
    """
    if purpose == "resource":
        default_expire = timedelta(seconds=settings.RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS)
        secret_key = settings.RESOURCE_SECRET_KEY
    else:
        default_expire = timedelta(minutes=settings.ACCESS_TOKEN_EXPIRE_MINUTES)
        secret_key = settings.SECRET_KEY

    if expires_delta is not None:
        if expires_delta.total_seconds() <= 0:
            raise ValueError("过期时间必须为正数")
        expire = datetime.datetime.now(datetime.UTC) + expires_delta
    else:
        expire = datetime.datetime.now(datetime.UTC) + default_expire

    to_encode: dict[str, Any] = {
        "exp": expire,
        "iat": datetime.datetime.now(datetime.UTC),
        "sub": str(userid),
        "username": username,
        "super_user": super_user,
        "level": level,
        "purpose": purpose,
    }
    if pwd_ver:
        to_encode["pwd_ver"] = pwd_ver

    encoded_jwt = jwt.encode(to_encode, secret_key, algorithm=ALGORITHM)
    return encoded_jwt


def set_or_refresh_resource_token_cookie(
        request: Request,
        response: Response,
        payload: schemas.TokenPayload,
        *,
        pwd_ver: Optional[str] = None,
) -> None:
    """
    设置资源令牌 Cookie
    :param request: 包含请求相关的上下文数据
    :param response: 用于在服务器响应时设置 Cookie
    :param payload: 已通过身份验证的 TokenPayload 对象
    :param pwd_ver: 可选密码版本指纹，用于与会话保持同步吊销边界
    """
    resource_token = request.cookies.get(settings.PROJECT_NAME)

    if resource_token:
        # 检查令牌剩余时间
        try:
            decoded_token = jwt.decode(resource_token, settings.RESOURCE_SECRET_KEY, algorithms=[ALGORITHM])
            exp = decoded_token.get("exp")
            if exp:
                remaining_time = datetime.datetime.fromtimestamp(exp, tz=datetime.UTC) - datetime.datetime.now(datetime.UTC)
                # 根据剩余时长提前刷新令牌
                if remaining_time < timedelta(seconds=(settings.RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS / 3)):
                    raise jwt.ExpiredSignatureError
            expected_claims: dict[str, Any] = {
                "sub": str(payload.sub),
                "username": payload.username,
                "super_user": payload.super_user,
                "level": payload.level,
                "purpose": "resource",
            }
            if pwd_ver is not None:
                expected_claims["pwd_ver"] = pwd_ver
            if any(decoded_token.get(claim) != value for claim, value in expected_claims.items()):
                raise jwt.InvalidTokenError("资源令牌身份或权限上下文不匹配")
        except jwt.PyJWTError:
            logger.debug("Token error occurred. refreshing token")
        except Exception as e:
            logger.debug(f"Unexpected error occurred while decoding token: {e}")
        else:
            # 如果令牌有效且没有即将过期，则不需要刷新
            return

    # 创建新的资源访问令牌
    resource_token_expires = timedelta(seconds=settings.RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS)
    resource_token = create_access_token(
        userid=payload.sub,
        username=payload.username,
        super_user=payload.super_user,
        expires_delta=resource_token_expires,
        level=payload.level,
        purpose="resource",
        pwd_ver=pwd_ver,
    )

    # 判断请求是否为 HTTPS：直连协议为 https，或经反向代理转发时携带 X-Forwarded-Proto: https。
    # 无法确认为明文 HTTP 时按 fail-safe 默认设置 secure=True，避免代理终止 HTTPS 后以 HTTP 转发导致 Cookie 明文传输。
    is_https = (
        request.url.scheme == "https"
        or request.headers.get("x-forwarded-proto", "").lower() == "https"
    )

    # 设置会话级别的 HttpOnly Cookie
    response.set_cookie(
        key=settings.PROJECT_NAME,
        value=resource_token,
        httponly=True,
        secure=is_https,  # 根据当前请求协议（含反向代理转发标识）设置 secure 属性
        samesite="lax"  # 不同浏览器对 "Strict" 的处理可能不同，设置 SameSite 为 "Lax"，以平衡安全性和兼容性
    )


def _decode_jwt_payload(
    token: str,
    purpose: Optional[str] = "authentication",
) -> tuple[schemas.TokenPayload, dict[str, Any]]:
    """
    解码并校验 JWT 签名与用途，返回结构化 TokenPayload 与原始 claims 字典。
    """
    try:
        if purpose == "resource":
            secret_key = settings.RESOURCE_SECRET_KEY
        else:
            secret_key = settings.SECRET_KEY

        if not token:
            raise HTTPException(
                status_code=status.HTTP_401_UNAUTHORIZED,
                detail=f"{purpose} token not found",
                headers={"WWW-Authenticate": "Bearer"},
            )

        payload = jwt.decode(
            token, secret_key, algorithms=[ALGORITHM]
        )

        token_payload = schemas.TokenPayload(**payload)

        if token_payload.purpose != purpose:
            raise jwt.InvalidTokenError("令牌用途不匹配")

        return token_payload, payload
    except (jwt.DecodeError, jwt.InvalidTokenError, jwt.ImmatureSignatureError):
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="token校验不通过",
            headers={"WWW-Authenticate": "Bearer"},
        )


def _validate_active_user_for_token(
    token_payload: schemas.TokenPayload,
    raw_payload: Optional[dict[str, Any]] = None,
    *,
    require_admin: bool = False,
) -> schemas.TokenPayload:
    """
    回查数据库验证令牌对应用户仍存在、已激活且未被改密吊销，
    并实时同步 canonical admin 权限标记。
    """
    if token_payload.sub is None:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="token校验不通过",
            headers={"WWW-Authenticate": "Bearer"},
        )
    # 延迟导入避免与 db 层形成循环依赖
    from app.db.models.user import User

    user = User.get_by_id(db=None, user_id=token_payload.sub)
    if not user or not user.is_active:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="用户不存在或已禁用",
            headers={"WWW-Authenticate": "Bearer"},
        )
    if token_payload.username and user.name != token_payload.username:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="token校验不通过",
            headers={"WWW-Authenticate": "Bearer"},
        )

    raw_claims = raw_payload or {}
    token_pwd_ver = raw_claims.get("pwd_ver")
    if token_pwd_ver:
        current_pwd_ver = compute_password_fingerprint(getattr(user, "hashed_password", None))
        if not current_pwd_ver or not hmac.compare_digest(str(token_pwd_ver), current_pwd_ver):
            raise HTTPException(
                status_code=status.HTTP_401_UNAUTHORIZED,
                detail="登录凭证已失效，请重新登录",
                headers={"WWW-Authenticate": "Bearer"},
            )
    else:
        # 存量未携带 pwd_ver 的旧令牌，按改密时间戳吊销（新签发令牌已携带 pwd_ver 精确绑定密码版本，避免同秒重登被整型 iat 截断误杀）
        revoked_before = get_user_token_revoked_before(user.id, user.name)
        if revoked_before is not None:
            raw_iat = raw_claims.get("iat")
            try:
                iat_ts = float(raw_iat) if raw_iat is not None else 0.0
            except (TypeError, ValueError):
                iat_ts = 0.0
            if iat_ts < revoked_before:
                raise HTTPException(
                    status_code=status.HTTP_401_UNAUTHORIZED,
                    detail="登录凭证已失效，请重新登录",
                    headers={"WWW-Authenticate": "Bearer"},
                )

    is_canonical_admin = bool(user.is_superuser and user.name == settings.SUPERUSER)
    if require_admin and not is_canonical_admin:
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="用户权限不足",
        )

    token_payload.username = user.name
    token_payload.super_user = is_canonical_admin
    return token_payload


def __verify_token(token: str, purpose: Optional[str] = "authentication") -> schemas.TokenPayload:
    """
    使用 JWT Token 进行身份认证、校验数据库用户活跃态与改密吊销状态。
    """
    token_payload, raw_payload = _decode_jwt_payload(token=token, purpose=purpose)
    return _validate_active_user_for_token(token_payload, raw_payload)


def verify_token(
        request: Request,
        response: Response,
        jwt_token: Annotated[str | None, Security(oauth2_scheme_manual_error)],
        api_key: Annotated[str | None, Security(__get_api_key)],
        api_token: Annotated[str | None, Security(__get_api_token)],
) -> schemas.TokenPayload:
    """
    验证 JWT 令牌并自动处理 resource_token 写入

    如果缺少JWT令牌再尝试用API令牌鉴权

    :param request: 请求对象，用于访问 Cookie 和请求信息
    :param response: 响应对象，用于设置 Cookie
    :param jwt_token: 从 Authorization 头部获取的 JWT 令牌
    :param api_key: 从 查询参数`apikey` 或 请求头`X-API-KEY` 获取 API Token
    :param api_token: 从 查询参数`token` 获取 API Token
    :return: 解析后的 TokenPayload
    :raises HTTPException: 如果令牌无效或用途不匹配
    """
    if jwt_token:
        # 验证并解析 JWT 认证令牌（含 DB 活跃态与改密吊销校验）
        token_payload, raw_payload = _decode_jwt_payload(
            token=jwt_token, purpose="authentication"
        )
        payload = _validate_active_user_for_token(token_payload, raw_payload)
        if hasattr(request, "state"):
            request.state.auth_method = "jwt"

        # 如果没有 resource_token，生成并写入到 Cookie
        set_or_refresh_resource_token_cookie(
            request,
            response,
            payload,
            pwd_ver=raw_payload.get("pwd_ver"),
        )

        return payload
    elif api_key:
        verify_apikey(api_key)
        if hasattr(request, "state"):
            request.state.auth_method = "api_token"
        return __create_superuser_token_payload()
    elif api_token:
        verify_apitoken(api_token)
        if hasattr(request, "state"):
            request.state.auth_method = "api_token"
        return __create_superuser_token_payload()
    else:
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail="Not authenticated",
            headers={"WWW-Authenticate": "Bearer"},
        )


def require_interactive_session(
    request: Request,
    jwt_token: Annotated[str | None, Security(oauth2_scheme_manual_error)] = None,
) -> None:
    """
    限制高危管理操作只能由交互式管理员 JWT 会话调用，
    禁止外部集成 API_TOKEN / X-API-KEY 改密码、改 MFA、读写敏感系统配置或重启升级。
    """
    if getattr(getattr(request, "state", None), "auth_method", None) == "api_token":
        raise HTTPException(
            status_code=status.HTTP_403_FORBIDDEN,
            detail="API 令牌无权执行此敏感管理操作，请使用管理员登录会话",
        )
    if not jwt_token:
        has_api_cred = bool(
            request.headers.get("x-api-key")
            or request.query_params.get("apikey")
            or request.query_params.get("token")
        )
        if has_api_cred:
            raise HTTPException(
                status_code=status.HTTP_403_FORBIDDEN,
                detail="API 令牌无权执行此敏感管理操作，请使用管理员登录会话",
            )


def verify_resource_token(
        resource_token: Annotated[str, Security(resource_token_cookie)]
) -> schemas.TokenPayload:
    """
    验证资源访问令牌（从 Cookie 中获取），并回查数据库确认用户处于活跃状态且未被吊销。
    :param resource_token: 从 Cookie 中获取的资源访问令牌
    :return: 解析后的 TokenPayload
    :raises HTTPException: 如果资源访问令牌无效
    """
    return __verify_token(token=resource_token, purpose="resource")


def verify_resource_admin(
    resource_token: Annotated[str, Security(resource_token_cookie)],
) -> schemas.TokenPayload:
    """
    验证管理员级资源访问令牌（从 Cookie 获取），要求数据库用户为活跃 canonical admin。
    """
    token_payload, raw_payload = _decode_jwt_payload(
        token=resource_token, purpose="resource"
    )
    return _validate_active_user_for_token(
        token_payload,
        raw_payload,
        require_admin=True,
    )


def __verify_key(key: str | None, expected_key: str, key_type: str) -> str:
    """
    通用的 API Key 或 Token 验证函数（使用恒定时间比对防时序侧信道）。
    :param key: 从请求中获取的 API Key 或 Token
    :param expected_key: 系统配置中的期望值，用于验证的 API Key 或 Token
    :param key_type: 键的类型（例如 "API_KEY" 或 "API_TOKEN"），用于错误消息
    :return: 返回校验通过的 API Key 或 Token
    :raises HTTPException: 如果校验不通过，抛出 401 错误
    """
    if not key or not expected_key or not hmac.compare_digest(str(key), str(expected_key)):
        raise HTTPException(
            status_code=status.HTTP_401_UNAUTHORIZED,
            detail=f"{key_type} 校验不通过"
        )
    return key


def verify_apitoken(token: Annotated[str | None, Security(__get_api_token)]) -> str:
    """
    使用 API Token 进行受信第三方集成认证。

    校验值来自 settings.API_TOKEN；通过后只确认集成凭据有效，不生成 per-user 权限上下文。
    :param token: API Token，从 URL 查询参数中获取 token=xxx
    :return: 返回校验通过的 API Token
    """
    return __verify_key(token, settings.API_TOKEN, "token")


def verify_apikey(apikey: Annotated[str | None, Security(__get_api_key)]) -> str:
    """
    使用 API Key 形式进行受信第三方集成认证。

    请求字段名兼容 API Key，实际校验值来自 settings.API_TOKEN，不生成 per-user 权限上下文。
    :param apikey: API Key，从 URL 查询参数中获取 apikey=xxx，或请求头中获取 X-API-KEY=xxx
    :return: 返回校验通过的 API Key
    """
    return __verify_key(apikey, settings.API_TOKEN, "apikey")


def verify_password(plain_password: str, hashed_password: str) -> bool:
    return pwd_context.verify(plain_password, hashed_password)


def get_password_hash(password: str) -> str:
    return pwd_context.hash(password)


def decrypt(data: bytes, key: bytes) -> Optional[bytes]:
    """
    解密二进制数据
    """
    fernet = Fernet(key)
    try:
        return fernet.decrypt(data)
    except Exception as e:
        logger.error(f"解密失败：{str(e)} - {traceback.format_exc()}")
        return None


def encrypt_message(message: str, key: bytes) -> str:
    """
    使用给定的key对消息进行加密，并返回加密后的字符串
    """
    f = Fernet(key)
    encrypted_message = f.encrypt(message.encode())
    return encrypted_message.decode()


def hash_sha256(message: str) -> str:
    """
    对字符串做hash运算
    """
    return hashlib.sha256(message.encode()).hexdigest()


def aes_decrypt(data: str, key: str) -> str:
    """
    AES解密（按 UTF-8 字节与标准 PKCS7 去填充，兼容多字节中文内容）
    """
    if not data:
        return ""
    raw = base64.b64decode(data)
    if len(raw) < AES.block_size * 2:
        return ""
    iv = raw[:AES.block_size]
    encrypted = raw[AES.block_size:]
    # 使用AES-CBC解密
    cipher = AES.new(key.encode("utf-8"), AES.MODE_CBC, iv)
    result = cipher.decrypt(encrypted)
    try:
        return unpad(result, AES.block_size).decode("utf-8")
    except (ValueError, UnicodeDecodeError):
        return ""


def aes_encrypt(data: str, key: str) -> str:
    """
    AES加密（先编码为 UTF-8 字节再执行标准 PKCS7 填充，避免多字节字符长度错位）
    """
    if not data:
        return ""
    # 使用AES-CBC加密
    cipher = AES.new(key.encode("utf-8"), AES.MODE_CBC)
    # 按 UTF-8 字节执行 PKCS7 填充
    padded = pad(data.encode("utf-8"), AES.block_size)
    result = cipher.encrypt(padded)
    # 使用base64编码
    return base64.b64encode(cipher.iv + result).decode("utf-8")


def nexusphp_encrypt(data_str: str, key: bytes) -> str:
    """
    NexusPHP加密
    """
    # 生成16字节长的随机字符串
    iv = os.urandom(16)
    # 对向量进行 Base64 编码
    iv_base64 = base64.b64encode(iv)
    # 加密数据
    cipher = AES.new(key, AES.MODE_CBC, iv)
    ciphertext = cipher.encrypt(pad(data_str.encode(), AES.block_size))
    ciphertext_base64 = base64.b64encode(ciphertext)
    # 对向量的字符串表示进行签名
    mac = hmac.new(key, msg=iv_base64 + ciphertext_base64, digestmod=hashlib.sha256).hexdigest()
    # 构造 JSON 字符串
    json_str = json.dumps({
        'iv': iv_base64.decode(),
        'value': ciphertext_base64.decode(),
        'mac': mac,
        'tag': ''
    })

    # 对 JSON 字符串进行 Base64 编码
    return base64.b64encode(json_str.encode()).decode()

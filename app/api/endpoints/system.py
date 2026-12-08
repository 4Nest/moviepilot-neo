import ast
import asyncio
import copy
import hmac
import ipaddress
import os
import json
import re
import tempfile
import zipfile
from collections import deque
from contextlib import nullcontext
from datetime import datetime
import threading
import time
import weakref
from pathlib import Path
from typing import Any, Literal, Optional, Union, Annotated
from urllib.parse import urljoin, urlparse
from uuid import uuid4

import aiofiles
import anyio
import pillow_avif  # noqa 用于自动注册AVIF支持
from anyio import Path as AsyncPath
from app.helper.sites import SitesHelper  # noqa  # noqa
from fastapi import APIRouter, Body, Depends, HTTPException, Header, Query, Request, Response
from fastapi.responses import JSONResponse, StreamingResponse
import requests
from jinja2 import TemplateSyntaxError, nodes as jinja_nodes
from jinja2.sandbox import ImmutableSandboxedEnvironment
from pydantic import BaseModel, TypeAdapter, ValidationError

from app import schemas
from app.chain.media import MediaChain
from app.utils.scraping import sanitize_scraping_switchs
from app.chain._subscribe_state import (
    SUBSCRIBE_BACKFILL_FIELDS,
    normalize_subscribe_media_type,
)
from app.chain.mediaserver import MediaServerChain
from app.chain.search import SearchChain
from app.chain.system import SystemChain
from app.core.config import (
    SENSITIVE_READ_BLOCKLIST,
    SENSITIVE_WRITE_BLOCKLIST,
    global_vars,
    settings,
)
from app.core.event import eventmanager
from app.core.metainfo import MetaInfo
from app.core.module import ModuleManager
from app.core import security as core_security
from app.core.security import verify_apitoken, verify_resource_token
from app.db.models import User
from app.db.systemconfig_oper import SystemConfigOper
from app.db.user_oper import (
    get_current_active_user_async,
    get_current_admin,
    get_current_admin_async,
)
from app.helper.directory import validate_download_save_path
from app.helper.image import ImageHelper
from app.helper.locale import LocaleHelper
from app.helper.log import LogHelper, build_filter_criteria, normalize_scope_identifier
from app.helper.market import (
    PLUGIN_MARKET_WIKI_URL,
    extract_plugin_market_repos_from_wiki,
    merge_plugin_market_repos,
    split_plugin_market_repo_urls,
)
from app.helper.message import MessageHelper, MessageTemplateHelper
from app.helper.progress import ProgressHelper
from app.helper.rule import RuleHelper
from app.helper.server import MoviePilotServerHelper
from app.helper.system import SystemHelper
from app.helper.torrent import normalize_filter_pattern
from app.log import NonBlockingFileHandler, logger
from app.scheduler import Scheduler
from app.schemas import ConfigChangeEventData
from app.schemas.subscribe import validate_subscribe_regex_pattern
from app.schemas.types import ContentType, MediaType, MessageChannel, SystemConfigKey, EventType
from app.utils.crypto import HashUtils
from app.utils.http import RequestUtils, AsyncRequestUtils
from app.utils import rust_accel
from app.utils.security import SecurityUtils
from app.utils.url import UrlUtils
from version import APP_VERSION

require_interactive_session = getattr(
    core_security,
    "require_interactive_session",
    lambda *_args, **_kwargs: None,
)
verify_resource_admin = getattr(
    core_security,
    "verify_resource_admin",
    verify_resource_token,
)

router = APIRouter()

_NETTEST_REDIRECT_STATUS_CODES = {301, 302, 303, 307, 308}
_PUBLIC_SYSTEM_CONFIG_KEYS = {
    item.value: item
    for item in (
        SystemConfigKey.Directories,
        SystemConfigKey.Storages,
        SystemConfigKey.IndexerSites,
        SystemConfigKey.UserFilterRuleGroups,
        SystemConfigKey.CustomFilterRules,
        SystemConfigKey.SearchFilterRuleGroups,
        SystemConfigKey.EpisodeFormatRuleTable,
        SystemConfigKey.DefaultMovieSubscribeConfig,
        SystemConfigKey.DefaultTvSubscribeConfig,
        SystemConfigKey.FollowSubscribers,
    )
}
_PUBLIC_SETTINGS_KEYS = {"PLUGIN_MARKET"}
_LOG_DOWNLOAD_LIMIT = 10
_LOG_DOWNLOAD_NAME_PATTERN = re.compile(r"^[A-Za-z0-9_-]+$")
_LOG_DOWNLOAD_CHUNK_SIZE = 64 * 1024
_LOG_DOWNLOAD_SPOOL_MAX_SIZE = 2 * 1024 * 1024
_LOG_SSE_POLL_INTERVAL = 0.5
_LOG_SSE_HEARTBEAT_INTERVAL = 15.0
_LOG_SSE_BATCH_INTERVAL = 0.1
_LOG_SSE_BATCH_SIZE = 50
_LOG_SSE_IDLE_CHECK_INTERVAL = 0.5
_LOG_HISTORY_MAX_BYTES = 100 * 1024
_LOG_REVERSE_CHUNK_SIZE = 64 * 1024
_SECRET_MASK = "********"
_NOTIFICATION_SECRET_FIELDS = {
    "telegram": {"TELEGRAM_TOKEN"},
    "wechat": {
        "WECHAT_APP_SECRET",
        "WECHAT_TOKEN",
        "WECHAT_ENCODING_AESKEY",
        "WECHAT_BOT_SECRET",
    },
    "apppush": {"PUSH_RELAY_KEY"},
}
_NOTIFICATION_ENDPOINT_FIELDS = {
    "telegram": ("API_URL",),
    "wechat": ("WECHAT_PROXY", "WECHAT_BOT_WS_URL"),
    "apppush": ("PUSH_SERVER_URL",),
}
_OFFICIAL_NOTIFICATION_HOSTS = frozenset(
    {
        "api.telegram.org",
        "qyapi.weixin.qq.com",
    }
)
_FORBIDDEN_NOTIFICATION_NETWORKS = (
    ipaddress.ip_network("169.254.0.0/16"),     # IPv4 链路本地 / AWS/GCP/Azure 元数据
    ipaddress.ip_network("100.100.100.200/32"),  # 阿里云云元数据
    ipaddress.ip_network("fe80::/10"),          # IPv6 链路本地
    ipaddress.ip_network("127.0.0.0/8"),        # IPv4 回环
    ipaddress.ip_network("::1/128"),            # IPv6 回环
    ipaddress.ip_network("0.0.0.0/8"),          # 未指定 / 本网络
    ipaddress.ip_network("::/128"),             # IPv6 未指定
)
_TEMPLATE_MAX_LENGTH = 32 * 1024
_FORBIDDEN_TEMPLATE_NAMES = frozenset(
    {
        "__import__",
        "eval",
        "exec",
        "open",
        "compile",
        "globals",
        "locals",
        "vars",
        "getattr",
        "setattr",
        "delattr",
        "cycler",
        "joiner",
        "namespace",
        "lipsum",
        "range",
        "config",
        "request",
        "self",
    }
)
_FORBIDDEN_TEMPLATE_FILTERS = frozenset(
    {
        "attr",
        "map",
        "selectattr",
        "rejectattr",
        "groupby",
        "sort",
        "unique",
        "min",
        "max",
    }
)
_ALLOWED_TEMPLATE_METHODS = frozenset(
    {
        "lower",
        "upper",
        "strip",
        "lstrip",
        "rstrip",
        "replace",
        "split",
        "rsplit",
        "join",
        "startswith",
        "endswith",
        "zfill",
        "title",
        "capitalize",
        "get",
        "keys",
        "values",
        "items",
        "isdigit",
        "isnumeric",
        "isalpha",
        "isalnum",
        "count",
        "append",
        "extend",
    }
)
_ALLOWED_TEMPLATE_FUNCTIONS = frozenset({"str", "int", "float", "len", "min", "max", "abs", "round", "bool"})
_FORBIDDEN_TEMPLATE_NODE_TYPES = (
    jinja_nodes.Import,
    jinja_nodes.FromImport,
    jinja_nodes.Include,
    jinja_nodes.Extends,
    jinja_nodes.Macro,
    jinja_nodes.CallBlock,
    jinja_nodes.EvalContextModifier,
    jinja_nodes.ScopedEvalContextModifier,
)
_RENAME_TEMPLATE_SETTING_KEYS = frozenset({"MOVIE_RENAME_FORMAT", "TV_RENAME_FORMAT"})
_NOTIFICATION_TEST_COOLDOWN_SECONDS = 5.0
_notification_test_slots = threading.BoundedSemaphore(3)
_notification_test_lock = threading.Lock()
_notification_test_last_attempts: dict[tuple[Any, str], float] = {}
_notification_template_save_thread_lock = threading.Lock()
_notification_template_save_async_locks: "weakref.WeakKeyDictionary[asyncio.AbstractEventLoop, asyncio.Lock]" = (
    weakref.WeakKeyDictionary()
)
_NOTIFICATION_CHANNEL_TYPE_MAP: dict[str, MessageChannel] = {
    "telegram": MessageChannel.Telegram,
    "wechat": MessageChannel.Wechat,
    "apppush": MessageChannel.AppPush,
}
_NOTIFICATION_MODULE_ID_MAP: dict[str, str] = {
    "wechat": "WechatModule",
    "apppush": "AppPushModule",
}


def _get_notification_template_save_lock() -> asyncio.Lock:
    """获取绑定当前事件循环的通知模板保存互斥锁，防止并发读写覆盖并兼容多事件循环测试。"""
    loop = asyncio.get_running_loop()
    with _notification_template_save_thread_lock:
        lock = _notification_template_save_async_locks.get(loop)
        if lock is None:
            lock = asyncio.Lock()
            _notification_template_save_async_locks[loop] = lock
        return lock
_NOTIFICATION_TEST_FAILURE_MESSAGES = {
    "AUTH_FAILED": "通知渠道认证失败，请检查凭证",
    "TARGET_NOT_FOUND": "通知接收目标不存在或当前凭证无权访问",
    "NETWORK_TIMEOUT": "连接通知服务超时，请检查网络或代理",
    "PROXY_ERROR": "连接通知服务的代理不可用",
    "CHANNEL_NOT_READY": "通知渠道未就绪，请检查配置",
    "RATE_LIMITED": "测试发送过于频繁，请稍后重试",
    "UNKNOWN_ERROR": "测试通知发送失败，请检查渠道配置和接收目标",
}


def _notification_test_response(reason: str, status_code: int = 200) -> schemas.Response | JSONResponse:
    """构造不包含第三方原始响应的稳定测试失败结果。"""
    message = _NOTIFICATION_TEST_FAILURE_MESSAGES.get(reason, _NOTIFICATION_TEST_FAILURE_MESSAGES["UNKNOWN_ERROR"])
    if status_code == 200:
        return schemas.Response(success=False, message=message, data={"reason": reason})
    return JSONResponse(
        status_code=status_code,
        content={"success": False, "message": message, "data": {"reason": reason}},
    )


def _classify_notification_test_error(err: Exception) -> str:
    """将传输异常映射为安全、稳定的客户端原因码。"""
    if isinstance(err, requests.exceptions.Timeout):
        return "NETWORK_TIMEOUT"
    if isinstance(err, requests.exceptions.ProxyError):
        return "PROXY_ERROR"
    if isinstance(err, requests.exceptions.ConnectionError):
        return "CHANNEL_NOT_READY"
    return "UNKNOWN_ERROR"


def _begin_notification_test(
    user_id: Any,
    notification: Optional[schemas.NotificationConf] = None,
    channel_key: Optional[str] = None,
) -> bool:
    """原子获取全局发送槽，并登记管理员与渠道冷却时间。"""
    if not channel_key:
        if notification is None:
            channel_key = "default"
        else:
            channel_key = notification.id or f"{notification.type}:{notification.name}"
    key = (user_id, channel_key)
    now = time.monotonic()
    with _notification_test_lock:
        last_attempt = _notification_test_last_attempts.get(key)
        if last_attempt is not None and now - last_attempt < _NOTIFICATION_TEST_COOLDOWN_SECONDS:
            return False
        if not _notification_test_slots.acquire(blocking=False):
            return False
        _notification_test_last_attempts[key] = now
        expired_before = now - _NOTIFICATION_TEST_COOLDOWN_SECONDS
        for stale_key, attempted_at in list(_notification_test_last_attempts.items()):
            if attempted_at < expired_before:
                _notification_test_last_attempts.pop(stale_key, None)
        return True


def _ensure_notification_ids(value: Any) -> tuple[Any, bool]:
    """为可识别的存量通知配置补充持久化稳定 ID。"""
    if not isinstance(value, list):
        return value, False
    result = copy.deepcopy(value)
    changed = False
    used_ids: set[str] = set()
    for item in result:
        if not isinstance(item, dict):
            continue
        channel_id = item.get("id")
        if not isinstance(channel_id, str) or not channel_id.strip() or channel_id in used_ids:
            channel_id = uuid4().hex
            item["id"] = channel_id
            changed = True
        used_ids.add(channel_id)
    return result, changed


def _is_secret_field(field: Any) -> bool:
    """识别通知配置中的已知及历史敏感字段。"""
    if not isinstance(field, str):
        return False
    upper_field = field.upper()
    return upper_field.endswith(("_TOKEN", "_SECRET", "_PASSWORD", "_API_KEY", "_AESKEY", "_KEY"))


def _mask_notification_item(item: dict) -> dict:
    """复制并遮罩一条通知配置，未知敏感字段同样不得回显。"""
    masked = copy.deepcopy(item)
    config = masked.get("config")
    if isinstance(config, dict):
        for field, value in config.items():
            if value not in (None, "") and _is_secret_field(field):
                config[field] = _SECRET_MASK
    return masked


def _notification_validation_errors(item: Any) -> list[str]:
    """生成不包含原始输入值的存量配置诊断。"""
    if not isinstance(item, dict):
        return ["配置必须是对象"]
    try:
        schemas.NotificationConf.model_validate(item)
        return []
    except ValidationError as err:
        return [
            f"{'.'.join(str(part) for part in error['loc'])}：{error['msg']}"
            for error in err.errors(include_input=False)
        ]


def _present_notification_settings(value: Any) -> tuple[list[dict], list[dict]]:
    """返回浏览器可见的脱敏配置及存量非法项诊断。"""
    value, _ = _ensure_notification_ids(value)
    if not isinstance(value, list):
        return [], [{"id": "invalid-root", "name": "通知配置", "errors": ["配置必须是列表"]}]
    visible: list[dict] = []
    invalid: list[dict] = []
    for index, item in enumerate(value):
        errors = _notification_validation_errors(item)
        if isinstance(item, dict):
            masked = _mask_notification_item(item)
            visible.append(masked)
            channel_id = str(masked.get("id") or f"invalid-{index}")
            name = str(masked.get("name") or f"无效通知配置 {index + 1}")
        else:
            channel_id = f"invalid-{index}"
            name = f"无效通知配置 {index + 1}"
        if errors:
            invalid.append({"id": channel_id, "name": name, "errors": errors})
    return visible, invalid


def _normalize_endpoint_url(value: Any) -> str:
    """规范化通知渠道的目标服务地址，用于比对是否被篡改。"""
    if value is None:
        return ""
    return str(value).strip().rstrip("/").lower()


def _is_forbidden_notification_ip(addr: Any) -> bool:
    """
    判断解析出的 IP（含 IPv4-mapped IPv6）是否属于通知测试绝对禁区：
    云元数据、链路本地、回环、未指定、多播及保留地址均不可被任何配置放行。
    """
    candidates = [addr]
    ipv4_mapped = getattr(addr, "ipv4_mapped", None)
    if ipv4_mapped is not None:
        candidates.append(ipv4_mapped)
    for candidate in candidates:
        if (
            candidate.is_loopback
            or candidate.is_link_local
            or candidate.is_unspecified
            or candidate.is_multicast
            or candidate.is_reserved
        ):
            return True
        if any(candidate in net for net in _FORBIDDEN_NOTIFICATION_NETWORKS):
            return True
    return False


def _is_ip_in_allowed_private_networks(addr: Any, networks: list) -> bool:
    """判断单个 IP（含 IPv4-mapped IPv6）是否命中用户显式允许的私网网段。"""
    if not networks:
        return False
    candidates = [addr]
    ipv4_mapped = getattr(addr, "ipv4_mapped", None)
    if ipv4_mapped is not None:
        candidates.append(ipv4_mapped)
    for candidate in candidates:
        if any(candidate in net for net in networks):
            return True
    return False


def _validate_notification_endpoint_url(
    url: Any,
    *,
    allowed_schemes: tuple[str, ...] = ("https", "http"),
    field_name: str = "服务地址",
) -> Optional[str]:
    """
    校验通知测试与保存中自定义目标服务 URL，阻断非授权协议、凭据嵌套及未授权私网/回环/云元数据 SSRF；
    支持通过 NOTIFICATION_ALLOWED_PRIVATE_RANGES（兼容 IMAGE_PROXY_ALLOWED_PRIVATE_RANGES）
    显式放行 NAS/Docker 内网反代等受控私网网段，同时始终拦截云元数据与回环禁区。
    """
    if url is None:
        return None
    raw = str(url).strip()
    if not raw:
        return None
    parsed = urlparse(raw)
    scheme = (parsed.scheme or "").lower()
    if scheme not in allowed_schemes or not parsed.netloc:
        raise HTTPException(
            status_code=422,
            detail=f"{field_name}必须使用 {'/'.join(allowed_schemes)} 协议且包含有效主机",
        )
    if parsed.username or parsed.password:
        raise HTTPException(
            status_code=422,
            detail=f"{field_name}不允许携带账号凭据",
        )
    hostname = (parsed.hostname or "").lower()
    if not hostname:
        raise HTTPException(status_code=422, detail=f"{field_name}主机名无效")
    if hostname in _OFFICIAL_NOTIFICATION_HOSTS:
        if scheme != "https":
            raise HTTPException(status_code=422, detail=f"{field_name}官方地址必须使用 HTTPS")
        return raw.rstrip("/")
    if hostname in {"localhost", "localhost.localdomain"}:
        raise HTTPException(status_code=422, detail=f"{field_name}禁止指向本地或内网地址")

    addresses = SecurityUtils._hostname_addresses(hostname)
    if not addresses:
        raise HTTPException(
            status_code=422,
            detail=f"{field_name}禁止指向私网、回环或不可解析地址",
        )
    if any(_is_forbidden_notification_ip(addr) for addr in addresses):
        raise HTTPException(
            status_code=422,
            detail=f"{field_name}禁止指向回环、链路本地或云元数据地址",
        )
    if not all(addr.is_global for addr in addresses):
        configured_ranges = [
            *(getattr(settings, "NOTIFICATION_ALLOWED_PRIVATE_RANGES", None) or []),
            *(getattr(settings, "IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", None) or []),
        ]
        allowed_networks = SecurityUtils._parse_ip_networks(configured_ranges)
        if not allowed_networks or not all(
            addr.is_global or _is_ip_in_allowed_private_networks(addr, allowed_networks)
            for addr in addresses
        ):
            raise HTTPException(
                status_code=422,
                detail=(
                    f"{field_name}禁止指向私网、回环或不可解析地址"
                    "（如为自建内网反代，请将对应网段加入 NOTIFICATION_ALLOWED_PRIVATE_RANGES）"
                ),
            )
    return raw.rstrip("/")


def _validate_jinja2_template_safety(template_text: str, label: str) -> None:
    """
    使用受限 ImmutableSandboxedEnvironment 对用户可配置 Jinja2 模板执行 AST 安全审计，
    统一复用 notification_template_editor 规则，拦截 SSTI、动态下标、属性类过滤器及内存膨胀 DoS。
    """
    from app.helper.notification_template_editor import (
        _build_template_parse_env,
        audit_jinja2_template_ast,
    )

    if not isinstance(template_text, str):
        raise HTTPException(status_code=422, detail=f"{label}必须为字符串")
    if len(template_text) > _TEMPLATE_MAX_LENGTH:
        raise HTTPException(status_code=422, detail=f"{label}长度超过上限（{_TEMPLATE_MAX_LENGTH} 字符）")

    sandbox_env = _build_template_parse_env()
    try:
        parsed_ast = sandbox_env.parse(template_text)
    except TemplateSyntaxError as err:
        raise HTTPException(
            status_code=422,
            detail=f"{label} 第 {err.lineno} 行语法错误：{err.message}",
        ) from err

    violations = audit_jinja2_template_ast(
        parsed_ast,
        line_count=max(1, template_text.count("\n") + 1),
    )
    if violations:
        raise HTTPException(
            status_code=422,
            detail=f"{label} {violations[0]['message']}",
        )


def _sanitize_public_storages(value: Any) -> Any:
    """
    脱敏公开读取的存储列表，仅投影 type 与 name 字段，严禁向普通用户返回 config 凭据。
    """
    if not isinstance(value, list):
        return value
    sanitized = []
    for item in value:
        if not isinstance(item, dict):
            continue
        sanitized.append(
            {
                "type": item.get("type"),
                "name": item.get("name"),
            }
        )
    return sanitized


def _preserve_missing_storage_configs(value: Any, saved_value: Any) -> Any:
    """
    保存存储列表时，若某条目未携带 config 字段（为 None），保底沿用库中同 type 原有配置，
    避免兼容期前端从脱敏公开列表回写时意外清空凭据。
    """
    if not isinstance(value, list) or not isinstance(saved_value, list):
        return value
    saved_by_type = {
        item.get("type"): item.get("config")
        for item in saved_value
        if isinstance(item, dict) and item.get("type") and isinstance(item.get("config"), dict)
    }
    merged = copy.deepcopy(value)
    for item in merged:
        if not isinstance(item, dict):
            continue
        if item.get("config") is None and item.get("type") in saved_by_type:
            item["config"] = copy.deepcopy(saved_by_type[item["type"]])
    return merged


def _restore_notification_secrets(value: Any, saved_value: Any) -> list[dict]:
    """
    按稳定 ID 恢复遮罩凭证，并拒绝无法绑定到原渠道或篡改目标服务地址的遮罩值。
    """
    if not isinstance(value, list):
        raise HTTPException(status_code=422, detail="通知渠道配置必须是列表")
    value, _ = _ensure_notification_ids(value)
    saved_value, _ = _ensure_notification_ids(saved_value)
    saved_by_id = {
        item.get("id"): item
        for item in (saved_value or [])
        if isinstance(item, dict) and item.get("id")
    }
    for item in value:
        if not isinstance(item, dict):
            continue
        channel_type = item.get("type")
        config = item.get("config")
        if not isinstance(config, dict):
            continue
        saved_item = saved_by_id.get(item.get("id"))
        saved_config = saved_item.get("config", {}) if isinstance(saved_item, dict) else {}
        secret_fields = _NOTIFICATION_SECRET_FIELDS.get(channel_type, set())
        uses_masked_secret = any(config.get(field) == _SECRET_MASK for field in secret_fields)
        if uses_masked_secret:
            # 若目标服务地址与已保存配置不一致，严禁还原遮罩凭据，防凭据被外发到攻击者主机
            for endpoint_field in _NOTIFICATION_ENDPOINT_FIELDS.get(channel_type, ()):
                requested_endpoint = _normalize_endpoint_url(config.get(endpoint_field))
                saved_endpoint = _normalize_endpoint_url(
                    saved_config.get(endpoint_field) if isinstance(saved_config, dict) else None
                )
                if requested_endpoint != saved_endpoint:
                    raise HTTPException(
                        status_code=422,
                        detail=f"修改 {endpoint_field} 后必须重新填写明文凭证，禁止复用已保存的遮罩凭证",
                    )
        for field in secret_fields:
            if config.get(field) != _SECRET_MASK:
                continue
            saved_secret = saved_config.get(field) if isinstance(saved_config, dict) else None
            if not saved_secret or not saved_item or saved_item.get("type") != channel_type:
                raise HTTPException(status_code=422, detail=f"通知渠道 {item.get('name') or item.get('id')} 的凭证已失效，请重新填写")
            config[field] = saved_secret
    return value
_SETTING_VALUE_ADAPTERS = {
    SystemConfigKey.Notifications.value: TypeAdapter(list[schemas.NotificationConf]),
    SystemConfigKey.NotificationSwitchs.value: TypeAdapter(list[schemas.NotificationSwitchConf]),
    SystemConfigKey.NotificationTemplates.value: TypeAdapter(dict[str, str]),
    SystemConfigKey.NotificationSendTime.value: TypeAdapter(
        schemas.NotificationTimePeriod | list[schemas.NotificationTimePeriod]
    ),
    SystemConfigKey.Downloaders.value: TypeAdapter(list[schemas.DownloaderConf]),
    SystemConfigKey.MediaServers.value: TypeAdapter(list[schemas.MediaServerConf]),
    SystemConfigKey.Storages.value: TypeAdapter(list[schemas.StorageConf]),
    SystemConfigKey.Directories.value: TypeAdapter(list[schemas.TransferDirectoryConf]),
}


_SUBSCRIBE_CONFIG_REGEX_FIELDS = (
    ("include", "包含"),
    ("exclude", "排除"),
    ("quality", "质量"),
    ("resolution", "分辨率"),
    ("effect", "特效"),
    ("filter", "过滤规则"),
)


def _validate_subscribe_rule_mapping(
    mapping: dict[str, Any],
    *,
    prefix: str,
) -> dict[str, Any]:
    """校验订阅默认配置或二级分类规则中的正则表达式与保存路径安全性。"""
    cleaned = dict(mapping)
    for field_name, field_label in _SUBSCRIBE_CONFIG_REGEX_FIELDS:
        raw_pattern = cleaned.get(field_name)
        if raw_pattern is None or (isinstance(raw_pattern, str) and not raw_pattern.strip()):
            continue
        if not isinstance(raw_pattern, str):
            raise HTTPException(status_code=422, detail=f"{prefix}{field_label}必须为字符串")
        candidate = raw_pattern.strip()
        if field_name in ("quality", "resolution", "effect"):
            candidate = normalize_filter_pattern(field_name, candidate) or candidate
        try:
            validate_subscribe_regex_pattern(field_label, candidate)
        except ValueError as err:
            raise HTTPException(status_code=422, detail=f"{prefix}{err}") from err
    raw_save_path = cleaned.get("save_path")
    if raw_save_path is not None:
        if not isinstance(raw_save_path, str):
            raise HTTPException(status_code=422, detail=f"{prefix}保存路径必须为字符串")
        trimmed_path = raw_save_path.strip()
        if trimmed_path:
            # 允许配置中的 {name} 模板变量，校验时用安全占位片段验证允许目录范围与穿越防护
            probe_path = trimmed_path.replace("{name}", "sample")
            try:
                validate_download_save_path(probe_path)
            except ValueError as err:
                raise HTTPException(status_code=422, detail=f"{prefix}保存路径无效：{err}") from err
            cleaned["save_path"] = trimmed_path
        else:
            cleaned["save_path"] = None
    return cleaned


def _validate_subscribe_setting_value(key: str, value: Any) -> Any:
    """校验订阅自动填充与默认订阅相关系统配置，拦截非法正则、越权路径与未知回填字段。"""
    if value is None:
        return None
    if key == SystemConfigKey.SubscribeDownloadBackfill.value:
        if not isinstance(value, list):
            raise HTTPException(status_code=422, detail="订阅下载回填配置必须是字段列表")
        allowed = set(SUBSCRIBE_BACKFILL_FIELDS)
        validated_fields: list[str] = []
        for item in value:
            if not isinstance(item, str) or item.strip() not in allowed:
                raise HTTPException(
                    status_code=422,
                    detail=f"订阅下载回填包含不支持的字段：{item}",
                )
            field_name = item.strip()
            if field_name not in validated_fields:
                validated_fields.append(field_name)
        return validated_fields

    if key in (
        SystemConfigKey.DefaultMovieSubscribeConfig.value,
        SystemConfigKey.DefaultTvSubscribeConfig.value,
    ):
        if not isinstance(value, dict):
            raise HTTPException(status_code=422, detail="默认订阅规则必须是字典格式")
        return _validate_subscribe_rule_mapping(value, prefix="默认订阅规则：")

    if key == SystemConfigKey.SubscribeCategoryRules.value:
        if not isinstance(value, list):
            raise HTTPException(status_code=422, detail="分类订阅规则必须是列表格式")
        validated_rules: list[dict[str, Any]] = []
        valid_types = {MediaType.MOVIE.value, MediaType.TV.value}
        for idx, rule in enumerate(value, start=1):
            if not isinstance(rule, dict):
                raise HTTPException(status_code=422, detail=f"分类订阅规则第 {idx} 条必须是对象")
            checked = _validate_subscribe_rule_mapping(rule, prefix=f"分类订阅规则第 {idx} 条：")
            raw_type = checked.get("type")
            if raw_type is not None and str(raw_type).strip():
                normalized_type = normalize_subscribe_media_type(str(raw_type))
                if normalized_type not in valid_types:
                    raise HTTPException(
                        status_code=422,
                        detail=f"分类订阅规则第 {idx} 条媒体类型无效：{raw_type}",
                    )
                checked["type"] = normalized_type
            raw_categories = checked.get("categories")
            if raw_categories is not None and not isinstance(raw_categories, list):
                raise HTTPException(
                    status_code=422,
                    detail=f"分类订阅规则第 {idx} 条分类列表格式无效",
                )
            validated_rules.append(checked)
        return validated_rules

    return value


def _validate_setting_value(key: str, value: Any) -> Any:
    """按配置键校验高风险系统设置，并转换为可持久化 JSON 数据。"""
    if key == SystemConfigKey.ScrapingSwitchs.value:
        if value is None:
            return None
        if not isinstance(value, dict):
            raise HTTPException(status_code=422, detail="刮削开关设置必须是字典格式")
        sanitized = sanitize_scraping_switchs(value)
        if sanitized.dropped_keys:
            logger.warning(
                f"保存 ScrapingSwitchs 时已忽略不支持的刮削项：{', '.join(sorted(sanitized.dropped_keys))}"
            )
        if sanitized.downgraded_items:
            logger.warning(
                f"保存 ScrapingSwitchs 时已降级不兼容策略：{', '.join(sorted(sanitized.downgraded_items))}"
            )
        return sanitized.cleaned
    if key in (
        SystemConfigKey.SubscribeCategoryRules.value,
        SystemConfigKey.DefaultMovieSubscribeConfig.value,
        SystemConfigKey.DefaultTvSubscribeConfig.value,
        SystemConfigKey.SubscribeDownloadBackfill.value,
    ):
        return _validate_subscribe_setting_value(key, value)
    adapter = _SETTING_VALUE_ADAPTERS.get(key)
    if adapter is None or value is None:
        return value
    try:
        validated = adapter.validate_python(value)
    except ValidationError as err:
        raise HTTPException(
            status_code=422,
            detail=err.errors(include_input=False),
        ) from err

    if key == SystemConfigKey.Notifications.value:
        names = [item.name for item in validated]
        if len(names) != len(set(names)):
            raise HTTPException(status_code=422, detail="通知渠道名称不能重复")
    elif key == SystemConfigKey.NotificationSwitchs.value:
        types = [item.type for item in validated]
        if len(types) != len(set(types)):
            raise HTTPException(status_code=422, detail="通知场景不能重复")
    elif key == SystemConfigKey.NotificationTemplates.value:
        allowed_types = {item.value for item in ContentType}
        unknown_types = set(validated) - allowed_types
        if unknown_types:
            raise HTTPException(
                status_code=422,
                detail=f"未知通知模板：{', '.join(sorted(unknown_types))}",
            )
        allowed_fields = {
            "title",
            "text",
            "image",
            "link",
            "parse_mode",
            "telegram_rich_html",
            "telegram_rich_markdown",
        }
        for template_type, template_content in validated.items():
            if len(template_content) > _TEMPLATE_MAX_LENGTH:
                raise HTTPException(
                    status_code=422,
                    detail=f"通知模板 {template_type} 长度超过上限（{_TEMPLATE_MAX_LENGTH} 字符）",
                )
            try:
                template_value = ast.literal_eval(template_content)
            except (SyntaxError, ValueError) as err:
                raise HTTPException(
                    status_code=422,
                    detail=f"通知模板 {template_type} 必须是字典格式",
                ) from err
            if not isinstance(template_value, dict):
                raise HTTPException(
                    status_code=422,
                    detail=f"通知模板 {template_type} 必须是字典格式",
                )
            if not all(isinstance(field_key, str) for field_key in template_value):
                raise HTTPException(
                    status_code=422,
                    detail=f"通知模板 {template_type} 字典的键必须为字符串",
                )
            unknown_fields = set(template_value) - allowed_fields
            if unknown_fields:
                raise HTTPException(
                    status_code=422,
                    detail=f"通知模板 {template_type} 包含未知字段：{', '.join(sorted(map(str, unknown_fields)))}",
                )
            for field_name, field_tpl in template_value.items():
                if field_tpl is not None and not isinstance(field_tpl, str):
                    raise HTTPException(
                        status_code=422,
                        detail=f"通知模板 {template_type}.{field_name} 必须为字符串",
                    )
                if isinstance(field_tpl, str):
                    _validate_jinja2_template_safety(
                        field_tpl,
                        f"通知模板 {template_type}.{field_name}",
                    )
                    if field_name == "telegram_rich_html" and field_tpl.strip():
                        from app.helper.notification_template_editor import (
                            validate_rich_html_template_for_setting,
                        )

                        rich_errors = validate_rich_html_template_for_setting(
                            template_type,
                            field_tpl,
                            safety_validator=_validate_jinja2_template_safety,
                        )
                        if rich_errors:
                            first_err = rich_errors[0]
                            raise HTTPException(
                                status_code=422,
                                detail=(
                                    f"通知模板 {template_type}.telegram_rich_html"
                                    f" 第 {first_err['line']} 行：{first_err['message']}"
                                ),
                            )

    return adapter.dump_python(validated, mode="json", exclude_none=True)


def _validate_notification_test_endpoints(conf: schemas.NotificationConf) -> None:
    """在发起测试通知出站连接前校验自定义通知服务地址安全性。"""
    if conf.type == "telegram":
        raw_api_url = conf.config.get("API_URL")
        if raw_api_url:
            _validate_notification_endpoint_url(
                raw_api_url,
                allowed_schemes=("https", "http"),
                field_name="Telegram API_URL",
            )
    elif conf.type == "wechat":
        raw_proxy = conf.config.get("WECHAT_PROXY")
        if raw_proxy:
            _validate_notification_endpoint_url(
                raw_proxy,
                allowed_schemes=("https", "http"),
                field_name="企业微信代理地址 WECHAT_PROXY",
            )
        raw_ws = conf.config.get("WECHAT_BOT_WS_URL")
        if raw_ws:
            _validate_notification_endpoint_url(
                raw_ws,
                allowed_schemes=("wss", "ws"),
                field_name="企业微信机器人地址 WECHAT_BOT_WS_URL",
            )
    elif conf.type == "apppush":
        raw_push = conf.config.get("PUSH_SERVER_URL")
        if raw_push:
            _validate_notification_endpoint_url(
                raw_push,
                allowed_schemes=("https", "http"),
                field_name="AppPush 服务地址 PUSH_SERVER_URL",
            )


def _send_test_notification(conf: schemas.NotificationConf) -> tuple[bool, Optional[str]]:
    """创建一次性客户端并发送测试消息，返回稳定失败原因。"""
    _validate_notification_test_endpoints(conf)
    if conf.type == "telegram":
        api_url = (conf.config.get("API_URL") or "https://api.telegram.org").rstrip("/")
        token = conf.config["TELEGRAM_TOKEN"]
        chat_id = conf.config["TELEGRAM_CHAT_ID"]
        use_rich = conf.config.get("TELEGRAM_RICH_MESSAGE", True) is not False
        proxies = None if conf.config.get("API_URL") else settings.PROXY
        try:
            if use_rich:
                from app.modules.telegram.rich import build_rich_message

                rich_payload, _ = build_rich_message(
                    title="✅ MoviePilot 测试通知",
                    text=(
                        f"📡 渠道：{conf.name or 'Telegram'}\n"
                        "✨ 格式：Telegram Rich Message\n"
                        "🟢 状态：配置有效，测试消息已送达"
                    ),
                )
                rich_resp = requests.post(
                    f"{api_url}/bot{token}/sendRichMessage",
                    json={
                        "chat_id": chat_id,
                        "rich_message": rich_payload,
                    },
                    proxies=proxies,
                    timeout=20,
                    verify=True,
                    allow_redirects=False,
                )
                try:
                    rich_json = rich_resp.json() if rich_resp.content else {}
                except ValueError:
                    rich_json = {}
                if not isinstance(rich_json, dict):
                    rich_json = {}
                if rich_resp.ok and rich_json.get("ok") is True:
                    return True, None
                if rich_resp.status_code in {401, 403}:
                    return False, "AUTH_FAILED"
                if rich_resp.status_code == 429:
                    return False, "RATE_LIMITED"
                # 404/501/非 JSON 代理页或旧版服务端不支持 sendRichMessage 时自动回退 sendMessage
            response = requests.post(
                f"{api_url}/bot{token}/sendMessage",
                json={
                    "chat_id": chat_id,
                    "text": "MoviePilot 测试通知\n通知渠道配置成功，测试消息已送达。",
                },
                proxies=proxies,
                timeout=20,
                verify=True,
                allow_redirects=False,
            )
            try:
                payload = response.json() if response.content else {}
            except ValueError:
                payload = {}
            if not isinstance(payload, dict):
                payload = {}
            if response.ok and payload.get("ok") is True:
                return True, None
            if response.status_code in {401, 403}:
                return False, "AUTH_FAILED"
            if response.status_code == 429:
                return False, "RATE_LIMITED"
            if response.status_code == 400:
                return False, "TARGET_NOT_FOUND"
            return False, "UNKNOWN_ERROR"
        except (requests.RequestException, ValueError) as err:
            logger.warning(f"发送 Telegram 测试通知失败：{type(err).__name__}")
            return False, _classify_notification_test_error(err)

    if conf.type == "apppush":
        from app.modules.apppush import AppPushModule

        return AppPushModule().send_test_with_config(conf)

    from app.modules.wechat.wechat import WeChat
    from app.modules.wechat.wechatbot import WeChatBot

    client = None
    try:
        if conf.config.get("WECHAT_MODE") == "bot":
            client = WeChatBot(name=conf.name, **conf.config)
        else:
            client = WeChat(name=conf.name, **conf.config)
        success = client.send_msg(
            title="MoviePilot 测试通知",
            text="通知渠道配置成功，测试消息已送达。",
        ) is True
        return (True, None) if success else (False, "CHANNEL_NOT_READY")
    finally:
        if client and hasattr(client, "stop"):
            client.stop()




def _is_allowed_plugin_market_wiki_url(wiki_url: str) -> bool:
    """
    校验插件市场 Wiki 地址是否属于固定文档源。
    """
    parsed_url = urlparse(wiki_url)
    if parsed_url.scheme != "https":
        return False
    if (parsed_url.hostname or "").lower() != "raw.githubusercontent.com":
        return False
    return bool(
        re.fullmatch(
            r"/jxxghp/MoviePilot-Wiki/[^/]+/plugin\.md",
            parsed_url.path,
        )
    )


def _match_nettest_prefix(url: str, prefix: str) -> bool:
    """
    判断目标URL是否仍然落在允许的协议、主机、端口和路径前缀内。

    nettest 会在服务端手动处理重定向，因此这里需要一个比简单 startswith
    更严格的匹配，避免不同端口或同名路径被误判为白名单内跳转。
    """
    parsed_url = urlparse(url)
    parsed_prefix = urlparse(prefix)
    if parsed_url.scheme.lower() != parsed_prefix.scheme.lower():
        return False
    if (parsed_url.hostname or "").lower() != (parsed_prefix.hostname or "").lower():
        return False
    url_port = parsed_url.port or (443 if parsed_url.scheme.lower() == "https" else 80)
    prefix_port = parsed_prefix.port or (
        443 if parsed_prefix.scheme.lower() == "https" else 80
    )
    if url_port != prefix_port:
        return False
    return parsed_url.path.startswith(parsed_prefix.path or "/")


def _build_nettest_rules() -> list[dict[str, Any]]:
    """
    构建系统内置的网络测试目标。

    这里集中维护“前端允许显示哪些测试项”和“后端允许访问哪些远端地址”。
    前端只拿到展示所需的 id/name/icon；真正的 URL、代理策略、内容校验规则
    和重定向白名单都保留在服务端，避免再出现用户可控 SSRF。
    """
    github_proxy = UrlUtils.standardize_base_url(settings.GITHUB_PROXY or "")
    pip_proxy = UrlUtils.standardize_base_url(
        settings.PIP_PROXY or "https://pypi.org/simple/"
    )
    tmdb_key = settings.TMDB_API_KEY
    tmdb_domain = settings.TMDB_API_DOMAIN or "api.themoviedb.org"

    github_readme_url = "https://github.com/4Nest/moviepilot-neo/blob/beta/README.md"
    raw_readme_url = "https://raw.githubusercontent.com/4Nest/moviepilot-neo/beta/README.md"

    rules = [
        {
            "id": "tmdb_api",
            "name": "api.themoviedb.org",
            "icon": "tmdb",
            "url": f"https://api.themoviedb.org/3/movie/550?api_key={tmdb_key}",
            "proxy": True,
            "allowed_redirect_prefixes": [
                "https://api.themoviedb.org/3/",
            ],
        },
        {
            "id": "tmdb_api_alt",
            "name": "api.tmdb.org",
            "icon": "tmdb",
            "url": f"https://api.tmdb.org/3/movie/550?api_key={tmdb_key}",
            "proxy": True,
            "allowed_redirect_prefixes": [
                "https://api.tmdb.org/3/",
            ],
        },
        {
            "id": "tvdb_api",
            "name": "api.thetvdb.com",
            "icon": "tvdb",
            "url": "https://api.thetvdb.com/series/81189",
            "proxy": True,
            "allowed_redirect_prefixes": ["https://api.thetvdb.com/"],
        },
        {
            "id": "fanart_api",
            "name": "webservice.fanart.tv",
            "icon": "fanart",
            "url": "https://webservice.fanart.tv",
            "proxy": True,
            "allowed_redirect_prefixes": ["https://webservice.fanart.tv/"],
        },
        {
            "id": "telegram_api",
            "name": "api.telegram.org",
            "icon": "telegram",
            "url": "https://api.telegram.org",
            "proxy": True,
            "allowed_redirect_prefixes": [
                "https://api.telegram.org/",
                "https://core.telegram.org/",
            ],
        },
        {
            "id": "wechat_api",
            "name": "qyapi.weixin.qq.com",
            "icon": "wechat",
            "url": "https://qyapi.weixin.qq.com/cgi-bin/gettoken",
            "proxy": False,
            "allowed_redirect_prefixes": ["https://qyapi.weixin.qq.com/"],
        },
        {
            "id": "douban_api",
            "name": "frodo.douban.com",
            "icon": "douban",
            "url": "https://frodo.douban.com",
            "proxy": False,
            "allowed_redirect_prefixes": [
                "https://frodo.douban.com/",
                "https://www.douban.com/doubanapp/frodo",
            ],
        },
        {
            "id": "pip_proxy",
            "name": "pypi.org",
            "icon": "python",
            "url": f"{pip_proxy}rsa/",
            "proxy": True,
            "allowed_redirect_prefixes": [
                pip_proxy,
                "https://pypi.org/simple/",
            ],
            "expected_text": "pypi:repository-version",
            "invalid_message": "PIP加速代理已失效，请检查配置",
            "proxy_name": "PIP加速代理",
        },
        {
            "id": "github_proxy_web",
            "name": "github.com",
            "icon": "github",
            "url": f"{github_proxy}{github_readme_url}"
            if github_proxy
            else github_readme_url,
            "proxy": True,
            "allowed_redirect_prefixes": [
                "https://github.com/",
                *((f"{github_proxy}https://github.com/",) if github_proxy else ()),
            ],
            "expected_text": "MoviePilot",
            "invalid_message": "Github加速代理已失效，请检查配置"
            if github_proxy
            else "无效响应",
            "proxy_name": "Github加速代理" if github_proxy else "",
            "headers": settings.GITHUB_HEADERS,
        },
        {
            "id": "github_api",
            "name": "api.github.com",
            "icon": "github",
            "url": "https://api.github.com",
            "proxy": True,
            "allowed_redirect_prefixes": ["https://api.github.com/"],
            "headers": settings.GITHUB_HEADERS,
        },
        {
            "id": "github_codeload",
            "name": "codeload.github.com",
            "icon": "github",
            "url": "https://codeload.github.com",
            "proxy": True,
            "allowed_redirect_prefixes": [
                "https://codeload.github.com/",
                "https://github.com/",
            ],
            "headers": settings.GITHUB_HEADERS,
        },
        {
            "id": "github_proxy_raw",
            "name": "raw.githubusercontent.com",
            "icon": "github",
            "url": f"{github_proxy}{raw_readme_url}"
            if github_proxy
            else raw_readme_url,
            "proxy": True,
            "allowed_redirect_prefixes": [
                "https://raw.githubusercontent.com/",
                *(
                    (f"{github_proxy}https://raw.githubusercontent.com/",)
                    if github_proxy
                    else ()
                ),
            ],
            "expected_text": "MoviePilot",
            "invalid_message": "Github加速代理已失效，请检查配置"
            if github_proxy
            else "无效响应",
            "proxy_name": "Github加速代理" if github_proxy else "",
            "headers": settings.GITHUB_HEADERS,
        },
    ]
    if tmdb_domain not in {"api.themoviedb.org", "api.tmdb.org"}:
        rules.insert(
            2,
            {
                "id": "tmdb_api_configured",
                "name": tmdb_domain,
                "icon": "tmdb",
                "url": f"https://{tmdb_domain}/3/movie/550?api_key={tmdb_key}",
                "proxy": True,
                "allowed_redirect_prefixes": [
                    f"https://{tmdb_domain}/3/",
                ],
            },
        )
    return rules


def _collect_rotated_log_group(
    log_dir: Path,
    log_prefix: str,
    limit: int = _LOG_DOWNLOAD_LIMIT,
) -> list[Path]:
    """收集单个日志前缀对应的活跃文件与按修改时间倒序排列的备份文件，容忍并发轮转与清理。"""
    if not log_dir.exists() or not log_dir.is_dir():
        return []
    current_log = log_dir / log_prefix
    prefix_with_dot = f"{log_prefix}."
    with NonBlockingFileHandler.rollover_lock():
        log_files: list[Path] = []
        # 在轮转互斥锁保护下枚举活跃主文件与归档卷，避免 doRollover 半途重命名窗口两边同时 miss
        try:
            if current_log.exists() and current_log.is_file():
                log_files.append(current_log)
        except OSError:
            pass

        backup_entries: list[tuple[float, Path]] = []
        try:
            candidates = list(log_dir.iterdir())
        except OSError:
            return log_files[:limit]
        for item in candidates:
            if not item.name.startswith(prefix_with_dot):
                continue
            try:
                if not item.is_file():
                    continue
                mtime = item.stat().st_mtime
            except OSError:
                # 并发滚动或总磁盘配额清理可能瞬时重命名/删除历史归档卷，安全跳过
                continue
            backup_entries.append((mtime, item))
    backup_entries.sort(key=lambda entry: entry[0], reverse=True)
    log_files.extend(item for _, item in backup_entries)
    return log_files[:limit]


def _collect_plugin_log_files(log_root: Path, plugin_id: str) -> list[Path]:
    """按插件 ID 收集插件独立滚动日志，兼容大小写文件名差异。"""
    plugin_dir = log_root / "plugins"
    if not plugin_dir.exists() or not plugin_dir.is_dir():
        return []
    exact = _collect_rotated_log_group(plugin_dir, f"{plugin_id}.log")
    if exact:
        return exact
    lower_prefix = f"{plugin_id.lower()}.log"
    try:
        entries = list(plugin_dir.iterdir())
    except OSError:
        return []
    for entry in entries:
        try:
            if entry.is_file() and entry.name.lower() == lower_prefix:
                return _collect_rotated_log_group(plugin_dir, entry.name)
        except OSError:
            continue
    return _collect_rotated_log_group(plugin_dir, lower_prefix)


def _collect_named_log_files(name: str) -> tuple[list[tuple[Path, str]], str]:
    """
    根据前端传入的日志目标标识收集可下载日志文件及安全压缩包前缀。

    支持以下格式（所有格式均严格防卫路径穿越）：
    - ``moviepilot``：主程序汇总滚动日志（兼容旧接口）
    - ``all``：主程序汇总日志及全部核心板块日志
    - ``scope:<id>``：指定系统板块日志（``scope:all`` 映射为主汇总日志）
    - ``plugin:<id>`` 或旧格式 ``<plugin_id>``：指定插件独立滚动日志
    """
    raw_target = (name or "").strip()
    if not raw_target or "/" in raw_target or "\\" in raw_target or ".." in raw_target:
        raise HTTPException(status_code=404, detail="Not Found")

    log_root = settings.LOG_PATH
    lower_target = raw_target.lower()

    if lower_target == "moviepilot":
        files = _collect_rotated_log_group(log_root, "moviepilot.log")
        if not files:
            raise HTTPException(status_code=404, detail="Not Found")
        return [(fp, fp.name) for fp in files], "moviepilot"

    if lower_target == "all":
        collected: list[tuple[Path, str]] = []
        for fp in _collect_rotated_log_group(log_root, "moviepilot.log"):
            collected.append((fp, fp.name))
        scopes_dir = log_root / "scopes"
        if scopes_dir.exists() and scopes_dir.is_dir():
            for scope_spec in schemas.LOG_SCOPE_SPECS:
                if scope_spec.id == schemas.LogScope.ALL:
                    continue
                scope_filename = Path(scope_spec.rel_path).name
                for fp in _collect_rotated_log_group(scopes_dir, scope_filename):
                    collected.append((fp, f"scopes/{fp.name}"))
        if not collected:
            raise HTTPException(status_code=404, detail="Not Found")
        return collected, "all"

    if lower_target.startswith("scope:"):
        scope_id = lower_target.split(":", 1)[1].strip()
        spec = schemas.LOG_SCOPE_SPEC_MAP.get(scope_id)
        if spec is None:
            raise HTTPException(status_code=404, detail="Not Found")
        rel_path = Path(spec.rel_path)
        files = _collect_rotated_log_group(log_root / rel_path.parent, rel_path.name)
        if not files:
            raise HTTPException(status_code=404, detail="Not Found")
        return [(fp, fp.name) for fp in files], f"scope-{scope_id}"

    if lower_target.startswith("plugin:"):
        plugin_id = raw_target.split(":", 1)[1].strip()
        if not plugin_id or not _LOG_DOWNLOAD_NAME_PATTERN.fullmatch(plugin_id):
            raise HTTPException(status_code=404, detail="Not Found")
        files = _collect_plugin_log_files(log_root, plugin_id)
        if not files:
            raise HTTPException(status_code=404, detail="Not Found")
        return [(fp, fp.name) for fp in files], f"plugin-{plugin_id.lower()}"

    # 兼容旧格式 <plugin_id>
    normalized_name = lower_target
    if not _LOG_DOWNLOAD_NAME_PATTERN.fullmatch(normalized_name):
        raise HTTPException(status_code=404, detail="Not Found")
    files = _collect_plugin_log_files(log_root, normalized_name)
    if not files:
        raise HTTPException(status_code=404, detail="Not Found")
    return [(fp, fp.name) for fp in files], normalized_name


def _decode_auth_jwt_payload(token: str) -> schemas.TokenPayload:
    """校验标准 authentication JWT 令牌、数据库用户活跃态与改密吊销状态。"""
    token_payload, raw_payload = core_security._decode_jwt_payload(
        token=token, purpose="authentication"
    )
    return core_security._validate_active_user_for_token(token_payload, raw_payload)


def _resolve_log_token_payload(
    request: Request,
    token: Optional[str] = None,
) -> schemas.TokenPayload:
    """
    解析日志资源访问凭据，支持 Resource Cookie、Query `?token=...`（兼容 EventSource）
    及 `Authorization: Bearer` 请求头。
    """
    resource_cookie = request.cookies.get(settings.PROJECT_NAME)
    if resource_cookie:
        return verify_resource_token(resource_cookie)

    query_token = (token or "").strip()
    if query_token:
        if settings.API_TOKEN and hmac.compare_digest(query_token, settings.API_TOKEN):
            return schemas.TokenPayload(
                sub=0,
                username=settings.SUPERUSER,
                super_user=True,
                level=2,
                purpose="resource",
            )
        try:
            return verify_resource_token(query_token)
        except HTTPException:
            pass
        return _decode_auth_jwt_payload(query_token)

    auth_header = request.headers.get("authorization") or ""
    if auth_header.lower().startswith("bearer "):
        bearer_token = auth_header[7:].strip()
        if bearer_token:
            return _decode_auth_jwt_payload(bearer_token)

    raise HTTPException(
        status_code=401,
        detail="resource token not found",
        headers={"WWW-Authenticate": "Bearer"},
    )


def _verify_log_resource_superuser(
    token_payload: schemas.TokenPayload = Depends(_resolve_log_token_payload),
) -> schemas.TokenPayload:
    """
    校验日志资源访问权限。

    日志接口同时服务浏览器新窗口下载、EventSource 实时流与管理端查询请求，
    统一校验资源 Cookie / `?token=...` / Bearer 令牌后强制要求数据库活跃的 canonical admin，
    防止普通登录用户或已禁用账号读取敏感运行日志。
    """
    if not getattr(token_payload, "super_user", False):
        raise HTTPException(status_code=403, detail="用户权限不足")
    sub = getattr(token_payload, "sub", None)
    if sub not in (None, 0):
        return core_security._validate_active_user_for_token(
            token_payload,
            require_admin=True,
        )
    return token_payload


def _write_log_entry_to_zip(
    archive: zipfile.ZipFile,
    log_file: Path,
    arcname: str,
) -> bool:
    """
    安全写入单个日志文件到 zip 归档，容忍并发滚动与配额清理导致的瞬时文件消失。

    活跃主日志文件（``.log`` 结尾）遇瞬时 ``FileNotFoundError``/``OSError`` 时短暂重试 1 次，
    历史归档卷消失时直接安全跳过，避免并发轮转下下载接口返回 HTTP 500。
    """
    is_active_log = log_file.name.endswith(".log")
    max_attempts = 2 if is_active_log else 1
    for attempt in range(max_attempts):
        try:
            archive.write(log_file, arcname)
            return True
        except (FileNotFoundError, OSError):
            if attempt + 1 < max_attempts:
                time.sleep(0.01)
                continue
            return False
    return False


def _build_log_zip_spool(name: str) -> tuple[tempfile.SpooledTemporaryFile, str]:
    """
    在 worker thread 中将指定目标的日志文件流式打包到 SpooledTemporaryFile。

    超过 2MB 自动溢出到临时磁盘文件，避免 50MB 级滚动日志撑爆服务进程内存；
    打包前逐个校验路径位于日志根目录内，严防符号链接或路径穿越，并对并发滚动/配额删卷做容错保护。
    """
    log_root = settings.LOG_PATH
    filename_time = datetime.now().strftime("%Y%m%d-%H%M%S")

    for build_attempt in range(2):
        # 首轮走无锁快速路径避免阻塞写入；仅当极端高频滚动导致首轮全量 miss 时，
        # 兜底重试阶段持轮转互斥锁打包，消除并发重命名/删卷引发的误报 404。
        lock_ctx = (
            NonBlockingFileHandler.rollover_lock()
            if build_attempt > 0
            else nullcontext()
        )
        with lock_ctx:
            file_entries, safe_name = _collect_named_log_files(name)
            if not file_entries:
                raise HTTPException(status_code=404, detail="Not Found")

            zip_stem = f"{safe_name}-logs-{filename_time}"
            spool = tempfile.SpooledTemporaryFile(
                max_size=_LOG_DOWNLOAD_SPOOL_MAX_SIZE,
                mode="w+b",
            )
            written_count = 0
            try:
                with zipfile.ZipFile(
                    spool,
                    mode="w",
                    compression=zipfile.ZIP_DEFLATED,
                ) as archive:
                    for log_file, rel_arcname in file_entries:
                        if not SecurityUtils.is_safe_path(
                            base_path=log_root,
                            user_path=log_file,
                        ):
                            raise HTTPException(status_code=404, detail="Not Found")
                        arcname = f"{zip_stem}/{rel_arcname}"
                        if _write_log_entry_to_zip(archive, log_file, arcname):
                            written_count += 1
                if written_count > 0:
                    spool.seek(0)
                    return spool, zip_stem
                spool.close()
            except Exception:
                spool.close()
                raise

        # 仅在整批文件于无锁打包瞬间全部滚动切换时短暂重试 1 次
        if build_attempt == 0:
            time.sleep(0.01)

    raise HTTPException(status_code=404, detail="Not Found")


async def _build_log_zip_response(name: str) -> StreamingResponse:
    """
    将指定日志目标对应的日志文件流式打包为 zip 响应，分块传输并在结束后释放临时文件。
    """
    spool, zip_stem = await anyio.to_thread.run_sync(_build_log_zip_spool, name)
    headers = {
        "Content-Disposition": f'attachment; filename="{zip_stem}.zip"'
    }

    async def _zip_chunk_generator():
        try:
            while True:
                chunk = await anyio.to_thread.run_sync(
                    spool.read, _LOG_DOWNLOAD_CHUNK_SIZE
                )
                if not chunk:
                    break
                yield chunk
        finally:
            await anyio.to_thread.run_sync(spool.close)

    return StreamingResponse(
        _zip_chunk_generator(),
        media_type="application/zip",
        headers=headers,
    )


def _validate_nettest_url(url: str) -> Optional[str]:
    """
    对实际请求地址做基础安全校验。

    即使请求来自服务端内置规则，这里仍保留一层兜底校验，防止配置项被拼出
    非 HTTPS、带凭据或不在内置目标集合中的地址。
    """
    parsed = urlparse(url)
    if parsed.scheme.lower() != "https":
        return "测试地址仅支持 HTTPS"
    if not parsed.netloc:
        return "测试地址无效"
    if parsed.username or parsed.password:
        return "测试地址不支持携带账号信息"
    if not any(rule.get("url") == url for rule in _build_nettest_rules()):
        return "测试地址不在允许的测试目标列表中"
    return None


def _get_nettest_rule(target_id: str) -> Optional[dict[str, Any]]:
    """
    根据服务端下发的目标 ID 匹配网络测试规则。

    :param target_id: 网络测试目标 ID
    :return: 匹配的服务端规则，不存在时返回 None
    """
    return next(
        (rule for rule in _build_nettest_rules() if rule.get("id") == target_id),
        None,
    )


def _is_allowed_nettest_redirect(url: str, rule: dict[str, Any]) -> bool:
    """
    校验重定向目标是否仍属于当前测试项允许的跳转范围。

    nettest 不再信任客户端跟随重定向，而是只允许在该测试项自己的白名单内跳转，
    这样既能兼容正常 30x，又不会把安全边界重新放开。
    """
    parsed = urlparse(url)
    if parsed.scheme.lower() != "https" or not parsed.netloc:
        return False
    if parsed.username or parsed.password:
        return False
    return any(
        _match_nettest_prefix(url, prefix)
        for prefix in rule.get("allowed_redirect_prefixes", [])
    )


async def _close_nettest_response(response: Any) -> None:
    """
    安静地关闭 httpx 响应对象。

    nettest 在手动处理重定向时会提前结束部分响应读取，这里统一做资源回收，
    避免连接泄漏干扰后续测试。
    """
    if response is None or not hasattr(response, "aclose"):
        return
    try:
        await response.aclose()
    except Exception as err:
        logger.debug(f"关闭网络测试响应失败: {err}")


async def fetch_image(
    url: str,
    proxy: Optional[bool] = None,
    use_cache: bool = False,
    if_none_match: Optional[str] = None,
    cookies: Optional[str | dict] = None,
    headers: Optional[dict] = None,
    allowed_domains: Optional[set[str]] = None,
) -> Optional[Response]:
    """
    处理图片缓存逻辑，支持HTTP缓存和磁盘缓存
    """
    if not url:
        return None

    if allowed_domains is None:
        allowed_domains = set(settings.SECURITY_IMAGE_DOMAINS)

    fetch_url = SecurityUtils.strip_url_signature(url)
    # 验证URL安全性
    if not await SecurityUtils.is_safe_image_url_async(
        url,
        allowed_domains,
        allowed_private_ranges=settings.IMAGE_PROXY_ALLOWED_PRIVATE_RANGES,
    ):
        return None

    effective_headers = headers
    if effective_headers is None:
        effective_headers = MediaServerChain().get_image_headers(
            server=None, image_url=fetch_url
        )

    fetch_kwargs: dict[str, Any] = {
        "url": fetch_url,
        "proxy": proxy,
        "use_cache": use_cache,
        "cookies": cookies,
    }
    if effective_headers:
        fetch_kwargs["headers"] = effective_headers

    image_result = await ImageHelper().async_fetch_image_with_mime_type(**fetch_kwargs)

    if image_result:
        content, media_type = image_result

        # 检查 If-None-Match
        etag = HashUtils.md5(content)
        resp_headers = RequestUtils.generate_cache_headers(etag, max_age=86400 * 7)
        resp_headers["Content-Type"] = media_type
        resp_headers["X-Content-Type-Options"] = "nosniff"
        if if_none_match == etag:
            return Response(status_code=304, headers=resp_headers)
        # 返回缓存图片
        return Response(
            content=content,
            media_type=media_type,
            headers=resp_headers,
        )
    return None


@router.get("/img/{proxy}", summary="图片代理")
async def proxy_img(
    imgurl: str,
    proxy: bool = False,
    cache: bool = False,
    use_cookies: bool = False,
    if_none_match: Annotated[str | None, Header()] = None,
    _: schemas.TokenPayload = Depends(verify_resource_token),
) -> Response:
    """
    图片代理，可选是否使用代理服务器，支持 HTTP 缓存
    """
    allowed_domains = set(settings.SECURITY_IMAGE_DOMAINS)
    clean_imgurl = SecurityUtils.strip_url_signature(imgurl)
    cookies = (
        MediaServerChain().get_image_cookies(server=None, image_url=clean_imgurl)
        if use_cookies
        else None
    )
    headers = MediaServerChain().get_image_headers(
        server=None, image_url=clean_imgurl
    )
    return await fetch_image(
        url=imgurl,
        proxy=proxy,
        use_cache=cache,
        cookies=cookies,
        headers=headers,
        if_none_match=if_none_match,
        allowed_domains=allowed_domains,
    )


@router.get("/cache/image", summary="图片缓存")
async def cache_img(
    url: str,
    if_none_match: Annotated[str | None, Header()] = None,
    _: schemas.TokenPayload = Depends(verify_resource_token),
) -> Response:
    """
    本地缓存图片文件，支持 HTTP 缓存，如果启用全局图片缓存，则使用磁盘缓存
    """
    # 如果没有启用全局图片缓存，则不使用磁盘缓存
    return await fetch_image(
        url=url, use_cache=settings.GLOBAL_IMAGE_CACHE, if_none_match=if_none_match
    )


@router.get("/global", summary="查询非敏感系统设置", response_model=schemas.Response)
def get_global_setting(token: str):
    """
    查询非敏感系统设置（默认鉴权）
    仅包含登录前UI初始化必需的字段
    """
    if not token or not hmac.compare_digest(str(token), "moviepilot"):
        raise HTTPException(status_code=403, detail="Forbidden")

    # 白名单模式，仅包含登录前UI初始化必需的字段
    info = settings.model_dump(
        include={
            "TMDB_IMAGE_DOMAIN",
            "GLOBAL_IMAGE_CACHE",
            "ADVANCED_MODE",
        }
    )
    # 追加版本信息（用于版本检查）
    info.update(
        {
            "FRONTEND_VERSION": SystemChain.get_frontend_version(),
            "BACKEND_VERSION": APP_VERSION,
        }
    )
    # 仅在后端开发模式下返回该标记，避免生产环境暴露无意义运行态信息
    if settings.DEV:
        info.update({"BACKEND_DEV": True})
    return schemas.Response(success=True, data=info)


@router.get(
    "/global/user", summary="查询用户相关系统设置", response_model=schemas.Response
)
async def get_user_global_setting(
    current_user: User = Depends(get_current_active_user_async),
):
    """
    查询用户相关系统设置（登录后获取）
    包含业务功能相关的配置和用户权限信息
    """
    # 业务功能相关的配置字段
    info = settings.model_dump(
        include={
            "RECOGNIZE_SOURCE",
            "SEARCH_SOURCE",
        }
    )

    # 追加用户唯一ID和细粒度分享管理权限
    permissions = (
        await MoviePilotServerHelper.async_get_user_permissions()
        if current_user.is_superuser
        else {}
    )
    is_server_admin = bool(permissions.get("is_admin"))
    info.update(
        {
            "USER_UNIQUE_ID": MoviePilotServerHelper.get_user_uuid(),
            "SUBSCRIBE_SHARE_MANAGE": bool(
                is_server_admin or permissions.get("subscribe_share_manage")
            ),
            "WORKFLOW_SHARE_MANAGE": bool(
                is_server_admin or permissions.get("workflow_share_manage")
            ),
            "TV_RENAME_FORMAT_HAS_VARIANT": any(
                re.search(r"\bvariant\b", expr)
                for expr in re.findall(r"\{\{([^}]+)\}\}", str(settings.TV_RENAME_FORMAT or ""))
            ),
        }
    )
    return schemas.Response(success=True, data=info)


@router.get(
    "/env",
    summary="查询系统配置",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def get_env_setting(
    _: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """
    查询系统环境变量，包括当前版本号（仅管理员交互会话，自动排除核心敏感凭据）
    """
    info = settings.model_dump(exclude=set(SENSITIVE_READ_BLOCKLIST))
    info.update(
        {
            "VERSION": APP_VERSION,
            "AUTH_VERSION": SitesHelper().auth_version,
            "INDEXER_VERSION": SitesHelper().indexer_version,
            "FRONTEND_VERSION": SystemChain().get_frontend_version(),
            "BACKEND_BUILD_SHA": os.getenv("MOVIEPILOT_BACKEND_BUILD_SHA", "unknown"),
            "FRONTEND_BUILD_SHA": os.getenv("MOVIEPILOT_FRONTEND_BUILD_SHA", "unknown"),
            "BUILD_CHANNEL": os.getenv("MOVIEPILOT_BUILD_CHANNEL", "unknown"),
            "BUILD_TIME": os.getenv("MOVIEPILOT_BUILD_TIME", "unknown"),
            "RUST_ACCEL_AVAILABLE": rust_accel.is_available(),
            "RUST_ACCEL_ENABLED": rust_accel.is_enabled(),
        }
    )
    return schemas.Response(success=True, data=info)


@router.get("/usage/statistic", summary="查询安装版本统计报表", response_model=schemas.Response)
async def usage_statistic(_: User = Depends(get_current_admin_async)):
    """
    查询安装版本统计报表
    """
    return schemas.Response(success=True, data=await MoviePilotServerHelper.async_get_usage_statistic())


@router.get("/ping", summary="服务存活检测", response_model=schemas.Response)
async def ping(_: User = Depends(get_current_active_user_async)) -> schemas.Response:
    """
    检测服务是否可用
    """
    return schemas.Response(success=True)


@router.post(
    "/env",
    summary="更新系统配置",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def set_env_setting(
    env: dict, _: User = Depends(get_current_admin_async)
):
    """
    更新系统环境变量（仅管理员交互会话）
    """
    if not isinstance(env, dict):
        raise HTTPException(status_code=422, detail="配置载荷必须是字典")
    blocked_keys = [k for k in env if k in SENSITIVE_WRITE_BLOCKLIST]
    if blocked_keys:
        raise HTTPException(
            status_code=403,
            detail=f"安全配置项禁止通过接口修改：{', '.join(sorted(blocked_keys))}",
        )
    for tpl_key in _RENAME_TEMPLATE_SETTING_KEYS:
        if tpl_key in env and env[tpl_key] is not None:
            _validate_jinja2_template_safety(env[tpl_key], f"重命名模板 {tpl_key}")

    result = settings.update_settings(env=env)
    # 统计成功和失败的结果
    success_updates = {k: v for k, v in result.items() if v[0]}
    failed_updates = {k: v for k, v in result.items() if v[0] is False}

    if failed_updates:
        return schemas.Response(
            success=False,
            message=", ".join(v[1] for v in failed_updates.values()),
            data={"success_updates": success_updates, "failed_updates": failed_updates},
        )

    if success_updates:
        # 发送配置变更事件
        await eventmanager.async_send_event(
            etype=EventType.ConfigChanged,
            data=ConfigChangeEventData(
                key=success_updates.keys(), change_type="update"
            ),
        )

    return schemas.Response(
        success=True,
        message="所有配置项更新成功",
        data={"success_updates": success_updates},
    )


@router.get("/progress/{process_type}", summary="实时进度")
async def get_progress(
    request: Request,
    process_type: str,
    _: schemas.TokenPayload = Depends(verify_resource_admin),
):
    """
    实时获取处理进度，返回格式为SSE（仅管理员资源会话）
    """
    progress = ProgressHelper(process_type)
    locale = LocaleHelper.get_current_locale()

    async def event_generator():
        try:
            while not global_vars.is_system_stopped:
                if await request.is_disconnected():
                    break
                detail = progress.get(locale=locale)
                yield f"data: {json.dumps(detail)}\n\n"
                await asyncio.sleep(0.5)
        except asyncio.CancelledError:
            return

    return StreamingResponse(event_generator(), media_type="text/event-stream")


@router.get("/setting/public/{key}", summary="查询公开系统设置", response_model=schemas.Response)
async def get_public_setting(
    key: str, _: User = Depends(get_current_active_user_async)
) -> schemas.Response:
    """
    查询普通用户可读取的非敏感系统设置。

    Storages 仅返回脱敏后的 {type, name} 投影，绝不暴露网盘/SMB/Alist 的 config 明文凭据。
    """
    if key in _PUBLIC_SETTINGS_KEYS:
        return schemas.Response(success=True, data={"value": getattr(settings, key)})
    if key not in _PUBLIC_SYSTEM_CONFIG_KEYS:
        raise HTTPException(status_code=404, detail="配置项不存在")
    value = SystemConfigOper().get(_PUBLIC_SYSTEM_CONFIG_KEYS[key])
    if key == SystemConfigKey.Storages.value:
        value = _sanitize_public_storages(value)
    return schemas.Response(success=True, data={"value": value})


@router.post(
    "/setting/PLUGIN_MARKET/sync-wiki",
    summary="从Wiki同步插件市场仓库",
    response_model=schemas.Response,
)
async def sync_plugin_market_from_wiki(
    request: Optional[schemas.PluginMarketSyncRequest] = Body(default=None),
    _: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """
    从 Wiki 插件文档同步插件市场仓库地址。
    """
    wiki_url = (request.wiki_url if request else None) or PLUGIN_MARKET_WIKI_URL
    wiki_url = wiki_url.strip()
    if not _is_allowed_plugin_market_wiki_url(wiki_url):
        return schemas.Response(success=False, message="不支持的 Wiki 同步地址")

    res = await AsyncRequestUtils(
        ua=settings.USER_AGENT,
        proxies=settings.PROXY,
        timeout=30,
        content_type=None,
        accept_type="text/plain,*/*",
    ).get_res(wiki_url)
    if res is None:
        return schemas.Response(success=False, message="无法访问 Wiki 插件仓库清单")
    if res.status_code != 200:
        return schemas.Response(
            success=False,
            message=f"访问 Wiki 插件仓库清单失败，状态码：{res.status_code}",
        )

    wiki_repos = extract_plugin_market_repos_from_wiki(res.text)
    if not wiki_repos:
        return schemas.Response(success=False, message="未在 Wiki 中识别到插件仓库地址")

    local_repos = split_plugin_market_repo_urls(settings.PLUGIN_MARKET)
    local_repo_keys = {repo.lower() for repo in local_repos}
    added_count = len([repo for repo in wiki_repos if repo.lower() not in local_repo_keys])
    merged_repos = merge_plugin_market_repos(local_repos, wiki_repos)
    merged_value = ",".join(merged_repos)

    success, message = settings.update_setting("PLUGIN_MARKET", merged_value)
    if success:
        await eventmanager.async_send_event(
            etype=EventType.ConfigChanged,
            data=ConfigChangeEventData(
                key="PLUGIN_MARKET", value=merged_value, change_type="update"
            ),
        )
    elif success is None:
        success = True

    return schemas.Response(
        success=success,
        message=message,
        data={
            "value": merged_value,
            "repos": merged_repos,
            "wiki_repos": wiki_repos,
            "added_count": added_count,
            "total_count": len(merged_repos),
            "source_url": wiki_url,
        },
    )


@router.get(
    "/setting/{key}",
    summary="查询系统设置",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def get_setting(
    key: str, _: User = Depends(get_current_admin_async)
) -> schemas.Response:
    """查询系统设置（仅管理员交互会话，禁止读取敏感只读配置项与非字段属性）。"""
    if key in SENSITIVE_READ_BLOCKLIST:
        raise HTTPException(status_code=403, detail=f"敏感安全配置 '{key}' 不支持读取")
    if key == SystemConfigKey.AppPushCredentials.value:
        return schemas.Response(success=False, message="该内部凭据不支持直接读取")
    if key in type(settings).model_fields:
        value = getattr(settings, key)
    else:
        value = SystemConfigOper().get(key)
    if key == SystemConfigKey.Notifications.value:
        value, changed = _ensure_notification_ids(value)
        if changed:
            await SystemConfigOper().async_set(key, value)
        visible, invalid = _present_notification_settings(value)
        return schemas.Response(success=True, data={"value": visible, "invalid": invalid})
    if key == SystemConfigKey.NotificationTemplates.value:
        value, changed = MessageTemplateHelper.repair_legacy_templates(value)
        if changed:
            await SystemConfigOper().async_set(key, value)
    if key == SystemConfigKey.ScrapingSwitchs.value and value is not None:
        sanitized = sanitize_scraping_switchs(value)
        if sanitized.changed:
            if sanitized.dropped_keys:
                logger.warning(
                    f"读取 ScrapingSwitchs 时已自动清理不支持的刮削项：{', '.join(sorted(sanitized.dropped_keys))}"
                )
            if sanitized.downgraded_items:
                logger.warning(
                    f"读取 ScrapingSwitchs 时已自动降级不兼容策略：{', '.join(sorted(sanitized.downgraded_items))}"
                )
            value = sanitized.cleaned
            await SystemConfigOper().async_set(key, value)
    return schemas.Response(success=True, data={"value": value})


@router.post(
    "/setting/{key}",
    summary="更新系统设置",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def set_setting(
    key: str,
    value: Annotated[Union[list, dict, bool, int, str] | None, Body()] = None,
    _: User = Depends(get_current_admin_async),
):
    """更新系统设置（仅管理员交互会话，严格拦截敏感安全配置覆写与危险模板注入）。"""
    if key in SENSITIVE_WRITE_BLOCKLIST:
        raise HTTPException(status_code=403, detail=f"安全配置项 '{key}' 禁止修改")
    if key in type(settings).model_fields:
        if key in _RENAME_TEMPLATE_SETTING_KEYS and value is not None:
            _validate_jinja2_template_safety(value, f"重命名模板 {key}")
        success, message = settings.update_setting(key=key, value=value)
        if success:
            await eventmanager.async_send_event(
                etype=EventType.ConfigChanged,
                data=ConfigChangeEventData(key=key, value=value, change_type="update"),
            )
        elif success is None:
            success = True
        return schemas.Response(success=success, message=message)
    if key not in {item.value for item in SystemConfigKey}:
        return schemas.Response(success=False, message=f"配置项 '{key}' 不存在")

    if key == SystemConfigKey.AppPushCredentials.value:
        return schemas.Response(success=False, message="该内部凭据不支持直接修改")
    if key == SystemConfigKey.Notifications.value:
        saved_value = SystemConfigOper().get(key)
        value = _restore_notification_secrets(value, saved_value)
    elif key == SystemConfigKey.Storages.value:
        saved_value = SystemConfigOper().get(key)
        value = _preserve_missing_storage_configs(value, saved_value)
    value = _validate_setting_value(key, value)
    if key == SystemConfigKey.WordsSyncSources.value:
        from app.chain.words import WordsSyncChain
        if value is not None and not isinstance(value, list):
            raise HTTPException(status_code=422, detail="词表同步源必须为列表")
        value = await anyio.to_thread.run_sync(WordsSyncChain.save_sources, value or [])
        success = True
    else:
        if isinstance(value, list):
            value = list(filter(None, value)) or None
        success = await SystemConfigOper().async_set(key, value)
    if success:
        await eventmanager.async_send_event(
            etype=EventType.ConfigChanged,
            data=ConfigChangeEventData(key=key, value=value, change_type="update"),
        )
    return schemas.Response(success=True)


@router.post(
    "/notification/test",
    summary="发送测试通知",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def test_notification(
    notification_payload: Annotated[Any, Body()],
    _: User = Depends(get_current_admin_async),
) -> schemas.Response | JSONResponse:
    """使用未保存的渠道配置发送测试消息，不影响正式模块实例。"""
    try:
        restored_payload = _restore_notification_secrets(
            [notification_payload],
            SystemConfigOper().get(SystemConfigKey.Notifications),
        )[0]
        notification = schemas.NotificationConf.model_validate(restored_payload)
        _validate_notification_test_endpoints(notification)
    except ValidationError as err:
        raise HTTPException(
            status_code=422,
            detail=err.errors(include_input=False),
        ) from err
    requested_channel_key = notification_payload.get("id") if isinstance(notification_payload, dict) else None
    requested_channel_key = requested_channel_key or f"{notification.type}:{notification.name}"
    if not _begin_notification_test(getattr(_, "id", None), notification, requested_channel_key):
        return _notification_test_response("RATE_LIMITED", status_code=429)
    try:
        success, reason = await anyio.to_thread.run_sync(_send_test_notification, notification)
    except HTTPException:
        raise
    except Exception as err:
        reason = _classify_notification_test_error(err)
        logger.error(f"发送测试通知失败：{type(err).__name__}")
        return _notification_test_response(reason)
    finally:
        _notification_test_slots.release()
    if success:
        return schemas.Response(success=True, message="测试通知发送成功")
    return _notification_test_response(reason or "UNKNOWN_ERROR")


class NotificationTemplateSavePayload(BaseModel):
    """通知模板双栏保存入参（普通模板 + 可选 Telegram Rich Message HTML）。"""

    plain_template: str
    rich_html: str = ""


class NotificationTemplateTestPayload(BaseModel):
    """通知模板实时测试发送入参。"""

    template_type: str
    plain_template: str
    rich_html: str = ""
    media_kind: Literal["movie", "tv"] = "movie"
    mode: Literal["plain", "rich"] = "rich"


class NotificationTemplateTranspilePayload(BaseModel):
    """按普通模板实时转译 Rich Message HTML 的入参。"""

    template_type: str
    plain_template: str


class NotificationTemplateValidatePayload(BaseModel):
    """通知模板双栏语法、安全与双样例渲染校验入参。"""

    template_type: str
    plain_template: str
    rich_html: str = ""
    randomize_image: bool = False


def _validate_template_type_key(template_type: str) -> str:
    """校验模板类型键是否属于允许的 ContentType。"""
    allowed = {item.value for item in ContentType}
    if template_type not in allowed:
        raise HTTPException(status_code=422, detail=f"未知通知模板：{template_type}")
    return template_type


def _format_template_validation_error_detail(
    validation: dict[str, Any],
    *,
    include_rich: bool = True,
) -> Optional[str]:
    """将模板校验的首条核心错误汇总为明确中文 422 错误提示。"""
    plain_errors = validation.get("plain_errors") or []
    rich_errors = (validation.get("rich_errors") or []) if include_rich else []
    parts: list[str] = []
    if plain_errors:
        first = plain_errors[0]
        parts.append(f"普通模板第 {first['line']} 行：{first['message']}")
    if rich_errors:
        first = rich_errors[0]
        parts.append(f"Rich Message 第 {first['line']} 行：{first['message']}")
    if not parts:
        return None
    total = len(plain_errors) + len(rich_errors)
    suffix = f"（共 {total} 处错误）" if total > 1 else ""
    return "；".join(parts) + suffix


def _send_template_test_across_channels(
    payload: NotificationTemplateTestPayload,
) -> tuple[bool, str, dict[str, Any]]:
    """使用脱敏电影或剧集示例渲染模板草稿并发送到已启用渠道。"""
    from app.helper.notification_template_editor import (
        render_template_test_preview,
        select_enabled_test_channels,
        send_template_test_to_telegram,
        validate_notification_template_draft,
    )

    check_rich = payload.mode == "rich"
    validation = validate_notification_template_draft(
        template_type=payload.template_type,
        plain_template=payload.plain_template,
        rich_html=payload.rich_html if check_rich else "",
        safety_validator=_validate_jinja2_template_safety,
    )
    error_detail = _format_template_validation_error_detail(
        validation,
        include_rich=check_rich,
    )
    if error_detail:
        raise HTTPException(status_code=422, detail=error_detail)

    try:
        rendered = render_template_test_preview(
            template_type=payload.template_type,
            plain_template=payload.plain_template,
            rich_html=payload.rich_html,
            media_kind=payload.media_kind,
            mode=payload.mode,
            safety_validator=_validate_jinja2_template_safety,
        )
    except HTTPException:
        raise
    except ValueError as err:
        raise HTTPException(status_code=422, detail=str(err)) from err

    raw_channels = SystemConfigOper().get(SystemConfigKey.Notifications) or []
    channels = select_enabled_test_channels(
        raw_channels,
        payload.template_type,
        mode=payload.mode,
    )
    if payload.mode == "rich":
        tg_channels = [ch for ch in channels if ch.type == "telegram"]
        if not tg_channels:
            return False, "未找到已启用的 Telegram 通知渠道，无法发送 Rich Message 测试", {}
        channels = tg_channels
    elif not channels:
        return False, "未找到已启用的通知渠道，请先启用至少一个通知渠道", {}

    sent_channels: list[str] = []
    errors: list[str] = []
    for conf in channels:
        label = conf.name or conf.type
        if conf.type == "telegram":
            try:
                ok, reason = send_template_test_to_telegram(
                    conf,
                    rendered,
                    mode=payload.mode,
                    validate_endpoints=_validate_notification_test_endpoints,
                )
            except HTTPException:
                raise
            except Exception as err:
                logger.error(f"通知模板测试发送到 {label} 失败：{type(err).__name__}")
                ok, reason = False, _classify_notification_test_error(err)
            if ok:
                if reason == "FALLBACK_PLAIN":
                    sent_channels.append(f"{label}（已自动降级为经典格式）")
                else:
                    sent_channels.append(label)
            else:
                errors.append(f"{label}：{_NOTIFICATION_TEST_FAILURE_MESSAGES.get(reason or '', reason or '发送失败')}")
        else:
            # 非 Telegram 渠道在普通模式下按准确渠道路由直发一次性测试（不落消息历史）
            try:
                target_channel = _NOTIFICATION_CHANNEL_TYPE_MAP.get(conf.type)
                if target_channel is None:
                    errors.append(f"{label}：暂不支持该渠道类型的模板测试")
                    continue
                notice = schemas.Notification(
                    channel=target_channel,
                    source=conf.name,
                    title=rendered.get("title") or "",
                    text=rendered.get("text") or "",
                    image=rendered.get("image"),
                    link=rendered.get("link"),
                    save_history=False,
                )
                notice.set_notification_route_scope("all")

                module_id = _NOTIFICATION_MODULE_ID_MAP.get(conf.type)
                running_module = ModuleManager().get_running_module(module_id) if module_id else None
                if running_module is not None:
                    if conf.type == "wechat" and hasattr(running_module, "get_instance"):
                        if not running_module.get_instance(conf.name):
                            errors.append(f"{label}：通知渠道未就绪，请检查配置")
                            continue
                    elif conf.type == "apppush" and hasattr(running_module, "_notification_owners"):
                        if not running_module._notification_owners(notice):  # pylint: disable=protected-access
                            errors.append(f"{label}：暂无已绑定的 AppPush 接收设备")
                            continue

                SystemChain().run_module("post_message", message=notice, raise_exception=True)
                sent_channels.append(label)
            except HTTPException:
                raise
            except Exception as err:
                logger.error(f"通知模板测试发送到 {label} 失败：{err}")
                errors.append(f"{label}：发送失败")

    if sent_channels:
        mode_label = "Rich Message" if payload.mode == "rich" else "普通模板"
        return (
            True,
            f"已发送{mode_label}测试（{rendered['sample_label']}）至：{'、'.join(sent_channels)}",
            {
                "sent_channels": sent_channels,
                "mode": payload.mode,
                "sample_label": rendered["sample_label"],
            },
        )
    return False, "；".join(errors) or "测试通知发送失败", {}


@router.post(
    "/notification/template/test",
    summary="发送通知模板测试消息",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def test_notification_template(
    payload: NotificationTemplateTestPayload,
    _: User = Depends(get_current_admin_async),
) -> schemas.Response | JSONResponse:
    """使用脱敏电影或剧集样例（海报从本地 TMDB 缓存随机抽取）即时测试未保存的通知模板草稿。"""
    _validate_template_type_key(payload.template_type)
    throttle_key = f"tpl:{payload.template_type}:{payload.media_kind}:{payload.mode}"
    if not _begin_notification_test(getattr(_, "id", None), None, throttle_key):
        return _notification_test_response("RATE_LIMITED", status_code=429)
    try:
        success, message, data = await anyio.to_thread.run_sync(
            _send_template_test_across_channels,
            payload,
        )
    finally:
        _notification_test_slots.release()
    return schemas.Response(success=success, message=message, data=data or None)


@router.post(
    "/notification/template/transpile",
    summary="按普通模板转译 Rich Message 模板",
    response_model=schemas.Response,
)
async def transpile_notification_template(
    payload: NotificationTemplateTranspilePayload,
    _: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """将当前编辑中的普通模板实时转译为 Telegram Rich Message HTML 模板。"""
    from app.helper.notification_template_editor import (
        ALL_TEMPLATE_FIELDS,
        transpile_plain_template_to_rich_html,
    )

    _validate_template_type_key(payload.template_type)
    plain_raw = str(payload.plain_template or "").strip()
    if not plain_raw:
        raise HTTPException(status_code=422, detail="普通模板不能为空")
    if len(plain_raw) > _TEMPLATE_MAX_LENGTH:
        raise HTTPException(
            status_code=422,
            detail=f"通知模板 {payload.template_type} 长度超过上限（{_TEMPLATE_MAX_LENGTH} 字符）",
        )
    try:
        plain_dict = ast.literal_eval(plain_raw)
    except (SyntaxError, ValueError) as err:
        raise HTTPException(status_code=422, detail="普通模板格式无效，无法转译为 Rich Message 模板") from err
    if not isinstance(plain_dict, dict):
        raise HTTPException(status_code=422, detail="普通模板必须是字典格式")
    if not all(isinstance(field_key, str) for field_key in plain_dict):
        raise HTTPException(
            status_code=422,
            detail=f"通知模板 {payload.template_type} 字典的键必须为字符串",
        )
    unknown_fields = set(plain_dict) - ALL_TEMPLATE_FIELDS
    if unknown_fields:
        raise HTTPException(
            status_code=422,
            detail=f"通知模板 {payload.template_type} 包含未知字段：{', '.join(sorted(map(str, unknown_fields)))}",
        )
    for field_name, field_tpl in plain_dict.items():
        if field_tpl is not None and not isinstance(field_tpl, str):
            raise HTTPException(
                status_code=422,
                detail=f"通知模板 {payload.template_type}.{field_name} 必须为字符串",
            )
        if isinstance(field_tpl, str):
            _validate_jinja2_template_safety(
                field_tpl,
                f"通知模板 {payload.template_type}.{field_name}",
            )
    rich_html = transpile_plain_template_to_rich_html(plain_raw, payload.template_type)
    if not rich_html:
        raise HTTPException(status_code=422, detail="普通模板格式无效，无法转译为 Rich Message 模板")
    return schemas.Response(success=True, data={"rich_html": rich_html})


@router.post(
    "/notification/template/validate",
    summary="校验通知模板语法与渲染",
    response_model=schemas.Response,
)
async def validate_notification_template(
    payload: NotificationTemplateValidatePayload,
    _: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """校验普通模板与 Telegram Rich Message HTML 的语法、安全与双样例渲染结果。"""
    from app.helper.notification_template_editor import validate_notification_template_draft

    _validate_template_type_key(payload.template_type)
    result = await anyio.to_thread.run_sync(
        lambda: validate_notification_template_draft(
            template_type=payload.template_type,
            plain_template=payload.plain_template,
            rich_html=payload.rich_html,
            safety_validator=_validate_jinja2_template_safety,
            randomize_image=payload.randomize_image,
        )
    )
    return schemas.Response(success=True, data=result)


@router.get(
    "/notification/template/{template_type}",
    summary="获取通知模板双栏内容",
    response_model=schemas.Response,
)
async def get_notification_template(
    template_type: str,
    _: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """读取指定场景的普通模板与 Telegram Rich Message HTML 模板（未自定义时按普通模板自动转译）。"""
    from app.helper.notification_template_editor import (
        get_repaired_notification_templates,
        split_notification_template_parts,
        transpile_plain_template_to_rich_html,
    )

    _validate_template_type_key(template_type)
    oper = SystemConfigOper()
    templates, changed = get_repaired_notification_templates(
        oper.get(SystemConfigKey.NotificationTemplates)
    )
    if changed:
        await oper.async_set(SystemConfigKey.NotificationTemplates, templates)
    raw_template = templates.get(template_type) or "{}"
    plain_template, rich_html = split_notification_template_parts(raw_template)
    rich_is_generated = False
    if not rich_html.strip():
        rich_html = transpile_plain_template_to_rich_html(plain_template, template_type)
        rich_is_generated = bool(rich_html.strip())
    return schemas.Response(
        success=True,
        data={
            "template_type": template_type,
            "plain_template": plain_template,
            "rich_html": rich_html,
            "rich_is_generated": rich_is_generated,
            "raw_template": raw_template,
        },
    )


@router.post(
    "/notification/template/{template_type}",
    summary="保存通知模板双栏内容",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def save_notification_template(
    template_type: str,
    payload: NotificationTemplateSavePayload,
    _: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """校验并将普通模板与可选 Rich Message HTML 模板合并持久化。"""
    from app.helper.notification_template_editor import (
        get_repaired_notification_templates,
        merge_notification_template_parts,
        validate_notification_template_draft,
    )

    _validate_template_type_key(template_type)
    validation = await anyio.to_thread.run_sync(
        lambda: validate_notification_template_draft(
            template_type=template_type,
            plain_template=payload.plain_template,
            rich_html=payload.rich_html,
            safety_validator=_validate_jinja2_template_safety,
        )
    )
    error_detail = _format_template_validation_error_detail(
        validation,
        include_rich=True,
    )
    if error_detail:
        raise HTTPException(status_code=422, detail=error_detail)

    try:
        merged = merge_notification_template_parts(
            plain_template=payload.plain_template,
            rich_html=payload.rich_html,
            safety_validator=_validate_jinja2_template_safety,
            label_prefix=f"通知模板 {template_type}",
        )
    except ValueError as err:
        raise HTTPException(status_code=422, detail=str(err)) from err

    async with _get_notification_template_save_lock():
        oper = SystemConfigOper()
        with _notification_template_save_thread_lock:
            templates, _ = get_repaired_notification_templates(
                oper.get(SystemConfigKey.NotificationTemplates)
            )
            templates[template_type] = merged
        await oper.async_set(SystemConfigKey.NotificationTemplates, templates)

    await eventmanager.async_send_event(
        etype=EventType.ConfigChanged,
        data=ConfigChangeEventData(
            key=SystemConfigKey.NotificationTemplates.value,
            value=templates,
            change_type="update",
        ),
    )
    return schemas.Response(
        success=True,
        message="模板保存成功",
        data={
            "template_type": template_type,
            "raw_template": merged,
        },
    )


@router.get("/message", summary="实时消息")
async def get_message(
    request: Request,
    _: schemas.TokenPayload = Depends(verify_resource_admin),
):
    """
    实时获取系统消息，返回格式为SSE（仅管理员资源会话，防止普通用户破坏性消费管理员系统队列）
    """
    message = MessageHelper()

    async def event_generator():
        try:
            while not global_vars.is_system_stopped:
                if await request.is_disconnected():
                    break
                detail = message.get()
                yield f"data: {detail or ''}\n\n"
                await asyncio.sleep(3)
        except asyncio.CancelledError:
            return

    return StreamingResponse(event_generator(), media_type="text/event-stream")


class _ReversedLogChunkReader:
    """
    从文件尾部按固定字节块倒序读取并按行反转输出，精确等价于
    `"\\n".join(text.split("\\n")[::-1])`，同时避免一次性将大文件读入事件循环内存。
    """

    def __init__(self, file_path: Path, chunk_size: int = _LOG_REVERSE_CHUNK_SIZE):
        self._file = open(file_path, "rb")
        self._chunk_size = max(1, int(chunk_size))
        self._file.seek(0, os.SEEK_END)
        self._pos = self._file.tell()
        self._carry = b""
        self._strip_trailing_cr = False
        self._emitted = False
        self._done = self._pos == 0

    @staticmethod
    def _decode_and_reverse(raw: bytes) -> str:
        """解码字节块、统一换行符并按行倒序拼接。"""
        text = raw.decode("utf-8", errors="replace").replace("\r\n", "\n").replace("\r", "\n")
        return "\n".join(reversed(text.split("\n")))

    def read_next_chunk(self) -> Optional[str]:
        """读取并返回下一段倒序日志文本，到达文件开头后返回 None。"""
        if self._done:
            return None

        while self._pos > 0:
            read_size = min(self._chunk_size, self._pos)
            self._pos -= read_size
            self._file.seek(self._pos)
            data = self._file.read(read_size)
            if self._strip_trailing_cr:
                if data.endswith(b"\r"):
                    data = data[:-1]
                self._strip_trailing_cr = False

            buf = data + self._carry
            if self._pos > 0:
                nl_idx = buf.find(b"\n")
                if nl_idx == -1:
                    self._carry = buf
                    continue
                if nl_idx == 0:
                    # 块首的 \n 可能与前一块末尾的 \r 组成 CRLF，标记后在上一块去尾
                    self._carry = b""
                    self._strip_trailing_cr = True
                elif buf[nl_idx - 1 : nl_idx] == b"\r":
                    self._carry = buf[: nl_idx - 1]
                else:
                    self._carry = buf[:nl_idx]
                ready = buf[nl_idx + 1 :]
                chunk = self._decode_and_reverse(ready)
                prefix = "\n" if self._emitted else ""
                self._emitted = True
                return f"{prefix}{chunk}"

            # 到达文件开头，输出最后剩余内容
            self._carry = b""
            self._done = True
            chunk = self._decode_and_reverse(buf)
            prefix = "\n" if self._emitted else ""
            self._emitted = True
            return f"{prefix}{chunk}"

        self._done = True
        return None

    def close(self) -> None:
        """关闭底层只读文件句柄。"""
        if not self._file.closed:
            self._file.close()


@router.get("/logging", summary="实时日志")
async def get_logging(
    request: Request,
    length: Optional[int] = 50,
    logfile: Optional[str] = "moviepilot.log",
    _: schemas.TokenPayload = Depends(_verify_log_resource_superuser),
):
    """
    实时获取系统日志。
    length == -1 时以 text/plain 分块流式倒序返回全部日志；
    否则返回 SSE 实时流，保持历史与实时 tail 零丢行并支持滚动轮转自动续传。
    """
    base_path = AsyncPath(settings.LOG_PATH)
    log_path = base_path / logfile

    if not await SecurityUtils.async_is_safe_path(
        base_path=base_path, user_path=log_path, allowed_suffixes={".log"}
    ):
        raise HTTPException(status_code=404, detail="Not Found")

    if not await log_path.exists() or not await log_path.is_file():
        raise HTTPException(status_code=404, detail="Not Found")

    async def log_generator():
        f = None
        try:
            tail_limit = max(length if length is not None else 50, 50)
            lines_queue = deque(maxlen=tail_limit)

            # 使用单一二进制文件句柄衔接尾部历史与实时 tail，避免关闭重开窗口丢日志
            f = await aiofiles.open(log_path, mode="rb")
            fd_stat = os.fstat(f.fileno())
            current_ino = fd_stat.st_ino
            file_size = fd_stat.st_size

            if file_size > _LOG_HISTORY_MAX_BYTES:
                position = file_size - _LOG_HISTORY_MAX_BYTES
                await f.seek(position)
                raw_history = await f.read()
                first_newline = raw_history.find(b"\n")
                if first_newline != -1:
                    raw_history = raw_history[first_newline + 1 :]
            else:
                raw_history = await f.read()

            # 精确记录历史读取结束时的字节偏移，后续实时 tail 从此处无缝衔接
            offset = await f.tell()
            history_text = raw_history.decode("utf-8", errors="replace")
            for line in history_text.splitlines():
                stripped = line.strip()
                if stripped:
                    lines_queue.append(stripped)

            last_emit_time = time.monotonic()
            for line in lines_queue:
                last_emit_time = time.monotonic()
                yield f"data: {line}\n\n"

            while not global_vars.is_system_stopped:
                if await request.is_disconnected():
                    break

                # 若上一轮轮转期间关闭了旧句柄且新文件暂未出现，先尝试重新打开，禁止对 None 调用 readline
                if f is None:
                    try:
                        f = await aiofiles.open(log_path, mode="rb")
                    except FileNotFoundError:
                        now = time.monotonic()
                        if now - last_emit_time >= _LOG_SSE_HEARTBEAT_INTERVAL:
                            last_emit_time = now
                            yield ": keepalive\n\n"
                        await asyncio.sleep(_LOG_SSE_POLL_INTERVAL)
                        continue
                    new_stat = os.fstat(f.fileno())
                    current_ino = new_stat.st_ino
                    offset = 0
                    while True:
                        raw_line = await f.readline()
                        if not raw_line:
                            break
                        offset = await f.tell()
                        line = raw_line.decode("utf-8", errors="replace").strip()
                        if line:
                            last_emit_time = time.monotonic()
                            yield f"data: {line}\n\n"
                    continue

                try:
                    path_stat = await log_path.stat()
                except FileNotFoundError:
                    # 轮转瞬间新文件尚未就位，先读尽旧句柄残留行后短暂等待
                    if f is not None:
                        while True:
                            raw_line = await f.readline()
                            if not raw_line:
                                break
                            offset = await f.tell()
                            line = raw_line.decode("utf-8", errors="replace").strip()
                            if line:
                                last_emit_time = time.monotonic()
                                yield f"data: {line}\n\n"
                    await asyncio.sleep(_LOG_SSE_POLL_INTERVAL)
                    continue

                inode_changed = path_stat.st_ino != current_ino
                truncated = path_stat.st_size < offset

                if inode_changed or truncated:
                    # 发生 rollover 时先排空旧句柄残留行，避免旧卷末尾日志丢失
                    if inode_changed and f is not None:
                        while True:
                            raw_line = await f.readline()
                            if not raw_line:
                                break
                            offset = await f.tell()
                            line = raw_line.decode("utf-8", errors="replace").strip()
                            if line:
                                last_emit_time = time.monotonic()
                                yield f"data: {line}\n\n"

                    if f is not None:
                        await f.close()
                        f = None
                    try:
                        f = await aiofiles.open(log_path, mode="rb")
                    except FileNotFoundError:
                        await asyncio.sleep(_LOG_SSE_POLL_INTERVAL)
                        continue
                    new_stat = os.fstat(f.fileno())
                    current_ino = new_stat.st_ino
                    offset = 0

                    # 立即读尽新文件已写入内容，不额外空等一个轮询周期
                    while True:
                        raw_line = await f.readline()
                        if not raw_line:
                            break
                        offset = await f.tell()
                        line = raw_line.decode("utf-8", errors="replace").strip()
                        if line:
                            last_emit_time = time.monotonic()
                            yield f"data: {line}\n\n"
                    continue

                if path_stat.st_size > offset:
                    # 循环读尽全部新增行并推进精确字节偏移，避免批量写入只推首行丢尾
                    while True:
                        raw_line = await f.readline()
                        if not raw_line:
                            break
                        offset = await f.tell()
                        line = raw_line.decode("utf-8", errors="replace").strip()
                        if line:
                            last_emit_time = time.monotonic()
                            yield f"data: {line}\n\n"
                else:
                    now = time.monotonic()
                    if now - last_emit_time >= _LOG_SSE_HEARTBEAT_INTERVAL:
                        last_emit_time = now
                        yield ": keepalive\n\n"
                    await asyncio.sleep(_LOG_SSE_POLL_INTERVAL)
        except asyncio.CancelledError:
            return
        except Exception as err:
            logger.error(f"日志读取异常: {err}")
            yield f"data: 日志读取异常: {err}\n\n"
        finally:
            if f is not None:
                try:
                    await f.close()
                except Exception:
                    pass

    # 根据length参数返回不同的响应
    if length == -1:
        if not await log_path.exists():
            return Response(content="日志文件不存在！", media_type="text/plain")
        try:
            reader = await anyio.to_thread.run_sync(
                _ReversedLogChunkReader,
                Path(str(log_path)),
                _LOG_REVERSE_CHUNK_SIZE,
            )
        except Exception as e:
            return Response(content=f"读取日志文件失败: {e}", media_type="text/plain")

        async def reversed_log_stream():
            try:
                while True:
                    chunk = await anyio.to_thread.run_sync(reader.read_next_chunk)
                    if chunk is None:
                        break
                    yield chunk
            finally:
                await anyio.to_thread.run_sync(reader.close)

        return StreamingResponse(reversed_log_stream(), media_type="text/plain")
    else:
        return StreamingResponse(
            log_generator(),
            media_type="text/event-stream",
            headers={
                "Cache-Control": "no-cache",
                "X-Accel-Buffering": "no",
            },
        )


@router.get(
    "/logging/scopes",
    summary="查询日志板块与配额概览",
    response_model=schemas.LogScopesResponse,
)
async def get_logging_scopes(
    _: schemas.TokenPayload = Depends(_verify_log_resource_superuser),
) -> schemas.LogScopesResponse:
    """
    返回全部 11 个系统日志板块与独立插件日志板块的大小、最新序号及近 1 小时告警错误统计。
    """
    return await anyio.to_thread.run_sync(LogHelper().get_scopes_info)


@router.get(
    "/logging/query",
    summary="多板块结构化日志查询与历史分页",
    response_model=schemas.LogQueryResponse,
)
async def query_logging(
    scope: str = "all",
    level: Optional[str] = None,
    q: Optional[str] = None,
    trace_id: Optional[str] = None,
    subscribe_id: Optional[int] = None,
    workflow_id: Optional[int] = None,
    since: Optional[int] = None,
    until: Optional[int] = None,
    before_cursor: Optional[str] = None,
    limit: Annotated[int, Query(ge=1, le=1000)] = 200,
    _: schemas.TokenPayload = Depends(_verify_log_resource_superuser),
) -> schemas.LogQueryResponse:
    """
    按板块、级别、关键词、链路标签与时间区间查询结构化日志，支持向上翻页加载历史轮转文件。
    """
    try:
        return await LogHelper().async_query(
            scope=scope,
            level=level,
            q=q,
            trace_id=trace_id,
            subscribe_id=subscribe_id,
            workflow_id=workflow_id,
            since=since,
            until=until,
            before_cursor=before_cursor,
            limit=limit,
        )
    except ValueError as err:
        raise HTTPException(status_code=400, detail=str(err)) from err


@router.get("/logging/stream", summary="多板块事件驱动实时日志流")
async def stream_logging(
    request: Request,
    scope: str = "all",
    level: Optional[str] = None,
    q: Optional[str] = None,
    trace_id: Optional[str] = None,
    subscribe_id: Optional[int] = None,
    workflow_id: Optional[int] = None,
    after_seq: Optional[int] = None,
    initial_limit: Annotated[int, Query(ge=0, le=1000)] = 100,
    last_event_id: Annotated[Optional[str], Header(alias="Last-Event-ID")] = None,
    _: schemas.TokenPayload = Depends(_verify_log_resource_superuser),
) -> StreamingResponse:
    """
    基于内存广播器的事件驱动批量 SSE 日志流（零磁盘 stat 轮询）。

    支持 ``after_seq`` 与 ``Last-Event-ID`` 断点续传；实时阶段每 100ms 或累计 50 条
    合并输出 ``event: batch`` 帧，空闲每 15 秒发送 ``: keepalive`` 心跳。
    """
    try:
        normalized_scope, _ = normalize_scope_identifier(scope)
    except ValueError as err:
        raise HTTPException(status_code=400, detail=str(err)) from err

    # 解析断点续传序号：显式 query 参数 after_seq 优先，其次读取 Last-Event-ID 请求头
    effective_after_seq = after_seq
    if effective_after_seq is None:
        raw_last_id = last_event_id
        if raw_last_id is None and hasattr(request, "headers"):
            raw_last_id = request.headers.get("last-event-id")
        if raw_last_id is not None and str(raw_last_id).strip().isdigit():
            effective_after_seq = int(str(raw_last_id).strip())

    criteria = build_filter_criteria(
        level=level,
        q=q,
        trace_id=trace_id,
        subscribe_id=subscribe_id,
        workflow_id=workflow_id,
    )
    helper = LogHelper()

    def _encode_batch_frame(items: list[schemas.LogRecordItem], fallback_seq: int) -> tuple[str, int]:
        """将结构化日志列表序列化为标准 SSE event: batch 帧。"""
        max_seq = max((item.seq for item in items), default=fallback_seq)
        event_id = max(max_seq, fallback_seq)
        payload = json.dumps(
            [item.model_dump() for item in items],
            ensure_ascii=False,
        )
        return f"event: batch\nid: {event_id}\ndata: {payload}\n\n", event_id

    async def batch_event_generator():
        """按批次推送初始补发与实时保序 SSE 日志帧，空闲时输出心跳并在断连后注销订阅者。"""
        loop = asyncio.get_running_loop()
        # 先订阅再补发初始记录，避免建连窗口漏掉实时产生的日志
        subscriber = helper.broadcaster.subscribe(
            scope=normalized_scope,
            criteria=criteria,
            loop=loop,
        )
        try:
            last_sent_seq = effective_after_seq or 0
            initial_items = await anyio.to_thread.run_sync(
                lambda: helper.get_stream_initial_records(
                    scope=normalized_scope,
                    level=level,
                    q=q,
                    trace_id=trace_id,
                    subscribe_id=subscribe_id,
                    workflow_id=workflow_id,
                    after_seq=effective_after_seq,
                    initial_limit=initial_limit,
                )
            )
            last_emit_time = time.monotonic()
            if initial_items:
                frame, last_sent_seq = _encode_batch_frame(initial_items, last_sent_seq)
                last_emit_time = time.monotonic()
                yield frame

            while not global_vars.is_system_stopped:
                if await request.is_disconnected():
                    break

                # 等待首条实时日志，同时按空闲周期检查断连与发送心跳
                now = time.monotonic()
                until_heartbeat = max(
                    0.0,
                    _LOG_SSE_HEARTBEAT_INTERVAL - (now - last_emit_time),
                )
                wait_timeout = (
                    min(_LOG_SSE_IDLE_CHECK_INTERVAL, until_heartbeat)
                    if until_heartbeat > 0
                    else _LOG_SSE_IDLE_CHECK_INTERVAL
                )
                try:
                    first_item = await asyncio.wait_for(
                        subscriber.queue.get(),
                        timeout=max(0.01, wait_timeout),
                    )
                except asyncio.TimeoutError:
                    now = time.monotonic()
                    if now - last_emit_time >= _LOG_SSE_HEARTBEAT_INTERVAL:
                        last_emit_time = now
                        yield ": keepalive\n\n"
                    continue

                batch: list[schemas.LogRecordItem] = []
                if first_item.seq <= 0 or first_item.seq > last_sent_seq:
                    batch.append(first_item)

                # 在 100ms 窗口内或达到 50 条上限前合并突发日志，优先无阻塞排空就绪队列
                batch_deadline = time.monotonic() + _LOG_SSE_BATCH_INTERVAL
                while len(batch) < _LOG_SSE_BATCH_SIZE:
                    try:
                        next_item = subscriber.queue.get_nowait()
                    except asyncio.QueueEmpty:
                        remaining = batch_deadline - time.monotonic()
                        if remaining <= 0:
                            break
                        try:
                            next_item = await asyncio.wait_for(
                                subscriber.queue.get(),
                                timeout=remaining,
                            )
                        except asyncio.TimeoutError:
                            break
                    if next_item.seq <= 0 or next_item.seq > last_sent_seq:
                        batch.append(next_item)

                if batch:
                    frame, last_sent_seq = _encode_batch_frame(batch, last_sent_seq)
                    last_emit_time = time.monotonic()
                    yield frame
        except asyncio.CancelledError:
            return
        finally:
            helper.broadcaster.unsubscribe(subscriber)

    return StreamingResponse(
        batch_event_generator(),
        media_type="text/event-stream",
        headers={
            "Cache-Control": "no-cache, no-transform",
            "X-Accel-Buffering": "no",
        },
    )


@router.get("/logging/download/{name}", summary="下载日志")
async def download_logging(
    name: str,
    _: schemas.TokenPayload = Depends(_verify_log_resource_superuser),
) -> StreamingResponse:
    """
    按目标标识（``moviepilot``、``all``、``scope:<id>``、``plugin:<id>`` 或旧格式 ``<plugin_id>``）
    流式打包下载滚动日志 zip 文件。
    """
    return await _build_log_zip_response(name)


@router.get(
    "/versions", summary="查询Github所有Release版本", response_model=schemas.Response
)
async def latest_version(_: User = Depends(get_current_admin_async)):
    """
    查询Github所有Release版本（仅管理员）
    """
    version_res = await AsyncRequestUtils(
        proxies=settings.PROXY, headers=settings.GITHUB_HEADERS
    ).get_res(f"https://api.github.com/repos/4Nest/moviepilot-neo/releases")
    if version_res is not None and version_res.status_code == 200:
        try:
            ver_json = version_res.json()
        except ValueError:
            return schemas.Response(success=False)
        if ver_json:
            return schemas.Response(success=True, data=ver_json)
    return schemas.Response(success=False)


@router.post("/words/sync", summary="手动同步远程词表", response_model=schemas.Response)
def sync_remote_words(
    source_url: Optional[str] = None,
    _: User = Depends(get_current_admin),
):
    """
    立即同步远程词表（仅管理员）。source_url 指定单个源,缺省同步全部源。
    远程内容追加合并到本地词表,不覆盖本地编辑。
    """
    from app.chain.words import WordsSyncChain
    result = WordsSyncChain().sync(source_url=source_url)
    return schemas.Response(
        success=result.get("success", False),
        message=result.get("message"),
        data=result,
    )


@router.get("/words/sync/status", summary="查询词表同步状态", response_model=schemas.Response)
def remote_words_sync_status(_: User = Depends(get_current_admin)):
    """返回同步源列表与各词表远程行数统计（仅管理员）。"""
    from app.chain.words import WordsSyncChain
    return schemas.Response(success=True, data=WordsSyncChain.status())


@router.get("/words/synced", summary="查询远程同步词表内容", response_model=schemas.Response)
def remote_synced_words(_: User = Depends(get_current_admin)):
    """返回各类词表的远程同步内容(按源分组),供前端单独展示（仅管理员）。"""
    from app.chain.words import WordsSyncChain
    from app.chain.words import WORDS_TABLE_IDS
    data = {
        table_id: [
            {"source": source_url, "lines": lines}
            for source_url, lines in WordsSyncChain.get_synced_lines(config_key)
        ]
        for table_id, config_key in WORDS_TABLE_IDS.items()
    }
    return schemas.Response(success=True, data=data)


@router.get("/ruletest", summary="过滤规则测试", response_model=schemas.Response)
def ruletest(
    title: str,
    rulegroup_name: str,
    subtitle: Optional[str] = None,
    _: User = Depends(get_current_admin),
):
    """
    过滤规则测试，规则类型 1-订阅，2-洗版，3-搜索
    """
    metainfo = MetaInfo(title=title, subtitle=subtitle)
    torrent = schemas.TorrentInfo(
        title=title,
        description=subtitle,
    )
    # 查询规则组详情
    rulegroup = RuleHelper().get_rule_group(rulegroup_name)
    result_data = {
        "title": title,
        "subtitle": subtitle,
        "rulegroup_name": rulegroup_name,
        "rulegroup": rulegroup.model_dump() if rulegroup else None,
        "meta_info": metainfo.to_dict(),
        "media_info": None,
        "torrent_info": torrent.model_dump(),
        "priority": None,
        "matched": False,
    }
    if not rulegroup:
        return schemas.Response(
            success=False,
            message=f"过滤规则组 {rulegroup_name} 不存在！",
            data=result_data,
        )

    # 根据标题查询媒体信息
    media_info = MediaChain().recognize_by_meta(
        metainfo,
        obtain_images=False,
    )
    result_data["media_info"] = media_info.to_dict() if media_info else None
    if not media_info:
        return schemas.Response(
            success=False,
            message="未识别到媒体信息！",
            data=result_data,
        )

    # 过滤
    result = SearchChain().filter_torrents(
        rule_groups=[rulegroup.name], torrent_list=[torrent], mediainfo=media_info
    )
    if not result:
        return schemas.Response(
            success=False,
            message="不符合过滤规则！",
            data=result_data,
        )
    result_data.update(
        {
            "matched": True,
            "priority": 100 - result[0].pri_order + 1,
            "torrent_info": result[0].model_dump(),
        }
    )
    return schemas.Response(
        success=True,
        data=result_data,
    )


@router.get(
    "/nettest/targets", summary="获取网络测试目标", response_model=schemas.Response
)
async def nettest_targets(_: User = Depends(get_current_admin_async)):
    """
    获取网络测试目标（仅管理员）。

    这里只返回前端渲染所需的最小信息，避免把可请求 URL、内容校验规则和
    跳转白名单暴露给客户端。
    """
    return schemas.Response(
        success=True,
        data=[
            {
                "id": item["id"],
                "name": item["name"],
                "icon": item["icon"],
            }
            for item in _build_nettest_rules()
        ],
    )


@router.get("/nettest", summary="测试网络连通性")
async def nettest(
    target_id: str,
    _: User = Depends(get_current_admin_async),
):
    """
    按服务端下发的目标 ID 测试网络连通性。

    客户端不能提供请求地址或内容匹配条件；URL、代理、内容校验与重定向
    白名单全部由服务端规则决定。
    """
    target = _get_nettest_rule(target_id)
    if not target:
        return schemas.Response(success=False, message="测试目标不存在")
    # 记录开始的毫秒数
    start_time = datetime.now()
    url = target["url"]
    invalid_message = _validate_nettest_url(url)
    if invalid_message:
        logger.warning(f"拦截不安全的网络测试地址: {url}")
        return schemas.Response(success=False, message=invalid_message)

    request_utils = AsyncRequestUtils(
        proxies=settings.PROXY if target.get("proxy") else None,
        headers=target.get("headers"),
        timeout=10,
        ua=settings.NORMAL_USER_AGENT,
        verify=True,
        follow_redirects=False,
    )
    result = None
    current_url = url
    redirect_count = 0
    while redirect_count <= 3:
        result = await request_utils.get_res(current_url, allow_redirects=False)
        if result is None:
            break
        if result.status_code not in _NETTEST_REDIRECT_STATUS_CODES:
            break
        location = result.headers.get("location")
        if not location:
            break
        next_url = urljoin(current_url, location)
        if not _is_allowed_nettest_redirect(next_url, target):
            await _close_nettest_response(result)
            logger.warning(f"拦截网络测试重定向: {current_url} -> {next_url}")
            return schemas.Response(success=False, message="测试目标发生了未授权跳转")
        await _close_nettest_response(result)
        current_url = next_url
        redirect_count += 1
    if redirect_count > 3:
        return schemas.Response(success=False, message="测试目标重定向次数过多")
    # 计时结束的毫秒数
    end_time = datetime.now()
    time = round((end_time - start_time).total_seconds() * 1000)
    # 计算相关秒数
    if result is None:
        return schemas.Response(
            success=False,
            message=f"{target.get('proxy_name') or target.get('name')}无法连接",
            data={"time": time},
        )
    elif result.status_code == 200:
        expected_text = target.get("expected_text")
        if expected_text and expected_text.lower() not in (result.text or "").lower():
            return schemas.Response(
                success=False,
                message=target.get("invalid_message") or "无效响应",
                data={"time": time},
            )
        return schemas.Response(success=True, data={"time": time})
    else:
        if target.get("proxy_name"):
            # 加速代理失败
            message = f"{target['proxy_name']}已失效，错误码：{result.status_code}"
        else:
            message = f"错误码：{result.status_code}"
            if "github" in url:
                # 非加速代理访问github
                if result.status_code == 401:
                    message = "Github Token已失效，请检查配置"
                elif result.status_code in {403, 429}:
                    message = "触发限流，请配置Github Token"
        return schemas.Response(success=False, message=message, data={"time": time})


@router.get(
    "/modulelist", summary="查询已加载的模块ID列表", response_model=schemas.Response
)
def modulelist(_: User = Depends(get_current_admin)):
    """
    查询已加载的模块ID列表（仅管理员）
    """
    modules = []
    for module_id, module in ModuleManager().get_modules().items():
        name = module.get_name()
        modules.append(
            {
                "id": module_id,
                "name": name,
                "name_i18n": LocaleHelper.translate(
                    f"system.modules.{module_id}.name",
                    default=name,
                ),
                "name_key": f"system.modules.{module_id}.name",
            }
        )
    return schemas.Response(success=True, data={"modules": modules})


@router.get(
    "/moduletest/{moduleid}", summary="模块可用性测试", response_model=schemas.Response
)
def moduletest(moduleid: str, _: User = Depends(get_current_admin)):
    """
    模块可用性测试接口（仅管理员）
    """
    state, errmsg = ModuleManager().test(moduleid)
    return schemas.Response(success=state, message=errmsg)


@router.get(
    "/restart",
    summary="重启系统",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
def restart_system(_: User = Depends(get_current_admin)):
    """
    重启系统（仅管理员交互会话）
    """
    if not SystemHelper.can_restart():
        return schemas.Response(success=False, message="当前运行环境不支持重启操作！")
    ret, msg = SystemHelper.restart()
    return schemas.Response(success=ret, message=msg)


@router.post(
    "/upgrade",
    summary="升级并重启系统",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
def upgrade_system(
    mode: Annotated[str | None, Body()] = None,
    _: User = Depends(get_current_admin),
):
    """
    触发系统升级并重启（仅管理员）

    - 当前已开启自动升级时：直接重启，由启动流程完成升级。
    - 当前未开启自动升级时：写入一次性升级标记，本次重启后仅执行一次升级。
    """
    if not SystemHelper.can_restart():
        return schemas.Response(success=False, message="当前运行环境不支持升级操作！")

    ret, msg = SystemHelper.upgrade(mode=mode or "release")
    return schemas.Response(success=ret, message=msg)


@router.get("/runscheduler", summary="运行服务", response_model=schemas.Response)
def run_scheduler(jobid: str, _: User = Depends(get_current_admin)):
    """
    执行命令（仅管理员）
    """
    if not jobid:
        return schemas.Response(success=False, message="命令不能为空！")
    if jobid in {"recommend_refresh", "cookiecloud"}:
        Scheduler().start(jobid, manual=True)
    else:
        Scheduler().start(jobid)
    return schemas.Response(success=True)


@router.get(
    "/runscheduler2", summary="运行服务（API_TOKEN）", response_model=schemas.Response
)
def run_scheduler2(jobid: str, _: Annotated[str, Depends(verify_apitoken)]):
    """
    执行命令（API_TOKEN认证）
    """
    if not jobid:
        return schemas.Response(success=False, message="命令不能为空！")

    if jobid in {"recommend_refresh", "cookiecloud"}:
        Scheduler().start(jobid, manual=True)
    else:
        Scheduler().start(jobid)
    return schemas.Response(success=True)

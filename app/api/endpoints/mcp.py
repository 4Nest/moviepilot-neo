"""
提供 MCP 工具、只读资源与提示词模板的 HTTP 接入（JSON-RPC 2.0 over Streamable HTTP）
"""

import asyncio
import hmac
import inspect
import json
import re
from dataclasses import dataclass, field
from types import SimpleNamespace
from typing import Annotated, Any, Awaitable, Callable, Dict, List, Literal, Optional, Union

from fastapi import APIRouter, Depends, HTTPException, Request
from fastapi.concurrency import run_in_threadpool
from fastapi.responses import JSONResponse, Response

from app import schemas
from app.api.endpoints import download as download_endpoint
from app.api.endpoints import transfer as transfer_endpoint
from app.chain import _subscribe_state
from app.chain.download import DownloadChain
from app.chain.media import MediaChain
from app.chain.search import SearchChain
from app.chain.subscribe import SubscribeChain
from app.chain.transfer import TransferChain
from app.chain.workflow import WorkflowChain
from app.core.config import settings
from app.core.event import eventmanager
from app.core.metainfo import MetaInfo
from app.core.security import require_interactive_session
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.mcpapikey_oper import (
    McpApiKeyOper,
    McpApiKeySnapshot,
    format_utc_iso,
    is_key_expired,
    is_personal_mcp_key,
)
from app.db.models.user import User
from app.db.site_oper import SiteOper
from app.db.subscribe_oper import SubscribeOper
from app.db.transferhistory_oper import TransferHistoryOper
from app.db.user_oper import (
    UserOper,
    get_current_active_user_async,
    get_current_admin_async,
)
from app.db.workflow_oper import WorkflowOper
from app.helper.log import LogHelper
from app.log import logger
from app.schemas.mcp import (
    McpApiKeyCreateRequest,
    McpApiKeyCreateResponse,
    McpApiKeyInfo,
    McpJsonRpcError,
    McpJsonRpcResponse,
    McpPromptArgument,
    McpPromptInfo,
    McpResourceInfo,
    McpToolAnnotations,
    McpToolInfo,
    ToolCallData,
    ToolCallRequest,
)
from app.schemas.subscribe import Subscribe as SubscribeSchema
from app.schemas.types import EventType, MediaType
from app.utils import rust_accel
from app.utils.string import StringUtils
from version import APP_VERSION

router = APIRouter()

# MCP 协议版本
MCP_PROTOCOL_VERSIONS = ["2025-11-25", "2025-06-18", "2024-11-05"]
# 默认使用最新版本
MCP_PROTOCOL_VERSION = MCP_PROTOCOL_VERSIONS[0]

# 允许通过 subscribe.update 修改的字段白名单（安全收敛，拒绝随意改写内部状态或归属用户）
_SUBSCRIBE_UPDATABLE_FIELDS = frozenset({
    "state",
    "quality",
    "resolution",
    "effect",
    "include",
    "exclude",
    "filter_groups",
    "sites",
    "best_version",
    "best_version_full",
    "include_variants",
    "include_variant_types",
    "start_episode",
    "total_episode",
    "save_path",
    "downloader",
    "custom_words",
    "keyword",
    "episode_group",
    "media_category",
})

# 后台触发的异步任务引用集合，避免任务被 GC 回收
_BACKGROUND_TASKS: set[asyncio.Task[Any]] = set()


@dataclass(frozen=True)
class McpPrincipal:
    """MCP 请求实时鉴权主体：区分全局 API_TOKEN（管理员集成）与用户个人 MCP 密钥。"""

    auth_type: Literal["global_api_token", "personal_mcp_key"]
    is_admin: bool
    username: str
    user_id: Optional[int] = None
    key_id: Optional[str] = None


@dataclass
class McpTool:
    """
    MCP 工具定义：名称、说明、参数 JSON Schema、行为注解、权限边界与异步处理器
    """
    name: str
    description: str
    input_schema: Dict[str, Any]
    handler: Callable[..., Awaitable[str]]
    annotations: McpToolAnnotations = field(default_factory=McpToolAnnotations)
    admin_only: bool = False


@dataclass
class McpResource:
    """
    MCP 只读资源定义
    """
    uri: str
    name: str
    description: str
    handler: Callable[..., Awaitable[str]]
    mime_type: str = "application/json"
    admin_only: bool = False


@dataclass
class McpPrompt:
    """
    MCP 提示词模板定义
    """
    name: str
    description: str
    arguments: List[McpPromptArgument]
    builder: Callable[[Dict[str, Any]], Dict[str, Any]]
    admin_only: bool = False


def _is_canonical_admin_user(user: Any) -> bool:
    """判断用户是否为系统活跃的 canonical admin（与全站 get_current_admin 口径一致）。"""
    return bool(
        user
        and getattr(user, "is_active", False)
        and getattr(user, "is_superuser", False)
        and getattr(user, "name", None) == settings.SUPERUSER
    )


def _default_admin_principal() -> McpPrincipal:
    """返回默认的管理员集成主体，便于内部或单测直接调用工具处理器。"""
    return McpPrincipal(
        auth_type="global_api_token",
        is_admin=True,
        username=settings.SUPERUSER,
    )


def _serialize_mcp_key_info(record: McpApiKeySnapshot) -> McpApiKeyInfo:
    """将 McpApiKeySnapshot 序列化为脱敏响应结构。"""
    return McpApiKeyInfo(
        key_id=str(record.key_id),
        name=str(record.name),
        key_prefix=str(record.key_prefix),
        created_at=format_utc_iso(record.created_at),
        expires_at=format_utc_iso(record.expires_at),
        last_used_at=format_utc_iso(record.last_used_at),
        is_expired=is_key_expired(record),
    )


def _verify_mcp_auth(request: Request) -> McpPrincipal:
    """
    MCP 鉴权依赖：
    - 个人 MCP 密钥（`mpm_` 前缀）：仅接受 X-API-KEY 或 Authorization: Bearer 请求头，
      严禁通过 URL `?apikey=` 传递；实时查库校验密钥有效性、未过期及用户活跃态与权限。
    - 全局 API_TOKEN：保持 100% 向后兼容（支持 X-API-KEY、Bearer 与 ?apikey=，管理员级权限）。
    """
    header_candidate = (request.headers.get("X-API-KEY") or "").strip()
    if not header_candidate:
        auth_header = (request.headers.get("Authorization") or "").strip()
        if auth_header.lower().startswith("bearer "):
            header_candidate = auth_header[7:].strip()
    query_candidate = (request.query_params.get("apikey") or "").strip()

    # 明确拒绝通过 URL 查询参数传递个人 MCP 密钥，防止泄露到代理/访问日志
    if not header_candidate and is_personal_mcp_key(query_candidate):
        raise HTTPException(
            status_code=401,
            detail="个人 MCP 密钥仅支持通过 X-API-KEY 或 Authorization 请求头传递，禁止放入 URL 参数",
        )

    if is_personal_mcp_key(header_candidate):
        auth_result = McpApiKeyOper().authenticate(header_candidate)
        if not auth_result:
            raise HTTPException(
                status_code=401,
                detail="个人 MCP 密钥无效、已过期或账号已停用",
            )
        record, user = auth_result
        return McpPrincipal(
            auth_type="personal_mcp_key",
            is_admin=_is_canonical_admin_user(user),
            username=str(user.name),
            user_id=int(user.id),
            key_id=str(record.key_id),
        )

    candidate = header_candidate or query_candidate
    expected = str(settings.API_TOKEN or "").strip()
    if not expected:
        raise HTTPException(status_code=401, detail="未配置 API_TOKEN")
    if not candidate or not hmac.compare_digest(candidate, expected):
        raise HTTPException(
            status_code=401,
            detail="认证失败：请提供有效的 X-API-KEY 或 Bearer API_TOKEN",
        )
    return _default_admin_principal()


def _model_to_dict(instance: Any) -> Dict[str, Any]:
    """
    将 ORM 实例已加载字段转为字典，避免异步上下文中触发懒加载
    """
    values = instance.__dict__
    return {column.name: values.get(column.name) for column in instance.__table__.columns}


def _is_strict_int(value: Any) -> bool:
    """严格判断是否为整数（排除 Python 中属于 int 子类的 bool）。"""
    return isinstance(value, int) and not isinstance(value, bool)


def _clamp_int(value: Any, *, name: str, default: int, minimum: int, maximum: int) -> int:
    """校验并收敛整数分页/条数参数。"""
    if value is None:
        return default
    if not _is_strict_int(value):
        raise ValueError(f"{name} 必须为整数")
    if value < minimum or value > maximum:
        raise ValueError(f"{name} 取值必须在 {minimum} 到 {maximum} 之间")
    return value


def _dumps(data: Any) -> str:
    """
    序列化工具结果为 JSON 文本
    """
    return json.dumps(data, ensure_ascii=False, default=str)


def _parse_media_type(raw: Any) -> Optional[MediaType]:
    """解析媒体类型参数，空值返回 None。"""
    if raw is None or raw == "":
        return None
    if not isinstance(raw, str):
        raise ValueError("type 必须为字符串：电影 或 电视剧")
    try:
        return MediaType(raw.strip())
    except ValueError as err:
        raise ValueError(f"不支持的媒体类型：{raw}，仅支持 电影/电视剧") from err


def _spawn_background_task(coro: Awaitable[Any], label: str) -> None:
    """安全调度后台异步任务，捕获异常并防止 GC 回收。"""
    async def _runner() -> None:
        try:
            await coro
        except Exception as err:
            logger.error(f"MCP 后台任务执行失败（{label}）：{err}", exc_info=True)

    task = asyncio.create_task(_runner())
    _BACKGROUND_TASKS.add(task)
    task.add_done_callback(_BACKGROUND_TASKS.discard)


def _tv_rename_format_has_variant() -> bool:
    """判断当前电视剧重命名格式是否包含 {{variant}}。"""
    return any(
        re.search(r"\bvariant\b", expr)
        for expr in re.findall(r"\{\{([^}]+)\}\}", str(settings.TV_RENAME_FORMAT or ""))
    )


def _serialize_subscribe_compact(subscribe: Any) -> Dict[str, Any]:
    """将订阅对象精简投影为适合 Agent 消费的高信噪比摘要。"""
    raw = _model_to_dict(subscribe) if hasattr(subscribe, "__table__") else dict(subscribe)
    return {
        "id": raw.get("id"),
        "name": raw.get("name"),
        "year": raw.get("year"),
        "type": raw.get("type"),
        "season": raw.get("season"),
        "tmdbid": raw.get("tmdbid"),
        "media_source": raw.get("media_source"),
        "media_id": raw.get("media_id"),
        "state": raw.get("state"),
        "total_episode": raw.get("total_episode"),
        "start_episode": raw.get("start_episode"),
        "lack_episode": raw.get("lack_episode"),
        "best_version": raw.get("best_version"),
        "include_variants": raw.get("include_variants"),
        "include_variant_types": raw.get("include_variant_types"),
        "quality": raw.get("quality"),
        "resolution": raw.get("resolution"),
        "include": raw.get("include"),
        "exclude": raw.get("exclude"),
        "filter_groups": raw.get("filter_groups"),
        "last_update": raw.get("last_update"),
    }


def _serialize_meta_summary(meta: Any) -> Optional[Dict[str, Any]]:
    """提取 MetaInfo 的核心识别字段（含 content_variant 与 part）。"""
    if not meta:
        return None
    return {
        "name": getattr(meta, "name", None),
        "cn_name": getattr(meta, "cn_name", None),
        "en_name": getattr(meta, "en_name", None),
        "year": getattr(meta, "year", None),
        "type": meta.type.value if getattr(meta, "type", None) else None,
        "season": getattr(meta, "begin_season", None),
        "episode": getattr(meta, "begin_episode", None),
        "episode_end": getattr(meta, "end_episode", None),
        "part": getattr(meta, "part", None),
        "content_variant": getattr(meta, "content_variant", None),
        "resolution": getattr(meta, "resource_pix", None),
        "resource_type": getattr(meta, "resource_type", None),
        "video_codec": getattr(meta, "video_encode", None),
        "video_bit": getattr(meta, "video_bit", None),
        "audio_codec": getattr(meta, "audio_encode", None),
        "effect": getattr(meta, "resource_effect", None),
        "web_source": getattr(meta, "web_source", None),
        "release_group": getattr(meta, "resource_team", None),
    }


def _serialize_media_summary(media: Any) -> Optional[Dict[str, Any]]:
    """提取 MediaInfo 的核心身份字段。"""
    if not media:
        return None
    return {
        "title": getattr(media, "title", None),
        "year": getattr(media, "year", None),
        "type": media.type.value if getattr(media, "type", None) else None,
        "category": getattr(media, "category", None),
        "tmdb_id": getattr(media, "tmdb_id", None),
        "douban_id": getattr(media, "douban_id", None),
        "bangumi_id": getattr(media, "bangumi_id", None),
        "imdb_id": getattr(media, "imdb_id", None),
        "media_source": getattr(media, "source", None),
        "media_id": getattr(media, "media_id", None),
        "vote_average": getattr(media, "vote_average", None),
        "overview": (getattr(media, "overview", None) or "")[:200],
    }


# ==================== 工具处理器 ====================


async def _tool_media_search(arguments: Dict[str, Any]) -> str:
    """
    按标题搜索媒体信息

    :param arguments: 工具参数，title 必填，source 可选
    :return: 识别元数据与候选媒体列表的 JSON 文本
    """
    title = arguments.get("title")
    if not title or not isinstance(title, str):
        raise ValueError("缺少必填参数 title")
    meta, medias = await run_in_threadpool(
        MediaChain().search, title=title, source=arguments.get("source")
    )
    items = []
    for media in (medias or [])[:10]:
        items.append({
            "title": media.title,
            "year": media.year,
            "type": media.type.value if media.type else None,
            "tmdb_id": media.tmdb_id,
            "douban_id": media.douban_id,
            "bangumi_id": media.bangumi_id,
            "media_source": media.source,
            "media_id": media.media_id,
            "overview": (media.overview or "")[:200],
        })
    result = {
        "meta": {
            "name": getattr(meta, "name", None),
            "year": getattr(meta, "year", None),
            "type": meta.type.value if getattr(meta, "type", None) else None,
            "season": getattr(meta, "begin_season", None),
            "episode": getattr(meta, "begin_episode", None),
            "part": getattr(meta, "part", None),
            "content_variant": getattr(meta, "content_variant", None),
        } if meta else None,
        "results": items,
    }
    return _dumps(result)


async def _tool_media_recognize(arguments: Dict[str, Any]) -> str:
    """
    识别种子标题、副标题或文件路径，返回解析元数据（含 content_variant）与匹配到的媒体详情
    """
    title = arguments.get("title")
    if not title or not isinstance(title, str) or not title.strip():
        raise ValueError("缺少必填参数 title")
    subtitle = arguments.get("subtitle")
    if subtitle is not None and not isinstance(subtitle, str):
        raise ValueError("subtitle 必须为字符串")
    source = arguments.get("source")
    if source is not None and not isinstance(source, str):
        raise ValueError("source 必须为字符串")

    meta = await run_in_threadpool(MetaInfo, title.strip(), subtitle=subtitle or None)
    media = await run_in_threadpool(MediaChain().recognize_by_meta, meta, source=source or None)
    return _dumps({
        "recognized": bool(media),
        "meta": _serialize_meta_summary(meta),
        "media": _serialize_media_summary(media),
    })


async def _tool_media_exists(arguments: Dict[str, Any]) -> str:
    """
    检查指定影视/季是否已存在于媒体服务器（Emby/Jellyfin/Plex）
    """
    title = arguments.get("title")
    tmdbid = arguments.get("tmdbid")
    if not title and tmdbid is None:
        raise ValueError("title 与 tmdbid 至少提供一个")
    if title is not None and not isinstance(title, str):
        raise ValueError("title 必须为字符串")
    if tmdbid is not None and (not _is_strict_int(tmdbid) or tmdbid <= 0):
        raise ValueError("tmdbid 必须为正整数")
    season = arguments.get("season")
    if season is not None and (not _is_strict_int(season) or season < 0):
        raise ValueError("season 必须为非负整数")
    mtype = _parse_media_type(arguments.get("type"))
    server = arguments.get("server")
    if server is not None and not isinstance(server, str):
        raise ValueError("server 必须为字符串")

    media_chain = MediaChain()
    mediainfo = None
    if tmdbid is not None:
        meta = MetaInfo(title or "")
        if mtype:
            meta.type = mtype
        if season is not None:
            meta.begin_season = season
        mediainfo = await run_in_threadpool(
            media_chain.recognize_media, meta=meta, mtype=mtype, tmdbid=tmdbid
        )
    else:
        meta = MetaInfo(title.strip())
        if mtype:
            meta.type = mtype
        if season is not None:
            meta.begin_season = season
        mediainfo = await run_in_threadpool(media_chain.recognize_by_meta, meta)

    if not mediainfo:
        return _dumps({"exists": False, "recognized": False, "message": "未识别到目标媒体"})

    exist_info = await run_in_threadpool(media_chain.media_exists, mediainfo, server=server or None)
    if not exist_info:
        return _dumps({
            "exists": False,
            "recognized": True,
            "media": _serialize_media_summary(mediainfo),
            "seasons": {},
        })

    seasons_map = exist_info.seasons or {}
    if season is not None:
        seasons_map = {season: seasons_map.get(season, [])} if season in seasons_map else {}
    return _dumps({
        "exists": True,
        "recognized": True,
        "server": exist_info.server,
        "server_type": exist_info.server_type,
        "item_id": exist_info.itemid,
        "media": _serialize_media_summary(mediainfo),
        "seasons": {str(k): v for k, v in seasons_map.items()},
    })


async def _tool_torrent_search(arguments: Dict[str, Any]) -> str:
    """
    检索站点种子资源（支持按 TMDB/豆瓣/Bangumi ID 或关键词搜索）
    """
    title = arguments.get("title")
    tmdbid = arguments.get("tmdbid")
    doubanid = arguments.get("doubanid")
    bangumiid = arguments.get("bangumiid")
    if not any([title, tmdbid, doubanid, bangumiid]):
        raise ValueError("title、tmdbid、doubanid、bangumiid 至少提供一个")
    if tmdbid is not None and (not _is_strict_int(tmdbid) or tmdbid <= 0):
        raise ValueError("tmdbid 必须为正整数")
    if bangumiid is not None and (not _is_strict_int(bangumiid) or bangumiid <= 0):
        raise ValueError("bangumiid 必须为正整数")
    season = arguments.get("season")
    if season is not None and (not _is_strict_int(season) or season < 0):
        raise ValueError("season 必须为非负整数")
    mtype = _parse_media_type(arguments.get("type"))
    sites = arguments.get("sites")
    if sites is not None:
        if not isinstance(sites, list) or not all(_is_strict_int(s) and s > 0 for s in sites):
            raise ValueError("sites 必须为正整数数组")
    rule_groups = arguments.get("rule_groups")
    if rule_groups is not None:
        if not isinstance(rule_groups, list) or not all(isinstance(g, str) for g in rule_groups):
            raise ValueError("rule_groups 必须为字符串数组")
    limit = _clamp_int(arguments.get("limit"), name="limit", default=20, minimum=1, maximum=50)

    search_chain = SearchChain()
    if tmdbid or doubanid or bangumiid:
        contexts = await run_in_threadpool(
            search_chain.search_by_id,
            tmdbid=tmdbid,
            doubanid=str(doubanid) if doubanid is not None else None,
            bangumiid=bangumiid,
            mtype=mtype,
            season=season,
            sites=sites,
            rule_groups=rule_groups,
        )
    else:
        if not isinstance(title, str) or not title.strip():
            raise ValueError("title 必须为非空字符串")
        contexts = await run_in_threadpool(
            search_chain.search_by_title,
            title=title.strip(),
            sites=sites,
            rule_groups=rule_groups,
        )

    items = []
    for ctx in (contexts or [])[:limit]:
        torrent = getattr(ctx, "torrent_info", None)
        meta = getattr(ctx, "meta_info", None)
        if not torrent:
            continue
        items.append({
            "site": getattr(torrent, "site", None),
            "site_name": getattr(torrent, "site_name", None),
            "title": getattr(torrent, "title", None),
            "description": (getattr(torrent, "description", None) or "")[:200],
            "size": getattr(torrent, "size", None),
            "size_text": StringUtils.str_filesize(getattr(torrent, "size", 0) or 0),
            "seeders": getattr(torrent, "seeders", None),
            "peers": getattr(torrent, "peers", None),
            "volume_factor": getattr(torrent, "volume_factor", None),
            "pubdate": getattr(torrent, "pubdate", None),
            "enclosure": getattr(torrent, "enclosure", None),
            "page_url": getattr(torrent, "page_url", None),
            "season_episode": getattr(meta, "season_episode", None) if meta else None,
            "content_variant": getattr(meta, "content_variant", None) if meta else None,
            "resolution": getattr(meta, "resource_pix", None) if meta else None,
            "video_codec": getattr(meta, "video_encode", None) if meta else None,
            "release_group": getattr(meta, "resource_team", None) if meta else None,
        })
    return _dumps({
        "total": len(contexts or []),
        "returned": len(items),
        "items": items,
    })


def _assert_subscribe_ownership(subscribe: Any, principal: McpPrincipal) -> None:
    """非管理员仅允许访问或操作归属本人的订阅。"""
    if principal.is_admin:
        return
    owner = getattr(subscribe, "username", None)
    if not owner or owner != principal.username:
        raise PermissionError("无权访问或修改其他用户的订阅")


async def _tool_subscribe_list(
    arguments: Dict[str, Any],
    principal: Optional[McpPrincipal] = None,
) -> str:
    """
    查询订阅列表

    默认保持向后兼容返回字典数组；传入 compact=True / keyword / type / limit 时可做过滤与精简投影。
    非管理员个人 MCP 密钥仅返回归属本人的订阅。
    """
    actor = principal or _default_admin_principal()
    state = arguments.get("state")
    if state is not None and state not in ("R", "P", "S", "N"):
        raise ValueError("state 仅支持 R/P/S/N")
    keyword = arguments.get("keyword")
    if keyword is not None and not isinstance(keyword, str):
        raise ValueError("keyword 必须为字符串")
    mtype = _parse_media_type(arguments.get("type"))
    compact = arguments.get("compact", False)
    if not isinstance(compact, bool):
        raise ValueError("compact 必须为布尔值")
    limit = arguments.get("limit")
    if limit is not None:
        limit = _clamp_int(limit, name="limit", default=50, minimum=1, maximum=200)

    subscribes = await run_in_threadpool(SubscribeOper().list, state)
    results = []
    kw_low = keyword.strip().casefold() if keyword else ""
    for subscribe in subscribes:
        if not actor.is_admin and getattr(subscribe, "username", None) != actor.username:
            continue
        if mtype and getattr(subscribe, "type", None) != mtype.value:
            continue
        if kw_low and kw_low not in str(getattr(subscribe, "name", "") or "").casefold():
            continue
        results.append(
            _serialize_subscribe_compact(subscribe) if compact else _model_to_dict(subscribe)
        )
        if limit is not None and len(results) >= limit:
            break
    return _dumps(results)


async def _tool_subscribe_add(
    arguments: Dict[str, Any],
    principal: Optional[McpPrincipal] = None,
) -> str:
    """
    识别媒体信息并添加订阅（完整支持内容变体开关、衍生类型白名单、洗版与过滤规则）
    """
    actor = principal or _default_admin_principal()
    title = arguments.get("title")
    if not title or not isinstance(title, str):
        raise ValueError("缺少必填参数 title")
    mtype = _parse_media_type(arguments.get("type"))
    season = arguments.get("season")
    if season is not None and (not _is_strict_int(season) or season < 0):
        raise ValueError("season 必须为非负整数")
    tmdbid = arguments.get("tmdbid")
    if tmdbid is not None and (not _is_strict_int(tmdbid) or tmdbid <= 0):
        raise ValueError("tmdbid 必须为正整数")

    extra_kwargs: Dict[str, Any] = {}
    if "include_variants" in arguments and arguments["include_variants"] is not None:
        val = arguments["include_variants"]
        if isinstance(val, bool):
            extra_kwargs["include_variants"] = 1 if val else 0
        elif _is_strict_int(val) and val in (0, 1):
            extra_kwargs["include_variants"] = val
        else:
            raise ValueError("include_variants 必须为布尔值或 0/1")
    if "include_variant_types" in arguments and arguments["include_variant_types"] is not None:
        raw_types = arguments["include_variant_types"]
        if not isinstance(raw_types, list) or not all(isinstance(v, str) for v in raw_types):
            raise ValueError("include_variant_types 必须为字符串数组")
        extra_kwargs["include_variant_types"] = _subscribe_state.normalize_include_variant_types(raw_types)
    if "best_version" in arguments and arguments["best_version"] is not None:
        bv = arguments["best_version"]
        if isinstance(bv, bool):
            extra_kwargs["best_version"] = 1 if bv else 0
        elif _is_strict_int(bv) and bv in (0, 1):
            extra_kwargs["best_version"] = bv
        else:
            raise ValueError("best_version 必须为布尔值或 0/1")
    for int_key in ("start_episode", "total_episode"):
        if arguments.get(int_key) is not None:
            if not _is_strict_int(arguments[int_key]) or arguments[int_key] < 0:
                raise ValueError(f"{int_key} 必须为非负整数")
            extra_kwargs[int_key] = arguments[int_key]
    for str_key in (
        "quality",
        "resolution",
        "effect",
        "include",
        "exclude",
        "save_path",
        "downloader",
        "episode_group",
        "custom_words",
        "keyword",
    ):
        if arguments.get(str_key) is not None:
            if not isinstance(arguments[str_key], str):
                raise ValueError(f"{str_key} 必须为字符串")
            extra_kwargs[str_key] = arguments[str_key]
    if arguments.get("filter_groups") is not None:
        fg = arguments["filter_groups"]
        if not isinstance(fg, list) or not all(isinstance(g, str) for g in fg):
            raise ValueError("filter_groups 必须为字符串数组")
        extra_kwargs["filter_groups"] = fg
    if arguments.get("sites") is not None:
        st = arguments["sites"]
        if not isinstance(st, list) or not all(_is_strict_int(s) and s > 0 for s in st):
            raise ValueError("sites 必须为正整数数组")
        extra_kwargs["sites"] = st

    sid, message = await SubscribeChain().async_add(
        title=title,
        year=str(arguments.get("year") or ""),
        mtype=mtype,
        season=season,
        tmdbid=tmdbid,
        media_source=arguments.get("media_source"),
        media_id=str(arguments["media_id"]) if arguments.get("media_id") else None,
        username=actor.username,
        exist_ok=True,
        **extra_kwargs,
    )
    return _dumps({"success": bool(sid), "id": sid, "message": message})


async def _tool_subscribe_update(
    arguments: Dict[str, Any],
    principal: Optional[McpPrincipal] = None,
) -> str:
    """
    按订阅 ID 更新订阅参数（支持暂停/恢复、内容变体开关与白名单、洗版、过滤词与规则组）
    """
    actor = principal or _default_admin_principal()
    sid = arguments.get("id")
    if not _is_strict_int(sid) or sid <= 0:
        raise ValueError("缺少必填参数 id（正整数）")

    subscribe_oper = SubscribeOper()
    existing = await run_in_threadpool(subscribe_oper.get, sid)
    if not existing:
        raise ValueError(f"订阅不存在：{sid}")
    _assert_subscribe_ownership(existing, actor)

    patch: Dict[str, Any] = {}
    for key, value in arguments.items():
        if key == "id":
            continue
        if key not in _SUBSCRIBE_UPDATABLE_FIELDS:
            raise ValueError(f"不支持通过 subscribe.update 修改字段：{key}")
        if key == "state" and value not in ("R", "P", "S", "N"):
            raise ValueError("state 仅支持 R/P/S/N")
        if key in ("include_variants", "best_version", "best_version_full") and isinstance(value, bool):
            value = 1 if value else 0
        patch[key] = value

    if not patch:
        raise ValueError("未提供任何需要更新的字段")

    # 合并并走 Subscribe Schema 校验（含正则 ReDoS 守卫与 include_variant_types 归一化）
    merged = _model_to_dict(existing)
    merged.update(patch)
    validated = SubscribeSchema.model_validate(merged)
    validated_dict = validated.model_dump()
    safe_patch = {k: validated_dict[k] for k in patch if k in validated_dict}

    await run_in_threadpool(subscribe_oper.update, sid, safe_patch)
    updated = await run_in_threadpool(subscribe_oper.get, sid)
    await eventmanager.async_send_event(
        EventType.SubscribeModified,
        {"subscribe_id": sid, "subscribe_info": _model_to_dict(updated) if updated else merged},
    )
    return _dumps({
        "success": True,
        "id": sid,
        "updated_fields": sorted(safe_patch.keys()),
        "subscribe": _serialize_subscribe_compact(updated) if updated else None,
    })


async def _tool_subscribe_search(
    arguments: Dict[str, Any],
    principal: Optional[McpPrincipal] = None,
) -> str:
    """
    触发单条订阅或全部运行中订阅立即执行资源搜索（后台异步执行，避免 HTTP 超时）
    """
    actor = principal or _default_admin_principal()
    sid = arguments.get("id")
    if sid is not None and (not _is_strict_int(sid) or sid <= 0):
        raise ValueError("id 必须为正整数")
    force_search = arguments.get("force_search", False)
    if not isinstance(force_search, bool):
        raise ValueError("force_search 必须为布尔值")

    if sid is not None:
        subscribe = await run_in_threadpool(SubscribeOper().get, sid)
        if not subscribe:
            raise ValueError(f"订阅不存在：{sid}")
        _assert_subscribe_ownership(subscribe, actor)
        _spawn_background_task(
            run_in_threadpool(
                SubscribeChain().search,
                sid=sid,
                state="R",
                manual=True,
                force_search=force_search,
            ),
            label=f"subscribe.search#{sid}",
        )
        return _dumps({
            "success": True,
            "triggered": True,
            "id": sid,
            "name": getattr(subscribe, "name", None),
            "force_search": force_search,
            "message": f"已在后台触发订阅「{getattr(subscribe, 'name', sid)}」搜索",
        })

    if not actor.is_admin:
        raise PermissionError("仅管理员可触发全量订阅搜索，请指定本人订阅 id")

    _spawn_background_task(
        run_in_threadpool(
            SubscribeChain().search,
            sid=None,
            state="R",
            manual=True,
            force_search=force_search,
        ),
        label="subscribe.search#all",
    )
    return _dumps({
        "success": True,
        "triggered": True,
        "scope": "all",
        "force_search": force_search,
        "message": "已在后台触发全部运行中订阅搜索",
    })


async def _tool_subscribe_delete(
    arguments: Dict[str, Any],
    principal: Optional[McpPrincipal] = None,
) -> str:
    """
    删除订阅并广播删除事件

    :param arguments: 工具参数，id 必填
    :return: 删除结果的 JSON 文本
    """
    actor = principal or _default_admin_principal()
    sid = arguments.get("id")
    if not _is_strict_int(sid) or sid <= 0:
        raise ValueError("缺少必填参数 id（正整数）")
    subscribe_oper = SubscribeOper()
    subscribe = await run_in_threadpool(subscribe_oper.get, sid)
    if not subscribe:
        raise ValueError(f"订阅不存在：{sid}")
    _assert_subscribe_ownership(subscribe, actor)
    subscribe_info = _model_to_dict(subscribe)
    await run_in_threadpool(subscribe_oper.delete, sid)
    await eventmanager.async_send_event(
        EventType.SubscribeDeleted,
        {"subscribe_id": sid, "subscribe_info": subscribe_info},
    )
    return _dumps({"success": True, "id": sid})


async def _tool_download_list(arguments: Dict[str, Any]) -> str:
    """
    查询正在下载的任务列表

    :param arguments: 工具参数，name 可选（指定下载器）
    :return: 下载任务列表的 JSON 文本
    """
    torrents = await run_in_threadpool(DownloadChain().downloading, arguments.get("name"))
    return _dumps([torrent.model_dump(mode="json") for torrent in torrents])


async def _tool_download_control(arguments: Dict[str, Any]) -> str:
    """
    控制下载任务

    :param arguments: 工具参数，hash 与 action 必填，name 可选
    :return: 操作结果的 JSON 文本
    """
    hash_str = arguments.get("hash")
    if not hash_str or not isinstance(hash_str, str):
        raise ValueError("缺少必填参数 hash")
    normalized_hash = hash_str.strip()
    if not normalized_hash or normalized_hash.lower() == "all" or "|" in normalized_hash:
        raise ValueError("非法的下载任务 hash")
    hash_str = normalized_hash
    action = arguments.get("action")
    if action not in ("start", "stop", "delete"):
        raise ValueError("action 仅支持 start/stop/delete")
    name = arguments.get("name")
    download_chain = DownloadChain()
    if action == "delete":
        ret = await run_in_threadpool(download_chain.remove_downloading, hash_str, name)
    else:
        ret = await run_in_threadpool(download_chain.set_downloading, hash_str, action, name)
    return _dumps({"success": bool(ret), "hash": hash_str, "action": action})


async def _tool_download_add(
    arguments: Dict[str, Any],
    principal: Optional[McpPrincipal] = None,
) -> str:
    """
    手动添加种子或磁力链接下载并自动识别媒体。

    :param arguments: 种子链接或 Base64 内容，以及可选的识别和下载参数
    :return: 下载任务 ID 与结果消息的 JSON 文本
    """
    actor = principal or _default_admin_principal()
    enclosure = arguments.get("enclosure")
    torrent_content = arguments.get("torrent_content")
    has_enclosure = isinstance(enclosure, str) and bool(enclosure.strip())
    has_torrent_content = isinstance(torrent_content, str) and bool(torrent_content.strip())
    if not has_enclosure and not has_torrent_content:
        raise ValueError("enclosure 与 torrent_content 至少提供一个")

    tmdbid = arguments.get("tmdbid")
    if tmdbid is not None and (not _is_strict_int(tmdbid) or tmdbid <= 0):
        raise ValueError("tmdbid 必须为正整数")
    site = arguments.get("site")
    if site is not None and (not _is_strict_int(site) or site <= 0):
        raise ValueError("site 必须为正整数")
    site_name = arguments.get("site_name")
    if site_name is not None and not isinstance(site_name, str):
        raise ValueError("site_name 必须为字符串")
    page_url = arguments.get("page_url")
    if page_url is not None and not isinstance(page_url, str):
        raise ValueError("page_url 必须为字符串")
    allow_unrecognized = arguments.get("allow_unrecognized", False)
    if not isinstance(allow_unrecognized, bool):
        raise ValueError("allow_unrecognized 必须为布尔值")

    torrent_in = schemas.TorrentInfo(
        site=site,
        site_name=site_name.strip() if isinstance(site_name, str) and site_name.strip() else None,
        page_url=page_url.strip() if isinstance(page_url, str) and page_url.strip() else None,
        title=arguments.get("title"),
        description=arguments.get("description"),
        enclosure=enclosure,
        torrent_content=torrent_content,
    )
    response = await run_in_threadpool(
        download_endpoint.add,
        torrent_in=torrent_in,
        tmdbid=tmdbid,
        media_source=arguments.get("media_source"),
        media_id=arguments.get("media_id"),
        downloader=arguments.get("downloader"),
        save_path=arguments.get("save_path"),
        allow_unrecognized=allow_unrecognized,
        current_user=SimpleNamespace(name=actor.username),
    )
    return _dumps({
        "success": response.success,
        "message": response.message,
        "data": response.data,
    })


async def _tool_download_history(arguments: Dict[str, Any]) -> str:
    """
    分页查询历史下载记录
    """
    page = _clamp_int(arguments.get("page"), name="page", default=1, minimum=1, maximum=1000)
    count = _clamp_int(arguments.get("count"), name="count", default=20, minimum=1, maximum=100)
    rows = await run_in_threadpool(DownloadHistoryOper().list_by_page, page, count)
    items = []
    for row in rows or []:
        raw = _model_to_dict(row) if hasattr(row, "__table__") else dict(row)
        items.append({
            "id": raw.get("id"),
            "title": raw.get("title"),
            "year": raw.get("year"),
            "type": raw.get("type"),
            "seasons": raw.get("seasons"),
            "episodes": raw.get("episodes"),
            "torrent_name": raw.get("torrent_name"),
            "torrent_site": raw.get("torrent_site"),
            "downloader": raw.get("downloader"),
            "download_hash": raw.get("download_hash"),
            "date": raw.get("date"),
        })
    return _dumps({"page": page, "count": len(items), "items": items})


async def _tool_transfer_preview(arguments: Dict[str, Any]) -> str:
    """
    预览标题或文件路径按当前重命名格式整理后的目标目录、文件名与内容变体
    """
    title = arguments.get("title")
    if not title or not isinstance(title, str) or not title.strip():
        raise ValueError("缺少必填参数 title")
    subtitle = arguments.get("subtitle")
    if subtitle is not None and not isinstance(subtitle, str):
        raise ValueError("subtitle 必须为字符串")
    custom_words = arguments.get("custom_words")
    if custom_words is not None and not isinstance(custom_words, str):
        raise ValueError("custom_words 必须为字符串")
    mtype = _parse_media_type(arguments.get("type"))
    response = await run_in_threadpool(
        transfer_endpoint.preview_name,
        title=title.strip(),
        subtitle=subtitle or None,
        custom_words=custom_words or None,
        media_source=arguments.get("media_source"),
        media_id=str(arguments["media_id"]) if arguments.get("media_id") is not None else None,
        mtype=mtype,
    )
    data = response.data.model_dump(mode="json") if hasattr(response.data, "model_dump") else response.data
    return _dumps({
        "success": response.success,
        "message": response.message,
        "data": data,
    })


async def _tool_transfer_history(arguments: Dict[str, Any]) -> str:
    """
    查询文件整理历史记录（支持按关键词和成功/失败状态过滤）
    """
    page = _clamp_int(arguments.get("page"), name="page", default=1, minimum=1, maximum=1000)
    count = _clamp_int(arguments.get("count"), name="count", default=20, minimum=1, maximum=100)
    title = arguments.get("title")
    if title is not None and not isinstance(title, str):
        raise ValueError("title 必须为字符串")
    status = arguments.get("status")
    if status is not None and not isinstance(status, bool):
        raise ValueError("status 必须为布尔值（true 成功 / false 失败）")

    oper = TransferHistoryOper()
    if title and title.strip():
        rows = await oper.async_list_by_title(title=title.strip(), page=page, count=count, status=status)
    else:
        rows = await oper.async_list_by_page(page=page, count=count, status=status)

    items = []
    for row in rows or []:
        raw = _model_to_dict(row) if hasattr(row, "__table__") else dict(row)
        items.append({
            "id": raw.get("id"),
            "title": raw.get("title"),
            "year": raw.get("year"),
            "type": raw.get("type"),
            "seasons": raw.get("seasons"),
            "episodes": raw.get("episodes"),
            "mode": raw.get("mode"),
            "status": raw.get("status"),
            "errmsg": raw.get("errmsg"),
            "src": raw.get("src"),
            "dest": raw.get("dest"),
            "date": raw.get("date"),
        })
    return _dumps({"page": page, "count": len(items), "items": items})


async def _tool_transfer_queue(arguments: Dict[str, Any]) -> str:
    """
    查询当前整理队列任务列表
    """
    _ = arguments
    jobs = TransferChain().get_queue_tasks()
    items = []
    for job in jobs or []:
        tasks_data = []
        for task in getattr(job, "tasks", None) or []:
            fileitem = getattr(task, "fileitem", None)
            meta = getattr(task, "meta", None)
            tasks_data.append({
                "name": getattr(fileitem, "name", None),
                "path": getattr(fileitem, "path", None),
                "size": getattr(fileitem, "size", None),
                "state": getattr(task, "state", None),
                "content_variant": getattr(meta, "content_variant", None) if meta else None,
            })
        media = getattr(job, "media", None)
        items.append({
            "title": getattr(media, "title", None) if media else None,
            "season": getattr(job, "season", None),
            "task_count": len(tasks_data),
            "tasks": tasks_data[:20],
        })
    return _dumps({"job_count": len(items), "jobs": items})


async def _tool_transfer_run(arguments: Dict[str, Any]) -> str:
    """
    立即触发一次下载器已完成任务的扫描与整理（后台异步执行）
    """
    _ = arguments
    _spawn_background_task(
        run_in_threadpool(TransferChain().process),
        label="transfer.run",
    )
    return _dumps({
        "success": True,
        "triggered": True,
        "message": "已在后台触发下载器已完成文件扫描与整理",
    })


async def _tool_site_list(arguments: Dict[str, Any]) -> str:
    """
    列出站点配置摘要（严格脱敏，绝不返回 Cookie/UA/APIKey/Token 等凭据）
    """
    active_only = arguments.get("active_only", False)
    if not isinstance(active_only, bool):
        raise ValueError("active_only 必须为布尔值")
    sites = await run_in_threadpool(SiteOper().list_active if active_only else SiteOper().list)
    items = []
    for site in sites or []:
        raw = _model_to_dict(site) if hasattr(site, "__table__") else dict(site)
        items.append({
            "id": raw.get("id"),
            "name": raw.get("name"),
            "domain": raw.get("domain"),
            "is_active": bool(raw.get("is_active")),
            "pri": raw.get("pri"),
            "public": bool(raw.get("public")),
            "rss_configured": bool(raw.get("rss")),
            "cookie_configured": bool(raw.get("cookie") or raw.get("apikey") or raw.get("token")),
            "limit_interval": raw.get("limit_interval"),
            "limit_count": raw.get("limit_count"),
            "limit_seconds": raw.get("limit_seconds"),
        })
    return _dumps({"total": len(items), "sites": items})


async def _tool_workflow_list(arguments: Dict[str, Any]) -> str:
    """
    查询工作流列表及运行状态摘要
    """
    _ = arguments
    workflows = await run_in_threadpool(WorkflowOper().list)
    items = []
    for wf in workflows or []:
        raw = _model_to_dict(wf) if hasattr(wf, "__table__") else dict(wf)
        items.append({
            "id": raw.get("id"),
            "name": raw.get("name"),
            "description": raw.get("description"),
            "state": raw.get("state"),
            "trigger_type": raw.get("trigger_type"),
            "timer": raw.get("timer"),
            "event_type": raw.get("event_type"),
            "run_count": raw.get("run_count"),
            "result": raw.get("result"),
            "current_action": raw.get("current_action"),
        })
    return _dumps({"total": len(items), "workflows": items})


async def _tool_workflow_run(arguments: Dict[str, Any]) -> str:
    """
    按工作流 ID 立即执行工作流
    """
    wid = arguments.get("id")
    if not _is_strict_int(wid) or wid <= 0:
        raise ValueError("缺少必填参数 id（正整数）")
    from_begin = arguments.get("from_begin", True)
    if not isinstance(from_begin, bool):
        raise ValueError("from_begin 必须为布尔值")
    wf = await run_in_threadpool(WorkflowOper().get, wid)
    if not wf:
        raise ValueError(f"工作流不存在：{wid}")
    success, message = await run_in_threadpool(WorkflowChain.process, wid, from_begin)
    return _dumps({
        "success": bool(success),
        "id": wid,
        "name": getattr(wf, "name", None),
        "message": message,
    })


async def _tool_system_status(arguments: Dict[str, Any]) -> str:
    """
    查询系统运行状态摘要

    保留既有 version / subscribe_count / downloading_count 三个顶层字段向后兼容，
    同时补充站点、整理队列、重命名变体支持与 Rust 加速状态。
    """
    _ = arguments
    subscribes = await run_in_threadpool(SubscribeOper().list)
    torrents = await run_in_threadpool(DownloadChain().downloading)
    try:
        active_sites = await run_in_threadpool(SiteOper().list_active)
        active_site_count = len(active_sites or [])
    except Exception:
        active_site_count = 0
    try:
        queue_jobs = TransferChain().get_queue_tasks()
        transfer_queue_count = sum(len(getattr(j, "tasks", None) or []) for j in (queue_jobs or []))
    except Exception:
        transfer_queue_count = 0

    return _dumps({
        "version": APP_VERSION,
        "subscribe_count": len(subscribes),
        "downloading_count": len(torrents),
        "active_site_count": active_site_count,
        "transfer_queue_count": transfer_queue_count,
        "tv_rename_format_has_variant": _tv_rename_format_has_variant(),
        "rust_accel_enabled": bool(rust_accel.is_enabled()),
    })


async def _tool_system_logs(arguments: Dict[str, Any]) -> str:
    """
    按板块、日志级别、关键词、订阅 ID 或工作流 ID 查询结构化系统日志
    """
    scope = arguments.get("scope") or "all"
    if not isinstance(scope, str):
        raise ValueError("scope 必须为字符串")
    level = arguments.get("level")
    if level is not None and not isinstance(level, str):
        raise ValueError("level 必须为字符串，如 INFO/WARNING/ERROR")
    q = arguments.get("q")
    if q is not None and not isinstance(q, str):
        raise ValueError("q 必须为字符串")
    subscribe_id = arguments.get("subscribe_id")
    if subscribe_id is not None and (not _is_strict_int(subscribe_id) or subscribe_id <= 0):
        raise ValueError("subscribe_id 必须为正整数")
    workflow_id = arguments.get("workflow_id")
    if workflow_id is not None and (not _is_strict_int(workflow_id) or workflow_id <= 0):
        raise ValueError("workflow_id 必须为正整数")
    limit = _clamp_int(arguments.get("limit"), name="limit", default=50, minimum=1, maximum=200)

    resp = await LogHelper().async_query(
        scope=scope,
        level=level.upper() if level else None,
        q=q,
        subscribe_id=subscribe_id,
        workflow_id=workflow_id,
        limit=limit,
    )
    items = [
        {
            "seq": item.seq,
            "timestamp": item.timestamp,
            "level": item.level,
            "scope": item.scope,
            "source": item.source,
            "message": item.message,
            "trace_id": item.trace_id,
            "subscribe_id": item.subscribe_id,
            "workflow_id": item.workflow_id,
        }
        for item in (resp.items or [])
    ]
    return _dumps({
        "scope": scope,
        "returned": len(items),
        "has_more": bool(getattr(resp, "has_more", False)),
        "items": items,
    })


# ==================== 只读 Resources ====================


async def _resource_system_status(principal: Optional[McpPrincipal] = None) -> str:
    _ = principal
    return await _tool_system_status({})


async def _resource_active_subscribes(principal: Optional[McpPrincipal] = None) -> str:
    return await _tool_subscribe_list({"state": "R", "compact": True, "limit": 100}, principal=principal)


async def _resource_sites_status(principal: Optional[McpPrincipal] = None) -> str:
    _ = principal
    return await _tool_site_list({"active_only": False})


async def _resource_recent_error_logs(principal: Optional[McpPrincipal] = None) -> str:
    _ = principal
    return await _tool_system_logs({"scope": "all", "level": "WARNING", "limit": 30})


MCP_RESOURCES: List[McpResource] = [
    McpResource(
        uri="moviepilot://system/status",
        name="系统运行状态摘要",
        description="MoviePilot Neo 版本、订阅数、下载中任务数、启用站点数、整理队列与 Rust 加速状态",
        handler=_resource_system_status,
        admin_only=True,
    ),
    McpResource(
        uri="moviepilot://subscribes/active",
        name="运行中订阅摘要",
        description="全部处于订阅中（R）状态的影视/综艺订阅精简列表，含进度与内容变体策略",
        handler=_resource_active_subscribes,
        admin_only=False,
    ),
    McpResource(
        uri="moviepilot://sites/status",
        name="站点配置与限流概览",
        description="全部站点启用状态、优先级与流控参数（已脱敏，不含 Cookie/Token）",
        handler=_resource_sites_status,
        admin_only=True,
    ),
    McpResource(
        uri="moviepilot://logs/errors",
        name="近期告警与错误日志",
        description="最近 30 条 WARNING 及以上级别的结构化系统日志，用于快速排错",
        handler=_resource_recent_error_logs,
        admin_only=True,
    ),
]
MCP_RESOURCE_MAP: Dict[str, McpResource] = {res.uri: res for res in MCP_RESOURCES}


# ==================== Prompts 提示词模板 ====================


def _prompt_diagnose_subscribe(arguments: Dict[str, Any]) -> Dict[str, Any]:
    target = str(arguments.get("title") or "").strip() or "目标剧集/综艺"
    return {
        "description": "系统排查订阅未下载、漏集或误下衍生资源的根因",
        "messages": [
            {
                "role": "user",
                "content": {
                    "type": "text",
                    "text": (
                        f"请帮我排查 MoviePilot 订阅「{target}」的运行状态与异常原因：\n"
                        "1. 先调用 subscribe.list(compact=true, keyword=...) 确认订阅 ID、状态、start_episode/lack_episode、"
                        "include_variants 与 include_variant_types 配置；\n"
                        "2. 调用 media.exists 检查媒体库实际入库集数；\n"
                        "3. 调用 torrent.search 对比当前站点可搜到的正片与衍生资源（注意 content_variant 字段）；\n"
                        "4. 调用 system.logs(scope='subscribe', subscribe_id=...) 查看最近订阅日志，汇总根因与修复建议。"
                    ),
                },
            }
        ],
    }


def _prompt_search_and_subscribe(arguments: Dict[str, Any]) -> Dict[str, Any]:
    title = str(arguments.get("title") or "").strip() or "目标影视作品"
    variants = str(arguments.get("variants") or "").strip()
    variant_hint = (
        f"，并开启衍生内容（白名单：{variants}）"
        if variants
        else "（如为综艺请先向我确认是否需要开启 include_variants 及指定衍生类型白名单）"
    )
    return {
        "description": "先识别并检查媒体库库存，再创建规范的 MoviePilot 订阅",
        "messages": [
            {
                "role": "user",
                "content": {
                    "type": "text",
                    "text": (
                        f"我想在 MoviePilot 中订阅「{title}」{variant_hint}：\n"
                        "1. 先调用 media.search 精确获取 TMDB ID、年份、类型与季号；\n"
                        "2. 调用 media.exists 确认媒体库是否已有部分集数；\n"
                        "3. 确认无误后调用 subscribe.add 创建订阅并返回订阅 ID 与策略摘要。"
                    ),
                },
            }
        ],
    }


def _prompt_check_transfer_failures(arguments: Dict[str, Any]) -> Dict[str, Any]:
    keyword = str(arguments.get("title") or "").strip()
    scope_desc = f"关于「{keyword}」的" if keyword else "最近的"
    return {
        "description": "排查文件整理失败、重命名冲突或衍生覆写拦截原因",
        "messages": [
            {
                "role": "user",
                "content": {
                    "type": "text",
                    "text": (
                        f"请排查 MoviePilot {scope_desc}整理失败记录：\n"
                        "1. 调用 transfer.history(status=false) 获取失败记录与 errmsg；\n"
                        "2. 对失败源文件调用 transfer.preview 检查识别结果、content_variant 与目标路径；\n"
                        "3. 调用 system.logs(scope='transfer', level='WARNING') 核对详细上下文，给出具体处理方案。"
                    ),
                },
            }
        ],
    }


MCP_PROMPTS: List[McpPrompt] = [
    McpPrompt(
        name="diagnose_subscribe",
        description="排查指定影视/综艺订阅为何未下载、漏集或衍生筛选异常",
        arguments=[McpPromptArgument(name="title", description="订阅片名关键词", required=True)],
        builder=_prompt_diagnose_subscribe,
    ),
    McpPrompt(
        name="search_and_subscribe",
        description="按标准流程搜索 TMDB 身份、检查媒体库后创建订阅",
        arguments=[
            McpPromptArgument(name="title", description="作品名称（可带季号）", required=True),
            McpPromptArgument(name="variants", description="可选衍生白名单，如 Plus,Special", required=False),
        ],
        builder=_prompt_search_and_subscribe,
    ),
    McpPrompt(
        name="check_transfer_failures",
        description="排查近期文件整理失败或衍生重命名冲突原因",
        arguments=[McpPromptArgument(name="title", description="可选片名过滤关键词", required=False)],
        builder=_prompt_check_transfer_failures,
        admin_only=True,
    ),
]
MCP_PROMPT_MAP: Dict[str, McpPrompt] = {p.name: p for p in MCP_PROMPTS}


# ==================== MCP 工具注册表（22 个生产级工具） ====================


MCP_TOOLS: List[McpTool] = [
    McpTool(
        name="media.search",
        description="按标题搜索电影、电视剧等媒体信息，返回候选列表（含 TMDB/豆瓣/Bangumi ID 与初步解析的 content_variant）",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "搜索关键词，可含年份、季号，如「庆余年 第二季」"},
                "source": {"type": "string", "description": "请求级搜索数据源，如 themoviedb/douban/bangumi，省略时使用系统设置"},
            },
            "required": ["title"],
        },
        handler=_tool_media_search,
        annotations=McpToolAnnotations(title="搜索媒体", readOnlyHint=True, idempotentHint=True, openWorldHint=True),
    ),
    McpTool(
        name="media.recognize",
        description="识别种子名、副标题或文件路径，返回完整解析元数据（季集、分卷、content_variant、编码、制作组）与匹配媒体信息",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "种子标题、发布名或文件路径"},
                "subtitle": {"type": "string", "description": "可选副标题/描述"},
                "source": {"type": "string", "description": "可选识别数据源：themoviedb/douban/bangumi"},
            },
            "required": ["title"],
        },
        handler=_tool_media_recognize,
        annotations=McpToolAnnotations(title="识别媒体", readOnlyHint=True, idempotentHint=True, openWorldHint=True),
    ),
    McpTool(
        name="media.exists",
        description="检查指定电影或剧集（及特定季）是否已入库 Emby/Jellyfin/Plex 媒体服务器并返回已存在集数",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "媒体标题（title 与 tmdbid 至少提供一个）"},
                "tmdbid": {"type": "integer", "description": "TMDB ID"},
                "type": {"type": "string", "enum": ["电影", "电视剧"], "description": "媒体类型"},
                "season": {"type": "integer", "description": "季号（电视剧可选）"},
                "server": {"type": "string", "description": "指定媒体服务器名称，省略查询全部"},
            },
        },
        handler=_tool_media_exists,
        annotations=McpToolAnnotations(title="检查媒体库库存", readOnlyHint=True, idempotentHint=True),
    ),
    McpTool(
        name="torrent.search",
        description="在已配置的索引站点中搜索种子资源，返回体积、做种、促销、下载链接与 content_variant 变体标签",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "按关键词搜索（与 tmdbid/doubanid/bangumiid 至少提供一个）"},
                "tmdbid": {"type": "integer", "description": "按 TMDB ID 精准搜索"},
                "doubanid": {"type": "string", "description": "按豆瓣 ID 搜索"},
                "bangumiid": {"type": "integer", "description": "按 Bangumi ID 搜索"},
                "type": {"type": "string", "enum": ["电影", "电视剧"], "description": "媒体类型"},
                "season": {"type": "integer", "description": "指定季号（电视剧）"},
                "sites": {"type": "array", "items": {"type": "integer"}, "description": "限定站点 ID 列表"},
                "rule_groups": {"type": "array", "items": {"type": "string"}, "description": "应用优先级规则组名称列表"},
                "limit": {"type": "integer", "default": 20, "minimum": 1, "maximum": 50, "description": "返回最大条数（1-50）"},
            },
        },
        handler=_tool_torrent_search,
        annotations=McpToolAnnotations(title="搜索站点种子", readOnlyHint=True, idempotentHint=True, openWorldHint=True),
        admin_only=True,
    ),
    McpTool(
        name="subscribe.list",
        description="查询订阅列表，支持按状态/类型/关键词筛选与 compact 精简投影",
        input_schema={
            "type": "object",
            "properties": {
                "state": {"type": "string", "enum": ["R", "P", "S", "N"], "description": "状态过滤：R 订阅中 / P 暂停 / S 完成 / N 新建"},
                "type": {"type": "string", "enum": ["电影", "电视剧"], "description": "媒体类型过滤"},
                "keyword": {"type": "string", "description": "按片名关键词过滤"},
                "compact": {"type": "boolean", "default": False, "description": "为 true 时仅返回高信噪比摘要字段，节省上下文"},
                "limit": {"type": "integer", "minimum": 1, "maximum": 200, "description": "返回最大条数"},
            },
        },
        handler=_tool_subscribe_list,
        annotations=McpToolAnnotations(title="查询订阅列表", readOnlyHint=True, idempotentHint=True),
    ),
    McpTool(
        name="subscribe.add",
        description="添加订阅。可先用 media.search 获取 tmdbid 等身份信息；支持综艺衍生开关 include_variants 与白名单 include_variant_types",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "媒体标题"},
                "year": {"type": "string", "description": "年份"},
                "type": {"type": "string", "enum": ["电影", "电视剧"], "description": "媒体类型：电影/电视剧"},
                "season": {"type": "integer", "description": "季号（电视剧）"},
                "tmdbid": {"type": "integer", "description": "TMDB ID"},
                "media_source": {"type": "string", "description": "媒体来源，如 themoviedb/douban/bangumi/anilist"},
                "media_id": {"type": "string", "description": "来源对应的媒体 ID"},
                "include_variants": {"type": "boolean", "description": "剧集/综艺是否开启包含衍生内容（加更/纯享/特辑等，不扣正片进度）"},
                "include_variant_types": {
                    "type": "array",
                    "items": {"type": "string"},
                    "description": "衍生类型白名单（如 ['Plus','Special','Pilot']），留空表示开启后全收",
                },
                "best_version": {"type": "boolean", "description": "是否开启洗版"},
                "quality": {"type": "string", "description": "质量正则，如 WEB-?DL|WEB-?RIP"},
                "resolution": {"type": "string", "description": "分辨率正则，如 4K|2160p|x265"},
                "effect": {"type": "string", "description": "特效正则，如 HDR|DV"},
                "include": {"type": "string", "description": "包含关键词正则"},
                "exclude": {"type": "string", "description": "排除关键词正则"},
                "filter_groups": {"type": "array", "items": {"type": "string"}, "description": "优先级规则组名称列表"},
                "sites": {"type": "array", "items": {"type": "integer"}, "description": "限定站点 ID 列表"},
                "start_episode": {"type": "integer", "description": "起始集数"},
                "total_episode": {"type": "integer", "description": "总集数"},
                "episode_group": {"type": "string", "description": "TMDB 剧集组 ID"},
                "save_path": {"type": "string", "description": "自定义保存目录"},
                "downloader": {"type": "string", "description": "指定下载器名称"},
                "custom_words": {"type": "string", "description": "订阅专属自定义识别词"},
                "keyword": {"type": "string", "description": "自定义搜索关键词"},
            },
            "required": ["title"],
        },
        handler=_tool_subscribe_add,
        annotations=McpToolAnnotations(title="添加订阅", readOnlyHint=False, destructiveHint=False, idempotentHint=True),
    ),
    McpTool(
        name="subscribe.update",
        description="按订阅 ID 修改订阅配置（暂停/恢复、衍生开关与白名单、洗版、清晰度、包含/排除正则、规则组等）",
        input_schema={
            "type": "object",
            "properties": {
                "id": {"type": "integer", "description": "订阅 ID，可通过 subscribe.list 获取"},
                "state": {"type": "string", "enum": ["R", "P", "S", "N"], "description": "订阅状态：R 运行 / P 暂停 / S 完成"},
                "include_variants": {"type": "boolean", "description": "是否包含衍生内容"},
                "include_variant_types": {"type": "array", "items": {"type": "string"}, "description": "衍生类型白名单"},
                "best_version": {"type": "boolean", "description": "是否开启洗版"},
                "best_version_full": {"type": "boolean", "description": "是否开启全集洗版"},
                "quality": {"type": "string", "description": "质量过滤正则"},
                "resolution": {"type": "string", "description": "分辨率过滤正则"},
                "effect": {"type": "string", "description": "特效过滤正则"},
                "include": {"type": "string", "description": "包含正则"},
                "exclude": {"type": "string", "description": "排除正则"},
                "filter_groups": {"type": "array", "items": {"type": "string"}, "description": "优先级规则组名称列表"},
                "sites": {"type": "array", "items": {"type": "integer"}, "description": "限定站点 ID 列表"},
                "start_episode": {"type": "integer", "description": "起始集数"},
                "total_episode": {"type": "integer", "description": "总集数"},
                "save_path": {"type": "string", "description": "保存目录"},
                "downloader": {"type": "string", "description": "指定下载器"},
                "custom_words": {"type": "string", "description": "自定义识别词"},
                "keyword": {"type": "string", "description": "自定义搜索关键词"},
                "episode_group": {"type": "string", "description": "剧集组 ID"},
                "media_category": {"type": "string", "description": "指定二级分类"},
            },
            "required": ["id"],
        },
        handler=_tool_subscribe_update,
        annotations=McpToolAnnotations(title="更新订阅配置", readOnlyHint=False, destructiveHint=False, idempotentHint=True),
    ),
    McpTool(
        name="subscribe.search",
        description="立即在后台触发指定订阅或全部运行中订阅执行站点搜索补全",
        input_schema={
            "type": "object",
            "properties": {
                "id": {"type": "integer", "description": "指定订阅 ID，省略时搜索全部运行中订阅"},
                "force_search": {"type": "boolean", "default": False, "description": "是否忽略缓存强制重新搜索"},
            },
        },
        handler=_tool_subscribe_search,
        annotations=McpToolAnnotations(title="触发订阅搜索", readOnlyHint=False, destructiveHint=False, openWorldHint=True),
    ),
    McpTool(
        name="subscribe.delete",
        description="按订阅 ID 删除订阅（不可逆）",
        input_schema={
            "type": "object",
            "properties": {
                "id": {"type": "integer", "description": "订阅 ID，可通过 subscribe.list 获取"},
            },
            "required": ["id"],
        },
        handler=_tool_subscribe_delete,
        annotations=McpToolAnnotations(title="删除订阅", readOnlyHint=False, destructiveHint=True, idempotentHint=True),
    ),
    McpTool(
        name="download.list",
        description="查询正在下载的任务列表",
        input_schema={
            "type": "object",
            "properties": {
                "name": {"type": "string", "description": "指定下载器名称，省略时查询默认下载器"},
            },
        },
        handler=_tool_download_list,
        annotations=McpToolAnnotations(title="查询下载中任务", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="download.control",
        description="控制下载任务：开始（start）、停止（stop）或删除（delete）",
        input_schema={
            "type": "object",
            "properties": {
                "hash": {"type": "string", "description": "下载任务 hash，可通过 download.list 获取"},
                "action": {"type": "string", "enum": ["start", "stop", "delete"], "description": "操作类型"},
                "name": {"type": "string", "description": "指定下载器名称，省略时操作默认下载器"},
            },
            "required": ["hash", "action"],
        },
        handler=_tool_download_control,
        annotations=McpToolAnnotations(title="控制下载任务", readOnlyHint=False, destructiveHint=True),
        admin_only=True,
    ),
    McpTool(
        name="download.add",
        description="手动添加种子或磁力链接下载，自动识别媒体信息并分配下载目录",
        input_schema={
            "type": "object",
            "properties": {
                "enclosure": {"type": "string", "description": "磁力链接或 .torrent HTTP(S) URL（已配置站点自动携带后端站点认证）"},
                "torrent_content": {"type": "string", "description": "Base64 编码的 .torrent 文件内容"},
                "site": {"type": "integer", "description": "可选来源站点 ID（如 search.torrents 返回的 site）"},
                "site_name": {"type": "string", "description": "可选来源站点名称"},
                "page_url": {"type": "string", "description": "可选种子详情页 URL"},
                "title": {"type": "string", "description": "自定义识别标题，省略时自动提取"},
                "description": {"type": "string", "description": "种子副标题"},
                "downloader": {"type": "string", "description": "指定下载器名称，省略时使用默认下载器"},
                "save_path": {"type": "string", "description": "保存目录，省略时按识别结果自动分配"},
                "tmdbid": {"type": "integer", "description": "TMDB ID"},
                "media_source": {
                    "type": "string",
                    "enum": ["themoviedb", "douban", "bangumi", "anilist"],
                    "description": "媒体识别来源",
                },
                "media_id": {"type": "string", "description": "来源对应的媒体 ID"},
                "allow_unrecognized": {
                    "type": "boolean",
                    "default": False,
                    "description": "无法识别媒体时是否仍按种子标题下载",
                },
            },
        },
        handler=_tool_download_add,
        annotations=McpToolAnnotations(title="添加下载任务", readOnlyHint=False, destructiveHint=False, openWorldHint=True),
        admin_only=True,
    ),
    McpTool(
        name="download.history",
        description="分页查询近期下载历史记录",
        input_schema={
            "type": "object",
            "properties": {
                "page": {"type": "integer", "default": 1, "minimum": 1, "description": "页码（从 1 开始）"},
                "count": {"type": "integer", "default": 20, "minimum": 1, "maximum": 100, "description": "每页条数（1-100）"},
            },
        },
        handler=_tool_download_history,
        annotations=McpToolAnnotations(title="查询下载历史", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="transfer.preview",
        description="按当前重命名格式与分类配置预览整理后的目录、文件名、完整路径与 content_variant（不移动文件）",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "种子名、文件名或完整文件路径"},
                "subtitle": {"type": "string", "description": "可选副标题"},
                "custom_words": {"type": "string", "description": "可选临时识别词（多行）"},
                "media_source": {"type": "string", "description": "可选媒体数据源"},
                "media_id": {"type": "string", "description": "可选已识别的原生媒体 ID"},
                "type": {"type": "string", "enum": ["电影", "电视剧"], "description": "可选媒体类型"},
            },
            "required": ["title"],
        },
        handler=_tool_transfer_preview,
        annotations=McpToolAnnotations(title="预览重命名与整理路径", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="transfer.history",
        description="分页查询文件整理历史记录，支持按片名关键词与成功/失败状态（status=false 排查失败原因）过滤",
        input_schema={
            "type": "object",
            "properties": {
                "title": {"type": "string", "description": "可选片名/路径关键词"},
                "status": {"type": "boolean", "description": "可选状态过滤：true 成功 / false 失败"},
                "page": {"type": "integer", "default": 1, "minimum": 1, "description": "页码"},
                "count": {"type": "integer", "default": 20, "minimum": 1, "maximum": 100, "description": "每页条数（1-100）"},
            },
        },
        handler=_tool_transfer_history,
        annotations=McpToolAnnotations(title="查询整理历史", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="transfer.queue",
        description="查询当前正在等待或执行中的文件整理队列",
        input_schema={"type": "object", "properties": {}},
        handler=_tool_transfer_queue,
        annotations=McpToolAnnotations(title="查询整理队列", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="transfer.run",
        description="立即在后台触发一次下载器已完成任务的扫描与整理",
        input_schema={"type": "object", "properties": {}},
        handler=_tool_transfer_run,
        annotations=McpToolAnnotations(title="触发立即整理", readOnlyHint=False, destructiveHint=False),
        admin_only=True,
    ),
    McpTool(
        name="site.list",
        description="列出站点名称、域名、启用状态、优先级与流控配置（已脱敏，不含 Cookie/Token）",
        input_schema={
            "type": "object",
            "properties": {
                "active_only": {"type": "boolean", "default": False, "description": "为 true 时仅返回已启用站点"},
            },
        },
        handler=_tool_site_list,
        annotations=McpToolAnnotations(title="查询站点列表", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="workflow.list",
        description="查询全部工作流及其触发器、状态与最近执行结果",
        input_schema={"type": "object", "properties": {}},
        handler=_tool_workflow_list,
        annotations=McpToolAnnotations(title="查询工作流列表", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="workflow.run",
        description="按工作流 ID 执行指定工作流",
        input_schema={
            "type": "object",
            "properties": {
                "id": {"type": "integer", "description": "工作流 ID，可通过 workflow.list 获取"},
                "from_begin": {"type": "boolean", "default": True, "description": "是否从头开始执行"},
            },
            "required": ["id"],
        },
        handler=_tool_workflow_run,
        annotations=McpToolAnnotations(title="执行工作流", readOnlyHint=False, destructiveHint=False),
        admin_only=True,
    ),
    McpTool(
        name="system.status",
        description="查询系统运行状态摘要：版本、订阅数、下载中任务数、启用站点数、整理队列与重命名变体状态",
        input_schema={"type": "object", "properties": {}},
        handler=_tool_system_status,
        annotations=McpToolAnnotations(title="查询系统状态", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
    McpTool(
        name="system.logs",
        description="按板块（all/subscribe/transfer/download/site/search/mediaserver/workflow/plugin/system/auth）、级别与关键词查询结构化日志",
        input_schema={
            "type": "object",
            "properties": {
                "scope": {"type": "string", "default": "all", "description": "日志板块名称，默认 all"},
                "level": {"type": "string", "enum": ["DEBUG", "INFO", "WARNING", "ERROR"], "description": "最低日志级别"},
                "q": {"type": "string", "description": "关键词过滤"},
                "subscribe_id": {"type": "integer", "description": "按订阅 ID 过滤链路日志"},
                "workflow_id": {"type": "integer", "description": "按工作流 ID 过滤链路日志"},
                "limit": {"type": "integer", "default": 50, "minimum": 1, "maximum": 200, "description": "返回最大条数（1-200）"},
            },
        },
        handler=_tool_system_logs,
        annotations=McpToolAnnotations(title="查询系统日志", readOnlyHint=True, idempotentHint=True),
        admin_only=True,
    ),
]

MCP_TOOL_MAP: Dict[str, McpTool] = {tool.name: tool for tool in MCP_TOOLS}
# 兼容仅允许 [a-zA-Z0-9_-] 命名的客户端：支持 media_search -> media.search 下划线别名解析
MCP_TOOL_ALIAS_MAP: Dict[str, McpTool] = {
    tool.name.replace(".", "_"): tool for tool in MCP_TOOLS
}


def _resolve_tool(tool_name: str) -> Optional[McpTool]:
    """按精确名或下划线别名查找已注册的 MCP 工具。"""
    return MCP_TOOL_MAP.get(tool_name) or MCP_TOOL_ALIAS_MAP.get(tool_name)


# ==================== JSON-RPC 2.0 协议分发 ====================


def create_jsonrpc_response(request_id: Union[str, int, None], result: Any) -> Dict[str, Any]:
    """
    创建 JSON-RPC 成功响应
    """
    return {"jsonrpc": "2.0", "id": request_id, "result": result}


def create_jsonrpc_error(
    request_id: Union[str, int, None], code: int, message: str, data: Any = None
) -> Dict[str, Any]:
    """
    创建 JSON-RPC 错误响应
    """
    error_detail: Dict[str, Any] = {"code": code, "message": message}
    error = {
        "jsonrpc": "2.0",
        "id": request_id,
        "error": error_detail,
    }
    if data is not None:
        error_detail["data"] = data
    return error


async def handle_initialize(params: Dict[str, Any]) -> Dict[str, Any]:
    """
    处理初始化请求，协商协议版本并声明 tools / resources / prompts 能力
    """
    protocol_version = params.get("protocolVersion")
    raw_client_info = params.get("clientInfo")
    if raw_client_info is None:
        client_info: Dict[str, Any] = {}
    elif isinstance(raw_client_info, dict):
        client_info = raw_client_info
    else:
        raise ValueError("clientInfo 必须为对象")

    logger.info(f"MCP 初始化请求: 客户端={client_info.get('name')}, 协议版本={protocol_version}")

    negotiated_version = MCP_PROTOCOL_VERSION
    if protocol_version in MCP_PROTOCOL_VERSIONS:
        negotiated_version = protocol_version
    else:
        logger.warning(f"协议版本不匹配: 客户端={protocol_version}, 使用服务器版本={negotiated_version}")

    return {
        "protocolVersion": negotiated_version,
        "capabilities": {
            "tools": {"listChanged": False},
            "resources": {"subscribe": False, "listChanged": False},
            "prompts": {"listChanged": False},
        },
        "serverInfo": {
            "name": "MoviePilot",
            "version": APP_VERSION,
            "description": "MoviePilot Neo MCP Server - 影视识别、搜索、订阅、下载、整理与诊断工具",
        },
        "instructions": (
            "MoviePilot Neo MCP 服务器，提供媒体搜索/识别/入库检查、站源检索、订阅全生命周期（含综艺衍生内容）、"
            "下载管理、重命名预览与整理历史、站点/工作流及结构化日志排查能力。"
        ),
    }


def _visible_tools(principal: McpPrincipal) -> List[McpTool]:
    """按当前请求主体实时权限筛选可见工具列表。"""
    if principal.is_admin:
        return MCP_TOOLS
    return [tool for tool in MCP_TOOLS if not tool.admin_only]


def _visible_resources(principal: McpPrincipal) -> List[McpResource]:
    """按当前请求主体实时权限筛选可见只读资源列表。"""
    if principal.is_admin:
        return MCP_RESOURCES
    return [res for res in MCP_RESOURCES if not res.admin_only]


def _visible_prompts(principal: McpPrincipal) -> List[McpPrompt]:
    """按当前请求主体实时权限筛选可见提示词模板列表。"""
    if principal.is_admin:
        return MCP_PROMPTS
    return [prompt for prompt in MCP_PROMPTS if not prompt.admin_only]


async def _invoke_tool_handler(
    tool: McpTool, arguments: Dict[str, Any], principal: McpPrincipal
) -> str:
    """调用工具处理器；若处理器声明了 principal 参数则透传实时主体。"""
    sig = inspect.signature(tool.handler)
    if "principal" in sig.parameters:
        return await tool.handler(arguments, principal=principal)
    return await tool.handler(arguments)


async def handle_tools_list(principal: Optional[McpPrincipal] = None) -> Dict[str, Any]:
    """
    处理工具列表请求（含 MCP annotations 读写/高危分级提示与按用户实时权限裁剪）
    """
    actor = principal or _default_admin_principal()
    return {
        "tools": [
            {
                "name": tool.name,
                "description": tool.description,
                "inputSchema": tool.input_schema,
                "annotations": tool.annotations.model_dump(exclude_none=True),
            }
            for tool in _visible_tools(actor)
        ]
    }


async def handle_tools_call(
    params: Dict[str, Any], principal: Optional[McpPrincipal] = None
) -> Dict[str, Any]:
    """
    处理工具调用请求，先做实时权限校验，业务异常以 isError 结果返回；字典结果同步附带 structuredContent
    """
    actor = principal or _default_admin_principal()
    tool_name = params.get("name")
    arguments = params.get("arguments", {})

    if not tool_name or not isinstance(tool_name, str):
        raise ValueError("缺少工具名称")
    if not isinstance(arguments, dict):
        raise ValueError("arguments 必须为对象")

    tool = _resolve_tool(tool_name)
    if not tool:
        raise ValueError(f"工具 '{tool_name}' 未找到")
    if tool.admin_only and not actor.is_admin:
        raise PermissionError(f"当前账号无权调用管理员级工具：{tool.name}")

    try:
        result_text = await _invoke_tool_handler(tool, arguments, actor)
        response_payload: Dict[str, Any] = {"content": [{"type": "text", "text": result_text}]}
        try:
            parsed = json.loads(result_text)
            if isinstance(parsed, dict):
                response_payload["structuredContent"] = parsed
        except Exception:
            pass
        return response_payload
    except (ValueError, PermissionError):
        raise
    except Exception as e:
        logger.error(f"工具调用失败: {tool_name}, 错误: {e}", exc_info=True)
        return {
            "content": [{"type": "text", "text": f"错误: {str(e)}"}],
            "isError": True,
        }


async def handle_resources_list(principal: Optional[McpPrincipal] = None) -> Dict[str, Any]:
    """处理只读资源清单请求（按实时权限裁剪）"""
    actor = principal or _default_admin_principal()
    return {
        "resources": [
            {
                "uri": res.uri,
                "name": res.name,
                "description": res.description,
                "mimeType": res.mime_type,
            }
            for res in _visible_resources(actor)
        ]
    }


async def handle_resources_read(
    params: Dict[str, Any], principal: Optional[McpPrincipal] = None
) -> Dict[str, Any]:
    """处理只读资源读取请求（按实时权限校验并隔离个人订阅范围）"""
    actor = principal or _default_admin_principal()
    uri = params.get("uri")
    if not uri or not isinstance(uri, str):
        raise ValueError("缺少必填参数 uri")
    resource = MCP_RESOURCE_MAP.get(uri)
    if not resource:
        raise ValueError(f"资源 '{uri}' 未找到")
    if resource.admin_only and not actor.is_admin:
        raise PermissionError(f"当前账号无权读取管理员级资源：{resource.uri}")
    sig = inspect.signature(resource.handler)
    if "principal" in sig.parameters:
        text = await resource.handler(principal=actor)
    else:
        text = await resource.handler()
    return {
        "contents": [
            {
                "uri": resource.uri,
                "mimeType": resource.mime_type,
                "text": text,
            }
        ]
    }


async def handle_prompts_list(principal: Optional[McpPrincipal] = None) -> Dict[str, Any]:
    """处理提示词模板清单请求（按实时权限裁剪）"""
    actor = principal or _default_admin_principal()
    return {
        "prompts": [
            {
                "name": prompt.name,
                "description": prompt.description,
                "arguments": [arg.model_dump() for arg in prompt.arguments],
            }
            for prompt in _visible_prompts(actor)
        ]
    }


async def handle_prompts_get(
    params: Dict[str, Any], principal: Optional[McpPrincipal] = None
) -> Dict[str, Any]:
    """处理提示词模板渲染请求（按实时权限校验）"""
    actor = principal or _default_admin_principal()
    name = params.get("name")
    if not name or not isinstance(name, str):
        raise ValueError("缺少必填参数 name")
    prompt = MCP_PROMPT_MAP.get(name)
    if not prompt:
        raise ValueError(f"提示词 '{name}' 未找到")
    if prompt.admin_only and not actor.is_admin:
        raise PermissionError(f"当前账号无权使用管理员级提示词：{prompt.name}")
    arguments = params.get("arguments") or {}
    if not isinstance(arguments, dict):
        raise ValueError("arguments 必须为对象")
    for arg in prompt.arguments:
        if arg.required and not str(arguments.get(arg.name) or "").strip():
            raise ValueError(f"缺少必填提示词参数：{arg.name}")
    return prompt.builder(arguments)


async def _dispatch_jsonrpc_method(
    method: Any,
    params: Dict[str, Any],
    request_id: Union[str, int, None],
    principal: Optional[McpPrincipal] = None,
) -> Union[JSONResponse, Response]:
    """
    分派一个已通过基础格式校验的 MCP JSON-RPC 方法
    """
    actor = principal or _default_admin_principal()
    if method == "initialize":
        result = await handle_initialize(params)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if isinstance(method, str) and method.startswith("notifications/"):
        if request_id is None:
            return Response(status_code=204)
        return JSONResponse(
            status_code=400,
            content=create_jsonrpc_error(request_id, -32600, f"{method} must be a notification"),
        )
    if method == "tools/list":
        result = await handle_tools_list(actor)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if method == "tools/call":
        result = await handle_tools_call(params, actor)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if method == "resources/list":
        result = await handle_resources_list(actor)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if method == "resources/read":
        result = await handle_resources_read(params, actor)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if method == "prompts/list":
        result = await handle_prompts_list(actor)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if method == "prompts/get":
        result = await handle_prompts_get(params, actor)
        return JSONResponse(content=create_jsonrpc_response(request_id, result))
    if method == "ping":
        return JSONResponse(content=create_jsonrpc_response(request_id, {}))
    return JSONResponse(content=create_jsonrpc_error(request_id, -32601, f"Method not found: {method}"))


@router.get(
    "",
    summary="MCP Streamable HTTP SSE 探测端点",
    status_code=405,
    response_class=Response,
    response_model=None,
)
async def mcp_stream_not_supported(
    _: Annotated[McpPrincipal, Depends(_verify_mcp_auth)],
) -> Response:
    """
    按 MCP Streamable HTTP 规范对无状态服务端返回 405 Method Not Allowed，
    引导客户端直接使用 POST JSON-RPC 2.0 通信。
    """
    return Response(status_code=405, headers={"Allow": "POST, DELETE"})


@router.post(
    "",
    summary="MCP JSON-RPC 端点",
    response_model=McpJsonRpcResponse,
    responses={
        400: {"model": McpJsonRpcError, "description": "JSON-RPC 请求错误"},
        403: {"model": McpJsonRpcError, "description": "当前账号无权执行该操作"},
        204: {"description": "JSON-RPC 通知已接收"},
    },
)
async def mcp_jsonrpc(
    request: Request, principal: Annotated[McpPrincipal, Depends(_verify_mcp_auth)]
) -> Union[JSONResponse, Response]:
    """
    MCP 标准 JSON-RPC 2.0 端点

    处理所有 MCP 协议消息（初始化、工具、只读资源、提示词模板与心跳等）
    """
    try:
        body = await request.json()
    except Exception as e:
        logger.error(f"解析请求体失败: {e}")
        return JSONResponse(
            status_code=400,
            content=create_jsonrpc_error(None, -32700, "Parse error", str(e)),
        )

    if not isinstance(body, dict) or body.get("jsonrpc") != "2.0":
        return JSONResponse(
            status_code=400,
            content=create_jsonrpc_error(
                body.get("id") if isinstance(body, dict) else None, -32600, "Invalid Request"
            ),
        )

    method = body.get("method")
    request_id = body.get("id")
    if "params" in body:
        params = body["params"]
        if not isinstance(params, dict):
            return JSONResponse(
                status_code=400,
                content=create_jsonrpc_error(
                    request_id,
                    -32602,
                    "Invalid params",
                    "params 必须为 JSON 对象",
                ),
            )
    else:
        params = {}

    try:
        return await _dispatch_jsonrpc_method(method, params, request_id, principal=principal)
    except PermissionError as e:
        logger.warning(f"MCP 权限拒绝（user={principal.username}）: {e}")
        return JSONResponse(
            status_code=403,
            content=create_jsonrpc_error(request_id, -32003, "Forbidden", str(e)),
        )
    except ValueError as e:
        logger.warning(f"MCP 请求参数错误: {e}")
        return JSONResponse(
            status_code=400,
            content=create_jsonrpc_error(request_id, -32602, "Invalid params", str(e)),
        )
    except Exception as e:
        logger.error(f"处理 MCP 请求失败: {e}", exc_info=True)
        return JSONResponse(
            status_code=500,
            content=create_jsonrpc_error(request_id, -32603, "Internal error", str(e)),
        )


@router.delete(
    "",
    summary="终止 MCP 会话",
    status_code=204,
    response_class=Response,
    response_model=None,
)
async def delete_mcp_session(
    _: Annotated[McpPrincipal, Depends(_verify_mcp_auth)],
) -> Response:
    """
    终止 MCP 会话（无状态模式下仅返回成功）
    """
    return Response(status_code=204)


# ==================== 个人 MCP API 密钥管理接口（仅交互式网页会话） ====================


@router.get(
    "/keys",
    summary="查询当前用户的个人 MCP API 密钥列表",
    response_model=List[McpApiKeyInfo],
    dependencies=[Depends(require_interactive_session)],
)
async def list_my_mcp_keys(
    response: Response,
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """列出当前登录用户本人的个人 MCP API 密钥（脱敏，不含摘要与明文）。"""
    response.headers["Cache-Control"] = "no-store, private"
    records = await run_in_threadpool(McpApiKeyOper().list_for_user, current_user)
    return [_serialize_mcp_key_info(record) for record in records]


@router.post(
    "/keys",
    summary="为当前用户签发个人 MCP API 密钥",
    response_model=McpApiKeyCreateResponse,
    dependencies=[Depends(require_interactive_session)],
)
async def create_my_mcp_key(
    payload: McpApiKeyCreateRequest,
    response: Response,
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """为当前登录用户创建一把个人 MCP API 密钥，明文仅在本次响应中返回一次。"""
    response.headers["Cache-Control"] = "no-store, private"
    try:
        record, plaintext = await run_in_threadpool(
            McpApiKeyOper().create_for_user,
            current_user,
            name=payload.name,
            expires_days=payload.expires_days,
        )
    except ValueError as err:
        raise HTTPException(status_code=400, detail=str(err)) from err
    info = _serialize_mcp_key_info(record)
    return McpApiKeyCreateResponse(**info.model_dump(), api_key=plaintext)


@router.delete(
    "/keys/{key_id}",
    summary="吊销当前用户指定的个人 MCP API 密钥",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def revoke_my_mcp_key(
    key_id: str,
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """立即吊销当前登录用户本人的一把个人 MCP API 密钥。"""
    deleted = await run_in_threadpool(McpApiKeyOper().revoke_for_user, current_user, key_id)
    if not deleted:
        raise HTTPException(status_code=404, detail="MCP 密钥不存在或已吊销")
    return schemas.Response(success=True, message="MCP 密钥已吊销")


@router.get(
    "/keys/users/{user_id}",
    summary="管理员审计指定用户的个人 MCP API 密钥列表",
    response_model=List[McpApiKeyInfo],
    dependencies=[Depends(require_interactive_session)],
)
async def admin_list_user_mcp_keys(
    user_id: int,
    response: Response,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """超级管理员查看指定用户的个人 MCP API 密钥列表。"""
    response.headers["Cache-Control"] = "no-store, private"
    target_user = await UserOper().async_get_by_id(user_id)
    if not target_user:
        raise HTTPException(status_code=404, detail="用户不存在")
    records = await run_in_threadpool(McpApiKeyOper().list_for_user, target_user)
    return [_serialize_mcp_key_info(record) for record in records]


@router.delete(
    "/keys/users/{user_id}/{key_id}",
    summary="管理员强制吊销指定用户的个人 MCP API 密钥",
    response_model=schemas.Response,
    dependencies=[Depends(require_interactive_session)],
)
async def admin_revoke_user_mcp_key(
    user_id: int,
    key_id: str,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """超级管理员强制吊销指定用户的一把个人 MCP API 密钥。"""
    deleted = await run_in_threadpool(McpApiKeyOper().revoke_by_admin, user_id, key_id)
    if not deleted:
        raise HTTPException(status_code=404, detail="MCP 密钥不存在或已吊销")
    return schemas.Response(success=True, message="MCP 密钥已吊销")


@router.get(
    "/tools",
    summary="列出所有可用工具",
    response_model=List[McpToolInfo],
)
async def list_tools(principal: Annotated[McpPrincipal, Depends(_verify_mcp_auth)]) -> Any:
    """
    获取当前主体有权访问的可用工具列表
    """
    return [
        {
            "name": tool.name,
            "description": tool.description,
            "inputSchema": tool.input_schema,
            "annotations": tool.annotations.model_dump(exclude_none=True),
        }
        for tool in _visible_tools(principal)
    ]


@router.post(
    "/tools/call",
    summary="调用工具",
    response_model=schemas.Response,
)
async def call_tool(
    request: ToolCallRequest, principal: Annotated[McpPrincipal, Depends(_verify_mcp_auth)]
) -> Any:
    """
    调用指定工具（REST 便捷入口，等价于 JSON-RPC tools/call）
    """
    tool = _resolve_tool(request.tool_name)
    if not tool:
        return schemas.Response(success=False, message=f"工具 '{request.tool_name}' 未找到")
    if tool.admin_only and not principal.is_admin:
        raise HTTPException(status_code=403, detail="当前账号无权调用管理员级 MCP 工具")
    try:
        result_text = await _invoke_tool_handler(tool, request.arguments, principal)
        return schemas.Response(success=True, data=ToolCallData(result=result_text).model_dump())
    except PermissionError as e:
        raise HTTPException(status_code=403, detail="当前账号无权执行该 MCP 操作") from e
    except Exception as e:
        logger.error(f"调用工具 {request.tool_name} 失败: {e}", exc_info=True)
        return schemas.Response(success=False, message=f"调用工具失败: {str(e)}")


@router.get(
    "/tools/{tool_name}",
    summary="获取工具详情",
    response_model=McpToolInfo,
)
async def get_tool_info(
    tool_name: str, principal: Annotated[McpPrincipal, Depends(_verify_mcp_auth)]
) -> Any:
    """
    获取指定工具的详细信息（兼容下划线别名，按实时权限校验）
    """
    tool = _resolve_tool(tool_name)
    if not tool:
        raise HTTPException(status_code=404, detail=f"工具 '{tool_name}' 未找到")
    if tool.admin_only and not principal.is_admin:
        raise HTTPException(status_code=403, detail="当前账号无权查看管理员级 MCP 工具")
    return {
        "name": tool.name,
        "description": tool.description,
        "inputSchema": tool.input_schema,
        "annotations": tool.annotations.model_dump(exclude_none=True),
    }


@router.get(
    "/resources",
    summary="列出只读资源",
    response_model=List[McpResourceInfo],
)
async def list_resources(principal: Annotated[McpPrincipal, Depends(_verify_mcp_auth)]) -> Any:
    """REST 便捷入口：列出当前主体有权访问的只读资源摘要"""
    return [
        {
            "uri": res.uri,
            "name": res.name,
            "description": res.description,
            "mimeType": res.mime_type,
        }
        for res in _visible_resources(principal)
    ]


@router.get(
    "/prompts",
    summary="列出提示词模板",
    response_model=List[McpPromptInfo],
)
async def list_prompts(principal: Annotated[McpPrincipal, Depends(_verify_mcp_auth)]) -> Any:
    """REST 便捷入口：列出当前主体有权访问的提示词模板"""
    return [
        {
            "name": prompt.name,
            "description": prompt.description,
            "arguments": [arg.model_dump() for arg in prompt.arguments],
        }
        for prompt in _visible_prompts(principal)
    ]

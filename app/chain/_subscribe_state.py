"""订阅链路纯状态计算、媒体身份匹配、洗版优先级状态机与多版本视图辅助模块。"""

import copy
import json
import re
from datetime import datetime
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple, Union

from app import schemas
from app.chain.torrents import TorrentsChain
from app.core.config import settings
from app.core.context import Context, MediaInfo
from app.core.meta import MetaBase
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.meta.streamingplatform import StreamingPlatforms
from app.core.meta.variant import (
    ContentVariantMatcher,
    extract_matched_variant_tokens,
    get_variant_include_probes,
    match_subtitle_safe,
    normalize_content_variant_key,
)
from app.core.metainfo import MetaInfo
from app.db.models.subscribe import Subscribe
from app.helper.directory import validate_download_save_path
from app.helper.torrent import resolve_runtime_filter_pattern
from app.log import logger
from app.schemas.event import SubscribeInterceptEventData
from app.schemas.subscribe import (
    compute_subscribe_version_total_episode,
    validate_subscribe_regex_pattern,
)
from app.schemas.types import (
    ContentType,
    MediaType,
    MessageChannel,
    NotificationType,
    media_type_from_agent,
)
from app.utils.media import (
    MEDIA_SOURCE_ID_FIELDS,
    build_media_key,
    normalize_media_source,
    parse_media_key,
    resolve_media_identity,
)

# 剧场版/电影版标题提示正则
_THEATRICAL_HINT_RE = re.compile(
    r"(?:剧场版|劇場版|电影版|電影版|\bmovie\b|\bfilm\b)",
    re.IGNORECASE,
)

# 二级分类订阅规则可覆盖的订阅字段
SUBSCRIBE_CATEGORY_RULE_FIELDS = (
    "quality",
    "resolution",
    "effect",
    "include",
    "exclude",
    "sites",
    "downloader",
    "save_path",
    "filter_groups",
)

# 下载回填支持的订阅字段
SUBSCRIBE_BACKFILL_FIELDS = ("resolution", "quality", "effect", "web_source", "include", "sites")

# 回填值必须与订阅编辑页下拉选项的取值完全一致，界面才能显示为选中；按顺序取首个命中
_BACKFILL_RESOLUTIONS = (
    (re.compile(r"4K|2160p|x2160", re.IGNORECASE), "4K|2160p|x2160"),
    (re.compile(r"1080[pi]|x1080", re.IGNORECASE), "1080[pi]|x1080"),
    (re.compile(r"720[pi]|x720", re.IGNORECASE), "720[pi]|x720"),
)
_BACKFILL_QUALITIES = (
    (re.compile(r"Remux", re.IGNORECASE), "Remux"),
    (re.compile(r"Blu-?Ray", re.IGNORECASE), "Blu-?Ray"),
    (re.compile(r"UHD|UltraHD", re.IGNORECASE), "UHD|UltraHD"),
    (re.compile(r"WEB-?DL|WEB-?RIP", re.IGNORECASE), "WEB-?DL|WEB-?RIP"),
    (re.compile(r"HDTV", re.IGNORECASE), "HDTV"),
)
_BACKFILL_EFFECTS = (
    (
        re.compile(r"Dolby[\s.-]*Vision|DOVI|(?<![A-Za-z0-9])DV(?![A-Za-z0-9])", re.IGNORECASE),
        r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
    ),
    # 精确匹配普通 HDR / HDR10 / HDR10+，排除 HDRVivid / Vivid HDR 拆词误填普通 HDR
    (
        re.compile(r"^(?!.*vivid).*(?:(?<![A-Za-z0-9])HDR(?![A-Za-z0-9])|HDR10\+?)", re.IGNORECASE),
        r"[\s.]+HDR[\s.]+|HDR10|HDR10\+",
    ),
    (re.compile(r"(?<![A-Za-z0-9])SDR(?![A-Za-z0-9])", re.IGNORECASE), r"[\s.]+SDR[\s.]+"),
)
# 仅转义真正具备正则元字符含义的符号，避免把普通连字符 `-` 或空格转成 `\-` / `\ `
_BACKFILL_REGEX_META_RE = re.compile(r"([.^$*+?{}\[\]\\|()])")
_CONTROL_CHARS_RE = re.compile(r"[\x00-\x1f\x7f]+")
_HDR_VIVID_TITLE_RE = re.compile(r"(?<![A-Za-z0-9])HDR[\s._-]*Vivid(?![A-Za-z0-9])", re.IGNORECASE)
_MEDIA_FILE_EXT_RE = re.compile(
    r"\.(?:mkv|mp4|ts|m2ts|avi|rmvb|mov|wmv|flv|webm|iso|strm|srt|ass|ssa|nfo|torrent)$",
    re.IGNORECASE,
)
_SINGLE_TRAILING_BRACKET_RE = re.compile(
    r"\s*(?:\[([^\[\]]+)\]|【([^【】]+)】|\(([^()]+)\))\s*$"
)
_TRAILING_SUBTITLE_TAG_RE = re.compile(
    r"^(?:chs|cht|sc|tc|gb|big5|jpn|jap|eng|chi|sub|subs|raw|raws|v\d+|fin|final|end|"
    r"简|繁|日|中|英|双语|雙語|中字|简中|繁中|简繁|簡繁|内封|內封|内嵌|內嵌|外挂|外掛|字幕|完结|完結|"
    r"[\s&/+-])+$",
    re.IGNORECASE,
)
_AT_ENCODER_EXCLUDED_TOKENS = frozenset({
    "diy", "remux", "bluray", "bdrip", "webrip", "webdl", "web", "hdtv", "hdrip",
    "dvdrip", "dvd", "uhd", "ultrahd", "hdr", "hdr10", "hdr10plus", "hdrvivid",
    "dv", "dovi", "sdr", "hlg", "hevc", "avc", "h264", "h265", "x264", "x265",
    "av1", "vp9", "vc1", "mpeg", "10bit", "8bit", "aac", "ac3", "eac3", "ddp",
    "dd", "dts", "dtshd", "truehd", "atmos", "flac", "lpcm", "pcm", "opus",
    "mp3", "ma", "hq", "chs", "cht", "gb", "big5", "jpn", "eng", "chi", "sub",
    "raw", "raws",
})
_AT_ENCODER_TECH_RE = re.compile(
    r"^(?:(?:2160|1080|720|576|480)[pi]|4k|8k|h\.?26[45]|x26[45]|ddp?\d(?:\.\d)?|"
    r"aac\d(?:\.\d)?|\d+(?:fps|bit))$",
    re.IGNORECASE,
)
_WEB_CONTEXT_RE = re.compile(r"(?<![A-Za-z0-9])WEB(?:[-.\s]?(?:DL|RIP))?(?![A-Za-z0-9])", re.IGNORECASE)

# 版本快照中非显式继承字段的默认空态：缺失键时强制重置，防止泄漏父行顶层旧值
_VERSION_NON_INHERITED_DEFAULTS: Dict[str, Any] = {
    "filter": None,
    "include": None,
    "exclude": None,
    "quality": None,
    "resolution": None,
    "effect": None,
    "sites": [],
    "downloader": None,
    "save_path": None,
    "search_imdbid": 0,
    "manual_total_episode": 0,
    "custom_words": None,
    "media_category": None,
    "filter_groups": [],
}

# 普通非管理员用户禁止提交的订阅特权配置字段
PRIVILEGED_SUBSCRIBE_WRITE_FIELDS = (
    "sites",
    "downloader",
    "save_path",
    "filter_groups",
    "custom_words",
    "media_category",
    "filter",
    "include",
    "exclude",
    "quality",
    "resolution",
    "effect",
    "version_rules",
    "skip_library_check",
    "include_variants",
    "include_variant_types",
    "best_version",
    "best_version_full",
    "search_imdbid",
    "episode_group",
    "keyword",
    "total_episode",
    "start_episode",
)


def _resolve_subscribe_media_type(value: Optional[object]) -> Optional[MediaType]:
    """将订阅中的中文或英文媒体类型统一解析为 MediaType 枚举。"""
    if isinstance(value, MediaType):
        return value
    resolved = media_type_from_agent(value)
    if resolved is not None:
        return resolved
    if isinstance(value, str):
        try:
            return MediaType(value.strip())
        except ValueError:
            return None
    return None


def normalize_subscribe_media_type(mtype: Optional[str]) -> Optional[str]:
    """将中英文或枚举媒体类型归一化为订阅表存储口径。"""
    if mtype is None:
        return None
    value = mtype.value if hasattr(mtype, "value") else str(mtype)
    normalized = value.strip()
    if not normalized:
        return None
    lowered = normalized.casefold()
    if lowered in ("movie", "电影"):
        return MediaType.MOVIE.value
    if lowered in ("tv", "电视剧"):
        return MediaType.TV.value
    return normalized


def build_subscribe_meta(subscribe: Subscribe) -> MetaBase:
    """按订阅对象构造主程序链路共用的 MetaInfo。"""
    meta = MetaInfo(subscribe.name)
    meta.year = subscribe.year
    meta.begin_season = subscribe.season
    resolved_type = _resolve_subscribe_media_type(subscribe.type)
    if resolved_type is None:
        raise ValueError(f"无效的订阅媒体类型：{subscribe.type}")
    meta.type = resolved_type
    meta.tmdbid = subscribe.tmdbid
    meta.doubanid = subscribe.doubanid
    meta.bangumiid = subscribe.bangumiid
    meta.anilistid = subscribe.anilistid
    meta.media_source = subscribe.media_source
    meta.media_id = subscribe.media_id
    return meta


def _build_valid_subscribe_meta(subscribe: Subscribe) -> Optional[MetaBase]:
    """校验订阅名称和类型并构造基础元数据；名称为空白或类型非法时返回 None。"""
    if not subscribe or not str(getattr(subscribe, "name", "") or "").strip():
        return None
    try:
        return build_subscribe_meta(subscribe)
    except ValueError:
        logger.error(f"订阅 {subscribe.name} 类型错误：{subscribe.type}")
        return None


def _build_fallback_subscribe_mediainfo(
    subscribe: Subscribe,
    meta: MetaBase,
) -> MediaInfo:
    """在远端媒体识别不可用时，依据订阅记录构造最小媒体信息供本地库与媒体服务器匹配。"""
    media_source, media_id = resolve_media_identity(media=subscribe)
    extra_ids: Dict[str, Any] = {}
    if subscribe.tmdbid:
        extra_ids["tmdb_id"] = subscribe.tmdbid
    elif media_source == "themoviedb" and media_id and str(media_id).isdigit():
        extra_ids["tmdb_id"] = int(media_id)
    if subscribe.doubanid:
        extra_ids["douban_id"] = str(subscribe.doubanid)
    elif media_source == "douban" and media_id:
        extra_ids["douban_id"] = str(media_id)
    if subscribe.bangumiid:
        extra_ids["bangumi_id"] = subscribe.bangumiid
    elif media_source == "bangumi" and media_id and str(media_id).isdigit():
        extra_ids["bangumi_id"] = int(media_id)
    if subscribe.anilistid:
        extra_ids["anilist_id"] = subscribe.anilistid
    elif media_source == "anilist" and media_id and str(media_id).isdigit():
        extra_ids["anilist_id"] = int(media_id)
    if getattr(subscribe, "imdbid", None):
        extra_ids["imdb_id"] = str(subscribe.imdbid)
    elif media_source == "imdb" and media_id:
        extra_ids["imdb_id"] = str(media_id)
    return MediaInfo(
        source=media_source,
        media_id=media_id,
        type=meta.type,
        title=subscribe.name,
        year=subscribe.year,
        season=subscribe.season,
        **extra_ids,
    )


def _normalize_optional_int(value: Optional[object]) -> Optional[int]:
    """将季号等可选值规范为整数，无法解析时返回 None。"""
    if value is None or isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value
    text = str(value).strip()
    return int(text) if text.isdigit() else None


def _meta_seasons(meta: Optional[MetaBase]) -> set[int]:
    """提取元数据中明确声明的季号集合。"""
    if meta is None:
        return set()
    seasons: set[int] = set()
    for season in getattr(meta, "season_list", None) or []:
        normalized = _normalize_optional_int(season)
        if normalized is not None:
            seasons.add(normalized)
    begin_season = _normalize_optional_int(getattr(meta, "begin_season", None))
    if begin_season is not None:
        seasons.add(begin_season)
    return seasons


def _has_theatrical_hint(context: Context, meta: Optional[MetaBase]) -> bool:
    """判断候选标题或副标题是否包含剧场版/电影版线索。"""
    torrent = getattr(context, "torrent_info", None)
    for text in (
        getattr(meta, "org_string", None),
        getattr(torrent, "title", None),
        getattr(torrent, "description", None),
    ):
        if text and _THEATRICAL_HINT_RE.search(str(text)):
            return True
    return False


def _recognition_candidates(
    torrents: Dict[str, List[Context]],
    subscribes: List[Subscribe],
) -> Dict[str, List[Context]]:
    """
    外部重识别前按当前活动订阅的明确类型和标题季号裁剪未知身份候选。

    自定义识别词与剧集组可能重映射类型和季号，因此保留完整候选；未知类型、未识别
    季号（易将剧场版或无季号续季误判为 TV）、S00/剧场版线索及已识别身份的候选同样
    保留，不以预筛替代严格身份匹配。
    """
    if not subscribes:
        return {}
    if any(
        getattr(subscribe, "custom_words", None)
        or _normalize_optional_text(getattr(subscribe, "episode_group", None))
        for subscribe in subscribes
    ):
        return torrents
    scopes = {
        (_resolve_subscribe_media_type(subscribe.type), _normalize_optional_int(subscribe.season))
        for subscribe in subscribes
    }
    selected: Dict[str, List[Context]] = {}
    for domain, contexts in torrents.items():
        selected[domain] = []
        for context in contexts:
            meta = getattr(context, "meta_info", None)
            media = getattr(context, "media_info", None)
            if meta is None or (media and resolve_media_identity(media=media)[1]):
                selected[domain].append(context)
                continue
            media_type = _resolve_subscribe_media_type(getattr(meta, "type", None))
            if media_type == MediaType.UNKNOWN:
                media_type = None
            seasons = _meta_seasons(meta)
            # 仅由裸集号/数字初判为 TV 但未识别出任何季号时，初判并不明确，放行给预识别/标题兜底
            effective_type = None if (media_type == MediaType.TV and not seasons) else media_type
            theatrical_candidate = (
                effective_type is None
                or 0 in seasons
                or _has_theatrical_hint(context, meta)
            )
            matched_scope = False
            for target_type, season in scopes:
                if target_type == MediaType.MOVIE:
                    if effective_type in (None, MediaType.MOVIE) or theatrical_candidate:
                        matched_scope = True
                        break
                elif (
                    (not effective_type or not target_type or effective_type == target_type)
                    and (not seasons or season is None or season in seasons)
                ):
                    matched_scope = True
                    break
            if matched_scope:
                selected[domain].append(context)
    return selected


def _media_recognize_kwargs(mediainfo: MediaInfo) -> dict:
    """从统一媒体信息构造完整的识别 ID 参数。"""
    media_source, media_id = resolve_media_identity(media=mediainfo)
    return {
        "source": media_source,
        "mediaid": media_id,
        "tmdbid": mediainfo.tmdb_id,
        "doubanid": mediainfo.douban_id,
        "bangumiid": mediainfo.bangumi_id,
        "anilistid": mediainfo.anilist_id,
    }


def _subscribe_recognize_kwargs(subscribe: Subscribe) -> dict:
    """从订阅记录构造完整的识别 ID 参数。"""
    media_source, media_id = resolve_media_identity(media=subscribe)
    return {
        "source": media_source,
        "mediaid": media_id,
        "tmdbid": subscribe.tmdbid,
        "doubanid": subscribe.doubanid,
        "bangumiid": subscribe.bangumiid,
        "anilistid": subscribe.anilistid,
    }


def _normalize_optional_text(value: Optional[str]) -> Optional[str]:
    """将空字符串或纯空白文本归一化为 None。"""
    if value is None:
        return None
    normalized = str(value).strip()
    return normalized or None


def _sanitize_path_segment(name: Optional[str]) -> str:
    """净化保存路径模板中的媒体名称，移除路径分隔符、非法字符与目录穿越片段。"""
    sanitized = re.sub(r'[\\/:*?"<>|\x00-\x1f]+', " ", str(name or ""))
    while ".." in sanitized:
        sanitized = sanitized.replace("..", "")
    sanitized = re.sub(r"\s+", " ", sanitized).strip(" .")
    return sanitized or "unknown"


def _normalize_and_validate_save_paths(payload: dict) -> None:
    """归一化订阅载荷中的剧集组与保存路径空白串，并对非空路径执行允许目录预校验。"""
    if "episode_group" in payload:
        payload["episode_group"] = _normalize_optional_text(payload["episode_group"])
    if "save_path" in payload:
        normalized_path = _normalize_optional_text(payload["save_path"])
        payload["save_path"] = (
            validate_download_save_path(normalized_path) if normalized_path else None
        )
    version_rules = payload.get("version_rules")
    if isinstance(version_rules, list):
        for rule in version_rules:
            if not isinstance(rule, dict):
                continue
            rule_settings = rule.get("settings")
            if not isinstance(rule_settings, dict):
                continue
            if "episode_group" in rule_settings:
                rule_settings["episode_group"] = _normalize_optional_text(
                    rule_settings["episode_group"]
                )
            if "save_path" in rule_settings:
                normalized_rule_path = _normalize_optional_text(rule_settings["save_path"])
                rule_settings["save_path"] = (
                    validate_download_save_path(normalized_rule_path)
                    if normalized_rule_path
                    else None
                )


def _extract_media_id_map(obj: Any) -> Dict[str, str]:
    """从 MediaInfo 或 Subscribe 提取全部有效数据源身份映射（{归一化源: 字符串ID}）。"""
    if obj is None:
        return {}
    ids: Dict[str, str] = {}

    def _put(source_name: Optional[str], raw_value: Any) -> None:
        if raw_value is None or isinstance(raw_value, bool) or raw_value == 0:
            return
        text = str(raw_value).strip()
        if not text or text == "0":
            return
        norm_source = normalize_media_source(source_name)
        if not norm_source:
            return
        if ":" in text:
            parsed_source, parsed_id = parse_media_key(text)
            if parsed_source and parsed_id:
                ids.setdefault(parsed_source, parsed_id)
                return
        ids.setdefault(norm_source, text)

    for media_source, field_names in MEDIA_SOURCE_ID_FIELDS.items():
        for field_name in field_names:
            val = getattr(obj, field_name, None)
            if val is not None and not isinstance(val, bool) and str(val).strip() not in ("", "0"):
                _put(media_source, val)
                break

    obj_source = getattr(obj, "media_source", None) or getattr(obj, "source", None)
    obj_media_id = getattr(obj, "media_id", None)
    if obj_source and obj_media_id is not None:
        _put(obj_source, obj_media_id)

    legacy_mediaid = getattr(obj, "mediaid", None)
    if legacy_mediaid:
        parsed_source, parsed_id = parse_media_key(legacy_mediaid)
        if parsed_source and parsed_id:
            _put(parsed_source, parsed_id)
        elif not ids and str(legacy_mediaid).strip():
            ids["mediaid"] = str(legacy_mediaid).strip()
    return ids


def _media_identities_match(target: Any, candidate: Any, *, supplement: Any = None) -> bool:
    """
    按多源身份比对目标媒体与候选媒体是否指向同一作品。

    规则：双方必须至少存在一个共同的有效身份源，且所有共同身份源的 ID 完全一致；
    一方多携带的次级 ID（对方缺失该源）不会导致误拒，而纯异源（无共同身份源）一律拒绝。
    """
    target_ids = _extract_media_id_map(target)
    if supplement is not None:
        for src, val in _extract_media_id_map(supplement).items():
            target_ids.setdefault(src, val)
    candidate_ids = _extract_media_id_map(candidate)
    if not target_ids or not candidate_ids:
        return False
    common_sources = set(target_ids) & set(candidate_ids)
    if not common_sources:
        return False
    return all(target_ids[src] == candidate_ids[src] for src in common_sources)


def _slim_mediainfo_for_match(
    mediainfo: Optional[MediaInfo],
    *,
    keep_names: bool = True,
) -> Optional[MediaInfo]:
    """
    构造用于订阅匹配与缓存回写的媒体信息轻量副本，不原地修改共享入参，
    同时保留 FilterModule.__match_tmdb 依赖的轻量元数据字段。

    默认 ``keep_names=True`` 保留 ``names`` 别名/译名列表供 ``TorrentHelper.match_torrent``
    执行英文发布名与中文别名复核；写入 RSS/爬虫缓存时显式传 ``keep_names=False``。
    """
    if not mediainfo:
        return mediainfo
    slim_fn = getattr(TorrentsChain, "_slim_mediainfo_for_cache", None)
    if callable(slim_fn):
        try:
            return slim_fn(mediainfo, keep_names=keep_names)
        except TypeError:
            slim = slim_fn(mediainfo)
            if keep_names and slim is not None and hasattr(slim, "names"):
                slim.names = list(getattr(mediainfo, "names", None) or [])
            return slim
    # 兜底浅拷贝裁剪：严禁原地 clear()，保留 production_countries/genres/spoken_languages 等轻量过滤字段
    slim = copy.copy(mediainfo)
    for field_name, empty_val in (
        ("tmdb_info", {}),
        ("douban_info", {}),
        ("bangumi_info", {}),
        ("anilist_info", {}),
        ("seasons", {}),
        ("season_info", []),
        ("actors", []),
        ("directors", []),
        ("production_companies", []),
        ("networks", []),
        ("next_episode_to_air", {}),
        ("episode_groups", []),
    ):
        if hasattr(slim, field_name):
            setattr(slim, field_name, copy.deepcopy(empty_val))
    if hasattr(slim, "names"):
        slim.names = list(getattr(mediainfo, "names", None) or []) if keep_names else []
    for keep_field in ("production_countries", "genres", "spoken_languages"):
        if getattr(mediainfo, keep_field, None) is not None:
            setattr(slim, keep_field, copy.deepcopy(getattr(mediainfo, keep_field)))
    return slim


def _resolve_context_cache_stype(context: Optional[Context]) -> str:
    """按上下文的 resource_source 解析目标缓存模式，未知时回退系统 SUBSCRIBE_MODE。"""
    source = getattr(context, "resource_source", None)
    if source in ("rss", "spider"):
        return source
    return settings.SUBSCRIBE_MODE


def _subscribe_media_key(subscribe: Subscribe) -> Union[str, int, None]:
    """返回订阅缺失集映射使用的稳定媒体键。"""
    media_source, media_id = resolve_media_identity(media=subscribe)
    return build_media_key(media_source, media_id) or media_id


def _subscribe_media_keys(subscribe: Subscribe) -> List[Union[str, int]]:
    """返回新旧缺失集缓存均可识别的订阅媒体键。"""
    media_source, media_id = resolve_media_identity(media=subscribe)
    candidates = [
        build_media_key(media_source, media_id),
        subscribe.mediaid,
        # media_id 原值兜底：存量数据可能保存了带前缀形态（如 "tmdb:94664"），
        # 而缺失结果字典正是以该前缀形态为键。
        subscribe.media_id if isinstance(subscribe.media_id, str) and ":" in subscribe.media_id else None,
        subscribe.tmdbid,
        subscribe.doubanid,
        subscribe.bangumiid,
        subscribe.anilistid,
    ]
    return [candidate for candidate in candidates if candidate not in (None, "")]


def get_media_id_match_source(mediainfo: Optional[MediaInfo]) -> str:
    """返回候选自身识别命中的明确媒体 ID 类型。"""
    if mediainfo and mediainfo.tmdb_id:
        return "tmdbid"
    if mediainfo and mediainfo.douban_id:
        return "doubanid"
    if mediainfo and mediainfo.bangumi_id:
        return "bangumiid"
    if mediainfo and mediainfo.anilist_id:
        return "anilistid"
    if mediainfo and all(resolve_media_identity(media=mediainfo)):
        return "plugin"
    return "unknown"


def expand_subscribe_version_rules(subscribe: Subscribe) -> List[dict]:
    """展开启用版本；空规则旧订阅返回空以保留 legacy 单订阅分支。"""
    rules = subscribe.version_rules or []
    return [rule for rule in rules if isinstance(rule, dict) and rule.get("enabled", True)]


def _version_uses_library(subscribe: Subscribe) -> bool:
    """单版本普通订阅沿用媒体库缺集，多个版本仍隔离各自的下载事实。"""
    return bool(
        getattr(subscribe, "_version_rule_id", None)
        and subscribe.type == MediaType.TV.value
        and len(subscribe.version_rules or []) == 1
        and not is_best_version_enabled(subscribe)
        and not subscribe.skip_library_check
    )


def merge_subscribe_version_settings(subscribe: Subscribe, rule: dict) -> dict:
    """用版本完整快照构造运行参数，不回退到其它版本。"""
    _ = subscribe
    rule_settings = rule.get("settings") if isinstance(rule, dict) else None
    if not isinstance(rule_settings, dict):
        return {}
    return dict(rule_settings)


def _clean_backfill_text(value: Any) -> str:
    """清洗自动回填文本：折叠控制字符（含 \\t/\\r/\\n）并去除首尾空白。"""
    if value is None:
        return ""
    return _CONTROL_CHARS_RE.sub(" ", str(value)).strip()


def _parse_positive_int(value: Any) -> Optional[int]:
    """将正整数或纯数字字符串解析为正整数，布尔与非法值返回 None。"""
    if value is None or isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value if value > 0 else None
    text = str(value).strip()
    if text.isdigit():
        parsed = int(text)
        return parsed if parsed > 0 else None
    return None


def _extract_original_at_group(
    title: Optional[str],
    resource_team: Optional[str],
) -> Optional[str]:
    """
    提取标题中真实紧邻已知制作组左侧的 `压制者@官组` 原串。

    优先复用 `ReleaseGroupsMatcher.original_at_group` 契约方法；并行阶段未定义时走本地同类正则兜底，
    排除 `DIY@`、纯数字与分辨率/编解码等技术词，且不触碰官组在左的 `官组@后缀` 形态。
    """
    if not title or not resource_team:
        return None
    team_text = _clean_backfill_text(resource_team)
    if not team_text:
        return None
    matcher_fn = getattr(ReleaseGroupsMatcher, "original_at_group", None)
    if callable(matcher_fn):
        matched = matcher_fn(title, team_text)
        cleaned_matched = _clean_backfill_text(matched) if matched else ""
        return cleaned_matched or None
    if "@" not in title or "@" in team_text or "&" in team_text:
        return None
    pattern = re.compile(
        rf"(?:^|[-.\s\[￡【&])([A-Za-z0-9_\u4e00-\u9fff]{{1,32}})@({re.escape(team_text)})(?=$|[.\s\]\[】&])",
        re.IGNORECASE,
    )
    for match in pattern.finditer(title):
        encoder = match.group(1).strip()
        official_group = match.group(2).strip()
        if not encoder or encoder.isdigit():
            continue
        encoder_lower = encoder.casefold()
        if encoder_lower in _AT_ENCODER_EXCLUDED_TOKENS or _AT_ENCODER_TECH_RE.match(encoder):
            continue
        return f"{encoder}@{official_group}"
    return None


def match_version_rule(context: Context, rule: dict) -> bool:
    """联合组及压制者@官组字面规则按原标题完整校验，其余规则保留正则匹配。"""
    release_group = rule.get("release_group") if isinstance(rule, dict) else None
    if not release_group:
        return True
    resource_team = getattr(getattr(context, "meta_info", None), "resource_team", None)
    if not resource_team:
        resource_team = getattr(getattr(context, "torrent_info", None), "resource_team", None)
    if not resource_team:
        return False
    team_str = str(resource_team)
    candidate_titles = [
        candidate
        for source in (getattr(context, "meta_info", None), getattr(context, "torrent_info", None))
        for candidate in (getattr(source, "org_string", None), getattr(source, "title", None))
        if candidate
    ]
    try:
        if re.fullmatch(r"[\w -]+(?:[@&][\w -]+)+", release_group):
            required_groups = {group.strip().casefold() for group in re.split(r"[@&]", release_group)}
            if "" in required_groups:
                return False
            members = {group.strip().casefold() for group in re.split(r"[@&]", team_str)}
            if required_groups.issubset(members):
                return True
            is_at_only_rule = "@" in release_group and "&" not in release_group
            required_at_seq = (
                [group.strip().casefold() for group in release_group.split("@")]
                if is_at_only_rule
                else []
            )
            for candidate in candidate_titles:
                original_group = ReleaseGroupsMatcher.original_joint_group(candidate, team_str)
                if original_group:
                    original_members = {
                        group.strip().casefold() for group in re.split(r"[@&]", original_group)
                    }
                    if required_groups.issubset(original_members):
                        return True
                original_at = _extract_original_at_group(candidate, team_str)
                if original_at:
                    if is_at_only_rule:
                        at_parts = [part.strip().casefold() for part in original_at.split("@")]
                        if at_parts == required_at_seq:
                            return True
                    else:
                        at_members = {part.strip().casefold() for part in re.split(r"[@&]", original_at)}
                        if required_groups.issubset(at_members):
                            return True
            return False
        safe_pattern = validate_subscribe_regex_pattern("制作组", release_group)
        if not safe_pattern:
            return True
        if re.search(safe_pattern, team_str):
            return True
        for candidate in candidate_titles:
            original_at = _extract_original_at_group(candidate, team_str)
            if original_at and re.search(safe_pattern, original_at):
                return True
        return False
    except (re.error, ValueError):
        logger.warning("跳过非法或高风险版本制作组正则: %s", release_group)
        return False


def build_subscribe_version_view(subscribe: Subscribe, rule: dict) -> Subscribe:
    """构造版本独立运行视图，设置和进度都不回退到兄弟版本，非继承缺失键不泄漏父行旧值。"""
    view = copy.copy(subscribe)
    version_settings = merge_subscribe_version_settings(subscribe, rule)
    for key, default_value in _VERSION_NON_INHERITED_DEFAULTS.items():
        if key not in version_settings and hasattr(view, key):
            setattr(view, key, copy.deepcopy(default_value))
    for key, value in version_settings.items():
        # keyword 属于媒体搜索身份而非版本过滤策略，版本编辑器也无此入口；
        # 快照中的空值必须继承订阅级关键词，否则订阅级 keyword 永远无法生效
        if key == "keyword" and not value:
            continue
        if key == "total_episode":
            continue
        if key in ("start_episode", "skip_library_check", "best_version", "best_version_full") and value is None:
            continue
        if hasattr(view, key):
            setattr(view, key, copy.deepcopy(value))
    view.total_episode = compute_subscribe_version_total_episode(subscribe, rule)
    view.decision_summary = None
    progress = (subscribe.version_progress or {}).get(str(rule.get("id")), {})
    if isinstance(progress, dict):
        for key in (
            "state",
            "last_update",
            "lack_episode",
            "note",
            "current_priority",
            "episode_priority",
            "decision_summary",
        ):
            if key in progress:
                setattr(view, key, copy.deepcopy(progress[key]))
        view._known_episodes = copy.deepcopy(progress.get("known_episodes"))
    view._version_parent = subscribe
    view._version_rule = rule
    view._version_rule_id = str(rule.get("id"))
    return view


def match_subscribe_category_rule(
    mtype: MediaType,
    category: Optional[str],
    rules: Optional[List[dict]],
) -> Optional[dict]:
    """
    按媒体类型与二级分类查找第一条启用的分类订阅规则。

    :param mtype: 媒体类型
    :param category: 二级分类名称
    :param rules: 分类订阅规则列表，每条含 type（电影/电视剧）、categories（分类名列表）及要覆盖的订阅字段
    :return: 命中的规则，未命中返回 None
    """
    if not category or not rules:
        return None
    for rule in rules:
        if not isinstance(rule, dict) or not rule.get("enabled", True):
            continue
        if rule.get("type") and rule.get("type") != mtype.value:
            continue
        if category in (rule.get("categories") or []):
            return rule
    return None


def _match_backfill_option(value: Optional[str], options: tuple) -> Optional[str]:
    """把识别出的资源属性映射为订阅下拉选项取值。"""
    if not value:
        return None
    for pattern, option in options:
        if pattern.search(value):
            return option
    return None


def _extract_backfill_web_source(meta: Any, torrent: Any) -> Optional[str]:
    """从已识别资源信息还原流媒体平台短标识（如 iQIYI、TX、NF、DSNP）。"""
    web_source = getattr(meta, "web_source", None)
    if not web_source:
        return None
    raw_title = (
        getattr(torrent, "title", None)
        or getattr(meta, "org_string", None)
        or getattr(meta, "title", None)
    )
    return StreamingPlatforms().get_streaming_platform_code(web_source, title=raw_title)


def _is_bracket_team_match(bracket_text: str, candidate: str) -> bool:
    """判断方括号内容是否精确等于候选制作组或将其作为联合组完整成员。"""
    cleaned_bracket = bracket_text.strip()
    if not cleaned_bracket or not candidate:
        return False
    cand_folded = candidate.casefold()
    if cleaned_bracket.casefold() == cand_folded:
        return True
    members = [seg.strip().casefold() for seg in re.split(r"[@&/|]", cleaned_bracket) if seg.strip()]
    if cand_folded in members:
        return True
    return bool(re.search(rf"(?:^|[\s@&/|]){re.escape(candidate)}(?:$|[\s@&/|])", cleaned_bracket, re.IGNORECASE))


def _strip_non_tech_trailing_brackets(stem_title: str) -> str:
    """仅剥离标题末尾纯字幕/语言/状态标签括号，保留分辨率与画质等技术标签括号。"""
    trimmed = stem_title.strip()
    while trimmed:
        match = _SINGLE_TRAILING_BRACKET_RE.search(trimmed)
        if not match:
            break
        inner = (match.group(1) or match.group(2) or match.group(3) or "").strip()
        if not inner or not _TRAILING_SUBTITLE_TAG_RE.match(inner):
            break
        trimmed = trimmed[: match.start()].rstrip()
    return trimmed


def _score_team_position(raw_title: str, candidate: str) -> Tuple[int, int]:
    """评估候选制作组在原标题中是否处于真实制作组位置，返回 (是否真组位, 是否末尾组位)。"""
    if not raw_title or not candidate:
        return 0, 0
    stem = _MEDIA_FILE_EXT_RE.sub("", raw_title.strip()).strip()
    if not stem:
        return 0, 0
    trimmed = _strip_non_tech_trailing_brackets(stem)
    escaped = re.escape(candidate)
    # 1. 末尾连字符组标签（如 -ADWeb / -Nest@ADWeb / - AnimeF@ADE）
    if re.search(rf"-\s*{escaped}\s*$", trimmed, re.IGNORECASE):
        return 1, 1
    # 2. 末尾方括号组标签（如 [AnimeF@ADE].mkv / [1080p][ADWeb]）
    trailing_bracket = re.search(r"(?:\[([^\[\]]+)\]|【([^【】]+)】)\s*$", stem)
    if trailing_bracket:
        inner = trailing_bracket.group(1) or trailing_bracket.group(2) or ""
        if _is_bracket_team_match(inner, candidate):
            return 1, 1
    # 3. 开头方括号组标签（如 [ADWeb] War-Zone ... / [LoliHouse] ...）
    leading_bracket = re.match(r"^\s*(?:\[([^\[\]]+)\]|【([^【】]+)】)", stem)
    if leading_bracket:
        inner = leading_bracket.group(1) or leading_bracket.group(2) or ""
        if _is_bracket_team_match(inner, candidate):
            return 1, 0
    # 4. 标题中独立方括号组标签（如 Infinite.S01E01.[ADWeb].1080p...）
    for bracket in re.finditer(r"\[([^\[\]]+)\]|【([^【】]+)】", stem):
        inner = bracket.group(1) or bracket.group(2) or ""
        if _is_bracket_team_match(inner, candidate):
            return 1, 0
    return 0, 0


def _build_word_boundary_pattern(part: str) -> re.Pattern:
    """为候选词构造非字母数字词边界正则，兼容含符号或中文的制作组与平台名。"""
    prefix = r"(?<![A-Za-z0-9])" if part[0].isascii() and part[0].isalnum() else ""
    suffix = r"(?![A-Za-z0-9])" if part[-1].isascii() and part[-1].isalnum() else ""
    return re.compile(rf"{prefix}{re.escape(part)}{suffix}", re.IGNORECASE)


def _find_part_span(
    text: str,
    part: str,
    *,
    prefer_web_context: bool = False,
) -> Optional[Tuple[int, int]]:
    """按词边界在文本中定位片段出现区间；平台词多命中时优先紧邻 WEB 标记的位置。"""
    if not text or not part:
        return None
    matches = list(_build_word_boundary_pattern(part).finditer(text))
    if matches:
        if prefer_web_context and len(matches) > 1:
            for match in matches:
                window_start = max(0, match.start() - 24)
                window_end = min(len(text), match.end() + 24)
                if _WEB_CONTEXT_RE.search(text[window_start:window_end]):
                    return match.span()
            return matches[-1].span()
        return matches[0].span()
    idx = text.casefold().find(part.casefold())
    if idx >= 0:
        return idx, idx + len(part)
    return None


def _resolve_backfill_team(
    team: Optional[str],
    raw_content: str,
    raw_title: Optional[str] = None,
) -> Optional[str]:
    """
    清洗待回填制作组：
    1. 完整保留并优先还原源标题中真实紧邻的 `压制者@官组`（如 Ansgwrt@ADWeb、AnimeF@ADE）；
    2. 拆解跨位置误拼的 `@` 合成组（如 ADWeb@Zone、LoliHouse@Lee、Zone@Nest@ADWeb）时，
       优先保留位于真实制作组位置的最长连续串，绝不丢真组留片名伪组。
    """
    cleaned = _clean_backfill_text(team)
    if not cleaned:
        return None
    title_target = _clean_backfill_text(raw_title) if raw_title is not None else _clean_backfill_text(raw_content)
    content_target = _clean_backfill_text(raw_content)
    if not content_target and not title_target:
        return cleaned
    search_target = title_target or content_target
    content_folded = (content_target or title_target).casefold()
    title_folded = search_target.casefold()

    if cleaned.casefold() in content_folded:
        if "@" not in cleaned:
            restored = _extract_original_at_group(search_target, cleaned)
            if restored and restored.casefold() in content_folded:
                return restored
        return cleaned

    if "@" in cleaned:
        parts = [part.strip() for part in cleaned.split("@") if part.strip()]
        candidates: List[Tuple[Tuple[int, int, int, int, int], str]] = []
        seen_candidates: set[str] = set()
        for start_idx in range(len(parts)):
            for end_idx in range(start_idx + 1, len(parts) + 1):
                segment = "@".join(parts[start_idx:end_idx])
                if segment.casefold() not in content_folded:
                    continue
                resolved = segment
                if end_idx - start_idx == 1:
                    restored = _extract_original_at_group(search_target, segment)
                    if restored and restored.casefold() in content_folded:
                        resolved = restored
                folded = resolved.casefold()
                if folded in seen_candidates:
                    continue
                seen_candidates.add(folded)
                is_true_pos, is_trailing = _score_team_position(search_target, resolved)
                in_title = 1 if folded in title_folded else 0
                span_parts = resolved.count("@") + 1
                pos_span = _find_part_span(search_target, resolved)
                end_pos = pos_span[1] if pos_span else -1
                score = (is_true_pos, in_title, span_parts, is_trailing, len(resolved) + (1 if end_pos >= 0 else 0))
                candidates.append((score, resolved))
        if candidates:
            candidates.sort(key=lambda item: item[0], reverse=True)
            return candidates[0][1]
    return None


def _matches_backfill_source(field: str, pattern: str, raw_title: str, raw_content: str) -> bool:
    """校验自动回填值能用运行期同等正则匹配触发本次回填的种子本身，防止错填导致后续断更。"""
    if not raw_title:
        return True
    try:
        if field == "include":
            return bool(re.search(pattern, raw_content, re.IGNORECASE))
        runtime_pattern = resolve_runtime_filter_pattern(field, pattern) or pattern
        return bool(re.search(runtime_pattern, raw_title, re.IGNORECASE))
    except re.error:
        return False


def _dedupe_backfill_include_parts(
    parts: List[Tuple[str, bool]],
    raw_title: str,
    raw_content: str,
) -> List[Tuple[str, bool]]:
    """去除精确重复项以及被更长片段包含且无独立出现的重叠子串（如 customization='AD' 与 team='ADWeb'）。"""
    unique_parts: List[Tuple[str, bool]] = []
    seen_folded: set[str] = set()
    for text, is_web in parts:
        folded = text.casefold()
        if folded in seen_folded:
            continue
        seen_folded.add(folded)
        unique_parts.append((text, is_web))

    if len(unique_parts) <= 1:
        return unique_parts

    search_text = raw_title or raw_content
    kept: List[Tuple[str, bool]] = []
    for idx, (text, is_web) in enumerate(unique_parts):
        folded = text.casefold()
        superstrings = [
            other_text
            for other_idx, (other_text, _) in enumerate(unique_parts)
            if other_idx != idx and len(other_text) > len(text) and folded in other_text.casefold()
        ]
        if superstrings:
            if not search_text:
                continue
            stripped = search_text
            for super_text in superstrings:
                stripped = re.sub(re.escape(super_text), " ", stripped, flags=re.IGNORECASE)
            if not _build_word_boundary_pattern(text).search(stripped):
                continue
        kept.append((text, is_web))
    return kept


def build_subscribe_backfill(
    subscribe: Subscribe,
    context: Context,
    fields: Optional[List[str]],
    rss_sites: Optional[List[int]],
) -> dict:
    """
    根据电视剧订阅下载的资源，为订阅中尚未设置的字段生成回填值，使后续集数沿用同一版本资源。
    只填充空字段，不覆盖用户已有设置；填充后字段非空，因此天然只回填一次。

    :param subscribe: 订阅
    :param context: 已下载资源的上下文
    :param fields: 启用回填的字段，取值见 SUBSCRIBE_BACKFILL_FIELDS
    :param rss_sites: 全局订阅站点，站点只在其范围内（或未设置全局订阅站点）时回填
    :return: 需要更新到订阅的字段
    """
    if not fields or not context:
        return {}
    meta = context.meta_info
    torrent = context.torrent_info
    raw_title = str(
        getattr(torrent, "title", None)
        or getattr(meta, "org_string", None)
        or getattr(meta, "title", None)
        or ""
    ).strip()
    raw_description = str(getattr(torrent, "description", None) or "").strip()
    raw_content = f"{raw_title} {raw_description}".strip() if raw_description else raw_title
    update = {}
    if "resolution" in fields and not subscribe.resolution:
        value = _match_backfill_option(getattr(meta, "resource_pix", None), _BACKFILL_RESOLUTIONS)
        if value and _matches_backfill_source("resolution", value, raw_title, raw_content):
            update["resolution"] = value
        elif value:
            logger.warning("跳过与源种子标题不自洽的分辨率回填: %s (title=%s)", value, raw_title)
    if "quality" in fields and not subscribe.quality:
        value = _match_backfill_option(getattr(meta, "resource_type", None), _BACKFILL_QUALITIES)
        if value and _matches_backfill_source("quality", value, raw_title, raw_content):
            update["quality"] = value
        elif value:
            logger.warning("跳过与源种子标题不自洽的质量回填: %s (title=%s)", value, raw_title)
    if "effect" in fields and not subscribe.effect:
        value = _match_backfill_option(getattr(meta, "resource_effect", None), _BACKFILL_EFFECTS)
        # 二次防线：若原标题仅包含 HDR Vivid 拆词（如 HDR.Vivid）而无独立普通 HDR，禁止回填普通 HDR
        if (
            value == r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"
            and raw_title
            and _HDR_VIVID_TITLE_RE.search(raw_title)
        ):
            stripped_vivid_title = _HDR_VIVID_TITLE_RE.sub(" ", raw_title)
            if not _matches_backfill_source("effect", value, stripped_vivid_title, stripped_vivid_title):
                value = None
        if value and _matches_backfill_source("effect", value, raw_title, raw_content):
            update["effect"] = value
        elif value:
            logger.warning("跳过与源种子标题不自洽的特效回填: %s (title=%s)", value, raw_title)
    if ("web_source" in fields or "include" in fields) and not subscribe.include:
        # 流媒体平台、自定义占位符与制作组按字面匹配；多词时按原始标题词边界先后顺序拼接并去重，
        # 防止单词内部子串命中或制作组在前时顺序倒置导致后续集数无法匹配。
        web_source = _extract_backfill_web_source(meta, torrent) if "web_source" in fields else None
        customization = getattr(meta, "customization", None) if "include" in fields else None
        team = (
            _resolve_backfill_team(
                getattr(meta, "resource_team", None),
                raw_content,
                raw_title=raw_title,
            )
            if "include" in fields
            else None
        )
        content_folded = raw_content.casefold()
        candidate_items: List[Tuple[str, bool]] = []
        if web_source is not None:
            cleaned_web = _clean_backfill_text(web_source)
            if cleaned_web:
                candidate_items.append((cleaned_web, True))
        if customization is not None:
            cleaned_custom = _clean_backfill_text(customization)
            if cleaned_custom:
                if "@" in cleaned_custom and (
                    not content_folded or cleaned_custom.casefold() not in content_folded
                ):
                    for seg in cleaned_custom.split("@"):
                        cleaned_seg = _clean_backfill_text(seg)
                        if cleaned_seg:
                            candidate_items.append((cleaned_seg, False))
                else:
                    candidate_items.append((cleaned_custom, False))
        if team is not None:
            cleaned_team = _clean_backfill_text(team)
            if cleaned_team:
                candidate_items.append((cleaned_team, False))

        filtered_items: List[Tuple[str, bool]] = []
        for cleaned_text, is_web in candidate_items:
            if content_folded and cleaned_text.casefold() not in content_folded:
                continue
            filtered_items.append((cleaned_text, is_web))

        deduped_items = _dedupe_backfill_include_parts(filtered_items, raw_title, raw_content)
        if len(deduped_items) > 1 and content_folded:
            located_title = [
                _find_part_span(raw_title, part, prefer_web_context=is_web) if raw_title else None
                for part, is_web in deduped_items
            ]
            if all(span is not None for span in located_title):
                positions = [span[0] for span in located_title if span is not None]
            else:
                located_content = [
                    _find_part_span(raw_content, part, prefer_web_context=is_web)
                    for part, is_web in deduped_items
                ]
                positions = (
                    [span[0] for span in located_content if span is not None]
                    if all(span is not None for span in located_content)
                    else []
                )
            if len(positions) == len(deduped_items):
                deduped_items = [
                    item
                    for _, item in sorted(
                        zip(positions, deduped_items),
                        key=lambda pair: pair[0],
                    )
                ]
        raw_parts = [part for part, _ in deduped_items]
        escaped_parts = [_BACKFILL_REGEX_META_RE.sub(r"\\\1", part) for part in raw_parts]
        if escaped_parts:
            candidate_include = ".+".join(escaped_parts)
            try:
                validated_include = validate_subscribe_regex_pattern("包含", candidate_include)
            except ValueError:
                logger.warning("跳过自动回填的非法包含正则: %s", candidate_include)
                validated_include = None
            if validated_include and _matches_backfill_source("include", validated_include, raw_title, raw_content):
                update["include"] = validated_include
            elif validated_include:
                logger.warning("跳过与源种子内容不自洽的包含回填: %s (title=%s)", validated_include, raw_title)
    normalized_site_id = _parse_positive_int(getattr(torrent, "site", None) if torrent else None)
    if "sites" in fields and not subscribe.sites and normalized_site_id is not None:
        if not rss_sites:
            update["sites"] = [normalized_site_id]
        else:
            normalized_rss_sites = {
                parsed
                for raw_sid in rss_sites
                if (parsed := _parse_positive_int(raw_sid)) is not None
            }
            if normalized_site_id in normalized_rss_sites:
                update["sites"] = [normalized_site_id]
    return update


def expand_subscribe_runtime_views(subscribes: List[Subscribe]) -> List[Subscribe]:
    """把结构化订阅展开为共享媒体身份、隔离设置和进度的运行工作项。"""
    views: List[Subscribe] = []
    for subscribe in subscribes:
        rules = expand_subscribe_version_rules(subscribe)
        views.extend(build_subscribe_version_view(subscribe, rule) for rule in rules)
        if not subscribe.version_rules:
            views.append(subscribe)
    return views


def normalize_episode_priority(episode_priority: Optional[dict]) -> Dict[str, int]:
    """归一化按集洗版优先级状态。"""
    if not isinstance(episode_priority, dict):
        return {}
    normalized = {}
    for episode, priority in episode_priority.items():
        if episode is None or priority is None:
            continue
        try:
            normalized[str(int(episode))] = int(priority)
        except (TypeError, ValueError):
            continue
    return normalized


def _resolve_start_episode(value: Optional[object], fallback: int = 1) -> int:
    """解析订阅起始集号：显式 0 保留为 E00，仅 None 或无效值回退默认起始集。"""
    if value is None or isinstance(value, bool):
        return fallback
    try:
        parsed = int(value)
    except (TypeError, ValueError):
        return fallback
    return parsed if parsed >= 0 else fallback


def is_full_best_version_enabled(subscribe: Subscribe) -> bool:
    """判断当前订阅是否启用了电视剧全集洗版（仅设 best_version_full=1 自动视同洗版）。"""
    return (
        bool(getattr(subscribe, "best_version_full", 0))
        and getattr(subscribe, "type", None) == MediaType.TV.value
    )


def is_best_version_enabled(subscribe: Subscribe) -> bool:
    """判断当前订阅是否处于洗版模式（含仅设置 best_version_full=1 的电视剧订阅）。"""
    return bool(getattr(subscribe, "best_version", 0)) or is_full_best_version_enabled(subscribe)


def resolve_season_total_episode(season_episodes: Optional[List[int]]) -> int:
    """
    根据季集号列表计算订阅总集数口径。

    当季集号自身包含 E00（如 ``[0, 1, ..., 12]``）且存在正片集号时，返回最大集号（12）
    以与 ``range(start_episode, total_episode + 1)`` 保持一致，避免多出不存在的末集；
    其余常规季（``[1..12]``）与累计集号季（``[13..24]``）返回集数个数 ``len(season_episodes)``。
    """
    if not season_episodes:
        return 0
    valid_eps = sorted({
        int(ep)
        for ep in season_episodes
        if ep is not None and not isinstance(ep, bool) and str(ep).lstrip("-").isdigit()
    })
    if not valid_eps:
        return len(season_episodes)
    if 0 in valid_eps and valid_eps[-1] > 0:
        return valid_eps[-1]
    return len(valid_eps)


def get_best_version_target_episodes(
    subscribe: Subscribe,
    total_episode: Optional[int] = None,
    season_episodes: Optional[List[int]] = None,
) -> List[int]:
    """获取洗版订阅目标剧集范围（支持 start_episode=0 的 E00 特别篇与累计集号剧集）。"""
    if subscribe.type != MediaType.TV.value:
        return []
    raw_season_episodes = (
        season_episodes
        if season_episodes is not None
        else getattr(subscribe, "_season_episodes", None)
    )
    valid_season_eps = sorted({
        int(ep)
        for ep in (raw_season_episodes or [])
        if ep is not None and not isinstance(ep, bool) and str(ep).lstrip("-").isdigit()
    })
    eff_total = total_episode if total_episode is not None else (subscribe.total_episode or 0)
    raw_start = getattr(subscribe, "start_episode", None)
    has_explicit_start = (
        raw_start is not None
        and not isinstance(raw_start, bool)
        and str(raw_start).strip() != ""
    )
    if valid_season_eps:
        season_min = valid_season_eps[0]
        season_max = valid_season_eps[-1]
        if has_explicit_start:
            start_episode = _resolve_start_episode(raw_start)
        elif season_min > 1:
            start_episode = season_min
        else:
            start_episode = 1
        if season_min > 1:
            if getattr(subscribe, "manual_total_episode", 0) and eff_total >= season_min:
                end_episode = eff_total
            elif eff_total > 0:
                end_episode = season_min + eff_total - 1
            else:
                end_episode = season_max
        else:
            if eff_total > 0:
                if (
                    0 in valid_season_eps
                    and not getattr(subscribe, "manual_total_episode", 0)
                    and eff_total == len(valid_season_eps)
                    and season_max == eff_total - 1
                ):
                    end_episode = season_max
                else:
                    end_episode = eff_total
            else:
                end_episode = season_max
        if end_episode < start_episode or (eff_total <= 0 and not valid_season_eps):
            return []
        return list(range(start_episode, end_episode + 1))

    start_episode = _resolve_start_episode(raw_start)
    if eff_total <= 0 or eff_total < start_episode:
        return []
    return list(range(start_episode, eff_total + 1))


def get_episode_priority(
    subscribe: Subscribe,
    total_episode: Optional[int] = None,
) -> Dict[str, int]:
    """获取订阅按集洗版优先级状态。"""
    episode_priority = normalize_episode_priority(subscribe.episode_priority)
    if episode_priority:
        return episode_priority
    if (
        is_best_version_enabled(subscribe)
        and not is_full_best_version_enabled(subscribe)
        and subscribe.type == MediaType.TV.value
        and subscribe.current_priority is not None
    ):
        target_episodes = get_best_version_target_episodes(subscribe, total_episode=total_episode)
        return {
            str(episode): int(subscribe.current_priority)
            for episode in target_episodes
        }
    return {}


def get_downloaded_best_version_episodes(
    subscribe: Subscribe,
    total_episode: Optional[int] = None,
) -> List[int]:
    """
    获取洗版订阅目标范围内已下载到任意版本的剧集。

    分集洗版的完成态要求 priority==100，但订阅目标满足查询有时只需要确认
    目标集是否已下载过任意版本，因此这里按 note 与 episode_priority>0 统计。
    """
    if subscribe.type != MediaType.TV.value:
        return []
    target_list = get_best_version_target_episodes(subscribe, total_episode=total_episode)
    if not target_list:
        return []
    target_episodes = set(target_list)
    downloaded = set()
    for episode in subscribe.note or []:
        try:
            episode_number = int(episode)
        except (TypeError, ValueError):
            continue
        if episode_number in target_episodes:
            downloaded.add(episode_number)
    for episode, priority in get_episode_priority(subscribe, total_episode=total_episode).items():
        if not str(episode).isdigit():
            continue
        try:
            if float(priority) > 0:
                episode_number = int(episode)
                if episode_number in target_episodes:
                    downloaded.add(episode_number)
        except (TypeError, ValueError):
            continue
    return sorted(downloaded)


def get_pending_best_version_episodes_with_priority(
    subscribe: Subscribe,
    episode_priority: Optional[dict] = None,
    total_episode: Optional[int] = None,
) -> List[int]:
    """使用指定按集优先级状态获取当前仍需继续洗版的剧集。"""
    target_episodes = get_best_version_target_episodes(subscribe, total_episode=total_episode)
    if not target_episodes:
        return []
    if episode_priority is None:
        normalized = get_episode_priority(subscribe, total_episode=total_episode)
    else:
        normalized = normalize_episode_priority(episode_priority)
    return [episode for episode in target_episodes if normalized.get(str(episode)) != 100]


def get_version_known_episodes(
    subscribe: Subscribe,
    no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]],
) -> Optional[List[int]]:
    """成功查库时记录明确已满足集号，未知结果沿用上次成功快照。"""
    if no_exists is None:
        return getattr(subscribe, "_known_episodes", None)
    start_episode = _resolve_start_episode(subscribe.start_episode)
    total_episode = subscribe.total_episode or 0
    if total_episode <= 0 or total_episode < start_episode:
        return []
    target = set(range(start_episode, total_episode + 1))
    left_seasons = next(
        (no_exists[key] for key in _subscribe_media_keys(subscribe) if key in no_exists),
        {},
    )
    for season_info in left_seasons.values():
        if season_info.season == subscribe.season:
            # 缺集协议中的空 episodes 表示整季缺失，不能解释为全季已存在。
            missing = set(season_info.episodes) if season_info.episodes else target
            return sorted(target - missing)
    return sorted(target)


def compute_lack_episode(
    subscribe: Subscribe,
    no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
) -> int:
    """
    计算订阅范围内尚未下载到任何版本的集数。

    普通电视剧订阅以媒体库缺失结果为准；调用方没有缺失结果时按空缺失处理，
    避免入口级刷新失败把未知状态写成异常。洗版电视剧订阅按 note 与
    episode_priority>0 判断是否已有任意版本落点，priority<100 仍表示已下载过任意版本。
    单版本普通订阅使用本轮成功查库或上次成功快照，其余版本按自身下载事实统计。
    """
    if subscribe.type != MediaType.TV.value:
        return 0

    best_version_active = is_best_version_enabled(subscribe)
    if getattr(subscribe, "_version_rule_id", None) and not best_version_active:
        version_total = subscribe.total_episode or 0
        version_start = _resolve_start_episode(subscribe.start_episode)
        if version_total <= 0 or version_total < version_start:
            return 0
        version_target = set(range(version_start, version_total + 1))
        version_downloaded = set()
        known = get_version_known_episodes(subscribe, no_exists) if _version_uses_library(subscribe) else []
        for episode in list(subscribe.note or []) + list(known or []):
            try:
                episode_number = int(episode)
            except (TypeError, ValueError):
                continue
            if episode_number in version_target:
                version_downloaded.add(episode_number)
        return len(version_target - version_downloaded)

    if not best_version_active:
        no_exists = no_exists or {}
        left_seasons = next(
            (
                no_exists.get(media_key)
                for media_key in _subscribe_media_keys(subscribe)
                if no_exists.get(media_key) is not None
            ),
            {},
        )
        for season_info in left_seasons.values():
            if season_info.season != subscribe.season:
                continue
            left_episodes = season_info.episodes
            if not left_episodes:
                return season_info.total_episode or 0
            return len(left_episodes)
        return 0

    total_episode = subscribe.total_episode or 0
    if total_episode <= 0:
        return 0
    target_list = get_best_version_target_episodes(subscribe)
    if not target_list:
        return 0

    target_episodes = set(target_list)
    downloaded: set = set()
    for episode in subscribe.note or []:
        try:
            episode_number = int(episode)
        except (TypeError, ValueError):
            continue
        if episode_number in target_episodes:
            downloaded.add(episode_number)
    for episode, priority in get_episode_priority(subscribe).items():
        try:
            if float(priority) <= 0:
                continue
            episode_number = int(episode)
        except (TypeError, ValueError):
            continue
        if episode_number in target_episodes:
            downloaded.add(episode_number)
    return len(target_episodes - downloaded)


def get_best_version_current_priority(
    subscribe: Subscribe,
    episode_priority: Optional[dict] = None,
) -> int:
    """获取洗版订阅当前优先级状态。"""
    if not is_best_version_enabled(subscribe) or subscribe.type != MediaType.TV.value:
        return subscribe.current_priority or 0
    if is_full_best_version_enabled(subscribe):
        return subscribe.current_priority or 0

    target_episodes = get_best_version_target_episodes(subscribe)
    if not target_episodes:
        return subscribe.current_priority or 0

    if episode_priority is None:
        normalized = get_episode_priority(subscribe)
    else:
        normalized = normalize_episode_priority(episode_priority)
    return min(
        (normalized.get(str(episode), 0) for episode in target_episodes),
        default=0,
    )


def prepare_subscribe_progress_fields(
    subscribe: Subscribe,
    no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
    touch_last_update: Optional[bool] = False,
) -> Dict[str, Any]:
    """
    准备订阅进度持久化字段。

    该方法只返回待写字段，不主动写库。no_exists={} 表示当前缺失结果为空；
    版本视图的 no_exists=None 表示未知，不能据此判定完成。
    洗版电视剧按 note 与 episode_priority 计算未下载过任何版本的目标集数量。
    """
    update_data: Dict[str, Any] = {}
    if subscribe.type == MediaType.TV.value:
        update_data["lack_episode"] = compute_lack_episode(subscribe, no_exists=no_exists)
        if is_best_version_enabled(subscribe) and not is_full_best_version_enabled(subscribe):
            update_data["current_priority"] = get_best_version_current_priority(subscribe)
    if update_data and touch_last_update:
        update_data["last_update"] = datetime.now().strftime("%Y-%m-%d %H:%M:%S")
    return update_data


def prepare_best_version_total_change_fields(
    subscribe: Subscribe,
    total_episode: int,
    old_total_episode: int,
) -> Dict[str, Any]:
    """
    准备洗版电视剧总集数变化后需要写库的字段。

    总集数变化会改变目标范围，按集优先级只保留新范围内的目标集，避免范围外
    旧状态继续参与完成集、缺失集和当前优先级计算。
    """
    update_data: Dict[str, Any] = {"total_episode": total_episode}
    target_episodes = set(
        get_best_version_target_episodes(subscribe, total_episode=total_episode)
    )
    episode_priority = get_episode_priority(subscribe, total_episode=old_total_episode)
    filtered_priority = {
        str(episode): priority
        for episode, priority in episode_priority.items()
        if int(episode) in target_episodes
    }
    subscribe.total_episode = total_episode
    subscribe.episode_priority = filtered_priority
    if is_full_best_version_enabled(subscribe):
        current_priority = 0 if total_episode > old_total_episode else subscribe.current_priority
    else:
        current_priority = (
            0
            if not target_episodes
            else get_best_version_current_priority(subscribe, episode_priority=filtered_priority)
        )
    subscribe.current_priority = current_priority
    update_data["episode_priority"] = filtered_priority
    update_data["current_priority"] = current_priority
    update_data.update(prepare_subscribe_progress_fields(subscribe=subscribe, no_exists={}))
    return update_data


def prepare_total_episode_change_fields(
    subscribe: Subscribe,
    total_episode: int,
    old_total_episode: int,
) -> Dict[str, Any]:
    """准备已有订阅总集数持久化字段，并同步内存对象上的总集数快照。"""
    if is_best_version_enabled(subscribe) and subscribe.type == MediaType.TV.value:
        return prepare_best_version_total_change_fields(
            subscribe=subscribe,
            total_episode=total_episode,
            old_total_episode=old_total_episode,
        )

    subscribe.total_episode = total_episode
    return {
        "total_episode": total_episode,
        "lack_episode": max(
            (subscribe.lack_episode or 0) + (total_episode - old_total_episode),
            0,
        ),
    }


def is_best_version_complete(subscribe: Subscribe) -> bool:
    """判断洗版订阅是否已完成。"""
    if not is_best_version_enabled(subscribe):
        return False
    if subscribe.type != MediaType.TV.value:
        return subscribe.current_priority == 100
    if is_full_best_version_enabled(subscribe):
        return subscribe.current_priority == 100

    target_episodes = get_best_version_target_episodes(subscribe)
    if not target_episodes:
        return False

    episode_priority = get_episode_priority(subscribe)
    return all(episode_priority.get(str(episode)) == 100 for episode in target_episodes)


def is_subscribe_complete(subscribe: Subscribe) -> bool:
    """返回普通订阅或洗版订阅的当前完成事实；电视剧总集数为 0 或缺失时禁止误判完成。"""
    if is_best_version_enabled(subscribe):
        return is_best_version_complete(subscribe)
    if subscribe.type == MediaType.MOVIE.value:
        return bool(subscribe.note)
    if subscribe.type == MediaType.TV.value:
        total_episode = getattr(subscribe, "total_episode", None) or 0
        if total_episode <= 0:
            return False
        return subscribe.lack_episode == 0
    return False


def get_best_version_completed_episodes(subscribe: Subscribe) -> List[int]:
    """获取已完成洗版的剧集。"""
    episode_priority = get_episode_priority(subscribe)
    target_episodes = set(get_best_version_target_episodes(subscribe))
    return sorted(
        int(episode)
        for episode, priority in episode_priority.items()
        if str(episode).isdigit() and int(episode) in target_episodes and priority == 100
    )


def get_best_version_interested_episodes(
    subscribe: Subscribe,
    context: Context,
    priority: Optional[int],
) -> List[int]:
    """获取当前资源中仍值得继续洗版的剧集。"""
    if subscribe.type != MediaType.TV.value:
        return []
    target_episodes = set(get_best_version_target_episodes(subscribe))
    if not target_episodes:
        return []
    try:
        effective_priority = int(priority) if priority is not None else 0
    except (TypeError, ValueError):
        effective_priority = 0

    selected_episodes = getattr(context, "selected_episodes", None)
    if selected_episodes is None:
        selected_episodes = context.meta_info.episode_list if context.meta_info else []
    episode_priority = get_episode_priority(subscribe)
    if not selected_episodes:
        return sorted([
            episode
            for episode in target_episodes
            if episode_priority.get(str(episode)) is None or effective_priority > episode_priority.get(str(episode))
        ])

    interested = []
    for episode in selected_episodes:
        try:
            episode_num = int(episode)
        except (TypeError, ValueError):
            continue
        if episode_num not in target_episodes:
            continue
        current_priority = episode_priority.get(str(episode_num))
        if current_priority is None or effective_priority > current_priority:
            interested.append(episode_num)
    return sorted(set(interested))


def prepare_best_version_tv_candidate(
    subscribe: Subscribe,
    context: Context,
    priority: int,
) -> bool:
    """
    校验电视剧洗版候选，并为分集模式设置允许下载的剧集范围。

    全集模式按当前准入基线筛选；分集模式设置能严格提升质量的目标集范围。
    """
    if is_full_best_version_enabled(subscribe):
        try:
            if subscribe.current_priority is None:
                return True
            return int(priority or 0) > int(subscribe.current_priority)
        except (TypeError, ValueError):
            return False

    interested_episodes = get_best_version_interested_episodes(
        subscribe=subscribe,
        context=context,
        priority=priority,
    )
    if not interested_episodes:
        return False
    context.allowed_episodes = set(interested_episodes)
    return True


def is_full_season_resource(meta: MetaBase, subscribe: Subscribe) -> bool:
    """判断候选资源是否覆盖订阅目标全集范围。"""
    season_list = meta.season_list or [1]
    if len(season_list) != 1:
        return False
    if subscribe.season is not None and season_list[0] != subscribe.season:
        return False

    episodes = meta.episode_list
    if not episodes:
        # 资源未标出单集时按整季包处理，后续下载前仍会解析种子文件确认完整性。
        return True

    target_episodes = set(get_best_version_target_episodes(subscribe))
    if not target_episodes:
        return False
    return target_episodes.issubset(set(episodes))


def is_full_season_best_version_resource(meta: MetaBase, subscribe: Subscribe) -> bool:
    """判断候选资源是否符合全集洗版资源约束。"""
    if not is_full_best_version_enabled(subscribe):
        return True
    return is_full_season_resource(meta=meta, subscribe=subscribe)


def should_prefer_full_pack_for_episode_best_version(
    subscribe: Subscribe,
    priority: int,
) -> bool:
    """
    判断分集洗版是否应优先下载整包。

    整包优先级必须严格高于每个目标集；否则交回按集路径，只下载能提升质量的集。
    """
    if subscribe.type != MediaType.TV.value or is_full_best_version_enabled(subscribe):
        return False
    target_episodes = get_best_version_target_episodes(subscribe)
    if not target_episodes:
        return False
    try:
        resource_priority = int(priority or 0)
    except (TypeError, ValueError):
        resource_priority = 0

    episode_priority = get_episode_priority(subscribe)
    return all(
        resource_priority > episode_priority.get(str(episode), 0)
        for episode in target_episodes
    )


def build_full_pack_first_no_exists(
    subscribe: Subscribe,
    mediakey: Union[int, str],
) -> Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
    """构造分集洗版优先全集时使用的整季缺失范围。"""
    if (
        not is_best_version_enabled(subscribe)
        or is_full_best_version_enabled(subscribe)
        or subscribe.type != MediaType.TV.value
    ):
        return None
    target_episodes = get_best_version_target_episodes(subscribe)
    if not target_episodes:
        return None
    return {
        mediakey: {
            subscribe.season: schemas.NotExistMediaInfo(
                season=subscribe.season,
                episodes=[],
                total_episode=subscribe.total_episode,
                start_episode=_resolve_start_episode(subscribe.start_episode),
                require_complete_coverage=True,
            )
        }
    }


def is_episode_range_covered(meta: MetaBase, subscribe: Subscribe) -> bool:
    """判断种子是否覆盖当前仍需洗版的剧集范围。"""
    episodes = meta.episode_list
    if not episodes:
        # 没有剧集信息，表示该种子为合集
        return True
    pending_episodes = get_pending_best_version_episodes_with_priority(subscribe)
    if not pending_episodes:
        return True
    return bool(set(episodes).intersection(set(pending_episodes)))


def resolve_effective_total_episode(subscribe: Subscribe, mediainfo: MediaInfo) -> int:
    """
    只读计算完成前有效总集数，不触发事件、不写回订阅。

    仅使用当前 mediainfo 中更大的季集数作为临时目标范围，避免旧 total 造成误判。
    """
    current_total = max(subscribe.total_episode or 0, 0)
    if subscribe.type != MediaType.TV.value:
        return current_total
    if subscribe.manual_total_episode:
        return current_total
    if subscribe.season is None:
        return current_total
    media_total = resolve_season_total_episode(
        (mediainfo.seasons or {}).get(subscribe.season) or []
    )
    if media_total > current_total:
        return media_total
    return current_total


def calculate_subscribe_no_exists(
    subscribe_name: str,
    no_exists: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
    mediakey: Union[str, int],
    begin_season: Optional[int],
    total_episode: Optional[int],
    start_episode: Optional[int],
    downloaded_episodes: Optional[List[int]] = None,
    season_episodes: Optional[List[int]] = None,
) -> Tuple[bool, Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
    """
    根据订阅开始集数、总集数与已下载集数裁剪当前订阅的缺失集数映射。

    支持累计集号剧集（如 S02 为 E13-E24、total_episode=12）与 E00 特别篇（start_episode=0），
    明确区分季总集数（count）与季末集号（end_episode）。

    :param subscribe_name: 订阅名称
    :param no_exists: 缺失季集列表
    :param mediakey: 媒体标识符
    :param begin_season: 开始季
    :param total_episode: 订阅设定总集数
    :param start_episode: 订阅设定开始集数
    :param downloaded_episodes: 已下载集数
    :param season_episodes: 可选媒体元数据中该季的真实集号列表
    :return: (是否已全部满足, 更新后的缺失映射)
    """
    if not no_exists or not no_exists.get(mediakey):
        return False, no_exists
    no_exists_item = no_exists.get(mediakey)
    valid_season_eps = sorted({
        int(ep)
        for ep in (season_episodes or [])
        if ep is not None and not isinstance(ep, bool) and str(ep).lstrip("-").isdigit()
    })
    season_min = valid_season_eps[0] if valid_season_eps else None
    season_max = valid_season_eps[-1] if valid_season_eps else None

    def _resolve_effective_end(
        *,
        effective_total_val: Optional[int],
        season_total_val: Optional[int],
        original_start_val: int,
        missing_list: List[int],
    ) -> Optional[int]:
        if valid_season_eps and season_min is not None and season_max is not None:
            if season_min > 1:
                if effective_total_val is not None:
                    return season_min + effective_total_val - 1
                return season_max
            if (
                0 in valid_season_eps
                and effective_total_val is not None
                and effective_total_val == len(valid_season_eps)
                and season_max == effective_total_val - 1
            ):
                return season_max
            return effective_total_val if effective_total_val is not None else season_max
        if effective_total_val is None:
            return None
        if not missing_list:
            # 整季缺失：当季首集号 > 1 时表示累计集号季，末集号为 original_start + count - 1
            if original_start_val > 1:
                return original_start_val + effective_total_val - 1
            return effective_total_val
        max_missing = max(missing_list)
        # 部分缺失：若缺失列表最大集号超过元数据季集数，则属于累计集号季
        if season_total_val is not None and max_missing > season_total_val:
            if total_episode is not None and total_episode != season_total_val:
                if total_episode >= min(missing_list):
                    return max(max_missing, total_episode)
                return max_missing + (total_episode - season_total_val)
            return max_missing
        return effective_total_val

    if total_episode or start_episode is not None:
        logger.info(f"订阅 {subscribe_name} 设定的开始集数：{start_episode}、总集数：{total_episode}")
        no_exist_season = no_exists_item.get(begin_season) if begin_season is not None else None
        if no_exist_season:
            episode_list = no_exist_season.episodes
            total = no_exist_season.total_episode
            start = no_exist_season.start_episode

            if not episode_list:
                # 整季缺失
                original_start = start if start is not None else (season_min if season_min is not None and season_min > 1 else 1)
                effective_start = (
                    start_episode
                    if start_episode is not None
                    else original_start
                )
                effective_total = total_episode or total
                effective_end = _resolve_effective_end(
                    effective_total_val=effective_total,
                    season_total_val=total,
                    original_start_val=original_start,
                    missing_list=[],
                )
                if effective_end is not None and effective_start > effective_end:
                    logger.warning(
                        f"订阅 {subscribe_name} 开始集数({effective_start})大于总集数({effective_end})，跳过完成判定"
                    )
                    return False, {}
                # 空集列表会被下载链解释为整季下载；当订阅开始集裁掉或扩展季初范围（含 E00）时，转成显式集数。
                if effective_end is not None and effective_end >= effective_start and effective_start != original_start:
                    episodes = list(range(effective_start, effective_end + 1))
                    if not episodes:
                        logger.warning(
                            f"订阅 {subscribe_name} 目标集数范围为空(start={effective_start}, end={effective_end})，跳过完成判定"
                        )
                        return False, {}
                else:
                    episodes = []
                start_episode = effective_start
                total_episode = effective_total
            else:
                # 部分缺失
                if start_episode is None and not total_episode:
                    return False, no_exists
                effective_start = (
                    start_episode
                    if start_episode is not None
                    else (start if start is not None else 1)
                )
                effective_total = total_episode or total
                effective_end = _resolve_effective_end(
                    effective_total_val=effective_total,
                    season_total_val=total,
                    original_start_val=start if start is not None else 1,
                    missing_list=list(episode_list),
                )
                if effective_end is None:
                    episodes = sorted(ep for ep in episode_list if ep >= effective_start)
                elif effective_start > effective_end:
                    logger.warning(
                        f"订阅 {subscribe_name} 开始集数({effective_start})大于总集数({effective_end})，跳过完成判定"
                    )
                    return False, {}
                else:
                    range_start = (
                        0
                        if (start_episode == 0 and 0 in episode_list)
                        else max(effective_start, start if start is not None else 1)
                    )
                    if range_start > effective_end:
                        logger.warning(
                            f"订阅 {subscribe_name} 有效开始集数({range_start})大于总集数({effective_end})，跳过完成判定"
                        )
                        return False, {}
                    new_episodes = list(range(range_start, effective_end + 1))
                    episodes = sorted(set(episode_list).intersection(set(new_episodes)))
                # 目标范围有效但与缺失列表交集为空时，说明目标集数均已入库
                if not episodes:
                    return True, {}
                start_episode = effective_start
                total_episode = effective_total
            no_exists[mediakey][begin_season] = schemas.NotExistMediaInfo(
                season=begin_season,
                episodes=episodes,
                total_episode=total_episode,
                start_episode=start_episode,
                require_complete_coverage=no_exist_season.require_complete_coverage,
            )

    if downloaded_episodes:
        logger.info(f"订阅 {subscribe_name} 已下载集数：{downloaded_episodes}")
        # 整剧订阅(begin_season=None)或目标季在媒体库中本已无缺失记录时，不凭空重建缺集避免崩溃或误下
        if begin_season is None:
            return False, no_exists
        no_exist_season = no_exists_item.get(begin_season)
        if no_exist_season:
            episode_list = no_exist_season.episodes
            total = no_exist_season.total_episode if no_exist_season.total_episode is not None else total_episode
            start = (
                no_exist_season.start_episode
                if no_exist_season.start_episode is not None
                else (start_episode if start_episode is not None else 1)
            )
            if not episode_list:
                season_end = _resolve_effective_end(
                    effective_total_val=total,
                    season_total_val=total,
                    original_start_val=start,
                    missing_list=[],
                )
                if not total or season_end is None or start > season_end:
                    logger.warning(
                        f"订阅 {subscribe_name} 集数范围无效(start={start}, total={total})，跳过已下载扣减与完成判定"
                    )
                    return False, {}
                episode_list = list(range(start, season_end + 1))
            episodes = sorted(set(episode_list).difference(set(downloaded_episodes)))
            if not episodes:
                return True, {}
            no_exists[mediakey][begin_season] = schemas.NotExistMediaInfo(
                season=begin_season,
                episodes=episodes,
                total_episode=total,
                start_episode=start,
                require_complete_coverage=no_exist_season.require_complete_coverage,
            )
        else:
            return False, no_exists
    logger.info(f"订阅 {subscribe_name} 缺失剧集数更新为：{no_exists}")
    return False, no_exists


def build_subscribe_version_progress(
    subscribe: Subscribe,
    completed: Optional[bool] = None,
) -> dict:
    """从版本运行视图提取只属于该版本的事实快照。"""
    return {
        "state": subscribe.state,
        "last_update": subscribe.last_update,
        "lack_episode": subscribe.lack_episode,
        "total_episode": subscribe.total_episode,
        "episode_group": subscribe.episode_group,
        "note": copy.deepcopy(subscribe.note),
        "known_episodes": copy.deepcopy(getattr(subscribe, "_known_episodes", None))
        if _version_uses_library(subscribe)
        else None,
        "current_priority": subscribe.current_priority,
        "episode_priority": copy.deepcopy(subscribe.episode_priority or {}),
        "decision_summary": copy.deepcopy(getattr(subscribe, "decision_summary", None)),
        "completed": is_subscribe_complete(subscribe) if completed is None else completed,
    }


def build_subscribe_decision_summary(
    subscribe: Subscribe,
    *,
    result: str,
    searched: int = 0,
    matched: int = 0,
    downloaded: int = 0,
    reason: Optional[str] = None,
) -> dict:
    """构建可直接返回给前端的最近一次订阅搜索判定。"""
    if subscribe.type == MediaType.TV.value:
        start = subscribe.start_episode if subscribe.start_episode is not None else 1
        end = subscribe.total_episode or start
        season_num = int(subscribe.season) if subscribe.season is not None else 1
        target = f"S{season_num:02d}E{start:02d}-E{end:02d}"
    else:
        target = subscribe.name
    return {
        "target": target,
        "searched": searched,
        "matched": matched,
        "downloaded": downloaded,
        "result": result,
        "reason": reason,
        "updated_at": datetime.now().strftime("%Y-%m-%d %H:%M:%S"),
    }


def get_states_for_search(state: str) -> str:
    """
    根据给定的状态返回实际需要搜索的状态列表，支持多个状态用逗号分隔。

    :param state: 订阅状态（N-新建、R-订阅中、P-待定、S-暂停）
    :return: 需要查询的状态列表（逗号分隔）
    """
    if state in ["R", "P"]:
        return "R,P"
    return state


def get_subscribe_source_keyword(subscribe: Subscribe) -> str:
    """构造用于订阅来源追踪的关键字字符串（格式：``Subscribe|{...}``）。"""
    source_keyword = {
        "id": subscribe.id,
        "name": subscribe.name,
        "year": subscribe.year,
        "type": subscribe.type,
        "season": subscribe.season,
        "episode_group": subscribe.episode_group,
        "tmdbid": subscribe.tmdbid,
        "imdbid": subscribe.imdbid,
        "tvdbid": subscribe.tvdbid,
        "doubanid": subscribe.doubanid,
        "bangumiid": subscribe.bangumiid,
        "anilistid": subscribe.anilistid,
        "media_source": subscribe.media_source,
        "media_id": subscribe.media_id,
    }
    return f"Subscribe|{json.dumps(source_keyword, ensure_ascii=False)}"


def parse_subscribe_source_keyword(source_keyword_str: str) -> Optional[dict]:
    """解析订阅来源关键字字符串，格式非法时返回 None。"""
    if not source_keyword_str or not source_keyword_str.startswith("Subscribe|"):
        return None
    try:
        json_part = source_keyword_str.split("|", 1)[1]
        return json.loads(json_part)
    except (IndexError, json.JSONDecodeError, TypeError) as err:
        logger.error(f"解析订阅来源关键字失败: {err}")
        return None


def filter_subscribes_by_scope(
    subscribes: List[Subscribe],
    *,
    season: Optional[int] = None,
    mtype: Optional[str] = None,
    episode_group: Optional[str] = None,
) -> List[Subscribe]:
    """
    按媒体类型、季号与可选剧集组隔离候选订阅。

    ``episode_group`` 采用三态语义：``None``（省略）兼容旧调用不限制剧集组；
    空串/纯空白仅匹配默认剧集组（``None`` 或 ``""``）；非空串精准匹配对应剧集组。
    """
    resolved_mtype = normalize_subscribe_media_type(mtype)
    filtered = list(subscribes or [])
    if resolved_mtype:
        filtered = [
            subscribe
            for subscribe in filtered
            if getattr(subscribe, "type", None) == resolved_mtype
        ]
    if season is not None:
        filtered = [
            subscribe
            for subscribe in filtered
            if getattr(subscribe, "season", None) == season
        ]
    elif resolved_mtype != MediaType.TV.value:
        filtered = [
            subscribe
            for subscribe in filtered
            if getattr(subscribe, "season", None) is None
        ]
    if episode_group is not None:
        target_group = _normalize_optional_text(episode_group)
        filtered = [
            subscribe
            for subscribe in filtered
            if _normalize_optional_text(getattr(subscribe, "episode_group", None)) == target_group
        ]
    return filtered


def split_non_tmdb_title_and_season(
    name: Optional[str],
    season: Optional[int],
    *,
    doubanid: Optional[str] = None,
    bangumiid: Optional[int] = None,
    anilistid: Optional[int] = None,
    media_source: Optional[str] = None,
) -> Tuple[Optional[str], Optional[int]]:
    """非 TMDB 来源的标题可能自带季标记，统一在入库前拆出纯标题与季号；MetaInfo 清空短片名时回退原标题。"""
    if (
        doubanid
        or bangumiid
        or anilistid
        or normalize_media_source(media_source) not in (None, "themoviedb")
    ):
        if not name:
            return name, season
        meta = MetaInfo(name)
        resolved_name = _normalize_optional_text(meta.name) or _normalize_optional_text(name) or name
        resolved_season = meta.begin_season if season is None else season
        return resolved_name, resolved_season
    return name, season


def migrate_legacy_progress_to_first_version(
    subscribe: Subscribe,
    version_rules: List[dict],
) -> Optional[dict]:
    """旧单订阅首次升级为多版本时，将父行既有运行事实迁移到首个版本进度中。"""
    if getattr(subscribe, "version_rules", None) or not version_rules:
        return None
    has_legacy_progress = (
        bool(getattr(subscribe, "note", None))
        or bool(getattr(subscribe, "episode_priority", None))
        or getattr(subscribe, "current_priority", None) is not None
        or (
            getattr(subscribe, "type", None) == MediaType.TV.value
            and bool(getattr(subscribe, "total_episode", None))
            and getattr(subscribe, "lack_episode", None) is not None
            and subscribe.lack_episode < subscribe.total_episode
        )
    )
    if not has_legacy_progress:
        return None
    first_rule = next(
        (rule for rule in version_rules if isinstance(rule, dict) and rule.get("enabled", True)),
        next((rule for rule in version_rules if isinstance(rule, dict)), None),
    )
    if not first_rule or not first_rule.get("id"):
        return None
    first_rule_id = str(first_rule["id"])
    existing_progress = copy.deepcopy(getattr(subscribe, "version_progress", None) or {})
    if first_rule_id in existing_progress:
        return None
    first_settings = first_rule.get("settings") if isinstance(first_rule.get("settings"), dict) else {}
    migrated_entry: dict = {
        "state": getattr(subscribe, "state", None),
        "last_update": getattr(subscribe, "last_update", None),
        "lack_episode": getattr(subscribe, "lack_episode", None),
        "total_episode": first_settings.get("total_episode") or getattr(subscribe, "total_episode", None),
        "episode_group": _normalize_optional_text(
            first_settings.get("episode_group") or getattr(subscribe, "episode_group", None)
        ),
        "note": copy.deepcopy(getattr(subscribe, "note", None))
        if getattr(subscribe, "note", None) is not None
        else [],
        "current_priority": getattr(subscribe, "current_priority", None),
        "episode_priority": copy.deepcopy(getattr(subscribe, "episode_priority", None) or {}),
        "completed": False,
    }
    decision_summary = getattr(subscribe, "decision_summary", None)
    if decision_summary is not None:
        migrated_entry["decision_summary"] = copy.deepcopy(decision_summary)
    existing_progress[first_rule_id] = migrated_entry
    return existing_progress


def _sync_decision_summary_target_range(
    summary: Any,
    subscribe_like: Any,
) -> Tuple[Any, bool]:
    """当订阅起止集数变更后，同步刷新既有决策摘要中的 SxxEaa-Ebb 目标区间文本。"""
    if not isinstance(summary, dict):
        return summary, False
    if getattr(subscribe_like, "type", None) != MediaType.TV.value:
        return summary, False
    target = summary.get("target")
    if not isinstance(target, str) or not re.match(r"^S\d{2}E\d{2}-E\d{2}$", target.strip()):
        return summary, False
    start = _resolve_start_episode(getattr(subscribe_like, "start_episode", None))
    end = getattr(subscribe_like, "total_episode", None) or start
    new_target = f"S{int(getattr(subscribe_like, 'season', None) or 1):02d}E{start:02d}-E{end:02d}"
    if new_target == target:
        return summary, False
    updated = copy.deepcopy(summary)
    updated["target"] = new_target
    return updated, True


def _reconcile_version_progress_on_update(
    subscribe: Subscribe,
    new_rules: List[dict],
    parent_updates: Optional[dict] = None,
) -> Optional[dict]:
    """
    更新 version_rules 或父级继承字段时同步清理已删除版本的孤儿进度键，并在版本总集数、起始集、
    剧集组或洗版模式变更时刷新对应版本进度条目，避免旧快照或旧父值压死新配置。
    """
    existing_progress = getattr(subscribe, "version_progress", None)
    if not isinstance(existing_progress, dict) or not existing_progress:
        return None
    if not new_rules:
        return {}

    old_rules_by_id = {
        str(rule.get("id")): rule
        for rule in (getattr(subscribe, "version_rules", None) or [])
        if isinstance(rule, dict) and rule.get("id") is not None
    }
    valid_rule_ids = {
        str(rule.get("id"))
        for rule in new_rules
        if isinstance(rule, dict) and rule.get("id") is not None
    }
    reconciled = {
        str(rule_id): copy.deepcopy(entry)
        for rule_id, entry in existing_progress.items()
        if str(rule_id) in valid_rule_ids
    }
    changed = set(reconciled.keys()) != {str(k) for k in existing_progress.keys()}

    parent_snapshot = copy.copy(subscribe)
    if isinstance(parent_updates, dict):
        for parent_key in (
            "start_episode",
            "total_episode",
            "episode_group",
            "skip_library_check",
            "best_version",
            "best_version_full",
        ):
            if parent_key in parent_updates:
                setattr(parent_snapshot, parent_key, parent_updates[parent_key])
    parent_snapshot.version_rules = new_rules
    parent_snapshot.version_progress = reconciled

    for rule in new_rules:
        if not isinstance(rule, dict) or rule.get("id") is None:
            continue
        rule_id = str(rule.get("id"))
        entry = reconciled.get(rule_id)
        if not isinstance(entry, dict):
            continue
        new_settings = rule.get("settings") if isinstance(rule.get("settings"), dict) else {}
        old_rule = old_rules_by_id.get(rule_id) or {}
        old_settings = old_rule.get("settings") if isinstance(old_rule.get("settings"), dict) else {}

        entry_changed = False
        new_total = new_settings.get("total_episode")
        old_rule_total = old_settings.get("total_episode")
        old_entry_total = entry.get("total_episode") or getattr(subscribe, "total_episode", None) or 0
        if (
            new_total is not None
            and not isinstance(new_total, bool)
            and int(new_total) > 0
            and (int(new_total) != (int(old_rule_total) if old_rule_total else 0) or int(new_total) != int(old_entry_total))
        ):
            new_total_int = int(new_total)
            entry["total_episode"] = new_total_int
            entry_changed = True
            if new_total_int > int(old_entry_total):
                if new_settings.get("best_version_full") or (
                    new_settings.get("best_version_full") is None and getattr(parent_snapshot, "best_version_full", 0)
                ):
                    entry["current_priority"] = 0

        new_group = _normalize_optional_text(
            new_settings.get("episode_group")
            if "episode_group" in new_settings
            else getattr(parent_snapshot, "episode_group", None)
        )
        old_entry_group = _normalize_optional_text(entry.get("episode_group"))
        if "episode_group" in entry and new_group != old_entry_group:
            entry["episode_group"] = new_group
            entry["known_episodes"] = None
            entry_changed = True

        for tracked_key in ("start_episode", "best_version", "best_version_full", "skip_library_check"):
            old_effective = (
                old_settings.get(tracked_key)
                if old_settings.get(tracked_key) is not None
                else getattr(subscribe, tracked_key, None)
            )
            new_effective = (
                new_settings.get(tracked_key)
                if new_settings.get(tracked_key) is not None
                else getattr(parent_snapshot, tracked_key, None)
            )
            if new_settings.get(tracked_key) != old_settings.get(tracked_key) or new_effective != old_effective:
                entry_changed = True

        if entry_changed:
            changed = True
            view = build_subscribe_version_view(parent_snapshot, rule)
            if new_total is not None and not isinstance(new_total, bool) and int(new_total) > 0:
                view.total_episode = int(new_total)
            if is_best_version_enabled(view) and view.type == MediaType.TV.value:
                target_set = set(get_best_version_target_episodes(view))
                if isinstance(entry.get("episode_priority"), dict):
                    filtered_priority = {
                        str(ep): prio
                        for ep, prio in entry["episode_priority"].items()
                        if str(ep).isdigit() and int(ep) in target_set
                    }
                    entry["episode_priority"] = filtered_priority
                    view.episode_priority = filtered_priority
                if not is_full_best_version_enabled(view):
                    entry["current_priority"] = get_best_version_current_priority(view)
                    view.current_priority = entry["current_priority"]
            if view.type == MediaType.TV.value:
                entry["lack_episode"] = compute_lack_episode(view, no_exists=None)
                view.lack_episode = entry["lack_episode"]
                synced_ds, ds_changed = _sync_decision_summary_target_range(
                    entry.get("decision_summary"), view
                )
                if ds_changed:
                    entry["decision_summary"] = synced_ds
            entry["completed"] = is_subscribe_complete(view)

    return reconciled if changed else None


def prepare_update_subscribe_fields(
    subscribe: Subscribe,
    subscribe_in: Any,
    subscribe_dict: dict,
) -> dict:
    """
    结合原订阅快照和更新入参计算完整落库字段（含版本模式同步、首次升级进度迁移、
    版本规则变更后的进度对账与孤儿键清理、总集数变化后的缺失集与人工总集数标记派生、以及原归属用户保留）。
    """
    payload = dict(subscribe_dict)
    fields_set = getattr(subscribe_in, "model_fields_set", set()) or set()
    _parent_version_inherited_fields = {
        "start_episode",
        "total_episode",
        "episode_group",
        "skip_library_check",
        "best_version",
        "best_version_full",
    }
    if "version_rules" in fields_set:
        new_rules = payload.get("version_rules") or []
        payload["version_mode"] = "all" if subscribe_in.version_rules else "any"
        migrated_progress = migrate_legacy_progress_to_first_version(
            subscribe, new_rules
        )
        if migrated_progress is not None:
            payload["version_progress"] = migrated_progress
        else:
            reconciled_progress = _reconcile_version_progress_on_update(
                subscribe, new_rules, parent_updates=payload
            )
            if reconciled_progress is not None:
                payload["version_progress"] = reconciled_progress
    elif getattr(subscribe, "version_rules", None) and (fields_set & _parent_version_inherited_fields):
        reconciled_progress = _reconcile_version_progress_on_update(
            subscribe,
            list(getattr(subscribe, "version_rules", None) or []),
            parent_updates=payload,
        )
        if reconciled_progress is not None:
            payload["version_progress"] = reconciled_progress
    payload["username"] = subscribe.username
    has_version_rules = bool(
        payload.get("version_rules")
        if "version_rules" in fields_set
        else getattr(subscribe, "version_rules", None)
    )
    if "total_episode" in fields_set:
        # 仅当调用方显式提交 total_episode 且相对原值发生变化时维护人工总集数标记
        if subscribe_in.total_episode != subscribe.total_episode:
            payload["manual_total_episode"] = 0 if subscribe_in.total_episode is None else 1

    if (
        not has_version_rules
        and getattr(subscribe, "type", None) == MediaType.TV.value
        and (fields_set & {"total_episode", "start_episode", "best_version", "best_version_full"})
    ):
        old_total = subscribe.total_episode or 0
        old_start = _resolve_start_episode(getattr(subscribe, "start_episode", None))
        candidate = copy.copy(subscribe)
        for key in ("total_episode", "start_episode", "best_version", "best_version_full"):
            if key in payload:
                setattr(candidate, key, payload[key])
        new_total = candidate.total_episode or 0
        new_start = _resolve_start_episode(getattr(candidate, "start_episode", None))

        if new_start != old_start or new_total != old_total:
            synced_ds, ds_changed = _sync_decision_summary_target_range(
                getattr(subscribe, "decision_summary", None), candidate
            )
            if ds_changed:
                payload["decision_summary"] = synced_ds

        if new_total > 0:
            if is_best_version_enabled(candidate):
                reconciled = prepare_best_version_total_change_fields(
                    candidate,
                    total_episode=new_total,
                    old_total_episode=old_total,
                )
                for key in ("episode_priority", "current_priority", "lack_episode"):
                    if key in reconciled:
                        payload[key] = reconciled[key]
            else:
                old_target_count = (
                    max(old_total - old_start + 1, 0)
                    if old_total > 0 and old_total >= old_start
                    else 0
                )
                new_target_count = (
                    max(new_total - new_start + 1, 0)
                    if new_total >= new_start
                    else 0
                )
                if "total_episode" in fields_set and new_total != old_total:
                    changed = prepare_total_episode_change_fields(
                        candidate,
                        total_episode=new_total,
                        old_total_episode=old_total,
                    )
                    reconciled_lack = changed.get("lack_episode", 0)
                    if "start_episode" in fields_set and new_start != old_start:
                        reconciled_lack = max(reconciled_lack + (old_start - new_start), 0)
                    payload["lack_episode"] = min(max(reconciled_lack, 0), new_target_count)
                elif "start_episode" in fields_set and new_start != old_start:
                    old_lack = subscribe.lack_episode or 0
                    reconciled_lack = max(old_lack + (new_target_count - old_target_count), 0)
                    payload["lack_episode"] = min(reconciled_lack, new_target_count)
                elif "best_version" in fields_set or "best_version_full" in fields_set:
                    old_lack = subscribe.lack_episode if subscribe.lack_episode is not None else new_target_count
                    payload["lack_episode"] = min(max(old_lack, 0), new_target_count)
    elif "total_episode" in fields_set:
        if subscribe_in.total_episode and subscribe_in.total_episode > (subscribe.total_episode or 0):
            # 扩大目标范围时，新增加的集数尚无下载事实，应同步计入缺失集数。
            payload["lack_episode"] = (subscribe.lack_episode or 0) + (
                subscribe_in.total_episode - (subscribe.total_episode or 0)
            )
    if has_version_rules and ("start_episode" in fields_set or "total_episode" in fields_set):
        parent_candidate = copy.copy(subscribe)
        for key in ("total_episode", "start_episode"):
            if key in payload:
                setattr(parent_candidate, key, payload[key])
        synced_ds, ds_changed = _sync_decision_summary_target_range(
            getattr(subscribe, "decision_summary", None), parent_candidate
        )
        if ds_changed:
            payload["decision_summary"] = synced_ds
    return payload


def build_clear_progress_payload(subscribe: Subscribe) -> dict:
    """构造清空订阅运行事实的更新载荷；保留原 S/P 状态，其余状态恢复为 R。"""
    update_payload: dict = {
        "note": [],
        "lack_episode": subscribe.total_episode,
        "current_priority": None,
        "episode_priority": {},
        "manual_total_episode": 0,
        "version_progress": {},
        "decision_summary": None,
    }
    if subscribe.state not in ("S", "P"):
        update_payload["state"] = "R"
    return update_payload


def parse_seerr_subscribe_requests(
    req_json: Any,
    username: str,
) -> Tuple[bool, Optional[str], List[dict]]:
    """
    解析 OverSeerr / JellySeerr Webhook 通知报文，产出待派发的订阅参数列表。

    :param req_json: Webhook JSON 载荷
    :param username: 订阅归属用户名
    :return: (是否有效, 失败原因或 None, 待添加订阅参数字典列表)
    """
    if not isinstance(req_json, dict):
        return False, "请求参数不正确", []
    notification_type = req_json.get("notification_type")
    if notification_type not in ["MEDIA_APPROVED", "MEDIA_AUTO_APPROVED"]:
        return False, "不支持的通知类型", []
    subject = req_json.get("subject")
    if not isinstance(subject, str) or not subject.strip():
        return False, "请求参数不正确", []
    media_payload = req_json.get("media")
    if not isinstance(media_payload, dict):
        return False, "请求参数不正确", []
    raw_media_type = media_payload.get("media_type")
    if not isinstance(raw_media_type, str) or not raw_media_type.strip():
        return False, "请求参数不正确", []
    normalized_media_type = raw_media_type.strip().lower()
    if normalized_media_type == "movie":
        media_type = MediaType.MOVIE
    elif normalized_media_type == "tv":
        media_type = MediaType.TV
    else:
        return False, "请求参数不正确", []

    raw_tmdb_id = media_payload.get("tmdbId")
    if isinstance(raw_tmdb_id, bool) or raw_tmdb_id is None:
        return False, "请求参数不正确", []
    try:
        tmdb_id = int(str(raw_tmdb_id).strip())
    except (TypeError, ValueError):
        return False, "请求参数不正确", []
    if tmdb_id <= 0:
        return False, "请求参数不正确", []

    raw_extra = req_json.get("extra")
    if raw_extra is not None and not isinstance(raw_extra, list):
        return False, "请求参数不正确", []
    if isinstance(raw_extra, list) and any(not isinstance(item, dict) for item in raw_extra):
        return False, "请求参数不正确", []

    if media_type == MediaType.MOVIE:
        return True, None, [
            {
                "mtype": media_type,
                "tmdbid": tmdb_id,
                "title": subject.strip(),
                "year": "",
                # 电影不传季号，避免被误判为剧集（S00）并污染通知标题
                "season": None,
                "username": username,
            }
        ]

    seasons: List[int] = []
    for extra in raw_extra or []:
        if extra.get("name") == "Requested Seasons":
            raw_value = extra.get("value")
            if raw_value is not None and str(raw_value).strip():
                seasons = list(
                    dict.fromkeys(
                        int(part)
                        for part in (str(sea).strip() for sea in str(raw_value).split(","))
                        if part.isdigit()
                    )
                )
            break
    if not seasons:
        return False, "请求参数不正确", []
    tasks = [
        {
            "mtype": media_type,
            "tmdbid": tmdb_id,
            "title": subject.strip(),
            "year": "",
            "season": season,
            "username": username,
        }
        for season in seasons
    ]
    return True, None, tasks


def _parse_history_seasons(seasons_text: Optional[str]) -> set[int]:
    """解析下载历史 seasons 文本（如 ``S01``、``S01-S02``、``S01,S02``）为季号集合。"""
    result: set[int] = set()
    raw = str(seasons_text or "").strip().upper()
    if not raw:
        return result
    for part in raw.split(","):
        token = part.strip()
        if not token:
            continue
        if "-" in token:
            start_s, end_s = token.split("-", 1)
            start_s = start_s.strip().lstrip("S")
            end_s = end_s.strip().lstrip("S")
            if start_s.isdigit() and end_s.isdigit():
                start_n, end_n = int(start_s), int(end_s)
                if start_n <= end_n:
                    result.update(range(start_n, end_n + 1))
        else:
            num_s = token.lstrip("S")
            if num_s.isdigit():
                result.add(int(num_s))
    return result


def download_history_matches_subscribe(
    history: Any,
    subscribe: Subscribe,
    *,
    allow_empty_stub: bool = False,
) -> bool:
    """
    严格校验单条下载历史是否归属目标订阅，拦截 SQLite 主键复用或跨类型同 ID 串台。

    校验顺序：
    1. 媒体类型（电影/电视剧）双方均非空时必须一致；
    2. 双方均具备有效媒体 ID 时，复用多源身份比对 ``_media_identities_match``；
    3. 任一方缺失媒体 ID 时，保守核验标题、年份与季号，拒绝无法证明同作品的记录。
    """
    if history is None or subscribe is None:
        return False

    his_sub_id = getattr(history, "subscribe_id", None)
    sub_id = getattr(subscribe, "id", None)
    if his_sub_id is not None and sub_id is not None and int(his_sub_id) != int(sub_id):
        return False

    sub_type = normalize_subscribe_media_type(getattr(subscribe, "type", None))
    his_type = normalize_subscribe_media_type(getattr(history, "type", None))
    if sub_type and his_type and sub_type != his_type:
        return False

    allowed_groups = {_normalize_optional_text(getattr(subscribe, "episode_group", None))}
    if not getattr(subscribe, "_version_rule_id", None):
        for rule in getattr(subscribe, "version_rules", None) or []:
            if isinstance(rule, dict) and isinstance(rule.get("settings"), dict):
                if "episode_group" in rule["settings"]:
                    allowed_groups.add(_normalize_optional_text(rule["settings"].get("episode_group")))
    his_group = _normalize_optional_text(getattr(history, "episode_group", None))
    if his_group not in allowed_groups:
        return False

    sub_ids = _extract_media_id_map(subscribe)
    his_ids = _extract_media_id_map(history)
    if sub_ids and his_ids:
        return _media_identities_match(subscribe, history)

    his_title = str(getattr(history, "title", None) or "").strip()
    if allow_empty_stub and not his_type and not his_ids and not his_title:
        return True

    sub_name = str(getattr(subscribe, "name", None) or "").strip()
    if not sub_name or not his_title:
        return False

    title_matched = his_title.casefold() == sub_name.casefold()
    if not title_matched:
        his_meta_name = (MetaInfo(his_title).name or "").strip()
        sub_meta_name = (MetaInfo(sub_name).name or "").strip()
        title_matched = bool(
            his_meta_name
            and sub_meta_name
            and his_meta_name.casefold() == sub_meta_name.casefold()
        )
    if not title_matched:
        return False

    sub_year = str(getattr(subscribe, "year", None) or "").strip()
    his_year = str(getattr(history, "year", None) or "").strip()
    if sub_year and his_year and sub_year != his_year:
        return False

    if sub_type == MediaType.TV.value:
        sub_season = _normalize_optional_int(getattr(subscribe, "season", None))
        his_seasons = _parse_history_seasons(getattr(history, "seasons", None))
        if sub_season is not None and his_seasons and sub_season not in his_seasons:
            return False

    return True


def filter_subscribe_download_histories(
    histories: Optional[List[Any]],
    subscribe: Subscribe,
    *,
    allow_empty_stub: bool = False,
) -> List[Any]:
    """按目标订阅的类型与多源媒体身份过滤下载历史，彻底剔除跨作品串台记录。"""
    return [
        history
        for history in (histories or [])
        if download_history_matches_subscribe(
            history, subscribe, allow_empty_stub=allow_empty_stub
        )
    ]


def _resolve_history_content_variant(history: Any) -> Optional[str]:
    """从下载/整理历史记录的种子名、描述或目标路径解析内容变体规范标签；正片返回 None。"""
    torrent_name = getattr(history, "torrent_name", None) or ""
    torrent_desc = getattr(history, "torrent_description", None) or ""
    dest = getattr(history, "dest", None) or ""
    src = getattr(history, "src", None) or ""
    matcher = ContentVariantMatcher()
    for candidate in (torrent_name, Path(dest).stem if dest else "", Path(src).stem if src else ""):
        if not candidate:
            continue
        matched = matcher.match(title=str(candidate))
        if matched:
            return matched
    if torrent_desc:
        matched = match_subtitle_safe(str(torrent_desc), title=str(torrent_name) if torrent_name else None)
        if matched:
            return matched
    return None


def parse_downloaded_by_season_histories(
    histories: Optional[List[Any]],
    *,
    exclude_variants: bool = False,
) -> Dict[int, set]:
    """从下载历史列表按季还原已下载集号映射，返回 ``{季号: {集号}}``（支持 S01-S02 等多季范围）。"""
    result: Dict[int, set] = {}
    for history in histories or []:
        if exclude_variants and _resolve_history_content_variant(history):
            continue
        season_nums = _parse_history_seasons(getattr(history, "seasons", None))
        if not season_nums:
            continue
        parsed_episodes = _parse_episode_numbers_text(getattr(history, "episodes", None))
        for season_num in season_nums:
            episodes = result.setdefault(season_num, set())
            if parsed_episodes:
                episodes.update(parsed_episodes)
    return result


def parse_history_variant_keys(
    histories: Optional[List[Any]],
    *,
    target_season: Optional[int] = None,
    check_local_dest_exists: bool = False,
) -> set[Tuple[int, int, str]]:
    """
    从下载或整理历史记录提取已覆盖的衍生内容槽位集合 ``{(season, episode, normalized_variant)}``。

    - 若历史记录无明确集号（整季衍生合集），使用 ``episode = -1`` 标记整季槽位；
    - ``check_local_dest_exists=True`` 时用于整理历史查重：仅计入成功且本地目标文件仍存在（或远端存储）的记录，
      确保用户删除本地媒体库衍生文件后允许重新拉取。
    """
    keys: set[Tuple[int, int, str]] = set()
    for history in histories or []:
        if check_local_dest_exists:
            if not getattr(history, "status", False):
                continue
            dest_storage = getattr(history, "dest_storage", None) or "local"
            dest_path = getattr(history, "dest", None)
            if dest_storage == "local" and dest_path and not Path(dest_path).exists():
                continue
        raw_variant = _resolve_history_content_variant(history)
        norm_variant = normalize_content_variant_key(raw_variant)
        if not norm_variant:
            continue
        season_nums = _parse_history_seasons(getattr(history, "seasons", None))
        if not season_nums:
            if target_season is not None:
                season_nums = [target_season]
            else:
                continue
        parsed_episodes = _parse_episode_numbers_text(getattr(history, "episodes", None))
        for season_num in season_nums:
            if target_season is not None and season_num != target_season:
                continue
            if parsed_episodes:
                for ep in parsed_episodes:
                    keys.add((season_num, int(ep), norm_variant))
            else:
                keys.add((season_num, -1, norm_variant))
    return keys


def compute_backfill_episodes_update(
    subscribe: Subscribe,
    episodes: List[Union[int, str]],
    priority: Optional[int] = None,
    scene: str = "backfill",
) -> Tuple[Dict[str, Any], Dict[str, Any], bool]:
    """
    计算既有媒体库剧集补写所需的 note / episode_priority / 进度字段与执行摘要。

    :return: (summary, update_data, should_refresh_progress)
    """
    accepted = []
    ignored = []
    priority_updated = []
    priority_ignored = []
    target_episodes = set(get_best_version_target_episodes(subscribe))
    note = sorted({int(episode) for episode in subscribe.note or [] if str(episode).isdigit()})
    note_set = set(note)
    priority_episodes = set()

    for episode in episodes or []:
        try:
            episode_number = int(episode)
        except (TypeError, ValueError):
            ignored.append({"episode": episode, "reason": "invalid"})
            continue
        if episode_number not in target_episodes:
            ignored.append({"episode": episode, "reason": "out_of_range"})
            continue
        if episode_number in note_set:
            ignored.append({"episode": episode, "reason": "duplicate"})
            priority_episodes.add(episode_number)
            continue
        accepted.append(episode_number)
        note_set.add(episode_number)
        priority_episodes.add(episode_number)

    summary: Dict[str, Any] = {
        "scene": scene,
        "accepted": accepted,
        "ignored": ignored,
        "priority_updated": priority_updated,
        "priority_ignored": priority_ignored,
        "fields": [],
    }
    update_data: Dict[str, Any] = {}
    if accepted:
        note = sorted(note_set)
        subscribe.note = note
        update_data["note"] = note

    priority_valid = isinstance(priority, int) and not isinstance(priority, bool) and 1 <= priority <= 100
    if priority is not None and not priority_valid:
        summary["ignored_priority"] = priority
    if priority_valid:
        episode_priority = get_episode_priority(subscribe)
        for episode_number in sorted(priority_episodes):
            episode_key = str(episode_number)
            old_priority = episode_priority.get(episode_key)
            if old_priority is None or priority > old_priority:
                episode_priority[episode_key] = priority
                priority_updated.append(episode_number)
            else:
                priority_ignored.append({
                    "episode": episode_number,
                    "reason": "duplicate" if old_priority == priority else "not_higher_priority",
                })
        if priority_updated:
            subscribe.episode_priority = episode_priority
            update_data["episode_priority"] = episode_priority

    should_refresh_progress = subscribe.type == MediaType.TV.value and bool(accepted or priority_updated)
    if should_refresh_progress and is_best_version_enabled(subscribe):
        update_data.update(prepare_subscribe_progress_fields(subscribe=subscribe, touch_last_update=True))
    return summary, update_data, should_refresh_progress


def compute_download_facts_update(
    subscribe: Subscribe,
    downloads: Optional[List[Context]],
) -> Tuple[Dict[str, Any], List[int], Dict[str, int], bool]:
    """
    从本轮下载上下文中提取待落库的 note / episode_priority / current_priority 字段。

    :return: (update_data, covered_episodes, written_priorities, used_full_coverage_fallback)
    """
    if not downloads:
        return {}, [], {}, False

    covered_episodes = set()
    written_priorities: Dict[str, int] = {}
    used_full_coverage_fallback = False
    episode_priority = get_episode_priority(subscribe)
    note_set = {int(episode) for episode in subscribe.note or [] if str(episode).isdigit()}
    update_data: Dict[str, Any] = {}
    target_episodes = get_best_version_target_episodes(subscribe)
    target_episode_set = set(target_episodes)

    for download in downloads:
        media = download.media_info
        if (_extract_media_id_map(subscribe) or _extract_media_id_map(media)) \
                and not _media_identities_match(subscribe, media):
            continue

        if subscribe.type == MediaType.MOVIE.value and media.type == MediaType.MOVIE:
            note_set.add(1)
            covered_episodes.add(1)
            priority = getattr(getattr(download, "torrent_info", None), "pri_order", None)
            if isinstance(priority, int) and not isinstance(priority, bool):
                if subscribe.current_priority is None or priority > subscribe.current_priority:
                    subscribe.current_priority = priority
                    update_data["current_priority"] = priority
            continue

        if subscribe.type != MediaType.TV.value or media.type != MediaType.TV:
            continue

        selected_episodes = getattr(download, "selected_episodes", None)
        if selected_episodes:
            episodes = selected_episodes
        elif download.meta_info and download.meta_info.episode_list:
            episodes = download.meta_info.episode_list
        elif download.confirmed_full_coverage:
            episodes = target_episodes
            used_full_coverage_fallback = True
        else:
            episodes = []

        valid_episodes = []
        for episode in episodes:
            try:
                episode_number = int(episode)
            except (TypeError, ValueError):
                continue
            if episode_number not in target_episode_set:
                continue
            valid_episodes.append(episode_number)
        if not valid_episodes:
            continue

        priority = download.torrent_info.pri_order
        if (
            is_full_best_version_enabled(subscribe)
            and download.confirmed_full_coverage
            and isinstance(priority, int)
            and not isinstance(priority, bool)
            and (subscribe.current_priority is None or priority > subscribe.current_priority)
        ):
            subscribe.current_priority = priority
            update_data["current_priority"] = priority
        for episode_number in valid_episodes:
            note_set.add(episode_number)
            covered_episodes.add(episode_number)
            episode_key = str(episode_number)
            old_priority = episode_priority.get(episode_key)
            if (
                isinstance(priority, int)
                and not isinstance(priority, bool)
                and (old_priority is None or priority > old_priority)
            ):
                episode_priority[episode_key] = priority
                written_priorities[episode_key] = priority

    if covered_episodes:
        update_data["note"] = sorted(note_set)
        if subscribe.type == MediaType.TV.value:
            update_data["episode_priority"] = episode_priority
        update_data["last_update"] = datetime.now().strftime("%Y-%m-%d %H:%M:%S")
    return update_data, sorted(covered_episodes), written_priorities, used_full_coverage_fallback


def compute_transfer_complete_update(
    latest: Subscribe,
    mediainfo: MediaInfo,
    season: int,
    transferred_episodes: set[int],
) -> Tuple[Optional[Dict[str, Any]], bool]:
    """
    计算整理入库完成后单条普通电视剧订阅的更新字段及是否达到自动归档条件。

    :return: (update_data 或 None, should_finish)
    """
    start_episode = _resolve_start_episode(getattr(latest, "start_episode", None))
    total_episode = getattr(latest, "total_episode", None) or 0
    if total_episode > 0:
        if start_episode > total_episode:
            return None, False
        target_episodes = set(range(start_episode, total_episode + 1))
        scoped_transferred = transferred_episodes & target_episodes
    else:
        target_episodes = set()
        scoped_transferred = {ep for ep in transferred_episodes if ep >= start_episode}
    if not scoped_transferred:
        return None, False
    recorded_episodes = {
        int(episode) for episode in latest.note or [] if str(episode).isdigit()
    }
    updated_note = sorted(recorded_episodes | scoped_transferred)
    if updated_note == sorted(recorded_episodes):
        return None, False
    update_data: Dict[str, Any] = {"note": updated_note}
    if target_episodes:
        covered_in_target = target_episodes & set(updated_note)
        update_data["lack_episode"] = len(target_episodes - covered_in_target)
    should_finish = False
    if update_data.get("lack_episode") == 0 and total_episode > 0:
        season_episodes = (getattr(mediainfo, "seasons", None) or {}).get(season) or []
        total_confirmed = bool(getattr(latest, "manual_total_episode", 0)) or (
            len(season_episodes) > 0 and len(season_episodes) <= total_episode
        )
        should_finish = bool(
            latest.state not in ("P", "S")
            and target_episodes
            and target_episodes.issubset(set(updated_note))
            and total_confirmed
        )
    return update_data, should_finish


def _parse_season_number_text(raw_seasons: Any) -> Optional[int]:
    """从下载历史 seasons 文本或整数中提取首个季号（兼容 S00 / S01 / S01-S02 / 1）。"""
    if raw_seasons is None or isinstance(raw_seasons, bool):
        return None
    if isinstance(raw_seasons, int):
        return raw_seasons
    match = re.search(r"[sS]?(\d+)", str(raw_seasons).strip())
    return int(match.group(1)) if match else None


def _parse_episode_numbers_text(raw_episodes: Any) -> set[int]:
    """从下载历史 episodes 文本或序列中提取集号集合（兼容 E01、E01-E03、E01,E03 等格式）。"""
    if raw_episodes is None:
        return set()
    if isinstance(raw_episodes, (list, tuple, set)):
        episodes: set[int] = set()
        for item in raw_episodes:
            if not isinstance(item, bool) and str(item).strip().isdigit():
                episodes.add(int(str(item).strip()))
        return episodes
    text = str(raw_episodes).strip()
    if not text:
        return set()
    episodes = set()
    for part in re.split(r"[,，;/\s]+", text):
        token = part.strip()
        if not token:
            continue
        range_match = re.fullmatch(
            r"(?:[eE][pP]?)?(\d+)\s*[-~～]\s*(?:[eE][pP]?)?(\d+)",
            token,
        )
        if range_match:
            start_ep = int(range_match.group(1))
            end_ep = int(range_match.group(2))
            if start_ep <= end_ep and end_ep - start_ep <= 3000:
                episodes.update(range(start_ep, end_ep + 1))
            continue
        single_match = re.fullmatch(r"(?:[eE][pP]?)?(\d+)", token)
        if single_match:
            episodes.add(int(single_match.group(1)))
            continue
        for ep_match in re.findall(r"[eE][pP]?(\d+)", token):
            episodes.add(int(ep_match))
    return episodes


def build_fallback_transfer_failed_mediainfo(
    download_history: Any,
    meta: Optional[Any] = None,
) -> Optional[MediaInfo]:
    """
    在整理失败事件缺失 mediainfo 时，依据关联下载历史与识别元数据构造最小兜底 MediaInfo。

    仅在下载历史携带至少一个有效媒体身份 ID 时构造，避免无身份失败事件误撤回无关订阅。

    :param download_history: 整理任务关联的下载历史记录
    :param meta: 整理任务对应的文件识别元数据
    :return: 可用于身份比对与进度回滚的最小 MediaInfo，无法确认身份或类型时返回 None
    """
    if not download_history or not _extract_media_id_map(download_history):
        return None
    mtype = _resolve_subscribe_media_type(getattr(download_history, "type", None))
    if mtype is None and meta is not None:
        candidate_type = _resolve_subscribe_media_type(getattr(meta, "type", None))
        if candidate_type in (MediaType.TV, MediaType.MOVIE):
            mtype = candidate_type
    if mtype is None and (
        getattr(download_history, "seasons", None)
        or getattr(download_history, "episodes", None)
    ):
        mtype = MediaType.TV
    if mtype not in (MediaType.TV, MediaType.MOVIE):
        return None

    media_source, media_id = resolve_media_identity(media=download_history)
    extra_ids: Dict[str, Any] = {}
    tmdbid = getattr(download_history, "tmdbid", None)
    if tmdbid:
        extra_ids["tmdb_id"] = tmdbid
    elif media_source == "themoviedb" and media_id and str(media_id).isdigit():
        extra_ids["tmdb_id"] = int(media_id)
    doubanid = getattr(download_history, "doubanid", None)
    if doubanid:
        extra_ids["douban_id"] = str(doubanid)
    elif media_source == "douban" and media_id:
        extra_ids["douban_id"] = str(media_id)
    bangumiid = getattr(download_history, "bangumiid", None)
    if bangumiid:
        extra_ids["bangumi_id"] = bangumiid
    elif media_source == "bangumi" and media_id and str(media_id).isdigit():
        extra_ids["bangumi_id"] = int(media_id)
    anilistid = getattr(download_history, "anilistid", None)
    if anilistid:
        extra_ids["anilist_id"] = anilistid
    elif media_source == "anilist" and media_id and str(media_id).isdigit():
        extra_ids["anilist_id"] = int(media_id)
    imdbid = getattr(download_history, "imdbid", None)
    if imdbid:
        extra_ids["imdb_id"] = str(imdbid)
    elif media_source == "imdb" and media_id:
        extra_ids["imdb_id"] = str(media_id)
    tvdbid = getattr(download_history, "tvdbid", None)
    if tvdbid:
        extra_ids["tvdb_id"] = tvdbid
    elif media_source == "thetvdb" and media_id and str(media_id).isdigit():
        extra_ids["tvdb_id"] = int(media_id)

    title = (
        getattr(download_history, "title", None)
        or getattr(meta, "name", None)
        or getattr(meta, "title", None)
        or "未知媒体"
    )
    year = getattr(download_history, "year", None) or getattr(meta, "year", None)
    season = _parse_season_number_text(getattr(download_history, "seasons", None))
    return MediaInfo(
        source=media_source,
        media_id=media_id,
        type=mtype,
        title=title,
        year=year,
        season=season,
        episode_group=_normalize_optional_text(getattr(download_history, "episode_group", None)),
        **extra_ids,
    )


def resolve_transfer_failed_season_episodes(
    mediainfo: MediaInfo,
    meta: Optional[Any] = None,
    download_history: Any = None,
) -> Tuple[Optional[int], set[int]]:
    """
    解析整理失败事件对应的目标季号与失败集号集合。

    剧集场景优先读取识别元数据 meta，缺失时自动回退至 download_history 的 seasons/episodes 字段。

    :param mediainfo: 目标媒体信息（含兜底构造对象）
    :param meta: 整理失败事件的识别元数据
    :param download_history: 关联的下载历史记录
    :return: ``(season, failed_episodes)``
    """
    if mediainfo.type == MediaType.MOVIE:
        return None, {1}
    if mediainfo.type != MediaType.TV:
        return None, set()

    meta_episodes = getattr(meta, "episode_list", None) if meta is not None else None
    failed_episodes = {
        int(episode)
        for episode in (meta_episodes or [])
        if not isinstance(episode, bool) and str(episode).isdigit() and int(episode) >= 0
    }
    if not failed_episodes and download_history is not None:
        failed_episodes = _parse_episode_numbers_text(
            getattr(download_history, "episodes", None)
        )

    season = None
    if meta is not None and getattr(meta, "begin_season", None) is not None:
        season = _normalize_optional_int(meta.begin_season)
    if season is None and download_history is not None:
        season = _parse_season_number_text(getattr(download_history, "seasons", None))
    if season is None and getattr(mediainfo, "season", None) is not None:
        season = _normalize_optional_int(mediainfo.season)
    if season is None:
        season = 1
    return season, failed_episodes


def compute_transfer_failed_version_rollback(
    latest: Subscribe,
    mediainfo: MediaInfo,
    failed_episodes: set[int],
    target_version_rule_id: Optional[str] = None,
    *,
    event_episode_group: Optional[str] = None,
    meta: Optional[Any] = None,
    enforce_episode_group: bool = False,
) -> Tuple[Optional[dict], Dict[str, List[int]]]:
    """
    计算整理失败后多版本订阅的 version_progress 回滚快照与受影响版本映射。

    全集洗版版本回滚时同步清除 ``current_priority=None``，避免 ``recompute-progress`` 误复活完成态；
    缺失 ``version_rule_id`` 且无法唯一归属至单个版本时拒绝连坐回滚兄弟版本。
    """
    version_progress = copy.deepcopy(getattr(latest, "version_progress", None) or {})
    if not isinstance(version_progress, dict) or not version_progress:
        return None, {}

    rules_by_id = {
        str(rule.get("id")): rule
        for rule in (getattr(latest, "version_rules", None) or [])
        if isinstance(rule, dict) and rule.get("id") is not None
    }
    normalized_event_group = _normalize_optional_text(event_episode_group)

    def _entry_matches_group(rule_id: str, entry: dict) -> bool:
        if not enforce_episode_group:
            return True
        rule_obj = rules_by_id.get(rule_id)
        rule_settings = rule_obj.get("settings", {}) if isinstance(rule_obj, dict) else {}
        if "episode_group" in entry:
            entry_group = _normalize_optional_text(entry.get("episode_group"))
        elif "episode_group" in rule_settings:
            entry_group = _normalize_optional_text(rule_settings.get("episode_group"))
        else:
            entry_group = _normalize_optional_text(getattr(latest, "episode_group", None))
        return entry_group == normalized_event_group

    if target_version_rule_id:
        candidate_rule_ids = (
            [str(target_version_rule_id)]
            if str(target_version_rule_id) in version_progress
            else []
        )
    else:
        matched_ids = [
            str(rule_id)
            for rule_id, entry in version_progress.items()
            if isinstance(entry, dict)
            and _entry_matches_group(str(rule_id), entry)
            and ({int(ep) for ep in entry.get("note") or [] if str(ep).isdigit()} & failed_episodes)
        ]
        if len(matched_ids) > 1 and meta is not None:
            meta_ctx = Context(meta_info=meta)
            narrowed = [
                rule_id
                for rule_id in matched_ids
                if rule_id in rules_by_id
                and rules_by_id[rule_id].get("release_group")
                and match_version_rule(meta_ctx, rules_by_id[rule_id])
            ]
            if len(narrowed) == 1:
                matched_ids = narrowed
        if len(matched_ids) != 1:
            if len(matched_ids) > 1:
                logger.warning(
                    f"订阅 {getattr(latest, 'name', '')}（ID={getattr(latest, 'id', None)}）整理失败事件缺失 "
                    f"version_rule_id 且命中多个版本 {matched_ids}，无法唯一归属，拒绝连坐回滚"
                )
            return None, {}
        candidate_rule_ids = matched_ids

    rolled_versions: Dict[str, List[int]] = {}
    for rule_id in candidate_rule_ids:
        entry = version_progress.get(rule_id)
        if not isinstance(entry, dict) or not _entry_matches_group(rule_id, entry):
            continue
        recorded = {int(ep) for ep in entry.get("note") or [] if str(ep).isdigit()}
        rolled_back = sorted(recorded & failed_episodes)
        if not rolled_back:
            continue
        updated_note = sorted(recorded - failed_episodes)
        entry["note"] = updated_note
        entry["completed"] = False
        rule_obj = rules_by_id.get(str(rule_id))
        rule_settings = rule_obj.get("settings", {}) if isinstance(rule_obj, dict) else {}
        eff_best_full = (
            bool(rule_settings.get("best_version_full"))
            if rule_settings.get("best_version_full") is not None
            else bool(getattr(latest, "best_version_full", 0))
        )
        eff_best_version = (
            bool(rule_settings.get("best_version"))
            if rule_settings.get("best_version") is not None
            else bool(getattr(latest, "best_version", 0))
        ) or (eff_best_full and mediainfo.type == MediaType.TV)

        if mediainfo.type == MediaType.TV:
            entry_total = entry.get("total_episode") or latest.total_episode or 0
            raw_rule_start = rule_settings.get("start_episode")
            entry_start = (
                _resolve_start_episode(raw_rule_start)
                if raw_rule_start is not None
                else _resolve_start_episode(getattr(latest, "start_episode", None))
            )
            if entry_total > 0 and entry_total >= entry_start >= 0:
                target_set = set(range(entry_start, entry_total + 1))
                rolled_in_target = set(rolled_back) & target_set
                old_lack = entry.get("lack_episode")
                if old_lack is not None:
                    entry["lack_episode"] = min(
                        len(target_set),
                        max(int(old_lack), 0) + len(rolled_in_target),
                    )
                else:
                    entry["lack_episode"] = len(target_set - (target_set & set(updated_note)))
            if isinstance(entry.get("episode_priority"), dict):
                for ep in rolled_back:
                    entry["episode_priority"].pop(str(ep), None)
            if eff_best_full:
                # 全集洗版回滚必须清除整包基线，防 recompute-progress 复活为 completed=True 或阻塞同优先级重洗。
                entry["current_priority"] = None
            elif eff_best_version:
                entry["current_priority"] = 0
        elif eff_best_version or isinstance(entry.get("current_priority"), int):
            entry["current_priority"] = None
        rolled_versions[str(rule_id)] = rolled_back
    if not rolled_versions:
        return None, {}
    return version_progress, rolled_versions


def compute_transfer_failed_single_rollback(
    latest: Subscribe,
    mediainfo: MediaInfo,
    failed_episodes: set[int],
) -> Tuple[Optional[Dict[str, Any]], List[int]]:
    """计算整理失败后单订阅的 note / lack_episode / 洗版优先级回滚字段（全集洗版同步清除 current_priority）。"""
    recorded_episodes = {int(episode) for episode in latest.note or [] if str(episode).isdigit()}
    rolled_back = sorted(recorded_episodes & failed_episodes)
    if not rolled_back:
        return None, []
    updated_note = sorted(recorded_episodes - failed_episodes)
    update_data: Dict[str, Any] = {"note": updated_note}
    best_version_active = is_best_version_enabled(latest)
    if mediainfo.type == MediaType.TV:
        start_episode = _resolve_start_episode(getattr(latest, "start_episode", None))
        total_episode = getattr(latest, "total_episode", None) or 0
        if total_episode > 0 and total_episode >= start_episode >= 0:
            target_episodes = set(range(start_episode, total_episode + 1))
            rolled_in_target = set(rolled_back) & target_episodes
            if latest.lack_episode is not None:
                update_data["lack_episode"] = min(
                    len(target_episodes),
                    max(int(latest.lack_episode), 0) + len(rolled_in_target),
                )
            else:
                update_data["lack_episode"] = len(target_episodes - (target_episodes & set(updated_note)))
        if best_version_active:
            ep_priority = get_episode_priority(latest)
            priority_changed = False
            for ep in rolled_back:
                if str(ep) in ep_priority:
                    ep_priority.pop(str(ep), None)
                    priority_changed = True
            if priority_changed:
                update_data["episode_priority"] = ep_priority
            if is_full_best_version_enabled(latest):
                update_data["current_priority"] = None
            elif priority_changed:
                update_data["current_priority"] = get_best_version_current_priority(
                    latest, episode_priority=ep_priority
                )
    elif best_version_active:
        update_data["current_priority"] = None
    return update_data, rolled_back


def resolve_skip_library_missing(
    subscribe: Subscribe,
    meta: MetaBase,
    mediainfo: MediaInfo,
    mediakey: Union[str, int],
    effective_total_episode: int,
    downloaded_episodes: set,
    downloaded_by_season: Dict[int, set],
) -> Tuple[bool, Dict[Union[int, str], Dict[Optional[int], schemas.NotExistMediaInfo]]]:
    """在 skip_library_check 模式下，仅按订阅目标范围与自身下载事实计算缺失季集映射。"""
    if meta.type != MediaType.TV:
        return bool(downloaded_episodes), {}
    raw_start = getattr(subscribe, "start_episode", None)
    has_explicit_start = (
        raw_start is not None
        and not isinstance(raw_start, bool)
        and str(raw_start).strip() != ""
    )
    start_episode = _resolve_start_episode(raw_start)
    seasons = getattr(mediainfo, "seasons", None) or {}
    if subscribe.season is not None:
        target_seasons: List[Optional[int]] = [subscribe.season]
    else:
        target_seasons = sorted(s for s in seasons if isinstance(s, int)) or [None]
    season_map: Dict[Optional[int], schemas.NotExistMediaInfo] = {}
    had_targets = False
    for _season in target_seasons:
        _episodes = seasons.get(_season) if _season is not None else None
        valid_eps = sorted({
            int(ep)
            for ep in (_episodes or [])
            if ep is not None and not isinstance(ep, bool) and str(ep).lstrip("-").isdigit()
        })
        if valid_eps:
            media_min = valid_eps[0]
            media_max = valid_eps[-1]
            media_total = resolve_season_total_episode(valid_eps)
            season_start = start_episode if has_explicit_start else (media_min if media_min > 1 else 1)
            if (
                subscribe.season is not None
                and getattr(subscribe, "manual_total_episode", 0)
                and effective_total_episode
            ):
                total = effective_total_episode
                if media_min > 1 and total < media_min:
                    effective_end = media_min + total - 1
                else:
                    effective_end = total
                candidates = list(range(season_start, effective_end + 1)) if season_start <= effective_end else []
            elif subscribe.season is not None and effective_total_episode > media_total:
                total = effective_total_episode
                effective_end = (media_min + total - 1) if media_min > 1 else total
                base = {e for e in valid_eps if e >= season_start}
                if season_start <= effective_end:
                    base |= set(range(season_start, effective_end + 1))
                candidates = sorted(base)
            else:
                total = media_total
                effective_end = media_max
                base = {e for e in valid_eps if e >= season_start}
                if season_start == 0 and 0 not in base:
                    base.add(0)
                candidates = sorted(base)
        else:
            season_start = start_episode
            total = effective_total_episode
            effective_end = total
            candidates = list(range(season_start, total + 1)) if total and season_start <= total else []
        if effective_end and season_start > effective_end:
            logger.warning(
                f"订阅 {subscribe.name} 第{_season}季开始集数({season_start})大于总集数({effective_end})，跳过完成判定"
            )
            continue
        if candidates:
            had_targets = True
        _downloaded = downloaded_by_season.get(_season, set()) if subscribe.season is None else downloaded_episodes
        pending = [e for e in candidates if e not in _downloaded]
        if pending:
            season_map[_season] = schemas.NotExistMediaInfo(
                season=_season,
                episodes=pending,
                total_episode=total,
                start_episode=season_start,
            )
    if season_map:
        return False, {mediakey: season_map}
    return (True, {}) if had_targets else (False, {})


def build_check_metadata_update(
    mediainfo: MediaInfo,
    total_episode: Optional[int],
    progress_update: Dict[str, Any],
) -> Dict[str, Any]:
    """构造定时巡检回写订阅表所需的元数据字段，仅使用非空字段与非空跨源 ID 覆盖避免降级抹空。"""
    update_data: Dict[str, Any] = {
        "total_episode": total_episode,
    }
    for col_name, media_val in (
        ("name", _normalize_optional_text(mediainfo.title)),
        ("year", _normalize_optional_text(mediainfo.year)),
        ("poster", _normalize_optional_text(mediainfo.get_poster_image())),
        ("backdrop", _normalize_optional_text(mediainfo.get_backdrop_image())),
        ("description", _normalize_optional_text(mediainfo.overview)),
    ):
        if media_val is not None:
            update_data[col_name] = media_val
    vote_avg = mediainfo.vote_average
    if vote_avg is not None and not isinstance(vote_avg, bool) and vote_avg > 0:
        update_data["vote"] = vote_avg
    for col_name, media_val in (
        ("imdbid", mediainfo.imdb_id),
        ("tvdbid", mediainfo.tvdb_id),
        ("tmdbid", mediainfo.tmdb_id),
        ("doubanid", mediainfo.douban_id),
        ("bangumiid", mediainfo.bangumi_id),
        ("anilistid", mediainfo.anilist_id),
    ):
        if (
            media_val is not None
            and not isinstance(media_val, bool)
            and str(media_val).strip() not in ("", "0")
        ):
            update_data[col_name] = media_val
    resolved_source, resolved_id = resolve_media_identity(media=mediainfo)
    if resolved_source and resolved_id:
        update_data["media_source"] = resolved_source
        update_data["media_id"] = resolved_id
    update_data.update(progress_update)
    return update_data


def strip_site_from_subscribe(latest: Subscribe, site_id: Any) -> Dict[str, Any]:
    """从订阅顶层 sites 与多版本 version_rules[*].settings.sites 中移除指定站点或清空全部站点。"""
    clear_all = site_id == "*"
    update_data: Dict[str, Any] = {}
    if clear_all:
        if latest.sites:
            update_data["sites"] = []
    else:
        sites = list(latest.sites or [])
        if site_id in sites:
            update_data["sites"] = [s for s in sites if s != site_id]

    if isinstance(latest.version_rules, list) and latest.version_rules:
        new_rules = copy.deepcopy(latest.version_rules)
        rules_changed = False
        for rule in new_rules:
            if not isinstance(rule, dict) or not isinstance(rule.get("settings"), dict):
                continue
            rule_sites = rule["settings"].get("sites")
            if clear_all and rule_sites:
                rule["settings"]["sites"] = []
                rules_changed = True
            elif not clear_all and isinstance(rule_sites, list) and site_id in rule_sites:
                rule["settings"]["sites"] = [s for s in rule_sites if s != site_id]
                rules_changed = True
        if rules_changed:
            update_data["version_rules"] = new_rules
    return update_data


def prepare_create_subscribe_payload(
    subscribe_in: schemas.Subscribe,
    *,
    is_superuser: bool,
    username: str,
) -> Tuple[Optional[MediaType], Optional[str], Optional[str], dict]:
    """预处理公共新增订阅请求载荷：拆非 TMDB 季标题、裁剪特权字段、同步版本模式并校验路径。"""
    mtype = MediaType(subscribe_in.type) if subscribe_in.type else None
    resolved_name, resolved_season = split_non_tmdb_title_and_season(
        subscribe_in.name,
        subscribe_in.season,
        doubanid=subscribe_in.doubanid,
        bangumiid=subscribe_in.bangumiid,
        anilistid=subscribe_in.anilistid,
        media_source=subscribe_in.media_source,
    )
    subscribe_in.name = resolved_name
    subscribe_in.season = resolved_season
    title = subscribe_in.name or None

    subscribe_dict = subscribe_in.to_public_write_payload(exclude_unset=True)
    if subscribe_in.season is not None:
        subscribe_dict["season"] = subscribe_in.season
    year = subscribe_dict.pop("year", subscribe_in.year)
    if not is_superuser:
        for field in PRIVILEGED_SUBSCRIBE_WRITE_FIELDS:
            subscribe_dict.pop(field, None)
    if subscribe_dict.get("version_rules") is not None:
        subscribe_dict["version_mode"] = "all" if subscribe_dict["version_rules"] else "any"
    _normalize_and_validate_save_paths(subscribe_dict)
    subscribe_dict["username"] = username
    return mtype, title, year, subscribe_dict


def build_popular_media_items(
    subscribes: Optional[List[dict]],
    min_sub: Optional[int] = None,
) -> List[dict]:
    """将共享热门订阅统计记录转换为标准 MediaInfo 字典列表。"""
    if not subscribes:
        return []
    import cn2an

    ret_medias: List[MediaInfo] = []
    for sub in subscribes:
        sub_count = sub.get("count")
        if min_sub and sub_count < min_sub:
            continue
        media = MediaInfo()
        media.type = MediaType(sub.get("type"))
        media.tmdb_id = sub.get("tmdbid")
        title = sub.get("name")
        season = sub.get("season")
        if season not in (None, "") and int(season) != 1 and media.tmdb_id:
            season_str = cn2an.an2cn(season, "low")
            title = f"{title} 第{season_str}季"
        media.title = title
        media.year = sub.get("year")
        media.douban_id = sub.get("doubanid")
        media.bangumi_id = sub.get("bangumiid")
        media.anilist_id = sub.get("anilistid")
        media.source = sub.get("media_source")
        media.media_id = sub.get("media_id")
        media.tvdb_id = sub.get("tvdbid")
        media.imdb_id = sub.get("imdbid")
        media.season = sub.get("season")
        media.overview = sub.get("description")
        media.vote_average = sub.get("vote")
        media.poster_path = sub.get("poster")
        media.backdrop_path = sub.get("backdrop")
        media.popularity = sub_count
        ret_medias.append(media)
    return [media.to_dict() for media in ret_medias]


def prepare_add_request(
    *,
    title: str,
    year: str,
    mtype: Optional[MediaType],
    tmdbid: Optional[int],
    doubanid: Optional[str],
    bangumiid: Optional[int],
    anilistid: Optional[int],
    mediaid: Optional[str],
    episode_group: Optional[str],
    season: Optional[int],
    media_source: Optional[str],
    media_id: Optional[str],
    kwargs: dict,
) -> dict:
    """统一预处理 add / async_add 的入参、元数据、媒体身份与外部源标记。"""
    skip_intercept = bool(kwargs.pop("_skip_subscribe_intercept", False))
    result_meta = kwargs.pop("_result_meta", None)
    normalized_group = _normalize_optional_text(episode_group)
    if "episode_group" in kwargs:
        kwargs["episode_group"] = _normalize_optional_text(kwargs["episode_group"])
    if normalized_group is not None:
        kwargs["episode_group"] = normalized_group

    metainfo = MetaInfo(title)
    if year:
        metainfo.year = year
    if mtype:
        metainfo.type = mtype
    if season is not None:
        metainfo.type = MediaType.TV
        metainfo.begin_season = season
    if not media_source and not media_id and mediaid:
        media_source, media_id = parse_media_key(mediaid)
    resolved_source, resolved_media_id = resolve_media_identity(
        source=media_source,
        media_id=media_id,
        tmdbid=tmdbid,
        doubanid=doubanid,
        bangumiid=bangumiid,
        anilistid=anilistid,
    )
    if resolved_source and resolved_media_id:
        media_source, media_id = resolved_source, resolved_media_id

    needs_external = bool(
        media_source
        and media_source not in MEDIA_SOURCE_ID_FIELDS
        and not any((tmdbid, doubanid, bangumiid, anilistid))
    )
    return {
        "skip_intercept": skip_intercept,
        "result_meta": result_meta,
        "episode_group": normalized_group,
        "metainfo": metainfo,
        "media_source": media_source,
        "media_id": media_id,
        "needs_external": needs_external,
        "external_mediaid": (mediaid or build_media_key(media_source, media_id)) if needs_external else None,
    }


def apply_external_media_resolution(
    mediainfo: Optional[MediaInfo],
    resolved_season: Optional[int],
    season: Optional[int],
    metainfo: MetaBase,
    media_source: Optional[str],
    media_id: Optional[str],
    external_mediaid: Optional[str],
    kwargs: dict,
) -> Tuple[Optional[int], Optional[str], Optional[str]]:
    """将外部媒体源解析出的权威身份与季号同步到订阅新增上下文。"""
    if mediainfo:
        if season is None and resolved_season is not None and mediainfo.type == MediaType.TV:
            season = resolved_season
            metainfo.type = MediaType.TV
            metainfo.begin_season = season
        auth_source, auth_media_id = resolve_media_identity(media=mediainfo)
        if auth_source and auth_media_id:
            media_source, media_id = auth_source, auth_media_id
        if external_mediaid and not kwargs.get("mediaid"):
            kwargs["mediaid"] = external_mediaid
    return season, media_source, media_id


def normalize_recognized_media(
    mediainfo: Optional[MediaInfo],
    season: Optional[int],
) -> Optional[int]:
    """非 TMDB 来源识别出的标题可能内嵌季号，统一拆出纯标题与默认季号；MetaInfo 清空短片名时回退原标题。"""
    if mediainfo and mediainfo.source != "themoviedb":
        raw_title = _normalize_optional_text(mediainfo.title) or _normalize_optional_text(
            getattr(mediainfo, "original_title", None)
        )
        if raw_title:
            meta = MetaInfo(raw_title)
            mediainfo.title = _normalize_optional_text(meta.name) or raw_title
            if season is None:
                season = meta.begin_season
    return season


def compute_initial_lack_episode(
    total_episode: Optional[int],
    start_episode: Optional[int] = None,
) -> Optional[int]:
    """计算新建电视剧订阅的初始缺失集数；设置有效起始集时扣除起始集之前的集数。"""
    if total_episode is None:
        return None
    try:
        total = int(total_episode)
    except (TypeError, ValueError):
        return total_episode
    start = _normalize_optional_int(start_episode)
    if start is not None and start >= 0 and total >= start:
        return total - start + 1
    return total


def finalize_tv_episode_fields(
    *,
    current_total_episode: int,
    refreshed_total_episode: int,
    season: int,
    title: str,
    tmdbid: Optional[int],
    doubanid: Optional[str],
    kwargs: dict,
) -> Optional[str]:
    """校验创建场景下的电视剧总集数，并写入 total_episode。"""
    total_episode = refreshed_total_episode
    if current_total_episode and total_episode < current_total_episode:
        total_episode = current_total_episode
    if not total_episode:
        logger.error(f"未获取到总集数，标题：{title}，tmdbid：{tmdbid}, doubanid：{doubanid}")
        return f"未获取到第 {season} 季的总集数"
    kwargs.update({"total_episode": total_episode})
    return None


def build_intercept_event_data(
    *,
    username: Optional[str],
    mediainfo: MediaInfo,
    season: Optional[int],
    episode_group: Optional[str],
    kwargs: dict,
    channel: MessageChannel,
    source: Optional[str],
    userid: Optional[str],
) -> SubscribeInterceptEventData:
    """构造订阅新增前拦截事件数据。"""
    return SubscribeInterceptEventData(
        username=username,
        mediainfo=mediainfo.to_dict(),
        season=season,
        episode_group=episode_group,
        payload={k: v for k, v in kwargs.items() if k != "owner_scope"},
        channel=channel,
        source=source,
        userid=str(userid) if userid is not None else None,
    )


def evaluate_intercept_event(
    *,
    intercept_event: Any,
    intercept_payload: SubscribeInterceptEventData,
    mediainfo: MediaInfo,
    metainfo: MetaBase,
    result_meta: Optional[dict],
    message: Optional[bool],
    channel: MessageChannel,
    source: Optional[str],
    userid: Optional[str],
) -> Tuple[bool, Optional[str], Optional[schemas.Notification]]:
    """解析拦截事件结果，返回 (是否取消, 原因, 需发送的通知对象)。"""
    intercept_data = getattr(intercept_event, "event_data", None) or intercept_payload
    if getattr(intercept_data, "cancel", False) is not True:
        return False, None, None
    pending = getattr(intercept_data, "pending_approval", False) is True
    reason = getattr(intercept_data, "reason", None) or (
        "已提交订阅审批，等待管理员审核" if pending else "订阅请求已被拦截"
    )
    if isinstance(result_meta, dict):
        result_meta["pending_approval"] = pending
        result_meta["request_id"] = getattr(intercept_data, "request_id", None)
    notice = None
    if message and channel:
        notice_title = (
            f"{mediainfo.title_year} {metainfo.season} 已提交订阅审批".strip()
            if pending
            else f"{mediainfo.title_year} {metainfo.season} 添加订阅失败！".strip()
        )
        notice = schemas.Notification(
            channel=channel,
            source=source,
            mtype=NotificationType.Subscribe,
            title=notice_title,
            text=reason,
            image=mediainfo.get_poster_image(),
            userid=userid,
        )
    return True, reason, notice


def evaluate_add_persist_result(
    *,
    sid: Optional[int],
    err_msg: str,
    oper_meta: dict,
    result_meta: Optional[dict],
    mediainfo: MediaInfo,
    metainfo: MetaBase,
    subscribe_poster: Optional[str],
    exist_ok: Optional[bool],
    message: Optional[bool],
    channel: MessageChannel,
    source: Optional[str],
    userid: Optional[str],
    username: Optional[str],
) -> dict:
    """统一判定订阅入库结果并生成对应通知对象与最终返回值。"""
    already_exists = (
        oper_meta.get("existed") is True
        or oper_meta.get("created") is False
        or err_msg == "订阅已存在"
    )
    if not sid:
        logger.error(f"{mediainfo.title_year} {err_msg}")
        notice = None
        if not exist_ok and message:
            notice = schemas.Notification(
                channel=channel,
                source=source,
                mtype=NotificationType.Subscribe,
                title=f"{mediainfo.title_year} {metainfo.season} 添加订阅失败！",
                text=f"{err_msg}",
                image=subscribe_poster,
                userid=userid,
            )
        return {"created": False, "return_value": (None, err_msg), "notice": notice}

    if already_exists:
        if isinstance(result_meta, dict):
            result_meta["created"] = False
            result_meta["existed"] = True
        logger.info(f"{mediainfo.title_year} {err_msg}，跳过重复通知与上报")
        if exist_ok:
            return {"created": False, "return_value": (sid, err_msg), "notice": None}
        notice = None
        if message:
            notice = schemas.Notification(
                channel=channel,
                source=source,
                mtype=NotificationType.Subscribe,
                title=f"{mediainfo.title_year} {metainfo.season} 添加订阅失败！",
                text=f"{err_msg}",
                image=subscribe_poster,
                userid=userid,
            )
        return {"created": False, "return_value": (None, err_msg), "notice": notice}

    if isinstance(result_meta, dict):
        result_meta["created"] = True
        result_meta["existed"] = False

    success_notice = None
    if message:
        link = (
            settings.MP_DOMAIN("#/subscribe/tv?tab=mysub")
            if mediainfo.type == MediaType.TV
            else settings.MP_DOMAIN("#/subscribe/movie?tab=mysub")
        )
        success_notice = schemas.Notification(
            channel=channel,
            source=source,
            mtype=NotificationType.Subscribe,
            ctype=ContentType.SubscribeAdded,
            image=subscribe_poster,
            link=link,
            userid=userid,
            username=username,
        )
    return {"created": True, "return_value": (sid, err_msg), "notice": success_notice}


def build_subscribe_added_report(
    *,
    title: str,
    year: str,
    metainfo: MetaBase,
    mediainfo: MediaInfo,
    media_source: Optional[str],
    media_id: Optional[str],
    season: Optional[int],
) -> dict:
    """构造订阅新增上报统计字典。"""
    return {
        "name": title,
        "year": year,
        "type": metainfo.type.value,
        "tmdbid": mediainfo.tmdb_id,
        "imdbid": mediainfo.imdb_id,
        "tvdbid": mediainfo.tvdb_id,
        "doubanid": mediainfo.douban_id,
        "bangumiid": mediainfo.bangumi_id,
        "anilistid": mediainfo.anilist_id,
        "media_source": media_source,
        "media_id": media_id,
        "season": season,
        "poster": mediainfo.get_poster_image(),
        "backdrop": mediainfo.get_backdrop_image(),
        "vote": mediainfo.vote_average,
        "description": mediainfo.overview,
    }


# 订阅 include 显式变体检测用的中性对照哨兵（不含任何变体词、制作组、分辨率），
# 用于识别 ".*" / ".+" / "\w+" 等泛化通配正则，防止其误触发衍生放行。
_NEUTRAL_INCLUDE_SENTINELS: Tuple[str, ...] = (
    "",
    "__MP_NEUTRAL_MAIN_EPISODE__",
    "普通正片第一集",
)


def resolve_context_content_variant(
    meta: Optional[MetaBase],
    torrent_info: Optional[Any] = None,
) -> Optional[str]:
    """
    提取候选上下文或入库元数据对应的内容变体标识；兼容旧 RSS 缓存未写入字段的兜底补全。

    :param meta: 元数据对象
    :param torrent_info: 可选种子信息对象（补全原标题与副标题）
    :return: 规范化内容变体标识；正片返回 None
    """
    explicit = getattr(meta, "content_variant", None) if meta is not None else None
    if explicit:
        return str(explicit).strip() or None
    # 若新版本 MetaInfo 已经显式赋值过 content_variant（即便为 None 表示确认正片），不重复扫描
    if meta is not None and "content_variant" in getattr(meta, "__dict__", {}):
        return None
    title_candidate = (
        getattr(torrent_info, "title", None)
        or getattr(meta, "org_string", None)
        or getattr(meta, "title", None)
        or ""
    )
    subtitle_candidate = (
        getattr(torrent_info, "description", None)
        or getattr(meta, "subtitle", None)
        or ""
    )
    matched = ContentVariantMatcher().match(title=title_candidate)
    if not matched and subtitle_candidate:
        matched = match_subtitle_safe(subtitle_candidate, title=title_candidate)
    return matched or None


def _strip_variant_tokens_for_ablation(text: str, tokens: Tuple[str, ...]) -> str:
    """
    从候选标题文本中仅剥离命中变体的衍生词片段，用于差分校验联合 include 正则是否真正依赖衍生词。
    """
    stripped = text
    for token in sorted({tok.strip() for tok in tokens if tok and tok.strip()}, key=len, reverse=True):
        escaped = re.escape(token)
        if token.isascii():
            stripped = re.sub(
                rf"(?<![A-Za-z0-9]){escaped}(?![A-Za-z0-9])",
                " ",
                stripped,
                flags=re.IGNORECASE,
            )
        else:
            stripped = re.sub(escaped, " ", stripped, flags=re.IGNORECASE)
    return stripped


def normalize_include_variant_types(raw: Any) -> List[str]:
    """将订阅允许的衍生类型配置归一化为去重后的非空字符串列表。"""
    if raw is None:
        return []
    if isinstance(raw, str):
        items = raw.replace("，", ",").split(",")
    elif isinstance(raw, (list, tuple, set)):
        items = list(raw)
    else:
        return []
    cleaned: List[str] = []
    seen: set[str] = set()
    for item in items:
        if item is None:
            continue
        text = str(item).strip()
        if not text:
            continue
        key = text.casefold()
        if key not in seen:
            seen.add(key)
            cleaned.append(text)
    return cleaned


def resolve_allowed_variant_type_keys(raw: Any) -> set[str]:
    """
    将用户勾选的衍生类型白名单（支持英文规范标签、中文简称或自定义栏目名）转换为归一化比较键集合。
    """
    allowed: set[str] = set()
    matcher = ContentVariantMatcher()
    for item in normalize_include_variant_types(raw):
        direct_key = normalize_content_variant_key(item)
        if direct_key:
            allowed.add(direct_key)
        canonical = matcher.match(title=item)
        if canonical:
            canonical_key = normalize_content_variant_key(canonical)
            if canonical_key:
                allowed.add(canonical_key)
    return allowed


def subscription_uses_variant_companion_track(subscribe: Any) -> bool:
    """
    判断订阅是否启用「正片主轨 + 衍生伴随轨」双通道模式。

    仅剧集订阅且开启 ``include_variants`` 时启用；启用后衍生单期走独立伴随轨道按
    ``(season, episode, normalized_variant)`` 分桶下载与去重，永不扣减正片缺集或提前终结订阅。
    """
    media_type = _resolve_subscribe_media_type(getattr(subscribe, "type", None))
    return media_type == MediaType.TV and bool(getattr(subscribe, "include_variants", 0))


def is_variant_companion_context(
    subscribe: Any,
    context: Optional[Context],
) -> bool:
    """
    判断单个候选资源是否应分流至衍生伴随轨。

    特例：当订阅显式设置 ``start_episode == 0`` 且候选为 ``SxxE00`` 先导集（``Pilot`` 且仅含第 0 集）时，
    仍归入正片主轨以正常推进第 0 集进度；其余所有非空变体在伴随轨启用时一律走独立伴随通道。
    """
    if context is None or not subscription_uses_variant_companion_track(subscribe):
        return False
    variant = resolve_context_content_variant(
        getattr(context, "meta_info", None),
        getattr(context, "torrent_info", None),
    )
    normalized = normalize_content_variant_key(variant)
    if not normalized:
        return False
    meta = getattr(context, "meta_info", None)
    ep_list = list(getattr(meta, "episode_list", None) or [])
    if normalized == "pilot" and getattr(subscribe, "start_episode", None) == 0 and ep_list == [0]:
        return False
    return True


def is_variant_companion_transfer(
    subscribe: Any,
    *,
    content_variant: Optional[str],
    transferred_episodes: Optional[set[int]] = None,
) -> bool:
    """
    判断本次整理入库的衍生文件是否属于双通道伴随衍生，不应扣减正片订阅的 ``note`` 与 ``lack_episode``。
    """
    normalized = normalize_content_variant_key(content_variant)
    if not normalized or not subscription_uses_variant_companion_track(subscribe):
        return False
    if (
        normalized == "pilot"
        and getattr(subscribe, "start_episode", None) == 0
        and transferred_episodes == {0}
    ):
        return False
    return True


def describe_variant_skip_reason(subscribe: Any) -> str:
    """
    生成内容变体被订阅策略拦截时的精准日志原因，避免白名单拦截误报「默认仅追正片」。

    :param subscribe: 目标订阅对象或版本运行视图
    :return: 面向日志的简明跳过原因
    """
    if getattr(subscribe, "include_variants", 0):
        allowed_types = normalize_include_variant_types(
            getattr(subscribe, "include_variant_types", None)
        )
        if allowed_types:
            return f"未命中衍生白名单（{'/'.join(allowed_types)}）"
    return "默认仅追正片"


def subscription_allows_content_variant(
    subscribe: Any,
    *,
    content_variant: Optional[str],
    source_title: str = "",
    subtitle: str = "",
) -> bool:
    """
    判断带内容变体的种子或入库文件是否允许归属当前订阅。

    放行规则（默认双保险，仅追正片）：
    1. 正片（``content_variant`` 为空）始终放行；
    2. 订阅开启 ``include_variants`` 时：
       - 若 ``include_variant_types`` 为空，全部变体放行；
       - 若 ``include_variant_types`` 非空，仅放行命中白名单的规范变体；
    3. 订阅未开启 ``include_variants`` 时，仅 ``start_episode=0`` 的 ``Pilot`` 或 ``include`` 正则显式匹配该变体时放行：
       - 先用中性哨兵拦截 ``.*`` / ``.+`` / ``\\w+`` 等泛化通配正则；
       - 对受控变体探测词（规范标签、对应中英文规范词、以及当前标题中实际命中变体的原始衍生词片段，
         严禁掺入制作组与片名）执行正则检测，避免 ``include="ADWeb"`` 等普通规则误放行衍生资源；
       - 兼容联合正则（如 ``Plus.*ADWeb`` / ``(?=.*ADWeb)(?=.*加更)``）：当原文本命中且剥离衍生词后
         不再命中时，确认该正则显式依赖此衍生词并予以放行。

    :param subscribe: 目标订阅对象或版本运行视图
    :param content_variant: 候选资源或入库文件的内容变体标识
    :param source_title: 候选源标题或文件名
    :param subtitle: 可选副标题
    :return: True 表示放行（允许选种/同步入库进度），False 表示隔离跳过
    """
    normalized_variant = normalize_content_variant_key(content_variant)
    if not normalized_variant:
        return True
    if getattr(subscribe, "include_variants", 0):
        allowed_keys = resolve_allowed_variant_type_keys(
            getattr(subscribe, "include_variant_types", None)
        )
        if not allowed_keys:
            return True
        return normalized_variant in allowed_keys
    # 显式配置从第 0 集（start_episode=0）开始追更的订阅，天然需要纳入 E00/Pilot 先导集
    if normalized_variant == "pilot" and getattr(subscribe, "start_episode", None) == 0:
        return True
    include_rule = (getattr(subscribe, "include", None) or "").strip()
    if not include_rule:
        return False

    base_probes = get_variant_include_probes(content_variant)
    matched_tokens = extract_matched_variant_tokens(source_title, subtitle=subtitle)
    raw_probes: List[str] = []
    for item in (*base_probes, *matched_tokens):
        cleaned_item = (item or "").strip()
        if cleaned_item and cleaned_item not in raw_probes:
            raw_probes.append(cleaned_item)

    try:
        cleaned_rule = validate_subscribe_regex_pattern("包含", include_rule)
    except ValueError:
        lowered_rule = include_rule.casefold()
        return any(probe.casefold() in lowered_rule for probe in raw_probes)
    if not cleaned_rule:
        return False
    try:
        pattern = re.compile(cleaned_rule, re.IGNORECASE)
    except re.error:
        lowered_rule = include_rule.casefold()
        return any(probe.casefold() in lowered_rule for probe in raw_probes)

    # 中性哨兵拦截泛化通配正则（如 ".*" / ".+" / "\w+" / "[\u4e00-\u9fff]+"）
    is_generic_wildcard = any(pattern.search(sentinel) for sentinel in _NEUTRAL_INCLUDE_SENTINELS)
    if is_generic_wildcard:
        lowered_rule = include_rule.casefold()
        return any(probe.casefold() in lowered_rule for probe in raw_probes)

    # 1. 受控变体探测词直接匹配（包含带边界点形态以兼容 r"\.Plus\."）
    for probe in raw_probes:
        if pattern.search(probe) or pattern.search(f".{probe}."):
            return True

    # 2. 差分剥离校验：支持联合条件（如 "(?=.*ADWeb)(?=.*Plus)"、"Plus.*ADWeb"），
    # 仅当匹配结果决定性依赖衍生词时放行，普通 "ADWeb" / "2160p" 剥离后仍命中故被拒绝。
    combined_source = " ".join(part for part in (source_title, subtitle) if part).strip()
    ablation_tokens = matched_tokens or tuple(base_probes)
    if combined_source and ablation_tokens and pattern.search(combined_source):
        stripped_source = _strip_variant_tokens_for_ablation(combined_source, ablation_tokens)
        if not pattern.search(stripped_source):
            return True

    return False


def merge_download_facts_on_latest(
    latest: Subscribe,
    *,
    covered_episodes: List[int],
    written_priorities: Dict[str, int],
    base_update: Dict[str, Any],
) -> Dict[str, Any]:
    """
    在订阅写锁内基于最新持久化行合并下载事实，防止旧快照覆盖并发线程已提交的进度（#7755）。

    合并铁律：
    - ``note`` 与最新行取集合并集，只增不丢；
    - ``episode_priority`` 单集优先级只升不降；
    - ``current_priority`` 整体优先级只升不降。

    :param latest: 写锁内重新从 DB 读取的最新订阅行
    :param covered_episodes: 本轮下载覆盖的集号列表
    :param written_priorities: 本轮下载写入的单集优先级映射
    :param base_update: 锁外预计算的基础更新字典（用于读取 current_priority / last_update）
    :return: 应提交至数据库的最新合并载荷
    """
    merged: Dict[str, Any] = {}
    if covered_episodes:
        existing_note = {
            int(ep)
            for ep in (getattr(latest, "note", None) or [])
            if not isinstance(ep, bool) and str(ep).isdigit()
        }
        merged["note"] = sorted(existing_note | {int(ep) for ep in covered_episodes})

    if getattr(latest, "type", None) == MediaType.TV.value and (covered_episodes or written_priorities):
        latest_priority = get_episode_priority(latest)
        for ep_key, candidate_prio in (written_priorities or {}).items():
            old_prio = latest_priority.get(str(ep_key))
            if old_prio is None or candidate_prio > old_prio:
                latest_priority[str(ep_key)] = candidate_prio
        merged["episode_priority"] = latest_priority

    if "current_priority" in base_update:
        candidate_overall = base_update["current_priority"]
        latest_overall = getattr(latest, "current_priority", None)
        if candidate_overall is not None and (
            latest_overall is None or candidate_overall > latest_overall
        ):
            merged["current_priority"] = candidate_overall

    if merged and "last_update" in base_update:
        merged["last_update"] = base_update["last_update"]
    return merged


def _prune_no_exists_with_episodes(
    subscribe: Subscribe,
    no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]],
    extra_covered: set[int],
) -> Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
    """
    从缺集映射副本中剔除并发新写入的已覆盖集号，避免锁外旧缺集快照把已入库/已下载集算回缺失。

    注意：当某季全部剩余缺失集被并发覆盖后，必须移除该季条目而非留空列表，
    否则 ``compute_lack_episode`` 会把空列表误判为整季缺失 ``total_episode``。
    """
    if not no_exists or not extra_covered:
        return no_exists
    pruned = copy.deepcopy(no_exists)
    for media_key in _subscribe_media_keys(subscribe):
        seasons = pruned.get(media_key)
        if not isinstance(seasons, dict):
            continue
        season_info = seasons.get(subscribe.season)
        if season_info is None or not getattr(season_info, "episodes", None):
            continue
        remaining = [
            ep for ep in season_info.episodes if ep not in extra_covered
        ]
        if remaining:
            season_info.episodes = remaining
        else:
            seasons.pop(subscribe.season, None)
    return pruned


def rebase_progress_fields_on_latest(
    latest: Subscribe,
    *,
    stale_note: Optional[List[Any]],
    no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
    touch_last_update: Optional[bool] = False,
) -> Dict[str, Any]:
    """
    在写锁内基于最新订阅行重算 ``lack_episode`` 与 ``current_priority``，
    若锁前并发写入新增了 ``note`` 集号则自动从缺集映射中剔除，并返回真实变化字段。
    """
    stale_set = {
        int(ep)
        for ep in (stale_note or [])
        if not isinstance(ep, bool) and str(ep).isdigit()
    }
    latest_set = {
        int(ep)
        for ep in (getattr(latest, "note", None) or [])
        if not isinstance(ep, bool) and str(ep).isdigit()
    }
    concurrent_added = latest_set - stale_set
    effective_no_exists = _prune_no_exists_with_episodes(latest, no_exists, concurrent_added)
    recomputed = prepare_subscribe_progress_fields(
        subscribe=latest,
        no_exists=effective_no_exists,
        touch_last_update=touch_last_update,
    )
    return {
        key: value
        for key, value in recomputed.items()
        if getattr(latest, key, None) != value
    }

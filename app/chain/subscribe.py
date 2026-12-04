import copy
import json
import random
import re
import threading
import time
from datetime import datetime
from typing import Any, Callable, Dict, List, Optional, Union, Tuple

from app import schemas
from app.chain import ChainBase
from app.chain.download import DownloadChain
from app.chain.media import MediaChain
from app.chain.mediaserver import MediaServerChain
from app.chain.search import SearchChain
from app.chain.tmdb import TmdbChain
from app.chain.torrents import TorrentsChain
from app.core.config import settings, global_vars
from app.core.context import TorrentInfo, Context, MediaInfo
from app.core.event import eventmanager, Event
from app.core.meta import MetaBase
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.meta.streamingplatform import StreamingPlatforms
from app.core.meta.words import WordsMatcher
from app.core.metainfo import MetaInfo
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models.subscribe import Subscribe
from app.db.site_oper import SiteOper
from app.db.subscribe_oper import SubscribeOper
from app.db.systemconfig_oper import SystemConfigOper
from app.helper.interaction import (
    SlashInteractionManager,
    build_navigation_buttons,
    format_markdown_table,
    page_items,
    supports_interaction_buttons,
    supports_markdown,
    update_or_post_message,
)
from app.helper.discover_helper import async_resolve_external_media, resolve_external_media
from app.helper.mediaserver import MediaServerHelper
from app.helper.server import MoviePilotServerHelper
from app.helper.torrent import TorrentHelper, normalize_filter_pattern
from app.log import logger
from app.schemas import (MediaRecognizeConvertEventData, MediaServerQueryError,
                         SubscribeEpisodesRefreshEventData,
                         SubscribeCompletionCheckEventData)
from app.schemas.event import SubscribeModifiedEventData, SubscribeInterceptEventData
from app.schemas.subscribe import compute_subscribe_version_total_episode
from app.schemas.types import (
    MediaType,
    SystemConfigKey,
    MessageChannel,
    NotificationType,
    EventType,
    ChainEventType,
    ContentType,
    media_type_from_agent,
)
from app.utils.media import (
    MEDIA_SOURCE_ID_FIELDS,
    build_media_key,
    normalize_media_source,
    parse_media_key,
    resolve_media_identity,
)

subscribe_interaction_manager = SlashInteractionManager()


def _resolve_subscribe_media_type(value: Optional[object]) -> Optional[MediaType]:
    """
    将订阅中的中文或英文媒体类型统一解析为 MediaType 枚举。
    """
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


def build_subscribe_meta(subscribe: Subscribe) -> MetaBase:
    """
    按订阅对象构造主程序链路共用的 MetaInfo。
    """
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
    """
    校验订阅名称和类型并构造基础元数据；名称为空白或类型非法时返回 None。
    """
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
    """
    在远端媒体识别不可用时，依据订阅记录构造最小媒体信息供本地库与媒体服务器匹配。
    """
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


def _recognition_candidates(
    torrents: Dict[str, List[Context]],
    subscribes: List[Subscribe],
) -> Dict[str, List[Context]]:
    """
    外部重识别前按当前活动订阅的明确类型和标题季号裁剪未知身份候选。

    自定义识别词可能改变类型和季号，因此保留完整候选；未知类型、未标季和已识别身份
    的候选同样保留，不以预筛替代严格身份匹配。
    """
    if not subscribes:
        return {}
    if any(getattr(subscribe, "custom_words", None) for subscribe in subscribes):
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
            if any(
                (not media_type or not target_type or media_type == target_type)
                and (not seasons or season is None or season in seasons)
                for target_type, season in scopes
            ):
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
        # media_id 原值兜底:存量数据可能保存了带前缀形态(如 "tmdb:94664"),
        # 而缺失结果字典正是以该前缀形态为键。
        subscribe.media_id if isinstance(subscribe.media_id, str) and ":" in subscribe.media_id else None,
        subscribe.tmdbid,
        subscribe.doubanid,
        subscribe.bangumiid,
        subscribe.anilistid,
    ]
    return [candidate for candidate in candidates if candidate not in (None, "")]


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
        and not subscribe.best_version
        and not subscribe.skip_library_check
    )


def merge_subscribe_version_settings(subscribe: Subscribe, rule: dict) -> dict:
    """用版本完整快照构造运行参数，不回退到其它版本。"""
    settings = rule.get("settings") if isinstance(rule, dict) else None
    if not isinstance(settings, dict):
        return {}
    return dict(settings)


def match_version_rule(context: Context, rule: dict) -> bool:
    """联合组字面规则要求成员全部参与且顺序不限，其余规则保留正则匹配。"""
    release_group = rule.get("release_group") if isinstance(rule, dict) else None
    if not release_group:
        return True
    resource_team = getattr(getattr(context, "meta_info", None), "resource_team", None)
    if not resource_team:
        resource_team = getattr(getattr(context, "torrent_info", None), "resource_team", None)
    if not resource_team:
        return False
    try:
        if re.fullmatch(r"[\w -]+(?:[@&][\w -]+)+", release_group):
            required_groups = {group.strip().casefold() for group in re.split(r"[@&]", release_group)}
            if "" in required_groups:
                return False
            members = {group.strip().casefold() for group in re.split(r"[@&]", str(resource_team))}
            if required_groups.issubset(members):
                return True
            for source in (getattr(context, "meta_info", None), getattr(context, "torrent_info", None)):
                for candidate in (getattr(source, "org_string", None), getattr(source, "title", None)):
                    original_group = ReleaseGroupsMatcher.original_joint_group(candidate, str(resource_team))
                    if original_group:
                        original_members = {
                            group.strip().casefold() for group in re.split(r"[@&]", original_group)
                        }
                        if required_groups.issubset(original_members):
                            return True
            return False
        return bool(re.search(release_group, str(resource_team)))
    except re.error:
        logger.warning("跳过非法版本制作组正则: %s", release_group)
        return False


def build_subscribe_version_view(subscribe: Subscribe, rule: dict) -> Subscribe:
    """构造版本独立运行视图，设置和进度都不回退到兄弟版本。"""
    view = copy.copy(subscribe)
    version_settings = merge_subscribe_version_settings(subscribe, rule)
    for key, value in version_settings.items():
        # keyword 属于媒体搜索身份而非版本过滤策略,版本编辑器也无此入口;
        # 快照中的空值必须继承订阅级关键词,否则订阅级 keyword 永远无法生效
        if key == "keyword" and not value:
            continue
        if key == "total_episode":
            continue
        if hasattr(view, key):
            setattr(view, key, copy.deepcopy(value))
    view.total_episode = compute_subscribe_version_total_episode(subscribe, rule)
    progress = (subscribe.version_progress or {}).get(str(rule.get("id")), {})
    if isinstance(progress, dict):
        for key in ("state", "last_update", "lack_episode", "note", "current_priority", "episode_priority"):
            if key in progress:
                setattr(view, key, copy.deepcopy(progress[key]))
        view._known_episodes = copy.deepcopy(progress.get("known_episodes"))
    view._version_parent = subscribe
    view._version_rule = rule
    view._version_rule_id = str(rule.get("id"))
    return view


# 二级分类订阅规则可覆盖的订阅字段
SUBSCRIBE_CATEGORY_RULE_FIELDS = (
    "quality", "resolution", "effect", "include", "exclude", "sites", "downloader", "save_path", "filter_groups",
)
# 下载回填支持的订阅字段
SUBSCRIBE_BACKFILL_FIELDS = ("resolution", "quality", "effect", "web_source", "include", "sites")
# 回填值必须与订阅编辑页下拉选项的取值完全一致，界面才能显示为选中；按顺序取首个命中
_BACKFILL_RESOLUTIONS = (
    (re.compile(r"4K|2160[pi]|x2160", re.IGNORECASE), "4K|2160p|x2160"),
    (re.compile(r"1080[pi]|x1080", re.IGNORECASE), "1080[pi]|x1080"),
    (re.compile(r"720[pi]|x720", re.IGNORECASE), "720[pi]|x720"),
)
_BACKFILL_QUALITIES = (
    (re.compile(r"Remux", re.IGNORECASE), "Remux"),
    (re.compile(r"UHD|UltraHD", re.IGNORECASE), "UHD|UltraHD"),
    (re.compile(r"Blu-?Ray", re.IGNORECASE), "Blu-?Ray"),
    (re.compile(r"WEB-?DL|WEB-?RIP", re.IGNORECASE), "WEB-?DL|WEB-?RIP"),
    (re.compile(r"HDTV", re.IGNORECASE), "HDTV"),
)
_BACKFILL_EFFECTS = (
    (re.compile(r"Dolby[\s.]*Vision|DOVI|\bDV\b", re.IGNORECASE), r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+"),
    (re.compile(r"HDR", re.IGNORECASE), r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"),
    (re.compile(r"SDR", re.IGNORECASE), r"[\s.]+SDR[\s.]+"),
)


def match_subscribe_category_rule(mtype: MediaType, category: Optional[str],
                                  rules: Optional[List[dict]]) -> Optional[dict]:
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

def build_subscribe_backfill(subscribe: Subscribe, context: Context, fields: Optional[List[str]],
                             rss_sites: Optional[List[int]]) -> dict:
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
    update = {}
    if "resolution" in fields and not subscribe.resolution:
        value = _match_backfill_option(getattr(meta, "resource_pix", None), _BACKFILL_RESOLUTIONS)
        if value:
            update["resolution"] = value
    if "quality" in fields and not subscribe.quality:
        value = _match_backfill_option(getattr(meta, "resource_type", None), _BACKFILL_QUALITIES)
        if value:
            update["quality"] = value
    if "effect" in fields and not subscribe.effect:
        value = _match_backfill_option(getattr(meta, "resource_effect", None), _BACKFILL_EFFECTS)
        if value:
            update["effect"] = value
    if ("web_source" in fields or "include" in fields) and not subscribe.include:
        # 流媒体平台、自定义占位符与制作组按字面匹配，转义正则特殊字符
        web_source = _extract_backfill_web_source(meta, torrent) if "web_source" in fields else None
        customization = getattr(meta, "customization", None) if "include" in fields else None
        team = getattr(meta, "resource_team", None) if "include" in fields else None
        parts = [re.escape(item) for item in (web_source, customization, team) if item]
        if parts:
            update["include"] = ".+".join(parts)
    if "sites" in fields and not subscribe.sites and torrent and torrent.site:
        if not rss_sites or torrent.site in rss_sites:
            update["sites"] = [torrent.site]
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

def build_subscribe_version_progress(subscribe: Subscribe, completed: Optional[bool] = None) -> dict:
    """从版本运行视图提取只属于该版本的事实快照。"""
    return {
        "state": subscribe.state,
        "last_update": subscribe.last_update,
        "lack_episode": subscribe.lack_episode,
        "total_episode": subscribe.total_episode,
        "episode_group": subscribe.episode_group,
        "note": copy.deepcopy(subscribe.note),
        "known_episodes": copy.deepcopy(getattr(subscribe, "_known_episodes", None))
        if _version_uses_library(subscribe) else None,
        "current_priority": subscribe.current_priority,
        "episode_priority": copy.deepcopy(subscribe.episode_priority or {}),
        "decision_summary": copy.deepcopy(getattr(subscribe, "decision_summary", None)),
        "completed": SubscribeChain.is_subscribe_complete(subscribe) if completed is None else completed,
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
        start = subscribe.start_episode or 1
        end = subscribe.total_episode or start
        target = f"S{int(subscribe.season or 1):02d}E{start:02d}-E{end:02d}"
    else:
        target = subscribe.name
    return {
        "target": target,
        "searched": searched,
        "matched": matched,
        "downloaded": downloaded,
        "result": result,
        "reason": reason,
        "updated_at": datetime.now().strftime('%Y-%m-%d %H:%M:%S'),
    }

class SubscribeChain(ChainBase):
    """
    订阅管理处理链。

    订阅链路同时服务电影、普通电视剧、分集洗版和全集洗版。普通电视剧订阅与
    分集洗版共享按集事实：note 表示目标集已经存在或已经下载，
    episode_priority 表示每集已知下载质量；二者可以互相切换。current_priority
    表示当前洗版模式的资源准入基线：分集洗版按目标范围内的最低按集优先级派生，
    全集洗版由下载层确认完整覆盖后按整包优先级维护。

    实现上保持三个入口分离：下载事实入口写 note / episode_priority，并在确认
    全集覆盖时写全集 current_priority；progress 刷新入口计算 lack_episode，且仅
    分集洗版从按集事实派生 current_priority；完成入口只根据当前模式的最终事实
    和完成策略收敛订阅状态。电影没有按集事实，电影洗版的 current_priority 由
    电影下载优先级 writer 单独维护。
    """

    _rlock = threading.RLock()
    # 避免莫名原因导致长时间持有锁
    _LOCK_TIMOUT = 3600 * 2
    _button_page_size = 6
    _text_page_size = 10

    @staticmethod
    def __normalize_episode_priority(episode_priority: Optional[dict]) -> Dict[str, int]:
        """
        归一化按集洗版优先级状态。
        """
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

    @classmethod
    def __get_episode_priority(cls, subscribe: Subscribe,
                               total_episode: Optional[int] = None) -> Dict[str, int]:
        """
        获取订阅按集洗版优先级状态。
        """
        episode_priority = cls.__normalize_episode_priority(subscribe.episode_priority)
        if episode_priority:
            return episode_priority

        if (
                subscribe.best_version
                and not cls.__is_full_best_version_enabled(subscribe)
                and subscribe.type == MediaType.TV.value
                and subscribe.current_priority is not None
        ):
            target_episodes = cls.__get_best_version_target_episodes(subscribe, total_episode=total_episode)
            return {
                str(episode): int(subscribe.current_priority)
                for episode in target_episodes
            }
        return {}

    @classmethod
    def get_episode_priority(cls, subscribe: Subscribe) -> Dict[str, int]:
        """
        对外暴露按集洗版优先级状态。
        """
        return cls.__get_episode_priority(subscribe)

    @classmethod
    def __get_best_version_target_episodes(cls, subscribe: Subscribe,
                                           total_episode: Optional[int] = None) -> List[int]:
        """
        获取洗版订阅目标剧集范围。
        """
        if subscribe.type != MediaType.TV.value:
            return []

        start_episode = subscribe.start_episode or 1
        total_episode = total_episode or subscribe.total_episode or 0
        if total_episode < start_episode:
            return []
        return list(range(start_episode, total_episode + 1))

    @classmethod
    def __get_downloaded_best_version_episodes(cls, subscribe: Subscribe,
                                               total_episode: Optional[int] = None) -> List[int]:
        """
        获取洗版订阅目标范围内已下载到任意版本的剧集。

        分集洗版的完成态要求 priority==100，但订阅目标满足查询有时只需要确认
        目标集是否已下载过任意版本，因此这里按 note 与 episode_priority>0 统计。
        """
        if subscribe.type != MediaType.TV.value:
            return []

        start_episode = subscribe.start_episode or 1
        total_episode = total_episode or subscribe.total_episode or 0
        if total_episode < start_episode:
            return []
        target_episodes = set(range(start_episode, total_episode + 1))
        downloaded = set()
        for episode in subscribe.note or []:
            try:
                episode_number = int(episode)
            except (TypeError, ValueError):
                continue
            if episode_number in target_episodes:
                downloaded.add(episode_number)
        for episode, priority in cls.__get_episode_priority(subscribe, total_episode=total_episode).items():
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

    @classmethod
    def __get_pending_best_version_episodes_with_priority(
            cls,
            subscribe: Subscribe,
            episode_priority: Optional[dict] = None,
            total_episode: Optional[int] = None,
    ) -> List[int]:
        """
        使用指定按集优先级状态获取当前仍需继续洗版的剧集。
        """
        target_episodes = cls.__get_best_version_target_episodes(subscribe, total_episode=total_episode)
        if not target_episodes:
            return []

        if episode_priority is None:
            normalized = cls.__get_episode_priority(subscribe, total_episode=total_episode)
        else:
            normalized = cls.__normalize_episode_priority(episode_priority)
        return [episode for episode in target_episodes if normalized.get(str(episode)) != 100]

    @classmethod
    def _get_pending_best_version_episodes(cls, subscribe: Subscribe,
                                           total_episode: Optional[int] = None) -> List[int]:
        """
        获取当前仍需继续洗版的剧集。
        """
        return cls.__get_pending_best_version_episodes_with_priority(subscribe, total_episode=total_episode)

    @staticmethod
    def __get_version_known_episodes(
            subscribe: Subscribe,
            no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]],
    ) -> Optional[List[int]]:
        """成功查库时记录明确已满足集号，未知结果沿用上次成功快照。"""
        if no_exists is None:
            return getattr(subscribe, "_known_episodes", None)
        target = set(range(subscribe.start_episode or 1, (subscribe.total_episode or 0) + 1))
        left_seasons = next(
            (no_exists[key] for key in _subscribe_media_keys(subscribe) if key in no_exists), {},
        )
        for season_info in left_seasons.values():
            if season_info.season == subscribe.season:
                # 缺集协议中的空 episodes 表示整季缺失，不能解释为全季已存在。
                missing = set(season_info.episodes) if season_info.episodes else target
                return sorted(target - missing)
        return sorted(target)

    @classmethod
    def compute_lack_episode(
            cls,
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

        if getattr(subscribe, "_version_rule_id", None) and not subscribe.best_version:
            version_total = subscribe.total_episode or 0
            version_start = subscribe.start_episode or 1
            if not version_total or version_total < version_start:
                return 0
            version_target = set(range(version_start, version_total + 1))
            version_downloaded = set()
            known = cls.__get_version_known_episodes(subscribe, no_exists) if _version_uses_library(subscribe) else []
            for episode in list(subscribe.note or []) + list(known or []):
                try:
                    episode_number = int(episode)
                except (TypeError, ValueError):
                    continue
                if episode_number in version_target:
                    version_downloaded.add(episode_number)
            return len(version_target - version_downloaded)

        if not subscribe.best_version:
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
        if not total_episode:
            return 0
        start_episode = subscribe.start_episode or 1
        if total_episode < start_episode:
            return 0

        target_episodes = set(range(start_episode, total_episode + 1))
        downloaded: set = set()
        for episode in subscribe.note or []:
            try:
                episode_number = int(episode)
            except (TypeError, ValueError):
                continue
            if episode_number in target_episodes:
                downloaded.add(episode_number)
        for episode, priority in cls.__get_episode_priority(subscribe).items():
            try:
                if float(priority) <= 0:
                    continue
                episode_number = int(episode)
            except (TypeError, ValueError):
                continue
            if episode_number in target_episodes:
                downloaded.add(episode_number)
        return len(target_episodes - downloaded)

    @classmethod
    def get_best_version_current_priority(
            cls,
            subscribe: Subscribe,
            episode_priority: Optional[dict] = None,
    ) -> int:
        """
        获取洗版订阅当前优先级状态。
        """
        if not subscribe.best_version or subscribe.type != MediaType.TV.value:
            return subscribe.current_priority or 0
        if cls.__is_full_best_version_enabled(subscribe):
            return subscribe.current_priority or 0

        target_episodes = cls.__get_best_version_target_episodes(subscribe)
        if not target_episodes:
            return subscribe.current_priority or 0

        if episode_priority is None:
            normalized = cls.__get_episode_priority(subscribe)
        else:
            normalized = cls.__normalize_episode_priority(episode_priority)
        return min(
            (normalized.get(str(episode), 0) for episode in target_episodes),
            default=0,
        )

    @classmethod
    def __prepare_best_version_total_expansion_fields(
            cls,
            subscribe: Subscribe,
            total_episode: int,
    ) -> Dict[str, Any]:
        """
        准备洗版电视剧总集数扩展后需要写库的字段。

        该方法会同步传入对象上的 total_episode / episode_priority，方便同一链路后续
        按最终快照继续计算进度；实际数据库写入由调用方统一执行。
        """
        update_data: Dict[str, Any] = {"total_episode": total_episode}
        old_total_episode = subscribe.total_episode or 0
        subscribe.total_episode = total_episode

        if subscribe.best_version and subscribe.type == MediaType.TV.value:
            episode_priority = cls.__get_episode_priority(
                subscribe,
                total_episode=old_total_episode,
            )
            if (
                    not cls.__is_full_best_version_enabled(subscribe)
                    and not episode_priority
                    and subscribe.current_priority is not None
            ):
                episode_priority = {
                    str(episode): int(subscribe.current_priority)
                    for episode in cls.__get_best_version_target_episodes(
                        subscribe,
                        total_episode=old_total_episode,
                    )
                }
            subscribe.episode_priority = episode_priority
            update_data["episode_priority"] = episode_priority
            if cls.__is_full_best_version_enabled(subscribe):
                subscribe.current_priority = 0
                update_data["current_priority"] = 0

        update_data.update(cls.__prepare_subscribe_progress_fields(subscribe=subscribe, no_exists={}))
        return update_data

    @classmethod
    def __prepare_best_version_total_change_fields(
            cls,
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
        target_episodes = set(cls.__get_best_version_target_episodes(
            subscribe,
            total_episode=total_episode,
        ))
        episode_priority = cls.__get_episode_priority(
            subscribe,
            total_episode=old_total_episode,
        )
        filtered_priority = {
            str(episode): priority
            for episode, priority in episode_priority.items()
            if int(episode) in target_episodes
        }
        subscribe.total_episode = total_episode
        subscribe.episode_priority = filtered_priority
        if cls.__is_full_best_version_enabled(subscribe):
            current_priority = 0 if total_episode > old_total_episode else subscribe.current_priority
        else:
            current_priority = 0 if not target_episodes else cls.get_best_version_current_priority(
                subscribe,
                episode_priority=filtered_priority,
            )
        subscribe.current_priority = current_priority
        update_data["episode_priority"] = filtered_priority
        update_data["current_priority"] = current_priority
        update_data.update(cls.__prepare_subscribe_progress_fields(subscribe=subscribe, no_exists={}))
        return update_data

    @classmethod
    def __prepare_total_episode_change_fields(
            cls,
            subscribe: Subscribe,
            total_episode: int,
            old_total_episode: int,
    ) -> Dict[str, Any]:
        """
        准备已有订阅总集数持久化字段，并同步内存对象上的总集数快照。
        """
        if subscribe.best_version and subscribe.type == MediaType.TV.value:
            return cls.__prepare_best_version_total_change_fields(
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

    @classmethod
    def __is_best_version_complete(cls, subscribe: Subscribe) -> bool:
        """
        判断洗版订阅是否已完成。
        """
        if not subscribe.best_version:
            return False
        if subscribe.type != MediaType.TV.value:
            return subscribe.current_priority == 100
        if cls.__is_full_best_version_enabled(subscribe):
            return subscribe.current_priority == 100

        target_episodes = cls.__get_best_version_target_episodes(subscribe)
        if not target_episodes:
            return subscribe.current_priority == 100

        episode_priority = cls.__get_episode_priority(subscribe)
        return all(episode_priority.get(str(episode)) == 100 for episode in target_episodes)

    @classmethod
    def is_best_version_complete(cls, subscribe: Subscribe) -> bool:
        """对外暴露洗版完成判断。"""
        return cls.__is_best_version_complete(subscribe)

    @classmethod
    def is_subscribe_complete(cls, subscribe: Subscribe) -> bool:
        """返回普通订阅或洗版订阅的当前完成事实。"""
        if subscribe.best_version:
            return cls.__is_best_version_complete(subscribe)
        if subscribe.type == MediaType.MOVIE.value:
            return bool(subscribe.note)
        if subscribe.type == MediaType.TV.value:
            return (subscribe.lack_episode or 0) == 0
        return False

    @classmethod
    def __is_best_version_complete_with_priority(
            cls,
            subscribe: Subscribe,
            episode_priority: Optional[dict] = None,
    ) -> bool:
        """
        使用指定按集优先级状态判断洗版是否已完成。
        """
        if not subscribe.best_version:
            return False
        if subscribe.type != MediaType.TV.value:
            return subscribe.current_priority == 100
        if cls.__is_full_best_version_enabled(subscribe):
            return subscribe.current_priority == 100

        target_episodes = cls.__get_best_version_target_episodes(subscribe)
        if not target_episodes:
            return subscribe.current_priority == 100

        return not cls.__get_pending_best_version_episodes_with_priority(subscribe, episode_priority)

    @staticmethod
    def __get_downloaded_episodes(downloads: Optional[List[Context]]) -> List[int]:
        """
        获取本次下载实际涉及的剧集。
        """
        if not downloads:
            return []

        downloaded_episodes = set()
        for context in downloads:
            selected_episodes = getattr(context, "selected_episodes", None)
            if selected_episodes is None:
                selected_episodes = context.meta_info.episode_list if context.meta_info else []
            for episode in selected_episodes or []:
                try:
                    downloaded_episodes.add(int(episode))
                except (TypeError, ValueError):
                    continue
        return sorted(downloaded_episodes)

    @classmethod
    def __get_best_version_completed_episodes(cls, subscribe: Subscribe) -> List[int]:
        """
        获取已完成洗版的剧集。
        """
        episode_priority = cls.__get_episode_priority(subscribe)
        target_episodes = set(cls.__get_best_version_target_episodes(subscribe))
        return sorted(
            int(episode) for episode, priority in episode_priority.items()
            if str(episode).isdigit() and int(episode) in target_episodes and priority == 100
        )

    @classmethod
    def __get_best_version_interested_episodes(
            cls,
            subscribe: Subscribe,
            context: Context,
            priority: int,
    ) -> List[int]:
        """
        获取当前资源中仍值得继续洗版的剧集。
        """
        if subscribe.type != MediaType.TV.value:
            return []

        target_episodes = set(cls.__get_best_version_target_episodes(subscribe))
        if not target_episodes:
            return []

        selected_episodes = getattr(context, "selected_episodes", None)
        if selected_episodes is None:
            selected_episodes = context.meta_info.episode_list if context.meta_info else []
        if not selected_episodes:
            episode_priority = cls.__get_episode_priority(subscribe)
            return sorted([
                episode for episode in target_episodes
                if episode_priority.get(str(episode)) is None or priority > episode_priority.get(str(episode))
            ])

        episode_priority = cls.__get_episode_priority(subscribe)
        interested = []
        for episode in selected_episodes:
            try:
                episode_num = int(episode)
            except (TypeError, ValueError):
                continue
            if episode_num not in target_episodes:
                continue
            current_priority = episode_priority.get(str(episode_num))
            if current_priority is None or priority > current_priority:
                interested.append(episode_num)
        return sorted(set(interested))

    @classmethod
    def __prepare_best_version_tv_candidate(
            cls,
            subscribe: Subscribe,
            context: Context,
            priority: int,
    ) -> bool:
        """
        校验电视剧洗版候选，并为分集模式设置允许下载的剧集范围。

        全集模式按当前准入基线筛选；分集模式设置能严格提升质量的目标集范围。
        """
        if cls.__is_full_best_version_enabled(subscribe):
            try:
                return int(priority or 0) > int(subscribe.current_priority or 0)
            except (TypeError, ValueError):
                return False

        interested_episodes = cls.__get_best_version_interested_episodes(
            subscribe=subscribe,
            context=context,
            priority=priority,
        )
        if not interested_episodes:
            return False
        context.allowed_episodes = set(interested_episodes)
        return True

    @classmethod
    def __is_full_best_version_enabled(cls, subscribe: Subscribe) -> bool:
        """
        判断当前订阅是否启用了电视剧全集洗版。
        """
        return (
                bool(subscribe.best_version_full)
                and bool(subscribe.best_version)
                and subscribe.type == MediaType.TV.value
        )

    @classmethod
    def __is_full_season_resource(cls, meta: MetaBase, subscribe: Subscribe) -> bool:
        """
        判断候选资源是否覆盖订阅目标全集范围。
        """
        season_list = meta.season_list or [1]
        if len(season_list) != 1:
            return False
        if subscribe.season is not None and season_list[0] != subscribe.season:
            return False

        episodes = meta.episode_list
        if not episodes:
            # 资源未标出单集时按整季包处理，后续下载前仍会解析种子文件确认完整性。
            return True

        target_episodes = set(cls.__get_best_version_target_episodes(subscribe))
        if not target_episodes:
            return False
        return target_episodes.issubset(set(episodes))

    @classmethod
    def __is_full_season_best_version_resource(cls, meta: MetaBase, subscribe: Subscribe) -> bool:
        """
        判断候选资源是否符合全集洗版资源约束。
        """
        if not cls.__is_full_best_version_enabled(subscribe):
            return True

        return cls.__is_full_season_resource(meta=meta, subscribe=subscribe)

    @classmethod
    def __should_prefer_full_pack_for_episode_best_version(
            cls,
            subscribe: Subscribe,
            priority: int,
    ) -> bool:
        """
        判断分集洗版是否应优先下载整包。

        整包优先级必须严格高于每个目标集；否则交回按集路径，只下载能提升质量的集。
        """
        if (
                subscribe.type != MediaType.TV.value
                or cls.__is_full_best_version_enabled(subscribe)
        ):
            return False

        target_episodes = cls.__get_best_version_target_episodes(subscribe)
        if not target_episodes:
            return False

        try:
            resource_priority = int(priority or 0)
        except (TypeError, ValueError):
            resource_priority = 0

        episode_priority = cls.__get_episode_priority(subscribe)
        return all(
            resource_priority > episode_priority.get(str(episode), 0)
            for episode in target_episodes
        )

    @classmethod
    def __build_full_pack_first_no_exists(
            cls,
            subscribe: Subscribe,
            mediakey: Union[int, str],
    ) -> Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """
        构造分集洗版优先全集时使用的整季缺失范围。
        """
        if (
                not subscribe.best_version
                or cls.__is_full_best_version_enabled(subscribe)
                or subscribe.type != MediaType.TV.value
        ):
            return None

        target_episodes = cls.__get_best_version_target_episodes(subscribe)
        if not target_episodes:
            return None

        return {
            mediakey: {
                subscribe.season: schemas.NotExistMediaInfo(
                    season=subscribe.season,
                    episodes=[],
                    total_episode=subscribe.total_episode,
                    start_episode=subscribe.start_episode or 1,
                    require_complete_coverage=True,
                )
            }
        }

    def __download_best_version_with_full_pack_first(
            self,
            contexts: List[Context],
            no_exists: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
            subscribe: Subscribe,
            mediakey: Union[int, str],
            username: Optional[str] = None,
            save_path: Optional[str] = None,
            downloader: Optional[str] = None,
            source: Optional[str] = None,
            version_rule_id: Optional[str] = None,
            version_settings: Optional[dict] = None,
    ) -> Tuple[List[Context], Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """
        TV 分集洗版先尝试覆盖目标范围的全集资源，失败后回退到按集下载。
        """
        full_pack_no_exists = self.__build_full_pack_first_no_exists(subscribe=subscribe, mediakey=mediakey)
        full_season_contexts = [
            context for context in contexts
            if context.media_info.type == MediaType.TV
               and self.__is_full_season_resource(meta=context.meta_info, subscribe=subscribe)
        ] if full_pack_no_exists else []
        target_episodes = self.__get_best_version_target_episodes(subscribe)
        target_range = f"{target_episodes[0]}-{target_episodes[-1]}" if target_episodes else "empty"
        episode_priority_gate = self.__get_episode_priority(subscribe)
        full_pack_contexts = []
        for context in full_season_contexts:
            candidate_priority = context.torrent_info.pri_order
            accepted = self.__should_prefer_full_pack_for_episode_best_version(
                subscribe=subscribe,
                priority=candidate_priority,
            )
            logger.info(
                f"{subscribe.name} 整包候选优先级判断：candidate_priority={candidate_priority}，"
                f"episode_priority={episode_priority_gate}，target_range={target_range}，"
                f"decision={'accept' if accepted else 'reject'}"
            )
            if accepted:
                full_pack_contexts.append(context)

        if full_season_contexts and not full_pack_contexts:
            logger.info(f"{subscribe.name} 全集候选优先级未高于全部目标集，回退到分集洗版")

        if full_pack_contexts:
            logger.info(f"{subscribe.name} 分集洗版优先尝试全集资源，共匹配到 {len(full_pack_contexts)} 个候选")
            downloads, lefts = DownloadChain().batch_download(
                contexts=full_pack_contexts,
                no_exists=full_pack_no_exists,
                username=username,
                version_rule_id=version_rule_id,
                version_settings=version_settings or subscribe.to_dict(),
                save_path=save_path,
                downloader=downloader,
                source=source,
                custom_words=subscribe.custom_words,
                subscribe_id=subscribe.id,
            )
            if downloads:
                return downloads, lefts
            logger.info(f"{subscribe.name} 未下载到全集资源，回退到分集洗版")

        return DownloadChain().batch_download(
            contexts=contexts,
            no_exists=no_exists,
            username=username,
            save_path=save_path,
            downloader=downloader,
            source=source,
            custom_words=subscribe.custom_words,
            subscribe_id=subscribe.id,
            version_rule_id=version_rule_id,
            version_settings=version_settings or subscribe.to_dict(),
        )

    @staticmethod
    def __get_event_media(_mediaid: str, _meta: MetaBase) -> Optional[MediaInfo]:
        """
        广播事件解析媒体信息
        """
        event_data = MediaRecognizeConvertEventData(
            mediaid=_mediaid,
            convert_type=settings.RECOGNIZE_SOURCE
        )
        event = eventmanager.send_event(ChainEventType.MediaRecognizeConvert, event_data)
        # 使用事件返回的上下文数据
        if event and event.event_data:
            event_data: MediaRecognizeConvertEventData = event.event_data
            if event_data.media_dict:
                mediachain = MediaChain()
                new_id = event_data.media_dict.get("id")
                if new_id is not None and event_data.convert_type:
                    return mediachain.recognize_media(
                        meta=_meta,
                        source=event_data.convert_type,
                        mediaid=str(new_id),
                    )
        return None

    @staticmethod
    async def __async_get_event_meida(_mediaid: str, _meta: MetaBase) -> Optional[MediaInfo]:
        """
        广播事件解析媒体信息
        """
        event_data = MediaRecognizeConvertEventData(
            mediaid=_mediaid,
            convert_type=settings.RECOGNIZE_SOURCE
        )
        event = await eventmanager.async_send_event(ChainEventType.MediaRecognizeConvert, event_data)
        # 使用事件返回的上下文数据
        if event and event.event_data:
            event_data: MediaRecognizeConvertEventData = event.event_data
            if event_data.media_dict:
                mediachain = MediaChain()
                new_id = event_data.media_dict.get("id")
                if new_id is not None and event_data.convert_type:
                    return await mediachain.async_recognize_media(
                        meta=_meta,
                        source=event_data.convert_type,
                        mediaid=str(new_id),
                    )
        return None

    def __get_category_rule(self, mediainfo: MediaInfo, **kwargs) -> Optional[dict]:
        """
        查找与待添加订阅二级分类匹配的分类订阅规则。
        订阅指定了自定义分类时以其为准，否则使用识别出的二级分类。
        """
        category = kwargs.get("media_category") or getattr(mediainfo, "category", None)
        rule = match_subscribe_category_rule(
            mtype=mediainfo.type,
            category=category,
            rules=SystemConfigOper().get(SystemConfigKey.SubscribeCategoryRules),
        )
        if rule:
            logger.info(f"{mediainfo.title_year} 二级分类 {category} 命中分类订阅规则")
        return rule

    def __get_default_kwargs(self, mtype: MediaType, category_rule: Optional[dict] = None,
                             media_name: Optional[str] = None, **kwargs) -> dict:
        """
        获取订阅默认配置，优先级：显式传入 > 二级分类订阅规则 > 电影/电视剧默认订阅规则
        :param mtype: 媒体类型
        :param category_rule: 命中的二级分类订阅规则
        :param media_name: 媒体名称（含年份），用于替换保存路径中的 {name}
        :return: 订阅配置
        """
        rule = category_rule or {}

        def _default(key: str) -> Any:
            if key in SUBSCRIBE_CATEGORY_RULE_FIELDS and rule.get(key):
                value = rule.get(key)
                if key == "save_path" and media_name:
                    value = str(value).replace("{name}", media_name)
                return value
            return self.__get_default_subscribe_config(mtype, key)

        return {
            'quality': _default("quality") if not kwargs.get("quality") else kwargs.get("quality"),
            'resolution': _default("resolution") if not kwargs.get("resolution") else kwargs.get("resolution"),
            'effect': _default("effect") if not kwargs.get("effect") else kwargs.get("effect"),
            'include': _default("include") if not kwargs.get("include") else kwargs.get("include"),
            'exclude': _default("exclude") if not kwargs.get("exclude") else kwargs.get("exclude"),
            'best_version': _default("best_version")
            if kwargs.get("best_version") is None else kwargs.get("best_version"),
            'best_version_full': _default("best_version_full")
            if kwargs.get("best_version_full") is None else kwargs.get("best_version_full"),
            'search_imdbid': _default("search_imdbid") if not kwargs.get(
                "search_imdbid") else kwargs.get("search_imdbid"),
            'skip_library_check': _default("skip_library_check")
            if kwargs.get("skip_library_check") is None else kwargs.get("skip_library_check"),
            'sites': _default("sites") or None if not kwargs.get("sites") else kwargs.get("sites"),
            'downloader': _default("downloader") if not kwargs.get("downloader") else kwargs.get("downloader"),
            'save_path': _default("save_path") if not kwargs.get("save_path") else kwargs.get("save_path"),
            'filter_groups': _default("filter_groups") if not kwargs.get(
                "filter_groups") else kwargs.get("filter_groups")
        }

    def add(self, title: str, year: str,
            mtype: MediaType = None,
            tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None,
            mediaid: Optional[str] = None,
            episode_group: Optional[str] = None,
            season: Optional[int] = None,
            channel: MessageChannel = None,
            source: Optional[str] = None,
            userid: Optional[str] = None,
            username: Optional[str] = None,
            message: Optional[bool] = True,
            exist_ok: Optional[bool] = False,
            anilistid: Optional[int] = None,
            media_source: Optional[str] = None,
            media_id: Optional[str] = None,
            **kwargs) -> Tuple[Optional[int], str]:
        """
        识别媒体信息并添加订阅
        """
        skip_intercept = bool(kwargs.pop("_skip_subscribe_intercept", False))
        result_meta = kwargs.pop("_result_meta", None)

        logger.info(f'开始添加订阅，标题：{title} ...')

        mediainfo = None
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

        if (
            media_source
            and media_source not in MEDIA_SOURCE_ID_FIELDS
            and not any((tmdbid, doubanid, bangumiid, anilistid))
        ):
            external_mediaid = mediaid or build_media_key(media_source, media_id)
            mediainfo, resolved_season = resolve_external_media(
                mediaid=external_mediaid,
                mtype=mtype,
                title=title,
                year=year,
                season=season,
                mediachain=MediaChain(),
                recognize_media_fn=self.recognize_media,
                event_mgr=eventmanager,
            )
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

        if not mediainfo:
            if any((media_id, tmdbid, doubanid, bangumiid, anilistid)):
                mediainfo = self.recognize_media(
                    meta=metainfo,
                    mtype=mtype,
                    source=media_source,
                    mediaid=media_id,
                    tmdbid=tmdbid,
                    doubanid=doubanid,
                    bangumiid=bangumiid,
                    anilistid=anilistid,
                    episode_group=episode_group,
                    cache=False,
                )
            elif mediaid:
                mediainfo = self.__get_event_media(mediaid, metainfo)

        if mediainfo and mediainfo.source != "themoviedb":
            meta = MetaInfo(mediainfo.title)
            mediainfo.title = meta.name
            if season is None:
                season = meta.begin_season

        # 明确来源时只允许在同一来源内按名称兜底，不能切换主识别源。
        if not mediainfo:
            mediainfo = MediaChain().recognize_by_meta(
                metainfo,
                source=media_source,
                episode_group=episode_group,
                obtain_images=False,
            )

        # 识别失败
        if not mediainfo:
            logger.warn(f'未识别到媒体信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}')
            return None, "未识别到媒体信息"

        # 总集数
        if mediainfo.type == MediaType.TV:
            if season is None:
                season = 1
            # 总集数
            if not kwargs.get('total_episode'):
                if not mediainfo.seasons or episode_group:
                    # 补充媒体信息
                    mediainfo = self.recognize_media(mtype=mediainfo.type,
                                                     **_media_recognize_kwargs(mediainfo),
                                                     episode_group=episode_group,
                                                     cache=False)
                    if not mediainfo:
                        logger.error(f"媒体信息识别失败！")
                        return None, "媒体信息识别失败"
                    if not mediainfo.seasons:
                        logger.error(f"媒体信息中没有季集信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}")
                        return None, "媒体信息中没有季集信息"
                current_total_episode = len(mediainfo.seasons.get(season) or [])
                # 创建场景没有旧订阅事实，仅允许外部补正未知或扩展总集数。
                total_episode = self.__apply_episodes_refresh(
                    current_total_episode, season=season, mediainfo=mediainfo,
                    tmdbid=mediainfo.tmdb_id, doubanid=mediainfo.douban_id,
                    bangumiid=mediainfo.bangumi_id, anilistid=mediainfo.anilist_id,
                    media_source=resolve_media_identity(media=mediainfo)[0],
                    media_id=resolve_media_identity(media=mediainfo)[1], scene="create")
                if current_total_episode and total_episode < current_total_episode:
                    total_episode = current_total_episode
                if not total_episode:
                    logger.error(f'未获取到总集数，标题：{title}，tmdbid：{tmdbid}, doubanid：{doubanid}')
                    return None, f"未获取到第 {season} 季的总集数"
                kwargs.update({
                    'total_episode': total_episode
                })
            # 缺失集
            if not kwargs.get('lack_episode'):
                kwargs.update({
                    'lack_episode': kwargs.get('total_episode')
                })
        else:
            # 避免season为0的问题
            season = None

        # 更新媒体图片
        self.obtain_images(mediainfo=mediainfo)
        # 合并信息
        if doubanid:
            mediainfo.douban_id = doubanid
        if bangumiid:
            mediainfo.bangumi_id = bangumiid
        if anilistid:
            mediainfo.anilist_id = anilistid

        media_source, media_id = resolve_media_identity(
            media=mediainfo, source=media_source, media_id=media_id
        )
        kwargs.update({"media_source": media_source, "media_id": media_id})

        # 添加订阅
        kwargs.update(self.__get_default_kwargs(
            mediainfo.type, category_rule=self.__get_category_rule(mediainfo, **kwargs),
            media_name=mediainfo.title_year, **kwargs))

        if not skip_intercept:
            intercept_payload = SubscribeInterceptEventData(
                username=username,
                mediainfo=mediainfo.to_dict(),
                season=season,
                episode_group=episode_group,
                payload={k: v for k, v in kwargs.items() if k != "owner_scope"},
                channel=channel,
                source=source,
                userid=str(userid) if userid is not None else None,
            )
            intercept_event = eventmanager.send_event(
                ChainEventType.SubscribeIntercept, intercept_payload
            )
            intercept_data = getattr(intercept_event, "event_data", None) or intercept_payload
            if getattr(intercept_data, "cancel", False) is True:
                pending = getattr(intercept_data, "pending_approval", False) is True
                reason = (
                    getattr(intercept_data, "reason", None)
                    or ("已提交订阅审批，等待管理员审核" if pending else "订阅请求已被拦截")
                )
                if isinstance(result_meta, dict):
                    result_meta["pending_approval"] = pending
                    result_meta["request_id"] = getattr(intercept_data, "request_id", None)
                if message and channel:
                    notice_title = (
                        f"{mediainfo.title_year} {metainfo.season} 已提交订阅审批".strip()
                        if pending
                        else f"{mediainfo.title_year} {metainfo.season} 添加订阅失败！".strip()
                    )
                    self.post_message(
                        schemas.Notification(
                            channel=channel,
                            source=source,
                            mtype=NotificationType.Subscribe,
                            title=notice_title,
                            text=reason,
                            image=mediainfo.get_poster_image(),
                            userid=userid,
                        )
                    )
                return None, reason

        # 使用订阅记录最终落库的海报，确保通知与订阅卡片使用同一张图片。
        subscribeoper = SubscribeOper()
        sid, err_msg = subscribeoper.add(mediainfo=mediainfo, season=season, username=username, **kwargs)
        subscribe_poster = mediainfo.get_poster_image()
        if sid:
            subscribe = subscribeoper.get(sid)
            subscribe_poster = (subscribe.poster if subscribe else None) or subscribe_poster
        if not sid:
            logger.error(f'{mediainfo.title_year} {err_msg}')
            if not exist_ok and message:
                # 失败发回原用户
                self.post_message(schemas.Notification(channel=channel,
                                                       source=source,
                                                       mtype=NotificationType.Subscribe,
                                                       title=f"{mediainfo.title_year} {metainfo.season} "
                                                             f"添加订阅失败！",
                                                       text=f"{err_msg}",
                                                       image=subscribe_poster,
                                                       userid=userid))
            return None, err_msg
        elif message:
            if mediainfo.type == MediaType.TV:
                link = settings.MP_DOMAIN('#/subscribe/tv?tab=mysub')
            else:
                link = settings.MP_DOMAIN('#/subscribe/movie?tab=mysub')
            # 订阅成功按规则发送消息
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    mtype=NotificationType.Subscribe,
                    ctype=ContentType.SubscribeAdded,
                    image=subscribe_poster,
                    link=link,
                    userid=userid,
                    username=username
                ),
                meta=metainfo,
                mediainfo=mediainfo,
                username=username
            )
        # 发送事件
        eventmanager.send_event(EventType.SubscribeAdded, {
            "subscribe_id": sid,
            "username": username,
            "mediainfo": mediainfo.to_dict(),
        })
        # 统计订阅
        MoviePilotServerHelper.sub_reg_async({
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
            "description": mediainfo.overview
        })
        # 返回结果
        return sid, err_msg

    async def async_add(self, title: str, year: str,
                        mtype: MediaType = None,
                        tmdbid: Optional[int] = None,
                        doubanid: Optional[str] = None,
                        bangumiid: Optional[int] = None,
                        mediaid: Optional[str] = None,
                        episode_group: Optional[str] = None,
                        season: Optional[int] = None,
                        channel: MessageChannel = None,
                        source: Optional[str] = None,
                        userid: Optional[str] = None,
                        username: Optional[str] = None,
                        message: Optional[bool] = True,
                        exist_ok: Optional[bool] = False,
                        anilistid: Optional[int] = None,
                        media_source: Optional[str] = None,
                        media_id: Optional[str] = None,
                        **kwargs) -> Tuple[Optional[int], str]:
        """
        异步识别媒体信息并添加订阅
        """
        skip_intercept = bool(kwargs.pop("_skip_subscribe_intercept", False))
        result_meta = kwargs.pop("_result_meta", None)

        logger.info(f'开始添加订阅，标题：{title} ...')

        mediainfo = None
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

        if (
            media_source
            and media_source not in MEDIA_SOURCE_ID_FIELDS
            and not any((tmdbid, doubanid, bangumiid, anilistid))
        ):
            external_mediaid = mediaid or build_media_key(media_source, media_id)
            mediainfo, resolved_season = await async_resolve_external_media(
                mediaid=external_mediaid,
                mtype=mtype,
                title=title,
                year=year,
                season=season,
                mediachain=MediaChain(),
                recognize_media_fn=self.async_recognize_media,
                event_mgr=eventmanager,
            )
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

        if not mediainfo:
            if any((media_id, tmdbid, doubanid, bangumiid, anilistid)):
                mediainfo = await self.async_recognize_media(
                    meta=metainfo,
                    mtype=mtype,
                    source=media_source,
                    mediaid=media_id,
                    tmdbid=tmdbid,
                    doubanid=doubanid,
                    bangumiid=bangumiid,
                    anilistid=anilistid,
                    episode_group=episode_group,
                    cache=False,
                )
            elif mediaid:
                mediainfo = await self.__async_get_event_meida(mediaid, metainfo)

        if mediainfo and mediainfo.source != "themoviedb":
            meta = MetaInfo(mediainfo.title)
            mediainfo.title = meta.name
            if season is None:
                season = meta.begin_season

        # 明确来源时只允许在同一来源内按名称兜底，不能切换主识别源。
        if not mediainfo:
            mediainfo = await MediaChain().async_recognize_by_meta(
                metainfo,
                source=media_source,
                episode_group=episode_group,
                obtain_images=False,
            )

        # 识别失败
        if not mediainfo:
            logger.warn(f'未识别到媒体信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}')
            return None, "未识别到媒体信息"

        # 总集数
        if mediainfo.type == MediaType.TV:
            if season is None:
                season = 1
            # 总集数
            if not kwargs.get('total_episode'):
                if not mediainfo.seasons or episode_group:
                    # 补充媒体信息
                    mediainfo = await self.async_recognize_media(mtype=mediainfo.type,
                                                                 **_media_recognize_kwargs(mediainfo),
                                                                 episode_group=episode_group,
                                                                 cache=False)
                    if not mediainfo:
                        logger.error(f"媒体信息识别失败！")
                        return None, "媒体信息识别失败"
                    if not mediainfo.seasons:
                        logger.error(f"媒体信息中没有季集信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}")
                        return None, "媒体信息中没有季集信息"
                current_total_episode = len(mediainfo.seasons.get(season) or [])
                # 创建场景没有旧订阅事实，仅允许外部补正未知或扩展总集数。
                total_episode = await self.__async_apply_episodes_refresh(
                    current_total_episode, season=season, mediainfo=mediainfo,
                    tmdbid=mediainfo.tmdb_id, doubanid=mediainfo.douban_id,
                    bangumiid=mediainfo.bangumi_id, anilistid=mediainfo.anilist_id,
                    media_source=resolve_media_identity(media=mediainfo)[0],
                    media_id=resolve_media_identity(media=mediainfo)[1], scene="create")
                if current_total_episode and total_episode < current_total_episode:
                    total_episode = current_total_episode
                if not total_episode:
                    logger.error(f'未获取到总集数，标题：{title}，tmdbid：{tmdbid}, doubanid：{doubanid}')
                    return None, f"未获取到第 {season} 季的总集数"
                kwargs.update({
                    'total_episode': total_episode
                })
            # 缺失集
            if not kwargs.get('lack_episode'):
                kwargs.update({
                    'lack_episode': kwargs.get('total_episode')
                })
        else:
            # 避免season为0的问题
            season = None

        # 更新媒体图片
        await self.async_obtain_images(mediainfo=mediainfo)
        # 合并信息
        if doubanid:
            mediainfo.douban_id = doubanid
        if bangumiid:
            mediainfo.bangumi_id = bangumiid
        if anilistid:
            mediainfo.anilist_id = anilistid

        media_source, media_id = resolve_media_identity(
            media=mediainfo, source=media_source, media_id=media_id
        )
        kwargs.update({"media_source": media_source, "media_id": media_id})
        # 添加订阅，并使用最终落库记录中的海报。
        kwargs.update(self.__get_default_kwargs(
            mediainfo.type, category_rule=self.__get_category_rule(mediainfo, **kwargs),
            media_name=mediainfo.title_year, **kwargs))
        if not skip_intercept:
            intercept_payload = SubscribeInterceptEventData(
                username=username,
                mediainfo=mediainfo.to_dict(),
                season=season,
                episode_group=episode_group,
                payload={k: v for k, v in kwargs.items() if k != "owner_scope"},
                channel=channel,
                source=source,
                userid=str(userid) if userid is not None else None,
            )
            intercept_event = await eventmanager.async_send_event(
                ChainEventType.SubscribeIntercept, intercept_payload
            )
            intercept_data = getattr(intercept_event, "event_data", None) or intercept_payload
            if getattr(intercept_data, "cancel", False) is True:
                pending = getattr(intercept_data, "pending_approval", False) is True
                reason = (
                    getattr(intercept_data, "reason", None)
                    or ("已提交订阅审批，等待管理员审核" if pending else "订阅请求已被拦截")
                )
                if isinstance(result_meta, dict):
                    result_meta["pending_approval"] = pending
                    result_meta["request_id"] = getattr(intercept_data, "request_id", None)
                if message and channel:
                    notice_title = (
                        f"{mediainfo.title_year} {metainfo.season} 已提交订阅审批".strip()
                        if pending
                        else f"{mediainfo.title_year} {metainfo.season} 添加订阅失败！".strip()
                    )
                    await self.async_post_message(
                        schemas.Notification(
                            channel=channel,
                            source=source,
                            mtype=NotificationType.Subscribe,
                            title=notice_title,
                            text=reason,
                            image=mediainfo.get_poster_image(),
                            userid=userid,
                        )
                    )
                return None, reason
        subscribeoper = SubscribeOper()
        sid, err_msg = await subscribeoper.async_add(mediainfo=mediainfo, season=season, username=username, **kwargs)
        subscribe_poster = mediainfo.get_poster_image()
        if sid:
            subscribe = await subscribeoper.async_get(sid)
            subscribe_poster = (subscribe.poster if subscribe else None) or subscribe_poster
        if not sid:
            logger.error(f'{mediainfo.title_year} {err_msg}')
            if not exist_ok and message:
                # 失败发回原用户
                await self.async_post_message(schemas.Notification(channel=channel,
                                                                   source=source,
                                                                   mtype=NotificationType.Subscribe,
                                                                   title=f"{mediainfo.title_year} {metainfo.season} "
                                                                         f"添加订阅失败！",
                                                                   text=f"{err_msg}",
                                                                   image=subscribe_poster,
                                                                   userid=userid))
            return None, err_msg
        elif message:
            if mediainfo.type == MediaType.TV:
                link = settings.MP_DOMAIN('#/subscribe/tv?tab=mysub')
            else:
                link = settings.MP_DOMAIN('#/subscribe/movie?tab=mysub')
            # 订阅成功按规则发送消息
            await self.async_post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    mtype=NotificationType.Subscribe,
                    ctype=ContentType.SubscribeAdded,
                    image=subscribe_poster,
                    link=link,
                    userid=userid,
                    username=username
                ),
                meta=metainfo,
                mediainfo=mediainfo,
                username=username
            )
        # 发送事件
        await eventmanager.async_send_event(EventType.SubscribeAdded, {
            "subscribe_id": sid,
            "username": username,
            "mediainfo": mediainfo.to_dict(),
        })
        # 统计订阅
        await MoviePilotServerHelper.async_sub_reg({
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
            "description": mediainfo.overview
        })
        # 返回结果
        return sid, err_msg

    @staticmethod
    def exists(mediainfo: MediaInfo, meta: MetaBase = None):
        """
        判断订阅是否已存在
        """
        media_source, media_id = resolve_media_identity(media=mediainfo)
        if SubscribeOper().exists(
                tmdbid=mediainfo.tmdb_id,
                doubanid=mediainfo.douban_id,
                bangumiid=mediainfo.bangumi_id,
                anilistid=mediainfo.anilist_id,
                media_source=media_source,
                media_id=media_id,
                season=meta.begin_season if meta else None,
                episode_group=mediainfo.episode_group,
        ):
            return True
        return False

    def __sleep_without_lock(self, seconds: int) -> bool:
        """
        释放订阅锁后休眠，醒来重新上锁。
        订阅搜索的随机休眠用于规避站点风控，期间无需独占订阅数据；持锁休眠会让 RSS 匹配长时间排队甚至超时。
        系统停止时提前结束休眠。

        :param seconds: 休眠秒数
        :return: 是否重新获得订阅锁；为 False 时调用方已不再持有锁，必须停止处理
        """
        self._rlock.release()
        try:
            for _ in range(seconds):
                if global_vars.is_system_stopped:
                    break
                time.sleep(1)
        finally:
            reacquired = self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT)
        return reacquired

    def __reload_subscribe_after_sleep(self, subscribe: Subscribe, states: List[str],
                                       force_search: bool) -> Optional[Subscribe]:
        """
        休眠释放锁期间订阅可能已被 RSS 匹配下载、完成删除或被用户修改，重新从数据库读取。

        :param subscribe: 休眠前的订阅或版本视图
        :param states: 本次搜索处理的订阅状态
        :param force_search: 是否忽略媒体库已有内容
        :return: 最新的订阅或版本视图；订阅已不存在、状态不在范围内或版本规则已删除时返回 None
        """
        parent = getattr(subscribe, "_version_parent", subscribe)
        latest = SubscribeOper().get(parent.id)
        if not latest or latest.state not in states:
            return None
        version_rule_id = getattr(subscribe, "_version_rule_id", None)
        if version_rule_id:
            rule = next((rule for rule in expand_subscribe_version_rules(latest)
                         if str(rule.get("id")) == str(version_rule_id)), None)
            if not rule:
                return None
            latest = build_subscribe_version_view(latest, rule)
        if force_search:
            latest.skip_library_check = 1
            latest._force_search = True
        return latest

    def search(
            self,
            sid: Optional[int] = None,
            state: Optional[str] = 'N',
            manual: Optional[bool] = False,
            force_search: Optional[bool] = False,
            progress_callback: Optional[Callable[..., None]] = None,
    ) -> None:
        """
        订阅搜索
        :param sid: 订阅ID，有值时只处理该订阅
        :param state: 订阅状态 N:新建, R:订阅中, P:待定, S:暂停
        :param manual: 是否手动搜索
        :param force_search: 本次搜索忽略媒体库已有内容，但不修改订阅配置
        :param progress_callback: 定时服务进度更新回调
        :return: 更新订阅状态为R或删除订阅
        """
        lock_acquired = False
        try:
            if lock_acquired := self._rlock.acquire(
                    blocking=True, timeout=self._LOCK_TIMOUT
            ):
                logger.debug(f"search lock acquired at {datetime.now()}")
            else:
                # 无锁继续会与 RSS 匹配并发处理同一订阅，导致重复下载
                logger.warn("search上锁超时，跳过本次订阅搜索")
                if progress_callback:
                    progress_callback(value=100, text="订阅处理繁忙，跳过本次订阅搜索")
                return

            subscribeoper = SubscribeOper()
            if sid:
                subscribe = subscribeoper.get(sid)
                subscribes = [subscribe] if subscribe else []
            else:
                subscribes = subscribeoper.list(self.get_states_for_search(state))
            subscribes = expand_subscribe_runtime_views(subscribes)
            archived_subscribe_ids = set()
            if force_search:
                for subscribe in subscribes:
                    subscribe.skip_library_check = 1
                    subscribe._force_search = True

            total_num = len(subscribes)
            if progress_callback:
                progress_callback(
                    value=0,
                    text=f"开始订阅搜索，共 {total_num} 个订阅 ...",
                    data={"total": total_num, "finished": 0},
                )

            try:
                # 遍历订阅
                for index, subscribe in enumerate(subscribes, start=1):
                    if global_vars.is_system_stopped:
                        break
                    if subscribe.id in archived_subscribe_ids:
                        continue
                    if progress_callback:
                        progress_callback(
                            value=(index - 1) / total_num * 100 if total_num else 100,
                            text=f"正在搜索订阅（{index}/{total_num}）{subscribe.name} ...",
                            data={
                                "total": total_num,
                                "finished": index - 1,
                                "current": subscribe.id,
                            },
                        )
                    mediakey = _subscribe_media_key(subscribe)
                    custom_word_list = subscribe.custom_words.split("\n") if subscribe.custom_words else None
                    search_attempted = False
                    # 校验当前时间减订阅创建时间是否大于1分钟，否则跳过先，留出编辑订阅的时间
                    if subscribe.date:
                        now = datetime.now()
                        subscribe_time = datetime.strptime(subscribe.date, '%Y-%m-%d %H:%M:%S')
                        if (now - subscribe_time).total_seconds() < 60:
                            logger.debug(f"订阅标题：{subscribe.name} 新增小于1分钟，暂不搜索...")
                            continue
                    # 随机休眠1-5分钟
                    if not sid and state in ['R', 'P']:
                        sleep_time = random.randint(60, 300)
                        logger.info(f'订阅搜索随机休眠 {sleep_time} 秒 ...')
                        if progress_callback:
                            progress_callback(
                                text=f"订阅搜索随机休眠 {sleep_time} 秒后继续 ..."
                            )
                        if not self.__sleep_without_lock(sleep_time):
                            lock_acquired = False
                            logger.warn("订阅搜索休眠后重新上锁超时，停止本次订阅搜索")
                            break
                        if global_vars.is_system_stopped:
                            break
                        subscribe = self.__reload_subscribe_after_sleep(
                            subscribe=subscribe,
                            states=self.get_states_for_search(state),
                            force_search=force_search,
                        )
                        if not subscribe:
                            logger.info("订阅在等待期间已完成、删除或状态变更，跳过搜索")
                            continue
                        mediakey = _subscribe_media_key(subscribe)
                        custom_word_list = subscribe.custom_words.split("\n") if subscribe.custom_words else None
                    try:
                        search_attempted = True
                        logger.info(f'开始搜索订阅，标题：{subscribe.name} ...')
                        try:
                            meta = build_subscribe_meta(subscribe)
                        except ValueError:
                            logger.error(f'订阅 {subscribe.name} 类型错误：{subscribe.type}')
                            continue
                        # 识别媒体信息
                        mediainfo: MediaInfo = self.recognize_media(
                            meta=meta,
                            mtype=meta.type,
                            **_subscribe_recognize_kwargs(subscribe),
                            episode_group=subscribe.episode_group,
                            cache=False,
                        )
                        if not mediainfo:
                            logger.warn(
                                f'未识别到媒体信息，标题：{subscribe.name}，tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}')
                            continue

                        # 如果媒体已存在或已下载完毕，跳过当前订阅处理
                        try:
                            exist_flag, no_exists = self.check_and_handle_existing_media(subscribe=subscribe,
                                                                                         meta=meta,
                                                                                         mediainfo=mediainfo,
                                                                                         mediakey=mediakey)
                        except MediaServerQueryError as err:
                            # 媒体库查询失败时缺集未知，跳过本轮搜索，不更新订阅状态，下一轮重新查询。
                            logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮跳过搜索：{err}")
                            continue
                        if meta.type == MediaType.TV and not exist_flag and not no_exists:
                            logger.warning(f'订阅 {subscribe.name} 缺集查询失败，保留原进度')
                            continue
                        if exist_flag:
                            subscribe.decision_summary = build_subscribe_decision_summary(
                                subscribe, result="satisfied", reason="媒体库或下载事实已满足目标范围",
                            )
                            version_rule_id = getattr(subscribe, "_version_rule_id", None)
                            if version_rule_id:
                                parent_subscribe = getattr(subscribe, "_version_parent")
                                self.__persist_version_progress(
                                    parent_subscribe, version_rule_id, subscribe, completed=True, no_exists=no_exists,
                                )
                                if self.__finish_subscribe(parent_subscribe, mediainfo, meta):
                                    archived_subscribe_ids.add(parent_subscribe.id)
                            else:
                                subscribeoper.update(subscribe.id, {"decision_summary": subscribe.decision_summary})
                            continue

                        # 站点范围
                        sites = self.get_sub_sites(subscribe)

                        # 优先级过滤规则
                        if subscribe.best_version:
                            rule_groups = subscribe.filter_groups \
                                          or SystemConfigOper().get(SystemConfigKey.BestVersionFilterRuleGroups) or []
                        else:
                            rule_groups = subscribe.filter_groups \
                                          or SystemConfigOper().get(SystemConfigKey.SubscribeFilterRuleGroups) or []

                        # 搜索，同时电视剧会过滤掉不需要的剧集
                        contexts = SearchChain().process(mediainfo=mediainfo,
                                                         keyword=subscribe.keyword,
                                                         no_exists=no_exists,
                                                         sites=sites,
                                                         rule_groups=rule_groups,
                                                         area="imdbid" if subscribe.search_imdbid else "title",
                                                         custom_words=custom_word_list,
                                                         filter_params=self.get_params(subscribe))
                        searched_count = len(contexts or [])
                        if not contexts:
                            subscribe.decision_summary = build_subscribe_decision_summary(
                                subscribe, result="no_results", searched=0, reason="搜索源未返回资源",
                            )
                            logger.warn(f'订阅 {subscribe.keyword or subscribe.name} 未搜索到资源')
                            version_rule_id = getattr(subscribe, "_version_rule_id", None)
                            if version_rule_id:
                                parent_subscribe = getattr(subscribe, "_version_parent")
                                self.__persist_version_progress(
                                    parent_subscribe, version_rule_id, subscribe, no_exists=no_exists,
                                )
                            else:
                                subscribeoper.update(subscribe.id, {"decision_summary": subscribe.decision_summary})
                                self.finish_subscribe_or_not(
                                    subscribe=subscribe, meta=meta, mediainfo=mediainfo, lefts=no_exists,
                                )
                            continue

                        # 过滤搜索结果
                        matched_contexts = []
                        try:
                            for context in contexts:
                                if global_vars.is_system_stopped:
                                    break
                                torrent_meta = context.meta_info
                                torrent_info = context.torrent_info
                                torrent_mediainfo = context.media_info

                                # 洗版
                                if subscribe.best_version:
                                    if (
                                            torrent_mediainfo.type == MediaType.TV
                                            and not self.__is_full_season_best_version_resource(
                                        meta=torrent_meta, subscribe=subscribe
                                    )
                                    ):
                                        logger.info(
                                            f"{subscribe.name} 正在全集洗版，{torrent_info.title} 不是全集资源"
                                        )
                                        continue
                                    # 洗版时，不符合订阅集数的不要
                                    if (
                                            torrent_mediainfo.type == MediaType.TV
                                            and not self._is_episode_range_covered(
                                        meta=torrent_meta, subscribe=subscribe
                                    )
                                    ):
                                        logger.info(
                                            f"{subscribe.name} 正在洗版，{torrent_info.title} 不符合订阅集数范围"
                                        )
                                        continue
                                    # 全集洗版按整包准入基线过滤；分集洗版按可提升剧集过滤。
                                    if torrent_mediainfo.type == MediaType.TV:
                                        if not self.__prepare_best_version_tv_candidate(
                                                subscribe=subscribe,
                                                context=context,
                                                priority=torrent_info.pri_order,
                                        ):
                                            logger.info(
                                                f'{subscribe.name} 正在洗版，{torrent_info.title} '
                                                f'优先级未达到当前模式的升级条件')
                                            continue
                                    if (
                                            torrent_mediainfo.type != MediaType.TV
                                            and subscribe.current_priority
                                            and torrent_info.pri_order <= subscribe.current_priority
                                    ):
                                        logger.info(
                                            f'{subscribe.name} 正在洗版，{torrent_info.title} 优先级低于或等于已下载优先级')
                                        continue
                                # 更新订阅自定义属性
                                if subscribe.media_category:
                                    torrent_mediainfo.category = subscribe.media_category
                                if subscribe.episode_group:
                                    torrent_mediainfo.episode_group = subscribe.episode_group
                                matched_contexts.append(context)
                        finally:
                            contexts.clear()
                            del contexts

                        if not matched_contexts:
                            subscribe.decision_summary = build_subscribe_decision_summary(
                                subscribe,
                                result="filtered",
                                searched=searched_count,
                                reason="资源未通过订阅范围或优先级条件",
                            )
                            logger.warn(f'订阅 {subscribe.name} 没有符合过滤条件的资源')
                            version_rule_id = getattr(subscribe, "_version_rule_id", None)
                            if version_rule_id:
                                parent_subscribe = getattr(subscribe, "_version_parent")
                                self.__persist_version_progress(
                                    parent_subscribe, version_rule_id, subscribe, no_exists=no_exists,
                                )
                            else:
                                subscribeoper.update(subscribe.id, {"decision_summary": subscribe.decision_summary})
                                self.finish_subscribe_or_not(
                                    subscribe=subscribe, meta=meta, mediainfo=mediainfo, lefts=no_exists,
                                )
                            continue

                        version_rule_id = getattr(subscribe, "_version_rule_id", None)
                        if version_rule_id:
                            matched_contexts = [
                                context for context in matched_contexts
                                if match_version_rule(context, getattr(subscribe, "_version_rule", {}))
                            ]
                            for context in matched_contexts:
                                context.version_rule_id = version_rule_id
                        matched_count = len(matched_contexts)
                        # 自动下载
                        downloads, lefts = self.__download_best_version_with_full_pack_first(
                            contexts=matched_contexts,
                            no_exists=no_exists,
                            subscribe=subscribe,
                            mediakey=mediakey,
                            username=subscribe.username,
                            save_path=subscribe.save_path,
                            downloader=subscribe.downloader,
                            source=self.get_subscribe_source_keyword(subscribe),
                            version_rule_id=version_rule_id,
                            version_settings=merge_subscribe_version_settings(
                                subscribe, getattr(subscribe, "_version_rule", {})
                            ) if version_rule_id else None,
                        )
                        subscribe.decision_summary = build_subscribe_decision_summary(
                            subscribe,
                            result="downloaded" if downloads else "not_downloaded",
                            searched=searched_count,
                            matched=matched_count,
                            downloaded=len(downloads or []),
                            reason=None if downloads else "候选资源未形成可提交的下载任务",
                        )
                        if version_rule_id:
                            parent_subscribe = getattr(subscribe, "_version_parent")
                            self.__persist_version_progress(
                                parent_subscribe, version_rule_id, subscribe, no_exists=lefts,
                            )
                        else:
                            subscribeoper.update(subscribe.id, {"decision_summary": subscribe.decision_summary})

                        # 版本视图必须保留父订阅引用；legacy 分支再从数据库同步。
                        if not version_rule_id:
                            subscribe = subscribeoper.get(subscribe.id)

                        # 版本视图把事实汇总到父订阅；legacy 分支沿用原完成处理。
                        if version_rule_id:
                            parent_subscribe = getattr(subscribe, "_version_parent")
                            self.__record_version_download_facts(
                                parent_subscribe, mediainfo, downloads, no_exists=lefts, runtime_view=subscribe,
                            )
                            if self.__finish_subscribe(parent_subscribe, mediainfo, meta):
                                archived_subscribe_ids.add(parent_subscribe.id)
                        elif subscribe:
                            self.finish_subscribe_or_not(subscribe=subscribe, meta=meta, mediainfo=mediainfo,
                                                         downloads=downloads, lefts=lefts)
                    finally:
                        parent = getattr(subscribe, "_version_parent", subscribe)
                        if search_attempted and parent and parent.state == 'N' \
                                and parent.id not in archived_subscribe_ids:
                            subscribeoper.update(parent.id, {'state': 'R'})
                            parent.state = 'R'
                        if progress_callback:
                            progress_callback(
                                value=index / total_num * 100 if total_num else 100,
                                text=f"订阅搜索（{index}/{total_num}）处理完成",
                                data={"total": total_num, "finished": index},
                            )

                # 手动触发时发送系统消息
                if manual:
                    if subscribes:
                        if sid:
                            self.messagehelper.put(f'{subscribes[0].name} 搜索完成！', title="订阅搜索", role="system")
                        else:
                            self.messagehelper.put('所有订阅搜索完成！', title="订阅搜索", role="system")
                    else:
                        self.messagehelper.put('没有找到订阅！', title="订阅搜索", role="system")
                if progress_callback:
                    progress_callback(value=100, text="订阅搜索完成")

            finally:
                subscribes.clear()
                del subscribes
        finally:
            if lock_acquired:
                self._rlock.release()
                logger.debug(f"search Lock released at {datetime.now()}")

    @staticmethod
    def __update_movie_download_priority(
            subscribe: Subscribe,
            mediainfo: MediaInfo,
            downloads: Optional[List[Context]],
    ):
        """
        记录电影本轮下载资源优先级，用作后续电影洗版的起始质量状态。
        """
        if not downloads:
            return
        priority = max([item.torrent_info.pri_order for item in downloads])
        now = datetime.now().strftime('%Y-%m-%d %H:%M:%S')

        if subscribe.type != MediaType.MOVIE.value:
            return

        SubscribeOper().update(subscribe.id, {
            "current_priority": priority,
            "last_update": now
        })
        subscribe.current_priority = priority
        subscribe.last_update = now
        if subscribe.best_version and priority != 100:
            # 正在洗版，更新资源优先级
            logger.info(f'{mediainfo.title_year} 正在洗版，更新资源优先级为 {priority}')

    @staticmethod
    def __backfill_subscribe_from_download(subscribe: Subscribe, download: Context) -> None:
        """
        电视剧订阅下载后，把资源的分辨率、质量、特效、制作组、站点回填到订阅的空字段，
        使后续集数沿用同一版本资源。洗版订阅不回填，避免锁死升级范围。
        """
        fields = SystemConfigOper().get(SystemConfigKey.SubscribeDownloadBackfill)
        update = build_subscribe_backfill(
            subscribe=subscribe,
            context=download,
            fields=fields,
            rss_sites=SystemConfigOper().get(SystemConfigKey.RssSites),
        )
        if not update:
            return
        SubscribeOper().update(subscribe.id, update)
        for key, value in update.items():
            setattr(subscribe, key, value)
        logger.info(f"订阅 {subscribe.name} 已根据下载资源回填：{update}")

    def finish_subscribe_or_not(self, subscribe: Subscribe, meta: MetaBase, mediainfo: MediaInfo,
                                downloads: List[Context] = None,
                                lefts: Dict[Union[int | str], Dict[int, schemas.NotExistMediaInfo]] = None,
                                force: Optional[bool] = False):
        """
        判断是否应完成订阅
        """
        media_keys = _subscribe_media_keys(subscribe)
        # 是否有剩余集
        no_lefts = not lefts or not any(lefts.get(media_key) for media_key in media_keys)
        if subscribe.version_rules:
            self.__record_version_download_facts(subscribe, mediainfo, downloads, no_exists=lefts)
            if force or all(
                bool((subscribe.version_progress or {}).get(str(rule.get("id")), {}).get("completed"))
                for rule in expand_subscribe_version_rules(subscribe)
            ):
                self.__finish_subscribe(subscribe=subscribe, meta=meta, mediainfo=mediainfo)
            return
        if downloads and meta.type == MediaType.TV:
            self.__record_subscribe_download_facts(subscribe=subscribe, mediainfo=mediainfo, downloads=downloads)
            if not subscribe.best_version:
                self.__backfill_subscribe_from_download(subscribe=subscribe, download=downloads[0])
        elif downloads:
            self.__update_subscribe_note(subscribe=subscribe, downloads=downloads)
        if downloads and meta.type == MediaType.MOVIE:
            self.__update_movie_download_priority(
                subscribe=subscribe,
                mediainfo=mediainfo,
                downloads=downloads,
            )
        # 是否完成订阅
        if not subscribe.best_version:
            # 普通订阅：先按 lefts 写 lack，再判断完成
            if meta.type == MediaType.TV:
                self.__refresh_subscribe_progress_with_no_exists(
                    no_exists=lefts,
                    subscribe=subscribe,
                    touch_last_update=bool(downloads),
                    scene="download",
                )
            if ((no_lefts and meta.type == MediaType.TV)
                    or (downloads and meta.type == MediaType.MOVIE)
                    or force):
                self.__finish_subscribe(subscribe=subscribe, meta=meta, mediainfo=mediainfo)
            else:
                logger.info(f'{mediainfo.title_year} 未下载完整，继续订阅 ...')
            return

        if meta.type == MediaType.TV:
            self.__refresh_subscribe_progress_with_no_exists(
                no_exists=lefts,
                subscribe=subscribe,
                touch_last_update=bool(downloads),
                scene="download",
            )
        if self.__is_best_version_complete(subscribe):
            # 洗版完成
            self.__finish_subscribe(subscribe=subscribe, meta=meta, mediainfo=mediainfo)
        elif not downloads:
            logger.info(f'{mediainfo.title_year} 继续洗版 ...')

    def refresh(self, progress_callback: Optional[Callable[..., None]] = None) -> None:
        """
        订阅刷新

        :param progress_callback: 定时服务进度更新回调
        """
        # 触发刷新站点资源，从缓存中匹配订阅
        sites = self.get_subscribed_sites()
        if sites is None:
            if progress_callback:
                progress_callback(value=100, text="没有订阅需要刷新")
            return
        def _update_refresh_progress(
                value: Optional[float] = None,
                text: Optional[str] = None,
                data: Optional[dict] = None,
        ) -> None:
            """将站点刷新进度映射到订阅刷新的前半阶段。"""
            if progress_callback:
                progress_callback(
                    value=(value or 0) * 0.6,
                    text=text,
                    data=data,
                )

        def _update_match_progress(
                value: Optional[float] = None,
                text: Optional[str] = None,
                data: Optional[dict] = None,
        ) -> None:
            """将订阅匹配进度映射到订阅刷新的后半阶段。"""
            if progress_callback:
                progress_callback(
                    value=60 + (value or 0) * 0.4,
                    text=text,
                    data=data,
                )

        torrents = TorrentsChain().refresh(
            sites=sites,
            progress_callback=_update_refresh_progress if progress_callback else None,
        )
        self.match(
            torrents,
            progress_callback=_update_match_progress if progress_callback else None,
        )
        if progress_callback:
            progress_callback(value=100, text="订阅刷新完成")

    @staticmethod
    def get_sub_sites(subscribe: Subscribe) -> List[int]:
        """
        获取订阅中涉及的站点清单
        :param subscribe: 订阅信息对象
        :return: 涉及的站点清单
        """
        # 从系统配置获取默认订阅站点
        default_sites = SystemConfigOper().get(SystemConfigKey.RssSites) or []
        # 如果订阅未指定站点，直接返回默认站点
        if not subscribe.sites:
            return default_sites
        # 如果默认订阅站点未设置，直接返回订阅指定站点
        if not default_sites:
            return subscribe.sites or []
        # 尝试解析订阅中的站点数据
        user_sites = subscribe.sites
        # 计算 user_sites 和 default_sites 的交集
        intersection_sites = [site for site in user_sites if site in default_sites]
        # 如果交集为空，返回默认站点
        if not intersection_sites:
            logger.warn(f"订阅 {subscribe.name} 选择的站点 {user_sites} 均不在全局订阅站点 {default_sites} 中，"
                        f"已改用全局订阅站点，请在「设置-订阅-订阅站点」中勾选或重新编辑订阅站点")
            return default_sites
        return intersection_sites

    def get_subscribed_sites(self) -> Optional[List[int]]:
        """
        获取订阅中涉及的所有站点清单（节约资源）
        :return: 返回[]代表所有站点命中，返回None代表没有订阅
        """
        ret_sites = []
        subscribes = SubscribeOper().list()
        if not subscribes:
            # 没有订阅
            return None
        # 刷新订阅选中的Rss站点
        for subscribe in subscribes:
            # 刷新选中的站点
            if subscribe.state in self.get_states_for_search('R'):
                ret_sites.extend(self.get_sub_sites(subscribe))
        # 去重
        if ret_sites:
            ret_sites = list(set(ret_sites))

        return ret_sites

    def match(
            self,
            torrents: Dict[str, List[Context]],
            progress_callback: Optional[Callable[..., None]] = None,
    ) -> None:
        """
        从缓存中匹配订阅，并自动下载

        :param torrents: 按站点分组的资源上下文
        :param progress_callback: 订阅匹配进度更新回调
        """
        if not torrents:
            logger.warn('没有缓存资源，无法匹配订阅')
            if progress_callback:
                progress_callback(value=100, text="没有缓存资源，跳过订阅匹配")
            return

        if progress_callback:
            progress_callback(value=0, text="正在预处理订阅资源 ...")

        lock_acquired = False
        try:
            if lock_acquired := self._rlock.acquire(
                    blocking=True, timeout=self._LOCK_TIMOUT
            ):
                logger.debug(f"match lock acquired at {datetime.now()}")
            else:
                # 无锁继续会与订阅搜索并发处理同一订阅，导致重复下载；种子缓存保留，下次刷新仍可匹配
                logger.warn("match上锁超时，跳过本次订阅匹配")
                if progress_callback:
                    progress_callback(value=100, text="订阅处理繁忙，跳过本次订阅匹配")
                return

            # 先查询活动订阅，再按订阅范围裁剪未知候选后执行预识别，避免无关种子空转识别
            subscribes = SubscribeOper().list(self.get_states_for_search('R'))
            subscribes = expand_subscribe_runtime_views(subscribes)
            candidate_torrents = _recognition_candidates(torrents, subscribes)

            # 预识别所有未识别的种子
            processed_torrents: Dict[str, List[Context]] = {}
            for domain, contexts in candidate_torrents.items():
                if global_vars.is_system_stopped:
                    break
                processed_torrents[domain] = []
                for context in contexts:
                    if global_vars.is_system_stopped:
                        break
                    # 如果种子未识别且失败次数未超过3次，尝试识别
                    if (
                            not context.media_info
                            or not resolve_media_identity(media=context.media_info)[1]
                    ) and context.media_recognize_fail_count < 3:
                        logger.debug(
                            f'尝试重新识别种子：{context.torrent_info.title}，当前失败次数：{context.media_recognize_fail_count}/3')
                        re_mediainfo = MediaChain().recognize_by_meta(
                            context.meta_info,
                            obtain_images=False,
                        )
                        if re_mediainfo:
                            # 清理多余信息
                            re_mediainfo.clear()
                            # 更新种子缓存
                            context.media_info = re_mediainfo
                            context.match_source = self.__get_media_id_match_source(re_mediainfo)
                            context.candidate_recognized = bool(
                                resolve_media_identity(media=re_mediainfo)[1]
                            )
                            context.media_info_is_target = False
                            # 重置失败次数
                            context.media_recognize_fail_count = 0
                            logger.debug(f'种子 {context.torrent_info.title} 重新识别成功')
                        else:
                            # 识别失败，增加失败次数
                            context.media_recognize_fail_count += 1
                            logger.debug(
                                f'种子 {context.torrent_info.title} 媒体识别失败，失败次数：{context.media_recognize_fail_count}/3')
                    elif context.media_recognize_fail_count >= 3:
                        logger.debug(f'种子 {context.torrent_info.title} 已达到最大识别失败次数(3次)，跳过识别')
                    # 添加已预处理
                    processed_torrents[domain].append(context)

            archived_subscribe_ids = set()
            total_num = len(subscribes)
            if progress_callback:
                progress_callback(
                    value=20,
                    text=f"资源预处理完成，开始匹配 {total_num} 个订阅 ...",
                    data={"total": total_num, "finished": 0},
                )
            try:
                for index, subscribe in enumerate(subscribes, start=1):
                    if global_vars.is_system_stopped:
                        break
                    if subscribe.id in archived_subscribe_ids:
                        continue
                    if progress_callback:
                        progress_callback(
                            value=20 + (
                                (index - 1) / total_num * 80 if total_num else 80
                            ),
                            text=(
                                f"正在匹配订阅（{index}/{total_num}）"
                                f"{subscribe.name} ..."
                            ),
                            data={
                                "total": total_num,
                                "finished": index - 1,
                                "current": subscribe.id,
                            },
                        )
                    logger.info(f'开始匹配订阅，标题：{subscribe.name} ...')
                    mediakey = _subscribe_media_key(subscribe)
                    try:
                        meta = build_subscribe_meta(subscribe)
                    except ValueError:
                        logger.error(f'订阅 {subscribe.name} 类型错误：{subscribe.type}')
                        continue
                    # 订阅的有效站点（已与全局订阅站点求交集），域名与站点ID两级过滤必须同源，
                    # 否则订阅站点不在全局订阅站点中时，两级过滤互斥导致永远匹配不到
                    sub_sites = self.get_sub_sites(subscribe)
                    domains = SiteOper().get_domains_by_ids(sub_sites) if sub_sites else []
                    # 识别媒体信息
                    mediainfo: MediaInfo = self.recognize_media(
                        meta=meta,
                        mtype=meta.type,
                        **_subscribe_recognize_kwargs(subscribe),
                        episode_group=subscribe.episode_group,
                        cache=False,
                    )
                    if not mediainfo:
                        logger.warn(
                            f'未识别到媒体信息，标题：{subscribe.name}，tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}')
                        continue

                    # 如果媒体已存在或已下载完毕，跳过当前订阅处理
                    try:
                        exist_flag, no_exists = self.check_and_handle_existing_media(subscribe=subscribe, meta=meta,
                                                                                     mediainfo=mediainfo,
                                                                                     mediakey=mediakey)
                    except MediaServerQueryError as err:
                        # 媒体库查询失败时缺集未知，跳过本轮刷新，不更新订阅状态，下一轮重新查询。
                        logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮跳过刷新：{err}")
                        continue
                    if meta.type == MediaType.TV and not exist_flag and not no_exists:
                        logger.warning(f'订阅 {subscribe.name} 缺集查询失败，保留原进度')
                        continue
                    if exist_flag:
                        version_rule_id = getattr(subscribe, "_version_rule_id", None)
                        if version_rule_id:
                            parent_subscribe = getattr(subscribe, "_version_parent")
                            self.__persist_version_progress(
                                parent_subscribe, version_rule_id, subscribe, completed=True, no_exists=no_exists,
                            )
                            if self.__finish_subscribe(parent_subscribe, mediainfo, meta):
                                archived_subscribe_ids.add(parent_subscribe.id)
                        continue

                    # 清理多余信息
                    mediainfo.clear()

                    # 订阅识别词
                    if subscribe.custom_words:
                        custom_words_list = subscribe.custom_words.split("\n")
                    else:
                        custom_words_list = None

                    # 遍历预识别后的种子
                    _match_context = []
                    torrenthelper = TorrentHelper()
                    systemconfig = SystemConfigOper()
                    wordsmatcher = WordsMatcher()
                    for domain, contexts in processed_torrents.items():
                        if global_vars.is_system_stopped:
                            break
                        if domains and domain not in domains:
                            continue
                        logger.debug(f'开始匹配站点：{domain}，共缓存了 {len(contexts)} 个种子...')
                        for context in contexts:
                            if global_vars.is_system_stopped:
                                break
                            # 提取信息
                            _context = copy.copy(context)
                            torrent_meta = _context.meta_info
                            torrent_mediainfo = _context.media_info
                            torrent_info = _context.torrent_info

                            # 不在订阅站点范围的不处理
                            if sub_sites and torrent_info.site not in sub_sites:
                                logger.debug(f"{torrent_info.site_name} - {torrent_info.title} 不符合订阅站点要求")
                                continue

                            # 有自定义识别词时，需要判断是否需要重新识别
                            if custom_words_list:
                                # 使用org_string，应用一次后理论上不能再次应用
                                _, apply_words = wordsmatcher.prepare(torrent_meta.org_string,
                                                                      custom_words=custom_words_list)
                                if apply_words:
                                    logger.info(
                                        f'{torrent_info.site_name} - {torrent_info.title} 因订阅存在自定义识别词，重新识别元数据...')
                                    # 重新识别元数据
                                    torrent_meta = MetaInfo(title=torrent_info.title, subtitle=torrent_info.description,
                                                            custom_words=custom_words_list)
                                    # 更新元数据缓存
                                    _context.meta_info = torrent_meta
                                    # 重新识别媒体信息
                                    torrent_mediainfo = MediaChain().recognize_by_meta(
                                        torrent_meta,
                                        episode_group=subscribe.episode_group,
                                        obtain_images=False,
                                    )
                                    if torrent_mediainfo:
                                        # 清理多余信息
                                        torrent_mediainfo.clear()
                                        # 更新种子缓存
                                        _context.media_info = torrent_mediainfo
                                        _context.match_source = self.__get_media_id_match_source(torrent_mediainfo)
                                        _context.candidate_recognized = bool(
                                            resolve_media_identity(media=torrent_mediainfo)[1]
                                        )
                                        _context.media_info_is_target = False

                            # 如果仍然没有识别到媒体信息，尝试标题匹配
                            if not torrent_mediainfo or not resolve_media_identity(
                                    media=torrent_mediainfo
                            )[1]:
                                logger.debug(
                                    f'{torrent_info.site_name} - {torrent_info.title} 重新识别失败，尝试通过标题匹配...')
                                if TorrentHelper.match_torrent(mediainfo=mediainfo,
                                                               torrent_meta=torrent_meta,
                                                               torrent=torrent_info):
                                    # 匹配成功
                                    logger.info(
                                        f'{mediainfo.title_year} 通过标题匹配到可选资源：{torrent_info.site_name} - {torrent_info.title}')
                                    torrent_mediainfo = mediainfo
                                    # 更新种子缓存
                                    _context.media_info = mediainfo
                                    _context.match_source = "title"
                                    _context.candidate_recognized = False
                                    _context.media_info_is_target = True
                                else:
                                    continue

                            # 直接比对媒体信息
                            if torrent_mediainfo and resolve_media_identity(
                                    media=torrent_mediainfo
                            )[1]:
                                if torrent_mediainfo.type != mediainfo.type:
                                    continue
                                if torrent_mediainfo.tmdb_id \
                                        and torrent_mediainfo.tmdb_id != mediainfo.tmdb_id:
                                    continue
                                if torrent_mediainfo.douban_id \
                                        and torrent_mediainfo.douban_id != mediainfo.douban_id:
                                    continue
                                logger.info(
                                    f'{mediainfo.title_year} 通过媒体ID匹配到可选资源：{torrent_info.site_name} - {torrent_info.title}')
                                match_source = _context.match_source
                                if match_source == "title":
                                    # 标题兜底使用的是订阅目标 media_info，不能标记为候选自身识别结果。
                                    _context.candidate_recognized = False
                                    _context.media_info_is_target = True
                                elif match_source == "unknown":
                                    _context.match_source = self.__get_media_id_match_source(torrent_mediainfo)
                                    _context.candidate_recognized = True
                                    _context.media_info_is_target = False
                                else:
                                    _context.candidate_recognized = True
                                    _context.media_info_is_target = False
                            else:
                                continue

                            # 如果是电视剧
                            if torrent_mediainfo.type == MediaType.TV:
                                # 有多季的不要
                                if len(torrent_meta.season_list) > 1:
                                    logger.debug(f'{torrent_info.title} 有多季，不处理')
                                    continue
                                # 比对季
                                if torrent_meta.begin_season is not None:
                                    if meta.begin_season != torrent_meta.begin_season:
                                        logger.debug(f'{torrent_info.title} 季不匹配')
                                        continue
                                elif meta.begin_season != 1:
                                    logger.debug(f'{torrent_info.title} 季不匹配')
                                    continue
                                # 非洗版
                                if not subscribe.best_version:
                                    # 不是缺失的剧集不要
                                    if no_exists and no_exists.get(mediakey):
                                        # 缺失集
                                        no_exists_info = no_exists.get(mediakey).get(subscribe.season)
                                        if no_exists_info:
                                            # 是否有交集
                                            if no_exists_info.episodes and \
                                                    torrent_meta.episode_list and \
                                                    not set(no_exists_info.episodes).intersection(
                                                        set(torrent_meta.episode_list)
                                                    ):
                                                logger.debug(
                                                    f'{torrent_info.title} 对应剧集 {torrent_meta.episode_list} 未包含缺失的剧集'
                                                )
                                                continue
                                else:
                                    if not self.__is_full_season_best_version_resource(
                                            meta=torrent_meta,
                                            subscribe=subscribe,
                                    ):
                                        logger.debug(
                                            f"{subscribe.name} 正在全集洗版，{torrent_info.title} 不是全集资源"
                                        )
                                        continue
                                    # 洗版时，不符合订阅集数的不要
                                    if (
                                            meta.type == MediaType.TV
                                            and not self._is_episode_range_covered(
                                        meta=torrent_meta,
                                        subscribe=subscribe,
                                    )
                                    ):
                                        logger.debug(
                                            f"{subscribe.name} 正在洗版，{torrent_info.title} 不符合订阅集数范围"
                                        )
                                        continue

                            # 匹配订阅附加参数
                            if not torrenthelper.filter_torrent(torrent_info=torrent_info,
                                                                filter_params=self.get_params(subscribe)):
                                continue

                            # 优先级过滤规则
                            if subscribe.best_version:
                                rule_groups = subscribe.filter_groups \
                                              or systemconfig.get(SystemConfigKey.BestVersionFilterRuleGroups)
                            else:
                                rule_groups = subscribe.filter_groups \
                                              or systemconfig.get(SystemConfigKey.SubscribeFilterRuleGroups)
                            result: List[TorrentInfo] = self.filter_torrents(
                                rule_groups=rule_groups,
                                torrent_list=[torrent_info],
                                mediainfo=torrent_mediainfo)
                            if result is not None and not result:
                                # 不符合过滤规则
                                logger.debug(f"{torrent_info.title} 不匹配过滤规则")
                                continue

                            # 洗版时，优先级小于已下载优先级的不要
                            if subscribe.best_version:
                                if meta.type == MediaType.TV:
                                    if not self.__prepare_best_version_tv_candidate(
                                            subscribe=subscribe,
                                            context=_context,
                                            priority=torrent_info.pri_order,
                                    ):
                                        logger.info(
                                            f'{subscribe.name} 正在洗版，{torrent_info.title} '
                                            f'优先级未达到当前模式的升级条件')
                                        continue
                                if (
                                        meta.type != MediaType.TV
                                        and subscribe.current_priority
                                        and torrent_info.pri_order <= subscribe.current_priority
                                ):
                                    logger.info(
                                        f'{subscribe.name} 正在洗版，{torrent_info.title} 优先级低于或等于已下载优先级')
                                    continue

                            # 匹配成功
                            logger.info(f'{mediainfo.title_year} 匹配成功：{torrent_info.title}')
                            # 自定义属性：_context 是浅拷贝，media_info 与种子缓存共享，先复制再写，避免订阅属性污染缓存
                            if subscribe.media_category or subscribe.episode_group:
                                torrent_mediainfo = copy.copy(torrent_mediainfo)
                                _context.media_info = torrent_mediainfo
                            if subscribe.media_category:
                                torrent_mediainfo.category = subscribe.media_category
                            if subscribe.episode_group:
                                torrent_mediainfo.episode_group = subscribe.episode_group
                            _match_context.append(_context)

                    version_rule_id = getattr(subscribe, "_version_rule_id", None)
                    if version_rule_id:
                        _match_context = [
                            context for context in _match_context
                            if match_version_rule(context, getattr(subscribe, "_version_rule", {}))
                        ]
                        for context in _match_context:
                            context.version_rule_id = version_rule_id

                    if not _match_context:
                        logger.info(f'{mediainfo.title_year} 未匹配到符合过滤条件的资源')
                        if version_rule_id:
                            parent_subscribe = getattr(subscribe, "_version_parent")
                            self.__persist_version_progress(
                                parent_subscribe, version_rule_id, subscribe, no_exists=no_exists,
                            )
                        else:
                            self.finish_subscribe_or_not(subscribe=subscribe, meta=meta,
                                                         mediainfo=mediainfo, lefts=no_exists)
                        continue

                    # 开始批量择优下载
                    logger.info(f'{mediainfo.title_year} 匹配完成，共匹配到{len(_match_context)}个资源')
                    downloads, lefts = self.__download_best_version_with_full_pack_first(
                        contexts=_match_context,
                        no_exists=no_exists,
                        subscribe=subscribe,
                        mediakey=mediakey,
                        username=subscribe.username,
                        save_path=subscribe.save_path,
                        downloader=subscribe.downloader,
                        source=self.get_subscribe_source_keyword(subscribe),
                        version_rule_id=version_rule_id,
                        version_settings=merge_subscribe_version_settings(
                            subscribe, getattr(subscribe, "_version_rule", {})
                        ) if version_rule_id else None,
                    )

                    # 版本视图把事实汇总到父订阅；legacy 分支再从数据库同步。
                    if version_rule_id:
                        parent_subscribe = getattr(subscribe, "_version_parent")
                        self.__record_version_download_facts(
                            parent_subscribe, mediainfo, downloads, no_exists=lefts, runtime_view=subscribe,
                        )
                        if self.__finish_subscribe(parent_subscribe, mediainfo, meta):
                            archived_subscribe_ids.add(parent_subscribe.id)
                    else:
                        subscribe = SubscribeOper().get(subscribe.id)
                        if subscribe:
                            self.finish_subscribe_or_not(subscribe=subscribe, meta=meta, mediainfo=mediainfo,
                                                         downloads=downloads, lefts=lefts)
            finally:
                processed_torrents.clear()
                del processed_torrents
                subscribes.clear()
                del subscribes
                if progress_callback:
                    progress_callback(
                        value=100,
                        text="订阅资源匹配完成",
                        data={"total": total_num, "finished": total_num},
                    )
        finally:
            if lock_acquired:
                self._rlock.release()
                logger.debug(f"match Lock released at {datetime.now()}")

    def check(self, progress_callback: Optional[Callable[..., None]] = None) -> None:
        """
        定时检查订阅，更新订阅信息

        :param progress_callback: 定时服务进度更新回调
        """
        # 查询所有订阅
        subscribeoper = SubscribeOper()
        subscribes = subscribeoper.list()
        total_num = len(subscribes)
        if progress_callback:
            progress_callback(
                value=0,
                text=f"开始更新订阅元数据，共 {total_num} 个订阅 ...",
                data={"total": total_num, "finished": 0},
            )
        # 遍历订阅
        for index, subscribe in enumerate(subscribes, start=1):
            if global_vars.is_system_stopped:
                break
            logger.info(f'开始更新订阅元数据：{subscribe.name} ...')
            if progress_callback:
                progress_callback(
                    value=(index - 1) / total_num * 100 if total_num else 100,
                    text=f"正在更新订阅元数据（{index}/{total_num}）{subscribe.name} ...",
                    data={
                        "total": total_num,
                        "finished": index - 1,
                        "current": subscribe.id,
                    },
                )
            try:
                meta = build_subscribe_meta(subscribe)
            except ValueError:
                logger.error(f'订阅 {subscribe.name} 类型错误：{subscribe.type}')
                continue
            # 识别媒体信息
            mediainfo: MediaInfo = self.recognize_media(
                meta=meta,
                mtype=meta.type,
                **_subscribe_recognize_kwargs(subscribe),
                episode_group=subscribe.episode_group,
                cache=False,
            )
            if not mediainfo:
                logger.warn(
                    f'未识别到媒体信息，标题：{subscribe.name}，tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}')
                continue
            # 对于电视剧，获取当前季的总集数
            episodes = mediainfo.seasons.get(subscribe.season) or []
            progress_update = {}
            if subscribe.type == MediaType.TV.value and not subscribe.manual_total_episode and len(episodes):
                current_total_episode = len(episodes)
                # 外部事件只能向上覆盖主程序本次识别到的 TMDB 当前季总集数，已有订阅按最终 total 跟随持久化。
                total_episode = self.__apply_episodes_refresh(
                    current_total_episode, season=subscribe.season, mediainfo=mediainfo,
                    tmdbid=subscribe.tmdbid, doubanid=subscribe.doubanid,
                    bangumiid=subscribe.bangumiid,
                    anilistid=subscribe.anilistid,
                    media_source=subscribe.media_source,
                    media_id=subscribe.media_id,
                    subscribe_id=subscribe.id, scene="refresh")
                old_total_episode = subscribe.total_episode or 0
                if total_episode and total_episode < old_total_episode:
                    total_episode = self.__resolve_total_episode_decrease(
                        subscribe=subscribe,
                        candidate_total=total_episode,
                        meta=meta,
                        mediainfo=mediainfo,
                        mediakey=_subscribe_media_key(subscribe),
                    )
                if total_episode and total_episode != old_total_episode:
                    progress_update = self.__prepare_total_episode_change_fields(
                        subscribe=subscribe,
                        total_episode=total_episode,
                        old_total_episode=old_total_episode,
                    )
                else:
                    total_episode = subscribe.total_episode
                    progress_update = {"lack_episode": subscribe.lack_episode}
                    if subscribe.best_version and subscribe.type == MediaType.TV.value:
                        progress_update = self.__prepare_subscribe_progress_fields(subscribe=subscribe, no_exists={})
                logger.info(
                    f'订阅 {subscribe.name} 总集数变化，更新总集数为{total_episode}，'
                    f'缺失集数为{progress_update.get("lack_episode", subscribe.lack_episode)} ...')
            else:
                total_episode = subscribe.total_episode
                progress_update = {"lack_episode": subscribe.lack_episode}
                if subscribe.best_version and subscribe.type == MediaType.TV.value:
                    progress_update = self.__prepare_subscribe_progress_fields(subscribe=subscribe, no_exists={})
            # 更新TMDB信息
            update_data = {
                "name": mediainfo.title,
                "year": mediainfo.year,
                "vote": mediainfo.vote_average,
                "poster": mediainfo.get_poster_image(),
                "backdrop": mediainfo.get_backdrop_image(),
                "description": mediainfo.overview,
                "imdbid": mediainfo.imdb_id,
                "tvdbid": mediainfo.tvdb_id,
                "tmdbid": mediainfo.tmdb_id,
                "doubanid": mediainfo.douban_id,
                "bangumiid": mediainfo.bangumi_id,
                "anilistid": mediainfo.anilist_id,
                "media_source": resolve_media_identity(media=mediainfo)[0],
                "media_id": resolve_media_identity(media=mediainfo)[1],
                "total_episode": total_episode,
            }
            update_data.update(progress_update)
            for key, value in progress_update.items():
                setattr(subscribe, key, value)
            subscribeoper.update(subscribe.id, update_data)
            logger.info(f'{subscribe.name} 订阅元数据更新完成')
            if progress_callback:
                progress_callback(
                    value=index / total_num * 100 if total_num else 100,
                    text=f"订阅元数据（{index}/{total_num}）更新完成",
                    data={"total": total_num, "finished": index},
                )
        if progress_callback:
            progress_callback(value=100, text="订阅元数据更新完成")

    def get_subscribe_by_source(self, source: str) -> Optional[Subscribe]:
        """
        从来源获取订阅
        """
        source_keyword = self.parse_subscribe_source_keyword(source)
        if not source_keyword:
            return None
        # 只保留需要的字段动态获取订阅
        valid_fields = {
            k: v for k, v in source_keyword.items()
            if k in [
                "type", "season", "tmdbid", "doubanid", "bangumiid",
                "anilistid", "media_source", "media_id",
            ]
        }
        # 暂时不考虑订阅历史, 若有必要再添加
        return SubscribeOper().get_by(**valid_fields)

    @staticmethod
    def follow(progress_callback: Optional[Callable[..., None]] = None) -> None:
        """
        刷新follow的用户分享，并自动添加订阅

        :param progress_callback: 定时服务进度更新回调
        """
        follow_users: List[str] = SystemConfigOper().get(SystemConfigKey.FollowSubscribers)
        if not follow_users:
            if progress_callback:
                progress_callback(value=100, text="未配置 Follow 订阅用户，跳过刷新")
            return
        logger.info(f'开始刷新follow用户分享订阅 ...')
        success_count = 0
        subscribeoper = SubscribeOper()
        share_subscribes = MoviePilotServerHelper.get_subscribe_shares() or []
        total_num = len(share_subscribes)
        if progress_callback:
            progress_callback(
                value=0,
                text=f"开始刷新 Follow 订阅分享，共 {total_num} 条 ...",
                data={"total": total_num, "finished": 0},
            )
        for index, share_sub in enumerate(share_subscribes, start=1):
            if global_vars.is_system_stopped:
                break
            if progress_callback:
                progress_callback(
                    value=(index - 1) / total_num * 100 if total_num else 100,
                    text=f"正在处理 Follow 订阅分享（{index}/{total_num}）...",
                    data={"total": total_num, "finished": index - 1},
                )
            uid = share_sub.get("share_uid")
            if uid and uid in follow_users:
                # 订阅已存在则跳过
                if subscribeoper.exists(tmdbid=share_sub.get("tmdbid"),
                                        doubanid=share_sub.get("doubanid"),
                                        bangumiid=share_sub.get("bangumiid"),
                                        anilistid=share_sub.get("anilistid"),
                                        media_source=share_sub.get("media_source"),
                                        media_id=share_sub.get("media_id"),
                                        season=share_sub.get("season"),
                                        episode_group=share_sub.get("episode_group")):
                    continue
                # 已经订阅过跳过
                if subscribeoper.exist_history(tmdbid=share_sub.get("tmdbid"),
                                               doubanid=share_sub.get("doubanid"),
                                               bangumiid=share_sub.get("bangumiid"),
                                               anilistid=share_sub.get("anilistid"),
                                               media_source=share_sub.get("media_source"),
                                               media_id=share_sub.get("media_id"),
                                               season=share_sub.get("season"),
                                               episode_group=share_sub.get("episode_group")):
                    continue
                # 去除无效属性
                for key in list(share_sub.keys()):
                    if not hasattr(schemas.Subscribe(), key):
                        share_sub.pop(key)
                # 类型转换
                subscribe_in = schemas.Subscribe(**share_sub)
                mtype = MediaType(subscribe_in.type)
                # 豆瓣标题处理
                if (
                        subscribe_in.doubanid
                        or subscribe_in.bangumiid
                        or subscribe_in.anilistid
                        or normalize_media_source(subscribe_in.media_source)
                        not in (None, "themoviedb")
                ):
                    meta = MetaInfo(subscribe_in.name)
                    subscribe_in.name = meta.name
                    if subscribe_in.season is None:
                        subscribe_in.season = meta.begin_season
                # 标题转换
                if subscribe_in.name:
                    title = subscribe_in.name
                else:
                    title = None
                sid, message = SubscribeChain().add(mtype=mtype,
                                                    title=title,
                                                    year=subscribe_in.year,
                                                    tmdbid=subscribe_in.tmdbid,
                                                    season=subscribe_in.season,
                                                    episode_group=subscribe_in.episode_group,
                                                    doubanid=subscribe_in.doubanid,
                                                    bangumiid=subscribe_in.bangumiid,
                                                    anilistid=subscribe_in.anilistid,
                                                    media_source=subscribe_in.media_source,
                                                    media_id=subscribe_in.media_id,
                                                    username="订阅分享",
                                                    best_version=subscribe_in.best_version,
                                                    save_path=subscribe_in.save_path,
                                                    search_imdbid=subscribe_in.search_imdbid,
                                                    custom_words=subscribe_in.custom_words,
                                                    media_category=subscribe_in.media_category,
                                                    filter_groups=subscribe_in.filter_groups,
                                                    exist_ok=True)
                if sid:
                    success_count += 1
                    logger.info(f'follow用户分享订阅 {title} 添加成功')
                else:
                    logger.error(f'follow用户分享订阅 {title} 添加失败：{message}')
        logger.info(f'follow用户分享订阅刷新完成，共添加 {success_count} 个订阅')
        if progress_callback:
            progress_callback(
                value=100,
                text=f"Follow 订阅分享刷新完成，新增 {success_count} 个订阅",
                data={
                    "total": total_num,
                    "finished": total_num,
                    "added": success_count,
                },
            )

    async def cache_calendar(
            self,
            progress_callback: Optional[Callable[..., None]] = None,
    ) -> None:
        """
        预缓存订阅日历，实际上就是查询一遍所有订阅的媒体信息
        前端请示是异常的，所以需要使用异步缓存方法

        :param progress_callback: 定时服务进度更新回调
        """
        logger.info(f'开始预缓存订阅日历 ...')
        subscribes = await SubscribeOper().async_list()
        total_num = len(subscribes)
        if progress_callback:
            progress_callback(
                value=0,
                text=f"开始预缓存订阅日历，共 {total_num} 个订阅 ...",
                data={"total": total_num, "finished": 0},
            )
        for index, subscribe in enumerate(subscribes, start=1):
            if global_vars.is_system_stopped:
                break
            if progress_callback:
                progress_callback(
                    value=(index - 1) / total_num * 100 if total_num else 100,
                    text=f"正在预缓存订阅日历（{index}/{total_num}）{subscribe.name} ...",
                    data={
                        "total": total_num,
                        "finished": index - 1,
                        "current": subscribe.id,
                    },
                )
            try:
                mtype = MediaType(subscribe.type)
            except ValueError:
                logger.error(f'订阅 {subscribe.name} 类型错误：{subscribe.type}')
                continue
            # 先按订阅的主媒体身份预热对应数据源，再对 TMDB 额外预热分集接口。
            mediainfo: MediaInfo = await self.async_recognize_media(
                mtype=mtype,
                **_subscribe_recognize_kwargs(subscribe),
                episode_group=subscribe.episode_group,
                cache=False,
            )
            if not mediainfo:
                logger.warn(
                    f'未识别到媒体信息，标题：{subscribe.name}，'
                    f'媒体源：{subscribe.media_source}，媒体ID：{subscribe.media_id}')
                continue
            if mtype == MediaType.TV and mediainfo.source == "themoviedb" and mediainfo.tmdb_id:
                episodes = await TmdbChain().async_tmdb_episodes(tmdbid=mediainfo.tmdb_id,
                                                                 season=subscribe.season,
                                                                 episode_group=subscribe.episode_group)
                if not episodes:
                    logger.warn(
                        f'未识别到季集信息，标题：{subscribe.name}，tmdbid：{mediainfo.tmdb_id}，季：{subscribe.season}')
                    continue
            if progress_callback:
                progress_callback(
                    value=index / total_num * 100 if total_num else 100,
                    text=f"订阅日历（{index}/{total_num}）预缓存完成",
                    data={"total": total_num, "finished": index},
                )
        logger.info(f'订阅日历预缓存完成')
        if progress_callback:
            progress_callback(value=100, text="订阅日历预缓存完成")

    @staticmethod
    def __update_subscribe_note(subscribe: Subscribe, downloads: Optional[List[Context]]):
        """
        更新已下载信息到note字段
        """
        # 查询现有Note
        if not downloads:
            return
        note = []
        if subscribe.note:
            note = subscribe.note or []
        for context in downloads:
            meta = context.meta_info
            mediainfo = context.media_info
            if subscribe.tmdbid and mediainfo.tmdb_id \
                    and mediainfo.tmdb_id != subscribe.tmdbid:
                continue
            if subscribe.doubanid and mediainfo.douban_id \
                    and mediainfo.douban_id != subscribe.doubanid:
                continue
            subscribe_bangumiid = subscribe.bangumiid
            media_bangumiid = mediainfo.bangumi_id
            if subscribe_bangumiid and media_bangumiid \
                    and media_bangumiid != subscribe_bangumiid:
                continue
            subscribe_anilistid = subscribe.anilistid
            media_anilistid = mediainfo.anilist_id
            if subscribe_anilistid and media_anilistid \
                    and media_anilistid != subscribe_anilistid:
                continue
            subscribe_source, subscribe_media_id = resolve_media_identity(media=subscribe)
            media_source, media_id = resolve_media_identity(media=mediainfo)
            if subscribe_source == media_source and subscribe_media_id and media_id \
                    and subscribe_media_id != media_id:
                continue
            items = []
            if mediainfo.type == MediaType.TV:
                # 电视剧有集数，使用 episode_list
                items = meta.episode_list
            elif mediainfo.type == MediaType.MOVIE:
                # 电影只有一个条目，设置为 [1]
                items = [1]
            if not items:
                continue
            # 合并已下载的集数或电影项（去重）
            note = list(set(note).union(set(items)))
        # 更新订阅
        if note:
            SubscribeOper().update(subscribe.id, {
                "note": note
            })

    @staticmethod
    def __get_downloaded(subscribe: Subscribe) -> List[int]:
        """
        获取已下载过的集数或电影。

        洗版分支只返回 priority==100 的完成集；priority<100 的集仍要继续搜索更高
        优先级版本，不能并入返回值（会让下游把 pending 减空、订阅卡死）。
        note 由非洗版分支消费，用于洗版关闭后的迁移读取。
        """
        if subscribe.best_version:
            if subscribe.type == MediaType.TV.value:
                completed = SubscribeChain.__get_best_version_completed_episodes(subscribe)
                if completed:
                    logger.info(f'订阅 {subscribe.name} 第{subscribe.season}季 已完成洗版剧集：{completed}')
                return completed
            return []
        note = subscribe.note or []
        if not note:
            return []
        # 针对 TV 类型，返回已下载的集数
        if subscribe.type == MediaType.TV.value:
            logger.info(f'订阅 {subscribe.name} 第{subscribe.season}季 已下载集数：{note}')
            return note
        # 针对 Movie 类型，直接返回已下载的电影
        if subscribe.type == MediaType.MOVIE.value:
            logger.info(f'订阅 {subscribe.name} 已下载内容：{note}')
            return note
        return []

    @staticmethod
    def __get_downloaded_by_season(subscribe: Subscribe) -> Dict[int, set]:
        """
        按季还原本订阅已下载集,{季号: {集号}}。

        平铺 note 无季维度,无法区分跨季同集号(整剧订阅 S1E03 与 S2E03);
        多季场景以下载历史(subscribe_id 关联, seasons/episodes 字段)为准。
        """
        result: Dict[int, set] = {}
        if subscribe.type != MediaType.TV.value or not subscribe.id:
            return result
        try:
            histories = DownloadHistoryOper().list_by_subscribe(subscribe.id)
        except Exception as err:
            logger.warning(f'查询订阅 {subscribe.name} 下载历史失败: {err}')
            return result
        for history in histories or []:
            season_str = (history.seasons or "").strip().upper()
            if not season_str.startswith("S"):
                continue
            try:
                season_num = int(season_str[1:])
            except ValueError:
                continue
            episodes = result.setdefault(season_num, set())
            for part in (history.episodes or "").upper().split(","):
                part = part.strip().lstrip("E")
                if not part:
                    continue
                if "-" in part:
                    # E01-E02 范围格式(两段都可能带 E 前缀)
                    try:
                        start_s, end_s = part.split("-", 1)
                        episodes.update(range(int(start_s.lstrip("E")), int(end_s.lstrip("E")) + 1))
                    except ValueError:
                        continue
                else:
                    try:
                        episodes.add(int(part))
                    except ValueError:
                        continue
        return result

    @classmethod
    def __prepare_subscribe_progress_fields(
            cls,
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
            update_data["lack_episode"] = cls.compute_lack_episode(subscribe, no_exists=no_exists)
            if subscribe.best_version and not cls.__is_full_best_version_enabled(subscribe):
                update_data["current_priority"] = cls.get_best_version_current_priority(subscribe)
        if update_data and touch_last_update:
            update_data["last_update"] = datetime.now().strftime('%Y-%m-%d %H:%M:%S')
        return update_data

    @staticmethod
    def __apply_subscribe_update(
            subscribe: Subscribe, update_data: Dict[str, Any], persist: bool = True,
    ) -> None:
        """写入订阅字段并同步内存对象；版本运行视图可关闭父行字段写入。"""
        if not update_data:
            return
        if persist:
            SubscribeOper().update(subscribe.id, update_data)
        for key, value in update_data.items():
            setattr(subscribe, key, value)

    @staticmethod
    def __persist_version_progress(
            parent: Subscribe, rule_id: str, view: Subscribe, completed: Optional[bool] = None,
            no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
    ) -> None:
        """替换父订阅中的单版本进度并持久化 JSON 快照。"""
        if getattr(view, "_force_search", False):
            # 强制搜索的缺集只用于本轮匹配，不能覆盖上次成功查库的运行事实。
            view = copy.copy(view)
            view.skip_library_check = parent.skip_library_check
            no_exists = None
        if _version_uses_library(view):
            view._known_episodes = SubscribeChain.__get_version_known_episodes(view, no_exists)
        view.lack_episode = SubscribeChain.compute_lack_episode(view, no_exists=no_exists)
        progress = copy.deepcopy(parent.version_progress or {})
        progress[str(rule_id)] = build_subscribe_version_progress(view, completed=completed)
        SubscribeOper().update(parent.id, {"version_progress": progress})
        parent.version_progress = progress

    def __refresh_subscribe_progress_with_no_exists(
            self,
            subscribe: Subscribe,
            no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
            touch_last_update: Optional[bool] = False,
            scene: str = "download",
            persist: bool = True,
    ) -> Dict[str, Any]:
        """
        使用已解析的缺失信息刷新订阅进度，避免下载链路重复查询媒体库。
        """
        old_lack_episode = subscribe.lack_episode
        old_current_priority = subscribe.current_priority
        update_data = self.__prepare_subscribe_progress_fields(
            subscribe=subscribe,
            no_exists=no_exists,
            touch_last_update=touch_last_update,
        )
        if not update_data:
            return {"scene": scene, "updated": False, "fields": [], "reason": "unsupported_subscribe_type"}

        effective_data = {
            key: value
            for key, value in update_data.items()
            if getattr(subscribe, key, None) != value
        }
        if not effective_data:
            logger.debug(
                f"订阅 {subscribe.id} 进度无变化，跳过空写：scene={scene}，"
                f"lack_episode={subscribe.lack_episode}，current_priority={subscribe.current_priority}"
            )
            return {
                "scene": scene,
                "updated": False,
                "fields": [],
                "lack_episode": subscribe.lack_episode,
                "current_priority": subscribe.current_priority,
                "reason": "unchanged",
            }

        self.__apply_subscribe_update(subscribe, effective_data, persist=persist)
        logger.info(
            f"订阅 {subscribe.id} 进度刷新：scene={scene}，fields={list(effective_data)}，"
            f"lack_episode {old_lack_episode}->{subscribe.lack_episode}，"
            f"current_priority {old_current_priority}->{subscribe.current_priority}，reason=updated"
        )
        return {
            "scene": scene,
            "updated": True,
            "fields": list(effective_data),
            "lack_episode": effective_data.get("lack_episode", subscribe.lack_episode),
            "current_priority": effective_data.get("current_priority", subscribe.current_priority),
            "reason": "updated",
        }

    def refresh_subscribe_progress(self, subscribe: Subscribe, *, scene: str = "update") -> Dict[str, Any]:
        """
        与订阅下载串行，基于锁内读取的最新订阅重新计算并持久化进度。
        """
        if not self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
            logger.warning(f"订阅 {subscribe.id} 进度重算上锁超时，保留现有进度")
            return {"scene": scene, "updated": False, "fields": [], "reason": "lock_timeout"}
        try:
            # 调用方快照可能早于等待中的 RSS 下载，必须在取得同一把锁后重新读取。
            latest = SubscribeOper().get(subscribe.id)
            if not latest:
                return {"scene": scene, "updated": False, "fields": [], "reason": "subscribe_not_found"}
            version_rule_id = getattr(subscribe, "_version_rule_id", None)
            if version_rule_id:
                rule = next((rule for rule in expand_subscribe_version_rules(latest)
                             if str(rule["id"]) == version_rule_id), None)
                if not rule:
                    return {"scene": scene, "updated": False, "fields": [], "reason": "version_not_found"}
                latest = build_subscribe_version_view(latest, rule)
            summary = self.__refresh_subscribe_progress(latest, scene=scene)
            for field in summary["fields"]:
                setattr(subscribe, field, copy.deepcopy(getattr(latest, field)))
            if not version_rule_id and summary["reason"] == "unchanged" and hasattr(latest, "version_progress"):
                setattr(subscribe, "version_progress", copy.deepcopy(getattr(latest, "version_progress")))
            if version_rule_id and summary["reason"] in ("updated", "unchanged"):
                for field in ("note", "episode_priority", "_known_episodes"):
                    setattr(subscribe, field, copy.deepcopy(getattr(latest, field, None)))
                for field in ("version_progress", "total_episode"):
                    setattr(getattr(subscribe, "_version_parent"), field, copy.deepcopy(
                        getattr(getattr(latest, "_version_parent"), field),
                    ))
            return summary
        finally:
            self._rlock.release()

    def __refresh_subscribe_progress(self, subscribe: Subscribe, *, scene: str) -> Dict[str, Any]:
        """在订阅锁保护下刷新同一份最新父订阅及各版本进度。"""
        if subscribe.type != MediaType.TV.value:
            return {"scene": scene, "updated": False, "fields": [], "reason": "unsupported_subscribe_type"}

        version_rule_id = getattr(subscribe, "_version_rule_id", None)
        if subscribe.version_rules and not version_rule_id:
            original_total_episode = subscribe.total_episode
            summaries = {
                str(rule["id"]): self.__refresh_subscribe_progress(
                    build_subscribe_version_view(subscribe, rule), scene=scene,
                )
                for rule in expand_subscribe_version_rules(subscribe)
            }
            updated = any(item["updated"] for item in summaries.values())
            failed = any(
                item["reason"] in ("recognize_failed", "resolve_missing_failed", "media_query_failed")
                for item in summaries.values()
            )
            fields = ["version_progress"] if updated else []
            if subscribe.total_episode != original_total_episode:
                fields.append("total_episode")
            return {
                "scene": scene,
                "updated": updated,
                "fields": fields,
                "versions": summaries,
                "reason": (
                    "resolve_missing_failed"
                    if failed
                    else "updated"
                    if updated
                    else ("unchanged" if summaries else "no_enabled_versions")
                ),
            }

        no_exists = None
        mediainfo = None
        total_episode_updated = False
        if not subscribe.best_version:
            meta = build_subscribe_meta(subscribe)
            mediainfo = self.recognize_media(
                meta=meta,
                mtype=meta.type,
                **_subscribe_recognize_kwargs(subscribe),
                episode_group=subscribe.episode_group,
                cache=False,
            )
            if not mediainfo:
                return {"scene": scene, "updated": False, "fields": [], "reason": "recognize_failed"}
            effective_total_episode = self.__resolve_effective_total_episode(subscribe, mediainfo)
            mediakey = _subscribe_media_key(subscribe)
            try:
                exist_flag, no_exists = self.resolve_subscribe_missing(
                    subscribe=subscribe,
                    meta=meta,
                    mediainfo=mediainfo,
                    mediakey=mediakey,
                )
            except MediaServerQueryError as err:
                # 媒体库查询失败时缺集未知，不写回进度，下一轮重新查询。
                logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮不刷新进度：{err}")
                return {"scene": scene, "updated": False, "fields": [], "reason": "media_query_failed"}
            if not exist_flag and not no_exists:
                return {"scene": scene, "updated": False, "fields": [], "reason": "resolve_missing_failed"}
            if version_rule_id and effective_total_episode != subscribe.total_episode:
                # 缺集解析使用增长后的目标范围，成功后同步到版本，避免截断新集号。
                subscribe.total_episode = effective_total_episode
                total_episode_updated = True
                parent = getattr(subscribe, "_version_parent")
                if _version_uses_library(subscribe) and not subscribe.manual_total_episode \
                        and (subscribe.episode_group or None) == (parent.episode_group or None):
                    self.__apply_subscribe_update(parent, {"total_episode": effective_total_episode})

        summary = self.__refresh_subscribe_progress_with_no_exists(
            subscribe=subscribe,
            no_exists=no_exists,
            touch_last_update=False,
            scene=scene,
            persist=not version_rule_id,
        )
        if total_episode_updated:
            summary["fields"].append("total_episode")
        if version_rule_id:
            self.__persist_version_progress(
                getattr(subscribe, "_version_parent"), version_rule_id, subscribe, no_exists=no_exists,
            )
        return summary

    def backfill_existing_episodes(
            self,
            subscribe: Subscribe,
            episodes: List[Union[int, str]],
            priority: Optional[int] = None,
            scene: str = "backfill",
    ) -> Dict[str, Any]:
        """
        将媒体库既有剧集补写为订阅下载事实，并按需刷新进度字段。
        """
        accepted = []
        ignored = []
        priority_updated = []
        priority_ignored = []
        target_episodes = set(self.__get_best_version_target_episodes(subscribe))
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
            episode_priority = self.__get_episode_priority(subscribe)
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

        should_refresh_progress = subscribe.type == MediaType.TV.value and (accepted or priority_updated)
        progress_summary = None
        if should_refresh_progress and subscribe.best_version:
            update_data.update(self.__prepare_subscribe_progress_fields(
                subscribe=subscribe,
                touch_last_update=True,
            ))

        if update_data:
            self.__apply_subscribe_update(subscribe, update_data)
            summary["fields"] = list(update_data)
        if should_refresh_progress and not subscribe.best_version:
            progress_summary = self.refresh_subscribe_progress(subscribe, scene=scene)
        if progress_summary is not None:
            summary["progress"] = progress_summary
        summary["updated"] = bool(update_data)
        if progress_summary:
            summary["updated"] = summary["updated"] or bool(progress_summary.get("updated"))
        return summary

    def __record_subscribe_download_facts(
            self,
            subscribe: Subscribe,
            *,
            mediainfo: MediaInfo,
            downloads: Optional[List[Context]],
            persist: bool = True,
    ) -> Dict[str, Any]:
        """
        记录主程序本轮下载产生的订阅事实，并返回本轮覆盖摘要。
        """
        if not downloads:
            return {"episodes": [], "fields": [], "updated": False}

        covered_episodes = set()
        written_priorities: Dict[str, int] = {}
        used_full_coverage_fallback = False
        episode_priority = self.__get_episode_priority(subscribe)
        note_set = {
            int(episode)
            for episode in subscribe.note or []
            if str(episode).isdigit()
        }
        update_data: Dict[str, Any] = {}

        for download in downloads:
            media = download.media_info
            if subscribe.tmdbid and media.tmdb_id and media.tmdb_id != subscribe.tmdbid:
                continue
            if subscribe.doubanid and media.douban_id and media.douban_id != subscribe.doubanid:
                continue

            if subscribe.type == MediaType.MOVIE.value and media.type == MediaType.MOVIE:
                note_set.add(1)
                covered_episodes.add(1)
                continue

            if subscribe.type != MediaType.TV.value or media.type != MediaType.TV:
                continue

            selected_episodes = getattr(download, "selected_episodes", None)
            if selected_episodes:
                episodes = selected_episodes
            elif download.meta_info and download.meta_info.episode_list:
                episodes = download.meta_info.episode_list
            elif download.confirmed_full_coverage:
                episodes = self.__get_best_version_target_episodes(subscribe)
                used_full_coverage_fallback = True
            else:
                episodes = []

            valid_episodes = []
            for episode in episodes:
                try:
                    episode_number = int(episode)
                except (TypeError, ValueError):
                    continue
                if episode_number not in self.__get_best_version_target_episodes(subscribe):
                    continue
                valid_episodes.append(episode_number)
            if not valid_episodes:
                continue

            priority = download.torrent_info.pri_order
            if (
                    self.__is_full_best_version_enabled(subscribe)
                    and download.confirmed_full_coverage
                    and isinstance(priority, int)
                    and not isinstance(priority, bool)
                    and priority > (subscribe.current_priority or 0)
            ):
                subscribe.current_priority = priority
                update_data["current_priority"] = priority
            for episode_number in valid_episodes:
                note_set.add(episode_number)
                covered_episodes.add(episode_number)
                episode_key = str(episode_number)
                old_priority = episode_priority.get(episode_key)
                if isinstance(priority, int) and not isinstance(priority, bool) \
                        and (old_priority is None or priority > old_priority):
                    episode_priority[episode_key] = priority
                    written_priorities[episode_key] = priority

        if covered_episodes:
            update_data["note"] = sorted(note_set)
            if subscribe.type == MediaType.TV.value:
                update_data["episode_priority"] = episode_priority
            update_data["last_update"] = datetime.now().strftime('%Y-%m-%d %H:%M:%S')

        if update_data:
            self.__apply_subscribe_update(subscribe, update_data, persist=persist)
            logger.info(
                f"{mediainfo.title_year} 订阅 {subscribe.id} 第 {subscribe.season} 季记录下载事实："
                f"mode=best_version:{subscribe.best_version},full:{subscribe.best_version_full}，"
                f"covered_episodes={sorted(covered_episodes)}，episode_priority={written_priorities}，"
                f"confirmed_full_coverage_fallback={used_full_coverage_fallback}"
            )
        return {
            "episodes": sorted(covered_episodes),
            "fields": list(update_data),
            "updated": bool(update_data),
        }

    def __record_version_download_facts(
            self, subscribe: Subscribe, mediainfo: MediaInfo, downloads: Optional[List[Context]],
            no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
            runtime_view: Optional[Subscribe] = None,
    ) -> None:
        """把本轮下载事实写入各自版本视图，避免污染父订阅 legacy 进度字段。"""
        downloads_by_rule: Dict[str, List[Context]] = {}
        for context in downloads or []:
            rule_id = getattr(context, "version_rule_id", None)
            if rule_id:
                downloads_by_rule.setdefault(str(rule_id), []).append(context)
        for rule in expand_subscribe_version_rules(subscribe):
            rule_id = str(rule.get("id"))
            view = build_subscribe_version_view(subscribe, rule)
            is_current_version = runtime_view is not None \
                and getattr(runtime_view, "_version_rule_id", None) == rule_id
            if is_current_version:
                # RSS 下载后尚未保存范围；当前版本沿用本轮识别，兄弟版本保留各自快照。
                view.total_episode = runtime_view.total_episode
            version_downloads = downloads_by_rule.get(rule_id, [])
            if version_downloads:
                self.__record_subscribe_download_facts(
                    subscribe=view, mediainfo=mediainfo, downloads=version_downloads, persist=False,
                )
            force_search = is_current_version and getattr(runtime_view, "_force_search", False)
            version_missing = None if force_search else no_exists
            if _version_uses_library(view) and version_missing is None and not force_search:
                try:
                    exist_flag, version_missing = self.resolve_subscribe_missing(
                        subscribe=view, meta=build_subscribe_meta(view), mediainfo=mediainfo,
                    )
                except MediaServerQueryError as err:
                    logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮不刷新版本媒体库缺集：{err}")
                    exist_flag, version_missing = False, None
                if not exist_flag and not version_missing:
                    version_missing = None
            self.__refresh_subscribe_progress_with_no_exists(
                subscribe=view, no_exists=version_missing, touch_last_update=bool(version_downloads),
                scene="version_download", persist=False,
            )
            completed = self.is_subscribe_complete(view)
            self.__persist_version_progress(
                subscribe, rule_id, view, completed=completed, no_exists=version_missing,
            )

    def __finish_subscribe(self, subscribe: Subscribe, mediainfo: MediaInfo, meta: MetaBase) -> bool:
        """完成订阅并返回是否归档；多版本仅在所有启用版本完成时归档。"""
        rules = expand_subscribe_version_rules(subscribe)
        if subscribe.version_rules:
            progress = subscribe.version_progress or {}
            if not rules:
                logger.info("订阅 %s 没有启用版本，不自动归档", subscribe.id)
                return False
            if not all(bool(progress.get(rule.get("id"), {}).get("completed")) for rule in rules):
                logger.info("订阅 %s 仍有启用版本未完成，不归档", subscribe.id)
                return False
        # 如果订阅状态为待定（P），说明订阅信息尚未完全更新，无法完成订阅
        if subscribe.state == "P":
            return False
        # 发送订阅完成判定事件，在写入 DB 前，允许外部据完结策略否决本次自动完成
        completion_event = eventmanager.send_event(
            ChainEventType.SubscribeCompletionCheck,
            SubscribeCompletionCheckEventData(subscribe=subscribe, mediainfo=mediainfo, meta=meta))
        if completion_event and completion_event.event_data:
            completion_data: SubscribeCompletionCheckEventData = completion_event.event_data
            if completion_data.cancel:
                logger.info(f'{mediainfo.title_year} 完成被 [{completion_data.source}] 否决：{completion_data.reason}')
                return False
        # 完成订阅（锁定并校验订阅仍存在，原子写入完成历史并删除原订阅，防止旧快照在删除后重建历史）
        msgstr = "订阅" if not subscribe.best_version else "洗版"
        subscribeoper = SubscribeOper()
        if not subscribeoper.complete(subscribe.id, subscribe.to_dict()):
            logger.info(f'{mediainfo.title_year} 订阅（ID={subscribe.id}）已不存在或已被处理，跳过完成归档')
            return False
        logger.info(f'{mediainfo.title_year} 完成{msgstr}')
        # 发送通知
        if mediainfo.type == MediaType.TV:
            link = settings.MP_DOMAIN('#/subscribe/tv?tab=mysub')
        else:
            link = settings.MP_DOMAIN('#/subscribe/movie?tab=mysub')
        # 完成订阅按规则发送消息
        self.post_message(
            schemas.Notification(
                mtype=NotificationType.Subscribe,
                ctype=ContentType.SubscribeComplete,
                image=mediainfo.get_message_image(),
                link=link,
                username=subscribe.username
            ),
            meta=meta,
            mediainfo=mediainfo,
            msgstr=msgstr,
            username=subscribe.username
        )
        # 发送事件
        eventmanager.send_event(EventType.SubscribeComplete, {
            "subscribe_id": subscribe.id,
            "subscribe_info": subscribe.to_dict(),
            "mediainfo": mediainfo.to_dict(),
        })
        # 统计订阅
        MoviePilotServerHelper.sub_done_async({
            "tmdbid": mediainfo.tmdb_id,
            "doubanid": mediainfo.douban_id,
            "bangumiid": mediainfo.bangumi_id,
            "anilistid": mediainfo.anilist_id,
            "media_source": subscribe.media_source,
            "media_id": subscribe.media_id,
            "season": subscribe.season,
        })
        return True

    def remote_list(
            self,
            arg_str: str = "",
            channel: MessageChannel = None,
            userid: Union[str, int] = None,
            source: Optional[str] = None,
    ):
        """
        /subscribes 统一入口。
        """
        request = subscribe_interaction_manager.create_or_replace(
            user_id=userid,
            command="/subscribes",
            channel=channel,
            source=source,
            username=None,
        )
        normalized_arg = (arg_str or "").strip()
        if normalized_arg and self.handle_text_interaction(
                channel=channel,
                source=source,
                userid=userid,
                username="",
                text=normalized_arg,
        ):
            return
        self._render_subscribe_interaction(
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username="",
        )

    @staticmethod
    def parse_callback(callback_data: str) -> Optional[Tuple[str, str]]:
        """
        解析 /subscribes 按钮回调。
        """
        if not callback_data.startswith("subscribes:"):
            return None
        parts = callback_data.split(":")
        if len(parts) < 3:
            return None
        return parts[1], parts[2]

    def handle_callback_interaction(
            self,
            callback_data: str,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
            original_message_id: Optional[Union[str, int]] = None,
            original_chat_id: Optional[str] = None,
    ) -> bool:
        """
        处理 /subscribes 按钮交互。
        """
        parsed = self.parse_callback(callback_data)
        if not parsed:
            return False

        request_id, action = parsed
        request = subscribe_interaction_manager.get_by_id(request_id, userid)
        if not request:
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="订阅交互已失效，请重新发送 /subscribes",
                )
            )
            return True

        request.channel = channel
        request.source = source
        request.username = username

        if action == "close":
            subscribe_interaction_manager.remove(request.request_id)
            update_or_post_message(
                chain=self,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="订阅管理",
                text="订阅交互已结束",
                original_message_id=original_message_id,
                original_chat_id=original_chat_id,
            )
            return True

        if action == "page-prev":
            request.page = max(0, request.page - 1)
            request.awaiting_input = None
        elif action == "page-next":
            request.page += 1
            request.awaiting_input = None
        elif action in {"search", "delete"}:
            request.awaiting_input = action
        elif action == "refresh":
            request.awaiting_input = None
            self._run_refresh_action(channel, source, userid, username)
        elif action == "refresh-list":
            request.awaiting_input = None
        elif action == "metadata":
            request.awaiting_input = None
            self._run_metadata_refresh_action(channel, source, userid, username)

        self._render_subscribe_interaction(
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
        )
        return True

    def handle_text_interaction(
            self,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
            text: str,
    ) -> bool:
        """
        处理 /subscribes 文本补充输入。
        """
        request = subscribe_interaction_manager.get_by_user(userid)
        if not request:
            return False

        request.channel = channel
        request.source = source
        request.username = username

        normalized = (text or "").strip()
        lowered = normalized.lower()

        if lowered in {"退出", "关闭", "q", "quit", "exit"}:
            subscribe_interaction_manager.remove(request.request_id)
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="订阅交互已结束",
                    save_history=False,
                )
            )
            return True

        if lowered in {"取消", "cancel", "返回", "back"}:
            request.awaiting_input = None
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"刷新列表", "列表", "list"}:
            request.awaiting_input = None
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"刷新", "refresh"}:
            request.awaiting_input = None
            self._run_refresh_action(channel, source, userid, username)
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"元数据", "刷新元数据", "metadata"}:
            request.awaiting_input = None
            self._run_metadata_refresh_action(channel, source, userid, username)
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"p", "prev", "上一页"}:
            request.awaiting_input = None
            request.page = max(0, request.page - 1)
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"n", "next", "下一页"}:
            request.awaiting_input = None
            request.page += 1
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        search_match = re.match(r"^(?:搜索|search)\s+(.+)$", normalized, re.IGNORECASE)
        delete_match = re.match(r"^(?:删除|delete)\s+(.+)$", normalized, re.IGNORECASE)

        if request.awaiting_input == "search":
            success, message = self._run_search_action(
                normalized, channel, source, userid, username
            )
            request.awaiting_input = None
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if request.awaiting_input == "delete":
            success, message = self._delete_subscribes(normalized)
            request.awaiting_input = None
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if search_match:
            success, message = self._run_search_action(
                search_match.group(1), channel, source, userid, username
            )
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if delete_match:
            success, message = self._delete_subscribes(delete_match.group(1))
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_subscribe_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        self.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title=self._subscribe_usage_hint(request.awaiting_input),
            )
        )
        return True

    def _render_subscribe_interaction(
            self,
            request,
            channel: MessageChannel,
            source: Optional[str],
            userid: Union[str, int],
            username: Optional[str],
            original_message_id: Optional[Union[str, int]] = None,
            original_chat_id: Optional[str] = None,
    ) -> None:
        """
        渲染 /subscribes 当前页面。
        """
        subscribes = SubscribeOper().list()
        page_size = (
            self._button_page_size
            if supports_interaction_buttons(channel)
            else self._text_page_size
        )
        page_subscribes, page, total_pages = page_items(
            subscribes, request.page, page_size
        )
        request.page = page

        if subscribes:
            body = self._format_subscribe_list(page_subscribes, channel=channel)
            footer = [
                f"第 {page + 1}/{total_pages} 页，共 {len(subscribes)} 个订阅",
                self._subscribe_prompt(request.awaiting_input),
                self._subscribe_usage_hint(request.awaiting_input),
            ]
            text = "\n\n".join([body, *[line for line in footer if line]])
        else:
            text = "当前没有任何订阅。\n\n输入 `退出` 结束交互。"

        buttons = None
        if supports_interaction_buttons(channel):
            buttons = build_navigation_buttons(
                "subscribes", request, page, total_pages
            )
            buttons.extend(
                [
                    [
                        {
                            "text": "搜索订阅",
                            "callback_data": f"subscribes:{request.request_id}:search",
                        },
                        {
                            "text": "删除订阅",
                            "callback_data": f"subscribes:{request.request_id}:delete",
                        },
                        {
                            "text": "刷新订阅",
                            "callback_data": f"subscribes:{request.request_id}:refresh",
                        },
                    ],
                    [
                        {
                            "text": "刷新元数据",
                            "callback_data": f"subscribes:{request.request_id}:metadata",
                        },
                        {
                            "text": "刷新列表",
                            "callback_data": f"subscribes:{request.request_id}:refresh-list",
                        },
                        {
                            "text": "关闭",
                            "callback_data": f"subscribes:{request.request_id}:close",
                        },
                    ],
                ]
            )

        update_or_post_message(
            chain=self,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="订阅管理",
            text=text,
            buttons=buttons,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
        )

    def _format_subscribe_list(
            self, subscribes: List[Subscribe], channel: Optional[MessageChannel]
    ) -> str:
        """
        根据渠道能力格式化订阅列表。
        """
        if supports_markdown(channel):
            rows = [
                [
                    subscribe.id,
                    subscribe.name,
                    subscribe.type,
                    subscribe.year or "-",
                    self._format_subscribe_progress(subscribe),
                    self._format_subscribe_state(subscribe.state),
                ]
                for subscribe in subscribes
            ]
            return format_markdown_table(
                headers=["ID", "名称", "类型", "年份", "季/进度", "状态"],
                rows=rows,
            )

        lines = []
        for subscribe in subscribes:
            lines.append(
                f"{subscribe.id}. {subscribe.name}（{subscribe.year or '-'}）"
                f" | {subscribe.type}"
                f" | {self._format_subscribe_progress(subscribe)}"
                f" | 状态：{self._format_subscribe_state(subscribe.state)}"
            )
        return "\n".join(lines)

    @staticmethod
    def _format_subscribe_state(state: Optional[str]) -> str:
        """
        订阅状态显示文本。
        """
        mapping = {
            "N": "新建",
            "R": "订阅中",
            "P": "待定",
            "S": "暂停",
        }
        return mapping.get(state or "", state or "-")

    @staticmethod
    def _format_subscribe_progress(subscribe: Subscribe) -> str:
        """
        构造订阅的季和进度说明。
        """
        if subscribe.type == MediaType.MOVIE.value:
            return "电影"
        season = subscribe.season if subscribe.season is not None else 1
        if subscribe.total_episode:
            lack_episode = (
                subscribe.lack_episode
                if subscribe.lack_episode is not None
                else subscribe.total_episode
            )
            downloaded = max(subscribe.total_episode - lack_episode, 0)
            return f"第{season}季 [{downloaded}/{subscribe.total_episode}]"
        return f"第{season}季"

    @staticmethod
    def _subscribe_prompt(awaiting_input: Optional[str]) -> str:
        """
        返回当前输入模式提示。
        """
        if awaiting_input == "search":
            return "当前操作：搜索订阅，请输入订阅 ID，多个 ID 用空格分隔，或输入 all 搜索全部。"
        if awaiting_input == "delete":
            return "当前操作：删除订阅，请输入订阅 ID，多个 ID 用空格分隔。"
        return ""

    @staticmethod
    def _subscribe_usage_hint(awaiting_input: Optional[str]) -> str:
        """
        返回 /subscribes 的文本操作提示。
        """
        if awaiting_input == "search":
            return "输入订阅 ID 或 all；输入 `取消` 返回列表，输入 `退出` 结束交互。"
        if awaiting_input == "delete":
            return "输入一个或多个订阅 ID；输入 `取消` 返回列表，输入 `退出` 结束交互。"
        return (
            "可输入：`搜索 <id...|all>`、`删除 <id...>`、`刷新`、`刷新元数据`、`n`、`p`、`退出`。"
        )

    def _run_refresh_action(
            self,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
    ) -> None:
        """
        执行订阅刷新。
        """
        self.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="开始刷新订阅...",
            )
        )
        self.refresh()
        self.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="订阅刷新执行完成",
            )
        )

    def _run_metadata_refresh_action(
            self,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
    ) -> None:
        """
        执行订阅元数据刷新。
        """
        self.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="开始刷新订阅元数据...",
            )
        )
        self.check()
        self.post_message(
            schemas.Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="订阅元数据刷新完成",
            )
        )

    @staticmethod
    def _parse_subscribe_ids(arg_str: str) -> List[int]:
        """
        从输入中提取订阅 ID。
        """
        return [int(item) for item in re.findall(r"\d+", arg_str or "")]

    def _run_search_action(
            self,
            arg_str: str,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
    ) -> Tuple[bool, str]:
        """
        手动执行订阅搜索。
        """
        normalized = (arg_str or "").strip()
        if not normalized or normalized.lower() in {"all", "全部", "所有"}:
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="开始搜索所有订阅...",
                )
            )
            self.search(state="N,R,P", manual=True)
            return True, "所有订阅搜索完成"

        subscribe_ids = self._parse_subscribe_ids(normalized)
        if not subscribe_ids:
            return False, "请输入订阅 ID，多个 ID 用空格分隔，或输入 all"

        subscribeoper = SubscribeOper()
        missing = []
        searched = []
        for subscribe_id in subscribe_ids:
            subscribe = subscribeoper.get(subscribe_id)
            if not subscribe:
                missing.append(str(subscribe_id))
                continue
            self.post_message(
                schemas.Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=f"开始搜索订阅【{subscribe.name}】...",
                )
            )
            self.search(sid=subscribe_id, manual=True)
            searched.append(subscribe.name)

        if not searched and missing:
            return False, f"未找到订阅：{', '.join(missing)}"

        message = f"已完成 {len(searched)} 个订阅搜索"
        if searched:
            message += f"：{', '.join(searched)}"
        if missing:
            message += f"；未找到：{', '.join(missing)}"
        return True, message

    def _delete_subscribes(self, arg_str: str) -> Tuple[bool, str]:
        """
        批量删除订阅。
        """
        subscribe_ids = self._parse_subscribe_ids(arg_str)
        if not subscribe_ids:
            return False, "请输入至少一个有效的订阅 ID"

        subscribeoper = SubscribeOper()
        deleted = []
        missing = []
        for subscribe_id in subscribe_ids:
            subscribe = subscribeoper.get(subscribe_id)
            if not subscribe:
                missing.append(str(subscribe_id))
                continue
            deleted.append(subscribe.name)
            subscribeoper.delete(subscribe_id)
            MoviePilotServerHelper.sub_done_async(
                {
                    "tmdbid": subscribe.tmdbid,
                    "doubanid": subscribe.doubanid,
                    "bangumiid": subscribe.bangumiid,
                    "anilistid": subscribe.anilistid,
                    "media_source": subscribe.media_source,
                    "media_id": subscribe.media_id,
                    "season": subscribe.season,
                }
            )

        if not deleted and missing:
            return False, f"未找到订阅：{', '.join(missing)}"

        message = f"已删除 {len(deleted)} 个订阅"
        if deleted:
            message += f"：{', '.join(deleted)}"
        if missing:
            message += f"；未找到：{', '.join(missing)}"
        return True, message

    def remote_delete(self, arg_str: str, channel: MessageChannel,
                      userid: Union[str, int] = None, source: Optional[str] = None):
        """
        删除订阅
        """
        if not arg_str:
            self.post_message(schemas.Notification(
                channel=channel,
                source=source,
                title="请输入正确的命令格式：/subscribe_delete [id]，"
                      "[id]为订阅编号",
                userid=userid,
                save_history=False))
            return
        arg_strs = str(arg_str).split()
        subscribeoper = SubscribeOper()
        for arg_str in arg_strs:
            arg_str = arg_str.strip()
            if not arg_str.isdigit():
                continue
            subscribe_id = int(arg_str)
            subscribe = subscribeoper.get(subscribe_id)
            if not subscribe:
                self.post_message(schemas.Notification(
                    channel=channel, source=source,
                    title=f"订阅编号 {subscribe_id} 不存在！",
                    userid=userid,
                    save_history=False))
                return
            # 删除订阅
            subscribeoper.delete(subscribe_id)
            # 统计订阅
            MoviePilotServerHelper.sub_done_async({
                "tmdbid": subscribe.tmdbid,
                "doubanid": subscribe.doubanid,
                "bangumiid": subscribe.bangumiid,
                "anilistid": subscribe.anilistid,
                "media_source": subscribe.media_source,
                "media_id": subscribe.media_id,
                "season": subscribe.season,
            })
        # 重新发送消息
        self.remote_list(channel=channel, userid=userid, source=source)

    @staticmethod
    def __get_subscribe_no_exits(subscribe_name: str,
                                 no_exists: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
                                 mediakey: Union[str, int],
                                 begin_season: int,
                                 total_episode: Optional[int],
                                 start_episode: Optional[int],
                                 downloaded_episodes: List[int] = None
                                 ) -> Tuple[bool, Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """
        根据订阅开始集数和总集数，结合TMDB信息计算当前订阅的缺失集数
        :param subscribe_name: 订阅名称
        :param no_exists: 缺失季集列表
        :param mediakey: TMDB ID或豆瓣ID
        :param begin_season: 开始季
        :param total_episode: 订阅设定总集数
        :param start_episode: 订阅设定开始集数
        :param downloaded_episodes: 已下载集数
        """
        # 使用订阅的总集数和开始集数替换no_exists
        if not no_exists or not no_exists.get(mediakey):
            return False, no_exists
        no_exists_item = no_exists.get(mediakey)
        if total_episode or start_episode:
            logger.info(f'订阅 {subscribe_name} 设定的开始集数：{start_episode}、总集数：{total_episode}')
            # 该季原缺失信息
            no_exist_season = no_exists_item.get(begin_season)
            if no_exist_season:
                # 原集列表
                episode_list = no_exist_season.episodes
                # 原总集数
                total = no_exist_season.total_episode
                # 原开始集数
                start = no_exist_season.start_episode

                # 更新剧集列表、开始集数、总集数
                if not episode_list:
                    # 整季缺失
                    start_episode = start_episode or start
                    total_episode = total_episode or total
                    original_start = start if start is not None else 1
                    # 空集列表会被下载链解释为整季下载；当订阅开始集裁掉季初范围时，需要转成显式集数。
                    if start_episode and total_episode and start_episode > original_start:
                        episodes = list(range(start_episode, total_episode + 1))
                        if not episodes:
                            return True, {}
                    else:
                        episodes = []
                else:
                    # 部分缺失
                    if not start_episode \
                            and not total_episode:
                        # 无需调整
                        return False, no_exists
                    if not start_episode:
                        # 没有自定义开始集
                        start_episode = start
                    if not total_episode:
                        # 没有自定义总集数
                        total_episode = total
                    # 新的集列表
                    new_episodes = list(range(max(start_episode, start), total_episode + 1))
                    # 与原集列表取交集
                    episodes = list(set(episode_list).intersection(set(new_episodes)))
                    # 交集为空时，说明订阅的剧集均已入库
                    if not episodes:
                        return True, {}
                # 更新集合
                no_exists[mediakey][begin_season] = schemas.NotExistMediaInfo(
                    season=begin_season,
                    episodes=episodes,
                    total_episode=total_episode,
                    start_episode=start_episode,
                    require_complete_coverage=no_exist_season.require_complete_coverage
                )
        # 根据订阅已下载集数更新缺失集数
        if downloaded_episodes:
            logger.info(f'订阅 {subscribe_name} 已下载集数：{downloaded_episodes}')
            # 该季原缺失信息
            no_exist_season = no_exists_item.get(begin_season)
            if no_exist_season:
                # 原集列表
                episode_list = no_exist_season.episodes
                # 原总集数
                total = no_exist_season.total_episode
                # 原开始集数
                start = no_exist_season.start_episode
                # 整季缺失
                if not episode_list:
                    episode_list = list(range(start, total + 1))
                # 更新剧集列表
                episodes = list(set(episode_list).difference(set(downloaded_episodes)))
                # 如果存在已下载剧集，则差集为空时，说明所有均已存在
                if not episodes:
                    return True, {}
                # 更新集合
                no_exists[mediakey][begin_season] = schemas.NotExistMediaInfo(
                    season=begin_season,
                    episodes=episodes,
                    total_episode=total,
                    start_episode=start,
                    require_complete_coverage=no_exist_season.require_complete_coverage
                )
            else:
                # 开始集数
                start = start_episode or 1
                # 更新剧集列表
                episodes = list(set(range(start, total_episode + 1)).difference(set(downloaded_episodes)))
                # 如果存在已下载剧集，则差集为空时，说明所有均已存在
                if not episodes:
                    return True, {}
                no_exists[mediakey][begin_season] = schemas.NotExistMediaInfo(
                    season=begin_season,
                    episodes=episodes,
                    total_episode=total_episode,
                    start_episode=start,
                    require_complete_coverage=False,
                )
        logger.info(f'订阅 {subscribe_name} 缺失剧集数更新为：{no_exists}')
        return False, no_exists

    @eventmanager.register(EventType.TransferComplete)
    def check_transfer_complete(self, event: Event) -> None:
        """
        整理入库成功后同步电视剧订阅的已入库集数与缺失进度

        :param event: 整理完成事件，包含媒体信息、识别元数据和整理结果
        """
        if not event or not isinstance(event.event_data, dict):
            return
        event_data = event.event_data
        mediainfo = event_data.get("mediainfo")
        meta = event_data.get("meta")
        transferinfo = event_data.get("transferinfo")
        if not transferinfo or not transferinfo.success:
            return
        if not isinstance(mediainfo, MediaInfo) or not isinstance(meta, MetaBase):
            return
        if mediainfo.type != MediaType.TV or not meta.episode_list:
            return

        season = meta.begin_season if meta.begin_season is not None else 1
        transferred_episodes = {int(episode) for episode in meta.episode_list if int(episode) > 0}
        if not transferred_episodes:
            return
        subscribeoper = SubscribeOper()
        try:
            subscribes = subscribeoper.list("R,N")
            for subscribe in subscribes:
                if subscribe.type != MediaType.TV.value or subscribe.season != season:
                    continue
                identity_matched = any((
                    mediainfo.tmdb_id is not None and subscribe.tmdbid == mediainfo.tmdb_id,
                    bool(mediainfo.douban_id) and subscribe.doubanid == mediainfo.douban_id,
                    mediainfo.bangumi_id is not None and subscribe.bangumiid == mediainfo.bangumi_id,
                ))
                if not identity_matched:
                    continue
                recorded_episodes = {
                    int(episode) for episode in subscribe.note or [] if str(episode).isdigit()
                }
                updated_note = sorted(recorded_episodes | transferred_episodes)
                if updated_note == sorted(recorded_episodes):
                    continue
                update_data = {"note": updated_note}
                if subscribe.total_episode and subscribe.total_episode > 0:
                    update_data["lack_episode"] = max(
                        0, subscribe.total_episode - len(updated_note)
                    )
                old_subscribe_info = subscribe.to_dict()
                subscribeoper.update(subscribe.id, update_data)
                for key, value in update_data.items():
                    setattr(subscribe, key, value)
                logger.info(
                    f"订阅 {subscribe.name} 第{subscribe.season}季入库进度已更新："
                    f"已入库 {len(updated_note)} 集，缺失 {subscribe.lack_episode or 0} 集"
                )
                if update_data.get("lack_episode") == 0 and subscribe.total_episode > 0:
                    eventmanager.send_event(
                        EventType.SubscribeModified,
                        SubscribeModifiedEventData(
                            subscribe_id=subscribe.id,
                            old_subscribe_info=old_subscribe_info,
                            subscribe_info=subscribe.to_dict(),
                            scene="transfer",
                        ),
                    )
        except Exception as err:
            logger.warning(f"整理入库后同步订阅进度失败：{mediainfo.title_year}，{err}")

    @eventmanager.register(EventType.SiteDeleted)
    def remove_site(self, event: Event):
        """
        从订阅中移除与站点相关的设置
        """
        if not event:
            return
        event_data = event.event_data or {}
        site_id = event_data.get("site_id")
        if not site_id:
            return
        subscribeoper = SubscribeOper()
        if site_id == "*":
            # 站点被重置
            SystemConfigOper().set(SystemConfigKey.RssSites, [])
            for subscribe in subscribeoper.list():
                if not subscribe.sites:
                    continue
                subscribeoper.update(subscribe.id, {
                    "sites": []
                })
            return
        # 从选中的rss站点中移除
        selected_sites = SystemConfigOper().get(SystemConfigKey.RssSites) or []
        if site_id in selected_sites:
            selected_sites.remove(site_id)
            SystemConfigOper().set(SystemConfigKey.RssSites, selected_sites)
        # 查询所有订阅
        for subscribe in subscribeoper.list():
            if not subscribe.sites:
                continue
            sites = subscribe.sites or []
            if site_id not in sites:
                continue
            sites.remove(site_id)
            subscribeoper.update(subscribe.id, {
                "sites": sites
            })

    @staticmethod
    def __get_default_subscribe_config(mtype: MediaType, default_config_key: str) -> Optional[str]:
        """
        获取默认订阅配置
        """
        default_subscribe_key = None
        if mtype == MediaType.TV:
            default_subscribe_key = SystemConfigKey.DefaultTvSubscribeConfig.value
        if mtype == MediaType.MOVIE:
            default_subscribe_key = SystemConfigKey.DefaultMovieSubscribeConfig.value

        # 默认订阅规则
        if hasattr(settings, default_subscribe_key):
            value = getattr(settings, default_subscribe_key)
        else:
            value = SystemConfigOper().get(default_subscribe_key)

        if not value:
            return None
        return value.get(default_config_key) or None

    @staticmethod
    def get_params(subscribe: Subscribe):
        """
        获取订阅默认参数，并将存量或默认配置中的枚举短标签规范化为等价正则。
        """
        # 默认过滤规则
        default_rule = SystemConfigOper().get(SystemConfigKey.SubscribeDefaultParams) or {}
        return {
            key: value for key, value in {
                "include": subscribe.include or default_rule.get("include"),
                "exclude": subscribe.exclude or default_rule.get("exclude"),
                "quality": normalize_filter_pattern("quality", subscribe.quality or default_rule.get("quality")),
                "resolution": normalize_filter_pattern("resolution", subscribe.resolution or default_rule.get("resolution")),
                "effect": normalize_filter_pattern("effect", subscribe.effect or default_rule.get("effect")),
                "tv_size": default_rule.get("tv_size"),
                "movie_size": default_rule.get("movie_size"),
                "min_seeders": default_rule.get("min_seeders"),
                "min_seeders_time": default_rule.get("min_seeders_time"),
            }.items() if value is not None}

    def subscribe_files_info(self, subscribe: Subscribe) -> Optional[schemas.SubscrbieInfo]:
        """
        查询订阅相关的下载与媒体库文件统计详情。

        详情页属于只读展示入口，优先复用媒体识别缓存；当远端元数据源暂时不可用导致
        分集查询或媒体识别失败时，退化为订阅记录自身的集数与身份信息，继续展示订阅概览、
        下载记录及可匹配的媒体库条目，避免整页误显示为空数据。
        """
        if not subscribe:
            return None

        subscribe_info = schemas.SubscrbieInfo()
        meta = _build_valid_subscribe_meta(subscribe)
        if meta is None:
            return subscribe_info

        is_tv = meta.type == MediaType.TV
        episodes = self._build_subscribe_episodes(subscribe, is_tv=is_tv)
        self._append_subscribe_download_files(subscribe, episodes, is_tv=is_tv)

        mediainfo = self._resolve_subscribe_files_mediainfo(subscribe, meta)
        self._append_subscribe_library_files(subscribe, mediainfo, episodes, is_tv=is_tv)
        self._append_subscribe_media_servers(subscribe, mediainfo, episodes, is_tv=is_tv)

        subscribe_info.subscribe = Subscribe(**subscribe.to_dict())
        subscribe_info.episodes = episodes
        return subscribe_info

    @staticmethod
    def _build_subscribe_episodes(
        subscribe: Subscribe,
        *,
        is_tv: bool,
    ) -> Dict[int, schemas.SubscribeEpisodeInfo]:
        """
        构造订阅文件统计的分集骨架；TMDB 分集拉取失败或为空时回退到订阅集数范围。
        """
        episodes: Dict[int, schemas.SubscribeEpisodeInfo] = {}
        if not is_tv:
            info = schemas.SubscribeEpisodeInfo()
            info.title = subscribe.name
            episodes[0] = info
            return episodes

        tmdb_id = subscribe.tmdbid
        if (
            not tmdb_id
            and normalize_media_source(subscribe.media_source) == "themoviedb"
            and subscribe.media_id
            and str(subscribe.media_id).isdigit()
        ):
            tmdb_id = int(subscribe.media_id)

        if tmdb_id:
            season = subscribe.season if subscribe.season is not None else 1
            tmdb_episodes = TmdbChain().tmdb_episodes(
                tmdbid=tmdb_id,
                season=season,
                episode_group=subscribe.episode_group,
            )
            for episode in tmdb_episodes or []:
                if episode.episode_number is None:
                    continue
                info = schemas.SubscribeEpisodeInfo()
                info.title = episode.name
                info.description = episode.overview
                info.backdrop = settings.TMDB_IMAGE_URL(episode.still_path, "w500")
                episodes[int(episode.episode_number)] = info

        if not episodes:
            # 非 TMDB 来源或 TMDB 分集接口暂时不可用时，按订阅起止集补齐分集槽位。
            total_episode = subscribe.total_episode or 0
            for i in range(subscribe.start_episode or 1, total_episode + 1):
                info = schemas.SubscribeEpisodeInfo()
                info.title = f"第 {i} 集"
                episodes[i] = info

        return episodes

    def _append_subscribe_download_files(
        self,
        subscribe: Subscribe,
        episodes: Dict[int, schemas.SubscribeEpisodeInfo],
        *,
        is_tv: bool,
    ) -> None:
        """
        将下载历史中尚未删除的文件记录归并到对应集号。
        """
        downloadhis = DownloadHistoryOper()
        download_his = downloadhis.get_by_mediaid(
            tmdbid=subscribe.tmdbid,
            doubanid=subscribe.doubanid,
            bangumiid=subscribe.bangumiid,
            anilistid=subscribe.anilistid,
            media_source=subscribe.media_source,
            media_id=subscribe.media_id,
        )
        for his in download_his or []:
            if not his.download_hash:
                continue
            files = downloadhis.get_files_by_hash(his.download_hash, state=1)
            for file in files or []:
                if not file.filepath:
                    continue
                file_info = schemas.SubscribeDownloadFileInfo(
                    torrent_title=his.torrent_name,
                    site_name=his.torrent_site,
                    downloader=file.downloader,
                    hash=his.download_hash,
                    file_path=file.fullpath,
                )
                target_episode = self._match_episode_bucket(
                    subscribe, episodes, file.filepath, is_tv=is_tv
                )
                if target_episode is not None:
                    downloads = target_episode.download or []
                    target_episode.download = downloads
                    downloads.append(file_info)

    def _resolve_subscribe_files_mediainfo(
        self,
        subscribe: Subscribe,
        meta: MetaBase,
    ) -> MediaInfo:
        """
        查询用于本地库与媒体服务器匹配的媒体信息；远端识别失败时返回订阅降级媒体对象。
        """
        mediainfo: MediaInfo = self.recognize_media(
            meta=meta,
            mtype=meta.type,
            **_subscribe_recognize_kwargs(subscribe),
            episode_group=subscribe.episode_group,
            cache=True,
        )
        if mediainfo:
            return mediainfo
        logger.warn(
            f"未识别到媒体信息，将使用订阅基础信息降级展示文件统计，标题：{subscribe.name}，"
            f"tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}"
        )
        return _build_fallback_subscribe_mediainfo(subscribe, meta)

    def _append_subscribe_library_files(
        self,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        episodes: Dict[int, schemas.SubscribeEpisodeInfo],
        *,
        is_tv: bool,
    ) -> None:
        """
        将本地或网盘媒体库扫描到的文件归并到对应集号。
        """
        library_fileitems = self.media_files(mediainfo)
        for fileitem in library_fileitems or []:
            if not fileitem.path:
                continue
            file_info = schemas.SubscribeLibraryFileInfo(
                storage=fileitem.storage,
                file_path=fileitem.path,
            )
            target_episode = self._match_episode_bucket(
                subscribe, episodes, fileitem.path, is_tv=is_tv
            )
            if target_episode is not None:
                library = target_episode.library or []
                target_episode.library = library
                library.append(file_info)

    @staticmethod
    def _match_episode_bucket(
        subscribe: Subscribe,
        episodes: Dict[int, schemas.SubscribeEpisodeInfo],
        filepath: str,
        *,
        is_tv: bool,
    ) -> Optional[schemas.SubscribeEpisodeInfo]:
        """
        根据文件路径解析季集并返回匹配的分集条目；不匹配当前季或不存在槽位时返回 None。
        """
        if not is_tv:
            return episodes.get(0)
        file_meta = MetaInfo(filepath)
        season_number = file_meta.begin_season
        if season_number is not None and season_number != subscribe.season:
            return None
        episode_number = file_meta.begin_episode
        if not episode_number:
            return None
        return episodes.get(episode_number)

    def _append_subscribe_media_servers(
        self,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        episodes: Dict[int, schemas.SubscribeEpisodeInfo],
        *,
        is_tv: bool,
    ) -> None:
        """
        合并所有媒体服务器已存在条目（逐台查询，不只取第一个命中）。
        """
        mediaserver_chain = MediaServerChain()
        server_names = list(MediaServerHelper().get_services().keys())

        def _has_server_entry(
            library_list: List[schemas.SubscribeLibraryFileInfo],
            server_name: Optional[str],
            server_type: Optional[str],
        ) -> bool:
            for info in library_list or []:
                if info.server and server_name and info.server == server_name:
                    return True
                if (
                    info.server_type
                    and server_type
                    and info.server_type == server_type
                    and info.server == server_name
                    and (not info.file_path or str(info.file_path).startswith(("http://", "https://")))
                ):
                    return True
            return False

        for server_name in server_names:
            exists_media = self.media_exists(mediainfo=mediainfo, server=server_name)
            # 仅合并真实媒体服务器结果，跳过本地 FileManager 兜底（已由 media_files 覆盖）
            if not exists_media or not (exists_media.server or exists_media.server_type):
                continue

            resolved_server = exists_media.server or server_name
            server_storage = exists_media.server_type or resolved_server
            server_itemid = str(exists_media.itemid) if exists_media.itemid is not None else None
            series_detail_url = None
            if resolved_server and exists_media.itemid is not None:
                series_detail_url = mediaserver_chain.get_play_url(
                    server=resolved_server,
                    item_id=exists_media.itemid,
                )

            if is_tv:
                season_number = subscribe.season if subscribe.season is not None else 1
                exist_episodes = (exists_media.seasons or {}).get(season_number) or []
                episode_item_ids: Dict[int, str] = {}
                if resolved_server and exists_media.itemid is not None:
                    episode_item_ids = mediaserver_chain.get_season_episode_ids(
                        server=resolved_server,
                        item_id=exists_media.itemid,
                        season=season_number,
                    )
                for episode_number in exist_episodes:
                    episode_info = episodes.get(episode_number)
                    if not episode_info:
                        continue
                    if _has_server_entry(episode_info.library, resolved_server, exists_media.server_type):
                        continue
                    episode_itemid = episode_item_ids.get(episode_number) or server_itemid
                    detail_url = series_detail_url
                    if resolved_server and episode_item_ids.get(episode_number):
                        detail_url = (
                            mediaserver_chain.get_play_url(
                                server=resolved_server,
                                item_id=episode_itemid,
                            )
                            or series_detail_url
                        )
                    library = episode_info.library or []
                    episode_info.library = library
                    library.append(
                        schemas.SubscribeLibraryFileInfo(
                            storage=server_storage,
                            file_path=detail_url,
                            server=resolved_server,
                            server_type=exists_media.server_type,
                            itemid=str(episode_itemid) if episode_itemid is not None else None,
                        )
                    )
            else:
                episode_info = episodes.get(0)
                if episode_info and not _has_server_entry(
                    episode_info.library, resolved_server, exists_media.server_type
                ):
                    library = episode_info.library or []
                    episode_info.library = library
                    library.append(
                        schemas.SubscribeLibraryFileInfo(
                            storage=server_storage,
                            file_path=series_detail_url,
                            server=resolved_server,
                            server_type=exists_media.server_type,
                            itemid=server_itemid,
                        )
                    )

    def check_and_handle_existing_media(self, subscribe: Subscribe, meta: MetaBase,
                                        mediainfo: MediaInfo, mediakey: Union[str, int]):
        """
        检查媒体是否已经存在，并根据情况执行相应的操作
        1. 查询缺失的媒体信息
        2. 判断是否已经下载完毕
        3. 根据媒体类型（电视剧或电影）执行不同的处理

        :param subscribe: 订阅信息对象
        :param meta: 媒体元数据
        :param mediainfo: 媒体信息
        :param mediakey: 媒体标识符
        :return:
            - exist_flag (bool): 布尔值，表示媒体是否已经完全下载或已存在
            - no_exists (dict): 缺失的媒体信息，包含缺失的集数或其他相关信息
        """
        self.__refresh_total_episode_before_completion(
            subscribe=subscribe,
            mediainfo=mediainfo,
            meta=meta,
            mediakey=mediakey,
        )

        exist_flag, no_exists = self.resolve_subscribe_missing(
            subscribe=subscribe,
            meta=meta,
            mediainfo=mediainfo,
            mediakey=mediakey,
        )

        # 版本视图只返回完成事实，由父订阅汇总所有启用版本后统一归档。
        if exist_flag:
            logger.info(f'{mediainfo.title_year} 已全部下载')
            if not getattr(subscribe, "_version_rule_id", None):
                self.finish_subscribe_or_not(subscribe=subscribe, meta=meta, mediainfo=mediainfo, force=True)
            return True, no_exists

        # 返回结果，表示媒体未完全下载或存在
        return False, no_exists

    def resolve_subscribe_missing(self, subscribe: Subscribe, meta: MetaBase,
                                  mediainfo: MediaInfo,
                                  mediakey: Optional[Union[str, int]] = None,
                                  best_version_accept_downloaded: bool = False):
        """
        按主程序订阅口径查询当前目标是否仍有缺失，不推进订阅状态。

        该方法只组合媒体库缺集、订阅范围、下载历史和洗版优先级，用于外部策略在
        完成前复用主程序"还要不要搜索/下载"的判断口径。它不得完成订阅、写入
        lack_episode、发送事件或修改数据库。

        best_version_accept_downloaded 仅用于分集洗版的外部完成守卫：为 True 时，
        priority>0 的目标集视为已满足；默认 False 保持主程序洗版完成需 priority==100
        的搜索/完成口径。
        """
        mediakey = mediakey or _subscribe_media_key(subscribe)
        effective_total_episode = self.__resolve_effective_total_episode(subscribe, mediainfo)

        # 单规则订阅等价于普通订阅:未开"不检测媒体库存在集"时回退到媒体库缺失检测;
        # 多版本视图、或单规则且已开开关时保持版本视图(只认自身下载事实,不查媒体库)
        _version_rules = subscribe.version_rules or []
        _keep_version_view = len(_version_rules) > 1 or getattr(subscribe, "skip_library_check", 0)
        if getattr(subscribe, "_version_rule_id", None) and not subscribe.best_version and _keep_version_view:
            # 版本视图的"已存在"只认该版本自己的下载事实(note),不看媒体库中其它组的
            # 同名文件;否则补全特定制作组的版本永远搜不到库里已有集数对应的资源。
            if meta.type == MediaType.TV:
                start_episode = subscribe.start_episode or 1
                downloaded_episodes = set(self.__get_downloaded(subscribe) or [])
                pending_episodes = [
                    episode for episode in range(start_episode, effective_total_episode + 1)
                    if episode not in downloaded_episodes
                ]
                if not pending_episodes:
                    return True, {}
                return False, {
                    mediakey: {
                        subscribe.season: schemas.NotExistMediaInfo(
                            season=subscribe.season,
                            episodes=pending_episodes,
                            total_episode=effective_total_episode,
                            start_episode=start_episode,
                        )
                    }
                }
            return bool(self.__get_downloaded(subscribe)), {}

        if not subscribe.best_version:
            if getattr(subscribe, "skip_library_check", 0):
                # 开启"不检测媒体库已存在集":不查询媒体库,按订阅范围与自身下载事实(note)计算缺失;
                # 与版本视图分支同构,自包含返回——下游单季 helper 无法处理整剧多季映射,
                # 且其空 range 路径会把 total_episode=0 的整剧订阅误判完成
                downloaded_episodes = set(self.__get_downloaded(subscribe) or [])
                # 整剧(多季)订阅:平铺 note 无季维度无法区分跨季同集号,
                # 改按下载历史逐季精确剔除;单季订阅仍用平铺 note(季内集号无歧义)
                downloaded_by_season: Dict[int, set] = {}
                if subscribe.season is None:
                    downloaded_by_season = self.__get_downloaded_by_season(subscribe)
                if meta.type != MediaType.TV:
                    return bool(downloaded_episodes), {}
                start_episode = subscribe.start_episode or 1
                seasons = getattr(mediainfo, "seasons", None) or {}
                if subscribe.season is not None:
                    target_seasons = [subscribe.season]
                else:
                    # 整剧订阅:按识别到的真实季展开,避免以 None 为季键导致下游搜索全部过滤
                    target_seasons = sorted(s for s in seasons if isinstance(s, int)) or [None]
                season_map = {}
                for _season in target_seasons:
                    _episodes = seasons.get(_season) if _season is not None else None
                    if _episodes:
                        total = len(_episodes)
                        candidates = sorted(e for e in _episodes if e >= start_episode)
                    else:
                        total = effective_total_episode
                        candidates = list(range(start_episode, effective_total_episode + 1)) if effective_total_episode else []
                    # 多季用下载历史的季级集号;单季用平铺 note
                    _downloaded = downloaded_by_season.get(_season, set()) if subscribe.season is None else downloaded_episodes
                    pending = [e for e in candidates if e not in _downloaded]
                    if pending:
                        season_map[_season] = schemas.NotExistMediaInfo(
                            season=_season,
                            episodes=pending,
                            total_episode=total,
                            start_episode=start_episode,
                        )
                if season_map:
                    return False, {mediakey: season_map}
                # 有实际候选目标(真实季集列表或有效总集数)且全部下载完 -> 完成;
                # 指定季无季信息且未设总集数 -> 无目标,不得判完成
                had_targets = any(seasons.get(s) for s in target_seasons if s is not None) or bool(effective_total_episode)
                return (True, {}) if had_targets else (False, {})
            else:
                totals = {}
                if subscribe.season is not None and effective_total_episode:
                    totals = {
                        subscribe.season: effective_total_episode
                    }
                exist_flag, no_exists = DownloadChain().get_no_exists_info(
                    meta=meta,
                    mediainfo=mediainfo,
                    totals=totals,
                    totals_are_episode_numbers=bool(subscribe.manual_total_episode),
                    # 仅电视剧服务能区分查询失败与未找到；电影查询失败仍按未找到处理。
                    raise_on_query_failure=mediainfo.type == MediaType.TV,
                )
        elif meta.type != MediaType.TV and self.__is_best_version_complete(subscribe):
            return True, {}
        else:
            exist_flag = False
            if meta.type == MediaType.TV:
                if self.__is_full_best_version_enabled(subscribe):
                    pending_episodes = []
                elif best_version_accept_downloaded:
                    downloaded = set(self.__get_downloaded_best_version_episodes(
                        subscribe, total_episode=effective_total_episode
                    ))
                    start_episode = subscribe.start_episode or 1
                    pending_episodes = [
                        episode for episode in range(start_episode, effective_total_episode + 1)
                        if episode not in downloaded
                    ]
                    if not pending_episodes:
                        return True, {}
                else:
                    pending_episodes = self._get_pending_best_version_episodes(
                        subscribe, total_episode=effective_total_episode
                    )
                    if not pending_episodes:
                        return True, {}
                no_exists = {
                    mediakey: {
                        subscribe.season: schemas.NotExistMediaInfo(
                            season=subscribe.season,
                            episodes=pending_episodes,
                            total_episode=effective_total_episode,
                            start_episode=subscribe.start_episode or 1,
                            require_complete_coverage=self.__is_full_best_version_enabled(subscribe))
                    }
                }
            else:
                no_exists = {}

        if exist_flag:
            return True, no_exists

        downloaded = self.__get_downloaded(subscribe)
        if self.__is_full_best_version_enabled(subscribe):
            downloaded = []
        if meta.type == MediaType.TV:
            return self.__get_subscribe_no_exits(
                subscribe_name=f'{subscribe.name} {meta.season}',
                no_exists=no_exists,
                mediakey=mediakey,
                begin_season=meta.begin_season,
                total_episode=effective_total_episode,
                start_episode=subscribe.start_episode,
                downloaded_episodes=downloaded
            )
        if meta.type == MediaType.MOVIE:
            return bool(downloaded), no_exists
        return False, no_exists

    def __resolve_total_episode_decrease(
            self,
            subscribe: Subscribe,
            candidate_total: int,
            meta: MetaBase,
            mediainfo: MediaInfo,
            mediakey: Optional[Union[str, int]] = None,
    ) -> int:
        """以旧目标范围内已确认存在的最高集号限制总集数回落。"""
        old_total = subscribe.total_episode or 0
        if candidate_total >= old_total or not old_total:
            return candidate_total
        if subscribe.type != MediaType.TV.value or self.__is_full_best_version_enabled(subscribe):
            return candidate_total

        target_key = mediakey or _subscribe_media_key(subscribe)
        target_season = subscribe.season
        target_start = subscribe.start_episode or 1
        snapshot = copy.copy(subscribe)
        snapshot.total_episode = old_total
        try:
            satisfied, no_exists = self.resolve_subscribe_missing(
                subscribe=snapshot,
                meta=meta,
                mediainfo=mediainfo,
                mediakey=target_key,
                best_version_accept_downloaded=bool(subscribe.best_version),
            )
        except Exception as err:
            logger.warning(f"订阅 {subscribe.name} 已存在分集事实查询失败，按元数据总集数继续：{err}")
            return candidate_total

        if satisfied:
            return old_total
        if not isinstance(no_exists, dict):
            return candidate_total
        seasons = next(
            (
                no_exists.get(media_key)
                for media_key in [target_key, *_subscribe_media_keys(subscribe)]
                if no_exists.get(media_key) is not None
            ),
            None,
        )
        if not isinstance(seasons, dict):
            return candidate_total
        missing_info = seasons.get(target_season)
        if not missing_info:
            return candidate_total
        try:
            scope_matches = missing_info.season == target_season \
                and missing_info.start_episode == target_start \
                and missing_info.total_episode == old_total
            episodes = missing_info.episodes
        except AttributeError:
            return candidate_total
        if not scope_matches:
            return candidate_total
        if not isinstance(episodes, list) or not episodes:
            return candidate_total
        if any(isinstance(episode, bool) or not isinstance(episode, int)
               or episode < target_start or episode > old_total for episode in episodes):
            return candidate_total

        confirmed = set(range(target_start, old_total + 1)).difference(episodes)
        return max(candidate_total, max(confirmed) if confirmed else 0)

    @staticmethod
    def __resolve_effective_total_episode(subscribe: Subscribe, mediainfo: MediaInfo) -> int:
        """
        只读计算完成前有效总集数，不触发事件、不写回订阅。

        主流程会通过 ``__refresh_total_episode_before_completion`` 持久化增长后的总集数；
        该查询接口只需要同样避免旧 total 造成误判，因此仅使用当前 mediainfo 中更大的
        季集数作为临时目标范围。
        """
        current_total = max(subscribe.total_episode or 0, 0)
        if subscribe.type != MediaType.TV.value:
            return current_total
        if subscribe.manual_total_episode:
            return current_total
        if subscribe.season is None:
            return current_total
        media_total = len((mediainfo.seasons or {}).get(subscribe.season) or [])
        if media_total > current_total:
            return media_total
        return current_total

    @staticmethod
    def __apply_episodes_refresh(current_total: int, season: Optional[int], *,
                                 mediainfo: Optional[MediaInfo] = None,
                                 tmdbid: Optional[int] = None,
                                 doubanid: Optional[str] = None,
                                 bangumiid: Optional[int] = None,
                                 anilistid: Optional[int] = None,
                                 media_source: Optional[str] = None,
                                 media_id: Optional[str] = None,
                                 subscribe_id: Optional[int] = None,
                                 scene: Optional[str] = None) -> int:
        """
        发送订阅总集数推算事件，允许外部把当前数据源识别到的季总集数向上覆盖。

        用途：插件在"待定集数"等场景经事件注入 total_episode
        无监听者或外部未覆盖时返回入参原值，保证零行为变更。
        :param current_total: 主程序本次识别到的当前季总集数
        :param season: 季号
        :return: 最终采用的总集数
        """
        event_data = SubscribeEpisodesRefreshEventData(
            tmdbid=tmdbid, doubanid=doubanid, bangumiid=bangumiid,
            anilistid=anilistid, media_source=media_source, media_id=media_id,
            season=season, mediainfo=mediainfo,
            current_total_episode=current_total, subscribe_id=subscribe_id, scene=scene)
        event = eventmanager.send_event(ChainEventType.SubscribeEpisodesRefresh, event_data)
        if event and event.event_data:
            result: SubscribeEpisodesRefreshEventData = event.event_data
            if result.updated and result.total_episode:
                result.total_episode = max(current_total or 0, result.total_episode)
                return result.total_episode
        return current_total

    @staticmethod
    async def __async_apply_episodes_refresh(current_total: int, season: Optional[int], *,
                                             mediainfo: Optional[MediaInfo] = None,
                                             tmdbid: Optional[int] = None,
                                             doubanid: Optional[str] = None,
                                             bangumiid: Optional[int] = None,
                                             anilistid: Optional[int] = None,
                                             media_source: Optional[str] = None,
                                             media_id: Optional[str] = None,
                                             subscribe_id: Optional[int] = None,
                                             scene: Optional[str] = None) -> int:
        """
        __apply_episodes_refresh 的异步版本
        """
        event_data = SubscribeEpisodesRefreshEventData(
            tmdbid=tmdbid, doubanid=doubanid, bangumiid=bangumiid,
            anilistid=anilistid, media_source=media_source, media_id=media_id,
            season=season, mediainfo=mediainfo,
            current_total_episode=current_total, subscribe_id=subscribe_id, scene=scene)
        event = await eventmanager.async_send_event(ChainEventType.SubscribeEpisodesRefresh, event_data)
        if event and event.event_data:
            result: SubscribeEpisodesRefreshEventData = event.event_data
            if result.updated and result.total_episode:
                result.total_episode = max(current_total or 0, result.total_episode)
                return result.total_episode
        return current_total

    def __refresh_total_episode_before_completion(
            self,
            subscribe: Subscribe,
            mediainfo: MediaInfo,
            meta: Optional[MetaBase] = None,
            mediakey: Optional[Union[str, int]] = None,
    ) -> None:
        """
        在完成判断前，按最新识别结果兜底修正订阅总集数，防止旧总集数导致误完成。
        """
        if subscribe.type != MediaType.TV.value:
            return
        if subscribe.manual_total_episode:
            return
        if subscribe.season is None:
            return

        current_total_episode = len((mediainfo.seasons or {}).get(subscribe.season) or [])
        # 外部事件只能向上覆盖主程序本次识别到的 TMDB 当前季总集数，已有订阅回落由主程序跟随本次识别结果持久化。
        new_total_episode = self.__apply_episodes_refresh(
            current_total_episode, season=subscribe.season, mediainfo=mediainfo,
            tmdbid=subscribe.tmdbid, doubanid=subscribe.doubanid,
            bangumiid=subscribe.bangumiid,
            anilistid=subscribe.anilistid,
            media_source=subscribe.media_source,
            media_id=subscribe.media_id,
            subscribe_id=subscribe.id, scene="precheck")
        old_total_episode = subscribe.total_episode or 0
        if meta is not None and new_total_episode and new_total_episode < old_total_episode:
            new_total_episode = self.__resolve_total_episode_decrease(
                subscribe=subscribe,
                candidate_total=new_total_episode,
                meta=meta,
                mediainfo=mediainfo,
                mediakey=mediakey,
            )
        if not new_total_episode or new_total_episode == old_total_episode:
            return

        now = datetime.now().strftime("%Y-%m-%d %H:%M:%S")
        update_data = self.__prepare_total_episode_change_fields(
            subscribe=subscribe,
            total_episode=new_total_episode,
            old_total_episode=old_total_episode,
        )
        update_data["last_update"] = now
        SubscribeOper().update(subscribe.id, update_data)
        for key, value in update_data.items():
            setattr(subscribe, key, value)
        subscribe.last_update = now
        parent = getattr(subscribe, "_version_parent", None)
        if parent is not None:
            # 后续下载事实会从父行重新展开版本，内存目标必须跟上已写入数据库的新总数。
            parent.total_episode = new_total_episode
        logger.info(
            f"订阅 {subscribe.name} 第{subscribe.season}季 总集数更新为 {new_total_episode}，"
            f"缺失集数更新为 {subscribe.lack_episode}"
        )

    @classmethod
    def _is_episode_range_covered(cls, meta: MetaBase, subscribe: Subscribe) -> bool:
        """
        判断种子是否覆盖当前仍需洗版的剧集范围。
        """
        episodes = meta.episode_list
        if not episodes:
            # 没有剧集信息，表示该种子为合集
            return True

        pending_episodes = cls._get_pending_best_version_episodes(subscribe)
        if not pending_episodes:
            return True

        return bool(set(episodes).intersection(set(pending_episodes)))

    @staticmethod
    def __get_media_id_match_source(mediainfo: Optional[MediaInfo]) -> str:
        """
        返回候选自身识别命中的明确媒体 ID 类型。
        """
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

    @staticmethod
    def get_states_for_search(state: str) -> str:
        """
        根据给定的状态返回实际需要搜索的状态列表，支持多个状态用逗号分隔
        :param state: 订阅状态
            N: New（新建，未处理）
            R: Resolved（订阅中）
            P: Pending（待定，信息待进一步更新，允许搜索，不允许完成）
            S: Suspended（暂停，订阅不参与任何动作，暂时停止处理）
        :return: 需要查询的状态列表（多个状态用逗号分隔）
        """
        # 如果状态是 R 或 P，则视为一起搜索，返回 R,P 作为查询条件
        if state in ["R", "P"]:
            return "R,P"
        return state

    @staticmethod
    def get_subscribe_source_keyword(subscribe: Subscribe) -> str:
        """
        构造用于订阅来源的关键字字符串

        :param subscribe: Subscribe 对象
        :return str: 格式化的订阅来源关键字字符串，格式为 "Subscribe|{...}"
        """
        source_keyword = {
            'id': subscribe.id,
            'name': subscribe.name,
            'year': subscribe.year,
            'type': subscribe.type,
            'season': subscribe.season,
            'episode_group': subscribe.episode_group,
            'tmdbid': subscribe.tmdbid,
            'imdbid': subscribe.imdbid,
            'tvdbid': subscribe.tvdbid,
            'doubanid': subscribe.doubanid,
            'bangumiid': subscribe.bangumiid,
            'anilistid': subscribe.anilistid,
            'media_source': subscribe.media_source,
            'media_id': subscribe.media_id,
        }
        return f"Subscribe|{json.dumps(source_keyword, ensure_ascii=False)}"

    @staticmethod
    def parse_subscribe_source_keyword(source_keyword_str: str) -> Optional[dict]:
        """
        解析订阅来源关键字字符串

        :param source_keyword_str: 订阅来源关键字字符串，格式为 "Subscribe|{...}"
        :return Dict: 如果解析失败则返回None
        """
        if not source_keyword_str or not source_keyword_str.startswith("Subscribe|"):
            return None

        try:
            # 分割字符串获取JSON部分
            json_part = source_keyword_str.split("|", 1)[1]
            # 解析JSON字符串
            source_keyword = json.loads(json_part)
            return source_keyword
        except (IndexError, json.JSONDecodeError, TypeError) as e:
            logger.error(f"解析订阅来源关键字失败: {e}")
            return None
    @staticmethod
    def expand_version_rules(subscribe: Subscribe) -> List[dict]:
        """返回启用版本；空规则旧订阅返回空以保留原链路。"""
        return expand_subscribe_version_rules(subscribe)

    @staticmethod
    def match_version_rule(context: Context, rule: dict) -> bool:
        return match_version_rule(context, rule)

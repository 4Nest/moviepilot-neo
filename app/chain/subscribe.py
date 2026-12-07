"""订阅管理处理链门面与核心业务编排模块。"""

import asyncio
import contextlib
import copy
import random
import re
import threading
import time
import weakref
from datetime import datetime
from typing import Any, Callable, Dict, List, Optional, Tuple, Union

from app import log as _app_log
from app import schemas
from app.chain import ChainBase
from app.chain import _subscribe_files
from app.chain import _subscribe_interaction
from app.chain import _subscribe_state
from app.chain._subscribe_interaction import subscribe_interaction_manager
from app.chain._subscribe_state import (
    PRIVILEGED_SUBSCRIBE_WRITE_FIELDS,
    SUBSCRIBE_BACKFILL_FIELDS,
    SUBSCRIBE_CATEGORY_RULE_FIELDS,
    _build_fallback_subscribe_mediainfo,
    _build_valid_subscribe_meta,
    _extract_media_id_map,
    _media_identities_match,
    _media_recognize_kwargs,
    _normalize_and_validate_save_paths,
    _normalize_optional_text,
    _recognition_candidates,
    _resolve_context_cache_stype,
    _resolve_subscribe_media_type,
    _sanitize_path_segment,
    _slim_mediainfo_for_match,
    _subscribe_media_key,
    _subscribe_media_keys,
    _subscribe_recognize_kwargs,
    _version_uses_library,
    build_clear_progress_payload,
    build_subscribe_backfill,
    build_subscribe_decision_summary,
    build_subscribe_meta,
    build_subscribe_version_progress,
    build_subscribe_version_view,
    expand_subscribe_runtime_views,
    expand_subscribe_version_rules,
    filter_subscribes_by_scope,
    match_subscribe_category_rule,
    match_version_rule,
    merge_subscribe_version_settings,
    migrate_legacy_progress_to_first_version,
    normalize_subscribe_media_type,
    parse_seerr_subscribe_requests,
    prepare_update_subscribe_fields,
    split_non_tmdb_title_and_season,
)
from app.chain.download import DownloadChain
from app.chain.media import MediaChain
from app.chain.mediaserver import MediaServerChain
from app.chain.search import SearchChain
from app.chain.tmdb import TmdbChain
from app.chain.torrents import TorrentsChain
from app.core.config import global_vars, settings
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event, eventmanager
from app.core.meta import MetaBase
from app.core.meta.variant import normalize_content_variant_key
from app.core.meta.words import WordsMatcher
from app.core.metainfo import MetaInfo
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models.subscribe import Subscribe
from app.db.site_oper import SiteOper
from app.db.subscribe_oper import SubscribeOper
from app.db.systemconfig_oper import SystemConfigOper
from app.db.transferhistory_oper import TransferHistoryOper
from app.helper.discover_helper import (
    async_resolve_external_media,
    parse_discover_title_and_season,
    resolve_external_media,
)
from app.helper.mediaserver import MediaServerHelper
from app.helper.server import MoviePilotServerHelper
from app.helper.torrent import (
    TorrentHelper,
    is_non_video_audio_torrent,
    normalize_filter_pattern,
)
from app.log import logger
from app.schemas import (
    MediaRecognizeConvertEventData,
    MediaServerQueryError,
    SubscribeCompletionCheckEventData,
    SubscribeEpisodesRefreshEventData,
)
from app.schemas.event import SubscribeInterceptEventData, SubscribeModifiedEventData
from app.schemas.subscribe import validate_subscribe_regex_pattern
from app.schemas.types import (
    ChainEventType,
    ContentType,
    EventType,
    LogScope,
    MediaType,
    MessageChannel,
    NotificationType,
    SystemConfigKey,
)
from app.utils.media import (
    MEDIA_SOURCE_ID_FIELDS,
    build_media_key,
    parse_media_key,
    resolve_media_identity,
)

__all__ = [
    "SubscribeChain",
    "subscribe_interaction_manager",
    "PRIVILEGED_SUBSCRIBE_WRITE_FIELDS",
    "SUBSCRIBE_CATEGORY_RULE_FIELDS",
    "SUBSCRIBE_BACKFILL_FIELDS",
    "build_subscribe_meta",
    "build_subscribe_version_view",
    "build_subscribe_version_progress",
    "build_subscribe_decision_summary",
    "build_subscribe_backfill",
    "build_clear_progress_payload",
    "expand_subscribe_version_rules",
    "expand_subscribe_runtime_views",
    "filter_subscribes_by_scope",
    "match_subscribe_category_rule",
    "match_version_rule",
    "merge_subscribe_version_settings",
    "migrate_legacy_progress_to_first_version",
    "parse_seerr_subscribe_requests",
    "prepare_update_subscribe_fields",
    "split_non_tmdb_title_and_season",
    "_build_valid_subscribe_meta",
    "_build_fallback_subscribe_mediainfo",
    "_iter_subscribes_with_log_context",
    "_media_identities_match",
    "_recognition_candidates",
    "_resolve_subscribe_media_type",
    "_sanitize_path_segment",
]


@contextlib.contextmanager
def _noop_log_context(*_args, **_kwargs):
    """兼容仅提供 logger 的极简测试桩模块。"""
    yield None


def _get_log_trace_id() -> Optional[str]:
    """安全获取当前上下文中的链路追踪 ID，兼容极简测试桩模块。"""
    getter = getattr(_app_log, "get_log_context", None)
    if callable(getter):
        ctx = getter()
        return getattr(ctx, "trace_id", None)
    return None


def _new_log_trace_id() -> str:
    """安全生成短链路追踪 ID。"""
    generator = getattr(_app_log, "new_trace_id", None)
    if callable(generator):
        return generator()
    return ""


def _enter_subscribe_log_context(subscribe_id: Optional[int]):
    """为单条订阅操作创建日志上下文管理器。"""
    ctx_mgr = getattr(_app_log, "log_context", None)
    if callable(ctx_mgr):
        return ctx_mgr(
            scope=LogScope.SUBSCRIBE,
            subscribe_id=subscribe_id,
            trace_id=_get_log_trace_id() or _new_log_trace_id(),
        )
    return _noop_log_context()


def _snapshot_log_context():
    """记录外层日志上下文 Token，用于异常退出时确定性还原。"""
    setter = getattr(_app_log, "set_log_context", None)
    return setter() if callable(setter) else None


def _restore_log_context(token: Any) -> None:
    """还原外层日志上下文 Token。"""
    if token is None:
        return
    resetter = getattr(_app_log, "reset_log_context", None)
    if callable(resetter):
        resetter(token)


def _iter_subscribes_with_log_context(subscribes: List[Any]):
    """遍历订阅列表并为单条订阅绑定独立日志板块与追踪上下文，每轮结束或退出时自动还原。"""
    for index, subscribe in enumerate(subscribes, start=1):
        with _enter_subscribe_log_context(getattr(subscribe, "id", None)):
            yield index, subscribe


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
    # 按订阅 ID 隔离写路径的细粒度可重入锁；加锁顺序严格保持 _rlock -> _subscribe_locks[sid]，杜绝死锁
    _subscribe_locks_guard = threading.Lock()
    _subscribe_locks: Dict[int, threading.RLock] = {}
    _async_subscribe_locks_guard = threading.Lock()
    _async_subscribe_locks: "weakref.WeakKeyDictionary[asyncio.AbstractEventLoop, Dict[int, asyncio.Lock]]" = (
        weakref.WeakKeyDictionary()
    )
    # 避免莫名原因导致长时间持有锁
    _LOCK_TIMOUT = 3600 * 2
    _button_page_size = _subscribe_interaction.BUTTON_PAGE_SIZE
    _text_page_size = _subscribe_interaction.TEXT_PAGE_SIZE

    @classmethod
    def get_subscribe_lock(cls, subscribe_id: int) -> threading.RLock:
        """获取指定订阅 ID 对应的细粒度可重入写锁。"""
        sid = int(subscribe_id)
        with cls._subscribe_locks_guard:
            lock = cls._subscribe_locks.get(sid)
            if lock is None:
                lock = threading.RLock()
                cls._subscribe_locks[sid] = lock
            return lock

    @classmethod
    @contextlib.contextmanager
    def subscribe_lock(cls, subscribe_id: Optional[int], timeout: Optional[float] = None):
        """
        获取单个订阅的同步细粒度写锁上下文。

        允许在持有全局 ``_rlock`` 之后嵌套进入，但仅持有该细粒度锁的路径不得反向获取 ``_rlock``。
        """
        if subscribe_id is None:
            yield True
            return
        lock = cls.get_subscribe_lock(subscribe_id)
        wait_timeout = cls._LOCK_TIMOUT if timeout is None else timeout
        acquired = lock.acquire(blocking=True, timeout=wait_timeout)
        try:
            yield acquired
        finally:
            if acquired:
                lock.release()

    @classmethod
    @contextlib.asynccontextmanager
    async def async_subscribe_lock(cls, subscribe_id: Optional[int], timeout: Optional[float] = None):
        """
        获取单个订阅的异步细粒度写锁上下文，与同步链路共享同一把按订阅 ID 隔离的可重入锁。

        先通过事件循环内 ``asyncio.Lock`` 串行化同订阅并发协程，再以非阻塞轮询方式获取同步
        ``RLock``，既不阻塞事件循环，也确保 ``RLock`` 在同一线程内加锁与释放。
        """
        if subscribe_id is None:
            yield True
            return
        sid = int(subscribe_id)
        loop = asyncio.get_running_loop()
        with cls._async_subscribe_locks_guard:
            loop_locks = cls._async_subscribe_locks.get(loop)
            if loop_locks is None:
                loop_locks = {}
                cls._async_subscribe_locks[loop] = loop_locks
            async_lock = loop_locks.get(sid)
            if async_lock is None:
                async_lock = asyncio.Lock()
                loop_locks[sid] = async_lock

        wait_timeout = cls._LOCK_TIMOUT if timeout is None else timeout
        deadline = time.monotonic() + wait_timeout
        async with async_lock:
            rlock = cls.get_subscribe_lock(sid)
            acquired = rlock.acquire(blocking=False)
            while not acquired and time.monotonic() < deadline:
                await asyncio.sleep(0.01)
                acquired = rlock.acquire(blocking=False)
            try:
                yield acquired
            finally:
                if acquired:
                    rlock.release()

    @staticmethod
    def _reload_subscribe_for_write(subscribeoper: Any, subscribe: Subscribe) -> Optional[Subscribe]:
        """在写锁内重读最新订阅快照；若订阅已删除返回 None，兼容未实现 get 的测试替身。"""
        if not subscribe or getattr(subscribe, "id", None) is None:
            return subscribe
        getter = getattr(subscribeoper, "get", None)
        if not callable(getter):
            return subscribe
        latest = getter(subscribe.id)
        if latest is None:
            return None
        # 兼容仅配置了 list/update 的 Mock 替身（其 get 默认返回无真实主键的 Mock 对象）
        if getattr(latest, "id", None) != subscribe.id:
            return subscribe
        return latest

    # ------------------------------------------------------------------
    # 纯状态与洗版优先级判定薄委托（实际逻辑收口在 _subscribe_state）
    # ------------------------------------------------------------------

    @staticmethod
    def __normalize_episode_priority(episode_priority: Optional[dict]) -> Dict[str, int]:
        """归一化按集洗版优先级状态。"""
        return _subscribe_state.normalize_episode_priority(episode_priority)

    @classmethod
    def __get_episode_priority(
        cls,
        subscribe: Subscribe,
        total_episode: Optional[int] = None,
    ) -> Dict[str, int]:
        """获取订阅按集洗版优先级状态。"""
        return _subscribe_state.get_episode_priority(subscribe, total_episode=total_episode)

    @classmethod
    def get_episode_priority(cls, subscribe: Subscribe) -> Dict[str, int]:
        """对外暴露按集洗版优先级状态。"""
        return _subscribe_state.get_episode_priority(subscribe)

    @classmethod
    def __get_best_version_target_episodes(
        cls,
        subscribe: Subscribe,
        total_episode: Optional[int] = None,
    ) -> List[int]:
        """获取洗版订阅目标剧集范围。"""
        return _subscribe_state.get_best_version_target_episodes(
            subscribe, total_episode=total_episode
        )

    @classmethod
    def __get_downloaded_best_version_episodes(
        cls,
        subscribe: Subscribe,
        total_episode: Optional[int] = None,
    ) -> List[int]:
        """获取洗版订阅目标范围内已下载到任意版本的剧集。"""
        return _subscribe_state.get_downloaded_best_version_episodes(
            subscribe, total_episode=total_episode
        )

    @classmethod
    def __get_pending_best_version_episodes_with_priority(
        cls,
        subscribe: Subscribe,
        episode_priority: Optional[dict] = None,
        total_episode: Optional[int] = None,
    ) -> List[int]:
        """使用指定按集优先级状态获取当前仍需继续洗版的剧集。"""
        return _subscribe_state.get_pending_best_version_episodes_with_priority(
            subscribe,
            episode_priority=episode_priority,
            total_episode=total_episode,
        )

    @classmethod
    def _get_pending_best_version_episodes(
        cls,
        subscribe: Subscribe,
        total_episode: Optional[int] = None,
    ) -> List[int]:
        """获取当前仍需继续洗版的剧集。"""
        return _subscribe_state.get_pending_best_version_episodes_with_priority(
            subscribe, total_episode=total_episode
        )

    @staticmethod
    def __get_version_known_episodes(
        subscribe: Subscribe,
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]],
    ) -> Optional[List[int]]:
        """成功查库时记录明确已满足集号，未知结果沿用上次成功快照。"""
        return _subscribe_state.get_version_known_episodes(subscribe, no_exists)

    @classmethod
    def compute_lack_episode(
        cls,
        subscribe: Subscribe,
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
    ) -> int:
        """计算订阅范围内尚未下载到任何版本的集数。"""
        return _subscribe_state.compute_lack_episode(subscribe, no_exists=no_exists)

    @classmethod
    def get_best_version_current_priority(
        cls,
        subscribe: Subscribe,
        episode_priority: Optional[dict] = None,
    ) -> int:
        """获取洗版订阅当前优先级状态。"""
        return _subscribe_state.get_best_version_current_priority(
            subscribe, episode_priority=episode_priority
        )

    @classmethod
    def __prepare_best_version_total_change_fields(
        cls,
        subscribe: Subscribe,
        total_episode: int,
        old_total_episode: int,
    ) -> Dict[str, Any]:
        """准备洗版电视剧总集数变化后需要写库的字段。"""
        return _subscribe_state.prepare_best_version_total_change_fields(
            subscribe,
            total_episode=total_episode,
            old_total_episode=old_total_episode,
        )

    @classmethod
    def __prepare_total_episode_change_fields(
        cls,
        subscribe: Subscribe,
        total_episode: int,
        old_total_episode: int,
    ) -> Dict[str, Any]:
        """准备已有订阅总集数持久化字段，并同步内存对象上的总集数快照。"""
        return _subscribe_state.prepare_total_episode_change_fields(
            subscribe,
            total_episode=total_episode,
            old_total_episode=old_total_episode,
        )

    @classmethod
    def __is_best_version_complete(cls, subscribe: Subscribe) -> bool:
        """判断洗版订阅是否已完成。"""
        return _subscribe_state.is_best_version_complete(subscribe)

    @classmethod
    def is_best_version_complete(cls, subscribe: Subscribe) -> bool:
        """对外暴露洗版完成判断。"""
        return _subscribe_state.is_best_version_complete(subscribe)

    @classmethod
    def is_subscribe_complete(cls, subscribe: Subscribe) -> bool:
        """返回普通订阅或洗版订阅的当前完成事实。"""
        return _subscribe_state.is_subscribe_complete(subscribe)

    @classmethod
    def __get_best_version_completed_episodes(cls, subscribe: Subscribe) -> List[int]:
        """获取已完成洗版的剧集。"""
        return _subscribe_state.get_best_version_completed_episodes(subscribe)

    @classmethod
    def __get_best_version_interested_episodes(
        cls,
        subscribe: Subscribe,
        context: Context,
        priority: int,
    ) -> List[int]:
        """获取当前资源中仍值得继续洗版的剧集。"""
        return _subscribe_state.get_best_version_interested_episodes(
            subscribe, context, priority
        )

    @classmethod
    def __prepare_best_version_tv_candidate(
        cls,
        subscribe: Subscribe,
        context: Context,
        priority: int,
    ) -> bool:
        """校验电视剧洗版候选，并为分集模式设置允许下载的剧集范围。"""
        return _subscribe_state.prepare_best_version_tv_candidate(
            subscribe, context, priority
        )

    @classmethod
    def __is_full_best_version_enabled(cls, subscribe: Subscribe) -> bool:
        """判断当前订阅是否启用了电视剧全集洗版。"""
        return _subscribe_state.is_full_best_version_enabled(subscribe)

    @classmethod
    def __is_full_season_resource(cls, meta: MetaBase, subscribe: Subscribe) -> bool:
        """判断候选资源是否覆盖订阅目标全集范围。"""
        return _subscribe_state.is_full_season_resource(meta, subscribe)

    @classmethod
    def __is_full_season_best_version_resource(cls, meta: MetaBase, subscribe: Subscribe) -> bool:
        """判断候选资源是否符合全集洗版资源约束。"""
        return _subscribe_state.is_full_season_best_version_resource(meta, subscribe)

    @classmethod
    def __should_prefer_full_pack_for_episode_best_version(
        cls,
        subscribe: Subscribe,
        priority: int,
    ) -> bool:
        """判断分集洗版是否应优先下载整包。"""
        return _subscribe_state.should_prefer_full_pack_for_episode_best_version(
            subscribe, priority
        )

    @classmethod
    def __build_full_pack_first_no_exists(
        cls,
        subscribe: Subscribe,
        mediakey: Union[int, str],
    ) -> Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """构造分集洗版优先全集时使用的整季缺失范围。"""
        return _subscribe_state.build_full_pack_first_no_exists(subscribe, mediakey)

    @classmethod
    def __prepare_subscribe_progress_fields(
        cls,
        subscribe: Subscribe,
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
        touch_last_update: Optional[bool] = False,
    ) -> Dict[str, Any]:
        """准备订阅进度持久化字段。"""
        return _subscribe_state.prepare_subscribe_progress_fields(
            subscribe,
            no_exists=no_exists,
            touch_last_update=touch_last_update,
        )

    @staticmethod
    def __get_subscribe_no_exits(
        subscribe_name: str,
        no_exists: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
        mediakey: Union[str, int],
        begin_season: int,
        total_episode: Optional[int],
        start_episode: Optional[int],
        downloaded_episodes: List[int] = None,
        season_episodes: Optional[List[int]] = None,
    ) -> Tuple[bool, Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """根据订阅开始集数和总集数，结合 TMDB 信息计算当前订阅的缺失集数。"""
        return _subscribe_state.calculate_subscribe_no_exists(
            subscribe_name=subscribe_name,
            no_exists=no_exists,
            mediakey=mediakey,
            begin_season=begin_season,
            total_episode=total_episode,
            start_episode=start_episode,
            downloaded_episodes=downloaded_episodes,
            season_episodes=season_episodes,
        )

    @staticmethod
    def __resolve_effective_total_episode(subscribe: Subscribe, mediainfo: MediaInfo) -> int:
        """只读计算完成前有效总集数，不触发事件、不写回订阅。"""
        return _subscribe_state.resolve_effective_total_episode(subscribe, mediainfo)

    @classmethod
    def _is_episode_range_covered(cls, meta: MetaBase, subscribe: Subscribe) -> bool:
        """判断种子是否覆盖当前仍需洗版的剧集范围。"""
        return _subscribe_state.is_episode_range_covered(meta, subscribe)

    @staticmethod
    def __get_media_id_match_source(mediainfo: Optional[MediaInfo]) -> str:
        """返回候选自身识别命中的明确媒体 ID 类型。"""
        return _subscribe_state.get_media_id_match_source(mediainfo)

    @staticmethod
    def get_states_for_search(state: str) -> str:
        """根据给定的状态返回实际需要搜索的状态列表，支持多个状态用逗号分隔。"""
        return _subscribe_state.get_states_for_search(state)

    @staticmethod
    def get_subscribe_source_keyword(subscribe: Subscribe) -> str:
        """构造用于订阅来源的关键字字符串。"""
        return _subscribe_state.get_subscribe_source_keyword(subscribe)

    @staticmethod
    def parse_subscribe_source_keyword(source_keyword_str: str) -> Optional[dict]:
        """解析订阅来源关键字字符串。"""
        return _subscribe_state.parse_subscribe_source_keyword(source_keyword_str)

    @staticmethod
    def expand_version_rules(subscribe: Subscribe) -> List[dict]:
        """返回启用版本；空规则旧订阅返回空以保留原链路。"""
        return expand_subscribe_version_rules(subscribe)

    @staticmethod
    def match_version_rule(context: Context, rule: dict) -> bool:
        """判断候选资源是否满足指定版本制作组规则。"""
        return match_version_rule(context, rule)

    # ------------------------------------------------------------------
    # 洗版全集优先下载 & 新增订阅公共编排
    # ------------------------------------------------------------------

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
        """TV 分集洗版先尝试覆盖目标范围的全集资源，失败后回退到按集下载。"""
        full_pack_no_exists = self.__build_full_pack_first_no_exists(
            subscribe=subscribe, mediakey=mediakey
        )
        full_season_contexts = [
            context
            for context in contexts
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
            torrent_title = getattr(getattr(context, "torrent_info", None), "title", None) or ""
            logger.debug(
                f"{subscribe.name} 整包候选优先级判断：torrent={torrent_title}，"
                f"candidate_priority={candidate_priority}，"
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
    def _extract_event_convert_target(event: Any) -> Optional[Tuple[str, str]]:
        """从媒体识别转换事件返回值中提取目标识别源与 ID。"""
        if event and event.event_data:
            event_data: MediaRecognizeConvertEventData = event.event_data
            if event_data.media_dict:
                new_id = event_data.media_dict.get("id")
                if new_id is not None and event_data.convert_type:
                    return event_data.convert_type, str(new_id)
        return None

    @staticmethod
    def __get_event_media(_mediaid: str, _meta: MetaBase) -> Optional[MediaInfo]:
        """广播事件解析媒体信息。"""
        event_data = MediaRecognizeConvertEventData(
            mediaid=_mediaid,
            convert_type=settings.RECOGNIZE_SOURCE,
        )
        event = eventmanager.send_event(ChainEventType.MediaRecognizeConvert, event_data)
        target = SubscribeChain._extract_event_convert_target(event)
        if target:
            convert_type, new_id = target
            return MediaChain().recognize_media(
                meta=_meta, source=convert_type, mediaid=new_id
            )
        return None

    @staticmethod
    async def __async_get_event_media(_mediaid: str, _meta: MetaBase) -> Optional[MediaInfo]:
        """异步广播事件解析媒体信息。"""
        event_data = MediaRecognizeConvertEventData(
            mediaid=_mediaid,
            convert_type=settings.RECOGNIZE_SOURCE,
        )
        event = await eventmanager.async_send_event(ChainEventType.MediaRecognizeConvert, event_data)
        target = SubscribeChain._extract_event_convert_target(event)
        if target:
            convert_type, new_id = target
            return await MediaChain().async_recognize_media(
                meta=_meta, source=convert_type, mediaid=new_id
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

    def __get_default_kwargs(
        self,
        mtype: MediaType,
        category_rule: Optional[dict] = None,
        media_name: Optional[str] = None,
        **kwargs,
    ) -> dict:
        """
        获取订阅默认配置，优先级：显式传入 > 二级分类订阅规则 > 电影/电视剧默认订阅规则。

        :param mtype: 媒体类型
        :param category_rule: 命中的二级分类订阅规则
        :param media_name: 媒体名称（含年份），用于替换保存路径中的 {name}
        :return: 订阅配置
        """
        rule = category_rule or {}
        regex_labels = {
            "quality": "质量",
            "resolution": "分辨率",
            "effect": "特效",
            "include": "包含",
            "exclude": "排除",
        }

        def _normalize_flag_value(raw: Any) -> Optional[int]:
            if raw is None:
                return None
            if isinstance(raw, bool):
                return int(raw)
            if isinstance(raw, int):
                return 1 if raw else 0
            if isinstance(raw, str):
                lowered = raw.strip().casefold()
                if lowered in ("1", "true", "yes", "on"):
                    return 1
                if lowered in ("0", "false", "no", "off"):
                    return 0
            return None

        def _render_save_path(raw: Any) -> Optional[str]:
            cleaned_path = _normalize_optional_text(raw)
            if not cleaned_path:
                return None
            if "{name}" in cleaned_path:
                normalized_media_name = _normalize_optional_text(media_name)
                if not normalized_media_name:
                    return None
                segment = _sanitize_path_segment(normalized_media_name)
                if segment == "unknown" and not re.search(r"unknown", normalized_media_name, re.IGNORECASE):
                    return None
                cleaned_path = cleaned_path.replace("{name}", segment)
            return _normalize_optional_text(cleaned_path)

        def _clean_default_value(key: str, raw: Any) -> Any:
            if key == "save_path":
                return _render_save_path(raw)
            if key in ("quality", "resolution", "effect", "include", "exclude", "downloader"):
                cleaned = _normalize_optional_text(raw)
                if not cleaned:
                    return None
                if key in ("quality", "resolution", "effect"):
                    cleaned = normalize_filter_pattern(key, cleaned)
                if key in regex_labels:
                    label = regex_labels[key]
                    try:
                        return validate_subscribe_regex_pattern(label, cleaned)
                    except ValueError as err:
                        logger.warning(f"忽略订阅配置中的非法 {label} 正则（{cleaned}）：{err}")
                        return None
                return cleaned
            if key in (
                "best_version",
                "best_version_full",
                "search_imdbid",
                "skip_library_check",
                "include_variants",
            ):
                return _normalize_flag_value(raw)
            if key == "sites":
                if not isinstance(raw, (list, tuple)):
                    return None
                cleaned_sites: List[int] = []
                for item in raw:
                    if isinstance(item, bool):
                        continue
                    try:
                        site_id = int(item)
                    except (TypeError, ValueError):
                        continue
                    if site_id > 0 and site_id not in cleaned_sites:
                        cleaned_sites.append(site_id)
                return cleaned_sites or None
            if key == "filter_groups":
                if not isinstance(raw, (list, tuple)):
                    return None
                cleaned_groups: List[str] = []
                for item in raw:
                    if item is None:
                        continue
                    group_name = _normalize_optional_text(item)
                    if group_name and group_name not in cleaned_groups:
                        cleaned_groups.append(group_name)
                return cleaned_groups or None
            if key == "include_variant_types":
                cleaned_types = _subscribe_state.normalize_include_variant_types(raw)
                return cleaned_types or None
            return raw

        def _default(key: str) -> Any:
            if key in SUBSCRIBE_CATEGORY_RULE_FIELDS:
                rule_value = _clean_default_value(key, rule.get(key))
                if rule_value is not None and rule_value != "":
                    return rule_value
            return _clean_default_value(key, self.__get_default_subscribe_config(mtype, key))

        def _resolve_text_or_default(key: str) -> Optional[str]:
            raw_explicit = kwargs.get(key)
            if _normalize_optional_text(raw_explicit) is not None:
                cleaned_explicit = _clean_default_value(key, raw_explicit)
                if cleaned_explicit is not None:
                    return cleaned_explicit
            return _default(key)

        def _resolve_flag(key: str) -> Optional[int]:
            if kwargs.get(key) is not None:
                explicit_flag = _normalize_flag_value(kwargs.get(key))
                if explicit_flag is not None:
                    return explicit_flag
            return _default(key)

        raw_explicit_save_path = _normalize_optional_text(kwargs.get("save_path"))
        if raw_explicit_save_path is not None:
            resolved_save_path = _render_save_path(raw_explicit_save_path)
        else:
            resolved_save_path = _default("save_path")

        explicit_sites = _clean_default_value("sites", kwargs.get("sites"))
        explicit_filter_groups = _clean_default_value("filter_groups", kwargs.get("filter_groups"))
        explicit_variant_types = (
            _subscribe_state.normalize_include_variant_types(kwargs.get("include_variant_types"))
            if "include_variant_types" in kwargs and kwargs.get("include_variant_types") is not None
            else None
        )

        best_version = _resolve_flag("best_version")
        best_version_full = _resolve_flag("best_version_full")
        if mtype == MediaType.MOVIE:
            best_version_full = 0
        elif not best_version and best_version_full:
            best_version_full = 0

        return {
            "quality": _resolve_text_or_default("quality"),
            "resolution": _resolve_text_or_default("resolution"),
            "effect": _resolve_text_or_default("effect"),
            "include": _resolve_text_or_default("include"),
            "exclude": _resolve_text_or_default("exclude"),
            "best_version": best_version,
            "best_version_full": best_version_full,
            "search_imdbid": _resolve_flag("search_imdbid"),
            "skip_library_check": _resolve_flag("skip_library_check"),
            "include_variants": _resolve_flag("include_variants"),
            "include_variant_types": (
                explicit_variant_types
                if explicit_variant_types is not None
                else (_default("include_variant_types") or [])
            ),
            "sites": explicit_sites if explicit_sites is not None else _default("sites"),
            "downloader": _resolve_text_or_default("downloader"),
            "save_path": resolved_save_path,
            "filter_groups": (
                explicit_filter_groups if explicit_filter_groups is not None else _default("filter_groups")
            ),
        }

    def _finalize_add_payload(
        self,
        *,
        mediainfo: MediaInfo,
        doubanid: Optional[str],
        bangumiid: Optional[int],
        anilistid: Optional[int],
        media_source: Optional[str],
        media_id: Optional[str],
        kwargs: dict,
    ) -> Tuple[Optional[str], Optional[str], Optional[str]]:
        """补齐跨源 ID、合并分类/默认订阅规则并校验保存路径。"""
        if doubanid:
            mediainfo.douban_id = doubanid
        if bangumiid:
            mediainfo.bangumi_id = bangumiid
        if anilistid:
            mediainfo.anilist_id = anilistid

        resolved_source, resolved_id = resolve_media_identity(
            media=mediainfo, source=media_source, media_id=media_id
        )
        kwargs.update({"media_source": resolved_source, "media_id": resolved_id})
        kwargs.update(
            self.__get_default_kwargs(
                mediainfo.type,
                category_rule=self.__get_category_rule(mediainfo, **kwargs),
                media_name=(
                    mediainfo.title_year
                    or mediainfo.title
                    or getattr(mediainfo, "original_title", None)
                    or kwargs.get("name")
                ),
                **kwargs,
            )
        )
        try:
            _normalize_and_validate_save_paths(kwargs)
        except ValueError as err:
            logger.warning(f"{mediainfo.title_year} 订阅保存路径校验失败：{err}")
            return resolved_source, resolved_id, f"保存路径无效：{err}"
        return resolved_source, resolved_id, None

    def add(
        self,
        title: str,
        year: str,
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
        **kwargs,
    ) -> Tuple[Optional[int], str]:
        """识别媒体信息并添加订阅。"""
        ctx = _subscribe_state.prepare_add_request(
            title=title, year=year, mtype=mtype, tmdbid=tmdbid, doubanid=doubanid,
            bangumiid=bangumiid, anilistid=anilistid, mediaid=mediaid,
            episode_group=episode_group, season=season,
            media_source=media_source, media_id=media_id, kwargs=kwargs,
        )
        skip_intercept, result_meta = ctx["skip_intercept"], ctx["result_meta"]
        episode_group, metainfo = ctx["episode_group"], ctx["metainfo"]
        media_source, media_id = ctx["media_source"], ctx["media_id"]

        logger.info(f"开始添加订阅，标题：{title} ...")
        mediainfo = None
        if ctx["needs_external"]:
            mediainfo, resolved_season = resolve_external_media(
                mediaid=ctx["external_mediaid"], mtype=mtype, title=title, year=year,
                season=season, mediachain=MediaChain(),
                recognize_media_fn=self.recognize_media, event_mgr=eventmanager,
            )
            season, media_source, media_id = _subscribe_state.apply_external_media_resolution(
                mediainfo, resolved_season, season, metainfo, media_source, media_id,
                ctx["external_mediaid"], kwargs,
            )
        if not mediainfo:
            if any((media_id, tmdbid, doubanid, bangumiid, anilistid)):
                mediainfo = self.recognize_media(
                    meta=metainfo, mtype=mtype, source=media_source, mediaid=media_id,
                    tmdbid=tmdbid, doubanid=doubanid, bangumiid=bangumiid, anilistid=anilistid,
                    episode_group=episode_group, cache=False,
                )
            elif mediaid:
                mediainfo = self.__get_event_media(mediaid, metainfo)

        season = _subscribe_state.normalize_recognized_media(mediainfo, season)
        if not mediainfo:
            mediainfo = MediaChain().recognize_by_meta(
                metainfo, source=media_source, episode_group=episode_group, obtain_images=False,
            )
        if not mediainfo:
            logger.warn(f"未识别到媒体信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}")
            return None, "未识别到媒体信息"

        if mediainfo.type == MediaType.TV:
            if season is None:
                season = 1
            if not kwargs.get("total_episode"):
                if not mediainfo.seasons or episode_group:
                    mediainfo = self.recognize_media(
                        mtype=mediainfo.type, **_media_recognize_kwargs(mediainfo),
                        episode_group=episode_group, cache=False,
                    )
                    if not mediainfo:
                        logger.error("媒体信息识别失败！")
                        return None, "媒体信息识别失败"
                    if not mediainfo.seasons:
                        logger.error(f"媒体信息中没有季集信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}")
                        return None, "媒体信息中没有季集信息"
                current_total = _subscribe_state.resolve_season_total_episode(
                    mediainfo.seasons.get(season) or []
                )
                refreshed_total = self.__apply_episodes_refresh(
                    current_total, season=season, mediainfo=mediainfo,
                    tmdbid=mediainfo.tmdb_id, doubanid=mediainfo.douban_id,
                    bangumiid=mediainfo.bangumi_id, anilistid=mediainfo.anilist_id,
                    media_source=resolve_media_identity(media=mediainfo)[0],
                    media_id=resolve_media_identity(media=mediainfo)[1], scene="create",
                )
                err = _subscribe_state.finalize_tv_episode_fields(
                    current_total_episode=current_total, refreshed_total_episode=refreshed_total,
                    season=season, title=title, tmdbid=tmdbid, doubanid=doubanid, kwargs=kwargs,
                )
                if err:
                    return None, err
            if not kwargs.get("lack_episode"):
                kwargs.update({
                    "lack_episode": _subscribe_state.compute_initial_lack_episode(
                        kwargs.get("total_episode"),
                        kwargs.get("start_episode"),
                    )
                })
        else:
            season = None
            episode_group = None
            kwargs["total_episode"] = None
            kwargs["start_episode"] = None
            kwargs["episode_group"] = None
            kwargs["best_version_full"] = 0

        self.obtain_images(mediainfo=mediainfo)
        media_source, media_id, path_err = self._finalize_add_payload(
            mediainfo=mediainfo, doubanid=doubanid, bangumiid=bangumiid, anilistid=anilistid,
            media_source=media_source, media_id=media_id, kwargs=kwargs,
        )
        if path_err:
            return None, path_err

        if not skip_intercept:
            intercept_payload = _subscribe_state.build_intercept_event_data(
                username=username, mediainfo=mediainfo, season=season, episode_group=episode_group,
                kwargs=kwargs, channel=channel, source=source, userid=userid,
            )
            intercept_event = eventmanager.send_event(ChainEventType.SubscribeIntercept, intercept_payload)
            cancelled, reason, notice = _subscribe_state.evaluate_intercept_event(
                intercept_event=intercept_event, intercept_payload=intercept_payload,
                mediainfo=mediainfo, metainfo=metainfo, result_meta=result_meta,
                message=message, channel=channel, source=source, userid=userid,
            )
            if cancelled:
                if notice:
                    self.post_message(notice)
                return None, reason

        subscribeoper = SubscribeOper()
        oper_meta: dict = {}
        sid, err_msg = subscribeoper.add(
            mediainfo=mediainfo, season=season, username=username, _result_meta=oper_meta, **kwargs,
        )
        subscribe_poster = mediainfo.get_poster_image()
        if sid:
            subscribe = subscribeoper.get(sid)
            subscribe_poster = (subscribe.poster if subscribe else None) or subscribe_poster

        outcome = _subscribe_state.evaluate_add_persist_result(
            sid=sid, err_msg=err_msg, oper_meta=oper_meta, result_meta=result_meta,
            mediainfo=mediainfo, metainfo=metainfo, subscribe_poster=subscribe_poster,
            exist_ok=exist_ok, message=message, channel=channel, source=source,
            userid=userid, username=username,
        )
        if not outcome["created"]:
            if outcome["notice"]:
                self.post_message(outcome["notice"])
            return outcome["return_value"]

        if outcome["notice"]:
            self.post_message(outcome["notice"], meta=metainfo, mediainfo=mediainfo, username=username)
        eventmanager.send_event(
            EventType.SubscribeAdded,
            {"subscribe_id": sid, "username": username, "mediainfo": mediainfo.to_dict()},
        )
        MoviePilotServerHelper.sub_reg_async(
            _subscribe_state.build_subscribe_added_report(
                title=title, year=year, metainfo=metainfo, mediainfo=mediainfo,
                media_source=media_source, media_id=media_id, season=season,
            )
        )
        return outcome["return_value"]

    async def async_add(
        self,
        title: str,
        year: str,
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
        **kwargs,
    ) -> Tuple[Optional[int], str]:
        """异步识别媒体信息并添加订阅。"""
        ctx = _subscribe_state.prepare_add_request(
            title=title, year=year, mtype=mtype, tmdbid=tmdbid, doubanid=doubanid,
            bangumiid=bangumiid, anilistid=anilistid, mediaid=mediaid,
            episode_group=episode_group, season=season,
            media_source=media_source, media_id=media_id, kwargs=kwargs,
        )
        skip_intercept, result_meta = ctx["skip_intercept"], ctx["result_meta"]
        episode_group, metainfo = ctx["episode_group"], ctx["metainfo"]
        media_source, media_id = ctx["media_source"], ctx["media_id"]

        logger.info(f"开始添加订阅，标题：{title} ...")
        mediainfo = None
        if ctx["needs_external"]:
            mediainfo, resolved_season = await async_resolve_external_media(
                mediaid=ctx["external_mediaid"], mtype=mtype, title=title, year=year,
                season=season, mediachain=MediaChain(),
                recognize_media_fn=self.async_recognize_media, event_mgr=eventmanager,
            )
            season, media_source, media_id = _subscribe_state.apply_external_media_resolution(
                mediainfo, resolved_season, season, metainfo, media_source, media_id,
                ctx["external_mediaid"], kwargs,
            )
        if not mediainfo:
            if any((media_id, tmdbid, doubanid, bangumiid, anilistid)):
                mediainfo = await self.async_recognize_media(
                    meta=metainfo, mtype=mtype, source=media_source, mediaid=media_id,
                    tmdbid=tmdbid, doubanid=doubanid, bangumiid=bangumiid, anilistid=anilistid,
                    episode_group=episode_group, cache=False,
                )
            elif mediaid:
                mediainfo = await self.__async_get_event_media(mediaid, metainfo)

        season = _subscribe_state.normalize_recognized_media(mediainfo, season)
        if not mediainfo:
            mediainfo = await MediaChain().async_recognize_by_meta(
                metainfo, source=media_source, episode_group=episode_group, obtain_images=False,
            )
        if not mediainfo:
            logger.warn(f"未识别到媒体信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}")
            return None, "未识别到媒体信息"

        if mediainfo.type == MediaType.TV:
            if season is None:
                season = 1
            if not kwargs.get("total_episode"):
                if not mediainfo.seasons or episode_group:
                    mediainfo = await self.async_recognize_media(
                        mtype=mediainfo.type, **_media_recognize_kwargs(mediainfo),
                        episode_group=episode_group, cache=False,
                    )
                    if not mediainfo:
                        logger.error("媒体信息识别失败！")
                        return None, "媒体信息识别失败"
                    if not mediainfo.seasons:
                        logger.error(f"媒体信息中没有季集信息，标题：{title}，tmdbid：{tmdbid}，doubanid：{doubanid}")
                        return None, "媒体信息中没有季集信息"
                current_total = _subscribe_state.resolve_season_total_episode(
                    mediainfo.seasons.get(season) or []
                )
                refreshed_total = await self.__async_apply_episodes_refresh(
                    current_total, season=season, mediainfo=mediainfo,
                    tmdbid=mediainfo.tmdb_id, doubanid=mediainfo.douban_id,
                    bangumiid=mediainfo.bangumi_id, anilistid=mediainfo.anilist_id,
                    media_source=resolve_media_identity(media=mediainfo)[0],
                    media_id=resolve_media_identity(media=mediainfo)[1], scene="create",
                )
                err = _subscribe_state.finalize_tv_episode_fields(
                    current_total_episode=current_total, refreshed_total_episode=refreshed_total,
                    season=season, title=title, tmdbid=tmdbid, doubanid=doubanid, kwargs=kwargs,
                )
                if err:
                    return None, err
            if not kwargs.get("lack_episode"):
                kwargs.update({
                    "lack_episode": _subscribe_state.compute_initial_lack_episode(
                        kwargs.get("total_episode"),
                        kwargs.get("start_episode"),
                    )
                })
        else:
            season = None
            episode_group = None
            kwargs["total_episode"] = None
            kwargs["start_episode"] = None
            kwargs["episode_group"] = None
            kwargs["best_version_full"] = 0

        await self.async_obtain_images(mediainfo=mediainfo)
        media_source, media_id, path_err = self._finalize_add_payload(
            mediainfo=mediainfo, doubanid=doubanid, bangumiid=bangumiid, anilistid=anilistid,
            media_source=media_source, media_id=media_id, kwargs=kwargs,
        )
        if path_err:
            return None, path_err

        if not skip_intercept:
            intercept_payload = _subscribe_state.build_intercept_event_data(
                username=username, mediainfo=mediainfo, season=season, episode_group=episode_group,
                kwargs=kwargs, channel=channel, source=source, userid=userid,
            )
            intercept_event = await eventmanager.async_send_event(
                ChainEventType.SubscribeIntercept, intercept_payload
            )
            cancelled, reason, notice = _subscribe_state.evaluate_intercept_event(
                intercept_event=intercept_event, intercept_payload=intercept_payload,
                mediainfo=mediainfo, metainfo=metainfo, result_meta=result_meta,
                message=message, channel=channel, source=source, userid=userid,
            )
            if cancelled:
                if notice:
                    await self.async_post_message(notice)
                return None, reason

        subscribeoper = SubscribeOper()
        oper_meta: dict = {}
        sid, err_msg = await subscribeoper.async_add(
            mediainfo=mediainfo, season=season, username=username, _result_meta=oper_meta, **kwargs,
        )
        subscribe_poster = mediainfo.get_poster_image()
        if sid:
            subscribe = await subscribeoper.async_get(sid)
            subscribe_poster = (subscribe.poster if subscribe else None) or subscribe_poster

        outcome = _subscribe_state.evaluate_add_persist_result(
            sid=sid, err_msg=err_msg, oper_meta=oper_meta, result_meta=result_meta,
            mediainfo=mediainfo, metainfo=metainfo, subscribe_poster=subscribe_poster,
            exist_ok=exist_ok, message=message, channel=channel, source=source,
            userid=userid, username=username,
        )
        if not outcome["created"]:
            if outcome["notice"]:
                await self.async_post_message(outcome["notice"])
            return outcome["return_value"]

        if outcome["notice"]:
            await self.async_post_message(
                outcome["notice"], meta=metainfo, mediainfo=mediainfo, username=username
            )
        await eventmanager.async_send_event(
            EventType.SubscribeAdded,
            {"subscribe_id": sid, "username": username, "mediainfo": mediainfo.to_dict()},
        )
        await MoviePilotServerHelper.async_sub_reg(
            _subscribe_state.build_subscribe_added_report(
                title=title, year=year, metainfo=metainfo, mediainfo=mediainfo,
                media_source=media_source, media_id=media_id, season=season,
            )
        )
        return outcome["return_value"]

    @staticmethod
    def exists(mediainfo: MediaInfo, meta: MetaBase = None):
        """判断订阅是否已存在。"""
        media_source, media_id = resolve_media_identity(media=mediainfo)
        media_type = mediainfo.type.value if getattr(mediainfo, "type", None) else None
        season = meta.begin_season if meta and media_type != MediaType.MOVIE.value else None
        return bool(
            SubscribeOper().exists(
                tmdbid=mediainfo.tmdb_id,
                doubanid=mediainfo.douban_id,
                bangumiid=mediainfo.bangumi_id,
                anilistid=mediainfo.anilist_id,
                media_source=media_source,
                media_id=media_id,
                season=season,
                episode_group=_normalize_optional_text(mediainfo.episode_group),
                mtype=media_type,
            )
        )

    # ------------------------------------------------------------------
    # search() / match() 公共辅助与核心搜索匹配主链路
    # ------------------------------------------------------------------

    @staticmethod
    def _resolve_filter_rule_groups(
        subscribe: Subscribe,
        systemconfig: Optional[SystemConfigOper] = None,
        *,
        default_empty_list: bool = False,
        candidate_episodes: Optional[List[int]] = None,
        is_companion_variant: bool = False,
    ) -> Optional[list]:
        """
        解析订阅生效的过滤规则组，优先订阅级配置，其次按洗版与首次下载状态回退全局配置。

        全集洗版与电影洗版始终使用洗版规则组；电视剧分集洗版在未配置订阅级规则组时，
        对尚未下载的新集使用普通订阅规则组，仅对已下载集的升级候选使用洗版规则组。
        伴随轨衍生候选（``is_companion_variant=True``）不参与正片洗版，始终回退使用
        订阅级规则组或普通订阅规则组，绝不套用洗版规则组。
        """
        if subscribe.filter_groups:
            return subscribe.filter_groups or ([] if default_empty_list else subscribe.filter_groups)
        config_oper = systemconfig or SystemConfigOper()
        best_version_active = _subscribe_state.is_best_version_enabled(subscribe)
        if is_companion_variant or not best_version_active:
            groups = config_oper.get(SystemConfigKey.SubscribeFilterRuleGroups)
        elif (
            subscribe.type != MediaType.TV.value
            or _subscribe_state.is_full_best_version_enabled(subscribe)
        ):
            groups = config_oper.get(SystemConfigKey.BestVersionFilterRuleGroups)
        else:
            downloaded = set(_subscribe_state.get_downloaded_best_version_episodes(subscribe))
            target = set(_subscribe_state.get_best_version_target_episodes(subscribe))
            if candidate_episodes is not None:
                ep_set = set(candidate_episodes) if candidate_episodes else target
                is_upgrade_only = bool(ep_set and ep_set.issubset(downloaded))
            else:
                is_upgrade_only = bool(target and target.issubset(downloaded))
            key = (
                SystemConfigKey.BestVersionFilterRuleGroups
                if is_upgrade_only
                else SystemConfigKey.SubscribeFilterRuleGroups
            )
            groups = config_oper.get(key)
        if default_empty_list:
            return groups or []
        return groups

    def _filter_torrents_for_subscribe(
        self,
        *,
        rule_groups: Optional[list],
        torrent_list: List[TorrentInfo],
        mediainfo: MediaInfo,
        custom_words: Optional[List[str]] = None,
    ) -> Optional[List[TorrentInfo]]:
        """调用规则组过滤并透传订阅自定义识别词，兼容未声明 custom_words 的测试替身。"""
        filter_kwargs: Dict[str, Any] = {
            "rule_groups": rule_groups,
            "torrent_list": torrent_list,
            "mediainfo": mediainfo,
        }
        if custom_words:
            filter_kwargs["custom_words"] = custom_words
        try:
            return self.filter_torrents(**filter_kwargs)
        except TypeError as err:
            if "custom_words" not in str(err) or "custom_words" not in filter_kwargs:
                raise
            filter_kwargs.pop("custom_words", None)
            return self.filter_torrents(**filter_kwargs)

    @staticmethod
    def _needs_split_best_version_rule_groups(
        subscribe: Subscribe,
        systemconfig: Optional[SystemConfigOper] = None,
    ) -> bool:
        """判断分集洗版订阅是否同时存在未下载新集与已下载升级集且两套全局规则组不同。"""
        if (
            subscribe.filter_groups
            or subscribe.type != MediaType.TV.value
            or not _subscribe_state.is_best_version_enabled(subscribe)
            or _subscribe_state.is_full_best_version_enabled(subscribe)
        ):
            return False
        downloaded = set(_subscribe_state.get_downloaded_best_version_episodes(subscribe))
        target = set(_subscribe_state.get_best_version_target_episodes(subscribe))
        if not downloaded or not target or target.issubset(downloaded):
            return False
        config_oper = systemconfig or SystemConfigOper()
        normal_groups = config_oper.get(SystemConfigKey.SubscribeFilterRuleGroups) or []
        best_groups = config_oper.get(SystemConfigKey.BestVersionFilterRuleGroups) or []
        return normal_groups != best_groups

    def _evaluate_best_version_priority_if_needed(
        self,
        subscribe: Subscribe,
        torrent_info: TorrentInfo,
        torrent_mediainfo: MediaInfo,
        *,
        used_rule_groups: Optional[list],
        systemconfig: Optional[SystemConfigOper] = None,
        custom_words: Optional[List[str]] = None,
    ) -> None:
        """
        TV 分集洗版首次下载复用普通规则组时，独立使用洗版规则组重评洗版优先级。

        避免普通规则组首档 pri_order=100 混入洗版刻度锁死 episode_priority 导致永不再洗；
        未命中洗版规则组时记为 0，命中时按洗版规则组真实优先级记分。
        """
        if (
            subscribe.filter_groups
            or subscribe.type != MediaType.TV.value
            or not _subscribe_state.is_best_version_enabled(subscribe)
            or _subscribe_state.is_full_best_version_enabled(subscribe)
        ):
            return
        config_oper = systemconfig or SystemConfigOper()
        best_groups = config_oper.get(SystemConfigKey.BestVersionFilterRuleGroups) or []
        if not best_groups:
            return
        normal_groups = config_oper.get(SystemConfigKey.SubscribeFilterRuleGroups) or []
        if best_groups == normal_groups:
            return
        if (used_rule_groups or []) == best_groups:
            return
        probe_torrent = copy.copy(torrent_info)
        best_filtered = self._filter_torrents_for_subscribe(
            rule_groups=best_groups,
            torrent_list=[probe_torrent],
            mediainfo=torrent_mediainfo,
            custom_words=custom_words,
        )
        if best_filtered is None:
            return
        if best_filtered:
            torrent_info.pri_order = getattr(best_filtered[0], "pri_order", 0)
        else:
            torrent_info.pri_order = 0

    def _check_best_version_tv_scope(
        self,
        subscribe: Subscribe,
        torrent_meta: MetaBase,
        torrent_info: TorrentInfo,
        *,
        log_debug: bool = False,
    ) -> bool:
        """校验电视剧洗版候选是否满足全集洗版与待洗版集数范围约束。"""
        log_fn = logger.debug if log_debug else logger.info
        if not self.__is_full_season_best_version_resource(meta=torrent_meta, subscribe=subscribe):
            log_fn(f"{subscribe.name} 正在全集洗版，{torrent_info.title} 不是全集资源")
            return False
        if not self._is_episode_range_covered(meta=torrent_meta, subscribe=subscribe):
            log_fn(f"{subscribe.name} 正在洗版，{torrent_info.title} 不符合订阅集数范围")
            return False
        return True

    def _check_best_version_priority(
        self,
        subscribe: Subscribe,
        context: Context,
        torrent_info: TorrentInfo,
        media_type: MediaType,
    ) -> bool:
        """校验洗版候选是否满足当前模式（电视剧全集/分集或电影）的优先级升级条件。"""
        if media_type == MediaType.TV:
            if not self.__prepare_best_version_tv_candidate(
                subscribe=subscribe,
                context=context,
                priority=torrent_info.pri_order,
            ):
                logger.info(
                    f"{subscribe.name} 正在洗版，{torrent_info.title} "
                    f"优先级未达到当前模式的升级条件"
                )
                return False
            return True
        if (
            subscribe.current_priority is not None
            and torrent_info.pri_order is not None
            and torrent_info.pri_order <= subscribe.current_priority
        ):
            logger.info(
                f"{subscribe.name} 正在洗版，{torrent_info.title} 优先级低于或等于已下载优先级"
            )
            return False
        return True

    @staticmethod
    def _apply_subscribe_custom_attrs(
        subscribe: Subscribe,
        context: Context,
        *,
        copy_media: bool = False,
    ) -> None:
        """将订阅自定义媒体类别与剧集组附加到候选上下文的 media_info 上。"""
        if not (subscribe.media_category or subscribe.episode_group):
            return
        torrent_mediainfo = context.media_info
        if copy_media:
            torrent_mediainfo = copy.copy(torrent_mediainfo)
            context.media_info = torrent_mediainfo
        if subscribe.media_category:
            torrent_mediainfo.category = subscribe.media_category
        if subscribe.episode_group:
            torrent_mediainfo.episode_group = subscribe.episode_group

    @staticmethod
    def _filter_contexts_by_version_rule(
        subscribe: Subscribe,
        contexts: List[Context],
    ) -> Tuple[Optional[str], List[Context]]:
        """按多版本规则筛选候选上下文并标记 version_rule_id。"""
        version_rule_id = getattr(subscribe, "_version_rule_id", None)
        if not version_rule_id:
            return None, contexts
        rule = getattr(subscribe, "_version_rule", {})
        filtered = [ctx for ctx in contexts if match_version_rule(ctx, rule)]
        for ctx in filtered:
            ctx.version_rule_id = version_rule_id
        return version_rule_id, filtered

    def _handle_existing_media_satisfied(
        self,
        *,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        meta: MetaBase,
        no_exists: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
        archived_subscribe_ids: set,
        with_decision_summary: bool = False,
    ) -> None:
        """当媒体库或下载事实已满足目标范围时，更新决策摘要与多版本完成归档。"""
        if with_decision_summary:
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
        elif with_decision_summary:
            self.__apply_subscribe_update(
                subscribe, {"decision_summary": subscribe.decision_summary}
            )

    @staticmethod
    def _build_variant_search_no_exists(
        subscribe: Subscribe,
        mediakey: Union[int, str],
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]],
    ) -> Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """
        为开启「包含衍生内容」的剧集订阅构造搜索阶段使用的季范围。

        保持原始正片 ``no_exists`` 不变，仅把传给 ``SearchChain`` 的缺失集列表放宽为整季，
        避免媒体库已有正片集号（如 S04E01~E18）在搜索阶段把同集号的加更/特辑/先导/彩蛋提前过滤掉。
        """
        if not _subscribe_state.subscription_uses_variant_companion_track(subscribe):
            return no_exists
        if subscribe.season is not None:
            return {
                mediakey: {
                    subscribe.season: schemas.NotExistMediaInfo(
                        season=subscribe.season,
                        episodes=[],
                        total_episode=0,
                        start_episode=0,
                    )
                }
            }
        if not no_exists:
            return no_exists
        widened = copy.deepcopy(no_exists)
        seasons = widened.get(mediakey)
        if isinstance(seasons, dict):
            for season_info in seasons.values():
                if season_info is not None:
                    season_info.episodes = []
        return widened

    @staticmethod
    def _filter_main_downloads(
        subscribe: Subscribe,
        downloads: Optional[List[Context]],
    ) -> List[Context]:
        """双通道模式下剥离衍生伴随轨下载，确保仅正片驱动 note、lack_episode、回填与完成归档。"""
        if not downloads:
            return []
        if not _subscribe_state.subscription_uses_variant_companion_track(subscribe):
            return list(downloads)
        return [
            ctx
            for ctx in downloads
            if not getattr(ctx, "_is_variant_companion", False)
            and not _subscribe_state.is_variant_companion_context(subscribe, ctx)
        ]

    @staticmethod
    def _collect_existing_variant_keys(
        subscribe: Subscribe,
        mediainfo: Optional[MediaInfo] = None,
        *,
        version_rule_id: Optional[str] = None,
    ) -> set[Tuple[int, int, str]]:
        """
        收集当前订阅已下载或媒体库已入库的衍生内容槽位 ``{(season, episode, normalized_variant)}``。

        分层去重策略：
        1. 本订阅下载历史（绑定 ``subscribe.id``，确保定时刷新永不重下，同时新建/换分辨率重建订阅不受旧订阅历史阻挡）；
        2. 当未跳过媒体库检测时，结合同 TMDB ID 且本地目标文件仍存在的成功整理历史防重下（删除文件或强制搜索后允许重拉）。
        """
        seen_keys: set[Tuple[int, int, str]] = set()
        target_season = subscribe.season
        # 1. 本订阅下载历史去重
        if getattr(subscribe, "id", None):
            try:
                histories = DownloadHistoryOper().list_by_subscribe(subscribe.id) or []
                filtered = _subscribe_state.filter_subscribe_download_histories(histories, subscribe)
                if version_rule_id:
                    version_scoped = [
                        item for item in filtered
                        if getattr(item, "version_rule_id", None) in (None, "", version_rule_id)
                    ]
                else:
                    version_scoped = filtered
                seen_keys.update(
                    _subscribe_state.parse_history_variant_keys(
                        version_scoped,
                        target_season=target_season,
                    )
                )
            except Exception as err:
                logger.warning(f"订阅 {subscribe.name} 查询衍生下载历史失败，跳过历史去重：{err}")

        # 2. 媒体库已入库衍生整理历史去重（skip_library_check=1 或强制搜索时跳过）
        tmdbid = getattr(mediainfo, "tmdb_id", None) or getattr(subscribe, "tmdbid", None)
        if not getattr(subscribe, "skip_library_check", 0) and tmdbid:
            try:
                season_text = f"S{int(target_season):02d}" if target_season is not None else None
                transfer_histories = TransferHistoryOper().get_by(
                    mtype=subscribe.type,
                    tmdbid=tmdbid,
                    season=season_text,
                ) or []
                seen_keys.update(
                    _subscribe_state.parse_history_variant_keys(
                        transfer_histories,
                        target_season=target_season,
                        check_local_dest_exists=True,
                    )
                )
            except Exception as err:
                logger.warning(f"订阅 {subscribe.name} 查询衍生整理历史失败，跳过整理历史去重：{err}")

        return seen_keys

    def _download_variant_companions(
        self,
        *,
        subscribe: Subscribe,
        contexts: List[Context],
        mediainfo: Optional[MediaInfo] = None,
        username: Optional[str] = None,
        save_path: Optional[str] = None,
        downloader: Optional[str] = None,
        source: Optional[str] = None,
        version_rule_id: Optional[str] = None,
        version_settings: Optional[dict] = None,
    ) -> List[Context]:
        """
        衍生伴随轨下载器：按 ``(season, episode, normalized_variant)`` 二维分桶选优并独立去重。

        - 同集号的正片与各类衍生（Plus / Special / Live / Pilot / Egg / Pure 等）互不抢槽；
        - 同一 ``(season, episode, normalized_variant)`` 仅下载优先级与做种数最优的一份；
        - 不扣减正片 ``no_exists``，不受正片 ``total_episode`` 上限截断（兼容纯享一期多段超长编号）。
        """
        if not contexts:
            return []
        seen_keys = self._collect_existing_variant_keys(
            subscribe,
            mediainfo=mediainfo or getattr(contexts[0], "media_info", None),
            version_rule_id=version_rule_id,
        )
        start_episode = getattr(subscribe, "start_episode", None)
        if isinstance(start_episode, bool):
            start_episode = None
        try:
            start_episode = int(start_episode) if start_episode is not None else None
        except (TypeError, ValueError):
            start_episode = None

        def _extract_ep_list(meta_obj: Any) -> List[int]:
            return sorted({
                int(ep)
                for ep in (getattr(meta_obj, "episode_list", None) or [])
                if not isinstance(ep, bool) and str(ep).isdigit()
            })

        def _sort_key(ctx: Context) -> Tuple[int, int, int, int, float]:
            meta = getattr(ctx, "meta_info", None)
            torrent = getattr(ctx, "torrent_info", None)
            pri = getattr(torrent, "pri_order", None)
            seeders = getattr(torrent, "seeders", None)
            size = getattr(torrent, "size", None)
            ep_count = len(_extract_ep_list(meta))
            # 同优先级下：整季衍生合集包（ep_count == 0）优先于多期/单期衍生，避免双倍下载
            is_season_pack = 1 if ep_count == 0 else 0
            return (
                int(pri) if isinstance(pri, (int, float)) else 0,
                is_season_pack,
                ep_count,
                int(seeders) if isinstance(seeders, (int, float)) else 0,
                float(size) if isinstance(size, (int, float)) else 0.0,
            )

        sorted_contexts = sorted(contexts, key=_sort_key, reverse=True)
        download_chain = DownloadChain()
        effective_version_settings = version_settings or subscribe.to_dict()
        downloaded: List[Context] = []
        round_single_variants: set[Tuple[int, str]] = set()

        for context in sorted_contexts:
            if global_vars.is_system_stopped:
                break
            meta = getattr(context, "meta_info", None)
            torrent = getattr(context, "torrent_info", None)
            if meta is None or torrent is None:
                continue
            raw_variant = _subscribe_state.resolve_context_content_variant(meta, torrent)
            norm_variant = normalize_content_variant_key(raw_variant)
            if not norm_variant:
                continue

            season_list = list(getattr(meta, "season_list", None) or [])
            if len(season_list) > 1:
                continue
            cand_season = (
                season_list[0]
                if len(season_list) == 1
                else (subscribe.season if subscribe.season is not None else 1)
            )
            if subscribe.season is not None and cand_season != subscribe.season:
                continue

            ep_list = _extract_ep_list(meta)
            if (
                start_episode is not None
                and start_episode > 1
                and norm_variant != "pilot"
                and ep_list
                and max(ep_list) < start_episode
            ):
                continue

            season_pack_key = (cand_season, -1, norm_variant)
            slot_keys = (
                [(cand_season, ep, norm_variant) for ep in ep_list]
                if ep_list
                else [season_pack_key]
            )
            if (
                season_pack_key in seen_keys
                or all(key in seen_keys for key in slot_keys)
                or (not ep_list and (cand_season, norm_variant) in round_single_variants)
            ):
                logger.debug(
                    f"订阅 {subscribe.name} 衍生伴随轨（{raw_variant}）槽位已覆盖，跳过：{torrent.title}"
                )
                continue

            logger.info(
                f"订阅 {subscribe.name} 衍生伴随轨（{raw_variant}）开始下载：{torrent.title}"
            )
            download_id = download_chain.download_single(
                context,
                save_path=save_path,
                username=username,
                downloader=downloader,
                source=source,
                custom_words=subscribe.custom_words,
                subscribe_id=subscribe.id,
                version_rule_id=version_rule_id,
                version_settings=effective_version_settings,
            )
            if download_id:
                logger.info(
                    f"订阅 {subscribe.name} 衍生伴随轨（{raw_variant}）添加下载成功：{torrent.title}"
                )
                context._is_variant_companion = True
                seen_keys.update(slot_keys)
                if ep_list:
                    round_single_variants.add((cand_season, norm_variant))
                downloaded.append(context)

        return downloaded

    def _download_for_subscribe(
        self,
        *,
        subscribe: Subscribe,
        contexts: List[Context],
        no_exists: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
        mediakey: Union[int, str],
        version_rule_id: Optional[str],
        mediainfo: Optional[MediaInfo] = None,
    ) -> Tuple[List[Context], Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]]:
        """按订阅与版本视图配置统一触发批量下载；开启包含衍生时拆分为正片主轨与衍生伴随轨双通道。"""
        version_settings = (
            merge_subscribe_version_settings(
                subscribe, getattr(subscribe, "_version_rule", {})
            )
            if version_rule_id
            else None
        )
        source = self.get_subscribe_source_keyword(subscribe)
        if not _subscribe_state.subscription_uses_variant_companion_track(subscribe):
            return self.__download_best_version_with_full_pack_first(
                contexts=contexts,
                no_exists=no_exists,
                subscribe=subscribe,
                mediakey=mediakey,
                username=subscribe.username,
                save_path=subscribe.save_path,
                downloader=subscribe.downloader,
                source=source,
                version_rule_id=version_rule_id,
                version_settings=version_settings,
            )

        main_contexts: List[Context] = []
        variant_contexts: List[Context] = []
        for ctx in contexts:
            if _subscribe_state.is_variant_companion_context(subscribe, ctx):
                variant_contexts.append(ctx)
            else:
                main_contexts.append(ctx)

        if main_contexts and no_exists:
            main_downloads, lefts = self.__download_best_version_with_full_pack_first(
                contexts=main_contexts,
                no_exists=no_exists,
                subscribe=subscribe,
                mediakey=mediakey,
                username=subscribe.username,
                save_path=subscribe.save_path,
                downloader=subscribe.downloader,
                source=source,
                version_rule_id=version_rule_id,
                version_settings=version_settings,
            )
        else:
            main_downloads = []
            lefts = copy.deepcopy(no_exists or {})

        variant_downloads = self._download_variant_companions(
            subscribe=subscribe,
            contexts=variant_contexts,
            mediainfo=mediainfo,
            username=subscribe.username,
            save_path=subscribe.save_path,
            downloader=subscribe.downloader,
            source=source,
            version_rule_id=version_rule_id,
            version_settings=version_settings,
        )
        return [*main_downloads, *variant_downloads], lefts

    def _finalize_download_outcome(
        self,
        *,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        meta: MetaBase,
        downloads: List[Context],
        lefts: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]],
        version_rule_id: Optional[str],
        archived_subscribe_ids: set,
        subscribeoper: Optional[SubscribeOper] = None,
    ) -> None:
        """下载结束后按多版本或 legacy 模式统一落库事实并执行归档判断。"""
        if version_rule_id:
            parent_subscribe = getattr(subscribe, "_version_parent")
            self.__record_version_download_facts(
                parent_subscribe, mediainfo, downloads, no_exists=lefts, runtime_view=subscribe,
            )
            if self.__finish_subscribe(parent_subscribe, mediainfo, meta):
                archived_subscribe_ids.add(parent_subscribe.id)
            return
        oper = subscribeoper or SubscribeOper()
        latest_subscribe = oper.get(subscribe.id)
        if latest_subscribe:
            self.finish_subscribe_or_not(
                subscribe=latest_subscribe,
                meta=meta,
                mediainfo=mediainfo,
                downloads=downloads,
                lefts=lefts,
            )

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

    def __reload_subscribe_after_sleep(
        self,
        subscribe: Subscribe,
        states: List[str],
        force_search: bool,
    ) -> Optional[Subscribe]:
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
            rule = next(
                (
                    item
                    for item in expand_subscribe_version_rules(latest)
                    if str(item.get("id")) == str(version_rule_id)
                ),
                None,
            )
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
        state: Optional[str] = "N",
        manual: Optional[bool] = False,
        force_search: Optional[bool] = False,
        progress_callback: Optional[Callable[..., None]] = None,
    ) -> None:
        """
        订阅搜索。

        :param sid: 订阅 ID，有值时只处理该订阅
        :param state: 订阅状态 N:新建, R:订阅中, P:待定, S:暂停
        :param manual: 是否手动搜索
        :param force_search: 本次搜索忽略媒体库已有内容，但不修改订阅配置
        :param progress_callback: 定时服务进度更新回调
        """
        lock_acquired = False
        outer_log_token = _snapshot_log_context()
        try:
            if lock_acquired := self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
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
                if subscribe and getattr(subscribe, "state", None) == "S":
                    logger.info(f"订阅 {subscribe.name}（ID={subscribe.id}）已暂停，跳过搜索")
                    subscribes = []
                else:
                    subscribes = [subscribe] if subscribe else []
            else:
                subscribes = [
                    sub
                    for sub in (subscribeoper.list(self.get_states_for_search(state)) or [])
                    if getattr(sub, "state", None) != "S"
                ]
            subscribes = expand_subscribe_runtime_views(subscribes)
            archived_subscribe_ids = set()
            if force_search:
                for subscribe in subscribes:
                    subscribe._orig_skip_library_check = subscribe.skip_library_check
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
                for index, subscribe in _iter_subscribes_with_log_context(subscribes):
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
                    search_completed = False
                    # 自动搜索时校验当前时间减订阅创建时间是否大于 1 分钟，留出编辑订阅时间
                    if not manual and not force_search and subscribe.date:
                        try:
                            now = datetime.now()
                            subscribe_time = datetime.strptime(str(subscribe.date), "%Y-%m-%d %H:%M:%S")
                            if (now - subscribe_time).total_seconds() < 60:
                                logger.debug(f"订阅标题：{subscribe.name} 新增小于1分钟，暂不搜索...")
                                continue
                        except (TypeError, ValueError) as err:
                            logger.warning(
                                f"订阅 {subscribe.name} 创建时间格式无效（{subscribe.date}），忽略冷静期判断：{err}"
                            )
                    # 定时全量巡检随机休眠 1-5 分钟规避站点风控；手动搜索不再随机休眠
                    if not manual and not sid and state in ["R", "P"]:
                        sleep_time = random.randint(60, 300)
                        logger.info(f"订阅搜索随机休眠 {sleep_time} 秒 ...")
                        if progress_callback:
                            progress_callback(text=f"订阅搜索随机休眠 {sleep_time} 秒后继续 ...")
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
                        logger.info(f"开始搜索订阅，标题：{subscribe.name} ...")
                        try:
                            meta = build_subscribe_meta(subscribe)
                        except ValueError:
                            logger.error(f"订阅 {subscribe.name} 类型错误：{subscribe.type}")
                            continue
                        mediainfo: MediaInfo = self.recognize_media(
                            meta=meta,
                            mtype=meta.type,
                            **_subscribe_recognize_kwargs(subscribe),
                            episode_group=subscribe.episode_group,
                            cache=False,
                        )
                        if not mediainfo:
                            logger.warn(
                                f"未识别到媒体信息，标题：{subscribe.name}，tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}"
                            )
                            continue

                        variant_companion_active = _subscribe_state.subscription_uses_variant_companion_track(
                            subscribe
                        )
                        try:
                            check_kwargs: Dict[str, Any] = {
                                "subscribe": subscribe,
                                "meta": meta,
                                "mediainfo": mediainfo,
                                "mediakey": mediakey,
                            }
                            if variant_companion_active:
                                check_kwargs["defer_finish_for_variants"] = True
                            exist_flag, no_exists = self.check_and_handle_existing_media(**check_kwargs)
                        except MediaServerQueryError as err:
                            logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮跳过搜索：{err}")
                            continue
                        if meta.type == MediaType.TV and not exist_flag and not no_exists:
                            logger.warning(f"订阅 {subscribe.name} 缺集查询失败，保留原进度")
                            continue
                        search_attempted = True
                        main_already_satisfied = False
                        if exist_flag:
                            if variant_companion_active:
                                # 正片已全齐但开启包含衍生：先执行本轮衍生补齐，再结算归档
                                main_already_satisfied = True
                                no_exists = {}
                            else:
                                self._handle_existing_media_satisfied(
                                    subscribe=subscribe,
                                    mediainfo=mediainfo,
                                    meta=meta,
                                    no_exists=no_exists,
                                    archived_subscribe_ids=archived_subscribe_ids,
                                    with_decision_summary=True,
                                )
                                search_completed = True
                                continue

                        sites = self.get_sub_sites(subscribe)
                        systemconfig = SystemConfigOper()
                        split_best_groups = self._needs_split_best_version_rule_groups(
                            subscribe, systemconfig=systemconfig
                        )
                        default_rule_groups = (
                            []
                            if split_best_groups
                            else self._resolve_filter_rule_groups(
                                subscribe,
                                systemconfig=systemconfig,
                                default_empty_list=True,
                            )
                        )
                        companion_rule_groups = (
                            self._resolve_filter_rule_groups(
                                subscribe,
                                systemconfig=systemconfig,
                                default_empty_list=True,
                                is_companion_variant=True,
                            )
                            if variant_companion_active
                            else default_rule_groups
                        )
                        split_candidate_rule_groups = split_best_groups or (
                            variant_companion_active and default_rule_groups != companion_rule_groups
                        )
                        rule_groups = [] if split_candidate_rule_groups else default_rule_groups
                        search_no_exists = self._build_variant_search_no_exists(
                            subscribe, mediakey, no_exists
                        )
                        contexts = SearchChain().process(
                            mediainfo=mediainfo,
                            keyword=subscribe.keyword,
                            no_exists=search_no_exists,
                            sites=sites,
                            rule_groups=rule_groups,
                            area="imdbid" if subscribe.search_imdbid else "title",
                            custom_words=custom_word_list,
                            filter_params=self.get_params(subscribe),
                        )
                        searched_count = len(contexts or [])
                        if not contexts:
                            if main_already_satisfied:
                                self._handle_existing_media_satisfied(
                                    subscribe=subscribe,
                                    mediainfo=mediainfo,
                                    meta=meta,
                                    no_exists=no_exists,
                                    archived_subscribe_ids=archived_subscribe_ids,
                                    with_decision_summary=True,
                                )
                                if not getattr(subscribe, "_version_rule_id", None) and not getattr(subscribe, "_force_search", False):
                                    self.finish_subscribe_or_not(
                                        subscribe=subscribe, meta=meta, mediainfo=mediainfo, force=True,
                                    )
                                search_completed = True
                                continue
                            subscribe.decision_summary = build_subscribe_decision_summary(
                                subscribe, result="no_results", searched=0, reason="搜索源未返回资源",
                            )
                            logger.warn(f"订阅 {subscribe.keyword or subscribe.name} 未搜索到资源")
                            version_rule_id = getattr(subscribe, "_version_rule_id", None)
                            if version_rule_id:
                                parent_subscribe = getattr(subscribe, "_version_parent")
                                self.__persist_version_progress(
                                    parent_subscribe, version_rule_id, subscribe, no_exists=no_exists,
                                )
                            else:
                                self.__apply_subscribe_update(
                                    subscribe, {"decision_summary": subscribe.decision_summary}
                                )
                                if not getattr(subscribe, "_force_search", False):
                                    self.finish_subscribe_or_not(
                                        subscribe=subscribe, meta=meta, mediainfo=mediainfo, lefts=no_exists,
                                    )
                            search_completed = True
                            continue

                        matched_contexts = []
                        try:
                            for context in contexts:
                                if global_vars.is_system_stopped:
                                    break
                                torrent_meta = context.meta_info
                                torrent_info = context.torrent_info
                                torrent_mediainfo = context.media_info
                                candidate_variant = _subscribe_state.resolve_context_content_variant(
                                    torrent_meta, torrent_info
                                )
                                if candidate_variant and not _subscribe_state.subscription_allows_content_variant(
                                    subscribe,
                                    content_variant=candidate_variant,
                                    source_title=getattr(torrent_info, "title", None)
                                    or getattr(torrent_meta, "org_string", None)
                                    or "",
                                    subtitle=getattr(torrent_info, "description", None)
                                    or getattr(torrent_meta, "subtitle", None)
                                    or "",
                                ):
                                    skip_reason = _subscribe_state.describe_variant_skip_reason(subscribe)
                                    logger.info(
                                        f"订阅 {subscribe.name} {skip_reason}，跳过内容变体（{candidate_variant}）资源："
                                        f"{getattr(torrent_info, 'title', '')}"
                                    )
                                    continue
                                is_companion_variant = _subscribe_state.is_variant_companion_context(
                                    subscribe, context
                                )
                                effective_groups = rule_groups
                                if split_candidate_rule_groups:
                                    candidate_groups = self._resolve_filter_rule_groups(
                                        subscribe,
                                        systemconfig=systemconfig,
                                        default_empty_list=True,
                                        candidate_episodes=list(torrent_meta.episode_list or []),
                                        is_companion_variant=is_companion_variant,
                                    )
                                    effective_groups = candidate_groups
                                    filtered_torrents = self._filter_torrents_for_subscribe(
                                        rule_groups=candidate_groups,
                                        torrent_list=[torrent_info],
                                        mediainfo=torrent_mediainfo,
                                        custom_words=custom_word_list,
                                    )
                                    if filtered_torrents is not None and not filtered_torrents:
                                        continue
                                    if filtered_torrents:
                                        torrent_info = filtered_torrents[0]
                                        context.torrent_info = torrent_info
                                if _subscribe_state.is_best_version_enabled(subscribe) and not is_companion_variant:
                                    if torrent_mediainfo.type == MediaType.TV and not self._check_best_version_tv_scope(
                                        subscribe, torrent_meta, torrent_info, log_debug=False,
                                    ):
                                        continue
                                    self._evaluate_best_version_priority_if_needed(
                                        subscribe,
                                        torrent_info,
                                        torrent_mediainfo,
                                        used_rule_groups=effective_groups,
                                        systemconfig=systemconfig,
                                        custom_words=custom_word_list,
                                    )
                                    if not self._check_best_version_priority(
                                        subscribe, context, torrent_info, torrent_mediainfo.type,
                                    ):
                                        continue
                                self._apply_subscribe_custom_attrs(subscribe, context, copy_media=False)
                                matched_contexts.append(context)
                        finally:
                            contexts.clear()
                            del contexts

                        version_rule_id, matched_contexts = self._filter_contexts_by_version_rule(
                            subscribe, matched_contexts
                        )
                        if not matched_contexts:
                            if main_already_satisfied:
                                self._handle_existing_media_satisfied(
                                    subscribe=subscribe,
                                    mediainfo=mediainfo,
                                    meta=meta,
                                    no_exists=no_exists,
                                    archived_subscribe_ids=archived_subscribe_ids,
                                    with_decision_summary=True,
                                )
                                if not version_rule_id and not getattr(subscribe, "_force_search", False):
                                    self.finish_subscribe_or_not(
                                        subscribe=subscribe, meta=meta, mediainfo=mediainfo, force=True,
                                    )
                                search_completed = True
                                continue
                            subscribe.decision_summary = build_subscribe_decision_summary(
                                subscribe,
                                result="filtered",
                                searched=searched_count,
                                reason="资源未通过订阅范围或优先级条件",
                            )
                            logger.warn(f"订阅 {subscribe.name} 没有符合过滤条件的资源")
                            if version_rule_id:
                                parent_subscribe = getattr(subscribe, "_version_parent")
                                self.__persist_version_progress(
                                    parent_subscribe, version_rule_id, subscribe, no_exists=no_exists,
                                )
                            else:
                                self.__apply_subscribe_update(
                                    subscribe, {"decision_summary": subscribe.decision_summary}
                                )
                                if not getattr(subscribe, "_force_search", False):
                                    self.finish_subscribe_or_not(
                                        subscribe=subscribe, meta=meta, mediainfo=mediainfo, lefts=no_exists,
                                    )
                            search_completed = True
                            continue

                        matched_count = len(matched_contexts)
                        downloads, lefts = self._download_for_subscribe(
                            subscribe=subscribe,
                            contexts=matched_contexts,
                            no_exists=no_exists,
                            mediakey=mediakey,
                            version_rule_id=version_rule_id,
                            mediainfo=mediainfo,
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
                            self.__apply_subscribe_update(
                                subscribe, {"decision_summary": subscribe.decision_summary}
                            )

                        self._finalize_download_outcome(
                            subscribe=subscribe,
                            mediainfo=mediainfo,
                            meta=meta,
                            downloads=downloads,
                            lefts=lefts,
                            version_rule_id=version_rule_id,
                            archived_subscribe_ids=archived_subscribe_ids,
                            subscribeoper=subscribeoper,
                        )
                        search_completed = True
                    except Exception as err:
                        logger.error(f"订阅 {subscribe.name} 搜索过程出现异常：{err}", exc_info=True)
                    finally:
                        parent = getattr(subscribe, "_version_parent", subscribe)
                        if (
                            search_completed
                            and search_attempted
                            and parent
                            and parent.state == "N"
                            and parent.id not in archived_subscribe_ids
                        ):
                            with self.subscribe_lock(parent.id) as sub_locked:
                                if sub_locked:
                                    latest_parent = self._reload_subscribe_for_write(subscribeoper, parent)
                                    if latest_parent is not None and latest_parent.state == "N":
                                        subscribeoper.update(parent.id, {"state": "R"})
                                        parent.state = "R"
                        if progress_callback:
                            progress_callback(
                                value=index / total_num * 100 if total_num else 100,
                                text=f"订阅搜索（{index}/{total_num}）处理完成",
                                data={"total": total_num, "finished": index},
                            )

                if manual:
                    if subscribes:
                        if sid:
                            self.messagehelper.put(f"{subscribes[0].name} 搜索完成！", title="订阅搜索", role="system")
                        else:
                            self.messagehelper.put("所有订阅搜索完成！", title="订阅搜索", role="system")
                    else:
                        self.messagehelper.put("没有找到订阅！", title="订阅搜索", role="system")
                if progress_callback:
                    progress_callback(value=100, text="订阅搜索完成")
            finally:
                subscribes.clear()
                del subscribes
        finally:
            _restore_log_context(outer_log_token)
            if lock_acquired:
                self._rlock.release()
                logger.debug(f"search Lock released at {datetime.now()}")

    @staticmethod
    def __update_movie_download_priority(
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        downloads: Optional[List[Context]],
    ):
        """记录电影本轮下载资源优先级，用作后续电影洗版的起始质量状态。"""
        if not downloads:
            return
        priorities = [
            item.torrent_info.pri_order
            for item in downloads
            if getattr(getattr(item, "torrent_info", None), "pri_order", None) is not None
        ]
        if not priorities:
            return
        priority = max(priorities)
        now = datetime.now().strftime("%Y-%m-%d %H:%M:%S")

        if subscribe.type != MediaType.MOVIE.value:
            return

        subscribeoper = SubscribeOper()
        with SubscribeChain.subscribe_lock(subscribe.id) as locked:
            if not locked:
                logger.warning(f"订阅 {subscribe.id} 更新电影下载优先级获取锁超时，跳过")
                return
            latest = SubscribeChain._reload_subscribe_for_write(subscribeoper, subscribe)
            if latest is None:
                return
            if latest.current_priority is not None and priority < latest.current_priority:
                return
            subscribeoper.update(
                subscribe.id,
                {"current_priority": priority, "last_update": now},
            )
        subscribe.current_priority = priority
        subscribe.last_update = now
        if subscribe.best_version and priority != 100:
            logger.info(f"{mediainfo.title_year} 正在洗版，更新资源优先级为 {priority}")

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
        subscribeoper = SubscribeOper()
        with SubscribeChain.subscribe_lock(subscribe.id) as locked:
            if not locked:
                logger.warning(f"订阅 {subscribe.id} 下载回填获取写锁超时，跳过")
                return
            latest = SubscribeChain._reload_subscribe_for_write(subscribeoper, subscribe)
            if latest is None:
                return
            effective_update = {
                key: value
                for key, value in update.items()
                if not getattr(latest, key, None)
            }
            if not effective_update:
                return
            subscribeoper.update(latest.id, effective_update)
        for key, value in effective_update.items():
            setattr(subscribe, key, value)
        logger.info(f"订阅 {subscribe.name} 已根据下载资源回填：{effective_update}")

    def finish_subscribe_or_not(
        self,
        subscribe: Subscribe,
        meta: MetaBase,
        mediainfo: MediaInfo,
        downloads: List[Context] = None,
        lefts: Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]] = None,
        force: Optional[bool] = False,
    ):
        """判断是否应完成订阅。"""
        media_keys = _subscribe_media_keys(subscribe)
        no_lefts = not lefts or not any(lefts.get(media_key) for media_key in media_keys)
        main_downloads = self._filter_main_downloads(subscribe, downloads)
        if subscribe.version_rules:
            self.__record_version_download_facts(subscribe, mediainfo, main_downloads, no_exists=lefts)
            if force or all(
                bool((subscribe.version_progress or {}).get(str(rule.get("id")), {}).get("completed"))
                for rule in expand_subscribe_version_rules(subscribe)
            ):
                self.__finish_subscribe(subscribe=subscribe, meta=meta, mediainfo=mediainfo)
            return
        if main_downloads and meta.type == MediaType.TV:
            self.__record_subscribe_download_facts(subscribe=subscribe, mediainfo=mediainfo, downloads=main_downloads)
            if not _subscribe_state.is_best_version_enabled(subscribe):
                self.__backfill_subscribe_from_download(subscribe=subscribe, download=main_downloads[0])
        elif main_downloads:
            self.__update_subscribe_note(subscribe=subscribe, downloads=main_downloads)
        if main_downloads and meta.type == MediaType.MOVIE:
            self.__update_movie_download_priority(
                subscribe=subscribe,
                mediainfo=mediainfo,
                downloads=main_downloads,
            )
        if not _subscribe_state.is_best_version_enabled(subscribe):
            if meta.type == MediaType.TV and not getattr(subscribe, "_force_search", False):
                self.__refresh_subscribe_progress_with_no_exists(
                    no_exists=lefts,
                    subscribe=subscribe,
                    touch_last_update=bool(downloads),
                    scene="download",
                )
            if (no_lefts and meta.type == MediaType.TV) or (main_downloads and meta.type == MediaType.MOVIE) or force:
                self.__finish_subscribe(subscribe=subscribe, meta=meta, mediainfo=mediainfo)
            else:
                logger.info(f"{mediainfo.title_year} 未下载完整，继续订阅 ...")
            return

        if meta.type == MediaType.TV:
            self.__refresh_subscribe_progress_with_no_exists(
                no_exists=lefts,
                subscribe=subscribe,
                touch_last_update=bool(downloads),
                scene="download",
            )
        if self.__is_best_version_complete(subscribe):
            self.__finish_subscribe(subscribe=subscribe, meta=meta, mediainfo=mediainfo)
        elif not main_downloads:
            logger.info(f"{mediainfo.title_year} 继续洗版 ...")

    def refresh(self, progress_callback: Optional[Callable[..., None]] = None) -> None:
        """
        订阅刷新。

        :param progress_callback: 定时服务进度更新回调
        """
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
            if progress_callback:
                progress_callback(value=(value or 0) * 0.6, text=text, data=data)

        def _update_match_progress(
            value: Optional[float] = None,
            text: Optional[str] = None,
            data: Optional[dict] = None,
        ) -> None:
            if progress_callback:
                progress_callback(value=60 + (value or 0) * 0.4, text=text, data=data)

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
        """获取订阅中涉及的站点清单。"""
        default_sites = SystemConfigOper().get(SystemConfigKey.RssSites) or []
        if not subscribe.sites:
            return default_sites
        if not default_sites:
            return subscribe.sites or []
        user_sites = subscribe.sites
        intersection_sites = [site for site in user_sites if site in default_sites]
        if not intersection_sites:
            logger.warn(
                f"订阅 {subscribe.name} 选择的站点 {user_sites} 均不在全局订阅站点 {default_sites} 中，"
                f"已改用全局订阅站点，请在「设置-订阅-订阅站点」中勾选或重新编辑订阅站点"
            )
            return default_sites
        return intersection_sites

    def get_subscribed_sites(self) -> Optional[List[int]]:
        """
        获取订阅中涉及的所有站点清单（节约资源），完整纳入多版本启用的版本站点。

        :return: 返回 [] 代表所有站点命中，返回 None 代表没有订阅
        """
        ret_sites: List[int] = []
        subscribes = SubscribeOper().list()
        if not subscribes:
            return None
        need_all_sites = False
        has_active_targets = False
        active_states = set(self.get_states_for_search("R").split(","))
        for subscribe in subscribes:
            if subscribe.state not in active_states:
                continue
            targets = (
                [build_subscribe_version_view(subscribe, rule) for rule in expand_subscribe_version_rules(subscribe)]
                if subscribe.version_rules
                else [subscribe]
            )
            if not targets:
                continue
            has_active_targets = True
            for target in targets:
                sub_sites = self.get_sub_sites(target)
                if not sub_sites:
                    need_all_sites = True
                else:
                    ret_sites.extend(sub_sites)
        if not has_active_targets:
            return None
        if need_all_sites:
            return []
        if ret_sites:
            ret_sites = list(set(ret_sites))
        return ret_sites

    def match(
        self,
        torrents: Dict[str, List[Context]],
        progress_callback: Optional[Callable[..., None]] = None,
    ) -> None:
        """
        从缓存中匹配订阅，并自动下载。

        :param torrents: 按站点分组的资源上下文
        :param progress_callback: 订阅匹配进度更新回调
        """
        if not torrents:
            logger.warn("没有缓存资源，无法匹配订阅")
            if progress_callback:
                progress_callback(value=100, text="没有缓存资源，跳过订阅匹配")
            return

        if progress_callback:
            progress_callback(value=0, text="正在预处理订阅资源 ...")

        lock_acquired = False
        outer_log_token = _snapshot_log_context()
        try:
            if lock_acquired := self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
                logger.debug(f"match lock acquired at {datetime.now()}")
            else:
                logger.warn("match上锁超时，跳过本次订阅匹配")
                if progress_callback:
                    progress_callback(value=100, text="订阅处理繁忙，跳过本次订阅匹配")
                return

            subscribes = SubscribeOper().list(self.get_states_for_search("R"))
            subscribes = expand_subscribe_runtime_views(subscribes)
            candidate_torrents = _recognition_candidates(torrents, subscribes)

            def _needs_pre_recognize(ctx: Context) -> bool:
                media = getattr(ctx, "media_info", None)
                return (
                    not media or not resolve_media_identity(media=media)[1]
                ) and getattr(ctx, "media_recognize_fail_count", 0) < 3

            has_unrecognized = any(
                _needs_pre_recognize(ctx)
                for contexts in candidate_torrents.values()
                for ctx in contexts
            )

            processed_torrents: Dict[str, List[Context]] = {}
            if has_unrecognized:
                self._rlock.release()
                lock_acquired = False
                dirty_by_stype: Dict[str, Dict[str, List[Context]]] = {}
                try:
                    for domain, contexts in candidate_torrents.items():
                        if global_vars.is_system_stopped:
                            break
                        processed_torrents[domain] = []
                        for context in contexts:
                            if global_vars.is_system_stopped:
                                break
                            if _needs_pre_recognize(context):
                                torrent_info = getattr(context, "torrent_info", None)
                                if is_non_video_audio_torrent(
                                    title=getattr(torrent_info, "title", None),
                                    subtitle=getattr(torrent_info, "description", None),
                                    domain=domain,
                                    category=getattr(torrent_info, "category", None),
                                ):
                                    context.media_recognize_fail_count = 3
                                    cache_stype = _resolve_context_cache_stype(context)
                                    dirty_by_stype.setdefault(cache_stype, {}).setdefault(domain, []).append(context)
                                    logger.debug(
                                        f"种子 {getattr(torrent_info, 'title', '')} 为纯音频/非影视资源，跳过预识别"
                                    )
                                    processed_torrents[domain].append(context)
                                    continue
                                logger.debug(
                                    f"尝试重新识别种子：{context.torrent_info.title}，"
                                    f"当前失败次数：{context.media_recognize_fail_count}/3"
                                )
                                re_mediainfo = MediaChain().recognize_by_meta(
                                    context.meta_info,
                                    obtain_images=False,
                                )
                                if re_mediainfo:
                                    slim_mediainfo = _slim_mediainfo_for_match(re_mediainfo, keep_names=False)
                                    context.media_info = slim_mediainfo
                                    context.match_source = self.__get_media_id_match_source(slim_mediainfo)
                                    context.candidate_recognized = bool(
                                        resolve_media_identity(media=slim_mediainfo)[1]
                                    )
                                    context.media_info_is_target = False
                                    context.media_recognize_fail_count = 0
                                    cache_stype = _resolve_context_cache_stype(context)
                                    dirty_by_stype.setdefault(cache_stype, {}).setdefault(domain, []).append(context)
                                    logger.debug(f"种子 {context.torrent_info.title} 重新识别成功")
                                else:
                                    context.media_recognize_fail_count += 1
                                    cache_stype = _resolve_context_cache_stype(context)
                                    dirty_by_stype.setdefault(cache_stype, {}).setdefault(domain, []).append(context)
                                    logger.debug(
                                        f"种子 {context.torrent_info.title} 媒体识别失败，"
                                        f"失败次数：{context.media_recognize_fail_count}/3"
                                    )
                            elif getattr(context, "media_recognize_fail_count", 0) >= 3:
                                logger.debug(
                                    f"种子 {context.torrent_info.title} 已达到最大识别失败次数(3次)，跳过识别"
                                )
                            processed_torrents[domain].append(context)
                finally:
                    if dirty_by_stype:
                        try:
                            torrents_chain = TorrentsChain()
                            updater = getattr(torrents_chain, "update_cache_contexts", None)
                            if callable(updater):
                                for cache_stype, grouped in dirty_by_stype.items():
                                    updater(stype=cache_stype, torrents=grouped)
                        except Exception as err:
                            logger.debug(f"回写种子预识别缓存状态失败：{err}")
                if global_vars.is_system_stopped:
                    return
                if lock_acquired := self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
                    logger.debug(f"match lock reacquired at {datetime.now()}")
                else:
                    logger.warn("match预识别后重新上锁超时，跳过本次订阅匹配")
                    if progress_callback:
                        progress_callback(value=100, text="订阅处理繁忙，跳过本次订阅匹配")
                    return
                subscribes = SubscribeOper().list(self.get_states_for_search("R"))
                subscribes = expand_subscribe_runtime_views(subscribes)
            else:
                for domain, contexts in candidate_torrents.items():
                    if global_vars.is_system_stopped:
                        break
                    processed_torrents[domain] = []
                    for context in contexts:
                        if global_vars.is_system_stopped:
                            break
                        if getattr(context, "media_recognize_fail_count", 0) >= 3:
                            logger.debug(
                                f"种子 {context.torrent_info.title} 已达到最大识别失败次数(3次)，跳过识别"
                            )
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
                for index, subscribe in _iter_subscribes_with_log_context(subscribes):
                    if global_vars.is_system_stopped:
                        break
                    if subscribe.id in archived_subscribe_ids:
                        continue
                    if progress_callback:
                        progress_callback(
                            value=20 + ((index - 1) / total_num * 80 if total_num else 80),
                            text=f"正在匹配订阅（{index}/{total_num}）{subscribe.name} ...",
                            data={
                                "total": total_num,
                                "finished": index - 1,
                                "current": subscribe.id,
                            },
                        )
                    logger.info(f"开始匹配订阅，标题：{subscribe.name} ...")
                    try:
                        mediakey = _subscribe_media_key(subscribe)
                        try:
                            meta = build_subscribe_meta(subscribe)
                        except ValueError:
                            logger.error(f"订阅 {subscribe.name} 类型错误：{subscribe.type}")
                            continue
                        sub_sites = self.get_sub_sites(subscribe)
                        domains = SiteOper().get_domains_by_ids(sub_sites) if sub_sites else []
                        mediainfo: MediaInfo = self.recognize_media(
                            meta=meta,
                            mtype=meta.type,
                            **_subscribe_recognize_kwargs(subscribe),
                            episode_group=subscribe.episode_group,
                            cache=False,
                        )
                        if not mediainfo:
                            logger.warn(
                                f"未识别到媒体信息，标题：{subscribe.name}，tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}"
                            )
                            continue

                        variant_companion_active = _subscribe_state.subscription_uses_variant_companion_track(
                            subscribe
                        )
                        try:
                            check_kwargs: Dict[str, Any] = {
                                "subscribe": subscribe,
                                "meta": meta,
                                "mediainfo": mediainfo,
                                "mediakey": mediakey,
                            }
                            if variant_companion_active:
                                check_kwargs["defer_finish_for_variants"] = True
                            exist_flag, no_exists = self.check_and_handle_existing_media(**check_kwargs)
                        except MediaServerQueryError as err:
                            logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮跳过刷新：{err}")
                            continue
                        if meta.type == MediaType.TV and not exist_flag and not no_exists:
                            logger.warning(f"订阅 {subscribe.name} 缺集查询失败，保留原进度")
                            continue
                        main_already_satisfied = False
                        if exist_flag:
                            if variant_companion_active:
                                main_already_satisfied = True
                                no_exists = {}
                            else:
                                self._handle_existing_media_satisfied(
                                    subscribe=subscribe,
                                    mediainfo=mediainfo,
                                    meta=meta,
                                    no_exists=no_exists,
                                    archived_subscribe_ids=archived_subscribe_ids,
                                    with_decision_summary=False,
                                )
                                continue

                        # 匹配阶段保留 names 供 TorrentHelper.match_torrent 进行英文发布名与别名复核
                        mediainfo = _slim_mediainfo_for_match(mediainfo, keep_names=True)
                        custom_words_list = subscribe.custom_words.split("\n") if subscribe.custom_words else None

                        _match_context = []
                        torrenthelper = TorrentHelper()
                        systemconfig = SystemConfigOper()
                        wordsmatcher = WordsMatcher()
                        for domain, contexts in processed_torrents.items():
                            if global_vars.is_system_stopped:
                                break
                            if domains and domain not in domains:
                                continue
                            logger.debug(f"开始匹配站点：{domain}，共缓存了 {len(contexts)} 个种子...")
                            for context in contexts:
                                if global_vars.is_system_stopped:
                                    break
                                _context = copy.copy(context)
                                if _context.torrent_info is not None:
                                    _context.torrent_info = copy.copy(_context.torrent_info)
                                if _context.meta_info is not None:
                                    copied_meta = copy.copy(_context.meta_info)
                                    for attr_name, attr_val in list(vars(copied_meta).items()):
                                        if isinstance(attr_val, list):
                                            setattr(copied_meta, attr_name, list(attr_val))
                                    _context.meta_info = copied_meta
                                torrent_meta = _context.meta_info
                                torrent_mediainfo = _context.media_info
                                torrent_info = _context.torrent_info

                                if sub_sites and torrent_info.site not in sub_sites:
                                    logger.debug(f"{torrent_info.site_name} - {torrent_info.title} 不符合订阅站点要求")
                                    continue

                                if custom_words_list:
                                    apply_words = []
                                    checked_texts = []
                                    for raw_text in (
                                        getattr(torrent_info, "title", None),
                                        getattr(torrent_meta, "org_string", None),
                                        getattr(torrent_info, "description", None),
                                    ):
                                        if not raw_text or raw_text in checked_texts:
                                            continue
                                        checked_texts.append(raw_text)
                                        _, apply_words = wordsmatcher.prepare(
                                            raw_text, custom_words=custom_words_list
                                        )
                                        if apply_words:
                                            break
                                    if apply_words:
                                        logger.info(
                                            f"{torrent_info.site_name} - {torrent_info.title} 因订阅存在自定义识别词，重新识别元数据..."
                                        )
                                        torrent_meta = MetaInfo(
                                            title=torrent_info.title,
                                            subtitle=torrent_info.description,
                                            custom_words=custom_words_list,
                                        )
                                        _context.meta_info = torrent_meta
                                        sub_source, _ = resolve_media_identity(media=subscribe)
                                        torrent_mediainfo = MediaChain().recognize_by_meta(
                                            torrent_meta,
                                            source=sub_source,
                                            episode_group=subscribe.episode_group,
                                            obtain_images=False,
                                        )
                                        if torrent_mediainfo:
                                            torrent_mediainfo = _slim_mediainfo_for_match(
                                                torrent_mediainfo,
                                                keep_names=False,
                                            )
                                            _context.media_info = torrent_mediainfo
                                            _context.match_source = self.__get_media_id_match_source(torrent_mediainfo)
                                            _context.candidate_recognized = bool(
                                                resolve_media_identity(media=torrent_mediainfo)[1]
                                            )
                                            _context.media_info_is_target = False

                                has_pre_recognized_id = bool(
                                    torrent_mediainfo and resolve_media_identity(media=torrent_mediainfo)[1]
                                )
                                identity_matched = bool(
                                    has_pre_recognized_id
                                    and torrent_mediainfo.type == mediainfo.type
                                    and _media_identities_match(mediainfo, torrent_mediainfo, supplement=subscribe)
                                )
                                has_explicit_meta_id = any((
                                    getattr(torrent_meta, "tmdbid", None),
                                    getattr(torrent_meta, "doubanid", None),
                                    getattr(torrent_meta, "bangumiid", None),
                                    getattr(torrent_meta, "anilistid", None),
                                ))

                                if identity_matched:
                                    logger.info(
                                        f"{mediainfo.title_year} 通过媒体ID匹配到可选资源：{torrent_info.site_name} - {torrent_info.title}"
                                    )
                                    match_source = _context.match_source
                                    if match_source == "title":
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
                                    if has_pre_recognized_id and has_explicit_meta_id:
                                        continue
                                    logger.debug(
                                        f"{torrent_info.site_name} - {torrent_info.title} 预识别未命中目标媒体，尝试通过标题复核..."
                                    )
                                    if TorrentHelper.match_torrent(
                                        mediainfo=mediainfo,
                                        torrent_meta=torrent_meta,
                                        torrent=torrent_info,
                                    ):
                                        logger.info(
                                            f"{mediainfo.title_year} 通过标题匹配到可选资源：{torrent_info.site_name} - {torrent_info.title}"
                                        )
                                        torrent_mediainfo = mediainfo
                                        _context.media_info = mediainfo
                                        _context.match_source = "title"
                                        _context.candidate_recognized = False
                                        _context.media_info_is_target = True
                                    else:
                                        continue

                                best_version_active = _subscribe_state.is_best_version_enabled(subscribe)
                                candidate_variant = _subscribe_state.resolve_context_content_variant(
                                    torrent_meta, torrent_info
                                )
                                is_companion_variant = _subscribe_state.is_variant_companion_context(
                                    subscribe, _context
                                )
                                if torrent_mediainfo.type == MediaType.TV:
                                    if len(torrent_meta.season_list) > 1:
                                        logger.debug(f"{torrent_info.title} 有多季，不处理")
                                        continue
                                    if torrent_meta.begin_season is not None:
                                        if meta.begin_season != torrent_meta.begin_season:
                                            logger.debug(f"{torrent_info.title} 季不匹配")
                                            continue
                                    elif meta.begin_season != 1:
                                        logger.debug(f"{torrent_info.title} 季不匹配")
                                        continue
                                    if not best_version_active:
                                        if not is_companion_variant and no_exists and no_exists.get(mediakey):
                                            no_exists_info = no_exists.get(mediakey).get(subscribe.season)
                                            if no_exists_info:
                                                if (
                                                    no_exists_info.episodes
                                                    and torrent_meta.episode_list
                                                    and not set(no_exists_info.episodes).intersection(
                                                        set(torrent_meta.episode_list)
                                                    )
                                                ):
                                                    logger.debug(
                                                        f"{torrent_info.title} 对应剧集 {torrent_meta.episode_list} 未包含缺失的剧集"
                                                    )
                                                    continue
                                        elif not is_companion_variant and main_already_satisfied:
                                            continue
                                    else:
                                        if not is_companion_variant and not self._check_best_version_tv_scope(
                                            subscribe, torrent_meta, torrent_info, log_debug=True,
                                        ):
                                            continue

                                if candidate_variant and not _subscribe_state.subscription_allows_content_variant(
                                    subscribe,
                                    content_variant=candidate_variant,
                                    source_title=getattr(torrent_info, "title", None)
                                    or getattr(torrent_meta, "org_string", None)
                                    or "",
                                    subtitle=getattr(torrent_info, "description", None)
                                    or getattr(torrent_meta, "subtitle", None)
                                    or "",
                                ):
                                    skip_reason = _subscribe_state.describe_variant_skip_reason(subscribe)
                                    logger.debug(
                                        f"订阅 {subscribe.name} {skip_reason}，跳过内容变体（{candidate_variant}）资源："
                                        f"{getattr(torrent_info, 'title', '')}"
                                    )
                                    continue

                                if not torrenthelper.filter_torrent(
                                    torrent_info=torrent_info,
                                    filter_params=self.get_params(subscribe),
                                    mediainfo=torrent_mediainfo,
                                    custom_words=custom_words_list,
                                ):
                                    continue

                                rule_groups = self._resolve_filter_rule_groups(
                                    subscribe,
                                    systemconfig=systemconfig,
                                    candidate_episodes=(
                                        list(torrent_meta.episode_list or [])
                                        if torrent_mediainfo.type == MediaType.TV
                                        else None
                                    ),
                                    is_companion_variant=is_companion_variant,
                                )
                                result: List[TorrentInfo] = self._filter_torrents_for_subscribe(
                                    rule_groups=rule_groups,
                                    torrent_list=[torrent_info],
                                    mediainfo=torrent_mediainfo,
                                    custom_words=custom_words_list,
                                )
                                if result is not None and not result:
                                    logger.debug(f"{torrent_info.title} 不匹配过滤规则")
                                    continue
                                if result:
                                    torrent_info = result[0]
                                    _context.torrent_info = torrent_info

                                if best_version_active and not is_companion_variant:
                                    self._evaluate_best_version_priority_if_needed(
                                        subscribe,
                                        torrent_info,
                                        torrent_mediainfo,
                                        used_rule_groups=rule_groups,
                                        systemconfig=systemconfig,
                                        custom_words=custom_words_list,
                                    )
                                    if not self._check_best_version_priority(
                                        subscribe, _context, torrent_info, meta.type,
                                    ):
                                        continue

                                logger.info(f"{mediainfo.title_year} 匹配成功：{torrent_info.title}")
                                self._apply_subscribe_custom_attrs(subscribe, _context, copy_media=True)
                                _match_context.append(_context)

                        version_rule_id, _match_context = self._filter_contexts_by_version_rule(
                            subscribe, _match_context
                        )
                        if not _match_context:
                            if main_already_satisfied:
                                self._handle_existing_media_satisfied(
                                    subscribe=subscribe,
                                    mediainfo=mediainfo,
                                    meta=meta,
                                    no_exists=no_exists,
                                    archived_subscribe_ids=archived_subscribe_ids,
                                    with_decision_summary=False,
                                )
                                if not version_rule_id:
                                    self.finish_subscribe_or_not(
                                        subscribe=subscribe, meta=meta, mediainfo=mediainfo, force=True,
                                    )
                                continue
                            logger.info(f"{mediainfo.title_year} 未匹配到符合过滤条件的资源")
                            if version_rule_id:
                                parent_subscribe = getattr(subscribe, "_version_parent")
                                self.__persist_version_progress(
                                    parent_subscribe, version_rule_id, subscribe, no_exists=no_exists,
                                )
                            else:
                                self.finish_subscribe_or_not(
                                    subscribe=subscribe, meta=meta, mediainfo=mediainfo, lefts=no_exists,
                                )
                            continue

                        logger.info(f"{mediainfo.title_year} 匹配完成，共匹配到{len(_match_context)}个资源")
                        downloads, lefts = self._download_for_subscribe(
                            subscribe=subscribe,
                            contexts=_match_context,
                            no_exists=no_exists,
                            mediakey=mediakey,
                            version_rule_id=version_rule_id,
                            mediainfo=mediainfo,
                        )
                        self._finalize_download_outcome(
                            subscribe=subscribe,
                            mediainfo=mediainfo,
                            meta=meta,
                            downloads=downloads,
                            lefts=lefts,
                            version_rule_id=version_rule_id,
                            archived_subscribe_ids=archived_subscribe_ids,
                        )
                    except Exception as err:
                        logger.error(f"订阅 {subscribe.name} 匹配过程出现异常：{err}", exc_info=True)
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
            _restore_log_context(outer_log_token)
            if lock_acquired:
                self._rlock.release()
                logger.debug(f"match Lock released at {datetime.now()}")

    def check(self, progress_callback: Optional[Callable[..., None]] = None) -> None:
        """
        定时检查订阅，更新订阅信息。

        :param progress_callback: 定时服务进度更新回调
        """
        outer_log_token = _snapshot_log_context()
        try:
            self._check_subscribes(progress_callback=progress_callback)
        finally:
            _restore_log_context(outer_log_token)

    def _check_subscribes(self, progress_callback: Optional[Callable[..., None]] = None) -> None:
        """执行全部订阅的元数据与进度巡检。"""
        subscribeoper = SubscribeOper()
        subscribes = subscribeoper.list()
        total_num = len(subscribes)
        if progress_callback:
            progress_callback(
                value=0,
                text=f"开始更新订阅元数据，共 {total_num} 个订阅 ...",
                data={"total": total_num, "finished": 0},
            )
        for index, subscribe in _iter_subscribes_with_log_context(subscribes):
            if global_vars.is_system_stopped:
                break
            if getattr(subscribe, "state", None) == "S":
                logger.debug(f"订阅 {subscribe.name} 已暂停，跳过元数据与进度更新")
                if progress_callback:
                    progress_callback(
                        value=index / total_num * 100 if total_num else 100,
                        text=f"订阅元数据（{index}/{total_num}）更新完成",
                        data={"total": total_num, "finished": index},
                    )
                continue
            logger.info(f"开始更新订阅元数据：{subscribe.name} ...")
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
                logger.error(f"订阅 {subscribe.name} 类型错误：{subscribe.type}")
                continue
            mediainfo: MediaInfo = self.recognize_media(
                meta=meta,
                mtype=meta.type,
                **_subscribe_recognize_kwargs(subscribe),
                episode_group=subscribe.episode_group,
                cache=False,
            )
            if not mediainfo:
                logger.warn(
                    f"未识别到媒体信息，标题：{subscribe.name}，tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}"
                )
                continue
            _subscribe_state.normalize_recognized_media(mediainfo, subscribe.season)

            # 锁外预识别启用版本中独立配置的剧集组元数据，避免在订阅写锁内阻塞网络请求
            parent_group = _normalize_optional_text(getattr(subscribe, "episode_group", None))
            version_group_mediainfos: Dict[str, MediaInfo] = {}
            if subscribe.type == MediaType.TV.value and getattr(subscribe, "version_rules", None):
                for rule in expand_subscribe_version_rules(subscribe):
                    rule_settings = rule.get("settings") if isinstance(rule.get("settings"), dict) else {}
                    if rule_settings.get("manual_total_episode") or "episode_group" not in rule_settings:
                        continue
                    ver_group = _normalize_optional_text(rule_settings.get("episode_group"))
                    if ver_group == parent_group:
                        continue
                    group_key = ver_group or ""
                    if group_key in version_group_mediainfos:
                        continue
                    ver_mediainfo = self.recognize_media(
                        meta=meta,
                        mtype=meta.type,
                        **_subscribe_recognize_kwargs(subscribe),
                        episode_group=ver_group,
                        cache=False,
                    )
                    if ver_mediainfo:
                        version_group_mediainfos[group_key] = ver_mediainfo

            with self.subscribe_lock(subscribe.id) as locked:
                if not locked:
                    logger.warning(f"订阅 {subscribe.name} 更新元数据获取写锁超时，跳过")
                    continue
                latest = self._reload_subscribe_for_write(subscribeoper, subscribe)
                if latest is None:
                    logger.info(f"订阅 {subscribe.name}（ID={subscribe.id}）已删除或归档，跳过元数据写回")
                    continue
                if getattr(latest, "state", None) == "S":
                    logger.debug(f"订阅 {latest.name} 已暂停，跳过进度与元数据写回")
                    continue

                episodes = mediainfo.seasons.get(latest.season) or []
                progress_update = {}
                latest_best_version = _subscribe_state.is_best_version_enabled(latest)
                latest_parent_group = _normalize_optional_text(getattr(latest, "episode_group", None))
                single_version_manual_locked = (
                    len(getattr(latest, "version_rules", None) or []) == 1
                    and isinstance(latest.version_rules[0], dict)
                    and isinstance(latest.version_rules[0].get("settings"), dict)
                    and bool(latest.version_rules[0]["settings"].get("manual_total_episode"))
                    and (
                        "episode_group" not in latest.version_rules[0]["settings"]
                        or _normalize_optional_text(latest.version_rules[0]["settings"].get("episode_group"))
                        == latest_parent_group
                    )
                )
                parent_refreshed_total: Optional[int] = None
                if (
                    latest.type == MediaType.TV.value
                    and not latest.manual_total_episode
                    and not single_version_manual_locked
                    and len(episodes)
                ):
                    current_total_episode = _subscribe_state.resolve_season_total_episode(episodes)
                    total_episode = self.__apply_episodes_refresh(
                        current_total_episode,
                        season=latest.season,
                        mediainfo=mediainfo,
                        tmdbid=latest.tmdbid,
                        doubanid=latest.doubanid,
                        bangumiid=latest.bangumiid,
                        anilistid=latest.anilistid,
                        media_source=latest.media_source,
                        media_id=latest.media_id,
                        subscribe_id=latest.id,
                        scene="refresh",
                    )
                    parent_refreshed_total = total_episode
                    old_total_episode = latest.total_episode or 0
                    if total_episode and total_episode < old_total_episode:
                        total_episode = self.__resolve_total_episode_decrease(
                            subscribe=latest,
                            candidate_total=total_episode,
                            meta=meta,
                            mediainfo=mediainfo,
                            mediakey=_subscribe_media_key(latest),
                        )
                    if total_episode and total_episode != old_total_episode:
                        progress_update = self.__prepare_total_episode_change_fields(
                            subscribe=latest,
                            total_episode=total_episode,
                            old_total_episode=old_total_episode,
                        )
                    else:
                        total_episode = latest.total_episode
                        progress_update = {"lack_episode": latest.lack_episode}
                        if latest_best_version and latest.type == MediaType.TV.value:
                            progress_update = self.__prepare_subscribe_progress_fields(
                                subscribe=latest, no_exists={}
                            )
                    logger.info(
                        f"订阅 {latest.name} 总集数变化，更新总集数为{total_episode}，"
                        f"缺失集数为{progress_update.get('lack_episode', latest.lack_episode)} ..."
                    )
                else:
                    total_episode = latest.total_episode
                    progress_update = {"lack_episode": latest.lack_episode}
                    if latest_best_version and latest.type == MediaType.TV.value:
                        progress_update = self.__prepare_subscribe_progress_fields(
                            subscribe=latest, no_exists={}
                        )

                if latest.type == MediaType.TV.value and getattr(latest, "version_rules", None):
                    base_progress = getattr(latest, "version_progress", None)
                    ver_progress = copy.deepcopy(base_progress) if isinstance(base_progress, dict) else {}
                    ver_progress_changed = False
                    for rule in expand_subscribe_version_rules(latest):
                        rule_settings = rule.get("settings") if isinstance(rule.get("settings"), dict) else {}
                        if rule_settings.get("manual_total_episode"):
                            continue
                        ver_group = (
                            _normalize_optional_text(rule_settings.get("episode_group"))
                            if "episode_group" in rule_settings
                            else latest_parent_group
                        )
                        if ver_group == latest_parent_group:
                            ver_mediainfo = mediainfo
                            ver_episodes = episodes
                            if not ver_episodes:
                                continue
                            if parent_refreshed_total is not None:
                                ver_total = parent_refreshed_total
                            else:
                                ver_total = self.__apply_episodes_refresh(
                                    _subscribe_state.resolve_season_total_episode(ver_episodes),
                                    season=latest.season,
                                    mediainfo=ver_mediainfo,
                                    tmdbid=latest.tmdbid,
                                    doubanid=latest.doubanid,
                                    bangumiid=latest.bangumiid,
                                    anilistid=latest.anilistid,
                                    media_source=latest.media_source,
                                    media_id=latest.media_id,
                                    subscribe_id=latest.id,
                                    scene="refresh",
                                )
                        else:
                            ver_mediainfo = version_group_mediainfos.get(ver_group or "")
                            if not ver_mediainfo:
                                continue
                            ver_episodes = (ver_mediainfo.seasons or {}).get(latest.season) or []
                            if not ver_episodes:
                                continue
                            ver_total = self.__apply_episodes_refresh(
                                _subscribe_state.resolve_season_total_episode(ver_episodes),
                                season=latest.season,
                                mediainfo=ver_mediainfo,
                                tmdbid=latest.tmdbid,
                                doubanid=latest.doubanid,
                                bangumiid=latest.bangumiid,
                                anilistid=latest.anilistid,
                                media_source=latest.media_source,
                                media_id=latest.media_id,
                                subscribe_id=latest.id,
                                scene="refresh",
                            )
                        rule_id = str(rule.get("id"))
                        entry = dict(ver_progress.get(rule_id) or {})
                        view = build_subscribe_version_view(latest, rule)
                        old_ver_total = (
                            entry.get("total_episode")
                            if entry.get("total_episode")
                            else (view.total_episode or 0)
                        )
                        if ver_group == latest_parent_group and len(latest.version_rules or []) == 1:
                            if not entry.get("total_episode") and old_total_episode:
                                old_ver_total = old_total_episode
                        view.total_episode = old_ver_total
                        if ver_total and ver_total < old_ver_total:
                            ver_total = self.__resolve_total_episode_decrease(
                                subscribe=view,
                                candidate_total=ver_total,
                                meta=meta,
                                mediainfo=ver_mediainfo,
                                mediakey=_subscribe_media_key(latest),
                            )
                        if (
                            ver_total
                            and (
                                ver_total != old_ver_total
                                or entry.get("total_episode") != ver_total
                                or _normalize_optional_text(entry.get("episode_group")) != ver_group
                            )
                        ):
                            ver_fields = self.__prepare_total_episode_change_fields(
                                subscribe=view,
                                total_episode=ver_total,
                                old_total_episode=old_ver_total,
                            )
                            for vkey, vval in ver_fields.items():
                                setattr(view, vkey, vval)
                            view.episode_group = ver_group
                            entry["total_episode"] = ver_total
                            entry["episode_group"] = ver_group
                            entry["lack_episode"] = self.compute_lack_episode(view, no_exists=None)
                            view.lack_episode = entry["lack_episode"]
                            if _subscribe_state.is_best_version_enabled(view):
                                entry["episode_priority"] = copy.deepcopy(view.episode_priority or {})
                                entry["current_priority"] = view.current_priority
                            entry["completed"] = self.is_subscribe_complete(view)
                            ver_progress[rule_id] = entry
                            ver_progress_changed = True
                    if ver_progress_changed:
                        progress_update["version_progress"] = ver_progress

                update_data = _subscribe_state.build_check_metadata_update(
                    mediainfo=mediainfo,
                    total_episode=total_episode,
                    progress_update=progress_update,
                )
                for key, value in progress_update.items():
                    setattr(latest, key, value)
                    if latest is not subscribe:
                        setattr(subscribe, key, value)
                subscribeoper.update(latest.id, update_data)
            logger.info(f"{subscribe.name} 订阅元数据更新完成")
            if progress_callback:
                progress_callback(
                    value=index / total_num * 100 if total_num else 100,
                    text=f"订阅元数据（{index}/{total_num}）更新完成",
                    data={"total": total_num, "finished": index},
                )
        if progress_callback:
            progress_callback(value=100, text="订阅元数据更新完成")

    def get_subscribe_by_source(self, source: str) -> Optional[Subscribe]:
        """从来源关键字反查活动订阅（支持按主键精确校验与剧集组隔离）。"""
        source_keyword = self.parse_subscribe_source_keyword(source)
        if not source_keyword or not isinstance(source_keyword, dict):
            return None
        subscribeoper = SubscribeOper()
        raw_id = source_keyword.get("id")
        if raw_id is not None and not isinstance(raw_id, bool) and str(raw_id).isdigit():
            candidate = subscribeoper.get(int(raw_id))
            if candidate is not None and getattr(candidate, "id", None) == int(raw_id):
                src_type = source_keyword.get("type")
                type_ok = not src_type or getattr(candidate, "type", None) == src_type
                group_ok = (
                    "episode_group" not in source_keyword
                    or _normalize_optional_text(getattr(candidate, "episode_group", None))
                    == _normalize_optional_text(source_keyword.get("episode_group"))
                )
                id_ok = (
                    not _extract_media_id_map(source_keyword)
                    or not _extract_media_id_map(candidate)
                    or _media_identities_match(candidate, source_keyword)
                )
                if type_ok and group_ok and id_ok:
                    return candidate
        valid_fields = {
            k: v
            for k, v in source_keyword.items()
            if k in [
                "type",
                "season",
                "tmdbid",
                "doubanid",
                "bangumiid",
                "anilistid",
                "media_source",
                "media_id",
            ]
        }
        if "episode_group" in source_keyword:
            valid_fields["episode_group"] = _normalize_optional_text(
                source_keyword.get("episode_group")
            )
        if not valid_fields.get("type"):
            return None
        return subscribeoper.get_by(**valid_fields)

    @staticmethod
    def follow(progress_callback: Optional[Callable[..., None]] = None) -> None:
        """
        刷新 follow 的用户分享，并自动添加订阅。

        :param progress_callback: 定时服务进度更新回调
        """
        follow_users: List[str] = SystemConfigOper().get(SystemConfigKey.FollowSubscribers)
        if not follow_users:
            if progress_callback:
                progress_callback(value=100, text="未配置 Follow 订阅用户，跳过刷新")
            return
        logger.info("开始刷新follow用户分享订阅 ...")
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
            if not isinstance(share_sub, dict):
                continue
            uid = share_sub.get("share_uid")
            if uid and uid in follow_users:
                try:
                    normalized_type = normalize_subscribe_media_type(share_sub.get("type"))
                    share_identity = {
                        "tmdbid": share_sub.get("tmdbid"),
                        "doubanid": share_sub.get("doubanid"),
                        "bangumiid": share_sub.get("bangumiid"),
                        "anilistid": share_sub.get("anilistid"),
                        "media_source": share_sub.get("media_source"),
                        "media_id": share_sub.get("media_id"),
                        "season": share_sub.get("season"),
                        "episode_group": _normalize_optional_text(share_sub.get("episode_group")),
                        "mtype": normalized_type,
                    }
                    if subscribeoper.exists(**share_identity):
                        continue
                    if subscribeoper.exist_history(**share_identity):
                        continue
                    # 屏蔽他人私有或可能干扰本机策略的字段（filter_groups/save_path/best_version/best_version_full）
                    blocked_remote_fields = {
                        "filter_groups",
                        "save_path",
                        "best_version",
                        "best_version_full",
                    }
                    share_payload = {
                        key: value
                        for key, value in share_sub.items()
                        if key in schemas.Subscribe.model_fields and key not in blocked_remote_fields
                    }
                    if normalized_type is not None:
                        share_payload["type"] = normalized_type
                    subscribe_in = schemas.Subscribe(**share_payload)
                    mtype = _resolve_subscribe_media_type(subscribe_in.type)
                    if mtype is None:
                        raise ValueError(f"无效的分享媒体类型：{subscribe_in.type}")
                    resolved_name, resolved_season = split_non_tmdb_title_and_season(
                        subscribe_in.name,
                        subscribe_in.season,
                        doubanid=subscribe_in.doubanid,
                        bangumiid=subscribe_in.bangumiid,
                        anilistid=subscribe_in.anilistid,
                        media_source=subscribe_in.media_source,
                    )
                    title = resolved_name or None
                    search_imdbid = (
                        subscribe_in.search_imdbid
                        if "search_imdbid" in subscribe_in.model_fields_set
                        else None
                    )
                    sid, message = SubscribeChain().add(
                        mtype=mtype,
                        title=title,
                        year=subscribe_in.year,
                        keyword=subscribe_in.keyword,
                        tmdbid=subscribe_in.tmdbid,
                        season=resolved_season,
                        episode_group=subscribe_in.episode_group,
                        doubanid=subscribe_in.doubanid,
                        bangumiid=subscribe_in.bangumiid,
                        anilistid=subscribe_in.anilistid,
                        media_source=subscribe_in.media_source,
                        media_id=subscribe_in.media_id,
                        include=subscribe_in.include,
                        exclude=subscribe_in.exclude,
                        quality=subscribe_in.quality,
                        resolution=subscribe_in.resolution,
                        effect=subscribe_in.effect,
                        total_episode=subscribe_in.total_episode or None,
                        username="订阅分享",
                        search_imdbid=search_imdbid,
                        custom_words=subscribe_in.custom_words,
                        media_category=subscribe_in.media_category,
                        exist_ok=True,
                    )
                    if sid:
                        success_count += 1
                        logger.info(f"follow用户分享订阅 {title} 添加成功")
                    else:
                        logger.error(f"follow用户分享订阅 {title} 添加失败：{message}")
                except Exception as err:
                    logger.error(
                        f"处理 follow 用户分享订阅（{share_sub.get('name') or share_sub.get('share_title')}）失败：{err}",
                        exc_info=True,
                    )
                    continue
        logger.info(f"follow用户分享订阅刷新完成，共添加 {success_count} 个订阅")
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
        预缓存订阅日历，实际上就是查询一遍所有订阅的媒体信息。

        :param progress_callback: 定时服务进度更新回调
        """
        logger.info("开始预缓存订阅日历 ...")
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
            if getattr(subscribe, "state", None) == "S":
                logger.debug(f"订阅 {subscribe.name} 已暂停，跳过日历预缓存")
                if progress_callback:
                    progress_callback(
                        value=index / total_num * 100 if total_num else 100,
                        text=f"订阅日历（{index}/{total_num}）预缓存完成",
                        data={"total": total_num, "finished": index},
                    )
                continue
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
                logger.error(f"订阅 {subscribe.name} 类型错误：{subscribe.type}")
                continue
            mediainfo: MediaInfo = await self.async_recognize_media(
                mtype=mtype,
                **_subscribe_recognize_kwargs(subscribe),
                episode_group=subscribe.episode_group,
                cache=False,
            )
            if not mediainfo:
                logger.warn(
                    f"未识别到媒体信息，标题：{subscribe.name}，"
                    f"媒体源：{subscribe.media_source}，媒体ID：{subscribe.media_id}"
                )
                continue
            if mtype == MediaType.TV and mediainfo.source == "themoviedb" and mediainfo.tmdb_id:
                episodes = await TmdbChain().async_tmdb_episodes(
                    tmdbid=mediainfo.tmdb_id,
                    season=subscribe.season,
                    episode_group=subscribe.episode_group,
                )
                if not episodes:
                    logger.warn(
                        f"未识别到季集信息，标题：{subscribe.name}，tmdbid：{mediainfo.tmdb_id}，季：{subscribe.season}"
                    )
                    continue
            if progress_callback:
                progress_callback(
                    value=index / total_num * 100 if total_num else 100,
                    text=f"订阅日历（{index}/{total_num}）预缓存完成",
                    data={"total": total_num, "finished": index},
                )
        logger.info("订阅日历预缓存完成")
        if progress_callback:
            progress_callback(value=100, text="订阅日历预缓存完成")

    # ------------------------------------------------------------------
    # 下载事实落库、进度刷新与完成归档
    # ------------------------------------------------------------------

    @staticmethod
    def __update_subscribe_note(subscribe: Subscribe, downloads: Optional[List[Context]]):
        """更新已下载信息到 note 字段。"""
        if not downloads:
            return
        new_items: set = set()
        for context in downloads:
            meta = context.meta_info
            mediainfo = context.media_info
            if (_extract_media_id_map(subscribe) or _extract_media_id_map(mediainfo)) \
                    and not _media_identities_match(subscribe, mediainfo):
                continue
            items = []
            if mediainfo.type == MediaType.TV:
                items = meta.episode_list
            elif mediainfo.type == MediaType.MOVIE:
                items = [1]
            if items:
                new_items.update(items)
        if not new_items:
            return
        subscribeoper = SubscribeOper()
        with SubscribeChain.subscribe_lock(subscribe.id) as locked:
            if not locked:
                logger.warning(f"订阅 {subscribe.id} 更新 note 获取写锁超时，跳过")
                return
            latest = SubscribeChain._reload_subscribe_for_write(subscribeoper, subscribe)
            if latest is None:
                return
            existing_note = list(latest.note or [])
            merged_note = list(set(existing_note).union(new_items))
            if merged_note:
                subscribeoper.update(latest.id, {"note": merged_note})
                latest.note = merged_note
                if latest is not subscribe:
                    subscribe.note = merged_note

    @staticmethod
    def __get_downloaded(subscribe: Subscribe) -> List[int]:
        """
        获取已下载过的集数或电影。

        洗版分支只返回 priority==100 的完成集；priority<100 的集仍要继续搜索更高
        优先级版本，不能并入返回值（会让下游把 pending 减空、订阅卡死）。
        """
        if _subscribe_state.is_best_version_enabled(subscribe):
            if subscribe.type == MediaType.TV.value:
                completed = SubscribeChain.__get_best_version_completed_episodes(subscribe)
                if completed:
                    logger.info(f"订阅 {subscribe.name} 第{subscribe.season}季 已完成洗版剧集：{completed}")
                return completed
            return []
        note = subscribe.note or []
        if not note:
            return []
        if subscribe.type == MediaType.TV.value:
            logger.info(f"订阅 {subscribe.name} 第{subscribe.season}季 已下载集数：{note}")
            return note
        if subscribe.type == MediaType.MOVIE.value:
            logger.info(f"订阅 {subscribe.name} 已下载内容：{note}")
            return note
        return []

    @staticmethod
    def __get_downloaded_by_season(subscribe: Subscribe) -> Dict[int, set]:
        """按季还原本订阅已下载集，严格核验类型与多源媒体身份防止主键复用串台。"""
        if subscribe.type != MediaType.TV.value or not subscribe.id:
            return {}
        try:
            histories = DownloadHistoryOper().list_by_subscribe(subscribe.id)
        except Exception as err:
            logger.warning(f"查询订阅 {subscribe.name} 下载历史失败: {err}")
            return {}
        filtered_histories = _subscribe_state.filter_subscribe_download_histories(
            histories, subscribe
        )
        return _subscribe_state.parse_downloaded_by_season_histories(
            filtered_histories,
            exclude_variants=_subscribe_state.subscription_uses_variant_companion_track(subscribe),
        )

    @staticmethod
    def __apply_subscribe_update(
        subscribe: Subscribe,
        update_data: Dict[str, Any],
        persist: bool = True,
        *,
        rebase: Optional[Callable[[Subscribe], Dict[str, Any]]] = None,
    ) -> Dict[str, Any]:
        """
        写入订阅字段并同步内存对象；支持在写锁内基于最新持久化行执行 ``rebase`` 合并（#7755）。

        :param subscribe: 当前内存中的订阅对象或版本视图
        :param update_data: 默认更新字典（未传 ``rebase`` 或 ``persist=False`` 时使用）
        :param persist: 是否写入数据库；多版本运行视图可关闭父行写入
        :param rebase: 可选回调，在写锁内重读最新订阅行后重新计算待写入字段
        :return: 实际应用（或持久化）的更新字典
        """
        if not update_data and rebase is None:
            return {}
        effective_data: Dict[str, Any] = dict(update_data or {})
        if persist:
            subscribeoper = SubscribeOper()
            with SubscribeChain.subscribe_lock(subscribe.id) as locked:
                if not locked:
                    logger.warning(f"订阅 {subscribe.id} 更新字段获取写锁超时，跳过")
                    return {}
                latest = SubscribeChain._reload_subscribe_for_write(subscribeoper, subscribe)
                if latest is None:
                    return {}
                if rebase is not None:
                    effective_data = dict(rebase(latest) or {})
                if not effective_data:
                    if latest is not subscribe:
                        for sync_key in ("note", "episode_priority", "current_priority", "lack_episode"):
                            if hasattr(latest, sync_key):
                                setattr(subscribe, sync_key, copy.deepcopy(getattr(latest, sync_key)))
                    return {}
                subscribeoper.update(latest.id, effective_data)
                for key, value in effective_data.items():
                    setattr(latest, key, value)
                if latest is not subscribe:
                    for sync_key in ("note", "episode_priority", "current_priority", "lack_episode"):
                        if hasattr(latest, sync_key) and sync_key not in effective_data:
                            setattr(subscribe, sync_key, copy.deepcopy(getattr(latest, sync_key)))
        for key, value in effective_data.items():
            setattr(subscribe, key, value)
        return effective_data

    @staticmethod
    def __persist_version_progress(
        parent: Subscribe,
        rule_id: str,
        view: Subscribe,
        completed: Optional[bool] = None,
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
        *,
        reload_parent: bool = True,
    ) -> None:
        """替换父订阅中的单版本进度并在写锁内合并持久化 JSON 快照。"""
        if getattr(view, "_force_search", False):
            # 强制搜索的缺集只用于本轮匹配，不能覆盖上次成功查库的运行事实；还原为版本规则原始 skip_library_check。
            view = copy.copy(view)
            rule_obj = getattr(view, "_version_rule", None)
            rule_settings = rule_obj.get("settings") if isinstance(rule_obj, dict) else {}
            rule_skip = (
                rule_settings.get("skip_library_check")
                if isinstance(rule_settings, dict)
                else None
            )
            orig_skip = getattr(view, "_orig_skip_library_check", None)
            if orig_skip is not None:
                view.skip_library_check = orig_skip
            elif rule_skip is not None:
                view.skip_library_check = rule_skip
            else:
                view.skip_library_check = parent.skip_library_check
            no_exists = None
        if _version_uses_library(view):
            view._known_episodes = SubscribeChain.__get_version_known_episodes(view, no_exists)
        view.lack_episode = SubscribeChain.compute_lack_episode(view, no_exists=no_exists)
        version_snapshot = build_subscribe_version_progress(view, completed=completed)
        subscribeoper = SubscribeOper()
        with SubscribeChain.subscribe_lock(parent.id) as locked:
            if not locked:
                logger.warning(f"订阅 {parent.id} 持久化版本进度获取写锁超时，跳过")
                return
            latest_parent = (
                SubscribeChain._reload_subscribe_for_write(subscribeoper, parent)
                if reload_parent
                else parent
            )
            if latest_parent is None:
                return
            base_progress = getattr(latest_parent, "version_progress", None)
            if not isinstance(base_progress, dict):
                base_progress = parent.version_progress or {}
            progress = copy.deepcopy(base_progress)
            progress[str(rule_id)] = version_snapshot
            subscribeoper.update(latest_parent.id, {"version_progress": progress})
            latest_parent.version_progress = progress
            parent.version_progress = progress

    def __refresh_subscribe_progress_with_no_exists(
        self,
        subscribe: Subscribe,
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
        touch_last_update: Optional[bool] = False,
        scene: str = "download",
        persist: bool = True,
    ) -> Dict[str, Any]:
        """使用已解析的缺失信息刷新订阅进度；持久化时在写锁内基于最新行重算，避免覆盖并发进度（#7755）。"""
        old_lack_episode = subscribe.lack_episode
        old_current_priority = subscribe.current_priority
        stale_note = list(getattr(subscribe, "note", None) or [])
        update_data = self.__prepare_subscribe_progress_fields(
            subscribe=subscribe,
            no_exists=no_exists,
            touch_last_update=touch_last_update,
        )
        if not update_data:
            return {"scene": scene, "updated": False, "fields": [], "reason": "unsupported_subscribe_type"}

        if persist:
            effective_data = self.__apply_subscribe_update(
                subscribe,
                update_data,
                persist=True,
                rebase=lambda latest: _subscribe_state.rebase_progress_fields_on_latest(
                    latest,
                    stale_note=stale_note,
                    no_exists=no_exists,
                    touch_last_update=touch_last_update,
                ),
            )
        else:
            effective_data = {
                key: value
                for key, value in update_data.items()
                if getattr(subscribe, key, None) != value
            }
            if effective_data:
                self.__apply_subscribe_update(subscribe, effective_data, persist=False)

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
        """与订阅下载串行，基于锁内读取的最新订阅重新计算并持久化进度。"""
        if not self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
            logger.warning(f"订阅 {subscribe.id} 进度重算上锁超时，保留现有进度")
            return {"scene": scene, "updated": False, "fields": [], "reason": "lock_timeout"}
        try:
            with self.subscribe_lock(subscribe.id) as sub_locked:
                if not sub_locked:
                    logger.warning(f"订阅 {subscribe.id} 进度重算获取写锁超时，保留现有进度")
                    return {"scene": scene, "updated": False, "fields": [], "reason": "lock_timeout"}
                latest = SubscribeOper().get(subscribe.id)
                if not latest:
                    return {"scene": scene, "updated": False, "fields": [], "reason": "subscribe_not_found"}
                version_rule_id = getattr(subscribe, "_version_rule_id", None)
                if version_rule_id:
                    rule = next(
                        (
                            item
                            for item in expand_subscribe_version_rules(latest)
                            if str(item["id"]) == version_rule_id
                        ),
                        None,
                    )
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
                        setattr(
                            getattr(subscribe, "_version_parent"),
                            field,
                            copy.deepcopy(getattr(getattr(latest, "_version_parent"), field)),
                        )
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
        total_episode_updated = False
        if not _subscribe_state.is_best_version_enabled(subscribe):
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
                logger.warning(f"订阅 {subscribe.name} 媒体库查询失败，本轮不刷新进度：{err}")
                return {"scene": scene, "updated": False, "fields": [], "reason": "media_query_failed"}
            if not exist_flag and not no_exists:
                return {"scene": scene, "updated": False, "fields": [], "reason": "resolve_missing_failed"}
            if version_rule_id and effective_total_episode != subscribe.total_episode:
                subscribe.total_episode = effective_total_episode
                total_episode_updated = True
                parent = getattr(subscribe, "_version_parent")
                if (
                    _version_uses_library(subscribe)
                    and not subscribe.manual_total_episode
                    and (subscribe.episode_group or None) == (parent.episode_group or None)
                ):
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
                getattr(subscribe, "_version_parent"),
                version_rule_id,
                subscribe,
                no_exists=no_exists,
                reload_parent=False,
            )
        return summary

    def backfill_existing_episodes(
        self,
        subscribe: Subscribe,
        episodes: List[Union[int, str]],
        priority: Optional[int] = None,
        scene: str = "backfill",
    ) -> Dict[str, Any]:
        """将媒体库既有剧集补写为订阅下载事实，并在写锁内基于最新行合并以防并发覆盖（#7755）。"""
        probe_subscribe = copy.copy(subscribe)
        summary, update_data, should_refresh_progress = _subscribe_state.compute_backfill_episodes_update(
            probe_subscribe, episodes, priority=priority, scene=scene
        )
        progress_summary = None
        written_data: Dict[str, Any] = {}
        if update_data:
            def _rebase_backfill(latest: Subscribe) -> Dict[str, Any]:
                latest_probe = copy.copy(latest)
                _, rebased_update, _ = _subscribe_state.compute_backfill_episodes_update(
                    latest_probe, episodes, priority=priority, scene=scene
                )
                return rebased_update

            written_data = self.__apply_subscribe_update(
                subscribe,
                update_data,
                persist=True,
                rebase=_rebase_backfill,
            )
            summary["fields"] = list(written_data)
        if should_refresh_progress and not _subscribe_state.is_best_version_enabled(subscribe):
            progress_summary = self.refresh_subscribe_progress(subscribe, scene=scene)
        if progress_summary is not None:
            summary["progress"] = progress_summary
        summary["updated"] = bool(written_data)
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
        """记录主程序本轮下载产生的订阅事实，在写锁内基于最新行做集合并集与优先级单调不降合并（#7755）。"""
        if not downloads:
            return {"episodes": [], "fields": [], "updated": False}
        downloads = self._filter_main_downloads(subscribe, downloads)
        if not downloads:
            return {"episodes": [], "fields": [], "updated": False}
        calc_target = copy.copy(subscribe) if persist else subscribe
        update_data, covered_episodes, written_priorities, used_fallback = (
            _subscribe_state.compute_download_facts_update(calc_target, downloads)
        )
        applied_data: Dict[str, Any] = {}
        if update_data:
            if persist:
                applied_data = self.__apply_subscribe_update(
                    subscribe,
                    update_data,
                    persist=True,
                    rebase=lambda latest: _subscribe_state.merge_download_facts_on_latest(
                        latest,
                        covered_episodes=covered_episodes,
                        written_priorities=written_priorities,
                        base_update=update_data,
                    ),
                )
            else:
                applied_data = self.__apply_subscribe_update(
                    subscribe, update_data, persist=False
                )
            if applied_data:
                if subscribe.type == MediaType.MOVIE.value:
                    logger.info(
                        f"{mediainfo.title_year} 电影订阅 {subscribe.id} 记录下载事实："
                        f"mode=best_version:{subscribe.best_version}，"
                        f"current_priority={applied_data.get('current_priority', subscribe.current_priority)}"
                    )
                else:
                    season_desc = (
                        f"第 {subscribe.season} 季" if subscribe.season is not None else "全季"
                    )
                    logger.info(
                        f"{mediainfo.title_year} 订阅 {subscribe.id} {season_desc}记录下载事实："
                        f"mode=best_version:{subscribe.best_version},full:{subscribe.best_version_full}，"
                        f"covered_episodes={covered_episodes}，episode_priority={written_priorities}，"
                        f"confirmed_full_coverage_fallback={used_fallback}"
                    )
        return {
            "episodes": covered_episodes,
            "fields": list(applied_data),
            "updated": bool(applied_data),
        }

    def __record_version_download_facts(
        self,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        downloads: Optional[List[Context]],
        no_exists: Optional[Dict[Union[int, str], Dict[int, schemas.NotExistMediaInfo]]] = None,
        runtime_view: Optional[Subscribe] = None,
    ) -> None:
        """把本轮下载事实仅写入当前结算版本及实际有下载的版本，严禁覆写无关兄弟版本进度。"""
        downloads_by_rule: Dict[str, List[Context]] = {}
        for context in self._filter_main_downloads(subscribe, downloads):
            rule_id = getattr(context, "version_rule_id", None)
            if rule_id:
                downloads_by_rule.setdefault(str(rule_id), []).append(context)
        rules = expand_subscribe_version_rules(subscribe)
        runtime_rule_id = (
            str(getattr(runtime_view, "_version_rule_id", None))
            if runtime_view is not None and getattr(runtime_view, "_version_rule_id", None)
            else None
        )
        target_rule_ids = set(downloads_by_rule.keys())
        if runtime_rule_id:
            target_rule_ids.add(runtime_rule_id)
        if not target_rule_ids:
            if len(rules) == 1 and rules[0].get("id") is not None:
                target_rule_ids.add(str(rules[0].get("id")))
            else:
                return
        for rule in rules:
            rule_id = str(rule.get("id"))
            if rule_id not in target_rule_ids:
                continue
            view = build_subscribe_version_view(subscribe, rule)
            is_current_version = runtime_rule_id is not None and runtime_rule_id == rule_id
            if is_current_version:
                view.total_episode = runtime_view.total_episode
                if getattr(runtime_view, "decision_summary", None) is not None:
                    view.decision_summary = copy.deepcopy(runtime_view.decision_summary)
            version_downloads = downloads_by_rule.get(rule_id, [])
            if version_downloads:
                self.__record_subscribe_download_facts(
                    subscribe=view,
                    mediainfo=mediainfo,
                    downloads=version_downloads,
                    persist=False,
                )
            force_search = is_current_version and getattr(runtime_view, "_force_search", False)
            can_use_supplied_missing = is_current_version or (
                runtime_rule_id is None and len(target_rule_ids) == 1
            )
            version_missing = (
                None if (force_search or not can_use_supplied_missing) else no_exists
            )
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
                subscribe=view,
                no_exists=version_missing,
                touch_last_update=bool(version_downloads),
                scene="version_download",
                persist=False,
            )
            completed = self.is_subscribe_complete(view)
            self.__persist_version_progress(
                subscribe, rule_id, view, completed=completed, no_exists=version_missing,
            )

    def __finish_subscribe(self, subscribe: Subscribe, mediainfo: MediaInfo, meta: MetaBase) -> bool:
        """完成订阅并返回是否归档；暂停/待定态绝不归档，多版本仅在所有启用版本完成时归档。"""
        rules = expand_subscribe_version_rules(subscribe)
        if subscribe.version_rules:
            progress = subscribe.version_progress or {}
            if not rules:
                logger.info("订阅 %s 没有启用版本，不自动归档", subscribe.id)
                return False
            if not all(bool(progress.get(rule.get("id"), {}).get("completed")) for rule in rules):
                logger.info("订阅 %s 仍有启用版本未完成，不归档", subscribe.id)
                return False
        if subscribe.state in ("P", "S"):
            return False
        completion_event = eventmanager.send_event(
            ChainEventType.SubscribeCompletionCheck,
            SubscribeCompletionCheckEventData(subscribe=subscribe, mediainfo=mediainfo, meta=meta),
        )
        if completion_event and completion_event.event_data:
            completion_data: SubscribeCompletionCheckEventData = completion_event.event_data
            if completion_data.cancel:
                logger.info(f"{mediainfo.title_year} 完成被 [{completion_data.source}] 否决：{completion_data.reason}")
                return False
        msgstr = "订阅" if not _subscribe_state.is_best_version_enabled(subscribe) else "洗版"
        subscribeoper = SubscribeOper()
        if not subscribeoper.complete(subscribe.id, subscribe.to_dict()):
            logger.info(f"{mediainfo.title_year} 订阅（ID={subscribe.id}）已不存在或已被处理，跳过完成归档")
            return False
        logger.info(f"{mediainfo.title_year} 完成{msgstr}")
        link = (
            settings.MP_DOMAIN("#/subscribe/tv?tab=mysub")
            if mediainfo.type == MediaType.TV
            else settings.MP_DOMAIN("#/subscribe/movie?tab=mysub")
        )
        self.post_message(
            schemas.Notification(
                mtype=NotificationType.Subscribe,
                ctype=ContentType.SubscribeComplete,
                image=mediainfo.get_message_image(),
                link=link,
                username=subscribe.username,
            ),
            meta=meta,
            mediainfo=mediainfo,
            msgstr=msgstr,
            username=subscribe.username,
        )
        eventmanager.send_event(
            EventType.SubscribeComplete,
            {
                "subscribe_id": subscribe.id,
                "subscribe_info": subscribe.to_dict(),
                "mediainfo": mediainfo.to_dict(),
            },
        )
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

    async def _async_finish_subscribe(
        self,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        meta: MetaBase,
        db: Any,
        *,
        event_mgr: Any = None,
    ) -> bool:
        """异步完成并归档订阅，用于 PUT 调整多版本规则后剩余启用版本均已满足完成态时自动收口。"""
        rules = expand_subscribe_version_rules(subscribe)
        if subscribe.version_rules:
            progress = subscribe.version_progress or {}
            if not rules:
                return False
            if not all(bool(progress.get(str(rule.get("id")), {}).get("completed")) for rule in rules):
                return False
        if subscribe.state in ("P", "S"):
            return False
        active_event_mgr = event_mgr or eventmanager
        completion_event = await active_event_mgr.async_send_event(
            ChainEventType.SubscribeCompletionCheck,
            SubscribeCompletionCheckEventData(subscribe=subscribe, mediainfo=mediainfo, meta=meta),
        )
        if completion_event and completion_event.event_data:
            completion_data: SubscribeCompletionCheckEventData = completion_event.event_data
            if completion_data.cancel:
                logger.info(f"{mediainfo.title_year} 完成被 [{completion_data.source}] 否决：{completion_data.reason}")
                return False
        oper = SubscribeOper(db)
        async with self.async_subscribe_lock(subscribe.id) as locked:
            if not locked:
                logger.warning(f"订阅 {subscribe.id} 异步归档获取写锁超时，跳过")
                return False
            latest = await oper.async_get(subscribe.id)
            if latest is not None and hasattr(db, "refresh"):
                try:
                    await db.refresh(latest)
                except Exception:
                    pass
            if latest is None or getattr(latest, "state", None) in ("P", "S"):
                return False
            if getattr(latest, "version_rules", None):
                latest_rules = expand_subscribe_version_rules(latest)
                latest_progress = getattr(latest, "version_progress", None) or {}
                if not latest_rules or not all(
                    bool(latest_progress.get(str(rule.get("id")), {}).get("completed"))
                    and self.is_subscribe_complete(build_subscribe_version_view(latest, rule))
                    for rule in latest_rules
                ):
                    return False
            msgstr = "订阅" if not _subscribe_state.is_best_version_enabled(latest) else "洗版"
            subscribe_snapshot = latest.to_dict()
            archived = await oper.async_complete(latest.id, subscribe_snapshot)
        if not archived:
            return False
        logger.info(f"{mediainfo.title_year} 完成{msgstr}")
        link = (
            settings.MP_DOMAIN("#/subscribe/tv?tab=mysub")
            if mediainfo.type == MediaType.TV
            else settings.MP_DOMAIN("#/subscribe/movie?tab=mysub")
        )
        notification = schemas.Notification(
            mtype=NotificationType.Subscribe,
            ctype=ContentType.SubscribeComplete,
            image=mediainfo.get_message_image(),
            link=link,
            username=subscribe_snapshot.get("username"),
        )
        if getattr(self, "messageoper", None) is not None or "async_post_message" in getattr(self, "__dict__", {}):
            await self.async_post_message(
                notification,
                meta=meta,
                mediainfo=mediainfo,
                msgstr=msgstr,
                username=subscribe_snapshot.get("username"),
            )
        else:
            self.post_message(
                notification,
                meta=meta,
                mediainfo=mediainfo,
                msgstr=msgstr,
                username=subscribe_snapshot.get("username"),
            )
        await active_event_mgr.async_send_event(
            EventType.SubscribeComplete,
            {
                "subscribe_id": subscribe_snapshot.get("id", subscribe.id),
                "subscribe_info": subscribe_snapshot,
                "mediainfo": mediainfo.to_dict(),
            },
        )
        MoviePilotServerHelper.sub_done_async({
            "tmdbid": mediainfo.tmdb_id,
            "doubanid": mediainfo.douban_id,
            "bangumiid": mediainfo.bangumi_id,
            "anilistid": mediainfo.anilist_id,
            "media_source": subscribe_snapshot.get("media_source"),
            "media_id": subscribe_snapshot.get("media_id"),
            "season": subscribe_snapshot.get("season"),
        })
        return True

    # ------------------------------------------------------------------
    # 聊天机器人 /subscribes 交互薄转发入口（实际逻辑在 _subscribe_interaction）
    # ------------------------------------------------------------------

    def remote_list(
        self,
        arg_str: str = "",
        channel: MessageChannel = None,
        userid: Union[str, int] = None,
        source: Optional[str] = None,
    ):
        """/subscribes 统一入口。"""
        return _subscribe_interaction.remote_list(
            self,
            arg_str=arg_str,
            channel=channel,
            userid=userid,
            source=source,
            subscribe_oper_cls=SubscribeOper,
        )

    @staticmethod
    def parse_callback(callback_data: str) -> Optional[Tuple[str, str]]:
        """解析 /subscribes 按钮回调。"""
        return _subscribe_interaction.parse_callback(callback_data)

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
        """处理 /subscribes 按钮交互。"""
        return _subscribe_interaction.handle_callback_interaction(
            self,
            callback_data=callback_data,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
            subscribe_oper_cls=SubscribeOper,
        )

    def handle_text_interaction(
        self,
        channel: MessageChannel,
        source: str,
        userid: Union[str, int],
        username: str,
        text: str,
    ) -> bool:
        """处理 /subscribes 文本补充输入。"""
        return _subscribe_interaction.handle_text_interaction(
            self,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            text=text,
            subscribe_oper_cls=SubscribeOper,
            event_mgr=eventmanager,
            server_helper=MoviePilotServerHelper,
        )

    @staticmethod
    def _format_subscribe_progress(subscribe: Subscribe) -> str:
        """构造订阅的季和进度说明。"""
        return _subscribe_interaction.format_subscribe_progress(subscribe)

    @staticmethod
    def _format_subscribe_state(state: Optional[str]) -> str:
        """构造订阅状态显示文本。"""
        return _subscribe_interaction.format_subscribe_state(state)

    def _delete_subscribes(self, arg_str: str) -> Tuple[bool, str]:
        """批量删除订阅。"""
        return _subscribe_interaction.delete_subscribes(
            arg_str,
            subscribe_oper_cls=SubscribeOper,
            event_mgr=eventmanager,
            server_helper=MoviePilotServerHelper,
            subscribe_lock_fn=self.subscribe_lock,
        )

    def remote_delete(
        self,
        arg_str: str,
        channel: MessageChannel,
        userid: Union[str, int] = None,
        source: Optional[str] = None,
    ):
        """删除订阅。"""
        return _subscribe_interaction.remote_delete(
            self,
            arg_str=arg_str,
            channel=channel,
            userid=userid,
            source=source,
            subscribe_oper_cls=SubscribeOper,
            event_mgr=eventmanager,
            server_helper=MoviePilotServerHelper,
        )

    # ------------------------------------------------------------------
    # 事件监听：整理完成 / 整理失败 / 站点删除
    # ------------------------------------------------------------------

    @eventmanager.register(EventType.TransferComplete)
    def check_transfer_complete(self, event: Event) -> None:
        """
        整理入库成功后同步电视剧订阅的已入库集数与缺失进度。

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
        event_episode_group = _normalize_optional_text(getattr(mediainfo, "episode_group", None))
        content_variant = _subscribe_state.resolve_context_content_variant(meta)
        source_title = getattr(meta, "org_string", None) or getattr(meta, "title", None) or ""
        source_subtitle = getattr(meta, "subtitle", None) or ""
        transferred_episodes = {
            int(episode)
            for episode in meta.episode_list
            if not isinstance(episode, bool) and str(episode).isdigit() and int(episode) >= 0
        }
        if not transferred_episodes:
            return
        if not self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
            logger.warning(f"整理入库同步订阅进度获取锁超时，跳过：{mediainfo.title_year}")
            return
        subscribeoper = SubscribeOper()
        try:
            subscribes = subscribeoper.list("R,N,P")
            for subscribe in subscribes:
                if subscribe.type != MediaType.TV.value or subscribe.season != season:
                    continue
                if _normalize_optional_text(getattr(subscribe, "episode_group", None)) != event_episode_group:
                    continue
                if (
                    getattr(subscribe, "skip_library_check", 0)
                    or _subscribe_state.is_best_version_enabled(subscribe)
                    or getattr(subscribe, "version_rules", None)
                ):
                    continue
                if not _media_identities_match(subscribe, mediainfo):
                    continue
                if content_variant and _subscribe_state.is_variant_companion_transfer(
                    subscribe,
                    content_variant=content_variant,
                    transferred_episodes=transferred_episodes,
                ):
                    logger.info(
                        f"订阅 {subscribe.name} 已开启包含衍生，衍生内容（{content_variant}）"
                        f"入库不扣减正片集数进度：{sorted(transferred_episodes)}"
                    )
                    continue
                if content_variant and not _subscribe_state.subscription_allows_content_variant(
                    subscribe,
                    content_variant=content_variant,
                    source_title=source_title,
                    subtitle=source_subtitle,
                ):
                    logger.info(
                        f"跳过将内容变体（{content_variant}）交付集号 {sorted(transferred_episodes)} "
                        f"同步至正片订阅 {subscribe.name}"
                    )
                    continue
                with _enter_subscribe_log_context(subscribe.id), self.subscribe_lock(subscribe.id) as sub_locked:
                    if not sub_locked:
                        logger.warning(f"整理入库同步订阅 {subscribe.id} 获取写锁超时，跳过")
                        continue
                    latest = self._reload_subscribe_for_write(subscribeoper, subscribe)
                    if latest is None or latest.state == "S":
                        continue
                    if _normalize_optional_text(getattr(latest, "episode_group", None)) != event_episode_group:
                        continue
                    if (
                        getattr(latest, "skip_library_check", 0)
                        or _subscribe_state.is_best_version_enabled(latest)
                        or getattr(latest, "version_rules", None)
                    ):
                        continue
                    if content_variant and _subscribe_state.is_variant_companion_transfer(
                        latest,
                        content_variant=content_variant,
                        transferred_episodes=transferred_episodes,
                    ):
                        logger.info(
                            f"订阅 {latest.name} 已开启包含衍生，衍生内容（{content_variant}）"
                            f"入库不扣减正片集数进度：{sorted(transferred_episodes)}"
                        )
                        continue
                    if content_variant and not _subscribe_state.subscription_allows_content_variant(
                        latest,
                        content_variant=content_variant,
                        source_title=source_title,
                        subtitle=source_subtitle,
                    ):
                        logger.info(
                            f"跳过将内容变体（{content_variant}）交付集号 {sorted(transferred_episodes)} "
                            f"同步至正片订阅 {latest.name}"
                        )
                        continue
                    update_data, should_finish = _subscribe_state.compute_transfer_complete_update(
                        latest, mediainfo, season, transferred_episodes
                    )
                    if not update_data:
                        continue
                    old_subscribe_info = latest.to_dict()
                    subscribeoper.update(latest.id, update_data)
                    for key, value in update_data.items():
                        setattr(latest, key, value)
                        if latest is not subscribe:
                            setattr(subscribe, key, value)
                    logger.info(
                        f"订阅 {latest.name} 第{latest.season}季入库进度已更新："
                        f"已入库 {len(update_data['note'])} 集，缺失 {latest.lack_episode or 0} 集"
                    )
                    if update_data.get("lack_episode") == 0 and (getattr(latest, "total_episode", None) or 0) > 0:
                        eventmanager.send_event(
                            EventType.SubscribeModified,
                            SubscribeModifiedEventData(
                                subscribe_id=latest.id,
                                old_subscribe_info=old_subscribe_info,
                                subscribe_info=latest.to_dict(),
                                scene="transfer",
                            ),
                        )
                        if should_finish:
                            self.__finish_subscribe(
                                subscribe=latest, mediainfo=mediainfo, meta=meta
                            )
        except Exception as err:
            logger.warning(f"整理入库后同步订阅进度失败：{mediainfo.title_year}，{err}")
        finally:
            self._rlock.release()

    @eventmanager.register(EventType.TransferFailed)
    def check_transfer_failed(self, event: Event) -> None:
        """
        监听媒体整理失败事件，撤回未归档订阅中对应集号的已完成标记并重算缺失集数。

        :param event: 整理失败事件，包含媒体信息、识别元数据、整理结果与下载哈希
        """
        if not event or not isinstance(event.event_data, dict):
            return
        event_data = event.event_data
        mediainfo = event_data.get("mediainfo")
        meta = event_data.get("meta")
        transferinfo = event_data.get("transferinfo")
        if transferinfo and getattr(transferinfo, "success", False):
            return

        download_hash = event_data.get("download_hash")
        download_history = event_data.get("download_history")
        if download_history is None and download_hash:
            try:
                download_history = DownloadHistoryOper().get_by_hash(download_hash)
            except Exception as err:
                logger.debug(f"查询整理失败种子下载历史失败：{download_hash}，{err}")

        if not isinstance(mediainfo, MediaInfo):
            mediainfo = _subscribe_state.build_fallback_transfer_failed_mediainfo(
                download_history=download_history,
                meta=meta,
            )
            if not isinstance(mediainfo, MediaInfo):
                return

        season, failed_episodes = _subscribe_state.resolve_transfer_failed_season_episodes(
            mediainfo=mediainfo,
            meta=meta,
            download_history=download_history,
        )
        if not failed_episodes:
            return

        fail_message = getattr(transferinfo, "message", None) or "未知原因"
        target_version_rule_id = (
            str(download_history.version_rule_id)
            if download_history and getattr(download_history, "version_rule_id", None)
            else None
        )
        history_group = (
            _normalize_optional_text(getattr(download_history, "episode_group", None))
            if download_history is not None
            else None
        )
        event_episode_group = (
            history_group
            if history_group is not None
            else _normalize_optional_text(getattr(mediainfo, "episode_group", None))
        )
        raw_target_sub_id = (
            getattr(download_history, "subscribe_id", None)
            if download_history is not None
            else None
        )
        target_subscribe_id = (
            int(raw_target_sub_id)
            if raw_target_sub_id is not None
            and not isinstance(raw_target_sub_id, bool)
            and str(raw_target_sub_id).isdigit()
            else None
        )

        if not self._rlock.acquire(blocking=True, timeout=self._LOCK_TIMOUT):
            logger.warning(f"整理失败回滚订阅进度获取锁超时，跳过：{mediainfo.title_year}")
            return
        subscribeoper = SubscribeOper()
        try:
            subscribes = subscribeoper.list("R,N,P")
            for subscribe in subscribes:
                if target_subscribe_id is not None and subscribe.id != target_subscribe_id:
                    continue
                if subscribe.type != mediainfo.type.value:
                    continue
                if mediainfo.type == MediaType.TV and subscribe.season != season:
                    continue
                if not getattr(subscribe, "version_rules", None) and (
                    _normalize_optional_text(getattr(subscribe, "episode_group", None))
                    != event_episode_group
                ):
                    continue
                if not _media_identities_match(subscribe, mediainfo):
                    continue

                with _enter_subscribe_log_context(subscribe.id), self.subscribe_lock(subscribe.id) as sub_locked:
                    if not sub_locked:
                        logger.warning(f"整理失败回滚订阅 {subscribe.id} 获取写锁超时，跳过")
                        continue
                    latest = self._reload_subscribe_for_write(subscribeoper, subscribe)
                    if latest is None or latest.state == "S":
                        continue

                    if getattr(latest, "version_rules", None):
                        version_progress, rolled_versions = _subscribe_state.compute_transfer_failed_version_rollback(
                            latest,
                            mediainfo,
                            failed_episodes,
                            target_version_rule_id,
                            event_episode_group=event_episode_group,
                            meta=meta,
                            enforce_episode_group=True,
                        )
                        if version_progress is not None:
                            old_subscribe_info = latest.to_dict()
                            subscribeoper.update(latest.id, {"version_progress": version_progress})
                            latest.version_progress = version_progress
                            if latest is not subscribe:
                                subscribe.version_progress = version_progress
                            logger.warning(
                                f"订阅 {latest.name}（ID={latest.id}）整理失败（{fail_message}），"
                                f"已撤回多版本已完成标记 {rolled_versions} 并重算缺失集数（原种子保持终态防重复整理死循环）"
                            )
                            eventmanager.send_event(
                                EventType.SubscribeModified,
                                SubscribeModifiedEventData(
                                    subscribe_id=latest.id,
                                    old_subscribe_info=old_subscribe_info,
                                    subscribe_info=latest.to_dict(),
                                    scene="transfer_failed",
                                ),
                            )
                        continue

                    if (
                        _normalize_optional_text(getattr(latest, "episode_group", None))
                        != event_episode_group
                    ):
                        continue

                    update_data, rolled_back = _subscribe_state.compute_transfer_failed_single_rollback(
                        latest, mediainfo, failed_episodes
                    )
                    if not update_data:
                        continue
                    old_subscribe_info = latest.to_dict()
                    subscribeoper.update(latest.id, update_data)
                    for key, value in update_data.items():
                        setattr(latest, key, value)
                        if latest is not subscribe:
                            setattr(subscribe, key, value)
                    logger.warning(
                        f"订阅 {latest.name}（ID={latest.id}，第{latest.season}季）集号 {rolled_back} "
                        f"整理失败（{fail_message}），已撤回已完成标记，缺失集数更新为 {latest.lack_episode} "
                        f"（原种子保持终态防重复整理死循环）"
                    )
                    eventmanager.send_event(
                        EventType.SubscribeModified,
                        SubscribeModifiedEventData(
                            subscribe_id=latest.id,
                            old_subscribe_info=old_subscribe_info,
                            subscribe_info=latest.to_dict(),
                            scene="transfer_failed",
                        ),
                    )
        except Exception as err:
            logger.warning(f"整理失败后回滚订阅进度异常：{mediainfo.title_year}，{err}")
        finally:
            self._rlock.release()

    @eventmanager.register(EventType.SiteDeleted)
    def remove_site(self, event: Event):
        """从订阅顶层站点与多版本 ``version_rules[*].settings.sites`` 中同步移除已删除站点。"""
        if not event:
            return
        event_data = event.event_data or {}
        site_id = event_data.get("site_id")
        if not site_id:
            return
        config_oper = SystemConfigOper()
        if site_id == "*":
            config_oper.set(SystemConfigKey.RssSites, [])
        else:
            selected_sites = config_oper.get(SystemConfigKey.RssSites) or []
            if site_id in selected_sites:
                selected_sites.remove(site_id)
                config_oper.set(SystemConfigKey.RssSites, selected_sites)

        subscribeoper = SubscribeOper()
        for subscribe in subscribeoper.list():
            with self.subscribe_lock(subscribe.id) as locked:
                if not locked:
                    continue
                latest = self._reload_subscribe_for_write(subscribeoper, subscribe)
                if latest is None:
                    continue
                update_data = _subscribe_state.strip_site_from_subscribe(latest, site_id)
                if update_data:
                    subscribeoper.update(latest.id, update_data)

    # ------------------------------------------------------------------
    # 默认配置、参数解析与文件统计薄委托
    # ------------------------------------------------------------------

    @staticmethod
    def __get_default_subscribe_config(mtype: MediaType, default_config_key: str) -> Any:
        """获取默认订阅配置；非电影/电视剧类型或损坏配置安全返回 None，且不吞掉显式 0。"""
        if mtype == MediaType.TV:
            default_subscribe_key = SystemConfigKey.DefaultTvSubscribeConfig.value
        elif mtype == MediaType.MOVIE:
            default_subscribe_key = SystemConfigKey.DefaultMovieSubscribeConfig.value
        else:
            return None

        if hasattr(settings, default_subscribe_key):
            value = getattr(settings, default_subscribe_key)
        else:
            value = SystemConfigOper().get(default_subscribe_key)

        if not isinstance(value, dict):
            return None
        result = value.get(default_config_key)
        if result is None or result == "":
            return None
        return result

    @staticmethod
    def get_params(subscribe: Subscribe):
        """获取订阅默认参数，并将存量或默认配置中的枚举短标签规范化为等价正则。"""
        default_rule = SystemConfigOper().get(SystemConfigKey.SubscribeDefaultParams) or {}
        tv_size = default_rule.get("tv_size")
        movie_size = default_rule.get("movie_size")
        size = default_rule.get("size")
        if not size:
            sub_type = getattr(subscribe, "type", None)
            if sub_type == MediaType.TV.value:
                size = tv_size
            elif sub_type == MediaType.MOVIE.value:
                size = movie_size
        return {
            key: value
            for key, value in {
                "include": subscribe.include or default_rule.get("include"),
                "exclude": subscribe.exclude or default_rule.get("exclude"),
                "quality": normalize_filter_pattern("quality", subscribe.quality or default_rule.get("quality")),
                "resolution": normalize_filter_pattern("resolution", subscribe.resolution or default_rule.get("resolution")),
                "effect": normalize_filter_pattern("effect", subscribe.effect or default_rule.get("effect")),
                "size": size,
                "tv_size": tv_size,
                "movie_size": movie_size,
                "min_seeders": default_rule.get("min_seeders"),
                "min_seeders_time": default_rule.get("min_seeders_time"),
            }.items()
            if value is not None
        }

    def subscribe_files_info(self, subscribe: Subscribe) -> Optional[schemas.SubscrbieInfo]:
        """查询订阅相关的下载与媒体库文件统计详情。"""
        return _subscribe_files.build_subscribe_files_info(
            self,
            subscribe,
            tmdb_chain_cls=TmdbChain,
            download_history_oper_cls=DownloadHistoryOper,
            mediaserver_chain_cls=MediaServerChain,
            mediaserver_helper_cls=MediaServerHelper,
            subscribe_model_cls=Subscribe,
        )

    @staticmethod
    def _match_episode_bucket(
        subscribe: Subscribe,
        episodes: Dict[int, schemas.SubscribeEpisodeInfo],
        filepath: str,
        *,
        is_tv: bool,
    ) -> List[schemas.SubscribeEpisodeInfo]:
        """根据文件路径解析季集并返回匹配的分集条目列表。"""
        return _subscribe_files.match_episode_bucket(
            subscribe, episodes, filepath, is_tv=is_tv
        )

    # ------------------------------------------------------------------
    # 媒体缺失检测与总集数刷新
    # ------------------------------------------------------------------

    def check_and_handle_existing_media(
        self,
        subscribe: Subscribe,
        meta: MetaBase,
        mediainfo: MediaInfo,
        mediakey: Union[str, int],
        *,
        defer_finish_for_variants: bool = False,
    ):
        """
        检查媒体是否已经存在，并根据情况执行相应的操作。

        :param subscribe: 订阅信息对象
        :param meta: 媒体元数据
        :param mediainfo: 媒体信息
        :param mediakey: 媒体标识符
        :param defer_finish_for_variants: 正片已全齐但开启包含衍生时延迟归档，待当轮衍生补齐后再结算
        :return: (exist_flag, no_exists)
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
            if defer_finish_for_variants:
                logger.info(
                    f"{mediainfo.title_year} 正片已全部下载，当前订阅开启包含衍生，将继续本轮衍生补齐后再结算"
                )
                return True, no_exists
            logger.info(f"{mediainfo.title_year} 已全部下载")
            if not getattr(subscribe, "_version_rule_id", None):
                self.finish_subscribe_or_not(subscribe=subscribe, meta=meta, mediainfo=mediainfo, force=True)
            return True, no_exists

        return False, no_exists

    def resolve_subscribe_missing(
        self,
        subscribe: Subscribe,
        meta: MetaBase,
        mediainfo: MediaInfo,
        mediakey: Optional[Union[str, int]] = None,
        best_version_accept_downloaded: bool = False,
    ):
        """
        按主程序订阅口径查询当前目标是否仍有缺失，不推进订阅状态。

        该方法只组合媒体库缺集、订阅范围、下载历史和洗版优先级，用于外部策略在
        完成前复用主程序“还要不要搜索/下载”的判断口径。
        """
        mediakey = mediakey or _subscribe_media_key(subscribe)
        season_eps = (
            list((getattr(mediainfo, "seasons", None) or {}).get(subscribe.season) or [])
            if subscribe.season is not None
            else None
        )
        if season_eps:
            subscribe._season_episodes = season_eps
        effective_total_episode = self.__resolve_effective_total_episode(subscribe, mediainfo)
        best_version_active = _subscribe_state.is_best_version_enabled(subscribe)

        _version_rules = subscribe.version_rules or []
        _keep_version_view = len(_version_rules) > 1 or getattr(subscribe, "skip_library_check", 0)
        if getattr(subscribe, "_version_rule_id", None) and not best_version_active and _keep_version_view:
            if meta.type == MediaType.TV:
                target_episodes = _subscribe_state.get_best_version_target_episodes(
                    subscribe,
                    total_episode=effective_total_episode,
                    season_episodes=season_eps,
                )
                if not target_episodes:
                    start_episode = _subscribe_state._resolve_start_episode(subscribe.start_episode)
                    logger.warning(
                        f"订阅 {subscribe.name} 开始集数({start_episode})大于总集数({effective_total_episode})或总集数无效，暂不判定完成"
                    )
                    return False, {}
                start_episode = target_episodes[0]
                downloaded_episodes = set(self.__get_downloaded(subscribe) or [])
                pending_episodes = [
                    episode
                    for episode in target_episodes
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

        if not best_version_active:
            if getattr(subscribe, "skip_library_check", 0):
                downloaded_episodes = set(self.__get_downloaded(subscribe) or [])
                downloaded_by_season = (
                    self.__get_downloaded_by_season(subscribe) if subscribe.season is None else {}
                )
                return _subscribe_state.resolve_skip_library_missing(
                    subscribe=subscribe,
                    meta=meta,
                    mediainfo=mediainfo,
                    mediakey=mediakey,
                    effective_total_episode=effective_total_episode,
                    downloaded_episodes=downloaded_episodes,
                    downloaded_by_season=downloaded_by_season,
                )
            totals = {subscribe.season: effective_total_episode} if (
                subscribe.season is not None and effective_total_episode
            ) else {}
            start_episodes_map = (
                {subscribe.season: subscribe.start_episode}
                if subscribe.season is not None and subscribe.start_episode is not None
                else None
            )
            download_chain = DownloadChain()
            try:
                exist_flag, no_exists = download_chain.get_no_exists_info(
                    meta=meta,
                    mediainfo=mediainfo,
                    totals=totals,
                    totals_are_episode_numbers=bool(subscribe.manual_total_episode),
                    raise_on_query_failure=True,
                    start_episodes=start_episodes_map,
                )
            except TypeError as err:
                if "start_episodes" not in str(err):
                    raise
                exist_flag, no_exists = download_chain.get_no_exists_info(
                    meta=meta,
                    mediainfo=mediainfo,
                    totals=totals,
                    totals_are_episode_numbers=bool(subscribe.manual_total_episode),
                    raise_on_query_failure=True,
                )
        elif meta.type != MediaType.TV and self.__is_best_version_complete(subscribe):
            return True, {}
        else:
            exist_flag = False
            if meta.type == MediaType.TV:
                target_episodes = _subscribe_state.get_best_version_target_episodes(
                    subscribe,
                    total_episode=effective_total_episode,
                    season_episodes=season_eps,
                )
                if not target_episodes:
                    start_episode = _subscribe_state._resolve_start_episode(subscribe.start_episode)
                    logger.warning(
                        f"订阅 {subscribe.name} 洗版开始集数({start_episode})大于总集数({effective_total_episode})或总集数无效，暂不判定完成"
                    )
                    return False, {}
                start_episode = target_episodes[0]
                if self.__is_full_best_version_enabled(subscribe):
                    if self.__is_best_version_complete(subscribe):
                        return True, {}
                    pending_episodes = []
                elif best_version_accept_downloaded:
                    downloaded = set(
                        self.__get_downloaded_best_version_episodes(
                            subscribe, total_episode=effective_total_episode
                        )
                    )
                    pending_episodes = [
                        episode
                        for episode in target_episodes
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
                            start_episode=start_episode,
                            require_complete_coverage=self.__is_full_best_version_enabled(subscribe),
                        )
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
                subscribe_name=f"{subscribe.name} {meta.season}",
                no_exists=no_exists,
                mediakey=mediakey,
                begin_season=meta.begin_season,
                total_episode=effective_total_episode,
                start_episode=subscribe.start_episode,
                downloaded_episodes=downloaded,
                season_episodes=season_eps,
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
        target_start = _subscribe_state._resolve_start_episode(subscribe.start_episode)
        snapshot = copy.copy(subscribe)
        snapshot.total_episode = old_total
        try:
            satisfied, no_exists = self.resolve_subscribe_missing(
                subscribe=snapshot,
                meta=meta,
                mediainfo=mediainfo,
                mediakey=target_key,
                best_version_accept_downloaded=_subscribe_state.is_best_version_enabled(subscribe),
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
            scope_matches = (
                missing_info.season == target_season
                and missing_info.start_episode == target_start
                and missing_info.total_episode == old_total
            )
            episodes = missing_info.episodes
        except AttributeError:
            return candidate_total
        if not scope_matches:
            return candidate_total
        if not isinstance(episodes, list) or not episodes:
            return candidate_total
        if any(
            isinstance(episode, bool)
            or not isinstance(episode, int)
            or episode < target_start
            or episode > old_total
            for episode in episodes
        ):
            return candidate_total

        confirmed = set(range(target_start, old_total + 1)).difference(episodes)
        return max(candidate_total, max(confirmed) if confirmed else 0)

    @staticmethod
    def _build_episodes_refresh_event_data(
        current_total: int,
        season: Optional[int],
        *,
        mediainfo: Optional[MediaInfo] = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
        subscribe_id: Optional[int] = None,
        scene: Optional[str] = None,
    ) -> SubscribeEpisodesRefreshEventData:
        """构造订阅总集数推算事件数据。"""
        return SubscribeEpisodesRefreshEventData(
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
            media_source=media_source,
            media_id=media_id,
            season=season,
            mediainfo=mediainfo,
            current_total_episode=current_total,
            subscribe_id=subscribe_id,
            scene=scene,
        )

    @staticmethod
    def _resolve_episodes_refresh_result(event: Any, current_total: int) -> int:
        """从总集数推算事件响应中提取不低于当前值的最终总集数。"""
        if event and event.event_data:
            result: SubscribeEpisodesRefreshEventData = event.event_data
            if result.updated and result.total_episode:
                result.total_episode = max(current_total or 0, result.total_episode)
                return result.total_episode
        return current_total

    @staticmethod
    def __apply_episodes_refresh(
        current_total: int,
        season: Optional[int],
        *,
        mediainfo: Optional[MediaInfo] = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
        subscribe_id: Optional[int] = None,
        scene: Optional[str] = None,
    ) -> int:
        """发送订阅总集数推算事件，允许外部把当前数据源识别到的季总集数向上覆盖。"""
        event_data = SubscribeChain._build_episodes_refresh_event_data(
            current_total,
            season,
            mediainfo=mediainfo,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
            media_source=media_source,
            media_id=media_id,
            subscribe_id=subscribe_id,
            scene=scene,
        )
        event = eventmanager.send_event(ChainEventType.SubscribeEpisodesRefresh, event_data)
        return SubscribeChain._resolve_episodes_refresh_result(event, current_total)

    @staticmethod
    async def __async_apply_episodes_refresh(
        current_total: int,
        season: Optional[int],
        *,
        mediainfo: Optional[MediaInfo] = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
        subscribe_id: Optional[int] = None,
        scene: Optional[str] = None,
    ) -> int:
        """__apply_episodes_refresh 的异步版本。"""
        event_data = SubscribeChain._build_episodes_refresh_event_data(
            current_total,
            season,
            mediainfo=mediainfo,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
            media_source=media_source,
            media_id=media_id,
            subscribe_id=subscribe_id,
            scene=scene,
        )
        event = await eventmanager.async_send_event(ChainEventType.SubscribeEpisodesRefresh, event_data)
        return SubscribeChain._resolve_episodes_refresh_result(event, current_total)

    def __refresh_total_episode_before_completion(
        self,
        subscribe: Subscribe,
        mediainfo: MediaInfo,
        meta: Optional[MetaBase] = None,
        mediakey: Optional[Union[str, int]] = None,
    ) -> None:
        """在完成判断前，按最新识别结果兜底修正订阅总集数，防止旧总集数导致误完成。"""
        if subscribe.type != MediaType.TV.value:
            return
        if subscribe.manual_total_episode:
            return
        if subscribe.season is None:
            return

        current_total_episode = len((mediainfo.seasons or {}).get(subscribe.season) or [])
        new_total_episode = self.__apply_episodes_refresh(
            current_total_episode,
            season=subscribe.season,
            mediainfo=mediainfo,
            tmdbid=subscribe.tmdbid,
            doubanid=subscribe.doubanid,
            bangumiid=subscribe.bangumiid,
            anilistid=subscribe.anilistid,
            media_source=subscribe.media_source,
            media_id=subscribe.media_id,
            subscribe_id=subscribe.id,
            scene="precheck",
        )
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
        version_rule_id = getattr(subscribe, "_version_rule_id", None)
        parent = getattr(subscribe, "_version_parent", None)
        for key, value in update_data.items():
            setattr(subscribe, key, value)
        subscribe.last_update = now
        subscribeoper = SubscribeOper()
        if version_rule_id and parent is not None:
            is_single_same_group = (
                len(parent.version_rules or []) == 1
                and _normalize_optional_text(subscribe.episode_group)
                == _normalize_optional_text(parent.episode_group)
            )
            with self.subscribe_lock(parent.id) as locked:
                if not locked:
                    logger.warning(f"订阅 {parent.id} 预检查更新总集数获取写锁超时，跳过")
                    return
                latest_parent = self._reload_subscribe_for_write(subscribeoper, parent)
                if latest_parent is None:
                    return
                if is_single_same_group:
                    subscribeoper.update(latest_parent.id, {"total_episode": new_total_episode})
                    latest_parent.total_episode = new_total_episode
                    parent.total_episode = new_total_episode
                else:
                    base_progress = getattr(latest_parent, "version_progress", None)
                    if not isinstance(base_progress, dict):
                        base_progress = getattr(parent, "version_progress", None) or {}
                    progress = copy.deepcopy(base_progress)
                    entry = dict(progress.get(str(version_rule_id)) or {})
                    entry["total_episode"] = new_total_episode
                    entry["episode_group"] = _normalize_optional_text(subscribe.episode_group)
                    entry["lack_episode"] = subscribe.lack_episode
                    entry["last_update"] = now
                    if _subscribe_state.is_best_version_enabled(subscribe):
                        entry["episode_priority"] = copy.deepcopy(subscribe.episode_priority or {})
                        entry["current_priority"] = subscribe.current_priority
                    progress[str(version_rule_id)] = entry
                    subscribeoper.update(latest_parent.id, {"version_progress": progress})
                    latest_parent.version_progress = progress
                    parent.version_progress = progress
        else:
            with self.subscribe_lock(subscribe.id) as locked:
                if not locked:
                    logger.warning(f"订阅 {subscribe.id} 预检查更新总集数获取写锁超时，跳过")
                    return
                latest = self._reload_subscribe_for_write(subscribeoper, subscribe)
                if latest is None:
                    return
                subscribeoper.update(latest.id, update_data)
        logger.info(
            f"订阅 {subscribe.name} 第{subscribe.season}季 总集数更新为 {new_total_episode}，"
            f"缺失集数更新为 {subscribe.lack_episode}"
        )

    # ------------------------------------------------------------------
    # 从 API Entrypoint 下沉的订阅业务编排方法
    # ------------------------------------------------------------------

    @staticmethod
    def prepare_create_payload(
        subscribe_in: schemas.Subscribe,
        *,
        is_superuser: bool,
        username: str,
    ) -> Tuple[Optional[MediaType], Optional[str], Optional[str], dict]:
        """预处理公共新增订阅请求载荷：拆分非 TMDB 季标题、裁剪系统与特权字段、同步版本模式并校验路径。"""
        return _subscribe_state.prepare_create_subscribe_payload(
            subscribe_in, is_superuser=is_superuser, username=username
        )

    @staticmethod
    def build_subscribe_event_payload(subscribe: Subscribe) -> dict:
        """从 ORM 已加载字段构造订阅事件快照，避免异步接口里属性懒加载触发隐式 IO。"""
        values = subscribe.__dict__
        return {column.name: values.get(column.name) for column in subscribe.__table__.columns}

    async def async_update_subscribe(
        self,
        subscribe_in: schemas.Subscribe,
        db: Any,
        *,
        event_mgr: Any = None,
    ) -> Tuple[bool, Optional[str]]:
        """
        异步更新订阅配置：执行路径预校验、细粒度加锁、版本迁移与总集数/缺失集派生，并在锁外发送变更事件。

        :param subscribe_in: 待更新的订阅 schema
        :param db: 异步数据库会话
        :param event_mgr: 事件管理器，默认使用全局 eventmanager
        :return: (是否成功, 失败提示消息)
        """
        subscribe_dict = subscribe_in.to_public_write_payload(exclude_unset=True)
        if "name" in subscribe_dict and not str(subscribe_dict["name"] or "").strip():
            subscribe_dict.pop("name", None)
        try:
            _normalize_and_validate_save_paths(subscribe_dict)
        except ValueError as err:
            return False, str(err)

        oper = SubscribeOper(db)
        async with self.async_subscribe_lock(subscribe_in.id) as locked:
            if not locked:
                logger.warning(f"更新订阅 {subscribe_in.id} 获取写锁超时")
                return False, None
            subscribe = await oper.async_get(subscribe_in.id)
            if not subscribe:
                return False, "订阅不存在"
            old_subscribe_dict = subscribe.to_dict()
            final_payload = prepare_update_subscribe_fields(
                subscribe, subscribe_in, subscribe_dict
            )
            await oper.async_update_record(subscribe, final_payload)
            updated_subscribe = await oper.async_get(subscribe_in.id)
            updated_subscribe_dict = updated_subscribe.to_dict() if updated_subscribe else {}

        active_event_mgr = event_mgr or eventmanager
        await active_event_mgr.async_send_event(
            EventType.SubscribeModified,
            SubscribeModifiedEventData(
                subscribe_id=subscribe_in.id,
                old_subscribe_info=old_subscribe_dict,
                subscribe_info=updated_subscribe_dict,
                scene="update",
            ).to_dict(),
        )
        fields_set = getattr(subscribe_in, "model_fields_set", set()) or set()
        if (
            "version_rules" in fields_set
            and updated_subscribe is not None
            and getattr(updated_subscribe, "state", None) not in ("P", "S")
            and getattr(updated_subscribe, "version_rules", None)
        ):
            enabled_rules = expand_subscribe_version_rules(updated_subscribe)
            progress = getattr(updated_subscribe, "version_progress", None) or {}
            if enabled_rules and all(
                bool(progress.get(str(rule.get("id")), {}).get("completed"))
                and self.is_subscribe_complete(
                    build_subscribe_version_view(updated_subscribe, rule)
                )
                for rule in enabled_rules
            ):
                archive_meta = _build_valid_subscribe_meta(updated_subscribe)
                if archive_meta is not None:
                    archive_mediainfo = _build_fallback_subscribe_mediainfo(
                        updated_subscribe, archive_meta
                    )
                    await self._async_finish_subscribe(
                        updated_subscribe,
                        archive_mediainfo,
                        archive_meta,
                        db,
                        event_mgr=active_event_mgr,
                    )
        return True, None

    async def async_update_subscribe_status(
        self,
        subid: int,
        state: str,
        db: Any,
        *,
        accessible_loader: Callable[[], Any],
        event_mgr: Any = None,
    ) -> Tuple[bool, Optional[str]]:
        """
        异步更新订阅运行状态并在锁外发送状态变更事件。

        :param subid: 订阅 ID
        :param state: 目标状态（R / P / S）
        :param db: 异步数据库会话
        :param accessible_loader: 在写锁内加载且完成权限校验的异步回调
        :param event_mgr: 事件管理器，默认使用全局 eventmanager
        :return: (是否成功, 失败提示消息)
        """
        if state not in ["R", "P", "S"]:
            return False, "无效的订阅状态"
        oper = SubscribeOper(db)
        async with self.async_subscribe_lock(subid) as locked:
            if not locked:
                logger.warning(f"更新订阅状态 {subid} 获取写锁超时")
                return False, None
            subscribe = await accessible_loader()
            if not subscribe:
                return False, "订阅不存在"
            old_subscribe_dict = subscribe.to_dict()
            await oper.async_update_record(subscribe, {"state": state})
            updated_subscribe = await oper.async_get(subid)
            updated_subscribe_dict = updated_subscribe.to_dict() if updated_subscribe else {}

        active_event_mgr = event_mgr or eventmanager
        await active_event_mgr.async_send_event(
            EventType.SubscribeModified,
            SubscribeModifiedEventData(
                subscribe_id=subid,
                old_subscribe_info=old_subscribe_dict,
                subscribe_info=updated_subscribe_dict,
                scene="status",
            ).to_dict(),
        )
        return True, None

    async def async_clear_subscribe_progress(
        self,
        subid: int,
        db: Any,
        *,
        event_mgr: Any = None,
    ) -> Tuple[bool, Optional[str]]:
        """
        清空订阅运行事实（保留原 S/P 状态，其余状态恢复为 R）并发送重置事件。

        :param subid: 订阅 ID
        :param db: 异步数据库会话
        :param event_mgr: 事件管理器，默认使用全局 eventmanager
        :return: (是否成功, 失败提示消息)
        """
        oper = SubscribeOper(db)
        async with self.async_subscribe_lock(subid) as locked:
            if not locked:
                logger.warning(f"清空订阅进度 {subid} 获取写锁超时")
                return False, None
            subscribe = await oper.async_get(subid)
            if not subscribe:
                return False, "订阅不存在"
            old_subscribe_dict = subscribe.to_dict()
            update_payload = build_clear_progress_payload(subscribe)
            await oper.async_update_record(subscribe, update_payload)
            updated_subscribe = await oper.async_get(subid)
            updated_subscribe_dict = updated_subscribe.to_dict() if updated_subscribe else {}

        active_event_mgr = event_mgr or eventmanager
        await active_event_mgr.async_send_event(
            EventType.SubscribeModified,
            SubscribeModifiedEventData(
                subscribe_id=subid,
                old_subscribe_info=old_subscribe_dict,
                subscribe_info=updated_subscribe_dict,
                scene="reset",
            ).to_dict(),
        )
        return True, None

    @staticmethod
    async def async_list_subscribes_by_media_key(
        db: Any,
        media_key: str,
        season: Optional[int] = None,
        mtype: Optional[str] = None,
        episode_group: Optional[str] = None,
    ) -> List[Subscribe]:
        """按统一媒体键、类型、季号与可选剧集组查询候选订阅。"""
        subscribes = await SubscribeOper(db).async_list_by_media_key(media_key, season=season)
        return filter_subscribes_by_scope(
            subscribes, season=season, mtype=mtype, episode_group=episode_group
        )

    @staticmethod
    async def async_find_subscribes_by_title_fallback(
        db: Any,
        title: str,
        season: Optional[int] = None,
        mtype: Optional[str] = None,
        episode_group: Optional[str] = None,
    ) -> List[Subscribe]:
        """按标题、类型、季号及可选剧集组回退查询候选订阅（兼容流媒体修饰词、季号后缀与篇章副标题）。"""
        oper = SubscribeOper(db)
        meta = MetaInfo(title)
        target_season = season if season is not None else meta.begin_season
        subscribes = filter_subscribes_by_scope(
            await oper.async_list_by_title(title=meta.name, season=target_season),
            season=target_season,
            mtype=mtype,
            episode_group=episode_group,
        )
        if subscribes:
            return subscribes

        clean_title, parsed_season, main_title = parse_discover_title_and_season(title)
        effective_season = season if season is not None else parsed_season
        for candidate in dict.fromkeys([clean_title, main_title]):
            if not candidate or (candidate == meta.name and effective_season == target_season):
                continue
            subscribes = filter_subscribes_by_scope(
                await oper.async_list_by_title(title=candidate, season=effective_season),
                season=effective_season,
                mtype=mtype,
                episode_group=episode_group,
            )
            if subscribes:
                return subscribes
        return []

    async def async_delete_subscribes(
        self,
        subscribes: List[Subscribe],
        db: Any,
        *,
        payload_builder: Optional[Callable[[Subscribe], dict]] = None,
        event_mgr: Any = None,
        report_done: bool = False,
    ) -> None:
        """
        在同一异步会话内批量删除订阅记录，提交成功后广播 SubscribeDeleted 事件并按需上报统计。

        :param subscribes: 已完成权限过滤的待删订阅列表
        :param db: 异步数据库会话
        :param payload_builder: 事件载荷构造函数
        :param event_mgr: 事件管理器，默认使用全局 eventmanager
        :param report_done: 是否上报远程订阅完成统计
        """
        builder = payload_builder or self.build_subscribe_event_payload
        delete_candidates: List[Tuple[int, dict, Subscribe]] = []
        for subscribe in subscribes or []:
            subscribe_info = builder(subscribe)
            subscribe_id = subscribe_info.get("id")
            if not subscribe_id:
                continue
            delete_candidates.append((int(subscribe_id), subscribe_info, subscribe))

        if not delete_candidates:
            return

        delete_candidates.sort(key=lambda item: item[0])
        locked_events: List[Tuple[int, dict]] = []
        locked_records: List[Subscribe] = []
        async with contextlib.AsyncExitStack() as exit_stack:
            for subscribe_id, subscribe_info, subscribe in delete_candidates:
                locked = await exit_stack.enter_async_context(
                    self.async_subscribe_lock(subscribe_id)
                )
                if not locked:
                    logger.warning(f"删除订阅 {subscribe_id} 获取写锁超时，跳过")
                    continue
                locked_events.append((subscribe_id, subscribe_info))
                locked_records.append(subscribe)
            if locked_records:
                await SubscribeOper(db).async_delete_records(locked_records)

        active_event_mgr = event_mgr or eventmanager
        for subscribe_id, subscribe_info in locked_events:
            try:
                await active_event_mgr.async_send_event(
                    EventType.SubscribeDeleted,
                    {"subscribe_id": subscribe_id, "subscribe_info": subscribe_info},
                )
            except Exception as err:
                logger.error(f"发送订阅删除事件失败：{subscribe_id} - {err}", exc_info=True)
            if report_done:
                MoviePilotServerHelper.sub_done_async(
                    {
                        "tmdbid": subscribe_info.get("tmdbid"),
                        "doubanid": subscribe_info.get("doubanid"),
                        "bangumiid": subscribe_info.get("bangumiid"),
                        "anilistid": subscribe_info.get("anilistid"),
                        "media_source": subscribe_info.get("media_source"),
                        "media_id": subscribe_info.get("media_id"),
                        "season": subscribe_info.get("season"),
                    }
                )

    @staticmethod
    def parse_seerr_subscribe_payload(
        req_json: dict,
        username: str,
    ) -> Tuple[bool, Optional[str], List[dict]]:
        """解析 OverSeerr / JellySeerr 通知报文并返回待调度的订阅参数列表。"""
        return parse_seerr_subscribe_requests(req_json, username=username)

    @staticmethod
    def build_popular_media_items(
        subscribes: Optional[List[dict]],
        min_sub: Optional[int] = None,
    ) -> List[dict]:
        """将共享热门订阅统计记录转换为标准 MediaInfo 字典列表。"""
        return _subscribe_state.build_popular_media_items(subscribes, min_sub=min_sub)

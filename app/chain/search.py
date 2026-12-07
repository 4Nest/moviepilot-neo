import asyncio
import copy
import random
import time
from collections import Counter
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, as_completed, wait
from datetime import datetime
from typing import AsyncIterator, Any, Dict, Tuple, List, Optional
from uuid import uuid4

from fastapi.concurrency import run_in_threadpool

from app.chain import ChainBase
from app.chain.media import MediaChain
from app.core.config import global_vars, settings
from app.core.context import Context
from app.core.context import MediaInfo, TorrentInfo
from app.core.event import eventmanager, Event
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfo
from app.db.systemconfig_oper import SystemConfigOper
from app.helper.progress import ProgressHelper
from app.helper.rule import RuleHelper
from app.helper.site import SiteHealthSentinel, SitesHelper
from app.helper.torrent import TorrentHelper
from app.log import logger
from app.schemas import (
    NotExistMediaInfo,
    SearchDiagnosticCounts,
    SearchDiagnosticRejection,
    SearchDiagnosticRejectionDetail,
    SearchDiagnosticRuleGroup,
    SearchDiagnosticSite,
    SearchDiagnosticWarning,
    SearchDiagnostics,
    capture_site_search_observation,
)
from app.schemas.types import MediaType, ProgressKey, SystemConfigKey, EventType
from app.utils.media import build_media_key, resolve_media_identity
from app.utils.string import StringUtils


class SearchChain(ChainBase):
    """
    站点资源搜索处理链
    """

    __result_temp_file = "__search_result__"
    __rejected_result_temp_file = "__search_rejected_result__"
    __search_params_temp_file = "__search_params__"
    __search_diagnostics_temp_file = "__search_diagnostics__"
    _OUTCOME_PRIORITY = {
        "empty": 0,
        "success": 1,
        "unknown": 2,
        "cooldown": 3,
        "circuit_open": 4,
        "error": 5,
    }
    # 单轮全站并发搜索的安全总超时上限（秒），None 时按站点配置与页数动态计算并钳制在上下限之间
    _ALL_SITES_SEARCH_TIMEOUT: Optional[float] = None
    _DEFAULT_SEARCH_TIMEOUT_MIN: float = 60.0
    _DEFAULT_SEARCH_TIMEOUT_MAX: float = 300.0

    @classmethod
    def _resolve_all_sites_search_timeout(
        cls,
        indexer_sites: List[dict],
        page_count: int,
    ) -> float:
        """
        计算单轮全站并发搜索的安全总超时上限（秒），避免个别卡死站点拖死整轮搜索。
        """
        if cls._ALL_SITES_SEARCH_TIMEOUT is not None:
            return max(float(cls._ALL_SITES_SEARCH_TIMEOUT), 0.01)
        site_timeouts: List[float] = []
        for site in indexer_sites or []:
            try:
                site_timeout = float(site.get("timeout") or 30)
            except (TypeError, ValueError):
                site_timeout = 30.0
            site_timeouts.append(max(site_timeout, 10.0))
        max_site_timeout = max(site_timeouts) if site_timeouts else 30.0
        estimated = max_site_timeout * max(page_count, 1) * 2.0
        return min(
            max(estimated, cls._DEFAULT_SEARCH_TIMEOUT_MIN),
            cls._DEFAULT_SEARCH_TIMEOUT_MAX,
        )

    @staticmethod
    def _slim_mediainfo_for_cache(mediainfo: Optional[MediaInfo]) -> Optional[MediaInfo]:
        """
        构造搜索上下文落盘用的媒体信息轻量副本，不原地修改调用方入参，
        同时保留 FilterModule.__match_tmdb 依赖的轻量元数据字段。
        """
        if not mediainfo:
            return mediainfo
        slim = copy.copy(mediainfo)
        slim.tmdb_info = {}
        slim.douban_info = {}
        slim.bangumi_info = {}
        slim.anilist_info = {}
        slim.seasons = {}
        slim.season_info = []
        slim.names = []
        slim.actors = []
        slim.directors = []
        slim.production_companies = []
        slim.networks = []
        slim.next_episode_to_air = {}
        slim.episode_groups = []
        if getattr(mediainfo, "production_countries", None) is not None:
            slim.production_countries = copy.deepcopy(mediainfo.production_countries)
        if getattr(mediainfo, "genres", None) is not None:
            slim.genres = copy.deepcopy(mediainfo.genres)
        if getattr(mediainfo, "spoken_languages", None) is not None:
            slim.spoken_languages = copy.deepcopy(mediainfo.spoken_languages)
        return slim

    @staticmethod
    def _prepare_search_mediainfo(mediainfo: MediaInfo) -> MediaInfo:
        """
        为非 TMDB 媒体构造搜索用局部副本，提取标题主名与季号且不原地改写调用方入参。
        """
        if not mediainfo or mediainfo.tmdb_id:
            return mediainfo
        search_media = copy.copy(mediainfo)
        meta = MetaInfo(title=search_media.title)
        if meta.name:
            search_media.title = meta.name
        if meta.begin_season is not None:
            search_media.season = meta.begin_season
        return search_media

    def _resolve_search_mediainfo(
        self,
        mediainfo: MediaInfo,
        *,
        keyword: Optional[str] = None,
        log_prefix: str = "开始搜索资源",
    ) -> Optional[MediaInfo]:
        """
        同步清理非 TMDB 媒体标题并在缺失别名时补全媒体识别信息。
        """
        mediainfo = self._prepare_search_mediainfo(mediainfo)
        logger.info(f"{log_prefix}，关键词：{keyword or mediainfo.title} ...")
        if not mediainfo.names:
            mediainfo = self.recognize_media(
                mtype=mediainfo.type,
                **self._media_recognize_kwargs(mediainfo),
            )
            if not mediainfo:
                logger.error("媒体信息识别失败！")
                return None
        return mediainfo

    async def _async_resolve_search_mediainfo(
        self,
        mediainfo: MediaInfo,
        *,
        keyword: Optional[str] = None,
        log_prefix: str = "开始搜索资源",
    ) -> Optional[MediaInfo]:
        """
        异步清理非 TMDB 媒体标题并在缺失别名时补全媒体识别信息。
        """
        mediainfo = self._prepare_search_mediainfo(mediainfo)
        logger.info(f"{log_prefix}，关键词：{keyword or mediainfo.title} ...")
        if not mediainfo.names:
            mediainfo = await self.async_recognize_media(
                mtype=mediainfo.type,
                **self._media_recognize_kwargs(mediainfo),
            )
            if not mediainfo:
                logger.error("媒体信息识别失败！")
                return None
        return mediainfo

    @staticmethod
    def _build_season_no_exists(
        mediainfo: MediaInfo,
        *,
        season: Optional[int],
        episode: Optional[int] = None,
        source: Optional[str] = None,
        media_id: Optional[str] = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
    ) -> Optional[Dict[str, Dict[int, NotExistMediaInfo]]]:
        """
        根据目标季号与可选集号构造搜索用缺失季集过滤映射。
        """
        if season is None:
            return None
        media_source, resolved_media_id = resolve_media_identity(
            media=mediainfo,
            source=source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )
        episodes = [episode] if episode is not None else []
        return {
            build_media_key(media_source, resolved_media_id): {
                season: NotExistMediaInfo(episodes=episodes)
            }
        }

    @staticmethod
    def _resolve_site_search_keyword(
        area: Optional[str],
        keyword: Optional[str],
        mediainfo: Optional[MediaInfo],
    ) -> Tuple[Optional[str], bool]:
        """
        统一解析站点搜索实际关键词与 IMDB ID 回退状态。

        :return: ``(effective_keyword, missing_imdbid)``，当 ``missing_imdbid`` 为 True 时跳过站点搜索
        """
        if area != "imdbid":
            return keyword, False
        imdb_id = (getattr(mediainfo, "imdb_id", None) or "").strip() if mediainfo else ""
        if imdb_id:
            return imdb_id, False
        if keyword:
            logger.warning("按 IMDB ID 搜索时缺少有效的 imdb_id，回退为按关键词搜索")
            return keyword, False
        logger.warning("按 IMDB ID 搜索时缺少有效的 imdb_id 且无备用关键词，跳过站点搜索")
        return None, True

    @staticmethod
    def _filter_indexer_sites(
        indexers: List[dict],
        sites: Optional[List[int]] = None,
    ) -> List[dict]:
        """
        按用户配置的启用索引站点列表过滤本次搜索目标站点，并按站点身份去重。
        """
        target_site_ids = sites or (SystemConfigOper().get(SystemConfigKey.IndexerSites) or [])
        indexer_sites: List[dict] = []
        seen_keys: set = set()
        for indexer in indexers or []:
            if not isinstance(indexer, dict):
                continue
            if target_site_ids and indexer.get("id") not in target_site_ids:
                continue
            raw_domain = indexer.get("domain") or indexer.get("url") or ""
            norm_domain = StringUtils.get_url_domain(raw_domain) if raw_domain else ""
            dedup_key = (
                indexer.get("id"),
                norm_domain or str(raw_domain).strip().lower(),
            )
            if dedup_key in seen_keys:
                continue
            seen_keys.add(dedup_key)
            indexer_sites.append(indexer)
        return indexer_sites

    @classmethod
    def _get_target_indexer_sites(
        cls,
        sites: Optional[List[int]] = None,
    ) -> List[dict]:
        """
        同步获取并过滤本轮参与搜索的索引站点列表。
        """
        return cls._filter_indexer_sites(
            SitesHelper().get_indexers(),
            sites=sites,
        )

    @classmethod
    async def _async_get_target_indexer_sites(
        cls,
        sites: Optional[List[int]] = None,
    ) -> List[dict]:
        """
        异步获取并过滤本轮参与搜索的索引站点列表。
        """
        return cls._filter_indexer_sites(
            await SitesHelper().async_get_indexers(),
            sites=sites,
        )

    @staticmethod
    def _format_pending_site_names(pending_tasks: Dict[Any, tuple]) -> str:
        """
        汇总未完成任务所属的站点名称列表，供超时告警日志使用。
        """
        return ", ".join(
            str(meta_tuple[0].get("name") or meta_tuple[0].get("id"))
            for meta_tuple in pending_tasks.values()
        )

    @staticmethod
    async def _cancel_pending_async_tasks(pending_tasks: Dict[Any, Any]) -> None:
        """
        安全取消并回收尚未完成的异步站点搜索任务，避免事件循环残留孤立协程。
        """
        for task in pending_tasks:
            if not task.done():
                task.cancel()
        if pending_tasks:
            await asyncio.gather(*pending_tasks.keys(), return_exceptions=True)

    @staticmethod
    def _finish_search_progress(
        progress: ProgressHelper,
        *,
        start_time: datetime,
        result_count: int,
        label: str = "站点搜索",
        item_label: str = "有效资源数",
    ) -> None:
        """
        统一汇报全站搜索完成进度与总耗时日志。
        """
        elapsed_seconds = (datetime.now() - start_time).seconds
        message = f"{label}完成，{item_label}：{result_count}，总耗时 {elapsed_seconds} 秒"
        progress.update(value=100, text=message)
        logger.info(message)

    @staticmethod
    def _extract_stream_site_diagnostic(
        event: Dict[str, Any],
        result_count: int,
    ) -> Optional[SearchDiagnosticSite]:
        """
        从流式站点事件中提取或兜底构造站点级搜索诊断对象。
        """
        site_diagnostic = event.pop("site_diagnostic", None)
        if site_diagnostic is None and (
            event.get("site") is not None or event.get("site_id") is not None
        ):
            site_diagnostic = SearchDiagnosticSite(
                site_id=event.get("site_id"),
                site_name=event.get("site") or "未知站点",
                attempted=True,
                outcome="success" if result_count else "empty",
                raw_count=result_count,
            )
        return site_diagnostic

    @staticmethod
    def _should_check_early_stop(
        results: List[TorrentInfo],
        idx: int,
        total_keywords: int,
    ) -> bool:
        """
        判断是否需要在未开启多名称搜索时校验当前关键词结果以决定早停。
        """
        return bool(
            not settings.SEARCH_MULTIPLE_NAME
            and results
            and idx + 1 < total_keywords
        )

    @staticmethod
    def _get_search_resource_pages() -> int:
        """
        获取搜索资源需要抓取的页数。

        settings 可能被环境变量写成字符串，这里统一兜底为 3，避免异常配置导致搜索中断。
        """
        pages = settings.SEARCH_RESOURCE_PAGES
        try:
            pages = int(pages)
        except (TypeError, ValueError):
            return 3
        return max(pages, 1)

    @classmethod
    def _build_search_pages(cls, page: Optional[int] = 0) -> List[int]:
        """
        根据起始页和配置页数生成需要请求的页码列表。
        """
        try:
            start_page = int(page or 0)
        except (TypeError, ValueError):
            start_page = 0
        start_page = max(start_page, 0)
        return list(range(start_page, start_page + cls._get_search_resource_pages()))

    def _should_continue_search_pages(self, site: dict, page_results: Optional[List[Any]],
                                      keyword: Optional[str] = None) -> bool:
        """
        判断是否继续抓取下一页；少于站点单页容量时视为当前站点已到末页。
        """
        page_size = self.get_search_page_size(site=site, keyword=keyword)
        return page_size is not None and len(page_results or []) >= page_size

    @staticmethod
    def _build_search_keyword(
            source: Optional[str] = None,
            mediaid: Optional[str] = None,
            tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None,
    ) -> str:
        """
        根据媒体ID生成可重放的搜索关键字。
        """
        media_source, media_id = resolve_media_identity(
            source=source,
            media_id=mediaid,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )
        return build_media_key(media_source, media_id)

    @staticmethod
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

    @staticmethod
    def _stringify_sites(sites: Optional[List[int]]) -> str:
        """
        将站点ID列表转换为前端可直接复用的查询字符串。
        """
        return ",".join(str(site) for site in sites) if sites else ""

    @staticmethod
    def _stringify_rule_groups(rule_groups: Optional[List[str]]) -> str:
        """
        将过滤规则参数转换为前端可直接复用的查询字符串。
        None 表示默认规则（空串），空列表表示不过滤（__none__）。
        """
        if rule_groups is None:
            return ""
        if len(rule_groups) == 0:
            return "__none__"
        return ",".join(str(group) for group in rule_groups if group)

    @staticmethod
    def _normalize_search_params(params: Optional[Dict[str, Any]]) -> Optional[Dict[str, str]]:
        """
        规范化上次搜索参数，供前端结果页重新搜索使用。
        """
        if not isinstance(params, dict):
            return None

        normalized = {
            "keyword": str(params.get("keyword") or ""),
            "type": str(params.get("type") or ""),
            "area": str(params.get("area") or ""),
            "title": str(params.get("title") or ""),
            "year": str(params.get("year") or ""),
            "season": str(params["season"]) if params.get("season") is not None else "",
            "episode": str(params.get("episode") or ""),
            "sites": str(params.get("sites") or ""),
            "rule_groups": str(params.get("rule_groups") or ""),
            "result_type": str(params.get("result_type") or "torrent"),
        }
        return normalized if normalized["keyword"] else None

    def save_last_search_params(
            self,
            *,
            keyword: Optional[str],
            mtype: Optional[MediaType] = None,
            area: Optional[str] = "title",
            title: Optional[str] = None,
            year: Optional[str] = None,
            season: Optional[int] = None,
            episode: Optional[int] = None,
            sites: Optional[List[int]] = None,
            rule_groups: Optional[List[str]] = None,
            result_type: Optional[str] = "torrent",
    ) -> None:
        """
        保存最后一次资源搜索参数。
        """
        params = self._normalize_search_params(
            {
                "keyword": keyword,
                "type": mtype.value if isinstance(mtype, MediaType) else mtype,
                "area": area,
                "title": title,
                "year": year,
                "season": season,
                "episode": episode,
                "sites": self._stringify_sites(sites),
                "rule_groups": self._stringify_rule_groups(rule_groups),
                "result_type": result_type or "torrent",
            }
        )
        if params:
            self.save_cache(params, self.__search_params_temp_file)
            self.save_cache(None, self.__search_diagnostics_temp_file)
            self.save_cache(None, self.__rejected_result_temp_file)
    async def async_save_last_search_params(
            self,
            *,
            keyword: Optional[str],
            mtype: Optional[MediaType] = None,
            area: Optional[str] = "title",
            title: Optional[str] = None,
            year: Optional[str] = None,
            season: Optional[int] = None,
            episode: Optional[int] = None,
            sites: Optional[List[int]] = None,
            rule_groups: Optional[List[str]] = None,
            result_type: Optional[str] = "torrent",
    ) -> None:
        """
        异步保存最后一次资源搜索参数。
        """
        params = self._normalize_search_params(
            {
                "keyword": keyword,
                "type": mtype.value if isinstance(mtype, MediaType) else mtype,
                "area": area,
                "title": title,
                "year": year,
                "season": season,
                "episode": episode,
                "sites": self._stringify_sites(sites),
                "rule_groups": self._stringify_rule_groups(rule_groups),
                "result_type": result_type or "torrent",
            }
        )
        if params:
            await self.async_save_cache(params, self.__search_params_temp_file)
            await self.async_save_cache(None, self.__search_diagnostics_temp_file)
            await self.async_save_cache(None, self.__rejected_result_temp_file)

    async def async_save_last_search_diagnostics(self, diagnostics: Optional[SearchDiagnostics]) -> None:
        """异步缓存最近一次完整搜索的诊断快照。"""

        await self.async_save_cache(diagnostics, self.__search_diagnostics_temp_file)

    async def async_last_search_diagnostics(self) -> Optional[Dict[str, Any]]:
        """异步获取最近一次完整搜索的 JSON 诊断快照。"""

        diagnostics = await self.async_load_cache(self.__search_diagnostics_temp_file)
        if isinstance(diagnostics, SearchDiagnostics):
            return diagnostics.model_dump(mode="json")
        return diagnostics if isinstance(diagnostics, dict) else None

    async def async_last_rejected_search_results(self) -> List[Dict[str, Any]]:
        """异步获取最近一次资源搜索被过滤的资源及原因列表。"""

        rejected = await self.async_load_cache(self.__rejected_result_temp_file)
        return rejected if isinstance(rejected, list) else []

    @staticmethod
    def _serialize_rejection_details(details: List[dict]) -> List[Dict[str, Any]]:
        """将原始排除原因明细转换为对外 JSON 结构，剥离内部种子对象。"""

        return [
            SearchDiagnosticRejectionDetail(
                code=detail["code"],
                count=1,
                rule_group=detail.get("rule_group"),
                rule=detail.get("rule"),
                expected=detail.get("expected"),
                actual=detail.get("actual"),
            ).model_dump(mode="json")
            for detail in details
            if detail.get("code")
        ]

    @classmethod
    def _collect_rejected_items(
            cls,
            *,
            torrents: List[TorrentInfo],
            retained_torrents: List[TorrentInfo],
            rejection_details: List[dict],
            rejected_items: List[dict],
            mediainfo: Optional[MediaInfo] = None,
    ) -> None:
        """按种子对象身份收集未保留候选及其对应的排除原因。"""

        retained_ids = {id(torrent) for torrent in retained_torrents}
        details_by_torrent: Dict[int, List[dict]] = {}
        for detail in rejection_details:
            torrent = detail.get("torrent")
            if torrent is not None:
                details_by_torrent.setdefault(id(torrent), []).append(detail)

        for torrent in torrents:
            if id(torrent) in retained_ids:
                continue
            reasons = cls._serialize_rejection_details(details_by_torrent.get(id(torrent), []))
            if not reasons:
                continue
            context = Context(
                meta_info=MetaInfo(title=torrent.title, subtitle=torrent.description),
                media_info=mediainfo,
                torrent_info=torrent,
                resource_source="search",
                media_info_is_target=mediainfo is not None,
            )
            rejected_items.append({
                "context": context.to_dict(),
                "reasons": reasons,
            })
    @classmethod
    def _build_search_diagnostics(
            cls,
            *,
            observations: List[SearchDiagnosticSite],
            candidates: int,
            retained: int,
            counts: Counter,
            mediainfo: Optional[MediaInfo] = None,
            rule_groups: Optional[List[str]] = None,
            rejection_details: Optional[List[dict]] = None,
    ) -> SearchDiagnostics:
        """合并站点观察与过滤计数，构造完整搜索诊断。"""

        sites: Dict[Optional[int], SearchDiagnosticSite] = {}
        warning_codes = set()
        for observation in observations:
            if observation.outcome in {"error", "cooldown", "circuit_open", "unknown"}:
                warning_codes.add(
                    "provider_outcome_unknown"
                    if observation.outcome == "unknown"
                    else f"provider_{observation.outcome}"
                )
            if observation.site_id not in sites:
                sites[observation.site_id] = observation.model_copy(deep=True)
                continue
            site = sites[observation.site_id]
            site.raw_count += observation.raw_count
            site.attempted = site.attempted or observation.attempted
            if cls._OUTCOME_PRIORITY[observation.outcome] > cls._OUTCOME_PRIORITY[site.outcome]:
                site.outcome = observation.outcome

        helper = RuleHelper()
        group_names = rule_groups or []
        explained_rules: List[SearchDiagnosticRuleGroup] = helper.explain_rule_groups(
            media=mediainfo,
            group_names=group_names,
        )
        has_effective_rule = any(rule.status == "effective" for rule in explained_rules)
        warnings = [
            SearchDiagnosticWarning(code=rule.reason, rule_group=rule.name)
            for rule in explained_rules
            if rule.reason and (rule.reason != "rule_group_not_applicable" or not has_effective_rule)
        ]
        warnings.extend(helper.diagnose_rule_groups(media=mediainfo, group_names=group_names))
        warnings.extend(SearchDiagnosticWarning(code=code) for code in sorted(warning_codes))
        detail_counts = Counter()
        for detail in rejection_details or []:
            if not detail.get("stage"):
                continue
            key = (
                detail.get("stage"),
                detail.get("code"),
                detail.get("rule_group"),
                detail.get("rule"),
                detail.get("expected"),
                detail.get("actual"),
            )
            detail_counts[key] += 1
        def build_details(stage: str) -> List[SearchDiagnosticRejectionDetail]:
            return [
                SearchDiagnosticRejectionDetail(
                    code=key[1],
                    count=count,
                    rule_group=key[2],
                    rule=key[3],
                    expected=key[4],
                    actual=key[5],
                )
                for key, count in sorted(
                    detail_counts.items(),
                    key=lambda item: tuple(str(value or "") for value in item[0]),
                )
                if key[0] == stage
            ]

        return SearchDiagnostics(
            version=1,
            search_id=uuid4().hex,
            scope="search",
            searched_sites=list(sites.values()),
            stage_counts=SearchDiagnosticCounts(candidates=candidates, retained=retained),
            rejection_reasons=[
                SearchDiagnosticRejection(code=code, count=count, details=build_details(code))
                for code, count in sorted(counts.items())
                if count
            ],
            rule_groups=explained_rules,
            warnings=warnings,
        )

    def last_search_params(self) -> Optional[Dict[str, str]]:
        """
        获取上次搜索使用的参数。
        """
        return self._normalize_search_params(self.load_cache(self.__search_params_temp_file))

    async def async_last_search_params(self) -> Optional[Dict[str, str]]:
        """
        异步获取上次搜索使用的参数。
        """
        return self._normalize_search_params(
            await self.async_load_cache(self.__search_params_temp_file)
        )


    def search_by_id(
            self, tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            mtype: MediaType = None, area: Optional[str] = "title",
            season: Optional[int] = None, sites: List[int] = None,
            cache_local: bool = False,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            source: Optional[str] = None, mediaid: Optional[str] = None,
            rule_groups: Optional[List[str]] = None,
    ) -> List[Context]:
        """
        根据数据源媒体 ID 搜索资源，精确匹配，不过滤本地存在的资源
        :param tmdbid: TMDB ID
        :param doubanid: 豆瓣 ID
        :param bangumiid: Bangumi ID
        :param anilistid: AniList ID
        :param source: 媒体数据源
        :param mediaid: 数据源原生 ID
        :param mtype: 媒体，电影 or 电视剧
        :param area: 搜索范围，title or imdbid
        :param season: 季数
        :param sites: 站点ID列表
        :param cache_local: 是否缓存到本地
        :param rule_groups: 过滤规则组/单条规则列表，None 表示使用系统默认，[] 表示不过滤
        """
        if cache_local:
            self.save_last_search_params(
                keyword=self._build_search_keyword(
                    source, mediaid, tmdbid, doubanid, bangumiid, anilistid
                ),
                mtype=mtype,
                area=area,
                season=season,
                sites=sites,
                rule_groups=rule_groups,
            )
        mediainfo = self.recognize_media(
            source=source, mediaid=mediaid, tmdbid=tmdbid, doubanid=doubanid,
            bangumiid=bangumiid, anilistid=anilistid, mtype=mtype,
        )
        if not mediainfo:
            logger.error(f'{self._build_search_keyword(source, mediaid, tmdbid, doubanid, bangumiid, anilistid)} 媒体信息识别失败！')
            return []
        no_exists = self._build_season_no_exists(mediainfo, season=season)
        results = self.process(
            mediainfo=mediainfo,
            sites=sites,
            rule_groups=rule_groups,
            area=area,
            no_exists=no_exists,
        )
        # 保存到本地文件
        if cache_local:
            self.save_cache(results, self.__result_temp_file)
        return results

    @classmethod
    def _sort_and_dedup_title_contexts(cls, contexts: List[Context]) -> List[Context]:
        """
        对标题搜索结果按规则优先级、站点顺序与做种数降序排序并去重，保持先出现的高优先级项。
        """
        if not contexts:
            return []
        ordered = sorted(
            contexts,
            key=lambda ctx: (
                int(getattr(ctx.torrent_info, "pri_order", None) or 0),
                -int(getattr(ctx.torrent_info, "site_order", None) or 0),
                int(getattr(ctx.torrent_info, "seeders", None) or 0),
            ),
            reverse=True,
        )
        return cls.__remove_duplicate(ordered)

    def search_by_title(self, title: str, page: Optional[int] = 0,
                        sites: List[int] = None, cache_local: Optional[bool] = False,
                        rule_groups: Optional[List[str]] = None) -> List[Context]:
        """
        根据标题搜索资源，不识别媒体信息，按默认搜索过滤规则返回站点内容
        :param title: 标题，为空时返回所有站点首页内容
        :param page: 页码
        :param sites: 站点ID列表
        :param cache_local: 是否缓存到本地
        :param rule_groups: 过滤规则组/单条规则列表，None 表示使用系统默认，[] 表示不过滤
        """
        if cache_local:
            self.save_last_search_params(
                keyword=title,
                area="title",
                sites=sites,
                rule_groups=rule_groups,
            )
        if title:
            logger.info(f'开始搜索资源，关键词：{title} ...')
        else:
            logger.info(f'开始浏览资源，站点：{sites} ...')
        # 搜索
        torrents = self.__search_all_sites(keyword=title, sites=sites, page=page) or []
        if not torrents:
            logger.warn(f'{title} 未搜索到资源')
            return []
        torrents = self.__filter_title_search_torrents(torrents=torrents, rule_groups=rule_groups)
        if not torrents:
            logger.warn(f'{title} 没有符合过滤规则的资源')
            return []
        # 组装上下文并执行优先级排序与跨页去重
        contexts = [
            Context(
                meta_info=MetaInfo(title=torrent.title, subtitle=torrent.description),
                torrent_info=torrent,
                resource_source="search",
            ) for torrent in torrents
        ]
        contexts = self._sort_and_dedup_title_contexts(contexts)
        # 保存到本地文件
        if cache_local:
            self.save_cache(contexts, self.__result_temp_file)
        return contexts

    def last_search_results(self) -> Optional[List[Context]]:
        """
        获取上次搜索结果
        """
        return self.load_cache(self.__result_temp_file)

    async def async_last_search_results(self) -> Optional[List[Context]]:
        """
        异步获取上次搜索结果
        """
        return await self.async_load_cache(self.__result_temp_file)

    async def async_search_by_id(
            self, tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            mtype: MediaType = None, area: Optional[str] = "title",
            season: Optional[int] = None, sites: List[int] = None,
            cache_local: bool = False,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            source: Optional[str] = None, mediaid: Optional[str] = None,
            rule_groups: Optional[List[str]] = None,
    ) -> List[Context]:
        """
        根据数据源媒体 ID 异步搜索资源，精确匹配，不过滤本地存在的资源
        :param tmdbid: TMDB ID
        :param doubanid: 豆瓣 ID
        :param bangumiid: Bangumi ID
        :param anilistid: AniList ID
        :param source: 媒体数据源
        :param mediaid: 数据源原生 ID
        :param mtype: 媒体，电影 or 电视剧
        :param area: 搜索范围，title or imdbid
        :param season: 季数
        :param sites: 站点ID列表
        :param cache_local: 是否缓存到本地
        :param rule_groups: 过滤规则组/单条规则列表，None 表示使用系统默认，[] 表示不过滤
        """
        if cache_local:
            await self.async_save_last_search_params(
                keyword=self._build_search_keyword(
                    source, mediaid, tmdbid, doubanid, bangumiid, anilistid
                ),
                mtype=mtype,
                area=area,
                season=season,
                sites=sites,
                rule_groups=rule_groups,
            )
        mediainfo = await self.async_recognize_media(
            source=source, mediaid=mediaid, tmdbid=tmdbid, doubanid=doubanid,
            bangumiid=bangumiid, anilistid=anilistid, mtype=mtype,
        )
        if not mediainfo:
            logger.error(
                f'{self._build_search_keyword(source, mediaid, tmdbid, doubanid, bangumiid, anilistid)} '
                '媒体信息识别失败！'
            )
            return []
        no_exists = self._build_season_no_exists(mediainfo, season=season)
        results = await self.async_process(
            mediainfo=mediainfo,
            sites=sites,
            rule_groups=rule_groups,
            area=area,
            no_exists=no_exists,
        )
        # 保存到本地文件
        if cache_local:
            await self.async_save_cache(results, self.__result_temp_file)
        return results

    async def async_search_by_title(self, title: str, page: Optional[int] = 0,
                                    sites: List[int] = None, cache_local: Optional[bool] = False,
                                    rule_groups: Optional[List[str]] = None) -> List[Context]:
        """
        根据标题异步搜索资源，不识别媒体信息，按默认搜索过滤规则返回站点内容
        :param title: 标题，为空时返回所有站点首页内容
        :param page: 页码
        :param sites: 站点ID列表
        :param cache_local: 是否缓存到本地
        :param rule_groups: 过滤规则组/单条规则列表，None 表示使用系统默认，[] 表示不过滤
        """
        if cache_local:
            await self.async_save_last_search_params(
                keyword=title,
                area="title",
                sites=sites,
                rule_groups=rule_groups,
            )
        if title:
            logger.info(f'开始搜索资源，关键词：{title} ...')
        else:
            logger.info(f'开始浏览资源，站点：{sites} ...')
        # 搜索
        torrents = await self.__async_search_all_sites(keyword=title, sites=sites, page=page) or []
        if not torrents:
            logger.warn(f'{title} 未搜索到资源')
            return []
        torrents = await run_in_threadpool(
            self.__filter_title_search_torrents,
            torrents=torrents,
            rule_groups=rule_groups,
        )
        if not torrents:
            logger.warn(f'{title} 没有符合过滤规则的资源')
            return []
        # 组装上下文并执行优先级排序与跨页去重
        contexts = [
            Context(
                meta_info=MetaInfo(title=torrent.title, subtitle=torrent.description),
                torrent_info=torrent,
                resource_source="search",
            ) for torrent in torrents
        ]
        contexts = self._sort_and_dedup_title_contexts(contexts)
        # 保存到本地文件
        if cache_local:
            await self.async_save_cache(contexts, self.__result_temp_file)
        return contexts

    async def async_search_by_title_stream(self, title: str, page: Optional[int] = 0,
                                           sites: List[int] = None,
                                           cache_local: Optional[bool] = False,
                                           rule_groups: Optional[List[str]] = None) -> AsyncIterator[dict]:
        """
        根据标题渐进式搜索资源，不识别媒体信息，按指定或默认搜索过滤规则返回结果
        """
        if cache_local:
            await self.async_save_last_search_params(
                keyword=title,
                area="title",
                sites=sites,
                rule_groups=rule_groups,
            )
        if title:
            logger.info(f'开始渐进式搜索资源，关键词：{title} ...')
        else:
            logger.info(f'开始渐进式浏览资源，站点：{sites} ...')

        contexts: List[Context] = []
        seen_keys: set = set()
        seen_enclosures: set = set()
        observations: List[SearchDiagnosticSite] = []
        counts = Counter()
        rejection_details = []
        rejected_items: List[dict] = []
        candidates = 0
        effective_rule_groups: List[str] = (
            SystemConfigOper().get(SystemConfigKey.SearchFilterRuleGroups) or []
            if rule_groups is None
            else rule_groups
        )
        async for event in self.__async_search_all_sites_stream(keyword=title, sites=sites, page=page):
            result = event.pop("items", []) or []
            candidates += len(result)
            site_diagnostic = self._extract_stream_site_diagnostic(event, len(result))
            if site_diagnostic is not None:
                observations.append(site_diagnostic)
            detail_offset = len(rejection_details)
            filtered_result = await run_in_threadpool(
                self.__filter_title_search_torrents,
                torrents=result,
                rule_groups=effective_rule_groups,
                rejection_details=rejection_details,
            )
            counts["filter_rules"] += len(result) - len(filtered_result)
            self._collect_rejected_items(
                torrents=result,
                retained_torrents=filtered_result,
                rejection_details=rejection_details[detail_offset:],
                rejected_items=rejected_items,
            )
            batch_contexts: List[Context] = []
            for torrent in filtered_result:
                enclosure = (getattr(torrent, "enclosure", None) or "").strip()
                size = getattr(torrent, "size", None) or 0
                if enclosure:
                    enclosure_key = (torrent.site_name, enclosure)
                    if enclosure_key in seen_enclosures:
                        counts["duplicate"] += 1
                        continue
                    seen_enclosures.add(enclosure_key)
                dedup_key = (
                    torrent.site_name,
                    torrent.title,
                    torrent.description,
                    enclosure,
                    size,
                )
                if dedup_key in seen_keys:
                    counts["duplicate"] += 1
                    continue
                seen_keys.add(dedup_key)
                batch_contexts.append(
                    Context(
                        meta_info=MetaInfo(title=torrent.title, subtitle=torrent.description),
                        torrent_info=torrent,
                        resource_source="search",
                    )
                )
            if batch_contexts:
                contexts.extend(batch_contexts)
            yield {
                **event,
                "type": "append",
                "items": [context.to_dict() for context in batch_contexts],
                "total_items": len(contexts)
            }

        contexts = self._sort_and_dedup_title_contexts(contexts)
        diagnostics = self._build_search_diagnostics(
            observations=observations,
            candidates=candidates,
            retained=len(contexts),
            counts=counts,
            rule_groups=effective_rule_groups,
            rejection_details=rejection_details,
        )
        if cache_local:
            await self.async_save_cache(contexts, self.__result_temp_file)
            await self.async_save_last_search_diagnostics(diagnostics)
            await self.async_save_cache(rejected_items, self.__rejected_result_temp_file)

        if not contexts:
            logger.warn(f'{title} 未搜索到资源')
        yield {
            "type": "done",
            "text": f"搜索完成，共 {len(contexts)} 个资源",
            "items": [context.to_dict() for context in contexts],
            "total_items": len(contexts),
            "diagnostics": diagnostics.model_dump(mode="json"),
            "rejected_items": rejected_items,
        }

    def __filter_title_search_torrents(self,
                                       torrents: List[TorrentInfo],
                                       rule_groups: Optional[List[str]] = None,
                                       rejection_details: Optional[List[dict]] = None) -> List[TorrentInfo]:
        """
        对标题搜索结果应用默认搜索过滤规则，不执行媒体识别和标题精确匹配。
        """
        if not torrents:
            return []

        if rule_groups is None:
            rule_groups = SystemConfigOper().get(SystemConfigKey.SearchFilterRuleGroups) or []
        if not rule_groups:
            return torrents

        logger.info(f'开始过滤标题搜索结果，使用规则组：{rule_groups} ...')
        filtered_torrents = self.filter_torrents(
            rule_groups=rule_groups,
            torrent_list=torrents,
            mediainfo=None,
            rejection_details=rejection_details,
        ) or []
        logger.info(f'标题搜索过滤完成，剩余 {len(filtered_torrents)} 个资源')
        return filtered_torrents

    async def async_search_by_id_stream(
            self, tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            mtype: MediaType = None, area: Optional[str] = "title",
            season: Optional[int] = None, sites: List[int] = None,
            cache_local: bool = False,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            source: Optional[str] = None, mediaid: Optional[str] = None,
            rule_groups: Optional[List[str]] = None,
    ) -> AsyncIterator[dict]:
        """
        根据数据源媒体 ID 渐进式搜索资源，先返回站点原始候选，再返回过滤匹配后的最终结果
        """
        if cache_local:
            await self.async_save_last_search_params(
                keyword=self._build_search_keyword(
                    source, mediaid, tmdbid, doubanid, bangumiid, anilistid
                ),
                mtype=mtype,
                area=area,
                season=season,
                sites=sites,
                rule_groups=rule_groups,
            )
        mediainfo = await self.async_recognize_media(
            source=source, mediaid=mediaid, tmdbid=tmdbid, doubanid=doubanid,
            bangumiid=bangumiid, anilistid=anilistid, mtype=mtype,
        )
        if not mediainfo:
            logger.error(
                f'{self._build_search_keyword(source, mediaid, tmdbid, doubanid, bangumiid, anilistid)} '
                '媒体信息识别失败！'
            )
            yield {
                "type": "error",
                "success": False,
                "message": "媒体信息识别失败"
            }
            return

        no_exists = self._build_season_no_exists(mediainfo, season=season)

        contexts: List[Context] = []
        async for event in self.async_process_stream(
            mediainfo=mediainfo,
            sites=sites,
            rule_groups=rule_groups,
            area=area,
            no_exists=no_exists,
        ):
            if event.get("type") == "done":
                contexts = event.get("contexts") or []
                if cache_local:
                    await self.async_save_cache(
                        event.get("diagnostics"),
                        self.__search_diagnostics_temp_file,
                    )
                    await self.async_save_cache(
                        event.get("rejected_items") or [],
                        self.__rejected_result_temp_file,
                    )
                event = {
                    key: value
                    for key, value in event.items()
                    if key != "contexts"
                }
            yield event

        if cache_local:
            await self.async_save_cache(contexts, self.__result_temp_file)
    @staticmethod
    def __prepare_params(mediainfo: MediaInfo,
                         keyword: Optional[str] = None,
                         no_exists: Dict[int, Dict[int, NotExistMediaInfo]] = None
                         ) -> Tuple[Dict[int, List[int]], List[str]]:
        """
        准备搜索参数
        """
        # 缺失的季集
        media_source, media_id = resolve_media_identity(media=mediainfo)
        mediakey = build_media_key(media_source, media_id)
        if no_exists and no_exists.get(mediakey):
            # 过滤剧集
            season_episodes = {sea: info.episodes
                               for sea, info in no_exists[mediakey].items()}
        elif mediainfo.season is not None:
            # 豆瓣只搜索当前季
            season_episodes = {mediainfo.season: []}
        else:
            season_episodes = None

        # 搜索关键词
        if keyword:
            keywords = [keyword]
        else:
            # 去重去空，但要保持顺序
            keywords = list(dict.fromkeys([k for k in [mediainfo.title,
                                                       mediainfo.original_title,
                                                       mediainfo.en_title,
                                                       mediainfo.hk_title,
                                                       mediainfo.tw_title,
                                                       mediainfo.sg_title] if k]))
            # 限制搜索关键词数量
            if settings.MAX_SEARCH_NAME_LIMIT:
                keywords = keywords[:settings.MAX_SEARCH_NAME_LIMIT]

        return season_episodes, keywords

    def __parse_result(self, torrents: List[TorrentInfo],
                       mediainfo: MediaInfo,
                       keyword: Optional[str] = None,
                       rule_groups: List[str] = None,
                       season_episodes: Dict[int, List[int]] = None,
                       custom_words: List[str] = None,
                       filter_params: Dict[str, str] = None,
                       diagnostics: Optional[Counter] = None,
                       rejection_details: Optional[List[dict]] = None,
                       rejected_items: Optional[List[dict]] = None) -> List[Context]:
        """
        处理搜索结果
        """
        if rejected_items is not None and rejection_details is None:
            rejection_details = []
        candidate_torrents = list(torrents) if rejected_items is not None else None
        def __do_filter(torrent_list: List[TorrentInfo], site_details: List[dict]) -> List[TorrentInfo]:
            """
            执行优先级过滤并收集具体规则明细
            """
            return self.filter_torrents(rule_groups=rule_groups,
                                        torrent_list=torrent_list,
                                        mediainfo=mediainfo,
                                        rejection_details=site_details,
                                        custom_words=custom_words) or []

        def __do_site_filter(torrent_list: List[TorrentInfo]) -> Tuple[List[TorrentInfo], Counter, List[dict]]:
            """
            执行单个站点的过滤流程并返回本站点独立计数与明细。
            """
            site_counts = Counter()
            site_details = []
            if not torrent_list:
                return [], site_counts, site_details

            filtered_torrents = torrent_list
            if filter_params:
                handler = TorrentHelper()
                before_count = len(filtered_torrents)
                filtered_torrents = [
                    t for t in filtered_torrents
                    if handler.filter_torrent(
                        t,
                        filter_params,
                        rejection_details=site_details,
                        mediainfo=mediainfo,
                        custom_words=custom_words,
                    )
                ]
                site_counts["filter_params"] += before_count - len(filtered_torrents)

            if rule_groups and filtered_torrents:
                before_count = len(filtered_torrents)
                filtered_torrents = __do_filter(filtered_torrents, site_details)
                site_counts["filter_rules"] += before_count - len(filtered_torrents)

            return filtered_torrents, site_counts, site_details

        def __do_parallel_filter(torrent_list: List[TorrentInfo]) -> List[TorrentInfo]:
            """
            按站点并发执行过滤，保持站点内顺序不变
            """
            if not torrent_list or (not filter_params and not rule_groups):
                return torrent_list

            site_torrents: Dict[Tuple[Optional[int], Optional[str]], List[TorrentInfo]] = {}
            for t in torrent_list:
                site_key = (t.site, t.site_name)
                if site_key not in site_torrents:
                    site_torrents[site_key] = []
                site_torrents[site_key].append(t)

            if len(site_torrents) <= 1:
                filtered_torrents, site_counts, site_details = __do_site_filter(torrent_list)
                if diagnostics is not None:
                    diagnostics.update(site_counts)
                if rejection_details is not None:
                    rejection_details.extend(site_details)
                return filtered_torrents

            finished_count = 0
            filtered_by_site: Dict[Tuple[Optional[int], Optional[str]], List[TorrentInfo]] = {}
            max_workers = min(len(site_torrents), settings.CONF.threadpool or len(site_torrents))
            with ThreadPoolExecutor(max_workers=max_workers) as executor:
                all_tasks = {
                    executor.submit(__do_site_filter, site_torrent_list): site_key
                    for site_key, site_torrent_list in site_torrents.items()
                }
                for future in as_completed(all_tasks):
                    finished_count += 1
                    site_key = all_tasks[future]
                    try:
                        filtered_torrents, site_counts, site_details = future.result()
                    except Exception as err:
                        logger.error(
                            f"站点 {site_key[1] or site_key[0]} 并发过滤异常，已隔离该站点保留其余站点结果：{err}"
                        )
                        filtered_by_site[site_key] = []
                    else:
                        filtered_by_site[site_key] = filtered_torrents
                        if diagnostics is not None:
                            diagnostics.update(site_counts)
                        if rejection_details is not None:
                            rejection_details.extend(site_details)
                    progress.update(
                        value=finished_count / len(site_torrents) * 50,
                        text=f'正在过滤，已完成 {finished_count} / {len(site_torrents)} 个站点 ...'
                    )

            filtered_ids = {
                id(t)
                for filtered_torrents in filtered_by_site.values()
                for t in filtered_torrents
            }
            return [t for t in torrent_list if id(t) in filtered_ids]

        if not torrents:
            logger.warn(f'{keyword or mediainfo.title} 未搜索到资源')
            return []

        # 开始新进度，确保提前返回或异常时必定闭合 ProgressKey.Search
        progress = ProgressHelper(ProgressKey.Search)
        progress.start()
        try:
            # 开始过滤
            progress.update(value=0, text=f'开始过滤，总 {len(torrents)} 个资源，请稍候...')
            # 匹配订阅附加参数
            if filter_params:
                logger.info(f'开始附加参数过滤，附加参数：{filter_params} ...')
            # 开始过滤规则过滤
            if rule_groups is None:
                # 取搜索过滤规则
                rule_groups: List[str] = SystemConfigOper().get(SystemConfigKey.SearchFilterRuleGroups)
            if rule_groups:
                logger.info(f'开始过滤规则/剧集过滤，使用规则组：{rule_groups} ...')
            torrents = __do_parallel_filter(torrents)
            if rule_groups:
                if not torrents:
                    logger.warn(f'{keyword or mediainfo.title} 没有符合过滤规则的资源')
                    if rejected_items is not None:
                        self._collect_rejected_items(
                            torrents=candidate_torrents or [],
                            retained_torrents=[],
                            rejection_details=rejection_details or [],
                            rejected_items=rejected_items,
                            mediainfo=mediainfo,
                        )
                    progress.update(value=100, text=f'{keyword or mediainfo.title} 没有符合过滤规则的资源')
                    return []
                logger.info(f"过滤规则/剧集过滤完成，剩余 {len(torrents)} 个资源")
            # 过滤完成
            progress.update(value=50, text=f'过滤完成，剩余 {len(torrents)} 个资源')

            # 总数
            _total = len(torrents)
            # 已处理数
            _count = 0

            # 开始匹配
            _match_torrents = []
            disambiguation_cache: Dict[
                Tuple[str, str, str, Optional[int], Optional[int]],
                Optional[MediaInfo],
            ] = {}
            try:
                # 英文标题应该在别名/原标题中，不需要再匹配
                logger.info(f"开始匹配结果 标题：{mediainfo.title}，原标题：{mediainfo.original_title}，别名：{mediainfo.names}")
                progress.update(value=51, text=f'开始匹配，总 {_total} 个资源 ...')
                for torrent in torrents:
                    if global_vars.is_system_stopped:
                        break
                    _count += 1
                    progress.update(value=(_count / _total) * 96,
                                    text=f'正在匹配 {torrent.site_name}，已完成 {_count} / {_total} ...')
                    if not torrent.title:
                        if diagnostics is not None:
                            diagnostics["title_missing"] += 1
                        if rejected_items is not None:
                            rejection_details.append({"code": "title_missing", "torrent": torrent})
                        continue

                    # 识别元数据
                    torrent_meta = MetaInfo(title=torrent.title, subtitle=torrent.description,
                                            custom_words=custom_words)
                    if torrent.title != torrent_meta.org_string:
                        logger.info(f"种子名称应用识别词后发生改变：{torrent.title} => {torrent_meta.org_string}")
                    # 季集数过滤
                    if season_episodes \
                            and not TorrentHelper.match_season_episodes(torrent=torrent,
                                                                        meta=torrent_meta,
                                                                        season_episodes=season_episodes):
                        if diagnostics is not None:
                            diagnostics["scope_mismatch"] += 1
                        if rejected_items is not None:
                            rejection_details.append({"code": "scope_mismatch", "torrent": torrent})
                        continue
                    # 比对IMDBID
                    if torrent.imdbid \
                            and mediainfo.imdb_id \
                            and torrent.imdbid == mediainfo.imdb_id:
                        logger.info(f'{mediainfo.title} 通过IMDBID匹配到资源：{torrent.site_name} - {torrent.title}')
                        _match_torrents.append((torrent, torrent_meta, "imdbid"))
                        continue

                    # 比对种子
                    if TorrentHelper.match_torrent(mediainfo=mediainfo,
                                                   torrent_meta=torrent_meta,
                                                   torrent=torrent):
                        if not TorrentHelper.requires_identity_disambiguation(
                            mediainfo=mediainfo,
                            torrent_meta=torrent_meta,
                            torrent=torrent,
                        ) or self._same_work_matched(
                            mediainfo=mediainfo,
                            torrent_meta=torrent_meta,
                            torrent=torrent,
                            cache=disambiguation_cache,
                        ):
                            # 匹配成功
                            _match_torrents.append((torrent, torrent_meta, "title"))
                            continue
                    if diagnostics is not None:
                        diagnostics["identity_mismatch"] += 1
                    if rejected_items is not None:
                        rejection_details.append({"code": "identity_mismatch", "torrent": torrent})
                progress.update(value=97,
                                text=f'匹配完成，共匹配到 {len(_match_torrents)} 个资源')

                # 仅在输出上下文副本上裁剪重字段，严禁原地 clear 破坏调用方与后续规则组共用的 MediaInfo
                context_mediainfo = self._slim_mediainfo_for_cache(mediainfo)
                # 组装上下文
                contexts = [
                    Context(
                        torrent_info=t[0],
                        media_info=context_mediainfo,
                        meta_info=t[1],
                        resource_source="search",
                        match_source=t[2],
                        candidate_recognized=False,
                        media_info_is_target=True,
                    ) for t in _match_torrents
                ]
            finally:
                torrents.clear()
                del torrents
                _match_torrents.clear()
                del _match_torrents

            # 排序
            progress.update(value=99,
                            text=f'正在对 {len(contexts)} 个资源进行排序，请稍候...')
            contexts = TorrentHelper.sort_torrents(contexts)

            # 结束进度
            logger.info(f'搜索完成，共 {len(contexts)} 个资源')
            progress.update(value=100,
                            text=f'搜索完成，共 {len(contexts)} 个资源')
        finally:
            progress.end()

        # 去重后返回
        before_dedup = len(contexts)
        deduplicated_contexts = self.__remove_duplicate(contexts)
        if rejected_items is not None and len(deduplicated_contexts) < before_dedup:
            retained_ids = {id(context.torrent_info) for context in deduplicated_contexts}
            for context in contexts:
                if id(context.torrent_info) not in retained_ids:
                    rejection_details.append({"code": "duplicate", "torrent": context.torrent_info})
        contexts = deduplicated_contexts
        if diagnostics is not None:
            diagnostics["duplicate"] += before_dedup - len(contexts)
        if rejected_items is not None:
            self._collect_rejected_items(
                torrents=candidate_torrents or [],
                retained_torrents=[context.torrent_info for context in contexts],
                rejection_details=rejection_details or [],
                rejected_items=rejected_items,
                mediainfo=mediainfo,
            )
        return contexts

    @staticmethod
    def _disambiguation_key(
            meta: MetaBase,
    ) -> Tuple[str, str, str, Optional[int], Optional[int]]:
        """
        按名称、年份及季范围缓存识别，避免同名同年的不同季互相复用结果。
        """
        return (
            meta.cn_name or "",
            meta.en_name or "",
            str(meta.year or ""),
            meta.begin_season,
            meta.end_season,
        )

    @classmethod
    def _same_work_matched(
            cls,
            mediainfo: MediaInfo,
            torrent_meta: MetaBase,
            torrent: TorrentInfo,
            cache: Dict[
                Tuple[str, str, str, Optional[int], Optional[int]],
                Optional[MediaInfo],
            ],
    ) -> bool:
        """
        目标或资源缺少年份时核对别名命中，只有明确属于另一部作品才跳过。
        """
        key = cls._disambiguation_key(torrent_meta)
        if key not in cache:
            cache[key] = MediaChain().recognize_by_meta(torrent_meta, obtain_images=False)
        candidate = cache[key]
        if not candidate:
            logger.debug(f"{torrent.site_name} - {torrent.title} 按名称未识别到作品，保留别名匹配结果")
            return True
        matched, evidence = TorrentHelper.match_same_work_evidence(
            target_mediainfo=mediainfo,
            candidate_mediainfo=candidate,
            torrent_meta=torrent_meta,
        )
        if matched:
            logger.debug(f"{torrent.site_name} - {torrent.title}，{evidence}，保留别名匹配结果")
        else:
            logger.info(f"跳过 {torrent.title}（{torrent.site_name}）：{evidence}")
        return matched

    @staticmethod
    def __remove_duplicate(_torrents: List[Context]) -> List[Context]:
        """
        去除重复的种子，保持先出现的高优先级/高做种项，并将链接与体积纳入去重键避免误并不同版本。

        :param _torrents: 排序后的种子上下文列表
        :return: 去重后的种子列表
        """
        seen_keys = set()
        seen_enclosures = set()
        result: List[Context] = []
        for context in _torrents:
            torrent = context.torrent_info
            enclosure = (getattr(torrent, "enclosure", None) or "").strip()
            size = getattr(torrent, "size", None) or 0
            if enclosure:
                enclosure_key = (torrent.site_name, enclosure)
                if enclosure_key in seen_enclosures:
                    continue
                seen_enclosures.add(enclosure_key)
            key = (
                torrent.site_name,
                torrent.title,
                torrent.description,
                enclosure,
                size,
            )
            if key in seen_keys:
                continue
            seen_keys.add(key)
            result.append(context)
        return result

    @staticmethod
    def _resolve_search_plan(
        area: Optional[str],
        mediainfo: Optional[MediaInfo],
        keywords: List[str],
    ) -> Tuple[str, List[str]]:
        """
        解析本轮搜索实际使用的搜索范围与关键词列表。

        当 ``area == "imdbid"`` 时：
        - 存在有效 ``imdb_id`` 时仅按该 ID 搜索一次，避免多关键词外层循环重复全站请求；
        - 缺失 ``imdb_id`` 时自动回退为按标题关键词搜索，避免传入 ``keyword=None`` 退化拉取站点首页。
        """
        effective_area = area or "title"
        if effective_area != "imdbid":
            return effective_area, keywords
        imdb_id = (getattr(mediainfo, "imdb_id", None) or "").strip() if mediainfo else ""
        if imdb_id:
            return "imdbid", [imdb_id]
        title = getattr(mediainfo, "title", None) or ""
        logger.warning(f"{title} 缺少有效的 IMDB ID，回退为按标题关键词搜索")
        return "title", keywords

    def _has_effective_search_results(
        self,
        torrents: List[TorrentInfo],
        mediainfo: MediaInfo,
        rule_groups: Optional[List[str]] = None,
        season_episodes: Optional[Dict[int, List[int]]] = None,
        custom_words: Optional[List[str]] = None,
        filter_params: Optional[Dict[str, Any]] = None,
    ) -> bool:
        """
        判断当前关键词返回的原始种子中是否至少存在一条通过基础过滤与媒体匹配的有效结果。

        用于 ``SEARCH_MULTIPLE_NAME=False`` 场景下的早停判定，防止中文名返回无关或被规则过滤的
        噪声资源时提前中止，错失 ``original_title`` / ``en_title`` 的有效结果。
        """
        if not torrents:
            return False

        filtered = list(torrents)
        if filter_params:
            handler = TorrentHelper()
            filtered = [
                t for t in filtered
                if handler.filter_torrent(
                    t,
                    filter_params,
                    mediainfo=mediainfo,
                    custom_words=custom_words,
                )
            ]
            if not filtered:
                return False

        effective_rule_groups = rule_groups
        if effective_rule_groups is None:
            effective_rule_groups = SystemConfigOper().get(SystemConfigKey.SearchFilterRuleGroups)
        if effective_rule_groups:
            filtered = self.filter_torrents(
                rule_groups=effective_rule_groups,
                torrent_list=filtered,
                mediainfo=mediainfo,
                custom_words=custom_words,
            ) or []
            if not filtered:
                return False

        disambiguation_cache: Dict[
            Tuple[str, str, str, Optional[int], Optional[int]],
            Optional[MediaInfo],
        ] = {}
        media_imdb_id = getattr(mediainfo, "imdb_id", None)
        for torrent in filtered:
            if not torrent.title:
                continue
            torrent_meta = MetaInfo(
                title=torrent.title,
                subtitle=torrent.description,
                custom_words=custom_words,
            )
            if season_episodes and not TorrentHelper.match_season_episodes(
                torrent=torrent,
                meta=torrent_meta,
                season_episodes=season_episodes,
            ):
                continue
            if torrent.imdbid and media_imdb_id and torrent.imdbid == media_imdb_id:
                return True
            if TorrentHelper.match_torrent(
                mediainfo=mediainfo,
                torrent_meta=torrent_meta,
                torrent=torrent,
            ):
                if not TorrentHelper.requires_identity_disambiguation(
                    mediainfo=mediainfo,
                    torrent_meta=torrent_meta,
                    torrent=torrent,
                ) or self._same_work_matched(
                    mediainfo=mediainfo,
                    torrent_meta=torrent_meta,
                    torrent=torrent,
                    cache=disambiguation_cache,
                ):
                    return True
        return False

    def process(self, mediainfo: MediaInfo,
                keyword: Optional[str] = None,
                no_exists: Dict[int, Dict[int, NotExistMediaInfo]] = None,
                sites: List[int] = None,
                rule_groups: List[str] = None,
                area: Optional[str] = "title",
                custom_words: List[str] = None,
                filter_params: Dict[str, str] = None) -> List[Context]:
        """
        根据媒体信息搜索种子资源，精确匹配，应用过滤规则，同时根据no_exists过滤本地已存在的资源
        :param mediainfo: 媒体信息
        :param keyword: 搜索关键词
        :param no_exists: 缺失的媒体信息
        :param sites: 站点ID列表，为空时搜索所有站点
        :param rule_groups: 过滤规则组名称列表
        :param area: 搜索范围，title or imdbid
        :param custom_words: 自定义识别词列表
        :param filter_params: 过滤参数
        """

        # 非 TMDB 媒体清理标题并在缺失别名时补全识别信息
        mediainfo = self._resolve_search_mediainfo(
            mediainfo,
            keyword=keyword,
            log_prefix="开始搜索资源",
        )
        if not mediainfo:
            return []

        # 准备搜索参数
        season_episodes, keywords = self.__prepare_params(
            mediainfo=mediainfo,
            keyword=keyword,
            no_exists=no_exists
        )
        effective_area, search_keywords = self._resolve_search_plan(
            area=area,
            mediainfo=mediainfo,
            keywords=keywords,
        )

        # 站点搜索结果
        torrents: List[TorrentInfo] = []
        # 站点搜索次数
        search_count = 0

        # 多关键字执行搜索
        for idx, search_word in enumerate(search_keywords):
            # 强制休眠 1-10 秒
            if search_count > 0:
                logger.info(f"已搜索 {search_count} 次，强制休眠 1-10 秒 ...")
                time.sleep(random.randint(1, 10))

            # 搜索站点
            results = self.__search_all_sites(
                mediainfo=mediainfo,
                keyword=search_word,
                sites=sites,
                area=effective_area
            ) or []
            # 合并结果

            search_count += 1
            torrents.extend(results)

            # 未开启多名称搜索时，仅当本轮结果存在通过基础过滤与匹配的有效候选才早停
            if self._should_check_early_stop(results, idx, len(search_keywords)):
                if self._has_effective_search_results(
                    torrents=results,
                    mediainfo=mediainfo,
                    rule_groups=rule_groups,
                    season_episodes=season_episodes,
                    custom_words=custom_words,
                    filter_params=filter_params,
                ):
                    logger.info(f"关键词 {search_word} 已命中有效资源，停止继续搜索其余关键词")
                    break
                logger.info(
                    f"关键词 {search_word} 返回 {len(results)} 个原始资源但均未通过基础匹配/过滤，继续尝试下一关键词"
                )

        # 处理结果
        return self.__parse_result(
            torrents=torrents,
            mediainfo=mediainfo,
            keyword=keyword,
            rule_groups=rule_groups,
            season_episodes=season_episodes,
            custom_words=custom_words,
            filter_params=filter_params
        )

    async def async_process(self, mediainfo: MediaInfo,
                            keyword: Optional[str] = None,
                            no_exists: Dict[int, Dict[int, NotExistMediaInfo]] = None,
                            sites: List[int] = None,
                            rule_groups: List[str] = None,
                            area: Optional[str] = "title",
                            custom_words: List[str] = None,
                            filter_params: Dict[str, str] = None) -> List[Context]:
        """
        根据媒体信息异步搜索种子资源，精确匹配，应用过滤规则，同时根据no_exists过滤本地已存在的资源
        :param mediainfo: 媒体信息
        :param keyword: 搜索关键词
        :param no_exists: 缺失的媒体信息
        :param sites: 站点ID列表，为空时搜索所有站点
        :param rule_groups: 过滤规则组名称列表
        :param area: 搜索范围，title or imdbid
        :param custom_words: 自定义识别词列表
        :param filter_params: 过滤参数
        """

        # 非 TMDB 媒体清理标题并在缺失别名时补全识别信息
        mediainfo = await self._async_resolve_search_mediainfo(
            mediainfo,
            keyword=keyword,
            log_prefix="开始搜索资源",
        )
        if not mediainfo:
            return []

        # 准备搜索参数
        season_episodes, keywords = self.__prepare_params(
            mediainfo=mediainfo,
            keyword=keyword,
            no_exists=no_exists
        )
        effective_area, search_keywords = self._resolve_search_plan(
            area=area,
            mediainfo=mediainfo,
            keywords=keywords,
        )

        # 站点搜索结果
        torrents: List[TorrentInfo] = []
        # 站点搜索次数
        search_count = 0

        # 多关键字执行搜索
        for idx, search_word in enumerate(search_keywords):
            # 强制休眠 1-10 秒
            if search_count > 0:
                logger.info(f"已搜索 {search_count} 次，强制休眠 1-10 秒 ...")
                await asyncio.sleep(random.randint(1, 10))
            # 搜索站点
            results = await self.__async_search_all_sites(
                mediainfo=mediainfo,
                keyword=search_word,
                sites=sites,
                area=effective_area
            ) or []
            torrents.extend(results)
            search_count += 1
            # 未开启多名称搜索时，仅当本轮结果存在通过基础过滤与匹配的有效候选才早停
            if self._should_check_early_stop(results, idx, len(search_keywords)):
                if await run_in_threadpool(
                    self._has_effective_search_results,
                    torrents=results,
                    mediainfo=mediainfo,
                    rule_groups=rule_groups,
                    season_episodes=season_episodes,
                    custom_words=custom_words,
                    filter_params=filter_params,
                ):
                    logger.info(f"关键词 {search_word} 已命中有效资源，停止继续搜索其余关键词")
                    break
                logger.info(
                    f"关键词 {search_word} 返回 {len(results)} 个原始资源但均未通过基础匹配/过滤，继续尝试下一关键词"
                )

        # 处理结果
        return await run_in_threadpool(self.__parse_result,
                                       torrents=torrents,
                                       mediainfo=mediainfo,
                                       keyword=keyword,
                                       rule_groups=rule_groups,
                                       season_episodes=season_episodes,
                                       custom_words=custom_words,
                                       filter_params=filter_params
                                       )

    async def async_process_stream(self, mediainfo: MediaInfo,
                                   keyword: Optional[str] = None,
                                   no_exists: Dict[int, Dict[int, NotExistMediaInfo]] = None,
                                   sites: List[int] = None,
                                   rule_groups: List[str] = None,
                                   area: Optional[str] = "title",
                                   custom_words: List[str] = None,
                                   filter_params: Dict[str, str] = None) -> AsyncIterator[dict]:
        """
        根据媒体信息渐进式搜索种子资源，先返回站点候选，再返回过滤匹配后的最终结果
        """

        # 非 TMDB 媒体清理标题并在缺失别名时补全识别信息
        mediainfo = await self._async_resolve_search_mediainfo(
            mediainfo,
            keyword=keyword,
            log_prefix="开始渐进式搜索资源",
        )
        if not mediainfo:
            yield {
                "type": "error",
                "success": False,
                "message": "媒体信息识别失败"
            }
            return

        # 准备搜索参数
        season_episodes, keywords = self.__prepare_params(
            mediainfo=mediainfo,
            keyword=keyword,
            no_exists=no_exists
        )
        effective_area, search_keywords = self._resolve_search_plan(
            area=area,
            mediainfo=mediainfo,
            keywords=keywords,
        )

        torrents: List[TorrentInfo] = []
        candidate_contexts: List[Context] = []
        observations: List[SearchDiagnosticSite] = []
        counts = Counter()
        rejection_details = []
        rejected_items: List[dict] = []
        search_count = 0

        for idx, search_word in enumerate(search_keywords):
            if search_count > 0:
                logger.info(f"已搜索 {search_count} 次，强制休眠 1-10 秒 ...")
                await asyncio.sleep(random.randint(1, 10))

            keyword_results: List[TorrentInfo] = []
            async for event in self.__async_search_all_sites_stream(
                    mediainfo=mediainfo,
                    keyword=search_word,
                    sites=sites,
                    area=effective_area):
                result = event.pop("items", []) or []
                site_diagnostic = self._extract_stream_site_diagnostic(event, len(result))
                if site_diagnostic is not None:
                    observations.append(site_diagnostic)
                torrents.extend(result)
                keyword_results.extend(result)
                batch_contexts = [
                    Context(
                        meta_info=MetaInfo(title=torrent.title, subtitle=torrent.description),
                        media_info=mediainfo,
                        torrent_info=torrent,
                        resource_source="search",
                        media_info_is_target=True,
                    )
                    for torrent in result
                ]
                candidate_contexts.extend(batch_contexts)
                yield {
                    **event,
                    "type": "append",
                    "stage": "searching",
                    "items": [context.to_dict() for context in batch_contexts],
                    "total_items": len(candidate_contexts)
                }

            search_count += 1
            if self._should_check_early_stop(keyword_results, idx, len(search_keywords)):
                if await run_in_threadpool(
                    self._has_effective_search_results,
                    torrents=keyword_results,
                    mediainfo=mediainfo,
                    rule_groups=rule_groups,
                    season_episodes=season_episodes,
                    custom_words=custom_words,
                    filter_params=filter_params,
                ):
                    logger.info(f"关键词 {search_word} 已命中有效资源，停止继续搜索其余关键词")
                    break
                logger.info(
                    f"关键词 {search_word} 返回 {len(keyword_results)} 个原始资源但均未通过基础匹配/过滤，继续尝试下一关键词"
                )

        yield {
            "type": "progress",
            "stage": "filtering",
            "value": 98,
            "text": f"正在过滤匹配 {len(torrents)} 个候选资源 ..."
        }

        candidates = len(torrents)
        contexts = await run_in_threadpool(self.__parse_result,
                                           torrents=torrents,
                                           mediainfo=mediainfo,
                                           keyword=keyword,
                                           rule_groups=rule_groups,
                                           season_episodes=season_episodes,
                                           custom_words=custom_words,
                                           filter_params=filter_params,
                                           diagnostics=counts,
                                           rejection_details=rejection_details,
                                           rejected_items=rejected_items)
        diagnostics_rule_groups = rule_groups
        if diagnostics_rule_groups is None:
            diagnostics_rule_groups = SystemConfigOper().get(SystemConfigKey.SearchFilterRuleGroups)
        diagnostics = self._build_search_diagnostics(
            observations=observations,
            candidates=candidates,
            retained=len(contexts),
            counts=counts,
            mediainfo=mediainfo,
            rule_groups=diagnostics_rule_groups,
            rejection_details=rejection_details,
        )
        final_items = [context.to_dict() for context in contexts]
        yield {
            "type": "replace",
            "stage": "filtered",
            "value": 100,
            "text": f"过滤匹配完成，共 {len(contexts)} 个资源",
            "items": final_items,
            "total_items": len(contexts)
        }
        yield {
            "type": "done",
            "stage": "done",
            "text": f"搜索完成，共 {len(contexts)} 个资源",
            "items": final_items,
            "total_items": len(contexts),
            "contexts": contexts,
            "diagnostics": diagnostics.model_dump(mode="json"),
            "rejected_items": rejected_items,
        }

    def __search_all_sites(self, keyword: str,
                           mediainfo: Optional[MediaInfo] = None,
                           sites: List[int] = None,
                           page: Optional[int] = 0,
                           area: Optional[str] = "title") -> Optional[List[TorrentInfo]]:
        """
        多线程搜索多个站点
        :param mediainfo:  识别的媒体信息
        :param keyword:  搜索关键词
        :param sites:  指定站点ID列表，如有则只搜索指定站点，否则搜索所有站点
        :param page:  搜索页码
        :param area:  搜索区域 title or imdbid
        :reutrn: 资源列表
        """
        effective_keyword, missing_imdbid = self._resolve_site_search_keyword(
            area=area,
            keyword=keyword,
            mediainfo=mediainfo,
        )
        if missing_imdbid:
            return []

        indexer_sites = self._get_target_indexer_sites(sites=sites)
        if not indexer_sites:
            logger.warning('未开启任何有效站点，无法搜索资源')
            return []

        # 开始进度
        progress = ProgressHelper(ProgressKey.Search)
        progress.start()
        try:
            # 开始计时
            start_time = datetime.now()
            search_pages = self._build_search_pages(page)
            total_timeout = self._resolve_all_sites_search_timeout(indexer_sites, len(search_pages))
            deadline = time.monotonic() + total_timeout
            # 总数
            total_num = len(indexer_sites) * len(search_pages)
            # 完成数
            finish_count = 0
            # 更新进度
            progress.update(value=0,
                            text=f"开始搜索，共 {len(indexer_sites)} 个站点，{len(search_pages)} 页 ...")
            # 结果集
            results = []
            # 同一站点按页顺序抓取，避免空页后仍继续请求该站点的后续页。
            max_workers = min(len(indexer_sites), settings.CONF.threadpool or len(indexer_sites))
            executor = ThreadPoolExecutor(max_workers=max_workers)
            pending_tasks = {}
            timed_out = False

            def submit_site_page(site: dict, page_index: int):
                """
                提交单个站点页搜索任务，并记录该任务对应的站点和页码位置。
                """
                search_page = search_pages[page_index]
                search_keyword = effective_keyword
                task = executor.submit(self.search_torrents, site=site,
                                       keyword=search_keyword,
                                       mtype=mediainfo.type if mediainfo else None,
                                       page=search_page)
                pending_tasks[task] = (site, page_index, search_page, search_keyword)

            try:
                for site in indexer_sites:
                    submit_site_page(site=site, page_index=0)

                while pending_tasks:
                    if global_vars.is_system_stopped:
                        break
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        timed_out = True
                        logger.warning(
                            f"全站搜索达到安全超时上限（{total_timeout:.1f}s），"
                            f"跳过未完成站点：{self._format_pending_site_names(pending_tasks)}"
                        )
                        break
                    done_tasks, _ = wait(
                        pending_tasks,
                        timeout=remaining,
                        return_when=FIRST_COMPLETED,
                    )
                    if not done_tasks:
                        timed_out = True
                        logger.warning(
                            f"全站搜索等待超时（{total_timeout:.1f}s），"
                            f"跳过未完成站点：{self._format_pending_site_names(pending_tasks)}"
                        )
                        break
                    for future in done_tasks:
                        site, page_index, search_page, search_keyword = pending_tasks.pop(future)
                        finish_count += 1
                        page_failed = False
                        try:
                            result = future.result()
                        except Exception as err:
                            page_failed = True
                            result = []
                            if page_index > 0:
                                logger.warning(
                                    f"{site.get('name')} 第 {search_page} 页搜索失败，"
                                    f"按没有更多结果结束该站点翻页：{err}"
                                )
                            else:
                                logger.error(f"{site.get('name')} 第 {search_page} 页搜索异常：{err}")
                        if result:
                            results.extend(result)
                        if (
                            not page_failed
                            and self._should_continue_search_pages(
                                site=site, page_results=result, keyword=search_keyword
                            )
                            and page_index + 1 < len(search_pages)
                        ):
                            submit_site_page(site=site, page_index=page_index + 1)
                        elif not page_failed:
                            logger.debug(
                                f"{site.get('name')} 第 {search_page} 页返回 {len(result or [])} 条，停止继续翻页"
                            )
                        logger.info(f"站点搜索进度：{finish_count} / {total_num}")
                        progress.update(value=finish_count / total_num * 100,
                                        text=f"正在搜索{keyword or ''}，已完成 {finish_count} / {total_num} 个请求 ...")
            finally:
                for task in pending_tasks:
                    task.cancel()
                # 超时或系统停止时不阻塞等待卡死线程退出，避免拖死整轮订阅搜索
                executor.shutdown(
                    wait=not (timed_out or global_vars.is_system_stopped),
                    cancel_futures=True,
                )
            self._finish_search_progress(
                progress,
                start_time=start_time,
                result_count=len(results),
            )
        finally:
            # 结束进度
            progress.end()

        # 返回
        return results

    async def __async_search_all_sites(self, keyword: str,
                                       mediainfo: Optional[MediaInfo] = None,
                                       sites: List[int] = None,
                                       page: Optional[int] = 0,
                                       area: Optional[str] = "title") -> Optional[List[TorrentInfo]]:
        """
        异步搜索多个站点
        :param mediainfo:  识别的媒体信息
        :param keyword:  搜索关键词
        :param sites:  指定站点ID列表，如有则只搜索指定站点，否则搜索所有站点
        :param page:  搜索页码
        :param area:  搜索区域 title or imdbid
        :reutrn: 资源列表
        """
        effective_keyword, missing_imdbid = self._resolve_site_search_keyword(
            area=area,
            keyword=keyword,
            mediainfo=mediainfo,
        )
        if missing_imdbid:
            return []

        indexer_sites = await self._async_get_target_indexer_sites(sites=sites)
        if not indexer_sites:
            logger.warning('未开启任何有效站点，无法搜索资源')
            return []

        # 开始进度
        progress = ProgressHelper(ProgressKey.Search)
        progress.start()
        try:
            # 开始计时
            start_time = datetime.now()
            search_pages = self._build_search_pages(page)
            total_timeout = self._resolve_all_sites_search_timeout(indexer_sites, len(search_pages))
            deadline = time.monotonic() + total_timeout
            # 总数
            total_num = len(indexer_sites) * len(search_pages)
            # 完成数
            finish_count = 0
            # 更新进度
            progress.update(value=0,
                            text=f"开始搜索，共 {len(indexer_sites)} 个站点，{len(search_pages)} 页 ...")
            # 结果集
            results = []
            semaphore = asyncio.Semaphore(settings.CONF.threadpool or total_num)

            async def search_site_page(site: dict, search_page: int) -> List[TorrentInfo]:
                """
                控制单次站点页请求的并发量，并返回该页的资源列表。
                """
                async with semaphore:
                    return await self.async_search_torrents(site=site,
                                                            keyword=effective_keyword,
                                                            mtype=mediainfo.type if mediainfo else None,
                                                            page=search_page)

            pending_tasks = {}

            def submit_site_page(site: dict, page_index: int):
                """
                提交异步站点页搜索任务，并记录该任务对应的站点和页码位置。
                """
                search_page = search_pages[page_index]
                search_keyword = effective_keyword
                task = asyncio.create_task(search_site_page(site=site, search_page=search_page))
                pending_tasks[task] = (site, page_index, search_page, search_keyword)

            for site in indexer_sites:
                submit_site_page(site=site, page_index=0)

            try:
                while pending_tasks:
                    if global_vars.is_system_stopped:
                        break
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        logger.warning(
                            f"异步全站搜索达到安全超时上限（{total_timeout:.1f}s），"
                            f"跳过未完成站点：{self._format_pending_site_names(pending_tasks)}"
                        )
                        break
                    done_tasks, _ = await asyncio.wait(
                        pending_tasks.keys(),
                        timeout=remaining,
                        return_when=asyncio.FIRST_COMPLETED,
                    )
                    if not done_tasks:
                        logger.warning(
                            f"异步全站搜索等待超时（{total_timeout:.1f}s），"
                            f"跳过未完成站点：{self._format_pending_site_names(pending_tasks)}"
                        )
                        break
                    for future in done_tasks:
                        site, page_index, search_page, search_keyword = pending_tasks.pop(future)
                        finish_count += 1
                        page_failed = False
                        try:
                            result = await future
                        except Exception as err:
                            page_failed = True
                            result = []
                            if page_index > 0:
                                logger.warning(
                                    f"{site.get('name')} 第 {search_page} 页搜索失败，"
                                    f"按没有更多结果结束该站点翻页：{err}"
                                )
                            else:
                                logger.error(f"{site.get('name')} 第 {search_page} 页搜索异常：{err}")
                        if result:
                            results.extend(result)
                        if (
                            not page_failed
                            and self._should_continue_search_pages(
                                site=site, page_results=result, keyword=search_keyword
                            )
                            and page_index + 1 < len(search_pages)
                        ):
                            submit_site_page(site=site, page_index=page_index + 1)
                        elif not page_failed:
                            logger.debug(
                                f"{site.get('name')} 第 {search_page} 页返回 {len(result or [])} 条，停止继续翻页"
                            )
                        logger.info(f"站点搜索进度：{finish_count} / {total_num}")
                        progress.update(value=finish_count / total_num * 100,
                                        text=f"正在搜索{keyword or ''}，已完成 {finish_count} / {total_num} 个请求 ...")
            finally:
                await self._cancel_pending_async_tasks(pending_tasks)

            self._finish_search_progress(
                progress,
                start_time=start_time,
                result_count=len(results),
            )
        finally:
            # 结束进度
            progress.end()

        # 返回
        return results

    async def __async_search_all_sites_stream(self, keyword: str,
                                              mediainfo: Optional[MediaInfo] = None,
                                              sites: List[int] = None,
                                              page: Optional[int] = 0,
                                              area: Optional[str] = "title") -> AsyncIterator[Dict[str, Any]]:
        """
        异步搜索多个站点，按站点完成顺序渐进式返回结果
        :param mediainfo:  识别的媒体信息
        :param keyword:  搜索关键词
        :param sites:  指定站点ID列表，如有则只搜索指定站点，否则搜索所有站点
        :param page:  搜索页码
        :param area:  搜索区域 title or imdbid
        """
        effective_keyword, missing_imdbid = self._resolve_site_search_keyword(
            area=area,
            keyword=keyword,
            mediainfo=mediainfo,
        )
        if missing_imdbid:
            yield {
                "type": "done",
                "stage": "searching",
                "value": 100,
                "text": "缺少有效的 IMDB ID，无法搜索资源",
                "items": [],
                "finished": 0,
                "total": 0
            }
            return

        indexer_sites = await self._async_get_target_indexer_sites(sites=sites)
        if not indexer_sites:
            logger.warning('未开启任何有效站点，无法搜索资源')
            yield {
                "type": "done",
                "stage": "searching",
                "value": 100,
                "text": "未开启任何有效站点，无法搜索资源",
                "items": [],
                "finished": 0,
                "total": 0
            }
            return

        progress = ProgressHelper(ProgressKey.Search)
        progress.start()
        try:
            start_time = datetime.now()
            search_pages = self._build_search_pages(page)
            total_timeout = self._resolve_all_sites_search_timeout(indexer_sites, len(search_pages))
            deadline = time.monotonic() + total_timeout
            total_num = len(indexer_sites) * len(search_pages)
            finish_count = 0
            progress.update(value=0,
                            text=f"开始搜索，共 {len(indexer_sites)} 个站点，{len(search_pages)} 页 ...")
            yield {
                "type": "progress",
                "stage": "searching",
                "value": 0,
                "text": f"开始搜索，共 {len(indexer_sites)} 个站点，{len(search_pages)} 页 ...",
                "items": [],
                "finished": 0,
                "total": total_num
            }

            semaphore = asyncio.Semaphore(settings.CONF.threadpool or total_num)

            async def search_site(site: dict, search_page: int) -> Tuple[List[TorrentInfo], SearchDiagnosticSite]:
                """
                搜索单个站点页，并返回本次请求的可信状态观察。
                """
                async with semaphore:
                    with capture_site_search_observation() as observation:
                        site_result = await self.async_search_torrents(site=site,
                                                                       keyword=effective_keyword,
                                                                       mtype=mediainfo.type if mediainfo else None,
                                                                       page=search_page)
                    site_result = site_result or []
                    if observation.reported:
                        site_diagnostic = SearchDiagnosticSite(
                            site_id=site.get("id"),
                            site_name=site.get("name") or "未知站点",
                            attempted=observation.attempted,
                            outcome=observation.outcome,
                            raw_count=observation.raw_count,
                        )
                    else:
                        site_diagnostic = SearchDiagnosticSite(
                            site_id=site.get("id"),
                            site_name=site.get("name") or "未知站点",
                            attempted=True,
                            outcome="success" if site_result else "empty",
                            raw_count=len(site_result),
                        )
                    return site_result, site_diagnostic

            tasks = {}

            def submit_site_page(site: dict, page_index: int):
                """
                提交渐进式站点页搜索任务，并保留站点和页码上下文。
                """
                search_page = search_pages[page_index]
                search_keyword = effective_keyword
                task = asyncio.create_task(search_site(site=site, search_page=search_page))
                tasks[task] = (site, page_index, search_page, search_keyword)

            for site in indexer_sites:
                submit_site_page(site=site, page_index=0)

            results_count = 0
            timed_out_entries: List[Tuple[dict, int, int, Any]] = []
            try:
                while tasks:
                    if global_vars.is_system_stopped:
                        break
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        logger.warning(
                            f"流式全站搜索达到安全超时上限（{total_timeout:.1f}s），"
                            f"跳过未完成站点：{self._format_pending_site_names(tasks)}"
                        )
                        timed_out_entries = list(tasks.values())
                        break
                    done_tasks, _ = await asyncio.wait(
                        tasks.keys(),
                        timeout=remaining,
                        return_when=asyncio.FIRST_COMPLETED,
                    )
                    if not done_tasks:
                        logger.warning(
                            f"流式全站搜索等待超时（{total_timeout:.1f}s），"
                            f"跳过未完成站点：{self._format_pending_site_names(tasks)}"
                        )
                        timed_out_entries = list(tasks.values())
                        break
                    for future in done_tasks:
                        site, page_index, search_page, search_keyword = tasks.pop(future)
                        finish_count += 1
                        page_failed = False
                        try:
                            result, site_diagnostic = await future
                        except Exception as err:
                            page_failed = True
                            result = []
                            if page_index > 0:
                                logger.warning(
                                    f"{site.get('name')} 第 {search_page} 页搜索失败，"
                                    f"按没有更多结果结束该站点翻页：{err}"
                                )
                                outcome = "empty"
                            else:
                                logger.error(f"{site.get('name')} 第 {search_page} 页搜索异常：{err}")
                                outcome = "error"
                            site_diagnostic = SearchDiagnosticSite(
                                site_id=site.get("id"),
                                site_name=site.get("name") or "未知站点",
                                attempted=True,
                                outcome=outcome,
                                raw_count=0,
                            )
                        results_count += len(result)
                        if (
                            not page_failed
                            and self._should_continue_search_pages(
                                site=site, page_results=result, keyword=search_keyword
                            )
                            and page_index + 1 < len(search_pages)
                        ):
                            submit_site_page(site=site, page_index=page_index + 1)
                        elif not page_failed:
                            logger.debug(
                                f"{site.get('name')} 第 {search_page} 页返回 {len(result)} 条，停止继续翻页"
                            )
                        logger.info(f"站点搜索进度：{finish_count} / {total_num}")
                        progress_value = finish_count / total_num * 100
                        progress_text = f"正在搜索{keyword or ''}，已完成 {finish_count} / {total_num} 个请求 ..."
                        progress.update(value=progress_value, text=progress_text)
                        yield {
                            "type": "append",
                            "stage": "searching",
                            "value": progress_value,
                            "text": progress_text,
                            "items": result,
                            "site": site.get("name"),
                            "site_id": site.get("id"),
                            "site_diagnostic": site_diagnostic,
                            "page": search_page,
                            "finished": finish_count,
                            "total": total_num,
                            "total_items": results_count
                        }
            finally:
                await self._cancel_pending_async_tasks(tasks)

            # 对因总超时被取消的站点补充 outcome="error" 诊断并计入站点健康失败统计
            if timed_out_entries:
                recorded_timeout_domains: set[str] = set()
                for site, _page_index, search_page, _search_keyword in timed_out_entries:
                    raw_domain = site.get("domain") or site.get("url") or ""
                    norm_domain = StringUtils.get_url_domain(raw_domain) if raw_domain else ""
                    if norm_domain and norm_domain not in recorded_timeout_domains:
                        recorded_timeout_domains.add(norm_domain)
                        try:
                            SiteHealthSentinel.record_failure(
                                norm_domain,
                                error_reason=f"流式搜索超时（>{total_timeout:.1f}s）",
                            )
                        except Exception as health_err:
                            logger.debug(f"记录超时站点 {norm_domain} 健康状态失败：{health_err}")
                    finish_count += 1
                    progress_value = min(finish_count / total_num * 100, 100)
                    progress_text = f"站点 {site.get('name') or '未知站点'} 搜索超时，已跳过"
                    yield {
                        "type": "append",
                        "stage": "searching",
                        "value": progress_value,
                        "text": progress_text,
                        "items": [],
                        "site": site.get("name"),
                        "site_id": site.get("id"),
                        "site_diagnostic": SearchDiagnosticSite(
                            site_id=site.get("id"),
                            site_name=site.get("name") or "未知站点",
                            attempted=True,
                            outcome="error",
                            raw_count=0,
                        ),
                        "page": search_page,
                        "finished": finish_count,
                        "total": total_num,
                        "total_items": results_count,
                    }

            self._finish_search_progress(
                progress,
                start_time=start_time,
                result_count=results_count,
            )
        finally:
            progress.end()

    @eventmanager.register(EventType.SiteDeleted)
    def remove_site(self, event: Event):
        """
        从搜索站点中移除与已删除站点相关的设置
        """
        if not event:
            return
        event_data = event.event_data or {}
        site_id = event_data.get("site_id")
        if not site_id:
            return
        if site_id == "*":
            # 清空搜索站点
            SystemConfigOper().set(SystemConfigKey.IndexerSites, [])
            return
        # 从选中的rss站点中移除
        selected_sites = SystemConfigOper().get(SystemConfigKey.IndexerSites) or []
        if site_id in selected_sites:
            selected_sites.remove(site_id)
            SystemConfigOper().set(SystemConfigKey.IndexerSites, selected_sites)

import re
from typing import Any, Dict, List, Optional, Tuple, Union

from cachetools import TTLCache
from sqlalchemy import or_, select
from sqlalchemy.exc import SQLAlchemyError
from sqlalchemy.orm import Session

from app.db import DbOper
from app.db.models.downloadhistory import DownloadHistory
from app.db.models.mediaserver import MediaServerItem
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.models.transferhistory import TransferHistory
from app.utils.media import normalize_media_source, parse_media_key

_TMDB_MAPPING_CACHE: TTLCache = TTLCache(maxsize=2048, ttl=7 * 24 * 3600)
_MAPPING_MODELS = (
    TransferHistory,
    DownloadHistory,
    Subscribe,
    SubscribeHistory,
)


def _normalize_item_type(mtype: Optional[str]) -> Optional[str]:
    """将英文或枚举媒体类型归一化为本地媒体库使用的中文类型标识。"""
    if mtype is None:
        return None
    raw = mtype.value if hasattr(mtype, "value") else str(mtype)
    text = raw.strip()
    if not text:
        return None
    lowered = text.casefold()
    if lowered in ("movie", "电影"):
        return "电影"
    if lowered in ("tv", "电视剧"):
        return "电视剧"
    return text


def _parse_positive_int(value: Any) -> Optional[int]:
    """将输入解析为正整数，布尔值或无效值返回 None。"""
    if value is None or isinstance(value, bool):
        return None
    try:
        parsed = int(str(value).strip())
    except (TypeError, ValueError):
        return None
    return parsed if parsed > 0 else None


def _parse_non_negative_int(value: Any) -> Optional[int]:
    """将输入解析为非负整数（保留第 0 季），无效值返回 None。"""
    if value is None or isinstance(value, bool):
        return None
    try:
        parsed = int(str(value).strip())
    except (TypeError, ValueError):
        return None
    return parsed if parsed >= 0 else None


def _parse_single_season(value: Any) -> Optional[int]:
    """从单季字符串（如 S00 / S02 / 0）提取非负季号，多季区间或非法值返回 None。"""
    parsed = _parse_non_negative_int(value)
    if parsed is not None:
        return parsed
    if not isinstance(value, str):
        return None
    matched = re.fullmatch(r"\s*S?(\d{1,3})\s*", value, re.IGNORECASE)
    return int(matched.group(1)) if matched else None


class MediaServerOper(DbOper):
    """
    媒体服务器数据管理
    """

    def __init__(self, db: Session = None):
        super().__init__(db)

    @staticmethod
    def cache_tmdb_mapping(
        media_source: Optional[str],
        media_id: Optional[Union[str, int]],
        tmdbid: Any,
        *,
        mtype: Optional[str] = None,
        season: Optional[int] = None,
    ) -> None:
        """
        记录已知的非 TMDB 媒体身份到 TMDB 身份的本地映射，供入库检查与跨源回查复用。

        :param media_source: 源媒体数据源（如 douban/bangumi/anilist）
        :param media_id: 源媒体原生标识
        :param tmdbid: 对应的 TMDB 数字标识
        :param mtype: 目标媒体类型（电影/电视剧或 movie/tv）
        :param season: 可选目标季号（含第 0 季）
        """
        normalized_source = normalize_media_source(media_source)
        normalized_id = str(media_id).strip() if media_id is not None else ""
        parsed_tmdbid = _parse_positive_int(tmdbid)
        if (
            not normalized_source
            or normalized_source == "themoviedb"
            or not normalized_id
            or not parsed_tmdbid
        ):
            return
        normalized_mtype = _normalize_item_type(mtype)
        parsed_season = _parse_non_negative_int(season)
        payload: Dict[str, Any] = {
            "tmdbid": parsed_tmdbid,
            "mtype": normalized_mtype,
            "season": parsed_season if normalized_mtype != "电影" else None,
        }
        if normalized_mtype:
            _TMDB_MAPPING_CACHE[(normalized_source, normalized_id, normalized_mtype)] = payload
        _TMDB_MAPPING_CACHE[(normalized_source, normalized_id, None)] = payload

    @staticmethod
    def get_cached_tmdb_mapping(
        media_source: Optional[str],
        media_id: Optional[Union[str, int]],
        *,
        mtype: Optional[str] = None,
    ) -> Optional[Dict[str, Any]]:
        """
        只读查询已缓存的非 TMDB 到 TMDB 映射，不触发任何网络请求。

        :param media_source: 源媒体数据源
        :param media_id: 源媒体原生标识
        :param mtype: 可选媒体类型
        :return: 命中时返回包含 tmdbid/mtype/season 的映射字典，否则返回 None
        """
        normalized_source = normalize_media_source(media_source)
        normalized_id = str(media_id).strip() if media_id is not None else ""
        if (
            not normalized_source
            or normalized_source == "themoviedb"
            or not normalized_id
        ):
            return None
        normalized_mtype = _normalize_item_type(mtype)
        if normalized_mtype:
            exact = _TMDB_MAPPING_CACHE.get((normalized_source, normalized_id, normalized_mtype))
            if exact:
                return dict(exact)
        fallback = _TMDB_MAPPING_CACHE.get((normalized_source, normalized_id, None))
        return dict(fallback) if fallback else None

    @staticmethod
    def clear_tmdb_mapping_cache() -> None:
        """清空进程内缓存的非 TMDB 到 TMDB 映射表。"""
        _TMDB_MAPPING_CACHE.clear()

    @staticmethod
    def __prepare_payload(kwargs: dict) -> dict:
        """
        过滤数据库模型不存在或不应由远端覆盖的字段
        """
        return {
            k: v for k, v in kwargs.items()
            if hasattr(MediaServerItem, k) and k != "id"
        }

    def add(self, **kwargs) -> bool:
        """
        新增媒体服务器数据
        """
        kwargs = self.__prepare_payload(kwargs)
        server = kwargs.get("server")
        item_id = kwargs.get("item_id")
        if not server or not item_id:
            return False
        item = MediaServerItem(**kwargs)
        if not item.get_by_server_itemid(self._db, server, item_id):
            item.create(self._db)
            return True
        return False

    def upsert(self, **kwargs) -> bool:
        """
        按媒体服务器和条目ID新增或更新数据
        """
        kwargs = self.__prepare_payload(kwargs)
        server = kwargs.get("server")
        item_id = kwargs.get("item_id")
        if not server or not item_id:
            return False

        item = MediaServerItem.get_by_server_itemid(self._db, server, item_id)
        if item:
            item.update(self._db, kwargs)
            return False

        MediaServerItem(**kwargs).create(self._db)
        return True

    def get_by_server_itemid(self, server: str, item_id: str) -> Optional[MediaServerItem]:
        """按服务器名称与条目 ID 查询单条本地缓存。"""
        if not server or not item_id:
            return None
        return MediaServerItem.get_by_server_itemid(self._db, server, str(item_id))

    def empty(self, server: Optional[str] = None):
        """
        清空媒体服务器数据
        """
        MediaServerItem.empty(self._db, server)

    def delete_stale(self, server: str, sync_time: str) -> int:
        """
        删除本轮同步未更新的旧数据
        """
        return MediaServerItem.delete_stale(self._db, server, sync_time)

    def delete_excluded_servers(self, servers: list[str]) -> int:
        """
        删除未启用或已移除媒体服务器的数据
        """
        return MediaServerItem.delete_excluded_servers(self._db, servers)

    @staticmethod
    def _normalize_query_identity(
        tmdbid: Any,
        media_source: Optional[str],
        media_id: Optional[Union[str, int]],
    ) -> Tuple[Optional[int], Optional[str], Optional[str]]:
        """规范化查询参数中的 tmdbid 与跨源身份对。"""
        parsed_tmdbid = _parse_positive_int(tmdbid)
        normalized_source = normalize_media_source(media_source)
        normalized_id = str(media_id).strip() if media_id is not None and str(media_id).strip() else None
        if normalized_id and ":" in normalized_id:
            key_source, key_id = parse_media_key(normalized_id)
            if key_source and key_id:
                normalized_source = normalized_source or key_source
                normalized_id = key_id
        if parsed_tmdbid is None and normalized_source == "themoviedb" and normalized_id:
            parsed_tmdbid = _parse_positive_int(normalized_id)
        return parsed_tmdbid, normalized_source, normalized_id

    @staticmethod
    def _matches_season(item: Optional[MediaServerItem], season: Optional[int]) -> Optional[MediaServerItem]:
        """校验媒体服务器缓存条目的季信息是否包含目标季号（兼容第 0 季及字符串键）。"""
        if not item:
            return None
        if season is None:
            return item
        seasoninfo = item.seasoninfo or {}
        if not isinstance(seasoninfo, dict) or not seasoninfo:
            return None
        if season in seasoninfo or str(season) in seasoninfo:
            return item
        return None

    @staticmethod
    def _merge_seasoninfo(items: List[MediaServerItem]) -> Dict[str, List[Any]]:
        """合并同一剧集在多库/多条目中的分季信息，保持季键归一化与集号有序去重。"""
        merged: Dict[str, List[Any]] = {}
        for item in items:
            raw_info = getattr(item, "seasoninfo", None)
            if not isinstance(raw_info, dict):
                continue
            for season_key, episodes in raw_info.items():
                norm_key = str(season_key)
                existing = merged.setdefault(norm_key, [])
                if isinstance(episodes, (list, tuple, set)):
                    for ep in episodes:
                        if ep not in existing:
                            existing.append(ep)
        for season_key, episodes in merged.items():
            try:
                merged[season_key] = sorted(episodes)
            except TypeError:
                pass
        return merged

    @classmethod
    def _select_matching_item(
        cls,
        items: List[MediaServerItem],
        season: Optional[int],
        mtype: Optional[str] = None,
    ) -> Optional[MediaServerItem]:
        """
        遍历全部匹配缓存行：指定季号时匹配首个含该季的条目，多行时合并分季视图且不污染 ORM 会话。
        """
        if not items:
            return None
        effective_season = None if mtype == "电影" else season
        if effective_season is not None:
            primary = next(
                (item for item in items if cls._matches_season(item, effective_season)),
                None,
            )
            if primary is None:
                return None
        else:
            primary = items[0]
        if len(items) == 1 or primary.item_type == "电影":
            return primary
        # 仅合并同服务器多库（或全量未指定 server 时同剧多行）的分季信息，并构造独立副本避免脏写数据库。
        same_server_items = [
            item for item in items if not primary.server or item.server == primary.server
        ]
        merge_source = same_server_items if len(same_server_items) > 1 else items
        merged_seasons = cls._merge_seasoninfo(merge_source)
        if not merged_seasons:
            return primary
        return MediaServerItem(
            id=primary.id,
            server=primary.server,
            library=primary.library,
            item_id=primary.item_id,
            item_type=primary.item_type,
            title=primary.title,
            original_title=primary.original_title,
            year=primary.year,
            tmdbid=primary.tmdbid,
            imdbid=primary.imdbid,
            tvdbid=primary.tvdbid,
            path=primary.path,
            seasoninfo=merged_seasons,
            note=primary.note,
            lst_mod_date=primary.lst_mod_date,
        )

    @staticmethod
    def _build_source_filter(model: Any, media_source: str, media_id: str) -> Any:
        """为本地历史/订阅模型构造非 TMDB 身份过滤条件。"""
        clauses = [
            (model.media_source == media_source) & (model.media_id == media_id),
        ]
        if media_source == "douban" and hasattr(model, "doubanid"):
            clauses.append(model.doubanid == media_id)
        elif media_source == "bangumi" and hasattr(model, "bangumiid"):
            parsed_id = _parse_positive_int(media_id)
            if parsed_id is not None:
                clauses.append(model.bangumiid == parsed_id)
        elif media_source == "anilist" and hasattr(model, "anilistid"):
            parsed_id = _parse_positive_int(media_id)
            if parsed_id is not None:
                clauses.append(model.anilistid == parsed_id)
        return or_(*clauses)

    @staticmethod
    def _extract_mapping_from_record(record: Any) -> Optional[Dict[str, Any]]:
        """从本地订阅或历史记录中提取 TMDB 映射目标。"""
        if not record:
            return None
        mapped_tmdbid = _parse_positive_int(getattr(record, "tmdbid", None))
        if not mapped_tmdbid:
            return None
        mapped_mtype = _normalize_item_type(getattr(record, "type", None))
        mapped_season = _parse_non_negative_int(getattr(record, "season", None))
        if mapped_season is None:
            mapped_season = _parse_single_season(getattr(record, "seasons", None))
        return {
            "tmdbid": mapped_tmdbid,
            "mtype": mapped_mtype,
            "season": mapped_season if mapped_mtype != "电影" else None,
        }

    def _find_db_tmdb_mapping(
        self,
        media_source: str,
        media_id: str,
        mtype: Optional[str] = None,
    ) -> Optional[Dict[str, Any]]:
        """从本地数据库已存在的历史与订阅记录中同步查找非 TMDB 到 TMDB 映射。"""
        if not self._db or not media_source or media_source == "themoviedb" or not media_id:
            return None
        normalized_mtype = _normalize_item_type(mtype)
        fallback_mapping: Optional[Dict[str, Any]] = None
        for model in _MAPPING_MODELS:
            try:
                source_filter = self._build_source_filter(model, media_source, media_id)
                base_query = (
                    self._db.query(model)
                    .filter(model.tmdbid.isnot(None), model.tmdbid > 0, source_filter)
                )
                if normalized_mtype:
                    exact_record = (
                        base_query.filter(model.type == normalized_mtype)
                        .order_by(model.id.desc())
                        .first()
                    )
                    exact_mapping = self._extract_mapping_from_record(exact_record)
                    if exact_mapping:
                        return exact_mapping
                if fallback_mapping is None:
                    any_record = base_query.order_by(model.id.desc()).first()
                    fallback_mapping = self._extract_mapping_from_record(any_record)
            except SQLAlchemyError:
                continue
        return fallback_mapping

    async def _async_find_db_tmdb_mapping(
        self,
        media_source: str,
        media_id: str,
        mtype: Optional[str] = None,
    ) -> Optional[Dict[str, Any]]:
        """从本地数据库已存在的历史与订阅记录中异步查找非 TMDB 到 TMDB 映射。"""
        if not self._db or not media_source or media_source == "themoviedb" or not media_id:
            return None
        normalized_mtype = _normalize_item_type(mtype)
        fallback_mapping: Optional[Dict[str, Any]] = None
        for model in _MAPPING_MODELS:
            try:
                source_filter = self._build_source_filter(model, media_source, media_id)
                base_stmt = select(model).filter(
                    model.tmdbid.isnot(None),
                    model.tmdbid > 0,
                    source_filter,
                )
                if normalized_mtype:
                    exact_result = await self._db.execute(
                        base_stmt.filter(model.type == normalized_mtype)
                        .order_by(model.id.desc())
                        .limit(1)
                    )
                    exact_mapping = self._extract_mapping_from_record(
                        exact_result.scalars().first()
                    )
                    if exact_mapping:
                        return exact_mapping
                if fallback_mapping is None:
                    any_result = await self._db.execute(
                        base_stmt.order_by(model.id.desc()).limit(1)
                    )
                    fallback_mapping = self._extract_mapping_from_record(
                        any_result.scalars().first()
                    )
            except SQLAlchemyError:
                continue
        return fallback_mapping

    def _query_by_tmdbid(
        self,
        tmdbid: int,
        mtype: Optional[str],
        season: Optional[int],
        server: Optional[str] = None,
    ) -> Optional[MediaServerItem]:
        """按 TMDB ID 及可选类型、季号、服务器名称同步查询本地媒体库缓存。"""
        candidate_types = [mtype] if mtype else (["电视剧"] if season is not None else ["电视剧", "电影"])
        for candidate_type in candidate_types:
            items = MediaServerItem.list_by_tmdbid(
                self._db,
                tmdbid=tmdbid,
                mtype=candidate_type,
                server=server,
            ) or []
            matched = self._select_matching_item(
                items,
                season=season if candidate_type != "电影" else None,
                mtype=candidate_type,
            )
            if matched:
                return matched
        return None

    async def _async_query_by_tmdbid(
        self,
        tmdbid: int,
        mtype: Optional[str],
        season: Optional[int],
        server: Optional[str] = None,
    ) -> Optional[MediaServerItem]:
        """按 TMDB ID 及可选类型、季号、服务器名称异步查询本地媒体库缓存。"""
        candidate_types = [mtype] if mtype else (["电视剧"] if season is not None else ["电视剧", "电影"])
        for candidate_type in candidate_types:
            items = await MediaServerItem.async_list_by_tmdbid(
                self._db,
                tmdbid=tmdbid,
                mtype=candidate_type,
                server=server,
            ) or []
            matched = self._select_matching_item(
                items,
                season=season if candidate_type != "电影" else None,
                mtype=candidate_type,
            )
            if matched:
                return matched
        return None

    def resolve_tmdb_mapping(
        self,
        media_source: Optional[str],
        media_id: Optional[Union[str, int]],
        *,
        mtype: Optional[str] = None,
    ) -> Optional[Dict[str, Any]]:
        """
        同步解析已知的非 TMDB 来源到 TMDB 映射（优先进程缓存，未命中回查本地历史/订阅表并回填缓存）。

        :param media_source: 源媒体数据源
        :param media_id: 源媒体原生标识
        :param mtype: 可选媒体类型
        :return: 命中时返回包含 tmdbid/mtype/season 的映射字典，否则返回 None
        """
        normalized_source = normalize_media_source(media_source)
        normalized_id = str(media_id).strip() if media_id is not None else ""
        if not normalized_source or normalized_source == "themoviedb" or not normalized_id:
            return None
        normalized_mtype = _normalize_item_type(mtype)
        cached_mapping = self.get_cached_tmdb_mapping(
            normalized_source,
            normalized_id,
            mtype=normalized_mtype,
        )
        if cached_mapping:
            return cached_mapping
        db_mapping = self._find_db_tmdb_mapping(
            normalized_source,
            normalized_id,
            mtype=normalized_mtype,
        )
        if db_mapping and db_mapping.get("tmdbid"):
            self.cache_tmdb_mapping(
                normalized_source,
                normalized_id,
                db_mapping["tmdbid"],
                mtype=db_mapping.get("mtype") or normalized_mtype,
                season=db_mapping.get("season"),
            )
            return db_mapping
        return None

    async def async_resolve_tmdb_mapping(
        self,
        media_source: Optional[str],
        media_id: Optional[Union[str, int]],
        *,
        mtype: Optional[str] = None,
    ) -> Optional[Dict[str, Any]]:
        """
        异步解析已知的非 TMDB 来源到 TMDB 映射（优先进程缓存，未命中回查本地历史/订阅表并回填缓存）。

        :param media_source: 源媒体数据源
        :param media_id: 源媒体原生标识
        :param mtype: 可选媒体类型
        :return: 命中时返回包含 tmdbid/mtype/season 的映射字典，否则返回 None
        """
        normalized_source = normalize_media_source(media_source)
        normalized_id = str(media_id).strip() if media_id is not None else ""
        if not normalized_source or normalized_source == "themoviedb" or not normalized_id:
            return None
        normalized_mtype = _normalize_item_type(mtype)
        cached_mapping = self.get_cached_tmdb_mapping(
            normalized_source,
            normalized_id,
            mtype=normalized_mtype,
        )
        if cached_mapping:
            return cached_mapping
        db_mapping = await self._async_find_db_tmdb_mapping(
            normalized_source,
            normalized_id,
            mtype=normalized_mtype,
        )
        if db_mapping and db_mapping.get("tmdbid"):
            self.cache_tmdb_mapping(
                normalized_source,
                normalized_id,
                db_mapping["tmdbid"],
                mtype=db_mapping.get("mtype") or normalized_mtype,
                season=db_mapping.get("season"),
            )
            return db_mapping
        return None

    def exists(self, **kwargs) -> Optional[MediaServerItem]:
        """
        判断媒体服务器数据是否存在；支持按 server 隔离，原来源未命中时复用已知非 TMDB 到 TMDB 映射回查。
        """
        tmdbid, media_source, media_id = self._normalize_query_identity(
            kwargs.get("tmdbid"),
            kwargs.get("media_source"),
            kwargs.get("media_id"),
        )
        mtype = _normalize_item_type(kwargs.get("mtype"))
        season = _parse_non_negative_int(kwargs.get("season"))
        raw_server = kwargs.get("server")
        server = str(raw_server).strip() if raw_server is not None and str(raw_server).strip() else None
        item: Optional[MediaServerItem] = None

        if tmdbid:
            # 优先按TMDBID查
            item = self._query_by_tmdbid(
                tmdbid=tmdbid, mtype=mtype, season=season, server=server
            )
        elif kwargs.get("title"):
            # 按标题、类型、年份查全部匹配行，避免多库分季时 .first() 漏报
            raw_items = MediaServerItem.list_by_title(
                self._db,
                title=kwargs.get("title"),
                mtype=mtype,
                year=kwargs.get("year"),
                server=server,
            ) or []
            item = self._select_matching_item(raw_items, season=season, mtype=mtype)

        if item:
            return item

        if media_source and media_source != "themoviedb" and media_id:
            mapping = self.resolve_tmdb_mapping(
                media_source,
                media_id,
                mtype=mtype,
            )
            if mapping and mapping.get("tmdbid"):
                target_mtype = mapping.get("mtype") or mtype
                target_season = (
                    None
                    if target_mtype == "电影"
                    else (mapping.get("season") if mapping.get("season") is not None else season)
                )
                return self._query_by_tmdbid(
                    tmdbid=int(mapping["tmdbid"]),
                    mtype=target_mtype,
                    season=target_season,
                    server=server,
                )
        return None

    async def async_exists(self, **kwargs) -> Optional[MediaServerItem]:
        """
        异步判断媒体服务器数据是否存在；支持按 server 隔离，原来源未命中时复用已知非 TMDB 到 TMDB 映射回查。
        """
        tmdbid, media_source, media_id = self._normalize_query_identity(
            kwargs.get("tmdbid"),
            kwargs.get("media_source"),
            kwargs.get("media_id"),
        )
        mtype = _normalize_item_type(kwargs.get("mtype"))
        season = _parse_non_negative_int(kwargs.get("season"))
        raw_server = kwargs.get("server")
        server = str(raw_server).strip() if raw_server is not None and str(raw_server).strip() else None
        item: Optional[MediaServerItem] = None

        if tmdbid:
            # 优先按TMDBID查
            item = await self._async_query_by_tmdbid(
                tmdbid=tmdbid, mtype=mtype, season=season, server=server
            )
        elif kwargs.get("title"):
            # 按标题、类型、年份查全部匹配行，避免多库分季时 .first() 漏报
            raw_items = await MediaServerItem.async_list_by_title(
                self._db,
                title=kwargs.get("title"),
                mtype=mtype,
                year=kwargs.get("year"),
                server=server,
            ) or []
            item = self._select_matching_item(raw_items, season=season, mtype=mtype)

        if item:
            return item

        if media_source and media_source != "themoviedb" and media_id:
            mapping = await self.async_resolve_tmdb_mapping(
                media_source,
                media_id,
                mtype=mtype,
            )
            if mapping and mapping.get("tmdbid"):
                target_mtype = mapping.get("mtype") or mtype
                target_season = (
                    None
                    if target_mtype == "电影"
                    else (mapping.get("season") if mapping.get("season") is not None else season)
                )
                return await self._async_query_by_tmdbid(
                    tmdbid=int(mapping["tmdbid"]),
                    mtype=target_mtype,
                    season=target_season,
                    server=server,
                )
        return None

    def get_item_id(self, **kwargs) -> Optional[str]:
        """
        获取媒体服务器数据ID
        """
        item = self.exists(**kwargs)
        if not item:
            return None
        return str(item.item_id)

    async def async_get_item_id(self, **kwargs) -> Optional[str]:
        """
        异步获取媒体服务器数据ID
        """
        item = await self.async_exists(**kwargs)
        if not item:
            return None
        return str(item.item_id)

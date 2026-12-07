import asyncio
from contextlib import asynccontextmanager, contextmanager
import copy
import threading
import time
from typing import Any, Dict, Tuple, List, Optional

from sqlalchemy import delete as sqlalchemy_delete, or_, select, update
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app.core.context import MediaInfo
from app.db import DbOper, async_db_update, db_update
from app.db.models.subscribe import Subscribe, _UNSET as _EPISODE_GROUP_UNSET
from app.db.models.subscribehistory import SubscribeHistory
from app.helper.torrent import normalize_filter_payload
from app.utils.media import MEDIA_SOURCE_ID_FIELDS, normalize_media_source, parse_media_key, resolve_media_identity

INTEGER_FLAG_FIELDS = (
    "best_version",
    "best_version_full",
    "search_imdbid",
    "manual_total_episode",
    "skip_library_check",
    "include_variants",
)

_ADD_SYNC_LOCKS_GUARD = threading.Lock()
_ADD_SYNC_LOCKS: Dict[Tuple[Any, ...], List[Any]] = {}
_ADD_ASYNC_LOCKS_GUARD = threading.Lock()
_ADD_ASYNC_LOCKS: Dict[Tuple[Any, ...], List[Any]] = {}


def _build_subscribe_add_lock_key(
    identity_params: dict,
    owner_username: Optional[str],
    payload_username: Optional[str],
) -> Tuple[Any, ...]:
    """按规范化媒体身份、媒体类型、季号与剧集组构造新增订阅互斥锁键。"""
    source = normalize_media_source(identity_params.get("media_source")) if identity_params.get("media_source") else None
    media_id = _normalize_optional_text(identity_params.get("media_id"))
    tmdbid = identity_params.get("tmdbid")
    doubanid = _normalize_optional_text(identity_params.get("doubanid"))
    bangumiid = identity_params.get("bangumiid")
    anilistid = identity_params.get("anilistid")

    if tmdbid is not None and not isinstance(tmdbid, bool) and str(tmdbid).strip() not in ("", "0"):
        primary_id = ("tmdb", int(tmdbid))
    elif source == "themoviedb" and media_id and media_id.lstrip("-").isdigit():
        primary_id = ("tmdb", int(media_id))
    elif doubanid and doubanid != "0":
        primary_id = ("douban", doubanid)
    elif source == "douban" and media_id:
        primary_id = ("douban", media_id)
    elif bangumiid is not None and not isinstance(bangumiid, bool) and str(bangumiid).strip() not in ("", "0"):
        primary_id = ("bangumi", int(bangumiid))
    elif source == "bangumi" and media_id and media_id.lstrip("-").isdigit():
        primary_id = ("bangumi", int(media_id))
    elif anilistid is not None and not isinstance(anilistid, bool) and str(anilistid).strip() not in ("", "0"):
        primary_id = ("anilist", int(anilistid))
    elif source == "anilist" and media_id and media_id.lstrip("-").isdigit():
        primary_id = ("anilist", int(media_id))
    elif source and media_id:
        primary_id = (source, media_id)
    else:
        primary_id = ("unknown", None)

    return (
        primary_id,
        identity_params.get("mtype"),
        identity_params.get("season"),
        identity_params.get("episode_group"),
        owner_username or payload_username or "",
    )


@contextmanager
def _acquire_sync_add_lock(lock_key: Tuple[Any, ...]):
    """获取按身份键隔离的同步互斥锁，并在无等待者时回收锁条目。"""
    with _ADD_SYNC_LOCKS_GUARD:
        entry = _ADD_SYNC_LOCKS.get(lock_key)
        if entry is None:
            entry = [threading.RLock(), 0]
            _ADD_SYNC_LOCKS[lock_key] = entry
        entry[1] += 1
        lock = entry[0]
    try:
        with lock:
            yield
    finally:
        with _ADD_SYNC_LOCKS_GUARD:
            entry[1] -= 1
            if entry[1] <= 0 and _ADD_SYNC_LOCKS.get(lock_key) is entry:
                _ADD_SYNC_LOCKS.pop(lock_key, None)


@asynccontextmanager
async def _acquire_async_add_lock(lock_key: Tuple[Any, ...]):
    """获取按事件循环与身份键隔离的异步互斥锁，并在无等待者时回收锁条目。"""
    loop_key = (id(asyncio.get_running_loop()), lock_key)
    with _ADD_ASYNC_LOCKS_GUARD:
        entry = _ADD_ASYNC_LOCKS.get(loop_key)
        if entry is None:
            entry = [asyncio.Lock(), 0]
            _ADD_ASYNC_LOCKS[loop_key] = entry
        entry[1] += 1
        lock = entry[0]
    try:
        async with lock:
            yield
    finally:
        with _ADD_ASYNC_LOCKS_GUARD:
            entry[1] -= 1
            if entry[1] <= 0 and _ADD_ASYNC_LOCKS.get(loop_key) is entry:
                _ADD_ASYNC_LOCKS.pop(loop_key, None)

def _normalize_optional_text(value: Optional[str]) -> Optional[str]:
    """将空字符串或纯空白字符串归一化为 None。"""
    if value is None:
        return None
    normalized = str(value).strip()
    return normalized or None


def _normalize_variant_type_list(value: Any) -> List[str]:
    """将订阅衍生类型白名单归一化为去重后的非空字符串列表。"""
    if value is None:
        return []
    raw_items: List[Any]
    if isinstance(value, str):
        raw_items = [part for part in value.replace("，", ",").split(",")]
    elif isinstance(value, (list, tuple, set)):
        raw_items = list(value)
    else:
        return []
    result: List[str] = []
    seen: set[str] = set()
    for item in raw_items:
        if item is None:
            continue
        cleaned = str(item).strip()
        if not cleaned:
            continue
        key = cleaned.casefold()
        if key not in seen:
            seen.add(key)
            result.append(cleaned)
    return result


def _normalize_integer_flags(payload: dict, fields: Tuple[str, ...] = INTEGER_FLAG_FIELDS) -> dict:
    """
    将历史兼容的布尔开关转换为整型值，避免 PostgreSQL 严格类型检查失败，
    并展开质量/分辨率/特效枚举短标签与归一化空白剧集组、保存路径。
    """
    normalized_payload = normalize_filter_payload(payload)
    for field in fields:
        if isinstance(normalized_payload.get(field), bool):
            normalized_payload[field] = int(normalized_payload[field])
    if "episode_group" in normalized_payload:
        normalized_payload["episode_group"] = _normalize_optional_text(
            normalized_payload["episode_group"]
        )
    if "save_path" in normalized_payload:
        normalized_payload["save_path"] = _normalize_optional_text(
            normalized_payload["save_path"]
        )
    if "include_variant_types" in normalized_payload:
        normalized_payload["include_variant_types"] = _normalize_variant_type_list(
            normalized_payload.get("include_variant_types")
        )
    if "version_rules" in normalized_payload and normalized_payload["version_rules"] is not None:
        version_rules = copy.deepcopy(normalized_payload["version_rules"])
        normalized_payload["version_rules"] = version_rules
        normalized_payload["version_mode"] = "all" if version_rules else "any"
        for rule in version_rules:
            if isinstance(rule, dict) and isinstance(rule.get("settings"), dict):
                rule_settings = normalize_filter_payload(rule["settings"])
                for field in fields:
                    if isinstance(rule_settings.get(field), bool):
                        rule_settings[field] = int(rule_settings[field])
                if "episode_group" in rule_settings:
                    rule_settings["episode_group"] = _normalize_optional_text(
                        rule_settings["episode_group"]
                    )
                if "save_path" in rule_settings:
                    rule_settings["save_path"] = _normalize_optional_text(
                        rule_settings["save_path"]
                    )
                rule["settings"] = rule_settings
    return normalized_payload

class SubscribeOper(DbOper):
    """
    订阅管理
    """

    @staticmethod
    def _prepare_add_context(mediainfo: MediaInfo, kwargs: dict) -> Tuple[Optional[str], Optional[dict], dict, dict]:
        """
        拼装订阅新增与去重所需的公共媒体身份参数和规范化落库载荷。

        :param mediainfo: 已识别的媒体信息
        :param kwargs: 调用方传入的订阅配置参数
        :return: (owner_username, result_meta, identity_params, normalized_payload)
        """
        payload = dict(kwargs)
        owner_scope = bool(payload.pop("owner_scope", False))
        result_meta = payload.pop("_result_meta", None)
        owner_username = payload.get("username") if owner_scope else None
        media_source, media_id = resolve_media_identity(
            media=mediainfo,
            source=payload.get("media_source"),
            media_id=payload.get("media_id"),
        )
        normalized_episode_group = _normalize_optional_text(
            payload.get("episode_group")
            if payload.get("episode_group") not in (None, "")
            else mediainfo.episode_group
        )
        media_type = mediainfo.type.value if getattr(mediainfo, "type", None) else None
        identity_params = {
            "tmdbid": mediainfo.tmdb_id,
            "doubanid": mediainfo.douban_id,
            "bangumiid": mediainfo.bangumi_id,
            "anilistid": mediainfo.anilist_id,
            "media_source": media_source,
            "media_id": media_id,
            "season": payload.get("season"),
            "episode_group": normalized_episode_group,
            "mtype": media_type,
        }
        resolved_name = (
            _normalize_optional_text(getattr(mediainfo, "title", None))
            or _normalize_optional_text(getattr(mediainfo, "original_title", None))
            or _normalize_optional_text(payload.get("name"))
            or ""
        )
        payload.update({
            "name": resolved_name,
            "year": mediainfo.year,
            "type": media_type,
            "tmdbid": mediainfo.tmdb_id,
            "imdbid": mediainfo.imdb_id,
            "tvdbid": mediainfo.tvdb_id,
            "doubanid": mediainfo.douban_id,
            "bangumiid": mediainfo.bangumi_id,
            "anilistid": mediainfo.anilist_id,
            "media_source": media_source,
            "media_id": media_id,
            "episode_group": normalized_episode_group,
            "poster": mediainfo.get_poster_image(),
            "backdrop": mediainfo.get_backdrop_image(),
            "vote": mediainfo.vote_average,
            "description": mediainfo.overview,
            "search_imdbid": 1 if payload.get("search_imdbid") else 0,
            "skip_library_check": 1 if payload.get("skip_library_check") else 0,
            "include_variants": 1 if payload.get("include_variants") else 0,
            "include_variant_types": _normalize_variant_type_list(
                payload.get("include_variant_types")
            ),
            "date": time.strftime("%Y-%m-%d %H:%M:%S", time.localtime()),
        })
        payload = _normalize_integer_flags(payload)
        return owner_username, result_meta, identity_params, payload

    @staticmethod
    def _is_other_user_record(record: Optional[Subscribe], current_username: Optional[str]) -> bool:
        """判断查到的订阅记录是否明确归属于其他用户，避免普通用户抢注锁死管理员新建。"""
        if not record or not current_username:
            return False
        record_username = _normalize_optional_text(getattr(record, "username", None))
        return bool(record_username and record_username != current_username)

    @staticmethod
    def _finalize_add_outcome(
        record: Subscribe,
        *,
        created: bool,
        result_meta: Optional[dict],
    ) -> Tuple[int, str]:
        """写入新增/已存在结果元信息并返回统一的 (id, message) 响应。"""
        if isinstance(result_meta, dict):
            result_meta["created"] = created
            result_meta["existed"] = not created
        return record.id, ("新增订阅成功" if created else "订阅已存在")

    def add(self, mediainfo: MediaInfo, **kwargs) -> Tuple[int, str]:
        """
        新增订阅（按规范化媒体身份加锁防止并发重复插入）
        """
        owner_username, result_meta, identity_params, payload = self._prepare_add_context(
            mediainfo, kwargs
        )
        payload_username = _normalize_optional_text(payload.get("username"))
        lock_key = _build_subscribe_add_lock_key(identity_params, owner_username, payload_username)
        with _acquire_sync_add_lock(lock_key):
            other_owner_occupied = False
            if owner_username:
                subscribe = Subscribe.exists_by_username(
                    self._db, username=owner_username, **identity_params
                )
            else:
                subscribe = Subscribe.exists(self._db, **identity_params)
                if self._is_other_user_record(subscribe, payload_username):
                    other_owner_occupied = True
                    subscribe = Subscribe.exists_by_username(
                        self._db, username=payload_username, **identity_params
                    )
            if not subscribe:
                created_subscribe = Subscribe(**payload)
                created_subscribe.create(self._db)
                if owner_username:
                    subscribe = Subscribe.exists_by_username(
                        self._db, username=owner_username, **identity_params
                    )
                elif other_owner_occupied and payload_username:
                    subscribe = Subscribe.exists_by_username(
                        self._db, username=payload_username, **identity_params
                    )
                else:
                    subscribe = Subscribe.exists(self._db, **identity_params)
                    if self._is_other_user_record(subscribe, payload_username):
                        subscribe = Subscribe.exists_by_username(
                            self._db, username=payload_username, **identity_params
                        )
                return self._finalize_add_outcome(
                    subscribe or created_subscribe,
                    created=True,
                    result_meta=result_meta,
                )
            return self._finalize_add_outcome(
                subscribe,
                created=False,
                result_meta=result_meta,
            )

    async def async_add(self, mediainfo: MediaInfo, **kwargs) -> Tuple[int, str]:
        """
        异步新增订阅（按规范化媒体身份加锁防止并发重复插入）
        """
        owner_username, result_meta, identity_params, payload = self._prepare_add_context(
            mediainfo, kwargs
        )
        payload_username = _normalize_optional_text(payload.get("username"))
        lock_key = _build_subscribe_add_lock_key(identity_params, owner_username, payload_username)
        async with _acquire_async_add_lock(lock_key):
            other_owner_occupied = False
            if owner_username:
                subscribe = await Subscribe.async_exists_by_username(
                    self._db, username=owner_username, **identity_params
                )
            else:
                subscribe = await Subscribe.async_exists(self._db, **identity_params)
                if self._is_other_user_record(subscribe, payload_username):
                    other_owner_occupied = True
                    subscribe = await Subscribe.async_exists_by_username(
                        self._db, username=payload_username, **identity_params
                    )
            if not subscribe:
                created_subscribe = Subscribe(**payload)
                await created_subscribe.async_create(self._db)
                if owner_username:
                    subscribe = await Subscribe.async_exists_by_username(
                        self._db, username=owner_username, **identity_params
                    )
                elif other_owner_occupied and payload_username:
                    subscribe = await Subscribe.async_exists_by_username(
                        self._db, username=payload_username, **identity_params
                    )
                else:
                    subscribe = await Subscribe.async_exists(self._db, **identity_params)
                    if self._is_other_user_record(subscribe, payload_username):
                        subscribe = await Subscribe.async_exists_by_username(
                            self._db, username=payload_username, **identity_params
                        )
                return self._finalize_add_outcome(
                    subscribe or created_subscribe,
                    created=True,
                    result_meta=result_meta,
                )
            return self._finalize_add_outcome(
                subscribe,
                created=False,
                result_meta=result_meta,
            )

    def exists(
            self, tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
            season: Optional[int] = None, episode_group: Optional[str] = None,
            mtype: Optional[str] = None,
    ) -> bool:
        """
        按媒体身份、类型、季号及可选剧集组判断订阅是否存在。
        """
        identity_params = {
            "tmdbid": tmdbid,
            "doubanid": doubanid,
            "bangumiid": bangumiid,
            "anilistid": anilistid,
            "media_source": media_source,
            "media_id": media_id,
            "season": season,
            "episode_group": _normalize_optional_text(episode_group),
            "mtype": mtype.value if hasattr(mtype, "value") else mtype,
        }
        return bool(Subscribe.exists(self._db, **identity_params))

    def get(self, sid: int) -> Subscribe:
        """
        获取订阅
        """
        return Subscribe.get(self._db, sid)

    async def async_get(self, sid: int) -> Subscribe:
        """
        异步获取订阅
        """
        return await Subscribe.async_get(self._db, sid)

    def get_by(
            self, type: str, season: Optional[str] = None,
            tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
            episode_group: Any = _EPISODE_GROUP_UNSET,
    ) -> Optional[Subscribe]:
        """
        根据条件查询订阅，支持可选剧集组精准隔离。
        """
        return Subscribe.get_by(
            self._db, type, season, tmdbid, doubanid, bangumiid, anilistid,
            media_source, media_id, episode_group=episode_group,
        )

    async def async_get_by(
            self, type: str, season: Optional[str] = None,
            tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
            episode_group: Any = _EPISODE_GROUP_UNSET,
    ) -> Optional[Subscribe]:
        """
        异步根据条件查询订阅，支持可选剧集组精准隔离。
        """
        return await Subscribe.async_get_by(
            self._db, type, season, tmdbid, doubanid, bangumiid, anilistid,
            media_source, media_id, episode_group=episode_group,
        )

    def list(self, state: Optional[str] = None) -> List[Subscribe]:
        """
        获取订阅列表
        """
        if state:
            return Subscribe.get_by_state(self._db, state)
        return Subscribe.list(self._db)

    async def async_list(self, state: Optional[str] = None) -> List[Subscribe]:
        """
        异步获取订阅列表
        """
        if state:
            return await Subscribe.async_get_by_state(self._db, state)
        return await Subscribe.async_list(self._db)


    def list_by_username(
        self,
        username: str,
        state: Optional[str] = None,
        mtype: Optional[str] = None,
    ) -> List[Subscribe]:
        """
        按用户名获取订阅列表。
        """
        return Subscribe.list_by_username(
            self._db, username=username, state=state, mtype=mtype
        )

    async def async_list_by_username(
        self,
        username: str,
        state: Optional[str] = None,
        mtype: Optional[str] = None,
    ) -> List[Subscribe]:
        """
        异步按用户名获取订阅列表。
        """
        if state is None and mtype is None:
            return await Subscribe.async_list_by_username(self._db, username)
        return await Subscribe.async_list_by_username(
            self._db, username, state=state, mtype=mtype
        )

    async def async_list_by_title(
        self,
        title: str,
        season: Optional[int] = None,
    ) -> List[Subscribe]:
        """
        异步按标题与可选季号查询候选订阅列表。
        """
        return list(await Subscribe.async_list_by_title(self._db, title=title, season=season))

    async def async_list_by_media_key(
        self,
        media_key: str,
        season: Optional[int] = None,
    ) -> List[Subscribe]:
        """
        异步按统一媒体键查询并去重候选订阅列表，兼容历史专用 ID 字段与自定义 mediaid。
        """
        source, media_id = parse_media_key(media_key)
        if not source or not media_id:
            return list(await Subscribe.async_list_by_mediaid(self._db, media_key))

        subscribes = list(await Subscribe.async_list_by_media_identity(
            self._db, media_source=source, media_id=media_id
        ))
        if source == "themoviedb" and media_id.isdigit():
            subscribes.extend(await Subscribe.async_get_by_tmdbid(self._db, int(media_id), season))
        elif source == "douban":
            subscribes.extend(await Subscribe.async_list_by_doubanid(self._db, media_id))
        elif source == "bangumi" and media_id.isdigit():
            subscribes.extend(await Subscribe.async_list_by_bangumiid(self._db, int(media_id)))
        elif source == "anilist" and media_id.isdigit():
            subscribes.extend(await Subscribe.async_list_by_anilistid(self._db, int(media_id)))
        elif source not in MEDIA_SOURCE_ID_FIELDS:
            subscribes.extend(await Subscribe.async_list_by_mediaid(self._db, media_key))

        return list({subscribe.id: subscribe for subscribe in subscribes}.values())

    async def async_update_record(self, subscribe: Subscribe, payload: dict) -> Subscribe:
        """
        异步归一化载荷并更新已加载的订阅记录。
        """
        normalized_payload = _normalize_integer_flags(payload)
        await subscribe.async_update(self._db, normalized_payload)
        return subscribe

    async def async_delete_records(self, subscribes: List[Subscribe]) -> None:
        """
        在同一异步会话事务中批量删除订阅对象，异常时自动回滚。
        """
        for subscribe in subscribes or []:
            await self._db.delete(subscribe)
        try:
            await self._db.commit()
        except Exception:
            await self._db.rollback()
            raise

    async def async_list_history_by_type(
        self,
        mtype: str,
        page: Optional[int] = 1,
        count: Optional[int] = 30,
        username: Optional[str] = None,
    ) -> List[SubscribeHistory]:
        """
        异步按媒体类型（及可选用户名）分页查询订阅历史。
        """
        if username:
            return list(
                await SubscribeHistory.async_list_by_type_and_username(
                    self._db, mtype=mtype, username=username, page=page, count=count
                )
            )
        return list(
            await SubscribeHistory.async_list_by_type(
                self._db, mtype=mtype, page=page, count=count
            )
        )

    async def async_get_history(self, history_id: int) -> Optional[SubscribeHistory]:
        """
        异步按主键查询订阅历史记录。
        """
        return await SubscribeHistory.async_get(self._db, history_id)

    async def async_delete_history(self, history_id: int) -> None:
        """
        异步按主键删除订阅历史记录。
        """
        await SubscribeHistory.async_delete(self._db, history_id)

    def delete(self, sid: int):
        """
        删除订阅
        """
        Subscribe.delete(self._db, rid=sid)

    async def async_delete(self, sid: int):
        """
        异步删除订阅。
        """
        await Subscribe.async_delete(self._db, rid=sid)

    async def async_update(self, sid: int, payload: dict) -> Subscribe:
        """
        异步更新订阅。
        """
        subscribe = await self.async_get(sid)
        if subscribe:
            payload = _normalize_integer_flags(payload)
            await subscribe.async_update(self._db, payload)
        return subscribe

    async def async_update_filter_groups(self, sid: int, filter_groups: list) -> Subscribe:
        """
        异步更新订阅使用的过滤规则组。
        """
        return await self.async_update(sid, {"filter_groups": filter_groups})

    def update(self, sid: int, payload: dict) -> Subscribe:
        """
        更新订阅
        """
        subscribe = self.get(sid)
        if subscribe:
            payload = _normalize_integer_flags(payload)
            subscribe.update(self._db, payload)
        return subscribe

    def list_by_tmdbid(self, tmdbid: int, season: Optional[int] = None) -> List[Subscribe]:
        """
        获取指定tmdb_id的订阅
        """
        return Subscribe.get_by_tmdbid(self._db, tmdbid=tmdbid, season=season)

    def list_by_type(self, mtype: str, days: Optional[int] = 7) -> Subscribe:
        """
        获取指定类型的订阅
        """
        return Subscribe.list_by_type(self._db, mtype=mtype, days=days)

    def add_history(self, **kwargs):
        """
        新增订阅
        """
        # 去除kwargs中 SubscribeHistory 没有的字段
        kwargs = {k: v for k, v in kwargs.items() if hasattr(SubscribeHistory, k)}
        kwargs = _normalize_integer_flags(kwargs)
        # 更新完成订阅时间
        kwargs.update({"date": time.strftime("%Y-%m-%d %H:%M:%S", time.localtime())})
        # 去掉主键
        if "id" in kwargs:
            kwargs.pop("id")
        subscribe = SubscribeHistory(**kwargs)
        subscribe.create(self._db)

    @staticmethod
    @db_update
    def _complete_in_session(db: Session, sid: int, history_payload: dict) -> bool:
        """
        在同一事务中锁定并校验订阅存在后写入完成历史并删除原订阅，防止与删除并发竞态。
        """
        bind = db.get_bind()
        if bind is not None and bind.dialect.name == "sqlite":
            db.flush()
            locked = db.execute(
                update(Subscribe)
                .where(Subscribe.id == sid, Subscribe.state.notin_(["P", "S"]))
                .values(state=Subscribe.state)
                .returning(Subscribe.id)
                .execution_options(synchronize_session=False)
            ).scalar_one_or_none()
            if locked is None:
                return False
        else:
            db.flush()
            record = db.execute(
                select(Subscribe)
                .where(Subscribe.id == sid)
                .with_for_update()
                .execution_options(populate_existing=True)
            ).scalar_one_or_none()
            if record is None or record.state in ("P", "S"):
                return False

        kwargs = {k: v for k, v in history_payload.items() if hasattr(SubscribeHistory, k)}
        kwargs = _normalize_integer_flags(kwargs)
        kwargs["date"] = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime())
        kwargs.pop("id", None)
        db.add(SubscribeHistory(**kwargs))
        db.execute(
            sqlalchemy_delete(Subscribe).where(Subscribe.id == sid)
        )
        return True

    @staticmethod
    @async_db_update
    async def _async_complete_in_session(db: AsyncSession, sid: int, history_payload: dict) -> bool:
        """
        在同一异步事务中锁定并确认订阅存在且非暂停/待定态后，写入完成历史并删除原订阅。
        """
        bind = db.get_bind() if hasattr(db, "get_bind") else None
        dialect_name = bind.dialect.name if bind is not None else ""
        active_state_cond = or_(Subscribe.state.is_(None), Subscribe.state.notin_(["P", "S"]))
        await db.flush()
        if dialect_name == "sqlite":
            locked = (
                await db.execute(
                    update(Subscribe)
                    .where(Subscribe.id == sid, active_state_cond)
                    .values(state=Subscribe.state)
                    .returning(Subscribe.id)
                    .execution_options(synchronize_session=False)
                )
            ).scalar_one_or_none()
            if locked is None:
                return False
            deleted_id = (
                await db.execute(
                    sqlalchemy_delete(Subscribe)
                    .where(Subscribe.id == sid, active_state_cond)
                    .returning(Subscribe.id)
                )
            ).scalar_one_or_none()
            if deleted_id is None:
                return False
        else:
            record = (
                await db.execute(
                    select(Subscribe)
                    .where(Subscribe.id == sid)
                    .with_for_update()
                    .execution_options(populate_existing=True)
                )
            ).scalar_one_or_none()
            if record is None or record.state in ("P", "S"):
                return False
            await db.execute(
                sqlalchemy_delete(Subscribe).where(Subscribe.id == sid)
            )

        kwargs = {k: v for k, v in history_payload.items() if hasattr(SubscribeHistory, k)}
        kwargs = _normalize_integer_flags(kwargs)
        kwargs["date"] = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime())
        kwargs.pop("id", None)
        db.add(SubscribeHistory(**kwargs))
        return True

    def complete(self, sid: int, history_payload: dict) -> bool:
        """
        原子完成订阅：锁定并确认订阅仍存在后，在同一事务内写入订阅历史并删除活动订阅。

        :param sid: 活动订阅主键
        :param history_payload: 订阅完成快照字典
        :return: 实际完成并归档返回 True；订阅已删除或已被其他流程完成时返回 False
        """
        return self._complete_in_session(self._db, sid, history_payload)

    async def async_complete(self, sid: int, history_payload: dict) -> bool:
        """
        异步原子完成订阅：确认订阅存在且允许归档后，在同一事务内写入订阅历史并删除活动订阅。

        :param sid: 活动订阅主键
        :param history_payload: 订阅完成快照字典
        :return: 实际完成并归档返回 True；订阅已删除或不可归档时返回 False
        """
        return await self._async_complete_in_session(self._db, sid, history_payload)

    def exist_history(
            self, tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
            season: Optional[int] = None, episode_group: Optional[str] = None,
            mtype: Optional[str] = None,
    ) -> bool:
        """
        按媒体身份、类型、季号及可选剧集组判断订阅历史是否存在，兼容存量无 media_source 记录。
        """
        norm_source = normalize_media_source(media_source) if media_source else None
        norm_media_id = (
            str(media_id).strip()
            if media_id is not None and str(media_id).strip() not in ("", "0")
            else None
        )
        norm_episode_group = _normalize_optional_text(episode_group)
        norm_mtype = mtype.value if hasattr(mtype, "value") else mtype
        identity_params = {
            "tmdbid": tmdbid,
            "doubanid": doubanid,
            "bangumiid": bangumiid,
            "anilistid": anilistid,
            "media_source": media_source,
            "media_id": media_id,
            "season": season,
            "episode_group": norm_episode_group,
            "mtype": norm_mtype,
        }
        if SubscribeHistory.exists(self._db, **identity_params):
            return True
        # 存量历史记录可能仅填 tmdbid/doubanid/bangumiid/anilistid 而未写 media_source/media_id
        fallback_checks = []
        eff_tmdb = tmdbid
        if eff_tmdb is None and norm_source == "themoviedb" and norm_media_id and norm_media_id.lstrip("-").isdigit():
            eff_tmdb = int(norm_media_id)
        if eff_tmdb is not None and not isinstance(eff_tmdb, bool) and str(eff_tmdb).strip() not in ("", "0"):
            fallback_checks.append({"tmdbid": int(eff_tmdb)})
        eff_douban = _normalize_optional_text(doubanid)
        if not eff_douban and norm_source == "douban" and norm_media_id:
            eff_douban = norm_media_id
        if eff_douban and eff_douban != "0":
            fallback_checks.append({"doubanid": eff_douban})
        eff_bangumi = bangumiid
        if eff_bangumi is None and norm_source == "bangumi" and norm_media_id and norm_media_id.lstrip("-").isdigit():
            eff_bangumi = int(norm_media_id)
        if eff_bangumi is not None and not isinstance(eff_bangumi, bool) and str(eff_bangumi).strip() not in ("", "0"):
            fallback_checks.append({"bangumiid": int(eff_bangumi)})
        eff_anilist = anilistid
        if eff_anilist is None and norm_source == "anilist" and norm_media_id and norm_media_id.lstrip("-").isdigit():
            eff_anilist = int(norm_media_id)
        if eff_anilist is not None and not isinstance(eff_anilist, bool) and str(eff_anilist).strip() not in ("", "0"):
            fallback_checks.append({"anilistid": int(eff_anilist)})

        if media_source and media_id:
            for check_kwargs in fallback_checks:
                hit = SubscribeHistory.exists(
                    self._db,
                    season=season,
                    episode_group=norm_episode_group,
                    mtype=norm_mtype,
                    **check_kwargs,
                )
                if hit:
                    hit_source = normalize_media_source(getattr(hit, "media_source", None)) if getattr(hit, "media_source", None) else None
                    hit_mid = _normalize_optional_text(getattr(hit, "media_id", None))
                    if norm_source and norm_media_id and hit_source == norm_source and hit_mid and hit_mid != norm_media_id:
                        continue
                    return True
        return False

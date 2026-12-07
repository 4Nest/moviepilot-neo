import pickle
import traceback
from math import ceil
from threading import RLock
from time import time
from typing import Optional

from app.core.cache import FileCache, TTLCache
from app.core.config import settings
from app.core.meta import MetaBase
from app.log import logger
from app.schemas.types import MediaType, media_type_to_agent
from app.utils.singleton import WeakSingleton

lock = RLock()
PERSISTENCE_VERSION = 1
PERSISTENCE_REGION = "recognize"
PERSISTENCE_KEY = "tmdb"
# 未识别负缓存使用独立区域与容量：负条目体积极小但数量多，与正缓存共用 LRU 时
# 一轮 RSS 刷新的大量未命中就会把有效识别结果全部挤出，导致后续反复回源。
NEGATIVE_REGION = "__tmdb_cache_empty__"
NEGATIVE_CAPACITY_FACTOR = 4


class TmdbCache(metaclass=WeakSingleton):
    """
    TMDB缓存数据
    {
        "id": '',
        "title": '',
        "year": '',
        "type": MediaType
    }
    """
    def __init__(self):
        """初始化 TMDB 识别缓存并恢复未过期的持久化数据。"""
        self.maxsize = settings.CONF.tmdb
        self.ttl = settings.CONF.meta
        self.region = "__tmdb_cache__"
        self._cache = TTLCache(region=self.region, maxsize=self.maxsize, ttl=self.ttl)
        self._negative = TTLCache(
            region=NEGATIVE_REGION,
            maxsize=self.maxsize * NEGATIVE_CAPACITY_FACTOR,
            ttl=settings.EMPTY_RESULT_CACHE_TTL,
        )
        self._expires_at: dict[str, float] = {}
        self._dirty = False
        self._has_mutations = False
        self._file_cache = None
        self._legacy_file_cache = None
        self._legacy_cache_found = False
        if not self._cache.is_redis():
            self._file_cache = FileCache(base=settings.CACHE_PATH, ttl=self.ttl)
            self._legacy_file_cache = FileCache(base=settings.TEMP_PATH.parent, ttl=self.ttl)
            self._restore()

    def _get_negative_cache(self):
        """
        返回独立于正缓存的负缓存区域实例；兼容测试中跳过 __init__ 或将 TTLCache 指向同一替身的场景。
        """
        negative = getattr(self, "_negative", None)
        if negative is None or negative is self._cache:
            return None
        return negative

    def _restore(self) -> None:
        """从统一文件缓存恢复仍在有效期内的 TMDB 识别数据。"""
        try:
            content = self._file_cache.get(PERSISTENCE_KEY, region=PERSISTENCE_REGION)
            if not content:
                content = self._legacy_file_cache.get(
                    self.region,
                    region=settings.TEMP_PATH.name,
                )
                if content:
                    self._legacy_cache_found = True
                    self._dirty = True
            if not content:
                return
            payload = pickle.loads(content)
            now = time()
            if (
                    isinstance(payload, dict)
                    and payload.get("version") == PERSISTENCE_VERSION
                    and isinstance(payload.get("items"), dict)
            ):
                items = payload["items"]
            elif isinstance(payload, dict):
                # 旧版缓存没有保存过期时间，迁移时从当前时刻重新计算一次有效期。
                items = {
                    key: {"value": value, "expires_at": now + self.ttl}
                    for key, value in payload.items()
                }
                self._dirty = True
            else:
                return

            negative_cache = self._get_negative_cache()
            for key, item in items.items():
                if not isinstance(item, dict):
                    self._dirty = True
                    continue
                value = item.get("value")
                expires_at = item.get("expires_at")
                if not isinstance(value, dict) or not isinstance(expires_at, (int, float)):
                    self._dirty = True
                    continue
                remaining_ttl = expires_at - now
                if remaining_ttl <= 0:
                    self._dirty = True
                    continue
                if not value.get("id") and negative_cache is not None:
                    # 兼容旧快照中残留的负缓存条目：迁移至独立负缓存区域，避免挤占正缓存并标记脏状态。
                    negative_ttl = min(ceil(remaining_ttl), settings.EMPTY_RESULT_CACHE_TTL)
                    if negative_ttl > 0:
                        negative_cache.set(key, {"id": 0}, ttl=negative_ttl)
                    self._dirty = True
                    continue
                self._cache.set(key, value, ttl=ceil(remaining_ttl))
                self._expires_at[key] = expires_at
        except Exception as err:
            logger.error(f"加载TMDB识别缓存失败：{str(err)} - {traceback.format_exc()}")

    def _set(self, key: str, value: dict, ttl: Optional[int] = None) -> None:
        """
        写入单条 TMDB 识别缓存并记录其独立过期时间，未指定 ttl 时使用默认有效期。

        非持久化负缓存条目（无有效 id）仅在覆盖已有正缓存条目时标记 _dirty，
        避免高频未命中触发无意义的全量 pickle 落盘。
        """
        effective_ttl = self.ttl if ttl is None else ttl
        is_redis = self._cache.is_redis()
        had_positive = False
        if not is_redis and not value.get("id"):
            previous = self._cache.get(key)
            had_positive = isinstance(previous, dict) and bool(previous.get("id"))
        self._cache.set(key, value, ttl=effective_ttl)
        if not is_redis:
            self._expires_at[key] = time() + effective_ttl
            if value.get("id") or had_positive:
                self._dirty = True
                self._has_mutations = True

    def clear(self):
        """
        清空所有TMDB缓存
        """
        with lock:
            self._cache.clear()
            negative_cache = self._get_negative_cache()
            if negative_cache is not None:
                negative_cache.clear()
            self._expires_at.clear()
            self._dirty = True
            self._has_mutations = True
            self.save(force=True)

    def list_items(self) -> list[dict]:
        """
        返回可供管理界面展示的 TMDB 识别缓存列表。
        """
        with lock:
            cache_items = []
            entries = list(self._cache.items())
            seen_keys = {key for key, _ in entries}
            negative_cache = self._get_negative_cache()
            if negative_cache is not None:
                for key, value in negative_cache.items():
                    if key not in seen_keys:
                        entries.append((key, value))
                        seen_keys.add(key)
            for key, value in entries:
                if not isinstance(value, dict):
                    continue
                raw_type = value.get("type")
                agent_type = media_type_to_agent(raw_type)
                if agent_type is None and not isinstance(raw_type, MediaType):
                    try:
                        agent_type = media_type_to_agent(MediaType(raw_type))
                    except (TypeError, ValueError):
                        agent_type = None
                cache_items.append({
                    "key": key,
                    "tmdb_id": value.get("id") or 0,
                    "title": value.get("title") or "",
                    "year": value.get("year") or "",
                    "media_type": agent_type or "unknown",
                    "poster_path": value.get("poster_path") or "",
                    "backdrop_path": value.get("backdrop_path") or "",
                })
            return sorted(cache_items, key=lambda item: item["key"])

    @staticmethod
    def __get_key(meta: MetaBase) -> str:
        """
        获取缓存KEY
        """
        return f"[{meta.type.value if meta.type else '未知'}][{settings.TMDB_LOCALE}]{meta.tmdbid or meta.name}-{meta.year}-{meta.begin_season}"

    def get(self, meta: MetaBase):
        """
        根据KEY值获取缓存值
        """
        key = self.__get_key(meta)

        with lock:
            cache_data = self._cache.get(key)
            if not cache_data and self._expires_at.pop(key, None) is not None:
                self._dirty = True
            if isinstance(cache_data, dict) and cache_data:
                return cache_data
            negative_cache = self._get_negative_cache()
            if negative_cache is not None:
                negative_data = negative_cache.get(key)
                if isinstance(negative_data, dict) and negative_data:
                    return negative_data
            return {}

    def delete(self, key: str) -> dict:
        """
        删除缓存信息
        @param key: 缓存key
        @return: 被删除的缓存内容
        """
        with lock:
            negative_cache = self._get_negative_cache()
            negative_data = None
            if negative_cache is not None:
                negative_data = negative_cache.get(key)
                if isinstance(negative_data, dict) and negative_data:
                    negative_cache.delete(key)
            redis_data = self._cache.get(key)
            if isinstance(redis_data, dict) and redis_data:
                self._cache.delete(key)
                self._expires_at.pop(key, None)
                self._dirty = True
                self._has_mutations = True
                self.save(force=True)
                return redis_data
            return negative_data if isinstance(negative_data, dict) and negative_data else {}

    def modify(self, key: str, title: str) -> dict:
        """
        修改缓存信息
        @param key: 缓存key
        @param title: 标题
        @return: 被修改后缓存内容
        """
        with lock:
            redis_data = self._cache.get(key)
            if redis_data:
                redis_data['title'] = title
                self._set(key, redis_data)
                negative_cache = self._get_negative_cache()
                if negative_cache is not None:
                    negative_cache.delete(key)
                return redis_data
            return {}

    def update(self, meta: MetaBase, info: dict) -> None:
        """
        新增或更新缓存条目
        """
        key = self.__get_key(meta)
        if info:
            # 缓存标题
            cache_title = info.get("title") \
                if info.get("media_type") == MediaType.MOVIE else info.get("name")
            # 缓存年份
            cache_year = info.get('release_date') \
                if info.get("media_type") == MediaType.MOVIE else info.get('first_air_date')
            if cache_year:
                cache_year = cache_year[:4]

            with lock:
                # 缓存数据
                cache_data = {
                    "id": info.get("id"),
                    "type": info.get("media_type"),
                    "year": cache_year,
                    "title": cache_title,
                    "poster_path": info.get("poster_path"),
                    "backdrop_path": info.get("backdrop_path")
                }
                self._set(key, cache_data)
                # 识别成功后清除同键的未命中记录，避免管理列表与读取出现矛盾
                negative_cache = self._get_negative_cache()
                if negative_cache is not None:
                    negative_cache.delete(key)

        elif info is not None:
            # None时不缓存，此时代表网络错误，允许重复请求
            with lock:
                # 负识别缓存使用独立的短 TTL（默认 2 小时，长于 RSS 刷新间隔）：
                # 负条目写入独立区域，不占用正缓存容量；同键旧的正缓存仍按原语义失效。
                negative_cache = self._get_negative_cache()
                if negative_cache is not None:
                    previous = self._cache.get(key)
                    if isinstance(previous, dict) and previous:
                        self._cache.delete(key)
                        self._expires_at.pop(key, None)
                        if previous.get("id"):
                            self._dirty = True
                            self._has_mutations = True
                    negative_cache.set(key, {"id": 0}, ttl=settings.EMPTY_RESULT_CACHE_TTL)
                else:
                    self._set(key, {"id": 0}, ttl=settings.EMPTY_RESULT_CACHE_TTL)

    def save(self, force: bool = False) -> None:
        """
        使用统一文件缓存保存未过期的 TMDB 识别数据。
        """
        if self._cache.is_redis():
            return
        with lock:
            now = time()
            cache_items = dict(self._cache.items())
            active_keys = set(cache_items)
            stale_keys = set(self._expires_at) - active_keys
            if stale_keys:
                for key in stale_keys:
                    self._expires_at.pop(key, None)
                self._dirty = True

            persisted_items = {}
            for key, value in cache_items.items():
                if not value.get("id"):
                    continue
                expires_at = self._expires_at.get(key)
                if expires_at is None:
                    expires_at = now + self.ttl
                    self._expires_at[key] = expires_at
                    self._dirty = True
                if expires_at <= now:
                    continue
                persisted_items[key] = {
                    "value": value,
                    "expires_at": expires_at,
                }

            if not force and not self._dirty:
                return

            try:
                if persisted_items:
                    payload = {
                        "version": PERSISTENCE_VERSION,
                        "items": persisted_items,
                    }
                    self._file_cache.set(
                        PERSISTENCE_KEY,
                        pickle.dumps(payload, pickle.HIGHEST_PROTOCOL),
                        region=PERSISTENCE_REGION,
                    )
                else:
                    self._file_cache.delete(PERSISTENCE_KEY, region=PERSISTENCE_REGION)
                if self._legacy_cache_found:
                    self._legacy_file_cache.delete(
                        self.region,
                        region=settings.TEMP_PATH.name,
                    )
                    self._legacy_cache_found = False
                self._dirty = False
                self._has_mutations = False
            except Exception as err:
                logger.error(f"保存TMDB识别缓存失败：{str(err)} - {traceback.format_exc()}")

    def __del__(self):
        """实例释放前保存非 Redis 缓存；仅因 _restore 发现过期条目且未发生写操作的只读实例跳过落盘。"""
        if getattr(self, "_has_mutations", False):
            self.save()

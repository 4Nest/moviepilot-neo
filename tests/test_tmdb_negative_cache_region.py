"""
验证 TMDB 未识别负缓存独立区域与 2 小时 TTL（#7758）：
- 默认 EMPTY_RESULT_CACHE_TTL 为 7200 秒（2 小时），长于 RSS 刷新间隔
- 大量未命中写入独立区域，绝不挤出正缓存 LRU
- 正/负缓存互覆盖、网络错误哨兵（None）不写入、list/delete/clear 与旧快照兼容恢复
"""

import asyncio
import pickle
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest

from app.core.config import settings
from app.modules.themoviedb import TheMovieDbModule
from app.modules.themoviedb import tmdb_cache as tmdb_cache_module
from app.modules.themoviedb.tmdb_cache import (
    NEGATIVE_CAPACITY_FACTOR,
    NEGATIVE_REGION,
    PERSISTENCE_KEY,
    PERSISTENCE_REGION,
    PERSISTENCE_VERSION,
    TmdbCache,
)
from app.schemas.types import MediaType


def _meta(
    name: str,
    mtype: MediaType = MediaType.TV,
    year: str = None,
    begin_season: int = None,
    tmdbid: int = None,
) -> SimpleNamespace:
    """构造 TMDB 缓存键所需的最小元数据对象。"""
    return SimpleNamespace(
        type=mtype,
        tmdbid=tmdbid,
        name=name,
        cn_name=name,
        en_name=None,
        year=year,
        begin_season=begin_season,
        end_season=None,
        begin_episode=None,
        end_episode=None,
    )


class _RecordingCacheStub:
    """记录写入键值与 TTL 的轻量缓存区替身。"""

    def __init__(self, region: str, maxsize: int, ttl: int):
        self.region = region
        self.maxsize = maxsize
        self.ttl = ttl
        self.data = {}
        self.ttls = {}

    @staticmethod
    def is_redis() -> bool:
        return False

    def get(self, key: str):
        return self.data.get(key)

    def set(self, key: str, value, ttl=None):
        self.data[key] = value
        self.ttls[key] = self.ttl if ttl is None else ttl

    def delete(self, key: str):
        self.data.pop(key, None)

    def clear(self):
        self.data.clear()

    def items(self):
        return list(self.data.items())


class _FileCacheStub:
    """捕获持久化读写的统一文件缓存替身。"""

    def __init__(self, content: bytes = None):
        self.content = content
        self.set_calls = []
        self.delete_calls = []

    def get(self, key: str, region: str):
        return self.content

    def set(self, key: str, value: bytes, region: str):
        self.content = value
        self.set_calls.append((key, region))

    def delete(self, key: str, region: str):
        self.content = None
        self.delete_calls.append((key, region))


@pytest.fixture
def cache():
    """初始化真实双区域内存 TmdbCache，并在用例前后彻底清空避免跨用例污染。"""
    instance = object.__new__(TmdbCache)
    instance.__init__()
    instance.save = lambda force=False: None
    instance.clear()
    yield instance
    instance.clear()


def test_empty_result_cache_ttl_defaults_to_two_hours_and_outlives_rss_interval(cache):
    """空结果负缓存默认 TTL 为 2 小时（7200 秒），长于 RSS 刷新间隔，容量为正缓存 4 倍。"""
    assert settings.EMPTY_RESULT_CACHE_TTL == 2 * 60 * 60
    assert settings.EMPTY_RESULT_CACHE_TTL > settings.SUBSCRIBE_RSS_INTERVAL * 60
    assert NEGATIVE_REGION == "__tmdb_cache_empty__"
    assert NEGATIVE_CAPACITY_FACTOR == 4
    assert cache.maxsize * NEGATIVE_CAPACITY_FACTOR >= 1024
    assert cache._negative._region == NEGATIVE_REGION


def test_many_misses_do_not_evict_recognized_results(cache):
    """写入超过正缓存容量的大量未识别条目时，正缓存有效识别结果不会被 LRU 驱逐。"""
    cache.update(
        _meta("葬送的芙莉莲"),
        {"id": 209867, "media_type": MediaType.TV, "name": "葬送的芙莉莲", "first_air_date": "2023-09-29"},
    )
    for index in range(cache.maxsize + 50):
        cache.update(_meta(f"无法识别的种子{index}"), {})

    hit = cache.get(_meta("葬送的芙莉莲"))
    assert hit["id"] == 209867
    assert hit["title"] == "葬送的芙莉莲"
    assert cache.get(_meta("无法识别的种子0")) == {"id": 0}
    assert cache.get(_meta(f"无法识别的种子{cache.maxsize + 49}")) == {"id": 0}


def test_recognized_result_replaces_same_key_miss(cache):
    """同键先未命中、后识别成功时，读取返回新正缓存，且管理列表不出现重复负条目。"""
    meta = _meta("后来识别成功")
    cache.update(meta, {})
    assert cache.get(meta) == {"id": 0}

    cache.update(meta, {"id": 77, "media_type": MediaType.TV, "name": "后来识别成功"})

    assert cache.get(meta)["id"] == 77
    matched = [item for item in cache.list_items() if "后来识别成功" in item["key"]]
    assert len(matched) == 1
    assert matched[0]["tmdb_id"] == 77


def test_miss_replaces_previous_positive_entry_and_marks_dirty(cache):
    """同键正缓存被确认无结果覆盖时，旧正缓存失效且标记脏状态，读取返回未命中。"""
    meta = _meta("旧条目已失效")
    cache.update(meta, {"id": 99, "media_type": MediaType.MOVIE, "title": "旧条目已失效"})
    cache._dirty = False
    cache._has_mutations = False

    cache.update(meta, {})

    assert cache.get(meta) == {"id": 0}
    assert cache._dirty is True
    assert cache._has_mutations is True
    matched = [item for item in cache.list_items() if "旧条目已失效" in item["key"]]
    assert len(matched) == 1
    assert matched[0]["tmdb_id"] == 0


def test_list_delete_and_clear_cover_both_regions(cache):
    """管理列表应汇总正负两区；delete 支持删除负条目（不触发文件写盘）与正条目；clear 清空双区。"""
    save_calls = []
    cache.save = lambda force=False: save_calls.append(force)

    cache.update(_meta("有效剧集"), {"id": 101, "media_type": MediaType.TV, "name": "有效剧集"})
    cache.update(_meta("待删除未命中"), {})
    cache.update(_meta("保留未命中"), {})

    items = cache.list_items()
    by_key = {item["key"]: item["tmdb_id"] for item in items}
    pos_key = next(key for key in by_key if "有效剧集" in key)
    neg_delete_key = next(key for key in by_key if "待删除未命中" in key)
    neg_keep_key = next(key for key in by_key if "保留未命中" in key)

    assert by_key[pos_key] == 101
    assert by_key[neg_delete_key] == 0
    assert by_key[neg_keep_key] == 0

    # 删除负缓存条目不触发无意义的全量文件持久化
    assert cache.delete(neg_delete_key) == {"id": 0}
    assert cache.get(_meta("待删除未命中")) == {}
    assert save_calls == []

    # 删除正缓存条目触发立即持久化
    deleted_pos = cache.delete(pos_key)
    assert deleted_pos["id"] == 101
    assert cache.get(_meta("有效剧集")) == {}
    assert save_calls == [True]

    # clear 清空正负双区并持久化
    cache.clear()
    assert cache.get(_meta("保留未命中")) == {}
    assert cache.list_items() == []
    assert save_calls == [True, True]


def test_negative_cache_uses_empty_result_ttl_and_skips_file_persistence(monkeypatch):
    """负缓存应使用 EMPTY_RESULT_CACHE_TTL 写入独立区域，且 save() 不将负条目写入本地快照。"""
    created_regions = {}

    def _build_ttl_cache(region, maxsize, ttl):
        stub = _RecordingCacheStub(region=region, maxsize=maxsize, ttl=ttl)
        created_regions[region] = stub
        return stub

    file_cache = _FileCacheStub()
    monkeypatch.setattr(tmdb_cache_module, "time", lambda: 5000)
    monkeypatch.setattr(tmdb_cache_module, "TTLCache", _build_ttl_cache)
    monkeypatch.setattr(tmdb_cache_module, "FileCache", lambda **kwargs: file_cache)

    instance = object.__new__(TmdbCache)
    instance.__init__()

    pos_meta = _meta("可持久化电影", mtype=MediaType.MOVIE)
    neg_meta = _meta("不落盘未命中", mtype=MediaType.MOVIE)

    instance.update(pos_meta, {"id": 555, "media_type": MediaType.MOVIE, "title": "可持久化电影"})
    instance.update(neg_meta, {})
    instance.update(_meta("网络异常不缓存"), None)

    pos_region = created_regions["__tmdb_cache__"]
    neg_region = created_regions[NEGATIVE_REGION]

    assert neg_region.maxsize == instance.maxsize * NEGATIVE_CAPACITY_FACTOR
    assert neg_region.ttl == settings.EMPTY_RESULT_CACHE_TTL
    assert len(pos_region.data) == 1
    assert len(neg_region.data) == 1
    neg_key = next(iter(neg_region.data))
    assert neg_region.data[neg_key] == {"id": 0}
    assert neg_region.ttls[neg_key] == settings.EMPTY_RESULT_CACHE_TTL

    instance.save()
    assert file_cache.set_calls == [(PERSISTENCE_KEY, PERSISTENCE_REGION)]
    payload = pickle.loads(file_cache.content)
    assert payload["version"] == PERSISTENCE_VERSION
    assert len(payload["items"]) == 1
    assert neg_key not in payload["items"]


def test_restore_migrates_legacy_negative_entries_into_negative_region(monkeypatch):
    """旧快照中残留的 {id: 0} 负条目恢复时应自动迁入负缓存区，不占用正缓存并钳制 TTL。"""
    created_regions = {}

    def _build_ttl_cache(region, maxsize, ttl):
        stub = _RecordingCacheStub(region=region, maxsize=maxsize, ttl=ttl)
        created_regions[region] = stub
        return stub

    legacy_payload = {
        "version": PERSISTENCE_VERSION,
        "items": {
            "pos_key": {"value": {"id": 12, "title": "正常片"}, "expires_at": 1000 + 3600},
            "neg_key": {"value": {"id": 0}, "expires_at": 1000 + 86400},
            "expired_neg": {"value": {"id": 0}, "expires_at": 900},
        },
    }
    file_cache = _FileCacheStub(pickle.dumps(legacy_payload))
    monkeypatch.setattr(tmdb_cache_module, "time", lambda: 1000)
    monkeypatch.setattr(tmdb_cache_module, "TTLCache", _build_ttl_cache)
    monkeypatch.setattr(tmdb_cache_module, "FileCache", lambda **kwargs: file_cache)

    instance = object.__new__(TmdbCache)
    instance.__init__()

    pos_region = created_regions["__tmdb_cache__"]
    neg_region = created_regions[NEGATIVE_REGION]

    assert pos_region.data == {"pos_key": {"id": 12, "title": "正常片"}}
    assert neg_region.data == {"neg_key": {"id": 0}}
    assert neg_region.ttls["neg_key"] == settings.EMPTY_RESULT_CACHE_TTL
    assert instance._dirty is True


def test_multi_name_network_error_does_not_write_negative_cache():
    """多候选名搜索时任一候选发生网络错误（None），即使后续候选返回空（{}），也不应误写负缓存。"""
    module = object.__new__(TheMovieDbModule)
    module.cache = Mock()
    module.cache.get.return_value = {}
    module.tmdb = Mock()
    module._prepare_search_names = Mock(return_value=["中文名", "English Name"])
    module._search_by_name = Mock(side_effect=[None, {}])

    meta = _meta("中文名", mtype=MediaType.MOVIE)
    assert module.recognize_media(meta=meta) is None
    module.cache.update.assert_called_once_with(meta, None)

    module.cache.update.reset_mock()
    module._async_search_by_name = AsyncMock(side_effect=[None, {}])
    assert asyncio.run(module.async_recognize_media(meta=meta)) is None
    module.cache.update.assert_called_once_with(meta, None)

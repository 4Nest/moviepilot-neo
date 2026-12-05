"""Wave 2B 多源媒体识别、元数据聚合、二级分类与发现推荐回归测试。"""

import asyncio
import gc
import inspect
from pathlib import Path
import time
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from app import schemas
from app.schemas.types import ScrapingTarget
from app.api.endpoints import anilist as anilist_ep
from app.api.endpoints import bangumi as bangumi_ep
from app.api.endpoints import discover as discover_ep
from app.api.endpoints import douban as douban_ep
from app.api.endpoints import media as media_ep
from app.api.endpoints import recommend as recommend_ep
from app.api.endpoints import tmdb as tmdb_ep
from app.chain import ChainBase
from app.chain.media import MediaChain
from app.chain.recommend import RecommendChain
from app.chain.tmdb import TmdbChain
from app.chain.tvdb import TvdbChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.core.meta.words import WordsMatcher
from app.core.metainfo import MetaInfo, MetaInfoPath
from app.helper.discover_helper import parse_discover_title_and_season, resolve_external_media
from app.helper.message import TemplateContextBuilder
from app.modules.anilist import AniListModule
from app.modules.anilist.anilist import AniListApi
from app.modules.bangumi import BangumiModule
from app.modules.bangumi.bangumi import BangumiApi
from app.modules.douban import DoubanModule
from app.modules.douban.apiv2 import DoubanApi
from app.modules.themoviedb import TheMovieDbModule
from app.modules.themoviedb.category import CategoryHelper
from app.modules.themoviedb.scraper import TmdbScraper
from app.modules.themoviedb.tmdbapi import TmdbApi
from app.modules.themoviedb.tmdbv3api.exceptions import TMDbException
from app.modules.themoviedb.tmdbv3api.objs.discover import Discover
from app.modules.themoviedb.tmdbv3api.objs.find import Find
from app.modules.themoviedb.tmdbv3api.objs.search import Search
from app.modules.themoviedb.tmdbv3api.tmdb import TMDb
from app.modules.thetvdb import TheTvDbModule
from app.modules.thetvdb.tvdb_v4_official import TVDBHttpError
from app.schemas import APIRateLimitException
from app.schemas.types import MediaType


# ---------------------------------------------------------------------------
# #1 obtain_images 鉴源守卫与 ChainBase 透传保护
# ---------------------------------------------------------------------------


def test_p0_1_obtain_images_source_guard_blocks_cross_source_and_none_id(monkeypatch) -> None:
    """非本源或缺失源 ID 时严禁穿透调用外部图片 API。"""
    monkeypatch.setattr(settings, "RECOGNIZE_SOURCE", "themoviedb")

    douban_mod = DoubanModule()
    douban_mod.doubanapi = Mock()
    tmdb_only = MediaInfo(source="themoviedb", tmdb_id=1396, type=MediaType.TV)
    assert douban_mod.obtain_images(tmdb_only) is None
    douban_mod.doubanapi.tv_photos.assert_not_called()
    douban_mod.doubanapi.movie_photos.assert_not_called()

    monkeypatch.setattr(settings, "RECOGNIZE_SOURCE", "douban")
    tmdb_mod = TheMovieDbModule()
    tmdb_mod.tmdb = Mock()
    douban_only = MediaInfo(source="douban", douban_id="3541415", type=MediaType.TV)
    assert tmdb_mod.obtain_images(douban_only) is None
    tmdb_mod.tmdb.get_tv_images.assert_not_called()
    tmdb_mod.tmdb.get_movie_images.assert_not_called()

    # 同源但缺少目标 ID 也不应携带 None 穿透请求
    monkeypatch.setattr(settings, "RECOGNIZE_SOURCE", "themoviedb")
    no_id_tmdb = MediaInfo(source="themoviedb", tmdb_id=None, type=MediaType.TV)
    assert tmdb_mod.obtain_images(no_id_tmdb) is None
    tmdb_mod.tmdb.get_tv_images.assert_not_called()


def test_p0_1_chain_execute_system_modules_preserves_result_on_none_skip() -> None:
    """下游模块因非本源跳过返回 None 时，ChainBase 不应清空上游已返回的 MediaInfo。"""
    media = MediaInfo(source="themoviedb", tmdb_id=1396, type=MediaType.TV)

    class _FirstMod:
        @staticmethod
        def get_priority():
            return 1

        @staticmethod
        def get_name():
            return "First"

        @staticmethod
        def obtain_images(mediainfo: MediaInfo):
            mediainfo.poster_path = "https://img.example/p.jpg"
            return mediainfo

        @staticmethod
        async def async_obtain_images(mediainfo: MediaInfo):
            mediainfo.backdrop_path = "https://img.example/b.jpg"
            return mediainfo

    class _SkipMod:
        @staticmethod
        def get_priority():
            return 2

        @staticmethod
        def get_name():
            return "Skip"

        @staticmethod
        def obtain_images(mediainfo: MediaInfo):
            _ = mediainfo
            return None

        @staticmethod
        async def async_obtain_images(mediainfo: MediaInfo):
            _ = mediainfo
            return None

    chain = object.__new__(ChainBase)
    chain.pluginmanager = SimpleNamespace(get_plugin_modules=lambda: {})
    chain.modulemanager = SimpleNamespace(
        get_running_modules=lambda _method: [_FirstMod(), _SkipMod()]
    )

    sync_res = chain.run_module("obtain_images", mediainfo=media)
    assert sync_res is media
    assert sync_res.poster_path == "https://img.example/p.jpg"

    async_res = asyncio.run(chain.async_run_module("async_obtain_images", mediainfo=media))
    assert async_res is media
    assert async_res.backdrop_path == "https://img.example/b.jpg"


# ---------------------------------------------------------------------------
# #2 _extract_recognize_params 跨源 media_id 隔离
# ---------------------------------------------------------------------------


def test_p0_2_extract_recognize_params_clears_cross_source_meta_id() -> None:
    """显式切换异源且未传 mediaid 时，不得把 meta 的 TMDB ID 当作豆瓣 ID 错查。"""
    meta = MetaInfo("Breaking Bad {[tmdbid=1396;type=tv]} S01E01.mkv")
    res = ChainBase._extract_recognize_params(
        meta=meta,
        mtype=None,
        source="douban",
        mediaid=None,
        tmdbid=None,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        episode_group=None,
    )
    _, source, req_mediaid, tmdbid, doubanid, bangumiid, anilistid, _ = res
    assert source == "douban"
    assert req_mediaid is None
    assert tmdbid is None
    assert doubanid is None
    assert bangumiid is None
    assert anilistid is None

    # 同源时应正常继承 meta.tmdbid
    same_res = ChainBase._extract_recognize_params(
        meta=meta,
        mtype=None,
        source="themoviedb",
        mediaid=None,
        tmdbid=None,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        episode_group=None,
    )
    assert same_res[1] == "themoviedb"
    assert same_res[3] == 1396


# ---------------------------------------------------------------------------
# #3 TMDB 客户端限流反向休眠 / reset=None / 无限递归 / 毒缓存
# ---------------------------------------------------------------------------


def test_p0_3_tmdb_rate_limit_no_negative_sleep_none_reset_or_poison_cache() -> None:
    """TMDB 限流不反向休眠、reset=None 不崩溃、429/错误响应不入缓存且重试有界。"""
    tmdb = TMDb()
    tmdb.api_key = "test-key"

    # 1. reset 已过期：不得 abs(-3600) 睡 1 小时
    tmdb._remaining = 0
    tmdb._reset = int(time.time()) - 3600
    assert tmdb._handle_rate_limit() == 0

    # 2. reset=None：不得抛 TypeError
    tmdb._remaining = 0
    tmdb._reset = None
    sleep_val = tmdb._handle_rate_limit()
    assert 0 <= sleep_val <= 30

    # 3. 超长 reset 截断上限
    tmdb._remaining = 0
    tmdb._reset = int(time.time()) + 9999
    assert tmdb._handle_rate_limit() == 30

    # 4. 429 与错误 JSON 均在 _snapshot_response 拦截（绝不写入 @cached 缓存）
    class _Resp:
        def __init__(self, status_code, payload, headers=None):
            self.status_code = status_code
            self._payload = payload
            self.headers = headers or {}
            self.text = ""

        def json(self):
            return self._payload

    with pytest.raises(TMDbException):
        TMDb._snapshot_response(_Resp(429, {"status_message": "rate limit", "success": False}))
    with pytest.raises(TMDbException, match="请求失败"):
        # 缺少 status_message 键也不得抛 KeyError
        TMDb._snapshot_response(_Resp(200, {"success": False}))
    with pytest.raises(TMDbException, match="HTTP状态码：500"):
        TMDb._snapshot_response(_Resp(500, {"detail": "internal"}))

    # 5. 持续限流时有界重试终止，不触发 RecursionError
    calls = {"n": 0}
    future_reset = str(int(time.time()) + 5)

    def _always_limited(*_args, **_kwargs):
        calls["n"] += 1
        return {
            TMDb._RESPONSE_SNAPSHOT_MARKER: True,
            "headers": {"x-ratelimit-remaining": "0", "x-ratelimit-reset": future_reset},
            "json": {"results": []},
        }

    tmdb.request = _always_limited
    with patch("app.modules.themoviedb.tmdbv3api.tmdb.time.sleep") as mock_sleep:
        with pytest.raises(TMDbException, match="重试次数已达上限"):
            tmdb._request_obj("/movie/popular")
    assert calls["n"] == TMDb._MAX_RATE_LIMIT_RETRIES + 1
    assert mock_sleep.call_count == TMDb._MAX_RATE_LIMIT_RETRIES


# ---------------------------------------------------------------------------
# #4 RecommendChain 预热缓存键对齐 + Discover 缓存容量
# ---------------------------------------------------------------------------


def test_p0_4_recommend_sync_warmup_hits_async_api_and_discover_cache_capacity() -> None:
    """RecommendChain 同步预热缓存能被异步 API 命中；Discover 翻页不再因 maxsize=1 抖动。"""
    rc = RecommendChain()
    rc.clear_cache()

    sync_calls = {"n": 0}
    async_calls = {"n": 0}
    sample_media = MediaInfo(source="themoviedb", tmdb_id=42, title="Inception", type=MediaType.MOVIE)

    def _fake_tmdb_discover(**_kwargs):
        sync_calls["n"] += 1
        return [sample_media]

    async def _fake_async_run_module(*_args, **_kwargs):
        async_calls["n"] += 1
        return [sample_media]

    with (
        patch("app.chain.recommend.TmdbChain.tmdb_discover", side_effect=_fake_tmdb_discover),
        patch("app.chain.recommend.TmdbChain.async_run_module", side_effect=_fake_async_run_module),
    ):
        sync_res = rc.tmdb_movies(page=1)
        async_res_default = asyncio.run(rc.async_tmdb_movies(page=1))
        async_res_raise = asyncio.run(rc.async_tmdb_movies(page=1, raise_exception=True))

    assert len(sync_res) == 1
    assert async_res_default == sync_res
    assert async_res_raise == sync_res
    assert sync_calls["n"] == 1
    assert async_calls["n"] == 0

    # Discover 翻页缓存 p1 -> p2 -> p1 只发起 2 次上游请求
    disc = Discover()
    disc.discover_movies.cache_clear()
    req_calls = {"n": 0}

    def _fake_req_obj(_url, params, **_kwargs):
        req_calls["n"] += 1
        return [{"params": params}]

    disc._request_obj = _fake_req_obj
    p1 = disc.discover_movies((("page", 1),))
    _ = disc.discover_movies((("page", 2),))
    p1_again = disc.discover_movies((("page", 1),))
    assert p1_again == p1
    assert req_calls["n"] == 2


# ---------------------------------------------------------------------------
# #5 TmdbChain.get_random_wallpager 消除死循环
# ---------------------------------------------------------------------------


def test_p0_5_tmdb_random_wallpager_terminates_when_no_backdrop() -> None:
    """所有趋势条目均缺失 backdrop_path 时立即返回 None，不死循环。"""
    chain = TmdbChain()
    empty_items = [{"id": 1, "title": "A"}, {"id": 2, "backdrop_path": ""}]
    with (
        patch.object(chain, "tmdb_trending", return_value=empty_items),
        patch.object(chain, "async_tmdb_trending", new=AsyncMock(return_value=empty_items)),
    ):
        assert chain.get_random_wallpager() is None
        assert asyncio.run(chain.async_get_random_wallpager()) is None


# ---------------------------------------------------------------------------
# #7 TMDB 异步多季搜索 / 同名新剧防劫持 / search 原名过滤 / adult=False / Find(int)
# ---------------------------------------------------------------------------


def test_p1_7_tmdb_search_season_and_v3api_fixes() -> None:
    """验证 TMDB 异步多季匹配、同名新剧不劫持老剧续季、原名搜索、adult=False 与 Find(int)。"""
    api = TmdbApi()

    # 1. 老剧 S02 (names=[])：同步与异步均返回 id=100
    old_tv_summary = {"id": 100, "name": "Dark Matter", "first_air_date": "2020-01-01"}
    new_tv_summary = {"id": 200, "name": "Dark Matter", "first_air_date": "2024-05-08"}
    details_map = {
        100: {
            "id": 100,
            "name": "Dark Matter",
            "original_name": "Dark Matter",
            "first_air_date": "2020-01-01",
            "names": [],
            "seasons": [
                {"season_number": 1, "air_date": "2020-01-01"},
                {"season_number": 2, "air_date": "2024-06-01"},
            ],
        },
        200: {
            "id": 200,
            "name": "Dark Matter",
            "original_name": "Dark Matter",
            "first_air_date": "2024-05-08",
            "names": [],
            "seasons": [{"season_number": 1, "air_date": "2024-05-08"}],
        },
    }
    api.search.tv_shows = Mock(return_value=[new_tv_summary, old_tv_summary])
    api.search.async_tv_shows = AsyncMock(return_value=[new_tv_summary, old_tv_summary])
    api.get_info = Mock(side_effect=lambda mtype, tmdbid: details_map[tmdbid])
    api.async_get_info = AsyncMock(side_effect=lambda mtype, tmdbid: details_map[tmdbid])

    sync_hit = api._TmdbApi__search_tv_by_season("Dark Matter", "2024", 2)
    async_hit = asyncio.run(api._TmdbApi__async_search_tv_by_season("Dark Matter", "2024", 2))
    assert sync_hit["id"] == 100
    assert async_hit["id"] == 100

    # 2. search_movies / search_tvs 大小写不敏感匹配 original_title / original_name 且容忍 None
    api.search.movies = Mock(
        return_value=[
            {"id": 1, "title": "盗梦空间", "original_title": "Inception"},
            {"id": 2, "title": None, "original_title": None},
        ]
    )
    movies = api.search_movies("inception", year="2010")
    assert [m["id"] for m in movies] == [1]

    # 3. Search.movies(adult=False) 正确拼接 include_adult=false
    search = Search()
    captured = {}

    def _capture(url, params="", **_kwargs):
        captured["url"] = url
        captured["params"] = params
        return []

    search._request_obj = _capture
    search.movies("Inception", adult=False, page=1)
    assert "include_adult=false" in captured["params"]
    assert "page=1false" not in captured["params"]

    # 4. Find.find_by_tvdb_id(int) 不抛 AttributeError
    find = Find()
    find._request_obj = _capture
    find.find_by_tvdb_id(12345)
    assert captured["url"] == "/find/12345"


# ---------------------------------------------------------------------------
# #8 & #15b 豆瓣动态时间戳 / UA / mtype=None / 限流不缓存 / 空值 / MediaInfo / 短剧翻页
# ---------------------------------------------------------------------------


def test_p1_8_douban_api_module_and_mediainfo_hardening() -> None:
    """豆瓣 52 方法无静态默认时间戳、UA 数量为 4、mtype=None 匹配剧集、限流不入缓存且容错。"""
    # 1. UA 补逗号后为 4 条且无粘连
    assert len(DoubanApi._user_agents) == 4
    assert all("AndroidPadapi-client" not in ua for ua in DoubanApi._user_agents)

    # 2. 全部公开带 ts 参数方法默认值均为 None（不再导入期静态求值）
    ts_methods = 0
    for name, fn in inspect.getmembers(DoubanApi, predicate=inspect.isfunction):
        sig = inspect.signature(fn)
        if "ts" in sig.parameters:
            ts_methods += 1
            assert sig.parameters["ts"].default is None, f"{name} 仍使用静态默认 ts"
    assert ts_methods >= 52

    # 3. _handle_response 拦截 429/限流 JSON/500/无效 JSON
    class _FakeResp:
        def __init__(self, status_code, payload=None, bad_json=False):
            self.status_code = status_code
            self._payload = payload
            self._bad_json = bad_json

        def json(self):
            if self._bad_json:
                raise ValueError("bad json")
            return self._payload

    with pytest.raises(APIRateLimitException):
        DoubanApi._handle_response(_FakeResp(429, {}))
    with pytest.raises(APIRateLimitException):
        DoubanApi._handle_response(_FakeResp(200, {"code": 112, "msg": "search_access_rate_limit"}))
    assert DoubanApi._handle_response(_FakeResp(500, {"msg": "err"})) is None
    assert DoubanApi._handle_response(_FakeResp(200, bad_json=True)) is None

    # 4. _process_search_results(mtype=None) 能匹配电视剧
    search_result = {
        "items": [
            {
                "type_name": "电视剧",
                "target": {"id": "3541415", "title": "三体", "year": "2023"},
            }
        ]
    }
    matched = DoubanModule._process_search_results(search_result, name="三体", mtype=None, year="2023")
    assert matched.get("id") == "3541415"

    # 5. tv_weekly_chinese / douban_person_credits 遇异常/空字段不崩溃
    mod = DoubanModule()
    mod.doubanapi = Mock()
    mod.doubanapi.tv_chinese_best_weekly.return_value = {"code": 999}
    mod.doubanapi.person_detail.return_value = {"id": 1}
    assert mod.tv_weekly_chinese() == []
    assert mod.douban_person_credits(1) == []

    # 6. MediaInfo(douban_info=...) 容忍综艺/rating.value=None/int year/str cover/缺 id/编号1024
    mi = MediaInfo(
        douban_info={
            "type_name": "综艺",
            "title": "测试综艺",
            "rating": {"value": None},
            "year": 2024,
            "cover": "https://img.example/cover.jpg",
        }
    )
    assert mi.douban_id is None
    assert mi.type == MediaType.TV
    assert mi.year == "2024"
    assert mi.vote_average == 0
    assert mi.poster_path == "https://img.example/cover.jpg"

    mi_sub = MediaInfo(
        douban_info={
            "id": "123",
            "title": "测试电影",
            "card_subtitle": "编号1024 / 2023 / 中国大陆",
        }
    )
    assert mi_sub.year == "2023"


def test_p1_15b_douban_discover_short_drama_pagination_never_skips_50_to_99() -> None:
    """豆瓣剧集短剧过滤翻页按 count 精确返回且不跳过 50..99 区间。"""
    mod = DoubanModule()
    mod.doubanapi = Mock()
    all_items = [
        {
            "id": str(i),
            "title": f"正剧{i}",
            "subtype": "tv",
            "card_subtitle": "2024 / 中国大陆 / 剧情 / 导演 / 主演",
            "pic": {"large": f"https://img9.doubanio.com/view/photo/l/public/p{i}.jpg"},
            "has_linewatch": True,
            "vendor_count": 1,
        }
        for i in range(150)
    ]

    def _fake_tv_recommend(start=0, count=50, **_kwargs):
        return {"items": all_items[start : start + count]}

    mod.doubanapi.tv_recommend.side_effect = _fake_tv_recommend
    p1 = mod.douban_discover(MediaType.TV, sort="R", tags="", page=1, count=30, exclude_short_drama=True)
    p2 = mod.douban_discover(MediaType.TV, sort="R", tags="", page=2, count=30, exclude_short_drama=True)
    p3 = mod.douban_discover(MediaType.TV, sort="R", tags="", page=3, count=30, exclude_short_drama=True)

    assert [m.douban_id for m in p1] == [str(i) for i in range(0, 30)]
    assert [m.douban_id for m in p2] == [str(i) for i in range(30, 60)]
    assert [m.douban_id for m in p3] == [str(i) for i in range(60, 90)]


# ---------------------------------------------------------------------------
# #9 & #11c MediaChain 跨源与辅助识别 + 大季号刮削
# ---------------------------------------------------------------------------


def test_p1_9_media_chain_year_season_and_recognize_help_isolation() -> None:
    """验证 _extract_year_from_tmdb 回退、get_doubaninfo_by_tmdbid 透传 season、recognize_help 不污染 org_meta。"""
    # 1. _extract_year_from_tmdb 缺 season 时回退 first_air_date
    tv_info = {"first_air_date": "2008-01-20", "seasons": [{"season_number": 1, "air_date": "2008-01-20"}]}
    assert MediaChain._extract_year_from_tmdb(tv_info, season=None) == "2008"

    # 2. get_doubaninfo_by_tmdbid 透传 season
    chain = object.__new__(MediaChain)
    chain.tmdb_info = Mock(return_value={"name": "Breaking Bad", "external_ids": None})
    chain.match_doubaninfo = Mock(return_value={"id": "999"})
    res = chain.get_doubaninfo_by_tmdbid(tmdbid=1396, mtype=MediaType.TV, season=2)
    assert res == {"id": "999"}
    assert chain.match_doubaninfo.call_args.kwargs["season"] == 2

    # 3. recognize_help：仅修正季号触发重识；识别失败绝不原地污染 org_meta
    org_meta = MetaBase("Show S01E05")
    org_meta.cn_name = "Show"
    org_meta.begin_season = 1
    org_meta.begin_episode = 5

    # Case A: 仅季号由 1->2 变化时必须触发 recognize_media
    chain.recognize_media = Mock(return_value=MediaInfo(title="Show S2", tmdb_id=10))
    help_season = {"name": "Show", "season": 2}
    with patch("app.chain.media.eventmanager.send_event", return_value=SimpleNamespace(event_data=help_season)):
        mi = chain.recognize_help("Show S01E05", org_meta)
    assert mi is not None
    assert chain.recognize_media.called
    assert org_meta.begin_season == 2

    # Case B: 插件返回错标题且识别失败返回 None 时，org_meta 必须保持原样
    org_meta2 = MetaBase("Show S01E05")
    org_meta2.cn_name = "Show"
    org_meta2.year = None
    org_meta2.begin_season = 1
    org_meta2.begin_episode = 5
    chain.recognize_media = Mock(return_value=None)
    bad_help = {"name": "Wrong Plugin Title", "year": "2099", "season": None, "episode": None}
    with patch("app.chain.media.eventmanager.send_event", return_value=SimpleNamespace(event_data=bad_help)):
        mi_fail = chain.recognize_help("Show S01E05", org_meta2)
    assert mi_fail is None
    assert org_meta2.name == "Show"
    assert org_meta2.year is None
    assert org_meta2.begin_season == 1
    assert org_meta2.begin_episode == 5


# ---------------------------------------------------------------------------
# #10 & #19 Bangumi / AniList / TVDB / TmdbScraper
# ---------------------------------------------------------------------------


def test_p1_10_and_p2_19_bangumi_anilist_tvdb_scraper_fixes(monkeypatch) -> None:
    """验证 Bangumi URL 编码/代理测试/相似度门限、AniList null 防护/弱引用锁/英文优先、TVDB 401/配置监听、TmdbScraper 复用与 0 集。"""
    # 1. Bangumi URL 编码
    bgm = BangumiApi(base_url="https://bgm-proxy.example/api/")
    called_paths = []
    bgm._BangumiApi__invoke = lambda path, **_kw: (called_paths.append(path), {"list": []})[1]
    bgm.search("Fate/Zero?v=1#top")
    assert called_paths == ["search/subject/Fate%2FZero%3Fv%3D1%23top"]

    # Bangumi test() 使用代理基址而非硬编码官方域名
    bgm_mod = BangumiModule()
    bgm_mod.bangumiapi = bgm
    with patch("app.modules.bangumi.RequestUtils.get_res", return_value=SimpleNamespace(status_code=200)) as mock_get:
        ok, _ = bgm_mod.test()
    assert ok is True
    assert mock_get.call_args.args[0] == "https://bgm-proxy.example/api/"

    # Bangumi _match_by_meta 标题相似度门限拒绝完全不相关的首位结果
    bgm_mod.bangumiapi = Mock()
    bgm_mod.bangumiapi.search.return_value = [{"id": 1}]
    bgm_mod.bangumiapi.detail.return_value = {"id": 1, "name": "Totally Unrelated", "name_cn": "完全无关的番", "platform": "TV"}
    m = MetaBase("葬送的芙莉莲")
    m.cn_name = "葬送的芙莉莲"
    m.type = MediaType.TV
    assert bgm_mod._match_by_meta(m) is None

    # 2. AniList GraphQL null 防护 & WeakKeyDictionary 锁 & 优先 en_name
    al = AniListApi()
    al._invoke = Mock(
        side_effect=[
            {"Media": None},
            {"Media": {"recommendations": {"nodes": [{"mediaRecommendation": None}]}}},
        ]
    )
    assert al.credits(1) == []
    assert al.recommendations(1) == []

    mi_al = MediaInfo(anilist_info={"id": 1, "title": {"romaji": "Test"}, "startDate": None, "studios": None})
    assert mi_al.anilist_id == 1
    assert mi_al.production_companies == []

    # WeakKeyDictionary 不强引用已销毁事件循环
    loop = asyncio.new_event_loop()
    try:
        async def _touch_lock():
            return AniListApi._get_async_lock()

        loop.run_until_complete(_touch_lock())
    finally:
        loop.close()
    del loop
    gc.collect()
    assert all(not lp.is_closed() for lp in list(AniListApi._translations_async_locks.keys()))

    al_mod = AniListModule()
    al_mod.anilist_api = Mock()
    al_mod.anilist_api.search.return_value = [{"id": 154587, "format": "TV", "title": {"romaji": "Frieren"}}]
    bilingual_meta = MetaBase("葬送的芙莉莲 Frieren")
    bilingual_meta.cn_name = "葬送的芙莉莲"
    bilingual_meta.en_name = "Frieren"
    bilingual_meta.type = MediaType.TV
    assert al_mod._match_by_meta(bilingual_meta)["id"] == 154587
    al_mod.anilist_api.search.assert_called_once_with("Frieren")

    # 3. TVDB 空返回不崩溃 + CONFIG_WATCH + 401 状态码重登
    tvdb_chain = object.__new__(TvdbChain)
    tvdb_chain.run_module = Mock(side_effect=[None, [{"name": "NoId"}], [{"tvdb_id": "81189"}]])
    assert tvdb_chain.get_tvdbid_by_name("A") == []
    assert tvdb_chain.get_tvdbid_by_name("B") == []
    assert tvdb_chain.get_tvdbid_by_name("C") == [81189]

    assert "TVDB_V4_API_KEY" in TheTvDbModule.CONFIG_WATCH
    tvdb_mod = TheTvDbModule()
    first_client = Mock()
    first_client.get_series.side_effect = TVDBHttpError("Token expired", status_code=401)
    second_client = Mock()
    second_client.get_series.return_value = {"id": 81189}
    tvdb_mod.tvdb = first_client

    def _reinit(is_retry=False):
        if is_retry:
            tvdb_mod.tvdb = second_client

    tvdb_mod._ensure_tvdb_session = Mock(side_effect=_reinit)
    assert tvdb_mod._handle_tvdb_call("get_series", 81189) == {"id": 81189}
    assert tvdb_mod._ensure_tvdb_session.call_args_list[-1].kwargs == {"is_retry": True}

    # 4. TmdbScraper 复用 original_tmdb、episode=0 不被吞、不误用 meta.begin_episode、季图支持 episode_group
    monkeypatch.setattr(settings, "TMDB_SCRAP_ORIGINAL_IMAGE", True)
    monkeypatch.setattr(settings, "TMDB_LOCALE", "zh-CN")
    scraper = TmdbScraper()
    mi_ja = MediaInfo(source="themoviedb", tmdb_id=1, type=MediaType.TV, original_language="ja", episode_group="g1")
    with patch("app.modules.themoviedb.scraper.TmdbApi") as mock_api_cls:
        mock_api_cls.return_value = Mock()
        c1 = scraper.original_tmdb(mi_ja)
        c2 = scraper.original_tmdb(mi_ja)
    assert c1 is c2
    assert mock_api_cls.call_count == 1

    fake_tmdb = Mock()
    fake_tmdb.get_tv_group_detail.return_value = {
        "poster_path": "/g_s1.jpg",
        "episodes": [{"episode_number": 0, "name": "EP0", "still_path": "/ep0.jpg"}],
    }
    scraper._meta_tmdb = fake_tmdb
    scraper._img_tmdb_clients["ja"] = fake_tmdb
    meta_ep = MetaBase("Show S01E05")
    meta_ep.begin_episode = 5
    nfo = scraper.get_metadata_nfo(meta=meta_ep, mediainfo=mi_ja, season=1, episode=0)
    assert nfo is not None and b"EP0" in nfo
    ep0_imgs = scraper.get_metadata_img(mediainfo=mi_ja, season=1, episode=0)
    assert "episode-thumb.jpg" in ep0_imgs
    s1_imgs = scraper.get_metadata_img(mediainfo=mi_ja, season=1, episode=None)
    assert "season01-poster.jpg" in s1_imgs
    fake_tmdb.get_tv_group_detail.assert_called_with("g1", 1)


# ---------------------------------------------------------------------------
# #11 MediaInfo.set_tmdb_info 原地 pop 修复 & _fill_group_season_info
# ---------------------------------------------------------------------------


def test_p1_11_tmdb_info_no_inplace_pop_and_episode_groups_preserved() -> None:
    """复用 tmdb_dict 构造两次 MediaInfo 不丢失 episode_groups，且 _fill_group_season_info 不覆写 episode_groups。"""
    tmdb_dict = {
        "id": 100,
        "name": "Test TV",
        "media_type": MediaType.TV,
        "first_air_date": "2024-01-01",
        "seasons": [{"season_number": 1, "episode_count": None, "air_date": "2024-01-01"}],
        "episode_groups": {"results": [{"id": "g1", "name": "DVD"}, {"id": "g2", "name": "Air"}]},
    }
    mi1 = MediaInfo(tmdb_info=tmdb_dict)
    mi2 = MediaInfo(tmdb_info=tmdb_dict)
    assert len(mi1.episode_groups) == 2
    assert len(mi2.episode_groups) == 2
    assert mi1.seasons[1] == []

    # 电影 release_dates=None 不崩溃
    mi_movie = MediaInfo(
        tmdb_info={"id": 200, "title": "Movie", "media_type": MediaType.MOVIE, "release_dates": None}
    )
    assert mi_movie.release_dates == []

    # _fill_group_season_info 不覆写 episode_groups
    TheMovieDbModule._fill_group_season_info(
        mi1,
        "g1",
        [{"order": 1, "episodes": [{"episode_number": 1, "air_date": "2024-01-01"}]}],
    )
    assert mi1.episode_group == "g1"
    assert [g["id"] for g in mi1.episode_groups] == ["g1", "g2"]


# ---------------------------------------------------------------------------
# #14 CategoryHelper 二级分类规则解析边界
# ---------------------------------------------------------------------------


def test_p1_14_category_helper_edge_cases() -> None:
    """验证逗号空格、int 规则、纯排除空列表、adult=False、日期连字符、超大范围与字符串国家。"""
    # 1. 逗号空格
    cfg_space = {"华语": {"origin_country": "CN, TW, HK"}}
    assert CategoryHelper.get_category(cfg_space, {"origin_country": ["TW"]}) == "华语"

    # 2. 非字符串 YAML 规则 (int)
    cfg_int = {"动画": {"genre_ids": 16}}
    assert CategoryHelper.get_category(cfg_int, {"genre_ids": [16, 18]}) == "动画"

    # 3. 纯排除规则遇空列表/缺字段应匹配
    cfg_excl = {"非动画": {"genre_ids": "!16"}}
    assert CategoryHelper.get_category(cfg_excl, {"genre_ids": []}) == "非动画"
    assert CategoryHelper.get_category(cfg_excl, {"title": "NoGenres"}) == "非动画"
    assert CategoryHelper.get_category(cfg_excl, {"genre_ids": [16]}) == ""

    # 4. adult=False 正确匹配 adult: 'false'
    cfg_adult = {"常规": {"adult": "false"}}
    assert CategoryHelper.get_category(cfg_adult, {"adult": False}) == "常规"

    # 5. 含连字符日期不拆成范围误匹配年份，超大数字范围不 OOM
    cfg_date = {"特定日": {"release_date": "2024-01-01"}}
    assert CategoryHelper.get_category(cfg_date, {"release_date": "2024"}) == ""
    assert CategoryHelper.get_category(cfg_date, {"release_date": "2024-01-01"}) == "特定日"

    cfg_huge = {"大范围": {"genre_ids": "1-99999999"}}
    assert CategoryHelper.get_category(cfg_huge, {"genre_ids": [5]}) == ""

    # 6. production_countries 兼容纯字符串列表与字典列表
    cfg_country = {"欧美": {"production_countries": "US, GB"}}
    assert CategoryHelper.get_category(cfg_country, {"production_countries": ["US"]}) == "欧美"
    assert CategoryHelper.get_category(cfg_country, {"production_countries": [{"iso_3166_1": "GB"}]}) == "欧美"


# ---------------------------------------------------------------------------
# #15a 发现解析保留电影续集编号
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("movie_title", ["哪吒2", "流浪地球2", "战狼2", "长津湖2"])
def test_p1_15a_discover_preserves_movie_sequel_number(movie_title: str) -> None:
    """电影续集标题不得被剥离末尾数字，电视剧续季解析保持兼容。"""
    clean_title, season, main_title = parse_discover_title_and_season(
        movie_title, mtype=MediaType.MOVIE
    )
    assert clean_title == movie_title
    assert season is None
    assert main_title == movie_title

    captured_names = []

    def _fake_recognize_by_meta(meta, **_kwargs):
        captured_names.append((meta.name, meta.type, meta.begin_season))
        return MediaInfo(source="themoviedb", tmdb_id=777, title=movie_title, type=MediaType.MOVIE)

    fake_chain = SimpleNamespace(
        recognize_media=lambda **_kw: None,
        recognize_by_meta=_fake_recognize_by_meta,
    )
    resolved, eff_season = resolve_external_media(
        mediaid="tencent:movie_2",
        title=movie_title,
        mtype=MediaType.MOVIE,
        mediachain=fake_chain,
        event_mgr=SimpleNamespace(send_event=lambda *_a, **_kw: None),
    )

    assert resolved is not None
    assert eff_season is None
    assert captured_names[0][0] == movie_title
    assert captured_names[0][1] == MediaType.MOVIE
    assert captured_names[0][2] is None


# ---------------------------------------------------------------------------
# #16 HTTP API 参数校验与 response_model 容错
# ---------------------------------------------------------------------------


def test_p1_16_api_endpoints_validation_and_response_model_safety() -> None:
    """验证各媒体/发现/推荐端点非法参数返回 400/422 且空人物/保存失败不触发 500。"""
    app = FastAPI()
    app.include_router(media_ep.router, prefix="/media")
    app.include_router(bangumi_ep.router, prefix="/bangumi")
    app.include_router(anilist_ep.router, prefix="/anilist")
    app.include_router(tmdb_ep.router, prefix="/tmdb")
    app.include_router(douban_ep.router, prefix="/douban")
    app.include_router(discover_ep.router, prefix="/discover")
    app.include_router(recommend_ep.router, prefix="/recommend")
    for dep in (
        media_ep.verify_token,
        media_ep.get_current_admin,
        bangumi_ep.verify_token,
        anilist_ep.verify_token,
        tmdb_ep.verify_token,
        douban_ep.verify_token,
        discover_ep.verify_token,
        recommend_ep.verify_token,
    ):
        app.dependency_overrides[dep] = lambda: "ok"

    client = TestClient(app, raise_server_exceptions=False)

    # 1. save_category_config 失败返回 Response(success=False) 而非 None(500)
    with patch("app.api.endpoints.media.MediaChain.save_category_config", return_value=False):
        resp = client.post("/media/category/config", json={"movie": {}, "tv": {}})
    assert resp.status_code == 200
    assert resp.json()["success"] is False

    # 2. media.seasons 非数字 mediaid 返回 400
    resp_seasons = client.get("/media/seasons", params={"mediaid": "tmdb:abc"})
    assert resp_seasons.status_code == 400

    # 3. 非法 MediaType 返回 400
    resp_detail = client.get("/media/tmdb:1396", params={"type_name": "INVALID_TYPE"})
    assert resp_detail.status_code == 400

    # 4. bangumi_person / anilist_person 返回 None 不触发 500 ValidationError
    with patch("app.api.endpoints.bangumi.BangumiChain.async_person_detail", new=AsyncMock(return_value=None)):
        resp_bgm_p = client.get("/bangumi/person/1")
    assert resp_bgm_p.status_code == 200
    assert resp_bgm_p.json() is None

    with patch("app.api.endpoints.anilist.AniListChain.async_person_detail", new=AsyncMock(return_value=None)):
        resp_al_p = client.get("/anilist/person/1")
    assert resp_al_p.status_code == 200
    assert resp_al_p.json() is None

    # 5. page <= 0 在路由层被校验返回 422
    assert client.get("/recommend/bangumi_calendar", params={"page": 0}).status_code == 422
    assert client.get("/recommend/tmdb_movies", params={"page": 0}).status_code == 422
    assert client.get("/discover/tmdb_movies", params={"page": 0}).status_code == 422


def test_p1_11c_scrape_images_supports_large_season_numbers() -> None:
    """_scrape_images_generic 应正确解析年份季/大季号 season2024-poster.jpg 而非截断为 20。"""
    chain = object.__new__(MediaChain)
    saved = []
    chain.metadata_img = Mock(return_value={"season2024-poster.jpg": "https://img.example/s2024.jpg"})
    chain.scraping_policies = SimpleNamespace(
        option=lambda _t, _m: SimpleNamespace(is_skip=False, metadata=SimpleNamespace(value="poster"), policy=SimpleNamespace(value="always"))
    )
    chain._get_target_fileitems_and_paths = lambda **kw: [(kw["current_fileitem"], f"/media/Show/{kw['filename_hint']}")]
    chain._expand_with_aliases = lambda targets, _t: targets
    chain.storagechain = SimpleNamespace(get_file_item=lambda **_kw: None)
    chain._should_scrape = lambda *_a: True
    chain._download_and_save_image = lambda fileitem, path, url: saved.append((str(path), url))
    fileitem = schemas.FileItem(storage="local", type="dir", path="/media/Show/Season 2024", name="Season 2024")
    mediainfo = MediaInfo(source="themoviedb", tmdb_id=1, type=MediaType.TV, seasons={2024: [1, 2]})
    chain._scrape_images_generic(
        current_fileitem=fileitem,
        mediainfo=mediainfo,
        item_type=ScrapingTarget.SEASON,
        overwrite=True,
        season_number=2024,
    )
    assert len(saved) == 1
    assert saved[0][0].endswith("season2024-poster.jpg")


# ---------------------------------------------------------------------------
# P0-2（搜索/Rust）副标题偏移不双重叠加 + 漂移守卫
# ---------------------------------------------------------------------------


def test_search_rust_p0_2_subtitle_offset_applied_once_both_paths(monkeypatch) -> None:
    """启用与关闭 Rust 加速时，副标题集数偏移均只执行一次，绝不翻倍。"""
    words = ["第 <> 集 >> EP+10"]

    # 1. 默认（Rust 启用，若扩展可用）路径
    meta_default = MetaInfo("Show 2024 1080p WEB-DL", "某剧 第1集", custom_words=words)
    assert meta_default.begin_episode == 11
    assert "第11集" in (meta_default.subtitle or "")
    assert "第21集" not in (meta_default.subtitle or "")

    # 2. 纯 Python 路径
    monkeypatch.setattr(settings, "RUST_ACCEL", False)
    meta_py = MetaInfo("Show 2024 1080p WEB-DL", "某剧 第1集", custom_words=words)
    assert meta_py.begin_episode == 11
    assert "第11集" in (meta_py.subtitle or "")


# ---------------------------------------------------------------------------
# #6 高频片名/路径识别修复（纯 Python + 默认路径）
# ---------------------------------------------------------------------------


def test_p0_6_high_frequency_titles_audio_channel_source_ids_and_specials(monkeypatch) -> None:
    """验证小数片名 2.5、5.1 声道保集、86/91 数字片名、方括号源 ID（含 doubanid）与 Specials 目录。"""
    # 默认路径即可直接验证 5.1 声道、[doubanid=...] 与 Specials 目录
    m_audio_default = MetaInfo("Show.S01E01.5.1.1080p.WEB-DL.DDP5.1.mkv")
    assert m_audio_default.begin_season == 1
    assert m_audio_default.begin_episode == 1

    m_douban_default = MetaInfo("Show [doubanid=3541415] S01E01")
    assert m_douban_default.doubanid == "3541415"
    assert "doubanid" not in (m_douban_default.name or "").lower()

    m_specials_default = MetaInfoPath(Path("/media/Frieren (2023)/Specials/01.mkv"))
    assert m_specials_default.name == "Frieren"
    assert m_specials_default.begin_season == 0
    assert m_specials_default.begin_episode == 1

    # 纯 Python 路径全量验证全部高频难例
    monkeypatch.setattr(settings, "RUST_ACCEL", False)

    m_25 = MetaInfo("2.5 Dimensional Seduction - 01 [1080p].mkv")
    assert m_25.type == MediaType.TV
    assert "2.5" in (m_25.name or "")
    assert m_25.begin_episode == 1

    m_audio = MetaInfo("Show.S01E01.5.1.1080p.WEB-DL.DDP5.1.mkv")
    assert m_audio.begin_season == 1
    assert m_audio.begin_episode == 1

    m_86 = MetaInfo("86 - Eighty Six - 01 [1080p].mkv")
    assert "86" in (m_86.name or "")
    assert m_86.begin_episode == 1

    m_91 = MetaInfo("91 Days - 01 [1080p].mkv")
    assert "91" in (m_91.name or "")
    assert m_91.begin_episode == 1

    m_tmdb_bracket = MetaInfo("Show [tmdbid=12345] - 01 [1080p].mkv")
    assert m_tmdb_bracket.tmdbid == 12345
    assert (m_tmdb_bracket.name or "").lower() == "show"

    m_douban_dir = MetaInfoPath(Path("/media/Show [doubanid=3541415]/Season 1/S01E01.mkv"))
    assert m_douban_dir.doubanid == "3541415"
    assert (m_douban_dir.name or "").lower() == "show"


# ---------------------------------------------------------------------------
# #12 目录+文件名联合识别 & 压制者@官组红线
# ---------------------------------------------------------------------------


def test_p1_12_parent_dir_release_group_web_source_merge_and_special_file(monkeypatch) -> None:
    """父目录压制者@官组+01.mkv 还原 AnimeF@ADWeb；merge 合并 web_source/apply_words；小数/SP 不覆写剧名。"""
    p_at = Path("/downloads/Show.S01.2025.2160p.NF.WEB-DL.H265-AnimeF@ADWeb/01.mkv")
    meta_at = MetaInfoPath(p_at)
    ctx = TemplateContextBuilder().build(meta=meta_at)
    assert ctx.get("releaseGroup") == "AnimeF@ADWeb"

    monkeypatch.setattr(settings, "RUST_ACCEL", False)
    meta_at_py = MetaInfoPath(p_at)
    assert meta_at_py.web_source == "Netflix"
    assert TemplateContextBuilder().build(meta=meta_at_py).get("releaseGroup") == "AnimeF@ADWeb"

    # MetaBase.merge 补齐 web_source 与 apply_words
    base = MetaBase("01.mkv")
    parent = MetaBase("Show.2025.NF.WEB-DL")
    parent.web_source = "Netflix"
    parent.apply_words = ["W1", "W2"]
    base.apply_words = ["W2", "W3"]
    base.merge(parent)
    assert base.web_source == "Netflix"
    assert base.apply_words == ["W2", "W3", "W1"]

    # 小数集与 SP 文件不覆写父目录剧名
    m_dec = MetaInfoPath(Path("/downloads/[LoliHouse] Frieren [BDRip 1080p]/12.5.mkv"))
    assert (m_dec.name or "").lower() == "frieren"
    m_sp = MetaInfoPath(Path("/downloads/[LoliHouse] Frieren [BDRip 1080p]/SP01.mkv"))
    assert (m_sp.name or "").lower() == "frieren"


@pytest.mark.parametrize(
    "expected_group",
    [
        "Ansgwrt@ADWeb",
        "Nest@ADWeb",
        "AnimeF@ADE",
        "Fusae@ADE",
        "LINGMENG@CHDWEB",
        "sh@CHDBits",
        "AnimeS@ADWeb",
    ],
)
def test_release_group_at_prefix_redline_protected(expected_group: str) -> None:
    """红线保护：7 组压制者@官组的提取与模板 releaseGroup 还原绝对不可破坏。"""
    title = f"Test.Show.S01E01.2025.2160p.WEB-DL.H265.DDP5.1-{expected_group}.mkv"
    meta = MetaInfo(title)
    ctx = TemplateContextBuilder().build(meta=meta)
    assert ctx.get("releaseGroup") == expected_group


# ---------------------------------------------------------------------------
# #13、#17、#18 & 协同 P1-14（短片名、多集、0 季集、中文数字、MetaBase、WordsMatcher）
# ---------------------------------------------------------------------------


def test_p1_13_p2_17_p2_18_and_words_matcher_fixes(monkeypatch) -> None:
    """验证短片名动漫、单文件多集、s=0/e=0、中文数字季集、SP/BDRip/Se7en、MetaBase 与 WordsMatcher。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", False)

    # #13 短片名动漫不被字幕组劫持
    for short_title, expected in [
        ("[LoliHouse] Fate - 01 [1080p].mkv", "fate"),
        ("[LoliHouse] Lain - 01 [1080p].mkv", "lain"),
        ("[LoliHouse] Baki - 01 [1080p].mkv", "baki"),
        ("[LoliHouse] Nana [01-47] [1080p].mkv", "nana"),
        ("[LoliHouse] Show [01-12] [1080p].mkv", "show"),
    ]:
        m = MetaInfo(short_title)
        assert (m.name or "").lower() == expected

    # #13 单文件 3+ 集区间
    m_multi = MetaInfo("Show.S01E01-E03.2024.1080p.NF.WEB-DL.H265-ADWeb.mkv")
    assert m_multi.begin_episode == 1
    assert m_multi.end_episode == 3
    assert m_multi.total_episode == 3

    # #13 大括号 s=0/e=0 与区间 0 起点计数
    m_zero = MetaInfo("Show {[tmdbid=12345;type=tv;s=0;e=0]} 1080p.mkv")
    assert m_zero.begin_season == 0 and m_zero.total_season == 1
    assert m_zero.begin_episode == 0 and m_zero.total_episode == 1
    m_zero_rng = MetaInfo("Show {[tmdbid=12345;type=tv;s=0-2;e=0-5]} 1080p.mkv")
    assert m_zero_rng.total_season == 3
    assert m_zero_rng.total_episode == 6

    # #17 中文数字、平行别名季号、最终季、特典与大小写
    m_period = MetaInfo("葬送的芙莉莲", "第2期 / 第二季 第01话")
    assert m_period.begin_season == 2
    assert m_period.begin_episode == 1

    m_liang = MetaInfo("唐朝诡事录 第两季 第01集")
    assert m_liang.begin_season == 2
    assert m_liang.begin_episode == 1

    m_ling = MetaInfo("凡人修仙传 第〇一集")
    assert m_ling.begin_episode == 1

    m_final = MetaInfo("进击的巨人 最终季 第1集")
    assert m_final.type == MediaType.TV
    assert m_final.begin_episode == 1

    m_ova = MetaInfo("[LoliHouse] Show - SP01 [BDRip 1080p].mkv")
    assert "sp01" not in (m_ova.name or "").lower()

    m_se7en = MetaInfo("Se7en 1995 1080p BluRay.mkv")
    assert m_se7en.name == "Se7en"

    # #18 MetaBase 离散集判断、0 值不吞噬、空 episodes 返回 ""
    mb = MetaBase("Empty")
    assert mb.episodes == ""
    mb.set_season(0)
    mb.set_episode(0)
    assert mb.begin_season == 0
    assert mb.begin_episode == 0
    mb_disc = MetaBase("Discrete")
    mb_disc.set_episode_list([1, 3, 5])
    assert mb_disc.is_in_episode(1) is True
    assert mb_disc.is_in_episode(2) is False
    assert mb_disc.is_in_episode(3) is True

    # 协同 P1-14：WordsMatcher 副标题范围双端偏移、保护季号与排除提示、ReDoS 防护
    wm = WordsMatcher()
    _, sub1, _ = wm.prepare_with_subtitle("Show 1080p", "某剧 第01-02集", ["Show <> 1080p >> EP+12"])
    assert "第13-14集" in (sub1 or "")
    _, sub2, _ = wm.prepare_with_subtitle("Show 1080p", "某剧 E01-02", ["Show <> 1080p >> EP+12"])
    assert "E13-14" in (sub2 or "")
    _, sub3, _ = wm.prepare_with_subtitle("Show 1080p", "某番 第二期 第01话 不含第9集", ["Show <> 1080p >> EP+12"])
    assert "第二期" in (sub3 or "")
    assert "第13话" in (sub3 or "")
    assert "不含第9集" in (sub3 or "")
    # ReDoS 危险正则应被拦截不阻塞
    t0 = time.monotonic()
    res_redos, applied = wm.prepare("a" * 30 + "!", ["(a|aa)+$ => X"])
    assert (time.monotonic() - t0) < 0.2
    assert applied == []
    assert res_redos == "a" * 30 + "!"

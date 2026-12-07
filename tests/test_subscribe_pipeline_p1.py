"""Phase 2 订阅上下游链路（Torrents/Search/Download/Transfer/ChainBase/Scheduler）P1 加固离线回归测试。"""

import asyncio
import threading
import time
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

import pytest

from app import scheduler as scheduler_module
from app.chain import ChainBase
from app.chain import download as download_module
from app.chain import search as search_module
from app.chain import torrents as torrents_module
from app.chain import transfer as transfer_module
from app.chain.download import DownloadChain
from app.chain.search import SearchChain
from app.chain.torrents import TorrentsChain
from app.chain.transfer import JobManager, TransferChain
from app.core.config import settings
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper.site import SiteHealthSentinel
from app.modules.filemanager.transhandler import TransHandler
from app.modules.filter import FilterModule
from app.scheduler import Scheduler
from app.schemas import (
    DownloadHistory,
    ExistMediaInfo,
    FileItem,
    MediaServerQueryError,
    StorageQueryError,
    TransferInfo,
    TransferTask,
)
from app.schemas.types import EventType, MediaType


class _RecordingProgress:
    """记录进度启动与结束次数的测试桩。"""

    instances: list["_RecordingProgress"] = []

    def __init__(self, key):
        """初始化进度记录器。"""
        self.key = key
        self.started = 0
        self.ended = 0
        self.updates: list[dict] = []
        self.__class__.instances.append(self)

    def start(self):
        """记录进度开始。"""
        self.started += 1

    def update(self, **kwargs):
        """记录进度更新。"""
        self.updates.append(kwargs)

    def end(self, **_kwargs):
        """记录进度结束。"""
        self.ended += 1


class _MemoryCacheTorrentsChain(TorrentsChain):
    """使用内存字典模拟磁盘缓存读写的 TorrentsChain 测试替身。"""

    def __init__(self):
        """初始化内存缓存存储与记录列表。"""
        self.store: dict[str, dict] = {}
        self.requested_stypes: list[str] = []

    def load_cache(self, filename: str):
        """读取内存缓存。"""
        return self.store.get(filename)

    def save_cache(self, cache, filename: str) -> None:
        """保存内存缓存。"""
        self.store[filename] = cache

    def get_torrents(self, stype=None):
        """记录显式传入的 stype 并委派父类读取。"""
        self.requested_stypes.append(stype)
        return super().get_torrents(stype=stype)


class _DummyMeta:
    """构造最小可用的剧集元数据对象。"""

    def __init__(self, episode: int, season: int = 1, name: str = "Test Show"):
        """初始化季集基础属性。"""
        self.name = name
        self.title = f"{name} S{season:02d}E{episode:02d}"
        self.year = "2026"
        self.type = MediaType.TV
        self.begin_season = season
        self.end_season = None
        self.total_season = 1
        self.begin_episode = episode
        self.end_episode = None
        self.total_episode = 1
        self.episode_list = [episode]
        self.season_seq = str(season)
        self.season_episode = f"S{season:02d}E{episode:02d}"
        self.part = None

    @property
    def season(self) -> str:
        """返回标准季标识。"""
        return f"S{self.begin_season:02d}"

    @property
    def episode(self) -> str:
        """返回标准集标识。"""
        return f"E{self.begin_episode:02d}"

    def to_dict(self) -> dict:
        """序列化为字典供 JobManager 使用。"""
        return {
            "title": self.title,
            "name": self.name,
            "year": self.year,
            "type": self.type.value,
            "begin_season": self.begin_season,
            "end_season": self.end_season,
            "total_season": self.total_season,
            "begin_episode": self.begin_episode,
            "end_episode": self.end_episode,
            "total_episode": self.total_episode,
            "season_episode": self.season_episode,
            "episode_list": self.episode_list,
            "part": self.part,
        }


def _make_transfer_chain() -> TransferChain:
    """构造跳过后台线程初始化的 TransferChain 实例。"""
    chain = object.__new__(TransferChain)
    chain.jobview = JobManager()
    chain._media_exts = settings.RMT_MEDIAEXT
    chain._subtitle_exts = settings.RMT_SUBEXT
    chain._audio_exts = settings.RMT_AUDIOEXT
    chain._allowed_exts = chain._media_exts + chain._audio_exts + chain._subtitle_exts
    chain._success_target_files = {}
    chain._scrape_batches = {}
    chain._transient_retry_states = {}
    chain.eventmanager = MagicMock()
    chain.post_message = MagicMock()
    chain.send_transfer_message = MagicMock()
    chain.transfer_completed = MagicMock()
    chain.list_torrents = MagicMock(return_value=[SimpleNamespace(progress=100)])
    return chain


def _make_transfer_task(
    episode: int,
    *,
    season: int = 1,
    download_hash: str = "hash-1",
    downloader: str = "qbittorrent",
    mediainfo: MediaInfo = None,
) -> TransferTask:
    """构造用于整理链路测试的 TransferTask。"""
    name = f"Test.Show.S{season:02d}E{episode:02d}.mkv"
    return TransferTask(
        fileitem=FileItem(
            storage="local",
            path=f"/downloads/Test Show/{name}",
            type="file",
            name=name,
            basename=name.removesuffix(".mkv"),
            extension="mkv",
            size=1024,
        ),
        meta=_DummyMeta(episode=episode, season=season),
        mediainfo=mediainfo,
        downloader=downloader,
        download_hash=download_hash,
        transfer_type="copy",
        background=True,
        manual=False,
        preview=False,
    )


def _open_half_open_circuit(domain: str) -> None:
    """将指定站点压入熔断并拨快时钟进入半开探测窗口。"""
    SiteHealthSentinel.reset_all()
    threshold = SiteHealthSentinel.get_threshold()
    for _ in range(threshold):
        SiteHealthSentinel.record_failure(domain, "HTTP 502")
    with SiteHealthSentinel._lock:
        SiteHealthSentinel._states[SiteHealthSentinel._normalize_domain(domain)][
            "circuit_until_ts"
        ] = time.time() - 1


def test_torrents_refresh_passes_explicit_stype_keeps_newest_and_filters_empty_no_cache_key(
    monkeypatch,
):
    """refresh 显式传 stype、截断保留最新前 N 条且过滤 NO_CACHE_SITE_KEY 空串。"""
    chain = _MemoryCacheTorrentsChain()
    # 预先放入 spider 缓存，验证 rss 刷新不会串读 spider 缓存
    spider_ctx = Context(
        meta_info=MetaInfo("Spider.Only.2026"),
        media_info=MediaInfo(title="Spider Only", tmdb_id=999, type=MediaType.MOVIE),
        torrent_info=TorrentInfo(
            title="Spider.Only.2026",
            description="",
            enclosure="https://spider.example/only.torrent",
            pubdate="2026-12-01 00:00:00",
        ),
    )
    chain.store[chain._spider_file] = {"site.example": [spider_ctx]}

    monkeypatch.setattr(torrents_module.settings, "SUBSCRIBE_MODE", "spider")
    monkeypatch.setattr(torrents_module.settings, "NO_CACHE_SITE_KEY", " , ")
    monkeypatch.setattr(
        type(torrents_module.settings),
        "CONF",
        property(lambda _self: SimpleNamespace(torrents=2, refresh=10)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(
            get_indexers=lambda: [{"id": 1, "name": "示例站", "domain": "https://site.example"}]
        ),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )

    shared_media = MediaInfo(
        type=MediaType.MOVIE,
        title="示例电影",
        tmdb_id=101,
        original_language="zh",
        production_countries=[{"iso_3166_1": "CN", "name": "China"}],
        genres=[{"id": 18, "name": "剧情"}],
        spoken_languages=[{"iso_639_1": "zh", "name": "普通话"}],
        tmdb_info={"overview": "heavy-payload"},
        actors=[{"name": "Actor"}],
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=lambda _meta, **_kw: shared_media),
    )
    chain.rss = lambda domain: [
        TorrentInfo(
            title="Oldest.2026",
            description="d1",
            enclosure="https://site.example/1.torrent",
            pubdate="2026-12-01 08:00:00",
        ),
        TorrentInfo(
            title="Middle.2026",
            description="d2",
            enclosure="https://site.example/2.torrent",
            pubdate="2026-12-02 08:00:00",
        ),
        TorrentInfo(
            title="Newest.2026",
            description="d3",
            enclosure="https://site.example/3.torrent",
            pubdate="2026-12-03 08:00:00",
        ),
    ]

    result = chain.refresh(stype="rss", sites=[1])

    assert chain.requested_stypes[0] == "rss"
    cached = result["site.example"]
    assert [ctx.torrent_info.title for ctx in cached] == ["Newest.2026", "Middle.2026"]
    # 原始共享 MediaInfo 不被原地 clear，缓存副本裁剪重字段但保留 FilterModule.__match_tmdb 所需字段
    assert shared_media.tmdb_info == {"overview": "heavy-payload"}
    assert shared_media.actors == [{"name": "Actor"}]
    assert cached[0].media_info is not shared_media
    assert cached[0].media_info.tmdb_info == {}
    assert cached[0].media_info.actors == []
    assert cached[0].media_info.production_countries == [{"iso_3166_1": "CN", "name": "China"}]
    assert cached[0].media_info.genres == [{"id": 18, "name": "剧情"}]
    assert cached[0].media_info.spoken_languages == [{"iso_639_1": "zh", "name": "普通话"}]
    assert cached[0].media_info.original_language == "zh"
    assert FilterModule._FilterModule__match_tmdb(
        {"production_countries": "CN", "original_language": "zh"},
        cached[0].media_info,
    ) is True


@pytest.mark.parametrize("case", ["success", "failure_none", "missing_rss", "exception"])
def test_torrents_refresh_rss_closes_site_health_half_open_lifecycle(monkeypatch, case):
    """RSS 刷新消费 SiteHealthSentinel 半开令牌后在成功/失败/未配置/异常路径均完整释放。"""
    domain = f"rss-{case}.example.com"
    _open_half_open_circuit(domain)
    chain = _MemoryCacheTorrentsChain()

    site_cfg = {
        "id": 1,
        "name": "RSS站",
        "domain": f"https://{domain}",
        "rss": "" if case == "missing_rss" else f"https://{domain}/rss.xml",
    }
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(
            get_indexers=lambda: [site_cfg],
            get_indexer=lambda _d: site_cfg,
        ),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=lambda _meta, **_kw: None),
    )
    monkeypatch.setattr(chain, "_TorrentsChain__renew_rss_url", lambda **_kw: None)

    if case == "success":
        monkeypatch.setattr(
            chain,
            "_parse_site_rss",
            lambda _site, _url: [
                {
                    "title": "Recovered.Show.S01E01",
                    "description": "",
                    "enclosure": f"https://{domain}/1.torrent",
                }
            ],
        )
    elif case == "failure_none":
        monkeypatch.setattr(chain, "_parse_site_rss", lambda _site, _url: None)
    elif case == "exception":
        def _raise_rss(_site, _url):
            raise RuntimeError("rss network reset")

        monkeypatch.setattr(chain, "_parse_site_rss", _raise_rss)

    chain.refresh(stype="rss", sites=[1])

    state = SiteHealthSentinel._states.get(SiteHealthSentinel._normalize_domain(domain))
    if case == "success":
        assert state is None
        assert SiteHealthSentinel.is_circuit_open(domain, consume_half_open=False) == (False, None)
    elif case == "missing_rss":
        assert state is not None
        assert state["half_open_in_flight"] is False
        assert SiteHealthSentinel.is_circuit_open(domain, consume_half_open=False) == (False, None)
    else:
        assert state is not None
        assert state["half_open_in_flight"] is False
        assert state["circuit_until_ts"] is not None


def test_torrents_refresh_spider_isolates_site_error_and_deduplicates_pages(monkeypatch):
    """spider 刷新隔离单站异常不丢弃其他站缓存，并对多页重复种子同轮自去重。"""
    chain = _MemoryCacheTorrentsChain()
    sites = [
        {"id": 1, "name": "故障站", "domain": "https://bad.example"},
        {"id": 2, "name": "正常站", "domain": "https://good.example"},
    ]
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: sites),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1, 2]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    recognize_calls = []
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda meta, **_kw: recognize_calls.append(meta.org_string) or None
        ),
    )

    def _fake_browse(domain, page=0, **_kwargs):
        if domain == "bad.example":
            raise RuntimeError("spider 500")
        if page == 0:
            return [
                TorrentInfo(
                    title="Show.S01E02",
                    description="d2",
                    enclosure="https://good.example/e02.torrent",
                    pubdate="2026-12-04 10:00:00",
                ),
                TorrentInfo(
                    title="Show.S01E01",
                    description="d1",
                    enclosure="https://good.example/e01.torrent",
                    pubdate="2026-12-04 09:00:00",
                ),
            ]
        return [
            TorrentInfo(
                title="Show.S01E01",
                description="d1",
                enclosure="https://good.example/e01.torrent",
                pubdate="2026-12-04 09:00:00",
            ),
        ]

    chain.browse = _fake_browse

    result = chain.refresh(stype="spider", sites=[1, 2])

    assert "good.example" in result
    assert [ctx.torrent_info.title for ctx in result["good.example"]] == [
        "Show.S01E02",
        "Show.S01E01",
    ]
    assert len(recognize_calls) == 2


def test_torrents_update_cache_contexts_persists_fail_count_and_keeps_other_entries():
    """update_cache_contexts 并发安全合并回写失败计数，且不丢弃同缓存内其他站点或新种子。"""
    chain = _MemoryCacheTorrentsChain()
    ctx_existing = Context(
        meta_info=MetaInfo("Unknown.Show.S01E01"),
        media_info=MediaInfo(),
        torrent_info=TorrentInfo(
            title="Unknown.Show.S01E01",
            description="sub",
            enclosure="https://a.example/1.torrent",
        ),
        media_recognize_fail_count=1,
    )
    ctx_concurrent_new = Context(
        meta_info=MetaInfo("Fresh.Show.S01E02"),
        media_info=MediaInfo(title="Fresh", tmdb_id=200, type=MediaType.TV),
        torrent_info=TorrentInfo(
            title="Fresh.Show.S01E02",
            description="sub2",
            enclosure="https://a.example/2.torrent",
        ),
        candidate_recognized=True,
    )
    ctx_other_site = Context(
        meta_info=MetaInfo("Other.Show.S01E01"),
        media_info=MediaInfo(title="Other", tmdb_id=300, type=MediaType.TV),
        torrent_info=TorrentInfo(
            title="Other.Show.S01E01",
            description="sub3",
            enclosure="https://b.example/1.torrent",
        ),
    )
    chain.store[chain._rss_file] = {
        "a.example": [ctx_concurrent_new, ctx_existing],
        "b.example": [ctx_other_site],
    }

    updated = Context(
        meta_info=MetaInfo("Unknown.Show.S01E01"),
        media_info=MediaInfo(),
        torrent_info=TorrentInfo(
            title="Unknown.Show.S01E01",
            description="sub",
            enclosure="https://a.example/1.torrent",
        ),
        media_recognize_fail_count=3,
    )
    chain.update_cache_contexts(stype="rss", torrents={"a.example": [updated]})

    reloaded = chain.get_torrents(stype="rss")
    assert len(reloaded["a.example"]) == 2
    assert reloaded["a.example"][0].torrent_info.title == "Fresh.Show.S01E02"
    assert reloaded["a.example"][1].media_recognize_fail_count == 3
    assert len(reloaded["b.example"]) == 1


def test_torrents_compat_supports_zero_arg_get_torrents_override(monkeypatch):
    """兼容无参覆写 get_torrents() 的旧插件或测试替身，不因显式传 stype 抛出 TypeError，且仅在有变化时写盘。"""
    chain = object.__new__(TorrentsChain)
    saved = []
    calls = []
    monkeypatch.setattr(chain, "get_torrents", lambda: calls.append("called") or {})
    monkeypatch.setattr(chain, "save_cache", lambda cache, filename: saved.append((filename, cache)))
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: []),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: []),
    )

    assert chain.refresh(stype="rss") == {}
    assert len(calls) >= 1
    assert saved == []

    # 若缓存存在失效种子被清理，则按 stype 正确写回对应缓存文件
    stale_ctx = Context(
        torrent_info=TorrentInfo(title="Invalid.Show", enclosure="https://invalid.example/1.torrent")
    )
    monkeypatch.setattr(chain, "get_torrents", lambda: {"site.example": [stale_ctx]})
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda url: url == "https://invalid.example/1.torrent"),
    )
    assert chain.refresh(stype="rss") == {"site.example": []}
    assert saved and saved[-1] == (chain._rss_file, {"site.example": []})


def test_search_parse_result_closes_progress_on_empty_filter_and_preserves_mediainfo(
    monkeypatch,
):
    """SearchChain 过滤为空提前返回必须闭合进度，成功时不得原地 clear 调用方 MediaInfo。"""
    _RecordingProgress.instances.clear()
    monkeypatch.setattr(search_module, "ProgressHelper", _RecordingProgress)
    chain = object.__new__(SearchChain)

    media = MediaInfo(
        type=MediaType.MOVIE,
        title="Test Movie",
        original_title="Test Movie",
        year="2026",
        tmdb_id=501,
        imdb_id="tt1234567",
        names=["Test Movie"],
        original_language="en",
        production_countries=[{"iso_3166_1": "US", "name": "USA"}],
        genres=[{"id": 28, "name": "Action"}],
        spoken_languages=[{"iso_639_1": "en", "name": "English"}],
        tmdb_info={"budget": 1000},
    )
    torrent = TorrentInfo(
        site=1,
        site_name="SiteA",
        title="Test.Movie.2026.1080p.WEB-DL",
        description="",
        imdbid="tt1234567",
        enclosure="https://site.example/m1.torrent",
    )

    # 1) 过滤结果为空提前返回，ProgressKey.Search 必须闭合
    chain.filter_torrents = lambda **_kw: []
    empty_contexts = chain._SearchChain__parse_result(
        torrents=[torrent],
        mediainfo=media,
        rule_groups=["4K"],
    )
    assert empty_contexts == []
    assert _RecordingProgress.instances[-1].started == 1
    assert _RecordingProgress.instances[-1].ended == 1

    # 2) 正常匹配返回，不原地清空调用方 mediainfo 且上下文副本保留 TMDB 过滤轻量字段
    chain.filter_torrents = lambda **kw: list(kw["torrent_list"])
    contexts = chain._SearchChain__parse_result(
        torrents=[torrent],
        mediainfo=media,
        rule_groups=["1080P"],
    )
    assert len(contexts) == 1
    assert media.tmdb_info == {"budget": 1000}
    assert media.names == ["Test Movie"]
    assert contexts[0].media_info is not media
    assert contexts[0].media_info.tmdb_info == {}
    assert contexts[0].media_info.production_countries == [{"iso_3166_1": "US", "name": "USA"}]
    assert contexts[0].media_info.genres == [{"id": 28, "name": "Action"}]
    assert contexts[0].media_info.spoken_languages == [{"iso_639_1": "en", "name": "English"}]
    assert contexts[0].media_info.original_language == "en"
    assert _RecordingProgress.instances[-1].ended == 1


def test_search_process_non_tmdb_does_not_mutate_caller_mediainfo(monkeypatch):
    """非 TMDB 媒体进入 SearchChain.process/async_process 时，不得原地改写调用方 title 与 season。"""
    chain = object.__new__(SearchChain)
    chain._SearchChain__search_all_sites = lambda **_kw: []

    async def _empty_async_search(**_kw):
        return []

    chain._SearchChain__async_search_all_sites = _empty_async_search

    caller_media = MediaInfo(
        source="bangumi",
        media_id="400602",
        bangumi_id=400602,
        type=MediaType.TV,
        title="葬送的芙莉莲",
        names=["葬送的芙莉莲"],
        season=2,
    )
    assert chain.process(mediainfo=caller_media) == []
    assert caller_media.title == "葬送的芙莉莲"
    assert caller_media.season == 2

    douban_media = MediaInfo(
        source="douban",
        media_id="123456",
        douban_id="123456",
        type=MediaType.TV,
        title="某剧集 第二季",
        names=["某剧集"],
        season=None,
    )
    assert asyncio.run(chain.async_process(mediainfo=douban_media)) == []
    assert douban_media.title == "某剧集 第二季"
    assert douban_media.season is None


def test_search_all_sites_respects_timeout_and_closes_progress(monkeypatch):
    """全站并发搜索遇到卡死站点时在超时上限内安全返回已收集结果并闭合进度。"""
    _RecordingProgress.instances.clear()
    sites = [
        {"id": 1, "name": "正常站"},
        {"id": 2, "name": "卡死站"},
    ]

    async def _async_indexers():
        return sites

    monkeypatch.setattr(search_module, "ProgressHelper", _RecordingProgress)
    monkeypatch.setattr(
        search_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: sites, async_get_indexers=_async_indexers),
    )
    monkeypatch.setattr(
        search_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1, 2]),
    )
    monkeypatch.setattr(search_module.settings, "SEARCH_RESOURCE_PAGES", 1)
    monkeypatch.setattr(SearchChain, "_ALL_SITES_SEARCH_TIMEOUT", 0.08)

    release_sync = threading.Event()
    chain = object.__new__(SearchChain)
    chain.get_search_page_size = lambda site, keyword=None: 50

    def _sync_search(site, **_kw):
        if site["id"] == 2:
            release_sync.wait(timeout=2.0)
            return []
        return [TorrentInfo(site=1, site_name="正常站", title="Fast.Result.2026")]

    chain.search_torrents = _sync_search
    try:
        start = time.monotonic()
        sync_results = chain._SearchChain__search_all_sites(keyword="Fast", sites=[1, 2])
        elapsed = time.monotonic() - start
    finally:
        release_sync.set()

    assert [t.title for t in sync_results] == ["Fast.Result.2026"]
    assert elapsed < 1.0
    assert _RecordingProgress.instances[-1].ended == 1

    async def _async_search(site, **_kw):
        if site["id"] == 2:
            await asyncio.sleep(5.0)
            return []
        return [TorrentInfo(site=1, site_name="正常站", title="Async.Fast.2026")]

    chain.async_search_torrents = _async_search
    start_async = time.monotonic()
    async_results = asyncio.run(
        chain._SearchChain__async_search_all_sites(keyword="Async", sites=[1, 2])
    )
    elapsed_async = time.monotonic() - start_async

    assert [t.title for t in async_results] == ["Async.Fast.2026"]
    assert elapsed_async < 1.0
    assert _RecordingProgress.instances[-1].ended == 1


def test_chain_filter_torrents_pipeline_and_optional_kwargs():
    """filter_torrents 走链式管道杜绝结果翻倍，并兼容旧插件不接收 rejection_details。"""
    t1 = TorrentInfo(title="Keep.1080p")
    t2 = TorrentInfo(title="Drop.By.System")
    t3 = TorrentInfo(title="Drop.By.Plugin")

    system_received = []

    def legacy_plugin_filter(rule_groups, torrent_list, mediainfo=None):
        """旧插件签名不含 rejection_details，过滤掉 t3。"""
        _ = (rule_groups, mediainfo)
        return [t for t in torrent_list if t.title != "Drop.By.Plugin"]

    def noop_plugin_filter(rule_groups, torrent_list, mediainfo=None):
        """不介入过滤的插件返回 None，应保留上游结果。"""
        _ = (rule_groups, torrent_list, mediainfo)
        return None

    class _FakeFilterSystemModule:
        """模拟系统过滤模块，仅接收上游剩余种子。"""

        @staticmethod
        def get_name() -> str:
            """返回模块名。"""
            return "FakeFilter"

        @staticmethod
        def get_priority() -> int:
            """返回优先级。"""
            return 1

        @staticmethod
        def filter_torrents(rule_groups, torrent_list, mediainfo=None, rejection_details=None):
            """记录收到的种子列表并再过滤掉 t2。"""
            _ = (rule_groups, mediainfo, rejection_details)
            system_received.append([t.title for t in torrent_list])
            return [t for t in torrent_list if t.title == "Keep.1080p"]

    chain = object.__new__(ChainBase)
    chain.pluginmanager = SimpleNamespace(
        get_plugin_modules=lambda: {
            ("p1", "旧插件"): {"filter_torrents": legacy_plugin_filter},
            ("p2", "旁路插件"): {"filter_torrents": noop_plugin_filter},
        }
    )
    chain.modulemanager = SimpleNamespace(
        get_running_modules=lambda _method: [_FakeFilterSystemModule()]
    )

    sync_out = chain.filter_torrents(
        rule_groups=["G1"],
        torrent_list=[t1, t2, t3],
        mediainfo=None,
        rejection_details=[],
    )
    assert [t.title for t in sync_out] == ["Keep.1080p"]
    assert system_received == [["Keep.1080p", "Drop.By.System"]]

    async_out = asyncio.run(
        chain.async_run_module(
            "filter_torrents",
            rule_groups=["G1"],
            torrent_list=[t1, t2, t3],
            mediainfo=None,
            rejection_details=[],
        )
    )
    assert [t.title for t in async_out] == ["Keep.1080p"]
    assert system_received[-1] == ["Keep.1080p", "Drop.By.System"]


def test_chain_recognize_media_extracts_bangumi_anilist_and_protects_explicit_non_tmdb():
    """同步与异步 recognize_media 提取 meta.bangumiid/anilistid，且显式非 TMDB ID 不被 meta.tmdbid 劫持。"""
    chain = object.__new__(ChainBase)
    captured_sync: list[dict] = []
    captured_async: list[dict] = []

    def _fake_run_module(_method, **kwargs):
        captured_sync.append(kwargs)
        return MediaInfo(title="Matched", source=kwargs.get("source"), bangumi_id=kwargs.get("bangumiid"))

    async def _fake_async_run_module(_method, **kwargs):
        captured_async.append(kwargs)
        return MediaInfo(title="Matched", source=kwargs.get("source"), anilist_id=kwargs.get("anilistid"))

    chain.run_module = _fake_run_module
    chain.async_run_module = _fake_async_run_module

    # 1) meta 携带 bangumiid -> 同步提取
    bgm_meta = SimpleNamespace(bangumiid=400602, type=MediaType.TV)
    chain.recognize_media(meta=bgm_meta, cache=False)
    assert captured_sync[-1]["source"] == "bangumi"
    assert captured_sync[-1]["bangumiid"] == 400602
    assert captured_sync[-1]["mtype"] is None

    # 2) meta 携带 anilistid -> 异步提取
    ani_meta = SimpleNamespace(anilistid=154587, type=MediaType.TV)
    asyncio.run(chain.async_recognize_media(meta=ani_meta, cache=False))
    assert captured_async[-1]["source"] == "anilist"
    assert captured_async[-1]["anilistid"] == 154587
    assert captured_async[-1]["mtype"] is None

    # 3) 显式传入非 TMDB ID（bangumiid=888），即使 meta 含冲突 tmdbid=999 也不被覆盖
    conflict_meta = SimpleNamespace(tmdbid=999, type=MediaType.MOVIE)
    chain.recognize_media(meta=conflict_meta, bangumiid=888, cache=False)
    assert captured_sync[-1]["source"] == "bangumi"
    assert captured_sync[-1]["bangumiid"] == 888
    assert captured_sync[-1]["tmdbid"] is None
    assert captured_sync[-1]["mtype"] is None


def test_download_get_no_exists_info_movie_query_failure_and_tv_missing_new_season(monkeypatch):
    """电影查询失败按 raise_on_query_failure 抛出异常；剧集新季缺元数据时不误返已入库。"""
    chain = object.__new__(DownloadChain)
    monkeypatch.setattr(
        download_module,
        "MediaServerOper",
        lambda: SimpleNamespace(get_item_id=lambda **_kw: "item-1"),
    )
    monkeypatch.setattr(chain, "_get_mediaserver_names", lambda: ["Emby"])

    movie = MediaInfo(type=MediaType.MOVIE, title="Demo Movie", year="2026", tmdb_id=701)
    chain.media_exists = MagicMock(
        return_value=ExistMediaInfo(type=MediaType.MOVIE, query_failed=True)
    )

    assert chain.get_no_exists_info(MetaInfo("Demo Movie 2026"), movie) == (False, {})
    with pytest.raises(MediaServerQueryError):
        chain.get_no_exists_info(
            MetaInfo("Demo Movie 2026"),
            movie,
            raise_on_query_failure=True,
        )

    # 媒体库已有 S01，但目标订阅 S02 尚未出现在 mediainfo.seasons 或 episodes=[]
    chain.media_exists = MagicMock(
        return_value=ExistMediaInfo(type=MediaType.TV, seasons={1: [1, 2, 3]})
    )
    tv_missing_s2 = MediaInfo(
        type=MediaType.TV,
        title="New Season Show",
        year="2026",
        tmdb_id=702,
        seasons={1: [1, 2, 3]},
    )
    exists_flag, no_exists = chain.get_no_exists_info(MetaInfo("New Season Show S02"), tv_missing_s2)
    assert exists_flag is False
    assert no_exists == {}

    tv_empty_s2 = MediaInfo(
        type=MediaType.TV,
        title="New Season Show",
        year="2026",
        tmdb_id=702,
        seasons={1: [1, 2, 3], 2: []},
    )
    exists_flag_empty, no_exists_empty = chain.get_no_exists_info(
        MetaInfo("New Season Show S02"),
        tv_empty_s2,
    )
    assert exists_flag_empty is False
    assert no_exists_empty == {}


def test_transfer_preserves_username_prefers_meta_season_seq_and_handles_none_result(monkeypatch):
    """预载 mediainfo 补全 task.username、多季优先 task.meta.season_seq、transfer 返回 None 标记失败。"""
    chain = _make_transfer_chain()
    preloaded_media = MediaInfo(
        type=MediaType.TV,
        title="Multi Season Show",
        year="2026",
        tmdb_id=801,
        season=1,
        source="themoviedb",
    )
    task = _make_transfer_task(episode=3, season=2, mediainfo=preloaded_media)
    task.download_history = SimpleNamespace(username="alice")
    task.target_directory = SimpleNamespace(
        library_storage="local",
        media_category=None,
        library_category_folder=False,
    )
    assert chain.jobview.add_task(task)

    captured_season = []
    monkeypatch.setattr(
        transfer_module,
        "TransferHistoryOper",
        lambda: SimpleNamespace(get_by_type_tmdbid=lambda **_kw: None),
    )
    monkeypatch.setattr(
        transfer_module,
        "MediaChain",
        lambda: SimpleNamespace(supplement_tmdb_info=lambda media, _meta: media),
    )
    monkeypatch.setattr(
        transfer_module,
        "TmdbChain",
        lambda: SimpleNamespace(
            tmdb_episodes=lambda **kw: captured_season.append(kw["season"]) or []
        ),
    )
    monkeypatch.setattr(chain, "_select_storage_oper", lambda **_kw: None)
    chain.transfer = MagicMock(return_value=None)

    state, errmsg = chain._TransferChain__handle_transfer(task)

    assert state is False
    assert errmsg == "文件整理模块运行失败"
    assert task.username == "alice"
    assert captured_season == [2]
    # 作业已被收敛并清理，不滞留 running
    assert chain.jobview.list_jobs() == []


def test_transfer_concurrent_job_finish_and_move_cleanup_run_once(monkeypatch):
    """多线程并发完成同作业最后两文件时，完成通知与移动删种仅各触发一次。"""
    chain = _make_transfer_chain()
    media = MediaInfo(type=MediaType.TV, title="Concurrent Show", year="2026", tmdb_id=901)
    task1 = _make_transfer_task(1, download_hash="hash-concurrent", mediainfo=media)
    task2 = _make_transfer_task(2, download_hash="hash-concurrent", mediainfo=media)
    task1.transfer_type = "move"
    task2.transfer_type = "move"
    assert chain.jobview.add_task(task1)
    assert chain.jobview.add_task(task2)

    chain._can_delete_torrent = MagicMock(return_value=True)
    chain.remove_torrents = MagicMock(return_value=True)
    target_dir = FileItem(storage="local", path="/library/Concurrent Show", type="dir", name="Concurrent Show")
    info1 = TransferInfo(
        success=True,
        fileitem=task1.fileitem,
        target_diritem=target_dir,
        file_list_new=["/library/Concurrent Show/S01E01.mkv"],
        transfer_type="move",
        need_notify=True,
    )
    info2 = TransferInfo(
        success=True,
        fileitem=task2.fileitem,
        target_diritem=target_dir,
        file_list_new=["/library/Concurrent Show/S01E02.mkv"],
        transfer_type="move",
        need_notify=True,
    )

    barrier = threading.Barrier(2)
    orig_finish = chain.jobview.finish_task

    def _synchronized_finish(task):
        orig_finish(task)
        barrier.wait(timeout=5)

    chain.jobview.finish_task = _synchronized_finish

    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(add_success=lambda **_kw: SimpleNamespace(id=1)),
    ), patch(
        "app.chain.transfer.SystemConfigOper",
        return_value=SimpleNamespace(get=lambda _key: True),
    ), patch(
        "app.chain.transfer.WordsHelper.get_merged_words",
        return_value=[],
    ):
        t_a = threading.Thread(
            target=chain._TransferChain__default_callback,
            args=(task1, info1),
        )
        t_b = threading.Thread(
            target=chain._TransferChain__default_callback,
            args=(task2, info2),
        )
        t_a.start()
        t_b.start()
        t_a.join(timeout=5)
        t_b.join(timeout=5)

    assert chain.send_transfer_message.call_count == 1
    assert chain.remove_torrents.call_count == 1


def test_transfer_redo_history_without_mtype_handles_unrecognized_gracefully(tmp_path):
    """redo_transfer_history 自动重识别失败时返回友好错误，不再抛出 AttributeError。"""
    chain = _make_transfer_chain()
    src_file = tmp_path / "Unknown.File.mkv"
    src_file.write_bytes(b"data")
    history = SimpleNamespace(
        id=99,
        src=src_file.as_posix(),
        src_fileitem=None,
        dest_fileitem=None,
        downloader=None,
        download_hash=None,
        episode_group=None,
    )

    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(get=lambda _id: history),
    ), patch(
        "app.chain.transfer.MediaChain",
        return_value=SimpleNamespace(recognize_by_path=lambda *_a, **_kw: None),
    ):
        state, errmsg = chain.redo_transfer_history(99)

    assert state is False
    assert "未识别到媒体信息" in errmsg


def test_transfer_decision2_transient_retry_then_terminal_marks_completed_and_notifies(monkeypatch):
    """决策 2：瞬态错误前 3 次退避重试不打标、不发 TransferFailed，第 4 次耗尽转终态打标并发事件。"""
    chain = _make_transfer_chain()
    monkeypatch.setattr(chain, "TRANSIENT_MAX_RETRIES", 3)
    monkeypatch.setattr(chain, "TRANSIENT_RETRY_BACKOFF_BASE", 0.0)

    media = MediaInfo(type=MediaType.TV, title="Retry Show", year="2026", tmdb_id=950)
    fail_records = []
    history_oper = SimpleNamespace(
        add_fail=lambda **kw: fail_records.append(kw) or SimpleNamespace(id=len(fail_records)),
    )

    with patch("app.chain.transfer.TransferHistoryOper", return_value=history_oper), patch(
        "app.chain.transfer.MediaChain",
        return_value=SimpleNamespace(supplement_tmdb_info=lambda m, _meta: m),
    ), patch(
        "app.chain.transfer.TmdbChain",
        return_value=SimpleNamespace(tmdb_episodes=lambda **_kw: []),
    ):
        monkeypatch.setattr(chain, "_select_storage_oper", lambda **_kw: None)
        chain.transfer = MagicMock(side_effect=TimeoutError("storage timed out"))

        # 第 1~3 次瞬态异常：进入有限次退避重试，不写失败历史、不发 TransferFailed、不打已整理标签
        for attempt in range(1, 4):
            task = _make_transfer_task(1, download_hash="hash-transient", mediainfo=media)
            task.target_directory = SimpleNamespace(
                library_storage="local",
                media_category=None,
                library_category_folder=False,
            )
            assert chain.jobview.add_task(task)
            state, _errmsg = chain._TransferChain__handle_transfer(
                task,
                callback=chain._TransferChain__default_callback,
            )
            assert state is False
            assert fail_records == [], f"第 {attempt} 次瞬态重试不应写永久失败历史"
            chain.transfer_completed.assert_not_called()
            transfer_failed_events = [
                call for call in chain.eventmanager.send_event.call_args_list
                if call.args[0] == EventType.TransferFailed
            ]
            assert transfer_failed_events == []
            assert chain.jobview.list_jobs() == []

        # 第 4 次仍失败：重试耗尽，转为永久终态失败 -> 写失败历史、发 TransferFailed、打已整理标签（#6909）
        final_task = _make_transfer_task(1, download_hash="hash-transient", mediainfo=media)
        final_task.target_directory = SimpleNamespace(
            library_storage="local",
            media_category=None,
            library_category_folder=False,
        )
        assert chain.jobview.add_task(final_task)
        state, _errmsg = chain._TransferChain__handle_transfer(
            final_task,
            callback=chain._TransferChain__default_callback,
        )
        assert state is False
        assert len(fail_records) == 1
        chain.transfer_completed.assert_called_once_with(
            hashs="hash-transient",
            downloader="qbittorrent",
        )
        transfer_failed_events = [
            call for call in chain.eventmanager.send_event.call_args_list
            if call.args[0] == EventType.TransferFailed
        ]
        assert len(transfer_failed_events) == 1

    # 额外验证：处于瞬态退避冷却期内，do_transfer 跳过入队且绝不触发 #6909 误打已整理标签
    backoff_chain = _make_transfer_chain()
    monkeypatch.setattr(backoff_chain, "TRANSIENT_RETRY_BACKOFF_BASE", 300.0)
    backoff_task = _make_transfer_task(2, download_hash="hash-backoff", mediainfo=media)
    can_retry, retry_count, delay = backoff_chain._record_transient_retry(
        backoff_task,
        "Connection reset by peer",
    )
    assert can_retry is True
    assert retry_count == 1
    assert delay == 300.0
    backoff_chain._TransferChain__get_trans_fileitems = lambda fileitem, predicate: [
        (backoff_task.fileitem, False)
    ]
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(get_by_src=lambda src, storage=None: None),
    ), patch(
        "app.chain.transfer.SystemConfigOper",
        return_value=SimpleNamespace(get=lambda _key: None),
    ), patch(
        "app.chain.transfer.WordsHelper.get_merged_words",
        return_value=[],
    ):
        state, _msg = backoff_chain.do_transfer(
            fileitem=backoff_task.fileitem,
            downloader="qbittorrent",
            download_hash="hash-backoff",
            background=False,
        )
    assert state is False
    backoff_chain.transfer_completed.assert_not_called()


@pytest.mark.parametrize(
    "transient_exc",
    [
        OSError("Stale NFS file handle"),
        StorageQueryError("网盘目录查询异常"),
    ],
)
def test_transfer_transient_preserves_error_type_and_excludes_permanent_oserror(
    monkeypatch,
    transient_exc,
):
    """瞬态异常经 TransferInfo.is_transient 透传走满 3 次退避；永久 OSError 子类绝不误判为瞬态。"""
    # 1. 显式排除永久性文件系统 OSError 子类，同时保留 OSError / StorageQueryError 瞬态判定
    for perm_err in (
        FileNotFoundError("no such file"),
        PermissionError("permission denied"),
        IsADirectoryError("is a directory"),
        NotADirectoryError("not a directory"),
        FileExistsError("file exists"),
    ):
        assert TransferChain.is_transient_transfer_error(error=perm_err) is False
        assert (
            TransferChain.is_transient_transfer_error(
                message="connection timed out",
                error=perm_err,
            )
            is False
        )
    assert TransferChain.is_transient_transfer_error(error=transient_exc) is True

    # 2. OSError("Stale NFS file handle") 与 StorageQueryError("网盘目录查询异常") 必须进入前 3 次退避
    chain = _make_transfer_chain()
    monkeypatch.setattr(chain, "TRANSIENT_MAX_RETRIES", 3)
    monkeypatch.setattr(chain, "TRANSIENT_RETRY_BACKOFF_BASE", 0.0)
    media = MediaInfo(type=MediaType.TV, title="NFS Show", year="2026", tmdb_id=951)
    fail_records = []
    history_oper = SimpleNamespace(
        add_fail=lambda **kw: fail_records.append(kw) or SimpleNamespace(id=len(fail_records)),
    )

    with patch("app.chain.transfer.TransferHistoryOper", return_value=history_oper), patch(
        "app.chain.transfer.MediaChain",
        return_value=SimpleNamespace(supplement_tmdb_info=lambda m, _meta: m),
    ), patch(
        "app.chain.transfer.TmdbChain",
        return_value=SimpleNamespace(tmdb_episodes=lambda **_kw: []),
    ):
        monkeypatch.setattr(chain, "_select_storage_oper", lambda **_kw: None)
        chain.transfer = MagicMock(side_effect=transient_exc)

        for attempt in range(1, 4):
            task = _make_transfer_task(1, download_hash="hash-nfs", mediainfo=media)
            task.target_directory = SimpleNamespace(
                library_storage="local",
                media_category=None,
                library_category_folder=False,
            )
            assert chain.jobview.add_task(task)
            state, _errmsg = chain._TransferChain__handle_transfer(
                task,
                callback=chain._TransferChain__default_callback,
            )
            assert state is False
            assert fail_records == [], f"第 {attempt} 次应走瞬态退避，不得写永久失败历史"
            chain.transfer_completed.assert_not_called()
            assert [
                call
                for call in chain.eventmanager.send_event.call_args_list
                if call.args[0] == EventType.TransferFailed
            ] == []

        # 第 4 次重试耗尽后转为永久终态失败：写失败历史、发 TransferFailed、打已整理标签
        final_task = _make_transfer_task(1, download_hash="hash-nfs", mediainfo=media)
        final_task.target_directory = SimpleNamespace(
            library_storage="local",
            media_category=None,
            library_category_folder=False,
        )
        assert chain.jobview.add_task(final_task)
        state, _errmsg = chain._TransferChain__handle_transfer(
            final_task,
            callback=chain._TransferChain__default_callback,
        )
        assert state is False
        assert len(fail_records) == 1
        chain.transfer_completed.assert_called_once_with(
            hashs="hash-nfs",
            downloader="qbittorrent",
        )
        assert len(
            [
                call
                for call in chain.eventmanager.send_event.call_args_list
                if call.args[0] == EventType.TransferFailed
            ]
        ) == 1

        # 3. FileNotFoundError 属于永久性错误，__handle_transfer 不应按瞬态异常吞掉并写入退避表
        perm_chain = _make_transfer_chain()
        monkeypatch.setattr(perm_chain, "_select_storage_oper", lambda **_kw: None)
        perm_chain.transfer = MagicMock(side_effect=FileNotFoundError("/missing/ep.mkv"))
        perm_task = _make_transfer_task(2, download_hash="hash-missing", mediainfo=media)
        perm_task.target_directory = SimpleNamespace(
            library_storage="local",
            media_category=None,
            library_category_folder=False,
        )
        assert perm_chain.jobview.add_task(perm_task)
        with pytest.raises(FileNotFoundError):
            perm_chain._TransferChain__handle_transfer(
                perm_task,
                callback=perm_chain._TransferChain__default_callback,
            )
        assert perm_chain._transient_retry_states == {}

        # 4. TransferInfo(is_transient=False) 显式标记永久失败时，即使文本含 timeout 也直接终态
        explicit_chain = _make_transfer_chain()
        explicit_task = _make_transfer_task(3, download_hash="hash-explicit-perm", mediainfo=media)
        assert explicit_chain.jobview.add_task(explicit_task)
        state, _ = explicit_chain._TransferChain__default_callback(
            explicit_task,
            TransferInfo(
                success=False,
                fileitem=explicit_task.fileitem,
                transfer_type="copy",
                message="timeout but explicitly permanent",
                is_transient=False,
            ),
        )
        assert state is False
        explicit_chain.transfer_completed.assert_called_once_with(
            hashs="hash-explicit-perm",
            downloader="qbittorrent",
        )


def test_transfer_unrecognized_mediainfo_with_download_history_emits_transfer_failed():
    """mediainfo=None 永久不可识别终态且存在带身份下载历史时，打已整理标签同时补发 TransferFailed。"""
    chain = _make_transfer_chain()
    task = _make_transfer_task(3, download_hash="hash-unrec", mediainfo=None)
    task.download_history = DownloadHistory(
        id=1,
        type=MediaType.TV.value,
        title="未识别测试剧",
        year="2026",
        tmdbid=955,
        media_source="themoviedb",
        media_id="955",
        seasons="S01",
        episodes="E03",
        download_hash="hash-unrec",
    )
    assert chain.jobview.add_task(task)
    chain.recognize_media = MagicMock(return_value=None)

    fail_records = []
    history_oper = SimpleNamespace(
        add_fail=lambda **kw: fail_records.append(kw) or SimpleNamespace(id=77),
    )

    with patch("app.chain.transfer.TransferHistoryOper", return_value=history_oper), patch(
        "app.chain.transfer.MediaChain",
        return_value=SimpleNamespace(recognize_by_meta=lambda *_a, **_kw: None),
    ):
        state, errmsg = chain._TransferChain__handle_transfer(task)

    assert state is False
    assert errmsg == "未识别到媒体信息"
    assert len(fail_records) == 1
    chain.transfer_completed.assert_called_once_with(
        hashs="hash-unrec",
        downloader="qbittorrent",
    )
    failed_events = [
        call.args[1]
        for call in chain.eventmanager.send_event.call_args_list
        if call.args[0] == EventType.TransferFailed
    ]
    assert len(failed_events) == 1
    payload = failed_events[0]
    assert payload["mediainfo"] is None
    assert payload["download_history"].tmdbid == 955
    assert payload["download_hash"] == "hash-unrec"
    assert payload["transferinfo"].success is False
    assert payload["transferinfo"].is_transient is False
    assert payload["transfer_history_id"] == 77


def test_transhandler_latest_delays_old_version_deletion_and_size_guards_none(monkeypatch):
    """latest 模式转移失败时不得提前删旧版；扁平目录不误删异名电影；size 模式防御 None 大小。"""
    handler = TransHandler()
    source_item = FileItem(
        storage="alist",
        path="/downloads/Show.S01E01.2160p.mkv",
        type="file",
        name="Show.S01E01.2160p.mkv",
        basename="Show.S01E01.2160p",
        extension="mkv",
        size=4096,
    )
    new_file = Path("/library/Show (2026)/Season 1/Show - S01E01 - 2160p.mkv")
    target_folder = FileItem(
        storage="alist",
        path="/library/Show (2026)/Season 1/",
        type="dir",
        name="Season 1",
    )
    old_version = FileItem(
        storage="alist",
        path="/library/Show (2026)/Season 1/Show - S01E01 - 1080p.mkv",
        type="file",
        name="Show - S01E01 - 1080p.mkv",
        extension="mkv",
        size=1024,
    )
    deleted: list[str] = []
    source_oper = SimpleNamespace(is_support_transtype=lambda _t: True)
    target_oper = SimpleNamespace(
        get_folder=lambda _p: target_folder,
        get_item_strict=lambda _p: None,
        get_item=lambda p: target_folder if p == new_file.parent else None,
        list=lambda _d: [old_version],
        delete=lambda item: deleted.append(item.path) or True,
    )
    media = MediaInfo(type=MediaType.TV, title="Show", year="2026", tmdb_id=1001)

    with patch.object(TransHandler, "get_rename_path", return_value=new_file), patch(
        "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
        return_value=Path("/library/Show (2026)"),
    ), patch.object(
        TransHandler,
        "_TransHandler__transfer_file",
        return_value=(None, "upload timeout"),
    ), patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        failed_result = handler.transfer_media(
            fileitem=source_item,
            in_meta=MetaInfo("Show.S01E01.2160p"),
            mediainfo=media,
            target_storage="alist",
            target_path=Path("/library"),
            transfer_type="copy",
            source_oper=source_oper,
            target_oper=target_oper,
            overwrite_mode="latest",
        )
    assert failed_result.success is False
    assert deleted == []

    # 扁平电影目录中，不同电影影片不会因 season/episode 同为空而被 latest 模式互相误删
    movie_a_new = Path("/movies/Alpha (2026) 2160p.mkv")
    movie_a_old = FileItem(
        storage="local",
        path="/movies/Alpha (2026) 1080p.mkv",
        type="file",
        name="Alpha (2026) 1080p.mkv",
        extension="mkv",
    )
    movie_b = FileItem(
        storage="local",
        path="/movies/Beta (2026) 1080p.mkv",
        type="file",
        name="Beta (2026) 1080p.mkv",
        extension="mkv",
    )
    matched = TransHandler._iter_matching_version_files(
        [movie_a_old, movie_b],
        movie_a_new,
        MetaInfo("Alpha (2026) 2160p"),
    )
    assert [item.name for item in matched] == ["Alpha (2026) 1080p.mkv"]

    # size 模式面对 None 文件大小时拒绝覆盖且不抛 TypeError
    existing_no_size = FileItem(
        storage="alist",
        path=new_file.as_posix(),
        type="file",
        name=new_file.name,
        extension="mkv",
        size=None,
    )
    target_oper_size = SimpleNamespace(
        get_folder=lambda _p: target_folder,
        get_item_strict=lambda _p: existing_no_size,
    )
    with patch.object(TransHandler, "get_rename_path", return_value=new_file), patch(
        "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
        return_value=Path("/library/Show (2026)"),
    ), patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        size_result = handler.transfer_media(
            fileitem=source_item,
            in_meta=MetaInfo("Show.S01E01.2160p"),
            mediainfo=media,
            target_storage="alist",
            target_path=Path("/library"),
            transfer_type="copy",
            source_oper=source_oper,
            target_oper=target_oper_size,
            overwrite_mode="size",
        )
    assert size_result.success is False
    assert "无法获取源文件或目标文件大小" in (size_result.message or "")


def test_scheduler_hot_reload_preserves_running_state_clears_event_and_guards_interval(
    monkeypatch,
):
    """Scheduler 单锁合一、热重载保留 running 状态并清除 _event，且非法搜索间隔回退 24h。"""
    assert not hasattr(scheduler_module, "lock")

    scheduler = object.__new__(Scheduler)
    scheduler._scheduler = None
    scheduler._event = threading.Event()
    scheduler._event.set()
    scheduler._lock = threading.RLock()
    scheduler._jobs = {
        "subscribe_search": {
            "name": "订阅搜索补全",
            "func": lambda **_kw: None,
            "running": True,
            "last_started_at": "2026-12-04 10:00:00",
        }
    }

    added_jobs: list[dict] = []

    class _FakeBackgroundScheduler:
        """拦截 APScheduler 任务注册的离线替身。"""

        def __init__(self, **_kwargs):
            self.running = False

        def add_job(self, func, trigger, **kwargs):
            """记录已注册任务。"""
            added_jobs.append({"func": func, "trigger": trigger, **kwargs})

        def remove_all_jobs(self):
            """清空模拟任务。"""
            added_jobs.clear()

        def start(self):
            """标记已启动。"""
            self.running = True

        def shutdown(self):
            """标记已停止。"""
            self.running = False

    monkeypatch.setattr(scheduler_module, "BackgroundScheduler", _FakeBackgroundScheduler)
    monkeypatch.setattr(scheduler_module.settings, "DEV", False)
    monkeypatch.setattr(scheduler_module.settings, "SUBSCRIBE_SEARCH", True)
    monkeypatch.setattr(scheduler_module.settings, "SUBSCRIBE_SEARCH_INTERVAL", 0)
    monkeypatch.setattr(scheduler_module.settings, "SUBSCRIBE_MODE", "rss")
    monkeypatch.setattr(scheduler_module.settings, "SUBSCRIBE_RSS_INTERVAL", 30)
    monkeypatch.setattr(
        scheduler_module.ServiceConfigHelper,
        "get_mediaserver_configs",
        staticmethod(lambda: []),
    )
    monkeypatch.setattr(scheduler, "init_workflow_jobs", lambda: None)
    monkeypatch.setattr(scheduler, "init_plugin_jobs", lambda: None)
    monkeypatch.setattr(scheduler_module, "MediaServerChain", lambda: SimpleNamespace(sync=lambda: None))
    monkeypatch.setattr(scheduler_module, "SiteChain", lambda: SimpleNamespace(sync_cookies=lambda: None, refresh_userdatas=lambda: None))
    monkeypatch.setattr(scheduler_module, "SubscribeChain", lambda: SimpleNamespace(check=lambda: None, search=lambda: None, refresh=lambda: None, follow=lambda: None))
    monkeypatch.setattr(scheduler_module, "TransferChain", lambda: SimpleNamespace(process=lambda: None))
    monkeypatch.setattr(scheduler_module, "WordsSyncChain", lambda: SimpleNamespace(auto_sync=lambda: None))
    monkeypatch.setattr(scheduler_module, "SchedulerChain", lambda: SimpleNamespace(cleanup=lambda: None, scheduler_job=lambda: None))
    monkeypatch.setattr(scheduler_module, "WallpaperHelper", lambda: SimpleNamespace(get_wallpapers=lambda: None))
    monkeypatch.setattr(scheduler_module, "RecommendChain", lambda: SimpleNamespace(refresh_recommend=lambda: None))
    monkeypatch.setattr(scheduler_module, "PluginManager", lambda: SimpleNamespace(async_get_online_plugins=lambda: None))

    scheduler.init()

    assert scheduler._event.is_set() is False
    assert scheduler._jobs["subscribe_search"]["running"] is True
    assert scheduler._jobs["subscribe_search"]["last_started_at"] == "2026-12-04 10:00:00"
    assert "subscribe_calendar_cache" not in scheduler._jobs
    subscribe_job = next(item for item in added_jobs if item.get("id") == "subscribe_search")
    assert subscribe_job["hours"] == 24


def test_scheduler_run_in_process_records_failure_on_nonzero_exitcode(monkeypatch):
    """run_in_process=True 子进程非零退出码时标记 SchedulerHistory 失败并记录错误。"""
    scheduler = object.__new__(Scheduler)
    scheduler._lock = threading.RLock()
    scheduler._jobs = {
        "proc_fail_job": {
            "name": "子进程任务",
            "provider_name": "[系统]",
            "func": lambda: None,
            "running": False,
            "run_in_process": True,
        }
    }

    class _FakeFailedProcess:
        """模拟异常退出码为 1 的子进程。"""

        def __init__(self, target, args=(), kwargs=None):
            self.target = target
            self.args = args
            self.kwargs = kwargs or {}
            self.exitcode = None

        def start(self):
            """模拟启动子进程。"""

        def join(self):
            """模拟子进程非零退出。"""
            self.exitcode = 137

    recorded_history = []
    handled_errors = []
    monkeypatch.setattr(scheduler_module.multiprocessing, "Process", _FakeFailedProcess)
    monkeypatch.setattr(
        scheduler_module.SchedulerHistory,
        "record",
        staticmethod(lambda **kw: recorded_history.append(kw)),
    )
    monkeypatch.setattr(
        scheduler,
        "_Scheduler__handle_job_error",
        lambda **kw: handled_errors.append(kw),
    )

    scheduler.start("proc_fail_job")

    assert len(recorded_history) == 1
    assert recorded_history[0]["success"] is False
    assert "137" in (recorded_history[0]["error"] or "")
    assert len(handled_errors) == 1
    progress = scheduler.get_progress("proc_fail_job")
    assert progress is not None
    assert progress.status == "failed"
    assert progress.success is False
    assert "137" in (progress.error or "")

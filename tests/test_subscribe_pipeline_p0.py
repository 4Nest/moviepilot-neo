"""
Phase 1 后端搜索/下载/过滤/工作流 P0 止血回归测试。
"""

import asyncio
from datetime import datetime, timedelta
import json
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock

import pytest

import app.chain.download as download_module
from app.chain.download import DownloadChain
import app.chain.search as search_module
from app.chain.search import SearchChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper import torrent as torrent_module
from app.helper.directory import validate_download_save_path
from app.helper.torrent import TorrentHelper
from app.schemas import ActionContext, ExistMediaInfo, NotExistMediaInfo, TransferDirectoryConf
from app.schemas.types import MediaType, SystemConfigKey
from app.workflow.actions import add_download as add_download_module
from app.workflow.actions.add_download import AddDownloadAction


class _NoopTorrentHelper:
    """隔离排序与外部配置的轻量种子助手替身。"""

    episodes: list[int] = []
    season_episodes: dict[int, set[int]] = {}

    @staticmethod
    def sort_torrents(contexts):
        """保持输入顺序，便于精确断言阶段行为。"""
        return list(contexts)

    @classmethod
    def get_torrent_episodes(cls, files, custom_words=None, episode_selection=None):
        """返回预设单季文件集号或走真实文件解析。"""
        _ = custom_words, episode_selection
        if cls.episodes is not None:
            return list(cls.episodes)
        return TorrentHelper.get_torrent_episodes(files)

    @classmethod
    def get_torrent_season_episodes(cls, files, custom_words=None):
        """返回预设多季文件集号映射或走真实多季解析。"""
        if cls.season_episodes is not None:
            return {k: set(v) for k, v in cls.season_episodes.items()}
        return TorrentHelper.get_torrent_season_episodes(files, custom_words=custom_words)


def _make_movie_context(
    *,
    title: str,
    tmdb_id: int | None = None,
    douban_id: str | None = None,
    bangumi_id: int | None = None,
    anilist_id: int | None = None,
    source: str | None = None,
    media_id: str | None = None,
) -> Context:
    """构造电影下载候选上下文。"""
    media = MediaInfo(
        source=source,
        media_id=media_id,
        type=MediaType.MOVIE,
        title=title,
        year="2026",
        tmdb_id=tmdb_id,
        douban_id=douban_id,
        bangumi_id=bangumi_id,
        anilist_id=anilist_id,
    )
    return Context(
        meta_info=MetaInfo(f"{title} 2026 1080p"),
        media_info=media,
        torrent_info=TorrentInfo(
            site=1,
            site_name="TestSite",
            title=f"{title} 2026 1080p",
            enclosure=f"https://example.test/{title}.torrent",
        ),
    )


def _make_tv_context(
    *,
    title: str = "Demo Show S01",
    season_list: list[int] | None = None,
    episode_list: list[int] | None = None,
    tmdb_id: int = 1001,
    allowed_episodes: set[int] | None = None,
) -> Context:
    """构造电视剧下载候选上下文（使用真实 MetaInfo 验证不可变性）。"""
    meta = MetaInfo(title)
    if season_list is not None:
        meta.begin_season = season_list[0] if season_list else None
        meta.end_season = season_list[-1] if len(season_list) > 1 else None
    if episode_list:
        meta.set_episode_list(episode_list)
    else:
        meta._episode_list = None
        meta.begin_episode = None
        meta.end_episode = None
    media = MediaInfo(
        source="themoviedb",
        media_id=str(tmdb_id),
        type=MediaType.TV,
        title="Demo Show",
        year="2026",
        tmdb_id=tmdb_id,
    )
    ctx = Context(
        meta_info=meta,
        media_info=media,
        torrent_info=TorrentInfo(
            site=1,
            site_name="TestSite",
            title=title,
            enclosure=f"https://example.test/{title}.torrent",
        ),
    )
    ctx.allowed_episodes = allowed_episodes
    return ctx


def _make_download_chain() -> DownloadChain:
    """构造无外部初始化的下载链实例。"""
    chain = DownloadChain.__new__(DownloadChain)
    chain.download = MagicMock()
    chain.download_single = MagicMock(return_value="dl-hash")
    chain.download_torrent = MagicMock(return_value=(b"torrent-bytes", "Show", ["Show.S01E01.mkv"]))
    chain.post_message = MagicMock()
    chain.messagehelper = MagicMock()
    return chain


def _make_search_chain() -> SearchChain:
    """构造无外部初始化的搜索链实例。"""
    chain = object.__new__(SearchChain)
    chain.save_last_search_params = lambda **_kwargs: None
    chain.save_cache = lambda *_args, **_kwargs: None

    async def _async_noop(*_args, **_kwargs):
        return None

    chain.async_save_last_search_params = _async_noop
    chain.async_save_cache = _async_noop
    return chain


# ==================== S-P0-1：下游电影身份兜底 ====================


def test_batch_download_movie_blocks_mismatched_bangumi_anilist_and_same_numeric_id(monkeypatch):
    """电影分支存在目标 mediainfo 时应拦截纯 Bangumi/AniList/跨源同号/错配电影，仅放行正牌作品。"""
    _NoopTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    target = MediaInfo(
        source="themoviedb",
        media_id="999",
        type=MediaType.MOVIE,
        title="正牌电影",
        year="2026",
        tmdb_id=999,
    )
    wrong_bangumi_same_num = _make_movie_context(
        title="纯Bangumi同号错片",
        source="bangumi",
        media_id="999",
        bangumi_id=999,
    )
    wrong_anilist = _make_movie_context(
        title="纯AniList错片",
        source="anilist",
        media_id="888",
        anilist_id=888,
    )
    wrong_tmdb = _make_movie_context(title="错配TMDB电影", tmdb_id=777)
    real_movie = _make_movie_context(
        title="正牌电影",
        tmdb_id=999,
        bangumi_id=12345,
    )

    chain = _make_download_chain()
    downloads, _lefts = chain.batch_download(
        contexts=[wrong_bangumi_same_num, wrong_anilist, wrong_tmdb, real_movie],
        mediainfo=target,
    )

    assert downloads == [real_movie]
    chain.download_single.assert_called_once()
    assert chain.download_single.call_args.args[0] is real_movie


def test_batch_download_movie_recovers_target_identity_from_subscribe_source(monkeypatch):
    """未显式传 mediainfo 时，应从 Subscribe|{...} 来源提取目标身份拦截错配电影。"""
    _NoopTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)
    monkeypatch.setattr(
        download_module,
        "DownloadFailureOper",
        lambda: SimpleNamespace(get_active_by_fingerprints=lambda **_kw: {}),
    )

    source = "Subscribe|" + json.dumps(
        {"id": 1, "name": "正牌电影", "type": "电影", "tmdbid": 100},
        ensure_ascii=False,
    )
    wrong_bangumi = _make_movie_context(title="误入电影", source="bangumi", media_id="999", bangumi_id=999)
    chain = _make_download_chain()

    downloads, _lefts = chain.batch_download(contexts=[wrong_bangumi], source=source)

    assert downloads == []
    chain.download_single.assert_not_called()


# ==================== S-P0-8：过滤死参数复活 + 逐条拒因降噪 ====================


def test_filter_torrent_supports_tv_size_movie_size_and_media_routing():
    """filter_torrent 应生效 tv_size / movie_size，并根据媒体类型路由且显式 size 优先。"""
    big_unknown = TorrentInfo(title="Unknown", size=20 * 1024**3, seeders=10)
    assert not TorrentHelper.filter_torrent(big_unknown, {"tv_size": "100-500"})

    tv_torrent = TorrentInfo(
        title="Show S01E01 1080p",
        category=MediaType.TV.value,
        size=800 * 1024**2,
        seeders=10,
    )
    movie_torrent = TorrentInfo(
        title="Film 2026 2160p",
        category=MediaType.MOVIE.value,
        size=8 * 1024**3,
        seeders=10,
    )
    params = {"tv_size": "100-500", "movie_size": "5000-15000"}
    tv_details: list[dict] = []
    assert not TorrentHelper.filter_torrent(tv_torrent, params, rejection_details=tv_details)
    assert tv_details[0]["code"] == "param_size_mismatch"
    assert TorrentHelper.filter_torrent(movie_torrent, params)

    # 仅配 tv_size 不应误杀明确电影；仅配 movie_size 不应误杀明确剧集
    assert TorrentHelper.filter_torrent(movie_torrent, {"tv_size": "100-500"})
    assert TorrentHelper.filter_torrent(tv_torrent, {"movie_size": ">=5000"})

    # 显式 size 优先于 tv_size/movie_size，且支持 >= / <= 写法
    assert TorrentHelper.filter_torrent(tv_torrent, {"size": ">=500", "tv_size": "100-200"})
    assert not TorrentHelper.filter_torrent(tv_torrent, {"size": "<=500", "tv_size": "100-2000"})


def test_filter_torrent_supports_min_seeders_and_min_seeders_time_with_pubdate_fallback():
    """min_seeders 与 min_seeders_time 应精确按做种数与发种时长过滤，且缺失/异常 pubdate 安全兜底。"""
    now = datetime.now()
    old_pub = (now - timedelta(hours=48)).strftime("%Y-%m-%d %H:%M:%S")
    recent_pub = (now - timedelta(hours=2)).strftime("%Y-%m-%d %H:%M:%S")
    iso_old_pub = (now - timedelta(hours=30)).isoformat()

    # 仅配 min_seeders：无论发种时间直接按做种数拦截
    low_seeder = TorrentInfo(title="Show S01E01", size=500 * 1024**2, seeders=3, pubdate=recent_pub)
    details: list[dict] = []
    assert not TorrentHelper.filter_torrent(
        low_seeder,
        {"min_seeders": 10},
        rejection_details=details,
    )
    assert details == [{
        "stage": "filter_params",
        "code": "param_seeders_mismatch",
        "expected": ">= 10",
        "actual": "3",
        "torrent": low_seeder,
    }]

    # 同时配 min_seeders + min_seeders_time：刚发种在宽限期内放行
    assert TorrentHelper.filter_torrent(
        low_seeder,
        {"min_seeders": 10, "min_seeders_time": 24},
    )

    # 发种超过阈值小时且做种不足：拦截并记录清晰明细
    old_low_seeder = TorrentInfo(title="Show S01E01", size=500 * 1024**2, seeders=3, pubdate=old_pub)
    old_details: list[dict] = []
    assert not TorrentHelper.filter_torrent(
        old_low_seeder,
        {"min_seeders": 10, "min_seeders_time": 24},
        rejection_details=old_details,
    )
    assert old_details[0]["code"] == "param_seeders_mismatch"
    assert "24" in old_details[0]["expected"]

    # ISO 8601 格式同样可正确识别为超时拦截
    iso_low_seeder = TorrentInfo(title="Show S01E01", size=500 * 1024**2, seeders=2, pubdate=iso_old_pub)
    assert not TorrentHelper.filter_torrent(iso_low_seeder, {"min_seeders": 5, "min_seeders_time": 12})

    # 做种数达标：即便发种很久也放行
    old_healthy = TorrentInfo(title="Show S01E01", size=500 * 1024**2, seeders=25, pubdate=old_pub)
    assert TorrentHelper.filter_torrent(old_healthy, {"min_seeders": 10, "min_seeders_time": 24})

    # 缺失或损坏 pubdate 时兜底放行不崩溃
    no_pub = TorrentInfo(title="Show S01E01", size=500 * 1024**2, seeders=1, pubdate=None)
    bad_pub = TorrentInfo(title="Show S01E01", size=500 * 1024**2, seeders=1, pubdate="not-a-date")
    assert TorrentHelper.filter_torrent(no_pub, {"min_seeders": 10, "min_seeders_time": 24})
    assert TorrentHelper.filter_torrent(bad_pub, {"min_seeders": 10, "min_seeders_time": 24})


def test_filter_torrent_rejection_logs_use_debug_not_info(monkeypatch):
    """逐条过滤拒绝日志必须降为 debug，严禁输出 info 刷屏。"""
    info_mock = MagicMock()
    debug_mock = MagicMock()
    monkeypatch.setattr(torrent_module.logger, "info", info_mock)
    monkeypatch.setattr(torrent_module.logger, "debug", debug_mock)

    torrent = TorrentInfo(
        title="Demo 720p HDTV",
        description="普通",
        size=10 * 1024**3,
        seeders=0,
    )
    cases = [
        {"include": "中字"},
        {"exclude": "HDTV"},
        {"quality": "BluRay"},
        {"resolution": "2160p"},
        {"effect": "HDR"},
        {"size": "100-500"},
        {"min_seeders": 5},
    ]
    for params in cases:
        assert not TorrentHelper.filter_torrent(torrent, params)

    info_mock.assert_not_called()
    assert debug_mock.call_count == len(cases)


# ==================== S-P0-9：batch_download 5 处契约缺陷 ====================


def test_batch_download_stage1_and_stage2_enforce_allowed_episodes(monkeypatch):
    """阶段一整季与阶段二完整覆盖均不得越过 context.allowed_episodes 权限边界。"""
    _NoopTorrentHelper.episodes = list(range(1, 13))
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    # 阶段一：allowed_episodes=set() 必须拦截且不触发 download_torrent
    chain = _make_download_chain()
    ctx_empty_allowed = _make_tv_context(title="Demo Show S01", season_list=[1], allowed_episodes=set())
    no_exists_1 = {1001: {1: NotExistMediaInfo(season=1, episodes=[], total_episode=12, start_episode=1)}}
    downloads, lefts = chain.batch_download(contexts=[ctx_empty_allowed], no_exists=no_exists_1)
    assert downloads == []
    assert 1 in lefts[1001]
    chain.download_torrent.assert_not_called()
    chain.download_single.assert_not_called()

    # 阶段一：require_complete_coverage=True 且 allowed_episodes 仅含部分集，禁止越权下载全季
    chain2 = _make_download_chain()
    ctx_partial_allowed = _make_tv_context(title="Demo Show S01", season_list=[1], allowed_episodes={1, 2})
    no_exists_2 = {
        1001: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=12,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }
    downloads2, lefts2 = chain2.batch_download(contexts=[ctx_partial_allowed], no_exists=no_exists_2)
    assert downloads2 == []
    assert 1 in lefts2[1001]
    chain2.download_single.assert_not_called()

    # 阶段二：带集列表的整季包 E01-E12，但 allowed_episodes={1, 2}，require_complete_coverage=True 禁止越权下载
    chain3 = _make_download_chain()
    ctx_stage2_overreach = _make_tv_context(
        title="Demo Show S01E01-E12",
        season_list=[1],
        episode_list=list(range(1, 13)),
        allowed_episodes={1, 2},
    )
    no_exists_3 = {
        1001: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=12,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }
    downloads3, lefts3 = chain3.batch_download(contexts=[ctx_stage2_overreach], no_exists=no_exists_3)
    assert downloads3 == []
    assert 1 in lefts3[1001]
    chain3.download_single.assert_not_called()


def test_batch_download_multi_season_pack_validates_files_and_keeps_incomplete_season(monkeypatch):
    """多季包须校验种子文件各季集数：残季保留缺集，全残包与磁力链直接放弃。"""
    _NoopTorrentHelper.episodes = None
    _NoopTorrentHelper.season_episodes = None
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    # 场景 1：S01 完整（1-3），S02 残缺（仅 1）-> 仅移除 S01，S02 保留缺集 [2, 3]
    chain = _make_download_chain()
    chain.download_torrent = MagicMock(
        return_value=(
            b"multi-pack",
            "DemoShow",
            [
                "Season 01/Demo.S01E01.mkv",
                "Season 01/Demo.S01E02.mkv",
                "Season 01/Demo.S01E03.mkv",
                "Season 02/Demo.S02E01.mkv",
            ],
        )
    )
    multi_ctx = _make_tv_context(title="Demo Show S01-S02", season_list=[1, 2])
    no_exists = {
        1001: {
            1: NotExistMediaInfo(season=1, episodes=[], total_episode=3, start_episode=1),
            2: NotExistMediaInfo(season=2, episodes=[], total_episode=3, start_episode=1),
        }
    }
    downloads, lefts = chain.batch_download(contexts=[multi_ctx], no_exists=no_exists)
    assert downloads == [multi_ctx]
    assert 1 not in lefts.get(1001, {})
    assert sorted(lefts[1001][2].episodes) == [2, 3]

    # 场景 2：两季均为残包 -> 放弃不下载，no_exists 原样保留
    chain_partial = _make_download_chain()
    chain_partial.download_torrent = MagicMock(
        return_value=(b"bad-pack", "DemoShow", ["Demo.S01E01.mkv", "Demo.S02E01.mkv"])
    )
    multi_ctx2 = _make_tv_context(title="Demo Show S01-S02", season_list=[1, 2])
    no_exists2 = {
        1001: {
            1: NotExistMediaInfo(season=1, episodes=[], total_episode=6, start_episode=1),
            2: NotExistMediaInfo(season=2, episodes=[], total_episode=6, start_episode=1),
        }
    }
    downloads2, lefts2 = chain_partial.batch_download(contexts=[multi_ctx2], no_exists=no_exists2)
    assert downloads2 == []
    assert set(lefts2[1001].keys()) == {1, 2}
    chain_partial.download_single.assert_not_called()

    # 场景 3：多季包为磁力链无法验集数 -> 放弃不下载，不清空 no_exists
    chain_magnet = _make_download_chain()
    chain_magnet.download_torrent = MagicMock(return_value=("magnet:?xt=urn:btih:abc", "", []))
    multi_ctx3 = _make_tv_context(title="Demo Show S01-S02", season_list=[1, 2])
    no_exists3 = {
        1001: {
            1: NotExistMediaInfo(season=1, episodes=[], total_episode=6, start_episode=1),
            2: NotExistMediaInfo(season=2, episodes=[], total_episode=6, start_episode=1),
        }
    }
    downloads3, lefts3 = chain_magnet.batch_download(contexts=[multi_ctx3], no_exists=no_exists3)
    assert downloads3 == []
    assert set(lefts3[1001].keys()) == {1, 2}
    chain_magnet.download_single.assert_not_called()


def test_batch_download_stage1_does_not_mutate_rejected_meta_episode_list(monkeypatch):
    """阶段一放弃不完整单季包后严禁原地改写 meta.episode_list，阻止阶段二误下或污染上游回退入参。"""
    _NoopTorrentHelper.episodes = [1, 2, 3]
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = _make_download_chain()
    partial_pack = _make_tv_context(title="Demo Show S01", season_list=[1])
    assert partial_pack.meta_info.episode_list == []

    no_exists = {
        1001: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=12,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }
    downloads, lefts = chain.batch_download(contexts=[partial_pack], no_exists=no_exists)

    assert downloads == []
    assert 1 in lefts[1001]
    assert partial_pack.meta_info.episode_list == []
    chain.download_single.assert_not_called()


def test_batch_download_stage3_unpacks_whole_season_missing_when_episodes_empty(monkeypatch):
    """本季 0 集入库（episodes == []）且仅有超出范围合集时，阶段三应展开目标集区间拆包下载。"""
    _NoopTorrentHelper.episodes = list(range(1, 15))
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = _make_download_chain()
    oversized_pack = _make_tv_context(
        title="Demo Show S01E01-E14",
        season_list=[1],
        episode_list=list(range(1, 15)),
    )
    no_exists = {
        1001: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=12,
                start_episode=1,
                require_complete_coverage=False,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[oversized_pack], no_exists=no_exists)

    assert downloads == [oversized_pack]
    assert lefts == {}
    chain.download_single.assert_called_once()
    assert chain.download_single.call_args.kwargs["episodes"] == set(range(1, 13))


def test_batch_download_handles_cumulative_start_gt_total_and_none_total(monkeypatch):
    """累计集号 start_episode > total_episode 应按集数展开，total_episode=None 不抛 TypeError。"""
    _NoopTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _NoopTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    # S02 累计集号从 13 起共 12 集（13..24）
    chain = _make_download_chain()
    ctx_s2 = _make_tv_context(
        title="Demo Show S02E13-E24",
        season_list=[2],
        episode_list=list(range(13, 25)),
    )
    no_exists_cum = {
        1001: {
            2: NotExistMediaInfo(
                season=2,
                episodes=[],
                total_episode=12,
                start_episode=13,
            )
        }
    }
    downloads, lefts = chain.batch_download(contexts=[ctx_s2], no_exists=no_exists_cum)
    assert downloads == [ctx_s2]
    assert lefts == {}

    # total_episode=None 安全不崩溃
    chain_none = _make_download_chain()
    ctx_none = _make_tv_context(title="Demo Show S01E01", season_list=[1], episode_list=[1])
    no_exists_none = {
        1001: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=None,
                start_episode=1,
            )
        }
    }
    downloads_none, _lefts_none = chain_none.batch_download(contexts=[ctx_none], no_exists=no_exists_none)
    assert downloads_none == []


# ==================== S-P0-11：SearchChain 去重、早停与 imdbid ====================


def test_search_remove_duplicate_keeps_first_higher_priority_and_preserves_distinct_versions():
    """去重应保留先出现的高优先级项，并按 enclosure/size 区分同标题不同版本。"""
    media = MediaInfo(title="Demo", type=MediaType.MOVIE)
    high = Context(
        meta_info=MetaInfo("Demo 2026"),
        media_info=media,
        torrent_info=TorrentInfo(
            site_name="SiteA",
            title="Demo 2026",
            description="",
            pri_order=100,
            seeders=80,
            size=4 * 1024**3,
        ),
    )
    low = Context(
        meta_info=MetaInfo("Demo 2026"),
        media_info=media,
        torrent_info=TorrentInfo(
            site_name="SiteA",
            title="Demo 2026",
            description="",
            pri_order=20,
            seeders=5,
            size=4 * 1024**3,
        ),
    )
    diff_size = Context(
        meta_info=MetaInfo("Demo 2026"),
        media_info=media,
        torrent_info=TorrentInfo(
            site_name="SiteA",
            title="Demo 2026",
            description="",
            pri_order=90,
            seeders=50,
            size=12 * 1024**3,
        ),
    )
    diff_enclosure = Context(
        meta_info=MetaInfo("Demo 2026"),
        media_info=media,
        torrent_info=TorrentInfo(
            site_name="SiteA",
            title="Demo 2026",
            description="",
            enclosure="https://sitea/dl?id=2",
            pri_order=85,
            size=4 * 1024**3,
        ),
    )
    dup_enclosure_low = Context(
        meta_info=MetaInfo("Demo 2026"),
        media_info=media,
        torrent_info=TorrentInfo(
            site_name="SiteA",
            title="Demo 2026",
            description="副本描述",
            enclosure="https://sitea/dl?id=2",
            pri_order=10,
            size=4 * 1024**3,
        ),
    )

    deduped = SearchChain._SearchChain__remove_duplicate(
        [high, low, diff_size, diff_enclosure, dup_enclosure_low]
    )

    assert [c.torrent_info.pri_order for c in deduped] == [100, 90, 85]


def test_search_early_stop_continues_when_first_keyword_has_only_noise(monkeypatch):
    """SEARCH_MULTIPLE_NAME=False 时，首关键词仅返回无关/被过滤噪声不应早停，应继续尝试英文标题。"""
    monkeypatch.setattr(search_module.settings, "SEARCH_MULTIPLE_NAME", False)
    monkeypatch.setattr(search_module.time, "sleep", lambda _s: None)
    monkeypatch.setattr(
        search_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda key: [] if key == SystemConfigKey.SearchFilterRuleGroups else None),
    )
    monkeypatch.setattr(search_module.TorrentHelper, "sort_torrents", staticmethod(lambda ctxs: ctxs))

    media = MediaInfo(
        source="themoviedb",
        media_id="42",
        tmdb_id=42,
        type=MediaType.MOVIE,
        title="星际穿越",
        original_title="Interstellar",
        year="2014",
        names=["星际穿越", "Interstellar"],
    )
    noise = TorrentInfo(site=1, site_name="PT", title="完全无关影片 2014 1080p", description="")
    real_hit = TorrentInfo(site=1, site_name="PT", title="Interstellar 2014 2160p WEB-DL", description="")

    called_keywords: list[str] = []
    chain = _make_search_chain()

    def fake_search_all_sites(*, keyword, **_kwargs):
        called_keywords.append(keyword)
        return [noise] if keyword == "星际穿越" else [real_hit]

    chain._SearchChain__search_all_sites = fake_search_all_sites

    contexts = chain.process(mediainfo=media, rule_groups=[])

    assert called_keywords == ["星际穿越", "Interstellar"]
    assert [c.torrent_info.title for c in contexts] == [real_hit.title]

    # 若首关键词已命中有效资源，则应早停，不再搜第二个关键词
    called_keywords_hit: list[str] = []

    def fake_search_hit_first(*, keyword, **_kwargs):
        called_keywords_hit.append(keyword)
        return [TorrentInfo(site=1, site_name="PT", title="星际穿越 2014 1080p WEB-DL", description="")]

    chain._SearchChain__search_all_sites = fake_search_hit_first
    media_hit = MediaInfo(
        source="themoviedb",
        media_id="42",
        tmdb_id=42,
        type=MediaType.MOVIE,
        title="星际穿越",
        original_title="Interstellar",
        year="2014",
        names=["星际穿越", "Interstellar"],
    )
    contexts_hit = chain.process(mediainfo=media_hit, rule_groups=[])
    assert called_keywords_hit == ["星际穿越"]
    assert len(contexts_hit) == 1

    # 异步搜索同样应在首关键词仅返噪声时继续尝试英文名
    async def _run_async_early_stop():
        async_chain = _make_search_chain()
        async_called: list[str] = []

        async def fake_async_search(*, keyword, **_kwargs):
            async_called.append(keyword)
            return [noise] if keyword == "星际穿越" else [real_hit]

        async_chain._SearchChain__async_search_all_sites = fake_async_search
        async_media = MediaInfo(
            source="themoviedb",
            media_id="42",
            tmdb_id=42,
            type=MediaType.MOVIE,
            title="星际穿越",
            original_title="Interstellar",
            year="2014",
            names=["星际穿越", "Interstellar"],
        )
        res = await async_chain.async_process(mediainfo=async_media, rule_groups=[])
        return async_called, [c.torrent_info.title for c in res]

    async_called, async_titles = asyncio.run(_run_async_early_stop())
    assert async_called == ["星际穿越", "Interstellar"]
    assert async_titles == [real_hit.title]


def test_search_imdbid_deduplicates_multi_keyword_loop_and_fallbacks_when_missing(monkeypatch):
    """area=imdbid 有 imdb_id 时仅全站搜 1 遍；缺 imdb_id 时回退按标题搜，绝不传 keyword=None 拉首页。"""
    monkeypatch.setattr(search_module.settings, "SEARCH_MULTIPLE_NAME", True)
    sleeps: list[int] = []
    monkeypatch.setattr(search_module.time, "sleep", sleeps.append)

    chain = _make_search_chain()
    calls: list[tuple[str | None, str | None]] = []

    def fake_search(*, keyword, area, **_kwargs):
        calls.append((area, keyword))
        return []

    chain._SearchChain__search_all_sites = fake_search
    chain._SearchChain__parse_result = lambda **_kwargs: []

    # 1. 有 imdb_id 且多别名：只应搜 1 遍 tt0816692，无 sleep
    media_with_imdb = MediaInfo(
        tmdb_id=42,
        imdb_id="tt0816692",
        type=MediaType.MOVIE,
        title="星际穿越",
        original_title="Interstellar",
        en_title="Interstellar EN",
        names=["星际穿越", "Interstellar"],
    )
    chain.process(mediainfo=media_with_imdb, area="imdbid")
    assert calls == [("imdbid", "tt0816692")]
    assert sleeps == []

    # 2. 缺 imdb_id：回退为 title 搜索，不传 keyword=None
    calls.clear()
    media_no_imdb = MediaInfo(
        tmdb_id=43,
        imdb_id=None,
        type=MediaType.MOVIE,
        title="国产新片",
        original_title="Local Film",
        names=["国产新片", "Local Film"],
    )
    chain.process(mediainfo=media_no_imdb, area="imdbid")
    assert calls == [("title", "国产新片"), ("title", "Local Film")]

    # 3. 直接调用 __search_all_sites 且 imdb_id=None、keyword=None：跳过搜索不拉首页
    raw_chain = _make_search_chain()
    raw_chain.search_torrents = MagicMock()
    assert raw_chain._SearchChain__search_all_sites(
        keyword=None,
        mediainfo=media_no_imdb,
        area="imdbid",
    ) == []
    raw_chain.search_torrents.assert_not_called()

    # 4. 异步流式直接调用同样跳过搜索
    async def _collect_stream():
        return [
            ev
            async for ev in raw_chain._SearchChain__async_search_all_sites_stream(
                keyword=None,
                mediainfo=media_no_imdb,
                area="imdbid",
            )
        ]

    events = asyncio.run(_collect_stream())
    assert events and events[-1]["type"] == "done" and events[-1]["items"] == []


# ==================== S-P0-12：保存路径校验、冷却与 AddDownloadAction ====================


def test_validate_download_save_path_rejects_blank_and_empty_storage_uri():
    """纯空白串和空路径 FileURI 应先归一化并抛出清晰错误。"""
    for bad in ("", "   ", "\t\n", "rclone:", "rclone:   ", "local:  "):
        with pytest.raises(ValueError, match="保存路径不能为空"):
            validate_download_save_path(bad)


def test_download_single_logs_warning_and_records_cooldown_on_invalid_save_path(monkeypatch):
    """越界保存路径拦截应使用 logger.warning 并写入 DownloadFailure 冷却，防止死循环撞墙。"""
    captured_failure: dict = {}

    class _CapturingFailureOper:
        """捕获失败冷却写入参数。"""

        def record_failure(self, **kwargs):
            captured_failure.update(kwargs)
            return SimpleNamespace(id=1)

    warning_mock = MagicMock()
    warn_mock = MagicMock()
    monkeypatch.setattr(download_module.logger, "warning", warning_mock)
    monkeypatch.setattr(download_module.logger, "warn", warn_mock)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)
    monkeypatch.setattr(download_module, "DownloadFailureOper", _CapturingFailureOper)
    monkeypatch.setattr(
        download_module,
        "MediaChain",
        lambda: SimpleNamespace(supplement_tmdb_info=lambda m, _meta: m),
    )
    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: [TransferDirectoryConf(name="本地", storage="local", download_path="/downloads")],
    )

    chain = DownloadChain.__new__(DownloadChain)
    chain.download = MagicMock()
    chain.post_message = MagicMock()
    chain.messagehelper = MagicMock()
    ctx = _make_movie_context(title="Demo Movie", tmdb_id=10)
    dl_id, err = chain.download_single(
        context=ctx,
        torrent_content=b"torrent-bytes",
        save_path="/etc/passwd",
        source="Subscribe|{}",
        return_detail=True,
    )

    assert dl_id is None
    assert "保存路径" in err
    warn_mock.assert_not_called()
    warning_mock.assert_called_once()
    assert captured_failure["fingerprint"] == DownloadChain._build_download_failure_fingerprint(ctx)
    assert "保存路径" in captured_failure["error_message"]


def test_add_download_action_only_lack_does_not_skip_whole_season_pack(monkeypatch):
    """only_lack 遇到整季包（episode_list == []）且媒体库仅有部分集时不得误跳过；全季齐备时才跳过。"""
    downloaded_titles: list[str] = []

    class _FakeDownloadChain:
        """返回仅含第 1 集的媒体库状态并记录真实触发的下载。"""

        def media_exists(self, _media):
            return ExistMediaInfo(type=MediaType.TV, seasons={1: [1]})

        def download_single(self, *, context, **_kwargs):
            downloaded_titles.append(context.torrent_info.title)
            return f"hash-{context.torrent_info.title}"

    monkeypatch.setattr(add_download_module, "DownloadChain", _FakeDownloadChain)
    monkeypatch.setattr(add_download_module.global_vars, "is_workflow_stopped", lambda _: False)
    monkeypatch.setattr(AddDownloadAction, "check_cache", lambda *_: False)
    monkeypatch.setattr(AddDownloadAction, "save_cache", lambda *_: None)

    partial_lib_pack = _make_tv_context(title="Demo Show S01", season_list=[1], episode_list=[])
    partial_lib_pack.media_info.seasons = {1: [1, 2, 3]}

    full_lib_pack = _make_tv_context(title="Done Show S01", season_list=[1], episode_list=[])
    full_lib_pack.media_info.seasons = {1: [1]}

    action = AddDownloadAction("dl-only-lack")
    action.job_done = lambda *_args, **_kwargs: None
    ctx = ActionContext.model_construct(torrents=[partial_lib_pack, full_lib_pack], downloads=[])

    result = action.execute(1, {"only_lack": True}, ctx)

    assert downloaded_titles == ["Demo Show S01"]
    assert [d.download_id for d in result.downloads] == ["hash-Demo Show S01"]


def test_add_download_action_aborts_early_on_invalid_save_path_and_downgrades_skip_logs(monkeypatch):
    """非法 save_path 应提前中止零重复撞墙；正常幂等跳过应走 debug 并在末尾汇总 1 条 info。"""
    monkeypatch.setattr(add_download_module.global_vars, "is_workflow_stopped", lambda _: False)
    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: [TransferDirectoryConf(name="本地", storage="local", download_path="/downloads")],
    )

    # 1. 全局性非法 save_path：提前中止，0 次 download_single，仅 1 条 warning
    warning_mock = MagicMock()
    monkeypatch.setattr(add_download_module.logger, "warning", warning_mock)
    dl_mock = MagicMock()
    monkeypatch.setattr(add_download_module, "DownloadChain", lambda: SimpleNamespace(download_single=dl_mock))

    action_bad = AddDownloadAction("dl-bad-path")
    action_bad.job_done = lambda *_args, **_kwargs: None
    torrents_bad = [
        _make_movie_context(title=f"Movie {idx}", tmdb_id=idx)
        for idx in range(1, 6)
    ]
    action_bad.execute(
        1,
        {"save_path": "/not-allowed"},
        ActionContext.model_construct(torrents=torrents_bad, downloads=[]),
    )
    assert not action_bad.success
    dl_mock.assert_not_called()
    assert warning_mock.call_count == 1

    # 2. 正常幂等跳过（缓存 / 电影已存在 / 多季 / 剧集已存在）：0 条 warning，全走 debug，末尾 1 条 info 汇总
    warning_mock2 = MagicMock()
    info_mock2 = MagicMock()
    debug_mock2 = MagicMock()
    monkeypatch.setattr(add_download_module.logger, "warning", warning_mock2)
    monkeypatch.setattr(add_download_module.logger, "info", info_mock2)
    monkeypatch.setattr(add_download_module.logger, "debug", debug_mock2)

    cached_item = _make_movie_context(title="Cached Movie", tmdb_id=1)
    exists_movie = _make_movie_context(title="Exists Movie", tmdb_id=2)
    multi_season_tv = _make_tv_context(title="Multi Show S01-S02", season_list=[1, 2])
    exists_tv = _make_tv_context(title="Exists Show S01E01", season_list=[1], episode_list=[1])

    class _ExistsDownloadChain:
        """返回全已存在状态的下载链替身。"""

        def media_exists(self, media):
            if media.type == MediaType.MOVIE:
                return ExistMediaInfo(type=MediaType.MOVIE)
            return ExistMediaInfo(type=MediaType.TV, seasons={1: [1, 2]})

        def download_single(self, **_kwargs):
            raise AssertionError("全部应幂等跳过，不应触发下载")

    monkeypatch.setattr(add_download_module, "DownloadChain", _ExistsDownloadChain)
    action_skip = AddDownloadAction("dl-skip-summary")
    action_skip.job_done = lambda *_args, **_kwargs: None
    monkeypatch.setattr(
        action_skip,
        "check_cache",
        lambda _wid, key: "Cached Movie" in key,
    )

    action_skip.execute(
        1,
        {"only_lack": True},
        ActionContext.model_construct(
            torrents=[cached_item, exists_movie, multi_season_tv, exists_tv],
            downloads=[],
        ),
    )

    warning_mock2.assert_not_called()
    assert debug_mock2.call_count == 4
    info_mock2.assert_called_once()
    summary_text = info_mock2.call_args.args[0]
    assert "缓存跳过 1 个" in summary_text
    assert "已存在跳过 2 个" in summary_text
    assert "多季跳过 1 个" in summary_text

    # 3. 运行期事件/下载链返回保存路径非法错误：首条即中止，不再循环撞墙剩余候选
    warning_mock3 = MagicMock()
    monkeypatch.setattr(add_download_module.logger, "warning", warning_mock3)
    runtime_calls: list[str] = []

    class _RuntimeSavePathErrorChain:
        """模拟运行期 download_single 返回保存路径非法错误。"""

        def download_single(self, *, context, return_detail=False, **_kwargs):
            runtime_calls.append(context.torrent_info.title)
            if return_detail:
                return None, "保存路径不在允许的下载目录范围内"
            return None

    monkeypatch.setattr(add_download_module, "DownloadChain", _RuntimeSavePathErrorChain)
    action_runtime = AddDownloadAction("dl-runtime-bad-path")
    action_runtime.job_done = lambda *_args, **_kwargs: None
    monkeypatch.setattr(action_runtime, "check_cache", lambda *_: False)
    action_runtime.execute(
        1,
        {},
        ActionContext.model_construct(
            torrents=[_make_movie_context(title=f"Runtime {i}", tmdb_id=100 + i) for i in range(4)],
            downloads=[],
        ),
    )
    assert not action_runtime.success
    assert len(runtime_calls) == 1
    assert warning_mock3.call_count == 1

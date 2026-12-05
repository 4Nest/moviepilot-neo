"""真实 22 站点全流程实测缺陷闭环回归测试。"""

import asyncio
from copy import deepcopy
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, Mock, patch
from xml.sax.saxutils import escape

import pytest
from sqlalchemy import create_engine, text
from sqlalchemy.orm import sessionmaker

from app.chain import subscribe as subscribe_module
from app.chain import torrents as torrents_module
from app.chain.search import SearchChain
from app.chain.subscribe import SubscribeChain
from app.chain.torrents import TorrentsChain
from app.core.config import settings
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.meta import MetaBase
from app.core.meta.words import WordsMatcher
from app.core.metainfo import MetaInfo
from app.db import Base
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models.downloadhistory import DownloadFiles
from app.db.models.site import Site
from app.db.models.subscribe import Subscribe
from app.helper import rss as rss_module
from app.helper import site as site_helper_module
from app.helper.log import LogHelper
from app.helper.rss import RssHelper
from app.helper.torrent import (
    TorrentHelper,
    is_non_video_audio_torrent,
    normalize_filter_pattern,
)
from app.log import (
    LoggerManager,
    NonBlockingFileHandler,
    _inspect_code_filename,
    log_context,
    log_settings,
    logger,
    register_record_sink,
)
from app.modules.douban import DoubanModule
from app.schemas import APIRateLimitException
from app.schemas.types import LogScope, MediaType


def _create_memory_session():
    """创建独立内存 SQLite 会话工厂，绝不触碰真实配置目录与 user.db。"""
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(engine)
    return engine, sessionmaker(bind=engine)


# ----------------------------------------------------------------------
# 1. [P0] SQLite subscribe.id 主键复用与 DownloadHistory 跨作品零串台
# ----------------------------------------------------------------------


def test_subscribe_table_uses_sqlite_autoincrement_and_never_reuses_deleted_id():
    """新建 SQLite 库的 subscribe 表必须启用 AUTOINCREMENT，删除后不复用旧主键 ID。"""
    engine, session_factory = _create_memory_session()
    with engine.connect() as conn:
        ddl = conn.execute(
            text("SELECT sql FROM sqlite_master WHERE type='table' AND name='subscribe'")
        ).scalar()
    assert ddl is not None
    assert "AUTOINCREMENT" in ddl.upper()

    with session_factory() as db:
        first = Subscribe(name="沙丘2", type=MediaType.MOVIE.value, tmdbid=693134)
        db.add(first)
        db.commit()
        first_id = first.id

        db.delete(first)
        db.commit()

        second = Subscribe(name="星际穿越", type=MediaType.MOVIE.value, tmdbid=157336)
        db.add(second)
        db.commit()
        second_id = second.id

    assert first_id == 1
    assert second_id == 2


def test_download_history_list_by_subscribe_filters_by_type_and_media_identity():
    """存量库复用 subscribe_id=1 时，list_by_subscribe 应支持向后兼容查询与严格媒体身份过滤。"""
    _, session_factory = _create_memory_session()
    with session_factory() as db:
        oper = DownloadHistoryOper(db)
        oper.add(
            path="/dl/dune2",
            type=MediaType.MOVIE.value,
            title="沙丘2",
            year="2024",
            tmdbid=693134,
            media_source="themoviedb",
            media_id="693134",
            subscribe_id=1,
            download_hash="hash-dune2",
        )
        oper.add(
            path="/dl/chernobyl",
            type=MediaType.TV.value,
            title="切尔诺贝利",
            year="2019",
            tmdbid=87108,
            doubanid="30181250",
            media_source="themoviedb",
            media_id="87108",
            seasons="S01",
            episodes="E01-E05",
            subscribe_id=1,
            download_hash="hash-chernobyl",
        )
        oper.add(
            path="/dl/long-season",
            type=MediaType.TV.value,
            title="漫长的季节",
            year="2023",
            tmdbid=224555,
            doubanid="35588177",
            media_source="themoviedb",
            media_id="224555",
            seasons="S01",
            episodes="E01-E02",
            subscribe_id=1,
            download_hash="hash-long-season",
        )
        oper.add(
            path="/dl/conflict",
            type=MediaType.TV.value,
            title="冲突测试剧",
            year="2023",
            tmdbid=999999,
            doubanid="35588177",
            seasons="S01",
            episodes="E09",
            subscribe_id=1,
            download_hash="hash-conflict",
        )

        # 不传可选过滤参数：保持原有行为返回全部 4 条
        assert len(oper.list_by_subscribe(1)) == 4

        # 精确过滤目标电视剧（同时排除不同 tmdbid 与跨源冲突记录）
        tv_records = oper.list_by_subscribe(
            1,
            mtype=MediaType.TV.value,
            tmdbid=224555,
            doubanid="35588177",
            media_source="themoviedb",
            media_id="224555",
        )
        assert [row.download_hash for row in tv_records] == ["hash-long-season"]

        # 精确过滤电影
        movie_records = oper.list_by_subscribe(
            1,
            mtype=MediaType.MOVIE.value,
            tmdbid=693134,
        )
        assert [row.download_hash for row in movie_records] == ["hash-dune2"]


def test_get_downloaded_by_season_prevents_reused_subscribe_id_crosstalk(monkeypatch):
    """__get_downloaded_by_season 必须拦截复用 subscribe.id 混入的他作历史，并保守保留无 ID 同作历史。"""
    target_subscribe = SimpleNamespace(
        id=1,
        name="漫长的季节",
        year="2023",
        type=MediaType.TV.value,
        season=None,
        tmdbid=224555,
        doubanid="35588177",
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="224555",
        mediaid=None,
    )
    mixed_histories = [
        # 他作电影（应拦截）
        SimpleNamespace(
            type=MediaType.MOVIE.value,
            title="沙丘2",
            year="2024",
            tmdbid=693134,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
            media_source="themoviedb",
            media_id="693134",
            seasons="S01",
            episodes="E01",
        ),
        # 他作电视剧（应拦截）
        SimpleNamespace(
            type=MediaType.TV.value,
            title="切尔诺贝利",
            year="2019",
            tmdbid=87108,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
            media_source="themoviedb",
            media_id="87108",
            seasons="S01",
            episodes="E01-E05",
        ),
        # 同 TMDB ID 但类型为电影（应拦截）
        SimpleNamespace(
            type=MediaType.MOVIE.value,
            title="同ID电影",
            year="2023",
            tmdbid=224555,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
            media_source="themoviedb",
            media_id="224555",
            seasons="S01",
            episodes="E06",
        ),
        # 无 ID 他作剧集（标题不匹配，应拦截）
        SimpleNamespace(
            type=MediaType.TV.value,
            title="最后生还者",
            year="2023",
            tmdbid=None,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
            media_source=None,
            media_id=None,
            seasons="S01",
            episodes="E07-E09",
        ),
        # 同作按 TMDB ID 匹配（应保留）
        SimpleNamespace(
            type=MediaType.TV.value,
            title="漫长的季节",
            year="2023",
            tmdbid=224555,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
            media_source="themoviedb",
            media_id="224555",
            seasons="S01",
            episodes="E01-E02",
        ),
        # 无 ID 存量历史但标题与年份一致（应保守保留）
        SimpleNamespace(
            type=MediaType.TV.value,
            title="漫长的季节",
            year="2023",
            tmdbid=None,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
            media_source=None,
            media_id=None,
            seasons="S01",
            episodes="E03",
        ),
    ]

    monkeypatch.setattr(
        subscribe_module,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(list_by_subscribe=lambda _sid: mixed_histories),
    )

    downloaded = SubscribeChain._SubscribeChain__get_downloaded_by_season(target_subscribe)
    assert downloaded == {1: {1, 2, 3}}


def test_subscribe_files_info_blocks_cross_type_and_reused_id_histories():
    """subscribe_files_info 不得把同 ID 不同类型或复用 subscribe.id 的其他作品下载记录混入详情。"""
    _, session_factory = _create_memory_session()
    with session_factory() as db:
        oper = DownloadHistoryOper(db)
        # 同 tmdbid=55555 但类型为电影（应拦截）
        oper.add(
            path="/dl/movie_55555",
            type=MediaType.MOVIE.value,
            title="撞号电影",
            year="2025",
            tmdbid=55555,
            media_source="themoviedb",
            media_id="55555",
            download_hash="hash-movie",
            torrent_name="Collide.Movie.S01E01.1080p",
            torrent_site="测试站",
        )
        # 目标电视剧自身记录（应保留）
        oper.add(
            path="/dl/tv_55555",
            type=MediaType.TV.value,
            title="目标电视剧",
            year="2025",
            tmdbid=55555,
            media_source="themoviedb",
            media_id="55555",
            seasons="S01",
            episodes="E01",
            download_hash="hash-tv",
            torrent_name="Target.Show.S01E01.1080p",
            torrent_site="测试站",
        )
        db.add_all([
            DownloadFiles(
                downloader="qBittorrent",
                download_hash="hash-movie",
                fullpath="/downloads/Collide.Movie.S01E01.1080p.mkv",
                savepath="/downloads",
                filepath="Collide.Movie.S01E01.1080p.mkv",
                state=1,
            ),
            DownloadFiles(
                downloader="qBittorrent",
                download_hash="hash-tv",
                fullpath="/downloads/Target.Show.S01E01.1080p.mkv",
                savepath="/downloads",
                filepath="Target.Show.S01E01.1080p.mkv",
                state=1,
            ),
        ])
        db.commit()

        subscribe = SimpleNamespace(
            id=1,
            name="目标电视剧",
            year="2025",
            type=MediaType.TV.value,
            season=1,
            tmdbid=55555,
            doubanid=None,
            imdbid=None,
            tvdbid=None,
            bangumiid=None,
            anilistid=None,
            media_source="themoviedb",
            media_id="55555",
            episode_group=None,
            start_episode=1,
            total_episode=2,
            to_dict=lambda: {
                "id": 1,
                "name": "目标电视剧",
                "type": MediaType.TV.value,
                "season": 1,
                "tmdbid": 55555,
            },
        )
        chain = SubscribeChain()
        helper = MagicMock()
        helper.get_services.return_value = {}
        tmdb_chain = MagicMock()
        tmdb_chain.tmdb_episodes.return_value = None

        with patch("app.chain.subscribe.DownloadHistoryOper", side_effect=lambda: DownloadHistoryOper(db)), \
                patch("app.chain.subscribe.TmdbChain", return_value=tmdb_chain), \
                patch.object(chain, "recognize_media", return_value=None), \
                patch.object(chain, "media_files", return_value=[]), \
                patch("app.chain.subscribe.MediaServerHelper", return_value=helper), \
                patch("app.chain.subscribe.MediaServerChain", return_value=MagicMock()), \
                patch("app.chain.subscribe.Subscribe", side_effect=lambda **kwargs: SimpleNamespace(**kwargs)):
            result = chain.subscribe_files_info(subscribe)

        assert result is not None
        downloads_ep1 = result.episodes[1].download or []
        assert [item.hash for item in downloads_ep1] == ["hash-tv"]


# ----------------------------------------------------------------------
# 2. [P0] 双 MiKan 站点（id=2 与 id=21）索引器独立不丢失不重复 + 搜索去重
# ----------------------------------------------------------------------


def test_sites_helper_dual_mikan_independent_without_overwrite_or_duplicates(monkeypatch):
    """双 MiKan 站点底层共享同一模板字典时，get_indexers 必须独立保留 id=2 与 id=21 且零重复。"""
    site_mikan_2 = Site(
        id=2,
        name="MiKan",
        domain="mikanani.me",
        url="https://mikanani.me/",
        pri=1,
        public=1,
        is_active=True,
    )
    site_mikan_21 = Site(
        id=21,
        name="MiKan",
        domain="mikanime.tv",
        url="https://mikanime.tv/",
        pri=2,
        public=1,
        is_active=True,
    )

    # 精确复现底层二进制 ResourceSitesHelper 原地修改同一模板 dict 导致的覆盖与重复现象
    shared_template = {
        "id": 21,
        "name": "MiKan",
        "domain": "https://mikanime.tv/",
        "url": "https://mikanime.tv/",
        "public": True,
        "parser": "Mikan",
        "pri": 2,
        "search": {"paths": [{"path": "Home/Search?searchstr={keyword}"}]},
    }

    resource = Mock(auth_level=2)
    resource.get_indexers.return_value = [shared_template, shared_template]
    resource.async_get_indexers = AsyncMock(return_value=[shared_template, shared_template])
    resource.get_indexer.side_effect = (
        lambda dom: shared_template if "mikan" in str(dom).lower() else {}
    )
    resource.async_get_indexer = AsyncMock(
        side_effect=lambda dom: shared_template if "mikan" in str(dom).lower() else {}
    )

    oper = Mock()
    oper.list_active.return_value = [site_mikan_2, site_mikan_21]
    oper.async_list_active = AsyncMock(return_value=[site_mikan_2, site_mikan_21])
    oper.get_by_domain.side_effect = lambda dom: {
        "mikanani.me": site_mikan_2,
        "mikanime.tv": site_mikan_21,
    }.get(dom)
    oper.async_get_by_domain = AsyncMock(
        side_effect=lambda dom: {
            "mikanani.me": site_mikan_2,
            "mikanime.tv": site_mikan_21,
        }.get(dom)
    )

    monkeypatch.setattr(site_helper_module, "ResourceSitesHelper", lambda: resource)
    monkeypatch.setattr(site_helper_module, "SiteOper", lambda: oper)

    helper = site_helper_module.SitesHelper()
    sync_indexers = helper.get_indexers()
    async_indexers = asyncio.run(helper.async_get_indexers())

    for result in (sync_indexers, async_indexers):
        assert len(result) == 2
        assert [item["id"] for item in result] == [2, 21]
        assert [item["domain"] for item in result] == [
            "https://mikanani.me/",
            "https://mikanime.tv/",
        ]
        assert result[0] is not result[1]
        assert result[0]["parser"] == "Mikan"
        assert result[1]["parser"] == "Mikan"

    # 修改返回条目不得污染底层共享模板或另一条站点配置
    sync_indexers[0]["name"] = "Mutated"
    assert sync_indexers[1]["name"] == "MiKan"
    assert shared_template["id"] == 21

    # 单站查询 get_indexer("mikanani.me") 也应自动纠正被别名覆写的字段
    single_mikan = helper.get_indexer("mikanani.me")
    async_single_mikan = asyncio.run(helper.async_get_indexer("mikanani.me"))
    assert single_mikan["id"] == 2
    assert single_mikan["domain"] == "https://mikanani.me/"
    assert async_single_mikan["id"] == 2
    assert async_single_mikan["domain"] == "https://mikanani.me/"


def test_search_filter_indexer_sites_deduplicates_by_id_and_domain(monkeypatch):
    """SearchChain._filter_indexer_sites 必须按 (id, domain) 去重，拦截任何上游传入的重复站点。"""
    monkeypatch.setattr(
        "app.chain.search.SystemConfigOper.get",
        lambda *_args, **_kwargs: [],
    )
    duplicated = [
        {"id": 21, "name": "MiKan", "domain": "https://mikanime.tv/"},
        {"id": 21, "name": "MiKan", "domain": "https://mikanime.tv"},
        {"id": 2, "name": "MiKan", "domain": "https://mikanani.me/"},
    ]
    filtered = SearchChain._filter_indexer_sites(duplicated)
    assert [(item["id"], item["domain"]) for item in filtered] == [
        (21, "https://mikanime.tv/"),
        (2, "https://mikanani.me/"),
    ]


# ----------------------------------------------------------------------
# 3. [P1] Douban 类型错配错误响应拦截与 WordsMatcher.prepare(None) 防护
# ----------------------------------------------------------------------


def test_douban_error_response_falls_back_or_returns_none_without_none_title():
    """Douban 接口返回错误字典时，类型错配应自动回退另一类型，全失败则返回 None 绝不造 title=None。"""
    module = DoubanModule()
    fake_api = Mock()
    fake_api.tv_detail.return_value = {"code": 1004, "msg": "subject_not_found"}
    fake_api.movie_detail.return_value = {
        "id": "35460157",
        "title": "实测电影",
        "type": "movie",
        "year": "2024",
    }
    fake_api.movie_celebrities.return_value = {"directors": [], "actors": []}
    fake_api.tv_celebrities.return_value = {"directors": [], "actors": []}
    fake_api.async_tv_detail = AsyncMock(return_value={"code": 1004, "msg": "subject_not_found"})
    fake_api.async_movie_detail = AsyncMock(return_value={
        "id": "35460157",
        "title": "实测电影",
        "type": "movie",
        "year": "2024",
    })
    fake_api.async_movie_celebrities = AsyncMock(return_value={"directors": [], "actors": []})
    fake_api.async_tv_celebrities = AsyncMock(return_value={"directors": [], "actors": []})
    module.doubanapi = fake_api

    # 1. 以 TV 查电影 ID：tv_detail 返回错误 JSON -> 自动回退 movie_detail，不打 tv_celebrities
    sync_info = module.douban_info(doubanid="35460157", mtype=MediaType.TV)
    assert sync_info is not None and sync_info["title"] == "实测电影"
    fake_api.tv_celebrities.assert_not_called()

    async_info = asyncio.run(module.async_douban_info(doubanid="35460157", mtype=MediaType.TV))
    assert async_info is not None and async_info["title"] == "实测电影"
    fake_api.async_tv_celebrities.assert_not_awaited()

    # 2. 两边均返回无 title 错误字典：返回 None，绝不构造 title=None 的畸形 MediaInfo
    error_payload = {"code": 1004, "msg": "subject_not_found"}
    fake_api.movie_detail.return_value = error_payload
    fake_api.async_movie_detail = AsyncMock(return_value=error_payload)
    assert module.douban_info(doubanid="99999999", mtype=MediaType.TV) is None
    assert asyncio.run(module.async_douban_info(doubanid="99999999", mtype=MediaType.TV)) is None

    # 3. 即使 douban_info_func 直接返回错误 dict，核心识别流程也绝不构造 title=None MediaInfo
    assert module._recognize_media_core(
        doubanid="99999999",
        mtype=MediaType.TV,
        douban_info_func=lambda **_kwargs: {"code": 1004, "msg": "subject_not_found"},
    ) is None
    assert asyncio.run(
        module._async_recognize_media_core(
            doubanid="99999999",
            mtype=MediaType.TV,
            async_douban_info_func=AsyncMock(return_value={"code": 1004, "msg": "subject_not_found"}),
        )
    ) is None


    # 4. 速率限制错误响应仍正常抛出 APIRateLimitException（调用未包装原函数避免污染全局限流器）
    fake_api.tv_detail.return_value = {"code": 112, "msg": "subject_ip_rate_limit"}
    with pytest.raises(APIRateLimitException):
        module.douban_info.__wrapped__(module, doubanid="35460157", mtype=MediaType.TV)


def test_words_matcher_prepare_none_and_non_string_returns_empty_without_warnings(monkeypatch):
    """WordsMatcher.prepare 收到 None 或非字符串时应安全返回 ('', []) 且零告警刷屏。"""
    warnings: list[str] = []
    monkeypatch.setattr("app.core.meta.words.logger.warn", warnings.append)

    matcher = WordsMatcher()
    assert matcher.prepare(None, custom_words=["foo => bar", "屏蔽词"]) == ("", [])
    assert matcher.prepare(12345, custom_words=["foo => bar"]) == ("", [])  # type: ignore[arg-type]
    assert warnings == []


# ----------------------------------------------------------------------
# 4. [P1] 音乐站/纯音频种子短路跳过 TMDB（严禁误杀含 FLAC 音轨的视频）
# ----------------------------------------------------------------------


@pytest.mark.parametrize(
    ("title", "subtitle", "domain", "category"),
    [
        ("[VCB-Studio] Sousou no Frieren [01][Ma10p_1080p][x265_flac].mkv", "", "nyaa.si", ""),
        ("[VCB-Studio] 葬送的芙莉莲 [1080p][x265][FLAC]", "简繁日内封字幕", "mikanani.me", ""),
        (
            "Dune.Part.Two.2024.2160p.UHD.BluRay.x265.10bit.HDR.FLAC.5.1-FRDS",
            "沙丘2 4K 无损音轨",
            "audiences.me",
            "",
        ),
        ("The.Last.of.Us.S01E05.1080p.WEB-DL.FLAC", "", "ptchdbits.co", ""),
        ("Adele Live at Royal Albert Hall 2011 1080p BluRay FLAC", "", "open.cd", ""),
        ("Classic Movie 1995 FLAC", "", "example.org", MediaType.MOVIE.value),
        ("普通老电影标题无分辨率", "中文简介", "example.org", ""),
        ("[LoliHouse] 葬送的芙莉莲 - 01 [WebRip 1080p HEVC-10bit FLAC]", "", "dmhy.org", ""),
    ],
)
def test_pure_audio_short_circuit_never_false_positives_on_video_with_flac(
    title: str,
    subtitle: str,
    domain: str,
    category: str,
):
    """含 FLAC 音轨的动漫/电影/剧集或普通无分辨率视频种子绝不可被纯音频短路误杀。"""
    assert is_non_video_audio_torrent(title, subtitle, domain=domain, category=category) is False


@pytest.mark.parametrize(
    ("title", "subtitle", "domain", "category"),
    [
        ("周杰伦 - 范特西 (2001) [FLAC 分轨]", "无损专辑", "open.cd", ""),
        ("VA - Audiophile Voices 2025 [24bit-96kHz FLAC]", "", "example.org", ""),
        ("Pink Floyd - The Dark Side of the Moon [SACD DSD64]", "", "example.org", ""),
        ("经典华语精选 [APE 整轨 + CUE]", "原抓无损音乐", "example.org", ""),
        ("Artist - Best Hits (2024) [MP3 320K]", "", "example.org", ""),
        ("VA - Best Classical Collection 2025", "发烧古典合集", "open.cd", ""),
        ("Album Release 2025", "", "example.org", "Music"),
    ],
)
def test_pure_audio_short_circuit_detects_lossless_music_torrents(
    title: str,
    subtitle: str,
    domain: str,
    category: str,
):
    """纯音频/无损音乐专辑与纯音乐站无视频特征种子应被准确识别短路。"""
    assert is_non_video_audio_torrent(title, subtitle, domain=domain, category=category) is True


def test_torrents_refresh_and_subscribe_match_skip_tmdb_for_pure_audio(monkeypatch):
    """TorrentsChain.refresh 与 SubscribeChain.match 对纯音频直接短路且置 fail_count=3，视频 FLAC 正常识别。"""
    audio_torrent = TorrentInfo(
        site=18,
        site_name="皇后",
        title="周杰伦 - 范特西 (2001) [FLAC 分轨]",
        description="原抓无损音乐",
        enclosure="https://open.cd/download.php?id=1",
    )
    anime_flac_torrent = TorrentInfo(
        site=18,
        site_name="皇后",
        title="[VCB-Studio] Sousou no Frieren [01][1080p][x265][FLAC]",
        description="葬送的芙莉莲 第01集",
        enclosure="https://open.cd/download.php?id=2",
    )

    recognize_calls: list[str] = []

    def _fake_recognize(meta, **_kwargs):
        recognize_calls.append(meta.org_string)
        return MediaInfo(
            title="葬送的芙莉莲",
            year="2023",
            type=MediaType.TV,
            tmdb_id=209867,
            source="themoviedb",
            media_id="209867",
        )

    chain = TorrentsChain()
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(
            get_indexers=lambda: [{"id": 18, "name": "皇后", "domain": "https://open.cd/"}]
        ),
    )
    monkeypatch.setattr(torrents_module.SiteHealthSentinel, "is_circuit_open", lambda *_a, **_kw: (False, None))
    monkeypatch.setattr(torrents_module.SiteHealthSentinel, "record_success", lambda *_a, **_kw: None)
    monkeypatch.setattr(torrents_module.SiteHealthSentinel, "release_half_open", lambda *_a, **_kw: None)
    monkeypatch.setattr(chain, "_get_torrents_compat", lambda stype=None: {})
    monkeypatch.setattr(chain, "save_cache", lambda *_a, **_kw: None)
    monkeypatch.setattr(chain, "rss", lambda domain=None: [audio_torrent, anime_flac_torrent])
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=_fake_recognize),
    )

    refreshed = chain.refresh(stype="rss", sites=[18])
    contexts = refreshed["open.cd"]
    assert len(contexts) == 2

    by_title = {ctx.torrent_info.title: ctx for ctx in contexts}
    assert by_title[audio_torrent.title].media_recognize_fail_count == 3
    assert by_title[anime_flac_torrent.title].media_info.tmdb_id == 209867
    # 仅含视频特征的动漫 FLAC 种子触发了 recognize_by_meta，纯音频 0 次调用
    assert len(recognize_calls) == 1
    assert "Frieren" in recognize_calls[0]

    # 验证 SubscribeChain.match 遇到旧缓存中 fail_count=1 的纯音频种子同样 0 次调 TMDB 并回写 fail_count=3
    stale_audio_ctx = Context(
        meta_info=MetaInfo(title=audio_torrent.title, subtitle=audio_torrent.description),
        media_info=MediaInfo(),
        torrent_info=deepcopy(audio_torrent),
        resource_source="rss",
        match_source="unknown",
        candidate_recognized=False,
        media_info_is_target=False,
    )
    stale_audio_ctx.media_recognize_fail_count = 1

    match_recognize_mock = Mock(return_value=None)
    updated_cache_calls: list[dict] = []
    sub_chain = SubscribeChain()
    monkeypatch.setattr(
        subscribe_module,
        "SubscribeOper",
        lambda: SimpleNamespace(
            list=lambda _state: [
                SimpleNamespace(
                    id=10,
                    name="测试订阅",
                    year="2024",
                    type=MediaType.MOVIE.value,
                    season=None,
                    tmdbid=100,
                    doubanid=None,
                    bangumiid=None,
                    anilistid=None,
                    media_source="themoviedb",
                    media_id="100",
                    mediaid=None,
                    custom_words=None,
                    episode_group=None,
                    version_rules=None,
                    sites=[18],
                )
            ]
        ),
    )
    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=match_recognize_mock),
    )
    monkeypatch.setattr(
        subscribe_module,
        "TorrentsChain",
        lambda: SimpleNamespace(
            update_cache_contexts=lambda **kwargs: updated_cache_calls.append(kwargs)
        ),
    )
    monkeypatch.setattr(sub_chain, "recognize_media", lambda **_kwargs: None)
    monkeypatch.setattr(
        subscribe_module,
        "SiteOper",
        lambda: SimpleNamespace(get_domains_by_ids=lambda _ids: ["open.cd"]),
    )

    sub_chain.match({"open.cd": [stale_audio_ctx]})
    match_recognize_mock.assert_not_called()
    assert stale_audio_ctx.media_recognize_fail_count == 3
    assert len(updated_cache_calls) == 1


# ----------------------------------------------------------------------
# 5. [P2] RSS 标题清洗、2160p 短标签、初始 lack_episode 与日志可读性/双写
# ----------------------------------------------------------------------


@pytest.mark.parametrize("parser_mode", ["python", "rust"])
def test_rss_helper_ttg_placeholder_and_keepfrds_release_extraction(monkeypatch, parser_mode: str):
    """RSS 规范化应安全还原 TTG 的 {@} 占位符，并保守提取 keepfrds 描述中的标准英文发布名。"""

    def _run_parse(title: str, description: str, url: str) -> dict:
        xml = (
            f"<rss><channel><item><title>{escape(title)}</title>"
            f"<description>{escape(description)}</description>"
            "<link>https://example.com/details.php?id=1</link>"
            '<enclosure url="https://example.com/download.php?id=1" length="1024" />'
            "</item></channel></rss>"
        )
        response = SimpleNamespace(status_code=200, content=xml.encode("utf-8"), text=xml)
        monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_a, **_kw: response)
        monkeypatch.setattr(
            rss_module.rust_accel,
            "parse_rss_items",
            lambda *_a, **_kw: (
                [{
                    "title": title,
                    "description": description,
                    "size": 1024,
                    "link": "https://example.com/details.php?id=1",
                    "enclosure": "https://example.com/download.php?id=1",
                    "pubdate": "",
                }]
                if parser_mode == "rust"
                else None
            ),
        )
        return RssHelper().parse(url)[0]

    # 1. totheglory {@} 占位符还原
    ttg_item = _run_parse(
        "Dune.Part.Two.2024.2160p.WEB-DL.H{@}265.DDP5{@}1-ADWeb",
        "沙丘2 杜比音效",
        "https://totheglory.im/putrssapple.php?par=test",
    )
    assert ttg_item["title"] == "Dune.Part.Two.2024.2160p.WEB-DL.H.265.DDP5.1-ADWeb"

    # 2. keepfrds 纯中文副标题 + description 含标准英文发布名
    frds_title = "【蝙蝠侠：黑暗骑士/蝙蝠侠前传2：黑暗骑士】中英字幕 4K HDR DV 版本"
    frds_release = "The.Dark.Knight.2008.2160p.UHD.BluRay.x265.10bit.HDR.DV.DTS-HD.MA.5.1-FRDS"
    frds_item = _run_parse(
        frds_title,
        f"<p>{frds_release}</p><p>IMDb: tt0468569</p>",
        "https://pt.keepfrds.com/torrentrss.php?rows=50",
    )
    assert frds_item["title"] == frds_release
    assert frds_title in frds_item["description"]

    # 3. 正常站点不误改
    normal_item = _run_parse(
        "警察故事4：简单任务 2160p",
        "普通中文简介，无英文发布名",
        "https://example.com/rss.xml",
    )
    assert normal_item["title"] == "警察故事4：简单任务 2160p"


def test_resolution_2160p_alias_expands_and_matches_4k_torrent():
    """resolution 短标签 2160p 必须展开为 4K|2160p|x2160 并在过滤时匹配 4K 标题。"""
    assert normalize_filter_pattern("resolution", "2160p") == "4K|2160p|x2160"
    assert normalize_filter_pattern("resolution", " 2160P ") == "4K|2160p|x2160"

    torrent_4k = TorrentInfo(title="Dune.2024.4K.WEB-DL.H265", description="", size=1024)
    assert TorrentHelper().filter_torrent(torrent_4k, {"resolution": "2160p"}) is True


def test_subscribe_add_and_async_add_compute_initial_lack_episode_from_start_episode(monkeypatch):
    """新建 TV 订阅设置 start_episode > 1 时，初始 lack_episode 应等于 total_episode - start_episode + 1。"""
    captured_sync_kwargs: dict = {}
    captured_async_kwargs: dict = {}

    class _FakeSubscribeOper:
        """捕获 SubscribeOper.add / async_add 入参的测试桩。"""

        def add(self, **_kwargs):
            """记录同步新增订阅入参并返回模拟订阅 ID。"""
            captured_sync_kwargs.update(_kwargs)
            return 101, "添加订阅成功"

        async def async_add(self, **_kwargs):
            """记录异步新增订阅入参并返回模拟订阅 ID。"""
            captured_async_kwargs.update(_kwargs)
            return 102, "添加订阅成功"

        def get(self, _sid):
            """模拟查询订阅记录。"""
            return None

        async def async_get(self, _sid):
            """模拟异步查询订阅记录。"""
            return None

    fake_media = MediaInfo(
        title="最后生还者",
        year="2023",
        type=MediaType.TV,
        tmdb_id=100088,
        source="themoviedb",
        media_id="100088",
        seasons={1: list(range(1, 10))},
    )
    chain = SubscribeChain()
    monkeypatch.setattr(subscribe_module, "SubscribeOper", _FakeSubscribeOper)
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_reg_async", lambda *_a, **_kw: None)
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "async_sub_reg", AsyncMock())
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", lambda *_a, **_kw: None)
    monkeypatch.setattr(subscribe_module.eventmanager, "async_send_event", AsyncMock(return_value=None))
    monkeypatch.setattr(chain, "recognize_media", lambda **_kwargs: deepcopy(fake_media))
    monkeypatch.setattr(chain, "async_recognize_media", AsyncMock(return_value=deepcopy(fake_media)))
    monkeypatch.setattr(chain, "obtain_images", lambda **_kwargs: None)
    monkeypatch.setattr(chain, "async_obtain_images", AsyncMock())
    monkeypatch.setattr(chain, "post_message", lambda *_a, **_kw: None)
    monkeypatch.setattr(chain, "async_post_message", AsyncMock())

    sid, _ = chain.add(
        title="最后生还者",
        year="2023",
        mtype=MediaType.TV,
        tmdbid=100088,
        season=1,
        start_episode=3,
        message=False,
        skip_intercept=True,
    )
    assert sid == 101
    assert captured_sync_kwargs["total_episode"] == 9
    assert captured_sync_kwargs["lack_episode"] == 7

    async_sid, _ = asyncio.run(
        chain.async_add(
            title="最后生还者",
            year="2023",
            mtype=MediaType.TV,
            tmdbid=100088,
            season=1,
            start_episode=3,
            message=False,
            skip_intercept=True,
        )
    )
    assert async_sid == 102
    assert captured_async_kwargs["total_episode"] == 9
    assert captured_async_kwargs["lack_episode"] == 7


def test_subscribe_log_polish_movie_facts_and_full_pack_debug(monkeypatch):
    """电影记录下载事实日志不再输出第 None 季；整包候选优先级判断降为 DEBUG 且含种子标题。"""
    info_logs: list[str] = []
    debug_logs: list[str] = []
    monkeypatch.setattr(subscribe_module.logger, "info", info_logs.append)
    monkeypatch.setattr(subscribe_module.logger, "debug", debug_logs.append)

    chain = SubscribeChain()
    movie_sub = SimpleNamespace(
        id=8,
        name="沙丘2",
        type=MediaType.MOVIE.value,
        season=None,
        tmdbid=693134,
        best_version=1,
        best_version_full=0,
        current_priority=50,
        note=[],
        episode_priority=None,
    )
    movie_media = MediaInfo(title="沙丘2", year="2024", type=MediaType.MOVIE, tmdb_id=693134)
    movie_ctx = Context(
        meta_info=MetaBase("Dune.Part.Two.2024.2160p"),
        media_info=movie_media,
        torrent_info=TorrentInfo(title="Dune.Part.Two.2024.2160p.UHD", pri_order=90),
    )

    chain._SubscribeChain__record_subscribe_download_facts(
        subscribe=movie_sub,
        mediainfo=movie_media,
        downloads=[movie_ctx],
        persist=False,
    )
    assert len(info_logs) == 1
    assert "第 None 季" not in info_logs[0]
    assert "电影订阅 8 记录下载事实" in info_logs[0]

    # 验证分集洗版整包候选优先级判断走 DEBUG 且带种子标题
    info_logs.clear()
    debug_logs.clear()
    tv_sub = SimpleNamespace(
        id=9,
        name="葬送的芙莉莲",
        type=MediaType.TV.value,
        season=1,
        best_version=1,
        best_version_full=0,
        start_episode=1,
        total_episode=28,
        episode_priority={"1": 80, "2": 80},
        current_priority=None,
        note=[1, 2],
        custom_words=None,
        to_dict=lambda: {"id": 9},
    )
    tv_media = MediaInfo(title="葬送的芙莉莲", year="2023", type=MediaType.TV, tmdb_id=209867)
    full_pack_meta = MetaInfo("Sousou.no.Frieren.S01.1080p.BluRay.x265")
    full_pack_ctx = Context(
        meta_info=full_pack_meta,
        media_info=tv_media,
        torrent_info=TorrentInfo(title="Sousou.no.Frieren.S01.Complete.1080p", pri_order=60),
    )
    monkeypatch.setattr(
        subscribe_module,
        "DownloadChain",
        lambda: SimpleNamespace(batch_download=lambda **_kwargs: ([], {})),
    )
    chain._SubscribeChain__download_best_version_with_full_pack_first(
        contexts=[full_pack_ctx],
        no_exists={},
        subscribe=tv_sub,
        mediakey="tmdb:209867",
    )
    assert not any("整包候选优先级判断" in line for line in info_logs)
    assert any(
        "整包候选优先级判断" in line and "Sousou.no.Frieren.S01.Complete.1080p" in line
        for line in debug_logs
    )


def test_subscribe_and_workflow_contexts_mirror_core_business_logs_without_isolated_pollution(
    monkeypatch,
    tmp_path: Path,
):
    """subscribe/workflow 上下文中 download/transfer/search 的 INFO+ 同步双写自身板块，高频隔离区维持隔离。"""
    config_dir = tmp_path / "config"
    log_dir = config_dir / "logs"
    log_dir.mkdir(parents=True, exist_ok=True)

    original_handler_instance = NonBlockingFileHandler._instance
    original_mgr_handler = LoggerManager._file_handler
    NonBlockingFileHandler._instance = None
    fresh_handler = NonBlockingFileHandler()

    monkeypatch.setattr(settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(log_settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(log_settings, "DEBUG", False)
    monkeypatch.setattr(log_settings, "LOG_LEVEL", "INFO")
    monkeypatch.setattr(LoggerManager, "_file_handler", fresh_handler)
    monkeypatch.setenv("MOVIEPILOT_DISABLE_CONSOLE_LOG", "1")

    helper = LogHelper()
    helper.reset()
    register_record_sink(helper.record)
    _inspect_code_filename.cache_clear()

    def _compile_emitter(virtual_path: str, fn_name: str, msg: str, level: str = "info"):
        ns = {"logger": logger}
        code = f"def {fn_name}():\n    logger.{level}({msg!r})\n"
        exec(compile(code, virtual_path, "exec"), ns)  # pylint: disable=exec-used
        return ns[fn_name]

    try:
        emit_dl = _compile_emitter("/srv/app/chain/download.py", "emit_dl", "sub-triggered-download")
        emit_tr = _compile_emitter("/srv/app/chain/transfer.py", "emit_tr", "wf-triggered-transfer")
        emit_sr = _compile_emitter("/srv/app/chain/search.py", "emit_sr", "sub-triggered-search")
        emit_tmdb = _compile_emitter(
            "/srv/app/modules/themoviedb/tmdbapi.py", "emit_tmdb", "isolated-tmdb-info"
        )
        emit_ms = _compile_emitter(
            "/srv/app/chain/mediaserver.py", "emit_ms", "isolated-mediaserver-info"
        )
        emit_torrent_helper = _compile_emitter(
            "/srv/app/helper/torrent.py", "emit_torrent_helper", "isolated-torrent-filter-info"
        )

        with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=77, trace_id="cafe1234"):
            emit_dl()
            emit_sr()
            emit_tmdb()
            emit_ms()
            emit_torrent_helper()

        with log_context(scope=LogScope.WORKFLOW, workflow_id=5, trace_id="beef5678"):
            emit_tr()

        assert logger.flush(timeout=5.0) is True

        sub_log = (log_dir / "scopes" / "subscribe.log").read_text(encoding="utf-8")
        dl_log = (log_dir / "scopes" / "download.log").read_text(encoding="utf-8")
        sr_log = (log_dir / "scopes" / "search.log").read_text(encoding="utf-8")
        wf_log = (log_dir / "scopes" / "workflow.log").read_text(encoding="utf-8")
        tr_log = (log_dir / "scopes" / "transfer.log").read_text(encoding="utf-8")
        meta_log = (log_dir / "scopes" / "metadata.log").read_text(encoding="utf-8")
        ms_log = (log_dir / "scopes" / "mediaserver.log").read_text(encoding="utf-8")

        # 1. subscribe 上下文下的 download.py / search.py INFO 日志双写主板块与自身静态板块
        assert "sub-triggered-download" in sub_log
        assert "sub-triggered-download" in dl_log
        assert "sub=77|trace=cafe1234" in dl_log
        assert "sub-triggered-search" in sub_log
        assert "sub-triggered-search" in sr_log

        # 2. workflow 上下文下的 transfer.py INFO 日志双写 workflow.log 与 transfer.log
        assert "wf-triggered-transfer" in wf_log
        assert "wf-triggered-transfer" in tr_log
        assert "wf=5|trace=beef5678" in tr_log

        # 3. 高频隔离区（metadata / mediaserver / helper/torrent.py）维持隔离，不反向污染 subscribe.log
        assert "isolated-tmdb-info" in meta_log
        assert "isolated-tmdb-info" not in sub_log
        assert "isolated-mediaserver-info" in ms_log
        assert "isolated-mediaserver-info" not in sub_log
        assert "isolated-torrent-filter-info" in sr_log
        assert "isolated-torrent-filter-info" not in sub_log
    finally:
        fresh_handler.shutdown()
        LoggerManager._file_handler = original_mgr_handler
        NonBlockingFileHandler._instance = original_handler_instance
        helper.reset()
        register_record_sink(helper.record)
        _inspect_code_filename.cache_clear()

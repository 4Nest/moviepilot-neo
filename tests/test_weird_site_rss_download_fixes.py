"""站点、RSS、种子下载、熔断器、过滤引擎与下载链综合回归测试（离线零外网）。"""

import asyncio
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta
from pathlib import Path
import time
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

import pytest

from app.chain import ChainBase
from app.chain import download as download_module
from app.chain import search as search_module
from app.chain import torrents as torrents_module
from app.chain._subscribe_state import compute_download_facts_update
from app.chain.download import (
    DOWNLOAD_FAILURE_PROBE_TTL_SECONDS,
    DOWNLOAD_FAILURE_TRANSIENT_TTL_SECONDS,
    DownloadChain,
)
from app.chain.search import SearchChain
from app.chain.torrents import TorrentsChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper import rss as rss_module
from app.helper import torrent as torrent_module
from app.helper.rss import RssHelper, is_rss_expired_text, normalize_rss_link
from app.helper.site import SiteHealthSentinel, SitesHelper
from app.helper.torrent import (
    TorrentHelper,
    is_expiring_download_url,
    select_torrent_files,
    validate_torrent_bencode,
)
from app.modules.filter import FilterModule
from app.modules.indexer import IndexerModule
from app.modules.indexer.spider.mikan import MikanSpider
from app.schemas import NotExistMediaInfo
from app.schemas.types import MediaType
from app.utils import rust_accel
from app.utils.http import RequestUtils, mask_url_credentials


def _bencode_bytes(data: bytes) -> bytes:
    """编码单个 bencode 字节串。"""
    return f"{len(data)}:".encode("ascii") + data


def _build_valid_torrent_bytes(name: str = "Demo.S01E01.1080p.mkv") -> bytes:
    """构造最小合法单文件 .torrent bencode 字节流。"""
    name_bytes = name.encode("utf-8")
    pieces = b"01234567890123456789"
    info_dict = (
        b"d"
        + _bencode_bytes(b"length") + b"i1048576e"
        + _bencode_bytes(b"name") + _bencode_bytes(name_bytes)
        + _bencode_bytes(b"piece length") + b"i16384e"
        + _bencode_bytes(b"pieces") + _bencode_bytes(pieces)
        + b"e"
    )
    return b"d" + _bencode_bytes(b"info") + info_dict + b"e"


class _FakeResponse:
    """轻量离线 HTTP 响应替身。"""

    def __init__(
        self,
        status_code: int = 200,
        content: bytes = b"",
        headers: dict = None,
        text: str = None,
        reason: str = "OK",
        encoding: str = None,
        apparent_encoding: str = None,
    ):
        self.status_code = status_code
        self.content = content
        self.headers = headers or {}
        self.text = text if text is not None else content.decode("utf-8", errors="replace")
        self.reason = reason
        self.encoding = encoding
        self.apparent_encoding = apparent_encoding


# ----------------------------------------------------------------------
# 1. 种子下载安全校验、重定向死循环与黑名单分级（P0/P1 + UP-10 + UP-11）
# ----------------------------------------------------------------------


@pytest.mark.parametrize(
    "payload",
    [
        b"<html><body><h1>\xe8\xaf\xb7\xe5\x85\x88\xe7\x99\xbb\xe5\xbd\x95</h1></body></html>",
        b"<html><body>H&R \xe8\xad\xa6\xe5\x91\x8a\xef\xbc\x9a\xe7\xa7\x8d\xe5\xad\x90\xe4\xb8\x8d\xe5\xad\x98\xe5\x9c\xa8</body></html>",
        b"d4:infod4:name10:broken",
        b"de",
        b"d4:infodee",
        b"l" * 3000 + b"e" * 3000,
        b"d1:a" * 3000 + b"0:" + b"e" * 3000,
    ],
)
def test_download_torrent_rejects_html_hr_truncated_empty_and_deep_bencode(monkeypatch, payload):
    """HTML 登录页、H&R 警告、截断字节、空字典及 3000 层嵌套炸弹必须被彻底拦截，不得透传给下载器。"""
    cache = MagicMock()
    cache.get.return_value = None
    monkeypatch.setattr(torrent_module, "FileCache", lambda: cache)
    monkeypatch.setattr(
        TorrentHelper,
        "_request_torrent",
        staticmethod(lambda **_kwargs: _FakeResponse(status_code=200, content=payload)),
    )

    with pytest.raises(ValueError):
        validate_torrent_bencode(payload)

    helper = TorrentHelper()
    _path, content, folder, files, err = helper.download_torrent("https://tracker.example/dl.php?id=101")
    assert content is None
    assert folder == ""
    assert files == []
    assert "种子数据有误" in err
    cache.set.assert_not_called()


def test_download_torrent_accepts_valid_bencode_torrent(monkeypatch):
    """合法单文件 bencode 种子应正常解析文件列表并写入缓存。"""
    raw = _build_valid_torrent_bytes("Valid.Show.S01E01.mkv")
    cache = MagicMock()
    cache.get.return_value = None
    monkeypatch.setattr(torrent_module, "FileCache", lambda: cache)
    monkeypatch.setattr(
        TorrentHelper,
        "_request_torrent",
        staticmethod(lambda **_kwargs: _FakeResponse(status_code=200, content=raw)),
    )

    helper = TorrentHelper()
    _path, content, folder, files, err = helper.download_torrent("https://tracker.example/dl.php?id=102")
    assert content == raw
    assert folder == ""
    assert files == ["Valid.Show.S01E01.mkv"]
    assert err == ""
    cache.set.assert_called_once()


def test_download_torrent_redirect_edge_cases(monkeypatch):
    """301/302/307/308 重定向应防缺 Location KeyError、防自环死循环、支持相对路径与跳 magnet。"""
    cache = MagicMock()
    cache.get.return_value = None
    monkeypatch.setattr(torrent_module, "FileCache", lambda: cache)
    helper = TorrentHelper()

    # (a) 302 缺 Location 不抛 KeyError
    monkeypatch.setattr(
        TorrentHelper,
        "_request_torrent",
        staticmethod(lambda **_kwargs: _FakeResponse(status_code=302, headers={})),
    )
    _p, content, _f, _fl, err = helper.download_torrent("https://tracker.example/missing-loc")
    assert content is None
    assert "缺少目标地址" in err

    # (b) 302 自环受跳数上限保护，最多请求 1 + 5 次
    loop_calls = []

    def self_loop(**kwargs):
        """模拟无限自环 302 重定向。"""
        loop_calls.append(kwargs["url"])
        return _FakeResponse(status_code=302, headers={"Location": kwargs["url"]})

    monkeypatch.setattr(TorrentHelper, "_request_torrent", staticmethod(self_loop))
    _p, content, _f, _fl, err = helper.download_torrent("https://tracker.example/self-loop")
    assert content is None
    assert "重定向次数过多" in err
    assert len(loop_calls) == 6

    # (c) 302 相对路径经 urljoin 拼接后成功下载
    valid_raw = _build_valid_torrent_bytes("Relative.S01E02.mkv")
    seen_urls = []

    def relative_redirect(**kwargs):
        """首跳返回相对路径，次跳返回合法种子。"""
        seen_urls.append(kwargs["url"])
        if len(seen_urls) == 1:
            return _FakeResponse(status_code=302, headers={"location": "/download.php?id=999"})
        return _FakeResponse(status_code=200, content=valid_raw)

    monkeypatch.setattr(TorrentHelper, "_request_torrent", staticmethod(relative_redirect))
    _p, content, _f, files, err = helper.download_torrent("https://tracker.example/go/1")
    assert seen_urls == ["https://tracker.example/go/1", "https://tracker.example/download.php?id=999"]
    assert content == valid_raw
    assert files == ["Relative.S01E02.mkv"]
    assert err == ""

    # (d) 307/308 跳转 magnet: 正常返回磁力链且不拉黑
    for status_code in (307, 308):
        magnet = f"magnet:?xt=urn:btih:{status_code}abcdef"
        monkeypatch.setattr(
            TorrentHelper,
            "_request_torrent",
            staticmethod(
                lambda sc=status_code, mag=magnet, **_kwargs: _FakeResponse(
                    status_code=sc, headers={"Location": mag}
                )
            ),
        )
        helper.add_invalid = MagicMock()
        _p, content, _f, _fl, _err = helper.download_torrent(f"https://tracker.example/m/{status_code}")
        assert content == magnet
        helper.add_invalid.assert_not_called()


@pytest.mark.parametrize("status_code", [502, 503, 504])
def test_download_torrent_transient_5xx_not_blacklisted(monkeypatch, status_code):
    """瞬态 HTTP 502/503/504 不得写入 24h _invalid_torrents 黑名单。"""
    cache = MagicMock()
    cache.get.return_value = None
    monkeypatch.setattr(torrent_module, "FileCache", lambda: cache)
    monkeypatch.setattr(
        TorrentHelper,
        "_request_torrent",
        staticmethod(lambda **_kwargs: _FakeResponse(status_code=status_code)),
    )
    helper = TorrentHelper()
    url = f"https://tracker.example/transient/{status_code}"
    helper.remove_invalid(url)

    _p, content, _f, _fl, err = helper.download_torrent(url)
    assert content is None
    assert str(status_code) in err
    assert helper.is_invalid(url) is False


def test_is_expiring_download_url_disables_blacklist_and_refreshes_once(monkeypatch):
    """TTG /dl/{id}/{auth} 与 t+sign 链接应识别为短时签名链接，不拉黑且支持刷新重试。"""
    ttg_url = "https://totheglory.im/dl/123456/deadbeefauth001"
    signed_url = "https://site.example/download.php?id=88&t=1700000000&sign=abcdef123456"
    static_url = "https://site.example/download.php?id=88"

    assert is_expiring_download_url(ttg_url) is True
    assert is_expiring_download_url(signed_url) is True
    assert is_expiring_download_url(static_url) is False

    # 底层 TorrentHelper 即使收到 403 也不应将短时签名链接写入黑名单
    cache = MagicMock()
    cache.get.return_value = None
    monkeypatch.setattr(torrent_module, "FileCache", lambda: cache)
    monkeypatch.setattr(
        TorrentHelper,
        "_request_torrent",
        staticmethod(lambda **_kwargs: _FakeResponse(status_code=403)),
    )
    helper = TorrentHelper()
    helper.remove_invalid(ttg_url)
    _p, content, _f, _fl, _err = helper.download_torrent(ttg_url, cache_invalid=True)
    assert content is None
    assert helper.is_invalid(ttg_url) is False

    # DownloadChain 资源键应剥离动态 auth 保持稳定，且 403 刷新后二次尝试成功
    torrent = TorrentInfo(
        title="Demo.Show.S01E01",
        enclosure=ttg_url,
        site_name="TTG",
    )
    assert DownloadChain._torrent_resource_key(torrent) == "totheglory.im:dl=123456"

    valid_raw = _build_valid_torrent_bytes("Demo.Show.S01E01.mkv")
    fresh_url = "https://totheglory.im/dl/123456/freshnewauth999"
    helper_calls = []

    def fake_helper_download(_self, url, **kwargs):
        """首次旧签名失败，刷新后新签名成功。"""
        helper_calls.append((url, kwargs.get("cache_invalid")))
        if url == ttg_url:
            return Path("a.torrent"), None, "", [], "下载种子出错，状态码：403"
        return Path("b.torrent"), valid_raw, "", ["Demo.Show.S01E01.mkv"], ""

    monkeypatch.setattr(TorrentHelper, "download_torrent", fake_helper_download)
    chain = DownloadChain.__new__(DownloadChain)
    chain._refresh_expiring_download_url = MagicMock(return_value=fresh_url)
    chain.post_message = MagicMock()

    content, _folder, files = chain.download_torrent(torrent)
    assert content == valid_raw
    assert files == ["Demo.Show.S01E01.mkv"]
    assert helper_calls == [(ttg_url, False), (fresh_url, False)]
    chain.post_message.assert_not_called()


def test_download_torrent_probe_silences_notification_and_uses_short_ttl(monkeypatch):
    """集数探测调用应关闭通知/重试/黑名单，并将失败冷却缩短为探测级瞬时冷却。"""
    recorded_cache_flags = []

    def fake_helper_download(_self, url=None, **kwargs):
        """记录 cache_invalid 并模拟种子解析失败。"""
        assert url
        recorded_cache_flags.append(kwargs.get("cache_invalid"))
        return Path("x.torrent"), None, "", [], "种子数据有误，请确认链接是否正确"

    monkeypatch.setattr(TorrentHelper, "download_torrent", fake_helper_download)
    chain = DownloadChain.__new__(DownloadChain)
    chain.post_message = MagicMock()
    errors = []

    torrent = TorrentInfo(
        title="Probe.Show.S01",
        enclosure="https://site.example/download.php?id=500",
        site_name="TestSite",
    )
    content, _folder, _files = chain.download_torrent(
        torrent,
        on_failure=errors.append,
        retry=False,
        notify=False,
    )
    assert content is None
    assert recorded_cache_flags == [False]
    chain.post_message.assert_not_called()
    assert errors == ["种子数据有误，请确认链接是否正确"]
    assert DownloadChain._download_failure_ttl("种子数据有误", episode_probe=True) == DOWNLOAD_FAILURE_PROBE_TTL_SECONDS
    assert DOWNLOAD_FAILURE_PROBE_TTL_SECONDS < DOWNLOAD_FAILURE_TRANSIENT_TTL_SECONDS


def test_batch_download_multi_season_populates_selected_episodes_and_full_coverage(monkeypatch):
    """阶段一多季包下载成功后必须填充 selected_episodes、episode_list 与 confirmed_full_coverage。"""
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)
    monkeypatch.setattr(
        download_module.TorrentHelper,
        "sort_torrents",
        staticmethod(lambda contexts: contexts),
    )
    monkeypatch.setattr(
        download_module.TorrentHelper,
        "get_torrent_season_episodes",
        staticmethod(lambda _files, custom_words=None: {1: {1, 2}, 2: {1, 2}}),
    )

    meta = MetaInfo("MultiSeason.Show.S01-S02.1080p.WEB-DL")
    media = MediaInfo(type=MediaType.TV, title="MultiSeason Show", year="2025", tmdb_id=4201)
    torrent = TorrentInfo(
        title="MultiSeason.Show.S01-S02.1080p.WEB-DL",
        enclosure="https://site.example/dl/multi.torrent",
        site_name="TestSite",
        pri_order=95,
    )
    context = Context(meta_info=meta, media_info=media, torrent_info=torrent)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(
        return_value=(b"multi-bytes", "MultiSeason", ["S01E01.mkv", "S01E02.mkv", "S02E01.mkv", "S02E02.mkv"])
    )
    chain.download_single = MagicMock(return_value="multi-hash-1")

    no_exists = {
        4201: {
            1: NotExistMediaInfo(season=1, episodes=[], total_episode=2, start_episode=1),
            2: NotExistMediaInfo(season=2, episodes=[], total_episode=2, start_episode=1),
        }
    }
    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == [context]
    assert lefts == {}
    assert context.selected_episodes == [1, 2]
    assert context.meta_info.episode_list == [1, 2]
    assert context.confirmed_full_coverage is True
    assert chain.download_torrent.call_args.kwargs["retry"] is False
    assert chain.download_torrent.call_args.kwargs["notify"] is False

    # 下游订阅事实结算应能据此算出完整覆盖集数与 note
    subscribe = SimpleNamespace(
        type=MediaType.TV.value,
        tmdbid=4201,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="4201",
        season=1,
        total_episode=2,
        start_episode=1,
        note=[],
        episode_priority={},
        best_version=0,
        best_version_full=0,
        current_priority=None,
    )
    update_data, covered, _priorities, _used_fallback = compute_download_facts_update(subscribe, downloads)
    assert covered == [1, 2]
    assert update_data["note"] == [1, 2]


def test_batch_download_movie_dedup_keeps_cd1_and_cd2_parts(monkeypatch):
    """拆碟电影 CD1 与 CD2 必须各自下载不被去重跳过，重复 CD1 仍应去重。"""
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)
    monkeypatch.setattr(
        download_module.TorrentHelper,
        "sort_torrents",
        staticmethod(lambda contexts: contexts),
    )

    media = MediaInfo(type=MediaType.MOVIE, title="拆碟电影", year="2024", tmdb_id=7788)
    ctx_cd1 = Context(
        meta_info=MetaInfo("Split.Movie.2024.CD1.1080p.BluRay"),
        media_info=media,
        torrent_info=TorrentInfo(title="Split.Movie.2024.CD1.1080p.BluRay", site_name="S1"),
    )
    ctx_cd1_dup = Context(
        meta_info=MetaInfo("Split.Movie.2024.CD1.1080p.WEB-DL"),
        media_info=media,
        torrent_info=TorrentInfo(title="Split.Movie.2024.CD1.1080p.WEB-DL", site_name="S2"),
    )
    ctx_cd2 = Context(
        meta_info=MetaInfo("Split.Movie.2024.CD2.1080p.BluRay"),
        media_info=media,
        torrent_info=TorrentInfo(title="Split.Movie.2024.CD2.1080p.BluRay", site_name="S1"),
    )

    # sort_group_torrents 也应区分 part
    grouped = TorrentHelper().sort_group_torrents([ctx_cd1, ctx_cd1_dup, ctx_cd2])
    assert [c.torrent_info.title for c in grouped] == [
        "Split.Movie.2024.CD1.1080p.BluRay",
        "Split.Movie.2024.CD2.1080p.BluRay",
    ]

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_single = MagicMock(side_effect=["hash-cd1", "hash-cd2"])
    downloads, _lefts = chain.batch_download(contexts=[ctx_cd1, ctx_cd1_dup, ctx_cd2])
    assert [c.torrent_info.title for c in downloads] == [
        "Split.Movie.2024.CD1.1080p.BluRay",
        "Split.Movie.2024.CD2.1080p.BluRay",
    ]


def test_download_single_magnet_records_distinct_stable_history_paths(monkeypatch):
    """无 .torrent 文件清单的磁力链任务应按 hash 写入稳定且互不碰撞的 DownloadHistory.path。"""
    recorded_paths = []

    class _FakeHistoryOper:
        """捕获落库的下载历史路径。"""

        def add(self, **kwargs):
            """记录历史 path。"""
            recorded_paths.append(kwargs["path"])

        def add_files(self, _files):
            """空实现占位。"""

    monkeypatch.setattr(download_module, "DownloadHistoryOper", _FakeHistoryOper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)
    monkeypatch.setattr(
        download_module.MediaChain,
        "supplement_tmdb_info",
        lambda _self, media, _meta: media,
    )

    media = MediaInfo(type=MediaType.TV, title="Magnet Show", year="2025", tmdb_id=9901)
    for task_hash in ("aaaa1111bbbb2222", "cccc3333dddd4444"):
        ctx = Context(
            meta_info=MetaInfo("Magnet.Show.S01E01.1080p"),
            media_info=media,
            torrent_info=TorrentInfo(
                title=f"Magnet.Show.{task_hash}",
                enclosure=f"magnet:?xt=urn:btih:{task_hash}",
                site_name="BT",
            ),
        )
        chain = DownloadChain.__new__(DownloadChain)
        chain.eventmanager = MagicMock()
        chain.post_message = MagicMock()
        chain._resolve_media_download_dir = MagicMock(return_value=("local", Path("/downloads/TV"), ""))
        chain.download = MagicMock(return_value=("qBittorrent", task_hash, "Original", ""))
        result_hash = chain.download_single(
            context=ctx,
            torrent_content=f"magnet:?xt=urn:btih:{task_hash}",
        )
        assert result_hash == task_hash

    assert recorded_paths == [
        "/downloads/TV/aaaa1111bbbb2222",
        "/downloads/TV/cccc3333dddd4444",
    ]
    assert len(set(recorded_paths)) == 2


# ----------------------------------------------------------------------
# 2. RSS 解析、编码错配、凭据日志与 faqlink 误入库修复（P0/P1/P2 + UP-12）
# ----------------------------------------------------------------------


@pytest.mark.parametrize("engine", ["python", "rust"])
def test_rss_extended_attrs_aligned_by_identity_not_index(monkeypatch, engine):
    """前置畸形缺标题 <item> 被跳过后，后续条目的 torznab:attr 不得发生下标错位。"""
    if engine == "rust" and not rust_accel.is_available():
        pytest.skip("moviepilot_rust 扩展未安装")
    xml = """<?xml version="1.0" encoding="utf-8"?>
    <rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
      <channel>
        <item>
          <link>https://mock.pt/details.php?id=11</link>
          <enclosure url="https://mock.pt/dl.php?id=11" length="1000"/>
          <torznab:attr name="seeders" value="11"/>
          <torznab:attr name="downloadvolumefactor" value="1"/>
          <torznab:attr name="imdb" value="tt0000011"/>
        </item>
        <item>
          <title>Target.Show.S01E01.1080p.WEB-DL</title>
          <link>https://mock.pt/details.php?id=222</link>
          <enclosure url="https://mock.pt/dl.php?id=222" length="2048000"/>
          <torznab:attr name="seeders" value="222"/>
          <torznab:attr name="downloadvolumefactor" value="0"/>
          <torznab:attr name="imdb" value="tt0000222"/>
        </item>
      </channel>
    </rss>"""
    response = _FakeResponse(status_code=200, content=xml.encode("utf-8"), text=xml)
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_args, **_kwargs: response)
    if engine == "python":
        monkeypatch.setattr(rss_module.rust_accel, "parse_rss_items", lambda *_args, **_kwargs: None)
    else:
        monkeypatch.setattr(rss_module.settings, "RUST_ACCEL", True)

    items = RssHelper().parse("https://mock.pt/torrentrss.php")
    assert len(items) == 1
    assert items[0]["title"] == "Target.Show.S01E01.1080p.WEB-DL"
    assert items[0]["seeders"] == 222
    assert items[0]["downloadvolumefactor"] == 0.0
    assert items[0]["imdbid"] == "tt0000222"


def test_rss_parse_masks_credentials_in_error_logs(monkeypatch, caplog):
    """RssHelper.parse 在 HTTP 500、空响应及异常日志中严禁明文打印 passkey/apikey/token。"""
    secret_url = (
        "https://mock.pt/torrentrss.php?rows=50&passkey=SECRET_PASSKEY_999"
        "&apikey=SECRET_APIKEY_888&token=SECRET_TOKEN_777"
    )
    masked = mask_url_credentials(secret_url)
    assert "SECRET_PASSKEY_999" not in masked
    assert "SECRET_APIKEY_888" not in masked
    assert "SECRET_TOKEN_777" not in masked
    assert "rows=50" in masked

    logged_messages = []
    monkeypatch.setattr(rss_module.logger, "error", lambda msg, *_a, **_kw: logged_messages.append(str(msg)))

    # 1) HTTP 500
    monkeypatch.setattr(
        rss_module.RequestUtils,
        "get_res",
        lambda *_args, **_kwargs: _FakeResponse(status_code=500, content=b"error"),
    )
    assert RssHelper().parse(secret_url) is False

    # 2) 返回 None
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_args, **_kwargs: None)
    assert RssHelper().parse(secret_url) is False

    # 3) 请求抛异常并夹带完整 URL
    def raise_with_url(*_args, **_kwargs):
        """模拟包含原始 URL 的网络异常。"""
        raise RuntimeError(f"Failed fetching {secret_url}")

    monkeypatch.setattr(rss_module.RequestUtils, "get_res", raise_with_url)
    assert RssHelper().parse(secret_url) is False

    joined_logs = "\n".join(logged_messages)
    assert "SECRET_PASSKEY_999" not in joined_logs
    assert "SECRET_APIKEY_888" not in joined_logs
    assert "SECRET_TOKEN_777" not in joined_logs
    assert len(logged_messages) >= 3


def test_extract_rss_link_blocks_non_rss_faqlinks_and_accepts_valid_rss():
    """默认 faqlink XPath 必须拦截 attendance.php/api_docs.php/faq.php/rules.php，只提取合法 RSS。"""
    bad_html = """
    <html><body>
      <a class="faqlink" href="faq.php">FAQ</a>
      <a class="faqlink" href="rules.php">Rules</a>
      <a class="faqlink" href="api_docs.php">API Docs</a>
      <a class="faqlink" href="attendance.php">签到</a>
    </body></html>
    """
    assert RssHelper._extract_rss_link(bad_html, "https://ubits.club/getrss.php", "//a[@class='faqlink']/@href") is None
    assert normalize_rss_link("attendance.php?passkey=abc", "https://ubits.club/getrss.php", broad=False) is None
    assert normalize_rss_link("api_docs.php", "https://hdarea.club/getrss.php", broad=False) is None

    good_html = """
    <html><body>
      <a class="faqlink" href="torrentrss.php?rows=50&amp;passkey=validkey123">RSS</a>
      <a class="faqlink" href="attendance.php">签到</a>
    </body></html>
    """
    extracted = RssHelper._extract_rss_link(
        good_html,
        "https://ubits.club/getrss.php",
        "//a[@class='faqlink']/@href",
    )
    assert extracted == "https://ubits.club/torrentrss.php?rows=50&passkey=validkey123"


def test_is_rss_expired_text_handles_xhtml_login_with_encoding_declaration(monkeypatch):
    """带 <?xml encoding=...?> 的 XHTML 登录页不得抛 ValueError，应识别为过期并令 parse 返回 None。"""
    xhtml_login = (
        '<?xml version="1.0" encoding="utf-8"?>'
        '<html xmlns="http://www.w3.org/1999/xhtml">'
        '<body><form action="/takelogin.php"><input type="password" name="password"/></form></body>'
        '</html>'
    )
    assert is_rss_expired_text(xhtml_login) is True

    response = _FakeResponse(status_code=200, content=xhtml_login.encode("utf-8"), text=xhtml_login)
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_args, **_kwargs: response)
    assert RssHelper().parse("https://mock.pt/torrentrss.php") is None


@pytest.mark.parametrize("declared_encoding", ["GBK", "Shift-JIS", "ISO-8859-1"])
@pytest.mark.parametrize("engine", ["python", "rust"])
def test_rss_encoding_mismatch_utf8_content_parses_cleanly(monkeypatch, declared_encoding, engine):
    """声明为 GBK/Shift-JIS/ISO-8859-1 但实际为 UTF-8 中文/日文时，Rust 与 Python 均应无乱码解析。"""
    if engine == "rust" and not rust_accel.is_available():
        pytest.skip("moviepilot_rust 扩展未安装")
    expected_title = "三体 测试 日本語テスト 2026 1080p"
    xml = (
        f'<?xml version="1.0" encoding="{declared_encoding}"?>'
        f"<rss><channel><item><title>{expected_title}</title>"
        "<link>https://mock.pt/details.php?id=7</link>"
        '<enclosure url="https://mock.pt/dl.php?id=7" length="2048"/>'
        "</item></channel></rss>"
    )
    raw = xml.encode("utf-8")
    response = _FakeResponse(
        status_code=200,
        content=raw,
        text=raw.decode("iso-8859-1"),
        encoding="ISO-8859-1",
        apparent_encoding="ISO-8859-1",
    )
    decoded = RequestUtils.get_decoded_xml_content(response, performance_mode=False)
    assert expected_title in decoded

    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_args, **_kwargs: response)
    if engine == "python":
        monkeypatch.setattr(rss_module.rust_accel, "parse_rss_items", lambda *_args, **_kwargs: None)
    else:
        monkeypatch.setattr(rss_module.settings, "RUST_ACCEL", True)

    items = RssHelper().parse("https://mock.pt/torrentrss.php")
    assert len(items) == 1
    assert items[0]["title"] == expected_title


@pytest.mark.parametrize("engine", ["python", "rust"])
def test_rss_torznab_commas_negative_length_control_chars_and_rfc2822(monkeypatch, engine):
    """验证千分位逗号属性、负 length 钳制为 0、控制字符清洗与星期几写错的 RFC2822 日期容错。"""
    if engine == "rust" and not rust_accel.is_available():
        pytest.skip("moviepilot_rust 扩展未安装")
    # 2026-01-01 实为 Thu，此处故意写错为 Mon 验证双端容错
    xml = (
        '<?xml version="1.0" encoding="utf-8"?>'
        '<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel>'
        "<item>"
        "<title>Clean\x00Title\x0b2026 1080p</title>"
        "<link>https://mock.pt/details.php?id=1</link>"
        '<enclosure url="https://mock.pt/dl.php?id=1" length="-1"/>'
        "<pubDate>Mon, 01 Jan 2026 12:00:00 +0800</pubDate>"
        '<torznab:attr name="seeders" value="1,234"/>'
        '<torznab:attr name="leechers" value="5,678"/>'
        '<torznab:attr name="size" value="1,073,741,824"/>'
        "</item>"
        "<item>"
        "<title>NegativeSizeOnly 2026 1080p</title>"
        "<link>https://mock.pt/details.php?id=2</link>"
        '<enclosure url="https://mock.pt/dl.php?id=2" length="-1"/>'
        "</item>"
        "</channel></rss>"
    )
    response = _FakeResponse(status_code=200, content=xml.encode("utf-8"), text=xml)
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_args, **_kwargs: response)
    if engine == "python":
        monkeypatch.setattr(rss_module.rust_accel, "parse_rss_items", lambda *_args, **_kwargs: None)
    else:
        monkeypatch.setattr(rss_module.settings, "RUST_ACCEL", True)

    items = RssHelper().parse("https://mock.pt/torrentrss.php")
    assert len(items) == 2
    first, second = items
    assert "\x00" not in first["title"] and "\x0b" not in first["title"]
    assert first["title"] == "CleanTitle2026 1080p"
    assert first["seeders"] == 1234
    assert first["peers"] == 5678
    assert first["size"] == 1073741824
    assert first["pubdate"] != "" and first["pubdate"] is not None
    assert second["size"] == 0


@pytest.mark.parametrize(
    ("cjk_title", "release_line"),
    [
        ("地球脉动 HDR10Plus BBC 纪录片", "Planet.Earth.III.2023.2160p.WEB-DL.H265.HDR10Plus-FRDS"),
        ("绝命毒师 AMC 全集", "Breaking.Bad.S01.2008.1080p.BluRay.x265-FRDS"),
        ("荒野求生 Discovery 1080p", "Man.vs.Wild.S01.2006.1080p.WEB-DL.H264-FRDS"),
        ("末日孤舰 TNT 剧集", "The.Last.Ship.S01.2014.1080p.BluRay.x264-FRDS"),
        ("维京传奇 History 1080p", "Vikings.S01.2013.1080p.BluRay.x265-FRDS"),
    ],
)
def test_keepfrds_extracts_release_title_with_hdr10plus_and_networks(cjk_title, release_line):
    """keepfrds 提取规则应覆盖 HDR10Plus 以及 BBC/AMC/Discovery/TNT/History 出品方词。"""
    extracted = RssHelper._extract_release_title_from_description(cjk_title, release_line)
    assert extracted == release_line


# ----------------------------------------------------------------------
# 3. SiteHealthSentinel 熔断 + MikanSpider 复活 + SitesHelper + TorrentsChain 去重
# ----------------------------------------------------------------------


def test_sentinel_release_half_open_prevents_concurrent_thundering_herd(monkeypatch):
    """release_half_open 释放占位后必须保留半开护栏，4 线程并发仍只放行 1 个试探令牌。"""
    SiteHealthSentinel.reset_for_tests()
    try:
        monkeypatch.setattr("app.helper.site.time.time", lambda: 1000.0)
        for _ in range(3):
            SiteHealthSentinel.record_failure("herd.example.com", "timeout")

        # 冷却到期进入半开占位，随即未发请求释放
        monkeypatch.setattr("app.helper.site.time.time", lambda: 3000.0)
        assert SiteHealthSentinel.is_circuit_open("herd.example.com") == (False, None)
        SiteHealthSentinel.release_half_open("herd.example.com")

        # 4 线程并发尝试获取半开令牌，必须严格只放行 1 个
        with ThreadPoolExecutor(max_workers=4) as pool:
            results = list(
                pool.map(lambda _i: SiteHealthSentinel.is_circuit_open("herd.example.com"), range(4))
            )
        allowed_count = sum(1 for is_open, _until in results if not is_open)
        blocked_count = sum(1 for is_open, _until in results if is_open)
        assert allowed_count == 1
        assert blocked_count == 3
    finally:
        SiteHealthSentinel.reset_for_tests()


def test_sites_helper_build_indexer_preserves_template_public_false():
    """数据库站点 public=None 时，_build_indexer 必须保留模板中的 public=False。"""
    source_map = {
        "hdwing.org": {
            "id": "hdwing",
            "name": "HDWinG",
            "domain": "https://hdwing.org/",
            "public": False,
            "parser": "HDWing",
        }
    }
    fake_site = SimpleNamespace(
        url="https://hdwing.org/",
        to_dict=lambda: {"id": 5, "name": "HDWinG", "domain": "hdwing.org", "public": None},
    )
    entry = SitesHelper._build_indexer("hdwing.org", site=fake_site, source_map=source_map)
    assert entry["public"] is False
    assert entry["domain"] == "https://hdwing.org/"


def test_indexer_search_check_releases_half_open_on_rate_limit_cooldown(monkeypatch):
    """__search_check 在站点流控冷却拦截前必须释放半开令牌，避免锁死站点 120s。"""
    SiteHealthSentinel.reset_for_tests()
    try:
        monkeypatch.setattr("app.helper.site.time.time", lambda: 1000.0)
        for _ in range(3):
            SiteHealthSentinel.record_failure("cool.example.com", "502")

        monkeypatch.setattr("app.helper.site.time.time", lambda: 3000.0)
        site = {"name": "CoolSite", "domain": "https://cool.example.com/", "parser": None}

        # 首次命中流控冷却
        monkeypatch.setattr(
            "app.modules.indexer.SitesHelper",
            lambda: SimpleNamespace(check=lambda _domain: (True, "触发流控")),
        )
        assert IndexerModule._IndexerModule__search_check(site) is False

        # 流控解除后，立即可获得半开试探令牌而不必空等 120s
        monkeypatch.setattr(
            "app.modules.indexer.SitesHelper",
            lambda: SimpleNamespace(check=lambda _domain: (False, "")),
        )
        assert IndexerModule._IndexerModule__search_check(site) is True
    finally:
        SiteHealthSentinel.reset_for_tests()


def test_mikan_spider_uses_classic_rss_for_empty_keyword(monkeypatch):
    """MikanSpider 无关键词或空白浏览必须走 /RSS/Classic，有关键词走 /RSS/Search。"""
    sample_xml = b"""<?xml version="1.0" encoding="utf-8"?>
    <rss version="2.0"><channel><item>
      <title>[Sub] Anime - 01 [1080p]</title>
      <link>https://mikanani.me/Home/Episode/abc123</link>
      <enclosure url="https://mikanani.me/Download/2026/abc123.torrent" length="512000"/>
    </item></channel></rss>"""

    sync_requests = []

    def fake_sync_get(_self, url, params=None):
        """记录同步请求 URL 与参数。"""
        sync_requests.append((url, params))
        return _FakeResponse(status_code=200, content=sample_xml)

    monkeypatch.setattr("app.modules.indexer.spider.mikan.RequestUtils.get_res", fake_sync_get)
    spider = MikanSpider({"name": "MiKan", "domain": "https://mikanani.me/"})

    err, items = spider.search(keyword=None)
    assert err is False and len(items) == 1
    err2, items2 = spider.search(keyword="   ")
    assert err2 is False and len(items2) == 1
    err3, items3 = spider.search(keyword="Frieren")
    assert err3 is False and len(items3) == 1

    assert sync_requests == [
        ("https://mikanani.me/RSS/Classic", {}),
        ("https://mikanani.me/RSS/Classic", {}),
        ("https://mikanani.me/RSS/Search", {"searchstr": "Frieren"}),
    ]

    async_requests = []

    async def fake_async_get(_self, url, params=None):
        """记录异步请求 URL 与参数。"""
        async_requests.append((url, params))
        return _FakeResponse(status_code=200, content=sample_xml)

    monkeypatch.setattr("app.modules.indexer.spider.mikan.AsyncRequestUtils.get_res", fake_async_get)
    a_err, a_items = asyncio.run(spider.async_search(keyword=None))
    assert a_err is False and len(a_items) == 1
    assert async_requests == [("https://mikanani.me/RSS/Classic", {})]


def test_torrents_refresh_dedup_retains_same_title_with_different_enclosure_and_size(monkeypatch):
    """同站同标题空描述但不同体积和不同 enclosure 的种子不得被误去重。"""
    t1 = TorrentInfo(
        site=1,
        site_name="MockPT",
        title="Same.Title.2025.1080p",
        description="",
        enclosure="https://mock.pt/dl/1001",
        size=10 * 1024 * 1024 * 1024,
        pubdate="2026-01-01 10:00:00",
    )
    t2 = TorrentInfo(
        site=1,
        site_name="MockPT",
        title="Same.Title.2025.1080p",
        description="",
        enclosure="https://mock.pt/dl/1002",
        size=25 * 1024 * 1024 * 1024,
        pubdate="2026-01-01 09:00:00",
    )

    saved_cache = {}
    chain = TorrentsChain.__new__(TorrentsChain)
    chain.load_cache = MagicMock(return_value={})
    chain.save_cache = MagicMock(side_effect=lambda data, _file: saved_cache.update(data))
    chain.rss = MagicMock(return_value=[t1, t2])
    monkeypatch.setattr(torrents_module.SitesHelper, "get_indexers", lambda _self: [
        {"id": 1, "name": "MockPT", "domain": "https://mock.pt/", "rss": "https://mock.pt/rss"}
    ])
    monkeypatch.setattr(torrents_module.SystemConfigOper, "get", lambda _self, _key: None)
    monkeypatch.setattr(
        torrents_module.MediaChain,
        "recognize_by_meta",
        lambda _self, _meta, obtain_images=False: MediaInfo(title="Same Title", year="2025", tmdb_id=555),
    )

    result = chain.refresh(sites=[1], stype="rss")
    assert len(result["mock.pt"]) == 2
    assert {ctx.torrent_info.enclosure for ctx in result["mock.pt"]} == {
        "https://mock.pt/dl/1001",
        "https://mock.pt/dl/1002",
    }


# ----------------------------------------------------------------------
# 4. 过滤引擎、匹配消歧与 custom_words 透传（P0/P1 + UP-04b + UP-06 + Cat2/4/10）
# ----------------------------------------------------------------------


def test_filter_torrent_regex_safety_inf_nan_size_and_pubdate():
    """验证非法正则、ReDoS、空分支、inf/nan 阈值、严格 >/<-反区间体积、非数字体积及毫秒时间戳。"""
    torrent = TorrentInfo(
        title="a" * 500 + "!",
        description="test",
        size=500 * 1024 * 1024,
        seeders=0,
        pubdate=str(int((datetime.now() - timedelta(hours=5)).timestamp() * 1000)),
    )

    # 1) 非法正则不抛 re.error
    for field in ("include", "quality", "resolution", "effect"):
        assert TorrentHelper.filter_torrent(torrent, {field: "[unclosed"}) is False
    assert TorrentHelper.filter_torrent(torrent, {"exclude": "[unclosed"}) is True

    # 2) 嵌套量词 ReDoS 必须在毫秒级安全降级，绝不卡死线程
    for evil_pattern in (r"(a+)+$", r"(a|aa)+$", r"([a-zA-Z]+)*$"):
        start = time.monotonic()
        assert TorrentHelper.filter_torrent(torrent, {"include": evil_pattern}) is False
        assert time.monotonic() - start < 0.2

    # 3) 空分支正则 a||b 不全命中也不全排除
    normal_t = TorrentInfo(title="Something Else 1080p", description="", size=500 * 1024 * 1024)
    assert TorrentHelper.filter_torrent(normal_t, {"include": "foo||bar"}) is False
    assert TorrentHelper.filter_torrent(normal_t, {"exclude": "foo||bar"}) is True

    # 4) min_seeders / min_seeders_time 遇 inf/-inf/1e500/nan 不崩溃且不绕过限制
    for bad_val in ("inf", "-inf", "1e500", "nan"):
        assert TorrentHelper.filter_torrent(torrent, {"min_seeders": bad_val}) is True
    assert TorrentHelper.filter_torrent(torrent, {"min_seeders": 3, "min_seeders_time": "inf"}) is False

    # 5) 13 位毫秒级时间戳与浮点字符串时间戳正确触发 min_seeders
    assert TorrentHelper.filter_torrent(torrent, {"min_seeders": 3, "min_seeders_time": 2}) is False
    float_ts_torrent = TorrentInfo(
        title="Old.Show.S01E01",
        size=500 * 1024 * 1024,
        seeders=1,
        pubdate=f"{(datetime.now() - timedelta(hours=4)).timestamp():.3f}",
    )
    assert TorrentHelper.filter_torrent(float_ts_torrent, {"min_seeders": 5, "min_seeders_time": 2}) is False

    # 6) 体积反区间 10-5 归一、严格 > / < 与 >= / <=、nan/非数字 size 防御
    t_7mb = TorrentInfo(title="Test", size=7 * 1024 * 1024)
    assert TorrentHelper.filter_torrent(t_7mb, {"size": "10-5"}) is True
    t_500mb = TorrentInfo(title="Test", size=500 * 1024 * 1024)
    assert TorrentHelper.filter_torrent(t_500mb, {"size": ">500"}) is False
    assert TorrentHelper.filter_torrent(t_500mb, {"size": ">=500"}) is True
    assert TorrentHelper.filter_torrent(t_500mb, {"size": "<500"}) is False
    assert TorrentHelper.filter_torrent(t_500mb, {"size": "<=500"}) is True
    assert TorrentHelper.filter_torrent(t_500mb, {"size": ">nan"}) is True
    assert TorrentHelper.filter_torrent(t_500mb, {"size": "nan-10"}) is True

    # 非数字 TorrentInfo.size 安全降级不抛 ValueError
    weird_size = SimpleNamespace(
        title="Weird", description="", labels=[], volume_factor="", size="not-a-number", seeders=5, pubdate=None
    )
    assert TorrentHelper.filter_torrent(weird_size, {"size": "0-100"}) is True


def test_match_torrent_tmdb_type_conflict_english_punct_and_three_body_disambiguation(monkeypatch):
    """验证 TMDBID 跨类型拦截、带标点英文词过滤与无年份副标题同名剧集消歧。"""
    # (a) UP-04b: 电影 tmdb_id=100 与 TV [tmdbid=100] 不得跨类型命中
    movie_100 = MediaInfo(type=MediaType.MOVIE, title="Movie 100", year="2023", tmdb_id=100)
    tv_meta_100 = MetaInfo("Some.Show.S01E01.1080p")
    tv_meta_100.tmdbid = 100
    tv_meta_100.type = MediaType.TV
    torrent_100 = TorrentInfo(title="Some.Show.S01E01.1080p", site_name="S1")
    assert TorrentHelper.match_torrent(movie_100, tv_meta_100, torrent_100) is False

    # (b) UP-06: 单英文词电影 Dream (2023) 不得被带标点的 Chasing My Dream! 2023 误匹配
    dream_movie = MediaInfo(type=MediaType.MOVIE, title="Dream", original_title="Dream", year="2023")
    unrelated = TorrentInfo(title="Chasing My Dream! 2023 1080p WEB-DL", description="Chasing My Dream!", site_name="S1")
    unrelated_meta = MetaInfo(unrelated.title, unrelated.description)
    assert TorrentHelper.match_torrent(dream_movie, unrelated_meta, unrelated) is False

    # (c) Cat2: 美版《3 Body Problem》无年份 + 副标题《三体 第1集》匹配中版《三体 (2023)》必须触发年份消歧并拦截
    cn_three_body = MediaInfo(
        source="themoviedb",
        media_id="202301",
        tmdb_id=202301,
        title="三体",
        original_title="三体",
        names=["Three-Body", "三体"],
        type=MediaType.TV,
        year="2023",
        season_years={1: "2023"},
    )
    us_three_body = MediaInfo(
        source="themoviedb",
        media_id="202401",
        tmdb_id=202401,
        title="三体",
        original_title="3 Body Problem",
        names=["3 Body Problem", "三体"],
        type=MediaType.TV,
        year="2024",
    )
    us_torrent = TorrentInfo(
        title="3.Body.Problem.S01E01.1080p.NF.WEB-DL",
        description="三体 第1集",
        site_name="MockPT",
        category=MediaType.TV.value,
    )
    us_meta = MetaInfo(us_torrent.title, us_torrent.description)
    assert TorrentHelper.match_torrent(cn_three_body, us_meta, us_torrent) is True
    assert TorrentHelper.requires_identity_disambiguation(cn_three_body, us_meta, us_torrent) is True

    # 端到端走 SearchChain.__parse_result 确认拦截串台
    media_chain = MagicMock()
    media_chain.recognize_by_meta.return_value = us_three_body
    monkeypatch.setattr(search_module, "MediaChain", lambda: media_chain)
    monkeypatch.setattr(search_module.TorrentHelper, "sort_torrents", staticmethod(lambda ctxs: ctxs))
    monkeypatch.setattr(search_module.ProgressHelper, "start", lambda _self: None)
    monkeypatch.setattr(search_module.ProgressHelper, "update", lambda _self, *_a, **_kw: None)
    monkeypatch.setattr(search_module.ProgressHelper, "end", lambda _self: None)

    chain = object.__new__(SearchChain)
    diagnostics = Counter()
    contexts = chain._SearchChain__parse_result(
        torrents=[us_torrent],
        mediainfo=cn_three_body,
        rule_groups=[],
        diagnostics=diagnostics,
    )
    assert contexts == []
    assert diagnostics["identity_mismatch"] == 1
    media_chain.recognize_by_meta.assert_called_once()


def test_fractional_episodes_excluded_from_torrent_episodes_and_selection():
    """小数集（E13.5 / 08.5）不得被当成正片整数集，也不得经单文件兜底冒充正片。"""
    frac_files = [
        "Show.Name.S01E13.5.1080p.WEB-DL.mkv",
        "[SubGroup] Show Name - 08.5 [1080p].mkv",
    ]
    assert TorrentHelper.get_torrent_episodes(frac_files) == []
    assert TorrentHelper.get_torrent_season_episodes(frac_files) == {}

    # 单文件仅含 13.5，即使开启 allow_single_fallback 也绝不可被选为第 13 集
    wanted, unwanted, matched = select_torrent_files(
        files=[(0, "Show.Name.S01E13.5.1080p.WEB-DL.mkv")],
        episodes={13},
        media_extensions=[".mkv"],
        allow_single_fallback=True,
    )
    assert wanted == []
    assert unwanted == [0]
    assert matched == set()

    # 混合正片与小数集：仅选正片 E08/E13，排除 08.5/13.5，不影响 DDP5.1 正片
    mixed = [
        (0, "Show.Name.S01E13.DDP5.1.1080p.WEB-DL.mkv"),
        (1, "Show.Name.S01E13.5.1080p.WEB-DL.mkv"),
        (2, "[SubGroup] Show Name - 08 [1080p].mkv"),
        (3, "[SubGroup] Show Name - 08.5 [1080p].mkv"),
    ]
    wanted2, unwanted2, matched2 = select_torrent_files(
        files=mixed,
        episodes={8, 13},
        media_extensions=[".mkv"],
    )
    assert wanted2 == [0, 2]
    assert unwanted2 == [1, 3]
    assert matched2 == {8, 13}


@pytest.mark.parametrize("engine", ["python", "rust"])
def test_filter_torrents_and_search_chain_propagate_custom_words(monkeypatch, engine):
    """规则组体积过滤必须透传 custom_words，24GB 24 集合集按 1GB/集放行不再误杀。"""
    if engine == "rust" and not rust_accel.is_available():
        pytest.skip("moviepilot_rust 扩展未安装")

    module = FilterModule()
    module.rulehelper = SimpleNamespace(
        get_rule_group_by_media=lambda media=None, group_names=None: [
            SimpleNamespace(name="PackSizeGroup", rule_string="SIZEOK")
        ]
    )
    module.rule_set = {
        "SIZEOK": {"size_range": "100-2000"},
    }
    torrent = TorrentInfo(
        site_name="MockPT",
        title="WeirdShow Pack_24ep 1080p WEB-DL",
        description="",
        size=24 * 1024 * 1024 * 1024,
    )
    custom_words = ["Pack_24ep => S01E01-E24"]

    with patch("app.modules.filter.rust_accel.is_enabled", return_value=(engine == "rust")):
        # 无 custom_words 时按 1 集算 24GB 应被拦截
        assert module.filter_torrents(rule_groups=["PackSizeGroup"], torrent_list=[torrent]) == []
        # 透传 custom_words 后识别为 24 集 -> 1GB/集 -> 通过规则组
        passed = module.filter_torrents(
            rule_groups=["PackSizeGroup"],
            torrent_list=[torrent],
            custom_words=custom_words,
        )
        assert passed == [torrent]

    # ChainBase._OPTIONAL_MODULE_KWARGS 同步声明 custom_words 且兼容旧插件签名
    assert "custom_words" in ChainBase._OPTIONAL_MODULE_KWARGS["filter_torrents"]

    def legacy_plugin_filter(rule_groups, torrent_list, mediainfo=None):
        """模拟不接受 custom_words 的旧版插件过滤函数。"""
        return torrent_list

    filtered_kwargs = ChainBase._filter_optional_module_kwargs(
        "filter_torrents",
        legacy_plugin_filter,
        {
            "rule_groups": ["PackSizeGroup"],
            "torrent_list": [torrent],
            "mediainfo": None,
            "rejection_details": [],
            "custom_words": custom_words,
        },
    )
    assert "custom_words" not in filtered_kwargs
    assert "rejection_details" not in filtered_kwargs

    # SearchChain.__parse_result 透传 custom_words 给 filter_torrents
    received_custom_words = []
    chain = object.__new__(SearchChain)

    def spy_filter_torrents(rule_groups, torrent_list, mediainfo=None, rejection_details=None, custom_words=None):
        """校验 SearchChain 透传的 custom_words 并委托真实 FilterModule。"""
        received_custom_words.append(custom_words)
        with patch("app.modules.filter.rust_accel.is_enabled", return_value=(engine == "rust")):
            return module.filter_torrents(
                rule_groups=rule_groups,
                torrent_list=torrent_list,
                mediainfo=mediainfo,
                rejection_details=rejection_details,
                custom_words=custom_words,
            )

    chain.filter_torrents = spy_filter_torrents
    monkeypatch.setattr(search_module.TorrentHelper, "sort_torrents", staticmethod(lambda ctxs: ctxs))
    monkeypatch.setattr(search_module.ProgressHelper, "start", lambda _self: None)
    monkeypatch.setattr(search_module.ProgressHelper, "update", lambda _self, *_a, **_kw: None)
    monkeypatch.setattr(search_module.ProgressHelper, "end", lambda _self: None)

    target = MediaInfo(type=MediaType.TV, title="WeirdShow", original_title="WeirdShow", year="2025", tmdb_id=8801)
    contexts = chain._SearchChain__parse_result(
        torrents=[torrent],
        mediainfo=target,
        rule_groups=["PackSizeGroup"],
        custom_words=custom_words,
    )
    assert received_custom_words == [custom_words]
    assert len(contexts) == 1
    assert contexts[0].meta_info.total_episode == 24

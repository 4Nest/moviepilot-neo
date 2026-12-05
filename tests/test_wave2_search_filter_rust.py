"""Wave 2A（搜索、站点索引、RSS、过滤规则与 Rust 双端一致性）全量回归测试。"""

import asyncio
import base64
import json
from copy import deepcopy
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, Mock, patch

from fastapi import HTTPException
import pytest

from app import schemas
from app.api.endpoints import search as search_endpoint
from app.api.endpoints import site as site_endpoint
from app.api.endpoints import torrent as torrent_endpoint
from app.chain import search as search_module
from app.chain import site as site_chain_module
from app.chain.search import SearchChain
from app.chain.site import SiteChain
from app.chain.torrents import (
    TorrentsChain,
    build_torrent_cache_hash,
)
from app.chain.words import WordsSyncChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.meta import MetaVideo
from app.db.systemconfig_oper import SystemConfigOper
from app.helper import browser as browser_module
from app.helper import rss as rss_module
from app.helper import torrent as torrent_module
from app.helper.browser import PlaywrightHelper
from app.helper.rss import RssHelper
from app.helper.torrent import TorrentHelper
from app.helper.words import WordsHelper
from app.modules.filter import FilterModule
from app.modules.filter.RuleParser import RuleParser
from app.modules.filter.builtin_rules import BUILTIN_RULE_SET
from app.modules.indexer.spider import SiteSpider
from app.modules.indexer.spider.haidan import HaiDanSpider
from app.modules.indexer.spider.hddolby import HddolbySpider
from app.modules.indexer.spider.mtorrent import MTorrentSpider
from app.modules.indexer.spider import rousi as rousi_module
from app.modules.indexer.spider.rousi import RousiSpider
from app.modules.indexer.spider.tnode import TNodeSpider
from app.modules.indexer.spider.torrentleech import TorrentLeech
from app.schemas.types import MediaType, SystemConfigKey
from app.utils.string import StringUtils


def _make_filter_module(groups: list[tuple[str, str]], rule_set: dict) -> FilterModule:
    """构造不依赖数据库配置的轻量过滤模块实例。"""
    module = FilterModule()
    module.rulehelper = SimpleNamespace(
        get_rule_group_by_media=lambda media=None, group_names=None: [
            SimpleNamespace(name=name, rule_string=rule_string)
            for name, rule_string in groups
            if not group_names or name in group_names
        ]
    )
    module.rule_set = rule_set
    return module


# ---------------------------------------------------------------------------
# P0-1: TNodeSpider 去除单例、Token 隔离与 401/403 刷新重试
# ---------------------------------------------------------------------------


def test_tnode_spider_is_not_singleton_and_isolates_sites_and_tokens(monkeypatch):
    """不同 TNode 站点实例化应完全隔离，且 401/403 时自动失效旧 Token 并刷新重试。"""
    TNodeSpider._token_cache.clear()  # pylint: disable=protected-access
    site_a = {
        "id": 1,
        "name": "SiteA",
        "domain": "https://site-a.example/",
        "cookie": "uid=A_SECRET",
        "ua": "UA-A",
        "timeout": 25,
        "proxy": False,
    }
    site_b = {
        "id": 2,
        "name": "SiteB",
        "domain": "https://site-b.example/",
        "cookie": "uid=B_SECRET",
        "ua": "UA-B",
        "timeout": 40,
        "proxy": True,
    }
    spider_a = TNodeSpider(site_a)
    spider_b = TNodeSpider(site_b)

    assert spider_a is not spider_b
    assert spider_a._domain == "https://site-a.example/"  # pylint: disable=protected-access
    assert spider_b._domain == "https://site-b.example/"  # pylint: disable=protected-access
    assert spider_a._timeout == 25  # pylint: disable=protected-access
    assert spider_b._timeout == 40  # pylint: disable=protected-access
    # 缓存键不得包含明文 Cookie
    key_a = spider_a._token_cache_key()  # pylint: disable=protected-access
    key_b = spider_b._token_cache_key()  # pylint: disable=protected-access
    assert key_a != key_b
    assert "A_SECRET" not in key_a
    assert "B_SECRET" not in key_b

    # IMDb 判定应严格匹配 tt+数字，普通词 tt3d 走 title
    assert spider_a._TNodeSpider__get_params("tt3d")["type"] == "title"  # pylint: disable=protected-access
    assert spider_a._TNodeSpider__get_params("tt1234567")["type"] == "imdbid"  # pylint: disable=protected-access

    # 模拟首次 Token 过期返回 403，刷新后第二次携带新 Token 返回 200
    token_seq = iter(["stale-tok", "fresh-tok"])
    sent_tokens: list[str] = []

    class _FakeReq:
        def __init__(self, **kwargs):
            self._headers = kwargs.get("headers") or {}

        def get_res(self, url):  # pylint: disable=unused-argument
            tok = next(token_seq)
            return SimpleNamespace(
                status_code=200,
                text=f'<meta name="x-csrf-token" content="{tok}">',
            )

        def post_res(self, url, json=None):  # pylint: disable=unused-argument,redefined-outer-name
            sent_tokens.append(self._headers.get("X-CSRF-TOKEN", ""))
            if len(sent_tokens) == 1:
                return SimpleNamespace(status_code=403)
            return SimpleNamespace(
                status_code=200,
                json=lambda: {"data": {"torrents": [{"id": 10, "title": "Demo.2026"}]}},
            )

    monkeypatch.setattr("app.modules.indexer.spider.tnode.RequestUtils", _FakeReq)
    err, torrents = spider_a.search("Demo")

    assert err is False
    assert len(torrents) == 1
    assert torrents[0]["title"] == "Demo.2026"
    assert sent_tokens == ["stale-tok", "fresh-tok"]
    TNodeSpider._token_cache.clear()  # pylint: disable=protected-access


# ---------------------------------------------------------------------------
# P0-3 & P1-11: RSS Atom/RDF 默认命名空间、扩展属性、内联 HTML/实体与 403 中文过期页
# ---------------------------------------------------------------------------


def test_rss_helper_supports_namespaced_atom_rdf_inline_html_entities_and_403_utf8(monkeypatch):
    """标准 Atom 默认命名空间、RDF、内联 HTML、命名实体与 403 无 charset 中文过期页均应正确处理。"""
    atom_xml = """<?xml version="1.0" encoding="UTF-8"?>
    <feed xmlns="http://www.w3.org/2005/Atom"
          xmlns:torznab="http://torznab.com/schemas/2015/feed"
          xmlns:media="http://search.yahoo.com/mrss/">
      <entry>
        <source><title>Wrong Source Title</title></source>
        <media:title>Wrong Media Title</media:title>
        <title>Atom &mdash; Entry <!-- comment --> 2026&nbsp;OK</title>
        <summary>Hello <b>World</b></summary>
        <link rel="alternate" href="https://tracker.example/details/1"/>
        <link rel="enclosure" href="https://tracker.example/dl/1.torrent" length="1,234,567"/>
        <published>Mon, 19 May 2026 08:30:00 GMT</published>
        <torznab:attr name="seeders" value="42"/>
        <torznab:attr name="leechers" value="7"/>
        <torznab:attr name="downloadvolumefactor" value="0"/>
        <torznab:attr name="imdbid" value="1234567"/>
      </entry>
    </feed>
    """
    resp = SimpleNamespace(status_code=200, content=atom_xml.encode("utf-8"), text=atom_xml)
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_a, **_kw: resp)

    # 1. Python 路径解析 Atom 默认命名空间 + torznab 扩展 + 内联标签/注释/命名实体
    with patch("app.helper.rss.rust_accel.parse_rss_items", return_value=None):
        py_items = RssHelper().parse("https://tracker.example/atom.xml")

    assert isinstance(py_items, list) and len(py_items) == 1
    assert py_items[0]["title"] == "Atom \u2014 Entry 2026\u00a0OK"
    assert py_items[0]["description"] == "Hello World"
    assert py_items[0]["size"] == 1_234_567
    assert py_items[0]["seeders"] == 42
    assert py_items[0]["peers"] == 7
    assert py_items[0]["downloadvolumefactor"] == 0.0
    assert py_items[0]["imdbid"] == "tt1234567"
    assert py_items[0]["pubdate"] != ""

    # 2. Rust 路径结果经 _enrich_extended_rss_attrs 补齐 Atom 默认命名空间扩展属性与容错日期
    rust_stub = [{
        "title": "Atom \u2014 Entry 2026\u00a0OK",
        "description": "Hello World",
        "link": "https://tracker.example/details/1",
        "enclosure": "https://tracker.example/dl/1.torrent",
        "size": 1_234_567,
        "pubdate": "",
    }]
    with patch("app.helper.rss.rust_accel.parse_rss_items", return_value=rust_stub):
        rust_enriched = RssHelper().parse("https://tracker.example/atom.xml")

    assert len(rust_enriched) == 1
    assert rust_enriched[0]["seeders"] == 42
    assert rust_enriched[0]["peers"] == 7
    assert rust_enriched[0]["downloadvolumefactor"] == 0.0
    assert rust_enriched[0]["imdbid"] == "tt1234567"
    assert rust_enriched[0]["pubdate"] != ""

    # 3. RSS 1.0 RDF Python 路径可正常解析
    rdf_xml = """<?xml version="1.0" encoding="UTF-8"?>
    <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"
             xmlns="http://purl.org/rss/1.0/">
      <item rdf:about="https://tracker.example/item/1">
        <title>RDF Movie 2026 1080p</title>
        <link>https://tracker.example/item/1</link>
        <description>RDF summary</description>
      </item>
    </rdf:RDF>
    """
    rdf_resp = SimpleNamespace(status_code=200, content=rdf_xml.encode("utf-8"), text=rdf_xml)
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_a, **_kw: rdf_resp)
    with patch("app.helper.rss.rust_accel.parse_rss_items", return_value=None):
        rdf_items = RssHelper().parse("https://tracker.example/rdf.xml")
    assert len(rdf_items) == 1
    assert rdf_items[0]["title"] == "RDF Movie 2026 1080p"

    # 4. 403 响应为 UTF-8 中文过期提示但 response.text 按 ISO-8859-1 乱码时仍准确判 expired
    expired_bytes = "RSS 链接已过期, 您需要获得一个新的!".encode("utf-8")
    resp_403 = SimpleNamespace(
        status_code=403,
        content=expired_bytes,
        text=expired_bytes.decode("ISO-8859-1"),
        encoding="ISO-8859-1",
        apparent_encoding="utf-8",
    )
    monkeypatch.setattr(rss_module.RequestUtils, "get_res", lambda *_a, **_kw: resp_403)
    assert RssHelper().parse("https://tracker.example/rss") is None


# ---------------------------------------------------------------------------
# P0-4, P0-6, P0-7, P1-9, P2-19: FilterModule 括号、内置规则、size_range、多组优先级与压制者@官组红线
# ---------------------------------------------------------------------------


def test_filter_module_python_parentheses_and_negation():
    """Python 兜底路径应正确求值 (R1)、((R1))、!(R1) 与嵌套括号逻辑。"""
    rule_set = {
        "R1": {"include": "alpha"},
        "R2": {"include": "beta"},
    }
    t_alpha = TorrentInfo(title="alpha 1080p", description="")
    t_other = TorrentInfo(title="other 1080p", description="")
    t_both = TorrentInfo(title="alpha beta 1080p", description="")

    with patch("app.modules.filter.rust_accel.is_enabled", return_value=False):
        assert RuleParser().parse("(R1)").as_list() == ["R1"]
        assert RuleParser().parse("((R1))").as_list() == ["R1"]
        assert RuleParser().parse("!(R1)").as_list() == [["not", "R1"]]

        for expr in ("(R1)", "((R1))"):
            mod = _make_filter_module([("g", expr)], rule_set)
            assert mod.filter_torrents(["g"], [t_alpha, t_other]) == [t_alpha]

        mod_not = _make_filter_module([("g", "!(R1)")], rule_set)
        assert mod_not.filter_torrents(["g"], [t_alpha, t_other]) == [t_other]

        mod_nested = _make_filter_module([("g", "!(R1 & R2)")], rule_set)
        assert mod_nested.filter_torrents(["g"], [t_alpha, t_both]) == [t_alpha]


def test_builtin_rules_fixes_and_release_group_at_prefix_redline():
    """BUILTIN_RULE_SET 各项高危正则修复及压制者@官组业务红线不得破坏。"""
    with patch("app.modules.filter.rust_accel.is_enabled", return_value=False):
        def _matches(rule_name: str, title: str, desc: str = "", labels: list[str] | None = None) -> bool:
            mod = _make_filter_module([("g", rule_name)], BUILTIN_RULE_SET)
            torrent = TorrentInfo(title=title, description=desc, labels=labels or [])
            return bool(mod.filter_torrents(["g"], [torrent]))

        # CNSUB 防误杀
        for false_pos in ("Yacht 2024", "Die.Nacht.1080p", "Achtung.2024", "Goldman.Sachs.Doc", "Switchs.720p"):
            assert not _matches("CNSUB", false_pos), f"CNSUB should reject {false_pos}"
        for true_pos in ("Show [CHS]", "Show.CHT.1080p", "Show CHS_ENG"):
            assert _matches("CNSUB", true_pos), f"CNSUB should match {true_pos}"

        # GZ 不回退全文
        assert not _matches("GZ", "Movie 1080p", desc="Netflix 官方中字", labels=[])
        assert _matches("GZ", "Movie 1080p", desc="", labels=["官方"])

        # BLU 不自杀 UHD H.265 且不误判无 BluRay 的 WEB-DL/AMZN HEVC
        assert _matches("BLU", "Movie 2160p.UHD.BluRay.H.265.TrueHD")
        assert not _matches("BLU", "Movie 2160p.AMZN.HEVC.DDP5.1")
        assert not _matches("BLU", "Movie 2160p.UHD.BluRay.x265-GRP")

        # HDR / DOLBY / SDR 兼容方括号与连字符边界
        assert _matches("HDR", "Movie [HDR] 2160p")
        assert _matches("HDR", "Movie -HDR- 2160p")
        assert not _matches("HDR", "Movie 1080p HDRip")
        assert _matches("DOLBY", "Movie [DV] 2160p")
        assert not _matches("DOLBY", "Movie DVDRip")
        assert _matches("SDR", "Movie [SDR] 1080p")

        # 4K / 3D / H264 / H265 / 60FPS 词边界
        assert not _matches("4K", "Audio 44kHz FLAC")
        assert not _matches("4K", "Bruno Mars 24K.Magic")
        assert _matches("4K", "Movie.4K.WEB-DL")
        assert not _matches("3D", "3Days.to.Kill.1080p")
        assert not _matches("3D", "Show.S03D1.1080p")
        assert _matches("3D", "Movie [3D] 1080p")
        assert not _matches("H264", "Box264.1080p")
        assert not _matches("H265", "HA265.1080p")
        assert _matches("H265", "Movie.H.265.1080p")
        assert not _matches("60FPS", "Movie 160fps")
        assert _matches("60FPS", "Movie [60fps] 2160p")

        # 业务红线：压制者@官组在 FilterModule 自定义规则与内置规则组合下保持精准匹配
        custom_rule_set = {
            **BUILTIN_RULE_SET,
            "ADWEB": {"include": r"ADWeb"},
            "ADE": {"include": r"ADE"},
            "CHD": {"include": r"CHDWEB|CHDBits"},
        }
        redline_samples = [
            ("ADWEB & 4K & H265 & CNSUB", "Show.2026.2160p.WEB-DL.H265.AAC-Ansgwrt@ADWeb", "中字"),
            ("ADWEB & 4K & HDR", "Movie.2026.2160p.WEB-DL.[HDR].H265-Nest@ADWeb", ""),
            ("ADE & 1080P & H265", "Anime.S01E01.1080p.WEB-DL.HEVC-AnimeF@ADE", ""),
            ("ADE & 1080P & CNSUB", "Anime.S01E02.1080p.WEB-DL.CHS-Fusae@ADE", ""),
            ("CHD & 4K & DOLBY", "Movie.2026.2160p.WEB-DL.[DV].H265-LINGMENG@CHDWEB", ""),
            ("CHD & 1080P & H264", "Movie.2026.1080p.BluRay.x264-sh@CHDBits", ""),
        ]
        for rule_expr, title, desc in redline_samples:
            mod = _make_filter_module([("redline", rule_expr)], custom_rule_set)
            t = TorrentInfo(title=title, description=desc)
            assert mod.filter_torrents(["redline"], [t]) == [t], f"Redline failed for {title}"


def test_filter_module_edge_cases_and_chained_group_priorities():
    """验证空组、空描述不拼 None、TMDB @property/不存在字段/纯 TMDB、size_range + custom_words 与多组优先级。"""
    with patch("app.modules.filter.rust_accel.is_enabled", return_value=False):
        t_no_desc = TorrentInfo(title="Movie 1080p", description=None)
        mod_empty = _make_filter_module([("empty", "")], {})
        assert mod_empty.filter_torrents(["empty"], [t_no_desc]) == [t_no_desc]

        mod_none = _make_filter_module([("g", "NOONE")], {"NOONE": {"exclude": ["one", "none"]}})
        assert mod_none.filter_torrents(["g"], [t_no_desc]) == [t_no_desc]

        # TMDB 不存在属性不崩溃；纯 TMDB 未命中不误放行；@property title_year 命中
        media = MediaInfo(title="TestMovie", year="2024")
        mod_tmdb_bad = _make_filter_module(
            [("g", "T")],
            {"T": {"tmdb": {"nonexistent_field": "abc"}}},
        )
        assert mod_tmdb_bad.filter_torrents(["g"], [t_no_desc], mediainfo=media) == []

        mod_tmdb_prop = _make_filter_module(
            [("g", "T")],
            {"T": {"tmdb": {"title_year": "TestMovie (2024)"}}},
        )
        assert mod_tmdb_prop.filter_torrents(["g"], [t_no_desc], mediainfo=media) == [t_no_desc]
        assert mod_tmdb_prop.filter_torrents(["g"], [t_no_desc], mediainfo=None) == []

        # 多规则组串联：[4K > 1080P] + [CNSUB] 保留 100 vs 99 优先级
        t_4k = TorrentInfo(title="Movie 2160p", description="中字")
        t_1080 = TorrentInfo(title="Movie 1080p", description="中字")
        mod_chain = _make_filter_module(
            [("res", "4K > 1080P"), ("sub", "CNSUB")],
            BUILTIN_RULE_SET,
        )
        kept = mod_chain.filter_torrents(["res", "sub"], [t_4k, t_1080])
        assert kept == [t_4k, t_1080]
        assert t_4k.pri_order == 100
        assert t_1080.pri_order == 99

    # size_range + custom_words 屏蔽副标题全10集，不应被 Rust 内部 build_meta_info 绕过
    t_sub_block = TorrentInfo(
        title="Show S01E01 1080p",
        description="全10集",
        size=5000 * 1024 * 1024,
    )
    mod_size = _make_filter_module([("s", "SZ")], {"SZ": {"size_range": "100-1000"}})
    assert (
        mod_size.filter_torrents(
            ["s"],
            [t_sub_block],
            custom_words=["全10集"],
        )
        == []
    )


# ---------------------------------------------------------------------------
# P0-8 & P2-23: site / search API 与 SiteChain.__test 超时透传
# ---------------------------------------------------------------------------


def test_site_and_search_endpoints_and_site_test_timeout(monkeypatch):
    """验证 add_site 异步调用、auth_site 失败不落盘重载、非法 sites/season 返回 400 与 SiteChain.__test 透传 timeout。"""
    # P0-8: add_site 使用 async_create
    created: list[dict] = []

    class _FakeSite:
        def __init__(self, **kwargs):
            self.payload = kwargs

        async def async_create(self, _db):
            created.append(self.payload)

        def create(self, _db):
            raise AssertionError("add_site must not call sync Site.create")

        @staticmethod
        async def async_get_by_domain(_db, _domain):
            return None

    monkeypatch.setattr(site_endpoint, "Site", _FakeSite)
    monkeypatch.setattr(
        site_endpoint,
        "SitesHelper",
        lambda: SimpleNamespace(
            auth_level=2,
            async_get_indexer=AsyncMock(return_value={"name": "Demo", "public": False}),
        ),
    )
    monkeypatch.setattr(site_endpoint.eventmanager, "async_send_event", AsyncMock())
    res = asyncio.run(
        site_endpoint.add_site(db=object(), site_in=schemas.Site(url="https://demo.example/"), _=None)
    )
    assert res.success is True
    assert len(created) == 1

    # P2-23: auth_site 认证失败不落盘、不重载插件
    config_set = Mock()
    init_plugin = Mock()
    monkeypatch.setattr(
        site_endpoint,
        "SitesHelper",
        lambda: SimpleNamespace(check_user=lambda _s, _p: (False, "认证失败")),
    )
    monkeypatch.setattr(site_endpoint, "SystemConfigOper", lambda: SimpleNamespace(set=config_set))
    monkeypatch.setattr(site_endpoint, "PluginManager", lambda: SimpleNamespace(init_config=init_plugin))
    auth_resp = site_endpoint.auth_site(
        auth_info=schemas.SiteAuth(site="demo", params={"key": "val"}),
        _=None,
    )
    assert auth_resp.success is False
    config_set.assert_not_called()
    init_plugin.assert_not_called()

    # P2-23: search endpoints 非法 sites / season 返回 400；season="0" 合法
    with pytest.raises(HTTPException) as exc_sites:
        search_endpoint._parse_site_list("1,abc")  # pylint: disable=protected-access
    assert exc_sites.value.status_code == 400

    with pytest.raises(HTTPException) as exc_season:
        search_endpoint._parse_season("abc")  # pylint: disable=protected-access
    assert exc_season.value.status_code == 400

    with pytest.raises(HTTPException) as exc_neg_season:
        search_endpoint._parse_season("-1")  # pylint: disable=protected-access
    assert exc_neg_season.value.status_code == 400

    assert search_endpoint._parse_season("0") == 0  # pylint: disable=protected-access
    assert search_endpoint._parse_site_list("1, 2") == [1, 2]  # pylint: disable=protected-access

    # P2-23: SiteChain.__test 非 render 分支透传 timeout
    captured_timeout = []

    class _FakeSiteReq:
        def __init__(self, **kwargs):
            captured_timeout.append(kwargs.get("timeout"))

        def get_res(self, url):  # pylint: disable=unused-argument
            return SimpleNamespace(status_code=200, text="<html>ok</html>", reason="OK")

    monkeypatch.setattr(site_chain_module, "RequestUtils", _FakeSiteReq)
    site_obj = SimpleNamespace(
        name="TestSite",
        url="https://demo.example/",
        cookie="",
        ua="UA",
        render=0,
        public=1,
        proxy=0,
        timeout=37,
    )
    ok, _msg = SiteChain._SiteChain__test(site_obj)  # pylint: disable=protected-access
    assert ok is True
    assert captured_timeout == [37]


# ---------------------------------------------------------------------------
# P1-10 & P2-21: SiteSpider Python 路径解析修复与无 B 简写文件大小
# ---------------------------------------------------------------------------


def test_site_spider_python_float_factor_contents_filters_category_and_short_size():
    """验证浮点优惠、contents 行下标、先 filter 后切 '/'、lstrip/date_en_elapsed_parse、重叠分类与无 B 大小。"""
    assert StringUtils.num_filesize("1.5 G") == 1_610_612_736
    assert StringUtils.num_filesize("512 M") == 536_870_912
    assert StringUtils.num_filesize("100 K") == 102_400
    assert StringUtils.num_filesize("2 T") == 2_199_023_255_552

    indexer = {
        "id": "demo",
        "name": "Demo",
        "domain": "https://demo.example/",
        "category": {
            "movie": [{"id": "401"}, {"id": "405"}],
            "tv": [{"id": "402"}, {"id": "405"}],
            "music": [{"id": "408"}],
        },
        "search": {"paths": [{"path": "torrents.php"}]},
        "torrents": {
            "list": {"selector": "tr.row"},
            "fields": {
                "title": {
                    "selector": "td.title",
                    "filters": [{"name": "lstrip", "args": ["#"]}],
                },
                "description": {"selector": "td.desc", "contents": 1},
                "downloadvolumefactor": {"selector": "td.promo"},
                "seeders": {
                    "selector": "td.peers",
                    "filters": [{"name": "split", "args": ["/", 1]}],
                },
                "leechers": {"selector": "td.neg"},
                "size": {"selector": "td.size"},
                "date_added": {
                    "selector": "td.date",
                    "filters": [{"name": "date_en_elapsed_parse"}],
                },
                "category": {"selector": "td.cat"},
            },
        },
    }
    html = """
    <table>
      <tr class="row">
        <td class="title">###Demo Movie</td>
        <td class="desc">Line0<br/>Line1</td>
        <td class="promo">0.5</td>
        <td class="peers">12 / 34</td>
        <td class="neg">-5</td>
        <td class="size">1.5 G</td>
        <td class="date">2 hours ago</td>
        <td class="cat">405</td>
      </tr>
      <tr class="row">
        <td class="title">Music Album</td>
        <td class="desc">A<br/>B</td>
        <td class="promo">0</td>
        <td class="peers">1 / 9</td>
        <td class="neg">3</td>
        <td class="size">512 M</td>
        <td class="date">1 day ago</td>
        <td class="cat">408</td>
      </tr>
    </table>
    """
    with patch("app.modules.indexer.spider.rust_accel.parse_indexer_torrents", return_value=None):
        rows = SiteSpider(indexer).parse(html)

    assert len(rows) == 2
    assert rows[0]["title"] == "Demo Movie"
    assert rows[0]["description"] == "Line1"
    assert rows[0]["downloadvolumefactor"] == 0.5
    assert rows[0]["seeders"] == 34
    assert rows[0]["peers"] == 0
    assert rows[0]["size"] == 1_610_612_736
    assert rows[0]["category"] == MediaType.UNKNOWN.value
    assert rows[0].get("pubdate")
    assert rows[1]["category"] == "音乐"
    assert rows[1]["size"] == 536_870_912


# ---------------------------------------------------------------------------
# P1-12: PlaywrightHelper 资源清理、timeout=None 容错、无头默认与按域 Cookie
# ---------------------------------------------------------------------------


def test_playwright_helper_closes_context_on_page_close_error_and_handles_none_timeout():
    """page.close() 抛错时仍应关闭 context，timeout=None 应安全归一化并透传 goto。"""

    class _BoomPage:
        def __init__(self):
            self.goto_timeout = None
            self.wait_timeout = None
            self.headers = None

        def set_extra_http_headers(self, headers):
            self.headers = headers

        def goto(self, _url, timeout=None):
            self.goto_timeout = timeout

        def wait_for_load_state(self, _state, timeout=None):
            self.wait_timeout = timeout

        def content(self):
            return "<html>ok</html>"

        def close(self):
            raise RuntimeError("page already crashed")

    class _Ctx:
        def __init__(self, page):
            self._page = page
            self.closed = False
            self.cookies_added = []

        def new_page(self):
            return self._page

        def add_cookies(self, cookies):
            self.cookies_added.extend(cookies)

        def close(self):
            self.closed = True

    page = _BoomPage()
    ctx = _Ctx(page)

    with patch.object(browser_module.settings, "BROWSER_EMULATION", "cloakbrowser"), patch.object(
        PlaywrightHelper,
        "_PlaywrightHelper__launch_cloakbrowser_context",
        return_value=ctx,
    ) as launch_mock:
        html = PlaywrightHelper().get_page_source(
            url="https://site.example/page",
            cookies="sid=secret_val",
            timeout=None,
        )

    assert html == "<html>ok</html>"
    assert ctx.closed is True
    assert page.goto_timeout == 60_000
    assert page.wait_timeout == 60_000
    assert page.headers is None
    assert ctx.cookies_added == [{"name": "sid", "value": "secret_val", "url": "https://site.example/"}]
    launch_mock.assert_called_once_with(headless=True, user_agent=None, proxies=None)


# ---------------------------------------------------------------------------
# P1-13: WordsSyncChain 回写 last_sync 及取消词表勾选立即失效
# ---------------------------------------------------------------------------


def test_words_sync_persists_last_sync_and_filters_unchecked_tables(monkeypatch):
    """sync/auto_sync 应回写 last_sync 使 should_sync 变为 False，取消词表勾选后旧远程词不再生效。"""
    store: dict = {
        SystemConfigKey.WordsSyncSources: [
            {
                "url": "https://raw.githubusercontent.com/org/repo/main/Words/CustomIdentifiers.txt",
                "enabled": True,
                "interval_days": 7,
                "tables": ["identifiers"],
            }
        ],
        SystemConfigKey.CustomIdentifiers: ["LOCAL => 1"],
    }

    monkeypatch.setattr(SystemConfigOper, "get", lambda _s, k: deepcopy(store.get(k)))
    monkeypatch.setattr(SystemConfigOper, "set", lambda _s, k, v: store.__setitem__(k, deepcopy(v)) or True)
    monkeypatch.setattr(
        WordsSyncChain,
        "_fetch_lines",
        classmethod(lambda _cls, _url: (["REMOTE_WORD => REPLACED"], "OK")),
    )

    res = WordsSyncChain.sync()
    assert res["success"] is True
    saved_sources = WordsSyncChain.get_sources()
    assert saved_sources[0]["last_sync"] is not None
    assert WordsSyncChain.should_sync(saved_sources[0]) is False
    assert "REMOTE_WORD => REPLACED" in WordsHelper.get_merged_words(SystemConfigKey.CustomIdentifiers)

    # 停用并取消所有词表勾选（tables=[]）后，旧远程词不再返回
    saved_sources[0]["enabled"] = False
    saved_sources[0]["tables"] = []
    WordsSyncChain.save_sources(saved_sources)
    assert WordsSyncChain.get_sources()[0]["tables"] == []
    assert WordsHelper.get_merged_words(SystemConfigKey.CustomIdentifiers) == ["LOCAL => 1"]


# ---------------------------------------------------------------------------
# P1-15 & P2-22: Hddolby / HaiDan / Rousi / MTorrent / TorrentLeech 修复
# ---------------------------------------------------------------------------


def test_specialized_spiders_fixes(monkeypatch):
    """覆盖 Hddolby、HaiDan、Rousi、MTorrent 与 TorrentLeech 全部实锤故障修复。"""
    # Hddolby: promo=4/6、tags=None、category=405 归未知、0000-00-00 清理
    hddolby = HddolbySpider({"id": 1, "name": "HD", "domain": "https://hddolby.com/", "apikey": "k"})
    hd_items = hddolby._HddolbySpider__parse_result([  # pylint: disable=protected-access
        {
            "id": 1,
            "name": "Movie 4K",
            "small_descr": "",
            "downhash": "h",
            "category": 405,
            "promotion_time_type": 4,
            "promotion_until": "0000-00-00 00:00:00",
            "tags": None,
            "hr": 0,
        },
        {
            "id": 2,
            "name": "Movie 1080p",
            "small_descr": "",
            "downhash": "h2",
            "category": 401,
            "promotion_time_type": 6,
            "promotion_until": "2026-12-31 00:00:00",
            "tags": "gf",
            "hr": 1,
        },
    ])
    assert hd_items[0]["downloadvolumefactor"] == 0
    assert hd_items[0]["uploadvolumefactor"] == 2
    assert hd_items[0]["category"] == MediaType.UNKNOWN.value
    assert hd_items[0]["freedate"] is None
    assert hd_items[0]["labels"] == []
    assert hd_items[1]["downloadvolumefactor"] == 0.5
    assert hd_items[1]["category"] == MediaType.MOVIE.value

    # HaiDan: item.get('category') 生效，tt3d 走标题搜索
    haidan = HaiDanSpider({"id": 2, "name": "HaiDan", "domain": "https://www.haidan.video/", "cookie": "c=1"})
    assert "search_area=0" in haidan._HaiDanSpider__get_params("tt3d")  # pylint: disable=protected-access
    assert "search_area=4" in haidan._HaiDanSpider__get_params("tt1234567")  # pylint: disable=protected-access
    haidan_items = haidan._HaiDanSpider__parse_result({  # pylint: disable=protected-access
        "data": {
            "100": {
                "group_id": "10",
                "name": "Movie 1080p",
                "category": "401",
                "url": "https://www.haidan.video/dl/100",
                "size": "1000",
                "seeders": "5",
                "leechers": "1",
                "times_completed": "2",
                "sp_state": "2",
            }
        }
    })
    assert haidan_items[0]["category"] == MediaType.MOVIE.value

    # Rousi: proxy=True 写入 base64 换票参数
    monkeypatch.setattr(rousi_module.settings, "PROXY_HOST", "http://127.0.0.1:7890")
    rousi = RousiSpider({
        "id": 3,
        "name": "Rousi",
        "domain": "https://rousi.pro/",
        "apikey": "key",
        "proxy": True,
    })
    dl_url = rousi._RousiSpider__get_download_url(99)  # pylint: disable=protected-access
    encoded = dl_url.split("]", 1)[0][1:]
    decoded_params = json.loads(base64.b64decode(encoded).decode("utf-8"))
    assert decoded_params["proxy"] is True

    # MTorrent: FREE 不被 NORMAL 覆盖、tt3d 不转 IMDb 链接、referer 合法
    mt = MTorrentSpider({"id": 4, "name": "MT", "domain": "https://kp.m-team.cc/", "apikey": "k"})
    assert mt._MTorrentSpider__get_params("tt3d")["keyword"] == "tt3d"  # pylint: disable=protected-access
    assert mt._MTorrentSpider__get_params("tt1234567")["keyword"] == "https://www.imdb.com/title/tt1234567"  # pylint: disable=protected-access
    mt_items = mt._MTorrentSpider__parse_result([  # pylint: disable=protected-access
        {
            "id": "1",
            "name": "Free Movie",
            "category": "401",
            "size": "1024",
            "status": {
                "discount": "FREE",
                "promotionRule": {"discount": "NORMAL"},
            },
        }
    ])
    assert mt_items[0]["downloadvolumefactor"] == 0

    captured_referer = []

    class _FakeMtReq:
        def __init__(self, **kwargs):
            captured_referer.append(kwargs.get("referer"))

        def post_res(self, **_kwargs):
            return SimpleNamespace(status_code=200, json=lambda: {"code": "0", "data": {"data": []}})

    monkeypatch.setattr("app.modules.indexer.spider.mtorrent.RequestUtils", _FakeMtReq)
    mt.search("demo")
    assert captured_referer == ["https://kp.m-team.cc/browse"]

    # TorrentLeech: proxy=False 时 timeout 生效，中文搜索返回 (False, []) 不报错
    tl = TorrentLeech({"name": "TL", "domain": "https://www.torrentleech.org/", "proxy": False, "timeout": 45})
    assert tl._timeout == 45  # pylint: disable=protected-access
    assert tl.search("三体") == (False, [])
    assert asyncio.run(tl.async_search("三体")) == (False, [])


# ---------------------------------------------------------------------------
# P1-16 & P2-19: TorrentHelper 302 跨域剥离 Cookie、UTF-8 文件名、首次下载表单与数值元组排序
# ---------------------------------------------------------------------------


def test_torrent_helper_redirect_cookie_strip_filename_form_and_numeric_sort(monkeypatch):
    """验证跨域 302 剥离 Cookie、UTF-8/RFC5987 文件名、首次下载 lxml 表单与数值元组排序。"""
    helper = TorrentHelper()
    valid_torrent_bytes = b"d4:infod6:lengthi100e4:name8:test.mkv12:piece lengthi16384e6:pieces20:01234567890123456789ee"

    # 1. 跨主机 302 剥离 Cookie 与 Referer
    calls: list[dict] = []

    def _fake_request(_self, **kwargs):
        calls.append(kwargs)
        if len(calls) == 1:
            return SimpleNamespace(
                status_code=302,
                headers={"Location": "https://cdn-other-domain.example/file.torrent"},
            )
        return SimpleNamespace(status_code=200, content=valid_torrent_bytes, text="")

    monkeypatch.setattr(TorrentHelper, "_request_torrent", _fake_request)
    fake_cache = SimpleNamespace(get=lambda *_a, **_kw: None, set=lambda *_a, **_kw: None)
    monkeypatch.setattr(torrent_module, "FileCache", lambda: fake_cache)

    _path, content, _folder, files, err = helper.download_torrent(
        url="https://tracker.example/download.php?id=1",
        cookie="c_secure_pass=TOPSECRET",
        referer="https://tracker.example/details.php?id=1",
    )
    assert err == ""
    assert content == valid_torrent_bytes
    assert files == ["test.mkv"]
    assert calls[0]["cookie"] == "c_secure_pass=TOPSECRET"
    assert calls[1]["cookie"] is None
    assert calls[1]["referer"] is None

    # 2. 首次下载表单单引号 + value 在 name 前
    form_calls: list[dict] = []
    first_dl_html = (
        "<html><body>下载种子文件"
        "<form action='?' method='post'>"
        "<input value='yes' name='confirm' type='hidden'>"
        "</form></body></html>"
    )

    def _fake_form_request(_self, **kwargs):
        form_calls.append(kwargs)
        if kwargs["method"] == "GET":
            return SimpleNamespace(status_code=200, content=first_dl_html.encode("utf-8"), text=first_dl_html)
        return SimpleNamespace(status_code=200, content=valid_torrent_bytes, text="")

    monkeypatch.setattr(TorrentHelper, "_request_torrent", _fake_form_request)
    _p2, content2, _f2, _fl2, err2 = helper.download_torrent(url="https://tracker.example/download.php?id=2")
    assert err2 == ""
    assert content2 == valid_torrent_bytes
    assert form_calls[1]["method"] == "POST"
    assert form_calls[1]["data"] == {"confirm": "yes"}

    # 3. get_url_filename 兼容 UTF-8 与 RFC 5987
    req_utf8 = SimpleNamespace(headers={"content-disposition": 'attachment; filename="测试电影.torrent"'})
    assert TorrentHelper.get_url_filename(req_utf8, "https://tracker.example/dl") == "测试电影.torrent"
    req_5987 = SimpleNamespace(
        headers={"content-disposition": "attachment; filename*=UTF-8''%E7%94%B5%E5%BD%B1.torrent"}
    )
    assert TorrentHelper.get_url_filename(req_5987, "https://tracker.example/dl") == "电影.torrent"

    # 4. sort_torrents 数值元组排序：负数 pri_order 与 >=1000 的 site_order 顺序准确
    monkeypatch.setattr(
        torrent_module.SystemConfigOper,
        "get",
        lambda _s, k: ["torrent", "site", "seeder"] if k == SystemConfigKey.TorrentsPriority else None,
    )
    monkeypatch.setattr(torrent_module.SiteOper, "get_userdata_latest", lambda _s: [])

    def _ctx(pri: int, site_order: int) -> Context:
        return Context(
            meta_info=MetaVideo("Movie.2026.1080p"),
            media_info=MediaInfo(title="Movie"),
            torrent_info=TorrentInfo(
                title=f"Movie-{pri}-{site_order}",
                pri_order=pri,
                site_order=site_order,
                seeders=10,
            ),
        )

    neg_sorted = TorrentHelper.sort_torrents([_ctx(-9, 1), _ctx(-1, 1), _ctx(-2, 1)])
    assert [c.torrent_info.pri_order for c in neg_sorted] == [-1, -2, -9]

    site_sorted = TorrentHelper.sort_torrents([_ctx(100, 1005), _ctx(100, 1000), _ctx(100, 1)])
    assert [c.torrent_info.site_order for c in site_sorted] == [1, 1000, 1005]


# ---------------------------------------------------------------------------
# P1-17: SearchChain 标题去重排序、并发过滤异常隔离与流式超时诊断
# ---------------------------------------------------------------------------


def test_search_chain_title_dedup_sort_parallel_isolation_and_stream_timeout(monkeypatch):
    """验证标题搜索去重+按 pri_order 排序、并发过滤隔离单站异常与流式超时记录诊断和站点失败。"""
    chain = object.__new__(SearchChain)
    chain.save_last_search_params = lambda **_kw: None
    chain.save_cache = lambda *_a, **_kw: None
    chain.async_save_last_search_params = AsyncMock()
    chain.async_save_cache = AsyncMock()
    chain.async_save_last_search_diagnostics = AsyncMock()

    t1 = TorrentInfo(site_name="S", title="Movie 1080P", description="", pri_order=99, enclosure="https://s/1")
    t1_dup = TorrentInfo(site_name="S", title="Movie 1080P", description="", pri_order=99, enclosure="https://s/1")
    t2 = TorrentInfo(site_name="S", title="Movie 4K", description="", pri_order=100, enclosure="https://s/2")

    chain._SearchChain__search_all_sites = lambda **_kw: [t1, t1_dup, t2]  # pylint: disable=protected-access
    chain.filter_torrents = lambda **kw: kw["torrent_list"]
    monkeypatch.setattr(search_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: ["G"]))

    contexts = chain.search_by_title(title="Movie")
    assert [(c.torrent_info.title, c.torrent_info.pri_order) for c in contexts] == [
        ("Movie 4K", 100),
        ("Movie 1080P", 99),
    ]

    # 并发过滤单站异常隔离：S1 抛错不影响 S2 正常返回
    t_s1 = TorrentInfo(site=1, site_name="BadSite", title="Demo.2026.1080p", description="", enclosure="https://s1/1")
    t_s2 = TorrentInfo(site=2, site_name="GoodSite", title="Demo.2026.1080p", description="", enclosure="https://s2/1")

    def _flaky_filter(**kwargs):
        items = kwargs["torrent_list"]
        if items and items[0].site_name == "BadSite":
            raise RuntimeError("site plugin exploded")
        return items

    chain.filter_torrents = _flaky_filter
    monkeypatch.setattr(search_module.TorrentHelper, "sort_torrents", staticmethod(lambda ctxs: ctxs))
    monkeypatch.setattr(search_module.ProgressHelper, "start", lambda _s: None)
    monkeypatch.setattr(search_module.ProgressHelper, "update", lambda _s, *_a, **_kw: None)
    monkeypatch.setattr(search_module.ProgressHelper, "end", lambda _s: None)

    target_media = MediaInfo(type=MediaType.MOVIE, title="Demo", original_title="Demo", year="2026", tmdb_id=101)
    parsed_contexts = chain._SearchChain__parse_result(  # pylint: disable=protected-access
        torrents=[t_s1, t_s2],
        mediainfo=target_media,
        rule_groups=["G"],
    )
    assert [c.torrent_info.site_name for c in parsed_contexts] == ["GoodSite"]

    # 流式总超时：未完成站点产出 outcome="error" 诊断并调用 SiteHealthSentinel.record_failure
    recorded_failures: list[str] = []
    monkeypatch.setattr(
        search_module.SiteHealthSentinel,
        "record_failure",
        classmethod(lambda _cls, domain, **_kw: recorded_failures.append(domain) or False),
    )
    monkeypatch.setattr(
        chain,
        "_async_get_target_indexer_sites",
        AsyncMock(return_value=[{"id": 9, "name": "SlowSite", "domain": "https://slow.example/"}]),
    )
    monkeypatch.setattr(chain, "_resolve_all_sites_search_timeout", lambda *_a, **_kw: 0.05)

    async def _slow_site(**_kw):
        await asyncio.sleep(5)
        return []

    chain.async_search_torrents = _slow_site

    async def _collect():
        return [
            ev
            async for ev in chain._SearchChain__async_search_all_sites_stream(keyword="Demo")  # pylint: disable=protected-access
        ]

    events = asyncio.run(_collect())
    timeout_diags = [ev["site_diagnostic"] for ev in events if ev.get("site_diagnostic")]
    assert len(timeout_diags) == 1
    assert timeout_diags[0].site_name == "SlowSite"
    assert timeout_diags[0].outcome == "error"
    assert recorded_failures == ["slow.example"]


# ---------------------------------------------------------------------------
# P1-18: endpoints/torrent.py 精准哈希防碰撞与保留 TMDB 过滤字段
# ---------------------------------------------------------------------------


def test_torrent_cache_endpoint_avoids_hash_collision_and_preserves_tmdb_fields(monkeypatch):
    """同标题不同链接的两个版本删除时互不影响；重识别保留 production_countries/genres/spoken_languages。"""
    ctx_v1 = Context(
        meta_info=MetaVideo("Same.2026.1080p"),
        media_info=MediaInfo(title="Same", tmdb_id=1),
        torrent_info=TorrentInfo(title="Same.2026.1080p", description="desc", enclosure="https://s/1", size=1000),
    )
    ctx_v2 = Context(
        meta_info=MetaVideo("Same.2026.1080p"),
        media_info=MediaInfo(title="Same", tmdb_id=1),
        torrent_info=TorrentInfo(title="Same.2026.1080p", description="desc", enclosure="https://s/2", size=2000),
    )
    assert build_torrent_cache_hash(ctx_v1.torrent_info) != build_torrent_cache_hash(ctx_v2.torrent_info)

    cache_state = {"tracker.example": [ctx_v1, ctx_v2]}
    fake_chain = MagicMock()
    fake_chain.cache_file = "__torrents_cache__"
    fake_chain.async_get_torrents = AsyncMock(side_effect=lambda *_a, **_kw: cache_state)
    fake_chain.async_save_cache = AsyncMock(side_effect=lambda data, _f: cache_state.update(data))

    monkeypatch.setattr(torrent_endpoint, "TorrentsChain", lambda: fake_chain)

    del_resp = asyncio.run(
        torrent_endpoint.delete_cache("tracker.example", build_torrent_cache_hash(ctx_v1.torrent_info), _=None)
    )
    assert del_resp.success is True
    assert cache_state["tracker.example"] == [ctx_v2]

    # 重识别应保留 production_countries / genres / spoken_languages，同时裁剪重字段
    rich_media = MediaInfo(
        source="themoviedb",
        media_id="555",
        type=MediaType.MOVIE,
        title="Same",
        year="2026",
        tmdb_id=555,
    )
    rich_media.production_countries = [{"iso_3166_1": "JP", "name": "Japan"}]
    rich_media.genres = [{"id": 16, "name": "Animation"}]
    rich_media.spoken_languages = [{"iso_639_1": "ja", "name": "Japanese"}]
    rich_media.tmdb_info = {"heavy": "payload"}

    monkeypatch.setattr(
        torrent_endpoint,
        "MediaChain",
        lambda: SimpleNamespace(async_recognize_media=AsyncMock(return_value=rich_media)),
    )
    monkeypatch.setattr(
        torrent_endpoint,
        "DownloadChain",
        lambda: SimpleNamespace(async_clear_download_failure=AsyncMock()),
    )

    reid_resp = asyncio.run(
        torrent_endpoint.reidentify_cache(
            domain="tracker.example",
            torrent_hash=build_torrent_cache_hash(ctx_v2.torrent_info),
            tmdbid=555,
            _=None,
        )
    )
    assert reid_resp.success is True
    saved_media = cache_state["tracker.example"][0].media_info
    assert saved_media.production_countries == [{"iso_3166_1": "JP", "name": "Japan"}]
    assert saved_media.genres == [{"id": 16, "name": "Animation"}]
    assert saved_media.spoken_languages == [{"iso_639_1": "ja", "name": "Japanese"}]
    assert saved_media.tmdb_info == {}
    # 确认原始 TorrentsChain 类具备同步/异步共用锁与哈希入口
    assert callable(TorrentsChain.build_cache_hash)

# -*- coding: utf-8 -*-
"""API / Token 站点适配与站点健康熔断优化单元测试。"""

import json
from types import SimpleNamespace

import pytest

from app.chain.site import SiteChain
from app.helper.site import SiteHealthSentinel
from app.modules.indexer.parser.colapt import ColaPTSiteUserInfo
from app.modules.indexer.parser.mtorrent import MTorrentSiteUserInfo
from app.modules.indexer.spider.colapt import ColaPTSpider
from app.modules.indexer.spider.milkie import MilkieSpider
from app.modules.indexer.spider.mtorrent import MTorrentSpider
from app.modules.indexer.spider.piggo import PiggoSpider, media_search_params
from app.modules.indexer.spider.yema import YemaSpider
from app.schemas.types import MediaType


def _fake_response(status_code: int = 200, payload=None, reason: str = "OK"):
    """构造最小 HTTP 响应替身。"""
    class _Resp:
        def __init__(self):
            self.status_code = status_code
            self.reason = reason

        def json(self):
            if isinstance(payload, Exception):
                raise payload
            return payload

        def close(self):
            return None

    return _Resp()


def test_mtorrent_parser_preserves_role_name_and_nullable_ratio():
    """MTorrent 应优先保留 roleName 且保留 null 分享率不强转为 0。"""
    parser = MTorrentSiteUserInfo(
        site_name="M-Team", url="https://kp.m-team.cc/",
        site_cookie="", apikey="k", token="",
    )
    payload = {
        "code": "0",
        "data": {
            "id": "42",
            "username": "neo",
            "role": "99",
            "roleName": "Custom VIP",
            "memberStatus": {"createdDate": "2026-01-01 00:00:00"},
            "memberCount": {"uploaded": "1024", "downloaded": "0", "shareRate": None, "bonus": "50"},
        },
    }
    parser._parse_user_base_info(json.dumps(payload))
    assert parser.user_level == "Custom VIP"
    assert parser.ratio is None


def test_mtorrent_and_yema_spider_cat_passthrough(monkeypatch):
    """MTorrent 与 Yema 显式站点分类 cat 应优先于 mtype 透传至请求体。"""
    mt_payloads = []
    monkeypatch.setattr(
        "app.modules.indexer.spider.mtorrent.RequestUtils.post_res",
        lambda self, url, json=None, **kw: (mt_payloads.append(json) or _fake_response(200, {"code": "0", "data": {"data": []}})),
    )
    mt = MTorrentSpider({"id": "mt", "name": "MT", "domain": "https://kp.m-team.cc/", "apikey": "k"})
    err, res = mt.search(keyword="test", mtype=MediaType.MOVIE, page=0, cat="405, 419")
    assert err is False and res == []
    assert mt_payloads[0]["categories"] == ["405", "419"]

    yema_payloads = []
    monkeypatch.setattr(
        "app.modules.indexer.spider.yema.RequestUtils.post_res",
        lambda self, url, json=None, **kw: (yema_payloads.append(json) or _fake_response(200, {"success": True, "data": []})),
    )
    yema = YemaSpider({"id": "yema", "name": "Yema", "domain": "https://yemapt.org/", "apikey": "k"})
    err, res = yema.search(keyword="test", mtype=MediaType.MOVIE, page=0, cat="4,5")
    assert err is False and res == []
    assert [p["categoryId"] for p in yema_payloads] == [4, 5]


def test_yema_hddolby_rousi_connectivity_tests(monkeypatch):
    """Yema 应优先走 Open API 测活，HDDolby 与 Rousi 应前置校验空 API Key 并解析接口错误。"""
    yema_site = SimpleNamespace(url="https://yemapt.org/", domain="yemapt.org", apikey="auth-key", cookie="", ua="UA", proxy=False, timeout=10)
    monkeypatch.setattr(
        "app.chain.site.RequestUtils.post_res",
        lambda self, url, json=None, **kw: _fake_response(200, {"success": True, "data": {"id": 1}}),
    )
    ok, msg = SiteChain._SiteChain__yema_test(yema_site)
    assert ok is True and msg == "连接成功"

    empty_hd = SimpleNamespace(url="https://www.uhddolby.com/", domain="uhddolby.com", apikey="", ua="UA", proxy=False, timeout=10)
    ok, msg = SiteChain._SiteChain__hddolby_test(empty_hd)
    assert ok is False and "API Key" in msg

    empty_rousi = SimpleNamespace(url="https://rousi.pro/", domain="rousi.pro", apikey="", ua="UA", proxy=False, timeout=10)
    ok, msg = SiteChain._SiteChain__rousi_test(empty_rousi)
    assert ok is False and "API Key" in msg


def test_piggo_media_links_and_capped_pagination():
    """Piggo 应识别 IMDb/Douban/TMDB 官方链接并正确处理有上限分页。"""
    assert media_search_params("tt1234567") == {"imdb_id": "tt1234567"}
    assert media_search_params("https://www.imdb.com/title/tt7654321/?ref_=nv") == {"imdb_id": "tt7654321"}
    assert media_search_params("https://movie.douban.com/subject/1292052/") == {"douban_id": "1292052"}
    assert media_search_params("https://www.themoviedb.org/tv/1399-game-of-thrones") == {"tmdb_id": "1399", "tmdb_kind": "tv"}
    assert media_search_params("普通标题") == {}

    assert PiggoSpider._has_more_pages({"page": 1, "pages": 3, "total_capped": False}, 1) is True
    assert PiggoSpider._has_more_pages({"page": 3, "pages": 3, "total_capped": False}, 3) is False
    assert PiggoSpider._has_more_pages({"page": 3, "pages": 3, "total_capped": True}, 3) is None
    with pytest.raises(ValueError, match="错误页码"):
        PiggoSpider._has_more_pages({"page": 2, "pages": 3}, 1)


def test_colapt_open_api_parser_spider_and_download_validation():
    """ColaPT 开放 API 解析器、搜索投影与签名下载地址校验应正常工作。"""
    parser = ColaPTSiteUserInfo(
        site_name="可乐", url="https://www.colapt.com/",
        site_cookie=None, apikey="ck-secret", token=None,
    )
    parser._parse_user_base_info({
        "user": {"id": 88, "username": "colauser"},
        "joined_at": "2026-01-02T03:04:05+08:00",
        "class_name": "Power User",
        "billed_uploaded_bytes": "2048",
        "billed_downloaded_bytes": "1024",
        "ratio": "2.000",
        "points_balance": "123.45",
        "seeding": 5,
        "seeding_bytes": "4096",
        "leeching": 0,
        "completions": 12,
        "unread_messages": 1,
    })
    assert parser.userid == 88
    assert parser.upload == 2048
    assert parser.download == 1024
    assert parser.ratio == pytest.approx(2.0)

    spider = ColaPTSpider({"name": "可乐", "domain": "https://www.colapt.com/", "apikey": "ck-secret"})
    dl_url = spider.parse_download_response(
        201,
        {"download_url": "https://www.colapt.com/downloads/tok123/456?exp=9999999999&sig=abc"},
        {"header": {"X-API-Key": "ck-secret"}, "result_base_url": "https://www.colapt.com/", "torrent_id": 456},
    )
    assert dl_url.startswith("https://www.colapt.com/downloads/tok123/456")


def test_milkie_spider_search_and_connection(monkeypatch):
    """Milkie 应正确编码下载链接中的 API Key 并校验连通性。"""
    monkeypatch.setattr(
        "app.modules.indexer.spider.milkie.RequestUtils.get_res",
        lambda self, url, params=None, **kw: _fake_response(
            200,
            {
                "torrents": [
                    {
                        "id": "abc123",
                        "releaseName": "Movie.2026.2160p",
                        "createdAt": "2026-12-01T10:00:00Z",
                        "size": 1000,
                        "seeders": 10,
                        "leechers": 2,
                        "downloaded": 50,
                        "category": 1,
                        "externals": {"imdb": "tt1234567"},
                    }
                ]
            },
        ),
    )
    spider = MilkieSpider({"id": "milkie", "name": "Milkie", "domain": "https://milkie.cc/", "apikey": "a+b/c="})
    ok, msg = spider.test_connection()
    assert ok is True and msg == "连接成功"
    err, results = spider.search(keyword="Movie", mtype=MediaType.MOVIE, page=0)
    assert err is False and len(results) == 1
    assert "key=a%2Bb%2Fc%3D" in results[0]["enclosure"]
    assert results[0]["imdbid"] == "tt1234567"


def test_circuit_breaker_readonly_precheck_avoids_half_open_self_lock(monkeypatch):
    """外层 consume_half_open=False 预检不应抢占半开试探锁，且取消时可释放锁。"""
    now = [1_700_000_000.0]
    monkeypatch.setattr("app.helper.site.time.time", lambda: now[0])
    domain = "halfopen-precheck.org"
    for _ in range(3):
        SiteHealthSentinel.record_failure(domain, "HTTP 502")
    assert SiteHealthSentinel.is_circuit_open(domain)[0] is True

    # 冷却到期后：外层预检(consume_half_open=False)放行且不占位，内层(consume_half_open=True)顺利获得唯一试探机会
    now[0] += 1801
    assert SiteHealthSentinel.is_circuit_open(domain, consume_half_open=False) == (False, None)
    assert SiteHealthSentinel.is_circuit_open(domain, consume_half_open=True) == (False, None)
    # 并发第二个请求被拦截
    assert SiteHealthSentinel.is_circuit_open(domain, consume_half_open=True)[0] is True
    # 取消后释放半开锁，下一个请求立即可以试探
    SiteHealthSentinel.release_half_open(domain)
    assert SiteHealthSentinel.is_circuit_open(domain, consume_half_open=True) == (False, None)

from types import SimpleNamespace
from unittest.mock import Mock, patch

import pytest
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker

from app.chain.subscribe import SubscribeChain
from app.core.context import MediaInfo, TorrentInfo
from app.db import Base
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.subscribe_oper import SubscribeOper
from app.helper.torrent import (
    TorrentHelper,
    compile_safe_filter_regex,
    normalize_filter_pattern,
    normalize_filter_payload,
    resolve_runtime_filter_pattern,
)
from app.schemas.subscribe import validate_subscribe_regex_pattern
from app.schemas.types import MediaType


@pytest.mark.parametrize(
    ("field", "raw", "expected"),
    [
        ("resolution", "4K", "4K|2160p|x2160"),
        ("resolution", " 1080p ", "1080[pi]|x1080"),
        ("resolution", "1080i", "1080[pi]|x1080"),
        ("resolution", "720P", "720[pi]|x720"),
        ("resolution", "720i", "720[pi]|x720"),
        ("quality", "WEB-DL", "WEB-?DL|WEB-?RIP"),
        ("quality", "web-rip", "WEB-?DL|WEB-?RIP"),
        ("quality", "webrip", "WEB-?DL|WEB-?RIP"),
        ("quality", "H265", "[Hx].?265|HEVC"),
        ("quality", "蓝光原盘", "Blu-?Ray.+VC-?1|Blu-?Ray.+AVC|UHD.+blu-?ray.+HEVC|MiniBD"),
        ("effect", "杜比视界", r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+"),
        ("effect", "dolbyvision", r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+"),
        ("effect", "dolbyatmos", r"Dolby[\s.]*\+?Atmos|Atmos"),
        ("effect", "HDR", r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"),
        ("effect", "hdr10", r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"),
        ("effect", "hdr10+", r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"),
        ("effect", "SDR", r"[\s.]+SDR[\s.]+"),
        ("resolution", "2160p|4K", "2160p|4K"),
        ("quality", "CUSTOM_REGEX.*", "CUSTOM_REGEX.*"),
        ("unknown", "4K", "4K"),
    ],
)
def test_normalize_filter_pattern(field: str, raw: str, expected: str):
    """
    已知界面短标签展开为标准正则，自定义正则和未知字段原样透传。
    """
    assert normalize_filter_pattern(field, raw) == expected


def test_normalize_filter_payload_preserves_none_and_unmodified_keys():
    """
    字典规范化仅展开非空短标签且不修改原字典。
    """
    original = {
        "quality": "web-dl",
        "resolution": "4k",
        "effect": None,
        "include": "中字",
    }
    normalized = normalize_filter_payload(original)
    assert normalized == {
        "quality": "WEB-?DL|WEB-?RIP",
        "resolution": "4K|2160p|x2160",
        "effect": None,
        "include": "中字",
    }
    assert original["resolution"] == "4k"


@pytest.mark.parametrize(
    ("effect", "title", "should_match"),
    [
        ("HDR", "Demo.2026.2160p.WEB-DL.HDR", True),
        ("HDR", "HDR.Demo.2026.2160p.WEB-DL", True),
        ("HDR", "Demo.2026.[HDR].2160p.WEB-DL", True),
        ("HDR", "Demo.2026.1080p.HDRip.x264", False),
        ("DV", "Demo.2026.2160p.WEB-DL-DV", True),
        ("DV", "Demo.2026.DVD.x264", False),
        ("SDR", "Demo.2026.1080p.WEB-DL-SDR", True),
        ("杜比视界", "Demo.2026.2160p.DOVI.H265", True),
        ("杜比视界", "Demo.2026.2160p.DolbyVision.H265", True),
        ("杜比视界", "Demo.2026.2160p.Dolby-Vision.H265", True),
    ],
)
def test_runtime_effect_boundary_matches_edges_and_excludes_false_positives(
    effect: str, title: str, should_match: bool
):
    """
    运行期特效匹配兼容首尾与符号边界，同时排除 HDRip/DVD 误命中。
    """
    helper = TorrentHelper()
    torrent = TorrentInfo(title=title, description="", size=1024)
    assert helper.filter_torrent(torrent, {"effect": effect}) is should_match
    assert resolve_runtime_filter_pattern("effect", effect) is not None


def test_filter_torrent_supports_short_labels_and_subscribe_get_params():
    """
    短标签条件在 filter_torrent 与 SubscribeChain.get_params 中均可正确展开生效。
    """
    helper = TorrentHelper()
    torrent = TorrentInfo(title="Movie.2026.2160p.WEB-DL.H265.HDR", description="", size=2048)
    assert helper.filter_torrent(
        torrent, {"resolution": "4K", "quality": "WEB-DL", "effect": "HDR"}
    ) is True

    low_res = TorrentInfo(title="Movie.2026.1080p.WEB-DL.H265.HDR", description="", size=2048)
    rejections: list[dict] = []
    assert helper.filter_torrent(
        low_res, {"resolution": "4K"}, rejection_details=rejections
    ) is False
    assert rejections[0]["code"] == "param_resolution_missed"
    assert rejections[0]["expected"] == "4K"

    fake_sub = SimpleNamespace(
        include=None,
        exclude=None,
        quality="H265",
        resolution="4K",
        effect="杜比视界",
    )
    with patch("app.chain.subscribe.SystemConfigOper.get", return_value={}):
        params = SubscribeChain.get_params(fake_sub)
    assert params["quality"] == "[Hx].?265|HEVC"
    assert params["resolution"] == "4K|2160p|x2160"
    assert params["effect"] == r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+"


def test_subscribe_oper_normalizes_short_labels_and_prevents_complete_delete_race():
    """
    SubscribeOper 新增/更新自动展开短标签；原子完成防止已删除订阅被旧快照重建历史。
    """
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(engine)
    SessionLocal = sessionmaker(bind=engine)

    with SessionLocal() as db:
        oper = SubscribeOper(db)
        mediainfo = MediaInfo(title="竞态测试剧", year="2026", tmdb_id=9001, type=MediaType.TV)
        sid, msg = oper.add(
            mediainfo,
            season=1,
            quality="WEB-DL",
            resolution="4K",
            effect="HDR",
        )
        assert "成功" in msg
        sub = oper.get(sid)
        assert sub is not None
        assert sub.quality == "WEB-?DL|WEB-?RIP"
        assert sub.resolution == "4K|2160p|x2160"
        assert sub.effect == r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"

        oper.update(sid, {"resolution": "1080p"})
        sub = oper.get(sid)
        assert sub.resolution == "1080[pi]|x1080"

        # 1. 模拟并发删除后，拿着旧快照尝试完成 -> 应返回 False 且不写入历史
        stale_snapshot = sub.to_dict()
        oper.delete(sid)
        assert oper.complete(sid, stale_snapshot) is False
        assert db.query(SubscribeHistory).count() == 0

        # 2. 新建一个订阅并正常完成 -> 首次返回 True，第二次重复完成返回 False，仅写一条历史
        sid2, _ = oper.add(
            MediaInfo(title="正常完成剧", year="2026", tmdb_id=9002, type=MediaType.TV),
            season=1,
        )
        sub2 = oper.get(sid2)
        snapshot2 = sub2.to_dict()
        assert oper.complete(sid2, snapshot2) is True
        assert oper.get(sid2) is None
        assert db.query(SubscribeHistory).count() == 1
        assert oper.complete(sid2, snapshot2) is False
        assert db.query(SubscribeHistory).count() == 1


@pytest.mark.parametrize(
    ("pattern", "expect_allowed"),
    [
        # 此前 Schema 放行但运行期误拒的 7 类固定次数正则：统一安全放行且运行期可编译
        ("(?:a|ab){2}", True),
        ("(?:foo|foobar){2}", True),
        ("(a+){2}", True),
        ("(a?){2}", True),
        ("(.+){2}", True),
        ("(.*){2}", True),
        ("(a|){2}", True),
        # 此前 Schema 拦截但运行期放行的 2 类高危正则及经典 ReDoS：双端统一拦截
        ("a{1,2000}", False),
        (".*.*.*.*x", False),
        ("(a+)+$", False),
        ("(a|aa)+$", False),
        ("(A|aa)+$", False),
        ("(a?)+$", False),
        ("[unclosed", False),
    ],
)
def test_schema_and_runtime_redos_guard_strictly_aligned(pattern: str, expect_allowed: bool):
    """Schema 校验与运行期 compile_safe_filter_regex 必须采用同一套 ReDoS 判定口径。"""
    compile_safe_filter_regex.cache_clear()
    schema_ok = True
    try:
        validated = validate_subscribe_regex_pattern("包含", pattern)
        schema_ok = validated is not None
    except ValueError:
        schema_ok = False
    runtime_ok = compile_safe_filter_regex(pattern) is not None
    assert schema_ok is expect_allowed
    assert runtime_ok is expect_allowed

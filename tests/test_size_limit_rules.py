"""
过滤规则体积限制（单集、双集、离散多集、整季/多季合集、单值与单位、诊断展示）双端回归测试。
"""

from types import SimpleNamespace
from unittest.mock import patch

import pytest

from app.core.config import settings
from app.core.context import MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper.torrent import TorrentHelper
from app.modules.filter import FilterModule
from app.schemas.types import MediaType
from app.utils import rust_accel
from app.utils.size_filter import (
    extract_ongoing_pack_episode_count,
    format_actual_size,
    format_size_rule_expected,
    parse_size_range,
)

GiB = 1024 ** 3
MiB = 1024 ** 2


def _make_filter_module(size_range: str) -> FilterModule:
    module = FilterModule()
    module.rulehelper = SimpleNamespace(
        get_rule_group_by_media=lambda media=None, group_names=None: [
            SimpleNamespace(name="SizeGroup", rule_string="SZRULE")
        ]
    )
    module.rule_set = {"SZRULE": {"size_range": size_range}}
    return module


def test_parse_size_range_supports_single_value_units_and_rejects_invalid() -> None:
    """统一体积解析器应支持纯数字单值下限、B/K/M/G/T 单位、反区间归一，并拒绝非法输入。"""
    assert parse_size_range("0") == ("gte", 0.0, None)
    assert parse_size_range("1000") == ("gte", 1000 * MiB, None)
    assert parse_size_range("1.5G") == ("gte", 1.5 * GiB, None)
    assert parse_size_range("500MB-2GB") == ("between", 500 * MiB, 2 * GiB)
    assert parse_size_range("8G-1G") == ("between", 1 * GiB, 8 * GiB)
    assert parse_size_range("<=5GiB") == ("lte", 0.0, 5 * GiB)
    assert parse_size_range(">512K") == ("gt", 512 * 1024.0, None)

    for invalid in ("", "   ", "-10", "-10-200", "100-", "0-inf", "nan-10", ">=abc", "100XB"):
        assert parse_size_range(invalid) == ("unknown", 0.0, None)

    assert format_size_rule_expected("1G-8G") == "1G-8G"
    assert format_size_rule_expected("<=5GB", size_rule="lte") == "<= 5GB"
    assert format_size_rule_expected("<1000", size_rule="lt") == "< 1000 MB"
    assert format_actual_size(3 * GiB, 1) == "3.0G"
    assert format_actual_size(120 * GiB, 12) == "10.0G/集 (总120.0G / 12集)"


@pytest.mark.parametrize("engine", ["python", "rust"])
def test_size_limit_single_pack_multi_season_ongoing_and_discrete_dual_engine(engine: str) -> None:
    """单集/双集/离散多集/无集数整季/多季合集/连载合集在规则组（Py/Rust）与 tv_size 均准确折算。"""
    if engine == "rust" and not rust_accel.is_available():
        pytest.skip("moviepilot_rust 扩展未安装")

    breaking_bad_media = MediaInfo(
        type=MediaType.TV,
        title="绝命毒师",
        seasons={1: list(range(1, 8)), 2: list(range(1, 14)), 3: list(range(1, 14))},
    )
    dark_media = MediaInfo(
        type=MediaType.TV,
        title="暗黑",
        seasons={1: list(range(1, 11)), 2: list(range(1, 9)), 3: list(range(1, 9))},
    )
    variety_media = MediaInfo(
        type=MediaType.TV,
        title="大侦探",
        season_info=[{"season_number": 3, "episode_count": 12}],
    )

    # 所有用例真实单集均在 1.4G ~ 5.6G 区间，均应通过 "1G-8G"（等价 "1024-8192"）
    pass_cases = [
        (
            TorrentInfo(
                title="Breaking Bad S01 2160p Netflix WEB-DL DDP5.1 H.265-HDSWEB",
                description="绝命毒师 第一季",
                size=30.29 * GiB,
            ),
            breaking_bad_media,
        ),
        (
            TorrentInfo(
                title="Who Is The Murderer S03 2017 1080p WEB-DL H264 AAC-ADWeb",
                description="明星大侦探 第三季",
                size=33.55 * GiB,
            ),
            variety_media,
        ),
        (
            TorrentInfo(
                title="Dark.S01-S03.Complete.2160p.NF.WEB-DL.DDP.5.1.H.265-ADWeb",
                description="暗黑 第1-3季 全集",
                size=144.0 * GiB,
            ),
            dark_media,
        ),
        (
            TorrentInfo(
                title="Natural High S04 2026 2160p TX WEB-DL H265-ADWeb",
                description="现在就出发 第四季 更新至第18期",
                size=72.0 * GiB,
            ),
            None,
        ),
        (
            TorrentInfo(
                title="Some.Drama.S01.2025.2160p.WEB-DL.H265-ADWeb",
                description="某热播剧 更至十二集",
                size=48.0 * GiB,
            ),
            None,
        ),
        (
            TorrentInfo(
                title="Joy of Life 2019 S01 WEB-DL 2160p H265 AAC-ADWeb",
                description="庆余年 第一季 全46集 4K",
                size=66.24 * GiB,
            ),
            None,
        ),
        (
            TorrentInfo(
                title="The.Last.of.Us.S01E01-E02.2160p.HMAX.WEB-DL.DDP5.1.H.265-ADWeb",
                description="最后生还者 第一季 第1-2集",
                size=9.0 * GiB,
            ),
            None,
        ),
        (
            TorrentInfo(
                title="Test.Show.S01E01E03E05.2025.2160p.WEB-DL.H265-ADWeb",
                description="",
                size=4.5 * GiB,
            ),
            None,
        ),
    ]

    mod_gb = _make_filter_module("1G-8G")
    mod_single_min = _make_filter_module("1000")
    mod_zero = _make_filter_module("0")

    with patch("app.modules.filter.rust_accel.is_enabled", return_value=(engine == "rust")):
        for torrent, media in pass_cases:
            assert mod_gb.filter_torrents(["SizeGroup"], [torrent], mediainfo=media, custom_words=["#"]) == [torrent], (
                f"[{engine}] 应通过 1G-8G: {torrent.title}"
            )
            assert mod_single_min.filter_torrents(["SizeGroup"], [torrent], mediainfo=media, custom_words=["#"]) == [torrent]
            assert mod_zero.filter_torrents(["SizeGroup"], [torrent], mediainfo=media, custom_words=["#"]) == [torrent]
            assert TorrentHelper.filter_torrent(
                torrent,
                {"tv_size": "1G-8G"},
                mediainfo=media,
                custom_words=["#"],
            ) is True, f"tv_size 应通过 1G-8G: {torrent.title}"

        # 超标整季包（12集 120G -> 10G/集 > 8G）应被精准拒绝且诊断清晰展示单集体积
        over_pack = TorrentInfo(
            title="Haha.S06.2026.2160p.WEB-DL.H265-ADWeb",
            description="哈哈哈哈哈 第六季 全12期",
            size=120 * GiB,
        )
        rule_rejections: list[dict] = []
        assert mod_gb.filter_torrents(
            ["SizeGroup"], [over_pack], rejection_details=rule_rejections, custom_words=["#"]
        ) == []
        assert rule_rejections[0]["expected"] == "1G-8G"
        assert rule_rejections[0]["actual"] == "10.0G/集 (总120.0G / 12集)"

        param_rejections: list[dict] = []
        assert TorrentHelper.filter_torrent(
            over_pack,
            {"tv_size": "1G-8G"},
            rejection_details=param_rejections,
            custom_words=["#"],
        ) is False
        assert param_rejections[0]["code"] == "param_size_mismatch"
        assert param_rejections[0]["expected"] == "1G-8G"
        assert param_rejections[0]["actual"] == "10.0G/集 (总120.0G / 12集)"


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_discrete_episodes_and_ongoing_subtitle_do_not_corrupt_single_episode(
    monkeypatch: pytest.MonkeyPatch,
    rust_enabled: bool,
) -> None:
    """离散多集双端保留真实集号列表，且副标题含「更新至」不污染单集集号。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    discrete = MetaInfo("Test.Show.S01E01E03E05.2025.2160p.WEB-DL.H265-ADWeb", custom_words=["#"])
    assert discrete.begin_episode == 1
    assert discrete.end_episode == 5
    assert discrete.total_episode == 3
    assert discrete.episode_list == [1, 3, 5]

    # 连续区间仍保持全部集数
    rng = MetaInfo("Test.Show.S01E01-E05.2025.2160p.WEB-DL.H265-ADWeb", custom_words=["#"])
    assert rng.total_episode == 5
    assert rng.episode_list == [1, 2, 3, 4, 5]

    # 单集副标题带「更新至第18期」不被污染成 18 集
    single = MetaInfo(
        "Natural High S04E05 2026 2160p TX WEB-DL H265-ADWeb",
        subtitle="现在就出发 第四季 第5期 | 更新至第18期",
        custom_words=["#"],
    )
    assert single.begin_episode == 5
    assert single.total_episode == 1
    assert extract_ongoing_pack_episode_count("现在就出发 第四季 更新至第18期") == 18
    assert extract_ongoing_pack_episode_count("某剧 更至十二集") == 12

    # MiKan/7³ACG 无括号加号特典合集（01-28+SPx11 / 29-38+SPx11）双端一致识别真实集数
    mikan_full = MetaInfo(
        "[7³ACG] 葬送的芙莉莲/Sousou no Frieren S01 | 01-28+SPx11 [简繁字幕] BDrip 1080p HEVC-10bit FLAC",
        custom_words=["#"],
    )
    assert mikan_full.begin_episode == 1
    assert mikan_full.end_episode == 28
    assert mikan_full.total_episode == 28

    mikan_part = MetaInfo(
        "[7³ACG] 葬送的芙莉莲/Sousou no Frieren S01 | 29-38+SPx11 [简繁字幕] BDrip 1080p HEVC-10bit FLAC",
        custom_words=["#"],
    )
    assert mikan_part.begin_episode == 29
    assert mikan_part.end_episode == 38
    assert mikan_part.total_episode == 10

"""杜比视界 P8 / P7 / P5 内置分档规则与结构化 any_of 过滤引擎回归测试。"""

from types import SimpleNamespace

import pytest

from app.core.context import MediaInfo, TorrentInfo
from app.modules.filter import FilterModule
from app.modules.filter.builtin_rules import BUILTIN_RULE_SET
from app.schemas.subscribe import has_regex_redos_risk
from app.utils import rust_accel


def _make_filter_module(rule_name: str, rule_string: str) -> FilterModule:
    """构造不依赖数据库配置的过滤模块实例。"""
    module = FilterModule()
    module.rulehelper = SimpleNamespace(
        get_rule_group_by_media=lambda media=None, group_names=None: [
            SimpleNamespace(name=rule_name, rule_string=rule_string)
        ]
    )
    module.rule_set = dict(BUILTIN_RULE_SET)
    return module


def _run_filter(rule_string: str, torrents: list[TorrentInfo], *, use_rust: bool) -> list[TorrentInfo]:
    """分别通过 Python 路径与 Rust 路径执行过滤，确保双端语义 100% 等价。"""
    module = _make_filter_module("test", rule_string)
    if use_rust:
        assert rust_accel.supports_filter_rule_any_of(), "本地测试环境应加载含 FILTER_RULE_ANY_OF 的 Rust 扩展"
        return module.filter_torrents(
            rule_groups=["test"],
            torrent_list=list(torrents),
            mediainfo=MediaInfo(),
        )
    return module._FilterModule__filter_torrents_with_python(
        groups=[{"name": "test", "rule_string": rule_string}],
        torrent_list=list(torrents),
        mediainfo=MediaInfo(),
    )


def _classify(title: str, description: str = "", labels: list[str] | None = None, *, use_rust: bool) -> str:
    """对单条种子执行 DOLBY / DVP8 / DVP7 / DVP5 分类，并断言三档两两互斥。"""
    torrent = TorrentInfo(
        site_name="audiences",
        title=title,
        description=description,
        labels=labels or [],
    )
    hits = [
        rule_id
        for rule_id in ("DVP8", "DVP7", "DVP5")
        if _run_filter(rule_id, [torrent], use_rust=use_rust)
    ]
    assert len(hits) <= 1, f"三档规则必须严格互斥，但 {title!r} 同时命中 {hits}"
    is_dolby = bool(_run_filter("DOLBY", [torrent], use_rust=use_rust))
    if hits:
        assert is_dolby, f"分档 {hits[0]} 必须是 DOLBY 子集，但 {title!r} 未命中 DOLBY"
        return hits[0]
    return "GRAY" if is_dolby else "NONE"


def test_builtin_dv_profile_regexes_pass_redos_guard():
    """DOLBY 与 DVP8/DVP7/DVP5 的全部原子正则均无 ReDoS 风险，且不含跨串 .*。"""
    for rule_id in ("DOLBY", "DVP8", "DVP7", "DVP5"):
        spec = BUILTIN_RULE_SET[rule_id]
        for pattern in (*spec.get("include", []), *spec.get("exclude", [])):
            assert not has_regex_redos_risk(pattern), f"{rule_id} 触发 ReDoS 检查: {pattern}"
            assert ".*" not in pattern, f"{rule_id} 原子正则不应含跨串 .*: {pattern}"
        for branch in spec.get("any_of", []):
            for pattern in (*branch.get("include_all", []), *branch.get("exclude", [])):
                assert not has_regex_redos_risk(pattern), f"{rule_id} any_of 触发 ReDoS 检查: {pattern}"
                assert ".*" not in pattern, f"{rule_id} any_of 原子正则不应含跨串 .*: {pattern}"


@pytest.mark.parametrize(
    ("expected", "title", "description"),
    [
        # === P8：流媒体 + HDR / HLG / Hybrid ===
        ("DVP8", "The Kardashians S08E08 DV HDR 2160p DSNP WEB-DL DDP 5.1 H.265-NTb", ""),
        ("DVP8", "Coyote vs. Acme 2026 2160p iT WEB-DL DDP 5.1 DV HDR10+ HEVC-BYNDR", ""),
        ("DVP8", "Masters of the Universe 2026 2160p AMZN WEB-DL DV HDR H265 DDP5.1 Atmos-BiVerse@ADWeb", ""),
        ("DVP8", "City of God S01 2024 2160p MAX WEB-DL x265 DV HDR DDP5.1 Atmos-ADWeb", ""),
        ("DVP8", "The Matrix Resurrections 2021 Hybrid 2160p WEB-DL HEVC DD+ 5.1 Atmos DoVi-SumVision", ""),
        ("DVP8", "Some Documentary 2026 2160p ATVP WEB-DL DV HLG H.265-NTb", "Profile 8.4"),
        ("DVP8", "Percy Jackson S03E06 DV HDR 2160p WEB H265-CAKES", "Scene WEB HDR+DV"),
        ("DVP8", "Some Movie 2026 2160p AMZN WEB-DL DV HDR+ H.265-FLUX", "简写 HDR+"),
        # === P8：蓝光重编码（有/无 HDR、2160p/1080p、显式 P8/单层杜比） ===
        ("DVP8", "The Italian Job 2003 2160p UHD BluRay x265 10bit DV DTS-HD MA 5.1-ADE", "【单层杜比】"),
        ("DVP8", "Coyote vs Acme 2026 2160p UHD BluRay DoVi x265 10bit DTS-WiKi", ""),
        ("DVP8", "Killers of The Flower Moon 2023 UHD BluRay 2160p x265 10bit DoVi mUHD-FRDS", ""),
        ("DVP8", "Les amants du Pont-Neuf 1991 1080p UHD BluRay FLAC2.0 DoVi HDR10 x265-PTer", ""),
        ("DVP8", "Weathering With You 2019 2160p UHD BluRay 10bit DoVi x265-beAst", "天气之子 /杜比p8"),
        ("DVP8", "The Shadow's Edge 2025 2160p GER UHD BluRay x265 10bit DV-beAst", "【杜比单层】"),
        ("DVP8", "Custom Movie 2026 2160p DV Profile 8.1 HEVC-Group", ""),
        ("DVP8", "Avatar 2009 Hybrid 2160p UHD BluRay REMUX DV HDR10 HEVC-FraMeSToR", "Dolby Vision Profile 8.1"),
        # === P7：显式 P7/FEL/MEL/双层、非 Hybrid Remux、蓝光原盘 ===
        ("DVP7", "The Italian Job 2003 UHD BluRay 2160p 10bit DoVi x265-beAst", "偷天换日/杜比p7双层"),
        ("DVP7", "Joker 2019 Repack UHD BluRay 2160p 10bit DoVi TrueHD Atmos 7.1 x265-beAst", "小丑/杜比p7单层"),
        ("DVP7", "2001 A Space Odyssey 1968 2160p UHD BluRay Remux HEVC DV-ADE", "【双层杜比】"),
        ("DVP7", "For a Few Dollars More 1965 UHD BluRay 2160p REMUX DoVi HDR10 HEVC-UBits", ""),
        ("DVP7", "The Italian Job 2003 2160p UHD BluRay Remux HEVC DV DTS-HD MA 5.1-ADE", ""),
        ("DVP7", "Test BDREMUX 2026 2160p UHD BDREMUX HEVC DV-Group", ""),
        ("DVP7", "The Lovers on the Bridge 1991 2160p USA UHD Blu-ray DoVi HDR10 HEVC-TMT", ""),
        ("DVP7", "2001 A Space Odyssey 1968 2160p UHD Blu-ray HEVC DTS-HD MA 5.1-PTer", "HDR10，杜比视界"),
        ("DVP7", "2001 A Space Odyssey 1968 2160p CC UHD Blu-ray DVHDR10+ HEVC-DiY@HDHome", "紧贴 DVHDR10+"),
        ("DVP7", "Avatar 2009 Hybrid 2160p UHD BluRay REMUX DV HDR10 HEVC-CiNEPHiLES", "DV FEL 双层杜比"),
        ("DVP7", "Custom Movie 2026 2160p DV dvhe.07.06 BL+EL+RPU-Group", ""),
        # === P5：纯流媒体无 HDR（含国内外全平台、WEB-DL x265、Scene WEB、1080p） ===
        ("DVP5", "Still A Family S01E27 2026 2160p TX WEB-DL H265 DV DDP5.1-ADWeb", "腾讯极光"),
        ("DVP5", "Clandestine Mission S01E05 2026 2160p YK HQ WEB-DL H265 DV AAC-ADWeb", "优酷"),
        ("DVP5", "River of No Return S01E15 2026 2160p iQIYI WEB-DL H265 DV DDP5.1-ADWeb", "爱奇艺"),
        ("DVP5", "Spider-Man Far From Home 2019 2160p DSNP WEB-DL x265 DV DDP5.1-ADWeb", "WEB-DL写x265无HDR"),
        ("DVP5", "Yellowjackets S04E02 DV 2160p WEB h265-ETHEL", "Scene WEB 无HDR"),
        ("DVP5", "Cyberpunk Edgerunners S02 2026 1080p NF WEB-DL DV H265 DDP5.1-ADWeb", ""),
        ("DVP5", "Custom Movie 2026 2160p DV P5 HEVC-Group", ""),
        ("DVP5", "Custom Movie 2026 2160p DV dvhe.05.06-Group", ""),
        # === 灰区（保留在 DOLBY，不盲猜分档） ===
        ("GRAY", "A Clockwork Orange 1971 UHD BluRay 2160p DTS-HD MA 5.1 DV HEVC HYBRID REMUX-FraMeSToR", ""),
        ("GRAY", "Avatar The Way of Water 2022 Hybrid 2160p UHD Blu-ray Remux DV HDR10 HEVC-CiNEPHiLES", ""),
        ("GRAY", "Mystery Movie 2026 2160p DV HEVC-Unknown", "无来源且无显式Profile"),
        # === 防误判对抗用例 ===
        ("DVP7", "Madame Web 2024 2160p UHD BluRay REMUX HEVC DV TrueHD 7.1 Atmos-FraMeSToR", "蜘蛛夫人"),
        ("DVP7", "Madame Web 2024 2160p USA UHD Blu-ray DV HDR10 HEVC TrueHD 7.1 Atmos-MTeam", "蜘蛛夫人 原盘"),
        ("DVP8", "Madame Web 2024 2160p UHD BluRay x265 10bit DV HDR TrueHD 7.1 Atmos-WiKi", "蜘蛛夫人"),
        ("DVP5", "Madame Web 2024 2160p MA WEB-DL DDP 5.1 Atmos DV H.265-FLUX", "蜘蛛夫人"),
        ("DVP8", "Braveheart 1995 2160p UHD BluRay x265 10bit DV HDR-WiKi", "主演: Mel Gibson 梅尔·吉布森 / 原盘特效字幕"),
        ("DVP8", "Speed 1994 2160p UHD BluRay x265 DV-Test", "生死时速 双层巴士惊魂"),
        ("DVP5", "Some Movie 2026 2160p DSNP WEB-DL x265 DV DDP5.1-ADWeb", "流媒体写x265无HDR"),
        ("NONE", "Persona 5 The Animation S01 1080p BluRay x265-Test", "女神异闻录5 P5 动画"),
        ("NONE", "Regular Movie 2026 2160p UHD BluRay REMUX HDR10 HEVC-FraMeSToR", "纯HDR10无DV"),
        ("NONE", "Regular Movie 2026 2160p WEB-DL HDR10+ H.265-FLUX", "纯HDR10+不含杜比视界"),
        ("NONE", "Regular Movie 2026 1080p DVDRip x265-WiKi", "非DV"),
    ],
)
def test_dv_profile_classification_python_and_rust_parity(expected: str, title: str, description: str):
    """Python 与 Rust 双引擎在各类真实与对抗用例上均精准分档且 0 偏差。"""
    assert _classify(title, description, use_rust=False) == expected
    assert _classify(title, description, use_rust=True) == expected


def test_dv_profile_super_long_subtitle_never_hits_rust_backtrack_limit():
    """5,000 字符超长副标题下，结构化 any_of 规则在 Rust 与 Python 双端均线性通过，不触发回溯超限。"""
    long_desc = "超长副标题演员表与剧情简介说明测试文本" * 300
    cases = [
        ("DVP8", "Spider-Man Far from Home 2019 2160p UHD BluRay x265 10bit DV-HiDt"),
        ("DVP8", "The Kardashians S08E08 DV HDR 2160p DSNP WEB-DL DDP 5.1 H.265-NTb"),
        ("DVP7", "2001 A Space Odyssey 1968 2160p UHD BluRay Remux HEVC DV-ADE"),
        ("DVP7", "2001 A Space Odyssey 1968 2160p UHD Blu-ray DVHDR10+ HEVC-DiY@HDHome"),
        ("DVP5", "War of Thorns S01 2026 2160p TX WEB-DL H265 DV DDP5.1-ADWeb"),
    ]
    for expected, title in cases:
        assert _classify(title, long_desc, use_rust=False) == expected
        assert _classify(title, long_desc, use_rust=True) == expected


def test_not_dvp5_keeps_p8_p7_and_hybrid_remux_while_blocking_p5():
    """验证高频表达式 `!DVP5` 与优先级链 `DVP8 > DVP7 > DOLBY` 的双端行为。"""
    torrents = [
        TorrentInfo(site_name="s", title="Movie 2026 2160p TX WEB-DL H265 DV DDP5.1-ADWeb"),
        TorrentInfo(site_name="s", title="Movie 2026 2160p NF WEB-DL DV HDR H.265-FLUX"),
        TorrentInfo(site_name="s", title="Movie 2026 2160p UHD BluRay REMUX DV HEVC-FraMeSToR"),
        TorrentInfo(site_name="s", title="Movie 2026 Hybrid 2160p UHD BluRay REMUX DV HDR HEVC-CiNEPHiLES"),
    ]
    for use_rust in (False, True):
        kept = _run_filter("!DVP5", torrents, use_rust=use_rust)
        assert [t.title for t in kept] == [t.title for t in torrents[1:]]

        ranked = _run_filter("DVP8 > DVP7 > DOLBY", torrents, use_rust=use_rust)
        pri_by_title = {t.title: t.pri_order for t in ranked}
        assert pri_by_title[torrents[1].title] == 100  # DVP8
        assert pri_by_title[torrents[2].title] == 99   # DVP7
        assert pri_by_title[torrents[3].title] == 98   # Hybrid REMUX 灰区由 DOLBY 承接
        assert pri_by_title[torrents[0].title] == 98   # DVP5 由 DOLBY 承接


def test_any_of_rejection_details_and_legacy_rust_fallback(monkeypatch):
    """验证未命中 any_of 时输出可读拒绝诊断，且旧版 Rust 无 FILTER_RULE_ANY_OF 时自动回退 Python。"""
    module = _make_filter_module("p8", "DVP8")
    t_p5 = TorrentInfo(site_name="s", title="Movie 2026 2160p TX WEB-DL H265 DV DDP5.1-ADWeb")
    rejections: list[dict] = []

    monkeypatch.setattr(rust_accel, "supports_filter_rule_any_of", lambda: False)
    assert rust_accel.filter_torrents(
        groups=[{"name": "p8", "rule_string": "DVP8"}],
        torrent_list=[t_p5],
        rule_set=module.rule_set,
        mediainfo=MediaInfo(),
    ) is None

    kept = module.filter_torrents(
        rule_groups=["p8"],
        torrent_list=[t_p5],
        mediainfo=MediaInfo(),
        rejection_details=rejections,
    )
    assert kept == []
    assert any(
        item.get("code") == "include_missed"
        and item.get("rule") == "DVP8"
        and item.get("expected") == "杜比视界 P8 特征"
        for item in rejections
    )

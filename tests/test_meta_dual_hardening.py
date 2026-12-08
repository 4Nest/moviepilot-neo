"""
Python 与 Rust 双端 MetaInfo & Variant 加固回归测试。

覆盖 #264 / #265 / #267 全部双端必修复项：
1. Neo 模板末尾 `[Variant]`（含完整规格版 collector 全部合法后继、英文标题、合理自由槽位、非 ASCII 自定义标签）及严格防误杀；
2. 整季正片合集包中文数字、前置 `先导片+全N期` 与父目录 `全集`/`合集+加更/花絮` 护栏；
3. 欧美剧常见单集名（Pilot/Live/Special）与复合短语（Plus.One/Pure.Evil/Extra.Credit）防误杀及华语综艺零回归；
4. 中文上下集 `part`、`S01D02` 蓝光原盘、含 `/` 片名防截断、`[SweetSub][孤独摇滚！]`、`[2160p] [100]` 及双端片名/规格分歧对齐；
5. 二次整理幂等（`-releaseGroup-Part1`、`DoVi.HDR10Plus`、`DIY@Audies`、裸 `E00`、多 `{tmdb-ID}`、伴随字幕后缀、`Ma10p_1080p`）。
"""

from pathlib import Path
from unittest.mock import patch

import pytest

from app.core.meta.metavideo import MetaVideo
from app.core.meta.variant import ContentVariantMatcher, clear_content_variant_cache, match_subtitle_safe
from app.core.metainfo import MetaInfo, MetaInfoPath, clear_rust_parse_options_cache, find_metainfo
from app.schemas.types import MediaType
from app.utils import rust_accel


def _parse_both(title: str, subtitle: str | None = None):
    """返回 (rust_meta, python_meta) 便于双端逐字段对拍。"""
    assert rust_accel.is_enabled(), "测试环境应已启用 Rust 加速扩展"
    rust_meta = MetaInfo(title, subtitle=subtitle)
    with (
        patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None),
        patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None),
    ):
        py_meta = MetaInfo(title, subtitle=subtitle)
    return rust_meta, py_meta


def _parse_path_both(path: Path):
    """返回路径入口的 (rust_meta, python_meta) 便于双端逐字段对拍。"""
    assert rust_accel.is_enabled(), "测试环境应已启用 Rust 加速扩展"
    rust_meta = MetaInfoPath(path)
    with (
        patch("app.core.metainfo.rust_accel.parse_metainfo_path", return_value=None),
        patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None),
        patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None),
    ):
        py_meta = MetaInfoPath(path)
    return rust_meta, py_meta


@pytest.mark.parametrize(
    ("title", "expected"),
    [
        # 完整规格版 collector 全称/简写平台后继
        ("大侦探 - S10E01 - [2160p] [FriendNight].WeTV.WEB-DL.H265-ADWeb.mkv", "FriendNight"),
        ("大侦探 - S10E01 - [2160p] [Airport].Netflix.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].Amazon.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].Disney+.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].Apple TV+.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].MIGU.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].CCTV.HDTV.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].Max.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].Discovery Channel.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].friDay.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].KKTV.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].TVING.WEB-DL.H265-ADWeb.mkv", "Airport"),
        # 无 webSource 直连技术词后继
        ("大侦探 - S10E01 - [2160p] [Airport].UHD.BluRay.x265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].BDRip.AV1.10bit.OPUS-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].UHDTV.VP9.HLG.TrueHD-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].SDR.DoVi.PCM.MP2-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [100].10bit.10bit-ADWeb.mkv", "100"),
        # 直连制作组与压制者@官组
        ("大侦探 - S10E01 - [2160p] [Airport]-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport]-BiVerse@ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport]-BiVerse@ADWeb-Part1.mkv", "Airport"),
        # 英文标题 + 自由槽位 + 非 ASCII 自定义标签
        ("Keep Running - S14E01 - 2160p [Airport].mkv", "Airport"),
        ("Keep Running - S14E01 - 2160p [FriendNight].mkv", "FriendNight"),
        ("Keep Running - S14E01 - 2160p [100].mkv", "100"),
        ("现在就出发 - S04E01 - 1080p [Camp].mkv", "Camp"),
        ("现在就出发 - S04E01 - 1080p [Journey].mkv", "Journey"),
        ("现在就出发 - S04E01 - 2160p [未播].mkv", "未播"),
        ("现在就出发 - S04E01 - 2160p [售后篇].mkv", "售后篇"),
    ],
)
def test_dual_collector_bracket_variant_reverse_parse(title: str, expected: str) -> None:
    """验证 Neo 模板末尾 `[Variant]` 在 Rust 与 Python 双端全部精准还原。"""
    clear_content_variant_cache()
    clear_rust_parse_options_cache()
    r_meta, p_meta = _parse_both(title)
    assert r_meta.content_variant == expected
    assert p_meta.content_variant == expected


@pytest.mark.parametrize(
    "title",
    [
        "暗黑 - S01E01 - 2160p [Secrets].mkv",
        "鬼灭之刃 - S01E01 - 1080p [LoliHouse].mkv",
        "鬼灭之刃 - S01E01 - 1080p [ANi].mkv",
        "鬼灭之刃 - S01E01 - 1080p [SweetSub].mkv",
        "剧名 - S01E01 - 2160p [10bit].mkv",
        "剧名 - S01E01 - 2160p [HDR].mkv",
        "剧名 - S01E01 - [2160p].mkv",
        "剧名 - S01E01 - 2160p [简繁中字].mkv",
        "Dark - S01E01 - 2160p [Secrets].mkv",
    ],
)
def test_dual_bracket_variant_false_positive_guards(title: str) -> None:
    """黑名单单集名、字幕组、技术词与语言标签必须双端 100% 返回 None。"""
    r_meta, p_meta = _parse_both(title)
    assert r_meta.content_variant is None
    assert p_meta.content_variant is None


def test_dual_season_pack_chinese_digits_leading_pilot_and_parent_dir_guards() -> None:
    """验证中文数字整季包、前置先导片+全N期与父目录全集/合集护栏双端 0 误杀。"""
    pack_cases = [
        (
            "Wonderland S02 2022 2160p WEB-DL H265 AAC-ADWeb",
            "五十公里桃花坞2/五十公里桃花坞 第二季 全十期 含重逢篇+加更 *部分加更为1080p*",
        ),
        (
            "Keep Running 2024 S08 Complete 2160p WEB-DL H.265 DDP 2.0-PTerWEB",
            "奔跑吧 第八季 / 奔跑吧兄弟第十二季全十二期含加更| 导演: 姚译添",
        ),
        (
            "Circle of Sound 2023 S03 Complete 2160p WEB-DL H.265 AAC-PTerWEB",
            "声生不息·家年华/声生不息 第三季/先导片+全12期+超前营业+舞台纯享版+一镜到底版+特别版",
        ),
    ]
    for title, subtitle in pack_cases:
        assert match_subtitle_safe(subtitle, title=title, rules=()) == ""
        r_meta, p_meta = _parse_both(title, subtitle=subtitle)
        assert r_meta.content_variant is None
        assert p_meta.content_variant is None

    # 父目录全集/合集+加更/花絮不得污染正片子文件
    for path_str in [
        "/downloads/奔跑吧.S14.全集+加更版.2160p/Keep.Running.S14E01.2026.2160p.WEB-DL-ADWeb.mkv",
        "/downloads/合集+花絮/Show.S01E02.2026.1080p.WEB-DL-ADWeb.mkv",
    ]:
        r_meta, p_meta = _parse_path_both(Path(path_str))
        assert r_meta.content_variant is None
        assert p_meta.content_variant is None

    # 正向衍生整季包保留识别
    r_plus, p_plus = _parse_both("现在就出发 S04 加更版 全16期 2160p-ADWeb")
    assert r_plus.content_variant == "Plus"
    assert p_plus.content_variant == "Plus"


def test_dual_western_episode_names_guard_and_chinese_variety_retention() -> None:
    """欧美剧常见单集名与复合短语双端防误杀，同时 100% 保留华语综艺变体识别。"""
    western_negatives = [
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x264-GROUP.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-WiKi.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-FRDS.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-CMCT.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-BeiTai.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-Audies.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-ADE.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-CHDWEB.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.AMZN.WEB-DL.DDP5.1.H.264-CHDWEB.mkv",
        "The.Boys.S01E01.Live.1080p.AMZN.WEB-DL.DDP5.1.H.264-FLUX.mkv",
        "The.Boys.S01E01.Live.1080p.BluRay.x265-WiKi.mkv",
        "The.Boys.S01E01.Live.1080p.NF.WEB-DL.H.265-HDSWEB.mkv",
        "Lost.S01E01.Special.1080p.BluRay.x264-GROUP.mkv",
        "Lost.S01E01.Special.1080p.BluRay.x264-WiKi.mkv",
        "Lost.S01E01.Special.1080p.BluRay.x264-FRDS.mkv",
        "Lost.S01E01.Special.1080p.DSNP.WEB-DL.DDP5.1-NTb.mkv",
        "Lost.S01E01.Special.1080p.DSNP.WEB-DL.DDP5.1-HHWEB.mkv",
        "Show.S01E05.Plus.One.1080p.WEB-DL.H264-GROUP.mkv",
        "Show.S01E05.Pure.Evil.1080p.AMZN.WEB-DL.H264-NTb.mkv",
        "Show.S01E05.Extra.Credit.1080p.NF.WEB-DL.H264-FLUX.mkv",
    ]
    for title in western_negatives:
        r_meta, p_meta = _parse_both(title)
        assert r_meta.content_variant is None, title
        assert p_meta.content_variant is None, title

    variety_positives = [
        ("Show.S01E02.Pilot.2026.2160p.WEB-DL-ADWeb.mkv", "Pilot"),
        ("Show.S01E02.Live.2026.2160p.WEB-DL-ADWeb.mkv", "Live"),
        ("Show.S01E02.Special.2026.2160p.WEB-DL-ADWeb.mkv", "Special"),
        ("Keep.Running.S14E01.Pilot.1080p.WEB-DL.H265-ADWeb.mkv", "Pilot"),
        ("Keep.Running.S14E01.Special.1080p.MGTV.WEB-DL-WiKi.mkv", "Special"),
        ("奔跑吧.S14E01.Special.1080p.BluRay.x265-WiKi.mkv", "Special"),
        ("奔跑吧.Keep.Running.S14E01.Plus.2026.2160p.WEB-DL-ADWeb.mkv", "Plus"),
        ("奔跑吧.Keep.Running.S14E01.Pure.2026.2160p.WEB-DL-ADWeb.mkv", "Pure"),
        ("奔跑吧.Keep.Running.S14E01.Extra.2026.2160p.WEB-DL-ADWeb.mkv", "Extra"),
    ]
    for title, expected in variety_positives:
        r_meta, p_meta = _parse_both(title)
        assert r_meta.content_variant == expected, title
        assert p_meta.content_variant == expected, title


def test_dual_chinese_part_bluray_s01d02_slash_titles_and_divergences() -> None:
    """验证中文上下集、S01D02 蓝光原盘、含斜杠片名、[孤独摇滚！]、[2160p] [100] 及双端分歧全部收敛。"""
    # 1. 中文上下集
    r_up, p_up = _parse_both("现在就出发 第四季 第03期上 2160p.WEB-DL-ADWeb.mkv")
    r_down, p_down = _parse_both("现在就出发 第四季 第03期下 2160p.WEB-DL-ADWeb.mkv")
    for m, expected_part in [(r_up, "Part1"), (p_up, "Part1"), (r_down, "Part2"), (p_down, "Part2")]:
        assert m.begin_season == 4
        assert m.begin_episode == 3
        assert m.part == expected_part

    r_ep_up, p_ep_up = _parse_both("某剧 第12集上 1080p.mkv")
    r_ep_down, p_ep_down = _parse_both("某剧 第12集下 1080p.mkv")
    assert r_ep_up.part == p_ep_up.part == "Part1"
    assert r_ep_down.part == p_ep_down.part == "Part2"

    # 2. 蓝光原盘 BREAKING_BAD_S01D02
    r_bd, p_bd = _parse_path_both(Path("/downloads/BREAKING_BAD_S01D02"))
    for m in (r_bd, p_bd):
        assert m.type == MediaType.TV
        assert m.en_name == "Breaking Bad"
        assert m.begin_season == 1
        assert m.part == "Disc2"

    # 3. 含 '/' 片名不被 Path(title).stem 截断
    r_face, p_face = _parse_both("Face/Off.1997.1080p.BluRay.x264-WiKi.mkv")
    assert r_face.en_name == p_face.en_name == "Face Off"
    assert r_face.year == p_face.year == "1997"

    r_bi, p_bi = _parse_both("中文片名 / English Name S01E01 1080p.mkv")
    assert r_bi.cn_name == p_bi.cn_name == "中文片名"
    assert r_bi.en_name == p_bi.en_name == "English Name"

    # 4. [SweetSub][孤独摇滚！][01][1080p][10bit][HDR].mkv
    r_bocchi, p_bocchi = _parse_both("[SweetSub][孤独摇滚！][01][1080p][10bit][HDR].mkv")
    assert r_bocchi.cn_name == p_bocchi.cn_name == "孤独摇滚！"
    assert r_bocchi.begin_episode == p_bocchi.begin_episode == 1

    # 5. [2160p] [100] 不误走 MetaAnime 丢 web_source / audio_encode
    r_100, p_100 = _parse_both("声生不息 - S06E01 - [2160p] [100].MGTV.WEB-DL.H265.DDP.2.0-ADWeb.mkv")
    for m in (r_100, p_100):
        assert isinstance(m, MetaVideo)
        assert m.web_source == "MGTV"
        assert m.audio_encode == "DDP 2.0"
        assert m.content_variant == "100"

    # 6. [Oshi no Ko] / 【我推的孩子】 / S04E01.V2 / Mob Psycho 100 / One Piece / 芙莉莲 / 闺蜜决
    r_oshi, p_oshi = _parse_both("[Oshi no Ko] S01E01 1080p WEB-DL H265.mkv")
    assert r_oshi.en_name == p_oshi.en_name == "Oshi No Ko"
    assert r_oshi.resource_type == p_oshi.resource_type == "WEB-DL"
    assert r_oshi.video_encode == p_oshi.video_encode == "H265"

    r_oshi_cn, p_oshi_cn = _parse_path_both(
        Path("/tv/【我推的孩子】 (2023)/Season 01/【我推的孩子】 - S01E01 - [1080p].WEB-DL.H265.mkv")
    )
    assert r_oshi_cn.cn_name == p_oshi_cn.cn_name == "我推的孩子"
    assert r_oshi_cn.resource_pix == p_oshi_cn.resource_pix == "1080p"
    assert r_oshi_cn.resource_type == p_oshi_cn.resource_type == "WEB-DL"
    assert r_oshi_cn.video_encode == p_oshi_cn.video_encode == "H265"

    r_v2, p_v2 = _parse_both("现在就出发.S04E01.V2.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv")
    assert r_v2.year == p_v2.year == "2026"
    assert r_v2.web_source == p_v2.web_source == "MGTV"
    assert r_v2.begin_season == p_v2.begin_season == 4
    assert r_v2.begin_episode == p_v2.begin_episode == 1

    for mob_title in (
        "[LoliHouse] Mob Psycho 100 [01][1080p].mkv",
        "Mob Psycho 100 [01][1080p].mkv",
    ):
        r_mob, p_mob = _parse_both(mob_title)
        assert r_mob.en_name == p_mob.en_name == "Mob Psycho 100", mob_title
        assert r_mob.begin_episode == p_mob.begin_episode == 1, mob_title

    r_op, p_op = _parse_both("[ANi] One Piece 航海王 - 1120 [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4")
    assert r_op.cn_name == p_op.cn_name == "航海王"
    assert r_op.en_name == p_op.en_name == "One Piece"
    assert r_op.name == p_op.name == "航海王"

    r_fr, p_fr = _parse_both("[LoliHouse] 葬送的芙莉莲 - 12.5 [1080p].mkv")
    assert r_fr.cn_name == p_fr.cn_name == "葬送的芙莉莲"
    assert r_fr.begin_episode is None and p_fr.begin_episode is None

    r_gmj, p_gmj = _parse_both(
        "Gui Mi Jue 2017 S01 Complete 1080p WEB-DL H.264 AAC-PTerWEB",
        subtitle="闺蜜决/38度青春/奔跑吧，依兰 全28集 | 导演: 李克龙",
    )
    assert r_gmj.cn_name == p_gmj.cn_name == "闺蜜决"


def test_dual_reorganize_idempotence_subtitles_and_ma10p() -> None:
    """验证二次整理幂等性（-Part1、多特效词、DIY、E00、多 tmdb、伴随字幕后缀、Ma10p）。"""
    # 1. -releaseGroup-Part1
    r_part, p_part = _parse_both(
        "泰坦尼克号 (1997) {tmdb-597} - [2160p].UHD.BluRay.x265.10bit-WiKi-Part1.mkv"
    )
    assert r_part.resource_team == p_part.resource_team == "WiKi"
    assert r_part.part == p_part.part == "Part1"

    # 2. DoVi.HDR10Plus 幂等不震荡
    r_eff1, p_eff1 = _parse_both("Movie.2025.2160p.WEB-DL.DoVi.HDR10Plus.H265-ADWeb.mkv")
    r_eff2, p_eff2 = _parse_both("Movie.2025.2160p.WEB-DL.HDR10Plus.DoVi.H265-ADWeb.mkv")
    assert r_eff1.resource_effect == p_eff1.resource_effect == "HDR10Plus DoVi"
    assert r_eff2.resource_effect == p_eff2.resource_effect == "HDR10Plus DoVi"

    # 3. DIY@Audies 渲染 .DIY. 后二次整理保留 DIY
    r_diy, p_diy = _parse_both("Show.2025.2160p.UHD.BluRay.REMUX.DIY.x265-Audies.mkv")
    assert r_diy.resource_type == p_diy.resource_type == "UHD BluRay REMUX DIY"
    assert r_diy.resource_team == p_diy.resource_team == "Audies"

    # 4. 裸 E00 与 S01E00 变体一致（避免 Pass1 无变体 Pass2 突增 Pilot）
    r_e00, p_e00 = _parse_both("Show.E00.2025.1080p.WEB-DL.H264-ADWeb.mkv")
    r_s01e00, p_s01e00 = _parse_both("Show - S01E00 - 1080p [Pilot].mkv")
    assert r_e00.content_variant == p_e00.content_variant == "Pilot"
    assert r_s01e00.content_variant == p_s01e00.content_variant == "Pilot"

    # 5. 片名自带 {tmdb-99999} + 末尾真实 {tmdb-11111} 取最后一个合法 ID
    _, r_explicit = find_metainfo("片名 {tmdb-99999} (2025) {tmdb-11111}")
    with patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None):
        _, p_explicit = find_metainfo("片名 {tmdb-99999} (2025) {tmdb-11111}")
    assert r_explicit["tmdbid"] == p_explicit["tmdbid"] == "11111"

    # 6. 已重命名字幕反解析双端一致
    for sub_suffix in (".eng.srt", ".en.srt", ".zh-cn.ass", ".zh-hans.ass", ".default.chi.zh-cn.ass", ".zho.zh-hant.srt"):
        path = Path(f"/tv/大侦探 (2016) {{tmdb-71546}}/Season 10/大侦探 - S10E01 - [2160p] [Airport]{sub_suffix}")
        r_sub, p_sub = _parse_path_both(path)
        assert r_sub.content_variant == p_sub.content_variant == "Airport", sub_suffix

    # 7. Ma10p_1080p 识别 video_bit="10bit"
    r_ma10, p_ma10 = _parse_both("[VCB-Studio] Jujutsu Kaisen [01][Ma10p_1080p][x265_flac].mkv")
    assert r_ma10.video_bit == p_ma10.video_bit == "10bit"
    assert ContentVariantMatcher().match("大侦探 - S10E01 - [2160p] [Airport].default.chi.zh-cn.ass", rules=()) == "Airport"


def test_dual_glued_codec_dot_x26x_epsilon_bluray_uhd_diy_and_extra_codecs() -> None:
    """验证审计确认的 5 项 MetaInfo 双端确定性修复（粘连编码、x.264/x.265、EPSiLON、Blu-ray.UHD.DIY、VP9/MP3/ALAC/EAC3）。"""
    clear_content_variant_cache()
    clear_rust_parse_options_cache()

    # 1. DDP5.1H.264 粘连编码（Rust/Python 100% 一致）
    r_glued, p_glued = _parse_both("Glued.Codec.S01E01.2024.1080p.WEB-DL.DDP5.1H.264-ADWeb.mkv")
    assert r_glued.audio_encode == p_glued.audio_encode == "DDP 5.1"
    assert r_glued.video_encode == p_glued.video_encode == "H264"

    # 2. x.265 / x.264 / 10bit.x.265 点分隔编码双端不丢失
    r_x265, p_x265 = _parse_both("Dot.Codec.2024.1080p.BluRay.x.265.10bit.AAC-FRDS.mkv")
    assert r_x265.video_encode == p_x265.video_encode == "x265 10bit"
    assert r_x265.video_bit == p_x265.video_bit == "10bit"

    r_x264, p_x264 = _parse_both("Dot.Codec.2024.1080p.BluRay.x.264.AC3-CMCT.mkv")
    assert r_x264.video_encode == p_x264.video_encode == "x264"

    r_prebit, p_prebit = _parse_both("Dot.Codec.2024.1080p.BluRay.10bit.x.265.AAC-FRDS.mkv")
    assert r_prebit.video_encode == p_prebit.video_encode == "x265 10bit"

    # 3. 国外 REMUX 主流官组 EPSiLON
    r_eps, p_eps = _parse_both(
        "The.Dark.Knight.2008.2160p.UHD.BluRay.REMUX.HEVC.HDR.DTS-HD.MA.5.1-EPSiLON.mkv"
    )
    assert r_eps.resource_team == p_eps.resource_team == "EPSiLON"

    # 4. 蓝光原盘 Blu-ray.UHD.DIY 词序
    r_diy, p_diy = _parse_both(
        "Top.Gun.Maverick.2022.2160p.Blu-ray.UHD.DIY.HEVC.TrueHD.7.1.Atmos-Group.mkv"
    )
    assert r_diy.resource_type == p_diy.resource_type == "UHD BluRay DIY"

    # 5. VP9 / MP3 / ALAC / EAC3 幂等回读且不误伤普通片名
    r_vp9, p_vp9 = _parse_both("Movie.2024.1080p.WEB-DL.VP9.10bit.EAC3.5.1-GRP.mkv")
    assert r_vp9.video_encode == p_vp9.video_encode == "VP9 10bit"
    assert r_vp9.video_bit == p_vp9.video_bit == "10bit"
    assert r_vp9.audio_encode == p_vp9.audio_encode == "EAC3 5.1"

    r_mp3, p_mp3 = _parse_both("Movie.2024.1080p.WEB-DL.H264.MP3.2.0-GRP.mkv")
    assert r_mp3.audio_encode == p_mp3.audio_encode == "MP3 2.0"

    r_alac, p_alac = _parse_both("Movie.2024.1080p.WEB-DL.H264.ALAC.2.0-GRP.mkv")
    assert r_alac.audio_encode == p_alac.audio_encode == "ALAC 2.0"

    r_guard, p_guard = _parse_both("VP9.Documentary.2024.1080p.WEB-DL.H264.AAC-GRP.mkv")
    assert r_guard.en_name == p_guard.en_name == "Vp9 Documentary"
    assert r_guard.video_encode == p_guard.video_encode == "H264"


def test_dual_mixed_range_season_pack_variant_guardrails() -> None:
    """验证整季与范围混装包护栏（主标题、副标题、路径父目录）在 Rust 与 Python 双端 0 误标。"""
    clear_content_variant_cache()
    clear_rust_parse_options_cache()

    mixed_title_cases = [
        ("再见爱人4 全12期 含加更版/先导片 1080P WEB-DL", None),
        ("某综艺 第一季 1-12期 + 纯享 1080p", None),
        ("某综艺 第一季 第1-12期 附先导片 1080p", None),
        ("某综艺 S01E01-E12 含加更 1080p", None),
        ("某综艺 S01E01-E12 含加更版/先导片 1080p", None),
        ("某综艺 S01E01-E12 + 纯享 1080p", None),
        ("某综艺 先导片+1-12期 1080p", None),
        ("某综艺 先导片+S01E01-E12 1080p", None),
        ("Show.S01E01-E12.2024.1080p.WEB-DL 含Plus", None),
        ("Show.S01.2024.1080p.WEB-DL", "某综艺 第一季 1-12期 + 纯享"),
        ("Show.S01E01-E12.2024.1080p.WEB-DL", "某综艺 第一季 第1-12期 附先导片"),
        ("Show.S01E01-E12.2024.1080p.WEB-DL", "某综艺 第一季 含加更版/先导片"),
        ("Show.S01E05.mkv", "某综艺 第一季 1-12期 + 纯享"),
        ("Show.S01E05.mkv", "某综艺 第一季 第1-12期 附先导片"),
        ("Show.S01E05.mkv", "再见爱人4 全12期 含加更版/先导片 1080P WEB-DL"),
    ]
    for title, subtitle in mixed_title_cases:
        r_meta, p_meta = _parse_both(title, subtitle=subtitle)
        assert r_meta.content_variant is None, (title, subtitle)
        assert p_meta.content_variant is None, (title, subtitle)

    # 范围混装父目录不污染子集正片
    for path_str in [
        "/downloads/再见爱人4 全12期 含加更版/再见爱人4 第01期 1080P.mp4",
        "/downloads/某综艺 1-12期 + 纯享/Show.S01E05.1080p.mkv",
        "/downloads/某综艺 第1-12期 附先导片/Show.S01E05.1080p.mkv",
        "/downloads/某综艺 S01E01-E12 含加更/Show.S01E05.1080p.mkv",
    ]:
        r_path, p_path = _parse_path_both(Path(path_str))
        assert r_path.content_variant is None, path_str
        assert p_path.content_variant is None, path_str

    # 合法纯衍生范围包（无混装连接词或前置衍生词）继续保留变体识别
    for pos_title, expected in [
        ("奔跑吧 第01-02期 加更版 1080p", "Plus"),
        ("奔跑吧 S14E01-E02 加更版 1080p", "Plus"),
        ("现在就出发 加更版 1-12期 2160p-ADWeb", "Plus"),
        ("Show.S01E01-E02.Plus.2026.2160p.WEB-DL-ADWeb.mkv", "Plus"),
    ]:
        r_pos, p_pos = _parse_both(pos_title)
        assert r_pos.content_variant == expected, pos_title
        assert p_pos.content_variant == expected, pos_title

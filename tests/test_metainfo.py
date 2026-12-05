# -*- coding: utf-8 -*-
from pathlib import Path
from types import SimpleNamespace
from typing import Optional
from unittest.mock import patch

import pytest

from app.core.config import settings
from app.core.metainfo import MetaInfo, MetaInfoPath, clear_rust_parse_options_cache, find_metainfo
from app.core.meta.customization import CustomizationMatcher
from app.core.meta.metaanime import MetaAnime
from app.core.meta.metabase import MetaBase
from app.core.meta.metavideo import MetaVideo
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.helper.torrent import TorrentHelper
from app.helper.message import TemplateContextBuilder
from app.helper.words import WordsHelper
from app.schemas.types import MediaType, SystemConfigKey
from app.utils import rust_accel
from app.utils.tokens import Tokens
from tests.cases.meta import meta_cases


def test_metainfo():
    """测试常见标题元数据识别结果。"""
    for info in meta_cases:
        if info.get("path"):
            meta_info = MetaInfoPath(path=Path(info.get("path")))
        else:
            meta_info = MetaInfo(
                title=info.get("title"),
                subtitle=info.get("subtitle"),
                custom_words=["#"],
            )
        target = {
            "type": meta_info.type.value,
            "cn_name": meta_info.cn_name or "",
            "en_name": meta_info.en_name or "",
            "year": meta_info.year or "",
            "part": meta_info.part or "",
            "season": meta_info.season,
            "episode": meta_info.episode,
            "restype": meta_info.edition,
            "pix": meta_info.resource_pix or "",
            "video_codec": meta_info.video_encode or "",
            "audio_codec": meta_info.audio_encode or "",
            "fps": meta_info.fps or None,
        }

        if info.get("target").get("tmdbid"):
            target["tmdbid"] = meta_info.tmdbid

        expected = info.get("target")
        if rust_accel.supports_anime_episode_revision():
            expected = {**expected, **info.get("rust_target", {})}
        elif not rust_accel.is_enabled():
            expected = {**expected, **info.get("python_target", {})}
        if "fps" not in expected:
            target.pop("fps", None)
        assert target == expected


def test_emby_format_ids():
    """测试 Emby 格式 ID 识别。"""
    test_paths = [
        (
            "/movies/The Vampire Diaries (2009) [tmdbid=18165]/The.Vampire.Diaries.S01E01.1080p.mkv",
            18165,
        ),
        ("/movies/Inception (2010) [tmdbid-27205]/Inception.2010.1080p.mkv", 27205),
        (
            "/movies/Breaking Bad (2008) [tmdb=1396]/Season 1/Breaking.Bad.S01E01.1080p.mkv",
            1396,
        ),
        (
            "/tv/Game of Thrones (2011) {tmdb=1399}/Season 1/Game.of.Thrones.S01E01.1080p.mkv",
            1399,
        ),
        ("/movies/Avatar (2009) {tmdb-19995}/Avatar.2009.1080p.mkv", 19995),
    ]

    for path_str, expected_tmdbid in test_paths:
        meta = MetaInfoPath(Path(path_str))
        assert meta.tmdbid == expected_tmdbid, (
            f"路径 {path_str} 期望的tmdbid为 {expected_tmdbid}，实际识别为 {meta.tmdbid}"
        )


@pytest.mark.parametrize("tag", ["tmdb-727340", "tmdbid=727340"])
def test_python_find_metainfo_supports_parenthesized_tmdb_id(tag):
    """Python 兜底应提取并移除圆括号 TMDB 标签。"""
    with patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None):
        title, metainfo = find_metainfo(f"狩猎 (2022) ({tag})")

    assert title == "狩猎 (2022)"
    assert metainfo["tmdbid"] == "727340"
    assert metainfo["media_source"] == "themoviedb"
    assert metainfo["media_id"] == "727340"


def test_python_metainfo_path_supports_parenthesized_tmdb_id():
    """Python 路径兜底应从父目录提取圆括号 TMDB ID。"""
    with (
        patch("app.core.metainfo.rust_accel.parse_metainfo_path", return_value=None),
        patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None),
        patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None),
    ):
        meta = MetaInfoPath(Path("/movies/狩猎 (2022) (tmdb-727340)/狩猎.mkv"))

    assert meta.tmdbid == 727340
    assert meta.cn_name == "狩猎"
    assert meta.year == "2022"


def test_metainfopath_with_custom_words():
    """测试 MetaInfoPath 使用自定义识别词。"""
    custom_words = ["测试替换 => "]
    path = Path("/movies/电影测试替换名称 (2024)/movie.mkv")
    meta = MetaInfoPath(path, custom_words=custom_words)
    if meta.cn_name:
        assert "测试替换" not in meta.cn_name


def test_metainfopath_without_custom_words():
    """测试 MetaInfoPath 不传入自定义识别词。"""
    path = Path("/movies/Normal Movie (2024)/movie.mkv")
    meta = MetaInfoPath(path)
    assert meta is not None


def test_metainfopath_with_empty_custom_words():
    """测试 MetaInfoPath 传入空的自定义识别词。"""
    path = Path("/movies/Test Movie (2024)/movie.mkv")
    meta = MetaInfoPath(path, custom_words=[])
    assert meta is not None


def test_custom_words_apply_words_recording():
    """测试 apply_words 记录功能。"""
    custom_words = ["替换词 => 新词"]
    title = "电影替换词.2024.mkv"
    meta = MetaInfo(title=title, custom_words=custom_words)
    assert hasattr(meta, "apply_words")
    if meta.apply_words:
        assert "替换词 => 新词" in meta.apply_words


def test_metainfo_preserves_original_name_when_custom_words_applied():
    """测试应用识别词后仍保留未应用识别词时识别出的名称。"""
    custom_words = ["测试替换 => "]
    meta = MetaInfo(title="电影测试替换名称 (2024)", custom_words=custom_words)
    assert meta.name == "电影名称"
    assert meta.original_name == "电影测试替换名称"


def test_torrent_title_match_ignores_question_mark_variants():
    """问号差异不应导致番剧罗马字标题匹配失败。"""
    mediainfo = SimpleNamespace(
        title="哪里有温柔对待阿宅的辣妹！？",
        original_title="オタクに優しいギャルはいない!?",
        names=["Otaku ni Yasashii Gal wa Inai!?"],
        type=MediaType.TV,
        year=None,
        tmdb_id=None,
        douban_id=None,
        imdb_id=None,
        season_years={},
    )
    torrent_meta = SimpleNamespace(
        tmdbid=None,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        cn_name=None,
        en_name="Otaku ni Yasashii Gal wa Inai",
        type=MediaType.TV,
        year=None,
        org_string=None,
    )
    torrent = SimpleNamespace(
        site_name="MiKan",
        title="[今晚月色真美][Otaku ni Yasashii Gal wa Inai!?][12][1080P]",
        category=MediaType.TV.value,
        imdbid=None,
        description=None,
    )

    assert TorrentHelper.match_torrent(
        mediainfo=mediainfo,
        torrent_meta=torrent_meta,
        torrent=torrent,
    )

    mediainfo.names = []
    torrent_meta.cn_name = "哪里有温柔对待阿宅的辣妹"
    torrent_meta.en_name = None
    assert TorrentHelper.match_torrent(
        mediainfo=mediainfo,
        torrent_meta=torrent_meta,
        torrent=torrent,
    )


def test_python_metainfo_fallback_preserves_xxx_movie_title():
    """Python 兜底解析不应删除合法 xXx 片名。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo("xXx 2002 1080p AMZN WEB-DL H.264 DDP 5.1-FROGWeb")

    assert meta.en_name == "Xxx"
    assert meta.year == "2002"
    assert meta.resource_pix == "1080p"
    assert meta.edition == "WEB-DL"
    assert meta.audio_encode == "DDP 5.1"


def test_python_subtitle_episode_range_fin_with_chinese_season():
    """Python 兜底解析应识别副标题中 [01-26Fin] 格式的集数范围（#6103）。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="JoJos Bizarre Adventure S01 2012 1080i BluRay x264 FLAC 2.0-AnimeF@ADE",
            subtitle="JOJO的奇妙冒险 第一季 / JoJo's Bizarre Adventure [01-26Fin] [简繁字幕]",
        )

    assert meta.type == MediaType.TV
    assert meta.begin_season == 1
    assert meta.begin_episode == 1
    assert meta.end_episode == 26
    assert meta.total_episode == 26



@pytest.mark.parametrize("subtitle", [
    "【赛博朋克：边缘行者】 转载 不包含 第二季",
    "【赛博朋克：边缘行者】 转载 不包括第二季",
    "【赛博朋克：边缘行者】 转载 不含 第2集",
])
def test_python_subtitle_ignores_negated_season_and_episode(subtitle):
    """副标题明确排除的季集号不能成为当前资源的季集。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="[喵萌奶茶屋&VCB-Studio] 赛博朋克：边缘行者 "
                  "Cyberpunk Edgerunners 10-bit 1080p HEVC",
            subtitle=subtitle,
        )

    assert meta.begin_season is None
    assert meta.begin_episode is None


def test_python_subtitle_preserves_positive_season_before_negation():
    """肯定季号后跟否定说明时仍保留肯定季号。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="Cyberpunk Edgerunners 10-bit 1080p HEVC",
            subtitle="第一季 不包含第二季",
        )

    assert meta.begin_season == 1

def test_subtitle_episode_range_fin_with_default_parser():
    """默认解析路径应识别副标题中 [01-26Fin] 格式的集数范围（#6103）。"""
    meta = MetaInfo(
        title="JoJos Bizarre Adventure S01 2012 1080i BluRay x264 FLAC 2.0-AnimeF@ADE",
        subtitle="JOJO的奇妙冒险 第一季 / JoJo's Bizarre Adventure [01-26Fin] [简繁字幕]",
    )

    assert meta.type == MediaType.TV
    assert meta.begin_season == 1
    assert meta.begin_episode == 1
    assert meta.end_episode == 26
    assert meta.total_episode == 26


def test_python_subtitle_episode_range_fin_without_chinese_marker():
    """副标题无中文季集标记时也应识别 [01-38Fin] 集数范围。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="Some Show S01 2022 1080p WEB-DL H264-GRP",
            subtitle="Some Show [01-38Fin]",
        )

    assert meta.begin_episode == 1
    assert meta.end_episode == 38
    assert meta.total_episode == 38


def test_python_subtitle_episode_range_end_variant():
    """END/完结 等完结标记变体同样应识别为集数范围。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta_end = MetaInfo(
            title="Some Show S01 2022 1080p WEB-DL H264-GRP",
            subtitle="Some Show 01-24 END",
        )
        meta_cn = MetaInfo(
            title="Some Show S01 2022 1080p WEB-DL H264-GRP",
            subtitle="某剧 01-12完结",
        )

    assert meta_end.begin_episode == 1
    assert meta_end.end_episode == 24
    assert meta_cn.begin_episode == 1
    assert meta_cn.end_episode == 12


def test_python_subtitle_year_range_not_treated_as_episodes():
    """年份范围（如 2019-2020）不得误识别为集数。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="Some Collection 2020 1080p WEB-DL H264-GRP",
            subtitle="A Collection [2019-2020Fin]",
        )

    assert meta.begin_episode is None
    assert meta.total_episode == 0


def test_python_subtitle_episode_range_fin_rejects_numeric_suffix():
    """Python 兜底解析不得把带数字后缀的完结范围截断识别为集数。"""
    for subtitle in ("Some Show [01-26Fin]2", "Some Show 01-26Fin 2"):
        with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
            meta = MetaInfo(
                title="Some Show S01 2022 1080p WEB-DL H264-GRP",
                subtitle=subtitle,
            )

        assert meta.begin_episode is None
        assert meta.total_episode == 0


def test_custom_words_replace_then_episode_offset():
    """测试复杂识别词仍按先替换、后集数偏移的顺序处理。"""
    custom_words = ["旧名 => 新名 && 第 <> 集 >> EP+1"]
    meta = MetaInfo(title="旧名 第03集", custom_words=custom_words)
    assert meta.name == "新名"
    assert meta.episode == "E04"
    assert meta.apply_words == custom_words


def test_custom_words_apply_to_subtitle_episode_range():
    """识别词应同时清理副标题中的描述性集数范围，避免其被合并为结束集。"""
    custom_words = [
        r"Fox.Spirit.Matchmaker.S13(?=.*ADWeb) => Fox.Spirit.Matchmaker.{[tmdbid=75787;type=tv]}S01 && S01 <> 2026 >> EP+167",
        "狐妖小红娘 第168-183集 => 狐妖小红娘",
    ]
    title = "Fox Spirit Matchmaker S13E10 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb"
    subtitle = (
        "[国创连载] 狐妖小红娘 第十三季 第10集 | 类型： 剧情 喜剧 动作 爱情 动画 奇幻 | "
        "主演： 杨天翔 刘校妤 | 狐妖小红娘13 黄风岭篇 / 狐妖小红娘 第168-183集 / 狐妖小红娘之黄风岭篇"
    )

    def assert_single_episode(meta):
        assert meta.tmdbid == 75787
        assert meta.begin_season == 1
        assert meta.begin_episode == 177
        assert meta.end_episode is None
        assert meta.episode == "E177"
        assert meta.apply_words == custom_words

    assert_single_episode(MetaInfo(title=title, subtitle=subtitle, custom_words=custom_words))

    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        assert_single_episode(MetaInfo(title=title, subtitle=subtitle, custom_words=custom_words))


def test_custom_words_episode_offset_supports_multiplication_expression():
    """测试集数偏移表达式支持乘法和连续运算。"""
    custom_words = [
        r"Ha.Ha.Ha.Ha.Ha.2026.S06E([0-1][0-9]).Part1 => 哈哈哈哈哈 (2020){[tmdbid=112732;type=tv]} S06E\1.Part1 && S06 <> .Part1 >> 2*EP-1"
    ]

    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="Ha.Ha.Ha.Ha.Ha.2026.S06E03.Part1",
            custom_words=custom_words,
        )

    assert meta.name == "哈哈哈哈哈"
    assert meta.tmdbid == 112732
    assert meta.begin_season == 6
    assert meta.episode == "E05"
    assert meta.apply_words == custom_words


def test_custom_words_episode_offset_supports_repeated_ep_expression():
    """测试集数偏移表达式支持重复使用 EP 占位符。"""
    custom_words = ["旧名 => 新名 && 第 <> 集 >> EP+EP-1"]

    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title="旧名 第03集", custom_words=custom_words)

    assert meta.name == "新名"
    assert meta.episode == "E05"
    assert meta.apply_words == custom_words


def test_custom_words_episode_offset_rejects_implicit_ep_expression():
    """测试集数偏移表达式不把 2EP 当作隐式乘法或字符串拼接。"""
    custom_words = ["旧名 => 新名 && 第 <> 集 >> 2EP"]

    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title="旧名 第03集", custom_words=custom_words)

    assert meta.name == "新名"
    assert meta.episode == "E03"
    assert meta.apply_words == []


def test_custom_words_support_episode_group_parameter():
    """测试自定义识别词替换结果中的 g 参数会写入剧集组。"""
    group_id = "5ad0ec240e0a26303f00d84d"
    custom_words = [
        f"Bakemonogatari => 物语系列 {{[tmdbid=46195;type=tv;g={group_id};s=1]}}"
    ]
    meta = MetaInfo(title="Bakemonogatari 01", custom_words=custom_words)
    assert meta.tmdbid == 46195
    assert meta.type.value == "电视剧"
    assert meta.begin_season == 1
    assert meta.episode_group == group_id
    assert meta.apply_words == custom_words


def test_custom_words_support_special_season_zero_parameter():
    """显式媒体标签中的 s=0 应作为特别季写入元数据。"""
    custom_words = [
        "Test Show => 测试剧 {[tmdbid=12345;type=tv;s=0]}"
    ]

    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title="Test Show 01", custom_words=custom_words)

    assert meta.tmdbid == 12345
    assert meta.type.value == "电视剧"
    assert meta.begin_season == 0


def test_find_metainfo_supports_episode_group_parameter():
    """测试显式媒体标签支持 g 剧集组参数。"""
    group_id = "5ad0ec240e0a26303f00d84d"
    title, metainfo = find_metainfo(f"物语系列 {{[tmdbid=46195;type=tv;g={group_id};s=1]}}")
    assert metainfo["episode_group"] == group_id
    assert "g=" not in title


def test_find_metainfo_does_not_support_episode_group_alias():
    """测试 e_group 不会被当作剧集组参数识别。"""
    group_id = "5ad0ec240e0a26303f00d84d"
    with patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None):
        _, metainfo = find_metainfo(f"物语系列 {{[tmdbid=46195;type=tv;e_group={group_id};s=1]}}")
    assert metainfo["episode_group"] is None


def test_video_bit_extracted_for_video_title():
    """测试普通影视标题中的视频位深可单独识别。"""
    meta = MetaInfo(title="The 355 2022 BluRay 1080p DTS-HD MA5.1 X265.10bit-BeiTai")
    assert meta.video_encode == "x265 10bit"
    assert meta.video_bit == "10bit"


def test_special_season_zero_enables_whole_season_resource_parsing():
    """只有 S00、没有集号的整季标题仍应识别后续编码信息。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title="Demo Show S00 X265 AAC")

    assert meta.begin_season == 0
    assert meta.video_encode == "x265"
    assert meta.audio_encode == "AAC"


def test_anime_parser_preserves_numeric_special_season_zero():
    """第三方动漫解析器返回整数 0 时也应保留特别季。"""
    parsed = {
        "anime_title": "Demo Anime",
        "anime_season": 0,
        "episode_number": "1",
    }
    with patch("app.core.meta.metaanime.anitopy.parse", return_value=parsed):
        meta = MetaAnime(title="Demo Anime S00E01")

    assert meta.begin_season == 0
    assert meta.begin_episode == 1
    assert meta.type == MediaType.TV

    parsed["anime_season"] = [0, "1"]
    with patch("app.core.meta.metaanime.anitopy.parse", return_value=parsed):
        ranged_meta = MetaAnime(title="Demo Anime S00-S01")

    assert ranged_meta.begin_season == 0
    assert ranged_meta.end_season == 1


def test_anime_parser_ignores_empty_and_invalid_season_values():
    """第三方动漫季号的空值和非法列表项应按未指定处理且不得抛错。"""
    empty = {
        "anime_title": "Demo Anime",
        "anime_season": "",
        "episode_number": "1",
    }
    invalid_list = {
        "anime_title": "Demo Anime",
        "anime_season": ["", "invalid"],
        "episode_number": "1",
    }

    with patch("app.core.meta.metaanime.anitopy.parse", return_value=empty):
        empty_meta = MetaAnime(title="Demo Anime E01")
    with patch("app.core.meta.metaanime.anitopy.parse", return_value=invalid_list):
        invalid_meta = MetaAnime(title="Demo Anime E01")

    assert empty_meta.begin_season is None
    assert invalid_meta.begin_season is None


def test_versioned_anime_episode_formats_keep_episode_identity():
    """动漫发布修订号不得污染片名、季号或集号。"""
    cases = [
        ("[绿茶字幕组] 无职转生 第三季 [01v2][1080p]", 3, 1, None),
        ("[绿茶字幕组] 无职转生 第三季 - 02 v3 [1080p]", 3, 2, None),
        ("[绿茶字幕组] 无职转生 第三季 S03E01 [V3] 1080p", 3, 1, None),
        ("[绿茶字幕组] 无职转生 第三季 [01-02v2] 1080p", 3, 1, 2),
    ]

    for title, season, begin_episode, end_episode in cases:
        meta = MetaInfo(title)

        assert isinstance(meta, MetaAnime)
        assert meta.name == "无职转生"
        assert meta.type == MediaType.TV
        assert meta.begin_season == season
        assert meta.begin_episode == begin_episode
        assert meta.end_episode == end_episode


    adjacent_bracket_meta = MetaInfo("[NEST] Black Torch - 12 [V2][CR WEB-DL 1080p AVC AAC].mkv")
    assert isinstance(adjacent_bracket_meta, MetaAnime)
    assert adjacent_bracket_meta.name == "Black Torch"
    assert adjacent_bracket_meta.type == MediaType.TV
    assert adjacent_bracket_meta.begin_episode == 12
    assert adjacent_bracket_meta.total_episode == 1
    assert adjacent_bracket_meta.season_episode == "S01 E12"
    assert adjacent_bracket_meta.resource_team == "NEST"
    assert adjacent_bracket_meta.resource_pix == "1080p"

def test_versioned_anime_episode_file_uses_parent_title():
    """只有版本化集号的文件名仍应识别集数，并从父目录补片名。"""
    meta = MetaInfoPath(Path("/downloads/无职转生 第三季/01.v3.mkv"))

    assert isinstance(meta, MetaAnime)
    assert meta.name == "无职转生"
    assert meta.begin_season == 3
    assert meta.begin_episode == 1


def test_v2_in_movie_title_does_not_trigger_anime_parser():
    """片名自身的 V2 不应被视为动漫发布修订号。"""
    meta = MetaInfo("V2. Escape from Hell 2021 1080p WEB-DL")

    assert not isinstance(meta, MetaAnime)
    assert meta.name == "V2 Escape From Hell"
    assert meta.year == "2021"


@pytest.mark.parametrize("brackets", [("[", "]"), ("【", "】")])
@pytest.mark.parametrize("resolution", ["720p", "1080p", "1080i", "2160P", "1080I"])
def test_python_resolution_tags_do_not_select_anime_parser(brackets, resolution):
    """分辨率规格标签不能作为选择动漫解析器的集数证据。"""
    left, right = brackets
    title = f"某片名 2026-{left}{resolution}{right}{left}BDRIP{right}"
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title)

    assert isinstance(meta, MetaVideo)
    assert meta.year == "2026"
    assert meta.begin_episode is None
    assert meta.resource_pix == resolution.lower()
    assert meta.resource_type == "BDRIP"


def test_python_episode_tag_still_selects_anime_parser():
    """排除分辨率标签后真实动漫集号仍应选择动漫解析器。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo("[字幕组] 某番剧 [01][1080p][BDRIP]")

    assert isinstance(meta, MetaAnime)
    assert meta.begin_episode == 1


def test_hdr_vivid_effect_extracted_for_video_title():
    """测试合并写法 HDRVivid 可识别为资源效果。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(
            title="Never-Ending Summer 2026 S01E18-S01E19 2160p WEB-DL 50Fps "
                  "HDRVivid H265 10bit AAC-XXWEB"
        )

    assert meta.resource_type == "WEB-DL"
    assert meta.resource_effect == "HDRVivid"
    assert meta.fps == 50


def test_video_bit_extracted_for_anime_title():
    """测试动漫标题中的视频位深可单独识别。"""
    meta = MetaInfo(
        title="[云歌字幕组][7月新番][欢迎来到实力至上主义的教室 第二季][01]"
              "[X264 10bit][1080p][简体中文].mp4"
    )
    assert meta.video_encode == "X264"
    assert meta.video_bit == "10bit"


def test_anime_webrip_source_populates_resource_type_for_both_parsers():
    """动漫标题中的 WebRip 应进入重命名使用的资源类型字段。"""
    title = (
        "[Nekomoe kissaten&LoliHouse] 20 Seiki Denki Mokuroku - 05 "
        "[WebRip 1080p HEVC-10bit AAC ASSx2].mkv"
    )
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        python_meta = MetaInfo(title)

    rust_result = {
        "kind": "anime",
        "title": title,
        "org_string": title.removesuffix(".mkv"),
        "type": MediaType.TV.value,
        "en_name": "Seiki Denki Mokuroku",
        "begin_episode": 5,
        "total_episode": 1,
        "resource_type": None,
        "resource_pix": "1080p",
        "audio_encode": "AAC",
    }
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=rust_result):
        rust_meta = MetaInfo(title)

    assert python_meta.resource_type == "WebRip"
    assert python_meta.edition == "WebRip"
    assert rust_meta.resource_type == "WebRip"
    assert rust_meta.edition == "WebRip"


def test_anime_hevc_populates_video_encode_for_both_parsers():
    """动漫标题中的 HEVC 应进入重命名使用的视频编码字段。"""
    title = (
        "[Nekomoe kissaten&LoliHouse] 20 Seiki Denki Mokuroku - 05 "
        "[WebRip 1080p HEVC-10bit AAC ASSx2].mkv"
    )
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        python_meta = MetaInfo(title)

    rust_result = {
        "kind": "anime",
        "title": title,
        "org_string": title.removesuffix(".mkv"),
        "type": MediaType.TV.value,
        "en_name": "Seiki Denki Mokuroku",
        "begin_episode": 5,
        "total_episode": 1,
        "resource_pix": "1080p",
        "video_bit": "10bit",
        "audio_encode": "AAC",
    }
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=rust_result):
        rust_meta = MetaInfo(title)

    assert python_meta.video_encode == "HEVC"
    assert python_meta.video_bit == "10bit"
    assert rust_meta.video_encode == "HEVC"
    assert rust_meta.video_bit == "10bit"



def test_anime_trailing_year_not_misread_as_episode():
    """标题中紧跟别名的裸年份不得被识别为集数,并应拆分为年份字段。"""
    title = (
        "[绿茶字幕组] 攻壳机动队 The Ghost in the Shell / Koukaku Kidoutai 2026 "
        "[02][WebRip][1080p][简繁日内封]"
    )
    meta = MetaInfo(title)

    assert meta.begin_episode == 2
    assert meta.year == "2026"
    assert meta.en_name == "Koukaku Kidoutai"
    assert meta.cn_name == "攻壳机动队"


def test_rust_year_like_episode_falls_back_to_python():
    """Rust 结果集数为年份形态时必须回退 Python 解析。"""
    title = (
        "[绿茶字幕组] 攻壳机动队 The Ghost in the Shell / Koukaku Kidoutai 2026 "
        "[02][WebRip][1080p][简繁日内封]"
    )
    rust_result = {
        "kind": "anime",
        "title": title,
        "org_string": title,
        "type": MediaType.TV.value,
        "en_name": "Koukaku Kidoutai",
        "begin_episode": 2026,
        "total_episode": 1,
        "resource_pix": "1080p",
    }
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=rust_result):
        meta = MetaInfo(title)

    assert meta.begin_episode == 2
    assert meta.year == "2026"



def test_title_number_range_not_misread_as_episode_range():
    """片名自带的数字区间(如 17-26)不得被识别为集数范围。"""
    meta = MetaInfo(
        "Fujimoto Tatsuki 17-26 S01 Complete 2025 1080p WebRip x265 10bit DDP5.1 2Audios-SweetSub&LoliHouse"
    )

    assert meta.type == MediaType.TV
    assert meta.begin_season == 1
    assert meta.begin_episode is None
    assert meta.year == "2025"
    assert "17" in meta.en_name and "26" in meta.en_name
    assert meta.resource_type == "WebRip"
    assert meta.video_encode == "x265 10bit"
    assert meta.resource_team == "SweetSub&LoliHouse"


def test_streaming_platform_word_kept_in_movie_title():
    """测试正式片名中的流媒体平台词不会被预置清理规则移除。"""
    with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title="Amazon Forever 2004 1080p WEB-DL")
    assert meta.name == "Amazon Forever"
    assert meta.year == "2004"


@pytest.mark.parametrize("platform", ["CORE", "core", "BCORE", "Bravia.Core"])
@pytest.mark.parametrize("python_fallback", [False, True])
def test_bravia_core_alias_in_spiderman_release(platform, python_fallback):
    """CORE 与 BCORE 使用同一平台名称，普通解析和 Python 兜底均保留片名及发布信息。"""
    title = (
        f"Spider-Man.Brand.New.Day.2026.IMAX.2160p.{platform}.WEB-DL."
        "HDR.H265.DDP5.1.Atmos-BiVerse@ADWeb.mkv"
    )
    if python_fallback:
        with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
            meta = MetaInfo(title, custom_words=["#"])
    else:
        meta = MetaInfo(title, custom_words=["#"])

    assert meta.web_source == "Bravia Core"
    assert meta.en_name.replace("-", " ") == "Spider Man Brand New Day"
    assert meta.year == "2026"
    assert meta.resource_type == "WEB-DL"
    assert meta.resource_pix == "2160p"
    assert meta.resource_team == "ADWeb"
    naming = TemplateContextBuilder().build(meta=meta)
    assert naming["webSource"] == "Bravia Core"


def test_core_in_movie_title_is_not_a_streaming_platform():
    """平台别名不应吞掉年份之前的电影片名。"""
    for title in ("The Core 2003 1080p WEB-DL", "Hardcore 2015 1080p WEB-DL"):
        with patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None):
            meta = MetaInfo(title, custom_words=["#"])
        assert meta.en_name == title.split(" 20")[0]
        assert meta.web_source is None


def test_emby_tmdbid_overrides_braced_metainfo_tmdbid():
    """测试 Emby [tmdbid] 标签保持历史优先级。"""
    title, metainfo = find_metainfo("Movie {[tmdbid=111;type=movies]} [tmdbid=222]")
    assert metainfo["tmdbid"] == "222"
    assert "[tmdbid=222]" not in title


def test_metainfopath_auxiliary_chinese_stem_uses_parent_title():
    """测试辅助文件名合并父目录标题与年份。"""
    path = Path(
        "/Marty Supreme 2025 2160p DoVi HDR Atmos TrueHD 7.1 x265-PbK/简英双语特效.mp4"
    )
    meta = MetaInfoPath(path)
    assert meta.en_name == "Marty Supreme"
    assert meta.year == "2025"
    assert meta.original_name == "Marty Supreme"


def test_metainfopath_chinese_parent_not_replaced_by_auxiliary_rule():
    """测试纯中文父目录不触发辅助文件名规则。"""
    path = Path("/movies/流浪地球 (2023)/简体中字.mkv")
    meta = MetaInfoPath(path)
    assert meta.cn_name
    assert "简体" in meta.cn_name


def test_metainfopath_cn_title_containing_keyword_not_cleared():
    """测试中文片名包含辅助关键词子串时不应被清空。"""
    path = Path("/Some Movie 2024/粤语残片.mkv")
    meta = MetaInfoPath(path)
    assert "粤语残片" in meta.cn_name


def test_metainfopath_movie_collection_parent_does_not_override_file_title():
    """电影合集父目录不应覆盖文件名中更具体的片名与年份。"""
    collection = (
        "/Unraid/Media/MoviePilot/电影/"
        "The.Hunger.Games.Complete.4-Film.Collection.2160p.UHD.Blu-ray."
        "DV.Atmos.TrueHD.7.1.x265-HDH"
    )
    cases = [
        (
            "The.Hunger.Games.2012.2160p.UHD.Blu-ray.DV.Atmos.TrueHD.7.1.x265-HDH.mkv",
            "The Hunger Games",
            "2012",
        ),
        (
            "The.Hunger.Games.Catching.Fire.2013.2160p.UHD.Blu-ray.DV.Atmos.TrueHD.7.1.x265-HDH.mkv",
            "The Hunger Games Catching Fire",
            "2013",
        ),
        (
            "The.Hunger.Games.Mockingjay.Part.1.2014.2160p.UHD.Blu-ray.DV.Atmos.TrueHD.7.1.x265-HDH.mkv",
            "The Hunger Games Mockingjay Part 1",
            "2014",
        ),
        (
            "The.Hunger.Games.Mockingjay.Part.2.2015.2160p.UHD.Blu-ray.DV.Atmos.TrueHD.7.1.x265-HDH.mkv",
            "The Hunger Games Mockingjay Part 2",
            "2015",
        ),
    ]

    for file_name, expected_name, expected_year in cases:
        meta = MetaInfoPath(Path(f"{collection}/{file_name}"))
        assert meta.name == expected_name
        assert meta.year == expected_year


def test_hash_episode_number_not_merged_into_english_title():
    """#10 形式的集号紧跟英文标题时应识别为集，而不是拼进标题。"""
    title = "[AYN&AI-Raws] ガイキング LEGEND OF DAIKU-MARYU #{} (DVD HEVC 1304x720 AC3).mkv"
    for episode in (9, 10, 26, 100):
        meta = MetaInfo(title.format(f"{episode:02d}"))
        assert meta.name == "ガイキング Legend Of Daiku Maryu"
        assert meta.begin_episode == episode
        assert meta.type == MediaType.TV

    meta = MetaInfoPath(Path("/media/ガイキング/" + title.format("12")))
    assert meta.name == "ガイキング Legend Of Daiku Maryu"
    assert meta.begin_episode == 12


def test_hash_episode_requires_standalone_marker():
    """只有独立的 #数字 才视为集号，名称中的 C# 等写法不受影响。"""
    from app.core.meta.metavideo import has_hash_episode, normalize_hash_episode

    assert has_hash_episode("Title #10 (BD 1080p)")
    assert has_hash_episode("Title #10.mkv")
    assert not has_hash_episode("C#10 Tutorial 1080p")
    assert not has_hash_episode("Title #10a 1080p")
    assert normalize_hash_episode("Title #10 (BD)") == "Title E10 (BD)"


def test_standalone_dvd_is_not_part():
    """独立的 DVD 是片源而非分段；带编号的 DVD1 / DVD 2 / CD1 / Disc2 仍识别为分段。"""
    cases = {
        "Some Show S01E05 DVD x264 AC3.mkv": None,
        "Some.Movie.2003.DVD.720p.x264.mkv": None,
        "[AYN&AI-Raws] ガイキング LEGEND OF DAIKU-MARYU #10 (DVD HEVC 1304x720 AC3).mkv": None,
        "Some.Movie.2003.DVD1.avi": "DVD1",
        "Some Movie 2003 DVD 2 720p.avi": "DVD2",
        "Some.Movie.2003.CD1.avi": "CD1",
        "Some.Movie.2003.Disc2.1080p.mkv": "Disc2",
    }
    for title, expected in cases.items():
        # MetaInfo 走 Rust 扩展（可用时），MetaVideo 直接走 Python 解析器，两条路径结果须一致
        assert MetaInfo(title).part == expected, title
        assert MetaVideo(title, isfile=True).part == expected, title


@pytest.mark.parametrize(
    ("title", "expected_season", "expected_ep", "expected_end"),
    [
        ("Mobile.Suit.Gundam.00.S01E01.2007.1080p.BluRay.x265.FLAC.2.0-FROGE", 1, 1, None),
        ("Mobile.Suit.Gundam.00.S01E25.2007.1080p.BluRay.x265.FLAC.2.0-FROGE", 1, 25, None),
        ("Mobile.Suit.Gundam.00.S02E24.2007.1080p.BluRay.x265.FLAC.2.0-FROGE", 2, 24, None),
        ("The.100.S02E05.1080p.WEB-DL.H264", 2, 5, None),
        ("Brooklyn.99.S05E12.1080p.WEB-DL.H264", 5, 12, None),
        ("Show.00.S01E01.S01E02.1080p", 1, 1, 2),
        ("Show.01.1080p.WEB-DL", 1, 1, None),
    ],
)
def test_explicit_season_episode_overrides_prior_bare_digit_guess(
    title: str,
    expected_season: Optional[int],
    expected_ep: Optional[int],
    expected_end: Optional[int],
) -> None:
    """
    片名中的裸数字（如 Gundam.00 / The.100 / Brooklyn.99）先误触发集号猜测时，
    后续显式 SxxEyy 必须覆盖前置猜测，而纯裸数字单集场景保持兼容（#7562）。
    """
    meta = MetaVideo(title, isfile=True)
    assert meta.begin_season == expected_season
    assert meta.begin_episode == expected_ep
    assert meta.end_episode == expected_end


def _parse_meta_with_backend(title: str, subtitle: str, use_rust: bool) -> MetaBase:
    """
    按给定后端路径解析标题与副标题，校验 Rust 与 Python 回退的一致性。
    """
    if use_rust:
        return MetaInfo(title=title, subtitle=subtitle)
    with patch("app.utils.rust_accel.parse_metainfo", return_value=None):
        return MetaInfo(title=title, subtitle=subtitle)


@pytest.mark.parametrize("use_rust", [True, False])
@pytest.mark.parametrize(
    ("title", "subtitle", "expected_season", "expected_range"),
    [
        (
            "The Angel Next Door Spoils Me Rotten S02 2026 1080p BluRay x265 10bit FLAC 2.0-ADE",
            "关于邻家的天使大人不知不觉把我惯成了废人这档子事 第二季 / "
            "お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [01-12Fin] [简繁中日双语字幕]",
            2,
            (1, 12, 12),
        ),
        (
            "Some Anime 2025 1080p WEB-DL",
            "某个番剧 第2期 13-24Fin",
            None,
            (13, 24, 12),
        ),
    ],
)
def test_subtitle_period_with_fin_range_prefers_episode_range(
    use_rust: bool,
    title: str,
    subtitle: str,
    expected_season: Optional[int],
    expected_range: tuple[int, int, int],
) -> None:
    """
    副标题同时包含「第N期」与 Fin 完结集数范围时，集数范围应优先于期号（#7380）。
    """
    meta = _parse_meta_with_backend(title, subtitle, use_rust)
    begin_episode, end_episode, total_episode = expected_range

    assert meta.type == MediaType.TV
    assert meta.begin_season == expected_season
    assert meta.begin_episode == begin_episode
    assert meta.end_episode == end_episode
    assert meta.total_episode == total_episode


@pytest.mark.parametrize("use_rust", [True, False])
def test_subtitle_period_with_japanese_kana_without_fin_clears_fake_episode(
    use_rust: bool,
) -> None:
    """
    包含日语假名的「第N期」在无 Fin 标记时应作为季号而非单集处理（#7380）。
    """
    title = "The Angel Next Door Spoils Me Rotten S02 2026 1080p BluRay x265-ADE"
    subtitle = "关于邻家的天使大人 第二季 / お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [简繁字幕]"
    meta = _parse_meta_with_backend(title, subtitle, use_rust)

    assert meta.type == MediaType.TV
    assert meta.begin_season == 2
    assert meta.begin_episode is None
    assert meta.end_episode is None
    assert meta.total_episode == 0


@pytest.mark.parametrize("use_rust", [True, False])
def test_subtitle_variety_period_stays_episode(use_rust: bool) -> None:
    """
    中文综艺副标题中的「第N期」应继续保留为单集号，即使与季号数字相同也不误清（#7380）。
    """
    cases = [
        ("Singer 2024 1080p WEB-DL", "歌手 2024 第18期", None, 18),
        ("Keep Running S02 2015 1080p WEB-DL", "奔跑吧 第二季 第2期", 2, 2),
    ]
    for title, subtitle, expected_season, expected_episode in cases:
        meta = _parse_meta_with_backend(title, subtitle, use_rust)

        assert meta.type == MediaType.TV
        assert meta.begin_season == expected_season
        assert meta.begin_episode == expected_episode
        assert meta.end_episode is None
        assert meta.total_episode == 1


@pytest.mark.parametrize("use_rust", [True, False])
def test_subtitle_period_does_not_override_explicit_title_episode(use_rust: bool) -> None:
    """
    主标题已显式声明单集集号时，副标题中的「第2期 [01-12Fin]」不得覆盖单集结果（#7380）。
    """
    title = "The Angel Next Door Spoils Me Rotten S02E02 2026 1080p WEB-DL"
    subtitle = "お隣の天使様にいつの間にか駄目人間にされていた件 第2期 [01-12Fin]"
    meta = _parse_meta_with_backend(title, subtitle, use_rust)

    assert meta.begin_season == 2
    assert meta.begin_episode == 2
    assert meta.end_episode is None
    assert meta.total_episode == 1


@pytest.mark.parametrize(
    "title",
    [
        "[AI-Raws] 機動戦士ガンダム 第08MS小隊 ノンクレジットOP (BD HEVC 1440x1080 FLAC)[B7858E21].mkv",
        "[AI-Raws] 機動戦士ガンダム 第08MS小隊 ノンクレジットOP (BD HEVC 1440x1080 FLAC)(B7858E21).mkv",
        "[AI-Raws] 機動戦士ガンダム 第08MS小隊 ノンクレジットOP (BD HEVC 1440x1080 FLAC)【B7858E21】.mkv",
        "Show.2026.1080p.BD.FLAC.B7858E21.mkv",
        "Another.Show.2026.1080p.WEB-DL.[A1F2E005].mkv",
    ],
)
def test_crc32_checksum_does_not_become_episode(title: str) -> None:
    """
    8 位十六进制 CRC32 校验码（如 [B7858E21]）不得被 Python 解析器误识别为集数（#7558）。
    """
    with patch("app.utils.rust_accel.parse_metainfo", return_value=None):
        meta = MetaInfo(title)
    assert meta.begin_episode is None
    assert meta.begin_season is None


def test_real_episodes_and_numeric_dates_survive_crc32_filter() -> None:
    """
    排除 CRC32 校验码后，正常集数（含 S01E21）、年份和纯数字日期应继续保留（#7558）。
    """
    with patch("app.utils.rust_accel.parse_metainfo", return_value=None):
        ep_meta = MetaInfo("Show S01E21 [B7858E21].mkv")
        movie_meta = MetaInfo("Movie 2026 (20260101) [A1B2C3D4].mkv")

    assert ep_meta.type == MediaType.TV
    assert ep_meta.begin_season == 1
    assert ep_meta.begin_episode == 21
    assert movie_meta.year == "2026"
    assert movie_meta.begin_episode is None


def test_tokens_prev_and_cur_bracket_the_consumed_token() -> None:
    """
    主循环用 get_next() 先消费当前词元，因此 cur() 是后继、prev() 才是前驱（#7556）。
    """
    tokens = Tokens("a b c")

    assert tokens.cur() == "a"
    assert tokens.prev() is None

    assert tokens.get_next() == "a"
    assert tokens.cur() == "b"
    assert tokens.prev() is None

    assert tokens.get_next() == "b"
    assert tokens.cur() == "c"
    assert tokens.prev() == "a"


ZERO_TITLE_CASES = [
    (
        "Steins;Gate.0.S01E15.2018.1080p.BluRay.x265.10bit.FLAC.2.0.2Audio-ADE",
        ("Steins Gate 0", "2018", 1, 15),
    ),
    (
        "ID.0.S01E01.2017.1080p.BluRay.x265.10bit.FLAC.2.0-ADE",
        ("Id 0", "2017", 1, 1),
    ),
    (
        "Example.Show.0.S01E01",
        ("Example Show 0", None, 1, 1),
    ),
    (
        "Example.Show.0.2018.1080p.BluRay.x265-GROUP",
        ("Example Show 0", "2018", None, None),
    ),
    (
        "Example.Show.0",
        ("Example Show", None, None, None),
    ),
    (
        "Example.Show.0.1080p.BluRay.x265-GROUP",
        ("Example Show", None, None, None),
    ),
    (
        "Example.Movie.2.0.2021.1080p.BluRay.x265-GROUP",
        ("Example Movie 2", "2021", None, None),
    ),
    (
        "Example.Show.NCED.01",
        ("Example Show Nced", None, None, 1),
    ),
]


@pytest.mark.parametrize(("title", "expected"), ZERO_TITLE_CASES)
def test_python_fallback_keeps_single_zero_sequel_title(
    title: str,
    expected: tuple[Optional[str], Optional[str], Optional[int], Optional[int]],
) -> None:
    """
    片名结尾的单个 0 是续作编号，Python 兜底解析器必须保留该词元（#7556）。
    """

    def _identity(meta: MetaBase) -> tuple[Optional[str], Optional[str], Optional[int], Optional[int]]:
        return (
            meta.en_name,
            str(meta.year) if meta.year else None,
            meta.begin_season,
            meta.begin_episode,
        )

    with patch("app.utils.rust_accel.parse_metainfo", return_value=None):
        assert _identity(MetaInfo(title)) == expected


@pytest.mark.parametrize("use_rust", [True, False])
def test_animef_and_animes_do_not_trigger_category_wipe(use_rust: bool) -> None:
    """AnimeF@ADE / AnimeS@ADWeb 不得触发 CATEGORY_TAG_RE 整串抹空（Rust + Python 双端）。"""
    cases = [
        ("Witch Hat Atelier - 01 [AnimeF@ADE].mkv", "Witch Hat Atelier", 1, None, "ADE", "AnimeF@ADE"),
        (
            "Witch Hat Atelier - 01 - AnimeF@ADE [1080p].mkv",
            "Witch Hat Atelier",
            1,
            "1080p",
            "ADE",
            "AnimeF@ADE",
        ),
        (
            "Shuiro no Kamen - 09 - AnimeS@ADWeb [1080p].mkv",
            "Shuiro No Kamen",
            9,
            "1080p",
            "ADWeb",
            "AnimeS@ADWeb",
        ),
        (
            "Witch Hat Atelier - 01v2 1080p WEB-DL-AnimeF@ADE [CHS].mkv",
            "Witch Hat Atelier",
            1,
            "1080p",
            "ADE",
            "AnimeF@ADE",
        ),
    ]
    for title, expected_name, expected_ep, expected_pix, expected_team, expected_rg in cases:
        meta = _parse_meta_with_backend(title, "", use_rust)
        assert meta.name == expected_name, title
        assert meta.begin_episode == expected_ep, title
        if expected_pix:
            assert meta.resource_pix == expected_pix, title
        assert meta.resource_team == expected_team, title
        context = TemplateContextBuilder().build(meta=meta)
        assert context["releaseGroup"] == expected_rg, title


@pytest.mark.parametrize("use_rust", [True, False])
def test_anime_leading_bracket_at_group_preserved_without_diy(use_rust: bool) -> None:
    """动漫首括号 [AnimeF@ADE] 保留完整前缀避免截断悖论，[DIY@ADE] 仍排除 DIY。"""
    meta = _parse_meta_with_backend(
        "[AnimeF@ADE] Witch Hat Atelier - 01 [1080p].mkv", "", use_rust
    )
    assert meta.name == "Witch Hat Atelier"
    assert meta.begin_episode == 1
    assert meta.resource_team == "AnimeF@ADE"
    assert TemplateContextBuilder().build(meta=meta)["releaseGroup"] == "AnimeF@ADE"

    diy_meta = _parse_meta_with_backend(
        "[DIY@ADE] Witch Hat Atelier - 01 [1080p].mkv", "", use_rust
    )
    assert diy_meta.resource_team == "ADE"
    assert TemplateContextBuilder().build(meta=diy_meta)["releaseGroup"] == "ADE"


@pytest.mark.parametrize(
    ("title", "resource_team", "expected"),
    [
        ("Show.S01E01.2026.1080p.WEB-DL.H265-AnimeF@ADE.mkv", "ADE", "AnimeF@ADE"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-AnimeF@ADWeb.mkv", "ADWeb", "AnimeF@ADWeb"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-Ansgwrt@ADWeb.mkv", "ADWeb", "Ansgwrt@ADWeb"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-Nest@ADWeb.mkv", "ADWeb", "Nest@ADWeb"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-Fusae@ADE.mkv", "ADE", "Fusae@ADE"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-LINGMENG@CHDWEB.mkv", "CHDWEB", "LINGMENG@CHDWEB"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-sh@CHDBits.mkv", "CHDBits", "sh@CHDBits"),
        ("Show.S01E01.2026.1080p.WEB-DL.H265-Thor@HDSky.mkv", "HDSky", "Thor@HDSky"),
        ("Show.S01E01.2026.1080p.BluRay.HEVC-DIY@ADE.mkv", "ADE", None),
        ("Bluey S03 2021 2160p WEB-DL H.265 AAC 2.0-CMCT@制作者", "CMCT", None),
        ("Show.S01E01.2026.1080p.WEB-DL-1080p@ADWeb.mkv", "ADWeb", None),
        ("Show.S01E01.2026.1080p.WEB-DL-H265@ADWeb.mkv", "ADWeb", None),
        ("Show.S01E01.2026.1080p.WEB-DL-HDR@ADWeb.mkv", "ADWeb", None),
        ("Show.S01E01.2026.1080p.WEB-DL-WEB-DL@ADWeb.mkv", "ADWeb", None),
        ("Show.S01E01.2026.1080p.WEB-DL-AAC@ADWeb.mkv", "ADWeb", None),
        ("Anime.S01E01.1080p-DMG&VCB-Studio@ADWeb", "DMG&VCB-Studio@ADWeb", None),
        ("Dead-Zone S01E01 2026 1080p CR WEB-DL x264 AAC-AnimeF@ADE", "Zone@ADE", "AnimeF@ADE"),
    ],
)
def test_original_at_group_contract(
    title: str, resource_team: str, expected: Optional[str]
) -> None:
    """original_at_group 精准恢复紧邻已知官组左侧的压制者，排除 DIY/技术词与官组在左形态。"""
    assert ReleaseGroupsMatcher.original_at_group(title, resource_team) == expected


@pytest.mark.parametrize("use_rust", [True, False])
def test_release_group_template_filters_cross_position_zone_and_keeps_at_group(
    use_rust: bool,
) -> None:
    """{releaseGroup} 优先恢复真实压制者@官组并过滤跨位置误拼的 Zone@ADE / ADWeb@Zone。"""
    at_meta = _parse_meta_with_backend(
        "Dead-Zone S01E01 2026 1080p CR WEB-DL x264 AAC-AnimeF@ADE", "", use_rust
    )
    assert TemplateContextBuilder().build(meta=at_meta)["releaseGroup"] == "AnimeF@ADE"

    plain_meta = _parse_meta_with_backend(
        "Dead-Zone S01E01 2026 1080p CR WEB-DL x264 AAC-ADE", "", use_rust
    )
    assert TemplateContextBuilder().build(meta=plain_meta)["releaseGroup"] == "ADE"

    leading_meta = _parse_meta_with_backend(
        "[ADWeb] War-Zone S01E01 2026 2160p WEB-DL H265", "", use_rust
    )
    assert TemplateContextBuilder().build(meta=leading_meta)["releaseGroup"] == "ADWeb"


@pytest.mark.parametrize("use_rust", [True, False])
@pytest.mark.parametrize(
    ("title", "expected_type", "expected_team"),
    [
        ("[2026] 某番剧 - 01 [1080P][WEB-DL].mkv", "WEB-DL", None),
        ("[1080P] 某番剧 - 01 [WEB-DL][CHS&CHT].mkv", "WEB-DL", None),
        ("[Team(1)] Special Show - 01 [1080p][WEB-DL][H265].mkv", "WEB-DL", "Team(1)"),
        ("[国创连载] 凡人修仙传 第01集 [2160p][WEB-DL][H265].mp4", "WEB-DL", None),
        ("[7月新番] 某番剧 - 01 [1080p][WEB-DL].mkv", "WEB-DL", None),
        ("[完结] 某番剧 - 01 [1080p][WEB-DL].mkv", "WEB-DL", None),
        ("[简繁内封] 某番剧 - 01 [1080p][WEB-DL].mkv", "WEB-DL", None),
        ("[BDRip] 某番剧 - 01 [1080p].mkv", "BDRIP", None),
    ],
)
def test_anime_resource_type_and_team_blacklist(
    use_rust: bool,
    title: str,
    expected_type: str,
    expected_team: Optional[str],
) -> None:
    """MetaAnime 补认 WEB-DL/BDRIP，且兜底 release_group 过滤技术/分类/状态/字幕标签。"""
    meta = _parse_meta_with_backend(title, "", use_rust)
    assert meta.resource_type == expected_type, title
    assert meta.resource_team == expected_team, title


@pytest.mark.parametrize("use_rust", [True, False])
def test_dolby_vision_and_hdr_vivid_variants(use_rust: bool) -> None:
    """Dolby Vision 与 HDR Vivid 各种分隔与连写变体在 Rust/Python 双端均归一化一致。"""
    for title in (
        "Movie.2026.2160p.WEB-DL.Dolby.Vision.H265-ADWeb",
        "Movie 2026 2160p WEB-DL Dolby Vision H265-ADWeb",
        "Movie.2026.2160p.WEB-DL.Dolby-Vision.H265-ADWeb",
        "Movie.2026.2160p.WEB-DL.DolbyVision.H265-ADWeb",
    ):
        meta = _parse_meta_with_backend(title, "", use_rust)
        assert meta.resource_effect == "Dolby Vision", title

    for title in (
        "Test.Show.S01E01.2026.2160p.WEB-DL.H265.HDR.Vivid-ADWeb",
        "Test Show S01E01 2026 2160p WEB-DL H265 HDR Vivid-ADWeb",
        "Test.Show.S01E01.2026.2160p.WEB-DL.H265.HDR-Vivid-ADWeb",
        "Test.Show.S01E01.2026.2160p.WEB-DL.H265.HDRVivid-ADWeb",
    ):
        meta = _parse_meta_with_backend(title, "", use_rust)
        assert meta.resource_effect == "HDRVivid", title


@pytest.mark.parametrize("use_rust", [True, False])
def test_web_source_rejects_ordinary_and_post_web_words(use_rust: bool) -> None:
    """web_source 不得误识普通片名词、音轨词或 WEB-DL 后置标签，同时保留前置平台识别。"""
    for false_positive in (
        "As.We.See.It.WEB-DL.1080p.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.MA.5.1.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.CC.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.SE.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.Free.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.Play.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.Core.H264-ADWeb",
        "Show.S01E01.2026.1080p.WEB-DL.AO.H264-ADWeb",
    ):
        meta = _parse_meta_with_backend(false_positive, "", use_rust)
        assert meta.web_source is None, false_positive

    for title, expected_source in (
        ("Show.S01E01.2026.1080p.iT.WEB-DL.H264-ADWeb", "iTunes"),
        ("Show.S01E01.2026.1080p.MA.WEB-DL.H264-ADWeb", "Movies Anywhere"),
        ("Show.S01E01.2026.2160p.Bravia.Core.WEB-DL.H265-ADWeb", "Bravia Core"),
    ):
        meta = _parse_meta_with_backend(title, "", use_rust)
        assert meta.web_source == expected_source, title


@pytest.mark.parametrize("use_rust", [True, False])
def test_release_group_hygiene_dedup_leading_bracket_and_invalid_custom_regex(
    monkeypatch, use_rust: bool
) -> None:
    """验证 TrollHD 无尾随空格、ade@ADE 去重、[ADWeb] 不误判片名、非法自定义正则不崩溃。"""
    troll = _parse_meta_with_backend(
        "Bluey S03 2021 2160p WEB-DL H.265 AAC 2.0-TrollHD", "", use_rust
    )
    assert troll.resource_team == "TrollHD"

    dedup = _parse_meta_with_backend(
        "Foo.Bar-ade.2026.1080p.WEB-DL-AnimeF@ADE", "", use_rust
    )
    assert dedup.resource_team and "@" not in dedup.resource_team
    assert dedup.resource_team.casefold() == "ade"
    assert TemplateContextBuilder().build(meta=dedup)["releaseGroup"] == "AnimeF@ADE"

    leading_group_only = _parse_meta_with_backend("[ADWeb] S01E01.mkv", "", use_rust)
    assert not leading_group_only.name
    assert leading_group_only.begin_season == 1
    assert leading_group_only.begin_episode == 1
    assert leading_group_only.resource_team == "ADWeb"

    monkeypatch.setattr(
        WordsHelper,
        "get_merged_words",
        lambda key: (
            ["Team[Unclosed", "HQ"]
            if key in (SystemConfigKey.CustomReleaseGroups, SystemConfigKey.Customization)
            else []
        ),
    )
    clear_rust_parse_options_cache()
    try:
        assert ReleaseGroupsMatcher().match("Show.2026.1080p.WEB-DL-Team[Unclosed") == "Team[Unclosed"
        assert ReleaseGroupsMatcher().match("Show.2026.1080p.WEB-DL-ADWeb") == "ADWeb"
        assert CustomizationMatcher().match("Show.2026.HQ.Team[Unclosed.mkv") == "Team[Unclosed@HQ"
        safe_meta = _parse_meta_with_backend("Show.2026.1080p.HQ.WEB-DL-ADWeb", "", use_rust)
        assert safe_meta.resource_team == "ADWeb"
        assert safe_meta.customization == "HQ"
    finally:
        clear_rust_parse_options_cache()


@pytest.mark.parametrize(
    ("custom_word", "subtitle", "expected_subtitle"),
    [
        (r"E(\d+) => E0\1", "某剧 E1", "某剧 E01"),
        ("ab", "aabb 某剧", "ab 某剧"),
        ("A => AA", "A 某剧", "AA 某剧"),
    ],
)
def test_subtitle_non_idempotent_custom_words_single_pass_parity(
    monkeypatch,
    custom_word: str,
    subtitle: str,
    expected_subtitle: str,
) -> None:
    """非幂等副标题自定义词在 RUST_ACCEL=True/False 双端均仅单次应用且输出完全一致。"""
    title = "Test.Show.2026.1080p.WEB-DL.H265-ADWeb"
    monkeypatch.setattr(WordsHelper, "get_merged_words", lambda key: [])
    results = {}
    clear_rust_parse_options_cache()
    try:
        for use_rust in (True, False):
            monkeypatch.setattr(settings, "RUST_ACCEL", use_rust)
            clear_rust_parse_options_cache()
            meta = MetaInfo(title=title, subtitle=subtitle, custom_words=[custom_word])
            assert meta.subtitle == expected_subtitle
            assert meta.apply_words == [custom_word]
            results[use_rust] = (
                meta.subtitle,
                meta.apply_words,
                meta.name,
                meta.begin_season,
                meta.begin_episode,
            )
    finally:
        clear_rust_parse_options_cache()

    assert results[True] == results[False]


def test_subtitle_words_dispatch_respects_rust_revision(monkeypatch) -> None:
    """revision >= 6 直接透传原始副标题给 Rust；旧版 revision < 6 保留 Python 预跑兼容路径。"""
    title = "Test.Show.2026.1080p.WEB-DL.H265-ADWeb"
    monkeypatch.setattr(WordsHelper, "get_merged_words", lambda key: [])
    monkeypatch.setattr(settings, "RUST_ACCEL", True)

    seen_subtitles: list[Optional[str]] = []

    def _fake_parse(raw_title: str, raw_subtitle: Optional[str], _options: dict) -> dict:
        seen_subtitles.append(raw_subtitle)
        return {
            "kind": "video",
            "title": raw_title,
            "org_string": raw_title,
            "subtitle": raw_subtitle,
            "type": MediaType.MOVIE.value,
            "en_name": "Test Show",
            "year": "2026",
            "apply_words": [],
        }

    monkeypatch.setattr(rust_accel, "parse_metainfo", _fake_parse)
    clear_rust_parse_options_cache()
    try:
        monkeypatch.setattr(
            rust_accel,
            "_moviepilot_rust",
            SimpleNamespace(is_available=lambda: True, BT_PT_RECOGNITION_REVISION=6),
        )
        MetaInfo(title=title, subtitle="aabb 某剧", custom_words=["ab"])
        assert seen_subtitles[-1] == "aabb 某剧"

        monkeypatch.setattr(
            rust_accel,
            "_moviepilot_rust",
            SimpleNamespace(is_available=lambda: True, BT_PT_RECOGNITION_REVISION=5),
        )
        legacy_meta = MetaInfo(title=title, subtitle="aabb 某剧", custom_words=["ab"])
        assert seen_subtitles[-1] == "ab 某剧"
        assert legacy_meta.apply_words == ["ab"]
    finally:
        clear_rust_parse_options_cache()

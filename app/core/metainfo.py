import hashlib
from pathlib import Path
from functools import lru_cache
from typing import Tuple, List, Optional

import regex as re
import anitopy

from app.core.config import settings
from app.core.meta import MetaAnime, MetaVideo, MetaBase
from app.core.meta.metabase import (
    needs_subtitle_season_episode_reconcile,
    title_case_en_name,
)
from app.core.meta.metaanime import (
    extract_anime_cn_name,
    extract_anime_resource_type,
    extract_anime_video_encode,
    extract_multilingual_anime_names,
    has_versioned_anime_episode,
    is_invalid_anime_release_group,
    normalize_versioned_anime_episode,
)
from app.core.meta.infopath import (
    clear_parsed_title_for_parent_merge,
    is_decimal_or_special_file_stem,
    is_special_season_dir,
    should_use_parent_title_for_file_stem,
)
from app.core.meta.metavideo import (
    BRACKET_EPISODE_PACK_RE,
    BRACKET_RESOURCE_RE,
    DECIMAL_EPISODE_RE,
    FIRST_BRACKET_RE,
    PLAIN_SEASON_NUMBER_RE,
    PLUS_TILDE_EPISODE_RE,
    SPECIAL_EXTRA_TAG_RE,
    extract_bracket_episode_pack,
    extract_decimal_episode_ints,
    has_hash_episode,
    has_integer_episode_outside_decimal,
    is_movie_year_range_collection,
    is_part_value,
    is_resolution_token_in_title,
)
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.meta.variant import (
    ContentVariantMatcher,
    clear_content_variant_cache,
    get_content_variant_rules,
    match_subtitle_safe,
)
from app.core.meta.words import WordsMatcher
from app.log import logger
from app.schemas.types import MediaType
from app.utils import rust_accel
from app.utils.string import StringUtils


_ANIME_BRACKET_RE = re.compile(r'【(?!\d+[PI]】)[+0-9XVPI-]+】\s*【', re.IGNORECASE)
_ANIME_STANDALONE_EPISODE_BRACKET_RE = re.compile(
    r'[\]】]\s*[\[【](?!(?:(?:19|20)\d{2}|480|576|720|1080|1440|2160|4320)[\]】])'
    r'\d{1,4}(?:-\d{1,4}|v\d+)?[\]】]',
    re.IGNORECASE,
)
_ANIME_DASH_EPISODE_RE = re.compile(r'\s+-\s+[\dv]{1,4}(?:\s+|(?=[\[【(（])|$)', re.IGNORECASE)
_EXPLICIT_VIDEO_SE_RE = re.compile(r'(?<![A-Za-z0-9])S\d{1,4}E\d{1,4}(?:E\d{1,4})*(?![0-9])', re.IGNORECASE)
_LEADING_ANIME_BRACKET_RE = re.compile(r'^\s*[\[【][^\]】]+[\]】]')
_VIDEO_SEASON_EPISODE_RE = re.compile(
    r"S\d{2}\s*-\s*S\d{2}|S\d{2}|\s+S\d{1,2}|"
    r"EP?\d{2,4}\s*-\s*EP?\d{2,4}|EP?\d{2,4}|\s+EP?\d{1,4}",
    re.IGNORECASE,
)
_ANIME_SQUARE_BRACKET_RE = re.compile(r'\[(?!\d+[PI]])[+0-9XVPI-]+]\s*\[', re.IGNORECASE)

_BRACED_METAINFO_RE = re.compile(r'(?<={\[)[\W\w]+(?=]})')
_BRACED_TMDBID_RE = re.compile(r'(?<=tmdbid=)\d+')
_BRACED_DOUBANID_RE = re.compile(r'(?<=doubanid=)\d+')
_BRACED_BANGUMIID_RE = re.compile(r'(?<=bangumiid=)\d+')
_BRACED_ANILISTID_RE = re.compile(r'(?<=anilistid=)\d+')
_BRACED_TYPE_RE = re.compile(r'(?<=type=)\w+')
_BRACED_EPISODE_GROUP_RE = re.compile(r'(?:^|;)g=([0-9a-fA-F]+)(?=;|$)')
_BRACED_BEGIN_SEASON_RE = re.compile(r'(?<=s=)\d+')
_BRACED_END_SEASON_RE = re.compile(r'(?<=s=\d+-)\d+')
_BRACED_BEGIN_EPISODE_RE = re.compile(r'(?<=e=)\d+')
_BRACED_END_EPISODE_RE = re.compile(r'(?<=e=\d+-)\d+')
_EMBY_TMDB_RE_LIST = (
    re.compile(r'\[tmdbid[=\-](\d+)\]'),
    re.compile(r'\[tmdb[=\-](\d+)\]'),
    re.compile(r'\{tmdbid[=\-](\d+)\}'),
    re.compile(r'\{tmdb[=\-](\d+)\}'),
    re.compile(r'(?i)\(tmdbid[=\-]\s*(\d+)\s*\)'),
    re.compile(r'(?i)\(tmdb[=\-]\s*(\d+)\s*\)'),
)
_EXTENDED_MEDIA_ID_RE_LIST = {
    "douban": (
        re.compile(r'(?i)\[doubanid[=\-]\s*(\d+)\s*\]'),
        re.compile(r'(?i)\[douban[=\-]\s*(\d+)\s*\]'),
        re.compile(r'(?i)\{doubanid[=\-]\s*(\d+)\s*\}'),
        re.compile(r'(?i)\{douban[=\-]\s*(\d+)\s*\}'),
        re.compile(r'(?i)\(doubanid[=\-]\s*(\d+)\s*\)'),
        re.compile(r'(?i)\(douban[=\-]\s*(\d+)\s*\)'),
    ),
    "bangumi": (
        re.compile(r'\[bangumiid[=\-](\d+)\]'),
        re.compile(r'\[bangumi[=\-](\d+)\]'),
        re.compile(r'\{bangumiid[=\-](\d+)\}'),
        re.compile(r'\{bangumi[=\-](\d+)\}'),
    ),
    "anilist": (
        re.compile(r'\[anilistid[=\-](\d+)\]'),
        re.compile(r'\[anilist[=\-](\d+)\]'),
        re.compile(r'\{anilistid[=\-](\d+)\}'),
        re.compile(r'\{anilist[=\-](\d+)\}'),
    ),
}
_EXTENDED_MEDIA_ID_TAG_RE = re.compile(
    r'(?:bangumi(?:id)?|anilist(?:id)?)[=\-]\d+',
    re.IGNORECASE,
)
_STANDALONE_DOUBAN_ID_TAG_RE = re.compile(
    r'[\[\{(]\s*douban(?:id)?[=\-]\s*\d+\s*[\]\})]',
    re.IGNORECASE,
)
_BRACKET_PACK_NOISE_CN_RE = re.compile(
    r"(?i)^[\d\s\-~～–—至+]+(?:OVA|OAD|SP|合集|全集|完[结結]|特典|番外|剧场版|劇場版|[\d\s+])*$"
)
_TRAILING_SPECIAL_EN_RE = re.compile(
    r"(?i)\s+(?:SP\d{0,3}|OVA\d{0,3}|OAD\d{0,3}|OAV\d{0,3}|NCOP\d{0,3}|NCED\d{0,3})$"
)
_CN_SPECIAL_SEASON_EP_RE = re.compile(r"第\s*[0-9一二三四五六七八九十百零两兩〇]*[两兩〇][0-9一二三四五六七八九十百零两兩〇]*\s*[季集话話期幕]")
_RUST_PARSE_OPTIONS_CACHE_KEY = "_cache_key"
_EXPLICIT_SEASON_ONE_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9])(?:S0?1(?![0-9])|Season[\s._]+0?1(?![0-9]))"
)
_ORDINAL_SEASON_PREFIX_RE = re.compile(r"(?i)(?:1st|2nd|3rd|\d+th)[\s._-]+$")
_TRAILING_SEASON_NOISE_RE = re.compile(r"(?i)\s+Season(?:\s+Cour\s*\d+|\s+Part\s*\d+)?\s*$")
_ZERO_SEQUEL_NEXT_RE = re.compile(
    r"(?i)^[\s._\-]+0[\s._\-]+(?:S\d{1,2}(?:E\d{1,4})?|EP?\d{1,4}|(?:19|20)\d{2})(?![A-Za-z0-9])"
)
# 外挂字幕的语言及强制/默认标记尾缀（与 Rust SUBTITLE_LANGUAGE_SUFFIX_RE 保持一致）
_SUBTITLE_LANGUAGE_SUFFIX_RE = re.compile(
    r"(?i)(?:[.](?:chs(?:&eng)?|cht(?:&eng)?|sc|tc|chi|zho|zh(?:[-_](?:hans|hant|cn|tw|hk|sg))?|en(?:[-_](?:us|gb))?|eng|ja|jpn|ko|kor|forced|default|sdh))+$"
)
_EXTRA_SUBTITLE_EXTS = frozenset({".ass", ".srt", ".ssa", ".sup", ".vtt", ".sub"})


def _normalize_legacy_media_id(value: Optional[str]) -> Optional[str]:
    """规范化显式数字媒体 ID，拒绝全 0 或空值，与 Rust normalize_legacy_media_id 对齐。"""
    cleaned = (value or "").strip()
    if cleaned and cleaned.isdigit() and any(ch != "0" for ch in cleaned):
        return cleaned
    return None


def _has_episode_offset_word(words: Optional[List[str]]) -> bool:
    """
    判断生效识别词中是否包含集数偏移规则。
    """
    for word in words or ():
        if word and not word.startswith("#") and " <> " in word and " >> " in word:
            return True
    return False


def _sanitize_decimal_episodes(meta: MetaBase, prepared_title: Optional[str]) -> None:
    """
    拦截小数集/总集篇（如 S01E13.5、- 08.5、EP13.5）被截断冒充正片整数集，并清理旧版 Rust 残留片名与虚假 S01。
    """
    decimal_ints = extract_decimal_episode_ints(prepared_title)
    if not decimal_ints:
        return
    if meta.type == MediaType.UNKNOWN:
        meta.type = MediaType.TV
    if (
        meta.begin_episode in decimal_ints
        and meta.end_episode is None
        and not has_integer_episode_outside_decimal(prepared_title, meta.begin_episode)
    ):
        meta.begin_episode = None
        meta.end_episode = None
        meta.total_episode = 0
    # 清理旧版 Rust 未剥离小数集时残留在片名末尾的 "12 5" 等碎片与由 00.5 误推的假 S01
    if prepared_title:
        for match in DECIMAL_EPISODE_RE.finditer(prepared_title):
            ep_str = match.group("ep_explicit") or match.group("ep_dash") or match.group("ep_cn")
            dec_str = match.group("dec_explicit") or match.group("dec_dash") or match.group("dec_cn")
            if ep_str and dec_str and meta.en_name:
                ep_num = str(int(ep_str))
                meta.en_name = re.sub(
                    rf"\s+(?:0*{re.escape(ep_num)})\s+{re.escape(dec_str)}\s*$",
                    "",
                    meta.en_name,
                ).strip() or None
        if (
            meta.begin_season == 1
            and meta.total_season == 0
            and not _EXPLICIT_SEASON_ONE_RE.search(prepared_title)
            and "第一季" not in prepared_title
            and "第1季" not in prepared_title
        ):
            meta.begin_season = None


def _restore_zero_sequel_name(meta: MetaBase, prepared_title: str) -> None:
    """
    修复 Rust 路径丢失片名末尾独立 0 续作编号（如 Steins;Gate 0、ID-0）的问题。
    """
    if not meta.en_name or meta.en_name.endswith(" 0"):
        return
    words = meta.en_name.split()
    if not words or words[-1].isdigit():
        return
    last_word = re.escape(words[-1])
    for match in re.finditer(rf"(?i)(?<![A-Za-z0-9]){last_word}(?![A-Za-z0-9])", prepared_title):
        if _ZERO_SEQUEL_NEXT_RE.match(prepared_title[match.end():]):
            meta.en_name = f"{meta.en_name} 0"
            return


def _reconcile_rust_edge_cases(meta: MetaBase, parsed: dict) -> None:
    """
    对 Rust 扩展已知边界瑕疵执行零回退就地纠偏，保持 Rust 与 Python 双端口径一致。
    """
    prepared_title = meta.org_string or meta.title or ""
    if not prepared_title:
        return

    # 1. 防止 Show - S01E01 - 2160p / 1080p 把分辨率数字误吃成结束集或开始集
    if is_resolution_token_in_title(prepared_title, meta.end_episode):
        meta.end_episode = None
        meta.total_episode = 1 if meta.begin_episode is not None else 0
    if is_resolution_token_in_title(prepared_title, meta.begin_episode):
        meta.begin_episode = None
        meta.end_episode = None
        meta.total_episode = 0

    # 2. 修复无前导零且无前置年份的 Season N 季号丢失（仅 video 分支）
    if parsed.get("kind") != "anime":
        season_match = PLAIN_SEASON_NUMBER_RE.search(prepared_title)
        if season_match and not _ORDINAL_SEASON_PREFIX_RE.search(prepared_title[:season_match.start()]):
            season_val = int(season_match.group(1))
            if (
                meta.begin_season is None
                or (
                    meta.begin_season == 1
                    and season_val != 1
                    and not _EXPLICIT_SEASON_ONE_RE.search(prepared_title)
                )
            ):
                meta.begin_season = season_val
                meta.total_season = 1
                meta.type = MediaType.TV
                if meta.en_name:
                    meta.en_name = _TRAILING_SEASON_NOISE_RE.sub("", meta.en_name).strip()

    # 3. 拦截小数集/总集篇截断冒充正片整数集
    _sanitize_decimal_episodes(meta, prepared_title)

    # 4. 修复 E01+E02 / EP01~EP12 连播丢首集或污染片名
    plus_match = PLUS_TILDE_EPISODE_RE.search(prepared_title)
    if plus_match:
        ep1, ep2 = int(plus_match.group("ep1")), int(plus_match.group("ep2"))
        if ep1 < ep2 and (meta.begin_episode != ep1 or meta.end_episode != ep2):
            meta.begin_episode = ep1
            meta.end_episode = ep2
            meta.total_episode = ep2 - ep1 + 1
            meta.type = MediaType.TV
        if meta.cn_name:
            meta.cn_name = PLUS_TILDE_EPISODE_RE.sub("", meta.cn_name).strip()
        if meta.en_name:
            meta.en_name = PLUS_TILDE_EPISODE_RE.sub("", meta.en_name).strip()

    # 5. 支持 4 位千集方括号范围 [1001-1150] 与 [1-12合集+OVA]，并清理旧版 Rust 片名残留
    bracket_pack = extract_bracket_episode_pack(prepared_title)
    if bracket_pack is not None:
        ep1, ep2 = bracket_pack
        if meta.begin_episode is None:
            meta.begin_episode = ep1
            meta.end_episode = ep2
            meta.total_episode = ep2 - ep1 + 1
            meta.type = MediaType.TV
        if meta.en_name:
            meta.en_name = re.sub(
                rf"\s+0*{ep1}(?:\s+0*{ep2})?\s*$",
                "",
                meta.en_name,
            ).strip() or None
            if meta.en_name:
                meta.en_name = BRACKET_EPISODE_PACK_RE.sub("", meta.en_name).strip() or None
        if meta.cn_name and _BRACKET_PACK_NOISE_CN_RE.fullmatch(meta.cn_name.strip()):
            meta.cn_name = None

    # 5b. 清理旧版 Rust 未剥离的独立特典后缀（如 " - SP01"、" - OVA01"、" - NCOP01"）
    if meta.en_name and SPECIAL_EXTRA_TAG_RE.search(prepared_title):
        cleaned_en = _TRAILING_SPECIAL_EN_RE.sub("", meta.en_name).strip()
        if cleaned_en:
            meta.en_name = cleaned_en

    # 5c. 兼容旧版 Rust 未识别中文「两/兩/〇」数字季集（如 第两季、第〇一集）
    if _CN_SPECIAL_SEASON_EP_RE.search(prepared_title) and (
        meta.begin_season is None or meta.begin_episode is None
    ):
        meta.init_subtitle(prepared_title)

    # 6. 拦截 2001-2003 Trilogy / Collection 误截断为单部首年电影
    if is_movie_year_range_collection(prepared_title) and meta.type != MediaType.TV:
        meta.type = MediaType.COLLECTION
        meta.year = None

    # 7. 修复 Steins;Gate 0 等末尾独立 0 续作编号丢失
    _restore_zero_sequel_name(meta, prepared_title)

    # 8. 修复首方括号片名（如 [Oshi no Ko] S01E01）被清空为空串
    if not meta.name:
        first_bracket = FIRST_BRACKET_RE.match(prepared_title)
        if first_bracket:
            candidate = first_bracket.group(1).strip()
            if (
                candidate
                and not candidate.isdigit()
                and not BRACKET_RESOURCE_RE.fullmatch(candidate)
                and not ReleaseGroupsMatcher().match(f"[{candidate}]")
            ):
                if StringUtils.is_chinese(candidate):
                    meta.cn_name = candidate
                else:
                    meta.en_name = title_case_en_name(candidate)
                # 补提取首方括号后紧跟的分辨率（Rust 因无片名提前跳过分辨率识别）
                if not meta.resource_pix:
                    pix_match = re.search(
                        r"(?i)(?<![A-Za-z0-9])(480|576|720|1080|1440|2160|4320)[pi](?![A-Za-z0-9])",
                        prepared_title[first_bracket.end():],
                    )
                    if pix_match:
                        meta.resource_pix = pix_match.group(0).lower()

    # 9. 修复单 token 纯数字或罗马数字短标题（如 1917、300、9、X）在非文件场景下被清空
    if (
        not meta.name
        and not meta.isfile
        and meta.begin_season is None
        and meta.begin_episode is None
        and not meta.year
    ):
        stripped_title = prepared_title.strip()
        if stripped_title and " " not in stripped_title and re.fullmatch(r"[0-9A-Za-z]+", stripped_title):
            meta.en_name = stripped_title


def _reconcile_numeric_movie_file_path(
    path: Path,
    meta: MetaBase,
    custom_words: Optional[List[str]] = None,
) -> MetaBase:
    """
    结合电影父目录特征纠正纯数字电影文件（如 1917 (2019)/1917.mkv）被误判为电视剧第 N 集。
    """
    stem = path.stem
    parent_name = path.parent.name if path.parent else ""
    if not (stem and stem.isdigit() and len(stem) < 5 and parent_name):
        return meta
    dir_meta = MetaInfo(title=parent_name, custom_words=custom_words)
    if (
        dir_meta.type == MediaType.TV
        or dir_meta.begin_season is not None
        or dir_meta.begin_episode is not None
        or not dir_meta.year
    ):
        return meta
    is_year_like_movie = len(stem) == 4 and 1900 <= int(stem) <= 2099
    matches_parent_title = StringUtils.clear_upper(dir_meta.name or "") == stem
    if not (is_year_like_movie or matches_parent_title):
        return meta
    meta.type = MediaType.MOVIE
    meta.begin_episode = None
    meta.end_episode = None
    meta.total_episode = 0
    meta.begin_season = None
    meta.end_season = None
    meta.total_season = 0
    meta.cn_name = dir_meta.cn_name
    meta.en_name = dir_meta.en_name or stem
    meta.year = dir_meta.year
    if not meta.tmdbid and dir_meta.tmdbid:
        meta.tmdbid = dir_meta.tmdbid
    if not meta.doubanid and dir_meta.doubanid:
        meta.doubanid = dir_meta.doubanid
    if not meta.bangumiid and dir_meta.bangumiid:
        meta.bangumiid = dir_meta.bangumiid
    if not meta.anilistid and dir_meta.anilistid:
        meta.anilistid = dir_meta.anilistid
    if not meta.media_source and dir_meta.media_source:
        meta.media_source = dir_meta.media_source
    if not meta.media_id and dir_meta.media_id:
        meta.media_id = dir_meta.media_id
    return meta


def _empty_metainfo() -> dict:
    """
    返回媒体标签的默认结构，避免不同识别请求之间共享可变状态。
    """
    return {
        'tmdbid': None,
        'doubanid': None,
        'bangumiid': None,
        'anilistid': None,
        'media_source': None,
        'media_id': None,
        'type': None,
        'episode_group': None,
        'begin_season': None,
        'end_season': None,
        'total_season': None,
        'begin_episode': None,
        'end_episode': None,
        'total_episode': None,
    }


def _apply_range_total(metainfo: dict, begin_key: str, end_key: str, total_key: str) -> None:
    """
    计算季/集范围总数（兼容 s=0 / e=0 特别季与第 0 集）；保留原有倒序输入自动交换的兼容行为。
    """
    begin_val = metainfo.get(begin_key)
    end_val = metainfo.get(end_key)
    if begin_val is not None and end_val is not None:
        if begin_val > end_val:
            begin_val, end_val = end_val, begin_val
            metainfo[begin_key], metainfo[end_key] = begin_val, end_val
        metainfo[total_key] = end_val - begin_val + 1
    elif begin_val is not None and end_val is None:
        metainfo[total_key] = 1


def _rust_parse_options_cache_key(options: dict) -> str:
    """
    生成 Rust Meta 配置缓存键，避免扩展层每次重新展开大配置。
    """
    digest = hashlib.blake2b(digest_size=16)

    def update(value) -> None:
        digest.update(repr(value).encode("utf-8"))
        digest.update(b"\0")

    streaming_platforms = options.get("streaming_platforms") or {}
    update(tuple(options.get("custom_words") or []))
    update(tuple(options.get("media_exts") or []))
    update(options.get("release_groups") or "")
    update(tuple(options.get("customization") or []))
    update(tuple(options.get("content_variant_rules") or []))
    update(tuple(sorted(
        (str(key), str(value))
        for key, value in streaming_platforms.items()
    )))
    return digest.hexdigest()


def _find_metainfo_python(title: str) -> Tuple[str, dict]:
    """
    使用 Python 解析标题中的显式媒体标签，作为 Rust 入口不可用时的兜底。
    """
    metainfo = _empty_metainfo()
    if not title:
        return title, metainfo
    org_title = title
    # 从标题中提取媒体信息 格式为{[tmdbid=xxx;type=xxx;g=xxx;s=xxx;e=xxx]}
    results = _BRACED_METAINFO_RE.findall(title)
    if results:
        for result in results:
            # 查找tmdbid信息
            tmdbid = _BRACED_TMDBID_RE.search(result)
            if tmdbid and tmdbid.group(0).isdigit():
                metainfo['tmdbid'] = tmdbid.group(0)
            # 查找豆瓣id信息
            doubanid = _BRACED_DOUBANID_RE.search(result)
            if doubanid and doubanid.group(0).isdigit():
                metainfo['doubanid'] = doubanid.group(0)
            # 查找Bangumi ID信息
            bangumiid = _BRACED_BANGUMIID_RE.search(result)
            if bangumiid and bangumiid.group(0).isdigit():
                metainfo['bangumiid'] = bangumiid.group(0)
            # 查找AniList ID信息
            anilistid = _BRACED_ANILISTID_RE.search(result)
            if anilistid and anilistid.group(0).isdigit():
                metainfo['anilistid'] = anilistid.group(0)
            # 查找媒体类型
            mtype = _BRACED_TYPE_RE.search(result)
            if mtype:
                media_type = mtype.group(0)
                if media_type in ["movie", "movies"]:
                    metainfo['type'] = MediaType.MOVIE
                elif media_type == "tv":
                    metainfo['type'] = MediaType.TV
            # 查找剧集组
            episode_group = _BRACED_EPISODE_GROUP_RE.search(result)
            if episode_group:
                metainfo['episode_group'] = episode_group.group(1)
            # 查找季信息
            begin_season = _BRACED_BEGIN_SEASON_RE.search(result)
            if begin_season and begin_season.group(0).isdigit():
                metainfo['begin_season'] = int(begin_season.group(0))
            end_season = _BRACED_END_SEASON_RE.search(result)
            if end_season and end_season.group(0).isdigit():
                metainfo['end_season'] = int(end_season.group(0))
            # 查找集信息
            begin_episode = _BRACED_BEGIN_EPISODE_RE.search(result)
            if begin_episode and begin_episode.group(0).isdigit():
                metainfo['begin_episode'] = int(begin_episode.group(0))
            end_episode = _BRACED_END_EPISODE_RE.search(result)
            if end_episode and end_episode.group(0).isdigit():
                metainfo['end_episode'] = int(end_episode.group(0))
            # 去除title中该部分
            if (
                tmdbid
                or doubanid
                or bangumiid
                or anilistid
                or mtype
                or episode_group
                or begin_season
                or end_season
                or begin_episode
                or end_episode
            ):
                title = title.replace(f"{{[{result}]}}", '')

    # 支持Emby格式的ID标签；第一个 [tmdbid] 历史上始终优先处理，用于覆盖前面 {[...]} 中的旧标签；
    # 同一标题存在多个合法标签（如片名自带 {tmdb-99999} + 末尾真实 {tmdb-11111}）时取最靠右的最后一个合法 ID。
    tmdbid_matches = [
        normalized
        for match in _EMBY_TMDB_RE_LIST[0].finditer(title)
        if (normalized := _normalize_legacy_media_id(match.group(1)))
    ]
    if _EMBY_TMDB_RE_LIST[0].search(title):
        if tmdbid_matches:
            metainfo['tmdbid'] = tmdbid_matches[-1]
        title = _EMBY_TMDB_RE_LIST[0].sub('', title).strip()
    other_tmdb_hits: list[tuple[int, str]] = []
    for tmdb_re in _EMBY_TMDB_RE_LIST[1:]:
        for match in tmdb_re.finditer(title):
            normalized = _normalize_legacy_media_id(match.group(1))
            if normalized:
                other_tmdb_hits.append((match.end(), normalized))
    if not metainfo['tmdbid'] and other_tmdb_hits:
        other_tmdb_hits.sort(key=lambda item: item[0])
        metainfo['tmdbid'] = other_tmdb_hits[-1][1]
    for tmdb_re in _EMBY_TMDB_RE_LIST[1:]:
        if tmdb_re.search(title):
            title = tmdb_re.sub('', title).strip()

    for source, patterns in _EXTENDED_MEDIA_ID_RE_LIST.items():
        key = f"{source}id"
        source_hits: list[tuple[int, str]] = []
        for media_id_re in patterns:
            for match in media_id_re.finditer(title):
                normalized = _normalize_legacy_media_id(match.group(1))
                if normalized:
                    source_hits.append((match.end(), normalized))
        if not metainfo.get(key) and source_hits:
            source_hits.sort(key=lambda item: item[0])
            metainfo[key] = source_hits[-1][1]
        for media_id_re in patterns:
            if media_id_re.search(title):
                title = media_id_re.sub('', title).strip()

    if metainfo.get('tmdbid'):
        metainfo['media_source'] = 'themoviedb'
        metainfo['media_id'] = metainfo['tmdbid']
    elif metainfo.get('doubanid'):
        metainfo['media_source'] = 'douban'
        metainfo['media_id'] = metainfo['doubanid']
    elif metainfo.get('bangumiid'):
        metainfo['media_source'] = 'bangumi'
        metainfo['media_id'] = metainfo['bangumiid']
    elif metainfo.get('anilistid'):
        metainfo['media_source'] = 'anilist'
        metainfo['media_id'] = metainfo['anilistid']

    # 仅在剥离了媒体标签后折叠连续多余空格，防止改动未命中标签的原始标题
    if title != org_title:
        title = re.sub(r"\s{2,}", " ", title).strip()

    # 计算季集总数
    _apply_range_total(metainfo, 'begin_season', 'end_season', 'total_season')
    _apply_range_total(metainfo, 'begin_episode', 'end_episode', 'total_episode')
    return title, metainfo


def _rust_handles_subtitle_words() -> bool:
    """
    判断当前已加载的 Rust 扩展是否在内部单次处理副标题替换/屏蔽词（revision >= 6）。
    """
    ext = getattr(rust_accel, "_moviepilot_rust", None)
    revision = getattr(ext, "BT_PT_RECOGNITION_REVISION", 0) if ext is not None else 0
    return isinstance(revision, int) and revision >= 6


def _apply_words_to_subtitle(
        subtitle: Optional[str],
        custom_words: List[str] = None,
) -> Tuple[Optional[str], List[str]]:
    """
    兼容旧版 Rust（BT_PT_RECOGNITION_REVISION < 6）：向 Rust 传递副标题前仅应用非偏移类识别词（替换/屏蔽），
    集数偏移规则交由 Rust 单次执行，避免 Python 与 Rust 双侧重复偏移。
    """
    if not subtitle:
        return subtitle, []
    return WordsMatcher().prepare_subtitle_replacements(subtitle, custom_words=custom_words)


def _merge_apply_words(*word_groups: List[str]) -> List[str]:
    """
    合并标题与副标题的识别词应用记录，保持原有顺序并去重。
    """
    merged: List[str] = []
    for words in word_groups:
        for word in words or []:
            if word not in merged:
                merged.append(word)
    return merged


def _build_meta_info(
        title: str,
        subtitle: Optional[str] = None,
        custom_words: List[str] = None,
        apply_custom_words: bool = True,
) -> MetaBase:
    """
    根据标题构造元数据
    """
    # 原标题
    org_title = title
    # 预处理标题与副标题（含跨字段集数偏移）
    if apply_custom_words:
        title, subtitle, apply_words = WordsMatcher().prepare_with_subtitle(
            title, subtitle=subtitle, custom_words=custom_words
        )
    else:
        apply_words = []
    # 获取标题中媒体信息
    title, metainfo = find_metainfo(title)
    # 判断是否处理文件：仅剥离末尾媒体/字幕后缀，禁止用 Path(title).stem 截断含 '/' 的片名或别名（如 Face/Off）
    media_exts = {ext.lower() for ext in (settings.RMT_MEDIAEXT + settings.RMT_SUBEXT + settings.RMT_AUDIOEXT)}
    sub_exts = {ext.lower() for ext in settings.RMT_SUBEXT} | _EXTRA_SUBTITLE_EXTS
    suffix = Path(title).suffix if title else ""
    if suffix and suffix.lower() in media_exts and len(title) > len(suffix):
        isfile = True
        stem = title[:-len(suffix)]
        if suffix.lower() in sub_exts:
            stem = _SUBTITLE_LANGUAGE_SUFFIX_RE.sub("", stem)
        title = stem
    else:
        isfile = False
    # 识别
    meta = MetaAnime(title, subtitle, isfile) if is_anime(title) else MetaVideo(title, subtitle, isfile)
    # 保护 MetaAnime 与 MetaVideo 均不把小数集截断冒充为正片整数集
    _sanitize_decimal_episodes(meta, title)
    # 记录原标题
    meta.title = org_title
    # 记录使用的识别词
    meta.apply_words = apply_words or []
    # 修正媒体信息
    if metainfo.get('tmdbid'):
        try:
            meta.tmdbid = int(metainfo['tmdbid'])
        except ValueError as _:
            logger.warn("tmdbid 必须是数字")
    if metainfo.get('doubanid'):
        meta.doubanid = metainfo['doubanid']
    if metainfo.get('bangumiid'):
        try:
            meta.bangumiid = int(metainfo['bangumiid'])
        except (ValueError, TypeError):
            logger.warn("bangumiid 必须是数字")
    if metainfo.get('anilistid'):
        try:
            meta.anilistid = int(metainfo['anilistid'])
        except (ValueError, TypeError):
            logger.warn("anilistid 必须是数字")
    if metainfo.get('media_source'):
        meta.media_source = metainfo['media_source']
    if metainfo.get('media_id'):
        meta.media_id = str(metainfo['media_id'])
    if metainfo.get('type'):
        meta.type = MediaType(metainfo['type']) if isinstance(metainfo['type'], str) else metainfo['type']
    if metainfo.get('episode_group'):
        meta.episode_group = metainfo['episode_group']
    if metainfo.get('begin_season') is not None:
        meta.begin_season = metainfo['begin_season']
    if metainfo.get('end_season') is not None:
        meta.end_season = metainfo['end_season']
    if metainfo.get('total_season') is not None:
        meta.total_season = metainfo['total_season']
    if metainfo.get('begin_episode') is not None:
        meta.begin_episode = metainfo['begin_episode']
    if metainfo.get('end_episode') is not None:
        meta.end_episode = metainfo['end_episode']
    if metainfo.get('total_episode') is not None:
        meta.total_episode = metainfo['total_episode']
    return meta


@lru_cache(maxsize=1)
def _rust_default_parse_options() -> dict:
    """
    缓存 Rust Meta 默认解析配置，避免热路径反复读取配置并复制流媒体平台大表。
    """
    from app.core.meta.customization import CustomizationMatcher
    from app.core.meta.releasegroup import ReleaseGroupsMatcher
    from app.core.meta.streamingplatform import StreamingPlatforms
    from app.helper.words import WordsHelper
    from app.schemas.types import SystemConfigKey

    release_groups = ReleaseGroupsMatcher().get_release_groups()

    customization = CustomizationMatcher.normalize_customization(
        WordsHelper.get_merged_words(SystemConfigKey.Customization)
    )
    content_variant_rules = ContentVariantMatcher.normalize_rules(
        get_content_variant_rules()
    )
    options = {
        "custom_words": WordsMatcher.sanitize_global_words(
            WordsHelper.get_merged_words(SystemConfigKey.CustomIdentifiers)
        ),
        "media_exts": settings.RMT_MEDIAEXT + settings.RMT_SUBEXT + settings.RMT_AUDIOEXT,
        "release_groups": release_groups,
        "customization": customization,
        "content_variant_rules": content_variant_rules,
        "streaming_platforms": StreamingPlatforms().get_lookup_cache(),
    }
    options[_RUST_PARSE_OPTIONS_CACHE_KEY] = _rust_parse_options_cache_key(options)
    return options


@lru_cache(maxsize=256)
def _rust_custom_parse_options(custom_words: Tuple[str, ...]) -> dict:
    """
    缓存带自定义识别词的 Rust Meta 配置，避免同一组识别词重复构造配置对象。
    """
    options = dict(_rust_default_parse_options())
    options["custom_words"] = list(custom_words)
    options[_RUST_PARSE_OPTIONS_CACHE_KEY] = _rust_parse_options_cache_key(options)
    return options


def _rust_parse_options(custom_words: List[str] = None) -> dict:
    """
    收集 Rust Meta 解析所需的运行时配置，避免 Rust 层直接访问数据库和 settings。

    空列表沿用全局规则；传入非空局部识别词时与全局规则合并（支持 `@global` 占位符指定全局规则展开位置）。
    """
    default_options = _rust_default_parse_options()
    if not custom_words:
        return default_options
    merged_words = WordsMatcher.merge_words_lists(
        default_options.get("custom_words"),
        custom_words,
    )
    return _rust_custom_parse_options(tuple(merged_words))


def clear_rust_parse_options_cache() -> None:
    """
    清理 Rust Meta 默认解析配置缓存与内容变体识别缓存，供系统配置变更后重载使用。
    """
    _rust_default_parse_options.cache_clear()
    _rust_custom_parse_options.cache_clear()
    clear_content_variant_cache()


def _meta_from_rust(
    parsed: dict,
    *,
    path_fallback_candidates: Tuple[str, ...] = (),
    fallback_subtitle: Optional[str] = None,
) -> Optional[MetaBase]:
    """
    将 Rust 解析结果灌回现有 MetaVideo/MetaAnime 对象，保留下游属性和方法兼容性。

    当 Rust 扩展尚未原生返回 ``content_variant`` 时在 Python 侧补全；
    主标题未命中内容变体且存在副标题时，再通过 ``match_subtitle_safe`` 补全，
    确保 Rust 与 Python 两条路径行为完全一致。
    """
    if not parsed:
        return None
    meta = MetaAnime("") if parsed.get("kind") == "anime" else MetaVideo("")
    type_map = {
        MediaType.MOVIE.value: MediaType.MOVIE,
        MediaType.TV.value: MediaType.TV,
        MediaType.COLLECTION.value: MediaType.COLLECTION,
        MediaType.UNKNOWN.value: MediaType.UNKNOWN,
    }
    if "content_variant" in parsed:
        content_variant = parsed.get("content_variant") or None
    else:
        matcher = ContentVariantMatcher()
        candidates = path_fallback_candidates or (
            parsed.get("org_string") or parsed.get("title") or "",
        )
        content_variant = None
        for candidate in candidates:
            if not candidate:
                continue
            matched = matcher.match(title=candidate)
            if matched:
                content_variant = matched
                break
    if not content_variant:
        effective_subtitle = parsed.get("subtitle") or fallback_subtitle
        if effective_subtitle:
            effective_title = parsed.get("org_string") or parsed.get("title") or ""
            content_variant = match_subtitle_safe(effective_subtitle, title=effective_title) or None
    fields = {
        "isfile": parsed.get("isfile") or False,
        "title": parsed.get("title") or "",
        "org_string": parsed.get("org_string"),
        "subtitle": parsed.get("subtitle"),
        "type": type_map.get(parsed.get("type"), MediaType.UNKNOWN),
        "cn_name": parsed.get("cn_name"),
        "en_name": parsed.get("en_name"),
        "original_name": parsed.get("original_name"),
        "year": parsed.get("year"),
        "total_season": parsed.get("total_season") or 0,
        "begin_season": parsed.get("begin_season"),
        "end_season": parsed.get("end_season"),
        "total_episode": parsed.get("total_episode") or 0,
        "begin_episode": parsed.get("begin_episode"),
        "end_episode": parsed.get("end_episode"),
        "_episode_list": list(parsed["episode_list"]) if parsed.get("episode_list") else None,
        # Rust 扩展同样会把独立的 DVD 片源误识别为分段，这里统一纠正
        "part": parsed.get("part") if is_part_value(parsed.get("part")) else None,
        "resource_type": parsed.get("resource_type"),
        "resource_effect": parsed.get("resource_effect"),
        "resource_pix": parsed.get("resource_pix"),
        "resource_team": (
            parsed.get("resource_team").strip() or None
            if isinstance(parsed.get("resource_team"), str)
            else parsed.get("resource_team")
        ),
        "customization": parsed.get("customization"),
        "content_variant": content_variant,
        "web_source": parsed.get("web_source"),
        "video_encode": parsed.get("video_encode"),
        "video_bit": parsed.get("video_bit"),
        "audio_encode": parsed.get("audio_encode"),
        "apply_words": parsed.get("apply_words") or [],
        "tmdbid": parsed.get("tmdbid"),
        "doubanid": parsed.get("doubanid"),
        "media_source": parsed.get("media_source"),
        "media_id": parsed.get("media_id"),
        "episode_group": parsed.get("episode_group"),
        "fps": parsed.get("fps"),
    }
    for key, value in fields.items():
        setattr(meta, key, value)
    # 显式 [bangumi=...] / [anilist=...] 标签同步回填强类型 ID 字段，保证与 Python 路径一致
    bangumiid = parsed.get("bangumiid")
    if bangumiid is None and meta.media_source == "bangumi":
        bangumiid = meta.media_id
    if bangumiid is not None and str(bangumiid).isdigit():
        meta.bangumiid = int(bangumiid)
    anilistid = parsed.get("anilistid")
    if anilistid is None and meta.media_source == "anilist":
        anilistid = meta.media_id
    if anilistid is not None and str(anilistid).isdigit():
        meta.anilistid = int(anilistid)
    # Rust 扩展仍统一输出 @，只用其已识别成员重新定位原始分隔符。
    prepared_title = meta.org_string or meta.title
    if meta.resource_team and "&" in prepared_title:
        members = {group.strip().casefold() for group in re.split(r"[@&]", meta.resource_team) if group.strip()}
        groups = "|".join(re.escape(group) for group in members)
        original_group = ReleaseGroupsMatcher().match(prepared_title, groups=groups)
        original_members = {group.strip().casefold() for group in re.split(r"[@&]", original_group)}
        if members.issubset(original_members):
            meta.resource_team = original_group
    # 统一资源类型写法,Rust 大写形式与 Python/动漫回退保持一致
    if meta.resource_type and meta.resource_type.upper() == "WEBRIP":
        meta.resource_type = "WebRip"
    if parsed.get("kind") == "anime":
        if not meta.resource_type:
            meta.resource_type = extract_anime_resource_type(prepared_title)
        if meta.resource_team and is_invalid_anime_release_group(meta.resource_team):
            if not ReleaseGroupsMatcher().match(f"[{meta.resource_team}]"):
                meta.resource_team = None
    if parsed.get("kind") == "anime" and not parsed.get("anime_names_resolved"):
        alias_cn_name, alias_en_name = extract_multilingual_anime_names(meta.org_string or meta.title)
        if alias_cn_name and alias_en_name:
            meta.cn_name = alias_cn_name
            meta.en_name = alias_en_name
            meta.original_name = MetaAnime(meta.title).name if meta.apply_words else meta.name
        if not meta.video_encode:
            meta.video_encode = extract_anime_video_encode(meta.org_string or meta.title)
        if not meta.cn_name:
            origin_title = (anitopy.parse(meta.org_string or meta.title or "") or {}).get("anime_title")
            meta.cn_name = extract_anime_cn_name(origin_title, meta.en_name)
    if parsed.get("kind") == "anime" and meta.begin_episode is None and has_versioned_anime_episode(prepared_title):
        versioned_info = anitopy.parse(normalize_versioned_anime_episode(prepared_title)) or {}
        episode_number = versioned_info.get("episode_number")
        if isinstance(episode_number, list):
            begin_episode = episode_number[0] if episode_number else None
            end_episode = episode_number[-1] if len(episode_number) > 1 else None
        else:
            begin_episode = episode_number
            end_episode = None
        if begin_episode and str(begin_episode).isdigit():
            meta.begin_episode = int(begin_episode)
            if end_episode and str(end_episode).isdigit() and int(end_episode) != meta.begin_episode:
                meta.end_episode = int(end_episode)
                meta.total_episode = (meta.end_episode - meta.begin_episode) + 1
            else:
                meta.total_episode = 1
            meta.type = MediaType.TV
    # 年份被误判为集数(如 "标题 2026 [02]")时结果不可信,回退 Python 解析
    if any(isinstance(ep, int) and 1900 <= ep <= 2099
           for ep in (meta.begin_episode, meta.end_episode)):
        return None
    _reconcile_rust_edge_cases(meta, parsed)
    return meta


def _reconcile_rust_subtitle_season_episode(
    meta: MetaBase,
    title: str,
    subtitle: str,
    rust_options: Optional[dict],
) -> None:
    """
    在 Rust 快路径上同步日番「第N期」季号与方括号集数区间规则，保留主标题自身季集优先级。
    """
    title_only = rust_accel.parse_metainfo(title, None, rust_options)
    if not isinstance(title_only, dict):
        return
    probe = MetaBase(title)
    probe.begin_season = title_only.get("begin_season")
    probe.end_season = title_only.get("end_season")
    probe.total_season = title_only.get("total_season") or 0
    probe.begin_episode = title_only.get("begin_episode")
    probe.end_episode = title_only.get("end_episode")
    probe.total_episode = title_only.get("total_episode") or 0
    if title_only.get("type") == MediaType.TV.value:
        probe.type = MediaType.TV
    probe.init_description(subtitle)

    meta.begin_season = probe.begin_season
    meta.end_season = probe.end_season
    meta.total_season = probe.total_season
    meta.begin_episode = probe.begin_episode
    meta.end_episode = probe.end_episode
    meta.total_episode = probe.total_episode
    if probe.type == MediaType.TV and meta.type != MediaType.COLLECTION:
        meta.type = MediaType.TV

def _rust_offset_diverges_from_python(
    title: str,
    subtitle: Optional[str],
    custom_words: Optional[List[str]],
    rust_raw: Optional[dict],
    rust_meta: Optional[MetaBase],
) -> bool:
    """
    校验含集数偏移词时 Rust 预处理结果是否与安全 Python 偏移规则漂移。

    旧版预编译 Rust 扩展在跨区间偏移（破坏年份/分辨率）、负集号（产出 E-11）、
    副标题跨字段偏移及多集空格连写（S01E01 E10）上存在漂移；仅当检测到漂移时
    才回退 Python，正常单集正向偏移保持直接复用 Rust 解析结果。
    """
    if not rust_raw or not rust_meta:
        return False
    effective_words = _rust_parse_options(custom_words).get("custom_words")
    if not _has_episode_offset_word(effective_words):
        return False
    expected_title, expected_subtitle, _ = WordsMatcher().prepare_with_subtitle(
        title, subtitle=subtitle, custom_words=custom_words
    )
    rust_org = (rust_raw.get("org_string") or "").strip()
    if rust_org != expected_title.strip():
        return True
    rust_subtitle = (rust_raw.get("subtitle") or "").strip()
    if (expected_subtitle or "").strip() != rust_subtitle:
        return True
    # 偏移后出现多个独立 Exx（如 S01E02 E11）但 Rust 仅解析出单集时回退 Python
    if (
        rust_meta.begin_episode is not None
        and rust_meta.end_episode is None
        and len(re.findall(r"(?i)(?<![A-Za-z0-9])(?:S\d{1,2})?EP?\d{1,4}(?![A-Za-z0-9])", expected_title)) >= 2
    ):
        return True
    return False


@lru_cache(maxsize=1)
def _rust_supports_standalone_douban_id() -> bool:
    """探测当前已加载的 Rust 扩展是否支持独立 [doubanid=...] 方括号标签。"""
    probe = rust_accel.find_metainfo("Probe [doubanid=12345]")
    return bool(probe and (probe.get("metainfo") or {}).get("doubanid") == "12345")


def _attach_path_release_group_source(path: Path, meta: MetaBase) -> None:
    """
    若路径识别出的制作组来自父目录/祖父目录（如父目录含 AnimeF@ADWeb 而文件为 01.mkv），
    记录对应目录名供模板上下文还原完整「压制者@官组」或联合组分隔符。
    """
    if not meta.resource_team or getattr(meta, "_release_group_source", None):
        return
    if ReleaseGroupsMatcher.original_joint_group(path.name, meta.resource_team) or ReleaseGroupsMatcher.original_at_group(
        path.name, meta.resource_team
    ):
        return
    for candidate in (path.parent.name if path.parent else "", path.parent.parent.name if path.parent and path.parent.parent else ""):
        if not candidate:
            continue
        if ReleaseGroupsMatcher.original_joint_group(candidate, meta.resource_team) or ReleaseGroupsMatcher.original_at_group(
            candidate, meta.resource_team
        ):
            meta._release_group_source = candidate
            return


def _reconcile_path_edge_cases(
    path: Path,
    meta: MetaBase,
    custom_words: Optional[List[str]] = None,
) -> MetaBase:
    """
    对路径识别结果执行边界纠偏（兼顾旧版 Rust 扩展）：
    1. Specials / SPs / Season 0 目录识别为 begin_season=0 且不覆写祖父目录片名；
    2. 仅含小数集（12.5.mkv）或特典标识（SP01.mkv）的文件不覆写父目录片名；
    3. 保留父目录压制者@官组上下文供模板还原；
    4. 纠正纯数字电影文件被误判为电视剧。
    """
    parent_name = path.parent.name if path.parent else ""
    root_name = path.parent.parent.name if path.parent and path.parent.parent else ""

    if is_special_season_dir(parent_name):
        if meta.begin_season is None:
            meta.begin_season = 0
            meta.total_season = 1
            meta.type = MediaType.TV
        if meta.name and meta.name.casefold() == parent_name.strip().casefold() and root_name:
            clear_parsed_title_for_parent_merge(meta)
            root_meta = MetaInfo(title=root_name, custom_words=custom_words)
            meta.merge(root_meta)

    if is_decimal_or_special_file_stem(path.stem) and parent_name:
        normalized_stem = re.sub(r"[\s._-]+", " ", path.stem.strip()).casefold()
        if meta.name and meta.name.casefold() == normalized_stem:
            clear_parsed_title_for_parent_merge(meta)
            dir_meta = MetaInfo(title=parent_name, custom_words=custom_words)
            meta.merge(dir_meta)
            if not meta.name and root_name:
                root_meta = MetaInfo(title=root_name, custom_words=custom_words)
                meta.merge(root_meta)

    _attach_path_release_group_source(path, meta)
    return _reconcile_numeric_movie_file_path(path, meta, custom_words=custom_words)


def _requires_python_metainfo(
    title: str,
    custom_words: Optional[List[str]] = None,
) -> bool:
    """
    判断标题或临时识别词是否需要使用 Python 解析器。

    旧版 Rust 可能把动漫集数修正版误判为普通影视；仅在扩展声明
    支持后启用其修订版快路径。#10 集号与旧版不支持的独立豆瓣方括号标签使用 Python 兜底。

    :param title: 原始标题
    :param custom_words: 临时识别词
    :return: 是否必须使用 Python 解析器
    """
    candidates = [title or "", *(custom_words or [])]
    if has_hash_episode(title):
        return True
    if has_versioned_anime_episode(title) and not rust_accel.supports_anime_episode_revision():
        return True
    if any(_STANDALONE_DOUBAN_ID_TAG_RE.search(candidate) for candidate in candidates):
        if not _rust_supports_standalone_douban_id():
            return True
    contains_extended_id = any(
        _EXTENDED_MEDIA_ID_TAG_RE.search(candidate) for candidate in candidates
    )
    return contains_extended_id and not rust_accel.supports_extended_media_ids()


def MetaInfo(title: str, subtitle: Optional[str] = None, custom_words: List[str] = None) -> MetaBase:
    """
    根据标题和副标题识别元数据
    :param title: 标题、种子名、文件名
    :param subtitle: 副标题、描述
    :param custom_words: 自定义识别词列表
    :return: MetaAnime、MetaVideo
    """
    rust_meta = None
    rust_raw = None
    rust_options = None
    subtitle_for_rust = subtitle
    subtitle_apply_words: List[str] = []
    rust_handles_subtitle_words = False
    if not _requires_python_metainfo(title, custom_words):
        rust_handles_subtitle_words = _rust_handles_subtitle_words()
        # revision >= 6 的 Rust 扩展已在内部单次应用副标题替换/屏蔽词，直接透传原始 subtitle 防止非幂等规则双跑；
        # 仅在旧版 Rust (< 6) 下保留 Python 侧预跑非偏移替换/屏蔽词。
        if not rust_handles_subtitle_words:
            subtitle_for_rust, subtitle_apply_words = _apply_words_to_subtitle(subtitle, custom_words)
        rust_options = _rust_parse_options(custom_words)
        rust_raw = rust_accel.parse_metainfo(title, subtitle_for_rust, rust_options)
        rust_meta = _meta_from_rust(rust_raw, fallback_subtitle=subtitle_for_rust)
        if _rust_offset_diverges_from_python(
            title=title,
            subtitle=subtitle,
            custom_words=custom_words,
            rust_raw=rust_raw,
            rust_meta=rust_meta,
        ):
            rust_meta = None
    if rust_meta:
        effective_subtitle = (
            rust_raw.get("subtitle")
            if rust_handles_subtitle_words and isinstance(rust_raw, dict) and "subtitle" in rust_raw
            else (rust_meta.subtitle or subtitle_for_rust)
        )
        if effective_subtitle and needs_subtitle_season_episode_reconcile(effective_subtitle):
            _reconcile_rust_subtitle_season_episode(
                rust_meta,
                title=title,
                subtitle=effective_subtitle,
                rust_options=rust_options,
            )
        if subtitle_apply_words:
            rust_meta.apply_words = _merge_apply_words(rust_meta.apply_words, subtitle_apply_words)
        return rust_meta
    meta = _build_meta_info(title=title, subtitle=subtitle, custom_words=custom_words)
    if meta.apply_words:
        original_meta = _build_meta_info(
            title=title,
            subtitle=subtitle,
            apply_custom_words=False,
        )
        meta.original_name = original_meta.name or meta.name
    else:
        meta.original_name = meta.name
    return meta


def MetaInfoPath(path: Path, custom_words: List[str] = None) -> MetaBase:
    """
    根据路径识别元数据
    :param path: 路径
    :param custom_words: 自定义识别词列表
    """
    path_context = " ".join(
        [path.name, path.parent.name, path.parent.parent.name]
    )
    rust_meta = None
    if not _requires_python_metainfo(path_context, custom_words):
        rust_options = _rust_parse_options(custom_words)
        rust_raw = rust_accel.parse_metainfo_path(str(path), rust_options)
        rust_meta = _meta_from_rust(
            rust_raw,
            path_fallback_candidates=(path.stem, path.parent.name, path.parent.parent.name),
        )
        if _rust_offset_diverges_from_python(
            title=path.name,
            subtitle=None,
            custom_words=custom_words,
            rust_raw=rust_raw,
            rust_meta=rust_meta,
        ):
            rust_meta = None
    if rust_meta:
        return _reconcile_path_edge_cases(path, rust_meta, custom_words=custom_words)
    # 文件元数据，不包含后缀
    file_meta = MetaInfo(title=path.name, custom_words=custom_words)
    is_special_or_decimal_file = is_decimal_or_special_file_stem(path.stem)
    if should_use_parent_title_for_file_stem(path.stem, path.parent.name, file_meta):
        clear_parsed_title_for_parent_merge(file_meta)
    # 上级目录元数据：标准 Specials/SPs/Season 0 目录直接视为第 0 季且不覆写剧名
    if is_special_season_dir(path.parent.name):
        dir_meta = MetaBase(path.parent.name)
        dir_meta.type = MediaType.TV
        dir_meta.begin_season = 0
        dir_meta.total_season = 1
    else:
        dir_meta = MetaInfo(title=path.parent.name, custom_words=custom_words)
    if file_meta.type == MediaType.TV or dir_meta.type != MediaType.TV or is_special_or_decimal_file:
        # 合并元数据
        file_meta.merge(dir_meta)
    # 上上级目录元数据
    root_meta = MetaInfo(title=path.parent.parent.name, custom_words=custom_words)
    if file_meta.type == MediaType.TV or root_meta.type != MediaType.TV or is_special_or_decimal_file:
        # 合并元数据
        file_meta.merge(root_meta)
    return _reconcile_path_edge_cases(path, file_meta, custom_words=custom_words)


def is_anime(name: str) -> bool:
    """
    判断是否为动漫
    :param name: 名称
    :return: 是否动漫
    """
    if not name:
        return False
    # 显式标准 SxxExx 且无行首动漫方括号发布组（如 `声生不息 - S06E01 - [2160p] [100]...`、`现在就出发.S04E01.V2...`）
    # 优先走 MetaVideo，防止误走 MetaAnime 丢失 year / web_source / audio_encode。
    if _EXPLICIT_VIDEO_SE_RE.search(name) and not _LEADING_ANIME_BRACKET_RE.match(name):
        return False
    # 集数后的 v2/v3 是动漫发布常见的修正版写法，例如 [01v2]、[字幕组] 剧名 S03E01 [V3]。
    # 必须在普通影视 S03 判断之前识别，否则会被错误分流到 MetaVideo。
    if has_versioned_anime_episode(name):
        return True
    if _ANIME_BRACKET_RE.search(name) \
            or _ANIME_STANDALONE_EPISODE_BRACKET_RE.search(name):
        return True
    if _ANIME_DASH_EPISODE_RE.search(name):
        return True
    if _VIDEO_SEASON_EPISODE_RE.search(name):
        return False
    if _ANIME_SQUARE_BRACKET_RE.search(name):
        return True
    return False


def find_metainfo(title: str) -> Tuple[str, dict]:
    """
    从标题中提取媒体信息
    """
    rust_result = None
    if not _requires_python_metainfo(title):
        rust_result = rust_accel.find_metainfo(title)
    if rust_result:
        return rust_result["title"], rust_result["metainfo"]
    return _find_metainfo_python(title)

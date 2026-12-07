import re
import traceback
from typing import Optional

import anitopy
from app.core.meta.customization import CustomizationMatcher
from app.core.meta.metabase import MetaBase, title_case_en_name
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.meta.variant import ContentVariantMatcher, match_subtitle_safe
from app.log import logger
from app.utils.string import StringUtils
from app.utils.zhconv import convert as zhconv_convert
from app.schemas.types import MediaType


BRACKET_TITLE_RE = re.compile(r'\[(.+?)]')
ANIME_ALIAS_SPLIT_RE = re.compile(r'\s*/\s*(?![^\[\]【】]*[\]】])')
LATIN_LETTER_RE = re.compile(r'[A-Za-z]')
RESOURCE_PIX_X_RE = re.compile(r'x', re.IGNORECASE)
RESOURCE_PIX_SPLIT_RE = re.compile(r'[Xx]')
ANIME_MARK_RE = re.compile(r"新番|月?番|[日美国][漫剧]")
ANIME_PREFIX_RE = re.compile(r".*番.|.*[日美国][漫剧].")
CATEGORY_TAG_RE = re.compile(
    r"[动漫画纪录片电影视连续剧集日美韩中港台海外亚洲华语大陆综艺原盘高清]{2,}|"
    r"(?<![A-Za-z0-9])(?:TV|Animations?|Movies?|Documentar(?:y|ies)?|Anime)(?![A-Za-z0-9])",
    re.IGNORECASE,
)
LEADING_BRACKET_BLOCK_RE = re.compile(r"^[^]]*]")
LEADING_ANIME_BRACKET_RE = re.compile(r"^[\[【][^\]】]+[\]】]")
FILE_SIZE_RE = re.compile(r'[0-9.]+\s*[MGT]i?B(?![A-Z]+)', re.IGNORECASE)
TV_EPISODE_BRACKET_RE = re.compile(r"\[TV\s+(\d{1,4})", re.IGNORECASE)
FOUR_K_BRACKET_RE = re.compile(r'\[4k]', re.IGNORECASE)
NUMERIC_BRACKET_RE = re.compile(r"\[\d+", re.IGNORECASE)
ANIME_RESOURCE_TYPE_RE = re.compile(
    r"(?<![A-Za-z0-9])(?P<type>WEB[\s._-]?DL|WEB[\s._-]?RIP|BD[\s._-]?RIP)(?![A-Za-z0-9])",
    re.IGNORECASE,
)
ANIME_WEBRIP_RE = re.compile(
    r"(?<![A-Za-z0-9])WEBRIP(?![A-Za-z0-9])",
    re.IGNORECASE,
)
ANIME_INVALID_TEAM_TECH_TOKEN_RE = re.compile(
    r"^(?:"
    r"WEB[\s._-]?DL|WEB[\s._-]?RIP|WEB|BD[\s._-]?RIP|BDRemux|Blu[\s._-]?Ray|BD|"
    r"DVD|DVDRip|HDTV|UHDTV|HDRip|REMUX|UHD|SDTV|TVRip|RAWS?|"
    r"\d{3,4}[pi]|[248]K|\d{3,4}x\d{3,4}|FHD|QHD|"
    r"H\.?26[45]|x\.?26[45]|HEVC|AVC|AV1|VP9|VC-?1|MPEG-?[24]?|Xvid|DivX|"
    r"\d{1,2}[\s._-]*bits?|Hi10P?|Ma10p|\d{2,3}fps|VFR|CFR|"
    r"HDR\d*|HDR10\+|HDR10P|HDR10Plus|HDRVivid|Dolby|Dolby[\s._-]?Vision|DoVi|DV|HLG|SDR|3D|HQ|"
    r"AAC\d*|FLAC|AC3|EAC3|DDP\d*|DD\+\d*|DD\d*|DTS|DTS-?HD|MA|HR|TrueHD|Atmos|LPCM|OPUS|Vorbis|MP3|ALAC|"
    r"\d\.\d|\dAudios?|MP4|MKV|AVI|TS|ASS(?:x\d+)?|SRT|PGS|SUP|SUB|SSA|VTT|"
    r"REPACK|PROPER|RERIP|UNCUT|EXTENDED|INTERNAL|COMPLETE|BATCH|COLLECTION|"
    r"S\d{1,3}(?:E\d{1,4})?|EP?\d{1,4}|OVA|OAD|SP|NCOP\d*|NCED\d*|PV\d*|CM\d*|v\d{1,2}|FIN|END|"
    r"CHS|CHT|SC|TC|GB|BIG5|JPSC|JPTC|JP|JPN|EN|ENG|CN|ZH|UTF8|TV|TV\s+Series|Anime|Movie|Animations?|"
    r"(?=[0-9A-Fa-f]{8}$)(?=.*[0-9])(?=.*[A-Fa-f])[0-9A-Fa-f]{8}"
    r")$",
    re.IGNORECASE,
)
ANIME_INVALID_TEAM_CN_RE = re.compile(
    r"^[★☆\s]*(?:"
    r"(?:\d{2,4}年)?(?:\d{1,2}月|月)?新?番|"
    r"(?:\d{2,4}年)?(?:国创|国漫|日漫|美漫|日剧|美剧|韩剧|国剧|港剧|台剧|动画片?|动漫|番剧|综艺|纪录片)(?:连载|合集|全集|完结)?|"
    r"(?:国创|国漫|日漫|美漫|动画|动漫|新番)?(?:连载中?|更新中?|已?完结|剧场版|特别篇|总集篇|番外|特典|合集|全集|全\d+[集话期])|"
    r"(?:简繁|简体|繁体|简中|繁中|简日|繁日|中日|中英|双语|多语|中文|国语|粤语|日语|国粤|国英|国配|官译|特效|"
    r"内封|内嵌|外挂|字幕|中字|无字|生肉|熟肉|简|繁){2,}|"
    r"招募.*"
    r")[★☆\s]*$"
)
ANIME_VIDEO_ENCODE_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:HEVC|H\.?26[45]|X\.?26[45]|AVC|AV1|VP9|VC-?1|MPEG-?2|XVID|DIVX)(?![A-Za-z0-9])",
    re.IGNORECASE,
)
MIXED_CHINESE_TOKEN_RE = re.compile(r'[\d|#:：\-()（）\u4e00-\u9fff]')
_PURE_CHINESE_TITLE_RE = re.compile(r'^[\u4e00-\u9fff\s：:！!？?·・《》「」]+$')
VERSIONED_ANIME_EPISODE_RE = re.compile(
    r"(?P<episode>"
    r"(?<![A-Za-z0-9])(?:S\d{1,3}E\d{1,4}|EP?\d{1,4})|"
    r"(?:(?<=^)|(?<=[\[【._-])|(?<=\s-\s))\d{1,3}"
    r")(?P<close>[\]】]?)"
    r"(?:\s*[._-]?\s*v\d{1,3}|\s*[\[【]v\d{1,3}[\]】])"
    r"(?![A-Za-z0-9])",
    re.IGNORECASE,
)


def has_versioned_anime_episode(title: str) -> bool:
    """标题是否包含与动漫集数绑定的 vN 发布修订标记。"""
    return bool(title and VERSIONED_ANIME_EPISODE_RE.search(title))


def normalize_versioned_anime_episode(title: str) -> str:
    """移除集数后的发布修订标记，保留季集编号供 anitopy 解析。"""
    if not title:
        return title

    def replace(match: re.Match) -> str:
        episode = match.group("episode")
        close = match.group("close")
        if match.start() == 0 and episode.isdigit() and not close:
            return f"E{episode}"
        if not close and match.end() < len(title) and title[match.end()] in "[【(（":
            return f"{episode} "
        return f"{episode}{close}"
    return VERSIONED_ANIME_EPISODE_RE.sub(replace, title)


def _normalize_anime_resource_type(value: Optional[str]) -> Optional[str]:
    """将动漫片源词归一化为统一资源类型写法。"""
    if not value:
        return None
    compact = re.sub(r"[\s._-]", "", str(value)).upper()
    if compact == "WEBDL":
        return "WEB-DL"
    if compact == "WEBRIP":
        return "WebRip"
    if compact == "BDRIP":
        return "BDRIP"
    return None


def extract_anime_resource_type(title: str, parsed_source=None):
    """从 anitopy 结果或原始动漫标题提取 WEB-DL / WebRip / BDRIP 资源类型。"""
    source = parsed_source
    if isinstance(source, list):
        source = source[0] if source else None
    normalized_source = _normalize_anime_resource_type(source)
    if normalized_source:
        return normalized_source
    if not title:
        return None
    match = ANIME_RESOURCE_TYPE_RE.search(title)
    return _normalize_anime_resource_type(match.group("type")) if match else None


def is_invalid_anime_release_group(candidate: Optional[str]) -> bool:
    """
    判断 anitopy 兜底提取的 release_group 是否实为技术、分类、状态或字幕标签。
    """
    if not candidate:
        return True
    text = str(candidate).strip()
    if not text or text.isdigit():
        return True
    simplified = zhconv_convert(text, "zh-hans").strip()
    if ANIME_INVALID_TEAM_CN_RE.fullmatch(simplified):
        return True
    if ANIME_INVALID_TEAM_TECH_TOKEN_RE.fullmatch(text):
        return True
    # 检查以空白/连接符组合的多段纯技术或字幕标签（如 "CHS&CHT"、"WEB-DL 1080p"、"1080p HEVC"）
    parts = [part for part in re.split(r"[\s/&+_]+", simplified) if part]
    if parts and all(
        part.isdigit()
        or ANIME_INVALID_TEAM_TECH_TOKEN_RE.fullmatch(part)
        or ANIME_INVALID_TEAM_CN_RE.fullmatch(part)
        for part in parts
    ):
        return True
    return False


def _normalize_anime_video_encode(token: str) -> str:
    """将动漫标题中的视频编码统一为 MetaVideo 使用的规范写法。"""
    cleaned = re.sub(r"[.\-]", "", token).upper()
    return cleaned.lower() if re.fullmatch(r"X26[45]", cleaned) else cleaned


def extract_anime_video_encode(title: str):
    """从原始动漫标题提取视频编码，弥补 anitopy 无法识别 HEVC-10bit 等组合令牌的问题。"""
    if not title:
        return None
    match = ANIME_VIDEO_ENCODE_RE.search(title)
    return _normalize_anime_video_encode(match.group(0)) if match else None



ANIME_CN_NAME_NOISE_RE = re.compile(r"^第[一二三四五六七八九十两兩〇\d]*[季集话話期]$")
# 句首小数片名（如 "2.5 Dimensional Seduction - 01"）或后接另一真实集号的句首数字片名（如 "86 - Eighty Six - 01"）
_LEADING_DECIMAL_TITLE_RE = re.compile(
    r"^(?P<prefix>(?:[\[【][^\]】]+[\]】]\s*)*)(?P<num>\d+\.\d+)(?=\s+[A-Za-z\u4e00-\u9fff]|[\u4e00-\u9fff])"
)
_LEADING_DASH_NUM_TITLE_RE = re.compile(
    r"^(?P<prefix>(?:[\[【][^\]】]+[\]】]\s*)*)(?P<num>\d{1,3})"
    r"(?=\s+-\s+.+?(?:\s+-\s+\d{1,4}|[\[【]\d{1,4}(?:-\d{1,4})?[\]】]))"
)
_TITLE_NUM_PLACEHOLDER = "Mpnumtitletoken"
_TITLE_NUM_PLACEHOLDER_RE = re.compile(_TITLE_NUM_PLACEHOLDER, re.IGNORECASE)
_ANIME_TRAILING_EXTRA_RE = re.compile(
    r"(?i)(?:\s*-\s*(?:SP|OVA|OAD|OAV|NCOP|NCED)\d*|\s+(?:SP\d+|OVA\d*|OAD\d*|OAV\d*|NCOP\d+|NCED\d+))$"
)
_BRACKET_EPISODE_ONLY_RE = re.compile(r"^\d{1,4}(?:\s*[-~～–—]\s*\d{1,4})?(?:v\d+)?$", re.IGNORECASE)


def _protect_leading_numeric_anime_title(title: str) -> tuple[str, Optional[str]]:
    """
    保护句首小数片名（如 2.5 Dimensional Seduction）或带横杠的纯数字片名（如 86 - Eighty Six），
    避免 anitopy 将句首数字误识别为集号而摧毁片名。
    """
    if not title:
        return title, None
    for pattern in (_LEADING_DECIMAL_TITLE_RE, _LEADING_DASH_NUM_TITLE_RE):
        match = pattern.match(title)
        if match:
            num_token = match.group("num")
            protected = f"{match.group('prefix')}{_TITLE_NUM_PLACEHOLDER}{title[match.end():]}"
            return protected, num_token
    return title, None


def _restore_leading_numeric_token(value: Optional[str], num_token: Optional[str]) -> Optional[str]:
    """还原临时替换的句首数字/小数片名占位符。"""
    if not value or not num_token:
        return value
    return _TITLE_NUM_PLACEHOLDER_RE.sub(num_token, value)


def _is_valid_anime_title_candidate(
    candidate: Optional[str],
    no_words: list[str],
    release_groups: set[str],
) -> bool:
    """判断候选动漫片名是否有效（排除空值、技术/字幕/分类标签与已识别字幕组）。"""
    if not candidate:
        return False
    text = candidate.strip()
    if not text or text in no_words or text.isdigit():
        return False
    if text.casefold() in release_groups:
        return False
    if _BRACKET_EPISODE_ONLY_RE.fullmatch(text):
        return False
    if is_invalid_anime_release_group(text):
        return False
    if CATEGORY_TAG_RE.fullmatch(zhconv_convert(text, "zh-hans")):
        return False
    return True


def _pick_bracket_anime_title(
    title: str,
    no_words: list[str],
    release_groups: set[str],
) -> Optional[str]:
    """从方括号中兜底提取有效片名，严格跳过已识别字幕组、集数与技术/分类标签。"""
    matcher = ReleaseGroupsMatcher()
    for match in BRACKET_TITLE_RE.finditer(title):
        candidate = (match.group(1) or "").strip()
        if not _is_valid_anime_title_candidate(candidate, no_words, release_groups):
            continue
        matched_rg = matcher.match(f"[{candidate}]")
        if matched_rg and matched_rg.casefold() == candidate.casefold():
            continue
        return candidate
    return None


def extract_multilingual_anime_names(title: str) -> tuple[Optional[str], Optional[str]]:
    """分别解析中日英别名，避免重复季号将后续英文名吞入集标题。"""
    if not title or title.count('/') < 2 or not StringUtils.is_japanese(title):
        return None, None
    aliases = ANIME_ALIAS_SPLIT_RE.split(title)
    if len(aliases) < 3:
        return None, None

    cn_name = en_name = None
    for alias in aliases:
        name = (anitopy.parse(alias) or {}).get("anime_title")
        if not name or StringUtils.is_japanese(name) or StringUtils.is_korean(name):
            continue
        _, name, _, _, _, _ = StringUtils.get_keyword(name)
        if not name:
            continue
        if StringUtils.is_chinese(name):
            if not LATIN_LETTER_RE.search(name) and not cn_name:
                cn_name = name.strip()
        elif LATIN_LETTER_RE.search(name) and not en_name:
            en_name = title_case_en_name(name.strip())
    # 只覆盖能完整确认中英文名的多语言标题，字幕标签中的斜杠不参与别名拆分。
    return (cn_name, en_name) if cn_name and en_name else (None, None)


def extract_anime_cn_name(anime_title: str, current_name: str = None):
    """从多别名动漫标题(如 "中文名 English / Romaji")的前置别名中提取中文名。"""
    if not anime_title or anime_title == current_name:
        return None
    for alias in anime_title.split("/"):
        for word in alias.split():
            cleaned = word.strip("[]【】()（）")
            if len(cleaned) >= 2 and StringUtils.is_all_chinese(cleaned) \
                    and not ANIME_CN_NAME_NOISE_RE.match(cleaned) \
                    and not CATEGORY_TAG_RE.fullmatch(cleaned):
                return cleaned
    return None

class MetaAnime(MetaBase):
    """
    识别动漫
    """
    _anime_no_words = ['CHS&CHT', 'MP4', 'GB MP4', 'WEB-DL']
    _name_nostring_re = r"S\d{2}\s*-\s*S\d{2}|S\d{2}|\s+S\d{1,2}|EP?\d{2,4}\s*-\s*EP?\d{2,4}|EP?\d{2,4}|\s+EP?\d{1,4}|\s+GB"
    _fps_re = r"(\d{2,3})(?=FPS)"
    _name_nostring_pattern = re.compile(_name_nostring_re, re.IGNORECASE)
    _fps_pattern = re.compile(r"(%s)" % _fps_re, re.IGNORECASE)

    @staticmethod
    def _parse_season_number(value):
        """解析第三方动漫季号，仅接受整数或纯数字字符串并保留数值 0。"""
        if value is None:
            return None
        text = str(value).strip()
        return int(text) if text.isdigit() else None

    def __init__(self, title: str, subtitle: str = None, isfile: bool = False):
        super().__init__(title, subtitle, isfile)
        if not title:
            return
        # 调用第三方模块识别动漫
        try:
            original_title = title
            protected_origin_title, leading_num_token = _protect_leading_numeric_anime_title(title)
            normalized_title = normalize_versioned_anime_episode(protected_origin_title)
            # 字幕组信息会被预处理掉
            anitopy_info_origin = anitopy.parse(protected_origin_title)
            title = self.__prepare_title(protected_origin_title)
            anitopy_info = anitopy.parse(title)
            # 中文正文与 SxxExx 混排时，既有标题清理可能误删季集字符；仅在
            # 预处理结果未识别出集号时，以只移除 vN 的原始标题做保守回退。
            if has_versioned_anime_episode(original_title) \
                    and not (anitopy_info or {}).get("episode_number"):
                normalized_info = anitopy.parse(normalized_title)
                if normalized_info and normalized_info.get("episode_number"):
                    anitopy_info = normalized_info
                    title = normalized_title
            if anitopy_info:
                # 预识别字幕组集合，用于短片名兜底时避免首括号字幕组劫持片名
                known_release_groups: set[str] = set()
                origin_rg = (anitopy_info_origin or {}).get("release_group")
                if isinstance(origin_rg, list):
                    for item in origin_rg:
                        if item:
                            known_release_groups.add(str(item).strip().casefold())
                elif origin_rg:
                    known_release_groups.add(str(origin_rg).strip().casefold())
                pre_matched_team = ReleaseGroupsMatcher().match(title=original_title)
                if pre_matched_team:
                    for part in re.split(r"[@&]", pre_matched_team):
                        if part.strip():
                            known_release_groups.add(part.strip().casefold())

                # 名称：合法短片名（如 Fate/Lain/Baki/Nana/Show）不得被首括号字幕组或 [1080p] 覆写
                name = anitopy_info.get("anime_title")
                valid_fallback_name = (
                    name
                    if _is_valid_anime_title_candidate(name, self._anime_no_words, known_release_groups)
                    else None
                )
                if not valid_fallback_name:
                    retry_info = anitopy.parse("[ANIME]" + title)
                    if retry_info:
                        retry_name = retry_info.get("anime_title")
                        if _is_valid_anime_title_candidate(
                            retry_name, self._anime_no_words, known_release_groups
                        ):
                            anitopy_info = retry_info
                            name = retry_name
                            valid_fallback_name = retry_name
                if not valid_fallback_name:
                    bracket_name = _pick_bracket_anime_title(
                        title, self._anime_no_words, known_release_groups
                    )
                    if bracket_name:
                        name = bracket_name
                else:
                    name = valid_fallback_name
                # 修复 anitopy 将紧贴在片名后、方括号集号前的片名数字（如 Mob Psycho 100 [01]）误归为 episode_number_alt
                alt_ep = anitopy_info.get("episode_number_alt")
                main_ep = anitopy_info.get("episode_number")
                if isinstance(alt_ep, list):
                    alt_ep = alt_ep[0] if alt_ep else None
                if isinstance(main_ep, list):
                    main_ep = main_ep[0] if main_ep else None
                if (
                    name
                    and alt_ep
                    and main_ep
                    and str(alt_ep).isdigit()
                    and not str(alt_ep).startswith("0")
                    and len(str(alt_ep)) <= 3
                    and re.search(
                        rf"{re.escape(name.strip())}\s+{re.escape(str(alt_ep))}\s*[\[【]\s*{re.escape(str(main_ep))}(?:[-~]\d+)?(?:v\d+)?\s*[\]】]",
                        original_title,
                        re.IGNORECASE,
                    )
                ):
                    name = f"{name.strip()} {alt_ep}"
                # 拆份中英文名称
                if name:
                    _split_flag = True
                    # 按/拆分中英文
                    if name.find("/") != -1:
                        names = name.split("/")
                        if StringUtils.is_chinese(names[0]):
                            self.cn_name = names[0]
                            if len(names) > 1:
                                self.en_name = names[1]
                            _split_flag = False
                        elif StringUtils.is_chinese(names[-1]):
                            self.cn_name = names[-1]
                            if len(names) > 1:
                                self.en_name = names[0]
                            _split_flag = False
                        else:
                            name = names[-1]
                    # 拆分中英文
                    if _split_flag:
                        lastword_type = ""
                        words = [word[:-1] if word.endswith(']') else word for word in name.split() if word]
                        for index, word in enumerate(words):
                            if word.isdigit():
                                # 名称末尾的 4 位裸年份归入年份,不并入名称（纯单词片名如 1917 除外）
                                if index == len(words) - 1 \
                                        and len(words) > 1 \
                                        and re.fullmatch(r"(?:19|20)\d{2}", word) \
                                        and not self.year:
                                    self.year = word
                                elif lastword_type == "cn":
                                    self.cn_name = "%s %s" % (self.cn_name or "", word)
                                elif lastword_type == "en":
                                    self.en_name = "%s %s" % (self.en_name or "", word)
                                else:
                                    # 片名首词纯数字（如 91 Days、86 - Eighty Six）按后续词语言归入片名
                                    next_non_digit = next(
                                        (w for w in words[index + 1:] if not w.isdigit() and w != "-"),
                                        None,
                                    )
                                    if next_non_digit and StringUtils.is_chinese(next_non_digit):
                                        self.cn_name = "%s %s" % (self.cn_name or "", word)
                                        lastword_type = "cn"
                                    else:
                                        self.en_name = "%s %s" % (self.en_name or "", word)
                                        lastword_type = "en"
                            elif StringUtils.is_chinese(word):
                                self.cn_name = "%s %s" % (self.cn_name or "", word)
                                lastword_type = "cn"
                            else:
                                self.en_name = "%s %s" % (self.en_name or "", word)
                                lastword_type = "en"
                alias_cn_name, alias_en_name = extract_multilingual_anime_names(original_title)
                if alias_cn_name and alias_en_name:
                    self.cn_name = alias_cn_name
                    self.en_name = alias_en_name
                # 预处理仅保留末段别名(如 "中文名 English / Romaji" 只剩 Romaji),
                # 从原始标题被丢弃的前置别名中抢救中文名
                if not self.cn_name:
                    self.cn_name = extract_anime_cn_name(
                        (anitopy_info_origin or {}).get("anime_title"), name)
                if self.cn_name:
                    _, self.cn_name, _, _, _, _ = StringUtils.get_keyword(self.cn_name)
                    if self.cn_name:
                        self.cn_name = self._name_nostring_pattern.sub('', self.cn_name)
                        self.cn_name = _ANIME_TRAILING_EXTRA_RE.sub('', self.cn_name)
                        self.cn_name = re.sub(r'\s+', ' ', self.cn_name).strip()
                        self.cn_name = _restore_leading_numeric_token(self.cn_name, leading_num_token) or None
                    else:
                        self.cn_name = None
                if self.en_name:
                    self.en_name = self._name_nostring_pattern.sub('', self.en_name)
                    self.en_name = _ANIME_TRAILING_EXTRA_RE.sub('', self.en_name)
                    self.en_name = re.sub(r'\s+', ' ', self.en_name).strip()
                    if self.en_name:
                        self.en_name = title_case_en_name(self.en_name)
                        self.en_name = _restore_leading_numeric_token(self.en_name, leading_num_token) or None
                    else:
                        self.en_name = None
                    self._name = self.en_name
                # 年份
                year = anitopy_info.get("anime_year")
                if str(year).isdigit():
                    self.year = str(year)
                # 季号
                anime_season = anitopy_info.get("anime_season")
                if isinstance(anime_season, list):
                    seasons = [
                        season for item in anime_season
                        if (season := self._parse_season_number(item)) is not None
                    ]
                    begin_season = seasons[0] if seasons else None
                    end_season = seasons[-1] if len(seasons) > 1 else None
                else:
                    begin_season = self._parse_season_number(anime_season)
                    end_season = None
                if begin_season is not None:
                    self.begin_season = begin_season
                    if end_season is not None and end_season != self.begin_season:
                        self.end_season = end_season
                        self.total_season = (self.end_season - self.begin_season) + 1
                    else:
                        self.total_season = 1
                    self.type = MediaType.TV
                # 集号
                episode_number = anitopy_info.get("episode_number")
                if isinstance(episode_number, list):
                    if len(episode_number) == 1:
                        begin_episode = episode_number[0]
                        end_episode = None
                    else:
                        begin_episode = episode_number[0]
                        end_episode = episode_number[-1]
                elif episode_number:
                    begin_episode = episode_number
                    end_episode = None
                else:
                    begin_episode = None
                    end_episode = None
                if begin_episode:
                    try:
                        self.begin_episode = int(begin_episode)
                        if end_episode and int(end_episode) != self.begin_episode:
                            self.end_episode = int(end_episode)
                            self.total_episode = (self.end_episode - self.begin_episode) + 1
                        else:
                            self.total_episode = 1
                    except Exception as err:
                        logger.debug(f"解析集数失败：{str(err)} - {traceback.format_exc()}")
                        self.begin_episode = None
                        self.end_episode = None
                    self.type = MediaType.TV
                # 类型
                if not self.type:
                    anime_type = anitopy_info.get('anime_type')
                    if isinstance(anime_type, list):
                        anime_type = anime_type[0]
                    if anime_type and anime_type.upper() == "TV":
                        self.type = MediaType.TV
                    else:
                        self.type = MediaType.MOVIE
                # 资源类型
                self.resource_type = extract_anime_resource_type(
                    original_title, anitopy_info.get("source")
                )
                # 分辨率
                self.resource_pix = anitopy_info.get("video_resolution")
                if isinstance(self.resource_pix, list):
                    self.resource_pix = self.resource_pix[0]
                if self.resource_pix:
                    if RESOURCE_PIX_X_RE.search(self.resource_pix):
                        self.resource_pix = RESOURCE_PIX_SPLIT_RE.split(self.resource_pix)[-1] + "p"
                    else:
                        self.resource_pix = self.resource_pix.lower()
                    if str(self.resource_pix).isdigit():
                        self.resource_pix = str(self.resource_pix) + "p"
                # 制作组/字幕组：首括号命中已知官组且本身为 <encoder>@<group> 形态时保留完整前缀，
                # 兜底 anitopy 结果过滤技术/分类/字幕/状态标签。
                matched_team = ReleaseGroupsMatcher().match(title=original_title)
                if matched_team:
                    leading_bracket = LEADING_ANIME_BRACKET_RE.match(original_title.strip())
                    if leading_bracket:
                        leading_at = ReleaseGroupsMatcher.original_at_group(
                            leading_bracket.group(0), matched_team
                        )
                        if leading_at:
                            matched_team = leading_at
                fallback_team = (anitopy_info_origin or {}).get("release_group")
                if isinstance(fallback_team, list):
                    fallback_team = fallback_team[0] if fallback_team else None
                if isinstance(fallback_team, str):
                    fallback_team = fallback_team.strip() or None
                if fallback_team and is_invalid_anime_release_group(fallback_team):
                    fallback_team = None
                if isinstance(matched_team, str):
                    matched_team = matched_team.strip() or None
                self.resource_team = matched_team or fallback_team or None
                # 自定义占位符
                self.customization = CustomizationMatcher().match(title=original_title) or None
                # 内容变体标识（主标题优先，未命中时再做副标题安全兜底）
                self.content_variant = (
                    ContentVariantMatcher().match(title=original_title)
                    or (match_subtitle_safe(self.subtitle, title=original_title) if self.subtitle else "")
                    or None
                )
                # 视频编码
                self.video_encode = anitopy_info.get("video_term")
                if isinstance(self.video_encode, list):
                    self.video_encode = self.video_encode[0]
                if not self.video_encode:
                    self.video_encode = extract_anime_video_encode(original_title)
                # 视频位深
                self.video_bit = self.extract_video_bit(original_title) or self.extract_video_bit(self.video_encode)
                # 音频编码
                self.audio_encode = anitopy_info.get("audio_term")
                if isinstance(self.audio_encode, list):
                    self.audio_encode = self.audio_encode[0]
                # 帧率信息
                self.__init_anime_fps(anitopy_info, original_title)
                # 解析副标题，只要季和集
                self.init_subtitle(self.org_string)
                if self.subtitle:
                    self.init_description(self.subtitle)
            if not self.type:
                self.type = MediaType.TV
        except Exception as e:
            logger.error(f"解析动漫信息失败：{str(e)} - {traceback.format_exc()}")

    def __init_anime_fps(self, anitopy_info: dict, original_title: str):
        """
        从原始标题中提取帧率信息，与MetaVideo保持完全一致的实现
        """
        re_res = self._fps_pattern.search(original_title)
        if re_res:
            fps_value = None
            if re_res.group(1):  # FPS格式
                fps_value = re_res.group(1)
                    
            if fps_value and fps_value.isdigit():
                # 只存储纯数值
                self.fps = int(fps_value)

    @staticmethod
    def __prepare_title(title: str):
        """
        对命名进行预处理
        """
        if not title:
            return title
        # 所有【】换成[]
        title = title.replace("【", "[").replace("】", "]").strip()
        # v2/v3 是发布修订标记而非集数内容；anitopy 对紧邻写法支持不一致，
        # 统一移除版本部分后再解析，原始标题仍用于字幕组等字段识别。
        title = normalize_versioned_anime_episode(title)
        # 截掉xx番剧漫
        match = ANIME_MARK_RE.search(title)
        if match and match.span()[1] < len(title) - 1:
            title = ANIME_PREFIX_RE.sub("", title)
        elif match:
            title = title[:title.rfind('[')]
        # 截掉分类：仅当标题以方括号开头时才检查首个方括号内是否为分类标签
        if title.startswith("[") and "]" in title:
            first_item = title[1:title.index("]")]
            if first_item and CATEGORY_TAG_RE.search(zhconv_convert(first_item, "zh-hans")):
                title = LEADING_BRACKET_BLOCK_RE.sub("", title).strip()
        # 去掉大小
        title = FILE_SIZE_RE.sub("", title)
        # 将TVxx改为xx
        title = TV_EPISODE_BRACKET_RE.sub(r"[\1", title)
        # 将4K转为2160p
        title = FOUR_K_BRACKET_RE.sub('2160p', title)
        # 处理/分隔的中英文标题
        names = title.split("]")
        if len(names) > 1 and title.find("- ") == -1:
            titles = []
            for name in names:
                if not name:
                    continue
                left_char = ''
                if name.startswith('['):
                    left_char = '['
                    name = name[1:]
                if name and name.find("/") != -1:
                    if name.split("/")[-1].strip():
                        titles.append("%s%s" % (left_char, name.split("/")[-1].strip()))
                    else:
                        titles.append("%s%s" % (left_char, name.split("/")[0].strip()))
                elif name:
                    if (
                        StringUtils.is_chinese(name)
                        and not StringUtils.is_all_chinese(name)
                        and not _PURE_CHINESE_TITLE_RE.fullmatch(name.strip())
                    ):
                        if not NUMERIC_BRACKET_RE.search(name):
                            name = MIXED_CHINESE_TOKEN_RE.sub('', name).strip()
                        if not name or name.strip().isdigit():
                            continue
                    if name == '[':
                        titles.append("")
                    else:
                        titles.append("%s%s" % (left_char, name.strip()))
            return "]".join(titles)
        return title

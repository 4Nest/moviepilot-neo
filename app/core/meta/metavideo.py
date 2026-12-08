import re
from typing import Optional, Sequence, Union

from Pinyin2Hanzi import is_pinyin

from app.core.config import settings
from app.core.meta.customization import CustomizationMatcher
from app.core.meta.metabase import (
    MetaBase, DESCRIPTION_INFO_RE, DESCRIPTION_NOISE_RE,
    SUBTITLE_SEASON_RE, SUBTITLE_EPISODE_RE, SUBTITLE_EPISODE_ALL_RE,
    title_case_en_name,
)
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.meta.variant import ContentVariantMatcher, match_subtitle_safe
from app.schemas.types import MediaType
from app.utils.string import StringUtils
from app.utils.tokens import Tokens
from app.core.meta.streamingplatform import StreamingPlatforms


SEASON_FULL_RE = re.compile(r"^(?:Season\s+|S)(\d{1,4})$", re.IGNORECASE)
FIRST_BRACKET_RE = re.compile(r'^[\[【](.+?)[\]】]')
BRACKET_DOT_TITLE_RE = re.compile(r'[A-Za-z]+\..+(?:19|20)\d{2}')
BRACKET_RESOURCE_RE = re.compile(
    r'(?:2160|1080|720|480)[PIpi]|4K|UHD|Blu[\-.]?ray|REMUX|WEB[\-.]?DL|HDTV',
    re.IGNORECASE,
)
YEAR_RANGE_RE = re.compile(r'([\s.]+)(\d{4})-(\d{4})')
FILE_SIZE_RE = re.compile(r'[0-9.]+\s*[MGT]i?B(?![A-Z]+)', re.IGNORECASE)
DATE_RE = re.compile(r'\d{4}[\s._-]\d{1,2}[\s._-]\d{1,2}')
CRC32_BRACKET_RE = re.compile(
    r'\[([0-9A-Fa-f]{8})\]|\(([0-9A-Fa-f]{8})\)|【([0-9A-Fa-f]{8})】'
)
_HEX_CHARS = frozenset("0123456789abcdefABCDEF")
DIY_RE = re.compile(r'(?<![A-Za-z0-9])DIY(?![A-Za-z0-9])', re.IGNORECASE)
DIY_NEGATION_RE = re.compile(
    r'(?:非|没有|沒有|无|無|未|无需|無需|不含|禁止|\bno|\bnot|\bnon[- ]?)\s*$', re.IGNORECASE,
)
DESCRIPTION_LABEL_RE = re.compile(
    r'^(?:(?:简|簡|繁)(?:体|體|中|日|英)?|中日|中英|双语|雙語|字幕|'
    r'内封|內封|内嵌|內嵌|外挂|外掛|中文|日文|英文|日语|日語|粤语|粵語|'
    r'国语|國語|国英|國英|国配|國配|中字|音轨|音軌|中文|CHS|CHT|GB|BIG5|JPSC|JPTC|JP|EN|UTF8|ASS|SRT|PGS|MP4|MKV|[\s/&+_／-])+$',
    re.IGNORECASE,
)
_DESCRIPTION_PREFIX_SKIP_RE = re.compile(
    r'^(?:'
    r'连载中?|連載中?|完结|完結|更新中?|'
    r'日漫|国创|國創|国漫|國漫|美漫|动漫|動漫|动画|動畫|番剧|番劇|'
    r'日剧|日劇|美剧|美劇|韩剧|韓劇|国剧|國劇|港剧|港劇|台剧|台劇|英剧|英劇|泰剧|泰劇|陆剧|陸劇|'
    r'韩综|韓綜|日综|日綜|台综|台綜|港综|港綜|陆综|陸綜|美综|美綜|英综|英綜|泰综|泰綜|国综|國綜|综艺|綜藝|'
    r'纪录片|紀錄片|电影|電影|剧场版|劇場版|'
    r'(?:国创|國創|日漫|国漫|國漫|动画|動畫|动漫|動漫|新番)(?:连载|連載|完结|完結|合集|全集)|'
    r'[^\s/|｜]{1,8}(?:卫视|衛視|纪实|紀實|频道|頻道|电视台|電視台)'
    r')$',
    re.IGNORECASE,
)
_LEADING_CHANNEL_PIX_RE = re.compile(
    r"^(?:CCTV|ZJTV|BTV|BRTV|JSTV|HNTV|DFTV|GDTV|SZTV)[\s._-]*(?P<pix>4K|8K|UHD|HD)(?=[\s._\-]+\S)",
    re.IGNORECASE,
)
_CHANNEL_CODEC_GLUE_RE = re.compile(r"(?<=[0-9]\.[0-9])(?=[HhXx]\.?26[45](?![0-9]))")
_PIX_REMASTER_FOLLOW_TOKENS = frozenset({
    "REMASTERED",
    "REMASTER",
    "RESTORATION",
    "RESTORED",
    "SCAN",
    "MASTER",
})
_BARE_PART_TOKENS = frozenset({"PART", "CD", "DVD", "DISK", "DISC"})
_BARE_DIGIT_BLOCKED_PREV_TYPES = frozenset({
    "year",
    "videoencode",
    "audioencode",
    "videobit",
    "pix",
    "source",
    "effect",
    "part",
    "fps",
})
_SOURCE_CANONICAL_MAP = {
    "BLURAY": "BluRay",
    "WEBRIP": "WebRip",
    "BDRIP": "BDRIP",
    "WEB": "WEB",
    "WEBDL": "WEB-DL",
    "HDTV": "HDTV",
    "UHDTV": "UHDTV",
    "HDDVD": "HDDVD",
    "DVDRIP": "DVDRip",
    "HDRIP": "HDRip",
    "BD": "BD",
    "REMUX": "REMUX",
    "UHD": "UHD",
    "BLU": "BLU",
}
_TRAILING_SEASON_WORD_RE = re.compile(r"(?i)(?:^|\s+)Season\s*$")
# 补齐 Pinyin2Hanzi 词表缺失的标准汉语拼音 üe 韵母音节（与 Rust golia_pinyin 对齐）
_EXTRA_PINYIN_SYLLABLES = frozenset({"yue", "jue", "que", "xue", "nue", "lue"})
DIY_TITLE_RE = re.compile(
    r'-DIY@|Blu[\s._\-]?Ray(?:[\s._\-]+(?:UHD|REMUX)){0,2}[\s._\-]+DIY(?=$|[\s._\-\[\]()【】])',
    re.IGNORECASE,
)
# 蓝光原盘目录标准季+碟号粘连格式（如 BREAKING_BAD_S01D02 / Show.S03D1），展开为 Sxx DiscN
SEASON_DISC_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9])S(?P<season>\d{1,2})[\s._\-]?D(?P<disc>0?[1-9]\d?)(?![A-Za-z0-9])"
)
# 标准 SxxExx 后的修订版本号（如 S04E01v2 / S04E01.V2），在 MetaVideo 预处理阶段安全剥离
VIDEO_SE_VERSION_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9])(?P<se>S\d{1,4}E\d{1,4})(?:[\s._\-]?v\d{1,2})(?![A-Za-z0-9])"
)
DESCRIPTION_SPLIT_RE = re.compile(r'[\s/|]+')
SPACE_RE = re.compile(r'\s+')
SEASON_SUFFIX_RE = re.compile(r"SEASON$", re.IGNORECASE)
# 独立的 #数字 是 Raws 类发布常见的集号写法，例如 [AI-Raws] 标题 #10 (BD ...)
# 要求左侧为空白或开头，避免误伤 C# 之类的名称
HASH_EPISODE_RE = re.compile(r'(?<!\S)#(\d{1,4})(?=[\s.\[(]|$)')
# 小数集/总集篇标记（如 S01E13.5、EP13.5、- 08.5、[08.5]、第13.5集），排除 5.1/7.1/2.0 等声道（后接 .0/.1 单数字）且保留 .1080p/.2160p 分辨率后缀
DECIMAL_EPISODE_RE = re.compile(
    r"(?i)(?:"
    r"(?<![A-Za-z0-9])(?P<season_prefix>S\d{1,2}\s*)?EP?0*(?P<ep_explicit>\d{1,4})\.(?P<dec_explicit>[1-9]\d?)"
    r"(?!\.[01](?![0-9]))(?=$|[\s._\-\]】)）])"
    r"|"
    r"(?:(?<=[\s])-\s*|(?<=[\[【]))0*(?P<ep_dash>\d{1,4})\.(?P<dec_dash>5)"
    r"(?!\.[01](?![0-9]))(?=$|[\s._\-\]】)）])"
    r"|"
    r"第\s*0*(?P<ep_cn>\d{1,4})\.(?P<dec_cn>[1-9]\d?)\s*[集话話期]"
    r")"
)
# 独立特典/特别篇后缀（如 " - SP01"、" - OVA"、" - OVA01"、" - OAD02"、" - NCOP01"、"[SP01]"），避免污染片名同时不误伤点分隔片名词
SPECIAL_EXTRA_TAG_RE = re.compile(
    r"(?i)(?:"
    r"\s+-\s+(?:SP\d{0,3}|OVA\d{0,3}|OAD\d{0,3}|OAV\d{0,3}|NCOP\d{0,3}|NCED\d{0,3})"
    r"|"
    r"[\[【]\s*(?:SP\d{0,3}|OVA\d{0,3}|OAD\d{0,3}|OAV\d{0,3}|NCOP\d{0,3}|NCED\d{0,3})\s*[\]】]"
    r")(?=$|[\s._\-\[【(（\]】)）])"
)
# 显式季集连字符/波浪号范围（用于单文件 3+ 集区间对齐 Rust）
EXPLICIT_EPISODE_RANGE_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9])(?:S\d{1,4})?EP?(\d{1,4})\s*[-~–]\s*(?:S\d{1,4})?EP?(\d{1,4})(?![A-Za-z0-9])"
)
# 声道标记数字集合（避免 S01E01.5.1 / S01E01.2.0 把声道主数字当成结束集）
_AUDIO_CHANNEL_MAJOR_TOKENS = frozenset({"2", "5", "6", "7"})
_AUDIO_CHANNEL_MINOR_TOKENS = frozenset({"0", "1"})
# 电影三部曲/系列合集关键词与显式剧集标记，用于拦截 2001-2003 Trilogy 误截断为单部 2001 电影
MOVIE_COLLECTION_WORD_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:Trilogy|Quadrilogy|Pentalogy|Hexalogy|Heptalogy|Octology|"
    r"Anthology|Collection|Saga|Complete[\s._-]+(?:Collection|Boxset|Set)|"
    r"\d+[\s._-]*Films?)(?![A-Za-z0-9])|三部曲|系列合集|电影合集|電影合集",
    re.IGNORECASE,
)
EXPLICIT_TV_MARKER_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:S\d{1,3}(?:E\d{1,4})?|Season[\s._-]*\d{1,2}|EP?\d{1,4})(?![A-Za-z0-9])|"
    r"第\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話]",
    re.IGNORECASE,
)
# 连播加号/波浪号集号规整（如 E01+E02 -> E01-E02，EP01~EP12 -> E01-E12）
PLUS_TILDE_EPISODE_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9])(?P<season>S\d{1,2})?EP?(?P<ep1>\d{1,4})\s*[+~～]\s*EP?(?P<ep2>\d{1,4})(?![A-Za-z0-9])"
)
# 方括号集数范围（支持 4 位千集与合集后缀，如 [1001-1150]、[1-12合集+OVA]）
BRACKET_EPISODE_PACK_RE = re.compile(
    r"(?<!\d)[\[【]\s*(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*"
    r"(?:(?:Fin|End)(?![A-Za-z0-9])|完[结結]|合集|全集)?"
    r"(?:\s*\+\s*(?:OVA|OAD|SP|特典|番外|剧场版|劇場版)(?:x\d+)?)?\s*[\]】](?!\d)",
    re.IGNORECASE,
)
# 无方括号加号特典合集范围（如 MiKan/7³ACG 常见 `| 01-28+SPx11`、`29-38+OVA`）
PLUS_BONUS_EPISODE_PACK_RE = re.compile(
    r"(?<![A-Za-z0-9\-])(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*\+\s*"
    r"(?:SP|OVA|OAD|OAV|NCOP|NCED|特典|番外|剧场版|劇場版)(?:x\d+)?(?=$|[\s._\-\[\]()【】（）/|｜+])",
    re.IGNORECASE,
)
# 单词元无连字符离散多集列举（如 S01E01E03E05、E01E03E05）
_DISCRETE_MULTI_EP_TOKEN_RE = re.compile(
    r"^(?:S(?:\d{1,2}|(?:19|20)\d{2}|2100))?(?:EP?\d{1,4}){2,}$",
    re.IGNORECASE,
)
_SINGLE_EP_ITEM_RE = re.compile(r"EP?(\d{1,4})", re.IGNORECASE)
# 常见分辨率数值，禁止紧跟在集号后时被误吃为结束集（如 Show - S01E01 - 2160p）
RESOLUTION_EPISODE_NUMS = frozenset({480, 576, 720, 1080, 1440, 2160, 4320})
# 独立非前导零 Season N（不含 Season - 59 等短横分隔及 10-bit）
PLAIN_SEASON_NUMBER_RE = re.compile(
    r"(?i)(?<![A-Za-z0-9])Season[\s._]+([1-9]\d?)(?=$|[\s._\-\]】)）])(?![\s._-]*bits?(?![A-Za-z0-9]))"
)
# 需要精确大小写匹配的高危流媒体平台短码（避免普通英文词 It 误识为 iTunes）
_CASE_SENSITIVE_PLATFORM_TOKENS = {"IT": "iT"}
# 易与普通英文词或音轨/版本标记冲突的平台短码，仅在全大写时作为流媒体平台识别
_UPPERCASE_ONLY_PLATFORM_TOKENS = frozenset({
    "AS", "MA", "CC", "SE", "AO", "FREE", "PLAY", "NOW", "LIFE", "FOOD", "STAN", "TEN",
})
_AUDIO_PREFIX_FOR_MA = frozenset({"HD", "DTS", "DTSHD"})
_WEB_SOURCE_FOLLOW_TOKENS = frozenset({"WEB", "WEBDL", "WEBRIP"})
# 首方括号后紧跟季集/年份/分辨率或结束时（兼容 " - S01E01" 与 "(2023)"），说明首方括号本身大概率是片名而非字幕组
_LEADING_META_AFTER_BRACKET_RE = re.compile(
    r"^[\s._\-]*(?:$|S\d{1,4}(?:E\d{1,4})?|EP?\d{1,4}|\(?(?:19|20)\d{2}\)?|(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K)(?=$|[\s._\-\[()])",
    re.IGNORECASE,
)


def extract_decimal_episode_ints(title: Optional[str]) -> set[int]:
    """
    提取标题中所有小数集/总集篇标记的整数部分集合。

    :param title: 原始标题或文件名
    :return: 小数集对应的整数集号集合
    """
    if not title:
        return set()
    values: set[int] = set()
    for match in DECIMAL_EPISODE_RE.finditer(title):
        ep_text = match.group("ep_explicit") or match.group("ep_dash") or match.group("ep_cn")
        if ep_text and ep_text.isdigit():
            values.add(int(ep_text))
    return values


def has_integer_episode_outside_decimal(title: Optional[str], episode: int) -> bool:
    """
    剥离小数集标记后，判断标题是否仍存在对应的正片整数集号。

    :param title: 原始标题或文件名
    :param episode: 待校验的整数集号
    :return: 除小数集外是否仍含对应正片整数集号
    """
    if not title:
        return False
    stripped = DECIMAL_EPISODE_RE.sub(" ", title)
    explicit_pattern = re.compile(
        rf"(?i)(?:(?<![A-Za-z0-9])(?:S\d{{1,2}}\s*)?EP?|(?<=[\s])-\s*|(?<=[\[【])|第\s*)0*{episode}(?=$|[\s._\-\]】)）集话話期vV])"
    )
    return bool(explicit_pattern.search(stripped))


def is_movie_year_range_collection(title: Optional[str]) -> bool:
    """
    判断标题是否为带跨年份区间与三部曲/合集关键词的电影合集，避免截断成首部单电影。

    :param title: 原始标题或文件名
    :return: 是否为电影合集
    """
    if not title or EXPLICIT_TV_MARKER_RE.search(title):
        return False
    if not MOVIE_COLLECTION_WORD_RE.search(title):
        return False
    for match in YEAR_RANGE_RE.finditer(title):
        start_year, end_year = int(match.group(2)), int(match.group(3))
        if 1900 <= start_year < end_year <= 2099:
            return True
    return False


def extract_bracket_episode_pack(title: Optional[str]) -> Optional[tuple[int, int]]:
    """
    提取方括号集数范围（如 [1001-1150]、[1-12合集+OVA]）或无括号加号特典合集范围（如 01-28+SPx11）。

    :param title: 原始标题或文件名
    :return: 合法时返回 (begin_episode, end_episode)，否则返回 None
    """
    if not title:
        return None
    for pattern in (BRACKET_EPISODE_PACK_RE, PLUS_BONUS_EPISODE_PACK_RE):
        for match in pattern.finditer(title):
            begin_ep, end_ep = int(match.group(1)), int(match.group(2))
            if 1 <= begin_ep < end_ep < 10000 and not (begin_ep >= 1900 and end_ep <= 2155):
                return begin_ep, end_ep
    return None


def is_resolution_token_in_title(title: Optional[str], value: Optional[int]) -> bool:
    """
    判断数值是否来源于标题中的分辨率标记（如 2160p/1080p）而非真实集号。

    :param title: 原始标题或文件名
    :param value: 待检查的集号数值
    :return: 若标题中该数值以分辨率后缀出现且无显式 Exxxx 标记则返回 True
    """
    if not title or value not in RESOLUTION_EPISODE_NUMS:
        return False
    if re.search(rf"(?i)(?<![A-Za-z0-9])EP?0*{value}(?![0-9pPiI])", title):
        return False
    return bool(re.search(rf"(?i)(?<![A-Za-z0-9]){value}[pi](?![A-Za-z0-9])", title))


def _has_diy_description(description: str) -> bool:
    header = DESCRIPTION_INFO_RE.split(description, maxsplit=1)[0]
    return any(not DIY_NEGATION_RE.search(header[:match.start()]) for match in DIY_RE.finditer(header))


def _effect_sort_key(effect: str) -> tuple[int, str]:
    """
    特效词确定性规范排序键（HDR/色域 < 杜比视界 < 3D < HQ/修订），确保二次整理幂等收敛不倒序震荡。
    """
    upper = effect.upper()
    if upper.startswith(("HDR", "HLG", "SDR", "EDR", "VIVID")):
        return (0, upper)
    if upper in ("DV", "DOVI", "DOLBY VISION", "DOLBY"):
        return (1, upper)
    if upper in ("3D", "2D+3D", "3D+2D"):
        return (2, upper)
    return (3, upper)


def has_hash_episode(title: Optional[str]) -> bool:
    """标题是否包含以 #数字 表示的集号。"""
    return bool(title and HASH_EPISODE_RE.search(title))


def is_part_value(part: Optional[str]) -> bool:
    """
    分段识别结果是否有效。
    不带编号的独立 PART / CD / DVD / DISK / DISC（例如 Discovery Channel 短码 DISC、DVD 片源）不是分段，
    合法分段需带编号或字母标识（如 Part 1 / Disc 2 / CD1 / DVD1）。
    """
    return bool(part) and part.strip().upper() not in _BARE_PART_TOKENS


def normalize_hash_episode(title: str) -> str:
    """
    将 #数字 集号规整为 E数字。

    分词时 # 会被当作分隔符丢弃，集号退化为裸数字；紧跟英文标题时，
    3 位以内的裸数字会被当作标题的一部分（如 Maryu 10），导致标题污染、集号丢失。
    """
    if not title:
        return title
    return HASH_EPISODE_RE.sub(r'E\1', title)


class MetaVideo(MetaBase):
    """
    识别电影、电视剧
    """
    # 控制标位区
    _stop_name_flag = False
    _stop_cnname_flag = False
    _last_token = ""
    _last_token_type = ""
    _continue_flag = True
    _unknown_name_str = ""
    _source = ""
    _effect = []
    _bare_digit_episode = False
    # 正则式区
    _season_re = r"S(\d{4})(?!\d)|^S(\d{1,4})$|S(\d{1,4})E"
    _episode_re = r"EP?(\d{2,4})$|^EP?(\d{1,4})$|^S(?:\d{1,2}|(?:19|20)\d{2}|2100)EP?(\d{1,4})$|S(?:\d{1,2}|(?:19|20)\d{2}|2100)EP?(\d{1,4})"
    _part_re = r"(^PART[0-9ABI]{0,2}$|^CD[0-9]{0,2}$|^DVD[0-9]{0,2}$|^DISK[0-9]{0,2}$|^DISC[0-9]{0,2}$)"
    _roman_numerals = r"^(?=[MDCLXVI])M*(C[MD]|D?C{0,3})(X[CL]|L?X{0,3})(I[XV]|V?I{0,3})$"
    _source_re = r"^BLURAY$|^HDTV$|^UHDTV$|^HDDVD$|^WEBRIP$|^DVDRIP$|^BDRIP$|^BLU$|^WEB$|^BD$|^HDRip$|^REMUX$|^UHD$"
    _effect_re = r"^SDR$|^HDR\d*$|^HDRVIVID$|^DOLBYVISION$|^DOLBY$|^DOVI$|^DV$|^DVHDR10(?:\+|Plus)$|^2D\+3D$|^3D$|^REPACK$|^HLG$|^HDR10(\+|Plus)$|^HDR10P$|^VIVID$|^EDR$|^HQ$"
    _resources_type_re = r"%s|%s" % (_source_re, _effect_re)
    _name_no_begin_re = r"^[\[【].+?[\]】]"
    _name_no_chinese_re = r".*版|.*字幕"
    _name_se_words = ['共', '第', '季', '集', '话', '話', '期']
    _name_movie_words = ['剧场版', '劇場版', '电影版', '電影版']
    _name_nostring_re = r"^PTS|^JADE|^AOD|^CHC|^[A-Z]{1,4}TV[\-0-9UVHDK]*" \
                        r"|\b\d{1,2}(?:st|nd|rd|th)\s+(?:Anniversary|Edition)\b|\d{1,2}bit|IMAX|^3D|\s+3D|\s+DC$" \
                        r"|[第\s共]+[0-9一二三四五六七八九十两兩〇\-\s]+季" \
                        r"|[第\s共]+[0-9一二三四五六七八九十百零两兩〇\-\s]+[集话話]" \
                        r"|连载|日剧|美剧|电视剧|动画片|动漫|欧美|西德|日韩|超高清|高清|无水印|下载|蓝光|翡翠台|梦幻天堂·龙网|★?\d*月?新番" \
                        r"|最[终終]季|合集|[多中国英葡法俄日韩德意西印泰台港粤双文语简繁体特效内封官译外挂]+字幕|版本|出品|台版|港版|\w+字幕组|\w+字幕社" \
                        r"|未删减版|UNCUT$|UNRATE$|WITH EXTRAS$|BONUS[\s._\-]+DISC$|RERIP$|SUBBED$|PROPER$|REPACK$|SEASON$|EPISODE$|Complete$|Extended$|Extended Version$" \
                        r"|EP?(?:19|20)\d{6}" \
                        r"|S\d{2}\s*-\s*S\d{2}|S\d{2}|\s+S\d{1,2}|EP?\d{1,4}\s*[-~～+]\s*EP?\d{1,4}|EP?\d{2,4}|\s+EP?\d{1,4}" \
                        r"|CD[\s.]*[1-9]|DVD[\s.]*[1-9]|DISK[\s.]*[1-9]|DISC[\s.]*[1-9]" \
                        r"|[248]K|\d{3,4}[PIX]+" \
                        r"|CD[\s.]*[1-9]|DVD[\s.]*[1-9]|DISK[\s.]*[1-9]|DISC[\s.]*[1-9]|\s+GB"
    _resources_pix_re = r"^[SBUHD]*(\d{3,4}[PI]+)|\d{3,4}X(\d{3,4})"
    _resources_pix_re2 = r"(^[248]+K)"
    _video_encode_re = r"^(H26[45])$|^(x26[45])$|^AVC$|^HEVC$|^VC\d?$|^MPEG\d?$|^Xvid$|^DivX$|^AV1$|^VP9$|^HDR\d*$|^AVS(\+|[23])$"
    _audio_encode_re = r"^DTS:?X$|^DTS\d?$|^DTSHD$|^DTSHDMA$|^HDMA\d?$|^Atmos$|^TrueHD\d?$|^EAC3$|^AC3$|^\dAudios?$|^DDPA\d?$|^DDP\d?$|^DD\+\d?$|^DD\d?$|^LPCM\d?$|^PCM\d?$|^MP2\d?$|^MP3$|^AAC\d?$|^FLAC\d?$|^ALAC\d?$|^HD\d?$|^MA\d?$|^HR\d?$|^Opus\d?$|^Vorbis\d?$|^AV[3S]A$"
    _fps_re = r"(\d{2,3})(?=FPS)"
    _season_pattern = re.compile(_season_re, re.IGNORECASE)
    _episode_pattern = re.compile(_episode_re, re.IGNORECASE)
    _part_pattern = re.compile(_part_re, re.IGNORECASE)
    _roman_numerals_pattern = re.compile(_roman_numerals)
    _source_pattern = re.compile(r"(%s)" % _source_re, re.IGNORECASE)
    _effect_pattern = re.compile(r"(%s)" % _effect_re, re.IGNORECASE)
    _resources_type_pattern = re.compile(r"(%s)" % _resources_type_re, re.IGNORECASE)
    _name_no_chinese_pattern = re.compile(_name_no_chinese_re, re.IGNORECASE)
    _name_movie_words_pattern = re.compile("|".join(_name_movie_words), re.IGNORECASE)
    _name_nostring_pattern = re.compile(_name_nostring_re, re.IGNORECASE)
    _resources_pix_pattern = re.compile(_resources_pix_re, re.IGNORECASE)
    _resources_pix_pattern2 = re.compile(_resources_pix_re2, re.IGNORECASE)
    _video_encode_pattern = re.compile(r"(%s)" % _video_encode_re, re.IGNORECASE)
    _audio_encode_pattern = re.compile(r"(%s)" % _audio_encode_re, re.IGNORECASE)
    _fps_pattern = re.compile(r"(%s)" % _fps_re, re.IGNORECASE)
    _explicit_episode_override_pattern = re.compile(
        r"^(?:S(?:\d{1,2}|(?:19|20)\d{2}|2100))?EP?\d{1,4}(?:-?EP?\d{1,4})*$", re.IGNORECASE
    )

    def __init__(self, title: str, subtitle: str = None, isfile: bool = False):
        """
        初始化
        :param title: 标题，文件为去掉了后缀
        :param subtitle: 副标题
        :param isfile: 是否是文件名
        """
        super().__init__(title, subtitle, isfile)
        if not title:
            return
        original_title = title
        self._source = ""
        self._effect = []
        self._index = 0
        self._bare_digit_episode = False
        self._original_title_text = original_title
        # 判断是否纯数字命名
        if isfile \
                and title.isdigit() \
                and len(title) < 5:
            # 4 位年份区间纯数字文件（如 1917.mkv / 2012.mkv）优先视为片名而非第 N 集
            if len(title) == 4 and 1900 <= int(title) <= 2099:
                self.en_name = title
                return
            self.begin_episode = int(title)
            self.total_episode = 1
            self.type = MediaType.TV
            return
        # 全名为Season xx 及 Sxx 直接返回
        season_full_res = SEASON_FULL_RE.search(title)
        if season_full_res:
            self.type = MediaType.TV
            season = season_full_res.group(1)
            if season:
                self.begin_season = int(season)
                self.total_season = 1
            return
        # 去掉名称中第1个[]的内容；若括号后无片名且括号内容非发布组/技术标签则展开保留（如 [Oshi no Ko] S01E01）
        _stripped_first_bracket = None
        _first_bracket = FIRST_BRACKET_RE.match(title)
        if _first_bracket:
            _bracket_content = _first_bracket.group(1)
            _after_bracket = title[_first_bracket.end():]
            # 如果第一个括号内为点分隔的英文发布名格式（含年份+资源类型），保留内容去掉括号
            if BRACKET_DOT_TITLE_RE.search(_bracket_content) \
                    and BRACKET_RESOURCE_RE.search(_bracket_content):
                title = _bracket_content + _after_bracket
            elif (
                _bracket_content.strip()
                and _LEADING_META_AFTER_BRACKET_RE.match(_after_bracket.strip())
                and not _bracket_content.strip().isdigit()
                and not BRACKET_RESOURCE_RE.fullmatch(_bracket_content.strip())
                and not ReleaseGroupsMatcher().match(f"[{_bracket_content.strip()}]")
            ):
                title = f"{_bracket_content.strip()} {_after_bracket.strip()}".strip()
            else:
                _stripped_first_bracket = _bracket_content.strip()
                title = _after_bracket
        # 剥离行首频道+分辨率复合台标（如 ZJTV-4K / CCTV-4K），避免 4K 提前置 stop_name_flag 截断真剧名
        _leading_channel_pix = None
        _leading_ch_match = _LEADING_CHANNEL_PIX_RE.match(title.strip())
        if _leading_ch_match:
            _ch_pix = _leading_ch_match.group("pix").lower()
            if _ch_pix in ("4k", "8k"):
                _leading_channel_pix = _ch_pix
            title = title.strip()[_leading_ch_match.end():].lstrip(" ._-")
        # 拆分粘连的声道与视频编码（如 DDP 5.1H.264-MARK -> DDP 5.1 H.264-MARK），防止 264 误判为裸数字集号
        title = _CHANNEL_CODEC_GLUE_RE.sub(" ", title)
        # 电影三部曲/系列合集 + 年份区间（如 2001-2003 Trilogy）不可截断为单部首年电影
        _is_movie_collection = is_movie_year_range_collection(title)
        if _is_movie_collection:
            title = YEAR_RANGE_RE.sub(r'\1', title)
        else:
            # 把xxxx-xxxx年份换成前一个年份，常出现在季集上
            title = YEAR_RANGE_RE.sub(r'\1\2', title)
        # 规整蓝光原盘目录季+碟号粘连格式（如 BREAKING_BAD_S01D02 -> BREAKING_BAD_S01 Disc2）
        title = SEASON_DISC_RE.sub(
            lambda m: f"S{m.group('season')} Disc{int(m.group('disc'))}",
            title,
        )
        # 剥离标准 SxxExx 紧跟的修订版本号（如 S04E01v2 / S04E01.V2）
        title = VIDEO_SE_VERSION_RE.sub(r"\g<se>", title)
        # 规整 E01+E02 / EP01~EP12 怪异连播写法，避免丢首集或污染片名
        title = PLUS_TILDE_EPISODE_RE.sub(
            lambda m: f"{m.group('season') or ''}E{m.group('ep1')}-E{m.group('ep2')}",
            title,
        )
        # 提取并剥离方括号集数范围（[1001-1150]、[1-12合集+OVA]）及无括号加号特典合集（01-28+SPx11）
        _bracket_episode_pack = extract_bracket_episode_pack(title)
        if _bracket_episode_pack is not None:
            title = BRACKET_EPISODE_PACK_RE.sub(" ", title)
            title = PLUS_BONUS_EPISODE_PACK_RE.sub(" ", title)
        # 识别小数集/总集篇（如 S01E13.5、- 08.5、EP13.5），保留季前缀并剥离小数集避免截断冒充正片
        _decimal_episode_ints = extract_decimal_episode_ints(original_title)
        if _decimal_episode_ints:
            title = DECIMAL_EPISODE_RE.sub(
                lambda m: f" {m.group('season_prefix').strip()} " if m.group("season_prefix") else " ",
                title,
            )
        # 剥离独立 SP/OVA/OAD/NCOP/NCED 特典后缀（如 " - SP01"、" - OVA01"、" - NCOP01"），避免拼入片名
        title = SPECIAL_EXTRA_TAG_RE.sub(" ", title)
        # 把大小去掉
        title = FILE_SIZE_RE.sub("", title)
        # 把年月日去掉
        title = DATE_RE.sub("", title)
        # 剥离括号内的 8 位十六进制 CRC32 校验码
        title = self._strip_crc32_checksum(title)
        # 把 #数字 集号换成 E数字，避免分词后被拼进标题
        title = normalize_hash_episode(title)
        media_exts = settings.RMT_MEDIAEXT + settings.RMT_SUBEXT + settings.RMT_AUDIOEXT
        # 拆分tokens
        tokens = Tokens(title)
        # 实例化StreamingPlatforms对象
        streaming_platforms = StreamingPlatforms()
        # 解析名称、年份、季、集、资源类型、分辨率等
        token = tokens.get_next()
        while token:
            self._index += 1  # 更新当前处理的token索引
            if self._is_crc32_token(token):
                self._stop_name_flag = True
                token = tokens.get_next()
                self._continue_flag = True
                continue
            # Part
            self.__init_part(token, tokens)
            # 标题
            if self._continue_flag:
                self.__init_name(token, tokens, media_exts)
            # 年份
            if self._continue_flag:
                self.__init_year(token)
            # 分辨率
            if self._continue_flag:
                self.__init_resource_pix(token, tokens)
            # 季
            if self._continue_flag:
                self.__init_season(token, tokens)
            # 集
            if self._continue_flag:
                self.__init_episode(token, tokens)
            # 资源类型
            if self._continue_flag:
                self.__init_resource_type(token)
            # 流媒体平台
            if self._continue_flag:
                self.__init_web_source(token, tokens, streaming_platforms)
            # 视频编码
            if self._continue_flag:
                self.__init_video_encode(token, tokens)
            # 视频位深
            if self._continue_flag:
                self.__init_video_bit(token)
            # 音频编码
            if self._continue_flag:
                self.__init_audio_encode(token)
            # 帧率
            if self._continue_flag:
                self.__init_fps(token)
            # 未被任何元数据处理器消费的普通词（如 S30E12 Live Top 13 中的 Live/Top）阻断 episode 粘连，
            # 防止单集标题中的后续数字被误吞为 end_episode。
            if self._continue_flag and self._last_token_type == "episode":
                self._last_token_type = ""
            # 取下一个，直到没有为卡
            token = tokens.get_next()
            self._continue_flag = True
        if not self.resource_pix and _leading_channel_pix:
            self.resource_pix = _leading_channel_pix
        # 回收单 token 纯数字或罗马数字片名（如 1917、300、9、X）
        if not self.cn_name and not self.en_name and self._unknown_name_str:
            if self._unknown_name_str != self.year:
                self.en_name = self._unknown_name_str
            self._unknown_name_str = ""
        # 合成质量（确定性规范排序，防止 DoVi.HDR10Plus 等多特效词在二次整理中倒序震荡）
        if self._effect:
            self._effect.sort(key=_effect_sort_key)
            self.resource_effect = " ".join(self._effect)
        if self._source:
            self.resource_type = self._source.strip()
        # 提取原盘DIY
        if self.resource_type and "BluRay" in self.resource_type:
            if (self.subtitle and _has_diy_description(self.subtitle)) \
                    or DIY_TITLE_RE.search(original_title):
                self.resource_type = f"{self.resource_type} DIY"
        # 应用方括号集数包范围（如 [1001-1150]、[1-12合集+OVA]）
        if _bracket_episode_pack is not None and self.begin_episode is None:
            self.begin_episode, self.end_episode = _bracket_episode_pack
            self.total_episode = (self.end_episode - self.begin_episode) + 1
            self.type = MediaType.TV
        # 若命中小数集/总集篇标记，保持剧集类型但严禁截断冒充正片整数集
        if _decimal_episode_ints:
            if self.type == MediaType.UNKNOWN:
                self.type = MediaType.TV
            if (
                self.begin_episode in _decimal_episode_ints
                and self.end_episode is None
                and not has_integer_episode_outside_decimal(original_title, self.begin_episode)
            ):
                self.begin_episode = None
                self.end_episode = None
                self.total_episode = 0
        # 电影合集保持 COLLECTION 类型并清空单部年份
        if _is_movie_collection and self.type != MediaType.TV:
            self.type = MediaType.COLLECTION
            self.year = None
        # 解析副标题，只要季和集
        self.init_subtitle(self.org_string)
        if self.subtitle:
            self.init_description(self.subtitle)
        # 再次保护小数集不被 init_subtitle 二次补回为正片整数集
        if (
            _decimal_episode_ints
            and self.begin_episode in _decimal_episode_ints
            and self.end_episode is None
            and not has_integer_episode_outside_decimal(original_title, self.begin_episode)
        ):
            self.begin_episode = None
            self.end_episode = None
            self.total_episode = 0
        # 去掉名字中不需要的干扰字符，过短的纯数字不要
        self.cn_name = self.__fix_name(self.cn_name)
        self.en_name = title_case_en_name(self.__fix_name(self.en_name))
        # 首方括号剥离后片名为空时，若首括号不是发布组或技术标签则回填为片名（如 [Oshi no Ko] S01E01）
        if not self.name and _stripped_first_bracket:
            if (
                not _stripped_first_bracket.isdigit()
                and not BRACKET_RESOURCE_RE.fullmatch(_stripped_first_bracket)
                and not ReleaseGroupsMatcher().match(f"[{_stripped_first_bracket}]")
            ):
                if StringUtils.is_chinese(_stripped_first_bracket):
                    self.cn_name = self.__fix_name(_stripped_first_bracket)
                else:
                    self.en_name = title_case_en_name(self.__fix_name(_stripped_first_bracket))
        # 处理part（拒绝无编号孤立 PART/CD/DVD/DISK/DISC）
        if self.part and not is_part_value(self.part):
            self.part = None
        # 没有中文标题时，尝试中描述中获取中文名
        if not self.cn_name and self.en_name and self.subtitle:
            if self.__is_pinyin(self.en_name):
                # 英文名是拼音
                cn_name = self.__get_title_from_description(self.subtitle)
                if cn_name and len(cn_name) == len(self.en_name.split()):
                    # 中文名和拼音单词数相同，认为是中文名
                    self.cn_name = cn_name
        # 制作组/字幕组
        self.resource_team = ReleaseGroupsMatcher().match(title=original_title) or None
        # 自定义占位符
        self.customization = CustomizationMatcher().match(title=original_title) or None
        # 内容变体标识（主标题优先，未命中时再做副标题安全兜底）
        self.content_variant = (
            ContentVariantMatcher().match(title=original_title)
            or (match_subtitle_safe(self.subtitle, title=original_title) if self.subtitle else "")
            or None
        )
        if not self.video_bit:
            self.video_bit = self.extract_video_bit(self.video_encode)

    @staticmethod
    def __get_title_from_description(description: str) -> Optional[str]:
        """
        从描述中提取中文标题，跳过前导字幕标签与分类/频道前缀（如 [连载]、韩综、金鹰纪实）。
        """
        if not description:
            return None
        for raw_token in DESCRIPTION_SPLIT_RE.split(description):
            token = raw_token.strip()
            if not token:
                continue
            stripped = token.strip("[]【】()（）")
            if not stripped:
                continue
            if DESCRIPTION_LABEL_RE.fullmatch(stripped) or _DESCRIPTION_PREFIX_SKIP_RE.fullmatch(stripped):
                continue
            if (
                StringUtils.is_chinese(token)
                and not SUBTITLE_SEASON_RE.search(f" {token} ")
                and not SUBTITLE_EPISODE_RE.search(f" {token} ")
                and not SUBTITLE_EPISODE_ALL_RE.search(token)
                and not DESCRIPTION_INFO_RE.search(token)
                and not DESCRIPTION_NOISE_RE.search(token)
            ):
                return token
            return None
        return None

    @staticmethod
    def __is_pinyin(name_str: Optional[str]) -> bool:
        """
        判断是否拼音
        """
        if not name_str:
            return False
        for n in name_str.lower().split():
            if not is_pinyin(n) and n not in _EXTRA_PINYIN_SYLLABLES:
                return False
        return True

    def __fix_name(self, name: Optional[str]):
        """
        去掉名字中不需要的干扰字符
        """
        if not name:
            return None
        name = self._name_nostring_pattern.sub('', name).strip()
        name = SPACE_RE.sub(' ', name)
        if name.isdecimal() \
                and self.isfile \
                and int(name) < 1800 \
                and not self.year \
                and self.begin_season is None \
                and not self.resource_pix \
                and not self.resource_type \
                and not self.audio_encode \
                and not self.video_encode:
            if self.begin_episode is None:
                self.begin_episode = int(name)
                name = None
            elif self.is_in_episode(int(name)) and self.begin_season is None:
                name = None
        if not name:
            return None
        return name

    @staticmethod
    def _is_crc32_token(token: str) -> bool:
        """
        判断词元是否为同时包含数字与十六进制字母的 8 位 CRC32 校验码。

        :param token: 待检查的单个词元
        :return: 是否为 8 位十六进制 CRC32 校验码
        """
        return (
            len(token) == 8
            and all(ch in _HEX_CHARS for ch in token)
            and any(ch.isdigit() for ch in token)
            and any(ch.isalpha() for ch in token)
        )

    @classmethod
    def _strip_crc32_checksum(cls, title: str) -> str:
        """
        剥离括号内的 8 位十六进制 CRC32 校验码，保留纯数字日期与正常片名。

        :param title: 待预处理的影视标题
        :return: 清理 CRC32 校验码后的标题
        """
        def _replace(match: re.Match[str]) -> str:
            """
            仅移除同时含数字与十六进制字母的括号校验码。
            """
            checksum = match.group(1) or match.group(2) or match.group(3) or ""
            return "" if cls._is_crc32_token(checksum) else match.group(0)

        return CRC32_BRACKET_RE.sub(_replace, title)

    def __is_zero_title_token(self, token: str, tokens: Tokens) -> bool:
        """
        判断以 0 开头的词元是否属于片名。

        仅当词元恰为单个 0、前一个词元不是纯数字、且后继词元是季、集或四位
        年份时成立，用于保留《Steins;Gate 0》《ID-0》这类编号续作；`2.0` 音轨
        分数与 `01` 序号仍按干扰词丢弃。
        """
        if token != "0":
            return False
        prev_token = tokens.prev()
        if not prev_token or prev_token.isdigit():
            return False
        next_token = tokens.cur()
        if not next_token:
            return False
        if next_token.isdigit() and len(next_token) == 4:
            return True
        return bool(
            self._season_pattern.search(next_token)
            or self._episode_pattern.search(next_token)
        )

    def __init_name(self, token: Optional[str], tokens: Tokens, media_exts: list):
        """
        识别名称
        """
        if not token:
            return
        # 回收标题
        if self._unknown_name_str:
            if not self.cn_name:
                if not self.en_name:
                    self.en_name = self._unknown_name_str
                elif self._unknown_name_str != self.year:
                    self.en_name = "%s %s" % (self.en_name, self._unknown_name_str)
                self._last_token_type = "enname"
            self._unknown_name_str = ""
        if self._stop_name_flag:
            return
        if token.upper() == "AKA":
            self._continue_flag = False
            self._stop_name_flag = True
            return
        if token in self._name_se_words:
            self._last_token_type = 'name_se_words'
            return
        if StringUtils.is_chinese(token):
            # 含有中文，直接做为标题（连着的数字或者英文会保留），且不再取用后面出现的中文
            self._last_token_type = "cnname"
            if not self.cn_name:
                self.cn_name = token
            elif not self._stop_cnname_flag:
                if self._name_movie_words_pattern.search(token) \
                        or (not self._name_no_chinese_pattern.search(token)
                            and not any(w in token for w in self._name_se_words)):
                    self.cn_name = "%s %s" % (self.cn_name, token)
                self._stop_cnname_flag = True
        else:
            is_roman_digit = self._roman_numerals_pattern.search(token)
            # 阿拉伯数字或者罗马数字
            if token.isdigit() or is_roman_digit:
                # 第季集 / Season / Episode 后面的阿拉伯数字交给季集识别，避免吞并无前导零季号；
                # Episode 后的罗马数字（如 Star Wars: Episode VI）属于片名，不得蒸发。
                if self._last_token_type in ("name_se_words", "SEASON", "EPISODE"):
                    if token.isdigit():
                        return
                    if self._last_token_type == "EPISODE" and is_roman_digit and self.en_name:
                        self.en_name = "%s %s" % (self.en_name, token)
                        self._last_token_type = "enname"
                        self._continue_flag = False
                    return
                if self.name:
                    # 名字后面以 0 开头的通常是集数，但片名结尾的单个 0 是续作编号
                    if token.startswith('0') and not self.__is_zero_title_token(token, tokens):
                        return
                    # 检查是否真正的数字
                    if token.isdigit():
                        try:
                            int(token)
                        except ValueError:
                            return
                    # 中文名后面跟的数字不是年份的极有可能是集
                    if not is_roman_digit \
                            and self._last_token_type == "cnname" \
                            and int(token) < 1900:
                        return
                    if (token.isdigit() and len(token) < 4) or is_roman_digit:
                        # 4位以下的数字或者罗马数字，拼装到已有标题中
                        if self._last_token_type == "cnname":
                            self.cn_name = "%s %s" % (self.cn_name, token)
                        elif self._last_token_type == "enname":
                            self.en_name = "%s %s" % (self.en_name, token)
                        self._continue_flag = False
                    elif token.isdigit() and len(token) == 4:
                        # 4位数字，可能是年份，也可能真的是标题的一部分，也有可能是集
                        if not self._unknown_name_str:
                            self._unknown_name_str = token
                else:
                    # 名字未出现前的第一个数字，记下来
                    if not self._unknown_name_str:
                        self._unknown_name_str = token
            elif self._season_pattern.search(token):
                # 季的处理
                if self.en_name and SEASON_SUFFIX_RE.search(self.en_name):
                    # 如果匹配到季，英文名结尾为Season，说明Season属于标题，不应在后续作为干扰词去除
                    self.en_name += ' '
                self._stop_name_flag = True
                return
            elif self._episode_pattern.search(token) \
                    or self._resources_type_pattern.search(token) \
                    or self._resources_pix_pattern.search(token):
                # 集、来源、版本等不要
                self._stop_name_flag = True
                return
            else:
                # 后缀名不要
                if ".%s".lower() % token in media_exts:
                    return
                # 英文或者英文+数字，拼装起来
                if self.en_name:
                    self.en_name = "%s %s" % (self.en_name, token)
                else:
                    self.en_name = token
                self._last_token_type = "enname"

    def __init_part(self, token: str, tokens: Tokens):
        """
        识别Part
        """
        if not self.name:
            return
        if not self.year \
                and self.begin_season is None \
                and not self.begin_episode \
                and not self.resource_pix \
                and not self.resource_type:
            return
        re_res = self._part_pattern.search(token)
        if re_res:
            nextv = tokens.cur()
            # 流媒体短码 DISC 后紧跟 WEB/WEBDL/WEBRIP 时让位给 __init_web_source（Discovery Channel）
            if token.upper() == "DISC" and nextv and nextv.upper() in _WEB_SOURCE_FOLLOW_TOKENS:
                return
            has_index = nextv \
                and ((nextv.isdigit() and (len(nextv) == 1 or len(nextv) == 2 and nextv.startswith('0')))
                     or nextv.upper() in ['A', 'B', 'C', 'I', 'II', 'III'])
            if not has_index and not is_part_value(re_res.group(1)):
                return
            if not self.part:
                self.part = re_res.group(1)
            if has_index:
                self.part = "%s%s" % (self.part, nextv)
                tokens.get_next()
                self._index += 1
            self._last_token_type = "part"
            self._continue_flag = False
            # self._stop_name_flag = False

    def __init_year(self, token: str):
        """
        识别年份
        """
        if not self.name:
            return
        if not token.isdigit():
            return
        if len(token) != 4:
            return
        if not 1900 < int(token) < 2050:
            return
        if self.year:
            if self.en_name:
                self.en_name = "%s %s" % (self.en_name.strip(), self.year)
            elif self.cn_name:
                self.cn_name = "%s %s" % (self.cn_name, self.year)
        elif self.en_name and SEASON_SUFFIX_RE.search(self.en_name):
            # 如果匹配到年，且英文名结尾为Season，说明Season属于标题，不应在后续作为干扰词去除
            self.en_name += ' '
        self.year = token
        self._last_token_type = "year"
        self._continue_flag = False
        self._stop_name_flag = True

    def __init_resource_pix(self, token: str, tokens: Optional[Tokens] = None):
        """
        识别分辨率
        """
        if not self.name:
            return
        re_res = self._resources_pix_pattern.findall(token)
        if re_res:
            self._last_token_type = "pix"
            self._continue_flag = False
            self._stop_name_flag = True
            resource_pix = None
            for pixs in re_res:
                if isinstance(pixs, tuple):
                    pix_t = None
                    for pix_i in pixs:
                        if pix_i:
                            pix_t = pix_i
                            break
                    if pix_t:
                        resource_pix = pix_t
                else:
                    resource_pix = pixs
                # 显式像素行高（如 1080p/2160p）优先于此前暂存的模糊 2k/4k/8k 别名
                if resource_pix and (not self.resource_pix or self.resource_pix in ("2k", "4k", "8k")):
                    self.resource_pix = resource_pix.lower()
                    break
            if self.resource_pix \
                    and self.resource_pix.isdigit() \
                    and self.resource_pix[-1] not in 'kpi':
                self.resource_pix = "%sp" % self.resource_pix
        else:
            re_res = self._resources_pix_pattern2.search(token)
            if re_res:
                self._last_token_type = "pix"
                self._continue_flag = False
                self._stop_name_flag = True
                next_token = tokens.cur() if tokens else None
                if next_token and next_token.upper() in _PIX_REMASTER_FOLLOW_TOKENS:
                    return
                if not self.resource_pix:
                    self.resource_pix = re_res.group(1).lower()

    def __init_season(self, token: str, tokens: Optional[Tokens] = None):
        """
        识别季
        """
        re_res = self._season_pattern.findall(token)
        if re_res:
            self._last_token_type = "season"
            self.type = MediaType.TV
            self._stop_name_flag = True
            self._continue_flag = True
            for se in re_res:
                if isinstance(se, tuple):
                    se_t = None
                    for se_i in se:
                        if se_i and str(se_i).isdigit():
                            se_t = se_i
                            break
                    if se_t:
                        se = int(se_t)
                    else:
                        break
                else:
                    se = int(se)
                if self.begin_season is None:
                    self.begin_season = se
                    self.total_season = 1
                else:
                    if se > self.begin_season:
                        self.end_season = se
                        self.total_season = (self.end_season - self.begin_season) + 1
                        if self.isfile and self.total_season > 1:
                            self.end_season = None
                            self.total_season = 1
        elif token.isdigit():
            try:
                season_val = int(token)
            except ValueError:
                return
            if self._last_token_type == "SEASON" \
                    and self.begin_season is None \
                    and len(token) < 3:
                next_token = tokens.cur() if tokens else None
                if not (next_token and next_token.lower() in ("bit", "bits")):
                    self.begin_season = season_val
                    self.total_season = 1
                    self._last_token_type = "season"
                    self._stop_name_flag = True
                    self._continue_flag = False
                    self.type = MediaType.TV
                    # 消费了 Season N 季号后立即清除 en_name 末尾孤立的 "Season"，
                    # 避免后续遇年份或 SxxExx 时因 SEASON_SUFFIX_RE 尾空格保护残留 "Season"。
                    if self.en_name:
                        self.en_name = _TRAILING_SEASON_WORD_RE.sub("", self.en_name).strip() or None
        elif token.upper() == "SEASON" and self.begin_season is None:
            self._last_token_type = "SEASON"
        elif self.type == MediaType.TV and self.begin_season is None:
            self.begin_season = 1

    def _has_explicit_episode_range(self, begin: int, end: int) -> bool:
        """判断原标题中是否存在显式连字符/波浪号集数区间（如 S01E01-E03、S01E01-03）。"""
        for match in EXPLICIT_EPISODE_RANGE_RE.finditer(self._original_title_text or ""):
            if int(match.group(1)) == begin and int(match.group(2)) == end:
                return True
        return False

    def _has_episode_range_connector(self, begin: int, end: int) -> bool:
        """
        判断起始集与候选结束集之间在原标题中是否存在显式区间连接符（- / ~ / + / 至），
        防止紧跟在 SxxEyy 后的无连接符变体数字（如 S06E01 100 2026）被误吞为 end_episode。
        """
        text = self._original_title_text or ""
        if not text:
            return False
        if self._bare_digit_episode:
            pattern = rf"(?<![A-Za-z0-9])0*{begin}\s*[-~～–—+至]\s*0*{end}(?![0-9])"
        else:
            pattern = (
                rf"(?i)(?<![A-Za-z0-9])(?:S\d{{1,4}})?EP?0*{begin}"
                rf"\s*[-~～–—+至]\s*(?:S\d{{1,4}})?(?:EP?)?0*{end}(?![0-9])"
            )
        return bool(re.search(pattern, text))

    def _is_audio_channel_digit(self, token: str, next_token: Optional[str]) -> bool:
        """判断紧跟集号后的数字是否为 5.1/7.1/2.0 等声道标记而非结束集号。"""
        if token not in _AUDIO_CHANNEL_MAJOR_TOKENS or next_token not in _AUDIO_CHANNEL_MINOR_TOKENS:
            return False
        return bool(
            re.search(rf"(?<![0-9]){re.escape(token)}\.{re.escape(next_token)}(?![0-9])", self._original_title_text or "")
        )

    def _apply_explicit_episodes(
        self, token: str, re_res: Sequence[Union[str, tuple[str, ...]]]
    ) -> None:
        """
        写入显式季集正则匹配结果，并在匹配完整 SxxEyy/Exx 格式时覆盖此前裸数字启发式猜测。
        对单 token 内无连字符的离散多集列举（如 S01E01E03E05）保留离散集号列表并按实际集数计数。
        """
        if self._bare_digit_episode and self._explicit_episode_override_pattern.fullmatch(token):
            self.begin_episode = None
            self.end_episode = None
            self.total_episode = 0
            self._episode_list = None
            self._bare_digit_episode = False
        extracted: list[int] = []
        if _DISCRETE_MULTI_EP_TOKEN_RE.fullmatch(token):
            extracted = [int(ep) for ep in _SINGLE_EP_ITEM_RE.findall(token)]
        else:
            for se in re_res:
                if isinstance(se, tuple):
                    se_t = next((se_i for se_i in se if se_i and str(se_i).isdigit()), None)
                    if not se_t:
                        break
                    extracted.append(int(se_t))
                else:
                    extracted.append(int(se))
        if not extracted:
            return
        # 单词元离散多集列举（如 S01E01E03E05，不含范围连接符 '-' / '~' 且存在断档）
        if (
            self.begin_episode is None
            and len(extracted) >= 2
            and not re.search(r"[-~～–—]", token)
        ):
            unique_eps = sorted(set(extracted))
            if (
                len(unique_eps) >= 2
                and unique_eps[-1] - unique_eps[0] + 1 != len(unique_eps)
                and not (self.isfile and len(unique_eps) > 2)
            ):
                self.set_episode_list(unique_eps)
                return
        for se_val in extracted:
            if self.begin_episode is None:
                self.begin_episode = se_val
                self.total_episode = 1
            elif se_val > self.begin_episode:
                self.end_episode = se_val
                self.total_episode = (self.end_episode - self.begin_episode) + 1
                if (
                    self.isfile
                    and self.total_episode > 2
                    and not self._has_explicit_episode_range(self.begin_episode, se_val)
                ):
                    self.end_episode = None
                    self.total_episode = 1

    def __init_episode(self, token: str, tokens: Optional[Tokens] = None):
        """
        识别集
        """
        re_res = self._episode_pattern.findall(token)
        if re_res:
            self._last_token_type = "episode"
            self._continue_flag = False
            self._stop_name_flag = True
            self.type = MediaType.TV
            self._apply_explicit_episodes(token, re_res)
        elif token.isdigit():
            try:
                ep_val = int(token)
            except ValueError:
                return
            next_token = tokens.cur() if tokens else None
            if self._is_audio_channel_digit(token, next_token):
                return
            if (
                ep_val in RESOLUTION_EPISODE_NUMS
                and (
                    (next_token and next_token.lower() in ("p", "i"))
                    or is_resolution_token_in_title(self._original_title_text, ep_val)
                )
            ):
                return
            if self.begin_episode is not None \
                    and self.end_episode is None \
                    and len(token) < 5 \
                    and ep_val > self.begin_episode \
                    and self._last_token_type == "episode" \
                    and self._has_episode_range_connector(self.begin_episode, ep_val):
                self.end_episode = ep_val
                self.total_episode = (self.end_episode - self.begin_episode) + 1
                if (
                    self.isfile
                    and self.total_episode > 2
                    and not self._has_explicit_episode_range(self.begin_episode, ep_val)
                ):
                    self.end_episode = None
                    self.total_episode = 1
                self._continue_flag = False
                self.type = MediaType.TV
            elif self.begin_episode is None \
                    and 1 < len(token) < 4 \
                    and self._last_token_type not in _BARE_DIGIT_BLOCKED_PREV_TYPES \
                    and not (
                        self.resource_pix
                        or self.resource_type
                        or self.audio_encode
                        or self.video_encode
                    ) \
                    and token != self._unknown_name_str:
                self.begin_episode = ep_val
                self.total_episode = 1
                self._bare_digit_episode = True
                self._last_token_type = "episode"
                self._continue_flag = False
                self._stop_name_flag = True
                self.type = MediaType.TV
            elif self._last_token_type == "EPISODE" \
                    and self.begin_episode is None \
                    and len(token) < 5:
                self.begin_episode = ep_val
                self.total_episode = 1
                self._bare_digit_episode = False
                self._last_token_type = "episode"
                self._continue_flag = False
                self._stop_name_flag = True
                self.type = MediaType.TV
        elif token.upper() == "EPISODE":
            self._last_token_type = "EPISODE"

    @staticmethod
    def _combine_canonical_source(existing: str, incoming: str) -> str:
        """
        合并片源与 UHD/REMUX 修饰词并保持规范词序（UHD BluRay / BluRay REMUX / UHD BluRay REMUX）。
        """
        if not existing:
            return incoming
        if incoming == "UHD":
            if existing == "BluRay":
                return "UHD BluRay"
            if existing == "BluRay REMUX":
                return "UHD BluRay REMUX"
            return existing
        if incoming == "BluRay":
            if existing == "UHD":
                return "UHD BluRay"
            if existing == "REMUX":
                return "BluRay REMUX"
            return existing
        if incoming == "REMUX":
            if existing in ("BluRay", "UHD BluRay"):
                return f"{existing} REMUX"
            return existing
        return existing

    def __init_resource_type(self, token):
        """
        识别资源类型
        """
        if not self.name:
            return
        upper = token.upper()
        if upper == "DL" \
                and self._last_token_type == "source" \
                and self._last_token == "WEB":
            self._source = "WEB-DL"
            self._last_token = "DL"
            self._continue_flag = False
            return
        elif upper == "RAY" \
                and self._last_token_type == "source" \
                and self._last_token == "BLU":
            # Blu-Ray / UHD Blu-Ray / Blu-Ray REMUX 组合
            if self._source == "BLU":
                self._source = "BluRay"
            else:
                self._source = self._combine_canonical_source(self._source, "BluRay")
            self._last_token = "BLURAY"
            self._continue_flag = False
            return
        elif upper == "WEBDL":
            self._source = "WEB-DL"
            self._last_token_type = "source"
            self._last_token = "WEB-DL"
            self._continue_flag = False
            self._stop_name_flag = True
            return
        # BluRay / UHD BluRay REMUX 组合（兼容 BluRay REMUX UHD 与 BluRay UHD REMUX 任意词序）
        if upper == "REMUX" and self._source in ("BluRay", "UHD BluRay"):
            self._source = self._combine_canonical_source(self._source, "REMUX")
            self._last_token_type = "source"
            self._last_token = "REMUX"
            self._continue_flag = False
            self._stop_name_flag = True
            return
        elif upper == "BLURAY" and self._source in ("UHD", "REMUX"):
            self._source = self._combine_canonical_source(self._source, "BluRay")
            self._last_token_type = "source"
            self._last_token = "BLURAY"
            self._continue_flag = False
            self._stop_name_flag = True
            return
        elif upper == "UHD" and self._source in ("BluRay", "BluRay REMUX"):
            self._source = self._combine_canonical_source(self._source, "UHD")
            self._last_token_type = "source"
            self._last_token = "UHD"
            self._continue_flag = False
            self._stop_name_flag = True
            return
        # Dolby Vision / HDR Vivid 拆词合并，避免退化为孤立 Dolby 或倒序 Vivid HDR
        if upper == "VISION" \
                and self._last_token_type == "effect" \
                and self._last_token == "DOLBY":
            if self._effect and self._effect[-1].upper() == "DOLBY":
                self._effect.pop()
            if not any(item.casefold() == "dolby vision" for item in self._effect):
                self._effect.append("Dolby Vision")
            self._last_token = "DOLBY VISION"
            self._continue_flag = False
            self._stop_name_flag = True
            return
        if upper == "VIVID" \
                and self._last_token_type == "effect" \
                and self._last_token == "HDR":
            if self._effect and self._effect[-1].upper() == "HDR":
                self._effect.pop()
            if not any(item.casefold() == "hdrvivid" for item in self._effect):
                self._effect.append("HDRVivid")
            self._last_token = "HDRVIVID"
            self._continue_flag = False
            self._stop_name_flag = True
            return
        source_res = self._source_pattern.search(token)
        if source_res:
            self._last_token_type = "source"
            self._continue_flag = False
            self._stop_name_flag = True
            raw_source = source_res.group(1)
            canonical_source = _SOURCE_CANONICAL_MAP.get(raw_source.upper(), raw_source)
            if not self._source:
                self._source = canonical_source
            # 无论 self._source 是否已存在都更新 _last_token，防止 UHD Blu-ray 中 BLU 未刷新 _last_token 导致 RAY 失配
            self._last_token = raw_source.upper()
            return
        effect_res = self._effect_pattern.search(token)
        if effect_res:
            self._last_token_type = "effect"
            self._continue_flag = False
            self._stop_name_flag = True
            effect = effect_res.group(1)
            effect_upper = effect.upper()
            if effect_upper in ("DVHDR10+", "DVHDR10PLUS"):
                # 依次追加 DV 与 HDR10+，经末尾 reverse() 后输出 "HDR10+ DV"，与空格写法 "DV HDR10+" 对齐
                for part_eff in ("DV", "HDR10+"):
                    if not any(item.casefold() == part_eff.casefold() for item in self._effect):
                        self._effect.append(part_eff)
                self._last_token = "HDR10+"
                return
            if effect_upper == "2D+3D":
                effect = "3D"
            elif effect_upper == "DOLBYVISION":
                effect = "Dolby Vision"
            elif effect_upper == "HDRVIVID":
                effect = "HDRVivid"
            if not any(item.casefold() == effect.casefold() for item in self._effect):
                self._effect.append(effect)
            self._last_token = effect.upper()

    @staticmethod
    def _is_valid_single_platform_token(
        token: str,
        prev_token: Optional[str],
        next_token: Optional[str],
    ) -> bool:
        """
        校验单个流媒体平台候选词，避免普通英文词（It/Free/Play）或音频词（MA 5.1）误匹配。
        """
        upper = token.upper()
        expected_exact = _CASE_SENSITIVE_PLATFORM_TOKENS.get(upper)
        if expected_exact and token != expected_exact:
            return False
        if upper in _UPPERCASE_ONLY_PLATFORM_TOKENS and token != upper:
            return False
        if upper == "MA":
            if prev_token and prev_token.upper() in _AUDIO_PREFIX_FOR_MA:
                return False
            if next_token and next_token.isdigit():
                return False
        return True

    def __init_web_source(self, token: str, tokens: Tokens, streaming_platforms: StreamingPlatforms):
        """
        识别流媒体平台（仅在进入元数据区且紧邻 WEB-DL/WEBRip 之前触发）。
        """
        if not self.name or self.web_source:
            return
        if not self._stop_name_flag \
                and not self.year \
                and not self.resource_pix \
                and not self.resource_type \
                and self.begin_season is None \
                and self.begin_episode is None:
            return

        current_idx = self._index - 1
        prev_token = tokens.prev()
        next_token = tokens.cur()

        def _is_followed_by_web(after_idx: int) -> bool:
            if 0 <= after_idx < len(tokens.tokens):
                follow = tokens.tokens[after_idx]
                return bool(follow and follow.upper() in _WEB_SOURCE_FOLLOW_TOKENS)
            return False

        if (
            self._is_valid_single_platform_token(token, prev_token, next_token)
            and streaming_platforms.is_streaming_platform(token)
            and _is_followed_by_web(current_idx + 1)
        ):
            self.web_source = streaming_platforms.get_streaming_platform_name(token)
            self._continue_flag = False
            return

        for adjacent_token, is_next in [(prev_token, False), (next_token, True)]:
            if not adjacent_token:
                continue
            after_idx = current_idx + 2 if is_next else current_idx + 1
            if not _is_followed_by_web(after_idx):
                continue
            for separator in [" ", "-"]:
                combined_token = (
                    f"{token}{separator}{adjacent_token}"
                    if is_next
                    else f"{adjacent_token}{separator}{token}"
                )
                if streaming_platforms.is_streaming_platform(combined_token):
                    self.web_source = streaming_platforms.get_streaming_platform_name(combined_token)
                    if is_next:
                        tokens.get_next()
                        self._index += 1
                    self._continue_flag = False
                    return

    def __init_video_encode(self, token: str, tokens: Optional[Tokens] = None):
        """
        识别视频编码
        """
        if not self.name:
            return
        if not self.year \
                and not self.resource_pix \
                and not self.resource_type \
                and self.begin_season is None \
                and not self.begin_episode:
            return
        re_res = self._video_encode_pattern.search(token)
        if re_res:
            self._continue_flag = False
            self._stop_name_flag = True
            self._last_token_type = "videoencode"
            if not self.video_encode:
                if re_res.group(2):
                    self.video_encode = re_res.group(2).upper()
                elif re_res.group(3):
                    self.video_encode = re_res.group(3).lower()
                else:
                    self.video_encode = re_res.group(1).upper()
                self._last_token = self.video_encode
            elif self.video_encode == "10bit":
                if re_res.group(2):
                    codec = re_res.group(2).upper()
                elif re_res.group(3):
                    codec = re_res.group(3).lower()
                else:
                    codec = re_res.group(1).upper()
                self.video_encode = f"{codec} 10bit"
                self._last_token = codec
        elif token.upper() in ['H', 'X']:
            # 仅当后继为 264/265 时消费孤立 H/X，避免劫持 DTS-X 的 X 音轨标记
            next_token = tokens.cur() if tokens else None
            if next_token in ("264", "265"):
                self._continue_flag = False
                self._stop_name_flag = True
                self._last_token_type = "videoencode"
                self._last_token = token.upper() if token.upper() == "H" else token.lower()
        elif token in ["264", "265"] \
                and self._last_token_type == "videoencode" \
                and self._last_token.upper() in ('H', 'X'):
            codec = "%s%s" % (self._last_token, token)
            if self.video_encode == "10bit":
                self.video_encode = f"{codec} 10bit"
            else:
                self.video_encode = codec
            self._last_token = codec
            self._continue_flag = False
        elif token.isdigit() \
                and self._last_token_type == "videoencode" \
                and self._last_token in ['VC', 'MPEG']:
            codec = "%s%s" % (self._last_token, token)
            if self.video_encode == "10bit":
                self.video_encode = f"{codec} 10bit"
            else:
                self.video_encode = codec
            self._last_token = codec
            self._continue_flag = False
        elif token.upper() == "10BIT":
            self._last_token_type = "videoencode"
            if not self.video_encode:
                self.video_encode = "10bit"
            elif "10bit" not in self.video_encode.lower():
                self.video_encode = f"{self.video_encode} 10bit"

    def __init_video_bit(self, token: str):
        """
        识别视频位深。
        """
        if not self.name:
            return
        if not self.year \
                and not self.resource_pix \
                and not self.resource_type \
                and self.begin_season is None \
                and not self.begin_episode:
            return
        video_bit = self.extract_video_bit(token)
        if not video_bit:
            return
        self._continue_flag = False
        self._stop_name_flag = True
        self._last_token_type = "videobit"
        if not self.video_bit:
            self.video_bit = video_bit

    def __init_audio_encode(self, token: str):
        """
        识别音频编码
        """
        if not self.name:
            return
        if not self.year \
                and not self.resource_pix \
                and not self.resource_type \
                and self.begin_season is None \
                and not self.begin_episode:
            return
        re_res = self._audio_encode_pattern.search(token)
        if re_res:
            self._continue_flag = False
            self._stop_name_flag = True
            self._last_token_type = "audioencode"
            self._last_token = re_res.group(1).upper()
            if not self.audio_encode:
                self.audio_encode = re_res.group(1)
            else:
                if self.audio_encode.upper() == "DTS":
                    self.audio_encode = "%s-%s" % (self.audio_encode, re_res.group(1))
                else:
                    self.audio_encode = "%s %s" % (self.audio_encode, re_res.group(1))
        elif token.upper() == "X" \
                and self._last_token_type == "audioencode" \
                and self.audio_encode \
                and self.audio_encode.upper() == "DTS":
            self._continue_flag = False
            self._stop_name_flag = True
            self.audio_encode = f"{self.audio_encode}-X"
            self._last_token = "DTS-X"
        elif token.isdigit() \
                and self._last_token_type == "audioencode":
            if self.audio_encode:
                if self._last_token.isdigit():
                    self.audio_encode = "%s.%s" % (self.audio_encode, token)
                elif self.audio_encode[-1].isdigit() and not self._last_token.endswith(("AC3", "MP2", "MP3")):
                    self.audio_encode = "%s %s.%s" % (self.audio_encode[:-1], self.audio_encode[-1], token)
                else:
                    self.audio_encode = "%s %s" % (self.audio_encode, token)
            self._last_token = token

    def __init_fps(self, token: str):
        """
        识别帧率
        """
        if not self.name:
            return

        re_res = self._fps_pattern.search(token)
        if re_res:
            self._continue_flag = False
            self._stop_name_flag = True
            self._last_token_type = "fps"
            # 提取帧率数值
            fps_value = None
            if re_res.group(1):  # FPS格式
                fps_value = re_res.group(1)
            
            if fps_value and fps_value.isdigit():
                # 只存储纯数值
                self.fps = int(fps_value)
                self._last_token = f"{self.fps}FPS"

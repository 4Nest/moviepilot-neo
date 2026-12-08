"""
识别并规范化影视/综艺标题与副标题中的内容变体标识（如加更、纯享、抢鲜、花絮等）。

内容变体表示独立内容体（而非同一正片的不同画质、码率或字幕洗版），用于：
1. 在 ``latest`` / ``always`` 覆盖模式下按 ``(season, episode, part, content_variant)`` 隔离版本清理与防误覆；
2. 向重命名模板暴露 ``{{variant}}`` 变量；
3. 在订阅选种过滤与入库同步中默认隔离衍生单期，防止污染正片订阅的已入库集号与缺集统计。
"""

import re
from collections.abc import Callable, Iterable
from dataclasses import dataclass
from functools import lru_cache
from typing import Any, Optional

import regex as regex_lib

from app.schemas.subscribe import has_regex_redos_risk
from app.utils.singleton import Singleton

try:
    from re import _parser as _re_parser  # type: ignore[attr-defined]
except ImportError:  # pragma: no cover - Python < 3.11 fallback
    import sre_parse as _re_parser  # type: ignore[no-redef]

_MAX_VARIANT_RULE_LENGTH = 2000
_MAX_UNBOUNDED_WILDCARDS = 4
_REGEX_LIB_TIMEOUT_SECONDS = 0.05
_REGEX_LIB_NESTED_QUANTIFIER_RE = re.compile(
    r"\([^()]*(?:[+*]|\{\d*,\d*\})[^()]*\)\s*(?:[+*]|\{\d*,\d*\})"
)
_REGEX_LIB_WILDCARD_RE = re.compile(r"(?<!\\)(?:\.|\\(?:w|W|s|S|d|D)|\[[^\]]+\])(?:[+*]|\{\d*,\d*\})")

# 匹配形如 Pure@HDSWEB、Nest@ADWeb 的子制作组标记，避免把组名前缀误判为内容变体。
_AT_GROUP_RE = re.compile(r"[^\s.\-\[\]()【】（）/\\]+@[^\s.\-\[\]()【】（）/\\]+")

# 英文内容变体候选词根，供 C 级子串快速预检短路（95%+ 普通影视标题约 1us 内跳过英文正则扫描）。
_EN_VARIANT_HINTS: tuple[str, ...] = (
    "plus",
    "preview",
    "pure",
    "extra",
    "immersive",
    "gathering",
    "viewing",
    "warm",
    "vlog",
    "benefit",
    "bonus",
    "uncut",
    "vip",
    "member",
    "open",
    "peek",
    "first",
    "coming",
    "fancam",
    "side",
    "egg",
    "behind",
    "backstage",
    "making",
    "special",
    "planning",
    "program",
    "compilation",
    "highlight",
    "essence",
    "binge",
    "watch",
    "pilot",
    "prologue",
    "diary",
    "podcast",
    "documentary",
    "record",
    "moments",
    "handpick",
    "broadcast",
    "tape",
    "live",
)


def _has_en_variant_hint(text: str) -> bool:
    """
    使用 CPython 原生 C 子串搜索做快速预检，过滤不含英文变体词根的普通标题。

    :param text: 待预检的标题文本
    :return: 是否包含任意英文内容变体候选词根
    """
    low = text.lower()
    return any(hint in low for hint in _EN_VARIANT_HINTS)


# 定位首个季集标记（S01E01 / S2026E04 / S01E01-E02 / S10 / EP04 等），
# 捕获组 ``se`` 精确停在数字末尾，不吞并后续紧贴变体首字母（如 S01E04Preview / S02E05VIP）。
_SE_ANCHOR_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])"
    r"(?P<se>S\d{1,4}(?:[\s._\-]?EP?\d{1,4}(?:[\s._\-]*E?\d{1,4})*)?|EP?\d{1,4})"
    r"(?=$|[\s.\-_\]】)）A-Za-z])",
    re.IGNORECASE | re.ASCII,
)

# 位于标题任意位置（含季集之前）均安全的高确定性多词英文衍生短语。
_EN_MULTIWORD_PHRASES = (
    r"Extra[\s._\-]+Version|"
    r"Plus[\s._\-]+Version|"
    r"Pure[\s._\-]+Version|"
    r"Advanced[\s._\-]+Bonus[\s._\-]+Scene|"
    r"Viewing[\s._\-]+Room|"
    r"Backstage[\s._\-]+Tour|"
    r"First[\s._\-]+Look|"
    r"Side[\s._\-]+Story|"
    r"Behind[\s._\-]+the[\s._\-]+Scenes|"
    r"Making[\s._\-]+Of|"
    r"Bonus[\s._\-]+Disc"
)

_PHRASE_EN_VARIANT_RE = re.compile(
    rf"(?:^|[\s.\-_\[【(（])(?P<token>{_EN_MULTIWORD_PHRASES})(?=$|[\s.\-_\]】)）])",
    re.IGNORECASE | re.ASCII,
)

# 季集之后的高置信英文变体词（在切片 cleaned[tail_start:] 上匹配，确保 ^ 兼容 S01E04Preview 紧贴写法）。
_POST_SE_EN_HIGH_CONF_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])"
    r"(?P<token>"
    rf"{_EN_MULTIWORD_PHRASES}|"
    r"Warm[\s._\-]?Up|"
    r"Immersive|"
    r"Gathering|"
    r"Preview|"
    r"Benefit|"
    r"Bonus|"
    r"Extra|"
    r"Uncut|"
    r"Plus|"
    r"Pure|"
    r"Vlog|"
    r"Backstage|"
    r"Fancam"
    r")(?=$|[\s.\-_\]】)）])",
    re.IGNORECASE | re.ASCII,
)

# 季集之后的通用英文变体单词：仅当其后紧跟 4 位年份、分辨率、常见来源/编码或结尾时命中，
# 避免误伤欧美剧单集名（如 The.Lincoln.Lawyer.S03E02.Special.Circumstances.2160p）。
_POST_SE_CONTEXT_TAIL = (
    r"(?:"
    r"(?:[\]】)）]*|\.(?:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|iso|rmvb))$"
    r"|"
    r"[\s.\-_\[【(（]+(?:"
    r"(?:19|20)\d{2}"
    r"|(?:480|576|720|1080|1440|2160|4320)[pi]"
    r"|[248]K"
    r"|WEB[\s._\-]?(?:DL|Rip)?"
    r"|HDTV|Blu[\s._\-]?Ray|BDRip|REMUX"
    r"|MGTV|iQIYI|IQ|TX|YK|Viu|MyTVSuper"
    r"|H\.?26[45]|x26[45]|HEVC|AVC|HDR\d*|HDR10\+?|SDR|HLG|EDR|\d+fps"
    r")(?=$|[\s.\-_\]】)）])"
    r")"
)

_POST_SE_EN_CONTEXTUAL_RE = re.compile(
    r"^(?:[\s.\-_\[【(（]*)"
    r"(?P<token>"
    r"Documentary|Compilation|Highlights|Highlight|Broadcast|Planning|"
    r"Prologue|Handpick|Special|Program|Essence|Opening|Moments|Podcast|"
    r"Coming|Member|Record|Watch|Binge|Pilot|Diary|SVIP|Open|Peek|Tape|Live|Eggs|Egg|VIP"
    r")"
    rf"(?={_POST_SE_CONTEXT_TAIL})",
    re.IGNORECASE | re.ASCII,
)

# 结构化槽位上下文护栏：仅在华语综艺/发布组上下文启用自由槽位，显式排除欧美平台与欧美制作组。
_CHINESE_CHAR_RE = re.compile(r"[\u4e00-\u9fff]")
_SLOT_WESTERN_CONTEXT_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:"
    r"AMZN|NF|DSNP|ATVP|HULU|PBS|CBC|ITV|ITVX|DISC|"
    r"RAWR|NTb|FLUX|BTN|DARKFLiX|EDITH|PCOK|HMAX|PMTP|ALL4|BBC|SAiNT|ZdS|"
    r"TEPES|SMURF|VARYG|CMRG|EVO|EPSiLON|DON|CtrlHD|FraMeSToR|Kitsune|"
    r"Netflix|Amazon|Disney|Hulu|Peacock|Paramount|Showtime|HBOMax|Apple[\s._\-]TV"
    r")(?![A-Za-z0-9])",
    re.IGNORECASE | re.ASCII,
)
_SLOT_WESTERN_CASE_SENSITIVE_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:TEN|iP)(?![A-Za-z0-9])",
    re.ASCII,
)
# 华语流媒体平台（强华语语境，区别于综合/蓝光压制组）
_ZH_PLATFORM_CONTEXT_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:"
    r"MGTV|iQIYI|IQ|TX|YK|YOUKU|MyTVSuper|MyTVS|friDay|Bilibili|Bili|Viu|WeTV|MIGU|LETV|SOHU|CCTV"
    r")(?![A-Za-z0-9])",
    re.IGNORECASE | re.ASCII,
)
# 华语综艺 WEB 发布组（显式移出 BeiTai/WiKi/FRDS/CMCT/Audies/ADE 等国内蓝光/综合压制组，
# 防止纯英文欧美剧 BluRay 单集名 Pilot/Special/Live 绕过年份保护）
_ZH_WEB_GROUP_CONTEXT_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:"
    r"ADWeb|UBWEB|OurTV|QHstudIo|HDSWEB|HHWEB|AilMWeb|MWeb|CHDWEB|PTHweb|CMCTV|"
    r"PTerWEB|FROGWeb|ZmWeb|AGSVWEB|HDHWEB|HDPTWeb|HaresWeb|SharkWEB"
    r")(?![A-Za-z0-9])",
    re.IGNORECASE | re.ASCII,
)
# 显式蓝光/光盘来源（纯英文无中文/无华语平台下的 BluRay 不可绕过欧美单集名年份保护）
_BLURAY_SOURCE_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:Blu[\s._\-]?Ray|BDRip|BDRemux|BDMV)(?![A-Za-z0-9])",
    re.IGNORECASE | re.ASCII,
)
# 欧美剧高危单集名词（非华语语境下须紧跟 4 位年份才视为综艺变体，防止 Pilot/Live/Special 单集名误杀）
_WESTERN_RISKY_CONTEXT_VARIANTS: frozenset[str] = frozenset({"Pilot", "Live", "Special"})
_FOLLOWED_BY_YEAR_RE = re.compile(
    r"^[\s.\-_\]】)）\[【(（]+(?:19|20)\d{2}(?=$|[\s.\-_\]】)）])",
    re.ASCII,
)
# 校验 Plus/Pure/Extra 后是否紧跟普通英文单词（如 Plus.One / Pure.Evil / Extra.Credit）
_NEXT_EN_WORD_RE = re.compile(
    r"^[\s._]+(?P<word>[A-Za-z]+)(?=$|[\s.\-_\]】)）])",
    re.ASCII,
)
_MEDIA_OR_SUB_EXT_TOKENS: frozenset[str] = frozenset({
    "mkv", "mp4", "ts", "m2ts", "avi", "mov", "wmv", "flv", "webm", "strm", "iso", "rmvb",
    "ass", "srt", "ssa", "sup", "vtt", "sub",
})
_TECH_BEFORE_VARIANT_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:"
    r"(?:19|20)\d{2}|(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K|"
    r"WEB[\s._\-]?(?:DL|Rip)?|HDTV|UHDTV|Blu[\s._\-]?Ray|BDRip|REMUX|"
    r"H\.?26[45]|x\.?26[45]|HEVC|AVC|AV1|VP9|HDR\d*|DV|DoVi|HLG|SDR|\d{1,2}bits?|\d{2,3}fps|"
    r"AAC|DDP|DTS|FLAC|AC3|TrueHD|PCM|MP2|OPUS"
    r")(?![A-Za-z0-9])",
    re.IGNORECASE | re.ASCII,
)

# 结构化槽位识别：SxxExx 后紧跟（允许无空格紧贴英文字母，如 S01E22Friend Night）1~3 个非技术短词 + 4 位年份 + 技术标记，
# 仅在华语综艺上下文捕获节目专属衍生栏目名（如 Friend Night / Airport / Islander / Wish / 100）。
_STRUCTURED_SLOT_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])"
    r"S\d{1,4}E\d{1,4}(?:[\s._\-]*E?\d{1,4})*(?!\d)"
    r"(?:[\s._\-]+(?P<slot_sep>[A-Za-z0-9][A-Za-z0-9\s._\-]{0,31}?)|(?P<slot_tight>[A-Za-z][A-Za-z0-9\s._\-]{0,31}?))"
    r"[\s._\-]+"
    r"(?:19|20)\d{2}"
    r"[\s._\-]+"
    r"(?:2160p|1080[pi]|720[pi]|4K|WEB[\s._\-]?(?:DL|Rip)|HDTV|Blu[\s._\-]?Ray|"
    r"MGTV|iQIYI|IQ|TX|YK|Viu|MyTVSuper|HDR\d*|HDR10\+?|H\.?26[45]|x26[45]|HEVC|AVC)"
    r"(?=$|[\s.\-_\]】)）])",
    re.IGNORECASE | re.ASCII,
)

# 已重命名中文剧集/综艺文件路径的自由槽位反解析（防 latest 误删已重命名的槽位变体文件）：
# 仅匹配含中文且 SxxEyy 后紧跟 " - <VariantToken>" 并以 " - " / 扩展名 / 行尾结束的形态；
# 仅放行内置词典词、多词驼峰合并词（>=2 段如 FriendNight）、已知综艺自由槽位白名单及短纯数字（如 100），
# 严禁对任意单英文词（如中文剧名 + TMDB 英文单集名 Secrets/Ozymandias/Fly/Blackwater）误判为变体。
_RENAMED_ZH_SLOT_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])"
    r"S\d{1,4}E\d{1,4}(?:[\s._\-]*E?\d{1,4})*(?!\d)"
    r"\s+-\s+\[?"
    r"(?P<token>[A-Z][a-z]+(?:[A-Z][a-z0-9]+|[0-9]+)*|[1-9]\d{0,2})"
    r"\]?"
    r"(?=\s+-\s+|[\s._]+\[?(?:"
    r"(?:19|20)\d{2}"
    r"|(?:480|576|720|1080|1440|2160|4320)[pi]"
    r"|[248]K"
    r"|WEB[\s._\-]?(?:DL|Rip)?"
    r"|HDTV|Blu[\s._\-]?Ray|BDRip|REMUX"
    r"|MGTV|iQIYI|IQ|TX|YK|YOUKU|Viu|MyTVSuper|Bilibili"
    r"|H\.?26[45]|x26[45]|HEVC|AVC|HDR\d*|HDR10\+?|DV|DoVi|SDR|HLG"
    r"|AAC|DDP|DTS|FLAC|AC3|\d+fps|\d+bit"
    r")(?=$|[\s.\-_\]】)）])"
    r"|\.(?:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|iso|rmvb)$|$)",
    re.ASCII,
)
# Neo 模板末尾 `[Variant]` 后继段白名单：覆盖精简默认、媒体库推荐与完整规格版 `collector` 全部合法后继
# （全称/简写平台、技术词、直连制作组 `-<Group>`、分片 `-PartN`、字幕语言后缀与扩展名/行尾）。
_COLLECTOR_TECH_TAIL = (
    r"WEB(?:[\s._\-]?(?:DL|Rip))?|UHDTV|HDTV|UHD|Blu(?:[\s._\-]?Ray)?|BDRip|BDRemux|BD|"
    r"DVDRip|DVD|HDRip|TVRip|SDTV|HDDVD|REMUX|DIY|"
    r"H\.?26[45]|x\.?26[45]|HEVC|AVC|AV1|VP9|VC-?1|MPEG-?[24]?|Xvid|DivX|AVS[23+]|"
    r"HDR\d*(?:\+|Plus|P|Vivid)?|HLG|SDR|EDR|VIVID|DV|DoVi|Dolby|3D|HQ|REPACK|\d{1,2}bits?|\d{2,3}fps|"
    r"AAC\d*|AC3|EAC3|DDPA?\d*|DD\+?\d*|DTS(?:-?HD)?|HDMA|TrueHD|Atmos|LPCM|PCM|FLAC|MP[23]\d*|OPUS|Vorbis|ALAC|AV[3S]A|\dAudios?"
)
_COLLECTOR_PLATFORM_TAIL = (
    r"MGTV|iQIYI|IQ|TX|YK|YOUKU|WeTV|Bilibili|Bili|BLBL|MIGU|LETV|SOHU|CCTV|Viu|MyTVSuper|MyTVS|"
    r"friDay|KKTV|ofiii|LiTV|MyVideo|Hami(?:\s+Video)?|meWATCH|CATCHPLAY\+?|LINE\s+TV|TVING|Wavve|"
    r"Abema|Crunchyroll|CR|HIDIVE|Funimation|U-NEXT|B-Global|Baha|AT-X|ADN|FOD|DMM|TVer|Vidio|Lemino|Laftel|Wakanim|Kocowa|"
    r"NF|Netflix|AMZN|Amazon|DSNP|Disney\+?(?:\s+MENA|\s+Networks)?|ATVP|Apple[\s.]TV\+?|iTunes|iT|"
    r"PMTP|Paramount\+?(?:\s+Network)?|HMAX|HBO(?:\s+GO)?|Max|HULU(?:\s+Networks)?|PCOK|Peacock|"
    r"SKST|SkyShowtime|SHO|Showtime|STAN|STZ|STARZ|CRAV|Crave|ALL4|Channel\s+[45]|BBC(?:\s+iPlayer)?|iP|"
    r"ITVX?|PBS(?:\s+KIDS)?|CBC(?:\s+Gem)?|CTV|CBS|NBC|FOX|CW|The\s+CW|ABC|AMC|TNT|TBS|USA\s+Network|"
    r"SyFy|Lifetime|Hallmark|BravoTV|History\s+Channel|Discovery(?:\+|[\s.]Channel|[\s.]Velocity)?|DISC|DSCP|"
    r"National\s+Geographic|Animal\s+Planet|Travel\s+Channel|Food\s+Network|Cooking\s+Channel|"
    r"Google\s+Play|YouTube|Vimeo|Roku|Plex|TubiTV|Pluto\s+TV|Shudder|Mubi|Criterion\s+Channel|"
    r"Bravia\s+Core|Movies\s+Anywhere|Microsoft\s+Store|Hotstar|JioHotstar|JioCinema|ZEE5|"
    r"Rakuten(?:\s+TV|\s+Viki)?|Viki|Viaplay|Canal\+?|Movistar(?:\s+Plus\+?)?|Arte|Joyn|RTL\+?|ZDF|ARD|SVT|"
    r"TV\s?2|TV4|TVNZ|UKTV|BritBox|France\.tv|Ici\s+TOU\.TV|Star\+?|OSN\+?|Shahid|ViX|Globoplay|Watcha|"
    r"OnDemandKorea|Dropout|Nebula|Curiosity\s+Stream|Kanopy|fuboTV|Freeform|Adult\s+Swim|Comedy\s+Central|"
    r"Nickelodeon|Boomerang|Spike|Oxygen|Viceland|EPIX|Cinemax|ESPN|CNN\+?|CNBC|MSNBC|SBS|10Play|9Now|7plus|"
    r"Now(?:\s+E|Player)?|Foxtel\s+Now|Binge|Crackle|DailyWire\+?|Kaleidescape|A&E"
)
_RENAMED_BRACKET_SUB_AND_EXT_TAIL = (
    r"(?:-(?i:Part|CD|Disc|DVD)(?:\d+|[ABC]|I{1,3}))?"
    r"(?:(?:\.(?i:chs|cht|sc|tc|chi|zho|zh(?:[-_](?:hans|hant|cn|tw|hk|sg))?|en(?:[-_](?:us|gb))?|eng|ja|jpn|ko|kor|forced|default|sdh))*"
    r"\.(?i:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|iso|rmvb|ass|srt|ssa|sup|vtt|sub))?$"
)
# Neo 模板反解析：匹配中英文路径 `SxxExx (- [?2160p]?)? [Variant](.<platform/tech>|-<Group>|-PartN)?.ext` 末尾独立方括号变体。
_RENAMED_ZH_BRACKET_TAIL_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])"
    r"(?i:S\d{1,4}E\d{1,4}(?:[\s._\-]*E?\d{1,4})*)(?!\d)"
    r"(?:\s+-\s+\[?(?i:(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K)\]?\s+|\s+-\s+|\s+)"
    r"\["
    r"(?P<token>[^\[\]【】/\\:*?\"<>|]{1,32})"
    r"\]"
    rf"(?=(?:[\s._]+(?i:{_COLLECTOR_TECH_TAIL}|{_COLLECTOR_PLATFORM_TAIL})(?=$|[\s.\-_\]】)）]))"
    rf"|(?:\.[A-Za-z0-9 &+'\-éëÉ.]{1,32}\.(?i:{_COLLECTOR_TECH_TAIL})(?=$|[\s.\-_\]】)）]))"
    rf"|(?:-(?:[^\s/\\.\[\]]*)?{_RENAMED_BRACKET_SUB_AND_EXT_TAIL})"
    rf"|(?:{_RENAMED_BRACKET_SUB_AND_EXT_TAIL}))",
)
_RENAMED_MULTIWORD_CAMEL_RE = re.compile(r"^[A-Z][a-z]+(?:[A-Z][a-z0-9]+)+$", re.ASCII)
_RENAMED_TITLECASE_WORD_RE = re.compile(r"^[A-Z][a-z]{2,31}(?:-[A-Z][a-z]{1,31})*$", re.ASCII)
_RENAMED_ZH_KNOWN_SLOTS: frozenset[str] = frozenset({
    "airport",
    "islander",
    "loading",
    "wish",
    "party",
    "cooking",
    "face",
    "club",
    "room",
    "weekend",
    "sunset",
    "travel",
    "chat",
    "meet",
    "meetup",
    "galaxy",
    "drama",
})
_RENAMED_SLOT_GROUP_EXCLUDED: frozenset[str] = frozenset({
    "ani",
    "audies",
    "adweb",
    "ade",
    "agsvweb",
    "ailmweb",
    "beitai",
    "btn",
    "chdbits",
    "chdweb",
    "cmct",
    "cmctv",
    "cmrg",
    "ctrlhd",
    "doa",
    "don",
    "dream",
    "edith",
    "epsilon",
    "evo",
    "flux",
    "framestor",
    "frds",
    "frogweb",
    "hares",
    "haresweb",
    "hdchina",
    "hdhome",
    "hdhweb",
    "hdptweb",
    "hdsky",
    "hdsweb",
    "hhweb",
    "hysub",
    "kitsune",
    "ktxp",
    "lilith-raws",
    "lolihouse",
    "mce",
    "mingy",
    "mweb",
    "nc-raws",
    "nekomoe kissaten",
    "ngb",
    "nogroup",
    "ntb",
    "ourbits",
    "ourtv",
    "panda",
    "pandamoon",
    "playweb",
    "pter",
    "pterweb",
    "pthome",
    "pthweb",
    "putao",
    "qhstudio",
    "rawr",
    "shark",
    "sharkweb",
    "smurf",
    "subsplease",
    "sweetsub",
    "taengoo",
    "tepes",
    "tlf",
    "toonshub",
    "ttg",
    "ubweb",
    "varyg",
    "vcb",
    "vcb-studio",
    "wiki",
    "zmweb",
    "zone",
    "织梦字幕组",
    "枫叶字幕组",
    "猎户手抄部",
    "喵萌奶茶屋",
    "漫猫字幕社",
    "霜庭云花sub",
    "北宇治字幕组",
    "氢气烤肉架",
    "云歌字幕组",
    "萌樱字幕组",
    "极影字幕社",
    "悠哈璃羽字幕社",
    "❀拨雪寻春❀",
    "樱都字幕组",
    "桜都字幕组",
})
_RENAMED_EPISODE_TITLE_EXCLUDED: frozenset[str] = frozenset({
    "secrets",
    "ozymandias",
    "fly",
    "blackwater",
    "kassa",
    "system",
    "untitled",
    "unknown",
})
_NON_ASCII_BRACKET_NOISE_UNIT = (
    r"(?:(?:简|簡|繁)(?:体|體|中|日|英|繁)?|中日|中英|简英|繁英|简日|繁日|双语|雙語|多语|多語|"
    r"字幕|中字|无字|無字|内封|內封|内嵌|內嵌|外挂|外掛|官译|官譯|特效|"
    r"中文|日文|英文|韩文|韓文|日语|日語|英语|英語|韩语|韓語|粤语|粵語|国语|國語|国粤|國粵|国英|國英|"
    r"国配|國配|台配|粤配|粵配|日配|音轨|音軌|原声|原聲|生肉|熟肉|"
    r"正片|完结|完結|全集|合集|连载|連載|连载中|更新中|高码|高碼|高码率|高碼率|无水印|無水印|"
    r"蓝光|藍光|原盘|原盤|杜比|全景声|全景聲|无损|無損|压制|壓制|重制|重製|修复|修復|"
    r"未删减|未刪減|删减|刪減|国版|國版|港版|台版|日版|美版|英版|欧版|歐版|韩版|韓版)"
)
_NON_ASCII_BRACKET_NOISE_RE = re.compile(
    rf"^(?:{_NON_ASCII_BRACKET_NOISE_UNIT}(?:[\s/&+_·\-]*{_NON_ASCII_BRACKET_NOISE_UNIT})*"
    r"|.*(?:字幕组|字幕組|字幕社|压制组|壓制組|汉化组|漢化組|制作组|製作組|手抄部|奶茶屋|烤肉架)"
    r"|[第全共]\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話期幕])$"
)

_SLOT_SPLIT_RE = re.compile(r"[\s._\-]+", re.ASCII)
_SLOT_EXCLUDED_TOKENS: frozenset[str] = frozenset({
    "complete",
    "repack",
    "proper",
    "rerip",
    "internal",
    "hybrid",
    "multi",
    "dual",
    "end",
    "fin",
    "final",
    "extended",
    "remastered",
    "directors",
    "director",
    "cut",
    "theatrical",
    "unrated",
    "imax",
    "criterion",
    "hdr",
    "hdr10",
    "hdr10p",
    "hdr10plus",
    "hdrvivid",
    "vivid",
    "dovi",
    "dv",
    "dolby",
    "vision",
    "hlg",
    "sdr",
    "edr",
    "hq",
    "hevc",
    "avc",
    "av1",
    "vp9",
    "x264",
    "x265",
    "h264",
    "h265",
    "10bit",
    "8bit",
    "12bit",
    "60fps",
    "50fps",
    "30fps",
    "24fps",
    "25fps",
    "120fps",
    "web",
    "webdl",
    "webrip",
    "hdtv",
    "bluray",
    "bdrip",
    "remux",
    "uhd",
    "4k",
    "2k",
    "8k",
    "2160p",
    "1080p",
    "1080i",
    "720p",
    "576p",
    "480p",
    "aac",
    "ac3",
    "eac3",
    "ddp",
    "dd",
    "dts",
    "dtshd",
    "truehd",
    "atmos",
    "flac",
    "lpcm",
    "opus",
    "mp3",
    "mgtv",
    "iqiyi",
    "iq",
    "tx",
    "yk",
    "youku",
    "tencent",
    "bili",
    "bilibili",
    "bglobal",
    "viu",
    "mytvsuper",
    "nf",
    "netflix",
    "amzn",
    "amazon",
    "dsnp",
    "disney",
    "atvp",
    "apple",
    "hmax",
    "max",
    "hbomax",
    "hulu",
    "pmtp",
    "paramount",
    "pcok",
    "peacock",
    "stan",
    "crav",
    "kktv",
    "friday",
    "tving",
    "wavve",
    "coupang",
    "abema",
    "cr",
    "crunchyroll",
    "adn",
    "hidive",
    "tvb",
    "cctv",
    "btv",
    "zjtv",
    "hntv",
    "jstv",
    "dftv",
    "it",
    "itunes",
    "ma",
    "v2",
    "v3",
    "v4",
    "dub",
    "sub",
    "subbed",
    "chs",
    "cht",
    "eng",
    "jpn",
    "kor",
    "raw",
    "raws",
    "diy",
    "sample",
    "ova",
    "oad",
    "ncop",
    "nced",
    "part",
    "pt",
    "cd",
    "dvd",
    "disc",
    "disk",
    "vol",
    "season",
    "episode",
    "fps",
    "bit",
    "bits",
    "hi10",
    "hi10p",
    "ma10",
    "ma10p",
    "fhd",
    "qhd",
    "hd",
    "sd",
    "3d",
    "dl",
    "blu",
    "ray",
    "uhdtv",
    "dvdrip",
    "hdrip",
    "tvrip",
    "sdtv",
    "real",
    "batch",
    "limited",
    "sync",
    "fixed",
    "fix",
    "monday",
    "tuesday",
    "wednesday",
    "thursday",
    "saturday",
    "sunday",
    "mon",
    "tue",
    "tues",
    "wed",
    "thu",
    "thur",
    "thurs",
    "fri",
    "sat",
    "sun",
    "january",
    "february",
    "march",
    "april",
    "may",
    "june",
    "july",
    "august",
    "september",
    "october",
    "november",
    "december",
    "jan",
    "feb",
    "mar",
    "apr",
    "jun",
    "jul",
    "aug",
    "sep",
    "sept",
    "oct",
    "nov",
    "dec",
})

_SLOT_EXCLUDED_NUMERIC_TOKENS: frozenset[str] = frozenset({
    "480",
    "576",
    "720",
    "1080",
    "1440",
    "2160",
    "4320",
})

_SLOT_TECH_TOKEN_RE = re.compile(
    r"^(?:"
    r"v\d{1,2}"
    r"|\d{2,3}fps"
    r"|\d{1,2}bit"
    r"|(?:480|576|720|1080|1440|2160|4320)[pi]"
    r"|h\.?26[45]|x26[45]"
    r"|(?:19|20)\d{2}"
    r"|(?:19|20)\d{6}|\d{6}"
    r"|ep?\d{1,4}"
    r"|s\d{1,4}(?:ep?\d{1,4})?"
    r"|(?:part|pt|cd|dvd|disc|disk|vol)\d+[a-z]?"
    r"|(?:part|pt)[abc]"
    r"|\d\.\d"
    r")$",
    re.IGNORECASE | re.ASCII,
)

# 高确定性中文衍生词，在标题任意位置安全识别（收紧为「沉浸版」，避免误伤「沉浸式体验」；长词排在短词之前）。
_ZH_VARIANT_RE = re.compile(
    r"(?P<token>"
    r"特别加更|会员\s*Plus\s*版?|加更版?|加时版?|加码|会员精选|会员版|VIP版|"
    r"抢先逛|抢[鲜先]版?|超前营业|超前营夜|超前彩蛋|超前探班|超前企划|超长营业|"
    r"舞台纯享版?|纯享版?|直拍|"
    r"沉浸版|"
    r"歌手集结|"
    r"预热直播|"
    r"观演区|陪看|"
    r"福利篇|"
    r"特别企划|重制企划|精编版?|精剪版?|精华版?|特辑|一口气|"
    r"先导片|"
    r"花絮|番外|未播|彩蛋|"
    r"全纪实|全纪录|长播客"
    r")",
    re.IGNORECASE,
)

# SxxE00 与裸 E00/EP00 兜底（如 S06E00 / S01E00 / Show.E00，排除 E001 与 S01E00-E12/E00-E12 整季合集区间），
# 仅在无更具体变体时映射为 Pilot，确保裸 E00 首次与二次重命名幂等一致。
_EPISODE_ZERO_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])(?P<e00>(?:S\d{1,4}[\s._\-]?)?EP?00)(?![0-9A-Za-z])",
    re.IGNORECASE | re.ASCII,
)
_EPISODE_RANGE_TAIL_RE = re.compile(
    r"^\s*[\-~～–—]\s*(?:EP?)?\d",
    re.IGNORECASE | re.ASCII,
)

# 避免把 HDR10 Plus、Dolby Digital Plus、Disney Plus、Apple TV Plus 等误判为 Plus 变体。
_PLUS_FALSE_PREFIX_RE = re.compile(
    r"(?:HDR10|Digital|Disney|Apple[\s._\-]?TV|Paramount|Discovery|AMC|MGM|ESPN|MAX|"
    r"Presents|Peacock|Bet|Starz|Canal|Crunchyroll|YouTube|Google|Prime|Dolby)$",
    re.IGNORECASE | re.ASCII,
)

# 避免把剧集压制说明中的「去头尾广告纯享版 / 去广告纯享版 / 无广纯享版」误判为综艺纯享衍生。
_PURE_FALSE_PREFIX_RE = re.compile(
    r"(?:广告|头尾|片尾|片头|无广)$",
)

# 副标题安全兜底辅助正则：
# 1. 头部显式正片声明（排除「非正片」「不是正片」等否定表述）
_SUBTITLE_MAIN_PROGRAM_RE = re.compile(r"(?<!非)(?<!不是)(?<!并非)正片")
_SUBTITLE_SEASON_HEADER_RE = re.compile(
    r"(?:第\s*[0-9一二三四五六七八九十百零两兩〇]+\s*季|(?:19|20)\d{2}\s*年?度?)"
)
# 2. 整季包/范围混装包/原盘特征，命中时剥离「含/附/带/追加/全花絮/导评/+加更/先导片+/花絮中字」等附赠声明段
_SUBTITLE_FULL_SEASON_PACK_RE = re.compile(
    r"(?:全|共)\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]|全集|全季|合集"
)
_RANGE_EPISODE_PACK_RE = re.compile(
    r"(?:^|[^0-9\-])(?P<cn_range>(?:第\s*)?[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]?\s*[-~～–—至]\s*(?:第\s*)?[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話])|"
    r"(?:^|[^A-Za-z0-9])(?P<en_range>(?:S\d{1,4}[\s._\-]?)?EP?\d{1,4}(?:\s*[-~～–—至]\s*(?:S\d{1,4}[\s._\-]?)?EP?\d{1,4}|[-~～–—至]\d{1,3}))(?=$|[^A-Za-z0-9])",
    re.IGNORECASE,
)
_RANGE_PACK_MIXED_AFTER_RE = re.compile(
    r"(?:内含|另附|附赠|附贈|附带|附帶|赠送|贈送|追加|含|附|带|帶)\s*\S|"
    r"全花絮|导评|導評|"
    r"[+＋/／&＆及和]\s*(?:先导片|超前营业|超前营夜|超前企划|超前彩蛋|超前探班|超长营业|"
    r"特别加更|加更版?|加时版?|加码|舞台纯享版?|纯享版?|直拍|沉浸版|花絮(?:中字|字幕)?|"
    r"番外|未播|彩蛋|特辑|精编版?|精剪版?|精华版?|衍生|抢[鲜先]版?|抢先逛|陪看|观演区|"
    r"福利篇|会员精选|会员版|VIP版|评论|評論|导评|導評|Plus|Pure|Preview|Extra|Pilot|Bonus|Special)",
    re.IGNORECASE,
)
_SUBTITLE_STANDALONE_BONUS_DISC_RE = re.compile(
    r"(?<![含附带帶加])(?:花絮[碟盘盤]|特典[碟盘盤]|Bonus[\s._\-]+Disc)",
    re.IGNORECASE,
)
_TITLE_EPISODE_TOKEN_RE = re.compile(
    r"(?<![A-Za-z0-9])(?P<ep>S\d{1,4}[\s._\-]?EP?\d{1,4}|EP?\d{1,4})(?![A-Za-z0-9])",
    re.IGNORECASE | re.ASCII,
)
_EPISODE_RANGE_AFTER_RE = re.compile(
    r"^(?:\s*[\-~～–—至]\s*(?:S\d{1,4}[\s._\-]?)?EP?\d{1,4}(?=$|[^0-9A-Za-z])|"
    r"[\-~～–—至]\d{1,3}(?=$|[^0-9A-Za-z]))",
    re.IGNORECASE | re.ASCII,
)
_EPISODE_RANGE_BEFORE_RE = re.compile(
    r"EP?\d{1,4}\s*[\-~～–—至]\s*$",
    re.IGNORECASE | re.ASCII,
)
_SUBTITLE_PACK_OR_DISC_RE = re.compile(
    r"(?:全|共)\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]|全集|全季|合集|原[盘盤]|打包|(?<![A-Za-z0-9])(?:Complete|DIY)(?![A-Za-z0-9])",
    re.IGNORECASE,
)
_SUBTITLE_LEADING_JOINED_BONUS_TAIL_RE = re.compile(
    r"(?:(?:先导片|超前营业|超前营夜|超前企划|超前彩蛋|超前探班|加更版?|舞台纯享版?|纯享版?|花絮|番外|彩蛋|特辑|衍生|抢[鲜先]版?)\s*[+＋/／&＆及和]\s*)+$"
)
_SUBTITLE_LEADING_JOINED_BONUS_RE = re.compile(
    r"(?:(?:先导片|超前营业|超前营夜|超前企划|超前彩蛋|超前探班|加更版?|舞台纯享版?|纯享版?|花絮|番外|彩蛋|特辑|衍生|抢[鲜先]版?)\s*[+＋/／&＆及和]\s*)+"
    r"(?=(?:全|共)\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]|全集|全季|合集|"
    r"(?:第\s*)?[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]?\s*[-~～–—至]\s*(?:第\s*)?[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]|"
    r"(?:S\d{1,4}[\s._\-]?)?EP?\d{1,4}(?:\s*[-~～–—至]\s*(?:S\d{1,4}[\s._\-]?)?EP?\d{1,4}|[-~～–—至]\d{1,3})(?=$|[^A-Za-z0-9]))",
    re.IGNORECASE,
)
_SUBTITLE_BONUS_CLAUSE_RE = re.compile(
    r"[\s\[【(（|｜/+＋,，、]*"
    r"(?:(?:内含|另附|附赠|附贈|附带|附帶|赠送|贈送|追加|含|附|带|帶)(?=\s*\S)|全花絮|导评|導評).*$"
)
_SUBTITLE_BRACKET_BONUS_RE = re.compile(
    r"[【\[（(][^】\]）)]*(?:花絮(?:中字|字幕)|导评|導評)[^】\]）)]*[】\]）)]"
)
_SUBTITLE_PARTIAL_VARIANT_NOTE_RE = re.compile(
    r"\*?[^\s*|｜]*部分(?:加更|花絮|特辑)[^\s*|｜]*\*?"
)
_SUBTITLE_JOINED_BONUS_RE = re.compile(
    r"(?:\s*[+＋/／&＆及和]\s*(?:评论|評論|导评|導評|花絮(?:中字|字幕)?|特别加更|加更版?|加时版?|加码|"
    r"特辑|番外|未播|彩蛋|舞台纯享版?|纯享版?|直拍|沉浸版|先导片|超前营业|超前营夜|超前企划|超前彩蛋|"
    r"超前探班|超长营业|抢[鲜先]版?|抢先逛|陪看|观演区|福利篇|精编版?|精剪版?|精华版?|会员精选|会员版|VIP版|衍生))+"
)
_SUBTITLE_BONUS_SUB_TAG_RE = re.compile(r"花絮(?:中字|字幕)")

# 预编译英文多词变体的分隔符压缩正则，避免热路径反复调用模块级 re.sub。
_COMPACT_SEP_RE = re.compile(r"[\s._\-]+", re.ASCII)

_EN_CANONICAL_MAP: dict[str, str] = {
    "plus": "Plus",
    "plusversion": "Plus",
    "extraversion": "Plus",
    "vip": "VIP",
    "svip": "VIP",
    "member": "VIP",
    "preview": "Preview",
    "advancedbonusscene": "Preview",
    "coming": "Preview",
    "opening": "Opening",
    "open": "Opening",
    "peek": "Peek",
    "firstlook": "FirstLook",
    "pure": "Pure",
    "pureversion": "Pure",
    "fancam": "Pure",
    "extra": "Extra",
    "bonusdisc": "Extra",
    "sidestory": "SideStory",
    "bonus": "Bonus",
    "egg": "Egg",
    "eggs": "Egg",
    "behindthescenes": "Backstage",
    "backstagetour": "Backstage",
    "backstage": "Backstage",
    "makingof": "Backstage",
    "special": "Special",
    "planning": "Planning",
    "program": "Program",
    "binge": "Binge",
    "compilation": "Compilation",
    "highlights": "Highlights",
    "highlight": "Highlights",
    "essence": "Essence",
    "immersive": "Immersive",
    "viewingroom": "ViewingRoom",
    "watch": "ViewingRoom",
    "warmup": "WarmUp",
    "gathering": "Gathering",
    "benefit": "Benefit",
    "uncut": "Uncut",
    "pilot": "Pilot",
    "prologue": "Pilot",
    "vlog": "Vlog",
    "diary": "Diary",
    "podcast": "Podcast",
    "documentary": "Documentary",
    "record": "Record",
    "moments": "Moments",
    "handpick": "Handpick",
    "broadcast": "Broadcast",
    "tape": "Tape",
    "live": "Live",
}

_ZH_CANONICAL_MAP: tuple[tuple[str, str], ...] = (
    ("特别加更", "Plus"),
    ("加更", "Plus"),
    ("加时", "Plus"),
    ("加码", "Plus"),
    ("plus", "Plus"),
    ("会员精选", "Handpick"),
    ("会员版", "VIP"),
    ("vip版", "VIP"),
    ("抢先逛", "Peek"),
    ("抢鲜", "Preview"),
    ("抢先", "Preview"),
    ("超前营业", "Opening"),
    ("超前营夜", "Opening"),
    ("超长营业", "Opening"),
    ("超前探班", "Backstage"),
    ("超前彩蛋", "Egg"),
    ("超前企划", "Planning"),
    ("特别企划", "Planning"),
    ("重制企划", "Planning"),
    ("纯享", "Pure"),
    ("直拍", "Pure"),
    ("沉浸版", "Immersive"),
    ("歌手集结", "Gathering"),
    ("预热直播", "WarmUp"),
    ("观演区", "ViewingRoom"),
    ("陪看", "ViewingRoom"),
    ("福利篇", "Benefit"),
    ("特辑", "Special"),
    ("精编", "Compilation"),
    ("精剪", "Compilation"),
    ("精华", "Compilation"),
    ("一口气", "Binge"),
    ("先导片", "Pilot"),
    ("番外", "SideStory"),
    ("彩蛋", "Egg"),
    ("花絮", "Extra"),
    ("未播", "Extra"),
    ("全纪实", "Documentary"),
    ("全纪录", "Record"),
    ("长播客", "Podcast"),
)

# 规范标签 -> 订阅 include 精确探测关键词集合，用于判断订阅是否显式追踪某内容变体。
_VARIANT_INCLUDE_PROBES: dict[str, tuple[str, ...]] = {
    "plus": ("Plus", "PlusVersion", "ExtraVersion", "加更", "加更版", "特别加更", "加时", "加码", "会员Plus"),
    "vip": ("VIP", "SVIP", "Member", "会员版", "VIP版"),
    "preview": ("Preview", "AdvancedBonusScene", "Coming", "抢鲜", "抢鲜版", "抢先", "抢先版"),
    "opening": ("Opening", "Open", "超前营业", "超前营夜", "超长营业"),
    "peek": ("Peek", "抢先逛"),
    "firstlook": ("FirstLook", "First Look"),
    "pure": ("Pure", "PureVersion", "Fancam", "纯享", "纯享版", "舞台纯享", "直拍"),
    "extra": ("Extra", "BonusDisc", "Bonus Disc", "花絮", "未播"),
    "sidestory": ("SideStory", "Side Story", "番外"),
    "bonus": ("Bonus",),
    "egg": ("Egg", "Eggs", "彩蛋", "超前彩蛋"),
    "backstage": ("Backstage", "BackstageTour", "BehindTheScenes", "MakingOf", "超前探班"),
    "special": ("Special", "特辑"),
    "planning": ("Planning", "超前企划", "特别企划", "重制企划"),
    "program": ("Program",),
    "binge": ("Binge", "一口气"),
    "compilation": ("Compilation", "精编", "精剪", "精华"),
    "highlights": ("Highlights", "Highlight"),
    "essence": ("Essence",),
    "immersive": ("Immersive", "沉浸版"),
    "viewingroom": ("ViewingRoom", "Watch", "观演区", "陪看"),
    "warmup": ("WarmUp", "Warm-Up", "预热直播"),
    "gathering": ("Gathering", "歌手集结"),
    "benefit": ("Benefit", "福利篇"),
    "uncut": ("Uncut",),
    "pilot": ("Pilot", "Prologue", "先导片"),
    "vlog": ("Vlog",),
    "diary": ("Diary",),
    "podcast": ("Podcast", "长播客"),
    "documentary": ("Documentary", "全纪实"),
    "record": ("Record", "全纪录"),
    "moments": ("Moments",),
    "handpick": ("Handpick", "会员精选"),
    "broadcast": ("Broadcast",),
    "tape": ("Tape",),
    "live": ("Live",),
}


@dataclass(frozen=True, slots=True)
class _CompiledCustomVariantRule:
    """
    已编译的用户自定义内容变体规则。

    :param pattern: 编译后的正则对象（优先标准库 re，复杂语法回退 regex）
    :param label: 可选规范化标签；为空时直接使用正则命中文本
    :param raw_pattern: 原始正则文本，用于合并构建快速预检正则
    :param label_pattern: 可选的右值 Label 季集后反解析正则（支持重命名后还原自定义标签）
    """

    pattern: re.Pattern[str] | regex_lib.Pattern[str]
    label: Optional[str]
    raw_pattern: str
    label_pattern: Optional[re.Pattern[str]] = None


@dataclass(frozen=True, slots=True)
class _CompiledCustomRuleBundle:
    """
    一组已编译的用户自定义内容变体规则及其可选合并预检正则。

    :param rules: 按配置顺序排列的可执行规则元组
    :param prefilter: 当多条规则均可合并为单一标准库正则时的快速短路预检
    """

    rules: tuple[_CompiledCustomVariantRule, ...]
    prefilter: Optional[re.Pattern[str]] = None


def _default_content_variant_rules() -> Iterable[str] | str | None:
    """
    从 WordsHelper（本地配置 + 远程同步词表）读取用户自定义内容变体规则。
    """
    try:
        from app.helper.words import WordsHelper
        from app.schemas.types import SystemConfigKey

        return WordsHelper.get_merged_words(SystemConfigKey.ContentVariantRules)
    except Exception:
        return ()


_content_variant_provider: Callable[[], Iterable[str] | str | None] = _default_content_variant_rules


def configure_content_variant_provider(
    provider: Callable[[], Iterable[str] | str | None],
) -> None:
    """
    注入用户内容变体规则来源，便于单测隔离或宿主定制。

    :param provider: 返回用户内容变体规则配置的可调用对象
    """
    global _content_variant_provider
    _content_variant_provider = provider


def get_content_variant_rules() -> Iterable[str] | str | None:
    """
    返回当前用户内容变体原始配置。
    """
    return _content_variant_provider()


def normalize_content_variant_key(value: Optional[str]) -> str:
    """
    将内容变体标识归一化为大小写不敏感比较键，用于版本清理、覆盖隔离与订阅归属比对。

    :param value: 内容变体标识；为空时代表正片
    :return: 归一化比较键；正片返回空字符串
    """
    return (value or "").strip().casefold()


def get_variant_include_probes(content_variant: Optional[str]) -> tuple[str, ...]:
    """
    返回指定内容变体在订阅 ``include`` 显式放行检测中使用的受控探测词元组。

    仅包含规范变体标签本身及其对应的中英文规范衍生词，绝不包含制作组或片名词，
    防止如 ``include="ADWeb"`` 将所有 ADWeb 发布的衍生种子误判为显式追踪变体。

    :param content_variant: 识别出的内容变体标识
    :return: 探测词元组；正片返回空元组
    """
    normalized = normalize_content_variant_key(content_variant)
    if not normalized:
        return ()
    raw = str(content_variant).strip()
    known = _VARIANT_INCLUDE_PROBES.get(normalized)
    if known:
        if raw not in known:
            return (raw, *known)
        return known
    # 结构化槽位或自定义规则产出的变体（如 FriendNight / House）：返回原标签及拆词形态
    spaced = re.sub(r"(?<=[a-z0-9])(?=[A-Z])", " ", raw)
    if spaced != raw:
        return (raw, spaced)
    return (raw,)


def extract_matched_variant_tokens(
    title: str | None = None,
    *,
    subtitle: str | None = None,
    rules: Iterable[object] | str | None = None,
) -> tuple[str, ...]:
    """
    提取标题或副标题安全头部中实际触发内容变体识别的衍生词片段（不含片名与制作组）。

    供订阅 ``include`` 显式放行判定使用，确保配置自定义变体映射（如 ``万事屋 => House``）
    或结构化栏目名（如 ``Friend Night``）时，用户在 ``include`` 中写原衍生词同样能准确命中。

    :param title: 源标题或文件名
    :param subtitle: 可选副标题
    :param rules: 可选覆盖规则；缺省时读取当前内容变体规则
    :return: 去重保序的命中衍生词片段元组
    """
    raw_rules = rules if rules is not None else get_content_variant_rules()
    normalized_rules = tuple(ContentVariantMatcher.normalize_rules(raw_rules)) if raw_rules else ()
    tokens: list[str] = []

    def _add(text: str | None) -> None:
        cleaned_tok = (text or "").strip()
        if cleaned_tok and cleaned_tok not in tokens:
            tokens.append(cleaned_tok)

    def _collect(text: str) -> None:
        cleaned = _AT_GROUP_RE.sub("", text) if "@" in text else text
        se_match = _SE_ANCHOR_RE.search(cleaned)
        main_season_pack_end = _find_main_season_pack_end(cleaned)
        if normalized_rules:
            bundle = _compile_custom_rules_cached(normalized_rules)
            if bundle.rules and (bundle.prefilter is None or bundle.prefilter.search(cleaned)):
                tail = cleaned[se_match.end("se"):] if se_match else ""
                for rule in bundle.rules:
                    hit = _search_custom_pattern(rule.pattern, cleaned)
                    if hit:
                        _add(hit.group(0))
                        if hit.lastindex:
                            _add(hit.group(1))
                        if rule.label:
                            _add(rule.label)
                    elif tail and rule.label_pattern is not None and rule.label_pattern.search(tail):
                        _add(rule.label)
        if _has_en_variant_hint(cleaned):
            if se_match:
                tail_start = se_match.end("se")
                tail = cleaned[tail_start:]
                for en_match in _POST_SE_EN_HIGH_CONF_RE.finditer(tail):
                    tok = en_match.group("token")
                    canonical = _canonicalize_en_token(tok)
                    abs_start = tail_start + en_match.start("token")
                    if (
                        (main_season_pack_end is None or abs_start < main_season_pack_end)
                        and not _is_false_plus_match(cleaned, abs_start, canonical)
                        and not _is_false_en_episode_phrase(
                            tail,
                            en_match.start("token"),
                            en_match.end("token"),
                            tok,
                            text,
                        )
                    ):
                        _add(tok)
                if not _is_western_drama_context(text):
                    for en_match in _POST_SE_EN_CONTEXTUAL_RE.finditer(tail):
                        tok = en_match.group("token")
                        canonical = _canonicalize_en_token(tok)
                        abs_start = tail_start + en_match.start("token")
                        if (
                            (main_season_pack_end is None or abs_start < main_season_pack_end)
                            and not _is_false_plus_match(cleaned, abs_start, canonical)
                            and not _is_western_risky_context_variant(
                                canonical,
                                tail[en_match.end("token"):],
                                text,
                            )
                        ):
                            _add(tok)
            for phrase_match in _PHRASE_EN_VARIANT_RE.finditer(cleaned):
                tok = phrase_match.group("token")
                canonical = _canonicalize_en_token(tok)
                if (
                    (main_season_pack_end is None or phrase_match.start("token") < main_season_pack_end)
                    and not _is_false_plus_match(cleaned, phrase_match.start("token"), canonical)
                ):
                    _add(tok)
        if _is_chinese_slot_context(text):
            for slot_match in _STRUCTURED_SLOT_RE.finditer(cleaned):
                raw_slot = (slot_match.group("slot_sep") or slot_match.group("slot_tight") or "").strip()
                slot_tokens = [tok for tok in _SLOT_SPLIT_RE.split(raw_slot) if tok]
                if not (1 <= len(slot_tokens) <= 3):
                    continue
                if len(slot_tokens) == 1 and len(slot_tokens[0]) == 1 and not slot_tokens[0].isdigit():
                    continue
                if len(slot_tokens) >= 2 and all(tok.isdigit() for tok in slot_tokens):
                    continue
                if len(slot_tokens) == 2 and slot_tokens[0].casefold() == "open" and slot_tokens[1].casefold() == "matte":
                    continue
                if any(_is_excluded_slot_token(tok) for tok in slot_tokens):
                    continue
                _add(raw_slot)
        renamed_slot = _match_renamed_zh_slot(cleaned)
        if renamed_slot:
            _add(renamed_slot)
        if not cleaned.isascii() and main_season_pack_end is None:
            for zh_match in _ZH_VARIANT_RE.finditer(cleaned):
                tok = zh_match.group("token")
                canonical = _canonicalize_zh_token(tok)
                if not _is_false_pure_match(cleaned, zh_match.start("token"), canonical):
                    _add(tok)

    if title:
        _collect(str(title))
    if subtitle:
        safe_sub = _extract_safe_subtitle_header(str(subtitle), title=str(title) if title else None)
        if safe_sub:
            _collect(safe_sub)
    return tuple(tokens)


def _canonicalize_en_token(token: str) -> str:
    """
    将命中的英文衍生词或短语归一化为稳定的 PascalCase 短标签。

    :param token: 正则捕获的英文变体文本
    :return: 规范化标签
    """
    direct = _EN_CANONICAL_MAP.get(token.casefold())
    if direct is not None:
        return direct
    compact = _COMPACT_SEP_RE.sub("", token).casefold()
    return _EN_CANONICAL_MAP.get(compact, token.strip())


def _canonicalize_zh_token(token: str) -> str:
    """
    将命中的中文衍生词映射为与英文变体对齐的规范化标签。

    :param token: 正则捕获的中文变体文本
    :return: 规范化标签
    """
    lowered = token.casefold()
    for needle, label in _ZH_CANONICAL_MAP:
        if needle in lowered:
            return label
    return token.strip()


def _is_false_plus_match(text: str, match_start: int, canonical: str) -> bool:
    """
    过滤紧跟在流媒体平台、Dolby 或 HDR10 后的 Plus 误匹配。

    :param text: 待检查文本
    :param match_start: 正则匹配起始下标
    :param canonical: 归一化后的变体标签
    :return: 是否属于已知的非变体 Plus 误匹配
    """
    if canonical != "Plus":
        return False
    window = text[max(0, match_start - 24):match_start].rstrip(" ._-[]()【】（）")
    return bool(window and _PLUS_FALSE_PREFIX_RE.search(window))


def _is_false_pure_match(text: str, match_start: int, canonical: str) -> bool:
    """
    过滤剧集压制说明中的「去头尾广告纯享版 / 去广告纯享版 / 无广纯享版」误匹配。

    :param text: 待检查文本
    :param match_start: 正则匹配起始下标
    :param canonical: 归一化后的变体标签
    :return: 是否属于去广告正片说明而非综艺纯享衍生
    """
    if canonical != "Pure":
        return False
    window = text[max(0, match_start - 12):match_start].rstrip(" ._-[]()【】（）")
    return bool(window and _PURE_FALSE_PREFIX_RE.search(window))


def _is_excluded_slot_token(tok: str) -> bool:
    """判断槽位单词是否属于技术词、流媒体平台、集数区间或非变体数字（与 Rust 对齐）。"""
    if tok.casefold() in _SLOT_EXCLUDED_TOKENS or _SLOT_TECH_TOKEN_RE.match(tok):
        return True
    if tok.isdigit() and (tok.startswith("0") or len(tok) >= 4 or tok in _SLOT_EXCLUDED_NUMERIC_TOKENS):
        return True
    return False


def _has_zh_char_or_platform(original_title: str) -> bool:
    """判断标题是否包含中文字符或显式华语流媒体平台。"""
    if not original_title:
        return False
    return bool(
        _CHINESE_CHAR_RE.search(original_title)
        or _ZH_PLATFORM_CONTEXT_RE.search(original_title)
    )


def _has_zh_variety_context(original_title: str) -> bool:
    """判断标题是否包含中文字符、华语流媒体平台或华语综艺 WEB 发布组。"""
    if not original_title:
        return False
    return bool(
        _has_zh_char_or_platform(original_title)
        or _ZH_WEB_GROUP_CONTEXT_RE.search(original_title)
    )


def _is_western_drama_context(original_title: str) -> bool:
    """
    判断标题是否属于显式欧美剧/欧美平台发布语境：
    仅当含中文字符或显式华语平台时豁免；纯英文且命中欧美平台/组时，
    即使末尾为国内 WEB 抓源组（如 CHDWEB/HDSWEB/HHWEB）也仍视为欧美剧语境。
    """
    if not original_title or _has_zh_char_or_platform(original_title):
        return False
    return bool(
        _SLOT_WESTERN_CONTEXT_RE.search(original_title)
        or _SLOT_WESTERN_CASE_SENSITIVE_RE.search(original_title)
    )


def _is_western_risky_context_variant(
    canonical: str,
    after_token: str,
    original_title: str,
) -> bool:
    """
    保护纯英文非华语语境下易与欧美剧单集名撞车的 Pilot / Live / Special：
    - 紧跟 4 位年份（典型华语 PT 综艺风格）直接放行；
    - 含中文字符或显式华语流媒体平台直接放行；
    - 其余纯英文无年份场景下，若属 BluRay/BDRip/BDRemux/BDMV 蓝光来源，
      或不含华语综艺 WEB 组（如 WiKi/FRDS/CMCT/BeiTai/Audies/ADE 等综合/蓝光压制组），一律按欧美单集名保护。
    """
    if canonical not in _WESTERN_RISKY_CONTEXT_VARIANTS:
        return False
    if _FOLLOWED_BY_YEAR_RE.match(after_token):
        return False
    if _has_zh_char_or_platform(original_title):
        return False
    if _BLURAY_SOURCE_RE.search(original_title):
        return True
    return not bool(_ZH_WEB_GROUP_CONTEXT_RE.search(original_title))


def _is_false_en_episode_phrase(
    tail: str,
    match_start: int,
    match_end: int,
    raw_token: str,
    original_title: str,
) -> bool:
    """
    拦截欧美剧英文单集名短语中的 Plus / Pure / Extra 误判（如 Plus.One / Pure.Evil / Extra.Credit），
    同时 100% 保留华语综艺单集变体及 Plus Version / Pure Version / Extra Version 多词短语。
    """
    compact = _COMPACT_SEP_RE.sub("", raw_token).casefold()
    if compact not in ("plus", "pure", "extra"):
        return False
    after = tail[match_end:]
    next_match = _NEXT_EN_WORD_RE.match(after)
    if next_match:
        next_word = next_match.group("word")
        next_lower = next_word.casefold()
        if (
            next_lower not in _MEDIA_OR_SUB_EXT_TOKENS
            and next_lower not in _EN_CANONICAL_MAP
            and next_lower not in _RENAMED_SLOT_GROUP_EXCLUDED
            and not _is_excluded_slot_token(next_word)
            and not _ZH_PLATFORM_CONTEXT_RE.fullmatch(next_word)
            and not _ZH_WEB_GROUP_CONTEXT_RE.fullmatch(next_word)
            and not _SLOT_WESTERN_CONTEXT_RE.fullmatch(next_word)
        ):
            return True
    # 欧美剧语境下，若 Plus/Pure/Extra 之前在 SxxExx 后已有普通英文单集词且尚无技术标记，也属单集名短语
    if _is_western_drama_context(original_title):
        before = tail[:match_start].strip(" ._-[]()【】（）")
        if before and not _TECH_BEFORE_VARIANT_RE.search(before):
            return True
    return False


def _is_chinese_slot_context(original_title: str) -> bool:
    """
    判断标题是否属于允许启用自由结构化槽位的华语综艺上下文。

    先用欧美平台/发布组做硬排除，再要求命中中文字符或已知华语平台/发布组，
    防止欧美剧与欧美纪录片正片单集名（如 Crisis in Venezuela / Monday November 23）被误判为内容变体。
    """
    if not original_title:
        return False
    if _SLOT_WESTERN_CONTEXT_RE.search(original_title) or _SLOT_WESTERN_CASE_SENSITIVE_RE.search(original_title):
        return False
    return _has_zh_variety_context(original_title)


def _match_structured_slot(cleaned: str, original_title: str) -> str:
    """
    从华语综艺结构化槽位 ``SxxExx <Slot> <YYYY> <Tech>`` 提取专属衍生栏目名。

    :param cleaned: 剥离 ``@制作组`` 后的标题文本
    :param original_title: 原始未剥离发布组的标题文本，用于判定华语综艺上下文
    :return: 规范化 PascalCase 变体标签（纯数字保留如 ``100``）；未命中返回空字符串
    """
    if not _is_chinese_slot_context(original_title):
        return ""
    for slot_match in _STRUCTURED_SLOT_RE.finditer(cleaned):
        slot_group = "slot_sep" if slot_match.group("slot_sep") is not None else "slot_tight"
        raw_slot = (slot_match.group(slot_group) or "").strip()
        if not raw_slot or len(raw_slot) > 32:
            continue
        tokens = [tok for tok in _SLOT_SPLIT_RE.split(raw_slot) if tok]
        if not (1 <= len(tokens) <= 3):
            continue
        # 拒绝纯单字母分片（如 S01E01 A 2026）与纯数字区段（如 01 25）
        if len(tokens) == 1 and len(tokens[0]) == 1 and not tokens[0].isdigit():
            continue
        if len(tokens) >= 2 and all(tok.isdigit() for tok in tokens):
            continue
        # 排除 "Open Matte" 双词技术修饰，避免误当作综艺衍生栏目
        if len(tokens) == 2 and tokens[0].casefold() == "open" and tokens[1].casefold() == "matte":
            continue
        # 任意 token 属于技术词、流媒体平台、日期词、集数区间、分片标记或非变体数字时放弃
        if any(_is_excluded_slot_token(tok) for tok in tokens):
            continue
        compact_lower = "".join(tokens).casefold()
        if compact_lower in _EN_CANONICAL_MAP:
            canonical = _EN_CANONICAL_MAP[compact_lower]
            if _is_false_plus_match(cleaned, slot_match.start(slot_group), canonical):
                continue
            return canonical
        normalized_parts: list[str] = []
        for tok in tokens:
            if tok.isdigit():
                normalized_parts.append(tok)
            elif tok[0].isupper() and any(c.islower() for c in tok[1:]) and any(c.isupper() for c in tok[1:]):
                normalized_parts.append(tok)
            else:
                normalized_parts.append(tok[0].upper() + tok[1:].lower())
        return "".join(normalized_parts)
    return ""


def _is_excluded_non_ascii_bracket_token(token: str) -> bool:
    """过滤 Neo 末尾方括号中的中文字幕/语言/分类/字幕组/正片噪声，放行合理自定义标签（如未播/售后篇）。"""
    stripped = token.strip()
    if not stripped or len(stripped) > 20:
        return True
    if stripped.casefold() in _RENAMED_SLOT_GROUP_EXCLUDED:
        return True
    return bool(_NON_ASCII_BRACKET_NOISE_RE.fullmatch(stripped))


def _match_renamed_zh_slot(cleaned: str) -> str:
    """
    对已重命名的剧集/综艺文件路径执行自由槽位与 Neo 模板末尾 `[Variant]` 反解析（防 latest 误删衍生文件）。

    规则分级：
    1. 无方括号 `SxxExx - <Token>` 仅在含中文路径启用，只放行内置词典、短纯数字、多词驼峰及已知综艺槽位白名单，
       严格保护中文剧名 + 英文单集名（如 Secrets/Ozymandias/Fly/Blackwater）；
    2. Neo 显式末尾 `[Variant]` 方括号槽位同时支持中英文路径及完整规格版 `collector` 全部合法后继：
       - 英文/中文路径均放行内置词典、短纯数字（如 `[100]`）、多词驼峰（如 `[FriendNight]`）与已知综艺槽位（如 `[Airport]`）；
       - 中文路径且非黑名单/非字幕组/非技术词时，额外放行合理英文自由槽位（如 `[Camp]`）及非 ASCII 自定义标签（如 `[未播]`）；
       - 严格拦截 `[Secrets]`、`[LoliHouse]`、`[ANi]`、`[SweetSub]`、`[10bit]`、`[HDR]`、`[2160p]`。
    """
    has_chinese = bool(_CHINESE_CHAR_RE.search(cleaned))
    if has_chinese:
        for match in _RENAMED_ZH_SLOT_RE.finditer(cleaned):
            token = match.group("token")
            if not token or len(token) > 32:
                continue
            if _is_excluded_slot_token(token):
                continue
            lowered = token.casefold()
            if lowered in _RENAMED_SLOT_GROUP_EXCLUDED or lowered in _RENAMED_EPISODE_TITLE_EXCLUDED:
                continue
            canonical = _EN_CANONICAL_MAP.get(lowered)
            if canonical is not None:
                if _is_false_plus_match(cleaned, match.start("token"), canonical):
                    continue
                return canonical
            if token.isdigit():
                return token
            if lowered in _RENAMED_ZH_KNOWN_SLOTS or _RENAMED_MULTIWORD_CAMEL_RE.match(token):
                return token

    for match in _RENAMED_ZH_BRACKET_TAIL_RE.finditer(cleaned):
        token = match.group("token").strip()
        if not token or len(token) > 32:
            continue
        lowered = token.casefold()
        if lowered in _RENAMED_SLOT_GROUP_EXCLUDED or lowered in _RENAMED_EPISODE_TITLE_EXCLUDED:
            continue
        if not token.isascii():
            if has_chinese and not _is_excluded_non_ascii_bracket_token(token):
                return token
            continue
        if _is_excluded_slot_token(token):
            continue
        compact_lower = _COMPACT_SEP_RE.sub("", token).casefold()
        canonical = _EN_CANONICAL_MAP.get(lowered) or _EN_CANONICAL_MAP.get(compact_lower)
        if canonical is not None:
            if _is_false_plus_match(cleaned, match.start("token"), canonical):
                continue
            return canonical
        if token.isdigit():
            if not token.startswith("0") and len(token) <= 3:
                return token
            continue
        if lowered in _RENAMED_ZH_KNOWN_SLOTS or _RENAMED_MULTIWORD_CAMEL_RE.match(token):
            return token
        if has_chinese and _RENAMED_TITLECASE_WORD_RE.fullmatch(token):
            return token
    return ""


def _has_single_episode_marker(text: str) -> bool:
    """判断标题是否包含独立的单集号（排除 ``S01E01-E12``、``S01E01-12``、``E01~E12`` 等多集范围标记）。"""
    for match in _TITLE_EPISODE_TOKEN_RE.finditer(text):
        ep_start = match.start("ep")
        ep_end = match.end("ep")
        if (
            not _EPISODE_RANGE_AFTER_RE.match(text[ep_end:])
            and not _EPISODE_RANGE_BEFORE_RE.search(text[:ep_start])
        ):
            return True
    return False


def _find_main_season_pack_end(text: str) -> Optional[int]:
    """
    判断文本是否属于正片整季/范围混装包（覆盖 ``全12期 含加更版/先导片``、``1-12期 + 纯享``、
    ``第1-12期 附先导片``、``S01E01-E12 含加更`` 等），若是则返回主包标记结束下标。
    """
    if _has_single_episode_marker(text) or _SUBTITLE_STANDALONE_BONUS_DISC_RE.search(text):
        return None
    pack_match = _SUBTITLE_FULL_SEASON_PACK_RE.search(text)
    if pack_match:
        prefix = text[:pack_match.start()]
        prefix_clean = _SUBTITLE_LEADING_JOINED_BONUS_TAIL_RE.sub("", prefix)
        if not _ZH_VARIANT_RE.search(prefix_clean):
            return pack_match.end()
    for range_match in _RANGE_EPISODE_PACK_RE.finditer(text):
        group_name = "cn_range" if range_match.group("cn_range") is not None else "en_range"
        range_start = range_match.start(group_name)
        range_end = range_match.end(group_name)
        prefix = text[:range_start]
        prefix_clean = _SUBTITLE_LEADING_JOINED_BONUS_TAIL_RE.sub("", prefix)
        stripped_leading = len(prefix_clean) != len(prefix)
        after = text[range_end:]
        if not _ZH_VARIANT_RE.search(prefix_clean) and (
            stripped_leading or _RANGE_PACK_MIXED_AFTER_RE.search(after)
        ):
            return range_end
    return None


def _is_pack_title(title: str | None) -> bool:
    """判断主标题本身是否为整季/多集范围包（不含独立单集号且非独立花絮碟）。"""
    if not title:
        return False
    if _has_single_episode_marker(title) or _SUBTITLE_STANDALONE_BONUS_DISC_RE.search(title):
        return False
    return bool(
        _SUBTITLE_FULL_SEASON_PACK_RE.search(title)
        or _RANGE_EPISODE_PACK_RE.search(title)
    )


def _has_standalone_episode_zero(text: str) -> bool:
    """判断标题是否包含独立先导集 ``SxxE00``（排除 ``E001`` 与 ``S01E00-E12`` 整季合集）。"""
    for match in _EPISODE_ZERO_RE.finditer(text):
        tail = text[match.end("e00"):]
        if not _EPISODE_RANGE_TAIL_RE.match(tail):
            return True
    return False


def _count_unbounded_wildcards(nodes: Any) -> int:
    """统计正则语法树中无界通配重复（如 ``.*``、``.+``、``\\w+``）总数，拦截非相邻多项式回溯。"""
    max_repeat_const = _re_parser.MAXREPEAT
    total = 0
    for op, av in nodes:
        if op in (_re_parser.MAX_REPEAT, _re_parser.MIN_REPEAT):
            _min_r, max_r, sub = av
            if max_r == max_repeat_const and len(sub) == 1 and sub[0][0] in (
                _re_parser.ANY,
                _re_parser.IN,
                _re_parser.CATEGORY,
            ):
                total += 1
            else:
                total += _count_unbounded_wildcards(sub)
        elif op == _re_parser.SUBPATTERN:
            total += _count_unbounded_wildcards(av[3])
        elif op == _re_parser.BRANCH:
            total += max((_count_unbounded_wildcards(branch) for branch in av[1]), default=0)
        elif op in (_re_parser.ASSERT, _re_parser.ASSERT_NOT):
            total += _count_unbounded_wildcards(av[1])
    return total


def _has_variant_redos_risk(pattern_text: str) -> bool:
    """
    检测自定义内容变体正则的灾难性/多项式回溯风险，复用 ``has_regex_redos_risk`` 单一真相源。

    同时拦截诸如 ``a.*a.*a.*a.*a.*a.*b`` 这类被普通字面量分隔但含 4 个及以上无界通配的组合。
    """
    if len(pattern_text) > _MAX_VARIANT_RULE_LENGTH:
        return True
    if has_regex_redos_risk(pattern_text):
        return True
    try:
        parsed = _re_parser.parse(pattern_text)
    except re.error:
        # 仅当用到 regex 扩展语法（如变长环视）时走轻量级字符级守卫
        if _REGEX_LIB_NESTED_QUANTIFIER_RE.search(pattern_text):
            return True
        return len(_REGEX_LIB_WILDCARD_RE.findall(pattern_text)) >= _MAX_UNBOUNDED_WILDCARDS
    return _count_unbounded_wildcards(parsed) >= _MAX_UNBOUNDED_WILDCARDS


def _build_custom_label_pattern(label: Optional[str]) -> Optional[re.Pattern[str]]:
    """
    构造自定义规则右值 ``Label`` 的季集后独立边界反解析正则，支持重命名文件无损还原变体标签。
    """
    if not label:
        return None
    escaped = re.escape(label)
    return re.compile(
        rf"(?:^|[\s.\-_\[【(（]){escaped}"
        r"(?=$|[\s.\-_\]】)）]|\.(?:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|iso|rmvb)$)",
        re.IGNORECASE,
    )


def _search_custom_pattern(
    pattern: re.Pattern[str] | regex_lib.Pattern[str],
    text: str,
) -> Optional[re.Match[str] | regex_lib.Match[str]]:
    """执行自定义规则正则搜索，为扩展 ``regex`` 引擎附加安全超时兜底。"""
    if isinstance(pattern, re.Pattern):
        return pattern.search(text)
    try:
        return pattern.search(text, timeout=_REGEX_LIB_TIMEOUT_SECONDS)
    except TimeoutError:
        return None


def _compile_custom_rule(raw_rule: str) -> Optional[_CompiledCustomVariantRule]:
    """
    编译单条用户自定义内容变体规则，支持 ``pattern`` 与 ``pattern => label`` 语法。

    先执行 ReDoS 静态安全守卫，拒绝指数/多项式回溯正则；优先使用线性高效的标准库 ``re``，
    仅在用到变长回溯等扩展语法时回退带超时保护的 ``regex``；畸形或高危正则静默忽略。

    :param raw_rule: 单条规则文本
    :return: 可执行的规则对象；空行、注释、高危或无效正则返回 None
    """
    text = raw_rule.strip()
    if not text or text.startswith("#"):
        return None
    label: Optional[str] = None
    pattern_text = text
    if "=>" in text:
        left, right = text.split("=>", 1)
        pattern_text = left.strip()
        label = right.strip() or None
    if not pattern_text or _has_variant_redos_risk(pattern_text):
        return None
    try:
        compiled: re.Pattern[str] | regex_lib.Pattern[str] = re.compile(pattern_text, re.IGNORECASE)
    except re.error:
        try:
            compiled = regex_lib.compile(pattern_text, regex_lib.IGNORECASE)
        except regex_lib.error:
            return None
    return _CompiledCustomVariantRule(
        pattern=compiled,
        label=label,
        raw_pattern=pattern_text,
        label_pattern=_build_custom_label_pattern(label),
    )


@lru_cache(maxsize=64)
def _compile_custom_rules_cached(
    rules: tuple[str, ...],
) -> _CompiledCustomRuleBundle:
    """
    按规则元组做有界 LRU 缓存，并在多条标准库规则时合并生成快速短路预检正则。

    合并预检同时覆盖所有右值 ``label`` 字面量，避免重命名后仅含 ``label`` 的文件被提前短路跳过。

    :param rules: 规范化后的用户规则元组
    :return: 可执行的规则包与可选合并预检正则
    """
    compiled = tuple(
        rule
        for raw in rules
        if (rule := _compile_custom_rule(raw)) is not None
    )
    prefilter: Optional[re.Pattern[str]] = None
    if len(compiled) > 1 and all(isinstance(rule.pattern, re.Pattern) for rule in compiled):
        try:
            branches = [f"(?:{rule.raw_pattern})" for rule in compiled]
            for rule in compiled:
                if rule.label:
                    branches.append(re.escape(rule.label))
            combined = "|".join(branches)
            prefilter = re.compile(combined, re.IGNORECASE)
        except re.error:
            prefilter = None
    return _CompiledCustomRuleBundle(rules=compiled, prefilter=prefilter)


def _match_custom_bundle(
    cleaned: str,
    normalized_rules: tuple[str, ...],
    se_match: Optional[re.Match[str]] = None,
) -> Optional[str]:
    """
    使用合并预检快路径执行用户自定义内容变体规则，返回首个命中标签。

    当原始正则未命中且标题存在季集标记时，继续检查 ``pattern => Label`` 的右值 ``Label`` 反解析，
    保障已重命名文件（如 ``剧名 - S05E01 - House - 2160p.mkv``）在 ``latest`` 清理与入库同步中保留变体标识。

    :param cleaned: 剥离 ``@制作组`` 后的标题文本
    :param normalized_rules: 规范化后的用户规则元组
    :param se_match: 可选已定位的季集锚点匹配结果
    :return: 命中的变体标签；未命中返回 None
    """
    bundle = _compile_custom_rules_cached(normalized_rules)
    if not bundle.rules:
        return None
    if bundle.prefilter is not None and not bundle.prefilter.search(cleaned):
        return None
    for rule in bundle.rules:
        matched = _search_custom_pattern(rule.pattern, cleaned)
        if not matched:
            continue
        if rule.label:
            return rule.label
        token = matched.group(1) if matched.lastindex else matched.group(0)
        if token and token.strip():
            return token.strip()
    if se_match is None:
        se_match = _SE_ANCHOR_RE.search(cleaned)
    if se_match is not None:
        tail = cleaned[se_match.end("se"):]
        for rule in bundle.rules:
            if rule.label and rule.label_pattern is not None and rule.label_pattern.search(tail):
                return rule.label
    return None


@lru_cache(maxsize=4096)
def _match_variant_cached(title: str, normalized_rules: tuple[str, ...]) -> str:
    """
    对 ``(title, normalized_rules)`` 做有界 LRU 缓存，加速目录扫描与 latest 版本清理重复识别。

    规则元组进入缓存键，确保用户修改 ``ContentVariantRules`` 后立即可见且不返回陈旧结果。

    :param title: 资源标题、文件名或目录名
    :param normalized_rules: 规范化后的用户规则元组
    :return: 规范化的内容变体标识；正片返回空字符串
    """
    cleaned = _AT_GROUP_RE.sub("", title) if "@" in title else title
    se_match: Optional[re.Match[str]] = None
    se_searched = False

    def _get_se_match() -> Optional[re.Match[str]]:
        nonlocal se_match, se_searched
        if not se_searched:
            se_match = _SE_ANCHOR_RE.search(cleaned)
            se_searched = True
        return se_match

    # 1. 用户自定义规则优先级最高（含重命名后右值 Label 反解析）
    if normalized_rules:
        custom_hit = _match_custom_bundle(cleaned, normalized_rules, se_match=None)
        if custom_hit:
            return custom_hit

    # 预判定整季/范围混装包位置（与 Rust find_main_season_pack_end 对齐）
    main_season_pack_end = _find_main_season_pack_end(cleaned)

    # 2. 高确定性英文变体（快速 C 子串预检短路）
    if _has_en_variant_hint(cleaned):
        found_se = _get_se_match()
        if found_se:
            # 在切片 cleaned[tail_start:] 上匹配，修复 finditer(..., pos=) 遇 ^ 锚点失效导致的紧贴写法漏检
            tail_start = found_se.end("se")
            tail = cleaned[tail_start:]
            for en_match in _POST_SE_EN_HIGH_CONF_RE.finditer(tail):
                raw_tok = en_match.group("token")
                canonical = _canonicalize_en_token(raw_tok)
                abs_start = tail_start + en_match.start("token")
                if (
                    (main_season_pack_end is None or abs_start < main_season_pack_end)
                    and not _is_false_plus_match(cleaned, abs_start, canonical)
                    and not _is_false_en_episode_phrase(
                        tail,
                        en_match.start("token"),
                        en_match.end("token"),
                        raw_tok,
                        title,
                    )
                ):
                    return canonical
            if not _is_western_drama_context(title):
                for en_match in _POST_SE_EN_CONTEXTUAL_RE.finditer(tail):
                    canonical = _canonicalize_en_token(en_match.group("token"))
                    abs_start = tail_start + en_match.start("token")
                    if (
                        (main_season_pack_end is None or abs_start < main_season_pack_end)
                        and not _is_false_plus_match(cleaned, abs_start, canonical)
                        and not _is_western_risky_context_variant(
                            canonical,
                            tail[en_match.end("token"):],
                            title,
                        )
                    ):
                        return canonical

        # 季集之前的明确多词英文变体短语（如 UBWEB 的 Extra.Version / Advanced.Bonus.Scene / Bonus Disc）
        for phrase_match in _PHRASE_EN_VARIANT_RE.finditer(cleaned):
            canonical = _canonicalize_en_token(phrase_match.group("token"))
            if (
                (main_season_pack_end is None or phrase_match.start("token") < main_season_pack_end)
                and not _is_false_plus_match(cleaned, phrase_match.start("token"), canonical)
            ):
                return canonical

    # 3. 结构化槽位识别（仅在华语综艺上下文生效）+ 已重命名路径槽位/末尾 [Variant] 反解析
    slot_hit = _match_structured_slot(cleaned, title)
    if slot_hit:
        return slot_hit
    renamed_hit = _match_renamed_zh_slot(cleaned)
    if renamed_hit:
        return renamed_hit

    # 4. 中文高确定性词典（纯 ASCII 标题快速短路；整季/范围混装包附赠声明不误判为纯衍生）
    if not cleaned.isascii() and main_season_pack_end is None:
        for zh_match in _ZH_VARIANT_RE.finditer(cleaned):
            canonical = _canonicalize_zh_token(zh_match.group("token"))
            if not _is_false_pure_match(cleaned, zh_match.start("token"), canonical):
                return canonical

    # 5. SxxE00 兜底（无更具体变体且非整季合集区间时归为 Pilot）
    if _has_standalone_episode_zero(cleaned):
        return "Pilot"

    return ""


def _extract_safe_subtitle_header(subtitle: str, title: str | None = None) -> str:
    """
    清洗副标题并提取仅用于内容变体兜底扫描的安全头部栏目区。

    护栏顺序：
    1. 截断第一个中文冒号 ``：`` 后的剧情简介；
    2. 若头部（开头 30 字符内或 ``第X季/YYYY年度`` 之后）显式声明独立 ``正片`` -> 返回空串短路；
    3. 若副标题命中整季/全集声明（``全N期/全N集/共N集``）、非独立花絮碟且主标题无单集号 ->
       仅当整季声明前无显式衍生前缀时直接短路为正片；
    4. 若属于整季包/原盘说明（含 ``全N期/集|共N期/集|Complete|合集|原盘|DIY``）且非独立花絮碟，
       剥离 ``含/附/带/追加/全花絮/导评``、``【花絮中字】``、``*部分加更1080p*`` 及 ``+加更/+特辑/+花絮//花絮`` 附赠说明。

    :param subtitle: 原始副标题文本
    :param title: 可选主标题文本，用于判断资源是否不含单集号
    :return: 可安全扫描的头部栏目文本；应短路为正片时返回空字符串
    """
    text = subtitle.strip()
    if not text:
        return ""

    # 仅保留第一个中文冒号之前的栏目区，彻底隔离冒号后的剧情简介
    header = text.split("：", 1)[0].strip()
    if not header:
        return ""

    # 1. 头部显式「正片」声明直接短路为正片
    lead_window = header[:30]
    if _SUBTITLE_MAIN_PROGRAM_RE.search(lead_window):
        return ""
    season_header_match = _SUBTITLE_SEASON_HEADER_RE.search(header)
    if season_header_match:
        after_season_window = header[season_header_match.end():season_header_match.end() + 24]
        if _SUBTITLE_MAIN_PROGRAM_RE.search(after_season_window):
            return ""

    is_standalone_bonus_disc = bool(_SUBTITLE_STANDALONE_BONUS_DISC_RE.search(header))

    # 2. 整季/范围混装正片包短路（支持「全12期 含加更版/先导片」「1-12期 + 纯享」「第1-12期 附先导片」「S01E01-E12 含加更」及前置并列）
    if not is_standalone_bonus_disc:
        has_single_episode = bool(title and _has_single_episode_marker(title))
        if not has_single_episode and _find_main_season_pack_end(header) is not None:
            return ""

    # 3. 整季包/范围包/原盘附赠声明段剔除（如「原盘DIY 附导评与花絮」「1-12期 + 纯享」「第1-12期 附先导片」「【花絮中字】」）
    if not is_standalone_bonus_disc and (
        _SUBTITLE_PACK_OR_DISC_RE.search(header)
        or _RANGE_EPISODE_PACK_RE.search(header)
        or _is_pack_title(title)
    ):
        header = _SUBTITLE_LEADING_JOINED_BONUS_RE.sub(" ", header)
        header = _SUBTITLE_BRACKET_BONUS_RE.sub(" ", header)
        header = _SUBTITLE_PARTIAL_VARIANT_NOTE_RE.sub(" ", header)
        header = _SUBTITLE_JOINED_BONUS_RE.sub(" ", header)
        header = _SUBTITLE_BONUS_SUB_TAG_RE.sub(" ", header)
        header = _SUBTITLE_BONUS_CLAUSE_RE.sub("", header).strip()

    return header


@lru_cache(maxsize=4096)
def _match_subtitle_safe_cached(
    subtitle: str,
    normalized_rules: tuple[str, ...],
    has_single_episode: bool,
    title_is_pack: bool = False,
) -> str:
    """
    对副标题安全兜底识别结果做有界 LRU 缓存。
    """
    synthetic_title: str | None = None
    if has_single_episode:
        synthetic_title = "S01E01"
    elif title_is_pack:
        synthetic_title = "S01E01-E12"
    safe_header = _extract_safe_subtitle_header(
        subtitle,
        title=synthetic_title,
    )
    if not safe_header:
        return ""
    return _match_variant_cached(safe_header, normalized_rules)


def match_subtitle_safe(
    subtitle: str | None,
    *,
    rules: Iterable[object] | str | None = None,
    title: str | None = None,
) -> str:
    """
    对副标题执行带护栏的安全内容变体识别，用于主标题未显式标注变体时的兜底补全。

    :param subtitle: 资源副标题或描述文本
    :param rules: 可选覆盖规则；缺省时从当前内容变体规则提供者读取
    :param title: 可选主标题，用于判断是否存在单集号以保护整季全集正片包
    :return: 规范化的内容变体标识；正片、空输入或命中护栏时返回空字符串
    """
    if not subtitle or not str(subtitle).strip():
        return ""
    raw_rules = rules if rules is not None else get_content_variant_rules()
    normalized_rules = tuple(ContentVariantMatcher.normalize_rules(raw_rules)) if raw_rules else ()
    title_str = str(title) if title else None
    has_single_episode = bool(title_str and _has_single_episode_marker(title_str))
    title_is_pack = _is_pack_title(title_str) if not has_single_episode else False
    return _match_subtitle_safe_cached(str(subtitle), normalized_rules, has_single_episode, title_is_pack)


def clear_content_variant_cache() -> None:
    """
    清理内容变体规则编译、主标题识别与副标题安全兜底识别的 LRU 缓存。
    """
    _match_variant_cached.cache_clear()
    _match_subtitle_safe_cached.cache_clear()
    _compile_custom_rules_cached.cache_clear()


class ContentVariantMatcher(metaclass=Singleton):
    """
    识别影视/综艺标题中的独立内容变体标识（正片返回空字符串）。
    """

    @staticmethod
    def normalize_rules(rules: Iterable[object] | str | None) -> list[str]:
        """
        规范化用户自定义内容变体规则，兼容历史字符串与列表格式。

        :param rules: 系统配置中的原始规则值
        :return: 清洗后的非空规则字符串列表
        """
        if rules is None:
            return []
        if isinstance(rules, str):
            raw_items: Iterable[object] = rules.replace("\n", ";").split(";")
        else:
            raw_items = rules
        result: list[str] = []
        for item in raw_items:
            text = str(item).strip()
            if text and not text.startswith("#"):
                result.append(text)
        return result

    def match(
        self,
        title: str | None = None,
        *,
        rules: Iterable[object] | str | None = None,
    ) -> str:
        """
        识别标题或文件名中的内容变体标识；正片返回空字符串。

        匹配顺序兼顾精度与性能：
        1. 若配置了用户自定义规则，优先按自定义规则匹配；
        2. 季集后的高置信英文变体与受上下文约束的通用英文变体、以及全标题多词英文短语；
        3. 国产综艺结构化槽位（``SxxExx <Slot> <YYYY> <Tech>``）；
        4. 高确定性中文衍生词与 ``SxxE00`` 先导片兜底。

        :param title: 资源标题、文件名或目录名
        :param rules: 可选覆盖规则；缺省时从宿主配置提供者读取
        :return: 规范化的内容变体标识；正片或空输入返回空字符串
        """
        if not title:
            return ""
        raw_rules = rules if rules is not None else get_content_variant_rules()
        normalized_rules = tuple(self.normalize_rules(raw_rules)) if raw_rules else ()
        return _match_variant_cached(title, normalized_rules)

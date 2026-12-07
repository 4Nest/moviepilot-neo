from dataclasses import dataclass
from typing import Union, Optional, List, Self

import cn2an
import regex as re

from app.log import logger
from app.schemas.types import MediaType
from app.utils.string import StringUtils


TITLE_EPISODE_RE = re.compile(
    r"\bEpisode\s+(\d{1,4})(?!\d|\.\d)",
    re.IGNORECASE,
)
SUBTITLE_SEASON_RE = re.compile(
    r"(?<![全共]\s*)(?<!(?:不包含|不包括|不含)\s*)(?:第|[\s\[【])\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*(?:季?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*)?季",
    re.IGNORECASE,
)
SUBTITLE_SEASON_ALL_RE = re.compile(
    r"[全共]\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*季",
    re.IGNORECASE,
)
SUBTITLE_FINAL_SEASON_RE = re.compile(
    r"最[终終]季|(?<![A-Za-z0-9])Final[\s._-]+Season(?![A-Za-z0-9])",
    re.IGNORECASE,
)
SUBTITLE_EPISODE_RE = re.compile(
    r"(?<![全共]\s*)(?<!(?:不包含|不包括|不含)\s*)(?:第|[\s\[【])\s*(?:EP?)?([0-9一二三四五六七八九十百零两兩〇]+)\s*(?:[集话話期幕]?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*)?([集话話期幕])(?!\s*全(?![0-9一二三四五六七八九十百零两兩〇]))",
    re.IGNORECASE,
)
SUBTITLE_JP_SEASON_PERIOD_RE = re.compile(
    r"(?<![全共]\s*)(?<!(?:不包含|不包括|不含)\s*)第\s*([0-9一二三四五六七八九十百零两兩〇弐参]+)\s*(?:期?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇弐参]+)\s*)?期(?!\s*[全共](?![0-9一二三四五六七八九十百零两兩〇弐参]))",
    re.IGNORECASE,
)
JAPANESE_KANA_RE = re.compile(r"[\u3040-\u30ff]")
SUBTITLE_EPISODE_ALL_RE = re.compile(
    r"([0-9一二三四五六七八九十百零两兩〇]+)\s*集\s*全|[全共]\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*[集话話期幕]",
    re.IGNORECASE,
)
SUBTITLE_EPISODE_RANGE_FIN_RE = re.compile(
    r"(?<!\d)\[?\s*(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*(?:(?:Fin|End)(?![a-z0-9])|完[结結](?![\u4e00-\u9fff]))(?:\s*\](?!\d)|(?!\s*(?:\]\d|\d))\s*)",
    re.IGNORECASE,
)
SUBTITLE_BRACKET_EPISODE_RANGE_RE = re.compile(
    r"(?<!\d)[\[【]\s*(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*(?:(?:Fin|End)(?![a-z0-9])|完[结結])?\s*[\]】](?!\d)",
    re.IGNORECASE,
)
_SUBTITLE_VOLUME_PREFIX_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:Vol(?:ume)?|Disc|Disk|BD|DVD|CD|Part|Pt)[\s._\-]*$",
    re.IGNORECASE,
)
_SUBTITLE_STAR_NOTE_RE = re.compile(r"\*[^*]+\*")
DESCRIPTION_INFO_RE = re.compile(
    r"(?:剧情简介|劇情簡介|类型|類型|主演|演员|演員|导演|導演|编剧|編劇|简介|簡介|剧情|劇情|备注|備註|豆瓣|上映|首播)\s*[:：]",
    re.IGNORECASE,
)
DESCRIPTION_NOISE_RE = re.compile(
    r"预计|預計|计划|計劃|每周|每週|将于|將於|下周|下週|预告|預告|另见|另見|另附|附赠|附贈|前情|回顾|回顧|剧情|劇情|简介|簡介|播出进度|更新至|更新到",
    re.IGNORECASE,
)
VIDEO_BIT_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:(?P<bit>8|10|12|16)[\s._-]*bits?|(?:Ma|Hi)(?P<profile_bit>8|10|12)p?)(?![A-Za-z0-9])",
    re.IGNORECASE,
)
CN_EPISODE_PART_RE = re.compile(
    r"第\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話幕]\s*"
    r"(?:[（(\[【]\s*(?P<br>[上中下])\s*[）)\]】]|(?P<bare>[上中下])(?:[集篇部])?(?=$|[\s._\-\[\]()【】（）,，|｜/]))",
)
_CN_PART_LABEL_MAP = {
    "上": "Part1",
    "中": "PartB",
    "下": "Part2",
}


_JP_KANJI_DIGIT_MAP = str.maketrans({"弐": "二", "参": "三", "两": "二", "兩": "二", "〇": "零"})


def title_case_en_name(value: Optional[str]) -> Optional[str]:
    """
    英文片名首字母大写，与 Rust to_title_case 保持一致：
    仅在非字母数字边界大写首字符，避免 Se7en 被 str.title() 变成 Se7En。
    """
    if not value:
        return value
    result = []
    new_word = True
    for ch in value:
        if ch.isalnum():
            result.append(ch.upper() if new_word else ch.lower())
            new_word = False
        else:
            result.append(ch)
            new_word = True
    return "".join(result)


def _subtitle_number(value: Optional[str]) -> Optional[int]:
    """将阿拉伯数字、中文数字（含两/兩/〇）或常见日文大写数字转换为整数。"""
    if value is None:
        return None
    try:
        normalized = value.strip().translate(_JP_KANJI_DIGIT_MAP)
        return int(cn2an.cn2an(normalized, mode="smart"))
    except (ValueError, TypeError) as err:
        logger.debug(f"副标题数字无效：{value} - {err}")
        return None


def _is_japanese_season_period(
    alias_text: str,
    period_begin: Optional[int],
    prior_alias_seasons: Optional[set] = None,
) -> bool:
    """
    判断副标题别名片段中的「第N期」是否代表番剧季号而非综艺单期集数。

    同一 `/` 片段含有日文假名，或不含「第M季」但与同段其他平行译名片段中的「第N季」同号时按季处理；
    同一片段内直书「第二季 第2期」的国产综艺保持按期数（集数）识别。
    """
    if period_begin is None or not 0 <= period_begin <= 100:
        return False
    if JAPANESE_KANA_RE.search(alias_text):
        return True
    if prior_alias_seasons and period_begin in prior_alias_seasons:
        if not SUBTITLE_SEASON_RE.search(alias_text):
            return True
    return False


def _header_has_explicit_episode_without_period(aliases: List[str]) -> bool:
    """判断同一副标题段内其他平行片段是否包含明确集/话/幕或显式集数范围（排除仅含「期」的片段）。"""
    for alias in aliases:
        padded = f" {alias} "
        for match in SUBTITLE_EPISODE_RE.finditer(padded):
            if match.group(3) != "期":
                return True
        if (
            TITLE_EPISODE_RE.search(padded)
            or SUBTITLE_EPISODE_RANGE_FIN_RE.search(padded)
            or SUBTITLE_BRACKET_EPISODE_RANGE_RE.search(padded)
        ):
            return True
    return False


def needs_subtitle_season_episode_reconcile(subtitle: Optional[str]) -> bool:
    """判断副标题是否包含可能受自定义识别词、中文特殊数字或日番「第N期」影响的季集标记。"""
    if not subtitle:
        return False
    return (
        "期" in subtitle
        or "两" in subtitle
        or "兩" in subtitle
        or "〇" in subtitle
        or bool(SUBTITLE_BRACKET_EPISODE_RANGE_RE.search(subtitle))
    )

@dataclass
class MetaBase(object):
    """
    媒体信息基类
    """
    # 是否处理的文件
    isfile: bool = False
    # 原标题字符串（未经过识别词处理）
    title: str = ""
    # 识别用字符串（经过识别词处理后）
    org_string: Optional[str] = None
    # 副标题
    subtitle: Optional[str] = None
    # 类型 电影、电视剧
    type: MediaType = MediaType.UNKNOWN
    # 识别的中文名
    cn_name: Optional[str] = None
    # 识别的英文名
    en_name: Optional[str] = None
    # 未应用识别词时识别出的名称
    original_name: Optional[str] = None
    # 年份
    year: Optional[str] = None
    # 总季数
    total_season: int = 0
    # 识别的开始季 数字
    begin_season: Optional[int] = None
    # 识别的结束季 数字
    end_season: Optional[int] = None
    # 总集数
    total_episode: int = 0
    # 识别的开始集
    begin_episode: Optional[int] = None
    # 识别的结束集
    end_episode: Optional[int] = None
    # 种子或文件解析出的离散集号，保留断档
    _episode_list: Optional[List[int]] = None
    # Partx Cd Dvd Disk Disc
    part: Optional[str] = None
    # 识别的资源类型
    resource_type: Optional[str] = None
    # 识别的效果
    resource_effect: Optional[str] = None
    # 识别的分辨率
    resource_pix: Optional[str] = None
    # 识别的制作组/字幕组
    resource_team: Optional[str] = None
    # 识别的自定义占位符
    customization: Optional[str] = None
    # 识别的流媒体平台
    web_source: Optional[str] = None
    # 视频编码
    video_encode: Optional[str] = None
    # 视频位深
    video_bit: Optional[str] = None
    # 音频编码
    audio_encode: Optional[str] = None
    # 应用的识别词信息
    apply_words: Optional[List[str]] = None
    # 附加信息
    tmdbid: int = None
    doubanid: str = None
    bangumiid: int = None
    anilistid: int = None
    media_source: Optional[str] = None
    media_id: Optional[str] = None
    episode_group: Optional[str] = None
    # 帧率信息（纯数值）
    fps: Optional[int] = None
    # 内容变体标识（如加更/纯享/花絮等，正片为 None）
    content_variant: Optional[str] = None


    # 副标题解析
    _subtitle_flag = False
    # 记录提供制作组信息的源标题（如路径识别继承父目录压制者@官组时供模板还原）
    _release_group_source: Optional[str] = None

    def __init__(self, title: str, subtitle: str = None, isfile: bool = False):
        if not title:
            return
        self.org_string = title.strip() if title else None
        self.subtitle = subtitle.strip() if subtitle else None
        self.isfile = isfile

    @property
    def name(self) -> str:
        """
        返回名称
        """
        if self.cn_name and StringUtils.is_all_chinese(self.cn_name):
            return self.cn_name
        elif self.en_name:
            return self.en_name
        elif self.cn_name:
            return self.cn_name
        return ""

    @name.setter
    def name(self, name: str):
        """
        设置名称
        """
        if StringUtils.is_all_chinese(name):
            self.cn_name = name
        else:
            self.en_name = name
            self.cn_name = None

    def init_description(self, description: str) -> None:
        """只解析副标题中的资源信息，隔离剧情、更新计划与其他资源说明。"""
        for section in re.split(r"[|｜\n]", description):
            header = DESCRIPTION_INFO_RE.split(section, maxsplit=1)[0]
            valid_aliases = [
                alias for alias in header.split("/") if not DESCRIPTION_NOISE_RE.search(alias)
            ]
            # 预扫描整个平行别名段内的「第N季」，防止前序「第2期 / 第二季 第01话」把第2期误抢为集号
            header_seasons: set[int] = set()
            for alias in valid_aliases:
                season_match = SUBTITLE_SEASON_RE.search(f" {alias} ")
                if season_match:
                    season_num = _subtitle_number(season_match.group(1))
                    if season_num is not None and 0 <= season_num <= 100:
                        header_seasons.add(season_num)
            defer_period_episode = (
                len(valid_aliases) > 1
                and _header_has_explicit_episode_without_period(valid_aliases)
            )
            for alias in valid_aliases:
                self._init_subtitle_alias(
                    alias,
                    prior_alias_seasons=header_seasons,
                    defer_period_episode=defer_period_episode,
                )

    def init_subtitle(self, title_text: str) -> None:
        """按字段补充季集，已确定的单集或范围不与其他描述拼接。"""
        self._init_subtitle_alias(title_text, prior_alias_seasons=None)

    def _init_subtitle_alias(
        self,
        title_text: str,
        prior_alias_seasons: Optional[set] = None,
        defer_period_episode: bool = False,
    ) -> None:
        """解析单个副标题别名片段中的季号与集数范围。"""
        if not title_text:
            return
        title_text = f" {title_text} "
        season = SUBTITLE_SEASON_RE.search(title_text)
        if season:
            begin = _subtitle_number(season.group(1))
            end = _subtitle_number(season.group(2))
            if begin is None or not 0 <= begin <= 100 or (end is not None and not begin <= end <= 100):
                return
            if prior_alias_seasons is not None:
                prior_alias_seasons.add(begin)
            if self.begin_season is not None and self.begin_season != begin:
                return
            if self.begin_season is None:
                self.begin_season, self.end_season = begin, end
                self.total_season = end - begin + 1 if end is not None else 1
                self.type = MediaType.TV
                self._subtitle_flag = True
        else:
            jp_period_season = SUBTITLE_JP_SEASON_PERIOD_RE.search(title_text)
            jp_begin = _subtitle_number(jp_period_season.group(1)) if jp_period_season else None
            jp_end = _subtitle_number(jp_period_season.group(2)) if jp_period_season else None
            if jp_period_season and _is_japanese_season_period(
                title_text, jp_begin, prior_alias_seasons
            ):
                if jp_end is not None and not jp_begin <= jp_end <= 100:
                    return
                if self.begin_season is not None and self.begin_season != jp_begin:
                    return
                if self.begin_season is None:
                    self.begin_season, self.end_season = jp_begin, jp_end
                    self.total_season = jp_end - jp_begin + 1 if jp_end is not None else 1
                    self.type = MediaType.TV
                    self._subtitle_flag = True
            else:
                season_all = SUBTITLE_SEASON_ALL_RE.search(title_text)
                total = _subtitle_number(season_all.group(1)) if season_all else None
                if total is not None and 1 <= total <= 100 \
                        and self.begin_season is None and self.begin_episode is None:
                    self.begin_season, self.end_season = 1, total
                    self.total_season = total
                    self.type = MediaType.TV
                    self._subtitle_flag = True
                elif SUBTITLE_FINAL_SEASON_RE.search(title_text) and self.type == MediaType.UNKNOWN:
                    self.type = MediaType.TV
                    self._subtitle_flag = True
        if not self.part:
            cn_part_match = CN_EPISODE_PART_RE.search(title_text)
            if cn_part_match:
                part_char = cn_part_match.group("br") or cn_part_match.group("bare")
                mapped_part = _CN_PART_LABEL_MAP.get(part_char)
                if mapped_part:
                    self.part = mapped_part
        if self.begin_episode is not None or self.total_episode > 0:
            return

        # 集/话及显式范围优先于综艺期数，日文语境或平行译名中的「第N期」按季处理不计入集数。
        # 当同段已含整季全集声明（如「全103期」）时，忽略星号包裹的局部画质备注（如「*第25集为1080p*」）。
        has_episode_all = bool(SUBTITLE_EPISODE_ALL_RE.search(title_text))
        episode_scan_text = (
            _SUBTITLE_STAR_NOTE_RE.sub(lambda m: " " * len(m.group(0)), title_text)
            if has_episode_all
            else title_text
        )
        candidates = []
        for match in SUBTITLE_EPISODE_RE.finditer(episode_scan_text):
            begin = _subtitle_number(match.group(1))
            end = _subtitle_number(match.group(2))
            if begin is None or begin >= 10000 \
                    or (end is not None and not 1 <= begin <= end < 10000):
                continue
            # 拦截经典系列电影中文译名（如「星球大战第四集：新希望」）：
            # 主标题无季集标记时，「中文片名+第X集+冒号副标题」视为电影片名序数而非剧集单集。
            if (
                match.group(3) == "集"
                and end is None
                and self.begin_season is None
                and self.begin_episode is None
                and self.type != MediaType.TV
                and match.group(0).startswith("第")
                and match.start() > 0
                and "\u4e00" <= episode_scan_text[match.start() - 1] <= "\u9fff"
                and episode_scan_text[match.end():].lstrip().startswith((":", "："))
            ):
                continue
            if match.group(3) == "期":
                if defer_period_episode:
                    continue
                if end is None and _is_japanese_season_period(
                    title_text, begin, prior_alias_seasons
                ):
                    continue
            candidates.append((int(match.group(3) == "期"), match.start(), begin, end,
                               end - begin + 1 if end is not None else 1))
        for match in TITLE_EPISODE_RE.finditer(episode_scan_text):
            candidates.append((0, match.start(), int(match.group(1)), None, 1))
        for match in SUBTITLE_EPISODE_RANGE_FIN_RE.finditer(episode_scan_text):
            if _SUBTITLE_VOLUME_PREFIX_RE.search(episode_scan_text[:match.start()]):
                continue
            begin, end = int(match.group(1)), int(match.group(2))
            if 1 <= begin <= end < 10000 and not (begin >= 1900 and end <= 2155):
                candidates.append((0, match.start(), begin, end, end - begin + 1))
        for match in SUBTITLE_BRACKET_EPISODE_RANGE_RE.finditer(episode_scan_text):
            if _SUBTITLE_VOLUME_PREFIX_RE.search(episode_scan_text[:match.start()]):
                continue
            begin, end = int(match.group(1)), int(match.group(2))
            if 1 <= begin < end < 10000 and not (begin >= 1900 and end <= 2155):
                candidates.append((0, match.start(), begin, end, end - begin + 1))
        for match in SUBTITLE_EPISODE_ALL_RE.finditer(title_text):
            total = _subtitle_number(match.group(1) or match.group(2))
            if total is not None and 1 <= total < 10000:
                candidates.append((2, match.start(), None, None, total))
        if candidates:
            _, _, begin, end, total = min(candidates, key=lambda item: item[:2])
            self.begin_episode, self.end_episode, self.total_episode = begin, end, total
            self.type = MediaType.TV
            self._subtitle_flag = True
    @property
    def season(self) -> str:
        """
        返回开始季、结束季字符串，确定是剧集没有季的返回S01
        """
        if self.begin_season is not None:
            return "S%s" % str(self.begin_season).rjust(2, "0") \
                if self.end_season is None \
                else "S%s-S%s" % \
                     (str(self.begin_season).rjust(2, "0"),
                      str(self.end_season).rjust(2, "0"))
        else:
            if self.type == MediaType.TV:
                return "S01"
            else:
                return ""

    @property
    def sea(self) -> str:
        """
        返回开始季字符串，确定是剧集没有季的返回空
        """
        if self.begin_season is not None:
            return self.season
        else:
            return ""

    @property
    def season_seq(self) -> str:
        """
        返回begin_season 的数字，电视剧没有季的返回1
        """
        if self.begin_season is not None:
            return str(self.begin_season)
        else:
            if self.type == MediaType.TV:
                return "1"
            else:
                return ""

    @property
    def season_list(self) -> List[int]:
        """
        返回季的数组
        """
        if self.begin_season is None:
            if self.type == MediaType.TV:
                return [1]
            else:
                return []
        elif self.end_season is not None:
            return [season for season in range(self.begin_season, self.end_season + 1)]
        else:
            return [self.begin_season]

    @property
    def episode(self) -> str:
        """
        返回开始集、结束集字符串
        """
        if self.begin_episode is not None:
            return "E%s" % str(self.begin_episode).rjust(2, "0") \
                if self.end_episode is None \
                else "E%s-E%s" % \
                     (
                         str(self.begin_episode).rjust(2, "0"),
                         str(self.end_episode).rjust(2, "0"))
        else:
            return ""

    @property
    def episode_list(self) -> List[int]:
        """
        返回集的数组，优先保留显式解析出的离散集号
        """
        if self._episode_list is not None:
            return list(self._episode_list)
        if self.begin_episode is None:
            return []
        elif self.end_episode is not None:
            return [episode for episode in range(self.begin_episode, self.end_episode + 1)]
        else:
            return [self.begin_episode]

    @property
    def episodes(self) -> str:
        """
        返回集的并列表达方式，用于支持单文件多集
        """
        episodes = self.episode_list
        if not episodes:
            return ""
        return "E%s" % "E".join(str(episode).rjust(2, '0') for episode in episodes)

    @property
    def episode_seqs(self) -> str:
        """
        返回单文件多集的集数表达方式，用于支持单文件多集
        """
        episodes = self.episode_list
        if episodes:
            # 集 xx
            if len(episodes) == 1:
                return str(episodes[0])
            else:
                return "%s-%s" % (episodes[0], episodes[-1])
        else:
            return ""

    @property
    def episode_seq(self) -> str:
        """
        返回begin_episode 的数字
        """
        episodes = self.episode_list
        if episodes:
            return str(episodes[0])
        else:
            return ""

    @property
    def season_episode(self) -> str:
        """
        返回季集字符串
        """
        if self.type == MediaType.TV:
            seaion = self.season
            episode = self.episode
            if seaion and episode:
                return "%s %s" % (seaion, episode)
            elif seaion:
                return "%s" % seaion
            elif episode:
                return "%s" % episode
        else:
            return ""
        return ""

    @property
    def resource_term(self) -> str:
        """
        返回资源类型字符串，含分辨率
        """
        parts = [
            str(part).strip()
            for part in (self.resource_type, self.resource_effect, self.resource_pix)
            if part and str(part).strip()
        ]
        return " ".join(parts)

    @property
    def edition(self) -> str:
        """
        返回资源类型字符串，不含分辨率
        """
        parts = [
            str(part).strip()
            for part in (self.resource_type, self.resource_effect)
            if part and str(part).strip()
        ]
        return " ".join(parts)

    @property
    def release_group(self) -> str:
        """
        返回发布组/字幕组字符串
        """
        if self.resource_team:
            return self.resource_team
        else:
            return ""

    @property
    def video_term(self) -> str:
        """
        返回视频编码
        """
        return self.video_encode or ""

    @property
    def audio_term(self) -> str:
        """
        返回音频编码
        """
        return self.audio_encode or ""

    @property
    def frame_rate(self) -> int:
        """
        返回帧率信息
        """
        return self.fps or None

    @staticmethod
    def extract_video_bit(value: Optional[str]) -> Optional[str]:
        """
        从标题或编码文本中提取视频位深标签（兼容 10bit 与动漫 Ma10p/Hi10p profile 写法）。
        """
        if not value:
            return None
        bit_match = VIDEO_BIT_RE.search(value)
        if not bit_match:
            return None
        bit_val = bit_match.group("bit") or bit_match.group("profile_bit")
        return f"{bit_val}bit" if bit_val else None

    def is_in_season(self, season: Union[list, int, str]) -> bool:
        """
        是否包含季
        """
        if isinstance(season, list):
            if self.end_season is not None:
                meta_season = list(range(self.begin_season, self.end_season + 1))
            else:
                if self.begin_season is not None:
                    meta_season = [self.begin_season]
                else:
                    meta_season = [1]

            return set(meta_season).issuperset(set(season))
        else:
            if self.end_season is not None:
                return self.begin_season <= int(season) <= self.end_season
            else:
                if self.begin_season is not None:
                    return int(season) == self.begin_season
                else:
                    return int(season) == 1

    def is_in_episode(self, episode: Union[list, int, str]) -> bool:
        """
        是否包含集（优先检查显式离散集列表）
        """
        if self._episode_list is not None:
            meta_episodes = set(self._episode_list)
            if isinstance(episode, list):
                return meta_episodes.issuperset(int(ep) for ep in episode)
            return int(episode) in meta_episodes
        if isinstance(episode, list):
            if self.begin_episode is None:
                return False
            if self.end_episode is not None:
                meta_episode = set(range(self.begin_episode, self.end_episode + 1))
            else:
                meta_episode = {self.begin_episode}
            return meta_episode.issuperset(int(ep) for ep in episode)
        if self.begin_episode is None:
            return False
        if self.end_episode is not None:
            return self.begin_episode <= int(episode) <= self.end_episode
        return int(episode) == self.begin_episode

    def set_season(self, sea: Union[list, int, str]):
        """
        更新季（兼容第 0 季）
        """
        if sea is None or sea == "" or (isinstance(sea, list) and not sea):
            return
        if isinstance(sea, list):
            if len(sea) == 1 and str(sea[0]).isdigit():
                self.begin_season = int(sea[0])
                self.end_season = None
                self.total_season = 1
            elif len(sea) > 1 and str(sea[0]).isdigit() and str(sea[-1]).isdigit():
                self.begin_season = int(sea[0])
                self.end_season = int(sea[-1])
                self.total_season = (self.end_season - self.begin_season) + 1
        elif str(sea).isdigit():
            self.begin_season = int(sea)
            self.end_season = None
            self.total_season = 1

    def set_episode(self, ep: Union[list, int, str]):
        """
        更新集（兼容第 0 集）
        """
        if ep is None or ep == "" or (isinstance(ep, list) and not ep):
            return
        if isinstance(ep, list):
            if len(ep) == 1 and str(ep[0]).isdigit():
                self._episode_list = None
                self.begin_episode = int(ep[0])
                self.end_episode = None
                self.total_episode = 1
            elif len(ep) > 1 and str(ep[0]).isdigit() and str(ep[-1]).isdigit():
                self._episode_list = None
                self.begin_episode = int(ep[0])
                self.end_episode = int(ep[-1])
                self.total_episode = (self.end_episode - self.begin_episode) + 1
        elif str(ep).isdigit():
            self._episode_list = None
            self.begin_episode = int(ep)
            self.end_episode = None
            self.total_episode = 1

    def set_episodes(self, begin: int, end: int):
        """
        设置开始集结束集，并清除此前的离散集号
        """
        self._episode_list = None
        if begin is not None:
            self.begin_episode = begin
        if end is not None:
            self.end_episode = end
        if self.begin_episode is not None and self.end_episode is not None:
            self.total_episode = (self.end_episode - self.begin_episode) + 1

    def set_episode_list(self, episodes: List[int]) -> None:
        """
        设置实际存在的离散集号，保留断档并同步集数范围

        :param episodes: 种子或文件中解析出的集号列表
        """
        normalized = sorted({int(episode) for episode in episodes if int(episode) >= 0})
        if not normalized:
            return
        self._episode_list = normalized
        self.begin_episode = normalized[0]
        self.end_episode = normalized[-1] if len(normalized) > 1 else None
        self.total_episode = len(normalized)

    def merge(self, meta: Self):
        """
        合并Meta信息
        """
        # 类型
        if self.type == MediaType.UNKNOWN \
                and meta.type != MediaType.UNKNOWN:
            self.type = meta.type
        # 名称
        if not self.name:
            self.cn_name = meta.cn_name
            self.en_name = meta.en_name
        # 未应用识别词时识别出的名称
        if not self.original_name:
            self.original_name = meta.original_name
        # 年份
        if not self.year:
            self.year = meta.year
        # 季
        if (self.type == MediaType.TV
                and self.begin_season is None):
            self.begin_season = meta.begin_season
            self.end_season = meta.end_season
            self.total_season = meta.total_season
        # 开始集
        if (self.type == MediaType.TV
                and self.begin_episode is None):
            self.begin_episode = meta.begin_episode
            self.end_episode = meta.end_episode
            self.total_episode = meta.total_episode
            self._episode_list = list(meta._episode_list) if meta._episode_list is not None else None
        # 版本
        if not self.resource_type:
            self.resource_type = meta.resource_type
        # 分辨率
        if not self.resource_pix:
            self.resource_pix = meta.resource_pix
        # 制作组/字幕组
        if not self.resource_team and meta.resource_team:
            self.resource_team = meta.resource_team
            self._release_group_source = (
                getattr(meta, "_release_group_source", None)
                or meta.org_string
                or meta.title
            )
        # 自定义占位符
        if not self.customization:
            self.customization = meta.customization
        # 流媒体平台
        if not self.web_source and meta.web_source:
            self.web_source = meta.web_source
        # 特效
        if not self.resource_effect:
            self.resource_effect = meta.resource_effect
        # 视频编码
        if not self.video_encode:
            self.video_encode = meta.video_encode
        # 视频位深
        if not self.video_bit:
            self.video_bit = meta.video_bit
        # 音频编码
        if not self.audio_encode:
            self.audio_encode = meta.audio_encode
        # 帧率信息
        if not self.fps:
            self.fps = meta.fps
        # Part
        if not self.part:
            self.part = meta.part
        # tmdbid
        if not self.tmdbid and meta.tmdbid:
            self.tmdbid = meta.tmdbid
        # doubanid
        if not self.doubanid and meta.doubanid:
            self.doubanid = meta.doubanid
        # bangumiid
        if not self.bangumiid and meta.bangumiid:
            self.bangumiid = meta.bangumiid
        # anilistid
        if not self.anilistid and meta.anilistid:
            self.anilistid = meta.anilistid
        # 通用媒体来源与ID
        if not self.media_source and meta.media_source:
            self.media_source = meta.media_source
        if not self.media_id and meta.media_id:
            self.media_id = meta.media_id
        # 剧集组
        if not self.episode_group and meta.episode_group:
            self.episode_group = meta.episode_group
        # 内容变体
        if not self.content_variant and meta.content_variant:
            self.content_variant = meta.content_variant
        # 应用的识别词（合并去重保序）
        if meta.apply_words:
            merged_words = list(self.apply_words or [])
            for word in meta.apply_words:
                if word not in merged_words:
                    merged_words.append(word)
            self.apply_words = merged_words

    def to_dict(self):
        """
        转为字典
        """
        dicts = vars(self).copy()
        dicts["type"] = self.type.value if self.type else None
        dicts["season_episode"] = self.season_episode
        dicts["edition"] = self.edition
        dicts["name"] = self.name
        dicts["episode_list"] = self.episode_list
        dicts["content_variant"] = self.content_variant
        return dicts

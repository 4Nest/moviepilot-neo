"""
过滤规则体积范围解析与剧集单集折算公共工具。

统一 `FilterModule`（规则组 `size_range`）与 `TorrentHelper.filter_torrent`
（订阅/搜索/工作流 `size`/`tv_size`/`movie_size`）的解析、单位换算、集数折算与诊断文案语义。
"""

from functools import lru_cache
import math
import re
from typing import Any, Dict, List, Optional, Tuple

import cn2an

from app.core.metainfo import MetaInfo
from app.schemas.types import MediaType
from app.utils.string import StringUtils

_SIZE_UNIT_MB = 1024.0 * 1024.0
_SIZE_UNIT_FACTORS: Dict[str, float] = {
    "": _SIZE_UNIT_MB,
    "B": 1.0,
    "K": 1024.0,
    "KB": 1024.0,
    "KIB": 1024.0,
    "M": _SIZE_UNIT_MB,
    "MB": _SIZE_UNIT_MB,
    "MIB": _SIZE_UNIT_MB,
    "G": 1024.0 ** 3,
    "GB": 1024.0 ** 3,
    "GIB": 1024.0 ** 3,
    "T": 1024.0 ** 4,
    "TB": 1024.0 ** 4,
    "TIB": 1024.0 ** 4,
}
_SIZE_VALUE_RE = re.compile(
    r"^(?P<num>(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?)\s*(?P<unit>(?:[KMGTP]i?B|[KMGTP]|B))?$",
    re.IGNORECASE | re.ASCII,
)
_SIZE_HAS_UNIT_RE = re.compile(
    r"(?:\d+(?:\.\d*)?|\.\d+)\s*(?:[KMGT]i?B|[KMGT]|B)\b",
    re.IGNORECASE | re.ASCII,
)
_ONGOING_PACK_EPISODE_RE = re.compile(
    r"(?:更新至|更新到|更至)\s*(?:第\s*)?(?:EP?)?([0-9一二三四五六七八九十百零两兩〇]+)\s*[集话話期幕]",
    re.IGNORECASE,
)
_COMPLETE_PACK_HINT_RE = re.compile(
    r"(?:全集|全季|合集|(?<![A-Za-z0-9])Complete(?![A-Za-z0-9]))",
    re.IGNORECASE,
)
_CN_DIGIT_TRANS = str.maketrans({"两": "二", "兩": "二", "〇": "零"})


def _parse_size_scalar_bytes(raw: str) -> Optional[float]:
    """
    将单个非负体积字符串（默认 MB，支持 B/K/M/G/T 及其 B/iB 变体）解析为字节数。
    """
    text = str(raw or "").strip()
    if not text:
        return None
    match = _SIZE_VALUE_RE.fullmatch(text)
    if not match:
        return None
    unit = (match.group("unit") or "").upper()
    factor = _SIZE_UNIT_FACTORS.get(unit)
    if factor is None:
        return None
    try:
        num = float(match.group("num"))
    except (TypeError, ValueError, OverflowError):
        return None
    if not math.isfinite(num) or num < 0:
        return None
    total = num * factor
    if not math.isfinite(total) or total < 0:
        return None
    return total


@lru_cache(maxsize=256)
def parse_size_range(size_range: str) -> Tuple[str, float, Optional[float]]:
    """
    解析体积过滤表达式，返回 ``(op, min_bytes, max_bytes)``。

    支持：
    - 比较符：``>=`` / ``>`` / ``<=`` / ``<``
    - 区间：``min-max``（自动交换反区间，支持两端各自带单位如 ``500M-4G``）
    - 单值：纯数字或带单位值（如 ``0``、``1000``、``1.5G``），按 ``>=`` 最小体积阈值处理
    - 默认单位 MB（1024*1024 字节），可选 B/K/KB/KiB/M/MB/MiB/G/GB/GiB/T/TB/TiB
    - 拒绝负数、NaN、Inf 与非法文本，返回 ``("unknown", 0.0, None)``
    """
    normalized = str(size_range or "").strip()
    if not normalized:
        return "unknown", 0.0, None
    try:
        if normalized.startswith(">="):
            value = _parse_size_scalar_bytes(normalized[2:])
            return ("gte", value, None) if value is not None else ("unknown", 0.0, None)
        if normalized.startswith(">"):
            value = _parse_size_scalar_bytes(normalized[1:])
            return ("gt", value, None) if value is not None else ("unknown", 0.0, None)
        if normalized.startswith("<="):
            value = _parse_size_scalar_bytes(normalized[2:])
            return ("lte", 0.0, value) if value is not None else ("unknown", 0.0, None)
        if normalized.startswith("<"):
            value = _parse_size_scalar_bytes(normalized[1:])
            return ("lt", 0.0, value) if value is not None else ("unknown", 0.0, None)
        if "-" in normalized:
            # 拦截形如 "-10" / "-10-200" / "100-" 的负值或残缺区间
            left, right = normalized.split("-", 1)
            left, right = left.strip(), right.strip()
            if not left or not right:
                return "unknown", 0.0, None
            min_bytes = _parse_size_scalar_bytes(left)
            max_bytes = _parse_size_scalar_bytes(right)
            if min_bytes is None or max_bytes is None:
                return "unknown", 0.0, None
            if min_bytes > max_bytes:
                min_bytes, max_bytes = max_bytes, min_bytes
            return "between", min_bytes, max_bytes
        # 单值最小体积阈值（对齐前端提示 `0/1-10` 与「最小资源文件体积」）
        single = _parse_size_scalar_bytes(normalized)
        if single is not None:
            return "gte", single, None
    except (TypeError, ValueError, OverflowError):
        return "unknown", 0.0, None
    return "unknown", 0.0, None


def format_size_rule_expected(size_range: str, *, size_rule: Optional[str] = None) -> str:
    """
    格式化体积规则的期望展示文本：已有显式单位时不再重复追加 ``MB``。
    """
    raw = str(size_range or "").strip()
    if not raw:
        return ""
    unit_suffix = "" if _SIZE_HAS_UNIT_RE.search(raw) else " MB"
    if size_rule == "gte":
        threshold = raw[2:].strip() if raw.startswith(">=") else raw
        return f">= {threshold}{unit_suffix}"
    if size_rule == "gt":
        threshold = raw[1:].strip() if raw.startswith(">") else raw
        return f"> {threshold}{unit_suffix}"
    if size_rule == "lte":
        threshold = raw[2:].strip() if raw.startswith("<=") else raw
        return f"<= {threshold}{unit_suffix}"
    if size_rule == "lt":
        threshold = raw[1:].strip() if raw.startswith("<") else raw
        return f"< {threshold}{unit_suffix}"
    return f"{raw}{unit_suffix}"


def format_actual_size(raw_size: float, episode_count: int = 1) -> str:
    """
    格式化实际体积诊断文本：多集合集补充折算后的单集体积与总集数。
    """
    safe_size = raw_size if math.isfinite(raw_size) and raw_size >= 0 else 0.0
    if episode_count > 1:
        per_ep = safe_size / episode_count
        return (
            f"{StringUtils.str_filesize(per_ep)}/集 "
            f"(总{StringUtils.str_filesize(safe_size)} / {episode_count}集)"
        )
    return StringUtils.str_filesize(safe_size)


def extract_ongoing_pack_episode_count(subtitle: Optional[str]) -> Optional[int]:
    """
    从无单集号的连载/整季合集副标题中提取「更新至/更至 N 集/期」的集数，仅用于体积折算兜底。
    """
    if not subtitle:
        return None
    match = _ONGOING_PACK_EPISODE_RE.search(subtitle)
    if not match:
        return None
    token = match.group(1).strip().translate(_CN_DIGIT_TRANS)
    try:
        value = int(cn2an.cn2an(token, mode="smart"))
    except (ValueError, TypeError):
        return None
    if 1 <= value <= 2000:
        return value
    return None


def extract_mediainfo_season_episodes(
    mediainfo: Any,
) -> Tuple[bool, Optional[int], Dict[int, int]]:
    """
    从 ``MediaInfo`` 抽取是否为剧集、默认目标季与各季集数映射 ``{season_number: episode_count}``。
    """
    if mediainfo is None:
        return False, None, {}
    raw_type = getattr(mediainfo, "type", None)
    is_tv = raw_type == MediaType.TV or (
        isinstance(raw_type, str)
        and raw_type.strip().casefold() in (MediaType.TV.value.casefold(), "tv")
    )
    default_season_raw = getattr(mediainfo, "season", None)
    default_season: Optional[int] = None
    if default_season_raw is not None and not isinstance(default_season_raw, bool):
        try:
            default_season = int(default_season_raw)
        except (TypeError, ValueError):
            default_season = None

    season_counts: Dict[int, int] = {}
    seasons_attr = getattr(mediainfo, "seasons", None)
    if isinstance(seasons_attr, dict):
        for raw_key, eps in seasons_attr.items():
            try:
                season_num = int(raw_key)
            except (TypeError, ValueError):
                continue
            if isinstance(eps, (list, tuple, set)) and len(eps) > 0:
                season_counts[season_num] = len(eps)
            elif isinstance(eps, int) and not isinstance(eps, bool) and eps > 0:
                season_counts[season_num] = eps

    season_info_attr = getattr(mediainfo, "season_info", None)
    if isinstance(season_info_attr, list):
        for item in season_info_attr:
            if not isinstance(item, dict):
                continue
            raw_s = item.get("season_number")
            raw_c = item.get("episode_count")
            if raw_s is None or raw_c is None:
                continue
            try:
                s_num = int(raw_s)
                ep_count = int(raw_c)
            except (TypeError, ValueError):
                continue
            if ep_count > 0 and ep_count > season_counts.get(s_num, 0):
                season_counts[s_num] = ep_count

    return is_tv, default_season, season_counts


def resolve_episode_count_for_size(
    *,
    title: Optional[str],
    subtitle: Optional[str] = None,
    meta: Any = None,
    mediainfo: Any = None,
    custom_words: Optional[List[str]] = None,
) -> int:
    """
    推算种子用于单集体积折算的有效集数：
    1. 优先采用 ``MetaInfo`` 解析出的 ``total_episode``（单集/区间/离散多集/全N集/[01-12]）；
    2. 无单集号且 ``total_episode == 0`` 时，先识别副标题「更新至/更至 N 集/期」；
    3. 仍为 0 且属于剧集时，结合 ``mediainfo`` 的 TMDB 各季集数（单季 / 多季范围 / 整剧合集）兜底；
    4. 电影或无可用集数信息时回退为 ``1``。
    """
    parsed = meta if meta is not None else MetaInfo(
        title=title or "",
        subtitle=subtitle or "",
        custom_words=custom_words,
    )
    total_episode = int(getattr(parsed, "total_episode", 0) or 0)
    if total_episode > 0:
        return total_episode
    if getattr(parsed, "begin_episode", None) is not None:
        return 1

    meta_type = getattr(parsed, "type", None)
    media_type = getattr(mediainfo, "type", None) if mediainfo is not None else None
    if meta_type == MediaType.MOVIE or media_type == MediaType.MOVIE:
        return 1

    # 连载/整季合集副标题（如「更新至第18期」「更至12集」）
    ongoing = extract_ongoing_pack_episode_count(subtitle)
    if ongoing and ongoing > 0:
        return ongoing

    is_tv_media, default_season, season_counts = extract_mediainfo_season_episodes(mediainfo)
    if not (meta_type == MediaType.TV or is_tv_media):
        return 1
    if not season_counts:
        return 1

    begin_season = getattr(parsed, "begin_season", None)
    end_season = getattr(parsed, "end_season", None)
    if begin_season is not None:
        if end_season is not None and end_season >= begin_season:
            multi_total = sum(
                season_counts.get(season_num, 0)
                for season_num in range(int(begin_season), int(end_season) + 1)
            )
            if multi_total > 0:
                return multi_total
        single_count = season_counts.get(int(begin_season), 0)
        if single_count > 0:
            return single_count

    if default_season is not None and season_counts.get(default_season, 0) > 0:
        return season_counts[default_season]

    regular_seasons = {s: c for s, c in season_counts.items() if s > 0 and c > 0}
    if regular_seasons:
        combined_text = f"{title or ''} {subtitle or ''}"
        if len(regular_seasons) == 1:
            return next(iter(regular_seasons.values()))
        if _COMPLETE_PACK_HINT_RE.search(combined_text):
            return sum(regular_seasons.values())

    return 1


def match_size_bytes(size_bytes: float, size_range: str) -> Tuple[bool, str]:
    """
    判定已折算的字节大小是否满足 ``size_range``，返回 ``(matched, size_rule)``。
    """
    size_rule, size_min, size_max = parse_size_range(size_range)
    if size_rule == "between" and size_max is not None:
        return size_min <= size_bytes <= size_max, size_rule
    if size_rule == "gte":
        return size_bytes >= size_min, size_rule
    if size_rule == "gt":
        return size_bytes > size_min, size_rule
    if size_rule == "lte" and size_max is not None:
        return size_bytes <= size_max, size_rule
    if size_rule == "lt" and size_max is not None:
        return size_bytes < size_max, size_rule
    return False, "unknown"

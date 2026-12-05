import regex as re

from app.core.config import settings
from app.core.meta.metabase import MetaBase
from app.utils.string import StringUtils

AUXILIARY_CN_STEM_FULLMATCH_RE = re.compile(
    r"^(双语|字幕|特效|内封|外挂|官译|简体|繁体|繁中|简中|中英|简英|多语|"
    r"国英|台粤|音轨|评论|国配|台配|粤语|韩语|日语|杜比|全景声|无损|中字|"
    r"国语|原声)+$"
)
PARENT_LATIN_TITLE_RE = re.compile(r"[A-Za-z]{2,}")
SEASON_EPISODE_CN_RE = re.compile(r"[第共]\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話]")
# 仅含小数集（如 12.5、00.5、E12.5）或特典/SP/OVA/OAD/NCOP 等编号的文件 stem，不应覆写父目录片名
DECIMAL_ONLY_STEM_RE = re.compile(
    r"^(?:S\d{1,2}[\s._-]*)?(?:EP?)?\d{1,4}\.[1-9]\d?$",
    re.IGNORECASE,
)
SPECIAL_ONLY_STEM_RE = re.compile(
    r"^(?:SP|OVA|OAD|OAV|NCOP|NCED|PV|CM|MENU|SPECIAL|EXTRA|BONUS)"
    r"(?:[\s._-]*(?:v\d+|\d{1,3}(?:\.\d+)?))?$",
    re.IGNORECASE,
)
SPECIAL_SEASON_DIR_RE = re.compile(
    r"^(?:Specials|SPs|Season[\s._-]*0+|S0+)$",
    re.IGNORECASE,
)


def is_special_season_dir(dir_name: str) -> bool:
    """判断目录名是否为标准特别季目录（Specials / SPs / Season 0 / S00 及配置项）。"""
    cleaned = (dir_name or "").strip()
    if not cleaned:
        return False
    if SPECIAL_SEASON_DIR_RE.fullmatch(cleaned):
        return True
    configured = getattr(settings, "RENAME_FORMAT_S0_NAMES", None) or []
    return any(cleaned.casefold() == str(item).strip().casefold() for item in configured if item)


def is_decimal_or_special_file_stem(stem: str) -> bool:
    """判断无后缀文件名是否仅为小数集或 SP/OVA/OAD/NCOP 特典标识。"""
    cleaned = (stem or "").strip()
    if not cleaned:
        return False
    return bool(
        DECIMAL_ONLY_STEM_RE.fullmatch(cleaned)
        or SPECIAL_ONLY_STEM_RE.fullmatch(cleaned)
    )


def should_use_parent_title_for_file_stem(
    stem: str, parent_dir_name: str, file_meta: MetaBase
) -> bool:
    """
    文件名（无后缀）是否仅为简繁体/字幕/特效等辅助说明，或仅为小数集/SP/OVA 特典标识，应改用父目录标题识别。
    要求：
    - 辅助中文 stem：纯中文且能被辅助关键词完全覆盖，且父目录含拉丁字母，避免纯中文目录误清空正片中文名
    - 小数集 / 特典 stem：仅含小数集号（如 12.5）或特典代号（如 SP01/OVA/NCOP01），避免覆写父目录片名
    """
    if not file_meta.isfile or not stem or not parent_dir_name:
        return False
    if any((
            file_meta.tmdbid, file_meta.doubanid,
            file_meta.bangumiid, file_meta.anilistid, file_meta.media_id,
    )):
        return False
    if is_decimal_or_special_file_stem(stem):
        return True
    if not PARENT_LATIN_TITLE_RE.search(parent_dir_name):
        return False
    if not StringUtils.is_all_chinese(stem):
        return False
    if len(stem) > 16:
        return False
    if not AUXILIARY_CN_STEM_FULLMATCH_RE.match(stem):
        return False
    if SEASON_EPISODE_CN_RE.search(stem):
        return False
    return True


def clear_parsed_title_for_parent_merge(meta: MetaBase) -> None:
    meta.cn_name = None
    meta.en_name = None
    meta.original_name = None

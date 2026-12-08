"""
整理重命名元数据补全（L1 下载历史回填 + L2 可开关按需 MediaInfo 本地视频头探针）。

设计原则：
1. L1（下载历史回填）：利用已有 ``DownloadHistory.torrent_name`` 与 ``torrent_description``，
   仅在无跨规格冲突的前提下向 ``file_meta`` 补齐缺失或半标可安全升级的技术/发行/变体字段，
   严禁覆写单集文件自身的片名、季号、集号或 Part，严禁整季/多集包向单集误注入衍生变体；
2. L2（按需 MediaInfo 探针）：受系统开关 ``SystemConfigKey.TransferMediaInfoProbe`` 控制（默认关闭），
   仅对本地常规视频文件及本地蓝光原盘目录（``BDMV/STREAM/*.m2ts``）生效（跳过远程存储、``.strm`` 与 ``.iso``）；
   先检查当前重命名模板实际引用的物理变量是否确实缺失，参数已齐时 0ms 零调用；探测结果按
   ``(resolved_path, mtime_ns, size)`` 做进程级缓存并限时超时，任何缺失二进制、超时或解析异常均静默降级不阻塞整理。
"""

from __future__ import annotations

from collections import OrderedDict
from dataclasses import dataclass
import json
from pathlib import Path
import re
import shutil
import subprocess
import threading
from typing import Any, Dict, Iterable, List, Optional, Sequence, Set, Tuple

from jinja2 import meta as jinja2_meta
from jinja2.sandbox import ImmutableSandboxedEnvironment

from app.core.config import settings
from app.core.meta.metabase import MetaBase
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.metainfo import MetaInfo
from app.db.systemconfig_oper import SystemConfigOper
from app.log import logger
from app.schemas.file import FileItem
from app.schemas.types import MediaType, SystemConfigKey

# 默认探针超时（秒）与进程级 LRU 缓存上限
MEDIAINFO_PROBE_TIMEOUT_SECONDS = 3.0
_PROBE_CACHE_MAX_SIZE = 512

# Jinja2 变量解析器（只读 AST，不执行模板）
_TEMPLATE_PARSE_ENV = ImmutableSandboxedEnvironment()
_TEMPLATE_VARS_CACHE_MAX = 64
_TEMPLATE_VARS_CACHE: "OrderedDict[str, frozenset[str]]" = OrderedDict()

# 进程级探测结果缓存：(resolved_path, mtime_ns, file_size) -> MediaInfoProbeResult
_PROBE_CACHE: "OrderedDict[Tuple[str, int, int], MediaInfoProbeResult]" = OrderedDict()
_PROBE_CACHE_LOCK = threading.Lock()
_MISSING_BIN_WARNED = False

# 模板变量 -> MetaBase 强物理属性（只要模板引用且为空即可触发按需探针；
# videoBit 与 fps 移出无条件强触发，避免 8bit/常规帧率标准片源误触发与命名污染）
_STRONG_PHYSICAL_FIELD_MAP: Dict[str, str] = {
    "videoFormat": "resource_pix",
    "resource_term": "resource_pix",
    "videoCodec": "video_encode",
    "audioCodec": "audio_encode",
}
# 仅在 4K / 高色深 / 高规格编码 / 裸文件等高概率漏标 HDR/DoVi 时触发的弱特效字段
_EFFECT_TEMPLATE_VARS = frozenset({"effect", "edition", "resource_term"})

# L2 允许额外探测的常规视频后缀（补足 settings.RMT_MEDIAEXT 未收录的 .webm 等）与严禁探测后缀
_EXTRA_PROBE_VIDEO_EXTS = frozenset({".webm", ".mts", ".vob", ".ogm", ".ogv", ".divx"})
_DISALLOWED_PROBE_EXTS = frozenset({".strm", ".iso"})

# 封面图片/附件伪视频轨过滤集合
_IMAGE_VIDEO_FORMATS = frozenset({"JPEG", "PNG", "MJPEG", "BMP", "GIF", "WEBP", "TIFF"})
# 评论/解说/口述影像音轨识别词，选主音轨时自动后置
_COMMENTARY_AUDIO_RE = re.compile(
    r"(?:commentary|director'?s?\s*comment|audio\s*description|descriptive|visual(?:ly)?\s*impaired|导评|评论音轨|解说|访谈|口述影像)",
    re.IGNORECASE,
)
# 纯位深占位值（含 10-Bit / 10-bit / 8-bit / 10bits / 10_bit / Hi10P / Hi10 / Ma10p 等）
_PURE_BIT_DEPTH_RE = re.compile(
    r"^(?:(?P<bit>8|10|12|16)[\s._-]*bits?|(?:hi|ma)(?P<profile_bit>8|10|12)p?)$",
    re.IGNORECASE,
)
# 字符串内部高色深位深匹配（如 "H265 10bit" / "10-Bit" / "Hi10P"）
_EMBEDDED_BIT_DEPTH_RE = re.compile(
    r"(?<![A-Za-z0-9])(?:(?P<bit>10|12|16)[\s._-]*bits?|(?:hi|ma)(?P<profile_bit>10|12)p?)(?![A-Za-z0-9])",
    re.IGNORECASE,
)
# 容器扩展名误充视频编码的占位值
_CONTAINER_PLACEHOLDER_ENCODE_RE = re.compile(
    r"^(?:mp4|mkv|avi|mov|flv|webm|rmvb|m4v|ts|m2ts)$",
    re.IGNORECASE,
)
# 从 MediaInfo 多值字段提取首个正数
_FIRST_NUMBER_RE = re.compile(r"\d+(?:\.\d+)?")
# 声道布局中的标准声道符号与 LFE `.1` 写法识别
_LAYOUT_LFE_DOT_RE = re.compile(r"\.1\b")
_LAYOUT_CHANNEL_TOKEN_RE = re.compile(
    r"^(?:L|R|C|M|LFE|LS|RS|LB|RB|CS|LSS|RSS|LSR|RSR|LW|RW|LT|RT|TFL|TFR|TBL|TBR|TSL|TSR|TC|VHL|VHR|CB)$",
    re.IGNORECASE,
)
# DoVi Profile 5（兼容 Profile 5 / Profile 05 / dvhe.05 / dvh1.05，无 HDR10 兼容层，绝不可误追加 HDR/HLG）
_DOVI_PROFILE_5_RE = re.compile(r"\bdv(?:he|h1)\.05\b|profile\s*0*5\b", re.IGNORECASE)

# L1 跨规格冲突 / 变体护栏 / 广告伪制作组识别正则
_DISC_RESOURCE_TYPE_RE = re.compile(
    r"(?:bluray|bdrip|remux|dvdrip|hddvd|\bbd\b|\bdvd\b)",
    re.IGNORECASE,
)
_HIGH_DYNAMIC_EFFECT_RE = re.compile(
    r"(?:hdr|dovi|dolby|hlg|vivid|\bdv\b)",
    re.IGNORECASE,
)
_PACK_OR_BONUS_MIX_RE = re.compile(
    r"(?:全\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[集期话話幕]"
    r"|共\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[集期话話幕]"
    r"|(?:第\s*)?\d{1,4}\s*[-~～–—至]\s*\d{1,4}\s*[集期话話幕]"
    r"|S\d{1,3}E\d{1,4}\s*[-~～–—]\s*E?\d{1,4}"
    r"|(?:含|附|带|附赠|附带|\+|＋)\s*(?:加更|先导|纯享|花絮|番外|特辑|衍生|彩蛋|超前|未播)"
    r"|全集|合集|Complete)",
    re.IGNORECASE,
)
_VIDEO_EXT_TAIL_RE = re.compile(
    r"\.(?:mp4|mkv|ts|avi|mov|m2ts|flv|wmv|rmvb|webm|m4v|mpg|mpeg|iso|strm)$",
    re.IGNORECASE,
)
_CAM_TS_RELEASE_RE = re.compile(
    r"(?:(?<![A-Za-z0-9])(?:HDTC|HDTS|TC|TS|CAM|HDCAM|TELESYNC|TELECINE)(?![A-Za-z0-9])|枪版|抢先枪版|抢先版|偷拍)",
    re.IGNORECASE,
)
_EXPLICIT_PILOT_RE = re.compile(
    r"(?:(?<![A-Za-z0-9])pilot(?![A-Za-z0-9])|先导|先導)",
    re.IGNORECASE,
)
_FAKE_AD_TEAM_DOMAIN_RE = re.compile(
    r"\.(?:com|net|org|tv|me|cn|cc|xyz|top|vip|info|la|io|uk|tw|hk)(?=$|[^A-Za-z0-9])",
    re.IGNORECASE,
)
_FAKE_AD_TEAM_SITE_RE = re.compile(
    r"(?:BT之家|电影天堂|電影天堂|阳光电影|陽光電影|飘花|飄花|动漫花园|動漫花園|蜜柑计划|蜜柑計劃|dytt|ygdy|piaohua|btbtt|dmhy|mikanani)",
    re.IGNORECASE,
)
_AUDIO_CHANNEL_NUM_RE = re.compile(r"\b(\d+\.\d+)\b")

# 伴随字幕同步字段分组
_PHYSICAL_SYNC_ATTRS: Tuple[str, ...] = (
    "resource_pix",
    "video_encode",
    "video_bit",
    "audio_encode",
    "resource_effect",
    "fps",
)
_RELEASE_SYNC_ATTRS: Tuple[str, ...] = (
    "resource_type",
    "web_source",
    "customization",
    "content_variant",
)


def _extract_high_bit_depth(value: Any) -> Optional[str]:
    """从位深或编码字符串中提取规范高色深（10bit/12bit/16bit）；8bit 与无效值返回 None。"""
    text = str(value or "").strip()
    if not text:
        return None
    match = _PURE_BIT_DEPTH_RE.fullmatch(text) or _EMBEDDED_BIT_DEPTH_RE.search(text)
    if not match:
        return None
    bit_str = match.group("bit") or match.group("profile_bit")
    if not bit_str:
        return None
    bit_num = int(bit_str)
    return f"{bit_num}bit" if bit_num in (10, 12, 16) else None


def _is_placeholder_video_encode(value: Any) -> bool:
    """判断视频编码值是否为空、纯位深占位（如 10-Bit/Hi10P）或容器占位（如 MP4/MKV/AVI）。"""
    text = str(value or "").strip()
    if not text:
        return True
    return bool(
        _PURE_BIT_DEPTH_RE.fullmatch(text)
        or _CONTAINER_PLACEHOLDER_ENCODE_RE.fullmatch(text)
    )


def _is_missing_video_encode(meta: MetaBase) -> bool:
    """判断视频编码是否缺失（空值、纯位深占位或容器占位均视为缺失）。"""
    return _is_placeholder_video_encode(getattr(meta, "video_encode", None))


def _canonical_resolution_tier(pix: Any) -> Optional[str]:
    """将分辨率字符串归一化到标准档位，供 L1 跨规格冲突校验与半标升级复用。"""
    text = str(pix or "").strip().lower()
    if not text:
        return None
    if text in ("4320p", "4320i", "8k"):
        return "4320p"
    if text in ("2160p", "2160i", "4k"):
        return "2160p"
    if text in ("1440p", "1440i", "2k"):
        return "1440p"
    if text in ("1080p", "1080i"):
        return "1080p"
    if text in ("720p", "720i"):
        return "720p"
    if text in ("576p", "576i"):
        return "576p"
    if text in ("480p", "480i"):
        return "480p"
    return text


def _video_codec_family(codec: Any) -> Optional[str]:
    """提取视频编码所属编码族，用于识别跨编码族冲突（如 H264 vs H265/AV1）。"""
    text = str(codec or "").strip()
    if not text or _is_placeholder_video_encode(text):
        return None
    base = _EMBEDDED_BIT_DEPTH_RE.sub("", text).strip().upper()
    compact = re.sub(r"[\s._\-]+", "", base)
    if not compact:
        return None
    if compact in ("H265", "X265", "HEVC"):
        return "hevc"
    if compact in ("H264", "X264", "AVC"):
        return "avc"
    if compact == "AV1":
        return "av1"
    if compact == "VP9":
        return "vp9"
    if compact == "VP8":
        return "vp8"
    if compact == "VC1":
        return "vc1"
    if compact in ("MPEG2", "MPEG"):
        return "mpeg2"
    if compact in ("MPEG4", "XVID", "DIVX"):
        return "mpeg4"
    if compact in ("AVS2", "AVS3", "AVS+"):
        return "avs"
    return compact.lower()


def _is_ad_or_fake_release_group(team: Any) -> bool:
    """识别野生 BT 域名或广告搬运站伪制作组，避免污染 releaseGroup。"""
    text = str(team or "").strip()
    if not text:
        return True
    return bool(
        _FAKE_AD_TEAM_DOMAIN_RE.search(text)
        or _FAKE_AD_TEAM_SITE_RE.search(text)
    )


def _audio_codec_family(audio: Any) -> Optional[str]:
    """提取音频编码主族，用于判断是否属于同音轨族的无冲突精化升级。"""
    text = str(audio or "").strip().upper()
    if not text:
        return None
    if text.startswith(("DDP", "DD+", "DDPA", "EAC3", "E-AC-3")):
        return "ddp"
    if text.startswith("TRUEHD"):
        return "truehd"
    if text.startswith("DTS"):
        return "dts"
    if text.startswith(("AC3", "AC-3", "DD")):
        return "ac3"
    if text.startswith("AC4") or text.startswith("AC-4"):
        return "ac4"
    if text.startswith("AAC"):
        return "aac"
    if text.startswith("FLAC"):
        return "flac"
    if text.startswith(("LPCM", "PCM")):
        return "lpcm"
    if text.startswith("OPUS"):
        return "opus"
    return None


def _can_upgrade_resource_effect(current: str, candidate: str) -> bool:
    """判断同规格特效是否可安全精化（如 HDR -> HDR DoVi / HDR10+ DoVi），严禁覆盖 SDR 或跨体系覆写。"""
    cur_low = current.strip().lower()
    cand_low = candidate.strip().lower()
    if not cur_low or not cand_low or cur_low == cand_low or "sdr" in cur_low or "sdr" in cand_low:
        return False
    cur_tokens = cur_low.split()
    cand_tokens = cand_low.split()
    if len(cand_tokens) < len(cur_tokens):
        return False
    if cur_tokens in (["hdr"], ["hdr10"]):
        return any(tok.startswith("hdr") for tok in cand_tokens) and (
            len(cand_tokens) > 1
            or any(tok in ("hdr10+", "hdr10plus", "hdrvivid") for tok in cand_tokens)
        )
    if cur_tokens in (["dovi"], ["dv"], ["dolby", "vision"]):
        return (
            any(tok in ("dovi", "dv", "dolby") for tok in cand_tokens)
            and len(cand_tokens) > len(cur_tokens)
        )
    if cur_tokens == ["hlg"]:
        return "hlg" in cand_tokens and len(cand_tokens) > 1
    return False


def _can_upgrade_audio_encode(current: str, candidate: str) -> bool:
    """判断无声道/无 Atmos 简写音轨是否可安全升级为同族完整规格（如 DDP -> DDP 5.1 Atmos）。"""
    cur_clean = current.strip()
    cand_clean = candidate.strip()
    if not cur_clean or not cand_clean or cur_clean.casefold() == cand_clean.casefold():
        return False
    cur_family = _audio_codec_family(cur_clean)
    cand_family = _audio_codec_family(cand_clean)
    if not cur_family or cur_family != cand_family:
        return False
    cur_ch = _AUDIO_CHANNEL_NUM_RE.search(cur_clean)
    cand_ch = _AUDIO_CHANNEL_NUM_RE.search(cand_clean)
    cur_upper = cur_clean.upper()
    cand_upper = cand_clean.upper()
    cur_has_atmos = "ATMOS" in cur_upper
    cand_has_atmos = "ATMOS" in cand_upper

    # 1. 当前缺声道，候选携带更完整的声道或 Atmos（同子族前缀一致，避免 DTS-HD HR 被改写为 DTS-HD MA）
    if not cur_ch:
        if not (cand_ch or cand_has_atmos):
            return False
        if cur_family == "dts":
            if "HR" in cur_upper and "HR" not in cand_upper:
                return False
            if "MA" in cur_upper and "MA" not in cand_upper:
                return False
            if ("DTS-X" in cur_upper or "DTS:X" in cur_upper) and not (
                "DTS-X" in cand_upper or "DTS:X" in cand_upper
            ):
                return False
        return True

    # 2. 已有声道时，仅当声道严格一致且候选补充了 Atmos 才允许升级
    if cand_ch and cur_ch.group(1) == cand_ch.group(1) and cand_has_atmos and not cur_has_atmos:
        return True
    return False


def _can_upgrade_resource_type(
    current: str,
    candidate: str,
    *,
    effective_pix_tier: Optional[str],
) -> bool:
    """判断半标资源类型是否可安全升级（WEB -> WEB-DL、2160p 下 BluRay -> UHD BluRay REMUX）。"""
    cur_low = current.strip().lower()
    cand_low = candidate.strip().lower()
    if not cur_low or not cand_low or cur_low == cand_low:
        return False
    if cur_low == "web" and cand_low in ("web-dl", "webrip"):
        return True
    if cur_low in ("bluray", "bd", "uhd bluray"):
        if "bluray" not in cand_low or "bdrip" in cand_low:
            return False
        if "uhd" in cand_low and effective_pix_tier not in ("2160p", "4320p"):
            return False
        if cur_low == "uhd bluray" and "uhd" not in cand_low:
            return False
        return len(cand_low.split()) > len(cur_low.split()) or (
            cur_low == "bd" and "bluray" in cand_low
        )
    return False


@dataclass(frozen=True)
class MediaInfoProbeResult:
    """
    从本地视频文件头提取并规范化后的物理技术参数。
    """

    resource_pix: Optional[str] = None
    video_encode: Optional[str] = None
    video_bit: Optional[str] = None
    audio_encode: Optional[str] = None
    resource_effect: Optional[str] = None
    fps: Optional[int] = None

    def is_empty(self) -> bool:
        """是否未提取出任何有效字段。"""
        return not any(
            (
                self.resource_pix,
                self.video_encode,
                self.video_bit,
                self.audio_encode,
                self.resource_effect,
                self.fps is not None,
            )
        )


def clear_mediainfo_probe_cache() -> None:
    """清空进程级 MediaInfo 探针缓存与缺失告警状态（供测试及热重置使用）。"""
    global _MISSING_BIN_WARNED
    with _PROBE_CACHE_LOCK:
        _PROBE_CACHE.clear()
        _TEMPLATE_VARS_CACHE.clear()
        _MISSING_BIN_WARNED = False


def is_mediainfo_probe_enabled() -> bool:
    """读取系统配置开关 ``TransferMediaInfoProbe``，默认关闭。"""
    try:
        raw = SystemConfigOper().get(SystemConfigKey.TransferMediaInfoProbe)
    except Exception:
        return False
    if isinstance(raw, bool):
        return raw
    if isinstance(raw, str):
        return raw.strip().lower() in ("1", "true", "yes", "on")
    if isinstance(raw, (int, float)):
        return bool(raw)
    return False


def extract_template_variables(template_string: Optional[str]) -> frozenset[str]:
    """提取 Jinja2 重命名模板中引用的全部顶层变量名（带缓存，语法异常时兜底正则提取）。"""
    text = (template_string or "").strip()
    if not text:
        return frozenset()
    with _PROBE_CACHE_LOCK:
        cached = _TEMPLATE_VARS_CACHE.get(text)
        if cached is not None:
            _TEMPLATE_VARS_CACHE.move_to_end(text)
            return cached
    try:
        ast_node = _TEMPLATE_PARSE_ENV.parse(text)
        variables = frozenset(jinja2_meta.find_undeclared_variables(ast_node))
    except Exception:
        variables = frozenset(re.findall(r"\b([A-Za-z_][A-Za-z0-9_]*)\b", text))
    with _PROBE_CACHE_LOCK:
        _TEMPLATE_VARS_CACHE[text] = variables
        _TEMPLATE_VARS_CACHE.move_to_end(text)
        while len(_TEMPLATE_VARS_CACHE) > _TEMPLATE_VARS_CACHE_MAX:
            _TEMPLATE_VARS_CACHE.popitem(last=False)
    return variables


def _resolve_active_rename_formats(
    meta: MetaBase,
    rename_formats: Optional[Sequence[str]] = None,
) -> List[str]:
    """解析当前文件可能用到的重命名格式模板集合。"""
    if rename_formats is not None:
        return [fmt for fmt in rename_formats if fmt]
    mtype = getattr(meta, "type", None)
    if mtype == MediaType.MOVIE:
        return [settings.RENAME_FORMAT(MediaType.MOVIE)]
    if mtype == MediaType.TV:
        return [settings.RENAME_FORMAT(MediaType.TV)]
    # 尚未判定电影/剧集时取两者并集，避免漏补
    return [
        settings.RENAME_FORMAT(MediaType.MOVIE),
        settings.RENAME_FORMAT(MediaType.TV),
    ]


def _is_high_prob_hdr_or_bit_candidate(meta: MetaBase) -> bool:
    """判断是否属于高概率存在 HDR/DoVi 或 10bit+ 的片源（4K/高色深/H265/AV1/VP9/无分辨率裸文件）。"""
    pix = str(getattr(meta, "resource_pix", "") or "").strip().lower()
    video_bit = str(getattr(meta, "video_bit", "") or "").strip().lower()
    video_encode = str(getattr(meta, "video_encode", "") or "").strip().lower()
    resource_effect = str(getattr(meta, "resource_effect", "") or "").strip().lower()
    if not pix or pix in ("2160p", "4k", "4320p", "8k"):
        return True
    if _extract_high_bit_depth(video_bit) or _extract_high_bit_depth(video_encode):
        return True
    if any(tok in video_encode for tok in ("h265", "hevc", "x265", "av1", "vp9")):
        return True
    if resource_effect and "sdr" not in resource_effect and _HIGH_DYNAMIC_EFFECT_RE.search(resource_effect):
        return True
    return False


def needs_mediainfo_probe(
    meta: MetaBase,
    rename_formats: Optional[Sequence[str]] = None,
) -> bool:
    """
    判断当前元数据是否确实缺少重命名模板所需的物理技术参数。

    规则：
    - 模板引用的任意强物理字段（分辨率/视频编码/音频编码）为空或为占位值 → 需要探测；
    - 模板引用 ``effect`` / ``edition`` / ``resource_term`` 且 ``resource_effect`` 为空，
      且属于 4K / 10bit+ / H265 / AV1 / VP9 / 无分辨率裸文件等高概率片源 → 需要探测；
    - 模板引用 ``videoBit`` 且缺失位深：仅在缺失任一强物理字段或满足高概率条件时触发；
    - 模板引用 ``fps`` 且缺失帧率：仅在缺失任一强物理字段（裸/半标文件）时触发；
    - 其余（例如参数齐全的 1080p SDR 8bit 片源或全齐标准 PT）→ 直接返回 False，0ms 零调用。
    """
    if not meta:
        return False
    templates = _resolve_active_rename_formats(meta, rename_formats=rename_formats)
    referenced: Set[str] = set()
    for tpl in templates:
        referenced.update(extract_template_variables(tpl))
    if not referenced:
        return False

    for tpl_var, attr_name in _STRONG_PHYSICAL_FIELD_MAP.items():
        if tpl_var not in referenced:
            continue
        if attr_name == "video_encode":
            if _is_missing_video_encode(meta):
                return True
        elif not getattr(meta, attr_name, None):
            return True

    missing_any_strong = (
        not getattr(meta, "resource_pix", None)
        or _is_missing_video_encode(meta)
        or not getattr(meta, "audio_encode", None)
    )
    is_high_prob = _is_high_prob_hdr_or_bit_candidate(meta)

    if (referenced & _EFFECT_TEMPLATE_VARS) and not getattr(meta, "resource_effect", None):
        if is_high_prob:
            return True

    if "videoBit" in referenced and not getattr(meta, "video_bit", None):
        if missing_any_strong or is_high_prob:
            return True

    if "fps" in referenced and getattr(meta, "fps", None) is None:
        if missing_any_strong:
            return True

    return False


def _as_float(value: Any) -> Optional[float]:
    if value is None:
        return None
    text = str(value).strip()
    if not text:
        return None
    try:
        return float(text)
    except (TypeError, ValueError):
        # 兼容 MediaInfo 双层流多值写法（如 "8 / 6"、"Object Based / 8"、"23.976 / 23.976"）
        for part in text.split("/"):
            match = _FIRST_NUMBER_RE.search(part)
            if match:
                try:
                    return float(match.group(0))
                except ValueError:
                    continue
        return None


def _as_int(value: Any) -> Optional[int]:
    num = _as_float(value)
    if num is None:
        return None
    return int(round(num))


def _extract_audio_channel_count(value: Any) -> Optional[int]:
    """
    提取音轨真实声道数，显式跳过 Atmos / DTS:X 的对象数分段
    （如 ``"15 objects / 6"``、``"11 objects / 8"``、``"Object Based / 8"``）。
    """
    if value is None:
        return None
    text = str(value).strip()
    if not text:
        return None
    try:
        num = int(round(float(text)))
        return num if num > 0 else None
    except (TypeError, ValueError):
        pass
    for part in text.split("/"):
        if "object" in part.lower():
            continue
        match = _FIRST_NUMBER_RE.search(part)
        if match:
            try:
                num = int(round(float(match.group(0))))
                if num > 0:
                    return num
            except ValueError:
                continue
    return None


def _count_channels_from_layout(layout: str) -> Optional[int]:
    """当 Channels 仅含 object 描述时，从标准 ChannelLayout（如 'L R C LFE Ls Rs'）统计真实声道数。"""
    if not layout or "object" in layout.lower():
        return None
    tokens = [tok for tok in re.split(r"[\s,/]+", layout.strip()) if tok]
    if not tokens:
        return None
    if all(_LAYOUT_CHANNEL_TOKEN_RE.fullmatch(tok) for tok in tokens):
        return len(tokens)
    return None


def _is_image_video_track(track: Dict[str, Any]) -> bool:
    fmt = str(track.get("Format") or "").strip().upper()
    codec_id = str(track.get("CodecID") or "").strip().upper()
    if fmt in _IMAGE_VIDEO_FORMATS or "MJPEG" in codec_id:
        return True
    return False


def _select_primary_video_track(tracks: Iterable[Dict[str, Any]]) -> Optional[Dict[str, Any]]:
    candidates = [
        t for t in tracks
        if isinstance(t, dict)
        and str(t.get("@type") or "").lower() == "video"
        and not _is_image_video_track(t)
    ]
    if not candidates:
        return None
    for track in candidates:
        if str(track.get("Default") or "").strip().lower() == "yes":
            return track
    return candidates[0]


def _select_primary_audio_track(tracks: Iterable[Dict[str, Any]]) -> Optional[Dict[str, Any]]:
    candidates = [
        t for t in tracks
        if isinstance(t, dict) and str(t.get("@type") or "").lower() == "audio"
    ]
    if not candidates:
        return None

    def _is_commentary(track: Dict[str, Any]) -> bool:
        title = str(track.get("Title") or "")
        return bool(title and _COMMENTARY_AUDIO_RE.search(title))

    non_commentary = [t for t in candidates if not _is_commentary(t)]
    pool = non_commentary or candidates
    for track in pool:
        if str(track.get("Default") or "").strip().lower() == "yes":
            return track
    return pool[0]


def _normalize_resolution(video_track: Dict[str, Any]) -> Optional[str]:
    width = _as_int(video_track.get("Width") or video_track.get("Sampled_Width")) or 0
    height = _as_int(video_track.get("Height") or video_track.get("Sampled_Height")) or 0
    if width <= 0 and height <= 0:
        return None
    scan_type = str(video_track.get("ScanType") or "").strip().lower()
    is_interlaced = scan_type in ("interlaced", "mbaff", "paff")

    # 按长边/短边综合映射：兼容 2.39:1 宽银幕（1920x800）、21:9 超宽 1080p（2560x1080）、
    # 4:3 老片（1440x1080）与 9:16 竖屏（1080x1920），防止竖屏 1080x1920 误判 2160p 或 2560x1080 误判 1440p。
    long_side = max(width, height)
    short_side = min(width, height)

    if long_side >= 7000 or short_side >= 4000:
        return "4320p"
    if long_side >= 3200 or short_side >= 1800:
        return "2160p"
    if short_side >= 1300 or (long_side >= 2400 and short_side >= 1200):
        return "1440p"
    if long_side >= 1600 or short_side >= 900:
        return "1080i" if is_interlaced else "1080p"
    if long_side >= 1100 or short_side >= 650:
        return "720p"
    if short_side >= 540 or long_side >= 900:
        return "576i" if is_interlaced else "576p"
    if short_side >= 420 or long_side >= 640:
        return "480i" if is_interlaced else "480p"
    return None


def _normalize_video_codec(video_track: Dict[str, Any]) -> Optional[str]:
    fmt = str(video_track.get("Format") or "").strip().upper()
    codec_id = str(video_track.get("CodecID") or "").strip().upper()
    fmt_ver = str(video_track.get("Format_Version") or "").strip()

    if fmt in ("HEVC", "H.265", "H265") or "HEVC" in codec_id or "HVC1" in codec_id or "HEV1" in codec_id:
        return "H265"
    if fmt in ("AVC", "H.264", "H264") or "AVC" in codec_id or "H264" in codec_id:
        return "H264"
    if fmt == "AV1" or "AV01" in codec_id or "AV1" in codec_id:
        return "AV1"
    if fmt == "VP9" or "VP9" in codec_id:
        return "VP9"
    if fmt == "VP8" or "VP8" in codec_id:
        return "VP8"
    if fmt in ("VC-1", "VC1") or "WVC1" in codec_id or "VC1" in codec_id:
        return "VC1"
    if fmt in ("AVS3", "AVS3 VIDEO") or "AVS3" in codec_id or (fmt == "AVS VIDEO" and "3" in fmt_ver):
        return "AVS3"
    if fmt in ("AVS2", "AVS2 VIDEO") or "AVS2" in codec_id or (fmt == "AVS VIDEO" and "2" in fmt_ver):
        return "AVS2"
    if fmt == "XVID" or "XVID" in codec_id:
        return "XVID"
    if fmt == "DIVX" or "DIVX" in codec_id or "DX50" in codec_id or "DX50" in fmt:
        return "DIVX"
    if fmt in ("RV40", "REALVIDEO 4") or "RV40" in codec_id or fmt.startswith("REALVIDEO"):
        return "RV40"
    if (
        fmt in ("WMV", "WMV1", "WMV2", "WMV3")
        or fmt.startswith("WINDOWS MEDIA VIDEO")
        or codec_id in ("WMV1", "WMV2", "WMV3")
    ):
        return "WMV"
    if fmt == "MPEG VIDEO":
        return "MPEG2" if "2" in fmt_ver else "MPEG"
    if fmt == "MPEG-4 VISUAL":
        return "MPEG4"
    return None


def _normalize_video_bit(video_track: Dict[str, Any]) -> Optional[str]:
    """仅返回高色深（10bit/12bit/16bit），普通 8bit 返回 None 避免污染标准命名。"""
    bit_depth = _as_int(video_track.get("BitDepth"))
    if bit_depth in (10, 12, 16):
        return f"{bit_depth}bit"
    if bit_depth is not None and bit_depth <= 8:
        return None
    profile = str(video_track.get("Format_Profile") or "")
    if "Main 10" in profile or "High 10" in profile:
        return "10bit"
    if "Main 12" in profile:
        return "12bit"
    return None


def _normalize_video_effect(video_track: Dict[str, Any]) -> Optional[str]:
    """
    提取并规范化 HDR/DoVi/HLG/HDRVivid 特效字符串，顺序与拼写 100% 对齐
    ``MetaVideo._effect_sort_key``（HDR/HLG 在前，DoVi 在后，HDRVivid 无空格），确保二次整理幂等。
    """
    hdr_format = str(video_track.get("HDR_Format") or "")
    hdr_commercial = str(video_track.get("HDR_Format_Commercial") or "")
    hdr_compat = str(video_track.get("HDR_Format_Compatibility") or "")
    hdr_profile = str(video_track.get("HDR_Format_Profile") or "")
    transfer = str(
        video_track.get("transfer_characteristics")
        or video_track.get("Transfer_Characteristics")
        or video_track.get("transfer_characteristics_Original")
        or video_track.get("Transfer_Characteristics_Original")
        or ""
    )
    combined = " ".join(part for part in (hdr_format, hdr_commercial, hdr_compat, hdr_profile) if part)
    combined_low = combined.lower()
    hdr_format_low = hdr_format.lower()
    compat_low = hdr_compat.lower()
    transfer_low = transfer.lower()

    effects: List[str] = []
    has_dovi = "dolby vision" in combined_low or "dvhe" in combined_low or "dvh1" in combined_low
    is_dovi_p5 = has_dovi and bool(_DOVI_PROFILE_5_RE.search(combined))

    # DoVi Profile 5（IPT 无兼容层）或明确仅兼容 SDR（P8.2）时严禁误标 HDR/HLG；
    # 兼容 HDR_Format 文本直接含 "HDR10 compatible"（无独立 HDR_Format_Compatibility）
    dovi_has_hdr10_compat = (
        has_dovi
        and not is_dovi_p5
        and (
            "hdr10" in compat_low
            or "blu-ray" in compat_low
            or "smpte st 2086" in hdr_format_low
            or "hdr10" in hdr_format_low
            or "hdr10" in hdr_commercial.lower()
        )
    )
    has_hdr_vivid = "hdr vivid" in combined_low or "hdrvivid" in combined_low or "cuva" in combined_low
    has_hdr10_plus = (
        "hdr10+" in combined_low
        or "smpte st 2094" in combined_low
    ) and not has_hdr_vivid
    has_hdr10 = (
        "hdr10" in combined_low
        or "smpte st 2086" in combined_low
        or "smpte st 2084" in transfer_low
        or "pq" in transfer_low
    )
    has_hlg = "hlg" in combined_low or "hlg" in transfer_low

    # 先追加 HDR10+ / HDRVivid / HDR / HLG，最后追加 DoVi，与 MetaVideo 完全对齐
    if has_hdr10_plus:
        effects.append("HDR10+")
    elif has_hdr_vivid:
        effects.append("HDRVivid")
    elif has_hdr10:
        if (not has_dovi) or dovi_has_hdr10_compat:
            effects.append("HDR")

    if has_hlg and "HLG" not in effects and not is_dovi_p5:
        effects.append("HLG")

    if has_dovi:
        effects.append("DoVi")

    return " ".join(effects) if effects else None


def _normalize_fps(
    video_track: Dict[str, Any],
    general_track: Optional[Dict[str, Any]] = None,
) -> Optional[int]:
    """
    提取并规范化高帧率（>= 48fps，如 48/50/60/120fps）；
    常规 24/25/30fps 返回 None 避免污染标准命名，且跳过视频轨 FrameRate='0' 防止短路 general_track。
    """
    candidates = (
        video_track.get("FrameRate"),
        video_track.get("FrameRate_Original"),
        general_track.get("FrameRate") if general_track else None,
    )
    fps_val: Optional[float] = None
    for raw in candidates:
        parsed = _as_float(raw)
        if parsed is not None and 1.0 < parsed <= 240.0:
            fps_val = parsed
            break
    if fps_val is None:
        return None
    rounded = int(round(fps_val))
    return rounded if rounded >= 48 else None


def _format_audio_channels(audio_track: Dict[str, Any]) -> Optional[str]:
    layout = str(
        audio_track.get("ChannelLayout")
        or audio_track.get("ChannelLayout_Original")
        or audio_track.get("ChannelPositions")
        or ""
    ).strip().upper()
    channels = (
        _extract_audio_channel_count(audio_track.get("Channels"))
        or _extract_audio_channel_count(audio_track.get("Channels_Original"))
        or _count_channels_from_layout(layout)
    )
    if not channels or channels <= 0:
        return None
    has_layout = bool(layout)
    has_lfe = ("LFE" in layout) or bool(_LAYOUT_LFE_DOT_RE.search(layout))
    if channels == 8:
        return "7.1" if (has_lfe or not has_layout) else "8.0"
    if channels == 7:
        return "6.1" if has_lfe else "7.0"
    if channels == 6:
        return "5.1" if (has_lfe or not has_layout) else "6.0"
    if channels == 5:
        return "4.1" if has_lfe else "5.0"
    if channels == 4:
        return "3.1" if has_lfe else "4.0"
    if channels == 3:
        return "2.1" if has_lfe else "3.0"
    if channels == 2:
        return "2.0"
    if channels == 1:
        return "1.0"
    return f"{channels - 1}.1" if has_lfe else f"{channels}.0"


def _normalize_audio_codec(audio_track: Dict[str, Any]) -> Optional[str]:
    fmt = str(audio_track.get("Format") or "").strip().upper()
    commercial = str(audio_track.get("Format_Commercial_IfAny") or "").strip().upper()
    additional = str(audio_track.get("Format_AdditionalFeatures") or "").strip().upper()
    codec_id = str(audio_track.get("CodecID") or "").strip().upper()
    combined = f"{fmt} {commercial} {additional} {codec_id}"
    channels = _format_audio_channels(audio_track)
    has_atmos = "ATMOS" in combined or "JOC" in combined or "16-CH" in combined

    base: Optional[str] = None
    suffix_atmos = False

    if "MLP FBA" in fmt or "TRUEHD" in combined:
        base = "TrueHD"
        suffix_atmos = has_atmos
    elif fmt.startswith("E-AC-3") or "DOLBY DIGITAL PLUS" in commercial or "EAC3" in codec_id:
        base = "DDP"
        suffix_atmos = has_atmos
    elif fmt.startswith("AC-4") or "AC-4" in commercial or "AC4" in codec_id:
        base = "AC4"
        suffix_atmos = has_atmos
    elif fmt.startswith("AC-3") or "DOLBY DIGITAL" in commercial or "AC3" in codec_id:
        base = "AC3"
    elif fmt.startswith("DTS") or "DTS" in commercial:
        dts_detail = f"{fmt} {additional} {commercial}"
        if "XLL X" in dts_detail or "DTS:X" in dts_detail or "DTS-X" in dts_detail:
            base = "DTS-X"
        elif "XLL" in dts_detail or "MASTER AUDIO" in dts_detail or "DTS-HD MA" in dts_detail:
            base = "DTS-HD MA"
        elif "XBR" in dts_detail or "HIGH RESOLUTION" in dts_detail or "DTS-HD HR" in dts_detail:
            base = "DTS-HD HR"
        else:
            base = "DTS"
    elif fmt == "AAC" or "AAC" in codec_id:
        base = "AAC"
    elif fmt == "FLAC":
        base = "FLAC"
    elif fmt == "OPUS":
        base = "Opus"
    elif fmt == "PCM" or "LPCM" in combined:
        base = "LPCM"
    elif fmt == "MPEG AUDIO":
        profile = str(audio_track.get("Format_Profile") or "").upper()
        base = "MP3" if "LAYER 3" in profile else "MP2"
    elif fmt == "VORBIS":
        base = "Vorbis"
    elif fmt == "ALAC":
        base = "ALAC"
    elif fmt == "WMA" or fmt.startswith("WMA") or "WINDOWS MEDIA AUDIO" in combined or "WMA" in codec_id:
        base = "WMA"
    elif fmt == "AV3A" or "AV3A" in combined or "AUDIO VIVID" in combined:
        base = "AV3A"

    if not base:
        return None
    parts = [base]
    if channels:
        parts.append(channels)
    if suffix_atmos:
        parts.append("Atmos")
    return " ".join(parts)


def parse_mediainfo_json(payload: Dict[str, Any]) -> MediaInfoProbeResult:
    """
    从 ``mediainfo --Output=JSON`` 解析结果中提取规范化的主视频与主音频物理参数。
    """
    media = payload.get("media") if isinstance(payload, dict) else None
    tracks = media.get("track") if isinstance(media, dict) else None
    if not isinstance(tracks, list) or not tracks:
        return MediaInfoProbeResult()

    general_track = next(
        (t for t in tracks if isinstance(t, dict) and str(t.get("@type") or "").lower() == "general"),
        None,
    )
    video_track = _select_primary_video_track(tracks)
    audio_track = _select_primary_audio_track(tracks)

    return MediaInfoProbeResult(
        resource_pix=_normalize_resolution(video_track) if video_track else None,
        video_encode=_normalize_video_codec(video_track) if video_track else None,
        video_bit=_normalize_video_bit(video_track) if video_track else None,
        audio_encode=_normalize_audio_codec(audio_track) if audio_track else None,
        resource_effect=_normalize_video_effect(video_track) if video_track else None,
        fps=_normalize_fps(video_track, general_track) if video_track else None,
    )


def _find_mediainfo_binary() -> Optional[str]:
    global _MISSING_BIN_WARNED
    binary = shutil.which("mediainfo")
    if not binary:
        with _PROBE_CACHE_LOCK:
            if not _MISSING_BIN_WARNED:
                _MISSING_BIN_WARNED = True
                logger.warn("已开启 MediaInfo 补全参数，但系统未找到 mediainfo 命令，本次跳过文件头探测")
    return binary


def probe_local_media(
    file_path: Path,
    timeout: float = MEDIAINFO_PROBE_TIMEOUT_SECONDS,
) -> MediaInfoProbeResult:
    """
    调用系统 ``mediainfo --Output=JSON`` 探测单个本地视频文件头（带进程级 LRU 缓存与超时降级）。
    """
    try:
        resolved = file_path.resolve(strict=True)
    except OSError:
        return MediaInfoProbeResult()
    if not resolved.is_file() or resolved.suffix.lower() in _DISALLOWED_PROBE_EXTS:
        return MediaInfoProbeResult()
    try:
        st = resolved.stat()
    except OSError:
        return MediaInfoProbeResult()
    if st.st_size <= 0:
        return MediaInfoProbeResult()

    cache_key = (str(resolved), st.st_mtime_ns, st.st_size)
    with _PROBE_CACHE_LOCK:
        cached = _PROBE_CACHE.get(cache_key)
        if cached is not None:
            _PROBE_CACHE.move_to_end(cache_key)
            return cached

    binary = _find_mediainfo_binary()
    if not binary:
        return MediaInfoProbeResult()

    result = MediaInfoProbeResult()
    try:
        proc = subprocess.run(
            [binary, "--Output=JSON", str(resolved)],
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
        if proc.returncode == 0 and proc.stdout:
            payload = json.loads(proc.stdout)
            result = parse_mediainfo_json(payload)
        else:
            logger.debug(
                f"MediaInfo 探测失败（rc={proc.returncode}）：{resolved.name} {(proc.stderr or '').strip()[:120]}"
            )
    except subprocess.TimeoutExpired:
        logger.debug(f"MediaInfo 探测超时（>{timeout:.1f}s），已跳过：{resolved.name}")
    except Exception as err:
        logger.debug(f"MediaInfo 探测异常，已跳过：{resolved.name} ({err})")

    with _PROBE_CACHE_LOCK:
        _PROBE_CACHE[cache_key] = result
        _PROBE_CACHE.move_to_end(cache_key)
        while len(_PROBE_CACHE) > _PROBE_CACHE_MAX_SIZE:
            _PROBE_CACHE.popitem(last=False)
    return result


def _should_block_l1_variant_inheritance(
    meta: MetaBase,
    torrent_meta: MetaBase,
    torrent_name: str,
    torrent_desc: str,
) -> bool:
    """校验 L1 是否应拦截 content_variant 继承（跨季、跨集、跨电影年份、整季/多集混装包或枪版误标）。"""
    cand_variant = getattr(torrent_meta, "content_variant", None)
    if not cand_variant:
        return True

    torrent_name_no_ext = _VIDEO_EXT_TAIL_RE.sub("", torrent_name)
    torrent_raw = f"{torrent_name_no_ext} {torrent_desc}".strip()

    # 禁从枪版/抢先偷拍源误标 Preview，防止污染电影正片触发洗版跨变体拦截
    if cand_variant == "Preview" and _CAM_TS_RELEASE_RE.search(torrent_raw):
        return True

    # 跨季校验
    if (
        meta.begin_season is not None
        and torrent_meta.begin_season is not None
        and torrent_meta.end_season is None
        and torrent_meta.begin_season != meta.begin_season
    ):
        return True

    # 跨集校验（同单集种子集号不同）
    if (
        meta.begin_episode is not None
        and torrent_meta.begin_episode is not None
        and torrent_meta.end_episode is None
        and torrent_meta.begin_episode != meta.begin_episode
    ):
        return True

    # 电影年份校验
    if (
        meta.type == MediaType.MOVIE
        and bool(meta.year)
        and bool(torrent_meta.year)
        and str(meta.year) != str(torrent_meta.year)
    ):
        return True

    # 整季/多集/混装包禁止向单集继承衍生变体
    is_single_episode_file = meta.begin_episode is not None and meta.end_episode is None
    if is_single_episode_file:
        is_multi_or_pack = (
            torrent_meta.end_episode is not None
            or (torrent_meta.total_episode or 0) > 1
            or torrent_meta.end_season is not None
            or (torrent_meta.total_season or 0) > 1
            or bool(_PACK_OR_BONUS_MIX_RE.search(torrent_raw))
        )
        if is_multi_or_pack:
            return True

    return False


def _enrich_l1_release_team(
    meta: MetaBase,
    torrent_meta: MetaBase,
    *,
    has_spec_conflict: bool,
) -> bool:
    """L1 回填制作组或同官组压制者前缀（过滤野生广告站伪制作组；同官组仅通过 _release_group_source 还原）。"""
    tor_team = getattr(torrent_meta, "resource_team", None)
    if not tor_team or _is_ad_or_fake_release_group(tor_team):
        return False

    src_group_source = (
        getattr(torrent_meta, "_release_group_source", None)
        or torrent_meta.org_string
        or torrent_meta.title
    )
    if not meta.resource_team:
        meta.resource_team = tor_team
        meta._release_group_source = src_group_source
        return True

    if has_spec_conflict:
        return False

    cur_team = str(meta.resource_team).strip()
    if "@" in cur_team or "&" in cur_team:
        return False
    cur_low = cur_team.casefold()
    tor_low = str(tor_team).strip().casefold()
    if tor_low != cur_low and not tor_low.endswith(f"@{cur_low}"):
        return False

    # 同官组（如文件 -ADWeb，种子 -Nest@ADWeb）仅在文件自身无压制者前缀时挂接 _release_group_source
    file_source = meta.org_string or meta.title
    if file_source and ReleaseGroupsMatcher.original_at_group(file_source, cur_team):
        return False
    if src_group_source and ReleaseGroupsMatcher.original_at_group(src_group_source, cur_team):
        meta._release_group_source = src_group_source
        return True
    return False


def _enrich_l1_content_variant(
    meta: MetaBase,
    torrent_meta: MetaBase,
    torrent_name: str,
    torrent_desc: str,
) -> bool:
    """L1 安全回填内容变体，并支持裸 E00 兜底 Pilot 升级为同集显式 Preview。"""
    if _should_block_l1_variant_inheritance(meta, torrent_meta, torrent_name, torrent_desc):
        return False
    cand_variant = getattr(torrent_meta, "content_variant", None)
    cur_variant = getattr(meta, "content_variant", None)
    if not cur_variant:
        meta.content_variant = cand_variant
        return True
    # 裸 E00 文件被默认兜底为 Pilot 且自身未显式声明 Pilot/先导时，可升级为同集显式 Preview
    if (
        cur_variant == "Pilot"
        and cand_variant == "Preview"
        and meta.begin_episode == 0
        and meta.end_episode is None
        and torrent_meta.begin_episode == 0
        and torrent_meta.end_episode is None
    ):
        file_raw = f"{meta.org_string or ''} {meta.title or ''}"
        if not _EXPLICIT_PILOT_RE.search(file_raw):
            meta.content_variant = "Preview"
            return True
    return False


def enrich_meta_from_download_history(
    meta: MetaBase,
    download_history: Any,
    *,
    custom_words: Optional[List[str]] = None,
    cache: Optional[Dict[Tuple[str, str, Tuple[str, ...]], Optional[MetaBase]]] = None,
) -> List[str]:
    """
    L1：利用下载历史中保存的完整种子标题与副标题，安全补齐 ``meta`` 缺失或可无冲突精化的技术/发行/变体字段。

    严格护栏：
    - 绝对不覆盖片名、年份、类型、季号、集号与 Part；
    - 跨分辨率/跨视频编码族冲突时拒绝注入物理流字段与盘片资源类型，避免混装目录污染且阻断 L2；
    - 文件为盘片类（BluRay/BDRIP/REMUX）时禁注 web_source；文件为 SDR 或非 4K 时禁注 UHD 与高规格 HDR/DoVi；
    - 严锁 content_variant（跨季/跨集/整季多集混装包/枪版均拦截）；过滤野生广告站伪制作组。
    """
    if not meta or not download_history:
        return []
    torrent_name = str(getattr(download_history, "torrent_name", None) or "").strip()
    torrent_desc = str(getattr(download_history, "torrent_description", None) or "").strip()
    if not torrent_name:
        return []

    cache_key = (torrent_name, torrent_desc, tuple(custom_words or []))
    torrent_meta: Optional[MetaBase] = None
    if cache is not None and cache_key in cache:
        torrent_meta = cache[cache_key]
    else:
        try:
            torrent_meta = MetaInfo(
                title=torrent_name,
                subtitle=torrent_desc or None,
                custom_words=custom_words,
            )
        except Exception as err:
            logger.debug(f"解析下载历史种子标题失败，已跳过回填：{torrent_name} ({err})")
            torrent_meta = None
        if cache is not None:
            cache[cache_key] = torrent_meta

    if not torrent_meta:
        return []

    file_pix_tier = _canonical_resolution_tier(meta.resource_pix)
    tor_pix_tier = _canonical_resolution_tier(torrent_meta.resource_pix)
    pix_conflict = bool(file_pix_tier and tor_pix_tier and file_pix_tier != tor_pix_tier)

    file_codec_family = _video_codec_family(meta.video_encode)
    tor_codec_family = _video_codec_family(torrent_meta.video_encode)
    codec_family_conflict = bool(
        file_codec_family and tor_codec_family and file_codec_family != tor_codec_family
    )
    has_spec_conflict = pix_conflict or codec_family_conflict

    file_is_sdr = bool(meta.resource_effect and "sdr" in str(meta.resource_effect).lower())
    file_is_explicit_non_4k = bool(file_pix_tier and file_pix_tier not in ("2160p", "4320p"))
    file_is_low_res = bool(file_pix_tier in ("720p", "576p", "480p"))
    file_is_disc = bool(meta.resource_type and _DISC_RESOURCE_TYPE_RE.search(str(meta.resource_type)))
    tor_is_4k_or_uhd = bool(
        tor_pix_tier in ("2160p", "4320p")
        or "uhd" in str(torrent_meta.resource_type or "").lower()
    )

    filled: List[str] = []

    # 1. resource_pix：空位回填，或无冲突半标 4k -> 2160p 升级
    if torrent_meta.resource_pix:
        if not meta.resource_pix:
            meta.resource_pix = torrent_meta.resource_pix
            filled.append("resource_pix")
        elif (
            str(meta.resource_pix).strip().lower() == "4k"
            and str(torrent_meta.resource_pix).strip().lower() == "2160p"
        ):
            meta.resource_pix = "2160p"
            filled.append("resource_pix")

    effective_pix_tier = _canonical_resolution_tier(meta.resource_pix)

    # 2. resource_type：护栏拦截非 4K UHD 与跨分辨率盘片类型，支持无冲突 WEB->WEB-DL / 2160p BluRay->UHD BluRay REMUX
    if torrent_meta.resource_type:
        tor_rt = str(torrent_meta.resource_type)
        tor_rt_has_uhd = "uhd" in tor_rt.lower()
        tor_rt_is_disc = bool(_DISC_RESOURCE_TYPE_RE.search(tor_rt))
        block_rt = (
            (tor_rt_has_uhd and (file_is_explicit_non_4k or file_is_sdr))
            or (pix_conflict and tor_rt_is_disc)
        )
        if not block_rt:
            if not meta.resource_type:
                meta.resource_type = torrent_meta.resource_type
                filled.append("resource_type")
            elif not has_spec_conflict and _can_upgrade_resource_type(
                str(meta.resource_type),
                tor_rt,
                effective_pix_tier=effective_pix_tier,
            ):
                meta.resource_type = torrent_meta.resource_type
                filled.append("resource_type")

    # 3. web_source：文件为盘片来源（BluRay/BDRIP/REMUX）时严禁注入流媒体平台
    if torrent_meta.web_source and not meta.web_source and not file_is_disc:
        meta.web_source = torrent_meta.web_source
        filled.append("web_source")

    # 4. customization：空位补齐
    if torrent_meta.customization and not meta.customization:
        meta.customization = torrent_meta.customization
        filled.append("customization")

    # 5. 物理流字段（受跨规格冲突严格保护）
    if not has_spec_conflict:
        # 5a. resource_effect：文件明确 SDR / 低分辨率 / 非 4K 配 4K/UHD 种子时禁注入高规格 HDR/DoVi
        if torrent_meta.resource_effect:
            tor_eff = str(torrent_meta.resource_effect)
            tor_eff_is_hdr = bool(_HIGH_DYNAMIC_EFFECT_RE.search(tor_eff))
            block_eff = tor_eff_is_hdr and (
                file_is_sdr
                or file_is_low_res
                or (file_is_explicit_non_4k and tor_is_4k_or_uhd)
            )
            if not block_eff:
                if not meta.resource_effect:
                    meta.resource_effect = torrent_meta.resource_effect
                    filled.append("resource_effect")
                elif _can_upgrade_resource_effect(str(meta.resource_effect), tor_eff):
                    meta.resource_effect = torrent_meta.resource_effect
                    filled.append("resource_effect")

        # 5b. video_encode & video_bit：占位编码替换时保留高色深并按 MetaVideo 口径对齐
        tor_high_bit = _extract_high_bit_depth(torrent_meta.video_bit)
        if torrent_meta.video_encode and not _is_placeholder_video_encode(torrent_meta.video_encode):
            if _is_missing_video_encode(meta):
                placeholder_bit = _extract_high_bit_depth(meta.video_encode)
                existing_high_bit = _extract_high_bit_depth(meta.video_bit) or placeholder_bit
                target_high_bit = tor_high_bit or existing_high_bit
                new_vc = str(torrent_meta.video_encode).strip()
                if target_high_bit and not _extract_high_bit_depth(new_vc):
                    new_vc = f"{new_vc} {target_high_bit}"
                meta.video_encode = new_vc
                filled.append("video_encode")
                if target_high_bit and not meta.video_bit:
                    meta.video_bit = target_high_bit
                    filled.append("video_bit")

        if tor_high_bit and not meta.video_bit:
            meta.video_bit = tor_high_bit
            filled.append("video_bit")

        # 5c. audio_encode：空位补齐，或无冲突同族半标升级（DDP -> DDP 5.1 Atmos / TrueHD -> TrueHD 7.1 Atmos）
        if torrent_meta.audio_encode:
            if not meta.audio_encode:
                meta.audio_encode = torrent_meta.audio_encode
                filled.append("audio_encode")
            elif _can_upgrade_audio_encode(str(meta.audio_encode), str(torrent_meta.audio_encode)):
                meta.audio_encode = torrent_meta.audio_encode
                filled.append("audio_encode")

        # 5d. fps：仅补高帧率空位（>=48），避免常规帧率污染
        if torrent_meta.fps is not None and torrent_meta.fps >= 48 and meta.fps is None:
            meta.fps = torrent_meta.fps
            filled.append("fps")

    # 6. resource_team（过滤广告伪制作组 + 支持同官组压制者前缀还原）
    if _enrich_l1_release_team(meta, torrent_meta, has_spec_conflict=has_spec_conflict):
        filled.append("resource_team")

    # 7. content_variant（严格跨季/跨集/混装包/枪版护栏 + E00 兜底 Pilot -> Preview）
    if _enrich_l1_content_variant(meta, torrent_meta, torrent_name, torrent_desc):
        filled.append("content_variant")

    if filled:
        logger.debug(
            f"L1 下载历史回填成功（{torrent_name[:60]}）：补齐 {', '.join(filled)}"
        )
    return filled


def _find_bluray_stream_dir(root: Path) -> Optional[Path]:
    """在本地蓝光原盘目录下大小写不敏感查找 BDMV/STREAM 目录。"""
    try:
        if not root.is_dir():
            return None
        direct = root / "BDMV" / "STREAM"
        if direct.is_dir():
            return direct
        bdmv_dir = next(
            (child for child in root.iterdir() if child.is_dir() and child.name.lower() == "bdmv"),
            None,
        )
        if not bdmv_dir:
            return None
        return next(
            (child for child in bdmv_dir.iterdir() if child.is_dir() and child.name.lower() == "stream"),
            None,
        )
    except OSError:
        return None


def _probe_bluray_main_stream(
    stream_dir: Path,
    timeout: float = MEDIAINFO_PROBE_TIMEOUT_SECONDS,
) -> MediaInfoProbeResult:
    """
    扫描 ``BDMV/STREAM/*.m2ts``（大小写不敏感），取前 3 大文件中体积最大的有效正片流调用 ``probe_local_media``。
    """
    candidates: List[Tuple[int, Path]] = []
    try:
        for entry in stream_dir.iterdir():
            if not entry.is_file() or entry.suffix.lower() != ".m2ts":
                continue
            try:
                size = entry.stat().st_size
            except OSError:
                continue
            if size > 0:
                candidates.append((size, entry))
    except OSError:
        return MediaInfoProbeResult()

    if not candidates:
        return MediaInfoProbeResult()

    candidates.sort(key=lambda item: item[0], reverse=True)
    fallback_result = MediaInfoProbeResult()
    for _, m2ts_path in candidates[:3]:
        res = probe_local_media(m2ts_path, timeout=timeout)
        if res.resource_pix or res.video_encode:
            return res
        if not res.is_empty() and fallback_result.is_empty():
            fallback_result = res
    return fallback_result


def _apply_probe_result_to_meta(
    meta: MetaBase,
    probe: MediaInfoProbeResult,
) -> List[str]:
    """
    将探测结果安全写入 ``meta`` 空位；补全 ``video_encode`` 且存在高色深（10bit/12bit/16bit）时，
    按 ``MetaVideo`` 口径合并为 ``"{codec} {bit}"`` 并同步 ``meta.video_bit``。
    """
    if probe.is_empty():
        return []

    filled: List[str] = []
    existing_high_bit = (
        _extract_high_bit_depth(getattr(meta, "video_bit", None))
        or _extract_high_bit_depth(getattr(meta, "video_encode", None))
    )
    target_high_bit = probe.video_bit or existing_high_bit

    if probe.video_encode and _is_missing_video_encode(meta):
        if target_high_bit:
            meta.video_encode = f"{probe.video_encode} {target_high_bit}"
            if _extract_high_bit_depth(getattr(meta, "video_bit", None)) != target_high_bit or not meta.video_bit:
                meta.video_bit = target_high_bit
                filled.append("video_bit")
        else:
            meta.video_encode = probe.video_encode
        filled.append("video_encode")

    for attr in (
        "resource_pix",
        "video_bit",
        "audio_encode",
        "resource_effect",
        "fps",
    ):
        val = getattr(probe, attr, None)
        if val is None:
            continue
        if not getattr(meta, attr, None):
            setattr(meta, attr, val)
            if attr not in filled:
                filled.append(attr)

    return filled


def enrich_meta_from_mediainfo(
    meta: MetaBase,
    fileitem: Optional[FileItem],
    *,
    is_bluray_dir: bool = False,
    rename_formats: Optional[Sequence[str]] = None,
    enabled: Optional[bool] = None,
    timeout: float = MEDIAINFO_PROBE_TIMEOUT_SECONDS,
) -> List[str]:
    """
    L2：在开启 ``TransferMediaInfoProbe`` 开关且当前重命名模板确有缺失物理字段时，
    按需探测本地视频文件头或本地蓝光原盘目录（``BDMV/STREAM/*.m2ts``）并补齐 ``meta`` 的空位字段。
    """
    if not meta or not fileitem or not fileitem.path:
        return []
    # 空 storage 归一化为 "local"；严禁对远程存储 / 网盘（115、alist、rclone、smb 等）触发本地探测
    storage = str(fileitem.storage or "").strip().lower() or "local"
    if storage != "local":
        return []

    probe_enabled = is_mediainfo_probe_enabled() if enabled is None else bool(enabled)
    if not probe_enabled:
        return []

    if is_bluray_dir:
        stream_dir = _find_bluray_stream_dir(Path(fileitem.path))
        if not stream_dir:
            return []
        filled: List[str] = []
        if not meta.resource_type:
            meta.resource_type = "BluRay"
            filled.append("resource_type")
        if needs_mediainfo_probe(meta, rename_formats=rename_formats):
            probe = _probe_bluray_main_stream(stream_dir, timeout=timeout)
            filled.extend(_apply_probe_result_to_meta(meta, probe))
        if filled:
            logger.debug(
                f"L2 蓝光原盘目录补全成功（{fileitem.name}）：补齐 {', '.join(filled)}"
            )
        return filled

    if fileitem.type != "file":
        return []
    ext = (
        f".{str(fileitem.extension or '').lstrip('.').lower()}"
        if fileitem.extension
        else Path(fileitem.path).suffix.lower()
    )
    allowed_exts = {e.lower() for e in (settings.RMT_MEDIAEXT or [])} | _EXTRA_PROBE_VIDEO_EXTS
    if not ext or ext in _DISALLOWED_PROBE_EXTS or ext not in allowed_exts:
        return []

    if not needs_mediainfo_probe(meta, rename_formats=rename_formats):
        return []

    probe = probe_local_media(Path(fileitem.path), timeout=timeout)
    filled = _apply_probe_result_to_meta(meta, probe)
    if filled:
        logger.debug(
            f"L2 MediaInfo 探测补全成功（{fileitem.name}）：补齐 {', '.join(filled)}"
        )
    return filled


def sync_companion_tech_meta(
    target: MetaBase,
    source: MetaBase,
    *,
    override_physical: bool = True,
) -> List[str]:
    """
    将主视频的技术/发行/变体字段同步到伴随字幕或外挂音轨，保证同媒体伴随文件重命名与主视频严格同前缀。

    - 当 ``override_physical=True`` 时，以主视频物理技术字段
      （``resource_pix``/``video_encode``/``video_bit``/``audio_encode``/``resource_effect``/``fps``）
      权威覆盖伴随文件冲突值；
    - 发行/变体字段（``resource_type``/``web_source``/``customization``/``content_variant``/``resource_team``）
      始终仅补空位。
    """
    if not target or not source:
        return []
    updated: List[str] = []

    for attr in _PHYSICAL_SYNC_ATTRS:
        src_val = getattr(source, attr, None)
        if not src_val:
            continue
        if attr == "video_encode":
            if _is_placeholder_video_encode(src_val):
                continue
            cur_val = getattr(target, "video_encode", None)
            if override_physical:
                if cur_val != src_val:
                    old_family = _video_codec_family(cur_val)
                    new_family = _video_codec_family(src_val)
                    target.video_encode = src_val
                    updated.append(attr)
                    # 主视频切换了编码族且自身无高色深时，清理伴随字幕残留的旧位深
                    if (
                        old_family
                        and new_family
                        and old_family != new_family
                        and not getattr(source, "video_bit", None)
                        and getattr(target, "video_bit", None)
                    ):
                        target.video_bit = None
            elif _is_missing_video_encode(target):
                placeholder_bit = _extract_high_bit_depth(cur_val)
                if placeholder_bit and not target.video_bit:
                    target.video_bit = placeholder_bit
                target.video_encode = src_val
                updated.append(attr)
        elif override_physical:
            if getattr(target, attr, None) != src_val:
                setattr(target, attr, src_val)
                updated.append(attr)
        elif not getattr(target, attr, None):
            setattr(target, attr, src_val)
            updated.append(attr)

    for attr in _RELEASE_SYNC_ATTRS:
        src_val = getattr(source, attr, None)
        if src_val and not getattr(target, attr, None):
            setattr(target, attr, src_val)
            updated.append(attr)

    if not target.resource_team and source.resource_team:
        target.resource_team = source.resource_team
        target._release_group_source = (
            getattr(source, "_release_group_source", None)
            or source.org_string
            or source.title
        )
        updated.append("resource_team")
    elif (
        target.resource_team
        and source.resource_team
        and getattr(source, "_release_group_source", None)
        and not getattr(target, "_release_group_source", None)
        and str(target.resource_team).strip().casefold() == str(source.resource_team).strip().casefold()
    ):
        target._release_group_source = getattr(source, "_release_group_source", None)

    return updated


def copy_missing_tech_meta(target: MetaBase, source: MetaBase) -> List[str]:
    """
    兼容旧接口：将主视频补全后的技术/发行/变体字段同步到伴随字幕或外挂音轨的空位（不覆盖已有字段）。
    """
    return sync_companion_tech_meta(target, source, override_physical=False)

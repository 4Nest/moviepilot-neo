"""过滤器内置规则定义。"""

from typing import Dict

# 内置规则只在这里维护一份，便于过滤模块和 Agent 工具共享同一套事实来源。
BUILTIN_RULE_SET: Dict[str, dict] = {
    # 蓝光原盘
    "BLU": {
        "include": [
            r"(?i)(\bBlu-?Ray\b.*\b(?:VC-?1|AVC|MPEG-?2)\b"
            r"|\b(?:UHD|4K|2160p)\b.*\bBlu-?Ray\b.*\b(?:HEVC|H\.?265)\b"
            r"|\bBlu-?Ray\b.*\b(?:UHD|4K|2160p)\b.*\b(?:HEVC|H\.?265)\b"
            r"|\b(?:COMPLETE|FULL)\b.*\b(?:(?:UHD|4K|2160p)\b.*)?Blu-?Ray\b"
            r"|\b(BD25|BD50|BD66|BD100|BDMV|MiniBD)\b)"
        ],
        "exclude": [
            r"(?i)(\bX\.?264\b|\bX\.?265\b|\bWEB-?DL\b|\bWEB-?RIP\b"
            r"|\bHDTV(?:RIP)?\b|\bREMUX\b|\bBDRip\b|\bBRRip\b|\bHDRip\b"
            r"|\bENCODE\b|\b(?<!WEB-|HDTV)RIP\b)"
        ],
    },
    # 4K
    "4K": {
        "include": [r"(?<![A-Za-z0-9])(?:4k|2160p|x2160)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # 1080P
    "1080P": {
        "include": [r"(?<![A-Za-z0-9])(?:1080[pi]|x1080)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # 720P
    "720P": {
        "include": [r"(?<![A-Za-z0-9])(?:720[pi]|x720)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # 中字
    "CNSUB": {
        "include": [
            r"[中国國繁简](/|\s|\\|\|)?[繁简英粤]|[英简繁](/|\s|\\|\|)?[中繁简]"
            r"|繁體|简体|[中国國][字配]|国语|國語|中文|中字|简日|繁日|简繁|繁体"
            r"|(?<![a-z0-9])(chs|cht)(?![a-z0-9])"
            r"|(?<![a-z0-9])(?<!\d\s)(gb|big5)(?![a-z0-9])"
        ],
        "exclude": [],
        "tmdb": {
            "original_language": "zh,cn",
        },
    },
    # 官种
    "GZ": {
        "include": [r"官方", r"官种", r"官组"],
        "match": ["labels"],
    },
    # 特效字幕
    "SPECSUB": {
        "include": [r"特效"],
        "exclude": [],
    },
    # BluRay
    "BLURAY": {
        "include": [r"(?<![A-Za-z0-9])Blu-?Ray(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # UHD
    "UHD": {
        "include": [r"(?<![A-Za-z0-9])(?:UHD|UltraHD)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # H265
    "H265": {
        "include": [r"(?<![A-Za-z0-9])(?:[Hx]\.?265|HEVC)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # H264
    "H264": {
        "include": [r"(?<![A-Za-z0-9])(?:[Hx]\.?264|AVC)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # 杜比视界
    "DOLBY": {
        "include": [r"(?<![A-Za-z0-9])(?:Dolby[\s.-]*Vision|DOVI|DV)(?![A-Za-z0-9])|杜比视界|杜比視界"],
        "exclude": [],
    },
    # 杜比全景声
    "ATMOS": {
        "include": [r"(?<![A-Za-z0-9])(?:Dolby[\s.+]+Atmos|Atmos)(?![A-Za-z0-9])|杜比全景[声聲]"],
        "exclude": [],
    },
    # HDR
    "HDR": {
        "include": [r"(?<![A-Za-z0-9])(?:HDR10\+|HDR10|HDRVivid|HDR)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # SDR
    "SDR": {
        "include": [r"(?<![A-Za-z0-9])SDR(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # 重编码
    "REMUX": {
        "include": [r"(?<![A-Za-z0-9])REMUX(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # WEB-DL
    "WEBDL": {
        "include": [r"(?<![A-Za-z0-9])(?:WEB-?DL|WEB-?RIP)(?![A-Za-z0-9])"],
        "exclude": [],
    },
    # 免费
    "FREE": {
        "downloadvolumefactor": 0,
    },
    # 国语配音
    "CNVOI": {
        "include": [r"[国國][语語]配音|[国國]配|[国國][语語]"],
        "exclude": [],
        "tmdb": {
            "original_language": "zh",
        },
    },
    # 粤语配音
    "HKVOI": {
        "include": [r"粤语配音|粤语"],
        "exclude": [],
    },
    # 60FPS
    "60FPS": {
        "include": [r"(?<![A-Za-z0-9])60fps(?![A-Za-z0-9])|(?<!\d)60帧"],
        "exclude": [],
    },
    # 3D
    "3D": {
        "include": [r"(?<![A-Za-z0-9])3D(?![A-Za-z0-9])"],
        "exclude": [],
    },
}

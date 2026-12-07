"""过滤器内置规则定义。"""

from typing import Dict

# 中文否定前缀护栏（定长负向后行，防止副标题"无HDR/不含杜比视界/非DV"反转误判）
_NEG_ZH_PREFIX = r"(?<!无)(?<!無)(?<!非)(?<!不含)(?<!没有)(?<!沒有)(?<!无 )(?<!非 )"

# 杜比视界无 lookaround 纯字面量一阶粗筛（触发 Rust regex crate SIMD DFA，单步淘汰 94%+ 非 DV 种子）
_DV_PREFILTER = r"Dolby|DOVI|DV|杜比"

# 杜比视界精确标识（含紧贴写法 DVHDR10+ 及繁简体中文，仅对通过一阶粗筛的候选种子求值）
_DOLBY_PATTERN = (
    rf"{_NEG_ZH_PREFIX}(?<![A-Za-z0-9])(?:Dolby[\s.-]*Vision|DOVI|DV)(?![A-Za-z0-9])"
    rf"|{_NEG_ZH_PREFIX}(?<![A-Za-z0-9])DV(?=HDR)"
    rf"|{_NEG_ZH_PREFIX}杜比[视視]界"
)

# 杜比视界 Profile 分档局部原子正则（无跨串 .*，配合 any_of 线性时间零回溯）
_DV_HDR_COMPAT = (
    rf"{_NEG_ZH_PREFIX}(?<![A-Za-z0-9])"
    r"(?:HDR10\+|HDR10P(?:lus)?|HDR10|HDRVivid|HDR\+|HDR|HLG)(?![A-Za-z0-9])"
)
_DV_HYBRID = r"(?<![A-Za-z0-9])HYBRID(?![A-Za-z0-9])"
_DV_REMUX = r"(?<![A-Za-z0-9])(?:BD|UHD)?REMUX(?![A-Za-z0-9])"
# 流媒体源：WEB-DL / WEBRip 及 Scene 规范的 WEB + 编码/音轨/动态范围词（避免误伤电影名 Madame Web）
_DV_WEB_SOURCE = (
    r"(?<![A-Za-z0-9])WEB-?(?:DL|RIP)(?![A-Za-z0-9])"
    r"|(?<![A-Za-z0-9])WEB(?=[\s._-]+(?:H\.?265|H265|HEVC|x\.?265|x\.?264|H\.?264|AVC"
    r"|DDP|DD\+|AAC|AC3|DTS|FLAC|DV|DoVi|HDR)(?![A-Za-z0-9]))"
)
_DV_BD_ENCODE = r"(?<![A-Za-z0-9])(?:x\.?265|BDRip|BRRip|mUHD|Encode)(?![A-Za-z0-9])"
_DV_BLURAY = r"(?<![A-Za-z0-9])Blu-?Ray(?![A-Za-z0-9])"
_DV_HEVC_OR_H265 = r"(?<![A-Za-z0-9])(?:HEVC|H\.?265)(?![A-Za-z0-9])"
_DV_COMPLETE_OR_FULL = r"(?<![A-Za-z0-9])(?:COMPLETE|FULL)(?![A-Za-z0-9])"
_DV_BD_DISC_MEDIA = r"(?<![A-Za-z0-9])(?:BD66|BD100|BD50|BD25|BDMV|MiniBD)(?![A-Za-z0-9])"
_DV_BD_GUARD = r"(?<![A-Za-z0-9])(?:Blu-?Ray|BDMV|BD66|BD100)(?![A-Za-z0-9])"

# 显式 Profile / 层级标记（强制绑定 DV/杜比/Profile/dvhe/BL+ 上下文，防止 P5/Mel Gibson/双层巴士误伤）
_DV_EXPLICIT_P8 = (
    r"(?<![A-Za-z0-9])(?:Profile[\s._-]*8(?:\.[014])?|dv(?:he|h1)\.08(?:\.[0-9A-F]{2})?)(?![A-Za-z0-9])"
    r"|(?:(?<![A-Za-z0-9])(?:DV|DoVi|Dolby[\s.-]*Vision)|杜比(?:[视視]界)?)[\s._/-]*P8(?:\.[014])?(?![A-Za-z0-9])"
    r"|(?<![A-Za-z0-9])P8(?:\.[014])?[\s._/-]*(?:DV|DoVi|杜比)"
    r"|(?:单层|單層)[\s._/-]*(?:杜比|DV|DoVi)"
    r"|(?:杜比(?:[视視]界)?|(?<![A-Za-z0-9])(?:DV|DoVi))[\s._/-]*(?:单层|單層)"
)
_DV_EXPLICIT_P7 = (
    r"(?<![A-Za-z0-9])(?:Profile[\s._-]*7(?:\.6)?|dv(?:he|h1)\.07(?:\.[0-9A-F]{2})?|BL\+EL\+RPU)(?![A-Za-z0-9])"
    r"|(?:(?<![A-Za-z0-9])(?:DV|DoVi|Dolby[\s.-]*Vision)|杜比(?:[视視]界)?)[\s._/-]*(?:P7(?:\.6)?|FEL|MEL)(?![A-Za-z0-9])"
    r"|(?<![A-Za-z0-9])(?:P7(?:\.6)?|FEL|MEL)[\s._/-]*(?:DV|DoVi|杜比|BL\+EL)"
    r"|(?:双层|雙層)[\s._/-]*(?:杜比|DV|DoVi)"
    r"|(?:杜比(?:[视視]界)?|(?<![A-Za-z0-9])(?:DV|DoVi))[\s._/-]*(?:双层|雙層)"
)
_DV_EXPLICIT_P5 = (
    r"(?<![A-Za-z0-9])(?:Profile[\s._-]*5(?:\.0)?|dv(?:he|h1)\.05(?:\.[0-9A-F]{2})?)(?![A-Za-z0-9])"
    r"|(?:(?<![A-Za-z0-9])(?:DV|DoVi|Dolby[\s.-]*Vision)|杜比(?:[视視]界)?)[\s._/-]*P5(?:\.0)?(?![A-Za-z0-9])"
    r"|(?<![A-Za-z0-9])P5(?:\.0)?[\s._/-]*(?:DV|DoVi|杜比)"
)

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
    # 杜比视界（总开关，覆盖全部 Profile 与灰区 Hybrid REMUX）
    "DOLBY": {
        "include": [_DV_PREFILTER],
        "exclude": [],
        "any_of": [
            {"include_all": [_DOLBY_PATTERN]},
        ],
        "any_of_label": "杜比视界",
    },
    # 杜比视界 P8（单层兼容 HDR10/HDR10+/HLG：显式 P8、流媒体+HDR/Hybrid、非显式 P7 的蓝光重编码）
    "DVP8": {
        "include": [_DV_PREFILTER],
        "exclude": [_DV_EXPLICIT_P7, _DV_EXPLICIT_P5],
        "any_of": [
            {"include_all": [_DOLBY_PATTERN, _DV_EXPLICIT_P8]},
            {"include_all": [_DOLBY_PATTERN, _DV_WEB_SOURCE, _DV_HDR_COMPAT], "exclude": [_DV_REMUX]},
            {"include_all": [_DOLBY_PATTERN, _DV_WEB_SOURCE, _DV_HYBRID], "exclude": [_DV_REMUX]},
            {"include_all": [_DOLBY_PATTERN, _DV_BD_ENCODE], "exclude": [_DV_WEB_SOURCE, _DV_REMUX]},
        ],
        "any_of_label": "杜比视界 P8 特征",
    },
    # 杜比视界 P7（蓝光双层 BL+EL+RPU：显式 P7/FEL/MEL/双层、非 Hybrid 蓝光 Remux、非 Hybrid 蓝光原盘）
    "DVP7": {
        "include": [_DV_PREFILTER],
        "exclude": [_DV_EXPLICIT_P8, _DV_EXPLICIT_P5],
        "any_of": [
            {"include_all": [_DOLBY_PATTERN, _DV_EXPLICIT_P7]},
            {"include_all": [_DOLBY_PATTERN, _DV_REMUX], "exclude": [_DV_HYBRID, _DV_WEB_SOURCE]},
            {
                "include_all": [_DOLBY_PATTERN, _DV_BLURAY, _DV_HEVC_OR_H265],
                "exclude": [_DV_HYBRID, _DV_REMUX, _DV_BD_ENCODE, _DV_WEB_SOURCE],
            },
            {
                "include_all": [_DOLBY_PATTERN, _DV_BLURAY, _DV_COMPLETE_OR_FULL],
                "exclude": [_DV_HYBRID, _DV_REMUX, _DV_BD_ENCODE, _DV_WEB_SOURCE],
            },
            {
                "include_all": [_DOLBY_PATTERN, _DV_BD_DISC_MEDIA],
                "exclude": [_DV_HYBRID, _DV_REMUX, _DV_BD_ENCODE, _DV_WEB_SOURCE],
            },
        ],
        "any_of_label": "杜比视界 P7 特征",
    },
    # 杜比视界 P5（纯流媒体无 HDR10 回退：显式 P5、非 Hybrid 且无 HDR/HLG 兼容标记的流媒体）
    "DVP5": {
        "include": [_DV_PREFILTER],
        "exclude": [_DV_EXPLICIT_P8, _DV_EXPLICIT_P7],
        "any_of": [
            {"include_all": [_DOLBY_PATTERN, _DV_EXPLICIT_P5]},
            {
                "include_all": [_DOLBY_PATTERN, _DV_WEB_SOURCE],
                "exclude": [_DV_HDR_COMPAT, _DV_HYBRID, _DV_REMUX, _DV_BD_GUARD],
            },
        ],
        "any_of_label": "杜比视界 P5 特征",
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

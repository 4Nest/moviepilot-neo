#!/usr/bin/env python3
"""
脱敏站点资产构建脚本 (MoviePilot-Neo-Go)

只读读取:
1. 上游公开资源清单 (MoviePilot-Resources/resources.v2/neo.sites.json)
2. 隔离空库环境下 SitesHelper 暴露的公开站点目录 (get_indexsites) 与可认证站点参数规范 (get_authsites)
3. moviepilot-neo 开源站点补充定义与标准声明式模板 (不含任何个人 Cookie/Passkey/API Key/Token)

输出:
- configs/sites.bundle.json    完整声明式站点与认证规则包 (脱敏可审计)
- configs/sites.bundle.enc     内嵌二进制混淆资产 (供 Go //go:embed 零 CGO 加载)
- configs/sites.manifest.json  构建元信息与 SHA-256 校验清单
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import struct
import subprocess
import sys
import tempfile
import zlib
from copy import deepcopy
from datetime import datetime, timezone
from pathlib import Path
from typing import Any
from urllib.parse import urlparse


FORBIDDEN_SECRET_KEYS = {
    "cookie",
    "cookies",
    "passkey",
    "apikey",
    "api_key",
    "token",
    "access_token",
    "refresh_token",
    "password",
    "secret",
    "cf_clearance",
}

FORBIDDEN_SECRET_PATTERNS = [
    re.compile(r"c_secure_uid\s*=", re.IGNORECASE),
    re.compile(r"c_secure_pass\s*=", re.IGNORECASE),
    re.compile(r"cf_clearance\s*=", re.IGNORECASE),
    re.compile(r"PHPSESSID\s*=", re.IGNORECASE),
    re.compile(r"mpm_[A-Za-z0-9_-]{16,}"),
]

# 内置通用声明式解析模板，避免 190+ 站点重复膨胀同时保证零 .so 开箱即用
BUILTIN_TEMPLATES: dict[str, dict[str, Any]] = {
    "NexusPhp": {
        "encoding": "UTF-8",
        "language": "zh",
        "search": {
            "paths": [{"path": "torrents.php", "method": "get"}],
            "params": {"search": "{keyword}", "search_area": 4},
            "batch": {"delimiter": " ", "space_replace": "_"},
        },
        "category": {
            "movie": [
                {"id": 401, "cat": "Movies", "desc": "Movies"},
                {"id": 404, "cat": "Documentary", "desc": "Documentaries"},
                {"id": 405, "cat": "Anime", "desc": "Animations"},
            ],
            "tv": [
                {"id": 402, "cat": "TV", "desc": "TV Series"},
                {"id": 403, "cat": "TV", "desc": "TV Shows"},
                {"id": 404, "cat": "Documentary", "desc": "Documentaries"},
                {"id": 405, "cat": "Anime", "desc": "Animations"},
            ],
        },
        "torrents": {
            "list": {"selector": "table.torrents > tbody > tr:has(table.torrentname), table.torrents > tr:has(table.torrentname)"},
            "fields": {
                "id": {
                    "selector": 'a[href*="details.php?id="]',
                    "attribute": "href",
                    "filters": [{"name": "re_search", "args": [r"id=(\d+)", 1]}],
                },
                "title": {
                    "selector": 'table.torrentname a[href*="details.php?id="]',
                    "attribute": "title",
                },
                "title_fallback": {
                    "selector": 'table.torrentname a[href*="details.php?id="]',
                },
                "description": {
                    "selector": "table.torrentname td.embedded",
                },
                "details": {
                    "selector": 'a[href*="details.php?id="]',
                    "attribute": "href",
                },
                "download": {
                    "selector": 'a[href*="download.php?id="]',
                    "attribute": "href",
                },
                "imdbid": {
                    "selector": 'a[href*="imdb.com/title/tt"]',
                    "attribute": "href",
                    "filters": [{"name": "re_search", "args": [r"(tt\d+)", 1]}],
                    "optional": True,
                },
                "date_added": {
                    "selector": "td.rowfollow:nth-last-child(6) span[title], td:nth-child(4) span[title]",
                    "attribute": "title",
                    "optional": True,
                },
                "date_elapsed": {
                    "selector": "td.rowfollow:nth-last-child(6), td:nth-child(4)",
                    "optional": True,
                },
                "size": {"selector": "td.rowfollow:nth-last-child(5), td:nth-child(5)"},
                "seeders": {"selector": "td.rowfollow:nth-last-child(4), td:nth-child(6)"},
                "leechers": {"selector": "td.rowfollow:nth-last-child(3), td:nth-child(7)"},
                "grabs": {"selector": "td.rowfollow:nth-last-child(2), td:nth-child(8)"},
                "downloadvolumefactor": {
                    "case": {
                        "img.pro_free": 0,
                        "img.pro_free2up": 0,
                        "img.pro_custom": 0.5,
                        "img.pro_50pctdown": 0.5,
                        "img.pro_50pctdown2up": 0.5,
                        "img.pro_30pctdown": 0.3,
                        "font.free": 0,
                        "font.twoupfree": 0,
                        "font.halfdown": 0.5,
                        "font.twouphalfdown": 0.5,
                        "font.thirtypercent": 0.3,
                        "*": 1,
                    }
                },
                "uploadvolumefactor": {
                    "case": {
                        "img.pro_50pctdown2up": 2,
                        "img.pro_free2up": 2,
                        "img.pro_2up": 2,
                        "font.twoup": 2,
                        "font.twoupfree": 2,
                        "font.twouphalfdown": 2,
                        "*": 1,
                    }
                },
                "hr": {"selector": "img.hitandrun, span.hitandrun, img[title*='H&R']"},
            },
        },
    },
    "Unit3d": {
        "encoding": "UTF-8",
        "language": "en",
        "search": {
            "paths": [{"path": "torrents", "method": "get"}],
            "params": {"name": "{keyword}"},
        },
        "torrents": {
            "list": {"selector": "table.data-table tbody tr, div.torrent-search--list__row"},
            "fields": {
                "title": {"selector": 'a[href*="/torrents/"]'},
                "details": {"selector": 'a[href*="/torrents/"]', "attribute": "href"},
                "download": {"selector": 'a[href*="/torrents/download/"]', "attribute": "href"},
                "size": {"selector": "td.torrent-search--list__size"},
                "seeders": {"selector": "td.torrent-search--list__seeders"},
                "leechers": {"selector": "td.torrent-search--list__leechers"},
                "grabs": {"selector": "td.torrent-search--list__completed"},
                "downloadvolumefactor": {
                    "case": {
                        "i.fa-star, span.badge-extra:contains('Freeleech')": 0,
                        "*": 1,
                    }
                },
                "uploadvolumefactor": {
                    "case": {
                        "i.fa-gem, span.badge-extra:contains('Double')": 2,
                        "*": 1,
                    }
                },
            },
        },
    },
    "Gazelle": {
        "encoding": "UTF-8",
        "language": "en",
        "search": {
            "paths": [{"path": "ajax.php", "method": "get"}],
            "params": {"action": "browse", "searchstr": "{keyword}"},
        },
    },
    "PublicRSS": {
        "encoding": "UTF-8",
        "language": "zh",
        "rss_mode": True,
    },
}

# 已知站点 -> (parser, schema, language, extra) 显式协议映射
KNOWN_SITE_PROTOCOLS: dict[str, dict[str, Any]] = {
    # 14 套专站 Spider 与高优中文站
    "m-team.cc": {"parser": "mTorrent", "schema": "MTorrent", "language": "zh", "api_url": "https://api.m-team.cc/api"},
    "m-team.io": {"parser": "mTorrent", "schema": "MTorrent", "language": "zh", "api_url": "https://api.m-team.cc/api"},
    "kp.m-team.cc": {"parser": "mTorrent", "schema": "MTorrent", "language": "zh", "api_url": "https://api.m-team.cc/api"},
    "hddolby.com": {"parser": "HDDolby", "schema": "HDDolby", "language": "zh", "subtitles": True},
    "uhddolby.com": {"parser": "HDDolby", "schema": "HDDolby", "language": "zh", "subtitles": True},
    "haidan.video": {"parser": "Haidan", "schema": "NexusPhp", "language": "zh"},
    "haidan.cc": {"parser": "Haidan", "schema": "NexusPhp", "language": "zh"},
    "yemapt.org": {"parser": "Yema", "schema": "Yema", "language": "zh"},
    "rousi.pro": {"parser": "RousiPro", "schema": "RousiPro", "language": "zh"},
    "sunnypt.top": {"parser": "SunnyPT", "schema": "SunnyPT", "language": "zh"},
    "hdarea.club": {"parser": "HDArea", "schema": "HDArea", "language": "zh", "subtitles": True},
    "hdwing.org": {"parser": "HDWing", "schema": "NexusPhp", "language": "zh"},
    "piggo.me": {"parser": "Piggo", "schema": "Piggo", "language": "zh", "api_url": "https://api.piggo.me/v1/api"},
    "hxpt.org": {"parser": "FluxTorrent", "schema": "FluxTorrent", "language": "zh"},
    "colapt.com": {"parser": "ColaPT", "schema": "ColaPT", "language": "zh"},
    "milkie.cc": {"parser": "Milkie", "schema": "Unit3d", "language": "en"},
    "torrentleech.org": {"parser": "TorrentLeech", "schema": "TorrentLeech", "language": "en"},
    "pttime.org": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    # TNode / 特殊用户数据解析站
    "hdmayi.com": {"parser": "TNodeSpider", "schema": "TNode", "language": "zh"},
    "dajiao.cyou": {"parser": "TNodeSpider", "schema": "TNode", "language": "zh"},
    "audiences.me": {"parser": "NexusPhp", "schema": "NexusAudiences", "language": "zh"},
    "hhanclub.top": {"parser": "NexusPhp", "schema": "NexusHhanclub", "language": "zh"},
    "hhanclub.net": {"parser": "NexusPhp", "schema": "NexusHhanclub", "language": "zh"},
    "hdsky.me": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "chdbits.co": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "ourbits.club": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "pterclub.com": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "springsunday.net": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "totheglory.im": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "u2.dmhy.org": {"parser": "NexusPhp", "schema": "NexusPhp", "language": "zh"},
    "hares.top": {"parser": "NexusPhp", "schema": "NexusRabbit", "language": "zh"},
    "filelist.io": {"parser": "FileList", "schema": "FileList", "language": "en"},
    "iptorrents.com": {"parser": "IPTorrents", "schema": "IPTorrents", "language": "en"},
    "blutopia.cc": {"parser": "Unit3d", "schema": "Unit3d", "language": "en"},
    "aither.cc": {"parser": "Unit3d", "schema": "Unit3d", "language": "en"},
    "fearnopeer.com": {"parser": "Unit3d", "schema": "Unit3d", "language": "en"},
    "hawke.uno": {"parser": "Unit3d", "schema": "Unit3d", "language": "en"},
    "anthelion.me": {"parser": "Gazelle", "schema": "Gazelle", "language": "en"},
    "passthepopcorn.me": {"parser": "Gazelle", "schema": "Gazelle", "language": "en"},
    "broadcasthe.net": {"parser": "Gazelle", "schema": "Gazelle", "language": "en"},
    "morethantv.me": {"parser": "Gazelle", "schema": "Gazelle", "language": "en"},
    "greatposterwall.com": {"parser": "Gazelle", "schema": "Gazelle", "language": "zh"},
    "dicmusic.com": {"parser": "Gazelle", "schema": "Gazelle", "language": "zh"},
    "zhuque.in": {"parser": "TNodeSpider", "schema": "TNode", "language": "zh"},
    "bitpt.cn": {"parser": "NexusPhp", "schema": "Bitpt", "language": "zh"},
    "zhixing.bjtu.edu.cn": {"parser": "NexusPhp", "schema": "Zhixing", "language": "zh"},
    "hdroute.org": {"parser": "NexusPhp", "schema": "Small Horse", "language": "zh"},
    "discuz.net": {"parser": "DiscuzX", "schema": "DiscuzX", "language": "zh"},
    # 公开站
    "mikanani.me": {"parser": "Mikan", "schema": "PublicRSS", "language": "zh", "public": True},
    "mikanime.tv": {"parser": "Mikan", "schema": "PublicRSS", "language": "zh", "public": True},
    "anibt.net": {"parser": "AniBT", "schema": "PublicRSS", "language": "zh", "public": True},
    "nyaa.si": {
        "parser": "PublicRSS",
        "schema": "PublicRSS",
        "language": "en",
        "public": True,
        "rss_search_url": "https://nyaa.si/?page=rss&q={keyword}",
    },
    "dmhy.org": {
        "parser": "PublicRSS",
        "schema": "PublicRSS",
        "language": "zh",
        "public": True,
        "rss_search_url": "https://share.dmhy.org/topics/rss/rss.xml?keyword={keyword}",
    },
    "acg.rip": {
        "parser": "PublicRSS",
        "schema": "PublicRSS",
        "language": "zh",
        "public": True,
        "rss_search_url": "https://acg.rip/.xml?term={keyword}",
    },
    "torrentgalaxy.one": {
        "parser": "PublicRSS",
        "schema": "PublicRSS",
        "language": "en",
        "public": True,
        "rss_search_url": "https://torrentgalaxy.one/rss?search={keyword}",
    },
}

# 可认证站点协议增强元数据（供纯 Go siteauth.go 无 .so 执行验证，绝对不含任何真实凭据）
AUTH_PROTOCOL_HINTS: dict[str, dict[str, Any]] = {
    "hhclub": {
        "protocol": "nexusphp_username_passkey",
        "base_url": "https://hhanclub.top",
        "fallback_urls": ["https://hhanclub.net"],
        "endpoint": "/torrentrss.php?rows=1&passkey={passkey}",
    },
    "audiences": {
        "protocol": "nexusphp_uid_passkey",
        "base_url": "https://audiences.me",
        "endpoint": "/torrentrss.php?rows=1&passkey={passkey}",
    },
    "hddolby": {"protocol": "hddolby_id_passkey", "base_url": "https://www.hddolby.com", "fallback_urls": ["https://www.uhddolby.com"], "endpoint": "/api/v1/user"},
    "mteam": {"protocol": "mteam_apikey", "base_url": "https://api.m-team.cc", "fallback_urls": ["https://api.m-team.io"], "endpoint": "/api/member/profile"},
    "haidan": {"protocol": "haidan_id_passkey", "base_url": "https://www.haidan.video", "fallback_urls": ["https://www.haidan.cc"], "endpoint": "/api/user/info"},
    "rousipro": {"protocol": "rousipro_token", "base_url": "https://rousi.pro", "endpoint": "/api/v1/profile"},
    "sunny": {"protocol": "sunny_apikey", "base_url": "https://sunnypt.top", "endpoint": "/api/v1/profile"},
    "yemapt": {"protocol": "yemapt_auth", "base_url": "https://www.yemapt.org", "endpoint": "/api/user/profile"},
    "iyuu": {"protocol": "iyuu_sign", "base_url": "https://iyuu.cn", "endpoint": "/api/user/verify"},
}

ENC_MAGIC = b"MPNS"
ENC_VERSION = 1
ENC_DOMAIN_TAG = b"moviepilot-neo-go:sites-bundle:v1"


def normalize_domain(raw: str) -> str:
    val = (raw or "").strip()
    if not val:
        return ""
    if "://" not in val:
        val = "https://" + val
    host = (urlparse(val).hostname or "").lower()
    if host.startswith("www."):
        host = host[4:]
    return host


def extract_from_isolated_sites_helper(moviepilot_neo_root: Path, python_bin: str) -> dict[str, Any]:
    """在完全隔离的空白临时 CONFIG_DIR 下读取上游公开站点列表与认证规范，不接触任何真实数据库。"""
    helper_code = r'''
import json, sys
sys.path.insert(0, sys.argv[1])
from app.db.init import init_db
init_db()
from app.helper.sites import SitesHelper
sh = SitesHelper()
out = {
    "auth_version": getattr(sh, "auth_version", "unknown"),
    "indexer_version": getattr(sh, "indexer_version", "unknown"),
    "auth_sites": sh.get_authsites() or {},
    "index_sites": sh.get_indexsites() or {},
}
print("__MP_EXPORT_BEGIN__")
print(json.dumps(out, ensure_ascii=False))
print("__MP_EXPORT_END__")
'''
    with tempfile.TemporaryDirectory(prefix="mp-export-sites-") as tmpdir:
        env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": tmpdir,
            "CONFIG_DIR": tmpdir,
            "PYTHONUTF8": "1",
        }
        proc = subprocess.run(
            [python_bin, "-c", helper_code, str(moviepilot_neo_root)],
            env=env,
            capture_output=True,
            text=True,
            check=True,
        )
        stdout = proc.stdout
        start = stdout.find("__MP_EXPORT_BEGIN__")
        end = stdout.find("__MP_EXPORT_END__")
        if start == -1 or end == -1:
            raise RuntimeError(f"未能从隔离 SitesHelper 提取 JSON 输出:\n{proc.stderr}\n{stdout}")
        payload = stdout[start + len("__MP_EXPORT_BEGIN__"):end].strip()
        return json.loads(payload)


def derive_auth_site_entry(site_key: str, raw: dict[str, Any]) -> dict[str, Any]:
    entry = deepcopy(raw)
    params = entry.get("params") or {}
    icon_url = str(entry.get("icon") or "")
    parsed_icon = urlparse(icon_url)
    inferred_base = f"{parsed_icon.scheme}://{parsed_icon.netloc}" if parsed_icon.scheme and parsed_icon.netloc else ""

    hint = AUTH_PROTOCOL_HINTS.get(site_key)
    if hint:
        entry["protocol"] = hint["protocol"]
        entry["base_url"] = hint["base_url"]
        if hint.get("fallback_urls"):
            entry["fallback_urls"] = list(hint["fallback_urls"])
        entry["endpoint"] = hint["endpoint"]
    else:
        param_keys = set(params.keys())
        if param_keys == {"uid", "passkey"}:
            entry["protocol"] = "nexusphp_uid_passkey"
            entry["endpoint"] = "/torrentrss.php?rows=1&passkey={passkey}"
        elif param_keys == {"id", "passkey"}:
            entry["protocol"] = "nexusphp_id_passkey"
            entry["endpoint"] = "/torrentrss.php?rows=1&passkey={passkey}"
        elif param_keys == {"username", "passkey"}:
            entry["protocol"] = "nexusphp_username_passkey"
            entry["endpoint"] = "/torrentrss.php?rows=1&passkey={passkey}"
        elif "apikey" in param_keys:
            entry["protocol"] = "api_key_verify"
            entry["endpoint"] = "/api/v1/profile"
        elif "token" in param_keys:
            entry["protocol"] = "bearer_token_verify"
            entry["endpoint"] = "/api/v1/profile"
        else:
            entry["protocol"] = "custom_verify"
            entry["endpoint"] = "/"
        entry["base_url"] = inferred_base
    entry["domain"] = normalize_domain(entry.get("base_url") or icon_url)
    return entry


def strip_sensitive_fields(obj: Any) -> Any:
    """递归剥离任何潜在的敏感键，确保零凭据残留。"""
    if isinstance(obj, dict):
        cleaned = {}
        for k, v in obj.items():
            lk = str(k).lower()
            # auth_sites.<site>.params.<param_name> 中 "passkey"/"apikey"/"token" 是参数 schema 描述而非真凭据
            if lk in FORBIDDEN_SECRET_KEYS and not (isinstance(v, dict) and {"name", "type"}.issubset(v.keys())):
                continue
            cleaned[k] = strip_sensitive_fields(v)
        return cleaned
    if isinstance(obj, list):
        return [strip_sensitive_fields(item) for item in obj]
    return obj


def verify_sanitized(obj: Any, path: str = "$") -> None:
    """严格断言整个产物不含任何真实凭据或敏感特征。"""
    if isinstance(obj, dict):
        for k, v in obj.items():
            lk = str(k).lower()
            child_path = f"{path}.{k}"
            if lk in FORBIDDEN_SECRET_KEYS:
                # 允许 auth_sites.*.params.* 的字段表单 schema 定义
                if isinstance(v, dict) and "type" in v and "name" in v and "value" not in v:
                    verify_sanitized(v, child_path)
                    continue
                raise AssertionError(f"检测到禁止导出的敏感字段: {child_path}")
            verify_sanitized(v, child_path)
    elif isinstance(obj, list):
        for idx, item in enumerate(obj):
            verify_sanitized(item, f"{path}[{idx}]")
    elif isinstance(obj, str):
        for pat in FORBIDDEN_SECRET_PATTERNS:
            if pat.search(obj):
                raise AssertionError(f"检测到疑似敏感凭据特征 at {path}: pattern={pat.pattern}")


def xor_keystream(data: bytes, salt: bytes) -> bytes:
    """使用 SHA-256 计数器模式生成确定性混淆流（纯标准库，Go 侧可无依赖解码）。"""
    out = bytearray(len(data))
    block_idx = 0
    pos = 0
    while pos < len(data):
        block = hashlib.sha256(ENC_DOMAIN_TAG + salt + struct.pack(">I", block_idx)).digest()
        n = min(len(block), len(data) - pos)
        for i in range(n):
            out[pos + i] = data[pos + i] ^ block[i]
        pos += n
        block_idx += 1
    return bytes(out)


def encode_bundle_bin(json_bytes: bytes) -> bytes:
    plain_sha256 = hashlib.sha256(json_bytes).digest()
    compressed = zlib.compress(json_bytes, level=9)
    salt = plain_sha256[:16]
    obfuscated = xor_keystream(compressed, salt)
    # 格式: MAGIC(4) | VERSION(2) | FLAGS(2) | PLAIN_LEN(4) | PLAIN_SHA256(32) | PAYLOAD
    header = struct.pack(">4sHHI", ENC_MAGIC, ENC_VERSION, 0, len(json_bytes))
    return header + plain_sha256 + obfuscated


def build_bundle(
    resources_dir: Path,
    moviepilot_neo_root: Path,
    python_bin: str,
) -> dict[str, Any]:
    neo_sites_path = resources_dir / "neo.sites.json"
    if not neo_sites_path.is_file():
        raise FileNotFoundError(f"找不到 neo.sites.json: {neo_sites_path}")
    neo_sites = json.loads(neo_sites_path.read_text(encoding="utf-8"))

    extracted = extract_from_isolated_sites_helper(moviepilot_neo_root, python_bin)
    raw_auth_sites: dict[str, Any] = extracted["auth_sites"]
    raw_index_sites: dict[str, Any] = extracted["index_sites"]

    auth_sites: dict[str, Any] = {}
    for site_key in sorted(raw_auth_sites.keys()):
        auth_sites[site_key] = derive_auth_site_entry(site_key, raw_auth_sites[site_key])

    supplements = deepcopy(neo_sites.get("supplements") or {})
    # 补充 site.py 中额外内置但 neo.sites.json 可能未列出的公开补充项 (如 milkie.cc)
    if "milkie.cc" not in supplements:
        supplements["milkie.cc"] = {
            "id": "milkie",
            "name": "Milkie",
            "url": "https://milkie.cc/",
            "domain": "https://milkie.cc/",
            "public": False,
            "parser": "Milkie",
            "schema": "Unit3d",
            "language": "en",
        }
    overrides = deepcopy(neo_sites.get("overrides") or {})

    sites: dict[str, dict[str, Any]] = {}
    for domain, meta in sorted(raw_index_sites.items()):
        norm = normalize_domain(domain)
        if not norm:
            continue
        url = str(meta.get("url") or f"https://{norm}/")
        if not url.endswith("/"):
            url += "/"
        is_public = bool(meta.get("public", False))
        proto = KNOWN_SITE_PROTOCOLS.get(norm)
        if proto:
            parser_name = proto.get("parser", "NexusPhp")
            schema_name = proto.get("schema", "NexusPhp")
            language = proto.get("language", "zh")
        elif is_public:
            parser_name = "PublicRSS"
            schema_name = "PublicRSS"
            language = "zh"
        else:
            parser_name = "NexusPhp"
            schema_name = "NexusPhp"
            language = "zh"

        entry: dict[str, Any] = {
            "id": str(meta.get("id") or norm.split(".")[0]),
            "name": str(meta.get("name") or norm),
            "domain": norm,
            "url": url,
            "public": is_public,
            "parser": parser_name,
            "schema": schema_name,
            "language": language,
            "template": schema_name if schema_name in BUILTIN_TEMPLATES else ("NexusPhp" if parser_name == "NexusPhp" else ""),
        }
        if proto:
            for extra_k in ("api_url", "subtitles", "rss_search_url"):
                if extra_k in proto:
                    entry[extra_k] = proto[extra_k]
        sites[norm] = entry

    # 合并 supplements (上游未收录的新增站点)
    for domain, sup in sorted(supplements.items()):
        norm = normalize_domain(domain)
        if not norm:
            continue
        merged = deepcopy(sup)
        merged["domain"] = norm
        if not merged.get("url"):
            merged["url"] = f"https://{norm}/"
        merged.setdefault("template", "NexusPhp" if merged.get("schema") == "NexusPhp" else "")
        if norm in sites:
            sites[norm].update(merged)
        else:
            sites[norm] = merged

    # 合并 overrides (已改版为 API 的协议覆盖)
    for domain, ov in sorted(overrides.items()):
        norm = normalize_domain(domain)
        if not norm:
            continue
        merged = deepcopy(ov)
        merged["domain"] = norm
        if norm in sites:
            sites[norm].update(merged)
        else:
            sites[norm] = merged

    # 补全 alias_of 继承声明
    for norm, item in sites.items():
        alias = item.get("alias_of")
        if alias and alias in sites:
            base = sites[alias]
            for inherit_key in ("category", "search", "torrents", "subtitles", "parser", "schema"):
                if inherit_key not in item and inherit_key in base:
                    item[inherit_key] = deepcopy(base[inherit_key])

    bundle = {
        "schema_version": 1,
        "bundle_version": str(neo_sites.get("version") or "1.0.3"),
        "upstream_auth_version": str(extracted["auth_version"]),
        "upstream_indexer_version": str(extracted["indexer_version"]),
        "generated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "templates": BUILTIN_TEMPLATES,
        "auth_sites": auth_sites,
        "sites": dict(sorted(sites.items())),
        "rss_link_conf": neo_sites.get("rss_link_conf") or {},
        "apikey_rss_templates": neo_sites.get("apikey_rss_templates") or {},
        "special_site_tests": neo_sites.get("special_site_tests") or {},
        "adapters": neo_sites.get("adapters") or {},
    }

    bundle = strip_sensitive_fields(bundle)
    verify_sanitized(bundle)
    return bundle


def main() -> int:
    parser = argparse.ArgumentParser(description="导出脱敏站点包与可认证站点清单")
    parser.add_argument(
        "--resources-dir",
        type=Path,
        default=Path("/Users/nest/Code/Moviepilot/MoviePilot-Resources/resources.v2"),
        help="上游 MoviePilot-Resources/resources.v2 只读目录",
    )
    parser.add_argument(
        "--neo-root",
        type=Path,
        default=Path("/Users/nest/Code/Moviepilot/moviepilot-neo"),
        help="上游 moviepilot-neo 只读源码目录",
    )
    parser.add_argument(
        "--python-bin",
        type=str,
        default="/Users/nest/Code/Moviepilot/moviepilot-neo/venv/bin/python",
        help="用于加载隔离 SitesHelper 公开目录的 Python 解释器路径",
    )
    parser.add_argument(
        "--out-dir",
        type=Path,
        default=Path("/Users/nest/Code/Moviepilot/moviepilot-neo-go/configs"),
        help="输出目录 (默认 moviepilot-neo-go/configs)",
    )
    args = parser.parse_args()

    bundle = build_bundle(args.resources_dir, args.neo_root, args.python_bin)
    args.out_dir.mkdir(parents=True, exist_ok=True)

    json_bytes = (json.dumps(bundle, ensure_ascii=False, indent=2, sort_keys=False) + "\n").encode("utf-8")
    bin_bytes = encode_bundle_bin(json_bytes)

    json_path = args.out_dir / "sites.bundle.json"
    enc_path = args.out_dir / "sites.bundle.enc"
    manifest_path = args.out_dir / "sites.manifest.json"
    embed_enc_path = args.out_dir.parent / "internal" / "indexer" / "assets" / "sites.bundle.enc"
    embed_enc_path.parent.mkdir(parents=True, exist_ok=True)

    json_path.write_bytes(json_bytes)
    enc_path.write_bytes(bin_bytes)
    embed_enc_path.write_bytes(bin_bytes)

    manifest = {
        "schema_version": bundle["schema_version"],
        "bundle_version": bundle["bundle_version"],
        "upstream_auth_version": bundle["upstream_auth_version"],
        "upstream_indexer_version": bundle["upstream_indexer_version"],
        "generated_at": bundle["generated_at"],
        "counts": {
            "auth_sites": len(bundle["auth_sites"]),
            "total_sites": len(bundle["sites"]),
            "public_sites": sum(1 for v in bundle["sites"].values() if v.get("public")),
            "private_sites": sum(1 for v in bundle["sites"].values() if not v.get("public")),
            "templates": len(bundle["templates"]),
        },
        "files": {
            "sites.bundle.json": {
                "size": len(json_bytes),
                "sha256": hashlib.sha256(json_bytes).hexdigest(),
            },
            "sites.bundle.enc": {
                "size": len(bin_bytes),
                "sha256": hashlib.sha256(bin_bytes).hexdigest(),
            },
        },
    }
    manifest_path.write_text(json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(manifest, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

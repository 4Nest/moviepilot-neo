from collections import deque
from html import unescape
from html.entities import html5 as _HTML5_ENTITIES
from io import BytesIO
import math
import re
import traceback
from typing import Any, List, Literal, Optional, Tuple, Union
from urllib.parse import parse_qs, parse_qsl, urlencode, urljoin, urlsplit, urlunsplit

from lxml import etree

from app.core.config import settings
from app.helper.browser import PlaywrightHelper
from app.helper.site import SiteResourceRegistry
from app.log import logger
from app.utils import rust_accel
from app.utils.http import RequestUtils, mask_url_credentials, mask_urls_in_text
from app.utils.string import StringUtils

_RSS_AUTH_PARAMS = frozenset({
    "passkey", "rsskey", "authkey", "key", "token", "auth", "auth_token",
    "access_token", "apikey", "api_key", "sign", "signature", "par", "uid", "userid", "user_id",
})
_RSS_TIME_PARAMS = frozenset({"timestamp", "expires", "expire", "expiry", "exp", "t"})
# 明确属于站点导航/签到/文档/账号的页面，严禁被默认 faqlink 等 XPath 误当作 RSS 链接入库。
_NON_RSS_FILENAMES = frozenset({
    "attendance.php", "api_docs.php", "faq.php", "rules.php", "login.php",
    "takelogin.php", "logout.php", "userdetails.php", "usercp.php", "messages.php",
    "forums.php", "torrents.php", "details.php", "offers.php", "requests.php",
    "donate.php", "staff.php", "topten.php", "log.php", "stats.php",
    "index.php", "signup.php",
})
_RSS_PATH_MARKERS = ("rss", "feed", "torrentrss", "atom", ".xml")
_XML_DECL_RE = re.compile(r"^\s*\ufeff?<\?xml\b[^>]*\?>", re.IGNORECASE)
_XML_DECL_ENCODING_RE = re.compile(
    r"(^\s*\ufeff?<\?xml\b[^>]*?\bencoding\s*=\s*)([\"'])[^\"']+\2",
    re.IGNORECASE,
)
_XML_BUILTIN_ENTITIES = frozenset({"amp", "lt", "gt", "quot", "apos"})
_HTML_NAMED_ENTITY_RE = re.compile(r"&([A-Za-z][A-Za-z0-9]{1,31});")
_CDATA_SPLIT_RE = re.compile(r"(<!\[CDATA\[.*?\]\]>)", re.DOTALL)
_STANDARD_FEED_NAMESPACES = frozenset({
    "",
    "http://www.w3.org/2005/Atom",
    "http://purl.org/rss/1.0/",
    "http://www.w3.org/1999/02/22-rdf-syntax-ns#",
})
# 控制字符清洗：删除不可见非法控制符（与 lxml XML recover 一致），标题中的制表/换行归一为空格。
_INVALID_CONTROL_CHARS_RE = re.compile(r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]+")
_TITLE_WHITESPACE_CTRL_RE = re.compile(r"[\t\r\n]+")
_RSS_EXPIRED_MESSAGES = (
    "RSS 链接已过期, 您需要获得一个新的!",
    "RSS Link has expired, You need to get a new one!",
    "RSS Link has expired, You need to get new!",
    "invalid passkey",
    "passkey is invalid",
    "passkey error",
)


def _strip_xml_declaration(text: str) -> str:
    """剥离文本开头的 XML 声明，避免 lxml.etree.HTML 解析带 encoding 声明的 str 抛 ValueError。"""
    if not text:
        return ""
    return _XML_DECL_RE.sub("", text, count=1)


def _rewrite_xml_encoding_utf8(xml_text: str) -> str:
    """将已解码为 UTF-8 str 的 XML 头部声明改写为 utf-8，避免 lxml 按错配编码二次解码。"""
    if not xml_text:
        return ""
    if "<?xml" not in xml_text[:128].lower():
        return xml_text
    return _XML_DECL_ENCODING_RE.sub(r'\1"utf-8"', xml_text, count=1)


def _normalize_html_named_entities_for_xml(xml_text: str) -> str:
    """
    将 XML 非 CDATA 区域中的 HTML 命名实体（如 &mdash;、&nbsp;）安全转换为数值字符引用，
    防止 lxml 在 resolve_entities=False 模式下丢失实体或截断后续文本，同时避免触发外部实体解析。
    """
    if not xml_text or "&" not in xml_text:
        return xml_text

    def _replace_entity(match: re.Match) -> str:
        name = match.group(1)
        if name in _XML_BUILTIN_ENTITIES:
            return match.group(0)
        resolved = _HTML5_ENTITIES.get(f"{name};")
        if not resolved:
            return match.group(0)
        return "".join(f"&#{ord(ch)};" for ch in resolved)

    parts = _CDATA_SPLIT_RE.split(xml_text)
    for idx in range(0, len(parts), 2):
        if "&" in parts[idx]:
            parts[idx] = _HTML_NAMED_ENTITY_RE.sub(_replace_entity, parts[idx])
    return "".join(parts)


def _select_direct_child_nodes(item_node, local_names: Tuple[str, ...]) -> list:
    """
    从 <item>/<entry> 直接子节点按 local-name 查找匹配节点，避免误抓嵌套 <source><title>
    或扩展命名空间 <media:title>，同时完整兼容 Atom/RDF 默认命名空间。
    """
    primary: list = []
    fallback: list = []
    targets = frozenset(name.lower() for name in local_names)
    for child in item_node:
        if not isinstance(child.tag, str):
            continue
        qname = etree.QName(child)
        if qname.localname.lower() not in targets:
            continue
        namespace = qname.namespace or ""
        if namespace in _STANDARD_FEED_NAMESPACES:
            primary.append(child)
        else:
            fallback.append(child)
    return primary or fallback


def _extract_xml_node_text(node) -> str:
    """
    提取 XML 节点的完整文本（覆盖内联标签、CDATA 及注释分割文本），避免 node.text 截断。
    """
    if node is None:
        return ""
    return "".join(node.itertext())


def _sanitize_rss_title(title: Any) -> str:
    """清除 RSS 标题中的不可见控制字符（如 \\x00/\\x0b）并规整空白，确保 Rust/Python 双端一致。"""
    if not title:
        return ""
    cleaned = _INVALID_CONTROL_CHARS_RE.sub("", str(title))
    cleaned = _TITLE_WHITESPACE_CTRL_RE.sub(" ", cleaned)
    return re.sub(r"\s{2,}", " ", cleaned).strip()


def _sanitize_rss_text(text: Any) -> str:
    """清除 RSS 描述文本中的非法控制字符（保留正常换行和制表符）。"""
    if not text:
        return ""
    return _INVALID_CONTROL_CHARS_RE.sub("", str(text))


def _parse_rss_number(raw_value: Any) -> Optional[float]:
    """解析 RSS/Torznab 数值字段，自动剥离千分位逗号并拦截 NaN/Inf。"""
    if raw_value is None or isinstance(raw_value, bool):
        return None
    cleaned = str(raw_value).strip().replace(",", "").replace(" ", "")
    if not cleaned:
        return None
    try:
        parsed = float(cleaned)
    except (TypeError, ValueError, OverflowError):
        return None
    return parsed if math.isfinite(parsed) else None


def _parse_rss_non_negative_int(raw_value: Any) -> int:
    """解析 RSS 非负整数（如文件体积/length），支持千分位逗号并将负值钳制为 0。"""
    parsed = _parse_rss_number(raw_value)
    if parsed is None or parsed <= 0:
        return 0
    return int(parsed)


def _normalize_http_url(value: Optional[str]) -> Optional[str]:
    """
    将字符串规范化为合法的 HTTP(S) URL，拒绝其他协议与内嵌凭据。
    """
    if not isinstance(value, str):
        return None
    cleaned = value.strip()
    if not cleaned:
        return None
    try:
        parts = urlsplit(cleaned)
    except ValueError:
        return None
    if parts.scheme.lower() not in {"http", "https"} or not parts.netloc:
        return None
    if parts.username is not None or parts.password is not None:
        return None
    return urlunsplit((parts.scheme.lower(), parts.netloc, parts.path, parts.query, parts.fragment))


def is_rss_document(content: str) -> bool:
    """
    读取 XML 首个根元素，区分合法订阅文档（含空订阅）与 HTML 登录页或错误页。

    :param content: 解码后的响应文本
    :return: 根元素为 rss、feed 或 rdf 时返回 True
    """
    if not content or not content.strip():
        return False
    normalized = _rewrite_xml_encoding_utf8(content)
    try:
        with BytesIO(normalized.encode("utf-8")) as stream:
            parser = etree.iterparse(
                stream,
                events=("start",),
                recover=True,
                resolve_entities=False,
                no_network=True,
                huge_tree=False,
            )
            try:
                _event, root = next(parser)
                return etree.QName(root).localname.lower() in {"rss", "feed", "rdf"}
            finally:
                del parser
    except (ValueError, StopIteration, etree.XMLSyntaxError):
        return False


def _normalize_expiration_text(text: str) -> str:
    """
    统一过期提示中的 HTML 实体、空白、全半角标点与大小写。
    """
    normalized = " ".join(unescape(text or "").replace("，", ",").replace("！", "!").split())
    return re.sub(r"\s*([,!])\s*", r"\1", normalized).casefold()


_NORMALIZED_EXPIRED_MESSAGES = tuple(_normalize_expiration_text(msg) for msg in _RSS_EXPIRED_MESSAGES)


def is_rss_expired_text(text: str) -> bool:
    """
    识别站点返回的 RSS 过期文案或 HTML 登录重定向页。

    :param text: 原始 RSS 响应文本
    :return: 明确属于 RSS 链接过期或登录页时返回 True
    """
    if not text or not text.strip():
        return False
    if is_rss_document(text):
        return False
    plain_text = text
    if "<" in text:
        html_source = _strip_xml_declaration(text)
        root = etree.HTML(html_source) if html_source.strip() else None
        if root is not None:
            try:
                if root.xpath(
                    "//input[@type='password'] | "
                    "//form[contains(translate(@action, 'LOGIN', 'login'), 'login') or "
                    "contains(translate(@action, 'TAKELOGIN', 'takelogin'), 'takelogin')]"
                ):
                    return True
                bodies = root.xpath("//body")
                body = bodies[0] if bodies else root
                plain_text = " ".join(
                    body.xpath(".//text()[not(ancestor::script) and not(ancestor::style)]")
                )
            finally:
                del root
    normalized = _normalize_expiration_text(plain_text)
    if not normalized:
        return False
    if normalized in _NORMALIZED_EXPIRED_MESSAGES:
        return True
    return any(msg in normalized for msg in _NORMALIZED_EXPIRED_MESSAGES)


def normalize_rss_link(value: object, base_url: str, *, broad: bool = False) -> Optional[str]:
    """
    将生成页提取的候选链接补全为完整 HTTP(S) RSS 地址。

    :param value: XPath 提取出的链接文本
    :param base_url: 生成页基准地址
    :param broad: 宽选择器（如 //a/@href）时额外要求路径或参数带订阅标识
    :return: 规范化后的 RSS 地址；无效时返回 None
    """
    if not isinstance(value, str) or not value.strip() or value.strip().startswith("#"):
        return None
    if value.strip().lower().startswith("javascript:"):
        return None
    candidate = _normalize_http_url(urljoin(base_url, value.strip()))
    if candidate is None:
        return None
    parts = urlsplit(candidate)
    path_lower = (parts.path or "").lower()
    path_filename = path_lower.rstrip("/").rsplit("/", 1)[-1]
    if path_filename in _NON_RSS_FILENAMES:
        return None
    if broad and not (
        any(marker in path_lower for marker in _RSS_PATH_MARKERS)
        or any(key.lower() in _RSS_AUTH_PARAMS for key, _val in parse_qsl(parts.query))
    ):
        return None
    return candidate


def renew_rss_link(previous: Optional[str], generated: str) -> str:
    """
    使用生成页返回的新认证参数更新订阅地址，同时保留原有的分类与条数筛选参数。

    :param previous: 旧 RSS 地址；为空或无效时直接采用生成结果
    :param generated: 新生成的规范化 RSS 地址
    :return: 合并用户筛选与新认证参数后的 RSS 地址
    """
    old_url = _normalize_http_url(previous)
    if old_url is None:
        return generated
    old_parts, new_parts = urlsplit(old_url), urlsplit(generated)
    generated_params = parse_qsl(new_parts.query, keep_blank_values=True)
    refreshed_keys = _RSS_AUTH_PARAMS | {
        key.lower() for key, _val in generated_params if key.lower() in _RSS_TIME_PARAMS
    }
    old_filters = [
        (key, val)
        for key, val in parse_qsl(old_parts.query, keep_blank_values=True)
        if key.lower() not in refreshed_keys
    ]
    if old_filters:
        new_params = [
            (key, val)
            for key, val in generated_params
            if key.lower() in refreshed_keys
        ]
    else:
        new_params = generated_params
    return urlunsplit((
        new_parts.scheme,
        new_parts.netloc,
        new_parts.path,
        urlencode(old_filters + new_params),
        new_parts.fragment,
    ))


class RssHelper:
    """
    RSS帮助类，解析RSS报文、获取RSS地址等
    """

    # RSS解析限制配置
    MAX_RSS_SIZE = 50 * 1024 * 1024  # 50MB最大RSS文件大小
    MAX_RSS_ITEMS = 1000  # 最大解析条目数

    _PROMO_TITLE_PREFIX_RE = re.compile(
        r"^\s*\[(?:免费|2X\s*免费|2X\s*上传|2X|50%(?:下载)?|2X\s*50%(?:下载)?|30%(?:下载)?|"
        r"Free|2X\s*Free|Half\s*Down)\]\s*",
        re.IGNORECASE,
    )
    _IFREE_CATEGORY_PREFIX_RE = re.compile(
        r"^\s*\[(?:Movie|Movies|TV|Anime|Animations|Documentary|Documentaries|"
        r"Music|Sports|Misc|HQ\s*Audio)[^\]]*\]\s*",
        re.IGNORECASE,
    )
    _CJK_CHAR_RE = re.compile(r"[\u4e00-\u9fff]")
    _TITLE_TECH_TOKEN_RE = re.compile(
        r"(?<![A-Za-z0-9])(?:"
        r"2160[pi]|1080[pi]|720[pi]|576[pi]|480[pi]|4K|8K|UHD|UltraHD|"
        r"HDR10Plus|HDR10\+?|HDR|SDR|DV|DoVi|HLG|REMUX|Blu-?Ray|WEB-?DL|WEB-?Rip|HDTV|"
        r"BDRip|DVDRip|BDMV|BDISO|MiniBD|DIY|ISO|HEVC|AVC|AV1|H\.?26[45]|x26[45]|"
        r"10bit|8bit|AAC|FLAC|DTS(?:-HD)?|MA|TrueHD|Atmos|DDP|DD|AC3|LPCM|"
        r"CHS|CHT|ENG|JPN|KOR|SUB|DUB|FRDS|mUHD|MNHD|HQ|IMAX|EXTENDED|PROPER|REPACK|"
        r"BBC|AMC|Discovery|TNT|History|"
        r"II|III|IV|VI|VII|VIII|IX|XI|XII"
        r")(?![A-Za-z0-9])",
        re.IGNORECASE,
    )
    _DESC_RELEASE_PREFIX_RE = re.compile(
        r"^(?:主标题|英文名|英文标题|原名|片名|名称|种子名|文件名|Release(?:\s*Name)?|Title)\s*[:：]\s*",
        re.IGNORECASE,
    )
    _DESC_MEDIAINFO_KV_RE = re.compile(r"^[A-Za-z][A-Za-z0-9\s/_.-]{1,30}\s+:\s+")
    _DESC_RELEASE_SPEC_RE = re.compile(
        r"(?<![A-Za-z0-9])(?:"
        r"2160[pi]|1080[pi]|720[pi]|4K|UHD|Blu-?Ray|WEB-?DL|WEB-?Rip|HDTV|"
        r"REMUX|BDRip|DVDRip|x26[45]|H\.?26[45]|HEVC|AVC"
        r")(?![A-Za-z0-9])",
        re.IGNORECASE,
    )
    _DESC_RELEASE_ANCHOR_RE = re.compile(
        r"(?<![A-Za-z0-9])(?:(?:19|20)\d{2}|S\d{1,2}(?:E\d{1,3})?)(?![A-Za-z0-9])",
        re.IGNORECASE,
    )
    _RSS_SIZE_BRACKET_RE = re.compile(
        r"^\d+(?:\.\d+)?\s*(?:[KMGTPE]i?B|Bytes?|B)$",
        re.IGNORECASE,
    )
    _RSS_TAG_SPLIT_RE = re.compile(r"\s*[|,，、;；]\s*")
    _RSS_SUBTITLE_EPISODE_RE = re.compile(
        r"(?:第\s*\d+\s*[集期话話季部卷篇]|(?<![A-Za-z0-9])S\d{1,2}E\d{1,3}(?![A-Za-z0-9]))",
        re.IGNORECASE,
    )
    _RSS_KNOWN_PT_TAGS_LOWER = frozenset({
        "官方", "官种", "官字组", "原创", "国语", "粤语", "中字", "英字", "双语",
        "中英", "简繁", "特效", "diy", "动画", "动漫", "完结", "禁转", "限转",
        "首发", "应求", "零魔", "合集", "分集", "高码", "驻站", "国漫", "无损",
        "杜比视界", "dolby vision", "dv", "hdr", "hdr10", "hdr10+", "hlg", "sdr",
        "mv", "卡拉ok", "live现场", "演唱会", "音乐专辑", "hr", "vip", "免费", "free",
    })
    # 各站点RSS链接获取配置
    rss_link_conf = {
        "default": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "hares.top": {
            "xpath": "//*[@id='layui-layer100001']/div[2]/div/p[4]/a/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "et8.org": {
            "xpath": "//*[@id='outer']/table/tbody/tr/td/table/tbody/tr/td/a[2]/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "pttime.org": {
            "xpath": "//*[@id='outer']/table/tbody/tr/td/table/tbody/tr/td/text()[5]",
            "url": "getrss.php",
            "params": {
                "showrows": 10,
                "inclbookmarked": 0,
                "itemsmalldescr": 1
            }
        },
        "ourbits.club": {
            "xpath": "//a[@class='gen_rsslink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "totheglory.im": {
            "xpath": "//textarea/text()",
            "url": "rsstools.php?c51=51&c52=52&c53=53&c54=54&c108=108&c109=109&c62=62&c63=63&c67=67&c69=69&c70=70&c73=73&c76=76&c75=75&c74=74&c87=87&c88=88&c99=99&c90=90&c58=58&c103=103&c101=101&c60=60",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "monikadesign.uk": {
            "xpath": "//a/@href",
            "url": "rss",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "zhuque.in": {
            "xpath": "//a/@href",
            "url": "user/rss",
            "render": True,
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
            }
        },
        "hdchina.org": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "rsscart": 0
            }
        },
        "hdwing.org": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "rsscart": 0
            }
        },
        "audiences.me": {
            "xpath": "//input[@data-rss-copy-url]/@value | //a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "itemtags": 1,
                "showrows": 50,
                "search_mode": 1,
                "torrent_type": 1,
                "exp": 180
            }
        },
        "shadowflow.org": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "paid": 0,
                "search_mode": 0,
                "showrows": 30
            }
        },
        "hddolby.com": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "exp": 180
            }
        },
        "uhddolby.com": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "exp": 180
            }
        },
        "hdhome.org": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "exp": 180
            }
        },
        "pthome.net": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "exp": 180
            }
        },
        "ptsbao.club": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "size": 0
            }
        },
        "leaves.red": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 0,
                "paid": 2
            }
        },
        "hdtime.org": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 0,
            }
        },
        "m-team.io": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "showrows": 50,
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "https": 1
            }
        },
        "u2.dmhy.org": {
            "xpath": "//a[@class='faqlink']/@href",
            "url": "getrss.php",
            "params": {
                "inclbookmarked": 0,
                "itemsmalldescr": 1,
                "showrows": 50,
                "search_mode": 1,
                "inclautochecked": 1,
                "trackerssl": 1
            }
        },
    }

    def __parse_with_rust(self, ret_xml: Optional[str]) -> Optional[list]:
        """
        调用 Rust RSS 解析器，并统一处理基础 XML 校验和最大条目限制。
        """
        if not ret_xml or not ret_xml.strip():
            return None
        ret_xml_stripped = ret_xml.strip()
        if not ret_xml_stripped.startswith('<'):
            return None
        rust_items = rust_accel.parse_rss_items(ret_xml, self.MAX_RSS_ITEMS + 1)
        if rust_items is None:
            return None
        if len(rust_items) > self.MAX_RSS_ITEMS:
            logger.warning(f"RSS条目过多: 超过{self.MAX_RSS_ITEMS}，仅处理前{self.MAX_RSS_ITEMS}个")
        return rust_items[:self.MAX_RSS_ITEMS]

    @staticmethod
    def _split_leading_bracket(title: str) -> Optional[tuple[str, str]]:
        """读取行首完整方括号，返回括号内文本与剩余标题。"""
        stripped = title.lstrip()
        if not stripped.startswith("["):
            return None
        depth = 0
        for index, ch in enumerate(stripped):
            if ch == "[":
                depth += 1
            elif ch == "]":
                depth -= 1
                if depth == 0:
                    return stripped[1:index].strip(), stripped[index + 1:].lstrip()
        return None

    @staticmethod
    def _split_trailing_bracket(title: str) -> Optional[tuple[str, str, str]]:
        """读取末尾完整方括号，保留副标题内部的嵌套括号。"""
        title = title.rstrip()
        if not title.endswith("]"):
            return None
        depth = 0
        for index in range(len(title) - 1, -1, -1):
            if title[index] == "]":
                depth += 1
            elif title[index] == "[":
                depth -= 1
                if depth == 0:
                    return title[:index], title[index + 1:-1].strip(), title[index:]
        return None

    @staticmethod
    def _parse_query_params(url: str) -> dict[str, list[str]]:
        """将 URL 查询参数键统一规整为小写，避免大小写变体漏匹配。"""
        raw_params = parse_qs(urlsplit(url or "").query)
        normalized: dict[str, list[str]] = {}
        for key, values in raw_params.items():
            normalized.setdefault(key.lower(), []).extend(values)
        return normalized

    @staticmethod
    def _has_query_flag(params: dict[str, list[str]], *keys: str) -> bool:
        """判断指定 RSS 开关参数是否启用（非空且非 0/false/no/off）。"""
        for key in keys:
            for val in params.get(key.lower(), ()):
                cleaned = val.strip().lower()
                if cleaned and cleaned not in {"0", "false", "no", "off"}:
                    return True
        return False

    @staticmethod
    def _is_protected_title_bracket(text: str) -> bool:
        """判断括号内容是否为制作组、编码或分辨率等标题组成部分，防止被误当作副标题剥离。"""
        return bool(
            re.fullmatch(r"[A-Za-z0-9_&@.+-]+", text)
            or re.fullmatch(r"[\w.+-]+(?:\s*[&@]\s*[\w.+-]+)+", text)
            or re.fullmatch(
                r"(?:(?:\d{3,4}[pi]|\d{1,2}bit|HEVC|AVC|[xh]26[45]|AAC|FLAC|CHS|CHT)\s*)+",
                text, re.IGNORECASE,
            )
            or text.endswith(("字幕组", "压制组", "制作组"))
        )

    @staticmethod
    def _is_category_prefix_bracket(text: str) -> bool:
        """判断 icat 模式下行首方括号是否为合法分类名，避开字幕组与联合制作组前缀。"""
        if not text or len(text) > 40:
            return False
        if "[" in text or "]" in text or "&" in text or "@" in text:
            return False
        if text.endswith(("字幕组", "压制组", "制作组")):
            return False
        return True

    @classmethod
    def _parse_rss_tags(cls, raw: str) -> list[str]:
        """拆分 RSS 尾部站点标签并去重保序，保留多词英文标签并兼容竖线、逗号及全已知空格分隔。"""
        cleaned = (raw or "").strip()
        if not cleaned:
            return []
        if cls._RSS_TAG_SPLIT_RE.search(cleaned):
            parts = [part.strip() for part in cls._RSS_TAG_SPLIT_RE.split(cleaned) if part.strip()]
        elif cleaned.casefold() in cls._RSS_KNOWN_PT_TAGS_LOWER:
            parts = [cleaned]
        else:
            ws_parts = [part.strip() for part in cleaned.split() if part.strip()]
            if len(ws_parts) >= 2 and all(part.casefold() in cls._RSS_KNOWN_PT_TAGS_LOWER for part in ws_parts):
                parts = ws_parts
            else:
                parts = [cleaned]
        return list(dict.fromkeys(parts))

    @classmethod
    def _looks_like_rss_tags_bracket(
        cls,
        content: str,
        rest: str,
        *,
        explicit: bool,
        has_subtitle: bool,
    ) -> bool:
        """判断末尾方括号是否为 NexusPHP 站点标签，避免与体积、嵌套副标题或制作组错位。"""
        if not rest.strip():
            return False
        if not content:
            # 仅显式开启 itags 时消费空标签占位 []（如 Audiences 无标签种子）
            return explicit
        if cls._RSS_SIZE_BRACKET_RE.fullmatch(content):
            return False
        if "[" in content or "]" in content:
            return False
        if cls._RSS_SUBTITLE_EPISODE_RE.search(content):
            return False

        has_prev_bracket = rest.rstrip().endswith("]")
        parts = cls._parse_rss_tags(content)
        if not parts:
            return False
        if any(len(part) > 24 for part in parts) or len(content) > 160:
            return False

        if not explicit:
            # 无显式 itags 参数时的保守兜底：仅当位于其他括号之后、使用 | 分隔且命中已知 PT 标签
            return (
                has_prev_bracket
                and "|" in content
                and len(parts) >= 2
                and any(part.casefold() in cls._RSS_KNOWN_PT_TAGS_LOWER for part in parts)
            )

        if "|" in content and len(parts) >= 2:
            return True
        if len(parts) >= 2:
            if has_prev_bracket or not has_subtitle:
                return True
            return all(part.casefold() in cls._RSS_KNOWN_PT_TAGS_LOWER for part in parts)

        # 单段标签：排除制作组、联合组、多别名副标题与句子标点
        if (
            "&" in content
            or "@" in content
            or " / " in content
            or content.endswith(("字幕组", "压制组", "制作组"))
            or re.search(r"[。！？!?]", content)
        ):
            return False
        if len(content) > 20:
            return False
        if has_prev_bracket or not has_subtitle:
            return True
        return (
            content.casefold() in cls._RSS_KNOWN_PT_TAGS_LOWER
            or bool(re.fullmatch(r"[A-Z0-9+]{2,8}", content))
        )

    @classmethod
    def _looks_like_rss_uploader_bracket(
        cls,
        content: str,
        rest: str,
        *,
        has_size: bool,
        has_subtitle: bool,
    ) -> bool:
        """判断末尾方括号是否为 NexusPHP 发布者字段，避免误吞体积或副标题。"""
        if not rest.strip():
            return False
        if not content:
            return True
        if has_size and cls._RSS_SIZE_BRACKET_RE.fullmatch(content):
            return False
        if "[" in content or "]" in content:
            return False
        if cls._RSS_SUBTITLE_EPISODE_RE.search(content):
            return False
        if has_subtitle and not rest.rstrip().endswith("]"):
            if len(content) > 32 or " / " in content:
                return False
            if cls._CJK_CHAR_RE.search(content) and len(content.split()) >= 2:
                return False
        return True

    @classmethod
    def _try_strip_rss_tags(
        cls,
        title: str,
        *,
        explicit: bool,
        has_subtitle: bool,
    ) -> tuple[str, list[str], bool]:
        """尝试从标题末尾剥离站点标签方括号并返回清理后标题、解析标签列表与是否命中。"""
        group = cls._split_trailing_bracket(title)
        if not group:
            return title, [], False
        rest, content, _ = group
        if not cls._looks_like_rss_tags_bracket(
            content,
            rest,
            explicit=explicit,
            has_subtitle=has_subtitle,
        ):
            return title, [], False
        return rest.rstrip(), cls._parse_rss_tags(content), True

    @staticmethod
    def _normalize_imdb_attr(raw_value: Optional[str]) -> Optional[str]:
        """标准化 Torznab 属性中的 IMDb 编号。"""
        if not raw_value:
            return None
        cleaned = str(raw_value).strip()
        if not cleaned or cleaned == "0":
            return None
        match = re.search(r"tt\d+", cleaned, re.IGNORECASE)
        if match:
            return match.group(0).lower()
        if cleaned.isdigit():
            return f"tt{cleaned.zfill(7)}"
        return None

    @classmethod
    def _extract_item_extensions(cls, item_node) -> dict:
        """提取单条 RSS <item>/<entry> 中的 torznab:attr 与 nexusphp 促销扩展节点。"""
        ext: dict = {}
        attr_map: dict[str, str] = {}
        for attr_node in item_node.xpath('.//*[local-name()="attr"]'):
            name = (attr_node.get("name") or "").strip().lower()
            val = attr_node.get("value")
            if name and val is not None:
                attr_map[name] = str(val).strip()

        if "seeders" in attr_map:
            parsed_seeders = _parse_rss_number(attr_map["seeders"])
            if parsed_seeders is not None:
                ext["seeders"] = max(int(parsed_seeders), 0)
        if "leechers" in attr_map:
            parsed_leechers = _parse_rss_number(attr_map["leechers"])
            if parsed_leechers is not None:
                ext["peers"] = max(int(parsed_leechers), 0)
        elif "peers" in attr_map:
            parsed_peers = _parse_rss_number(attr_map["peers"])
            if parsed_peers is not None:
                peers_total = max(int(parsed_peers), 0)
                ext["peers"] = max(peers_total - ext.get("seeders", 0), 0) if "seeders" in ext else peers_total

        if "downloadvolumefactor" in attr_map:
            parsed_dl = _parse_rss_number(attr_map["downloadvolumefactor"])
            if parsed_dl is not None:
                ext["downloadvolumefactor"] = parsed_dl
        if "uploadvolumefactor" in attr_map:
            parsed_ul = _parse_rss_number(attr_map["uploadvolumefactor"])
            if parsed_ul is not None:
                ext["uploadvolumefactor"] = parsed_ul
        if "size" in attr_map:
            parsed_size = _parse_rss_non_negative_int(attr_map["size"])
            if parsed_size > 0:
                ext["attr_size"] = parsed_size
        imdb_val = cls._normalize_imdb_attr(attr_map.get("imdb") or attr_map.get("imdbid"))
        if imdb_val:
            ext["imdbid"] = imdb_val

        promo_nodes = item_node.xpath('.//*[local-name()="promotion_until"]')
        if promo_nodes and promo_nodes[0].text:
            promo_text = promo_nodes[0].text.strip()
            if promo_text and not promo_text.startswith("0000-00-00"):
                freedate = StringUtils.unify_datetime_str(promo_text)
                if freedate:
                    ext["freedate"] = freedate
        return ext

    @staticmethod
    def _extract_xml_item_identity(item_node) -> Tuple[str, str, str]:
        """提取单个 XML <item>/<entry> 节点的标准化 (title, link, enclosure) 标识，用于按内容精准对齐。"""
        title_nodes = _select_direct_child_nodes(item_node, ("title",))
        raw_title = _extract_xml_node_text(title_nodes[0]) if title_nodes else ""
        norm_title = _sanitize_rss_title(raw_title)

        link_nodes = _select_direct_child_nodes(item_node, ("link",))
        link = ""
        atom_enclosure = ""
        for link_node in link_nodes:
            href = (link_node.get("href") or "").strip()
            if not href:
                link_text = _extract_xml_node_text(link_node).strip()
                if not link and link_text:
                    link = link_text
                continue
            relation = (link_node.get("rel") or "").strip().lower()
            if relation == "enclosure":
                if not atom_enclosure:
                    atom_enclosure = href
            elif not link and relation in ("", "alternate"):
                link = href

        enclosure_nodes = _select_direct_child_nodes(item_node, ("enclosure",))
        enclosure = atom_enclosure
        if not enclosure and enclosure_nodes:
            enclosure = (enclosure_nodes[0].get("url") or "").strip()
        if not enclosure and link:
            enclosure = link
        return norm_title, link, enclosure

    @staticmethod
    def _extract_xml_item_pubdate(item_node):
        """从 XML 节点容错提取并转换发布时间（兼容星期几写错的 RFC 2822 日期与默认命名空间）。"""
        pubdate_nodes = _select_direct_child_nodes(item_node, ("pubDate", "published", "updated"))
        if not pubdate_nodes:
            pubdate_nodes = item_node.xpath(
                './/*[local-name()="pubDate" or local-name()="published" or local-name()="updated"]'
            )
        if pubdate_nodes:
            pubdate_text = _extract_xml_node_text(pubdate_nodes[0]).strip()
            if pubdate_text:
                parsed = StringUtils.get_time(pubdate_text)
                if parsed is not None:
                    return parsed.astimezone(tz=None)
        return ""

    @classmethod
    def _enrich_extended_rss_attrs(cls, ret_xml: str, items: list[dict]) -> None:
        """
        为 Rust 快速解析结果补齐 XML 扩展字段，并修正负数体积与容错发布时间。

        按标准化 ``(title, link, enclosure)`` 映射匹配 XML 节点而非下标对齐，
        避免 Rust 跳过缺失标题/链接条目后导致 ``torznab:attr`` 跨种子错位。
        """
        if not items:
            return
        for item_dict in items:
            item_dict["size"] = _parse_rss_non_negative_int(item_dict.get("size"))
        if not ret_xml:
            return
        needs_pubdate_fallback = any(not item_dict.get("pubdate") for item_dict in items)
        has_extensions = ("attr" in ret_xml) or ("promotion_until" in ret_xml)
        if not has_extensions and not needs_pubdate_fallback:
            return
        parser = None
        root = None
        try:
            normalized_xml = _normalize_html_named_entities_for_xml(_rewrite_xml_encoding_utf8(ret_xml))
            parser = etree.XMLParser(
                recover=True,
                strip_cdata=False,
                resolve_entities=False,
                no_network=True,
                huge_tree=False,
            )
            root = etree.fromstring(normalized_xml.encode("utf-8"), parser=parser)
            if root is None:
                return
            xml_items = root.xpath('.//*[local-name()="item" or local-name()="entry"]')
            by_triple: dict[Tuple[str, str, str], deque[int]] = {}
            by_enclosure: dict[str, deque[int]] = {}
            by_link: dict[str, deque[int]] = {}
            by_title: dict[str, deque[int]] = {}

            for xml_idx, node in enumerate(xml_items):
                x_title, x_link, x_enclosure = cls._extract_xml_item_identity(node)
                if not x_title or (not x_enclosure and not x_link):
                    continue
                by_triple.setdefault((x_enclosure, x_link, x_title), deque()).append(xml_idx)
                if x_enclosure:
                    by_enclosure.setdefault(x_enclosure, deque()).append(xml_idx)
                if x_link:
                    by_link.setdefault(x_link, deque()).append(xml_idx)
                if x_title:
                    by_title.setdefault(x_title, deque()).append(xml_idx)

            consumed_nodes: set[int] = set()

            def _claim_node(bucket: Optional[deque[int]]) -> Optional[int]:
                if not bucket:
                    return None
                while bucket:
                    candidate_idx = bucket.popleft()
                    if candidate_idx not in consumed_nodes:
                        consumed_nodes.add(candidate_idx)
                        return candidate_idx
                return None

            for item_dict in items:
                i_title = _sanitize_rss_title(item_dict.get("title") or "")
                i_link = str(item_dict.get("link") or "").strip()
                i_enclosure = str(item_dict.get("enclosure") or "").strip() or i_link
                matched_idx = (
                    _claim_node(by_triple.get((i_enclosure, i_link, i_title)))
                    if (i_enclosure or i_link or i_title)
                    else None
                )
                if matched_idx is None and i_enclosure:
                    matched_idx = _claim_node(by_enclosure.get(i_enclosure))
                if matched_idx is None and i_link:
                    matched_idx = _claim_node(by_link.get(i_link))
                if matched_idx is None and i_title:
                    matched_idx = _claim_node(by_title.get(i_title))
                if matched_idx is None:
                    continue

                matched_node = xml_items[matched_idx]
                if has_extensions:
                    ext = cls._extract_item_extensions(matched_node)
                    if ext:
                        attr_size = ext.pop("attr_size", None)
                        if not item_dict.get("size") and attr_size:
                            item_dict["size"] = attr_size
                        item_dict.update(ext)
                if not item_dict.get("pubdate"):
                    fallback_pubdate = cls._extract_xml_item_pubdate(matched_node)
                    if fallback_pubdate:
                        item_dict["pubdate"] = fallback_pubdate
        except Exception as err:
            logger.debug(f"补充解析 RSS 扩展属性失败：{err}")
        finally:
            if parser is not None:
                try:
                    parser.close()
                except Exception:
                    pass
            if root is not None:
                del root

    @staticmethod
    def _normalize_title_placeholders(title: str) -> str:
        """
        安全还原 totheglory 等站点 RSS 标题中的 ``{@}`` 占位符。

        数字小数点（如 ``5{@}1``）与 ``H{@}265`` 还原为 ``.``；带空白包裹的占位符还原为空格，
        其余紧凑占位符还原为 ``.``。
        """
        if "{@}" not in title:
            return title
        cleaned = re.sub(r"(?<=\d)\{@\}(?=\d)", ".", title)
        cleaned = re.sub(r"(?<=[Hh])\{@\}(?=26[45](?![A-Za-z0-9]))", ".", cleaned)
        cleaned = re.sub(r"\s+\{@\}\s*|\s*\{@\}\s+", " ", cleaned)
        cleaned = cleaned.replace("{@}", ".")
        return re.sub(r"\s{2,}", " ", cleaned).strip()

    @classmethod
    def _is_cjk_subtitle_style_title(cls, title: str) -> bool:
        """
        保守判断 RSS 标题是否属于无年份/无英文主片名的纯中文副标题形态（如 keepfrds）。
        """
        if not title or not cls._CJK_CHAR_RE.search(title):
            return False
        if re.search(r"(?<![A-Za-z0-9])S\d{1,2}E\d{1,3}(?![A-Za-z0-9])", title, re.IGNORECASE):
            return False
        residual = cls._TITLE_TECH_TOKEN_RE.sub(" ", title)
        if re.search(r"[A-Za-z]{3,}", residual):
            return False
        return True

    @classmethod
    def _extract_release_title_from_description(
        cls,
        title: str,
        description: str,
    ) -> Optional[str]:
        """
        当 RSS ``<title>`` 仅为中文副标题且 ``<description>`` 包含标准英文发布名时，
        保守提取发布名作为识别主标题，不影响已有标准标题的正常站点。
        """
        if not description or not cls._is_cjk_subtitle_style_title(title):
            return None
        for raw_line in description.splitlines()[:20]:
            line = raw_line.strip()
            if not line or "://" in line or cls._DESC_MEDIAINFO_KV_RE.match(line):
                continue
            candidate = cls._DESC_RELEASE_PREFIX_RE.sub("", line).strip()
            if not (12 <= len(candidate) <= 260):
                continue
            if cls._CJK_CHAR_RE.search(candidate) or "://" in candidate:
                continue
            if not re.match(r"^[A-Za-z0-9]", candidate):
                continue
            if not cls._DESC_RELEASE_SPEC_RE.search(candidate):
                continue
            anchor_match = cls._DESC_RELEASE_ANCHOR_RE.search(candidate)
            if not anchor_match:
                continue
            prefix_before_anchor = candidate[:anchor_match.start()]
            # 年份或季号前必须存在有效英文片名词段，避免误匹配纯规格行
            if not re.search(r"[A-Za-z]{2,}", prefix_before_anchor):
                continue
            if len(re.findall(r"[A-Za-z0-9]+", candidate)) < 4:
                continue
            return cls._normalize_title_placeholders(candidate)
        return None

    def _normalize_items(self, items: list[dict], url: str) -> list[dict]:
        """拆分 RSS 分类、副标题、体积、发布者与标签，还原占位符并清理 HTML，Python 与 Rust 解析路径共用。"""
        params = self._parse_query_params(url)
        has_ifree = self._has_query_flag(params, "ifree", "itemfree")
        has_category = self._has_query_flag(params, "icat", "itemcategory")
        include_description = self._has_query_flag(params, "ismalldescr", "itemsmalldescr")
        has_size = self._has_query_flag(params, "isize", "itemsize")
        has_uploader = self._has_query_flag(params, "iuplder", "iuploader", "itemuploader")
        has_tags = self._has_query_flag(params, "itags", "itag", "itemtags", "itemtag")
        has_nexus_flags = (
            has_ifree or has_category or include_description
            or has_size or has_uploader or has_tags
        )
        for item in items:
            item["size"] = _parse_rss_non_negative_int(item.get("size"))
            title = self._normalize_title_placeholders(_sanitize_rss_title(item.get("title") or ""))
            item["title"] = title
            if item.get("description"):
                item["description"] = _sanitize_rss_text(item["description"])
            promo_stripped = self._PROMO_TITLE_PREFIX_RE.sub("", title)
            if promo_stripped != title:
                title = promo_stripped
                if has_ifree:
                    title = self._IFREE_CATEGORY_PREFIX_RE.sub("", title)
                item["title"] = title
            if has_category:
                leading = self._split_leading_bracket(title)
                if leading:
                    cat_text, rest = leading
                    if rest and self._is_category_prefix_bracket(cat_text):
                        title = rest
            description = item.get("description") or ""
            extracted_labels: list[str] = []
            tags_stripped = False
            meta_suffix_stripped = False

            # NexusPHP 尾部按 [副标题][大小][发布者][标签] 拼接，从右向左按类型校验剥离，避免缺项错位。
            if has_tags or has_nexus_flags:
                title, parsed_tags, tags_stripped = self._try_strip_rss_tags(
                    title,
                    explicit=has_tags,
                    has_subtitle=include_description,
                )
                if parsed_tags:
                    extracted_labels.extend(parsed_tags)

            if has_uploader:
                group = self._split_trailing_bracket(title)
                if group:
                    rest, uploader_text, _ = group
                    if self._looks_like_rss_uploader_bracket(
                        uploader_text,
                        rest,
                        has_size=has_size,
                        has_subtitle=include_description,
                    ):
                        title = rest.rstrip()
                        meta_suffix_stripped = True

            if has_size:
                group = self._split_trailing_bracket(title)
                if group:
                    rest, size_text, _ = group
                    if rest.strip() and self._RSS_SIZE_BRACKET_RE.fullmatch(size_text):
                        title = rest.rstrip()
                        meta_suffix_stripped = True
                        if not item.get("size"):
                            parsed_size = _parse_rss_non_negative_int(StringUtils.num_filesize(size_text))
                            if parsed_size > 0:
                                item["size"] = parsed_size

            # 兼容少数魔改站点将 [标签] 放在 [大小]/[发布者] 之前的情况
            if not tags_stripped and meta_suffix_stripped and (has_tags or has_nexus_flags):
                title, parsed_tags, tags_stripped = self._try_strip_rss_tags(
                    title,
                    explicit=has_tags,
                    has_subtitle=include_description,
                )
                if parsed_tags:
                    extracted_labels.extend(parsed_tags)

            group = self._split_trailing_bracket(title)
            if group:
                name, subtitle, _ = group
                if (
                    name.strip()
                    and subtitle
                    and (include_description or subtitle == description.strip())
                    and not self._is_protected_title_bracket(subtitle)
                ):
                    title = name.rstrip()
                    if include_description:
                        item["description"] = subtitle

            item["title"] = title
            if extracted_labels:
                existing_labels = [
                    str(label).strip()
                    for label in (item.get("labels") or [])
                    if label is not None and str(label).strip()
                ]
                item["labels"] = list(dict.fromkeys([*existing_labels, *extracted_labels]))
        for item in items:
            if item.get("description"):
                item["description"] = StringUtils.strip_html(item["description"])
            extracted_title = self._extract_release_title_from_description(
                item.get("title") or "",
                item.get("description") or "",
            )
            if extracted_title:
                original_title = (item.get("title") or "").strip()
                item["title"] = extracted_title
                desc_text = (item.get("description") or "").strip()
                if original_title and original_title not in desc_text:
                    item["description"] = (
                        f"{original_title}\n{desc_text}" if desc_text else original_title
                    )
        return items

    def _response_status(self, response, url: str) -> Literal["valid", "expired", "error"]:
        """
        在解析前统一检查响应体积、登录/过期特征与 HTTP 状态码。
        先通过编码检测解码原始字节，避免 403/401 无 charset 头时中文过期提示乱码导致漏判。
        """
        raw_data = getattr(response, "content", None) or b""
        if len(raw_data) > self.MAX_RSS_SIZE:
            logger.warning(f"RSS文件过大: {len(raw_data) / 1024 / 1024:.1f}MB，跳过解析")
            return "error"
        text = ""
        if raw_data:
            try:
                text = RequestUtils.get_decoded_xml_content(
                    response,
                    performance_mode=settings.ENCODING_DETECTION_PERFORMANCE_MODE,
                    confidence_threshold=settings.ENCODING_DETECTION_MIN_CONFIDENCE,
                ) or ""
            except Exception:
                text = ""
            if not text:
                try:
                    text = raw_data.decode("utf-8", errors="ignore")
                except Exception:
                    text = ""
        if not text:
            text = getattr(response, "text", None) or ""
        status_code = getattr(response, "status_code", 0)
        if status_code in (200, 401, 403) or "rss" in text.casefold() or "login" in text.casefold():
            if is_rss_expired_text(text):
                return "expired"
        if status_code != 200:
            logger.error(f"RSS请求失败，状态码: {status_code}, URL: {mask_url_credentials(url)}")
            return "error"
        return "valid"

    def parse(self, url, proxy: bool = False,
              timeout: Optional[int] = 15, headers: dict = None, ua: str = None) -> Union[List[dict], None, bool]:
        """
        解析 RSS 订阅 URL，获取种子条目列表。

        :param url: RSS 地址
        :param proxy: 是否使用代理
        :param timeout: 请求超时时间
        :param headers: 自定义请求头
        :param ua: 自定义 User-Agent
        :return: 种子信息列表；返回 None 表示 RSS 已过期或跳转至登录页，返回 False 表示临时网络或格式错误
        """
        ret_array: list = []
        if not url:
            return False

        try:
            ret = RequestUtils(ua=ua,
                               proxies=settings.PROXY if proxy else None,
                               timeout=timeout or 30, headers=headers).get_res(url)
            if ret is None:
                logger.error(f"获取RSS失败：请求返回空值，URL: {mask_url_credentials(url)}")
                return False
        except Exception as err:
            logger.error(
                f"获取RSS失败：{mask_urls_in_text(str(err))} - "
                f"{mask_urls_in_text(traceback.format_exc())}"
            )
            return False

        if ret is not None:
            ret_xml = None
            root = None
            try:
                status = self._response_status(ret, url)
                if status != "valid":
                    return None if status == "expired" else False

                raw_data = ret.content
                if raw_data:
                    ret_xml = RequestUtils.get_decoded_xml_content(
                        ret,
                        performance_mode=settings.ENCODING_DETECTION_PERFORMANCE_MODE,
                        confidence_threshold=settings.ENCODING_DETECTION_MIN_CONFIDENCE
                    )
                if not ret_xml:
                    ret_xml = ret.text

                # 验证RSS内容是否有效
                if not ret_xml or not ret_xml.strip():
                    logger.error("RSS内容为空")
                    return False

                if is_rss_expired_text(ret_xml):
                    return None

                if not is_rss_document(ret_xml):
                    logger.error("RSS内容不是有效的订阅文档，可能是登录页或错误页")
                    return False

                # 已解码为 UTF-8 str，改写 XML 声明为 utf-8 避免 lxml 按错配声明二次解码
                ret_xml = _rewrite_xml_encoding_utf8(ret_xml)

                rust_items = self.__parse_with_rust(ret_xml)
                if rust_items is not None:
                    self._enrich_extended_rss_attrs(ret_xml, rust_items)
                    return self._normalize_items(rust_items, url)
                # 使用lxml.etree解析XML
                parser = None
                try:
                    # 创建解析器，禁用网络访问以提高安全性和性能；先转换 HTML 命名实体防止截断
                    lxml_xml = _normalize_html_named_entities_for_xml(ret_xml)
                    parser = etree.XMLParser(
                        recover=True,  # 容错模式
                        strip_cdata=False,  # 保留CDATA
                        resolve_entities=False,  # 禁用外部实体解析
                        no_network=True,  # 禁用网络访问
                        huge_tree=False  # 禁用大文档解析，避免内存问题
                    )
                    root = etree.fromstring(lxml_xml.encode('utf-8'), parser=parser)
                except etree.XMLSyntaxError as xml_error:
                    logger.debug(f"XML解析失败：{str(xml_error)}，尝试HTML解析")
                    # 如果XML解析失败，尝试作为HTML解析
                    try:
                        root = etree.HTML(_strip_xml_declaration(ret_xml))
                        if root is not None:
                            # 查找RSS根节点（兼容默认命名空间及 RDF）
                            rss_root = root.xpath('//*[local-name()="rss" or local-name()="feed" or local-name()="rdf"]')
                            if rss_root:
                                root = rss_root[0]
                    except Exception as e:
                        logger.error(f"HTML解析也失败：{str(e)}")
                        return False
                except Exception as general_error:
                    logger.error(f"解析RSS时发生未预期错误：{str(general_error)}")
                    return False
                finally:
                    if parser is not None:
                        try:
                            parser.close()
                        except Exception as close_error:
                            logger.debug(f"关闭解析器时出错：{str(close_error)}")
                        del parser

                if root is None:
                    logger.error("无法解析RSS内容")
                    return False

                # 查找所有item或entry节点（使用 local-name 兼容 Atom/RDF 默认命名空间）
                items = root.xpath('.//*[local-name()="item" or local-name()="entry"]')

                # 限制处理的条目数量
                items_count = min(len(items), self.MAX_RSS_ITEMS)
                if len(items) > self.MAX_RSS_ITEMS:
                    logger.warning(f"RSS条目过多: {len(items)}，仅处理前{self.MAX_RSS_ITEMS}个")
                try:
                    for item in items[:items_count]:
                        try:
                            # 仅提取直接子节点并兼容命名空间，防止 <source><title> / <media:title> 抢占主标题
                            title_nodes = _select_direct_child_nodes(item, ("title",))
                            title = _extract_xml_node_text(title_nodes[0]).strip() if title_nodes else ""
                            if not title:
                                continue

                            # 描述（使用 itertext 完整保留内联 HTML 标签及注释间文本）
                            desc_nodes = _select_direct_child_nodes(item, ("description", "summary"))
                            description = _extract_xml_node_text(desc_nodes[0]).strip() if desc_nodes else ""

                            # 种子页面；Atom 详情与下载链接可能同时存在，不能按标签顺序覆盖
                            link_nodes = _select_direct_child_nodes(item, ("link",))
                            link = ""
                            atom_enclosure = ""
                            atom_size = 0
                            for link_node in link_nodes:
                                href = (link_node.get('href') or '').strip()
                                if not href:
                                    link_text = _extract_xml_node_text(link_node).strip()
                                    if not link and link_text:
                                        link = link_text
                                    continue
                                relation = (link_node.get('rel') or '').strip().lower()
                                if relation == 'enclosure':
                                    if not atom_enclosure:
                                        atom_enclosure = href
                                        atom_size = _parse_rss_non_negative_int(link_node.get('length'))
                                elif not link and relation in ('', 'alternate'):
                                    link = href

                            # 种子链接
                            enclosure_nodes = _select_direct_child_nodes(item, ("enclosure",))
                            enclosure = atom_enclosure
                            if not enclosure and enclosure_nodes:
                                enclosure = (enclosure_nodes[0].get('url') or '').strip()
                            if not enclosure and not link:
                                continue
                            # 部分RSS只有link没有enclosure
                            if not enclosure and link:
                                enclosure = link

                            # 大小
                            size = atom_size
                            if not atom_enclosure and enclosure_nodes:
                                size = _parse_rss_non_negative_int(enclosure_nodes[0].get('length'))

                            # 发布日期
                            pubdate = self._extract_xml_item_pubdate(item)

                            # 获取豆瓣昵称
                            nickname_nodes = item.xpath('.//*[local-name()="creator"]')
                            nickname = _extract_xml_node_text(nickname_nodes[0]).strip() if nickname_nodes else ""

                            ext_attrs = self._extract_item_extensions(item)
                            attr_size = ext_attrs.pop("attr_size", None)
                            if not size and attr_size:
                                size = attr_size

                            # 返回对象
                            tmp_dict = {
                                'title': title,
                                'enclosure': enclosure,
                                'size': size,
                                'description': description,
                                'link': link,
                                'pubdate': pubdate,
                                **ext_attrs,
                            }
                            # 如果豆瓣昵称不为空，返回数据增加豆瓣昵称，供doubansync插件获取
                            if nickname:
                                tmp_dict['nickname'] = nickname
                            ret_array.append(tmp_dict)

                        except Exception as e1:
                            logger.debug(f"解析RSS条目失败：{str(e1)} - {traceback.format_exc()}")
                            continue
                finally:
                    items.clear()
                    del items

            except Exception as e2:
                logger.error(
                    f"解析RSS失败：{mask_urls_in_text(str(e2))} - "
                    f"{mask_urls_in_text(traceback.format_exc())}"
                )
                if ret_xml and is_rss_expired_text(ret_xml):
                    return None
                return False
            finally:
                if root is not None:
                    del root
                if ret_xml is not None:
                    del ret_xml

        return self._normalize_items(ret_array, url)

    @staticmethod
    def _extract_rss_link(html_text: str, base_url: str, xpath_expr: str) -> Optional[str]:
        """
        从生成页面提取规范化后的完整 HTTP(S) RSS 链接，默认 faqlink 与宽选择器均校验 RSS 特征。
        """
        html = etree.HTML(_strip_xml_declaration(html_text))
        if not StringUtils.is_valid_html_element(html):
            if html is not None:
                del html
            return None
        try:
            normalized_xpath = (xpath_expr or "").strip().lower()
            broad = normalized_xpath == "//a/@href" or "faqlink" in normalized_xpath
            for candidate_raw in reversed(html.xpath(xpath_expr)):
                candidate = normalize_rss_link(candidate_raw, base_url, broad=broad)
                if candidate:
                    return candidate
            return None
        finally:
            del html

    def get_rss_link(
        self,
        url: str,
        cookie: str,
        ua: str,
        proxy: bool = False,
        timeout: int = None,
        apikey: Optional[str] = None,
    ) -> Tuple[str, str]:
        """
        获取站点 RSS 订阅地址。

        :param url: 站点地址
        :param cookie: 站点 Cookie
        :param ua: 站点 User-Agent
        :param proxy: 是否使用代理
        :param timeout: 请求超时时间
        :param apikey: 站点 API Key（支持免 Cookie RSS 的站点优先使用）
        :return: RSS 地址与错误信息的二元组
        """
        try:
            # 获取站点域名
            domain = StringUtils.get_url_domain(url)
            apikey_templates = SiteResourceRegistry.get_apikey_rss_templates()
            if apikey and domain in apikey_templates:
                rel_tpl = apikey_templates[domain].format(apikey=apikey.strip())
                return urljoin(url, rel_tpl), ""
            # 获取配置（优先读取热更 RSS 规则）
            hot_rss_conf = SiteResourceRegistry.get_rss_link_conf()
            site_conf = hot_rss_conf.get(domain) or self.rss_link_conf.get(domain) or self.rss_link_conf.get("default")
            rss_url = urljoin(url, site_conf.get("url"))
            # RSS请求参数
            rss_params = site_conf.get("params")
            # 请求RSS页面
            if site_conf.get("render"):
                html_text = PlaywrightHelper().get_page_source(
                    url=rss_url,
                    cookies=cookie,
                    ua=ua,
                    proxies=settings.PROXY_SERVER if proxy else None,
                    timeout=timeout or 60
                )
            else:
                res = RequestUtils(
                    cookies=cookie,
                    timeout=timeout or 30,
                    ua=ua,
                    proxies=settings.PROXY if proxy else None
                ).post_res(url=rss_url, data=rss_params)
                if res is not None and res.status_code == 200:
                    html_text = res.text
                elif res is not None:
                    return "", f"获取 {url} RSS链接失败，错误码：{res.status_code}，错误原因：{res.reason}"
                else:
                    return "", f"获取RSS链接失败：无法连接 {url} "

            # 解析HTML
            if html_text:
                extracted = self._extract_rss_link(html_text, rss_url, site_conf.get("xpath"))
                if extracted:
                    return extracted, ""

            return "", f"获取RSS链接失败：{url}"
        except Exception as e:
            return "", f"获取 {url} RSS链接失败：{str(e)}"

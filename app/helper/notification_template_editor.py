"""
通知模板双栏编辑（普通模板 / Telegram Rich Message 模板）与实时测试发送辅助模块。

职责：
1. 将持久化在 ``SystemConfigKey.NotificationTemplates`` 中的 Python 字典模板无损拆分为
   ``plain_template``（普通文本模板字典）与 ``rich_html``（Telegram Rich Message HTML）；
2. 将用户编辑的 ``plain_template`` 与 ``rich_html`` 校验并回拼为向后兼容的标准模板字符串；
3. 构造脱敏后的电影/剧集业务上下文（并从本地 TMDB 识别缓存随机获取海报/剧照），
   支持在不保存的情况下实时向已启用通知渠道发送普通模式或 Rich Message 测试通知。
"""

from __future__ import annotations

import ast
import html as html_utils
from html.parser import HTMLParser
import json
import random
import re
from datetime import datetime, timedelta
from typing import Any, Callable, Dict, List, Literal, Optional, Sequence, Tuple
from urllib.parse import urlparse

from jinja2 import TemplateSyntaxError, nodes as jinja_nodes
from jinja2.sandbox import ImmutableSandboxedEnvironment

from app.core.config import settings
from app.core.context import MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper.message import MessageTemplateHelper, TemplateHelper
from app.log import logger
from app.schemas import NotificationConf
from app.schemas.transfer import TransferInfo
from app.schemas.types import ContentType, MediaType, NotificationType

# 普通模板允许的字典字段（不含 Rich 专属覆盖键）
PLAIN_TEMPLATE_FIELDS = frozenset({"title", "text", "image", "link", "parse_mode"})
# 通知模板完整白名单字段
ALL_TEMPLATE_FIELDS = PLAIN_TEMPLATE_FIELDS | frozenset({"telegram_rich_html", "telegram_rich_markdown"})

# Telegram Bot API 10.1+ 官方 Rich HTML 标签白名单与限制
TELEGRAM_RICH_HTML_MAX_CHARS = 32768
TELEGRAM_RICH_INLINE_TAGS = frozenset(
    {
        "a",
        "b",
        "strong",
        "i",
        "em",
        "u",
        "ins",
        "s",
        "strike",
        "del",
        "code",
        "mark",
        "sub",
        "sup",
        "tg-spoiler",
        "tg-reference",
        "tg-emoji",
        "tg-time",
        "tg-math",
        "tg-button",
        "br",
    }
)
TELEGRAM_RICH_BLOCK_TAGS = frozenset(
    {
        "h1",
        "h2",
        "h3",
        "h4",
        "h5",
        "h6",
        "p",
        "pre",
        "footer",
        "hr",
        "ul",
        "ol",
        "li",
        "input",
        "blockquote",
        "cite",
        "aside",
        "img",
        "video",
        "audio",
        "tg-document",
        "figure",
        "figcaption",
        "tg-map",
        "tg-collage",
        "tg-slideshow",
        "table",
        "caption",
        "tr",
        "th",
        "td",
        "details",
        "summary",
        "tg-math-block",
        "tg-button-row",
    }
)
TELEGRAM_RICH_ALLOWED_TAGS = TELEGRAM_RICH_INLINE_TAGS | TELEGRAM_RICH_BLOCK_TAGS
TELEGRAM_RICH_VOID_TAGS = frozenset({"br", "hr", "img", "input"})
TELEGRAM_RICH_HEADING_TAGS = frozenset({"h1", "h2", "h3", "h4", "h5", "h6"})
TELEGRAM_RICH_ALLOWED_HREF_PREFIXES = ("http://", "https://", "mailto:", "tel:", "tg://", "#")

# 与系统模板沙箱安全策略对齐的 AST 校验集合
_TEMPLATE_MAX_LENGTH = 32 * 1024
_TEMPLATE_MAX_MUL_FACTOR = 4096
_TEMPLATE_MAX_SEQ_MUL_RESULT = _TEMPLATE_MAX_LENGTH * 2
_TEMPLATE_MAX_POW_EXPONENT = 16
_TEMPLATE_MAX_MUTATION_CALLS = 64
_FORBIDDEN_TEMPLATE_NAMES = frozenset(
    {
        "__import__",
        "eval",
        "exec",
        "open",
        "compile",
        "globals",
        "locals",
        "vars",
        "getattr",
        "setattr",
        "delattr",
        "cycler",
        "joiner",
        "namespace",
        "lipsum",
        "range",
        "config",
        "request",
        "self",
    }
)
_FORBIDDEN_TEMPLATE_FILTERS = frozenset(
    {
        "attr",
        "map",
        "selectattr",
        "rejectattr",
        "groupby",
        "sort",
        "unique",
        "min",
        "max",
    }
)
_CONTAINER_MUTATION_METHODS = frozenset({"append", "extend"})
_ALLOWED_TEMPLATE_METHODS = frozenset(
    {
        "lower",
        "upper",
        "strip",
        "lstrip",
        "rstrip",
        "replace",
        "split",
        "rsplit",
        "join",
        "startswith",
        "endswith",
        "zfill",
        "title",
        "capitalize",
        "get",
        "keys",
        "values",
        "items",
        "isdigit",
        "isnumeric",
        "isalpha",
        "isalnum",
        "count",
        "append",
        "extend",
    }
)
_ALLOWED_TEMPLATE_FUNCTIONS = frozenset({"str", "int", "float", "len", "min", "max", "abs", "round", "bool"})
_FORBIDDEN_TEMPLATE_NODE_TYPES = (
    jinja_nodes.Import,
    jinja_nodes.FromImport,
    jinja_nodes.Include,
    jinja_nodes.Extends,
    jinja_nodes.Macro,
    jinja_nodes.CallBlock,
    jinja_nodes.EvalContextModifier,
    jinja_nodes.ScopedEvalContextModifier,
)


def _build_template_parse_env() -> ImmutableSandboxedEnvironment:
    """构造禁用高危全局函数的受限沙箱环境，用于模板 AST 解析。"""
    env = ImmutableSandboxedEnvironment()
    for unsafe_global in ("cycler", "joiner", "lipsum", "namespace", "range"):
        env.globals.pop(unsafe_global, None)
    return env
_JINJA_ALL_TOKENS_RE = re.compile(r"(\{#.*?#\}|\{%.*?%\}|\{\{.*?\}\})", re.S)
_JINJA_EXPR_PLACEHOLDER_CHAR = "\ue000"
_LINE_NUMBER_IN_MSG_RE = re.compile(r"第\s*(\d+)\s*行")
_BROKEN_TAG_START_RE = re.compile(r"^</?[A-Za-z][A-Za-z0-9-]*(?:\s|/|\"|'|=|$)")

# 模板类型对应的业务通知分类，用于匹配已启用渠道的 switchs
_TEMPLATE_TO_NOTIFICATION_TYPE: Dict[str, str] = {
    ContentType.DownloadAdded.value: NotificationType.Download.value,
    ContentType.OrganizeSuccess.value: NotificationType.Organize.value,
    ContentType.SubscribeAdded.value: NotificationType.Subscribe.value,
    ContentType.SubscribeComplete.value: NotificationType.Subscribe.value,
}

# 脱敏后的实机预览与推送测试样例元数据（海报/剧照由本地 TMDB 缓存动态抽取，不含真实站点或隐私信息）
_MOVIE_SAMPLE_SPEC = {
    "tmdb_id": 100001,
    "title": "示例电影",
    "original_title": "Sample Movie",
    "en_title": "Sample Movie",
    "year": "2024",
    "category": "电影",
    "vote_average": 8.5,
    "overview": "这是一条用于模板预览与推送测试的脱敏电影示例简介，不包含真实站点或个人隐私信息。",
    "actors": [
        {"name": "演员甲"},
        {"name": "演员乙"},
        {"name": "演员丙"},
    ],
    "site_name": "示例站点",
    "page_url": "https://example.com/sample/movie",
    "torrent_title": "Sample.Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.HDR.DTS-HD.MA.5.1-SampleGroup",
    "release_group": "SampleGroup",
    "description": "示例电影 / Sample Movie【4K原盘REMUX / 双语字幕示例】",
    "size_bytes": int(42.50 * (1024 ** 3)),
    "seeders": 128,
    "downloadvolumefactor": 0.5,
    "uploadvolumefactor": 1.0,
    "hit_and_run": False,
    "labels": ["示例", "中字", "HDR10"],
    "file_count": 1,
}

_TV_SAMPLE_SPEC = {
    "tmdb_id": 200001,
    "title": "示例剧集",
    "original_title": "Sample Series",
    "en_title": "Sample Series",
    "year": "2024",
    "category": "剧集",
    "vote_average": 8.8,
    "overview": "这是一条用于模板预览与推送测试的脱敏剧集示例简介，不包含真实站点或个人隐私信息。",
    "actors": [
        {"name": "演员甲"},
        {"name": "演员乙"},
        {"name": "演员丙"},
    ],
    "site_name": "示例站点",
    "page_url": "https://example.com/sample/tv",
    "torrent_title": "Sample.Series.S01.2024.1080p.BluRay.10bit.HEVC.FLAC.2.0-SampleGroup",
    "release_group": "SampleGroup",
    "description": "示例剧集 / Sample Series【全12集 / 1080p双语字幕示例】",
    "size_bytes": int(36.80 * (1024 ** 3)),
    "seeders": 96,
    "downloadvolumefactor": 0.0,
    "uploadvolumefactor": 1.0,
    "hit_and_run": False,
    "labels": ["示例", "中字", "完结"],
    "file_count": 12,
}


def _normalize_tmdb_image_url(path_or_url: Optional[str], file_size: str = "original") -> str:
    """将 TMDB 缓存中的相对图片路径或完整 URL 规范化为可访问的 HTTPS 地址。"""
    raw = str(path_or_url or "").strip()
    if not raw:
        return ""
    lowered = raw.lower()
    if lowered.startswith(("http://", "https://")):
        return raw if urlparse(raw).netloc else ""
    if raw.startswith("//"):
        if raw.startswith("///"):
            return ""
        candidate = f"https:{raw}"
        return candidate if urlparse(candidate).netloc else ""
    cleaned_path = raw.lstrip("/")
    if not cleaned_path:
        return ""
    return settings.TMDB_IMAGE_URL(f"/{cleaned_path}", file_size=file_size) or ""


def _parse_positive_tmdb_id(raw_id: Any) -> int:
    """将缓存条目中的 tmdb_id 强转为正整数，过滤 None、0、'0' 与非法负缓存值。"""
    if isinstance(raw_id, bool):
        return 0
    try:
        parsed = int(str(raw_id).strip())
    except (TypeError, ValueError):
        return 0
    return parsed if parsed > 0 else 0


def _pick_tmdb_cached_images(
    media_kind: Literal["movie", "tv"] = "movie",
    *,
    randomize: bool = True,
    cached_items: Optional[Sequence[Dict[str, Any]]] = None,
) -> Tuple[str, str]:
    """
    从本地 ``TmdbCache`` 抽取可用海报/剧照，返回 ``(backdrop_url, poster_url)``。

    - 优先匹配同媒体类型（``movie`` / ``tv``），无命中时回退全部已识别缓存；
    - 优先选取带横图 ``backdrop_path`` 的条目，缺横图时回退带 ``poster_path`` 的条目；
    - ``randomize=True`` 用于推送测试与手动换图，每次随机抽取；``randomize=False`` 用于编辑期实时校验，保持预览图稳定；
    - 支持传入预加载 ``cached_items``，避免同一次校验重复扫描缓存；
    - 缓存为空或读取失败时返回 ``("", "")``，由发送链路优雅降级无图展示。
    """
    if cached_items is None:
        try:
            from app.modules.themoviedb.tmdb_cache import TmdbCache

            raw_items: Sequence[Any] = TmdbCache().list_items()
        except Exception as err:
            logger.debug(f"读取 TMDB 缓存图片失败，降级无图测试：{err}")
            return "", ""
    else:
        raw_items = cached_items

    valid_items: List[Tuple[Dict[str, Any], str, str]] = []
    for item in raw_items or []:
        if not isinstance(item, dict) or _parse_positive_tmdb_id(item.get("tmdb_id")) <= 0:
            continue
        backdrop_url = _normalize_tmdb_image_url(item.get("backdrop_path"), file_size="original")
        poster_url = _normalize_tmdb_image_url(item.get("poster_path"), file_size="original")
        if not backdrop_url and not poster_url:
            continue
        valid_items.append((item, backdrop_url, poster_url))

    if not valid_items:
        return "", ""

    typed_items = [entry for entry in valid_items if entry[0].get("media_type") == media_kind]
    candidates = typed_items or valid_items

    with_backdrop = [entry for entry in candidates if entry[1]]
    pool = with_backdrop or candidates

    _, backdrop_url, poster_url = random.choice(pool) if randomize else pool[0]
    return backdrop_url, poster_url


def _format_python_template_dict(mapping: Dict[str, Any]) -> str:
    """将模板字典格式化为易读、稳定且可被 ast.literal_eval 解析的 Python 字典字面量。"""
    if not mapping:
        return "{}"
    lines = ["{"]
    items = list(mapping.items())
    for idx, (key, value) in enumerate(items):
        comma = "," if idx < len(items) - 1 else ""
        lines.append(f"    {key!r}: {value!r}{comma}")
    lines.append("}")
    return "\n".join(lines)


# -------------------- 普通模板 → Rich Message HTML 自动转译器 --------------------

_JINJA_EXPR_RE = re.compile(r"\{\{-?\s*(.*?)\s*-?\}\}", re.S)
_JINJA_TAG_OR_EXPR_RE = re.compile(r"(\{#.*?#\}|\{%.*?%\}|\{\{.*?\}\})", re.S)
_TOP_IF_BLOCK_RE = re.compile(r"\{\%-?\s*if\s+(.+?)\s*-?\%\}(.*?)\{\%-?\s*endif\s*-?\%\}", re.S)
_SIMPLE_IDENT_RE = re.compile(r"^[A-Za-z][A-Za-z0-9_.]*$")
_PLAIN_KV_RE = re.compile(r"^(?P<key>[^\n:：]{1,24}?)\s*[:：]\s*(?P<val>.+)$", re.S)

_TRANSPILE_WIDE_KEY_HINTS = ("质量", "标签", "发布时间", "演员", "路径", "目录", "规格")
_TRANSPILE_WIDE_VAR_HINTS = ("resource_term", "labels", "pubdate", "actors")
_TRANSPILE_CODE_KEY_HINTS = ("质量", "集数", "季", "小组", "分辨率", "编码", "规格")
_TRANSPILE_BOLD_KEY_HINTS = (
    "站点", "大小", "体积", "评分", "状态", "进度", "做种", "促销", "免费时间", "文件", "类型", "类别", "来自用户"
)
_TRANSPILE_TITLE_STATUS_RULES: Tuple[Tuple[str, str], ...] = (
    ("开始下载", "📥"),
    ("已入库", "🎬"),
    ("已添加订阅", "📌"),
    ("已完成", "✅"),
    ("失败", "⚠️"),
)


def _strip_key_symbol(raw_key: str) -> str:
    return re.sub(r"^[^\w\u4e00-\u9fff]+", "", raw_key.strip()).strip().lower()


def _escape_newlines_in_jinja_string_literals(expr: str) -> str:
    """
    仅将 Jinja2 表达式内单/双引号字符串字面量中的真实换行转义为 ``\\n``，
    保留引号外合法的多行表达式排版换行，避免破坏跨行 ``{{ ... }}`` 语法。
    """
    out: List[str] = []
    quote_char: Optional[str] = None
    escaped = False
    idx = 0
    length = len(expr)
    while idx < length:
        ch = expr[idx]
        if quote_char is not None:
            if escaped:
                out.append(ch)
                escaped = False
                idx += 1
                continue
            if ch == "\\":
                out.append(ch)
                escaped = True
                idx += 1
                continue
            if ch == quote_char:
                out.append(ch)
                quote_char = None
                idx += 1
                continue
            if ch == "\r":
                if idx + 1 < length and expr[idx + 1] == "\n":
                    out.append("\\n")
                    idx += 2
                else:
                    out.append("\\r")
                    idx += 1
                continue
            if ch == "\n":
                out.append("\\n")
                idx += 1
                continue
            out.append(ch)
            idx += 1
            continue

        if ch in ("'", '"'):
            quote_char = ch
            out.append(ch)
            idx += 1
            continue
        if ch == "\r" and idx + 1 < length and expr[idx + 1] == "\n":
            out.append("\n")
            idx += 2
            continue
        out.append(ch)
        idx += 1
    return "".join(out)


def _escape_jinja_text_for_html(template_str: str) -> str:
    """将含 Jinja2 表达式的片段转为安全 HTML：普通文本做 HTML 转义，{{ expr }} 自动追加 | e。"""
    parts: List[str] = []
    last = 0
    for match in _JINJA_TAG_OR_EXPR_RE.finditer(template_str):
        if match.start() > last:
            parts.append(html_utils.escape(template_str[last:match.start()], quote=True))
        token = match.group(0)
        if token.startswith("{{"):
            trim_left = token.startswith("{{-")
            trim_right = token.endswith("-}}")
            open_delim = "{{-" if trim_left else "{{"
            close_delim = "-}}" if trim_right else "}}"
            expr = token[3 if trim_left else 2 : -(3 if trim_right else 2)].strip()
            # 仅转义字符串字面量内因 ast.literal_eval 解码出的真实换行，保留引号外合法多行表达式
            safe_expr = _escape_newlines_in_jinja_string_literals(expr)
            if re.search(r"\|\s*(?:e|escape)\b", safe_expr):
                parts.append(f"{open_delim} {safe_expr} {close_delim}")
            elif _SIMPLE_IDENT_RE.match(safe_expr):
                parts.append(f"{open_delim} {safe_expr} | e {close_delim}")
            else:
                parts.append(f"{open_delim} ({safe_expr}) | e {close_delim}")
        else:
            parts.append(token.replace("\r\n", "\n"))
        last = match.end()
    if last < len(template_str):
        parts.append(html_utils.escape(template_str[last:], quote=True))
    return "".join(parts)


def _escape_jinja_multiline_for_html(template_str: str) -> str:
    """
    将自由多行普通文本模板转为单段 Rich HTML：
    仅在 Jinja2 令牌外部将换行转为 ``<br>``，绝不拦腰截断跨行 ``{{ ... }}`` 或 ``{% ... %}``。
    """
    parts: List[str] = []
    last = 0
    for match in _JINJA_TAG_OR_EXPR_RE.finditer(template_str):
        if match.start() > last:
            chunk = html_utils.escape(template_str[last:match.start()], quote=True)
            chunk = chunk.replace("\r\n", "\n").replace("\n", "<br>")
            parts.append(chunk)
        token = match.group(0)
        if token.startswith("{{"):
            parts.append(_escape_jinja_text_for_html(token))
        else:
            parts.append(token.replace("\r\n", "\n"))
        last = match.end()
    if last < len(template_str):
        tail = html_utils.escape(template_str[last:], quote=True)
        tail = tail.replace("\r\n", "\n").replace("\n", "<br>")
        parts.append(tail)
    rendered = "".join(parts)
    # 清理首尾空 <br> 与连续多余换行，保留表达式完整性
    rendered = re.sub(r"^(?:<br>|\s)+|(?:<br>|\s)+$", "", rendered)
    return rendered


def _wrap_bool_atom(expr: str) -> str:
    """当布尔表达式包含低优先级 or 时加括号，避免与外层 and 拼接产生优先级错误。"""
    cleaned = expr.strip()
    if re.search(r"\bor\b", cleaned) and not (cleaned.startswith("(") and cleaned.endswith(")")):
        return f"({cleaned})"
    return cleaned


def _wrap_expr_with_fallback(val_tpl: str, cond: Optional[str]) -> str:
    """4 列配对单元格中，若该列原本有条件守卫，值缺失时优雅回退为 '-'。"""
    stripped = val_tpl.strip()
    if cond:
        exact_expr = re.fullmatch(r"\{\{-?\s*(.*?)\s*-?\}\}", stripped, flags=re.S)
        if exact_expr:
            expr = exact_expr.group(1).strip()
            if cond.strip() == expr and _SIMPLE_IDENT_RE.match(expr):
                if re.search(r"\|\s*(?:e|escape)\b", expr):
                    return f"{{{{ {expr} or '-' }}}}"
                return f"{{{{ ({expr} or '-') | e }}}}"
        return f"{{%- if {cond} -%}}{_escape_jinja_text_for_html(stripped)}{{%- else -%}}-{{%- endif -%}}"
    return _escape_jinja_text_for_html(stripped)


def _format_table_cell_tpl(raw_key: str, val_tpl: str, *, cond: Optional[str] = None, paired: bool = False) -> str:
    norm = _strip_key_symbol(raw_key)
    rendered_val = _wrap_expr_with_fallback(val_tpl, cond if paired else None)
    if any(h in norm for h in _TRANSPILE_CODE_KEY_HINTS):
        return f"<code>{rendered_val}</code>"
    if any(h in norm for h in _TRANSPILE_BOLD_KEY_HINTS):
        return f"<b>{rendered_val}</b>"
    return rendered_val


def _join_jinja_or(conds: Sequence[str]) -> str:
    """将多个条件去重后用 or 连接，避免多余括号。"""
    unique = list(dict.fromkeys(c.strip() for c in conds if c.strip()))
    return " or ".join(unique)


def _is_top_level_jinja_split_point(template_str: str, split_idx: int) -> bool:
    """
    判断切分位置是否位于顶层（不在任何 Jinja2 令牌或条件/循环块内部），
    防止拆解标题状态词时把 ``</b>`` 塞进 ``{% if %}...{% elif %}`` 分支导致未闭合标签。
    """
    if split_idx <= 0 or split_idx >= len(template_str):
        return False
    for match in _JINJA_TAG_OR_EXPR_RE.finditer(template_str):
        if match.start() < split_idx < match.end():
            return False
    left = template_str[:split_idx].rstrip()
    right = template_str[split_idx:].strip()
    if not left or not right:
        return False
    sandbox_env = _build_template_parse_env()
    try:
        sandbox_env.parse(left)
        sandbox_env.parse(right)
    except TemplateSyntaxError:
        return False
    return True


def _split_lines_preserving_jinja(template_str: str) -> List[str]:
    """仅在 Jinja2 令牌（{{...}} / {%...%} / {#...#}）外部按换行切分，绝不截断跨行表达式。"""
    normalized = template_str.replace("\r\n", "\n").replace("\r", "\n")
    lines: List[str] = []
    current: List[str] = []
    pos = 0
    for match in _JINJA_TAG_OR_EXPR_RE.finditer(normalized):
        if match.start() > pos:
            plain_seg = normalized[pos:match.start()]
            if "\n" in plain_seg:
                pieces = plain_seg.split("\n")
                current.append(pieces[0])
                line_text = "".join(current).strip()
                if line_text:
                    lines.append(line_text)
                for mid in pieces[1:-1]:
                    mid_text = mid.strip()
                    if mid_text:
                        lines.append(mid_text)
                current = [pieces[-1]]
            else:
                current.append(plain_seg)
        current.append(match.group(0))
        pos = match.end()
    if pos < len(normalized):
        tail_seg = normalized[pos:]
        if "\n" in tail_seg:
            pieces = tail_seg.split("\n")
            current.append(pieces[0])
            line_text = "".join(current).strip()
            if line_text:
                lines.append(line_text)
            for mid in pieces[1:]:
                mid_text = mid.strip()
                if mid_text:
                    lines.append(mid_text)
            current = []
        else:
            current.append(tail_seg)
    if current:
        last_line = "".join(current).strip()
        if last_line:
            lines.append(last_line)
    return lines


def _transpile_title_to_rich_html(title_tpl: str) -> str:
    raw = str(title_tpl or "").strip()
    if not raw:
        return ""
    lines = _split_lines_preserving_jinja(raw)
    if len(lines) > 1:
        bold_lines = [f"<b>{_escape_jinja_text_for_html(line)}</b>" for line in lines[:2]]
        extra_lines = [_escape_jinja_text_for_html(line) for line in lines[2:]]
        return f"<p>{'<br>'.join(bold_lines + extra_lines)}</p>"

    single = lines[0]
    for keyword, icon in _TRANSPILE_TITLE_STATUS_RULES:
        search_end = len(single)
        while search_end > 0:
            idx = single.rfind(keyword, 0, search_end)
            if idx <= 0:
                break
            if single[idx - 1].isspace() and _is_top_level_jinja_split_point(single, idx):
                main_part = single[:idx].rstrip()
                status_part = single[idx:].strip()
                if main_part:
                    return (
                        f"<p><b>{icon} {_escape_jinja_text_for_html(main_part)}</b>"
                        f" · {_escape_jinja_text_for_html(status_part)}</p>"
                    )
            search_end = idx
    return f"<p><b>{_escape_jinja_text_for_html(single)}</b></p>"


def _extract_kv_template_items(text_tpl: str) -> List[Tuple[Optional[str], str, str]]:
    """
    从普通通知模板的 ``text``（支持多行条件键值、单行逗号入库模板及纯多行键值）
    提取有序的 ``[(cond, key, val_tpl), ...]`` 字段清单。
    """
    raw = str(text_tpl or "").strip()
    if not raw:
        return []

    # 先按顶层 {% if ... %}...{% endif %} 切分片段，同时保留条件上下文
    chunks: List[Tuple[Optional[str], str]] = []
    pos = 0
    for match in _TOP_IF_BLOCK_RE.finditer(raw):
        if match.start() > pos:
            between = raw[pos:match.start()]
            if between.strip():
                chunks.append((None, between))
        cond = match.group(1).strip()
        body = match.group(2)
        # 若 body 内部嵌套了 elif/else/if，保持原样交由兜底
        if re.search(r"\{\%-?\s*(?:elif|else|if)\b", body):
            chunks.append((None, match.group(0)))
        else:
            chunks.append((cond, body))
        pos = match.end()
    if pos < len(raw):
        tail = raw[pos:]
        if tail.strip():
            chunks.append((None, tail))

    items: List[Tuple[Optional[str], str, str]] = []
    is_multiline = "\n" in raw

    for cond, body in chunks:
        # 多行模板按令牌外换行切；单行（如 organizeSuccess）或含全角逗号的短句按逗号切
        if is_multiline:
            sub_lines = _split_lines_preserving_jinja(body)
        else:
            sub_lines = [part.strip("，, ") for part in body.split("，") if part.strip("，, ")]

        for seg in sub_lines:
            cleaned = seg.lstrip("，, ").rstrip("，, ")
            if not cleaned:
                continue
            # 识别单行入库模板中的 "以下文件处理失败：{{ err_msg }}"
            if "以下文件处理失败：" in cleaned:
                _, err_val = cleaned.split("以下文件处理失败：", 1)
                items.append((cond, "⚠️ 处理失败", err_val.strip()))
                continue
            # 识别单行入库模板中的 "共{{ file_count }}个文件"
            if re.fullmatch(r"共\s*\{\{[^}]+\}\}\s*个文件", cleaned):
                items.append((cond, "文件", cleaned))
                continue
            kv_match = _PLAIN_KV_RE.match(cleaned)
            if kv_match:
                key = kv_match.group("key").strip()
                val = kv_match.group("val").strip()
                if key and not re.search(r"[\{\}。！？!?]", key):
                    items.append((cond, key, val))
                    continue
            # 未能识别为标准键值行时返回空触发兜底
            return []

    return items


def transpile_plain_template_to_rich_html(
    plain_template: Optional[str],
    template_type: str = "",
) -> str:
    """
    根据普通通知模板（Python 字典字面量）实时转译出规范、可直接编辑的 Telegram Rich Message HTML 模板：
    - 无衬线粗体标题（绝不使用 Telegram macOS 宋体 <h1>-<h6>）；
    - 短字段自动两两配对为紧凑 4 列网格表，发布时间与免费时间保留在表格内；
    - 种子与描述默认展开并置于表格下方：种子带超链接（支持 page_url），描述紧贴种子下方；
    - 简介以分隔段落展开，处理失败详情收进 <details>。
    """
    _ = template_type
    raw = str(plain_template or "").strip()
    if not raw:
        return ""
    try:
        parsed = ast.literal_eval(raw)
    except (SyntaxError, ValueError):
        return ""
    if not isinstance(parsed, dict):
        return ""

    title_tpl = str(parsed.get("title") or "").strip()
    text_tpl = str(parsed.get("text") or "").strip()

    blocks: List[str] = []
    title_html = _transpile_title_to_rich_html(title_tpl)
    if title_html:
        blocks.append(title_html)

    kv_items = _extract_kv_template_items(text_tpl)
    if not kv_items:
        if text_tpl:
            body_html = _escape_jinja_multiline_for_html(text_tpl)
            if body_html:
                blocks.append(f"<p>{body_html}</p>")
        return "\n".join(blocks)

    table_short: List[Tuple[Optional[str], str, str]] = []
    table_wide: List[Tuple[Optional[str], str, str]] = []
    seed_items: List[Tuple[Optional[str], str, str]] = []
    desc_items: List[Tuple[Optional[str], str, str]] = []
    quote_items: List[Tuple[Optional[str], str, str]] = []
    error_items: List[Tuple[Optional[str], str, str]] = []

    for cond, key, val_tpl in kv_items:
        norm = _strip_key_symbol(key)
        if any(h in norm for h in ("种子", "文件名", "torrent", "filename")) or norm in {"名称", "name"}:
            seed_items.append((cond, key, val_tpl))
        elif any(h in norm for h in ("描述", "副标题", "description", "subtitle")):
            desc_items.append((cond, key, val_tpl))
        elif any(h in norm for h in ("简介", "剧情", "overview")):
            quote_items.append((cond, key, val_tpl))
        elif any(h in norm for h in ("错误", "失败", "异常", "error")):
            error_items.append((cond, key, val_tpl))
        else:
            is_wide = (
                any(h in norm for h in _TRANSPILE_WIDE_KEY_HINTS)
                or any(v in val_tpl for v in _TRANSPILE_WIDE_VAR_HINTS)
            )
            if is_wide:
                table_wide.append((cond, key, val_tpl))
            else:
                table_short.append((cond, key, val_tpl))

    total_table = len(table_short) + len(table_wide)
    if total_table:
        use_grid = total_table >= 4 and len(table_short) >= 2
        row_conds: List[Optional[str]] = []
        if use_grid:
            t_lines = ["<table bordered striped compact>"]
            pair_end = (len(table_short) // 2) * 2
            for idx in range(0, pair_end, 2):
                c1, k1, v1 = table_short[idx]
                c2, k2, v2 = table_short[idx + 1]
                row_html = (
                    f"<tr><td>{html_utils.escape(k1, quote=True)}</td>"
                    f"<td>{_format_table_cell_tpl(k1, v1, cond=c1, paired=True)}</td>"
                    f"<td>{html_utils.escape(k2, quote=True)}</td>"
                    f"<td>{_format_table_cell_tpl(k2, v2, cond=c2, paired=True)}</td></tr>"
                )
                if c1 and c2:
                    pair_cond = _join_jinja_or([c1, c2])
                    row_conds.append(pair_cond)
                    t_lines.append(f"{{%- if {pair_cond} -%}}\n  {row_html}\n{{%- endif -%}}")
                else:
                    row_conds.append(None)
                    t_lines.append(f"  {row_html}")
            for cond, key, val_tpl in table_wide:
                row_html = (
                    f"<tr><td>{html_utils.escape(key, quote=True)}</td>"
                    f'<td colspan="3">{_format_table_cell_tpl(key, val_tpl)}</td></tr>'
                )
                if cond:
                    row_conds.append(cond)
                    t_lines.append(f"{{%- if {cond} -%}}\n  {row_html}\n{{%- endif -%}}")
                else:
                    row_conds.append(None)
                    t_lines.append(f"  {row_html}")
            if pair_end < len(table_short):
                cond, key, val_tpl = table_short[-1]
                row_html = (
                    f"<tr><td>{html_utils.escape(key, quote=True)}</td>"
                    f'<td colspan="3">{_format_table_cell_tpl(key, val_tpl)}</td></tr>'
                )
                if cond:
                    row_conds.append(cond)
                    t_lines.append(f"{{%- if {cond} -%}}\n  {row_html}\n{{%- endif -%}}")
                else:
                    row_conds.append(None)
                    t_lines.append(f"  {row_html}")
            t_lines.append("</table>")
        else:
            t_lines = ["<table striped compact>"]
            for cond, key, val_tpl in table_short + table_wide:
                row_html = (
                    f"<tr><td>{html_utils.escape(key, quote=True)}</td>"
                    f"<td>{_format_table_cell_tpl(key, val_tpl)}</td></tr>"
                )
                if cond:
                    row_conds.append(cond)
                    t_lines.append(f"{{%- if {cond} -%}}\n  {row_html}\n{{%- endif -%}}")
                else:
                    row_conds.append(None)
                    t_lines.append(f"  {row_html}")
            t_lines.append("</table>")

        # 全部表格行均带条件时在外层补守卫，避免全空时产出非法空 <table></table>
        table_block = "\n".join(t_lines)
        if row_conds and all(row_conds):
            guard_atoms: List[str] = []
            for rc in row_conds:
                if rc:
                    guard_atoms.extend(part.strip() for part in re.split(r"\s+or\s+", rc) if part.strip())
            table_guard = _join_jinja_or(guard_atoms)
            blocks.append(f"{{%- if {table_guard} -%}}\n{table_block}\n{{%- endif -%}}")
        else:
            blocks.append(table_block)

    # 底部默认展开区：种子（带超链接）在前，描述紧贴种子正下方（使用空白控制避免 <p> 内多余空行）
    if seed_items or desc_items:
        conds = [c for c, _, _ in seed_items + desc_items if c]
        all_conditional = len(conds) == len(seed_items) + len(desc_items)
        section_lines: List[str] = []
        if all_conditional and conds:
            section_lines.append(f"{{%- if {_join_jinja_or(conds)} -%}}")
        section_lines.append("<hr/>")
        section_lines.append("<p>")
        inner_parts: List[Tuple[Optional[str], str]] = []
        for cond, key, val_tpl in seed_items:
            escaped_key = html_utils.escape(key, quote=True)
            escaped_val = _escape_jinja_text_for_html(val_tpl)
            seed_html = (
                f'<b>{escaped_key}</b>：{{%- if page_url is string and '
                f'page_url.startswith(("http://", "https://")) -%}}'
                f'<a href="{{{{ page_url | e }}}}">{escaped_val}</a>'
                f'{{%- else -%}}<code>{escaped_val}</code>{{%- endif -%}}'
            )
            inner_parts.append((cond, seed_html))
        for cond, key, val_tpl in desc_items:
            escaped_key = html_utils.escape(key, quote=True)
            escaped_val = _escape_jinja_text_for_html(val_tpl)
            inner_parts.append((cond, f"<b>{escaped_key}</b>：{escaped_val}"))

        for idx, (cond, html_line) in enumerate(inner_parts):
            if idx == 0:
                if cond:
                    section_lines.append(f"  {{%- if {cond} -%}}{html_line}{{%- endif -%}}")
                else:
                    section_lines.append(f"  {html_line}")
            else:
                prev_conds = [c for c, _ in inner_parts[:idx]]
                if cond:
                    if all(prev_conds):
                        prev_expr = _join_jinja_or(prev_conds)
                        br_cond = f"{_wrap_bool_atom(prev_expr)} and {_wrap_bool_atom(cond)}"
                        section_lines.append(f"  {{%- if {br_cond} -%}}<br>{{%- endif -%}}")
                    else:
                        section_lines.append(f"  {{%- if {cond} -%}}<br>{{%- endif -%}}")
                    section_lines.append(f"  {{%- if {cond} -%}}{html_line}{{%- endif -%}}")
                else:
                    if all(prev_conds):
                        section_lines.append(f"  {{%- if {_join_jinja_or(prev_conds)} -%}}<br>{{%- endif -%}}")
                    else:
                        section_lines.append("  <br>")
                    section_lines.append(f"  {html_line}")
        section_lines.append("</p>")
        if all_conditional and conds:
            section_lines.append("{%- endif -%}")
        blocks.append("\n".join(section_lines))

    for cond, key, val_tpl in quote_items:
        escaped_key = html_utils.escape(key, quote=True)
        escaped_val = _escape_jinja_text_for_html(val_tpl)
        quote_block = f"<hr/>\n<p><b>{escaped_key}</b><br>{escaped_val}</p>"
        if cond:
            blocks.append(f"{{%- if {cond} -%}}\n{quote_block}\n{{%- endif -%}}")
        else:
            blocks.append(quote_block)

    for cond, key, val_tpl in error_items:
        escaped_key = html_utils.escape(key, quote=True)
        escaped_val = _escape_jinja_text_for_html(val_tpl)
        err_block = f"<details><summary>{escaped_key}</summary><p>{escaped_val}</p></details>"
        if cond:
            blocks.append(f"{{%- if {cond} -%}}\n{err_block}\n{{%- endif -%}}")
        else:
            blocks.append(err_block)

    return "\n".join(blocks)


def split_notification_template_parts(template_content: Optional[str]) -> Tuple[str, str]:
    """
    将原始通知模板拆分为 ``(plain_template, rich_html)``。

    - 若原始模板未设置 ``telegram_rich_html``，原样保留 ``plain_template`` 的缩进与多行拼接格式；
    - 若包含 ``telegram_rich_html``，安全提取为独立的纯 HTML 字符串，其余普通字段保留为字典字符串。
    """
    raw = str(template_content or "").strip()
    if not raw:
        return "{}", ""
    try:
        parsed = ast.literal_eval(raw)
    except (SyntaxError, ValueError):
        return raw, ""
    if not isinstance(parsed, dict):
        return raw, ""
    if "telegram_rich_html" not in parsed:
        return raw, ""
    rich_html = str(parsed.get("telegram_rich_html") or "")
    plain_dict = {k: v for k, v in parsed.items() if k != "telegram_rich_html"}
    return _format_python_template_dict(plain_dict), rich_html


def merge_notification_template_parts(
    plain_template: str,
    rich_html: Optional[str] = None,
    *,
    safety_validator: Optional[Callable[[str, str], None]] = None,
    label_prefix: str = "通知模板",
    drop_embedded_rich_when_empty: bool = True,
) -> str:
    """
    校验并合并 ``plain_template`` 与可选的 ``rich_html`` 为落库模板字符串。

    - 当 ``rich_html`` 空白时直接返回原始 ``plain_template``（零格式扰动）；
    - 当 ``rich_html`` 非空时将其以 ``telegram_rich_html`` 写入字典字面量并二次校验。
    """
    plain_raw = str(plain_template or "").strip()
    if not plain_raw:
        raise ValueError(f"{label_prefix}普通模板不能为空")
    if len(plain_raw) > _TEMPLATE_MAX_LENGTH:
        raise ValueError(f"{label_prefix}普通模板长度超过上限（{_TEMPLATE_MAX_LENGTH} 字符）")
    try:
        plain_dict = ast.literal_eval(plain_raw)
    except (SyntaxError, ValueError) as err:
        raise ValueError(f"{label_prefix}普通模板必须是合法的 Python 字典格式：{err}") from err
    if not isinstance(plain_dict, dict):
        raise ValueError(f"{label_prefix}普通模板必须是字典格式")
    if not all(isinstance(key, str) for key in plain_dict):
        raise ValueError(f"{label_prefix}字典的键必须为字符串")

    unknown = set(plain_dict) - ALL_TEMPLATE_FIELDS
    if unknown:
        raise ValueError(f"{label_prefix}包含未知字段：{', '.join(sorted(map(str, unknown)))}")

    for field_name, field_val in plain_dict.items():
        if field_val is not None and not isinstance(field_val, str):
            raise ValueError(f"{label_prefix}.{field_name} 必须为字符串")
        if isinstance(field_val, str) and safety_validator:
            safety_validator(field_val, f"{label_prefix}.{field_name}")

    cleaned_rich = str(rich_html or "").strip()
    if not cleaned_rich:
        if drop_embedded_rich_when_empty and "telegram_rich_html" in plain_dict:
            plain_dict.pop("telegram_rich_html", None)
            return _format_python_template_dict(plain_dict)
        return plain_raw

    if safety_validator:
        safety_validator(cleaned_rich, f"{label_prefix}.telegram_rich_html")

    merged = dict(plain_dict)
    merged["telegram_rich_html"] = cleaned_rich
    return _format_python_template_dict(merged)


# -------------------- 模板权威语法、安全与双样例渲染校验引擎 --------------------


def _make_diagnostic(
    *,
    line: int,
    column: int,
    message: str,
    severity: Literal["error", "warning"] = "error",
    target: Optional[Literal["plain", "rich"]] = None,
) -> Dict[str, Any]:
    """构造与前端编辑器契约严格一致的诊断条目。"""
    item: Dict[str, Any] = {
        "line": max(1, int(line or 1)),
        "column": max(1, int(column or 1)),
        "message": str(message),
        "severity": severity,
    }
    if target is not None:
        item["target"] = target
    return item


def _offset_to_line_col(text: str, offset: int) -> Tuple[int, int]:
    """将 0-based 字符偏移转换为 1-based (line, column)。"""
    clamped = max(0, min(offset, len(text)))
    prefix = text[:clamped]
    line = prefix.count("\n") + 1
    last_nl = prefix.rfind("\n")
    column = (clamped - last_nl) if last_nl >= 0 else (clamped + 1)
    return line, max(1, column)


def _normalize_diag_key(message: str) -> str:
    """规范化诊断文案作为去重键，屏蔽行号、字符计数与样例前缀差异。"""
    cleaned = re.sub(r"第\s*\d+\s*行", "", message)
    cleaned = re.sub(r"^（[^）]+渲染结果）", "", cleaned)
    cleaned = re.sub(r"（当前\s*\d+\s*字符）", "", cleaned)
    return re.sub(r"\s+", " ", cleaned).strip()


def _strip_jinja_preserving_positions(template_text: str) -> str:
    """
    剥离 Jinja2 注释/语句/表达式，同时严格保留原模板的换行与字符列偏移：
    - `{# ... #}` 与 `{% ... %}` 的非换行字符替换为空格；
    - `{{ ... }}` 的非换行字符替换为私有区占位符，使静态 HTML 检查能识别动态属性值（如 href）。
    """

    def _replace_token(match: re.Match[str]) -> str:
        token = match.group(0)
        fill = _JINJA_EXPR_PLACEHOLDER_CHAR if token.startswith("{{") else " "
        return "".join("\n" if ch == "\n" else fill for ch in token)

    return _JINJA_ALL_TOKENS_RE.sub(_replace_token, template_text)


class _TelegramRichHTMLValidator(HTMLParser):
    """基于 HTMLParser 的 Telegram Bot API 10.1+ 官方 Rich HTML 结构与协议校验器。"""

    def __init__(self, *, allow_template_placeholders: bool = False) -> None:
        super().__init__(convert_charrefs=False)
        self._allow_template_placeholders = allow_template_placeholders
        self.errors: List[Dict[str, Any]] = []
        self.warnings: List[Dict[str, Any]] = []
        # 栈条目: (tag_lower, open_line, open_col, is_allowed)
        self._stack: List[Tuple[str, int, int, bool]] = []
        self._pending_lt_pos: Optional[Tuple[int, int]] = None
        self._broken_fragments: List[Tuple[int, int, str]] = []

    def _current_pos(self) -> Tuple[int, int]:
        line, offset = self.getpos()
        return max(1, line), max(1, offset + 1)

    def _find_enclosing_table_cell(self) -> Optional[str]:
        for open_tag, _, _, _ in reversed(self._stack):
            if open_tag in {"td", "th"}:
                return open_tag
        return None

    def _validate_anchor_href(
        self,
        attrs: List[Tuple[str, Optional[str]]],
        line: int,
        col: int,
    ) -> None:
        href_found = False
        for attr_name, raw_val in attrs:
            if (attr_name or "").lower() != "href":
                continue
            href_found = True
            unescaped = html_utils.unescape(raw_val or "")
            cleaned = re.sub(r"[\x00-\x1f\x7f]+", "", unescaped).strip()
            if self._allow_template_placeholders and cleaned.startswith(_JINJA_EXPR_PLACEHOLDER_CHAR):
                continue
            if not cleaned:
                self.errors.append(
                    _make_diagnostic(
                        line=line,
                        column=col,
                        message="<a> 标签的 href 属性不能为空",
                        severity="error",
                    )
                )
                continue
            if not cleaned.lower().startswith(TELEGRAM_RICH_ALLOWED_HREF_PREFIXES):
                preview = cleaned[:48] + ("…" if len(cleaned) > 48 else "")
                self.errors.append(
                    _make_diagnostic(
                        line=line,
                        column=col,
                        message=(
                            f"<a> 标签 href 协议不受支持（仅允许 http://、https://、mailto:、tel:、tg://、#）：{preview}"
                        ),
                        severity="error",
                    )
                )
        if not href_found:
            self.warnings.append(
                _make_diagnostic(
                    line=line,
                    column=col,
                    message="<a> 标签缺少 href 属性，链接将无法点击",
                    severity="warning",
                )
            )

    def _validate_opening_tag(
        self,
        tag: str,
        attrs: List[Tuple[str, Optional[str]]],
        *,
        self_closing: bool,
    ) -> None:
        self._pending_lt_pos = None
        line, col = self._current_pos()
        tag_lower = (tag or "").lower()

        if tag_lower not in TELEGRAM_RICH_ALLOWED_TAGS:
            self.errors.append(
                _make_diagnostic(
                    line=line,
                    column=col,
                    message=f"不支持的 Telegram Rich HTML 标签 <{tag_lower}>",
                    severity="error",
                )
            )
            if not self_closing and tag_lower not in TELEGRAM_RICH_VOID_TAGS:
                self._stack.append((tag_lower, line, col, False))
            return

        if tag_lower in TELEGRAM_RICH_BLOCK_TAGS:
            enclosing_cell = self._find_enclosing_table_cell()
            if enclosing_cell is not None:
                self.errors.append(
                    _make_diagnostic(
                        line=line,
                        column=col,
                        message=(
                            f"表格单元格 <{enclosing_cell}> 内不允许嵌套块级标签 <{tag_lower}>"
                            "（Telegram Rich HTML 规范限制）"
                        ),
                        severity="error",
                    )
                )

        if tag_lower == "a":
            self._validate_anchor_href(attrs, line, col)

        if tag_lower in TELEGRAM_RICH_HEADING_TAGS:
            self.warnings.append(
                _make_diagnostic(
                    line=line,
                    column=col,
                    message=f"<{tag_lower}> 在 Telegram macOS 客户端易显示为大号衬线宋体，建议改用 <p><b>...</b></p>",
                    severity="warning",
                )
            )

        if not self_closing and tag_lower not in TELEGRAM_RICH_VOID_TAGS:
            self._stack.append((tag_lower, line, col, True))

    def handle_starttag(self, tag: str, attrs: List[Tuple[str, Optional[str]]]) -> None:
        self._validate_opening_tag(tag, attrs, self_closing=False)

    def handle_startendtag(self, tag: str, attrs: List[Tuple[str, Optional[str]]]) -> None:
        self._validate_opening_tag(tag, attrs, self_closing=True)

    def handle_endtag(self, tag: str) -> None:
        self._pending_lt_pos = None
        line, col = self._current_pos()
        tag_lower = (tag or "").lower()

        if tag_lower in TELEGRAM_RICH_VOID_TAGS:
            self.errors.append(
                _make_diagnostic(
                    line=line,
                    column=col,
                    message=f"自闭合标签 <{tag_lower}> 不需要闭合标签 </{tag_lower}>",
                    severity="error",
                )
            )
            return

        if not self._stack:
            if tag_lower not in TELEGRAM_RICH_ALLOWED_TAGS:
                msg = f"不支持的 Telegram Rich HTML 标签 </{tag_lower}>"
            else:
                msg = f"多余的闭合标签 </{tag_lower}>，缺少对应的开始标签"
            self.errors.append(_make_diagnostic(line=line, column=col, message=msg, severity="error"))
            return

        if self._stack[-1][0] == tag_lower:
            self._stack.pop()
            return

        match_idx: Optional[int] = None
        for idx in range(len(self._stack) - 1, -1, -1):
            if self._stack[idx][0] == tag_lower:
                match_idx = idx
                break

        if match_idx is not None:
            unclosed_above = self._stack[match_idx + 1 :]
            del self._stack[match_idx:]
            for open_tag, open_line, _, is_allowed in reversed(unclosed_above):
                if is_allowed:
                    self.errors.append(
                        _make_diagnostic(
                            line=line,
                            column=col,
                            message=(
                                f"标签闭合错位：期望 </{open_tag}>（第 {open_line} 行打开），"
                                f"但遇到 </{tag_lower}>"
                            ),
                            severity="error",
                        )
                    )
            return

        if tag_lower not in TELEGRAM_RICH_ALLOWED_TAGS:
            msg = f"不支持的 Telegram Rich HTML 标签 </{tag_lower}>"
        else:
            top_tag, top_line, _, _ = self._stack[-1]
            msg = f"错位的闭合标签 </{tag_lower}>，当前待闭合标签为 <{top_tag}>（第 {top_line} 行）"
        self.errors.append(_make_diagnostic(line=line, column=col, message=msg, severity="error"))

    def handle_entityref(self, name: str) -> None:
        self._pending_lt_pos = None

    def handle_charref(self, name: str) -> None:
        self._pending_lt_pos = None

    def handle_data(self, data: str) -> None:
        if not data:
            return
        if self._pending_lt_pos is not None:
            pending_line, pending_col = self._pending_lt_pos
            self._pending_lt_pos = None
            combined = "<" + data
            if _BROKEN_TAG_START_RE.match(combined):
                self._broken_fragments.append((pending_line, pending_col, combined.strip()[:32]))
            return
        if data == "<":
            self._pending_lt_pos = self._current_pos()
            return
        if data.startswith("<") and _BROKEN_TAG_START_RE.match(data):
            line, col = self._current_pos()
            self._broken_fragments.append((line, col, data.strip()[:32]))

    def finalize(self) -> None:
        for open_tag, open_line, open_col, is_allowed in self._stack:
            if is_allowed:
                self.errors.append(
                    _make_diagnostic(
                        line=open_line,
                        column=open_col,
                        message=f"标签 <{open_tag}> 未闭合，缺少 </{open_tag}>",
                        severity="error",
                    )
                )
        self._stack.clear()
        if self._broken_fragments and not self.errors:
            for line, col, snippet in self._broken_fragments:
                self.errors.append(
                    _make_diagnostic(
                        line=line,
                        column=col,
                        message=f"存在未完整闭合的 HTML 标签语法：{snippet}",
                        severity="error",
                    )
                )


def validate_telegram_rich_html(
    html_text: str,
    *,
    allow_template_placeholders: bool = False,
    check_max_length: bool = True,
) -> Tuple[List[Dict[str, Any]], List[Dict[str, Any]]]:
    """
    严格对照 Telegram Bot API 10.1+ 官方 Rich HTML 白名单校验 HTML 文本，
    返回 ``(errors, warnings)``，每条包含 1-based ``line``、``column``、``message`` 与 ``severity``。
    """
    text = html_text if isinstance(html_text, str) else str(html_text or "")
    validator = _TelegramRichHTMLValidator(allow_template_placeholders=allow_template_placeholders)
    validator.feed(text)
    validator.close()
    validator.finalize()

    if check_max_length and len(text) > TELEGRAM_RICH_HTML_MAX_CHARS:
        over_line, over_col = _offset_to_line_col(text, TELEGRAM_RICH_HTML_MAX_CHARS)
        validator.errors.append(
            _make_diagnostic(
                line=over_line,
                column=over_col,
                message=(
                    f"Telegram Rich HTML 长度超出 {TELEGRAM_RICH_HTML_MAX_CHARS} 字符上限"
                    f"（当前 {len(text)} 字符）"
                ),
                severity="error",
            )
        )

    return validator.errors, validator.warnings


def _extract_exception_detail(err: Exception) -> str:
    detail = getattr(err, "detail", None)
    if isinstance(detail, str) and detail.strip():
        return detail.strip()
    return str(err).strip() or type(err).__name__


def _extract_line_from_message(message: str, default_line: int = 1) -> int:
    match = _LINE_NUMBER_IN_MSG_RE.search(message or "")
    if match:
        try:
            return max(1, int(match.group(1)))
        except ValueError:
            pass
    return max(1, default_line)


def _is_static_int_node(node: Any) -> bool:
    """判断 Jinja2 AST 节点是否为静态整数常量（兼容一元正负号）。"""
    if isinstance(node, jinja_nodes.Const) and isinstance(node.value, int) and not isinstance(node.value, bool):
        return True
    if isinstance(node, (jinja_nodes.Neg, jinja_nodes.Pos)):
        inner = node.node
        return isinstance(inner, jinja_nodes.Const) and isinstance(inner.value, int) and not isinstance(inner.value, bool)
    return False


def _validate_getitem_arg_safety(arg: Any) -> Optional[str]:
    """
    校验 Getitem 下标节点安全性：
    - 放行静态整数、静态整数切片与不含下划线前缀/双下划线的静态字符串键；
    - 拦截动态拼接或变量下标，防止通过 ['_' ~ '_class_'] 绕过静态属性检查。
    """
    if _is_static_int_node(arg):
        return None
    if isinstance(arg, jinja_nodes.Const) and isinstance(arg.value, str):
        key_text = arg.value
        if key_text.startswith("_") or "__" in key_text:
            return f"禁止通过下标访问内部属性：{key_text}"
        return None
    if isinstance(arg, jinja_nodes.Slice):
        for bound in (arg.start, arg.stop, arg.step):
            if bound is not None and not _is_static_int_node(bound):
                return "禁止使用动态下标表达式访问属性"
        return None
    return "禁止使用动态下标表达式访问属性"


def _try_eval_static_number(node: Any) -> Optional[float | int]:
    """安全折叠有限深度的纯数值常量表达式，用于拦截 'A' * (10 ** 8) 等乘法膨胀。"""
    if isinstance(node, jinja_nodes.Const) and isinstance(node.value, (int, float)) and not isinstance(node.value, bool):
        return node.value
    if isinstance(node, jinja_nodes.Neg):
        inner = _try_eval_static_number(node.node)
        return -inner if inner is not None else None
    if isinstance(node, jinja_nodes.Pos):
        return _try_eval_static_number(node.node)
    if isinstance(node, (jinja_nodes.Add, jinja_nodes.Sub, jinja_nodes.Mul, jinja_nodes.Pow)):
        left = _try_eval_static_number(node.left)
        right = _try_eval_static_number(node.right)
        if left is None or right is None:
            return None
        if isinstance(node, jinja_nodes.Add):
            return left + right
        if isinstance(node, jinja_nodes.Sub):
            return left - right
        if isinstance(node, jinja_nodes.Mul):
            return left * right
        if isinstance(node, jinja_nodes.Pow):
            if abs(right) > _TEMPLATE_MAX_POW_EXPONENT or abs(left) > 10000:
                return _TEMPLATE_MAX_MUL_FACTOR + 1
            try:
                return left ** right
            except (OverflowError, ValueError, ZeroDivisionError):
                return _TEMPLATE_MAX_MUL_FACTOR + 1
    return None


def _static_sequence_length(node: Any) -> Optional[int]:
    """估算静态字符串/列表/元组常量或其拼接表达式的长度，非静态序列返回 None。"""
    if isinstance(node, jinja_nodes.Const) and isinstance(node.value, str):
        return len(node.value)
    if isinstance(node, (jinja_nodes.List, jinja_nodes.Tuple)):
        return len(node.items)
    if isinstance(node, jinja_nodes.Concat):
        total = 0
        for item in node.nodes:
            part_len = _static_sequence_length(item)
            total += part_len if part_len is not None else 1
        return total
    return None


def _is_sequence_like_node(node: Any) -> bool:
    """判断节点是否为字符串/列表/元组常量或其重复表达式。"""
    if _static_sequence_length(node) is not None:
        return True
    if isinstance(node, jinja_nodes.Mul):
        return _is_sequence_like_node(node.left) or _is_sequence_like_node(node.right)
    return False


def _collect_mul_chain_factor(node: Any) -> float:
    """提取连续 Mul 链中的所有静态数值因子乘积，用于拦截 ('A' * 200) * 200 链式膨胀。"""
    if not isinstance(node, jinja_nodes.Mul):
        return 1.0
    left_num = _try_eval_static_number(node.left)
    right_num = _try_eval_static_number(node.right)
    if left_num is not None and right_num is not None:
        return abs(left_num * right_num)
    factor = 1.0
    if left_num is not None:
        factor *= max(1.0, abs(left_num))
    elif isinstance(node.left, jinja_nodes.Mul):
        factor *= _collect_mul_chain_factor(node.left)
    if right_num is not None:
        factor *= max(1.0, abs(right_num))
    elif isinstance(node.right, jinja_nodes.Mul):
        factor *= _collect_mul_chain_factor(node.right)
    return factor


def audit_jinja2_template_ast(
    parsed_ast: jinja_nodes.Template,
    *,
    line_count: int,
) -> List[Dict[str, Any]]:
    """
    统一执行 Jinja2 AST 安全审计，返回精确行号诊断列表。
    供模板草稿校验器与系统设置/转译接口共用，确保安全规则零漂移。
    """
    errors: List[Dict[str, Any]] = []

    def _node_line(node: Any) -> int:
        raw_line = getattr(node, "lineno", None) or 1
        return min(max(1, int(raw_line)), line_count)

    for node in parsed_ast.find_all(_FORBIDDEN_TEMPLATE_NODE_TYPES):
        errors.append(
            _make_diagnostic(
                line=_node_line(node),
                column=1,
                message=f"包含不允许的模板指令：{type(node).__name__}",
            )
        )

    for node in parsed_ast.find_all(jinja_nodes.Name):
        if node.name == "_" and getattr(node, "ctx", None) == "store":
            continue
        if node.name.startswith("_") or node.name in _FORBIDDEN_TEMPLATE_NAMES:
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message=f"包含不允许的变量引用：{node.name}",
                )
            )

    for node in parsed_ast.find_all(jinja_nodes.Getattr):
        if node.attr.startswith("_"):
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message=f"禁止访问内部或私有属性：{node.attr}",
                )
            )

    for node in parsed_ast.find_all(jinja_nodes.Getitem):
        getitem_err = _validate_getitem_arg_safety(node.arg)
        if getitem_err:
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message=getitem_err,
                )
            )

    for node in parsed_ast.find_all(jinja_nodes.Filter):
        if node.name in _FORBIDDEN_TEMPLATE_FILTERS or node.name.startswith("_"):
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message=f"包含不允许的过滤器：{node.name}",
                )
            )

    # 收集循环内 Call/Mul 与模板内赋值产生/变更的容器变量，拦截循环与接力内存膨胀
    loop_call_ids: set[int] = set()
    loop_mul_ids: set[int] = set()
    for for_node in parsed_ast.find_all(jinja_nodes.For):
        for call_node in for_node.find_all(jinja_nodes.Call):
            loop_call_ids.add(id(call_node))
        for mul_node in for_node.find_all(jinja_nodes.Mul):
            loop_mul_ids.add(id(mul_node))

    assign_mul_ids: set[int] = set()
    assigned_vars: set[str] = set()
    list_assigned_vars: set[str] = set()
    for assign_node in parsed_ast.find_all((jinja_nodes.Assign, jinja_nodes.AssignBlock)):
        target = getattr(assign_node, "target", None)
        assigned_names = (
            [n.name for n in target.find_all(jinja_nodes.Name) if n.name != "_"]
            if target is not None
            else []
        )
        assigned_vars.update(assigned_names)
        assign_rhs = getattr(assign_node, "node", None)
        if isinstance(assign_rhs, (jinja_nodes.List, jinja_nodes.Tuple)):
            list_assigned_vars.update(assigned_names)
        for mul_node in assign_node.find_all(jinja_nodes.Mul):
            assign_mul_ids.add(id(mul_node))

    for call_node in parsed_ast.find_all(jinja_nodes.Call):
        callee = call_node.node
        if (
            isinstance(callee, jinja_nodes.Getattr)
            and callee.attr in _CONTAINER_MUTATION_METHODS
            and isinstance(callee.node, jinja_nodes.Name)
        ):
            list_assigned_vars.add(callee.node.name)

    mutation_call_count = 0
    for node in parsed_ast.find_all(jinja_nodes.Call):
        callee = node.node
        if isinstance(callee, jinja_nodes.Getattr):
            if callee.attr.startswith("_") or callee.attr not in _ALLOWED_TEMPLATE_METHODS:
                errors.append(
                    _make_diagnostic(
                        line=_node_line(node),
                        column=1,
                        message=f"禁止调用方法：{callee.attr}",
                    )
                )
            elif callee.attr in _CONTAINER_MUTATION_METHODS:
                mutation_call_count += 1
                if id(node) in loop_call_ids:
                    errors.append(
                        _make_diagnostic(
                            line=_node_line(node),
                            column=1,
                            message=f"禁止在循环内调用容器变更方法：{callee.attr}",
                        )
                    )
                    continue
                if mutation_call_count > _TEMPLATE_MAX_MUTATION_CALLS:
                    errors.append(
                        _make_diagnostic(
                            line=_node_line(node),
                            column=1,
                            message=f"包含存在内存膨胀风险的容器变更调用：{callee.attr}",
                        )
                    )
                    continue
                target_var = callee.node.name if isinstance(callee.node, jinja_nodes.Name) else None
                referenced_arg_names: set[str] = set()
                for arg_node in list(node.args) + [kw.value for kw in node.kwargs]:
                    for name_node in arg_node.find_all(jinja_nodes.Name):
                        referenced_arg_names.add(name_node.name)
                if node.dyn_args is not None:
                    for name_node in node.dyn_args.find_all(jinja_nodes.Name):
                        referenced_arg_names.add(name_node.name)
                if callee.attr == "extend":
                    # extend 仅允许传入无自引用且不引用其他列表变量的静态字面量列表/元组，彻底阻断倍增 DoS
                    is_static_seq_arg = (
                        len(node.args) == 1
                        and isinstance(node.args[0], (jinja_nodes.List, jinja_nodes.Tuple))
                        and not node.kwargs
                        and node.dyn_args is None
                        and node.dyn_kwargs is None
                    )
                    if (
                        not is_static_seq_arg
                        or (target_var and target_var in referenced_arg_names)
                        or bool(referenced_arg_names & list_assigned_vars)
                    ):
                        errors.append(
                            _make_diagnostic(
                                line=_node_line(node),
                                column=1,
                                message="包含存在内存膨胀风险的容器变更调用：extend",
                            )
                        )
                elif (
                    (target_var and target_var in referenced_arg_names)
                    or bool(referenced_arg_names & list_assigned_vars)
                ):
                    errors.append(
                        _make_diagnostic(
                            line=_node_line(node),
                            column=1,
                            message="包含存在内存膨胀风险的容器变更调用：append",
                        )
                    )
        elif isinstance(callee, jinja_nodes.Name):
            if callee.name not in _ALLOWED_TEMPLATE_FUNCTIONS:
                errors.append(
                    _make_diagnostic(
                        line=_node_line(node),
                        column=1,
                        message=f"禁止调用函数：{callee.name}",
                    )
                )
        else:
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message="包含不允许的动态函数调用表达式",
                )
            )

    for node in parsed_ast.find_all(jinja_nodes.Pow):
        exp_num = _try_eval_static_number(node.right)
        folded = _try_eval_static_number(node)
        if (
            exp_num is None
            or abs(exp_num) > _TEMPLATE_MAX_POW_EXPONENT
            or (folded is not None and abs(folded) > _TEMPLATE_MAX_MUL_FACTOR)
        ):
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message="包含超过安全上限的乘法或幂运算表达式",
                )
            )

    # 拦截直接乘法膨胀、序列乘变量、循环内乘法膨胀以及多步 {% set %} 接力乘法膨胀
    chained_assign_mul_product = 1.0
    for node in parsed_ast.find_all(jinja_nodes.Mul):
        left_num = _try_eval_static_number(node.left)
        right_num = _try_eval_static_number(node.right)
        if left_num is not None and right_num is not None:
            continue

        left_seq = _is_sequence_like_node(node.left)
        right_seq = _is_sequence_like_node(node.right)
        chain_factor = _collect_mul_chain_factor(node)
        mul_unsafe = False

        if left_seq or right_seq:
            other_num = right_num if left_seq else left_num
            seq_node = node.left if left_seq else node.right
            seq_len = _static_sequence_length(seq_node)
            if other_num is None or abs(other_num) > _TEMPLATE_MAX_MUL_FACTOR:
                mul_unsafe = True
            elif chain_factor > _TEMPLATE_MAX_MUL_FACTOR:
                mul_unsafe = True
            elif seq_len is not None and max(1, seq_len) * abs(other_num) > _TEMPLATE_MAX_SEQ_MUL_RESULT:
                mul_unsafe = True
        else:
            const_factor = left_num if left_num is not None else right_num
            if const_factor is not None and abs(const_factor) > _TEMPLATE_MAX_MUL_FACTOR:
                mul_unsafe = True
            elif chain_factor > _TEMPLATE_MAX_MUL_FACTOR:
                mul_unsafe = True

        if not mul_unsafe and id(node) in loop_mul_ids and chain_factor > 1:
            mul_unsafe = True

        if not mul_unsafe:
            uses_assigned_var = any(
                name_node.name in assigned_vars for name_node in node.find_all(jinja_nodes.Name)
            )
            if (id(node) in assign_mul_ids or uses_assigned_var) and chain_factor > 1:
                chained_assign_mul_product *= chain_factor
                if chained_assign_mul_product > _TEMPLATE_MAX_MUL_FACTOR:
                    mul_unsafe = True

        if mul_unsafe:
            errors.append(
                _make_diagnostic(
                    line=_node_line(node),
                    column=1,
                    message="包含超过安全上限的乘法或幂运算表达式",
                )
            )

    return errors


def _check_jinja2_ast_and_safety(
    template_text: str,
    *,
    label: str,
    safety_validator: Optional[Callable[[str, str], None]] = None,
) -> Tuple[List[Dict[str, Any]], bool]:
    """
    对 Jinja2 模板文本执行沙箱 AST 语法与安全审计，返回 ``(errors, has_syntax_error)``。
    每条错误均尽量提取精确的 1-based ``line``。
    """
    errors: List[Dict[str, Any]] = []
    if not isinstance(template_text, str):
        return [_make_diagnostic(line=1, column=1, message=f"{label}必须为字符串")], True

    line_count = max(1, template_text.count("\n") + 1)
    if len(template_text) > _TEMPLATE_MAX_LENGTH:
        over_line, over_col = _offset_to_line_col(template_text, _TEMPLATE_MAX_LENGTH)
        errors.append(
            _make_diagnostic(
                line=over_line,
                column=over_col,
                message=f"{label}长度超过上限（{_TEMPLATE_MAX_LENGTH} 字符）",
            )
        )

    sandbox_env = _build_template_parse_env()
    try:
        parsed_ast = sandbox_env.parse(template_text)
    except TemplateSyntaxError as err:
        err_line = min(max(1, err.lineno or 1), line_count)
        errors.append(
            _make_diagnostic(
                line=err_line,
                column=1,
                message=f"Jinja2 语法错误：{err.message}",
            )
        )
        return errors, True

    errors.extend(audit_jinja2_template_ast(parsed_ast, line_count=line_count))

    if safety_validator and not errors:
        try:
            safety_validator(template_text, label)
        except Exception as err:
            detail = _extract_exception_detail(err)
            err_line = min(_extract_line_from_message(detail, 1), line_count)
            errors.append(_make_diagnostic(line=err_line, column=1, message=detail))

    # 同一行相同文案去重
    deduped: List[Dict[str, Any]] = []
    seen: set[Tuple[int, str]] = set()
    for item in errors:
        sig = (item["line"], item["message"])
        if sig not in seen:
            seen.add(sig)
            deduped.append(item)
    return deduped, False


def _find_first_non_literal_node(node: ast.AST) -> Optional[ast.AST]:
    """定位 Python 表达式中首个不满足 ast.literal_eval 的 AST 节点，用于精确报错定位。"""
    if isinstance(node, ast.Constant):
        return None
    if isinstance(node, (ast.Tuple, ast.List, ast.Set)):
        for elt in node.elts:
            bad = _find_first_non_literal_node(elt)
            if bad is not None:
                return bad
        return None
    if isinstance(node, ast.Dict):
        for key_node, val_node in zip(node.keys, node.values):
            if key_node is None:
                return val_node
            bad_key = _find_first_non_literal_node(key_node)
            if bad_key is not None:
                return bad_key
            bad_val = _find_first_non_literal_node(val_node)
            if bad_val is not None:
                return bad_val
        return None
    if isinstance(node, ast.UnaryOp) and isinstance(node.op, (ast.UAdd, ast.USub)):
        if isinstance(node.operand, ast.Constant) and isinstance(node.operand.value, (int, float, complex)):
            return None
    if isinstance(node, ast.BinOp) and isinstance(node.op, (ast.Add, ast.Sub)):
        left_ok = _find_first_non_literal_node(node.left) is None
        right_ok = isinstance(node.right, ast.Constant) and isinstance(node.right.value, complex)
        if left_ok and right_ok:
            return None
    return node


def _extract_dict_ast_spans(
    expr_node: ast.AST,
) -> Tuple[Dict[str, Tuple[int, int, int, int]], List[Tuple[str, int, int]], List[Tuple[Any, int, int]]]:
    """
    提取 ``ast.Dict`` 各键与值在源码中的精确位置：
    返回 ``(key_spans, duplicate_keys, non_str_keys)``，其中
    ``key_spans[key] = (key_line, key_col, val_line, val_end_line)``。
    """
    key_spans: Dict[str, Tuple[int, int, int, int]] = {}
    duplicate_keys: List[Tuple[str, int, int]] = []
    non_str_keys: List[Tuple[Any, int, int]] = []
    if not isinstance(expr_node, ast.Dict):
        return key_spans, duplicate_keys, non_str_keys

    for key_node, val_node in zip(expr_node.keys, expr_node.values):
        if key_node is None:
            continue
        key_line = max(1, getattr(key_node, "lineno", 1))
        key_col = max(1, getattr(key_node, "col_offset", 0) + 1)
        val_line = max(1, getattr(val_node, "lineno", key_line))
        val_end_line = max(val_line, getattr(val_node, "end_lineno", val_line) or val_line)
        if isinstance(key_node, ast.Constant) and isinstance(key_node.value, str):
            key_name = key_node.value
            if key_name in key_spans:
                duplicate_keys.append((key_name, key_line, key_col))
            key_spans[key_name] = (key_line, key_col, val_line, val_end_line)
        else:
            non_str_keys.append((key_node, key_line, key_col))
    return key_spans, duplicate_keys, non_str_keys


def _build_validation_samples(
    template_type: str,
    *,
    randomize_image: bool = False,
    cached_items: Optional[Sequence[Dict[str, Any]]] = None,
) -> List[Tuple[str, str, Dict[str, Any], str, Optional[str]]]:
    """
    构造脱敏后的电影与剧集两套实测渲染上下文。
    返回 ``[(media_kind, sample_label, context, image_url, torrent_link), ...]``。
    单次校验仅预加载一次 ``TmdbCache().list_items()``，供电影与剧集共享复用。
    """
    effective_type = (
        template_type
        if template_type in _TEMPLATE_TO_NOTIFICATION_TYPE
        else ContentType.DownloadAdded.value
    )
    if cached_items is None:
        try:
            from app.modules.themoviedb.tmdb_cache import TmdbCache

            loaded_items: Sequence[Dict[str, Any]] = TmdbCache().list_items()
        except Exception as err:
            logger.debug(f"读取 TMDB 缓存图片失败，降级无图预览：{err}")
            loaded_items = []
    else:
        loaded_items = cached_items

    builder = TemplateHelper().builder
    samples: List[Tuple[str, str, Dict[str, Any], str, Optional[str]]] = []
    for media_kind in ("movie", "tv"):
        render_kwargs, image_url, sample_label = build_template_test_sample(
            template_type=effective_type,
            media_kind=media_kind,
            randomize_image=randomize_image,
            cached_items=loaded_items,
        )
        context = builder.build(**render_kwargs)
        torrent_obj = render_kwargs.get("torrentinfo")
        torrent_link = getattr(torrent_obj, "page_url", None) if torrent_obj else None
        samples.append((media_kind, sample_label, context, image_url, torrent_link))
    return samples


def _validate_rich_html_block(
    rich_raw: str,
    *,
    label: str,
    target: Literal["plain", "rich"],
    samples: Sequence[Tuple[str, str, Dict[str, Any], str, Optional[str]]],
    safety_validator: Optional[Callable[[str, str], None]] = None,
    base_line: int = 1,
    max_line: Optional[int] = None,
    rendered_out: Optional[Dict[str, str]] = None,
) -> Tuple[List[Dict[str, Any]], List[Dict[str, Any]]]:
    """
    校验单个 Rich HTML 模板文本（支持独立 Rich 编辑器或普通模板内嵌字段）：
    1. Jinja2 沙箱 AST 语法与安全审计；
    2. 剔除 Jinja2 标签并保留换行/列偏移后的静态 Telegram Rich HTML 结构检查；
    3. 使用电影/剧集两套样例实测渲染，并对渲染结果再次运行 ``validate_telegram_rich_html``。
    """
    errors: List[Dict[str, Any]] = []
    warnings: List[Dict[str, Any]] = []
    local_lines = max(1, rich_raw.count("\n") + 1)
    effective_max_line = max_line if max_line is not None else (base_line + local_lines - 1)

    def _map_line(inner_line: int) -> int:
        mapped = base_line + max(0, int(inner_line or 1) - 1)
        return min(max(base_line, mapped), effective_max_line)

    jinja_errors, has_jinja_syntax_error = _check_jinja2_ast_and_safety(
        rich_raw,
        label=label,
        safety_validator=safety_validator,
    )
    for err in jinja_errors:
        errors.append(
            _make_diagnostic(
                line=_map_line(err["line"]),
                column=err["column"],
                message=err["message"],
                severity="error",
            )
        )

    seen_error_keys = {_normalize_diag_key(err["message"]) for err in errors}
    seen_warning_keys: set[str] = set()

    if not has_jinja_syntax_error:
        stripped = _strip_jinja_preserving_positions(rich_raw)
        static_errors, static_warnings = validate_telegram_rich_html(
            stripped,
            allow_template_placeholders=True,
            check_max_length=False,
        )
        for err in static_errors:
            key = _normalize_diag_key(err["message"])
            if key not in seen_error_keys:
                seen_error_keys.add(key)
                errors.append(
                    _make_diagnostic(
                        line=_map_line(err["line"]),
                        column=err["column"],
                        message=err["message"],
                        severity="error",
                    )
                )
        for warn in static_warnings:
            key = _normalize_diag_key(warn["message"])
            if key not in seen_warning_keys:
                seen_warning_keys.add(key)
                warnings.append(
                    _make_diagnostic(
                        line=_map_line(warn["line"]),
                        column=warn["column"],
                        message=warn["message"],
                        severity="warning",
                        target=target,
                    )
                )

    # 仅在通过 Jinja2 语法与安全审计时执行真实样例渲染
    if not jinja_errors:
        seen_runtime_errors: set[str] = set()
        for media_kind, sample_label, context, _, _ in samples:
            try:
                rendered_html = TemplateHelper.render_with_context(rich_raw, context)
            except Exception as err:
                err_msg = str(err).strip() or type(err).__name__
                runtime_key = _normalize_diag_key(err_msg)
                if runtime_key not in seen_runtime_errors:
                    seen_runtime_errors.add(runtime_key)
                    err_line = getattr(err, "lineno", None) or _extract_line_from_message(err_msg, 1)
                    errors.append(
                        _make_diagnostic(
                            line=_map_line(err_line),
                            column=1,
                            message=f"Rich HTML 渲染异常（{sample_label}）：{err_msg}",
                            severity="error",
                        )
                    )
                continue

            if rendered_out is not None:
                rendered_out[media_kind] = rendered_html

            ren_errors, ren_warnings = validate_telegram_rich_html(
                rendered_html,
                allow_template_placeholders=False,
                check_max_length=True,
            )
            source_lines = rich_raw.splitlines() or [""]
            for err in ren_errors:
                key = _normalize_diag_key(err["message"])
                if key not in seen_error_keys:
                    seen_error_keys.add(key)
                    mapped_line = _map_line(err["line"])
                    src_line_idx = max(0, min(mapped_line - base_line, len(source_lines) - 1))
                    max_col = max(1, len(source_lines[src_line_idx]) + 1)
                    clamped_col = min(max(1, err["column"]), max_col)
                    errors.append(
                        _make_diagnostic(
                            line=mapped_line,
                            column=clamped_col,
                            message=f"（{sample_label} 渲染结果）{err['message']}",
                            severity="error",
                        )
                    )
            for warn in ren_warnings:
                key = _normalize_diag_key(warn["message"])
                if key not in seen_warning_keys:
                    seen_warning_keys.add(key)
                    warnings.append(
                        _make_diagnostic(
                            line=_map_line(warn["line"]),
                            column=warn["column"],
                            message=warn["message"],
                            severity="warning",
                            target=target,
                        )
                    )

    return errors, warnings


def validate_notification_template_draft(
    template_type: str,
    plain_template: str,
    rich_html: str = "",
    *,
    safety_validator: Optional[Callable[[str, str], None]] = None,
    randomize_image: bool = False,
) -> Dict[str, Any]:
    """
    权威校验通知模板草稿（普通模板字典 + 可选 Telegram Rich Message HTML）：
    - 普通模板：非空、Jinja2 沙箱安全与语法（精确行号）、``ast.literal_eval`` 合法字典（精确行列）、
      键白名单（``ALL_TEMPLATE_FIELDS``）、各字符串字段 Jinja2 沙箱安全、电影/剧集双样例实测渲染；
    - Rich HTML：Jinja2 沙箱安全与语法、剔除 Jinja2 后静态 Telegram Rich HTML 结构检查、
      电影/剧集双样例实测渲染后二次 Rich HTML 校验。
    """
    plain_errors: List[Dict[str, Any]] = []
    rich_errors: List[Dict[str, Any]] = []
    warnings: List[Dict[str, Any]] = []

    samples = _build_validation_samples(template_type, randomize_image=randomize_image)
    label_prefix = f"通知模板 {template_type}" if template_type else "通知模板"
    previews: Dict[str, Dict[str, Any]] = {
        media_kind: {
            "sample_label": sample_label,
            "image": image_url,
            "plain_title": "",
            "plain_text": "",
            "rich_html": "",
        }
        for media_kind, sample_label, _, image_url, _ in samples
    }
    plain_rendered_by_kind: Dict[str, Dict[str, Any]] = {}
    rich_rendered_by_kind: Dict[str, str] = {}

    plain_raw = plain_template if isinstance(plain_template, str) else str(plain_template or "")
    plain_stripped = plain_raw.strip()
    plain_line_count = max(1, plain_raw.count("\n") + 1)

    plain_dict: Optional[Dict[str, Any]] = None
    key_spans: Dict[str, Tuple[int, int, int, int]] = {}
    has_plain_safety_or_syntax_error = False

    if not plain_stripped:
        plain_errors.append(
            _make_diagnostic(line=1, column=1, message="普通模板不能为空", severity="error")
        )
    elif len(plain_raw) > _TEMPLATE_MAX_LENGTH:
        over_line, over_col = _offset_to_line_col(plain_raw, _TEMPLATE_MAX_LENGTH)
        plain_errors.append(
            _make_diagnostic(
                line=over_line,
                column=over_col,
                message=f"{label_prefix}普通模板长度超过上限（{_TEMPLATE_MAX_LENGTH} 字符）",
                severity="error",
            )
        )
    else:
        # 1) 先以 Python 字典字面量解析 AST（绝不对未解转义的字典源码跑 Jinja2 parser，避免 \' / \" 误报 422）
        parsed_expr: Optional[ast.Expression] = None
        try:
            parsed_expr = ast.parse(plain_raw, mode="eval")
        except SyntaxError as err:
            err_line = min(max(1, err.lineno or 1), plain_line_count)
            err_col = max(1, err.offset or 1)
            plain_errors.append(
                _make_diagnostic(
                    line=err_line,
                    column=err_col,
                    message=f"Python 字典语法错误：{err.msg}",
                    severity="error",
                )
            )

        if parsed_expr is not None:
            try:
                evaluated = ast.literal_eval(plain_raw)
            except (SyntaxError, ValueError) as err:
                bad_node = _find_first_non_literal_node(parsed_expr.body)
                if bad_node is not None:
                    err_line = min(max(1, getattr(bad_node, "lineno", 1)), plain_line_count)
                    err_col = max(1, getattr(bad_node, "col_offset", 0) + 1)
                else:
                    err_line = min(max(1, getattr(err, "lineno", None) or 1), plain_line_count)
                    err_col = max(1, getattr(err, "offset", None) or 1)
                plain_errors.append(
                    _make_diagnostic(
                        line=err_line,
                        column=err_col,
                        message=f"普通模板必须是合法的 Python 字面量字典：{err}",
                        severity="error",
                    )
                )
            else:
                if not isinstance(evaluated, dict):
                    body_line = min(max(1, getattr(parsed_expr.body, "lineno", 1)), plain_line_count)
                    body_col = max(1, getattr(parsed_expr.body, "col_offset", 0) + 1)
                    plain_errors.append(
                        _make_diagnostic(
                            line=body_line,
                            column=body_col,
                            message="普通模板必须是 Python 字典格式（例如 {'title': '...', 'text': '...'}）",
                            severity="error",
                        )
                    )
                else:
                    plain_dict = evaluated
                    key_spans, duplicate_keys, non_str_keys = _extract_dict_ast_spans(parsed_expr.body)

                    for dup_key, dup_line, dup_col in duplicate_keys:
                        warnings.append(
                            _make_diagnostic(
                                line=dup_line,
                                column=dup_col,
                                message=f"模板字段 '{dup_key}' 重复定义，后面的值将覆盖前面的值",
                                severity="warning",
                                target="plain",
                            )
                        )

                    for _, key_line, key_col in non_str_keys:
                        plain_errors.append(
                            _make_diagnostic(
                                line=key_line,
                                column=key_col,
                                message="模板字典的键必须为字符串",
                                severity="error",
                            )
                        )

                    # 3) 白名单字段与值类型校验
                    allowed_list = ", ".join(sorted(ALL_TEMPLATE_FIELDS))
                    for field_key, field_val in plain_dict.items():
                        if not isinstance(field_key, str):
                            continue
                        span = key_spans.get(field_key, (1, 1, 1, plain_line_count))
                        key_line, key_col, val_line, val_end_line = span
                        if field_key not in ALL_TEMPLATE_FIELDS:
                            plain_errors.append(
                                _make_diagnostic(
                                    line=key_line,
                                    column=key_col,
                                    message=f"包含未知模板字段 '{field_key}'，仅支持：{allowed_list}",
                                    severity="error",
                                )
                            )
                            continue
                        if field_val is not None and not isinstance(field_val, str):
                            plain_errors.append(
                                _make_diagnostic(
                                    line=val_line,
                                    column=key_col,
                                    message=f"模板字段 '{field_key}' 的值必须为字符串",
                                    severity="error",
                                )
                            )

                    # 4) 逐字符串字段 Jinja2 沙箱校验（捕获字符串转义绕过与字段级错误并映射源码行号）
                    seen_plain_keys = {_normalize_diag_key(item["message"]) for item in plain_errors}
                    for field_key, field_val in plain_dict.items():
                        if not isinstance(field_key, str) or field_key not in ALL_TEMPLATE_FIELDS:
                            continue
                        if not isinstance(field_val, str):
                            continue
                        _, _, val_line, val_end_line = key_spans.get(field_key, (1, 1, 1, plain_line_count))
                        field_errors, _ = _check_jinja2_ast_and_safety(
                            field_val,
                            label=f"{label_prefix}.{field_key}",
                            safety_validator=safety_validator,
                        )
                        for err in field_errors:
                            has_plain_safety_or_syntax_error = True
                            diag_key = _normalize_diag_key(err["message"])
                            if diag_key in seen_plain_keys:
                                continue
                            seen_plain_keys.add(diag_key)
                            mapped_line = min(val_line + max(0, err["line"] - 1), val_end_line)
                            plain_errors.append(
                                _make_diagnostic(
                                    line=mapped_line,
                                    column=err["column"],
                                    message=f"字段 '{field_key}' {err['message']}",
                                    severity="error",
                                )
                            )

                    # 5) 仅在全部静态语法/字段/安全检查通过后执行双样例实测渲染
                    if not plain_errors and not has_plain_safety_or_syntax_error:
                        parsed_json = TemplateHelper.parse_template_content(plain_raw, "literal")
                        if not parsed_json:
                            plain_errors.append(
                                _make_diagnostic(
                                    line=1,
                                    column=1,
                                    message="普通模板无法被模板引擎解析为有效字典",
                                    severity="error",
                                )
                            )
                        else:
                            try:
                                parsed_obj = json.loads(parsed_json)
                            except json.JSONDecodeError as err:
                                parsed_obj = None
                                plain_errors.append(
                                    _make_diagnostic(
                                        line=1,
                                        column=1,
                                        message=f"普通模板序列化失败：{err}",
                                        severity="error",
                                    )
                                )
                            if parsed_obj is not None and not isinstance(parsed_obj, dict):
                                plain_errors.append(
                                    _make_diagnostic(
                                        line=1,
                                        column=1,
                                        message="模板解析结果必须为字典类型",
                                        severity="error",
                                    )
                                )
                            elif isinstance(parsed_obj, dict):
                                seen_runtime_plain: set[Tuple[str, str]] = set()
                                all_rendered_empty = True
                                for media_kind, sample_label, context, _, _ in samples:
                                    rendered_sample: Dict[str, Any] = {}
                                    for field_key, field_val in parsed_obj.items():
                                        if not isinstance(field_val, str):
                                            rendered_sample[field_key] = field_val
                                            continue
                                        _, _, val_line, val_end_line = key_spans.get(
                                            field_key, (1, 1, 1, plain_line_count)
                                        )
                                        try:
                                            rendered_sample[field_key] = TemplateHelper.render_with_context(
                                                field_val, context
                                            )
                                        except Exception as err:
                                            err_msg = str(err).strip() or type(err).__name__
                                            sig = (str(field_key), _normalize_diag_key(err_msg))
                                            if sig not in seen_runtime_plain:
                                                seen_runtime_plain.add(sig)
                                                inner_line = getattr(err, "lineno", None) or _extract_line_from_message(
                                                    err_msg, 1
                                                )
                                                mapped_line = min(
                                                    val_line + max(0, int(inner_line) - 1), val_end_line
                                                )
                                                plain_errors.append(
                                                    _make_diagnostic(
                                                        line=mapped_line,
                                                        column=1,
                                                        message=(
                                                            f"字段 '{field_key}' 渲染异常（{sample_label}）：{err_msg}"
                                                        ),
                                                        severity="error",
                                                    )
                                                )
                                    plain_rendered_by_kind[media_kind] = rendered_sample
                                    if str(rendered_sample.get("title") or "").strip() or str(
                                        rendered_sample.get("text") or ""
                                    ).strip():
                                        all_rendered_empty = False

                                if not plain_errors and all_rendered_empty:
                                    warnings.append(
                                        _make_diagnostic(
                                            line=1,
                                            column=1,
                                            message="模板渲染后 title 与 text 均为空，发送通知时可能无内容",
                                            severity="warning",
                                            target="plain",
                                        )
                                    )

                    # 若普通模板内嵌了 telegram_rich_html 且未单独传入 rich_html，一并检查其 HTML 合法性
                    embedded_rich = plain_dict.get("telegram_rich_html")
                    if (
                        not str(rich_html or "").strip()
                        and isinstance(embedded_rich, str)
                        and embedded_rich.strip()
                        and not has_plain_safety_or_syntax_error
                    ):
                        _, _, val_line, val_end_line = key_spans.get(
                            "telegram_rich_html", (1, 1, 1, plain_line_count)
                        )
                        emb_errors, emb_warnings = _validate_rich_html_block(
                            embedded_rich,
                            label=f"{label_prefix}.telegram_rich_html",
                            target="plain",
                            samples=samples,
                            safety_validator=safety_validator,
                            base_line=val_line,
                            max_line=val_end_line,
                            rendered_out=rich_rendered_by_kind,
                        )
                        plain_errors.extend(emb_errors)
                        warnings.extend(emb_warnings)

    # 校验独立的 Telegram Rich Message HTML 模板（非空时）
    rich_raw = rich_html if isinstance(rich_html, str) else str(rich_html or "")
    if rich_raw.strip():
        r_errors, r_warnings = _validate_rich_html_block(
            rich_raw,
            label=f"{label_prefix}.telegram_rich_html",
            target="rich",
            samples=samples,
            safety_validator=safety_validator,
            base_line=1,
            max_line=max(1, rich_raw.count("\n") + 1),
            rendered_out=rich_rendered_by_kind,
        )
        rich_errors.extend(r_errors)
        warnings.extend(r_warnings)

    # 组装电影/剧集双样例实时可视化预览数据（复用已渲染结果，兼容 HTML 与自由 Markdown）
    _assemble_validation_previews(
        samples=samples,
        previews=previews,
        plain_rendered_by_kind=plain_rendered_by_kind,
        rich_rendered_by_kind=rich_rendered_by_kind,
    )

    return {
        "valid": not plain_errors and not rich_errors,
        "plain_errors": plain_errors,
        "rich_errors": rich_errors,
        "warnings": warnings,
        "previews": previews,
    }


_PREVIEW_MD_INLINE_RE = re.compile(
    r"(`[^`\n]+`|\*\*[^*\n]+\*\*|~~[^~\n]+~~|\[[^\]\n]+\]\(https?://[^)\s]+\))"
)


def _render_markdown_inline_preview_html(line: str) -> str:
    """将单行自由 Markdown 的行内语法安全转换为可供前端预览的 Rich HTML。"""
    parts: List[str] = []
    pos = 0
    for match in _PREVIEW_MD_INLINE_RE.finditer(line):
        if match.start() > pos:
            parts.append(html_utils.escape(line[pos:match.start()], quote=True))
        token = match.group(0)
        if token.startswith("`") and token.endswith("`"):
            parts.append(f"<code>{html_utils.escape(token[1:-1], quote=True)}</code>")
        elif token.startswith("**") and token.endswith("**"):
            parts.append(f"<b>{html_utils.escape(token[2:-2], quote=True)}</b>")
        elif token.startswith("~~") and token.endswith("~~"):
            parts.append(f"<s>{html_utils.escape(token[2:-2], quote=True)}</s>")
        elif token.startswith("["):
            link_match = re.fullmatch(r"\[([^\]\n]+)\]\((https?://[^)\s]+)\)", token)
            if link_match:
                label = html_utils.escape(link_match.group(1), quote=True)
                href = html_utils.escape(link_match.group(2), quote=True)
                parts.append(f'<a href="{href}">{label}</a>')
            else:
                parts.append(html_utils.escape(token, quote=True))
        else:
            parts.append(html_utils.escape(token, quote=True))
        pos = match.end()
    if pos < len(line):
        parts.append(html_utils.escape(line[pos:], quote=True))
    return "".join(parts)


def _render_markdown_preview_to_safe_html(markdown_text: str) -> str:
    """将 build_rich_message 返回的自由 Markdown 转换为安全可预览的 Rich HTML。"""
    raw = str(markdown_text or "").replace("\r\n", "\n").strip()
    if not raw:
        return ""
    blocks: List[str] = []
    lines = raw.split("\n")
    idx = 0
    total = len(lines)
    while idx < total:
        line = lines[idx]
        stripped = line.strip()
        if not stripped:
            idx += 1
            continue
        if stripped.startswith("```"):
            code_lines: List[str] = []
            idx += 1
            while idx < total and not lines[idx].strip().startswith("```"):
                code_lines.append(lines[idx])
                idx += 1
            if idx < total:
                idx += 1
            blocks.append(f"<pre><code>{html_utils.escape(chr(10).join(code_lines), quote=True)}</code></pre>")
            continue
        if re.fullmatch(r"[-*_]{3,}", stripped):
            blocks.append("<hr/>")
            idx += 1
            continue
        heading_match = re.match(r"^#{1,6}\s+(.+)$", stripped)
        if heading_match:
            blocks.append(f"<p><b>{_render_markdown_inline_preview_html(heading_match.group(1).strip())}</b></p>")
            idx += 1
            continue
        if re.match(r"^[-*+]\s+", stripped):
            items: List[str] = []
            while idx < total and re.match(r"^\s*[-*+]\s+", lines[idx]):
                item_text = re.sub(r"^\s*[-*+]\s+", "", lines[idx]).strip()
                items.append(f"<li>{_render_markdown_inline_preview_html(item_text)}</li>")
                idx += 1
            blocks.append(f"<ul>{''.join(items)}</ul>")
            continue
        if re.match(r"^\d+\.\s+", stripped):
            items = []
            while idx < total and re.match(r"^\s*\d+\.\s+", lines[idx]):
                item_text = re.sub(r"^\s*\d+\.\s+", "", lines[idx]).strip()
                items.append(f"<li>{_render_markdown_inline_preview_html(item_text)}</li>")
                idx += 1
            blocks.append(f"<ol>{''.join(items)}</ol>")
            continue
        if stripped.startswith(">"):
            quote_lines: List[str] = []
            while idx < total and lines[idx].strip().startswith(">"):
                quote_lines.append(_render_markdown_inline_preview_html(lines[idx].strip().lstrip(">").strip()))
                idx += 1
            blocks.append(f"<p>{'<br>'.join(quote_lines)}</p>")
            continue
        para_lines: List[str] = []
        while idx < total:
            cur = lines[idx].strip()
            if (
                not cur
                or cur.startswith(("```", ">"))
                or re.match(r"^#{1,6}\s+", cur)
                or re.match(r"^[-*+]\s+", cur)
                or re.match(r"^\d+\.\s+", cur)
                or re.fullmatch(r"[-*_]{3,}", cur)
            ):
                break
            para_lines.append(_render_markdown_inline_preview_html(cur))
            idx += 1
        if para_lines:
            blocks.append(f"<p>{'<br>'.join(para_lines)}</p>")
    return "\n".join(blocks)


def validate_rich_html_template_for_setting(
    template_type: str,
    rich_html: str,
    *,
    safety_validator: Optional[Callable[[str, str], None]] = None,
) -> List[Dict[str, Any]]:
    """
    校验系统配置保存入口中内嵌的 ``telegram_rich_html`` 合法性（零缓存读取双样例渲染 + 协议白名单），
    返回错误诊断列表。
    """
    rich_raw = rich_html if isinstance(rich_html, str) else str(rich_html or "")
    if not rich_raw.strip():
        return []
    label_prefix = f"通知模板 {template_type}" if template_type else "通知模板"
    samples = _build_validation_samples(
        template_type,
        randomize_image=False,
        cached_items=[],
    )
    errors, _ = _validate_rich_html_block(
        rich_raw,
        label=f"{label_prefix}.telegram_rich_html",
        target="rich",
        samples=samples,
        safety_validator=safety_validator,
        base_line=1,
        max_line=max(1, rich_raw.count("\n") + 1),
    )
    return errors


def _build_auto_rich_preview_html(
    *,
    plain_title: str,
    plain_text: str,
    parse_mode: Optional[str],
    rich_markdown: Optional[str],
    torrent_link: Optional[str],
) -> str:
    """根据普通模板渲染结果生成可视化 Rich 预览 HTML，兼容 html 与自由 markdown 两种返回。"""
    from app.modules.telegram.rich import build_rich_message

    if not plain_title and not plain_text and not rich_markdown:
        return ""
    auto_payload, _ = build_rich_message(
        title=plain_title,
        text=plain_text,
        parse_mode=parse_mode,
        rich_markdown=rich_markdown,
        torrent_link=torrent_link,
    )
    html_preview = str(auto_payload.get("html") or "").strip()
    if html_preview:
        return html_preview
    md_preview = str(auto_payload.get("markdown") or "").strip()
    if md_preview:
        return _render_markdown_preview_to_safe_html(md_preview)
    return ""


def _assemble_validation_previews(
    samples: Sequence[Tuple[str, str, Dict[str, Any], str, Optional[str]]],
    previews: Dict[str, Dict[str, Any]],
    plain_rendered_by_kind: Dict[str, Dict[str, Any]],
    rich_rendered_by_kind: Dict[str, str],
) -> None:
    """组装电影/剧集双样例实时可视化预览数据。"""
    for media_kind, _, _, default_img, torrent_link in samples:
        plain_sample = plain_rendered_by_kind.get(media_kind) or {}
        plain_title = str(plain_sample.get("title") or "").strip()
        plain_text = str(plain_sample.get("text") or "").strip()
        plain_rich_md = str(plain_sample.get("telegram_rich_markdown") or "").strip() or None
        sample_img = str(plain_sample.get("image") or "").strip() or default_img
        preview_rich = str(rich_rendered_by_kind.get(media_kind) or "").strip()
        if not preview_rich and (plain_title or plain_text or plain_rich_md):
            try:
                preview_rich = _build_auto_rich_preview_html(
                    plain_title=plain_title,
                    plain_text=plain_text,
                    parse_mode=str(plain_sample.get("parse_mode") or "").strip() or None,
                    rich_markdown=plain_rich_md,
                    torrent_link=torrent_link,
                )
            except Exception:
                preview_rich = ""
        previews[media_kind].update(
            {
                "image": sample_img,
                "plain_title": plain_title,
                "plain_text": plain_text,
                "rich_html": preview_rich,
            }
        )


def build_template_test_sample(
    template_type: str,
    media_kind: Literal["movie", "tv"] = "movie",
    *,
    randomize_image: bool = True,
    cached_items: Optional[Sequence[Dict[str, Any]]] = None,
) -> Tuple[Dict[str, Any], str, str]:
    """
    构造脱敏后的电影或剧集测试渲染入参，并从本地 TMDB 识别缓存获取海报/剧照 URL。

    返回 ``(render_kwargs, image_url, sample_label)``。
    """
    spec = _TV_SAMPLE_SPEC if media_kind == "tv" else _MOVIE_SAMPLE_SPEC
    mtype = MediaType.TV if media_kind == "tv" else MediaType.MOVIE
    backdrop_url, poster_url = _pick_tmdb_cached_images(
        media_kind,
        randomize=randomize_image,
        cached_items=cached_items,
    )
    image_url = backdrop_url or poster_url

    mediainfo = MediaInfo()
    mediainfo.type = mtype
    mediainfo.tmdb_id = spec["tmdb_id"]
    mediainfo.title = spec["title"]
    mediainfo.original_title = spec["original_title"]
    mediainfo.en_title = spec["en_title"]
    mediainfo.year = spec["year"]
    mediainfo.category = spec["category"]
    mediainfo.vote_average = spec["vote_average"]
    mediainfo.backdrop_path = backdrop_url or None
    mediainfo.poster_path = poster_url or None
    mediainfo.overview = spec["overview"]
    mediainfo.actors = list(spec["actors"])
    if media_kind == "tv":
        mediainfo.season = 1
        mediainfo.number_of_seasons = 1
        mediainfo.number_of_episodes = spec["file_count"]

    meta = MetaInfo(title=spec["torrent_title"], subtitle=spec["description"])
    if not meta.resource_team and spec.get("release_group"):
        meta.resource_team = spec["release_group"]
    if media_kind == "tv":
        meta.type = MediaType.TV
        meta.begin_season = 1
        meta.begin_episode = 1
        meta.end_episode = spec["file_count"]
    else:
        meta.type = MediaType.MOVIE

    now_dt = datetime.now()
    torrentinfo = TorrentInfo(
        site_name=spec["site_name"],
        title=spec["torrent_title"],
        description=spec["description"],
        page_url=spec["page_url"],
        size=spec["size_bytes"],
        seeders=spec["seeders"],
        downloadvolumefactor=spec["downloadvolumefactor"],
        uploadvolumefactor=spec["uploadvolumefactor"],
        hit_and_run=spec["hit_and_run"],
        labels=list(spec["labels"]),
        pubdate=now_dt.strftime("%Y-%m-%d %H:%M:%S"),
        freedate=(now_dt + timedelta(days=3)).strftime("%Y-%m-%d %H:%M:%S"),
    )

    transferinfo = TransferInfo(
        success=True,
        file_count=spec["file_count"],
        total_size=spec["size_bytes"],
        fail_list=[],
    )

    render_kwargs: Dict[str, Any] = {
        "meta": meta,
        "mediainfo": mediainfo,
        "torrentinfo": torrentinfo,
        "transferinfo": transferinfo,
        "username": "示例用户",
        "current_time": now_dt.strftime("%Y-%m-%d %H:%M:%S"),
    }
    if template_type == ContentType.SubscribeComplete.value:
        render_kwargs["msgstr"] = "订阅"
    if media_kind == "tv" and template_type == ContentType.DownloadAdded.value:
        render_kwargs["download_episodes"] = f"E01-E{spec['file_count']:02d}"

    sample_label = f"{spec['title']} ({spec['year']})"
    return render_kwargs, image_url, sample_label


def render_template_test_preview(
    template_type: str,
    plain_template: str,
    rich_html: Optional[str] = None,
    *,
    media_kind: Literal["movie", "tv"] = "movie",
    mode: Literal["plain", "rich"] = "rich",
    safety_validator: Optional[Callable[[str, str], None]] = None,
) -> Dict[str, Any]:
    """
    校验并使用脱敏后的电影/剧集上下文（含本地 TMDB 缓存随机海报）渲染测试模板草稿。
    """
    effective_rich = rich_html if mode == "rich" else ""
    # plain 模式下保留普通模板字典自身内嵌的 telegram_rich_html，供仅含 Rich 字段模板降级提取正文
    merged_template = merge_notification_template_parts(
        plain_template=plain_template,
        rich_html=effective_rich,
        safety_validator=safety_validator,
        label_prefix=f"通知模板 {template_type}",
        drop_embedded_rich_when_empty=(mode == "rich"),
    )
    render_kwargs, image_url, sample_label = build_template_test_sample(
        template_type=template_type,
        media_kind=media_kind,
        randomize_image=True,
    )
    rendered = TemplateHelper().render(template_content=merged_template, **render_kwargs)
    if not isinstance(rendered, dict):
        raise ValueError("模板渲染结果必须是包含 title/text 的字典")
    rendered_title = str(rendered.get("title") or "").strip()
    rendered_text = str(rendered.get("text") or "").strip()
    rendered_rich_html = str(rendered.get("telegram_rich_html") or "").strip() or None
    if mode == "plain" and (rendered_title or rendered_text):
        rendered_rich_html = None
    return {
        "title": rendered_title,
        "text": rendered_text,
        "image": str(rendered.get("image") or image_url).strip() or image_url,
        "link": str(rendered.get("link") or "").strip() or None,
        "torrent_link": render_kwargs["torrentinfo"].page_url,
        "parse_mode": str(rendered.get("parse_mode") or "").strip() or None,
        "telegram_rich_html": rendered_rich_html,
        "telegram_rich_markdown": str(rendered.get("telegram_rich_markdown") or "").strip() or None,
        "sample_label": sample_label,
    }


def select_enabled_test_channels(
    raw_notifications: Sequence[Any],
    template_type: str,
    *,
    mode: Literal["plain", "rich"] = "rich",
) -> list[NotificationConf]:
    """
    从已保存的通知渠道中挑选用于模板测试的目标渠道。

    - Rich Message 模式优先选择启用中的 Telegram 渠道；
    - 优先匹配已勾选当前场景（Download/Organize/Subscribe）的渠道，若均未显式勾选则回退全部已启用渠道。
    """
    enabled: list[NotificationConf] = []
    for raw in raw_notifications or []:
        try:
            conf = raw if isinstance(raw, NotificationConf) else NotificationConf.model_validate(raw)
        except Exception:
            continue
        if conf.enabled:
            enabled.append(conf)
    if not enabled:
        return []

    if mode == "rich":
        tg_channels = [item for item in enabled if item.type == "telegram"]
        if tg_channels:
            enabled = tg_channels

    target_mtype = _TEMPLATE_TO_NOTIFICATION_TYPE.get(template_type)
    if target_mtype:
        matched = [
            item
            for item in enabled
            if not item.switchs or target_mtype in item.switchs
        ]
        if matched:
            return matched
    return enabled


def _classify_telegram_http_exception(err: Exception) -> str:
    """将 Telegram HTTP/JSON 异常映射为稳定错误码，防止模板测试抛出未捕获 500。"""
    import requests

    if isinstance(err, requests.exceptions.Timeout):
        return "NETWORK_TIMEOUT"
    if isinstance(err, requests.exceptions.ProxyError):
        return "PROXY_ERROR"
    if isinstance(err, requests.exceptions.ConnectionError):
        return "CHANNEL_NOT_READY"
    return "BAD_RESPONSE"


def _parse_telegram_json_body(resp: Any) -> Dict[str, Any]:
    """安全解析 Telegram HTTP 响应 JSON，容忍反代 502/403 HTML 非 JSON 响应。"""
    if not getattr(resp, "content", None):
        return {}
    try:
        parsed = resp.json()
        return parsed if isinstance(parsed, dict) else {}
    except ValueError:
        return {}


def _is_rich_http_unsupported(status_code: int, description: str) -> bool:
    """判断 Telegram HTTP 响应是否为服务端/网关不支持 sendRichMessage，应向下兼容回退经典消息。"""
    if status_code in {404, 501}:
        return True
    lowered = str(description or "").lower()
    if any(
        token in lowered
        for token in ("method not found", "unknown method", "not implemented", "bot_rich_messages")
    ):
        return True
    if any(token in lowered for token in ("rich_message", "sendrichmessage", "rich message")):
        return any(
            reason in lowered
            for reason in ("not supported", "unsupported", "not allowed", "disabled", "premium")
        )
    return False


def _is_telegram_photo_403_retryable(status_code: int, description: str) -> bool:
    """
    判断 HTTP 403 是否属于群聊/频道无发图权限（允许先去图重试纯 Rich/文本），
    而非 Token 鉴权失败、Bot 被拉黑/踢出或全量禁聊。
    """
    if status_code != 403:
        return False
    lowered = str(description or "").strip().lower()
    if not lowered:
        return False
    fatal_tokens = (
        "unauthorized",
        "bot was blocked",
        "bot was kicked",
        "user is deactivated",
        "bot can't initiate conversation",
        "bot can't send messages to bots",
        "group chat was deactivated",
        "chat_write_forbidden",
        "not enough rights to send text",
        "have no rights to send a message",
    )
    if any(token in lowered for token in fatal_tokens):
        return False
    photo_perm_tokens = (
        "photo",
        "media",
        "not enough rights",
        "chat_send_photos_forbidden",
        "chat_send_media_forbidden",
    )
    return any(token in lowered for token in photo_perm_tokens)


def send_template_test_to_telegram(
    conf: NotificationConf,
    rendered: Dict[str, Any],
    *,
    mode: Literal["plain", "rich"] = "rich",
    validate_endpoints: Optional[Callable[[NotificationConf], None]] = None,
) -> Tuple[bool, Optional[str]]:
    """
    使用 Telegram 官方 API 将模板测试结果发至目标会话。

    - ``mode="rich"``：优先走 ``sendRichMessage``（超 32,768 字符自动按 ``split_rich_message_payload`` 逐段发送）；
      带图被拒（含 403 无发图权限）时先去图重试纯 Rich Message；服务端不支持 ``sendRichMessage``（404/501/旧网关）时
      自动向下兼容回退到经典 ``sendPhoto``/``sendMessage`` 并返回 ``(True, "FALLBACK_PLAIN")``；
    - ``mode="plain"``：按传统消息走 ``sendPhoto`` / ``sendMessage``（先统一 ``_prepare_text``、
      超长 MarkdownV2 复用 ``Telegram._build_long_markdown_segments``、带图失败含 403 无图权限自动降级无图文本），
      真实预览普通模板关闭 Rich 后的表现。
    """
    import requests
    from app.helper.image import ImageHelper
    from app.modules.telegram.rich import (
        build_rich_message,
        detect_image_meta,
        split_rich_message_payload,
        strip_rich_message_media,
    )
    from app.modules.telegram.telegram import Telegram

    if validate_endpoints:
        validate_endpoints(conf)

    api_url = (conf.config.get("API_URL") or "https://api.telegram.org").rstrip("/")
    token = conf.config.get("TELEGRAM_TOKEN")
    chat_id = conf.config.get("TELEGRAM_CHAT_ID")
    if not token or not chat_id:
        return False, "INVALID_CONFIG"
    proxies = None if conf.config.get("API_URL") else settings.PROXY

    image_bytes: Optional[bytes] = None
    image_url = rendered.get("image")
    if image_url:
        try:
            image_bytes = ImageHelper().fetch_image(image_url)
        except Exception as err:
            logger.debug(f"模板测试封面图抓取失败，将降级无图发送：{err}")

    title = rendered.get("title") or ""
    text = rendered.get("text") or ""
    parse_mode = rendered.get("parse_mode")

    def _send_legacy_plain() -> Tuple[bool, Optional[str]]:
        # 普通模式与向下兼容降级均与正式 Telegram.send_msg 完全对齐
        effective_text = text
        effective_parse_mode = parse_mode
        if not title and not effective_text:
            if rendered.get("telegram_rich_html"):
                effective_text = str(rendered["telegram_rich_html"])
                effective_parse_mode = "HTML"
            elif rendered.get("telegram_rich_markdown"):
                effective_text = str(rendered["telegram_rich_markdown"])
        norm_mode = Telegram._normalize_parse_mode(effective_parse_mode)
        bold_title = Telegram._format_title(title, norm_mode)
        if bold_title and effective_text:
            raw_caption = f"{bold_title}\n{effective_text}"
        else:
            raw_caption = bold_title or effective_text or "-"
        prepared_caption = Telegram._prepare_text(raw_caption, norm_mode) or "-"

        def _post_plain_text(chunk: str) -> Tuple[bool, Optional[str]]:
            try:
                resp = requests.post(
                    f"{api_url}/bot{token}/sendMessage",
                    json={
                        "chat_id": chat_id,
                        "text": chunk,
                        "parse_mode": norm_mode,
                    },
                    proxies=proxies,
                    timeout=25,
                    verify=True,
                    allow_redirects=False,
                )
            except (requests.RequestException, ValueError) as err:
                logger.warning(f"发送 Telegram 模板文本测试失败：{type(err).__name__}")
                return False, _classify_telegram_http_exception(err)
            body = _parse_telegram_json_body(resp)
            if resp.ok and body.get("ok") is True:
                return True, None
            description = str(body.get("description") or "").strip()
            if resp.status_code in {401, 403}:
                return False, "AUTH_FAILED"
            if resp.status_code == 429:
                return False, "RATE_LIMITED"
            if description:
                return False, f"Telegram 发送失败：{description}"
            return False, "BAD_RESPONSE"

        def _post_plain_photo_or_fallback(
            chunk: str,
            *,
            photo_bytes: Optional[bytes] = None,
        ) -> Tuple[bool, Optional[str]]:
            active_bytes = photo_bytes if photo_bytes is not None else image_bytes
            assert active_bytes is not None
            filename, mime = detect_image_meta(active_bytes)
            try:
                resp = requests.post(
                    f"{api_url}/bot{token}/sendPhoto",
                    data={
                        "chat_id": str(chat_id),
                        "caption": chunk,
                        "parse_mode": norm_mode,
                    },
                    files={"photo": (filename, active_bytes, mime)},
                    proxies=proxies,
                    timeout=25,
                    verify=True,
                    allow_redirects=False,
                )
            except (requests.RequestException, ValueError) as err:
                logger.warning(f"发送 Telegram 模板图片测试失败，降级文本重发：{type(err).__name__}")
                return _post_plain_text(chunk)

            body = _parse_telegram_json_body(resp)
            if resp.ok and body.get("ok") is True:
                return True, None
            description = str(body.get("description") or "").strip()
            if resp.status_code == 401 or (
                resp.status_code == 403
                and not _is_telegram_photo_403_retryable(resp.status_code, description)
            ):
                return False, "AUTH_FAILED"
            if resp.status_code == 429:
                return False, "RATE_LIMITED"
            logger.warning(f"Telegram 模板图片发送被拒（HTTP {resp.status_code}），降级无图重发")
            return _post_plain_text(chunk)

        def _post_plain_document_or_fallback(
            chunk: str,
            file_data: bytes,
            file_name: str,
        ) -> Tuple[bool, Optional[str]]:
            try:
                resp = requests.post(
                    f"{api_url}/bot{token}/sendDocument",
                    data={
                        "chat_id": str(chat_id),
                        "caption": chunk,
                        "parse_mode": norm_mode,
                    },
                    files={"document": (file_name or "message.txt", file_data, "text/plain")},
                    proxies=proxies,
                    timeout=25,
                    verify=True,
                    allow_redirects=False,
                )
            except (requests.RequestException, ValueError) as err:
                logger.warning(f"发送 Telegram 模板附件测试失败，降级文本重发：{type(err).__name__}")
                return _post_plain_text(chunk or "-")

            body = _parse_telegram_json_body(resp)
            if resp.ok and body.get("ok") is True:
                return True, None
            description = str(body.get("description") or "").strip()
            if resp.status_code == 401 or (
                resp.status_code == 403
                and not _is_telegram_photo_403_retryable(resp.status_code, description)
            ):
                return False, "AUTH_FAILED"
            if resp.status_code == 429:
                return False, "RATE_LIMITED"
            return _post_plain_text(chunk or "-")

        caption_limit = 1024 if image_bytes else 4096
        if len(prepared_caption) <= caption_limit:
            if image_bytes:
                return _post_plain_photo_or_fallback(prepared_caption)
            return _post_plain_text(prepared_caption)

        if Telegram._is_html_parse_mode(norm_mode):
            chunks = Telegram._split_html_text(
                prepared_caption,
                limit=4096,
                first_limit=1024 if image_bytes else None,
            )
            for idx, chunk in enumerate(chunks or [prepared_caption]):
                if idx == 0 and image_bytes and len(chunk) <= 1024:
                    ok, reason = _post_plain_photo_or_fallback(chunk)
                else:
                    ok, reason = _post_plain_text(chunk)
                if not ok:
                    return False, reason
            return True, None

        # 超长 MarkdownV2 复用正式链路 _build_long_markdown_segments（基于 telegramify 安全拆块与转义）
        try:
            md_segments = Telegram._build_long_markdown_segments(
                raw_caption,
                has_image=bool(image_bytes),
            )
        except Exception as err:
            logger.warning(f"Telegram 模板长 MarkdownV2 分段异常，降级基础切分：{err}")
            md_segments = []

        if md_segments:
            for kind, item, rendered_chunk in md_segments:
                if kind == "photo":
                    seg_bytes = getattr(item, "file_data", None)
                    photo_payload = (
                        bytes(seg_bytes)
                        if isinstance(seg_bytes, (bytes, bytearray))
                        else image_bytes
                    )
                    if photo_payload and len(rendered_chunk) <= 1024:
                        ok, reason = _post_plain_photo_or_fallback(
                            rendered_chunk,
                            photo_bytes=photo_payload,
                        )
                    else:
                        ok, reason = _post_plain_text(rendered_chunk)
                elif kind == "file" and isinstance(getattr(item, "file_data", None), (bytes, bytearray)):
                    ok, reason = _post_plain_document_or_fallback(
                        rendered_chunk,
                        bytes(item.file_data),
                        str(getattr(item, "file_name", "") or "message.txt"),
                    )
                else:
                    ok, reason = _post_plain_text(rendered_chunk)
                if not ok:
                    return False, reason
            return True, None

        if image_bytes:
            first_parts = Telegram._split_markdownv2_text(prepared_caption, 1024)
            chunks = [first_parts[0]]
            if len(first_parts) > 1:
                chunks.extend(Telegram._split_markdownv2_text("\n".join(first_parts[1:]), 4096))
        else:
            chunks = Telegram._split_markdownv2_text(prepared_caption, 4096)

        for idx, chunk in enumerate(chunks or [prepared_caption]):
            if idx == 0 and image_bytes and len(chunk) <= 1024:
                ok, reason = _post_plain_photo_or_fallback(chunk)
            else:
                ok, reason = _post_plain_text(chunk)
            if not ok:
                return False, reason
        return True, None

    if mode == "rich":
        rich_payload, rich_files = build_rich_message(
            title=title,
            text=text,
            image_bytes=image_bytes,
            parse_mode=parse_mode,
            rich_html=rendered.get("telegram_rich_html"),
            rich_markdown=rendered.get("telegram_rich_markdown"),
            torrent_link=rendered.get("torrent_link"),
        )
        segments = split_rich_message_payload(rich_payload, rich_files)
        endpoint = f"{api_url}/bot{token}/sendRichMessage"

        def _post_rich(payload_obj: Dict[str, Any], files_obj: Optional[Dict[str, Any]]) -> Tuple[Any, Dict[str, Any]]:
            if files_obj:
                resp_obj = requests.post(
                    endpoint,
                    data={
                        "chat_id": str(chat_id),
                        "rich_message": json.dumps(payload_obj, ensure_ascii=False),
                    },
                    files=files_obj,
                    proxies=proxies,
                    timeout=25,
                    verify=True,
                    allow_redirects=False,
                )
            else:
                resp_obj = requests.post(
                    endpoint,
                    json={
                        "chat_id": chat_id,
                        "rich_message": payload_obj,
                    },
                    proxies=proxies,
                    timeout=25,
                    verify=True,
                    allow_redirects=False,
                )
            return resp_obj, _parse_telegram_json_body(resp_obj)

        for seg_idx, (seg_payload, seg_files) in enumerate(segments):
            try:
                resp, body = _post_rich(seg_payload, seg_files)
            except (requests.RequestException, ValueError) as err:
                logger.warning(f"发送 Telegram Rich 模板测试失败：{type(err).__name__}")
                return False, _classify_telegram_http_exception(err)

            if resp.ok and body.get("ok") is True:
                continue
            description = str(body.get("description") or "").strip()
            has_media = bool(seg_files or seg_payload.get("media"))
            if resp.status_code == 401 or (
                resp.status_code == 403
                and not (has_media and _is_telegram_photo_403_retryable(resp.status_code, description))
            ):
                return False, "AUTH_FAILED"
            if resp.status_code == 429:
                return False, "RATE_LIMITED"

            # 1) 首段遇服务端/旧网关不支持 sendRichMessage 时，自动向下兼容回退经典发送
            if seg_idx == 0 and _is_rich_http_unsupported(resp.status_code, description):
                logger.warning(
                    f"Telegram 服务端不支持 sendRichMessage（HTTP {resp.status_code}），模板测试自动降级为经典格式"
                )
                ok_fallback, fallback_err = _send_legacy_plain()
                return (True, "FALLBACK_PLAIN") if ok_fallback else (False, fallback_err)

            # 2) 若携带封面图被拒（含 403 无图权限或 400 图片格式限制），先移除图片用纯 Rich Message 重试一次
            if has_media:
                try:
                    text_only_payload = strip_rich_message_media(seg_payload)
                    retry_resp, retry_body = _post_rich(text_only_payload, None)
                    if retry_resp.ok and retry_body.get("ok") is True:
                        continue
                    retry_desc = str(retry_body.get("description") or "").strip()
                    if retry_resp.status_code in {401, 403}:
                        return False, "AUTH_FAILED"
                    if retry_resp.status_code == 429:
                        return False, "RATE_LIMITED"
                    if seg_idx == 0 and _is_rich_http_unsupported(retry_resp.status_code, retry_desc):
                        ok_fallback, fallback_err = _send_legacy_plain()
                        return (True, "FALLBACK_PLAIN") if ok_fallback else (False, fallback_err)
                    if retry_desc:
                        description = retry_desc
                except (requests.RequestException, ValueError) as err:
                    logger.warning(f"移除图片重试 Telegram Rich 模板测试失败：{type(err).__name__}")

            if description:
                return False, f"Telegram 拒绝了 Rich HTML：{description}"
            return False, "BAD_RESPONSE"

        return True, None

    return _send_legacy_plain()


def get_repaired_notification_templates(raw_templates: Any) -> Tuple[Dict[str, str], bool]:
    """统一读取并按需修复历史通知模板字典。"""
    if not isinstance(raw_templates, dict):
        return {}, False
    repaired, changed = MessageTemplateHelper.repair_legacy_templates(raw_templates)
    return dict(repaired), changed

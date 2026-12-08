"""
Telegram 官方 Rich Message（Bot API 10.1+）渲染与按钮序列化引擎。

职责：
1. 将通用通知、键值元数据、Markdown 表格、媒体/种子列表及显式 HTML 文本转换为符合
   Telegram Bot API 10.1+ 规范的 ``InputRichMessage`` 载荷（支持 ``html`` / ``markdown``
   及 ``InputRichMessageMedia`` ``attach://`` 附件绑定）；
2. 将按钮描述规范化为支持 Bot API 9.4+/10.x 语义化 ``style``（primary/success/danger）、
   ``copy_text``、``icon_custom_emoji_id`` 与 ``disabled`` 的 ``InlineKeyboardMarkup``，
   同时提供面向旧版自建 Bot API 的安全剥离降级能力。
"""

from __future__ import annotations

import html as html_utils
import re
from typing import Any, Dict, List, Optional, Sequence, Tuple
from urllib.parse import urlparse

from app.core.context import Context, MediaInfo
from app.core.metainfo import MetaInfo
from app.utils.string import StringUtils

# Telegram 官方 Rich Message 单条硬上限为 32,768 UTF-8 字符，预留余量避免边界截断
RICH_MESSAGE_MAX_CHARS = 32768
RICH_MESSAGE_SAFE_CHARS = 30000

# Bot API 9.4+ InlineKeyboardButton 支持的语义样式枚举
VALID_INLINE_BUTTON_STYLES = frozenset({"primary", "success", "danger"})
# RichMessageButton 额外支持 "link"（仅限 callback_data 按钮）
VALID_RICH_BUTTON_STYLES = frozenset({"primary", "success", "danger", "link"})

# 长文本属性值自动收入 <details> 的长度阈值（仅用于非种子/非描述/非简介的普通长备注）
_LONG_VALUE_COLLAPSE_THRESHOLD = 120
_PATH_FIELD_COLLAPSE_THRESHOLD = 36
# 剧情/简介类可读摘要默认以引用块直接展开，仅超长时折叠
_QUOTE_SUMMARY_MAX_CHARS = 360
# 资源描述/副标题默认直接展开，仅极端超长时兜底折叠
_SUBTITLE_EXPAND_MAX_CHARS = 800
# 4 列双对紧凑网格表的短字段显示宽度上限（ASCII 计 1，宽字符计 2）
_GRID_SHORT_KEY_MAX_WIDTH = 10
_GRID_SHORT_VAL_MAX_WIDTH = 14

# 常见字段语义提示（用于自动提升通知卡片的视觉层次）
_SUBTITLE_KEY_HINTS = (
    "描述",
    "副标题",
    "description",
    "subtitle",
)
_QUOTE_KEY_HINTS = (
    "简介",
    "剧情",
    "overview",
)
# 始终默认展开并以等宽引用块呈现的种子/文件名字段（支持一键点击复制）
_EXPANDED_CODE_EXACT_KEYS = frozenset({"名称", "name"})
_EXPANDED_CODE_KEY_HINTS = (
    "种子",
    "文件名",
    "torrent",
    "filename",
)
# 仅错误/堆栈/冗长路径等诊断附录自动折叠进 <details>
_ALWAYS_COLLAPSE_ERROR_HINTS = (
    "错误",
    "失败",
    "异常",
    "原因",
    "堆栈",
    "error",
    "traceback",
    "exception",
)
_PATH_COLLAPSE_HINTS = (
    "路径",
    "目录",
    "path",
)
_TAG_KEY_HINTS = (
    "标签",
    "tags",
    "tag",
)
_HR_KEY_HINTS = (
    "hit&run",
    "hit & run",
    "h&r",
)
_CODE_KEY_HINTS = (
    "集数",
    "季集",
    "季",
    "小组",
    "字幕组",
    "制作组",
    "质量",
    "分辨率",
    "编码",
    "版本",
    "规格",
    "域名",
    "id",
    "hash",
    "ip",
    "端口",
)
_BOLD_KEY_HINTS = (
    "站点",
    "大小",
    "体积",
    "评分",
    "状态",
    "进度",
    "做种",
    "促销",
    "速度",
    "下载",
    "上传",
    "剩余",
    "文件",
    "类型",
    "类别",
    "来自用户",
)
_FOOTER_KEY_HINTS = ("时间", "日期", "更新时间", "time", "date")
# 留在表格中展示的时间字段（不下沉到 <footer>）
_TABLE_TIME_KEY_HINTS = ("发布时间", "免费时间")

# 单行通知标题尾部状态词自动提升为眉标（保留纯净片名作无衬线粗体主标题）
_TITLE_STATUS_SUFFIX_RULES: Tuple[Tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"^(?P<main>.+?)\s+(?P<status>开始下载)$"), "📥"),
    (re.compile(r"^(?P<main>.+?)\s+(?P<status>已入库)$"), "🎬"),
    (re.compile(r"^(?P<main>.+?)\s+(?P<status>已添加订阅)$"), "📌"),
    (re.compile(r"^(?P<main>.+?)\s+(?P<status>已完成[^\s]{1,10})$"), "✅"),
    (re.compile(r"^(?P<main>.+?)\s+(?P<status>(?:下载|整理|处理|入库|订阅)失败)$"), "⚠️"),
)

# 键值行匹配：兼容前置 Emoji（如 "📺 集数： S04 E18"、"站点：示例站点"、"Hit&Run：否"）
_KV_LINE_PATTERN = re.compile(
    r"^(?P<key>[^\n:：]{1,24}?)\s*[:：]\s*(?P<val>.*)$"
)
# Markdown 表格分隔行（| --- | :---: | ---: |）
_MD_TABLE_SEP_PATTERN = re.compile(
    r"^\s*\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)+\|?\s*$"
)
# 页脚统计行（如 "第 1/13 页，共 74 个订阅" / "第 1 / 13 页 · 共 74 个订阅"）
_PAGER_FOOTER_PATTERN = re.compile(r"^第\s*\d+\s*/\s*\d+\s*页")
# 明显 Markdown 语法特征（用于判断自由长文是否走 Rich Markdown 模式）
_MARKDOWN_FEATURE_PATTERN = re.compile(
    r"(?:^|\n)\s*(?:#{1,6}\s+|```|>\s+|[-*+]\s+|\d+\.\s+)"
    r"|\*\*[^*\n]+\*\*"
    r"|\[[^\]\n]+\]\(https?://[^)\s]+\)",
    re.MULTILINE,
)
# 行内 Markdown 片段解析（用于单段混合文本转换为 Rich HTML）
_INLINE_MD_TOKEN_PATTERN = re.compile(
    r"(`[^`\n]+`|\*\*[^*\n]+\*\*|~~[^~\n]+~~|\[[^\]\n]+\]\(https?://[^)\s]+\))"
)
# 常见 HTML 块级/行内特征判断
_HTML_BLOCK_TAG_PATTERN = re.compile(
    r"<\s*(?:h[1-6]|p|table|tr|td|th|ul|ol|li|blockquote|details|pre|footer|hr|figure|img|aside|tg-)\b",
    re.IGNORECASE,
)


def detect_image_meta(image_bytes: bytes) -> Tuple[str, str]:
    """根据图片文件头魔数推断上传文件名与 MIME 类型。"""
    if image_bytes.startswith(b"\x89PNG\r\n\x1a\n"):
        return "cover.png", "image/png"
    if image_bytes.startswith((b"GIF87a", b"GIF89a")):
        return "cover.gif", "image/gif"
    if len(image_bytes) >= 12 and image_bytes[:4] == b"RIFF" and image_bytes[8:12] == b"WEBP":
        return "cover.webp", "image/webp"
    return "cover.jpg", "image/jpeg"


def escape_rich_html(text: Any) -> str:
    """转义 Telegram Rich HTML 文本内容，兼容官方允许实体集。"""
    return html_utils.escape(str(text if text is not None else ""), quote=True)


def _normalize_inline_spaces(value: str) -> str:
    """折叠多余连续空白，保留单空格可读性。"""
    return re.sub(r"[ \t]{2,}", " ", value.strip())


def _is_safe_http_url(url: Optional[str]) -> bool:
    """判断链接是否为合法的 http/https 地址。"""
    if not url:
        return False
    try:
        parsed = urlparse(str(url).strip())
        return parsed.scheme in {"http", "https"} and bool(parsed.netloc)
    except ValueError:
        return False


def _is_safe_button_url(url: Optional[str]) -> bool:
    """判断按钮链接是否为 Telegram 允许的 http/https/tg:// 地址。"""
    if not url:
        return False
    raw = str(url).strip()
    if _is_safe_http_url(raw):
        return True
    try:
        parsed = urlparse(raw)
        return parsed.scheme == "tg" and bool(parsed.netloc or parsed.path)
    except ValueError:
        return False


def _inline_markdown_to_rich_html(text: str) -> str:
    """将常见行内 Markdown（代码、粗体、删除线、链接）安全转为 Rich HTML。"""
    if not text:
        return ""
    parts: List[str] = []
    last = 0
    for match in _INLINE_MD_TOKEN_PATTERN.finditer(text):
        if match.start() > last:
            parts.append(escape_rich_html(text[last:match.start()]))
        token = match.group(0)
        if token.startswith("`") and token.endswith("`"):
            parts.append(f"<code>{escape_rich_html(token[1:-1])}</code>")
        elif token.startswith("**") and token.endswith("**"):
            parts.append(f"<b>{escape_rich_html(token[2:-2])}</b>")
        elif token.startswith("~~") and token.endswith("~~"):
            parts.append(f"<s>{escape_rich_html(token[2:-2])}</s>")
        elif token.startswith("["):
            link_match = re.match(r"^\[([^\]]+)\]\((https?://[^)\s]+)\)$", token)
            if link_match:
                label, href = link_match.group(1), link_match.group(2)
                parts.append(
                    f'<a href="{escape_rich_html(href)}">{escape_rich_html(label)}</a>'
                )
            else:
                parts.append(escape_rich_html(token))
        else:
            parts.append(escape_rich_html(token))
        last = match.end()
    if last < len(text):
        parts.append(escape_rich_html(text[last:]))
    return "".join(parts)


def _render_kv_card_title_html(title: Optional[str]) -> str:
    """
    将结构化通知卡片标题渲染为无衬线加粗 <p> 标题块，
    避免 Telegram macOS/iOS 将 <h1>-<h6> 渲染为大号衬线宋体。
    """
    if not title:
        return ""
    lines = [line.strip() for line in str(title).splitlines() if line.strip()]
    if not lines:
        return ""
    if len(lines) == 1:
        single = lines[0]
        for pattern, icon in _TITLE_STATUS_SUFFIX_RULES:
            match = pattern.match(single)
            if match:
                main_title = match.group("main").strip()
                status_text = match.group("status").strip()
                if len(main_title) >= 2:
                    return (
                        f"<p><b>{icon} {escape_rich_html(main_title)}</b>"
                        f" · {escape_rich_html(status_text)}</p>"
                    )
        return f"<p><b>{escape_rich_html(single)}</b></p>"
    header_lines = [f"<b>{escape_rich_html(lines[0])}</b>", f"<b>{escape_rich_html(lines[1])}</b>"]
    for extra in lines[2:]:
        header_lines.append(_inline_markdown_to_rich_html(extra))
    return f"<p>{'<br>'.join(header_lines)}</p>"


def render_title_html(title: Optional[str]) -> str:
    """将通用面板与列表标题渲染为无衬线加粗 <p> 标题块，避免客户端将 <h1>-<h6> 渲染为大号宋体。"""
    if not title:
        return ""
    lines = [line.strip() for line in str(title).splitlines() if line.strip()]
    if not lines:
        return ""
    if len(lines) == 1:
        return f"<p><b>{escape_rich_html(lines[0])}</b></p>"
    header_lines = [
        f"<b>{escape_rich_html(lines[0])}</b>",
        f"<b>{escape_rich_html(lines[1])}</b>",
    ]
    for extra in lines[2:]:
        header_lines.append(_inline_markdown_to_rich_html(extra))
    return f"<p>{'<br>'.join(header_lines)}</p>"


def _display_width(text: str) -> int:
    """估算字符串在终端/移动端的等宽视觉宽度（东亚宽字符与 Emoji 计 2，ASCII 计 1）。"""
    width = 0
    for ch in text:
        width += 2 if ord(ch) > 0x7F else 1
    return width


def _strip_key_prefix(raw_key: str) -> str:
    """去除键名前置符号与空白，便于语义分类。"""
    cleaned = re.sub(r"^[^\w\u4e00-\u9fff]+", "", raw_key.strip())
    return cleaned.strip().lower()


def _is_valid_kv_key(raw_key: str) -> bool:
    """校验键值行左值是否像真实字段标签，排除 URL、时间与长句子。"""
    key = raw_key.strip()
    if not key or len(key) > 22:
        return False
    lowered = key.lower()
    if lowered in {"http", "https", "ftp", "tg", "mailto"}:
        return False
    # 排除纯数字或时间前缀（如 "12:30"、"1. xxx"）
    if re.fullmatch(r"[\d\s.\-+]+", key):
        return False
    # 排除包含句号/分号/感叹号/问号/竖线的非标签文本
    if re.search(r"[。！？!?；;|`\[\]()（）]", key):
        return False
    # 至少包含一个中文字母或英文字母
    return bool(re.search(r"[A-Za-z\u4e00-\u9fff]", key))


def _is_tag_kv(raw_key: str) -> bool:
    """判断属性行是否为标签列表字段（渲染为连续行内代码胶囊）。"""
    norm_key = _strip_key_prefix(raw_key)
    return any(norm_key == hint or norm_key.endswith(hint) for hint in _TAG_KEY_HINTS)


def _format_tag_pills_html(value: str) -> str:
    """将空格/分隔符串联的标签串格式化为一组连续的 <code> 胶囊芯片。"""
    clean_val = _normalize_inline_spaces(value)
    if not clean_val:
        return "-"
    tokens = [tok.strip() for tok in re.split(r"[\s,，、|/]+", clean_val) if tok.strip()]
    if 1 <= len(tokens) <= 12 and all(len(tok) <= 24 for tok in tokens):
        return " ".join(f"<code>{escape_rich_html(tok)}</code>" for tok in tokens)
    return f"<code>{escape_rich_html(clean_val)}</code>"


def _format_kv_value_html(raw_key: str, value: str) -> str:
    """按字段语义格式化属性表单元格值（仅允许行内标签）。"""
    clean_val = _normalize_inline_spaces(value)
    if not clean_val:
        return "-"
    norm_key = _strip_key_prefix(raw_key)
    if _is_tag_kv(raw_key):
        return _format_tag_pills_html(clean_val)
    if any(hint in norm_key for hint in _HR_KEY_HINTS) or norm_key == "hr":
        lowered = clean_val.lower()
        if lowered in {"是", "yes", "true", "1", "开启", "有"}:
            return f"<b>⚠️ {escape_rich_html(clean_val)}</b>"
        return escape_rich_html(clean_val)
    escaped = escape_rich_html(clean_val)
    if any(hint in norm_key for hint in _CODE_KEY_HINTS) and len(clean_val) <= 44:
        return f"<code>{escaped}</code>"
    if any(hint in norm_key for hint in _BOLD_KEY_HINTS) and len(clean_val) <= 32:
        return f"<b>{escaped}</b>"
    return _inline_markdown_to_rich_html(clean_val)


def _is_subtitle_kv(raw_key: str, value: str) -> bool:
    """判断属性行是否为默认直接展开的「描述/副标题」导语字段。"""
    stripped = value.strip()
    if not stripped:
        return False
    norm_key = _strip_key_prefix(raw_key)
    return any(hint in norm_key for hint in _SUBTITLE_KEY_HINTS) and len(stripped) <= _SUBTITLE_EXPAND_MAX_CHARS


def _is_expanded_code_kv(raw_key: str, value: str) -> bool:
    """判断属性行是否为默认展开且支持一键点击复制的「种子/名称/文件名」卡片字段。"""
    stripped = value.strip()
    if not stripped:
        return False
    norm_key = _strip_key_prefix(raw_key)
    if any(hint in norm_key for hint in _EXPANDED_CODE_KEY_HINTS):
        return True
    if norm_key in _EXPANDED_CODE_EXACT_KEYS and (len(stripped) >= 20 or "\n" in stripped):
        return True
    return False


def _is_quote_kv(raw_key: str, value: str) -> bool:
    """判断属性行是否为适合直接引用块展示的简介/剧情摘要（仅超长时折叠）。"""
    stripped = value.strip()
    if not stripped:
        return False
    norm_key = _strip_key_prefix(raw_key)
    return any(hint in norm_key for hint in _QUOTE_KEY_HINTS) and len(stripped) <= _QUOTE_SUMMARY_MAX_CHARS


def _should_collapse_kv(raw_key: str, value: str) -> bool:
    """判断属性值是否适合收入可折叠 <details> 详情块（仅报错/冗长路径/超长正文折叠）。"""
    stripped = value.strip()
    if not stripped:
        return False
    norm_key = _strip_key_prefix(raw_key)
    if any(hint in norm_key for hint in _QUOTE_KEY_HINTS):
        return len(stripped) > _QUOTE_SUMMARY_MAX_CHARS
    if any(hint in norm_key for hint in _SUBTITLE_KEY_HINTS):
        return len(stripped) > _SUBTITLE_EXPAND_MAX_CHARS
    if any(hint in norm_key for hint in _ALWAYS_COLLAPSE_ERROR_HINTS):
        return True
    if any(hint in norm_key for hint in _PATH_COLLAPSE_HINTS):
        return len(stripped) >= _PATH_FIELD_COLLAPSE_THRESHOLD or "\n" in stripped
    if "\n" in stripped:
        return True
    if len(stripped) > _LONG_VALUE_COLLAPSE_THRESHOLD:
        return True
    return False


def _is_footer_kv(raw_key: str, value: str) -> bool:
    """判断属性行是否适合沉底为弱化 <footer>（发布时间、免费时间留在表格内）。"""
    norm_key = _strip_key_prefix(raw_key)
    if any(hint in norm_key for hint in _TABLE_TIME_KEY_HINTS):
        return False
    return any(hint == norm_key or hint in norm_key for hint in _FOOTER_KEY_HINTS) and len(value.strip()) <= 36


def _is_grid_pairable_kv(raw_key: str, value: str) -> bool:
    """判断表格行是否足够紧凑，适合在 4 列双对网格中与其他短字段并排展示。"""
    if _is_tag_kv(raw_key):
        return False
    clean_val = _normalize_inline_spaces(value)
    return (
        _display_width(raw_key.strip()) <= _GRID_SHORT_KEY_MAX_WIDTH
        and _display_width(clean_val) <= _GRID_SHORT_VAL_MAX_WIDTH
    )


def _split_inline_comma_kv_segments(line: str) -> Optional[List[Tuple[str, str]]]:
    """
    识别多行通知中单行以全角逗号拼接的多个短键值（如 ``评分：8.5，来自用户：示例用户``），
    仅当所有片段均为短合法键值对（且不含长文本/种子/描述类字段）且不少于 2 项时展开返回。
    """
    if "，" not in line:
        return None
    segments = [seg.strip() for seg in line.split("，") if seg.strip()]
    if len(segments) < 2:
        return None
    long_field_hints = (
        _SUBTITLE_KEY_HINTS
        + _QUOTE_KEY_HINTS
        + _EXPANDED_CODE_KEY_HINTS
        + _ALWAYS_COLLAPSE_ERROR_HINTS
        + _PATH_COLLAPSE_HINTS
    )
    parsed: List[Tuple[str, str]] = []
    for seg in segments:
        cleaned_seg = seg.lstrip("，, ")
        match = _KV_LINE_PATTERN.match(cleaned_seg)
        if not match or not _is_valid_kv_key(match.group("key")):
            return None
        key = match.group("key").strip().lstrip("，, ")
        val = match.group("val").strip()
        norm_key = _strip_key_prefix(key)
        if norm_key in _EXPANDED_CODE_EXACT_KEYS or any(h in norm_key for h in long_field_hints):
            return None
        if len(val) > 24:
            return None
        parsed.append((key, val))
    return parsed


def _parse_comma_kv_line(line: str) -> Optional[Tuple[List[Tuple[str, str]], List[Tuple[str, str]]]]:
    """
    解析默认入库通知模板风格的单行全角逗号属性串，例如：
    ``评分：8.2，类型：电视剧，类别：综艺，质量：WEB-DL 2160p，共1个文件，大小：2.57G``
    支持尾部追加多行 ``，以下文件处理失败：...``；不匹配时返回 None。
    """
    stripped = line.strip()
    if "，" not in stripped:
        return None
    # 先拆分可能包含多行文件名的失败详情，再判断前置属性主体是否为单行逗号串
    detail_rows: List[Tuple[str, str]] = []
    fail_marker = "，以下文件处理失败："
    if fail_marker in stripped:
        stripped, fail_detail = stripped.split(fail_marker, 1)
        if fail_detail.strip():
            detail_rows.append(("⚠️ 处理失败", fail_detail.strip()))
    if "\n" in stripped:
        return None
    segments = [seg.strip() for seg in stripped.split("，") if seg.strip()]
    if len(segments) < 3:
        return None
    kv_rows: List[Tuple[str, str]] = []
    matched_kv = 0
    for seg in segments:
        cleaned_seg = seg.lstrip("，, ")
        match = _KV_LINE_PATTERN.match(cleaned_seg)
        if match and _is_valid_kv_key(match.group("key")):
            kv_rows.append((match.group("key").strip().lstrip("，, "), match.group("val").strip()))
            matched_kv += 1
        elif re.fullmatch(r"共\s*\d+\s*个文件", cleaned_seg):
            kv_rows.append(("📁 文件", cleaned_seg))
        else:
            return None
    if matched_kv < 2:
        return None
    return kv_rows, detail_rows


def _try_render_structured_kv_html(text: str, *, torrent_link: Optional[str] = None) -> Optional[str]:
    """
    尝试将结构化键值通知文本（自定义模板或默认模板）渲染为
    「紧凑斑马纹属性表 + 可折叠长详情 + 页脚」的 Rich HTML。
    不满足结构化键值特征时返回 None，交由通用排版管线处理。
    """
    raw_lines = [line.rstrip() for line in text.splitlines()]
    non_empty = [line.strip() for line in raw_lines if line.strip()]
    if not non_empty:
        return None

    # 1. 单行默认入库模板（含可能跨行的「，以下文件处理失败：」尾部明细）
    if len(non_empty) == 1 or "，以下文件处理失败：" in text:
        comma_parsed = _parse_comma_kv_line(text)
        if comma_parsed:
            kv_rows, detail_rows = comma_parsed
            return _assemble_kv_card_html([], kv_rows, detail_rows, [], [])
        if len(non_empty) == 1:
            return None

    # 2. 多行键值通知解析（兼容跨行超长值，例如 "📛 名称：\nStrange Tales..."）
    lead_lines: List[str] = []
    subtitle_rows: List[Tuple[str, str]] = []
    kv_rows: List[Tuple[str, str]] = []
    code_card_rows: List[Tuple[str, str]] = []
    quote_rows: List[Tuple[str, str]] = []
    detail_rows: List[Tuple[str, str]] = []
    tail_lines: List[str] = []
    footer_lines: List[str] = []

    def _classify_kv(key: str, val: str) -> None:
        if _is_footer_kv(key, val):
            footer_lines.append(f"{key}：{_normalize_inline_spaces(val)}")
        elif _is_subtitle_kv(key, val):
            subtitle_rows.append((key, val))
        elif _is_expanded_code_kv(key, val):
            code_card_rows.append((key, val))
        elif _is_quote_kv(key, val):
            quote_rows.append((key, val))
        elif _should_collapse_kv(key, val):
            detail_rows.append((key, val))
        else:
            kv_rows.append((key, val))

    idx = 0
    total = len(raw_lines)
    seen_kv = False
    while idx < total:
        line = raw_lines[idx].strip()
        if not line:
            idx += 1
            continue
        if _PAGER_FOOTER_PATTERN.match(line):
            footer_lines.append(line)
            idx += 1
            continue
        # 兼容单行逗号拼接多键值（如 subscribeComplete 的 "评分：8.5，来自用户：示例用户"）
        inline_pairs = _split_inline_comma_kv_segments(line)
        if inline_pairs:
            seen_kv = True
            for pair_key, pair_val in inline_pairs:
                _classify_kv(pair_key, pair_val)
            idx += 1
            continue
        cleaned_line = line.lstrip("，, ")
        match = _KV_LINE_PATTERN.match(cleaned_line)
        if match and _is_valid_kv_key(match.group("key")):
            key = match.group("key").strip().lstrip("，, ")
            val = match.group("val").strip()
            # 空值键值行自动吸收紧随其后的连续非键值正文行
            if not val:
                continuation: List[str] = []
                probe = idx + 1
                while probe < total:
                    next_line = raw_lines[probe].strip()
                    if not next_line:
                        if continuation:
                            break
                        probe += 1
                        continue
                    next_match = _KV_LINE_PATTERN.match(next_line)
                    if next_match and _is_valid_kv_key(next_match.group("key")):
                        break
                    if _PAGER_FOOTER_PATTERN.match(next_line):
                        break
                    continuation.append(next_line)
                    probe += 1
                if continuation:
                    val = "\n".join(continuation)
                    idx = probe
                else:
                    idx += 1
            else:
                idx += 1
            seen_kv = True
            _classify_kv(key, val)
            continue

        if not seen_kv:
            lead_lines.append(line)
        else:
            # 已收集到键值行后出现的孤立说明文本
            tail_lines.append(line)
        idx += 1

    total_kv = (
        len(kv_rows)
        + len(subtitle_rows)
        + len(code_card_rows)
        + len(quote_rows)
        + len(detail_rows)
    )
    # 至少命中 2 个结构化字段且非键值杂项行占比受控时才启用表格卡片布局
    if total_kv < 2 or len(lead_lines) > 2 or len(tail_lines) > 3:
        return None
    if not kv_rows and (len(subtitle_rows) + len(code_card_rows) + len(detail_rows) + len(quote_rows)) < 2:
        return None
    return _assemble_kv_card_html(
        lead_lines,
        kv_rows,
        detail_rows,
        tail_lines,
        footer_lines,
        quote_rows=quote_rows,
        subtitle_rows=subtitle_rows,
        code_card_rows=code_card_rows,
        torrent_link=torrent_link,
    )


def _render_kv_table_html(kv_rows: Sequence[Tuple[str, str]]) -> str:
    """
    渲染紧凑属性表格：
    - 当字段数 >= 4 且具备至少 2 个短字段时，升级为 4 列双对细框网格
      （短字段两两并排、长字段用 colspan="3" 跨整行、落单短项收尾），显著压低卡片高度；
    - 字段较少或均偏长时保持清爽 2 列斑马纹表。
    """
    short_rows = [(k, v) for k, v in kv_rows if _is_grid_pairable_kv(k, v)]
    wide_rows = [(k, v) for k, v in kv_rows if not _is_grid_pairable_kv(k, v)]

    if len(kv_rows) >= 4 and len(short_rows) >= 2:
        rows_html: List[str] = []
        pair_end = (len(short_rows) // 2) * 2
        for idx in range(0, pair_end, 2):
            k1, v1 = short_rows[idx]
            k2, v2 = short_rows[idx + 1]
            rows_html.append(
                f"<tr><td>{escape_rich_html(k1)}</td>"
                f"<td>{_format_kv_value_html(k1, v1)}</td>"
                f"<td>{escape_rich_html(k2)}</td>"
                f"<td>{_format_kv_value_html(k2, v2)}</td></tr>"
            )
        # 规格/标签/演员等长字段紧贴核心指标下方跨整行展示
        for key, val in wide_rows:
            rows_html.append(
                f"<tr><td>{escape_rich_html(key)}</td>"
                f'<td colspan="3">{_format_kv_value_html(key, val)}</td></tr>'
            )
        # 若短字段为奇数，落单短项优雅收尾在末行
        if pair_end < len(short_rows):
            rem_key, rem_val = short_rows[-1]
            rows_html.append(
                f"<tr><td>{escape_rich_html(rem_key)}</td>"
                f'<td colspan="3">{_format_kv_value_html(rem_key, rem_val)}</td></tr>'
            )
        return f'<table bordered striped compact>{"".join(rows_html)}</table>'

    row_html = [
        (
            f"<tr><td>{escape_rich_html(key)}</td>"
            f"<td>{_format_kv_value_html(key, val)}</td></tr>"
        )
        for key, val in kv_rows
    ]
    return f'<table striped compact>{"".join(row_html)}</table>'


def _format_torrent_code_line_html(raw_line: str, torrent_link: Optional[str]) -> str:
    """将种子名行渲染为可点击超链接（优先行内 Markdown 链接或 torrent_link），无链接时保留 <code> 方便复制。"""
    clean = _normalize_inline_spaces(raw_line)
    md_link = re.fullmatch(r"\[([^\]]+)\]\((https?://[^)\s]+)\)", clean)
    if md_link:
        label, href = md_link.group(1).strip(), md_link.group(2).strip()
        if _is_safe_http_url(href):
            return f'<a href="{escape_rich_html(href)}">{escape_rich_html(label)}</a>'
    if _is_safe_http_url(torrent_link):
        return f'<a href="{escape_rich_html(str(torrent_link).strip())}">{escape_rich_html(clean)}</a>'
    return f"<code>{escape_rich_html(clean)}</code>"


def _assemble_kv_card_html(
    lead_lines: Sequence[str],
    kv_rows: Sequence[Tuple[str, str]],
    detail_rows: Sequence[Tuple[str, str]],
    tail_lines: Sequence[str],
    footer_lines: Sequence[str],
    quote_rows: Sequence[Tuple[str, str]] = (),
    subtitle_rows: Sequence[Tuple[str, str]] = (),
    code_card_rows: Sequence[Tuple[str, str]] = (),
    torrent_link: Optional[str] = None,
) -> str:
    """
    组装高颜值结构化通知卡片的 Rich HTML 块：
    1. 紧凑网格规格表（短项双对并排、发布/免费时间入表、标签胶囊芯片、高光数值）；
    2. 底部默认展开区：种子（带超链接或 <code>）紧接描述（位于种子正下方）；
    3. 默认展开的剧情简介区；
    4. 仅故障/超长技术附录使用可折叠 <details>；
    5. 弱化 <footer> 页脚。
    """
    blocks: List[str] = []
    if lead_lines:
        lead_body = "<br>".join(_inline_markdown_to_rich_html(line) for line in lead_lines)
        blocks.append(f"<p>📌 {lead_body}</p>")
        if kv_rows:
            blocks.append("<hr/>")
    if kv_rows:
        blocks.append(_render_kv_table_html(kv_rows))

    # 种子与描述默认全部展开并紧贴排列在表格下方：种子在前（带超链接），描述在种子正下方
    resource_lines: List[str] = []
    for key, val in code_card_rows:
        escaped_key = escape_rich_html(key)
        parts = [part for part in val.splitlines() if part.strip()]
        if not parts:
            continue
        if len(parts) == 1:
            resource_lines.append(
                f"<b>{escaped_key}</b>：{_format_torrent_code_line_html(parts[0], torrent_link)}"
            )
        else:
            formatted = "<br>".join(
                _format_torrent_code_line_html(part, torrent_link if idx == 0 else None)
                for idx, part in enumerate(parts)
            )
            resource_lines.append(f"<b>{escaped_key}</b>：<br>{formatted}")
    for key, val in subtitle_rows:
        escaped_key = escape_rich_html(key)
        if "\n" in val:
            lines_html = "<br>".join(_inline_markdown_to_rich_html(part) for part in val.splitlines())
            resource_lines.append(f"<b>{escaped_key}</b>：<br>{lines_html}")
        else:
            resource_lines.append(
                f"<b>{escaped_key}</b>：{_inline_markdown_to_rich_html(_normalize_inline_spaces(val))}"
            )
    if resource_lines:
        if blocks:
            blocks.append("<hr/>")
        blocks.append(f"<p>{'<br>'.join(resource_lines)}</p>")

    for key, val in quote_rows:
        lines_html = "<br>".join(escape_rich_html(part) for part in val.splitlines())
        if blocks:
            blocks.append("<hr/>")
        blocks.append(f"<p><b>{escape_rich_html(key)}</b><br>{lines_html}</p>")
    for key, val in detail_rows:
        summary = escape_rich_html(key)
        norm_key = _strip_key_prefix(key)
        is_code_detail = any(hint in norm_key for hint in _PATH_COLLAPSE_HINTS)
        if "\n" in val:
            if is_code_detail:
                body_html = f"<pre>{escape_rich_html(val)}</pre>"
            else:
                lines_html = "<br>".join(escape_rich_html(part) for part in val.splitlines())
                body_html = f"<p>{lines_html}</p>"
        elif is_code_detail:
            body_html = f"<p><code>{escape_rich_html(val)}</code></p>"
        else:
            body_html = f"<p>{escape_rich_html(val)}</p>"
        blocks.append(f"<details><summary>{summary}</summary>{body_html}</details>")
    for line in tail_lines:
        blocks.append(f"<p>{_inline_markdown_to_rich_html(line)}</p>")
    if footer_lines:
        blocks.append(f"<footer>{escape_rich_html(' · '.join(footer_lines))}</footer>")
    return "\n".join(blocks)


def _split_md_table_row(line: str) -> List[str]:
    """解析一行 Markdown 表格单元格，正确处理转义竖线 ``\\|``。"""
    stripped = line.strip()
    if stripped.startswith("|"):
        stripped = stripped[1:]
    if stripped.endswith("|") and not stripped.endswith(r"\|"):
        stripped = stripped[:-1]
    cells = re.split(r"(?<!\\)\|", stripped)
    return [cell.strip().replace(r"\|", "|").replace("<br>", " ") for cell in cells]


def _parse_md_table_alignments(sep_line: str, col_count: int) -> List[str]:
    """从 Markdown 表格分隔行提取列对齐方式（left/center/right）。"""
    raw_cells = _split_md_table_row(sep_line)
    aligns: List[str] = []
    for idx in range(col_count):
        token = raw_cells[idx].strip() if idx < len(raw_cells) else "---"
        left = token.startswith(":")
        right = token.endswith(":")
        if left and right:
            aligns.append("center")
        elif right:
            aligns.append("right")
        else:
            aligns.append("left")
    return aligns


def _try_render_markdown_tables_html(text: str) -> Optional[str]:
    """
    若文本包含 GFM Markdown 表格，将整段消息升级为原生 Rich HTML 表格 + 段落 + 页脚，
    彻底取代旧版等宽代码块表格。
    """
    lines = text.splitlines()
    has_table = False
    for idx in range(len(lines) - 1):
        if "|" in lines[idx] and _MD_TABLE_SEP_PATTERN.match(lines[idx + 1]):
            has_table = True
            break
    if not has_table:
        return None

    blocks: List[str] = []
    idx = 0
    total = len(lines)
    while idx < total:
        line = lines[idx]
        if (
            idx + 1 < total
            and "|" in line
            and _MD_TABLE_SEP_PATTERN.match(lines[idx + 1])
        ):
            headers = _split_md_table_row(line)[:20]
            aligns = _parse_md_table_alignments(lines[idx + 1], len(headers))
            idx += 2
            data_rows: List[List[str]] = []
            while idx < total and lines[idx].strip() and "|" in lines[idx]:
                data_rows.append(_split_md_table_row(lines[idx])[:len(headers)])
                idx += 1
            header_html = "".join(
                f'<th align="{aligns[c]}">{_inline_markdown_to_rich_html(h)}</th>'
                for c, h in enumerate(headers)
            )
            body_rows_html = []
            for row in data_rows:
                padded = list(row) + [""] * max(0, len(headers) - len(row))
                cells_html = "".join(
                    f'<td align="{aligns[c]}">{_inline_markdown_to_rich_html(val)}</td>'
                    for c, val in enumerate(padded[:len(headers)])
                )
                body_rows_html.append(f"<tr>{cells_html}</tr>")
            blocks.append(
                f'<table bordered striped compact><tr>{header_html}</tr>{"".join(body_rows_html)}</table>'
            )
            continue

        # 聚合普通段落行
        para_lines: List[str] = []
        while idx < total:
            cur = lines[idx]
            if not cur.strip():
                idx += 1
                break
            if (
                idx + 1 < total
                and "|" in cur
                and _MD_TABLE_SEP_PATTERN.match(lines[idx + 1])
            ):
                break
            para_lines.append(cur.strip())
            idx += 1
        if not para_lines:
            continue
        if len(para_lines) == 1 and _PAGER_FOOTER_PATTERN.match(para_lines[0]):
            blocks.append(f"<footer>{escape_rich_html(para_lines[0])}</footer>")
        elif len(para_lines) == 1 and para_lines[0].startswith("当前操作："):
            action_body = _inline_markdown_to_rich_html(para_lines[0][len("当前操作："):].strip())
            blocks.append(f"<p>🧭 <b>当前操作：</b>{action_body}</p>")
        else:
            joined = "<br>".join(_inline_markdown_to_rich_html(item) for item in para_lines)
            blocks.append(f"<p>{joined}</p>")
    return "\n".join(blocks)


def _render_plain_paragraphs_html(text: str) -> str:
    """将纯文本段落安全转换为 Rich HTML，识别尾部页码行。"""
    paragraphs = re.split(r"\n{2,}", text.strip())
    blocks: List[str] = []
    for para in paragraphs:
        lines = [line.strip() for line in para.splitlines() if line.strip()]
        if not lines:
            continue
        if len(lines) == 1 and _PAGER_FOOTER_PATTERN.match(lines[0]):
            blocks.append(f"<footer>{escape_rich_html(lines[0])}</footer>")
            continue
        joined = "<br>".join(_inline_markdown_to_rich_html(line) for line in lines)
        blocks.append(f"<p>{joined}</p>")
    return "\n".join(blocks)


def _build_media_attachment(
    image_bytes: Optional[bytes],
    image_url: Optional[str],
) -> Tuple[Optional[str], Optional[str], Optional[List[dict]], Optional[Dict[str, Tuple[str, bytes, str]]]]:
    """
    构建 Rich Message 顶部封面图引用及 multipart 附件。
    返回 ``(html_img_tag, md_img_line, rich_media_list, files_dict)``。
    """
    if image_bytes:
        filename, mime = detect_image_meta(image_bytes)
        media_entry = {
            "id": "cover",
            "media": {
                "type": "photo",
                "media": "attach://cover",
            },
        }
        return (
            '<img src="tg://photo?id=cover"/>',
            "![](tg://photo?id=cover)",
            [media_entry],
            {"cover": (filename, image_bytes, mime)},
        )
    if _is_safe_http_url(image_url):
        safe_url = str(image_url).strip()
        return (
            f'<img src="{escape_rich_html(safe_url)}"/>',
            f"![]({safe_url})",
            None,
            None,
        )
    return None, None, None, None


def _render_markdown_title(title: Optional[str]) -> str:
    """按 Rich Markdown 粗体段落渲染单行或多行标题，避免 ###/###### 触发衬线大字。"""
    if not title:
        return ""
    lines = [line.strip() for line in str(title).splitlines() if line.strip()]
    if not lines:
        return ""
    if len(lines) == 1:
        return f"**{lines[0]}**"
    parts = [f"**{lines[0]}**", f"**{lines[1]}**"]
    parts.extend(lines[2:])
    return "\n\n".join(parts)


def build_rich_message(
    title: Optional[str] = None,
    text: Optional[str] = None,
    *,
    image_bytes: Optional[bytes] = None,
    image_url: Optional[str] = None,
    parse_mode: Optional[str] = None,
    rich_html: Optional[str] = None,
    rich_markdown: Optional[str] = None,
    torrent_link: Optional[str] = None,
) -> Tuple[Dict[str, Any], Optional[Dict[str, Tuple[str, bytes, str]]]]:
    """
    将标题、正文和可选封面图组装为 Telegram 官方 ``InputRichMessage`` 载荷。

    路由顺序：
    0. 模板专属 ``rich_html`` / ``rich_markdown``：100% 原样尊重用户模板排版（仅自动补封面图）；
    1. 显式 HTML 模式：直接保留调用方 Rich HTML，前置封面图与规范标题；
    2. Markdown 表格：转换为原生 ``<table bordered striped compact>``；
    3. 结构化键值通知：转换为无衬线标题 + 展开描述 + 紧凑网格表 + 展开种子/简介 + ``<footer>``；
    4. 自由 Markdown 长文（如 AI 助手与文档报告）：交由 Telegram 原生 Rich Markdown 渲染；
    5. 其余纯文本：渲染为结构化 Rich HTML 段落。
    """
    img_html, img_md, media_list, files = _build_media_attachment(image_bytes, image_url)
    normalized_mode = str(parse_mode or "").strip().lower()
    raw_text = (text or "").strip()

    # 0. 用户在通知模板中显式编写的 telegram_rich_html / telegram_rich_markdown（完全接管排版）
    custom_rich_html = (rich_html or "").strip()
    if custom_rich_html:
        html_parts: List[str] = []
        if img_html and not re.search(r"<\s*img\b", custom_rich_html, flags=re.IGNORECASE):
            html_parts.append(img_html)
        html_parts.append(custom_rich_html)
        final_html = "\n".join(html_parts)
        payload: Dict[str, Any] = {"html": final_html}
        # 仅当正文实际引用 tg://photo?id=cover 时才附带 media 与 files，避免上传无用附件
        if media_list and "tg://photo?id=cover" in final_html:
            payload["media"] = media_list
            return payload, files
        return payload, None

    custom_rich_md = (rich_markdown or "").strip()
    if custom_rich_md:
        md_parts: List[str] = []
        if img_md and "![" not in custom_rich_md and not re.search(r"<\s*img\b", custom_rich_md, flags=re.IGNORECASE):
            md_parts.append(img_md)
        md_parts.append(custom_rich_md)
        final_md = "\n\n".join(md_parts)
        payload = {"markdown": final_md}
        if media_list and "tg://photo?id=cover" in final_md:
            payload["media"] = media_list
            return payload, files
        return payload, None

    # 1. 调用方显式指定 HTML（含交互面板与插件 Rich HTML）
    if normalized_mode == "html":
        html_parts = []
        if img_html:
            html_parts.append(img_html)
        title_html = render_title_html(title)
        if title_html:
            html_parts.append(title_html)
        if raw_text:
            if _HTML_BLOCK_TAG_PATTERN.search(raw_text):
                html_parts.append(raw_text)
            else:
                html_parts.append(f"<p>{raw_text}</p>")
        payload = {"html": "\n".join(html_parts) or "<p>-</p>"}
        if media_list:
            payload["media"] = media_list
        return payload, files

    # 2. Markdown 表格自动升级为原生 Rich Table
    if raw_text:
        table_html = _try_render_markdown_tables_html(raw_text)
        if table_html:
            html_parts = [p for p in (img_html, render_title_html(title), table_html) if p]
            payload = {"html": "\n".join(html_parts)}
            if media_list:
                payload["media"] = media_list
            return payload, files

        # 3. 键值结构化通知升级为高颜值无衬线信息卡片
        kv_html = _try_render_structured_kv_html(raw_text, torrent_link=torrent_link)
        if kv_html:
            html_parts = [p for p in (img_html, _render_kv_card_title_html(title), kv_html) if p]
            payload = {"html": "\n".join(html_parts)}
            if media_list:
                payload["media"] = media_list
            return payload, files

        # 4. 自由 Markdown（长篇回复/列表/代码块/引用/AI 输出）走原生 Rich Markdown
        if _MARKDOWN_FEATURE_PATTERN.search(raw_text):
            md_parts = [p for p in (img_md, _render_markdown_title(title), raw_text) if p]
            payload = {"markdown": "\n\n".join(md_parts)}
            if media_list:
                payload["media"] = media_list
            return payload, files

    # 5. 普通短文本通知 / 纯标题提示
    body_html = _render_plain_paragraphs_html(raw_text) if raw_text else ""
    html_parts = [p for p in (img_html, render_title_html(title), body_html) if p]
    payload = {"html": "\n".join(html_parts) or "<p>-</p>"}
    if media_list:
        payload["media"] = media_list
    return payload, files


def build_medias_rich_message(
    title: Optional[str],
    medias: Sequence[MediaInfo],
    *,
    image_bytes: Optional[bytes] = None,
    image_url: Optional[str] = None,
) -> Tuple[Dict[str, Any], Optional[Dict[str, Tuple[str, bytes, str]]]]:
    """构造媒体候选项列表的原生 Rich Message 表格卡片。"""
    img_html, _, media_list, files = _build_media_attachment(image_bytes, image_url)
    parts: List[str] = []
    if img_html:
        parts.append(img_html)
    title_html = render_title_html(title)
    if title_html:
        parts.append(title_html)

    rows_html = [
        '<tr><th align="center">#</th><th align="left">名称</th>'
        '<th align="center">类型</th><th align="right">评分</th></tr>'
    ]
    for idx, media in enumerate(medias, start=1):
        label = escape_rich_html(media.title_year or media.title or "-")
        detail_link = getattr(media, "detail_link", None)
        if _is_safe_http_url(detail_link):
            name_cell = f'<a href="{escape_rich_html(detail_link)}"><b>{label}</b></a>'
        else:
            name_cell = f"<b>{label}</b>"
        type_text = escape_rich_html(media.type.value if getattr(media, "type", None) else "-")
        score_text = f"⭐ {escape_rich_html(media.vote_average)}" if media.vote_average else "-"
        rows_html.append(
            f'<tr><td align="center"><code>{idx}</code></td>'
            f'<td align="left">{name_cell}</td>'
            f'<td align="center">{type_text}</td>'
            f'<td align="right"><b>{score_text}</b></td></tr>'
        )
    parts.append(f'<table bordered striped compact>{"".join(rows_html)}</table>')
    parts.append(f"<footer>本页展示 {len(medias)} 条媒体结果</footer>")
    payload: Dict[str, Any] = {"html": "\n".join(parts)}
    if media_list:
        payload["media"] = media_list
    return payload, files


def build_torrents_rich_message(
    title: Optional[str],
    torrents: Sequence[Context],
    *,
    image_bytes: Optional[bytes] = None,
    image_url: Optional[str] = None,
) -> Tuple[Dict[str, Any], Optional[Dict[str, Tuple[str, bytes, str]]]]:
    """构造种子候选项列表的原生 Rich Message 对比表格卡片。"""
    img_html, _, media_list, files = _build_media_attachment(image_bytes, image_url)
    parts: List[str] = []
    if img_html:
        parts.append(img_html)
    title_html = render_title_html(title)
    if title_html:
        parts.append(title_html)

    rows_html = [
        '<tr><th align="center">#</th><th align="left">站点</th>'
        '<th align="left">规格</th><th align="right">大小</th>'
        '<th align="right">做种</th></tr>'
    ]
    for idx, context in enumerate(torrents, start=1):
        torrent = context.torrent_info
        site_name = escape_rich_html(torrent.site_name or "-")
        meta = MetaInfo(torrent.title, torrent.description)
        spec_parts = [
            meta.season_episode,
            meta.resource_term,
            meta.video_term,
            meta.release_group,
        ]
        spec = re.sub(r"\s+", " ", " ".join(p for p in spec_parts if p)).strip() or (torrent.title or "-")
        if len(spec) > 42:
            spec = spec[:39].rstrip() + "…"
        spec_escaped = escape_rich_html(spec)
        if _is_safe_http_url(torrent.page_url):
            spec_cell = f'<a href="{escape_rich_html(torrent.page_url)}">{spec_escaped}</a>'
        else:
            spec_cell = f"<code>{spec_escaped}</code>"
        size_text = escape_rich_html(StringUtils.str_filesize(torrent.size))
        promo = str(torrent.volume_factor or "").strip()
        seeder = f"{torrent.seeders or 0}↑"
        status_cell = (
            f"<b>{escape_rich_html(promo)}</b> · <code>{escape_rich_html(seeder)}</code>"
            if promo
            else f"<code>{escape_rich_html(seeder)}</code>"
        )
        rows_html.append(
            f'<tr><td align="center"><code>{idx}</code></td>'
            f'<td align="left"><b>{site_name}</b></td>'
            f'<td align="left">{spec_cell}</td>'
            f'<td align="right">{size_text}</td>'
            f'<td align="right">{status_cell}</td></tr>'
        )
    parts.append(f'<table bordered striped compact>{"".join(rows_html)}</table>')
    parts.append(f"<footer>本页展示 {len(torrents)} 条资源</footer>")
    payload: Dict[str, Any] = {"html": "\n".join(parts)}
    if media_list:
        payload["media"] = media_list
    return payload, files


def _split_rich_html_balanced(content: str, max_chars: int) -> List[str]:
    """按块边界与闭合标签安全拆分超长 Rich HTML，避免截断成对标签。"""
    if len(content) <= max_chars:
        return [content]
    token_pat = re.compile(r"(<[^>]+>|&[a-zA-Z0-9#]+;|[^<&]+|[<&])")
    void_tags = frozenset({"br", "hr", "img", "input", "meta", "link"})
    tokens = token_pat.findall(content)
    chunks: List[str] = []
    open_tags: List[Tuple[str, str]] = []
    current_parts: List[str] = []
    current_len = 0

    def _closing_suffix() -> str:
        return "".join(f"</{name}>" for name, _ in reversed(open_tags))

    def _opening_prefix() -> str:
        parts: List[str] = []
        has_open_summary = any(name == "summary" for name, _ in open_tags)
        for name, raw in open_tags:
            parts.append(raw)
            # 续块重开 <details> 时必须补合法 <summary>，否则 Telegram Rich HTML 解析报 400
            if name == "details" and not has_open_summary:
                parts.append("<summary>续</summary>")
        return "".join(parts)

    def _flush() -> None:
        nonlocal current_parts, current_len
        if not current_parts:
            return
        chunk = "".join(current_parts) + _closing_suffix()
        if chunk.strip():
            chunks.append(chunk)
        prefix = _opening_prefix()
        current_parts = [prefix] if prefix else []
        current_len = len(prefix)

    for token in tokens:
        if token.startswith("<") and token.endswith(">"):
            tag_match = re.match(r"^<\s*(/?)\s*([a-zA-Z][a-zA-Z0-9-]*)", token)
            is_closing = bool(tag_match and tag_match.group(1) == "/")
            tag_name = tag_match.group(2).lower() if tag_match else ""
            is_self_closing = token.endswith("/>") or tag_name in void_tags
            if is_closing and tag_name:
                current_parts.append(token)
                current_len += len(token)
                for idx in range(len(open_tags) - 1, -1, -1):
                    if open_tags[idx][0] == tag_name:
                        open_tags.pop(idx)
                        break
            elif tag_name and not is_self_closing:
                reserved = len(_closing_suffix()) + len(f"</{tag_name}>")
                if current_parts and current_len + len(token) + reserved > max_chars:
                    _flush()
                current_parts.append(token)
                current_len += len(token)
                open_tags.append((tag_name, token))
            else:
                reserved = len(_closing_suffix())
                if current_parts and current_len + len(token) + reserved > max_chars:
                    _flush()
                current_parts.append(token)
                current_len += len(token)
            continue

        if token.startswith("&") and token.endswith(";"):
            reserved = len(_closing_suffix())
            if current_parts and current_len + len(token) + reserved > max_chars:
                _flush()
            current_parts.append(token)
            current_len += len(token)
            continue

        remaining = token
        while remaining:
            available = max_chars - current_len - len(_closing_suffix())
            if available <= 0:
                if current_parts and "".join(current_parts) != _opening_prefix():
                    _flush()
                    available = max_chars - current_len - len(_closing_suffix())
                if available <= 0:
                    available = max(1, len(remaining))
            if len(remaining) <= available:
                current_parts.append(remaining)
                current_len += len(remaining)
                break
            split_at = remaining.rfind("\n", 0, available)
            if split_at <= 0:
                split_at = available
            piece = remaining[:split_at]
            if piece:
                current_parts.append(piece)
                current_len += len(piece)
            remaining = remaining[split_at:].lstrip("\n")
            _flush()

    if current_parts and ("".join(current_parts) != _opening_prefix() or not chunks):
        chunk = "".join(current_parts) + _closing_suffix()
        if chunk.strip():
            chunks.append(chunk)
    return chunks or [content]


def _split_rich_markdown_balanced(content: str, max_chars: int) -> List[str]:
    """
    代码围栏感知的 Rich Markdown 安全切分：
    - 优先在代码围栏（``` / ~~~）外的换行边界切分，避免劈断代码块；
    - 当单个代码块本身超过上限时，在当前块尾自动补闭合围栏、下一块头自动补重开围栏。
    """
    if len(content) <= max_chars:
        return [content]

    lines = content.splitlines(keepends=True)
    chunks: List[str] = []
    cur_lines: List[str] = []
    cur_len = 0

    in_fence = False
    fence_char = ""
    fence_len = 0
    fence_open_line = ""
    fence_start_idx: Optional[int] = None

    def _close_fence_str() -> str:
        return fence_char * fence_len if in_fence else ""

    def _close_reserve() -> int:
        if not in_fence:
            return 0
        # 预留末尾换行 + 闭合围栏
        return 1 + len(_close_fence_str())

    def _flush_lines(segment_lines: List[str], *, close_fence: bool = False) -> None:
        text = "".join(segment_lines).rstrip("\n")
        if close_fence and fence_char and fence_len:
            close_marker = fence_char * fence_len
            text = f"{text}\n{close_marker}" if text else close_marker
        if text.strip():
            chunks.append(text)

    for line in lines:
        stripped = line.lstrip()
        fence_match = re.match(r"^(`{3,}|~{3,})", stripped)
        is_fence_open = False
        is_fence_close = False
        next_fence_char = fence_char
        next_fence_len = fence_len
        next_fence_open_line = fence_open_line

        if fence_match:
            marker = fence_match.group(1)
            if not in_fence:
                is_fence_open = True
                next_fence_char = marker[0]
                next_fence_len = len(marker)
                next_fence_open_line = line.rstrip("\r\n")
            elif (
                marker[0] == fence_char
                and len(marker) >= fence_len
                and stripped[len(marker):].strip() == ""
            ):
                is_fence_close = True

        # 计算加入本行后所需的闭合预留空间
        reserve_after = 0
        if is_fence_open:
            reserve_after = 1 + next_fence_len
        elif in_fence and not is_fence_close:
            reserve_after = _close_reserve()

        if cur_lines and cur_len + len(line) + reserve_after > max_chars:
            if in_fence:
                if fence_start_idx is not None and fence_start_idx > 0:
                    # 整个代码块整体移至下一段，保持围栏完整不被劈断
                    _flush_lines(cur_lines[:fence_start_idx], close_fence=False)
                    carried = cur_lines[fence_start_idx:]
                    cur_lines = list(carried)
                    cur_len = sum(len(item) for item in cur_lines)
                    fence_start_idx = 0
                if cur_lines and cur_len + len(line) + reserve_after > max_chars:
                    # 单个代码块本身超过 max_chars：闭合当前块并重开围栏
                    _flush_lines(cur_lines, close_fence=True)
                    reopen = f"{fence_open_line}\n"
                    cur_lines = [reopen]
                    cur_len = len(reopen)
                    fence_start_idx = 0
            else:
                _flush_lines(cur_lines, close_fence=False)
                cur_lines = []
                cur_len = 0
                fence_start_idx = None

        # 单行超长保护（避免死循环或超限）
        effective_budget = max_chars - cur_len - reserve_after
        if len(line) > max(1, effective_budget) and not (is_fence_open or is_fence_close):
            remaining_line = line
            while remaining_line:
                avail = max_chars - cur_len - (reserve_after if in_fence else 0)
                if avail <= 0:
                    _flush_lines(cur_lines, close_fence=in_fence)
                    if in_fence:
                        reopen = f"{fence_open_line}\n"
                        cur_lines = [reopen]
                        cur_len = len(reopen)
                        fence_start_idx = 0
                        avail = max(1, max_chars - cur_len - _close_reserve())
                    else:
                        cur_lines = []
                        cur_len = 0
                        fence_start_idx = None
                        avail = max_chars
                if len(remaining_line) <= avail:
                    cur_lines.append(remaining_line)
                    cur_len += len(remaining_line)
                    break
                cur_lines.append(remaining_line[:avail])
                cur_len += avail
                remaining_line = remaining_line[avail:]
                _flush_lines(cur_lines, close_fence=in_fence)
                if in_fence:
                    reopen = f"{fence_open_line}\n"
                    cur_lines = [reopen]
                    cur_len = len(reopen)
                    fence_start_idx = 0
                else:
                    cur_lines = []
                    cur_len = 0
                    fence_start_idx = None
            continue

        if is_fence_open:
            fence_start_idx = len(cur_lines)
            in_fence = True
            fence_char = next_fence_char
            fence_len = next_fence_len
            fence_open_line = next_fence_open_line
        cur_lines.append(line)
        cur_len += len(line)
        if is_fence_close:
            in_fence = False
            fence_char = ""
            fence_len = 0
            fence_open_line = ""
            fence_start_idx = None

    if cur_lines:
        _flush_lines(cur_lines, close_fence=in_fence)
    return chunks or [content]


def split_rich_message_payload(
    rich_message: Dict[str, Any],
    files: Optional[Dict[str, Tuple[str, bytes, str]]] = None,
    *,
    max_chars: int = RICH_MESSAGE_SAFE_CHARS,
) -> List[Tuple[Dict[str, Any], Optional[Dict[str, Tuple[str, bytes, str]]]]]:
    """
    当单个 ``InputRichMessage`` 超过官方 32,768 字符上限时按安全边界切分为多个分块。
    图片/媒体附件按实际引用的 ``tg://...?id=<id>`` 精准跟随对应分块，避免后置封面图丢失附件。
    """
    field_key = "markdown" if "markdown" in rich_message else "html"
    content = str(rich_message.get(field_key) or "")
    if len(content) <= max_chars:
        return [(rich_message, files)]

    if field_key == "html":
        chunks = _split_rich_html_balanced(content, max_chars)
    else:
        chunks = _split_rich_markdown_balanced(content, max_chars)

    raw_media = rich_message.get("media")
    media_entries: List[dict] = list(raw_media) if isinstance(raw_media, list) else []
    # 预先匹配每个 media 条目在各个分块中的实际引用情况
    chunk_media_map: List[List[dict]] = [[] for _ in chunks]
    matched_entry_indices: set[int] = set()
    for entry_idx, entry in enumerate(media_entries):
        media_id = str(entry.get("id") or "").strip() if isinstance(entry, dict) else ""
        if not media_id:
            continue
        ref_pat = re.compile(
            rf"tg://[a-z0-9_-]+\?[^\"'\s)>]*\bid={re.escape(media_id)}(?=[&\"'\s)>]|$)",
            flags=re.IGNORECASE,
        )
        for chunk_idx, chunk in enumerate(chunks):
            if ref_pat.search(chunk):
                chunk_media_map[chunk_idx].append(entry)
                matched_entry_indices.add(entry_idx)
    # 兜底：若存在未被 tg:// 显式匹配到的 media 声明，默认保留在首块
    for entry_idx, entry in enumerate(media_entries):
        if entry_idx not in matched_entry_indices and chunk_media_map:
            chunk_media_map[0].append(entry)

    results: List[Tuple[Dict[str, Any], Optional[Dict[str, Tuple[str, bytes, str]]]]] = []
    for index, chunk in enumerate(chunks):
        chunk_payload: Dict[str, Any] = {field_key: chunk}
        seg_media = chunk_media_map[index] if index < len(chunk_media_map) else []
        seg_files: Optional[Dict[str, Tuple[str, bytes, str]]] = None
        if seg_media:
            chunk_payload["media"] = seg_media
            if files:
                attach_keys: List[str] = []
                for entry in seg_media:
                    inner = entry.get("media") if isinstance(entry, dict) else None
                    media_ref = str(inner.get("media") or "") if isinstance(inner, dict) else ""
                    if media_ref.startswith("attach://"):
                        attach_key = media_ref[len("attach://"):]
                        if attach_key in files:
                            attach_keys.append(attach_key)
                if attach_keys:
                    if set(attach_keys) == set(files.keys()):
                        seg_files = files
                    else:
                        seg_files = {key: files[key] for key in attach_keys}
        elif index == 0 and files and not media_entries:
            seg_files = files
        if rich_message.get("skip_entity_detection"):
            chunk_payload["skip_entity_detection"] = True
        results.append((chunk_payload, seg_files))
    return results


def strip_rich_message_media(rich_message: Dict[str, Any]) -> Dict[str, Any]:
    """移除 Rich Message 中的图片标签与 media 声明，用于图片被拒后的纯富文本降级重发。"""
    cleaned = dict(rich_message)
    cleaned.pop("media", None)
    if "html" in cleaned:
        cleaned["html"] = re.sub(
            r"<img\b[^>]*?/?>\s*",
            "",
            str(cleaned["html"]),
            flags=re.IGNORECASE,
        ).strip()
    if "markdown" in cleaned:
        cleaned["markdown"] = re.sub(
            r"!\[[^\]]*\]\([^\)]+\)\s*",
            "",
            str(cleaned["markdown"]),
        ).strip()
    return cleaned


def downgrade_rich_buttons_in_segment(
    seg_rich: Dict[str, Any],
    buttons: Optional[List[List[Dict[str, Any]]]] = None,
) -> Dict[str, Any]:
    """
    仅对单个已切分的 Rich Message 分段原地剥离扩展按钮属性（style/copy_text/disabled），
    保留各分段原有按钮位置与归属，绝不向每个分段重复插入整套按钮，避免跨段重复或超限。
    """
    if "html" not in seg_rich:
        return dict(seg_rich)
    updated = dict(seg_rich)
    html_text = str(updated.get("html") or "")

    # 构造 copy_text 按钮的备用 callback_data 查表，降级时优先保留交互能力
    copy_fallback_by_pair: Dict[Tuple[str, str], str] = {}
    copy_fallback_by_label: Dict[str, str] = {}
    if buttons:
        for row in buttons:
            for button in row:
                if not isinstance(button, dict):
                    continue
                cb = button.get("callback_data")
                if button.get("copy_text") is None or not cb:
                    continue
                label = str(button.get("text") or "")
                raw_copy = button["copy_text"]
                copy_str = (
                    str(raw_copy.get("text") or "")
                    if isinstance(raw_copy, dict)
                    else str(raw_copy)
                ).strip()[:256]
                if label and copy_str:
                    copy_fallback_by_pair[(label, copy_str)] = str(cb)
                if label and label not in copy_fallback_by_label:
                    copy_fallback_by_label[label] = str(cb)

    def _downgrade_tg_button(match: re.Match) -> str:
        attrs = match.group(1) or ""
        inner = match.group(2) or ""
        type_match = re.search(
            r'\btype=(?:"([^"]*)"|\'([^\']*)\')', attrs, flags=re.IGNORECASE
        )
        btn_type = (
            (type_match.group(1) or type_match.group(2) or "").strip().lower()
            if type_match
            else ""
        )
        if btn_type == "disabled":
            return ""
        if btn_type == "copy_text":
            text_match = re.search(
                r'\btext=(?:"([^"]*)"|\'([^\']*)\')', attrs, flags=re.IGNORECASE
            )
            copy_val = html_utils.unescape(
                (text_match.group(1) or text_match.group(2) or "")
                if text_match
                else ""
            ).strip()
            label_val = html_utils.unescape(re.sub(r"<[^>]+>", "", inner))
            fallback_cb = copy_fallback_by_pair.get(
                (label_val, copy_val)
            ) or copy_fallback_by_label.get(label_val)
            if fallback_cb:
                return (
                    f'<tg-button type="callback_data" '
                    f'data="{escape_rich_html(fallback_cb)}">{inner}</tg-button>'
                )
            return ""
        cleaned_attrs = re.sub(
            r'\s+(?:style|icon_custom_emoji_id)=(?:"[^"]*"|\'[^\']*\')',
            "",
            attrs,
            flags=re.IGNORECASE,
        )
        return f"<tg-button{cleaned_attrs}>{inner}</tg-button>"

    html_text = re.sub(
        r"<tg-button(?=\s|>)([^>]*)>(.*?)</tg-button>",
        _downgrade_tg_button,
        html_text,
        flags=re.S | re.I,
    )
    # 清理因扩展按钮移除而变空的 <tg-button-row>
    html_text = re.sub(
        r"\n?<tg-button-row\b[^>]*>\s*</tg-button-row>\s*",
        "\n",
        html_text,
        flags=re.S | re.I,
    )
    updated["html"] = re.sub(r"\n{3,}", "\n\n", html_text).strip()
    return updated


def render_rich_button_rows_html(
    buttons: Optional[List[List[Dict[str, Any]]]],
    *,
    allow_extended: bool = True,
) -> str:
    """
    将内部按钮矩阵渲染为 Telegram Rich Message 气泡内置的 ``<tg-button-row>`` 胶囊按钮行。

    内置胶囊按钮采用 Telegram 客户端原生低饱和圆角样式，与消息正文融为一体，
    单行按官方限制最多 8 个按钮。
    """
    if not buttons:
        return ""
    rows_html: List[str] = []
    for row in buttons:
        btn_tags: List[str] = []
        for button in row[:8]:
            if not isinstance(button, dict) or not button.get("text"):
                continue
            label = escape_rich_html(str(button["text"]))
            style = str(button.get("style") or "").strip().lower()
            style_attr = ""
            if allow_extended and style in VALID_RICH_BUTTON_STYLES:
                style_attr = f' style="{style}"'

            if button.get("url"):
                raw_url = str(button["url"]).strip()
                if not _is_safe_button_url(raw_url):
                    continue
                href = escape_rich_html(raw_url)
                if style == "link":
                    style_attr = ""
                btn_tags.append(
                    f'<tg-button type="url"{style_attr} url="{href}">{label}</tg-button>'
                )
            elif button.get("copy_text") is not None:
                if not allow_extended:
                    if button.get("callback_data"):
                        cb = escape_rich_html(str(button["callback_data"]))
                        btn_tags.append(
                            f'<tg-button type="callback_data" data="{cb}">{label}</tg-button>'
                        )
                    continue
                raw_copy = button["copy_text"]
                copy_str = (
                    str(raw_copy.get("text") or "")
                    if isinstance(raw_copy, dict)
                    else str(raw_copy)
                ).strip()[:256]
                if not copy_str:
                    continue
                if style == "link":
                    style_attr = ""
                btn_tags.append(
                    f'<tg-button type="copy_text"{style_attr} text="{escape_rich_html(copy_str)}">{label}</tg-button>'
                )
            elif button.get("disabled") and allow_extended:
                if style == "link":
                    style_attr = ""
                btn_tags.append(f'<tg-button type="disabled"{style_attr}>{label}</tg-button>')
            elif button.get("callback_data") is not None:
                cb = escape_rich_html(str(button["callback_data"]))
                btn_tags.append(
                    f'<tg-button type="callback_data"{style_attr} data="{cb}">{label}</tg-button>'
                )
            elif button.get("switch_inline_query_current_chat") is not None:
                q = escape_rich_html(str(button["switch_inline_query_current_chat"]))
                if style == "link":
                    style_attr = ""
                btn_tags.append(
                    f'<tg-button type="switch_inline_query_current_chat"{style_attr} query="{q}">{label}</tg-button>'
                )
            elif button.get("switch_inline_query") is not None:
                q = escape_rich_html(str(button["switch_inline_query"]))
                if style == "link":
                    style_attr = ""
                btn_tags.append(
                    f'<tg-button type="switch_inline_query"{style_attr} query="{q}">{label}</tg-button>'
                )
        if btn_tags:
            rows_html.append(f"<tg-button-row>{''.join(btn_tags)}</tg-button-row>")
    return "\n".join(rows_html)


def embed_buttons_into_rich_message(
    rich_message: Dict[str, Any],
    buttons: Optional[List[List[Dict[str, Any]]]],
    *,
    allow_extended: bool = True,
) -> Tuple[Dict[str, Any], bool]:
    """
    将交互按钮以内置 ``<tg-button-row>`` 胶囊行形式直接嵌入 Rich HTML 气泡底部。
    仅在 ``html`` 模式下嵌入并返回 ``(updated_rich_message, True)``；
    其他模式原样返回 ``(rich_message, False)`` 供外层回退 ``reply_markup``。
    """
    if not buttons or "html" not in rich_message:
        return rich_message, False
    rows_html = render_rich_button_rows_html(buttons, allow_extended=allow_extended)
    if not rows_html:
        return rich_message, False
    updated = dict(rich_message)
    base_html = str(updated.get("html") or "").rstrip()
    # 若末尾存在 <footer>，将按钮行置于页脚上方，形成「正文/表格 → 胶囊按钮 → 页脚」的自然卡片层次
    footer_match = re.search(r"(\n?<footer>.*?</footer>)\s*$", base_html, flags=re.S)
    if footer_match:
        prefix = base_html[:footer_match.start()].rstrip()
        footer = footer_match.group(1).lstrip("\n")
        updated["html"] = f"{prefix}\n{rows_html}\n{footer}"
    else:
        updated["html"] = f"{base_html}\n{rows_html}" if base_html else rows_html
    return updated, True


# 经典 Telegram parse_mode="HTML" 合法标签白名单
_LEGACY_HTML_ALLOWED_TAGS = frozenset(
    {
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
        "pre",
        "a",
        "blockquote",
        "tg-spoiler",
        "tg-emoji",
    }
)
_LEGACY_HTML_BLOCK_BREAK_TAGS = frozenset(
    {"div", "section", "article", "header", "nav", "main", "dl", "dt", "dd", "tr"}
)
_HTML_TAG_SCAN_PATTERN = re.compile(r"<(/?)([a-zA-Z][a-zA-Z0-9-]*)\b[^>]*>")
_BLOCKQUOTE_TAG_PATTERN = re.compile(r"</?blockquote\b[^>]*>", flags=re.IGNORECASE)


def _has_nested_blockquote(html_text: str) -> bool:
    """检测 HTML 文本中是否存在嵌套或孤立未配对的 <blockquote> 标签。"""
    depth = 0
    for match in _BLOCKQUOTE_TAG_PATTERN.finditer(html_text):
        token = match.group(0)
        if token.startswith("</"):
            if depth == 0:
                return True
            depth -= 1
        else:
            depth += 1
            if depth > 1:
                return True
    return depth != 0


def _flatten_nested_blockquotes(html_text: str) -> str:
    """展平嵌套的 <blockquote> 标签（如 <details> 内嵌 <blockquote>/<aside>），保证产出合法经典 Telegram HTML。"""
    parts: List[str] = []
    last = 0
    depth = 0
    for match in _BLOCKQUOTE_TAG_PATTERN.finditer(html_text):
        if match.start() > last:
            parts.append(html_text[last:match.start()])
        token = match.group(0)
        is_closing = token.startswith("</")
        if is_closing:
            if depth == 1:
                parts.append("</blockquote>")
                depth = 0
            elif depth > 1:
                parts.append("\n")
                depth -= 1
            # depth == 0 时丢弃孤立闭标签
        else:
            if depth == 0:
                parts.append(token)
                depth = 1
            else:
                if parts and not parts[-1].endswith(("\n", ">")):
                    parts.append("\n")
                depth += 1
        last = match.end()
    if last < len(html_text):
        parts.append(html_text[last:])
    if depth > 0:
        parts.append("</blockquote>")
    result = "".join(parts)
    result = re.sub(r"(<blockquote\b[^>]*>)\n+", r"\1", result, flags=re.IGNORECASE)
    result = re.sub(r"\n+(</blockquote>)", r"\1", result, flags=re.IGNORECASE)
    return result


def downgrade_rich_html_to_legacy_html(html_text: str) -> str:
    """
    将仅 Rich Message 支持的 HTML 标签（table/details/footer/h1-h6/p/br/hr/ul/ol/li/
    figure/figcaption/aside/mark/small/tg-button 等）安全降级为经典 Telegram
    ``parse_mode="HTML"`` 完全合法的标签集。
    """
    if not html_text:
        return html_text
    # 若全部标签均属于经典合法白名单且无嵌套/孤立 blockquote，原样返回
    has_disallowed_tag = any(
        match.group(2).lower() not in _LEGACY_HTML_ALLOWED_TAGS
        for match in _HTML_TAG_SCAN_PATTERN.finditer(html_text)
    )
    if not has_disallowed_tag and not _has_nested_blockquote(html_text):
        return html_text

    text = html_text
    # 移除内嵌图片、媒体控件与内置按钮行（经典模式使用 sendPhoto / reply_markup）
    text = re.sub(r"<tg-button-row\b[^>]*>.*?</tg-button-row>\s*", "", text, flags=re.S | re.I)
    text = re.sub(r"<img\b[^>]*?/?>\s*", "", text, flags=re.I)
    text = re.sub(
        r"<(?:video|audio|tg-document|tg-map|tg-collage|tg-slideshow)\b[^>]*>.*?</(?:video|audio|tg-document|tg-map|tg-collage|tg-slideshow)>\s*",
        "",
        text,
        flags=re.S | re.I,
    )
    text = re.sub(r"<(?:video|audio|tg-document|tg-map|input)\b[^>]*?/?>\s*", "", text, flags=re.I)
    # 表格行内 <tg-button> 保留纯文字加粗标签
    text = re.sub(r"<tg-button(?=\s|>)[^>]*>(.*?)</tg-button>", r"<b>\1</b>", text, flags=re.S | re.I)

    # <table> 由内向外降级为可读的多行列表（兼容 thead/tbody/tfoot/caption）
    def _table_to_lines(match: re.Match) -> str:
        inner = match.group(1)
        lines: List[str] = []
        caption_match = re.search(r"<caption\b[^>]*>(.*?)</caption>", inner, flags=re.S | re.I)
        if caption_match and caption_match.group(1).strip():
            lines.append(f"<b>{caption_match.group(1).strip()}</b>")
        rows = re.findall(r"<tr\b[^>]*>(.*?)</tr>", inner, flags=re.S | re.I)
        headers: List[str] = []
        for r_idx, row in enumerate(rows):
            ths = re.findall(r"<th\b[^>]*>(.*?)</th>", row, flags=re.S | re.I)
            if ths and r_idx == 0:
                headers = [item.strip() for item in ths]
                continue
            tds = [item.strip() for item in re.findall(r"<td\b[^>]*>(.*?)</td>", row, flags=re.S | re.I)]
            if not tds:
                continue
            if len(tds) == 2 and not headers:
                lines.append(f"{tds[0]}：{tds[1]}")
            elif len(tds) == 4 and not headers:
                lines.append(f"{tds[0]}：{tds[1]} · {tds[2]}：{tds[3]}")
            else:
                lines.append(" · ".join(cell for cell in tds if cell))
        return "\n".join(lines) + "\n"

    innermost_table_re = re.compile(
        r"<table\b[^>]*>((?:(?!<table\b).)*?)</table>", flags=re.S | re.I
    )
    for _ in range(10):
        next_text, replaced = innermost_table_re.subn(_table_to_lines, text)
        text = next_text
        if not replaced:
            break
    text = re.sub(r"</?(?:table|thead|tbody|tfoot|tr|td|th)\b[^>]*>", "", text, flags=re.I)
    text = re.sub(r"<caption\b[^>]*>(.*?)</caption>", r"<b>\1</b>\n", text, flags=re.S | re.I)

    # <ol> / <ul> / <li> 由内向外迭代展平（完整支持多层嵌套列表，无残留标签）
    def _format_list_item(raw_item: str, prefix: str) -> str:
        cleaned = raw_item.strip()
        if "\n" not in cleaned:
            return f"{prefix}{cleaned}"
        sub_lines = [line for line in cleaned.splitlines() if line.strip()]
        if not sub_lines:
            return prefix.rstrip()
        formatted = [f"{prefix}{sub_lines[0]}"]
        for sub in sub_lines[1:]:
            formatted.append(f"  {sub}")
        return "\n".join(formatted)

    def _ol_to_lines(match: re.Match) -> str:
        items = re.findall(r"<li\b[^>]*>(.*?)</li>", match.group(1), flags=re.S | re.I)
        if not items:
            return "\n" + match.group(1).strip() + "\n"
        body = "\n".join(
            _format_list_item(item, f"{idx}. ") for idx, item in enumerate(items, start=1)
        )
        return f"\n{body}\n"

    def _ul_to_lines(match: re.Match) -> str:
        items = re.findall(r"<li\b[^>]*>(.*?)</li>", match.group(1), flags=re.S | re.I)
        if not items:
            return "\n" + match.group(1).strip() + "\n"
        body = "\n".join(_format_list_item(item, "• ") for item in items)
        return f"\n{body}\n"

    innermost_ol_re = re.compile(
        r"<ol\b[^>]*>((?:(?!<(?:ol|ul)\b).)*?)</ol>", flags=re.S | re.I
    )
    innermost_ul_re = re.compile(
        r"<ul\b[^>]*>((?:(?!<(?:ol|ul)\b).)*?)</ul>", flags=re.S | re.I
    )
    for _ in range(20):
        text, rep_ol = innermost_ol_re.subn(_ol_to_lines, text)
        text, rep_ul = innermost_ul_re.subn(_ul_to_lines, text)
        if not rep_ol and not rep_ul:
            break
    text = re.sub(r"<li\b[^>]*>(.*?)</li>", r"• \1\n", text, flags=re.S | re.I)
    text = re.sub(r"</?(?:ol|ul|li)\b[^>]*>", "", text, flags=re.I)

    # <details> 由内向外降级（兼容带属性 <summary ...> 以及无 <summary> 与嵌套 <details>）
    innermost_details_summary_re = re.compile(
        r"<details\b[^>]*>\s*<summary\b[^>]*>(.*?)</summary>\s*((?:(?!<details\b).)*?)</details>",
        flags=re.S | re.I,
    )
    innermost_details_plain_re = re.compile(
        r"<details\b[^>]*>((?:(?!<details\b).)*?)</details>",
        flags=re.S | re.I,
    )
    for _ in range(10):
        text, rep1 = innermost_details_summary_re.subn(
            r"<b>\1</b>\n<blockquote expandable>\2</blockquote>\n", text
        )
        text, rep2 = innermost_details_plain_re.subn(
            r"<blockquote expandable>\1</blockquote>\n", text
        )
        if not rep1 and not rep2:
            break
    text = re.sub(r"<summary\b[^>]*>(.*?)</summary>", r"<b>\1</b>\n", text, flags=re.S | re.I)

    text = re.sub(r"<figcaption\b[^>]*>(.*?)</figcaption>", r"<i>\1</i>\n", text, flags=re.S | re.I)
    text = re.sub(r"<figure\b[^>]*>(.*?)</figure>", r"\1\n", text, flags=re.S | re.I)
    text = re.sub(r"<aside\b[^>]*>(.*?)</aside>", r"<blockquote>\1</blockquote>\n", text, flags=re.S | re.I)
    text = re.sub(r"<h[1-6]\b[^>]*>(.*?)</h[1-6]>", r"<b>\1</b>\n", text, flags=re.S | re.I)
    text = re.sub(r"<footer\b[^>]*>(.*?)</footer>", r"<i>\1</i>\n", text, flags=re.S | re.I)
    text = re.sub(r"<p\b[^>]*>(.*?)</p>", r"\1\n", text, flags=re.S | re.I)
    text = re.sub(r"<mark\b[^>]*>(.*?)</mark>", r"<b>\1</b>", text, flags=re.S | re.I)
    text = re.sub(r"<cite\b[^>]*>(.*?)</cite>", r"<i>\1</i>", text, flags=re.S | re.I)
    text = re.sub(r"<br\s*/?>", "\n", text, flags=re.I)
    text = re.sub(r"<hr\s*/?>", "\n", text, flags=re.I)

    # 剥离所有残留非白名单标签，保证产出 100% 合法经典 Telegram HTML
    def _strip_disallowed_tag(match: re.Match) -> str:
        is_closing = bool(match.group(1))
        tag_name = match.group(2).lower()
        if tag_name in _LEGACY_HTML_ALLOWED_TAGS:
            return match.group(0)
        if is_closing and tag_name in _LEGACY_HTML_BLOCK_BREAK_TAGS:
            return "\n"
        return ""

    text = _HTML_TAG_SCAN_PATTERN.sub(_strip_disallowed_tag, text)
    # 展平所有嵌套/孤立 blockquote（覆盖 <details> 内嵌 <blockquote> 或 <aside> 转换结果）
    text = _flatten_nested_blockquotes(text)
    text = re.sub(r"\n{3,}", "\n\n", text)
    return text.strip()


def is_telegram_rich_enabled(
    source: Optional[str] = None,
    *,
    notification_configs: Optional[Sequence[Any]] = None,
) -> bool:
    """
    判断目标 Telegram 渠道是否开启了 Rich Message：
    - 配置中明确匹配到对应 source（或未指定 source 时的已启用 Telegram 渠道）并关闭时返回 False；
    - 配置表为空或测试桩无法确认时，按默认开启策略返回 True。
    """
    configs = notification_configs
    if configs is None:
        try:
            from app.helper.service import ServiceConfigHelper

            configs = list(ServiceConfigHelper.get_notification_configs() or [])
        except Exception:  # pylint: disable=broad-exception-caught
            return True
    tg_configs = [
        conf
        for conf in configs
        if getattr(conf, "enabled", True)
        and str(getattr(conf, "type", "") or "").strip().lower() == "telegram"
    ]
    if not tg_configs:
        return True

    def _flag_enabled(conf: Any) -> bool:
        raw_cfg = getattr(conf, "config", None)
        if not isinstance(raw_cfg, dict):
            return True
        raw_val = raw_cfg.get("TELEGRAM_RICH_MESSAGE")
        if raw_val is None:
            return True
        if isinstance(raw_val, bool):
            return raw_val
        if isinstance(raw_val, (int, float)):
            return bool(raw_val)
        normalized = str(raw_val).strip().lower()
        return normalized not in {"0", "false", "no", "off", ""}

    source_name = str(source or "").strip()
    if source_name:
        for conf in tg_configs:
            if str(getattr(conf, "name", "") or "").strip() == source_name:
                return _flag_enabled(conf)
        return True
    return any(_flag_enabled(conf) for conf in tg_configs)


def build_inline_keyboard_dict(
    buttons: Optional[List[List[Dict[str, Any]]]],
    *,
    allow_extended: bool = True,
) -> Optional[Dict[str, Any]]:
    """
    将内部按钮矩阵序列化为 Telegram ``InlineKeyboardMarkup`` JSON 字典。

    支持：
    - 标准字段：``text``、``callback_data``、``url``、``web_app``、``switch_inline_query``、
      ``switch_inline_query_current_chat``；
    - Bot API 9.4+/10.x 扩展字段（``allow_extended=True`` 时透传）：
      ``style``（primary/success/danger）、``copy_text``、``icon_custom_emoji_id``、``disabled``。
    """
    if not buttons:
        return None
    keyboard: List[List[Dict[str, Any]]] = []
    for row in buttons:
        out_row: List[Dict[str, Any]] = []
        for button in row:
            if not isinstance(button, dict) or not button.get("text"):
                continue
            item: Dict[str, Any] = {"text": str(button["text"])}
            if button.get("url"):
                raw_url = str(button["url"]).strip()
                if not _is_safe_button_url(raw_url):
                    continue
                item["url"] = raw_url
            elif button.get("copy_text") is not None:
                if not allow_extended:
                    # 旧服务端不支持 copy_text；若有备用 callback_data 则回退，否则跳过该按钮
                    if button.get("callback_data"):
                        item["callback_data"] = str(button["callback_data"])
                    else:
                        continue
                else:
                    raw_copy = button["copy_text"]
                    copy_str = (
                        str(raw_copy.get("text") or "")
                        if isinstance(raw_copy, dict)
                        else str(raw_copy)
                    ).strip()[:256]
                    if not copy_str:
                        continue
                    item["copy_text"] = {"text": copy_str}
            elif button.get("disabled") and allow_extended:
                item["disabled"] = {}
            elif button.get("callback_data") is not None:
                item["callback_data"] = str(button["callback_data"])
            elif button.get("switch_inline_query_current_chat") is not None:
                item["switch_inline_query_current_chat"] = str(
                    button["switch_inline_query_current_chat"]
                )
            elif button.get("switch_inline_query") is not None:
                item["switch_inline_query"] = str(button["switch_inline_query"])
            else:
                continue

            if allow_extended:
                style = str(button.get("style") or "").strip().lower()
                if style in VALID_INLINE_BUTTON_STYLES:
                    item["style"] = style
                icon_emoji = button.get("icon_custom_emoji_id")
                if icon_emoji:
                    item["icon_custom_emoji_id"] = str(icon_emoji)
            out_row.append(item)
        if out_row:
            keyboard.append(out_row)
    return {"inline_keyboard": keyboard} if keyboard else None

import asyncio
import html as html_utils
import json
import re
import threading
import time
from pathlib import Path
from types import SimpleNamespace
from typing import Any, Callable, Dict, List, Optional, Tuple, Union
from urllib.parse import quote

from requests.exceptions import RequestException

from app.modules.telegram.compat import ensure_urllib3_header_param_compat

# Must run before importing pyTelegramBotAPI.
ensure_urllib3_header_param_compat()

from telebot import TeleBot, apihelper  # noqa: E402
from telebot.types import (  # noqa: E402
    BotCommand,
    InlineKeyboardMarkup,
    InlineKeyboardButton,
    InputMediaPhoto,
)
try:
    from telebot.types import CopyTextButton  # noqa: E402
except ImportError:
    CopyTextButton = None
try:
    from telebot.types import ForceReply  # noqa: E402
except ImportError:
    ForceReply = None
from telegramify_markdown import standardize, telegramify  # noqa: E402
try:
    from telegramify_markdown import entities_to_markdownv2  # noqa: E402
except ImportError:
    entities_to_markdownv2 = None
try:
    from telegramify_markdown.content import ContentTypes, File, Photo, Text  # noqa: E402
except ImportError:
    from telegramify_markdown.type import ContentTypes, File, Photo, Text  # noqa: E402

from app.core.config import settings  # noqa: E402
from app.core.context import MediaInfo, Context  # noqa: E402
from app.core.metainfo import MetaInfo  # noqa: E402
from app.helper.image import ImageHelper  # noqa: E402
from app.helper.thread import ThreadHelper  # noqa: E402
from app.log import logger  # noqa: E402
from app.modules.telegram.rich import (  # noqa: E402
    VALID_INLINE_BUTTON_STYLES,
    build_inline_keyboard_dict,
    build_medias_rich_message,
    build_rich_message,
    build_torrents_rich_message,
    detect_image_meta,
    downgrade_rich_buttons_in_segment,
    downgrade_rich_html_to_legacy_html,
    embed_buttons_into_rich_message,
    split_rich_message_payload,
    strip_rich_message_media,
)
from app.schemas import ImmediateException  # noqa: E402
from app.utils.common import retry  # noqa: E402
from app.utils.http import RequestUtils  # noqa: E402
from app.utils.string import StringUtils  # noqa: E402


TELEGRAM_PARSE_MODE_MARKDOWN = "MarkdownV2"
TELEGRAM_PARSE_MODE_HTML = "HTML"
TELEGRAM_PARSE_MODE_ALIASES = {
    "markdownv2": TELEGRAM_PARSE_MODE_MARKDOWN,
    "mdv2": TELEGRAM_PARSE_MODE_MARKDOWN,
    "html": TELEGRAM_PARSE_MODE_HTML,
}
# 服务端未给出重试时间时使用的默认冷却秒数
TELEGRAM_RATE_LIMIT_DEFAULT_SECONDS = 60.0
# 最终发送与编辑在 429 冷却期内允许等待的累计上限，单位为秒；超过上限直接失败，避免无界阻塞
TELEGRAM_RATE_LIMIT_MAX_WAIT_SECONDS = 60.0
# 单次发送或编辑在等待预算内最多因 429 重试的次数
TELEGRAM_RATE_LIMIT_MAX_RETRIES = 2
# 持续限流期间日志输出间隔，单位为秒
TELEGRAM_RATE_LIMIT_LOG_INTERVAL_SECONDS = 60.0
# 当自建 Bot API 明确返回 404 不支持 Rich Message 时的熔断冷却时长（秒）
TELEGRAM_RICH_UNSUPPORTED_COOLDOWN_SECONDS = 600.0
_TELEGRAM_RETRY_AFTER_PATTERN = re.compile(r"retry\s+after\s+(\d+)", re.IGNORECASE)
_TELEGRAM_DEFAULT_API_URL = "https://api.telegram.org/bot{0}/{1}"
_TELEGRAM_DEFAULT_FILE_URL = "https://api.telegram.org/file/bot{0}/{1}"
_TELEGRAM_BOT_URL_PATTERN = re.compile(r"/bot([^/]+)/([^/?#]+)$")
_TELEGRAM_HTML_TOKEN_PATTERN = re.compile(r"(<[^>]+>|&[a-zA-Z0-9#]+;|[^<&]+|[<&])")
_TELEGRAM_HTML_VOID_TAGS = frozenset({"br", "hr", "img", "input", "meta", "link"})

# 按 Bot Token 隔离的传输配置表，避免多个 Telegram 实例互相覆盖全局 apihelper.API_URL/FILE_URL/proxy
_TOKEN_TRANSPORT_LOCK = threading.RLock()
_TOKEN_TRANSPORT_CONFIGS: Dict[str, Dict[str, Any]] = {}


def _resolve_transport_request(
    request_url: str,
    proxies: Any,
) -> tuple[str, Any]:
    """根据请求 URL 中的 Bot Token 映射到该实例专属的 API 地址和代理配置。"""
    match = _TELEGRAM_BOT_URL_PATTERN.search(request_url or "")
    if not match:
        return request_url, proxies
    token, method_name = match.group(1), match.group(2)
    with _TOKEN_TRANSPORT_LOCK:
        cfg = _TOKEN_TRANSPORT_CONFIGS.get(token)
    if not cfg:
        return request_url, proxies
    api_url_template = cfg.get("api_url") or _TELEGRAM_DEFAULT_API_URL
    return api_url_template.format(token, method_name), cfg.get("proxy")


def _isolated_telegram_request_sender(
    method: str,
    request_url: str,
    params: Any = None,
    files: Any = None,
    timeout: Any = None,
    proxies: Any = None,
):
    """TeleBot 自定义请求发送器，按 Token 隔离各实例 API_URL 与代理。"""
    resolved_url, resolved_proxies = _resolve_transport_request(request_url, proxies)
    return apihelper._get_req_session().request(  # pylint: disable=protected-access
        method,
        resolved_url,
        params=params,
        files=files,
        timeout=timeout,
        proxies=resolved_proxies,
    )


class RetryException(Exception):
    """
    Telegram 消息发送重试异常。
    """

    pass


class _TelegramRateLimitError(ImmediateException):
    """
    Telegram 返回 429 限流响应，须立即终止通用重试并交由有界冷却等待策略处理。
    """

    def __init__(self, message: str, retry_after: Optional[float] = None):
        super().__init__(message)
        self.retry_after = retry_after


class _PhotoUploadFailed(Exception):
    """图片被 Telegram 明确拒绝，调用方应立即回退而不重试上传。"""


class _ExtendedButtonRejectedError(ImmediateException):
    """旧版 Bot API 拒收按钮扩展字段（style/copy_text/disabled），须立即剥离扩展属性重试。"""


def _is_rate_limit_error(err: Exception) -> bool:
    """
    判断异常是否为 Telegram HTTP 429 Too Many Requests 限流错误。
    """
    if isinstance(err, _TelegramRateLimitError):
        return True
    if getattr(err, "error_code", None) == 429:
        return True
    response = getattr(err, "response", None) or getattr(err, "result", None)
    if response is not None and getattr(response, "status_code", None) == 429:
        return True
    result_json = getattr(err, "result_json", None)
    if isinstance(result_json, dict) and result_json.get("error_code") == 429:
        return True
    message = str(err)
    lowered = message.lower()
    return (
        "too many requests" in lowered
        or "error code: 429" in lowered
        or ("429" in lowered and "retry after" in lowered)
    )


def _extract_retry_after_seconds(err: Exception) -> float:
    """
    从 Telegram 429 异常中提取 retry_after 冷却秒数，缺失或无效时回退默认值。
    """
    if isinstance(err, _TelegramRateLimitError) and err.retry_after and err.retry_after > 0:
        return float(err.retry_after)
    result_json = getattr(err, "result_json", None)
    if isinstance(result_json, dict):
        params = result_json.get("parameters")
        if isinstance(params, dict):
            raw = params.get("retry_after")
            try:
                value = float(raw)
                if value > 0:
                    return value
            except (TypeError, ValueError):
                pass
    response = getattr(err, "response", None) or getattr(err, "result", None)
    headers = getattr(response, "headers", None) if response is not None else None
    if headers:
        raw = headers.get("Retry-After") or headers.get("retry-after")
        try:
            value = float(raw)
            if value > 0:
                return value
        except (TypeError, ValueError):
            pass
    match = _TELEGRAM_RETRY_AFTER_PATTERN.search(str(err))
    if match:
        try:
            value = float(match.group(1))
            if value > 0:
                return value
        except (TypeError, ValueError):
            pass
    return TELEGRAM_RATE_LIMIT_DEFAULT_SECONDS


def _parse_bool_flag(value: Any, default: bool = False) -> bool:
    """将配置中的布尔值或字符串安全转换为 bool。"""
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    normalized = str(value).strip().lower()
    if normalized in {"1", "true", "yes", "on"}:
        return True
    if normalized in {"0", "false", "no", "off", ""}:
        return False
    return default


def _is_rich_method_unsupported_error(err: Exception) -> bool:
    """判断异常是否为服务端/网关不支持 sendRichMessage 或 rich_message（含 404/501/明确拒绝）。"""
    if getattr(err, "error_code", None) in {404, 501}:
        return True
    response = getattr(err, "response", None) or getattr(err, "result", None)
    if response is not None and getattr(response, "status_code", None) in {404, 501}:
        return True
    result_json = getattr(err, "result_json", None)
    if isinstance(result_json, dict) and result_json.get("error_code") in {404, 501}:
        return True
    lowered = str(err).lower()
    if any(
        token in lowered
        for token in (
            "method not found",
            "unknown method",
            "not implemented",
            "error code: 404",
            "error code: 501",
            "bot_rich_messages",
        )
    ):
        return True
    if any(token in lowered for token in ("rich_message", "sendrichmessage", "rich message")):
        return any(
            reason in lowered
            for reason in ("not supported", "unsupported", "not allowed", "disabled", "premium")
        )
    return False


def _is_extended_button_rejected_error(err: Exception) -> bool:
    """判断异常是否为旧版 Bot API 拒收 InlineKeyboardButton 新字段（style/copy_text/disabled）。"""
    lowered = str(err).lower()
    return any(
        token in lowered
        for token in (
            "inline keyboard button",
            "copy_text",
            "button style",
            "button_style",
            "unknown field \"style\"",
            "icon_custom_emoji_id",
            "disabledbutton",
        )
    )


class _DictMarkup:
    """兼容 TeleBot reply_markup 序列化的原始 JSON 字典包装器（用于支持 disabled 等新字段）。"""

    def __init__(self, payload: Dict[str, Any]):
        self._payload = payload

    def to_dict(self) -> Dict[str, Any]:
        """返回原始 markup 字典。"""
        return self._payload

    def to_json(self) -> str:
        """返回 Telegram API 所需的 JSON 字符串。"""
        return json.dumps(self._payload, ensure_ascii=False)


class Telegram:
    """
    Telegram 消息客户端，负责发送、编辑、接收和转发 Telegram 消息。
    """

    _ds_url = (
        f"http://127.0.0.1:{settings.PORT}/api/v1/message?token={settings.API_TOKEN}"
    )
    _typing_interval_seconds = 5
    _typing_initial_delay_seconds = 1
    _typing_max_duration_seconds = 10 * 60
    _typing_command_max_duration_seconds = 30
    _typing_callback_max_duration_seconds = 60

    def __init__(
            self,
            TELEGRAM_TOKEN: Optional[str] = None,
            TELEGRAM_CHAT_ID: Optional[str] = None,
            **kwargs,
    ):
        """
        初始化参数
        """
        # 即使配置不完整也保留基础属性，便于测试和未启用实例安全调用发送方法。
        self._telegram_token = TELEGRAM_TOKEN
        self._telegram_chat_id = TELEGRAM_CHAT_ID
        self._polling_thread = None
        # 是否启用 Telegram Bot API 10.1+ 官方 Rich Message（支持自动降级回经典模式）
        self._rich_message_enabled = _parse_bool_flag(
            kwargs.get("TELEGRAM_RICH_MESSAGE"), default=False
        )
        self._rich_message_disabled_until: float = 0.0
        # 实例级 API/文件地址与代理配置，绝不覆写全局 apihelper 属性导致多实例互相污染；
        # 使用显式前缀拼接，保留反向代理子路径（避免 urljoin("/bot...") 吞掉子路径）
        api_url = str(kwargs.get("API_URL") or "").strip()
        if api_url:
            base = api_url.rstrip("/")
            self._api_url = f"{base}/bot{{0}}/{{1}}"
            self._file_url = f"{base}/file/bot{{0}}/{{1}}"
            self._proxy = None
        else:
            self._api_url = _TELEGRAM_DEFAULT_API_URL
            self._file_url = _TELEGRAM_DEFAULT_FILE_URL
            self._proxy = settings.PROXY
        # 同一用户可与多个机器人交互；会话映射和 typing 生命周期必须按渠道隔离。
        self._bot: Optional[TeleBot] = None
        self._bot_username: Optional[str] = None
        self._callback_handlers: Dict[str, Callable] = {}
        self._user_chat_mapping: Dict[str, str] = {}
        self._typing_tasks: Dict[str, threading.Thread] = {}
        self._typing_stop_flags: Dict[str, threading.Event] = {}
        self._typing_lock = threading.RLock()
        self._rate_limit_lock = threading.RLock()
        self._chat_rate_limit_until: Dict[str, float] = {}
        self._chat_rate_limit_skipped: Dict[str, int] = {}
        self._chat_rate_limit_last_log: Dict[str, float] = {}
        if not TELEGRAM_TOKEN or not TELEGRAM_CHAT_ID:
            logger.error("Telegram配置不完整！")
            return
        # 初始化机器人
        if self._telegram_token and self._telegram_chat_id:
            with _TOKEN_TRANSPORT_LOCK:
                _TOKEN_TRANSPORT_CONFIGS[self._telegram_token] = {
                    "api_url": self._api_url,
                    "file_url": self._file_url,
                    "proxy": self._proxy,
                }
                if getattr(apihelper, "CUSTOM_REQUEST_SENDER", None) is None:
                    apihelper.CUSTOM_REQUEST_SENDER = _isolated_telegram_request_sender
            # bot
            _bot = TeleBot(self._telegram_token, parse_mode=TELEGRAM_PARSE_MODE_MARKDOWN)
            # 记录句柄
            self._bot = _bot
            # 获取并存储bot用户名用于@检测
            try:
                bot_info = _bot.get_me()
                self._bot_username = bot_info.username
                logger.info(f"Telegram bot用户名: @{self._bot_username}")
            except Exception as e:
                logger.error(f"获取bot信息失败: {e}")
                self._bot_username = None

            # 标记渠道来源
            if kwargs.get("name"):
                # URL encode the source name to handle special characters
                encoded_name = quote(kwargs.get("name"), safe="")
                self._ds_url = f"{self._ds_url}&source={encoded_name}"

            @_bot.message_handler(commands=["start", "help"])
            def send_welcome(message):
                _bot.reply_to(
                    message,
                    "温馨提示：直接发送名称或`订阅`+名称，搜索或订阅电影、电视剧",
                )

            @_bot.message_handler(content_types=[
                "text", "photo", "video", "document", "animation",
                "audio", "voice", "sticker", "video_note",
            ], func=lambda message: True)
            def echo_all(message):
                # Check if we should process this message
                if self._should_process_message(message):
                    payload = self._serialize_update_payload(message)
                    if not payload:
                        logger.warn("Telegram消息序列化失败，跳过转发")
                        return
                    # 被忽略的群聊消息不能改变用户下一条通知的投递位置。
                    self._update_user_chat_mapping(message.from_user.id, message.chat.id)
                    response = RequestUtils(timeout=15).post_res(
                        self._ds_url, json=payload
                    )
                    if not response or response.status_code >= 400:
                        logger.warn("Telegram消息转发失败")

            @_bot.callback_query_handler(func=lambda call: True)
            def callback_query(call):
                """
                处理按钮点击回调
                """
                chat_id = None
                try:
                    # Update user-chat mapping for callbacks too
                    chat_id = call.message.chat.id
                    self._update_user_chat_mapping(
                        call.from_user.id, chat_id
                    )

                    # 解析回调数据
                    callback_data = call.data
                    user_id = str(call.from_user.id)

                    logger.info(f"收到按钮回调：{callback_data}，用户：{user_id}")

                    # 发送回调数据给主程序处理
                    callback_json = {
                        "callback_query": {
                            "id": call.id,
                            "from": call.from_user.to_dict(),
                            "message": {
                                "message_id": call.message.message_id,
                                "chat": {
                                    "id": chat_id,
                                },
                            },
                            "data": callback_data,
                        }
                    }

                    # 先确认回调，避免用户看到loading状态
                    _bot.answer_callback_query(call.id)

                    # 发送给主程序处理
                    response = RequestUtils(timeout=15).post_res(
                        self._ds_url, json=callback_json
                    )
                    if not response or response.status_code >= 400:
                        logger.warn("Telegram按钮回调转发失败")

                except Exception as err:
                    logger.error(f"处理按钮回调失败：{str(err)}")
                    _bot.answer_callback_query(call.id, "处理失败，请重试")

            def run_polling():
                """
                定义线程函数来运行 infinity_polling
                """
                try:
                    _bot.infinity_polling(long_polling_timeout=30, logger_level=None)
                except Exception as err:
                    logger.error(f"Telegram消息接收服务异常：{str(err)}")

            self._polling_thread = threading.Thread(target=run_polling, daemon=True)
            self._polling_thread.start()
            logger.info("Telegram消息接收服务启动")

    @property
    def bot(self):
        """
        获取Telegram Bot实例
        :return: TeleBot实例或None
        """
        return self._bot

    @property
    def bot_username(self) -> Optional[str]:
        """
        获取Bot用户名
        :return: Bot用户名或None
        """
        return self._bot_username

    def download_file(self, file_id: str) -> Optional[bytes]:
        """
        下载Telegram文件
        :param file_id: 文件ID
        :return: 文件字节数据
        """
        if not self._bot:
            return None
        try:
            file_info = self._bot.get_file(file_id)
            file_url = self._file_url.format(
                self._telegram_token, file_info.file_path
            )
            resp = RequestUtils(
                proxies=self._proxy, timeout=30
            ).get_res(file_url)
            if resp and resp.content:
                logger.info(
                    "Telegram文件下载成功: file_id=%s, file_path=%s, content_bytes=%s",
                    file_id,
                    file_info.file_path,
                    len(resp.content),
                )
                return resp.content
            logger.warn(
                "Telegram文件下载失败: file_id=%s, file_path=%s, file_url=%s, proxy_enabled=%s",
                file_id,
                getattr(file_info, "file_path", None),
                file_url,
                bool(self._proxy),
            )
        except Exception as e:
            logger.error(f"下载Telegram文件失败: {e}")
        return None

    @staticmethod
    def _telegramify_item_text(item: Text) -> str:
        """将 telegramify 文本片段转换为 Telegram MarkdownV2 字符串。"""
        if entities_to_markdownv2:
            return entities_to_markdownv2(item.text, item.entities)
        return standardize(item.text)

    @staticmethod
    def _telegramify_item_caption(item: Text | File | Photo) -> str:
        """将 telegramify 文本或媒体片段转换为 Telegram MarkdownV2 caption。"""
        if isinstance(item, Text):
            return Telegram._telegramify_item_text(item)
        if entities_to_markdownv2:
            return entities_to_markdownv2(item.caption_text, item.caption_entities)
        return standardize(item.caption_text)

    @staticmethod
    def _normalize_parse_mode(parse_mode: Optional[str] = None) -> str:
        """规范化 Telegram 消息格式类型。"""
        if not parse_mode:
            return TELEGRAM_PARSE_MODE_MARKDOWN
        return TELEGRAM_PARSE_MODE_ALIASES.get(
            str(parse_mode).strip().lower(), TELEGRAM_PARSE_MODE_MARKDOWN
        )

    @staticmethod
    def _is_html_parse_mode(parse_mode: Optional[str] = None) -> bool:
        """判断本次发送是否使用 Telegram HTML 格式。"""
        return Telegram._normalize_parse_mode(parse_mode) == TELEGRAM_PARSE_MODE_HTML

    @staticmethod
    def _format_title(title: Optional[str], parse_mode: Optional[str] = None) -> Optional[str]:
        """按 parse_mode 生成 Telegram 标题文本。"""
        if not title:
            return None
        if Telegram._is_html_parse_mode(parse_mode):
            return f"<b>{html_utils.escape(title).removesuffix(chr(10))}</b>"
        return f"**{standardize(title).removesuffix(chr(10))}**"

    @staticmethod
    def _format_link(label: str, link: str, parse_mode: Optional[str] = None) -> str:
        """按 parse_mode 生成 Telegram 链接文本。"""
        if Telegram._is_html_parse_mode(parse_mode):
            return (
                f'<a href="{html_utils.escape(link, quote=True)}">'
                f"{html_utils.escape(label)}</a>"
            )
        return f"[{label}]({link})"

    @staticmethod
    def _format_italic(text: str, parse_mode: Optional[str] = None) -> str:
        """按 parse_mode 生成 Telegram 斜体文本。"""
        if Telegram._is_html_parse_mode(parse_mode):
            return f"<i>{html_utils.escape(text)}</i>"
        return f"_{text}_"

    @staticmethod
    def _prepare_text(text: Optional[str], parse_mode: Optional[str] = None) -> Optional[str]:
        """按 parse_mode 生成 Telegram 可发送文本；经典 HTML 模式下自动兼容降级 Rich 专属标签。"""
        if not text:
            return None
        if Telegram._is_html_parse_mode(parse_mode):
            return downgrade_rich_html_to_legacy_html(text)
        return standardize(text)

    @staticmethod
    def _split_plain_text(text: str, limit: int, first_limit: Optional[int] = None) -> List[str]:
        """按 Telegram 长度限制拆分普通文本（支持首块独立限额）。"""
        if not text:
            return []
        if limit <= 0:
            return [text]
        chunks = []
        remaining = text
        while remaining:
            current_limit = first_limit if (not chunks and first_limit and first_limit > 0) else limit
            if len(remaining) <= current_limit:
                chunks.append(remaining)
                break
            split_at = remaining.rfind("\n", 0, current_limit)
            if split_at <= 0:
                split_at = current_limit
            chunks.append(remaining[:split_at])
            remaining = remaining[split_at:].lstrip("\n")
        return chunks

    @staticmethod
    def _split_html_text(text: str, limit: int, first_limit: Optional[int] = None) -> List[str]:
        """
        标签闭合感知的 Telegram HTML 分段：确保每个分块均具备完整成对的开闭标签、
        不截断 HTML 标签或字符实体，并严格遵守单块字符长度上限。
        """
        if not text:
            return []
        if limit <= 0:
            return [text]

        tokens = _TELEGRAM_HTML_TOKEN_PATTERN.findall(text)
        chunks: List[str] = []
        open_tags: List[tuple[str, str]] = []
        current_parts: List[str] = []
        current_len = 0

        def _closing_suffix() -> str:
            return "".join(f"</{tag_name}>" for tag_name, _ in reversed(open_tags))

        def _opening_prefix() -> str:
            return "".join(raw_tag for _, raw_tag in open_tags)

        def _active_limit() -> int:
            return first_limit if (not chunks and first_limit and first_limit > 0) else limit

        def _flush_chunk() -> None:
            nonlocal current_parts, current_len
            if not current_parts:
                return
            chunk_text = "".join(current_parts) + _closing_suffix()
            if chunk_text:
                chunks.append(chunk_text)
            prefix = _opening_prefix()
            current_parts = [prefix] if prefix else []
            current_len = len(prefix)

        for token in tokens:
            if token.startswith("<") and token.endswith(">"):
                tag_match = re.match(r"^<\s*(/?)\s*([a-zA-Z][a-zA-Z0-9-]*)", token)
                is_closing = bool(tag_match and tag_match.group(1) == "/")
                tag_name = tag_match.group(2).lower() if tag_match else ""
                is_self_closing = token.endswith("/>") or tag_name in _TELEGRAM_HTML_VOID_TAGS

                if is_closing and tag_name:
                    # 闭合标签直接追加入当前块（预留空间已为其保留）
                    current_parts.append(token)
                    current_len += len(token)
                    for idx in range(len(open_tags) - 1, -1, -1):
                        if open_tags[idx][0] == tag_name:
                            open_tags.pop(idx)
                            break
                elif tag_name and not is_self_closing:
                    extra_close_len = len(f"</{tag_name}>")
                    reserved = len(_closing_suffix()) + extra_close_len
                    if current_parts and current_len + len(token) + reserved > _active_limit():
                        _flush_chunk()
                    current_parts.append(token)
                    current_len += len(token)
                    open_tags.append((tag_name, token))
                else:
                    reserved = len(_closing_suffix())
                    if current_parts and current_len + len(token) + reserved > _active_limit():
                        _flush_chunk()
                    current_parts.append(token)
                    current_len += len(token)
                continue

            if token.startswith("&") and token.endswith(";"):
                reserved = len(_closing_suffix())
                if current_parts and current_len + len(token) + reserved > _active_limit():
                    _flush_chunk()
                current_parts.append(token)
                current_len += len(token)
                continue

            # 普通文本：优先在换行处切分，必要时按可用预算安全切分
            remaining = token
            while remaining:
                reserved = len(_closing_suffix())
                available = _active_limit() - current_len - reserved
                if available <= 0:
                    if current_parts and "".join(current_parts) != _opening_prefix():
                        _flush_chunk()
                        available = _active_limit() - current_len - len(_closing_suffix())
                    if available <= 0:
                        # 极端超深标签嵌套保护，避免死循环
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
                _flush_chunk()

        if current_parts and ("".join(current_parts) != _opening_prefix() or not chunks):
            chunk_text = "".join(current_parts) + _closing_suffix()
            if chunk_text:
                chunks.append(chunk_text)
        return chunks

    @staticmethod
    def _split_markdownv2_text(
        text: str,
        limit: int,
        first_limit: Optional[int] = None,
    ) -> List[str]:
        """按限额安全拆分已转义的 MarkdownV2 文本（支持首块独立限额），避免截断反斜杠转义对。"""
        if not text:
            return []
        if limit <= 0:
            return [text]
        chunks: List[str] = []
        remaining = text
        while remaining:
            current_limit = (
                first_limit
                if (not chunks and first_limit and first_limit > 0)
                else limit
            )
            if len(remaining) <= current_limit:
                chunks.append(remaining)
                break
            split_at = remaining.rfind("\n", 0, current_limit)
            if split_at <= 0:
                split_at = current_limit
            # 若切分点前有连续奇数个反斜杠，后退 1 字符避免把转义序列拆成两半
            backslash_count = 0
            pos = split_at - 1
            while pos >= 0 and remaining[pos] == "\\":
                backslash_count += 1
                pos -= 1
            if backslash_count % 2 == 1 and split_at > 1:
                split_at -= 1
            chunks.append(remaining[:split_at])
            remaining = remaining[split_at:].lstrip("\n")
        return chunks

    @staticmethod
    def _serialize_update_payload(message: Any) -> Optional[dict]:
        """
        将 Telegram Message 对象稳定序列化为 dict，避免 requests 的 json 参数再次包一层字符串。
        """
        try:
            if hasattr(message, "to_dict"):
                payload = message.to_dict()
            else:
                payload = getattr(message, "json", None) or message
            if isinstance(payload, str):
                payload = json.loads(payload)
            return payload if isinstance(payload, dict) else None
        except Exception as e:
            logger.error(f"序列化Telegram消息失败: {e}")
            return None

    def _update_user_chat_mapping(self, userid: int, chat_id: int) -> None:
        """
        更新用户与聊天的映射关系
        :param userid: 用户ID
        :param chat_id: 聊天ID
        """
        if userid and chat_id:
            self._user_chat_mapping[str(userid)] = str(chat_id)

    def _get_user_chat_id(self, userid: str) -> Optional[str]:
        """
        获取用户对应的聊天ID
        :param userid: 用户ID
        :return: 聊天ID或None
        """
        return self._user_chat_mapping.get(str(userid)) if userid else None

    def _should_process_message(self, message) -> bool:
        """
        判断是否应该处理这条消息
        :param message: Telegram消息对象
        :return: 是否处理
        """
        # 私聊消息总是处理
        if message.chat.type == "private":
            logger.debug(f"处理私聊消息：用户 {message.from_user.id}")
            return True

        # 消息内容：文本消息用 text，媒体消息的说明文字用 caption
        message_text = message.text or message.caption or ""

        # 群聊中的命令消息总是处理（以/开头）
        if message_text.startswith("/"):
            logger.debug(f"处理群聊命令消息：{message_text[:20]}...")
            return True

        # 群聊中检查是否@了机器人
        if message.chat.type in ["group", "supergroup"]:
            if not self._bot_username:
                # 如果没有获取到bot用户名，为了安全起见处理所有消息
                logger.debug("未获取到bot用户名，处理所有群聊消息")
                return True

            # 检查消息文本或说明文字中是否包含@bot_username
            if f"@{self._bot_username}" in message_text:
                logger.debug(f"检测到@{self._bot_username}，处理群聊消息")
                return True

            # 检查消息实体（文本消息用 entities，媒体消息用 caption_entities）
            entities = (message.entities if message.text is not None else message.caption_entities) or []
            for entity in entities:
                if entity.type == "mention":
                    # Telegram offset/length 基于 UTF-16 代码单元，需用字节编码处理含 emoji 的消息
                    mention_text = message_text.encode('utf-16-le')[
                        entity.offset * 2: (entity.offset + entity.length) * 2
                    ].decode('utf-16-le')
                    if mention_text == f"@{self._bot_username}":
                        logger.debug(
                            f"通过实体检测到@{self._bot_username}，处理群聊消息"
                        )
                        return True

            # 群聊中没有@机器人，不处理
            logger.debug(
                f"群聊消息未@机器人，跳过处理：{message_text[:30] if message_text else 'No text'}..."
            )
            return False

        # 其他类型的聊天默认处理
        logger.debug(f"处理其他类型聊天消息：{message.chat.type}")
        return True

    def get_state(self) -> bool:
        """
        获取状态
        """
        return self._bot is not None

    def _start_typing_task(
            self,
            chat_id: Union[str, int],
            max_duration_seconds: Optional[float] = None,
            initial_delay_seconds: Optional[float] = None,
    ) -> None:
        """
        启动持续发送正在输入状态的任务
        """
        chat_id_str = str(chat_id)
        # 如果已有任务在运行，先停止
        self._stop_typing_task(chat_id_str)

        # 使用独立 Event 避免同一 chat 新旧 typing 线程互相误改停止标记。
        stop_event = threading.Event()
        max_duration = max_duration_seconds or self._typing_max_duration_seconds
        initial_delay = (
            self._typing_initial_delay_seconds
            if initial_delay_seconds is None
            else max(initial_delay_seconds, 0)
        )

        def typing_worker():
            """延迟首发并定期发送 typing 状态的后台线程。"""
            started_at = time.monotonic()
            try:
                # Telegram 没有撤销 typing 的接口，短响应先等待一小段时间，
                # 避免回复已经发出后客户端仍残留几秒“正在输入”。
                if initial_delay and stop_event.wait(initial_delay):
                    return
                while not stop_event.is_set():
                    if time.monotonic() - started_at >= max_duration:
                        logger.warning(
                            "Telegram typing状态超过最大续期，自动停止: chat_id=%s",
                            chat_id_str,
                        )
                        break
                    try:
                        if self._bot:
                            self._bot.send_chat_action(chat_id, "typing")
                    except Exception as e:
                        logger.debug(f"发送typing状态失败: {e}")
                    # Telegram 客户端约 5-6 秒后会隐藏 typing，需要周期性续发。
                    stop_event.wait(self._typing_interval_seconds)
            finally:
                with self._typing_lock:
                    current = self._typing_tasks.get(chat_id_str)
                    if current is threading.current_thread():
                        self._typing_tasks.pop(chat_id_str, None)
                        self._typing_stop_flags.pop(chat_id_str, None)

        thread = threading.Thread(target=typing_worker, daemon=True)
        with self._typing_lock:
            self._typing_stop_flags[chat_id_str] = stop_event
            self._typing_tasks[chat_id_str] = thread
        thread.start()

    def _stop_typing_task(self, chat_id: Union[str, int]) -> None:
        """
        停止正在输入状态的任务
        """
        chat_id_str = str(chat_id)
        with self._typing_lock:
            stop_event = self._typing_stop_flags.pop(chat_id_str, None)
            task = self._typing_tasks.pop(chat_id_str, None)
        if stop_event:
            stop_event.set()
        if task and task.is_alive() and task is not threading.current_thread():
            task.join(timeout=1)

    def _stop_typing_if_needed(
            self, chat_id: Union[str, int], stop_typing: bool
    ) -> None:
        """
        按调用方要求停止 typing。
        typing 由消息处理状态统一收口，兼容显式要求立即停止的调用。
        """
        if stop_typing:
            self._stop_typing_task(chat_id)

    def start_typing(
            self,
            chat_id: Optional[Union[str, int]] = None,
            userid: Optional[Union[str, int]] = None,
    ) -> bool:
        """
        外部链路主动启动 typing 状态。
        """
        if chat_id:
            target_chat_id = chat_id
        elif userid:
            target_chat_id = self._get_user_chat_id(str(userid)) or str(userid)
        else:
            target_chat_id = None
        target_chat_id = target_chat_id or (str(userid) if userid else None)
        if not target_chat_id:
            return False
        self._start_typing_task(target_chat_id)
        return True

    def stop_typing(
            self,
            chat_id: Optional[Union[str, int]] = None,
            userid: Optional[Union[str, int]] = None,
    ) -> bool:
        """
        外部链路主动停止 typing 状态。
        """
        if chat_id:
            target_chat_id = chat_id
        elif userid:
            target_chat_id = self._get_user_chat_id(str(userid)) or str(userid)
        else:
            target_chat_id = None
        target_chat_id = target_chat_id or (str(userid) if userid else None)
        if not target_chat_id:
            return False
        self._stop_typing_task(target_chat_id)
        return True

    @property
    def rich_message_enabled(self) -> bool:
        """当前实例是否启用了 Telegram 官方 Rich Message。"""
        return bool(getattr(self, "_rich_message_enabled", False))

    def _is_rich_message_active(self) -> bool:
        """判断当前是否应尝试发送/编辑官方 Rich Message（含 404 熔断冷却检查）。"""
        if not getattr(self, "_rich_message_enabled", False):
            return False
        disabled_until = getattr(self, "_rich_message_disabled_until", 0.0)
        if disabled_until > 0.0:
            if time.monotonic() < disabled_until:
                return False
            self._rich_message_disabled_until = 0.0
        return bool(self._telegram_token)

    def _mark_rich_message_unsupported(self, err: Exception) -> None:
        """服务端返回 404 不支持 Rich Message 时记录冷却，避免频繁无效探测。"""
        self._rich_message_disabled_until = (
            time.monotonic() + TELEGRAM_RICH_UNSUPPORTED_COOLDOWN_SECONDS
        )
        logger.warning(
            "Telegram 服务端不支持 Rich Message API，将在 %d 秒内自动降级为传统格式：%s",
            int(TELEGRAM_RICH_UNSUPPORTED_COOLDOWN_SECONDS),
            err,
        )

    @staticmethod
    def _wrap_api_message_result(result: Any, fallback_chat_id: Union[str, int]) -> Any:
        """将 Bot API 返回的 JSON 字典包装为带 message_id 与 chat.id 的兼容对象。"""
        if isinstance(result, dict):
            chat_data = result.get("chat")
            chat_id = (
                chat_data.get("id")
                if isinstance(chat_data, dict) and chat_data.get("id") is not None
                else fallback_chat_id
            )
            return SimpleNamespace(
                message_id=result.get("message_id"),
                chat=SimpleNamespace(id=chat_id),
                raw=result,
            )
        return result

    def _build_reply_markup_dict(
            self,
            buttons: Optional[List[List[dict]]] = None,
            force_reply: bool = False,
            *,
            allow_extended: bool = True,
    ) -> Optional[Dict[str, Any]]:
        """构造适用于 JSON/multipart 请求的 reply_markup 字典。"""
        if buttons:
            return build_inline_keyboard_dict(buttons, allow_extended=allow_extended)
        if force_reply:
            return {
                "force_reply": True,
                "selective": True,
                "input_field_placeholder": "请输入内容",
            }
        return None

    def _call_telegram_api(
            self,
            method_name: str,
            payload: Dict[str, Any],
            files: Optional[Dict[str, Tuple[str, bytes, str]]] = None,
    ) -> Any:
        """
        以标准 POST body（application/json 或 multipart/form-data）直接调用 Telegram Bot API。
        避免将大体积 rich_message JSON 塞入 URL query 引发 414 URI Too Long，并严格按 Token 隔离代理与 API_URL。
        """
        api_url = getattr(self, "_api_url", _TELEGRAM_DEFAULT_API_URL)
        request_url = api_url.format(self._telegram_token, method_name)
        proxies = getattr(self, "_proxy", None)
        timeout = (apihelper.CONNECT_TIMEOUT, apihelper.READ_TIMEOUT)
        session = apihelper._get_req_session()  # pylint: disable=protected-access

        if files:
            form_data: Dict[str, Any] = {}
            for key, value in payload.items():
                if value is None:
                    continue
                if isinstance(value, (dict, list)):
                    form_data[key] = json.dumps(value, ensure_ascii=False)
                elif isinstance(value, bool):
                    form_data[key] = "true" if value else "false"
                else:
                    form_data[key] = str(value)
            response = session.post(
                request_url,
                data=form_data,
                files=files,
                timeout=timeout,
                proxies=proxies,
            )
        else:
            clean_payload = {k: v for k, v in payload.items() if v is not None}
            response = session.post(
                request_url,
                json=clean_payload,
                timeout=timeout,
                proxies=proxies,
            )

        json_result = apihelper._check_result(method_name, response)  # pylint: disable=protected-access
        if json_result:
            return json_result.get("result")
        return None

    @staticmethod
    def _has_rich_media(
        rich_msg: Dict[str, Any],
        files: Optional[Dict[str, Tuple[str, bytes, str]]] = None,
    ) -> bool:
        """判断当前 Rich Message 分段是否包含附件、media 声明或内嵌图片标签。"""
        if files or rich_msg.get("media"):
            return True
        if re.search(r"<img\b", str(rich_msg.get("html") or ""), flags=re.IGNORECASE):
            return True
        if re.search(r"!\[[^\]]*\]\([^\)]+\)", str(rich_msg.get("markdown") or "")):
            return True
        return False

    def _send_rich_payload(
            self,
            chat_id: Union[str, int],
            rich_message: Dict[str, Any],
            files: Optional[Dict[str, Tuple[str, bytes, str]]] = None,
            buttons: Optional[List[List[dict]]] = None,
            force_reply: bool = False,
            reply_to_message_id: Optional[Union[str, int]] = None,
    ) -> Tuple[Optional[Any], bool]:
        """
        通过 Telegram Bot API 10.1+ ``sendRichMessage`` 发送富文本消息。

        返回 ``(result_obj_or_none, fallback_to_legacy)``：
        - 成功时返回 ``(message_obj, False)``；
        - 429 超出预算时返回 ``(None, False)``（避免继续回退传统接口重复轰炸限流会话）；
        - 服务端不支持或富文本被拒时返回 ``(None, True)`` 交由传统通道无缝兜底。
        """
        # Rich HTML 模式下优先将交互按钮以原生 <tg-button-row> 胶囊行直接嵌入气泡内部
        effective_rich = rich_message
        use_embedded_buttons = False
        if buttons and "html" in rich_message:
            effective_rich, use_embedded_buttons = embed_buttons_into_rich_message(
                rich_message, buttons, allow_extended=True
            )

        segments = split_rich_message_payload(effective_rich, files)
        sent_idx: set[int] = set()
        stripped_media_idx: set[int] = set()
        remaining_budget = TELEGRAM_RATE_LIMIT_MAX_WAIT_SECONDS
        rate_limit_retries = 0
        allow_extended_buttons = True
        ret = None

        while True:
            allowed, remaining_budget = self._wait_for_rate_limit(
                chat_id,
                operation="发送",
                remaining_budget=remaining_budget,
            )
            if not allowed:
                return None, False

            try:
                for idx in range(len(segments)):
                    if idx in sent_idx:
                        continue
                    while True:
                        seg_rich, seg_files = segments[idx]
                        current_markup = (
                            self._build_reply_markup_dict(
                                buttons=None if use_embedded_buttons else buttons,
                                force_reply=force_reply if not buttons else False,
                                allow_extended=allow_extended_buttons,
                            )
                            if idx == 0
                            else None
                        )
                        payload: Dict[str, Any] = {
                            "chat_id": chat_id,
                            "rich_message": seg_rich,
                        }
                        if current_markup:
                            payload["reply_markup"] = current_markup
                        if idx == 0 and reply_to_message_id:
                            payload["reply_parameters"] = {
                                "message_id": int(reply_to_message_id)
                            }
                        try:
                            raw_ret = self._call_telegram_api(
                                "sendRichMessage", payload, files=seg_files
                            )
                            break
                        except Exception as err:
                            if _is_rate_limit_error(err):
                                raise _TelegramRateLimitError(
                                    f"sendRichMessage 触发 429：{err}",
                                    retry_after=_extract_retry_after_seconds(err),
                                ) from err
                            if _is_rich_method_unsupported_error(err):
                                raise
                            # 1) 按钮扩展字段（style/copy_text/disabled）被拒时剥离扩展属性并写回当前及后续分段重试
                            if (
                                (buttons or "<tg-button" in str(seg_rich.get("html") or ""))
                                and allow_extended_buttons
                                and _is_extended_button_rejected_error(err)
                            ):
                                logger.warning(
                                    "Telegram Rich Message 按钮扩展字段被拒，剥离扩展样式重试：%s",
                                    err,
                                )
                                allow_extended_buttons = False
                                if use_embedded_buttons or "<tg-button" in str(seg_rich.get("html") or ""):
                                    segments[idx] = (
                                        downgrade_rich_buttons_in_segment(seg_rich, buttons),
                                        seg_files,
                                    )
                                    # 同步降级后续尚未发送的分段，避免后续分段再次命中按钮扩展被拒
                                    for rem_idx in range(idx + 1, len(segments)):
                                        rem_rich, rem_files = segments[rem_idx]
                                        segments[rem_idx] = (
                                            downgrade_rich_buttons_in_segment(rem_rich, buttons),
                                            rem_files,
                                        )
                                continue
                            # 2) 内嵌图片被拒时移除图片并写回 segments[idx]（防 429 重入又带图），与按钮降级可叠加生效
                            if idx not in stripped_media_idx and self._has_rich_media(seg_rich, seg_files):
                                logger.warning(
                                    "Telegram Rich Message 图片发送失败，移除图片重试富文本：%s",
                                    err,
                                )
                                stripped_media_idx.add(idx)
                                segments[idx] = (strip_rich_message_media(seg_rich), None)
                                continue
                            raise
                    ret = self._wrap_api_message_result(raw_ret, chat_id)
                    sent_idx.add(idx)
                return ret, False
            except _TelegramRateLimitError as rate_err:
                self._record_chat_rate_limit(chat_id, rate_err)
                if rate_limit_retries >= TELEGRAM_RATE_LIMIT_MAX_RETRIES:
                    logger.error(f"发送Telegram Rich消息触发429且已达重试上限: {rate_err}")
                    return None, False
                rate_limit_retries += 1
            except Exception as err:
                if _is_rate_limit_error(err):
                    self._record_chat_rate_limit(chat_id, err)
                    if rate_limit_retries >= TELEGRAM_RATE_LIMIT_MAX_RETRIES:
                        logger.error(f"发送Telegram Rich消息触发429且已达重试上限: {err}")
                        return None, False
                    rate_limit_retries += 1
                    continue
                if _is_rich_method_unsupported_error(err):
                    self._mark_rich_message_unsupported(err)
                else:
                    logger.warning(f"Telegram Rich Message 发送失败，自动降级为传统格式：{err}")
                # 若首块已发出一部分，不再用传统通道重复发整条消息
                return (ret, False) if sent_idx else (None, True)

    def _edit_rich_payload(
            self,
            chat_id: Union[str, int],
            message_id: Union[str, int],
            rich_message: Dict[str, Any],
            files: Optional[Dict[str, Tuple[str, bytes, str]]] = None,
            buttons: Optional[List[List[dict]]] = None,
    ) -> Tuple[Optional[bool], bool]:
        """
        通过 ``editMessageText(rich_message=...)`` 原地编辑 Rich Message。

        返回 ``(ok_or_none, fallback_to_legacy)``。
        """
        remaining_budget = TELEGRAM_RATE_LIMIT_MAX_WAIT_SECONDS
        rate_limit_retries = 0
        allow_extended_buttons = True
        stripped_media = False
        base_rich = rich_message
        current_files = files

        while True:
            allowed, remaining_budget = self._wait_for_rate_limit(
                chat_id,
                operation="编辑",
                remaining_budget=remaining_budget,
            )
            if not allowed:
                return False, False

            current_rich = base_rich
            embedded = False
            if buttons and "html" in base_rich:
                current_rich, embedded = embed_buttons_into_rich_message(
                    base_rich, buttons, allow_extended=allow_extended_buttons
                )

            payload: Dict[str, Any] = {
                "chat_id": str(chat_id),
                "message_id": int(message_id),
                "rich_message": current_rich,
            }
            if buttons and not embedded:
                markup = self._build_reply_markup_dict(
                    buttons=buttons, allow_extended=allow_extended_buttons
                )
                if markup:
                    payload["reply_markup"] = markup

            try:
                self._call_telegram_api("editMessageText", payload, files=current_files)
                return True, False
            except Exception as err:
                if self.__is_message_not_modified_error(err):
                    logger.debug(f"Telegram Rich消息内容未变化，跳过编辑：{err}")
                    return True, False
                if _is_rate_limit_error(err):
                    self._record_chat_rate_limit(chat_id, err)
                    if rate_limit_retries >= TELEGRAM_RATE_LIMIT_MAX_RETRIES:
                        logger.error(f"编辑Telegram Rich消息触发429且已达重试上限：{err}")
                        return False, False
                    rate_limit_retries += 1
                    continue
                if _is_rich_method_unsupported_error(err):
                    self._mark_rich_message_unsupported(err)
                    return None, True
                if (
                    (buttons or "<tg-button" in str(base_rich.get("html") or ""))
                    and allow_extended_buttons
                    and _is_extended_button_rejected_error(err)
                ):
                    logger.warning(
                        "Telegram Rich 编辑按钮扩展字段被拒，剥离扩展样式重试：%s",
                        err,
                    )
                    allow_extended_buttons = False
                    # 同步剥离正文/表格中内嵌的 <tg-button> 扩展属性（如 style="link"）
                    if "html" in base_rich and "<tg-button" in str(base_rich.get("html") or ""):
                        base_rich = downgrade_rich_buttons_in_segment(base_rich, buttons=None)
                    continue
                if not stripped_media and self._has_rich_media(base_rich, current_files):
                    logger.warning(
                        "Telegram Rich 图片编辑失败，移除图片重试富文本编辑：%s",
                        err,
                    )
                    stripped_media = True
                    base_rich = strip_rich_message_media(base_rich)
                    current_files = None
                    continue
                logger.debug(f"Telegram Rich消息编辑失败，回退传统编辑：{err}")
                return None, True

    def send_msg(
            self,
            title: str,
            text: Optional[str] = None,
            image: Optional[str] = None,
            userid: Optional[str] = None,
            link: Optional[str] = None,
            buttons: Optional[List[List[dict]]] = None,
            force_reply: bool = False,
            original_message_id: Optional[int] = None,
            original_chat_id: Optional[str] = None,
            disable_web_page_preview: Optional[bool] = None,
            stop_typing: bool = False,
            parse_mode: Optional[str] = None,
            rich_html: Optional[str] = None,
            rich_markdown: Optional[str] = None,
            torrent_link: Optional[str] = None,
    ) -> Optional[dict]:
        """
        发送Telegram消息
        :param title: 消息标题
        :param text: 消息内容
        :param image: 消息图片地址
        :param userid: 用户ID，如有则只发消息给该用户
        :param link: 跳转链接
        :param buttons: 按钮列表，格式：[[{"text": "按钮文本", "callback_data": "回调数据"}]]
        :param force_reply: 是否请求 Telegram 客户端强制回复
        :param original_message_id: 原消息ID，如果提供则编辑原消息
        :param original_chat_id: 原消息的聊天ID，编辑消息时需要
        :param disable_web_page_preview: 是否禁用链接预览
        :param stop_typing: 发送完成后是否立即停止 typing
        :param parse_mode: Telegram 消息格式类型，默认 MarkdownV2，可传 HTML
        :return: 包含 message_id, chat_id, success 的字典
        """
        if not self._telegram_token or not self._telegram_chat_id:
            return None

        raw_parse_mode = parse_mode
        parse_mode = self._normalize_parse_mode(parse_mode)
        # Determine target chat_id with improved logic using user mapping
        chat_id = self._determine_target_chat_id(userid, original_chat_id)
        if not title and not text and not rich_html and not rich_markdown:
            logger.warn("标题和内容不能同时为空")
            self._stop_typing_if_needed(chat_id, stop_typing)
            return {"success": False}

        try:
            _ = link
            # 启用官方 Rich Message 时优先走 sendRichMessage / editMessageText(rich_message=...)
            if self._is_rich_message_active():
                image_bytes = self.__process_image(image) if image else None
                rich_payload, rich_files = build_rich_message(
                    title=title,
                    text=text,
                    image_bytes=image_bytes,
                    parse_mode=raw_parse_mode,
                    rich_html=rich_html,
                    rich_markdown=rich_markdown,
                    torrent_link=torrent_link,
                )
                if original_message_id and original_chat_id:
                    if force_reply and not buttons:
                        sent, fallback = self._send_rich_payload(
                            chat_id=original_chat_id,
                            rich_message=rich_payload,
                            files=rich_files,
                            force_reply=True,
                            reply_to_message_id=original_message_id,
                        )
                        if not fallback:
                            self._stop_typing_if_needed(chat_id, stop_typing)
                            if sent and hasattr(sent, "message_id"):
                                return {
                                    "success": True,
                                    "message_id": sent.message_id,
                                    "chat_id": sent.chat.id if hasattr(sent, "chat") else chat_id,
                                }
                            return {"success": bool(sent)}
                    else:
                        edited, fallback = self._edit_rich_payload(
                            chat_id=original_chat_id,
                            message_id=original_message_id,
                            rich_message=rich_payload,
                            files=rich_files,
                            buttons=buttons,
                        )
                        if not fallback:
                            self._stop_typing_if_needed(chat_id, stop_typing)
                            return {
                                "success": bool(edited),
                                "message_id": original_message_id,
                                "chat_id": original_chat_id,
                            }
                else:
                    sent, fallback = self._send_rich_payload(
                        chat_id=chat_id,
                        rich_message=rich_payload,
                        files=rich_files,
                        buttons=buttons,
                        force_reply=force_reply,
                    )
                    if not fallback:
                        self._stop_typing_if_needed(chat_id, stop_typing)
                        if sent and hasattr(sent, "message_id"):
                            return {
                                "success": True,
                                "message_id": sent.message_id,
                                "chat_id": sent.chat.id if hasattr(sent, "chat") else chat_id,
                            }
                        return {"success": bool(sent)}

            # 未开启 Rich Message 或回退经典发送时，若仅提供了自定义 rich_html/rich_markdown，自动降级补齐正文
            if not title and not text:
                if rich_html:
                    text = rich_html
                    parse_mode = TELEGRAM_PARSE_MODE_HTML
                elif rich_markdown:
                    text = rich_markdown

            bold_title = self._format_title(title, parse_mode)
            if bold_title and text:
                caption = f"{bold_title}\n{text}"
            elif bold_title:
                caption = bold_title
            elif text:
                caption = text
            else:
                caption = ""

            # 创建按钮键盘
            reply_markup = None
            if buttons:
                reply_markup = self._create_inline_keyboard(buttons)
            elif force_reply and ForceReply:
                reply_markup = self._create_force_reply_markup()

            # 判断是编辑消息还是发送新消息
            if original_message_id and original_chat_id:
                if force_reply and reply_markup and not buttons:
                    sent = self.__send_request(
                        userid=original_chat_id,
                        image=image,
                        caption=caption,
                        reply_markup=reply_markup,
                        disable_web_page_preview=disable_web_page_preview,
                        parse_mode=parse_mode,
                        reply_to_message_id=original_message_id,
                    )
                    self._stop_typing_if_needed(chat_id, stop_typing)
                    if sent and hasattr(sent, "message_id"):
                        return {
                            "success": True,
                            "message_id": sent.message_id,
                            "chat_id": sent.chat.id if hasattr(sent, "chat") else chat_id,
                        }
                    elif sent:
                        return {"success": True}
                    return {"success": False}
                # 编辑消息
                result = self.__edit_message(
                    original_chat_id,
                    original_message_id,
                    caption,
                    buttons,
                    image,
                    disable_web_page_preview=disable_web_page_preview,
                    parse_mode=parse_mode,
                )
                self._stop_typing_if_needed(chat_id, stop_typing)
                return {
                    "success": bool(result),
                    "message_id": original_message_id,
                    "chat_id": original_chat_id,
                }
            else:
                # 发送新消息
                sent = self.__send_request(
                    userid=chat_id,
                    image=image,
                    caption=caption,
                    reply_markup=reply_markup,
                    buttons=buttons,
                    disable_web_page_preview=disable_web_page_preview,
                    parse_mode=parse_mode,
                )
                self._stop_typing_if_needed(chat_id, stop_typing)
                if sent and hasattr(sent, "message_id"):
                    return {
                        "success": True,
                        "message_id": sent.message_id,
                        "chat_id": sent.chat.id if hasattr(sent, "chat") else chat_id,
                    }
                elif sent:
                    return {"success": True}
                return {"success": False}

        except Exception as msg_e:
            logger.error(f"发送消息失败：{msg_e}")
            self._stop_typing_if_needed(chat_id, stop_typing)
            return {"success": False}

    @staticmethod
    def _create_force_reply_markup():
        if not ForceReply:
            return None
        try:
            return ForceReply(selective=True, input_field_placeholder="请输入内容")
        except TypeError:
            try:
                return ForceReply(selective=True)
            except TypeError:
                return ForceReply()

    def send_voice(
            self,
            voice_path: str,
            userid: Optional[str] = None,
            caption: Optional[str] = None,
            original_chat_id: Optional[str] = None,
            stop_typing: bool = False,
            parse_mode: Optional[str] = None,
    ) -> Optional[dict]:
        """
        发送Telegram语音消息。
        """
        if not self._bot or not voice_path:
            return None

        chat_id = self._determine_target_chat_id(userid, original_chat_id)
        parse_mode = self._normalize_parse_mode(parse_mode)
        voice_file = Path(voice_path)
        if not voice_file.exists():
            logger.error(f"语音文件不存在: {voice_file}")
            self._stop_typing_if_needed(chat_id, stop_typing)
            return {"success": False}

        try:
            with voice_file.open("rb") as fp:
                sent = self._bot.send_voice(
                    chat_id=chat_id,
                    voice=fp,
                    caption=self._prepare_text(caption, parse_mode),
                    parse_mode=parse_mode if caption else None,
                )
            self._stop_typing_if_needed(chat_id, stop_typing)
            if sent and hasattr(sent, "message_id"):
                return {
                    "success": True,
                    "message_id": sent.message_id,
                    "chat_id": sent.chat.id if hasattr(sent, "chat") else chat_id,
                }
            return {"success": bool(sent)}
        except Exception as err:
            logger.error(f"发送语音消息失败：{err}")
            self._stop_typing_if_needed(chat_id, stop_typing)
            return {"success": False}

    def send_file(
            self,
            file_path: str,
            userid: Optional[str] = None,
            title: Optional[str] = None,
            text: Optional[str] = None,
            file_name: Optional[str] = None,
            original_chat_id: Optional[str] = None,
            stop_typing: bool = False,
            parse_mode: Optional[str] = None,
    ) -> Optional[dict]:
        """
        发送本地图片或文件给 Telegram 用户。
        """
        if not self._bot or not file_path:
            return None

        chat_id = self._determine_target_chat_id(userid, original_chat_id)
        parse_mode = self._normalize_parse_mode(parse_mode)
        local_file = Path(file_path)
        if not local_file.exists() or not local_file.is_file():
            logger.error(f"附件文件不存在: {local_file}")
            self._stop_typing_if_needed(chat_id, stop_typing)
            return {"success": False}

        send_name = file_name or local_file.name
        suffix = local_file.suffix.lower()
        is_image = suffix in {".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp"}

        try:
            bold_title = self._format_title(title, parse_mode)
            if bold_title and text:
                caption = f"{bold_title}\n{text}"
            elif bold_title:
                caption = bold_title
            else:
                caption = text or ""

            with local_file.open("rb") as fp:
                if is_image:
                    sent = self._bot.send_photo(
                        chat_id=chat_id,
                        photo=fp,
                        caption=self._prepare_text(caption, parse_mode),
                        parse_mode=parse_mode if caption else None,
                    )
                else:
                    sent = self._bot.send_document(
                        chat_id=chat_id,
                        document=(send_name, fp),
                        caption=self._prepare_text(caption, parse_mode),
                        parse_mode=parse_mode if caption else None,
                    )
            self._stop_typing_if_needed(chat_id, stop_typing)
            if sent and hasattr(sent, "message_id"):
                return {
                    "success": True,
                    "message_id": sent.message_id,
                    "chat_id": sent.chat.id if hasattr(sent, "chat") else chat_id,
                }
            return {"success": bool(sent)}
        except Exception as err:
            logger.error(f"发送本地附件失败: {err}")
            self._stop_typing_if_needed(chat_id, stop_typing)
            return {"success": False}

    def _determine_target_chat_id(
            self, userid: Optional[str] = None, original_chat_id: Optional[str] = None
    ) -> str:
        """
        确定目标聊天ID，使用用户映射确保回复到正确的聊天
        :param userid: 用户ID
        :param original_chat_id: 原消息的聊天ID
        :return: 目标聊天ID
        """
        # 1. 优先使用原消息的聊天ID (编辑消息场景)
        if original_chat_id:
            return original_chat_id

        # 2. 如果有userid，尝试从映射中获取用户的聊天ID
        if userid:
            mapped_chat_id = self._get_user_chat_id(userid)
            if mapped_chat_id:
                return mapped_chat_id
            # 如果映射中没有，回退到使用userid作为聊天ID (私聊场景)
            return userid

        # 3. 最后使用默认聊天ID
        return self._telegram_chat_id

    def send_medias_msg(
            self,
            medias: List[MediaInfo],
            userid: Optional[str] = None,
            title: Optional[str] = None,
            link: Optional[str] = None,
            buttons: Optional[List[List[Dict]]] = None,
            original_message_id: Optional[int] = None,
            original_chat_id: Optional[str] = None,
            stop_typing: bool = False,
            parse_mode: Optional[str] = None,
    ) -> Optional[bool]:
        """
        发送媒体列表消息
        :param medias: 媒体信息列表
        :param userid: 用户ID，如有则只发消息给该用户
        :param title: 消息标题
        :param link: 跳转链接
        :param buttons: 按钮列表，格式：[[{"text": "按钮文本", "callback_data": "回调数据"}]]
        :param original_message_id: 原消息ID，如果提供则编辑原消息
        :param original_chat_id: 原消息的聊天ID，编辑消息时需要
        :param stop_typing: 发送完成后是否立即停止 typing
        :param parse_mode: Telegram 消息格式类型，默认 MarkdownV2，可传 HTML
        """
        if not self._telegram_token or not self._telegram_chat_id:
            return None

        # 列表消息也可能是一次交互的最终响应，默认在发送后结束 typing。
        chat_id = self._determine_target_chat_id(userid, original_chat_id)
        parse_mode = self._normalize_parse_mode(parse_mode)
        try:
            _ = link
            first_image = next(
                (m.get_message_image() for m in medias if m.get_message_image()),
                "",
            )
            if self._is_rich_message_active():
                image_bytes = self.__process_image(first_image) if first_image else None
                rich_payload, rich_files = build_medias_rich_message(
                    title=title,
                    medias=medias,
                    image_bytes=image_bytes,
                )
                if original_message_id and original_chat_id:
                    edited, fallback = self._edit_rich_payload(
                        chat_id=original_chat_id,
                        message_id=original_message_id,
                        rich_message=rich_payload,
                        files=rich_files,
                        buttons=buttons,
                    )
                    if not fallback:
                        return bool(edited)
                else:
                    sent, fallback = self._send_rich_payload(
                        chat_id=chat_id,
                        rich_message=rich_payload,
                        files=rich_files,
                        buttons=buttons,
                    )
                    if not fallback:
                        return sent

            index, image = 1, ""
            caption = self._format_title(title, parse_mode) or ""
            is_html = self._is_html_parse_mode(parse_mode)
            for media in medias:
                if not image:
                    image = media.get_message_image()
                display_title = str(media.title_year or media.title or "-")
                detail_link = str(getattr(media, "detail_link", None) or "").strip()
                if detail_link:
                    media_link = self._format_link(display_title, detail_link, parse_mode)
                else:
                    media_link = html_utils.escape(display_title) if is_html else display_title
                raw_media_type = getattr(media, "type", None)
                media_type_val = (
                    getattr(raw_media_type, "value", raw_media_type)
                    if raw_media_type
                    else "-"
                )
                type_text = f"类型：{media_type_val}"
                if media.vote_average:
                    score_text = f"评分：{media.vote_average}"
                    caption = (
                        f"{caption}\n{index}. {media_link}\n"
                        f"{self._format_italic(f'{type_text}，{score_text}', parse_mode)}"
                    )
                else:
                    caption = (
                        f"{caption}\n{index}. {media_link}\n"
                        f"{self._format_italic(type_text, parse_mode)}"
                    )
                index += 1

            # 创建按钮键盘
            reply_markup = None
            if buttons:
                reply_markup = self._create_inline_keyboard(buttons)

            # 判断是编辑消息还是发送新消息
            if original_message_id and original_chat_id:
                # 编辑消息
                return self.__edit_message(
                    original_chat_id,
                    original_message_id,
                    caption,
                    buttons,
                    image,
                    parse_mode=parse_mode,
                )
            else:
                # 发送新消息
                return self.__send_request(
                    userid=chat_id,
                    image=image,
                    caption=caption,
                    reply_markup=reply_markup,
                    buttons=buttons,
                    parse_mode=parse_mode,
                )

        except Exception as msg_e:
            logger.error(f"发送消息失败：{msg_e}")
            return False
        finally:
            self._stop_typing_if_needed(chat_id, stop_typing)

    def send_torrents_msg(
            self,
            torrents: List[Context],
            userid: Optional[str] = None,
            title: Optional[str] = None,
            link: Optional[str] = None,
            buttons: Optional[List[List[Dict]]] = None,
            original_message_id: Optional[int] = None,
            original_chat_id: Optional[str] = None,
            stop_typing: bool = False,
            parse_mode: Optional[str] = None,
    ) -> Optional[bool]:
        """
        发送种子列表消息
        :param torrents: 种子信息列表
        :param userid: 用户ID，如有则只发消息给该用户
        :param title: 消息标题
        :param link: 跳转链接
        :param buttons: 按钮列表，格式：[[{"text": "按钮文本", "callback_data": "回调数据"}]]
        :param original_message_id: 原消息ID，如果提供则编辑原消息
        :param original_chat_id: 原消息的聊天ID，编辑消息时需要
        :param stop_typing: 发送完成后是否立即停止 typing
        :param parse_mode: Telegram 消息格式类型，默认 MarkdownV2，可传 HTML
        """
        if not self._telegram_token or not self._telegram_chat_id:
            return None

        if not torrents:
            return False

        # 资源列表是搜索交互的常见出口，默认在发送后结束 typing。
        chat_id = self._determine_target_chat_id(userid, original_chat_id)
        parse_mode = self._normalize_parse_mode(parse_mode)
        try:
            first_media = getattr(torrents[0], "media_info", None)
            image = first_media.get_message_image() if first_media else ""
            _ = link
            if self._is_rich_message_active():
                image_bytes = self.__process_image(image) if image else None
                rich_payload, rich_files = build_torrents_rich_message(
                    title=title,
                    torrents=torrents,
                    image_bytes=image_bytes,
                )
                if original_message_id and original_chat_id:
                    edited, fallback = self._edit_rich_payload(
                        chat_id=original_chat_id,
                        message_id=original_message_id,
                        rich_message=rich_payload,
                        files=rich_files,
                        buttons=buttons,
                    )
                    if not fallback:
                        return bool(edited)
                else:
                    sent, fallback = self._send_rich_payload(
                        chat_id=chat_id,
                        rich_message=rich_payload,
                        files=rich_files,
                        buttons=buttons,
                    )
                    if not fallback:
                        return sent

            index = 1
            caption = self._format_title(title, parse_mode) or ""
            is_html = self._is_html_parse_mode(parse_mode)
            for context in torrents:
                torrent = context.torrent_info
                raw_site_name = str(torrent.site_name or "-")
                meta = MetaInfo(torrent.title, torrent.description)
                torrent_link = str(torrent.page_url or "").strip()
                spec_parts = [
                    meta.season_episode,
                    meta.resource_term,
                    meta.video_term,
                    meta.release_group,
                ]
                spec_title = re.sub(
                    r"\s+",
                    " ",
                    " ".join(str(part) for part in spec_parts if part),
                ).strip() or str(torrent.title or "-")
                raw_free = str(torrent.volume_factor or "").strip()
                raw_seeder = f"{torrent.seeders or 0}↑"
                raw_size = StringUtils.str_filesize(torrent.size or 0)
                if is_html:
                    site_name = html_utils.escape(raw_site_name)
                    free = html_utils.escape(raw_free)
                    seeder = html_utils.escape(raw_seeder)
                    size_text = html_utils.escape(raw_size)
                else:
                    site_name = raw_site_name
                    free = raw_free
                    seeder = raw_seeder
                    size_text = raw_size
                title_link = (
                    self._format_link(spec_title, torrent_link, parse_mode)
                    if torrent_link
                    else (html_utils.escape(spec_title) if is_html else spec_title)
                )
                tail_parts = [part for part in (size_text, free, seeder) if part]
                caption = (
                    f"{caption}\n{index}.【{site_name}】{title_link} "
                    f"{' '.join(tail_parts)}"
                )
                index += 1

            # 创建按钮键盘
            reply_markup = None
            if buttons:
                reply_markup = self._create_inline_keyboard(buttons)

            # 判断是编辑消息还是发送新消息
            if original_message_id and original_chat_id:
                # 编辑消息（种子消息通常没有图片）
                return self.__edit_message(
                    original_chat_id,
                    original_message_id,
                    caption,
                    buttons,
                    image,
                    parse_mode=parse_mode,
                )
            else:
                # 发送新消息
                return self.__send_request(
                    userid=chat_id,
                    image=image,
                    caption=caption,
                    reply_markup=reply_markup,
                    buttons=buttons,
                    parse_mode=parse_mode,
                )

        except Exception as msg_e:
            logger.error(f"发送消息失败：{msg_e}")
            return False
        finally:
            self._stop_typing_if_needed(chat_id, stop_typing)

    @staticmethod
    def _create_inline_keyboard(
            buttons: List[List[Dict]],
            *,
            allow_extended: bool = True,
    ) -> Union[InlineKeyboardMarkup, _DictMarkup]:
        """
        创建内联键盘，支持标准 callback/url 按钮与 Bot API 9.4+/10.x 扩展属性
        （style、copy_text、icon_custom_emoji_id、disabled）。
        """
        # 含 disabled 按钮且允许扩展字段时，使用兼容 to_dict/to_json 的字典包装器透传
        if allow_extended and any(
            isinstance(btn, dict) and btn.get("disabled")
            for row in buttons
            for btn in row
        ):
            payload = build_inline_keyboard_dict(buttons, allow_extended=True)
            if payload:
                return _DictMarkup(payload)

        keyboard = []
        for row in buttons:
            button_row = []
            for button in row:
                if not isinstance(button, dict) or not button.get("text"):
                    continue
                extra_kwargs: Dict[str, Any] = {}
                if allow_extended:
                    style = str(button.get("style") or "").strip().lower()
                    if style in VALID_INLINE_BUTTON_STYLES:
                        extra_kwargs["style"] = style
                    if button.get("icon_custom_emoji_id"):
                        extra_kwargs["icon_custom_emoji_id"] = str(
                            button["icon_custom_emoji_id"]
                        )
                if "url" in button and button["url"]:
                    btn = InlineKeyboardButton(
                        text=button["text"], url=button["url"], **extra_kwargs
                    )
                elif button.get("copy_text") is not None:
                    if not allow_extended:
                        if button.get("callback_data"):
                            btn = InlineKeyboardButton(
                                text=button["text"],
                                callback_data=button["callback_data"],
                            )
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
                        copy_obj = (
                            CopyTextButton(text=copy_str)
                            if CopyTextButton
                            else {"text": copy_str}
                        )
                        btn = InlineKeyboardButton(
                            text=button["text"],
                            copy_text=copy_obj,
                            **extra_kwargs,
                        )
                elif button.get("callback_data") is not None:
                    btn = InlineKeyboardButton(
                        text=button["text"],
                        callback_data=button["callback_data"],
                        **extra_kwargs,
                    )
                else:
                    continue
                button_row.append(btn)
            if button_row:
                keyboard.append(button_row)
        return InlineKeyboardMarkup(keyboard)

    def answer_callback_query(
            self,
            callback_query_id: int,
            text: Optional[str] = None,
            show_alert: bool = False,
    ) -> Optional[bool]:
        """
        回应回调查询
        """
        if not self._bot:
            return None

        try:
            self._bot.answer_callback_query(
                callback_query_id, text=text, show_alert=show_alert
            )
            return True
        except Exception as e:
            logger.error(f"回应回调查询失败：{str(e)}")
            return False

    def delete_msg(
            self, message_id: int, chat_id: Optional[int] = None
    ) -> Optional[bool]:
        """
        删除Telegram消息
        :param message_id: 消息ID
        :param chat_id: 聊天ID
        :return: 删除是否成功
        """
        if not self._telegram_token or not self._telegram_chat_id:
            return None

        try:
            # 确定要删除消息的聊天ID
            if chat_id:
                target_chat_id = chat_id
            else:
                target_chat_id = self._telegram_chat_id

            # 删除消息
            result = self._bot.delete_message(
                chat_id=target_chat_id, message_id=int(message_id)
            )
            if result:
                logger.info(
                    f"成功删除Telegram消息: chat_id={target_chat_id}, message_id={message_id}"
                )
                return True
            else:
                logger.error(
                    f"删除Telegram消息失败: chat_id={target_chat_id}, message_id={message_id}"
                )
                return False
        except Exception as e:
            logger.error(f"删除Telegram消息异常: {str(e)}")
            return False

    def edit_msg(
            self,
            chat_id: Union[str, int],
            message_id: Union[str, int],
            text: str,
            title: Optional[str] = None,
            buttons: Optional[List[List[dict]]] = None,
            stop_typing: bool = False,
            parse_mode: Optional[str] = None,
            image: Optional[str] = None,
    ) -> Optional[bool]:
        """
        编辑Telegram消息（公开方法）
        :param chat_id: 聊天ID
        :param message_id: 消息ID
        :param text: 新的消息内容
        :param title: 消息标题
        :param buttons: 新的按钮列表
        :param stop_typing: 编辑完成后是否立即停止 typing
        :param parse_mode: Telegram 消息格式类型，默认 MarkdownV2，可传 HTML
        :param image: 可选封面图片 URL（Rich Message 模式下可原地切换内嵌封面图）
        :return: 编辑是否成功
        """
        if not self._bot:
            return None

        raw_parse_mode = parse_mode
        parse_mode = self._normalize_parse_mode(parse_mode)
        try:
            if not title and not text:
                return False

            if self._is_rich_message_active():
                image_bytes = self.__process_image(image) if image else None
                rich_payload, rich_files = build_rich_message(
                    title=title,
                    text=text,
                    image_bytes=image_bytes,
                    parse_mode=raw_parse_mode,
                )
                edited, fallback = self._edit_rich_payload(
                    chat_id=str(chat_id),
                    message_id=int(message_id),
                    rich_message=rich_payload,
                    files=rich_files,
                    buttons=buttons,
                )
                if not fallback:
                    return bool(edited)

            # 组合标题和文本
            if title:
                bold_title = self._format_title(title, parse_mode)
                caption = f"{bold_title}\n{text}" if text else bold_title
            else:
                caption = text

            return self.__edit_message(
                chat_id=str(chat_id),
                message_id=int(message_id),
                text=caption,
                buttons=buttons,
                image=image,
                parse_mode=parse_mode,
            )
        except Exception as e:
            logger.error(f"编辑Telegram消息异常: {str(e)}")
            return False
        finally:
            self._stop_typing_if_needed(chat_id, stop_typing)

    @staticmethod
    def __is_no_text_edit_error(err: Exception) -> bool:
        """
        判断 Telegram 是否因为原消息没有 text 字段而拒绝文本编辑。
        """
        return "there is no text in the message to edit" in str(err).lower()

    @staticmethod
    def __is_message_not_modified_error(err: Exception) -> bool:
        """
        判断 Telegram 是否因为消息内容未变化而拒绝编辑。
        """
        return "message is not modified" in str(err).lower()

    @staticmethod
    def __is_http_url_content_error(err: Exception) -> bool:
        """
        判断 Telegram 是否因为无法获取远端图片 URL 而拒绝编辑。
        """
        return "failed to get http url content" in str(err).lower()

    @staticmethod
    def __is_unrecoverable_edit_error(err: Exception) -> bool:
        """判断编辑异常是否属于目标消息不存在或账号权限彻底失效（去掉图片也无法恢复）。"""
        lowered = str(err).lower()
        return any(
            token in lowered
            for token in (
                "message to edit not found",
                "message_id_invalid",
                "chat not found",
                "bot was blocked",
                "user is deactivated",
                "bot was kicked",
                "unauthorized",
            )
        )

    def __edit_message_text_or_caption(
            self,
            chat_id: str,
            message_id: int,
            text: str,
            reply_markup: Optional[InlineKeyboardMarkup] = None,
            disable_web_page_preview: Optional[bool] = None,
            parse_mode: Optional[str] = None,
    ) -> bool:
        """
        编辑 Telegram 文本消息，原消息无文本时回退为 caption 编辑。
        """
        prepared_text = self._prepare_text(text, parse_mode)
        edit_text_kwargs: Dict[str, Any] = {
            "chat_id": chat_id,
            "message_id": message_id,
            "text": prepared_text,
            "parse_mode": parse_mode,
            "reply_markup": reply_markup,
        }
        if disable_web_page_preview is not None:
            edit_text_kwargs["disable_web_page_preview"] = (
                disable_web_page_preview
            )
        try:
            self._bot.edit_message_text(**edit_text_kwargs)
        except Exception as err:
            if self.__is_message_not_modified_error(err):
                logger.debug(f"Telegram消息内容未变化，跳过编辑：{str(err)}")
                return True
            if not self.__is_no_text_edit_error(err):
                raise
            try:
                self._bot.edit_message_caption(
                    chat_id=chat_id,
                    message_id=message_id,
                    caption=prepared_text,
                    parse_mode=parse_mode,
                    reply_markup=reply_markup,
                )
            except Exception as caption_err:
                if self.__is_message_not_modified_error(caption_err):
                    logger.debug(
                        f"Telegram消息内容未变化，跳过编辑：{str(caption_err)}"
                    )
                    return True
                raise
        return True

    def _ensure_rate_limit_state(self) -> None:
        """
        确保 429 冷却状态已初始化，兼容测试中绕过 __init__ 构造的实例。
        """
        if not hasattr(self, "_rate_limit_lock"):
            self._rate_limit_lock = threading.RLock()
        if not hasattr(self, "_chat_rate_limit_until"):
            self._chat_rate_limit_until = {}
        if not hasattr(self, "_chat_rate_limit_skipped"):
            self._chat_rate_limit_skipped = {}
        if not hasattr(self, "_chat_rate_limit_last_log"):
            self._chat_rate_limit_last_log = {}

    def _record_chat_rate_limit(self, chat_id: Union[str, int], err: Exception) -> float:
        """
        记录会话的 429 冷却截止时间，返回本次解析得到的 retry_after 秒数。
        """
        self._ensure_rate_limit_state()
        retry_after = _extract_retry_after_seconds(err)
        chat_key = str(chat_id)
        until = time.monotonic() + retry_after
        with self._rate_limit_lock:
            existing = self._chat_rate_limit_until.get(chat_key, 0.0)
            self._chat_rate_limit_until[chat_key] = max(existing, until)
        return retry_after

    def _is_chat_rate_limited(self, chat_id: Union[str, int], operation: str = "发送") -> bool:
        """
        检查会话是否仍处于 429 冷却期；冷却结束后清理状态并汇报期间跳过次数。
        """
        self._ensure_rate_limit_state()
        chat_key = str(chat_id)
        now = time.monotonic()
        with self._rate_limit_lock:
            cooldown_until = self._chat_rate_limit_until.get(chat_key, 0.0)
            if cooldown_until <= now:
                if chat_key in self._chat_rate_limit_until:
                    skipped = self._chat_rate_limit_skipped.pop(chat_key, 0)
                    self._chat_rate_limit_until.pop(chat_key, None)
                    self._chat_rate_limit_last_log.pop(chat_key, None)
                    if skipped:
                        logger.info(
                            f"Telegram{operation}限流冷却结束，chat_id={chat_id}，期间跳过{skipped}次请求"
                        )
                return False
            self._chat_rate_limit_skipped[chat_key] = (
                self._chat_rate_limit_skipped.get(chat_key, 0) + 1
            )
            last_log = self._chat_rate_limit_last_log.get(chat_key, 0.0)
            if now - last_log >= TELEGRAM_RATE_LIMIT_LOG_INTERVAL_SECONDS:
                self._chat_rate_limit_last_log[chat_key] = now
                logger.warning(
                    f"Telegram{operation}处于429冷却期，跳过请求：chat_id={chat_id}，剩余约{max(1, int(cooldown_until - now))}秒"
                )
            return True

    def _wait_for_rate_limit(
            self,
            chat_id: Union[str, int],
            *,
            operation: str = "发送",
            remaining_budget: float = 0.0,
    ) -> tuple[bool, float]:
        """
        在剩余预算内等待会话 429 冷却结束；超预算或达到等待重试上限时立即放弃。

        等待在锁外执行，醒来后重新核对冷却状态和客户端存活状态，避免并发请求延长冷却
        或客户端已停止后继续外发。
        """
        self._ensure_rate_limit_state()
        budget = max(0.0, float(remaining_budget))
        if budget <= 0:
            return (not self._is_chat_rate_limited(chat_id, operation=operation)), 0.0

        chat_key = str(chat_id)
        had_bot = getattr(self, "_bot", None) is not None
        waits = 0
        while True:
            now = time.monotonic()
            with self._rate_limit_lock:
                cooldown_until = self._chat_rate_limit_until.get(chat_key, 0.0)
                if cooldown_until <= now:
                    if chat_key in self._chat_rate_limit_until:
                        skipped = self._chat_rate_limit_skipped.pop(chat_key, 0)
                        self._chat_rate_limit_until.pop(chat_key, None)
                        self._chat_rate_limit_last_log.pop(chat_key, None)
                        if skipped:
                            logger.info(
                                f"Telegram{operation}限流冷却结束，chat_id={chat_id}，期间跳过{skipped}次请求"
                            )
                    return True, budget
                remaining = cooldown_until - now

            if remaining > budget:
                logger.warning(
                    f"Telegram{operation}处于429冷却，剩余约{max(1, int(remaining))}秒超出等待上限（剩余预算{budget:.1f}秒），放弃补发：chat_id={chat_id}"
                )
                self._is_chat_rate_limited(chat_id, operation=operation)
                return False, budget
            if waits >= TELEGRAM_RATE_LIMIT_MAX_RETRIES:
                logger.warning(
                    f"Telegram{operation}持续处于429冷却，已达单次等待重试上限（剩余约{max(1, int(remaining))}秒），放弃补发：chat_id={chat_id}"
                )
                self._is_chat_rate_limited(chat_id, operation=operation)
                return False, budget

            logger.info(
                f"Telegram{operation}处于429冷却，等待{remaining:.1f}秒后继续投递：chat_id={chat_id}"
            )
            time.sleep(remaining)
            budget = max(0.0, budget - remaining)
            waits += 1
            if had_bot and getattr(self, "_bot", None) is None:
                return False, budget

    def __edit_message(
            self,
            chat_id: str,
            message_id: int,
            text: str,
            buttons: Optional[List[List[dict]]] = None,
            image: Optional[str] = None,
            disable_web_page_preview: Optional[bool] = None,
            parse_mode: Optional[str] = None,
    ) -> Optional[bool]:
        """
        编辑已发送的消息
        :param chat_id: 聊天ID
        :param message_id: 消息ID
        :param text: 新的消息内容
        :param buttons: 按钮列表
        :param image: 图片URL或路径
        :param disable_web_page_preview: 是否禁用链接预览（仅纯文本编辑时生效）
        :param parse_mode: Telegram 消息格式类型，默认 MarkdownV2，可传 HTML
        :return: 编辑是否成功
        """
        if not self._bot:
            return None

        parse_mode = self._normalize_parse_mode(parse_mode)
        allow_extended_buttons = True
        reply_markup = (
            self._create_inline_keyboard(buttons, allow_extended=allow_extended_buttons)
            if buttons
            else None
        )
        remaining_budget = TELEGRAM_RATE_LIMIT_MAX_WAIT_SECONDS
        rate_limit_retries = 0

        while True:
            allowed, remaining_budget = self._wait_for_rate_limit(
                chat_id,
                operation="编辑",
                remaining_budget=remaining_budget,
            )
            if not allowed:
                return False

            try:
                if image:
                    # 如果有图片，使用edit_message_media
                    media = InputMediaPhoto(
                        media=image,
                        caption=self._prepare_text(text, parse_mode),
                        parse_mode=parse_mode,
                    )
                    self._bot.edit_message_media(
                        chat_id=chat_id,
                        message_id=message_id,
                        media=media,
                        reply_markup=reply_markup,
                    )
                else:
                    # 如果没有图片，使用edit_message_text
                    return self.__edit_message_text_or_caption(
                        chat_id=chat_id,
                        message_id=message_id,
                        text=text,
                        reply_markup=reply_markup,
                        disable_web_page_preview=disable_web_page_preview,
                        parse_mode=parse_mode,
                    )
                return True
            except Exception as e:
                if self.__is_message_not_modified_error(e):
                    logger.debug(f"Telegram消息内容未变化，跳过编辑：{str(e)}")
                    return True
                if _is_rate_limit_error(e):
                    self._record_chat_rate_limit(chat_id, e)
                    if rate_limit_retries >= TELEGRAM_RATE_LIMIT_MAX_RETRIES:
                        logger.error(f"编辑消息触发429且已达重试上限：{str(e)}")
                        return False
                    rate_limit_retries += 1
                    continue
                if (
                    buttons
                    and allow_extended_buttons
                    and _is_extended_button_rejected_error(e)
                ):
                    logger.warning(
                        f"Telegram编辑按钮扩展字段被拒，剥离扩展样式重试：{str(e)}"
                    )
                    allow_extended_buttons = False
                    reply_markup = self._create_inline_keyboard(
                        buttons, allow_extended=False
                    )
                    continue
                if image and not self.__is_unrecoverable_edit_error(e):
                    logger.warning(
                        f"Telegram图片编辑失败，降级为文本编辑：{str(e)}"
                    )
                    image = None
                    continue
                logger.error(f"编辑消息失败：{str(e)}")
                return False

    def __send_request(
            self,
            userid: Optional[str] = None,
            image="",
            caption="",
            reply_markup: Optional[InlineKeyboardMarkup] = None,
            disable_web_page_preview: Optional[bool] = None,
            parse_mode: Optional[str] = None,
            reply_to_message_id: Optional[int] = None,
            buttons: Optional[List[List[dict]]] = None,
    ):
        """
        向Telegram发送报文，返回发送的消息对象
        :param reply_markup: 内联键盘
        :param disable_web_page_preview: 是否禁用链接预览
        :param parse_mode: Telegram 消息格式类型，默认 MarkdownV2，可传 HTML
        :param reply_to_message_id: 回复的原消息ID
        :param buttons: 原始按钮矩阵，供旧版 Bot API 拒收扩展按钮属性时自动剥离重试
        :return: 发送成功返回消息对象，失败返回None
        """
        parse_mode = self._normalize_parse_mode(parse_mode)
        chat_id = userid or self._telegram_chat_id
        if reply_markup is None and buttons:
            reply_markup = self._create_inline_keyboard(buttons, allow_extended=True)
        kwargs = {
            "chat_id": chat_id,
            "parse_mode": parse_mode,
            "reply_markup": reply_markup,
        }
        if reply_to_message_id:
            kwargs["reply_to_message_id"] = reply_to_message_id
        # 处理图片
        image = self.__process_image(image)
        caption_limit = 1024 if image else 4096
        is_html_mode = self._is_html_parse_mode(parse_mode)
        if is_html_mode:
            # 入口先将 Rich HTML 标签降级为经典 HTML，再按真实降级后长度判定长短与切分
            caption = self._prepare_text(caption, parse_mode) or ""
            effective_len = len(caption)
        else:
            effective_len = len(self._prepare_text(caption, parse_mode) or "")
        sent_idx: set[int] = set()
        remaining_budget = TELEGRAM_RATE_LIMIT_MAX_WAIT_SECONDS
        rate_limit_retries = 0
        allow_extended_buttons = True

        while True:
            allowed, remaining_budget = self._wait_for_rate_limit(
                chat_id,
                operation="发送",
                remaining_budget=remaining_budget,
            )
            if not allowed:
                return None

            try:
                if effective_len <= caption_limit:
                    ret = self.__send_short_message(image, caption,
                                                    disable_web_page_preview=disable_web_page_preview,
                                                    prepared_html=is_html_mode,
                                                    **kwargs)
                elif is_html_mode:
                    ret = self.__send_long_plain_message(
                        image,
                        caption,
                        caption_limit,
                        sent_idx=sent_idx,
                        disable_web_page_preview=disable_web_page_preview,
                        **kwargs,
                    )
                else:
                    ret = self.__send_long_message(image, caption, sent_idx,
                                                   disable_web_page_preview=disable_web_page_preview,
                                                   **kwargs)

                return ret
            except _ExtendedButtonRejectedError as btn_err:
                if buttons and allow_extended_buttons:
                    logger.warning(
                        f"Telegram 按钮扩展字段被拒，剥离扩展样式重试：{btn_err}"
                    )
                    allow_extended_buttons = False
                    degraded_markup = self._create_inline_keyboard(
                        buttons, allow_extended=False
                    )
                    if (
                        isinstance(degraded_markup, InlineKeyboardMarkup)
                        and not getattr(degraded_markup, "keyboard", None)
                    ):
                        degraded_markup = None
                    kwargs["reply_markup"] = degraded_markup
                    continue
                logger.error(f"发送Telegram消息失败: {btn_err}")
                return None
            except _TelegramRateLimitError as rate_err:
                self._record_chat_rate_limit(chat_id, rate_err)
                if rate_limit_retries >= TELEGRAM_RATE_LIMIT_MAX_RETRIES:
                    logger.error(f"发送Telegram消息触发429且已达重试上限: {rate_err}")
                    return None
                rate_limit_retries += 1
            except Exception as e:
                logger.error(f"发送Telegram消息失败: {e}")
                return None

    @staticmethod
    def __process_image(image_url: Optional[str]) -> Optional[bytes]:
        """
        处理图片URL，获取图片内容
        """
        if not image_url:
            return None
        image = ImageHelper().fetch_image(image_url)
        if not image:
            logger.warn(f"图片获取失败: {image_url}，仅发送文本消息")
        return image

    @retry(RetryException, logger=logger)
    def __send_photo(self, photo: Any, caption: Optional[str], **kwargs):
        """
        仅对网络、连接和超时异常重试图片上传，最多共发送三次。

        HTTP 429 与扩展按钮被拒立即退出通用重试交由外层策略处理；其他 API 拒绝及参数错误立即回退文本。
        """
        try:
            return self._bot.send_photo(photo=photo, caption=caption, **kwargs)
        except RequestException as err:
            if _is_rate_limit_error(err):
                raise _TelegramRateLimitError(
                    f"Telegram 图片上传触发 HTTP 429：{err}",
                    retry_after=_extract_retry_after_seconds(err),
                ) from err
            if _is_extended_button_rejected_error(err):
                raise _ExtendedButtonRejectedError(
                    f"Telegram 图片消息按钮扩展字段被拒：{err}"
                ) from err
            raise RetryException(f"发送图片消息网络失败：{err}") from err
        except Exception as err:
            if _is_rate_limit_error(err):
                raise _TelegramRateLimitError(
                    f"Telegram 图片上传触发 HTTP 429：{err}",
                    retry_after=_extract_retry_after_seconds(err),
                ) from err
            if _is_extended_button_rejected_error(err):
                raise _ExtendedButtonRejectedError(
                    f"Telegram 图片消息按钮扩展字段被拒：{err}"
                ) from err
            # 兼容旧客户端只给出通用异常、但明确报告网络故障的情形。
            if re.search(r"network|connection|timeout|timed out|网络|连接|超时", str(err), re.IGNORECASE):
                raise RetryException(f"发送图片消息网络失败：{err}") from err
            raise _PhotoUploadFailed(f"Telegram 拒绝图片上传：{err}") from err

    @retry(RetryException, logger=logger)
    def __send_short_message(self, image: Optional[bytes], caption: str,
                             disable_web_page_preview: Optional[bool] = None,
                             prepared_html: bool = False, **kwargs):
        """
        发送短消息
        """
        parse_mode = kwargs.get("parse_mode")
        prepared_caption = caption if prepared_html else self._prepare_text(caption, parse_mode)
        try:
            if image:
                try:
                    return self.__send_photo(
                        photo=image,
                        caption=prepared_caption,
                        **kwargs,
                    )
                except (RetryException, _PhotoUploadFailed) as err:
                    logger.warning(f"Telegram图片发送失败，降级为文本消息：{err}")
                    return self._bot.send_message(
                        text=prepared_caption,
                        disable_web_page_preview=disable_web_page_preview,
                        **kwargs,
                    )
            else:
                return self._bot.send_message(
                    text=prepared_caption,
                    disable_web_page_preview=disable_web_page_preview,
                    **kwargs
                )
        except (_TelegramRateLimitError, _ExtendedButtonRejectedError, RetryException):
            raise
        except Exception as err:
            if _is_rate_limit_error(err):
                raise _TelegramRateLimitError(
                    f"发送{'图片' if image else '文本'}消息触发 429：{err}",
                    retry_after=_extract_retry_after_seconds(err),
                ) from err
            if _is_extended_button_rejected_error(err):
                raise _ExtendedButtonRejectedError(
                    f"发送{'图片' if image else '文本'}消息按钮扩展字段被拒：{err}"
                ) from err
            raise RetryException(f"发送{'图片' if image else '文本'}消息失败") from err

    @retry(RetryException, logger=logger)
    def __send_long_plain_message(
            self,
            image: Optional[bytes],
            caption: str,
            caption_limit: int,
            sent_idx: Optional[set] = None,
            disable_web_page_preview: Optional[bool] = None,
            **kwargs,
    ):
        """
        按 Telegram 长度限制发送长文本，通过 sent_idx 在 429 或重试恢复时仅续发未发送分块。
        """
        reply_markup = kwargs.pop("reply_markup", None)
        parse_mode = kwargs.get("parse_mode")
        if self._is_html_parse_mode(parse_mode):
            safe_html = self._prepare_text(caption, parse_mode) or ""
            chunks = self._split_html_text(
                safe_html,
                limit=4096,
                first_limit=caption_limit if image else None,
            )
        else:
            chunks = self._split_plain_text(
                caption,
                limit=4096,
                first_limit=caption_limit if image else None,
            )
        if sent_idx is None:
            sent_idx = set()
        ret = None
        try:
            for index, chunk in enumerate(chunks):
                if index in sent_idx:
                    continue
                current_reply_markup = reply_markup if index == 0 else None
                if image and index == 0:
                    try:
                        ret = self.__send_photo(
                            **kwargs,
                            photo=image,
                            caption=chunk,
                            reply_markup=current_reply_markup,
                        )
                    except (RetryException, _PhotoUploadFailed) as err:
                        logger.warning(f"Telegram长消息图片发送失败，降级为文本消息：{err}")
                        msg_kwargs = dict(**kwargs)
                        if disable_web_page_preview is not None:
                            msg_kwargs["disable_web_page_preview"] = disable_web_page_preview
                        ret = self._bot.send_message(
                            **msg_kwargs,
                            text=chunk,
                            reply_markup=current_reply_markup,
                        )
                    sent_idx.add(index)
                    continue
                msg_kwargs = dict(**kwargs)
                if disable_web_page_preview is not None:
                    msg_kwargs["disable_web_page_preview"] = disable_web_page_preview
                ret = self._bot.send_message(
                    **msg_kwargs,
                    text=chunk,
                    reply_markup=current_reply_markup,
                )
                sent_idx.add(index)
            return ret
        except (_TelegramRateLimitError, _ExtendedButtonRejectedError):
            raise
        except Exception as err:
            if _is_rate_limit_error(err):
                raise _TelegramRateLimitError(
                    f"长消息发送触发 429：{err}",
                    retry_after=_extract_retry_after_seconds(err),
                ) from err
            if _is_extended_button_rejected_error(err):
                raise _ExtendedButtonRejectedError(
                    f"长消息按钮扩展字段被拒：{err}"
                ) from err
            raise RetryException("长消息发送失败") from err

    @staticmethod
    def _split_markdown_head_tail(
        caption: str,
        max_head_chars: int = 850,
    ) -> Optional[Tuple[str, str]]:
        """
        在非代码围栏（``` / ~~~）的换行边界拆分带图长 Markdown 的首段与余量，
        使首段适配 1024 caption 限额、其余正文按 4096 整段渲染。
        """
        if not caption or len(caption) <= max_head_chars:
            return None
        lines = caption.splitlines(keepends=True)
        in_fence = False
        fence_char = ""
        fence_len = 0
        acc_len = 0
        best_pos = 0
        for line in lines:
            stripped = line.lstrip()
            fence_match = re.match(r"^(`{3,}|~{3,})", stripped)
            if fence_match:
                marker = fence_match.group(1)
                if not in_fence:
                    in_fence = True
                    fence_char = marker[0]
                    fence_len = len(marker)
                elif marker[0] == fence_char and len(marker) >= fence_len and stripped[len(marker):].strip() == "":
                    in_fence = False
                    fence_char = ""
                    fence_len = 0
            acc_len += len(line)
            if acc_len > max_head_chars:
                break
            if not in_fence:
                best_pos = acc_len
        if best_pos <= 0:
            return None
        head = caption[:best_pos].rstrip("\n")
        tail = caption[best_pos:].lstrip("\n")
        if not head or not tail:
            return None
        return head, tail

    @classmethod
    def _build_long_markdown_segments(
        cls,
        caption: str,
        has_image: bool,
    ) -> List[tuple[str, Any, str]]:
        """
        将长 Markdown 消息拆分并转换为可直接发送的分段列表：
        每项为 (kind, item_or_none, rendered_markdown_v2)。
        带图时仅首块严格限制 <= 1024 字符，其余纯文本块严格按 <= 4096 字符切分，
        且所有截断边界均保护 MarkdownV2 反斜杠转义序列。
        """

        def _run_telegramify(text: str, max_len: int) -> list:
            return (
                ThreadHelper()
                .submit(
                    lambda src, lim: asyncio.run(telegramify(src, max_message_length=lim)),
                    text,
                    max_len,
                )
                .result()
            )

        if has_image:
            head_tail = cls._split_markdown_head_tail(caption, max_head_chars=850)
            if head_tail:
                head_md, tail_md = head_tail
                head_boxs = _run_telegramify(head_md, 1024)
                if head_boxs and head_boxs[0].content_type == ContentTypes.TEXT:
                    first_rendered = cls._telegramify_item_caption(head_boxs[0])
                    if len(first_rendered) > 1024:
                        shrunk_limit = max(256, int(1024 * 1024 / max(len(first_rendered), 1)) - 32)
                        head_boxs = _run_telegramify(head_md, shrunk_limit)
                tail_boxs = _run_telegramify(tail_md, 4096)
                boxs: list[Text | File | Photo] = list(head_boxs) + list(tail_boxs)
            else:
                boxs = _run_telegramify(caption, 4096)
        else:
            boxs = _run_telegramify(caption, 4096)

        segments: List[tuple[str, Any, str]] = []
        for idx, item in enumerate(boxs):
            if item.content_type == ContentTypes.TEXT and (idx != 0 or not has_image):
                rendered = cls._telegramify_item_text(item)
                for piece in cls._split_markdownv2_text(rendered, 4096):
                    segments.append(("text", item, piece))
            elif item.content_type == ContentTypes.PHOTO or (has_image and idx == 0):
                rendered = cls._telegramify_item_caption(item)
                if len(rendered) <= 1024:
                    segments.append(("photo", item, rendered))
                else:
                    parts = cls._split_markdownv2_text(rendered, 4096, first_limit=1024)
                    segments.append(("photo", item, parts[0]))
                    for piece in parts[1:]:
                        segments.append(("text", None, piece))
            elif item.content_type == ContentTypes.FILE:
                rendered = cls._telegramify_item_caption(item)
                safe_caption = (
                    cls._split_markdownv2_text(rendered, 1024)[0]
                    if rendered
                    else ""
                )
                segments.append(("file", item, safe_caption))
        return segments

    @retry(RetryException, logger=logger)
    def __send_long_message(
            self, image: Optional[bytes], caption: str, sent_idx: set,
            disable_web_page_preview: Optional[bool] = None, **kwargs
    ):
        """
        发送长消息
        """

        reply_markup = kwargs.pop("reply_markup", None)
        segments = self._build_long_markdown_segments(caption, has_image=bool(image))

        ret = None
        for i, (kind, item, rendered_text) in enumerate(segments):
            if i in sent_idx:
                # 跳过已发送消息
                continue

            try:
                current_reply_markup = reply_markup if i == 0 else None

                if kind == "text":
                    msg_kwargs = dict(**kwargs)
                    if disable_web_page_preview is not None:
                        msg_kwargs["disable_web_page_preview"] = disable_web_page_preview
                    ret = self._bot.send_message(
                        **msg_kwargs,
                        text=rendered_text,
                        reply_markup=current_reply_markup,
                    )

                elif kind == "photo":
                    file_data = getattr(item, "file_data", image)
                    file_name = getattr(item, "file_name", "") or ""
                    if not file_name and isinstance(file_data, (bytes, bytearray)):
                        file_name, _ = detect_image_meta(bytes(file_data))
                    try:
                        ret = self.__send_photo(
                            **kwargs,
                            photo=(
                                file_name or "cover.jpg",
                                file_data,
                            ),
                            caption=rendered_text,
                            reply_markup=current_reply_markup,
                        )
                    except (RetryException, _PhotoUploadFailed) as err:
                        logger.warning(f"Telegram图文消息发送失败，降级为文本消息：{err}")
                        msg_kwargs = dict(**kwargs)
                        if disable_web_page_preview is not None:
                            msg_kwargs["disable_web_page_preview"] = disable_web_page_preview
                        ret = self._bot.send_message(
                            **msg_kwargs,
                            text=rendered_text,
                            reply_markup=current_reply_markup,
                        )

                elif kind == "file":
                    ret = self._bot.send_document(
                        **kwargs,
                        document=(item.file_name, item.file_data),
                        caption=rendered_text,
                        reply_markup=current_reply_markup,
                    )

                sent_idx.add(i)

            except (_TelegramRateLimitError, _ExtendedButtonRejectedError):
                raise
            except Exception as e:
                if _is_rate_limit_error(e):
                    raise _TelegramRateLimitError(
                        f"消息 [{i + 1}/{len(segments)}] 触发 429：{e}",
                        retry_after=_extract_retry_after_seconds(e),
                    ) from e
                if _is_extended_button_rejected_error(e):
                    raise _ExtendedButtonRejectedError(
                        f"消息 [{i + 1}/{len(segments)}] 按钮扩展字段被拒：{e}"
                    ) from e
                try:
                    raise RetryException(f"消息 [{i + 1}/{len(segments)}] 发送失败") from e
                except NameError:
                    raise

        return ret

    def register_commands(self, commands: Dict[str, dict]):
        """
        注册菜单命令
        """
        if not self._bot:
            return
        # 设置bot命令
        if commands:
            self._bot.delete_my_commands()
            self._bot.set_my_commands(
                commands=[
                    BotCommand(cmd[1:], str(desc.get("description")))
                    for cmd, desc in commands.items()
                ]
            )

    def delete_commands(self):
        """
        清理菜单命令
        """
        if not self._bot:
            return
        # 清理菜单命令
        self._bot.delete_my_commands()

    def stop(self) -> None:
        """
        停止Telegram消息接收服务
        """
        # 停止所有typing任务
        for chat_id in list(self._typing_tasks.keys()):
            self._stop_typing_task(chat_id)
        if self._telegram_token:
            with _TOKEN_TRANSPORT_LOCK:
                _TOKEN_TRANSPORT_CONFIGS.pop(self._telegram_token, None)
        if not self._bot:
            return

        self._bot.stop_bot()
        if self._polling_thread:
            self._polling_thread.join()
        self._polling_thread = None
        self._bot = None
        logger.info("Telegram消息接收服务已停止")

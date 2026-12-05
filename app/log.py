"""MoviePilot 多板块非阻塞日志引擎、上下文传播与脱敏过滤实现。"""

import asyncio
from contextlib import contextmanager
from contextvars import ContextVar, Token
from dataclasses import dataclass
from datetime import datetime
from functools import lru_cache
import logging
from logging.handlers import RotatingFileHandler
import os
from pathlib import Path
import queue
import re
import sys
import threading
import time
import traceback
from typing import Any, Callable, Dict, Iterator, List, Optional, Sequence, Tuple, Union
import uuid

import click
from pydantic import BaseModel, ConfigDict
from pydantic_settings import BaseSettings

from app.schemas.log import (
    LOG_SCOPE_SPEC_MAP,
    PLUGIN_LOG_BACKUP_COUNT,
    PLUGIN_LOG_MAX_FILE_SIZE_MB,
)
from app.schemas.types import LogScope
from app.utils.system import SystemUtils


class LogConfigModel(BaseModel):
    """
    Pydantic 配置模型，描述所有日志配置项及其类型和默认值
    """

    model_config = ConfigDict(extra="ignore")  # 忽略未定义的配置项

    # 配置文件目录
    CONFIG_DIR: Optional[str] = None
    # 是否为调试模式
    DEBUG: bool = False
    # 日志级别（DEBUG、INFO、WARNING、ERROR等）
    LOG_LEVEL: str = "INFO"
    # 日志文件最大大小（单位：MB）
    LOG_MAX_FILE_SIZE: int = 5
    # 备份的日志文件数量
    LOG_BACKUP_COUNT: int = 10
    # 全部日志文件磁盘总配额上限（单位：MB）
    LOG_TOTAL_MAX_SIZE_MB: int = 200
    # 控制台日志格式
    LOG_CONSOLE_FORMAT: str = "%(leveltext)s[%(name)s] %(asctime)s %(message)s"
    # 文件日志格式（兼容 app/doctor/checks.py 及旧版 CLI 正则）
    LOG_FILE_FORMAT: str = "【%(levelname)s】%(asctime)s - [%(scope_tag)s] %(message)s"
    # 异步文件写入队列大小
    ASYNC_FILE_QUEUE_SIZE: int = 16384
    # 异步文件写入线程数（保留兼容配置项）
    ASYNC_FILE_WORKERS: int = 2
    # 批量写入大小
    BATCH_WRITE_SIZE: int = 64
    # 批量写入刷新间隔（秒）
    WRITE_TIMEOUT: float = 0.2


class LogSettings(BaseSettings, LogConfigModel):
    """
    日志设置类
    """

    @property
    def CONFIG_PATH(self) -> Path:
        """获取配置目录路径。"""
        return SystemUtils.get_config_path(self.CONFIG_DIR)

    @property
    def LOG_PATH(self) -> Path:
        """
        获取日志存储路径
        """
        return self.CONFIG_PATH / "logs"

    @property
    def LOG_MAX_FILE_SIZE_BYTES(self) -> int:
        """
        将日志文件大小转换为字节（MB -> Bytes），保底 >= 1MB，防止配置 <= 0 禁用轮转撑爆磁盘。
        """
        try:
            size_mb = int(self.LOG_MAX_FILE_SIZE)
        except (TypeError, ValueError):
            size_mb = 5
        return max(1, size_mb) * 1024 * 1024

    model_config = ConfigDict(
        case_sensitive=True,
        env_file=SystemUtils.get_env_path(),
        env_file_encoding="utf-8",
    )


# 实例化日志设置
log_settings = LogSettings()

# 日志级别颜色映射
level_name_colors = {
    logging.DEBUG: lambda level_name: click.style(str(level_name), fg="cyan"),
    logging.INFO: lambda level_name: click.style(str(level_name), fg="green"),
    logging.WARNING: lambda level_name: click.style(str(level_name), fg="yellow"),
    logging.ERROR: lambda level_name: click.style(str(level_name), fg="red"),
    logging.CRITICAL: lambda level_name: click.style(str(level_name), fg="bright_red"),
}

# 合法的单个业务/系统板块集合（不含汇总板块 all）
VALID_INDIVIDUAL_SCOPES = frozenset(
    scope.value for scope in LogScope if scope != LogScope.ALL
)

# 业务编排上下文中，其下属核心业务模块的 INFO+ 日志同步镜像写入各自静态板块
_MIRROR_SOURCE_CONTEXT_SCOPES = frozenset(
    {LogScope.SUBSCRIBE.value, LogScope.WORKFLOW.value}
)
_MIRROR_TARGET_STATIC_SCOPES = frozenset(
    {LogScope.DOWNLOAD.value, LogScope.TRANSFER.value, LogScope.SEARCH.value}
)

# 静态归属映射查找集合
_SEARCH_CHAINS = frozenset({"search.py", "site.py", "torrents.py"})
_SEARCH_ENDPOINTS = frozenset({"search.py", "site.py", "torrent.py"})
_SEARCH_HELPERS = frozenset(
    {
        "site.py",
        "rss.py",
        "torrent.py",
        "rule.py",
        "cloudflare.py",
        "browser.py",
        "ocr.py",
    }
)
_DOWNLOAD_MODULES = frozenset({"qbittorrent", "transmission", "rtorrent"})
_DOWNLOAD_HELPERS = frozenset({"downloader.py", "directory.py"})
_TRANSFER_CHAINS = frozenset({"transfer.py", "storage.py"})
_TRANSFER_MODULES = frozenset({"filemanager"})
_TRANSFER_HELPERS = frozenset({"scraper.py", "nfo.py", "storage.py", "format.py"})
_TRANSFER_ENDPOINTS = frozenset({"transfer.py", "storage.py", "history.py"})
_METADATA_CHAINS = frozenset(
    {
        "media.py",
        "tmdb.py",
        "tvdb.py",
        "douban.py",
        "bangumi.py",
        "anilist.py",
        "words.py",
        "recommend.py",
    }
)
_METADATA_MODULES = frozenset(
    {"themoviedb", "thetvdb", "douban", "bangumi", "anilist", "fanart"}
)
_METADATA_ENDPOINTS = frozenset(
    {
        "media.py",
        "tmdb.py",
        "douban.py",
        "bangumi.py",
        "anilist.py",
        "discover.py",
        "recommend.py",
    }
)
_MEDIASERVER_CHAINS = frozenset({"mediaserver.py", "webhook.py"})
_MEDIASERVER_MODULES = frozenset(
    {"emby", "jellyfin", "plex", "trimemedia", "zspace", "ugreen", "vyo"}
)
_MEDIASERVER_ENDPOINTS = frozenset({"mediaserver.py", "webhook.py"})
_NOTIFICATION_CHAINS = frozenset({"message.py", "notification.py"})
_NOTIFICATION_MODULES = frozenset({"telegram", "wechat", "apppush"})
_NOTIFICATION_HELPERS = frozenset({"message.py", "notification.py", "interaction.py"})
_NOTIFICATION_ENDPOINTS = frozenset({"message.py", "notification.py", "mcp.py"})

# 归档轮转文件匹配正则（如 moviepilot.log.1、subscribe.log.3）
_ROTATED_LOG_FILE_RE = re.compile(r"\.log\.(\d+)$")

# 多行日志业务续行防注入缩进前缀（与 app/doctor/checks.py 共享单一事实来源）
LOG_CONTINUATION_PREFIX = "  | "

# 匹配可被磁盘解析器或 Doctor 识别为独立记录头的行首标记（用于拦截异常栈内夹带伪造日志头）
_FORGED_HEADER_LINE_RE = re.compile(
    r"^(?:\x1b\[[0-9;]*m)*(?:【(?:DEBUG|INFO|WARNING|WARN|ERROR|CRITICAL)】|"
    r"(?:DEBUG|INFO|WARNING|WARN|ERROR|CRITICAL):)"
)

# 保存标准库 RotatingFileHandler 原始类引用，既支持安全子类又兼容测试 monkeypatch
_STDLIB_ROTATING_FILE_HANDLER = RotatingFileHandler


@dataclass(frozen=True)
class LogContext:
    """
    当前执行链路的日志追踪上下文（不可变对象，支持 ContextVar 跨线程安全传播）。
    """

    scope: Optional[str] = None
    trace_id: Optional[str] = None
    subscribe_id: Optional[int] = None
    workflow_id: Optional[int] = None
    job_id: Optional[str] = None
    plugin_id: Optional[str] = None


_LOG_CONTEXT: ContextVar[LogContext] = ContextVar(
    "moviepilot_log_context",
    default=LogContext(),
)


def new_trace_id() -> str:
    """生成 8 位十六进制短链路追踪 ID。"""
    return uuid.uuid4().hex[:8]


def _normalize_scope_value(scope: Optional[Union[LogScope, str]]) -> Optional[str]:
    """将板块枚举或字符串规范为合法的非 all 板块名，无效时返回 None。"""
    if scope is None:
        return None
    value = scope.value if isinstance(scope, LogScope) else str(scope).strip().lower()
    if value in VALID_INDIVIDUAL_SCOPES:
        return value
    return None


def get_log_context() -> LogContext:
    """获取当前线程或协程绑定的日志追踪上下文。"""
    return _LOG_CONTEXT.get()


def set_log_context(
    *,
    scope: Optional[Union[LogScope, str]] = None,
    trace_id: Optional[str] = None,
    subscribe_id: Optional[int] = None,
    workflow_id: Optional[int] = None,
    job_id: Optional[str] = None,
    plugin_id: Optional[str] = None,
    replace: bool = False,
) -> Token[LogContext]:
    """
    设置日志追踪上下文并返回用于还原的 ContextVar Token。

    :param scope: 业务日志板块
    :param trace_id: 链路追踪短 ID
    :param subscribe_id: 关联订阅 ID
    :param workflow_id: 关联工作流 ID
    :param job_id: 关联定时任务 ID
    :param plugin_id: 关联插件 ID
    :param replace: 为 True 时不继承外层未传字段，直接覆盖
    :return: ContextVar Token，供 reset_log_context 还原
    """
    current = LogContext() if replace else _LOG_CONTEXT.get()
    normalized_scope = _normalize_scope_value(scope) if scope is not None else current.scope
    new_ctx = LogContext(
        scope=normalized_scope,
        trace_id=trace_id if trace_id is not None else current.trace_id,
        subscribe_id=subscribe_id if subscribe_id is not None else current.subscribe_id,
        workflow_id=workflow_id if workflow_id is not None else current.workflow_id,
        job_id=job_id if job_id is not None else current.job_id,
        plugin_id=plugin_id if plugin_id is not None else current.plugin_id,
    )
    return _LOG_CONTEXT.set(new_ctx)


def reset_log_context(token: Token[LogContext]) -> None:
    """根据 Token 精确还原上一层日志追踪上下文。"""
    _LOG_CONTEXT.reset(token)


@contextmanager
def log_context(
    scope: Optional[Union[LogScope, str]] = None,
    trace_id: Optional[str] = None,
    subscribe_id: Optional[int] = None,
    workflow_id: Optional[int] = None,
    job_id: Optional[str] = None,
    plugin_id: Optional[str] = None,
) -> Iterator[LogContext]:
    """
    以嵌套叠加方式绑定日志追踪上下文，退出作用域时自动还原。

    未传入（为 None）的字段自动继承外层上下文；显式传入的非 None 字段在当前作用域内生效。
    """
    token = set_log_context(
        scope=scope,
        trace_id=trace_id,
        subscribe_id=subscribe_id,
        workflow_id=workflow_id,
        job_id=job_id,
        plugin_id=plugin_id,
    )
    try:
        yield _LOG_CONTEXT.get()
    finally:
        _LOG_CONTEXT.reset(token)


_SAFE_LOG_FILENAME_RE = re.compile(r"^[A-Za-z0-9_-]+$")


def _sanitize_inline_tag(value: str) -> str:
    """清理范围标签分段中的换行注入、结构分隔字符及路径穿越符号，防止伪造日志头或越界写盘。"""
    first_line = value.replace("\r\n", "\n").replace("\r", "\n").split("\n", 1)[0]
    cleaned = (
        first_line.replace("[", "_")
        .replace("]", "_")
        .replace("|", "_")
        .replace("/", "_")
        .replace("\\", "_")
        .replace("..", "_")
        .strip()
    )
    return cleaned


def _resolve_safe_child_log_path(parent_dir: Path, raw_stem: str) -> Optional[Path]:
    """
    将插件/独立日志名称严格归一化为 ^[A-Za-z0-9_-]+$ 并校验解析路径严格落在目标目录内。
    """
    normalized = _sanitize_inline_tag(str(raw_stem or ""))
    if not normalized or not _SAFE_LOG_FILENAME_RE.fullmatch(normalized):
        return None
    candidate = parent_dir / f"{normalized}.log"
    try:
        resolved_parent = parent_dir.resolve()
        resolved_candidate = candidate.resolve()
        if resolved_parent not in resolved_candidate.parents:
            return None
    except OSError:
        return None
    return candidate


def _sanitize_multiline_message(text: str) -> str:
    """
    为单条日志业务正文中内嵌换行后的每一续行添加缩进前缀，阻断日志伪造注入。

    将 ``\\r\\n``、``\\r``、``\\n`` 规范化为 ``\\n`` 并在续行前追加 ``LOG_CONTINUATION_PREFIX``，
    使磁盘回读解析器与 Doctor 始终将其归属为原记录的多行正文，而不拆分为独立记录。
    """
    if "\n" not in text and "\r" not in text:
        return text
    normalized = text.replace("\r\n", "\n").replace("\r", "\n")
    lines = normalized.split("\n")
    return "\n".join(
        [lines[0], *(f"{LOG_CONTINUATION_PREFIX}{line}" for line in lines[1:])]
    )


def _guard_forged_continuation_headers(rendered: str) -> str:
    """
    防护异常堆栈或调用栈等非业务续行中夹带的伪造日志头行。

    保持正常 Python Traceback 原生行格式不变，仅对第 2 行起以日志级别头开头的行追加缩进前缀。
    """
    if "\n" not in rendered:
        return rendered
    lines = rendered.split("\n")
    changed = False
    for idx in range(1, len(lines)):
        line = lines[idx]
        if not line.startswith(LOG_CONTINUATION_PREFIX) and _FORGED_HEADER_LINE_RE.match(line):
            lines[idx] = f"{LOG_CONTINUATION_PREFIX}{line}"
            changed = True
    return "\n".join(lines) if changed else rendered


def format_scope_tag(
    scope: str,
    *,
    subscribe_id: Optional[int] = None,
    workflow_id: Optional[int] = None,
    job_id: Optional[str] = None,
    plugin_id: Optional[str] = None,
    trace_id: Optional[str] = None,
) -> str:
    """
    生成落盘方括号内的范围与追踪标签（如 ``subscribe|sub=42|trace=a1b2c3d4``）。
    """
    parts = [_sanitize_inline_tag(scope) or LogScope.SYSTEM.value]
    if subscribe_id is not None:
        parts.append(f"sub={subscribe_id}")
    if workflow_id is not None:
        parts.append(f"wf={workflow_id}")
    if job_id:
        safe_job = _sanitize_inline_tag(str(job_id))
        if safe_job:
            parts.append(f"job={safe_job}")
    if plugin_id:
        safe_plugin = _sanitize_inline_tag(str(plugin_id))
        if safe_plugin:
            parts.append(f"plugin={safe_plugin}")
    if trace_id:
        safe_trace = _sanitize_inline_tag(str(trace_id))
        if safe_trace:
            parts.append(f"trace={safe_trace}")
    return "|".join(parts)


class SensitiveMaskFilter(logging.Filter):
    """
    日志敏感凭据脱敏过滤器，作为日志引擎与 Doctor 诊断共享的统一脱敏基准。

    自动遮罩 URL 编码凭据、下划线/连字符前缀敏感键、多段 Cookie、裸 Telegram Bot Token、
    全协议 URL 内嵌口令、标准及非标准 Authorization 头、转义/异引号 JSON 敏感字段、
    全系列 GitHub Token 与 JWT，防止敏感凭据泄露到控制台、内存缓冲、SSE 流或磁盘日志。
    """

    REDACTED = "<REDACTED>"

    # 统一敏感键名片段：允许下划线/连字符/驼峰前缀（如 tmdb_api_key、client_secret、telegram_token、my_passkey）
    _SENSITIVE_KEY = (
        r"[a-z0-9_-]*(?:api[_-]?token|api[_-]?key|apikey|access[_-]?token|"
        r"refresh[_-]?token|auth[_-]?token|secret[_-]?key|private[_-]?key|"
        r"token|password|passwd|secret|cookie|passkey|authorization)"
    )

    # 快速触发预检正则：99% 常规日志直接跳过多轮替换，降低高频路径 CPU 消耗
    _QUICK_CHECK_RE = re.compile(
        r"(?i)(?:token|password|passwd|secret|cookie|passkey|authorization|apikey|api[_-]?key|"
        r"private[_-]?key|gh[pousr]_|github_pat_|eyJ|bot\d{6,}:|://[^/\s:@]*:[^/\s@]+@)"
    )

    _PATTERNS: Tuple[Tuple[re.Pattern[str], str], ...] = (
        # 1. 转义 JSON 双引号敏感键值对（如 \"passkey\": \"SECRET\"、\"password\": \"abc'SECRET\"）
        (
            re.compile(
                r"(?i)(\\\"" + _SENSITIVE_KEY + r"\\\"\s*[:=]\s*\\\")"
                r"(?:(?!\\\")[^\r\n])+?"
                r"(\\\")"
            ),
            r"\1<REDACTED>\2",
        ),
        # 2. 标准双引号敏感键值对（支持 JSON 键与无引号键，如 {"password": "abc'SECRET"}、Token="SECRET"）
        (
            re.compile(
                r"(?i)((?:\"" + _SENSITIVE_KEY + r"\"|\b" + _SENSITIVE_KEY + r"\b)\s*[:=]\s*\")"
                r"(?:\\.|[^\"\\\r\n])+"
                r"(\")"
            ),
            r"\1<REDACTED>\2",
        ),
        # 3. 标准单引号敏感键值对（支持 Python dict 与无引号键，如 {'password': 'abc"SECRET'}、cookie='...'）
        (
            re.compile(
                r"(?i)((?:'" + _SENSITIVE_KEY + r"'|\b" + _SENSITIVE_KEY + r"\b)\s*[:=]\s*')"
                r"(?:\\.|[^'\\\r\n])+"
                r"(')"
            ),
            r"\1<REDACTED>\2",
        ),
        # 4. URL 编码敏感查询参数（如 %26token%3DSECRET、%3Fapikey%3DSECRET、%26tmdb_api_key%3DSECRET）
        (
            re.compile(
                r"(?i)((?:%3f|%26|%3b|[?&;\s,\"'(=]|^)" + _SENSITIVE_KEY + r"%3d)"
                r"(?:(?!%26|%23|%3b|%2c|%20|%0a|%0d|%22|%27)[^\s&;#,'\"\}\]])+"
            ),
            r"\1<REDACTED>",
        ),
        # 5. HTTP Authorization 头（覆盖 Bearer/Basic/Token/ApiKey 及任意自定义 Scheme 单凭据）
        (
            re.compile(
                r"(?i)(\bauthorization\s*[:=]\s*[a-z0-9._-]+\s+)"
                r"(?![a-z0-9._-]+\s*=)([^\s,;\"'&}\]]+)"
            ),
            r"\1<REDACTED>",
        ),
        # 6. 冒号与等号多段 Cookie（含异常堆栈内 cookie=uid=1; pass=SECRET; sid=SECRET，直达行尾或引号）
        (
            re.compile(
                r"(?i)(\b[a-z0-9_-]*(?:set-)?cookie\b\s*[:=]\s*)"
                r"(?!\\?[\"'])([^\"'\r\n]+)"
            ),
            r"\1<REDACTED>",
        ),
        # 7. URL 查询参数与普通无引号 key=value / key: value（含下划线前缀与无 Scheme Authorization）
        (
            re.compile(
                r"(?i)(\b" + _SENSITIVE_KEY + r"\b\s*[:=]\s*)"
                r"(?!\\?[\"'])(?![a-z0-9._-]+\s+<REDACTED>)([^\s&;,'\"\}\]]+)"
            ),
            r"\1<REDACTED>",
        ),
        # 8. GitHub 全系列访问令牌（ghp_/gho_/ghu_/ghs_/ghr_/github_pat_）
        (re.compile(r"\bgh[pousr]_[A-Za-z0-9_]{20,}\b"), "<REDACTED>"),
        (re.compile(r"\bgithub_pat_[A-Za-z0-9_]{20,}\b"), "<REDACTED>"),
        # 9. JWT 令牌
        (
            re.compile(r"\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b"),
            "<REDACTED>",
        ),
        # 10. Telegram Bot Token（覆盖完整 URL 与裸 bot<id>:<token>）
        (
            re.compile(r"(?i)(?<![A-Za-z0-9])(bot)\d{6,}:[A-Za-z0-9_-]{20,}"),
            r"\1<REDACTED>",
        ),
        # 11. 任意协议 URL 内嵌凭据（含空用户名，如 https/socks5/redis/postgresql://user:pass@host）
        (
            re.compile(r"([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]*:)([^/\s@]+)(@)"),
            r"\1<REDACTED>\3",
        ),
    )

    @classmethod
    def mask_text(cls, text: str) -> str:
        """
        对单段日志文本执行幂等敏感凭据脱敏。

        :param text: 原始日志文本
        :return: 脱敏后的安全文本
        """
        if not text or not cls._QUICK_CHECK_RE.search(text):
            return text
        masked = text
        for pattern, replacement in cls._PATTERNS:
            masked = pattern.sub(replacement, masked)
        return masked

    def filter(self, record: logging.LogRecord) -> bool:
        """对标准 LogRecord 的消息正文（含懒参数）与原始正文应用脱敏过滤并始终放行记录。"""
        if record.args:
            try:
                rendered_msg = record.getMessage()
            except Exception:
                rendered_msg = str(record.msg)
            record.msg = self.mask_text(rendered_msg)
            record.args = ()
        elif isinstance(record.msg, str):
            record.msg = self.mask_text(record.msg)
        raw_message = getattr(record, "raw_message", None)
        if isinstance(raw_message, str):
            record.raw_message = self.mask_text(raw_message)
        return True


def _format_record_with_hardening(
    formatter: logging.Formatter,
    record: logging.LogRecord,
    *,
    override_message: Optional[str] = None,
) -> str:
    """
    安全格式化单条 LogRecord：展开懒参数、隔离业务内嵌换行、防护异常内嵌伪造头并全量脱敏。
    """
    if override_message is not None:
        base_message = override_message
    else:
        try:
            base_message = record.getMessage()
        except Exception:
            base_message = str(record.msg)

    safe_message = _sanitize_multiline_message(SensitiveMaskFilter.mask_text(base_message))
    original_msg = record.msg
    original_args = record.args
    record.msg = safe_message
    record.args = ()
    try:
        rendered = logging.Formatter.format(formatter, record)
    finally:
        record.msg = original_msg
        record.args = original_args

    rendered = _guard_forged_continuation_headers(rendered)
    return SensitiveMaskFilter.mask_text(rendered)


class CustomFormatter(logging.Formatter):
    """
    自定义控制台日志输出格式，内置防伪造换行缩进与完整输出（含异常堆栈和懒参数）脱敏。
    """

    def __init__(self, fmt: Optional[str] = None):
        super().__init__(fmt)

    def format(self, record: logging.LogRecord) -> str:
        """格式化控制台日志行，附加彩色日志级别前缀并对完整格式化结果执行脱敏与防注入。"""
        separator = " " * (8 - len(record.levelname))
        record.leveltext = (
            level_name_colors[record.levelno](record.levelname + ":") + separator
        )
        return _format_record_with_hardening(self, record)


class ScopeFileFormatter(logging.Formatter):
    """
    支持范围标签 ``%(scope_tag)s`` 与 ``%(caller)s`` 的文件日志格式化器。

    同时兼容默认格式与自定义热更新格式，确保自定义格式同时包含 ``%(caller)s`` 与
    ``%(message)s`` 时不会重复输出调用者文件名，对内嵌换行执行防伪造缩进并对完整结果全量脱敏。
    """

    def format(self, record: logging.LogRecord) -> str:
        """格式化单条落盘日志记录，阻断伪造日志头注入并对最终异常堆栈与参数一并执行脱敏。"""
        if not hasattr(record, "scope_tag") or not getattr(record, "scope_tag"):
            record.scope_tag = LogScope.SYSTEM.value
        else:
            cleaned_tag = (
                str(record.scope_tag)
                .replace("\r", " ")
                .replace("\n", " ")
                .replace("[", "_")
                .replace("]", "_")
                .strip()
            )
            record.scope_tag = cleaned_tag or LogScope.SYSTEM.value
        if not hasattr(record, "caller"):
            record.caller = ""
        else:
            record.caller = _sanitize_inline_tag(str(record.caller))

        fmt = getattr(self, "_fmt", "") or ""
        raw_message = getattr(record, "raw_message", None)
        override_message: Optional[str] = None
        if "%(caller)s" in fmt and "%(message)s" in fmt and isinstance(raw_message, str):
            override_message = raw_message
        return _format_record_with_hardening(
            self,
            record,
            override_message=override_message,
        )


def _normalize_exc_info(exc_info: Any) -> Optional[Tuple[Any, Any, Any]]:
    """
    在调用方线程把异常信息规范化为标准异常三元组。
    """
    if not exc_info:
        return None
    if isinstance(exc_info, BaseException):
        return (type(exc_info), exc_info, exc_info.__traceback__)
    if isinstance(exc_info, tuple) and len(exc_info) == 3:
        if exc_info[0] is None and exc_info[1] is None and exc_info[2] is None:
            return None
        return exc_info
    current = sys.exc_info()
    if current[0] is None and current[1] is None and current[2] is None:
        return None
    return current


# 当前模块文件的规范化路径，用于动态跳过 app/log.py 自身调用帧
_LOG_FILE_PATH = os.path.normcase(os.path.abspath(__file__))

# 线程局部元数据槽：在保持 write_log(level, message, file_path, exc_info) 签名不变的前提下传递 scope_tag/caller
_PENDING_LOG_META = threading.local()

# 内存 RingBuffer 与实时广播器的可注册接收回调（避免 app/log.py 顶层反向依赖 app/helper/log.py）
_RECORD_SINK: Optional[Callable[..., Any]] = None
_RECORD_SINK_LOCK = threading.Lock()


def register_record_sink(sink: Optional[Callable[..., Any]]) -> None:
    """
    注册日志结构化记录接收回调（通常由 LogHelper 注册）。

    :param sink: 接收结构化日志记录的回调函数，传 None 可清空
    """
    global _RECORD_SINK  # pylint: disable=global-statement
    with _RECORD_SINK_LOCK:
        _RECORD_SINK = sink


def _get_record_sink() -> Optional[Callable[..., Any]]:
    """获取或延迟初始化结构化日志接收回调。"""
    global _RECORD_SINK  # pylint: disable=global-statement
    sink = _RECORD_SINK
    if sink is not None:
        return sink
    with _RECORD_SINK_LOCK:
        if _RECORD_SINK is None:
            try:
                # 延迟导入避免 app.log 与 app.helper.log / app.core.config 循环依赖
                # pylint: disable=import-outside-toplevel
                from app.helper.log import LogHelper

                _RECORD_SINK = LogHelper().record
            except Exception:
                return None
        return _RECORD_SINK


def _get_current_log_level() -> int:
    """
    获取当前配置生效的日志级别数值。
    """
    if log_settings.DEBUG:
        return logging.DEBUG
    return getattr(logging, str(log_settings.LOG_LEVEL).upper(), logging.INFO)


def _resolve_static_scope_from_app_parts(app_parts: Tuple[str, ...]) -> Tuple[str, bool]:
    """
    根据 ``app/`` 之后的相对路径段解析静态日志板块及高频隔离区标记。

    :param app_parts: ``app`` 之后的路径组成部分元组
    :return: ``(static_scope, is_isolated_source)``
    """
    if not app_parts:
        return LogScope.SYSTEM.value, False

    first = app_parts[0].lower()
    second = app_parts[1].lower() if len(app_parts) >= 2 else ""
    third = app_parts[2].lower() if len(app_parts) >= 3 else ""

    # 1. 插件运行（plugins/<id>/、core/plugin.py、helper/{plugin,market}.py、endpoints/plugin.py）
    if first == "plugins":
        return LogScope.PLUGIN.value, False
    if first == "core" and second == "plugin.py":
        return LogScope.PLUGIN.value, False
    if first == "helper" and second in {"plugin.py", "market.py"}:
        return LogScope.PLUGIN.value, False

    # 2. 兼容 app/api/endpoints/<file>.py 与测试虚拟路径 app/endpoints/<file>.py
    endpoint_file: Optional[str] = None
    if first == "api" and second == "endpoints" and third:
        endpoint_file = third
    elif first == "endpoints" and second:
        endpoint_file = second

    if endpoint_file:
        if endpoint_file == "plugin.py":
            return LogScope.PLUGIN.value, False
        if endpoint_file == "subscribe.py":
            return LogScope.SUBSCRIBE.value, False
        if endpoint_file in _SEARCH_ENDPOINTS:
            return LogScope.SEARCH.value, False
        if endpoint_file == "download.py":
            return LogScope.DOWNLOAD.value, False
        if endpoint_file in _TRANSFER_ENDPOINTS:
            return LogScope.TRANSFER.value, False
        if endpoint_file in _METADATA_ENDPOINTS:
            return LogScope.METADATA.value, True
        if endpoint_file in _MEDIASERVER_ENDPOINTS:
            return LogScope.MEDIASERVER.value, True
        if endpoint_file == "workflow.py":
            return LogScope.WORKFLOW.value, False
        if endpoint_file in _NOTIFICATION_ENDPOINTS:
            return LogScope.NOTIFICATION.value, False
        return LogScope.SYSTEM.value, False

    # 3. Chain 层
    if first == "chain" and second:
        if second == "subscribe.py":
            return LogScope.SUBSCRIBE.value, False
        if second in _SEARCH_CHAINS:
            return LogScope.SEARCH.value, False
        if second == "download.py":
            return LogScope.DOWNLOAD.value, False
        if second in _TRANSFER_CHAINS:
            return LogScope.TRANSFER.value, False
        if second in _METADATA_CHAINS:
            return LogScope.METADATA.value, True
        if second in _MEDIASERVER_CHAINS:
            return LogScope.MEDIASERVER.value, True
        if second == "workflow.py":
            return LogScope.WORKFLOW.value, False
        if second in _NOTIFICATION_CHAINS:
            return LogScope.NOTIFICATION.value, False
        return LogScope.SYSTEM.value, False

    # 4. Module 层
    if first == "modules" and second:
        if second == "indexer":
            return LogScope.SEARCH.value, False
        if second in _DOWNLOAD_MODULES:
            return LogScope.DOWNLOAD.value, False
        if second in _TRANSFER_MODULES:
            return LogScope.TRANSFER.value, False
        if second in _METADATA_MODULES:
            return LogScope.METADATA.value, True
        if second in _MEDIASERVER_MODULES:
            return LogScope.MEDIASERVER.value, True
        if second in _NOTIFICATION_MODULES:
            return LogScope.NOTIFICATION.value, False
        return LogScope.SYSTEM.value, False

    # 5. Helper 层
    if first == "helper" and second:
        if second == "torrent.py":
            return LogScope.SEARCH.value, True
        if (
            second in _SEARCH_HELPERS
            or second.startswith("sites")
            or second.startswith("cookie")
        ):
            return LogScope.SEARCH.value, False
        if second in _DOWNLOAD_HELPERS:
            return LogScope.DOWNLOAD.value, False
        if second in _TRANSFER_HELPERS:
            return LogScope.TRANSFER.value, False
        if second == "words.py" or second.startswith("discover_"):
            return LogScope.METADATA.value, True
        if second == "mediaserver.py":
            return LogScope.MEDIASERVER.value, True
        if second in _NOTIFICATION_HELPERS:
            return LogScope.NOTIFICATION.value, False
        return LogScope.SYSTEM.value, False

    # 6. DB / Oper 层
    if first == "db" and second:
        if second.startswith("subscribe") and second.endswith("_oper.py"):
            return LogScope.SUBSCRIBE.value, False
        if second.startswith("download") and second.endswith("_oper.py"):
            return LogScope.DOWNLOAD.value, False
        if second == "transferhistory_oper.py":
            return LogScope.TRANSFER.value, False
        if second == "mediaserver_oper.py":
            return LogScope.MEDIASERVER.value, True
        if second == "workflow_oper.py":
            return LogScope.WORKFLOW.value, False
        if second.startswith("site") and second.endswith("_oper.py"):
            return LogScope.SEARCH.value, False
        if second == "message_oper.py":
            return LogScope.NOTIFICATION.value, False
        return LogScope.SYSTEM.value, False

    # 7. Core / Meta 识别高频隔离区
    if first == "core" and second in {"meta", "metainfo.py"}:
        return LogScope.METADATA.value, True

    # 8. 工作流与计划任务
    if first in {"workflow", "scheduler.py"}:
        return LogScope.WORKFLOW.value, False

    # 9. 通知、命令与 Agent
    if first in {"command", "agent"}:
        return LogScope.NOTIFICATION.value, False

    # 10. 目录监控（monitor.py / monitor/）
    if first.startswith("monitor"):
        return LogScope.TRANSFER.value, False

    # 11. 其余（main.py, factory.py, startup/, core/, db/, doctor/, utils/ 等）归入 system
    return LogScope.SYSTEM.value, False


@lru_cache(maxsize=2048)
def _inspect_code_filename(
    filename: str,
) -> Tuple[str, Optional[str], bool, bool, bool, str, bool]:
    """
    静态解析并缓存代码文件路径的调用者元数据与日志板块归属，避免每条日志重复构造 Path。

    :param filename: 栈帧代码文件路径（frame.f_code.co_filename）
    :return: ``(caller_name, plugin_id_from_file, should_continue, is_entry_frame,
             is_self_frame, static_scope, is_isolated_source)``
    """
    is_self_frame = (
        filename == __file__
        or os.path.normcase(os.path.abspath(filename)) == _LOG_FILE_PATH
    )
    parts = Path(filename).parts
    if not parts:
        return "log.py", None, False, True, is_self_frame, LogScope.SYSTEM.value, False

    if parts[-1] == "__init__.py" and len(parts) >= 2:
        caller_name = parts[-2]
    else:
        caller_name = parts[-1]

    is_app_frame = "app" in parts
    plugin_id: Optional[str] = None
    static_scope = LogScope.SYSTEM.value
    is_isolated_source = False

    if is_app_frame:
        # 取最靠近路径末尾的 app 段，防止外层目录恰巧也叫 app
        app_index = len(parts) - 1 - parts[::-1].index("app")
        app_rel_parts = parts[app_index + 1 :]
        if "plugins" in app_rel_parts:
            plugins_index = app_rel_parts.index("plugins")
            if plugins_index + 1 < len(app_rel_parts):
                plugin_candidate = app_rel_parts[plugins_index + 1]
                plugin_id = (
                    "plugin" if plugin_candidate == "__init__.py" else plugin_candidate
                )
        static_scope, is_isolated_source = _resolve_static_scope_from_app_parts(
            app_rel_parts
        )

    is_entry_frame = is_app_frame and "main.py" in parts
    should_continue = is_app_frame or len(parts) == 1
    return (
        caller_name,
        plugin_id,
        should_continue,
        is_entry_frame,
        is_self_frame,
        static_scope,
        is_isolated_source,
    )


class _FlushSignal:
    """后台写线程刷盘屏障信号"""

    __slots__ = ("event",)

    def __init__(self, event: threading.Event):
        self.event = event


class _ReloadSignal:
    """后台写线程热更新文件处理器配置信号"""

    __slots__ = ("event",)

    def __init__(self, event: threading.Event):
        self.event = event


class LogEntry:
    """
    日志条目（支持单目标或多目标批落盘，单条日志仅入队列一次）
    """

    __slots__ = (
        "level",
        "message",
        "file_path",
        "timestamp",
        "exc_info",
        "scope_tag",
        "caller",
        "raw_message",
        "max_bytes",
        "backup_count",
        "targets",
    )

    def __init__(
        self,
        level: str,
        message: str,
        file_path: Path,
        timestamp: Optional[datetime] = None,
        exc_info: Optional[Tuple[Any, Any, Any]] = None,
        scope_tag: Optional[str] = None,
        caller: Optional[str] = None,
        raw_message: Optional[str] = None,
        max_bytes: Optional[int] = None,
        backup_count: Optional[int] = None,
        targets: Optional[Sequence[Tuple[Path, Optional[int], Optional[int]]]] = None,
    ):
        self.level = level
        self.message = message
        self.file_path = file_path
        self.timestamp = timestamp or datetime.now()
        self.exc_info = exc_info
        self.scope_tag = scope_tag
        self.caller = caller
        self.raw_message = raw_message
        self.max_bytes = max_bytes
        self.backup_count = backup_count
        self.targets: Optional[Tuple[Tuple[Path, Optional[int], Optional[int]], ...]] = (
            tuple(targets) if targets else None
        )

    def get_targets(self) -> Tuple[Tuple[Path, Optional[int], Optional[int]], ...]:
        """
        获取当前日志条目的全部磁盘落盘目标及对应轮转配额元组。

        :return: ``((file_path, max_bytes, backup_count), ...)``
        """
        if self.targets:
            return self.targets
        return ((self.file_path, self.max_bytes, self.backup_count),)


class _SafeRotatingFileHandler(RotatingFileHandler):
    """与磁盘配额清理严格互斥且容忍并发缺卷的安全滚动文件处理器。"""

    def _open(self):
        """打开底层日志文件前确保父目录存在，防止极端清理场景触发 FileNotFoundError。"""
        parent_dir = os.path.dirname(self.baseFilename)
        if parent_dir:
            os.makedirs(parent_dir, exist_ok=True)
        return super()._open()

    def doRollover(self) -> None:
        """在滚动/配额互斥锁保护下执行日志轮转，容忍历史卷瞬时消失并不丢失当前活跃日志。"""
        with NonBlockingFileHandler._rollover_lock:
            if self.stream:
                self.stream.close()
                self.stream = None
            if self.backupCount > 0:
                for idx in range(self.backupCount - 1, 0, -1):
                    sfn = self.rotation_filename(f"{self.baseFilename}.{idx}")
                    dfn = self.rotation_filename(f"{self.baseFilename}.{idx + 1}")
                    if os.path.exists(sfn):
                        try:
                            if os.path.exists(dfn):
                                os.remove(dfn)
                        except OSError:
                            pass
                        try:
                            os.rename(sfn, dfn)
                        except OSError:
                            # 历史归档卷可能已被外部或配额回收清理，安全跳过避免中断主文件滚动
                            continue
                dfn = self.rotation_filename(f"{self.baseFilename}.1")
                try:
                    if os.path.exists(dfn):
                        os.remove(dfn)
                except OSError:
                    pass
                try:
                    if os.path.exists(self.baseFilename):
                        self.rotate(self.baseFilename, dfn)
                except OSError:
                    pass
            if not self.delay:
                self.stream = self._open()


class NonBlockingFileHandler:
    """
    非阻塞文件处理器 - 通过单一后台写线程与 RotatingFileHandler 批量落盘并支持滚动与总磁盘配额护栏
    """

    _instance = None
    _lock = threading.Lock()
    # 保护 doRollover() 与 enforce_disk_quota() 严格互斥，避免并发重命名/删卷触发 FileNotFoundError
    _rollover_lock = threading.RLock()
    _stop_sentinel = object()

    @staticmethod
    def rollover_lock() -> threading.RLock:
        """返回日志轮转与磁盘配额清理共享的可重入锁，供并发枚举与打包兜底复用。"""
        return NonBlockingFileHandler._rollover_lock
    _debug_drop_ratio = 0.8
    _high_priority_levels = frozenset({"ERROR", "CRITICAL", "FATAL"})
    _high_priority_put_timeout = 0.1
    _quota_check_interval = 10.0

    def __new__(cls):
        if cls._instance is None:
            with cls._lock:
                if cls._instance is None:
                    cls._instance = super().__new__(cls)
        return cls._instance

    def __init__(self):
        if hasattr(self, "_initialized"):
            return

        self._initialized = True
        self._state_lock = threading.RLock()
        self._handlers_lock = threading.Lock()
        self._rotating_handlers: Dict[Path, RotatingFileHandler] = {}
        # 记录每个文件处理器对应的显式轮转配额；None 表示跟随全局 LOG_MAX_FILE_SIZE / LOG_BACKUP_COUNT
        self._handler_quotas: Dict[Path, Optional[Tuple[int, int]]] = {}
        queue_size = max(1, int(log_settings.ASYNC_FILE_QUEUE_SIZE))
        self._write_queue: queue.Queue = queue.Queue(maxsize=queue_size)
        self._executor = None
        self._dropped_debug_count = 0
        self._dropped_overflow_count = 0
        self._last_quota_check = 0.0
        self._running = True

        # 启动单一后台守护写线程，统一消费同步与异步线程提交的日志
        self._write_thread = threading.Thread(
            target=self._batch_writer,
            name="LogFileWriter",
            daemon=True,
        )
        self._write_thread.start()

    def _get_rotating_handler(
        self,
        file_path: Path,
        max_bytes: Optional[int] = None,
        backup_count: Optional[int] = None,
    ) -> RotatingFileHandler:
        """
        获取或创建 RotatingFileHandler 实例，支持按板块配置独立轮转配额。
        """
        with self._handlers_lock:
            if file_path not in self._rotating_handlers:
                file_path.parent.mkdir(parents=True, exist_ok=True)
                effective_max_bytes = (
                    max_bytes
                    if max_bytes is not None
                    else log_settings.LOG_MAX_FILE_SIZE_BYTES
                )
                effective_backup_count = (
                    backup_count
                    if backup_count is not None
                    else log_settings.LOG_BACKUP_COUNT
                )

                handler_cls = (
                    _SafeRotatingFileHandler
                    if RotatingFileHandler is _STDLIB_ROTATING_FILE_HANDLER
                    else RotatingFileHandler
                )
                handler = handler_cls(
                    filename=str(file_path),
                    maxBytes=effective_max_bytes,
                    backupCount=effective_backup_count,
                    encoding="utf-8",
                )
                handler.setFormatter(ScopeFileFormatter(log_settings.LOG_FILE_FORMAT))
                if hasattr(handler, "addFilter"):
                    handler.addFilter(SensitiveMaskFilter())
                if hasattr(handler, "setLevel"):
                    handler.setLevel(_get_current_log_level())

                self._rotating_handlers[file_path] = handler
                if max_bytes is not None and backup_count is not None:
                    self._handler_quotas[file_path] = (max_bytes, backup_count)
                else:
                    self._handler_quotas[file_path] = None

            return self._rotating_handlers[file_path]

    def write_log(
        self,
        level: str,
        message: str,
        file_path: Path,
        exc_info: Optional[Tuple[Any, Any, Any]] = None,
    ) -> None:
        """
        通过统一的非阻塞有界队列异步写入日志文件

        :param level: 日志级别名称
        :param message: 格式化后的日志消息
        :param file_path: 目标日志文件路径
        :param exc_info: 调用方线程规范化后的异常信息三元组
        """
        pending_meta = getattr(_PENDING_LOG_META, "current", None)
        entry = LogEntry(
            level,
            message,
            file_path,
            timestamp=pending_meta.get("timestamp") if pending_meta else None,
            exc_info=exc_info,
            scope_tag=pending_meta.get("scope_tag") if pending_meta else None,
            caller=pending_meta.get("caller") if pending_meta else None,
            raw_message=pending_meta.get("raw_message") if pending_meta else None,
            max_bytes=pending_meta.get("max_bytes") if pending_meta else None,
            backup_count=pending_meta.get("backup_count") if pending_meta else None,
            targets=pending_meta.get("targets") if pending_meta else None,
        )
        enqueued = self._write_non_blocking(entry)
        # 同步线程附带异常堆栈时立即刷盘，防止进程异常退出或紧邻断言读取不到堆栈
        if enqueued and exc_info is not None and not self._is_in_event_loop():
            self.flush(timeout=2.0)

    def enqueue_entry(self, entry: LogEntry, flush_on_exc: bool = False) -> bool:
        """
        向后台异步写队列提交结构化日志条目（用于多板块落盘与镜像文件）。

        :param entry: 待落盘日志条目
        :param flush_on_exc: 同步线程携带异常堆栈时是否立即刷盘
        :return: 是否成功入队
        """
        enqueued = self._write_non_blocking(entry)
        if (
            enqueued
            and flush_on_exc
            and entry.exc_info is not None
            and not self._is_in_event_loop()
        ):
            self.flush(timeout=2.0)
        return enqueued

    @staticmethod
    def _is_in_event_loop() -> bool:
        """
        检测当前是否在事件循环中
        """
        try:
            loop = asyncio.get_running_loop()
            return loop is not None
        except RuntimeError:
            return False

    def _write_non_blocking(self, entry: LogEntry) -> bool:
        """
        非阻塞入队写入（同步线程与协程环境统一路径）。

        队列占用达到 80% 时自动丢弃 DEBUG 日志保护业务线程；队列满载时对
        ERROR/CRITICAL 允许短暂等待写线程腾出槽位，其余级别立即非阻塞返回。
        """
        if not self._running:
            return False
        level_upper = entry.level.upper()
        is_debug = level_upper == "DEBUG"
        is_high_priority = level_upper in self._high_priority_levels
        with self._state_lock:
            if not self._running:
                return False
            maxsize = self._write_queue.maxsize
            # 队列占用超过 80% 时自动丢弃 DEBUG 日志，保护业务线程不被背压阻塞
            if (
                is_debug
                and maxsize > 0
                and self._write_queue.qsize() >= int(maxsize * self._debug_drop_ratio)
            ):
                self._dropped_debug_count += 1
                return False
            try:
                self._write_queue.put_nowait(entry)
                return True
            except queue.Full:
                if is_debug:
                    self._dropped_debug_count += 1
                    return False
                if not is_high_priority:
                    self._dropped_overflow_count += 1
                    return False

        # ERROR/CRITICAL 满队时在锁外极短超时等待写线程消费，避免阻塞其他线程与 shutdown
        deadline = time.monotonic() + self._high_priority_put_timeout
        while self._running and self._write_thread.is_alive():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            try:
                self._write_queue.put(entry, timeout=min(remaining, 0.02))
                return True
            except queue.Full:
                continue
        with self._state_lock:
            self._dropped_overflow_count += 1
        return False

    @staticmethod
    def _build_log_record(entry: LogEntry) -> logging.LogRecord:
        """
        构造保留原始入队时间戳与范围标签的标准 LogRecord 对象
        """
        record = logging.LogRecord(
            name="",
            level=getattr(logging, entry.level.upper(), logging.INFO),
            pathname="",
            lineno=0,
            msg=entry.message,
            args=(),
            exc_info=entry.exc_info,
        )
        ts = entry.timestamp.timestamp()
        record.created = ts
        record.msecs = entry.timestamp.microsecond / 1000.0
        record.scope_tag = entry.scope_tag or LogScope.SYSTEM.value
        record.caller = entry.caller or ""
        if entry.raw_message is not None:
            record.raw_message = entry.raw_message
        return record

    def _write_sync_target(
        self,
        entry: LogEntry,
        file_path: Path,
        max_bytes: Optional[int] = None,
        backup_count: Optional[int] = None,
    ) -> None:
        """同步写入单个目标文件的单条日志（主要用于批量失败兜底与单目标写入）。"""
        try:
            if max_bytes is not None or backup_count is not None:
                handler = self._get_rotating_handler(
                    file_path,
                    max_bytes=max_bytes,
                    backup_count=backup_count,
                )
            else:
                handler = self._get_rotating_handler(file_path)
            handler.handle(self._build_log_record(entry))
        except Exception as err:
            print(f"日志写入失败 {file_path}: {err}")
            print(f"【{entry.level.upper()}】{entry.timestamp} - {entry.message}")

    def _write_sync(self, entry: LogEntry) -> None:
        """
        同步写入单条日志的全部目标文件（主要用于批量失败兜底及单测直接调用）
        """
        for file_path, max_bytes, backup_count in entry.get_targets():
            self._write_sync_target(entry, file_path, max_bytes, backup_count)

    def _apply_handler_settings(self) -> None:
        """
        将最新日志配置热更新至所有已创建的 RotatingFileHandler
        """
        max_bytes = log_settings.LOG_MAX_FILE_SIZE_BYTES
        backup_count = log_settings.LOG_BACKUP_COUNT
        file_format = log_settings.LOG_FILE_FORMAT
        log_level = _get_current_log_level()

        with self._handlers_lock:
            items = list(self._rotating_handlers.items())
            quotas = dict(self._handler_quotas)

        for file_path, handler in items:
            acquired = False
            try:
                if hasattr(handler, "acquire"):
                    handler.acquire()
                    acquired = True
                custom_quota = quotas.get(file_path)
                if custom_quota is None:
                    target_max_bytes = max_bytes
                    target_backup_count = backup_count
                else:
                    target_max_bytes = min(custom_quota[0], max_bytes)
                    target_backup_count = min(custom_quota[1], backup_count)
                if hasattr(handler, "maxBytes"):
                    handler.maxBytes = target_max_bytes
                if hasattr(handler, "backupCount"):
                    handler.backupCount = target_backup_count
                if hasattr(handler, "setFormatter"):
                    handler.setFormatter(ScopeFileFormatter(file_format))
                if hasattr(handler, "setLevel"):
                    handler.setLevel(log_level)
            except Exception as err:
                print(f"热更新文件日志处理器失败: {handler}. 错误: {err}")
            finally:
                if acquired:
                    handler.release()

    def _flush_all_handlers(self) -> None:
        """
        刷新全部已打开的文件处理器底层缓冲
        """
        with self._handlers_lock:
            handlers = list(self._rotating_handlers.values())
        for handler in handlers:
            try:
                handler.flush()
            except Exception as err:
                print(f"刷新文件日志处理器失败: {handler}. 错误: {err}")

    @staticmethod
    def enforce_disk_quota(
        log_root: Optional[Path] = None,
        quota_mb: Optional[int] = None,
    ) -> int:
        """
        执行日志目录总磁盘配额护栏，超限时按最旧修改时间清理归档轮转文件（绝不删除活跃 .log）。

        :param log_root: 日志根目录，缺省取 log_settings.LOG_PATH
        :param quota_mb: 总磁盘配额（MB），缺省取 log_settings.LOG_TOTAL_MAX_SIZE_MB
        :return: 本次清理删除的归档日志文件数量
        """
        target_root = log_root or log_settings.LOG_PATH
        if quota_mb is not None:
            limit_mb = int(quota_mb)
        else:
            raw_quota = getattr(log_settings, "LOG_TOTAL_MAX_SIZE_MB", 200)
            limit_mb = 200 if raw_quota is None else int(raw_quota)
        if limit_mb <= 0 or not target_root.exists() or not target_root.is_dir():
            return 0
        quota_bytes = limit_mb * 1024 * 1024

        with NonBlockingFileHandler._rollover_lock:
            total_bytes = 0
            rotated_candidates: List[Tuple[float, int, Path]] = []
            try:
                for item in target_root.rglob("*"):
                    try:
                        if not item.is_file():
                            continue
                        stat_result = item.stat()
                    except OSError:
                        continue
                    size = stat_result.st_size
                    total_bytes += size
                    # 仅允许清理历史轮转归档（*.log.<数字>），绝不删除任何当前活跃 *.log 文件
                    if _ROTATED_LOG_FILE_RE.search(item.name):
                        rotated_candidates.append((stat_result.st_mtime, size, item))
            except OSError:
                return 0

            if total_bytes <= quota_bytes or not rotated_candidates:
                return 0

            # 按最旧修改时间优先清理
            rotated_candidates.sort(key=lambda entry: entry[0])
            removed = 0
            for _, size, candidate in rotated_candidates:
                if total_bytes <= quota_bytes:
                    break
                try:
                    candidate.unlink()
                    total_bytes = max(0, total_bytes - size)
                    removed += 1
                except OSError:
                    continue
            return removed

    def _maybe_enforce_disk_quota(self) -> None:
        """按节流间隔在后台写线程中执行总磁盘配额检查。"""
        now = time.monotonic()
        if now - self._last_quota_check < self._quota_check_interval:
            return
        self._last_quota_check = now
        self.enforce_disk_quota()

    def _batch_writer(self) -> None:
        """
        单一后台批量写入线程，按 batch_size 或 flush_interval 合并落盘
        """
        while True:
            flush_events = []
            try:
                batch = []
                should_reload = False
                should_stop = False

                # 空闲时阻塞等待首个条目，收到停止/刷盘/热更新信号时立即唤醒
                first_item = self._write_queue.get()
                if first_item is self._stop_sentinel:
                    break
                if isinstance(first_item, _FlushSignal):
                    flush_events.append(first_item.event)
                elif isinstance(first_item, _ReloadSignal):
                    should_reload = True
                    flush_events.append(first_item.event)
                else:
                    batch.append(first_item)

                batch_size = max(1, int(log_settings.BATCH_WRITE_SIZE))
                flush_interval = max(0.01, float(log_settings.WRITE_TIMEOUT))
                if not flush_events and not should_stop:
                    deadline = time.monotonic() + flush_interval
                    while len(batch) < batch_size:
                        remaining = deadline - time.monotonic()
                        if remaining <= 0:
                            break
                        try:
                            item = self._write_queue.get(timeout=remaining)
                        except queue.Empty:
                            break
                        if item is self._stop_sentinel:
                            should_stop = True
                            break
                        if isinstance(item, _FlushSignal):
                            flush_events.append(item.event)
                            break
                        if isinstance(item, _ReloadSignal):
                            should_reload = True
                            flush_events.append(item.event)
                            break
                        batch.append(item)

                if batch:
                    self._write_batch(batch)
                    self._maybe_enforce_disk_quota()
                if should_reload:
                    self._apply_handler_settings()
                if flush_events:
                    self._flush_all_handlers()
                if should_stop:
                    break

            except Exception as err:
                print(f"批量写入线程错误: {err}")
                time.sleep(0.05)
            finally:
                for evt in flush_events:
                    evt.set()

    def _write_batch(self, batch: list) -> None:
        """
        按目标文件分组批量写入日志（单个批目标 LogEntry 一次出队写入全部关联文件）
        """
        file_groups: Dict[Path, List[Tuple[LogEntry, Optional[int], Optional[int]]]] = {}
        for entry in batch:
            for target_path, target_max_bytes, target_backup_count in entry.get_targets():
                file_groups.setdefault(target_path, []).append(
                    (entry, target_max_bytes, target_backup_count)
                )

        for file_path, target_items in file_groups.items():
            try:
                _, first_max_bytes, first_backup_count = target_items[0]
                if first_max_bytes is not None or first_backup_count is not None:
                    handler = self._get_rotating_handler(
                        file_path,
                        max_bytes=first_max_bytes,
                        backup_count=first_backup_count,
                    )
                else:
                    handler = self._get_rotating_handler(file_path)
                for entry, _, _ in target_items:
                    handler.handle(self._build_log_record(entry))
            except Exception as err:
                print(f"批量写入失败 {file_path}: {err}")
                for entry, target_max_bytes, target_backup_count in target_items:
                    self._write_sync_target(
                        entry,
                        file_path,
                        target_max_bytes,
                        target_backup_count,
                    )

    def flush(self, timeout: Optional[float] = 5.0) -> bool:
        """
        等待当前队列中的全部日志完成落盘并刷新文件缓冲。

        在释放 _state_lock 后执行带超时入队，避免队列满载时长时间持锁阻塞全部生产者线程。

        :param timeout: 最长等待秒数，None 表示不限时等待
        :return: 是否在超时时间内完成刷新
        """
        done = threading.Event()
        with self._state_lock:
            is_active = self._running and self._write_thread.is_alive()
        if not is_active:
            self._flush_all_handlers()
            return True
        try:
            self._write_queue.put(_FlushSignal(done), timeout=timeout)
        except queue.Full:
            return False
        return done.wait(timeout=timeout)

    def update_handlers(self, timeout: Optional[float] = 5.0) -> bool:
        """
        通知后台写线程热更新所有已创建文件处理器的滚动参数、格式与日志级别。

        在释放 _state_lock 后执行带超时入队，避免队列满载时阻塞业务日志生产者。

        :param timeout: 等待写线程应用配置的最长秒数
        :return: 是否成功应用更新
        """
        done = threading.Event()
        with self._state_lock:
            is_active = self._running and self._write_thread.is_alive()
        if not is_active:
            self._apply_handler_settings()
            return True
        try:
            self._write_queue.put(_ReloadSignal(done), timeout=timeout)
        except queue.Full:
            self._apply_handler_settings()
            return True
        return done.wait(timeout=timeout)

    def shutdown(self, timeout: float = 5.0) -> None:
        """
        排空异步日志并关闭文件处理器。

        仅在持 _state_lock 期间原子置 _running=False，释放锁后再带超时投递停止哨兵并等待写线程退出，
        避免队列满时在锁内永久阻塞其他线程或卡死停机。
        """
        with self._state_lock:
            if not self._running:
                return
            self._running = False
            writer = getattr(self, "_write_thread", None)
        if writer is not None and writer.is_alive():
            deadline = time.monotonic() + max(0.5, float(timeout))
            sent = False
            while writer.is_alive() and not sent:
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    break
                try:
                    self._write_queue.put(self._stop_sentinel, timeout=min(remaining, 0.1))
                    sent = True
                except queue.Full:
                    # 队列持续满载且写线程尚未腾出槽位时，避免无限死等
                    continue
            if not sent and writer.is_alive():
                try:
                    # 极端拥堵时驱逐 1 条最旧积压条目让停机哨兵入队，保证写线程能够干净收敛
                    self._write_queue.get_nowait()
                    self._write_queue.put_nowait(self._stop_sentinel)
                except (queue.Empty, queue.Full):
                    pass
            writer.join(timeout=max(0.5, float(timeout)))

        with self._handlers_lock:
            for handler in self._rotating_handlers.values():
                handler.flush()
                handler.close()
            self._rotating_handlers.clear()
            self._handler_quotas.clear()


class LoggerManager:
    """
    多板块日志管理器，负责路由、脱敏、内存缓冲分发、异步多文件落盘与控制台输出。
    """

    # 管理所有的 Logger
    _loggers: Dict[Any, Any] = {}
    # 默认日志文件名称
    _default_log_file = "moviepilot.log"
    # 线程锁
    _lock = threading.Lock()
    # 非阻塞文件处理器
    _file_handler = NonBlockingFileHandler()

    def get_logger(self, name: str) -> logging.Logger:
        """
        获取一个指定名称的、独立的日志记录器。
        创建一个独立的日志文件，例如 'diag_memory.log'。
        :param name: 日志记录器的名称，也将用作文件名。
        :return: 一个配置好的 logging.Logger 实例。
        """
        safe_name = _sanitize_inline_tag(str(name or ""))
        if not safe_name or not _SAFE_LOG_FILENAME_RE.fullmatch(safe_name):
            raise ValueError(f"非法的独立日志记录器名称：{name!r}")
        logfile = f"{safe_name}.log"
        with LoggerManager._lock:
            _logger = self._loggers.get(logfile)
            if not _logger:
                _logger = self.__setup_console_logger(log_file=logfile)
                self._loggers[logfile] = _logger
        return _logger

    @staticmethod
    def __get_caller(stacklevel: int = 1) -> Tuple[str, Optional[str], str, bool]:
        """
        动态解析调用者文件名称、插件 ID、静态板块与高频隔离区标记。

        自动跳过 app/log.py 自身调用帧并支持 stacklevel；如果是插件调用内置模块，
        仍沿调用链追溯对应插件 ID。

        :param stacklevel: 额外向上追溯的业务栈层数，默认为 1
        :return: ``(caller_name, plugin_id_from_frame, static_scope, is_isolated_source)``
        """
        try:
            frame = sys._getframe(1)  # pylint: disable=protected-access
        except (AttributeError, ValueError):
            return "log.py", None, LogScope.SYSTEM.value, False

        # 动态跳过所有位于 app/log.py 自身的包装帧，避免 warn() 或辅助函数错标为 log.py
        while frame is not None:
            info = _inspect_code_filename(frame.f_code.co_filename)
            if not info[4]:
                break
            frame = frame.f_back

        if frame is None:
            return "log.py", None, LogScope.SYSTEM.value, False

        # 尊重调用方传入的 stacklevel（与标准 logging 语义一致，1 表示直接调用者）
        extra_levels = (
            stacklevel - 1 if isinstance(stacklevel, int) and stacklevel > 1 else 0
        )
        while extra_levels > 0 and frame.f_back is not None:
            frame = frame.f_back
            extra_levels -= 1

        caller_name: Optional[str] = None
        plugin_id: Optional[str] = None
        static_scope = LogScope.SYSTEM.value
        is_isolated_source = False
        first_recorded = False

        while frame is not None:
            (
                frame_caller,
                frame_plugin,
                should_continue,
                is_entry_frame,
                _,
                frame_scope,
                frame_isolated,
            ) = _inspect_code_filename(frame.f_code.co_filename)
            if not first_recorded:
                caller_name = frame_caller
                static_scope = frame_scope
                is_isolated_source = frame_isolated
                first_recorded = True
            if frame_plugin:
                plugin_id = frame_plugin
                break
            if is_entry_frame or not should_continue:
                break
            frame = frame.f_back

        return caller_name or "log.py", plugin_id, static_scope, is_isolated_source

    @staticmethod
    def __setup_console_logger(log_file: Union[str, Path]) -> logging.Logger:
        """
        初始化控制台日志实例（文件输出由 NonBlockingFileHandler 处理）
        :param log_file: 日志文件相对路径
        """
        log_file_path = log_settings.LOG_PATH / log_file

        # 创建新实例
        _logger = logging.getLogger(log_file_path.stem)

        # 设置日志级别
        _logger.setLevel(LoggerManager.__get_log_level())

        # 移除已有的 handler，避免重复添加
        for handler in list(_logger.handlers):
            _logger.removeHandler(handler)

        # 本地 CLI 已经有独立的 stdio 滚动日志时，不再把业务日志重复打一份到控制台。
        if os.getenv("MOVIEPILOT_DISABLE_CONSOLE_LOG") != "1":
            console_handler = logging.StreamHandler()
            console_formatter = CustomFormatter(log_settings.LOG_CONSOLE_FORMAT)
            console_handler.setFormatter(console_formatter)
            console_handler.addFilter(SensitiveMaskFilter())
            _logger.addHandler(console_handler)
        else:
            # 挂载 NullHandler 防止无 handler 且 propagate=False 时退化到 logging.lastResort 向 stderr 喷未脱敏堆栈
            _logger.addHandler(logging.NullHandler())

        # 禁止向父级log传递
        _logger.propagate = False

        return _logger

    def update_loggers(self) -> None:
        """
        热更新全部控制台日志实例与已创建的文件滚动处理器配置
        """
        with LoggerManager._lock:
            for _logger in self._loggers.values():
                self.__update_logger_handlers(_logger)
        self._file_handler.update_handlers()

    @staticmethod
    def __update_logger_handlers(_logger: logging.Logger) -> None:
        """
        更新 Logger 的 handler 配置
        :param _logger: 需要更新的 Logger 实例
        """
        for handler in _logger.handlers:
            try:
                if isinstance(handler, logging.StreamHandler):
                    console_formatter = CustomFormatter(log_settings.LOG_CONSOLE_FORMAT)
                    handler.setFormatter(console_formatter)
            except Exception as err:
                print(f"更新日志处理器失败: {handler}. 错误: {err}")
        _logger.setLevel(LoggerManager.__get_log_level())

    @staticmethod
    def __get_log_level() -> int:
        """
        获取当前日志级别
        """
        return _get_current_log_level()

    @staticmethod
    def _resolve_scope_quota(scope_id: str) -> Tuple[int, int]:
        """根据板块标识获取对应的磁盘单文件上限（字节）与轮转备份数。"""
        spec = LOG_SCOPE_SPEC_MAP.get(scope_id)
        if spec is None:
            return (
                log_settings.LOG_MAX_FILE_SIZE_BYTES,
                log_settings.LOG_BACKUP_COUNT,
            )
        return spec.max_file_size_mb * 1024 * 1024, spec.backup_count

    def _resolve_routing(
        self,
        *,
        method_level: int,
        explicit_scope: Optional[str],
        ctx: LogContext,
        static_scope: str,
        is_isolated_source: bool,
        effective_plugin_id: Optional[str],
    ) -> Tuple[str, List[str], List[Tuple[Path, Optional[Tuple[int, int]]]]]:
        """
        按 MECE 优先级与镜像规则计算主归属板块、内存 RingBuffer 目标列表与磁盘落盘目标列表。

        路由优先级：
        1. 显式 scope 参数
        2. plugin_id（写 plugins/<id>.log 与 scopes/plugin.log）
        3. 高频隔离区（metadata / mediaserver / helper/torrent.py）的 DEBUG/INFO 归自身板块但保留关联标签
        4. ContextVar 业务 scope
        5. 静态文件归属 static_scope
        6. 兜底 system

        :return: ``(primary_scope, ring_scopes, disk_targets)``，
                 其中 ``disk_targets`` 全部目标会合并为单个批目标 ``LogEntry`` 一次入队落盘
        """
        log_root = log_settings.LOG_PATH

        # 1. 决定主归属板块
        # 高频隔离区（metadata / mediaserver / helper/torrent.py）始终以自身板块为主归属：
        # DEBUG/INFO 仅归自身板块（保留关联标签，不灌入父业务板块），WARNING+ 由下方镜像规则同步写入父业务板块。
        is_plugin_instance_log = False
        if explicit_scope:
            primary_scope = explicit_scope
        elif effective_plugin_id:
            primary_scope = LogScope.PLUGIN.value
            is_plugin_instance_log = True
        elif is_isolated_source:
            primary_scope = static_scope
        elif ctx.scope and ctx.scope in VALID_INDIVIDUAL_SCOPES:
            primary_scope = ctx.scope
        elif static_scope in VALID_INDIVIDUAL_SCOPES:
            primary_scope = static_scope
        else:
            primary_scope = LogScope.SYSTEM.value

        # 2. 插件实例日志独立路由：plugins/<id>.log + scopes/plugin.log，不写入 moviepilot.log 与 system.log
        if is_plugin_instance_log and effective_plugin_id:
            plugin_quota = (
                PLUGIN_LOG_MAX_FILE_SIZE_MB * 1024 * 1024,
                PLUGIN_LOG_BACKUP_COUNT,
            )
            plugin_scope_file = log_root / LOG_SCOPE_SPEC_MAP[LogScope.PLUGIN.value].rel_path
            plugin_scope_quota = self._resolve_scope_quota(LogScope.PLUGIN.value)
            safe_plugin_file = _resolve_safe_child_log_path(
                log_root / "plugins", effective_plugin_id
            )
            disk_targets: List[Tuple[Path, Optional[Tuple[int, int]]]] = []
            if safe_plugin_file is not None:
                disk_targets.append((safe_plugin_file, plugin_quota))
                ring_scopes = [f"plugin:{safe_plugin_file.stem}", LogScope.PLUGIN.value]
            else:
                ring_scopes = [LogScope.PLUGIN.value]
            disk_targets.append((plugin_scope_file, plugin_scope_quota))
            return primary_scope, ring_scopes, disk_targets

        # 3. 非插件日志：计算归属板块 + 父业务 WARNING+ 镜像 + 全系统 ERROR+ 镜像 + moviepilot.log INFO+ 汇总
        ring_scopes = [primary_scope]
        extra_scopes: List[str] = []

        # 业务编排上下文（subscribe / workflow）下，来自非隔离的 download / transfer / search
        # 业务核心模块的 INFO+ 日志同步镜像写入其自身静态业务板块，同时保留原主板块归属与追踪标签；
        # 高频隔离区（metadata / mediaserver / helper/torrent.py）维持原策略不反向污染业务板块。
        if (
            method_level >= logging.INFO
            and not explicit_scope
            and not is_isolated_source
            and ctx.scope in _MIRROR_SOURCE_CONTEXT_SCOPES
            and primary_scope == ctx.scope
            and static_scope in _MIRROR_TARGET_STATIC_SCOPES
            and static_scope != primary_scope
            and static_scope not in extra_scopes
        ):
            extra_scopes.append(static_scope)
            ring_scopes.append(static_scope)

        # 业务上下文内底层（如高频隔离区）触发 WARNING+ 时，同步镜像至父业务板块
        if (
            method_level >= logging.WARNING
            and ctx.scope
            and ctx.scope in VALID_INDIVIDUAL_SCOPES
            and ctx.scope != primary_scope
        ):
            extra_scopes.append(ctx.scope)
            ring_scopes.append(ctx.scope)

        # 全系统非插件 ERROR/CRITICAL 同步镜像至 scopes/system.log
        if (
            method_level >= logging.ERROR
            and primary_scope != LogScope.SYSTEM.value
            and LogScope.SYSTEM.value not in extra_scopes
        ):
            extra_scopes.append(LogScope.SYSTEM.value)
            ring_scopes.append(LogScope.SYSTEM.value)

        disk_targets = []
        # 非插件 INFO+ 汇总写入 moviepilot.log（作为主目标，100% 保持原主路径及单测兼容）
        if method_level >= logging.INFO:
            ring_scopes.append(LogScope.ALL.value)
            disk_targets.append((log_root / self._default_log_file, None))

        # 写入归属板块与镜像板块落盘文件
        for scope_name in [primary_scope, *extra_scopes]:
            spec = LOG_SCOPE_SPEC_MAP.get(scope_name)
            if spec is None:
                continue
            scope_path = log_root / spec.rel_path
            scope_quota = self._resolve_scope_quota(scope_name)
            disk_targets.append((scope_path, scope_quota))

        return primary_scope, ring_scopes, disk_targets

    def logger(self, method: str, msg: str, *args, **kwargs) -> None:
        """
        路由并输出日志记录，完成脱敏、内存 RingBuffer 写入、SSE 广播、异步多板块落盘与控制台输出。

        :param method: 日志方法名
        :param msg: 日志消息模板或正文
        """
        current_level = self.__get_log_level()
        method_upper = method.upper()
        method_level = getattr(logging, method_upper, logging.INFO)

        # 如果当前方法的级别低于设定的日志级别，则不处理
        if method_level < current_level:
            return

        # 提取可选的显式范围与链路追踪参数（不影响后续标准 logging kwargs）
        explicit_scope = _normalize_scope_value(kwargs.pop("scope", None))
        explicit_trace_id = kwargs.pop("trace_id", None)
        explicit_subscribe_id = kwargs.pop("subscribe_id", None)
        explicit_workflow_id = kwargs.pop("workflow_id", None)
        explicit_job_id = kwargs.pop("job_id", None)
        explicit_plugin_id = kwargs.pop("plugin_id", None)

        # 获取调用者文件名、插件 ID 与静态归属（支持 stacklevel）
        stacklevel = kwargs.get("stacklevel", 1)
        caller_name, plugin_from_frame, static_scope, is_isolated_source = (
            self.__get_caller(stacklevel=stacklevel)
        )

        # 合并当前 ContextVar 上下文与显式覆盖参数
        ctx = get_log_context()
        raw_trace_id = explicit_trace_id if explicit_trace_id is not None else ctx.trace_id
        trace_id = _sanitize_inline_tag(str(raw_trace_id)) or None if raw_trace_id else None
        subscribe_id = (
            explicit_subscribe_id
            if explicit_subscribe_id is not None
            else ctx.subscribe_id
        )
        workflow_id = (
            explicit_workflow_id
            if explicit_workflow_id is not None
            else ctx.workflow_id
        )
        raw_job_id = explicit_job_id if explicit_job_id is not None else ctx.job_id
        job_id = _sanitize_inline_tag(str(raw_job_id)) or None if raw_job_id else None
        raw_plugin_id = explicit_plugin_id or ctx.plugin_id or plugin_from_frame
        effective_plugin_id = (
            _sanitize_inline_tag(str(raw_plugin_id)) or None if raw_plugin_id else None
        )

        # 格式化原始消息并脱敏
        raw_msg = str(msg)
        if args:
            try:
                raw_msg = raw_msg % args
            except (TypeError, ValueError):
                raw_msg = f"{raw_msg} {' '.join(str(arg) for arg in args)}"
        masked_msg = SensitiveMaskFilter.mask_text(raw_msg)
        formatted_msg = f"{caller_name} - {masked_msg}"

        raw_exc_info = kwargs.pop("exc_info", None)
        file_exc_info = _normalize_exc_info(raw_exc_info)

        now_dt = datetime.now()
        primary_scope, ring_scopes, disk_targets = self._resolve_routing(
            method_level=method_level,
            explicit_scope=explicit_scope,
            ctx=ctx,
            static_scope=static_scope,
            is_isolated_source=is_isolated_source,
            effective_plugin_id=effective_plugin_id,
        )

        scope_tag = format_scope_tag(
            primary_scope,
            subscribe_id=subscribe_id,
            workflow_id=workflow_id,
            job_id=job_id,
            plugin_id=effective_plugin_id,
            trace_id=trace_id,
        )

        # 写入内存 RingBuffer 并触发事件驱动 SSE 广播（纯内存微秒级）
        sink = _get_record_sink()
        if sink is not None:
            record_message = masked_msg
            if file_exc_info is not None:
                exc_text = "".join(traceback.format_exception(*file_exc_info)).rstrip()
                if exc_text:
                    record_message = f"{masked_msg}\n{SensitiveMaskFilter.mask_text(exc_text)}"
            try:
                sink(
                    timestamp=now_dt,
                    level=method_upper,
                    scope=primary_scope,
                    scope_tag=scope_tag,
                    source=caller_name,
                    message=record_message,
                    target_scopes=ring_scopes,
                    trace_id=trace_id,
                    subscribe_id=subscribe_id,
                    workflow_id=workflow_id,
                    job_id=job_id,
                    plugin_id=effective_plugin_id,
                )
            except Exception:
                pass

        # 使用非阻塞文件处理器将主日志及多板块/镜像目标合并为单个批目标 LogEntry 一次入队落盘
        if disk_targets:
            seen_paths = set()
            normalized_targets: List[Tuple[Path, Optional[int], Optional[int]]] = []
            for target_path, target_quota in disk_targets:
                if target_path in seen_paths:
                    continue
                seen_paths.add(target_path)
                normalized_targets.append(
                    (
                        target_path,
                        target_quota[0] if target_quota else None,
                        target_quota[1] if target_quota else None,
                    )
                )
            primary_path, primary_max_bytes, primary_backup_count = normalized_targets[0]
            _PENDING_LOG_META.current = {
                "timestamp": now_dt,
                "scope_tag": scope_tag,
                "caller": caller_name,
                "raw_message": masked_msg,
                "max_bytes": primary_max_bytes,
                "backup_count": primary_backup_count,
                "targets": tuple(normalized_targets),
            }
            try:
                if file_exc_info is not None:
                    self._file_handler.write_log(
                        method_upper,
                        formatted_msg,
                        primary_path,
                        exc_info=file_exc_info,
                    )
                else:
                    self._file_handler.write_log(
                        method_upper,
                        formatted_msg,
                        primary_path,
                    )
            finally:
                _PENDING_LOG_META.current = None

        # 同时保持控制台输出（使用标准 logging），优先无锁快路径读取缓存 logger
        console_logfile: Union[str, Path] = (
            Path("plugins") / f"{effective_plugin_id}.log"
            if effective_plugin_id and primary_scope == LogScope.PLUGIN.value
            else self._default_log_file
        )
        _logger = self._loggers.get(console_logfile)
        if _logger is None:
            with LoggerManager._lock:
                _logger = self._loggers.get(console_logfile)
                if _logger is None:
                    _logger = self.__setup_console_logger(log_file=console_logfile)
                    self._loggers[console_logfile] = _logger

        # 只在控制台输出，文件写入已由 _file_handler 处理
        if hasattr(_logger, method):
            log_method = getattr(_logger, method)
            console_kwargs = {}
            if file_exc_info is not None:
                console_kwargs["exc_info"] = file_exc_info
            for passthrough_key in ("stack_info", "stacklevel", "extra"):
                if passthrough_key in kwargs:
                    console_kwargs[passthrough_key] = kwargs[passthrough_key]
            log_method(formatted_msg, **console_kwargs)

    def info(self, msg: str, *args, **kwargs) -> None:
        """
        输出信息级别日志
        """
        self.logger("info", msg, *args, **kwargs)

    def debug(self, msg: str, *args, **kwargs) -> None:
        """
        输出调试级别日志
        """
        self.logger("debug", msg, *args, **kwargs)

    def warning(self, msg: str, *args, **kwargs) -> None:
        """
        输出警告级别日志
        """
        self.logger("warning", msg, *args, **kwargs)

    def warn(self, msg: str, *args, **kwargs) -> None:
        """
        输出警告级别日志（兼容）
        """
        self.logger("warning", msg, *args, **kwargs)

    def error(self, msg: str, *args, **kwargs) -> None:
        """
        输出错误级别日志
        """
        self.logger("error", msg, *args, **kwargs)

    def exception(self, msg: str, *args, **kwargs) -> None:
        """
        输出带异常堆栈的错误级别日志。
        """
        kwargs.setdefault("exc_info", True)
        self.logger("error", msg, *args, **kwargs)

    def critical(self, msg: str, *args, **kwargs) -> None:
        """
        输出严重错误级别日志
        """
        self.logger("critical", msg, *args, **kwargs)

    def flush(self, timeout: Optional[float] = 5.0) -> bool:
        """
        等待异步文件日志队列完成落盘并刷新文件缓冲

        :param timeout: 最长等待秒数，None 表示不限时等待
        :return: 是否在超时时间内完成刷新
        """
        if self._file_handler:
            return self._file_handler.flush(timeout=timeout)
        return True

    @classmethod
    def shutdown(cls) -> None:
        """
        关闭日志管理器，清理资源
        """
        if cls._file_handler:
            cls._file_handler.shutdown()


# 初始化日志管理
logger = LoggerManager()

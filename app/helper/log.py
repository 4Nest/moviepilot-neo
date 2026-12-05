"""范围多板块日志辅助引擎：内存 RingBuffer、1 小时统计、事件驱动 SSE 广播与 64KB 倒序磁盘分页。"""

import asyncio
from collections import deque
from dataclasses import dataclass
from datetime import datetime
from pathlib import Path
import re
import threading
import time
from typing import Any, Callable, Deque, Dict, Iterator, List, Optional, Sequence, Set, Tuple

import anyio

from app.schemas.log import (
    LOG_SCOPE_SPEC_MAP,
    LOG_SCOPE_SPECS,
    PLUGIN_LOG_BUFFER_SIZE,
    LogPluginScopeInfo,
    LogQueryResponse,
    LogRecordItem,
    LogScopeInfo,
    LogScopesResponse,
)
from app.schemas.types import LogScope
from app.utils.singleton import SingletonClass

# 64KB 倒序分块读取大小
LOG_DISK_CHUNK_SIZE = 64 * 1024
# 单次查询倒序磁盘扫描默认字节预算（16MB），避免稀疏过滤扫穿全部历史轮转卷拖慢响应
LOG_DISK_SCAN_BUDGET_BYTES = 16 * 1024 * 1024
# 1 小时滑动统计窗口（秒）
LOG_STATS_WINDOW_SECONDS = 3600.0
# 单个 SSE 订阅者有界队列上限（防慢消费者 OOM）
LOG_SUBSCRIBER_QUEUE_MAXSIZE = 500
# SSE after_seq 续传单次补发上限（完整覆盖单板块 2,000 条 RingBuffer 内存窗）
LOG_STREAM_AFTER_SEQ_REPLAY_LIMIT = 2000
# 多行异常堆栈单条记录最大续行数（防异常畸形大文件撑爆内存）
_MAX_CONTINUATION_LINES = 200
# 磁盘倒序扫描遇到早于 since 的时间提前终止容差（毫秒，兼容多线程轻微乱序落盘）
_SINCE_PRUNE_TOLERANCE_MS = 5000

_VALID_INDIVIDUAL_SCOPES: Set[str] = {
    scope.value for scope in LogScope if scope != LogScope.ALL
}
_VALID_ALL_SCOPES: Set[str] = {scope.value for scope in LogScope}
_PLUGIN_ID_RE = re.compile(r"^[A-Za-z0-9_-]+$")
_ROTATED_SUFFIX_RE = re.compile(r"\.log\.(\d+)$")

# 解析新旧两种落盘格式：
# 新格式：『【INFO】2026-12-04 10:00:00,123 - [subscribe|sub=42|trace=a1b2] subscribe.py - 消息』
# 旧格式：『【INFO】2026-12-04 10:00:00,123 - subscribe.py - 消息』
_LOG_LINE_RE = re.compile(
    r"^【(DEBUG|INFO|WARNING|ERROR|CRITICAL)】"
    r"(\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}(?:,\d{3})?)\s+-\s+"
    r"(.*)$"
)
_SCOPE_TAG_PREFIX_RE = re.compile(r"^\[([^\]]+)\]\s+(.*)$")


@dataclass(frozen=True)
class LogFilterCriteria:
    """结构化日志过滤条件。"""

    levels: Optional[frozenset[str]] = None
    query_lower: Optional[str] = None
    trace_id_lower: Optional[str] = None
    subscribe_id: Optional[int] = None
    workflow_id: Optional[int] = None
    since: Optional[int] = None
    until: Optional[int] = None

    def matches(self, item: LogRecordItem) -> bool:
        """判断单条日志记录是否满足全部过滤条件。"""
        if self.levels and item.level.upper() not in self.levels:
            return False
        if self.trace_id_lower:
            if not item.trace_id or item.trace_id.lower() != self.trace_id_lower:
                return False
        if self.subscribe_id is not None and item.subscribe_id != self.subscribe_id:
            return False
        if self.workflow_id is not None and item.workflow_id != self.workflow_id:
            return False
        if self.since is not None and item.epoch_ms < self.since:
            return False
        if self.until is not None and item.epoch_ms > self.until:
            return False
        if self.query_lower:
            haystack = (
                f"{item.message}\n{item.source}\n{item.raw}\n{item.trace_id or ''}"
            ).lower()
            if self.query_lower not in haystack:
                return False
        return True


def build_filter_criteria(
    *,
    level: Optional[str] = None,
    q: Optional[str] = None,
    trace_id: Optional[str] = None,
    subscribe_id: Optional[int] = None,
    workflow_id: Optional[int] = None,
    since: Optional[int] = None,
    until: Optional[int] = None,
) -> LogFilterCriteria:
    """将 HTTP 查询参数规范化为不可变过滤条件对象。"""
    levels: Optional[frozenset[str]] = None
    if level:
        parsed_levels = {
            part.strip().upper()
            for part in str(level).split(",")
            if part.strip()
        }
        if parsed_levels:
            levels = frozenset(parsed_levels)
    query_lower = q.strip().lower() if q and q.strip() else None
    trace_id_lower = trace_id.strip().lower() if trace_id and trace_id.strip() else None
    return LogFilterCriteria(
        levels=levels,
        query_lower=query_lower,
        trace_id_lower=trace_id_lower,
        subscribe_id=subscribe_id,
        workflow_id=workflow_id,
        since=since,
        until=until,
    )


def normalize_scope_identifier(scope: Optional[str]) -> Tuple[str, Optional[str]]:
    """
    校验并规范化外部传入的板块标识。

    :param scope: 板块名（``all`` / 核心板块名 / ``plugin:<plugin_id>``）
    :return: ``(normalized_scope, plugin_id_or_none)``
    :raises ValueError: 板块标识不合法或包含非法路径字符时抛出
    """
    raw = (scope or LogScope.ALL.value).strip()
    if not raw:
        return LogScope.ALL.value, None
    lowered = raw.lower()
    if lowered in _VALID_ALL_SCOPES:
        return lowered, None
    if lowered.startswith("plugin:"):
        plugin_id = raw.split(":", 1)[1].strip()
        if not plugin_id or not _PLUGIN_ID_RE.fullmatch(plugin_id):
            raise ValueError(f"无效的插件日志板块标识: {scope}")
        return f"plugin:{plugin_id}", plugin_id
    raise ValueError(f"无效的日志板块标识: {scope}")


def _parse_timestamp_to_epoch_ms(ts_text: str) -> Tuple[str, int]:
    """解析日志时间戳文本，统一补齐毫秒并转换为 epoch_ms。"""
    normalized = ts_text.strip()
    if "," in normalized:
        dt = datetime.strptime(normalized + "000", "%Y-%m-%d %H:%M:%S,%f")
        return normalized, int(dt.timestamp() * 1000)
    dt = datetime.strptime(normalized, "%Y-%m-%d %H:%M:%S")
    return f"{normalized},000", int(dt.timestamp() * 1000)


def _parse_int_or_none(value: str) -> Optional[int]:
    """安全解析整数字段，非法字符串返回 None。"""
    try:
        return int(value)
    except (TypeError, ValueError):
        return None


def parse_log_line(
    raw_line: str,
    *,
    default_scope: str = LogScope.SYSTEM.value,
    default_plugin_id: Optional[str] = None,
) -> Optional[LogRecordItem]:
    """
    解析单行落盘日志文本为结构化 ``LogRecordItem``，兼容新旧两种落盘格式。

    :param raw_line: 去除末尾换行后的单行日志文本
    :param default_scope: 旧格式缺失 ``[scope]`` 标签时的默认归属板块
    :param default_plugin_id: 插件独立日志文件解析时的默认插件 ID
    :return: 解析成功返回 ``LogRecordItem``，非日志头行返回 None
    """
    match = _LOG_LINE_RE.match(raw_line)
    if not match:
        return None

    level = match.group(1).upper()
    ts_raw = match.group(2)
    rest = match.group(3)
    try:
        timestamp, epoch_ms = _parse_timestamp_to_epoch_ms(ts_raw)
    except ValueError:
        return None

    scope = (
        LogScope.PLUGIN.value
        if default_plugin_id
        else (default_scope if default_scope in _VALID_INDIVIDUAL_SCOPES else LogScope.SYSTEM.value)
    )
    subscribe_id: Optional[int] = None
    workflow_id: Optional[int] = None
    job_id: Optional[str] = None
    plugin_id: Optional[str] = default_plugin_id
    trace_id: Optional[str] = None

    # 仅当方括号首段属于合法板块名时解析为结构化范围标签，避免误伤旧日志正文中的 [文本]
    tag_match = _SCOPE_TAG_PREFIX_RE.match(rest)
    if tag_match:
        tag_content = tag_match.group(1)
        tag_parts = [part.strip() for part in tag_content.split("|") if part.strip()]
        if tag_parts and tag_parts[0].lower() in _VALID_INDIVIDUAL_SCOPES:
            scope = tag_parts[0].lower()
            rest = tag_match.group(2)
            for item in tag_parts[1:]:
                key, sep, val = item.partition("=")
                if not sep or not val:
                    continue
                key_lower = key.strip().lower()
                val_clean = val.strip()
                if key_lower == "sub":
                    subscribe_id = _parse_int_or_none(val_clean)
                elif key_lower == "wf":
                    workflow_id = _parse_int_or_none(val_clean)
                elif key_lower == "job":
                    job_id = val_clean
                elif key_lower == "plugin":
                    plugin_id = val_clean
                elif key_lower == "trace":
                    trace_id = val_clean

    # 拆分调用者来源与消息正文（source - message）
    source = ""
    message = rest
    left, sep, right = rest.partition(" - ")
    if sep:
        candidate_source = left.strip()
        if (
            candidate_source
            and len(candidate_source) <= 80
            and " " not in candidate_source
            and "\t" not in candidate_source
        ):
            source = candidate_source
            message = right

    return LogRecordItem(
        seq=0,
        timestamp=timestamp,
        epoch_ms=epoch_ms,
        level=level,
        scope=scope,
        source=source,
        message=message,
        trace_id=trace_id,
        subscribe_id=subscribe_id,
        workflow_id=workflow_id,
        job_id=job_id,
        plugin_id=plugin_id,
        raw=raw_line,
    )


class LogStreamSubscriber:
    """单个活跃 SSE 日志流订阅者句柄，内置线程安全保序待投递缓冲与有界异步队列。"""

    def __init__(
        self,
        scope: str,
        criteria: LogFilterCriteria,
        loop: asyncio.AbstractEventLoop,
        maxsize: int = LOG_SUBSCRIBER_QUEUE_MAXSIZE,
    ):
        self.scope = scope
        self.scope_key = scope.lower()
        self.criteria = criteria
        self.loop = loop
        self.maxsize = max(0, int(maxsize))
        self.queue: asyncio.Queue[LogRecordItem] = asyncio.Queue(maxsize=self.maxsize)
        self._pending_lock = threading.Lock()
        self._pending: Deque[LogRecordItem] = deque()
        # 待排空缓冲允许 4 倍容量吸收多线程瞬时突发，同时确保慢消费者内存严格封顶
        self._pending_limit = self.maxsize * 4 if self.maxsize > 0 else 0
        self._drain_scheduled = False
        self._dropped_count: int = 0

    @property
    def dropped_count(self) -> int:
        """获取当前订阅者因队列满载而被淘汰的日志条数。"""
        with self._pending_lock:
            return self._dropped_count

    @dropped_count.setter
    def dropped_count(self, value: int) -> None:
        """更新当前订阅者的淘汰计数（保持向后兼容）。"""
        with self._pending_lock:
            self._dropped_count = int(value)

    def enqueue_pending(self, item: LogRecordItem) -> bool:
        """
        将单条已定序日志追加至线程安全待投递缓冲，并返回是否需要触发事件循环唤醒。

        :param item: 按全局单调递增 seq 产出的日志记录
        :return: 为 True 时调用方应在锁外调度 ``drain_to_queue``
        """
        with self._pending_lock:
            if self._pending_limit > 0 and len(self._pending) >= self._pending_limit:
                self._pending.popleft()
                self._dropped_count += 1
            self._pending.append(item)
            if not self._drain_scheduled:
                self._drain_scheduled = True
                return True
            return False

    def reset_drain_scheduled(self) -> None:
        """事件循环不可用导致唤醒失败时复位调度标记并清理待投递缓冲。"""
        with self._pending_lock:
            self._drain_scheduled = False
            self._pending.clear()

    def _enqueue_bounded_in_loop(self, item: LogRecordItem) -> None:
        """在订阅者事件循环线程内非阻塞入队，队满时淘汰最旧条目并线程安全递增丢弃计数。"""
        try:
            self.queue.put_nowait(item)
        except asyncio.QueueFull:
            dropped = 0
            try:
                self.queue.get_nowait()
                dropped += 1
            except asyncio.QueueEmpty:
                pass
            try:
                self.queue.put_nowait(item)
            except asyncio.QueueFull:
                dropped += 1
            if dropped:
                with self._pending_lock:
                    self._dropped_count += dropped

    def drain_to_queue(self) -> None:
        """
        在订阅者所属事件循环线程内按入队顺序分批排空待投递记录至有界 ``asyncio.Queue``。

        队列仍有空位时按可用空位定量搬运并让出事件循环，防止 8 线程瞬时突发压垮正常消费者；
        若队列已满且消费者未及时取走数据，则按最新优先淘汰最旧条目并精确累加 ``dropped_count``。
        """
        batch: List[LogRecordItem] = []
        with self._pending_lock:
            if not self._pending:
                self._drain_scheduled = False
                return
            if self.maxsize > 0:
                available = self.maxsize - self.queue.qsize()
                if available > 0:
                    take = min(available, len(self._pending))
                    for _ in range(take):
                        batch.append(self._pending.popleft())
                else:
                    # 队列仍满说明消费者未跟上，整批推进并淘汰最旧条目保证队列始终保留最新日志
                    batch = list(self._pending)
                    self._pending.clear()
            else:
                batch = list(self._pending)
                self._pending.clear()

        for item in batch:
            self._enqueue_bounded_in_loop(item)

        with self._pending_lock:
            if not self._pending:
                self._drain_scheduled = False
                return
            if not self.loop.is_closed():
                try:
                    self.loop.call_soon(self.drain_to_queue)
                    return
                except RuntimeError:
                    pass
            self._drain_scheduled = False


class LogBroadcaster:
    """
    事件驱动实时日志广播器。

    写入阶段按 ``seq`` 严格顺序同步写入各匹配订阅者的待投递缓冲，随后在锁外经
    ``loop.call_soon_threadsafe`` 合并唤醒事件循环排空，做到零磁盘轮询、
    多线程严格保序且对慢消费者有界淘汰防 OOM。
    """

    def __init__(self):
        self._lock = threading.Lock()
        self._subscribers: Set[LogStreamSubscriber] = set()

    def subscribe(
        self,
        scope: str,
        criteria: LogFilterCriteria,
        loop: asyncio.AbstractEventLoop,
        maxsize: int = LOG_SUBSCRIBER_QUEUE_MAXSIZE,
    ) -> LogStreamSubscriber:
        """
        注册一个新的 SSE 实时日志订阅者。

        :param scope: 订阅板块标识（``all`` / 核心板块名 / ``plugin:<id>``）
        :param criteria: 过滤条件
        :param loop: 订阅者所在的事件循环
        :param maxsize: 订阅者有界队列最大长度
        :return: 订阅者句柄，连接结束时必须调用 ``unsubscribe`` 释放
        """
        subscriber = LogStreamSubscriber(
            scope=scope,
            criteria=criteria,
            loop=loop,
            maxsize=maxsize,
        )
        with self._lock:
            self._subscribers.add(subscriber)
        return subscriber

    def unsubscribe(self, subscriber: LogStreamSubscriber) -> None:
        """注销 SSE 实时日志订阅者并释放待投递缓冲引用。"""
        with self._lock:
            self._subscribers.discard(subscriber)
        subscriber.reset_drain_scheduled()

    @property
    def subscriber_count(self) -> int:
        """当前活跃订阅者数量。"""
        with self._lock:
            return len(self._subscribers)

    @staticmethod
    def _enqueue_bounded(subscriber: LogStreamSubscriber, item: LogRecordItem) -> None:
        """在订阅者事件循环线程内非阻塞入队，队满时淘汰最旧元素防止内存膨胀。"""
        subscriber._enqueue_bounded_in_loop(item)

    def enqueue_ordered(
        self,
        item: LogRecordItem,
        target_scopes: Sequence[str],
    ) -> List[LogStreamSubscriber]:
        """
        在调用方保序临界区内将单条记录严格按序追加到匹配订阅者的待投递缓冲。

        本方法仅执行纯内存过滤与 deque 追加，不触发任何事件循环 I/O 或回调，
        调用方需在释放外层锁后调用 ``notify_subscribers`` 完成异步唤醒。

        :param item: 已分配全局单调递增 seq 的结构化日志记录
        :param target_scopes: 本条日志命中的全部目标板块集合
        :return: 本次需要触发事件循环唤醒的订阅者列表
        """
        with self._lock:
            if not self._subscribers:
                return []
            subscribers = list(self._subscribers)

        target_keys = {scope.lower() for scope in target_scopes}
        to_notify: List[LogStreamSubscriber] = []
        for subscriber in subscribers:
            if subscriber.scope_key not in target_keys:
                continue
            if not subscriber.criteria.matches(item):
                continue
            if subscriber.loop.is_closed():
                continue
            if subscriber.enqueue_pending(item):
                to_notify.append(subscriber)
        return to_notify

    @staticmethod
    def notify_subscribers(subscribers: Sequence[LogStreamSubscriber]) -> None:
        """
        在锁外唤醒待投递订阅者所属事件循环排空缓冲至 ``asyncio.Queue``。

        :param subscribers: ``enqueue_ordered`` 返回的待唤醒订阅者序列
        """
        if not subscribers:
            return
        try:
            current_loop = asyncio.get_running_loop()
        except RuntimeError:
            current_loop = None

        for subscriber in subscribers:
            if subscriber.loop.is_closed():
                subscriber.reset_drain_scheduled()
                continue
            if current_loop is subscriber.loop:
                subscriber.drain_to_queue()
            else:
                try:
                    subscriber.loop.call_soon_threadsafe(subscriber.drain_to_queue)
                except RuntimeError:
                    subscriber.reset_drain_scheduled()
                    continue

    def publish(self, item: LogRecordItem, target_scopes: Sequence[str]) -> None:
        """
        向订阅了目标板块且满足过滤条件的活跃 SSE 客户端非阻塞按序推送记录。

        :param item: 结构化日志记录
        :param target_scopes: 本条日志命中的全部目标板块集合
        """
        to_notify = self.enqueue_ordered(item, target_scopes)
        if to_notify:
            self.notify_subscribers(to_notify)


def _collect_rotated_files(log_dir: Path, filename: str) -> List[Path]:
    """
    收集指定日志的当前活跃文件与全部历史轮转文件，按从新到旧排序（``.log`` -> ``.log.1`` -> ``.log.2``）。
    """
    if not log_dir.exists() or not log_dir.is_dir():
        return []
    files: List[Path] = []
    active_file = log_dir / filename
    if active_file.exists() and active_file.is_file():
        files.append(active_file)

    rotated: List[Tuple[int, float, Path]] = []
    prefix = f"{filename}."
    try:
        for entry in log_dir.iterdir():
            if not entry.is_file() or not entry.name.startswith(prefix):
                continue
            suffix = entry.name[len(prefix) :]
            if suffix.isdigit():
                rotated.append((int(suffix), 0.0, entry))
            else:
                try:
                    mtime = entry.stat().st_mtime
                except OSError:
                    mtime = 0.0
                rotated.append((10**9, -mtime, entry))
    except OSError:
        return files

    rotated.sort(key=lambda item: (item[0], item[1]))
    files.extend(item[2] for item in rotated)
    return files


def _has_earlier_disk_bytes(
    files: Sequence[Path],
    file_idx: int,
    line_offset: int,
) -> bool:
    """判断指定文件与字节偏移之前是否仍有尚未扫描的更早磁盘日志字节。"""
    if line_offset > 0:
        return True
    for next_file in files[file_idx + 1 :]:
        try:
            if next_file.exists() and next_file.is_file() and next_file.stat().st_size > 0:
                return True
        except OSError:
            continue
    return False


def _iter_disk_records_reversed(
    files: Sequence[Path],
    *,
    start_file_idx: int = 0,
    start_byte_offset: Optional[int] = None,
    default_scope: str = LogScope.SYSTEM.value,
    default_plugin_id: Optional[str] = None,
    chunk_size: Optional[int] = None,
    scan_stats: Optional[Dict[str, Any]] = None,
    max_non_record_bytes: Optional[int] = None,
) -> Iterator[Tuple[LogRecordItem, int, int]]:
    """
    以 64KB 固定字节块从文件尾部倒序流式读取并解析日志记录，自动无缝跨轮转文件衔接。

    :param files: 按从新到旧排序的日志文件序列（``.log``, ``.log.1``, ...）
    :param start_file_idx: 起始文件索引
    :param start_byte_offset: 起始文件的读取终止字节偏移（None 表示从文件末尾开始）
    :param default_scope: 兼容旧格式日志行的默认归属板块
    :param default_plugin_id: 插件日志文件的默认插件 ID
    :param chunk_size: 单次倒序读取字节块大小，None 时读取模块级 LOG_DISK_CHUNK_SIZE（默认 64KB）
    :param scan_stats: 可选统计字典，实时累计已消费字节数 ``bytes_consumed`` 与兜底断点游标
    :param max_non_record_bytes: 连续未解析出任何合法日志头时的最大容忍字节数（防畸形大文件扫穿）
    :yield: ``(record_item, file_idx, record_start_byte_offset)``
    """
    effective_chunk_size = LOG_DISK_CHUNK_SIZE if chunk_size is None else chunk_size
    safe_chunk_size = max(256, int(effective_chunk_size))
    completed_files_bytes = 0
    bytes_since_yield = 0
    for file_idx in range(max(0, start_file_idx), len(files)):
        file_path = files[file_idx]
        if not file_path.exists() or not file_path.is_file():
            continue
        try:
            with file_path.open("rb") as fh:
                fh.seek(0, 2)
                file_size = fh.tell()
                if file_idx == start_file_idx and start_byte_offset is not None:
                    pos = min(max(0, start_byte_offset), file_size)
                else:
                    pos = file_size

                if pos <= 0:
                    continue

                file_start_pos = pos
                carry = b""
                pending_cont: List[str] = []

                while pos > 0:
                    read_size = min(safe_chunk_size, pos)
                    block_start = pos - read_size
                    fh.seek(block_start)
                    data = fh.read(read_size)
                    pos = block_start
                    read_len = len(data)
                    if scan_stats is not None:
                        scan_stats["bytes_read"] = scan_stats.get("bytes_read", 0) + read_len
                    bytes_since_yield += read_len

                    buf = data + carry
                    if pos > 0:
                        first_nl = buf.find(b"\n")
                        if first_nl == -1:
                            carry = buf
                            if (
                                max_non_record_bytes
                                and bytes_since_yield >= max_non_record_bytes
                                and _has_earlier_disk_bytes(files, file_idx, pos)
                            ):
                                if scan_stats is not None:
                                    scan_stats["resume_cursor"] = f"d:{file_idx}:{pos}"
                                return
                            continue
                        carry = buf[:first_nl]
                        ready_start = block_start + first_nl + 1
                        ready = buf[first_nl + 1 :]
                    else:
                        carry = b""
                        ready_start = 0
                        ready = buf

                    # 记录本块内每一行的精确起始字节偏移并按倒序处理
                    lines_with_offsets: List[Tuple[int, bytes]] = []
                    cursor = 0
                    ready_len = len(ready)
                    while cursor <= ready_len:
                        nl_pos = ready.find(b"\n", cursor)
                        if nl_pos == -1:
                            if cursor < ready_len:
                                lines_with_offsets.append(
                                    (ready_start + cursor, ready[cursor:])
                                )
                            break
                        lines_with_offsets.append(
                            (ready_start + cursor, ready[cursor:nl_pos])
                        )
                        cursor = nl_pos + 1

                    for line_offset, raw_bytes in reversed(lines_with_offsets):
                        if raw_bytes.endswith(b"\r"):
                            raw_bytes = raw_bytes[:-1]
                        if not raw_bytes:
                            continue
                        line_text = raw_bytes.decode("utf-8", errors="replace")
                        parsed = parse_log_line(
                            line_text,
                            default_scope=default_scope,
                            default_plugin_id=default_plugin_id,
                        )
                        if parsed is not None:
                            if pending_cont:
                                tail_text = "\n".join(reversed(pending_cont))
                                parsed.message = f"{parsed.message}\n{tail_text}"
                                parsed.raw = f"{parsed.raw}\n{tail_text}"
                                pending_cont.clear()
                            bytes_since_yield = 0
                            if scan_stats is not None:
                                scan_stats["bytes_consumed"] = completed_files_bytes + max(
                                    0, file_start_pos - line_offset
                                )
                            yield parsed, file_idx, line_offset
                        else:
                            if len(pending_cont) < _MAX_CONTINUATION_LINES:
                                pending_cont.append(line_text)

                    if (
                        max_non_record_bytes
                        and bytes_since_yield >= max_non_record_bytes
                        and _has_earlier_disk_bytes(files, file_idx, ready_start)
                    ):
                        if scan_stats is not None:
                            scan_stats["resume_cursor"] = f"d:{file_idx}:{ready_start}"
                        return

                completed_files_bytes += file_start_pos
        except OSError:
            continue


class LogHelper(metaclass=SingletonClass):
    """
    多板块日志辅助引擎单例。

    职责：
    - 维护全局单调递增序列号 ``seq`` 与按板块隔离的内存 RingBuffer；
    - 维护各板块近 1 小时 ERROR/WARNING 滑动窗口统计；
    - 驱动 ``LogBroadcaster`` 向活跃 SSE 订阅者零轮询推送实时日志；
    - 提供内存优先 + 64KB 倒序跨轮转文件分页的统一查询与初始补发能力；
    - 提供总磁盘配额统计与清理入口。
    """

    def __init__(self):
        self._lock = threading.RLock()
        self._seq: int = 0
        self._buffers: Dict[str, Deque[LogRecordItem]] = {}
        self._latest_seq: Dict[str, int] = {}
        self._error_ts: Dict[str, Deque[float]] = {}
        self._warn_ts: Dict[str, Deque[float]] = {}
        # 记录插件小写键到规范插件 ID 的映射，保证大小写兼容
        self._plugin_canonical_ids: Dict[str, str] = {}
        self._broadcaster = LogBroadcaster()
        self._init_core_buffers()

    def _init_core_buffers(self) -> None:
        """初始化 11 个系统固定板块的内存 RingBuffer 与统计容器。"""
        for spec in LOG_SCOPE_SPECS:
            scope_id = spec.id.value
            self._buffers[scope_id] = deque(maxlen=spec.buffer_size)
            self._latest_seq[scope_id] = 0
            self._error_ts[scope_id] = deque()
            self._warn_ts[scope_id] = deque()

    def reset(self) -> None:
        """清空全部内存 RingBuffer、序列号与滑动统计（主要供自动化测试隔离使用）。"""
        with self._lock:
            self._seq = 0
            self._buffers.clear()
            self._latest_seq.clear()
            self._error_ts.clear()
            self._warn_ts.clear()
            self._plugin_canonical_ids.clear()
            self._init_core_buffers()

    @property
    def broadcaster(self) -> LogBroadcaster:
        """获取实时日志事件广播器实例。"""
        return self._broadcaster

    @staticmethod
    def _get_log_root() -> Path:
        """动态解析当前日志根目录，优先尊重测试隔离后的 settings.CONFIG_DIR。"""
        # 延迟导入避免与 app.core.config / app.log 循环依赖，并兼容测试 stub_modules
        # pylint: disable=import-outside-toplevel
        try:
            from app.core.config import settings

            if getattr(settings, "CONFIG_DIR", None):
                return settings.LOG_PATH
        except Exception:
            pass
        try:
            from app.log import log_settings

            if getattr(log_settings, "LOG_PATH", None):
                return Path(log_settings.LOG_PATH)
        except Exception:
            pass
        from app.core.config import settings

        return settings.LOG_PATH

    @staticmethod
    def _get_total_quota_mb() -> int:
        """读取日志目录总磁盘配额（MB）。"""
        # pylint: disable=import-outside-toplevel
        try:
            from app.log import log_settings

            val = getattr(log_settings, "LOG_TOTAL_MAX_SIZE_MB", None)
            if isinstance(val, int) and val > 0:
                return val
        except Exception:
            pass
        try:
            from app.core.config import settings

            val = getattr(settings, "LOG_TOTAL_MAX_SIZE_MB", None)
            if isinstance(val, int) and val > 0:
                return val
        except Exception:
            pass
        return 200

    def _get_or_create_buffer_locked(self, scope_key: str) -> Deque[LogRecordItem]:
        """在持锁状态下获取或按需创建目标板块的 RingBuffer。"""
        buf = self._buffers.get(scope_key)
        if buf is None:
            spec = LOG_SCOPE_SPEC_MAP.get(scope_key)
            maxlen = spec.buffer_size if spec else PLUGIN_LOG_BUFFER_SIZE
            buf = deque(maxlen=maxlen)
            self._buffers[scope_key] = buf
            self._latest_seq.setdefault(scope_key, 0)
            self._error_ts.setdefault(scope_key, deque())
            self._warn_ts.setdefault(scope_key, deque())
        return buf

    @staticmethod
    def _prune_window_locked(ts_deque: Deque[float], now_ts: float) -> int:
        """淘汰早于 1 小时滑动窗口的时间戳并返回当前窗口内计数。"""
        cutoff = now_ts - LOG_STATS_WINDOW_SECONDS
        while ts_deque and ts_deque[0] < cutoff:
            ts_deque.popleft()
        return len(ts_deque)

    def _resolve_buffer_key_locked(self, scope: str) -> str:
        """将已校验板块名映射为内存 RingBuffer 存储键（对插件 ID 大小写归一）。"""
        lowered = scope.lower()
        if lowered.startswith("plugin:"):
            plugin_id = scope.split(":", 1)[1]
            self._plugin_canonical_ids.setdefault(plugin_id.lower(), plugin_id)
            return lowered
        return lowered

    def record(
        self,
        *,
        timestamp: datetime,
        level: str,
        scope: str,
        scope_tag: str,
        source: str,
        message: str,
        target_scopes: Sequence[str],
        trace_id: Optional[str] = None,
        subscribe_id: Optional[int] = None,
        workflow_id: Optional[int] = None,
        job_id: Optional[str] = None,
        plugin_id: Optional[str] = None,
    ) -> LogRecordItem:
        """
        将一条新日志写入内存 RingBuffer、更新 1 小时统计并广播给匹配的 SSE 订阅者。

        :return: 赋予全局单调递增 seq 后的结构化日志记录
        """
        ts_str = timestamp.strftime("%Y-%m-%d %H:%M:%S") + f",{timestamp.microsecond // 1000:03d}"
        ts_sec = timestamp.timestamp()
        epoch_ms = int(ts_sec * 1000)
        level_upper = level.upper()
        raw = f"【{level_upper}】{ts_str} - [{scope_tag}] {source} - {message}"

        with self._lock:
            self._seq += 1
            seq = self._seq
            item = LogRecordItem(
                seq=seq,
                timestamp=ts_str,
                epoch_ms=epoch_ms,
                level=level_upper,
                scope=scope,
                source=source,
                message=message,
                trace_id=trace_id,
                subscribe_id=subscribe_id,
                workflow_id=workflow_id,
                job_id=job_id,
                plugin_id=plugin_id,
                raw=raw,
            )

            seen_keys: Set[str] = set()
            for target_scope in target_scopes:
                buf_key = self._resolve_buffer_key_locked(target_scope)
                if buf_key in seen_keys:
                    continue
                seen_keys.add(buf_key)
                buf = self._get_or_create_buffer_locked(buf_key)
                buf.append(item)
                self._latest_seq[buf_key] = seq

                if level_upper in {"ERROR", "CRITICAL"}:
                    err_q = self._error_ts.setdefault(buf_key, deque())
                    err_q.append(ts_sec)
                    self._prune_window_locked(err_q, ts_sec)
                elif level_upper == "WARNING":
                    warn_q = self._warn_ts.setdefault(buf_key, deque())
                    warn_q.append(ts_sec)
                    self._prune_window_locked(warn_q, ts_sec)

            # 在与分配 seq / 写入 RingBuffer 同一临界区内严格按序入订阅者待投递缓冲，
            # 杜绝多线程在锁外抢跑导致大 seq 先到达并静默丢弃晚到小 seq
            notify_subscribers = self._broadcaster.enqueue_ordered(item, target_scopes)

        # 锁外唤醒事件循环排空缓冲，兼顾零死锁与严格顺序
        if notify_subscribers:
            self._broadcaster.notify_subscribers(notify_subscribers)
        return item

    def _resolve_scope_disk_files(
        self,
        normalized_scope: str,
        plugin_id: Optional[str],
    ) -> List[Path]:
        """定位指定板块对应的磁盘日志文件列表（按从新到旧排序）。"""
        log_root = self._get_log_root()
        if plugin_id:
            plugin_dir = log_root / "plugins"
            if not plugin_dir.exists() or not plugin_dir.is_dir():
                return []
            # 优先精确文件名，其次大小写不敏感匹配磁盘实际文件名
            exact = _collect_rotated_files(plugin_dir, f"{plugin_id}.log")
            if exact:
                return exact
            target_lower = f"{plugin_id.lower()}.log"
            try:
                for entry in plugin_dir.iterdir():
                    if entry.is_file() and entry.name.lower() == target_lower:
                        return _collect_rotated_files(plugin_dir, entry.name)
            except OSError:
                return []
            return []

        spec = LOG_SCOPE_SPEC_MAP.get(normalized_scope)
        if spec is None:
            return []
        rel_path = Path(spec.rel_path)
        return _collect_rotated_files(log_root / rel_path.parent, rel_path.name)

    @staticmethod
    def _sum_file_sizes(files: Sequence[Path]) -> int:
        """汇总文件列表中所有存在文件的磁盘总字节数。"""
        total = 0
        for fp in files:
            try:
                total += fp.stat().st_size
            except OSError:
                continue
        return total

    @staticmethod
    def _lookup_plugin_display_names() -> Dict[str, str]:
        """
        安全读取已加载插件的展示名称映射（小写插件 ID -> 友好名称）。

        仅检查已存在的 PluginManager 单例，绝不触发插件扫描或初始化副作用。
        """
        names: Dict[str, str] = {}
        try:
            # pylint: disable=import-outside-toplevel
            from app.core.plugin import PluginManager

            instance = PluginManager.get_existing_instance()
            if instance is None:
                return names
            for pid, plugin_obj in getattr(instance, "running_plugins", {}).items():
                display = getattr(plugin_obj, "plugin_name", None) or pid
                names[pid.lower()] = str(display)
            for pid, plugin_cls in getattr(instance, "_plugins", {}).items():
                if pid.lower() not in names:
                    display = getattr(plugin_cls, "plugin_name", None) or pid
                    names[pid.lower()] = str(display)
        except Exception:
            return names
        return names

    def get_scopes_info(self) -> LogScopesResponse:
        """
        汇总全部 11 个系统板块、各独立插件日志板块的占用大小、最新序号与近 1 小时告警错误统计。

        :return: ``LogScopesResponse`` 实例
        """
        now_ts = time.time()
        log_root = self._get_log_root()
        plugin_display_names = self._lookup_plugin_display_names()

        with self._lock:
            scope_stats: Dict[str, Tuple[int, int, int]] = {}
            for spec in LOG_SCOPE_SPECS:
                key = spec.id.value
                err_cnt = self._prune_window_locked(
                    self._error_ts.setdefault(key, deque()), now_ts
                )
                warn_cnt = self._prune_window_locked(
                    self._warn_ts.setdefault(key, deque()), now_ts
                )
                scope_stats[key] = (
                    self._latest_seq.get(key, 0),
                    err_cnt,
                    warn_cnt,
                )

            plugin_keys_snapshot = dict(self._plugin_canonical_ids)
            plugin_stats: Dict[str, Tuple[int, int, int]] = {}
            for lower_pid in plugin_keys_snapshot:
                buf_key = f"plugin:{lower_pid}"
                err_cnt = self._prune_window_locked(
                    self._error_ts.setdefault(buf_key, deque()), now_ts
                )
                warn_cnt = self._prune_window_locked(
                    self._warn_ts.setdefault(buf_key, deque()), now_ts
                )
                plugin_stats[lower_pid] = (
                    self._latest_seq.get(buf_key, 0),
                    err_cnt,
                    warn_cnt,
                )

        # 1. 构建 11 个固定系统板块信息
        scopes_info: List[LogScopeInfo] = []
        for spec in LOG_SCOPE_SPECS:
            key = spec.id.value
            files = self._resolve_scope_disk_files(key, None)
            file_size = self._sum_file_sizes(files)
            latest_seq, err_cnt, warn_cnt = scope_stats.get(key, (0, 0, 0))
            scopes_info.append(
                LogScopeInfo(
                    id=key,
                    name=spec.name,
                    description=spec.description,
                    category=spec.category,
                    file_size=file_size,
                    latest_seq=latest_seq,
                    error_count_1h=err_cnt,
                    warn_count_1h=warn_cnt,
                )
            )

        # 2. 扫描磁盘 plugins/*.log* 与内存中已记录插件，去重聚合
        discovered_plugins: Dict[str, str] = dict(plugin_keys_snapshot)
        plugin_file_sizes: Dict[str, int] = {}
        plugin_dir = log_root / "plugins"
        if plugin_dir.exists() and plugin_dir.is_dir():
            try:
                for entry in plugin_dir.iterdir():
                    if not entry.is_file():
                        continue
                    name = entry.name
                    if name.endswith(".log"):
                        pid = name[:-4]
                    elif ".log." in name:
                        pid = name.split(".log.", 1)[0]
                    else:
                        continue
                    if not pid or not _PLUGIN_ID_RE.fullmatch(pid):
                        continue
                    lower_pid = pid.lower()
                    discovered_plugins.setdefault(lower_pid, pid)
                    try:
                        plugin_file_sizes[lower_pid] = (
                            plugin_file_sizes.get(lower_pid, 0) + entry.stat().st_size
                        )
                    except OSError:
                        continue
            except OSError:
                pass

        plugins_info: List[LogPluginScopeInfo] = []
        for lower_pid, canonical_pid in sorted(
            discovered_plugins.items(), key=lambda pair: pair[0]
        ):
            latest_seq, err_cnt, warn_cnt = plugin_stats.get(lower_pid, (0, 0, 0))
            plugins_info.append(
                LogPluginScopeInfo(
                    id=f"plugin:{canonical_pid}",
                    plugin_id=canonical_pid,
                    name=plugin_display_names.get(lower_pid, canonical_pid),
                    file_size=plugin_file_sizes.get(lower_pid, 0),
                    latest_seq=latest_seq,
                    error_count_1h=err_cnt,
                    warn_count_1h=warn_cnt,
                )
            )

        # 按最新活跃度与大小倒序排列，便于前端优先展示活跃插件
        plugins_info.sort(
            key=lambda item: (-item.latest_seq, -item.file_size, item.plugin_id.lower())
        )

        # 3. 统计日志目录真实总占用字节数
        total_size = 0
        if log_root.exists() and log_root.is_dir():
            try:
                for item in log_root.rglob("*"):
                    if item.is_file():
                        try:
                            total_size += item.stat().st_size
                        except OSError:
                            continue
            except OSError:
                pass

        return LogScopesResponse(
            scopes=scopes_info,
            plugins=plugins_info,
            total_size=total_size,
            total_quota_mb=self._get_total_quota_mb(),
        )

    @staticmethod
    def _parse_cursor(cursor: Optional[str]) -> Tuple[Optional[str], int, Optional[int]]:
        """
        解析分页游标。

        支持格式：
        - ``m:<seq>`` -> ``("m", seq, None)``
        - ``d:<file_idx>:<byte_offset>`` -> ``("d", file_idx, byte_offset)``
        """
        if not cursor or not cursor.strip():
            return None, 0, None
        parts = cursor.strip().split(":")
        if len(parts) == 2 and parts[0] == "m" and parts[1].isdigit():
            return "m", int(parts[1]), None
        if (
            len(parts) == 3
            and parts[0] == "d"
            and parts[1].isdigit()
            and parts[2].isdigit()
        ):
            return "d", int(parts[1]), int(parts[2])
        raise ValueError(f"无效的分页游标: {cursor}")

    def query(
        self,
        *,
        scope: str = LogScope.ALL.value,
        level: Optional[str] = None,
        q: Optional[str] = None,
        trace_id: Optional[str] = None,
        subscribe_id: Optional[int] = None,
        workflow_id: Optional[int] = None,
        since: Optional[int] = None,
        until: Optional[int] = None,
        before_cursor: Optional[str] = None,
        limit: int = 200,
        max_scan_bytes: Optional[int] = None,
    ) -> LogQueryResponse:
        """
        同步查询指定板块的结构化日志，内存不足时自动以 64KB 倒序分块无缝回溯磁盘与历史轮转文件。

        单次调用默认限制最多扫描 ``LOG_DISK_SCAN_BUDGET_BYTES``（16MB）磁盘字节；触达预算且仍有
        更早日志时提前返回当前命中项与精确 ``next_cursor``，支持调用方按需连续翻页而不丢历史。
        返回列表始终按时间正序（oldest -> newest）排列。
        """
        normalized_scope, plugin_id = normalize_scope_identifier(scope)
        safe_limit = max(1, min(int(limit), 1000))
        budget_bytes = (
            LOG_DISK_SCAN_BUDGET_BYTES
            if max_scan_bytes is None
            else int(max_scan_bytes)
        )
        cursor_kind, cursor_a, cursor_b = self._parse_cursor(before_cursor)
        criteria = build_filter_criteria(
            level=level,
            q=q,
            trace_id=trace_id,
            subscribe_id=subscribe_id,
            workflow_id=workflow_id,
            since=since,
            until=until,
        )

        buf_key = normalized_scope.lower()
        with self._lock:
            buf_snapshot = list(self._buffers.get(buf_key, ()))
            latest_seq = self._latest_seq.get(buf_key, 0)

        # 1. 若未指定磁盘游标，先从内存 RingBuffer 倒序查询
        mem_matched_desc: List[LogRecordItem] = []
        if cursor_kind in (None, "m"):
            seq_upper = cursor_a if cursor_kind == "m" else None
            for item in reversed(buf_snapshot):
                if seq_upper is not None and item.seq >= seq_upper:
                    continue
                if criteria.matches(item):
                    mem_matched_desc.append(item)
                    if len(mem_matched_desc) > safe_limit:
                        break

            # 内存本身已满足本页与“还有更早记录”的判断，零磁盘 I/O 直接返回
            if len(mem_matched_desc) > safe_limit:
                page_desc = mem_matched_desc[:safe_limit]
                page_asc = list(reversed(page_desc))
                return LogQueryResponse(
                    scope=normalized_scope,
                    items=page_asc,
                    next_cursor=f"m:{page_asc[0].seq}",
                    latest_seq=latest_seq,
                    has_more=True,
                )

        # 2. 内存已扫尽或显式传入磁盘游标 d:<file_idx>:<offset>，从磁盘 64KB 倒序补齐
        files = self._resolve_scope_disk_files(normalized_scope, plugin_id)
        default_scope = (
            LogScope.PLUGIN.value
            if plugin_id
            else (
                normalized_scope
                if normalized_scope in _VALID_INDIVIDUAL_SCOPES
                else LogScope.SYSTEM.value
            )
        )

        # 构建内存覆盖边界，避免内存尾部记录与磁盘当前活跃文件重复
        mem_oldest_epoch_ms: Optional[int] = None
        mem_boundary_first_lines: Set[str] = set()
        if cursor_kind in (None, "m") and buf_snapshot:
            mem_oldest_epoch_ms = buf_snapshot[0].epoch_ms
            for mem_item in buf_snapshot:
                if mem_item.epoch_ms == mem_oldest_epoch_ms:
                    mem_boundary_first_lines.add(mem_item.raw.splitlines()[0])
                elif mem_item.epoch_ms > mem_oldest_epoch_ms:
                    break

        disk_start_file = cursor_a if cursor_kind == "d" else 0
        disk_start_offset = cursor_b if cursor_kind == "d" else None

        combined_desc: List[Tuple[LogRecordItem, Optional[str]]] = [
            (item, f"m:{item.seq}") for item in mem_matched_desc
        ]
        has_more = False
        budget_resume_cursor: Optional[str] = None

        if files:
            scan_stats: Dict[str, Any] = {
                "bytes_read": 0,
                "bytes_consumed": 0,
                "resume_cursor": None,
            }
            for disk_item, file_idx, line_offset in _iter_disk_records_reversed(
                files,
                start_file_idx=disk_start_file,
                start_byte_offset=disk_start_offset,
                default_scope=default_scope,
                default_plugin_id=plugin_id,
                scan_stats=scan_stats,
                max_non_record_bytes=budget_bytes if budget_bytes > 0 else None,
            ):
                # 跳过仍在内存 RingBuffer 覆盖区间内的磁盘副本，保证无缝不重复
                if mem_oldest_epoch_ms is not None:
                    if disk_item.epoch_ms > mem_oldest_epoch_ms:
                        continue
                    if (
                        disk_item.epoch_ms == mem_oldest_epoch_ms
                        and disk_item.raw.splitlines()[0] in mem_boundary_first_lines
                    ):
                        continue

                # 利用日志文件时间递增特性，早于 since 超过容差窗口时提前停止扫描
                if (
                    criteria.since is not None
                    and disk_item.epoch_ms < criteria.since - _SINCE_PRUNE_TOLERANCE_MS
                ):
                    break

                if criteria.matches(disk_item):
                    if len(combined_desc) >= safe_limit:
                        # 已攒够本页且发现存在更早的一条匹配记录
                        has_more = True
                        break
                    combined_desc.append((disk_item, f"d:{file_idx}:{line_offset}"))

                # 达到单次磁盘扫描字节预算且仍有更早磁盘字节时提前返回，供调用方凭 next_cursor 续扫
                if (
                    budget_bytes > 0
                    and scan_stats["bytes_consumed"] >= budget_bytes
                    and _has_earlier_disk_bytes(files, file_idx, line_offset)
                ):
                    has_more = True
                    budget_resume_cursor = f"d:{file_idx}:{line_offset}"
                    break

            if not has_more and scan_stats.get("resume_cursor"):
                has_more = True
                budget_resume_cursor = scan_stats["resume_cursor"]

        page_entries_desc = combined_desc[:safe_limit]
        if has_more:
            if budget_resume_cursor is not None:
                next_cursor = budget_resume_cursor
            elif page_entries_desc:
                next_cursor = page_entries_desc[-1][1]
            else:
                next_cursor = None
        else:
            next_cursor = None
        page_items_asc = [entry[0] for entry in reversed(page_entries_desc)]
        return LogQueryResponse(
            scope=normalized_scope,
            items=page_items_asc,
            next_cursor=next_cursor,
            latest_seq=latest_seq,
            has_more=has_more,
        )

    async def async_query(self, **kwargs) -> LogQueryResponse:
        """
        异步查询多板块日志，将潜在的 64KB 倒序磁盘 I/O 隔离到 worker thread 执行。
        """
        return await anyio.to_thread.run_sync(lambda: self.query(**kwargs))

    def get_stream_initial_records(
        self,
        *,
        scope: str = LogScope.ALL.value,
        level: Optional[str] = None,
        q: Optional[str] = None,
        trace_id: Optional[str] = None,
        subscribe_id: Optional[int] = None,
        workflow_id: Optional[int] = None,
        after_seq: Optional[int] = None,
        initial_limit: int = 100,
    ) -> List[LogRecordItem]:
        """
        为 SSE 建连提供初始补发记录。

        - 若提供 ``after_seq``（含 ``Last-Event-ID``）：从内存补发全部 ``seq > after_seq`` 的匹配增量；
        - 否则：返回最近 ``initial_limit`` 条匹配记录，内存不足时自动回读磁盘尾部补齐。
        """
        normalized_scope, _ = normalize_scope_identifier(scope)
        safe_limit = max(0, min(int(initial_limit), 1000))
        criteria = build_filter_criteria(
            level=level,
            q=q,
            trace_id=trace_id,
            subscribe_id=subscribe_id,
            workflow_id=workflow_id,
        )
        buf_key = normalized_scope.lower()

        if after_seq is not None:
            with self._lock:
                buf_snapshot = list(self._buffers.get(buf_key, ()))
            matched = [
                item
                for item in buf_snapshot
                if item.seq > after_seq and criteria.matches(item)
            ]
            max_replay = max(safe_limit, LOG_STREAM_AFTER_SEQ_REPLAY_LIMIT)
            return matched[-max_replay:]

        if safe_limit == 0:
            return []

        result = self.query(
            scope=normalized_scope,
            level=level,
            q=q,
            trace_id=trace_id,
            subscribe_id=subscribe_id,
            workflow_id=workflow_id,
            limit=safe_limit,
        )
        return result.items

    def enforce_disk_quota(self, quota_mb: Optional[int] = None) -> int:
        """
        手动触发日志目录总磁盘配额清理护栏（仅清理最旧归档轮转文件，绝不删除活跃 .log）。

        :param quota_mb: 可选覆盖配额（MB），缺省读取配置项 LOG_TOTAL_MAX_SIZE_MB
        :return: 本次删除的归档日志文件数量
        """
        # pylint: disable=import-outside-toplevel
        from app.log import NonBlockingFileHandler

        return NonBlockingFileHandler.enforce_disk_quota(
            log_root=self._get_log_root(),
            quota_mb=quota_mb if quota_mb is not None else self._get_total_quota_mb(),
        )

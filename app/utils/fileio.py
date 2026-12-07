"""
面向大文件顺序读取与流式摘要的底层文件 I/O 辅助工具。

提供基于 POSIX `fadvise` 的页缓存滞后回收读取器（DropBehindReader）与
单遍多摘要计算函数（streaming_digests），用于避免网盘大文件上传在容器环境下
把内核页缓存推高至内存上限（OOM）。在不支持 `os.posix_fadvise` 的平台
（如 macOS/Windows）自动退化为空操作。
"""

from __future__ import annotations

import mmap
import os
from pathlib import Path
from typing import Any, Callable, Dict, Mapping, Optional, Tuple

DEFAULT_READ_BUFFER_SIZE = 4 * 1024 * 1024
DEFAULT_DROP_BEHIND_BYTES = 32 * 1024 * 1024
_PAGE_SIZE = max(4096, getattr(mmap, "PAGESIZE", 4096))


def _safe_posix_fadvise(fd: int, offset: int, length: int, advice: int) -> None:
    """安全调用 os.posix_fadvise；不支持或失败时静默忽略。"""
    fadvise = getattr(os, "posix_fadvise", None)
    if fadvise is None:
        return
    try:
        fadvise(fd, offset, length, advice)
    except OSError:
        return


def _align_down(value: int, page_size: int = _PAGE_SIZE) -> int:
    """向下对齐到页边界。"""
    if value <= 0:
        return 0
    return (value // page_size) * page_size


class DropBehindReader:
    """
    带页缓存滞后回收的二进制顺序读取器。

    - 打开/包装文件对象时发出 `POSIX_FADV_SEQUENTIAL` 提示内核加倍预读；
    - 随着顺序读取推进，超过滞后窗口（默认 32 MiB）后按页边界对已消费区间
      调用 `POSIX_FADV_DONTNEED` 释放干净页缓存；
    - 支持 `release_consumed()` 在分片确认后主动立即回收已消费区间；
    - 发生向后 `seek`（例如分片重试回退）时同步回退回收水位，避免越界丢弃未读区间；
    - `close()` 时回收整个文件的干净页缓存。
    """

    def __init__(
        self,
        fileobj: Any,
        *,
        drop_behind_bytes: int = DEFAULT_DROP_BEHIND_BYTES,
        close_underlying: bool = True,
    ) -> None:
        self._file = fileobj
        self._drop_behind_bytes = max(0, int(drop_behind_bytes))
        self._close_underlying = close_underlying
        self._fd: Optional[int] = None
        try:
            self._fd = fileobj.fileno()
        except (AttributeError, OSError, ValueError):
            self._fd = None

        try:
            current_pos = int(fileobj.tell())
        except (AttributeError, OSError, ValueError):
            current_pos = 0
        self._dropped_until = _align_down(current_pos)
        self._closed = False

        if self._fd is not None:
            adv_seq = getattr(os, "POSIX_FADV_SEQUENTIAL", None)
            if adv_seq is not None:
                _safe_posix_fadvise(self._fd, 0, 0, adv_seq)

    def _drop_range(self, start: int, end: int) -> None:
        """按页对齐回收 [start, end) 区间内的干净页缓存。"""
        if self._fd is None:
            return
        adv_dontneed = getattr(os, "POSIX_FADV_DONTNEED", None)
        if adv_dontneed is None:
            return
        aligned_start = _align_down(start)
        aligned_end = _align_down(end)
        if aligned_end <= aligned_start:
            return
        _safe_posix_fadvise(self._fd, aligned_start, aligned_end - aligned_start, adv_dontneed)
        self._dropped_until = max(self._dropped_until, aligned_end)

    def _maybe_drop_behind(self) -> None:
        """当已消费未回收数据超过滞后窗口时触发回收。"""
        if self._fd is None:
            return
        try:
            pos = int(self._file.tell())
        except (AttributeError, OSError, ValueError):
            return
        drop_target = pos - self._drop_behind_bytes
        if drop_target > self._dropped_until:
            self._drop_range(self._dropped_until, drop_target)

    def release_consumed(self) -> None:
        """立即按页对齐回收当前读取游标之前已消费区间的干净页缓存。"""
        if self._fd is None or self._closed:
            return
        try:
            pos = int(self._file.tell())
        except (AttributeError, OSError, ValueError):
            return
        if pos > self._dropped_until:
            self._drop_range(self._dropped_until, pos)

    def read(self, size: int = -1) -> bytes:
        data = self._file.read(size)
        if data:
            self._maybe_drop_behind()
        return data

    def readinto(self, buffer: Any) -> int:
        readinto_fn = getattr(self._file, "readinto", None)
        if callable(readinto_fn):
            n = int(readinto_fn(buffer))
        else:
            chunk = self._file.read(len(buffer))
            n = len(chunk)
            if n:
                buffer[:n] = chunk
        if n > 0:
            self._maybe_drop_behind()
        return n

    def seek(self, offset: int, whence: int = os.SEEK_SET) -> int:
        new_pos = int(self._file.seek(offset, whence))
        aligned = _align_down(new_pos)
        if aligned < self._dropped_until:
            self._dropped_until = aligned
        return new_pos

    def tell(self) -> int:
        return int(self._file.tell())

    def fileno(self) -> int:
        if self._fd is None:
            return int(self._file.fileno())
        return self._fd

    @property
    def closed(self) -> bool:
        return self._closed or bool(getattr(self._file, "closed", False))

    def close(self) -> None:
        if self._closed:
            return
        self._closed = True
        try:
            if self._fd is not None:
                adv_dontneed = getattr(os, "POSIX_FADV_DONTNEED", None)
                if adv_dontneed is not None:
                    _safe_posix_fadvise(self._fd, 0, 0, adv_dontneed)
        finally:
            if self._close_underlying:
                self._file.close()

    def __enter__(self) -> "DropBehindReader":
        return self

    def __exit__(self, exc_type: Any, exc_val: Any, exc_tb: Any) -> None:
        self.close()

    def __getattr__(self, name: str) -> Any:
        return getattr(self._file, name)


def streaming_digests(
    path: Path,
    *,
    full_factories: Optional[Mapping[str, Callable[[], Any]]] = None,
    prefix_factories: Optional[Mapping[str, Tuple[int, Callable[[], Any]]]] = None,
    buffer_size: int = DEFAULT_READ_BUFFER_SIZE,
    drop_behind_bytes: int = DEFAULT_DROP_BEHIND_BYTES,
) -> Tuple[Dict[str, Any], Dict[str, Any]]:
    """
    单遍流式读取文件并同时计算多个完整摘要与前缀摘要。

    :param path: 本地文件路径
    :param full_factories: `{name: hasher_factory}`，消费完整文件
    :param prefix_factories: `{name: (prefix_len, hasher_factory)}`，仅消费前 prefix_len 字节
    :param buffer_size: 复用的读写缓冲区大小，默认 4 MiB
    :param drop_behind_bytes: 页缓存滞后回收窗口，默认 32 MiB
    :return: `(full_hashers, prefix_hashers)`，调用方按需 `.hexdigest()` 或 `.digest()`
    """
    full_hashers: Dict[str, Any] = {
        name: factory() for name, factory in (full_factories or {}).items()
    }
    prefix_specs: Dict[str, Tuple[int, Any]] = {
        name: (max(0, int(limit)), factory())
        for name, (limit, factory) in (prefix_factories or {}).items()
    }

    if not full_hashers and not prefix_specs:
        return {}, {}

    max_prefix = max((limit for limit, _ in prefix_specs.values()), default=0)
    need_full = bool(full_hashers)
    if not need_full and max_prefix <= 0:
        return {}, {name: hasher for name, (_, hasher) in prefix_specs.items()}

    buf_len = max(64 * 1024, int(buffer_size))
    if not need_full:
        buf_len = min(buf_len, max_prefix)
    buf = bytearray(buf_len)
    view = memoryview(buf)
    total_read = 0

    with open(path, "rb") as raw_file, DropBehindReader(
        raw_file, drop_behind_bytes=drop_behind_bytes
    ) as reader:
        while True:
            if not need_full:
                remaining = max_prefix - total_read
                if remaining <= 0:
                    break
                target = view[: min(buf_len, remaining)]
            else:
                target = view

            n = reader.readinto(target)
            if n <= 0:
                break

            chunk = target[:n]
            for hasher in full_hashers.values():
                hasher.update(chunk)

            for limit, hasher in prefix_specs.values():
                if total_read < limit:
                    take = min(n, limit - total_read)
                    hasher.update(chunk[:take])

            total_read += n

    return full_hashers, {name: hasher for name, (_, hasher) in prefix_specs.items()}

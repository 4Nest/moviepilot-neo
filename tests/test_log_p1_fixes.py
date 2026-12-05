"""Phase 1 后端日志引擎止血、SSE 实时流修复与高频噪声降级回归测试。"""

import asyncio
import concurrent.futures
import logging
import threading
import time
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest
from starlette.responses import StreamingResponse

from app.api.endpoints import system as system_endpoint
from app.chain.media import MediaChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.log import (
    LogEntry,
    LoggerManager,
    NonBlockingFileHandler,
    _inspect_code_filename,
    log_settings,
    logger,
)
from app.modules.emby import EmbyModule
from app.modules.jellyfin import JellyfinModule
from app.modules.plex import PlexModule
from app.modules.themoviedb import TheMovieDbModule
from app.schemas.types import MediaType


class _FakeRequest:
    """模拟 FastAPI Request 断连检查计数器。"""

    def __init__(self, max_disconnect_checks: int = 20):
        self.checks = 0
        self.max_checks = max_disconnect_checks

    async def is_disconnected(self) -> bool:
        """在达到最大检查次数后模拟客户端断开连接。"""
        self.checks += 1
        return self.checks > self.max_checks


@pytest.fixture(name="isolated_handler")
def fixture_isolated_handler(monkeypatch):
    """创建隔离的 NonBlockingFileHandler 实例，测试结束后自动关闭并恢复单例。"""
    original_instance = NonBlockingFileHandler._instance
    NonBlockingFileHandler._instance = None
    handler = NonBlockingFileHandler()
    try:
        yield handler
    finally:
        handler.shutdown()
        NonBlockingFileHandler._instance = original_instance


@pytest.fixture(name="isolated_log_dir")
def fixture_isolated_log_dir(monkeypatch, tmp_path: Path) -> Path:
    """将日志目录隔离到 pytest 临时路径，不触碰真实配置目录。"""
    config_path = tmp_path / "config"
    log_path = config_path / "logs"
    log_path.mkdir(parents=True, exist_ok=True)
    monkeypatch.setattr(settings, "CONFIG_DIR", str(config_path))
    monkeypatch.setattr(log_settings, "CONFIG_DIR", str(config_path))
    return log_path


def test_warn_and_stacklevel_caller_attribution_and_lru_cache(monkeypatch):
    """logger.warn() 不得错标 log.py，stacklevel 可穿透包装层，且路径解析命中 LRU 缓存。"""
    captured = []

    def _capture_write(self_h, level, message, file_path, exc_info=None):
        captured.append((level, message, str(file_path)))

    monkeypatch.setattr(NonBlockingFileHandler, "write_log", _capture_write)
    monkeypatch.setenv("MOVIEPILOT_DISABLE_CONSOLE_LOG", "1")
    _inspect_code_filename.cache_clear()

    # 1. warn() 与 warning() 均应归属当前测试文件
    logger.warning("direct-warning")
    logger.warn("legacy-warn")
    assert captured[0][1].startswith("test_log_p1_fixes.py - direct-warning")
    assert captured[1][1].startswith("test_log_p1_fixes.py - legacy-warn")

    # 2. 通过独立虚拟文件名验证 stacklevel=1 与 stacklevel=2 精确穿透包装层
    wrapper_ns = {"logger": logger}
    exec(
        compile(
            "def emit_wrapped(msg, level=1):\n"
            "    logger.warn(msg, stacklevel=level)\n",
            "/tmp/fake_project/app/helper/custom_wrapper.py",
            "exec",
        ),
        wrapper_ns,
    )
    caller_ns = {"emit_wrapped": wrapper_ns["emit_wrapped"]}
    exec(
        compile(
            "def call_both():\n"
            "    emit_wrapped('stay-wrapper', level=1)\n"
            "    emit_wrapped('reach-caller', level=2)\n",
            "/tmp/fake_project/app/chain/real_caller.py",
            "exec",
        ),
        caller_ns,
    )
    caller_ns["call_both"]()

    assert captured[2][1].startswith("custom_wrapper.py - stay-wrapper")
    assert captured[3][1].startswith("real_caller.py - reach-caller")

    # 3. 插件目录与 LRU 缓存命中验证
    before_hits = _inspect_code_filename.cache_info().hits
    plugin_info_1 = _inspect_code_filename("/srv/app/plugins/demo_plugin/__init__.py")
    plugin_info_2 = _inspect_code_filename("/srv/app/plugins/demo_plugin/__init__.py")
    assert plugin_info_1[:2] == ("demo_plugin", "demo_plugin")
    assert plugin_info_2 == plugin_info_1
    assert _inspect_code_filename.cache_info().hits > before_hits


def test_multithread_write_log_no_global_disk_lock_degradation(isolated_handler, tmp_path):
    """8 线程并发写入 8 个独立日志文件应全部走非阻塞单写队列，无丢行且不出现同步锁退化。"""
    per_thread = 300
    total_lines = 8 * per_thread

    # 单线程写 2400 条
    single_file = tmp_path / "single.log"
    t0 = time.perf_counter()
    for i in range(total_lines):
        isolated_handler.write_log("INFO", f"single.py - msg {i}", single_file)
    single_enqueue_ms = (time.perf_counter() - t0) * 1000
    assert isolated_handler.flush(timeout=5.0) is True

    # 8 线程各自并发写 300 条到独立文件
    def _worker(idx: int) -> None:
        fp = tmp_path / f"worker_{idx}.log"
        for i in range(per_thread):
            isolated_handler.write_log("INFO", f"worker_{idx}.py - msg {i}", fp)

    t1 = time.perf_counter()
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        list(pool.map(_worker, range(8)))
    mt_enqueue_ms = (time.perf_counter() - t1) * 1000
    assert isolated_handler.flush(timeout=5.0) is True

    # 校验全部日志 100% 落盘无丢失
    single_lines = single_file.read_text(encoding="utf-8").splitlines()
    assert len(single_lines) == total_lines
    for idx in range(8):
        worker_lines = (tmp_path / f"worker_{idx}.log").read_text(encoding="utf-8").splitlines()
        assert len(worker_lines) == per_thread

    # 并发提交阶段应保持毫秒级非阻塞完成（远低于旧版全局锁同步写盘退化）
    assert mt_enqueue_ms < 500.0
    assert single_enqueue_ms < 500.0


def test_non_blocking_queue_drops_debug_above_80_percent_without_blocking(monkeypatch, tmp_path):
    """队列占用达到 80% 阈值时应自动丢弃 DEBUG 日志，同时保护 INFO/WARNING 正常入队不阻塞。"""
    original_instance = NonBlockingFileHandler._instance
    NonBlockingFileHandler._instance = None
    monkeypatch.setattr(log_settings, "ASYNC_FILE_QUEUE_SIZE", 10)
    # 阻断后台写线程消费，稳定构造高水位队列
    pause_writer = threading.Event()
    writer_blocked = threading.Event()
    orig_batch_writer = NonBlockingFileHandler._batch_writer

    def _paused_writer(self_h):
        writer_blocked.set()
        pause_writer.wait(timeout=5.0)
        orig_batch_writer(self_h)

    monkeypatch.setattr(NonBlockingFileHandler, "_batch_writer", _paused_writer)
    handler = NonBlockingFileHandler()
    log_file = tmp_path / "backpressure.log"

    try:
        assert writer_blocked.wait(timeout=2.0)
        # 填满至 8/10（80% 水位）
        for i in range(8):
            assert handler._write_non_blocking(LogEntry("INFO", f"info-{i}", log_file)) is True

        # 高水位下 DEBUG 应被自动丢弃且不阻塞
        assert handler._write_non_blocking(LogEntry("DEBUG", "drop-me", log_file)) is False
        assert handler._dropped_debug_count == 1

        # INFO/WARNING 仍可占满剩余 20% 保护槽位
        assert handler._write_non_blocking(LogEntry("WARNING", "keep-warn-1", log_file)) is True
        assert handler._write_non_blocking(LogEntry("ERROR", "keep-err-2", log_file)) is True

        # 队满后继续写入不得阻塞或抛异常
        assert handler._write_non_blocking(LogEntry("INFO", "overflow-info", log_file)) is False
        assert handler._dropped_overflow_count == 1

        # 放行写线程并排空，确认被保留日志完整落盘、被丢弃 DEBUG 未落盘
        pause_writer.set()
        assert handler.flush(timeout=5.0) is True
        content = log_file.read_text(encoding="utf-8")
        assert "drop-me" not in content
        assert "keep-warn-1" in content
        assert "keep-err-2" in content
    finally:
        pause_writer.set()
        handler.shutdown()
        NonBlockingFileHandler._instance = original_instance


def test_update_loggers_hot_reloads_rotating_file_handlers(monkeypatch, isolated_log_dir):
    """LoggerManager.update_loggers() 必须热更新已创建 RotatingFileHandler 的滚动参数、格式和级别。"""
    original_instance = NonBlockingFileHandler._instance
    original_file_handler = LoggerManager._file_handler
    NonBlockingFileHandler._instance = None
    handler = NonBlockingFileHandler()
    monkeypatch.setattr(LoggerManager, "_file_handler", handler)
    monkeypatch.setenv("MOVIEPILOT_DISABLE_CONSOLE_LOG", "1")
    monkeypatch.setattr(log_settings, "DEBUG", False)
    monkeypatch.setattr(log_settings, "LOG_LEVEL", "INFO")
    monkeypatch.setattr(log_settings, "LOG_MAX_FILE_SIZE", 5)
    monkeypatch.setattr(log_settings, "LOG_BACKUP_COUNT", 10)
    monkeypatch.setattr(log_settings, "LOG_FILE_FORMAT", "【%(levelname)s】%(asctime)s - %(message)s")

    mgr = LoggerManager()
    log_file = isolated_log_dir / "moviepilot.log"

    try:
        mgr.info("before-reload")
        assert mgr.flush(timeout=5.0) is True

        rfh = handler._rotating_handlers[log_file]
        assert rfh.maxBytes == 5 * 1024 * 1024
        assert rfh.backupCount == 10
        assert rfh.level == logging.INFO

        # 热更新全部文件日志配置
        monkeypatch.setattr(log_settings, "LOG_MAX_FILE_SIZE", 2)
        monkeypatch.setattr(log_settings, "LOG_BACKUP_COUNT", 4)
        monkeypatch.setattr(log_settings, "LOG_FILE_FORMAT", "[RELOADED][%(levelname)s] %(message)s")
        monkeypatch.setattr(log_settings, "LOG_LEVEL", "WARNING")

        mgr.update_loggers()

        assert rfh.maxBytes == 2 * 1024 * 1024
        assert rfh.backupCount == 4
        assert rfh.level == logging.WARNING
        assert rfh.formatter._fmt == "[RELOADED][%(levelname)s] %(message)s"

        # 验证热更新后的级别过滤与新格式生效
        mgr.info("should-be-filtered")
        mgr.warning("after-reload-warning")
        assert mgr.flush(timeout=5.0) is True

        text = log_file.read_text(encoding="utf-8")
        assert "should-be-filtered" not in text
        assert "[RELOADED][WARNING] test_log_p1_fixes.py - after-reload-warning" in text
    finally:
        handler.shutdown()
        LoggerManager._file_handler = original_file_handler
        NonBlockingFileHandler._instance = original_instance


def test_get_logging_sse_zero_loss_window_burst_rollover_and_heartbeat(monkeypatch, isolated_log_dir):
    """get_logging SSE 必须做到历史→tail 零丢行、突发批量全量推送、rollover 无缝续传与定期心跳保活。"""
    log_file = isolated_log_dir / "sse_p1.log"

    async def _verify_all():
        # 1. 历史读取与实时 tail 衔接窗口写入 0 丢失
        log_file.write_text("【INFO】2026-12-04 10:00:00,000 - init.py - hist_line\n", encoding="utf-8")
        monkeypatch.setattr(asyncio, "sleep", AsyncMock(return_value=None))
        req0 = _FakeRequest(max_disconnect_checks=3)
        resp0 = await system_endpoint.get_logging(request=req0, length=50, logfile="sse_p1.log", _=None)
        gen0 = resp0.body_iterator
        first = await gen0.__anext__()
        assert "hist_line" in first

        # 在消费首条历史行后、进入 tail 循环前写入新日志
        with log_file.open("a", encoding="utf-8") as fh:
            fh.write("【INFO】2026-12-04 10:00:00,500 - sub.py - window_line_1\n")
            fh.write("【INFO】2026-12-04 10:00:00,600 - sub.py - window_line_2\n")
        window_chunks = [c async for c in gen0]
        assert any("window_line_1" in c for c in window_chunks)
        assert any("window_line_2" in c for c in window_chunks)

        # 2. 实时阶段单次突发写入 10 行全部读尽推送，无滞后丢尾
        log_file.write_text("【INFO】2026-12-04 10:00:00,000 - init.py - seed\n", encoding="utf-8")
        sleep_calls = 0

        async def _sleep_and_burst(_sec):
            nonlocal sleep_calls
            sleep_calls += 1
            if sleep_calls == 1:
                with log_file.open("a", encoding="utf-8") as fh:
                    for i in range(1, 11):
                        fh.write(f"【INFO】2026-12-04 10:00:01,0{i:02d} - sub.py - burst_{i}\n")

        monkeypatch.setattr(asyncio, "sleep", _sleep_and_burst)
        req1 = _FakeRequest(max_disconnect_checks=4)
        resp1 = await system_endpoint.get_logging(request=req1, length=50, logfile="sse_p1.log", _=None)
        gen1 = resp1.body_iterator
        assert "seed" in await gen1.__anext__()
        burst_chunks = [c async for c in gen1 if c.startswith("data: ")]
        assert len(burst_chunks) == 10
        for i in range(1, 11):
            assert f"burst_{i}" in burst_chunks[i - 1]

        # 3. 模拟 5MB rollover：旧卷末追加残流行后 rename，新建更小的新文件继续写入
        log_file.write_text("【INFO】2026-12-04 10:00:00,000 - init.py - " + ("X" * 300) + "\n", encoding="utf-8")
        rollover_sleeps = 0

        async def _sleep_and_rollover(_sec):
            nonlocal rollover_sleeps
            rollover_sleeps += 1
            if rollover_sleeps == 1:
                with log_file.open("a", encoding="utf-8") as fh:
                    fh.write("【INFO】2026-12-04 10:00:59,999 - old.py - last_before_rollover\n")
                rotated = isolated_log_dir / "sse_p1.log.1"
                if rotated.exists():
                    rotated.unlink()
                log_file.rename(rotated)
                log_file.write_text(
                    "【INFO】2026-12-04 10:01:00,000 - new.py - fresh_after_rollover_1\n"
                    "【INFO】2026-12-04 10:01:01,000 - new.py - fresh_after_rollover_2\n",
                    encoding="utf-8",
                )

        monkeypatch.setattr(asyncio, "sleep", _sleep_and_rollover)
        req2 = _FakeRequest(max_disconnect_checks=5)
        resp2 = await system_endpoint.get_logging(request=req2, length=50, logfile="sse_p1.log", _=None)
        gen2 = resp2.body_iterator
        _ = await gen2.__anext__()
        rollover_chunks = [c async for c in gen2 if c.startswith("data: ")]
        assert any("last_before_rollover" in c for c in rollover_chunks)
        assert any("fresh_after_rollover_1" in c for c in rollover_chunks)
        assert any("fresh_after_rollover_2" in c for c in rollover_chunks)

        # 4. 空闲期间输出定期 SSE 心跳保活帧
        monkeypatch.setattr(system_endpoint, "_LOG_SSE_HEARTBEAT_INTERVAL", 0.0)
        monkeypatch.setattr(asyncio, "sleep", AsyncMock(return_value=None))
        req3 = _FakeRequest(max_disconnect_checks=2)
        resp3 = await system_endpoint.get_logging(request=req3, length=50, logfile="sse_p1.log", _=None)
        gen3 = resp3.body_iterator
        all_frames = [c async for c in gen3]
        assert ": keepalive\n\n" in all_frames

    asyncio.run(_verify_all())


def test_get_logging_length_minus_one_streams_reversed_in_worker_thread(monkeypatch, isolated_log_dir):
    """length=-1 必须在 worker thread 分块倒序流式输出，且结果与原始整文件反转逐字符一致。"""
    sample_cases = [
        ("trailing_nl.log", "第一行 alpha\n第二行 中文测试\n第三行 beta\n"),
        ("no_trailing_nl.log", "line1\nline2\nline3"),
        ("crlf_mixed.log", "a1\r\nb2中文\r\nc3\r\n"),
        ("empty.log", ""),
        ("multi_blank.log", "\n\n末行\n\n"),
    ]

    # 使用极小分块（11 字节）强迫跨越中文多字节字符与 CRLF 边界
    monkeypatch.setattr(system_endpoint, "_LOG_REVERSE_CHUNK_SIZE", 11)

    event_loop_thread = threading.current_thread().name
    reader_threads = []
    orig_read_next = system_endpoint._ReversedLogChunkReader.read_next_chunk

    def _spy_read_next(self_reader):
        reader_threads.append(threading.current_thread().name)
        return orig_read_next(self_reader)

    monkeypatch.setattr(system_endpoint._ReversedLogChunkReader, "read_next_chunk", _spy_read_next)

    async def _run_cases():
        for filename, content in sample_cases:
            fp = isolated_log_dir / filename
            fp.write_bytes(content.encode("utf-8"))
            response = await system_endpoint.get_logging(
                request=_FakeRequest(max_disconnect_checks=1),
                length=-1,
                logfile=filename,
                _=SimpleNamespace(super_user=True),
            )
            assert isinstance(response, StreamingResponse)
            assert response.media_type == "text/plain"
            chunks = [chunk async for chunk in response.body_iterator]
            actual = "".join(
                chunk.decode("utf-8") if isinstance(chunk, bytes) else chunk
                for chunk in chunks
            )
            normalized = content.replace("\r\n", "\n").replace("\r", "\n")
            expected = "\n".join(normalized.split("\n")[::-1])
            assert actual == expected, f"文件 {filename} 倒序输出不一致"

    asyncio.run(_run_cases())
    assert reader_threads
    assert all(name != event_loop_thread for name in reader_threads)


def test_noise_downgraded_to_debug_while_preserving_failure_warnings(monkeypatch):
    """TMDB 缓存命中/结果构建、MediaChain 识别起止、Emby/Jellyfin/Plex media_exists 应降为 DEBUG，保留失败告警。"""
    # 1. TheMovieDbModule 缓存命中与构建结果 -> DEBUG
    tmdb_infos = []
    tmdb_debugs = []
    monkeypatch.setattr("app.modules.themoviedb.logger.info", tmdb_infos.append)
    monkeypatch.setattr("app.modules.themoviedb.logger.debug", tmdb_debugs.append)

    tmdb_mod = object.__new__(TheMovieDbModule)
    tmdb_mod.category = SimpleNamespace(
        get_tv_category=lambda _info: "国产剧",
        get_movie_category=lambda _info: "华语电影",
    )
    tmdb_mod.cache = SimpleNamespace(
        get=lambda _meta: {"id": 1001, "type": MediaType.MOVIE, "title": "测试电影"}
    )
    tmdb_mod.tmdb = SimpleNamespace(
        get_info=lambda mtype, tmdbid: {
            "id": tmdbid,
            "media_type": mtype,
            "title": "测试电影",
            "release_date": "2025-01-01",
            "genres": [{"id": 18, "name": "剧情"}],
        }
    )
    tmdb_mod._validate_recognize_params = lambda *_a, **_kw: True
    tmdb_mod._fill_title_season_info = lambda *_a, **_kw: None
    tmdb_mod._process_episode_groups = lambda mi, *_a, **_kw: mi

    meta = MetaBase("测试电影.2025.1080p")
    meta.name = "测试电影"
    mi = tmdb_mod.recognize_media(meta=meta, cache=True)
    assert mi is not None
    assert tmdb_infos == []
    assert any("使用TMDB识别缓存" in msg for msg in tmdb_debugs)
    assert any("TMDB识别结果" in msg for msg in tmdb_debugs)

    # 2. MediaChain 同步识别起止 -> DEBUG，未识别时保留 warn
    media_infos = []
    media_debugs = []
    media_warns = []
    monkeypatch.setattr("app.chain.media.logger.info", media_infos.append)
    monkeypatch.setattr("app.chain.media.logger.debug", media_debugs.append)
    monkeypatch.setattr("app.chain.media.logger.warn", media_warns.append)
    monkeypatch.setattr("app.chain.media.eventmanager.check", lambda _et: False)

    media_chain = object.__new__(MediaChain)
    media_chain.recognize_media = lambda **_kw: MediaInfo(title="测试剧", year="2025", type=MediaType.TV)
    assert media_chain.recognize_by_meta(meta) is not None
    assert media_infos == []
    assert any("开始识别标题" in msg for msg in media_debugs)
    assert any("识别到媒体信息" in msg for msg in media_debugs)

    media_chain.recognize_media = lambda **_kw: None
    assert media_chain.recognize_by_meta(meta) is None
    assert any("未识别到媒体信息" in msg for msg in media_warns)

    # 3. Emby / Jellyfin / Plex media_exists 正常命中与未命中 -> DEBUG，查询失败 -> WARNING
    tv_media = MediaInfo(title="测试剧", year="2025", type=MediaType.TV, tmdb_id=12345)
    for mod_cls, module_path in (
        (EmbyModule, "app.modules.emby"),
        (JellyfinModule, "app.modules.jellyfin"),
        (PlexModule, "app.modules.plex"),
    ):
        infos = []
        debugs = []
        warnings = []
        monkeypatch.setattr(f"{module_path}.logger.info", infos.append)
        monkeypatch.setattr(f"{module_path}.logger.debug", debugs.append)
        monkeypatch.setattr(f"{module_path}.logger.warning", warnings.append)

        mod = object.__new__(mod_cls)
        fake_server_hit = SimpleNamespace(get_tv_episodes=lambda **_kw: ("id-1", {1: [1, 2]}))
        fake_server_miss = SimpleNamespace(get_tv_episodes=lambda **_kw: (None, {}))
        fake_server_fail = SimpleNamespace(get_tv_episodes=lambda **_kw: (None, None))

        mod.get_instances = lambda: {"srv-hit": fake_server_hit}
        assert mod.media_exists(tv_media) is not None
        assert infos == []
        assert any("找到了这些季集" in msg for msg in debugs)

        mod.get_instances = lambda: {"srv-miss": fake_server_miss}
        assert mod.media_exists(tv_media) is None
        assert infos == []
        assert any("没有在媒体库" in msg for msg in debugs)

        mod.get_instances = lambda: {"srv-fail": fake_server_fail}
        res_fail = mod.media_exists(tv_media)
        assert res_fail is not None and res_fail.query_failed is True
        assert any("季集查询失败" in msg for msg in warnings)

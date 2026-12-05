"""多板块日志并发安全、全面脱敏、防伪造注入与 SSE 零丢序红队加固回归测试。"""

import asyncio
import concurrent.futures
import io
import json
import logging
from pathlib import Path
import threading
import time
from types import SimpleNamespace
import zipfile

from fastapi import HTTPException
import pytest

from app.api.endpoints import system as system_endpoint
from app.core.config import settings
from app.doctor import checks as doctor_checks
from app.doctor.runner import DoctorRunner
from app.helper.log import (
    LogFilterCriteria,
    LogHelper,
)
from app.log import (
    LOG_CONTINUATION_PREFIX,
    LoggerManager,
    NonBlockingFileHandler,
    SensitiveMaskFilter,
    _SafeRotatingFileHandler,
    _inspect_code_filename,
    log_context,
    log_settings,
    logger,
    register_record_sink,
)
from app.schemas.types import LogScope


class _ControllableSSERequest:
    """可控断连信号的模拟 Request，用于多线程 SSE 压测。"""

    def __init__(self):
        self._disconnected = False
        self.headers: dict[str, str] = {}
        self.cookies: dict[str, str] = {}

    def disconnect(self) -> None:
        """主动标记客户端已断开连接。"""
        self._disconnected = True

    async def is_disconnected(self) -> bool:
        """返回客户端当前断连状态。"""
        return self._disconnected


@pytest.fixture(name="hardening_env")
def fixture_hardening_env(monkeypatch, tmp_path: Path) -> Path:
    """隔离日志目录、独立文件处理器、控制台 logger 缓存与 LogHelper 单例，结束精确还原。"""
    config_dir = tmp_path / "config"
    log_dir = config_dir / "logs"
    log_dir.mkdir(parents=True, exist_ok=True)

    original_handler_instance = NonBlockingFileHandler._instance
    original_mgr_handler = LoggerManager._file_handler
    original_loggers = dict(LoggerManager._loggers)

    NonBlockingFileHandler._instance = None
    fresh_handler = NonBlockingFileHandler()

    monkeypatch.setattr(settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(log_settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(log_settings, "DEBUG", False)
    monkeypatch.setattr(log_settings, "LOG_LEVEL", "INFO")
    monkeypatch.setattr(log_settings, "LOG_TOTAL_MAX_SIZE_MB", 200)
    monkeypatch.setattr(LoggerManager, "_file_handler", fresh_handler)
    LoggerManager._loggers.clear()
    monkeypatch.setenv("MOVIEPILOT_DISABLE_CONSOLE_LOG", "1")

    helper = LogHelper()
    helper.reset()
    register_record_sink(helper.record)
    _inspect_code_filename.cache_clear()

    try:
        yield log_dir
    finally:
        fresh_handler.shutdown()
        LoggerManager._file_handler = original_mgr_handler
        NonBlockingFileHandler._instance = original_handler_instance
        LoggerManager._loggers.clear()
        LoggerManager._loggers.update(original_loggers)
        helper.reset()
        register_record_sink(helper.record)
        _inspect_code_filename.cache_clear()


def test_concurrent_high_freq_rollover_quota_and_zip_download_zero_500(
    hardening_env: Path,
    monkeypatch,
    capsys,
):
    """高频 Rollover + 并发磁盘配额清理 + 并发 zip 下载压测必须 0 次 HTTP 500、0 次 doRollover 崩溃。"""
    # 调小轮转阈值，制造真实高频 Rollover 与配额回收碰撞
    monkeypatch.setattr(log_settings, "LOG_MAX_FILE_SIZE", 1)
    monkeypatch.setattr(log_settings, "LOG_BACKUP_COUNT", 4)
    monkeypatch.setattr(log_settings, "BATCH_WRITE_SIZE", 16)
    monkeypatch.setattr(log_settings, "WRITE_TIMEOUT", 0.01)

    subscribe_file = hardening_env / "scopes" / "subscribe.log"
    subscribe_file.parent.mkdir(parents=True, exist_ok=True)
    # 预创建超小单卷配额（4KB）的 handler，迫使短时间内发生大量真实 doRollover
    rfh = LoggerManager._file_handler._get_rotating_handler(
        subscribe_file,
        max_bytes=4 * 1024,
        backup_count=4,
    )
    assert isinstance(rfh, _SafeRotatingFileHandler)

    # 先种子写入确保目标文件存在
    with log_context(scope=LogScope.SUBSCRIBE, trace_id="seed0001"):
        logger.info("rollover-seed-line")
    assert logger.flush(timeout=5.0) is True

    stop_event = threading.Event()
    download_errors: list[BaseException] = []
    download_ok = 0
    quota_runs = 0
    lock = threading.Lock()
    payload = "R" * 420

    def _writer_worker(worker_id: int) -> None:
        idx = 0
        while not stop_event.is_set():
            with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=worker_id):
                logger.info(f"roll-w{worker_id}-{idx}-{payload}")
            idx += 1

    def _downloader_worker() -> None:
        nonlocal download_ok
        while not stop_event.is_set():
            try:
                spool, _ = system_endpoint._build_log_zip_spool("scope:subscribe")
                try:
                    data = spool.read()
                finally:
                    spool.close()
                with zipfile.ZipFile(io.BytesIO(data)) as archive:
                    assert archive.namelist()
                with lock:
                    download_ok += 1
            except BaseException as err:  # pylint: disable=broad-exception-caught
                with lock:
                    download_errors.append(err)

    def _quota_worker() -> None:
        nonlocal quota_runs
        while not stop_event.is_set():
            # 使用 1MB 配额并穿插极小目录级直接配额调用，高频与 doRollover 并发
            NonBlockingFileHandler.enforce_disk_quota(
                log_root=hardening_env,
                quota_mb=1,
            )
            with lock:
                quota_runs += 1
            time.sleep(0.005)

    threads = [
        threading.Thread(target=_writer_worker, args=(i,), daemon=True)
        for i in range(4)
    ]
    threads.extend(
        threading.Thread(target=_downloader_worker, daemon=True)
        for _ in range(2)
    )
    threads.append(threading.Thread(target=_quota_worker, daemon=True))

    for thread in threads:
        thread.start()
    time.sleep(1.2)
    stop_event.set()
    for thread in threads:
        thread.join(timeout=5.0)

    assert logger.flush(timeout=10.0) is True
    captured = capsys.readouterr()

    assert download_ok >= 30
    assert not download_errors, f"并发下载出现异常: {download_errors[:5]}"
    assert quota_runs >= 10
    assert "FileNotFoundError" not in captured.err
    assert "FileNotFoundError" not in captured.out
    assert subscribe_file.exists()


def test_safe_rotating_handler_and_zip_download_resilience_on_vanished_files(
    hardening_env: Path,
    monkeypatch,
):
    """验证滚动容错、旧卷消失跳过、活跃主文件瞬时重命名重试 1 次与符号链接穿越 404 防卫。"""
    # 1. _SafeRotatingFileHandler.doRollover 遭遇外部删卷时不得抛出且不丢新写入日志
    test_file = hardening_env / "scopes" / "download.log"
    test_file.parent.mkdir(parents=True, exist_ok=True)
    safe_handler = _SafeRotatingFileHandler(
        filename=str(test_file),
        maxBytes=128,
        backupCount=3,
        encoding="utf-8",
    )
    try:
        (test_file.parent / "download.log.1").write_text("old-1\n", encoding="utf-8")
        (test_file.parent / "download.log.2").write_text("old-2\n", encoding="utf-8")
        orig_rename = system_endpoint.os.rename

        def _flaky_rename(src: str, dst: str) -> None:
            if src.endswith(".1"):
                raise FileNotFoundError(src)
            orig_rename(src, dst)

        monkeypatch.setattr("app.log.os.rename", _flaky_rename)
        test_file.write_text("active-before\n", encoding="utf-8")
        safe_handler.doRollover()
        rec = logging.LogRecord("t", logging.INFO, "", 0, "after-flaky-rollover", (), None)
        safe_handler.emit(rec)
        safe_handler.flush()
        assert "after-flaky-rollover" in test_file.read_text(encoding="utf-8")
    finally:
        safe_handler.close()

    # 2. _collect_rotated_log_group 在 stat() 遇 FileNotFoundError 时安全跳过不抛 500
    vanish_dir = hardening_env / "vanish_test"
    vanish_dir.mkdir(parents=True, exist_ok=True)
    active = vanish_dir / "demo.log"
    keep_bak = vanish_dir / "demo.log.1"
    vanish_bak = vanish_dir / "demo.log.2"
    active.write_text("active", encoding="utf-8")
    keep_bak.write_text("bak1", encoding="utf-8")
    vanish_bak.write_text("bak2", encoding="utf-8")

    orig_stat = Path.stat

    def _vanishing_stat(self: Path, *args, **kwargs):
        if self.name == "demo.log.2":
            raise FileNotFoundError(str(self))
        return orig_stat(self, *args, **kwargs)

    monkeypatch.setattr(Path, "stat", _vanishing_stat)
    collected = system_endpoint._collect_rotated_log_group(vanish_dir, "demo.log")
    assert active in collected
    assert keep_bak in collected
    assert vanish_bak not in collected
    monkeypatch.setattr(Path, "stat", orig_stat)

    # 3. _build_log_zip_spool：旧卷消失跳过、活跃主文件首次 FileNotFoundError 重试 1 次成功
    sub_dir = hardening_env / "scopes"
    sub_active = sub_dir / "search.log"
    sub_bak = sub_dir / "search.log.1"
    sub_active.write_text("active-search-log\n", encoding="utf-8")
    sub_bak.write_text("bak-search-log\n", encoding="utf-8")

    orig_zip_write = zipfile.ZipFile.write
    active_attempts = 0

    def _flaky_zip_write(self, filename, arcname=None, compress_type=None, compresslevel=None):
        nonlocal active_attempts
        fp = Path(filename)
        if fp.name == "search.log.1":
            raise FileNotFoundError(str(fp))
        if fp.name == "search.log":
            active_attempts += 1
            if active_attempts == 1:
                raise FileNotFoundError(str(fp))
        return orig_zip_write(
            self,
            filename,
            arcname=arcname,
            compress_type=compress_type,
            compresslevel=compresslevel,
        )

    monkeypatch.setattr(zipfile.ZipFile, "write", _flaky_zip_write)
    spool, zip_stem = system_endpoint._build_log_zip_spool("scope:search")
    try:
        raw_zip = spool.read()
    finally:
        spool.close()
    assert active_attempts == 2
    with zipfile.ZipFile(io.BytesIO(raw_zip)) as archive:
        assert archive.namelist() == [f"{zip_stem}/search.log"]
        assert archive.read(f"{zip_stem}/search.log").decode("utf-8") == "active-search-log\n"
    monkeypatch.setattr(zipfile.ZipFile, "write", orig_zip_write)

    # 4. 符号链接指向日志根目录外仍必须严格拒绝返回 404
    outside_secret = hardening_env.parent / "outside_secret.txt"
    outside_secret.write_text("top-secret", encoding="utf-8")
    symlink_log = hardening_env / "plugins" / "evilplug.log"
    symlink_log.parent.mkdir(parents=True, exist_ok=True)
    symlink_log.symlink_to(outside_secret)
    with pytest.raises(HTTPException) as exc_info:
        system_endpoint._build_log_zip_spool("plugin:evilplug")
    assert exc_info.value.status_code == 404


def test_sensitive_mask_covers_all_variants_idempotently_and_matches_doctor():
    """SensitiveMaskFilter 与 doctor._mask_text 必须全覆盖 26+ 敏感凭据变体、保持幂等且不误伤正常字段。"""
    secret_cases: list[tuple[str, list[str], list[str]]] = [
        # (输入文本, 严禁泄露的明文子串列表, 应保留的非敏感上下文子串列表)
        (
            "proxy url=https%3A%2F%2Fsite.test%2Frss%3Fapikey%3DSECRET_URL_AK%26token%3DSECRET_URL_TK%26page%3D2",
            ["SECRET_URL_AK", "SECRET_URL_TK"],
            ["%26page%3D2"],
        ),
        (
            "encoded %26tmdb_api_key%3dSECRET_URL_TMDB%23frag",
            ["SECRET_URL_TMDB"],
            ["%23frag"],
        ),
        (
            "cfg tmdb_api_key=SECRET_TMDB_1 client_secret=SECRET_CLI_2 telegram_token=SECRET_TG_3 my_passkey=SECRET_PK_4",
            ["SECRET_TMDB_1", "SECRET_CLI_2", "SECRET_TG_3", "SECRET_PK_4"],
            ["tmdb_api_key=", "client_secret=", "telegram_token=", "my_passkey="],
        ),
        (
            "camel clientSecret=SECRET_CAMEL_1 accessToken=SECRET_CAMEL_2",
            ["SECRET_CAMEL_1", "SECRET_CAMEL_2"],
            ["clientSecret=", "accessToken="],
        ),
        (
            "multi cookie=uid=1; pass=SECRET_CK_PASS; sid=SECRET_CK_SID",
            ["uid=1", "SECRET_CK_PASS", "SECRET_CK_SID"],
            ["cookie=<REDACTED>"],
        ),
        (
            'RuntimeError("fetch failed cookie=uid=1; pass=SECRET_EXC_PASS; sid=SECRET_EXC_SID")',
            ["SECRET_EXC_PASS", "SECRET_EXC_SID"],
            ['cookie=<REDACTED>")'],
        ),
        (
            "header Cookie: sid=SECRET_HDR_SID; uid=42\nnext_line=safe_ok",
            ["SECRET_HDR_SID", "uid=42"],
            ["next_line=safe_ok"],
        ),
        (
            "bare tg bot123456:AAH_SECRET_BARE_TELEGRAM_TOKEN_XYZ ok",
            ["123456:AAH_SECRET_BARE_TELEGRAM_TOKEN_XYZ", "SECRET_BARE_TELEGRAM"],
            ["bot<REDACTED>", " ok"],
        ),
        (
            "url tg https://api.telegram.org/bot987654321:AAH_SECRET_URL_TELEGRAM_TOKEN/sendMessage",
            ["987654321", "SECRET_URL_TELEGRAM_TOKEN"],
            ["https://api.telegram.org/bot<REDACTED>/sendMessage"],
        ),
        (
            "socks socks5://proxyuser:SECRET_SOCKS5@proxy.internal:1080/path",
            ["SECRET_SOCKS5"],
            ["socks5://proxyuser:<REDACTED>@proxy.internal:1080/path"],
        ),
        (
            "redis redis://:SECRET_REDIS_ONLY@127.0.0.1:6379/0",
            ["SECRET_REDIS_ONLY"],
            ["redis://:<REDACTED>@127.0.0.1:6379/0"],
        ),
        (
            "pg postgresql://mpadmin:SECRET_PG_PASS@db.internal:5432/moviepilot",
            ["SECRET_PG_PASS"],
            ["postgresql://mpadmin:<REDACTED>@db.internal:5432/moviepilot"],
        ),
        (
            "https https://user:SECRET_HTTPS_PW@site.example/api",
            ["SECRET_HTTPS_PW"],
            ["https://user:<REDACTED>@site.example/api"],
        ),
        (
            "hdr Authorization: ApiKey SECRET_AUTH_APIKEY done",
            ["SECRET_AUTH_APIKEY"],
            ["Authorization: ApiKey <REDACTED>", "done"],
        ),
        (
            'hdr Authorization: MediaBrowser Client="MoviePilot", Device="Linux", Token="SECRET_MB_TOK"',
            ["SECRET_MB_TOK"],
            ['Token="<REDACTED>"'],
        ),
        (
            "hdr Authorization: Bearer SECRET_BEARER_JWT_VAL",
            ["SECRET_BEARER_JWT_VAL"],
            ["Authorization: Bearer <REDACTED>"],
        ),
        (
            r'escaped {\"passkey\": \"SECRET_ESC_PASSKEY\", \"name\": \"safe_item\"}',
            ["SECRET_ESC_PASSKEY"],
            [r'\"passkey\": \"<REDACTED>\"', r'\"name\": \"safe_item\"'],
        ),
        (
            """mixed_dq {"password": "abc'SECRET_MIX_DQ", "title": "ok"}""",
            ["SECRET_MIX_DQ"],
            ['"password": "<REDACTED>"', '"title": "ok"'],
        ),
        (
            """mixed_sq {'password': 'abc"SECRET_MIX_SQ', 'title': 'ok'}""",
            ["SECRET_MIX_SQ"],
            ["'password': '<REDACTED>'", "'title': 'ok'"],
        ),
        (
            "gh ghp_1234567890abcdefghij1234 gho_1234567890abcdefghij2345 "
            "ghu_1234567890abcdefghij3456 ghs_1234567890abcdefghij4567 "
            "ghr_1234567890abcdefghij5678 github_pat_1234567890_abcdefghij6789",
            [
                "ghp_1234567890abcdefghij1234",
                "gho_1234567890abcdefghij2345",
                "ghu_1234567890abcdefghij3456",
                "ghs_1234567890abcdefghij4567",
                "ghr_1234567890abcdefghij5678",
                "github_pat_1234567890_abcdefghij6789",
            ],
            ["gh "],
        ),
        (
            "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SECRET_JWT_SIG_XYZ123",
            ["eyJhbGciOiJIUzI1NiJ9", "SECRET_JWT_SIG_XYZ123"],
            ["jwt <REDACTED>"],
        ),
        (
            "hdrs X-Api-Key: SECRET_XAPI X-Emby-Token: SECRET_XEMBY PassKey=SECRET_PK_MIX",
            ["SECRET_XAPI", "SECRET_XEMBY", "SECRET_PK_MIX"],
            ["X-Api-Key: <REDACTED>", "X-Emby-Token: <REDACTED>", "PassKey=<REDACTED>"],
        ),
    ]

    for raw_text, forbidden_list, preserved_list in secret_cases:
        masked_log = SensitiveMaskFilter.mask_text(raw_text)
        masked_doc = doctor_checks._mask_text(raw_text)
        assert masked_log == masked_doc, f"日志与 Doctor 脱敏结果不一致: {raw_text}"
        # 幂等性校验
        assert SensitiveMaskFilter.mask_text(masked_log) == masked_log, f"脱敏不幂等: {raw_text}"
        for secret in forbidden_list:
            assert secret not in masked_log, f"敏感明文泄露({secret}): {masked_log}"
        for expected in preserved_list:
            assert expected in masked_log, f"非敏感上下文被误伤({expected}): {masked_log}"

    # 正常业务日志不得被误伤
    safe_samples = [
        "【INFO】2026-12-05 10:00:00,000 - [subscribe|sub=42|trace=deadbeef] subscribe.py - 刷新完成",
        "http://127.0.0.1:3001/api/v1/system/global?page=1&max_tokens=2048",
        "https://example.com/@author/post-123",
    ]
    for sample in safe_samples:
        assert SensitiveMaskFilter.mask_text(sample) == sample
        assert doctor_checks._mask_text(sample) == sample


def test_console_exc_info_lazy_args_and_disable_console_null_handler(
    hardening_env: Path,
    monkeypatch,
    capsys,
):
    """验证控制台异常堆栈与懒参数全脱敏，以及关闭控制台日志时挂载 NullHandler 禁止 lastResort 泄露。"""
    # 1. 开启控制台输出时：exc_info 堆栈与 get_logger 懒参数均必须完全脱敏
    monkeypatch.setenv("MOVIEPILOT_DISABLE_CONSOLE_LOG", "0")
    LoggerManager._loggers.clear()

    stream_buf = io.StringIO()
    orig_stream_handler = logging.StreamHandler

    def _capture_stream_handler(*_args, **_kwargs):
        return orig_stream_handler(stream_buf)

    monkeypatch.setattr("app.log.logging.StreamHandler", _capture_stream_handler)

    try:
        raise RuntimeError(
            "upstream fail passkey=SECRET_EXC_PK "
            "cookie=uid=1; pass=SECRET_EXC_CK; sid=SECRET_EXC_SID "
            "redis://:SECRET_EXC_REDIS@127.0.0.1:6379"
        )
    except RuntimeError:
        with log_context(scope=LogScope.SEARCH, trace_id="exc00001"):
            logger.error("request-crashed", exc_info=True)

    diag_logger = logger.get_logger("diag_lazy_args")
    diag_logger.info(
        "lazy url=%s token=%s raw=%s",
        "socks5://u:SECRET_LAZY_SOCKS@proxy:1080",
        "SECRET_LAZY_TOKEN",
        "bot123456:AAH_SECRET_LAZY_BOT_TOKEN_123456",
    )

    assert logger.flush(timeout=5.0) is True
    console_out = stream_buf.getvalue()
    disk_search = (hardening_env / "scopes" / "search.log").read_text(encoding="utf-8")
    ring_items = LogHelper().query(scope="search", trace_id="exc00001").items

    for secret in (
        "SECRET_EXC_PK",
        "SECRET_EXC_CK",
        "SECRET_EXC_SID",
        "SECRET_EXC_REDIS",
        "SECRET_LAZY_SOCKS",
        "SECRET_LAZY_TOKEN",
        "SECRET_LAZY_BOT_TOKEN",
    ):
        assert secret not in console_out, f"控制台泄露敏感信息: {secret}"
        assert secret not in disk_search, f"磁盘日志泄露敏感信息: {secret}"
        assert all(secret not in item.message and secret not in item.raw for item in ring_items)
    assert "RuntimeError:" in console_out
    assert "<REDACTED>" in console_out

    # 2. 关闭控制台输出（MOVIEPILOT_DISABLE_CONSOLE_LOG=1）时必须挂载 NullHandler，严禁触发 lastResort 写 stderr
    monkeypatch.setattr("app.log.logging.StreamHandler", orig_stream_handler)
    monkeypatch.setenv("MOVIEPILOT_DISABLE_CONSOLE_LOG", "1")
    LoggerManager._loggers.clear()
    capsys.readouterr()

    silent_logger = logger.get_logger("silent_lastresort_check")
    assert any(isinstance(h, logging.NullHandler) for h in silent_logger.handlers)

    try:
        raise ValueError("secret_in_lastresort passkey=SECRET_LAST_RESORT_PK")
    except ValueError:
        logger.error("silent-error-with-exc", exc_info=True)
        silent_logger.warning("silent-lazy token=%s", "SECRET_SILENT_LAZY", exc_info=True)

    assert logger.flush(timeout=5.0) is True
    captured = capsys.readouterr()
    assert captured.err == "", f"禁用控制台日志后 stderr 仍出现 lastResort 输出: {captured.err}"
    assert "SECRET_LAST_RESORT_PK" not in captured.err
    assert "SECRET_SILENT_LAZY" not in captured.err


def test_log_forging_multiline_injection_blocked_in_disk_and_doctor(
    hardening_env: Path,
):
    """多行伪造注入（\\n/\\r/控制台头/伪造 Traceback/异常夹带头/标签换行）必须被缩进隔离且 Doctor 零误报。"""
    with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=7):
        logger.info(
            "innocent_prefix\n"
            "【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil] fake.py - forged_lf"
        )
        logger.info(
            "innocent_cr\r"
            "【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil_cr] fake_cr.py - forged_cr"
        )
        logger.info(
            "innocent_console\r\n"
            "ERROR:   [system] 2026-12-05 00:00:00 fake_console.py - forged_console"
        )
        logger.info(
            "innocent_tb\n"
            "Traceback (most recent call last):\n"
            "RuntimeError: forged_traceback_boom"
        )
        logger.info(
            "tag-injection-check",
            trace_id="ok\n【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil_tag] fake_tag.py - forged_tag",
        )

    assert logger.flush(timeout=5.0) is True

    # 验证落盘续行已添加明确缩进前缀
    disk_text = (hardening_env / "scopes" / "subscribe.log").read_text(encoding="utf-8")
    assert f"\n{LOG_CONTINUATION_PREFIX}【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil]" in disk_text
    assert f"\n{LOG_CONTINUATION_PREFIX}【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil_cr]" in disk_text

    # 清空内存 RingBuffer，强制走磁盘倒序回读解析
    helper = LogHelper()
    helper.reset()

    sub_records = helper.query(scope="subscribe", limit=50).items
    assert len(sub_records) == 5
    assert all(rec.level == "INFO" for rec in sub_records)
    assert helper.query(scope="subscribe", level="ERROR").items == []
    assert helper.query(scope="all", level="ERROR").items == []
    for evil_trace in ("evil", "evil_cr", "evil_tag"):
        assert helper.query(scope="all", trace_id=evil_trace).items == []

    # Doctor 扫描磁盘日志与 stdout 日志均不得误报任何伪造的 ERROR / Traceback
    stdout_log = hardening_env / "moviepilot.stdout.log"
    stdout_log.write_text(
        "INFO:    [moviepilot] 2026-12-05 00:00:00 app.py - ok\n"
        f"{LOG_CONTINUATION_PREFIX}ERROR:   [system] 2026-12-05 00:00:00 fake.py - forged_stdout\n"
        f"{LOG_CONTINUATION_PREFIX}【ERROR】2026-12-05 00:00:00,000 - [system] fake.py - forged_stdout_2\n",
        encoding="utf-8",
    )
    runner = DoctorRunner()
    doctor_checks._check_logs(runner)
    assert runner.report.find("logs.recent") is not None
    assert runner.report.status.value == "healthy"
    assert not any(
        finding.id.endswith("recent_errors")
        for finding in runner.report.findings
    )

    # 异常消息内夹带伪造头：同样不得在磁盘回读时被拆成独立 ERROR 记录或伪造 trace_id
    try:
        raise ValueError(
            "wrapped_msg\n"
            "【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil_exc] fake_exc.py - forged_exc"
        )
    except ValueError:
        with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=7):
            logger.info("caught-non-fatal-notice", exc_info=True)
    assert logger.flush(timeout=5.0) is True
    disk_after_exc = (hardening_env / "scopes" / "subscribe.log").read_text(encoding="utf-8")
    assert f"\n{LOG_CONTINUATION_PREFIX}【ERROR】2026-12-05 00:00:00,000 - [system|trace=evil_exc]" in disk_after_exc
    helper.reset()
    assert len(helper.query(scope="subscribe", limit=50).items) == 6
    assert helper.query(scope="subscribe", level="ERROR").items == []
    assert helper.query(scope="all", trace_id="evil_exc").items == []

    # 再写入一条真实 ERROR + exc_info，确认正常异常仍可被磁盘回读与 Doctor 精确捕获
    try:
        raise Exception("genuine-crash-for-doctor")  # pylint: disable=broad-exception-raised
    except Exception:  # pylint: disable=broad-exception-caught
        with log_context(scope=LogScope.SUBSCRIBE, trace_id="real9999"):
            logger.error("genuine-error-entry", exc_info=True)
    assert logger.flush(timeout=5.0) is True
    helper.reset()

    real_errors = helper.query(scope="subscribe", level="ERROR").items
    assert len(real_errors) == 1
    assert real_errors[0].trace_id == "real9999"
    assert "genuine-crash-for-doctor" in real_errors[0].message

    runner_after = DoctorRunner()
    doctor_checks._check_logs(runner_after)
    assert runner_after.report.status.value == "degraded"
    assert any(
        "genuine-error-entry" in finding.detail and "genuine-crash-for-doctor" in finding.detail
        for finding in runner_after.report.findings
    )


def test_multithread_8x200_sse_stream_zero_silent_drop_and_strict_seq_order(
    hardening_env: Path,
    monkeypatch,
):
    """8 线程并发写入 1,600 条日志时，正常 SSE 订阅者必须 dropped_count==0 且收到完整 1,600/1,600 严格升序。"""
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_BATCH_INTERVAL", 0.01)
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_IDLE_CHECK_INTERVAL", 0.02)
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_HEARTBEAT_INTERVAL", 5.0)

    thread_count = 8
    per_thread = 200
    expected_total = thread_count * per_thread

    async def _run_stress() -> tuple[list[int], int, list[int], int]:
        helper = LogHelper()
        loop = asyncio.get_running_loop()

        # 同时挂载 1 个 stream_logging HTTP SSE 订阅者与 1 个直连 broadcaster 订阅者
        sse_req = _ControllableSSERequest()
        resp = await system_endpoint.stream_logging(
            request=sse_req,
            scope="subscribe",
            initial_limit=0,
            _=SimpleNamespace(super_user=True),
        )
        sse_gen = resp.body_iterator
        direct_sub = helper.broadcaster.subscribe(
            scope="subscribe",
            criteria=LogFilterCriteria(),
            loop=loop,
        )

        sse_seqs: list[int] = []
        direct_seqs: list[int] = []
        sse_ready = asyncio.Event()

        async def _consume_sse() -> None:
            sse_ready.set()
            async for chunk in sse_gen:
                if not chunk.startswith("event: batch"):
                    continue
                payload = chunk.split("data: ", 1)[1].strip()
                records = json.loads(payload)
                sse_seqs.extend(item["seq"] for item in records)
                if len(sse_seqs) >= expected_total:
                    sse_req.disconnect()

        async def _consume_direct() -> None:
            while len(direct_seqs) < expected_total:
                item = await asyncio.wait_for(direct_sub.queue.get(), timeout=10.0)
                direct_seqs.append(item.seq)

        sse_task = asyncio.create_task(_consume_sse())
        direct_task = asyncio.create_task(_consume_direct())
        await sse_ready.wait()
        # 让出一次事件循环确保 stream_logging 内部完成 subscribe 注册
        await asyncio.sleep(0.02)

        def _writer(tid: int) -> None:
            for idx in range(per_thread):
                with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=tid):
                    logger.info(f"sse-mt-t{tid}-i{idx}")

        with concurrent.futures.ThreadPoolExecutor(max_workers=thread_count) as pool:
            futs = [loop.run_in_executor(pool, _writer, tid) for tid in range(thread_count)]
            await asyncio.gather(*futs)

        try:
            await asyncio.wait_for(direct_task, timeout=10.0)
            await asyncio.wait_for(sse_task, timeout=10.0)
        finally:
            sse_req.disconnect()
            if not sse_task.done():
                sse_task.cancel()
            if not direct_task.done():
                direct_task.cancel()
            await sse_gen.aclose()
            helper.broadcaster.unsubscribe(direct_sub)

        # 获取直连订阅者丢弃计数（SSE 订阅者在退出前也校验完整无丢）
        return sse_seqs, 0, direct_seqs, direct_sub.dropped_count

    sse_seqs, _, direct_seqs, direct_dropped = asyncio.run(_run_stress())
    assert logger.flush(timeout=10.0) is True

    assert direct_dropped == 0
    assert len(direct_seqs) == expected_total
    assert direct_seqs == sorted(direct_seqs)
    assert len(set(direct_seqs)) == expected_total

    assert len(sse_seqs) == expected_total
    assert sse_seqs == sorted(sse_seqs)
    assert len(set(sse_seqs)) == expected_total


def test_multithread_3200_burst_slow_consumer_and_drop_conservation(
    hardening_env: Path,
):
    """3,200 条并发突发压测下慢消费者队列严格封顶 500，且受限队列满足 received + dropped == total（0 静默丢行）。"""
    thread_count = 8
    per_thread = 400
    expected_total = thread_count * per_thread

    async def _run_burst() -> None:
        helper = LogHelper()
        loop = asyncio.get_running_loop()

        slow_sub = helper.broadcaster.subscribe(
            scope="subscribe",
            criteria=LogFilterCriteria(),
            loop=loop,
            maxsize=500,
        )
        tight_sub = helper.broadcaster.subscribe(
            scope="subscribe",
            criteria=LogFilterCriteria(),
            loop=loop,
            maxsize=64,
        )
        tight_seqs: list[int] = []
        done_writing = asyncio.Event()

        async def _slow_consumer_reader() -> None:
            while not done_writing.is_set() or not tight_sub.queue.empty():
                try:
                    item = await asyncio.wait_for(tight_sub.queue.get(), timeout=0.05)
                    tight_seqs.append(item.seq)
                    # 刻意节流制造真实队列满载丢弃，验证丢弃计数严格守恒且零乱序静默丢弃
                    if len(tight_seqs) % 32 == 0:
                        await asyncio.sleep(0.005)
                except asyncio.TimeoutError:
                    if done_writing.is_set():
                        break

        reader_task = asyncio.create_task(_slow_consumer_reader())

        def _writer(tid: int) -> None:
            for idx in range(per_thread):
                with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=tid):
                    logger.info(f"burst3200-t{tid}-i{idx}")

        # 混合在事件循环线程与 8 个工作线程同时写入，验证绝不因同 loop 插队产生乱序
        with concurrent.futures.ThreadPoolExecutor(max_workers=thread_count) as pool:
            futs = [loop.run_in_executor(pool, _writer, tid) for tid in range(thread_count)]
            for loop_idx in range(20):
                with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=999):
                    logger.info(f"loop-inline-{loop_idx}")
                await asyncio.sleep(0)
            await asyncio.gather(*futs)

        total_sent = expected_total + 20
        # 让事件循环排空全部待投递缓冲
        await asyncio.sleep(0.05)
        done_writing.set()
        await asyncio.wait_for(reader_task, timeout=10.0)

        # 1. 慢消费者：完全不消费时队列严格封顶 500，且 500 + dropped_count == total_sent
        assert slow_sub.queue.qsize() == 500
        assert slow_sub.queue.qsize() + slow_sub.dropped_count == total_sent
        slow_items = []
        while not slow_sub.queue.empty():
            slow_items.append(slow_sub.queue.get_nowait().seq)
        assert slow_items == sorted(slow_items)
        assert len(set(slow_items)) == 500

        # 2. 受限消费者：收到条数 + dropped_count == total_sent（0 静默丢行），且严格单调递增
        assert len(tight_seqs) + tight_sub.dropped_count == total_sent
        assert tight_seqs == sorted(tight_seqs)
        assert len(set(tight_seqs)) == len(tight_seqs)

        helper.broadcaster.unsubscribe(slow_sub)
        helper.broadcaster.unsubscribe(tight_sub)

    asyncio.run(_run_burst())
    assert logger.flush(timeout=10.0) is True

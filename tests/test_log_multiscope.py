"""Phase 3 范围多板块日志系统：11 板块路由、RingBuffer、跨线程传播、脱敏、64KB 倒序分页与流式 API 测试。"""

import asyncio
import concurrent.futures
from datetime import datetime, timedelta
import io
import json
import os
from pathlib import Path
import threading
import time
from types import SimpleNamespace
import zipfile

from fastapi import FastAPI, HTTPException
from fastapi.testclient import TestClient
import pytest

from app import schemas
from app.api.endpoints import system as system_endpoint
from app.chain.subscribe import SubscribeChain, _iter_subscribes_with_log_context
from app.chain.workflow import WorkflowChain, WorkflowExecutor
from app.core.config import settings
from app.core.event import Event, EventManager
from app.core.security import create_access_token
from app.doctor import checks as doctor_checks
from app.doctor.runner import DoctorRunner
from app.factory import create_app
from app.helper import log as log_helper_module
from app.helper.log import (
    LogHelper,
    normalize_scope_identifier,
    parse_log_line,
)
from app.helper.thread import ThreadHelper
from app.log import (
    LogEntry,
    LoggerManager,
    NonBlockingFileHandler,
    SensitiveMaskFilter,
    _inspect_code_filename,
    get_log_context,
    log_context,
    log_settings,
    logger,
    register_record_sink,
)
from app.scheduler import Scheduler
from app.schemas.types import EventType, LogScope


class _DemoEventPlugin:
    """模拟顶层插件类，用于验证 EventManager 插件事件执行期自动绑定 plugin_id。"""

    name = "演示插件"

    def __init__(self, sink: dict):
        self._sink = sink

    def on_notice(self, _event: Event) -> None:
        """处理通知事件并记录当前日志上下文。"""
        self._sink["ctx"] = get_log_context()
        logger.info("plugin-event-handled")


class _FakeSSERequest:
    """模拟 FastAPI Request，支持 headers 与可控断连时机。"""

    def __init__(self, max_checks: int = 8, headers: dict[str, str] | None = None):
        self._checks = 0
        self._max_checks = max_checks
        self.headers = headers or {}
        self.cookies: dict[str, str] = {}

    async def is_disconnected(self) -> bool:
        """在指定次数检查后返回客户端已断开连接。"""
        self._checks += 1
        return self._checks > self._max_checks


@pytest.fixture(name="isolated_logging_env")
def fixture_isolated_logging_env(monkeypatch, tmp_path: Path) -> Path:
    """隔离日志根目录、独立写线程处理器与 LogHelper 单例内存状态，测试结束精确还原。"""
    config_dir = tmp_path / "config"
    log_dir = config_dir / "logs"
    log_dir.mkdir(parents=True, exist_ok=True)

    original_handler_instance = NonBlockingFileHandler._instance
    original_mgr_handler = LoggerManager._file_handler
    NonBlockingFileHandler._instance = None
    fresh_handler = NonBlockingFileHandler()

    monkeypatch.setattr(settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(log_settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(log_settings, "DEBUG", False)
    monkeypatch.setattr(log_settings, "LOG_LEVEL", "INFO")
    monkeypatch.setattr(log_settings, "LOG_TOTAL_MAX_SIZE_MB", 200)
    monkeypatch.setattr(LoggerManager, "_file_handler", fresh_handler)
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
        helper.reset()
        register_record_sink(helper.record)
        _inspect_code_filename.cache_clear()


def _exec_as_file(virtual_path: str, code: str, extra_globals: dict | None = None) -> dict:
    """以指定虚拟模块路径编译并执行代码，用于精确模拟 11 板块任意源文件的调用帧。"""
    namespace = {"logger": logger, "log_context": log_context, "LogScope": LogScope}
    if extra_globals:
        namespace.update(extra_globals)
    exec(compile(code, virtual_path, "exec"), namespace)
    return namespace


def test_mece_static_scope_mapping_covers_all_eleven_scopes():
    """11 个 MECE 板块枚举与静态路径映射必须完整覆盖且准确标记高频隔离区。"""
    assert [scope.value for scope in LogScope] == [
        "all",
        "subscribe",
        "search",
        "download",
        "transfer",
        "metadata",
        "mediaserver",
        "workflow",
        "notification",
        "plugin",
        "system",
    ]
    assert settings.LOG_TOTAL_MAX_SIZE_MB == 200

    cases = [
        ("/srv/app/chain/subscribe.py", "subscribe", None, False),
        ("/srv/app/db/subscribehistory_oper.py", "subscribe", None, False),
        ("/srv/app/api/endpoints/subscribe.py", "subscribe", None, False),
        ("/srv/app/chain/search.py", "search", None, False),
        ("/srv/app/modules/indexer/spider.py", "search", None, False),
        ("/srv/app/helper/cookiecloud.py", "search", None, False),
        ("/srv/app/helper/torrent.py", "search", None, True),
        ("/srv/app/chain/download.py", "download", None, False),
        ("/srv/app/modules/qbittorrent/qbittorrent.py", "download", None, False),
        ("/srv/app/helper/directory.py", "download", None, False),
        ("/srv/app/chain/transfer.py", "transfer", None, False),
        ("/srv/app/modules/filemanager/transfer.py", "transfer", None, False),
        ("/srv/app/monitor.py", "transfer", None, False),
        ("/srv/app/chain/media.py", "metadata", None, True),
        ("/srv/app/modules/themoviedb/tmdbapi.py", "metadata", None, True),
        ("/srv/app/core/meta/metavideo.py", "metadata", None, True),
        ("/srv/app/chain/mediaserver.py", "mediaserver", None, True),
        ("/srv/app/modules/emby/emby.py", "mediaserver", None, True),
        ("/srv/app/chain/workflow.py", "workflow", None, False),
        ("/srv/app/scheduler.py", "workflow", None, False),
        ("/srv/app/workflow/actions/base.py", "workflow", None, False),
        ("/srv/app/chain/notification.py", "notification", None, False),
        ("/srv/app/modules/telegram/telegram.py", "notification", None, False),
        ("/srv/app/command/commands.py", "notification", None, False),
        ("/srv/app/agent/runner.py", "notification", None, False),
        ("/srv/app/plugins/DemoPlugin/__init__.py", "plugin", "DemoPlugin", False),
        ("/srv/app/core/plugin.py", "plugin", None, False),
        ("/srv/app/helper/market.py", "plugin", None, False),
        ("/srv/app/main.py", "system", None, False),
        ("/srv/app/doctor/checks.py", "system", None, False),
        ("/srv/app/utils/http.py", "system", None, False),
    ]
    for path, expected_scope, expected_plugin, expected_isolated in cases:
        info = _inspect_code_filename(path)
        assert info[5] == expected_scope, f"{path} 应归属 {expected_scope}，实际为 {info[5]}"
        assert info[1] == expected_plugin, f"{path} 插件解析不符"
        assert info[6] is expected_isolated, f"{path} 高频隔离标记不符"


def test_routing_priority_isolation_mirroring_and_debug_filtering(
    isolated_logging_env: Path,
    monkeypatch,
):
    """验证高频隔离区、WARNING+ 父业务镜像、ERROR 系统镜像、插件隔离与 DEBUG 过滤策略。"""
    monkeypatch.setattr(log_settings, "LOG_LEVEL", "DEBUG")

    tmdb_ns = _exec_as_file(
        "/srv/app/modules/themoviedb/tmdbapi.py",
        "def emit_all():\n"
        "    logger.debug('tmdb-debug-hit')\n"
        "    logger.info('tmdb-info-hit')\n"
        "    logger.warning('tmdb-warn-hit')\n"
        "    logger.error('tmdb-err-hit')\n",
    )
    plugin_ns = _exec_as_file(
        "/srv/app/plugins/AlphaPlugin/__init__.py",
        "def emit_plugin():\n"
        "    logger.error('plugin-only-error')\n",
    )

    with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=42, trace_id="a1b2c3d4"):
        tmdb_ns["emit_all"]()
        # 显式 scope 覆盖应具有最高优先级
        logger.info("explicit-download-override", scope=LogScope.DOWNLOAD)

    plugin_ns["emit_plugin"]()
    assert logger.flush(timeout=5.0) is True

    # 1. 高频隔离区 DEBUG/INFO 仅进入 scopes/metadata.log，并保留 sub=42 与 trace=a1b2c3d4
    meta_text = (isolated_logging_env / "scopes" / "metadata.log").read_text(encoding="utf-8")
    assert "[metadata|sub=42|trace=a1b2c3d4] tmdbapi.py - tmdb-debug-hit" in meta_text
    assert "[metadata|sub=42|trace=a1b2c3d4] tmdbapi.py - tmdb-info-hit" in meta_text
    assert "[metadata|sub=42|trace=a1b2c3d4] tmdbapi.py - tmdb-warn-hit" in meta_text
    assert "[metadata|sub=42|trace=a1b2c3d4] tmdbapi.py - tmdb-err-hit" in meta_text

    # 2. 父业务 scopes/subscribe.log 仅镜像 WARNING+，不被高频 DEBUG/INFO 刷屏
    sub_text = (isolated_logging_env / "scopes" / "subscribe.log").read_text(encoding="utf-8")
    assert "tmdb-debug-hit" not in sub_text
    assert "tmdb-info-hit" not in sub_text
    assert "tmdb-warn-hit" in sub_text
    assert "tmdb-err-hit" in sub_text

    # 3. scopes/system.log 仅镜像全系统非插件 ERROR/CRITICAL
    sys_text = (isolated_logging_env / "scopes" / "system.log").read_text(encoding="utf-8")
    assert "tmdb-err-hit" in sys_text
    assert "tmdb-warn-hit" not in sys_text
    assert "plugin-only-error" not in sys_text

    # 4. moviepilot.log 仅汇总非插件 INFO+，不写 DEBUG 也不混入插件日志
    all_text = (isolated_logging_env / "moviepilot.log").read_text(encoding="utf-8")
    assert "tmdb-debug-hit" not in all_text
    assert "tmdb-info-hit" in all_text
    assert "explicit-download-override" in all_text
    assert "plugin-only-error" not in all_text

    # 5. 显式 scope 覆盖写入 download.log
    dl_text = (isolated_logging_env / "scopes" / "download.log").read_text(encoding="utf-8")
    assert "[download|sub=42|trace=a1b2c3d4]" in dl_text
    assert "explicit-download-override" in dl_text

    # 6. 插件日志同步写入 plugins/AlphaPlugin.log 与 scopes/plugin.log
    p_file = (isolated_logging_env / "plugins" / "AlphaPlugin.log").read_text(encoding="utf-8")
    p_scope = (isolated_logging_env / "scopes" / "plugin.log").read_text(encoding="utf-8")
    assert "[plugin|plugin=AlphaPlugin] AlphaPlugin - plugin-only-error" in p_file
    assert "[plugin|plugin=AlphaPlugin] AlphaPlugin - plugin-only-error" in p_scope


def test_sensitive_mask_filter_masks_secrets_in_disk_and_ringbuffer(
    isolated_logging_env: Path,
):
    """脱敏过滤器必须拦截 token/cookie/passkey/authorization/JWT/PAT，且不误伤 trace 标签。"""
    secret_payload = (
        "req Authorization: Bearer secret_jwt_val "
        "Cookie: sid=abc123; uid=999\n"
        "url https://site.test/rss?passkey=my_passkey_987&apikey=key_654321&token=tok_xyz "
        "pat ghp_1234567890abcdefghij123456 "
        "jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcDEF1234567890 "
        "bot https://api.telegram.org/bot123456789:AABBCCDDEEFFGGHHIIJJKKLLMM/sendMessage"
    )
    with log_context(scope=LogScope.SEARCH, trace_id="deadbeef"):
        logger.info(secret_payload)
    assert logger.flush(timeout=5.0) is True

    disk_text = (isolated_logging_env / "scopes" / "search.log").read_text(encoding="utf-8")
    for leaked in (
        "secret_jwt_val",
        "sid=abc123",
        "my_passkey_987",
        "key_654321",
        "tok_xyz",
        "ghp_1234567890abcdefghij123456",
        "eyJhbGciOiJIUzI1NiJ9",
        "AABBCCDDEEFFGGHHIIJJKKLLMM",
    ):
        assert leaked not in disk_text
    assert "<REDACTED>" in disk_text
    assert "[search|trace=deadbeef]" in disk_text

    # 内存 RingBuffer 中同样不得存在明文凭据
    queried = LogHelper().query(scope="search")
    assert len(queried.items) == 1
    assert "my_passkey_987" not in queried.items[0].message
    assert "my_passkey_987" not in queried.items[0].raw
    assert queried.items[0].trace_id == "deadbeef"
    assert SensitiveMaskFilter.mask_text("普通日志消息无凭据") == "普通日志消息无凭据"


def test_cross_thread_and_business_entrypoint_context_propagation(
    isolated_logging_env: Path,
    monkeypatch,
):
    """验证 ThreadHelper、Workflow、Scheduler、EventManager、Subscribe 与 HTTP 中间件上下文传播。"""
    # 1. ThreadHelper.submit 跨线程传播 ContextVar
    thread_helper = ThreadHelper()
    captured_ctx = {}

    def _worker_task():
        ctx = get_log_context()
        captured_ctx["ctx"] = ctx
        logger.info("from-thread-helper")

    with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=88, trace_id="tr112233"):
        thread_helper.submit(_worker_task).result(timeout=5.0)
    assert captured_ctx["ctx"].scope == "subscribe"
    assert captured_ctx["ctx"].subscribe_id == 88
    assert captured_ctx["ctx"].trace_id == "tr112233"

    sub_items = LogHelper().query(scope="subscribe", trace_id="tr112233").items
    assert any("from-thread-helper" in item.message and item.subscribe_id == 88 for item in sub_items)

    # 2. WorkflowExecutor 节点在独立子线程中继承 workflow_id 与 trace_id
    observed_wf_ctx = {}

    class _FakeWFManager:
        def execute(self, workflow_id, action, **_kw):
            observed_wf_ctx["ctx"] = get_log_context()
            logger.info("wf-action-log")
            return schemas.ActionResult(success=True, message="ok", context=schemas.ActionContext())

    fake_workflow = SimpleNamespace(
        id=77,
        name="测试工作流",
        actions=[{"id": "a1", "type": "Dummy", "name": "动作1", "data": {}}],
        flows=[{"id": "f1", "source": "a1", "target": ""}],
        context=None,
        current_action="",
        execution_config={},
        execution_state={},
    )
    fake_wf_oper = SimpleNamespace(
        reset=lambda _wid: None,
        get=lambda _wid: fake_workflow,
        start=lambda _wid: None,
        step=lambda *_a, **_kw: None,
        fail=lambda *_a, **_kw: None,
        success=lambda *_a, **_kw: None,
    )
    monkeypatch.setattr("app.chain.workflow.WorkflowOper", lambda: fake_wf_oper)
    monkeypatch.setattr("app.chain.workflow.WorkFlowManager", _FakeWFManager)

    ok, err = WorkflowChain.process(workflow_id=77, from_begin=False)
    assert ok is True and err == ""
    assert observed_wf_ctx["ctx"].scope == "workflow"
    assert observed_wf_ctx["ctx"].workflow_id == 77
    assert observed_wf_ctx["ctx"].trace_id is not None

    wf_items = LogHelper().query(scope="workflow", workflow_id=77).items
    assert any("wf-action-log" in item.message and item.workflow_id == 77 for item in wf_items)

    # 3. Scheduler.start 按 job_id 绑定 scope / job_id / trace_id（含插件任务）
    sched = object.__new__(Scheduler)
    sched._lock = threading.RLock()
    sched._jobs = {}
    sched._scheduler = None
    recorded_job_ctxs = {}

    def _fake_transfer_job():
        recorded_job_ctxs["transfer"] = get_log_context()
        logger.info("scheduler-transfer-run")

    def _fake_plugin_job():
        recorded_job_ctxs["plugin"] = get_log_context()
        logger.info("scheduler-plugin-run")

    sched._jobs["transfer"] = {"name": "下载文件整理", "func": _fake_transfer_job, "running": False}
    sched._jobs["DemoPlug_sync"] = {
        "name": "插件同步",
        "func": _fake_plugin_job,
        "pid": "DemoPlug",
        "running": False,
    }
    monkeypatch.setattr("app.scheduler.SchedulerHistory.record", lambda **_kw: None)
    monkeypatch.setattr(
        "app.scheduler.ProgressHelper",
        lambda _k: SimpleNamespace(start=lambda: None, update=lambda **_kw: None, get=lambda: {}, end=lambda **_kw: None),
    )

    sched.start("transfer")
    sched.start("DemoPlug_sync")
    assert recorded_job_ctxs["transfer"].scope == "transfer"
    assert recorded_job_ctxs["transfer"].job_id == "transfer"
    assert recorded_job_ctxs["transfer"].trace_id is not None
    assert recorded_job_ctxs["plugin"].plugin_id == "DemoPlug"
    assert recorded_job_ctxs["plugin"].job_id == "DemoPlug_sync"

    # 4. EventManager 插件 handler 执行期自动绑定 plugin_id 并透传广播 trace_id
    em = EventManager()
    plugin_evt_ctx = {}
    plugin_inst = _DemoEventPlugin(plugin_evt_ctx)
    fake_pm = SimpleNamespace(
        get_plugin_ids=lambda: ["_DemoEventPlugin"],
        running_plugins={"_DemoEventPlugin": plugin_inst},
    )
    fake_mm = SimpleNamespace(get_module_ids=lambda: [])
    monkeypatch.setattr("app.core.plugin.PluginManager", lambda: fake_pm)
    monkeypatch.setattr("app.core.module.ModuleManager", lambda: fake_mm)

    with log_context(scope=LogScope.TRANSFER, trace_id="evt99887"):
        evt = Event(EventType.NoticeMessage, {"hello": "world"})
    assert evt._trace_id == "evt99887"
    with log_context(trace_id=evt._trace_id):
        em._EventManager__invoke_handler_by_type_sync(plugin_inst.on_notice, evt)
    assert plugin_evt_ctx["ctx"].plugin_id == "_DemoEventPlugin"
    assert plugin_evt_ctx["ctx"].trace_id == "evt99887"

    # 5. SubscribeChain 单条订阅迭代上下文绑定及提前 break 精确还原
    sub_list = [SimpleNamespace(id=101), SimpleNamespace(id=202)]
    seen_sub_ids = []
    for _, sub in _iter_subscribes_with_log_context(sub_list):
        ctx = get_log_context()
        seen_sub_ids.append((ctx.scope, ctx.subscribe_id, bool(ctx.trace_id)))
        if sub.id == 101:
            break
    assert seen_sub_ids == [("subscribe", 101, True)]
    assert get_log_context().subscribe_id is None

    # 6. FastAPI 中间件透传 X-Request-ID 与自动生成 8 位 hex trace_id
    test_app: FastAPI = create_app()
    captured_req_traces: list[str | None] = []

    @test_app.get("/_test/trace")
    async def _trace_probe():
        captured_req_traces.append(get_log_context().trace_id)
        return {"trace_id": get_log_context().trace_id}

    client = TestClient(test_app)
    resp_custom = client.get("/_test/trace", headers={"X-Request-ID": "req-abc-123"})
    assert resp_custom.status_code == 200
    assert resp_custom.headers["X-Request-ID"] == "req-abc-123"
    assert resp_custom.json()["trace_id"] == "req-abc-123"

    resp_auto = client.get("/_test/trace")
    assert resp_auto.status_code == 200
    auto_id = resp_auto.headers["X-Request-ID"]
    assert len(auto_id) == 8
    assert resp_auto.json()["trace_id"] == auto_id
    # 请求结束后上下文应恢复干净
    assert get_log_context().trace_id is None


def test_disk_64kb_reverse_pagination_across_rotations_and_legacy_format(
    isolated_logging_env: Path,
    monkeypatch,
):
    """验证 64KB 倒序跨 .log/.log.1/.log.2 游标分页、新旧格式兼容、多行堆栈合并与内存无缝衔接。"""
    # 使用小分块（128B）强制跨多字节中文、跨行与跨轮转文件边界
    monkeypatch.setattr(log_helper_module, "LOG_DISK_CHUNK_SIZE", 128)

    scopes_dir = isolated_logging_env / "scopes"
    scopes_dir.mkdir(parents=True, exist_ok=True)
    base_ts = datetime(2026, 12, 4, 10, 0, 0)

    def _fmt(idx: int, level: str = "INFO", legacy: bool = False, extra: str = "") -> str:
        ts = (base_ts + timedelta(seconds=idx)).strftime("%Y-%m-%d %H:%M:%S,000")
        if legacy:
            return f"【{level}】{ts} - subscribe.py - 旧格式消息-{idx:03d} 中文测试{extra}\n"
        return f"【{level}】{ts} - [subscribe|sub=9|trace=tr001] subscribe.py - 新格式消息-{idx:03d} 中文测试{extra}\n"

    # .log.2（最旧）：0..4（含老格式行）
    (scopes_dir / "subscribe.log.2").write_text(
        "".join(_fmt(i, legacy=(i % 2 == 0)) for i in range(0, 5)),
        encoding="utf-8",
    )
    # .log.1（次旧）：5..9（第 7 条带多行 Traceback）
    log1_lines = []
    for i in range(5, 10):
        if i == 7:
            log1_lines.append(
                _fmt(i, level="ERROR")
                + "Traceback (most recent call last):\n"
                + "  File \"app/chain/subscribe.py\", line 10, in search\n"
                + "RuntimeError: test-boom\n"
            )
        else:
            log1_lines.append(_fmt(i))
    (scopes_dir / "subscribe.log.1").write_text("".join(log1_lines), encoding="utf-8")
    # .log（当前活跃）：10..14
    (scopes_dir / "subscribe.log").write_text(
        "".join(_fmt(i) for i in range(10, 15)),
        encoding="utf-8",
    )

    helper = LogHelper()
    # 全量逐页向上翻页（每页 4 条），校验无重复、无遗漏、时间严格正序
    collected_messages: list[str] = []
    cursor = None
    pages = 0
    while True:
        res = helper.query(scope="subscribe", before_cursor=cursor, limit=4)
        pages += 1
        assert pages <= 10
        assert res.items == sorted(res.items, key=lambda it: it.epoch_ms)
        collected_messages = [item.message for item in res.items] + collected_messages
        if not res.has_more:
            assert res.next_cursor is None
            break
        assert res.next_cursor is not None
        cursor = res.next_cursor

    assert len(collected_messages) == 15
    for idx in range(15):
        assert f"-{idx:03d}" in collected_messages[idx]
    # 校验多行异常堆栈完整合并到了第 7 条记录而非拆散
    assert "RuntimeError: test-boom" in collected_messages[7]

    # 校验多级别逗号过滤、trace_id 过滤、时间窗 since/until 过滤与旧格式解析
    err_only = helper.query(scope="subscribe", level="ERROR,CRITICAL")
    assert len(err_only.items) == 1
    assert err_only.items[0].level == "ERROR"
    assert err_only.items[0].subscribe_id == 9
    assert err_only.items[0].trace_id == "tr001"

    legacy_parsed = parse_log_line(
        "【WARNING】2026-12-04 10:00:00 - [外部提示] 普通文本",
        default_scope="system",
    )
    assert legacy_parsed is not None
    assert legacy_parsed.scope == "system"
    assert legacy_parsed.message == "[外部提示] 普通文本"


def test_disk_quota_guardrail_removes_oldest_rotated_and_preserves_active_logs(
    isolated_logging_env: Path,
):
    """磁盘总配额超限时只按最旧时间清理归档轮转文件（.log.N），绝不删除活跃 .log 文件。"""
    scopes_dir = isolated_logging_env / "scopes"
    scopes_dir.mkdir(parents=True, exist_ok=True)

    active_main = isolated_logging_env / "moviepilot.log"
    active_sub = scopes_dir / "subscribe.log"
    old_rot_1 = scopes_dir / "metadata.log.3"
    old_rot_2 = scopes_dir / "metadata.log.2"
    newer_rot = scopes_dir / "subscribe.log.1"

    # 构造总大小 2.5MB，配额设为 1MB
    chunk_500k = b"A" * (500 * 1024)
    active_main.write_bytes(chunk_500k)
    active_sub.write_bytes(chunk_500k)
    old_rot_1.write_bytes(chunk_500k)
    old_rot_2.write_bytes(chunk_500k)
    newer_rot.write_bytes(chunk_500k)

    now = time.time()
    os.utime(old_rot_1, (now - 300, now - 300))
    os.utime(old_rot_2, (now - 200, now - 200))
    os.utime(newer_rot, (now - 100, now - 100))

    removed = LogHelper().enforce_disk_quota(quota_mb=1)
    assert removed == 3
    assert not old_rot_1.exists()
    assert not old_rot_2.exists()
    assert not newer_rot.exists()
    # 活跃 .log 文件必须 100% 完好保留
    assert active_main.exists()
    assert active_sub.exists()


def test_logging_scopes_query_stream_download_endpoints_and_auth(
    isolated_logging_env: Path,
    monkeypatch,
):
    """全面验证 /scopes、/query、/stream 批量 SSE 与断点续传、/download 流式 zip 与鉴权。"""
    # 写入若干日志覆盖多板块与插件
    with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=55, trace_id="abcd1234"):
        logger.info("sub-init-1")
        logger.warning("sub-warn-2")
        logger.error("sub-err-3")
    plugin_ns = _exec_as_file(
        "/srv/app/plugins/BetaPlugin/__init__.py",
        "def run():\n    logger.info('beta-plugin-msg')\n",
    )
    plugin_ns["run"]()
    assert logger.flush(timeout=5.0) is True

    # 1. GET /logging/scopes 契约核对
    scopes_resp = asyncio.run(
        system_endpoint.get_logging_scopes(_=SimpleNamespace(super_user=True))
    )
    assert len(scopes_resp.scopes) == 11
    scope_map = {s.id: s for s in scopes_resp.scopes}
    assert scope_map["subscribe"].name == "订阅与追更"
    assert scope_map["subscribe"].category == "business"
    assert scope_map["subscribe"].warn_count_1h == 1
    assert scope_map["subscribe"].error_count_1h == 1
    assert scope_map["system"].error_count_1h == 1
    assert scope_map["all"].latest_seq > 0
    assert any(p.id == "plugin:BetaPlugin" and p.plugin_id == "BetaPlugin" for p in scopes_resp.plugins)
    assert scopes_resp.total_size > 0
    assert scopes_resp.total_quota_mb == 200

    # 2. GET /logging/query 契约核对与非法 scope 防卫
    query_resp = asyncio.run(
        system_endpoint.query_logging(
            scope="subscribe",
            subscribe_id=55,
            trace_id="abcd1234",
            limit=50,
            _=SimpleNamespace(super_user=True),
        )
    )
    assert query_resp.scope == "subscribe"
    assert [it.message for it in query_resp.items] == [
        "sub-init-1",
        "sub-warn-2",
        "sub-err-3",
    ]
    assert query_resp.latest_seq >= query_resp.items[-1].seq

    with pytest.raises(HTTPException) as bad_scope_exc:
        asyncio.run(
            system_endpoint.query_logging(
                scope="../etc/passwd",
                _=SimpleNamespace(super_user=True),
            )
        )
    assert bad_scope_exc.value.status_code == 400

    # 3. GET /logging/stream 事件驱动批量推流、Last-Event-ID 断点续传与心跳保活
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_BATCH_INTERVAL", 0.03)
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_IDLE_CHECK_INTERVAL", 0.03)
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_HEARTBEAT_INTERVAL", 0.05)

    first_seq = query_resp.items[0].seq

    async def _verify_stream():
        # 使用 Last-Event-ID 续传：只补发 seq > first_seq 的 2 条，随后实时推送 2 条合并为 batch
        req = _FakeSSERequest(max_checks=6, headers={"last-event-id": str(first_seq)})
        resp = await system_endpoint.stream_logging(
            request=req,
            scope="subscribe",
            last_event_id=str(first_seq),
            _=SimpleNamespace(super_user=True),
        )
        gen = resp.body_iterator

        # 帧 1：增量补发
        frame1 = await gen.__anext__()
        assert frame1.startswith("event: batch\nid: ")
        data1 = json.loads(frame1.split("data: ", 1)[1].strip())
        assert [item["message"] for item in data1] == ["sub-warn-2", "sub-err-3"]

        # 实时突发写入 2 条 -> 在 30ms 窗口内自动合并为单帧 event: batch
        with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=55, trace_id="abcd1234"):
            logger.info("live-burst-1")
            logger.info("live-burst-2")

        frame2 = await gen.__anext__()
        assert frame2.startswith("event: batch\nid: ")
        data2 = json.loads(frame2.split("data: ", 1)[1].strip())
        assert [item["message"] for item in data2] == ["live-burst-1", "live-burst-2"]

        # 空闲后输出心跳并断开，订阅者自动清理
        tail_frames = [chunk async for chunk in gen]
        assert ": keepalive\n\n" in tail_frames
        assert LogHelper().broadcaster.subscriber_count == 0

    asyncio.run(_verify_stream())

    # 4. GET /logging/download/{name} 支持 all / scope:<id> / plugin:<id> 与路径穿越防卫
    async def _read_zip_names(target: str) -> list[str]:
        resp = await system_endpoint.download_logging(
            name=target,
            _=SimpleNamespace(super_user=True),
        )
        raw = b"".join([chunk async for chunk in resp.body_iterator])
        with zipfile.ZipFile(io.BytesIO(raw)) as archive:
            return archive.namelist()

    all_zip_names = asyncio.run(_read_zip_names("all"))
    assert any(n.endswith("/moviepilot.log") for n in all_zip_names)
    assert any(n.endswith("/scopes/subscribe.log") for n in all_zip_names)

    scope_zip_names = asyncio.run(_read_zip_names("scope:subscribe"))
    assert len(scope_zip_names) == 1 and scope_zip_names[0].endswith("/subscribe.log")

    plugin_zip_names = asyncio.run(_read_zip_names("plugin:BetaPlugin"))
    assert len(plugin_zip_names) == 1 and plugin_zip_names[0].endswith("/BetaPlugin.log")

    for bad_target in ("../moviepilot", "scope:../etc", "plugin:a/b", "scope:unknown"):
        with pytest.raises(HTTPException) as dl_exc:
            asyncio.run(
                system_endpoint.download_logging(
                    name=bad_target,
                    _=SimpleNamespace(super_user=True),
                )
            )
        assert dl_exc.value.status_code == 404

    # 5. 鉴权校验：支持 ?token= (API_TOKEN / resource JWT / admin JWT)，拒绝普通用户
    monkeypatch.setattr(settings, "API_TOKEN", "test_api_token_1234567890")
    from app.db.models.user import User as UserModel

    fake_users = {
        1: SimpleNamespace(
            id=1,
            name=settings.SUPERUSER,
            is_active=True,
            is_superuser=True,
            hashed_password="",
        ),
        2: SimpleNamespace(
            id=2,
            name="guest",
            is_active=True,
            is_superuser=False,
            hashed_password="",
        ),
    }
    monkeypatch.setattr(
        UserModel,
        "get_by_id",
        classmethod(lambda cls, db, user_id: fake_users.get(user_id)),
    )
    dummy_req = SimpleNamespace(cookies={}, headers={})

    payload_api = system_endpoint._resolve_log_token_payload(
        dummy_req, token="test_api_token_1234567890"
    )
    assert payload_api.super_user is True

    admin_res_token = create_access_token(
        userid=1, username=settings.SUPERUSER, super_user=True, purpose="resource"
    )
    payload_res = system_endpoint._resolve_log_token_payload(
        dummy_req, token=admin_res_token
    )
    assert payload_res.super_user is True

    normal_auth_token = create_access_token(
        userid=2, username="guest", super_user=False, purpose="authentication"
    )
    payload_guest = system_endpoint._resolve_log_token_payload(
        dummy_req, token=normal_auth_token
    )
    with pytest.raises(HTTPException) as perm_exc:
        system_endpoint._verify_log_resource_superuser(payload_guest)
    assert perm_exc.value.status_code == 403

    # 确认 4 个新/升级路由均绑定了 _verify_log_resource_superuser
    routes = {route.path: route for route in system_endpoint.router.routes}
    for path in (
        "/logging",
        "/logging/scopes",
        "/logging/query",
        "/logging/stream",
        "/logging/download/{name}",
    ):
        deps = {dep.call for dep in routes[path].dependant.dependencies}
        assert system_endpoint._verify_log_resource_superuser in deps


def test_doctor_compat_with_scoped_format_and_system_scope_priority(
    isolated_logging_env: Path,
):
    """Doctor 必须兼容新落盘格式 [scope|...]、优先扫描 scopes/system.log 并正确区分核心与插件异常。"""
    now_ts = datetime.now().strftime("%Y-%m-%d %H:%M:%S,123")
    scopes_dir = isolated_logging_env / "scopes"
    scopes_dir.mkdir(parents=True, exist_ok=True)

    # 核心异常同时存在于 scopes/system.log 与 moviepilot.log，应优先命中 system.log 并自动去重
    (scopes_dir / "system.log").write_text(
        f"【ERROR】{now_ts} - [search|trace=a1b2c3d4] rss.py - 解析 RSS 失败 token=secret_abc\n",
        encoding="utf-8",
    )
    (isolated_logging_env / "moviepilot.log").write_text(
        f"【ERROR】{now_ts} - [search|trace=a1b2c3d4] rss.py - 解析 RSS 失败 token=secret_abc\n"
        f"【ERROR】{now_ts} - [plugin] plugin.py - 加载插件 Demo 出错：boom\n",
        encoding="utf-8",
    )

    runner = DoctorRunner()
    doctor_checks._check_logs(runner)

    core_finding = runner.report.find("logs.system.recent_errors")
    plugin_finding = runner.report.find("logs.moviepilot.recent_errors")
    assert core_finding is not None
    assert core_finding.affects_report_status is True
    assert core_finding.context["unique_matches"] == 1
    assert "secret_abc" not in core_finding.detail
    assert "<REDACTED>" in core_finding.detail

    assert plugin_finding is not None
    assert plugin_finding.affects_report_status is False
    assert plugin_finding.context["component"] == "plugin"


def test_normalize_scope_identifier_validation():
    """板块标识规范化必须接受合法板块及插件板块，拒绝路径穿越与未知板块。"""
    assert normalize_scope_identifier("all") == ("all", None)
    assert normalize_scope_identifier("SUBSCRIBE") == ("subscribe", None)
    assert normalize_scope_identifier("plugin:Demo_Plug-1") == (
        "plugin:Demo_Plug-1",
        "Demo_Plug-1",
    )
    for bad in ("unknown", "plugin:", "plugin:../etc", "scopes/subscribe"):
        with pytest.raises(ValueError):
            normalize_scope_identifier(bad)


def test_multiscope_single_entry_batch_and_16_threads_10000_mixed_logs_zero_drop(
    isolated_logging_env: Path,
    monkeypatch,
):
    """多板块落盘合并为单批目标 LogEntry + 16384 队列，16 线程 × 10,000 条混合日志压测 0 溢出 0 丢行。"""
    assert log_settings.ASYNC_FILE_QUEUE_SIZE == 16384
    monkeypatch.setattr(log_settings, "LOG_LEVEL", "DEBUG")

    handler = LoggerManager._file_handler
    assert handler._write_queue.maxsize == 16384

    # 1. 验证单条多目标日志（moviepilot.log + scopes/subscribe.log + scopes/system.log）仅入队列 1 次
    enqueued_entries: list[LogEntry] = []
    orig_write_nb = handler._write_non_blocking

    def _spy_write_nb(entry: LogEntry) -> bool:
        enqueued_entries.append(entry)
        return orig_write_nb(entry)

    monkeypatch.setattr(handler, "_write_non_blocking", _spy_write_nb)
    with log_context(scope=LogScope.SUBSCRIBE, subscribe_id=101, trace_id="bat00001"):
        logger.error("single-entry-multi-target-check")
    assert len(enqueued_entries) == 1
    target_paths = {item[0] for item in enqueued_entries[0].get_targets()}
    assert target_paths == {
        isolated_logging_env / "moviepilot.log",
        isolated_logging_env / "scopes" / "subscribe.log",
        isolated_logging_env / "scopes" / "system.log",
    }
    assert logger.flush(timeout=5.0) is True
    monkeypatch.setattr(handler, "_write_non_blocking", orig_write_nb)

    # 重置隔离环境准备 16 线程 × 10,000 条混合压测
    helper = LogHelper()
    helper.reset()
    handler._dropped_overflow_count = 0
    handler._dropped_debug_count = 0
    for log_file in list(isolated_logging_env.rglob("*.log*")):
        log_file.write_text("", encoding="utf-8")

    # 16 线程 × 625 条 = 10,000 条混合日志（含多板块 INFO/WARNING/ERROR/DEBUG 与插件日志）
    thread_count = 16
    per_thread = 625
    total_logs = thread_count * per_thread
    scopes_cycle = (
        LogScope.SUBSCRIBE,
        LogScope.SEARCH,
        LogScope.DOWNLOAD,
        LogScope.TRANSFER,
        LogScope.WORKFLOW,
    )
    plugin_ns = _exec_as_file(
        "/srv/app/plugins/BurstPlugin/__init__.py",
        "def emit(msg):\n    logger.info(msg)\n",
    )

    expected_lock = threading.Lock()
    expected = {"moviepilot": 0, "error_mirror": 0, "plugin": 0}

    def _worker(tid: int) -> None:
        local_mp = 0
        local_err = 0
        local_plug = 0
        for idx in range(per_thread):
            seq_tag = f"t{tid:02d}-i{idx:04d}"
            mod = idx % 20
            if mod == 0:
                plugin_ns["emit"](f"plugin-burst-{seq_tag}")
                local_plug += 1
            elif mod == 1:
                with log_context(scope=scopes_cycle[tid % len(scopes_cycle)], trace_id=f"e{tid:02d}"):
                    logger.error(f"err-burst-{seq_tag}")
                local_mp += 1
                local_err += 1
            elif mod in (2, 3):
                with log_context(scope=scopes_cycle[(tid + idx) % len(scopes_cycle)]):
                    logger.debug(f"dbg-burst-{seq_tag}")
            elif mod == 4:
                with log_context(scope=scopes_cycle[(tid + idx) % len(scopes_cycle)]):
                    logger.warning(f"warn-burst-{seq_tag}")
                local_mp += 1
            else:
                with log_context(scope=scopes_cycle[(tid + idx) % len(scopes_cycle)]):
                    logger.info(f"info-burst-{seq_tag}")
                local_mp += 1
        with expected_lock:
            expected["moviepilot"] += local_mp
            expected["error_mirror"] += local_err
            expected["plugin"] += local_plug

    with concurrent.futures.ThreadPoolExecutor(max_workers=thread_count) as pool:
        futures = [pool.submit(_worker, tid) for tid in range(thread_count)]
        for fut in futures:
            fut.result(timeout=30.0)

    assert logger.flush(timeout=15.0) is True
    assert handler._dropped_overflow_count == 0

    def _count_lines(pattern_dir: Path, base_name: str) -> int:
        count = 0
        for fp in sorted(pattern_dir.glob(f"{base_name}*")):
            if fp.is_file():
                count += len(fp.read_text(encoding="utf-8").splitlines())
        return count

    mp_lines = _count_lines(isolated_logging_env, "moviepilot.log")
    sys_lines = _count_lines(isolated_logging_env / "scopes", "system.log")
    plugin_lines = _count_lines(isolated_logging_env / "plugins", "BurstPlugin.log")

    assert mp_lines == expected["moviepilot"]
    assert sys_lines == expected["error_mirror"]
    assert plugin_lines == expected["plugin"]
    assert helper._seq == total_logs


def test_high_priority_error_and_critical_brief_wait_when_queue_full(monkeypatch, tmp_path: Path):
    """队列满载时 ERROR/CRITICAL 允许短暂等待写线程消费避免静默丢弃，超时后安全退出不死锁。"""
    original_instance = NonBlockingFileHandler._instance
    NonBlockingFileHandler._instance = None
    monkeypatch.setattr(log_settings, "ASYNC_FILE_QUEUE_SIZE", 4)

    pause_writer = threading.Event()
    writer_blocked = threading.Event()
    orig_batch_writer = NonBlockingFileHandler._batch_writer

    def _paused_writer(self_h):
        writer_blocked.set()
        pause_writer.wait(timeout=5.0)
        orig_batch_writer(self_h)

    monkeypatch.setattr(NonBlockingFileHandler, "_batch_writer", _paused_writer)
    handler = NonBlockingFileHandler()
    log_file = tmp_path / "high_prio.log"

    try:
        assert writer_blocked.wait(timeout=2.0)
        for idx in range(4):
            assert handler._write_non_blocking(LogEntry("INFO", f"fill-{idx}", log_file)) is True

        # 1. 队满且写线程持续阻塞时：INFO 立即非阻塞丢弃，ERROR 在 ~0.1s 超时后返回 False 不死锁
        assert handler._write_non_blocking(LogEntry("INFO", "drop-info", log_file)) is False
        t0 = time.monotonic()
        assert handler._write_non_blocking(LogEntry("ERROR", "timeout-err", log_file)) is False
        elapsed = time.monotonic() - t0
        assert 0.05 <= elapsed < 0.8
        assert handler._dropped_overflow_count == 2

        # 2. 队满但写线程在 30ms 后恢复消费：ERROR/CRITICAL 经短暂等待成功入队并完整落盘
        releaser = threading.Timer(0.03, pause_writer.set)
        releaser.start()
        try:
            assert handler._write_non_blocking(LogEntry("ERROR", "kept-error-after-wait", log_file)) is True
            assert handler._write_non_blocking(LogEntry("CRITICAL", "kept-critical-after-wait", log_file)) is True
        finally:
            releaser.cancel()
            pause_writer.set()

        assert handler.flush(timeout=5.0) is True
        content = log_file.read_text(encoding="utf-8")
        assert "kept-error-after-wait" in content
        assert "kept-critical-after-wait" in content
        assert "drop-info" not in content
    finally:
        pause_writer.set()
        handler.shutdown()
        NonBlockingFileHandler._instance = original_instance


def test_sse_after_seq_replay_covers_600_gap_and_full_2000_ringbuffer(
    isolated_logging_env: Path,
):
    """SSE after_seq 续传在默认 initial_limit=100 下应无损补发 600 条乃至完整 2,000 条内存缺口。"""
    helper = LogHelper()
    base_ts = datetime(2026, 12, 4, 12, 0, 0)
    for idx in range(1, 1001):
        helper.record(
            timestamp=base_ts + timedelta(milliseconds=idx),
            level="INFO",
            scope="subscribe",
            scope_tag="subscribe",
            source="subscribe.py",
            message=f"gap-msg-{idx}",
            target_scopes=["subscribe", "all"],
        )

    # 在 seq=400 断连、产生 600 条新日志后以默认 initial_limit=100 续传，不得截断 401..500
    replayed_600 = helper.get_stream_initial_records(
        scope="subscribe",
        after_seq=400,
        initial_limit=100,
    )
    assert len(replayed_600) == 600
    assert [item.seq for item in replayed_600] == list(range(401, 1001))

    # 再灌入 1,000 条（总计 2,000 条填满单板块 RingBuffer），验证 after_seq=0 完整补发 2,000 条
    for idx in range(1001, 2001):
        helper.record(
            timestamp=base_ts + timedelta(milliseconds=idx),
            level="INFO",
            scope="subscribe",
            scope_tag="subscribe",
            source="subscribe.py",
            message=f"gap-msg-{idx}",
            target_scopes=["subscribe", "all"],
        )
    replayed_2000 = helper.get_stream_initial_records(
        scope="subscribe",
        after_seq=0,
        initial_limit=100,
    )
    assert len(replayed_2000) == 2000
    assert replayed_2000[0].seq == 1
    assert replayed_2000[-1].seq == 2000


def test_disk_query_scan_budget_prunes_large_sparse_logs_with_lossless_pagination(
    isolated_logging_env: Path,
    monkeypatch,
):
    """稀疏过滤跨大卷扫描命中字节预算时应立即提前返回并支持无重无漏续页，默认预算为 16MB。"""
    assert log_helper_module.LOG_DISK_SCAN_BUDGET_BYTES == 16 * 1024 * 1024
    monkeypatch.setattr(log_helper_module, "LOG_DISK_CHUNK_SIZE", 4 * 1024)

    scopes_dir = isolated_logging_env / "scopes"
    scopes_dir.mkdir(parents=True, exist_ok=True)
    base_ts = datetime(2026, 12, 4, 8, 0, 0)
    padding = "X" * 180

    def _make_line(idx: int, is_target: bool) -> str:
        ts = (base_ts + timedelta(seconds=idx)).strftime("%Y-%m-%d %H:%M:%S,000")
        tag = "subscribe|trace=needle01" if is_target else "subscribe|trace=noise999"
        return f"【INFO】{ts} - [{tag}] subscribe.py - row-{idx:04d} {padding}\n"

    # 3 个轮转卷共 600 行（~150KB），目标 trace_id 稀疏分布在最旧卷（0..199）与最新卷（400..599），中间卷 0 命中
    target_indices = {5, 42, 180, 410, 520, 595}
    (scopes_dir / "subscribe.log.2").write_text(
        "".join(_make_line(i, i in target_indices) for i in range(0, 200)),
        encoding="utf-8",
    )
    (scopes_dir / "subscribe.log.1").write_text(
        "".join(_make_line(i, i in target_indices) for i in range(200, 400)),
        encoding="utf-8",
    )
    (scopes_dir / "subscribe.log").write_text(
        "".join(_make_line(i, i in target_indices) for i in range(400, 600)),
        encoding="utf-8",
    )

    helper = LogHelper()
    # 1. 无预算全量基准结果
    baseline = helper.query(
        scope="subscribe",
        trace_id="needle01",
        limit=50,
        max_scan_bytes=0,
    )
    assert baseline.has_more is False
    assert baseline.next_cursor is None
    assert len(baseline.items) == len(target_indices)

    # 2. 启用 20KB 单次扫描字节预算：单次请求不会扫穿全部 150KB，且多页续扫完整无重无漏
    collected = []
    cursor = None
    pages = 0
    saw_empty_intermediate_page = False
    while True:
        page = helper.query(
            scope="subscribe",
            trace_id="needle01",
            before_cursor=cursor,
            limit=50,
            max_scan_bytes=20 * 1024,
        )
        pages += 1
        assert pages <= 20
        assert page.items == sorted(page.items, key=lambda it: it.epoch_ms)
        if not page.items and page.has_more:
            saw_empty_intermediate_page = True
        collected = page.items + collected
        if not page.has_more:
            assert page.next_cursor is None
            break
        assert page.next_cursor is not None
        assert page.next_cursor != cursor
        cursor = page.next_cursor

    # 证明预算剪枝确实生效（拆为多页，未单次扫穿全量，且经过了 0 命中的中间卷）
    assert pages >= 4
    assert saw_empty_intermediate_page is True
    assert [it.message for it in collected] == [it.message for it in baseline.items]

    # 3. 内存 + 磁盘混合场景下按预算翻页同样 0 重复、0 遗漏
    for idx in range(600, 610):
        helper.record(
            timestamp=base_ts + timedelta(seconds=idx),
            level="INFO",
            scope="subscribe",
            scope_tag="subscribe|trace=needle01" if idx == 605 else "subscribe|trace=noise999",
            source="subscribe.py",
            message=f"row-{idx:04d} {padding}",
            target_scopes=["subscribe", "all"],
            trace_id="needle01" if idx == 605 else "noise999",
        )
    mixed_collected = []
    cursor = None
    mixed_pages = 0
    while True:
        page = helper.query(
            scope="subscribe",
            trace_id="needle01",
            before_cursor=cursor,
            limit=50,
            max_scan_bytes=20 * 1024,
        )
        mixed_pages += 1
        assert mixed_pages <= 20
        mixed_collected = page.items + mixed_collected
        if not page.has_more:
            break
        cursor = page.next_cursor
    assert len(mixed_collected) == len(target_indices) + 1
    assert len({it.message for it in mixed_collected}) == len(mixed_collected)
    assert "row-0605" in mixed_collected[-1].message

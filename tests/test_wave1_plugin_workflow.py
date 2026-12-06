"""Wave 1 综合回归测试：插件生态、工作流引擎、消息通道、通知隔离与模板沙箱。"""

import asyncio
import base64
import json
import pickle
import subprocess
import sys
import threading
import time
import types
from datetime import datetime, timedelta
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, Mock, patch

import pytest
from fastapi import HTTPException
from fastapi.encoders import jsonable_encoder
from jinja2.exceptions import SecurityError
from sqlalchemy.orm import Session

from app import schemas
from app.api.endpoints import message as message_endpoint
from app.api.endpoints import plugin as plugin_endpoint
from app.api.endpoints import workflow as workflow_endpoint
from app.chain import ChainBase
from app.chain.message import MessageChain
from app.chain.workflow import (
    WorkflowChain,
    WorkflowExecutor,
    _serialize_workflow_context,
)
from app.core.config import settings
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event, EventManager
from app.core.metainfo import MetaInfo
from app.core.plugin import PluginManager
from app.db import AsyncSessionFactory, Engine
from app.db.models.workflow import Workflow
from app.db.user_oper import get_current_admin_async
from app.db.workflow_oper import WorkflowOper
from app.helper.message import (
    MessageQueueManager,
    MessageTemplateHelper,
    TemplateHelper,
)
from app.helper.plugin import PluginHelper
from app.modules.telegram import TelegramModule
from app.modules.telegram.telegram import (
    Telegram,
    _TelegramRateLimitError,
    _resolve_transport_request,
    apihelper,
)
from app.modules.wechat.wechat import WeChat
from app.modules.wechat.wechatbot import WeChatBot
from app.schemas import Action, ActionContext, ActionResult, DownloadTask, FileItem, Notification
from app.schemas.types import ChainEventType, ContentType, EventType, MediaType, MessageChannel, NotificationType
from app.workflow import WorkFlowManager
from app.workflow.actions.fetch_medias import FetchMediasAction
from app.workflow.actions.filter_medias import FilterMediasAction
from app.workflow.actions.invoke_plugin import InvokePluginAction
from app.workflow.actions.transfer_file import TransferFileAction
from app.workflow.simulator import WorkflowSimulator


# ---------------------------------------------------------------------------
# 1. 消息模板沙箱 & 引号防破坏 (P0 + P2)
# ---------------------------------------------------------------------------


def test_template_sandbox_blocks_ssti_and_hides_raw_dunder_objects():
    """Jinja2 必须运行在沙箱中，拒绝双下划线逃逸且屏蔽 __meta__/__mediainfo__ 暴露。"""
    with pytest.raises(SecurityError):
        TemplateHelper.render_with_context(
            "{{ ''.__class__.__mro__[1].__subclasses__() }}",
            {"title": "demo"},
        )

    class _DummyRaw:
        secret = "TOP_SECRET"

    rendered = TemplateHelper.render_with_context(
        "title={{ title }}|meta={{ __meta__ }}|mi={{ __mediainfo__ }}",
        {"title": "OK", "__meta__": _DummyRaw(), "__mediainfo__": _DummyRaw()},
    )
    assert rendered == "title=OK|meta=|mi="


def test_template_render_preserves_quotes_and_newlines_without_breaking_json(monkeypatch):
    """模板变量含双引号、反斜杠、换行符时不得破坏 JSON 导致通知丢失。"""
    template_str = (
        "{'title': '{{ title }} 已入库', "
        "'text': '描述：{{ description }}\\n路径：{{ path }}'}"
    )
    rendered = TemplateHelper().render(
        template_content=template_str,
        template_type="literal",
        title='Movie "Quotes" Test',
        description='Line1\n"Quoted" \\ item',
        path=r"C:\new\tab",
    )
    assert isinstance(rendered, dict)
    assert rendered["title"] == 'Movie "Quotes" Test 已入库'
    assert rendered["text"] == '描述：Line1\n"Quoted" \\ item\n路径：C:\\new\\tab'

    monkeypatch.setattr(
        MessageTemplateHelper,
        "_get_template",
        staticmethod(lambda _msg: template_str),
    )
    msg = Notification(ctype=ContentType.OrganizeSuccess)
    updated = MessageTemplateHelper.render(
        msg,
        title='Movie "Quotes" Test',
        description='Say "Hi"',
        path="/media/test",
    )
    assert updated.title == 'Movie "Quotes" Test 已入库'
    assert 'Say "Hi"' in updated.text


def test_template_sandbox_allows_local_list_append_without_mutating_caller_or_weakening_ssti():
    """社区通知模板常见 list.append / list.extend 拼行写法应放行，同时隔离外部列表并拦截其他变更与 SSTI。"""
    template_str = (
        "{'title': '{{ title_year }} 已添加订阅', "
        "'text': '{% set lines = [] %}"
        "{% if type %}{% set _ = lines.append(\"类型：\" ~ type) %}{% endif %}"
        "{% if username %}{{ lines.append(\"来自用户：\" ~ username) or \"\" }}{% endif %}"
        "{% set _ = lines.extend([\"状态：追踪中\"]) %}"
        "{{ lines | join(\"\\n\") }}'}"
    )
    rendered = TemplateHelper().render(
        template_content=template_str,
        template_type="literal",
        title_year="不想睡的星期五 (2026)",
        type="电视剧",
        username="admin",
    )
    assert rendered == {
        "title": "不想睡的星期五 (2026) 已添加订阅",
        "text": "类型：电视剧\n来自用户：admin\n状态：追踪中",
    }

    # 修改上下文传入的列表时仅影响沙箱副本，绝不污染调用方原列表
    original_tags = ["国产", "悬疑"]
    out = TemplateHelper.render_with_context(
        "{% set _ = tags.append('新标签') %}{{ tags | join(',') }}",
        {"tags": original_tags},
    )
    assert out == "国产,悬疑,新标签"
    assert original_tags == ["国产", "悬疑"]

    # 其他容器变更方法（如 dict.update / dict.clear / list.pop）与 SSTI 仍被严格拦截
    for unsafe_expr in (
        "{{ data.clear() }}",
        "{{ data.update({'a': 1}) }}",
        "{{ tags.pop() }}",
        "{{ ''.__class__.__mro__[1].__subclasses__() }}",
    ):
        with pytest.raises(SecurityError):
            TemplateHelper.render_with_context(
                unsafe_expr,
                {"data": {"k": "v"}, "tags": ["x"]},
            )


# ---------------------------------------------------------------------------
# 2. 工作流反序列化安全 & 外部 context/execution_state 拒绝 (P0)
# ---------------------------------------------------------------------------


class _EvilPicklePayload:
    called = False

    def __reduce__(self):
        return (self._trigger, ())

    @classmethod
    def _trigger(cls):
        cls.called = True
        return ActionContext()


def test_workflow_restore_context_never_runs_pickle_loads(monkeypatch):
    """恢复工作流上下文时严禁执行 pickle.loads，遇到旧 content 载荷直接忽略。"""
    _EvilPicklePayload.called = False
    payload = base64.b64encode(pickle.dumps(_EvilPicklePayload())).decode("ascii")
    wf = SimpleNamespace(
        id=901,
        name="pickle-test",
        actions=[{"id": "A", "type": "NoteAction", "name": "A", "data": {}}],
        flows=[],
        context={"content": payload},
        execution_config={},
        execution_state={},
        current_action=None,
    )
    monkeypatch.setattr("app.chain.workflow.WorkFlowManager", lambda: Mock())
    monkeypatch.setattr("app.chain.workflow.global_vars.workflow_resume", lambda _wid: None)
    executor = WorkflowExecutor(wf)
    assert _EvilPicklePayload.called is False
    assert isinstance(executor.context, ActionContext)


def test_workflow_create_fork_and_update_strip_external_runtime_state(monkeypatch):
    """创建、复用和更新工作流接口均不得接受外部 context / execution_state。"""
    monkeypatch.setattr(workflow_endpoint, "Scheduler", lambda: Mock())
    monkeypatch.setattr(workflow_endpoint, "WorkFlowManager", lambda: Mock())

    async def _check():
        created_id = None
        forked_id = None
        try:
            async with AsyncSessionFactory() as db:
                create_resp = await workflow_endpoint.create_workflow(
                    schemas.Workflow(
                        name="wave1-create-strip-state",
                        execution_state={"nodes": {"hack": {"state": "success"}}},
                        actions=[{"id": "A", "type": "NoteAction", "name": "A", "data": {}}],
                        flows=[],
                    ),
                    db=db,
                )
                assert create_resp.success is True
                created_id = create_resp.data["id"]
                created_wf = await WorkflowOper(db).async_get(created_id)
                assert created_wf.context == {}
                assert created_wf.execution_state == {}

                fork_resp = await workflow_endpoint.workflow_fork(
                    schemas.WorkflowShare(
                        name="wave1-fork-strip-state",
                        actions="[]",
                        flows="[]",
                        context=json.dumps({"content": "cGlja2xl"}),
                    ),
                    db=db,
                )
                assert fork_resp.success is True
                all_wfs = await WorkflowOper(db).async_list()
                forked_wf = next(item for item in all_wfs if item.name == "wave1-fork-strip-state")
                forked_id = forked_wf.id
                assert forked_wf.context == {}
                assert forked_wf.execution_state == {}
        finally:
            if created_id:
                Workflow.delete(None, created_id)
            if forked_id:
                Workflow.delete(None, forked_id)

    asyncio.run(_check())


# ---------------------------------------------------------------------------
# 3. 远程插件安装路径校验 & GITHUB_TOKEN 剥离 (P0)
# ---------------------------------------------------------------------------


def test_remote_plugin_download_blocks_path_traversal_and_strips_token(monkeypatch, tmp_path):
    """同步与异步 __download_files 均须拦截越界路径，非官方主机与镜像站必须剥离 GITHUB_TOKEN。"""
    helper = PluginHelper()
    monkeypatch.setattr(type(settings), "ROOT_PATH", property(lambda _self: tmp_path))
    monkeypatch.setattr(settings, "GITHUB_TOKEN", "ghp_super_secret_token_123")
    monkeypatch.setattr(settings, "GITHUB_PROXY", "https://mirror.untrusted.example/")
    monkeypatch.setattr(settings, "PROXY_HOST", "")

    bad_items = [
        [{"name": "evil.py", "path": "/tmp/outside.py", "download_url": "https://raw.githubusercontent.com/u/r/main/a.py"}],
        [{"name": "cfg.py", "path": "plugins.v2/../../core/config.py", "download_url": "https://raw.githubusercontent.com/u/r/main/a.py"}],
        [{"name": "..", "path": "plugins.v2/demoplugin/.."}],
    ]
    for files in bad_items:
        ok_sync, _ = helper._PluginHelper__download_files("demoplugin", files, "u/r", "v2", True)
        ok_async, _ = asyncio.run(
            helper._PluginHelper__async_download_files("demoplugin", files, "u/r", "v2", True)
        )
        assert ok_sync is False
        assert ok_async is False
    assert not (tmp_path / "app" / "core" / "config.py").exists()

    # 校验非官方主机与镜像站均剥离 Authorization
    captured_sync_headers = []

    def _fake_sync_req(url, headers=None, **_kwargs):
        captured_sync_headers.append((url, headers))
        return SimpleNamespace(status_code=200, content=b"# ok", text="# ok")

    monkeypatch.setattr(helper, "_PluginHelper__request_with_fallback", _fake_sync_req)
    ok, _ = helper._PluginHelper__download_files(
        "demoplugin",
        [
            {
                "name": "__init__.py",
                "path": "plugins.v2/demoplugin/__init__.py",
                "download_url": "https://attacker.example/evil.py",
            },
            {
                "name": "helper.py",
                "path": "plugins.v2/demoplugin/helper.py",
                "download_url": "https://raw.githubusercontent.com/u/r/main/helper.py",
            },
        ],
        "u/r",
        "v2",
        True,
    )
    assert ok is True
    assert "Authorization" not in (captured_sync_headers[0][1] or {})
    assert "Authorization" in (captured_sync_headers[1][1] or {})

    # 校验 __request_with_fallback 走 GITHUB_PROXY 镜像站时剥离 Authorization
    mirror_calls = []

    class _FakeReqUtils:
        def __init__(self, **kwargs):
            self.headers = kwargs.get("headers")

        def get_res(self, url, **_kwargs):
            mirror_calls.append((url, self.headers))
            return SimpleNamespace(status_code=200, content=b"ok", text="ok")

    monkeypatch.setattr("app.helper.plugin.RequestUtils", _FakeReqUtils)
    res = PluginHelper._PluginHelper__request_with_fallback(
        "https://raw.githubusercontent.com/u/r/main/a.py",
        headers={"Authorization": "Bearer secret-token", "User-Agent": "mp"},
    )
    assert res is not None
    assert mirror_calls[0][0].startswith("https://mirror.untrusted.example/")
    assert "Authorization" not in (mirror_calls[0][1] or {})


# ---------------------------------------------------------------------------
# 4. FetchMediasAction 白名单校验与安全 URL 拼参 (P0)
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "bad_path",
    [
        "@example.invalid/hook",
        "//evil.example/api/v1/recommend/tmdb_movies",
        "http://evil.example/api/v1/recommend/tmdb_movies",
        "/api/v1/system/env",
        "/api/v1/recommend/../system/env",
        "/api/v1/discover/../../etc/passwd",
    ],
)
def test_fetch_medias_rejects_unsafe_api_paths(monkeypatch, bad_path):
    """FetchMediasAction 及模拟器必须拦截一切非白名单或主机重定向 api_path 且不发起 HTTP 请求。"""
    called = []
    monkeypatch.setattr(
        "app.workflow.actions.fetch_medias.RequestUtils",
        lambda **_kw: SimpleNamespace(post_res=lambda url: called.append(url)),
    )
    action = FetchMediasAction("fetch-bad")
    action.execute(
        workflow_id=1,
        params={"source_type": "custom", "api_path": bad_path},
        context=ActionContext(),
    )
    assert action.success is False
    assert called == []

    # 模拟器 live_dry_run 同样拦截且不发出请求
    sim_res = WorkflowSimulator().simulate(
        schemas.WorkflowSimulateRequest(
            actions=[
                {
                    "id": "n1",
                    "type": "FetchMediasAction",
                    "name": "获取媒体",
                    "data": {"source_type": "custom", "api_path": bad_path},
                }
            ],
            flows=[],
            scenario="live_dry_run",
        )
    )
    assert sim_res.nodes["n1"]["state"] == "failed"
    assert called == []


def test_fetch_medias_safely_appends_token_with_existing_query(monkeypatch):
    """合法路径已带查询参数时应安全拼接 &token=... 而非非法双问号。"""
    called_urls = []

    def _fake_post(url):
        called_urls.append(url)
        return SimpleNamespace(json=lambda: [])

    monkeypatch.setattr(
        "app.workflow.actions.fetch_medias.RequestUtils",
        lambda **_kw: SimpleNamespace(post_res=_fake_post),
    )
    monkeypatch.setattr(settings, "API_TOKEN", "mp-secret-tok")
    action = FetchMediasAction("fetch-good")
    action.execute(
        workflow_id=1,
        params={
            "source_type": "custom",
            "api_path": "/api/v1/recommend/tmdb_tvs?with_original_language=zh|en",
        },
        context=ActionContext(),
    )
    assert action.success is True
    assert len(called_urls) == 1
    assert called_urls[0].count("?") == 1
    assert "with_original_language=zh%7Cen" in called_urls[0]
    assert "token=mp-secret-tok" in called_urls[0]


def test_fetch_medias_allows_registered_recommend_source_and_blocks_unregistered(monkeypatch):
    """FetchMediasAction 动态放行已通过 RecommendSource 注册的合法内部路由，同时拦截未注册路由与恶意注册路径。"""
    called_urls = []

    def _fake_post(url):
        called_urls.append(url)
        return SimpleNamespace(json=lambda: [])

    monkeypatch.setattr(
        "app.workflow.actions.fetch_medias.RequestUtils",
        lambda **_kw: SimpleNamespace(post_res=_fake_post),
    )
    monkeypatch.setattr(settings, "API_TOKEN", "mp-secret-tok")

    def _fake_send_event(event_type, event_data):
        if event_type == ChainEventType.RecommendSource:
            event_data.extra_sources.extend(
                [
                    schemas.RecommendMediaSource(
                        name="插件榜单A",
                        api_path="plugin/DemoPlugin/hot_list?category=anime",
                        type="插件",
                    ),
                    schemas.RecommendMediaSource(
                        name="插件榜单B",
                        api_path="/api/v1/plugin/DemoPlugin/weekly",
                        type="插件",
                    ),
                    # 恶意注册路径（路径穿越与外部 URL）在白名单过滤阶段即被丢弃
                    schemas.RecommendMediaSource(
                        name="恶意穿越",
                        api_path="plugin/../../system/env",
                        type="插件",
                    ),
                    schemas.RecommendMediaSource(
                        name="恶意外部地址",
                        api_path="http://evil.example/api/v1/plugin/x",
                        type="插件",
                    ),
                ]
            )
            return SimpleNamespace(event_data=event_data)
        return None

    monkeypatch.setattr("app.workflow.actions.fetch_medias.eventmanager.send_event", _fake_send_event)

    # 1. ranking 模式调用已注册插件数据源（无 func）应成功放行并安全拼 token
    action_rank = FetchMediasAction("fetch-plugin-rank")
    action_rank.execute(
        workflow_id=1,
        params={
            "source_type": "ranking",
            "sources": [
                "plugin/DemoPlugin/hot_list?category=anime",
                "/api/v1/plugin/DemoPlugin/weekly",
            ],
        },
        context=ActionContext(),
    )
    assert action_rank.success is True
    assert len(called_urls) == 2
    assert "/api/v1/plugin/DemoPlugin/hot_list?" in called_urls[0]
    assert "category=anime" in called_urls[0]
    assert "token=mp-secret-tok" in called_urls[0]
    assert "/api/v1/plugin/DemoPlugin/weekly?token=mp-secret-tok" in called_urls[1]

    # 2. custom 模式调用已注册插件路径（带新查询参数）同样放行
    called_urls.clear()
    action_custom_ok = FetchMediasAction("fetch-plugin-custom-ok")
    action_custom_ok.execute(
        workflow_id=1,
        params={
            "source_type": "custom",
            "api_path": "/api/v1/plugin/DemoPlugin/hot_list?page=2",
        },
        context=ActionContext(),
    )
    assert action_custom_ok.success is True
    assert len(called_urls) == 1
    assert "/api/v1/plugin/DemoPlugin/hot_list?page=2&token=mp-secret-tok" in called_urls[0]

    # 3. 未注册插件接口、系统接口及恶意注册路径穿越均被拒绝且不发请求
    for rejected_path in (
        "/api/v1/plugin/DemoPlugin/unregistered",
        "/api/v1/plugin/OtherPlugin/secret",
        "/api/v1/system/env",
        "/api/v1/plugin/../../system/env",
        "http://evil.example/api/v1/plugin/x",
    ):
        called_urls.clear()
        bad_action = FetchMediasAction("fetch-plugin-bad")
        bad_action.execute(
            workflow_id=1,
            params={"source_type": "custom", "api_path": rejected_path},
            context=ActionContext(),
        )
        assert bad_action.success is False
        assert called_urls == []

    # 4. ranking 模式即使选中恶意注册项也必须失败拦截
    called_urls.clear()
    bad_rank = FetchMediasAction("fetch-plugin-bad-rank")
    bad_rank.execute(
        workflow_id=1,
        params={"source_type": "ranking", "sources": ["plugin/../../system/env"]},
        context=ActionContext(),
    )
    assert bad_rank.success is False
    assert called_urls == []


# ---------------------------------------------------------------------------
# 5. EventManager & PluginManager 热重载/并发/异常/异步 (P0 + P1)
# ---------------------------------------------------------------------------


class _Wave1BrokenPlugin:
    plugin_name = "损坏测试插件"

    def on_chain(self, _event):
        """抛出异常以验证 EventManager 不因缺失 .name 属性而击穿事件总线。"""
        raise RuntimeError("boom")


_WAVE1_SECOND_CALLED: list[bool] = []
_WAVE1_ASYNC_CALLED: list[bool] = []


def _wave1_second_handler(_event):
    """验证前驱插件抛异常后，后续链式处理器仍能正常执行。"""
    _WAVE1_SECOND_CALLED.append(True)


async def _wave1_async_handler(_event):
    """验证同步 send_event 派发链式事件时能正确执行 async def 处理器。"""
    await asyncio.sleep(0)
    _WAVE1_ASYNC_CALLED.append(True)


def test_event_manager_handles_plugin_without_name_and_async_chain_handlers(monkeypatch):
    """插件无 .name 属性抛异常不击穿链式总线；同步派发支持 async def；priority=None 不崩溃。"""
    em = EventManager.__new__(EventManager)
    EventManager.__init__(em)
    monkeypatch.setattr("app.helper.message.MessageHelper.put", lambda *_a, **_kw: None)

    class _FakePluginMgr:
        running_plugins = {"_Wave1BrokenPlugin": _Wave1BrokenPlugin()}

        def get_plugin_ids(self):
            return ["_Wave1BrokenPlugin"]

    monkeypatch.setattr("app.core.plugin.PluginManager", lambda: _FakePluginMgr())

    _WAVE1_SECOND_CALLED.clear()
    _WAVE1_ASYNC_CALLED.clear()

    em.add_event_listener(ChainEventType.NameRecognize, _Wave1BrokenPlugin.on_chain, priority=1)
    em.add_event_listener(ChainEventType.NameRecognize, _wave1_second_handler, priority=2)
    em.add_event_listener(ChainEventType.NameRecognize, _wave1_async_handler, priority=None)

    ev = Event(ChainEventType.NameRecognize, {}, priority=None)
    ev2 = Event(ChainEventType.NameRecognize, {}, priority=5)
    assert (ev < ev2) is False  # default 10 < 5 -> False

    em.send_event(ChainEventType.NameRecognize, {}, priority=None)
    assert _WAVE1_SECOND_CALLED == [True]
    assert _WAVE1_ASYNC_CALLED == [True]

    # 同样验证异步链式派发路径
    _WAVE1_SECOND_CALLED.clear()
    _WAVE1_ASYNC_CALLED.clear()
    asyncio.run(em.async_send_event(ChainEventType.NameRecognize, {}, priority=None))
    assert _WAVE1_SECOND_CALLED == [True]
    assert _WAVE1_ASYNC_CALLED == [True]


def test_event_manager_broadcast_consumer_survives_dispatch_exception():
    """广播消费者线程在派发异常后必须存活并继续消费后续事件。"""
    em = EventManager.__new__(EventManager)
    EventManager.__init__(em)

    seen = []
    done = threading.Event()
    call_count = [0]

    def _flaky_dispatch(event):
        call_count[0] += 1
        if call_count[0] == 1:
            raise RuntimeError("transient dispatch crash")
        seen.append(event.event_data)
        done.set()

    em._EventManager__dispatch_broadcast_event = _flaky_dispatch  # pylint: disable=protected-access
    em.start()
    try:
        em.send_event(EventType.PluginReload, {"seq": 1})
        em.send_event(EventType.PluginReload, {"seq": 2})
        assert done.wait(timeout=3.0)
        assert seen == [{"seq": 2}]
    finally:
        em.stop()


def test_plugin_reload_unregisters_old_handlers_and_preserves_root_package():
    """remove_event_listeners_by_class 注销旧监听器防复活；_clear_plugin_modules(None) 保留 app.plugins。"""
    em = EventManager.__new__(EventManager)
    EventManager.__init__(em)

    class _HotPlugin:
        def old_handler(self, _event):
            pass

    em.add_event_listener(EventType.PluginReload, _HotPlugin.old_handler)
    assert em.check(EventType.PluginReload) is True
    removed = em.remove_event_listeners_by_class(_HotPlugin)
    assert removed == 1
    em.enable_event_handler(_HotPlugin)
    assert em.check(EventType.PluginReload) is False

    import app.plugins as plugins_pkg
    before_base = plugins_pkg._PluginBase  # pylint: disable=protected-access
    dummy_mod = types.ModuleType("app.plugins._wave1_dummy_pkg")
    sys.modules["app.plugins._wave1_dummy_pkg"] = dummy_mod
    try:
        PluginManager._clear_plugin_modules(None)  # pylint: disable=protected-access
        assert "app.plugins" in sys.modules
        assert "app.plugins._wave1_dummy_pkg" not in sys.modules
        assert sys.modules["app.plugins"]._PluginBase is before_base  # pylint: disable=protected-access
    finally:
        sys.modules.pop("app.plugins._wave1_dummy_pkg", None)


# ---------------------------------------------------------------------------
# 6. Telegram 鉴权、HTML 分段、MarkdownV2 长度、429 冷却、多实例隔离 (P0 + P1 + P2)
# ---------------------------------------------------------------------------


def test_telegram_whitelist_and_callback_permissions():
    """TELEGRAM_USERS 应前置拦截命令与所有回调，并正确 .strip()；管理回调校验管理员。"""
    module = TelegramModule()
    client = SimpleNamespace(
        send_msg=Mock(),
        answer_callback_query=Mock(),
        bot_username="testbot",
    )

    # 1) 配置 TELEGRAM_USERS="1001, 1002"、留空 TELEGRAM_ADMINS：9999 发 /restart 被拒，1002 放行
    with patch.object(
        module,
        "get_config",
        return_value=SimpleNamespace(name="tg", config={"TELEGRAM_USERS": "1001, 1002"}),
    ), patch.object(module, "get_instance", return_value=client):
        blocked = module.message_parser(
            source="tg",
            body=json.dumps({
                "message": {
                    "message_id": 1,
                    "from": {"id": 9999, "username": "stranger"},
                    "chat": {"id": 9999, "type": "private"},
                    "text": "/restart",
                }
            }),
            form={},
            args={},
        )
        assert blocked is None

        allowed = module.message_parser(
            source="tg",
            body=json.dumps({
                "message": {
                    "message_id": 2,
                    "from": {"id": 1002, "username": "member2"},
                    "chat": {"id": 1002, "type": "private"},
                    "text": "搜索电影",
                }
            }),
            form={},
            args={},
        )
        assert allowed is not None
        assert allowed.userid == 1002

    # 2) 同时配置 TELEGRAM_USERS + TELEGRAM_ADMINS：陌生人 9999 发送 transfer_retry_42 被拒
    client.answer_callback_query.reset_mock()
    with patch.object(
        module,
        "get_config",
        return_value=SimpleNamespace(
            name="tg",
            config={"TELEGRAM_ADMINS": "1001", "TELEGRAM_USERS": "1001"},
        ),
    ), patch.object(module, "get_instance", return_value=client):
        cb_blocked = module.message_parser(
            source="tg",
            body=json.dumps({
                "callback_query": {
                    "id": "cb-1",
                    "from": {"id": 9999, "username": "stranger"},
                    "data": "transfer_retry_42",
                    "message": {"message_id": 10, "chat": {"id": 9999}},
                }
            }),
            form={},
            args={},
        )
        assert cb_blocked is None
        client.answer_callback_query.assert_called_once()

    # 3) 仅配置 TELEGRAM_ADMINS：非管理员触发 transfer_retry_42 仍被拒
    client.answer_callback_query.reset_mock()
    with patch.object(
        module,
        "get_config",
        return_value=SimpleNamespace(name="tg", config={"TELEGRAM_ADMINS": "1001"}),
    ), patch.object(module, "get_instance", return_value=client):
        cb_admin_blocked = module.message_parser(
            source="tg",
            body=json.dumps({
                "callback_query": {
                    "id": "cb-2",
                    "from": {"id": 8888, "username": "normal"},
                    "data": "transfer_retry_42",
                    "message": {"message_id": 11, "chat": {"id": 8888}},
                }
            }),
            form={},
            args={},
        )
        assert cb_admin_blocked is None
        assert "管理员" in client.answer_callback_query.call_args.kwargs["text"]


def test_telegram_html_split_markdown_limit_rate_limit_and_isolation(monkeypatch):
    """验证 HTML 标签闭合分段、MarkdownV2 膨胀分流与带图限 1024、429 不降级、多实例不覆盖 apihelper 与空种子防护。"""
    # 1) HTML 标签闭合感知分段
    long_bold = "<b>" + ("测试内容" * 120) + "</b>"
    chunks = Telegram._split_html_text(long_bold, limit=200)  # pylint: disable=protected-access
    assert len(chunks) > 1
    for chunk in chunks:
        assert len(chunk) <= 200
        assert chunk.count("<b>") == chunk.count("</b>")

    # 2) MarkdownV2 带图长消息首块严格 <= 1024
    raw_long_md = "测试_文本_内容_" * 200  # 原始 ~1400 字符，转义后更大
    segments = Telegram._build_long_markdown_segments(raw_long_md, has_image=True)  # pylint: disable=protected-access
    assert segments[0][0] == "photo"
    assert len(segments[0][2]) <= 1024
    assert all(len(seg[2]) <= 4096 for seg in segments[1:])

    # 3) 短消息图片 429 冒泡不立刻降级 send_message
    tg = Telegram()
    tg._telegram_token = "tok"  # pylint: disable=protected-access
    tg._telegram_chat_id = "123"  # pylint: disable=protected-access
    tg._bot = Mock()  # pylint: disable=protected-access
    tg._bot.send_photo.side_effect = RuntimeError("Error code: 429. Too Many Requests: retry after 5")  # pylint: disable=protected-access
    with pytest.raises(_TelegramRateLimitError):
        tg._Telegram__send_short_message(b"img", "hi", parse_mode="HTML", chat_id="123")  # pylint: disable=protected-access
    tg._bot.send_message.assert_not_called()  # pylint: disable=protected-access

    # 4) send_torrents_msg([]) 不抛 IndexError
    assert tg.send_torrents_msg([]) is False

    # 5) 多实例初始化不覆写全局 apihelper.API_URL/FILE_URL/proxy
    orig_api = apihelper.API_URL
    orig_file = apihelper.FILE_URL
    orig_proxy = apihelper.proxy
    fake_bot = Mock()
    fake_bot.get_me.return_value = SimpleNamespace(username="bot_x")
    fake_bot.message_handler.return_value = lambda f: f
    fake_bot.callback_query_handler.return_value = lambda f: f
    tg_mod = sys.modules[Telegram.__module__]
    monkeypatch.setattr(tg_mod, "TeleBot", lambda *_a, **_kw: fake_bot)
    monkeypatch.setattr(tg_mod.threading, "Thread", lambda **_kw: Mock())
    t1 = Telegram(TELEGRAM_TOKEN="10001:tokA", TELEGRAM_CHAT_ID="1", API_URL="https://tg-a.example")
    t2 = Telegram(TELEGRAM_TOKEN="10002:tokB", TELEGRAM_CHAT_ID="2")
    try:
        assert apihelper.API_URL == orig_api
        assert apihelper.FILE_URL == orig_file
        assert apihelper.proxy == orig_proxy
        url_a, proxy_a = _resolve_transport_request("https://api.telegram.org/bot10001:tokA/sendMessage", {"http": "p"})
        url_b, proxy_b = _resolve_transport_request("https://api.telegram.org/bot10002:tokB/sendMessage", None)
        assert url_a == "https://tg-a.example/bot10001:tokA/sendMessage"
        assert proxy_a is None
        assert url_b == "https://api.telegram.org/bot10002:tokB/sendMessage"
        assert proxy_b == settings.PROXY
    finally:
        t1.stop()
        t2.stop()


# ---------------------------------------------------------------------------
# 7. 通知中心接口鉴权 & 通知隔离 (P0)
# ---------------------------------------------------------------------------


def test_message_center_endpoints_require_admin_dependency():
    """通知中心 /web GET、/notification GET/DELETE 均必须要求管理员依赖 get_current_admin_async。"""
    target_paths = {
        ("/web", "GET"),
        ("/notification", "GET"),
        ("/notification", "DELETE"),
    }
    found = set()
    for route in message_endpoint.router.routes:
        for method in getattr(route, "methods", set()):
            key = (route.path, method)
            if key in target_paths:
                dep_calls = [dep.call for dep in route.dependant.dependencies]
                assert get_current_admin_async in dep_calls, f"{key} 缺少管理员依赖"
                found.add(key)
    assert found == target_paths


def test_notification_isolation_prevents_broadcast_downgrade_and_admin_duplication(monkeypatch):
    """user / user,admin 缺 username 不降级全员广播；admin,user 触发者为管理员不重复发。"""
    chain = ChainBase()
    sent_messages = []

    def _capture_send(_method, message=None, **_kwargs):
        sent_messages.append(message)

    async def _capture_async_send(_method, message=None, **_kwargs):
        sent_messages.append(message)

    monkeypatch.setattr(chain.messagequeue, "send_message", _capture_send)
    monkeypatch.setattr(chain.messagequeue, "async_send_message", _capture_async_send)
    monkeypatch.setattr(chain.eventmanager, "send_event", Mock())
    monkeypatch.setattr(chain.eventmanager, "async_send_event", lambda *_a, **_kw: asyncio.sleep(0))

    class _FakeUserOper:
        def get_settings(self, username):
            if username == settings.SUPERUSER:
                return {"telegram_userid": "admin-tg"}
            if username == "alice":
                return {"telegram_userid": "alice-tg"}
            return None

    monkeypatch.setattr("app.chain.UserOper", lambda: _FakeUserOper())

    # 1) "user" + username=None -> 绝不广播全体（0 次发送）
    monkeypatch.setattr(
        "app.chain.ServiceConfigHelper.get_notification_switch",
        staticmethod(lambda _mtype: "user"),
    )
    sent_messages.clear()
    chain.post_message(Notification(mtype=NotificationType.Download, title="t", save_history=False))
    assert sent_messages == []

    # 2) "user,admin" + username=None -> 跳过 user，仅发给管理员 1 次，且 route_scope == "admin"
    monkeypatch.setattr(
        "app.chain.ServiceConfigHelper.get_notification_switch",
        staticmethod(lambda _mtype: "user,admin"),
    )
    sent_messages.clear()
    chain.post_message(Notification(mtype=NotificationType.Download, title="t", save_history=False))
    assert len(sent_messages) == 1
    assert sent_messages[0].notification_route_scope == "admin"
    assert sent_messages[0].targets == {"telegram_userid": "admin-tg"}

    # 3) "admin,user" + username=SUPERUSER -> 同步与异步均只发 1 次不重复
    monkeypatch.setattr(
        "app.chain.ServiceConfigHelper.get_notification_switch",
        staticmethod(lambda _mtype: "admin,user"),
    )
    sent_messages.clear()
    chain.post_message(
        Notification(
            mtype=NotificationType.Download,
            title="t",
            username=settings.SUPERUSER,
            save_history=False,
        )
    )
    assert len(sent_messages) == 1
    assert sent_messages[0].notification_route_scope == "admin"

    sent_messages.clear()
    asyncio.run(
        chain.async_post_message(
            Notification(
                mtype=NotificationType.Download,
                title="t",
                username=settings.SUPERUSER,
                save_history=False,
            )
        )
    )
    assert len(sent_messages) == 1
    assert sent_messages[0].notification_route_scope == "admin"


# ---------------------------------------------------------------------------
# 8. 插件 clone_plugin、/plugin/remotes 鉴权、卸载清理命令 (P1 + P2)
# ---------------------------------------------------------------------------


def test_plugin_clone_validation_escaping_and_remotes_auth(monkeypatch, tmp_path):
    """clone_plugin 拒绝非法 suffix、安全转义引号并校验 AST；/remotes 使用标准 verify_token。"""
    pm = PluginManager.__new__(PluginManager)
    pm._plugins = {"DemoPlugin": type("DemoPlugin", (), {})}  # pylint: disable=protected-access
    pm._running_plugins = {}  # pylint: disable=protected-access
    monkeypatch.setattr(type(settings), "ROOT_PATH", property(lambda _self: tmp_path))

    ok, msg = pm.clone_plugin("DemoPlugin", "../evil", "Name", "Desc")
    assert ok is False
    assert "后缀" in msg

    init_file = tmp_path / "app" / "plugins" / "demoplugin" / "__init__.py"
    init_file.parent.mkdir(parents=True, exist_ok=True)
    init_file.write_text(
        'class DemoPlugin:\n'
        '    plugin_name = "Demo"\n'
        '    plugin_desc = "Old"\n'
        '    def init_plugin(self, config=None):\n'
        '        pass\n',
        encoding="utf-8",
    )
    ok_mod, _ = PluginManager._modify_python_file(  # pylint: disable=protected-access
        file_path=init_file,
        original_class_name="DemoPlugin",
        clone_class_name="DemoPlugin2",
        name='My "Pro" Plugin\nSafe',
        description='Desc "Quote" \\1',
    )
    assert ok_mod is True
    code = init_file.read_text(encoding="utf-8")
    compile(code, str(init_file), "exec")
    assert 'class DemoPlugin2:' in code

    # 校验 /remotes 路由不再使用硬编码 "moviepilot"，而绑定了 verify_token
    remotes_route = next(r for r in plugin_endpoint.router.routes if r.path == "/remotes")
    dep_calls = [dep.call for dep in remotes_route.dependant.dependencies]
    assert plugin_endpoint.verify_token in dep_calls
    assert "token" not in {p.name for p in remotes_route.dependant.query_params}

    # 校验 uninstall_plugin 清理命令菜单
    cmd_mock = Mock()
    monkeypatch.setattr(plugin_endpoint, "Command", lambda: cmd_mock)
    monkeypatch.setattr(plugin_endpoint, "Scheduler", lambda: Mock())
    monkeypatch.setattr(plugin_endpoint, "PluginManager", lambda: SimpleNamespace(plugins={}, remove_plugin=Mock()))
    monkeypatch.setattr(plugin_endpoint, "remove_plugin_api", Mock())
    monkeypatch.setattr(plugin_endpoint, "_remove_plugin_from_folders", Mock())
    monkeypatch.setattr(plugin_endpoint, "_update_installed_plugins_sync", lambda _fn: [])
    resp = plugin_endpoint.uninstall_plugin("SomePlugin")
    assert resp.success is True
    cmd_mock.init_commands.assert_called_once_with()


# ---------------------------------------------------------------------------
# 9. 工作流插件动作、环路检测、断点续跑、identity、timeout、并发锁、暂停态与条件求值 (P1)
# ---------------------------------------------------------------------------


def test_workflow_plugin_actions_serialization_and_invoke_id_compat(monkeypatch):
    """/workflow/plugin/actions 剔除 func 避免 500；InvokePluginAction 同时兼容 id 与 action_id。"""
    invoked = []

    def _sample_func(ctx, greeting="hi"):
        invoked.append(greeting)
        return True, ctx

    fake_pm = SimpleNamespace(
        get_plugin_actions=lambda _pid=None: [
            {
                "plugin_id": "DemoPlugin",
                "plugin_name": "示例插件",
                "actions": [
                    {"id": "say_hi", "name": "问候", "func": _sample_func, "kwargs": {}},
                ],
            }
        ]
    )
    monkeypatch.setattr(workflow_endpoint, "PluginManager", lambda: fake_pm)
    monkeypatch.setattr("app.workflow.actions.invoke_plugin.PluginManager", lambda: fake_pm)

    api_result = workflow_endpoint.list_plugin_actions()
    encoded = jsonable_encoder(api_result)
    assert encoded[0]["actions"][0]["id"] == "say_hi"
    assert "func" not in encoded[0]["actions"][0]

    action = InvokePluginAction("invoke-1")
    action.execute(
        workflow_id=1,
        params={"plugin_id": "DemoPlugin", "action_id": "say_hi", "action_params": {"greeting": "hello"}},
        context=ActionContext(),
    )
    assert action.success is True
    assert invoked == ["hello"]


def test_workflow_cycle_detection_identity_timeout_resume_and_conditions(monkeypatch):
    """核验环路检测、Context 断点续跑、identity 去重、单次动作 timeout 与条件表达式 5 项修复。"""
    monkeypatch.setattr("app.chain.workflow.WorkFlowManager", lambda: Mock())
    monkeypatch.setattr("app.chain.workflow.global_vars.workflow_resume", lambda _wid: None)
    monkeypatch.setattr("app.chain.workflow.global_vars.is_workflow_stopped", lambda _wid: False)

    # 1) Kahn 环路检测：A <-> B 必须报错失败，不能静默 success=True
    cyclic_wf = SimpleNamespace(
        id=101,
        name="cyclic",
        actions=[
            {"id": "A", "type": "NoteAction", "name": "节点A", "data": {}},
            {"id": "B", "type": "NoteAction", "name": "节点B", "data": {}},
        ],
        flows=[
            {"id": "f1", "source": "A", "target": "B"},
            {"id": "f2", "source": "B", "target": "A"},
        ],
        context={},
        execution_config={},
        execution_state={},
        current_action=None,
    )
    cyclic_exec = WorkflowExecutor(cyclic_wf)
    cyclic_exec.execute()
    assert cyclic_exec.success is False
    assert cyclic_exec.has_failure is True
    assert "环路" in cyclic_exec.errmsg

    # 2) Context dataclass 序列化与断点续跑恢复不丢失 torrents
    ctx = ActionContext()
    ctx.torrents = [
        Context(
            meta_info=MetaInfo("Test.Movie.2025.1080p.mkv"),
            media_info=MediaInfo(title="测试电影", year="2025", type=MediaType.MOVIE),
            torrent_info=TorrentInfo(title="Test.Movie.2025.1080p", site_name="DemoSite"),
        )
    ]
    serialized = _serialize_workflow_context(ctx)
    assert isinstance(serialized["torrents"][0], dict)
    resume_wf = SimpleNamespace(
        id=102,
        name="resume",
        actions=[{"id": "A", "type": "NoteAction", "name": "A", "data": {}}],
        flows=[],
        context=serialized,
        execution_config={},
        execution_state={},
        current_action="A",
    )
    resumed_exec = WorkflowExecutor(resume_wf)
    assert len(resumed_exec.context.torrents) == 1
    assert resumed_exec.context.torrents[0].torrent_info.title == "Test.Movie.2025.1080p"

    # 3) identity 去重
    deduped = resumed_exec.append_unique_values(
        [{"id": 1, "name": "first"}],
        [{"id": 1, "name": "second"}, {"id": 2, "name": "third"}],
        identity="id",
    )
    assert len(deduped) == 2
    assert [item["id"] for item in deduped] == [1, 2]

    # 4) 条件表达式 5 项修复
    resumed_exec.context.runtime_state["last_outputs"] = {
        "title": "Tom && Jerry",
        "count": 5,
        "a": 1,
        "b": 2,
    }
    assert resumed_exec.evaluate_condition('last.title == "Tom && Jerry"') is True
    assert resumed_exec.evaluate_condition("last.count == 5") is True
    assert resumed_exec.evaluate_condition("False and nonexistent_var == 1") is False
    assert resumed_exec.evaluate_condition("True or nonexistent_var == 1") is True
    assert resumed_exec.evaluate_condition("last.count > -1") is True
    assert resumed_exec.evaluate_condition("last.title is not None") is True
    with pytest.raises(ValueError):
        resumed_exec.evaluate_condition("context.__class__ is not None")

    # 5) 非循环动作 timeout 真正生效
    mgr = WorkFlowManager.__new__(WorkFlowManager)
    mgr._lock = threading.Lock()  # pylint: disable=protected-access
    mgr._event_workflows = {}  # pylint: disable=protected-access

    class _SlowAction:
        def __init__(self, _aid):
            self.done = True
            self.success = True
            self.message = ""

        def execute(self, _wid, _data, context):
            time.sleep(1.2)
            return context

    mgr._actions = {"SlowAction": _SlowAction}  # pylint: disable=protected-access
    t0 = time.monotonic()
    res = mgr.execute(
        workflow_id=103,
        action=Action(id="slow-1", type="SlowAction", name="慢动作", timeout=1, data={}),
        context=ActionContext(),
    )
    elapsed = time.monotonic() - t0
    assert res.success is False
    assert "超时" in (res.message or "")
    assert elapsed < 1.15


def test_workflow_update_uses_path_id_and_does_not_wake_paused_timer(monkeypatch):
    """PUT /{workflow_id} 应绑定路径 ID，且暂停态定时工作流保存时不得注册调度任务。"""
    scheduler = Mock()
    wf_manager = Mock()
    monkeypatch.setattr(workflow_endpoint, "Scheduler", lambda: scheduler)
    monkeypatch.setattr(workflow_endpoint, "WorkFlowManager", lambda: wf_manager)

    with Session(Engine) as db:
        wf = Workflow(
            name="wave1-paused-timer",
            trigger_type="timer",
            timer="*/5 * * * *",
            state="P",
            actions=[],
            flows=[],
            context={"torrents": []},
            execution_state={"nodes": {"keep": {"state": "success"}}},
        )
        db.add(wf)
        db.commit()
        wid = wf.id
        try:
            resp = workflow_endpoint.update_workflow(
                workflow_id=wid,
                workflow=schemas.Workflow(
                    id=999999,
                    name="wave1-paused-timer-updated",
                    trigger_type="timer",
                    timer="*/10 * * * *",
                    state="P",
                    execution_state={"nodes": {"tampered": {"state": "failed"}}},
                ),
                db=db,
            )
            assert resp.success is True
            refreshed = WorkflowOper(db).get(wid)
            assert refreshed.name == "wave1-paused-timer-updated"
            assert refreshed.execution_state == {"nodes": {"keep": {"state": "success"}}}
            scheduler.remove_workflow_job.assert_called_once()
            scheduler.update_workflow_job.assert_not_called()
        finally:
            Workflow.delete(db, wid)


def test_workflow_chain_process_serializes_concurrent_runs(monkeypatch):
    """WorkflowChain.process 应具备 per-workflow 互斥锁并跳过 state=='R' 的工作流。"""
    started = threading.Event()
    release = threading.Event()

    class _BlockingExec:
        def __init__(self, _wf, step_callback=None):
            self.stopped = False
            self.success = True
            self.has_failure = False
            self.errmsg = ""

        def execute(self):
            started.set()
            release.wait(timeout=3.0)

    fake_wf = SimpleNamespace(
        id=777,
        name="lock-test",
        state="W",
        actions=[{"id": "A", "type": "NoteAction", "name": "A", "data": {}}],
        flows=[{"id": "f", "source": "A", "target": "END"}],
    )
    fake_oper = SimpleNamespace(
        get=lambda _wid: fake_wf,
        reset=Mock(),
        start=Mock(),
        fail=Mock(),
        success=Mock(),
    )
    monkeypatch.setattr("app.chain.workflow.WorkflowOper", lambda: fake_oper)
    monkeypatch.setattr("app.chain.workflow.WorkflowExecutor", _BlockingExec)

    first_res = []
    t1 = threading.Thread(target=lambda: first_res.append(WorkflowChain.process(777)))
    t1.start()
    assert started.wait(timeout=2.0)

    second_ok, second_msg = WorkflowChain.process(777)
    assert second_ok is False
    assert "执行中" in second_msg

    release.set()
    t1.join(timeout=3.0)
    assert first_res == [(True, "")]

    # DB 已标记 state == 'R' 时也应拒绝重复执行
    fake_wf.state = "R"
    running_ok, running_msg = WorkflowChain.process(777)
    assert running_ok is False
    assert "执行中" in running_msg


# ---------------------------------------------------------------------------
# 10. WeChat / WeChatBot & 多渠道语音文件保留 (P1 + P2)
# ---------------------------------------------------------------------------


def test_wechat_token_total_seconds_news_limit_ffmpeg_timeout_and_voice_cleanup(monkeypatch, tmp_path):
    """WeChat Token 跨天应判过期；news 限 8 条；ffmpeg 超时安全返回；多渠道语音不互删源文件。"""
    wc = WeChat.__new__(WeChat)
    wc._corpid = "corp"  # pylint: disable=protected-access
    wc._appsecret = "sec"  # pylint: disable=protected-access
    wc._appid = "1001"  # pylint: disable=protected-access
    wc._token_url = "https://qyapi.weixin.qq.com/cgi-bin/gettoken?corpid={corpid}&corpsecret={corpsecret}"  # pylint: disable=protected-access
    wc._send_msg_url = "https://qyapi.weixin.qq.com/cgi-bin/message/send?access_token={access_token}"  # pylint: disable=protected-access
    wc._access_token = "old-token"  # pylint: disable=protected-access
    wc._expires_in = 7200  # pylint: disable=protected-access
    # 1 天 + 100 秒前（.seconds 仅为 100 < 7200，.total_seconds() 为 86500 >= 7200）
    wc._access_token_time = datetime.now() - timedelta(days=1, seconds=100)  # pylint: disable=protected-access

    monkeypatch.setattr(
        "app.modules.wechat.wechat.RequestUtils",
        lambda **_kw: SimpleNamespace(
            get_res=lambda _url: SimpleNamespace(json=lambda: {"errcode": 0, "access_token": "fresh-token", "expires_in": 7200})
        ),
    )
    assert wc._WeChat__get_access_token() == "fresh-token"  # pylint: disable=protected-access

    # news 图文消息上限 8 条
    posted_payloads = []
    monkeypatch.setattr(wc, "_WeChat__post_request", lambda _url, payload: posted_payloads.append(payload) or True)
    medias = [MediaInfo(title=f"M{i}", year="2025", type=MediaType.MOVIE) for i in range(12)]
    assert wc.send_medias_msg(medias) is True
    assert len(posted_payloads[-1]["news"]["articles"]) == 8

    # ffmpeg 超时处理
    voice_file = tmp_path / "voice.ogg"
    voice_file.write_bytes(b"OggS-test")
    monkeypatch.setattr(
        "app.modules.wechat.wechat.subprocess.run",
        Mock(side_effect=subprocess.TimeoutExpired(cmd=["ffmpeg"], timeout=30)),
    )
    assert WeChat._convert_voice_to_amr(str(voice_file)) is None  # pylint: disable=protected-access

    # Telegram -> WeChat 连续发送语音不互删源文件；MessageQueueManager 全部派发结束后统一清理
    tg = Telegram()
    tg._bot = Mock()  # pylint: disable=protected-access
    tg._bot.send_voice.return_value = SimpleNamespace(message_id=1, chat=SimpleNamespace(id="123"))  # pylint: disable=protected-access
    tg_res = tg.send_voice(str(voice_file), userid="123")
    assert tg_res["success"] is True
    assert voice_file.exists()

    amr_file = tmp_path / "voice.amr"
    amr_file.write_bytes(b"#!AMR\n")
    monkeypatch.setattr(wc, "_convert_voice_to_amr", lambda _p: amr_file)
    monkeypatch.setattr(wc, "_upload_temp_media", lambda _p, media_type="voice": "mid-1")
    assert wc.send_voice(str(voice_file), userid="u1") is True
    assert not amr_file.exists()
    assert voice_file.exists()

    # 通过 MessageQueueManager 派发完毕后自动清理源文件
    qm = MessageQueueManager.__new__(MessageQueueManager)
    qm.schedule_periods = []
    qm.send_callback = lambda *_a, **_kw: None
    qm._voice_ref_lock = threading.Lock()  # pylint: disable=protected-access
    qm._voice_path_refs = {}  # pylint: disable=protected-access
    qm.send_message("post_message", message=Notification(voice_path=str(voice_file)), immediately=True)
    assert not voice_file.exists()


def test_wechatbot_quotes_source_locks_send_and_resets_reconnect_attempt(monkeypatch):
    """WeChatBot 转发 URL 需编码 source、_send_raw 持锁、订阅成功后重连计数清零。"""
    bot = WeChatBot.__new__(WeChatBot)
    bot._config_name = "Bot A&B#1"  # pylint: disable=protected-access
    bot._send_lock = threading.RLock()  # pylint: disable=protected-access
    bot._acks_lock = threading.Lock()  # pylint: disable=protected-access
    bot._pending_acks = {}  # pylint: disable=protected-access
    bot._authenticated = threading.Event()  # pylint: disable=protected-access
    bot._reconnect_attempt = 5  # pylint: disable=protected-access

    bot._on_message(  # pylint: disable=protected-access
        None,
        json.dumps({"headers": {"req_id": "aibot_subscribe_1"}, "errcode": 0}),
    )
    assert bot._reconnect_attempt == 0  # pylint: disable=protected-access
    assert bot._authenticated.is_set() is True  # pylint: disable=protected-access

    called_urls = []
    done = threading.Event()

    def _fake_post(url, **_kwargs):
        called_urls.append(url)
        done.set()
        return SimpleNamespace(status_code=200)

    monkeypatch.setattr(
        "app.modules.wechat.wechatbot.RequestUtils",
        lambda **_kw: SimpleNamespace(post_res=_fake_post),
    )
    bot._forward_to_message_chain({"ok": True})  # pylint: disable=protected-access
    assert done.wait(timeout=2.0)
    assert "source=Bot%20A%26B%231" in called_urls[0]


# ---------------------------------------------------------------------------
# 11. 动作空值防护 & MessageChain 细节 (P2)
# ---------------------------------------------------------------------------


def test_filter_medias_transfer_file_and_message_chain_edge_cases(monkeypatch):
    """验证 FilterMediasAction、TransferFileAction 与 MessageChain 的空值及回调边界修复。"""
    # FilterMediasAction: vote="" 与 media.vote_average=None
    fm_action = FilterMediasAction("fm-1")
    ctx = ActionContext(
        medias=[
            schemas.MediaInfo(title="无评分片", type="电影", vote_average=None),
            schemas.MediaInfo(title="高分片", type="电影", vote_average=8.5),
        ]
    )
    out_empty_vote = fm_action.execute(1, {"vote": ""}, ctx)
    assert len(out_empty_vote.medias) == 2

    fm_action2 = FilterMediasAction("fm-2")
    out_filtered = fm_action2.execute(1, {"vote": 7.0}, ctx)
    assert [m.title for m in out_filtered.medias] == ["高分片"]

    # TransferFileAction: download.path=None 不抛 TypeError；fileitems 模式不把已移除项重新 extend 回去
    monkeypatch.setattr("app.workflow.actions.transfer_file.StorageChain", lambda: Mock())
    monkeypatch.setattr(
        "app.workflow.actions.transfer_file.TransferChain",
        lambda: SimpleNamespace(do_transfer=lambda *_a, **_kw: (True, "")),
    )
    monkeypatch.setattr(
        "app.workflow.actions.transfer_file.TransferHistoryOper",
        lambda: SimpleNamespace(get_by_src=lambda *_a, **_kw: None),
    )
    monkeypatch.setattr(TransferFileAction, "check_cache", lambda *_a, **_kw: False)
    monkeypatch.setattr(TransferFileAction, "save_cache", lambda *_a, **_kw: None)

    tf_dl = TransferFileAction("tf-dl")
    dl_ctx = ActionContext(downloads=[DownloadTask(download_id="h1", completed=True, path=None)])
    tf_dl.execute(1, {"source": "downloads"}, dl_ctx)
    assert tf_dl.success is True

    tf_files = TransferFileAction("tf-files")
    file_item = FileItem(storage="local", path="/downloads/a.mkv", name="a.mkv", type="file")
    files_ctx = ActionContext(fileitems=[file_item])
    tf_files.execute(1, {"source": "fileitems"}, files_ctx)
    assert files_ctx.fileitems == []

    # MessageChain: CALLBACK:[PLUGIN]NoPipe 不崩溃；正常插件回调注入 __mp_target_plugin_id；feedback 实例方法可调用
    mc = MessageChain.__new__(MessageChain)
    mc.eventmanager = Mock()
    mc.post_message = Mock()
    mc.edit_message = Mock()
    monkeypatch.setattr("app.chain.message.SiteChain", lambda: SimpleNamespace(handle_callback_interaction=lambda **_kw: False))
    monkeypatch.setattr("app.chain.message.SubscribeChain", lambda: SimpleNamespace(handle_callback_interaction=lambda **_kw: False))
    monkeypatch.setattr("app.chain.message.DownloadChain", lambda: SimpleNamespace(handle_callback_interaction=lambda **_kw: False))
    monkeypatch.setattr("app.chain.message.MediaInteractionChain", lambda: SimpleNamespace(handle_callback_interaction=lambda **_kw: False))

    mc._handle_callback(  # pylint: disable=protected-access
        text="CALLBACK:[PLUGIN]NoPipe",
        channel=MessageChannel.Telegram,
        source="tg",
        userid="1",
        username="u",
    )
    mc.eventmanager.send_event.assert_not_called()
    mc.post_message.assert_called_once()

    mc._handle_callback(  # pylint: disable=protected-access
        text="CALLBACK:[PLUGIN]MyPlugin|do_action",
        channel=MessageChannel.Telegram,
        source="tg",
        userid="1",
        username="u",
    )
    event_args = mc.eventmanager.send_event.call_args.args
    assert event_args[0] == EventType.MessageAction
    assert event_args[1]["plugin_id"] == "MyPlugin"
    assert event_args[1]["__mp_target_plugin_id"] == "MyPlugin"
    assert event_args[1]["text"] == "do_action"

    mc._update_interaction_message_feedback(  # pylint: disable=protected-access
        channel=MessageChannel.Telegram,
        source="tg",
        original_message_id=10,
        original_chat_id="chat-1",
        prompt="请选择",
        selected_label="选项1",
    )
    mc.edit_message.assert_called_once()

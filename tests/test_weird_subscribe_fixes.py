"""订阅核心安全、Webhook/Schema、剧集组隔离、洗版多版本与边界状态机的红队回归测试。"""

# pylint: disable=protected-access,too-many-lines

import asyncio
from datetime import datetime
import json
from threading import RLock
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock

import pytest
from fastapi import HTTPException
from pydantic import ValidationError
from sqlalchemy import create_engine
from sqlalchemy.ext.asyncio import AsyncSession, async_sessionmaker, create_async_engine
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.api.endpoints import subscribe as subscribe_endpoint
from app.chain import _subscribe_files, _subscribe_interaction, _subscribe_state
from app.chain import subscribe as subscribe_module
from app.chain.subscribe import SubscribeChain
from app.core.config import settings
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event
from app.core.metainfo import MetaInfo
from app.db import Base
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.subscribe_oper import SubscribeOper
from app.helper.interaction import SlashInteractionManager
from app.schemas.types import EventType, MediaType, MessageChannel, SystemConfigKey


def _make_subscribe(**overrides) -> Subscribe:
    """构造仅含内存字段的 Subscribe 模型实例，不依赖真实数据库会话。"""
    payload = {
        "id": 1,
        "name": "测试剧集",
        "year": "2024",
        "type": MediaType.TV.value,
        "tmdbid": 10001,
        "doubanid": None,
        "bangumiid": None,
        "anilistid": None,
        "media_source": "themoviedb",
        "media_id": "10001",
        "season": 1,
        "episode_group": None,
        "total_episode": 12,
        "start_episode": None,
        "lack_episode": 12,
        "note": [],
        "state": "R",
        "username": "admin",
        "sites": [],
        "best_version": 0,
        "best_version_full": 0,
        "current_priority": None,
        "episode_priority": {},
        "skip_library_check": 0,
        "manual_total_episode": 0,
        "filter_groups": [],
        "custom_words": None,
        "version_mode": "any",
        "version_rules": None,
        "version_progress": {},
        "last_update": None,
        "date": datetime.now().strftime("%Y-%m-%d %H:%M:%S"),
    }
    payload.update(overrides)
    return Subscribe(**payload)


def _create_memory_session():
    """创建仅包含订阅与订阅历史表的内存 SQLite 同步会话。"""
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(
        bind=engine,
        tables=[Subscribe.__table__, SubscribeHistory.__table__],
    )
    session_factory = sessionmaker(bind=engine, autocommit=False, autoflush=False)
    return engine, session_factory()


def _build_fake_request(raw_body: bytes):
    """构造仅提供异步 json() 的轻量 FastAPI Request 替身。"""

    class _FakeRequest:
        """最小请求替身对象。"""

        async def json(self):
            """解析预置原始请求字节流为 JSON 对象。"""
            return json.loads(raw_body.decode("utf-8"))

    return _FakeRequest()


# ======================================================================
# 1. 权限与安全越权彻底封堵（Bot + API）
# ======================================================================


def test_bot_subscribes_and_delete_enforce_user_and_admin_isolation(monkeypatch):
    """Bot /subscribes 与 /subscribe_delete 严禁未绑定/普通用户/伪超管越权查看或删除他人订阅。"""
    admin_name = settings.SUPERUSER
    admin_user = SimpleNamespace(
        name=admin_name, is_superuser=True, is_active=True, settings={"telegram_userid": "10001"}
    )
    bob_user = SimpleNamespace(
        name="bob", is_superuser=False, is_active=True, settings={"telegram_userid": "20002"}
    )
    fake_super = SimpleNamespace(
        name="fake_super", is_superuser=True, is_active=True, settings={"telegram_userid": "30003"}
    )
    disabled_user = SimpleNamespace(
        name="disabled", is_superuser=False, is_active=False, settings={"telegram_userid": "40004"}
    )
    all_users = [admin_user, bob_user, fake_super, disabled_user]

    class _StubUserOper:
        """基于内存用户列表的 UserOper 测试替身。"""

        def get_name(self, **kwargs):
            """按渠道 userid 查找系统用户名。"""
            for key, val in kwargs.items():
                for user in all_users:
                    if str((user.settings or {}).get(key)) == str(val):
                        return user.name
            return None

        def get_by_name(self, name: str):
            """按用户名查找用户对象。"""
            return next((u for u in all_users if u.name == name), None)

        def list(self):
            """返回全部测试用户。"""
            return list(all_users)

    sub_admin = _make_subscribe(id=101, name="管理员私密剧", username=admin_name)
    sub_bob_1 = _make_subscribe(id=201, name="Bob剧一", username="bob")
    sub_bob_2 = _make_subscribe(id=202, name="Bob剧二", username="bob")
    store = {101: sub_admin, 201: sub_bob_1, 202: sub_bob_2}
    deleted_ids = []

    class _StubSubscribeOper:
        """基于内存字典的 SubscribeOper 测试替身。"""

        def list(self):
            """返回全部订阅。"""
            return list(store.values())

        def list_by_username(self, username: str):
            """返回归属指定用户的订阅。"""
            return [sub for sub in store.values() if sub.username == username]

        def get(self, sub_id: int):
            """按主键读取订阅。"""
            return store.get(sub_id)

        def delete(self, sub_id: int):
            """记录并移除指定订阅。"""
            deleted_ids.append(sub_id)
            store.pop(sub_id, None)

    monkeypatch.setattr(_subscribe_interaction, "UserOper", _StubUserOper)
    monkeypatch.setattr(
        _subscribe_interaction, "subscribe_interaction_manager", SlashInteractionManager()
    )
    sent_messages = []
    monkeypatch.setattr(
        _subscribe_interaction,
        "update_or_post_message",
        lambda **kwargs: sent_messages.append(SimpleNamespace(**kwargs)) or True,
    )
    events = []
    stub_event_mgr = SimpleNamespace(send_event=lambda etype, data: events.append((etype, data)))
    stub_server = SimpleNamespace(sub_done_async=lambda _payload: None)

    chain = object.__new__(SubscribeChain)
    chain.post_message = lambda msg: sent_messages.append(msg)
    chain.search = Mock()
    chain.refresh = Mock()
    chain.check = Mock()

    # 1) 未绑定用户与已禁用用户全部 fail-closed（不泄露任何订阅，且明确提示未绑定）
    monkeypatch.setattr(
        _subscribe_interaction,
        "ServiceConfigHelper",
        SimpleNamespace(get_notification_configs=lambda: []),
    )
    _subscribe_interaction.remote_list(
        chain, channel=MessageChannel.Telegram, userid="99999", subscribe_oper_cls=_StubSubscribeOper
    )
    assert "管理员私密剧" not in sent_messages[-1].text
    assert "Bob剧一" not in sent_messages[-1].text
    assert "未绑定系统用户" in sent_messages[-1].text
    _subscribe_interaction.remote_delete(
        chain,
        "101",
        channel=MessageChannel.Telegram,
        userid="40004",
        subscribe_oper_cls=_StubSubscribeOper,
        event_mgr=stub_event_mgr,
        server_helper=stub_server,
    )
    assert 101 in store and not deleted_ids

    # 1b) 仅在通知渠道配置了 TELEGRAM_ADMINS / 单人私聊 CHAT_ID / WECHAT_ADMINS 而未绑定 User.settings 的管理员可正常管理全量订阅，
    #     但群组负数 CHAT_ID、已被禁用的用户及显式绑定的普通用户绝不可被渠道配置提权。
    notif_configs = [
        SimpleNamespace(
            name="tg-admin-list",
            type="telegram",
            enabled=True,
            config={"TELEGRAM_ADMINS": "77777, 88888, 20002, 40004", "TELEGRAM_CHAT_ID": "66666"},
        ),
        SimpleNamespace(
            name="tg-solo-chat",
            type="telegram",
            enabled=True,
            config={"TELEGRAM_ADMINS": "", "TELEGRAM_CHAT_ID": "55555"},
        ),
        SimpleNamespace(
            name="tg-group-chat",
            type="telegram",
            enabled=True,
            config={"TELEGRAM_ADMINS": "", "TELEGRAM_CHAT_ID": "-100123456"},
        ),
        SimpleNamespace(
            name="wx-main",
            type="wechat",
            enabled=True,
            config={"WECHAT_ADMINS": "wx_admin_1"},
        ),
    ]
    monkeypatch.setattr(
        _subscribe_interaction,
        "ServiceConfigHelper",
        SimpleNamespace(get_notification_configs=lambda: notif_configs),
    )
    # 命中 TELEGRAM_ADMINS 的未绑定管理员可见全部订阅并拥有刷新按钮
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Telegram,
        userid="77777",
        source="tg-admin-list",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    tg_admin_msg = sent_messages[-1]
    assert "管理员私密剧" in tg_admin_msg.text and "Bob剧一" in tg_admin_msg.text
    tg_admin_cbs = [btn["callback_data"] for row in (tg_admin_msg.buttons or []) for btn in row]
    assert any(cb.endswith(":refresh") for cb in tg_admin_cbs)
    assert any(cb.endswith(":metadata") for cb in tg_admin_cbs)

    # 配置了 TELEGRAM_ADMINS 时，未在名单里的 CHAT_ID (66666) 不得越权
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Telegram,
        userid="66666",
        source="tg-admin-list",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    assert "未绑定系统用户" in sent_messages[-1].text

    # 未配置 TELEGRAM_ADMINS 时的单人私聊正数 CHAT_ID (55555) 可正常管理全部订阅
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Telegram,
        userid="55555",
        source="tg-solo-chat",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    assert "管理员私密剧" in sent_messages[-1].text and "Bob剧一" in sent_messages[-1].text

    # 负数群组 CHAT_ID 不得放行
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Telegram,
        userid="-100123456",
        source="tg-group-chat",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    assert "未绑定系统用户" in sent_messages[-1].text

    # 企业微信 WECHAT_ADMINS 同样兼容
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Wechat,
        userid="wx_admin_1",
        source="wx-main",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    assert "管理员私密剧" in sent_messages[-1].text

    # 已禁用账号 (40004) 与已绑定普通账号 bob (20002) 即使出现在 TELEGRAM_ADMINS 中也不得提权
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Telegram,
        userid="40004",
        source="tg-admin-list",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    assert "未绑定系统用户" in sent_messages[-1].text
    _subscribe_interaction.remote_list(
        chain,
        channel=MessageChannel.Telegram,
        userid="20002",
        source="tg-admin-list",
        subscribe_oper_cls=_StubSubscribeOper,
    )
    assert "Bob剧一" in sent_messages[-1].text and "管理员私密剧" not in sent_messages[-1].text

    # 恢复默认空通知渠道配置以继续验证系统绑定账号隔离逻辑
    monkeypatch.setattr(
        _subscribe_interaction,
        "ServiceConfigHelper",
        SimpleNamespace(get_notification_configs=lambda: []),
    )

    # 2) 普通用户 bob 仅见自己的订阅，严禁看到或删除管理员订阅，且隐藏刷新按钮
    _subscribe_interaction.remote_list(
        chain, channel=MessageChannel.Telegram, userid="20002", subscribe_oper_cls=_StubSubscribeOper
    )
    bob_msg = sent_messages[-1]
    assert "Bob剧一" in bob_msg.text and "管理员私密剧" not in bob_msg.text
    flat_callbacks = [btn["callback_data"] for row in (bob_msg.buttons or []) for btn in row]
    assert not any(cb.endswith(":refresh") or cb.endswith(":refresh_meta") for cb in flat_callbacks)

    # 3) 伪超管 fake_super（非 canonical SUPERUSER）也绝无全局管理员权限
    _subscribe_interaction.remote_delete(
        chain,
        "101",
        channel=MessageChannel.Telegram,
        userid="30003",
        subscribe_oper_cls=_StubSubscribeOper,
        event_mgr=stub_event_mgr,
        server_helper=stub_server,
    )
    assert 101 in store and not deleted_ids

    # 4) 普通用户 bob 混传“缺失ID + 管理员ID + 本人ID”，只删本人，且不因缺失 ID 中断后续删除
    _subscribe_interaction.remote_delete(
        chain,
        "9999 101 201 202",
        channel=MessageChannel.Telegram,
        userid="20002",
        subscribe_oper_cls=_StubSubscribeOper,
        event_mgr=stub_event_mgr,
        server_helper=stub_server,
    )
    assert deleted_ids == [201, 202]
    assert 101 in store

    # 5) awaiting_input == "search" 时输入 "搜索 all" 正确搜索用户本人全部订阅不误报
    store[203] = _make_subscribe(id=203, name="Bob新剧", username="bob")
    session = _subscribe_interaction.subscribe_interaction_manager.create_or_replace(
        user_id="20002",
        command="/subscribes",
        channel=MessageChannel.Telegram,
        source="tg",
        username="bob",
    )
    session.payload = {"page": 1, "awaiting_input": "search"}
    handled = _subscribe_interaction.handle_text_interaction(
        chain,
        channel=MessageChannel.Telegram,
        source="tg",
        userid="20002",
        username="bob",
        text="搜索 all",
        subscribe_oper_cls=_StubSubscribeOper,
        event_mgr=stub_event_mgr,
        server_helper=stub_server,
    )
    assert handled is True
    chain.search.assert_called_once_with(sid=203, manual=True)

    # 6) 普通用户尝试直接发管理员刷新文本或回调均被阻断
    session2 = _subscribe_interaction.subscribe_interaction_manager.create_or_replace(
        user_id="20002",
        command="/subscribes",
        channel=MessageChannel.Telegram,
        source="tg",
        username="bob",
    )
    session2.payload = {"page": 1, "awaiting_input": None}
    _subscribe_interaction.handle_text_interaction(
        chain,
        channel=MessageChannel.Telegram,
        source="tg",
        userid="20002",
        username="bob",
        text="刷新",
        subscribe_oper_cls=_StubSubscribeOper,
        event_mgr=stub_event_mgr,
        server_helper=stub_server,
    )
    chain.refresh.assert_not_called()

    # 7) 规范超级管理员可查看并删除管理员订阅
    _subscribe_interaction.remote_delete(
        chain,
        "101",
        channel=MessageChannel.Telegram,
        userid="10001",
        subscribe_oper_cls=_StubSubscribeOper,
        event_mgr=stub_event_mgr,
        server_helper=stub_server,
    )
    assert 101 not in store and 101 in deleted_ids


def test_api_subscribe_auth_hardening_and_fork_reporting(monkeypatch):
    """验证 /follow 管理员鉴权、/popular|/shares 活用户依赖、统一超管判定、POST 裁剪与 /fork 上报。"""
    # 1) 路由依赖检查：/follow 必须走管理员鉴权，/popular|/shares|/share/statistics 必须走活跃用户鉴权
    route_deps = {}
    for route in subscribe_endpoint.router.routes:
        if getattr(route, "dependant", None):
            route_deps[(route.path, tuple(sorted(route.methods or [])))] = [
                dep.call for dep in route.dependant.dependencies
            ]
    assert subscribe_endpoint.get_current_admin_async in route_deps[("/follow", ("GET",))]
    assert subscribe_endpoint.get_current_active_user_async in route_deps[("/popular", ("GET",))]
    assert subscribe_endpoint.get_current_active_user_async in route_deps[("/shares", ("GET",))]
    assert (
        subscribe_endpoint.get_current_active_user_async
        in route_deps[("/share/statistics", ("GET",))]
    )

    # 2) 统一超管口径：非 canonical 超级用户（name != settings.SUPERUSER）或被禁用账号不得越权
    admin_sub = _make_subscribe(id=10, username=settings.SUPERUSER)
    fake_super = SimpleNamespace(name="fake_super", is_superuser=True, is_active=True)
    disabled_admin = SimpleNamespace(name=settings.SUPERUSER, is_superuser=True, is_active=False)
    real_admin = SimpleNamespace(name=settings.SUPERUSER, is_superuser=True, is_active=True)
    assert subscribe_endpoint._is_canonical_admin(fake_super) is False
    assert subscribe_endpoint._is_canonical_admin(disabled_admin) is False
    assert subscribe_endpoint._is_canonical_admin(real_admin) is True
    assert subscribe_endpoint.can_access_subscribe(admin_sub, fake_super) is False
    assert subscribe_endpoint.can_access_subscribe(admin_sub, disabled_admin) is False
    assert subscribe_endpoint.can_access_subscribe(admin_sub, real_admin) is True

    # 3) POST / 普通用户与 fake_super 均不可注入 total_episode / start_episode / best_version 等特权字段
    for non_admin in (
        SimpleNamespace(name="alice", is_superuser=False, is_active=True),
        fake_super,
    ):
        _, _, _, payload = _subscribe_state.prepare_create_subscribe_payload(
            schemas.Subscribe(
                name="测试剧",
                type=MediaType.TV.value,
                tmdbid=1001,
                season=1,
                total_episode=999,
                start_episode=500,
                best_version=1,
                best_version_full=1,
            ),
            is_superuser=subscribe_endpoint._is_canonical_admin(non_admin),
            username=non_admin.name,
        )
        for field in ("total_episode", "start_episode", "best_version", "best_version_full"):
            assert field not in payload

    # 4) POST /fork 复用已存在订阅时不重复上报 async_sub_fork；新建且 id=None 也不上报；真实新建上报一次
    fork_calls = []

    async def _fake_async_sub_fork(share_id):
        fork_calls.append(share_id)

    monkeypatch.setattr(subscribe_endpoint.MoviePilotServerHelper, "async_sub_fork", _fake_async_sub_fork)

    async def _fake_async_add_existed(*_args, **kwargs):
        meta = kwargs.get("_result_meta")
        if isinstance(meta, dict):
            meta["created"] = False
            meta["existed"] = True
        return 88, "订阅已存在"

    async def _fake_async_add_created(*_args, **kwargs):
        meta = kwargs.get("_result_meta")
        if isinstance(meta, dict):
            meta["created"] = True
            meta["existed"] = False
        return 89, "添加订阅成功"

    monkeypatch.setattr(
        subscribe_endpoint.SubscribeChain,
        "async_add",
        _fake_async_add_existed,
    )
    resp_existed = asyncio.run(
        subscribe_endpoint.subscribe_fork(
            sub=schemas.SubscribeShare(id=501, name="共享片", type=MediaType.MOVIE.value, tmdbid=11),
            current_user=real_admin,
        )
    )
    assert resp_existed.success is True
    assert fork_calls == []

    monkeypatch.setattr(
        subscribe_endpoint.SubscribeChain,
        "async_add",
        _fake_async_add_created,
    )
    resp_no_share_id = asyncio.run(
        subscribe_endpoint.subscribe_fork(
            sub=schemas.SubscribeShare(id=None, name="无ID共享", type=MediaType.MOVIE.value, tmdbid=12),
            current_user=real_admin,
        )
    )
    assert resp_no_share_id.success is True
    assert fork_calls == []

    resp_created = asyncio.run(
        subscribe_endpoint.subscribe_fork(
            sub=schemas.SubscribeShare(id=502, name="正常共享", type=MediaType.MOVIE.value, tmdbid=13),
            current_user=real_admin,
        )
    )
    assert resp_created.success is True
    assert fork_calls == [502]


# ======================================================================
# 2. Webhook 500 防御 & Schema 正则/ReDoS/UP-22 校验
# ======================================================================


@pytest.mark.parametrize(
    "raw_body, expected_status",
    [
        (b"", 400),
        (b"{bad json", 400),
        (b"[1, 2, 3]", 422),
        (b'"hello"', 422),
        (b'{"notification_type":"MEDIA_APPROVED","subject":"Test","media":"bad"}', 422),
        (
            b'{"notification_type":"MEDIA_APPROVED","subject":"Test",'
            b'"media":{"media_type":"movie","tmdbId":100},"extra":"bad"}',
            422,
        ),
        (
            b'{"notification_type":"MEDIA_APPROVED","subject":"Test",'
            b'"media":{"media_type":"tv","tmdbId":100},"extra":[null]}',
            422,
        ),
    ],
)
def test_seerr_webhook_rejects_malformed_payloads_without_500(
    monkeypatch, raw_body, expected_status
):
    """POST /seerr 对非法 JSON、非 dict 与坏 media/extra 返回 400/422 绝不 500。"""
    monkeypatch.setattr(settings, "API_TOKEN", "test-seerr-token")
    bg = SimpleNamespace(add_task=Mock())
    with pytest.raises(HTTPException) as exc_info:
        asyncio.run(
            subscribe_endpoint.seerr_subscribe(
                request=_build_fake_request(raw_body),
                background_tasks=bg,
                authorization="test-seerr-token",
            )
        )
    assert exc_info.value.status_code == expected_status
    bg.add_task.assert_not_called()


def test_seerr_webhook_rejects_blank_seasons_without_silent_success(monkeypatch):
    """POST /seerr 收到空 seasons 时明确返回 success=False 且不派发任务。"""
    monkeypatch.setattr(settings, "API_TOKEN", "test-seerr-token")
    bg = SimpleNamespace(add_task=Mock())
    raw = (
        b'{"notification_type":"MEDIA_APPROVED","subject":"Test",'
        b'"media":{"media_type":"tv","tmdbId":100},'
        b'"extra":[{"name":"Requested Seasons","value":" , "}]}'
    )
    resp = asyncio.run(
        subscribe_endpoint.seerr_subscribe(
            request=_build_fake_request(raw),
            background_tasks=bg,
            authorization="test-seerr-token",
        )
    )
    assert resp.success is False
    bg.add_task.assert_not_called()


def test_seerr_webhook_case_insensitive_media_type_and_season_dedup():
    """Seerr 解析兼容大小写 media_type（Movie/MOVIE/TV）并对重复 seasons 保序去重。"""
    ok_movie, err_movie, tasks_movie = _subscribe_state.parse_seerr_subscribe_requests(
        {
            "notification_type": "MEDIA_APPROVED",
            "subject": "Inception",
            "media": {"media_type": "MOVIE", "tmdbId": "27205"},
        },
        username="seerr",
    )
    assert ok_movie is True and err_movie is None
    assert len(tasks_movie) == 1
    assert tasks_movie[0]["mtype"] == MediaType.MOVIE and tasks_movie[0]["season"] is None

    ok_tv, err_tv, tasks_tv = _subscribe_state.parse_seerr_subscribe_requests(
        {
            "notification_type": "MEDIA_AUTO_APPROVED",
            "subject": "Frieren",
            "media": {"media_type": "Tv", "tmdbId": 209867},
            "extra": [{"name": "Requested Seasons", "value": "2, 1, 2, 3, 1"}],
        },
        username="seerr",
    )
    assert ok_tv is True and err_tv is None
    assert [task["season"] for task in tasks_tv] == [2, 1, 3]


def test_schema_regex_redos_empty_branch_up22_and_version_skip_library():
    """验证 Schema 非法正则/ReDoS 拒绝、空分支清理、UP-22 空串归一化及版本级 skip_library_check。"""
    # 1) 非法正则与 ReDoS 嵌套量词全部被拒绝（422）
    for bad_pattern in ("[unclosed", "(a+)+$", "(a|aa)+$", "([a-zA-Z]+)*$", "a{1,50000}"):
        with pytest.raises(ValidationError):
            schemas.Subscribe(include=bad_pattern)
        with pytest.raises(ValidationError):
            schemas.SubscribeVersionSettings(exclude=bad_pattern)
        with pytest.raises(ValidationError):
            schemas.SubscribeShare(quality=bad_pattern)
        with pytest.raises(ValidationError):
            schemas.SubscribeVersionRule(id="v1", name="版1", release_group=bad_pattern)

    # 2) 空分支 a||b 清理为 a|b，纯空分支 ||| 归为 None
    cleaned = schemas.Subscribe(include="1080p||2160p|", exclude="|||")
    assert cleaned.include == "1080p|2160p"
    assert cleaned.exclude is None

    # 3) [UP-22] 可清空可选字段传入 "" 归一化为 None
    normalized = schemas.Subscribe(
        name="测试",
        year="",
        keyword="",
        tmdbid="",
        season="",
        total_episode="",
        start_episode="",
        episode_group="   ",
        include="",
        exclude="",
        quality="",
        resolution="",
        effect="",
        save_path="",
        downloader="",
        custom_words="",
        media_category="",
        sites="",
        filter_groups="",
    )
    assert normalized.year is None
    assert normalized.keyword is None
    assert normalized.tmdbid is None
    assert normalized.season is None
    assert normalized.total_episode is None
    assert normalized.start_episode is None
    assert normalized.episode_group is None
    assert normalized.include is None
    assert normalized.save_path is None
    assert normalized.sites == []
    assert normalized.filter_groups == []

    # 4) SubscribeVersionSettings 支持 skip_library_check=1 与空串归 None
    v_settings = schemas.SubscribeVersionSettings(
        skip_library_check=1,
        include="HDR||DV",
        exclude="",
        total_episode="",
    )
    assert v_settings.skip_library_check == 1
    assert v_settings.include == "HDR|DV"
    assert v_settings.exclude is None
    assert v_settings.total_episode is None


# ======================================================================
# 3. episode_group 4 处隔离 & 非 TMDB 短片名 & title=None & UP-15a / 跨用户隔离
# ======================================================================


def test_episode_group_four_way_isolation_and_db_get_by(monkeypatch):
    """验证 TransferComplete、TransferFailed、下载历史过滤、Subscribe.get_by 与反查 4 处剧集组隔离。"""
    # 1) 数据库 Subscribe.get_by + SubscribeOper.get_by + get_subscribe_by_source
    engine, session = _create_memory_session()
    try:
        sub_default = _make_subscribe(id=None, name="海贼王", tmdbid=37854, season=1, episode_group=None)
        sub_group = _make_subscribe(
            id=None, name="海贼王", tmdbid=37854, season=1, episode_group="grp_abs_1"
        )
        session.add_all([sub_default, sub_group])
        session.commit()

        oper = SubscribeOper(session)
        got_default = oper.get_by(
            type=MediaType.TV.value, tmdbid=37854, season=1, episode_group=None
        )
        got_group = oper.get_by(
            type=MediaType.TV.value, tmdbid=37854, season=1, episode_group="grp_abs_1"
        )
        assert got_default is not None and got_default.id == sub_default.id
        assert got_group is not None and got_group.id == sub_group.id

        chain = object.__new__(SubscribeChain)
        monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
        src_group = SubscribeChain.get_subscribe_source_keyword(sub_group)
        src_default = SubscribeChain.get_subscribe_source_keyword(sub_default)
        assert chain.get_subscribe_by_source(src_group).id == sub_group.id
        assert chain.get_subscribe_by_source(src_default).id == sub_default.id
    finally:
        session.close()
        engine.dispose()

    # 2) download_history_matches_subscribe 严格按 subscribe_id 与 episode_group 隔离
    s_default = _make_subscribe(id=11, tmdbid=37854, season=1, episode_group=None)
    s_group = _make_subscribe(id=12, tmdbid=37854, season=1, episode_group="grp_abs_1")
    hist_default = SimpleNamespace(
        subscribe_id=11,
        type=MediaType.TV.value,
        tmdbid=37854,
        episode_group=None,
        seasons="S01",
        episodes="E05",
    )
    hist_no_sub_id = SimpleNamespace(
        subscribe_id=None,
        type=MediaType.TV.value,
        tmdbid=37854,
        episode_group=None,
        seasons="S01",
        episodes="E05",
    )
    assert _subscribe_state.download_history_matches_subscribe(hist_default, s_default) is True
    assert _subscribe_state.download_history_matches_subscribe(hist_default, s_group) is False
    assert _subscribe_state.download_history_matches_subscribe(hist_no_sub_id, s_group) is False

    # 3) check_transfer_complete：默认季 S01E05 不得污染 episode_group="grp_abs_1"
    s_default_tc = _make_subscribe(id=21, tmdbid=37854, season=1, total_episode=12, lack_episode=12, note=[])
    s_group_tc = _make_subscribe(
        id=22, tmdbid=37854, season=1, episode_group="grp_abs_1", total_episode=12, lack_episode=12, note=[]
    )
    tc_updates = []
    tc_oper = SimpleNamespace(
        list=lambda _states=None: [s_default_tc, s_group_tc],
        get=lambda sid: {21: s_default_tc, 22: s_group_tc}.get(sid),
        update=lambda sid, payload: tc_updates.append((sid, payload)),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: tc_oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))
    tc_chain = object.__new__(SubscribeChain)
    tc_chain._rlock = RLock()
    tc_chain.check_transfer_complete(
        Event(
            EventType.TransferComplete,
            {
                "mediainfo": MediaInfo(
                    type=MediaType.TV, title="海贼王", tmdb_id=37854, episode_group=None
                ),
                "meta": MetaInfo("One.Piece.S01E05.1080p.mkv"),
                "transferinfo": SimpleNamespace(success=True),
            },
        )
    )
    assert [sid for sid, _ in tc_updates] == [21]
    assert s_default_tc.note == [5]
    assert s_group_tc.note == []

    # 4) check_transfer_failed：默认季 S01E05 整理失败只回滚默认季订阅，绝不波及剧集组订阅
    s_default_tf = _make_subscribe(id=31, tmdbid=37854, season=1, total_episode=12, lack_episode=11, note=[5])
    s_group_tf = _make_subscribe(
        id=32, tmdbid=37854, season=1, episode_group="grp_abs_1", total_episode=12, lack_episode=11, note=[5]
    )
    tf_updates = []
    tf_oper = SimpleNamespace(
        list=lambda _states=None: [s_default_tf, s_group_tf],
        get=lambda sid: {31: s_default_tf, 32: s_group_tf}.get(sid),
        update=lambda sid, payload: tf_updates.append((sid, payload)),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: tf_oper)
    tc_chain.check_transfer_failed(
        Event(
            EventType.TransferFailed,
            {
                "mediainfo": MediaInfo(
                    type=MediaType.TV, title="海贼王", tmdb_id=37854, episode_group=None
                ),
                "meta": MetaInfo("One.Piece.S01E05.1080p.mkv"),
                "transferinfo": SimpleNamespace(success=False, message="disk full"),
            },
        )
    )
    assert [sid for sid, _ in tf_updates] == [31]
    assert s_default_tf.note == []
    assert s_group_tf.note == [5]


def test_title_none_fallback_short_non_tmdb_titles_and_cross_source_user_dedup():
    """验证 title=None 回退不崩 IntegrityError、短片名保留且无 {name} 残影、UP-15a 跨源查重与跨用户隔离。"""
    # 1) 非 TMDB 短片名/纯数字/首方括号不清空标题（即便 MetaInfo 返回空串也能回退保留原标题）
    for raw_title in ("1917", "300", "9", "X", "[Oshi no Ko]", "[]"):
        resolved_name, _ = _subscribe_state.split_non_tmdb_title_and_season(
            raw_title, None, doubanid="123456"
        )
        assert resolved_name and resolved_name.strip()
        if raw_title in ("1917", "300", "9", "X", "[]"):
            assert resolved_name == raw_title
        media = MediaInfo(type=MediaType.MOVIE, title=raw_title, source="douban", douban_id="123456")
        _subscribe_state.normalize_recognized_media(media, None)
        assert media.title and media.title.strip()

    # 2) save_path 中的 {name} 模板安全替换，即使 media_name 为空也绝不残留 "{name}"
    chain = object.__new__(SubscribeChain)
    chain._SubscribeChain__get_default_subscribe_config = Mock(
        side_effect=lambda _mtype, key: "/downloads/{name}" if key == "save_path" else None
    )
    rendered = chain._SubscribeChain__get_default_kwargs(
        MediaType.MOVIE, category_rule=None, media_name="1917 (2019)"
    )
    assert rendered["save_path"] == "/downloads/1917 (2019)"
    rendered_empty = chain._SubscribeChain__get_default_kwargs(
        MediaType.MOVIE, category_rule=None, media_name=""
    )
    assert "{name}" not in (rendered_empty.get("save_path") or "")

    # 3) 内存 SQLite 实库验证 title=None、跨源主身份查重（UP-15a）及普通用户不锁死管理员新建
    engine, session = _create_memory_session()
    try:
        oper = SubscribeOper(session)
        sid1, msg1 = oper.add(
            MediaInfo(
                type=MediaType.MOVIE,
                title=None,
                original_title="Obscure Indie Film",
                tmdb_id=90002,
            ),
            username="admin",
        )
        assert sid1 is not None and msg1 == "新增订阅成功"
        saved = oper.get(sid1)
        assert saved.name == "Obscure Indie Film"

        # title 与 original_title 均为空时不抛 IntegrityError
        sid2, _ = oper.add(
            MediaInfo(type=MediaType.MOVIE, title=None, original_title=None, tmdb_id=90003),
            username="admin",
        )
        assert sid2 is not None and oper.get(sid2).name == ""

        # [UP-15a] 跨源查重：写入 TMDB+Bangumi 双绑记录后，仅凭 Bangumi ID 即可检出重复
        sid_bgm, _ = oper.add(
            MediaInfo(
                type=MediaType.TV,
                title="葬送的芙莉莲",
                tmdb_id=209867,
                bangumi_id=400602,
            ),
            season=1,
            username="admin",
        )
        assert sid_bgm is not None
        assert oper.exists(bangumiid=400602, season=1, mtype=MediaType.TV.value) is True
        # 显式不同 TMDB ID 冲突不误判重复
        assert (
            oper.exists(tmdbid=999999, bangumiid=400602, season=1, mtype=MediaType.TV.value)
            is False
        )

        # 普通用户 alice 抢先订阅某剧后，管理员（owner_scope=False）新建同剧不被 alice 锁死
        alice_sid, _ = oper.add(
            MediaInfo(type=MediaType.TV, title="热门新番", tmdb_id=55555),
            season=1,
            username="alice",
            owner_scope=True,
        )
        assert alice_sid is not None
        admin_sid, admin_msg = oper.add(
            MediaInfo(type=MediaType.TV, title="热门新番", tmdb_id=55555),
            season=1,
            username=settings.SUPERUSER,
            owner_scope=False,
        )
        assert admin_sid is not None and admin_sid != alice_sid and admin_msg == "新增订阅成功"
        # 管理员再次新建同剧才判重复
        dup_sid, dup_msg = oper.add(
            MediaInfo(type=MediaType.TV, title="热门新番", tmdb_id=55555),
            season=1,
            username=settings.SUPERUSER,
            owner_scope=False,
        )
        assert dup_sid == admin_sid and dup_msg == "订阅已存在"
    finally:
        session.close()
        engine.dispose()


# ======================================================================
# 4. 洗版、多版本与状态机 P0/P1 全清
# ======================================================================


def test_up03_filter_rule_group_split_for_episode_vs_full_best_version():
    """[UP-03] 分集洗版未下载新集走普通规则组、已下载升级集走洗版规则组；全集洗版始终洗版规则组。"""
    fake_cfg = SimpleNamespace(
        get=lambda key: (
            ["普通规则组"]
            if key == SystemConfigKey.SubscribeFilterRuleGroups
            else ["洗版规则组"]
            if key == SystemConfigKey.BestVersionFilterRuleGroups
            else []
        )
    )
    ep_best = _make_subscribe(
        best_version=1,
        best_version_full=0,
        filter_groups=[],
        note=[1, 2],
        episode_priority={"1": 50, "2": 60},
    )
    # 未下载的新集 E03 -> 普通规则组
    assert (
        SubscribeChain._resolve_filter_rule_groups(
            ep_best, systemconfig=fake_cfg, candidate_episodes=[3]
        )
        == ["普通规则组"]
    )
    # 已下载的升级集 E01 -> 洗版规则组
    assert (
        SubscribeChain._resolve_filter_rule_groups(
            ep_best, systemconfig=fake_cfg, candidate_episodes=[1]
        )
        == ["洗版规则组"]
    )
    # 混合新集+旧集整包（包含 E03 新集）-> 允许按普通规则组避免漏下新集
    assert (
        SubscribeChain._resolve_filter_rule_groups(
            ep_best, systemconfig=fake_cfg, candidate_episodes=[1, 2, 3]
        )
        == ["普通规则组"]
    )

    # 全集洗版（即使仅设 best_version_full=1）始终走洗版规则组
    full_best = _make_subscribe(best_version=0, best_version_full=1, filter_groups=[], note=[])
    assert (
        SubscribeChain._resolve_filter_rule_groups(
            full_best, systemconfig=fake_cfg, candidate_episodes=[3]
        )
        == ["洗版规则组"]
    )


def test_up04a_match_title_recheck_and_custom_words_passthrough(monkeypatch):
    """[UP-04a] 无显式 ID 标签预识别冲突放行标题复核，custom_words 查原始标题并透传 filter_torrents。"""
    subscribe = _make_subscribe(
        id=71,
        name="葬送的芙莉莲",
        year="2023",
        type=MediaType.TV.value,
        tmdbid=209867,
        season=1,
        total_episode=12,
        lack_episode=12,
        custom_words="RAW_ALIAS => Frieren",
    )
    target_media = MediaInfo(
        type=MediaType.TV, title="葬送的芙莉莲", year="2023", tmdb_id=209867
    )
    # 预识别误判成了另一部不同类型/ID 的电影，且 meta 无显式 ID 标签
    wrong_pre_media = MediaInfo(type=MediaType.MOVIE, title="同名电影", year="2023", tmdb_id=999999)
    # 模拟全局词改写了 org_string，但原始 torrent_info.title 含订阅 custom_words
    ctx_recheck = Context(
        meta_info=SimpleNamespace(
            type=MediaType.MOVIE,
            org_string="GlobalRewritten S01E01",
            begin_season=1,
            season_list=[1],
            episode_list=[1],
            tmdbid=None,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
        ),
        media_info=wrong_pre_media,
        torrent_info=TorrentInfo(
            title="RAW_ALIAS S01E01 1080p",
            description="第1集",
            site=1,
            site_name="TestSite",
        ),
    )
    # 带显式冲突 [tmdbid=888888] 的候选必须被拦截，不得通过标题复核
    ctx_explicit_conflict = Context(
        meta_info=SimpleNamespace(
            type=MediaType.TV,
            org_string="Frieren [tmdbid=888888] S01E02",
            begin_season=1,
            season_list=[1],
            episode_list=[2],
            tmdbid=888888,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
        ),
        media_info=MediaInfo(type=MediaType.TV, title="冲突剧", tmdb_id=888888),
        torrent_info=TorrentInfo(
            title="Frieren [tmdbid=888888] S01E02 1080p",
            description="",
            site=1,
            site_name="TestSite",
        ),
    )

    filter_calls = []
    downloaded = []
    oper = SimpleNamespace(
        list=lambda _states=None: [subscribe],
        get=lambda _sid: subscribe,
        update=lambda _sid, _data: None,
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(
        subscribe_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: []),
    )
    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=lambda *_args, **_kwargs: wrong_pre_media),
    )
    monkeypatch.setattr(
        subscribe_module.TorrentHelper,
        "match_torrent",
        staticmethod(lambda **_kwargs: True),
    )
    monkeypatch.setattr(
        subscribe_module.TorrentHelper,
        "filter_torrent",
        lambda self, **_kwargs: True,
    )
    monkeypatch.setattr(
        subscribe_module.WordsMatcher,
        "prepare",
        lambda self, text, custom_words=None: (
            (text.replace("RAW_ALIAS", "Frieren"), ["RAW_ALIAS => Frieren"])
            if "RAW_ALIAS" in (text or "") and custom_words
            else (text, [])
        ),
    )
    monkeypatch.setattr(
        subscribe_module,
        "MetaInfo",
        lambda title, subtitle=None, custom_words=None: SimpleNamespace(
            type=MediaType.TV,
            org_string=title,
            begin_season=1,
            season_list=[1],
            episode_list=[1],
            tmdbid=None,
            doubanid=None,
            bangumiid=None,
            anilistid=None,
        ),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    chain.recognize_media = lambda **_kwargs: target_media
    chain.check_and_handle_existing_media = lambda **_kwargs: (
        False,
        {
            "tmdb:209867": {
                1: schemas.NotExistMediaInfo(season=1, episodes=[1, 2], total_episode=12)
            }
        },
    )
    chain.get_sub_sites = lambda _sub: []
    chain.filter_torrents = (
        lambda rule_groups, torrent_list, mediainfo=None, custom_words=None: (
            filter_calls.append(custom_words) or list(torrent_list)
        )
    )
    chain._download_for_subscribe = (
        lambda **kwargs: (downloaded.extend(kwargs["contexts"]) or [], kwargs["no_exists"])
    )
    chain._finalize_download_outcome = lambda **_kwargs: None

    chain.match({"test.site": [ctx_recheck, ctx_explicit_conflict]})

    # 仅无显式 ID 冲突的 ctx_recheck 放行成功，显式 ID 冲突的 ctx_explicit_conflict 被拒
    assert len(downloaded) == 1
    assert downloaded[0].torrent_info.title == "RAW_ALIAS S01E01 1080p"
    assert filter_calls == [["RAW_ALIAS => Frieren"]]


def test_m1_p0_full_best_version_rollback_and_no_collateral_sibling_rollback():
    """[M1 P0] 全集洗版 TransferFailed 清空 current_priority 防复活；无 version_rule_id 拒绝连坐兄弟版本。"""
    media = MediaInfo(type=MediaType.TV, title="洗版测试", tmdb_id=10001)

    # 1) 单订阅全集洗版
    single_full = _make_subscribe(
        best_version=1,
        best_version_full=1,
        total_episode=12,
        lack_episode=0,
        note=list(range(1, 13)),
        current_priority=100,
    )
    upd, rolled = _subscribe_state.compute_transfer_failed_single_rollback(
        single_full, media, {1}
    )
    assert rolled == [1]
    assert upd["current_priority"] is None
    assert upd["lack_episode"] == 1
    for key, val in upd.items():
        setattr(single_full, key, val)
    assert _subscribe_state.is_subscribe_complete(single_full) is False

    # 2) 多版本：全集洗版 v4 指定 version_rule_id 精准清 current_priority=None
    multi = _make_subscribe(
        total_episode=12,
        version_rules=[
            {"id": "v1", "name": "组A", "enabled": True, "release_group": "GroupA", "settings": {}},
            {
                "id": "v4",
                "name": "全集洗版",
                "enabled": True,
                "release_group": "GroupB",
                "settings": {"best_version": 1, "best_version_full": 1},
            },
        ],
        version_progress={
            "v1": {"note": [1, 5], "lack_episode": 10, "completed": False},
            "v4": {
                "note": list(range(1, 13)),
                "lack_episode": 0,
                "current_priority": 100,
                "completed": True,
            },
        },
    )
    vp_v4, rolled_v4 = _subscribe_state.compute_transfer_failed_version_rollback(
        multi, media, {1}, target_version_rule_id="v4"
    )
    assert rolled_v4 == {"v4": [1]}
    assert vp_v4["v4"]["current_priority"] is None
    assert vp_v4["v4"]["completed"] is False
    assert vp_v4["v4"]["lack_episode"] == 1
    assert vp_v4["v1"]["note"] == [1, 5]

    # 3) 无 version_rule_id 且 E05 同时命中 v1 与 v4 且无 meta 制作组可区分 -> 拒绝连坐回滚
    vp_ambig, rolled_ambig = _subscribe_state.compute_transfer_failed_version_rollback(
        multi, media, {5}, target_version_rule_id=None
    )
    assert vp_ambig is None and rolled_ambig == {}

    # 4) 无 version_rule_id 但 meta.resource_team 可唯一归属 v1 -> 仅回滚 v1，不动 v4
    vp_narrow, rolled_narrow = _subscribe_state.compute_transfer_failed_version_rollback(
        multi,
        media,
        {5},
        target_version_rule_id=None,
        meta=SimpleNamespace(resource_team="GroupA", org_string="Show S01E05-GroupA"),
    )
    assert rolled_narrow == {"v1": [5]}
    assert 5 not in vp_narrow["v1"]["note"]
    assert 5 in vp_narrow["v4"]["note"]


def test_m5_p0_paused_state_blocks_manual_search_force_search_and_archive(monkeypatch):
    """[M5 P0] state='S' 暂停态订阅全面阻断 search(manual=True)、force-search、GET /search 与归档删除。"""
    paused_sub = _make_subscribe(id=66, state="S", lack_episode=0, note=list(range(1, 13)))
    oper = Mock()
    oper.get.return_value = paused_sub
    oper.list.return_value = [paused_sub]
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    chain.messagehelper = Mock()
    chain.recognize_media = Mock()
    chain.search(sid=66, state=None, manual=True)
    chain.recognize_media.assert_not_called()

    # __finish_subscribe 拒绝归档暂停态订阅
    finished = chain._SubscribeChain__finish_subscribe(
        paused_sub,
        MediaInfo(type=MediaType.TV, title="测试剧集", tmdb_id=10001),
        MetaInfo("测试剧集 S01"),
    )
    assert finished is False
    oper.complete.assert_not_called()

    # 真实内存 SQLite 验证 SubscribeOper.complete 与 async_complete 均拒绝归档 state="S"
    engine, session = _create_memory_session()
    try:
        db_sub = _make_subscribe(id=None, state="S", tmdbid=77701, name="暂停剧")
        session.add(db_sub)
        session.commit()
        db_oper = SubscribeOper(session)
        assert db_oper.complete(db_sub.id, db_sub.to_dict()) is False
        assert db_oper.get(db_sub.id) is not None
    finally:
        session.close()
        engine.dispose()

    # API 端点 /search/{id} 与 /{id}/force-search 拦截 state="S"
    admin = SimpleNamespace(name=settings.SUPERUSER, is_superuser=True, is_active=True)
    monkeypatch.setattr(
        subscribe_endpoint.Subscribe, "async_get", AsyncMock(return_value=paused_sub)
    )
    bg = SimpleNamespace(add_task=Mock())
    resp_search = asyncio.run(
        subscribe_endpoint.search_subscribe(
            subscribe_id=66, background_tasks=bg, db=object(), current_user=admin
        )
    )
    resp_force = asyncio.run(
        subscribe_endpoint.force_search_subscribe(
            subid=66, background_tasks=bg, db=object(), current_user=admin
        )
    )
    assert resp_search.success is False
    assert resp_force.success is False
    bg.add_task.assert_not_called()


def test_m1_p1_sites_full_best_only_check_group_resolve_missing_and_put_archive(monkeypatch):
    """[M1 P1] 覆盖 get_subscribed_sites、仅 best_version_full=1、check 独立剧集组、完成态防重搜、PUT 清理与归档。"""
    # 1) get_subscribed_sites() 仅存在 S/N 状态订阅时返回 None（不返回 [] 触发全站空刷）
    paused_only = [_make_subscribe(id=1, state="S", sites=[1]), _make_subscribe(id=2, state="N", sites=[2])]
    monkeypatch.setattr(
        subscribe_module,
        "SubscribeOper",
        lambda: SimpleNamespace(list=lambda _state=None: paused_only),
    )
    chain = object.__new__(SubscribeChain)
    assert chain.get_subscribed_sites() is None

    # 2) 仅设置 best_version_full=1（best_version=0）自动视同全集洗版，且已完成态防重复搜站
    full_only = _make_subscribe(
        best_version=0, best_version_full=1, total_episode=12, current_priority=100, note=list(range(1, 13))
    )
    assert _subscribe_state.is_best_version_enabled(full_only) is True
    assert _subscribe_state.is_full_best_version_enabled(full_only) is True
    exist_flag, missing = chain.resolve_subscribe_missing(
        subscribe=full_only,
        meta=MetaInfo("测试剧集 S01"),
        mediainfo=MediaInfo(type=MediaType.TV, title="测试剧集", tmdb_id=10001, seasons={1: list(range(1, 13))}),
    )
    assert exist_flag is True and missing == {}

    # 3) check() 对配置了独立 episode_group 的启用版本单独刷新元数据并更新 version_progress
    parent = _make_subscribe(
        id=91,
        name="双分组剧",
        tmdbid=9100,
        season=1,
        episode_group=None,
        total_episode=12,
        lack_episode=12,
        version_rules=[
            {"id": "v_def", "name": "默认", "enabled": True, "settings": {}},
            {
                "id": "v_alt",
                "name": "绝对集分组",
                "enabled": True,
                "settings": {"episode_group": "grp_alt", "manual_total_episode": 0},
            },
        ],
        version_progress={
            "v_alt": {"total_episode": 12, "episode_group": "grp_alt", "note": [1, 2], "lack_episode": 10}
        },
    )
    check_updates = []
    check_oper = SimpleNamespace(
        list=lambda: [parent],
        get=lambda sid: parent if sid == 91 else None,
        update=lambda sid, data: check_updates.append((sid, data)),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: check_oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))
    recognized_groups = []

    def _fake_recognize(**kwargs):
        grp = kwargs.get("episode_group")
        recognized_groups.append(grp)
        if grp == "grp_alt":
            return MediaInfo(
                type=MediaType.TV,
                title="双分组剧",
                tmdb_id=9100,
                seasons={1: list(range(1, 25))},
            )
        return MediaInfo(
            type=MediaType.TV,
            title="双分组剧",
            tmdb_id=9100,
            seasons={1: list(range(1, 13))},
        )

    chain.recognize_media = _fake_recognize
    chain._check_subscribes()
    assert None in recognized_groups and "grp_alt" in recognized_groups
    assert check_updates
    updated_vp = check_updates[-1][1]["version_progress"]
    assert updated_vp["v_alt"]["total_episode"] == 24
    assert updated_vp["v_alt"]["lack_episode"] == 22


def test_m1_p1_put_version_rules_cleans_orphans_respects_total_and_archives(monkeypatch):
    """[M1 P1] PUT 修改 version_rules 清理孤儿键、尊重版本新 total_episode，剩余全完成时自动归档。"""
    async def _run_put_checks():
        async_engine = create_async_engine("sqlite+aiosqlite:///:memory:")
        async with async_engine.begin() as conn:
            await conn.run_sync(
                lambda sync_conn: Base.metadata.create_all(
                    bind=sync_conn,
                    tables=[Subscribe.__table__, SubscribeHistory.__table__],
                )
            )
        async_factory = async_sessionmaker(async_engine, class_=AsyncSession, expire_on_commit=False)
        try:
            async with async_factory() as db:
                sub_rec = _make_subscribe(
                    id=None,
                    name="多版本归档剧",
                    tmdbid=9200,
                    season=1,
                    total_episode=12,
                    state="R",
                    version_mode="all",
                    version_rules=[
                        {"id": "v1", "name": "版1", "enabled": True, "settings": {"total_episode": 12}},
                        {"id": "v2", "name": "版2", "enabled": True, "settings": {"total_episode": 12}},
                    ],
                    version_progress={
                        "v1": {
                            "note": list(range(1, 13)),
                            "total_episode": 12,
                            "lack_episode": 0,
                            "completed": True,
                        },
                        "v2": {
                            "note": [1],
                            "total_episode": 12,
                            "lack_episode": 11,
                            "completed": False,
                        },
                    },
                )
                db.add(sub_rec)
                await db.commit()
                await db.refresh(sub_rec)

                # 先调大 v1 total_episode=16 且删除 v2 -> 清理 v2 孤儿键，v1 重新变为未完成，不归档
                evt_mgr = SimpleNamespace(async_send_event=AsyncMock(return_value=None))
                put_chain = object.__new__(SubscribeChain)
                put_chain.post_message = Mock()
                monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_done_async", Mock())
                ok1, err1 = await put_chain.async_update_subscribe(
                    schemas.Subscribe(
                        id=sub_rec.id,
                        version_rules=[
                            schemas.SubscribeVersionRule(
                                id="v1",
                                name="版1",
                                enabled=True,
                                settings=schemas.SubscribeVersionSettings(total_episode=16),
                            )
                        ],
                    ),
                    db,
                    event_mgr=evt_mgr,
                )
                assert ok1 is True and err1 is None
                reloaded = await SubscribeOper(db).async_get(sub_rec.id)
                assert reloaded is not None
                assert "v2" not in reloaded.version_progress
                assert reloaded.version_progress["v1"]["total_episode"] == 16
                assert reloaded.version_progress["v1"]["lack_episode"] == 4
                assert reloaded.version_progress["v1"]["completed"] is False

                # 再把 v1 调回 total_episode=12（已下载 1..12 全满）-> 自动归档进入历史并删除活动订阅
                ok2, err2 = await put_chain.async_update_subscribe(
                    schemas.Subscribe(
                        id=sub_rec.id,
                        version_rules=[
                            schemas.SubscribeVersionRule(
                                id="v1",
                                name="版1",
                                enabled=True,
                                settings=schemas.SubscribeVersionSettings(total_episode=12),
                            )
                        ],
                    ),
                    db,
                    event_mgr=evt_mgr,
                )
                assert ok2 is True and err2 is None
                assert await SubscribeOper(db).async_get(sub_rec.id) is None
        finally:
            await async_engine.dispose()

    asyncio.run(_run_put_checks())


def test_m1_p1_record_version_download_facts_does_not_overwrite_unrelated_siblings(monkeypatch):
    """[M1 P1] __record_version_download_facts 仅更新当前结算版本，不覆写无关兄弟版本进度。"""
    sibling_snapshot = {
        "note": [1, 2, 3],
        "lack_episode": 9,
        "completed": False,
        "last_update": "2026-01-01 00:00:00",
    }
    parent = _make_subscribe(
        id=95,
        total_episode=12,
        version_rules=[
            {"id": "v1", "name": "版本1", "enabled": True, "settings": {"skip_library_check": 1}},
            {"id": "v2", "name": "版本2", "enabled": True, "settings": {"skip_library_check": 1}},
        ],
        version_progress={
            "v1": {"note": [], "lack_episode": 12, "completed": False},
            "v2": dict(sibling_snapshot),
        },
    )
    oper = SimpleNamespace(
        get=lambda sid: parent if sid == 95 else None,
        update=lambda _sid, data: setattr(parent, "version_progress", data["version_progress"]),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    chain = object.__new__(SubscribeChain)
    view_v1 = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[0])
    media = MediaInfo(type=MediaType.TV, title="多版本测试", tmdb_id=10001)
    dl = SimpleNamespace(
        version_rule_id="v1",
        media_info=media,
        selected_episodes=[1],
        meta_info=SimpleNamespace(episode_list=[1]),
        torrent_info=SimpleNamespace(pri_order=0),
        confirmed_full_coverage=False,
    )
    chain._SubscribeChain__record_version_download_facts(
        parent, media, [dl], no_exists=None, runtime_view=view_v1
    )
    assert parent.version_progress["v1"]["note"] == [1]
    assert parent.version_progress["v2"] == sibling_snapshot


# ======================================================================
# 5. E00 / 千集长番 / total_episode=0 边界
# ======================================================================


def test_e00_thousand_episode_and_zero_total_boundaries(monkeypatch):
    """覆盖 start_episode=0/E00 全链路、千集长番（<=3000）与 total_episode=0 防误判完成。"""
    # 1) E00 建桶、初始缺失、目标集、缺失计算、整理完成与回滚
    sub_e00 = _make_subscribe(
        id=110,
        season=0,
        start_episode=0,
        total_episode=2,
        lack_episode=3,
        note=[],
        best_version=1,
    )
    assert _subscribe_state.compute_initial_lack_episode(2, 0) == 3
    assert _subscribe_state.get_best_version_target_episodes(sub_e00) == [0, 1, 2]
    assert _subscribe_state.compute_lack_episode(sub_e00) == 3

    buckets = _subscribe_files.build_subscribe_episodes(
        sub_e00,
        is_tv=True,
        tmdb_chain_cls=lambda: SimpleNamespace(tmdb_episodes=lambda **_kwargs: []),
    )
    assert 0 in buckets and 1 in buckets and 2 in buckets

    sub_e00_plain = _make_subscribe(
        id=111, season=0, start_episode=0, total_episode=2, lack_episode=3, note=[]
    )
    tc_oper = SimpleNamespace(
        list=lambda _states=None: [sub_e00_plain],
        get=lambda sid: sub_e00_plain if sid == 111 else None,
        update=lambda _sid, _data: None,
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: tc_oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))
    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    meta_e00 = MetaInfo("Special.S00E00.1080p.mkv")
    meta_e00.begin_season = 0
    meta_e00.begin_episode = 0
    meta_e00.total_episode = 1
    chain.check_transfer_complete(
        Event(
            EventType.TransferComplete,
            {
                "mediainfo": MediaInfo(type=MediaType.TV, title="特别篇", tmdb_id=10001),
                "meta": meta_e00,
                "transferinfo": SimpleNamespace(success=True),
            },
        )
    )
    assert sub_e00_plain.note == [0]
    assert sub_e00_plain.lack_episode == 2

    upd_e00, rolled_e00 = _subscribe_state.compute_transfer_failed_single_rollback(
        sub_e00_plain, MediaInfo(type=MediaType.TV, title="特别篇", tmdb_id=10001), {0}
    )
    assert rolled_e00 == [0]
    assert upd_e00["note"] == []
    assert upd_e00["lack_episode"] == 3

    # 2) 千集长番（柯南/海贼王 E001-E1150）支持至跨度 3000，超上限 3001 安全拒收
    eps_1150 = _subscribe_state._parse_episode_numbers_text("E001-E1150")
    assert len(eps_1150) == 1150 and 1 in eps_1150 and 1150 in eps_1150
    assert _subscribe_state._parse_episode_numbers_text("E001-E3002") == set()
    assert _subscribe_state._parse_episode_numbers_text("E00") == {0}

    # 3) total_episode == 0 且 lack_episode == 0 不得误判完成
    sub_zero_total = _make_subscribe(total_episode=0, lack_episode=0, note=[])
    assert _subscribe_state.is_subscribe_complete(sub_zero_total) is False

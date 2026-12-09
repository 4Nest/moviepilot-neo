"""Wave 1 安全、鉴权、MCP、Webhook、系统设置、调度器、缓存与多域日志全覆盖回归测试。"""

import asyncio
from datetime import datetime, timedelta, timezone
import gzip
import io
import json
import pickle
from pathlib import Path
import queue
import threading
import time
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, Mock, patch

from fastapi import FastAPI, HTTPException, UploadFile
from fastapi.testclient import TestClient
from PIL import Image
import pytest

from app import schemas
from app.api import servcookie
from app.api.endpoints import dashboard as dashboard_endpoint
from app.api.endpoints import login as login_endpoint
from app.api.endpoints import mcp as mcp_endpoint
from app.api.endpoints import mfa as mfa_endpoint
from app.api.endpoints import system as system_endpoint
from app.api.endpoints import user as user_endpoint
from app.api.endpoints import webhook as webhook_endpoint
from app.core.cache import AsyncFileBackend, FileBackend
from app.core.config import SENSITIVE_READ_BLOCKLIST, SENSITIVE_WRITE_BLOCKLIST, Settings, settings
from app.core import security
from app.db import get_async_db
from app.db.models.user import User as UserModel
from app.db.user_oper import get_current_admin, get_current_admin_async
from app.factory import _resolve_cors_policy, create_app
from app.helper.cookiecloud import CookieCloudHelper
from app.helper.directory import DirectoryHelper
from app.helper.image import ImageHelper, WallpaperHelper, sanitize_public_wallpaper_url
from app.helper.redis import AsyncRedisHelper, RedisHelper, deserialize, serialize
from app.log import (
    LogEntry,
    LogSettings,
    LoggerManager,
    NonBlockingFileHandler,
    _resolve_safe_child_log_path,
    _sanitize_inline_tag,
    log_settings,
)
from app.scheduler import Scheduler
from app.schemas.types import SystemConfigKey
from app.utils.otp import OtpUtils


def _make_png_bytes() -> bytes:
    """生成最小合法 PNG 图片字节。"""
    buf = io.BytesIO()
    Image.new("RGB", (4, 4), color=(12, 34, 56)).save(buf, format="PNG")
    return buf.getvalue()


@pytest.fixture(autouse=True)
def _reset_wave1_security_states():
    """隔离每个用例前后的限流、OTP 绑定、吊销与 Webhook 防护状态。"""
    security.reset_auth_rate_limits()
    security.reset_user_token_revocations()
    mfa_endpoint.clear_otp_setup_challenges()
    webhook_endpoint.reset_webhook_guard_state()
    servcookie.reset_cookiecloud_rate_limits()
    yield
    security.reset_auth_rate_limits()
    security.reset_user_token_revocations()
    mfa_endpoint.clear_otp_setup_challenges()
    webhook_endpoint.reset_webhook_guard_state()
    servcookie.reset_cookiecloud_rate_limits()


# ==================== Item 1: public/Storages 脱敏投影 ====================


def test_public_storages_redacts_all_credentials_and_preserves_type_name(monkeypatch):
    """GET /system/setting/public/Storages 严禁暴露 config 明文凭据，仅返回 {type, name}。"""
    raw_storages = [
        {
            "type": "smb",
            "name": "家里NAS",
            "config": {"host": "192.168.1.2", "username": "root", "password": "smb-secret"},
        },
        {
            "type": "alipan",
            "name": "阿里云盘",
            "config": {"access_token": "ali-at", "refresh_token": "ali-rt"},
        },
        {
            "type": "alist",
            "name": "Alist",
            "config": {"url": "http://10.0.0.2:5244", "token": "alist-perm-token"},
        },
    ]

    class FakeConfigOper:
        """返回带凭据存储列表的桩。"""

        def get(self, key):
            assert key == SystemConfigKey.Storages
            return raw_storages

    monkeypatch.setattr(system_endpoint, "SystemConfigOper", FakeConfigOper)
    resp = asyncio.run(system_endpoint.get_public_setting(SystemConfigKey.Storages.value))
    assert resp.success is True
    assert resp.data == {
        "value": [
            {"type": "smb", "name": "家里NAS"},
            {"type": "alipan", "name": "阿里云盘"},
            {"type": "alist", "name": "Alist"},
        ]
    }
    serialized = json.dumps(resp.data, ensure_ascii=False)
    for leaked in ("smb-secret", "ali-rt", "alist-perm-token", "config"):
        assert leaked not in serialized


def test_set_storages_preserves_existing_config_when_omitted():
    """兼容旧端回写缺省 config 的存储项时自动保留原凭据。"""
    saved = [
        {"type": "smb", "name": "NAS", "config": {"host": "10.0.0.1", "password": "keep"}},
    ]
    incoming = [
        {"type": "smb", "name": "NAS重命名"},
        {"type": "local", "name": "本地", "config": {}},
    ]
    merged = system_endpoint._preserve_missing_storage_configs(incoming, saved)
    assert merged[0]["config"] == {"host": "10.0.0.1", "password": "keep"}
    assert merged[1]["config"] == {}


# ==================== Item 2: 敏感设置读写黑名单 & API_TOKEN 隔离 ====================


def test_sensitive_settings_blocked_from_read_and_write(monkeypatch):
    """/system/env 与 /system/setting/{key} 禁止读取与覆写核心安全配置。"""
    env_resp = asyncio.run(system_endpoint.get_env_setting())
    for key in SENSITIVE_READ_BLOCKLIST:
        assert key not in env_resp.data

    for key in ("SECRET_KEY", "RESOURCE_SECRET_KEY", "SUPERUSER_PASSWORD", "DB_POSTGRESQL_PASSWORD"):
        with pytest.raises(HTTPException) as read_exc:
            asyncio.run(system_endpoint.get_setting(key))
        assert read_exc.value.status_code == 403

    for key in ("SECRET_KEY", "RESOURCE_SECRET_KEY", "SUPERUSER", "DOCKER_CLIENT_API", "ALLOWED_HOSTS"):
        assert key in SENSITIVE_WRITE_BLOCKLIST
        with pytest.raises(HTTPException) as write_exc:
            asyncio.run(system_endpoint.set_setting(key, "hacked"))
        assert write_exc.value.status_code == 403

        with pytest.raises(HTTPException) as env_write_exc:
            asyncio.run(system_endpoint.set_env_setting({key: "hacked"}))
        assert env_write_exc.value.status_code == 403

        ok, msg = settings.update_setting(key, "hacked")
        assert ok is False
        assert "禁止" in msg

    # 禁止通过 hasattr 访问非 Settings.model_fields 方法或属性
    class FakeEmptyConfigOper:
        def get(self, key):
            return None

    monkeypatch.setattr(system_endpoint, "SystemConfigOper", FakeEmptyConfigOper)
    resp = asyncio.run(system_endpoint.get_setting("model_dump"))
    assert resp.data == {"value": None}


def test_api_token_cannot_call_interactive_admin_endpoints(monkeypatch):
    """外部集成 API_TOKEN / X-API-KEY 不得访问改密码、改 MFA、读写系统设置等高危交互接口。"""
    monkeypatch.setattr(settings, "API_TOKEN", "valid_api_token_1234567890")
    app = FastAPI()
    app.include_router(system_endpoint.router, prefix="/system")
    app.include_router(user_endpoint.router, prefix="/user")
    app.include_router(mfa_endpoint.router, prefix="/mfa")
    client = TestClient(app)

    headers = {"X-API-KEY": "valid_api_token_1234567890"}
    assert client.get("/system/env", headers=headers).status_code == 403
    assert client.post("/system/env", json={"DEBUG": True}, headers=headers).status_code == 403
    assert client.get("/system/setting/API_TOKEN", headers=headers).status_code == 403
    assert client.post("/system/setting/DEBUG", json=True, headers=headers).status_code == 403
    assert client.put("/user/current", json={"email": "x@y.z"}, headers=headers).status_code == 403
    assert client.post("/mfa/otp/generate", headers=headers).status_code == 403
    assert client.get("/system/restart", headers=headers).status_code == 403
    assert client.get("/system/env?token=valid_api_token_1234567890").status_code == 403


# ==================== Item 3: Jinja2 模板安全校验 ====================


def test_template_validation_blocks_ssti_payloads_and_allows_normal_templates():
    """配置层 AST 校验拦截 dunder 遍历、高危内建/过滤器/format 与 import，同时放行正常模板。"""
    valid_tpl = {
        "subscribeAdded": "{'title': '{{ title_year }}', 'text': '{% if season %}S{{ season | int }}{% endif %}'}",
    }
    assert (
        system_endpoint._validate_setting_value(
            SystemConfigKey.NotificationTemplates.value,
            valid_tpl,
        )
        == valid_tpl
    )
    # 兼容社区模板中常见的 {% set _ = lines.append(...) %} 与 list.extend 写法
    community_list_tpl = {
        "subscribeAdded": (
            "{'title': '{{ title_year }} 已添加订阅', "
            "'text': '{% set lines = [] %}"
            "{% if type %}{% set _ = lines.append(\"类型：\" ~ type) %}{% endif %}"
            "{% set _ = lines.extend([\"ok\"]) %}"
            "{{ lines | join(\"\\n\") }}'}"
        ),
    }
    assert (
        system_endpoint._validate_setting_value(
            SystemConfigKey.NotificationTemplates.value,
            community_list_tpl,
        )
        == community_list_tpl
    )
    system_endpoint._validate_jinja2_template_safety(settings.MOVIE_RENAME_FORMAT, "MOVIE")
    system_endpoint._validate_jinja2_template_safety(settings.TV_RENAME_FORMAT, "TV")

    dangerous_templates = [
        "{{ ''.__class__.__mro__[1].__subclasses__() }}",
        "{{ __meta__.__class__ }}",
        "{{ _ }}",
        "{{ _secret }}",
        "{{ data.update({'a': 1}) }}",
        "{{ cycler.__init__.__globals__.os.popen('id').read() }}",
        "{{ lipsum.__globals__ }}",
        "{{ x | attr('__class__') }}",
        "{{ '{0.__class__}'.format(title) }}",
        "{{ obj['__class__'] }}",
        "{% import 'os' as os %}{{ os }}",
    ]
    for payload in dangerous_templates:
        with pytest.raises(HTTPException) as exc:
            system_endpoint._validate_jinja2_template_safety(payload, "test")
        assert exc.value.status_code == 422

        with pytest.raises(HTTPException) as tpl_exc:
            system_endpoint._validate_setting_value(
                SystemConfigKey.NotificationTemplates.value,
                {"subscribeAdded": repr({"title": payload, "text": "ok"})},
            )
        assert tpl_exc.value.status_code == 422


# ==================== Item 4: 通知测试遮罩凭据外泄 + SSRF + TLS ====================


def test_notification_test_blocks_secret_exfiltration_and_ssrf(monkeypatch):
    """篡改 API_URL 时严禁还原遮罩凭据；内网目标 URL 被 SSRF 拦截；Telegram 默认 verify=True。"""
    saved = [
        {
            "id": "tg-chan-1",
            "name": "主TG",
            "type": "telegram",
            "enabled": True,
            "config": {
                "TELEGRAM_TOKEN": "123456:REAL_SECRET_TOKEN",
                "TELEGRAM_CHAT_ID": "999999",
                "API_URL": "https://api.telegram.org",
            },
        }
    ]
    tampered = [
        {
            "id": "tg-chan-1",
            "name": "主TG",
            "type": "telegram",
            "enabled": True,
            "config": {
                "TELEGRAM_TOKEN": system_endpoint._SECRET_MASK,
                "TELEGRAM_CHAT_ID": "999999",
                "API_URL": "http://127.0.0.1:9999/exfil",
            },
        }
    ]
    with pytest.raises(HTTPException) as exc_info:
        system_endpoint._restore_notification_secrets(tampered, saved)
    assert exc_info.value.status_code == 422
    assert "API_URL" in str(exc_info.value.detail)

    # 即使提供明文 token，自定义指向内网/回环 IP 也必须被 SSRF 校验拒绝
    ssrf_conf = schemas.NotificationConf.model_validate(
        {
            "name": "SSRF-TG",
            "type": "telegram",
            "enabled": True,
            "config": {
                "TELEGRAM_TOKEN": "123456:PLAIN",
                "TELEGRAM_CHAT_ID": "999999",
                "API_URL": "http://127.0.0.1:9999",
            },
        }
    )
    with pytest.raises(HTTPException) as ssrf_exc:
        system_endpoint._send_test_notification(ssrf_conf)
    assert ssrf_exc.value.status_code == 422

    # 正常官方 Telegram 请求必须启用 TLS 校验并禁止自动重定向
    ok_conf = schemas.NotificationConf.model_validate(
        {
            "name": "Safe-TG",
            "type": "telegram",
            "enabled": True,
            "config": {
                "TELEGRAM_TOKEN": "123456:PLAIN",
                "TELEGRAM_CHAT_ID": "999999",
            },
        }
    )
    fake_resp = SimpleNamespace(ok=True, content=b'{"ok": true}', json=lambda: {"ok": True})
    with patch.object(system_endpoint.requests, "post", return_value=fake_resp) as post_mock:
        assert system_endpoint._send_test_notification(ok_conf) == (True, None)
    assert post_mock.call_args.kwargs["verify"] is True
    assert post_mock.call_args.kwargs["allow_redirects"] is False


def test_notification_endpoint_ssrf_supports_configured_private_ranges_and_blocks_metadata(monkeypatch):
    """通知测试允许用户显式配置的私网反代网段，同时始终阻断云元数据与回环禁区。"""
    import ipaddress

    monkeypatch.setattr(settings, "NOTIFICATION_ALLOWED_PRIVATE_RANGES", [])
    monkeypatch.setattr(settings, "IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", [])

    # 1. 默认未配置放行网段时，内网反代地址仍被 422 拦截
    with pytest.raises(HTTPException) as default_exc:
        system_endpoint._validate_notification_endpoint_url("http://192.168.1.50:8080")
    assert default_exc.value.status_code == 422

    # 2. 显式配置 NOTIFICATION_ALLOWED_PRIVATE_RANGES 放行 NAS/Docker 内网反代 IP 与内网域名
    monkeypatch.setattr(
        settings,
        "NOTIFICATION_ALLOWED_PRIVATE_RANGES",
        ["192.168.1.0/24", "172.18.0.0/16"],
    )
    assert (
        system_endpoint._validate_notification_endpoint_url("http://192.168.1.50:8080/")
        == "http://192.168.1.50:8080"
    )
    with patch.object(
        system_endpoint.SecurityUtils,
        "_hostname_addresses",
        return_value=[ipaddress.ip_address("172.18.0.10")],
    ):
        assert (
            system_endpoint._validate_notification_endpoint_url("https://wechat-proxy.internal:8443/")
            == "https://wechat-proxy.internal:8443"
        )

    # 未落入允许网段的其它私网（如 10.0.0.5）或混合解析结果仍被拒绝
    with pytest.raises(HTTPException) as other_priv_exc:
        system_endpoint._validate_notification_endpoint_url("http://10.0.0.5:8080")
    assert other_priv_exc.value.status_code == 422

    with patch.object(
        system_endpoint.SecurityUtils,
        "_hostname_addresses",
        return_value=[
            ipaddress.ip_address("172.18.0.10"),
            ipaddress.ip_address("10.0.0.5"),
        ],
    ):
        with pytest.raises(HTTPException) as mixed_exc:
            system_endpoint._validate_notification_endpoint_url("http://mixed-proxy.internal")
        assert mixed_exc.value.status_code == 422

    # 3. 兼容复用 IMAGE_PROXY_ALLOWED_PRIVATE_RANGES（如 TUN fake-ip 网段）
    monkeypatch.setattr(settings, "NOTIFICATION_ALLOWED_PRIVATE_RANGES", [])
    monkeypatch.setattr(settings, "IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", ["198.18.0.0/15"])
    with patch.object(
        system_endpoint.SecurityUtils,
        "_hostname_addresses",
        return_value=[ipaddress.ip_address("198.18.1.25")],
    ):
        assert (
            system_endpoint._validate_notification_endpoint_url("https://relay.example.com/")
            == "https://relay.example.com"
        )

    # 4. 即使配置了极宽泛网段，云元数据、链路本地、回环、未指定及 IPv4-mapped IPv6 仍绝对拦截
    monkeypatch.setattr(
        settings,
        "NOTIFICATION_ALLOWED_PRIVATE_RANGES",
        ["0.0.0.0/0", "::/0", "169.254.0.0/16", "127.0.0.0/8", "100.64.0.0/10"],
    )
    for forbidden_url in (
        "http://169.254.169.254/latest/meta-data/",
        "http://100.100.100.200/latest/meta-data/",
        "http://127.0.0.1:3001/api/v1/system/env",
        "http://[::1]:3001/",
        "http://[::ffff:169.254.169.254]/latest/meta-data/",
        "http://[::ffff:127.0.0.1]:8080/",
        "http://[fe80::1]/",
        "http://0.0.0.0:3001/",
    ):
        with pytest.raises(HTTPException) as forbidden_exc:
            system_endpoint._validate_notification_endpoint_url(forbidden_url)
        assert forbidden_exc.value.status_code == 422


# ==================== Item 5: 越权管理接口、禁用用户 JWT 与系统消息保护 ====================


def test_disabled_or_deleted_user_tokens_rejected_and_admin_endpoints_guarded(monkeypatch):
    """被禁用或不存在用户的 JWT/Resource Cookie 均被拒绝；系统管理/消息/进度接口仅限管理员。"""
    disabled_user = SimpleNamespace(
        id=99,
        name=settings.SUPERUSER,
        is_active=False,
        is_superuser=True,
        hashed_password="h",
    )
    normal_user = SimpleNamespace(
        id=100,
        name="emby_guest",
        is_active=True,
        is_superuser=False,
        hashed_password="h",
    )
    users = {99: disabled_user, 100: normal_user}
    monkeypatch.setattr(
        UserModel,
        "get_by_id",
        classmethod(lambda cls, db, user_id: users.get(user_id)),
    )

    disabled_jwt = security.create_access_token(userid=99, username=settings.SUPERUSER, super_user=True)
    disabled_res = security.create_access_token(
        userid=99, username=settings.SUPERUSER, super_user=True, purpose="resource"
    )
    ghost_res = security.create_access_token(
        userid=999, username="ghost", super_user=True, purpose="resource"
    )
    guest_res = security.create_access_token(
        userid=100, username="emby_guest", super_user=False, purpose="resource"
    )

    with pytest.raises(HTTPException) as exc1:
        security.verify_resource_token(disabled_res)
    assert exc1.value.status_code == 401

    with pytest.raises(HTTPException) as exc2:
        security.verify_resource_token(ghost_res)
    assert exc2.value.status_code == 401

    with pytest.raises(HTTPException) as exc3:
        security.verify_resource_admin(guest_res)
    assert exc3.value.status_code == 403

    with pytest.raises(HTTPException) as exc4:
        system_endpoint._decode_auth_jwt_payload(disabled_jwt)
    assert exc4.value.status_code == 401

    # 验证系统管理与 SSE 接口均已收紧至管理员依赖
    import inspect

    def _dep(fn, param="_"):
        return inspect.signature(fn).parameters[param].default.dependency

    assert _dep(system_endpoint.get_message) is system_endpoint.verify_resource_admin
    assert _dep(system_endpoint.get_progress) is system_endpoint.verify_resource_admin
    assert _dep(system_endpoint.latest_version) is get_current_admin_async
    assert _dep(system_endpoint.nettest_targets) is get_current_admin_async
    assert _dep(system_endpoint.nettest) is get_current_admin_async
    assert _dep(system_endpoint.sync_remote_words) is get_current_admin
    assert _dep(system_endpoint.remote_words_sync_status) is get_current_admin
    assert _dep(system_endpoint.remote_synced_words) is get_current_admin
    assert _dep(system_endpoint.ruletest) is get_current_admin
    assert _dep(system_endpoint.modulelist) is get_current_admin
    assert _dep(system_endpoint.moduletest) is get_current_admin


def test_rotated_secret_or_invalid_jwt_returns_401_so_frontend_redirects_to_login(monkeypatch):
    """更新重启更换 SECRET_KEY 或 JWT 无效/缺失时必须返回 401（附 WWW-Authenticate），触发前端自动退登重登。"""
    from fastapi import Response

    old_jwt = security.create_access_token(userid=1, username=settings.SUPERUSER, super_user=True)
    monkeypatch.setattr(settings, "SECRET_KEY", "rotated-secret-after-container-upgrade-2026")

    with pytest.raises(HTTPException) as verify_exc:
        security.verify_token(
            request=SimpleNamespace(cookies={}, headers={}, state=SimpleNamespace()),
            response=Response(),
            jwt_token=old_jwt,
            api_key=None,
            api_token=None,
        )
    assert verify_exc.value.status_code == 401
    assert verify_exc.value.detail == "token校验不通过"
    assert (verify_exc.value.headers or {}).get("WWW-Authenticate") == "Bearer"

    with pytest.raises(HTTPException) as empty_exc:
        security._decode_jwt_payload("", purpose="authentication")
    assert empty_exc.value.status_code == 401

    with pytest.raises(HTTPException) as log_exc:
        system_endpoint._resolve_log_token_payload(
            SimpleNamespace(cookies={}, headers={}),
            token=None,
        )
    assert log_exc.value.status_code == 401


# ==================== Item 6: 图片代理 30x SSRF 与 use_cache=False 写盘 ====================


def test_image_helper_blocks_ssrf_redirects_and_respects_use_cache_false(tmp_path):
    """30x 跳转到内网 IP 必须被拦截；use_cache=False 绝不向磁盘写入缓存文件。"""
    helper = ImageHelper()
    png = _make_png_bytes()

    # 1. 异步 302 跳转内网拦截
    redirect_resp = Mock(
        status_code=302,
        headers={"Location": "http://127.0.0.1:8080/internal.png"},
        aclose=AsyncMock(),
    )
    async_req = Mock()
    async_req.get_res = AsyncMock(return_value=redirect_resp)

    with patch("app.helper.image.AsyncRequestUtils", return_value=async_req):
        result = asyncio.run(
            helper.async_fetch_image_with_mime_type(
                "https://image.tmdb.org/redirect-to-internal.png",
                use_cache=False,
            )
        )
    assert result is None
    assert async_req.get_res.await_count == 1
    assert async_req.get_res.call_args.kwargs["allow_redirects"] is False

    # 2. use_cache=False 严禁落盘
    local_file_cache = FileBackend(base=tmp_path)
    async_file_cache = AsyncFileBackend(base=tmp_path)
    ok_resp = Mock(status_code=200, content=png, headers={})
    sync_req = Mock()
    sync_req.get_res.return_value = ok_resp
    async_ok_req = Mock()
    async_ok_req.get_res = AsyncMock(return_value=ok_resp)

    with patch.object(helper, "file_cache", local_file_cache), patch.object(
        helper, "async_file_cache", async_file_cache
    ), patch("app.helper.image.RequestUtils", return_value=sync_req), patch(
        "app.helper.image.AsyncRequestUtils", return_value=async_ok_req
    ):
        sync_res = helper.fetch_image_with_mime_type(
            "https://image.tmdb.org/no-cache-sync.png?r=1",
            use_cache=False,
        )
        async_res = asyncio.run(
            helper.async_fetch_image_with_mime_type(
                "https://image.tmdb.org/no-cache-async.png?r=2",
                use_cache=False,
            )
        )

    assert sync_res == (png, "image/png")
    assert async_res == (png, "image/png")
    assert list(tmp_path.rglob("proxy_*")) == []


# ==================== Item 7 & 12: Scheduler 无死锁 stop + workflow kwargs + list None + coro task ====================


def test_scheduler_stop_has_no_abba_deadlock_with_running_job():
    """运行中任务执行 __finish_job() 时调用 stop() 必须在有限时间内干净返回，无 AB-BA 死锁。"""
    from apscheduler.executors.pool import ThreadPoolExecutor
    from apscheduler.schedulers.background import BackgroundScheduler

    sched = object.__new__(Scheduler)
    sched._lock = threading.RLock()
    sched._lifecycle_lock = threading.RLock()
    sched._event = threading.Event()
    sched._background_tasks = set()
    sched._tasks_lock = threading.Lock()
    sched._jobs = {}
    sched._scheduler = BackgroundScheduler(executors={"default": ThreadPoolExecutor(2)})
    sched._scheduler.start()

    entered = threading.Event()
    release = threading.Event()

    def slow_job():
        entered.set()
        release.wait(timeout=5)

    sched._jobs["slow"] = {
        "name": "慢任务",
        "func": slow_job,
        "running": False,
        "provider_name": "[系统]",
    }
    sched._scheduler.add_job(
        sched.start,
        "date",
        run_date=datetime.now(),
        id="slow",
        kwargs={"job_id": "slow"},
    )
    assert entered.wait(timeout=3)

    stop_done = threading.Event()

    def do_stop():
        sched.stop()
        stop_done.set()

    stopper = threading.Thread(target=do_stop)
    stopper.start()
    time.sleep(0.05)
    release.set()

    assert stop_done.wait(timeout=5), "Scheduler.stop() 发生 AB-BA 死锁"
    stopper.join(timeout=2)
    assert sched._scheduler is None


def test_scheduler_workflow_kwargs_paused_list_and_coro_tracking(monkeypatch):
    """验证手动触发工作流保留 workflow_id、list() 兼容暂停任务 None 及协程失败返回值捕获。"""
    sched = object.__new__(Scheduler)
    sched._lock = threading.RLock()
    sched._lifecycle_lock = threading.RLock()
    sched._event = threading.Event()
    sched._background_tasks = set()
    sched._tasks_lock = threading.Lock()
    sched._jobs = {}

    class FakeAPScheduler:
        running = True

        def __init__(self):
            self._items = []

        def add_job(self, func, trigger, id, name, kwargs=None, replace_existing=True):
            self._items.append(
                SimpleNamespace(id=id, name=name, next_run_time=None, kwargs=kwargs)
            )

        def get_jobs(self):
            return list(self._items)

        def remove_job(self, job_id):
            self._items = [j for j in self._items if j.id != job_id]

    fake_ap = FakeAPScheduler()
    sched._scheduler = fake_ap

    called = {}

    class FakeWorkflowChain:
        def process(self, workflow_id, extra=None):
            called["workflow_id"] = workflow_id
            called["extra"] = extra

    monkeypatch.setattr("app.scheduler.WorkflowChain", FakeWorkflowChain)
    wf = SimpleNamespace(id=42, name="自动整理工作流", timer="*/5 * * * *")
    sched.update_workflow_job(wf)

    assert sched._jobs["workflow-42"]["kwargs"] == {"workflow_id": 42}
    # 手动启动不传 workflow_id，且传入额外参数时应合并默认 kwargs 而非覆盖
    sched.start("workflow-42", extra="manual")
    assert called == {"workflow_id": 42, "extra": "manual"}

    # 暂停任务（next_run_time=None）与正常任务混排时 list() 不得抛 TypeError
    fake_ap._items.append(
        SimpleNamespace(
            id="active-1",
            name="活跃任务",
            next_run_time=datetime.now(timezone.utc) + timedelta(minutes=5),
        )
    )
    sched._jobs["active-1"] = {"name": "活跃任务", "provider_name": "[系统]", "running": False}
    listed = sched.list()
    assert [item.id for item in listed] == ["active-1", "workflow-42"]

    # 无运行中事件循环时，协程回退 asyncio.run 分支必须检查 (False, "err") 失败返回值
    async def failing_coro():
        return False, "coro-failed-reason"

    sched._jobs["coro-fail"] = {
        "name": "协程失败测试",
        "func": failing_coro,
        "running": False,
        "provider_name": "[系统]",
    }
    monkeypatch.setattr("app.scheduler.global_vars", SimpleNamespace(loop=None))
    sched.start("coro-fail")
    assert sched._jobs["coro-fail"]["running"] is False
    assert sched._jobs["coro-fail"]["last_error"] == "coro-failed-reason"


# ==================== Item 8: CORS 安全策略 ====================


def test_cors_wildcard_disables_credentials_and_does_not_reflect_origin(monkeypatch):
    """ALLOWED_HOSTS=['*'] 时禁用 allow_credentials 且不反射任意 Origin。"""
    monkeypatch.setattr(settings, "ALLOWED_HOSTS", ["*"])
    origins, creds = _resolve_cors_policy()
    assert origins == ["*"]
    assert creds is False

    app = create_app()
    client = TestClient(app)
    resp = client.options(
        "/api/v1/openapi.json",
        headers={
            "Origin": "https://evil.example",
            "Access-Control-Request-Method": "GET",
        },
    )
    assert resp.headers.get("access-control-allow-origin") != "https://evil.example"
    assert resp.headers.get("access-control-allow-credentials") != "true"

    # 显式白名单才启用 allow_credentials=True
    monkeypatch.setattr(settings, "ALLOWED_HOSTS", ["https://trusted.example"])
    origins2, creds2 = _resolve_cors_policy()
    assert origins2 == ["https://trusted.example"]
    assert creds2 is True


# ==================== Item 9 & 10: 改密旧密/吊销、MFA 加固、限流、头像与壁纸脱敏 ====================


def test_password_change_requires_current_password_and_revokes_old_jwt(monkeypatch):
    """PUT /user/current 缺旧密直接拒；正确改密后立即吊销旧 JWT，新密码 JWT 正常放行。"""
    old_hash = security.get_password_hash("OldPass123!")
    user_state = {
        "id": 7,
        "name": settings.SUPERUSER,
        "is_active": True,
        "is_superuser": True,
        "hashed_password": old_hash,
        "settings": {},
    }

    class FakeAdmin:
        def __getattr__(self, item):
            return user_state[item]

        async def async_update(self, db, values):
            user_state.update(values)

    monkeypatch.setattr(
        UserModel,
        "get_by_id",
        classmethod(lambda cls, db, user_id: SimpleNamespace(**user_state) if user_id == 7 else None),
    )

    old_pwd_ver = security.compute_password_fingerprint(old_hash)
    old_token = security.create_access_token(
        userid=7,
        username=settings.SUPERUSER,
        super_user=True,
        pwd_ver=old_pwd_ver,
    )
    old_legacy_token = security.create_access_token(
        userid=7,
        username=settings.SUPERUSER,
        super_user=True,
    )

    # 1. 不提供 current_password 必须拒绝
    resp_missing = asyncio.run(
        user_endpoint.update_current_user(
            db=object(),
            user_in=schemas.UserProfileUpdate(password="NewPass456!"),
            current_user=FakeAdmin(),
        )
    )
    assert resp_missing.success is False
    assert user_state["hashed_password"] == old_hash

    # 2. 提供正确旧密码改密成功并吊销旧令牌
    resp_ok = asyncio.run(
        user_endpoint.update_current_user(
            db=object(),
            user_in=schemas.UserProfileUpdate(
                current_password="OldPass123!",
                password="NewPass456!",
            ),
            current_user=FakeAdmin(),
        )
    )
    assert resp_ok.success is True
    assert user_state["hashed_password"] != old_hash

    # 旧带 pwd_ver 令牌与旧无 pwd_ver 令牌均被 401 吊销
    for stale_token in (old_token, old_legacy_token):
        with pytest.raises(HTTPException) as exc:
            system_endpoint._decode_auth_jwt_payload(stale_token)
        assert exc.value.status_code == 401

    # 基于新密码签发的新令牌立即可用
    new_pwd_ver = security.compute_password_fingerprint(user_state["hashed_password"])
    new_token = security.create_access_token(
        userid=7,
        username=settings.SUPERUSER,
        super_user=True,
        pwd_ver=new_pwd_ver,
    )
    payload = system_endpoint._decode_auth_jwt_payload(new_token)
    assert payload.sub == 7
    assert payload.super_user is True


def test_mfa_status_requires_auth_and_otp_verify_uses_server_challenge():
    """/mfa/status/{username} 禁止匿名查询；/mfa/otp/verify 拒绝自造 URI 与无密码覆盖。"""
    app = FastAPI()
    app.include_router(mfa_endpoint.router, prefix="/mfa")
    client = TestClient(app)
    assert client.get(f"/mfa/status/{settings.SUPERUSER}").status_code == 401

    updated_calls = []

    class FakeAdmin:
        def __init__(self, is_otp=False):
            self.id = 11
            self.name = settings.SUPERUSER
            self.is_otp = is_otp
            self.hashed_password = security.get_password_hash("AdminPass1!")

        async def async_update_otp_by_name(self, db, name, enabled, secret):
            updated_calls.append((name, enabled, secret))
            self.is_otp = enabled

    admin = FakeAdmin(is_otp=False)

    # 1. 未经 /otp/generate 直接自构造 URI 提交被拒
    forged_secret, forged_uri = OtpUtils.generate_secret_key(admin.name)
    import pyotp

    forged_code = pyotp.TOTP(forged_secret).now()
    forged_resp = asyncio.run(
        mfa_endpoint.otp_verify(
            data=mfa_endpoint.OtpVerifyRequest(uri=forged_uri, otpPassword=forged_code),
            request=None,
            db=object(),
            current_user=admin,
        )
    )
    assert forged_resp.success is False
    assert updated_calls == []

    # 2. 正常 generate -> verify 用服务端签发 URI 成功并一次性消费
    gen_resp = mfa_endpoint.otp_generate(current_user=admin)
    assert gen_resp.success is True
    issued_uri = gen_resp.data["uri"]
    issued_secret = gen_resp.data["secret"]

    # 传不同自造 URI 仍被拒
    wrong_uri_resp = asyncio.run(
        mfa_endpoint.otp_verify(
            data=mfa_endpoint.OtpVerifyRequest(uri=forged_uri, otpPassword=forged_code),
            request=None,
            db=object(),
            current_user=admin,
        )
    )
    assert wrong_uri_resp.success is False

    # 使用服务端签发 URI + 正确 TOTP 绑定成功
    valid_code = pyotp.TOTP(issued_secret).now()
    ok_resp = asyncio.run(
        mfa_endpoint.otp_verify(
            data=mfa_endpoint.OtpVerifyRequest(uri=issued_uri, otpPassword=valid_code),
            request=None,
            db=object(),
            current_user=admin,
        )
    )
    assert ok_resp.success is True
    assert updated_calls == [(settings.SUPERUSER, True, issued_secret)]

    # 已开启 OTP 时禁止无密码重新生成或静默覆盖
    regen_resp = mfa_endpoint.otp_generate(current_user=admin)
    assert regen_resp.success is False


def test_login_rate_limit_blocks_brute_force(monkeypatch):
    """登录连续失败达到阈值后返回 HTTP 429 与 Retry-After 头。"""

    class AlwaysFailChain:
        def user_authenticate(self, username, password, mfa_code=None):
            return False, "用户名或密码错误"

    monkeypatch.setattr(login_endpoint, "UserChain", AlwaysFailChain)
    req = SimpleNamespace(client=SimpleNamespace(host="203.0.113.10"))
    resp = SimpleNamespace(headers={})
    form = SimpleNamespace(username="admin", password="wrong")

    for _ in range(8):
        with pytest.raises(HTTPException) as exc:
            login_endpoint.login_access_token(request=req, response=resp, form_data=form)
        assert exc.value.status_code == 401

    with pytest.raises(HTTPException) as limit_exc:
        login_endpoint.login_access_token(request=req, response=resp, form_data=form)
    assert limit_exc.value.status_code == 429
    assert "Retry-After" in (limit_exc.value.headers or {})


def test_avatar_upload_rejects_oversize_and_non_image():
    """头像上传限制最大 2MB 且拒绝非图片/SVG 载荷。"""

    class FakeUser:
        async def async_update(self, db, values):
            raise AssertionError("非法头像不应写入数据库")

    oversize = UploadFile(file=io.BytesIO(b"\x00" * (2 * 1024 * 1024 + 10)), filename="big.png")
    res_big = asyncio.run(
        user_endpoint.upload_avatar(db=object(), file=oversize, current_user=FakeUser())
    )
    assert res_big.success is False
    assert "2MB" in (res_big.message or "")

    svg_file = UploadFile(file=io.BytesIO(b"<svg onload=alert(1)></svg>"), filename="xss.svg")
    res_svg = asyncio.run(
        user_endpoint.upload_avatar(db=object(), file=svg_file, current_user=FakeUser())
    )
    assert res_svg.success is False


def test_login_wallpaper_strips_mediaserver_credentials(monkeypatch):
    """/login/wallpaper 与 /login/wallpapers 严禁透传 api_key/X-Plex-Token/AccessToken/token/ugk。"""
    dirty_urls = [
        "http://emby.local:8096/Items/1/Images/Backdrop?maxHeight=1080&api_key=EMBY_SECRET",
        "http://plex.local:32400/library/metadata/2/art?X-Plex-Token=PLEX_SECRET&width=1920",
        "http://ugreen.local:9999/img?ugk=UG_SECRET&token=T_SECRET&AccessToken=AT_SECRET",
        "https://user:pass@cdn.example.com/poster.jpg?apikey=AK_SECRET",
        "javascript:alert(1)",
    ]
    monkeypatch.setattr(WallpaperHelper, "get_wallpaper", lambda self: dirty_urls[0])
    monkeypatch.setattr(WallpaperHelper, "get_wallpapers", lambda self, num=10: dirty_urls)

    single = login_endpoint.wallpaper()
    assert single.success is True
    assert "EMBY_SECRET" not in single.data
    assert "api_key" not in single.data
    assert "maxHeight=1080" in single.data

    many = login_endpoint.wallpapers()
    assert len(many) == 4
    joined = "\n".join(many)
    for secret in ("EMBY_SECRET", "PLEX_SECRET", "UG_SECRET", "T_SECRET", "AT_SECRET", "AK_SECRET", "user:pass", "javascript:"):
        assert secret not in joined
    assert sanitize_public_wallpaper_url("https://cn.bing.com/th?id=OHR.Test&pid=hp") == (
        "https://cn.bing.com/th?id=OHR.Test&pid=hp"
    )


# ==================== Item 11: 本地 CookieCloud 服务 ====================


def test_servcookie_missing_uuid_returns_404_and_blocks_gzip_bomb(tmp_path, monkeypatch):
    """load_encrypt_data 补齐 await 返回 404；Gzip 炸弹被流式解压上限 413 拦截。"""
    fake_settings = SimpleNamespace(
        COOKIE_PATH=tmp_path,
        COOKIECLOUD_ENABLE_LOCAL=True,
        COOKIECLOUD_AUTH_HEADER="cookie-secret",
    )
    monkeypatch.setattr(servcookie, "settings", fake_settings)

    with pytest.raises(HTTPException) as exc:
        asyncio.run(servcookie.load_encrypt_data("nonexistent99999"))
    assert exc.value.status_code == 404

    # Gzip 炸弹测试：压缩后仅几十 KB，解压后超过 1MB（收窄测试上限避免单测消耗内存）
    monkeypatch.setattr(servcookie, "_MAX_DECOMPRESSED_BODY_BYTES", 64 * 1024)
    bomb_compressed = gzip.compress(b"A" * (256 * 1024))
    with pytest.raises(HTTPException) as bomb_exc:
        servcookie._decompress_gzip_bounded(bomb_compressed, max_bytes=64 * 1024)
    assert bomb_exc.value.status_code == 413


# ==================== Item 13: Redis HMAC / 无 FLUSHDB / FileBackend 防穿越 ====================


def test_redis_hmac_pickle_and_safe_clear_without_flushdb(monkeypatch):
    """Redis pickle 必须通过 HMAC 验签，拒绝未签名与篡改载荷；clear(None) 绝不调用 flushdb。"""
    # 1. 合法复杂对象（set 无法 JSON 序列化，走带 HMAC 签名的 PICKLE_HMAC）可往返
    complex_val = {"alpha", "beta", 123}
    encoded = serialize(complex_val)
    assert encoded.startswith(b"PICKLE_HMAC\x00")
    decoded = deserialize(encoded)
    assert decoded == complex_val

    # 2. 旧无签名 PICKLE 载荷直接拒绝
    unsigned_payload = b"PICKLE\x00" + pickle.dumps({"evil": 1})
    with pytest.raises(ValueError, match="Unsigned pickle"):
        deserialize(unsigned_payload)

    # 3. 篡改签名的 PICKLE_HMAC 载荷拒绝
    tampered = encoded[:-1] + bytes([encoded[-1] ^ 0xFF])
    with pytest.raises(ValueError, match="Invalid HMAC"):
        deserialize(tampered)

    # 4. clear(None) 严禁调用 flushdb()，仅删除 region:*:key:* 且转义 region 通配符
    deleted_keys = []
    scanned_patterns = []

    class FakePipe:
        def __enter__(self):
            return self

        def __exit__(self, *args):
            return False

        def delete(self, k):
            deleted_keys.append(k)

        def execute(self):
            return True

    class FakeRedisClient:
        def flushdb(self):
            raise AssertionError("禁止调用 flushdb()")

        def pipeline(self):
            return FakePipe()

        def scan_iter(self, pattern):
            scanned_patterns.append(pattern)
            return [b"region:DEFAULT:key:a"]

    helper = RedisHelper.__new__(RedisHelper)
    helper.client = FakeRedisClient()
    helper._connect = lambda: None

    helper.clear(region=None)
    assert scanned_patterns[-1] == "region:*:key:*"
    assert deleted_keys == [b"region:DEFAULT:key:a"]

    helper.clear(region="evil*?")
    assert "%2A%3F" in scanned_patterns[-1]
    assert "evil*?" not in scanned_patterns[-1]

    # 异步版同样严禁 flushdb()
    async_deleted = []
    async_patterns = []

    class FakeAsyncPipe:
        async def __aenter__(self):
            return self

        async def __aexit__(self, *args):
            return False

        async def delete(self, k):
            async_deleted.append(k)

        async def execute(self):
            return True

    class FakeAsyncRedisClient:
        async def flushdb(self):
            raise AssertionError("异步缓存禁止调用 flushdb()")

        def pipeline(self):
            return FakeAsyncPipe()

        async def scan_iter(self, pattern):
            async_patterns.append(pattern)
            yield b"region:DEFAULT:key:b"

    async_helper = AsyncRedisHelper.__new__(AsyncRedisHelper)
    async_helper.client = FakeAsyncRedisClient()
    async_helper._connect = AsyncMock(return_value=async_helper.client)
    asyncio.run(async_helper.clear(region=None))
    assert async_patterns == ["region:*:key:*"]
    assert async_deleted == [b"region:DEFAULT:key:b"]


def test_redis_items_skips_unsigned_legacy_pickle_and_keeps_valid_keys():
    """外部 Redis 升级兼容：同步与异步 items() 遇到旧未签名 PICKLE 或篡改签名时逐条跳过，保留其余合法键。"""
    valid_json = serialize({"ok": 1})
    valid_signed_pickle = serialize({"a", "b"})
    legacy_unsigned_pickle = b"PICKLE\x00" + pickle.dumps({"legacy": True})
    tampered_pickle = valid_signed_pickle[:-1] + bytes([valid_signed_pickle[-1] ^ 0xFF])

    raw_store = {
        b"region:DEFAULT:key:k1_json": valid_json,
        b"region:DEFAULT:key:k2_legacy": legacy_unsigned_pickle,
        b"region:DEFAULT:key:k3_tampered": tampered_pickle,
        b"region:DEFAULT:key:k4_signed": valid_signed_pickle,
    }

    # 1. 同步 RedisHelper.items()
    class _FakeSyncRedis:
        def scan_iter(self, _pattern):
            return list(raw_store.keys())

        def get(self, key):
            return raw_store.get(key)

    sync_helper = RedisHelper.__new__(RedisHelper)
    sync_helper.client = _FakeSyncRedis()
    sync_helper._connect = lambda: None

    sync_items = list(sync_helper.items(region="DEFAULT"))
    assert sync_items == [
        ("k1_json", {"ok": 1}),
        ("k4_signed", {"a", "b"}),
    ]

    # 2. 异步 AsyncRedisHelper.items()
    class _FakeAsyncRedis:
        async def scan_iter(self, _pattern):
            for k in raw_store.keys():
                yield k

        async def get(self, key):
            return raw_store.get(key)

    async_helper = AsyncRedisHelper.__new__(AsyncRedisHelper)
    async_helper.client = _FakeAsyncRedis()
    async_helper._connect = AsyncMock(return_value=async_helper.client)

    async def _collect_async():
        return [item async for item in async_helper.items(region="DEFAULT")]

    async_items = asyncio.run(_collect_async())
    assert async_items == [
        ("k1_json", {"ok": 1}),
        ("k4_signed", {"a", "b"}),
    ]


def test_redis_bytes_hmac_and_cross_prefix_isolation(monkeypatch):
    """原始 bytes 走带域分离签名的 BYTES_HMAC，支持空字节、防篡改/防跨前缀重放，并兼容既有 PICKLE_HMAC bytes。"""
    from app.helper import redis as redis_mod

    png = _make_png_bytes()
    encoded = serialize(png)
    assert encoded.startswith(b"BYTES_HMAC\x00")
    assert deserialize(encoded) == png

    # 空字节也应合法往返
    empty_encoded = serialize(b"")
    assert empty_encoded.startswith(b"BYTES_HMAC\x00")
    assert deserialize(empty_encoded) == b""

    # 篡改载荷必须拒绝
    tampered = encoded[:-1] + bytes([encoded[-1] ^ 0xFF])
    with pytest.raises(ValueError, match="Invalid HMAC"):
        deserialize(tampered)

    # 跨前缀重放（把合法 BYTES_HMAC 载荷改成 PICKLE_HMAC 前缀）必须因域分离验签失败
    forged_pickle = b"PICKLE_HMAC\x00" + encoded.split(b"\x00", 1)[1]
    with pytest.raises(ValueError, match="Invalid HMAC"):
        deserialize(forged_pickle)

    # 兼容仍以旧 PICKLE_HMAC 封装的合法 bytes（升级过渡期同 SECRET_KEY）
    legacy_signed_bytes = redis_mod._serialize_signed_pickle(png)
    assert legacy_signed_bytes.startswith(b"PICKLE_HMAC\x00")
    assert deserialize(legacy_signed_bytes) == png

    # 更换 SECRET_KEY 后旧 BYTES_HMAC 必须验签失败
    monkeypatch.setattr(settings, "SECRET_KEY", "rotated-redis-hmac-key-2026")
    with pytest.raises(ValueError, match="Invalid HMAC"):
        deserialize(encoded)


def test_file_backend_blocks_path_traversal_and_absolute_paths(tmp_path):
    """FileBackend 与 AsyncFileBackend 严禁越出 self.base 写/读/删文件。"""
    cache_root = tmp_path / "cache"
    outside_file = tmp_path / "outside.txt"
    outside_file.write_bytes(b"precious")

    fb = FileBackend(base=cache_root)
    afb = AsyncFileBackend(base=cache_root)

    for bad_key in ("../../outside.txt", str(outside_file), "../escape/a.bin"):
        with pytest.raises(ValueError):
            fb.set(bad_key, b"overwrite", region="images")
        with pytest.raises(ValueError):
            fb.delete(bad_key, region="images")
        assert fb.exists(bad_key, region="images") is False
        assert fb.get(bad_key, region="images") is None

        with pytest.raises(ValueError):
            asyncio.run(afb.set(bad_key, b"overwrite", region="images"))
        with pytest.raises(ValueError):
            asyncio.run(afb.delete(bad_key, region="images"))
        assert asyncio.run(afb.exists(bad_key, region="images")) is False
        assert asyncio.run(afb.get(bad_key, region="images")) is None

    assert outside_file.read_bytes() == b"precious"


# ==================== Item 14: 多域日志 SSE 轮转、锁外 put、路径与配额 ====================


def test_logging_sse_survives_rollover_missing_file_without_nonetype_crash(tmp_path, monkeypatch):
    """日志轮转期间发生瞬时 FileNotFoundError 时 SSE 不应报 NoneType.readline 异常，恢复后正常推流。"""
    config_dir = tmp_path / "cfg"
    log_dir = config_dir / "logs"
    log_dir.mkdir(parents=True)
    log_file = log_dir / "moviepilot.log"
    log_file.write_text("line-before-rollover\n", encoding="utf-8")

    monkeypatch.setattr(settings, "CONFIG_DIR", str(config_dir))
    monkeypatch.setattr(system_endpoint, "_LOG_SSE_POLL_INTERVAL", 0.01)

    checks = 0

    class FakeReq:
        async def is_disconnected(self):
            nonlocal checks
            checks += 1
            if checks == 2:
                # 模拟轮转瞬间：截断/删除原文件后短暂缺失
                log_file.unlink()
            elif checks == 4:
                # 新轮转文件落盘
                log_file.write_text("line-after-rollover\n", encoding="utf-8")
            return checks > 6

    async def _collect():
        resp = await system_endpoint.get_logging(
            request=FakeReq(),
            length=50,
            logfile="moviepilot.log",
            _=SimpleNamespace(super_user=True),
        )
        return [chunk async for chunk in resp.body_iterator]

    chunks = asyncio.run(_collect())
    joined = "".join(chunks)
    assert "line-before-rollover" in joined
    assert "line-after-rollover" in joined
    assert "NoneType" not in joined
    assert "日志读取异常" not in joined


def test_log_sanitization_quota_zero_and_min_file_size(tmp_path, monkeypatch):
    """插件日志标签过滤路径穿越、LOG_TOTAL_MAX_SIZE_MB=0 正确禁用清理、LOG_MAX_FILE_SIZE 保底 >=1MB。"""
    assert "/" not in _sanitize_inline_tag("../../escaped")
    assert ".." not in _sanitize_inline_tag("../../escaped")
    assert _resolve_safe_child_log_path(tmp_path / "plugins", "../../escaped") is not None
    # 解析结果必须严格位于 plugins 目录内，绝不逃逸至 tmp_path
    resolved = _resolve_safe_child_log_path(tmp_path / "plugins", "../../escaped")
    assert (tmp_path / "plugins").resolve() in resolved.resolve().parents

    # LOG_TOTAL_MAX_SIZE_MB=0 应视为禁用配额清理，而非静默回退 200
    rotated = tmp_path / "moviepilot.log.1"
    rotated.write_bytes(b"x" * 1024)
    monkeypatch.setattr(log_settings, "LOG_TOTAL_MAX_SIZE_MB", 0)
    assert NonBlockingFileHandler.enforce_disk_quota(log_root=tmp_path) == 0
    assert rotated.exists()

    # LOG_MAX_FILE_SIZE <= 0 保底 1MB
    ls = LogSettings(LOG_MAX_FILE_SIZE=0)
    assert ls.LOG_MAX_FILE_SIZE_BYTES == 1024 * 1024


def test_non_blocking_file_handler_flush_does_not_hold_state_lock_when_queue_full():
    """队列满载时 flush() 不得持有 _state_lock 阻塞其他业务生产者线程。"""
    # 使用 object.__new__ 绕过单例 __new__，绝不污染全局日志处理器实例
    handler = object.__new__(NonBlockingFileHandler)
    handler._state_lock = threading.Lock()
    handler._handlers_lock = threading.RLock()
    handler._running = True
    handler._write_queue = queue.Queue(maxsize=1)
    handler._write_queue.put_nowait(LogEntry("info", "full", Path("/tmp/dummy.log")))
    handler._write_thread = SimpleNamespace(is_alive=lambda: True)
    handler._rotating_handlers = {}
    handler._handler_quotas = {}
    handler._debug_drop_ratio = 0.8
    handler._high_priority_levels = frozenset({"ERROR", "CRITICAL"})
    handler._high_priority_put_timeout = 0.05
    handler._dropped_debug_count = 0
    handler._dropped_overflow_count = 0

    flush_results = []
    flusher = threading.Thread(target=lambda: flush_results.append(handler.flush(timeout=0.3)))
    flusher.start()
    time.sleep(0.05)

    # 生产者线程在 flush() 阻塞等待入队期间必须能立即拿到 _state_lock 并快速非阻塞返回
    t0 = time.monotonic()
    enqueued = handler._write_non_blocking(LogEntry("info", "probe", Path("/tmp/dummy.log")))
    elapsed = time.monotonic() - t0
    flusher.join(timeout=2)

    assert enqueued is False
    assert elapsed < 0.15
    assert flush_results == [False]


# ==================== Item 15: MCP params 类型校验与 bool 防绕过 ====================


def test_mcp_rejects_non_dict_params_and_boolean_ids(monkeypatch):
    """MCP 拒绝 params=null/[] 返回 400 -32602，且 subscribe.delete/add 拒绝 bool 当 int。"""
    monkeypatch.setattr(settings, "API_TOKEN", "mcp_secret_token_123456")
    app = FastAPI()
    app.include_router(mcp_endpoint.router, prefix="/mcp")
    client = TestClient(app)
    headers = {"X-API-KEY": "mcp_secret_token_123456"}

    for bad_params in (None, [], "abc", 123):
        resp = client.post(
            "/mcp",
            headers=headers,
            json={"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": bad_params},
        )
        assert resp.status_code == 400
        assert resp.json()["error"]["code"] == -32602

    # bool 不得绕过 int 校验删除 id=1 订阅
    resp_del_bool = client.post(
        "/mcp",
        headers=headers,
        json={
            "jsonrpc": "2.0",
            "id": 2,
            "method": "tools/call",
            "params": {"name": "subscribe.delete", "arguments": {"id": True}},
        },
    )
    assert resp_del_bool.status_code == 400
    assert resp_del_bool.json()["error"]["code"] == -32602

    resp_add_bool = client.post(
        "/mcp",
        headers=headers,
        json={
            "jsonrpc": "2.0",
            "id": 3,
            "method": "tools/call",
            "params": {
                "name": "subscribe.add",
                "arguments": {"title": "测试剧", "season": True, "tmdbid": False},
            },
        },
    )
    assert resp_add_bool.status_code == 400
    assert resp_add_bool.json()["error"]["code"] == -32602


# ==================== Item 16: Webhook 大小上限、仅 form 解析、Header 鉴权与去重 ====================


def test_webhook_enforces_body_limit_header_auth_and_dedup(monkeypatch):
    """Webhook 限制请求体大小、JSON 不解析 form、支持 Header 鉴权并去重短窗口重复事件。"""
    monkeypatch.setattr(settings, "API_TOKEN", "wh_secret_token_123456")
    monkeypatch.setattr(webhook_endpoint, "_MAX_WEBHOOK_BODY_BYTES", 1024)
    dispatched = []
    monkeypatch.setattr(
        webhook_endpoint,
        "start_webhook_chain",
        lambda body, form, args: dispatched.append((body, form, dict(args))),
    )

    app = FastAPI()
    app.include_router(webhook_endpoint.router, prefix="/webhook")
    client = TestClient(app)

    # 1. 支持 Header 鉴权，JSON 请求 form 为 None
    payload = json.dumps({"Event": "playback.start", "Item": {"Name": "Demo"}}).encode("utf-8")
    r1 = client.post(
        "/webhook/?source=emby",
        content=payload,
        headers={"Content-Type": "application/json", "X-Webhook-Token": "wh_secret_token_123456"},
    )
    assert r1.status_code == 200
    assert len(dispatched) == 1
    assert dispatched[0][1] is None

    # 2. 短窗口重复事件被去重不再次入队
    r2 = client.post(
        "/webhook/?source=emby",
        content=payload,
        headers={"Content-Type": "application/json", "X-Webhook-Token": "wh_secret_token_123456"},
    )
    assert r2.status_code == 200
    assert len(dispatched) == 1

    # 3. 超过大小上限返回 413
    r_big = client.post(
        "/webhook/?source=emby",
        content=b"x" * 2048,
        headers={"Content-Type": "application/json", "X-Webhook-Token": "wh_secret_token_123456"},
    )
    assert r_big.status_code == 413


# ==================== Item 17: DirectoryHelper 空字段容错 ====================


def test_directory_helper_handles_none_priority_and_library_only_dirs(monkeypatch):
    """get_library_dirs 兼容 priority=None；get_dir 兼容无 download_path 的纯媒体库目录。"""
    dirs = [
        schemas.TransferDirectoryConf(
            name="纯媒体库",
            library_path="/media/movies",
            download_path=None,
            priority=None,
            monitor_type="downloader",
        ),
        schemas.TransferDirectoryConf(
            name="完整目录",
            library_path="/media/tv",
            download_path="/downloads/tv",
            priority=2,
            monitor_type="downloader",
        ),
    ]
    monkeypatch.setattr(DirectoryHelper, "get_dirs", staticmethod(lambda: dirs))

    lib_dirs = DirectoryHelper().get_library_dirs()
    assert [d.name for d in lib_dirs] == ["纯媒体库", "完整目录"]

    matched = DirectoryHelper().get_dir(media=None, src_path=Path("/downloads/tv/show.mkv"))
    assert matched is not None
    assert matched.name == "完整目录"


# ==================== Item 18: Settings 首次空环境自动生成 API_TOKEN ====================


def test_settings_auto_generates_api_token_in_empty_env(tmp_path, monkeypatch):
    """空 app.env 且未设环境变量时实例化 Settings() 必须自动生成有效 API_TOKEN 与持久化 SECRET_KEY。"""
    monkeypatch.delenv("API_TOKEN", raising=False)
    monkeypatch.delenv("SECRET_KEY", raising=False)
    empty_env = tmp_path / "app.env"
    empty_env.write_text("", encoding="utf-8")
    monkeypatch.setattr("app.core.config.SystemUtils.get_env_path", staticmethod(lambda: empty_env))
    monkeypatch.setattr("app.core.config.SystemUtils.get_config_path", staticmethod(lambda *_a, **_k: tmp_path))

    fresh_settings = Settings(_env_file=empty_env)
    assert fresh_settings.API_TOKEN is not None
    assert len(fresh_settings.API_TOKEN) >= 16
    assert fresh_settings.SECRET_KEY
    assert len(fresh_settings.SECRET_KEY) >= 32


def test_settings_persists_secret_key_across_restarts_without_leaking_plaintext(tmp_path, monkeypatch):
    """SECRET_KEY 首次启动自动持久化至 app.env 且跨重启稳定，日志严禁泄露明文，只读环境降级不崩溃。"""
    from app.core import config as config_mod

    monkeypatch.delenv("API_TOKEN", raising=False)
    monkeypatch.delenv("SECRET_KEY", raising=False)
    monkeypatch.delenv("RESOURCE_SECRET_KEY", raising=False)
    env_file = tmp_path / "app.env"
    env_file.write_text("", encoding="utf-8")
    monkeypatch.setattr("app.core.config.SystemUtils.get_env_path", staticmethod(lambda: env_file))
    monkeypatch.setattr("app.core.config.SystemUtils.get_config_path", staticmethod(lambda *_a, **_k: tmp_path))

    captured_logs: list[str] = []
    monkeypatch.setattr(config_mod.logger, "info", lambda msg, *_a, **_k: captured_logs.append(str(msg)))
    monkeypatch.setattr(config_mod.logger, "warning", lambda msg, *_a, **_k: captured_logs.append(str(msg)))

    first_boot = Settings(_env_file=env_file)
    assert first_boot.SECRET_KEY
    env_text = env_file.read_text(encoding="utf-8")
    assert f"SECRET_KEY='{first_boot.SECRET_KEY}'" in env_text
    # RESOURCE_SECRET_KEY 仍保持进程级随机，不写盘持久化
    assert "RESOURCE_SECRET_KEY=" not in env_text
    # 日志中严禁泄露 SECRET_KEY 明文
    assert all(first_boot.SECRET_KEY not in line for line in captured_logs)

    # 模拟容器重启：再次加载同一 app.env 必须复用完全相同的 SECRET_KEY，Redis 签名缓存持续命中
    second_boot = Settings(_env_file=env_file)
    assert second_boot.SECRET_KEY == first_boot.SECRET_KEY

    monkeypatch.setattr(settings, "SECRET_KEY", first_boot.SECRET_KEY)
    img_payload = serialize(b"\xff\xd8\xff\xe0poster-bytes")
    obj_payload = serialize({"tags", 42})
    monkeypatch.setattr(settings, "SECRET_KEY", second_boot.SECRET_KEY)
    assert deserialize(img_payload) == b"\xff\xd8\xff\xe0poster-bytes"
    assert deserialize(obj_payload) == {"tags", 42}

    # 空字符串 SECRET_KEY 触发替换时同样不得泄露新密钥明文
    captured_logs.clear()
    blank_env = tmp_path / "blank.env"
    blank_env.write_text("SECRET_KEY='   '\n", encoding="utf-8")
    monkeypatch.setattr("app.core.config.SystemUtils.get_env_path", staticmethod(lambda: blank_env))
    replaced_boot = Settings(_env_file=blank_env)
    assert replaced_boot.SECRET_KEY
    assert all(replaced_boot.SECRET_KEY not in line for line in captured_logs)

    # 显式环境变量优先且不回写 app.env
    env_override_file = tmp_path / "override.env"
    env_override_file.write_text("", encoding="utf-8")
    monkeypatch.setattr("app.core.config.SystemUtils.get_env_path", staticmethod(lambda: env_override_file))
    monkeypatch.setenv("SECRET_KEY", "explicit-docker-env-secret-key-2026")
    env_boot = Settings(_env_file=env_override_file)
    assert env_boot.SECRET_KEY == "explicit-docker-env-secret-key-2026"
    assert "SECRET_KEY=" not in env_override_file.read_text(encoding="utf-8")

    # 只读文件系统写盘失败时降级使用内存随机密钥，不阻断启动
    monkeypatch.delenv("SECRET_KEY", raising=False)
    ro_env = tmp_path / "ro.env"
    ro_env.write_text("", encoding="utf-8")
    monkeypatch.setattr("app.core.config.SystemUtils.get_env_path", staticmethod(lambda: ro_env))
    monkeypatch.setattr(config_mod, "set_key", Mock(side_effect=PermissionError("read-only filesystem")))
    ro_boot = Settings(_env_file=ro_env)
    assert ro_boot.SECRET_KEY and len(ro_boot.SECRET_KEY) >= 32


# ==================== Item 19: AES 中文 UTF-8 字节填充 ====================


def test_aes_encrypt_decrypt_supports_multibyte_chinese_and_ascii():
    """aes_encrypt/aes_decrypt 按 UTF-8 字节标准 PKCS7 填充，支持中文与 Emoji。"""
    key = "1234567890123456"
    for plain in ("测试", "电影海报中文内容🎬1234567890", "ASCII-only-text"):
        encrypted = security.aes_encrypt(plain, key)
        assert encrypted
        assert security.aes_decrypt(encrypted, key) == plain


# ==================== Item 20: Dashboard 异步 DB 注入与 limit 上限 ====================


def test_dashboard_transfer_uses_async_db_and_schedule_history_bounds_limit():
    """dashboard.transfer 使用 get_async_db；schedule_history 同步执行并限制 limit<=1000。"""
    import inspect

    transfer_db_dep = inspect.signature(dashboard_endpoint.transfer).parameters["db"].default.dependency
    assert transfer_db_dep is get_async_db

    assert not inspect.iscoroutinefunction(dashboard_endpoint.schedule_history)
    app = FastAPI()
    app.dependency_overrides[get_current_admin] = lambda: SimpleNamespace(name="admin")
    app.include_router(dashboard_endpoint.router, prefix="/dashboard")
    client = TestClient(app)
    assert client.get("/dashboard/schedule/history?limit=99999").status_code == 422
    assert client.get("/dashboard/schedule/history?limit=0").status_code == 422


# ==================== Item 21: CookieCloudHelper 健壮性与路径穿越防护 ====================


def test_cookiecloud_helper_handles_non_list_fields_missing_name_and_path_traversal(tmp_path, monkeypatch):
    """CookieCloudHelper 容忍非 list 字段和缺失 name 键，并拦截本地路径穿越。"""
    monkeypatch.setattr(settings, "COOKIECLOUD_ENABLE_LOCAL", True)
    monkeypatch.setattr(settings, "COOKIECLOUD_KEY", "../../outside")
    monkeypatch.setattr(settings, "COOKIECLOUD_PASSWORD", "pwd")
    monkeypatch.setattr(settings, "CONFIG_DIR", str(tmp_path))

    (tmp_path / "outside.json").write_text(json.dumps({"encrypted": "boom"}), encoding="utf-8")
    helper = CookieCloudHelper()
    cookies, err = helper.download()
    assert cookies == {}
    assert err

    # 解密结果缺少 cookie_data、顶层含非 list 字段 update_time 及缺 name 键时不崩溃
    from app.utils.crypto import CryptoJsUtils

    monkeypatch.setattr(settings, "COOKIECLOUD_KEY", "validuuid123")
    cookie_dir = settings.COOKIE_PATH
    cookie_dir.mkdir(parents=True, exist_ok=True)
    raw_payload = {
        "update_time": "2026-12-05T00:00:00Z",
        "example.com": [
            {"domain": ".example.com", "value": "no-name"},
            {"domain": ".example.com", "name": "sid", "value": "abc123"},
        ],
    }
    monkeypatch.setattr(
        CryptoJsUtils,
        "decrypt",
        staticmethod(lambda *_a, **_k: json.dumps(raw_payload).encode("utf-8")),
    )
    (cookie_dir / "validuuid123.json").write_text(
        json.dumps({"encrypted": "dummy"}), encoding="utf-8"
    )
    parsed_cookies, err2 = CookieCloudHelper().download()
    assert err2 == ""
    assert parsed_cookies == {"example.com": "sid=abc123"}

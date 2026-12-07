"""P1-3：用户级个人 MCP API 密钥及按用户实时权限隔离完整回归测试。"""

from __future__ import annotations

import importlib
import json
from datetime import timedelta
from types import SimpleNamespace

import httpx
import pytest
import sqlalchemy as sa
from alembic.migration import MigrationContext
from alembic.operations import Operations
from fastapi import FastAPI
from sqlalchemy.orm import sessionmaker

from app.api.endpoints import mcp as mcp_endpoint
from app.api.endpoints import user as user_endpoint
from app.chain.subscribe import SubscribeChain
from app.core.config import settings
from app.core.security import create_access_token, get_password_hash
from app.db import Base, get_async_db, get_db
from app.db.mcpapikey_oper import MAX_MCP_KEYS_PER_USER, McpApiKeyOper, utc_now_naive
from app.db.models.mcpapikey import McpApiKey
from app.db.models.user import User
from app.db.subscribe_oper import SubscribeOper

pytestmark = pytest.mark.anyio

GLOBAL_API_TOKEN = "global-mcp-admin-token"


@pytest.fixture()
def anyio_backend():
    return "asyncio"


def _make_rpc(method: str, params=None, req_id=1) -> dict:
    payload = {"jsonrpc": "2.0", "method": method, "id": req_id}
    if params is not None:
        payload["params"] = params
    return payload


class _FakeCol:
    def __init__(self, name: str) -> None:
        self.name = name


class _FakeSub:
    __table__ = SimpleNamespace(
        columns=[_FakeCol(n) for n in ("id", "name", "state", "username", "type")]
    )

    def __init__(self, sid: int, name: str, username: str, state: str = "R") -> None:
        self.id = sid
        self.name = name
        self.username = username
        self.state = state
        self.type = "电视剧"


@pytest.fixture()
def isolated_mcp_env(tmp_path, monkeypatch):
    """构建带独立 SQLite 数据库、完整 user + mcp 路由与管理员/普通双账号的测试应用。"""
    db_file = tmp_path / "mcp_keys_test.db"
    engine = sa.create_engine(
        f"sqlite:///{db_file}",
        connect_args={"check_same_thread": False},
    )
    SessionLocal = sessionmaker(autocommit=False, autoflush=False, bind=engine)
    Base.metadata.create_all(bind=engine)

    # 重定向模型与 DbOper 的默认会话工厂至隔离 SQLite
    import app.db as app_db
    import app.db.mcpapikey_oper as mcpkey_oper_mod
    import app.db.user_oper as user_oper_mod

    monkeypatch.setattr(app_db, "SessionFactory", SessionLocal)
    monkeypatch.setattr(settings, "API_TOKEN", GLOBAL_API_TOKEN)
    monkeypatch.setattr(settings, "SUPERUSER", "admin")

    # 创建规范超级管理员与普通用户
    with SessionLocal() as db:
        admin_user = User(
            name="admin",
            email="admin@example.com",
            hashed_password=get_password_hash("Admin@123"),
            is_active=True,
            is_superuser=True,
            notification_identity="ident-admin-001",
        )
        alice_user = User(
            name="alice",
            email="alice@example.com",
            hashed_password=get_password_hash("Alice@123"),
            is_active=True,
            is_superuser=False,
            notification_identity="ident-alice-001",
        )
        db.add_all([admin_user, alice_user])
        db.commit()
        db.refresh(admin_user)
        db.refresh(alice_user)
        admin_id = int(admin_user.id)
        alice_id = int(alice_user.id)

    # 覆盖 FastAPI async DB 依赖和 UserOper 异步查询，直接使用独立 SQLite
    async def _override_get_async_db():
        yield None

    def _override_get_db():
        db = SessionLocal()
        try:
            yield db
        finally:
            db.close()

    async def _fake_user_async_get(cls, db, rid):
        with SessionLocal() as s:
            return s.query(User).filter(User.id == int(rid)).first()

    async def _fake_user_async_get_by_id(cls, db, user_id):
        with SessionLocal() as s:
            return s.query(User).filter(User.id == int(user_id)).first()

    monkeypatch.setattr(User, "async_get", classmethod(_fake_user_async_get))
    monkeypatch.setattr(User, "async_get_by_id", classmethod(_fake_user_async_get_by_id))
    # 确保同步 User.get_by_id 在 db=None 时也用本隔离 SessionLocal
    monkeypatch.setattr(
        User,
        "get_by_id",
        classmethod(
            lambda cls, db, user_id: (
                db.query(cls).filter(cls.id == int(user_id)).first()
                if db is not None
                else SessionLocal().query(cls).filter(cls.id == int(user_id)).first()
            )
        ),
    )
    # 覆盖 Oper 默认 db 为新建隔离 Session
    monkeypatch.setattr(
        mcpkey_oper_mod,
        "McpApiKeyOper",
        lambda db=None: McpApiKeyOper(db or SessionLocal()),
    )
    monkeypatch.setattr(
        mcp_endpoint,
        "McpApiKeyOper",
        lambda db=None: McpApiKeyOper(db or SessionLocal()),
    )
    monkeypatch.setattr(
        user_oper_mod,
        "UserOper",
        lambda db=None: user_oper_mod.UserOper(db or SessionLocal()),
    )

    app = FastAPI()
    app.include_router(mcp_endpoint.router, prefix="/api/v1/mcp")
    app.include_router(user_endpoint.router, prefix="/api/v1/user")
    app.dependency_overrides[get_async_db] = _override_get_async_db
    app.dependency_overrides[get_db] = _override_get_db

    admin_jwt = create_access_token(
        userid=admin_id,
        username="admin",
        super_user=True,
        level=2,
    )
    alice_jwt = create_access_token(
        userid=alice_id,
        username="alice",
        super_user=False,
        level=1,
    )

    yield SimpleNamespace(
        app=app,
        SessionLocal=SessionLocal,
        engine=engine,
        admin_id=admin_id,
        alice_id=alice_id,
        admin_jwt=admin_jwt,
        alice_jwt=alice_jwt,
    )
    engine.dispose()


def test_alembic_mcpapikey_migration_idempotent(tmp_path) -> None:
    """验证 a4b5c6d7e8f9 迁移的 upgrade 幂等与 downgrade 清理。"""
    engine = sa.create_engine(f"sqlite:///{tmp_path / 'mig_mcp.db'}")
    with engine.begin() as conn:
        conn.execute(sa.text("CREATE TABLE user (id INTEGER PRIMARY KEY, name VARCHAR NOT NULL)"))

    mig = importlib.import_module("database.versions.a4b5c6d7e8f9_add_mcp_api_key")
    with engine.begin() as conn:
        ctx = MigrationContext.configure(conn)
        with Operations.context(ctx):
            mig.upgrade()
            mig.upgrade()  # 二次执行幂等无异常
        assert "mcpapikey" in sa.inspect(conn).get_table_names()

        with Operations.context(ctx):
            mig.downgrade()
            mig.downgrade()
        assert "mcpapikey" not in sa.inspect(conn).get_table_names()
    engine.dispose()


async def test_personal_mcp_key_crud_guards_and_admin_audit(isolated_mcp_env) -> None:
    """验证密钥自助创建/列表脱敏/吊销、非交互凭证拒绝、禁用于普通 REST 与管理员审计吊销。"""
    env = isolated_mcp_env
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=env.app), base_url="http://testserver"
    ) as client:
        # 1) 普通用户通过网页 JWT 创建个人密钥
        r_create = await client.post(
            "/api/v1/mcp/keys",
            headers={"Authorization": f"Bearer {env.alice_jwt}"},
            json={"name": "Alice Claude", "expires_days": 30},
        )
        assert r_create.status_code == 200
        assert "no-store" in r_create.headers.get("cache-control", "")
        created = r_create.json()
        assert created["name"] == "Alice Claude"
        assert created["api_key"].startswith("mpm_")
        assert created["key_prefix"].startswith("mpm_")
        assert created["expires_at"] is not None
        assert created["is_expired"] is False
        alice_key = created["api_key"]
        alice_key_id = created["key_id"]

        # 2) 列表不返回明文也不返回哈希
        r_list = await client.get(
            "/api/v1/mcp/keys",
            headers={"Authorization": f"Bearer {env.alice_jwt}"},
        )
        assert r_list.status_code == 200
        rows = r_list.json()
        assert len(rows) == 1
        assert "api_key" not in rows[0]
        assert "key_hash" not in rows[0]
        assert rows[0]["key_id"] == alice_key_id

        # 3) 数据库仅存摘要，不存明文
        with env.SessionLocal() as db:
            db_row = db.query(McpApiKey).filter(McpApiKey.key_id == alice_key_id).one()
            assert db_row.key_hash != alice_key
            assert alice_key not in (db_row.key_prefix or "")

        # 4) 全局 API_TOKEN 与个人 MCP 密钥本身均不得调用 /mcp/keys 管理端点
        r_by_api_token = await client.get(
            "/api/v1/mcp/keys", headers={"X-API-KEY": GLOBAL_API_TOKEN}
        )
        assert r_by_api_token.status_code == 403

        r_by_personal = await client.get(
            "/api/v1/mcp/keys", headers={"X-API-KEY": alice_key}
        )
        assert r_by_personal.status_code in (401, 403)

        # 5) 个人 MCP 密钥不可调用普通业务 REST 接口
        r_rest_user = await client.get(
            "/api/v1/user/current", headers={"X-API-KEY": alice_key}
        )
        assert r_rest_user.status_code == 401

        # 6) 个人 MCP 密钥严禁通过 URL ?apikey= 传递
        r_query = await client.post(
            f"/api/v1/mcp?apikey={alice_key}",
            json=_make_rpc("ping"),
        )
        assert r_query.status_code == 401

        # 7) 普通用户无权调用管理员审计接口；管理员可审计并强制吊销指定用户密钥
        r_forbid_audit = await client.get(
            f"/api/v1/mcp/keys/users/{env.alice_id}",
            headers={"Authorization": f"Bearer {env.alice_jwt}"},
        )
        assert r_forbid_audit.status_code == 403

        r_admin_list = await client.get(
            f"/api/v1/mcp/keys/users/{env.alice_id}",
            headers={"Authorization": f"Bearer {env.admin_jwt}"},
        )
        assert r_admin_list.status_code == 200
        assert len(r_admin_list.json()) == 1

        r_admin_del = await client.delete(
            f"/api/v1/mcp/keys/users/{env.alice_id}/{alice_key_id}",
            headers={"Authorization": f"Bearer {env.admin_jwt}"},
        )
        assert r_admin_del.status_code == 200
        assert r_admin_del.json()["success"] is True

        # 吊销后立即失效
        r_after_revoke = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("ping"),
        )
        assert r_after_revoke.status_code == 401


async def test_personal_mcp_key_realtime_permission_isolation(
    isolated_mcp_env, monkeypatch
) -> None:
    """验证普通用户工具/资源/提示词裁剪、本人订阅隔离、管理员全量权限及账号变更实时生效。"""
    env = isolated_mcp_env
    subs = [
        _FakeSub(1, "Alice 的剧", "alice", "R"),
        _FakeSub(2, "Admin 的剧", "admin", "R"),
    ]
    captured_add = {}

    monkeypatch.setattr(SubscribeOper, "list", lambda self, state=None: list(subs))
    monkeypatch.setattr(
        SubscribeOper,
        "get",
        lambda self, sid: next((s for s in subs if s.id == sid), None),
    )

    async def _fake_async_add(self, **kwargs):
        captured_add.update(kwargs)
        return 101, "ok"

    monkeypatch.setattr(SubscribeChain, "async_add", _fake_async_add)

    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=env.app), base_url="http://testserver"
    ) as client:
        # 签发普通用户与管理员的个人 MCP 密钥
        alice_key = (
            await client.post(
                "/api/v1/mcp/keys",
                headers={"Authorization": f"Bearer {env.alice_jwt}"},
                json={"name": "Alice Key"},
            )
        ).json()["api_key"]
        admin_key = (
            await client.post(
                "/api/v1/mcp/keys",
                headers={"Authorization": f"Bearer {env.admin_jwt}"},
                json={"name": "Admin Key"},
            )
        ).json()["api_key"]

        # 1) 普通用户 tools/list & resources/list & prompts/list 裁剪管理员项
        r_tools = await client.post(
            "/api/v1/mcp",
            headers={"Authorization": f"Bearer {alice_key}"},
            json=_make_rpc("tools/list"),
        )
        assert r_tools.status_code == 200
        alice_tool_names = {t["name"] for t in r_tools.json()["result"]["tools"]}
        assert {"media.search", "subscribe.list", "subscribe.add"} <= alice_tool_names
        assert "system.logs" not in alice_tool_names
        assert "site.list" not in alice_tool_names
        assert "download.control" not in alice_tool_names
        assert "workflow.run" not in alice_tool_names

        r_res = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("resources/list"),
        )
        alice_uris = {r["uri"] for r in r_res.json()["result"]["resources"]}
        assert alice_uris == {"moviepilot://subscribes/active"}

        # 2) 普通用户强行调用管理员工具/资源返回 403
        r_call_admin = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("tools/call", {"name": "system.logs", "arguments": {}}),
        )
        assert r_call_admin.status_code == 403

        r_rest_admin = await client.post(
            "/api/v1/mcp/tools/call",
            headers={"X-API-KEY": alice_key},
            json={"tool_name": "site.list", "arguments": {}},
        )
        assert r_rest_admin.status_code == 403

        r_read_admin_res = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("resources/read", {"uri": "moviepilot://sites/status"}),
        )
        assert r_read_admin_res.status_code == 403

        # 3) 普通用户订阅数据严格隔离：只看自己的，添加绑定本人用户名，删改他人订阅 403
        r_sub_list = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("tools/call", {"name": "subscribe.list", "arguments": {}}),
        )
        assert r_sub_list.status_code == 200
        alice_subs = json.loads(r_sub_list.json()["result"]["content"][0]["text"])
        assert [s["id"] for s in alice_subs] == [1]

        r_sub_res = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("resources/read", {"uri": "moviepilot://subscribes/active"}),
        )
        active_subs = json.loads(r_sub_res.json()["result"]["contents"][0]["text"])
        assert [s["id"] for s in active_subs] == [1]

        r_sub_add = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("tools/call", {"name": "subscribe.add", "arguments": {"title": "新番"}}),
        )
        assert r_sub_add.status_code == 200
        assert captured_add["username"] == "alice"

        r_del_other = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("tools/call", {"name": "subscribe.delete", "arguments": {"id": 2}}),
        )
        assert r_del_other.status_code == 403

        r_search_all = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("tools/call", {"name": "subscribe.search", "arguments": {}}),
        )
        assert r_search_all.status_code == 403

        # 4) 管理员个人密钥享有全量工具与全部订阅
        r_admin_tools = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": admin_key},
            json=_make_rpc("tools/list"),
        )
        assert len(r_admin_tools.json()["result"]["tools"]) == len(mcp_endpoint.MCP_TOOLS)

        # 5) 实时权限变更生效：管理员被取消超级权限后立即失去管理员工具
        with env.SessionLocal() as db:
            adm = db.query(User).filter(User.id == env.admin_id).one()
            adm.is_superuser = False
            db.commit()
        r_demoted = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": admin_key},
            json=_make_rpc("tools/call", {"name": "site.list", "arguments": {}}),
        )
        assert r_demoted.status_code == 403

        # 6) 账号停用后下一次请求立即返回 401
        with env.SessionLocal() as db:
            alice = db.query(User).filter(User.id == env.alice_id).one()
            alice.is_active = False
            db.commit()
        r_disabled = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("ping"),
        )
        assert r_disabled.status_code == 401

        # 7) 删号重建（notification_identity 变更）后旧密钥立即失效
        with env.SessionLocal() as db:
            alice = db.query(User).filter(User.id == env.alice_id).one()
            alice.is_active = True
            alice.notification_identity = "ident-alice-recreated"
            db.commit()
        r_recreated = await client.post(
            "/api/v1/mcp",
            headers={"X-API-KEY": alice_key},
            json=_make_rpc("ping"),
        )
        assert r_recreated.status_code == 401


def test_personal_mcp_key_expiry_and_limit_cleanup(isolated_mcp_env) -> None:
    """验证过期密钥自动拒绝与 20 把上限/自动清理机制。"""
    env = isolated_mcp_env
    with env.SessionLocal() as db:
        alice = db.query(User).filter(User.id == env.alice_id).one()
        oper = McpApiKeyOper(db)

        # 塞入一把已过期密钥，authenticate 应返回 None，并在后续创建时被自动清理
        expired_rec, expired_plain = oper.create_for_user(alice, name="Expired", expires_days=1)
        expired_row = db.query(McpApiKey).filter(McpApiKey.key_id == expired_rec.key_id).one()
        expired_row.expires_at = utc_now_naive() - timedelta(minutes=5)
        db.commit()
        assert oper.authenticate(expired_plain) is None

        # 创建满 20 把活跃密钥
        for idx in range(MAX_MCP_KEYS_PER_USER):
            oper.create_for_user(alice, name=f"Key-{idx}")

        # 过期旧密钥应已被清理
        assert db.query(McpApiKey).filter(McpApiKey.key_id == expired_rec.key_id).first() is None

        # 第 21 把应拒绝
        with pytest.raises(ValueError, match=str(MAX_MCP_KEYS_PER_USER)):
            oper.create_for_user(alice, name="Overflow")

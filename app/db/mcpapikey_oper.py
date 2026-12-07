"""用户级个人 MCP API 密钥生成、校验、清理与吊销操作层。"""

from __future__ import annotations

import hashlib
import hmac
import secrets
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from typing import List, Optional, Tuple
from uuid import uuid4

from app.db import DbOper
from app.db.models.mcpapikey import McpApiKey
from app.db.models.user import User

MCP_PERSONAL_KEY_PREFIX = "mpm_"
MAX_MCP_KEYS_PER_USER = 20
LAST_USED_THROTTLE_SECONDS = 60


@dataclass(frozen=True)
class McpApiKeySnapshot:
    """脱离 SQLAlchemy Session 的个人 MCP 密钥只读快照，安全跨线程传递。"""

    id: int
    user_id: int
    owner_identity: str
    key_id: str
    key_prefix: str
    name: str
    created_at: Optional[datetime]
    expires_at: Optional[datetime]
    last_used_at: Optional[datetime]


@dataclass(frozen=True)
class McpUserSnapshot:
    """脱离 SQLAlchemy Session 的用户实时状态快照。"""

    id: int
    name: str
    is_active: bool
    is_superuser: bool
    notification_identity: str


def utc_now_naive() -> datetime:
    """获取不带 tzinfo 的 UTC 当前时间。"""
    return datetime.now(timezone.utc).replace(tzinfo=None)


def format_utc_iso(dt: Optional[datetime]) -> Optional[str]:
    """将数据库 UTC 时间格式化为带 Z 后缀的 ISO 8601 字符串。"""
    if dt is None:
        return None
    if dt.tzinfo is not None:
        dt = dt.astimezone(timezone.utc).replace(tzinfo=None)
    return dt.replace(microsecond=0).isoformat() + "Z"


def is_personal_mcp_key(candidate: Optional[str]) -> bool:
    """判断凭证是否为个人 MCP API 密钥格式（以 `mpm_` 开头）。"""
    return isinstance(candidate, str) and candidate.startswith(MCP_PERSONAL_KEY_PREFIX)


def hash_mcp_key(raw_key: str) -> str:
    """计算个人 MCP 密钥的 SHA-256 十六进制摘要。"""
    return hashlib.sha256(raw_key.encode("utf-8")).hexdigest()


def is_key_expired(
    record: McpApiKey | McpApiKeySnapshot, now: Optional[datetime] = None
) -> bool:
    """判断密钥记录是否已过期。"""
    if record.expires_at is None:
        return False
    ref = now or utc_now_naive()
    exp = record.expires_at
    if exp.tzinfo is not None:
        exp = exp.astimezone(timezone.utc).replace(tzinfo=None)
    return exp <= ref


def _owner_identity_for_user(user: User) -> str:
    """提取账号的不可变归属标识，兜底兼容测试构造的无该字段轻量对象。"""
    identity = getattr(user, "notification_identity", None)
    if identity:
        return str(identity)
    return f"user:{getattr(user, 'id', 0)}:{getattr(user, 'name', '')}"


def _snapshot_key(row: McpApiKey) -> McpApiKeySnapshot:
    """趁 Session 活跃时物化 McpApiKey ORM 字段为不可变快照。"""
    return McpApiKeySnapshot(
        id=int(row.id or 0),
        user_id=int(row.user_id),
        owner_identity=str(row.owner_identity),
        key_id=str(row.key_id),
        key_prefix=str(row.key_prefix),
        name=str(row.name),
        created_at=row.created_at,
        expires_at=row.expires_at,
        last_used_at=row.last_used_at,
    )


def _snapshot_user(user: User) -> McpUserSnapshot:
    """趁 Session 活跃时物化 User 实时状态为不可变快照。"""
    return McpUserSnapshot(
        id=int(user.id),
        name=str(user.name),
        is_active=bool(user.is_active),
        is_superuser=bool(user.is_superuser),
        notification_identity=_owner_identity_for_user(user),
    )


class McpApiKeyOper(DbOper):
    """用户级个人 MCP API 密钥数据库操作封装。"""

    def _cleanup_stale_keys(self, user_id: int, owner_identity: str, now: datetime) -> None:
        """清理同一用户 ID 下已过期或旧账号身份残留的密钥记录。"""
        all_rows = McpApiKey.list_by_user(self._db, user_id=user_id)
        for row in all_rows:
            if row.owner_identity != owner_identity or is_key_expired(row, now):
                row.delete(self._db, row.id)

    def list_for_user(self, user: User) -> List[McpApiKeySnapshot]:
        """列出归属当前活跃账号身份的个人 MCP 密钥快照（按创建时间倒序）。"""
        owner_identity = _owner_identity_for_user(user)
        rows = McpApiKey.list_by_user(
            self._db, user_id=int(user.id), owner_identity=owner_identity
        )
        return [_snapshot_key(row) for row in rows]

    def create_for_user(
        self,
        user: User,
        *,
        name: str,
        expires_days: Optional[int] = None,
    ) -> Tuple[McpApiKeySnapshot, str]:
        """
        为指定用户签发一把新的个人 MCP API 密钥，返回 `(只读快照, 一次性明文密钥)`。

        创建前自动清理已过期及旧账号身份残留密钥；超过上限时抛出 ValueError。
        """
        clean_name = name.strip()
        if not clean_name or len(clean_name) > 64:
            raise ValueError("密钥备注名称长度需在 1 到 64 个字符之间")

        now = utc_now_naive()
        owner_identity = _owner_identity_for_user(user)
        self._cleanup_stale_keys(int(user.id), owner_identity, now)

        active_rows = McpApiKey.list_by_user(
            self._db, user_id=int(user.id), owner_identity=owner_identity
        )
        active_count = sum(1 for row in active_rows if not is_key_expired(row, now))
        if active_count >= MAX_MCP_KEYS_PER_USER:
            raise ValueError(f"每个账号最多同时持有 {MAX_MCP_KEYS_PER_USER} 把未过期 MCP 密钥")

        expires_at: Optional[datetime] = None
        if expires_days is not None:
            if expires_days < 1 or expires_days > 3650:
                raise ValueError("密钥有效期天数需在 1 到 3650 之间")
            expires_at = now + timedelta(days=expires_days)

        key_id = uuid4().hex
        secret_part = secrets.token_urlsafe(32)
        plaintext = f"{MCP_PERSONAL_KEY_PREFIX}{key_id}.{secret_part}"
        key_prefix = f"{MCP_PERSONAL_KEY_PREFIX}{key_id[:8]}..."

        record = McpApiKey(
            user_id=int(user.id),
            owner_identity=owner_identity,
            key_id=key_id,
            key_hash=hash_mcp_key(plaintext),
            key_prefix=key_prefix,
            name=clean_name,
            created_at=now,
            expires_at=expires_at,
            last_used_at=None,
        )
        record.create(self._db)
        snapshot = McpApiKeySnapshot(
            id=int(getattr(record, "id", 0) or 0),
            user_id=int(user.id),
            owner_identity=owner_identity,
            key_id=key_id,
            key_prefix=key_prefix,
            name=clean_name,
            created_at=now,
            expires_at=expires_at,
            last_used_at=None,
        )
        return snapshot, plaintext

    def revoke_for_user(self, user: User, key_id: str) -> bool:
        """吊销当前用户本人的一把密钥。"""
        owner_identity = _owner_identity_for_user(user)
        return McpApiKey.delete_by_key_id(
            self._db,
            user_id=int(user.id),
            key_id=key_id,
            owner_identity=owner_identity,
        )

    def revoke_by_admin(self, user_id: int, key_id: str) -> bool:
        """超级管理员按用户 ID 与 key_id 强制吊销指定密钥。"""
        return McpApiKey.delete_by_key_id(
            self._db,
            user_id=int(user_id),
            key_id=key_id,
        )

    def authenticate(
        self, raw_key: str
    ) -> Optional[Tuple[McpApiKeySnapshot, McpUserSnapshot]]:
        """
        校验个人 MCP 密钥并实时回查归属用户状态与不可变身份。

        - 密钥不存在、摘要不等、已过期、用户不存在、用户被停用或账号已删号重建时返回 None；
        - 校验通过后按 60 秒节流窗口更新 `last_used_at`。
        """
        if not is_personal_mcp_key(raw_key):
            return None
        body = raw_key[len(MCP_PERSONAL_KEY_PREFIX) :]
        if "." not in body:
            return None
        key_id_part, secret_part = body.split(".", 1)
        if not key_id_part or not secret_part:
            return None

        digest = hash_mcp_key(raw_key)
        record = McpApiKey.get_by_key_hash(self._db, digest)
        if not record:
            return None
        if not hmac.compare_digest(str(record.key_hash), digest):
            return None
        if not hmac.compare_digest(str(record.key_id), key_id_part):
            return None

        now = utc_now_naive()
        if is_key_expired(record, now):
            return None

        user = User.get_by_id(self._db, int(record.user_id))
        if not user or not user.is_active:
            return None
        if _owner_identity_for_user(user) != str(record.owner_identity):
            return None

        key_snap = _snapshot_key(record)
        user_snap = _snapshot_user(user)

        # 节流更新最近使用时间，避免高频调用造成数据库写锁争用
        last_used = key_snap.last_used_at
        if last_used is None or (now - last_used).total_seconds() >= LAST_USED_THROTTLE_SECONDS:
            try:
                record.touch_last_used(self._db, now)
            except Exception:
                pass

        return key_snap, user_snap

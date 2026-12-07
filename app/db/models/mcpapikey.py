"""用户级个人 MCP API 密钥 ORM 模型。"""

from datetime import datetime, timezone
from typing import List, Optional

from sqlalchemy import Column, DateTime, ForeignKey, Integer, String, select
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app.db import (
    Base,
    async_db_query,
    async_db_update,
    db_query,
    db_update,
    get_id_column,
)


def _utc_now_naive() -> datetime:
    """返回去掉 tzinfo 的 UTC 当前时间，确保 SQLite 与 PostgreSQL 比较行为一致。"""
    return datetime.now(timezone.utc).replace(tzinfo=None)


class McpApiKey(Base):
    """
    用户级个人 MCP API 密钥表（仅存储 SHA-256 摘要与脱敏前缀，绝不存储明文）。
    """

    # 主键 ID
    id = get_id_column()
    # 归属用户 ID
    user_id = Column(Integer, ForeignKey("user.id"), nullable=False, index=True)
    # 绑定账号不可变身份（user.notification_identity），防止主键复用或删号重建继承旧密钥
    owner_identity = Column(String(64), nullable=False, index=True)
    # 公开密钥标识（UUID hex），用于吊销与审计定位
    key_id = Column(String(64), nullable=False, unique=True, index=True)
    # 完整密钥的 SHA-256 十六进制摘要
    key_hash = Column(String(128), nullable=False, unique=True, index=True)
    # 脱敏展示前缀（如 mpm_a1b2c3d4...）
    key_prefix = Column(String(32), nullable=False)
    # 用户备注名称
    name = Column(String(128), nullable=False)
    # 创建时间（UTC）
    created_at = Column(DateTime, default=_utc_now_naive, nullable=False)
    # 可选过期时间（UTC，None 表示永不过期）
    expires_at = Column(DateTime, nullable=True)
    # 最近使用时间（UTC，节流写入）
    last_used_at = Column(DateTime, nullable=True)

    @classmethod
    @db_query
    def get_by_key_hash(cls, db: Session, key_hash: str) -> Optional["McpApiKey"]:
        """按 SHA-256 摘要查询密钥记录。"""
        return db.query(cls).filter(cls.key_hash == key_hash).first()

    @classmethod
    @async_db_query
    async def async_get_by_key_hash(
        cls, db: AsyncSession, key_hash: str
    ) -> Optional["McpApiKey"]:
        """异步按 SHA-256 摘要查询密钥记录。"""
        result = await db.execute(select(cls).filter(cls.key_hash == key_hash))
        return result.scalars().first()

    @classmethod
    @db_query
    def list_by_user(
        cls, db: Session, user_id: int, owner_identity: Optional[str] = None
    ) -> List["McpApiKey"]:
        """查询指定用户（及匹配身份）的个人 MCP 密钥列表，按创建时间倒序。"""
        query = db.query(cls).filter(cls.user_id == user_id)
        if owner_identity:
            query = query.filter(cls.owner_identity == owner_identity)
        return query.order_by(cls.created_at.desc(), cls.id.desc()).all()

    @classmethod
    @async_db_query
    async def async_list_by_user(
        cls, db: AsyncSession, user_id: int, owner_identity: Optional[str] = None
    ) -> List["McpApiKey"]:
        """异步查询指定用户（及匹配身份）的个人 MCP 密钥列表，按创建时间倒序。"""
        stmt = select(cls).filter(cls.user_id == user_id)
        if owner_identity:
            stmt = stmt.filter(cls.owner_identity == owner_identity)
        stmt = stmt.order_by(cls.created_at.desc(), cls.id.desc())
        result = await db.execute(stmt)
        return list(result.scalars().all())

    @classmethod
    @db_update
    def delete_by_key_id(
        cls,
        db: Session,
        user_id: int,
        key_id: str,
        owner_identity: Optional[str] = None,
    ) -> bool:
        """按用户与 key_id 删除吊销密钥。"""
        query = db.query(cls).filter(cls.user_id == user_id, cls.key_id == key_id)
        if owner_identity:
            query = query.filter(cls.owner_identity == owner_identity)
        record = query.first()
        if not record:
            return False
        record.delete(db, record.id)
        return True

    @classmethod
    @async_db_update
    async def async_delete_by_key_id(
        cls,
        db: AsyncSession,
        user_id: int,
        key_id: str,
        owner_identity: Optional[str] = None,
    ) -> bool:
        """异步按用户与 key_id 删除吊销密钥。"""
        stmt = select(cls).filter(cls.user_id == user_id, cls.key_id == key_id)
        if owner_identity:
            stmt = stmt.filter(cls.owner_identity == owner_identity)
        result = await db.execute(stmt)
        record = result.scalars().first()
        if not record:
            return False
        await record.async_delete(db, record.id)
        return True

    @db_update
    def touch_last_used(self, db: Session, used_at: datetime) -> bool:
        """更新最近使用时间。"""
        self.update(db, {"last_used_at": used_at})
        return True

    @async_db_update
    async def async_touch_last_used(self, db: AsyncSession, used_at: datetime) -> bool:
        """异步更新最近使用时间。"""
        await self.async_update(db, {"last_used_at": used_at})
        return True

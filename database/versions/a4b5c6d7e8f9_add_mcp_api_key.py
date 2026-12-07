"""
新增 mcpapikey 表，用于持久化用户级个人 MCP API 密钥（仅保存 SHA-256 摘要、脱敏前缀与元数据）。

兼容 SQLite 与 PostgreSQL，执行前幂等检查表是否存在，避免重复迁移报错。
"""

import sqlalchemy as sa
from alembic import op

from app.log import logger

revision = "a4b5c6d7e8f9"
down_revision = "f3a4b5c6d7e8"
branch_labels = None
depends_on = None


def upgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "mcpapikey" in inspector.get_table_names():
        return
    op.create_table(
        "mcpapikey",
        sa.Column("id", sa.Integer(), primary_key=True, autoincrement=True),
        sa.Column("user_id", sa.Integer(), sa.ForeignKey("user.id"), nullable=False),
        sa.Column("owner_identity", sa.String(length=64), nullable=False),
        sa.Column("key_id", sa.String(length=64), nullable=False),
        sa.Column("key_hash", sa.String(length=128), nullable=False),
        sa.Column("key_prefix", sa.String(length=32), nullable=False),
        sa.Column("name", sa.String(length=128), nullable=False),
        sa.Column("created_at", sa.DateTime(), nullable=False),
        sa.Column("expires_at", sa.DateTime(), nullable=True),
        sa.Column("last_used_at", sa.DateTime(), nullable=True),
    )
    op.create_index("ix_mcpapikey_user_id", "mcpapikey", ["user_id"], unique=False)
    op.create_index("ix_mcpapikey_owner_identity", "mcpapikey", ["owner_identity"], unique=False)
    op.create_index("ix_mcpapikey_key_id", "mcpapikey", ["key_id"], unique=True)
    op.create_index("ix_mcpapikey_key_hash", "mcpapikey", ["key_hash"], unique=True)
    logger.info("迁移 mcpapikey：已创建用户个人 MCP API 密钥表")


def downgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "mcpapikey" not in inspector.get_table_names():
        return
    op.drop_table("mcpapikey")

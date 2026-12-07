"""
为 subscribe 表新增 include_variants 列（默认 0，仅追正片），用于控制订阅是否包含衍生内容。

兼容 SQLite 与 PostgreSQL，执行前幂等检查表与列是否存在，避免重复迁移报错。
"""

import sqlalchemy as sa
from alembic import op

from app.log import logger

revision = "e2f3a4b5c6d7"
down_revision = "d1e2f3a4b5c6"
branch_labels = None
depends_on = None


def upgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "subscribe" not in inspector.get_table_names():
        return
    columns = {col["name"] for col in inspector.get_columns("subscribe")}
    if "include_variants" not in columns:
        op.add_column(
            "subscribe",
            sa.Column(
                "include_variants",
                sa.Integer(),
                nullable=True,
                server_default="0",
            ),
        )
        logger.info("迁移 subscribe：已新增 include_variants 列（默认 0）")
    subscribe_table = sa.table(
        "subscribe",
        sa.column("include_variants", sa.Integer()),
    )
    connection.execute(
        subscribe_table.update()
        .where(subscribe_table.c.include_variants.is_(None))
        .values(include_variants=0)
    )


def downgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "subscribe" not in inspector.get_table_names():
        return
    columns = {col["name"] for col in inspector.get_columns("subscribe")}
    if "include_variants" in columns:
        with op.batch_alter_table("subscribe") as batch_op:
            batch_op.drop_column("include_variants")

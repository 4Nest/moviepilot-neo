"""
为 subscribe 表新增 include_variant_types 列（JSON 列表，默认空/NULL 表示开启包含衍生时全收），
用于按衍生类型白名单精细筛选综艺/剧集伴随衍生内容（如仅追 Plus/Special/Pilot，排除 Pure）。

兼容 SQLite 与 PostgreSQL，执行前幂等检查表与列是否存在，避免重复迁移报错。
"""

import sqlalchemy as sa
from alembic import op

from app.log import logger

revision = "f3a4b5c6d7e8"
down_revision = "e2f3a4b5c6d7"
branch_labels = None
depends_on = None


def upgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "subscribe" not in inspector.get_table_names():
        return
    columns = {col["name"] for col in inspector.get_columns("subscribe")}
    if "include_variant_types" not in columns:
        op.add_column(
            "subscribe",
            sa.Column(
                "include_variant_types",
                sa.JSON(),
                nullable=True,
            ),
        )
        logger.info("迁移 subscribe：已新增 include_variant_types 列")


def downgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "subscribe" not in inspector.get_table_names():
        return
    columns = {col["name"] for col in inspector.get_columns("subscribe")}
    if "include_variant_types" in columns:
        with op.batch_alter_table("subscribe") as batch_op:
            batch_op.drop_column("include_variant_types")

"""
幂等清洗存量系统配置中因上游 v3 迁移遗留的 ScrapingSwitchs、Navidrome 媒体服务器及冗余字段。

已由上游 v3 迁移至 NEO 的实例不会再次触发 `migrate_v3_database_if_needed()`，
若 `ScrapingSwitchs` 遗留 `music_nfo` / `music_poster` / `music_lyrics` 或 `upgrade` 等
NEO 不支持的刮削目标/元数据/策略，会导致 `MediaChain` 单例初始化抛出 ValueError，
进而令站点 RSS 刷新与依赖 `MediaChain()` 的插件全链路失败。

本次迁移在兼容 SQLite 与 PostgreSQL 的前提下，幂等清洗：
1. `ScrapingSwitchs`：移除不支持的刮削键，并将合法影视键的不兼容策略降级为 `missingOnly`；
2. `MediaServers`：移除 v3 音乐服务器 `navidrome` 并裁剪超出 `MediaServerConf` 的残留字段；
3. `Directories` / `Storages`：移除 v3 遗留音乐目录与超出 NEO 模型允许字段集的冗余字段。
"""

import copy
import json
from collections.abc import Mapping
from typing import Any, Optional, Tuple

import sqlalchemy as sa
from alembic import op

from app.log import logger

revision = "c6d7e8f9a0b1"
down_revision = "b5c6d7e8f9a0"
branch_labels = None
depends_on = None

_ALLOWED_SCRAPING_TARGETS: dict[str, str] = {
    "movie": "movie",
    "电影": "movie",
    "tv": "tv",
    "电视剧": "tv",
    "season": "season",
    "季": "season",
    "episode": "episode",
    "集": "episode",
}

_ALLOWED_SCRAPING_METADATA: dict[str, str] = {
    "nfo": "nfo",
    "poster": "poster",
    "海报": "poster",
    "backdrop": "backdrop",
    "背景图": "backdrop",
    "logo": "logo",
    "banner": "banner",
    "横幅图": "banner",
    "thumb": "thumb",
    "缩略图": "thumb",
    "disc": "disc",
    "光盘图": "disc",
    "clearart": "clearart",
    "透明艺术图": "clearart",
    "landscape": "landscape",
    "横版缩略图": "landscape",
}

_ALLOWED_SCRAPING_POLICIES: frozenset[str] = frozenset({
    "missingonly",
    "仅缺失",
    "skip",
    "跳过",
    "overwrite",
    "覆盖",
})

_DEFAULT_POLICY = "missingOnly"

_ALLOWED_MEDIA_SERVER_FIELDS: frozenset[str] = frozenset({
    "name",
    "type",
    "config",
    "enabled",
    "sync_libraries",
    "sync_interval",
})

_ALLOWED_STORAGE_FIELDS: frozenset[str] = frozenset({
    "type",
    "name",
    "config",
})

_ALLOWED_DIRECTORY_FIELDS: frozenset[str] = frozenset({
    "name",
    "priority",
    "storage",
    "download_path",
    "media_type",
    "media_category",
    "download_type_folder",
    "download_category_folder",
    "monitor_type",
    "monitor_mode",
    "transfer_type",
    "overwrite_mode",
    "library_path",
    "library_storage",
    "renaming",
    "scraping",
    "notify",
    "library_type_folder",
    "library_category_folder",
})


def _parse_json(raw_value: Any) -> Any:
    """兼容 SQLite 文本 JSON 与 PostgreSQL 原生 JSON/JSONB 列值。"""
    if raw_value is None:
        return None
    if isinstance(raw_value, (dict, list)):
        return copy.deepcopy(raw_value)
    if isinstance(raw_value, (bytes, bytearray)):
        raw_value = raw_value.decode("utf-8", errors="ignore")
    if isinstance(raw_value, str):
        text = raw_value.strip()
        if not text:
            return None
        try:
            return json.loads(text)
        except (ValueError, TypeError):
            return raw_value
    return raw_value


def _sanitize_scraping_dict(raw_value: Any) -> Tuple[dict[str, Any], list[str], list[str], bool]:
    """清洗 ScrapingSwitchs 字典，返回 (cleaned, dropped, downgraded, changed)。"""
    if not isinstance(raw_value, Mapping):
        return {}, [], [], raw_value is not None

    cleaned: dict[str, Any] = {}
    dropped: list[str] = []
    downgraded: list[str] = []
    changed = False

    for raw_key, raw_val in raw_value.items():
        if not isinstance(raw_key, str) or "_" not in raw_key:
            dropped.append(str(raw_key))
            changed = True
            continue
        raw_target, raw_meta = raw_key.split("_", 1)
        canonical_target = _ALLOWED_SCRAPING_TARGETS.get(raw_target.strip().lower())
        canonical_meta = _ALLOWED_SCRAPING_METADATA.get(raw_meta.strip().lower())
        if not canonical_target or not canonical_meta:
            dropped.append(raw_key)
            changed = True
            continue

        canonical_key = f"{canonical_target}_{canonical_meta}"
        if raw_key != canonical_key:
            changed = True

        if isinstance(raw_val, bool):
            cleaned[canonical_key] = raw_val
            continue
        if isinstance(raw_val, str):
            stripped = raw_val.strip()
            if stripped.lower() in _ALLOWED_SCRAPING_POLICIES:
                if stripped != raw_val:
                    changed = True
                cleaned[canonical_key] = stripped
                continue

        cleaned[canonical_key] = _DEFAULT_POLICY
        downgraded.append(f"{canonical_key}={raw_val!r}->{_DEFAULT_POLICY}")
        changed = True

    return cleaned, sorted(dropped), sorted(downgraded), changed


def _sanitize_media_servers(raw_value: Any) -> Tuple[Optional[list[dict[str, Any]]], list[str], bool]:
    """清洗 MediaServers，移除 navidrome 并裁剪多余字段。"""
    if not isinstance(raw_value, list):
        return None, [], False
    cleaned: list[dict[str, Any]] = []
    removed: list[str] = []
    changed = False
    for item in raw_value:
        if not isinstance(item, Mapping):
            changed = True
            continue
        if str(item.get("type") or "").strip().lower() == "navidrome":
            removed.append(str(item.get("name") or "navidrome"))
            changed = True
            continue
        filtered = {k: v for k, v in item.items() if k in _ALLOWED_MEDIA_SERVER_FIELDS}
        if filtered != dict(item):
            changed = True
        cleaned.append(filtered)
    return cleaned, removed, changed


def _sanitize_directories(raw_value: Any) -> Tuple[Optional[list[dict[str, Any]]], bool]:
    """清洗 Directories 中残留的音乐目录、reflink 与冗余字段。"""
    if not isinstance(raw_value, list):
        return None, False
    cleaned: list[dict[str, Any]] = []
    changed = False
    for item in raw_value:
        if not isinstance(item, Mapping):
            changed = True
            continue
        if str(item.get("media_type") or "").strip() == "音乐":
            changed = True
            continue
        entry = dict(item)
        if entry.get("transfer_type") == "reflink":
            entry["transfer_type"] = "copy"
            changed = True
        filtered = {k: v for k, v in entry.items() if k in _ALLOWED_DIRECTORY_FIELDS}
        if filtered != dict(item):
            changed = True
        cleaned.append(filtered)
    return cleaned, changed


def _sanitize_storages(raw_value: Any) -> Tuple[Optional[list[dict[str, Any]]], bool]:
    """清洗 Storages 中残留的冗余字段（如 v3 的 id 字段）。"""
    if not isinstance(raw_value, list):
        return None, False
    cleaned: list[dict[str, Any]] = []
    changed = False
    for item in raw_value:
        if not isinstance(item, Mapping):
            changed = True
            continue
        filtered = {k: v for k, v in item.items() if k in _ALLOWED_STORAGE_FIELDS}
        if filtered != dict(item):
            changed = True
        cleaned.append(filtered)
    return cleaned, changed


def _load_latest_config_row(
    connection: sa.engine.Connection,
    systemconfig: sa.Table,
    key: str,
) -> Tuple[Optional[int], list[int], Any]:
    """加载指定配置键的全部行，返回 (最新行id, 其余重复行id列表, 解析后的最新值)。"""
    rows = connection.execute(
        sa.select(systemconfig.c.id, systemconfig.c.value)
        .where(systemconfig.c.key == key)
        .order_by(systemconfig.c.id.desc())
    ).fetchall()
    if not rows:
        return None, [], None
    keep_id = int(rows[0][0])
    dup_ids = [int(r[0]) for r in rows[1:]]
    return keep_id, dup_ids, _parse_json(rows[0][1])


def _write_config_row(
    connection: sa.engine.Connection,
    systemconfig: sa.Table,
    keep_id: int,
    dup_ids: list[int],
    value: Any,
) -> None:
    """更新最新行并清理同键重复行。"""
    if dup_ids:
        connection.execute(systemconfig.delete().where(systemconfig.c.id.in_(dup_ids)))
    connection.execute(
        systemconfig.update().where(systemconfig.c.id == keep_id).values(value=value)
    )


def upgrade() -> None:
    connection = op.get_bind()
    inspector = sa.inspect(connection)
    if "systemconfig" not in inspector.get_table_names():
        return

    systemconfig = sa.table(
        "systemconfig",
        sa.column("id", sa.Integer()),
        sa.column("key", sa.String()),
        sa.column("value", sa.JSON()),
    )

    # 1. ScrapingSwitchs
    keep_id, dup_ids, raw_scraping = _load_latest_config_row(
        connection, systemconfig, "ScrapingSwitchs"
    )
    if keep_id is not None and raw_scraping is not None:
        cleaned, dropped, downgraded, changed = _sanitize_scraping_dict(raw_scraping)
        if changed or dup_ids:
            _write_config_row(connection, systemconfig, keep_id, dup_ids, cleaned)
            logger.info(
                "迁移 ScrapingSwitchs：已清洗历史不兼容刮削配置"
                f"（移除={dropped or '无'}，降级={downgraded or '无'}）"
            )

    # 2. MediaServers
    keep_id, dup_ids, raw_servers = _load_latest_config_row(
        connection, systemconfig, "MediaServers"
    )
    if keep_id is not None and raw_servers is not None:
        cleaned_servers, removed_servers, changed_servers = _sanitize_media_servers(raw_servers)
        if cleaned_servers is not None and (changed_servers or dup_ids):
            _write_config_row(connection, systemconfig, keep_id, dup_ids, cleaned_servers)
            logger.info(
                "迁移 MediaServers：已清洗历史不兼容媒体服务器配置"
                f"（移除 navidrome={removed_servers or '无'}）"
            )

    # 3. Directories
    keep_id, dup_ids, raw_dirs = _load_latest_config_row(
        connection, systemconfig, "Directories"
    )
    if keep_id is not None and raw_dirs is not None:
        cleaned_dirs, changed_dirs = _sanitize_directories(raw_dirs)
        if cleaned_dirs is not None and (changed_dirs or dup_ids):
            _write_config_row(connection, systemconfig, keep_id, dup_ids, cleaned_dirs)
            logger.info("迁移 Directories：已清洗历史不兼容目录配置字段")

    # 4. Storages
    keep_id, dup_ids, raw_storages = _load_latest_config_row(
        connection, systemconfig, "Storages"
    )
    if keep_id is not None and raw_storages is not None:
        cleaned_storages, changed_storages = _sanitize_storages(raw_storages)
        if cleaned_storages is not None and (changed_storages or dup_ids):
            _write_config_row(connection, systemconfig, keep_id, dup_ids, cleaned_storages)
            logger.info("迁移 Storages：已清洗历史冗余存储配置字段")


def downgrade() -> None:
    pass

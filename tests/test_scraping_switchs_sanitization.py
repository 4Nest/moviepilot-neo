"""ScrapingSwitchs 清洗、运行时容错、API 防护、同类配置兜底与存量自愈迁移回归测试。"""

from __future__ import annotations

import asyncio
import importlib.util
import json
from pathlib import Path
from unittest.mock import AsyncMock, MagicMock, patch

import pytest
import sqlalchemy as sa
from alembic.migration import MigrationContext
from alembic.operations import Operations
from fastapi import HTTPException

from app.api.endpoints.system import _validate_setting_value, get_setting
from app.chain.media import MediaChain, ScrapingConfig
from app.helper.directory import DirectoryHelper
from app.helper.rule import RuleHelper
from app.helper.storage import StorageHelper
from app.schemas.types import (
    ScrapingMetadata,
    ScrapingPolicy,
    ScrapingTarget,
    SystemConfigKey,
)
from app.utils.scraping import sanitize_scraping_switchs

MIGRATION_PATH = (
    Path(__file__).resolve().parents[1]
    / "database"
    / "versions"
    / "c6d7e8f9a0b1_sanitize_legacy_scraping_switchs.py"
)


def _load_migration_module():
    spec = importlib.util.spec_from_file_location(
        "migration_c6d7e8f9a0b1_sanitize_legacy_scraping_switchs",
        MIGRATION_PATH,
    )
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def test_sanitize_scraping_switchs_preserves_valid_and_cleans_v3_entries() -> None:
    """保留前端驼峰、中文与旧布尔配置，同时移除 v3 音乐键并降级不兼容策略。"""
    clean_input = {
        "movie_nfo": "missingOnly",
        "movie_poster": "skip",
        "tv_nfo": "overwrite",
        "episode_thumb": True,
        "season_poster": False,
        "movie_banner": "仅缺失",
    }
    clean_res = sanitize_scraping_switchs(clean_input)
    assert clean_res.changed is False
    assert clean_res.dropped_keys == []
    assert clean_res.downgraded_items == []
    assert clean_res.cleaned == clean_input

    dirty_input = {
        "movie_nfo": "missingOnly",
        "movie_poster": "upgrade",
        "tv_backdrop": "质量升级",
        "SEASON_NFO": "skip",
        "music_nfo": "missingOnly",
        "music_poster": "missingOnly",
        "music_lyrics": "upgrade",
        "movie_lyrics": "skip",
        "invalidkey": "skip",
    }
    dirty_res = sanitize_scraping_switchs(dirty_input)
    assert dirty_res.changed is True
    assert sorted(dirty_res.dropped_keys) == [
        "invalidkey",
        "movie_lyrics",
        "music_lyrics",
        "music_nfo",
        "music_poster",
    ]
    assert sorted(dirty_res.downgraded_items) == [
        "movie_poster='upgrade'->missingOnly",
        "tv_backdrop='质量升级'->missingOnly",
    ]
    assert dirty_res.cleaned == {
        "movie_nfo": "missingOnly",
        "movie_poster": "missingOnly",
        "tv_backdrop": "missingOnly",
        "season_nfo": "skip",
    }


def test_scraping_config_and_mediachain_tolerate_v3_music_and_upgrade_policies() -> None:
    """运行期存在 v3 音乐键与 upgrade 策略时，ScrapingConfig 与 MediaChain 单例均可正常初始化。"""
    dirty = {
        "movie_nfo": "overwrite",
        "movie_poster": "upgrade",
        "music_nfo": "missingOnly",
        "music_poster": "missingOnly",
        "music_lyrics": "upgrade",
        "broken": "skip",
    }
    cfg = ScrapingConfig(dirty)
    assert cfg.option(ScrapingTarget.MOVIE, ScrapingMetadata.NFO).policy == ScrapingPolicy.OVERWRITE
    # 非法策略不覆盖默认 MISSINGONLY，避免误回落为 SKIP
    assert cfg.option(ScrapingTarget.MOVIE, ScrapingMetadata.POSTER).policy == ScrapingPolicy.MISSINGONLY
    assert cfg.option(ScrapingTarget.TV, ScrapingMetadata.NFO).policy == ScrapingPolicy.MISSINGONLY

    # 非字典输入回退默认配置不抛异常
    fallback_cfg = ScrapingConfig(["unexpected"])  # type: ignore[arg-type]
    assert (
        fallback_cfg.option(ScrapingTarget.MOVIE, ScrapingMetadata.NFO).policy
        == ScrapingPolicy.MISSINGONLY
    )

    # 验证 MediaChain 单例在脏系统配置下成功构造并缓存
    MediaChain._instances.pop((MediaChain, (), frozenset()), None)
    try:
        with (
            patch("app.chain.media.StorageChain", return_value=MagicMock()),
            patch("app.chain.media.SystemConfigOper") as mock_sys_oper,
        ):
            mock_sys_oper.return_value.get.return_value = dirty
            first = MediaChain()
            second = MediaChain()
            assert first is second
            assert (
                first.scraping_policies.option(ScrapingTarget.MOVIE, ScrapingMetadata.NFO).policy
                == ScrapingPolicy.OVERWRITE
            )
            assert (
                first.scraping_policies.option(ScrapingTarget.MOVIE, ScrapingMetadata.POSTER).policy
                == ScrapingPolicy.MISSINGONLY
            )
    finally:
        MediaChain._instances.pop((MediaChain, (), frozenset()), None)


def test_system_setting_api_sanitizes_scraping_switchs_on_read_and_write() -> None:
    """get_setting 读取时自动自愈写回脏配置；_validate_setting_value 写入时清洗脏键并拒绝非字典。"""
    dirty = {
        "movie_nfo": "skip",
        "movie_poster": "upgrade",
        "music_nfo": "missingOnly",
        "music_lyrics": "upgrade",
    }
    cleaned = _validate_setting_value(SystemConfigKey.ScrapingSwitchs.value, dirty)
    assert cleaned == {"movie_nfo": "skip", "movie_poster": "missingOnly"}

    with pytest.raises(HTTPException) as exc_info:
        _validate_setting_value(SystemConfigKey.ScrapingSwitchs.value, ["bad"])
    assert exc_info.value.status_code == 422
    assert exc_info.value.detail == "刮削开关设置必须是字典格式"

    fake_oper = MagicMock()
    fake_oper.get.return_value = dirty
    fake_oper.async_set = AsyncMock(return_value=True)
    with patch("app.api.endpoints.system.SystemConfigOper", return_value=fake_oper):
        resp = asyncio.run(get_setting(SystemConfigKey.ScrapingSwitchs.value, _=MagicMock()))
    assert resp.success is True
    assert resp.data == {"value": {"movie_nfo": "skip", "movie_poster": "missingOnly"}}
    fake_oper.async_set.assert_awaited_once_with(
        SystemConfigKey.ScrapingSwitchs.value,
        {"movie_nfo": "skip", "movie_poster": "missingOnly"},
    )


def test_directory_storage_and_rule_helpers_isolate_malformed_entries() -> None:
    """同类配置 Helper 对多余字段自动裁剪保留，对损坏项单条跳过，不打挂整体链路。"""
    with patch("app.helper.directory.SystemConfigOper") as mock_dir_oper:
        mock_dir_oper.return_value.get.return_value = [
            {
                "name": "带v3冗余字段目录",
                "storage": "local",
                "download_path": "/downloads",
                "media_category_id": "v3.cat.1",
            },
            "not-a-dict",
            {"name": "坏优先级目录", "priority": "not-an-int"},
        ]
        dirs = DirectoryHelper.get_dirs()
    assert len(dirs) == 1
    assert dirs[0].name == "带v3冗余字段目录"
    assert dirs[0].download_path == "/downloads"

    with patch("app.helper.storage.SystemConfigOper") as mock_storage_oper:
        mock_storage_oper.return_value.get.return_value = [
            {
                "id": "local",
                "type": "local",
                "name": "本地",
                "config": {},
            },
            123,
            {"type": "u115", "config": "not-a-dict"},
        ]
        storages = StorageHelper.get_storagies()
    assert len(storages) == 1
    assert storages[0].type == "local"
    assert storages[0].name == "本地"

    with patch("app.helper.rule.SystemConfigOper") as mock_rule_oper:
        mock_rule_oper.return_value.get.return_value = [
            {"name": "正常组", "rule_string": "4K"},
            "bad-entry",
            {"name": 123, "rule_string": ["not-str"]},
        ]
        groups = RuleHelper.get_rule_groups()
    assert [g.name for g in groups] == ["正常组"]

    with patch("app.helper.rule.SystemConfigOper") as mock_rule_oper:
        mock_rule_oper.return_value.get.return_value = [
            {"id": "R1", "name": "规则1", "include": "4K"},
            None,
            {"id": ["bad"]},
        ]
        rules = RuleHelper.get_custom_rules()
    assert [r.id for r in rules] == ["R1"]


def test_alembic_c6d7e8f9a0b1_migrates_already_migrated_db_idempotently(tmp_path: Path) -> None:
    """已从 v3 迁至 NEO 的存量库执行 c6d7e8f9a0b1 升级后自动清洗脏配置且重跑幂等。"""
    db_path = tmp_path / "legacy_neo.db"
    engine = sa.create_engine(f"sqlite:///{db_path}")
    with engine.begin() as conn:
        conn.execute(
            sa.text(
                "CREATE TABLE systemconfig ("
                "id INTEGER PRIMARY KEY AUTOINCREMENT, "
                "key VARCHAR NOT NULL, "
                "value JSON)"
            )
        )
        rows = [
            (
                "ScrapingSwitchs",
                {
                    "movie_nfo": "missingOnly",
                    "movie_poster": "upgrade",
                    "tv_nfo": "overwrite",
                    "episode_thumb": True,
                    "music_nfo": "missingOnly",
                    "music_poster": "missingOnly",
                    "music_lyrics": "upgrade",
                },
            ),
            (
                "MediaServers",
                [
                    {"name": "Emby", "type": "emby", "enabled": True, "v3_extra": 1},
                    {"name": "Navidrome", "type": "navidrome", "enabled": True},
                ],
            ),
            (
                "Directories",
                [
                    {
                        "name": "影视",
                        "download_path": "/downloads",
                        "media_type": "电影",
                        "media_category_id": "legacy.1",
                        "transfer_type": "reflink",
                    },
                    {"name": "音乐", "download_path": "/music", "media_type": "音乐"},
                ],
            ),
            (
                "Storages",
                [{"id": "local", "type": "local", "name": "本地", "config": {}}],
            ),
        ]
        for key, val in rows:
            conn.execute(
                sa.text("INSERT INTO systemconfig (key, value) VALUES (:k, :v)"),
                {"k": key, "v": json.dumps(val, ensure_ascii=False)},
            )

    mig = _load_migration_module()
    for _ in range(2):
        with engine.begin() as conn:
            ctx = MigrationContext.configure(conn)
            with Operations.context(ctx):
                mig.upgrade()

    with engine.connect() as conn:
        stored = {
            row[0]: json.loads(row[1]) if isinstance(row[1], str) else row[1]
            for row in conn.execute(sa.text("SELECT key, value FROM systemconfig")).fetchall()
        }

    assert stored["ScrapingSwitchs"] == {
        "movie_nfo": "missingOnly",
        "movie_poster": "missingOnly",
        "tv_nfo": "overwrite",
        "episode_thumb": True,
    }
    assert stored["MediaServers"] == [{"name": "Emby", "type": "emby", "enabled": True}]
    assert stored["Directories"] == [
        {
            "name": "影视",
            "download_path": "/downloads",
            "media_type": "电影",
            "transfer_type": "copy",
        }
    ]
    assert stored["Storages"] == [{"type": "local", "name": "本地", "config": {}}]
    engine.dispose()

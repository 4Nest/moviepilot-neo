"""存量 start_episode=0 历史默认值迁移与更新联动回归测试。"""

import importlib.util
from pathlib import Path
from types import SimpleNamespace

import sqlalchemy as sa

from app.chain import _subscribe_state
from app.schemas.subscribe import Subscribe as SubscribeSchema
from app.schemas.types import MediaType

_MIGRATION_PATH = (
    Path(__file__).resolve().parents[1]
    / "database"
    / "versions"
    / "b5c6d7e8f9a0_fix_legacy_zero_start_episode.py"
)


def _load_migration_module():
    spec = importlib.util.spec_from_file_location(
        "migration_b5c6d7e8f9a0_fix_legacy_zero_start_episode",
        _MIGRATION_PATH,
    )
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def _create_tables(engine: sa.Engine) -> tuple:
    metadata = sa.MetaData()
    subscribe = sa.Table(
        "subscribe",
        metadata,
        sa.Column("id", sa.Integer, primary_key=True),
        sa.Column("type", sa.String),
        sa.Column("season", sa.Integer),
        sa.Column("total_episode", sa.Integer),
        sa.Column("start_episode", sa.Integer),
        sa.Column("lack_episode", sa.Integer),
        sa.Column("note", sa.JSON),
        sa.Column("skip_library_check", sa.Integer),
        sa.Column("best_version", sa.Integer),
        sa.Column("best_version_full", sa.Integer),
        sa.Column("version_rules", sa.JSON),
        sa.Column("version_progress", sa.JSON),
        sa.Column("decision_summary", sa.JSON),
    )
    subscribehistory = sa.Table(
        "subscribehistory",
        metadata,
        sa.Column("id", sa.Integer, primary_key=True),
        sa.Column("type", sa.String),
        sa.Column("season", sa.Integer),
        sa.Column("total_episode", sa.Integer),
        sa.Column("start_episode", sa.Integer),
        sa.Column("lack_episode", sa.Integer),
        sa.Column("note", sa.JSON),
        sa.Column("skip_library_check", sa.Integer),
        sa.Column("best_version", sa.Integer),
        sa.Column("best_version_full", sa.Integer),
        sa.Column("version_rules", sa.JSON),
        sa.Column("version_progress", sa.JSON),
        sa.Column("decision_summary", sa.JSON),
    )
    metadata.create_all(engine)
    return subscribe, subscribehistory


def test_migration_cleans_legacy_zero_start_episode_and_preserves_real_e00():
    """验证迁移准确清洗正季无 E00 事实的历史 0 值，同时保护特别篇与已有 E00 事实记录且幂等。"""
    migration = _load_migration_module()
    engine = sa.create_engine("sqlite:///:memory:")
    subscribe, subscribehistory = _create_tables(engine)

    with engine.begin() as conn:
        conn.execute(
            subscribe.insert(),
            [
                # 1. 无版本正季订阅：12-05 后按 E00 搜过，decision_summary 含 E00 且 lack 多 1
                {
                    "id": 1,
                    "type": "电视剧",
                    "season": 4,
                    "total_episode": 37,
                    "start_episode": 0,
                    "lack_episode": 20,
                    "note": [],
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [],
                    "version_progress": {},
                    "decision_summary": {"target": "S04E00-E37", "result": "downloaded"},
                },
                # 2. 无版本正季旧订阅：12-05 前搜过，lack 未受 E00 污染，不应误减 1
                {
                    "id": 2,
                    "type": "电视剧",
                    "season": 1,
                    "total_episode": 338,
                    "start_episode": 0,
                    "lack_episode": 51,
                    "note": [287, 288],
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [],
                    "version_progress": {},
                    "decision_summary": {"target": "S01E01-E338", "result": "downloaded"},
                },
                # 3. 单版本正季订阅：父与版本均残留 0，known_episodes 34 集导致 lack=4 应修成 3
                {
                    "id": 3,
                    "type": "电视剧",
                    "season": 1,
                    "total_episode": 37,
                    "start_episode": 0,
                    "lack_episode": 34,
                    "note": [31, 32, 33],
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [
                        {"id": "v1", "enabled": True, "settings": {"start_episode": 0, "total_episode": 37}}
                    ],
                    "version_progress": {
                        "v1": {
                            "lack_episode": 4,
                            "total_episode": 37,
                            "known_episodes": list(range(1, 35)),
                            "note": [26, 27, 28, 29, 30, 31, 32, 33, 34],
                            "decision_summary": {"target": "S01E00-E37", "result": "downloaded"},
                        }
                    },
                    "decision_summary": {"target": "S01E00-E37", "result": "downloaded"},
                },
                # 4. 多版本正季订阅：两版本均残留 0，按各自 note 纠偏
                {
                    "id": 4,
                    "type": "电视剧",
                    "season": 1,
                    "total_episode": 12,
                    "start_episode": 0,
                    "lack_episode": 12,
                    "note": None,
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [
                        {"id": "va", "enabled": True, "settings": {"start_episode": 0, "total_episode": 12}},
                        {"id": "vb", "enabled": True, "settings": {"start_episode": 0, "total_episode": 12}},
                    ],
                    "version_progress": {
                        "va": {
                            "lack_episode": 4,
                            "total_episode": 12,
                            "note": list(range(1, 10)),
                            "decision_summary": {"target": "S01E00-E12", "result": "downloaded"},
                        },
                        "vb": {
                            "lack_episode": 10,
                            "total_episode": 12,
                            "note": [1, 2, 3],
                            "decision_summary": {"target": "S01E00-E12", "result": "no_results"},
                        },
                    },
                    "decision_summary": None,
                },
                # 5. 特别篇 season=0, start_episode=0：应保留
                {
                    "id": 5,
                    "type": "电视剧",
                    "season": 0,
                    "total_episode": 2,
                    "start_episode": 0,
                    "lack_episode": 3,
                    "note": [],
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [],
                    "version_progress": {},
                    "decision_summary": {"target": "S00E00-E02", "result": "no_results"},
                },
                # 6. 正季但已有 E00 事实（note 含 0）：应保留
                {
                    "id": 6,
                    "type": "电视剧",
                    "season": 1,
                    "total_episode": 12,
                    "start_episode": 0,
                    "lack_episode": 11,
                    "note": [0, 1],
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [],
                    "version_progress": {},
                    "decision_summary": {"target": "S01E00-E12", "result": "downloaded"},
                },
            ],
        )
        conn.execute(
            subscribehistory.insert(),
            [
                {
                    "id": 101,
                    "type": "电视剧",
                    "season": 2,
                    "total_episode": 12,
                    "start_episode": 0,
                    "lack_episode": 0,
                    "note": list(range(1, 13)),
                    "skip_library_check": 0,
                    "best_version": 0,
                    "best_version_full": 0,
                    "version_rules": [
                        {"id": "vh1", "enabled": True, "settings": {"start_episode": 0, "total_episode": 12}}
                    ],
                    "version_progress": {"vh1": {"lack_episode": 0, "note": list(range(1, 13))}},
                    "decision_summary": None,
                }
            ],
        )

    with engine.begin() as conn:
        repaired_sub = migration._repair_table(conn, "subscribe")
        repaired_hist = migration._repair_table(conn, "subscribehistory")
        assert repaired_sub == 4
        assert repaired_hist == 1

    with engine.begin() as conn:
        rows = {
            row["id"]: dict(row)
            for row in conn.execute(sa.select(subscribe)).mappings().all()
        }
        hist_row = dict(conn.execute(sa.select(subscribehistory)).mappings().one())

    assert rows[1]["start_episode"] is None
    assert rows[1]["lack_episode"] == 19
    assert rows[1]["decision_summary"]["target"] == "S04E01-E37"

    assert rows[2]["start_episode"] is None
    assert rows[2]["lack_episode"] == 51
    assert rows[2]["decision_summary"]["target"] == "S01E01-E338"

    assert rows[3]["start_episode"] is None
    assert rows[3]["version_rules"][0]["settings"]["start_episode"] is None
    assert rows[3]["version_progress"]["v1"]["lack_episode"] == 3
    assert rows[3]["version_progress"]["v1"]["decision_summary"]["target"] == "S01E01-E37"
    assert rows[3]["decision_summary"]["target"] == "S01E01-E37"

    assert rows[4]["start_episode"] is None
    assert rows[4]["version_rules"][0]["settings"]["start_episode"] is None
    assert rows[4]["version_rules"][1]["settings"]["start_episode"] is None
    assert rows[4]["version_progress"]["va"]["lack_episode"] == 3
    assert rows[4]["version_progress"]["vb"]["lack_episode"] == 9
    assert rows[4]["version_progress"]["va"]["decision_summary"]["target"] == "S01E01-E12"

    # 特别篇与已含 E00 事实记录原样保留
    assert rows[5]["start_episode"] == 0
    assert rows[5]["lack_episode"] == 3
    assert rows[6]["start_episode"] == 0
    assert rows[6]["lack_episode"] == 11

    # 历史表同步清洗
    assert hist_row["start_episode"] is None
    assert hist_row["version_rules"][0]["settings"]["start_episode"] is None

    # 二次执行幂等，不再产生额外更新
    with engine.begin() as conn:
        assert migration._repair_table(conn, "subscribe") == 0
        assert migration._repair_table(conn, "subscribehistory") == 0


def test_prepare_update_syncs_parent_start_episode_into_version_reconcile():
    """同时清空父级与版本级 start_episode（或仅改父级）时，版本进度不得沿用旧父值 0。"""
    sub = SimpleNamespace(
        id=458,
        name="转生成为魔剑了",
        type=MediaType.TV.value,
        season=2,
        username="admin",
        total_episode=12,
        start_episode=0,
        lack_episode=11,
        skip_library_check=1,
        best_version=0,
        best_version_full=0,
        episode_group=None,
        note=[5],
        decision_summary={"target": "S02E00-E12", "result": "no_results"},
        version_rules=[
            {
                "id": "v1",
                "name": "默认版本",
                "enabled": True,
                "release_group": "三明治",
                "settings": {"start_episode": 0, "total_episode": 12},
            }
        ],
        version_progress={
            "v1": {
                "state": "N",
                "lack_episode": 8,
                "total_episode": 12,
                "note": [1, 2, 3, 4, 5],
                "completed": False,
                "decision_summary": {"target": "S02E00-E12", "result": "no_results"},
            }
        },
    )

    subscribe_in = SubscribeSchema(
        id=458,
        start_episode=None,
        version_rules=[
            {
                "id": "v1",
                "name": "默认版本",
                "enabled": True,
                "release_group": "三明治",
                "settings": {"start_episode": None, "total_episode": 12},
            }
        ],
    )
    payload = _subscribe_state.prepare_update_subscribe_fields(
        sub,
        subscribe_in,
        subscribe_in.model_dump(exclude_unset=True),
    )

    assert payload["version_progress"]["v1"]["lack_episode"] == 7
    assert payload["version_progress"]["v1"]["decision_summary"]["target"] == "S02E01-E12"
    assert payload["decision_summary"]["target"] == "S02E01-E12"

    # 仅修改父级 start_episode（版本级本身为 None 继承父级），同样触发版本进度重算
    sub_inherit = SimpleNamespace(
        **{
            **sub.__dict__,
            "version_rules": [
                {
                    "id": "v1",
                    "name": "默认版本",
                    "enabled": True,
                    "settings": {"start_episode": None, "total_episode": 12},
                }
            ],
        }
    )
    only_parent_in = SubscribeSchema(id=458, start_episode=None)
    only_parent_payload = _subscribe_state.prepare_update_subscribe_fields(
        sub_inherit,
        only_parent_in,
        only_parent_in.model_dump(exclude_unset=True),
    )
    assert only_parent_payload["version_progress"]["v1"]["lack_episode"] == 7
    assert only_parent_payload["version_progress"]["v1"]["decision_summary"]["target"] == "S02E01-E12"

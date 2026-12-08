"""
清洗存量订阅与订阅历史中因早期模型默认值（start_episode=0）残留的 0 值，恢复为 NULL（默认从第 1 集开始）。

早期版本 `schemas.Subscribe.start_episode` 与 `SubscribeVersionSettings.start_episode` 默认值为 0，
运行时以 `start_episode or 1` 视为「未设置、默认从第 1 集开始」。
自支持显式 E00 订阅后，`start_episode == 0` 语义变更为「显式包含第 0 集（E00）」，导致大量旧正季
订阅凭空多出不存在的 E00 缺集（面板完成集数少显示 1 集且无法自动完结归档）。

本次迁移在兼容 SQLite 与 PostgreSQL 的前提下，保守清洗正季（season != 0）且无任何 E00 事实的
存量 `start_episode = 0`（含 `version_rules[*].settings.start_episode`），并同步纠偏可确证由 E00
多算的 `lack_episode` 与 `decision_summary.target`。
"""

import copy
import json
import re
from typing import Any, Dict, List, Optional, Tuple

import sqlalchemy as sa
from alembic import op

from app.log import logger

revision = "b5c6d7e8f9a0"
down_revision = "a4b5c6d7e8f9"
branch_labels = None
depends_on = None

_E00_TARGET_RE = re.compile(r"^(S\d{2})E00(-E\d+)$")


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
            return None
    return None


def _to_int(value: Any) -> Optional[int]:
    """安全将标量转为整数，排除布尔值与非法输入。"""
    if value is None or isinstance(value, bool):
        return None
    try:
        return int(value)
    except (TypeError, ValueError):
        return None


def _contains_episode_zero(value: Any) -> bool:
    """判断集号列表或按集优先级字典中是否已存在第 0 集（E00）事实。"""
    if isinstance(value, list):
        return any(_to_int(item) == 0 for item in value)
    if isinstance(value, dict):
        return any(_to_int(key) == 0 for key in value.keys())
    return False


def _entry_has_e00_fact(entry: Any) -> bool:
    """判断单个 version_progress 条目是否包含任何 E00 事实。"""
    if not isinstance(entry, dict):
        return False
    return (
        _contains_episode_zero(entry.get("note"))
        or _contains_episode_zero(entry.get("known_episodes"))
        or _contains_episode_zero(entry.get("episode_priority"))
    )


def _fix_decision_summary_e00(summary: Any) -> Tuple[Any, bool]:
    """将决策摘要中因旧默认值残留产生的 SxxE00-Eyy 目标范围纠偏为 SxxE01-Eyy。"""
    if not isinstance(summary, dict):
        return summary, False
    target = summary.get("target")
    if not isinstance(target, str):
        return summary, False
    matched = _E00_TARGET_RE.match(target.strip())
    if not matched:
        return summary, False
    updated = copy.deepcopy(summary)
    updated["target"] = f"{matched.group(1)}E01{matched.group(2)}"
    return updated, True


def _reconcile_version_entry_lack(
    entry: Dict[str, Any],
    *,
    v_total: int,
    is_best: bool,
    single_version: bool,
    skip_library_check: bool,
) -> bool:
    """仅当可确证条目缺集数因 E00 多算了 1 集时，将其收敛为 [1, v_total] 对应缺集数。"""
    lack = _to_int(entry.get("lack_episode"))
    if v_total <= 0 or lack is None or lack <= 0:
        return False

    if is_best:
        ep_prio = entry.get("episode_priority")
        washed = {
            ep
            for key, prio in (ep_prio.items() if isinstance(ep_prio, dict) else [])
            if (ep := _to_int(key)) is not None
            and 1 <= ep <= v_total
            and _to_int(prio) == 100
        }
        if lack == (v_total + 1) - len(washed):
            entry["lack_episode"] = max(v_total - len(washed), 0)
            return True
        if lack == v_total + 1:
            entry["lack_episode"] = v_total
            return True
        return False

    done: set[int] = set()
    raw_note = entry.get("note")
    if isinstance(raw_note, list):
        for item in raw_note:
            ep = _to_int(item)
            if ep is not None and 1 <= ep <= v_total:
                done.add(ep)
    if single_version and not skip_library_check:
        raw_known = entry.get("known_episodes")
        if isinstance(raw_known, list):
            for item in raw_known:
                ep = _to_int(item)
                if ep is not None and 1 <= ep <= v_total:
                    done.add(ep)

    if done and lack == (v_total + 1) - len(done):
        entry["lack_episode"] = max(v_total - len(done), 0)
        return True
    if lack == v_total + 1:
        entry["lack_episode"] = v_total
        return True
    return False


def _repair_table(connection: sa.Connection, table_name: str) -> int:
    """清洗单张表中正季且无 E00 事实的存量 start_episode=0 及关联版本进度。"""
    inspector = sa.inspect(connection)
    if table_name not in inspector.get_table_names():
        return 0
    existing_cols = {col["name"] for col in inspector.get_columns(table_name)}
    if not {"id", "start_episode"}.issubset(existing_cols):
        return 0

    col_specs = [
        ("id", sa.Integer),
        ("type", sa.String),
        ("season", sa.Integer),
        ("total_episode", sa.Integer),
        ("start_episode", sa.Integer),
        ("lack_episode", sa.Integer),
        ("note", sa.JSON),
        ("skip_library_check", sa.Integer),
        ("best_version", sa.Integer),
        ("best_version_full", sa.Integer),
        ("version_rules", sa.JSON),
        ("version_progress", sa.JSON),
        ("decision_summary", sa.JSON),
    ]
    selected_specs = [(name, col_type) for name, col_type in col_specs if name in existing_cols]
    table = sa.table(
        table_name,
        *[sa.column(name, col_type) for name, col_type in selected_specs],
    )
    rows = connection.execute(sa.select(*[table.c[name] for name, _ in selected_specs])).mappings().all()

    repaired_count = 0
    for row in rows:
        # 保留特别篇季（season == 0），避免误伤显式追 S00E00 的订阅
        season = _to_int(row.get("season"))
        if season == 0:
            continue

        parent_note = _parse_json(row.get("note"))
        raw_rules = _parse_json(row.get("version_rules"))
        rules: List[dict] = raw_rules if isinstance(raw_rules, list) else []
        raw_progress = _parse_json(row.get("version_progress"))
        progress: Dict[str, Any] = raw_progress if isinstance(raw_progress, dict) else {}
        decision_summary = _parse_json(row.get("decision_summary"))

        any_e00_fact = _contains_episode_zero(parent_note) or any(
            _entry_has_e00_fact(entry) for entry in progress.values()
        )
        parent_start = _to_int(row.get("start_episode"))
        parent_was_zero = parent_start == 0 and not any_e00_fact

        updates: Dict[str, Any] = {}
        if parent_was_zero:
            updates["start_episode"] = None

        # 清洗各版本规则中残留的 settings.start_episode == 0
        rules_changed = False
        affected_rule_ids: set[str] = set()
        new_rules = copy.deepcopy(rules)
        for rule in new_rules:
            if not isinstance(rule, dict):
                continue
            rule_id = str(rule.get("id")) if rule.get("id") is not None else None
            rule_entry = progress.get(rule_id) if rule_id else None
            if _entry_has_e00_fact(rule_entry):
                continue
            settings = rule.get("settings")
            if not isinstance(settings, dict):
                continue
            rule_start = _to_int(settings.get("start_episode"))
            if rule_start == 0:
                settings["start_episode"] = None
                rules_changed = True
                if rule_id:
                    affected_rule_ids.add(rule_id)
            elif rule_start is None and parent_was_zero and rule_id:
                affected_rule_ids.add(rule_id)

        if rules_changed and "version_rules" in existing_cols:
            updates["version_rules"] = new_rules

        # 同步修正受影响版本的 version_progress 缺集数与决策目标范围
        progress_changed = False
        new_progress = copy.deepcopy(progress)
        single_version = len(new_rules) == 1
        parent_total = _to_int(row.get("total_episode")) or 0
        parent_skip_lib = bool(row.get("skip_library_check"))
        parent_best = bool(row.get("best_version")) or bool(row.get("best_version_full"))

        rules_by_id = {
            str(rule.get("id")): rule
            for rule in new_rules
            if isinstance(rule, dict) and rule.get("id") is not None
        }
        for rule_id in affected_rule_ids:
            entry = new_progress.get(rule_id)
            if not isinstance(entry, dict) or _entry_has_e00_fact(entry):
                continue
            rule = rules_by_id.get(rule_id) or {}
            settings = rule.get("settings") if isinstance(rule.get("settings"), dict) else {}
            v_total = (
                _to_int(entry.get("total_episode"))
                or _to_int(settings.get("total_episode"))
                or parent_total
            )
            v_skip_lib = (
                bool(settings.get("skip_library_check"))
                if settings.get("skip_library_check") is not None
                else parent_skip_lib
            )
            v_best = (
                bool(settings.get("best_version"))
                if settings.get("best_version") is not None
                else parent_best
            ) or (
                bool(settings.get("best_version_full"))
                if settings.get("best_version_full") is not None
                else bool(row.get("best_version_full"))
            )
            entry_ds, ds_fixed = _fix_decision_summary_e00(entry.get("decision_summary"))
            if ds_fixed:
                entry["decision_summary"] = entry_ds
                progress_changed = True
            if _reconcile_version_entry_lack(
                entry,
                v_total=v_total,
                is_best=v_best,
                single_version=single_version,
                skip_library_check=v_skip_lib,
            ):
                progress_changed = True

        if progress_changed and "version_progress" in existing_cols:
            updates["version_progress"] = new_progress

        # 修正父行 decision_summary 与无版本规则时的父行 lack_episode
        parent_ds_fixed = False
        if (parent_was_zero or rules_changed) and "decision_summary" in existing_cols:
            fixed_ds, parent_ds_fixed = _fix_decision_summary_e00(decision_summary)
            if parent_ds_fixed:
                updates["decision_summary"] = fixed_ds

        if parent_was_zero and not new_rules and "lack_episode" in existing_cols:
            parent_lack = _to_int(row.get("lack_episode"))
            if parent_total > 0 and parent_lack is not None and parent_lack > 0:
                if parent_lack == parent_total + 1:
                    updates["lack_episode"] = parent_total
                elif parent_ds_fixed:
                    # decision_summary 已记录 SxxE00-Eyy，说明该订阅在语义变更后按 E00 计算过缺集
                    updates["lack_episode"] = max(parent_lack - 1, 0)

        if not updates:
            continue

        connection.execute(
            table.update().where(table.c.id == row["id"]).values(**updates)
        )
        repaired_count += 1

    if repaired_count:
        logger.info(
            f"迁移 {table_name}：已清洗 {repaired_count} 条历史默认 start_episode=0 订阅记录"
        )
    return repaired_count


def upgrade() -> None:
    connection = op.get_bind()
    _repair_table(connection, "subscribe")
    _repair_table(connection, "subscribehistory")


def downgrade() -> None:
    pass

from datetime import datetime
import re
from typing import Optional, List, Dict, Any, ClassVar, Union

from pydantic import BaseModel, Field, ConfigDict, model_validator

from app.schemas.types import MediaType

try:
    from re import _parser as _re_parser  # type: ignore[attr-defined]
except ImportError:  # pragma: no cover - Python < 3.11 fallback
    import sre_parse as _re_parser  # type: ignore[no-redef]

_MAX_REGEX_PATTERN_LENGTH = 2000
_MAX_EXPLICIT_REPEAT = 1000

_REGEX_FIELD_LABELS: tuple[tuple[str, str], ...] = (
    ("include", "包含"),
    ("exclude", "排除"),
    ("quality", "质量"),
    ("resolution", "分辨率"),
    ("effect", "特效"),
    ("filter", "过滤规则"),
)

_VERSION_SETTINGS_NULLABLE_FIELDS: frozenset[str] = frozenset({
    "keyword",
    "filter",
    "include",
    "exclude",
    "quality",
    "resolution",
    "effect",
    "total_episode",
    "start_episode",
    "downloader",
    "best_version",
    "best_version_full",
    "save_path",
    "search_imdbid",
    "manual_total_episode",
    "skip_library_check",
    "custom_words",
    "media_category",
    "episode_group",
})

_VERSION_SETTINGS_COLLECTION_FIELDS: frozenset[str] = frozenset({
    "sites",
    "filter_groups",
})

_SUBSCRIBE_NULLABLE_FIELDS: frozenset[str] = frozenset({
    "id",
    "name",
    "year",
    "type",
    "keyword",
    "tmdbid",
    "doubanid",
    "bangumiid",
    "anilistid",
    "mediaid",
    "media_source",
    "media_id",
    "season",
    "poster",
    "backdrop",
    "vote",
    "description",
    "filter",
    "version_mode",
    "include",
    "exclude",
    "quality",
    "resolution",
    "effect",
    "total_episode",
    "manual_total_episode",
    "start_episode",
    "lack_episode",
    "completed_episode",
    "state",
    "last_update",
    "username",
    "downloader",
    "best_version",
    "best_version_full",
    "current_priority",
    "save_path",
    "search_imdbid",
    "skip_library_check",
    "include_variants",
    "date",
    "custom_words",
    "media_category",
    "legacy_version_id",
    "episode_group",
})

_SUBSCRIBE_COLLECTION_FIELDS: frozenset[str] = frozenset({
    "sites",
    "filter_groups",
    "include_variant_types",
    "version_rules",
    "version_progress",
    "episode_priority",
    "decision_summary",
    "note",
})

_SUBSCRIBE_SHARE_NULLABLE_FIELDS: frozenset[str] = frozenset({
    "id",
    "subscribe_id",
    "share_title",
    "share_comment",
    "share_user",
    "share_uid",
    "name",
    "year",
    "type",
    "keyword",
    "tmdbid",
    "doubanid",
    "bangumiid",
    "anilistid",
    "media_source",
    "media_id",
    "season",
    "poster",
    "backdrop",
    "vote",
    "description",
    "include",
    "exclude",
    "quality",
    "resolution",
    "effect",
    "total_episode",
    "date",
    "custom_words",
    "media_category",
    "episode_group",
    "count",
})


def _normalize_empty_strings(
    data: Any,
    *,
    nullable_fields: frozenset[str],
    collection_fields: frozenset[str] = frozenset(),
) -> Any:
    """将 dict 载荷中可清空可选字段的空字符串归一化为 None，集合字段空串弹出以走默认值。"""
    if not isinstance(data, dict):
        return data
    normalized = dict(data)
    for key in list(normalized.keys()):
        val = normalized[key]
        if isinstance(val, str) and val.strip() == "":
            if key in nullable_fields:
                normalized[key] = None
            elif key in collection_fields:
                normalized.pop(key, None)
    return normalized


def _strip_empty_regex_branches(pattern: str) -> Optional[str]:
    """清理正则表达式中未转义的空分支（如 ``a||b``、``|a``、``a|``），保留转义竖线与字符类内容。"""
    if not pattern or not pattern.strip():
        return None
    if "|" not in pattern:
        return pattern

    def _split_top_level(expr: str) -> List[str]:
        parts: List[str] = []
        buf: List[str] = []
        in_class = False
        depth = 0
        idx = 0
        length = len(expr)
        while idx < length:
            ch = expr[idx]
            if ch == "\\" and idx + 1 < length:
                buf.append(expr[idx:idx + 2])
                idx += 2
                continue
            if in_class:
                buf.append(ch)
                if ch == "]":
                    in_class = False
                idx += 1
                continue
            if ch == "[":
                in_class = True
                buf.append(ch)
                idx += 1
                continue
            if ch == "(":
                depth += 1
                buf.append(ch)
                idx += 1
                continue
            if ch == ")":
                depth = max(depth - 1, 0)
                buf.append(ch)
                idx += 1
                continue
            if ch == "|" and depth == 0:
                parts.append("".join(buf))
                buf = []
                idx += 1
                continue
            buf.append(ch)
            idx += 1
        parts.append("".join(buf))
        return parts

    def _clean_expr(expr: str) -> str:
        branches = _split_top_level(expr)
        if len(branches) > 1:
            cleaned_branches = []
            for branch in branches:
                cleaned = _clean_expr(branch)
                if cleaned:
                    cleaned_branches.append(cleaned)
            return "|".join(cleaned_branches)

        # 对单个分支内部递归清理非字符类括号中的空分支（跳过 (?...) 的特殊语法前缀）
        out: List[str] = []
        in_class = False
        idx = 0
        length = len(expr)
        while idx < length:
            ch = expr[idx]
            if ch == "\\" and idx + 1 < length:
                out.append(expr[idx:idx + 2])
                idx += 2
                continue
            if in_class:
                out.append(ch)
                if ch == "]":
                    in_class = False
                idx += 1
                continue
            if ch == "[":
                in_class = True
                out.append(ch)
                idx += 1
                continue
            if ch == "(":
                depth = 1
                end_idx = idx + 1
                inner_class = False
                while end_idx < length and depth > 0:
                    c2 = expr[end_idx]
                    if c2 == "\\" and end_idx + 1 < length:
                        end_idx += 2
                        continue
                    if inner_class:
                        if c2 == "]":
                            inner_class = False
                        end_idx += 1
                        continue
                    if c2 == "[":
                        inner_class = True
                        end_idx += 1
                        continue
                    if c2 == "(":
                        depth += 1
                    elif c2 == ")":
                        depth -= 1
                    end_idx += 1
                if depth == 0:
                    inner = expr[idx + 1:end_idx - 1]
                    prefix = ""
                    body = inner
                    if inner.startswith("?"):
                        if inner.startswith("?:"):
                            prefix, body = "?:", inner[2:]
                        elif inner.startswith("?=") or inner.startswith("?!") or inner.startswith("?<=") or inner.startswith("?<!"):
                            sep = 3 if inner.startswith(("?<=", "?<!")) else 2
                            prefix, body = inner[:sep], inner[sep:]
                        elif inner.startswith("?P<") and ">" in inner:
                            gt_idx = inner.index(">")
                            prefix, body = inner[:gt_idx + 1], inner[gt_idx + 1:]
                        else:
                            # 保留内联标志 (?i) / (?i:...) 等复杂前缀不强行改写
                            out.append(expr[idx:end_idx])
                            idx = end_idx
                            continue
                    cleaned_body = _clean_expr(body)
                    out.append(f"({prefix}{cleaned_body})")
                    idx = end_idx
                    continue
            out.append(ch)
            idx += 1
        return "".join(out)

    cleaned_pattern = _clean_expr(pattern)
    return cleaned_pattern if cleaned_pattern and cleaned_pattern.strip() else None


def _branch_can_match_empty(nodes: Any) -> bool:
    """判断正则 AST 分支是否可匹配空串。"""
    for op, av in nodes:
        if op in (_re_parser.MAX_REPEAT, _re_parser.MIN_REPEAT):
            min_r, _max_r, sub = av
            if min_r > 0 and not _branch_can_match_empty(sub):
                return False
        elif op == _re_parser.SUBPATTERN:
            if not _branch_can_match_empty(av[3]):
                return False
        elif op == _re_parser.BRANCH:
            if not any(_branch_can_match_empty(branch) for branch in av[1]):
                return False
        elif op in (_re_parser.AT, _re_parser.ASSERT, _re_parser.ASSERT_NOT):
            continue
        else:
            return False
    return True


def _branch_leading_charset(branch: Any) -> Optional[set[int]]:
    """
    估算正则分支首字符可匹配的字符码点集合（大小写折叠）；返回 None 表示含通配或无法安全证明互斥。
    """
    items = list(branch)
    while items and items[0][0] in (_re_parser.AT, _re_parser.ASSERT, _re_parser.ASSERT_NOT):
        items.pop(0)
    if not items:
        return None
    op, av = items[0]
    if op == _re_parser.LITERAL:
        ch = chr(av)
        return {ord(ch.lower()), ord(ch.upper())}
    if op == _re_parser.NOT_LITERAL:
        return None
    if op == _re_parser.ANY:
        return None
    if op == _re_parser.IN:
        if av and av[0][0] == _re_parser.NEGATE:
            return None
        chars: set[int] = set()
        for sub_op, sub_av in av:
            if sub_op == _re_parser.LITERAL:
                ch = chr(sub_av)
                chars.update((ord(ch.lower()), ord(ch.upper())))
            elif sub_op == _re_parser.RANGE:
                lo, hi = sub_av
                if hi - lo > 256:
                    return None
                for code in range(lo, hi + 1):
                    ch = chr(code)
                    chars.update((ord(ch.lower()), ord(ch.upper())))
            else:
                return None
        return chars
    if op == _re_parser.SUBPATTERN:
        return _branch_leading_charset(av[3])
    if op in (_re_parser.MAX_REPEAT, _re_parser.MIN_REPEAT):
        min_rep, _max_rep, sub = av
        if min_rep == 0:
            return None
        return _branch_leading_charset(sub)
    return None


def _branches_may_overlap(branches: List[Any]) -> bool:
    """判断同一重复量词内的多分支是否存在可空或可重叠匹配路径（如 ``(a|aa)+``、``(\\w|\\d)+``）。"""
    seen_charsets: List[set[int]] = []
    for branch in branches:
        if _branch_can_match_empty(branch):
            return True
        charset = _branch_leading_charset(branch)
        if charset is None:
            return True
        for prev in seen_charsets:
            if prev & charset:
                return True
        seen_charsets.append(charset)
    return False


def has_regex_redos_risk(pattern: str) -> bool:
    """
    基于正则语法树检测潜在灾难性回溯（ReDoS）模式，作为 Schema 与运行期过滤的唯一真相源。

    拦截：
    1. 超长正则或超大显式重复计数；
    2. 嵌套可变/大次数重复（如 ``(a+)+``、``([a-z]+)*``、``(a?)+``）；
    3. 大/无界重复包裹的重叠或可空分支（如 ``(a|aa)+``、``(\\w|\\d)+``）；
    4. 连续 4 个及以上无界通配重复（如 ``.*.*.*.*a``）。
    """
    if len(pattern) > _MAX_REGEX_PATTERN_LENGTH:
        return True
    try:
        parsed = _re_parser.parse(pattern)
    except re.error:
        return False

    max_repeat_const = _re_parser.MAXREPEAT

    def _is_ambiguous_repeat(min_rep: int, max_rep: int) -> bool:
        return max_rep == max_repeat_const or (max_rep > min_rep and max_rep > 1) or max_rep >= 20

    def _is_unbounded_wildcard(op: Any, av: Any) -> bool:
        if op not in (_re_parser.MAX_REPEAT, _re_parser.MIN_REPEAT):
            return False
        _min_r, max_r, sub = av
        if max_r != max_repeat_const or len(sub) != 1:
            return False
        return sub[0][0] in (_re_parser.ANY, _re_parser.IN, _re_parser.CATEGORY)

    def _walk(nodes: Any, inside_repeat: bool) -> bool:
        wildcard_run = 0
        for op, av in nodes:
            if _is_unbounded_wildcard(op, av):
                wildcard_run += 1
                if wildcard_run >= 4:
                    return True
            else:
                wildcard_run = 0

            if op in (_re_parser.MAX_REPEAT, _re_parser.MIN_REPEAT):
                min_rep, max_rep, sub = av
                if max_rep != max_repeat_const and max_rep > _MAX_EXPLICIT_REPEAT:
                    return True
                ambiguous = _is_ambiguous_repeat(min_rep, max_rep)
                variable_repeat = max_rep == max_repeat_const or max_rep != min_rep
                if inside_repeat and (ambiguous or variable_repeat):
                    return True
                if _walk(sub, inside_repeat or ambiguous):
                    return True
            elif op == _re_parser.SUBPATTERN:
                if _walk(av[3], inside_repeat):
                    return True
            elif op == _re_parser.BRANCH:
                branches = av[1]
                if inside_repeat and len(branches) > 1 and _branches_may_overlap(branches):
                    return True
                for branch in branches:
                    if _walk(branch, inside_repeat):
                        return True
            elif op in (_re_parser.ASSERT, _re_parser.ASSERT_NOT):
                if _walk(av[1], False):
                    return True
        return False

    return _walk(parsed, False)


strip_empty_regex_branches = _strip_empty_regex_branches
_has_redos_risk = has_regex_redos_risk


def validate_subscribe_regex_pattern(field_label: str, value: Optional[str]) -> Optional[str]:
    """
    校验并清理订阅过滤正则表达式。

    先清理空分支（如 ``a||b``），再执行 ``re.compile`` 语法校验与 ReDoS 嵌套/重叠量词检测；
    校验失败时抛出 ``ValueError``，供 Pydantic/FastAPI 统一返回 422。
    """
    if value is None:
        return None
    cleaned = _strip_empty_regex_branches(str(value))
    if cleaned is None:
        return None
    try:
        re.compile(cleaned)
    except re.error as err:
        raise ValueError(f"{field_label}正则表达式无效：{err}") from err
    if _has_redos_risk(cleaned):
        raise ValueError(f"{field_label}正则表达式存在潜在回溯风险，请简化嵌套或重叠量词")
    return cleaned


def _resolve_schema_start_episode(raw_start: Optional[int], fallback: int = 1) -> int:
    """解析模型层起始集号：显式 0 保留为 E00，仅 None 回退默认值。"""
    if raw_start is None or isinstance(raw_start, bool):
        return fallback
    try:
        parsed = int(raw_start)
    except (TypeError, ValueError):
        return fallback
    return parsed if parsed >= 0 else fallback


def compute_subscribe_version_total_episode(
        subscribe: "Subscribe", rule: Union[dict, "SubscribeVersionRule"],
) -> int:
    """单版本同剧集组继承最新父范围，独立版本使用自己的已解析总数。"""
    settings = rule.get("settings", {}) if isinstance(rule, dict) else rule.settings
    if not isinstance(settings, dict):
        settings = settings.model_dump(exclude_unset=True)
    parent_total = getattr(subscribe, "total_episode", None) or 0
    configured_total = settings.get("total_episode") or parent_total
    if settings.get("manual_total_episode", getattr(subscribe, "manual_total_episode", 0)):
        return configured_total
    parent_episode_group = getattr(subscribe, "episode_group", None) or None
    episode_group = settings.get("episode_group", parent_episode_group) or None
    if len(getattr(subscribe, "version_rules", None) or []) == 1 and episode_group == parent_episode_group:
        return parent_total or configured_total
    rule_id = rule.get("id") if isinstance(rule, dict) else rule.id
    progress = (getattr(subscribe, "version_progress", None) or {}).get(str(rule_id))
    if not isinstance(progress, dict) and progress is not None:
        progress = progress.model_dump(exclude_unset=True)
    if progress and "episode_group" in progress and (progress["episode_group"] or None) == episode_group:
        return progress.get("total_episode") or configured_total
    return configured_total


def _compute_version_completed_episode(
        subscribe: "Subscribe",
        rule: Union[dict, "SubscribeVersionRule"],
        entry: Any,
        *,
        parent_start: int,
        parent_total: int,
        single_version: bool,
) -> tuple[int, int]:
    """
    计算单个启用版本的真实完成集数与有效总集数。

    洗版版本按 ``episode_priority == 100``（全集洗版按 ``current_priority == 100``）统计；
    非洗版单版本且未跳过媒体库检测时合并 ``known_episodes``，其余仅统计本版本下载事实 ``note``。
    """
    settings = rule.get("settings", {}) if isinstance(rule, dict) else rule.settings
    if not isinstance(settings, dict):
        settings = settings.model_dump(exclude_unset=True)
    version_total = compute_subscribe_version_total_episode(subscribe, rule) or parent_total
    if version_total <= 0:
        return 0, 0

    raw_start = settings.get("start_episode")
    version_start = (
        _resolve_schema_start_episode(raw_start, fallback=parent_start)
        if raw_start is not None
        else parent_start
    )
    version_skipped = min(max(version_start - 1, 0), version_total)
    version_target = set(range(version_start, version_total + 1))
    version_target_count = len(version_target)

    version_best_version = settings.get("best_version")
    if version_best_version is None:
        version_best_version = getattr(subscribe, "best_version", None)
    version_best_full = settings.get("best_version_full")
    if version_best_full is None:
        version_best_full = getattr(subscribe, "best_version_full", None)
    effective_best_version = bool(version_best_version) or bool(version_best_full)

    if effective_best_version:
        current_priority = (
            entry.get("current_priority")
            if isinstance(entry, dict)
            else getattr(entry, "current_priority", None)
        )
        if version_best_full:
            done_count = version_target_count if current_priority == 100 else 0
            if version_target_count == 0:
                return version_skipped, version_total
            missing_count = max(version_target_count - done_count, 0)
            return min(max(version_total - missing_count, 0), version_total), version_total

        episode_priority = (
            entry.get("episode_priority")
            if isinstance(entry, dict)
            else getattr(entry, "episode_priority", None)
        ) or {}
        if not episode_priority and current_priority is not None:
            episode_priority = {
                str(episode): int(current_priority)
                for episode in version_target
            }
        priority_completed = sum(
            1
            for ep_key, priority in episode_priority.items()
            if str(ep_key).isdigit()
            and int(ep_key) in version_target
            and priority == 100
        )
        if version_target_count == 0:
            return version_skipped, version_total
        missing_count = max(version_target_count - priority_completed, 0)
        return min(max(version_total - missing_count, 0), version_total), version_total

    version_skip_library = settings.get("skip_library_check")
    if version_skip_library is None:
        version_skip_library = getattr(subscribe, "skip_library_check", None)
    known = []
    if single_version and not version_skip_library and entry is not None:
        known = (
            entry.get("known_episodes")
            if isinstance(entry, dict)
            else getattr(entry, "known_episodes", None)
        ) or []
    note = (
        entry.get("note")
        if isinstance(entry, dict)
        else getattr(entry, "note", None)
    ) or []
    in_target: set[int] = set()
    for episode in list(note) + list(known):
        try:
            episode_number = int(episode)
        except (TypeError, ValueError):
            continue
        if episode_number in version_target:
            in_target.add(episode_number)
    if version_target_count == 0:
        return version_skipped, version_total
    missing_count = max(version_target_count - len(in_target), 0)
    return min(max(version_total - missing_count, 0), version_total), version_total


def compute_subscribe_completed_episode(subscribe: "Subscribe") -> Optional[int]:
    """
    计算订阅"已完成"集数派生值，仅用于响应填充，不入库。

    起始集之前的集数视为已完成，与原版 ``total_episode - lack_episode`` 口径一致。
    单版本沿用该版本自身口径；多版本启用时按各启用版本真实完成进度的最小值折算，
    避免把不同版本 ``note`` 取并集或用单版本 ``start_episode`` 污染全局进度。
    """
    total_episode = getattr(subscribe, "total_episode", None) or 0
    if getattr(subscribe, "type", None) != MediaType.TV.value or not total_episode:
        return None

    start_episode = _resolve_schema_start_episode(getattr(subscribe, "start_episode", None), fallback=1)
    target_count = max(total_episode - start_episode + 1, 0)
    skipped_count = min(max(start_episode - 1, 0), total_episode)
    version_rules = getattr(subscribe, "version_rules", None) or []
    if version_rules:
        progress = getattr(subscribe, "version_progress", None) or {}
        single_version = len(version_rules) == 1
        enabled_stats: List[tuple[int, int]] = []
        for rule in version_rules:
            if not (rule.get("enabled", True) if isinstance(rule, dict) else rule.enabled):
                continue
            rule_id = rule.get("id") if isinstance(rule, dict) else getattr(rule, "id", None)
            entry = progress.get(str(rule_id))
            enabled_stats.append(
                _compute_version_completed_episode(
                    subscribe,
                    rule,
                    entry,
                    parent_start=start_episode,
                    parent_total=total_episode,
                    single_version=single_version,
                )
            )
        if not enabled_stats:
            return skipped_count
        if len(enabled_stats) == 1:
            return min(enabled_stats[0][0], total_episode)
        # 多版本启用时按各版本完成率折算至父总集数并取最小，确保仅全部版本完成时才显示满分。
        scaled = [
            (version_done * total_episode) // version_total if version_total > 0 else 0
            for version_done, version_total in enabled_stats
        ]
        return min(scaled)
    effective_best_version = bool(getattr(subscribe, "best_version", None)) or bool(
        getattr(subscribe, "best_version_full", None)
    )
    if not effective_best_version:
        lack = getattr(subscribe, "lack_episode", None) or 0
        return min(max(total_episode - lack, 0), total_episode)

    if getattr(subscribe, "best_version_full", None):
        if target_count == 0:
            return skipped_count
        done_count = target_count if getattr(subscribe, "current_priority", None) == 100 else 0
        missing_count = max(target_count - done_count, 0)
        return min(max(total_episode - missing_count, 0), total_episode)

    episode_priority = getattr(subscribe, "episode_priority", None) or {}
    current_priority = getattr(subscribe, "current_priority", None)
    if not episode_priority and current_priority is not None:
        # 兼容只有整体优先级的洗版快照，响应派生值需与链路侧按集口径保持一致。
        episode_priority = {
            str(episode): int(current_priority)
            for episode in range(start_episode, total_episode + 1)
        }
    priority_completed = sum(
        1
        for ep_key, priority in episode_priority.items()
        if str(ep_key).isdigit()
        and start_episode <= int(ep_key) <= total_episode
        and priority == 100
    )
    if target_count == 0:
        return skipped_count
    missing_count = max(target_count - priority_completed, 0)
    return min(max(total_episode - missing_count, 0), total_episode)


class SubscribeVersionSettings(BaseModel):
    """版本子订阅的完整、独立设置快照。"""

    keyword: Optional[str] = None
    filter: Optional[str] = None
    include: Optional[str] = None
    exclude: Optional[str] = None
    quality: Optional[str] = None
    resolution: Optional[str] = None
    effect: Optional[str] = None
    total_episode: Optional[int] = 0
    start_episode: Optional[int] = None
    sites: List[int] = Field(default_factory=list)
    downloader: Optional[str] = None
    best_version: Optional[int] = None
    best_version_full: Optional[int] = None
    save_path: Optional[str] = None
    search_imdbid: Optional[int] = 0
    skip_library_check: Optional[int] = None
    manual_total_episode: Optional[int] = 0
    custom_words: Optional[str] = None
    media_category: Optional[str] = None
    filter_groups: List[str] = Field(default_factory=list)
    episode_group: Optional[str] = None

    model_config = ConfigDict(extra="forbid")

    @model_validator(mode="before")
    @classmethod
    def _normalize_nullable_collections(cls, data: Any) -> Any:
        if isinstance(data, dict):
            normalized = _normalize_empty_strings(
                data,
                nullable_fields=_VERSION_SETTINGS_NULLABLE_FIELDS,
                collection_fields=_VERSION_SETTINGS_COLLECTION_FIELDS,
            )
            if "sites" in normalized and normalized["sites"] is None:
                normalized["sites"] = []
            if "filter_groups" in normalized and normalized["filter_groups"] is None:
                normalized["filter_groups"] = []
            return normalized
        return data

    @model_validator(mode="after")
    def _validate_regex_fields(self) -> "SubscribeVersionSettings":
        for field_name, field_label in _REGEX_FIELD_LABELS:
            if field_name not in self.model_fields_set:
                continue
            setattr(
                self,
                field_name,
                validate_subscribe_regex_pattern(field_label, getattr(self, field_name)),
            )
        return self


class SubscribeVersionRule(BaseModel):
    """一个具名版本及其独立匹配设置。"""

    id: str
    name: str
    enabled: bool = True
    release_group: Optional[str] = Field(
        None, description="制作组规则：A&B 或 A@B 要求成员全部参与且顺序不限，其余表达式按正则匹配"
    )
    settings: SubscribeVersionSettings

    model_config = ConfigDict(extra="forbid")

    @model_validator(mode="before")
    @classmethod
    def _normalize_release_group(cls, data: Any) -> Any:
        return _normalize_empty_strings(data, nullable_fields=frozenset({"release_group"}))

    @model_validator(mode="after")
    def _validate_release_group(self) -> "SubscribeVersionRule":
        if "release_group" in self.model_fields_set:
            self.release_group = validate_subscribe_regex_pattern("制作组", self.release_group)
        return self



class SubscribeDecisionSummary(BaseModel):
    """最近一次订阅搜索的结构化判定结果。"""

    target: Optional[str] = None
    searched: int = 0
    matched: int = 0
    downloaded: int = 0
    result: str
    reason: Optional[str] = None
    updated_at: str

class SubscribeVersionProgress(BaseModel):
    """版本运行事实；只读输入，不允许公共写接口覆盖。"""

    state: Optional[str] = None
    last_update: Optional[str] = None
    lack_episode: Optional[int] = None
    # 运行范围与剧集组同存，不能用兄弟版本的总数重算完成状态。
    total_episode: Optional[int] = None
    episode_group: Optional[str] = None
    # 与 note 分离；旧快照没有明确集号时不能用可能已经变化的目标范围反推。
    known_episodes: Optional[List[int]] = None
    note: Any = None
    current_priority: Optional[int] = None
    episode_priority: Dict[str, int] = Field(default_factory=dict)
    completed: bool = False
    decision_summary: Optional[SubscribeDecisionSummary] = None

    @model_validator(mode="before")
    @classmethod
    def _normalize_nullable_progress_fields(cls, data: Any) -> Any:
        if isinstance(data, dict):
            normalized = dict(data)
            if normalized.get("episode_priority") is None and "episode_priority" in normalized:
                normalized["episode_priority"] = {}
            if normalized.get("completed") is None and "completed" in normalized:
                normalized["completed"] = False
            return normalized
        return data


class Subscribe(BaseModel):
    """订阅公共请求与响应模型。"""

    # 公共创建和更新接口不得接收系统字段和运行事实；其余字段默认作为订阅输入透传。
    PUBLIC_WRITE_EXCLUDED_FIELDS: ClassVar[frozenset[str]] = frozenset({
        "version_progress", "version_mode", "legacy_version_id", "decision_summary",
        "id", "poster", "backdrop", "vote", "description", "lack_episode", "completed_episode",
        "note", "state", "last_update", "username", "current_priority", "episode_priority", "date",
        "manual_total_episode",
    })

    id: Optional[int] = None
    # 订阅名称
    name: Optional[str] = None
    # 订阅年份
    year: Optional[str] = None
    # 订阅类型 电影/电视剧
    type: Optional[str] = None
    # 搜索关键字
    keyword: Optional[str] = None
    tmdbid: Optional[int] = None
    doubanid: Optional[str] = None
    bangumiid: Optional[int] = None
    anilistid: Optional[int] = None
    mediaid: Optional[str] = None
    media_source: Optional[str] = None
    media_id: Optional[str] = None
    # 季号
    season: Optional[int] = None
    # 海报
    poster: Optional[str] = None
    # 背景图
    backdrop: Optional[str] = None
    # 评分
    vote: Optional[float] = 0.0
    # 描述
    description: Optional[str] = None
    # 过滤规则
    filter: Optional[str] = None
    # 多版本规则由客户端完整提交；进度仅由服务端运行链路写入
    version_rules: Optional[List[SubscribeVersionRule]] = None
    version_mode: Optional[str] = None
    version_progress: Optional[Dict[str, SubscribeVersionProgress]] = None
    decision_summary: Optional[SubscribeDecisionSummary] = None
    # 包含
    include: Optional[str] = None
    # 排除
    exclude: Optional[str] = None
    # 质量
    quality: Optional[str] = None
    # 分辨率
    resolution: Optional[str] = None
    # 特效
    effect: Optional[str] = None
    # 总集数
    total_episode: Optional[int] = 0
    # 是否手动固定总集数；由服务端根据订阅编辑维护。
    manual_total_episode: Optional[int] = 0
    # 开始集数
    start_episode: Optional[int] = None
    # 缺失集数
    lack_episode: Optional[int] = 0
    # 已完成集数，包含起始集之前视为完成的集数
    completed_episode: Optional[int] = None
    # 附加信息
    note: Optional[Any] = None
    # 状态：N-新建， R-订阅中
    state: Optional[str] = None
    # 最后更新时间
    last_update: Optional[str] = None
    # 订阅用户
    username: Optional[str] = None
    # 订阅站点
    sites: Optional[List[int]] = Field(default_factory=list)
    # 下载器
    downloader: Optional[str] = None
    # 是否洗版
    best_version: Optional[int] = None
    # 是否只洗全集整包
    best_version_full: Optional[int] = None
    # 当前优先级
    current_priority: Optional[int] = None
    # 洗版时已下载剧集的优先级状态
    episode_priority: Optional[Dict[str, int]] = None
    # 保存路径
    save_path: Optional[str] = None
    # 是否使用 imdbid 搜索
    search_imdbid: Optional[int] = 0
    # 是否跳过媒体库存在检测 0否 1是
    skip_library_check: Optional[int] = 0
    # 是否包含衍生内容（加更、纯享、抢鲜、花絮等） 0否(默认仅追正片) 1是
    include_variants: Optional[int] = 0
    # 允许的衍生内容类型列表（空表示开启包含衍生时全收）
    include_variant_types: Optional[List[str]] = Field(default_factory=list)
    # 时间
    date: Optional[str] = None
    # 自定义识别词
    custom_words: Optional[str] = None
    # 自定义媒体类别
    media_category: Optional[str] = None
    # 过滤规则组
    filter_groups: Optional[List[str]] = Field(default_factory=list)
    # 剧集组
    legacy_version_id: Optional[str] = None
    episode_group: Optional[str] = None

    model_config = ConfigDict(from_attributes=True)

    @model_validator(mode="before")
    @classmethod
    def _normalize_empty_optional_fields(cls, data: Any) -> Any:
        return _normalize_empty_strings(
            data,
            nullable_fields=_SUBSCRIBE_NULLABLE_FIELDS,
            collection_fields=_SUBSCRIBE_COLLECTION_FIELDS,
        )

    @model_validator(mode="after")
    def _validate_regex_fields(self) -> "Subscribe":
        for field_name, field_label in _REGEX_FIELD_LABELS:
            if field_name not in self.model_fields_set:
                continue
            setattr(
                self,
                field_name,
                validate_subscribe_regex_pattern(field_label, getattr(self, field_name)),
            )
        return self

    @model_validator(mode="after")
    def _fill_completed_episode(self) -> "Subscribe":
        """填充电视剧订阅的派生完成集数。"""
        if self.completed_episode is None:
            self.completed_episode = compute_subscribe_completed_episode(self)
        return self

    @model_validator(mode="after")
    def _fill_last_update(self) -> "Subscribe":
        """汇总现有版本的最新更新时间，仅填充响应，不回写父订阅运行事实。"""
        if not self.version_rules or not self.version_progress:
            return self
        # 保留原版父时间；停用版本仍有历史事实，已删除规则的残留快照不参与展示。
        candidates = [self.last_update]
        for rule in self.version_rules:
            progress = self.version_progress.get(rule.id)
            if progress:
                candidates.append(progress.last_update)
        latest_time = None
        for value in candidates:
            if not value:
                continue
            try:
                parsed = datetime.strptime(value, "%Y-%m-%d %H:%M:%S")
            except ValueError:
                continue
            if latest_time is None or parsed > latest_time:
                latest_time = parsed
                self.last_update = value
        return self

    @model_validator(mode="after")
    def _fill_decision_summary(self) -> "Subscribe":
        """顶层决策摘要为空时，从启用版本的最新运行摘要派生填充供卡片展示。"""
        if self.decision_summary is not None or not self.version_rules or not self.version_progress:
            return self
        latest_summary: Optional[SubscribeDecisionSummary] = None
        latest_time: Optional[datetime] = None
        for rule in self.version_rules:
            if not rule.enabled:
                continue
            progress = self.version_progress.get(rule.id)
            summary = progress.decision_summary if progress else None
            if summary is None:
                continue
            parsed_time: Optional[datetime] = None
            if summary.updated_at:
                try:
                    parsed_time = datetime.strptime(summary.updated_at, "%Y-%m-%d %H:%M:%S")
                except ValueError:
                    parsed_time = None
            if latest_summary is None:
                latest_summary = summary
                latest_time = parsed_time
                continue
            if parsed_time is not None and (latest_time is None or parsed_time > latest_time):
                latest_summary = summary
                latest_time = parsed_time
        if latest_summary is not None:
            self.decision_summary = latest_summary.model_copy(deep=True)
        return self

    @model_validator(mode="after")
    def _validate_version_rules(self) -> "Subscribe":
        if self.version_mode not in (None, "any", "all"):
            raise ValueError("version_mode must be any or all")
        if self.version_rules is not None:
            ids = [rule.id for rule in self.version_rules]
            if len(ids) != len(set(ids)):
                raise ValueError("version rule IDs must be unique")
            if self.version_rules:
                # 历史重订等链路可能遗留 ORM 默认值 any，读取和入参统一按非空规则归一为 all
                self.version_mode = "all"
        return self

    def to_public_write_payload(self, *, exclude_unset: bool = False) -> Dict[str, Any]:
        """裁剪公共订阅写入字段，避免请求体覆盖下载事实和运行状态。"""
        return self.model_dump(
            exclude=self.PUBLIC_WRITE_EXCLUDED_FIELDS,
            exclude_unset=exclude_unset,
        )


class SubscribeShare(BaseModel):
    """订阅分享信息模型。"""

    # 分享ID
    id: Optional[int] = None
    # 订阅ID
    subscribe_id: Optional[int] = None
    # 分享标题
    share_title: Optional[str] = None
    # 分享说明
    share_comment: Optional[str] = None
    # 分享人
    share_user: Optional[str] = None
    # 分享人唯一ID
    share_uid: Optional[str] = None
    # 订阅名称
    name: Optional[str] = None
    # 订阅年份
    year: Optional[str] = None
    # 订阅类型 电影/电视剧
    type: Optional[str] = None
    # 搜索关键字
    keyword: Optional[str] = None
    tmdbid: Optional[int] = None
    doubanid: Optional[str] = None
    bangumiid: Optional[int] = None
    anilistid: Optional[int] = None
    media_source: Optional[str] = None
    media_id: Optional[str] = None
    # 季号
    season: Optional[int] = None
    # 海报
    poster: Optional[str] = None
    # 背景图
    backdrop: Optional[str] = None
    # 评分
    vote: Optional[float] = 0.0
    # 描述
    description: Optional[str] = None
    # 包含
    include: Optional[str] = None
    # 排除
    exclude: Optional[str] = None
    # 质量
    quality: Optional[str] = None
    # 分辨率
    resolution: Optional[str] = None
    # 特效
    effect: Optional[str] = None
    # 总集数
    total_episode: Optional[int] = 0
    # 时间
    date: Optional[str] = None
    # 自定义识别词
    custom_words: Optional[str] = None
    # 自定义媒体类别
    media_category: Optional[str] = None
    # 自定义剧集组
    episode_group: Optional[str] = None
    # 复用人次
    count: Optional[int] = 0

    @model_validator(mode="before")
    @classmethod
    def _normalize_empty_optional_fields(cls, data: Any) -> Any:
        return _normalize_empty_strings(data, nullable_fields=_SUBSCRIBE_SHARE_NULLABLE_FIELDS)

    @model_validator(mode="after")
    def _validate_regex_fields(self) -> "SubscribeShare":
        for field_name, field_label in _REGEX_FIELD_LABELS:
            if field_name not in self.model_fields_set:
                continue
            if hasattr(self, field_name):
                setattr(
                    self,
                    field_name,
                    validate_subscribe_regex_pattern(field_label, getattr(self, field_name)),
                )
        return self


class SubscribeShareStatistics(BaseModel):
    """订阅分享统计模型。"""

    # 分享人
    share_user: Optional[str] = None
    # 分享数量
    share_count: Optional[int] = 0
    # 总复用人次
    total_reuse_count: Optional[int] = 0


class SubscribeDownloadFileInfo(BaseModel):
    """订阅关联下载文件信息模型。"""

    # 种子名称
    torrent_title: Optional[str] = None
    # 站点名称
    site_name: Optional[str] = None
    # 下载器
    downloader: Optional[str] = None
    # hash
    hash: Optional[str] = None
    # 文件路径
    file_path: Optional[str] = None


class SubscribeLibraryFileInfo(BaseModel):
    """订阅关联媒体库文件信息模型。"""

    # 存储
    storage: Optional[str] = "local"
    # 文件路径
    file_path: Optional[str] = None
    # 媒体服务器名称
    server: Optional[str] = None
    # 媒体服务器类型：emby、jellyfin、plex 等
    server_type: Optional[str] = None
    # 媒体服务器条目 ID
    itemid: Optional[str] = None


class SubscribeEpisodeInfo(BaseModel):
    """订阅单集文件统计信息模型。"""

    # 标题
    title: Optional[str] = None
    # 描述
    description: Optional[str] = None
    # 背景图
    backdrop: Optional[str] = None
    # 下载文件信息
    download: Optional[List[SubscribeDownloadFileInfo]] = Field(default_factory=list)
    # 媒体库文件信息
    library: Optional[List[SubscribeLibraryFileInfo]] = Field(default_factory=list)


class SubscrbieInfo(BaseModel):
    """订阅详情及分集文件汇总响应模型。"""

    # 订阅信息
    subscribe: Optional[Subscribe] = None
    # 集信息 {集号: {download: 文件路径，library: 文件路径, backdrop: url, title: 标题, description: 描述}}
    episodes: Optional[Dict[int, SubscribeEpisodeInfo]] = Field(default_factory=dict)

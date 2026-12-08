"""刮削配置清洗与规范化工具。"""

from collections.abc import Mapping
from dataclasses import dataclass, field
from typing import Any, Optional

from app.schemas.types import ScrapingMetadata, ScrapingPolicy, ScrapingTarget

DEFAULT_SCRAPING_POLICY_VALUE = "missingOnly"

_CANONICAL_POLICY_VALUES: dict[ScrapingPolicy, str] = {
    ScrapingPolicy.SKIP: "skip",
    ScrapingPolicy.MISSINGONLY: "missingOnly",
    ScrapingPolicy.OVERWRITE: "overwrite",
}


@dataclass
class ScrapingSwitchsSanitizeResult:
    """刮削配置清洗结果。"""

    cleaned: dict[str, Any] = field(default_factory=dict)
    dropped_keys: list[str] = field(default_factory=list)
    downgraded_items: list[str] = field(default_factory=list)
    changed: bool = False


def resolve_scraping_policy(value: Any) -> Optional[ScrapingPolicy]:
    """解析单个刮削策略值；合法返回 ScrapingPolicy，非法返回 None。"""
    if isinstance(value, bool):
        return ScrapingPolicy.MISSINGONLY if value else ScrapingPolicy.SKIP
    if isinstance(value, ScrapingPolicy):
        return value
    if isinstance(value, str):
        text = value.strip()
        if not text:
            return None
        try:
            return ScrapingPolicy(text)
        except ValueError:
            return None
    return None


def parse_scraping_switch_key(
    key: Any,
) -> Optional[tuple[ScrapingTarget, ScrapingMetadata, str]]:
    """
    校验并解析单个刮削配置键（格式：<target>_<metadata>）。

    :return: 合法时返回 (ScrapingTarget, ScrapingMetadata, 规范小写键)，否则返回 None
    """
    if not isinstance(key, str) or "_" not in key:
        return None
    raw_target, raw_metadata = key.split("_", 1)
    target_text = raw_target.strip()
    metadata_text = raw_metadata.strip()
    if not target_text or not metadata_text:
        return None
    try:
        target = ScrapingTarget(target_text)
        metadata = ScrapingMetadata(metadata_text)
    except ValueError:
        return None
    canonical_key = f"{target.name.lower()}_{metadata.name.lower()}"
    return target, metadata, canonical_key


def sanitize_scraping_switchs(raw: Any) -> ScrapingSwitchsSanitizeResult:
    """
    清洗 ScrapingSwitchs 字典，移除 NEO 不支持的刮削目标/元数据键并降级不兼容策略。

    兼容前端驼峰字符串（skip / missingOnly / overwrite）、中文值、大小写变体与历史布尔值；
    合法键值保持原规范表示，避免对已干净配置触发不必要的写回。
    """
    if not isinstance(raw, Mapping):
        return ScrapingSwitchsSanitizeResult(
            cleaned={},
            changed=raw is not None,
        )

    cleaned: dict[str, Any] = {}
    dropped_keys: list[str] = []
    downgraded_items: list[str] = []
    changed = False

    for raw_key, raw_value in raw.items():
        parsed_key = parse_scraping_switch_key(raw_key)
        if parsed_key is None:
            dropped_keys.append(str(raw_key))
            changed = True
            continue

        _, _, canonical_key = parsed_key
        if raw_key != canonical_key:
            changed = True

        resolved_policy = resolve_scraping_policy(raw_value)
        if resolved_policy is None:
            cleaned[canonical_key] = DEFAULT_SCRAPING_POLICY_VALUE
            downgraded_items.append(
                f"{canonical_key}={raw_value!r}->{DEFAULT_SCRAPING_POLICY_VALUE}"
            )
            changed = True
            continue

        if isinstance(raw_value, ScrapingPolicy):
            cleaned[canonical_key] = _CANONICAL_POLICY_VALUES[resolved_policy]
            changed = True
        elif isinstance(raw_value, bool):
            cleaned[canonical_key] = raw_value
        elif isinstance(raw_value, str):
            stripped = raw_value.strip()
            if stripped != raw_value:
                changed = True
            cleaned[canonical_key] = stripped
        else:
            cleaned[canonical_key] = _CANONICAL_POLICY_VALUES[resolved_policy]
            changed = True

    return ScrapingSwitchsSanitizeResult(
        cleaned=cleaned,
        dropped_keys=dropped_keys,
        downgraded_items=downgraded_items,
        changed=changed,
    )

"""
词表读取辅助:本地词表(用户手编辑)与远程同步词表(追加)合并。
"""
from typing import Dict, List, Set, Union

from app.db.systemconfig_oper import SystemConfigOper
from app.schemas.types import SystemConfigKey

_WORDS_TABLE_TO_CONFIG_KEY: Dict[str, str] = {
    "identifiers": SystemConfigKey.CustomIdentifiers.value,
    "releaseGroups": SystemConfigKey.CustomReleaseGroups.value,
    "customization": SystemConfigKey.Customization.value,
    "excludeWords": SystemConfigKey.TransferExcludeWords.value,
    "contentVariantRules": SystemConfigKey.ContentVariantRules.value,
}


class WordsHelper:
    """词表合并读取:本地在前,远程同步内容追加在后,按行去重。"""

    @staticmethod
    def get_synced_words() -> Dict[str, Dict[str, List[str]]]:
        """
        只读取仍在同步源列表且已勾选对应词表的远程词表，防止已删除源或取消勾选词表的历史残留继续生效。
        """
        oper = SystemConfigOper()
        sources = oper.get(SystemConfigKey.WordsSyncSources)
        if not isinstance(sources, list):
            sources = []
        allowed_tables_by_url: Dict[str, Set[str]] = {}
        for source in sources:
            if not isinstance(source, dict):
                continue
            url = (source.get("url") or "").strip()
            if not url:
                continue
            raw_tables = source.get("tables")
            if raw_tables is None:
                # 兼容旧配置未存 tables 字段时默认全量 4 词表
                allowed = set(_WORDS_TABLE_TO_CONFIG_KEY.values())
            elif isinstance(raw_tables, list):
                allowed = {
                    _WORDS_TABLE_TO_CONFIG_KEY[t]
                    for t in raw_tables
                    if t in _WORDS_TABLE_TO_CONFIG_KEY
                }
            else:
                allowed = set()
            if url in allowed_tables_by_url:
                allowed_tables_by_url[url].update(allowed)
            else:
                allowed_tables_by_url[url] = allowed

        synced_words = oper.get(SystemConfigKey.SyncedWords)
        if not isinstance(synced_words, dict):
            return {}
        filtered: Dict[str, Dict[str, List[str]]] = {}
        for url, tables in synced_words.items():
            if url not in allowed_tables_by_url or not isinstance(tables, dict):
                continue
            allowed_keys = allowed_tables_by_url[url]
            if not allowed_keys:
                continue
            kept_tables = {
                key: lines
                for key, lines in tables.items()
                if key in allowed_keys and lines
            }
            if kept_tables:
                filtered[url] = kept_tables
        return filtered

    @staticmethod
    def get_merged_words(key: Union[str, SystemConfigKey]) -> List[str]:
        """
        读取指定词表:本地配置 + 各远程同步源追加(去重,保序)。
        """
        key_value = key.value if isinstance(key, SystemConfigKey) else str(key)
        oper = SystemConfigOper()
        local = oper.get(key) or []
        if not isinstance(local, list):
            local = [local]
        merged: List[str] = list(local)
        seen = set(local)
        synced_words = WordsHelper.get_synced_words()
        for tables in synced_words.values():
            if not isinstance(tables, dict):
                continue
            for line in tables.get(key_value) or []:
                if line not in seen:
                    seen.add(line)
                    merged.append(line)
        return merged

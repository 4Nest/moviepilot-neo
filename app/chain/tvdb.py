from typing import List

from app.chain import ChainBase


class TvdbChain(ChainBase):
    """
    Tvdb处理链，单例运行
    """

    @staticmethod
    def _extract_tvdb_ids(tvdb_info_list) -> List[int]:
        """从搜索结果中安全提取有效的整数 TVDB ID 列表。"""
        if not tvdb_info_list or not isinstance(tvdb_info_list, list):
            return []
        tvdb_ids: List[int] = []
        for item in tvdb_info_list:
            if not isinstance(item, dict):
                continue
            raw_id = item.get("tvdb_id")
            if raw_id is None:
                continue
            try:
                tvdb_ids.append(int(raw_id))
            except (TypeError, ValueError):
                continue
        return tvdb_ids

    def get_tvdbid_by_name(self, title: str) -> List[int]:
        """根据标题搜索 TVDB ID 列表。"""
        tvdb_info_list = self.run_module("search_tvdb", title=title)
        return self._extract_tvdb_ids(tvdb_info_list)

    async def async_get_tvdbid_by_name(self, title: str) -> List[int]:
        """根据标题异步搜索 TVDB ID 列表。"""
        tvdb_info_list = await self.async_run_module("search_tvdb", title=title)
        return self._extract_tvdb_ids(tvdb_info_list)

"""
通过 Milkie 接口搜索种子并转换为通用索引结果。
"""

from typing import Any, List, Optional, Tuple
from urllib.parse import quote

from app.core.config import settings
from app.log import logger
from app.schemas.types import MediaType
from app.utils.http import AsyncRequestUtils, RequestUtils
from app.utils.string import StringUtils


class MilkieSpider:
    """
    Milkie JSON API 种子搜索适配器。
    """

    _size = 100
    _timeout = 15
    _proxy: Optional[dict[str, Any]] = None
    _searchurl = "%sapi/v1/torrents"
    _downloadurl = "%sapi/v1/torrents/%s/torrent?key=%s"
    _pageurl = "%sbrowse/%s"

    # 电影分类
    _movie_category = "1"
    # 电视剧分类
    _tv_category = "2"
    # 音乐分类
    _music_category = "3"

    # 站点分类到媒体类型的映射，未覆盖的分类不输出媒体类型
    _category_mapping = {
        1: MediaType.MOVIE,
        2: MediaType.TV,
    }

    def __init__(self, indexer: dict[str, Any]):
        """
        使用站点配置初始化 Milkie 请求上下文。
        """
        self._indexerid = None
        self._domain = "https://milkie.cc/"
        self._name = "Milkie"
        self._apikey = None
        self._ua = settings.USER_AGENT
        if indexer:
            self._indexerid = indexer.get("id")
            self._domain = str(indexer.get("domain") or self._domain)
            if not self._domain.endswith("/"):
                self._domain = f"{self._domain}/"
            self._searchurl = self._searchurl % self._domain
            self._name = indexer.get("name") or self._name
            if indexer.get("proxy"):
                self._proxy = settings.PROXY
            self._apikey = str(indexer.get("apikey") or "").strip()
            self._ua = str(indexer.get("ua") or settings.USER_AGENT).strip()
            self._timeout = indexer.get("timeout") or 15
        self.error_detail: Optional[str] = None

    @classmethod
    def get_search_page_size(cls, keyword: Optional[str] = None) -> Optional[int]:
        """
        获取搜索接口单页容量。

        :param keyword: 保留统一入口参数，不影响本站的分页容量
        :return: 本站搜索接口的固定单页记录数
        """
        return cls._size

    def test_connection(self) -> Tuple[bool, str]:
        """
        通过最小种子查询验证 Milkie API Key，空列表也是有效响应。

        :return: 认证是否有效及连接或响应失败原因
        """
        if not self._apikey:
            return False, "请配置站点 API Key"
        res = RequestUtils(
            headers={
                "Accept": "application/json",
                "User-Agent": self._ua,
                "x-milkie-auth": self._apikey,
            },
            proxies=self._proxy,
            timeout=self._timeout,
        ).get_res(
            url=f"{self._domain.rstrip('/')}/api/v1/torrents?ps=1",
            allow_redirects=False,
        )
        if res is None:
            return False, "无法打开网站！"
        try:
            if res.status_code == 200:
                try:
                    payload = res.json()
                except ValueError:
                    return False, "站点返回了无效的种子数据"
                if isinstance(payload, dict) and isinstance(payload.get("torrents"), list):
                    return True, "连接成功"
                return False, "站点返回了无效的种子数据"
            if res.status_code in (401, 403):
                return False, "API Key 无效或已过期"
            return False, f"错误：{res.status_code} {res.reason}"
        finally:
            res.close()

    def __get_params(
        self,
        keyword: Optional[str] = None,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0,
    ) -> dict[str, Any]:
        """
        获取搜索参数。
        """
        params: dict[str, Any] = {
            "pi": int(page or 0),
            "ps": self._size,
            "oby": "created_at",
            "odir": "desc",
        }
        if keyword:
            params["query"] = keyword
            if mtype == MediaType.MOVIE:
                params["categories"] = self._movie_category
            elif mtype == MediaType.TV:
                params["categories"] = self._tv_category
        return params

    @staticmethod
    def __parse_created_at(created_at: str) -> str:
        """
        将站点 ISO8601 发布时间转换为本地日期时间文本。
        """
        return StringUtils.unify_datetime_str(created_at) or (created_at or "")

    def __parse_result(self, results: List[dict[str, Any]]) -> List[dict[str, Any]]:
        """
        解析搜索结果。
        """
        torrents: List[dict[str, Any]] = []
        if not results:
            return torrents

        for result in results:
            category = self._category_mapping.get(result.get("category") or 0)
            torrent: dict[str, Any] = {
                "title": result.get("releaseName"),
                "description": result.get("id"),
                # API Key 含 URL 保留字符，必须编码后拼入下载链接
                "enclosure": self._downloadurl % (
                    self._domain,
                    result.get("id"),
                    quote(self._apikey or "", safe=""),
                ),
                "pubdate": self.__parse_created_at(result.get("createdAt") or ""),
                "size": result.get("size"),
                "seeders": result.get("seeders"),
                "peers": result.get("leechers"),
                "grabs": result.get("downloaded"),
                # 站点无分享率考核，等效全站免费
                "downloadvolumefactor": 0,
                "uploadvolumefactor": 1,
                "page_url": self._pageurl % (self._domain, result.get("id")),
                "category": category.value if category else None,
            }
            externals = result.get("externals") or {}
            if externals.get("imdb"):
                torrent["imdbid"] = externals.get("imdb")
            torrents.append(torrent)

        return torrents

    def __process_response(self, res: Any) -> Tuple[bool, List[dict[str, Any]]]:
        """
        统一判定搜索响应状态并投影 Milkie 种子结果。
        """
        if res and res.status_code == 200:
            try:
                payload = res.json()
            except ValueError:
                self.error_detail = "Milkie 响应不是有效 JSON"
                logger.warning(f"{self._name} {self.error_detail}")
                return True, []
            results = payload.get("torrents") or [] if isinstance(payload, dict) else []
            self.error_detail = None
            return False, self.__parse_result(results)
        if res is not None:
            if res.status_code in (401, 403):
                self.error_detail = "API Key 无效或已过期"
                logger.warn(f"{self._name} 搜索失败，API Key 无效或已过期")
            else:
                self.error_detail = f"HTTP {res.status_code}"
                logger.warn(f"{self._name} 搜索失败，错误码：{res.status_code}")
            return True, []
        self.error_detail = f"无法连接 {self._domain}"
        logger.warn(f"{self._name} 搜索失败，无法连接 {self._domain}")
        return True, []

    def __get_headers(self) -> dict[str, str]:
        """
        构造带 API Key 认证的请求头。
        """
        return {
            "x-milkie-auth": self._apikey or "",
            "User-Agent": self._ua or "",
        }

    def search(
        self,
        keyword: str,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0,
    ) -> Tuple[bool, List[dict[str, Any]]]:
        """
        同步搜索 Milkie 种子。

        :param keyword: 搜索关键词；为空时按站点接口规则浏览资源
        :param mtype: 目标媒体类型，未指定时不额外限制媒体类型
        :param page: 从 0 开始的搜索页码
        :return: 是否发生错误及标准化资源列表
        """
        if not self._apikey:
            self.error_detail = "未配置 API Key"
            logger.warn(f"{self._name} 未配置 API Key，无法搜索")
            return True, []

        params = self.__get_params(keyword, mtype, page)
        res = RequestUtils(
            headers=self.__get_headers(),
            proxies=self._proxy,
            timeout=self._timeout,
        ).get_res(url=self._searchurl, params=params)
        return self.__process_response(res)

    async def async_search(
        self,
        keyword: str,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0,
    ) -> Tuple[bool, List[dict[str, Any]]]:
        """
        异步搜索 Milkie 种子。

        :param keyword: 搜索关键词；为空时按站点接口规则浏览资源
        :param mtype: 目标媒体类型，未指定时不额外限制媒体类型
        :param page: 从 0 开始的搜索页码
        :return: 是否发生错误及标准化资源列表
        """
        if not self._apikey:
            self.error_detail = "未配置 API Key"
            logger.warn(f"{self._name} 未配置 API Key，无法搜索")
            return True, []

        params = self.__get_params(keyword, mtype, page)
        res = await AsyncRequestUtils(
            headers=self.__get_headers(),
            proxies=self._proxy,
            timeout=self._timeout,
        ).get_res(url=self._searchurl, params=params)
        return self.__process_response(res)

import re
from typing import Tuple, List, Optional

from app.core.cache import TTLCache
from app.core.config import settings
from app.log import logger
from app.utils.http import RequestUtils, AsyncRequestUtils
from app.utils.string import StringUtils


class TNodeSpider:
    _size = 100
    _baseurl = "%sapi/torrent/advancedSearch"
    _downloadurl = "%sapi/torrent/download/%s"
    _pageurl = "%storrent/info/%s"
    # 按 (domain, cookie_hash) 隔离多站点 CSRF Token，避免单例串站及鉴权失效 24h 死锁
    _token_cache = TTLCache(region="indexer_spider", maxsize=64, ttl=60 * 60 * 24)
    _AUTH_RETRY_STATUSES = frozenset({401, 403, 419})

    @classmethod
    def get_search_page_size(cls, keyword: Optional[str] = None) -> Optional[int]:
        """
        获取搜索接口单页容量。
        """
        return cls._size

    def __init__(self, indexer: dict):
        self._indexerid = None
        self._domain = None
        self._searchurl = None
        self._name = ""
        self._proxy = None
        self._cookie = None
        self._ua = None
        self._timeout = 15
        if indexer:
            self._indexerid = indexer.get('id')
            self._domain = indexer.get('domain')
            self._searchurl = self._baseurl % self._domain if self._domain else None
            self._name = indexer.get('name') or ""
            if indexer.get('proxy'):
                self._proxy = settings.PROXY
            self._cookie = indexer.get('cookie')
            self._ua = indexer.get('ua')
            self._timeout = indexer.get('timeout') or 15

    def _token_cache_key(self) -> str:
        """
        基于站点域名与 Cookie 摘要构造隔离的 CSRF Token 缓存键，避免明文 Cookie 进入键名。
        """
        cookie_hash = StringUtils.md5_hash(self._cookie or "")
        return f"tnode_token:{self._domain}:{cookie_hash}"

    def _invalidate_token(self) -> None:
        """
        鉴权或 CSRF 失效时清理当前站点对应的 Token 缓存。
        """
        if not self._domain:
            return
        self._token_cache.delete(self._token_cache_key())

    def __get_token(self, force_refresh: bool = False) -> Optional[str]:
        if not self._domain:
            return None
        cache_key = self._token_cache_key()
        if not force_refresh:
            cached_token = self._token_cache.get(cache_key)
            if cached_token:
                return cached_token
        res = RequestUtils(ua=self._ua,
                           cookies=self._cookie,
                           proxies=self._proxy,
                           timeout=self._timeout).get_res(url=self._domain)
        if res and res.status_code == 200:
            csrf_token = re.search(r'<meta name="x-csrf-token" content="(.+?)">', res.text)
            if csrf_token:
                token = csrf_token.group(1)
                self._token_cache.set(cache_key, token)
                return token
        return None

    async def __async_get_token(self, force_refresh: bool = False) -> Optional[str]:
        if not self._domain:
            return None
        cache_key = self._token_cache_key()
        if not force_refresh:
            cached_token = self._token_cache.get(cache_key)
            if cached_token:
                return cached_token
        res = await AsyncRequestUtils(ua=self._ua,
                                      cookies=self._cookie,
                                      proxies=self._proxy,
                                      timeout=self._timeout).get_res(url=self._domain)
        if res and res.status_code == 200:
            csrf_token = re.search(r'<meta name="x-csrf-token" content="(.+?)">', res.text)
            if csrf_token:
                token = csrf_token.group(1)
                self._token_cache.set(cache_key, token)
                return token
        return None

    def __get_params(self, keyword: str = None, page: Optional[int] = 0) -> dict:
        """
        获取搜索参数
        """
        search_type = "imdbid" if (keyword and re.fullmatch(r"tt\d+", keyword)) else "title"
        return {
            "page": int(page) + 1,
            "size": self._size,
            "type": search_type,
            "keyword": keyword or "",
            "sorter": "id",
            "order": "desc",
            "tags": [],
            "category": [501, 502, 503, 504],
            "medium": [],
            "videoCoding": [],
            "audioCoding": [],
            "resolution": [],
            "group": []
        }

    def __parse_result(self, results: List[dict]) -> List[dict]:
        """
        解析搜索结果
        """
        torrents = []
        if not results:
            return torrents

        for result in results:
            torrent = {
                'title': result.get('title'),
                'description': result.get('subtitle'),
                'enclosure': self._downloadurl % (self._domain, result.get('id')),
                'pubdate': StringUtils.format_timestamp(result.get('upload_time')),
                'size': result.get('size'),
                'seeders': result.get('seeding'),
                'peers': result.get('leeching'),
                'grabs': result.get('complete'),
                'downloadvolumefactor': result.get('downloadRate'),
                'uploadvolumefactor': result.get('uploadRate'),
                'page_url': self._pageurl % (self._domain, result.get('id')),
                'imdbid': result.get('imdb')
            }
            torrents.append(torrent)

        return torrents

    def _do_search_request(self, token: str, params: dict):
        return RequestUtils(
            headers={
                'X-CSRF-TOKEN': token,
                "Content-Type": "application/json; charset=utf-8",
                "User-Agent": f"{self._ua}"
            },
            cookies=self._cookie,
            proxies=self._proxy,
            timeout=self._timeout
        ).post_res(url=self._searchurl, json=params)

    async def _async_do_search_request(self, token: str, params: dict):
        return await AsyncRequestUtils(
            headers={
                'x-csrf-token': token,
                "Content-Type": "application/json; charset=utf-8",
                "User-Agent": f"{self._ua}"
            },
            cookies=self._cookie,
            proxies=self._proxy,
            timeout=self._timeout
        ).post_res(url=self._searchurl, json=params)

    def search(self, keyword: str, page: Optional[int] = 0) -> Tuple[bool, List[dict]]:
        """
        搜索
        """
        # 获取token
        _token = self.__get_token()
        if not _token:
            logger.warn(f"{self._name} 未获取到token，无法搜索")
            return True, []

        # 获取请求参数
        params = self.__get_params(keyword, page)

        # 发送请求，遇到 401/403/419 立即失效旧 Token 并刷新重试一次
        res = self._do_search_request(_token, params)
        if res is not None and res.status_code in self._AUTH_RETRY_STATUSES:
            self._invalidate_token()
            refreshed = self.__get_token(force_refresh=True)
            if refreshed:
                res = self._do_search_request(refreshed, params)

        if res and res.status_code == 200:
            results = res.json().get('data', {}).get("torrents") or []
            return False, self.__parse_result(results)
        elif res is not None:
            if res.status_code in self._AUTH_RETRY_STATUSES:
                self._invalidate_token()
            logger.warn(f"{self._name} 搜索失败，错误码：{res.status_code}")
            return True, []
        else:
            logger.warn(f"{self._name} 搜索失败，无法连接 {self._domain}")
            return True, []

    async def async_search(self, keyword: str, page: Optional[int] = 0) -> Tuple[bool, List[dict]]:
        """
        异步搜索
        """
        # 获取token
        _token = await self.__async_get_token()
        if not _token:
            logger.warn(f"{self._name} 未获取到token，无法搜索")
            return True, []

        # 获取请求参数
        params = self.__get_params(keyword, page)

        # 发送请求，遇到 401/403/419 立即失效旧 Token 并刷新重试一次
        res = await self._async_do_search_request(_token, params)
        if res is not None and res.status_code in self._AUTH_RETRY_STATUSES:
            self._invalidate_token()
            refreshed = await self.__async_get_token(force_refresh=True)
            if refreshed:
                res = await self._async_do_search_request(refreshed, params)

        if res and res.status_code == 200:
            results = res.json().get('data', {}).get("torrents") or []
            return False, self.__parse_result(results)
        elif res is not None:
            if res.status_code in self._AUTH_RETRY_STATUSES:
                self._invalidate_token()
            logger.warn(f"{self._name} 搜索失败，错误码：{res.status_code}")
            return True, []
        else:
            logger.warn(f"{self._name} 搜索失败，无法连接 {self._domain}")
            return True, []

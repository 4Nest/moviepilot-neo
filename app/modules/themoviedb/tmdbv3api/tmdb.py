# -*- coding: utf-8 -*-

import asyncio
import logging
import time
from copy import deepcopy
from datetime import datetime

import requests
import requests.exceptions

from app.core.cache import cached, fresh, async_fresh
from app.core.config import settings
from app.utils.http import RequestUtils, AsyncRequestUtils
from .exceptions import TMDbException

logger = logging.getLogger(__name__)


class _TMDbRateLimited(TMDbException):
    """内部限流信号异常：拦截 HTTP 429 避免写入缓存，并携带响应头供上层有界退避重试。"""

    def __init__(self, message: str, headers=None):
        super().__init__(message)
        self.headers = dict(headers or {})


class TMDb(object):
    """TMDB API 基础请求客户端。"""

    _RESPONSE_SNAPSHOT_MARKER = "__mp_tmdb_response_snapshot__"
    _MAX_RATE_LIMIT_SLEEP = 30
    _MAX_RATE_LIMIT_RETRIES = 3

    def __init__(self, session=None, language=None):
        self._api_key = settings.TMDB_API_KEY
        self._language = language or settings.TMDB_LOCALE or "en-US"
        self._session_id = None
        self._session = session
        self._wait_on_rate_limit = True
        self._proxies = settings.PROXY
        self._domain = settings.TMDB_API_DOMAIN
        self._page = None
        self._total_results = None
        self._total_pages = None

        self._owns_session = session is None
        # 超时必须在创建同步/异步客户端前赋值，确保 _init_session 与 AsyncRequestUtils 均生效。
        self._timeout = 15
        self._init_session(session=session)

        # TMDB 在部分代理和运营商链路下的 HTTP/2 长连接偶发卡死，识别路径优先保证稳定性。
        self._async_req = AsyncRequestUtils(
            ua=settings.NORMAL_USER_AGENT,
            proxies=self.proxies,
            http2=False,
            timeout=self._timeout,
        )

        self._remaining = 40
        self._reset = None

    def _init_session(self, session=None):
        """
        初始化同步请求会话，并透传实例声明的请求超时时间。
        """
        self._session = session or requests.Session()
        self._req = RequestUtils(
            ua=settings.NORMAL_USER_AGENT,
            session=self._session,
            proxies=self.proxies,
            timeout=self._timeout,
        )

    def _reset_owned_session(self):
        """
        重建当前实例自持有的同步请求会话。
        """
        if not self._owns_session:
            return
        if self._session:
            try:
                self._session.close()
            except Exception as err:
                logger.debug(f"关闭TMDB同步会话失败：{err!r}")
        self._init_session()

    @property
    def page(self):
        return self._page

    @property
    def total_results(self):
        return self._total_results

    @property
    def total_pages(self):
        return self._total_pages

    @property
    def api_key(self):
        return self._api_key

    @property
    def domain(self):
        return self._domain

    @property
    def proxies(self):
        return self._proxies

    @proxies.setter
    def proxies(self, proxies):
        self._proxies = proxies

    @api_key.setter
    def api_key(self, api_key):
        self._api_key = str(api_key)

    @domain.setter
    def domain(self, domain):
        self._domain = str(domain)

    @property
    def language(self):
        return self._language

    @language.setter
    def language(self, language):
        self._language = language

    @property
    def has_session(self):
        return True if self._session_id else False

    @property
    def session_id(self):
        if not self._session_id:
            raise TMDbException("Must Authenticate to create a session run Authentication(username, password)")
        return self._session_id

    @session_id.setter
    def session_id(self, session_id):
        self._session_id = session_id

    @property
    def wait_on_rate_limit(self):
        return self._wait_on_rate_limit

    @wait_on_rate_limit.setter
    def wait_on_rate_limit(self, wait_on_rate_limit):
        self._wait_on_rate_limit = bool(wait_on_rate_limit)

    @cached(maxsize=settings.CONF.tmdb, ttl=settings.CONF.meta, skip_none=True)
    def request(self, method, url, data, json, **kwargs):
        req = self._request_once(method, url, data, json)
        if req is None and method == "GET" and self._owns_session:
            logger.debug("TMDB同步请求失败，重建会话后重试一次")
            self._reset_owned_session()
            req = self._request_once(method, url, data, json)
        if req is None:
            raise TMDbException("无法连接TheMovieDb，请检查网络连接！")
        return self._snapshot_response(req)

    def _request_once(self, method, url, data, json):
        """
        执行一次TMDB同步请求，调用方负责决定是否重建会话后重试。
        """
        if method == "GET":
            return self._req.get_res(url, params=data, json=json)
        return self._req.post_res(url, data=data, json=json)

    @cached(maxsize=settings.CONF.tmdb, ttl=settings.CONF.meta, skip_none=True)
    async def async_request(self, method, url, data, json, **kwargs):
        if method == "GET":
            req = await self._async_req.get_res(url, params=data, json=json)
        else:
            req = await self._async_req.post_res(url, data=data, json=json)
        if req is None:
            raise TMDbException("无法连接TheMovieDb，请检查网络连接！")
        return self._snapshot_response(req)

    @classmethod
    def _snapshot_response(cls, response):
        """
        生成可缓存的响应快照，并在入缓存前拦截 429/非2xx 状态码与错误 JSON，避免毒化长期缓存。
        """
        status_code = getattr(response, "status_code", None)
        headers = dict(getattr(response, "headers", {}) or {})
        if status_code == 429:
            raise _TMDbRateLimited(
                "达到请求频率限制，请稍后再试！",
                headers=headers,
            )
        json_data = cls._decode_response_json(response)
        cls._validate_json_response(json_data)
        cls._handle_errors(json_data)
        if status_code is not None and not 200 <= int(status_code) < 300:
            raise TMDbException(f"TheMovieDb 请求失败，HTTP状态码：{status_code}")
        # Redis 不能稳定序列化 requests/httpx 响应对象，缓存里只保留当前流程会用到的数据。
        return {
            cls._RESPONSE_SNAPSHOT_MARKER: True,
            "headers": headers,
            "json": json_data,
        }

    @classmethod
    def _get_response_headers(cls, response):
        if isinstance(response, dict) and response.get(cls._RESPONSE_SNAPSHOT_MARKER):
            return response.get("headers") or {}
        return response.headers

    @classmethod
    def _get_response_json(cls, response):
        if isinstance(response, dict) and response.get(cls._RESPONSE_SNAPSHOT_MARKER):
            # 调用方会补充 media_type 等字段，缓存快照必须隔离这些原地修改。
            return deepcopy(response.get("json"))
        return cls._decode_response_json(response)

    @classmethod
    def _decode_response_json(cls, response):
        """
        解析TMDB响应JSON，并把空响应、代理错误页或错误编码的响应统一转换为TMDB异常。
        """
        try:
            return response.json()
        except (ValueError, UnicodeDecodeError) as err:
            raise TMDbException(cls._build_invalid_json_message(response, err)) from err

    @staticmethod
    def _get_header_value(headers, name):
        """
        从不同响应头对象中按大小写兼容读取指定响应头。
        """
        try:
            value = headers.get(name)
        except AttributeError:
            return None
        if value is not None:
            return value

        lower_name = name.lower()
        try:
            for header_name, header_value in headers.items():
                if str(header_name).lower() == lower_name:
                    return header_value
        except AttributeError:
            return None
        return None

    @classmethod
    def _build_invalid_json_message(cls, response, parse_error: Exception = None):
        """
        生成非JSON响应的诊断信息，避免日志只保留JSONDecodeError文本。
        """
        status_code = getattr(response, "status_code", None)
        headers = getattr(response, "headers", {}) or {}
        content_type = cls._get_header_value(headers, "Content-Type")
        is_encoding_error = isinstance(parse_error, UnicodeDecodeError)

        # 编码错误或压缩字节时响应体是乱码，打印内容只会污染日志。
        content_encoding = cls._get_header_value(headers, "Content-Encoding")
        response_text = ""
        if not is_encoding_error and not content_encoding:
            try:
                response_text = getattr(response, "text", "") or ""
            except Exception as err:  # pragma: no cover - 防御异常响应对象
                response_text = f"<读取响应内容失败：{err!r}>"
            if not isinstance(response_text, str):
                response_text = repr(response_text)
            response_text = response_text.strip()
            if len(response_text) > 200:
                response_text = f"{response_text[:200]}..."

        message_parts = ["TheMovieDb 返回数据不是有效JSON"]
        if status_code is not None:
            message_parts.append(f"HTTP状态码：{status_code}")
        if content_type:
            message_parts.append(f"Content-Type：{content_type}")
        if content_encoding:
            message_parts.append(f"Content-Encoding：{content_encoding}")
        if is_encoding_error or content_encoding:
            message_parts.append("响应内容编码异常，已省略原始内容")
        elif response_text:
            message_parts.append(f"响应内容：{response_text!r}")
        else:
            message_parts.append("响应内容为空")
        return "，".join(message_parts)

    @staticmethod
    def _validate_json_response(json_data):
        """
        校验TMDB响应JSON顶层结构，避免代理错误页等标量值继续按字典解析。
        """
        if isinstance(json_data, (dict, list)):
            return

        payload_preview = repr(json_data)
        if len(payload_preview) > 200:
            payload_preview = f"{payload_preview[:200]}..."
        raise TMDbException(
            "TheMovieDb 返回数据格式异常：期望JSON对象或数组，"
            f"实际为{type(json_data).__name__}，内容：{payload_preview}"
        )

    @staticmethod
    def _get_json_key(json_data, key):
        """
        从TMDB对象响应中读取指定字段，避免异常顶层结构触发AttributeError。
        """
        if not isinstance(json_data, dict):
            raise TMDbException(
                "TheMovieDb 返回数据格式异常："
                f"期望JSON对象包含字段 {key!r}，实际为{type(json_data).__name__}"
            )
        return json_data.get(key)

    def cache_clear(self):
        return self.request.cache_clear()

    def _validate_api_key(self):
        if self.api_key is None or self.api_key == "":
            raise TMDbException("TheMovieDb API Key 未设置！")

    def _build_url(self, action, params=""):
        return "https://%s/3%s?api_key=%s&%s&language=%s" % (
            self.domain,
            action,
            self.api_key,
            params,
            self.language,
        )

    def _handle_headers(self, headers):
        normalized_headers = {
            str(key).lower(): value for key, value in dict(headers or {}).items()
        }

        if "x-ratelimit-remaining" in normalized_headers:
            try:
                self._remaining = int(normalized_headers["x-ratelimit-remaining"])
            except (TypeError, ValueError):
                pass

        if "x-ratelimit-reset" in normalized_headers:
            try:
                self._reset = int(normalized_headers["x-ratelimit-reset"])
            except (TypeError, ValueError):
                pass

    def _handle_rate_limit(self):
        if self._remaining is not None and self._remaining < 1:
            if not self.wait_on_rate_limit:
                raise TMDbException("达到请求频率限制，请稍后再试！")
            if self._reset is None:
                sleep_time = 1
            else:
                current_time = int(time.time())
                sleep_time = max(0, int(self._reset) - current_time)
            sleep_time = min(sleep_time, self._MAX_RATE_LIMIT_SLEEP)
            if sleep_time > 0:
                logger.warning("达到请求频率限制，休眠：%d 秒..." % sleep_time)
            return sleep_time
        return 0

    def _compute_retry_after_sleep(self, headers) -> int:
        """
        针对 HTTP 429 限流响应计算受限休眠秒数（优先读取 Retry-After / X-RateLimit-Reset）。
        """
        if not self.wait_on_rate_limit:
            raise TMDbException("达到请求频率限制，请稍后再试！")
        retry_after = self._get_header_value(headers or {}, "Retry-After")
        if retry_after is not None:
            try:
                return min(max(0, int(float(retry_after))), self._MAX_RATE_LIMIT_SLEEP)
            except (TypeError, ValueError):
                pass
        if self._reset is not None:
            current_time = int(time.time())
            return min(max(0, int(self._reset) - current_time), self._MAX_RATE_LIMIT_SLEEP)
        return 1

    def _process_json_response(self, json_data, is_async=False):
        """
        从TMDB对象响应中记录分页信息；数组响应没有分页字段，直接跳过。
        """
        if not isinstance(json_data, dict):
            return

        if "page" in json_data:
            self._page = json_data["page"]

        if "total_results" in json_data:
            self._total_results = json_data["total_results"]

        if "total_pages" in json_data:
            self._total_pages = json_data["total_pages"]

    @staticmethod
    def _handle_errors(json_data):
        """
        将TMDB标准错误字段转换为统一异常，非对象响应由结构校验提前处理。
        """
        if not isinstance(json_data, dict):
            return

        if "errors" in json_data:
            raise TMDbException(json_data["errors"])

        if "success" in json_data and json_data["success"] is False:
            raise TMDbException(
                json_data.get("status_message") or "TheMovieDb 请求失败"
            )

    def _request_obj(self, action, params="", call_cached=True,
                     method="GET", data=None, json=None, key=None):
        self._validate_api_key()
        url = self._build_url(action, params)

        for attempt in range(self._MAX_RATE_LIMIT_RETRIES + 1):
            use_fresh = not call_cached or method == "POST" or attempt > 0
            try:
                with fresh(use_fresh):
                    req = self.request(
                        method,
                        url,
                        data,
                        json,
                        _ts=datetime.strftime(datetime.now(), '%Y%m%d'),
                    )
            except _TMDbRateLimited as err:
                self._handle_headers(err.headers)
                sleep_time = self._compute_retry_after_sleep(err.headers)
                if attempt >= self._MAX_RATE_LIMIT_RETRIES:
                    raise TMDbException(
                        "达到请求频率限制，重试次数已达上限，请稍后再试！"
                    ) from err
                if sleep_time > 0:
                    logger.warning("达到请求频率限制，将在 %d 秒后重试..." % sleep_time)
                    time.sleep(sleep_time)
                continue

            if req is None:
                return None

            self._handle_headers(self._get_response_headers(req))

            rate_limit_result = self._handle_rate_limit()
            if rate_limit_result > 0:
                if attempt >= self._MAX_RATE_LIMIT_RETRIES:
                    raise TMDbException("达到请求频率限制，重试次数已达上限，请稍后再试！")
                logger.warning("达到请求频率限制，将在 %d 秒后重试..." % rate_limit_result)
                time.sleep(rate_limit_result)
                continue

            json_data = self._get_response_json(req)
            self._validate_json_response(json_data)
            self._process_json_response(json_data, is_async=False)
            self._handle_errors(json_data)

            if key:
                return self._get_json_key(json_data, key)
            return json_data

        raise TMDbException("达到请求频率限制，重试次数已达上限，请稍后再试！")

    async def _async_request_obj(self, action, params="", call_cached=True,
                                 method="GET", data=None, json=None, key=None):
        self._validate_api_key()
        url = self._build_url(action, params)

        for attempt in range(self._MAX_RATE_LIMIT_RETRIES + 1):
            use_fresh = not call_cached or method == "POST" or attempt > 0
            try:
                async with async_fresh(use_fresh):
                    req = await self.async_request(
                        method,
                        url,
                        data,
                        json,
                        _ts=datetime.strftime(datetime.now(), '%Y%m%d'),
                    )
            except _TMDbRateLimited as err:
                self._handle_headers(err.headers)
                sleep_time = self._compute_retry_after_sleep(err.headers)
                if attempt >= self._MAX_RATE_LIMIT_RETRIES:
                    raise TMDbException(
                        "达到请求频率限制，重试次数已达上限，请稍后再试！"
                    ) from err
                if sleep_time > 0:
                    logger.warning("达到请求频率限制，将在 %d 秒后重试..." % sleep_time)
                    await asyncio.sleep(sleep_time)
                continue

            if req is None:
                return None

            self._handle_headers(self._get_response_headers(req))

            rate_limit_result = self._handle_rate_limit()
            if rate_limit_result > 0:
                if attempt >= self._MAX_RATE_LIMIT_RETRIES:
                    raise TMDbException("达到请求频率限制，重试次数已达上限，请稍后再试！")
                logger.warning("达到请求频率限制，将在 %d 秒后重试..." % rate_limit_result)
                await asyncio.sleep(rate_limit_result)
                continue

            json_data = self._get_response_json(req)
            self._validate_json_response(json_data)
            self._process_json_response(json_data, is_async=True)
            self._handle_errors(json_data)

            if key:
                return self._get_json_key(json_data, key)
            return json_data

        raise TMDbException("达到请求频率限制，重试次数已达上限，请稍后再试！")

    def close(self):
        if self._session:
            self._session.close()

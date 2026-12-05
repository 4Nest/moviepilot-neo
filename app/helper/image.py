from hashlib import sha256
import io
from pathlib import Path
from typing import Mapping, Optional, List
from urllib.parse import parse_qsl, urlencode, urljoin, urlsplit, urlunsplit

from PIL import Image

from app.chain.mediaserver import MediaServerChain
from app.chain.tmdb import TmdbChain
from app.core.cache import cached, FileCache, AsyncFileCache
from app.core.config import settings
from app.log import logger
from app.utils.http import RequestUtils, AsyncRequestUtils
from app.utils.ip import IpUtils
from app.utils.security import SecurityUtils
from app.utils.singleton import Singleton
from app.utils.url import UrlUtils

_GITHUB_IMAGE_MIRROR_TIMEOUT = 15
_IMAGE_CACHE_PATH_PREFIX = "proxy_"
_IMAGE_CACHE_HASH_LENGTH = 16
_IMAGE_REDIRECT_STATUS_CODES = frozenset({301, 302, 303, 307, 308})
_IMAGE_MAX_REDIRECTS = 5
_IMAGE_MAX_BYTES = 20 * 1024 * 1024
_IMAGE_CACHE_MAX_TOTAL_BYTES = 512 * 1024 * 1024
_SENSITIVE_IMAGE_HEADERS = frozenset(
    {
        "authorization",
        "proxy-authorization",
        "cookie",
        "x-plex-token",
        "x-emby-token",
        "x-mediabrowser-token",
        "x-ugreen-token",
        "x-ugreen-security-key",
        "x-ugreen-security-code",
        "x-api-key",
    }
)
_SENSITIVE_WALLPAPER_QUERY_KEYS = frozenset(
    {
        "api_key",
        "apikey",
        "x-plex-token",
        "accesstoken",
        "access_token",
        "auth_token",
        "token",
        "ugk",
        "auth",
        "secret",
        "password",
        "passwd",
        "pwd",
        "key",
        "passkey",
    }
)


def sanitize_public_wallpaper_url(url: Optional[str]) -> Optional[str]:
    """
    清洗面向未登录登录页返回的壁纸 URL，严禁透传任何明文凭据。

    剥离 URL 中的 userinfo（username/password）与已知敏感查询参数
    （如 api_key、X-Plex-Token、AccessToken、token、ugk 等），同时拦截非法协议。
    """
    if not isinstance(url, str):
        return None
    raw = url.strip()
    if not raw:
        return None
    try:
        parts = urlsplit(raw)
    except ValueError:
        return None

    # 仅允许 http/https 或站内相对路径
    if parts.scheme:
        if parts.scheme.lower() not in {"http", "https"} or not parts.netloc:
            return None
    elif not parts.path.startswith("/"):
        return None

    netloc = parts.netloc
    if parts.username or parts.password:
        host = parts.hostname or ""
        if ":" in host and not host.startswith("["):
            host = f"[{host}]"
        netloc = f"{host}:{parts.port}" if parts.port is not None else host

    if parts.query:
        filtered_query = [
            (k, v)
            for k, v in parse_qsl(parts.query, keep_blank_values=True)
            if k.lower() not in _SENSITIVE_WALLPAPER_QUERY_KEYS
        ]
        safe_query = urlencode(filtered_query, doseq=True)
    else:
        safe_query = ""

    # 同时剥离可能携带内部资源签名的 fragment
    safe_fragment = "" if "mp_sig=" in (parts.fragment or "") else parts.fragment
    return urlunsplit((parts.scheme, netloc, parts.path, safe_query, safe_fragment))


class WallpaperHelper(metaclass=Singleton):
    """
    壁纸帮助类
    """

    def get_wallpaper(self) -> Optional[str]:
        """
        获取登录页面壁纸（统一脱敏剥离媒体服务器凭据参数）
        """
        raw_url: Optional[str] = ""
        if settings.WALLPAPER == "bing":
            raw_url = self.get_bing_wallpaper()
        elif settings.WALLPAPER == "mediaserver":
            raw_url = self.get_mediaserver_wallpaper()
        elif settings.WALLPAPER == "customize":
            raw_url = self.get_customize_wallpaper()
        elif settings.WALLPAPER == "tmdb":
            raw_url = self.get_tmdb_wallpaper()
        if not raw_url:
            return ""
        return sanitize_public_wallpaper_url(raw_url) or ""

    def get_wallpapers(self, num: int = 10) -> List[str]:
        """
        获取登录页面壁纸列表（统一脱敏剥离媒体服务器凭据参数）
        """
        raw_urls: List[str] = []
        if settings.WALLPAPER == "bing":
            raw_urls = self.get_bing_wallpapers(num)
        elif settings.WALLPAPER == "mediaserver":
            raw_urls = self.get_mediaserver_wallpapers(num)
        elif settings.WALLPAPER == "customize":
            raw_urls = self.get_customize_wallpapers()
        elif settings.WALLPAPER == "tmdb":
            raw_urls = self.get_tmdb_wallpapers(num)
        sanitized: List[str] = []
        for item in raw_urls or []:
            cleaned = sanitize_public_wallpaper_url(item)
            if cleaned:
                sanitized.append(cleaned)
        return sanitized

    @cached(maxsize=1, ttl=3600)
    def get_tmdb_wallpaper(self) -> Optional[str]:
        """
        获取TMDB每日壁纸
        """
        return TmdbChain().get_random_wallpager()

    @cached(maxsize=1, ttl=3600, skip_empty=True)
    def get_tmdb_wallpapers(self, num: int = 10) -> List[str]:
        """
        获取7天的TMDB每日壁纸
        """
        return TmdbChain().get_trending_wallpapers(num)

    @cached(maxsize=1, ttl=3600)
    def get_bing_wallpaper(self) -> Optional[str]:
        """
        获取Bing每日壁纸
        """
        url = "https://cn.bing.com/HPImageArchive.aspx?format=js&idx=0&n=1"
        resp = RequestUtils(timeout=5).get_res(url)
        if resp and resp.status_code == 200:
            try:
                result = resp.json()
                if isinstance(result, dict):
                    for image in result.get('images') or []:
                        return f"https://cn.bing.com{image.get('url')}" if 'url' in image else ''
            except Exception as err:
                print(str(err))
        return None

    @cached(maxsize=1, ttl=3600, skip_empty=True)
    def get_bing_wallpapers(self, num: int = 7) -> List[str]:
        """
        获取7天的Bing每日壁纸
        """
        url = f"https://cn.bing.com/HPImageArchive.aspx?format=js&idx=0&n={num}"
        resp = RequestUtils(timeout=5).get_res(url)
        if resp and resp.status_code == 200:
            try:
                result = resp.json()
                if isinstance(result, dict):
                    return [f"https://cn.bing.com{image.get('url')}" for image in result.get('images') or []]
            except Exception as err:
                print(str(err))
        return []

    @cached(maxsize=1, ttl=3600)
    def get_mediaserver_wallpaper(self) -> Optional[str]:
        """
        获取媒体服务器壁纸
        """
        return MediaServerChain().get_latest_wallpaper()

    @cached(maxsize=1, ttl=3600, skip_empty=True)
    def get_mediaserver_wallpapers(self, num: int = 10) -> List[str]:
        """
        获取媒体服务器壁纸列表
        """
        return MediaServerChain().get_latest_wallpapers(count=num)

    @cached(maxsize=1, ttl=3600)
    def get_customize_wallpaper(self) -> Optional[str]:
        """
        获取自定义壁纸api壁纸
        """
        wallpaper_list = self.get_customize_wallpapers()
        if wallpaper_list:
            return wallpaper_list[0]
        return None

    @cached(maxsize=1, ttl=3600, skip_empty=True)
    def get_customize_wallpapers(self) -> List[str]:
        """
        获取自定义壁纸api壁纸
        """

        def find_files_with_suffixes(obj, suffixes: List[str]) -> List[str]:
            """
            递归查找对象中所有包含特定后缀的文件，返回匹配的字符串列表
            支持输入：字典、列表、字符串
            """
            _result = []

            # 处理字符串
            if isinstance(obj, str):
                if obj.endswith(tuple(suffixes)):
                    _result.append(obj)

            # 处理字典
            elif isinstance(obj, dict):
                for value in obj.values():
                    _result.extend(find_files_with_suffixes(value, suffixes))

            # 处理列表
            elif isinstance(obj, list):
                for item in obj:
                    _result.extend(find_files_with_suffixes(item, suffixes))

            return _result

        # 判断是否存在自定义壁纸api
        if settings.CUSTOMIZE_WALLPAPER_API_URL:
            wallpaper_list = []
            resp = RequestUtils(timeout=15).get_res(settings.CUSTOMIZE_WALLPAPER_API_URL)
            if resp and resp.status_code == 200:
                # 如果返回的是图片格式
                content_type = resp.headers.get('Content-Type')
                if content_type and content_type.lower().startswith('image/'):
                    wallpaper_list.append(settings.CUSTOMIZE_WALLPAPER_API_URL)
                else:
                    try:
                        result = resp.json()
                        if isinstance(result, list) or isinstance(result, dict) or isinstance(result, str):
                            wallpaper_list = find_files_with_suffixes(result, settings.SECURITY_IMAGE_SUFFIXES)
                    except Exception as err:
                        print(str(err))
            return wallpaper_list
        else:
            return []


class ImageHelper(metaclass=Singleton):
    """
    外部图片抓取、内容校验与本地文件缓存辅助类。
    """

    def __init__(self):
        _base_path = settings.CACHE_PATH
        _ttl = settings.GLOBAL_IMAGE_CACHE_DAYS * 24 * 3600
        self.file_cache = FileCache(base=_base_path, ttl=_ttl)
        self.async_file_cache = AsyncFileCache(base=_base_path, ttl=_ttl)

    @staticmethod
    def _prepare_cache_path(url: str) -> str:
        """
        根据完整图片 URL 的 SHA-256 短哈希生成缓存路径，并保留原路径后缀（默认 .jpg）。

        域名、端口与查询参数全部参与缓存键计算，避免跨站或不同 query 串图，
        同时兼容根路径等无文件名 URL 不再抛出 ValueError。
        """
        cache_path = Path(SecurityUtils.sanitize_url_path(url))
        hash_value = sha256(url.encode("utf-8")).hexdigest()[:_IMAGE_CACHE_HASH_LENGTH]
        return f"{_IMAGE_CACHE_PATH_PREFIX}{hash_value}{cache_path.suffix or '.jpg'}"

    @staticmethod
    def _build_github_mirror_url(
        url: str,
        cookies: Optional[str | dict],
        headers: Optional[Mapping[str, str]] = None,
    ) -> Optional[str]:
        """
        为公开的 GitHub 静态图片资源构造 GITHUB_PROXY 镜像地址；携带 Cookie 或自定义鉴权头时严禁走镜像站。
        """
        prefix = str(getattr(settings, "GITHUB_PROXY", "") or "").strip()
        if not prefix or cookies or headers:
            return None
        try:
            parts = urlsplit(url)
            static_host = parts.hostname in {
                "raw.githubusercontent.com",
                "avatars.githubusercontent.com",
                "user-images.githubusercontent.com",
            }
            blob_image = parts.hostname == "github.com" and "/blob/" in parts.path and (
                ("raw", "true") in parse_qsl(parts.query)
            )
            if (
                parts.scheme != "https"
                or parts.port not in (None, 443)
                or parts.username
                or parts.password
                or not (static_host or blob_image)
                or any(key.lower() != "raw" for key, _ in parse_qsl(parts.query))
            ):
                return None
        except ValueError:
            return None
        return f"{UrlUtils.standardize_base_url(prefix)}{url}"

    @staticmethod
    def _mirror_request_params(params: dict) -> dict:
        """
        生成镜像站请求参数，不透传原始代理、Cookie、自定义鉴权头与 Referer。
        """
        cleaned = {
            **params,
            "proxies": None,
            "cookies": None,
            "referer": None,
            "timeout": _GITHUB_IMAGE_MIRROR_TIMEOUT,
        }
        cleaned.pop("headers", None)
        return cleaned

    @staticmethod
    def get_image_mime_type(content: bytes, verify: bool = True) -> Optional[str]:
        """
        根据图片内容返回 Pillow 识别的图片 MIME 类型。

        外部响应在写入缓存前需要完整校验；已校验的缓存只需读取格式头。
        非图片或可脚本化的 MIME 类型不作为图片代理响应。
        """
        if not content:
            return None
        try:
            with Image.open(io.BytesIO(content)) as image:
                image_format = (image.format or "").upper()
                if verify:
                    image.verify()
            mime_type = Image.MIME.get(image_format)
            if (
                not mime_type
                or not mime_type.startswith("image/")
                or mime_type == "image/svg+xml"
            ):
                return None
            return mime_type
        except Exception as err:
            logger.warning(f"Invalid image format: {err}")
            return None

    @staticmethod
    def _strip_sensitive_headers(headers: Optional[Mapping[str, str]]) -> Optional[dict[str, str]]:
        """剥离跨源重定向中禁止透传的认证与凭据请求头。"""
        if not headers or not isinstance(headers, Mapping):
            return None
        sanitized: dict[str, str] = {}
        for key, value in headers.items():
            if key is None or value is None:
                continue
            key_str = str(key)
            lowered = key_str.strip().lower()
            if lowered in _SENSITIVE_IMAGE_HEADERS or lowered.startswith("x-ugreen-"):
                continue
            sanitized[key_str] = str(value)
        return sanitized or None

    @staticmethod
    def _resolve_mediaserver_image_headers(url: str) -> Optional[dict[str, str]]:
        """
        尝试为同源媒体服务器图片解析服务端鉴权请求头（如 Plex X-Plex-Token、绿联 X-Ugreen-Token），
        用于代理与通知拉图链路；非同源或无配置时返回 None。
        """
        try:
            headers = MediaServerChain().get_image_headers(image_url=url)
            if isinstance(headers, Mapping) and headers:
                return {
                    str(k): str(v)
                    for k, v in headers.items()
                    if k is not None and v is not None
                }
        except Exception as err:
            logger.debug(f"解析媒体服务器同源图片请求头失败：{err}")
        return None

    @staticmethod
    def _get_request_params(
        url: str,
        proxy: Optional[bool],
        cookies: Optional[str | dict],
        headers: Optional[Mapping[str, str]] = None,
    ) -> dict:
        """获取请求参数；存在自定义鉴权头时与默认图片请求头合并，防止覆盖 UA/Accept/Referer。"""
        referer = "https://movie.douban.com/" if "doubanio.com" in url else None
        if proxy is None:
            proxies = settings.PROXY if not (referer or IpUtils.is_internal(url)) else None
        else:
            proxies = settings.PROXY if proxy else None
        accept_type = "image/avif,image/webp,image/apng,*/*"
        params: dict = {
            "ua": settings.NORMAL_USER_AGENT,
            "proxies": proxies,
            "referer": referer,
            "cookies": cookies,
            "accept_type": accept_type,
        }
        if headers and isinstance(headers, Mapping):
            merged_headers: dict[str, str] = {
                "User-Agent": settings.NORMAL_USER_AGENT,
                "Accept": accept_type,
            }
            if referer:
                merged_headers["referer"] = referer
            for key, value in headers.items():
                if key is not None and value is not None:
                    merged_headers[str(key)] = str(value)
            params["headers"] = merged_headers
        return params

    @staticmethod
    def _extract_redirect_location(response: object) -> Optional[str]:
        """从 HTTP 响应头提取 Location 字段。"""
        headers = getattr(response, "headers", None)
        if headers is None or not hasattr(headers, "get"):
            return None
        location = headers.get("location") or headers.get("Location")
        return location if isinstance(location, str) and location.strip() else None

    @staticmethod
    def _is_same_origin(url_a: str, url_b: str) -> bool:
        """判断两个 URL 是否同协议、同主机且同端口（忽略 http:80 / https:443 默认端口差异）。"""
        return SecurityUtils.is_same_origin(url_a, url_b)

    @staticmethod
    def _enforce_image_cache_quota(base_path: Path, max_bytes: int = _IMAGE_CACHE_MAX_TOTAL_BYTES) -> None:
        """
        限制磁盘图片缓存目录总体积，超出上限时按最旧修改时间淘汰文件，防止写满磁盘 DoS。
        """
        images_dir = base_path / "images"
        if max_bytes <= 0 or not images_dir.exists() or not images_dir.is_dir():
            return
        try:
            entries: list[tuple[float, int, Path]] = []
            total_size = 0
            for item in images_dir.rglob("*"):
                try:
                    if not item.is_file():
                        continue
                    stat_res = item.stat()
                except OSError:
                    continue
                total_size += stat_res.st_size
                entries.append((stat_res.st_mtime, stat_res.st_size, item))
            if total_size <= max_bytes:
                return
            entries.sort(key=lambda entry: entry[0])
            for _, size, candidate in entries:
                if total_size <= max_bytes:
                    break
                try:
                    candidate.unlink()
                    total_size = max(0, total_size - size)
                except OSError:
                    continue
        except OSError:
            return

    def _validate_fetched_response(
        self,
        url: str,
        response,
        *,
        warn_on_failure: bool = True,
    ) -> Optional[tuple[bytes, str]]:
        """
        统一校验远端图片响应状态码、最大响应体字节数与图片格式。
        """
        if response is None or response.status_code != 200:
            if warn_on_failure:
                logger.warn(f"Failed to fetch image from URL: {url}")
            return None
        content = response.content
        if not isinstance(content, (bytes, bytearray)) or len(content) > _IMAGE_MAX_BYTES:
            if warn_on_failure:
                logger.warn(f"Image response exceeds max allowed bytes ({_IMAGE_MAX_BYTES}): {url}")
            return None
        mime_type = self.get_image_mime_type(bytes(content))
        if not mime_type:
            return None
        return bytes(content), mime_type

    def _fetch_sync_with_safe_redirects(
        self,
        url: str,
        params: dict,
        *,
        allowed_domains: Optional[set[str]] = None,
    ):
        """
        禁用自动重定向并逐跳校验目标 URL 安全性的同步图片请求。
        """
        domains = allowed_domains if allowed_domains is not None else set(settings.SECURITY_IMAGE_DOMAINS)
        current_url = url
        current_params = dict(params)
        for _ in range(_IMAGE_MAX_REDIRECTS + 1):
            response = RequestUtils(**current_params).get_res(
                url=current_url,
                allow_redirects=False,
            )
            if response is None or response.status_code not in _IMAGE_REDIRECT_STATUS_CODES:
                return response
            location = self._extract_redirect_location(response)
            if not location:
                return None
            next_url = urljoin(current_url, location)
            is_safe = SecurityUtils.is_safe_url(
                next_url,
                domains,
                block_private=True,
                allowed_private_ranges=settings.IMAGE_PROXY_ALLOWED_PRIVATE_RANGES,
            )
            if not is_safe:
                logger.warning(f"拦截不安全的图片重定向目标: {current_url} -> {next_url}")
                return None
            if not self._is_same_origin(current_url, next_url):
                current_params["cookies"] = None
                if current_params.get("headers"):
                    cleaned_headers = self._strip_sensitive_headers(current_params["headers"])
                    if cleaned_headers:
                        current_params["headers"] = cleaned_headers
                    else:
                        current_params.pop("headers", None)
            current_url = next_url
        logger.warning(f"图片请求重定向次数超过上限: {url}")
        return None

    async def _fetch_async_with_safe_redirects(
        self,
        url: str,
        params: dict,
        *,
        allowed_domains: Optional[set[str]] = None,
    ):
        """
        禁用自动重定向并逐跳通过 is_safe_image_url_async 校验的异步图片请求。
        """
        domains = allowed_domains if allowed_domains is not None else set(settings.SECURITY_IMAGE_DOMAINS)
        current_url = url
        current_params = {**params, "follow_redirects": False}
        for _ in range(_IMAGE_MAX_REDIRECTS + 1):
            response = await AsyncRequestUtils(**current_params).get_res(
                url=current_url,
                allow_redirects=False,
            )
            if response is None or response.status_code not in _IMAGE_REDIRECT_STATUS_CODES:
                return response
            location = self._extract_redirect_location(response)
            if hasattr(response, "aclose"):
                try:
                    await response.aclose()
                except Exception:
                    pass
            if not location:
                return None
            next_url = urljoin(current_url, location)
            is_safe = await SecurityUtils.is_safe_image_url_async(
                next_url,
                domains,
                allowed_private_ranges=settings.IMAGE_PROXY_ALLOWED_PRIVATE_RANGES,
            )
            if not is_safe:
                logger.warning(f"拦截不安全的图片重定向目标: {current_url} -> {next_url}")
                return None
            if not self._is_same_origin(current_url, next_url):
                current_params["cookies"] = None
                if current_params.get("headers"):
                    cleaned_headers = self._strip_sensitive_headers(current_params["headers"])
                    if cleaned_headers:
                        current_params["headers"] = cleaned_headers
                    else:
                        current_params.pop("headers", None)
            current_url = next_url
        logger.warning(f"图片请求重定向次数超过上限: {url}")
        return None

    def fetch_image(
        self,
        url: str,
        proxy: Optional[bool] = None,
        use_cache: bool = True,
        cookies: Optional[str | dict] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Optional[bytes]:
        """
        获取图片（同步版本）
        """
        result = self.fetch_image_with_mime_type(
            url=url,
            proxy=proxy,
            use_cache=use_cache,
            cookies=cookies,
            headers=headers,
        )
        return result[0] if result else None

    def fetch_image_with_mime_type(
        self,
        url: str,
        proxy: Optional[bool] = None,
        use_cache: bool = True,
        cookies: Optional[str | dict] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Optional[tuple[bytes, str]]:
        """
        同步获取图片及其内容识别 MIME 类型。

        网络响应在写入缓存前完整验证一次；缓存命中仅重新识别格式头。
        仅在 use_cache=True 时执行磁盘缓存写入，防止随机 query 写满磁盘。
        """
        if not url:
            return None

        cache_path = self._prepare_cache_path(url)

        # 检查缓存
        if use_cache:
            content = self.file_cache.get(cache_path, region="images")
            if content:
                mime_type = self.get_image_mime_type(content, verify=False)
                if mime_type:
                    return content, mime_type

        effective_headers = (
            headers if headers is not None else self._resolve_mediaserver_image_headers(url)
        )
        # 请求远程图片（GitHub 静态资源优先走 GITHUB_PROXY，失败回退直连/原配置出口）
        params = self._get_request_params(url, proxy, cookies, headers=effective_headers)
        validated = None
        mirror_url = self._build_github_mirror_url(url, cookies, headers=effective_headers)
        if mirror_url:
            try:
                mirror_resp = self._fetch_sync_with_safe_redirects(
                    mirror_url,
                    self._mirror_request_params(params),
                )
                validated = self._validate_fetched_response(url, mirror_resp, warn_on_failure=False)
            except Exception as err:
                logger.debug(f"GitHub 图片镜像请求失败：{err}")

        if validated is None:
            response = self._fetch_sync_with_safe_redirects(url, params)
            validated = self._validate_fetched_response(url, response, warn_on_failure=True)
        if validated is None:
            return None

        content, mime_type = validated
        # 仅在显式开启缓存时落盘并执行容量配额控制
        if use_cache:
            self.file_cache.set(cache_path, content, region="images")
            self._enforce_image_cache_quota(settings.CACHE_PATH)
        return content, mime_type

    async def async_fetch_image(
        self,
        url: str,
        proxy: Optional[bool] = None,
        use_cache: bool = True,
        cookies: Optional[str | dict] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Optional[bytes]:
        """
        获取图片（异步版本）
        """
        result = await self.async_fetch_image_with_mime_type(
            url=url,
            proxy=proxy,
            use_cache=use_cache,
            cookies=cookies,
            headers=headers,
        )
        return result[0] if result else None

    async def async_fetch_image_with_mime_type(
        self,
        url: str,
        proxy: Optional[bool] = None,
        use_cache: bool = True,
        cookies: Optional[str | dict] = None,
        headers: Optional[Mapping[str, str]] = None,
    ) -> Optional[tuple[bytes, str]]:
        """
        异步获取图片及其内容识别 MIME 类型。

        网络响应在写入缓存前完整验证一次；缓存命中仅重新识别格式头。
        仅在 use_cache=True 时执行磁盘缓存写入，防止随机 query 写满磁盘。
        """
        if not url:
            return None

        cache_path = self._prepare_cache_path(url)

        # 检查缓存
        if use_cache:
            content = await self.async_file_cache.get(cache_path, region="images")
            if content:
                mime_type = self.get_image_mime_type(content, verify=False)
                if mime_type:
                    return content, mime_type

        effective_headers = (
            headers if headers is not None else self._resolve_mediaserver_image_headers(url)
        )
        # 请求远程图片（GitHub 静态资源优先走 GITHUB_PROXY，失败回退直连/原配置出口）
        params = self._get_request_params(url, proxy, cookies, headers=effective_headers)
        validated = None
        mirror_url = self._build_github_mirror_url(url, cookies, headers=effective_headers)
        if mirror_url:
            try:
                mirror_resp = await self._fetch_async_with_safe_redirects(
                    mirror_url,
                    self._mirror_request_params(params),
                )
                validated = self._validate_fetched_response(url, mirror_resp, warn_on_failure=False)
            except Exception as err:
                logger.debug(f"GitHub 图片镜像请求失败：{err}")

        if validated is None:
            response = await self._fetch_async_with_safe_redirects(url, params)
            validated = self._validate_fetched_response(url, response, warn_on_failure=True)
        if validated is None:
            return None

        content, mime_type = validated
        # 仅在显式开启缓存时落盘并执行容量配额控制
        if use_cache:
            await self.async_file_cache.set(cache_path, content, region="images")
            self._enforce_image_cache_quota(settings.CACHE_PATH)
        return content, mime_type

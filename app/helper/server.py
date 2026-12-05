import json
import math
import platform
import re
import threading
import time
from collections import OrderedDict
from pathlib import Path
from threading import Thread
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import parse_qs, quote, urlparse, urlsplit, urlunsplit

from app.core.cache import cached
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.db.subscribe_oper import SubscribeOper
from app.db.systemconfig_oper import SystemConfigOper
from app.db.workflow_oper import WorkflowOper
from app.log import logger
from app.schemas.types import MediaType, SystemConfigKey, media_type_from_agent, media_type_to_agent
from app.utils.http import AsyncRequestUtils, RequestUtils
from app.utils.media import resolve_media_identity
from app.utils.system import SystemUtils
from version import APP_VERSION, FRONTEND_VERSION


class MoviePilotServerHelper:
    """
    MoviePilot 服务端请求辅助工具。
    """

    USER_UID_HEADER = "X-MoviePilot-User-Uid"
    _USAGE_REPORT_PATH = "/usage/report"
    _USAGE_STATISTIC_PATH = "/usage/statistic"
    _PLUGIN_INSTALL_PATH = "/plugin/install"
    _PLUGIN_RATING_PATH = "/plugin/rating"
    _PLUGIN_STATISTIC_PATH = "/plugin/statistic"
    _SUBSCRIBE_ADD_PATH = "/subscribe/add"
    _SUBSCRIBE_DONE_PATH = "/subscribe/done"
    _SUBSCRIBE_REPORT_PATH = "/subscribe/report"
    _SUBSCRIBE_STATISTIC_PATH = "/subscribe/statistic"
    _SUBSCRIBE_SHARE_PATH = "/subscribe/share"
    _SUBSCRIBE_SHARES_PATH = "/subscribe/shares"
    _SUBSCRIBE_SHARE_STATISTICS_PATH = "/subscribe/share/statistics"
    _SUBSCRIBE_FORK_PATH = "/subscribe/fork"
    _SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE = 100
    _SUBSCRIBE_SHARE_CATALOG_MAX_PAGES = 20
    _SUBSCRIBE_SHARE_SEARCH_FIELDS = (
        "share_title",
        "name",
        "share_comment",
        "share_user",
        "description",
    )
    _WORKFLOW_SHARE_PATH = "/workflow/share"
    _WORKFLOW_SHARES_PATH = "/workflow/shares"
    _WORKFLOW_FORK_PATH = "/workflow/fork"
    _RECOGNIZE_SHARE_PATH = "/recognize/share"
    _USER_PERMISSIONS_PATH = "/user/permissions"
    _LOCAL_REPO_PREFIX = "local://"
    # 共享识别上报进程内 LRU 去重缓存上限与 24 小时有效期（秒）。
    _RECOGNIZE_REPORT_CACHE_MAXSIZE = 4096
    _RECOGNIZE_REPORT_CACHE_TTL = 86400.0
    # 中心端返回 429/503 时的退避冷却默认值与上下限（秒）。
    _RECOGNIZE_REPORT_DEFAULT_BACKOFF = 300.0
    _RECOGNIZE_REPORT_MIN_BACKOFF = 60.0
    _RECOGNIZE_REPORT_MAX_BACKOFF = 600.0
    _RECOGNIZE_BACKOFF_STATUSES = frozenset({429, 503})
    # 整个进程共享的去重缓存（键为不含标题的媒体身份指纹，值为 monotonic 过期时间戳）与退避截止时刻；
    # 同步/异步入口均受同一互斥锁保护，测试需调用 clear_recognize_share_state() 隔离。
    _recognize_report_lock = threading.Lock()
    _recognize_report_cache: OrderedDict[Tuple[Any, ...], float] = OrderedDict()
    _recognize_report_backoff_until: float = 0.0
    _SUBSCRIBE_SHARE_FIELDS = (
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
        "include",
        "exclude",
        "quality",
        "resolution",
        "effect",
        "total_episode",
        "start_episode",
        "custom_words",
        "media_category",
        "filter_groups",
        "episode_group",
    )
    _user_uid: Optional[str] = None
    _github_user: Optional[str] = None


    @staticmethod
    def normalize_relay_url(server: str) -> str:
        """
        校验中转地址并统一持久凭据的作用域，不允许凭据、查询参数或片段。

        :param server: 管理员配置的 HTTPS 服务根地址，回环调试允许 HTTP
        :return: 规范化且去除尾部斜线的地址
        :raises ValueError: 地址不能安全接收实例凭据
        """
        target = urlsplit(server)
        local = target.hostname in {"localhost", "127.0.0.1", "::1"}
        if (
            (target.scheme != "https" and not (local and target.scheme == "http"))
            or not target.hostname
            or target.username
            or target.password
            or target.query
            or target.fragment
        ):
            raise ValueError("中转地址必须使用 HTTPS，本机回环调试除外")
        return urlunsplit((target.scheme, target.netloc.lower(), target.path.rstrip("/"), "", ""))

    @staticmethod
    def relay_push(server: str, key: str, method: str, path: str, data: dict[str, Any]) -> dict[str, Any]:
        """
        向显式配置的私有 Server 转发通知，发送密钥只放请求头且不跟随重定向。

        :param server: 管理员配置的 HTTPS 中转地址；本机联调允许回环 HTTP
        :param key: 该实例专用的中转发送密钥
        :param method: 内部限定的请求方法
        :param path: 内部限定的 push 接口路径
        :param data: 已绑定当前用户的注册或消息数据
        :return: Server 返回的对象；失败抛出不含凭据或原始响应的 ValueError
        """
        server = MoviePilotServerHelper.normalize_relay_url(server)
        allowed = {
            ("GET", "devices"),
            ("POST", "devices"),
            ("DELETE", "devices"),
            ("POST", "pairings"),
            ("POST", "messages"),
            ("POST", "instances"),
            ("PUT", "instances/credentials"),
            ("DELETE", "instances"),
        }
        if (method, path) not in allowed:
            raise ValueError("不支持的通知接口")
        if len(key) < 32:
            raise ValueError("请配置至少 32 位的中转发送密钥")
        response = RequestUtils(timeout=20, headers={"Authorization": f"Bearer {key}"}).request(
            method,
            f"{server.rstrip('/')}/push/{path}",
            allow_redirects=False,
            verify=True,
            params=data if method == "GET" else None,
            json=data if method != "GET" else None,
        )
        if response is None or response.status_code != 200:
            code = response.status_code if response is not None else 0
            if code == 403 and path == "instances":
                raise ValueError("消息中心尚未开放自动接入，请联系中心运营者")
            if code == 401:
                raise ValueError("通知接入凭据无效或已停用，请联系中心运营者")
            if code == 429:
                raise ValueError("消息中心请求过于频繁，请稍后重试")
            raise ValueError(f"私有通知服务请求失败（{code}）")
        try:
            payload = response.json()
        except ValueError as error:
            raise ValueError("私有通知服务响应无效") from error
        if not isinstance(payload, dict):
            raise ValueError("私有通知服务响应无效")
        return payload
    @classmethod
    def get_user_uid(cls) -> Optional[str]:
        """
        获取当前安装实例用于服务端统计识别的稳定用户 ID。
        """
        if cls._user_uid is None:
            cls._user_uid = SystemUtils.generate_user_unique_id()
        return cls._user_uid

    @staticmethod
    def is_server_url(url: str) -> bool:
        """
        判断请求地址是否指向配置中的 MoviePilot 服务端。
        """
        server_host = (settings.MP_SERVER_HOST or "").strip().rstrip("/")
        if not server_host or not url:
            return False

        try:
            target = urlparse(str(url).strip())
            server = urlparse(server_host)
        except Exception:
            return False

        return bool(
            target.scheme
            and target.netloc
            and server.scheme
            and server.netloc
            and target.scheme == server.scheme
            and target.netloc == server.netloc
        )

    @classmethod
    def build_headers(
            cls,
            url: str,
            headers: Optional[dict] = None,
            content_type: Optional[str] = None,
    ) -> dict:
        """
        构建访问 MoviePilot 服务端需要的请求头。
        """
        request_headers = {
            key: value
            for key, value in (headers or {}).items()
            if value is not None
        }
        if content_type and not cls._has_header(request_headers, "Content-Type"):
            request_headers["Content-Type"] = content_type
        if not cls.is_server_url(url) or cls._has_header(request_headers, cls.USER_UID_HEADER):
            return request_headers

        user_uid = cls.get_user_uid()
        if user_uid:
            request_headers[cls.USER_UID_HEADER] = user_uid
        request_headers["User-Agent"] = settings.USER_AGENT
        return request_headers

    @classmethod
    def get_user_uuid(cls) -> str:
        """
        获取当前用户 UUID。
        """
        user_uid = cls.get_user_uid()
        if user_uid:
            logger.info(f"当前用户UUID: {user_uid}")
        return user_uid or ""

    @classmethod
    def get_github_user(cls) -> str:
        """
        获取当前 GitHub 用户名。
        """
        if cls._github_user is None and settings.GITHUB_HEADERS:
            res = RequestUtils(
                headers=settings.GITHUB_HEADERS,
                proxies=settings.PROXY,
                timeout=15,
            ).get_res("https://api.github.com/user")
            if res:
                cls._github_user = res.json().get("login")
                logger.info(f"当前Github用户: {cls._github_user}")
        return cls._github_user or ""

    @classmethod
    async def async_get_github_user(cls) -> str:
        """
        异步获取当前 GitHub 用户名。
        """
        if cls._github_user is None and settings.GITHUB_HEADERS:
            res = await AsyncRequestUtils(
                headers=settings.GITHUB_HEADERS,
                proxies=settings.PROXY,
                timeout=15,
            ).get_res("https://api.github.com/user")
            if res:
                cls._github_user = res.json().get("login")
                logger.info(f"当前Github用户: {cls._github_user}")
        return cls._github_user or ""

    @classmethod
    def user_permissions(cls, github_user: str):
        """
        查询服务端用户权限。
        """
        return cls._get(
            cls._server_url(cls._USER_PERMISSIONS_PATH),
            params={"github_user": github_user},
            include_user_uid=False,
            timeout=5,
        )

    @classmethod
    async def async_user_permissions(cls, github_user: str):
        """
        异步查询服务端用户权限。
        """
        return await cls._async_get(
            cls._server_url(cls._USER_PERMISSIONS_PATH),
            params={"github_user": github_user},
            include_user_uid=False,
            timeout=5,
        )

    @classmethod
    @cached(
        region="server_user_permissions",
        maxsize=8,
        ttl=60,
        skip_empty=False,
        shared_key="user_permissions",
    )
    def _get_cached_user_permissions(cls, github_user: str) -> Optional[Dict[str, Any]]:
        """
        带进程内短缓存拉取服务端用户权限，请求异常或非 200 时返回 None 以避免缓存瞬态故障。
        """
        try:
            res = cls.user_permissions(github_user)
            if res is not None and res.status_code == 200:
                payload = res.json()
                if isinstance(payload, dict):
                    return payload
        except Exception as err:
            logger.debug(f"获取服务端用户权限失败：{str(err)}")
        return None

    @classmethod
    @cached(
        region="server_user_permissions",
        maxsize=8,
        ttl=60,
        skip_empty=False,
        shared_key="user_permissions",
    )
    async def _async_get_cached_user_permissions(
            cls,
            github_user: str,
    ) -> Optional[Dict[str, Any]]:
        """
        异步带进程内短缓存拉取服务端用户权限，请求异常或非 200 时返回 None 以避免缓存瞬态故障。
        """
        try:
            res = await cls.async_user_permissions(github_user)
            if res is not None and res.status_code == 200:
                payload = res.json()
                if isinstance(payload, dict):
                    return payload
        except Exception as err:
            logger.debug(f"异步获取服务端用户权限失败：{str(err)}")
        return None

    @classmethod
    def clear_user_permissions_cache(cls) -> None:
        """
        清理进程内中心端用户权限缓存。
        """
        # 同步与异步权限查询共用 server_user_permissions 区域，调用同步清理避免产生未等待协程。
        cls._get_cached_user_permissions.cache_clear()

    @classmethod
    def get_user_permissions(cls) -> Dict[str, Any]:
        """
        获取当前用户在服务端配置中的权限。
        """
        github_user = cls.get_github_user()
        if not github_user:
            return {}
        return cls._get_cached_user_permissions(github_user) or {}

    @classmethod
    async def async_get_user_permissions(cls) -> Dict[str, Any]:
        """
        异步获取当前用户在服务端配置中的权限。
        """
        github_user = await cls.async_get_github_user()
        if not github_user:
            return {}
        return await cls._async_get_cached_user_permissions(github_user) or {}

    @classmethod
    def can_manage_subscribe_share(cls) -> bool:
        """
        判断当前用户是否具备订阅分享管理权限。
        """
        permissions = cls.get_user_permissions()
        return bool(
            permissions.get("is_admin")
            or permissions.get("subscribe_share_manage")
        )

    @classmethod
    async def async_can_manage_subscribe_share(cls) -> bool:
        """
        异步判断当前用户是否具备订阅分享管理权限。
        """
        permissions = await cls.async_get_user_permissions()
        return bool(
            permissions.get("is_admin")
            or permissions.get("subscribe_share_manage")
        )

    @classmethod
    def can_manage_workflow_share(cls) -> bool:
        """
        判断当前用户是否具备工作流分享管理权限。
        """
        permissions = cls.get_user_permissions()
        return bool(
            permissions.get("is_admin")
            or permissions.get("workflow_share_manage")
        )

    @classmethod
    async def async_can_manage_workflow_share(cls) -> bool:
        """
        异步判断当前用户是否具备工作流分享管理权限。
        """
        permissions = await cls.async_get_user_permissions()
        return bool(
            permissions.get("is_admin")
            or permissions.get("workflow_share_manage")
        )

    @classmethod
    def is_admin_user(cls) -> bool:
        """
        判断当前用户是否为共享管理用户。
        """
        permissions = cls.get_user_permissions()
        return bool(
            permissions.get("is_admin")
            or permissions.get("subscribe_share_manage")
            or permissions.get("workflow_share_manage")
        )

    @classmethod
    async def async_is_admin_user(cls) -> bool:
        """
        异步判断当前用户是否为共享管理用户。
        """
        permissions = await cls.async_get_user_permissions()
        return bool(
            permissions.get("is_admin")
            or permissions.get("subscribe_share_manage")
            or permissions.get("workflow_share_manage")
        )

    @staticmethod
    def get_frontend_version() -> str:
        """
        获取当前前端版本。
        """
        if SystemUtils.is_frozen() and SystemUtils.is_windows():
            version_file = settings.CONFIG_PATH.parent / "nginx" / "html" / "version.txt"
        else:
            version_file = Path(settings.FRONTEND_PATH) / "version.txt"
        if version_file.exists():
            try:
                with open(version_file, "r", encoding="utf-8", errors="replace") as file:
                    version = str(file.read()).strip()
                return version or FRONTEND_VERSION
            except Exception as err:
                logger.debug(f"加载版本文件 {version_file} 出错：{str(err)}")
        return FRONTEND_VERSION

    @classmethod
    def build_usage_payload(cls) -> Dict[str, Any]:
        """
        构建安装版本统计上报载荷。
        """
        return {
            "user_uid": cls.get_user_uid(),
            "backend_version": APP_VERSION,
            "frontend_version": cls.get_frontend_version(),
            "version_flag": settings.VERSION_FLAG,
            "platform": f"{platform.system()} {platform.release()}".strip(),
            "arch": SystemUtils.cpu_arch(),
        }

    @classmethod
    def report_usage(cls) -> bool:
        """
        上报当前安装实例的版本统计。
        """
        if not settings.USAGE_STATISTIC_SHARE:
            return False
        payload = cls.build_usage_payload()
        if not payload.get("user_uid"):
            return False
        try:
            res = cls.usage_report(payload)
            return bool(res is not None and res.status_code == 200)
        except Exception as err:
            logger.debug(f"上报安装版本统计失败：{str(err)}")
            return False

    @classmethod
    async def async_report_usage(cls) -> bool:
        """
        异步上报当前安装实例的版本统计。
        """
        if not settings.USAGE_STATISTIC_SHARE:
            return False
        payload = cls.build_usage_payload()
        if not payload.get("user_uid"):
            return False
        try:
            res = await cls.async_usage_report(payload)
            return bool(res is not None and res.status_code == 200)
        except Exception as err:
            logger.debug(f"异步上报安装版本统计失败：{str(err)}")
            return False

    @classmethod
    async def async_get_usage_statistic(cls) -> Dict[str, Any]:
        """
        异步获取安装版本统计报表。
        """
        if not settings.USAGE_STATISTIC_SHARE:
            return {}
        try:
            res = await cls.async_usage_statistic()
            if res is not None and res.status_code == 200:
                return res.json()
        except Exception as err:
            logger.debug(f"异步获取安装版本统计报表失败：{str(err)}")
        return {}

    @classmethod
    def init_subscribe_report(cls) -> None:
        """
        初始化订阅统计上报状态。
        """
        systemconfig = SystemConfigOper()
        if settings.SUBSCRIBE_STATISTIC_SHARE:
            if not systemconfig.get(SystemConfigKey.SubscribeReport):
                if cls.sub_report():
                    systemconfig.set(SystemConfigKey.SubscribeReport, "1")

    @classmethod
    def init_plugin_report(cls) -> None:
        """
        初始化插件安装统计上报状态。
        """
        systemconfig = SystemConfigOper()
        if settings.PLUGIN_STATISTIC_SHARE:
            if not systemconfig.get(SystemConfigKey.PluginInstallReport):
                if cls.install_plugin_report():
                    systemconfig.set(SystemConfigKey.PluginInstallReport, "1")

    @staticmethod
    def _handle_list_response(res) -> List[dict]:
        """
        处理服务端返回的列表响应。
        """
        if res is not None and res.status_code == 200:
            return res.json()
        return []

    @staticmethod
    def _handle_response(res, clear_cache=None) -> Tuple[bool, str]:
        """
        处理服务端写入类接口响应。
        """
        if res is None:
            return False, "连接MoviePilot服务器失败"
        try:
            payload = res.json()
        except (json.JSONDecodeError, ValueError, AttributeError):
            if res.status_code != 200:
                return False, f"响应解析失败: {getattr(res, 'text', '')[:100]}..."
            # 兼容旧服务端仅用 HTTP 状态码表示成功的文本响应。
            payload = None
        message = ""
        if isinstance(payload, dict):
            message = str(payload.get("message") or payload.get("detail") or "")
            # HTTP 请求完成不等于操作成功，必须保留服务端返回的业务失败。
            if payload.get("success") is False:
                return False, message or "操作失败"
            # MoviePilot 公共服务的写入接口使用 code=0 表示成功，非零 code
            # 仍可能通过 HTTP 200 返回，不能只看 HTTP 状态码。
            response_code = payload.get("code")
            if response_code is not None and str(response_code) != "0":
                return False, message or "操作失败"
        if res.status_code == 200:
            if clear_cache:
                clear_cache()
            return True, ""
        return False, message or "未知错误"

    @classmethod
    def usage_report(cls, payload: Dict[str, Any]):
        """
        上报安装版本统计。
        """
        return cls._post_json(cls._server_url(cls._USAGE_REPORT_PATH), payload, timeout=5)

    @classmethod
    async def async_usage_report(cls, payload: Dict[str, Any]):
        """
        异步上报安装版本统计。
        """
        return await cls._async_post_json(cls._server_url(cls._USAGE_REPORT_PATH), payload, timeout=5)

    @classmethod
    def usage_statistic(cls):
        """
        获取安装版本统计报表。
        """
        return cls._get(cls._server_url(cls._USAGE_STATISTIC_PATH), timeout=10)

    @classmethod
    async def async_usage_statistic(cls):
        """
        异步获取安装版本统计报表。
        """
        return await cls._async_get(cls._server_url(cls._USAGE_STATISTIC_PATH), timeout=10)

    @classmethod
    def plugin_statistic(cls):
        """
        获取插件安装统计。
        """
        return cls._get(cls._server_url(cls._PLUGIN_STATISTIC_PATH), timeout=10)

    @classmethod
    async def async_plugin_statistic(cls):
        """
        异步获取插件安装统计。
        """
        return await cls._async_get(cls._server_url(cls._PLUGIN_STATISTIC_PATH), timeout=10)

    @classmethod
    async def async_plugin_ratings(cls, plugin_ids: Optional[List[str]] = None):
        """
        异步批量查询中心端插件评分。
        """
        params = {"plugin_ids": ",".join(plugin_ids)} if plugin_ids is not None else None
        return await cls._async_get(
            cls._server_url(cls._PLUGIN_RATING_PATH),
            params=params,
            timeout=10,
        )

    @classmethod
    async def async_plugin_rating(cls, plugin_id: str):
        """
        异步查询中心端单个插件评分。
        """
        return await cls._async_get(
            f"{cls._server_url(cls._PLUGIN_RATING_PATH)}/{quote(plugin_id, safe='')}",
            timeout=10,
        )

    @classmethod
    async def async_rate_plugin(cls, plugin_id: str, rating: float):
        """
        异步提交当前安装实例的插件评分。
        """
        return await cls._async_post_json(
            f"{cls._server_url(cls._PLUGIN_RATING_PATH)}/{quote(plugin_id, safe='')}",
            {"rating": rating},
            timeout=10,
        )

    @classmethod
    def plugin_install(cls, plugin_id: str, payload: Dict[str, Any]):
        """
        上报单个插件安装统计。
        """
        return cls._post_json(f"{cls._server_url(cls._PLUGIN_INSTALL_PATH)}/{plugin_id}", payload, timeout=5)

    @classmethod
    async def async_plugin_install(cls, plugin_id: str, payload: Dict[str, Any]):
        """
        异步上报单个插件安装统计。
        """
        return await cls._async_post_json(
            f"{cls._server_url(cls._PLUGIN_INSTALL_PATH)}/{plugin_id}",
            payload,
            timeout=5,
        )

    @classmethod
    def plugin_install_report(cls, plugins: List[Dict[str, Any]]):
        """
        批量上报插件安装统计。
        """
        return cls._post_json(cls._server_url(cls._PLUGIN_INSTALL_PATH), {"plugins": plugins}, timeout=5)

    @classmethod
    async def async_plugin_install_report(cls, plugins: List[Dict[str, Any]]):
        """
        异步批量上报插件安装统计。
        """
        return await cls._async_post_json(
            cls._server_url(cls._PLUGIN_INSTALL_PATH),
            {"plugins": plugins},
            timeout=5,
        )

    @classmethod
    @cached(maxsize=1, ttl=1800)
    def get_plugin_statistic(cls) -> Dict:
        """
        获取插件安装统计。
        """
        if not settings.PLUGIN_STATISTIC_SHARE:
            return {}
        res = cls.plugin_statistic()
        if res is not None and res.status_code == 200:
            return res.json()
        return {}

    @classmethod
    async def async_get_plugin_statistic(cls) -> Dict:
        """
        异步获取插件安装统计。
        """
        if not settings.PLUGIN_STATISTIC_SHARE:
            return {}
        res = await cls.async_plugin_statistic()
        if res is not None and res.status_code == 200:
            return res.json()
        return {}

    @classmethod
    async def async_get_plugin_ratings(
            cls,
            plugin_ids: Optional[List[str]] = None,
    ) -> Dict[str, Dict[str, Any]]:
        """
        批量获取插件评分，中心端不可用时返回空结果。
        """
        try:
            res = await cls.async_plugin_ratings(plugin_ids)
            if res is not None and res.status_code == 200:
                return res.json()
        except Exception as err:
            logger.debug(f"批量获取插件评分失败：{str(err)}")
        return {}

    @classmethod
    async def async_get_plugin_rating(cls, plugin_id: str) -> Dict[str, Any]:
        """
        获取单个插件评分，中心端不可用时返回零评分。
        """
        empty_rating = {
            "plugin_id": plugin_id,
            "average_rating": 0.0,
            "rating_count": 0,
            "user_rating": None,
        }
        try:
            res = await cls.async_plugin_rating(plugin_id)
            if res is not None and res.status_code == 200:
                return res.json()
        except Exception as err:
            logger.debug(f"获取插件 {plugin_id} 评分失败：{str(err)}")
        return empty_rating

    @classmethod
    async def async_submit_plugin_rating(
            cls,
            plugin_id: str,
            rating: float,
    ) -> Optional[Dict[str, Any]]:
        """
        提交插件评分，成功时返回最新评分结果。
        """
        try:
            res = await cls.async_rate_plugin(plugin_id, rating)
            if res is not None and res.status_code == 200:
                return res.json()
        except Exception as err:
            logger.debug(f"提交插件 {plugin_id} 评分失败：{str(err)}")
        return None

    @classmethod
    def install_plugin_reg(cls, plugin_id: str, repo_url: Optional[str] = None) -> bool:
        """
        上报单个插件安装统计。
        """
        if not settings.PLUGIN_STATISTIC_SHARE:
            return False
        if not plugin_id:
            return False
        res = cls.plugin_install(plugin_id, {
            "plugin_id": plugin_id,
            "repo_url": cls.sanitize_plugin_repo_url(repo_url),
        })
        return bool(res is not None and res.status_code == 200)

    @classmethod
    async def async_install_plugin_reg(cls, plugin_id: str, repo_url: Optional[str] = None) -> bool:
        """
        异步上报单个插件安装统计。
        """
        if not settings.PLUGIN_STATISTIC_SHARE:
            return False
        if not plugin_id:
            return False
        res = await cls.async_plugin_install(plugin_id, {
            "plugin_id": plugin_id,
            "repo_url": cls.sanitize_plugin_repo_url(repo_url),
        })
        return bool(res is not None and res.status_code == 200)

    @classmethod
    def install_plugin_report(cls, items: Optional[List[Tuple[str, Optional[str]]]] = None) -> bool:
        """
        批量上报存量插件安装统计。
        """
        if not settings.PLUGIN_STATISTIC_SHARE:
            return False
        payload_plugins = cls._build_plugin_report_payload(items)
        if not payload_plugins:
            return False
        res = cls.plugin_install_report(payload_plugins)
        return bool(res is not None and res.status_code == 200)

    @classmethod
    async def async_install_plugin_report(cls, items: Optional[List[Tuple[str, Optional[str]]]] = None) -> bool:
        """
        异步批量上报存量插件安装统计。
        """
        if not settings.PLUGIN_STATISTIC_SHARE:
            return False
        payload_plugins = cls._build_plugin_report_payload(items)
        if not payload_plugins:
            return False
        res = await cls.async_plugin_install_report(payload_plugins)
        return bool(res is not None and res.status_code == 200)

    @classmethod
    def subscribe_statistic(cls, params: Dict[str, Any]):
        """
        获取订阅统计数据。
        """
        return cls._get(cls._server_url(cls._SUBSCRIBE_STATISTIC_PATH), params=params, timeout=15)

    @classmethod
    async def async_subscribe_statistic(cls, params: Dict[str, Any]):
        """
        异步获取订阅统计数据。
        """
        return await cls._async_get(cls._server_url(cls._SUBSCRIBE_STATISTIC_PATH), params=params, timeout=15)

    @classmethod
    def subscribe_add(cls, payload: Dict[str, Any]):
        """
        新增订阅统计。
        """
        return cls._post_json(cls._server_url(cls._SUBSCRIBE_ADD_PATH), payload, timeout=5)

    @classmethod
    async def async_subscribe_add(cls, payload: Dict[str, Any]):
        """
        异步新增订阅统计。
        """
        return await cls._async_post_json(cls._server_url(cls._SUBSCRIBE_ADD_PATH), payload, timeout=5)

    @classmethod
    def subscribe_done(cls, payload: Dict[str, Any]):
        """
        完成订阅统计。
        """
        return cls._post_json(cls._server_url(cls._SUBSCRIBE_DONE_PATH), payload, timeout=5)

    @classmethod
    def subscribe_report(cls, subscribes: List[Dict[str, Any]]):
        """
        批量上报存量订阅统计。
        """
        return cls._post_json(
            cls._server_url(cls._SUBSCRIBE_REPORT_PATH),
            {"subscribes": subscribes},
            timeout=10,
        )

    @classmethod
    def subscribe_share(cls, payload: Dict[str, Any]):
        """
        分享订阅数据。
        """
        return cls._post_json(cls._server_url(cls._SUBSCRIBE_SHARE_PATH), payload, timeout=10)

    @classmethod
    async def async_subscribe_share(cls, payload: Dict[str, Any]):
        """
        异步分享订阅数据。
        """
        return await cls._async_post_json(cls._server_url(cls._SUBSCRIBE_SHARE_PATH), payload, timeout=10)

    @classmethod
    def subscribe_share_delete(cls, share_id: int, share_uid: str):
        """
        删除订阅分享数据。
        """
        return cls._delete(
            f"{cls._server_url(cls._SUBSCRIBE_SHARE_PATH)}/{share_id}",
            params={"share_uid": share_uid},
            timeout=5,
        )

    @classmethod
    async def async_subscribe_share_delete(cls, share_id: int, share_uid: str):
        """
        异步删除订阅分享数据。
        """
        return await cls._async_delete(
            f"{cls._server_url(cls._SUBSCRIBE_SHARE_PATH)}/{share_id}",
            params={"share_uid": share_uid},
            timeout=5,
        )

    @classmethod
    def subscribe_fork(cls, share_id: int):
        """
        复用订阅分享数据。
        """
        return cls._get(f"{cls._server_url(cls._SUBSCRIBE_FORK_PATH)}/{share_id}", timeout=5)

    @classmethod
    async def async_subscribe_fork(cls, share_id: int):
        """
        异步复用订阅分享数据。
        """
        return await cls._async_get(f"{cls._server_url(cls._SUBSCRIBE_FORK_PATH)}/{share_id}", timeout=5)

    @classmethod
    def subscribe_shares(cls, params: Dict[str, Any]):
        """
        获取订阅分享数据。
        """
        return cls._get(cls._server_url(cls._SUBSCRIBE_SHARES_PATH), params=params, timeout=15)

    @classmethod
    async def async_subscribe_shares(cls, params: Dict[str, Any]):
        """
        异步获取订阅分享数据。
        """
        return await cls._async_get(cls._server_url(cls._SUBSCRIBE_SHARES_PATH), params=params, timeout=15)

    @classmethod
    def subscribe_share_statistics(cls):
        """
        获取订阅分享统计数据。
        """
        return cls._get(cls._server_url(cls._SUBSCRIBE_SHARE_STATISTICS_PATH), timeout=15)

    @classmethod
    async def async_subscribe_share_statistics(cls):
        """
        异步获取订阅分享统计数据。
        """
        return await cls._async_get(cls._server_url(cls._SUBSCRIBE_SHARE_STATISTICS_PATH), timeout=15)

    @staticmethod
    def _build_subscribe_query_params(
            page: Optional[int] = 1,
            count: Optional[int] = 30,
            genre_id: Optional[int] = None,
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
            sort_type: Optional[str] = None,
            **extra,
    ) -> Dict[str, Any]:
        """
        构建订阅统计与分享查询参数。
        """
        params = {
            "page": page,
            "count": count,
            **extra,
        }
        if genre_id is not None:
            params["genre_id"] = genre_id
        if min_rating is not None:
            params["min_rating"] = min_rating
        if max_rating is not None:
            params["max_rating"] = max_rating
        if sort_type is not None:
            params["sort_type"] = sort_type
        return params

    @classmethod
    @cached(region="subscribe_share", maxsize=32, ttl=1800, skip_empty=True)
    def get_subscribe_statistic(
            cls,
            stype: str,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
            genre_id: Optional[int] = None,
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
            sort_type: Optional[str] = None,
    ) -> List[dict]:
        """
        获取订阅统计数据。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return []
        params = cls._build_subscribe_query_params(
            page=page,
            count=count,
            genre_id=genre_id,
            min_rating=min_rating,
            max_rating=max_rating,
            sort_type=sort_type,
            stype=stype,
        )
        return cls._handle_list_response(cls.subscribe_statistic(params))

    @classmethod
    @cached(region="subscribe_share", maxsize=32, ttl=1800, skip_empty=True)
    async def async_get_subscribe_statistic(
            cls,
            stype: str,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
            genre_id: Optional[int] = None,
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
            sort_type: Optional[str] = None,
    ) -> List[dict]:
        """
        异步获取订阅统计数据。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return []
        params = cls._build_subscribe_query_params(
            page=page,
            count=count,
            genre_id=genre_id,
            min_rating=min_rating,
            max_rating=max_rating,
            sort_type=sort_type,
            stype=stype,
        )
        return cls._handle_list_response(await cls.async_subscribe_statistic(params))

    @classmethod
    def sub_reg(cls, sub: dict) -> bool:
        """
        新增订阅统计。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False
        res = cls.subscribe_add(sub)
        return bool(res is not None and res.status_code == 200)

    @classmethod
    async def async_sub_reg(cls, sub: dict) -> bool:
        """
        异步新增订阅统计。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False
        res = await cls.async_subscribe_add(sub)
        return bool(res is not None and res.status_code == 200)

    @classmethod
    def sub_done(cls, sub: dict) -> bool:
        """
        完成订阅统计。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False
        res = cls.subscribe_done(sub)
        return bool(res is not None and res.status_code == 200)

    @classmethod
    def sub_reg_async(cls, sub: dict) -> bool:
        """
        开线程新增订阅统计。
        """
        Thread(target=cls.sub_reg, args=(sub,)).start()
        return True

    @classmethod
    def sub_done_async(cls, sub: dict) -> bool:
        """
        开线程完成订阅统计。
        """
        Thread(target=cls.sub_done, args=(sub,)).start()
        return True

    @classmethod
    def sub_report(cls) -> bool:
        """
        上报存量订阅统计。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False
        subscribes = SubscribeOper().list()
        if not subscribes:
            return True
        res = cls.subscribe_report([sub.to_dict() for sub in subscribes])
        return bool(res is not None and res.status_code == 200)

    @classmethod
    def _build_subscribe_share_payload(
            cls,
            subscribe: Any,
            share_title: str,
            share_comment: str,
            share_user: str,
    ) -> Dict[str, Any]:
        """
        按公共业务字段白名单组装订阅分享载荷，剥离本地私有配置与运行事实。
        """
        raw_dict = subscribe.to_dict() or {}
        subscribe_data = {
            field: raw_dict[field]
            for field in cls._SUBSCRIBE_SHARE_FIELDS
            if field in raw_dict
        }
        return {
            "share_title": share_title,
            "share_comment": share_comment,
            "share_user": share_user,
            "share_uid": cls.get_user_uuid(),
            **subscribe_data,
        }

    @classmethod
    def sub_share(
            cls,
            subscribe_id: int,
            share_title: str,
            share_comment: str,
            share_user: str,
    ) -> Tuple[bool, str]:
        """
        分享订阅。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False, "当前没有开启订阅数据共享功能"
        subscribe = SubscribeOper().get(subscribe_id)
        if not subscribe:
            return False, "订阅不存在"
        payload = cls._build_subscribe_share_payload(
            subscribe=subscribe,
            share_title=share_title,
            share_comment=share_comment,
            share_user=share_user,
        )
        return cls._handle_response(cls.subscribe_share(payload), cls._clear_subscribe_share_cache)

    @classmethod
    async def async_sub_share(
            cls,
            subscribe_id: int,
            share_title: str,
            share_comment: str,
            share_user: str,
    ) -> Tuple[bool, str]:
        """
        异步分享订阅。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False, "当前没有开启订阅数据共享功能"
        subscribe = await SubscribeOper().async_get(subscribe_id)
        if not subscribe:
            return False, "订阅不存在"
        payload = cls._build_subscribe_share_payload(
            subscribe=subscribe,
            share_title=share_title,
            share_comment=share_comment,
            share_user=share_user,
        )
        return cls._handle_response(
            await cls.async_subscribe_share(payload),
            cls._clear_subscribe_share_cache,
        )

    @classmethod
    def share_delete(cls, share_id: int, share_uid: Optional[str] = None) -> Tuple[bool, str]:
        """
        撤回或管理删除已有订阅分享，关闭数据共享后仍允许撤回。

        :param share_id: 分享记录 ID
        :param share_uid: 目标分享所属用户唯一 ID，为空时默认使用当前实例身份
        :return: (是否成功, 错误信息)
        """
        local_uid = cls.get_user_uuid()
        requested_uid = (share_uid or "").strip()
        target_uid = local_uid
        if requested_uid and requested_uid != local_uid:
            if not cls.can_manage_subscribe_share():
                return False, "无权限删除他人分享"
            target_uid = requested_uid
        return cls._handle_response(
            cls.subscribe_share_delete(share_id, target_uid),
            cls._clear_subscribe_share_cache,
        )

    @classmethod
    async def async_share_delete(
            cls,
            share_id: int,
            share_uid: Optional[str] = None,
    ) -> Tuple[bool, str]:
        """
        异步撤回或管理删除已有订阅分享，关闭数据共享后仍允许撤回。

        :param share_id: 分享记录 ID
        :param share_uid: 目标分享所属用户唯一 ID，为空时默认使用当前实例身份
        :return: (是否成功, 错误信息)
        """
        local_uid = cls.get_user_uuid()
        requested_uid = (share_uid or "").strip()
        target_uid = local_uid
        if requested_uid and requested_uid != local_uid:
            if not await cls.async_can_manage_subscribe_share():
                return False, "无权限删除他人分享"
            target_uid = requested_uid
        return cls._handle_response(
            await cls.async_subscribe_share_delete(share_id, target_uid),
            cls._clear_subscribe_share_cache,
        )

    @classmethod
    def sub_fork(cls, share_id: int) -> Tuple[bool, str]:
        """
        复用订阅分享。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False, "当前没有开启订阅数据共享功能"
        return cls._handle_response(cls.subscribe_fork(share_id))

    @classmethod
    async def async_sub_fork(cls, share_id: int) -> Tuple[bool, str]:
        """
        异步复用订阅分享。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return False, "当前没有开启订阅数据共享功能"
        return cls._handle_response(await cls.async_subscribe_fork(share_id))

    @staticmethod
    def _safe_float(value: Any) -> float:
        """
        安全转换浮点数值，无法解析时回退为 0.0。
        """
        try:
            return float(value)
        except (TypeError, ValueError):
            return 0.0

    @staticmethod
    def _safe_int(value: Any) -> int:
        """
        安全转换整数值，无法解析时回退为 0。
        """
        try:
            return int(value)
        except (TypeError, ValueError):
            return 0

    @staticmethod
    def _merge_subscribe_shares(*batches: List[dict]) -> List[dict]:
        """
        合并多批订阅分享记录并按有效 ID 去重。
        """
        merged: List[dict] = []
        seen_ids: set = set()
        for batch in batches:
            for item in batch or []:
                if not isinstance(item, dict):
                    continue
                item_id = item.get("id")
                if item_id is not None:
                    if item_id in seen_ids:
                        continue
                    seen_ids.add(item_id)
                merged.append(item)
        return merged

    @classmethod
    @cached(region="subscribe_share", maxsize=16, ttl=600, skip_empty=True)
    def _get_subscribe_share_catalog(
            cls,
            genre_id: Optional[int] = None,
    ) -> Optional[Dict[str, Any]]:
        """
        分页拉取并缓存订阅分享目录，用于补足中心端不支持的分享人/说明/归属过滤。
        """
        all_items: List[dict] = []
        complete = False
        for current_page in range(1, cls._SUBSCRIBE_SHARE_CATALOG_MAX_PAGES + 1):
            params = cls._build_subscribe_query_params(
                page=current_page,
                count=cls._SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE,
                genre_id=genre_id,
            )
            batch = cls._handle_list_response(cls.subscribe_shares(params))
            if not batch:
                complete = current_page > 1
                break
            all_items.extend(batch)
            if len(batch) < cls._SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE:
                complete = True
                break
        if not all_items:
            return None
        return {
            "items": cls._merge_subscribe_shares(all_items),
            "complete": complete,
        }

    @classmethod
    @cached(region="subscribe_share", maxsize=16, ttl=600, skip_empty=True)
    async def _async_get_subscribe_share_catalog(
            cls,
            genre_id: Optional[int] = None,
    ) -> Optional[Dict[str, Any]]:
        """
        异步分页拉取并缓存订阅分享目录，用于补足中心端不支持的分享人/说明/归属过滤。
        """
        all_items: List[dict] = []
        complete = False
        for current_page in range(1, cls._SUBSCRIBE_SHARE_CATALOG_MAX_PAGES + 1):
            params = cls._build_subscribe_query_params(
                page=current_page,
                count=cls._SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE,
                genre_id=genre_id,
            )
            batch = cls._handle_list_response(await cls.async_subscribe_shares(params))
            if not batch:
                complete = current_page > 1
                break
            all_items.extend(batch)
            if len(batch) < cls._SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE:
                complete = True
                break
        if not all_items:
            return None
        return {
            "items": cls._merge_subscribe_shares(all_items),
            "complete": complete,
        }

    @classmethod
    def _matches_subscribe_share(
            cls,
            item: dict,
            *,
            keyword_lower: str = "",
            share_user_lower: str = "",
            share_uid: str = "",
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
    ) -> bool:
        """
        判断单条订阅分享是否满足归属、分享人、关键字与评分过滤条件。
        """
        if share_uid and str(item.get("share_uid") or "").strip() != share_uid:
            return False
        if share_user_lower and str(item.get("share_user") or "").strip().lower() != share_user_lower:
            return False
        if keyword_lower and not any(
            keyword_lower in str(item.get(field) or "").lower()
            for field in cls._SUBSCRIBE_SHARE_SEARCH_FIELDS
        ):
            return False
        vote = cls._safe_float(item.get("vote"))
        if min_rating is not None and vote < float(min_rating):
            return False
        if max_rating is not None and vote > float(max_rating):
            return False
        return True

    @classmethod
    def _filter_and_sort_subscribe_shares(
            cls,
            items: List[dict],
            *,
            name: Optional[str] = None,
            share_user: Optional[str] = None,
            share_uid: Optional[str] = None,
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
            sort_type: Optional[str] = None,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
    ) -> List[dict]:
        """
        对订阅分享目录执行服务端多维过滤、排序与分页。
        """
        keyword_lower = (name or "").strip().lower()
        share_user_lower = (share_user or "").strip().lower()
        target_uid = (share_uid or "").strip()
        filtered = [
            item for item in items
            if cls._matches_subscribe_share(
                item,
                keyword_lower=keyword_lower,
                share_user_lower=share_user_lower,
                share_uid=target_uid,
                min_rating=min_rating,
                max_rating=max_rating,
            )
        ]
        if sort_type == "count":
            filtered.sort(
                key=lambda item: (
                    cls._safe_int(item.get("count")),
                    str(item.get("date") or ""),
                    cls._safe_int(item.get("id")),
                ),
                reverse=True,
            )
        elif sort_type == "rating":
            filtered.sort(
                key=lambda item: (
                    cls._safe_float(item.get("vote")),
                    cls._safe_int(item.get("count")),
                    cls._safe_int(item.get("id")),
                ),
                reverse=True,
            )
        else:
            filtered.sort(
                key=lambda item: (
                    str(item.get("date") or ""),
                    cls._safe_int(item.get("id")),
                ),
                reverse=True,
            )
        safe_page = max(cls._safe_int(page or 1), 1)
        safe_count = max(cls._safe_int(count or 30), 1)
        start = (safe_page - 1) * safe_count
        return filtered[start:start + safe_count]

    @classmethod
    @cached(region="subscribe_share", maxsize=32, ttl=1800, skip_empty=True)
    def get_subscribe_shares(
            cls,
            name: Optional[str] = None,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
            genre_id: Optional[int] = None,
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
            sort_type: Optional[str] = None,
            share_user: Optional[str] = None,
            share_uid: Optional[str] = None,
    ) -> List[dict]:
        """
        获取订阅分享数据；携带关键字、分享人或归属过滤时在缓存目录内执行精确检索。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return []
        norm_name = (name or "").strip()
        norm_user = (share_user or "").strip()
        norm_uid = (share_uid or "").strip()
        if not (norm_name or norm_user or norm_uid):
            params = cls._build_subscribe_query_params(
                page=page,
                count=count,
                genre_id=genre_id,
                min_rating=min_rating,
                max_rating=max_rating,
                sort_type=sort_type,
                name=name,
            )
            return cls._handle_list_response(cls.subscribe_shares(params))

        catalog = cls._get_subscribe_share_catalog(genre_id=genre_id)
        if not catalog:
            if norm_name and not (norm_user or norm_uid):
                params = cls._build_subscribe_query_params(
                    page=page,
                    count=count,
                    genre_id=genre_id,
                    min_rating=min_rating,
                    max_rating=max_rating,
                    sort_type=sort_type,
                    name=norm_name,
                )
                return cls._handle_list_response(cls.subscribe_shares(params))
            return []

        items = catalog["items"]
        if norm_name and not catalog["complete"] and not (norm_user or norm_uid):
            remote_params = cls._build_subscribe_query_params(
                page=1,
                count=cls._SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE,
                genre_id=genre_id,
                name=norm_name,
            )
            remote_items = cls._handle_list_response(cls.subscribe_shares(remote_params))
            items = cls._merge_subscribe_shares(items, remote_items)
        return cls._filter_and_sort_subscribe_shares(
            items,
            name=norm_name,
            share_user=norm_user,
            share_uid=norm_uid,
            min_rating=min_rating,
            max_rating=max_rating,
            sort_type=sort_type,
            page=page,
            count=count,
        )

    @classmethod
    @cached(region="subscribe_share", maxsize=32, ttl=1800, skip_empty=True)
    async def async_get_subscribe_shares(
            cls,
            name: Optional[str] = None,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
            genre_id: Optional[int] = None,
            min_rating: Optional[float] = None,
            max_rating: Optional[float] = None,
            sort_type: Optional[str] = None,
            share_user: Optional[str] = None,
            share_uid: Optional[str] = None,
    ) -> List[dict]:
        """
        异步获取订阅分享数据；携带关键字、分享人或归属过滤时在缓存目录内执行精确检索。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return []
        norm_name = (name or "").strip()
        norm_user = (share_user or "").strip()
        norm_uid = (share_uid or "").strip()
        if not (norm_name or norm_user or norm_uid):
            params = cls._build_subscribe_query_params(
                page=page,
                count=count,
                genre_id=genre_id,
                min_rating=min_rating,
                max_rating=max_rating,
                sort_type=sort_type,
                name=name,
            )
            return cls._handle_list_response(await cls.async_subscribe_shares(params))

        catalog = await cls._async_get_subscribe_share_catalog(genre_id=genre_id)
        if not catalog:
            if norm_name and not (norm_user or norm_uid):
                params = cls._build_subscribe_query_params(
                    page=page,
                    count=count,
                    genre_id=genre_id,
                    min_rating=min_rating,
                    max_rating=max_rating,
                    sort_type=sort_type,
                    name=norm_name,
                )
                return cls._handle_list_response(await cls.async_subscribe_shares(params))
            return []

        items = catalog["items"]
        if norm_name and not catalog["complete"] and not (norm_user or norm_uid):
            remote_params = cls._build_subscribe_query_params(
                page=1,
                count=cls._SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE,
                genre_id=genre_id,
                name=norm_name,
            )
            remote_items = cls._handle_list_response(await cls.async_subscribe_shares(remote_params))
            items = cls._merge_subscribe_shares(items, remote_items)
        return cls._filter_and_sort_subscribe_shares(
            items,
            name=norm_name,
            share_user=norm_user,
            share_uid=norm_uid,
            min_rating=min_rating,
            max_rating=max_rating,
            sort_type=sort_type,
            page=page,
            count=count,
        )

    @classmethod
    @cached(region="subscribe_share", maxsize=32, ttl=1800, skip_empty=True)
    def get_subscribe_share_statistics(cls) -> List[dict]:
        """
        获取订阅分享统计数据。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return []
        return cls._handle_list_response(cls.subscribe_share_statistics())

    @classmethod
    @cached(region="subscribe_share", maxsize=32, ttl=1800, skip_empty=True)
    async def async_get_subscribe_share_statistics(cls) -> List[dict]:
        """
        异步获取订阅分享统计数据。
        """
        if not settings.SUBSCRIBE_STATISTIC_SHARE:
            return []
        return cls._handle_list_response(await cls.async_subscribe_share_statistics())

    @classmethod
    def workflow_share(cls, payload: Dict[str, Any]):
        """
        分享工作流数据。
        """
        return cls._post_json(cls._server_url(cls._WORKFLOW_SHARE_PATH), payload, timeout=10)

    @classmethod
    async def async_workflow_share(cls, payload: Dict[str, Any]):
        """
        异步分享工作流数据。
        """
        return await cls._async_post_json(cls._server_url(cls._WORKFLOW_SHARE_PATH), payload, timeout=10)

    @classmethod
    def workflow_share_delete(cls, share_id: int, share_uid: str):
        """
        删除工作流分享数据。
        """
        return cls._delete(
            f"{cls._server_url(cls._WORKFLOW_SHARE_PATH)}/{share_id}",
            params={"share_uid": share_uid},
            timeout=5,
        )

    @classmethod
    async def async_workflow_share_delete(cls, share_id: int, share_uid: str):
        """
        异步删除工作流分享数据。
        """
        return await cls._async_delete(
            f"{cls._server_url(cls._WORKFLOW_SHARE_PATH)}/{share_id}",
            params={"share_uid": share_uid},
            timeout=5,
        )

    @classmethod
    def workflow_fork(cls, share_id: int):
        """
        复用工作流分享数据。
        """
        return cls._get(f"{cls._server_url(cls._WORKFLOW_FORK_PATH)}/{share_id}", timeout=5)

    @classmethod
    async def async_workflow_fork(cls, share_id: int):
        """
        异步复用工作流分享数据。
        """
        return await cls._async_get(f"{cls._server_url(cls._WORKFLOW_FORK_PATH)}/{share_id}", timeout=5)

    @classmethod
    def workflow_shares(cls, params: Dict[str, Any]):
        """
        获取工作流分享数据。
        """
        return cls._get(cls._server_url(cls._WORKFLOW_SHARES_PATH), params=params, timeout=15)

    @classmethod
    async def async_workflow_shares(cls, params: Dict[str, Any]):
        """
        异步获取工作流分享数据。
        """
        return await cls._async_get(cls._server_url(cls._WORKFLOW_SHARES_PATH), params=params, timeout=15)

    @staticmethod
    def _prepare_workflow_data(workflow) -> dict:
        """
        准备工作流分享数据。
        """
        workflow_dict = workflow.to_dict()
        workflow_dict.pop("id", None)
        workflow_dict.pop("context", None)
        workflow_dict["actions"] = json.dumps(workflow_dict["actions"] or [])
        workflow_dict["flows"] = json.dumps(workflow_dict["flows"] or [])
        return workflow_dict

    @classmethod
    def workflow_share_by_id(
            cls,
            workflow_id: int,
            share_title: str,
            share_comment: str,
            share_user: str,
    ) -> Tuple[bool, str]:
        """
        分享工作流。
        """
        if not settings.WORKFLOW_STATISTIC_SHARE:
            return False, "当前没有开启工作流数据共享功能"
        workflow = WorkflowOper().get(workflow_id)
        valid, message = cls._validate_workflow(workflow)
        if not valid:
            return False, message
        payload = {
            "share_title": share_title,
            "share_comment": share_comment,
            "share_user": share_user,
            "share_uid": cls.get_user_uuid(),
            **cls._prepare_workflow_data(workflow),
        }
        return cls._handle_response(cls.workflow_share(payload), cls._clear_workflow_share_cache)

    @classmethod
    async def async_workflow_share_by_id(
            cls,
            workflow_id: int,
            share_title: str,
            share_comment: str,
            share_user: str,
    ) -> Tuple[bool, str]:
        """
        异步分享工作流。
        """
        if not settings.WORKFLOW_STATISTIC_SHARE:
            return False, "当前没有开启工作流数据共享功能"
        workflow = await WorkflowOper().async_get(workflow_id)
        valid, message = cls._validate_workflow(workflow)
        if not valid:
            return False, message
        payload = {
            "share_title": share_title,
            "share_comment": share_comment,
            "share_user": share_user,
            "share_uid": cls.get_user_uuid(),
            **cls._prepare_workflow_data(workflow),
        }
        return cls._handle_response(
            await cls.async_workflow_share(payload),
            cls._clear_workflow_share_cache,
        )

    @classmethod
    def workflow_share_delete_by_id(
            cls,
            share_id: int,
            share_uid: Optional[str] = None,
    ) -> Tuple[bool, str]:
        """
        撤回或管理删除已有工作流分享，关闭数据共享后仍允许撤回。

        :param share_id: 分享记录 ID
        :param share_uid: 目标分享所属用户唯一 ID，为空时默认使用当前实例身份
        :return: (是否成功, 错误信息)
        """
        local_uid = cls.get_user_uuid()
        requested_uid = (share_uid or "").strip()
        target_uid = local_uid
        if requested_uid and requested_uid != local_uid:
            if not cls.can_manage_workflow_share():
                return False, "无权限删除他人分享"
            target_uid = requested_uid
        return cls._handle_response(
            cls.workflow_share_delete(share_id, target_uid),
            cls._clear_workflow_share_cache,
        )

    @classmethod
    async def async_workflow_share_delete_by_id(
            cls,
            share_id: int,
            share_uid: Optional[str] = None,
    ) -> Tuple[bool, str]:
        """
        异步撤回或管理删除已有工作流分享，关闭数据共享后仍允许撤回。

        :param share_id: 分享记录 ID
        :param share_uid: 目标分享所属用户唯一 ID，为空时默认使用当前实例身份
        :return: (是否成功, 错误信息)
        """
        local_uid = cls.get_user_uuid()
        requested_uid = (share_uid or "").strip()
        target_uid = local_uid
        if requested_uid and requested_uid != local_uid:
            if not await cls.async_can_manage_workflow_share():
                return False, "无权限删除他人分享"
            target_uid = requested_uid
        return cls._handle_response(
            await cls.async_workflow_share_delete(share_id, target_uid),
            cls._clear_workflow_share_cache,
        )

    @classmethod
    def workflow_fork_by_id(cls, share_id: int) -> Tuple[bool, str]:
        """
        复用工作流分享。
        """
        if not settings.WORKFLOW_STATISTIC_SHARE:
            return False, "当前没有开启工作流数据共享功能"
        return cls._handle_response(cls.workflow_fork(share_id))

    @classmethod
    async def async_workflow_fork_by_id(cls, share_id: int) -> Tuple[bool, str]:
        """
        异步复用工作流分享。
        """
        if not settings.WORKFLOW_STATISTIC_SHARE:
            return False, "当前没有开启工作流数据共享功能"
        return cls._handle_response(await cls.async_workflow_fork(share_id))

    @classmethod
    @cached(region="workflow_share", maxsize=32, ttl=60, skip_empty=True)
    def get_workflow_shares(
            cls,
            name: Optional[str] = None,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
    ) -> List[dict]:
        """
        获取工作流分享数据。
        """
        if not settings.WORKFLOW_STATISTIC_SHARE:
            return []
        return cls._handle_list_response(cls.workflow_shares({
            "name": name,
            "page": page,
            "count": count,
        }))

    @classmethod
    @cached(region="workflow_share", maxsize=32, ttl=60, skip_empty=True)
    async def async_get_workflow_shares(
            cls,
            name: Optional[str] = None,
            page: Optional[int] = 1,
            count: Optional[int] = 30,
    ) -> List[dict]:
        """
        异步获取工作流分享数据。
        """
        if not settings.WORKFLOW_STATISTIC_SHARE:
            return []
        return cls._handle_list_response(await cls.async_workflow_shares({
            "name": name,
            "page": page,
            "count": count,
        }))

    @staticmethod
    def _validate_workflow(workflow) -> Tuple[bool, str]:
        """
        验证工作流是否可以分享。
        """
        if not workflow:
            return False, "工作流不存在"
        if not workflow.actions or not workflow.flows:
            return False, "请分享有动作和流程的工作流"
        return True, ""

    @classmethod
    def recognize_share_url(cls) -> Optional[str]:
        """
        获取共享识别服务端地址。
        """
        custom_api = (settings.MEDIA_RECOGNIZE_SHARE_API or "").strip()
        if custom_api:
            return custom_api.rstrip("/")
        server_host = (settings.MP_SERVER_HOST or "").strip().rstrip("/")
        if not server_host:
            return None
        return f"{server_host}{cls._RECOGNIZE_SHARE_PATH}"

    @classmethod
    def recognize_query(cls, params: Dict[str, Any]):
        """
        查询共享识别结果。
        """
        api_url = cls.recognize_share_url()
        if not api_url:
            return None
        return cls._get(api_url, params=params, timeout=5)

    @classmethod
    async def async_recognize_query(cls, params: Dict[str, Any]):
        """
        异步查询共享识别结果。
        """
        api_url = cls.recognize_share_url()
        if not api_url:
            return None
        return await cls._async_get(api_url, params=params, timeout=5)

    @classmethod
    def clear_recognize_share_state(cls) -> None:
        """
        清空共享识别上报的进程内去重缓存与限流退避状态。
        """
        with cls._recognize_report_lock:
            cls._recognize_report_cache.clear()
            cls._recognize_report_backoff_until = 0.0

    @staticmethod
    def _normalize_recognize_keyword(keyword: object) -> str:
        """
        规范化共享识别关键字，折叠连续空白并忽略大小写。

        :param keyword: 原始关键字
        :return: 规范化后的小写关键字
        """
        if not keyword:
            return ""
        return re.sub(r"\s+", " ", str(keyword)).strip().lower()

    @classmethod
    def _recognize_report_fingerprint(
            cls,
            payload: Dict[str, Any],
    ) -> Optional[Tuple[Any, ...]]:
        """
        为共享识别上报载荷生成稳定的去重指纹，不纳入易随语言变化的标题字段。

        :param payload: 共享识别上报载荷
        :return: 可哈希的指纹元组；缺少关键字或媒体身份时返回 None
        """
        keyword = cls._normalize_recognize_keyword(payload.get("keyword"))
        media_source = str(payload.get("media_source") or "").strip().lower()
        media_id = str(payload.get("media_id") or "").strip()
        if not keyword or not media_source or not media_id:
            return None
        return (
            keyword,
            str(payload.get("type") or "").strip().lower(),
            str(payload.get("year") or "").strip(),
            payload.get("season"),
            media_source,
            media_id,
        )

    @classmethod
    def _should_skip_recognize_report(
            cls,
            fingerprint: Optional[Tuple[Any, ...]],
    ) -> Optional[bool]:
        """
        按进程内去重缓存与退避窗口判断是否跳过本次上报请求。

        :param fingerprint: 本次上报指纹
        :return: 命中去重返回 True，处于退避冷却返回 False，需实际发送返回 None
        """
        now = time.monotonic()
        with cls._recognize_report_lock:
            if fingerprint is not None:
                expires_at = cls._recognize_report_cache.get(fingerprint)
                if expires_at is not None:
                    if expires_at > now:
                        cls._recognize_report_cache.move_to_end(fingerprint)
                        return True
                    cls._recognize_report_cache.pop(fingerprint, None)
            if now < cls._recognize_report_backoff_until:
                return False
        return None

    @classmethod
    def _remember_recognize_report_fingerprint(
            cls,
            fingerprint: Optional[Tuple[Any, ...]],
    ) -> None:
        """
        将已确认存在于中心端的共享识别指纹写入有界 LRU 缓存。

        :param fingerprint: 共享识别指纹元组
        """
        if fingerprint is None:
            return
        expires_at = time.monotonic() + cls._RECOGNIZE_REPORT_CACHE_TTL
        with cls._recognize_report_lock:
            cls._recognize_report_cache[fingerprint] = expires_at
            cls._recognize_report_cache.move_to_end(fingerprint)
            while len(cls._recognize_report_cache) > cls._RECOGNIZE_REPORT_CACHE_MAXSIZE:
                cls._recognize_report_cache.popitem(last=False)

    @classmethod
    def _record_recognize_query_hit(
            cls,
            params: Dict[str, Any],
            item: Optional[dict],
    ) -> None:
        """
        记录共享识别查询命中的指纹，避免后续本地缓存失效后把中心端已有记录反向重报。

        :param params: 本次查询参数
        :param item: 服务端返回的命中条目
        """
        if not item:
            return
        media_source, media_id = resolve_media_identity(
            source=item.get("media_source"),
            media_id=item.get("media_id"),
            tmdbid=item.get("tmdbid"),
            doubanid=item.get("doubanid"),
            bangumiid=item.get("bangumiid"),
            anilistid=item.get("anilistid"),
        )
        if not media_source or not media_id:
            return
        fingerprint = cls._recognize_report_fingerprint({
            "keyword": params.get("keyword") or item.get("keyword"),
            "type": params.get("type") or item.get("type"),
            "year": params.get("year") or item.get("year"),
            "season": params.get("season") if params.get("season") is not None else item.get("season"),
            "media_source": str(media_source),
            "media_id": media_id,
        })
        cls._remember_recognize_report_fingerprint(fingerprint)

    @classmethod
    def _apply_recognize_report_backoff(
            cls,
            response,
    ) -> float:
        """
        在中心端返回限流或过载状态时开启进程内退避冷却窗口。

        :param response: 429 或 503 HTTP 响应
        :return: 实际生效的退避秒数
        """
        delay = cls._RECOGNIZE_REPORT_DEFAULT_BACKOFF
        headers = getattr(response, "headers", None) or {}
        retry_after = headers.get("Retry-After")
        if retry_after is not None:
            try:
                parsed = float(str(retry_after).strip())
                if math.isfinite(parsed):
                    delay = min(
                        max(parsed, cls._RECOGNIZE_REPORT_MIN_BACKOFF),
                        cls._RECOGNIZE_REPORT_MAX_BACKOFF,
                    )
            except ValueError:
                pass
        until = time.monotonic() + delay
        with cls._recognize_report_lock:
            if until > cls._recognize_report_backoff_until:
                cls._recognize_report_backoff_until = until
        return delay

    @classmethod
    def _finish_recognize_report(
            cls,
            response,
            fingerprint: Optional[Tuple[Any, ...]],
    ) -> bool:
        """
        统一处理共享识别上报响应：成功写入去重缓存，遇到 429/503 进入退避窗口。

        :param response: 服务端 HTTP 响应
        :param fingerprint: 本次上报指纹
        :return: 上报成功返回 True，否则返回 False
        """
        if response is not None and response.status_code in cls._RECOGNIZE_BACKOFF_STATUSES:
            delay = cls._apply_recognize_report_backoff(response)
            logger.warn(
                f"中心共享识别上报触发限流或过载（status={response.status_code}），"
                f"暂停上报 {int(delay)} 秒"
            )
            return False
        succeeded = cls._parse_recognize_report_response(response)
        if succeeded:
            cls._remember_recognize_report_fingerprint(fingerprint)
        return succeeded

    @classmethod
    def recognize_report(cls, payload: Dict[str, Any]):
        """
        上报共享识别结果。
        """
        api_url = cls.recognize_share_url()
        if not api_url:
            return None
        return cls._post_json(api_url, payload, timeout=2)

    @classmethod
    async def async_recognize_report(cls, payload: Dict[str, Any]):
        """
        异步上报共享识别结果。
        """
        api_url = cls.recognize_share_url()
        if not api_url:
            return None
        return await cls._async_post_json(api_url, payload, timeout=2)

    @classmethod
    def query_recognize_share(
            cls,
            meta: Optional[MetaBase],
            mtype: Optional[MediaType] = None,
            keyword_meta: Optional[MetaBase] = None,
    ) -> Optional[dict]:
        """
        查询共享识别结果。
        """
        if not settings.MEDIA_RECOGNIZE_SHARE:
            return None
        params = cls._build_recognize_query_params(
            meta=meta,
            mtype=mtype,
            keyword_meta=keyword_meta,
        )
        if not params:
            return None
        response = cls.recognize_query(params)
        item = cls._parse_recognize_response(response, params.get("keyword"))
        cls._record_recognize_query_hit(params, item)
        return item

    @classmethod
    async def async_query_recognize_share(
            cls,
            meta: Optional[MetaBase],
            mtype: Optional[MediaType] = None,
            keyword_meta: Optional[MetaBase] = None,
    ) -> Optional[dict]:
        """
        异步查询共享识别结果。
        """
        if not settings.MEDIA_RECOGNIZE_SHARE:
            return None
        params = cls._build_recognize_query_params(
            meta=meta,
            mtype=mtype,
            keyword_meta=keyword_meta,
        )
        if not params:
            return None
        response = await cls.async_recognize_query(params)
        item = cls._parse_recognize_response(response, params.get("keyword"))
        cls._record_recognize_query_hit(params, item)
        return item

    @classmethod
    def report_recognize_share(
            cls,
            meta: Optional[MetaBase],
            mediainfo: Optional[MediaInfo],
            keyword_meta: Optional[MetaBase] = None,
    ) -> bool:
        """
        上报共享识别结果。
        """
        if not settings.MEDIA_RECOGNIZE_SHARE:
            return False
        payload = cls._build_recognize_report_payload(
            meta=meta,
            mediainfo=mediainfo,
            keyword_meta=keyword_meta,
        )
        if not payload:
            return False
        fingerprint = cls._recognize_report_fingerprint(payload)
        skipped = cls._should_skip_recognize_report(fingerprint)
        if skipped is not None:
            return skipped
        response = cls.recognize_report(payload)
        return cls._finish_recognize_report(response, fingerprint)

    @classmethod
    async def async_report_recognize_share(
            cls,
            meta: Optional[MetaBase],
            mediainfo: Optional[MediaInfo],
            keyword_meta: Optional[MetaBase] = None,
    ) -> bool:
        """
        异步上报共享识别结果。
        """
        if not settings.MEDIA_RECOGNIZE_SHARE:
            return False
        payload = cls._build_recognize_report_payload(
            meta=meta,
            mediainfo=mediainfo,
            keyword_meta=keyword_meta,
        )
        if not payload:
            return False
        fingerprint = cls._recognize_report_fingerprint(payload)
        skipped = cls._should_skip_recognize_report(fingerprint)
        if skipped is not None:
            return skipped
        response = await cls.async_recognize_report(payload)
        return cls._finish_recognize_report(response, fingerprint)

    @classmethod
    def to_recognize_params(cls, item: Optional[dict]) -> Optional[dict]:
        """
        将服务端返回的共享识别结果转成本地识别参数。
        """
        if not isinstance(item, dict):
            return None

        media_type = cls._normalize_media_type(item.get("type"))
        mtype = media_type_from_agent(media_type)
        tmdbid = item.get("tmdbid")
        doubanid = item.get("doubanid")
        bangumiid = item.get("bangumiid")
        anilistid = item.get("anilistid")
        media_source = item.get("media_source")
        media_id = item.get("media_id")
        if not any([tmdbid, doubanid, bangumiid, anilistid, media_id]):
            return None

        return {
            "mtype": mtype,
            "tmdbid": tmdbid,
            "doubanid": doubanid,
            "bangumiid": bangumiid,
            "anilistid": anilistid,
            "source": media_source,
            "mediaid": media_id,
            "season": item.get("season"),
        }

    @classmethod
    def sanitize_plugin_repo_url(cls, repo_url: Optional[str]) -> Optional[str]:
        """
        统计上报前脱敏插件仓库地址。
        """
        if not repo_url:
            return repo_url
        if not repo_url.startswith(cls._LOCAL_REPO_PREFIX):
            return repo_url

        plugin_id = cls._parse_local_repo_plugin_id(repo_url)
        if not plugin_id:
            return cls._LOCAL_REPO_PREFIX.rstrip("/")

        return cls._make_local_repo_url(
            plugin_id=plugin_id,
            package_version=cls._parse_local_repo_package_version(repo_url),
        )

    @classmethod
    def _normalize_media_type(cls, media_type: Optional[object]) -> Optional[str]:
        """
        统一媒体类型，兼容枚举、中文值和 agent 风格字符串。
        """
        normalized = media_type_to_agent(media_type)
        if normalized in {"movie", "tv"}:
            return normalized
        if isinstance(media_type, str):
            if media_type == MediaType.MOVIE.value:
                return "movie"
            if media_type == MediaType.TV.value:
                return "tv"
        return None

    @staticmethod
    def _extract_keyword(meta: Optional[MetaBase]) -> Optional[str]:
        """
        提取识别关键字。
        """
        if not meta:
            return None
        keyword = meta.original_name or meta.name
        if keyword:
            keyword = str(keyword).strip()
        return keyword or None

    @classmethod
    def _extract_media_type(
            cls,
            meta: Optional[MetaBase] = None,
            mtype: Optional[MediaType] = None,
            mediainfo: Optional[MediaInfo] = None,
    ) -> Optional[str]:
        """
        提取媒体类型。
        """
        media_type = cls._normalize_media_type(mtype)
        if media_type:
            return media_type
        if mediainfo and mediainfo.type in {MediaType.MOVIE, MediaType.TV}:
            return media_type_to_agent(mediainfo.type)
        if meta and meta.type in {MediaType.MOVIE, MediaType.TV}:
            return media_type_to_agent(meta.type)
        if meta and (meta.begin_season is not None or meta.begin_episode is not None):
            return "tv"
        return None

    @classmethod
    def _extract_season(
            cls,
            media_type: Optional[str],
            meta: Optional[MetaBase] = None,
            mediainfo: Optional[MediaInfo] = None,
    ) -> Optional[int]:
        """
        提取季信息，仅电视剧使用。
        """
        if media_type != "tv":
            return None
        season = meta.begin_season if meta else None
        if season is None and mediainfo:
            season = mediainfo.season
        try:
            return int(season) if season is not None else None
        except (TypeError, ValueError):
            return None

    @staticmethod
    def _extract_year(
            meta: Optional[MetaBase] = None,
            mediainfo: Optional[MediaInfo] = None,
    ) -> Optional[str]:
        """
        提取年份。
        """
        year = (meta.year if meta else None) or (mediainfo.year if mediainfo else None)
        if year is None:
            return None
        year_text = str(year).strip()
        return year_text or None

    @classmethod
    def _build_recognize_query_params(
            cls,
            meta: Optional[MetaBase],
            mtype: Optional[MediaType] = None,
            keyword_meta: Optional[MetaBase] = None,
    ) -> Optional[dict]:
        """
        组装共享识别查询参数。
        """
        keyword = cls._extract_keyword(keyword_meta or meta)
        if not keyword:
            return None

        media_type = cls._extract_media_type(meta=meta, mtype=mtype)
        if not media_type:
            return None
        params: Dict[str, Any] = {
            "keyword": keyword,
            "type": media_type,
        }
        if year := cls._extract_year(meta=meta):
            params["year"] = year
        season = cls._extract_season(media_type=media_type, meta=meta)
        if season is not None:
            params["season"] = season
        return params

    @classmethod
    def _build_recognize_report_payload(
            cls,
            meta: Optional[MetaBase],
            mediainfo: Optional[MediaInfo],
            keyword_meta: Optional[MetaBase] = None,
    ) -> Optional[dict]:
        """
        组装共享识别上报载荷。
        """
        if not meta or not mediainfo:
            return None

        keyword = cls._extract_keyword(keyword_meta or meta)
        media_type = cls._extract_media_type(meta=meta, mediainfo=mediainfo)
        if not keyword or not media_type:
            return None
        media_source, media_id = resolve_media_identity(media=mediainfo)
        if not media_id:
            return None

        return {
            "keyword": keyword,
            "type": media_type,
            "title": mediainfo.title or keyword,
            "year": cls._extract_year(meta=meta, mediainfo=mediainfo),
            "season": cls._extract_season(
                media_type=media_type,
                meta=meta,
                mediainfo=mediainfo,
            ),
            "tmdbid": mediainfo.tmdb_id,
            "doubanid": mediainfo.douban_id,
            "bangumiid": mediainfo.bangumi_id,
            "anilistid": mediainfo.anilist_id,
            "media_source": media_source,
            "media_id": media_id,
        }

    @classmethod
    def _parse_recognize_response(cls, response, keyword: Optional[str]) -> Optional[dict]:
        """
        解析共享识别查询响应。
        """
        if not response or response.status_code != 200:
            if response is not None:
                logger.warn(
                    f"查询共享媒体识别失败：status={response.status_code} "
                    f"message={cls._response_message(response)}"
                )
            return None
        try:
            payload = response.json()
        except (json.JSONDecodeError, ValueError) as err:
            logger.warn(f"解析共享媒体识别响应失败：{err}")
            return None
        if payload.get("code") != 0:
            return None
        item = cls._parse_response_item(payload)
        if item:
            logger.info(f"共享媒体识别命中：{keyword} - {item}")
        return item

    @classmethod
    def _parse_recognize_report_response(cls, response) -> bool:
        """
        解析共享识别上报响应。
        """
        if not response or response.status_code != 200:
            if response is not None:
                logger.warn(
                    f"上报共享媒体识别失败：status={response.status_code} "
                    f"message={cls._response_message(response)}"
                )
            return False
        try:
            result = response.json()
        except (json.JSONDecodeError, ValueError) as err:
            logger.warn(f"解析共享媒体识别上报响应失败：{err}")
            return False
        return result.get("code") == 0

    @staticmethod
    def _parse_response_item(data: Optional[dict]) -> Optional[dict]:
        """
        解析服务端返回的共享识别数据。
        """
        if not isinstance(data, dict):
            return None
        item = (data.get("data") or {}).get("item")
        if not isinstance(item, dict):
            return None
        return item

    @staticmethod
    def _response_message(response) -> str:
        """
        获取响应消息，兼容非 JSON 响应。
        """
        try:
            payload = response.json()
            return str(payload.get("message") or "")
        except (json.JSONDecodeError, ValueError, AttributeError):
            return ""

    @classmethod
    def _build_plugin_report_payload(
            cls,
            items: Optional[List[Tuple[str, Optional[str]]]] = None,
    ) -> List[Dict[str, Any]]:
        """
        构建批量插件安装统计载荷。
        """
        if items:
            return [
                {
                    "plugin_id": plugin_id,
                    "repo_url": cls.sanitize_plugin_repo_url(repo_url),
                }
                for plugin_id, repo_url in items
                if plugin_id
            ]

        plugins = SystemConfigOper().get(SystemConfigKey.UserInstalledPlugins)
        if not plugins:
            return []
        return [{"plugin_id": plugin, "repo_url": None} for plugin in plugins]

    @classmethod
    def _parse_local_repo_plugin_id(cls, repo_url: str) -> Optional[str]:
        """
        从本地插件来源标识中解析插件 ID。
        """
        try:
            parts = urlsplit(repo_url)
            plugin_id = parts.netloc or parts.path.strip("/")
        except Exception:
            plugin_id = repo_url[len(cls._LOCAL_REPO_PREFIX):].split("?", 1)[0].strip("/")
        return plugin_id or None

    @staticmethod
    def _parse_local_repo_package_version(repo_url: str) -> Optional[str]:
        """
        从本地插件来源标识中解析 package 版本。
        """
        try:
            values = parse_qs(urlsplit(repo_url).query).get("version")
            if not values:
                return None
            return values[0]
        except Exception:
            return None

    @classmethod
    def _make_local_repo_url(
            cls,
            plugin_id: str,
            package_version: Optional[str] = None,
    ) -> str:
        """
        生成脱敏后的本地插件来源标识。
        """
        repo_url = f"{cls._LOCAL_REPO_PREFIX}{quote(plugin_id, safe='')}"
        if package_version:
            repo_url = f"{repo_url}?version={quote(package_version, safe='')}"
        return repo_url

    @classmethod
    def _clear_subscribe_share_cache(cls) -> None:
        """
        清理订阅共享相关缓存。
        """
        # 同步、异步列表及统计共用 subscribe_share 区域，清理一次即可。
        cls.get_subscribe_shares.cache_clear()

    @classmethod
    def _clear_workflow_share_cache(cls) -> None:
        """
        清理工作流共享相关缓存。
        """
        # 同步、异步查询共用同一缓存区域，不额外创建未等待的协程。
        cls.get_workflow_shares.cache_clear()

    @classmethod
    def _has_header(cls, headers: dict, name: str) -> bool:
        """
        按 HTTP 头大小写不敏感规则判断请求头是否存在。
        """
        header_name = name.lower()
        return any(str(key).lower() == header_name for key in headers)

    @staticmethod
    def _server_url(path: str) -> str:
        """
        根据服务端基础地址和路径生成完整 URL。
        """
        return f"{settings.MP_SERVER_HOST.rstrip('/')}{path}"

    @classmethod
    def _get(
            cls,
            url: str,
            params: Optional[dict] = None,
            timeout: int = 10,
            include_user_uid: bool = True,
    ):
        """
        发送服务端 GET 请求，默认携带安装用户 ID。
        """
        return RequestUtils(
            proxies=settings.PROXY,
            timeout=timeout,
            headers=cls.build_headers(url) if include_user_uid else {},
        ).get_res(url, params=params)

    @classmethod
    async def _async_get(
            cls,
            url: str,
            params: Optional[dict] = None,
            timeout: int = 10,
            include_user_uid: bool = True,
    ):
        """
        异步发送服务端 GET 请求，默认携带安装用户 ID。
        """
        return await AsyncRequestUtils(
            proxies=settings.PROXY,
            timeout=timeout,
            headers=cls.build_headers(url) if include_user_uid else {},
        ).get_res(url, params=params)

    @classmethod
    def _post_json(cls, url: str, payload: Dict[str, Any], timeout: int = 10):
        """
        发送携带安装用户 ID 的服务端 JSON POST 请求。
        """
        return RequestUtils(
            proxies=settings.PROXY,
            timeout=timeout,
            headers=cls.build_headers(url, content_type="application/json"),
        ).post(url, json=payload)

    @classmethod
    async def _async_post_json(cls, url: str, payload: Dict[str, Any], timeout: int = 10):
        """
        异步发送携带安装用户 ID 的服务端 JSON POST 请求。
        """
        return await AsyncRequestUtils(
            proxies=settings.PROXY,
            timeout=timeout,
            headers=cls.build_headers(url, content_type="application/json"),
        ).post(url, json=payload)

    @classmethod
    def _delete(cls, url: str, params: Optional[dict] = None, timeout: int = 10):
        """
        发送携带安装用户 ID 的服务端 DELETE 请求。
        """
        return RequestUtils(
            proxies=settings.PROXY,
            timeout=timeout,
            headers=cls.build_headers(url),
        ).delete_res(url, params=params)

    @classmethod
    async def _async_delete(cls, url: str, params: Optional[dict] = None, timeout: int = 10):
        """
        异步发送携带安装用户 ID 的服务端 DELETE 请求。
        """
        return await AsyncRequestUtils(
            proxies=settings.PROXY,
            timeout=timeout,
            headers=cls.build_headers(url),
        ).delete_res(url, params=params)

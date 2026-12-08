import base64
import html as html_utils
import json
import re
import threading
import time
from datetime import datetime
from typing import Any, Callable, Dict, List, Optional, Tuple, Union
from urllib.parse import urljoin, urlsplit

from app.helper.site import SiteHealthSentinel, SiteResourceRegistry, SitesHelper
from lxml import etree

from app.chain import ChainBase
from app.core.config import global_vars, settings
from app.core.event import Event, eventmanager
from app.db.models.site import Site
from app.db.site_oper import SiteOper
from app.db.systemconfig_oper import SystemConfigOper
from app.helper.browser import PlaywrightHelper
from app.helper.cloudflare import under_challenge
from app.helper.cookie import CookieHelper
from app.helper.cookiecloud import CookieCloudHelper
from app.helper.interaction import (
    SlashInteractionManager,
    build_navigation_buttons,
    format_markdown_table,
    page_items,
    supports_interaction_buttons,
    supports_markdown,
    update_or_post_message,
)
from app.helper.rss import RssHelper
from app.log import logger
from app.modules.telegram.rich import is_telegram_rich_enabled
from app.schemas import MessageChannel, Notification, SiteUserData
from app.schemas.types import EventType, NotificationType
from app.utils.http import RequestUtils
from app.utils.site import SiteUtils, is_valid_http_header_value
from app.utils.string import StringUtils

site_interaction_manager = SlashInteractionManager()
_UNSET = object()
_ICON_FETCH_COOLDOWN_SECONDS = 600
_ICON_INFLIGHT_WAIT_SECONDS = 35
_icon_fetch_cooldown: Dict[str, float] = {}
_icon_inflight: Dict[str, threading.Event] = {}
_icon_fetch_lock = threading.Lock()
_AUTH_STATUS_CODE_RE = re.compile(r"\b(401|403)\b")
_GATEWAY_STATUS_CODE_RE = re.compile(r"\b(500|502|503|504|520|521|522|523|524)\b")


def _is_auth_failure_reason(reason: str) -> bool:
    """判断站点失败原因是否属于鉴权或人机验证拦截（排除 Cloudflare 522/524 等网关超时抖动）。"""
    lowered = (reason or "").lower()
    if not lowered:
        return False
    explicit_auth_markers = (
        "cookie",
        "api key",
        "apikey",
        "登录失败",
        "未登录",
        "请先登录",
        "权限",
        "cf_clearance",
        "turnstile",
        "人机验证",
        "just a moment",
        "challenge",
    )
    if any(marker in lowered for marker in explicit_auth_markers):
        return True
    if _AUTH_STATUS_CODE_RE.search(lowered):
        return True
    gateway_timeout_markers = (
        "bad gateway",
        "gateway time",
        "service unavailable",
        "connection timed out",
        "a timeout occurred",
        "origin is unreachable",
        "web server is down",
        "ssl handshake failed",
    )
    if _GATEWAY_STATUS_CODE_RE.search(lowered) or any(
        marker in lowered for marker in gateway_timeout_markers
    ):
        return False
    return False


def _is_valid_icon_payload(content: bytes, headers: Optional[Any] = None) -> Tuple[bool, bool]:
    """
    校验站点图标响应体是否为合法图像内容。

    :return: (是否为有效图像, 是否检测到 HTML 页面)
    """
    if not content:
        return False, False
    stripped = content.lstrip()
    if not stripped:
        return False, False
    leading_lower = stripped[:256].lower()
    if leading_lower.startswith((b"<!doctype", b"<html")) or (
        b"<html" in leading_lower and b"<svg" not in leading_lower
    ):
        return False, True
    if leading_lower.startswith((b"{", b"[")):
        return False, False

    if content.startswith(
        (
            b"\x89PNG\r\n\x1a\n",
            b"\x00\x00\x01\x00",
            b"\x00\x00\x02\x00",
            b"\xff\xd8\xff",
            b"GIF87a",
            b"GIF89a",
        )
    ):
        return True, False
    if content.startswith(b"BM") and len(content) >= 14:
        return True, False
    if len(content) >= 12 and content[:4] == b"RIFF" and content[8:12] == b"WEBP":
        return True, False
    if (
        len(content) >= 12
        and content[4:8] == b"ftyp"
        and any(tag in content[8:16] for tag in (b"avif", b"avis", b"heic", b"mif1"))
    ):
        return True, False
    if leading_lower.startswith(b"<svg") or (
        leading_lower.startswith(b"<?xml") and b"<svg" in stripped[:1024].lower()
    ):
        return True, False

    content_type = ""
    if headers and hasattr(headers, "items"):
        for key, value in headers.items():
            if str(key).lower() == "content-type":
                content_type = str(value or "").split(";", 1)[0].strip().lower()
                break
    if content_type.startswith("image/"):
        is_short_ascii_text = len(stripped) < 128 and all(
            32 <= byte < 127 or byte in (9, 10, 13) for byte in stripped
        )
        if not is_short_ascii_text:
            return True, False
    return False, False

class SiteChain(ChainBase):
    """
    站点管理处理链
    """

    _button_page_size = 6
    _text_page_size = 10

    def __init__(self):
        """初始化站点管理处理链及特殊站点测试器"""
        super().__init__()

        # 特殊站点登录验证
        self.special_site_test = {
            "zhuque.in": self.__zhuque_test,
            "m-team.io": self.__mteam_test,
            "m-team.cc": self.__mteam_test,
            "colapt.com": self.__colapt_test,
            "milkie.cc": self.__milkie_test,
            "ptlsp.com": self.__indexphp_test,
            "1ptba.com": self.__indexphp_test,
            "star-space.net": self.__indexphp_test,
            "yemapt.org": self.__yema_test,
            "hddolby.com": self.__hddolby_test,
            "uhddolby.com": self.__hddolby_test,
            "rousi.pro": self.__rousi_test,
            "sunnypt.top": self.__sunnypt_test,
            "hdarea.club": self.__hdarea_test,
            "piggo.me": self.__piggo_test,
            "hxpt.org": self.__fluxtorrent_test,
        }

    @staticmethod
    def _parse_site_note_dict(raw_note: Any) -> dict:
        """将站点 note 字段安全归一化为字典，兼容 JSON 字符串与空值。"""
        if isinstance(raw_note, dict):
            return raw_note
        if isinstance(raw_note, str) and raw_note.strip():
            try:
                parsed = json.loads(raw_note)
                if isinstance(parsed, dict):
                    return parsed
            except (TypeError, ValueError):
                return {}
        return {}

    def _is_sentinel_alert_enabled(self, domain: str, site_note: Any = _UNSET) -> bool:
        """判断全局开关与当前单站点配置是否允许发送站点健康预警通知。"""
        if not settings.SITE_SENTINEL_ALERT:
            return False
        if site_note is _UNSET:
            norm_domain = StringUtils.get_url_domain(domain)
            site_info = SiteOper().get_by_domain(norm_domain) if norm_domain else None
            site_note = getattr(site_info, "note", None) if site_info else None
        note_dict = self._parse_site_note_dict(site_note)
        return note_dict.get("sentinel_alert") is not False

    def _record_site_failure(
        self,
        *,
        domain: str,
        site_name: str,
        error_reason: Optional[str],
        count_failure: bool = True,
        site_note: Any = _UNSET,
    ) -> None:
        """记录失败原因，开启或维持熔断，并在开关允许且本轮首次异常时发送告警。"""
        reason = error_reason or "站点请求失败"
        auth_failed = _is_auth_failure_reason(reason)
        alert_enabled = self._is_sentinel_alert_enabled(domain, site_note=site_note)
        should_alert = SiteHealthSentinel.record_failure(
            domain,
            error_reason=reason,
            auth_failed=auth_failed,
            count_failure=count_failure,
            alert_requested=alert_enabled,
        )
        if not alert_enabled or not should_alert:
            return
        status = SiteHealthSentinel.get_status(domain)
        if status["circuit_open"]:
            cooldown_minutes = SiteHealthSentinel.get_cooldown_minutes()
            text = (
                f"站点连续异常，已自动进入 {cooldown_minutes} 分钟熔断保护。\n"
                f"最近异常：{reason}\n预计恢复时间：{status['circuit_until']}"
            )
        else:
            text = f"检测到站点鉴权或访问异常：{reason}\n请检查站点 Cookie、API Key 及访问权限。"
        self.post_message(Notification(
            mtype=NotificationType.SiteMessage,
            title=f"【站点健康预警】{site_name}",
            text=text,
            link=settings.MP_DOMAIN("#/site"),
        ))

    def refresh_userdata(self, site: dict = None) -> Optional[SiteUserData]:
        """
        刷新站点的用户数据
        :param site:  站点
        :return: 用户数据
        """
        if not site:
            return None
        domain = StringUtils.get_url_domain(site.get("domain") or site.get("url"))
        if site.get("public"):
            SiteHealthSentinel.record_success(domain)
            return None
        userdata: SiteUserData = self.run_module("refresh_userdata", site=site)
        site_note = site["note"] if "note" in site else _UNSET
        if userdata is None:
            if site.get("schema"):
                self._record_site_failure(
                    domain=domain,
                    site_name=site.get("name") or domain,
                    error_reason="未获取到站点用户数据",
                    site_note=site_note,
                )
            return None
        if userdata.err_msg:
            self._record_site_failure(
                domain=domain,
                site_name=site.get("name") or domain,
                error_reason=userdata.err_msg,
                site_note=site_note,
            )
            return None
        SiteHealthSentinel.record_success(domain)
        if userdata:
            SiteOper().update_userdata(domain=domain,
                                       name=site.get("name"),
                                       payload=userdata.model_dump())
            # 发送事件
            eventmanager.send_event(EventType.SiteRefreshed, {
                "site_id": site.get("id")
            })
            self._post_site_messages(site=site, userdata=userdata)
            # 低分享率警告
            if userdata.ratio and float(userdata.ratio) < 1 and not bool(
                    re.search(r"(贵宾|VIP?)", userdata.user_level or "", re.IGNORECASE)):
                self.post_message(Notification(
                    mtype=NotificationType.SiteMessage,
                    title=f"【站点分享率低预警】",
                    text=f"站点 {site.get('name')} 分享率 {userdata.ratio}，请注意！",
                    icon=self._site_notification_icon(site),
                ))
        return userdata

    @staticmethod
    def _site_notification_icon(site: dict) -> Optional[str]:
        """生成站点通知的来源图标引用，由支持来源图标的渠道交给客户端解析。"""
        site_id = site.get("id") if isinstance(site, dict) else None
        return f"site:{site_id}" if isinstance(site_id, int) and site_id > 0 else None

    @staticmethod
    def _normalize_http_url(url: Optional[str]) -> Optional[str]:
        """校验并规整外部跳转 URL，仅放行具备有效主机名的 http/https 链接。"""
        if not url:
            return None
        candidate = str(url).strip()
        if not candidate:
            return None
        try:
            parsed = urlsplit(candidate)
        except ValueError:
            return None
        if parsed.scheme.lower() not in {"http", "https"} or not parsed.netloc:
            return None
        return candidate

    @classmethod
    def _build_site_message_buttons(
        cls,
        message_link: Optional[str] = None,
        site_url: Optional[str] = None,
        head: Optional[str] = None,
    ) -> Optional[List[List[dict]]]:
        """为站点消息构造直达跳转按钮，兼容 Telegram Rich Message 与经典内联键盘。"""
        resolved_message_link = cls._normalize_http_url(message_link)
        if resolved_message_link:
            parsed = urlsplit(resolved_message_link)
            path_lower = (parsed.path or "").lower()
            query_lower = (parsed.query or "").lower()
            is_site_root = (
                not parsed.query
                and not parsed.fragment
                and (parsed.path or "") in {"", "/"}
            )
            if is_site_root:
                label = "前往站点"
            elif parsed.fragment and (
                "details.php" in path_lower or str(head or "").strip() == "新评论"
            ):
                label = "查看评论"
            elif "details.php" in path_lower:
                label = "查看种子"
            elif "viewmessage" in query_lower or "messages.php" in path_lower:
                label = "查看消息"
            else:
                label = "查看详情"
            return [[{"text": label, "url": resolved_message_link}]]
        resolved_site_url = cls._normalize_http_url(site_url)
        if resolved_site_url:
            return [[{"text": "前往站点", "url": resolved_site_url}]]
        return None

    def _post_site_messages(self, site: dict, userdata: SiteUserData) -> None:
        """
        发送站点未读消息，并按解析器提供的来源标识做持久化去重。

        :param site: 站点索引配置
        :param userdata: 本次刷新的站点用户数据
        """
        if not userdata.message_unread:
            return
        site_url = site.get("url")
        if not userdata.message_unread_contents:
            self.post_message(Notification(
                mtype=NotificationType.SiteMessage,
                title=f"站点 {site.get('name')} 收到 "
                      f"{userdata.message_unread} 条新消息，请登陆查看",
                link=site_url,
                buttons=self._build_site_message_buttons(site_url=site_url),
                icon=self._site_notification_icon(site),
            ))
            return
        for message in userdata.message_unread_contents:
            head, date, content, *metadata = message
            message_source = metadata[0] if metadata else None
            message_link = metadata[1] if len(metadata) > 1 else None
            if message_source and self.messageoper.exists_by_source(message_source):
                continue
            msg_title = f"【站点 {site.get('name')} 消息】"
            msg_text = f"时间：{date}\n标题：{head}\n内容：\n{content}"
            self.post_message(Notification(
                source=message_source,
                mtype=NotificationType.SiteMessage,
                title=msg_title,
                text=msg_text,
                link=message_link or site_url,
                buttons=self._build_site_message_buttons(
                    message_link=message_link,
                    site_url=site_url,
                    head=head,
                ),
                icon=self._site_notification_icon(site),
            ))

    def refresh_userdatas(
            self,
            progress_callback: Optional[Callable[..., None]] = None,
    ) -> Optional[Dict[str, SiteUserData]]:
        """
        刷新所有站点的用户数据

        :param progress_callback: 定时服务进度更新回调
        """
        any_site_updated = False
        result = {}
        sites = [
            site
            for site in SitesHelper().get_indexers()
            if site.get("is_active") and not site.get("public")
        ]
        total_num = len(sites)
        if progress_callback:
            progress_callback(
                value=0,
                text=f"开始刷新站点数据，共 {total_num} 个站点 ...",
                data={"total": total_num, "finished": 0},
            )
        for index, site in enumerate(sites, start=1):
            if global_vars.is_system_stopped:
                return None
            if progress_callback:
                progress_callback(
                    value=(index - 1) / total_num * 100 if total_num else 100,
                    text=f"正在刷新站点数据（{index}/{total_num}）{site.get('name')} ...",
                    data={
                        "total": total_num,
                        "finished": index - 1,
                        "current": site.get("id"),
                    },
                )
            userdata = self.refresh_userdata(site)
            if userdata:
                any_site_updated = True
                result[site.get("name")] = userdata
            if progress_callback:
                progress_callback(
                    value=index / total_num * 100 if total_num else 100,
                    text=f"站点数据（{index}/{total_num}）刷新完成",
                    data={"total": total_num, "finished": index},
                )
        if any_site_updated:
            eventmanager.send_event(EventType.SiteRefreshed, {
                "site_id": "*"
            })
        if progress_callback:
            progress_callback(value=100, text="站点数据刷新完成")

        return result

    def _resolve_special_site_tester(self, domain: str) -> Optional[Callable]:
        """优先查找热更站点专属测活函数与别名映射，未命中回退内置表。"""
        norm_domain = StringUtils.get_url_domain(domain).lower() if domain else ""
        if not norm_domain:
            return None
        hot_func = SiteResourceRegistry.get_site_test_func(norm_domain)
        if callable(hot_func):
            return hot_func
        alias_target = SiteResourceRegistry.get_special_site_test_aliases().get(norm_domain)
        if alias_target and alias_target in self.special_site_test:
            return self.special_site_test[alias_target]
        return self.special_site_test.get(norm_domain)

    def is_special_site(self, domain: str) -> bool:
        """
        判断是否特殊站点
        """
        return self._resolve_special_site_tester(domain) is not None
    @staticmethod
    def __zhuque_test(site: Site) -> Tuple[bool, str]:
        """
        判断站点是否已经登陆：zhuique
        """
        # 获取token
        token = None
        user_agent = site.ua or settings.USER_AGENT
        res = RequestUtils(
            ua=user_agent,
            cookies=site.cookie,
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15
        ).get_res(url=site.url)
        if res is None:
            return False, "无法打开网站！"
        if res.status_code == 200:
            csrf_token = re.search(r'<meta name="x-csrf-token" content="(.+?)">', res.text)
            if csrf_token:
                token = csrf_token.group(1)
        else:
            return False, f"错误：{res.status_code} {res.reason}"
        if not token:
            return False, "无法获取Token"
        # 调用查询用户信息接口
        user_res = RequestUtils(
            headers={
                'X-CSRF-TOKEN': token,
                "Content-Type": "application/json; charset=utf-8",
                "User-Agent": f"{user_agent}"
            },
            cookies=site.cookie,
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15
        ).get_res(url=f"{site.url}api/user/getInfo")
        if user_res is None:
            return False, "无法打开网站！"
        if user_res.status_code == 200:
            user_info = user_res.json()
            if user_info and user_info.get("data"):
                return True, "连接成功"
            return False, "Cookie已失效"
        else:
            return False, f"错误：{user_res.status_code} {user_res.reason}"

    @staticmethod
    def __mteam_test(site: Site) -> Tuple[bool, str]:
        """
        通过 M-Team 兼容接口验证 API Key（含 Cola）。
        """
        if not site.apikey:
            return False, "请配置站点 API Key"
        user_agent = site.ua or settings.USER_AGENT
        domain = StringUtils.get_url_domain(site.url)
        url = f"https://api.{domain}/api/member/profile"
        headers = {
            "User-Agent": user_agent,
            "Accept": "application/json, text/plain, */*",
            "x-api-key": site.apikey,
        }
        res = RequestUtils(
            headers=headers,
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15
        ).post_res(url=url)
        if res is None:
            return False, "无法打开网站！"
        if res.status_code == 200:
            user_info = res.json() or {}
            if str(user_info.get("code")) == "0" and user_info.get("data"):
                return True, "连接成功"
            return False, user_info.get("message", "鉴权已过期或无效")
        else:
            return False, f"错误：{res.status_code} {res.reason}"

    @staticmethod
    def __sunnypt_test(site: Site) -> Tuple[bool, str]:
        """
        通过 profile 接口测试 SunnyPT API Key 和下载权限

        :param site: SunnyPT 站点配置
        :return: 是否可用及状态信息
        """
        indexer = SitesHelper().get_indexer(site.domain) or {}
        api_url = str(
            indexer.get("api_url") or "https://api.sunnypt.top/api/v1/mp"
        ).rstrip("/")
        res = RequestUtils(
            headers={
                "Accept": "application/json",
                "User-Agent": site.ua or settings.USER_AGENT,
                "X-API-Key": site.apikey,
            },
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15,
        ).get_res(url=f"{api_url}/profile")
        if res is None:
            return False, "无法连接 SunnyPT API 服务"
        if res.status_code != 200:
            return False, f"错误：{res.status_code} {res.reason}"
        try:
            payload = res.json() or {}
        except (TypeError, ValueError):
            return False, "SunnyPT API 响应不是有效 JSON"
        if str(payload.get("code")) != "0" or not isinstance(payload.get("data"), dict):
            return False, payload.get("msg") or "API Key 已过期或无效"
        if payload["data"].get("download_allowed") is False:
            return False, "当前账号没有下载权限"
        return True, "连接成功"

    def __indexer_test(self, site: Site) -> Tuple[bool, str]:
        """通过索引模块调用当前站点协议适配器的 API 连通性测试。"""
        indexer = SitesHelper().get_indexer(site.domain) or {}
        runtime_site = {**indexer, **site.to_dict()}
        result = self.run_module("test_site", site=runtime_site)
        if result is None:
            return False, "当前站点协议不支持 API 连通性测试"
        return result

    def __piggo_test(self, site: Site) -> Tuple[bool, str]:
        """通过猪猪实验室 /me 接口校验长期令牌与账号权限。"""
        return self.__indexer_test(site)

    def __fluxtorrent_test(self, site: Site) -> Tuple[bool, str]:
        """通过 FluxTorrent user.json 校验开放 API 令牌与用户资料。"""
        return self.__indexer_test(site)

    def __colapt_test(self, site: Site) -> Tuple[bool, str]:
        """通过 ColaPT 开放 API /me/stats 校验 API Key 权限与账号身份。"""
        return self.__indexer_test(site)

    def __milkie_test(self, site: Site) -> Tuple[bool, str]:
        """通过 Milkie API 最小查询校验 API Key 有效性。"""
        return self.__indexer_test(site)

    @staticmethod
    def __hdarea_test(site: Site) -> Tuple[bool, str]:
        """
        通过 HDArea API v1 探活接口校验 API Key 与子令牌权限范围

        :param site: HDArea 站点配置
        :return: (是否可用, 状态描述)
        """
        if not site.apikey:
            return False, "请配置站点 API Key"
        base_url = str(site.url or "https://hdarea.club/").rstrip("/")
        res = RequestUtils(
            headers={
                "Accept": "application/json",
                "User-Agent": site.ua or settings.USER_AGENT,
                "X-API-Key": site.apikey.strip(),
            },
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15,
        ).get_res(url=f"{base_url}/api/v1/status")
        if res is None:
            return False, "无法连接 HDArea API 服务"
        try:
            payload = res.json() or {}
        except (TypeError, ValueError):
            payload = {}
        if res.status_code != 200:
            err_msg = payload.get("message") if isinstance(payload, dict) else None
            return False, err_msg or f"错误：{res.status_code} {res.reason}"
        if not isinstance(payload, dict) or str(payload.get("code")) != "0":
            err_msg = payload.get("message") if isinstance(payload, dict) else None
            return False, err_msg or "API Key 已过期或无效"
        auth_user = (payload.get("data") or {}).get("authenticated_user") or {}
        scopes = set(auth_user.get("token_scopes") or [])
        if scopes:
            for required_scope in ("read", "download"):
                if required_scope not in scopes:
                    return False, f"当前 API 令牌缺少 {required_scope} 权限"
        return True, "连接成功"

    @staticmethod
    def __yema_test(site: Site) -> Tuple[bool, str]:
        """
        优先通过 YemaPT 开放 API 验证 AuthKey，未配置 API Key 时兼容旧 Cookie 校验。
        """
        user_agent = site.ua or settings.USER_AGENT
        base_url = str(site.url or "").rstrip("/")
        api_key = str(site.apikey or "").strip()
        if api_key:
            url = f"{base_url}/openApi/user/fetchBasicInfo.json"
            headers = {
                "User-Agent": user_agent,
                "Content-Type": "application/json",
                "Accept": "application/json, text/plain, */*",
                "Authorization": api_key,
            }
            res = RequestUtils(
                headers=headers,
                proxies=settings.PROXY if site.proxy else None,
                timeout=site.timeout or 15,
            ).post_res(url=url, json={})
            if res is None:
                return False, "无法打开网站！"
            if res.status_code != 200:
                return False, f"错误：{res.status_code} {res.reason}"
            try:
                payload = res.json() or {}
            except (TypeError, ValueError):
                return False, "YemaPT API 响应不是有效 JSON"
            if isinstance(payload, dict) and payload.get("success") and isinstance(payload.get("data"), dict):
                return True, "连接成功"
            err_msg = payload.get("errorMessage") if isinstance(payload, dict) else None
            return False, err_msg or "API Key 已过期或无效"
        if not site.cookie:
            return False, "请配置站点 API Key"
        url = f"{base_url}/api/consumer/fetchSelfDetail"
        headers = {
            "User-Agent": user_agent,
            "Content-Type": "application/json",
            "Accept": "application/json, text/plain, */*",
        }
        res = RequestUtils(
            headers=headers,
            cookies=site.cookie,
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15
        ).get_res(url=url)
        if res is None:
            return False, "无法打开网站！"
        if res.status_code == 200:
            try:
                user_info = res.json()
            except (TypeError, ValueError):
                return False, "Cookie已过期"
            if isinstance(user_info, dict) and user_info.get("success"):
                return True, "连接成功"
            return False, "Cookie已过期"
        else:
            return False, f"错误：{res.status_code} {res.reason}"

    def __indexphp_test(self, site: Site) -> Tuple[bool, str]:
        """
        判断站点是否已经登陆：ptlsp/1ptba
        """
        site.url = f"{site.url}index.php"
        return self.__test(site)

    @staticmethod
    def __hddolby_test(site: Site) -> Tuple[bool, str]:
        """
        通过 HDDolby API 验证 API Key 与站点连通性，优先使用资源声明的 api_url。
        """
        api_key = str(site.apikey or "").strip()
        if not api_key:
            return False, "请配置站点 API Key"
        indexer = SitesHelper().get_indexer(site.domain) or {}
        domain = StringUtils.get_url_domain(site.url)
        api_base = str(
            indexer.get("api_url")
            or ("https://www.uhddolby.com/" if domain == "uhddolby.com" else site.url)
        ).rstrip("/")
        url = f"{api_base}/api/v1/user/data" if "/api/" not in api_base else f"{api_base}/user/data"
        headers = {
            "User-Agent": site.ua or settings.USER_AGENT,
            "Content-Type": "application/json",
            "Accept": "application/json, text/plain, */*",
            "x-api-key": api_key,
        }
        res = RequestUtils(
            headers=headers,
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15
        ).get_res(url=url)
        if res is None:
            return False, "无法打开网站！"
        if res.status_code == 200:
            try:
                user_info = res.json()
            except (TypeError, ValueError):
                return False, "HDDolby API 响应不是有效 JSON"
            if isinstance(user_info, dict) and user_info.get("status") == 0:
                return True, "连接成功"
            err_msg = user_info.get("msg") or user_info.get("message") if isinstance(user_info, dict) else None
            return False, err_msg or "APIKEY已过期"
        else:
            return False, f"错误：{res.status_code} {res.reason}"

    @staticmethod
    def __rousi_test(site: Site) -> Tuple[bool, str]:
        """
        通过 RousiPro API 验证 API Key 与站点连通性。
        """
        api_key = str(site.apikey or "").strip()
        if not api_key:
            return False, "请配置站点 API Key"
        url = f"https://{StringUtils.get_url_domain(site.url)}/api/v1/profile"
        headers = {
            "User-Agent": site.ua or settings.USER_AGENT,
            "Content-Type": "application/json",
            "Accept": "application/json",
            "Authorization": f"Bearer {api_key}",
        }
        res = RequestUtils(
            headers=headers,
            proxies=settings.PROXY if site.proxy else None,
            timeout=site.timeout or 15
        ).get_res(url=url)
        if res is None:
            return False, "无法打开网站！"
        if res.status_code == 200:
            try:
                user_info = res.json()
            except (TypeError, ValueError):
                return False, "RousiPro API 响应不是有效 JSON"
            if isinstance(user_info, dict) and user_info.get("code") == 0:
                return True, "连接成功"
            err_msg = user_info.get("message") or user_info.get("msg") if isinstance(user_info, dict) else None
            return False, err_msg or "APIKEY已过期"
        else:
            return False, f"错误：{res.status_code} {res.reason}"

    @staticmethod
    def __parse_favicon(
        url: str,
        cookie: str,
        ua: str,
        api_only: bool = False,
        proxies: Optional[dict] = None,
    ) -> Tuple[Optional[str], Optional[str]]:
        """
        解析站点 favicon 并返回图标地址及 Base64 内容；首页受限或自定义图标失效时继续回退尝试默认 favicon.ico

        :param url: 站点地址
        :param cookie: 站点 Cookie
        :param ua: User-Agent
        :param api_only: 是否为无浏览器 Cookie 的纯 API 模式站点
        :param proxies: 站点代理配置
        :return: (图标 URL, 图标 Base64 内容)
        """
        default_favicon_url = urljoin(url, "/favicon.ico") if url.startswith("http") else urljoin(url, "favicon.ico")
        candidate_urls: List[str] = []
        res = RequestUtils(cookies=cookie, timeout=30, ua=ua, proxies=proxies).get_res(url=url)
        html = etree.HTML(res.text) if res and res.text else None
        if not res and not api_only:
            logger.debug(f"获取站点首页失败，继续尝试默认图标地址：{default_favicon_url}")
        try:
            if html is not None and StringUtils.is_valid_html_element(html):
                fav_link = html.xpath(
                    '//head/link[contains(translate(@rel, "ICON", "icon"), "icon")]/@href'
                )
                if fav_link:
                    parsed_url = urljoin(url, fav_link[0])
                    if parsed_url:
                        candidate_urls.append(parsed_url)
            if default_favicon_url not in candidate_urls:
                candidate_urls.append(default_favicon_url)

            saw_html = False
            for favicon_url in candidate_urls:
                icon_res = RequestUtils(
                    cookies=cookie, timeout=15, ua=ua, proxies=proxies
                ).get_res(url=favicon_url)
                if (
                    not icon_res
                    or getattr(icon_res, "status_code", None) != 200
                    or not icon_res.content
                ):
                    continue
                content = icon_res.content
                valid_image, is_html = _is_valid_icon_payload(
                    content, getattr(icon_res, "headers", None)
                )
                if is_html:
                    saw_html = True
                    continue
                if not valid_image:
                    logger.warning(f"站点图标响应非有效图像内容，已忽略：{favicon_url}")
                    continue
                if (
                    len(content) > 22
                    and content[:6] == b"\x00\x00\x01\x00\x01\x00"
                    and content[22:30] == b"\x89PNG\r\n\x1a\n"
                ):
                    content = content[22:]
                return favicon_url, base64.b64encode(content).decode()

            primary_url = candidate_urls[0]
            if saw_html:
                if api_only:
                    logger.info(f"站点 {url} 图标路径返回网页内容，跳过纯 API 模式图标抓取")
                    return None, None
                logger.warning(f"站点图标响应为 HTML 页面，已忽略：{primary_url}")
                return primary_url, None
            if api_only:
                logger.info(f"站点 {url} 使用纯 API 模式且图标受访问防护，跳过图标抓取")
                return None, None
            logger.error(f"获取站点图标失败：{primary_url}")
            return primary_url, None
        finally:
            if html is not None:
                del html

    def sync_cookies(
            self,
            manual: bool = False,
            progress_callback: Optional[Callable[..., None]] = None,
    ) -> Tuple[bool, str]:
        """
        通过CookieCloud同步站点Cookie

        :param manual: 是否手动同步
        :param progress_callback: 定时服务进度更新回调
        """

        def __indexer_domain(inx: dict, sub_domain: str) -> str:
            """
            根据主域名获取索引器地址
            """
            if StringUtils.get_url_domain(inx.get("domain")) == sub_domain:
                return inx.get("domain")
            for ext_d in inx.get("ext_domains", []):
                if StringUtils.get_url_domain(ext_d) == sub_domain:
                    return ext_d
            return sub_domain

        logger.info("开始同步CookieCloud站点 ...")
        if progress_callback:
            progress_callback(value=0, text="开始下载 CookieCloud 数据 ...")
        cookies, msg = CookieCloudHelper().download()
        if not cookies:
            logger.error(f"CookieCloud同步失败：{msg}")
            if progress_callback:
                progress_callback(value=100, text=f"CookieCloud同步失败：{msg}")
            if manual:
                self.messagehelper.put(msg, title="CookieCloud同步失败", role="system")
            return False, msg
        # 保存Cookie或新增站点
        _update_count = 0
        _add_count = 0
        _fail_count = 0
        siteshelper = SitesHelper()
        siteoper = SiteOper()
        rsshelper = RssHelper()
        total_num = len(cookies)
        for index, (domain, cookie) in enumerate(cookies.items(), start=1):
            # 检查系统是否停止
            if global_vars.is_system_stopped:
                logger.info("系统正在停止，中断CookieCloud同步")
                return False, "系统正在停止，同步被中断"
            if progress_callback:
                progress_callback(
                    value=(index - 1) / total_num * 100 if total_num else 100,
                    text=f"正在同步 CookieCloud 站点（{index}/{total_num}）{domain} ...",
                    data={
                        "total": total_num,
                        "finished": index - 1,
                        "current": domain,
                    },
                )

            # 索引器信息
            indexer = siteshelper.get_indexer(domain)
            # 数据库的站点信息
            site_info = siteoper.get_by_domain(domain)
            if site_info and site_info.is_active:
                # 站点已存在，检查站点连通性
                status, msg = self.test(domain)
                # 更新站点Cookie
                if status:
                    logger.info(f"站点【{site_info.name}】连通性正常，不同步CookieCloud数据")
                    # 更新站点rss地址
                    if not site_info.public and not site_info.rss:
                        # 自动生成rss地址
                        rss_url, errmsg = rsshelper.get_rss_link(
                            url=site_info.url,
                            cookie=cookie,
                            ua=site_info.ua or settings.USER_AGENT,
                            proxy=True if site_info.proxy else False,
                            timeout=site_info.timeout or 15,
                            apikey=site_info.apikey,
                        )
                        if rss_url:
                            logger.info(f"更新站点 {domain} RSS地址 ...")
                            siteoper.update_rss(domain=domain, rss=rss_url)
                        else:
                            logger.warn(errmsg)
                    continue
                if (cookie or "").strip() == (site_info.cookie or "").strip():
                    logger.info(f"站点 {domain} Cookie 未发生变化，跳过重复同步")
                    continue
                # 更新站点Cookie
                logger.info(f"更新站点 {domain} Cookie ...")
                siteoper.update_cookie(domain=domain, cookies=cookie)
                _update_count += 1
            elif indexer:
                if settings.COOKIECLOUD_BLACKLIST and any(
                        StringUtils.get_url_domain(domain) == StringUtils.get_url_domain(black_domain) for black_domain
                        in str(settings.COOKIECLOUD_BLACKLIST).split(",")):
                    logger.warn(f"站点 {domain} 已在黑名单中，不添加站点")
                    continue
                # 新增站点
                domain_url = __indexer_domain(inx=indexer, sub_domain=domain)
                proxy = False
                site_ua = (site_info.ua or settings.USER_AGENT) if site_info else settings.USER_AGENT
                res = RequestUtils(cookies=cookie,
                                   ua=site_ua
                                   ).get_res(url=domain_url)
                if res and res.status_code in [200, 500, 403]:
                    content = res.text
                    if not indexer.get("public") and not SiteUtils.is_logged_in(content):
                        _fail_count += 1
                        if under_challenge(content):
                            logger.warn(f"站点 {indexer.get('name')} 被Cloudflare防护，无法登录，无法添加站点")
                            continue
                        logger.warn(
                            f"站点 {indexer.get('name')} 登录失败，没有该站点账号或Cookie已失效，无法添加站点")
                        continue
                elif res is not None:
                    _fail_count += 1
                    logger.warn(f"站点 {indexer.get('name')} 连接状态码：{res.status_code}，无法添加站点")
                    continue
                else:
                    if not settings.PROXY_HOST:
                        _fail_count += 1
                        logger.warn(f"站点 {indexer.get('name')} 连接失败，无法添加站点")
                        continue
                    else:
                        # 如果配置了代理，尝试通过代理重试
                        logger.info(f"站点 {indexer.get('name')} 初次连接失败，尝试通过代理重试...")
                        proxy = True
                        res = RequestUtils(cookies=cookie,
                                           ua=site_ua,
                                           proxies=settings.PROXY
                                           ).get_res(url=domain_url)
                        if res and res.status_code in [200, 500, 403]:
                            if not indexer.get("public") and not SiteUtils.is_logged_in(res.text):
                                logger.warn(f"站点 {indexer.get('name')} 登录失败，即使通过代理，无法添加站点")
                                _fail_count += 1
                                continue
                            logger.info(f"站点 {indexer.get('name')} 通过代理连接成功")
                        else:
                            logger.warn(f"站点 {indexer.get('name')} 通过代理连接失败，无法添加站点")
                            _fail_count += 1
                            continue

                # 获取rss地址
                rss_url = None
                if not indexer.get("public") and domain_url:
                    # 自动生成rss地址
                    rss_url, errmsg = rsshelper.get_rss_link(url=domain_url,
                                                             cookie=cookie,
                                                             ua=site_ua,
                                                             proxy=proxy)
                    if errmsg:
                        logger.warn(errmsg)
                if site_info:
                    logger.info(f"更新停用站点 {site_info.name} Cookie ...")
                    siteoper.update(site_info.id, {
                        "cookie": cookie,
                        "rss": rss_url,
                        "proxy": 1 if proxy else 0,
                    })
                    _update_count += 1
                else:
                    # 插入数据库
                    logger.info(f"新增站点 {indexer.get('name')} ...")
                    siteoper.add(name=indexer.get("name"),
                                 url=domain_url,
                                 domain=domain,
                                 cookie=cookie,
                                 rss=rss_url,
                                 proxy=1 if proxy else 0,
                                 public=1 if indexer.get("public") else 0)
                    _add_count += 1

            # 通知站点更新
            if indexer:
                eventmanager.send_event(EventType.SiteUpdated, {
                    "domain": domain,
                })
            if progress_callback:
                progress_callback(
                    value=index / total_num * 100 if total_num else 100,
                    text=f"CookieCloud 站点（{index}/{total_num}）同步完成",
                    data={"total": total_num, "finished": index},
                )
        # 处理完成
        ret_msg = f"更新了{_update_count}个站点，新增了{_add_count}个站点"
        if _fail_count > 0:
            ret_msg += f"，{_fail_count}个站点添加失败，下次同步时将重试，也可以手动添加"
        if manual:
            self.messagehelper.put(ret_msg, title="CookieCloud同步成功", role="system")
        logger.info(f"CookieCloud同步成功：{ret_msg}")
        if progress_callback:
            progress_callback(value=100, text=f"CookieCloud同步成功：{ret_msg}")
        return True, ret_msg

    @eventmanager.register(EventType.SiteUpdated)
    def reset_site_health(self, event: Event):
        """用户更新站点连接凭据后立即清除旧熔断与告警状态。"""
        if not event:
            return
        event_data = event.event_data or {}
        if event_data.get("credentials_changed", True) is False:
            return
        domain = event_data.get("domain")
        if domain:
            SiteHealthSentinel.record_success(domain)

    @staticmethod
    def clear_site_icon_cooldown(domain: Optional[str] = None) -> None:
        """
        清除站点图标按需补抓的失败冷却记录

        :param domain: 指定站点域名；为空时清空全部冷却记录
        """
        with _icon_fetch_lock:
            if not domain:
                _icon_fetch_cooldown.clear()
                return
            norm_domain = StringUtils.get_url_domain(domain) if str(domain).startswith("http") else domain
            _icon_fetch_cooldown.pop(norm_domain, None)

    def cache_site_icon_by_domain(self, domain: str) -> Optional[str]:
        """
        按站点域名抓取并持久化站点图标

        :param domain: 站点域名或 URL
        :return: 成功缓存或已存在时返回图标 Base64/URL，否则返回 None
        """
        if not domain:
            return None
        if str(domain).startswith("http"):
            domain = StringUtils.get_url_domain(domain)
        siteoper = SiteOper()
        siteshelper = SitesHelper()
        siteinfo = siteoper.get_by_domain(domain)
        if not siteinfo:
            logger.warn(f"未维护站点 {domain} 信息！")
            return None
        cookie = siteinfo.cookie
        indexer = siteshelper.get_indexer(domain) or {}
        target_url = getattr(siteinfo, "url", None) or indexer.get("domain")
        if not indexer and not target_url:
            logger.warn(f"站点 {domain} 索引器不存在！")
            return None
        site_name = indexer.get("name") or getattr(siteinfo, "name", None) or domain
        api_only = bool((siteinfo.apikey or siteinfo.token) and not cookie)
        if api_only:
            existing_icon = siteoper.get_icon_by_domain(domain)
            if existing_icon and existing_icon.base64:
                logger.debug(f"站点 {site_name} 已有缓存图标，纯 API 模式下保留现有图标")
                return existing_icon.base64
        proxies = settings.PROXY if getattr(siteinfo, "proxy", None) else None
        logger.info(f"开始缓存站点 {site_name} 图标 ...")
        icon_url, icon_base64 = self.__parse_favicon(
            url=target_url,
            cookie=cookie,
            ua=siteinfo.ua or settings.USER_AGENT,
            api_only=api_only,
            proxies=proxies,
        )
        if icon_url:
            siteoper.update_icon(
                name=site_name,
                domain=domain,
                icon_url=icon_url,
                icon_base64=icon_base64,
            )
            logger.info(f"缓存站点 {site_name} 图标成功")
            cached = siteoper.get_icon_by_domain(domain)
            if cached:
                return cached.base64 if cached.base64 else cached.url
            return icon_url
        if not api_only:
            logger.warn(f"缓存站点 {site_name} 图标失败")
        return None

    def ensure_site_icon(self, domain: str) -> Optional[str]:
        """
        读取站点图标；若缺少 Base64 缓存则按域名 Single-flight 补抓一次，仅抓取失败后写入冷却负缓存

        :param domain: 站点域名
        :return: 站点图标 Base64 或回退 URL，不存在时返回 None
        """
        if not domain:
            return None
        norm_domain = StringUtils.get_url_domain(domain) if str(domain).startswith("http") else domain
        siteoper = SiteOper()
        existing = siteoper.get_icon_by_domain(norm_domain)
        if existing and existing.base64:
            return existing.base64

        now = time.monotonic()
        inflight_event: Optional[threading.Event] = None
        is_leader = False
        with _icon_fetch_lock:
            current_inflight = _icon_inflight.get(norm_domain)
            if current_inflight is not None:
                inflight_event = current_inflight
            else:
                cooldown_until = _icon_fetch_cooldown.get(norm_domain, 0.0)
                if cooldown_until > now:
                    return existing.url if existing and existing.url else None
                inflight_event = threading.Event()
                _icon_inflight[norm_domain] = inflight_event
                is_leader = True

        if not is_leader:
            if inflight_event is not None:
                inflight_event.wait(timeout=_ICON_INFLIGHT_WAIT_SECONDS)
            updated = SiteOper().get_icon_by_domain(norm_domain)
            if updated and updated.base64:
                return updated.base64
            if updated and updated.url:
                return updated.url
            return existing.url if existing and existing.url else None

        updated = None
        try:
            self.cache_site_icon_by_domain(norm_domain)
            updated = SiteOper().get_icon_by_domain(norm_domain)
            with _icon_fetch_lock:
                if updated and updated.base64:
                    _icon_fetch_cooldown.pop(norm_domain, None)
                else:
                    _icon_fetch_cooldown[norm_domain] = (
                        time.monotonic() + _ICON_FETCH_COOLDOWN_SECONDS
                    )
        except Exception:
            with _icon_fetch_lock:
                _icon_fetch_cooldown[norm_domain] = (
                    time.monotonic() + _ICON_FETCH_COOLDOWN_SECONDS
                )
            raise
        finally:
            with _icon_fetch_lock:
                if _icon_inflight.get(norm_domain) is inflight_event:
                    _icon_inflight.pop(norm_domain, None)
                if inflight_event is not None:
                    inflight_event.set()

        if updated and updated.base64:
            return updated.base64
        if updated and updated.url:
            return updated.url
        return existing.url if existing and existing.url else None

    @eventmanager.register(EventType.SiteUpdated)
    def cache_site_icon(self, event: Event):
        """
        响应站点更新事件并刷新站点图标缓存
        """
        if not event:
            return
        event_data = event.event_data or {}
        domain = event_data.get("domain")
        if not domain:
            return
        self.clear_site_icon_cooldown(domain)
        self.cache_site_icon_by_domain(domain)

    @eventmanager.register(EventType.SiteUpdated)
    def clear_site_data(self, event: Event):
        """
        清理站点数据
        """
        if not event:
            return
        event_data = event.event_data or {}
        # 主域名
        domain = event_data.get("domain")
        if not domain:
            return
        # 获取主域名中间那段
        domain_host = StringUtils.get_url_host(domain)
        # 查询以"site.domain_host"开头的配置项，并清除
        systemconfig = SystemConfigOper()
        site_keys = systemconfig.all().keys()
        for key in site_keys:
            if key.startswith(f"site.{domain_host}"):
                logger.info(f"清理站点配置：{key}")
                systemconfig.delete(key)

    @eventmanager.register(EventType.SiteUpdated)
    def cache_site_userdata(self, event: Event):
        """
        缓存站点用户数据
        """
        if not event:
            return
        event_data = event.event_data or {}
        # 主域名
        domain = event_data.get("domain")
        if not domain:
            return
        if str(domain).startswith("http"):
            domain = StringUtils.get_url_domain(domain)
        indexer = SitesHelper().get_indexer(domain)
        if not indexer or indexer.get("public"):
            return
        # 刷新站点用户数据
        self.refresh_userdata(site=indexer) or {}

    def test(self, url: str) -> Tuple[bool, str]:
        """
        测试站点是否可用
        :param url: 站点域名
        :return: (是否可用, 错误信息)
        """
        # 检查域名是否可用
        domain = StringUtils.get_url_domain(url)
        siteoper = SiteOper()
        site_info = siteoper.get_by_domain(domain)
        if not site_info:
            message = f"站点【{url}】不存在"
            self._record_site_failure(domain=domain, site_name=domain, error_reason=message)
            return False, message

        # 模拟登录
        try:
            # 开始记时
            start_time = datetime.now()
            # 特殊站点测试
            special_tester = self._resolve_special_site_tester(domain)
            if special_tester:
                state, message = special_tester(site_info)
            else:
                # 通用站点测试
                state, message = self.__test(site_info)
            # 统计
            seconds = (datetime.now() - start_time).seconds
            if state:
                siteoper.success(domain=domain, seconds=seconds)
                SiteHealthSentinel.record_success(domain)
            else:
                siteoper.fail(domain)
                self._record_site_failure(
                    domain=domain,
                    site_name=site_info.name or domain,
                    error_reason=message,
                    count_failure=False,
                    site_note=getattr(site_info, "note", None),
                )
            return state, message
        except Exception as e:
            message = f"{str(e)}！"
            self._record_site_failure(
                domain=domain,
                site_name=site_info.name or domain,
                error_reason=message,
                site_note=getattr(site_info, "note", None),
            )
            return False, message

    @staticmethod
    def __test(site_info: Site) -> Tuple[bool, str]:
        """
        通用站点测试
        """
        site_url = site_info.url
        site_cookie = site_info.cookie
        ua = (site_info.ua or "").strip() or settings.USER_AGENT
        if ua and not is_valid_http_header_value(ua):
            logger.warning(
                f"站点【{site_info.name}】请求头 User-Agent 包含非法字符，无法发起连通性测试"
            )
            return False, "站点浏览器标识(UA)包含非法字符，请检查配置！"
        render = site_info.render
        public = site_info.public
        proxies = settings.PROXY if site_info.proxy else None
        proxy_server = settings.PROXY_SERVER if site_info.proxy else None
        timeout = site_info.timeout or 60

        # 访问链接
        if render:
            page_source = PlaywrightHelper().get_page_source(url=site_url,
                                                             cookies=site_cookie,
                                                             ua=ua,
                                                             proxies=proxy_server,
                                                             timeout=timeout)
            if not public and not SiteUtils.is_logged_in(page_source):
                if under_challenge(page_source):
                    return False, f"无法通过Cloudflare！"
                return False, f"仿真登录失败，Cookie已失效！"
        else:
            res = RequestUtils(cookies=site_cookie,
                               ua=ua,
                               proxies=proxies,
                               timeout=timeout
                               ).get_res(url=site_url)
            # 判断登录状态
            if res and res.status_code in [200, 500, 403]:
                content = res.text
                if not public and not SiteUtils.is_logged_in(content):
                    if under_challenge(content):
                        msg = "站点被Cloudflare防护，请打开站点浏览器仿真"
                    elif res.status_code == 200:
                        msg = "Cookie已失效"
                    else:
                        msg = f"错误：{res.status_code} {res.reason}"
                    return False, f"{msg}！"
                elif public and res.status_code != 200:
                    return False, f"错误：{res.status_code} {res.reason}！"
            elif res is not None:
                return False, f"错误：{res.status_code} {res.reason}！"
            else:
                return False, f"无法打开网站！"
        return True, "连接成功"

    def remote_list(
            self,
            arg_str: str = "",
            channel: MessageChannel = None,
            userid: Union[str, int] = None,
            source: Optional[str] = None,
    ):
        """
        /sites 统一入口。
        """
        request = site_interaction_manager.create_or_replace(
            user_id=userid,
            command="/sites",
            channel=channel,
            source=source,
            username=None,
        )
        normalized_arg = (arg_str or "").strip()
        if normalized_arg and self.handle_text_interaction(
                channel=channel,
                source=source,
                userid=userid,
                username="",
                text=normalized_arg,
        ):
            return
        self._render_site_interaction(
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username="",
        )

    @staticmethod
    def parse_callback(callback_data: str) -> Optional[Tuple[str, str]]:
        """
        解析 /sites 按钮回调。
        """
        if not callback_data.startswith("sites:"):
            return None
        parts = callback_data.split(":", 2)
        if len(parts) < 3 or not parts[1] or not parts[2]:
            return None
        return parts[1], parts[2]

    def handle_callback_interaction(
            self,
            callback_data: str,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
            original_message_id: Optional[Union[str, int]] = None,
            original_chat_id: Optional[str] = None,
    ) -> bool:
        """
        处理 /sites 按钮交互。
        """
        parsed = self.parse_callback(callback_data)
        if not parsed:
            return False

        request_id, action = parsed
        request = site_interaction_manager.get_by_id(request_id, userid)
        if not request:
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="站点交互已失效，请重新发送 /sites",
                )
            )
            return True

        request.channel = channel
        request.source = source
        request.username = username

        if action == "close":
            site_interaction_manager.remove(request.request_id)
            update_or_post_message(
                chain=self,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="站点管理",
                text="站点交互已结束",
                original_message_id=original_message_id,
                original_chat_id=original_chat_id,
            )
            return True

        notice: Optional[str] = None
        action_name, _, action_arg = action.partition(":")
        if action_name in {"detail", "toggle", "item-cookie"}:
            if not action_arg.isdigit():
                notice = "无效的站点编号，列表已刷新"
            else:
                site_id = int(action_arg)
                siteoper = SiteOper()
                site = siteoper.get(site_id)
                if not site:
                    notice = f"未找到站点 #{site_id}，列表已刷新"
                elif action_name == "detail":
                    request.awaiting_input = None
                    self._render_site_detail(
                        request=request,
                        site=site,
                        channel=channel,
                        source=source,
                        userid=userid,
                        username=username,
                        original_message_id=original_message_id,
                        original_chat_id=original_chat_id,
                    )
                    return True
                elif action_name == "toggle":
                    request.awaiting_input = None
                    next_active = not bool(site.is_active)
                    siteoper.update(site_id, {"is_active": next_active})
                    latest = siteoper.get(site_id) or site
                    toggle_notice = (
                        f"🟢 已启用站点：{site.name}"
                        if next_active
                        else f"🔴 已禁用站点：{site.name}"
                    )
                    self._render_site_detail(
                        request=request,
                        site=latest,
                        channel=channel,
                        source=source,
                        userid=userid,
                        username=username,
                        original_message_id=original_message_id,
                        original_chat_id=original_chat_id,
                        notice=toggle_notice,
                    )
                    return True
                elif action_name == "item-cookie":
                    request.awaiting_input = f"cookie:{site_id}"
                    self._render_site_detail(
                        request=request,
                        site=site,
                        channel=channel,
                        source=source,
                        userid=userid,
                        username=username,
                        original_message_id=original_message_id,
                        original_chat_id=original_chat_id,
                        notice="⌨️ 请直接回复：<username> <password> [2fa_code/secret]，或输入 取消 返回。",
                    )
                    return True
        elif action == "page-prev":
            request.page = max(0, request.page - 1)
            request.awaiting_input = None
        elif action == "page-next":
            request.page += 1
            request.awaiting_input = None
        elif action in {"cookie", "enable", "disable"}:
            request.awaiting_input = action
        elif action in {"refresh", "back"}:
            request.awaiting_input = None

        self._render_site_interaction(
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
            notice=notice,
        )
        return True

    def handle_text_interaction(
            self,
            channel: MessageChannel,
            source: str,
            userid: Union[str, int],
            username: str,
            text: str,
    ) -> bool:
        """
        处理 /sites 文本补充输入。
        """
        request = site_interaction_manager.get_by_user(userid)
        if not request:
            return False

        request.channel = channel
        request.source = source
        request.username = username

        normalized = (text or "").strip()
        lowered = normalized.lower()

        if lowered in {"退出", "关闭", "q", "quit", "exit"}:
            site_interaction_manager.remove(request.request_id)
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="站点交互已结束",
                    save_history=False,
                )
            )
            return True

        if lowered in {"取消", "cancel", "返回", "back"}:
            request.awaiting_input = None
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"刷新", "refresh", "列表", "list"}:
            request.awaiting_input = None
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"p", "prev", "上一页"}:
            request.awaiting_input = None
            request.page = max(0, request.page - 1)
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if lowered in {"n", "next", "下一页"}:
            request.awaiting_input = None
            request.page += 1
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        cookie_match = re.match(
            r"^(?:cookie|更新cookie|更新\s*cookie)\s+(.+)$",
            normalized,
            re.IGNORECASE,
        )
        enable_match = re.match(r"^(?:启用|enable)\s+(.+)$", normalized, re.IGNORECASE)
        disable_match = re.match(
            r"^(?:禁用|disable)\s+(.+)$", normalized, re.IGNORECASE
        )

        if request.awaiting_input and request.awaiting_input.startswith("cookie:"):
            target_site_id = request.awaiting_input.split(":", 1)[1]
            cookie_input = (
                normalized
                if re.match(r"^\d+\s+", normalized)
                else f"{target_site_id} {normalized}"
            )
            success, message = self._update_site_cookie_from_input(cookie_input)
            request.awaiting_input = None
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                notice=message,
            )
            return True

        if request.awaiting_input == "cookie":
            success, message = self._update_site_cookie_from_input(normalized)
            request.awaiting_input = None
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if request.awaiting_input == "enable":
            success, message = self._set_sites_enabled(normalized, enabled=True)
            request.awaiting_input = None
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if request.awaiting_input == "disable":
            success, message = self._set_sites_enabled(normalized, enabled=False)
            request.awaiting_input = None
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if cookie_match:
            success, message = self._update_site_cookie_from_input(cookie_match.group(1))
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if enable_match:
            success, message = self._set_sites_enabled(enable_match.group(1), enabled=True)
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        if disable_match:
            success, message = self._set_sites_enabled(
                disable_match.group(1), enabled=False
            )
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title=message,
                )
            )
            self._render_site_interaction(
                request=request,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
            )
            return True

        self.post_message(
            Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title=self._site_usage_hint(request.awaiting_input),
            )
        )
        return True

    def _render_site_detail(
            self,
            request,
            site: Site,
            channel: MessageChannel,
            source: Optional[str],
            userid: Union[str, int],
            username: Optional[str],
            original_message_id: Optional[Union[str, int]] = None,
            original_chat_id: Optional[str] = None,
            notice: Optional[str] = None,
    ) -> None:
        """原地渲染单个站点的 Rich Message 详情卡与快捷启停按钮。"""
        is_telegram_rich = (
            channel == MessageChannel.Telegram
            and is_telegram_rich_enabled(source=source)
        )
        domain = site.domain or StringUtils.get_url_domain(site.url or "") or "-"
        status_label = "已启用" if site.is_active else "已禁用"
        cookie_label = "已配置" if site.cookie else "未配置"
        render_label = "开启" if site.render else "关闭"
        if is_telegram_rich:
            blocks: List[str] = []
            if notice:
                blocks.append(f"<p><b>{html_utils.escape(notice)}</b></p>")
                blocks.append("<hr/>")
            rows = [
                ("编号", f"<code>{site.id}</code>"),
                ("状态", f"<b>{status_label}</b>"),
                ("Cookie", cookie_label),
                ("仿真渲染", render_label),
                ("域名", f"<code>{html_utils.escape(str(domain))}</code>"),
            ]
            rows_html = "".join(
                f"<tr><td><b>{label}</b></td><td>{val}</td></tr>"
                for label, val in rows
            )
            blocks.append(f'<table striped compact>{rows_html}</table>')
            text = "\n".join(blocks)
            parse_mode: Optional[str] = "HTML"
        else:
            parts = [notice] if notice else []
            parts.append(
                f"ID：{site.id} | 状态：{status_label} | Cookie：{cookie_label} | 域名：{domain}"
            )
            text = "\n\n".join(parts)
            parse_mode = None

        buttons = None
        if supports_interaction_buttons(channel):
            toggle_btn = (
                {
                    "text": "禁用站点",
                    "callback_data": f"sites:{request.request_id}:toggle:{site.id}",
                    "style": "danger",
                }
                if site.is_active
                else {
                    "text": "启用站点",
                    "callback_data": f"sites:{request.request_id}:toggle:{site.id}",
                    "style": "primary",
                }
            )
            buttons = [
                [
                    {
                        "text": "更新 Cookie",
                        "callback_data": f"sites:{request.request_id}:item-cookie:{site.id}",
                        "style": "primary" if site.is_active else "",
                    },
                    toggle_btn,
                ],
                [
                    {
                        "text": "返回列表",
                        "callback_data": f"sites:{request.request_id}:back",
                    },
                    {
                        "text": "关闭",
                        "callback_data": f"sites:{request.request_id}:close",
                    },
                ],
            ]

        update_or_post_message(
            chain=self,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title=str(site.name or "站点详情"),
            text=text,
            buttons=buttons,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
            parse_mode=parse_mode,
        )

    def _render_site_interaction(
            self,
            request,
            channel: MessageChannel,
            source: Optional[str],
            userid: Union[str, int],
            username: Optional[str],
            original_message_id: Optional[Union[str, int]] = None,
            original_chat_id: Optional[str] = None,
            notice: Optional[str] = None,
    ) -> None:
        """
        渲染 /sites 当前页面。
        """
        site_list = SiteOper().list()
        page_size = self._button_page_size if supports_interaction_buttons(channel) else self._text_page_size
        page_sites, page, total_pages = page_items(site_list, request.page, page_size)
        request.page = page

        is_telegram_rich = (
            channel == MessageChannel.Telegram
            and supports_interaction_buttons(channel)
            and is_telegram_rich_enabled(source=source)
        )
        parse_mode: Optional[str] = "HTML" if is_telegram_rich else None

        if site_list:
            if is_telegram_rich:
                sections: List[str] = []
                if notice:
                    sections.append(f"<p><b>{html_utils.escape(notice)}</b></p>")
                prompt_text = self._site_prompt(request.awaiting_input)
                if prompt_text:
                    sections.append(
                        f"<p>🧭 <b>{html_utils.escape(prompt_text)}</b><br>"
                        f"{html_utils.escape(self._site_usage_hint(request.awaiting_input).replace('`', ''))}</p>"
                    )
                if sections:
                    sections.append("<hr/>")
                sections.append(
                    self._format_site_list_html(page_sites, request_id=request.request_id)
                )
                footer_suffix = " · 点击站点名可管理" if request.request_id else ""
                sections.append(
                    f"<footer>第 {page + 1} / {total_pages} 页 · 共 {len(site_list)} 个站点{footer_suffix}</footer>"
                )
                text = "\n".join(sections)
            else:
                body = self._format_site_list(page_sites, channel=channel)
                footer = [
                    notice or "",
                    f"第 {page + 1}/{total_pages} 页，共 {len(site_list)} 个站点",
                    self._site_prompt(request.awaiting_input),
                    self._site_usage_hint(request.awaiting_input),
                ]
                text = "\n\n".join([body, *[line for line in footer if line]])
        else:
            if is_telegram_rich:
                text = "<p>当前没有任何站点。</p>"
            else:
                text = "当前没有任何站点。\n\n输入 `退出` 结束交互。"

        buttons = None
        if supports_interaction_buttons(channel):
            buttons = build_navigation_buttons(
                "sites",
                request,
                page,
                total_pages,
                refresh_action="refresh",
            )
            buttons.extend(
                [
                    [
                        {
                            "text": "更新 Cookie",
                            "callback_data": f"sites:{request.request_id}:cookie",
                            "style": "primary",
                        },
                        {
                            "text": "启用站点",
                            "callback_data": f"sites:{request.request_id}:enable",
                        },
                        {
                            "text": "禁用站点",
                            "callback_data": f"sites:{request.request_id}:disable",
                            "style": "danger",
                        },
                    ],
                    [
                        {
                            "text": "刷新列表",
                            "callback_data": f"sites:{request.request_id}:refresh",
                        },
                        {
                            "text": "关闭",
                            "callback_data": f"sites:{request.request_id}:close",
                        },
                    ],
                ]
            )

        update_or_post_message(
            chain=self,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="站点管理",
            text=text,
            buttons=buttons,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
            parse_mode=parse_mode,
        )

    @staticmethod
    def _format_site_list_html(
            site_list: List[Site],
            request_id: Optional[str] = None,
    ) -> str:
        """构造 Telegram 官方 Rich Message 原生表格（站点名称直接可点管理）。"""
        rows = [
            '<tr><th align="center">ID</th><th align="left">站点</th>'
            '<th align="center">状态</th><th align="center">Cookie</th></tr>'
        ]
        for site in site_list:
            name = html_utils.escape(str(site.name or "-"))
            domain = html_utils.escape(
                str(site.domain or StringUtils.get_url_domain(site.url or "") or "")
            )
            if request_id:
                cb = html_utils.escape(f"sites:{request_id}:detail:{site.id}")
                name_part = f'<tg-button type="callback_data" style="link" data="{cb}">{name}</tg-button>'
            else:
                name_part = f"<b>{name}</b>"
            site_cell = name_part + (f" <code>{domain}</code>" if domain else "")
            status = "启用" if site.is_active else "禁用"
            cookie = "已配置" if site.cookie else "未配置"
            rows.append(
                f'<tr><td align="center"><code>{site.id}</code></td>'
                f'<td align="left">{site_cell}</td>'
                f'<td align="center">{status}</td>'
                f'<td align="center">{cookie}</td></tr>'
            )
        return f'<table bordered striped compact>{"".join(rows)}</table>'

    @staticmethod
    def _format_site_list(
            site_list: List[Site], channel: Optional[MessageChannel]
    ) -> str:
        """
        根据渠道能力格式化站点列表。
        """
        if supports_markdown(channel):
            rows = [
                [
                    site.id,
                    site.name,
                    "启用" if site.is_active else "禁用",
                    "已配置" if site.cookie else "未配置",
                    "是" if site.render else "否",
                    site.domain or StringUtils.get_url_domain(site.url or ""),
                ]
                for site in site_list
            ]
            return format_markdown_table(
                headers=["ID", "站点", "状态", "Cookie", "渲染", "域名"],
                rows=rows,
            )

        lines = []
        for site in site_list:
            lines.append(
                f"{site.id}. {site.name} | 状态：{'启用' if site.is_active else '禁用'}"
                f" | Cookie：{'已配置' if site.cookie else '未配置'}"
                f" | 渲染：{'是' if site.render else '否'}"
                f" | 域名：{site.domain or StringUtils.get_url_domain(site.url or '')}"
            )
        return "\n".join(lines)

    @staticmethod
    def _site_prompt(awaiting_input: Optional[str]) -> str:
        """
        返回当前输入模式提示。
        """
        if awaiting_input == "cookie":
            return "当前操作：更新站点 Cookie，请输入：<id> <username> <password> [2fa_code/secret]"
        if awaiting_input == "enable":
            return "当前操作：启用站点，请输入站点 ID，多个 ID 用空格分隔。"
        if awaiting_input == "disable":
            return "当前操作：禁用站点，请输入站点 ID，多个 ID 用空格分隔。"
        return ""

    @staticmethod
    def _site_usage_hint(awaiting_input: Optional[str]) -> str:
        """
        返回 /sites 的文本操作提示。
        """
        if awaiting_input == "cookie":
            return "输入站点 ID、用户名、密码和可选 2FA；输入 `取消` 返回列表，输入 `退出` 结束交互。"
        if awaiting_input in {"enable", "disable"}:
            return "输入一个或多个站点 ID；输入 `取消` 返回列表，输入 `退出` 结束交互。"
        return (
            "可输入：`cookie <id> <username> <password> [2fa]`、`启用 <id...>`、`禁用 <id...>`、"
            "`n`、`p`、`刷新`、`退出`。"
        )

    @staticmethod
    def _parse_site_ids(arg_str: str) -> List[int]:
        """
        从输入中提取站点 ID。
        """
        return [int(item) for item in re.findall(r"\d+", arg_str or "")]

    def _set_sites_enabled(self, arg_str: str, enabled: bool) -> Tuple[bool, str]:
        """
        批量启用或禁用站点。
        """
        site_ids = self._parse_site_ids(arg_str)
        if not site_ids:
            return False, "请输入至少一个有效的站点 ID"

        siteoper = SiteOper()
        changed = []
        missing = []
        for site_id in site_ids:
            site = siteoper.get(site_id)
            if not site:
                missing.append(str(site_id))
                continue
            siteoper.update(site_id, {"is_active": enabled})
            changed.append(site.name)

        action = "启用" if enabled else "禁用"
        if not changed and missing:
            return False, f"未找到站点：{', '.join(missing)}"

        message = f"已{action} {len(changed)} 个站点"
        if changed:
            message += f"：{', '.join(changed)}"
        if missing:
            message += f"；未找到：{', '.join(missing)}"
        return True, message

    def _update_site_cookie_from_input(self, arg_str: str) -> Tuple[bool, str]:
        """
        根据输入更新单个站点 Cookie。
        """
        args = str(arg_str or "").split()
        if len(args) not in {3, 4} or not args[0].isdigit():
            return (
                False,
                "格式错误，请输入：cookie <id> <username> <password> [2fa_code/secret]",
            )

        site_id = int(args[0])
        site_info = SiteOper().get(site_id)
        if not site_info:
            return False, f"站点编号 {site_id} 不存在"

        status, msg = self.update_cookie(
            site_info=site_info,
            username=args[1],
            password=args[2],
            two_step_code=args[3] if len(args) == 4 else None,
        )
        if not status:
            logger.error(msg)
            return False, f"【{site_info.name}】Cookie&UA 更新失败：{msg}"
        return True, f"【{site_info.name}】Cookie&UA 更新成功"

    def remote_disable(self, arg_str: str, channel: MessageChannel,
                       userid: Union[str, int] = None, source: Optional[str] = None):
        """
        禁用站点
        """
        if not arg_str:
            return
        arg_str = str(arg_str).strip()
        if not arg_str.isdigit():
            return
        site_id = int(arg_str)
        siteoper = SiteOper()
        site = siteoper.get(site_id)
        if not site:
            self.post_message(Notification(
                channel=channel,
                title=f"站点编号 {site_id} 不存在！",
                userid=userid,
                save_history=False))
            return
        # 禁用站点
        siteoper.update(site_id, {
            "is_active": False
        })
        # 重新发送消息
        self.remote_list(channel=channel, userid=userid, source=source)

    def remote_enable(self, arg_str: str, channel: MessageChannel,
                      userid: Union[str, int] = None, source: Optional[str] = None):
        """
        启用站点
        """
        if not arg_str:
            return
        arg_strs = str(arg_str).split()
        siteoper = SiteOper()
        for arg_str in arg_strs:
            arg_str = arg_str.strip()
            if not arg_str.isdigit():
                continue
            site_id = int(arg_str)
            site = siteoper.get(site_id)
            if not site:
                self.post_message(Notification(
                    channel=channel,
                    title=f"站点编号 {site_id} 不存在！",
                    userid=userid,
                    save_history=False))
                return
            # 禁用站点
            siteoper.update(site_id, {
                "is_active": True
            })
        # 重新发送消息
        self.remote_list(channel=channel, userid=userid, source=source)

    @staticmethod
    def update_cookie(site_info: Site,
                      username: str, password: str, two_step_code: Optional[str] = None) -> Tuple[bool, str]:
        """
        根据用户名密码更新站点Cookie
        :param site_info: 站点信息
        :param username: 用户名
        :param password: 密码
        :param two_step_code: 二步验证码或密钥
        :return: (是否成功, 错误信息)
        """
        # 更新站点Cookie
        result = CookieHelper().get_site_cookie_ua(
            url=site_info.url,
            username=username,
            password=password,
            two_step_code=two_step_code,
            proxies=settings.PROXY_SERVER if site_info.proxy else None,
            timeout=site_info.timeout or 60
        )
        if result:
            cookie, ua, msg = result
            if not cookie:
                return False, msg
            SiteOper().update(site_info.id, {
                "cookie": cookie,
                "ua": ua
            })
            return True, msg
        return False, "未知错误"

    def remote_cookie(self, arg_str: str, channel: MessageChannel,
                      userid: Union[str, int] = None, source: Optional[str] = None):
        """
        使用用户名密码更新站点Cookie
        """
        err_title = "请输入正确的命令格式：/site_cookie [id] [username] [password] [2fa_code/secret]，" \
                    "[id]为站点编号，[uername]为站点用户名，[password]为站点密码，[2fa_code/secret]为站点二步验证码或密钥"
        if not arg_str:
            self.post_message(Notification(
                channel=channel,
                source=source,
                title=err_title,
                userid=userid,
                save_history=False))
            return
        arg_str = str(arg_str).strip()
        args = arg_str.split()
        # 二步验证码
        two_step_code = None
        if len(args) == 4:
            two_step_code = args[3]
        elif len(args) != 3:
            self.post_message(Notification(
                channel=channel,
                source=source,
                title=err_title,
                userid=userid,
                save_history=False))
            return
        site_id = args[0]
        if not site_id.isdigit():
            self.post_message(Notification(
                channel=channel,
                source=source,
                title=err_title,
                userid=userid,
                save_history=False))
            return
        # 站点ID
        site_id = int(site_id)
        # 站点信息
        site_info = SiteOper().get(site_id)
        if not site_info:
            self.post_message(Notification(
                channel=channel,
                source=source,
                title=f"站点编号 {site_id} 不存在！",
                userid=userid,
                save_history=False))
            return
        self.post_message(Notification(
            channel=channel,
            source=source,
            title=f"开始更新【{site_info.name}】Cookie&UA ...",
            userid=userid,
            save_history=False))
        # 用户名
        username = args[1]
        # 密码
        password = args[2]
        # 更新Cookie
        status, msg = self.update_cookie(site_info=site_info,
                                         username=username,
                                         password=password,
                                         two_step_code=two_step_code)
        if not status:
            logger.error(msg)
            self.post_message(Notification(
                channel=channel,
                source=source,
                title=f"【{site_info.name}】 Cookie&UA更新失败！",
                text=f"错误原因：{msg}",
                userid=userid,
                save_history=False))
        else:
            self.post_message(Notification(
                channel=channel,
                source=source,
                title=f"【{site_info.name}】 Cookie&UA更新成功",
                userid=userid,
                save_history=False))

    def remote_refresh_userdatas(self, channel: MessageChannel,
                                 userid: Union[str, int] = None, source: Optional[str] = None):
        """
        刷新所有站点用户数据
        """
        logger.info("收到命令，开始刷新站点数据 ...")
        self.post_message(Notification(
            channel=channel,
            source=source,
            title="开始刷新站点数据 ...",
            userid=userid,
            save_history=False,
        ))
        # 刷新站点数据
        site_datas = self.refresh_userdatas()
        if site_datas:
            # 发送消息
            messages = {}
            # 总上传
            incUploads = 0
            # 总下载
            incDownloads = 0
            # 今天日期
            today_date = datetime.now().strftime("%Y-%m-%d")

            for rand, site in enumerate(site_datas.keys()):
                upload = int(site_datas[site].upload or 0)
                download = int(site_datas[site].download or 0)
                updated_date = site_datas[site].updated_day
                if updated_date and updated_date != today_date:
                    updated_date = f"（{updated_date}）"
                else:
                    updated_date = ""

                if upload > 0 or download > 0:
                    incUploads += upload
                    incDownloads += download
                    messages[upload + (rand / 1000)] = (
                            f"【{site}】{updated_date}\n"
                            + f"上传量：{StringUtils.str_filesize(upload)}\n"
                            + f"下载量：{StringUtils.str_filesize(download)}\n"
                            + "————————————"
                    )
            if incDownloads or incUploads:
                sorted_messages = [messages[key] for key in sorted(messages.keys(), reverse=True)]
                sorted_messages.insert(0, f"【汇总】\n"
                                          f"总上传：{StringUtils.str_filesize(incUploads)}\n"
                                          f"总下载：{StringUtils.str_filesize(incDownloads)}\n"
                                          f"————————————")
                self.post_message(Notification(
                    channel=channel,
                    source=source,
                    title="【站点数据统计】",
                    text="\n".join(sorted_messages),
                    userid=userid,
                    save_history=False
                ))
        else:
            self.post_message(Notification(
                channel=channel,
                source=source,
                title="没有刷新到任何站点数据！",
                userid=userid,
                save_history=False,
            ))

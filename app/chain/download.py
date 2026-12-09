import asyncio
import base64
import copy
import hashlib
import html as html_utils
import json
import re
import time
from pathlib import Path, PureWindowsPath
from typing import Any, Callable, List, Optional, Tuple, Set, Dict, Union
from urllib.parse import parse_qs, urlencode, urljoin, urlparse

from app import schemas
from app.chain import ChainBase
from app.chain.media import MediaChain
from app.core.cache import FileCache
from app.core.config import settings, global_vars
from app.core.context import MediaInfo, TorrentInfo, Context
from app.core.event import eventmanager, Event
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfo
from app.db.downloadfailure_oper import DownloadFailureOper
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.mediaserver_oper import MediaServerOper
from app.db.site_oper import SiteOper
from app.helper.directory import (
    DirectoryHelper,
    build_download_classification_path,
    validate_download_save_path,
)
from app.helper.interaction import (
    PendingSlashInteraction,
    SlashInteractionManager,
    build_navigation_buttons,
    page_items,
    supports_interaction_buttons,
    supports_markdown,
    update_or_post_message,
)
from app.helper.mediaserver import MediaServerHelper
from app.helper.service import ServiceConfigHelper
from app.helper.torrent import (
    TorrentHelper,
    episode_selection_for_context,
    is_expiring_download_url,
    select_torrent_files,
)
from app.log import logger
from app.modules.telegram.rich import is_telegram_rich_enabled
from app.schemas import ExistMediaInfo, FileURI, MediaServerQueryError, NotExistMediaInfo, DownloaderTorrent, Notification, ResourceSelectionEventData, \
    ResourceDownloadEventData
from app.schemas.types import MediaType, TorrentStatus, EventType, MessageChannel, NotificationType, ContentType, \
    ChainEventType, DownloadTaskState, TorrentQueryStatus
from app.utils.http import RequestUtils
from app.utils.media import build_media_key, resolve_media_identity
from app.utils.string import StringUtils


DOWNLOAD_FAILURE_RESOURCE_TTL_SECONDS = 24 * 60 * 60
DOWNLOAD_FAILURE_TRANSIENT_TTL_SECONDS = 60 * 60
DOWNLOAD_FAILURE_PROBE_TTL_SECONDS = 5 * 60
DOWNLOAD_FAILURE_RESOURCE_ERROR_KEYWORDS = (
    "无法读取种子文件",
    "下载种子内容为空",
    "无法获取下载地址",
    "种子下载失败",
    "torrent not found",
    "not found",
    "404",
    "deleted",
    "invalid torrent",
)

download_interaction_manager = SlashInteractionManager()


class DownloadChain(ChainBase):
    """
    下载处理链
    """

    # 兼容层直链网关会拒绝宿主默认 UA，通过通用 URL 特征自动切换为标准浏览器标识
    _BROWSER_UA_URL_MARKERS: Tuple[str, ...] = ("/api/v1/compat/nexusphp/",)

    @classmethod
    def _requires_browser_user_agent(cls, url: Optional[str]) -> bool:
        """判断下载地址是否命中需要标准浏览器 User-Agent 的兼容层接口协议。"""
        if not url:
            return False
        url_text = str(url)
        return any(marker in url_text for marker in cls._BROWSER_UA_URL_MARKERS)

    @classmethod
    def _resolve_download_user_agent(
            cls,
            url: Optional[str],
            ua: Optional[str] = None,
            *,
            fallback_ua: Optional[str] = None,
    ) -> Optional[str]:
        """
        解析换票与下载种子使用的 User-Agent，解耦具体索引器爬虫类。

        对要求标准浏览器标识的兼容层接口，当未显式配置或仍为默认宿主 UA 时切换为标准浏览器 UA。
        """
        if cls._requires_browser_user_agent(url) and (not ua or ua == settings.USER_AGENT):
            return str(settings.NORMAL_USER_AGENT)
        return ua or fallback_ua

    @staticmethod
    def _normalize_indirect_download_url(url: str, base_url: Optional[str] = None) -> str:
        """
        将两段式下载结果约束到索引器配置的可信 API 地址。

        :param url: 换票接口返回的临时下载地址
        :param base_url: 索引器配置的可信 API Base URL
        :return: 使用可信 API 来源的临时下载地址
        """
        if not url or not base_url:
            return url
        base_parts = urlparse(base_url)
        if not base_parts.scheme or not base_parts.netloc:
            return url
        url_parts = urlparse(url)
        if not url_parts.netloc:
            return urljoin(f"{base_url.rstrip('/')}/", url)
        return url_parts._replace(
            scheme=base_parts.scheme,
            netloc=base_parts.netloc,
        ).geturl()

    @staticmethod
    def _media_identity_keys(media: Optional[MediaInfo]) -> Set[str]:
        """返回媒体的统一身份键及全部兼容 ID，用于临时缺失集映射匹配。"""
        if not media:
            return set()
        source, media_id = resolve_media_identity(media=media)
        tmdb_id = getattr(media, "tmdb_id", None)
        douban_id = getattr(media, "douban_id", None)
        bangumi_id = getattr(media, "bangumi_id", None)
        anilist_id = getattr(media, "anilist_id", None)
        imdb_id = getattr(media, "imdb_id", None)
        values = {
            tmdb_id,
            douban_id,
            bangumi_id,
            anilist_id,
            build_media_key(source, media_id),
        }
        for field_source, field_value in (
            ("themoviedb", tmdb_id),
            ("douban", douban_id),
            ("bangumi", bangumi_id),
            ("anilist", anilist_id),
        ):
            if field_value is not None and str(field_value).strip():
                values.add(build_media_key(field_source, field_value))
        if imdb_id is not None and str(imdb_id).strip():
            values.add(f"imdb:{str(imdb_id).strip()}")
        return {str(value) for value in values if value is not None and str(value)}

    @classmethod
    def _matches_media_identity(cls, media: Optional[MediaInfo], media_key: object) -> bool:
        """判断媒体是否命中统一身份键或任一兼容 ID。"""
        return media_key is not None and str(media_key) in cls._media_identity_keys(media)

    @staticmethod
    def _resolve_target_media_keys(
        mediainfo: Optional[MediaInfo] = None,
        source: Optional[str] = None,
    ) -> Tuple[Set[str], Optional[MediaType]]:
        """
        提取目标媒体的带来源前缀规范身份键集合与媒体类型，供电影下载分支做身份复核。
        """
        keys: Set[str] = set()
        target_type: Optional[MediaType] = None

        def _collect_prefixed_keys(
            *,
            primary_source: Optional[str] = None,
            primary_id: Optional[Any] = None,
            tmdb_id: Optional[Any] = None,
            douban_id: Optional[Any] = None,
            bangumi_id: Optional[Any] = None,
            anilist_id: Optional[Any] = None,
            imdb_id: Optional[Any] = None,
        ) -> None:
            primary_key = build_media_key(primary_source, primary_id)
            if primary_key:
                keys.add(primary_key)
            for field_source, field_value in (
                ("themoviedb", tmdb_id),
                ("douban", douban_id),
                ("bangumi", bangumi_id),
                ("anilist", anilist_id),
            ):
                if field_value is not None and str(field_value).strip():
                    built = build_media_key(field_source, field_value)
                    if built:
                        keys.add(built)
            if not keys and imdb_id is not None and str(imdb_id).strip():
                keys.add(f"imdb:{str(imdb_id).strip()}")

        if mediainfo is not None:
            raw_type = getattr(mediainfo, "type", None)
            if isinstance(raw_type, MediaType):
                target_type = raw_type
            elif isinstance(raw_type, str) and raw_type:
                try:
                    target_type = MediaType(raw_type)
                except ValueError:
                    target_type = None
            m_source, m_id = resolve_media_identity(media=mediainfo)
            _collect_prefixed_keys(
                primary_source=m_source,
                primary_id=m_id,
                tmdb_id=getattr(mediainfo, "tmdb_id", None),
                douban_id=getattr(mediainfo, "douban_id", None),
                bangumi_id=getattr(mediainfo, "bangumi_id", None),
                anilist_id=getattr(mediainfo, "anilist_id", None),
                imdb_id=getattr(mediainfo, "imdb_id", None),
            )
            return keys, target_type

        if source and str(source).startswith("Subscribe|"):
            raw_json = str(source).split("|", 1)[1]
            try:
                payload = json.loads(raw_json)
            except (TypeError, ValueError):
                payload = None
            if isinstance(payload, dict):
                raw_type = payload.get("type")
                if isinstance(raw_type, str) and raw_type:
                    try:
                        target_type = MediaType(raw_type)
                    except ValueError:
                        target_type = None
                m_source, m_id = resolve_media_identity(
                    source=payload.get("media_source"),
                    media_id=payload.get("media_id"),
                    tmdbid=payload.get("tmdbid"),
                    doubanid=payload.get("doubanid"),
                    bangumiid=payload.get("bangumiid"),
                    anilistid=payload.get("anilistid"),
                )
                _collect_prefixed_keys(
                    primary_source=m_source,
                    primary_id=m_id,
                    tmdb_id=payload.get("tmdbid"),
                    douban_id=payload.get("doubanid"),
                    bangumi_id=payload.get("bangumiid"),
                    anilist_id=payload.get("anilistid"),
                    imdb_id=payload.get("imdbid"),
                )
        return keys, target_type

    @staticmethod
    def _resolve_media_download_dir(
            media_info: MediaInfo,
            save_path: Optional[str] = None,
    ) -> Tuple[Optional[str], Optional[Path], str]:
        """
        根据媒体信息解析下载目录。
        """
        storage = 'local'
        if isinstance(save_path, str):
            save_path = save_path.strip() or None
        if save_path is not None:
            try:
                validated_save_path = validate_download_save_path(save_path)
            except ValueError as err:
                logger.warning(f"下载保存路径校验失败（{save_path}）：{err}")
                return None, None, str(err)
            if re.match(r"^[A-Za-z]:/", validated_save_path):
                target_dir = Path(validated_save_path)
            else:
                file_uri = FileURI.from_uri(validated_save_path)
                storage = file_uri.storage or storage
                target_dir = Path(file_uri.path)

            dir_info = DirectoryHelper().get_download_dir_by_save_path(
                media=media_info,
                save_path=validated_save_path,
            )
            if dir_info:
                target_dir = DownloadChain._append_download_classification(
                    root_path=target_dir,
                    dir_info=dir_info,
                    media_info=media_info,
                )
            return storage, target_dir, ""

        dir_info = DirectoryHelper().get_download_dir(media_info)
        storage = dir_info.storage if dir_info else storage
        if not dir_info:
            logger.error(f"未找到下载目录：{media_info.type.value} {media_info.title_year}")
            return None, None, "未找到下载目录"

        # 远程下载器可以运行在 Windows，默认目录也不能按 NAS 的 POSIX 分隔符解释。
        root_path = dir_info.download_path
        if storage == "local" and re.match(r"^[A-Za-z]:[\\/]", str(root_path or "")):
            root_path = PureWindowsPath(root_path).as_posix()
        download_dir = DownloadChain._append_download_classification(
            root_path=Path(root_path),
            dir_info=dir_info,
            media_info=media_info,
        )
        return storage, download_dir, ""

    @staticmethod
    def _append_download_classification(
            root_path: Path,
            dir_info: schemas.TransferDirectoryConf,
            media_info: MediaInfo,
    ) -> Path:
        """
        按下载目录配置拼装媒体类型和类别子目录。

        :param root_path: 下载根目录
        :param dir_info: 下载目录配置
        :param media_info: 媒体信息
        :return: 应传给存储或下载器的媒体下载目录
        """
        return build_download_classification_path(
            root_path=root_path,
            dir_info=dir_info,
            media_info=media_info,
        )

    @staticmethod
    def _is_subscribe_source(source: Optional[str]) -> bool:
        """
        判断下载来源是否为订阅任务。
        """
        return bool(source and str(source).startswith("Subscribe|"))

    @staticmethod
    def _format_failure_episodes(meta: Optional[MetaBase]) -> Optional[str]:
        """
        从识别元数据中格式化用于失败记录的集数。
        """
        if not meta:
            return None
        if getattr(meta, "episode", None):
            return meta.episode
        episode_list = getattr(meta, "episode_list", None)
        if episode_list:
            return StringUtils.format_ep(list(episode_list))
        return None

    @staticmethod
    def _torrent_resource_key(torrent: Optional[TorrentInfo]) -> str:
        """
        生成不保存敏感下载链接的种子资源键。
        """
        if not torrent:
            return ""
        for attr_name in ("torrent_id", "info_hash"):
            value = getattr(torrent, attr_name, None)
            if value:
                return str(value)

        for attr_name in ("page_url", "enclosure"):
            url = getattr(torrent, attr_name, None)
            if not url:
                continue
            match = re.search(r"\[(.*?)](.*)", str(url))
            if match:
                url = match.group(2)
            parsed = urlparse(str(url))
            params = parse_qs(parsed.query)
            for param_name in ("id", "torrentid", "torrent_id", "tid", "hash"):
                values = params.get(param_name)
                if values:
                    return f"{parsed.netloc}:{param_name}={values[0]}"
            dl_match = re.match(r"^/dl/(\d+)/[^/]+/?$", parsed.path or "")
            if parsed.netloc and dl_match:
                return f"{parsed.netloc}:dl={dl_match.group(1)}"
            if parsed.netloc and parsed.path:
                return f"{parsed.netloc}{parsed.path}"

        title = getattr(torrent, "title", "") or ""
        size = getattr(torrent, "size", "") or ""
        return f"title={title}|size={size}"

    @classmethod
    def _build_download_failure_fingerprint(cls, context: Context) -> Optional[str]:
        """
        根据媒体和种子资源信息生成失败冷却指纹。
        """
        media = getattr(context, "media_info", None)
        torrent = getattr(context, "torrent_info", None)
        if not media or not torrent:
            return None

        media_type = getattr(getattr(media, "type", None), "value", getattr(media, "type", None))
        media_source, media_id = resolve_media_identity(media=media)
        media_key = (
            f"{media_source}:{media_id}"
            if media_source and media_id
            else getattr(media, "imdb_id", None)
            or getattr(media, "tvdb_id", None)
            or f"{getattr(media, 'title', '')}:{getattr(media, 'year', '')}"
        )
        meta = getattr(context, "meta_info", None)
        site = getattr(torrent, "site", None) or getattr(torrent, "site_name", None)
        meta_season = getattr(meta, "season", None)
        media_season = getattr(media, "season", None)
        season = meta_season if meta_season is not None else media_season
        payload = {
            "media_type": str(media_type or ""),
            "media_key": str(media_key or ""),
            "season": str(season) if season is not None else "",
            "episodes": cls._format_failure_episodes(meta) or "",
            "site": str(site or ""),
            "resource": cls._torrent_resource_key(torrent),
        }
        if not payload["media_type"] or not payload["media_key"] or not payload["resource"]:
            return None
        raw_text = json.dumps(payload, ensure_ascii=False, sort_keys=True)
        return hashlib.sha256(raw_text.encode("utf-8")).hexdigest()

    @staticmethod
    def _download_failure_ttl(error_msg: Optional[str], episode_probe: bool = False) -> int:
        """
        按失败原因确定资源冷却时间。

        :param error_msg: 失败原因文本
        :param episode_probe: 是否来自拆包/多季集数探测，探测失败仅记短暂瞬时冷却
        :return: 冷却时长（秒）
        """
        if episode_probe:
            return DOWNLOAD_FAILURE_PROBE_TTL_SECONDS
        error_text = str(error_msg or "").lower()
        if error_text.startswith(("换票失败：", "临时下载地址失效：")):
            return DOWNLOAD_FAILURE_TRANSIENT_TTL_SECONDS
        if any(keyword in error_text for keyword in DOWNLOAD_FAILURE_RESOURCE_ERROR_KEYWORDS):
            return DOWNLOAD_FAILURE_RESOURCE_TTL_SECONDS
        return DOWNLOAD_FAILURE_TRANSIENT_TTL_SECONDS

    def _record_download_failure(
            self,
            context: Context,
            error_msg: Optional[str],
            downloader: Optional[str] = None,
            source: Optional[str] = None,
            episodes: Optional[Set[int]] = None,
            episode_probe: bool = False,
    ) -> Optional[str]:
        """
        记录资源级下载失败，并返回本次失败指纹。
        """
        fingerprint = self._build_download_failure_fingerprint(context)
        if not fingerprint:
            return None

        now_timestamp = time.time()
        now_time = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime(now_timestamp))
        next_retry_at = time.strftime(
            "%Y-%m-%d %H:%M:%S",
            time.localtime(
                now_timestamp + self._download_failure_ttl(error_msg, episode_probe=episode_probe)
            ),
        )
        media = context.media_info
        media_source, media_id = resolve_media_identity(media=media)
        meta = context.meta_info
        torrent = context.torrent_info
        site = getattr(torrent, "site", None)
        try:
            DownloadFailureOper().record_failure(
                fingerprint=fingerprint,
                now_time=now_time,
                next_retry_at=next_retry_at,
                type=getattr(getattr(media, "type", None), "value", getattr(media, "type", None)),
                title=getattr(media, "title", None),
                year=getattr(media, "year", None),
                tmdbid=getattr(media, "tmdb_id", None),
                doubanid=getattr(media, "douban_id", None),
                bangumiid=media.bangumi_id,
                anilistid=media.anilist_id,
                media_source=media_source,
                media_id=media_id,
                seasons=getattr(meta, "season", None),
                episodes=StringUtils.format_ep(list(episodes)) if episodes else self._format_failure_episodes(meta),
                site=site if isinstance(site, int) else None,
                site_name=getattr(torrent, "site_name", None),
                torrent_id=self._torrent_resource_key(torrent),
                torrent_name=getattr(torrent, "title", None),
                torrent_size=getattr(torrent, "size", None),
                downloader=downloader,
                source=str(source)[:1000] if source else None,
                error_message=str(error_msg or "")[:1000],
            )
        except Exception as err:
            logger.error(f"记录下载失败冷却失败：{str(err)}")
        return fingerprint

    def _active_download_failure_fingerprints(
            self,
            contexts: List[Context],
            source: Optional[str],
    ) -> Set[str]:
        """
        查询当前订阅候选中仍处于冷却期的失败指纹。
        """
        if not self._is_subscribe_source(source):
            return set()
        fingerprints = [
            fingerprint
            for fingerprint in [
                self._build_download_failure_fingerprint(context)
                for context in contexts or []
            ]
            if fingerprint
        ]
        if not fingerprints:
            return set()
        now_time = time.strftime("%Y-%m-%d %H:%M:%S", time.localtime())
        try:
            return set(
                DownloadFailureOper()
                .get_active_by_fingerprints(fingerprints=fingerprints, now_time=now_time)
                .keys()
            )
        except Exception as err:
            logger.error(f"查询下载失败冷却失败：{str(err)}")
            return set()

    def clear_download_failure(self, contexts: List[Context]) -> None:
        """
        清除人工确认资源的失败台账和无效地址缓存，不清除重复提交的保护记录。

        失败台账提交成功后才清除地址缓存；任何一步失败均向调用方报告。
        """
        fingerprints = list(
            dict.fromkeys(
                fingerprint
                for context in contexts
                if (fingerprint := self._build_download_failure_fingerprint(context))
            )
        )
        if fingerprints:
            DownloadFailureOper().delete_by_fingerprints(fingerprints)
        helper = TorrentHelper()
        for context in contexts:
            if context.torrent_info is not None:
                helper.remove_invalid(context.torrent_info.enclosure)

    async def async_clear_download_failure(self, contexts: List[Context]) -> None:
        """
        异步清除人工确认资源的失败台账和无效地址缓存。
        """
        fingerprints = list(
            dict.fromkeys(
                fingerprint
                for context in contexts
                if (fingerprint := self._build_download_failure_fingerprint(context))
            )
        )
        if fingerprints:
            await asyncio.to_thread(DownloadFailureOper().delete_by_fingerprints, fingerprints)
        helper = TorrentHelper()
        for context in contexts:
            if context.torrent_info is not None:
                await helper.async_remove_invalid(context.torrent_info.enclosure)

    @staticmethod
    def _redact_indirect_download_error(
            text: str, request_params: Dict[str, Any], cookie: Optional[str],
    ) -> str:
        """
        移除换票错误中的凭据和完整签名地址，并限制诊断长度。
        """
        headers = request_params.get("header")
        secrets = list(headers.values()) if isinstance(headers, dict) else []
        if cookie:
            secrets.extend([cookie, *(part.partition("=")[2].strip() for part in cookie.split(";"))])
        for secret in secrets:
            if isinstance(secret, str) and secret:
                text = text.replace(secret, "[已隐藏]")
                text = text.replace(secret.removeprefix("Bearer "), "[已隐藏]")

        def url_origin(match: re.Match) -> str:
            """仅保留诊断 URL 的协议和主机。"""
            parsed = urlparse(match.group())
            return f"{parsed.scheme}://{parsed.netloc}" if parsed.scheme and parsed.netloc else "[已隐藏]"

        text = re.sub(r"https?://[^\s<>\"'，；（）]+", url_origin, text)
        text = re.sub(r"(?i)\bBearer\s+[^\s,;]+", "Bearer [已隐藏]", text)
        text = re.sub(
            r"(?i)\b(token|passkey|api[-_]?key|cookie|password|secret|sign)\s*[:=]\s*[^\s,;]+",
            r"\1=[已隐藏]", text,
        )
        return " ".join(text.split())[:500]

    @classmethod
    def _indirect_download_failure_reason(
            cls, response: Any, payload: Any, request_params: Dict[str, Any],
            cookie: Optional[str], reason: str,
    ) -> str:
        """
        组合换票阶段、HTTP 状态、有限响应摘要和 Cookie 携带状态。
        """
        headers = request_params.get("header")
        header_cookie = isinstance(headers, dict) and any(
            str(key).lower() == "cookie" and value for key, value in headers.items()
        )
        cookie_sent = bool((cookie and request_params.get("cookie")) or header_cookie)
        details = ["未收到响应（连接失败或超时）"] if response is None else [f"HTTP {response.status_code}"]
        if response is not None:
            fields = []
            if isinstance(payload, dict):
                for key in ("code", "message", "msg", "error"):
                    value = payload.get(key)
                    if isinstance(value, dict):
                        value = value.get("message")
                    if isinstance(value, (str, int)):
                        fields.append(f"{key}={value}")
            summary = "；".join(fields) or (
                "空响应" if not response.content else "响应未包含有效下载地址"
            )
            details.append(f"响应摘要：{summary}")
        details.append(f"携带 Cookie：{'是' if cookie_sent else '否'}")
        error = cls._redact_indirect_download_error(
            f"{reason}（{'；'.join(details)}）", request_params, cookie,
        )
        return f"换票失败：{error}"[:500]

    def _resolve_indirect_download_url(
            self, url: str, ua: Optional[str] = None, cookie: Optional[str] = None,
    ) -> Tuple[Optional[str], str]:
        """
        解析 [base64]url 换票配方，失败时返回已脱敏的换票诊断。
        """
        match = re.search(r"\[([^\]]*)\](.*)", url)
        if not match:
            return None, "换票失败：请求编码无效"
        encoded_params, request_url = match.groups()
        if not encoded_params:
            return request_url, ""
        try:
            request_text = base64.b64decode(encoded_params.encode("utf-8")).decode("utf-8")
            request_params = json.loads(request_text)
        except (ValueError, UnicodeError):
            return None, "换票失败：无法解析请求编码"
        if not isinstance(request_params, dict):
            return None, "换票失败：请求参数格式无效"

        original_cookie = cookie
        request_cookie = cookie if request_params.get("cookie") else None
        raw_headers = request_params.get("header")
        proxy = request_params.get("proxy")
        effective_ua = self._resolve_download_user_agent(request_url, ua)
        headers = dict(raw_headers) if isinstance(raw_headers, dict) else raw_headers
        if (
            isinstance(headers, dict)
            and effective_ua
            and not any(str(k).lower() == "user-agent" for k in headers)
        ):
            headers["User-Agent"] = effective_ua
        request = RequestUtils(
            ua=effective_ua,
            cookies=request_cookie,
            headers=headers,
            proxies=settings.PROXY if proxy else None,
        )
        if request_params.get("method") == "get":
            response = request.get_res(request_url, params=request_params.get("params"))
        else:
            response = request.post_res(request_url, params=request_params.get("params"))

        payload = None
        if response is not None:
            try:
                payload = response.json()
            except (TypeError, ValueError, AttributeError):
                payload = None
        if response is None:
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "无法连接站点下载凭证接口",
            )
        if not response:
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "站点拒绝换票请求",
            )
        if not request_params.get("result"):
            data = response.text.strip()
            if data.startswith("magnet:"):
                return data, ""
            data = self._normalize_indirect_download_url(
                url=data, base_url=request_params.get("result_base_url"),
            )
            parsed = urlparse(data)
            if parsed.scheme not in ("http", "https") or not parsed.netloc:
                return None, self._indirect_download_failure_reason(
                    response, payload, request_params, original_cookie, "接口未返回有效下载地址",
                )
            return data, ""
        if not isinstance(payload, dict):
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "站点下载凭证响应结构无效",
            )
        success_key = request_params.get("success")
        if success_key and not payload.get(success_key):
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "站点返回换票失败",
            )
        data = payload
        for key in str(request_params.get("result")).split("."):
            if not isinstance(data, dict):
                data = None
                break
            data = data.get(key)
            if not data:
                break
        if not data:
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "站点未返回有效下载地址",
            )
        result_path = request_params.get("result_path")
        result_query_param = request_params.get("result_query_param")
        if result_path and result_query_param:
            raw_base_url = request_params.get("result_base_url")
            if not isinstance(raw_base_url, str) or not raw_base_url.strip():
                return None, self._indirect_download_failure_reason(
                    response, payload, request_params, original_cookie, "换票配置缺少有效的 result_base_url",
                )
            parsed_base = urlparse(raw_base_url.strip())
            if parsed_base.scheme not in ("http", "https") or not parsed_base.netloc:
                return None, self._indirect_download_failure_reason(
                    response, payload, request_params, original_cookie, "接口未返回有效下载地址",
                )
            result_url = urljoin(
                f"{raw_base_url.strip().rstrip('/')}/",
                str(result_path).lstrip('/'),
            )
            final_url = f"{result_url}?{urlencode({result_query_param: data})}"
            parsed_final = urlparse(final_url)
            if parsed_final.scheme not in ("http", "https") or not parsed_final.netloc:
                return None, self._indirect_download_failure_reason(
                    response, payload, request_params, original_cookie, "接口未返回有效下载地址",
                )
            return final_url, ""
        if not isinstance(data, str):
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "站点未返回有效下载地址",
            )
        if data.startswith("magnet:"):
            return data, ""
        data = self._normalize_indirect_download_url(
            url=data,
            base_url=request_params.get("result_base_url"),
        )
        parsed = urlparse(data)
        if parsed.scheme not in ("http", "https") or not parsed.netloc:
            return None, self._indirect_download_failure_reason(
                response, payload, request_params, original_cookie, "接口未返回有效下载地址",
            )
        logger.info("已获取到站点临时下载地址")
        return data, ""

    def _refresh_expiring_download_url(self, torrent: TorrentInfo) -> Optional[str]:
        """
        尝试为带短时签名（如 TTG /dl/{id}/{auth} 或 t+sign）的失效下载链接刷新同资源新地址。
        """
        resource_key = self._torrent_resource_key(torrent)
        old_url = (getattr(torrent, "enclosure", None) or "").strip()
        if not resource_key or not old_url:
            return None
        domain = StringUtils.get_url_domain(
            getattr(torrent, "page_url", None) or old_url
        )
        if not domain:
            return None
        try:
            # 延迟导入避免与 TorrentsChain 产生循环依赖
            from app.chain.torrents import TorrentsChain

            refreshed = TorrentsChain().rss(domain=domain) or []
            for candidate in refreshed:
                cand_url = (getattr(candidate, "enclosure", None) or "").strip()
                if not cand_url or cand_url == old_url:
                    continue
                if self._torrent_resource_key(candidate) == resource_key:
                    return cand_url
        except Exception as err:
            logger.debug(f"刷新短时签名下载地址失败：{err}")
        return None

    def _probe_download_torrent(
            self,
            torrent: TorrentInfo,
            on_failure: Optional[Callable[[str], None]] = None,
    ) -> Tuple[Optional[Union[str, bytes]], str, list]:
        """
        拆包或多季集数探测阶段拉取种子内容，关闭失败通知与重试拉黑，并兼容旧调用替身签名。
        """
        try:
            return self.download_torrent(
                torrent,
                on_failure=on_failure,
                retry=False,
                notify=False,
            )
        except TypeError as err:
            if "retry" in str(err) or "notify" in str(err):
                return self.download_torrent(torrent, on_failure=on_failure)
            raise

    @staticmethod
    def _extract_download_target_url(enclosure: Optional[str]) -> Optional[str]:
        """从直链或 [base64]url 间接换票地址中提取实际待请求的 HTTP(S) URL。"""
        raw = (enclosure or "").strip()
        if not raw or raw.startswith("magnet:"):
            return None
        if raw.startswith("["):
            match = re.match(r"^\[[^\]]*\](.+)$", raw)
            if not match:
                return None
            raw = match.group(1).strip()
        parsed = urlparse(raw)
        if (
            parsed.scheme.lower() not in ("http", "https")
            or not parsed.hostname
            or parsed.username is not None
            or parsed.password is not None
        ):
            return None
        return raw

    @staticmethod
    def _is_site_auth_eligible(target_url: str, site: Any) -> bool:
        """
        严格校验目标下载地址是否归属指定已配置站点，防止跨站或协议降级泄露站点 Cookie。
        """
        if not site:
            return False
        target_parsed = urlparse(target_url)
        target_scheme = (target_parsed.scheme or "").lower()
        target_host = (target_parsed.hostname or "").rstrip(".").lower()
        if (
            target_scheme not in ("http", "https")
            or not target_host
            or target_parsed.username is not None
            or target_parsed.password is not None
        ):
            return False

        site_parsed = urlparse(getattr(site, "url", "") or "")
        site_scheme = (site_parsed.scheme or "").lower()
        site_url_host = (site_parsed.hostname or "").rstrip(".").lower()
        if site_scheme == "https" and target_scheme != "https":
            return False

        if site_url_host and target_host == site_url_host:
            if site_parsed.port is not None:
                default_target_port = 443 if target_scheme == "https" else 80
                target_port = target_parsed.port or default_target_port
                if target_port != site_parsed.port:
                    return False
            return True

        site_domain = (getattr(site, "domain", "") or "").strip().lower().rstrip(".")
        if "." in site_domain and (
            target_host == site_domain or target_host.endswith(f".{site_domain}")
        ):
            return True

        return False

    @classmethod
    def _hydrate_torrent_site_auth(cls, torrent: Optional[TorrentInfo]) -> None:
        """
        为手动/MCP 等入口传入的裸站点种子链接按已配置站点自动回填认证与元数据。

        仅在同站且非协议降级的前提下补齐缺失字段，不覆盖调用方已显式提供的值。
        """
        if not torrent or not torrent.enclosure or getattr(torrent, "_site_auth_hydrated", False):
            return
        if torrent.site_cookie and torrent.site_name:
            return
        if torrent.site and torrent.site_name and getattr(torrent, "site_public", None):
            return

        target_url = cls._extract_download_target_url(torrent.enclosure)
        if not target_url:
            return

        torrent._site_auth_hydrated = True
        target_host = (urlparse(target_url).hostname or "").rstrip(".").lower()
        if not target_host:
            return

        candidate_domains: List[str] = [target_host]
        base_domain = (StringUtils.get_url_domain(f"https://{target_host}") or "").strip().lower().rstrip(".")
        if base_domain and base_domain not in candidate_domains:
            candidate_domains.append(base_domain)

        matched_site = None
        try:
            site_oper = SiteOper()
            if isinstance(torrent.site, int) and not isinstance(torrent.site, bool) and torrent.site > 0:
                candidate = site_oper.get(torrent.site)
                if cls._is_site_auth_eligible(target_url, candidate):
                    matched_site = candidate
            if not matched_site:
                for domain in candidate_domains:
                    candidate = site_oper.get_by_domain(domain)
                    if cls._is_site_auth_eligible(target_url, candidate):
                        matched_site = candidate
                        break
        except Exception as err:
            logger.debug(f"按下载链接匹配站点认证信息失败，忽略并按原参数继续：{err}")
            return

        if not matched_site:
            return

        if not torrent.site and getattr(matched_site, "id", None):
            torrent.site = matched_site.id
        if not torrent.site_name and getattr(matched_site, "name", None):
            torrent.site_name = matched_site.name
        if not torrent.site_cookie and getattr(matched_site, "cookie", None):
            torrent.site_cookie = matched_site.cookie
        if not torrent.site_ua and getattr(matched_site, "ua", None):
            torrent.site_ua = matched_site.ua
        if not torrent.site_proxy and getattr(matched_site, "proxy", None):
            torrent.site_proxy = bool(matched_site.proxy)
        if not torrent.site_order and getattr(matched_site, "pri", None):
            torrent.site_order = matched_site.pri
        if not torrent.site_downloader and getattr(matched_site, "downloader", None):
            torrent.site_downloader = matched_site.downloader
        if getattr(torrent, "site_public", None) is None and getattr(matched_site, "public", None) is not None:
            torrent.site_public = bool(matched_site.public)
        logger.debug(f"已为下载链接自动匹配站点认证：{getattr(matched_site, 'name', '')} ({target_host})")

    def download_torrent(self, torrent: TorrentInfo,
                         channel: MessageChannel = None,
                         source: Optional[str] = None,
                         userid: Union[str, int] = None,
                         on_failure: Optional[Callable[[str], None]] = None,
                         retry: bool = True,
                         notify: bool = True,
                         ) -> Tuple[Optional[Union[str, bytes]], str, list]:
        """
        下载种子文件或返回磁力链接，并向调用方透传具体失败原因。

        :param torrent: 待下载的种子信息
        :param channel: 通知渠道
        :param source: 来源标识
        :param userid: 触发用户 ID
        :param on_failure: 准备或取种失败回调，用于保留瞬态冷却分类
        :param retry: 是否允许短时签名链接刷新重试及常规失败写入无效黑名单；集数探测时应设为 False
        :param notify: 失败时是否推送告警通知；集数探测时应设为 False
        :return: 种子内容，种子目录名，种子文件清单
        """
        if not torrent.enclosure:
            return None, "", []
        if torrent.enclosure.startswith("magnet:"):
            return torrent.enclosure, "", []
        self._hydrate_torrent_site_auth(torrent)
        site_cookie = torrent.site_cookie
        indirect_download = torrent.enclosure.startswith("[")
        redirect_error = ""
        if indirect_download:
            torrent_url, redirect_error = self._resolve_indirect_download_url(
                url=torrent.enclosure,
                ua=torrent.site_ua,
                cookie=site_cookie,
            )
            # 涉及解析地址的不使用 Cookie 下载种子，否则 MT 会出错。
            site_cookie = None
        else:
            torrent_url = torrent.enclosure
        if not torrent_url:
            reason = redirect_error or (
                "换票失败：未获取到下载地址" if indirect_download else "无法获取下载地址"
            )
            if on_failure:
                on_failure(reason)
            logger.error(f"{torrent.title} 无法获取下载地址：{reason}")
            if notify:
                self.post_message(Notification(
                    channel=channel,
                    source=source if channel else None,
                    mtype=NotificationType.Manual,
                    title=f"{torrent.title} 种子下载失败！",
                    text=f"错误信息：{reason}\n站点：{torrent.site_name}",
                    userid=userid,
                ))
            return None, "", []
        expiring_download = not indirect_download and is_expiring_download_url(torrent_url)
        cache_invalid = not indirect_download and not expiring_download and retry
        download_ua = self._resolve_download_user_agent(
            torrent_url,
            torrent.site_ua,
            fallback_ua=settings.USER_AGENT,
        )
        helper = TorrentHelper()
        _, content, download_folder, files, error_msg = helper.download_torrent(
            url=torrent_url,
            cookie=site_cookie,
            ua=download_ua,
            proxy=torrent.site_proxy,
            cache_invalid=cache_invalid,
        )

        if not content and expiring_download and retry:
            refreshed_url = self._refresh_expiring_download_url(torrent)
            if refreshed_url and refreshed_url != torrent_url:
                logger.info(f"{torrent.title} 短时签名链接已刷新，重新尝试下载种子")
                torrent.enclosure = refreshed_url
                refresh_ua = self._resolve_download_user_agent(
                    refreshed_url,
                    torrent.site_ua,
                    fallback_ua=settings.USER_AGENT,
                )
                _, content, download_folder, files, error_msg = helper.download_torrent(
                    url=refreshed_url,
                    cookie=site_cookie,
                    ua=refresh_ua,
                    proxy=torrent.site_proxy,
                    cache_invalid=False,
                )

        if isinstance(content, str):
            return content, "", []
        if not content:
            if indirect_download or expiring_download:
                reason = "返回内容不是有效种子，请重新换票" \
                    if "种子数据有误" in (error_msg or "") else (error_msg or "")
                error_msg = f"临时下载地址失效：{reason or '未下载到种子数据'}"
            reason = error_msg or "下载种子内容为空"
            if on_failure:
                on_failure(reason)
            logger.error(f"下载种子文件失败：{torrent.title}，{reason}")
            if notify:
                self.post_message(Notification(
                    channel=channel,
                    source=source if channel else None,
                    mtype=NotificationType.Manual,
                    title=f"{torrent.title} 种子下载失败！",
                    text=f"错误信息：{reason}\n站点：{torrent.site_name}",
                    userid=userid,
                ))
            return None, "", []
        return content, download_folder, files

    @staticmethod
    def _resolve_bt_default_config(torrent: TorrentInfo) -> Optional[schemas.DownloaderConf]:
        """
        公开(BT)站点资源在未显式或站点级指定下载器时,回退到配置的 BT 默认下载器。

        :param torrent: 种子信息
        :return: BT 默认下载器配置;非 BT 站点或未配置时返回 None
        """
        is_public = torrent.site_public
        if is_public is None and torrent.site:
            site = SiteOper().get(torrent.site)
            is_public = bool(site and site.public)
        if not is_public:
            return None
        for conf in ServiceConfigHelper.get_downloader_configs():
            if conf.enabled and conf.bt_default:
                return conf
        return None

    @staticmethod
    def _resolve_bt_save_path(save_path: str) -> Tuple[str, Path, str]:
        """
        解析 BT 默认下载路径。该路径来自管理员级下载器配置,
        与下载目录配置同一信任级别,不经过保存路径白名单校验,
        也不追加媒体类型/类别子目录。
        """
        value = save_path.strip()
        if re.match(r"^[A-Za-z]:/", value):
            return 'local', Path(value), ""
        file_uri = FileURI.from_uri(value)
        return file_uri.storage or 'local', Path(file_uri.path), ""

    def download_single(self, context: Context,
                        torrent_file: Path = None,
                        torrent_content: Optional[Union[str, bytes]] = None,
                        episodes: Set[int] = None,
                        channel: MessageChannel = None,
                        source: Optional[str] = None,
                        downloader: Optional[str] = None,
                        save_path: Optional[str] = None,
                        userid: Union[str, int] = None,
                        username: Optional[str] = None,
                        label: Optional[str] = None,
                        return_detail: bool = False,
                        custom_words: Optional[str] = None,
                        subscribe_id: Optional[int] = None,
                        version_rule_id: Optional[str] = None,
                        version_settings: Optional[dict] = None) -> Union[Optional[str], Tuple[Optional[str], Optional[str]]]:
        """
        下载及发送通知
        :param context: 资源上下文
        :param torrent_file: 种子文件路径
        :param torrent_content: 种子内容（磁力链或种子文件内容）
        :param episodes: 需要下载的集数
        :param channel: 通知渠道
        :param source: 来源（消息通知、Subscribe、Manual等）
        :param downloader: 下载器
        :param save_path: 保存路径, 支持<storage>:<path>, 如rclone:/MP, smb:/server/share/Movies等
        :param userid: 用户ID
        :param username: 调用下载的用户名/插件名
        :param label: 自定义标签
        :param return_detail: 是否返回详细结果；False 时返回下载任务 hash 或 None，True 时返回 (hash, error_msg)
        :param custom_words: 下载来源（如订阅）的完整自定义识别词文本，随下载记录存档，供整理时原样复现识别
        :return: return_detail=False 时返回下载任务 hash 或 None；return_detail=True 时返回 (hash, error_msg)
        """
        _torrent = context.torrent_info
        _media = context.media_info
        _meta = context.meta_info
        self._hydrate_torrent_site_auth(_torrent)
        _site_downloader = _torrent.site_downloader
        # 显式指定 > 站点指定 > BT(公开)站点默认
        _bt_conf = None
        if not downloader and not _site_downloader:
            _bt_conf = self._resolve_bt_default_config(_torrent)
        _effective_downloader = downloader or _site_downloader or (_bt_conf.name if _bt_conf else None)

        # 下载目录和下载器分类依赖 TMDB 辅助分类，但媒体主身份保持不变。
        _media = MediaChain().supplement_tmdb_info(_media, _meta)
        context.media_info = _media

        # 发送资源下载事件，允许外部拦截下载
        event_data = ResourceDownloadEventData(
            context=context,
            episodes=episodes or context.meta_info.episode_list,
            channel=channel,
            origin=source,
            downloader=downloader,
            options={
                "save_path": save_path,
                "userid": userid,
                "username": username,
                "media_category": _media.category
            }
        )
        # 触发资源下载事件
        event = eventmanager.send_event(ChainEventType.ResourceDownload, event_data)
        if event and event.event_data:
            event_data: ResourceDownloadEventData = event.event_data
            # 如果事件被取消，跳过资源下载
            if event_data.cancel:
                logger.debug(
                    f"Resource download canceled by event: {event_data.source},"
                    f"Reason: {event_data.reason}")
                return (None, "下载被事件取消") if return_detail else None
            # 如果事件修改了下载路径，使用新路径
            if event_data.options and "save_path" in event_data.options:
                save_path = event_data.options.get("save_path")

        if isinstance(save_path, str):
            save_path = save_path.strip() or None
        if save_path is not None:
            try:
                save_path = validate_download_save_path(save_path)
            except ValueError as err:
                error_msg = str(err)
                logger.warning(f"{_torrent.title} 下载保存路径校验失败（{save_path}）：{error_msg}")
                self._record_download_failure(
                    context=context,
                    error_msg=error_msg,
                    downloader=_effective_downloader,
                    source=source,
                    episodes=episodes,
                )
                return (None, error_msg) if return_detail else None

        # 实际下载的集数
        download_episodes = StringUtils.format_ep(list(episodes)) if episodes else None
        if episodes is not None:
            context.selected_episodes = sorted(set(episodes))
        elif _meta and _meta.episode_list:
            context.selected_episodes = sorted(set(_meta.episode_list))
        else:
            context.selected_episodes = []
        _folder_name = ""
        download_errors: List[str] = []
        if not torrent_file and not torrent_content:
            # 下载种子文件，得到的可能是文件也可能是磁力链
            torrent_content, _folder_name, _file_list = self.download_torrent(
                _torrent,
                channel=channel,
                source=source,
                userid=userid,
                on_failure=download_errors.append,
            )
        elif torrent_file:
            if torrent_file.exists():
                torrent_content = torrent_file.read_bytes()
            else:
                # 缓存处理器
                cache_backend = FileCache()
                # 读取缓存的种子文件
                torrent_content = cache_backend.get(torrent_file.as_posix(), region="torrents")

        if not torrent_content:
            error_msg = download_errors[-1] if download_errors else "下载种子内容为空"
            self._record_download_failure(
                context=context,
                error_msg=error_msg,
                downloader=_effective_downloader,
                source=source,
                episodes=episodes,
            )
            return (None, error_msg) if return_detail else None

        # 获取种子文件的文件夹名和文件清单
        _folder_name, _file_list = TorrentHelper().get_fileinfo_from_torrent_content(torrent_content)

        # 显式保存路径优先;BT 默认下载器配置的路径次之;否则按下载目录设置
        if not save_path and _bt_conf and _bt_conf.bt_save_path:
            storage, download_dir, error_msg = self._resolve_bt_save_path(_bt_conf.bt_save_path)
        else:
            storage, download_dir, error_msg = self._resolve_media_download_dir(
                media_info=_media,
                save_path=save_path,
            )
        if not download_dir:
            if error_msg == "未找到下载目录":
                self.messagehelper.put(f"{_media.type.value} {_media.title_year} 未找到下载目录！",
                                       title="下载失败", role="system")
            return (None, error_msg or "未找到下载目录") if return_detail else None
        file_uri = FileURI(storage=storage, path=download_dir.as_posix())
        download_dir = Path(file_uri.uri)

        # 添加下载
        episode_selection = episode_selection_for_context(context) if episodes else None
        result: Optional[tuple] = self.download(
            content=torrent_content,
            cookie=_torrent.site_cookie,
            episodes=episodes,
            download_dir=download_dir,
            category=_media.category,
            label=label,
            downloader=_effective_downloader,
            custom_words=custom_words,
            episode_selection=episode_selection,
        )
        missing_downloader = not result
        if result:
            _downloader, _hash, _layout, error_msg = result
        else:
            _downloader, _hash, _layout, error_msg = (
                None,
                None,
                None,
                self._missing_downloader_error(
                    downloader=downloader,
                    site_downloader=_site_downloader,
                    bt_downloader=_bt_conf.name if _bt_conf else None,
                    site_name=_torrent.site_name,
                ),
            )

        if _hash:
            # 创建子文件夹（单文件种子在 Subfolder 布局下 qB 会以去扩展名的文件名建立子目录）
            if _layout == "Subfolder" and not _folder_name:
                if _file_list:
                    subfolder_name = Path(_file_list[0]).stem
                    _save_path = download_dir / subfolder_name
                    download_path = _save_path / _file_list[0]
                else:
                    download_path = download_dir / str(_hash)
                    _save_path = download_path
            # `不创建子文件夹` 或 `不存在子文件夹`
            elif _layout == "NoSubfolder" or not _folder_name:
                if _file_list:
                    # 下载路径记录至文件
                    download_path = download_dir / _file_list[0]
                else:
                    # 磁力链等缺少 .torrent 文件清单的场景使用稳定 hash 子路径，防止多个任务碰撞共享下载根目录
                    download_path = download_dir / str(_hash)
                _save_path = download_dir
            # 原始布局 / 已有子文件夹
            else:
                download_path = download_dir / _folder_name
                _save_path = download_path

            # 登记下载记录与下载文件（优先单事务合并同 hash 历史并去重文件）
            downloadhis = DownloadHistoryOper()
            media_source, media_id = resolve_media_identity(media=_media)
            history_payload = {
                "path": download_path.as_posix(),
                "type": _media.type.value,
                "title": _media.title,
                "year": _media.year,
                "tmdbid": _media.tmdb_id,
                "imdbid": _media.imdb_id,
                "tvdbid": _media.tvdb_id,
                "doubanid": _media.douban_id,
                "bangumiid": _media.bangumi_id,
                "anilistid": _media.anilist_id,
                "media_source": media_source,
                "media_id": media_id,
                "seasons": _meta.season,
                "episodes": download_episodes or _meta.episode,
                "image": _media.get_backdrop_image(),
                "poster": _media.get_poster_image(),
                "downloader": _downloader,
                "download_hash": _hash,
                "torrent_name": _torrent.title,
                "torrent_description": _torrent.description,
                "torrent_site": _torrent.site_name,
                "userid": userid,
                "username": username,
                "channel": channel.value if channel else None,
                "date": time.strftime("%Y-%m-%d %H:%M:%S", time.localtime()),
                "media_category": _media.category,
                "episode_group": _media.episode_group,
                "note": {"source": source},
                "custom_words": custom_words,
                "subscribe_id": subscribe_id,
                "version_rule_id": version_rule_id,
                "version_settings": version_settings,
            }

            # 登记下载文件（支持多集单文件全部集数、E00、季集映射、无集号附件与唯一视频兜底）
            files_to_add = []
            media_file_count = 0
            media_exts = settings.RMT_MEDIAEXT + settings.RMT_SUBEXT + settings.RMT_AUDIOEXT
            for file in _file_list:
                suffix = Path(file).suffix.lower()
                if not suffix or suffix not in media_exts:
                    continue
                if suffix in settings.RMT_MEDIAEXT:
                    media_file_count += 1
                files_to_add.append({
                    "download_hash": _hash,
                    "downloader": _downloader,
                    "fullpath": (_save_path / file).as_posix(),
                    "savepath": _save_path.as_posix(),
                    "filepath": file,
                    "torrentname": _meta.org_string,
                })
            if episodes and files_to_add:
                wanted, _unwanted, _matched = select_torrent_files(
                    ((index, item["filepath"]) for index, item in enumerate(files_to_add)),
                    set(episodes),
                    settings.RMT_MEDIAEXT,
                    custom_words,
                    episode_selection,
                    allow_single_fallback=media_file_count == 1,
                )
                files_to_add = [files_to_add[index] for index in wanted]

            if (
                isinstance(DownloadHistoryOper, type)
                and isinstance(downloadhis, DownloadHistoryOper)
                and callable(getattr(downloadhis, "add_with_files", None))
            ):
                downloadhis.add_with_files(history_payload, files_to_add)
            else:
                downloadhis.add(**history_payload)
                if files_to_add:
                    downloadhis.add_files(files_to_add)

            # 下载成功发送消息
            self.post_message(
                Notification(
                    channel=channel,
                    source=source if channel else None,
                    mtype=NotificationType.Download,
                    ctype=ContentType.DownloadAdded,
                    image=_media.get_message_image(),
                    link=settings.MP_DOMAIN('/#/downloading'),
                    userid=userid,
                    username=username
                ),
                meta=_meta,
                mediainfo=_media,
                torrentinfo=_torrent,
                download_episodes=download_episodes,
                username=username,
            )
            # 广播事件
            self.eventmanager.send_event(EventType.DownloadAdded, {
                "hash": _hash,
                "context": context,
                "username": username,
                "downloader": _downloader,
                "episodes": episodes or _meta.episode_list,
                "source": source
            })
        else:
            # 下载失败
            logger.error(f"{_media.title_year} 添加下载任务失败："
                         f"{_torrent.title} - {_torrent.enclosure}，{error_msg}")
            if not missing_downloader:
                self._record_download_failure(
                    context=context,
                    error_msg=error_msg,
                    downloader=_downloader or _effective_downloader,
                    source=source,
                    episodes=episodes,
                )
            # 只发送给对应渠道和用户
            self.post_message(Notification(
                channel=channel,
                source=source if channel else None,
                mtype=NotificationType.Manual,
                title="添加下载任务失败：%s %s"
                      % (_media.title_year, _meta.season_episode),
                text=f"站点：{_torrent.site_name}\n"
                     f"种子名称：{_meta.org_string}\n"
                     f"错误信息：{error_msg}",
                image=_media.get_message_image(),
                userid=userid))
        if return_detail:
            return _hash, error_msg
        return _hash

    @staticmethod
    def _missing_downloader_error(
        downloader: Optional[str],
        site_downloader: Optional[str],
        bt_downloader: Optional[str] = None,
        site_name: Optional[str] = None,
    ) -> str:
        """
        生成所有下载器模块均未匹配到可用实例时的诊断说明。

        区分调用方指定、站点绑定、BT 默认和默认下载器来源，避免只提示“未找到下载器”掩盖配置线索；
        不会静默回退到其他下载器，以免破坏用户的下载器隔离与路径映射。

        :param downloader: 调用方或订阅显式传入的下载器名称
        :param site_downloader: 站点绑定的下载器名称
        :param bt_downloader: BT（公开）站点默认下载器名称
        :param site_name: 站点名称
        :return: 供日志与失败通知展示的具体错误说明
        """
        if downloader:
            return (
                f"未找到可用下载器实例：{downloader}，"
                "请检查下载器是否已启用、改名或删除，以及订阅或下载配置中的下载器设置"
            )
        if site_downloader:
            resolved_site = site_name or "当前站点"
            return (
                f"未找到站点 {resolved_site} 指定的下载器实例：{site_downloader}，"
                "请检查下载器是否已启用、改名或删除，以及站点下载器配置"
            )
        if bt_downloader:
            return (
                f"未找到可用下载器实例：{bt_downloader}，"
                "请检查下载器是否已启用、改名或删除，以及订阅或下载配置中的下载器设置"
            )
        return "未找到可用的默认下载器实例，请检查下载器配置中是否存在已启用的下载器"
    def batch_download(self,
                       contexts: List[Context],
                       no_exists: Dict[Union[int, str], Dict[int, NotExistMediaInfo]] = None,
                       save_path: Optional[str] = None,
                       downloader: Optional[str] = None,
                       source: Optional[str] = None,
                       userid: Union[str, int] = None,
                       username: Optional[str] = None,
                       channel: MessageChannel = None,
                       custom_words: Optional[str] = None,
                       subscribe_id: Optional[int] = None,
                       version_rule_id: Optional[str] = None,
                       version_settings: Optional[dict] = None,
                       mediainfo: Optional[MediaInfo] = None,
                       ) -> Tuple[List[Context], Dict[Union[int, str], Dict[int, NotExistMediaInfo]]]:
        """
        根据缺失数据，自动种子列表中组合择优下载
        :param contexts:  资源上下文列表
        :param no_exists:  缺失的剧集信息
        :param save_path:  保存路径, 支持<storage>:<path>, 如rclone:/MP, smb:/server/share/Movies等
        :param channel:  通知渠道
        :param source:  来源（消息通知、订阅、手工下载等）
        :param userid:  用户ID
        :param username: 调用下载的用户名/插件名
        :param downloader: 下载器
        :param custom_words: 下载来源（如订阅）的完整自定义识别词文本，随下载记录存档，供整理时原样复现识别
        :param subscribe_id: 关联订阅 ID
        :param version_rule_id: 多版本规则 ID
        :param version_settings: 多版本配置快照
        :param mediainfo: 可选的目标媒体信息，用于电影分支媒体身份兜底复核
        :return: 已经下载的资源列表、剩余未下载到的剧集 no_exists[tmdb_id/douban_id] = {season: NotExistMediaInfo}
        """
        # 已下载的项目
        downloaded_list: List[Context] = []
        # 缓存阶段一已拉取的种子内容，避免阶段三拆包重复向站点请求同一 .torrent
        prefetched_torrents: Dict[int, Tuple[bytes, list]] = {}

        def __update_seasons(_mid: Union[int, str], _need: list, _current: list) -> list:
            """
            更新 need_tvs 季数，返回剩余季数。

            就地移除本次成功下载的季，保留同剧其他季的显式缺集；媒体条目清空后整体删除。
            """
            need = list(set(_need).difference(set(_current)))
            seasons = no_exists.get(_mid)
            if seasons:
                for _sea in _current:
                    seasons.pop(_sea, None)
                if not seasons:
                    no_exists.pop(_mid, None)
            return need

        def __update_episodes(_mid: Union[int, str], _sea: int, _need: list, _current: set) -> list:
            """
            更新need_tvs集数，返回剩余集数
            :param _mid: TMDBID
            :param _sea: 季数
            :param _need: 需要下载的集数
            :param _current: 已经下载的集数
            """
            # 剩余集数
            need = list(set(_need).difference(set(_current)))
            if need:
                not_exist = no_exists[_mid][_sea]
                no_exists[_mid][_sea] = NotExistMediaInfo(
                    season=not_exist.season,
                    episodes=need,
                    total_episode=not_exist.total_episode,
                    start_episode=not_exist.start_episode,
                    require_complete_coverage=not_exist.require_complete_coverage
                )
            else:
                no_exists[_mid].pop(_sea)
                if not no_exists.get(_mid) and no_exists.get(_mid) is not None:
                    no_exists.pop(_mid)
            return need

        def __get_season_episodes(_mid: Union[int, str], season: int) -> int:
            """
            获取需要的季的总集数，缺失或为空时安全返回 0。
            """
            if not no_exists or not no_exists.get(_mid):
                return 9999
            no_exist = no_exists.get(_mid)
            if not no_exist.get(season):
                return 9999
            total = no_exist[season].total_episode
            return int(total) if total is not None and total > 0 else 0

        def __get_no_exist_media(_mid: Union[int, str], season: int) -> Optional[NotExistMediaInfo]:
            """
            获取指定媒体和季的缺失信息。
            """
            if not no_exists or not no_exists.get(_mid):
                return None
            return no_exists.get(_mid).get(season)

        def __resolve_target_episodes(_tv: Optional[NotExistMediaInfo]) -> List[int]:
            """
            解析整季缺失的目标集号区间，安全处理 total_episode 为空及累计集号 start_episode > total_episode。
            """
            if not _tv or _tv.total_episode is None or _tv.total_episode <= 0:
                return []
            start = _tv.start_episode if _tv.start_episode and _tv.start_episode > 0 else 1
            total = int(_tv.total_episode)
            end = start + total - 1 if start > total else total
            return list(range(start, end + 1))

        def __get_required_episodes(_mid: Union[int, str], season: int) -> Set[int]:
            """
            获取整季候选必须覆盖的目标集范围。
            """
            return set(__resolve_target_episodes(__get_no_exist_media(_mid, season)))

        def __requires_complete_coverage(_tv: Optional[NotExistMediaInfo]) -> bool:
            """
            判断当前缺失范围是否要求候选资源完整覆盖目标范围。
            """
            if not _tv:
                return False
            return bool(_tv.require_complete_coverage)

        def __apply_allowed_episodes(_need_episodes, _context: Context) -> Set[int]:
            """
            根据候选携带的允许集裁剪 need_episodes，返回真正可下载的剧集集合。

            语义：allowed_episodes 为 None 表示调用方未约束，沿用 need_episodes；
            非空集合则与 need_episodes 取交集；空集合（显式拒绝）会被交集自然消解为空。
            调用方根据返回集合是否为空决定是否跳过当前候选。
            """
            effective = set(_need_episodes)
            allowed = _context.allowed_episodes
            if allowed is not None:
                effective &= set(allowed)
            return effective

        def __get_movie_download_key(_context: Context) -> Tuple[str, str]:
            """
            获取电影下载去重键（含拆碟 part），确保 CD1/CD2 等多碟版本不会互吞，且完整版可去重同类候选。
            """
            base_key = _context.media_info.title_year
            part = str(getattr(getattr(_context, "meta_info", None), "part", None) or "").strip().upper()
            return base_key, part

        # 发送资源选择事件，允许外部修改上下文数据
        logger.debug(f"Initial contexts: {len(contexts)} items, Downloader: {downloader}")
        event_data = ResourceSelectionEventData(
            contexts=contexts,
            downloader=downloader,
            origin=source
        )
        event = eventmanager.send_event(ChainEventType.ResourceSelection, event_data)
        # 如果事件修改了上下文数据，使用更新后的数据
        if event and event.event_data:
            event_data: ResourceSelectionEventData = event.event_data
            if event_data.updated and event_data.updated_contexts is not None:
                logger.debug(f"Contexts updated by event: "
                             f"{len(event_data.updated_contexts)} items (source: {event_data.source})")
                contexts = event_data.updated_contexts

        # 仅排序，不提前按媒体控重；下载失败时需要继续尝试同组后续候选。
        contexts = TorrentHelper().sort_torrents(contexts)
        active_failure_fingerprints = self._active_download_failure_fingerprints(
            contexts=contexts,
            source=source,
        )
        target_movie_keys, target_media_type = self._resolve_target_media_keys(
            mediainfo=mediainfo,
            source=source,
        )

        def __is_context_in_failure_cooldown(_context: Context) -> bool:
            """
            判断候选资源是否仍处于失败冷却期。
            """
            fingerprint = self._build_download_failure_fingerprint(_context)
            if fingerprint and fingerprint in active_failure_fingerprints:
                logger.info(f"{_context.torrent_info.title} 近期添加下载失败，暂时跳过该资源")
                return True
            return False

        def __remember_context_failure(_context: Context) -> None:
            """
            将本轮失败候选加入内存冷却集合，避免同一批次重复尝试。
            """
            fingerprint = self._build_download_failure_fingerprint(_context)
            if fingerprint:
                active_failure_fingerprints.add(fingerprint)

        # 如果是电影，先复核媒体身份后再下载
        downloaded_full_movies: Set[str] = set()
        downloaded_movie_parts: Set[Tuple[str, str]] = set()
        for context in contexts:
            if global_vars.is_system_stopped:
                break
            if context.media_info.type == MediaType.MOVIE:
                if target_media_type is not None and target_media_type != MediaType.MOVIE:
                    logger.info(
                        f"{context.torrent_info.title} 媒体类型为电影，与目标类型 {target_media_type.value} 不符，跳过下载"
                    )
                    continue
                if target_movie_keys and not any(
                    self._matches_media_identity(context.media_info, target_key)
                    for target_key in target_movie_keys
                ):
                    logger.info(
                        f"{context.torrent_info.title} 电影媒体身份与目标不匹配，跳过下载"
                    )
                    continue
                if __is_context_in_failure_cooldown(context):
                    continue
                movie_base, movie_part = __get_movie_download_key(context)
                if movie_base in downloaded_full_movies:
                    continue
                if movie_part:
                    if (movie_base, movie_part) in downloaded_movie_parts:
                        continue
                elif any(base == movie_base for base, _ in downloaded_movie_parts):
                    continue
                logger.info(f"开始下载电影 {context.torrent_info.title} ...")
                if self.download_single(context, save_path=save_path, channel=channel,
                                        source=source, userid=userid, username=username,
                                        downloader=downloader, custom_words=custom_words,
                                        subscribe_id=subscribe_id, version_rule_id=version_rule_id,
                                        version_settings=version_settings):
                    # 下载成功
                    logger.info(f"{context.torrent_info.title} 添加下载成功")
                    downloaded_list.append(context)
                    if movie_part:
                        downloaded_movie_parts.add((movie_base, movie_part))
                    else:
                        downloaded_full_movies.add(movie_base)
                else:
                    __remember_context_failure(context)

        # 电视剧整季匹配
        if no_exists:
            logger.info(f"开始匹配电视剧整季：{no_exists}")
            # 先把整季缺失的拿出来，看是否刚好有所有季都满足的种子 {tmdbid: [seasons]}
            need_seasons: Dict[int, list] = {}
            for need_mid, need_tv in no_exists.items():
                for tv in need_tv.values():
                    if not tv:
                        continue
                    # 季列表为空的，代表全季缺失
                    if not tv.episodes:
                        if not need_seasons.get(need_mid):
                            need_seasons[need_mid] = []
                        need_seasons[need_mid].append(tv.season if tv.season is not None else 1)
            logger.info(f"缺失整季：{need_seasons}")
            # 查找整季包含的种子，只处理整季没集的种子或者是集数超过季的种子
            for need_mid, need_season in need_seasons.items():
                # 循环种子
                for context in contexts:
                    if global_vars.is_system_stopped:
                        break
                    # 媒体信息
                    media = context.media_info
                    # 识别元数据
                    meta = context.meta_info
                    # 种子信息
                    torrent = context.torrent_info
                    # 排除电视剧
                    if media.type != MediaType.TV:
                        continue
                    # 种子的季清单
                    torrent_season = meta.season_list
                    # 没有季的默认为第1季
                    if not torrent_season:
                        torrent_season = [1]
                    # 种子有集的不要
                    if meta.episode_list:
                        continue
                    # 匹配TMDBID
                    if self._matches_media_identity(media, need_mid):
                        # 不重复添加
                        if context in downloaded_list:
                            continue
                        if __is_context_in_failure_cooldown(context):
                            continue
                        # 种子季是需要季或者子集
                        if set(torrent_season).issubset(set(need_season)):
                            # 阶段一前置检查 allowed_episodes，避免整季越权下载未授权剧集。
                            allowed_episodes = getattr(context, "allowed_episodes", None)
                            allowed_set = set(allowed_episodes) if allowed_episodes is not None else None
                            if allowed_set is not None:
                                if not allowed_set:
                                    continue
                                if len(torrent_season) == 1:
                                    season_target = set(__resolve_target_episodes(
                                        __get_no_exist_media(need_mid, torrent_season[0])
                                    ))
                                    if season_target and not season_target.issubset(allowed_set):
                                        continue
                                else:
                                    # 多季包涉及跨季独立集号，存在单季 allowed_episodes 约束时须逐季校验覆盖。
                                    multi_targets = [
                                        set(__resolve_target_episodes(__get_no_exist_media(need_mid, sea)))
                                        for sea in torrent_season
                                    ]
                                    if any(not target or not target.issubset(allowed_set) for target in multi_targets):
                                        continue

                            complete_coverage_matched = False
                            covered_seasons: List[int] = list(torrent_season)
                            partial_seasons: Dict[int, Set[int]] = {}
                            if len(torrent_season) == 1:
                                # 只有一季的可能是命名错误，需要打开种子鉴别，只有实际集数大于等于总集数才下载
                                logger.info(f"开始下载种子 {torrent.title} ...")
                                download_errors: List[str] = []
                                content, _, torrent_files = self._probe_download_torrent(
                                    torrent,
                                    on_failure=download_errors.append,
                                )
                                if not content:
                                    logger.warning(f"{torrent.title} 种子下载失败！")
                                    self._record_download_failure(
                                        context=context,
                                        error_msg=download_errors[-1] if download_errors else "下载种子内容为空",
                                        downloader=downloader,
                                        source=source,
                                        episode_probe=True,
                                    )
                                    __remember_context_failure(context)
                                    continue
                                if isinstance(content, str):
                                    logger.warning(f"{meta.org_string} 下载地址是磁力链，无法确定种子文件集数")
                                    continue
                                prefetched_torrents[id(context)] = (content, torrent_files)
                                torrent_episodes = TorrentHelper().get_torrent_episodes(
                                    torrent_files,
                                    custom_words=custom_words.splitlines() if custom_words else None,
                                    episode_selection=episode_selection_for_context(context),
                                )
                                logger.info(f"{meta.org_string} 解析种子文件集数为 {torrent_episodes}")
                                if not torrent_episodes:
                                    continue
                                torrent_episodes_set = set(torrent_episodes)
                                # 校验阶段严禁原地改写共享 meta.episode_list，防止放弃残包后污染阶段二与上游回退。
                                need_tv_info = __get_no_exist_media(need_mid, torrent_season[0])
                                season_target_episodes = set(__resolve_target_episodes(need_tv_info))
                                required_episodes = __get_required_episodes(need_mid, torrent_season[0]) \
                                    if __requires_complete_coverage(need_tv_info) else set()
                                need_total = __get_season_episodes(need_mid, torrent_season[0])
                                complete_coverage_matched = bool(required_episodes) \
                                    and required_episodes.issubset(torrent_episodes_set)
                                if complete_coverage_matched:
                                    logger.info(
                                        f"{meta.org_string} 解析文件集数已完整覆盖目标范围："
                                        f"{StringUtils.format_ep(sorted(required_episodes))}")
                                if required_episodes and not complete_coverage_matched:
                                    missing_episodes = sorted(required_episodes.difference(torrent_episodes_set))
                                    logger.info(
                                        f"{meta.org_string} 解析文件集数未覆盖目标范围，"
                                        f"缺少 {StringUtils.format_ep(missing_episodes)}，先放弃这个种子")
                                    continue
                                if allowed_set is not None:
                                    effective_target = required_episodes or season_target_episodes
                                    if effective_target and not effective_target.issubset(allowed_set):
                                        continue
                                    if not effective_target and not torrent_episodes_set.issubset(allowed_set):
                                        continue
                                if not required_episodes and need_total and len(torrent_episodes_set) < need_total:
                                    logger.info(
                                        f"{meta.org_string} 解析文件集数发现不是完整合集，先放弃这个种子")
                                    continue

                                # 整包超出完整覆盖目标或允许集时仅选择允许范围内的剧集。
                                if complete_coverage_matched and required_episodes != torrent_episodes_set:
                                    selected_episodes = required_episodes
                                elif allowed_set is not None and not torrent_episodes_set.issubset(allowed_set):
                                    selected_episodes = torrent_episodes_set.intersection(allowed_set)
                                    if not selected_episodes or (
                                        not required_episodes and need_total and len(selected_episodes) < need_total
                                    ):
                                        continue
                                else:
                                    selected_episodes = None

                                if selected_episodes:
                                    logger.info(
                                        f"{meta.org_string} 种子包含目标范围外剧集，仅选择："
                                        f"{StringUtils.format_ep(sorted(selected_episodes))}"
                                    )
                                begin_ep = min(torrent_episodes_set)
                                end_ep = max(torrent_episodes_set)
                                # 仅在副本上临时填充集数供 download_single 记录，下载成功后再同步回原 meta。
                                original_meta = context.meta_info
                                if isinstance(meta, MetaBase):
                                    download_meta = copy.deepcopy(meta)
                                    download_meta.set_episodes(begin=begin_ep, end=end_ep)
                                    download_meta.set_episode_list(sorted(torrent_episodes_set))
                                    context.meta_info = download_meta
                                try:
                                    logger.info(f"开始下载 {torrent.title} ...")
                                    download_id = self.download_single(
                                        context=context,
                                        torrent_content=content,
                                        episodes=selected_episodes,
                                        save_path=save_path,
                                        channel=channel,
                                        source=source,
                                        userid=userid,
                                        username=username,
                                        downloader=downloader,
                                        custom_words=custom_words,
                                        subscribe_id=subscribe_id,
                                        version_rule_id=version_rule_id,
                                        version_settings=version_settings
                                    )
                                finally:
                                    context.meta_info = original_meta
                                if download_id:
                                    meta.set_episodes(begin=begin_ep, end=end_ep)
                                    meta.set_episode_list(sorted(torrent_episodes_set))
                            else:
                                # 多季包须先核验种子文件各季集数，严禁不验内容直接清空所有涉及季。
                                logger.info(f"开始下载多季种子 {torrent.title} ...")
                                download_errors = []
                                content, _, torrent_files = self._probe_download_torrent(
                                    torrent,
                                    on_failure=download_errors.append,
                                )
                                if not content:
                                    logger.warning(f"{torrent.title} 多季种子下载失败！")
                                    self._record_download_failure(
                                        context=context,
                                        error_msg=download_errors[-1] if download_errors else "下载种子内容为空",
                                        downloader=downloader,
                                        source=source,
                                        episode_probe=True,
                                    )
                                    __remember_context_failure(context)
                                    continue
                                if isinstance(content, str):
                                    logger.warning(f"{meta.org_string} 下载地址是磁力链，无法确定多季种子文件集数")
                                    continue
                                season_episodes_map = TorrentHelper().get_torrent_season_episodes(
                                    torrent_files,
                                    custom_words=custom_words.splitlines() if custom_words else None,
                                )
                                logger.info(f"{meta.org_string} 解析多季种子文件集数为 {season_episodes_map}")
                                if not season_episodes_map:
                                    continue
                                covered_seasons = []
                                partial_seasons = {}
                                complete_coverage_failed = False
                                all_seasons_target_covered = True
                                for sea in torrent_season:
                                    sea_info = __get_no_exist_media(need_mid, sea)
                                    sea_eps = season_episodes_map.get(sea, set())
                                    if __requires_complete_coverage(sea_info):
                                        req_eps = __get_required_episodes(need_mid, sea)
                                        if req_eps and req_eps.issubset(sea_eps):
                                            covered_seasons.append(sea)
                                        else:
                                            complete_coverage_failed = True
                                            all_seasons_target_covered = False
                                    else:
                                        sea_target = set(__resolve_target_episodes(sea_info))
                                        sea_total = __get_season_episodes(need_mid, sea)
                                        if sea_eps and (
                                            (sea_target and sea_target.issubset(sea_eps))
                                            or (not sea_target and (not sea_total or len(sea_eps) >= sea_total))
                                        ):
                                            covered_seasons.append(sea)
                                            if sea_target and not sea_target.issubset(sea_eps):
                                                all_seasons_target_covered = False
                                        elif sea_eps:
                                            partial_seasons[sea] = sea_eps
                                            all_seasons_target_covered = False
                                        else:
                                            all_seasons_target_covered = False
                                if complete_coverage_failed or not covered_seasons:
                                    logger.info(
                                        f"{meta.org_string} 多季包未完整覆盖所需季集，放弃该种子"
                                    )
                                    continue
                                complete_coverage_matched = (
                                    all_seasons_target_covered
                                    and set(covered_seasons) == set(torrent_season)
                                )
                                covered_episodes_union: Set[int] = set()
                                for sea in covered_seasons:
                                    covered_episodes_union.update(season_episodes_map.get(sea, set()))
                                for partial_eps in partial_seasons.values():
                                    covered_episodes_union.update(partial_eps)
                                logger.info(f"开始下载 {torrent.title} ...")
                                download_id = self.download_single(
                                    context=context,
                                    torrent_content=content,
                                    save_path=save_path,
                                    channel=channel,
                                    source=source,
                                    userid=userid,
                                    username=username,
                                    downloader=downloader,
                                    custom_words=custom_words,
                                    subscribe_id=subscribe_id,
                                    version_rule_id=version_rule_id,
                                    version_settings=version_settings,
                                )
                                if download_id and covered_episodes_union:
                                    sorted_multi_eps = sorted(covered_episodes_union)
                                    context.selected_episodes = sorted_multi_eps
                                    if hasattr(meta, "set_episodes"):
                                        meta.set_episodes(begin=sorted_multi_eps[0], end=sorted_multi_eps[-1])
                                    if hasattr(meta, "set_episode_list"):
                                        meta.set_episode_list(sorted_multi_eps)

                            if download_id:
                                # 下载成功
                                if complete_coverage_matched:
                                    context.confirmed_full_coverage = True
                                logger.info(f"{torrent.title} 添加下载成功")
                                downloaded_list.append(context)
                                # 仅移除实际完整覆盖的季；多季残包中仅覆盖部分集的季保留剩余缺集。
                                need_season = __update_seasons(_mid=need_mid,
                                                               _need=need_season,
                                                               _current=covered_seasons)
                                for partial_sea, partial_eps in partial_seasons.items():
                                    partial_info = __get_no_exist_media(need_mid, partial_sea)
                                    partial_target = __resolve_target_episodes(partial_info)
                                    if partial_target:
                                        __update_episodes(
                                            _mid=need_mid,
                                            _sea=partial_sea,
                                            _need=partial_target,
                                            _current=partial_eps,
                                        )
                                        need_season = [s for s in need_season if s != partial_sea]
                                logger.info(f"{need_mid} 剩余需要季：{need_season}")
                                if not need_season:
                                    # 全部下载完成
                                    break
                            else:
                                __remember_context_failure(context)
        # 电视剧季内的集匹配
        if no_exists:
            logger.info(f"开始电视剧完整集匹配：{no_exists}")
            # TMDBID列表
            need_tv_list = list(no_exists)
            for need_mid in need_tv_list:
                # dict[season, [NotExistMediaInfo]]
                need_tv = no_exists.get(need_mid)
                if not need_tv:
                    continue
                need_tv_copy = copy.deepcopy(no_exists.get(need_mid))
                # 循环每一季
                for sea, tv in need_tv_copy.items():
                    # 当前需要季
                    need_season = sea
                    # 当前需要集
                    need_episodes = tv.episodes
                    # 缺失整季的转化为缺失集进行比较（兼容 total_episode 为 None 与累计集号）
                    if not need_episodes:
                        need_episodes = __resolve_target_episodes(tv)
                    if not need_episodes:
                        continue
                    # 循环种子
                    for context in contexts:
                        if global_vars.is_system_stopped:
                            break
                        # 媒体信息
                        media = context.media_info
                        # 识别元数据
                        meta = context.meta_info
                        # 非剧集不处理
                        if media.type != MediaType.TV:
                            continue
                        # 匹配TMDB
                        if self._matches_media_identity(media, need_mid):
                            # 不重复添加
                            if context in downloaded_list:
                                continue
                            if __is_context_in_failure_cooldown(context):
                                continue
                            # 种子季
                            torrent_season = meta.season_list
                            # 只处理单季含集的种子
                            if len(torrent_season) != 1 or torrent_season[0] != need_season:
                                continue
                            # 种子集列表
                            torrent_episodes = set(meta.episode_list)
                            # 整季的不处理
                            if not torrent_episodes:
                                continue
                            # 上游对本候选施加的允许集（如洗版按集允许列表）裁剪本季缺集，得到真正可下载范围。
                            effective_need = __apply_allowed_episodes(need_episodes, context)
                            if not effective_need:
                                continue
                            if __requires_complete_coverage(tv):
                                # 完整覆盖任务要求候选集数覆盖目标范围，同时遵守候选允许集与 effective_need 交集约束。
                                required_episodes = __get_required_episodes(need_mid, need_season)
                                allowed_ok = (
                                    context.allowed_episodes is None
                                    or required_episodes.issubset(set(context.allowed_episodes))
                                )
                                match_episodes = (
                                    bool(required_episodes)
                                    and allowed_ok
                                    and required_episodes.issubset(torrent_episodes)
                                    and bool(required_episodes.intersection(effective_need))
                                )
                            else:
                                # 普通缺集下载保持原语义：候选自身必须是所需集的子集。
                                match_episodes = torrent_episodes.issubset(effective_need)
                            if match_episodes:
                                selected_episodes = required_episodes if __requires_complete_coverage(tv) else None
                                logger.info(f"开始下载 {meta.title} ...")
                                download_id = self.download_single(context, episodes=selected_episodes,
                                                                   save_path=save_path,
                                                                   channel=channel, source=source,
                                                                   userid=userid, username=username,
                                                                   downloader=downloader,
                                                                   custom_words=custom_words,
                                                                   subscribe_id=subscribe_id,
                                                                   version_rule_id=version_rule_id,
                                                                   version_settings=version_settings)
                                if download_id:
                                    # 下载成功
                                    if __requires_complete_coverage(tv):
                                        context.confirmed_full_coverage = True
                                    logger.info(f"{meta.title} 添加下载成功")
                                    downloaded_list.append(context)
                                    # 更新仍需集数
                                    need_episodes = __update_episodes(
                                        _mid=need_mid,
                                        _need=need_episodes,
                                        _sea=need_season,
                                        _current=selected_episodes or torrent_episodes,
                                    )
                                    logger.info(f"季 {need_season} 剩余需要集：{need_episodes}")
                                else:
                                    __remember_context_failure(context)

        # 仍然缺失的剧集，从整季中选择需要的集数文件下载，仅支持QB和TR
        if no_exists:
            logger.info(f"开始电视剧多集拆包匹配：{no_exists}")
            # TMDBID列表
            no_exists_list = list(no_exists)
            for need_mid in no_exists_list:
                # dict[season, [NotExistMediaInfo]]
                need_tv = no_exists.get(need_mid)
                if not need_tv:
                    continue
                # 需要季列表
                need_tv_list = list(need_tv)
                # 循环需要季
                for sea in need_tv_list:
                    # NotExistMediaInfo
                    tv = need_tv.get(sea)
                    if not tv:
                        continue
                    # 当前需要季
                    need_season = sea
                    # 当前需要集
                    need_episodes = tv.episodes
                    if __requires_complete_coverage(tv):
                        continue
                    # 本季 0 集入库（episodes == []）时展开目标集区间参与拆包匹配，不再直接跳过。
                    if not need_episodes:
                        need_episodes = __resolve_target_episodes(tv)
                    # 没有有效目标集的不处理
                    if not need_episodes:
                        continue
                    # 循环种子
                    for context in contexts:
                        if global_vars.is_system_stopped:
                            break
                        # 媒体信息
                        media = context.media_info
                        # 识别元数据
                        meta = context.meta_info
                        # 种子信息
                        torrent = context.torrent_info
                        # 非剧集不处理
                        if media.type != MediaType.TV:
                            continue
                        # 不重复添加
                        if context in downloaded_list:
                            continue
                        if __is_context_in_failure_cooldown(context):
                            continue
                        # 没有需要集后退出
                        if not need_episodes:
                            break
                        # 上游对本候选施加的允许集（如洗版按集允许列表）裁剪本季缺集，得到真正可下载范围。
                        effective_need = __apply_allowed_episodes(need_episodes, context)
                        if not effective_need:
                            continue
                        torrent_season = meta.season_list or [1]
                        # 选中一个单季整季的或单季包括需要的所有集的
                        if self._matches_media_identity(media, need_mid) \
                                and (not meta.episode_list
                                     or set(meta.episode_list).intersection(effective_need)) \
                                and len(torrent_season) == 1 \
                                and torrent_season[0] == need_season:
                            # 优先复用阶段一已拉取的种子内容，否则下载种子检查集数
                            cached = prefetched_torrents.get(id(context))
                            if cached is not None:
                                content, torrent_files = cached
                            else:
                                logger.info(f"开始下载种子 {torrent.title} ...")
                                download_errors = []
                                content, _, torrent_files = self._probe_download_torrent(
                                    torrent,
                                    on_failure=download_errors.append,
                                )
                                if not content:
                                    logger.info(f"{torrent.title} 种子下载失败！")
                                    self._record_download_failure(
                                        context=context,
                                        error_msg=download_errors[-1] if download_errors else "下载种子内容为空",
                                        downloader=downloader,
                                        source=source,
                                        episode_probe=True,
                                    )
                                    __remember_context_failure(context)
                                    continue
                                if isinstance(content, str):
                                    logger.warning(f"{meta.org_string} 下载地址是磁力链，无法解析种子文件集数")
                                    continue
                            # 种子全部集
                            torrent_episodes = TorrentHelper().get_torrent_episodes(
                                torrent_files,
                                custom_words=custom_words.splitlines() if custom_words else None,
                                episode_selection=episode_selection_for_context(context),
                            )
                            logger.info(f"{torrent.site_name} - {meta.org_string} 解析种子文件集数：{torrent_episodes}")
                            # 选中的集
                            selected_episodes = set(torrent_episodes).intersection(effective_need)
                            if not selected_episodes:
                                logger.info(f"{torrent.site_name} - {torrent.title} 没有需要的集，跳过...")
                                continue
                            logger.info(f"{torrent.site_name} - {torrent.title} 选中集数：{selected_episodes}")
                            # 添加下载
                            logger.info(f"开始下载 {torrent.title} ...")
                            download_id = self.download_single(
                                context=context,
                                torrent_content=content,
                                episodes=selected_episodes,
                                save_path=save_path,
                                channel=channel,
                                source=source,
                                userid=userid,
                                username=username,
                                downloader=downloader,
                                custom_words=custom_words,
                                subscribe_id=subscribe_id,
                                version_rule_id=version_rule_id,
                                version_settings=version_settings
                            )
                            if not download_id:
                                __remember_context_failure(context)
                                continue
                            # 下载成功
                            logger.info(f"{torrent.title} 添加下载成功")
                            downloaded_list.append(context)
                            # 更新种子集数范围
                            begin_ep = min(torrent_episodes)
                            end_ep = max(torrent_episodes)
                            meta.set_episodes(begin=begin_ep, end=end_ep)
                            meta.set_episode_list(torrent_episodes)
                            # 更新仍需集数
                            need_episodes = __update_episodes(_mid=need_mid,
                                                              _need=need_episodes,
                                                              _sea=need_season,
                                                              _current=selected_episodes)
                            logger.info(f"季 {need_season} 剩余需要集：{need_episodes}")

        # 返回下载的资源，剩下没下完的
        logger.info(f"成功下载种子数：{len(downloaded_list)}，剩余未下载的剧集：{no_exists}")
        return downloaded_list, no_exists

    @staticmethod
    def _whole_season_missing(episodes: List[int], total: int, episode_end: int = 0) -> List[int]:
        """
        计算一季完全未入库时的缺集列表。

        手工订阅末集号裁短本季，或恰好覆盖累计编号的整季时，写出目标范围；
        超过本季已知末集号时沿用整季标记。仅提供集数的调用继续在季初连续且两种口径一致时写出显式目标集。

        :param episodes: 本季全部集号
        :param total: 本季有效总集数，调用方已保证为正
        :param episode_end: 显式末集号；未指定或早于季首时为 0
        :return: 显式目标集；空列表表示按整季处理
        """
        if episode_end:
            first = min(episodes)
            last = max(episodes)
            if episode_end < last or (first != 1 and episode_end == last):
                return list(range(first, episode_end + 1))
            return []
        if total >= len(episodes):
            return []
        target = sorted(episodes)[:total]
        if target[-1] != total:
            return []
        return target

    @staticmethod
    def _get_mediaserver_names() -> List[str]:
        """获取已启用的媒体服务器名称列表。"""
        try:
            configs = MediaServerHelper().get_configs()
        except Exception:
            return []
        if isinstance(configs, dict):
            return [str(name) for name in configs.keys() if name]
        return [
            str(config.name)
            for config in (configs or [])
            if getattr(config, "name", None)
        ]

    def _media_exists_with_server_cache(
        self,
        mediainfo: MediaInfo,
        mediaserver: MediaServerOper,
        query: Dict[str, Any],
        *,
        raise_on_query_failure: bool = False,
    ) -> Optional[ExistMediaInfo]:
        """
        按媒体服务器隔离缓存条目，并合并各服务器已确认存在的剧集。

        :param mediainfo: 本次查询的媒体信息
        :param mediaserver: 媒体服务器缓存操作对象
        :param query: 本次查询的媒体服务器缓存参数
        :param raise_on_query_failure: 任一服务器剧集查询失败时抛 MediaServerQueryError，
            避免用其他服务器的部分集数推断缺失；默认 False 时保留已确认结果
        :return: 已确认存在的媒体信息；宽松模式全部失败时返回 query_failed=True 的结果；未找到返回 None
        :raises MediaServerQueryError: 任一剧集查询失败且 raise_on_query_failure 为 True
        """
        server_names = self._get_mediaserver_names()
        if not server_names:
            itemid = mediaserver.get_item_id(**query)
            return self.media_exists(
                mediainfo=mediainfo,
                itemid=itemid,
                raise_on_query_failure=raise_on_query_failure,
            )
        combined: Optional[ExistMediaInfo] = None
        seasons: Dict[int, set] = {}
        failed_servers: List[str] = []
        query_failure: Optional[ExistMediaInfo] = None
        for server in server_names:
            itemid = mediaserver.get_item_id(server=server, **query)
            try:
                exists = self.media_exists(
                    mediainfo=mediainfo,
                    itemid=itemid,
                    server=server,
                    raise_on_query_failure=raise_on_query_failure,
                )
            except MediaServerQueryError:
                # 收集失败并继续查询其余服务器；严格口径不能据部分结果推断缺集。
                failed_servers.append(server)
                continue
            if isinstance(exists, ExistMediaInfo) and exists.query_failed:
                failed_servers.append(server)
                query_failure = exists
                continue
            if exists:
                if mediainfo.type != MediaType.TV:
                    return exists
                combined = combined or exists
                for season, episodes in (exists.seasons or {}).items():
                    seasons.setdefault(season, set()).update(episodes)
        if failed_servers and raise_on_query_failure:
            raise MediaServerQueryError(
                f"媒体库查询失败，未能确认 {mediainfo.title_year} 是否已入库：{', '.join(failed_servers)}"
            )
        if combined:
            return combined.model_copy(update={
                "seasons": {season: sorted(episodes) for season, episodes in seasons.items()},
                "query_failed": False,
            })
        if query_failure is not None:
            return query_failure
        return None

    def get_no_exists_info(self, meta: MetaBase,
                           mediainfo: MediaInfo,
                           no_exists: Dict[int, Dict[int, NotExistMediaInfo]] = None,
                           totals: Dict[int, int] = None,
                           *,
                           totals_are_episode_numbers: bool = False,
                           raise_on_query_failure: bool = False,
                           start_episodes: Optional[Dict[int, int]] = None,
                           ) -> Tuple[bool, Dict[Union[int, str], Dict[int, NotExistMediaInfo]]]:
        """
        检查媒体库，查询是否存在，对于剧集同时返回不存在的季集信息。

        :param meta: 元数据
        :param mediainfo: 已识别的媒体信息，指定剧集组时重新识别对应的季集结构
        :param no_exists: 在调用该方法前已经存储的不存在的季集信息，有传入时该函数搜索的内容将会叠加后输出
        :param totals: 电视剧每季的总集数；非正数视为未指定
        :param totals_are_episode_numbers: 指定的总集数为季内末集号；早于季首时沿用原有集数口径
        :param raise_on_query_failure: 电影或剧集媒体库查询失败时抛 MediaServerQueryError 而不是误判未入库；
            默认 False 保持既有行为，仅订阅等需要区分失败与未找到的调用方传入 True
        :return: 当前媒体是否完整存在于媒体库，以及各标题缺失的季集映射
        :raises MediaServerQueryError: 媒体库查询失败且 raise_on_query_failure 为 True 时
        """
        media_source, media_id = resolve_media_identity(media=mediainfo)

        def __append_no_exists(_season: int, _episodes: list, _total: int, _start: int):
            """
            添加不存在的季集信息
            {tmdbid: [
                "season": int,
                "episodes": list,
                "total_episode": int,
                "start_episode": int
            ]}
            """
            mediakey = build_media_key(media_source, media_id)
            if not no_exists.get(mediakey):
                no_exists[mediakey] = {
                    _season: NotExistMediaInfo(
                        season=_season,
                        episodes=_episodes,
                        total_episode=_total,
                        start_episode=_start
                    )
                }
            else:
                no_exists[mediakey][_season] = NotExistMediaInfo(
                    season=_season,
                    episodes=_episodes,
                    total_episode=_total,
                    start_episode=_start
                )

        if not no_exists:
            no_exists = {}

        if not totals:
            totals = {}

        mediaserver = MediaServerOper()
        if mediainfo.type == MediaType.MOVIE:
            # 电影：透传 raise_on_query_failure，避免媒体库查询失败被误判为未入库
            exists_movies: Optional[ExistMediaInfo] = self._media_exists_with_server_cache(
                mediainfo=mediainfo,
                mediaserver=mediaserver,
                query={
                    "mtype": mediainfo.type.value,
                    "title": mediainfo.title,
                    "tmdbid": mediainfo.tmdb_id,
                },
                raise_on_query_failure=raise_on_query_failure,
            )
            if isinstance(exists_movies, ExistMediaInfo) and exists_movies.query_failed:
                if raise_on_query_failure:
                    raise MediaServerQueryError(
                        f"媒体库查询失败，未能确认电影 {mediainfo.title_year} 是否已入库"
                    )
                logger.warning(f"媒体库电影查询失败，暂不判定已入库：{mediainfo.title_year}")
                return False, {}
            if exists_movies:
                logger.info(f"媒体库中已存在电影：{mediainfo.title_year}")
                return True, {}
            return False, {}
        else:
            # 请求中的季信息可能来自默认排序，选择剧集组后必须按该组重新识别。
            episode_group = getattr(mediainfo, "episode_group", None)
            if not mediainfo.seasons or episode_group:
                mediainfo: MediaInfo = self.recognize_media(mtype=mediainfo.type,
                                                            tmdbid=mediainfo.tmdb_id,
                                                            doubanid=mediainfo.douban_id,
                                                            bangumiid=mediainfo.bangumi_id,
                                                            anilistid=mediainfo.anilist_id,
                                                            source=media_source,
                                                            mediaid=media_id,
                                                            episode_group=episode_group)
                if not mediainfo:
                    logger.error(f"媒体信息识别失败！")
                    return False, {}
                if not mediainfo.seasons:
                    logger.error(f"媒体信息中没有季集信息：{mediainfo.title_year}")
                    return False, {}
            # 电视剧：按媒体服务器隔离缓存并合并已确认剧集
            exists_tvs: Optional[ExistMediaInfo] = self._media_exists_with_server_cache(
                mediainfo=mediainfo,
                mediaserver=mediaserver,
                query={
                    "mtype": mediainfo.type.value,
                    "title": mediainfo.title,
                    "tmdbid": mediainfo.tmdb_id,
                    "season": mediainfo.season,
                },
                raise_on_query_failure=raise_on_query_failure,
            )
            if isinstance(exists_tvs, ExistMediaInfo) and exists_tvs.query_failed:
                if raise_on_query_failure:
                    raise MediaServerQueryError(
                        f"媒体库查询失败，未能确认 {mediainfo.title_year} 是否已入库"
                    )
                logger.warning(f"媒体库季集查询失败，暂不更新缺集信息：{mediainfo.title_year}")
                return False, {}
            existing_seasons = (exists_tvs.seasons or {}) if exists_tvs else {}
            target_seasons = set(meta.season_list or []) if meta.sea else set()
            checked_seasons: set[int] = set()
            for season, episodes in mediainfo.seasons.items():
                if not episodes or (meta.sea and season not in meta.season_list):
                    continue
                checked_seasons.add(season)
                sub_start = start_episodes.get(season) if isinstance(start_episodes, dict) else None
                added_e00 = sub_start == 0 and 0 not in episodes
                effective_episodes = [0, *episodes] if added_e00 else list(episodes)
                first = min(effective_episodes)
                max_media_ep = max(effective_episodes)
                total_override = max(totals.get(season) or 0, 0)
                if total_override:
                    season_total = total_override
                elif 0 in effective_episodes and max_media_ep > 0:
                    season_total = max_media_ep
                else:
                    season_total = len(effective_episodes)
                if totals_are_episode_numbers and total_override >= first:
                    episode_end = total_override
                elif 0 in effective_episodes and total_override:
                    if (
                        0 in episodes
                        and total_override == len(episodes)
                        and max_media_ep == total_override - 1
                    ):
                        episode_end = max_media_ep
                    else:
                        episode_end = total_override
                else:
                    episode_end = 0
                exist_episodes = existing_seasons.get(season)
                if exist_episodes:
                    episode_range = range(first, (episode_end or first + season_total - 1) + 1)
                    target_episodes = episode_range if total_override else effective_episodes
                    lack_episodes = sorted(set(target_episodes).difference(set(exist_episodes)))
                    if not lack_episodes:
                        continue
                    first = lack_episodes[0]
                elif added_e00:
                    range_end = episode_end or max_media_ep
                    lack_episodes = list(range(0, range_end + 1))
                else:
                    lack_episodes = self._whole_season_missing(effective_episodes, season_total, episode_end)
                __append_no_exists(
                    _season=season,
                    _episodes=lack_episodes,
                    _total=season_total,
                    _start=first,
                )
            # 若目标季尚不在 mediainfo.seasons 中或 episodes 为空，绝不能因媒体库已有其他季而误判已完整入库
            all_target_seasons_checked = bool(checked_seasons) and (
                not target_seasons or target_seasons.issubset(checked_seasons)
            )
            if not all_target_seasons_checked:
                logger.info(
                    f"{mediainfo.title_year} 目标季缺少有效集数信息"
                    f"（目标季：{sorted(target_seasons) or '全部'}，已核验季：{sorted(checked_seasons)}），"
                    "不判定为已完整入库"
                )
            if exists_tvs and no_exists:
                logger.debug(f"媒体库中已存在部分剧集，缺失：{no_exists}")
            return bool(exists_tvs) and all_target_seasons_checked and not no_exists, no_exists

    _download_page_size = 5

    def remote_downloading(
            self,
            arg_str: str = "",
            channel: MessageChannel = None,
            userid: Union[str, int] = None,
            source: Optional[str] = None,
            username: Optional[str] = None,
    ) -> None:
        """
        创建 /downloading 交互会话并展示下载任务控制台。
        """
        request = download_interaction_manager.create_or_replace(
            user_id=userid,
            command="/downloading",
            channel=channel,
            source=source,
            username=username,
        )
        normalized_arg = (arg_str or "").strip()
        if normalized_arg and self.handle_text_interaction(
                channel=channel,
                source=source,
                userid=userid,
                username=username or "",
                text=normalized_arg,
        ):
            return
        self._render_download_interaction(
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
        )

    @staticmethod
    def parse_callback(callback_data: str) -> Optional[Tuple[str, str]]:
        """
        解析 /downloading 按钮回调，动作参数仍使用短哈希。
        """
        if not callback_data.startswith("downloading:"):
            return None
        parts = callback_data.split(":", 2)
        if len(parts) != 3 or not parts[1] or not parts[2]:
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
        处理下载控制台的翻页、任务控制和删除确认回调。
        """
        parsed = self.parse_callback(callback_data)
        if not parsed:
            return False
        request_id, action = parsed
        request = download_interaction_manager.get_by_id(request_id, userid)
        if not request:
            self.post_message(Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="下载交互已失效，请重新发送 /downloading",
                save_history=False,
            ))
            return True

        request.channel = channel
        request.source = source
        request.username = username
        if action == "close":
            download_interaction_manager.remove(request.request_id)
            update_or_post_message(
                chain=self,
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="下载管理",
                text="下载交互已结束",
                original_message_id=original_message_id,
                original_chat_id=original_chat_id,
            )
            return True

        notice = None
        action_name, _, short_hash = action.partition(":")
        if action == "page-prev":
            request.page = max(0, request.page - 1)
            request.awaiting_input = None
        elif action == "page-next":
            request.page += 1
            request.awaiting_input = None
        elif action in {"refresh", "cancel"}:
            request.awaiting_input = None
        elif action_name in {"toggle", "pause", "resume", "askdel", "cfmdel"}:
            torrents = self._get_download_queue()
            if action_name == "cfmdel":
                notice = self._confirm_delete(
                    request=request,
                    torrents=torrents,
                    short_hash=short_hash,
                )
                request.awaiting_input = None
            else:
                torrent = self._find_torrent_by_short_hash(torrents, short_hash)
                if not torrent:
                    request.awaiting_input = None
                    notice = "未找到对应下载任务，列表已刷新"
                elif action_name == "askdel":
                    request.awaiting_input = f"confirm_delete:{torrent.hash}"
                else:
                    request.awaiting_input = None
                    if action_name == "toggle":
                        oper = (
                            "start"
                            if torrent.state == DownloadTaskState.PAUSED.value
                            else "stop"
                        )
                    else:
                        oper = "start" if action_name == "resume" else "stop"
                    notice = self._change_torrent_state(torrent, oper)

        self._render_download_interaction(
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
        处理纯文本渠道的下载任务控制指令。
        """
        request = download_interaction_manager.get_by_user(userid)
        if not request:
            return False
        request.channel = channel
        request.source = source
        request.username = username

        normalized = (text or "").strip()
        lowered = normalized.lower()
        if lowered in {"q", "退出", "关闭", "quit", "exit"}:
            download_interaction_manager.remove(request.request_id)
            self.post_message(Notification(
                channel=channel,
                source=source,
                userid=userid,
                username=username,
                title="下载交互已结束",
                save_history=False,
            ))
            return True

        notice = None
        if lowered in {"n", "next", "下一页"}:
            request.page += 1
            request.awaiting_input = None
        elif lowered in {"b", "prev", "上一页"}:
            request.page = max(0, request.page - 1)
            request.awaiting_input = None
        elif lowered in {"f", "刷新", "refresh", "列表", "list"}:
            request.awaiting_input = None
        elif lowered in {"取消", "cancel", "返回", "back"}:
            request.awaiting_input = None
        elif (
                request.awaiting_input
                and request.awaiting_input.startswith("confirm_delete:")
                and lowered in {"确认", "确认删除", "y", "yes", "confirm"}
        ):
            full_hash = request.awaiting_input.split(":", 1)[1]
            notice = self._confirm_delete(
                request=request,
                torrents=self._get_download_queue(),
                short_hash=full_hash[:10],
            )
            request.awaiting_input = None
        else:
            command_match = re.fullmatch(r"([prd])\s+(\d+)", lowered)
            if not command_match:
                self.post_message(Notification(
                    channel=channel,
                    source=source,
                    userid=userid,
                    username=username,
                    title="下载管理",
                    text=self._download_usage_hint(),
                    save_history=False,
                ))
                return True
            command, index_text = command_match.groups()
            torrents = self._get_download_queue()
            index = int(index_text)
            torrent = torrents[index - 1] if 0 < index <= len(torrents) else None
            if not torrent or not torrent.hash:
                notice = f"未找到序号 {index} 对应的下载任务"
            elif command == "d":
                request.awaiting_input = f"confirm_delete:{torrent.hash}"
            else:
                request.awaiting_input = None
                notice = self._change_torrent_state(
                    torrent,
                    "stop" if command == "p" else "start",
                )

        self._render_download_interaction(
            request=request,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            notice=notice,
        )
        return True

    def _render_download_interaction(
            self,
            request: PendingSlashInteraction,
            channel: MessageChannel,
            source: Optional[str],
            userid: Union[str, int],
            username: Optional[str],
            original_message_id: Optional[Union[str, int]] = None,
            original_chat_id: Optional[str] = None,
            notice: Optional[str] = None,
    ) -> None:
        """
        查询最新队列并原地渲染下载控制台当前页面。
        """
        torrents = self._get_download_queue()
        page_torrents, page, total_pages = page_items(
            torrents,
            request.page,
            self._download_page_size,
        )
        request.page = page
        is_telegram_rich = (
            channel == MessageChannel.Telegram
            and supports_interaction_buttons(channel)
            and is_telegram_rich_enabled(source=source)
        )
        parse_mode: Optional[str] = "HTML" if is_telegram_rich else None

        if is_telegram_rich:
            sections: List[str] = []
            if notice:
                sections.append(f"<p><b>{html_utils.escape(notice)}</b></p>")
            awaiting_torrent = self._get_awaiting_torrent(request, torrents)
            if awaiting_torrent:
                sections.append(
                    "<p>⚠️ <b>确认删除任务</b>："
                    f"<b>{html_utils.escape(self._download_torrent_name(awaiting_torrent))}</b><br>"
                    f"<code>{html_utils.escape(str(awaiting_torrent.title or awaiting_torrent.name or '-'))}</code><br>"
                    "此操作会删除下载任务及文件，请确认。</p>"
                )
            if sections:
                sections.append("<hr/>")
            if page_torrents:
                sections.append(
                    self._format_download_list_html(
                        page_torrents,
                        start_index=page * self._download_page_size + 1,
                    )
                )
            else:
                sections.append("<p>当前下载队列没有未完成任务。</p>")
            sections.append(
                f"<footer>第 {page + 1}/{total_pages} 页，共 {len(torrents)} 个任务</footer>"
            )
            rendered_text = "\n".join(sections)
        else:
            sections = [notice] if notice else []
            awaiting_torrent = self._get_awaiting_torrent(request, torrents)
            if awaiting_torrent:
                sections.append(
                    f"⚠️ 确认删除任务：{self._download_torrent_name(awaiting_torrent)}\n"
                    "此操作会删除下载任务及文件，请确认。"
                )
            if page_torrents:
                sections.append(self._format_download_list(
                    page_torrents,
                    channel=channel,
                    start_index=page * self._download_page_size + 1,
                ))
            else:
                sections.append("当前下载队列没有未完成任务。")
            sections.append(f"第 {page + 1}/{total_pages} 页，共 {len(torrents)} 个任务")
            if not supports_interaction_buttons(channel):
                sections.append(self._download_usage_hint())
            rendered_text = "\n\n".join(sections)

        buttons = None
        if supports_interaction_buttons(channel):
            if awaiting_torrent:
                buttons = [[
                    {
                        "text": "确认删除任务",
                        "callback_data": (
                            f"downloading:{request.request_id}:cfmdel:"
                            f"{awaiting_torrent.hash[:10]}"
                        ),
                        "style": "danger",
                    },
                    {
                        "text": "取消",
                        "callback_data": f"downloading:{request.request_id}:cancel",
                    },
                ]]
            else:
                buttons = self._build_download_buttons(
                    request=request,
                    torrents=page_torrents,
                    page=page,
                    total_pages=total_pages,
                )

        update_or_post_message(
            chain=self,
            channel=channel,
            source=source,
            userid=userid,
            username=username,
            title="下载管理",
            text=rendered_text,
            buttons=buttons,
            original_message_id=original_message_id,
            original_chat_id=original_chat_id,
            parse_mode=parse_mode,
        )

    @staticmethod
    def _is_zero_transfer_speed(formatted_speed: str) -> bool:
        """判断格式化后的速率字符串是否为零速率（如 0B / 0.0B / 0）。"""
        return bool(re.fullmatch(r"0(?:\.0+)?\s*[bB]?", formatted_speed.strip()))

    def _format_download_list_html(
            self,
            torrents: List[DownloaderTorrent],
            start_index: int,
    ) -> str:
        """
        以 Telegram Rich HTML 单张紧凑表格聚合展示下载队列：
        - 左列展示片名与柔和次要元信息（下载器 · 站点 · 大小）；
        - 右列展示进度/状态与非零速率/有效剩余时间（过滤 0.0B/s 与「未知」噪音）；
        - 冗长的原始种子文件名收进默认折叠的 `<details>`，保持主视图清爽不割裂。
        """
        rows = [
            '<tr><th align="center">#</th><th align="left">任务</th>'
            '<th align="right">进度 / 速率</th></tr>'
        ]
        seed_items: List[str] = []
        for index, torrent in enumerate(torrents, start=start_index):
            display_name = self._download_torrent_name(torrent)
            name_html = html_utils.escape(display_name)
            paused = torrent.state == DownloadTaskState.PAUSED.value
            state_text = "已暂停" if paused else "下载中"
            progress = float(torrent.progress or 0)

            downloader = str(torrent.downloader or "").strip()
            site_name = str(torrent.site_name or "").strip()
            size_str = StringUtils.str_filesize(torrent.size or 0)
            meta_parts = [
                html_utils.escape(part)
                for part in (downloader, site_name, size_str)
                if part and part != "-"
            ]
            task_cell = (
                f"<b>{name_html}</b><br>{' · '.join(meta_parts)}"
                if meta_parts
                else f"<b>{name_html}</b>"
            )

            dl_str = StringUtils.str_filesize(torrent.dlspeed or 0)
            ul_str = StringUtils.str_filesize(torrent.upspeed or 0)
            raw_left = str(torrent.left_time or "").strip()
            valid_left = raw_left if raw_left and raw_left not in {"未知", "-", "∞"} else ""

            speed_parts: List[str] = []
            if not self._is_zero_transfer_speed(dl_str):
                speed_parts.append(f"↓ {html_utils.escape(dl_str)}/s")
            if not self._is_zero_transfer_speed(ul_str):
                speed_parts.append(f"↑ {html_utils.escape(ul_str)}/s")
            if not paused and valid_left:
                speed_parts.append(html_utils.escape(valid_left))

            status_head = f"<b>{progress:.1f}%</b> · {state_text}"
            if speed_parts:
                status_cell = f"{status_head}<br>{' · '.join(speed_parts)}"
            elif paused:
                status_cell = status_head
            else:
                status_cell = f"{status_head}<br>等待连接"

            rows.append(
                f'<tr><td align="center"><b>{index}</b></td>'
                f'<td align="left">{task_cell}</td>'
                f'<td align="right">{status_cell}</td></tr>'
            )

            raw_seed = str(torrent.title or torrent.name or "").strip()
            if raw_seed and raw_seed != display_name:
                seed_items.append(
                    f"<li><b>#{index}</b> <code>{html_utils.escape(raw_seed)}</code></li>"
                )

        table_html = f'<table bordered striped compact>{"".join(rows)}</table>'
        if not seed_items:
            return table_html
        details_html = (
            f"<details><summary>📋 查看种子原名（{len(seed_items)}）</summary>"
            f"<ul>{''.join(seed_items)}</ul></details>"
        )
        return f"{table_html}\n{details_html}"

    def _build_download_buttons(
            self,
            request: PendingSlashInteraction,
            torrents: List[DownloaderTorrent],
            page: int,
            total_pages: int,
    ) -> List[List[dict]]:
        """
        构造任务控制、翻页、刷新和关闭按钮，回调仅携带十位短哈希。
        """
        buttons = []
        for index, torrent in enumerate(torrents, start=page * self._download_page_size + 1):
            if not torrent.hash:
                continue
            short_hash = torrent.hash[:10]
            paused = torrent.state == DownloadTaskState.PAUSED.value
            toggle_btn: dict = {
                "text": f"{'继续' if paused else '暂停'} {index}",
                "callback_data": f"downloading:{request.request_id}:toggle:{short_hash}",
            }
            buttons.append([
                toggle_btn,
                {
                    "text": f"删除 {index}",
                    "callback_data": f"downloading:{request.request_id}:askdel:{short_hash}",
                    "style": "danger",
                },
            ])
        buttons.extend(build_navigation_buttons(
            "downloading",
            request,
            page,
            total_pages,
            refresh_action="refresh",
        ))
        buttons.append([
            {
                "text": "刷新",
                "callback_data": f"downloading:{request.request_id}:refresh",
            },
            {
                "text": "关闭",
                "callback_data": f"downloading:{request.request_id}:close",
            },
        ])
        return buttons

    def _get_download_queue(self) -> List[DownloaderTorrent]:
        """
        合并活动下载和暂停中的未完成任务，并避免重复任务。
        """
        torrents = list(self.downloading() or [])
        existing = {(torrent.downloader, torrent.hash) for torrent in torrents}
        paused_torrents = self.list_torrents(status=TorrentQueryStatus.PAUSED) or []
        pending_paused = [
            torrent
            for torrent in paused_torrents
            if (torrent.progress or 0) < 100
            and (torrent.downloader, torrent.hash) not in existing
        ]
        self._attach_download_history(pending_paused)
        torrents.extend(pending_paused)
        return torrents

    def _change_torrent_state(self, torrent: DownloaderTorrent, oper: str) -> str:
        """
        暂停或继续任务并返回面板顶部操作结果。
        """
        success = self.set_downloading(torrent.hash, oper, name=torrent.downloader)
        name = self._download_torrent_name(torrent)
        if oper == "start":
            return f"✅ 已继续：{name}" if success else f"❌ 继续失败：{name}"
        return f"✅ 已暂停：{name}" if success else f"❌ 暂停失败：{name}"

    def _confirm_delete(
            self,
            request: PendingSlashInteraction,
            torrents: List[DownloaderTorrent],
            short_hash: str,
    ) -> str:
        """
        校验删除确认态后按完整哈希删除任务并返回操作结果。
        """
        awaiting_input = request.awaiting_input or ""
        if not awaiting_input.startswith("confirm_delete:"):
            return "删除确认已失效，请重新选择任务"
        full_hash = awaiting_input.split(":", 1)[1]
        if not short_hash or not full_hash.lower().startswith(short_hash.lower()):
            return "删除确认与所选任务不一致，请重新选择"
        torrent = next(
            (
                item
                for item in torrents
                if item.hash and item.hash.lower() == full_hash.lower()
            ),
            None,
        )
        if not torrent:
            return "任务已不在下载队列中，列表已刷新"
        success = self.remove_torrents(hashs=full_hash, downloader=torrent.downloader)
        name = self._download_torrent_name(torrent)
        return f"✅ 已删除：{name}" if success else f"❌ 删除失败：{name}"

    @staticmethod
    def _get_awaiting_torrent(
            request: PendingSlashInteraction,
            torrents: List[DownloaderTorrent],
    ) -> Optional[DownloaderTorrent]:
        """
        返回当前等待删除确认的任务。
        """
        awaiting_input = request.awaiting_input or ""
        if not awaiting_input.startswith("confirm_delete:"):
            return None
        full_hash = awaiting_input.split(":", 1)[1].lower()
        return next(
            (
                torrent
                for torrent in torrents
                if torrent.hash and torrent.hash.lower() == full_hash
            ),
            None,
        )

    @staticmethod
    def _find_torrent_by_short_hash(
            torrents: List[DownloaderTorrent],
            short_hash: str,
    ) -> Optional[DownloaderTorrent]:
        """
        使用十位短哈希唯一匹配当前队列任务。
        """
        if not short_hash:
            return None
        matches = [
            torrent
            for torrent in torrents
            if torrent.hash and torrent.hash.lower().startswith(short_hash.lower())
        ]
        return matches[0] if len(matches) == 1 else None

    @staticmethod
    def _download_torrent_name(torrent: DownloaderTorrent) -> str:
        """
        优先返回媒体标题和季集，否则返回种子标题。
        """
        media = torrent.media or {}
        if media.get("title"):
            return " ".join(
                str(value)
                for value in (
                    media.get("title"),
                    media.get("season"),
                    media.get("episode"),
                )
                if value
            )
        return torrent.title or torrent.name or torrent.hash or "未命名任务"

    def _format_download_list(
            self,
            torrents: List[DownloaderTorrent],
            channel: Optional[MessageChannel],
            start_index: int,
    ) -> str:
        """
        按全局序号展示任务标题、来源、体积、进度、速率和剩余时间。
        """
        lines = []
        use_markdown = supports_markdown(channel)
        for index, torrent in enumerate(torrents, start=start_index):
            name = self._download_torrent_name(torrent)
            lines.append(f"{index}. **{name}**" if use_markdown else f"{index}. {name}")
            if torrent.media and torrent.media.get("title"):
                lines.append(f"   种子：{torrent.title or torrent.name or '-'}")
            state_text = (
                "⏸️ 已暂停"
                if torrent.state == DownloadTaskState.PAUSED.value
                else "⬇️ 下载中"
            )
            lines.append(
                f"   下载器：{torrent.downloader or '-'} | 站点：{torrent.site_name or '-'}"
            )
            lines.append(
                f"   大小：{StringUtils.str_filesize(torrent.size or 0)}"
                f" | 进度：{float(torrent.progress or 0):.1f}% | 状态：{state_text}"
            )
            lines.append(
                f"   下载：{StringUtils.str_filesize(torrent.dlspeed or 0)}/s"
                f" | 上传：{StringUtils.str_filesize(torrent.upspeed or 0)}/s"
                f" | 剩余：{torrent.left_time or '未知'}"
            )
        return "\n".join(lines)

    @staticmethod
    def _download_usage_hint() -> str:
        """
        返回纯文本下载控制台指令说明。
        """
        return (
            "指令：`p <序号>` 暂停，`r <序号>` 继续，`d <序号>` 删除；"
            "删除后输入 `确认删除`，输入 `取消` 放弃。\n"
            "`n` 下一页，`b` 上一页，`f` 刷新，`q` / `退出` / `关闭` 结束会话。"
        )

    @staticmethod
    def _attach_download_history(torrents: List[DownloaderTorrent]) -> None:
        """
        为队列任务补充下载历史中的媒体和站点信息。
        """
        if not torrents:
            return
        history_map = DownloadHistoryOper().get_by_hashes(
            [torrent.hash for torrent in torrents if torrent.hash]
        )
        for torrent in torrents:
            history = history_map.get(torrent.hash)
            if not history:
                continue
            torrent.media = {
                "tmdbid": history.tmdbid,
                "type": history.type,
                "title": history.title,
                "season": history.seasons,
                "episode": history.episodes,
                "image": history.poster,
                "poster": history.poster,
                "backdrop": history.image,
            }
            torrent.site_name = history.torrent_site
            torrent.userid = history.userid
            torrent.username = history.username

    _TASK_REFERENCE_TAG_PATTERN = re.compile(r"^mp-task-[0-9a-fA-F]{32}$")

    @classmethod
    def _hide_internal_tags(cls, torrent: DownloaderTorrent) -> None:
        """
        从展示标签中移除内部任务追踪标识（如 mp-task-<32hex>），下载器上的原始标签不受影响。

        仅移除完整匹配内部任务标识格式的标签，其余用户标签按原始顺序完整保留。
        """
        if torrent.tags is None:
            return
        remaining = ",".join(
            tag
            for tag in torrent.tags.split(",")
            if not cls._TASK_REFERENCE_TAG_PATTERN.fullmatch(tag.strip())
        )
        if remaining != torrent.tags:
            torrent.tags = remaining

    def downloading(self, name: Optional[str] = None) -> List[DownloaderTorrent]:
        """
        查询正在下载的任务（返回前从展示标签中隐藏内部任务标识，不影响下载器原始标签）
        """
        torrents = self.list_torrents(downloader=name, status=TorrentStatus.DOWNLOADING)
        if not torrents:
            return []

        for torrent in torrents:
            self._hide_internal_tags(torrent)
        self._attach_download_history(torrents)
        return torrents

    def set_downloading(self, hash_str, oper: str, name: Optional[str] = None) -> bool:
        """
        控制下载任务 start/stop
        """
        if oper == "start":
            return self.start_torrents(hashs=[hash_str], downloader=name)
        elif oper == "stop":
            return self.stop_torrents(hashs=[hash_str], downloader=name)
        return False

    def remove_downloading(self, hash_str: str, name: Optional[str] = None) -> bool:
        """
        删除下载任务
        """
        return self.remove_torrents(hashs=[hash_str], downloader=name)

    @eventmanager.register(EventType.DownloadFileDeleted)
    def download_file_deleted(self, event: Event):
        """
        下载文件删除时，同步删除下载任务
        """
        if not event:
            return
        hash_str = event.event_data.get("hash")
        if not hash_str:
            return
        logger.warn(f"检测到下载源文件被删除，删除下载任务（不含文件）：{hash_str}")
        # 先查询种子
        torrents: List[schemas.DownloaderTorrent] = self.list_torrents(hashs=[hash_str])
        if torrents:
            grouped: Dict[Optional[str], List[schemas.DownloaderTorrent]] = {}
            for torrent in torrents:
                grouped.setdefault(getattr(torrent, "downloader", None), []).append(torrent)
            deleted_torrents: List[schemas.DownloaderTorrent] = []
            for dl_name, dl_torrents in grouped.items():
                removed = self.remove_torrents(
                    hashs=[hash_str],
                    delete_file=False,
                    downloader=dl_name,
                )
                if removed:
                    deleted_torrents.extend(dl_torrents)
                else:
                    logger.warning(f"下载器 {dl_name or '默认'} 删除下载任务 {hash_str} 失败")
            if deleted_torrents:
                # 发出下载任务删除事件，如需处理辅种，可监听该事件
                self.eventmanager.send_event(EventType.DownloadDeleted, {
                    "hash": hash_str,
                    "torrents": [torrent.model_dump() for torrent in deleted_torrents]
                })
        else:
            logger.info(f"没有在下载器中查询到 {hash_str} 对应的下载任务")

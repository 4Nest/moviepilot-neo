from __future__ import annotations

import ast
import asyncio
import json
import queue
import re
import threading
import time
from datetime import datetime
from typing import Any, Literal, Optional, List, Dict, Union
from typing import Callable
from urllib.parse import urlsplit

from pathlib import Path
from jinja2.sandbox import ImmutableSandboxedEnvironment, SandboxedEnvironment
from lxml import etree

from app.core.cache import TTLCache
from app.core.config import global_vars
from app.core.context import MediaInfo, TorrentInfo
from app.core.meta import MetaBase
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.db.systemconfig_oper import SystemConfigOper
from app.log import logger
from app.schemas.message import Notification
from app.schemas.tmdb import TmdbEpisode
from app.schemas.transfer import TransferInfo
from app.schemas.types import MediaType, SystemConfigKey
from app.utils.singleton import Singleton, SingletonClass
from app.utils.string import StringUtils
from app.utils.system import SystemUtils


class TemplateContextBuilder:
    """
    模板上下文构建器。

    无状态实现：所有 ``_add_*`` 方法均不持有实例状态，接受并就地修改调用方提供的
    ``context`` 字典。``build`` 每次调用都基于一份新的本地字典装填后返回，
    实例自身不持有任何中间状态——可以被多线程共享调用而不会产生互相串味的
    ``rename_dict``，配合 ``settings.TRANSFER_THREADS > 1`` 的并发整理场景安全。

    保留为类（而非自由函数）是为了向后兼容现有调用方式
    （``TemplateHelper().builder.build(...)``）。
    """

    BT_DESCRIPTION_SUMMARY_HOSTS = {
        "anibt.net", "dmhy.org", "share.dmhy.org", "bangumi.moe",
        "comicat.org", "kisssub.org", "miobt.com",
    }
    MAX_BT_DESCRIPTION_LENGTH = 200
    # 控制字符（除空字节外折叠为空格）与纯点字符串检测正则
    _CONTROL_CHARS_RE = re.compile(r"[\x01-\x1f\x7f]+")
    _PURE_DOTS_RE = re.compile(r"\.+")
    _MULTI_DOTS_RE = re.compile(r"\.{2,}")
    # 蓝光原盘目录名中的 SxxDyy 季号（如 BREAKING_BAD_S01D02）
    _BLURAY_SEASON_DISC_RE = re.compile(
        r"(?:^|[^A-Za-z0-9])S0*(\d{1,3})D0*\d{1,3}(?:[^A-Za-z0-9]|$)",
        re.IGNORECASE,
    )
    # 显式 Specials / S00 标记（用于区分真实特别季与无季号普通剧集）
    _EXPLICIT_SPECIAL_SEASON_RE = re.compile(
        r"(?:^|[\s._\-\[\]()【】])(?:S00(?:E\d+)?|Specials|SPs)(?=$|[\s._\-\[\]()【】])",
        re.IGNORECASE,
    )

    def build(
            self,
            meta: Optional[MetaBase] = None,
            mediainfo: Optional[MediaInfo] = None,
            torrentinfo: Optional[TorrentInfo] = None,
            transferinfo: Optional[TransferInfo] = None,
            file_extension: Optional[str] = None,
            episodes_info: Optional[List[TmdbEpisode]] = None,
            include_raw_objects: bool = True,
            **kwargs
    ) -> Dict[str, Any]:
        """
        构建一次性渲染上下文字典。

        每次调用都新建本地 ``context`` 字典，依次填充各业务来源后返回过滤掉
        None 值的副本，调用之间互不影响。

        :param meta: 媒体元数据
        :param mediainfo: 识别的媒体信息
        :param torrentinfo: 种子信息
        :param transferinfo: 整理结果信息
        :param file_extension: 文件扩展名
        :param episodes_info: 当前季的全部集信息
        :param include_raw_objects: 是否在 dict 里附带原始对象引用（``__meta__`` 等）
        :return: 渲染上下文字典
        """
        context: Dict[str, Any] = {}
        self._add_episode_details(context, meta, episodes_info)
        self._add_media_info(context, mediainfo, meta=meta)
        self._add_transfer_info(context, transferinfo)
        self._add_torrent_info(context, torrentinfo)
        self._add_file_info(context, file_extension)
        if kwargs:
            context.update(kwargs)

        if include_raw_objects:
            self._add_raw_objects(context, meta, mediainfo, torrentinfo, transferinfo, episodes_info)

        # 移除空值
        return {k: v for k, v in context.items() if v is not None}

    @classmethod
    def _add_media_info(
            cls,
            context: Dict[str, Any],
            mediainfo: Optional[MediaInfo],
            meta: Optional[MetaBase] = None,
    ) -> None:
        """
        将 MediaInfo 中的标题、季年份、海报等业务字段就地写入 ``context``。

        会读取 ``context`` 中由 ``_add_episode_details`` 先填好的 ``season`` /
        ``year`` / ``title_year`` 占位，保证电视剧场景下季/年优先沿用 meta 解析值。
        """
        if not mediainfo:
            return
        season_fmt = f"S{mediainfo.season:02d}" if mediainfo.season is not None else None
        source_ids = {
            "themoviedb": mediainfo.tmdb_id,
            "douban": mediainfo.douban_id,
            "bangumi": mediainfo.bangumi_id,
            "anilist": mediainfo.anilist_id,
        }
        media_source = mediainfo.source or next(
            (source for source, media_id in source_ids.items() if media_id is not None),
            None,
        )
        media_id = mediainfo.media_id or source_ids.get(media_source)
        existing_season = context.get("season")
        existing_season_fmt = context.get("season_fmt")
        has_meta_context = "season" in context
        if existing_season not in (None, ""):
            resolved_season = existing_season
            resolved_season_fmt = existing_season_fmt or (
                f"S{int(existing_season):02d}"
                if str(existing_season).isdigit()
                else None
            )
        elif mediainfo.season is not None:
            resolved_season = mediainfo.season
            resolved_season_fmt = existing_season_fmt or season_fmt
        elif getattr(mediainfo, "type", None) == MediaType.TV and has_meta_context:
            # 普通 TV 文件/原盘缺失季号时，先尝试从原盘 SxxDyy 提取季号；
            # 非显式 S00/Specials 则兜底第 1 季，避免 Season {{(season|string).zfill(2)}} 静默落入 Season 00。
            source_hint = " ".join(
                part
                for part in (
                    str(context.get("original_name") or ""),
                    str(getattr(meta, "org_string", "") or "") if meta else "",
                )
                if part
            )
            disc_season_match = cls._BLURAY_SEASON_DISC_RE.search(source_hint)
            if disc_season_match:
                disc_season = int(disc_season_match.group(1))
                resolved_season = str(disc_season)
                resolved_season_fmt = f"S{disc_season:02d}"
            elif cls._EXPLICIT_SPECIAL_SEASON_RE.search(source_hint):
                resolved_season = "0"
                resolved_season_fmt = "S00"
            else:
                resolved_season = "1"
                resolved_season_fmt = "S01"
        else:
            resolved_season = None
            resolved_season_fmt = existing_season_fmt or season_fmt

        base_info = {
            # 标题
            "title": cls.__convert_invalid_characters(mediainfo.title),
            # 英文标题
            "en_title": cls.__convert_invalid_characters(mediainfo.en_title),
            # 原语种标题
            "original_title": cls.__convert_invalid_characters(mediainfo.original_title),
            # 季号
            "season": resolved_season,
            # Sxx
            "season_fmt": resolved_season_fmt,
            # 年份
            "year": mediainfo.year or context.get("year"),
            # 媒体标题 + 年份
            "title_year": cls.__convert_invalid_characters(
                mediainfo.title_year or context.get("title_year")
            ),
        }

        _effective_season = (
            resolved_season
            if resolved_season not in (None, "") and str(resolved_season).isdigit()
            else None
        )
        media_info = {
            # 类型
            "type": mediainfo.type.value if getattr(mediainfo, "type", None) else None,
            # 类别
            "category": mediainfo.category,
            # 评分
            "vote_average": mediainfo.vote_average,
            # 海报
            "poster": mediainfo.get_poster_image(),
            # 背景图
            "backdrop": mediainfo.get_backdrop_image(),
            # 季年份根据season值获取
            "season_year": mediainfo.season_years.get(
                int(_effective_season),
                None) if (mediainfo.season_years and _effective_season is not None) else None,
            # 演员
            "actors": "、".join(
                name
                for actor in (mediainfo.actors or [])[:5]
                if isinstance(actor, dict)
                and actor.get("name") is not None
                and (name := str(actor.get("name")).strip())
            ),
            # 简介
            "overview": mediainfo.overview,
            # TMDBID
            "tmdbid": mediainfo.tmdb_id,
            # IMDBID
            "imdbid": mediainfo.imdb_id,
            # 豆瓣ID
            "doubanid": mediainfo.douban_id,
            # Bangumi ID
            "bangumiid": mediainfo.bangumi_id,
            # AniList ID
            "anilistid": mediainfo.anilist_id,
            # 当前媒体数据源
            "media_source": media_source,
            # 当前数据源原生ID
            "media_id": str(media_id) if media_id is not None else None,
        }
        context.update({**base_info, **media_info})

    @classmethod
    def _add_episode_details(
            cls,
            context: Dict[str, Any],
            meta: Optional[MetaBase],
            episodes: Optional[List[TmdbEpisode]],
    ) -> None:
        """
        将 meta 解析得到的剧集级信息、技术字段写入 ``context``，并尝试匹配
        TMDB 集详情填入 ``episode_title`` / ``episode_date``。
        """
        if not meta:
            return

        episode_data = {"episode_title": None, "episode_date": None}
        if meta.begin_episode is not None and episodes:
            for episode in episodes:
                if episode.episode_number == meta.begin_episode:
                    episode_data.update({
                        "episode_title": cls.__convert_invalid_characters(episode.name),
                        "episode_date": episode.air_date if episode.air_date else None
                    })
                    break

        meta_title_year = (
            f"{meta.name} ({meta.year})" if meta.name and meta.year else meta.name
        )
        meta_info = {
            # 原文件名
            "original_name": meta.title,
            # 识别名称（优先使用中文）
            "name": cls.__convert_invalid_characters(meta.name),
            # 识别的英文名称（可能为空）
            "en_name": cls.__convert_invalid_characters(meta.en_name),
            # 年份
            "year": meta.year,
            # 名字 + 年份
            "title_year": cls.__convert_invalid_characters(
                context.get("title_year") or meta_title_year
            ),
            # 季号
            "season": meta.season_seq,
            # Sxx
            "season_fmt": meta.season,
            # 集号
            "episode": meta.episode_seqs,
            # 当前季总集数
            "total_episodes": len(episodes) if episodes else 0,
            # 季集 SxxExx
            "season_episode": "%s%s" % (meta.season, meta.episode),
            # 段/节
            "part": cls._sanitize_path_field(meta.part),
            # 自定义占位符
            "customization": cls._sanitize_path_field(meta.customization),
            # 内容变体标识（如 Plus、Preview、Pure、Extra），正片为 None
            "variant": cls._sanitize_path_field(getattr(meta, "content_variant", None)),
            # fps
            "fps": meta.fps,
        }

        tech_metadata = {
            # 资源类型
            "resourceType": meta.resource_type,
            # 特效
            "effect": meta.resource_effect,
            # 版本
            "edition": meta.edition,
            # 分辨率
            "videoFormat": meta.resource_pix,
            # 质量
            "resource_term": meta.resource_term,
            # 制作组/字幕组
            "releaseGroup": cls.__convert_invalid_characters(
                cls._format_release_group(
                    meta.title,
                    meta.resource_team,
                    getattr(meta, "org_string", None),
                    getattr(meta, "_release_group_source", None),
                )
            ),
            # 视频编码
            "videoCodec": meta.video_encode,
            # 视频位深
            "videoBit": meta.video_bit,
            # 音频编码
            "audioCodec": meta.audio_encode,
            # 流媒体平台
            "webSource": cls.__convert_invalid_characters(meta.web_source),
        }
        context.update({**meta_info, **tech_metadata, **episode_data})

    _MEDIA_EXT_SUFFIX_RE = re.compile(
        r"\.(?:mkv|mp4|ts|avi|mov|iso|m2ts|flv|wmv|rmvb|webm|strm|ass|srt|ssa|sup)$",
        re.IGNORECASE,
    )
    _TRAILING_BRACKETS_RE = re.compile(r"(?:\[[^\]]*\]|【[^】]*】|\([^)]*\)|（[^）]*）|\s)+")

    @classmethod
    def _classify_group_member_position(cls, title: str, member: str) -> tuple[bool, bool]:
        """
        判断制作组成员在标题中的出现位置，返回 (是否在标题中出现, 是否处于真实制作组位置)。
        真实制作组位置包括方括号标签内或标题末尾组标签区。
        """
        stem = cls._MEDIA_EXT_SUFFIX_RE.sub("", title.strip())
        pattern = re.compile(
            rf"(?:^|[-@\[￡【&\s])({re.escape(member)})(?=$|[@.\s\]\[】&)])",
            re.IGNORECASE,
        )
        found = False
        for match in pattern.finditer(stem):
            found = True
            start, end = match.start(1), match.end(1)
            prefix = stem[:start]
            suffix = stem[end:]
            # 1. 位于方括号 [...] / 【...】 标签内
            in_square = (
                prefix.rfind("[") > prefix.rfind("]") and "]" in suffix
            ) or (
                prefix.rfind("【") > prefix.rfind("】") and "】" in suffix
            )
            if in_square:
                return True, True
            # 2. 位于标题末尾组标签区（后续仅剩空白、连续组名或尾部括号标签）
            tail = suffix.strip()
            if not tail:
                return True, True
            tail_without_brackets = cls._TRAILING_BRACKETS_RE.sub("", tail).strip()
            if not tail_without_brackets or re.fullmatch(
                r"(?:[@&][^\s\[\]【】]+|-(?:v\d+|fix)|_(?:v\d+|fix))",
                tail_without_brackets,
                re.IGNORECASE,
            ):
                return True, True
        return found, False

    @classmethod
    def _clean_cross_position_group(
        cls, title: Optional[str], resource_team: Optional[str],
    ) -> Optional[str]:
        """
        过滤跨位置误拼的片名伪组（如 Dead-Zone ... -ADE 拼出的 Zone@ADE）。
        """
        if not title or not resource_team or "@" not in resource_team:
            return resource_team
        if resource_team.casefold() in title.casefold():
            return resource_team
        parts = [part.strip() for part in resource_team.split("@") if part.strip()]
        if len(parts) < 2:
            return resource_team
        kept = []
        spurious = []
        has_valid_group_pos = False
        for part in parts:
            found, in_group_pos = cls._classify_group_member_position(title, part)
            if found and not in_group_pos:
                spurious.append(part)
            else:
                kept.append(part)
                if in_group_pos:
                    has_valid_group_pos = True
        if spurious and has_valid_group_pos and kept:
            return "@".join(kept)
        return resource_team

    @classmethod
    def _format_release_group(
        cls,
        title: Optional[str],
        resource_team: Optional[str],
        org_string: Optional[str] = None,
        fallback_source: Optional[str] = None,
    ) -> Optional[str]:
        """
        模板优先恢复识别词处理后的联合组标签（保留 &）与紧邻官组的真实压制者@官组，
        支持从路径继承的父目录组串恢复压制者前缀，并过滤跨位置误拼的片名伪组（如 Zone@ADE）。
        """
        if not resource_team:
            return resource_team
        candidates = (org_string, title, fallback_source)
        # 组名别名被识别词替换后，原文件名的标签已无法验证完整成员。
        for candidate in candidates:
            original_group = ReleaseGroupsMatcher.original_joint_group(candidate, resource_team)
            if original_group:
                return original_group
        for candidate in candidates:
            at_group = ReleaseGroupsMatcher.original_at_group(candidate, resource_team)
            if at_group:
                return at_group
        for candidate in candidates:
            cleaned = cls._clean_cross_position_group(candidate, resource_team)
            if cleaned and cleaned != resource_team:
                return cleaned
        return resource_team

    @classmethod
    def _get_bt_description_summary(cls, description: str) -> str:
        """提取 BT 发布正文的首行有效文字，控制通知长度并跳过图片及宣传正文。"""
        # 先保留段落和换行边界，避免去标签后标题与后续正文连成一行。
        description = re.sub(
            r"<(?:br|hr)\b[^>]*>|</(?:p|div|h[1-6]|li|blockquote|tr|pre)\s*>",
            "\n", description, flags=re.IGNORECASE,
        )
        root = etree.HTML(description, parser=etree.HTMLParser(no_network=True))
        if root is None:
            return ""
        etree.strip_elements(root, "script", "style", with_tail=False)
        for line in "".join(root.itertext()).splitlines():
            summary = " ".join(line.split())
            if not any(char.isalnum() for char in summary):
                continue
            if re.fullmatch(r"!\[[^\]]*\](?:\([^)]*\)|\[[^\]]*\])", summary):
                continue
            if len(summary) > cls.MAX_BT_DESCRIPTION_LENGTH:
                return summary[:cls.MAX_BT_DESCRIPTION_LENGTH].rstrip() + "…"
            return summary
        return ""

    @classmethod
    def _add_torrent_info(cls, context: Dict[str, Any], torrentinfo: Optional[TorrentInfo]) -> None:
        """
        将种子信息写入 ``context``；已确认携带发布正文的 BT 站点显示简短摘要。

        只清洗模板中的描述，原始种子描述保留供识别、过滤和下载记录使用。
        """
        if not torrentinfo:
            return
        if torrentinfo.size:
            if str(torrentinfo.size).replace(".", "").isdigit():
                size = StringUtils.str_filesize(torrentinfo.size)
            else:
                size = torrentinfo.size
        else:
            size = 0

        description = torrentinfo.description
        if description:
            try:
                hostname = (urlsplit(torrentinfo.page_url or "").hostname or "").removeprefix("www.")
            except ValueError:
                hostname = ""
            if hostname in cls.BT_DESCRIPTION_SUMMARY_HOSTS:
                description = cls._get_bt_description_summary(description)
            else:
                description = re.sub(r'<[^>]+>', '', description, flags=re.S)
                description = "\n".join(
                    re.sub(r'[ \t]+', ' ', line).strip()
                    for line in description.splitlines()
                ).strip()

        torrent_info = {
            # 种子标题
            "torrent_title": torrentinfo.title,
            # 种子详情页链接
            "page_url": torrentinfo.page_url,
            # 发布时间
            "pubdate": torrentinfo.pubdate,
            # 免费剩余时间
            "freedate": torrentinfo.freedate_diff,
            # 做种数
            "seeders": torrentinfo.seeders,
            # 促销信息
            "volume_factor": torrentinfo.volume_factor,
            # Hit&Run
            "hit_and_run": "是" if torrentinfo.hit_and_run else "否",
            # 种子标签
            "labels": " ".join(
                cleaned
                for label in (torrentinfo.labels or [])
                if label is not None and (cleaned := str(label).strip())
            ),
            # 描述
            "description": description,
            # 站点名称
            "site_name": torrentinfo.site_name,
            # 种子大小
            "size": size,
        }
        context.update(torrent_info)

    @staticmethod
    def _add_transfer_info(context: Dict[str, Any], transferinfo: Optional[TransferInfo]) -> None:
        """
        将整理结果（类型、文件数、总大小、错误信息）写入 ``context``。
        """
        if not transferinfo:
            return
        ctx = {
            "transfer_type": transferinfo.transfer_type,
            "file_count": transferinfo.file_count,
            "total_size": StringUtils.str_filesize(transferinfo.total_size),
            "err_msg": transferinfo.message,
        }
        context.update(ctx)

    @staticmethod
    def _add_file_info(context: Dict[str, Any], file_extension: Optional[str]) -> None:
        """
        将文件扩展名写入 ``context.fileExt``。
        """
        if not file_extension:
            return
        file_info = {
            # 文件后缀
            "fileExt": file_extension,
        }
        context.update(file_info)

    @staticmethod
    def _add_raw_objects(
            context: Dict[str, Any],
            meta: Optional[MetaBase],
            mediainfo: Optional[MediaInfo],
            torrentinfo: Optional[TorrentInfo],
            transferinfo: Optional[TransferInfo],
            episodes_info: Optional[List[TmdbEpisode]],
    ) -> None:
        """
        以双下划线键名将原始对象引用写入 ``context``。

        约定：消费方仅读不写，避免在事件回调里改这些对象污染下游流程。
        """
        raw_objects = {
            # 文件元数据
            "__meta__": meta,
            # 识别的媒体信息
            "__mediainfo__": mediainfo,
            # 种子信息
            "__torrentinfo__": torrentinfo,
            # 文件转移信息
            "__transferinfo__": transferinfo,
            # 当前季的全部集信息
            "__episodes_info__": episodes_info,
        }
        context.update(raw_objects)

    @classmethod
    def __convert_invalid_characters(cls, filename: Optional[str]) -> Optional[str]:
        """
        保留标题原有标点，清洗控制字符与首尾空白，并将路径分隔符、纯点退化段及当前平台非法字符转换为全角。
        """
        if not filename or not isinstance(filename, str):
            return filename
        # 移除空字节，将制表符/换行等控制字符归一化为单空格并去除首尾空白
        cleaned = filename.replace("\x00", "")
        cleaned = cls._CONTROL_CHARS_RE.sub(" ", cleaned).strip()
        if not cleaned:
            return cleaned
        # 标题不能引入额外目录；Linux/NAS 支持的冒号等标点在 POSIX 下保持兼容。
        invalid_characters = r'\/:*?"<>|' if SystemUtils.is_windows() else r'\/'
        # 创建半角到全角字符的转换表
        halfwidth_chars = "".join([chr(i) for i in range(33, 127)])
        fullwidth_chars = "".join([chr(i + 0xFEE0) for i in range(33, 127)])
        translation_table = str.maketrans(halfwidth_chars, fullwidth_chars)
        # 将不支持的字符替换为对应的全角字符
        for char in invalid_characters:
            cleaned = cleaned.replace(char, char.translate(translation_table))
        # 纯点标题（如 "." / ".." / "..."）转为全角点，防止生成退化目录段或触发目录穿越
        if cls._PURE_DOTS_RE.fullmatch(cleaned):
            cleaned = "．" * len(cleaned)
        return cleaned

    @classmethod
    def _sanitize_path_field(cls, value: Optional[str]) -> Optional[str]:
        """
        清洗 variant / customization / part 等单字段值中的路径分隔符、控制字符与 '..'，
        避免用户自定义规则或占位符拆分额外子目录或绕过目录穿越校验。
        """
        if value is None:
            return None
        if not isinstance(value, str):
            value = str(value)
        cleaned = cls.__convert_invalid_characters(value)
        if not cleaned:
            return None
        cleaned = cls._MULTI_DOTS_RE.sub(lambda m: "．" * len(m.group(0)), cleaned)
        return cleaned or None


class _SafeTemplateEnvironment(ImmutableSandboxedEnvironment):
    """
    受限 Jinja2 沙箱环境：禁止访问任意下划线开头属性以防 SSTI 逃逸；
    在上下文容器已隔离的前提下，仅放行 list.append / list.extend 以兼容社区通知模板拼行写法。
    """

    _ALLOWED_LIST_MUTATION_METHODS = frozenset({"append", "extend"})

    def is_safe_attribute(self, obj: Any, attr: str, value: Any) -> bool:
        """拦截所有以下划线开头的受保护及双下划线属性，仅对 list 放行安全拼装方法。"""
        if isinstance(attr, str) and attr.startswith("_"):
            return False
        if isinstance(obj, list) and attr in self._ALLOWED_LIST_MUTATION_METHODS:
            return SandboxedEnvironment.is_safe_attribute(self, obj, attr, value)
        return super().is_safe_attribute(obj, attr, value)


_TEMPLATE_SANDBOX_ENV = _SafeTemplateEnvironment()
for _unsafe_global in ("cycler", "joiner", "lipsum", "namespace"):
    _TEMPLATE_SANDBOX_ENV.globals.pop(_unsafe_global, None)


class TemplateHelper(metaclass=SingletonClass):
    """
    模板格式渲染帮助类
    """

    def __init__(self):
        self.builder = TemplateContextBuilder()
        self.cache = TTLCache(region="notification", maxsize=100, ttl=600)

    @staticmethod
    def _generate_cache_key(cuntent: Union[str, dict]) -> str:
        """
        生成缓存键
        """
        if isinstance(cuntent, dict):
            base_str = (
                str(cuntent.get("title", "") or "")
                + str(cuntent.get("text", "") or "")
                + str(cuntent.get("telegram_rich_html", "") or "")
                + str(cuntent.get("telegram_rich_markdown", "") or "")
            )
            return StringUtils.md5_hash(json.dumps(base_str, sort_keys=True, ensure_ascii=False))

        return StringUtils.md5_hash(cuntent)

    def get_cache_context(self, cuntent: Union[str, dict]) -> Optional[dict]:
        """
        获取缓存上下文
        """
        cache_key = self._generate_cache_key(cuntent)
        return self.cache.get(cache_key)

    def set_cache_context(self, cuntent: Union[str, dict], context: dict) -> None:
        """
        设置缓存上下文
        """
        cache_key = self._generate_cache_key(cuntent)
        self.cache[cache_key] = context

    @classmethod
    def _render_structured(cls, obj: Any, context: dict) -> Any:
        """
        对结构化字典/列表模板逐字段执行沙箱渲染，避免变量中的引号或反斜杠破坏外层 JSON。
        """
        if isinstance(obj, str):
            return cls.render_with_context(obj, context)
        if isinstance(obj, dict):
            return {
                (cls.render_with_context(k, context) if isinstance(k, str) else k): cls._render_structured(v, context)
                for k, v in obj.items()
            }
        if isinstance(obj, list):
            return [cls._render_structured(item, context) for item in obj]
        return obj

    def render(self,
               template_content: str,
               template_type: Literal['string', 'dict', 'literal'] = "literal",
               **kwargs) -> Optional[Union[str, dict]]:
        """
        根据模板格式渲染内容
        :param template_content: 模板字符串
        :param template_type: 模板字符串类型(消息通知`literal`, 路径`string`)
        :param kwargs: 补传业务对象
        :raises ValueError: 当模板处理过程中出现错误
        :return: 渲染后的结果
        """
        try:
            # 解析模板字符
            parsed = self.parse_template_content(template_content, template_type)
            if not parsed:
                raise ValueError("模板解析失败")

            context = self.builder.build(**kwargs)
            if not context:
                raise ValueError("上下文构建失败")

            if template_type == 'string':
                rendered: Optional[Union[str, dict]] = self.render_with_context(parsed, context)
                if not rendered:
                    raise ValueError("模板渲染失败")
            else:
                parsed_obj = None
                try:
                    candidate = json.loads(parsed)
                    if isinstance(candidate, dict):
                        parsed_obj = candidate
                except json.JSONDecodeError:
                    parsed_obj = None

                if parsed_obj is not None:
                    # 直接按结构化字段渲染，变量中的双引号、换行和反斜杠不会破坏外层 JSON
                    rendered = self._render_structured(parsed_obj, context)
                else:
                    raw_rendered = self.render_with_context(parsed, context)
                    if not raw_rendered:
                        raise ValueError("模板渲染失败")
                    rendered = self.__process_formatted_string(raw_rendered)

            if rendered:
                # 缓存上下文
                self.set_cache_context(rendered, context)
                # 返回渲染结果
                return rendered
            return None
        except Exception as e:
            raise ValueError(f"模板处理失败: {str(e)}") from e

    @staticmethod
    def _sanitize_template_context(context: Optional[dict]) -> dict:
        """
        过滤上下文中以下划线开头的内部原始对象（如 __meta__ / __mediainfo__），
        并对顶层可变容器做隔离拷贝，避免用户模板借助对象图逃逸沙箱或污染外部状态。
        """
        if not isinstance(context, dict):
            return {}
        sanitized: Dict[str, Any] = {}
        for k, v in context.items():
            if isinstance(k, str) and k.startswith("_"):
                continue
            if isinstance(v, list):
                sanitized[k] = list(v)
            elif isinstance(v, dict):
                sanitized[k] = dict(v)
            elif isinstance(v, set):
                sanitized[k] = set(v)
            else:
                sanitized[k] = v
        return sanitized

    @staticmethod
    def dedupe_video_codec_bit(template_content: str, context: dict) -> dict:
        """
        当模板同时引用 ``videoCodec`` 与 ``videoBit`` 且 ``videoCodec`` 尾部已包含相同位深
        （如 ``x265 10bit`` + ``10bit``）时，仅在本次渲染副本中剥离 ``videoCodec`` 尾部冗余位深，
        防止渲染产出 ``x265 10bit 10bit``，同时不改动原始元数据字段与单用 ``videoCodec`` 模板。
        """
        if (
            not isinstance(template_content, str)
            or "videoCodec" not in template_content
            or "videoBit" not in template_content
        ):
            return context
        video_codec = context.get("videoCodec")
        video_bit = context.get("videoBit")
        if not isinstance(video_codec, str) or not isinstance(video_bit, str):
            return context
        bit_text = video_bit.strip()
        if not bit_text:
            return context
        codec_text = video_codec.strip()
        bit_num_match = re.fullmatch(
            r"(?:(?P<bit>\d{1,2})[\s._-]*bits?|(?:hi|ma)(?P<profile_bit>\d{1,2})p?)",
            bit_text,
            flags=re.IGNORECASE,
        )
        if bit_num_match:
            bit_num = bit_num_match.group("bit") or bit_num_match.group("profile_bit")
            bit_pattern = (
                rf"(?:{re.escape(bit_num)}[\s._-]*bits?|(?:hi|ma){re.escape(bit_num)}p?)"
            )
        else:
            bit_pattern = re.escape(bit_text)
        stripped_codec = re.sub(
            rf"(?:^|[\s._\-]+){bit_pattern}$",
            "",
            codec_text,
            flags=re.IGNORECASE,
        ).strip()
        if stripped_codec != codec_text:
            deduped = dict(context)
            if stripped_codec:
                deduped["videoCodec"] = stripped_codec
            else:
                deduped.pop("videoCodec", None)
            return deduped
        return context

    @classmethod
    def render_with_context(cls, template_content: str, context: dict) -> str:
        """
        使用受限 Jinja2 沙箱环境渲染模板字符串
        template_content: Jinja2 模板字符串
        context: 渲染用的上下文数据
        """
        safe_context = cls._sanitize_template_context(context)
        safe_context = cls.dedupe_video_codec_bit(template_content, safe_context)
        template = _TEMPLATE_SANDBOX_ENV.from_string(template_content)
        return template.render(safe_context)

    @staticmethod
    def parse_template_content(template_content: Union[str, dict],
                               template_type: Literal['string', 'dict', 'literal'] = None) -> Optional[str]:
        """
        解析模板字符
        :param template_content 模板格式字符
        :param template_type 模板字符类型
        """

        def parse_literal(_template_content: str) -> str:
            """
            解析Python字面量
            """
            try:
                template_dict = ast.literal_eval(_template_content) if isinstance(_template_content,
                                                                                  str) else _template_content
                if not isinstance(template_dict, dict):
                    raise ValueError("解析结果必须是一个字典")
                return json.dumps(template_dict, ensure_ascii=False)
            except (ValueError, SyntaxError) as err:
                raise ValueError(f"无效的Python字面量格式: {str(err)}")

        try:
            if template_type:
                parse_map = {
                    'string': lambda x: str(x),
                    'dict': lambda x: json.dumps(x, ensure_ascii=False),
                    'literal': parse_literal
                }
                return parse_map[template_type](template_content)

            # 自动判断模板类型
            if isinstance(template_content, dict):
                return json.dumps(template_content, ensure_ascii=False)
            elif isinstance(template_content, str):
                try:
                    json.loads(template_content)
                    return template_content
                except json.JSONDecodeError:
                    try:
                        return parse_literal(template_content)
                    except (ValueError, SyntaxError):
                        return template_content
            else:
                raise ValueError(f"不支持的模板类型: {type(template_content)}")

        except Exception as e:
            logger.error(f"模板解析失败: {str(e)}")
            return None

    @staticmethod
    def __process_formatted_string(rendered: str) -> Optional[Union[dict, str]]:
        """
        处理格式化字符串
        保留转义字符
        """

        def restore_chars(obj: Any) -> Any:
            """恢复特殊字符"""
            if isinstance(obj, str):
                return obj.replace('\\n', '\n').replace('\\r', '\r').replace('\\t', '\t').replace('\\b', '\b').replace(
                    '\\f', '\f')
            elif isinstance(obj, dict):
                return {k: restore_chars(v) for k, v in obj.items()}
            elif isinstance(obj, list):
                return [restore_chars(item) for item in obj]
            return obj

            # 定义特殊字符映射

        special_chars = {
            '\n': '\\n',  # 换行符
            '\r': '\\r',  # 回车符
            '\t': '\\t',  # 制表符
            '\b': '\\b',  # 退格符
            '\f': '\\f',  # 换页符
        }

        # 处理特殊字符
        processed = rendered
        for char, escape in special_chars.items():
            processed = processed.replace(char, escape)

        # 尝试解析为JSON
        try:
            rendered_dict = json.loads(processed)
            return restore_chars(rendered_dict)
        except json.JSONDecodeError:
            return rendered

    def close(self):
        """
        清理资源
        """
        if self.cache:
            self.cache.close()


class MessageTemplateHelper:
    """
    消息模板渲染器
    """

    # 上游 2.1.4/2.1.5 迁移脚本曾误将 subscribeAdded 默认模板写成无正文版本，此处精确识别并自动补全
    _LEGACY_TITLE_ONLY_SUBSCRIBE_ADDED_TEMPLATES = frozenset({
        "{'title': '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅'}",
        "{'title': '{{ title_year }}{% if season %} {{ season }}{% endif %} 已添加订阅'}",
    })
    DEFAULT_SUBSCRIBE_ADDED_TEMPLATE = (
        "\n{\n"
        "    'title': '{{ title_year }}'\n"
        "            '{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅',\n"
        "    'text': '{% if type %}类型：{{ type }}{% endif %}'\n"
        "            '{% if type and category %}\\n{% endif %}'\n"
        "            '{% if category %}类别：{{ category }}{% endif %}'\n"
        "            '{% if (type or category) and vote_average %}\\n{% endif %}'\n"
        "            '{% if vote_average %}评分：{{ vote_average }}{% endif %}'\n"
        "            '{% if (type or category or vote_average) and username %}\\n{% endif %}'\n"
        "            '{% if username %}来自用户：{{ username }}{% endif %}'\n"
        "            '{% if (type or category or vote_average or username) and actors %}\\n{% endif %}'\n"
        "            '{% if actors %}演员：{{ actors }}{% endif %}'\n"
        "            '{% if (type or category or vote_average or username or actors) and overview %}\\n{% endif %}'\n"
        "            '{% if overview %}简介：{{ overview }}{% endif %}'\n"
        "}"
    )

    @classmethod
    def repair_legacy_templates(cls, templates: Any) -> tuple[Any, bool]:
        """仅当 subscribeAdded 精确命中历史无正文默认串时补全完整正文，绝不覆盖用户自定义模板。"""
        if not isinstance(templates, dict):
            return templates, False
        raw_sub_added = templates.get("subscribeAdded")
        if isinstance(raw_sub_added, str) and raw_sub_added.strip() in cls._LEGACY_TITLE_ONLY_SUBSCRIBE_ADDED_TEMPLATES:
            repaired = dict(templates)
            repaired["subscribeAdded"] = cls.DEFAULT_SUBSCRIBE_ADDED_TEMPLATE
            return repaired, True
        return templates, False

    @staticmethod
    def render(message: Notification, *args, **kwargs) -> Optional[Notification]:
        """
        渲染消息模板
        """
        if not MessageTemplateHelper.is_instance_valid(message):
            if MessageTemplateHelper.meets_update_conditions(message, *args, **kwargs):
                logger.info("将使用模板渲染消息内容")
                return MessageTemplateHelper._apply_template_data(message, *args, **kwargs)
        return message

    @staticmethod
    def is_instance_valid(message: Notification) -> bool:
        """
        检查消息是否有效
        """
        if isinstance(message, Notification):
            return bool(message.title or message.text)
        return False

    @staticmethod
    def meets_update_conditions(message: Notification, *args, **kwargs) -> bool:
        """
        判断是否满足消息实例更新条件

        满足条件需同时具备：
        1. 消息为有效Notification实例
        2. 消息指定了模板类型(ctype)
        3. 存在待渲染的模板变量数据
        """
        if isinstance(message, Notification):
            return True if message.ctype and (args or kwargs) else False
        return False

    @staticmethod
    def _apply_template_data(message: Notification, *args, **kwargs) -> Optional[Notification]:
        """
        更新消息实例
        """
        try:
            if template := MessageTemplateHelper._get_template(message):
                rendered = TemplateHelper().render(template_content=template, *args, **kwargs)
                if not isinstance(rendered, dict):
                    logger.error(f"更新Notification失败：模板渲染结果非字典类型 ({type(rendered).__name__})")
                    return message
                for key, value in rendered.items():
                    if not hasattr(message, key):
                        continue
                    # 模板渲染出的空 image/link 不得覆写消息原有有效封面/链接
                    if key in ("image", "link") and not str(value or "").strip():
                        continue
                    setattr(message, key, value)
            return message
        except Exception as e:
            logger.error(f"更新Notification时出现错误：{str(e)}")
            return message

    @staticmethod
    def _get_template(message: Notification) -> Optional[str]:
        """
        获取消息模板
        """
        oper = SystemConfigOper()
        template_dict: Optional[dict[str, str]] = oper.get(SystemConfigKey.NotificationTemplates)
        if not isinstance(template_dict, dict):
            return None
        template_dict, repaired = MessageTemplateHelper.repair_legacy_templates(template_dict)
        if repaired:
            oper.set(SystemConfigKey.NotificationTemplates, template_dict)
        return template_dict.get(message.ctype.value)


class MessageQueueManager(metaclass=SingletonClass):
    """
    消息发送队列管理器
    """

    def __init__(
            self,
            send_callback: Optional[Callable] = None,
            check_interval: Optional[int] = 10
    ) -> None:
        """
        消息队列管理器初始化

        :param send_callback: 实际发送消息的回调函数
        :param check_interval: 时间检查间隔（秒）
        """
        self.schedule_periods: List[tuple[int, int, int, int]] = []

        self.init_config()

        self.queue: queue.Queue[Any] = queue.Queue()
        self.send_callback = send_callback
        self.check_interval = check_interval

        self._running = True
        self._stop_event = threading.Event()
        self._voice_ref_lock = threading.Lock()
        self._voice_path_refs: Dict[str, int] = {}
        self.thread = threading.Thread(target=self._monitor_loop, daemon=True)
        self.thread.start()

    def init_config(self):
        """
        初始化配置
        """
        self.schedule_periods = self._parse_schedule(
            SystemConfigOper().get(SystemConfigKey.NotificationSendTime)
        )

    @staticmethod
    def _parse_schedule(periods: Union[list, dict]) -> List[tuple[int, int, int, int]]:
        """
        将字符串时间格式转换为分钟数元组
        支持格式为 'HH:MM' 或 'HH:MM:SS' 的时间字符串
        """
        parsed = []
        if not periods:
            return parsed
        if not isinstance(periods, list):
            periods = [periods]
        for period in periods:
            if not period:
                continue
            if not period.get('start') or not period.get('end'):
                continue
            try:
                # 处理 start 时间
                start_parts = period['start'].split(':')
                if len(start_parts) == 2:
                    start_h, start_m = map(int, start_parts)
                elif len(start_parts) >= 3:
                    start_h, start_m = map(int, start_parts[:2])  # 只取前两个部分 (HH:MM)
                else:
                    continue
                # 处理 end 时间
                end_parts = period['end'].split(':')
                if len(end_parts) == 2:
                    end_h, end_m = map(int, end_parts)
                elif len(end_parts) >= 3:
                    end_h, end_m = map(int, end_parts[:2])  # 只取前两个部分 (HH:MM)
                else:
                    continue

                parsed.append((start_h, start_m, end_h, end_m))
            except ValueError as e:
                logger.error(f"解析时间周期时出现错误：{period}. 错误：{str(e)}. 跳过此周期。")
                continue
            except Exception as e:
                logger.error(f"解析时间周期时出现意外错误：{period}. 错误：{str(e)}. 跳过此周期。")
                continue
        return parsed

    @staticmethod
    def _time_to_minutes(time_str: str) -> int:
        """
        将 'HH:MM' 格式转换为分钟数
        """
        hours, minutes = map(int, time_str.split(':'))
        return hours * 60 + minutes

    def _is_in_scheduled_time(self, current_time: datetime) -> bool:
        """
        检查当前时间是否在允许发送的时间段内
        """
        if not self.schedule_periods:
            return True
        current_minutes = current_time.hour * 60 + current_time.minute
        for period in self.schedule_periods:
            s_h, s_m, e_h, e_m = period
            start = s_h * 60 + s_m
            end = e_h * 60 + e_m

            if start <= end:
                if start <= current_minutes <= end:
                    return True
            else:
                if current_minutes >= start or current_minutes <= end:
                    return True
        return False

    def retain_voice_path(self, voice_path: Optional[str], count: int = 1) -> None:
        """
        登记语音临时文件待投递计数，确保全部目标与全部渠道派发完成后统一清理。
        """
        if not voice_path or count <= 0:
            return
        with self._voice_ref_lock:
            self._voice_path_refs[voice_path] = self._voice_path_refs.get(voice_path, 0) + count

    def release_voice_path(self, voice_path: Optional[str]) -> None:
        """
        递减语音临时文件引用计数，归零后统一删除源文件。
        """
        if not voice_path:
            return
        should_unlink = False
        with self._voice_ref_lock:
            remaining = self._voice_path_refs.get(voice_path, 0) - 1
            if remaining <= 0:
                self._voice_path_refs.pop(voice_path, None)
                should_unlink = True
            else:
                self._voice_path_refs[voice_path] = remaining
        if should_unlink:
            try:
                Path(voice_path).unlink(missing_ok=True)
            except Exception as err:
                logger.debug(f"清理语音临时文件失败: {err}")

    @staticmethod
    def _extract_voice_path(kwargs: dict) -> Optional[str]:
        """从发送参数中提取待管理的语音文件路径。"""
        msg = kwargs.get("message")
        voice_path = getattr(msg, "voice_path", None) if msg is not None else None
        return str(voice_path) if voice_path else None

    def send_message(self, *args, **kwargs) -> None:
        """
        发送消息（立即发送或加入队列）
        """
        immediately = kwargs.pop("immediately", False)
        voice_retained = kwargs.pop("_voice_retained", False)
        voice_path = self._extract_voice_path(kwargs)
        if voice_path and not voice_retained:
            self.retain_voice_path(voice_path, 1)
        if immediately or self._is_in_scheduled_time(datetime.now()):
            self._send(*args, **kwargs)
        else:
            self.queue.put({
                "args": args,
                "kwargs": kwargs
            })
            logger.info(f"消息已加入队列，当前队列长度：{self.queue.qsize()}")

    async def async_send_message(self, *args, **kwargs) -> None:
        """
        异步发送消息：``immediately=True`` 立即发送，否则按调度时段入队。

        历史实现把 ``immediately`` 标志直接 pop 后丢弃，所有异步消息一律
        进队列；如果调用时落在用户配置的"免打扰时段"之外，消息会一直挂
        着不发。这里与同步 ``send_message`` 行为对齐：
        指定 ``immediately=True`` 必须当场发出，与时段无关。
        """
        immediately = kwargs.pop("immediately", False)
        voice_retained = kwargs.pop("_voice_retained", False)
        voice_path = self._extract_voice_path(kwargs)
        if voice_path and not voice_retained:
            self.retain_voice_path(voice_path, 1)
        if immediately or self._is_in_scheduled_time(datetime.now()):
            # _send 会执行具体渠道回调，可能包含网络 IO；放到 executor
            # 避免 async 调用方所在事件循环被同步发送阻塞。
            loop = asyncio.get_running_loop()
            await loop.run_in_executor(None, lambda: self._send(*args, **kwargs))
            return
        self.queue.put({
            "args": args,
            "kwargs": kwargs
        })
        logger.info(f"消息已加入队列，当前队列长度：{self.queue.qsize()}")

    def _send(self, *args, **kwargs) -> None:
        """
        实际发送消息（可通过回调函数自定义）
        """
        voice_path = self._extract_voice_path(kwargs)
        try:
            if self.send_callback:
                logger.info(f"发送消息：{kwargs}")
                self.send_callback(*args, **kwargs)
        except Exception as e:
            logger.error(f"发送消息错误：{str(e)}")
        finally:
            if voice_path:
                self.release_voice_path(voice_path)

    def _monitor_loop(self) -> None:
        """
        后台线程循环检查时间并处理队列
        """
        while self._running:
            current_time = datetime.now()
            if self._is_in_scheduled_time(current_time):
                while not self.queue.empty():
                    if global_vars.is_system_stopped:
                        break
                    if not self._is_in_scheduled_time(datetime.now()):
                        break
                    try:
                        message = self.queue.get_nowait()
                        self._send(*message['args'], **message['kwargs'])
                        logger.info(f"队列剩余消息：{self.queue.qsize()}")
                    except queue.Empty:
                        break
            if self._stop_event.wait(self.check_interval):
                break

    def stop(self) -> None:
        """
        停止队列管理器
        """
        self._running = False
        self._stop_event.set()
        logger.info("正在停止消息队列...")
        self.thread.join()
        logger.info("消息队列已停止")


class MessageHelper(metaclass=Singleton):
    """
    消息队列管理器，负责系统和插件实时消息的 SSE 推送
    """

    def __init__(self):
        self.sys_queue = queue.Queue()
        self._recent_notification_keys = TTLCache(region="message:notification", maxsize=500, ttl=60)

    @staticmethod
    def _build_system_notification_key(
            message: Any, role: str, title: str = None, note: Union[list, dict] = None
    ) -> str:
        """
        构建系统通知短期去重键。
        """
        return json.dumps(
            {
                "role": role,
                "title": title or "",
                "text": str(message),
                "note": note or {},
                "time": time.strftime("%Y-%m-%d %H:%M", time.localtime()),
            },
            ensure_ascii=False,
            sort_keys=True,
        )

    def _is_recent_system_notification(
            self, message: Any, role: str, title: str = None, note: Union[list, dict] = None
    ) -> bool:
        """
        判断系统通知是否在短时间内重复。
        """
        key = self._build_system_notification_key(message, role, title=title, note=note)
        if self._recent_notification_keys.get(key):
            return True
        self._recent_notification_keys.set(key, True)
        return False

    def put(self, message: Any, role: str = "plugin", title: str = None, note: Union[list, dict] = None):
        """
        存消息
        :param message: 消息
        :param role: 消息通道 system：系统消息，plugin：插件消息
        :param title: 标题
        :param note: 附件json
        """
        if role not in ["system", "plugin"]:
            return
        # 没有标题时获取插件名称
        if role == "plugin" and not title:
            title = "插件通知"
        if self._is_recent_system_notification(message, role, title=title, note=note):
            return
        self.sys_queue.put(json.dumps({
            "type": role,
            "title": title,
            "text": message,
            "date": time.strftime("%Y-%m-%d %H:%M:%S", time.localtime()),
            "note": note
        }))

    def get(self) -> Optional[str]:
        """取出一条实时消息。"""
        if not self.sys_queue.empty():
            return self.sys_queue.get(block=False)
        return None


def stop_message():
    """
    停止消息服务
    """
    # 只关闭已启动的服务，避免清理路径反向创建后台线程和缓存
    if queue_manager := MessageQueueManager.get_existing_instance():
        queue_manager.stop()
    if template_helper := TemplateHelper.get_existing_instance():
        template_helper.close()

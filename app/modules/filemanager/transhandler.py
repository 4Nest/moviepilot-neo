import hashlib
import os
import re
import uuid
from pathlib import Path
from typing import Optional, List, Tuple

import requests
from jinja2.sandbox import ImmutableSandboxedEnvironment

from app.core.config import settings
from app.core.context import MediaInfo
from app.core.event import eventmanager
from app.core.meta import MetaBase
from app.core.meta.variant import ContentVariantMatcher, normalize_content_variant_key
from app.core.metainfo import MetaInfoPath
from app.helper.directory import DirectoryHelper, build_media_library_path
from app.helper.message import TemplateHelper
from app.log import logger
from app.modules.filemanager.storages import StorageBase
from app.schemas import (
    TransferInfo,
    TmdbEpisode,
    TransferDirectoryConf,
    FileItem,
    TransferInterceptEventData,
    TransferOverwriteCheckEventData,
    TransferRenameBuildEventData,
    TransferRenameEventData,
)
from app.schemas.exception import StorageQueryError
from app.schemas.types import MediaType, ChainEventType
from app.utils.string import StringUtils
from app.utils.system import SystemUtils

# 仅匹配单一且无范围后缀的标准 SxxEyy 季集标记，供 latest 旧版本扫描快速跳过无关集号。
_EXPLICIT_SINGLE_SE_RE = re.compile(
    r"(?:^|[\s.\-_\[【(（])S(\d{1,4})E(\d{1,4})(?!\s*-?\s*E\d)(?=$|[\s.\-_\]】)）])",
    re.IGNORECASE | re.ASCII,
)
# POSIX 常见文件系统单路径组件（目录名/文件名）UTF-8 字节上限为 255；
# 预留 15 字节给 .mp 等临时后缀，防止 SystemUtils.link 拼接后缀触发 Errno 63。
_MAX_PATH_COMPONENT_BYTES = 240
# 为伴随字幕复合语言后缀（如 .default.chi.zh-cn.ass / .2.default.chi.zh-cn.ass）预留的字节余量，
# 使主视频与伴随字幕在超长场景下天然共享完全一致的截断主干（stem），杜绝媒体服务器挂载失配。
_SUBTITLE_SUFFIX_RESERVE_BYTES = 32
_MAX_FILENAME_STEM_BYTES = _MAX_PATH_COMPONENT_BYTES - _SUBTITLE_SUFFIX_RESERVE_BYTES
# 控制字符（除空字节外折叠为空格）与路径安全检查正则
_CONTROL_CHARS_RE = re.compile(r"[\x01-\x1f\x7f]+")
_PURE_DOTS_RE = re.compile(r"\.+")
_MULTI_DOTS_RE = re.compile(r"\.{2,}")
_BARE_DRIVE_PART_RE = re.compile(r"^[A-Za-z]:$")
_DRIVE_TRAVERSAL_PART_RE = re.compile(r"^[A-Za-z]:\.\.")
_WINDOWS_DRIVE_PREFIX_RE = re.compile(r"^[A-Za-z]:")
# 渲染后文件名空洞规整（如 season_episode 为空时产出的 "片名 -  - 1080p.mkv" / "片名 - .mkv"
# 或 collector 缺 videoFormat 时产出的 "片名 - .BluRay..." / "片名 - -ADWeb.mkv"）
_DOUBLE_DASH_GAP_RE = re.compile(r"(?:\s+-\s+){2,}")
_TRAILING_DASH_GAP_RE = re.compile(r"\s+-\s*$")
_LEADING_DASH_GAP_RE = re.compile(r"^\s*-\s+")
_DASH_MULTI_SPACE_RE = re.compile(r"\s+-\s{2,}(?=\S)")
_DASH_BEFORE_PART_RE = re.compile(
    r"\s+-\s+-(Part|CD|Disc|Disk|DVD)(\s*\d+)\b",
    re.IGNORECASE,
)
_DASH_BEFORE_DOT_RE = re.compile(r"\s+-\s+\.(?=[^\s.])")
_DASH_BEFORE_HYPHEN_RE = re.compile(r"\s+-\s+-(?=[^\s-])")
# get_rename_path 渲染前兜底清洗的单路径段字段名
_SINGLE_SEGMENT_RENAME_FIELDS = frozenset({
    "title",
    "en_title",
    "original_title",
    "title_year",
    "name",
    "en_name",
    "episode_title",
    "part",
    "customization",
    "variant",
    "releaseGroup",
    "webSource",
})
_STRICT_PATH_RENAME_FIELDS = frozenset({"variant", "customization", "part"})


class _RestrictedRenameSandboxEnvironment(ImmutableSandboxedEnvironment):
    """
    面向重命名模板的受限 Jinja2 沙箱环境，禁止访问下划线内部属性。
    """

    def is_safe_attribute(self, obj, attr, value) -> bool:
        """
        拒绝访问任何以下划线开头的对象属性，避免通过对象图逃逸沙箱。
        """
        if isinstance(attr, str) and attr.startswith("_"):
            return False
        return super().is_safe_attribute(obj, attr, value)


_RENAME_SANDBOX_ENV = _RestrictedRenameSandboxEnvironment()
for _unsafe_global in ("lipsum", "cycler", "joiner", "namespace", "range"):
    _RENAME_SANDBOX_ENV.globals.pop(_unsafe_global, None)

# 永久性文件系统异常（属于 OSError 子类，绝不可按瞬态错误退避重试）
_NON_TRANSIENT_ERROR_TYPES = (
    FileNotFoundError,
    PermissionError,
    IsADirectoryError,
    NotADirectoryError,
    FileExistsError,
)
_TRANSIENT_ERROR_TYPES = (
    TimeoutError,
    ConnectionError,
    OSError,
    StorageQueryError,
    requests.exceptions.Timeout,
    requests.exceptions.ConnectionError,
)
# 目录末尾年份与元数据 ID / 版本标签后缀，如 " (2026)"、" (2026) {tmdb-71546}"、" {tmdb-71546}"
_DIR_TRAILING_TAG_CORE = (
    r"(?:"
    r"\((?:18|19|20)\d{2}\)"
    r"|\{(?:tmdb|tmdbid|imdb|imdbid|tvdb|tvdbid|douban|doubanid|bangumi|bangumiid|anilist|anilistid|edition)[-=][^}]+\}"
    r"|\[(?:tmdb|tmdbid|imdb|imdbid|tvdb|tvdbid|douban|doubanid|bangumi|bangumiid|anilist|anilistid|edition)[-=][^\]]+\]"
    r")"
)
_DIR_TRAILING_TAG_TOKEN = rf"\s*{_DIR_TRAILING_TAG_CORE}"
_DIR_TRAILING_YEAR_RE = re.compile(
    rf"((?:{_DIR_TRAILING_TAG_TOKEN})+)$",
    re.IGNORECASE,
)
# 文件名智能保尾截断：剧集季集锚点、核心末尾标签与电影年份/ID+版本尾缀
_FILENAME_DASH_SE_ANCHOR_RE = re.compile(
    r"(\s+-\s+S\d{1,4}(?:E\d{1,4}(?:\s*-\s*E?\d{1,4})?)?)(?=$|[\s.\-_\[【(（])",
    re.IGNORECASE | re.ASCII,
)
_FILENAME_PLAIN_SE_ANCHOR_RE = re.compile(
    r"((?:^|[\s._])S\d{1,4}E\d{1,4}(?:\s*-\s*E?\d{1,4})?)(?=$|[\s.\-_\[【(（])",
    re.IGNORECASE | re.ASCII,
)
_FILENAME_MOVIE_TAG_GROUP_RE = re.compile(
    rf"(?:[\s.]*{_DIR_TRAILING_TAG_CORE})+",
    re.IGNORECASE,
)
_MOVIE_META_PREFIX_RE = re.compile(
    rf"^((?:[\s.]*{_DIR_TRAILING_TAG_CORE})+)",
    re.IGNORECASE,
)
_FILENAME_MOVIE_META_TAIL_RE = re.compile(
    rf"((?:[\s.]*{_DIR_TRAILING_TAG_CORE})+(?:\s+-\s+.*|[\s.]+[^\n]+|-(?:Part|CD|Disc|Disk|DVD)\s*\d+)?)$",
    re.IGNORECASE,
)
_FILENAME_TRAILING_QUALIFIER_RE = re.compile(
    r"((?:\s+-\s+(?:\[[^\]]+\]|(?:2160|1080|720|480|4320|1440)[pi]|[248]K)[^\n]*)"
    r"|(?:\s+\[[^\]]+\](?:-(?:Part|CD|Disc|Disk|DVD)\s*\d+)?)"
    r"|(?:-(?:Part|CD|Disc|Disk|DVD)\s*\d+))$",
    re.IGNORECASE,
)
# 常见字幕扩展名集合（仅用于区分复合字幕后缀，避免视频名里的 .CN.mkv 被误拆）
_KNOWN_SUBTITLE_EXTS_PATTERN = r"(?:srt|ass|ssa|sub|idx|sup|vtt|smi|lrc)"
# 字幕复合语言后缀（如 .default.chi.zh-cn.ass / .2.default.chi.zh-cn.ass / .zh-hans.ass / .en-us.srt / .default.ass）
_SUBTITLE_COMPOUND_EXT_RE = re.compile(
    r"((?:\.(?:\d{1,2}|[a-z0-9_\-&\u4e00-\u9fa5]{1,16}))?"
    r"(?:\.default)?"
    r"(?:\.(?:chi|zho?|zh|eng|en|en[-_](?:us|gb|au|ca)|ja|ja[-_]jp|jpn|jp|ko|kor))?"
    r"(?:\.(?:zh[-_](?:cn|tw|hk|mo|sg|hans|hant)|cn|tw|hk|chs|cht|sc|tc|hans|hant|chs[-_&]eng|cht[-_&]eng|sc[-_&]jp|tc[-_&]jp|jpsc|jptc))?"
    r"(?:\.(?:forced|sdh|cc|hi))?"
    rf"\.{_KNOWN_SUBTITLE_EXTS_PATTERN})$",
    re.IGNORECASE,
)
# 合法字幕后缀标记集合（与 TransferChain.SUBTITLE_STEM_TAGS 对齐），用于精准剥离尾段与联动清理归属校验
_SUBTITLE_TAG_TOKENS = frozenset({
    "big5",
    "cc",
    "chi",
    "chinese",
    "chs",
    "chs&eng",
    "chs&jpn",
    "chs-eng",
    "chs-jpn",
    "chs_eng",
    "chs_jpn",
    "cht",
    "cht&eng",
    "cht&jpn",
    "cht-eng",
    "cht-jpn",
    "cht_eng",
    "cht_jpn",
    "cn",
    "cn&en",
    "cn-en",
    "cn_en",
    "default",
    "en",
    "en&cn",
    "en-au",
    "en-ca",
    "en-gb",
    "en-us",
    "en_au",
    "en_ca",
    "en_gb",
    "en_us",
    "eng",
    "eng&chs",
    "eng&cht",
    "eng-chs",
    "eng-cht",
    "eng-gb",
    "eng-us",
    "eng_chs",
    "eng_cht",
    "english",
    "forced",
    "gb",
    "gb2312",
    "hans",
    "hant",
    "hi",
    "hk",
    "ja",
    "ja&eng",
    "ja-en",
    "ja-eng",
    "ja-jp",
    "ja_en",
    "ja_jp",
    "jap",
    "japanese",
    "jp",
    "jp-en",
    "jp-sc",
    "jp-tc",
    "jp_sc",
    "jp_tc",
    "jpn",
    "jpn&chs",
    "jpn&cht",
    "jpn&eng",
    "jpsc",
    "jptc",
    "ko",
    "kor",
    "korean",
    "kr",
    "sc",
    "sc&eng",
    "sc&jp",
    "sc-eng",
    "sc_jp",
    "sdh",
    "sg",
    "tc",
    "tc&eng",
    "tc&jp",
    "tc-eng",
    "tc_jp",
    "tw",
    "und",
    "zh",
    "zh&en",
    "zh-cn",
    "zh-en",
    "zh-hans",
    "zh-hant",
    "zh-hk",
    "zh-mo",
    "zh-sg",
    "zh-tw",
    "zh_cn",
    "zh_en",
    "zh_hans",
    "zh_hant",
    "zh_hk",
    "zh_mo",
    "zh_sg",
    "zh_tw",
    "zho",
    "中文",
    "中英",
    "中字",
    "中文字幕",
    "中英双字",
    "中英双语",
    "双语",
    "双语字幕",
    "简",
    "简中",
    "简日",
    "简繁",
    "简英",
    "简体",
    "简体中文",
    "简体中字",
    "繁",
    "繁中",
    "繁日",
    "繁英",
    "繁体",
    "繁体中文",
    "繁体中字",
    "日本語",
    "日語",
})
_SUBTITLE_TAG_TOKEN_EXTRA_RE = re.compile(
    r"^(?:"
    r"(?:zh[-_])?(?:cn|tw|hk|mo|sg|hans|hant|ch[si]|sc|tc)"
    r"|(?:cn|ch[si]|cht|sc|tc|sg|zho?|zh)[-_&](?:cn|ch[si]|cht|sc|tc|sg|zho?|zh|eng?|jap|ja|jpn)"
    r"|(?:eng?|jap|ja|jpn)[-_&](?:cn|ch[si]|cht|sc|tc|sg|zho?|zh|eng?|jap|ja|jpn)"
    r"|[\u4e00-\u9fa5]{0,3}(?:简|繁|中|双)[\u4e00-\u9fa5]{0,3}(?:体|字|文|语|英|日|繁|简)"
    r")$",
    re.IGNORECASE,
)
_SUBTITLE_TAIL_BRACKET_RE = re.compile(
    r"(?:^|[\s._\-]+)(?:\[([^\]]+)\]|\(([^)]+)\)|【([^】]+)】|（([^）]+)）)\s*$"
)
_SUBTITLE_TAIL_TOKEN_RE = re.compile(
    r"(?:^|[\s._]+)([^\s.\[\]()【】（）]+)\s*$"
)
# 欧美剧第 N 集（非 E00）以单集名 Pilot 结尾的槽位格式，避免误把正片单集名 Pilot 当作先导片变体
_EPISODE_TITLE_PILOT_RE = re.compile(
    r"\s+-\s+S\d{1,4}E0*[1-9]\d*\s+-\s+Pilot$",
    re.IGNORECASE | re.ASCII,
)
_EXPLICIT_BRACKET_PILOT_RE = re.compile(r"[\[【]\s*pilot\s*[\]】]", re.IGNORECASE)
# 多版本共存显式标记（如 {edition-4K}、[version-1080p]、[2160p]、[1080p HDR]）
_EXPLICIT_EDITION_TAG_RE = re.compile(
    r"(?:\{edition-([^}]+)\}|\[(?:edition|version)[\s._-]+([^\]]+)\])",
    re.IGNORECASE,
)
_EXPLICIT_VERSION_BRACKET_RE = re.compile(
    r"[\[【]\s*((?:(?:2160|1080|720|480|4320|1440)[pi]|[248]K|UHD|REMUX|HDR\d*\+?|DV|DoVi|SDR|HEVC|AVC|AV1|x26[45]|H\.?26[45]|Blu[\-.]?Ray|WEB[\-.]?DL|WebRip)"
    r"(?:[\s._\-+]+(?:(?:2160|1080|720|480|4320|1440)[pi]|[248]K|UHD|REMUX|HDR\d*\+?|DV|DoVi|SDR|HEVC|AVC|AV1|x26[45]|H\.?26[45]|10bit|8bit|Blu[\-.]?Ray|WEB[\-.]?DL|WebRip))*)\s*[\]】]",
    re.IGNORECASE,
)



class TransHandler:
    """
    文件转移整理类
    """

    def __init__(self):
        pass

    @staticmethod
    def __normalize_disc_folder_name(value: Optional[str]) -> Optional[str]:
        """
        从 Disc/Disk/DVD/CD 标识中提取盘号并统一为 Disc N。
        """
        if not value:
            return None
        match = re.search(
            r"(?:disc|disk|dvd|cd)[\s._-]*0*(\d{1,3})",
            value,
            re.IGNORECASE,
        )
        if not match:
            return None
        return f"Disc {int(match.group(1))}"

    @classmethod
    def __get_tv_bluray_dir_path(
            cls,
            rendered_path: Path,
            source_item: FileItem,
            meta: MetaBase,
    ) -> Path:
        """
        电视剧原盘目录没有单集文件名，保留季目录并追加盘片目录。
        """
        disc_folder = cls.__normalize_disc_folder_name(getattr(meta, "part", None))
        if not disc_folder and source_item:
            source_name = source_item.name or Path(source_item.path).name
            disc_folder = cls.__normalize_disc_folder_name(source_name)
            if not disc_folder:
                match = re.search(
                    r"(?:^|[^A-Za-z0-9])S\d{1,3}D0*(\d{1,3})(?:[^A-Za-z0-9]|$)",
                    source_name,
                    re.IGNORECASE,
                )
                if match:
                    disc_folder = f"Disc {int(match.group(1))}"
            if not disc_folder:
                disc_folder = source_name

        return rendered_path.parent / (disc_folder or "Disc")

    @staticmethod
    def __update_result(result: TransferInfo, **kwargs):
        """
        更新结果
        """
        # 设置值
        for key, value in kwargs.items():
            if hasattr(result, key):
                current_value = getattr(result, key)
                if current_value is None:
                    current_value = value
                elif isinstance(current_value, list):
                    if isinstance(value, list):
                        current_value.extend(value)
                    else:
                        current_value.append(value)
                elif isinstance(current_value, dict):
                    if isinstance(value, dict):
                        current_value.update(value)
                    else:
                        current_value[key] = value
                elif isinstance(current_value, bool):
                    current_value = value
                elif isinstance(current_value, int):
                    current_value += value or 0
                else:
                    current_value = value
                setattr(result, key, current_value)

    @staticmethod
    def __build_preview_item(
            storage: str,
            path: Path,
            item_type: str,
            size: Optional[int] = None,
    ) -> FileItem:
        """
        构造预览结果中的文件项，不访问真实存储。
        """
        return FileItem(
            storage=storage,
            path=path.as_posix(),
            name=path.name,
            basename=path.stem,
            type=item_type,
            extension=path.suffix.lstrip(".") if item_type == "file" else None,
            size=size if item_type == "file" else None,
        )

    @staticmethod
    def _normalize_nested_dir_segment(segment: str) -> str:
        """规整目录段用于重复嵌套检测，将 Season 01 与 Season 1 视作等价季目录。"""
        cleaned = (segment or "").strip()
        season_match = re.fullmatch(r"season\s+0*(\d+)", cleaned, re.IGNORECASE)
        if season_match:
            return f"season {int(season_match.group(1))}"
        return cleaned.casefold()

    @classmethod
    def _detect_nested_target_overlap(
        cls,
        target_path: Path,
        relative_dirs: Tuple[str, ...],
        explicit_target_path: Optional[Path] = None,
    ) -> Optional[Tuple[Path, str]]:
        """
        检测显式传入的目标路径末尾是否已包含重命名模板的目录前缀（如 标题 (年份) 或 标题 (年份)/Season 1），
        命中时返回冲突路径与重叠层级文本，防止手动整理拼出嵌套重复目录。
        """
        rel_parts = [part for part in relative_dirs if part and part not in (".", "/", "\\")]
        if not rel_parts:
            return None
        norm_rel = [cls._normalize_nested_dir_segment(part) for part in rel_parts]
        candidate_paths: List[Path] = []
        for candidate in (explicit_target_path, target_path):
            if candidate and candidate not in candidate_paths:
                candidate_paths.append(candidate)
        for candidate in candidate_paths:
            anchor = candidate.anchor
            base_parts = [
                part for part in candidate.parts
                if part and part != anchor and part not in (".", "/", "\\")
            ]
            if not base_parts:
                continue
            norm_base = [cls._normalize_nested_dir_segment(part) for part in base_parts]
            max_overlap = min(len(norm_base), len(norm_rel))
            for overlap_len in range(max_overlap, 0, -1):
                if norm_base[-overlap_len:] == norm_rel[:overlap_len]:
                    return candidate, "/".join(rel_parts[:overlap_len])
        return None

    def transfer_media(
        self,
        fileitem: FileItem,
        in_meta: MetaBase,
        mediainfo: MediaInfo,
        target_storage: str,
        target_path: Path,
        transfer_type: str,
        source_oper: StorageBase,
        target_oper: StorageBase,
        need_scrape: Optional[bool] = False,
        need_rename: Optional[bool] = True,
        need_notify: Optional[bool] = True,
        overwrite_mode: Optional[str] = None,
        episodes_info: List[TmdbEpisode] = None,
        preview: Optional[bool] = False,
        explicit_target_path: Optional[Path] = None,
    ) -> TransferInfo:
        """
        识别并整理一个文件或者一个目录下的所有文件
        :param fileitem: 整理的文件对象，可能是一个文件也可以是一个目录
        :param in_meta：预识别元数据
        :param mediainfo: 媒体信息
        :param target_storage: 目标存储
        :param target_path: 目标路径
        :param transfer_type: 文件整理方式
        :param source_oper: 源存储操作对象
        :param target_oper: 目标存储操作对象
        :param need_scrape: 是否需要刮削
        :param need_rename: 是否需要重命名
        :param need_notify: 是否需要通知
        :param overwrite_mode: 覆盖模式
        :param episodes_info: 当前季的全部集信息
        :param preview: 是否仅预览
        :return: TransferInfo、错误信息
        """

        def __is_subtitle_file(_fileitem: FileItem) -> bool:
            """
            判断是否为字幕文件
            :param _fileitem: 文件项
            :return: True/False
            """
            if not _fileitem.extension:
                return False
            if f".{_fileitem.extension.lower()}" in settings.RMT_SUBEXT:
                return True
            return False

        def __is_extra_file(_fileitem: FileItem) -> bool:
            """
            判断是否为附加文件
            :param _fileitem: 文件项
            :return: True/False
            """
            if not _fileitem.extension:
                return False
            if f".{_fileitem.extension.lower()}" in (
                settings.RMT_SUBEXT + settings.RMT_AUDIOEXT
            ):
                return True
            return False

        def __is_special_extra_file(_fileitem: FileItem) -> bool:
            """
            判断是否为特典/附加视频文件（如 NCOP/NCED/Menu/CM/PV/Event/Sample/Special 等无集数编号的视频/样本）
            """
            file_name = _fileitem.name or ""
            return bool(
                re.search(
                    r"(?:^|[\s_.\-\[【(])("
                    r"NC(?:OP|ED)|NCOP|NCED|OP|ED|MENU|PV|CM|TRAILER|TV\s*SPOT|SP|SPECIAL|SAMPLE|PREVIEW|TEASER|OVA|OAD|EVENT|IV|INTERVIEW|LOGO|PRODUCER\s*LOGO|BEHIND\s*THE\s*SCENES|FEATURETTE"
                    r")(?:\d*|[\s_.\-\]】)]|$)",
                    file_name,
                    re.IGNORECASE,
                )
            )

        # 整理结果
        result = TransferInfo()

        try:
            # 重命名格式
            rename_format = settings.RENAME_FORMAT(mediainfo.type)

            # 判断是否为文件夹
            if fileitem.type == "dir":
                # 整理整个目录，一般为蓝光原盘
                if need_rename:
                    rendered_path = self.get_rename_path(
                        path=target_path,
                        template_string=rename_format,
                        rename_dict=self.get_naming_dict(
                            meta=in_meta, mediainfo=mediainfo
                        ),
                        source_path=fileitem.path,
                        source_item=fileitem,
                    )
                    if mediainfo.type == MediaType.TV:
                        new_path = self.__get_tv_bluray_dir_path(
                            rendered_path=rendered_path,
                            source_item=fileitem,
                            meta=in_meta,
                        )
                    else:
                        new_path = DirectoryHelper.get_media_root_path(
                            rename_format, rename_path=rendered_path
                        )
                    if not new_path:
                        self.__update_result(
                            result=result,
                            success=False,
                            message="重命名格式无效",
                            fileitem=fileitem,
                            transfer_type=transfer_type,
                            need_notify=need_notify,
                        )
                        return result
                    if explicit_target_path is not None and mediainfo.type in (
                        MediaType.MOVIE,
                        MediaType.TV,
                    ):
                        try:
                            rel_dir_parts = new_path.relative_to(target_path).parts
                        except ValueError:
                            rel_dir_parts = ()
                        overlap = self._detect_nested_target_overlap(
                            target_path=target_path,
                            relative_dirs=rel_dir_parts,
                            explicit_target_path=explicit_target_path,
                        )
                        if overlap:
                            conflict_path, overlap_text = overlap
                            errmsg = (
                                f"目标路径 {conflict_path} 已包含重命名模板目录（{overlap_text}），"
                                "请选择媒体库根目录或留空自动匹配，避免产生嵌套重复目录"
                            )
                            logger.warn(f"{fileitem.name} {errmsg}")
                            self.__update_result(
                                result=result,
                                success=False,
                                message=errmsg,
                                fileitem=fileitem,
                                fail_list=[fileitem.path],
                                transfer_type=transfer_type,
                                need_notify=False if preview else need_notify,
                            )
                            return result
                else:
                    new_path = target_path / fileitem.name
                if preview:
                    preview_diritem = self.__build_preview_item(
                        storage=target_storage,
                        path=new_path,
                        item_type="dir",
                    )
                    self.__update_result(
                        result=result,
                        success=True,
                        fileitem=fileitem,
                        target_item=preview_diritem,
                        target_diritem=preview_diritem,
                        file_list=[fileitem.path],
                        file_list_new=[new_path.as_posix()],
                        need_scrape=need_scrape,
                        need_notify=False,
                        transfer_type=transfer_type,
                    )
                    return result
                # 原盘大小只计算STREAM目录内的文件大小
                if stream_fileitem := source_oper.get_item(
                    Path(fileitem.path) / "BDMV" / "STREAM"
                ):
                    fileitem.size = sum(
                        (file.size or 0) for file in source_oper.list(stream_fileitem) or []
                    )
                # 检查目标原盘目录覆盖策略
                dir_overflag = False
                try:
                    existing_dir_item = target_oper.get_item_strict(new_path)
                except StorageQueryError as query_err:
                    errmsg = f"无法确认目标目录状态，已跳过整理以避免误覆盖：{new_path} - {query_err}"
                    logger.warn(errmsg)
                    self.__update_result(
                        result=result,
                        success=False,
                        message=errmsg,
                        fileitem=fileitem,
                        fail_list=[fileitem.path],
                        transfer_type=transfer_type,
                        need_notify=need_notify,
                        is_transient=True,
                    )
                    return result
                if existing_dir_item:
                    existing_children = target_oper.list(existing_dir_item) or []
                    if existing_children:
                        if overwrite_mode == "never":
                            self.__update_result(
                                result=result,
                                success=False,
                                message="媒体库存在同名目录，当前覆盖模式为不覆盖",
                                fileitem=fileitem,
                                fail_list=[fileitem.path],
                                transfer_type=transfer_type,
                                need_notify=need_notify,
                            )
                            return result
                        if overwrite_mode == "size":
                            target_stream = target_oper.get_item(
                                new_path / "BDMV" / "STREAM"
                            )
                            target_dir_size: Optional[int] = None
                            if target_stream:
                                target_dir_size = sum(
                                    (f.size or 0)
                                    for f in target_oper.list(target_stream) or []
                                )
                            elif existing_children:
                                target_dir_size = sum(
                                    (f.size or 0)
                                    for f in existing_children
                                    if f.type == "file"
                                )
                            source_dir_size = fileitem.size
                            if source_dir_size is None or target_dir_size is None:
                                self.__update_result(
                                    result=result,
                                    success=False,
                                    message="无法获取源目录或目标目录大小，按大覆盖小模式跳过覆盖",
                                    fileitem=fileitem,
                                    fail_list=[fileitem.path],
                                    transfer_type=transfer_type,
                                    need_notify=need_notify,
                                )
                                return result
                            if target_dir_size >= source_dir_size:
                                logger.info(
                                    f"媒体库存在同名目录且质量更好，按 size 模式策略性跳过覆盖：{new_path}"
                                )
                                self.__update_result(
                                    result=result,
                                    success=True,
                                    message="媒体库存在同名文件，且质量更好，已跳过覆盖",
                                    fileitem=fileitem,
                                    target_diritem=existing_dir_item,
                                    file_list=[fileitem.path] if fileitem.path else [],
                                    file_list_new=[],
                                    transfer_type=transfer_type,
                                    need_scrape=False,
                                    need_notify=False,
                                )
                                return result
                            dir_overflag = True
                        elif overwrite_mode in ("always", "latest"):
                            dir_overflag = True
                        else:
                            dir_overflag = False
                # 整理目录
                new_diritem, errmsg = self.__transfer_dir(
                    fileitem=fileitem,
                    mediainfo=mediainfo,
                    source_oper=source_oper,
                    target_oper=target_oper,
                    target_storage=target_storage,
                    target_path=new_path,
                    transfer_type=transfer_type,
                    result=result,
                    over_flag=dir_overflag,
                )
                if not new_diritem:
                    logger.error(f"文件夹 {fileitem.path} 整理失败：{errmsg}")
                    self.__update_result(
                        result=result,
                        success=False,
                        message=errmsg,
                        fileitem=fileitem,
                        transfer_type=transfer_type,
                        need_notify=need_notify,
                    )
                    return result

                logger.info(f"文件夹 {fileitem.path} 整理成功")
                # 返回整理后的路径
                self.__update_result(
                    result=result,
                    success=True,
                    fileitem=fileitem,
                    target_item=new_diritem,
                    target_diritem=new_diritem,
                    need_scrape=need_scrape,
                    need_notify=need_notify,
                    transfer_type=transfer_type,
                )
                return result
            else:
                # 整理单个文件
                if mediainfo.type == MediaType.TV:
                    # 电视剧
                    if in_meta.begin_episode is None:
                        if __is_special_extra_file(fileitem):
                            logger.info(f"文件 {fileitem.path} 未识别到文件集数，识别为特典/附加视频文件，跳过正片集数整理")
                            self.__update_result(
                                result=result,
                                success=False,
                                message="识别为特典/附加视频文件，已跳过正片集数整理",
                                fileitem=fileitem,
                                fail_list=[fileitem.path] if fileitem.path else [],
                                transfer_type=transfer_type,
                                need_notify=False,
                            )
                            return result

                        logger.warn(f"文件 {fileitem.path} 整理失败：未识别到文件集数")
                        self.__update_result(
                            result=result,
                            success=False,
                            message="未识别到文件集数",
                            fileitem=fileitem,
                            fail_list=[fileitem.path],
                            transfer_type=transfer_type,
                            need_notify=need_notify,
                        )
                        return result

                    # 文件结束季为空
                    in_meta.end_season = None
                    # 文件总季数为1
                    if in_meta.total_season:
                        in_meta.total_season = 1
                    # 尊重文件自身显式标注的多集连播（如 S01E01-E03），仅对疑似父目录误继承的超大集数范围兜底截断
                    if in_meta.total_episode > 2:
                        file_self_meta = (
                            MetaInfoPath(Path(fileitem.name))
                            if fileitem.name
                            else None
                        )
                        has_explicit_multi_ep = bool(
                            file_self_meta
                            and file_self_meta.begin_episode is not None
                            and file_self_meta.end_episode is not None
                            and file_self_meta.end_episode > file_self_meta.begin_episode
                        )
                        if not has_explicit_multi_ep and in_meta.total_episode > 12:
                            in_meta.total_episode = 1
                            in_meta.end_episode = None

                # 目的文件名
                if need_rename:
                    new_file = self.get_rename_path(
                        path=target_path,
                        template_string=rename_format,
                        rename_dict=self.get_naming_dict(
                            meta=in_meta,
                            mediainfo=mediainfo,
                            episodes_info=episodes_info,
                            file_ext=f".{fileitem.extension}",
                        ),
                        source_path=fileitem.path,
                        source_item=fileitem,
                    )

                    # 针对字幕文件，文件名中补充额外标识信息
                    if __is_subtitle_file(fileitem):
                        new_file = self.__rename_subtitles(fileitem, new_file)

                    # 文件目录
                    folder_path = DirectoryHelper.get_media_root_path(
                        rename_format, rename_path=new_file
                    )
                    if not folder_path:
                        self.__update_result(
                            result=result,
                            success=False,
                            message="重命名格式无效",
                            fileitem=fileitem,
                            fail_list=[fileitem.path],
                            transfer_type=transfer_type,
                            need_notify=need_notify,
                        )
                        return result
                    if explicit_target_path is not None and mediainfo.type in (
                        MediaType.MOVIE,
                        MediaType.TV,
                    ):
                        try:
                            rel_dir_parts = new_file.relative_to(target_path).parent.parts
                        except ValueError:
                            rel_dir_parts = ()
                        overlap = self._detect_nested_target_overlap(
                            target_path=target_path,
                            relative_dirs=rel_dir_parts,
                            explicit_target_path=explicit_target_path,
                        )
                        if overlap:
                            conflict_path, overlap_text = overlap
                            errmsg = (
                                f"目标路径 {conflict_path} 已包含重命名模板目录（{overlap_text}），"
                                "请选择媒体库根目录或留空自动匹配，避免产生嵌套重复目录"
                            )
                            logger.warn(f"{fileitem.name} {errmsg}")
                            self.__update_result(
                                result=result,
                                success=False,
                                message=errmsg,
                                fileitem=fileitem,
                                fail_list=[fileitem.path],
                                transfer_type=transfer_type,
                                need_notify=False if preview else need_notify,
                            )
                            return result
                else:
                    safe_name = self._truncate_path_component(
                        fileitem.name or "",
                        preserve_extension=True,
                        max_stem_bytes=_MAX_FILENAME_STEM_BYTES,
                    )
                    new_file = target_path / safe_name
                    folder_path = target_path

                # 目标目录
                if preview:
                    # 预览只做路径推算，不检查目录或同名文件冲突，避免目标存储探测触发真实整理。
                    target_diritem = self.__build_preview_item(
                        storage=target_storage,
                        path=folder_path,
                        item_type="dir",
                    )
                    target_item = self.__build_preview_item(
                        storage=target_storage,
                        path=new_file,
                        item_type="file",
                        size=fileitem.size,
                    )
                    self.__update_result(
                        result=result,
                        success=True,
                        fileitem=fileitem,
                        target_item=target_item,
                        target_diritem=target_diritem,
                        file_list=[fileitem.path],
                        file_list_new=[new_file.as_posix()],
                        file_count=1,
                        total_size=fileitem.size or 0,
                        need_scrape=need_scrape,
                        transfer_type=transfer_type,
                        need_notify=False,
                    )
                    return result

                target_diritem = target_oper.get_folder(folder_path)
                if not target_diritem:
                    logger.error(f"目标目录 {folder_path} 获取失败")
                    self.__update_result(
                        result=result,
                        success=False,
                        message=f"目标目录 {folder_path} 获取失败",
                        fileitem=fileitem,
                        fail_list=[fileitem.path],
                        transfer_type=transfer_type,
                        need_notify=need_notify,
                    )
                    return result

                # 提取源文件的内容变体标识，兜底模板未包含 {{variant}} 导致不同变体互相误覆/误删的场景
                source_stem = Path(fileitem.name or fileitem.path or "").stem
                raw_source_variant = (
                    getattr(in_meta, "content_variant", None)
                    or ContentVariantMatcher().match(title=source_stem)
                    or None
                )
                source_variant = normalize_content_variant_key(raw_source_variant)
                # 判断是否要覆盖，附加文件强制覆盖
                overflag = False
                should_delete_old_versions = False
                if not __is_extra_file(fileitem):
                    # 目标文件（严格查询：无法确认状态时拒绝覆盖，避免已有文件被误覆盖）
                    try:
                        target_item = target_oper.get_item_strict(new_file)
                    except StorageQueryError as query_err:
                        errmsg = f"无法确认目标文件状态，已跳过整理以避免误覆盖：{new_file} - {query_err}"
                        logger.warn(errmsg)
                        self.__update_result(
                            result=result,
                            success=False,
                            message=errmsg,
                            fileitem=fileitem,
                            target_diritem=target_diritem,
                            fail_list=[fileitem.path],
                            transfer_type=transfer_type,
                            need_notify=need_notify,
                            is_transient=True,
                        )
                        return result
                    if target_item:
                        # 目标文件已存在
                        target_file = new_file
                        if target_storage == "local" and new_file.is_symlink():
                            target_file = new_file.readlink()
                            if not new_file.exists():
                                overflag = True
                        if not overflag:
                            # 目标文件已存在
                            logger.info(
                                f"目的文件系统中已经存在同名文件 {target_file}，当前整理覆盖模式设置为 {overwrite_mode}"
                            )
                            # 触发覆盖检查事件，允许插件提供源/目标文件真实大小
                            # 或直接给出覆盖决策（例如 .strm 文件指向网盘原始文件）
                            overwrite_event_data = TransferOverwriteCheckEventData(
                                fileitem=fileitem,
                                target_item=target_item,
                                target_storage=target_storage,
                                target_path=new_file,
                                overwrite_mode=overwrite_mode or "",
                                transfer_type=transfer_type,
                            )
                            overwrite_event = eventmanager.send_event(
                                ChainEventType.TransferOverwriteCheck,
                                overwrite_event_data,
                            )
                            plugin_overwrite: Optional[bool] = None
                            plugin_source_size: Optional[int] = None
                            plugin_target_size: Optional[int] = None
                            if overwrite_event and overwrite_event.event_data:
                                overwrite_event_data = overwrite_event.event_data
                                plugin_overwrite = overwrite_event_data.overwrite
                                plugin_source_size = overwrite_event_data.source_size
                                plugin_target_size = overwrite_event_data.target_size
                                if (
                                    plugin_overwrite is not None
                                    or plugin_source_size is not None
                                    or plugin_target_size is not None
                                ):
                                    logger.info(
                                        f"覆盖检查事件由 {overwrite_event_data.source} 处理："
                                        f"overwrite={plugin_overwrite}, "
                                        f"source_size={plugin_source_size}, "
                                        f"target_size={plugin_target_size}, "
                                        f"reason={overwrite_event_data.reason}"
                                    )
                            if plugin_overwrite is True:
                                overflag = True
                            elif plugin_overwrite is False:
                                self.__update_result(
                                    result=result,
                                    success=False,
                                    message=overwrite_event_data.reason
                                    or "插件决定不覆盖已有文件",
                                    fileitem=fileitem,
                                    target_diritem=target_diritem,
                                    fail_list=[fileitem.path],
                                    transfer_type=transfer_type,
                                    need_notify=need_notify,
                                )
                                return result
                            elif overwrite_mode == "always":
                                conflict_msg = self._check_cross_variant_overwrite_conflict(
                                    source_variant=source_variant,
                                    raw_source_variant=raw_source_variant,
                                    target_path=new_file,
                                )
                                if conflict_msg:
                                    self.__update_result(
                                        result=result,
                                        success=False,
                                        message=conflict_msg,
                                        fileitem=fileitem,
                                        target_diritem=target_diritem,
                                        fail_list=[fileitem.path],
                                        transfer_type=transfer_type,
                                        need_notify=False,
                                    )
                                    return result
                                # 总是覆盖同名文件
                                overflag = True
                            elif overwrite_mode == "size":
                                conflict_msg = self._check_cross_variant_overwrite_conflict(
                                    source_variant=source_variant,
                                    raw_source_variant=raw_source_variant,
                                    target_path=new_file,
                                )
                                if conflict_msg:
                                    self.__update_result(
                                        result=result,
                                        success=False,
                                        message=conflict_msg,
                                        fileitem=fileitem,
                                        target_diritem=target_diritem,
                                        fail_list=[fileitem.path],
                                        transfer_type=transfer_type,
                                        need_notify=False,
                                    )
                                    return result
                                # 存在时大覆盖小，缺失任一方大小信息时拒绝盲目覆盖
                                source_size = (
                                    plugin_source_size
                                    if plugin_source_size is not None
                                    else fileitem.size
                                )
                                target_size = (
                                    plugin_target_size
                                    if plugin_target_size is not None
                                    else target_item.size
                                )
                                if source_size is None or target_size is None:
                                    self.__update_result(
                                        result=result,
                                        success=False,
                                        message="无法获取源文件或目标文件大小，按大覆盖小模式跳过覆盖",
                                        fileitem=fileitem,
                                        target_diritem=target_diritem,
                                        fail_list=[fileitem.path],
                                        transfer_type=transfer_type,
                                        need_notify=need_notify,
                                    )
                                    return result
                                if target_size < source_size:
                                    logger.info(
                                        f"目标文件文件大小更小，将覆盖：{new_file}"
                                    )
                                    overflag = True
                                else:
                                    logger.info(
                                        f"媒体库存在同名文件且质量更好，按 size 模式策略性跳过覆盖：{new_file}"
                                    )
                                    self.__update_result(
                                        result=result,
                                        success=True,
                                        message="媒体库存在同名文件，且质量更好，已跳过覆盖",
                                        fileitem=fileitem,
                                        target_diritem=target_diritem,
                                        file_list=[fileitem.path] if fileitem.path else [],
                                        file_list_new=[],
                                        transfer_type=transfer_type,
                                        need_scrape=False,
                                        need_notify=False,
                                    )
                                    return result
                            elif overwrite_mode == "never":
                                # 存在不覆盖
                                self.__update_result(
                                    result=result,
                                    success=False,
                                    message="媒体库存在同名文件，当前覆盖模式为不覆盖",
                                    fileitem=fileitem,
                                    target_diritem=target_diritem,
                                    fail_list=[fileitem.path],
                                    transfer_type=transfer_type,
                                    need_notify=need_notify,
                                )
                                return result
                            elif overwrite_mode == "latest":
                                conflict_msg = self._check_cross_variant_overwrite_conflict(
                                    source_variant=source_variant,
                                    raw_source_variant=raw_source_variant,
                                    target_path=new_file,
                                )
                                if conflict_msg:
                                    self.__update_result(
                                        result=result,
                                        success=False,
                                        message=conflict_msg,
                                        fileitem=fileitem,
                                        target_diritem=target_diritem,
                                        fail_list=[fileitem.path],
                                        transfer_type=transfer_type,
                                        need_notify=False,
                                    )
                                    return result
                                # 仅保留最新版本：覆盖同名文件，成功后同步清理同季集同变体旧版本
                                logger.info(
                                    f"当前整理覆盖模式设置为仅保留最新版本，将覆盖：{new_file}"
                                )
                                overflag = True
                                should_delete_old_versions = True
                    else:
                        if (
                            target_storage == "local"
                            and new_file.is_symlink()
                            and not new_file.exists()
                        ):
                            # 悬空软链接指向的目标已不存在，无论何种覆盖模式均允许清理重建
                            logger.info(
                                f"目标路径存在悬空软链接，将自动清理并覆写：{new_file}"
                            )
                            overflag = True
                        if overwrite_mode == "latest":
                            # 延迟到新文件整理成功后再删旧版本，避免转移失败或拦截导致旧文件永久丢失
                            should_delete_old_versions = True
                else:
                    # 附加文件：同语言多条不同字幕碰撞时分配区分后缀，避免静默覆盖丢失已有字幕
                    if __is_subtitle_file(fileitem):
                        new_file, overflag = self._resolve_subtitle_collision_path(
                            sub_item=fileitem,
                            target_file=new_file,
                            target_storage=target_storage,
                            target_oper=target_oper,
                        )
                    else:
                        overflag = True

                # 整理文件
                new_item, err_msg = self.__transfer_file(
                    fileitem=fileitem,
                    meta=in_meta,
                    mediainfo=mediainfo,
                    target_storage=target_storage,
                    target_file=new_file,
                    transfer_type=transfer_type,
                    over_flag=overflag,
                    source_oper=source_oper,
                    target_oper=target_oper,
                    result=result,
                )
                if not new_item:
                    err_msg = err_msg or f"{fileitem.path} 整理后未获取到目标文件信息"
                    logger.error(f"文件 {fileitem.path} 整理失败：{err_msg}")
                    self.__update_result(
                        result=result,
                        success=False,
                        message=err_msg,
                        fileitem=fileitem,
                        fail_list=[fileitem.path],
                        transfer_type=transfer_type,
                        need_notify=need_notify,
                    )
                    return result

                if should_delete_old_versions:
                    logger.info(
                        f"当前整理覆盖模式设置为 {overwrite_mode}，新文件已整理成功，正在删除已有旧版本文件 ..."
                    )
                    try:
                        self.__delete_version_files(
                            target_oper,
                            new_file,
                            exclude_path=new_item.path,
                            source_variant=raw_source_variant,
                        )
                    except Exception as cleanup_err:
                        logger.warn(
                            f"清理旧版本文件失败（新文件已保留）：{new_file} - {cleanup_err}"
                        )

                logger.info(f"文件 {fileitem.path} 整理成功")
                self.__update_result(
                    result=result,
                    success=True,
                    fileitem=fileitem,
                    target_item=new_item,
                    target_diritem=target_diritem,
                    need_scrape=need_scrape,
                    transfer_type=transfer_type,
                    need_notify=need_notify,
                )
                return result
        except Exception as e:
            logger.error(f"媒体整理出错：{e}")
            is_transient = (
                not isinstance(e, _NON_TRANSIENT_ERROR_TYPES)
                and isinstance(e, _TRANSIENT_ERROR_TYPES)
            )
            err_msg = f"{type(e).__name__}: {e}" if str(e) else type(e).__name__
            return TransferInfo(
                success=False,
                fileitem=fileitem,
                transfer_type=transfer_type,
                message=err_msg,
                is_transient=is_transient,
            )

    @staticmethod
    def __transfer_command(
        fileitem: FileItem,
        target_storage: str,
        source_oper: StorageBase,
        target_oper: StorageBase,
        target_file: Path,
        transfer_type: str,
    ) -> Tuple[Optional[FileItem], str]:
        """
        处理单个文件
        :param fileitem: 源文件
        :param target_storage: 目标存储
        :param source_oper: 源存储操作对象
        :param target_oper: 目标存储操作对象
        :param target_file: 目标文件路径
        :param transfer_type: 整理方式
        """

        def __get_targetitem(_path: Path) -> FileItem:
            """
            获取文件信息
            """
            return FileItem(
                storage=target_storage,
                path=_path.as_posix(),
                name=_path.name,
                basename=_path.stem,
                type="file",
                size=_path.stat().st_size,
                extension=_path.suffix.lstrip("."),
                modify_time=_path.stat().st_mtime,
            )

        def __build_remote_targetitem(_source_item: FileItem, _path: Path) -> FileItem:
            """
            根据已确认的目标路径构造网盘文件信息，用于兼容元数据延迟可见的存储。
            """
            return FileItem(
                storage=target_storage,
                path=_path.as_posix(),
                name=_path.name,
                basename=_path.stem,
                type=_source_item.type or "file",
                size=_source_item.size,
                extension=_path.suffix.lstrip("."),
                modify_time=_source_item.modify_time,
                thumbnail=_source_item.thumbnail,
            )

        def __get_remote_targetitem(_source_item: FileItem, _path: Path) -> FileItem:
            """
            获取网盘目标文件信息，目标存储索引未刷新时使用目标路径兜底。
            """
            target_item = target_oper.get_item(_path)
            if target_item:
                return target_item
            logger.warn(
                f"目标文件【{target_storage}】{_path} 元数据暂不可见，使用目标路径构造整理结果"
            )
            return __build_remote_targetitem(_source_item, _path)

        if (
            fileitem.storage != target_storage
            and fileitem.storage != "local"
            and target_storage != "local"
        ):
            return None, f"不支持 {fileitem.storage} 到 {target_storage} 的文件整理"

        if fileitem.storage == "local" and target_storage == "local":
            # 创建目录
            if not target_file.parent.exists():
                target_file.parent.mkdir(parents=True, exist_ok=True)
            # 本地到本地
            if transfer_type == "copy":
                state = source_oper.copy(fileitem, target_file.parent, target_file.name)
            elif transfer_type == "move":
                state = source_oper.move(fileitem, target_file.parent, target_file.name)
            elif transfer_type == "link":
                state = source_oper.link(fileitem, target_file)
            elif transfer_type == "softlink":
                state = source_oper.softlink(fileitem, target_file)
            else:
                return None, f"不支持的整理方式：{transfer_type}"
            if state:
                return __get_targetitem(target_file), ""
            else:
                return None, f"{fileitem.path} {transfer_type} 失败"
        elif fileitem.storage == "local" and target_storage != "local":
            # 本地到网盘
            filepath = Path(fileitem.path)
            if not filepath.exists():
                return None, f"文件 {filepath} 不存在"
            if transfer_type == "copy":
                # 复制
                # 根据目的路径创建文件夹
                target_fileitem = target_oper.get_folder(target_file.parent)
                if target_fileitem:
                    # 上传文件
                    new_item = target_oper.upload(
                        target_fileitem, filepath, target_file.name
                    )
                    if new_item:
                        return new_item, ""
                    else:
                        return None, f"{fileitem.path} 上传 {target_storage} 失败"
                else:
                    return (
                        None,
                        f"【{target_storage}】{target_file.parent} 目录获取失败",
                    )
            elif transfer_type == "move":
                # 移动
                # 根据目的路径获取文件夹
                target_fileitem = target_oper.get_folder(target_file.parent)
                if target_fileitem:
                    # 上传文件
                    new_item = target_oper.upload(
                        target_fileitem, filepath, target_file.name
                    )
                    if new_item:
                        # 删除源文件
                        source_oper.delete(fileitem)
                        return new_item, ""
                    else:
                        return None, f"{fileitem.path} 上传 {target_storage} 失败"
                else:
                    return (
                        None,
                        f"【{target_storage}】{target_file.parent} 目录获取失败",
                    )
        elif fileitem.storage != "local" and target_storage == "local":
            # 网盘到本地
            if target_file.exists():
                logger.warn(f"文件已存在：{target_file}")
                return __get_targetitem(target_file), ""
            # 网盘到本地
            if transfer_type in ["copy", "move"]:
                # 先创建目标父目录再下载
                if not target_file.parent.exists():
                    target_file.parent.mkdir(parents=True, exist_ok=True)
                # 下载
                tmp_file = source_oper.download(
                    fileitem=fileitem, path=target_file.parent
                )
                if not tmp_file:
                    return None, f"{fileitem.path} {fileitem.storage} 下载失败"
                tmp_path = Path(tmp_file)
                if not tmp_path.exists():
                    return None, f"{fileitem.path} {fileitem.storage} 下载产物不存在：{tmp_path}"
                # 将 tmp_file 移动到 target_file 并严格校验返回码与落盘状态
                code, errmsg = SystemUtils.move(tmp_path, target_file)
                if code != 0 or not target_file.exists():
                    if tmp_path.exists() and tmp_path != target_file:
                        try:
                            tmp_path.unlink()
                        except OSError:
                            pass
                    return (
                        None,
                        f"{fileitem.path} 移动到 {target_file} 失败：{errmsg or '目标文件不存在'}",
                    )
                if fileitem.size is not None and fileitem.size > 0:
                    actual_size = target_file.stat().st_size
                    if actual_size != fileitem.size:
                        try:
                            target_file.unlink()
                        except OSError:
                            pass
                        return (
                            None,
                            f"{fileitem.path} 下载文件大小不匹配（预期 {fileitem.size}，实际 {actual_size}）",
                        )
                if transfer_type == "move":
                    # 确认本地目标文件已完整落盘后再删除远端源文件
                    source_oper.delete(fileitem)
                return __get_targetitem(target_file), ""
        elif fileitem.storage == target_storage:
            # 同一网盘
            if not source_oper.is_support_transtype(transfer_type):
                return None, f"存储 {fileitem.storage} 不支持 {transfer_type} 整理方式"

            if transfer_type == "copy":
                # 复制文件到新目录
                target_fileitem = target_oper.get_folder(target_file.parent)
                if target_fileitem:
                    copy_item = getattr(source_oper, "copy_item", None)
                    if callable(copy_item):
                        new_item = copy_item(
                            fileitem, Path(target_fileitem.path), target_file.name
                        )
                        if new_item:
                            return new_item, ""
                    elif source_oper.copy(
                            fileitem, Path(target_fileitem.path), target_file.name
                    ):
                        return __get_remote_targetitem(fileitem, target_file), ""
                    return None, f"【{target_storage}】{fileitem.path} 复制文件失败"
                else:
                    return (
                        None,
                        f"【{target_storage}】{target_file.parent} 目录获取失败",
                    )
            elif transfer_type == "move":
                # 移动文件到新目录
                target_fileitem = target_oper.get_folder(target_file.parent)
                if target_fileitem:
                    move_item = getattr(source_oper, "move_item", None)
                    if callable(move_item):
                        new_item = move_item(
                            fileitem, Path(target_fileitem.path), target_file.name
                        )
                        if new_item:
                            return new_item, ""
                    elif source_oper.move(
                            fileitem, Path(target_fileitem.path), target_file.name
                    ):
                        return __get_remote_targetitem(fileitem, target_file), ""
                    return None, f"【{target_storage}】{fileitem.path} 移动文件失败"
                else:
                    return (
                        None,
                        f"【{target_storage}】{target_file.parent} 目录获取失败",
                    )
            elif transfer_type == "link":
                if source_oper.link(fileitem, target_file):
                    return __get_remote_targetitem(fileitem, target_file), ""
                else:
                    return None, f"【{target_storage}】{fileitem.path} 创建硬链接失败"
            else:
                return None, f"不支持的整理方式：{transfer_type}"

        return None, "未知错误"

    @staticmethod
    def _is_subtitle_tag_token(token: str) -> bool:
        """
        判断单个后缀片段是否为合法字幕语言/轨道标记，用于隔离片名正文与校验旧字幕归属。
        """
        cleaned = (token or "").strip().lower()
        if not cleaned:
            return False
        if cleaned in _SUBTITLE_TAG_TOKENS:
            return True
        return bool(_SUBTITLE_TAG_TOKEN_EXTRA_RE.fullmatch(cleaned))

    @classmethod
    def _extract_subtitle_suffix_segment(cls, sub_item: FileItem) -> str:
        """
        剥离主视频同名 stem，仅提取字幕文件名末尾的语言与轨道标记段，
        避免片名正文中的 HK/GB/CN/SC 等词汇触发语言误判。
        """
        raw_name = sub_item.name or (Path(sub_item.path).name if sub_item.path else "")
        ext = (sub_item.extension or "").lstrip(".")
        if ext and raw_name.lower().endswith(f".{ext.lower()}"):
            raw_stem = raw_name[: -(len(ext) + 1)]
        else:
            raw_stem = raw_name
        if not raw_stem:
            return ""

        # 优先在本地同目录精确匹配同名主视频 stem 并直接剥离
        if sub_item.storage == "local" and sub_item.path:
            try:
                parent_dir = Path(sub_item.path).parent
                if parent_dir.is_dir():
                    media_exts = {e.lower() for e in settings.RMT_MEDIAEXT}
                    raw_stem_cf = raw_stem.casefold()
                    best_prefix_len = -1
                    for sibling in parent_dir.iterdir():
                        if not sibling.is_file() or sibling.suffix.lower() not in media_exts:
                            continue
                        video_stem = sibling.stem
                        video_stem_cf = video_stem.casefold()
                        if not video_stem_cf or not raw_stem_cf.startswith(video_stem_cf):
                            continue
                        if len(raw_stem) == len(video_stem) or raw_stem[len(video_stem)] in "._- [【(（":
                            if len(video_stem) > best_prefix_len:
                                best_prefix_len = len(video_stem)
                    if best_prefix_len >= 0:
                        suffix = raw_stem[best_prefix_len:]
                        return f".{suffix.strip('._- ')}." if suffix.strip("._- ") else ""
            except OSError:
                pass

        # 无同目录主视频时，仅从最右侧连续剥离合法字幕标签段，遇到第一个非标签段立即停止
        remaining = raw_stem.strip()
        tail_tags: List[str] = []
        while remaining:
            bracket_match = _SUBTITLE_TAIL_BRACKET_RE.search(remaining)
            if bracket_match:
                content = next(
                    (grp for grp in bracket_match.groups() if grp is not None), ""
                ).strip()
                if cls._is_subtitle_tag_token(content):
                    tail_tags.append(content)
                    remaining = remaining[: bracket_match.start()].rstrip(" ._")
                    continue
            token_match = _SUBTITLE_TAIL_TOKEN_RE.search(remaining)
            if token_match:
                token = token_match.group(1).strip()
                if cls._is_subtitle_tag_token(token):
                    tail_tags.append(token)
                    remaining = remaining[: token_match.start()].rstrip(" ._")
                    continue
            break

        if not tail_tags:
            return ""
        tail_tags.reverse()
        return f".{'.'.join(tail_tags)}."

    @classmethod
    def rename_subtitle_path(cls, sub_item: FileItem, new_file: Path) -> Path:
        """
        对外暴露的字幕目标路径重命名辅助方法，复用主整理链路语言与默认/强制后缀规则。
        """
        return cls.__rename_subtitles(sub_item, new_file)

    @staticmethod
    def __rename_subtitles(sub_item: FileItem, new_file: Path) -> Path:
        """
        重命名字幕文件，仅基于剥离主视频 stem 后的后缀段补充语言与默认/强制标记。
        """
        # 字幕语言正则式（仅在后缀段内匹配，严禁扫描片名正文）
        _zhtw_sub_re = (
            r"([.\[(\s](((zh[-_])?(hk|tw|mo|cht|tc|hant))"
            r"|cht[-_&]?(cht|eng?|jap|ja|jpn)|tc[-_&]?(eng?|jap|ja|jpn)"
            r"|(?:eng?|jap|ja|jpn)[-_&]?(?:cht|tc)"
            r"|繁[体中]?)[.\])\s])"
            r"|繁体中[文字]|中[文字]繁体|繁体|繁中|繁英|繁日|JPTC|tc_jp"
            r"|(?<![a-z0-9\-_])big5(?![a-z0-9\-_])"
        )
        _zhcn_sub_re = (
            r"([.\[(\s](((zh[-_])?(cn|ch[si]|sg|sc|hans))|zho?"
            r"|chinese|(?:cn|ch[si]|sc|sg|zho?|zh)[-_&](?:cn|ch[si]|sc|sg|zho?|zh|eng?|jap|ja|jpn)"
            r"|(?:eng?|jap|ja|jpn)[-_&](?:cn|ch[si]|sc|sg|zho?|zh)"
            r"|简[体中]?)[.\])\s])"
            r"|([\u4e00-\u9fa5]{0,3}[中双][\u4e00-\u9fa5]{0,2}[字文语][\u4e00-\u9fa5]{0,3})"
            r"|简体|简中|简英|简日|简繁|JPSC|sc_jp"
            r"|(?<![a-z0-9\-_])gb(?:2312)?(?![a-z0-9\-_])"
        )
        _ja_sub_re = (
            r"([.\[(\s](ja[-_]jp|jap|ja|jpn|jp"
            r"|(?:jap|ja|jpn|jp)[-_&]?eng?|eng?[-_&]?(?:jap|ja|jpn|jp))[.\])\s])"
            r"|日本語|日語"
        )
        _eng_sub_re = (
            r"[.\[(\s](?:eng(?:[-_](?:us|gb))?|en(?:[-_](?:us|gb|au|ca))?|english)[.\])\s]"
        )

        # 原文件后缀
        file_ext = f".{sub_item.extension}"
        # 仅解析剥离主视频 stem 后的字幕后缀段，防止片名中的 HK/GB/CN/SC 误判
        suffix_segment = TransHandler._extract_subtitle_suffix_segment(sub_item)
        # 新文件语言后缀
        new_file_type = ""

        if suffix_segment:
            # 先识别繁中，避免“繁体中文/繁中字”等名称被后面的“中文/中字”简中兜底规则误判。
            if re.search(_zhtw_sub_re, suffix_segment, re.I):
                new_file_type = ".zh-tw"
            elif re.search(_zhcn_sub_re, suffix_segment, re.I):
                new_file_type = ".chi.zh-cn"
            elif re.search(_ja_sub_re, suffix_segment, re.I):
                new_file_type = ".ja"
            elif re.search(_eng_sub_re, suffix_segment, re.I):
                new_file_type = ".eng"

        has_explicit_default = bool(
            suffix_segment
            and re.search(r"[.\[(\s]default[.\])\s]", suffix_segment, re.I)
        )
        has_explicit_forced = bool(
            suffix_segment
            and re.search(r"[.\[(\s]forced[.\])\s]", suffix_segment, re.I)
        )

        # 保留源字幕显式 .default 标记，或按 DEFAULT_SUB 自动补充默认字幕标识
        is_default = has_explicit_default or (
            (settings.DEFAULT_SUB == "zh-cn" and new_file_type == ".chi.zh-cn")
            or (settings.DEFAULT_SUB == "zh-tw" and new_file_type == ".zh-tw")
            or (settings.DEFAULT_SUB == "ja" and new_file_type == ".ja")
            or (settings.DEFAULT_SUB == "eng" and new_file_type == ".eng")
        )
        new_sub_tag = (
            (".default" if is_default else "")
            + new_file_type
            + (".forced" if has_explicit_forced else "")
        )

        subtitle_name = TransHandler._truncate_path_component(
            new_file.stem + new_sub_tag + file_ext,
            preserve_extension=True,
        )
        return new_file.with_name(subtitle_name)

    @staticmethod
    def _is_same_local_file_content(src_path: Path, dst_path: Path) -> bool:
        """
        判断两个本地文件是否指向同一文件或字节内容完全一致。
        """
        try:
            if not src_path.is_file() or not dst_path.is_file():
                return False
            if src_path.resolve() == dst_path.resolve() or os.path.samefile(
                src_path, dst_path
            ):
                return True
            if src_path.stat().st_size != dst_path.stat().st_size:
                return False
            src_hash = hashlib.sha256()
            dst_hash = hashlib.sha256()
            with src_path.open("rb") as src_fp, dst_path.open("rb") as dst_fp:
                while True:
                    s_chunk = src_fp.read(65536)
                    d_chunk = dst_fp.read(65536)
                    if s_chunk != d_chunk:
                        return False
                    if not s_chunk:
                        break
                    src_hash.update(s_chunk)
                    dst_hash.update(d_chunk)
            return src_hash.digest() == dst_hash.digest()
        except OSError:
            return False

    @classmethod
    def _resolve_subtitle_collision_path(
        cls,
        sub_item: FileItem,
        target_file: Path,
        target_storage: str,
        target_oper: StorageBase,
    ) -> Tuple[Path, bool]:
        """
        检查目标字幕是否发生同语言重名碰撞：
        - 目标不存在或与源文件一致时维持原路径；
        - 已存在不同内容字幕时，在复合字幕后缀前追加源标签或递增序号，避免覆盖丢字幕。
        """
        if target_storage == "local":
            exists = target_file.exists() and not (
                target_file.is_symlink() and not target_file.exists()
            )
            if not exists:
                return target_file, True
            if sub_item.storage == "local" and sub_item.path:
                if cls._is_same_local_file_content(Path(sub_item.path), target_file):
                    return target_file, True
        else:
            existing_item = target_oper.get_item(target_file)
            if not existing_item:
                return target_file, True
            if (
                sub_item.storage == target_storage
                and sub_item.path
                and Path(sub_item.path).as_posix().rstrip("/")
                == target_file.as_posix().rstrip("/")
            ):
                return target_file, True

        # 拆分复合字幕后缀（如 .default.chi.zh-cn.ass）以便将区分标记插入到语言后缀之前
        name = target_file.name
        compound_match = _SUBTITLE_COMPOUND_EXT_RE.search(name)
        if compound_match and compound_match.start() > 0:
            base_stem = name[: compound_match.start()]
            compound_suffix = compound_match.group(1)
        else:
            base_stem = target_file.stem
            compound_suffix = target_file.suffix

        def _path_exists(candidate: Path) -> bool:
            if target_storage == "local":
                return candidate.exists() or candidate.is_symlink()
            return bool(target_oper.get_item(candidate))

        # 优先尝试从源文件名提取末段区分标识（如 chs / zh-cn / sc / tc）
        candidate_tags: List[str] = []
        raw_stem = Path(sub_item.name or "").stem
        if "." in raw_stem:
            tail_token = raw_stem.rsplit(".", 1)[-1].strip()
            clean_token = re.sub(r"[^A-Za-z0-9_\-\u4e00-\u9fa5]+", "", tail_token)
            if clean_token and len(clean_token) <= 24:
                candidate_tags.append(clean_token)

        for tag in candidate_tags:
            tagged_name = cls._truncate_path_component(
                f"{base_stem}.{tag}{compound_suffix}",
                preserve_extension=True,
            )
            candidate = target_file.with_name(tagged_name)
            if candidate != target_file and not _path_exists(candidate):
                return candidate, False

        # 回退使用递增序号保证不覆盖
        for idx in range(2, 100):
            numbered_name = cls._truncate_path_component(
                f"{base_stem}.{idx}{compound_suffix}",
                preserve_extension=True,
            )
            candidate = target_file.with_name(numbered_name)
            if not _path_exists(candidate):
                return candidate, False

        return target_file, False

    def __transfer_dir(
        self,
        fileitem: FileItem,
        mediainfo: MediaInfo,
        source_oper: StorageBase,
        target_oper: StorageBase,
        transfer_type: str,
        target_storage: str,
        target_path: Path,
        result: TransferInfo,
        over_flag: Optional[bool] = False,
    ) -> Tuple[Optional[FileItem], str]:
        """
        整理整个文件夹
        :param fileitem: 源文件
        :param mediainfo: 媒体信息
        :param source_oper: 源存储操作对象
        :param target_oper: 目标存储操作对象
        :param transfer_type: 整理方式
        :param target_storage: 目标存储
        :param target_path: 目标路径
        :param result: 整理结果对象
        :param over_flag: 是否允许覆盖目录内已存在文件
        """
        logger.info(f"正在整理目录：{fileitem.path} 到 {target_path}")
        target_item = target_oper.get_folder(target_path)
        if not target_item:
            return None, f"获取目标目录失败：{target_path}"
        event_data = TransferInterceptEventData(
            fileitem=fileitem,
            mediainfo=mediainfo,
            target_storage=target_storage,
            target_path=target_path,
            transfer_type=transfer_type,
        )
        event = eventmanager.send_event(ChainEventType.TransferIntercept, event_data)
        if event and event.event_data:
            event_data = event.event_data
            # 如果事件被取消，跳过文件整理
            if event_data.cancel:
                logger.debug(
                    f"Transfer dir canceled by event: {event_data.source},"
                    f"Reason: {event_data.reason}"
                )
                return None, event_data.reason
        # 处理所有文件
        state, errmsg = self.__transfer_dir_files(
            fileitem=fileitem,
            target_storage=target_storage,
            source_oper=source_oper,
            target_oper=target_oper,
            target_path=target_path,
            transfer_type=transfer_type,
            result=result,
            over_flag=bool(over_flag),
        )
        if state:
            return target_item, errmsg
        else:
            return None, errmsg

    def __transfer_dir_files(
        self,
        fileitem: FileItem,
        target_storage: str,
        source_oper: StorageBase,
        target_oper: StorageBase,
        transfer_type: str,
        target_path: Path,
        result: TransferInfo,
        over_flag: bool = False,
    ) -> Tuple[bool, str]:
        """
        按目录结构整理目录下所有文件
        :param fileitem: 源文件
        :param target_storage: 目标存储
        :param source_oper: 源存储操作对象
        :param target_oper: 目标存储操作对象
        :param target_path: 目标路径
        :param transfer_type: 整理方式
        :param result: 整理结果对象
        :param over_flag: 是否允许覆盖已有文件
        """
        file_list: List[FileItem] = source_oper.list(fileitem)
        # 整理文件
        for item in file_list:
            if item.type == "dir":
                # 递归整理目录
                new_path = target_path / item.name
                state, errmsg = self.__transfer_dir_files(
                    fileitem=item,
                    target_storage=target_storage,
                    source_oper=source_oper,
                    target_oper=target_oper,
                    transfer_type=transfer_type,
                    target_path=new_path,
                    result=result,
                    over_flag=over_flag,
                )
                if not state:
                    return False, errmsg
            else:
                # 整理文件（复用单文件安全覆盖逻辑）
                new_file = target_path / item.name
                new_item, errmsg = self.__transfer_single_file_with_overwrite(
                    fileitem=item,
                    target_storage=target_storage,
                    source_oper=source_oper,
                    target_oper=target_oper,
                    target_file=new_file,
                    transfer_type=transfer_type,
                    over_flag=over_flag,
                )
                if not new_item:
                    return False, errmsg
                self.__update_result(
                    result=result,
                    file_list=[item.path],
                    file_list_new=[new_item.path],
                )
        # 返回成功
        return True, ""

    @staticmethod
    def _is_same_source_and_target_path(
        fileitem: FileItem,
        target_storage: str,
        target_file: Path,
    ) -> Tuple[bool, bool]:
        """
        判断源与目标是否为同一路径或同一物理文件。

        :return: (is_same_path, is_same_inode)
        """
        if not fileitem or not fileitem.path or fileitem.storage != target_storage:
            return False, False
        if target_storage == "local":
            src_path = Path(fileitem.path)
            try:
                if src_path.resolve(strict=False) == target_file.resolve(strict=False):
                    return True, True
            except OSError:
                if src_path.as_posix().rstrip("/") == target_file.as_posix().rstrip("/"):
                    return True, True
            try:
                if (
                    src_path.exists()
                    and target_file.exists()
                    and not src_path.is_symlink()
                    and not target_file.is_symlink()
                    and os.path.samefile(src_path, target_file)
                ):
                    return False, True
            except OSError:
                pass
            return False, False
        same_remote = (
            Path(fileitem.path).as_posix().rstrip("/")
            == target_file.as_posix().rstrip("/")
        )
        return same_remote, same_remote

    def __transfer_single_file_with_overwrite(
        self,
        fileitem: FileItem,
        target_storage: str,
        source_oper: StorageBase,
        target_oper: StorageBase,
        target_file: Path,
        transfer_type: str,
        over_flag: bool = False,
    ) -> Tuple[Optional[FileItem], str]:
        """
        执行单文件安全转移与覆盖：
        1. 源与目标同路径时直接保护跳过删除并返回当前文件项；
        2. 本地覆盖先原子改名备份，转移失败或异常时回滚恢复旧文件；
        3. 远程同共享改名覆盖失败时将 .bak 改回原名。
        """
        is_same_path, is_same_inode = self._is_same_source_and_target_path(
            fileitem=fileitem,
            target_storage=target_storage,
            target_file=target_file,
        )
        if is_same_path:
            if target_storage == "local" and target_file.exists():
                logger.info(f"源文件与目标文件为同一路径，跳过覆写以防自毁：{target_file}")
                stat_info = target_file.stat()
                return (
                    FileItem(
                        storage=target_storage,
                        path=target_file.as_posix(),
                        name=target_file.name,
                        basename=target_file.stem,
                        type="file",
                        size=stat_info.st_size,
                        extension=target_file.suffix.lstrip("."),
                        modify_time=stat_info.st_mtime,
                    ),
                    "",
                )
            if target_storage != "local":
                existing_same = target_oper.get_item(target_file)
                if existing_same:
                    logger.info(
                        f"远端源文件与目标文件为同一路径，跳过覆写以防自毁：【{target_storage}】{target_file}"
                    )
                    return existing_same, ""

        if (
            is_same_inode
            and target_storage == "local"
            and transfer_type == "link"
            and target_file.exists()
        ):
            logger.info(f"源文件与目标文件已为同一硬链接，跳过重建：{target_file}")
            stat_info = target_file.stat()
            return (
                FileItem(
                    storage=target_storage,
                    path=target_file.as_posix(),
                    name=target_file.name,
                    basename=target_file.stem,
                    type="file",
                    size=stat_info.st_size,
                    extension=target_file.suffix.lstrip("."),
                    modify_time=stat_info.st_mtime,
                ),
                "",
            )

        local_backup_path: Optional[Path] = None
        overwrite_backup_path: Optional[Path] = None
        if target_storage == "local" and (
            target_file.exists() or target_file.is_symlink()
        ):
            is_dangling_symlink = target_file.is_symlink() and not target_file.exists()
            if not over_flag and not is_dangling_symlink:
                logger.warn(f"文件已存在：{target_file}")
                return None, f"{target_file} 已存在"
            if is_dangling_symlink:
                logger.info(f"正在删除悬空软链接：{target_file}")
                target_file.unlink()
            else:
                local_backup_path = target_file.parent / f".mp_bak_{uuid.uuid4().hex[:8]}"
                logger.info(
                    f"正在临时备份已存在文件以安全覆盖：{target_file} -> {local_backup_path.name}"
                )
                try:
                    target_file.rename(local_backup_path)
                except OSError as backup_err:
                    return None, f"{target_file} 覆盖前备份失败：{backup_err}"
        elif target_storage != "local":
            exists_item = target_oper.get_item(target_file)
            if exists_item:
                if not over_flag:
                    logger.warn(f"文件已存在：【{target_storage}】{target_file}")
                    return None, f"【{target_storage}】{target_file} 已存在"
                can_rename_move = (
                    transfer_type == "move"
                    and fileitem.storage == target_storage
                    and bool(fileitem.path)
                    and Path(fileitem.path) != target_file
                    and target_oper.supports_rename_move(Path(fileitem.path), target_file)
                )
                if can_rename_move:
                    backup_name = f".mp_bak_{uuid.uuid4().hex[:8]}{target_file.suffix}"
                    logger.info(
                        f"正在备份已存在的文件以执行同共享改名覆盖：【{target_storage}】{target_file} -> {backup_name}"
                    )
                    if not target_oper.rename(exists_item, backup_name):
                        return None, f"【{target_storage}】{target_file} 覆盖前备份失败"
                    overwrite_backup_path = target_file.parent / backup_name
                else:
                    logger.info(
                        f"正在删除已存在的文件：【{target_storage}】{target_file}"
                    )
                    target_oper.delete(exists_item)

        def _rollback_backup() -> None:
            """转移失败或发生异常时回滚已备份的旧目标文件。"""
            if local_backup_path is not None and local_backup_path.exists():
                if not target_file.exists() and not target_file.is_symlink():
                    try:
                        local_backup_path.rename(target_file)
                        logger.info(f"覆盖失败，已回滚恢复旧目标文件：{target_file}")
                    except OSError as restore_err:
                        logger.error(
                            f"回滚恢复旧目标文件失败，备份仍保留在 {local_backup_path}：{restore_err}"
                        )
            if overwrite_backup_path is not None:
                try:
                    if not target_oper.get_item(target_file):
                        backup_item = target_oper.get_item(overwrite_backup_path)
                        if backup_item and target_oper.rename(backup_item, target_file.name):
                            logger.info(
                                f"【{target_storage}】同共享改名覆盖失败，已回滚恢复旧目标文件：{target_file}"
                            )
                            return
                except Exception as restore_err:
                    logger.warn(
                        f"【{target_storage}】回滚旧目标备份失败：{restore_err}"
                    )
                logger.warn(
                    f"【{target_storage}】同共享改名覆盖失败，已保留源文件与旧目标备份：{overwrite_backup_path}"
                )

        # 执行文件整理命令
        try:
            new_item, errmsg = self.__transfer_command(
                fileitem=fileitem,
                target_storage=target_storage,
                source_oper=source_oper,
                target_oper=target_oper,
                target_file=target_file,
                transfer_type=transfer_type,
            )
        except Exception:
            _rollback_backup()
            raise

        if new_item:
            if local_backup_path is not None:
                try:
                    local_backup_path.unlink(missing_ok=True)
                except OSError as cleanup_err:
                    logger.warn(f"清理本地临时覆盖备份失败：{local_backup_path} - {cleanup_err}")
            if overwrite_backup_path is not None:
                backup_item = target_oper.get_item(overwrite_backup_path)
                if backup_item:
                    target_oper.delete(backup_item)
            return new_item, errmsg

        _rollback_backup()
        return None, errmsg

    def __transfer_file(
        self,
        fileitem: FileItem,
        meta: Optional[MetaBase],
        mediainfo: MediaInfo,
        source_oper: StorageBase,
        target_oper: StorageBase,
        target_storage: str,
        target_file: Path,
        transfer_type: str,
        result: TransferInfo,
        over_flag: Optional[bool] = False,
    ) -> Tuple[Optional[FileItem], str]:
        """
        整理一个文件，同时处理其他相关文件
        :param fileitem: 原文件
        :param meta: 元数据
        :param mediainfo: 媒体信息
        :param source_oper: 源存储操作对象
        :param target_oper: 目标存储操作对象
        :param target_storage: 目标存储
        :param target_file: 新文件
        :param transfer_type: 整理方式
        :param over_flag: 是否覆盖，为True时会先备份或删除再整理
        """
        logger.info(
            f"正在整理文件：【{fileitem.storage}】{fileitem.path} 到 【{target_storage}】{target_file}，"
            f"操作类型：{transfer_type}"
        )
        event_data = TransferInterceptEventData(
            fileitem=fileitem,
            meta=meta,
            mediainfo=mediainfo,
            target_storage=target_storage,
            target_path=target_file,
            transfer_type=transfer_type,
            options={"over_flag": over_flag},
        )
        event = eventmanager.send_event(ChainEventType.TransferIntercept, event_data)
        if event and event.event_data:
            event_data = event.event_data
            # 如果事件被取消，跳过文件整理
            if event_data.cancel:
                logger.debug(
                    f"Transfer file canceled by event: {event_data.source},"
                    f"Reason: {event_data.reason}"
                )
                return None, event_data.reason
        new_item, errmsg = self.__transfer_single_file_with_overwrite(
            fileitem=fileitem,
            target_storage=target_storage,
            source_oper=source_oper,
            target_oper=target_oper,
            target_file=target_file,
            transfer_type=transfer_type,
            over_flag=bool(over_flag),
        )
        if new_item:
            self.__update_result(
                result=result,
                file_list=[fileitem.path],
                file_list_new=[new_item.path],
                file_count=1,
                total_size=fileitem.size,
            )
            return new_item, errmsg
        return None, errmsg

    @staticmethod
    def get_dest_path(
        mediainfo: MediaInfo,
        target_path: Path,
        need_type_folder: Optional[bool] = False,
        need_category_folder: Optional[bool] = False,
    ):
        """
        获取目标路径
        """
        if need_type_folder and mediainfo.type:
            target_path = target_path / mediainfo.type.value
        if need_category_folder and mediainfo.category:
            target_path = target_path / mediainfo.category
        return target_path

    @staticmethod
    def get_dest_dir(
        mediainfo: MediaInfo,
        target_dir: TransferDirectoryConf,
        need_type_folder: Optional[bool] = None,
        need_category_folder: Optional[bool] = None,
    ) -> Path:
        """
        根据设置拼装媒体库目录
        :param mediainfo: 媒体信息
        :param target_dir: 媒体库根目录
        :param need_type_folder: 是否需要按媒体类型创建目录
        :param need_category_folder: 是否需要按媒体类别创建目录
        """
        return build_media_library_path(
            target_dir,
            mediainfo,
            need_type_folder=need_type_folder,
            need_category_folder=need_category_folder,
        )

    @staticmethod
    def get_naming_dict(
        meta: MetaBase,
        mediainfo: MediaInfo,
        file_ext: Optional[str] = None,
        episodes_info: List[TmdbEpisode] = None,
    ) -> dict:
        """
        根据媒体信息，返回Format字典
        :param meta: 文件元数据
        :param mediainfo: 识别的媒体信息
        :param file_ext: 文件扩展名
        :param episodes_info: 当前季的全部集信息
        """
        return TemplateHelper().builder.build(
            meta=meta,
            mediainfo=mediainfo,
            file_extension=file_ext,
            episodes_info=episodes_info,
        )

    @staticmethod
    def _single_episode_key(target_meta: MetaBase) -> Optional[tuple[int, int]]:
        """
        提取无范围后缀的单集季集二元组；多集或非剧集返回 None。
        """
        if (
            target_meta.begin_season is None
            or target_meta.begin_episode is None
            or target_meta.end_season is not None
            or target_meta.end_episode is not None
        ):
            return None
        return (target_meta.begin_season, target_meta.begin_episode)

    @staticmethod
    def _fast_path_stem(path_str: str) -> str:
        """
        纯字符串提取路径不含后缀的文件名，避免在热循环中构造 Path。
        """
        slash = path_str.rfind("/")
        bslash = path_str.rfind("\\")
        name = path_str[max(slash, bslash) + 1:] if (slash >= 0 or bslash >= 0) else path_str
        dot = name.rfind(".")
        if dot > 0 and name[:dot] != "." * dot:
            return name[:dot]
        return name

    @staticmethod
    def _can_skip_version_candidate_for_se(
        target_se: tuple[int, int],
        candidate_stem: str,
    ) -> bool:
        """
        使用预提取的 (season, episode) 对候选文件名执行零列表分配的单集预检。
        """
        if "{[" in candidate_stem:
            return False
        first = _EXPLICIT_SINGLE_SE_RE.search(candidate_stem)
        if first is None or _EXPLICIT_SINGLE_SE_RE.search(candidate_stem, first.end()) is not None:
            return False
        return (
            int(first.group(1)) != target_se[0]
            or int(first.group(2)) != target_se[1]
        )

    @classmethod
    def _can_skip_version_candidate_by_name(
        cls,
        target_meta: MetaBase,
        candidate_stem: str,
    ) -> bool:
        """
        单集电视剧在目标同目录扫描旧版本时，用标准 SxxEyy 预检跳过明显不同季集的文件。
        """
        target_se = cls._single_episode_key(target_meta)
        if target_se is None:
            return False
        return cls._can_skip_version_candidate_for_se(target_se, candidate_stem)

    @staticmethod
    def _truncate_utf8_bytes(text: str, max_bytes: int) -> str:
        """
        按 UTF-8 字符边界安全截断文本，确保编码后字节数不超过上限且不切碎多字节字符。
        """
        if max_bytes <= 0 or not text:
            return ""
        encoded = text.encode("utf-8")
        if len(encoded) <= max_bytes:
            return text
        truncated_chars: List[str] = []
        used_bytes = 0
        for char in text:
            char_len = len(char.encode("utf-8"))
            if used_bytes + char_len > max_bytes:
                break
            truncated_chars.append(char)
            used_bytes += char_len
        return "".join(truncated_chars)

    @classmethod
    def _truncate_filename_stem(cls, stem: str, budget: int) -> str:
        """
        对超长文件名主干（不含扩展名）执行智能保尾截断：
        优先保留季集锚点、变体/分辨率/分卷后缀或电影年份/TMDB ID 与版本尾缀，
        仅截断冗长的片名正文或过长的单集标题，防止超长片名导致全季集数与变体互覆。
        """
        if budget <= 0 or not stem:
            return ""
        if len(stem.encode("utf-8")) <= budget:
            return stem

        # 1. 剧集场景：定位标准季集锚点（优先匹配 " - SxxExx"，再退回普通 "SxxExx"）
        se_match = _FILENAME_DASH_SE_ANCHOR_RE.search(stem) or _FILENAME_PLAIN_SE_ANCHOR_RE.search(stem)
        if se_match and se_match.start() > 0:
            head = stem[: se_match.start()]
            se_anchor = se_match.group(1)
            after_se = stem[se_match.end():]
            full_tail = f"{se_anchor}{after_se}"
            full_tail_bytes = len(full_tail.encode("utf-8"))
            min_head_bytes = min(len(head.encode("utf-8")), 30)
            if full_tail_bytes + min_head_bytes <= budget:
                head_budget = budget - full_tail_bytes
                trimmed_head = cls._truncate_utf8_bytes(head, head_budget).rstrip(" .-")
                if trimmed_head:
                    return f"{trimmed_head}{full_tail}"

            # 尾部本身超长（如超长片名 + 超长单集标题）：保留片名前缀 + SxxExx + 末尾核心标签 + 可容纳的中间段
            se_bytes = len(se_anchor.encode("utf-8"))
            end_tag = ""
            middle = after_se
            end_match = _FILENAME_TRAILING_QUALIFIER_RE.search(after_se)
            if end_match and end_match.start() >= 0:
                candidate_end = end_match.group(1)
                if len(candidate_end.encode("utf-8")) + se_bytes + min_head_bytes <= budget:
                    end_tag = candidate_end
                    middle = after_se[: end_match.start()]
            fixed_bytes = se_bytes + len(end_tag.encode("utf-8"))
            if fixed_bytes < budget:
                remaining = budget - fixed_bytes
                if middle:
                    head_budget = min(len(head.encode("utf-8")), max(min_head_bytes, remaining // 2))
                    middle_budget = remaining - head_budget
                    trimmed_head = cls._truncate_utf8_bytes(head, head_budget).rstrip(" .-")
                    trimmed_middle = cls._truncate_utf8_bytes(middle, middle_budget).rstrip(" .-")
                    if trimmed_head:
                        return f"{trimmed_head}{se_anchor}{trimmed_middle}{end_tag}"
                else:
                    trimmed_head = cls._truncate_utf8_bytes(head, remaining).rstrip(" .-")
                    if trimmed_head:
                        return f"{trimmed_head}{se_anchor}{end_tag}"

        # 2. 电影/无季集场景：优先保留 (year) / {tmdb-ID} 及后续版本/技术参数/分卷尾缀
        # （兼容 " (2024) - 2160p"、" (2024) HDR 2160p ..."、".(2024).HDR.2160p" 等全部模板）
        movie_head: Optional[str] = None
        movie_tail: Optional[str] = None
        movie_tag_matches = [
            m
            for m in _FILENAME_MOVIE_TAG_GROUP_RE.finditer(stem)
            if m.start() > 0 and (m.end() == len(stem) or stem[m.end()] in " .-_")
        ]
        if movie_tag_matches:
            anchor_match = movie_tag_matches[-1]
            movie_head = stem[: anchor_match.start()]
            movie_tail = stem[anchor_match.start():]
        else:
            tail_match = (
                _FILENAME_MOVIE_META_TAIL_RE.search(stem)
                or _FILENAME_TRAILING_QUALIFIER_RE.search(stem)
            )
            if tail_match and tail_match.start() > 0:
                movie_head = stem[: tail_match.start()]
                movie_tail = tail_match.group(1)

        if movie_head is not None and movie_tail is not None:
            head = movie_head
            tail = movie_tail
            tail_bytes = len(tail.encode("utf-8"))
            min_head_bytes = min(len(head.encode("utf-8")), 30)
            if tail_bytes + min_head_bytes <= budget:
                trimmed_head = cls._truncate_utf8_bytes(head, budget - tail_bytes).rstrip(" .-")
                if trimmed_head:
                    return f"{trimmed_head}{tail}"
            # 若电影尾缀含超长规格串，优先保住开头的 (year)/{tmdb-ID} + 末尾短区分后缀，剩余预算保留技术参数
            meta_prefix_match = _MOVIE_META_PREFIX_RE.match(tail)
            if meta_prefix_match:
                meta_prefix = meta_prefix_match.group(1)
                after_meta = tail[meta_prefix_match.end():]
                end_only = _FILENAME_TRAILING_QUALIFIER_RE.search(after_meta)
                end_tag = ""
                middle = after_meta
                meta_prefix_bytes = len(meta_prefix.encode("utf-8"))
                if end_only and end_only.start() >= 0:
                    candidate_end = end_only.group(1)
                    if (
                        meta_prefix_bytes
                        + len(candidate_end.encode("utf-8"))
                        + min_head_bytes
                        <= budget
                    ):
                        end_tag = candidate_end
                        middle = after_meta[: end_only.start()]
                fixed_bytes = meta_prefix_bytes + len(end_tag.encode("utf-8"))
                if fixed_bytes + min_head_bytes <= budget:
                    remaining = budget - fixed_bytes
                    if middle:
                        head_budget = min(
                            len(head.encode("utf-8")),
                            max(min_head_bytes, remaining // 2),
                        )
                        middle_budget = remaining - head_budget
                        trimmed_head = cls._truncate_utf8_bytes(head, head_budget).rstrip(" .-")
                        trimmed_middle = cls._truncate_utf8_bytes(middle, middle_budget).rstrip(" .-")
                        if trimmed_head:
                            return f"{trimmed_head}{meta_prefix}{trimmed_middle}{end_tag}"
                    else:
                        trimmed_head = cls._truncate_utf8_bytes(head, remaining).rstrip(" .-")
                        if trimmed_head:
                            return f"{trimmed_head}{meta_prefix}{end_tag}"
            else:
                end_only = _FILENAME_TRAILING_QUALIFIER_RE.search(tail)
                if end_only and len(end_only.group(1).encode("utf-8")) < tail_bytes:
                    compact_tail = end_only.group(1)
                    compact_bytes = len(compact_tail.encode("utf-8"))
                    if compact_bytes + min_head_bytes <= budget:
                        trimmed_head = cls._truncate_utf8_bytes(
                            head, budget - compact_bytes
                        ).rstrip(" .-")
                        if trimmed_head:
                            return f"{trimmed_head}{compact_tail}"

        trimmed = cls._truncate_utf8_bytes(stem, budget).rstrip(" .")
        return trimmed or cls._truncate_utf8_bytes(stem, budget)

    @classmethod
    def _split_subtitle_compound_suffix(cls, component: str) -> Tuple[str, str]:
        """
        将字幕文件名精准拆分为 ``(主干, 复合语言/轨道/扩展名后缀)``。
        仅从右向左剥离合法字幕标签（``_is_subtitle_tag_token``）与 1~2 位数字序号，
        绝不误吞主视频末尾的 ``.1-ADWeb`` / ``.H265`` / ``.BluRay`` 等技术/制作组片段。
        """
        dot = component.rfind(".")
        if dot <= 0:
            return component, ""
        ext = component[dot:]
        if not re.fullmatch(rf"\.{_KNOWN_SUBTITLE_EXTS_PATTERN}", ext, re.IGNORECASE):
            return component, ""
        body = component[:dot]
        suffix_parts: List[str] = [ext]
        while True:
            prev_dot = body.rfind(".")
            if prev_dot <= 0:
                break
            token = body[prev_dot + 1:]
            if cls._is_subtitle_tag_token(token) or (token.isdigit() and 1 <= len(token) <= 2):
                suffix_parts.append(f".{token}")
                body = body[:prev_dot]
            else:
                break
        suffix_parts.reverse()
        return body, "".join(suffix_parts)

    @classmethod
    def _truncate_path_component(
        cls,
        component: str,
        max_bytes: int = _MAX_PATH_COMPONENT_BYTES,
        preserve_extension: bool = False,
        max_stem_bytes: Optional[int] = None,
    ) -> str:
        """
        对单个路径组件（目录名或文件名）执行 UTF-8 字节上限安全智能截断，防止触发 Errno 63。
        """
        if not component:
            return component
        suffix = ""
        body = component
        if preserve_extension:
            sub_body, sub_suffix = cls._split_subtitle_compound_suffix(component)
            if sub_suffix and sub_body:
                body, suffix = sub_body, sub_suffix
            else:
                dot = component.rfind(".")
                if dot > 0:
                    suffix = component[dot:]
                    body = component[:dot]
            suffix_bytes = len(suffix.encode("utf-8"))
            stem_budget = max_bytes - suffix_bytes if suffix and suffix_bytes < max_bytes else max_bytes
            if max_stem_bytes is not None:
                stem_budget = min(stem_budget, max_stem_bytes)
            if len(component.encode("utf-8")) <= max_bytes and len(body.encode("utf-8")) <= stem_budget:
                return component
            if suffix and suffix_bytes < max_bytes and stem_budget > 0:
                trimmed = cls._truncate_filename_stem(body, stem_budget).rstrip(" .")
                if trimmed:
                    return f"{trimmed}{suffix}"
            fallback = cls._truncate_utf8_bytes(component, max_bytes).rstrip(" .")
            return fallback or cls._truncate_utf8_bytes(component, max_bytes)

        if len(component.encode("utf-8")) <= max_bytes:
            return component
        meta_match = _DIR_TRAILING_YEAR_RE.search(component)
        if meta_match and meta_match.start() > 0:
            suffix = meta_match.group(1)
            body = component[: meta_match.start()]

        suffix_bytes = len(suffix.encode("utf-8"))
        if suffix and suffix_bytes < max_bytes:
            budget = max_bytes - suffix_bytes
            trimmed = cls._truncate_utf8_bytes(body, budget).rstrip(" .")
            if trimmed:
                return f"{trimmed}{suffix}"
        fallback = cls._truncate_utf8_bytes(component, max_bytes).rstrip(" .")
        return fallback or cls._truncate_utf8_bytes(component, max_bytes)

    @classmethod
    def _normalize_rendered_segment(cls, part: str, *, is_file: bool) -> str:
        """
        规整渲染后的单路径段：去除控制字符与首尾空格、清理危险尾点及因空字段产生的双短横空洞。
        """
        cleaned = part.replace("\x00", "")
        cleaned = _CONTROL_CHARS_RE.sub(" ", cleaned).strip()
        if not cleaned or cleaned == "..":
            return cleaned
        if _PURE_DOTS_RE.fullmatch(cleaned):
            # 非 ".." 的纯点目录名/文件名转为全角点，避免丢目录层或触发尾点非法
            return "．" * len(cleaned)
        if not is_file:
            cleaned = cleaned.rstrip(" .")
            if not cleaned:
                return "．"
            return cleaned

        # 文件段仅对主干做空洞规整，绝不改动扩展名
        dot = cleaned.rfind(".")
        if dot > 0 and not cleaned[dot:].endswith(" "):
            stem = cleaned[:dot]
            ext = cleaned[dot:].rstrip(" .")
            if ext == ".":
                ext = ""
        else:
            stem = cleaned.rstrip(" .")
            ext = ""

        stem = _DOUBLE_DASH_GAP_RE.sub(" - ", stem)
        stem = _DASH_BEFORE_PART_RE.sub(r"-\1\2", stem)
        stem = _DASH_BEFORE_DOT_RE.sub(" - ", stem)
        stem = _DASH_BEFORE_HYPHEN_RE.sub(" - ", stem)
        stem = _DASH_MULTI_SPACE_RE.sub(" - ", stem)
        stem = _TRAILING_DASH_GAP_RE.sub("", stem)
        stem = _LEADING_DASH_GAP_RE.sub("", stem)
        stem = stem.strip().rstrip(" .")
        if not stem:
            stem = "．"
        return f"{stem}{ext}"

    @classmethod
    def _sanitize_long_relative_path(
        cls,
        relative_path: Path,
        max_bytes: int = _MAX_PATH_COMPONENT_BYTES,
    ) -> Path:
        """
        对渲染出的相对目标路径逐段检查，拦截目录穿越与非法盘符、规整空洞与控制字符，
        并对超长目录名与文件名执行保尾截断。
        """
        raw_text = str(relative_path).replace("\\", "/")
        raw_parts = [part for part in raw_text.split("/") if part]
        if not raw_parts:
            return Path("")
        sanitized_parts: List[str] = []
        last_index = len(raw_parts) - 1
        stem_cap = (
            min(max_bytes, _MAX_FILENAME_STEM_BYTES)
            if max_bytes > _SUBTITLE_SUFFIX_RESERVE_BYTES
            else max_bytes
        )
        for idx, raw_part in enumerate(raw_parts):
            part = cls._normalize_rendered_segment(raw_part, is_file=(idx == last_index))
            if not part:
                continue
            if part == "..":
                raise ValueError(f"重命名路径包含非法目录穿越段 '..'：{relative_path}")
            # 精准拦截真正盘符段（如 C:/... 拆出的裸 "C:"、C:.. 穿越，或 Windows 盘符相对路径），
            # 避免误杀 POSIX 下合法单字母+冒号片名（如 L: Change the World / C: The Money...）。
            if (
                _BARE_DRIVE_PART_RE.fullmatch(part)
                or _DRIVE_TRAVERSAL_PART_RE.match(part)
                or (idx == 0 and SystemUtils.is_windows() and _WINDOWS_DRIVE_PREFIX_RE.match(part))
            ):
                raise ValueError(f"重命名路径包含非法盘符前缀：{relative_path}")
            sanitized_parts.append(
                cls._truncate_path_component(
                    part,
                    max_bytes=max_bytes,
                    preserve_extension=(idx == last_index),
                    max_stem_bytes=stem_cap if idx == last_index else None,
                )
            )
        return Path(*sanitized_parts) if sanitized_parts else Path("")

    @classmethod
    def extract_content_variant(
        cls,
        text: Optional[str],
        title_prefix: Optional[str] = None,
    ) -> str:
        """
        统一通过 ``ContentVariantMatcher`` 提取规范化内容变体标识；正片返回空字符串。

        :param text: 待检测的变体标识或文件名主干
        :param title_prefix: 可选影片主标题（兼容既有签名，优先直接交由内容变体匹配器识别）
        :return: 规范化内容变体标识（如 Plus、Preview、Pure、Extra），正片返回空字符串
        """
        if not text:
            return ""
        candidate = str(text).strip()
        if not candidate:
            return ""
        matched = ContentVariantMatcher().match(title=candidate)
        if matched or not title_prefix:
            return matched
        escaped_prefix = re.escape(title_prefix.strip())
        if not escaped_prefix:
            return ""
        stripped = re.sub(escaped_prefix, " ", candidate, count=1, flags=re.IGNORECASE).strip()
        return ContentVariantMatcher().match(title=stripped) if stripped else ""

    @classmethod
    def _resolve_content_variant(
        cls,
        explicit_variant: Optional[str],
        stem: Optional[str] = None,
        title_prefix: Optional[str] = None,
    ) -> str:
        """
        综合显式变体字段与文件名主干，解析最终用于覆盖隔离与版本清理的归一化比较键。

        已有明确的 ``explicit_variant``（如中文自定义变体 ``未播``）时直接归一化返回，
        不再回传 ``ContentVariantMatcher().match`` 防止被内置词典二次塌缩。

        :param explicit_variant: 元数据已识别的内容变体标识
        :param stem: 文件名主干（兜底旧元数据未填充 ``content_variant`` 的场景）
        :param title_prefix: 可选片名前缀（兼容旧签名）
        :return: 小写归一化内容变体键；正片返回空字符串
        """
        if explicit_variant and str(explicit_variant).strip():
            return normalize_content_variant_key(str(explicit_variant))
        return normalize_content_variant_key(
            cls.extract_content_variant(stem, title_prefix=title_prefix)
        )

    @classmethod
    def _is_ep1_pilot_title_collision(cls, target_path: Path, target_variant: str) -> bool:
        """
        判断目标文件名中的 Pilot 是否属于欧美剧常规集号（非 E00）单集标题槽位（如 ``绝命毒师 - S01E01 - Pilot``），
        避免正片洗版含英文单集名的同名在库文件被误拦。
        """
        if target_variant != "pilot":
            return False
        stem = target_path.stem or ""
        if "先导片" in stem or _EXPLICIT_BRACKET_PILOT_RE.search(stem):
            return False
        return bool(_EPISODE_TITLE_PILOT_RE.search(stem))

    @classmethod
    def _check_cross_variant_overwrite_conflict(
        cls,
        source_variant: str,
        raw_source_variant: Optional[str],
        target_path: Path,
    ) -> Optional[str]:
        """
        双向校验源与目标的内容变体是否冲突：
        - 衍生撞正片、衍生撞不同衍生、正片撞已有衍生均拦截并返回清晰提示；
        - 豁免欧美剧常规集号单集名（如 Secrets / Pilot）的同名正片洗版。
        """
        target_meta = MetaInfoPath(target_path)
        raw_target_variant = (
            target_meta.content_variant
            or cls.extract_content_variant(target_path.stem)
            or None
        )
        target_variant = cls._resolve_content_variant(
            target_meta.content_variant,
            target_path.stem,
        )
        if source_variant == target_variant:
            return None
        if not source_variant and cls._is_ep1_pilot_title_collision(
            target_path, target_variant
        ):
            return None
        source_label = raw_source_variant or "正片"
        target_label = raw_target_variant or "正片"
        return (
            f"媒体库存在同名不同内容变体文件（当前：{source_label}，目标：{target_label}），"
            "请在重命名格式中加入 {{variant}} 后再整理，已跳过以避免误覆盖"
        )

    @staticmethod
    def _is_same_version_candidate(
        target_meta: MetaBase,
        candidate_meta: MetaBase,
        *,
        source_variant: Optional[str] = None,
        target_stem: Optional[str] = None,
        candidate_stem: Optional[str] = None,
    ) -> bool:
        """
        按 ``(season, episode, part, content_variant)`` 四元组判断目录内已有视频是否属于
        本次入库文件的同一内容旧版本，隔离多 Part（#5862）与不同内容变体（正片 vs 衍生）。

        :param target_meta: 本次保留目标文件的识别结果
        :param candidate_meta: 目录内候选已有文件的识别结果
        :param source_variant: 源文件识别出的内容变体，兜底模板未写 ``{{variant}}`` 的场景
        :param target_stem: 目标文件名主干（兜底未填充 ``content_variant`` 的元数据对象）
        :param candidate_stem: 候选文件名主干（兜底未填充 ``content_variant`` 的元数据对象）
        :return: 是否属于可清理的同内容旧版本
        """
        if candidate_meta.season != target_meta.season or candidate_meta.episode != target_meta.episode:
            return False
        if (target_meta.part or None) != (candidate_meta.part or None):
            return False
        expected_variant = TransHandler._resolve_content_variant(
            source_variant or getattr(target_meta, "content_variant", None),
            target_stem,
            target_meta.name,
        )
        candidate_variant = TransHandler._resolve_content_variant(
            getattr(candidate_meta, "content_variant", None),
            candidate_stem,
            candidate_meta.name,
        )
        return candidate_variant == expected_variant

    @staticmethod
    def _extract_explicit_version_tag(stem: str, meta: MetaBase) -> Optional[str]:
        """
        提取多版本同目录共存时用于显式隔离的版本标签（如 [2160p]/[1080p]、{edition-...}、自定义占位符）。

        普通洗版命名（如 Alpha (2026) 1080p.mkv、Show - S01E01 - 1080p.mkv）返回 None，
        确保正常洗版的 latest 删旧不受影响。
        """
        tags: List[str] = []
        for edition_match in _EXPLICIT_EDITION_TAG_RE.finditer(stem or ""):
            raw_tag = edition_match.group(1) or edition_match.group(2)
            if raw_tag:
                normalized = StringUtils.clear_upper(raw_tag)
                if normalized:
                    tags.append(f"ED:{normalized}")
        for bracket_match in _EXPLICIT_VERSION_BRACKET_RE.finditer(stem or ""):
            normalized = StringUtils.clear_upper(bracket_match.group(1))
            if normalized:
                tags.append(f"BR:{normalized}")
        customization = getattr(meta, "customization", None)
        if customization:
            normalized = StringUtils.clear_upper(str(customization))
            if normalized:
                tags.append(f"CU:{normalized}")
        return "|".join(tags) if tags else None

    @classmethod
    def _iter_matching_version_files(
        cls,
        media_files: list[FileItem],
        path: Path,
        meta: MetaBase,
        exclude_path: Optional[str] = None,
        source_variant: Optional[str] = None,
    ) -> list[FileItem]:
        """
        过滤同目录中与目标季集（或无季集场景下同片名且同年份）、同内容变体、同显式版本域且分片标识一致的其他视频文件。
        """
        media_exts = frozenset(ext.lstrip(".").lower() for ext in settings.RMT_MEDIAEXT)
        target_se = cls._single_episode_key(meta)
        target_str = str(path)
        target_posix = path.as_posix()
        season = meta.season
        episode = meta.episode
        target_name = StringUtils.clear_upper(meta.name or "") if (not season and not episode) else ""
        target_year = str(meta.year).strip() if meta.year else ""
        target_version_tag = cls._extract_explicit_version_tag(path.stem, meta)
        matched: list[FileItem] = []
        for media_file in media_files:
            if media_file.type != "file" or not media_file.path or not media_file.extension:
                continue
            if media_file.path in (target_str, target_posix) or (
                exclude_path and media_file.path == exclude_path
            ):
                continue
            # 当前只有视频文件需要保留最新版本，其余格式无需处理，以避免误删 (issue 5449)
            if media_file.extension.lower() not in media_exts:
                continue
            if target_se is not None and cls._can_skip_version_candidate_for_se(
                target_se,
                cls._fast_path_stem(media_file.path),
            ):
                continue
            media_path = Path(media_file.path)
            if media_path == path:
                continue
            filemeta = MetaInfoPath(media_path)
            # 按 (season, episode, part, content_variant) 四元组隔离版本清理，
            # 防止多 Part (#5862) 与综艺衍生内容互相误删
            if not cls._is_same_version_candidate(
                meta,
                filemeta,
                source_variant=source_variant,
                target_stem=path.stem,
                candidate_stem=media_path.stem,
            ):
                continue
            # 无季集信息（如扁平电影目录）时核对标准化片名与年份一致，避免洗版误删同目录同名不同年份老片
            if not season and not episode:
                if target_name:
                    candidate_name = StringUtils.clear_upper(filemeta.name or "")
                    if candidate_name and candidate_name != target_name:
                        continue
                candidate_year = str(filemeta.year).strip() if filemeta.year else ""
                if target_year and candidate_year and candidate_year != target_year:
                    continue
            # 多版本同目录带不同显式版本标签（如 [2160p] vs [1080p]）时互不删除
            if target_version_tag:
                candidate_version_tag = cls._extract_explicit_version_tag(
                    media_path.stem, filemeta
                )
                if candidate_version_tag and candidate_version_tag != target_version_tag:
                    continue
            matched.append(media_file)
        return matched

    @classmethod
    def _iter_obsolete_companion_files(
        cls,
        media_files: list[FileItem],
        obsolete_videos: list[FileItem],
        path: Path,
        exclude_path: Optional[str] = None,
    ) -> list[FileItem]:
        """
        收集与已选定待删除旧版本视频严格同主干的伴随字幕（RMT_SUBEXT）与 .nfo 文件。

        仅联动清理与被删旧视频主干完全匹配（且不归属于任何保留视频或衍生文件）的伴随文件，
        防止洗版后残留孤儿字幕与 .nfo，同时绝不误删衍生 [Plus] 或其他版本的伴随文件。
        """
        if not obsolete_videos:
            return []
        media_exts = frozenset(ext.lstrip(".").lower() for ext in settings.RMT_MEDIAEXT)
        sub_exts = frozenset(ext.lower() for ext in settings.RMT_SUBEXT)
        target_str = str(path)
        target_posix = path.as_posix()
        new_stem = path.stem

        obsolete_video_paths: set[str] = set()
        obsolete_stems: list[str] = []
        seen_stems: set[str] = set()
        for old_video in obsolete_videos:
            if old_video.path:
                obsolete_video_paths.add(old_video.path)
            old_stem = Path(old_video.name or old_video.path or "").stem
            if old_stem and old_stem != new_stem and old_stem not in seen_stems:
                seen_stems.add(old_stem)
                obsolete_stems.append(old_stem)
        if not obsolete_stems:
            return []

        # 收集同目录中所有保留视频的主干，防止短前缀旧视频误吞更长保留视频（如 .Plus）的伴随字幕
        kept_video_stems: set[str] = {new_stem} if new_stem else set()
        for item in media_files:
            if item.type != "file" or not item.path or not item.extension:
                continue
            if item.extension.lower() in media_exts and item.path not in obsolete_video_paths:
                kept_stem = Path(item.name or item.path).stem
                if kept_stem:
                    kept_video_stems.add(kept_stem)

        companions: list[FileItem] = []
        seen_paths: set[str] = set()
        for candidate in media_files:
            if candidate.type != "file" or not candidate.path or not candidate.extension:
                continue
            if (
                candidate.path in (target_str, target_posix)
                or candidate.path in obsolete_video_paths
                or candidate.path in seen_paths
                or (exclude_path and candidate.path == exclude_path)
            ):
                continue
            ext_dot = f".{candidate.extension.lower()}"
            if ext_dot != ".nfo" and ext_dot not in sub_exts:
                continue
            cand_name = candidate.name or Path(candidate.path).name
            if not cand_name:
                continue

            matched_old = False
            for old_stem in obsolete_stems:
                if ext_dot == ".nfo":
                    if cand_name.lower() == f"{old_stem}.nfo".lower():
                        matched_old = True
                        break
                    continue

                # 伴随字幕必须严格以 f"{old_stem}." 开头，且剩余中间段全部由合法字幕标签或碰撞序号构成
                if not cand_name.startswith(f"{old_stem}."):
                    continue
                if any(
                    len(kept_stem) > len(old_stem) and cand_name.startswith(f"{kept_stem}.")
                    for kept_stem in kept_video_stems
                ):
                    continue
                mid = cand_name[len(old_stem) : -len(ext_dot)]
                if not mid:
                    matched_old = True
                    break
                mid_tokens = [tok for tok in mid.lstrip(".").split(".") if tok]
                if mid_tokens and all(
                    cls._is_subtitle_tag_token(tok) or (tok.isdigit() and len(tok) <= 2)
                    for tok in mid_tokens
                ):
                    matched_old = True
                    break

            if matched_old:
                seen_paths.add(candidate.path)
                companions.append(candidate)

        return companions

    @classmethod
    def __delete_version_files(
        cls,
        storage_oper: StorageBase,
        path: Path,
        exclude_path: Optional[str] = None,
        source_variant: Optional[str] = None,
    ) -> bool:
        """
        删除目录下的所有同版本旧文件，并联动清理被删旧视频的同主干伴随字幕与 .nfo。
        :param storage_oper: 存储操作对象
        :param path: 新版本目标文件路径
        :param exclude_path: 需要额外保留的新文件路径
        :param source_variant: 源文件识别出的内容变体标识
        """
        # 存储
        if not storage_oper:
            return False
        # 识别文件中的季集信息
        meta = MetaInfoPath(path)
        logger.warn(f"正在删除目标目录中其它版本的文件：{path.parent}")
        # 获取父目录
        parent_item = storage_oper.get_item(path.parent)
        if not parent_item:
            logger.warn(f"目录 {path.parent} 不存在")
            return False
        # 检索媒体文件
        media_files = storage_oper.list(parent_item)
        if not media_files:
            logger.info(f"目录 {path.parent} 中没有文件")
            return False
        # 筛选并删除旧版本视频文件
        obsolete_videos = cls._iter_matching_version_files(
            media_files,
            path,
            meta,
            exclude_path=exclude_path,
            source_variant=source_variant,
        )
        for media_file in obsolete_videos:
            logger.info(f"正在删除文件：{media_file.name}")
            storage_oper.delete(media_file)
        # 联动清理归属于被删旧视频的伴随字幕与 .nfo
        for companion_file in cls._iter_obsolete_companion_files(
            media_files,
            obsolete_videos,
            path,
            exclude_path=exclude_path,
        ):
            logger.info(f"正在联动清理旧版本伴随文件：{companion_file.name}")
            storage_oper.delete(companion_file)
        return True

    @staticmethod
    def _sanitize_rename_dict_fields(rename_dict: dict) -> dict:
        """
        对单路径段字段执行兜底路径分隔符与目录穿越清洗，防止绕过 TemplateContextBuilder 注入额外目录层。
        """
        sanitized: dict = {}
        for k, v in rename_dict.items():
            if isinstance(k, str) and k.startswith("_"):
                continue
            if isinstance(k, str) and isinstance(v, str) and k in _SINGLE_SEGMENT_RENAME_FIELDS:
                cleaned = v.replace("\x00", "")
                cleaned = _CONTROL_CHARS_RE.sub(" ", cleaned).strip()
                cleaned = cleaned.replace("/", "／").replace("\\", "＼")
                if k in _STRICT_PATH_RENAME_FIELDS:
                    cleaned = _MULTI_DOTS_RE.sub(lambda m: "．" * len(m.group(0)), cleaned)
                elif _PURE_DOTS_RE.fullmatch(cleaned):
                    cleaned = "．" * len(cleaned)
                if k in _STRICT_PATH_RENAME_FIELDS and not cleaned:
                    continue
                sanitized[k] = cleaned
            else:
                sanitized[k] = v
        return sanitized

    @staticmethod
    def get_rename_path(
        template_string: str,
        rename_dict: dict,
        path: Optional[Path] = None,
        source_path: Optional[str] = None,
        source_item: Optional[FileItem] = None,
    ) -> Path:
        """
        生成重命名后的完整路径，支持智能重命名事件
        :param template_string: Jinja2 模板字符串
        :param rename_dict: 渲染上下文，用于替换模板中的变量
        :param path: 可选的基础路径，如果提供，将在其基础上拼接生成的路径
        :param source_path: 源文件路径，即待整理的文件路径
        :param source_item: 源文件信息，即待整理的文件信息
        :return: 生成的完整路径
        """
        # 渲染前先发事件，让插件有机会往 rename_dict 写字段
        build_event_data = TransferRenameBuildEventData(
            template_string=template_string,
            rename_dict=rename_dict,
            source_path=source_path,
            source_item=source_item,
        )
        build_event = eventmanager.send_event(
            ChainEventType.TransferRenameBuild, build_event_data
        )
        if build_event and build_event.event_data:
            rename_dict = build_event.event_data.rename_dict

        # 使用受限沙箱环境渲染模板，并剥离下划线开头的内部原始对象（如 __meta__ / __mediainfo__），
        # 同时对单段字段执行路径分隔符与 '..' 兜底清洗，防止字段注入额外目录层。
        safe_rename_dict = (
            TransHandler._sanitize_rename_dict_fields(rename_dict)
            if isinstance(rename_dict, dict)
            else {}
        )
        safe_rename_dict = TemplateHelper.dedupe_video_codec_bit(
            template_string, safe_rename_dict
        )
        template = _RENAME_SANDBOX_ENV.from_string(template_string)
        # 渲染生成的字符串
        render_str = template.render(safe_rename_dict)

        logger.debug(f"Initial render string: {render_str}")
        # 发送智能重命名事件
        event_data = TransferRenameEventData(
            template_string=template_string,
            rename_dict=rename_dict,
            render_str=render_str,
            path=path,
            source_path=source_path,
            source_item=source_item,
        )
        event = eventmanager.send_event(ChainEventType.TransferRename, event_data)
        # 检查事件返回的结果
        if event and event.event_data:
            event_data: TransferRenameEventData = event.event_data
            if event_data.updated and event_data.updated_str:
                logger.debug(
                    f"Render string updated by event: "
                    f"{render_str} -> {event_data.updated_str} (source: {event_data.source})"
                )
                render_str = event_data.updated_str

        # 移除前导斜杠、拒绝 '..' 路径穿越并对组件做 UTF-8 安全字节截断
        normalized_render = str(render_str or "").replace("\\", "/").lstrip("/")
        if not normalized_render or normalized_render.strip() == "":
            raise ValueError("重命名模板渲染结果为空")
        relative_target = TransHandler._sanitize_long_relative_path(
            Path(normalized_render)
        )
        if not relative_target.parts:
            raise ValueError("重命名模板渲染结果无效")
        # 目的路径（强制校验最终落点严格位于目标目录内）
        if path:
            final_path = path / relative_target
            base_resolved = path.resolve(strict=False)
            final_resolved = final_path.resolve(strict=False)
            if not final_resolved.is_relative_to(base_resolved):
                raise ValueError(
                    f"重命名路径超出目标媒体库目录范围：{render_str}"
                )
            return final_path
        return relative_target

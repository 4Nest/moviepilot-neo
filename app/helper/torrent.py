from collections.abc import Iterable
from dataclasses import dataclass
import datetime
import re
from functools import lru_cache
from pathlib import Path
from typing import Tuple, Optional, List, Set, Union, Dict, Any
from urllib.parse import unquote

import requests
from torrentool.api import Torrent

from app.core.cache import TTLCache, FileCache
from app.core.config import settings
from app.core.context import Context, TorrentInfo, MediaInfo
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfo
from app.db.site_oper import SiteOper
from app.db.systemconfig_oper import SystemConfigOper
from app.log import logger
from app.modules.indexer.spider.fluxtorrent import (
    FluxTorrentSpider,
    is_fluxtorrent_download_url,
)
from app.schemas.types import MediaType, SystemConfigKey
from app.utils.http import RequestUtils
from app.utils.media import resolve_media_identity
from app.utils.string import StringUtils


@dataclass(frozen=True)
class EpisodeSelection:
    """
    下载目标季与识别阶段已经确认的季集对应关系，不推算未确认的集数。

    :param season: 目标季号，0 表示特别篇
    :param source_season: 种子标题识别修正前的季号；None 表示未标季
    :param episode_map: 标题原集号与目标集号的对应项；空元组表示没有额外换算依据
    """

    season: int
    source_season: Optional[int] = None
    episode_map: Tuple[Tuple[int, int], ...] = ()


def episode_selection_for_context(context: Optional[Context]) -> Optional[EpisodeSelection]:
    """
    从单季候选冻结季集依据，只有等长的明确集号列表才建立逐集对应关系。

    不根据目标季号或单个差值外推整包偏移。来源识别词由文件解析自行应用，
    此处保留应用来源临时词之前的标题坐标，避免标题专用词无法命中文件名。

    :param context: 下载候选上下文
    :return: 单季候选返回冻结的选集依据，否则返回 None
    """
    if context is None:
        return None
    meta = getattr(context, "meta_info", None)
    torrent = getattr(context, "torrent_info", None)
    if meta is None or len(getattr(meta, "season_list", None) or []) != 1:
        return None
    season = meta.season_list[0]
    title = getattr(torrent, "title", None) if torrent else None
    description = getattr(torrent, "description", None) if torrent else None
    original = MetaInfo(title or "", description) if torrent and (title or description) else None
    source_season = original.begin_season if original else None
    source_episodes = original.episode_list if original else []
    target_episodes = list(getattr(meta, "episode_list", None) or [])
    mapping: Tuple[Tuple[int, int], ...] = ()
    if (
        original
        and len(original.season_list) == 1
        and source_episodes
        and len(source_episodes) == len(target_episodes)
        and (source_season != season or source_episodes != target_episodes)
    ):
        mapping = tuple(zip(source_episodes, target_episodes))
    return EpisodeSelection(season=season, source_season=source_season, episode_map=mapping)


def _file_episode_coordinates(
    name: str,
    custom_words: Optional[List[str]],
    selection: Optional[EpisodeSelection],
) -> Tuple[Optional[Set[int]], bool]:
    """
    解析文件并应用明确映射；None 表示季集冲突，布尔值区分无集号附件。
    """
    file_name = Path(name).name
    original = MetaInfo(file_name)
    meta = MetaInfo(file_name, custom_words=custom_words) if custom_words else original
    episodes = set(meta.episode_list)
    numbered = bool(episodes)
    if selection is None:
        return episodes, numbered
    corrected = (meta.begin_season, meta.episode_list) != (
        original.begin_season,
        original.episode_list,
    )
    if (
        not corrected
        and selection.episode_map
        and original.begin_season in (None, selection.source_season)
    ):
        mapping = dict(selection.episode_map)
        mapped = {mapping[episode] for episode in episodes if episode in mapping}
        return mapped or None, numbered
    if meta.begin_season is not None and meta.season_list != [selection.season]:
        return None, numbered
    return episodes, numbered


def torrent_file_episodes(
    name: str,
    custom_words: Optional[List[str]] = None,
    episode_selection: Optional[EpisodeSelection] = None,
) -> Set[int]:
    """
    返回文件在目标季中的已确认集号，供下载候选检查复用；冲突不贡献集数。

    :param name: 种子内文件路径或文件名
    :param custom_words: 当前下载来源的临时识别词列表
    :param episode_selection: 冻结的目标季与映射关系
    :return: 已确认的目标集号集合
    """
    episodes, _numbered = _file_episode_coordinates(name, custom_words, episode_selection)
    return episodes or set()


def select_episode_files(
    files: Iterable[Tuple[int, Set[int], bool]],
    episodes: Set[int],
    *,
    excluded: Optional[Set[int]] = None,
    allow_single_fallback: bool = True,
) -> Tuple[List[int], List[int], Set[int]]:
    """
    按视频覆盖集数选择文件，保留无集号的非视频附属文件。

    多集文件与目标集有交集即选中，允许一并下载同文件中的其它集。仅请求一集且
    只有一个单集或无集号视频时，沿用识别修正后的唯一视频兜底；附属文件不证明视频覆盖。

    :param files: 文件索引、已按来源识别词解析的集数、是否为视频组成的条目
    :param episodes: 本次需要完整覆盖的目标集数
    :param excluded: 季集依据冲突的文件，不能参与匹配或唯一视频兜底
    :param allow_single_fallback: 是否允许唯一视频兜底
    :return: 需要下载的索引、不下载的索引、已选视频覆盖的集数；输入条目不会被修改
    """
    target_episodes = set(episodes or set())
    wanted: List[int] = []
    unwanted: List[int] = []
    matched: Set[int] = set()
    media_files: List[Tuple[int, Set[int]]] = []
    for file_id, file_episodes, is_video in files:
        if is_video:
            media_files.append((file_id, file_episodes))
        if excluded and file_id in excluded:
            unwanted.append(file_id)
        elif file_episodes.intersection(target_episodes):
            wanted.append(file_id)
            if is_video:
                matched.update(file_episodes)
        elif not file_episodes and not is_video:
            wanted.append(file_id)
        else:
            unwanted.append(file_id)
    if (
        allow_single_fallback
        and not target_episodes.issubset(matched)
        and len(target_episodes) == 1
        and len(media_files) == 1
    ):
        file_id, file_episodes = media_files[0]
        # 无交集的多集视频不能用唯一视频规则冒充目标单集。
        if len(file_episodes) <= 1 and (not excluded or file_id not in excluded):
            unwanted.remove(file_id)
            wanted.append(file_id)
            matched.update(target_episodes)
    return wanted, unwanted, matched


def select_torrent_files(
    files: Iterable[Tuple[int, str]],
    episodes: Set[int],
    media_extensions: Iterable[str],
    custom_words: Optional[str] = None,
    episode_selection: Optional[EpisodeSelection] = None,
    *,
    allow_single_fallback: bool = True,
) -> Tuple[List[int], List[int], Set[int]]:
    """
    按目标季和已确认映射选择真实文件，下载器与历史结算共用相同规则。

    :param files: 下载器文件索引和路径；仅解析文件名，父目录不作为季集依据
    :param episodes: 必须由视频完整覆盖的目标集号
    :param media_extensions: 视频后缀；历史调用方可传入其媒体后缀集合
    :param custom_words: 来源临时识别词，先于明确映射应用，避免重复换算
    :param episode_selection: 冻结的目标季与映射；None 保留旧调用方的集号选集行为
    :param allow_single_fallback: 历史去重后不能用剩余唯一文件冒充原始单文件种子
    :return: 需要下载的索引、不下载的索引和已选视频覆盖的目标集号
    """
    extensions = {str(extension).lower() for extension in media_extensions}
    words = custom_words.splitlines() if custom_words else None
    entries: List[Tuple[int, Set[int], bool]] = []
    excluded: Set[int] = set()
    for file_id, name in files:
        safe_name = str(name or "")
        is_video = Path(safe_name).suffix.lower() in extensions
        mapped, numbered = _file_episode_coordinates(safe_name, words, episode_selection)
        if mapped is None and (is_video or numbered):
            excluded.add(file_id)
        entries.append((file_id, mapped or set(), is_video))
    return select_episode_files(
        entries,
        set(episodes or set()),
        excluded=excluded,
        allow_single_fallback=allow_single_fallback,
    )


_SIZE_UNIT = 1024 * 1024
# NexusPHP 首次下载提示会随站点会话语言返回简体或繁体文案。
_FIRST_DOWNLOAD_MARKERS = tuple(
    marker.encode("utf-8") for marker in ("下载种子文件", "下載種子檔案")
)


@lru_cache(maxsize=512)
def _compile_filter_pattern(pattern: str) -> re.Pattern:
    """
    编译订阅/工作流附加过滤正则。
    用户输入沿用原本的正则语义，缓存只减少同一规则反复匹配大量种子时的编译成本。
    """
    return re.compile(r"%s" % pattern, re.I)


def _filter_pattern_search(pattern: Union[str, int, float], content: str) -> bool:
    """
    按原有字符串插值语义执行过滤正则匹配。
    """
    return bool(_compile_filter_pattern(str(pattern)).search(content))


@lru_cache(maxsize=256)
def _parse_filter_size_range(size_range: str) -> Tuple[str, float, Optional[float]]:
    """
    解析附加过滤的大小范围，单位为 MB。
    """
    if size_range.find("-") != -1:
        size_min, size_max = size_range.split("-")
        return "between", float(size_min.strip()) * _SIZE_UNIT, float(size_max.strip()) * _SIZE_UNIT
    if size_range.startswith(">"):
        return "gte", float(size_range[1:].strip()) * _SIZE_UNIT, None
    if size_range.startswith("<"):
        return "lte", 0, float(size_range[1:].strip()) * _SIZE_UNIT
    return "unknown", 0, None


_INVALID_TORRENT_REGION = "invalid_torrents"
_INVALID_TORRENT_MAXSIZE = 128
_INVALID_TORRENT_TTL = 24 * 3600


class TorrentRequestError(RuntimeError):
    """
    种子传输请求返回的安全网络诊断，不包含下载地址、Cookie 或代理凭据。
    """


class TorrentHelper:
    """
    种子帮助类
    """

    def __init__(self):
        """初始化种子失败地址缓存"""
        self._invalid_torrents = TTLCache(
            region=_INVALID_TORRENT_REGION,
            maxsize=_INVALID_TORRENT_MAXSIZE,
            ttl=_INVALID_TORRENT_TTL,
        )

    @staticmethod
    def _request_torrent(
        *,
        method: str,
        url: str,
        cookie: Optional[str] = None,
        ua: Optional[str] = None,
        referer: Optional[str] = None,
        proxy: Optional[bool] = False,
        allow_redirects: bool = True,
        data: Optional[Dict[str, Any]] = None,
    ):
        """
        发起种子 HTTP 请求，把传输异常转换为不含 URL 或凭据的故障类别。
        """
        client = RequestUtils(
            ua=ua,
            cookies=cookie,
            referer=referer,
            proxies=settings.PROXY if proxy else None,
        )
        try:
            if method == "POST":
                return client.post_res(
                    url=url,
                    data=data,
                    allow_redirects=allow_redirects,
                    raise_exception=True,
                )
            return client.get_res(
                url=url,
                allow_redirects=allow_redirects,
                raise_exception=True,
            )
        except requests.exceptions.RequestException as err:
            reason = next(
                (
                    label
                    for kind, label in (
                        (requests.exceptions.ProxyError, "代理连接失败，请检查站点代理配置"),
                        (requests.exceptions.Timeout, "请求超时"),
                        (requests.exceptions.SSLError, "TLS 连接失败"),
                        (requests.exceptions.ConnectionError, "网络连接失败"),
                    )
                    if isinstance(err, kind)
                ),
                "网络请求失败",
            )
            raise TorrentRequestError(f"无法打开链接：{reason}") from None

    def download_torrent(self, url: str,
                         cookie: Optional[str] = None,
                         ua: Optional[str] = None,
                         referer: Optional[str] = None,
                         proxy: Optional[bool] = False,
                         cache_invalid: bool = True) \
            -> Tuple[Optional[Path], Optional[Union[str, bytes]], Optional[str], Optional[list], Optional[str]]:
        """
        把种子下载到本地
        :param url: 种子下载地址
        :param cookie: 站点 Cookie
        :param ua: 请求 User-Agent
        :param referer: 请求来源地址
        :param proxy: 是否使用系统代理
        :param cache_invalid: 是否缓存失败地址；短时凭证地址必须关闭
        :return: 种子缓存相对路径【用于索引缓存】, 种子内容、种子主目录、种子文件清单、错误信息
        """
        if url.startswith("magnet:"):
            return None, url, "", [], f"磁力链接"
        # 构建 torrent 种子文件的缓存路径
        cache_path = Path(StringUtils.md5_hash(url)).with_suffix(".torrent")
        # 缓存处理器
        cache_backend = FileCache()
        # 读取缓存的种子文件
        torrent_content = cache_backend.get(cache_path.as_posix(), region="torrents")
        if torrent_content:
            # 缓存已存在
            try:
                # 获取种子目录和文件清单
                folder_name, file_list = self.get_fileinfo_from_torrent_content(torrent_content)
                # 无法获取信息，则认为缓存文件无效
                if not folder_name and not file_list:
                    raise ValueError("无效的缓存种子文件")
                # 成功拿到种子数据
                return cache_path, torrent_content, folder_name, file_list, ""
            except Exception as err:
                logger.error(f"处理缓存的种子文件 {cache_path} 时出错: {err}，将重新下载")
        # 下载种子文件
        effective_ua = (
            FluxTorrentSpider.get_user_agent(ua)
            if is_fluxtorrent_download_url(url) and (not ua or ua == settings.USER_AGENT)
            else ua
        )
        try:
            req = self._request_torrent(
                method="GET",
                url=url,
                cookie=cookie,
                ua=effective_ua,
                referer=referer,
                proxy=proxy,
                allow_redirects=False,
            )
            while req and req.status_code in [301, 302]:
                url = req.headers['Location']
                if url and url.startswith("magnet:"):
                    return None, url, "", [], f"获取到磁力链接"
                effective_ua = (
                    FluxTorrentSpider.get_user_agent(ua)
                    if is_fluxtorrent_download_url(url) and (not ua or ua == settings.USER_AGENT)
                    else effective_ua
                )
                req = self._request_torrent(
                    method="GET",
                    url=url,
                    cookie=cookie,
                    ua=effective_ua,
                    referer=referer,
                    proxy=proxy,
                    allow_redirects=False,
                )
        except TorrentRequestError as err:
            return cache_path, None, "", [], str(err)
        if req and req.status_code == 200:
            if not req.content:
                return cache_path, None, "", [], "未下载到种子数据"
            # 解析内容格式
            if req.content.startswith(b"magnet:"):
                # 磁力链接
                return cache_path, req.text, "", [], f"获取到磁力链接"
            if any(marker in req.content for marker in _FIRST_DOWNLOAD_MARKERS):
                # 首次下载提示页面
                skip_flag = False
                try:
                    forms = re.findall(r'<form.*?action="(.*?)".*?>(.*?)</form>', req.text, re.S)
                    for form in forms:
                        action = form[0]
                        if action != "?":
                            continue
                        action = url
                        inputs = re.findall(r'<input.*?name="(.*?)".*?value="(.*?)".*?>', form[1], re.S)
                        if inputs:
                            data = {}
                            for item in inputs:
                                data[item[0]] = item[1]
                            # 改写req
                            req = self._request_torrent(
                                method="POST",
                                url=action,
                                cookie=cookie,
                                ua=effective_ua,
                                referer=referer,
                                proxy=proxy,
                                data=data,
                            )
                            if req and req.status_code == 200:
                                # 检查是不是种子文件，如果不是抛出异常
                                Torrent.from_string(req.content)
                                # 跳过成功
                                logger.info("触发了站点首次种子下载，已自动跳过")
                                skip_flag = True
                            elif req is not None:
                                logger.warn(f"触发了站点首次种子下载，且无法自动跳过，"
                                            f"返回码：{req.status_code}，错误原因：{req.reason}")
                            else:
                                logger.warn("触发了站点首次种子下载，且无法自动跳过")
                        break
                except TorrentRequestError as err:
                    return cache_path, None, "", [], str(err)
                except Exception as err:
                    logger.warn(f"触发了站点首次种子下载，尝试自动跳过时出现错误：{str(err)}")
                if not skip_flag:
                    return cache_path, None, "", [], "种子数据有误，请确认链接是否正确，如为PT站点则需手工在站点下载一次种子"
            # 种子内容
            if req.content:
                # 检查是不是种子文件，如果不是仍然抛出异常
                try:
                    # 获取种子目录和文件清单
                    folder_name, file_list = self.get_fileinfo_from_torrent_content(req.content)
                    if file_list:
                        # 保存到缓存
                        cache_backend.set(cache_path.as_posix(), req.content, region="torrents")
                    # 成功拿到种子数据
                    return cache_path, req.content, folder_name, file_list, ""
                except Exception as err:
                    logger.error(f"种子文件解析失败：{str(err)}")
                # 种子数据仍然错误
                return cache_path, None, "", [], "种子数据有误，请确认链接是否正确"
            # 返回失败
            return cache_path, None, "", [], ""
        elif req is None:
            return cache_path, None, "", [], "无法打开链接"
        elif req.status_code == 429:
            return cache_path, None, "", [], "触发站点流控，请稍后重试"
        else:
            # 把错误的种子记下来，避免重复使用
            if cache_invalid:
                self.add_invalid(url)
            return cache_path, None, "", [], f"下载种子出错，状态码：{req.status_code}"

    def get_torrent_info(self, torrent_path: Path) -> Tuple[str, List[str]]:
        """
        获取种子文件的文件夹名和文件清单
        :param torrent_path: 种子文件路径
        :return: 文件夹名、文件清单，单文件种子返回空文件夹名
        """
        if not torrent_path or not torrent_path.exists():
            return "", []
        try:
            torrentinfo = Torrent.from_file(torrent_path)
            # 获取文件清单
            return self.get_fileinfo_from_torrent(torrentinfo)
        except Exception as err:
            logger.error(f"种子文件解析失败：{str(err)}")
            return "", []

    @staticmethod
    def get_fileinfo_from_torrent(torrent: Torrent) -> Tuple[str, List[str]]:
        """
        从种子文件中获取文件清单
        :param torrent: 种子文件对象
        :return: 文件夹名、文件清单，单文件种子返回空文件夹名
        """
        if not torrent or not torrent.files:
            return "", []
        # 获取文件清单
        if len(torrent.files) == 1 and torrent.files[0].name == torrent.name:
            # 单文件种子目录名返回空
            folder_name = ""
            # 单文件种子
            file_list = [torrent.name]
        else:
            # 目录名
            folder_name = torrent.name
            # 文件清单，如果一级目录与种子名相同则去掉
            file_list = []
            for fileinfo in torrent.files:
                file_path = Path(fileinfo.name)
                # 根路径
                root_path = file_path.parts[0]
                if root_path == folder_name:
                    file_list.append(str(file_path.relative_to(root_path)))
                else:
                    file_list.append(fileinfo.name)
        logger.debug(f"解析种子：{torrent.name} => 目录：{folder_name}，文件清单：{file_list}")
        return folder_name, file_list

    def get_fileinfo_from_torrent_content(self, torrent_content: Union[str, bytes]) -> Tuple[str, List[str]]:
        """
        从种子内容中获取文件夹名和文件清单
        :param torrent_content: 种子内容
        :return: 文件夹名、文件清单，单文件种子返回空文件夹名
        """

        if not torrent_content:
            return "", []

        # 检查是否为磁力链接
        if StringUtils.is_magnet_link(torrent_content):
            return "", []

        try:
            # 解析种子内容
            torrentinfo = Torrent.from_string(torrent_content)
            # 获取文件清单
            return self.get_fileinfo_from_torrent(torrentinfo)
        except Exception as err:
            logger.error(f"种子内容解析失败：{str(err)}")
            return "", []

    @staticmethod
    def get_url_filename(req: Any, url: str) -> str:
        """
        从下载请求中获取种子文件名
        """
        if not req:
            return ""
        disposition = req.headers.get('content-disposition') or ""
        file_name = re.findall(r"filename=\"?(.+)\"?", disposition)
        if file_name:
            file_name = unquote(str(file_name[0].encode('ISO-8859-1').decode()).split(";")[0].strip())
            if file_name.endswith('"'):
                file_name = file_name[:-1]
        elif url and url.endswith(".torrent"):
            file_name = unquote(url.split("/")[-1])
        else:
            file_name = str(datetime.datetime.now())
        return file_name

    @staticmethod
    def sort_torrents(torrent_list: List[Context]) -> List[Context]:
        """
        对种子对行排序：torrent、site、upload、seeder
        """
        if not torrent_list:
            return []

        # 下载规则
        priority_rule: List[str] = SystemConfigOper().get(
            SystemConfigKey.TorrentsPriority) or ["torrent", "upload", "seeder"]
        # 站点上传量
        site_uploads = {
            site.name: site.upload for site in SiteOper().get_userdata_latest()
        }

        def get_sort_str(_context):
            """
            拼装排序字段
            """
            _meta = _context.meta_info
            _torrent = _context.torrent_info
            _media = _context.media_info
            # 标题
            _title = str(_media.title).ljust(200, ' ')
            # 站点优先级
            _site_order = str(999 - (_torrent.site_order or 0)).rjust(3, '0')
            # 站点上传量
            _site_upload = str(site_uploads.get(_torrent.site_name) or 0).rjust(30, '0')
            # 资源优先级
            _torrent_order = str(_torrent.pri_order or 0).rjust(3, '0')
            # 资源做种数
            _torrent_seeders = str(_torrent.seeders or 0).rjust(10, '0')
            # 季集
            if not _meta.episode_list:
                # 无集数的排最前面
                _season_episode = "%s%s" % (str(len(_meta.season_list)).rjust(3, '0'), "9999")
            else:
                # 集数越多的排越前面
                _season_episode = "%s%s" % (str(len(_meta.season_list)).rjust(3, '0'),
                                            str(len(_meta.episode_list)).rjust(4, '0'))
            # 根据下载规则的顺序拼装排序字符串
            _sort_str = _title
            for rule in priority_rule:
                if rule == "torrent":
                    _sort_str += _torrent_order
                elif rule == "site":
                    _sort_str += _site_order
                elif rule == "upload":
                    _sort_str += _site_upload
                elif rule == "seeder":
                    _sort_str += _torrent_seeders
            _sort_str += _season_episode
            return _sort_str

        # 排序
        return sorted(torrent_list, key=lambda x: get_sort_str(x), reverse=True)

    def sort_group_torrents(self, torrent_list: List[Context]) -> List[Context]:
        """
        对媒体信息进行排序、去重
        """
        if not torrent_list:
            return []

        # 排序
        torrent_list = self.sort_torrents(torrent_list)

        # 控重
        result = []
        _added = []
        # 排序后重新加入数组，按真实名称控重，即只取每个名称的第一个
        for context in torrent_list:
            # 控重的主链是名称、年份、季、集
            meta = context.meta_info
            media = context.media_info
            if media.type == MediaType.TV:
                media_name = "%s%s" % (media.title_year,
                                       meta.season_episode)
            else:
                media_name = media.title_year
            if media_name not in _added:
                _added.append(media_name)
                result.append(context)

        return result

    @staticmethod
    def get_torrent_episodes(
        files: list,
        custom_words: Optional[List[str]] = None,
        episode_selection: Optional[EpisodeSelection] = None,
    ) -> list:
        """
        从种子的文件清单中获取所有集数。

        :param files: 种子文件清单
        :param custom_words: 当前下载来源的临时自定义识别词列表
        :param episode_selection: 目标季和已经确认的季集对应关系，冲突文件不贡献集数
        :return: 识别到的全部集数列表
        """
        episodes: Set[int] = set()
        for file in files:
            if not file:
                continue
            file_path = Path(file)
            if not file_path.suffix or file_path.suffix.lower() not in settings.RMT_MEDIAEXT:
                continue
            episodes.update(
                torrent_file_episodes(
                    file_path.name,
                    custom_words=custom_words,
                    episode_selection=episode_selection,
                )
            )
        return list(episodes)

    def is_invalid(self, url: Optional[str]) -> bool:
        """
        判断种子是否是无效种子
        """
        return url in self._invalid_torrents if url else True

    def add_invalid(self, url: str):
        """
        添加无效种子
        """
        if url not in self._invalid_torrents:
            self._invalid_torrents[url] = True

    def remove_invalid(self, url: Optional[str]) -> None:
        """
        人工确认资源后清除该下载地址的无效标记，其他地址的保护继续生效。
        """
        if url:
            self._invalid_torrents.pop(url, False)

    async def async_remove_invalid(self, url: Optional[str]) -> None:
        """
        异步清除该下载地址的无效标记，与同步写入共用同一缓存区域。
        """
        self.remove_invalid(url)

    @staticmethod
    def match_torrent(mediainfo: MediaInfo, torrent_meta: MetaBase, torrent: TorrentInfo) -> bool:
        """
        检查种子是否匹配媒体信息
        :param mediainfo: 需要匹配的媒体信息
        :param torrent_meta: 种子识别信息
        :param torrent: 种子信息
        """
        # 比对词条指定的tmdbid
        if any((
                torrent_meta.tmdbid, torrent_meta.doubanid,
                torrent_meta.bangumiid, torrent_meta.anilistid,
        )):
            if torrent_meta.tmdbid and torrent_meta.tmdbid == mediainfo.tmdb_id:
                logger.info(
                    f'{mediainfo.title} 通过词表指定TMDBID匹配到资源：{torrent.site_name} - {torrent.title}')
                return True
            if torrent_meta.doubanid and torrent_meta.doubanid == mediainfo.douban_id:
                logger.info(
                    f'{mediainfo.title} 通过词表指定豆瓣ID匹配到资源：{torrent.site_name} - {torrent.title}')
                return True
            if torrent_meta.bangumiid and torrent_meta.bangumiid == mediainfo.bangumi_id:
                logger.info(
                    f'{mediainfo.title} 通过词表指定 Bangumi ID 匹配到资源：{torrent.site_name} - {torrent.title}')
                return True
            if torrent_meta.anilistid and torrent_meta.anilistid == mediainfo.anilist_id:
                logger.info(
                    f'{mediainfo.title} 通过词表指定 AniList ID 匹配到资源：{torrent.site_name} - {torrent.title}')
                return True
        # 要匹配的媒体标题、原标题
        media_titles = {
                           StringUtils.clear_upper(mediainfo.title),
                           StringUtils.clear_upper(mediainfo.original_title)
                       } - {""}
        # 要匹配的媒体别名、译名
        media_names = {StringUtils.clear_upper(name) for name in mediainfo.names if name}
        # 识别的种子中英文名
        meta_names = {
                         StringUtils.clear_upper(torrent_meta.cn_name),
                         StringUtils.clear_upper(torrent_meta.en_name)
                     } - {""}
        # 比对种子识别类型
        if torrent_meta.type == MediaType.TV and mediainfo.type != MediaType.TV:
            logger.debug(f'{torrent.site_name} - {torrent.title} 种子标题类型为 {torrent_meta.type.value}，'
                         f'不匹配 {mediainfo.type.value}')
            return False
        # 比对种子在站点中的类型
        if torrent.category == MediaType.TV.value and mediainfo.type != MediaType.TV:
            logger.debug(f'{torrent.site_name} - {torrent.title} 种子在站点中归类为 {torrent.category}，'
                         f'不匹配 {mediainfo.type.value}')
            return False
        # 比对年份
        if mediainfo.year:
            if mediainfo.type == MediaType.TV:
                # 剧集年份，每季的年份可能不同，没年份时不比较年份（很多剧集种子不带年份）
                if torrent_meta.year and torrent_meta.year not in [year for year in
                                                                   mediainfo.season_years.values()]:
                    logger.debug(f'{torrent.site_name} - {torrent.title} 年份不匹配 {mediainfo.season_years}')
                    return False
            else:
                # 电影年份，上下浮动1年，没年份时不通过
                if not torrent_meta.year or torrent_meta.year not in [str(int(mediainfo.year) - 1),
                                                                      mediainfo.year,
                                                                      str(int(mediainfo.year) + 1)]:
                    logger.debug(f'{torrent.site_name} - {torrent.title} 年份不匹配 {mediainfo.year}')
                    return False
        # 比对标题和原语种标题
        if meta_names.intersection(media_titles):
            logger.info(f'{mediainfo.title} 通过标题匹配到资源：{torrent.site_name} - {torrent.title}')
            return True
        # 比对别名和译名
        if media_names:
            if meta_names.intersection(media_names):
                logger.info(f'{mediainfo.title} 通过别名或译名匹配到资源：{torrent.site_name} - {torrent.title}')
                return True
        # 标题拆分
        if torrent_meta.org_string:
            # 只拆分出标题中的非英文单词进行匹配，英文单词容易误匹配（带空格的多个单词组合除外）
            titles = [StringUtils.clear_upper(t) for t in re.split(
                r'[\s/【】.\[\]\-]+',
                torrent_meta.org_string
            ) if not StringUtils.is_english_word(t)]
            # 在标题中判断是否存在标题、原语种标题
            if media_titles.intersection(titles):
                logger.info(f'{mediainfo.title} 通过标题匹配到资源：{torrent.site_name} - {torrent.title}')
                return True
        # 在副标题中（非英文单词）判断是否存在标题、原语种标题、别名、译名
        if torrent.description:
            subtitles = {StringUtils.clear_upper(t) for t in re.split(
                r'[\s/【】|]+',
                torrent.description) if not StringUtils.is_english_word(t)}
            if media_titles.intersection(subtitles) or media_names.intersection(subtitles):
                logger.info(f'{mediainfo.title} 通过副标题匹配到资源：{torrent.site_name} - {torrent.title}，'
                            f'副标题：{torrent.description}')
                return True
        # 未匹配
        logger.debug(f'{torrent.site_name} - {torrent.title} 标题不匹配，识别名称：{meta_names}')
        return False

    @staticmethod
    def requires_identity_disambiguation(
            mediainfo: MediaInfo,
            torrent_meta: MetaBase,
    ) -> bool:
        """
        判断是否需要对仅靠别名命中的剧集再识别一次。

        目标和资源只有一侧缺年份时才消歧。两侧都有年份时沿用普通年份校验，
        两侧都缺年份时按别名兜底，避免用无日期约束的同名查询排除资源。
        """
        if mediainfo.type != MediaType.TV or bool(mediainfo.year) == bool(torrent_meta.year):
            return False
        if any((
            torrent_meta.tmdbid and torrent_meta.tmdbid == mediainfo.tmdb_id,
            torrent_meta.doubanid and torrent_meta.doubanid == mediainfo.douban_id,
            torrent_meta.bangumiid and torrent_meta.bangumiid == mediainfo.bangumi_id,
            torrent_meta.anilistid and torrent_meta.anilistid == mediainfo.anilist_id,
        )):
            return False
        media_titles = {
            StringUtils.clear_upper(value)
            for value in (mediainfo.title, mediainfo.original_title)
            if value
        } - {""}
        media_names = {
            StringUtils.clear_upper(name)
            for name in (mediainfo.names or [])
            if name
        } - {""}
        meta_names = {
            StringUtils.clear_upper(value)
            for value in (torrent_meta.cn_name, torrent_meta.en_name)
            if value
        } - {""}
        return bool(
            meta_names
            and meta_names.intersection(media_names)
            and not meta_names.intersection(media_titles)
        )

    @staticmethod
    def _matches_torrent_year(mediainfo: MediaInfo, torrent_meta: MetaBase) -> bool:
        """
        判断媒体已知日期是否能印证种子标注的年份。

        优先使用资源覆盖的季的首播年份。查不到对应季的日期时才使用整剧首播年，
        不拿其他季的年份证明这是同一条资源。
        """
        torrent_year = str(torrent_meta.year or "")[:4]
        if not torrent_year:
            return False
        season_years = mediainfo.season_years or {}
        known_years = {
            str(year)[:4]
            for season in (torrent_meta.season_list or [])
            if (year := season_years.get(season))
        }
        return torrent_year in (known_years or {str(mediainfo.year or "")[:4]})

    @staticmethod
    def match_same_work_evidence(
            target_mediainfo: MediaInfo,
            candidate_mediainfo: MediaInfo,
            torrent_meta: MetaBase,
    ) -> Tuple[bool, str]:
        """
        判断缺少年份的别名命中能否按目标作品处理。

        当目标缺少整剧首播年时，即使按名字查到不同编号，也需要候选的日期符合资源年份，
        才能把它当作另一部作品。目标有年份时，保留无年份资源原有的比较规则。
        TMDB 的电影与电视剧数字 ID 不可跨类型比较。

        :param target_mediainfo: 搜索或订阅指定的目标
        :param candidate_mediainfo: 按资源名称及日期尝试识别出的候选
        :param torrent_meta: 资源自身解析出的名称、年份和季集
        :return: 是否按目标处理，以及给用户看的依据或拒绝原因
        """
        target_identity = resolve_media_identity(media=target_mediainfo)
        candidate_identity = resolve_media_identity(media=candidate_mediainfo)
        same_type = target_mediainfo.type == candidate_mediainfo.type
        if same_type and all(target_identity) and target_identity == candidate_identity:
            return True, "识别结果就是订阅的作品"

        candidate_year = str(candidate_mediainfo.year or "")[:4]
        torrent_year = str(torrent_meta.year or "")[:4]
        if target_mediainfo.year:
            if not candidate_year:
                return True, f"按名字查到的《{candidate_mediainfo.title}》没有首播日期，不能说明是另一部作品"
            target_years = {
                str(year)[:4]
                for year in [target_mediainfo.year, *(target_mediainfo.season_years or {}).values()]
                if year
            }
            if candidate_year in target_years or (torrent_year and torrent_year in target_years):
                return True, "年份与订阅的作品一致"

        for field in ("tmdb_id", "imdb_id", "tvdb_id", "douban_id", "bangumi_id", "anilist_id"):
            if field == "tmdb_id" and not same_type:
                continue
            target_id = getattr(target_mediainfo, field, None)
            candidate_id = getattr(candidate_mediainfo, field, None)
            if target_id and candidate_id and str(target_id) == str(candidate_id):
                return True, "与订阅的作品有相同的媒体编号"

        if not target_mediainfo.year:
            if TorrentHelper._matches_torrent_year(target_mediainfo, torrent_meta):
                return True, "资源标注的年份与订阅的作品一致"
            if (
                    same_type
                    and all(target_identity)
                    and all(candidate_identity)
                    and target_identity[0] == candidate_identity[0]
                    and target_identity != candidate_identity
                    and TorrentHelper._matches_torrent_year(candidate_mediainfo, torrent_meta)
            ):
                return False, (
                    f"按名字查到的《{candidate_mediainfo.title}》与资源年份（{torrent_year}）一致，"
                    f"与订阅的《{target_mediainfo.title}》媒体编号不同"
                )
            return True, "没有找到资源年份吻合且媒体编号不同的作品"
        return False, (
            f"按名字查到的是另一部作品《{candidate_mediainfo.title}》（{candidate_year}），"
            f"和订阅的《{target_mediainfo.title}》（{target_mediainfo.year}）首播年份不同"
        )

    @staticmethod
    def filter_torrent(torrent_info: TorrentInfo,
                       filter_params: Dict[str, str],
                       rejection_details: Optional[List[dict]] = None) -> bool:
        """
        检查种子是否匹配订阅过滤规则，并可收集具体排除条件。
        """

        def reject(code: str, expected: str, actual: Optional[str] = None) -> bool:
            detail = {
                "stage": "filter_params",
                "code": code,
                "expected": expected,
                "torrent": torrent_info,
            }
            if actual is not None:
                detail["actual"] = actual
            if rejection_details is not None:
                rejection_details.append(detail)
            return False

        if not filter_params:
            return True

        # 匹配内容
        content = (f"{torrent_info.title} "
                   f"{torrent_info.description} "
                   f"{' '.join(torrent_info.labels or [])} "
                   f"{torrent_info.volume_factor}")

        # 包含
        include = filter_params.get("include")
        if include:
            if not _filter_pattern_search(include, content):
                logger.info(f"{content} 不匹配包含规则 {include}")
                return reject("param_include_missed", include)
        # 排除
        exclude = filter_params.get("exclude")
        if exclude:
            if _filter_pattern_search(exclude, content):
                logger.info(f"{content} 匹配排除规则 {exclude}")
                return reject("param_exclude_matched", exclude)
        # 质量
        quality = filter_params.get("quality")
        if quality:
            quality_pattern = resolve_runtime_filter_pattern("quality", quality) or quality
            if not _filter_pattern_search(quality_pattern, torrent_info.title):
                logger.info(f"{torrent_info.title} 不匹配质量规则 {quality_pattern}")
                return reject("param_quality_missed", quality)
        # 分辨率
        resolution = filter_params.get("resolution")
        if resolution:
            resolution_pattern = resolve_runtime_filter_pattern("resolution", resolution) or resolution
            if not _filter_pattern_search(resolution_pattern, torrent_info.title):
                logger.info(f"{torrent_info.title} 不匹配分辨率规则 {resolution_pattern}")
                return reject("param_resolution_missed", resolution)
        # 特效
        effect = filter_params.get("effect")
        if effect:
            effect_pattern = resolve_runtime_filter_pattern("effect", effect) or effect
            if not _filter_pattern_search(effect_pattern, torrent_info.title):
                logger.info(f"{torrent_info.title} 不匹配特效规则 {effect_pattern}")
                return reject("param_effect_missed", effect)

        # 大小
        size_range = filter_params.get("size")
        if size_range:
            size_rule, size_min, size_max = _parse_filter_size_range(size_range)
            if size_rule == "between":
                # 区间
                if torrent_info.size < size_min or torrent_info.size > size_max:
                    return reject("param_size_mismatch", f"{size_range} MB", StringUtils.str_filesize(torrent_info.size))
            elif size_rule == "gte":
                # 大于
                if torrent_info.size < size_min:
                    return reject("param_size_mismatch", f">= {size_range[1:].strip()} MB", StringUtils.str_filesize(torrent_info.size))
            elif size_rule == "lte":
                # 小于
                if torrent_info.size > size_max:
                    return reject("param_size_mismatch", f"<= {size_range[1:].strip()} MB", StringUtils.str_filesize(torrent_info.size))

        return True

    @staticmethod
    def match_season_episodes(torrent: TorrentInfo, meta: MetaBase, season_episodes: Dict[int, list]) -> bool:
        """
        判断种子是否匹配季集数
        :param torrent: 种子信息
        :param meta: 种子元数据
        :param season_episodes: 季集数 {season:[episodes]}
        """
        # 匹配季
        seasons = season_episodes.keys()
        seasons_set = set(seasons)
        # 种子季
        torrent_seasons = meta.season_list
        if not torrent_seasons:
            # 按第一季处理
            torrent_seasons = [1]
        # 种子集
        torrent_episodes = meta.episode_list
        if not set(torrent_seasons).issubset(seasons_set):
            # 种子季不在过滤季中
            logger.debug(
                f"种子 {torrent.site_name} - {torrent.title} 包含季 {torrent_seasons} 不是需要的季 {list(seasons)}")
            return False
        if not torrent_episodes:
            # 整季按匹配处理
            return True
        if len(torrent_seasons) == 1:
            need_episodes = season_episodes.get(torrent_seasons[0])
            if need_episodes \
                    and not set(torrent_episodes).intersection(need_episodes):
                # 单季集没有交集的不要
                logger.debug(f"种子 {torrent.site_name} - {torrent.title} "
                             f"集 {torrent_episodes} 没有需要的集：{need_episodes}")
                return False
        return True


# 与前端 constants.ts 下拉选项一一对应的短标签展开映射，键统一使用小写去空白形式。
_UI_FILTER_PATTERN_ALIASES: Dict[str, Dict[str, str]] = {
    "quality": {
        "蓝光原盘": "Blu-?Ray.+VC-?1|Blu-?Ray.+AVC|UHD.+blu-?ray.+HEVC|MiniBD",
        "藍光原盤": "Blu-?Ray.+VC-?1|Blu-?Ray.+AVC|UHD.+blu-?ray.+HEVC|MiniBD",
        "blu-ray original": "Blu-?Ray.+VC-?1|Blu-?Ray.+AVC|UHD.+blu-?ray.+HEVC|MiniBD",
        "bluray original": "Blu-?Ray.+VC-?1|Blu-?Ray.+AVC|UHD.+blu-?ray.+HEVC|MiniBD",
        "remux": "Remux",
        "bluray": "Blu-?Ray",
        "blu-ray": "Blu-?Ray",
        "uhd": "UHD|UltraHD",
        "web-dl": "WEB-?DL|WEB-?RIP",
        "webdl": "WEB-?DL|WEB-?RIP",
        "hdtv": "HDTV",
        "h265": "[Hx].?265|HEVC",
        "h.265": "[Hx].?265|HEVC",
        "hevc": "[Hx].?265|HEVC",
        "h264": "[Hx].?264|AVC",
        "h.264": "[Hx].?264|AVC",
        "avc": "[Hx].?264|AVC",
    },
    "resolution": {
        "4k": "4K|2160p|x2160",
        "1080p": "1080[pi]|x1080",
        "720p": "720[pi]|x720",
    },
    "effect": {
        "杜比视界": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
        "杜比視界": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
        "dolby vision": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
        "dovi": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
        "dv": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
        "杜比全景声": r"Dolby[\s.]*\+?Atmos|Atmos",
        "杜比全景聲": r"Dolby[\s.]*\+?Atmos|Atmos",
        "dolby atmos": r"Dolby[\s.]*\+?Atmos|Atmos",
        "atmos": r"Dolby[\s.]*\+?Atmos|Atmos",
        "hdr": r"[\s.]+HDR[\s.]+|HDR10|HDR10\+",
        "sdr": r"[\s.]+SDR[\s.]+",
    },
}

# 运行期标题匹配兼容行首/行尾/连字符等非字母数字边界，同时继续排除 HDRip、DVD 等误命中。
_RUNTIME_EFFECT_PATTERN_OVERRIDES: Dict[str, str] = {
    r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+": (
        r"Dolby[\s.]+Vision|DOVI|(?<![A-Za-z0-9])DV(?![A-Za-z0-9])"
    ),
    r"[\s.]+HDR[\s.]+|HDR10|HDR10\+": (
        r"(?<![A-Za-z0-9])HDR(?![A-Za-z0-9])|HDR10|HDR10\+"
    ),
    r"[\s.]+SDR[\s.]+": r"(?<![A-Za-z0-9])SDR(?![A-Za-z0-9])",
}


def normalize_filter_pattern(field: str, pattern: Optional[str]) -> Optional[str]:
    """
    将质量、分辨率、特效的界面短标签展开为与 Web 端一致的等价正则表达式。

    仅对精确匹配已知枚举短标签（忽略首尾空白与大小写）的值做展开；
    已展开表达式或用户自定义正则保持原样返回，不改变显式正则语义。

    :param field: 过滤条件字段名，支持 quality、resolution、effect
    :param pattern: 订阅、默认规则或工作流传入的匹配表达式
    :return: 规范化后的正则表达式；输入为空或非字符串时原样返回
    """
    if not isinstance(pattern, str) or not pattern:
        return pattern
    aliases = _UI_FILTER_PATTERN_ALIASES.get(field)
    if not aliases:
        return pattern
    return aliases.get(pattern.strip().casefold(), pattern)


def resolve_runtime_filter_pattern(field: str, pattern: Optional[str]) -> Optional[str]:
    """
    解析运行期种子标题匹配使用的正则表达式。

    在短标签展开的基础上，将内置特效预设中的空白/点号边界放宽为非字母数字词边界，
    使标题首尾或括号/连字符分隔的 ``HDR``、``SDR``、``DV`` 能正常命中，同时排除 ``HDRip``、``DVD``。

    :param field: 过滤条件字段名
    :param pattern: 原始或已规范化的过滤表达式
    :return: 供运行期标题搜索使用的正则表达式
    """
    normalized = normalize_filter_pattern(field, pattern)
    if field == "effect" and isinstance(normalized, str):
        return _RUNTIME_EFFECT_PATTERN_OVERRIDES.get(normalized, normalized)
    return normalized


def normalize_filter_payload(payload: Dict[str, Any]) -> Dict[str, Any]:
    """
    复制并规范化字典中的质量、分辨率、特效枚举短标签。

    未提供的字段与显式清空的 None 保持原样，不修改调用方传入的原字典。

    :param payload: 待持久化或转换的订阅字段字典
    :return: 规范化过滤表达式后的新字典
    """
    normalized = dict(payload)
    for field in ("quality", "resolution", "effect"):
        value = normalized.get(field)
        if isinstance(value, str) and value:
            normalized[field] = normalize_filter_pattern(field, value)
    return normalized

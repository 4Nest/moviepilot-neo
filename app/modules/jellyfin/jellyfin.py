import json
import posixpath
import re
from datetime import datetime
from typing import List, Union, Optional, Dict, Generator, Tuple, Any, Set
from urllib.parse import quote

from requests import Response

from app import schemas
from app.core.config import settings
from app.helper.mediaserver import read_emby_query_items
from app.log import logger
from app.schemas import MediaType
from app.utils.http import RequestUtils
from app.utils.url import UrlUtils
from app.schemas import MediaServerItem


class Jellyfin:
    """
    Jellyfin 媒体服务器客户端，负责认证、媒体库同步、元数据查询与播放交互
    """

    _host: Optional[str] = None
    _apikey: Optional[str] = None
    _playhost: Optional[str] = None
    _sync_libraries: List[str] = []
    user: Optional[Union[str, int]] = None

    def __init__(self, host: Optional[str] = None, apikey: Optional[str] = None, play_host: Optional[str] = None,
                 sync_libraries: list = None, **kwargs):
        if not host or not apikey:
            logger.error("Jellyfin服务器配置不完整！！")
            return
        self._host = host
        if self._host:
            self._host = UrlUtils.standardize_base_url(self._host)
        self._playhost = play_host
        if self._playhost:
            self._playhost = UrlUtils.standardize_base_url(self._playhost)
        self._apikey = apikey
        self.user = self.get_user(settings.SUPERUSER)
        self.serverid = self.get_server_id()
        self._sync_libraries = sync_libraries or []

    def is_inactive(self) -> bool:
        """
        判断是否需要重连
        """
        if not self._host or not self._apikey:
            return False
        return True if not self.user else False

    def reconnect(self):
        """
        重连
        """
        self.user = self.get_user()
        self.serverid = self.get_server_id()

    _SAFE_ITEM_ID_RE = re.compile(r"^[A-Za-z0-9._-]+$")

    @classmethod
    def _sanitize_item_id(cls, item_id: Any) -> Optional[str]:
        """校验单段 Jellyfin 条目 ID，阻断路径穿越与查询参数注入。"""
        if item_id is None:
            return None
        raw = str(item_id)
        if not raw or raw in (".", ".."):
            return None
        if any(ch in raw for ch in ("/", "\\", "?", "#", "%", "\r", "\n", "\x00")):
            return None
        if not cls._SAFE_ITEM_ID_RE.fullmatch(raw):
            return None
        return quote(raw, safe="")

    @staticmethod
    def _parse_optional_int(value: Any) -> Optional[int]:
        """安全解析非布尔整数，脏数据返回 None 避免抛异常丢弃整条媒体。"""
        if value is None or isinstance(value, bool):
            return None
        try:
            text = str(value).strip()
            return int(text) if text else None
        except (TypeError, ValueError):
            return None

    @staticmethod
    def _parse_last_played_date(value: Any) -> Optional[str]:
        """安全解析 Jellyfin ISO 时间（兼容整秒 Z、小数秒与时区后缀）。"""
        if not value:
            return None
        raw = str(value).strip()
        if not raw:
            return None
        try:
            normalized = raw[:-1] + "+00:00" if raw.endswith("Z") else raw
            if "." in normalized:
                head, tail = normalized.split(".", 1)
                tz_match = re.search(r"([+-]\d{2}:?\d{2})$", tail)
                frac = tail[: tz_match.start()] if tz_match else tail
                tz_part = tz_match.group(1) if tz_match else ""
                normalized = f"{head}.{frac[:6]}{tz_part}" if frac else f"{head}{tz_part}"
            return datetime.fromisoformat(normalized).strftime("%Y-%m-%d %H:%M:%S")
        except ValueError:
            core = re.split(r"[.Z+-]", raw, maxsplit=1)[0]
            try:
                return datetime.strptime(core, "%Y-%m-%dT%H:%M:%S").strftime("%Y-%m-%d %H:%M:%S")
            except ValueError:
                return None

    @staticmethod
    def _is_path_in_folders(item_path: Any, folders: List[str]) -> bool:
        """按完整路径段前缀校验媒体路径是否落在允许的媒体库目录下，防前缀碰撞。"""
        if not item_path or not folders:
            return True
        norm_item = str(item_path).replace("\\", "/").rstrip("/") or "/"
        for folder in folders:
            if not folder:
                continue
            norm_folder = str(folder).replace("\\", "/").rstrip("/") or "/"
            if norm_folder == "/":
                if norm_item.startswith("/"):
                    return True
            elif norm_item == norm_folder or norm_item.startswith(norm_folder + "/"):
                return True
        return False

    def _request(self, headers: Optional[dict] = None, **kwargs: Any) -> RequestUtils:
        """创建兼容不同 Jellyfin 版本鉴权方式的请求工具"""
        request_headers = dict(headers or {})
        if not any(str(name).lower() == "authorization" for name in request_headers):
            request_headers["Authorization"] = f'MediaBrowser Token="{self._apikey}"'
        if kwargs.get("accept_type") and "Accept" not in request_headers:
            request_headers["Accept"] = kwargs["accept_type"]
        if kwargs.get("content_type") and "Content-Type" not in request_headers:
            request_headers["Content-Type"] = kwargs["content_type"]
        return RequestUtils(headers=request_headers, **kwargs)

    def get_jellyfin_folders(self) -> List[dict]:
        """
        获取Jellyfin媒体库路径列表
        """
        if not self._host or not self._apikey:
            return []
        url = f"{self._host}Library/SelectableMediaFolders"
        params = {
            'api_key': self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                return res.json()
            else:
                logger.error(f"Library/SelectableMediaFolders 未获取到返回数据")
                return []
        except Exception as e:
            logger.error(f"连接Library/SelectableMediaFolders 出错：" + str(e))
            return []

    def get_jellyfin_virtual_folders(self) -> List[dict]:
        """
        获取Jellyfin媒体库所有路径列表（包含共享路径）
        """
        if not self._host or not self._apikey:
            return []

        url = f"{self._host}Library/VirtualFolders"
        params = {
            'api_key': self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                library_items = res.json() or []
                if not isinstance(library_items, list):
                    return []
                librarys = []
                for library_item in library_items:
                    if not isinstance(library_item, dict):
                        continue
                    library_id = library_item.get('ItemId')
                    library_name = library_item.get('Name')
                    library_options = library_item.get('LibraryOptions') or {}
                    pathInfos = library_options.get('PathInfos') or [] if isinstance(library_options, dict) else []
                    library_paths = []
                    for path in pathInfos:
                        if not isinstance(path, dict):
                            continue
                        candidate_path = path.get('NetworkPath') or path.get('Path')
                        if candidate_path:
                            library_paths.append(candidate_path)

                    if library_name and library_paths:
                        librarys.append({
                            'Id': library_id,
                            'Name': library_name,
                            'Path': library_paths
                        })
                return librarys
            else:
                logger.error(f"Library/VirtualFolders 未获取到返回数据")
                return []
        except Exception as e:
            logger.error(f"连接Library/VirtualFolders 出错：" + str(e))
            return []

    def __get_jellyfin_librarys(self, username: Optional[str] = None) -> Optional[List[dict]]:
        """
        获取Jellyfin媒体库的信息
        """
        if not self._host or not self._apikey:
            return None
        if username:
            user = self.get_user(username)
        else:
            user = self.user
        if not user:
            return None
        # 使用标准库路径拼接结合统一 URL 规整，避免 host 尾部斜杠缺失导致的寻址偏移。
        url = UrlUtils.combine_url(self._host, posixpath.join("Users", str(user), "Views"))
        if not url:
            return None
        params = {"api_key": self._apikey}
        try:
            res = self._request().get_res(url, params)
            if res:
                items = res.json().get("Items")
                return items if isinstance(items, list) else None
            else:
                logger.error(f"Users/Views 未获取到返回数据")
                return None
        except Exception as e:
            logger.error(f"连接Users/Views 出错：" + str(e))
            return None

    def get_librarys(
        self,
        username: Optional[str] = None,
        hidden: Optional[bool] = False,
    ) -> Optional[List[schemas.MediaServerLibrary]]:
        """
        获取媒体服务器所有媒体库列表
        """
        if not self._host or not self._apikey:
            return None
        source_libraries = self.__get_jellyfin_librarys(username)
        if source_libraries is None:
            return None
        libraries = []
        for library in source_libraries:
            if hidden and self._sync_libraries and "all" not in self._sync_libraries \
                    and library.get("Id") not in self._sync_libraries:
                continue
            if library.get("CollectionType") == "movies":
                library_type = MediaType.MOVIE.value
                link = f"{self._playhost or self._host}web/index.html#!" \
                       f"/movies.html?topParentId={library.get('Id')}"
            elif library.get("CollectionType") == "tvshows":
                library_type = MediaType.TV.value
                link = f"{self._playhost or self._host}web/index.html#!" \
                       f"/tv.html?topParentId={library.get('Id')}"
            elif library.get("CollectionType") is None and library.get("Type") == "CollectionFolder":
                # Jellyfin 前端对混合内容库使用 mixed 路由，没有可用的 library 路由。
                library_type = MediaType.UNKNOWN.value
                link = f"{self._playhost or self._host}web/index.html#!/mixed" \
                       f"?topParentId={library.get('Id')}&collectionType=mixed"
            else:
                library_type = MediaType.UNKNOWN.value
                link = f"{self._playhost or self._host}web/index.html#!" \
                       f"/library.html?topParentId={library.get('Id')}"
            image = self.__get_local_image_by_id(library.get("Id"))
            libraries.append(
                schemas.MediaServerLibrary(
                    server="jellyfin",
                    id=library.get("Id"),
                    name=library.get("Name"),
                    path=library.get("Path"),
                    type=library_type,
                    item_count=self.get_items_count(library.get("Id")),
                    image=image,
                    link=link,
                    server_type="jellyfin"
                ))
        return libraries

    def get_user_count(self) -> int:
        """
        获得用户数量
        """
        if not self._host or not self._apikey:
            return 0
        url = f"{self._host}Users"
        params = {
            "api_key": self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                return len(res.json())
            else:
                logger.error(f"Users 未获取到返回数据")
                return 0
        except Exception as e:
            logger.error(f"连接Users出错：" + str(e))
            return 0

    def get_user(self, user_name: Optional[str] = None) -> Optional[Union[str, int]]:
        """
        获得管理员用户
        """
        if not self._host or not self._apikey:
            return None
        url = f"{self._host}Users"
        params = {
            "api_key": self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                users = res.json()
                # 先查询是否有与当前用户名称匹配的
                if user_name:
                    for user in users:
                        if user.get("Name") == user_name:
                            return user.get("Id")
                if user_name == settings.SUPERUSER:
                    logger.warning(
                        "MoviePilot 当前配置的超级管理员用户名为 {}，请确保Jellyfin中存在同名管理员账号，否则可能无法正常使用部分功能！".format(settings.SUPERUSER)
                    )
                # 查询管理员，优先选择同时具备全库访问能力的账号，再回退到普通管理员。
                best_admin_id = None
                best_admin_name = None
                best_admin_library_count = -1
                for user in users:
                    policy = user.get("Policy") or {}
                    if not policy.get("IsAdministrator"):
                        continue
                    if policy.get("EnableAllFolders"):
                        return user.get("Id")
                    else:
                        enabled_folders = policy.get('EnabledFolders') or []
                        current_count = len(enabled_folders)
                        # 更新最佳管理员
                        if best_admin_id is None or current_count > best_admin_library_count:
                            best_admin_id = user.get("Id")
                            best_admin_name = user.get("Name")
                            best_admin_library_count = current_count
                if best_admin_id is None:
                    logger.warning("未找到可用的管理员账号，无法获取管理员用户，请检查Jellyfin用户及权限配置！")
                    return None
                logger.warning(
                    f"未找到具备全库访问权限的管理员账号，回退使用显式访问范围为 {best_admin_library_count} 个媒体库的管理员账号 {best_admin_name}！"
                )
                return best_admin_id
            else:
                logger.error(f"Users 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接Users出错：" + str(e))
        return None

    def authenticate(self, username: str, password: str) -> Optional[str]:
        """
        用户认证
        :param username: 用户名
        :param password: 密码
        :return: 认证成功返回token，否则返回None
        """
        if not self._host or not self._apikey:
            return None
        url = f"{self._host}Users/authenticatebyname"
        try:
            res = self._request(headers={
                'X-Emby-Authorization': f'MediaBrowser Client="MoviePilot", '
                                        f'Device="requests", '
                                        f'DeviceId="1", '
                                        f'Version="1.0.0", '
                                        f'Token="{self._apikey}"',
                'Content-Type': 'application/json',
                "Accept": "application/json"
            }).post_res(
                url=url,
                data=json.dumps({
                    "Username": username,
                    "Pw": password
                })
            )
            if res:
                auth_token = res.json().get("AccessToken")
                if auth_token:
                    logger.info(f"用户 {username} Jellyfin认证成功")
                    return auth_token
            else:
                logger.error(f"Users/AuthenticateByName 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接Users/AuthenticateByName出错：" + str(e))
        return None

    def get_server_id(self) -> Optional[str]:
        """
        获得服务器信息
        """
        if not self._host or not self._apikey:
            return None
        url = f"{self._host}System/Info"
        params = {
            'api_key': self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                return res.json().get("Id")
            else:
                logger.error(f"System/Info 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接System/Info出错：" + str(e))
        return None

    def get_medias_count(self) -> schemas.Statistic:
        """
        获得电影、电视剧、动漫媒体数量

        优先遍历用户媒体库视图逐库统计：全局 `Items/Counts` 按数据库原始条目
        计数，同一影片在库内有多个版本/多个文件夹拷贝时会重复累计（#5915），
        而用户级 `Users/{user}/Items` 查询会折叠版本，与 Jellyfin 页面显示一致。
        仅在用户视图不可用时回退到 `Items/Counts`。
        :return: MovieCount SeriesCount EpisodeCount
        """
        if not self._host or not self._apikey:
            return schemas.Statistic()
        stat = self.__count_medias_by_librarys()
        if stat is not None:
            return stat
        url = f"{self._host}Items/Counts"
        params = {
            'api_key': self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                result = res.json()
                return schemas.Statistic(
                    movie_count=result.get("MovieCount") or 0,
                    tv_count=result.get("SeriesCount") or 0,
                    episode_count=result.get("EpisodeCount") or 0
                )
            else:
                logger.error(f"Items/Counts 未获取到返回数据")
                return schemas.Statistic()
        except Exception as e:
            logger.error(f"连接Items/Counts出错：" + str(e))
        return schemas.Statistic()

    def __count_medias_by_librarys(self) -> Optional[schemas.Statistic]:
        """
        遍历用户媒体库视图逐库统计媒体数量

        `Users/{user}/Views` 每个媒体库仅返回一条记录（库包含多个文件夹时
        也不会重复），按 `CollectionType` 分桶后用用户级条目查询累计。
        :return: 统计结果，用户或媒体库视图不可用时返回None（由调用方回退）
        """
        if not self.user:
            return None
        librarys = self.__get_jellyfin_librarys()
        if not librarys:
            return None
        stat = schemas.Statistic()
        for library in librarys:
            library_id = library.get("Id")
            if not library_id:
                continue
            collection_type = library.get("CollectionType")
            if collection_type == "movies":
                stat.movie_count += self.get_items_count(library_id, include_item_types="Movie") or 0
            elif collection_type == "tvshows":
                stat.tv_count += self.get_items_count(library_id, include_item_types="Series") or 0
                stat.episode_count += self.get_items_count(library_id, include_item_types="Episode") or 0
        return stat

    def __get_jellyfin_series_id_by_name(self, name: str, year: str) -> Optional[str]:
        """
        根据名称查询Jellyfin中剧集的SeriesId
        """
        if not self._host or not self._apikey or not self.user:
            return None
        if not name:
            return ""
        url = f"{self._host}Users/{self.user}/Items"
        params = {
            "IncludeItemTypes": "Series",
            "Fields": "ProductionYear,ProviderIds,OriginalTitle",
            "Recursive": "true",
            "searchTerm": name,
            "Limit": 50,
            "api_key": self._apikey
        }
        try:
            for res_item in read_emby_query_items(self._request(), url, params):
                candidate_titles = [t for t in (res_item.get('Name'), res_item.get('OriginalTitle')) if t]
                if name in candidate_titles and (
                        not year or str(res_item.get('ProductionYear')) == str(year)):
                    return res_item.get('Id')
        except Exception as e:
            logger.error(f"连接Items出错：" + str(e))
            return None
        return ""

    def __find_jellyfin_series_id_by_candidates(
        self,
        name: str,
        year: Optional[str],
        tmdb_id: Optional[int],
        exclude_ids: Optional[Set[str]] = None,
    ) -> Optional[str]:
        """遍历全部同名剧集候选，按归一化 TMDB ID 与年份精准定位目标剧集 ID。"""
        if not self._host or not self._apikey or not self.user:
            return None
        if not name:
            return ""
        excluded = exclude_ids or set()
        url = f"{self._host}Users/{self.user}/Items"
        params = {
            "IncludeItemTypes": "Series",
            "Fields": "ProductionYear,ProviderIds,OriginalTitle",
            "Recursive": "true",
            "searchTerm": name,
            "Limit": 50,
            "api_key": self._apikey,
        }
        try:
            fallback_id = ""
            for res_item in read_emby_query_items(self._request(), url, params):
                candidate_id = res_item.get("Id")
                if not candidate_id or str(candidate_id) in excluded:
                    continue
                candidate_titles = [t for t in (res_item.get("Name"), res_item.get("OriginalTitle")) if t]
                if name not in candidate_titles:
                    continue
                if year and str(res_item.get("ProductionYear")) != str(year):
                    continue
                provider_ids = res_item.get("ProviderIds") or {}
                item_tmdb = self._parse_optional_int(
                    provider_ids.get("Tmdb") if isinstance(provider_ids, dict) else None
                )
                if tmdb_id:
                    if item_tmdb is not None:
                        if str(item_tmdb) == str(tmdb_id):
                            return str(candidate_id)
                        continue
                    if not fallback_id:
                        fallback_id = str(candidate_id)
                else:
                    return str(candidate_id)
            return fallback_id
        except Exception as e:
            logger.error(f"连接Items出错：{e}")
            return None

    def get_movies(self,
                   title: str,
                   year: Optional[str] = None,
                   tmdb_id: Optional[int] = None) -> Optional[List[schemas.MediaServerItem]]:
        """
        根据标题和年份，检查电影是否在Jellyfin中存在，存在则返回列表；查询失败返回 None。
        :param title: 标题
        :param year: 年份，为空则不过滤
        :param tmdb_id: TMDB ID
        :return: 匹配的电影列表，未找到返回空列表，请求失败返回 None
        """
        if not self._host or not self._apikey or not self.user:
            return None
        if not title:
            return []
        url = f"{self._host}Users/{self.user}/Items"
        params = {
            "IncludeItemTypes": "Movie",
            "Fields": "ProviderIds,OriginalTitle,ProductionYear,Path,UserDataPlayCount,UserDataLastPlayedDate,ParentId",
            "StartIndex": 0,
            "Recursive": "true",
            "searchTerm": title,
            "Limit": 50,
            "api_key": self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if not res or getattr(res, "status_code", 200) != 200:
                return None
            payload = res.json()
            if not isinstance(payload, dict):
                return None
            res_items = payload.get("Items")
            if not isinstance(res_items, list):
                return None
            ret_movies = []
            for item in res_items:
                if not isinstance(item, dict):
                    continue
                mediaserver_item = self.__format_item_info(item)
                if not mediaserver_item:
                    continue
                candidate_titles = [
                    t for t in (mediaserver_item.title, mediaserver_item.original_title) if t
                ]
                tmdb_matched = (
                    not tmdb_id
                    or (
                        mediaserver_item.tmdbid is not None
                        and str(mediaserver_item.tmdbid) == str(tmdb_id)
                    )
                )
                if (
                    tmdb_matched
                    and title in candidate_titles
                    and (not year or str(mediaserver_item.year) == str(year))
                ):
                    ret_movies.append(mediaserver_item)
            return ret_movies
        except Exception as e:
            logger.error(f"连接Items出错：" + str(e))
            return None

    def get_tv_episodes(self,
                        item_id: Optional[str] = None,
                        title: Optional[str] = None,
                        year: Optional[str] = None,
                        tmdb_id: Optional[int] = None,
                        season: Optional[int] = None) -> Tuple[Optional[str], Optional[Dict[int, list]]]:
        """
        根据标题和年份和季，返回Jellyfin中的剧集列表
        :param item_id: Jellyfin中的Id
        :param title: 标题
        :param year: 年份
        :param tmdb_id: TMDBID
        :param season: 季
        :return: 集号的列表
        """
        if not self._host or not self._apikey or not self.user:
            return None, None
        cached_item_id = item_id
        tried_ids: Set[str] = set()
        # 查TVID
        if not item_id:
            item_id = self.__get_jellyfin_series_id_by_name(title, year)
            if item_id is None:
                return None, None
            if not item_id:
                return None, {}
        # 验证tmdbid是否相同
        item_info = self.get_iteminfo(item_id)
        if not item_info and cached_item_id and title:
            # 媒体删除后重新入库会导致缓存ID失效，回退到标题搜索避免误判整部剧缺失。
            logger.warning(f"Jellyfin缓存的电视剧媒体ID {cached_item_id} 已失效，尝试按标题重新搜索：{title}")
            item_id = self.__get_jellyfin_series_id_by_name(title, year)
            if item_id is None:
                return None, None
            if not item_id:
                return None, {}
            item_info = self.get_iteminfo(item_id)
        if not item_info:
            # 无法读取条目详情时，不能确认该媒体已经从库中删除。
            return None, None
        if tmdb_id and item_info.tmdbid and str(tmdb_id) != str(item_info.tmdbid):
            if not title:
                return None, {}
            tried_ids.add(str(item_id))
            alt_id = self.__find_jellyfin_series_id_by_candidates(
                title, year, tmdb_id, exclude_ids=tried_ids
            )
            if alt_id is None:
                return None, None
            if not alt_id:
                return None, {}
            item_id = alt_id
            item_info = self.get_iteminfo(item_id)
            if not item_info:
                return None, None
            if item_info.tmdbid and str(tmdb_id) != str(item_info.tmdbid):
                return None, {}
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id:
            return None, {}
        url = f"{self._host}Shows/{safe_item_id}/Episodes"
        params = {
            "season": season,
            "userId": self.user,
            "isMissing": "false",
            "api_key": self._apikey
        }
        try:
            # 返回的季集信息
            season_episodes = {}
            for res_item in read_emby_query_items(self._request(), url, params):
                season_index = res_item.get("ParentIndexNumber")
                if season_index is None:
                    continue
                if season is not None and season != season_index:
                    continue
                episode_index = res_item.get("IndexNumber")
                if episode_index is None:
                    continue
                if not season_episodes.get(season_index):
                    season_episodes[season_index] = []
                season_episodes[season_index].append(episode_index)
            return item_id, season_episodes
        except Exception as e:
            logger.error(f"连接Shows/Id/Episodes出错：" + str(e))
            return None, None

    def get_season_episode_ids(self, item_id: str, season: int) -> Dict[int, str]:
        """
        获取指定季的集号到媒体服务器条目 ID 映射
        :param item_id: 剧集在 Jellyfin 中的 ID
        :param season: 季号
        :return: {集号: episode_item_id}
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey or not self.user:
            return {}
        try:
            url = f"{self._host}Shows/{safe_item_id}/Episodes"
            params = {
                "season": season,
                "userId": self.user,
                "isMissing": "false",
                "api_key": self._apikey
            }
            res_json = self._request().get_res(url, params)
            if not res_json:
                return {}
            episode_ids: Dict[int, str] = {}
            for res_item in res_json.json().get("Items") or []:
                episode_index = res_item.get("IndexNumber")
                episode_id = res_item.get("Id")
                if episode_index is None or not episode_id:
                    continue
                episode_ids[int(episode_index)] = str(episode_id)
            return episode_ids
        except Exception as e:
            logger.error(f"获取 Jellyfin 季集条目 ID 出错：{str(e)}")
            return {}

    def get_remote_image_by_id(self, item_id: str, image_type: str) -> Optional[str]:
        """
        根据ItemId从Jellyfin查询TMDB图片地址
        :param item_id: 在Jellyfin中的ID
        :param image_type: 图片的类弄地，poster或者backdrop等
        :return: 图片对应在TMDB中的URL
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey:
            return None
        url = f"{self._host}Items/{safe_item_id}/RemoteImages"
        params = {"api_key": self._apikey}
        try:
            res = self._request(timeout=10).get_res(url, params)
            if res:
                images = res.json().get("Images") or []
                for image in images:
                    if image.get("ProviderName") == "TheMovieDb" and image.get("Type") == image_type:
                        return image.get("Url")
                # TMDB 无匹配时回退本地图片
                logger.info(f"未找到 TMDB {image_type}，回退本地图片")
            else:
                logger.info(f"Items/RemoteImages 未获取到返回数据，采用本地图片")
        except Exception as e:
            logger.error(f"连接Items/Id/RemoteImages出错：" + str(e))
        return self.generate_image_link(item_id, image_type, True)

    def get_item_path_by_id(self, item_id: str) -> Optional[str]:
        """
        根据ItemId查询所在的Path
        :param item_id: 在Jellyfin中的ID
        :return: Path
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey:
            return None
        url = f"{self._host}Items/{safe_item_id}/PlaybackInfo"
        params = {"api_key": self._apikey}
        try:
            res = self._request(timeout=10).get_res(url, params)
            if res:
                media_sources = res.json().get("MediaSources")
                if media_sources:
                    return media_sources[0].get("Path")
            else:
                logger.error("Items/Id/PlaybackInfo 未获取到返回数据，不设置 Path")
                return None
        except Exception as e:
            logger.error("连接Items/Id/PlaybackInfo出错：" + str(e))
            return None
        return None

    def generate_image_link(self, item_id: str, image_type: str, host_type: bool) -> Optional[str]:
        """
        根据ItemId和imageType查询本地对应图片
        :param item_id: 在Jellyfin中的ID
        :param image_type: 图片类型，如Backdrop、Primary
        :param host_type: True为外网链接, False为内网链接
        :return: 图片对应在host_type的播放器中的URL
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id:
            return None
        _host = self._playhost if host_type else self._host
        if not _host:
            logger.error(
                "Jellyfin外网播放地址未能获取或为空" if host_type else "Jellyfin内网地址未能获取或为空"
            )
            return None
        # 检测是否为TV
        _parent_id = self.get_itemId_ancestors(safe_item_id, 0, "ParentBackdropItemId")
        safe_parent_id = self._sanitize_item_id(_parent_id) if _parent_id else None
        if safe_parent_id:
            safe_item_id = safe_parent_id

        url = f"{_host}Items/{safe_item_id}/Images/{quote(str(image_type), safe='')}"
        try:
            res = self._request().get_res(url)
            if res and res.status_code != 404:
                logger.info(f"影片图片链接:{res.url}")
                return res.url
            else:
                logger.error("Items/Id/Images 未获取到返回数据或无该影片{}图片".format(image_type))
                return None
        except Exception as e:
            logger.error(f"连接Items/Id/Images出错：" + str(e))
            return None

    def get_itemId_ancestors(self, item_id: str, index: int, key: str) -> Optional[Union[str, list, int, dict, bool]]:
        """
        获得itemId的父item
        :param item_id: 在Jellyfin中剧集的ID (S01E02的E02的item_id)
        :param index: 第几个json对象
        :param key: 需要得到父item中的键值对
        :return key对应类型的值
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey:
            return None
        url = f"{self._host}Items/{safe_item_id}/Ancestors"
        params = {
            "api_key": self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                ancestors = res.json()
                if isinstance(ancestors, list) and 0 <= index < len(ancestors) and isinstance(ancestors[index], dict):
                    return ancestors[index].get(key)
                return None
            else:
                logger.error(f"Items/Id/Ancestors 未获取到返回数据")
                return None
        except Exception as e:
            logger.error(f"连接Items/Id/Ancestors出错：" + str(e))
            return None

    def refresh_root_library(self) -> bool:
        """
        通知Jellyfin刷新整个媒体库
        """
        if not self._host or not self._apikey:
            return False
        url = f"{self._host}Library/Refresh"
        params = {
            "api_key": self._apikey
        }
        try:
            res = self._request().post_res(url, params=params)
            if res:
                return True
            else:
                logger.info(f"刷新媒体库失败，无法连接Jellyfin！")
        except Exception as e:
            logger.error(f"连接Library/Refresh出错：" + str(e))
            return False
        return False

    def get_webhook_message(self, body: Any) -> Optional[schemas.WebhookEventInfo]:
        """
        解析Jellyfin报文
        {
          "ServerId": "d79d3a6261614419a114595a585xxxxx",
          "ServerName": "nyanmisaka-jellyfin1",
          "ServerVersion": "10.8.10",
          "ServerUrl": "http://xxxxxxxx:8098",
          "NotificationType": "PlaybackStart",
          "Timestamp": "2023-09-10T08:35:25.3996506+00:00",
          "UtcTimestamp": "2023-09-10T08:35:25.3996527Z",
          "Name": "慕灼华逃婚离开",
          "Overview": "慕灼华假装在读书，她害怕大娘子说她不务正业。",
          "Tagline": "",
          "ItemId": "4b92551344f53b560fb55cd6700xxxxx",
          "ItemType": "Episode",
          "RunTimeTicks": 27074985984,
          "RunTime": "00:45:07",
          "Year": 2023,
          "SeriesName": "灼灼风流",
          "SeasonNumber": 1,
          "SeasonNumber00": "01",
          "SeasonNumber000": "001",
          "EpisodeNumber": 1,
          "EpisodeNumber00": "01",
          "EpisodeNumber000": "001",
          "Provider_tmdb": "229210",
          "Video_0_Title": "4K HEVC SDR",
          "Video_0_Type": "Video",
          "Video_0_Codec": "hevc",
          "Video_0_Profile": "Main",
          "Video_0_Level": 150,
          "Video_0_Height": 2160,
          "Video_0_Width": 3840,
          "Video_0_AspectRatio": "16:9",
          "Video_0_Interlaced": false,
          "Video_0_FrameRate": 25,
          "Video_0_VideoRange": "SDR",
          "Video_0_ColorSpace": "bt709",
          "Video_0_ColorTransfer": "bt709",
          "Video_0_ColorPrimaries": "bt709",
          "Video_0_PixelFormat": "yuv420p",
          "Video_0_RefFrames": 1,
          "Audio_0_Title": "AAC - Stereo - Default",
          "Audio_0_Type": "Audio",
          "Audio_0_Language": "und",
          "Audio_0_Codec": "aac",
          "Audio_0_Channels": 2,
          "Audio_0_Bitrate": 125360,
          "Audio_0_SampleRate": 48000,
          "Audio_0_Default": true,
          "PlaybackPositionTicks": 1000000,
          "PlaybackPosition": "00:00:00",
          "MediaSourceId": "4b92551344f53b560fb55cd6700ebc86",
          "IsPaused": false,
          "IsAutomated": false,
          "DeviceId": "TW96aWxsxxxxxjA",
          "DeviceName": "Edge Chromium",
          "ClientName": "Jellyfin Web",
          "NotificationUsername": "Jeaven",
          "UserId": "9783d2432b0d40a8a716b6aa46xxxxx"
        }
        """
        if not body:
            return None
        try:
            message = json.loads(body) if isinstance(body, (str, bytes, bytearray)) else body
        except Exception as e:
            logger.debug(f"解析Jellyfin Webhook报文出错：" + str(e))
            return None
        if not isinstance(message, dict) or not message:
            return None
        logger.debug(f"接收到jellyfin webhook：{message}")
        eventType = message.get('NotificationType')
        if not eventType or not isinstance(eventType, str):
            return None
        eventItem = schemas.WebhookEventInfo(
            event=eventType,
            channel="jellyfin"
        )
        raw_item_id = message.get('ItemId')
        eventItem.item_id = str(raw_item_id) if raw_item_id is not None else None
        raw_tmdb = message.get('Provider_tmdb')
        eventItem.tmdb_id = str(raw_tmdb) if raw_tmdb is not None else None
        eventItem.overview = message.get('Overview')
        eventItem.item_favorite = message.get('Favorite')
        eventItem.save_reason = message.get('SaveReason')
        eventItem.device_name = message.get('DeviceName')
        eventItem.user_name = message.get('NotificationUsername')
        eventItem.client = message.get('ClientName')
        eventItem.media_type = message.get('ItemType')
        if message.get("ItemType") == "Episode" \
                or message.get("ItemType") == "Series" \
                or message.get("ItemType") == "Season":
            # 剧集
            eventItem.item_type = "TV"
            raw_season = message.get('SeasonNumber')
            raw_episode = message.get('EpisodeNumber')
            eventItem.season_id = str(raw_season) if raw_season is not None else None
            eventItem.episode_id = str(raw_episode) if raw_episode is not None else None
            eventItem.item_name = "%s %s%s %s" % (
                message.get('SeriesName'),
                "S" + str(raw_season),
                "E" + str(raw_episode),
                message.get('Name'))
        elif message.get("ItemType") == 'Audio':
            # 音乐
            eventItem.item_type = "AUD"
            eventItem.item_name = message.get('Album')
            eventItem.overview = message.get('Name')
        else:
            # 电影
            eventItem.item_type = "MOV"
            eventItem.item_name = "%s %s" % (
                message.get('Name'), "(" + str(message.get('Year')) + ")")

        playback_position_ticks = message.get('PlaybackPositionTicks')
        runtime_ticks = message.get('RunTimeTicks')
        if (
            isinstance(playback_position_ticks, (int, float))
            and not isinstance(playback_position_ticks, bool)
            and isinstance(runtime_ticks, (int, float))
            and not isinstance(runtime_ticks, bool)
            and runtime_ticks > 0
        ):
            eventItem.percentage = playback_position_ticks / runtime_ticks * 100

        # 获取消息图片
        if eventItem.item_id:
            # 根据返回的item_id去调用媒体服务器获取
            eventItem.image_url = self.get_remote_image_by_id(
                item_id=eventItem.item_id,
                image_type="Backdrop"
            )
            # jellyfin 的 webhook 不含 item_path，需要单独获取
            eventItem.item_path = self.get_item_path_by_id(eventItem.item_id)

        eventItem.json_object = message

        return eventItem

    @classmethod
    def __format_item_info(cls, item) -> Optional[schemas.MediaServerItem]:
        """
        格式化item
        """
        if not isinstance(item, dict):
            return None
        try:
            user_data = item.get("UserData")
            if not isinstance(user_data, dict) or not user_data:
                user_state = None
            else:
                playback_ticks = user_data.get("PlaybackPositionTicks")
                resume = bool(
                    isinstance(playback_ticks, (int, float))
                    and not isinstance(playback_ticks, bool)
                    and playback_ticks > 0
                )
                user_state = schemas.MediaServerItemUserState(
                    played=user_data.get("Played"),
                    resume=resume,
                    last_played_date=cls._parse_last_played_date(user_data.get("LastPlayedDate")),
                    play_count=user_data.get("PlayCount"),
                    percentage=user_data.get("PlayedPercentage"),
                )
            provider_ids = item.get("ProviderIds") if isinstance(item.get("ProviderIds"), dict) else {}
            return schemas.MediaServerItem(
                server="jellyfin",
                library=item.get("ParentId"),
                item_id=item.get("Id"),
                item_type=item.get("Type"),
                title=item.get("Name"),
                original_title=item.get("OriginalTitle"),
                year=item.get("ProductionYear"),
                tmdbid=cls._parse_optional_int(provider_ids.get("Tmdb")),
                imdbid=provider_ids.get("Imdb"),
                tvdbid=provider_ids.get("Tvdb"),
                path=item.get("Path"),
                user_state=user_state
            )
        except Exception as e:
            logger.error(e)
        return None

    def get_iteminfo(self, itemid: str) -> Optional[schemas.MediaServerItem]:
        """
        获取单个项目详情
        """
        safe_item_id = self._sanitize_item_id(itemid)
        if not safe_item_id:
            return None
        if not self._host or not self._apikey:
            return None
        url = f"{self._host}Users/{self.user}/Items/{safe_item_id}"
        params = {
            "api_key": self._apikey
        }
        try:
            res = self._request().get_res(url, params)
            if res and res.status_code == 200:
                return self.__format_item_info(res.json())
        except Exception as e:
            logger.error(f"连接Users/{self.user}/Items/{itemid}：" + str(e))
        return None

    def get_items_count(self, parent: Union[str, int],
                        include_item_types: str = "Movie,Series") -> Optional[int]:
        """
        获取指定媒体库可同步的媒体条目总数

        :param parent: 媒体库ID
        :param include_item_types: 统计的条目类型，默认电影和剧集
        :return: 媒体条目总数，查询失败时返回None
        """
        if not parent or not self._host or not self._apikey or not self.user:
            return None
        url = f"{self._host}Users/{self.user}/Items"
        params = {
            "ParentId": parent,
            "Recursive": "true",
            "IncludeItemTypes": include_item_types,
            "Limit": 0,
            "api_key": self._apikey,
        }
        try:
            res = self._request().get_res(url, params)
            if not res or res.status_code != 200:
                return None
            total_count = res.json().get("TotalRecordCount")
            return int(total_count) if total_count is not None else None
        except Exception as e:
            logger.error(f"查询媒体库 {parent} 的媒体总数出错：{str(e)}")
            return None

    _ITEMS_PAGE_SIZE = 200

    @classmethod
    def _iter_paged_items(
        cls,
        request: RequestUtils,
        url: str,
        params: dict,
        *,
        start_index: Optional[int] = 0,
        limit: Optional[int] = -1,
    ) -> Generator[dict, None, None]:
        """
        按固定页大小循环分页拉取 Jellyfin 媒体条目，避免全量同步时单次大 JSON 响应撑爆内存。
        """
        unlimited = limit is None or limit == -1
        page_size = cls._ITEMS_PAGE_SIZE if unlimited else limit
        offset = 0 if unlimited else (start_index or 0)
        while True:
            page_params = {**params, "StartIndex": offset, "Limit": page_size}
            res = request.get_res(url, page_params)
            if not res or res.status_code != 200:
                status_code = res.status_code if res is not None else "无响应"
                if res is not None and callable(getattr(res, "close", None)):
                    res.close()
                raise ConnectionError(
                    f"分页读取 Jellyfin 媒体库 {params.get('ParentId')} 失败，状态码：{status_code}"
                )
            try:
                payload = res.json()
            finally:
                if callable(getattr(res, "close", None)):
                    res.close()
            if not isinstance(payload, dict):
                raise ValueError(
                    f"分页读取 Jellyfin 媒体库 {params.get('ParentId')} 响应格式无效"
                )
            items = payload.get("Items") or []
            total = payload.get("TotalRecordCount")
            total_count = int(total) if total is not None else None
            count = len(items)
            yield from items
            del items
            offset += count
            if not unlimited or not count:
                return
            if total_count is not None:
                if offset >= total_count:
                    return
            elif count < cls._ITEMS_PAGE_SIZE:
                return

    def get_items(self, parent: Union[str, int], start_index: Optional[int] = 0, limit: Optional[int] = -1) \
            -> Generator[MediaServerItem | None | Any, Any, None]:
        """
        获取媒体服务器项目列表；当 limit 为 None 或 -1 时内部按 200 条/页循环拉取全部数据。

        分页读取或响应解析失败时向上抛出异常，避免上游同步误判为媒体库已清空而删除本地缓存。

        :param parent: 媒体库 ID
        :param start_index: 显式分页时的起始索引，全量拉取时从 0 开始
        :param limit: 单页条数；为 None 或 -1 时内部分页拉取全库
        :return: 逐步返回媒体服务器项目的生成器
        :raises ValueError: 媒体库 ID 为空或响应结构无效
        :raises ConnectionError: 服务器未连接或分页请求失败
        """
        if not parent:
            raise ValueError("Jellyfin 媒体库 ID 不能为空")
        if not self._host or not self._apikey:
            raise ConnectionError("Jellyfin 服务器未连接")
        url = f"{self._host}Users/{self.user}/Items"
        params = {
            "ParentId": parent,
            "api_key": self._apikey,
            "Fields": "ProviderIds,OriginalTitle,ProductionYear,Path,UserDataPlayCount,UserDataLastPlayedDate,ParentId",
        }
        try:
            for item in self._iter_paged_items(
                self._request(),
                url,
                params,
                start_index=start_index,
                limit=limit,
            ):
                if not item:
                    continue
                item_type = item.get("Type") or ""
                if "Folder" in item_type or item_type == "BoxSet":
                    yield from self.get_items(item.get("Id"))
                elif item_type in ["Movie", "Series"]:
                    yield self.__format_item_info(item)
        except Exception as e:
            logger.error(f"连接Users/Items出错：{e}")
            raise

    def get_data(self, url: str) -> Optional[Response]:
        """
        自定义URL从媒体服务器获取数据，其中[HOST]、[APIKEY]、[USER]会被替换成实际的值
        :param url: 请求地址
        """
        if not self._host or not self._apikey:
            return None
        url = url.replace("[HOST]", self._host or '') \
            .replace("[APIKEY]", self._apikey or '') \
            .replace("[USER]", self.user or '')
        try:
            return self._request(accept_type="application/json").get_res(url=url)
        except Exception as e:
            logger.error(f"连接Jellyfin出错：" + str(e))
            return None

    def post_data(self, url: str, data: Optional[str] = None, headers: dict = None) -> Optional[Response]:
        """
        自定义URL从媒体服务器获取数据，其中[HOST]、[APIKEY]、[USER]会被替换成实际的值
        :param url: 请求地址
        :param data: 请求数据
        :param headers: 请求头
        """
        if not self._host or not self._apikey:
            return None
        url = url.replace("[HOST]", self._host or '') \
            .replace("[APIKEY]", self._apikey or '') \
            .replace("[USER]", self.user or '')
        try:
            return self._request(
                headers=headers
            ).post_res(url=url, data=data)
        except Exception as e:
            logger.error(f"连接Jellyfin出错：" + str(e))
            return None

    def get_play_url(self, item_id: str) -> str:
        """
        拼装媒体播放链接
        :param item_id: 媒体的的ID
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id:
            return ""
        server_query = f"&serverId={quote(str(self.serverid), safe='')}" if self.serverid else ""
        return f"{self._playhost or self._host}web/index.html#!" \
               f"/details?id={safe_item_id}{server_query}"

    def __get_local_image_by_id(self, item_id: str) -> str:
        """
        根据ItemId从媒体服务器查询本地图片地址（不携带静态管理员 API Key）。
        :param: item_id: 在Jellyfin中的ID
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not self._host or not self._apikey or not safe_item_id:
            return ""
        return "%sItems/%s/Images/Primary" % (self._host, safe_item_id)

    def get_backdrop_url(self, item_id: str, image_tag: str, remote: Optional[bool] = False) -> str:
        """
        获取Backdrop图片地址（不携带静态管理员 API Key）。
        :param: item_id: 在Jellyfin中的ID
        :param: image_tag: 图片的tag
        :param: remote 是否远程使用，TG微信等客户端调用应为True
        """
        if not self._host or not self._apikey:
            return ""
        safe_item_id = self._sanitize_item_id(item_id)
        if not image_tag or not safe_item_id:
            return ""
        if remote:
            host_url = self._playhost or self._host
        else:
            host_url = self._host
        return f"{host_url}Items/{safe_item_id}/" \
               f"Images/Backdrop?tag={quote(str(image_tag), safe='')}"

    def get_resume(self, num: Optional[int] = 12, username: Optional[str] = None) -> Optional[List[schemas.MediaServerPlayItem]]:
        """
        获得继续观看
        """
        if not self._host or not self._apikey:
            return None
        if username:
            user = self.get_user(username)
        else:
            user = self.user
        if not user:
            return None

        url = f"{self._host}Users/{user}/Items/Resume"
        params = {
            "Limit": 100,
            "MediaTypes": "Video",
            "Fields": "ProductionYear,Path",
            "api_key": self._apikey,
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                result = res.json().get("Items") or []
                ret_resume = []
                # 用户媒体库文件夹列表（排除黑名单）
                library_folders = self.get_user_library_folders()
                if num is not None and num <= 0:
                    return []
                for item in result:
                    if num is not None and len(ret_resume) == num:
                        break
                    if item.get("Type") not in ["Movie", "Episode"]:
                        continue
                    item_path = item.get("Path")
                    if item_path and library_folders and not self._is_path_in_folders(
                        item_path, library_folders
                    ):
                        continue
                    item_type = MediaType.MOVIE.value if item.get("Type") == "Movie" else MediaType.TV.value
                    link = self.get_play_url(item.get("Id"))
                    if item.get("BackdropImageTags"):
                        image = self.get_backdrop_url(item_id=item.get("Id"),
                                                      image_tag=item.get("BackdropImageTags")[0])
                    else:
                        image = self.__get_local_image_by_id(item.get("Id"))
                    # 小部分剧集无[xxx-S01E01-thumb.jpg]图片
                    image_res = self._request().get_res(image)
                    if not image_res or image_res.status_code == 404:
                        image = self.generate_image_link(item.get("Id"), "Backdrop", False)
                    if item_type == MediaType.MOVIE.value:
                        title = item.get("Name")
                        subtitle = str(item.get("ProductionYear")) if item.get("ProductionYear") else None
                    else:
                        title = f'{item.get("SeriesName")}'
                        subtitle = f'S{item.get("ParentIndexNumber")}:{item.get("IndexNumber")} - {item.get("Name")}'
                    ret_resume.append(schemas.MediaServerPlayItem(
                        id=item.get("Id"),
                        title=title,
                        subtitle=subtitle,
                        type=item_type,
                        image=image,
                        link=link,
                        percent=item.get("UserData", {}).get("PlayedPercentage"),
                        server_type='jellyfin',
                    ))
                return ret_resume
            else:
                logger.error(f"Users/Items/Resume 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接Users/Items/Resume出错：" + str(e))
        return None

    def get_latest(self, num=20, username: Optional[str] = None) -> Optional[List[schemas.MediaServerPlayItem]]:
        """
        获得最近更新
        """
        if not self._host or not self._apikey:
            return None
        if username:
            user = self.get_user(username)
        else:
            user = self.user
        if not user:
            return None
        # Items/Latest 会让剧集季/集挤占电影，改为按入库时间查询电影与剧集顶层条目
        url = f"{self._host}Users/{user}/Items"
        params = {
            "Recursive": "true",
            "IncludeItemTypes": "Movie,Series",
            "SortBy": "DateCreated",
            "SortOrder": "Descending",
            "Limit": max(200, (num or 20) * 10),
            "Fields": "ProductionYear,Path,BackdropImageTags",
            "api_key": self._apikey,
        }
        try:
            res = self._request().get_res(url, params)
            if res:
                result = (res.json() or {}).get("Items") or []
                ret_latest = []
                # 用户媒体库文件夹列表（排除黑名单）
                library_folders = self.get_user_library_folders()
                if num is not None and num <= 0:
                    return []
                for item in result:
                    if num is not None and len(ret_latest) == num:
                        break
                    if item.get("Type") not in ["Movie", "Series"]:
                        continue
                    item_path = item.get("Path")
                    if item_path and library_folders and not self._is_path_in_folders(
                        item_path, library_folders
                    ):
                        continue
                    item_type = MediaType.MOVIE.value if item.get("Type") == "Movie" else MediaType.TV.value
                    link = self.get_play_url(item.get("Id"))
                    image = self.__get_local_image_by_id(item_id=item.get("Id"))
                    ret_latest.append(schemas.MediaServerPlayItem(
                        id=item.get("Id"),
                        title=item.get("Name"),
                        subtitle=str(item.get("ProductionYear")) if item.get("ProductionYear") else None,
                        type=item_type,
                        image=image,
                        link=link,
                        BackdropImageTags=item.get("BackdropImageTags"),
                        server_type='jellyfin'
                    ))
                return ret_latest
            else:
                logger.error("Users/Items 未获取到最新入库数据")
        except Exception as e:
            logger.error("连接Users/Items出错：" + str(e))
        return None

    def get_user_library_folders(self):
        """
        获取Jellyfin媒体库文件夹列表（排除黑名单）
        """
        if not self._host or not self._apikey:
            return []
        library_folders = []
        for library in self.get_jellyfin_virtual_folders() or []:
            if (
                self._sync_libraries
                and "all" not in self._sync_libraries
                and str(library.get("Id")) not in {str(x) for x in self._sync_libraries}
            ):
                continue
            library_folders += [folder for folder in (library.get("Path") or []) if folder]
        return library_folders

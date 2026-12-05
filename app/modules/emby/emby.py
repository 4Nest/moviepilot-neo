import json
import re
import traceback
from datetime import datetime
from pathlib import Path
from typing import List, Optional, Union, Dict, Generator, Tuple, Any, Set
from urllib.parse import quote

from requests import Response

from app import schemas
from app.core.config import settings
from app.helper.mediaserver import read_emby_query_items
from app.log import logger
from app.schemas import MediaServerItem
from app.schemas.types import MediaType
from app.utils.http import RequestUtils
from app.utils.url import UrlUtils


class Emby:
    """
    Emby 媒体服务器客户端，负责认证、媒体库同步、元数据查询与播放交互
    """

    _host: Optional[str] = None
    _playhost: Optional[str] = None
    _apikey: Optional[str] = None
    _sync_libraries: List[str] = []
    user: Optional[Union[str, int]] = None
    _username: Optional[str] = None

    def __init__(self, host: Optional[str] = None, apikey: Optional[str] = None, play_host: Optional[str] = None,
                 username: Optional[str] = None, sync_libraries: list = None, **kwargs):
        if not host or not apikey:
            logger.error("Emby服务器配置不完整！")
            return
        self._host = host
        if self._host:
            self._host = UrlUtils.standardize_base_url(self._host)
        self._playhost = play_host
        if self._playhost:
            self._playhost = UrlUtils.standardize_base_url(self._playhost)
        self._apikey = apikey
        self._username = username
        self.user = self.get_user(username or settings.SUPERUSER)
        self.folders = self.get_emby_folders()
        self.serverid = self.get_server_id()
        self._sync_libraries = sync_libraries or []

    def is_inactive(self) -> bool:
        """
        判断是否需要重连
        """
        if not self._host or not self._apikey:
            return False
        return True if not self.user else False

    _SAFE_ITEM_ID_RE = re.compile(r"^[A-Za-z0-9._-]+$")

    @classmethod
    def _sanitize_item_id(cls, item_id: Any) -> Optional[str]:
        """校验单段 Emby 条目 ID，阻断路径穿越与查询参数注入。"""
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
        """安全解析 Emby ISO 时间（兼容整秒 Z、小数秒与时区后缀）。"""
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

    def reconnect(self):
        """
        重连并刷新用户、媒体库目录与服务器标识。
        """
        self.user = self.get_user(self._username or settings.SUPERUSER)
        self.folders = self.get_emby_folders()
        self.serverid = self.get_server_id()

    def get_emby_folders(self) -> List[dict]:
        """
        获取Emby媒体库路径列表
        """
        if not self._host or not self._apikey:
            return []
        url = f"{self._host}emby/Library/SelectableMediaFolders"
        params = {
            'api_key': self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if res:
                return res.json()
            else:
                logger.error(f"Library/SelectableMediaFolders 未获取到返回数据")
                return []
        except Exception as e:
            logger.error(f"连接Library/SelectableMediaFolders 出错：" + str(e))
            return []

    def get_emby_virtual_folders(self) -> List[dict]:
        """
        获取Emby媒体库所有路径列表（包含共享路径）
        """
        if not self._host or not self._apikey:
            return []
        url = f"{self._host}emby/Library/VirtualFolders/Query"
        params = {
            'api_key': self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if res:
                library_items = (res.json() or {}).get("Items") or []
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
                logger.error(f"Library/VirtualFolders/Query 未获取到返回数据")
                return []
        except Exception as e:
            logger.error(f"连接Library/VirtualFolders/Query 出错：" + str(e))
            return []

    def __get_emby_librarys(self, username: Optional[str] = None) -> Optional[List[dict]]:
        """
        获取Emby媒体库列表
        """
        if not self._host or not self._apikey:
            return None
        if username:
            user = self.get_user(username)
        else:
            user = self.user
        if not user:
            return None
        url = f"{self._host}emby/Users/{user}/Views"
        params = {"api_key": self._apikey}
        try:
            res = RequestUtils().get_res(url, params)
            if res:
                items = res.json().get("Items")
                return items if isinstance(items, list) else None
            else:
                logger.error(f"User/Views 未获取到返回数据")
                return None
        except Exception as e:
            logger.error(f"连接User/Views 出错：" + str(e))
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
        source_libraries = self.__get_emby_librarys(username)
        if source_libraries is None:
            return None
        libraries = []
        for library in source_libraries:
            if hidden and self._sync_libraries and "all" not in self._sync_libraries \
                    and library.get("Id") not in self._sync_libraries:
                continue
            if library.get("CollectionType") == "movies":
                library_type = MediaType.MOVIE.value
            elif library.get("CollectionType") == "tvshows":
                library_type = MediaType.TV.value
            else:
                library_type = MediaType.UNKNOWN.value
            image = self.__get_local_image_by_id(library.get("Id"))
            server_id = library.get("ServerId") or self.serverid
            server_query = f"serverId={server_id}&" if server_id else ""
            libraries.append(
                schemas.MediaServerLibrary(
                    server="emby",
                    id=library.get("Id"),
                    item_id=library.get("Id"),
                    server_id=server_id,
                    name=library.get("Name"),
                    path=library.get("Path"),
                    type=library_type,
                    item_count=self.get_items_count(library.get("Id")),
                    image=image,
                    link=f'{self._playhost or self._host}web/index.html'
                         f'#!/videos?{server_query}parentId={library.get("Id")}',
                    server_type="emby"
                )
            )
        return libraries

    def get_user(self, user_name: Optional[str] = None) -> Optional[Union[str, int]]:
        """
        获取用于查询用户范围数据的用户ID

        优先匹配指定用户名，其次匹配媒体服务器配置用户名，最后回退管理员。

        :param user_name: 优先匹配的用户名
        :return: 匹配到的用户ID，未找到可用用户时返回None
        """
        if not self._host or not self._apikey:
            return None
        url = f"{self._host}Users"
        params = {
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if res:
                users = res.json()
                candidate_usernames = []
                for candidate_username in (user_name, self._username):
                    if candidate_username and candidate_username not in candidate_usernames:
                        candidate_usernames.append(candidate_username)
                for candidate_username in candidate_usernames:
                    for emby_user in users:
                        if emby_user.get("Name") == candidate_username:
                            return emby_user.get("Id")
                # 查询管理员
                for emby_user in users:
                    if emby_user.get("Policy", {}).get("IsAdministrator"):
                        return emby_user.get("Id")
            else:
                logger.error(f"Users 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接Users出错：" + str(e))
        return None

    def get_users(self, detailed: bool = False) -> List[dict]:
        """
        获取Emby用户列表

        :param detailed: 是否返回完整策略与权限扩展字段
        :return: 归一化用户字典列表
        """
        if not self._host or not self._apikey:
            return []
        url = f"{self._host}Users"
        params = {
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if not res:
                logger.error("Users 未获取到返回数据")
                return []
            users = res.json()
            if not isinstance(users, list):
                return []
            result: List[dict] = []
            for emby_user in users:
                if not isinstance(emby_user, dict):
                    continue
                name = (emby_user.get("Name") or "").strip()
                if not name:
                    continue
                policy = emby_user.get("Policy") or {}
                item = {
                    "id": str(emby_user.get("Id") or ""),
                    "name": name,
                    "is_admin": bool(policy.get("IsAdministrator")),
                    "is_disabled": bool(policy.get("IsDisabled")),
                    "last_login_date": emby_user.get("LastLoginDate"),
                    "last_activity_date": emby_user.get("LastActivityDate"),
                }
                if detailed:
                    item.update({
                        "has_password": bool(emby_user.get("HasPassword")),
                        "is_hidden": bool(policy.get("IsHidden", True)),
                        "enable_all_folders": bool(policy.get("EnableAllFolders", True)),
                        "enabled_folders": [
                            str(fid)
                            for fid in (policy.get("EnabledFolders") or [])
                            if fid is not None
                        ],
                        "enable_remote_access": bool(policy.get("EnableRemoteAccess", True)),
                        "enable_downloading": bool(policy.get("EnableContentDownloading", True)),
                        "enable_video_transcoding": bool(
                            policy.get("EnableVideoPlaybackTranscoding", True)
                        ),
                        "enable_audio_transcoding": bool(
                            policy.get("EnableAudioPlaybackTranscoding", True)
                        ),
                        "simultaneous_stream_limit": int(
                            policy.get("SimultaneousStreamLimit") or 0
                        ),
                    })
                result.append(item)
            return result
        except Exception as e:
            logger.error(f"连接Users出错：{str(e)}")
            return []

    def get_user_detail(self, user_id: str) -> Optional[dict]:
        """
        获取指定Emby用户的完整详情（含Policy与Configuration）

        :param user_id: Emby用户ID
        :return: Emby原始用户对象字典
        """
        if not self._host or not self._apikey or not user_id:
            return None
        url = f"{self._host}Users/{user_id}"
        params = {"api_key": self._apikey}
        try:
            res = RequestUtils().get_res(url, params)
            if res and 200 <= res.status_code < 300:
                data = res.json()
                return data if isinstance(data, dict) else None
        except Exception as e:
            logger.error(f"获取Emby用户详情出错 ({user_id})：{str(e)}")
        return None

    def set_user_password(self, user_id: str, new_password: str = "") -> Tuple[bool, str]:
        """
        重置或设置指定Emby用户的密码

        :param user_id: Emby用户ID
        :param new_password: 新密码（传空字符串表示清空密码）
        :return: (是否成功, 提示信息)
        """
        if not self._host or not self._apikey or not user_id:
            return False, "Emby服务器或用户ID无效"
        url = f"{self._host}Users/{user_id}/Password"
        params = {"api_key": self._apikey}
        req = RequestUtils(content_type="application/json")
        try:
            # 先重置旧密码，避免因已有旧密码导致管理员无法直接覆盖新密码
            reset_res = req.post_res(
                url=url,
                params=params,
                data=json.dumps({"ResetPassword": True}),
            )
            if reset_res is None or reset_res.status_code >= 400:
                logger.warning(f"Emby重置用户密码返回异常 ({user_id})：{getattr(reset_res, 'text', '')}")
            if new_password:
                set_res = req.post_res(
                    url=url,
                    params=params,
                    data=json.dumps({"CurrentPw": "", "NewPw": new_password}),
                )
                if set_res is None or not (200 <= set_res.status_code < 300):
                    err = getattr(set_res, "text", "") or "设置Emby用户密码失败"
                    return False, err
            return True, "密码已更新"
        except Exception as e:
            logger.error(f"设置Emby用户密码出错 ({user_id})：{str(e)}")
            return False, str(e)

    def update_user_policy(self, user_id: str, policy_updates: dict) -> Tuple[bool, str]:
        """
        更新指定Emby用户的权限策略（Policy）

        :param user_id: Emby用户ID
        :param policy_updates: 需要覆盖更新的Policy字段字典
        :return: (是否成功, 提示信息)
        """
        if not self._host or not self._apikey or not user_id:
            return False, "Emby服务器或用户ID无效"
        detail = self.get_user_detail(user_id)
        if not detail:
            return False, "未找到对应的Emby用户"
        current_policy = dict(detail.get("Policy") or {})
        current_policy.update(policy_updates or {})
        url = f"{self._host}Users/{user_id}/Policy"
        params = {"api_key": self._apikey}
        try:
            res = RequestUtils(content_type="application/json").post_res(
                url=url,
                params=params,
                data=json.dumps(current_policy),
            )
            if res is not None and 200 <= res.status_code < 300:
                return True, "Emby用户策略已更新"
            return False, getattr(res, "text", "") or "更新Emby用户策略失败"
        except Exception as e:
            logger.error(f"更新Emby用户策略出错 ({user_id})：{str(e)}")
            return False, str(e)

    def update_user_name(self, user_id: str, new_name: str) -> Tuple[bool, str]:
        """
        修改指定Emby用户的用户名

        :param user_id: Emby用户ID
        :param new_name: 新用户名
        :return: (是否成功, 提示信息)
        """
        clean_name = (new_name or "").strip()
        if not self._host or not self._apikey or not user_id or not clean_name:
            return False, "Emby用户ID或新用户名不能为空"
        detail = self.get_user_detail(user_id)
        if not detail:
            return False, "未找到对应的Emby用户"
        detail["Name"] = clean_name
        url = f"{self._host}Users/{user_id}"
        params = {"api_key": self._apikey}
        try:
            res = RequestUtils(content_type="application/json").post_res(
                url=url,
                params=params,
                data=json.dumps(detail),
            )
            if res is not None and 200 <= res.status_code < 300:
                return True, "Emby用户名已更新"
            return False, getattr(res, "text", "") or "更新Emby用户名失败"
        except Exception as e:
            logger.error(f"更新Emby用户名出错 ({user_id})：{str(e)}")
            return False, str(e)

    def create_emby_user(
        self,
        name: str,
        password: Optional[str] = None,
        copy_from_user_id: Optional[str] = None,
        policy_updates: Optional[dict] = None,
    ) -> Tuple[bool, str, Optional[dict]]:
        """
        在Emby服务器新建用户，并可选设置初始密码与权限策略

        :param name: 用户名
        :param password: 初始密码
        :param copy_from_user_id: 可选复制权限的模板用户ID
        :param policy_updates: 可选覆盖的Policy字段字典
        :return: (是否成功, 提示信息, 创建后的用户字典)
        """
        clean_name = (name or "").strip()
        if not self._host or not self._apikey or not clean_name:
            return False, "Emby服务器配置或用户名无效", None
        url = f"{self._host}Users/New"
        params = {"api_key": self._apikey}
        payload: Dict[str, Any] = {"Name": clean_name}
        if copy_from_user_id:
            payload["CopyFromUserId"] = copy_from_user_id
            payload["UserCopyOptions"] = ["UserPolicy", "UserConfiguration"]
        try:
            res = RequestUtils(content_type="application/json").post_res(
                url=url,
                params=params,
                data=json.dumps(payload),
            )
            if res is None or not (200 <= res.status_code < 300):
                err = getattr(res, "text", "") or "创建Emby用户失败"
                return False, err, None
            created = res.json()
            user_id = str((created or {}).get("Id") or "")
            if not user_id:
                return False, "创建Emby用户未返回有效ID", None
            if password:
                pw_ok, pw_msg = self.set_user_password(user_id, password)
                if not pw_ok:
                    logger.warning(f"新建Emby用户 {clean_name} 后设置密码失败：{pw_msg}")
            if policy_updates:
                pol_ok, pol_msg = self.update_user_policy(user_id, policy_updates)
                if not pol_ok:
                    logger.warning(f"新建Emby用户 {clean_name} 后设置策略失败：{pol_msg}")
            final_user = self.get_user_detail(user_id) or created
            return True, "创建Emby用户成功", final_user
        except Exception as e:
            logger.error(f"创建Emby用户出错 ({clean_name})：{str(e)}")
            return False, str(e), None

    def delete_emby_user(self, user_id: str) -> Tuple[bool, str]:
        """
        从Emby服务器删除指定用户

        :param user_id: Emby用户ID
        :return: (是否成功, 提示信息)
        """
        if not self._host or not self._apikey or not user_id:
            return False, "Emby服务器配置或用户ID无效"
        url = f"{self._host}Users/{user_id}"
        params = {"api_key": self._apikey}
        try:
            res = RequestUtils().delete_res(url=url, params=params)
            if res is not None and 200 <= res.status_code < 300:
                return True, "已从Emby服务器删除用户"
            return False, getattr(res, "text", "") or "删除Emby用户失败"
        except Exception as e:
            logger.error(f"删除Emby用户出错 ({user_id})：{str(e)}")
            return False, str(e)

    def authenticate_user(
        self, username: str, password: str
    ) -> Optional[Dict[str, Optional[str]]]:
        """
        使用 Emby 用户名密码认证并提取规范用户信息

        :param username: 登录输入的用户名
        :param password: 密码
        :return: 包含 token、规范 username 与不可变 user_id 的字典；认证失败返回 None
        """
        if not self._host or not self._apikey:
            return None
        url = f"{self._host}emby/Users/AuthenticateByName"
        try:
            res = RequestUtils(headers={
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
                payload = res.json()
                if isinstance(payload, dict):
                    auth_token = payload.get("AccessToken")
                    if auth_token:
                        user_info = payload.get("User")
                        if not isinstance(user_info, dict):
                            user_info = {}
                        canonical_name = str(user_info.get("Name") or username).strip() or username
                        raw_user_id = user_info.get("Id")
                        emby_user_id = str(raw_user_id).strip() if raw_user_id is not None else ""
                        logger.info(f"用户 {canonical_name} Emby认证成功")
                        return {
                            "token": str(auth_token),
                            "username": canonical_name,
                            "user_id": emby_user_id or None,
                        }
            else:
                logger.error("Users/AuthenticateByName 未获取到返回数据")
        except Exception as e:
            logger.error("连接Users/AuthenticateByName出错：" + str(e))
        return None

    def authenticate(self, username: str, password: str) -> Optional[str]:
        """
        用户认证

        :param username: 用户名
        :param password: 密码
        :return: 认证token
        """
        auth_info = self.authenticate_user(username, password)
        if auth_info:
            return auth_info.get("token")
        return None

    def get_server_id(self) -> Optional[str]:
        """
        获得服务器信息
        """
        if not self._host or not self._apikey:
            return None
        params = {
            'api_key': self._apikey
        }
        for path in ("System/Info", "emby/System/Info"):
            url = f"{self._host}{path}"
            try:
                res = RequestUtils().get_res(url, params)
                if res:
                    result = res.json() or {}
                    server_id = result.get("Id") or result.get("ServerId")
                    if server_id:
                        return server_id
                else:
                    logger.error(f"{path} 未获取到返回数据")
            except Exception as e:
                logger.error(f"连接{path}出错：" + str(e))
        return None

    def get_user_count(self) -> int:
        """
        获得用户数量
        """
        if not self._host or not self._apikey:
            return 0
        url = f"{self._host}emby/Users/Query"
        params = {
            'api_key': self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if res:
                return res.json().get("TotalRecordCount")
            else:
                logger.error(f"Users/Query 未获取到返回数据")
                return 0
        except Exception as e:
            logger.error(f"连接Users/Query出错：" + str(e))
            return 0

    def get_medias_count(self) -> schemas.Statistic:
        """
        获得电影、电视剧、动漫媒体数量
        :return: MovieCount SeriesCount SongCount
        """
        if not self._host or not self._apikey:
            return schemas.Statistic()
        url = f"{self._host}emby/Items/Counts"
        params = {
            'api_key': self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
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

    def __get_emby_series_id_by_name(self, name: str, year: str) -> Optional[str]:
        """
        根据名称查询Emby中剧集的SeriesId
        :param name: 标题
        :param year: 年份
        :return: None 表示连不通，""表示未找到，找到返回ID
        """
        if not self._host or not self._apikey:
            return None
        if not name:
            return ""
        url = f"{self._host}emby/Items"
        params = {
            "IncludeItemTypes": "Series",
            "Fields": "ProductionYear,ProviderIds,OriginalTitle",
            "StartIndex": 0,
            "Recursive": "true",
            "SearchTerm": name,
            "Limit": 50,
            "IncludeSearchTypes": "false",
            "api_key": self._apikey
        }
        try:
            for res_item in read_emby_query_items(RequestUtils(), url, params):
                candidate_titles = [t for t in (res_item.get('Name'), res_item.get('OriginalTitle')) if t]
                if name in candidate_titles and (
                        not year or str(res_item.get('ProductionYear')) == str(year)):
                    return res_item.get('Id')
        except Exception as e:
            logger.error(f"连接Items出错：" + str(e))
            return None
        return ""

    def __find_emby_series_id_by_candidates(
        self,
        name: str,
        year: Optional[str],
        tmdb_id: Optional[int],
        exclude_ids: Optional[Set[str]] = None,
    ) -> Optional[str]:
        """遍历全部同名剧集候选，按归一化 TMDB ID 与年份精准定位目标剧集 ID。"""
        if not self._host or not self._apikey:
            return None
        if not name:
            return ""
        excluded = exclude_ids or set()
        url = f"{self._host}emby/Items"
        params = {
            "IncludeItemTypes": "Series",
            "Fields": "ProductionYear,ProviderIds,OriginalTitle",
            "StartIndex": 0,
            "Recursive": "true",
            "SearchTerm": name,
            "Limit": 50,
            "IncludeSearchTypes": "false",
            "api_key": self._apikey,
        }
        try:
            fallback_id = ""
            for res_item in read_emby_query_items(RequestUtils(), url, params):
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
        根据标题和年份，检查电影是否在Emby中存在，存在则返回列表；查询失败返回 None。
        :param title: 标题
        :param year: 年份，可以为空，为空时不按年份过滤
        :param tmdb_id: TMDB ID
        :return: 匹配的电影列表，未找到返回空列表，请求失败返回 None
        """
        if not self._host or not self._apikey:
            return None
        if not title:
            return []
        url = f"{self._host}emby/Items"
        params = {
            "IncludeItemTypes": "Movie",
            "Fields": "ProviderIds,OriginalTitle,ProductionYear,Path,UserDataPlayCount,UserDataLastPlayedDate,ParentId",
            "StartIndex": 0,
            "Recursive": "true",
            "SearchTerm": title,
            "Limit": 50,
            "IncludeSearchTypes": "false",
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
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
                        season: Optional[int] = None
                        ) -> Tuple[Optional[str], Optional[Dict[int, List[int]]]]:
        """
        根据标题和年份和季，返回Emby中的剧集列表
        :param item_id: Emby中的ID
        :param title: 标题
        :param year: 年份
        :param tmdb_id: TMDBID
        :param season: 季
        :return: 每一季的已有集数；未找到返回空字典，查询失败返回 None
        """
        if not self._host or not self._apikey:
            return None, None
        cached_item_id = item_id
        tried_ids: Set[str] = set()
        # 电视剧
        if not item_id:
            item_id = self.__get_emby_series_id_by_name(title, year)
            if item_id is None:
                return None, None
            if not item_id:
                return None, {}
        # 验证tmdbid是否相同
        item_info = self.get_iteminfo(item_id)
        if not item_info and cached_item_id and title:
            # 媒体删除后重新入库会导致缓存ID失效，回退到标题搜索避免误判整部剧缺失。
            logger.warning(f"Emby缓存的电视剧媒体ID {cached_item_id} 已失效，尝试按标题重新搜索：{title}")
            item_id = self.__get_emby_series_id_by_name(title, year)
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
            alt_id = self.__find_emby_series_id_by_candidates(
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
        try:
            url = f"{self._host}emby/Shows/{safe_item_id}/Episodes"
            params = {
                "Season": season,
                "IsMissing": "false",
                "api_key": self._apikey
            }
            season_episodes = {}
            for res_item in read_emby_query_items(RequestUtils(), url, params):
                season_index = res_item.get("ParentIndexNumber")
                if season_index is None:
                    continue
                if season is not None and season != season_index:
                    continue
                episode_index = res_item.get("IndexNumber")
                if episode_index is None:
                    continue
                if season_index not in season_episodes:
                    season_episodes[season_index] = []
                season_episodes[season_index].append(episode_index)
            # 返回
            return item_id, season_episodes
        except Exception as e:
            logger.error(f"连接Shows/Id/Episodes出错：" + str(e))
            return None, None

    def get_season_episode_ids(self, item_id: str, season: int) -> Dict[int, str]:
        """
        获取指定季的集号到媒体服务器条目 ID 映射
        :param item_id: 剧集在 Emby 中的 ID
        :param season: 季号
        :return: {集号: episode_item_id}
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey:
            return {}
        try:
            url = f"{self._host}emby/Shows/{safe_item_id}/Episodes"
            params = {
                "Season": season,
                "IsMissing": "false",
                "api_key": self._apikey
            }
            res_json = RequestUtils().get_res(url, params)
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
            logger.error(f"获取 Emby 季集条目 ID 出错：{str(e)}")
            return {}

    def get_remote_image_by_id(self, item_id: str, image_type: str) -> Optional[str]:
        """
        根据ItemId从Emby查询TMDB的图片地址
        :param item_id: 在Emby中的ID
        :param image_type: 图片的类弄地，poster或者backdrop等
        :return: 图片对应在TMDB中的URL
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey:
            return None
        url = f"{self._host}emby/Items/{safe_item_id}/RemoteImages"
        params = {
            "api_key": self._apikey
        }
        try:
            res = RequestUtils(timeout=10).get_res(url, params)
            if res:
                images = res.json().get("Images")
                if images:
                    for image in images:
                        if image.get("ProviderName") == "TheMovieDb" and image.get("Type") == image_type:
                            return image.get("Url")
            # 数据为空
            logger.info(f"Items/RemoteImages 未获取到返回数据，采用本地图片")
            return self.generate_external_image_link(item_id, image_type)
        except Exception as e:
            logger.error(f"连接Items/Id/RemoteImages出错：" + str(e))
        return None

    def generate_external_image_link(self, item_id: str, image_type: str) -> Optional[str]:
        """
        根据ItemId和imageType查询本地对应图片
        :param item_id: 在Emby中的ID
        :param image_type: 图片类型，如Backdrop、Primary
        :return: 图片对应在外网播放器中的URL
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id:
            return None
        if not self._playhost:
            logger.error("Emby外网播放地址未能获取或为空")
            return None

        url = f"{self._playhost}Items/{safe_item_id}/Images/{quote(str(image_type), safe='')}"
        try:
            res = RequestUtils().get_res(url)
            if res and res.status_code != 404:
                logger.info(f"影片图片链接:{res.url}")
                return res.url
            else:
                logger.info("Items/Id/Images 未获取到返回数据或无该影片{}图片".format(image_type))
                return None
        except Exception as e:
            logger.error(f"连接Items/Id/Images出错：" + str(e))
            return None

    def __refresh_emby_library_by_id(self, item_id: str) -> bool:
        """
        通知Emby刷新一个项目的媒体库
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id or not self._host or not self._apikey:
            return False
        url = f"{self._host}emby/Items/{safe_item_id}/Refresh"
        params = {
            "Recursive": "true",
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().post_res(url, params=params)
            if res:
                return True
            else:
                logger.info(f"刷新媒体库对象 {item_id} 失败，无法连接Emby！")
        except Exception as e:
            logger.error(f"连接Items/Id/Refresh出错：" + str(e))
            return False
        return False

    def refresh_root_library(self) -> bool:
        """
        通知Emby刷新整个媒体库
        """
        if not self._host or not self._apikey:
            return False
        url = f"{self._host}emby/Library/Refresh"
        params = {
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().post_res(url, params=params)
            if res:
                return True
            else:
                logger.info(f"刷新媒体库失败，无法连接Emby！")
        except Exception as e:
            logger.error(f"连接Library/Refresh出错：" + str(e))
            return False
        return False

    def refresh_library_by_items(self, items: List[schemas.RefreshMediaItem]) -> Optional[bool]:
        """
        按类型、名称、年份来刷新媒体库
        :param items: 已识别的需要刷新媒体库的媒体信息列表
        """
        if not items:
            return False
        # 收集要刷新的媒体库信息
        logger.info(f"开始刷新Emby媒体库...")
        library_ids = []
        for item in items:
            library_id = self.__get_emby_library_id_by_item(item)
            if library_id and library_id not in library_ids:
                library_ids.append(library_id)
        # 开始刷新媒体库
        if "/" in library_ids:
            return self.refresh_root_library()
        results = [
            self.__refresh_emby_library_by_id(library_id)
            for library_id in library_ids
            if library_id != "/"
        ]
        logger.info("Emby媒体库刷新完成")
        return all(results) if results else True

    def __get_emby_library_id_by_item(self, item: schemas.RefreshMediaItem) -> Optional[str]:
        """
        根据媒体信息查询在哪个媒体库，返回要刷新的位置的ID
        :param item: {title, year, type, category, target_path}
        """
        if not item.title or not item.year or not item.type:
            return None
        is_movie = item.type in (MediaType.MOVIE, MediaType.MOVIE.value)
        if not is_movie:
            item_id = self.__get_emby_series_id_by_name(item.title, str(item.year))
            if item_id:
                # 存在电视剧，则直接刷新这个电视剧就行
                return item_id
        else:
            movies = self.get_movies(item.title, str(item.year))
            if movies and movies[0].item_id:
                # 电影洗版/重入库，刷新对应电影条目
                return str(movies[0].item_id)
        folders = self.folders or []
        # 匹配子目录
        if item.target_path:
            item_path = Path(item.target_path)
            for folder in folders:
                if not isinstance(folder, dict):
                    continue
                for subfolder in folder.get("SubFolders") or []:
                    if not isinstance(subfolder, dict) or not subfolder.get("Path"):
                        continue
                    try:
                        subfolder_path = Path(subfolder.get("Path"))
                        if item_path.is_relative_to(subfolder_path):
                            return folder.get("Id")
                    except Exception as err:
                        logger.debug(f"匹配子目录出错：{err} - {traceback.format_exc()}")
        # 找不到时按非空分类目录精确路径段匹配，避免正则注入与空串误命中首库
        category = str(item.category).strip() if item.category else ""
        if category:
            for folder in folders:
                if not isinstance(folder, dict):
                    continue
                for subfolder in folder.get("SubFolders") or []:
                    if not isinstance(subfolder, dict):
                        continue
                    sub_path = subfolder.get("Path")
                    if not sub_path:
                        continue
                    segments = [seg for seg in re.split(r"[/\\]+", str(sub_path)) if seg]
                    if category in segments:
                        return folder.get("Id")
        # 刷新根目录
        return "/"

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
                server="emby",
                library=item.get("ParentId"),
                server_id=item.get("ServerId"),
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
        url = f"{self._host}emby/Users/{self.user}/Items/{safe_item_id}"
        params = {
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if res and res.status_code == 200:
                iteminfo = self.__format_item_info(res.json())
                return iteminfo
        except Exception as e:
            logger.error(f"连接/Users/{self.user}/Items/{itemid}出错：" + str(e))
        return None

    def get_items_count(self, parent: Union[str, int]) -> Optional[int]:
        """
        获取指定媒体库可同步的电影和剧集总数

        :param parent: 媒体库ID
        :return: 媒体条目总数，查询失败时返回None
        """
        if not parent or not self._host or not self._apikey:
            return None
        url = f"{self._host}emby/Users/{self.user}/Items"
        params = {
            "ParentId": parent,
            "Recursive": "true",
            "IncludeItemTypes": "Movie,Series",
            "Limit": 0,
            "api_key": self._apikey,
        }
        try:
            res = RequestUtils().get_res(url, params)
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
        params: Dict[str, Any],
        *,
        start_index: Optional[int] = 0,
        limit: Optional[int] = -1,
    ) -> Generator[dict, None, None]:
        """
        按固定页大小循环分页拉取媒体条目，避免全量同步时单次大 JSON 响应撑爆内存。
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
                    f"分页读取 Emby 媒体库 {params.get('ParentId')} 失败，状态码：{status_code}"
                )
            try:
                payload = res.json()
            finally:
                if callable(getattr(res, "close", None)):
                    res.close()
            if not isinstance(payload, dict):
                raise ValueError(
                    f"分页读取 Emby 媒体库 {params.get('ParentId')} 响应格式无效"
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

    def get_items(self, parent: Union[str, int], start_index: Optional[int] = 0,
                  limit: Optional[int] = -1) -> Generator[MediaServerItem | None | Any, Any, None]:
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
            raise ValueError("Emby 媒体库 ID 不能为空")
        if not self._host or not self._apikey:
            raise ConnectionError("Emby 服务器未连接")
        url = f"{self._host}emby/Users/{self.user}/Items"
        params = {
            "ParentId": parent,
            "api_key": self._apikey,
            "Fields": "ProviderIds,OriginalTitle,ProductionYear,Path,UserDataPlayCount,UserDataLastPlayedDate,ParentId"
        }
        try:
            for item in self._iter_paged_items(
                RequestUtils(),
                url,
                params,
                start_index=start_index,
                limit=limit,
            ):
                if not item:
                    continue
                item_type = item.get("Type") or ""
                if "Folder" in item_type:
                    yield from self.get_items(parent=item.get("Id"))
                elif item_type in ["Movie", "Series"]:
                    yield self.__format_item_info(item)
        except Exception as e:
            logger.error(f"连接Users/Items出错：{e}")
            raise
        return None

    def get_webhook_message(self, form: Any, args: dict) -> Optional[schemas.WebhookEventInfo]:
        """
        解析Emby Webhook报文
        电影：
        {
          "Title": "admin 在 Microsoft Edge Windows 上停止播放 蜘蛛侠：纵横宇宙",
          "Date": "2023-08-19T00:49:07.8523469Z",
          "Event": "playback.stop",
          "User": {
            "Name": "admin",
            "Id": "e6a9dd89fd954d689870e7e0e3e72947"
          },
          "Item": {
            "Name": "蜘蛛侠：纵横宇宙",
            "OriginalTitle": "Spider-Man: Across the Spider-Verse",
            "ServerId": "f40a5bd0c6b64051bdbed00580fa1118",
            "Id": "240270",
            "DateCreated": "2023-06-21T21:01:27.0000000Z",
            "Container": "mp4",
            "SortName": "蜘蛛侠：纵横宇宙",
            "PremiereDate": "2023-05-30T16:00:00.0000000Z",
            "ExternalUrls": [
              {
                "Name": "IMDb",
                "Url": "https://www.imdb.com/title/tt9362722"
              },
              {
                "Name": "TheMovieDb",
                "Url": "https://www.themoviedb.org/movie/569094"
              },
              {
                "Name": "Trakt",
                "Url": "https://trakt.tv/search/tmdb/569094?id_type=movie"
              }
            ],
            "Path": "\\\\10.10.10.10\\Video\\电影\\动画电影\\蜘蛛侠：纵横宇宙 (2023)\\蜘蛛侠：纵横宇宙 (2023).mp4",
            "OfficialRating": "PG",
            "Overview": "讲述了新生代蜘蛛侠迈尔斯（沙梅克·摩尔 Shameik Moore 配音）携手蜘蛛格温（海莉·斯坦菲尔德 Hailee Steinfeld 配音），穿越多元宇宙踏上更宏大的冒险征程的故事。面临每个蜘蛛侠都会失去至亲的宿命，迈尔斯誓言打破命运魔咒，找到属于自己的英雄之路。而这个决定和蜘蛛侠2099（奥斯卡·伊萨克 Oscar Is aac 配音）所领军的蜘蛛联盟产生了极大冲突，一场以一敌百的蜘蛛侠大内战即将拉响！",
            "Taglines": [],
            "Genres": [
              "动作",
              "冒险",
              "动画",
              "科幻"
            ],
            "CommunityRating": 8.7,
            "RunTimeTicks": 80439590000,
            "Size": 3170164641,
            "FileName": "蜘蛛侠：纵横宇宙 (2023).mp4",
            "Bitrate": 3152840,
            "PlayAccess": "Full",
            "ProductionYear": 2023,
            "RemoteTrailers": [
              {
                "Url": "https://www.youtube.com/watch?v=BbXJ3_AQE_o"
              },
              {
                "Url": "https://www.youtube.com/watch?v=cqGjhVJWtEg"
              },
              {
                "Url": "https://www.youtube.com/watch?v=shW9i6k8cB0"
              },
              {
                "Url": "https://www.youtube.com/watch?v=Etv-L2JKCWk"
              },
              {
                "Url": "https://www.youtube.com/watch?v=yFrxzaBLDQM"
              }
            ],
            "ProviderIds": {
              "Tmdb": "569094",
              "Imdb": "tt9362722"
            },
            "IsFolder": false,
            "ParentId": "240253",
            "Type": "Movie",
            "Studios": [
              {
                "Name": "Columbia Pictures",
                "Id": 1252
              },
              {
                "Name": "Sony Pictures Animation",
                "Id": 1814
              },
              {
                "Name": "Lord Miller",
                "Id": 240307
              },
              {
                "Name": "Pascal Pictures",
                "Id": 60101
              },
              {
                "Name": "Arad Productions",
                "Id": 67372
              }
            ],
            "GenreItems": [
              {
                "Name": "动作",
                "Id": 767
              },
              {
                "Name": "冒险",
                "Id": 818
              },
              {
                "Name": "动画",
                "Id": 1382
              },
              {
                "Name": "科幻",
                "Id": 709
              }
            ],
            "TagItems": [],
            "PrimaryImageAspectRatio": 0.7012622720897616,
            "ImageTags": {
              "Primary": "c080830ff3c964a775dd0b011b675a29",
              "Art": "a418b990ca0df95838884b5951883ad5",
              "Logo": "1782310274c108e85d02d2b0b1c7249c",
              "Thumb": "29d499a96b7da07cd1cf37edb58507a8",
              "Banner": "bec236365d57f7f646d8fda16fce2ecb",
              "Disc": "3e32d87be8655f52bcf43bd34ee94c2b"
            },
            "BackdropImageTags": [
              "13acab1246c95a6fbdee22cf65edf3f0"
            ],
            "MediaType": "Video",
            "Width": 1920,
            "Height": 820
          },
          "Server": {
            "Name": "PN41",
            "Id": "f40a5bd0c6b64051bdbed00580fa1118",
            "Version": "4.7.13.0"
          },
          "Session": {
            "RemoteEndPoint": "10.10.10.253",
            "Client": "Emby Web",
            "DeviceName": "Microsoft Edge Windows",
            "DeviceId": "30239450-1748-4855-9799-de3544fc2744",
            "ApplicationVersion": "4.7.13.0",
            "Id": "c336b028b893558b333d1a49238b7db1"
          },
          "PlaybackInfo": {
            "PlayedToCompletion": false,
            "PositionTicks": 17431791950,
            "PlaylistIndex": 0,
            "PlaylistLength": 1
          }
        }

        电视剧：
        {
          "Title": "admin 在 Microsoft Edge Windows 上开始播放 长风渡 - S1, Ep11 - 第 11 集",
          "Date": "2023-08-19T00:52:20.5200050Z",
          "Event": "playback.start",
          "User": {
            "Name": "admin",
            "Id": "e6a9dd89fd954d689870e7e0e3e72947"
          },
          "Item": {
            "Name": "第 11 集",
            "ServerId": "f40a5bd0c6b64051bdbed00580fa1118",
            "Id": "240252",
            "DateCreated": "2023-06-21T10:51:06.0000000Z",
            "Container": "mp4",
            "SortName": "第 11 集",
            "PremiereDate": "2023-06-20T16:00:00.0000000Z",
            "ExternalUrls": [
              {
                "Name": "Trakt",
                "Url": "https://trakt.tv/search/tmdb/4533239?id_type=episode"
              }
            ],
            "Path": "\\\\10.10.10.10\\Video\\电视剧\\国产剧\\长风渡 (2023)\\Season 1\\长风渡 - S01E11 - 第 11 集.mp4",
            "Taglines": [],
            "Genres": [],
            "RunTimeTicks": 28021450000,
            "Size": 707122056,
            "FileName": "长风渡 - S01E11 - 第 11 集.mp4",
            "Bitrate": 2018802,
            "PlayAccess": "Full",
            "ProductionYear": 2023,
            "IndexNumber": 11,
            "ParentIndexNumber": 1,
            "RemoteTrailers": [],
            "ProviderIds": {
              "Tmdb": "4533239"
            },
            "IsFolder": false,
            "ParentId": "240203",
            "Type": "Episode",
            "Studios": [],
            "GenreItems": [],
            "TagItems": [],
            "ParentLogoItemId": "240202",
            "ParentBackdropItemId": "240202",
            "ParentBackdropImageTags": [
              "7dd568c67721c1f184b281001ced2f8e"
            ],
            "SeriesName": "长风渡",
            "SeriesId": "240202",
            "SeasonId": "240203",
            "PrimaryImageAspectRatio": 2.4,
            "SeriesPrimaryImageTag": "e91c822173e9bcbf7a0efa7d1c16f6bd",
            "SeasonName": "季 1",
            "ImageTags": {
              "Primary": "d6bf1d76150cd86fdff746e4353569ee"
            },
            "BackdropImageTags": [],
            "ParentLogoImageTag": "51cf6b2661c3c9cef3796abafd6a1694",
            "MediaType": "Video",
            "Width": 1920,
            "Height": 800
          },
          "Server": {
            "Name": "PN41",
            "Id": "f40a5bd0c6b64051bdbed00580fa1118",
            "Version": "4.7.13.0"
          },
          "Session": {
            "RemoteEndPoint": "10.10.10.253",
            "Client": "Emby Web",
            "DeviceName": "Microsoft Edge Windows",
            "DeviceId": "30239450-1748-4855-9799-de3544fc2744",
            "ApplicationVersion": "4.7.13.0",
            "Id": "c336b028b893558b333d1a49238b7db1"
          },
          "PlaybackInfo": {
            "PositionTicks": 14256663550,
            "PlaylistIndex": 10,
            "PlaylistLength": 40
          }
        }
        """
        if not form and not args:
            return None
        try:
            if form and hasattr(form, "get") and form.get("data"):
                result = form.get("data")
            else:
                result = json.dumps(dict(args))
            message = json.loads(result) if isinstance(result, (str, bytes, bytearray)) else result
        except Exception as e:
            logger.debug(f"解析emby webhook报文出错：" + str(e))
            return None
        if not isinstance(message, dict):
            return None
        eventType = message.get('Event')
        if not eventType or not isinstance(eventType, str):
            return None
        logger.debug(f"接收到emby webhook：{message}")
        eventItem = schemas.WebhookEventInfo(event=eventType, channel="emby")
        item_data = message.get('Item')
        if isinstance(item_data, dict) and item_data:
            item_type_raw = item_data.get('Type')
            eventItem.media_type = item_type_raw
            if item_type_raw in ('Episode', 'Series', 'Season'):
                eventItem.item_type = "TV"
                if item_data.get('SeriesName') \
                        and item_data.get('ParentIndexNumber') is not None \
                        and item_data.get('IndexNumber') is not None:
                    eventItem.item_name = "%s %s%s %s" % (
                        item_data.get('SeriesName'),
                        "S" + str(item_data.get('ParentIndexNumber')),
                        "E" + str(item_data.get('IndexNumber')),
                        item_data.get('Name'))
                elif item_data.get('SeriesName'):
                    eventItem.item_name = "%s %s" % (
                        item_data.get('SeriesName'),
                        item_data.get('Name'))
                else:
                    eventItem.item_name = item_data.get('Name')
                eventItem.item_id = item_data.get('SeriesId')
                eventItem.season_id = (
                    str(item_data.get('ParentIndexNumber'))
                    if item_data.get('ParentIndexNumber') is not None else None
                )
                eventItem.episode_id = (
                    str(item_data.get('IndexNumber'))
                    if item_data.get('IndexNumber') is not None else None
                )
            elif item_type_raw == 'Audio':
                eventItem.item_type = "AUD"
                album = item_data.get('Album')
                file_name = item_data.get('FileName')
                eventItem.item_name = album
                eventItem.overview = file_name
                eventItem.item_id = item_data.get('AlbumId')
            else:
                eventItem.item_type = "MOV"
                eventItem.item_name = "%s %s" % (
                    item_data.get('Name'), "(" + str(item_data.get('ProductionYear')) + ")")
                eventItem.item_id = item_data.get('Id')

            eventItem.item_path = item_data.get('Path')
            provider_ids = item_data.get('ProviderIds') if isinstance(item_data.get('ProviderIds'), dict) else {}
            eventItem.tmdb_id = provider_ids.get('Tmdb')
            raw_overview = item_data.get('Overview')
            if raw_overview is not None:
                overview_text = str(raw_overview)
                eventItem.overview = overview_text[:100] + "..." if len(overview_text) > 100 else overview_text
            elif item_type_raw != 'Audio':
                eventItem.overview = None
            transcoding_info = (
                message.get('TranscodingInfo')
                if isinstance(message.get('TranscodingInfo'), dict) else {}
            )
            playback_info = (
                message.get('PlaybackInfo')
                if isinstance(message.get('PlaybackInfo'), dict) else {}
            )
            eventItem.percentage = transcoding_info.get('CompletionPercentage')
            if not eventItem.percentage:
                position_ticks = playback_info.get('PositionTicks')
                runtime_ticks = item_data.get('RunTimeTicks')
                if (
                    isinstance(position_ticks, (int, float))
                    and not isinstance(position_ticks, bool)
                    and isinstance(runtime_ticks, (int, float))
                    and not isinstance(runtime_ticks, bool)
                    and runtime_ticks > 0
                ):
                    eventItem.percentage = position_ticks / runtime_ticks * 100
        session_data = message.get('Session')
        if isinstance(session_data, dict):
            eventItem.ip = session_data.get('RemoteEndPoint')
            eventItem.device_name = session_data.get('DeviceName')
            eventItem.client = session_data.get('Client')
        user_data = message.get("User")
        if isinstance(user_data, dict):
            eventItem.user_name = user_data.get('Name')
        if message.get("item_isvirtual"):
            eventItem.item_isvirtual = message.get("item_isvirtual")
            eventItem.item_type = message.get("item_type")
            eventItem.item_name = message.get("item_name")
            eventItem.item_path = message.get("item_path")
            eventItem.tmdb_id = message.get("tmdb_id")
            eventItem.season_id = message.get("season_id")
            eventItem.episode_id = message.get("episode_id")

        # 获取消息图片
        if eventItem.item_id:
            # 根据返回的item_id去调用媒体服务器获取
            eventItem.image_url = self.get_remote_image_by_id(item_id=eventItem.item_id,
                                                              image_type="Backdrop")

        eventItem.json_object = message

        return eventItem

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
            return RequestUtils(content_type="application/json").get_res(url=url)
        except Exception as e:
            logger.error(f"连接Emby出错：" + str(e))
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
            return RequestUtils(
                headers=headers,
            ).post_res(url=url, data=data)
        except Exception as e:
            logger.error(f"连接Emby出错：" + str(e))
            return None

    def get_play_url(self, item_id: str, server_id: Optional[str] = None) -> str:
        """
        拼装媒体播放链接
        :param item_id: 媒体的的ID
        :param server_id: 媒体服务器ID
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not safe_item_id:
            return ""
        server_id = server_id or self.serverid
        server_query = f"&serverId={quote(str(server_id), safe='')}" if server_id else ""
        return f"{self._playhost or self._host}web/index.html#!" \
               f"/item?id={safe_item_id}&context=home{server_query}"

    def get_backdrop_url(self, item_id: str, image_tag: str, remote: Optional[bool] = False) -> str:
        """
        获取Emby的Backdrop图片地址（不携带静态管理员 API Key）。
        :param: item_id: 在Emby中的ID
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

    def __get_local_image_by_id(self, item_id: str) -> str:
        """
        根据ItemId从媒体服务器查询本地图片地址（不携带静态管理员 API Key）。
        :param: item_id: 在Emby中的ID
        """
        safe_item_id = self._sanitize_item_id(item_id)
        if not self._host or not self._apikey or not safe_item_id:
            return ""
        return "%sItems/%s/Images/Primary" % (self._host, safe_item_id)

    def get_resume(self, num: Optional[int] = 12, username: Optional[str] = None) -> Optional[
        List[schemas.MediaServerPlayItem]]:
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
            res = RequestUtils().get_res(url, params)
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
                    server_id = item.get("ServerId") or self.serverid
                    link = self.get_play_url(item.get("Id"), server_id=server_id)
                    if item_type == MediaType.MOVIE.value:
                        title = item.get("Name")
                        subtitle = str(item.get("ProductionYear")) if item.get("ProductionYear") else None
                    else:
                        title = f'{item.get("SeriesName")}'
                        subtitle = f'S{item.get("ParentIndexNumber")}:{item.get("IndexNumber")} - {item.get("Name")}'
                    if item_type == MediaType.MOVIE.value:
                        if item.get("BackdropImageTags"):
                            image = self.get_backdrop_url(item_id=item.get("Id"),
                                                          image_tag=item.get("BackdropImageTags")[0])
                        else:
                            image = self.__get_local_image_by_id(item.get("Id"))
                    else:
                        image = self.get_backdrop_url(item_id=item.get("SeriesId"),
                                                      image_tag=item.get("SeriesPrimaryImageTag"))
                        if not image:
                            image = self.__get_local_image_by_id(item.get("SeriesId"))
                    ret_resume.append(schemas.MediaServerPlayItem(
                        id=item.get("Id"),
                        item_id=item.get("Id"),
                        server_id=server_id,
                        title=title,
                        subtitle=subtitle,
                        type=item_type,
                        image=image,
                        link=link,
                        percent=item.get("UserData", {}).get("PlayedPercentage"),
                        server_type='emby'
                    ))
                return ret_resume
            else:
                logger.error(f"Users/Items/Resume 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接Users/Items/Resume出错：" + str(e))
        return None

    def get_latest(self, num: Optional[int] = 20, username: Optional[str] = None) -> Optional[
        List[schemas.MediaServerPlayItem]]:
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
        url = f"{self._host}Users/{user}/Items/Latest"
        params = {
            "Limit": 100,
            "MediaTypes": "Video",
            "Fields": "ProductionYear,Path,BackdropImageTags",
            "api_key": self._apikey
        }
        try:
            res = RequestUtils().get_res(url, params)
            if res:
                result = res.json() or []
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
                    server_id = item.get("ServerId") or self.serverid
                    link = self.get_play_url(item.get("Id"), server_id=server_id)
                    image = self.__get_local_image_by_id(item_id=item.get("Id"))
                    ret_latest.append(schemas.MediaServerPlayItem(
                        id=item.get("Id"),
                        item_id=item.get("Id"),
                        server_id=server_id,
                        title=item.get("Name"),
                        subtitle=str(item.get("ProductionYear")) if item.get("ProductionYear") else None,
                        type=item_type,
                        image=image,
                        link=link,
                        BackdropImageTags=item.get("BackdropImageTags"),
                        server_type='emby'
                    ))
                return ret_latest
            else:
                logger.error(f"Users/Items/Latest 未获取到返回数据")
        except Exception as e:
            logger.error(f"连接Users/Items/Latest出错：" + str(e))
        return None

    def get_user_library_folders(self):
        """
        获取Emby媒体库文件夹列表（排除黑名单）
        """
        if not self._host or not self._apikey:
            return []
        library_folders = []
        for library in self.get_emby_virtual_folders() or []:
            if (
                self._sync_libraries
                and "all" not in self._sync_libraries
                and str(library.get("Id")) not in {str(x) for x in self._sync_libraries}
            ):
                continue
            library_folders += [folder for folder in (library.get("Path") or []) if folder]
        return library_folders

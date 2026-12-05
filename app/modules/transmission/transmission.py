import base64
import json
import time
from typing import Optional, Union, Tuple, List
from urllib.parse import urlparse

import transmission_rpc
from transmission_rpc import Client, Torrent, File
from transmission_rpc.session import SessionStats, Session

from app.log import logger
from app.utils.url import UrlUtils


def _normalize_tr_tags(tags: Optional[Union[str, list]]) -> List[str]:
    """统一拆分并清洗标签列表（strip + 去空）。"""
    if not tags:
        return []
    raw_items = tags.split(",") if isinstance(tags, str) else list(tags)
    return [str(t).strip() for t in raw_items if str(t).strip()]


class Transmission:
    """
    Transmission下载器
    """
    # 参考transmission web，仅查询需要的参数，加速种子搜索
    _trarg = [
        "id", "name", "status", "labels", "hashString", "totalSize", "percentDone", "addedDate",
        "trackerList", "trackerStats", "leftUntilDone", "rateDownload", "rateUpload", "recheckProgress",
        "peersGettingFromUs", "peersSendingToUs", "uploadRatio", "uploadedEver", "downloadedEver",
        "downloadDir", "error", "errorString", "doneDate", "queuePosition", "activityDate", "trackers",
        "downloadLimit", "uploadLimit", "seedRatioLimit", "seedIdleLimit",
    ]

    def __init__(self, host: Optional[str] = None, port: Optional[int] = None,
                 username: Optional[str] = None, password: Optional[str] = None,
                 rename_partial_files: Optional[bool] = True, **kwargs):
        """
        若不设置参数，则创建配置文件设置的下载器
        """
        self.trc = None
        self._path: Optional[str] = kwargs.get("path") or None
        if host and port:
            self._protocol, self._host, self._port = kwargs.get("protocol", "http"), host, port
            if ":" in str(self._host) and not str(self._host).startswith("["):
                self._host = f"[{self._host}]"
        elif host:
            raw_url = str(host).strip()
            result = UrlUtils.parse_url_params(url=raw_url)
            if result:
                self._protocol, parsed_host, self._port, parsed_path = result
                self._host = (
                    f"[{parsed_host}]"
                    if parsed_host and ":" in parsed_host and not parsed_host.startswith("[")
                    else parsed_host
                )
                raw_path = urlparse(raw_url if "://" in raw_url else f"http://{raw_url}").path
                if raw_path and raw_path != "/":
                    self._path = raw_path
                elif parsed_path and parsed_path != "/":
                    self._path = parsed_path
            else:
                logger.error("Transmission配置不正确！")
                return
        else:
            logger.error("Transmission配置不完整！")
            return
        self._username = username
        self._password = password
        self._rename_partial_files = rename_partial_files
        self.trc = self.__login_transmission()

    @staticmethod
    def __sync_incomplete_file_suffix(trt: Client, enabled: bool) -> None:
        """
        同步未完成文件后缀开关，避免监控流程提前整理仍在下载的媒体文件。
        """
        try:
            session = trt.get_session()
            getter = getattr(session, "get", None)
            if callable(getter):
                rename_partial_files = getter("rename-partial-files")
            else:
                rename_partial_files = getattr(session, "rename_partial_files", None)
            if rename_partial_files is enabled:
                return
            trt.set_session(rename_partial_files=enabled)
            action = "开启" if enabled else "关闭"
            logger.info(f"已{action} transmission 未完成文件追加 .part 后缀")
        except Exception as err:
            logger.warning(f"同步 transmission 未完成文件后缀失败：{str(err)}")

    def __login_transmission(self) -> Optional[Client]:
        """
        连接transmission
        :return: transmission对象
        """
        if not self._host or not self._port:
            return None
        try:
            # 登录
            custom_path = getattr(self, "_path", None)
            logger.info(
                f"正在连接 transmission：{self._protocol}://{self._host}:{self._port}"
                f"{custom_path or '/transmission/rpc'}"
            )
            client_kwargs = {
                "protocol": self._protocol,
                "host": self._host,
                "port": self._port,
                "username": self._username,
                "password": self._password,
                "timeout": 60,
            }
            if custom_path:
                client_kwargs["path"] = custom_path
            trt = transmission_rpc.Client(**client_kwargs)  # noqa
            self.__sync_incomplete_file_suffix(trt, enabled=bool(self._rename_partial_files))
            return trt
        except Exception as err:
            logger.error(f"transmission 连接出错：{str(err)}")
            return None

    def is_inactive(self) -> bool:
        """
        判断是否需要重连（包含轻量探活，检测运行期连接失效）
        """
        if not getattr(self, "_host", None) or not getattr(self, "_port", None):
            return False
        if not self.trc:
            return True
        try:
            self.trc.session_stats()
            return False
        except Exception as err:
            logger.warning(f"transmission 探活失败，标记连接失效：{err}")
            self.trc = None
            return True

    def reconnect(self):
        """
        重连
        """
        self.trc = self.__login_transmission()

    def get_torrents(self, ids: Union[str, list] = None, status: Union[str, list] = None,
                     tags: Union[str, list] = None) -> Tuple[List[Torrent], bool]:
        """
        获取种子列表，瞬时连接失效时自动重连重试一次。

        :param ids: 种子哈希或列表
        :param status: 状态筛选条件
        :param tags: 必须同时包含的标签
        :return: 种子列表与是否有错误标志
        """
        if not self.trc and getattr(self, "_host", None) and getattr(self, "_port", None):
            self.reconnect()
        if not self.trc:
            return [], True
        torrents = []
        for attempt in range(2):
            if not self.trc:
                return [], True
            try:
                torrents = self.trc.get_torrents(ids=ids, arguments=self._trarg)
                break
            except Exception as err:
                logger.error(f"获取种子列表出错：{str(err)}")
                if attempt == 0:
                    self.reconnect()
                    continue
                return [], True
        if status and not isinstance(status, list):
            status = [status]
        expected_tags = _normalize_tr_tags(tags)
        ret_torrents = []
        try:
            for torrent in torrents:
                # 状态过滤
                if status and torrent.status not in status:
                    continue
                # 种子标签
                raw_labels = getattr(torrent, "labels", None) or []
                labels = _normalize_tr_tags(raw_labels)
                if expected_tags and not set(expected_tags).issubset(set(labels)):
                    continue
                ret_torrents.append(torrent)
        finally:
            torrents.clear()
            del torrents
        return ret_torrents, False

    @staticmethod
    def _is_torrent_completed(torrent: Torrent) -> bool:
        """判断 Transmission 任务是否已完成（包含做种、等待做种以及下载满 100% 后停种的任务）。"""
        torrent_status = str(getattr(torrent, "status", "") or "").strip().lower()
        if torrent_status in ("seeding", "seed_pending"):
            return True
        if torrent_status == "stopped":
            percent_done = None
            for attr in ("percent_done", "percentDone"):
                try:
                    val = getattr(torrent, attr)
                    if val is not None:
                        percent_done = float(val)
                        break
                except (AttributeError, KeyError, TypeError, ValueError):
                    continue
            if percent_done is not None and percent_done >= 1.0:
                return True
            try:
                progress = getattr(torrent, "progress", None)
                if progress is not None and float(progress) >= 100.0:
                    return True
            except (AttributeError, KeyError, TypeError, ValueError):
                pass
        return False

    def get_completed_torrents(self, ids: Union[str, list] = None,
                               tags: Union[str, list] = None) -> Optional[List[Torrent]]:
        """
        获取已完成的种子列表（兼容停种但 percentDone >= 1.0 的任务）
        return 种子列表, 发生错误时返回None
        """
        if not self.trc:
            return None
        try:
            torrents, error = self.get_torrents(ids=ids, tags=tags)
            if error:
                return None
            return [torrent for torrent in (torrents or []) if self._is_torrent_completed(torrent)]
        except Exception as err:
            logger.error(f"获取已完成的种子列表出错：{str(err)}")
            return None

    def get_downloading_torrents(self, ids: Union[str, list] = None,
                                 tags: Union[str, list] = None) -> Optional[List[Torrent]]:
        """
        获取正在下载的种子列表
        return 种子列表, 发生错误时返回None
        """
        if not self.trc:
            return None
        try:
            torrents, error = self.get_torrents(ids=ids,
                                                status=["downloading", "download_pending"],
                                                tags=tags)
            return None if error else torrents or []
        except Exception as err:
            logger.error(f"获取正在下载的种子列表出错：{str(err)}")
            return None

    def set_torrent_tag(self, ids: str, tags: Optional[list], org_tags: list = None) -> bool:
        """
        设置种子标签（允许传空列表 [] 清空标签）；TR 默认会覆盖原有标签，如需追加需传入 org_tags
        """
        if not self.trc:
            return False
        if not ids or tags is None:
            return False
        try:
            merged_tags = list(
                dict.fromkeys(_normalize_tr_tags(org_tags) + _normalize_tr_tags(tags))
            )
            self.trc.change_torrent(labels=merged_tags, ids=ids)
            return True
        except Exception as err:
            logger.error(f"设置种子标签出错：{str(err)}")
            return False

    def get_torrent_tags(self, ids: str) -> List[str]:
        """
        获取所有种子标签
        """
        if not self.trc:
            return []
        try:
            torrents = self.trc.get_torrents(ids=ids, arguments=self._trarg)
            if len(torrents):
                torrent = torrents[0]
                return _normalize_tr_tags(getattr(torrent, "labels", None) or [])
        except Exception as err:
            logger.error(f"获取种子标签出错：{str(err)}")
            return []
        return []

    def add_torrent(self, content: Union[str, bytes],
                    is_paused: Optional[bool] = False,
                    download_dir: Optional[str] = None,
                    labels=None,
                    cookie=None) -> Optional[Torrent]:
        """
        添加下载任务，遇到瞬时连接异常时自动重连重试一次。

        :param content: 种子 URL 或文件内容
        :param is_paused: 添加后是否暂停
        :param download_dir: 下载路径
        :param labels: 标签列表
        :param cookie: 站点 Cookie 用于辅助下载种子
        :return: Torrent 对象，失败返回 None
        """
        if not self.trc and getattr(self, "_host", None) and getattr(self, "_port", None):
            self.reconnect()
        if not self.trc:
            return None
        for attempt in range(2):
            if not self.trc:
                return None
            try:
                return self.trc.add_torrent(torrent=content,
                                            download_dir=download_dir,
                                            paused=is_paused,
                                            labels=labels,
                                            cookies=cookie)
            except Exception as err:
                logger.error(f"添加种子出错：{str(err)}")
                if attempt == 0:
                    self.reconnect()
                    continue
                return None
        return None

    def add_torrent_with_status(
        self,
        content: Union[str, bytes],
        is_paused: Optional[bool] = False,
        download_dir: Optional[str] = None,
        labels: Optional[List[str]] = None,
        cookie: Optional[str] = None,
    ) -> Tuple[Optional[Torrent], bool]:
        """
        添加任务并保留 RPC 的重复标志，供宿主决定是否可以选集。

        SDK 的 add_torrent 会合并 torrent-added 与 torrent-duplicate，无法证明任务
        是本次创建。此处复用 SDK 传输以保留认证、超时和 409 会话重试，只单独解释添加响应。

        :param content: 种子 URL、磁力链接或文件字节内容
        :param is_paused: 新任务是否以暂停状态添加
        :param download_dir: 下载器保存目录，省略时使用默认目录
        :param labels: 新任务的标签列表
        :param cookie: 下载种子 URL 使用的站点 Cookie
        :return: 种子对象与是否已存在；未连接、请求失败或响应无效时返回 (None, False)
        """
        arguments = {
            key: value
            for key, value in {
                "download-dir": download_dir,
                "paused": is_paused,
                "labels": labels,
                "cookies": cookie,
            }.items()
            if value is not None
        }
        if isinstance(content, bytes) and not content.startswith(b"magnet:"):
            arguments["metainfo"] = base64.b64encode(content).decode("ascii")
        else:
            arguments["filename"] = content.decode("utf-8") if isinstance(content, bytes) else content
        if not self.trc and getattr(self, "_host", None) and getattr(self, "_port", None):
            self.reconnect()
        for attempt in range(2):
            if not self.trc:
                return None, False
            try:
                raw_response = self.trc._http_query({"method": "torrent-add", "arguments": arguments})
                response = json.loads(raw_response) if isinstance(raw_response, (str, bytes)) else raw_response
                if not isinstance(response, dict) or response.get("result") != "success":
                    raise ValueError(f"添加种子失败：{response.get('result') if isinstance(response, dict) else response}")
                for key, already_exists in (("torrent-added", False), ("torrent-duplicate", True)):
                    fields = (response.get("arguments") or {}).get(key)
                    if fields:
                        return Torrent(fields=fields), already_exists
                raise ValueError("添加种子响应缺少任务信息")
            except Exception as err:
                logger.error(f"添加种子出错：{str(err)}")
                if attempt == 0:
                    self.reconnect()
        return None, False

    def start_torrents(self, ids: Union[str, list]) -> bool:
        """
        启动种子
        """
        if not self.trc:
            return False
        try:
            self.trc.start_torrent(ids=ids)
            return True
        except Exception as err:
            logger.error(f"启动种子出错：{str(err)}")
            return False

    def stop_torrents(self, ids: Union[str, list]) -> bool:
        """
        停止种子
        """
        if not self.trc:
            return False
        try:
            self.trc.stop_torrent(ids=ids)
            return True
        except Exception as err:
            logger.error(f"停止种子出错：{str(err)}")
            return False

    def delete_torrents(self, delete_file: bool, ids: Union[str, list]) -> bool:
        """
        删除种子
        """
        if not self.trc:
            return False
        if not ids:
            return False
        try:
            self.trc.remove_torrent(delete_data=delete_file, ids=ids)
            return True
        except Exception as err:
            logger.error(f"删除种子出错：{str(err)}")
            return False

    def get_files(self, tid: str, retry: int = 1, interval: float = 0) -> Optional[List[File]]:
        """
        获取种子文件列表，可按次数与间隔等待暂停磁力的元数据。

        :param tid: 种子哈希
        :param retry: 最多查询次数，最少执行一次
        :param interval: 查询间隔秒数，0 表示立即重试
        :return: 文件列表；任务不存在、查询失败或始终无文件时返回 None
        """
        if not self.trc or not tid:
            return None
        retry_times = max(retry, 1)
        last_error = None
        for index in range(retry_times):
            try:
                torrent = self.trc.get_torrent(tid)
            except Exception as err:
                last_error = err
                torrent = None
            if torrent:
                try:
                    get_files = getattr(torrent, "get_files", None)
                    files = get_files() if callable(get_files) else torrent.files()
                    if files:
                        return files
                except Exception as err:
                    last_error = err
            if index < retry_times - 1 and interval:
                time.sleep(interval)
        if last_error:
            logger.error(f"获取种子文件列表出错：{str(last_error)}")
        return None

    def set_files(self, tid: str, file_ids: list) -> bool:
        """
        设置需要下载的文件列表；空列表拒绝提交，避免触发 Transmission RPC 全选语义
        """
        if not self.trc or not tid or not file_ids:
            return False
        try:
            self.trc.change_torrent(ids=tid, files_wanted=file_ids)
            return True
        except Exception as err:
            logger.error(f"设置下载文件状态出错：{str(err)}")
            return False

    def set_unwanted_files(self, tid: str, file_ids: list) -> bool:
        """
        设置不下载的文件列表；空列表直接无操作返回 True，避免触发 RPC files-unwanted=[] 全不选语义
        """
        if not self.trc or not tid:
            return False
        if not file_ids:
            return True
        try:
            self.trc.change_torrent(ids=tid, files_unwanted=file_ids)
            return True
        except Exception as err:
            logger.error(f"设置下载文件状态出错：{str(err)}")
            return False

    def transfer_info(self) -> Optional[SessionStats]:
        """
        获取传输信息
        """
        if not self.trc:
            return None
        try:
            return self.trc.session_stats()
        except Exception as err:
            logger.error(f"获取传输信息出错：{str(err)}")
            return None

    def set_speed_limit(self, download_limit: float = None, upload_limit: float = None) -> bool:
        """
        设置速度限制
        :param download_limit: 下载速度限制，单位KB/s；None 表示不修改该方向限速
        :param upload_limit: 上传速度限制，单位KB/s；None 表示不修改该方向限速
        """
        if not self.trc:
            return False
        try:
            session_kwargs = {}
            if download_limit is not None:
                dl_val = int(download_limit)
                session_kwargs["speed_limit_down"] = dl_val
                session_kwargs["speed_limit_down_enabled"] = dl_val > 0
            if upload_limit is not None:
                ul_val = int(upload_limit)
                session_kwargs["speed_limit_up"] = ul_val
                session_kwargs["speed_limit_up_enabled"] = ul_val > 0
            if not session_kwargs:
                return True
            self.trc.set_session(**session_kwargs)
            return True
        except Exception as err:
            logger.error(f"设置速度限制出错：{str(err)}")
            return False

    def get_speed_limit(self) -> Optional[Tuple[float, float]]:
        """
        获取TR速度
        :return: download_limit 下载速度 默认是0
                 upload_limit 上传速度   默认是0
        """
        if not self.trc:
            return None

        download_limit = 0
        upload_limit = 0
        try:
            session = self.trc.get_session()
            getter = getattr(session, "get", None)
            dl_enabled = getattr(session, "speed_limit_down_enabled", None)
            if dl_enabled is None and callable(getter):
                dl_enabled = getter("speed-limit-down-enabled")
            ul_enabled = getattr(session, "speed_limit_up_enabled", None)
            if ul_enabled is None and callable(getter):
                ul_enabled = getter("speed-limit-up-enabled")

            raw_dl = getattr(session, "speed_limit_down", None)
            if raw_dl is None and callable(getter):
                raw_dl = getter("speed-limit-down")
                if raw_dl is None:
                    raw_dl = getter("speed_limit_down")
            raw_ul = getattr(session, "speed_limit_up", None)
            if raw_ul is None and callable(getter):
                raw_ul = getter("speed-limit-up")
                if raw_ul is None:
                    raw_ul = getter("speed_limit_up")

            download_limit = 0 if dl_enabled is False else (raw_dl or 0)
            upload_limit = 0 if ul_enabled is False else (raw_ul or 0)
        except Exception as err:
            logger.error(f"获取速度限制出错：{str(err)}")

        return (
            download_limit,
            upload_limit
        )

    def recheck_torrents(self, ids: Union[str, list]) -> bool:
        """
        重新校验种子
        """
        if not self.trc:
            return False
        try:
            self.trc.verify_torrent(ids=ids)
            return True
        except Exception as err:
            logger.error(f"重新校验种子出错：{str(err)}")
            return False

    def change_torrent(self,
                       hash_string: str,
                       upload_limit=None,
                       download_limit=None,
                       ratio_limit=None,
                       seeding_time_limit=None) -> bool:
        """
        设置种子
        :param hash_string: ID
        :param upload_limit: 上传限速 Kb/s
        :param download_limit: 下载限速 Kb/s
        :param ratio_limit: 分享率限制
        :param seeding_time_limit: 做种时间限制
        :return: bool
        """
        if not hash_string:
            return False
        change_kwargs = {"ids": hash_string}
        if upload_limit is not None:
            change_kwargs["uploadLimited"] = bool(upload_limit)
            change_kwargs["uploadLimit"] = int(upload_limit)
        if download_limit is not None:
            change_kwargs["downloadLimited"] = bool(download_limit)
            change_kwargs["downloadLimit"] = int(download_limit)
        if ratio_limit is not None:
            change_kwargs["seedRatioMode"] = 1 if ratio_limit else 2
            change_kwargs["seedRatioLimit"] = round(float(ratio_limit), 2) if ratio_limit else 0
        if seeding_time_limit is not None:
            change_kwargs["seedIdleMode"] = 1 if seeding_time_limit else 2
            change_kwargs["seedIdleLimit"] = int(seeding_time_limit) if seeding_time_limit else 0
        try:
            self.trc.change_torrent(**change_kwargs)
            return True
        except Exception as err:
            logger.error(f"设置种子出错：{str(err)}")
            return False

    def set_torrent_location(self, hash_string: str, location: str) -> bool:
        """
        修改种子保存目录。
        :param hash_string: 种子Hash
        :param location: 新保存目录
        :return: 是否修改成功
        """
        if not self.trc or not hash_string or not location:
            return False
        try:
            move_torrent_data = getattr(self.trc, "move_torrent_data", None)
            if callable(move_torrent_data):
                move_torrent_data(ids=hash_string, location=location)
            else:
                self.trc.change_torrent(ids=hash_string, download_dir=location)
            return True
        except Exception as err:
            logger.error(f"设置种子保存目录出错：{str(err)}")
            return False

    def update_tracker(self, hash_string: str, tracker_list: list = None) -> bool:
        """
        tr4.0及以上弃用直接设置tracker 共用change方法；transmission-rpc 要求二维 List[List[str]]
        https://github.com/trim21/transmission-rpc/blob/8eb82629492a0eeb0bb565f82c872bf9ccdcb313/transmission_rpc/client.py#L654
        """
        if not self.trc:
            return False
        try:
            normalized_tiers: Optional[List[List[str]]] = None
            if tracker_list is not None:
                normalized_tiers = []
                for entry in tracker_list:
                    if isinstance(entry, (list, tuple)):
                        tier = [str(u).strip() for u in entry if str(u).strip()]
                        if tier:
                            normalized_tiers.append(tier)
                    elif entry and str(entry).strip():
                        normalized_tiers.append([str(entry).strip()])
            self.trc.change_torrent(ids=hash_string,
                                    tracker_list=normalized_tiers)
            return True
        except Exception as err:
            logger.error(f"修改tracker出错：{str(err)}")
            return False

    def get_trackers(self, hash_string: str) -> Optional[List[str]]:
        """
        获取种子Tracker列表（兼容 TR 4.0+ tracker_list 与 TR < 4.0 trackers 对象/字典）。
        :param hash_string: 种子Hash
        :return: Tracker URL列表
        """
        if not self.trc or not hash_string:
            return None
        try:
            torrents = self.trc.get_torrents(ids=hash_string, arguments=self._trarg)
            if not torrents:
                return []
            torrent = torrents[0]
            tracker_list = []
            for attr in ("tracker_list", "trackerList"):
                try:
                    val = getattr(torrent, attr, None)
                    if val:
                        tracker_list = list(val)
                        break
                except KeyError:
                    continue
            if tracker_list:
                result: List[str] = []
                for item in tracker_list:
                    if isinstance(item, (list, tuple)):
                        result.extend(str(u).strip() for u in item if str(u).strip())
                    elif item and str(item).strip():
                        result.append(str(item).strip())
                return result
            try:
                trackers = getattr(torrent, "trackers", None) or []
            except KeyError:
                trackers = []
            result = []
            for tracker in trackers:
                if isinstance(tracker, dict):
                    announce = tracker.get("announce")
                else:
                    announce = getattr(tracker, "announce", None)
                if announce:
                    result.append(str(announce))
            return result
        except Exception as err:
            logger.error(f"获取tracker出错：{str(err)}")
            return None

    def get_session(self) -> Optional[Session]:
        """
        获取Transmission当前的会话信息和配置设置
        :return dict
        """
        if not self.trc:
            return None
        try:
            return self.trc.get_session()
        except Exception as err:
            logger.error(f"获取session出错：{str(err)}")
            return None

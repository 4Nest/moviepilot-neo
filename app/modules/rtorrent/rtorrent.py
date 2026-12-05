import http.client
import shutil
import socket
import threading
import time
import traceback
import xmlrpc.client
from pathlib import Path
from typing import Callable, Optional, Union, Tuple, List, Dict
from urllib.parse import quote, urlparse

from app.log import logger


def _escape_rtorrent_arg(value: str) -> str:
    """转义 rTorrent 命令双引号参数，防止命令注入。"""
    cleaned = str(value).replace("\x00", "").replace("\r", "").replace("\n", "")
    return cleaned.replace("\\", "\\\\").replace('"', '\\"')


def _to_rpc_hash(tid: str) -> str:
    """rTorrent XML-RPC 单任务调用要求大写 40 位 InfoHash。"""
    return str(tid).strip().upper()


def _to_public_hash(tid: Optional[str]) -> str:
    """对外统一返回小写 InfoHash，与 MoviePilot DB / 下载链一致。"""
    return str(tid or "").strip().lower()


def _is_safe_delete_target(target_path: Path) -> bool:
    """防御误删根目录或浅层系统根路径。"""
    try:
        resolved = target_path.resolve()
    except OSError:
        resolved = target_path
    if resolved == resolved.parent:
        return False
    if len(resolved.parts) <= 2:
        return False
    return True


class _TimeoutTransport(xmlrpc.client.Transport):
    """带连接超时控制的 HTTP XML-RPC Transport。"""

    def __init__(self, timeout: float = 60.0, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._timeout = timeout

    def make_connection(self, host):
        chost, extra_headers, x509 = self.get_host_info(host)
        self._extra_headers = extra_headers
        self._connection = host, http.client.HTTPConnection(chost, timeout=self._timeout)
        return self._connection[1]


class _SafeTimeoutTransport(xmlrpc.client.SafeTransport):
    """带连接超时控制的 HTTPS XML-RPC Transport。"""

    def __init__(self, timeout: float = 60.0, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self._timeout = timeout

    def make_connection(self, host):
        chost, extra_headers, x509 = self.get_host_info(host)
        self._extra_headers = extra_headers
        self._connection = host, http.client.HTTPSConnection(
            chost, timeout=self._timeout, **(x509 or {})
        )
        return self._connection[1]


class SCGITransport(xmlrpc.client.Transport):
    """
    通过SCGI协议与rTorrent通信的Transport
    """

    def single_request(self, host, handler, request_body, verbose=False):
        # 建立socket连接
        parsed = urlparse(f"scgi://{host}")
        sock = socket.create_connection(
            (parsed.hostname, parsed.port or 5000), timeout=60
        )
        try:
            # 构造SCGI请求头
            headers = (
                f"CONTENT_LENGTH\x00{len(request_body)}\x00"
                f"SCGI\x001\x00"
                f"REQUEST_METHOD\x00POST\x00"
                f"REQUEST_URI\x00/RPC2\x00"
            )
            # netstring格式: "len:headers,"
            netstring = f"{len(headers)}:{headers},".encode()
            # 发送请求
            sock.sendall(netstring + request_body)
            # 读取响应
            response = b""
            while True:
                chunk = sock.recv(4096)
                if not chunk:
                    break
                response += chunk
        finally:
            sock.close()

        # 跳过HTTP响应头
        header_end = response.find(b"\r\n\r\n")
        if header_end != -1:
            response = response[header_end + 4 :]

        # 解析XML-RPC响应
        return self.parse_response(self._build_response(response))

    @staticmethod
    def _build_response(data: bytes):
        """
        构造类文件对象用于parse_response
        """
        import io
        import http.client

        class _FakeSocket(io.BytesIO):
            def makefile(self, *args, **kwargs):
                return self

        raw = b"HTTP/1.0 200 OK\r\nContent-Type: text/xml\r\n\r\n" + data
        response = http.client.HTTPResponse(_FakeSocket(raw))  # noqa
        response.begin()
        return response


class Rtorrent:
    """
    rTorrent下载器
    """

    def __init__(
        self,
        host: Optional[str] = None,
        port: Optional[int] = None,
        username: Optional[str] = None,
        password: Optional[str] = None,
        **kwargs,
    ):
        self._proxy = None
        self._lock = threading.RLock()
        if host and port:
            self._host = f"{host}:{port}"
        elif host:
            self._host = host
        else:
            logger.error("rTorrent配置不完整！")
            return
        self._username = username
        self._password = password
        self._proxy = self.__login_rtorrent()

    def _get_lock(self) -> threading.RLock:
        """获取线程锁，兼容绕过 __init__ 构造的实例。"""
        lock = getattr(self, "_lock", None)
        if lock is None:
            lock = threading.RLock()
            self._lock = lock
        return lock

    def __login_rtorrent(self) -> Optional[xmlrpc.client.ServerProxy]:
        """
        连接rTorrent
        """
        if not self._host:
            return None
        try:
            url = self._host
            if url.startswith("scgi://"):
                # SCGI直连模式
                logger.info(f"正在通过SCGI连接 rTorrent：{url}")
                proxy = xmlrpc.client.ServerProxy(url, transport=SCGITransport())
            else:
                # HTTP模式 (通过nginx/ruTorrent代理)
                if not url.startswith("http"):
                    url = f"http://{url}"
                parsed = urlparse(url)
                # 注入认证信息到URL（URL 编码账密，防止特殊字符破坏 host 解析）
                if self._username and self._password:
                    hostname = (
                        f"[{parsed.hostname}]"
                        if parsed.hostname and ":" in parsed.hostname
                        else (parsed.hostname or "")
                    )
                    encoded_user = quote(str(self._username), safe="")
                    encoded_pass = quote(str(self._password), safe="")
                    url = f"{parsed.scheme}://{encoded_user}:{encoded_pass}@{hostname}"
                    if parsed.port:
                        url += f":{parsed.port}"
                    url += parsed.path or "/RPC2"
                logger.info(
                    f"正在通过HTTP连接 rTorrent：{url.split('@')[-1] if '@' in url else url}"
                )
                transport = (
                    _SafeTimeoutTransport(timeout=60.0)
                    if parsed.scheme == "https"
                    else _TimeoutTransport(timeout=60.0)
                )
                proxy = xmlrpc.client.ServerProxy(url, transport=transport)

            # 测试连接
            proxy.system.client_version()
            return proxy
        except Exception as err:
            stack_trace = "".join(
                traceback.format_exception(None, err, err.__traceback__)
            )[:2000]
            logger.error(f"rTorrent 连接出错：{str(err)}\n{stack_trace}")
            return None

    def is_inactive(self) -> bool:
        """
        判断是否需要重连（包含轻量探活，检测运行期连接失效）
        """
        if not getattr(self, "_host", None):
            return False
        if not self._proxy:
            return True
        try:
            with self._get_lock():
                self._proxy.system.client_version()
            return False
        except Exception as err:
            logger.warning(f"rTorrent 探活失败，标记连接失效：{err}")
            self._proxy = None
            return True

    def reconnect(self):
        """
        重连
        """
        with self._get_lock():
            self._proxy = self.__login_rtorrent()

    def get_torrents(
        self,
        ids: Optional[Union[str, list]] = None,
        status: Optional[str] = None,
        tags: Optional[Union[str, list]] = None,
    ) -> Tuple[List[Dict], bool]:
        """
        获取种子列表（对外统一小写 hash，支持 ids/status/tags 过滤）
        :return: 种子列表, 是否发生异常
        """
        if not self._proxy:
            return [], True
        try:
            # 使用d.multicall2获取种子列表
            fields = [
                "d.hash=",
                "d.name=",
                "d.size_bytes=",
                "d.completed_bytes=",
                "d.down.rate=",
                "d.up.rate=",
                "d.state=",
                "d.complete=",
                "d.directory=",
                "d.custom1=",
                "d.is_active=",
                "d.is_open=",
                "d.ratio=",
                "d.base_path=",
            ]
            # 获取所有种子
            with self._get_lock():
                results = self._proxy.d.multicall2("", "main", *fields)
            torrents = []
            status_norm = str(status).strip().lower() if status else None
            for r in results:
                torrent = {
                    "hash": _to_public_hash(r[0]),
                    "name": r[1],
                    "total_size": r[2],
                    "completed": r[3],
                    "dlspeed": r[4],
                    "upspeed": r[5],
                    "state": r[6],  # 0=stopped, 1=started
                    "complete": r[7],  # 0=incomplete, 1=complete
                    "save_path": r[8],
                    "tags": r[9] or "",  # d.custom1 用于标签
                    "is_active": r[10],
                    "is_open": r[11],
                    "ratio": int(r[12]) / 1000.0 if r[12] else 0,
                    "content_path": r[13],  # base_path 即完整内容路径
                }
                # 计算进度
                if torrent["total_size"] > 0:
                    torrent["progress"] = (
                        torrent["completed"] / torrent["total_size"] * 100
                    )
                else:
                    torrent["progress"] = 0

                # 状态过滤
                if status_norm:
                    if status_norm == "downloading" and not (
                        torrent["complete"] == 0 and torrent["state"] == 1
                    ):
                        continue
                    if status_norm in ("completed", "seeding") and torrent["complete"] != 1:
                        continue
                    if status_norm in ("paused", "stopped") and torrent["state"] != 0:
                        continue

                # ID过滤（大小写不敏感）
                if ids:
                    if isinstance(ids, str):
                        ids_list = [_to_public_hash(ids)]
                    else:
                        ids_list = [_to_public_hash(i) for i in ids]
                    if torrent["hash"] not in ids_list:
                        continue

                # 标签过滤
                if tags:
                    torrent_tags = [
                        t.strip() for t in torrent["tags"].split(",") if t.strip()
                    ]
                    if isinstance(tags, str):
                        tags_list = [t.strip() for t in tags.split(",") if t.strip()]
                    else:
                        tags_list = [str(t).strip() for t in tags if str(t).strip()]
                    if tags_list and not set(tags_list).issubset(set(torrent_tags)):
                        continue

                torrents.append(torrent)
            return torrents, False
        except Exception as err:
            logger.error(f"获取种子列表出错：{str(err)}")
            return [], True

    def get_completed_torrents(
        self, ids: Union[str, list] = None, tags: Union[str, list] = None
    ) -> Optional[List[Dict]]:
        """
        获取已完成的种子
        """
        if not self._proxy:
            return None
        torrents, error = self.get_torrents(ids=ids, tags=tags)
        if error:
            return None
        return [t for t in torrents if t.get("complete") == 1]

    def get_downloading_torrents(
        self, ids: Union[str, list] = None, tags: Union[str, list] = None
    ) -> Optional[List[Dict]]:
        """
        获取正在下载的种子（排除已暂停任务）
        """
        if not self._proxy:
            return None
        torrents, error = self.get_torrents(ids=ids, tags=tags)
        if error:
            return None
        return [t for t in torrents if t.get("complete") == 0 and t.get("state") == 1]

    def add_torrent(
        self,
        content: Union[str, bytes],
        is_paused: Optional[bool] = False,
        download_dir: Optional[str] = None,
        tags: Optional[List[str]] = None,
        cookie: Optional[str] = None,
        **kwargs,
    ) -> bool:
        """
        添加种子
        :param content: 种子内容（bytes）或磁力链接/URL（str）
        :param is_paused: 添加后暂停
        :param download_dir: 下载路径
        :param tags: 标签列表
        :param cookie: Cookie
        :return: bool
        """
        if not self._proxy or not content:
            return False
        try:
            # 构造命令参数（转义引号和反斜杠防止命令注入）
            commands = []
            if download_dir:
                escaped_dir = _escape_rtorrent_arg(download_dir)
                commands.append(f'd.directory.set="{escaped_dir}"')
            if tags:
                cleaned_tags = [str(t).strip() for t in tags if str(t).strip()]
                if cleaned_tags:
                    escaped_tags = _escape_rtorrent_arg(",".join(cleaned_tags))
                    commands.append(f'd.custom1.set="{escaped_tags}"')

            with self._get_lock():
                if isinstance(content, bytes):
                    # 检查是否为磁力链接（bytes形式）
                    if content.startswith(b"magnet:"):
                        content = content.decode("utf-8", errors="replace")
                    else:
                        # 种子文件内容，使用load.raw
                        raw = xmlrpc.client.Binary(content)
                        if is_paused:
                            self._proxy.load.raw("", raw, *commands)
                        else:
                            self._proxy.load.raw_start("", raw, *commands)
                        return True

                # URL或磁力链接
                if is_paused:
                    self._proxy.load.normal("", content, *commands)
                else:
                    self._proxy.load.start("", content, *commands)
                return True
        except Exception as err:
            logger.error(f"添加种子出错：{str(err)}")
            return False

    def start_torrents(self, ids: Union[str, list]) -> bool:
        """
        启动种子
        """
        if not self._proxy:
            return False
        try:
            if isinstance(ids, str):
                ids = [ids]
            with self._get_lock():
                for tid in ids:
                    self._proxy.d.start(_to_rpc_hash(tid))
            return True
        except Exception as err:
            logger.error(f"启动种子出错：{str(err)}")
            return False

    def stop_torrents(self, ids: Union[str, list]) -> bool:
        """
        停止种子
        """
        if not self._proxy:
            return False
        try:
            if isinstance(ids, str):
                ids = [ids]
            with self._get_lock():
                for tid in ids:
                    self._proxy.d.stop(_to_rpc_hash(tid))
            return True
        except Exception as err:
            logger.error(f"停止种子出错：{str(err)}")
            return False

    def delete_torrents(
        self,
        delete_file: bool,
        ids: Union[str, list],
        path_mapper: Optional[Callable[[str], str]] = None,
    ) -> bool:
        """
        删除种子（删除文件时经 path_mapper 映射路径、防误删根目录且绝不二次 d.erase）
        """
        if not self._proxy:
            return False
        if not ids:
            return False
        try:
            if isinstance(ids, str):
                ids = [ids]
            for tid in ids:
                rpc_tid = _to_rpc_hash(tid)
                base_path = None
                with self._get_lock():
                    if delete_file:
                        try:
                            base_path = self._proxy.d.base_path(rpc_tid)
                        except Exception as e:
                            logger.warning(f"获取种子 {rpc_tid} 路径出错：{str(e)}")
                    self._proxy.d.erase(rpc_tid)
                if delete_file and base_path:
                    try:
                        mapped_path = path_mapper(base_path) if callable(path_mapper) else base_path
                        if mapped_path:
                            path = Path(mapped_path)
                            if not _is_safe_delete_target(path):
                                logger.warning(f"拒绝删除不安全路径：{path}")
                            elif path.is_dir():
                                shutil.rmtree(str(path), ignore_errors=True)
                            elif path.is_file():
                                path.unlink(missing_ok=True)
                    except Exception as e:
                        logger.warning(f"删除种子文件出错（任务已移除）：{str(e)}")
            return True
        except Exception as err:
            logger.error(f"删除种子出错：{str(err)}")
            return False

    def get_files(self, tid: str) -> Optional[List[Dict]]:
        """
        获取种子文件列表
        """
        if not self._proxy:
            return None
        if not tid:
            return None
        try:
            rpc_tid = _to_rpc_hash(tid)
            with self._get_lock():
                files = self._proxy.f.multicall(
                    rpc_tid,
                    "",
                    "f.path=",
                    "f.size_bytes=",
                    "f.priority=",
                    "f.completed_chunks=",
                    "f.size_chunks=",
                )
            result = []
            for idx, f in enumerate(files):
                result.append(
                    {
                        "id": idx,
                        "name": f[0],
                        "size": f[1],
                        "priority": f[2],
                        "progress": int(f[3]) / int(f[4]) * 100 if int(f[4]) > 0 else 0,
                    }
                )
            return result
        except Exception as err:
            logger.error(f"获取种子文件列表出错：{str(err)}")
            return None

    def set_files(
        self, torrent_hash: str = None, file_ids: list = None, priority: int = 0
    ) -> bool:
        """
        设置下载文件的优先级，priority为0为不下载，priority为1为普通
        """
        if not self._proxy:
            return False
        if not torrent_hash or not file_ids:
            return False
        try:
            rpc_tid = _to_rpc_hash(torrent_hash)
            with self._get_lock():
                for file_id in file_ids:
                    self._proxy.f.priority.set(f"{rpc_tid}:f{file_id}", priority)
                # 更新种子优先级
                self._proxy.d.update_priorities(rpc_tid)
            return True
        except Exception as err:
            logger.error(f"设置种子文件状态出错：{str(err)}")
            return False

    def set_torrents_tag(
        self, ids: Union[str, list], tags: List[str], overwrite: bool = False
    ) -> bool:
        """
        设置种子标签（使用d.custom1）
        :param ids: 种子Hash
        :param tags: 标签列表
        :param overwrite: 是否覆盖现有标签，默认为合并
        """
        if not self._proxy:
            return False
        if not ids:
            return False
        try:
            if isinstance(ids, str):
                ids = [ids]
            cleaned_tags = [str(t).strip() for t in (tags or []) if str(t).strip()]
            with self._get_lock():
                for tid in ids:
                    rpc_tid = _to_rpc_hash(tid)
                    if overwrite:
                        # 直接覆盖标签
                        self._proxy.d.custom1.set(rpc_tid, ",".join(cleaned_tags))
                    else:
                        # 获取现有标签
                        existing = self._proxy.d.custom1(rpc_tid)
                        existing_tags = (
                            [t.strip() for t in existing.split(",") if t.strip()]
                            if existing
                            else []
                        )
                        # 合并标签
                        merged = list(dict.fromkeys(existing_tags + cleaned_tags))
                        self._proxy.d.custom1.set(rpc_tid, ",".join(merged))
            return True
        except Exception as err:
            logger.error(f"设置种子Tag出错：{str(err)}")
            return False

    def remove_torrents_tag(self, ids: Union[str, list], tag: Union[str, list]) -> bool:
        """
        移除种子标签
        """
        if not self._proxy:
            return False
        if not ids:
            return False
        try:
            if isinstance(ids, str):
                ids = [ids]
            if isinstance(tag, str):
                tag = [tag]
            with self._get_lock():
                for tid in ids:
                    rpc_tid = _to_rpc_hash(tid)
                    existing = self._proxy.d.custom1(rpc_tid)
                    existing_tags = (
                        [t.strip() for t in existing.split(",") if t.strip()]
                        if existing
                        else []
                    )
                    new_tags = [t for t in existing_tags if t not in tag]
                    self._proxy.d.custom1.set(rpc_tid, ",".join(new_tags))
            return True
        except Exception as err:
            logger.error(f"移除种子Tag出错：{str(err)}")
            return False

    def get_torrent_tags(self, ids: str) -> List[str]:
        """
        获取种子标签
        """
        if not self._proxy or not ids:
            return []
        try:
            rpc_tid = _to_rpc_hash(ids)
            with self._get_lock():
                existing = self._proxy.d.custom1(rpc_tid)
            return (
                [t.strip() for t in existing.split(",") if t.strip()]
                if existing
                else []
            )
        except Exception as err:
            logger.error(f"获取种子标签出错：{str(err)}")
            return []

    def get_torrent_id_by_tag(
        self, tags: Union[str, list], status: Optional[str] = None
    ) -> Optional[str]:
        """
        通过标签多次尝试获取刚添加的种子ID，并移除标签
        """
        if isinstance(tags, str):
            tags = [tags]
        torrent_id = None
        for _ in range(1, 10):
            time.sleep(3)
            torrents, error = self.get_torrents(tags=tags)
            if not error and torrents:
                torrent_id = _to_public_hash(torrents[0].get("hash"))
                # 移除查找标签
                for tag in tags:
                    self.remove_torrents_tag(ids=torrent_id, tag=[tag])
                break
        return torrent_id

    @staticmethod
    def __build_throttle_name(torrent_hash: str) -> str:
        """
        生成单任务限速组名称。
        """
        return f"mp_{torrent_hash.lower()[:16]}"

    def change_torrent(
            self,
            hash_string: str,
            upload_limit: Optional[float] = None,
            download_limit: Optional[float] = None,
    ) -> bool:
        """
        修改单个种子的上传和下载限速。
        :param hash_string: 种子Hash
        :param upload_limit: 上传限速，单位 KB/s，0 表示不限速
        :param download_limit: 下载限速，单位 KB/s，0 表示不限速
        :return: 是否修改成功
        """
        if not self._proxy or not hash_string:
            return False
        try:
            rpc_tid = _to_rpc_hash(hash_string)
            throttle_name = self.__build_throttle_name(hash_string)
            with self._get_lock():
                if download_limit is not None:
                    self._proxy.throttle.down.max.set(
                        throttle_name,
                        int(float(download_limit) * 1024),
                    )
                if upload_limit is not None:
                    self._proxy.throttle.up.max.set(
                        throttle_name,
                        int(float(upload_limit) * 1024),
                    )
                self._proxy.d.throttle_name.set(rpc_tid, throttle_name)
            return True
        except Exception as err:
            logger.error(f"设置种子限速出错：{str(err)}")
            return False

    def set_torrent_location(self, hash_string: str, location: str) -> bool:
        """
        修改种子保存目录。
        :param hash_string: 种子Hash
        :param location: 新保存目录
        :return: 是否修改成功
        """
        if not self._proxy or not hash_string or not location:
            return False
        try:
            rpc_tid = _to_rpc_hash(hash_string)
            with self._get_lock():
                self._proxy.d.directory.set(rpc_tid, location)
            return True
        except Exception as err:
            logger.error(f"设置种子保存目录出错：{str(err)}")
            return False

    def transfer_info(self) -> Optional[Dict]:
        """
        获取传输信息
        """
        if not self._proxy:
            return None
        try:
            with self._get_lock():
                return {
                    "dl_info_speed": self._proxy.throttle.global_down.rate(),
                    "up_info_speed": self._proxy.throttle.global_up.rate(),
                    "dl_info_data": self._proxy.throttle.global_down.total(),
                    "up_info_data": self._proxy.throttle.global_up.total(),
                }
        except Exception as err:
            logger.error(f"获取传输信息出错：{str(err)}")
            return None

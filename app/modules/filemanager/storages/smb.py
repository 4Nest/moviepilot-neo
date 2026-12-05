import errno
import ntpath
import stat
import threading
import time
from collections import OrderedDict
from collections.abc import Callable
from pathlib import Path
from typing import Any, List, Optional, TypeVar, Union

import smbclient
from smbclient import ClientConfig, delete_session, register_session, reset_connection_cache
from smbprotocol.exceptions import (
    SMBAuthenticationError,
    SMBConnectionClosed,
    SMBException,
    SMBResponseException,
)
from smbprotocol.header import NtStatus

from app import schemas
from app.core.config import settings, global_vars
from app.log import logger
from app.modules.filemanager import StorageBase
from app.modules.filemanager.storages import StorageQueryError, transfer_process
from app.schemas.types import StorageSchema
from app.utils.singleton import WeakSingleton

# 初始化和失效会话替换共用可重入锁，读操作重试可以再次检查连接。
lock = threading.RLock()
_MAX_FOLDER_LOCKS = 4096
_folder_locks: OrderedDict[str, threading.Lock] = OrderedDict()
_folder_locks_guard = threading.Lock()
SMBResult = TypeVar("SMBResult")


def _get_smb_folder_lock(path_key: str) -> threading.Lock:
    """
    获取按标准化路径隔离的目录创建锁，避免多线程并发 get_folder 撞 FileExistsError。
    """
    with _folder_locks_guard:
        folder_lock = _folder_locks.get(path_key)
        if folder_lock is not None:
            _folder_locks.move_to_end(path_key)
            return folder_lock
        while len(_folder_locks) >= _MAX_FOLDER_LOCKS:
            for key, existing in list(_folder_locks.items()):
                if not existing.locked():
                    _folder_locks.pop(key, None)
                    break
            else:
                break
        folder_lock = threading.Lock()
        _folder_locks[path_key] = folder_lock
        return folder_lock


class SMBConnectionError(Exception):
    """
    SMB 连接错误
    """

    pass


class SMB(StorageBase, metaclass=WeakSingleton):
    """
    SMB网络挂载存储相关操作 - 使用 smbclient 高级接口
    """

    # 存储类型
    schema = StorageSchema.SMB

    # 支持的整理方式
    transtype = {
        "move": "移动",
        "copy": "复制",
        "link": "硬链接",
    }

    # 文件块大小，默认10MB
    chunk_size = 10 * 1024 * 1024

    # 重连失败后等待 30 秒，避免整理队列对故障服务器连续认证。
    reconnect_interval = 30
    # 每次重建都推进代数，旧请求的迟到异常不能再次清除新连接。
    _connection_generation = 0

    def __init__(self):
        super().__init__()
        self._connected = False
        self._server_path = None
        self._host = None
        self._username = None
        self._password = None
        self._port = 445
        self._reconnect_after = 0.0

        with lock:
            self._init_connection()

    def _init_connection(self):
        """
        在连接锁内按当前配置建立连接，失败后延迟下一次自动重连。
        """
        self._connection_generation += 1
        self._connected = False
        self._server_path = None
        session_registered = False
        try:
            conf = self.get_conf()
            if not conf:
                return

            self._host = conf.get("host")
            self._username = conf.get("username")
            self._password = conf.get("password")
            domain = conf.get("domain", "")
            share = conf.get("share", "")
            port = conf.get("port", 445)
            self._port = port

            if not all([self._host, share]):
                logger.error("【SMB】缺少必要的连接参数：host 和 share")
                return

            # 构建服务器路径
            self._server_path = f"\\\\{self._host}\\{share}"

            # 配置全局客户端设置
            ClientConfig(
                username=self._username,
                password=self._password,
                domain=domain if domain else None,
                connection_timeout=60,
                port=port,
                auth_protocol="negotiate",  # 使用协商认证
                require_secure_negotiate=False,  # 匿名访问时可能需要关闭安全协商
            )

            # 注册会话以启用连接池
            register_session(
                self._host,
                username=self._username,
                password=self._password,
                port=port,
                encrypt=False,  # 根据需要启用加密
                connection_timeout=60,
            )
            session_registered = True

            # 测试连接
            self._test_connection()

            self._connected = True
            # 判断是否为匿名访问
            if self._is_anonymous_access():
                logger.info(f"【SMB】匿名连接成功：{self._server_path}")
            else:
                logger.info(
                    f"【SMB】认证连接成功：{self._server_path} (用户：{self._username})"
                )

        except Exception as e:
            logger.error(f"【SMB】连接初始化失败：{e}")
            self._connected = False
            if session_registered and self._host:
                try:
                    delete_session(self._host, port=self._port, timeout=5)
                except Exception as cleanup_err:
                    logger.debug(f"【SMB】清理失败测试会话出错：{cleanup_err}")
        finally:
            self._reconnect_after = (
                0.0 if self._connected else time.monotonic() + self.reconnect_interval
            )

    def _test_connection(self):
        """
        测试SMB连接
        """
        try:
            # 尝试列出根目录来测试连接
            smbclient.listdir(self._server_path)
        except SMBAuthenticationError as e:
            raise SMBConnectionError(f"SMB认证失败：{e}") from e
        except SMBResponseException as e:
            raise SMBConnectionError(f"SMB响应错误：{e}") from e
        except SMBException as e:
            raise SMBConnectionError(f"SMB连接错误：{e}") from e
        except Exception as e:
            raise SMBConnectionError(f"连接测试失败：{e}") from e

    def _is_anonymous_access(self) -> bool:
        """
        检查是否为匿名访问
        """
        return not self._username and not self._password

    def _check_connection(self):
        """
        连接失效时串行替换当前主机的会话，失败后按退避时间再试。

        :raises SMBConnectionError: 未配置共享、处于退避期或重连失败
        """
        with lock:
            if (not self._connected and self._server_path
                    and time.monotonic() >= self._reconnect_after):
                try:
                    # SDK 可能仍缓存 transport.connected 为真的失效会话，直接注册会复用它。
                    delete_session(self._host, port=self._port, timeout=5)
                except Exception as err:
                    # SDK 先移除缓存再关闭连接；关闭失败也应继续创建新会话。
                    logger.debug(f"【SMB】关闭失效会话失败：{err}")
                self._init_connection()
            if not self._connected or not self._server_path:
                raise SMBConnectionError("【SMB】连接未建立或已断开，请检查配置！")

    @staticmethod
    def _is_connection_error(error: Exception) -> bool:
        """
        识别网络、会话失效与 credits 耗尽，保留缺失、权限和空间错误。

        :param error: SDK 原始异常或连接探测包装的异常
        :return: 是否需要丢弃缓存会话后重连
        """
        if isinstance(error, SMBConnectionError) and isinstance(error.__cause__, Exception):
            return SMB._is_connection_error(error.__cause__)
        if isinstance(error, (ConnectionError, TimeoutError, SMBConnectionClosed)):
            return True
        if isinstance(error, OSError) and error.errno in (
                errno.ECONNRESET, errno.ECONNABORTED, errno.ENOTCONN, errno.EPIPE,
                errno.ETIMEDOUT, errno.EHOSTUNREACH, errno.ENETUNREACH, errno.ENETDOWN,
        ):
            return True
        status = getattr(error, "ntstatus", None) or getattr(error, "status", None)
        if status in (
                NtStatus.STATUS_NETWORK_NAME_DELETED, NtStatus.STATUS_USER_SESSION_DELETED,
                NtStatus.STATUS_IO_TIMEOUT,
        ):
            return True
        message = str(error)
        return isinstance(error, SMBException) and (
            ("credits but only" in message and "credits are available" in message)
            or (message.startswith("Connection timeout of ")
                and "response from the server" in message)
        )

    def _call_smb(
            self, operation: Callable[..., SMBResult], *args: Any,
            retry: bool = False, **kwargs: Any,
    ) -> SMBResult:
        """
        记录 SDK 连接故障，仅对可安全重放的查询重连并重试一次。

        写操作及已打开句柄的读写失败只失效当前连接，由后续操作恢复，避免重复副作用。
        """
        with lock:
            generation = self._connection_generation
        try:
            return operation(*args, **kwargs)
        except Exception as err:
            if not self._is_connection_error(err):
                raise
            with lock:
                if generation == self._connection_generation:
                    self._connected = False
                    if not retry:
                        self._reconnect_after = time.monotonic() + self.reconnect_interval
            if not retry:
                raise
            self._check_connection()
            return self._call_smb(operation, *args, **kwargs)

    def _normalize_path(self, path: Union[str, Path]) -> str:
        """
        标准化路径格式为 SMB 路径，拒绝 `..` 目录穿越并消除尾随分隔符。
        """
        if not self._server_path:
            raise SMBConnectionError("【SMB】连接未建立或已断开，请检查配置！")
        raw = str(path or "").replace("\\", "/")
        raw_parts = raw.split("/")
        if any(part == ".." for part in raw_parts):
            raise ValueError(f"【SMB】非法路径，不允许包含上级目录引用：{path}")
        clean_parts = [part for part in raw_parts if part and part != "."]
        if not clean_parts:
            return self._server_path
        return f"{self._server_path}\\{'\\'.join(clean_parts)}"

    def _is_share_root(self, smb_path: str) -> bool:
        """
        判断规范化后的 SMB 路径是否指向共享根目录。
        """
        if not smb_path or not self._server_path:
            return True
        return smb_path.rstrip("\\").casefold() == self._server_path.rstrip("\\").casefold()

    def _create_fileitem(
        self, stat_result, file_path: str, name: str
    ) -> schemas.FileItem:
        """
        创建文件项；无法确认类型时直接抛出异常，不伪造 `type="file"`。
        """
        st_mode = getattr(stat_result, "st_mode", None)
        if isinstance(st_mode, int) and st_mode > 0:
            is_directory = stat.S_ISDIR(st_mode)
        else:
            is_directory = self._call_smb(smbclient.path.isdir, file_path, retry=True)

        # 处理路径
        relative_path = file_path.replace(self._server_path, "").replace("\\", "/")
        if not relative_path.startswith("/"):
            relative_path = "/" + relative_path

        if is_directory and not relative_path.endswith("/"):
            relative_path += "/"

        # 获取时间戳
        try:
            modify_time = int(stat_result.st_mtime)
        except (AttributeError, TypeError):
            modify_time = int(time.time())

        if is_directory:
            return schemas.FileItem(
                storage=self.schema.value,
                type="dir",
                path=relative_path,
                name=name,
                basename=name,
                modify_time=modify_time,
            )
        return schemas.FileItem(
            storage=self.schema.value,
            type="file",
            path=relative_path,
            name=name,
            basename=Path(name).stem,
            extension=Path(name).suffix[1:] if Path(name).suffix else None,
            size=getattr(stat_result, "st_size", 0),
            modify_time=modify_time,
        )

    def init_storage(self):
        """
        初始化存储
        """
        # 重置连接缓存
        with lock:
            reset_connection_cache()
            self._init_connection()

    def check(self) -> bool:
        """
        检查存储是否可用
        """
        try:
            self._check_connection()
            self._call_smb(self._test_connection, retry=True)
            return True
        except Exception as e:
            logger.debug(f"【SMB】连接检查失败：{e}")
            return False

    def list(self, fileitem: schemas.FileItem) -> List[schemas.FileItem]:
        """
        浏览文件；连接断开、权限或 SMB 列表失败时抛出 StorageQueryError，绝不返回空列表误导删除。
        """
        try:
            self._check_connection()

            if fileitem.type == "file":
                item = self.get_item_strict(Path(fileitem.path))
                if item:
                    return [item]
                return []

            # 构建SMB路径
            smb_path = self._normalize_path(fileitem.path)

            # 列出目录内容
            entries = self._call_smb(smbclient.listdir, smb_path, retry=True)

            items = []
            for entry in entries:
                if entry in [".", ".."]:
                    continue

                entry_path = f"{smb_path}\\{entry}"
                try:
                    stat_result = self._call_smb(smbclient.stat, entry_path, retry=True)
                    item = self._create_fileitem(stat_result, entry_path, entry)
                    items.append(item)
                except Exception as e:
                    if isinstance(e, SMBConnectionError) or self._is_connection_error(e):
                        raise
                    logger.debug(f"【SMB】获取文件信息失败: {entry_path} - {e}")
                    continue

            return items
        except StorageQueryError:
            raise
        except Exception as e:
            logger.error(f"【SMB】列出文件失败: {fileitem.path} - {e}")
            raise StorageQueryError(f"【SMB】列出目录失败: {fileitem.path} - {e}") from e

    def create_folder(
        self, fileitem: schemas.FileItem, name: str
    ) -> Optional[schemas.FileItem]:
        """
        创建目录
        """
        if not fileitem or not fileitem.path or not self._is_safe_single_name(name):
            logger.warn(f"【SMB】创建目录参数非法: {getattr(fileitem, 'path', None)} / {name}")
            return None
        try:
            self._check_connection()

            parent_path = self._normalize_path(fileitem.path)
            new_path = f"{parent_path}\\{name}"

            # 创建目录
            self._call_smb(smbclient.mkdir, new_path)

            # 返回创建的目录信息
            return schemas.FileItem(
                storage=self.schema.value,
                type="dir",
                path=f"{fileitem.path.rstrip('/')}/{name}/",
                name=name,
                basename=name,
                modify_time=int(time.time()),
            )
        except Exception as e:
            logger.error(f"【SMB】创建目录失败: {e}")
            return None

    def get_folder(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取目录，如目录不存在则加路径锁逐级创建，避免并发撞目录已存在错误。
        """
        # 检查目录是否存在
        folder = self.get_item(path)
        if folder:
            return folder

        # 逐级创建目录
        raw_parts = str(path).replace("\\", "/").split("/")
        if any(part == ".." for part in raw_parts):
            logger.warn(f"【SMB】拒绝访问包含上级目录引用的路径: {path}")
            return None
        parts = [part for part in raw_parts if part and part != "."]
        current_path = Path("/")

        for part in parts:
            current_path = current_path / part
            lock_key = f"{self._server_path or 'smb'}:{current_path.as_posix()}"
            with _get_smb_folder_lock(lock_key):
                folder = self.get_item(current_path)
                if not folder:
                    parent_folder = self.get_item(current_path.parent)
                    if not parent_folder:
                        logger.error(f"【SMB】父目录不存在: {current_path.parent}")
                        return None
                    folder = self.create_folder(parent_folder, part)
                    if not folder:
                        # 并发或远端已存在时复查一次
                        folder = self.get_item(current_path)
                    if not folder:
                        return None

        return folder

    def __get_item_internal(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，确认不存在返回 None，连接或服务端查询失败抛出 StorageQueryError。
        """
        self._check_connection()

        normalized_str = str(path).replace("\\", "/")
        if normalized_str in ("/", ""):
            return schemas.FileItem(
                storage=self.schema.value,
                type="dir",
                path="/",
                name="",
                basename="",
                modify_time=int(time.time()),
            )

        smb_path = self._normalize_path(path)

        if not self._call_smb(smbclient.path.exists, smb_path, retry=True):
            return None

        stat_result = self._call_smb(smbclient.stat, smb_path, retry=True)
        file_name = Path(normalized_str.rstrip("/")).name
        return self._create_fileitem(stat_result, smb_path, file_name)

    def get_item(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，不存在返回None
        """
        try:
            return self.__get_item_internal(path)
        except Exception as e:
            logger.debug(f"【SMB】获取文件项失败: {e}")
            return None

    def get_item_strict(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，确认不存在返回 None，无法确认状态时抛出 StorageQueryError。
        """
        try:
            return self.__get_item_internal(path)
        except StorageQueryError:
            raise
        except FileNotFoundError:
            return None
        except Exception as e:
            raise StorageQueryError(f"【SMB】获取文件项失败: {path} - {e}") from e

    def detail(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取文件详情
        """
        return self.get_item(Path(fileitem.path))

    def delete(self, fileitem: schemas.FileItem) -> bool:
        """
        删除文件或目录；严格拦截共享根 `/` 与 `..` 目录穿越路径。
        """
        if not fileitem or not fileitem.path:
            return False
        try:
            self._check_connection()

            smb_path = self._normalize_path(fileitem.path)
            if self._is_share_root(smb_path):
                logger.error(f"【SMB】不允许删除共享根目录: {fileitem.path}")
                return False

            logger.info(f"【SMB】开始删除: {fileitem.path} (类型: {fileitem.type})")

            # 先检查路径是否存在
            if not self._call_smb(smbclient.path.exists, smb_path, retry=True):
                logger.warn(f"【SMB】路径不存在，跳过删除: {fileitem.path}")
                return True

            if fileitem.type == "dir":
                # 递归删除目录及其内容
                logger.debug(f"【SMB】递归删除目录: {smb_path}")
                self._recursive_delete(smb_path)
            else:
                # 删除文件
                logger.debug(f"【SMB】删除文件: {smb_path}")
                self._call_smb(smbclient.remove, smb_path)

            logger.info(f"【SMB】删除成功: {fileitem.path}")
            return True
        except ValueError as e:
            logger.error(f"【SMB】删除失败 - 非法路径: {fileitem.path} - {e}")
            return False
        except SMBConnectionError as e:
            logger.error(f"【SMB】删除失败 - 连接错误: {fileitem.path} - {e}")
            return False
        except SMBResponseException as e:
            logger.error(f"【SMB】删除失败 - SMB响应错误: {fileitem.path} - {e}")
            return False
        except SMBException as e:
            logger.error(f"【SMB】删除失败 - SMB错误: {fileitem.path} - {e}")
            return False
        except Exception as e:
            logger.error(f"【SMB】删除失败 - 未知错误: {fileitem.path} - {e}")
            return False

    def _recursive_delete(self, smb_path: str):
        """
        递归删除目录及其所有内容（禁止删除共享根目录）
        """
        if self._is_share_root(smb_path):
            raise ValueError(f"【SMB】不允许递归删除共享根目录: {smb_path}")
        try:
            # 检查路径是否存在
            if not self._call_smb(smbclient.path.exists, smb_path, retry=True):
                logger.debug(f"【SMB】路径不存在，跳过删除: {smb_path}")
                return

            # 如果是文件，直接删除
            if self._call_smb(smbclient.path.isfile, smb_path, retry=True):
                logger.debug(f"【SMB】删除文件: {smb_path}")
                self._call_smb(smbclient.remove, smb_path)
                return

            # 如果是目录，先删除其内容
            if self._call_smb(smbclient.path.isdir, smb_path, retry=True):
                logger.debug(f"【SMB】开始删除目录内容: {smb_path}")
                try:
                    # 列出目录内容
                    entries = self._call_smb(smbclient.listdir, smb_path, retry=True)
                    logger.debug(f"【SMB】目录 {smb_path} 包含 {len(entries)} 个项目")

                    for entry in entries:
                        if entry in [".", ".."]:
                            continue
                        entry_path = f"{smb_path}\\{entry}"
                        logger.debug(f"【SMB】递归删除子项: {entry_path}")
                        # 递归删除子项
                        self._recursive_delete(entry_path)

                    # 删除空目录
                    logger.debug(f"【SMB】删除空目录: {smb_path}")
                    self._call_smb(smbclient.rmdir, smb_path)
                    logger.debug(f"【SMB】目录删除成功: {smb_path}")

                except SMBResponseException as e:
                    if self._is_connection_error(e):
                        raise
                    # 如果目录不为空，尝试强制删除
                    logger.warn(f"【SMB】目录不为空，尝试强制删除: {smb_path} - {e}")
                    # 使用remove方法尝试删除（某些SMB服务器支持）
                    try:
                        self._call_smb(smbclient.remove, smb_path)
                        logger.info(f"【SMB】强制删除目录成功: {smb_path}")
                    except Exception as remove_error:
                        # 如果还是失败，记录错误并抛出异常
                        logger.error(
                            f"【SMB】无法删除非空目录: {smb_path} - {remove_error}"
                        )
                        raise SMBConnectionError(
                            f"无法删除非空目录 {smb_path}: {remove_error}"
                        )
                except SMBException as e:
                    logger.error(f"【SMB】SMB操作失败: {smb_path} - {e}")
                    raise SMBConnectionError(f"SMB操作失败 {smb_path}: {e}")

        except SMBConnectionError:
            # 重新抛出SMB连接错误
            raise
        except Exception as e:
            logger.error(f"【SMB】递归删除失败: {smb_path} - {e}")
            raise SMBConnectionError(f"递归删除失败 {smb_path}: {e}")

    def rename(self, fileitem: schemas.FileItem, name: str) -> bool:
        """
        重命名文件
        """
        if not fileitem or not fileitem.path or not self._is_safe_single_name(name):
            logger.warn(f"【SMB】重命名参数非法: {getattr(fileitem, 'path', None)} -> {name}")
            return False
        try:
            self._check_connection()

            old_path = self._normalize_path(fileitem.path)
            if self._is_share_root(old_path):
                logger.error("【SMB】不允许重命名共享根目录")
                return False
            parent_path = Path(fileitem.path).parent
            new_path = self._normalize_path(parent_path / name)

            # 重命名
            self._call_smb(smbclient.rename, old_path, new_path)

            logger.info(f"【SMB】重命名成功: {fileitem.path} -> {name}")
            return True
        except Exception as e:
            logger.error(f"【SMB】重命名失败: {e}")
            return False

    def download(self, fileitem: schemas.FileItem, path: Path = None) -> Optional[Path]:
        """
        带实时进度显示的下载
        """
        local_path = self._build_download_path(fileitem, path or settings.TEMP_PATH)
        if not local_path:
            return None
        progress_callback = None
        completed = False
        try:
            self._check_connection()
            smb_path = self._normalize_path(fileitem.path)

            # 确保本地目录存在
            local_path.parent.mkdir(parents=True, exist_ok=True)

            # 获取文件大小
            file_size = fileitem.size

            # 初始化进度条
            logger.info(f"【SMB】开始下载: {fileitem.name} -> {local_path}")
            progress_callback = transfer_process(Path(fileitem.path).as_posix())

            cancelled = False
            # 使用更高效的文件传输方式
            with self._call_smb(smbclient.open_file, smb_path, mode="rb", retry=True) as src_file:
                with open(local_path, "wb") as dst_file:
                    downloaded_size = 0
                    while True:
                        if global_vars.is_transfer_stopped(fileitem.path):
                            logger.info(f"【SMB】{fileitem.path} 下载已取消！")
                            cancelled = True
                            break
                        chunk = self._call_smb(src_file.read, self.chunk_size)
                        if not chunk:
                            break
                        dst_file.write(chunk)
                        downloaded_size += len(chunk)
                        # 更新进度
                        if file_size:
                            progress = (downloaded_size * 100) / file_size
                            progress_callback(progress)

            if cancelled:
                return None

            # 完成下载
            completed = True
            logger.info(f"【SMB】下载完成: {fileitem.name}")
            return local_path

        except Exception as e:
            logger.error(f"【SMB】下载失败: {fileitem.name} - {e}")
            return None
        finally:
            if not completed and local_path.exists():
                try:
                    local_path.unlink()
                except OSError:
                    pass
            if progress_callback:
                progress_callback(100)

    def upload(
        self, fileitem: schemas.FileItem, path: Path, new_name: Optional[str] = None
    ) -> Optional[schemas.FileItem]:
        """
        带实时进度显示的上传
        """
        target_name = new_name or path.name
        if not self._is_safe_single_name(target_name):
            logger.warn(f"【SMB】上传文件名非法: {target_name}")
            return None
        target_path = Path(fileitem.path) / target_name
        progress_callback = None

        try:
            self._check_connection()
            smb_path = self._normalize_path(str(target_path))

            # 获取文件大小
            file_size = path.stat().st_size

            # 初始化进度条
            logger.info(f"【SMB】开始上传: {path} -> {target_path}")
            progress_callback = transfer_process(path.as_posix())

            # 使用更高效的文件传输方式
            with open(path, "rb") as src_file:
                with self._call_smb(smbclient.open_file, smb_path, mode="wb") as dst_file:
                    uploaded_size = 0
                    while True:
                        if global_vars.is_transfer_stopped(path.as_posix()):
                            logger.info(f"【SMB】{path} 上传已取消！")
                            return None
                        chunk = src_file.read(self.chunk_size)
                        if not chunk:
                            break
                        self._call_smb(dst_file.write, chunk)
                        uploaded_size += len(chunk)
                        # 更新进度
                        if file_size:
                            progress = (uploaded_size * 100) / file_size
                            progress_callback(progress)

            logger.info(f"【SMB】上传完成: {target_name}")

            # 返回上传后的文件信息
            return self.get_item(target_path)

        except Exception as e:
            logger.error(f"【SMB】上传失败: {target_name} - {e}")
            return None
        finally:
            if progress_callback:
                progress_callback(100)

    def copy(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        复制文件；无论成功、提前返回或异常均清理临时文件避免磁盘泄漏。
        """
        temp_file: Optional[Path] = None
        try:
            # 下载到临时文件
            temp_file = self.download(fileitem)
            if not temp_file:
                return False

            # 获取目标目录
            target_folder = self.get_item(path)
            if not target_folder:
                return False

            # 上传到目标位置
            result = self.upload(target_folder, temp_file, new_name)
            return result is not None
        except Exception as e:
            logger.error(f"【SMB】复制失败: {e}")
            return False
        finally:
            if temp_file and temp_file.exists():
                try:
                    temp_file.unlink()
                except OSError:
                    pass

    def supports_rename_move(self, source_path: Path, target_path: Path) -> bool:
        """
        只有源和目标映射到同一 SMB 共享时才允许用服务端改名代替复制。

        :param source_path: SMB 虚拟根中的源文件路径
        :param target_path: SMB 虚拟根中的目标文件路径
        :return: 两条路径映射到同一共享且共享名非空时为 True
        """
        if not self._server_path:
            return False
        try:
            source = self._normalize_path(source_path)
            target = self._normalize_path(target_path)
        except (ValueError, SMBConnectionError):
            return False
        source_share = ntpath.splitdrive(source)[0]
        target_share = ntpath.splitdrive(target)[0]
        return bool(source_share) and source_share.casefold() == target_share.casefold()

    def move(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        移动文件；同共享内优先使用服务端原生改名避免本地中转。
        """
        try:
            self._check_connection()
            if not fileitem.path:
                raise ValueError("源文件路径不能为空")
            target_path = path / new_name
            if self.supports_rename_move(Path(fileitem.path), target_path):
                src_path = self._normalize_path(fileitem.path)
                dst_path = self._normalize_path(target_path)
                self._call_smb(smbclient.rename, src_path, dst_path)
                logger.info(f"【SMB】服务端移动成功: {src_path} -> {dst_path}")
                return True

            # 先复制
            if not self.copy(fileitem, path, new_name):
                return False

            # 再删除原文件
            if not self.delete(fileitem):
                logger.warn(f"【SMB】删除原文件失败: {fileitem.path}")
                return False

            return True
        except Exception as e:
            logger.error(f"【SMB】移动失败: {e}")
            return False

    def link(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        硬链接文件
        Samba服务器需要开启 unix extensions 支持
        """
        try:
            self._check_connection()
            src_path = self._normalize_path(fileitem.path)
            dst_path = self._normalize_path(target_file)

            # 检查源文件是否存在
            if not self._call_smb(smbclient.path.exists, src_path, retry=True):
                raise FileNotFoundError(f"源文件不存在: {src_path}")

            # 确保目标路径的父目录存在
            dst_parent = "\\".join(dst_path.rsplit("\\", 1)[:-1])
            if dst_parent and not self._call_smb(smbclient.path.exists, dst_parent, retry=True):
                logger.info(f"【SMB】创建目标目录: {dst_parent}")
                self._call_smb(smbclient.makedirs, dst_parent, exist_ok=True)

            # 尝试创建硬链接
            self._call_smb(smbclient.link, src_path, dst_path)
            logger.info(f"【SMB】硬链接创建成功: {src_path} -> {dst_path}")
            return True

        except SMBResponseException as e:
            # SMB协议错误，可能不支持硬链接
            logger.error(f"【SMB】创建硬链接失败(当前Samba服务器可能不支持硬链接): {e}")
            return False
        except Exception as e:
            logger.error(f"【SMB】创建硬链接失败: {e}")
            return False

    def softlink(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        pass

    def usage(self) -> Optional[schemas.StorageUsage]:
        """
        存储使用情况
        """
        try:
            self._check_connection()
            volume_stat = self._call_smb(smbclient.stat_volume, self._server_path, retry=True)
            return schemas.StorageUsage(
                total=volume_stat.total_size,
                available=volume_stat.caller_available_size,
            )

        except Exception as e:
            logger.error(f"【SMB】获取存储使用情况失败: {e}")
            return None

    def __del__(self):
        """
        析构函数，清理连接
        """
        try:
            if self._connected:
                reset_connection_cache()
        except Exception as e:
            logger.debug(f"【SMB】清理连接失败: {e}")

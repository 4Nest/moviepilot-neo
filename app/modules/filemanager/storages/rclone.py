import json
import os
import posixpath
import re
import subprocess
import threading
import time
from collections import OrderedDict
from pathlib import Path
from typing import Optional, List, Union

from app import schemas
from app.core.config import global_vars, settings
from app.log import logger
from app.modules.filemanager.storages import StorageBase, StorageQueryError, transfer_process
from app.schemas.types import StorageSchema
from app.utils.string import StringUtils
from app.utils.system import SystemUtils

_MAX_FOLDER_LOCKS = 4096
_folder_locks: OrderedDict[str, threading.Lock] = OrderedDict()
_folder_locks_guard = threading.Lock()
_TRANSFERRED_PERCENT_RE = re.compile(r"(?:^|[\s,])(\d+(?:\.\d+)?)%")


def _evict_unused_folder_locks_locked() -> None:
    """
    在持有全局锁表互斥锁时淘汰旧路径锁，避免大量不同目录导致锁表无限增长。
    """
    while len(_folder_locks) >= _MAX_FOLDER_LOCKS:
        for key, lock in list(_folder_locks.items()):
            if not lock.locked():
                _folder_locks.pop(key, None)
                break
        else:
            break


class Rclone(StorageBase):
    """
    rclone相关操作
    """

    # 存储类型
    schema = StorageSchema.Rclone

    # 支持的整理方式
    transtype = {
        "move": "移动",
        "copy": "复制"
    }

    snapshot_check_folder_modtime = settings.RCLONE_SNAPSHOT_CHECK_FOLDER_MODTIME
    command_timeout = 60
    transfer_timeout = 3600

    def init_storage(self):
        """
        初始化
        """
        pass

    @staticmethod
    def _allowed_config_dirs() -> List[Path]:
        """
        返回允许保存与加载 rclone 配置文件的安全目录白名单。
        """
        candidates: List[Path] = [
            Path(settings.CONFIG_PATH).expanduser().resolve(),
            (Path.home() / ".config" / "rclone").resolve(),
            Path("/moviepilot/.config/rclone").resolve(),
        ]
        xdg_config_home = os.environ.get("XDG_CONFIG_HOME")
        if xdg_config_home:
            candidates.append((Path(xdg_config_home).expanduser() / "rclone").resolve())
        rclone_config_env = os.environ.get("RCLONE_CONFIG")
        if rclone_config_env:
            candidates.append(Path(rclone_config_env).expanduser().resolve().parent)
        return candidates

    @classmethod
    def _resolve_config_filepath(cls, filepath: Optional[str]) -> Optional[Path]:
        """
        校验 rclone 配置文件路径：必须非空、不含 `..` 且位于允许的配置目录内。
        """
        if not filepath or not isinstance(filepath, str) or not filepath.strip():
            return None
        raw = filepath.strip()
        if any(part == ".." for part in raw.replace("\\", "/").split("/")):
            return None
        try:
            resolved = Path(raw).expanduser().resolve()
        except (OSError, RuntimeError, ValueError):
            return None
        if resolved.is_dir():
            return None
        for allowed_dir in cls._allowed_config_dirs():
            if resolved != allowed_dir and resolved.is_relative_to(allowed_dir):
                return resolved
        return None

    def _get_config_file(self) -> Optional[Path]:
        """
        获取当前已配置且存在的合法 rclone 配置文件路径。
        """
        if not getattr(self, "storagehelper", None):
            return None
        try:
            conf = self.get_conf()
        except Exception:
            return None
        filepath = conf.get("filepath") if isinstance(conf, dict) else None
        resolved = self._resolve_config_filepath(filepath)
        if resolved and resolved.exists():
            return resolved
        return None

    def _build_rclone_cmd(self, *args: str) -> List[str]:
        """
        构建 rclone 命令，若存在合法配置路径则显式附加 `--config`。
        """
        cmd = ["rclone"]
        config_file = self._get_config_file()
        if config_file:
            cmd.extend(["--config", str(config_file)])
        cmd.extend(args)
        return cmd

    def set_config(self, conf: dict):
        """
        设置配置
        """
        if not isinstance(conf, dict):
            logger.warn("【rclone】保存配置失败：配置内容无效")
            return
        filepath = conf.get("filepath")
        if not filepath or not isinstance(filepath, str) or not filepath.strip():
            logger.warn("【rclone】保存配置失败：未设置配置文件路径")
            return
        path = self._resolve_config_filepath(filepath)
        if not path:
            logger.error(f"【rclone】保存配置失败：配置文件路径不安全或超出允许目录范围：{filepath}")
            return
        super().set_config(conf)
        logger.info(f"【rclone】配置写入文件：{path}")
        if not path.parent.exists():
            path.parent.mkdir(parents=True, exist_ok=True)
        content = conf.get("content")
        path.write_text("" if content is None else str(content), encoding="utf-8")

    @staticmethod
    def __get_hidden_shell():
        if SystemUtils.is_windows():
            st = subprocess.STARTUPINFO()
            st.dwFlags = subprocess.STARTF_USESHOWWINDOW
            st.wShowWindow = subprocess.SW_HIDE
            return st
        else:
            return None

    @staticmethod
    def __parse_rclone_progress(line: str) -> Optional[float]:
        """
        仅解析 rclone 的 `Transferred:` 汇总进度行，防止文件名中包含 `100%` 误触发。
        """
        if not line:
            return None

        stripped = line.strip()
        if not stripped.startswith("Transferred:") or "%" not in stripped:
            return None

        match = _TRANSFERRED_PERCENT_RE.search(stripped)
        if not match:
            return None
        try:
            value = float(match.group(1))
            if 0.0 <= value <= 100.0:
                return value
        except ValueError:
            pass
        return None

    @staticmethod
    def _terminate_process(process) -> None:
        """
        尝试温和终止并在必要时强杀 rclone 子进程。
        """
        terminate = getattr(process, "terminate", None)
        kill = getattr(process, "kill", None)
        poll = getattr(process, "poll", None)
        if callable(poll) and poll() is not None:
            return
        try:
            if callable(terminate):
                terminate()
                for _ in range(10):
                    if callable(poll) and poll() is not None:
                        return
                    time.sleep(0.05)
        except OSError:
            pass
        try:
            if callable(kill) and (not callable(poll) or poll() is None):
                kill()
        except OSError:
            pass

    @staticmethod
    def _wait_process(process, timeout: Optional[float] = None) -> int:
        """
        等待子进程结束，兼容无 timeout 参数的测试替身对象。
        """
        if timeout is None:
            return process.wait()
        try:
            return process.wait(timeout=max(timeout, 0.1))
        except TypeError:
            return process.wait()

    def _run_transfer_command(
        self,
        subcmd: str,
        src: str,
        dst: str,
        cancel_key: str,
        progress_key: str,
        timeout: Optional[int] = None,
    ) -> tuple[int, bool, bool]:
        """
        执行带实时进度、取消控制与超时强杀的 rclone 传输子进程。
        必须将 stdout 读取至 EOF 以防止管道缓冲区写满死锁。
        :return: (returncode, cancelled, timed_out)
        """
        effective_timeout = self.transfer_timeout if timeout is None else timeout
        progress_callback = transfer_process(progress_key)
        process = None
        stop_watch = threading.Event()
        watch_thread: Optional[threading.Thread] = None
        cancelled = False
        timed_out = False
        deadline = time.monotonic() + effective_timeout if effective_timeout and effective_timeout > 0 else None

        try:
            cmd = self._build_rclone_cmd(
                subcmd,
                "--progress",
                "--stats",
                "1s",
                "--",
                src,
                dst,
            )
            process = subprocess.Popen(
                cmd,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                startupinfo=self.__get_hidden_shell(),
                universal_newlines=True,
                bufsize=1,
            )

            can_watch = callable(getattr(process, "poll", None)) and (
                callable(getattr(process, "terminate", None))
                or callable(getattr(process, "kill", None))
            )
            if can_watch:
                def _watch_process() -> None:
                    nonlocal cancelled, timed_out
                    while not stop_watch.wait(0.2):
                        if process.poll() is not None:
                            return
                        if global_vars.is_transfer_stopped(cancel_key):
                            cancelled = True
                            self._terminate_process(process)
                            return
                        if deadline is not None and time.monotonic() >= deadline:
                            timed_out = True
                            self._terminate_process(process)
                            return

                watch_thread = threading.Thread(target=_watch_process, daemon=True)
                watch_thread.start()

            last_progress = 0.0
            if process.stdout is not None:
                for line in process.stdout:
                    if global_vars.is_transfer_stopped(cancel_key):
                        cancelled = True
                        self._terminate_process(process)
                        break
                    if deadline is not None and time.monotonic() >= deadline:
                        timed_out = True
                        self._terminate_process(process)
                        break
                    if line:
                        progress = self.__parse_rclone_progress(line)
                        if progress is not None and progress > last_progress:
                            progress_callback(progress)
                            last_progress = progress

            stop_watch.set()
            if watch_thread is not None:
                watch_thread.join(timeout=1.0)

            remaining = (deadline - time.monotonic()) if deadline is not None else None
            try:
                retcode = self._wait_process(process, timeout=remaining)
            except subprocess.TimeoutExpired:
                timed_out = True
                self._terminate_process(process)
                retcode = self._wait_process(process)
            return retcode, cancelled, timed_out
        finally:
            stop_watch.set()
            if watch_thread is not None:
                watch_thread.join(timeout=1.0)
            if process is not None:
                stdout = getattr(process, "stdout", None)
                if stdout is not None and callable(getattr(stdout, "close", None)):
                    try:
                        stdout.close()
                    except OSError:
                        pass
                poll = getattr(process, "poll", None)
                if callable(poll) and poll() is None:
                    self._terminate_process(process)
                    try:
                        self._wait_process(process, timeout=2.0)
                    except Exception:
                        pass
            progress_callback(100)

    def __get_rcloneitem(self, item: dict, parent: Optional[str] = "/") -> schemas.FileItem:
        """
        获取rclone文件项
        """
        if not item:
            return schemas.FileItem()
        parent_norm = self.__normalize_remote_path(parent or "/")
        parent_prefix = "/" if parent_norm == "/" else f"{parent_norm}/"
        name = item.get("Name") or ""
        if item.get("IsDir"):
            return schemas.FileItem(
                storage=self.schema.value,
                type="dir",
                path=f"{parent_prefix}{name}/",
                name=name,
                basename=name,
                modify_time=StringUtils.str_to_timestamp(item.get("ModTime")),
            )
        else:
            return schemas.FileItem(
                storage=self.schema.value,
                type="file",
                path=f"{parent_prefix}{name}",
                name=name,
                basename=Path(name).stem,
                extension=Path(name).suffix[1:],
                size=item.get("Size"),
                modify_time=StringUtils.str_to_timestamp(item.get("ModTime")),
            )

    @staticmethod
    def __normalize_remote_path(path: Union[Path, str]) -> str:
        """
        规范化远端路径，统一目录锁键值。
        """
        raw = str(path or "/").replace("\\", "/")
        path_str = posixpath.normpath(raw)
        if path_str.startswith("//"):
            path_str = "/" + path_str.lstrip("/")
        if not path_str.startswith("/"):
            path_str = f"/{path_str}"
        if path_str != "/":
            path_str = path_str.rstrip("/")
        return path_str or "/"

    @staticmethod
    def _has_parent_traversal(path: Union[Path, str, None]) -> bool:
        if not path:
            return False
        return any(part == ".." for part in str(path).replace("\\", "/").split("/"))

    @staticmethod
    def __get_path_lock(path: Union[Path, str]) -> threading.Lock:
        """
        获取指定远端路径的模块级锁。
        """
        normalized = Rclone.__normalize_remote_path(path)
        with _folder_locks_guard:
            lock = _folder_locks.get(normalized)
            if lock:
                _folder_locks.move_to_end(normalized)
                return lock
            _evict_unused_folder_locks_locked()
            lock = threading.Lock()
            _folder_locks[normalized] = lock
            return lock

    def __wait_for_item(
        self, path: Path, retries: int = 3, delay: float = 0.2
    ) -> Optional[schemas.FileItem]:
        """
        等待目录或文件在远端可见，兼容云盘最终一致性延迟。
        """
        for attempt in range(retries):
            item = self.get_item(path)
            if item:
                return item
            if attempt < retries - 1:
                time.sleep(delay)
        return None

    def check(self) -> bool:
        """
        检查存储是否可用
        """
        try:
            retcode = subprocess.run(
                self._build_rclone_cmd("lsf", "--", "MP:"),
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            ).returncode
            if retcode == 0:
                return True
        except Exception as err:
            logger.error(f"【rclone】存储检查失败：{err}")
        return False

    def list(self, fileitem: schemas.FileItem) -> List[schemas.FileItem]:
        """
        浏览文件；命令执行失败、超时或响应异常时抛出 StorageQueryError。
        """
        if fileitem.type == "file":
            return [fileitem]
        target_path = self.__normalize_remote_path(fileitem.path)
        try:
            ret = subprocess.run(
                self._build_rclone_cmd("lsjson", "--", f"MP:{target_path}"),
                capture_output=True,
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            )
        except Exception as err:
            logger.error(f"【rclone】浏览文件失败：{err}")
            raise StorageQueryError(f"【rclone】浏览文件失败：{fileitem.path} - {err}") from err

        if ret.returncode != 0:
            stderr_msg = (ret.stderr or b"").decode("utf-8", errors="replace").strip() if isinstance(ret.stderr, bytes) else str(ret.stderr or "").strip()
            logger.error(f"【rclone】浏览文件失败(returncode={ret.returncode})：{stderr_msg}")
            raise StorageQueryError(
                f"【rclone】浏览文件失败：{fileitem.path} (returncode={ret.returncode})"
            )
        try:
            items = json.loads(ret.stdout)
        except Exception as err:
            logger.error(f"【rclone】解析目录列表失败：{err}")
            raise StorageQueryError(f"【rclone】解析目录列表失败：{fileitem.path} - {err}") from err
        if not isinstance(items, list):
            raise StorageQueryError(f"【rclone】目录列表结构异常：{fileitem.path}")
        return [self.__get_rcloneitem(item, parent=target_path) for item in items]

    def create_folder(self, fileitem: schemas.FileItem, name: str) -> Optional[schemas.FileItem]:
        """
        创建目录
        :param fileitem: 父目录
        :param name: 目录名
        """
        if not self._is_safe_single_name(name):
            logger.warn(f"【rclone】拒绝创建非法目录名：{name}")
            return None
        path = Path(self.__normalize_remote_path(Path(fileitem.path) / name))
        try:
            retcode = subprocess.run(
                self._build_rclone_cmd("mkdir", "--", f"MP:{path}"),
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            ).returncode
            if retcode == 0:
                folder = self.__wait_for_item(path)
                if folder:
                    return folder
                logger.warn(f"【rclone】目录 {path} 创建成功后暂未可见")
                return None
            folder = self.__wait_for_item(path, retries=2)
            if folder:
                logger.info(f"【rclone】目录 {path} 已存在，忽略重复创建")
                return folder
        except Exception as err:
            logger.error(f"【rclone】创建目录失败：{err}")
            folder = self.__wait_for_item(path, retries=2)
            if folder:
                logger.info(f"【rclone】目录 {path} 已存在，忽略创建异常")
                return folder
        return None

    def get_folder(self, path: Path) -> Optional[schemas.FileItem]:
        """
        根据文件路程获取目录，不存在则创建
        """
        normalized = Path(self.__normalize_remote_path(path))

        # 是否已存在
        folder = self.get_item(normalized)
        if folder:
            return folder
        # 逐级查找和创建目录
        fileitem = schemas.FileItem(storage=self.schema.value, type="dir", path="/")
        for part in normalized.parts[1:]:
            current_path = Path(self.__normalize_remote_path(Path(fileitem.path) / part))
            with self.__get_path_lock(current_path):
                dir_file = self.get_item(current_path)
                if not dir_file:
                    dir_file = self.create_folder(fileitem, part)
                if not dir_file:
                    logger.warn(f"【rclone】创建目录 {current_path} 失败！")
                    return None
                fileitem = dir_file
        return fileitem

    def __get_item_internal(self, path: Path) -> Optional[schemas.FileItem]:
        """
        查询远端文件或目录项，失败时抛出 StorageQueryError。
        """
        normalized = self.__normalize_remote_path(path)
        if normalized == "/":
            return schemas.FileItem(
                storage=self.schema.value,
                type="dir",
                path="/",
                name="/",
                basename="/",
            )
        norm_path = Path(normalized)
        parent_norm = self.__normalize_remote_path(norm_path.parent)
        try:
            ret = subprocess.run(
                self._build_rclone_cmd("lsjson", "--", f"MP:{parent_norm}"),
                capture_output=True,
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            )
        except Exception as err:
            raise StorageQueryError(f"【rclone】获取文件项失败：{path} - {err}") from err
        if ret.returncode != 0:
            stderr_msg = (ret.stderr or b"").decode("utf-8", errors="replace").strip() if isinstance(ret.stderr, bytes) else str(ret.stderr or "").strip()
            # 父目录本身不存在时视为目标不存在
            if "directory not found" in stderr_msg.lower() or "not found" in stderr_msg.lower():
                return None
            raise StorageQueryError(
                f"【rclone】获取文件项失败：{path} (returncode={ret.returncode})"
            )
        try:
            items = json.loads(ret.stdout)
        except Exception as err:
            raise StorageQueryError(f"【rclone】解析文件项失败：{path} - {err}") from err
        if not isinstance(items, list):
            return None
        for item in items:
            if item.get("Name") == norm_path.name:
                return self.__get_rcloneitem(item, parent=parent_norm)
        return None

    def get_item(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，不存在返回None
        """
        try:
            return self.__get_item_internal(path)
        except Exception as err:
            logger.debug(f"【rclone】获取文件项失败：{err}")
        return None

    def get_item_strict(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，确认不存在返回 None，查询失败抛出 StorageQueryError。
        """
        return self.__get_item_internal(path)

    def delete(self, fileitem: schemas.FileItem) -> bool:
        """
        删除文件或目录；目录改用 purge（不支持时回退 rmdir），禁止删除根目录或含 `..` 路径。
        """
        if not fileitem or not fileitem.path or self._has_parent_traversal(fileitem.path):
            logger.warn(f"【rclone】拒绝删除非法路径：{getattr(fileitem, 'path', None)}")
            return False
        normalized = self.__normalize_remote_path(fileitem.path)
        if normalized == "/":
            logger.warn("【rclone】不允许删除根目录")
            return False
        is_dir = fileitem.type == "dir" or str(fileitem.path).endswith("/")
        try:
            if is_dir:
                retcode = subprocess.run(
                    self._build_rclone_cmd("purge", "--", f"MP:{normalized}"),
                    startupinfo=self.__get_hidden_shell(),
                    timeout=self.command_timeout,
                ).returncode
                if retcode == 0:
                    return True
                # 部分后端不支持 purge，尝试对空目录执行 rmdir
                fallback_code = subprocess.run(
                    self._build_rclone_cmd("rmdir", "--", f"MP:{normalized}"),
                    startupinfo=self.__get_hidden_shell(),
                    timeout=self.command_timeout,
                ).returncode
                return fallback_code == 0
            retcode = subprocess.run(
                self._build_rclone_cmd("deletefile", "--", f"MP:{normalized}"),
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            ).returncode
            return retcode == 0
        except Exception as err:
            logger.error(f"【rclone】删除文件失败：{err}")
        return False

    def rename(self, fileitem: schemas.FileItem, name: str) -> bool:
        """
        重命名文件
        """
        if not fileitem or not fileitem.path or not self._is_safe_single_name(name):
            logger.warn(f"【rclone】重命名参数非法：{getattr(fileitem, 'path', None)} -> {name}")
            return False
        src_norm = self.__normalize_remote_path(fileitem.path)
        dst_norm = self.__normalize_remote_path(Path(src_norm).parent / name)
        try:
            retcode = subprocess.run(
                self._build_rclone_cmd("moveto", "--", f"MP:{src_norm}", f"MP:{dst_norm}"),
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            ).returncode
            if retcode == 0:
                return True
        except Exception as err:
            logger.error(f"【rclone】重命名文件失败：{err}")
        return False

    def download(self, fileitem: schemas.FileItem, path: Path = None) -> Optional[Path]:
        """
        带实时进度显示的下载
        """
        local_path = self._build_download_path(fileitem, path or settings.TEMP_PATH)
        if not local_path:
            return None

        logger.info(f"【rclone】开始下载: {fileitem.name} -> {local_path}")
        try:
            retcode, cancelled, timed_out = self._run_transfer_command(
                subcmd="copyto",
                src=f"MP:{fileitem.path}",
                dst=str(local_path),
                cancel_key=fileitem.path,
                progress_key=Path(fileitem.path).as_posix(),
            )
            if cancelled:
                logger.info(f"【rclone】下载已取消: {fileitem.name}")
                if local_path.exists():
                    local_path.unlink(missing_ok=True)
                return None
            if timed_out:
                logger.error(f"【rclone】下载超时: {fileitem.name}")
                if local_path.exists():
                    local_path.unlink(missing_ok=True)
                return None
            if retcode == 0:
                logger.info(f"【rclone】下载完成: {fileitem.name}")
                return local_path
            logger.error(f"【rclone】下载失败: {fileitem.name} (returncode={retcode})")
            if local_path.exists():
                local_path.unlink(missing_ok=True)
            return None
        except Exception as err:
            logger.error(f"【rclone】下载失败: {fileitem.name} - {err}")
            if local_path.exists():
                local_path.unlink(missing_ok=True)
            return None

    def upload(self, fileitem: schemas.FileItem, path: Path,
               new_name: Optional[str] = None) -> Optional[schemas.FileItem]:
        """
        带实时进度显示的上传
        :param fileitem: 上传目录项
        :param path: 本地文件路径
        :param new_name: 上传后文件名
        """
        target_name = new_name or path.name
        if not self._is_safe_single_name(target_name):
            logger.warn(f"【rclone】上传文件名非法：{target_name}")
            return None
        new_path = Path(self.__normalize_remote_path(Path(fileitem.path) / target_name))

        logger.info(f"【rclone】开始上传: {path} -> {new_path}")
        try:
            retcode, cancelled, timed_out = self._run_transfer_command(
                subcmd="copyto",
                src=path.as_posix(),
                dst=f"MP:{new_path}",
                cancel_key=path.as_posix(),
                progress_key=path.as_posix(),
            )
            if cancelled:
                logger.info(f"【rclone】上传已取消: {target_name}")
                return None
            if timed_out:
                logger.error(f"【rclone】上传超时: {target_name}")
                return None
            if retcode == 0:
                logger.info(f"【rclone】上传完成: {target_name}")
                return self.get_item(new_path)
            logger.error(f"【rclone】上传失败: {target_name} (returncode={retcode})")
            return None
        except Exception as err:
            logger.error(f"【rclone】上传失败: {target_name} - {err}")
            return None

    def detail(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取文件详情（直接查询目标自身，避免空目录 lsjson 触发 IndexError）。
        """
        if not fileitem or not fileitem.path:
            return None
        return self.get_item(Path(fileitem.path))

    def move(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        移动文件
        :param fileitem: 文件项
        :param path: 目标目录
        :param new_name: 新文件名
        """
        if not self._is_safe_single_name(new_name):
            logger.warn(f"【rclone】移动目标文件名非法：{new_name}")
            return False
        target_path = Path(self.__normalize_remote_path(path / new_name))

        logger.info(f"【rclone】开始移动: {fileitem.path} -> {target_path}")
        try:
            retcode, cancelled, timed_out = self._run_transfer_command(
                subcmd="moveto",
                src=f"MP:{fileitem.path}",
                dst=f"MP:{target_path}",
                cancel_key=fileitem.path,
                progress_key=Path(fileitem.path).as_posix(),
            )
            if cancelled:
                logger.info(f"【rclone】移动已取消: {fileitem.name}")
                return False
            if timed_out:
                logger.error(f"【rclone】移动超时: {fileitem.name}")
                return False
            if retcode == 0:
                logger.info(f"【rclone】移动完成: {fileitem.name}")
                return True
            logger.error(f"【rclone】移动失败: {fileitem.name} (returncode={retcode})")
            return False
        except Exception as err:
            logger.error(f"【rclone】移动失败: {fileitem.name} - {err}")
            return False

    def copy(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        复制文件
        :param fileitem: 文件项
        :param path: 目标目录
        :param new_name: 新文件名
        """
        if not self._is_safe_single_name(new_name):
            logger.warn(f"【rclone】复制目标文件名非法：{new_name}")
            return False
        target_path = Path(self.__normalize_remote_path(path / new_name))

        logger.info(f"【rclone】开始复制: {fileitem.path} -> {target_path}")
        try:
            retcode, cancelled, timed_out = self._run_transfer_command(
                subcmd="copyto",
                src=f"MP:{fileitem.path}",
                dst=f"MP:{target_path}",
                cancel_key=fileitem.path,
                progress_key=Path(fileitem.path).as_posix(),
            )
            if cancelled:
                logger.info(f"【rclone】复制已取消: {fileitem.name}")
                return False
            if timed_out:
                logger.error(f"【rclone】复制超时: {fileitem.name}")
                return False
            if retcode == 0:
                logger.info(f"【rclone】复制完成: {fileitem.name}")
                return True
            logger.error(f"【rclone】复制失败: {fileitem.name} (returncode={retcode})")
            return False
        except Exception as err:
            logger.error(f"【rclone】复制失败: {fileitem.name} - {err}")
            return False

    def link(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        pass

    def softlink(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        pass

    def usage(self) -> Optional[schemas.StorageUsage]:
        """
        存储使用情况
        """
        conf = self.get_config()
        if not conf or not conf.config:
            return None
        file_path = self._resolve_config_filepath(conf.config.get("filepath"))
        if not file_path or not file_path.exists():
            return None
        # 读取rclone文件，检查是否有[MP]节点配置
        with open(file_path, "r", encoding="utf-8", errors="replace") as f:
            lines = f.readlines()
            if not lines:
                return None
            if not any("[MP]" in line.strip() for line in lines):
                return None
        try:
            ret = subprocess.run(
                self._build_rclone_cmd("about", "--json", "--", "MP:/"),
                capture_output=True,
                startupinfo=self.__get_hidden_shell(),
                timeout=self.command_timeout,
            )
            if ret.returncode == 0:
                items = json.loads(ret.stdout)
                return schemas.StorageUsage(
                    total=items.get("total"),
                    available=items.get("free"),
                )
        except Exception as err:
            logger.error(f"【rclone】获取存储使用情况失败：{err}")
        return None

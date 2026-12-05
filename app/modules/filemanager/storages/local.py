import os
import shutil
from pathlib import Path
from typing import Optional, List

from app import schemas
from app.core.config import global_vars, settings
from app.helper.directory import DirectoryHelper
from app.log import logger
from app.modules.filemanager.storages import StorageBase, transfer_process
from app.schemas.exception import StorageQueryError
from app.schemas.types import StorageSchema
from app.utils.system import SystemUtils


class LocalStorage(StorageBase):
    """
    本地文件操作
    """

    # 存储类型
    schema = StorageSchema.Local
    # 支持的整理方式
    transtype = {
        "copy": "复制",
        "move": "移动",
        "link": "硬链接",
        "softlink": "软链接"
    }

    # 文件块大小，默认10MB
    chunk_size = 10 * 1024 * 1024

    def init_storage(self):
        """
        初始化
        """
        pass

    def check(self) -> bool:
        """
        检查存储是否可用
        """
        return True

    def __get_fileitem(self, path: Path) -> schemas.FileItem:
        """
        获取文件项
        """
        return schemas.FileItem(
            storage=self.schema.value,
            type="file",
            path=path.as_posix(),
            name=path.name,
            basename=path.stem,
            extension=path.suffix[1:],
            size=path.stat().st_size,
            modify_time=path.stat().st_mtime,
        )

    def __get_diritem(self, path: Path) -> schemas.FileItem:
        """
        获取目录项
        """
        return schemas.FileItem(
            storage=self.schema.value,
            type="dir",
            path=path.as_posix() + "/",
            name=path.name,
            basename=path.stem,
            modify_time=path.stat().st_mtime,
        )

    def list(self, fileitem: schemas.FileItem) -> List[schemas.FileItem]:
        """
        浏览文件
        """
        # 返回结果
        ret_items = []
        path = fileitem.path
        if not fileitem.path or fileitem.path == "/":
            if SystemUtils.is_windows():
                partitions = SystemUtils.get_windows_drives() or ["C:/"]
                for partition in partitions:
                    ret_items.append(schemas.FileItem(
                        storage=self.schema.value,
                        type="dir",
                        path=partition + "/",
                        name=partition,
                        basename=partition
                    ))
                return ret_items
            else:
                path = "/"
        else:
            if SystemUtils.is_windows():
                path = path.lstrip("/")
            elif not path.startswith("/"):
                path = "/" + path

        # 遍历目录
        path_obj = Path(path)
        if not path_obj.exists():
            logger.warn(f"【本地】目录不存在：{path}")
            return []

        # 如果是文件
        if path_obj.is_file():
            ret_items.append(self.__get_fileitem(path_obj))
            return ret_items

        # 扁历所有目录
        for item in SystemUtils.list_sub_directory(path_obj):
            ret_items.append(self.__get_diritem(item))

        # 遍历所有文件，不含子目录
        for item in SystemUtils.list_sub_file(path_obj):
            ret_items.append(self.__get_fileitem(item))
        return ret_items

    def create_folder(self, fileitem: schemas.FileItem, name: str) -> Optional[schemas.FileItem]:
        """
        创建目录
        :param fileitem: 父目录
        :param name: 目录名
        """
        if not fileitem or not fileitem.path or not self._is_safe_single_name(name):
            logger.warn(f"【本地】创建目录参数非法：{getattr(fileitem, 'path', None)} / {name}")
            return None
        parent_obj = Path(fileitem.path)
        path_obj = parent_obj / name
        if not path_obj.exists():
            path_obj.mkdir(parents=True, exist_ok=True)
        return self.__get_diritem(path_obj)

    def get_folder(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取目录
        """
        if not path.exists():
            path.mkdir(parents=True, exist_ok=True)
        return self.__get_diritem(path)

    def get_item(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，不存在返回None
        """
        if not path.exists():
            return None
        if path.is_file():
            return self.__get_fileitem(path)
        return self.__get_diritem(path)

    def get_item_strict(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，无法确认状态时抛出 StorageQueryError。
        Path.exists() 会把部分 errno（如 EBADF/ELOOP）归入「不存在」，
        网络/FUSE 挂载抖动时会误判，这里用 stat 显式区分。
        """
        try:
            path.stat()
        except (FileNotFoundError, NotADirectoryError):
            return None
        except OSError as e:
            raise StorageQueryError(f"【本地】读取文件状态失败: {path} - {e}") from e
        try:
            return self.get_item(path)
        except OSError as e:
            raise StorageQueryError(f"【本地】读取文件信息失败: {path} - {e}") from e

    def detail(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取文件详情（按实际路径类型区分文件与目录）
        """
        if not fileitem or not fileitem.path:
            return None
        return self.get_item(Path(fileitem.path))

    def delete(self, fileitem: schemas.FileItem) -> bool:
        """
        删除文件或目录；先判软链避免目录软链/悬空软链残留，移除 ignore_errors 真实反馈失败。
        """
        if not fileitem or not fileitem.path:
            return False
        raw_path = str(fileitem.path)
        if any(part == ".." for part in raw_path.replace("\\", "/").split("/")):
            logger.warn(f"【本地】拒绝删除包含非法路径段的路径：{fileitem.path}")
            return False
        path_obj = Path(raw_path)
        if path_obj == path_obj.parent:
            logger.warn(f"【本地】不允许删除根目录：{fileitem.path}")
            return False
        if not path_obj.is_symlink() and not path_obj.exists():
            return True
        try:
            if path_obj.is_symlink() or path_obj.is_file():
                path_obj.unlink()
            else:
                shutil.rmtree(path_obj)
        except Exception as e:
            logger.error(f"【本地】删除文件失败：{e}")
            return False
        return not path_obj.is_symlink() and not path_obj.exists()

    def rename(self, fileitem: schemas.FileItem, name: str) -> bool:
        """
        重命名文件
        """
        if not fileitem or not fileitem.path or not self._is_safe_single_name(name):
            logger.warn(f"【本地】重命名参数非法：{getattr(fileitem, 'path', None)} -> {name}")
            return False
        path_obj = Path(fileitem.path)
        if not path_obj.is_symlink() and not path_obj.exists():
            return False
        try:
            path_obj.rename(path_obj.parent / name)
        except Exception as e:
            logger.error(f"【本地】重命名文件失败：{e}")
            return False
        return True

    def download(self, fileitem: schemas.FileItem, path: Path = None) -> Optional[Path]:
        """
        下载文件（校验本地文件存在性）
        """
        if not fileitem or not fileitem.path:
            return None
        local_path = Path(fileitem.path)
        if not local_path.exists() or not local_path.is_file():
            logger.warn(f"【本地】下载文件不存在：{fileitem.path}")
            return None
        return local_path

    @staticmethod
    def _copy_with_target_permissions(src: Path, dest: Path) -> Path:
        """
        复制文件内容和时间戳，并保留目标目录赋予新文件的权限。

        目标目录的默认权限或继承 ACL 应作为媒体库的访问策略，复制完成后不能再用
        源文件权限覆盖，否则部分文件系统会清除已继承的 ACL。

        :param src: 源文件路径
        :param dest: 目标文件路径
        :return: 目标文件路径
        """
        src = Path(src)
        dest = Path(dest)
        src_stat = src.stat()
        shutil.copyfile(src, dest)
        os.utime(dest, ns=(src_stat.st_atime_ns, src_stat.st_mtime_ns))
        return dest

    @staticmethod
    def _is_same_file(src: Path, dest: Path) -> bool:
        """
        判断两个路径是否指向同一物理文件（含符号链接/硬链接同 inode 场景）。
        """
        if not src.exists() or not dest.exists():
            return False
        try:
            return os.path.samefile(src, dest)
        except OSError:
            return False

    @staticmethod
    def _existing_path_for_probe(path: Path) -> Path:
        """
        为尚未创建的目标路径定位最近已存在的祖先目录，用于挂载类型与同盘检测。
        """
        if path.exists():
            return path
        for parent in path.parents:
            if parent.exists():
                return parent
        return path

    def _copy_with_progress(self, src: Path, dest: Path) -> bool:
        """
        分块复制文件并回调进度；取消或失败时清理未完成的残片文件。
        """
        if self._is_same_file(src, dest):
            return True
        src_stat = src.stat()
        total_size = src_stat.st_size
        copied_size = 0
        progress_callback = transfer_process(src.as_posix())
        completed = False
        try:
            with open(src, "rb") as fsrc, open(dest, "wb") as fdst:
                while True:
                    if global_vars.is_transfer_stopped(src.as_posix()):
                        logger.info(f"【本地】{src} 复制已取消！")
                        return False
                    buf = fsrc.read(self.chunk_size)
                    if not buf:
                        break
                    fdst.write(buf)
                    copied_size += len(buf)
                    # 更新进度
                    if progress_callback and total_size > 0:
                        percent = copied_size / total_size * 100
                        progress_callback(percent)
            os.utime(dest, ns=(src_stat.st_atime_ns, src_stat.st_mtime_ns))
            completed = True
            return True
        except Exception as e:
            logger.error(f"【本地】复制文件 {src} 失败：{e}")
            return False
        finally:
            if not completed and dest.exists() and not self._is_same_file(src, dest):
                try:
                    dest.unlink()
                except OSError:
                    pass
            progress_callback(100)

    def upload(
            self,
            fileitem: schemas.FileItem,
            path: Path,
            new_name: Optional[str] = None
    ) -> Optional[schemas.FileItem]:
        """
        上传文件（带进度）；同文件跳过覆写与删源防止自毁。
        """
        try:
            target_name = new_name or path.name
            if not self._is_safe_single_name(target_name):
                logger.warn(f"【本地】上传文件名非法：{target_name}")
                return None
            dir_path = Path(fileitem.path)
            target_path = dir_path / target_name
            if self._is_same_file(path, target_path):
                logger.debug(f"【本地】上传源与目标为同一文件，跳过覆写：{path}")
                return self.get_item(target_path)
            if self._copy_with_progress(path, target_path):
                # 上传删除源文件
                path.unlink()
                return self.get_item(target_path)
        except Exception as err:
            logger.error(f"【本地】移动文件失败：{err}")
        return None

    @staticmethod
    def __should_show_progress(src: Path, dest: Path):
        """
        是否显示进度条；对尚未创建的 dest 探测其最近已存在祖先目录。
        """
        src_probe = LocalStorage._existing_path_for_probe(src)
        dest_probe = LocalStorage._existing_path_for_probe(dest)
        src_isnetwork = SystemUtils.is_network_filesystem(src_probe)
        dest_isnetwork = SystemUtils.is_network_filesystem(dest_probe)
        if src_isnetwork and dest_isnetwork and SystemUtils.is_same_disk(src_probe, dest_probe):
            return True
        return False

    def copy(
            self,
            fileitem: schemas.FileItem,
            path: Path,
            new_name: str
    ) -> bool:
        """
        复制文件（带进度）
        """
        try:
            if not self._is_safe_single_name(new_name):
                logger.warn(f"【本地】复制目标文件名非法：{new_name}")
                return False
            src = Path(fileitem.path)
            dest = path / new_name
            if self._is_same_file(src, dest):
                return True
            if self.__should_show_progress(src, dest):
                if self._copy_with_progress(src, dest):
                    return True
            else:
                self._copy_with_target_permissions(src, dest)
                return True
        except Exception as err:
            logger.error(f"【本地】复制文件失败：{err}")
        return False

    def move(
            self,
            fileitem: schemas.FileItem,
            path: Path,
            new_name: str
    ) -> bool:
        """
        移动文件（带进度）
        """
        try:
            if not self._is_safe_single_name(new_name):
                logger.warn(f"【本地】移动目标文件名非法：{new_name}")
                return False
            src = Path(fileitem.path)
            dest = path / new_name
            if src == dest or self._is_same_file(src, dest):
                # 目标和源文件相同，直接返回成功，不做任何操作
                return True
            if self.__should_show_progress(src, dest):
                # 同盘网络文件系统（如同一 NFS/SMB 挂载）优先尝试原子 rename，失败再回退分块复制+删源
                try:
                    src.rename(dest)
                    return True
                except OSError as rename_err:
                    logger.debug(
                        f"【本地】同盘网络文件系统原子 rename 失败，回退分块复制：{src} -> {dest} ({rename_err})"
                    )
                if self._copy_with_progress(src, dest):
                    # 复制成功删除源文件
                    src.unlink()
                    return True
            else:
                shutil.move(src, dest, copy_function=self._copy_with_target_permissions)
                return True
        except Exception as err:
            logger.error(f"【本地】移动文件失败：{err}")
        return False

    def link(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        硬链接文件
        """
        file_path = Path(fileitem.path)
        code, message = SystemUtils.link(file_path, target_file)
        if code != 0:
            logger.error(f"【本地】硬链接文件失败：{message}")
            return False
        return True

    def softlink(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        软链接文件
        """
        file_path = Path(fileitem.path)
        code, message = SystemUtils.softlink(file_path, target_file)
        if code != 0:
            logger.error(f"【本地】软链接文件失败：{message}")
            return False
        return True

    def usage(self) -> Optional[schemas.StorageUsage]:
        """
        存储使用情况
        """
        directory_helper = DirectoryHelper()
        total_storage, free_storage = SystemUtils.space_usage(
            [Path(d.download_path) for d in directory_helper.get_local_download_dirs() if d.download_path] +
            [Path(d.library_path) for d in directory_helper.get_local_library_dirs() if d.library_path],
            btrfs_fsid_dedup=settings.BTRFS_FSID_DEDUP,
        )
        return schemas.StorageUsage(
            total=total_storage,
            available=free_storage
        )

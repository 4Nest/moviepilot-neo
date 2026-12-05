import posixpath
from pathlib import Path, PurePosixPath
from typing import Optional, Tuple, List, Dict, Sequence

from app import schemas
from app.chain import ChainBase
from app.core.config import settings
from app.helper.directory import DirectoryHelper
from app.log import logger
from app.schemas.exception import StorageQueryError
from app.schemas.types import MediaType


class StorageChain(ChainBase):
    """
    存储处理链
    """

    def save_config(self, storage: str, conf: dict) -> None:
        """
        保存存储配置
        """
        self.run_module("save_config", storage=storage, conf=conf)

    def reset_config(self, storage: str) -> None:
        """
        重置存储配置
        """
        self.run_module("reset_config", storage=storage)

    def generate_qrcode(self, storage: str) -> Optional[Tuple[dict, str]]:
        """
        生成二维码
        """
        return self.run_module("generate_qrcode", storage=storage)

    def generate_auth_url(self, storage: str) -> Optional[Tuple[dict, str]]:
        """
        生成 OAuth2 授权 URL
        """
        return self.run_module("generate_auth_url", storage=storage)

    def check_login(self, storage: str, **kwargs) -> Optional[Tuple[dict, str]]:
        """
        登录确认
        """
        return self.run_module("check_login", storage=storage, **kwargs)

    def list_files(self, fileitem: schemas.FileItem, recursion: bool = False) -> Optional[List[schemas.FileItem]]:
        """
        查询当前目录下所有目录和文件
        """
        return self.run_module("list_files", fileitem=fileitem, recursion=recursion)

    def any_files(self, fileitem: schemas.FileItem, extensions: list = None) -> Optional[bool]:
        """
        查询当前目录下是否存在指定扩展名任意文件
        """
        return self.run_module("any_files", fileitem=fileitem, extensions=extensions)

    def create_folder(self, fileitem: schemas.FileItem, name: str) -> Optional[schemas.FileItem]:
        """
        创建目录
        """
        return self.run_module("create_folder", fileitem=fileitem, name=name)

    def get_folder(self, storage: str, path: Path) -> Optional[schemas.FileItem]:
        """
        获取目录，不存在则递归创建
        """
        return self.run_module("get_folder", storage=storage, path=path)

    def download_file(self, fileitem: schemas.FileItem, path: Path = None) -> Optional[Path]:
        """
        下载文件
        :param fileitem: 文件项
        :param path: 本地保存路径
        """
        return self.run_module("download_file", fileitem=fileitem, path=path)

    def upload_file(self, fileitem: schemas.FileItem, path: Path,
                    new_name: Optional[str] = None) -> Optional[schemas.FileItem]:
        """
        上传文件
        :param fileitem: 保存目录项
        :param path: 本地文件路径
        :param new_name: 新文件名
        """
        return self.run_module("upload_file", fileitem=fileitem, path=path, new_name=new_name)

    def delete_file(self, fileitem: schemas.FileItem) -> Optional[bool]:
        """
        删除文件或目录
        """
        return self.run_module("delete_file", fileitem=fileitem)

    def rename_file(self, fileitem: schemas.FileItem, name: str) -> Optional[bool]:
        """
        重命名文件或目录
        """
        return self.run_module("rename_file", fileitem=fileitem, name=name)

    def exists(self, fileitem: schemas.FileItem) -> Optional[bool]:
        """
        判断文件或目录是否存在
        """
        return True if self.get_item(fileitem) else False

    def get_item(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        查询目录或文件
        """
        return self.get_file_item(storage=fileitem.storage, path=Path(fileitem.path))

    def get_file_item(self, storage: str, path: Path) -> Optional[schemas.FileItem]:
        """
        根据路径获取文件项
        """
        return self.run_module("get_file_item", storage=storage, path=path)

    def get_parent_item(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取上级目录项
        """
        return self.run_module("get_parent_item", fileitem=fileitem)

    def snapshot_storage(self, storage: str, path: Path,
                         last_snapshot_time: float = None, max_depth: int = 5) -> Optional[Dict[str, Dict]]:
        """
        快照存储
        :param storage: 存储类型
        :param path: 路径
        :param last_snapshot_time: 上次快照时间，用于增量快照
        :param max_depth: 最大递归深度，避免过深遍历
        """
        return self.run_module("snapshot_storage", storage=storage, path=path,
                               last_snapshot_time=last_snapshot_time, max_depth=max_depth)

    def storage_usage(self, storage: str) -> Optional[schemas.StorageUsage]:
        """
        存储使用情况
        """
        return self.run_module("storage_usage", storage=storage)

    def support_transtype(self, storage: str) -> Optional[dict]:
        """
        获取支持的整理方式
        """
        return self.run_module("support_transtype", storage=storage)

    def is_bluray_folder(self, fileitem: Optional[schemas.FileItem]) -> bool:
        """
        检查是否蓝光目录
        """
        if not fileitem or fileitem.type != "dir":
            return False
        if self.get_file_item(storage=fileitem.storage, path=Path(fileitem.path) / "BDMV"):
            return True
        if self.get_file_item(storage=fileitem.storage, path=Path(fileitem.path) / "CERTIFICATE"):
            return True
        return False

    @staticmethod
    def contains_bluray_subdirectories(fileitems: Optional[List[schemas.FileItem]]) -> bool:
        """
        判断是否包含蓝光必备的文件夹
        """
        required_files = {"BDMV", "CERTIFICATE"}
        return any(
            item.type == "dir" and item.name in required_files
            for item in fileitems or []
        )

    @staticmethod
    def _has_parent_traversal(raw_path: Optional[str]) -> bool:
        """
        检测原始路径中是否包含 `..` 路径段，避免绕过根目录与边界保护。
        """
        if not raw_path:
            return False
        parts = str(raw_path).replace("\\", "/").split("/")
        return any(part == ".." for part in parts)

    @staticmethod
    def _normalize_cleanup_path(raw_path: Optional[str]) -> Path:
        """
        规范化待清理路径，消除 `.`、`..` 与重复斜杠后再做层级深度与归属比较。
        """
        if not raw_path:
            return Path("")
        normalized = posixpath.normpath(str(raw_path).replace("\\", "/"))
        if normalized.startswith("//"):
            normalized = "/" + normalized.lstrip("/")
        if normalized == ".":
            return Path("")
        return Path(normalized)

    @staticmethod
    def _sanitize_category_parts(category: str) -> Tuple[str, ...]:
        """
        清理分类名中的前导斜杠与非法路径段，防止 joinpath 丢弃 root 或目录穿越。
        """
        cleaned = str(category).replace("\\", "/").strip("/")
        if not cleaned:
            return ()
        return tuple(
            part
            for part in PurePosixPath(cleaned).parts
            if part not in ("", "/", ".", "..")
        )

    @staticmethod
    def _collect_category_names(
        media_categories: Optional[Dict[str, Sequence[str]]],
        media_type: Optional[str],
    ) -> List[str]:
        """按媒体类型汇总已配置的分类目录名称。"""
        if not isinstance(media_categories, dict):
            return []
        if media_type and media_type in media_categories:
            return [str(name) for name in (media_categories.get(media_type) or []) if name]
        result: List[str] = []
        for names in media_categories.values():
            for name in names or []:
                if name and str(name) not in result:
                    result.append(str(name))
        return result

    def _resolve_directory_cleanup_root(
        self,
        target_dir_path: Path,
        root: Path,
        directory: schemas.TransferDirectoryConf,
        *,
        is_library: bool,
        media_categories_cache: List[Optional[Dict[str, Sequence[str]]]],
    ) -> Path:
        """
        推算单条目录配置命中的最深共享目录边界（根目录、类型目录及一级/自动分类目录）。

        :param target_dir_path: 待清理目录路径（文件取其父目录，目录取自身）
        :param root: 当前命中的配置根路径（下载目录或媒体库目录）
        :param directory: 目录配置对象
        :param is_library: True 表示媒体库目录，False 表示下载目录
        :param media_categories_cache: 惰性加载的分类字典单元素缓存
        :return: 不得删除的共享目录边界路径
        """
        media_type = getattr(directory, "media_type", None)
        if is_library:
            type_folder = bool(getattr(directory, "library_type_folder", False))
        else:
            type_folder = bool(not media_type and getattr(directory, "download_type_folder", False))

        valid_media_types = {item.value for item in MediaType}
        relative_parts = target_dir_path.relative_to(root).parts
        if type_folder and relative_parts:
            first_part = relative_parts[0]
            if (media_type and first_part == media_type) or (
                not media_type and first_part in valid_media_types
            ):
                media_type = first_part
                root = root / first_part

        category_folder = bool(
            getattr(directory, "library_category_folder", False)
            if is_library
            else getattr(directory, "download_category_folder", False)
        )
        fixed_category = getattr(directory, "media_category", None)
        if not category_folder or (fixed_category and not is_library):
            return root

        if fixed_category:
            fixed_parts = self._sanitize_category_parts(str(fixed_category))
            if not fixed_parts:
                return root
            category_root = root.joinpath(*fixed_parts)
            return category_root if target_dir_path.is_relative_to(category_root) else root

        if not media_categories_cache:
            try:
                loaded = self.media_category()
            except Exception as err:
                logger.debug(f"加载媒体分类策略失败，将按保守一级目录边界保护：{err}")
                loaded = None
            media_categories_cache.append(loaded if isinstance(loaded, dict) else {})

        matched_roots = [root]
        for category_name in self._collect_category_names(media_categories_cache[0], media_type):
            category_parts = self._sanitize_category_parts(category_name)
            if not category_parts:
                continue
            category_root = root.joinpath(*category_parts)
            if target_dir_path.is_relative_to(category_root):
                matched_roots.append(category_root)
        if len(matched_roots) > 1:
            return max(matched_roots, key=lambda path: len(path.parts))

        # 分类策略可能已改名或删除，保守保留紧邻根目录的第一层共享分类子目录。
        remaining_parts = target_dir_path.relative_to(root).parts
        return root / remaining_parts[0] if remaining_parts else root

    def _get_media_cleanup_root(self, fileitem: schemas.FileItem) -> Optional[Path]:
        """
        返回同一存储下匹配当前文件项的最深共享根目录、类型目录或分类目录边界。

        :param fileitem: 待删除的媒体文件项或目录项
        :return: 受保护的共享目录边界；未命中任何配置目录时返回 None
        """
        fileitem_path = self._normalize_cleanup_path(fileitem.path)
        target_dir_path = fileitem_path if fileitem.type == "dir" else fileitem_path.parent
        item_storage = fileitem.storage or "local"
        media_categories_cache: List[Optional[Dict[str, Sequence[str]]]] = []
        protected_roots: List[Path] = []

        for directory in DirectoryHelper().get_dirs():
            candidates = (
                (False, getattr(directory, "storage", None), getattr(directory, "download_path", None)),
                (True, getattr(directory, "library_storage", None), getattr(directory, "library_path", None)),
            )
            for is_library, storage, raw_path in candidates:
                if not raw_path or (storage or "local") != item_storage:
                    continue
                root = self._normalize_cleanup_path(raw_path)
                if not target_dir_path.is_relative_to(root):
                    continue
                protected_roots.append(
                    self._resolve_directory_cleanup_root(
                        target_dir_path=target_dir_path,
                        root=root,
                        directory=directory,
                        is_library=is_library,
                        media_categories_cache=media_categories_cache,
                    )
                )

        return max(protected_roots, key=lambda path: len(path.parts), default=None)

    def delete_media_file(self, fileitem: schemas.FileItem, delete_self: bool = True) -> bool:
        """
        删除媒体文件，以及不含媒体文件的目录。

        向上清理空目录时止于同一存储的受保护目录集合（配置根目录、类型目录及一级分类目录），
        防止删空最后一部影片时误删共享分类目录。
        """
        media_exts = settings.RMT_MEDIAEXT + settings.DOWNLOAD_TMPEXT + settings.RMT_SUBEXT + settings.RMT_AUDIOEXT
        if not fileitem or not fileitem.path or self._has_parent_traversal(fileitem.path):
            logger.warn(f"【{getattr(fileitem, 'storage', None)}】{getattr(fileitem, 'path', None)} 路径非法，不允许删除")
            return False
        fileitem_path = self._normalize_cleanup_path(fileitem.path)
        if len(fileitem_path.parts) <= 2:
            logger.warn(f"【{fileitem.storage}】{fileitem.path} 根目录或一级目录不允许删除")
            return False
        bluray_deleted = False
        if fileitem.type == "dir":
            # 本身是目录
            if self.is_bluray_folder(fileitem):
                logger.warn(f"正在删除蓝光原盘目录：【{fileitem.storage}】{fileitem.path}")
                if not self.delete_file(fileitem):
                    logger.warn(f"【{fileitem.storage}】{fileitem.path} 删除失败")
                    return False
                bluray_deleted = True

        elif delete_self:
            # 本身是文件，需要删除文件
            logger.warn(f"正在删除文件【{fileitem.storage}】{fileitem.path}")
            if not self.delete_file(fileitem):
                logger.warn(f"【{fileitem.storage}】{fileitem.path} 删除失败")
                return False

        # 检查和删除上级空目录（蓝光目录已删除自身，直接从其父目录开始向上清理防双删）
        dir_item = (
            self.get_parent_item(fileitem)
            if (fileitem.type != "dir" or bluray_deleted)
            else fileitem
        )
        if not dir_item:
            logger.warn(f"【{fileitem.storage}】{fileitem.path} 上级目录不存在")
            return True

        # 推算同一存储下的受保护共享目录边界（根目录、类型目录及分类目录）
        associated_dir = self._get_media_cleanup_root(fileitem)

        while dir_item and dir_item.path and not self._has_parent_traversal(dir_item.path):
            normalized_dir = self._normalize_cleanup_path(dir_item.path)
            if len(normalized_dir.parts) <= 2:
                break

            # 命中受保护共享目录边界或其祖先目录时立即停止，不删除共享结构
            if associated_dir and associated_dir.is_relative_to(normalized_dir):
                logger.debug(f"【{dir_item.storage}】{dir_item.path} 位于资源或媒体库目录结构中，不删除")
                break

            if not associated_dir:
                try:
                    sub_items = self.list_files(dir_item, recursion=False)
                except StorageQueryError as err:
                    logger.warn(f"【{dir_item.storage}】{dir_item.path} 目录查询失败，停止向上清理：{err}")
                    break
                if sub_items is None or len(sub_items) > 0:
                    logger.debug(f"【{dir_item.storage}】{dir_item.path} 不是空目录或查询失败，不删除")
                    break

            try:
                has_media = self.any_files(dir_item, extensions=media_exts)
            except StorageQueryError as err:
                logger.warn(f"【{dir_item.storage}】{dir_item.path} 媒体检查失败，停止向上清理：{err}")
                break
            if has_media is not False:
                logger.debug(f"【{dir_item.storage}】{dir_item.path} 存在媒体文件或检查失败，不删除")
                break

            # 删除空目录并继续处理父目录
            logger.warn(f"【{dir_item.storage}】{dir_item.path} 不存在其它媒体文件，正在删除空目录")
            if not self.delete_file(dir_item):
                logger.warn(f"【{dir_item.storage}】{dir_item.path} 删除失败")
                return False
            dir_item = self.get_parent_item(dir_item)

        return True

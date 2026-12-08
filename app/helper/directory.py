import re
from pathlib import Path, PurePath, PurePosixPath, PureWindowsPath
from typing import Callable, Dict, List, Optional, Sequence, Set, Tuple

from pydantic import ValidationError

from app import schemas
from app.core.context import MediaInfo
from app.db.systemconfig_oper import SystemConfigOper
from app.log import logger
from app.schemas.types import MediaType, StorageSchema, SystemConfigKey
from app.utils.system import SystemUtils

JINJA2_VAR_PATTERN = re.compile(r"\{\{.*?}}", re.DOTALL)
WINDOWS_DRIVE_PATTERN = re.compile(r"^[A-Za-z]:[\\/]")
WINDOWS_DRIVE_PREFIX_PATTERN = re.compile(r"^[A-Za-z]:")


def build_media_library_path(
    directory: schemas.TransferDirectoryConf,
    media: MediaInfo,
    *,
    need_type_folder: Optional[bool] = None,
    need_category_folder: Optional[bool] = None,
) -> Path:
    """
    按媒体库目录开关、媒体类型和分类配置构造最终媒体库目标父目录。

    仅拼接目录路径，不访问文件系统也不创建目录。

    :param directory: 包含媒体库根路径和类型/分类开关的目录配置
    :param media: 用于确定类型目录和自动分类的媒体信息
    :param need_type_folder: 是否添加类型目录；None 时沿用目录配置
    :param need_category_folder: 是否添加分类目录；None 时沿用目录配置
    :return: 拼接后的媒体库目标父目录路径
    :raises ValueError: 目录未配置媒体库根路径
    """
    if not directory.library_path:
        raise ValueError("媒体库目录路径为空")
    if need_type_folder is None:
        need_type_folder = directory.library_type_folder
    if need_category_folder is None:
        need_category_folder = directory.library_category_folder
    if not directory.media_type and need_type_folder and media.type:
        # 一级自动分类
        library_dir = Path(directory.library_path) / media.type.value
    elif directory.media_type and need_type_folder:
        # 一级手动分类
        library_dir = Path(directory.library_path) / directory.media_type
    else:
        library_dir = Path(directory.library_path)
    if (
        not directory.media_category
        and need_category_folder
        and media.category
    ):
        # 二级自动分类
        library_dir = library_dir / media.category
    elif directory.media_category and need_category_folder:
        # 二级手动分类
        library_dir = library_dir / directory.media_category
    return library_dir


def build_download_classification_path(
    root_path: Path,
    dir_info: schemas.TransferDirectoryConf,
    media_info: Optional[MediaInfo],
) -> Path:
    """
    按下载目录配置拼装媒体类型与媒体类别子目录。

    与媒体库路径构造保持单一事实源，仅在目录本身未锁定类型/类别且对应开关开启时追加子目录。

    :param root_path: 下载根目录路径
    :param dir_info: 下载目录配置
    :param media_info: 待下载媒体信息
    :return: 拼装后的媒体下载目录路径
    """
    download_dir = root_path
    if not dir_info or not media_info:
        return download_dir
    if not dir_info.media_type and dir_info.download_type_folder and media_info.type:
        download_dir = download_dir / media_info.type.value
    if (
        not dir_info.media_category
        and dir_info.download_category_folder
        and media_info.category
    ):
        download_dir = download_dir / media_info.category
    return download_dir


def collect_shared_download_roots(
    file_path: Path,
    download_dirs: Sequence[schemas.TransferDirectoryConf],
    category_loader: Optional[Callable[[], Optional[Dict[str, Sequence[str]]]]] = None,
) -> Set[str]:
    """
    按统一下载目录分类口径推算给定文件路径命中的全部共享下载根目录边界。

    父目录兜底回查下载历史时不得越过这些共享边界（下载根目录、自动类型目录、自动类别目录），
    防止单文件或无子目录种子记录污染同级其它文件。

    :param file_path: 待检查的文件路径
    :param download_dirs: 已配置的下载目录列表
    :param category_loader: 可选的媒体分类惰性加载回调，避免 helper 层逆向依赖 chain 层
    :return: 命中该文件的共享下载根目录 POSIX 路径集合
    """
    shared_roots: Set[str] = set()
    media_type_dirs = {mtype.value for mtype in MediaType}
    media_categories: Optional[Dict[str, Sequence[str]]] = None

    for dir_info in download_dirs or ():
        if not dir_info or not dir_info.download_path:
            continue

        download_root = Path(dir_info.download_path)
        if not file_path.is_relative_to(download_root):
            continue

        shared_roots.add(download_root.as_posix())
        relative_parts = file_path.relative_to(download_root).parts
        current_root = download_root
        part_index = 0
        media_type = dir_info.media_type

        if (
            not dir_info.media_type
            and dir_info.download_type_folder
            and len(relative_parts) > part_index
            and relative_parts[part_index] in media_type_dirs
        ):
            current_root = current_root / relative_parts[part_index]
            shared_roots.add(current_root.as_posix())
            media_type = relative_parts[part_index]
            part_index += 1

        if (
            not dir_info.media_category
            and dir_info.download_category_folder
            and len(relative_parts) > part_index
        ):
            category_root = current_root / relative_parts[part_index]
            shared_roots.add(category_root.as_posix())
            if media_categories is None:
                media_categories = (category_loader() if category_loader else None) or {}
            if media_type:
                category_names = media_categories.get(media_type, [])
            else:
                category_names = {
                    category
                    for categories in media_categories.values()
                    for category in categories
                }
            category_paths = sorted(
                (Path(category).parts for category in category_names if category),
                key=len,
            )
            for category_parts in category_paths:
                relative_category_parts = tuple(
                    relative_parts[part_index:part_index + len(category_parts)]
                )
                if relative_category_parts != category_parts:
                    continue
                category_root = current_root
                for category_part in category_parts:
                    category_root = category_root / category_part
                    shared_roots.add(category_root.as_posix())

    return shared_roots


class DirectoryHelper:
    """
    下载目录/媒体库目录帮助类
    """

    @staticmethod
    def get_dirs() -> List[schemas.TransferDirectoryConf]:
        """
        获取所有下载目录
        """
        dir_confs = SystemConfigOper().get(SystemConfigKey.Directories)
        if not dir_confs:
            return []
        if not isinstance(dir_confs, list):
            logger.warning(f"Directories 配置格式无效（{type(dir_confs).__name__}），已忽略")
            return []
        allowed_fields = set(schemas.TransferDirectoryConf.model_fields.keys())
        result: List[schemas.TransferDirectoryConf] = []
        for conf in dir_confs:
            if not isinstance(conf, dict):
                logger.warning(f"Directories 配置项格式不正确，已跳过：{conf!r}")
                continue
            try:
                result.append(schemas.TransferDirectoryConf(**conf))
            except ValidationError as err:
                extra_keys = sorted(set(conf.keys()) - allowed_fields)
                if extra_keys:
                    filtered = {k: v for k, v in conf.items() if k in allowed_fields}
                    try:
                        result.append(schemas.TransferDirectoryConf(**filtered))
                        logger.warning(
                            f"Directories 配置 {conf.get('name') or conf.get('download_path')!r} "
                            f"包含未识别字段 {', '.join(extra_keys)}，已忽略多余字段加载"
                        )
                        continue
                    except ValidationError as retry_err:
                        err = retry_err
                logger.error(
                    f"Directories 配置 {conf.get('name') or conf.get('download_path')!r} "
                    f"校验失败，已跳过：{err}"
                )
        return result

    def get_download_dirs(self) -> List[schemas.TransferDirectoryConf]:
        """
        获取所有下载目录
        """
        return sorted([d for d in self.get_dirs() if d.download_path], key=lambda x: x.priority or 0)

    def get_download_dir(self, media: Optional[MediaInfo]) -> Optional[schemas.TransferDirectoryConf]:
        """
        按配置优先级返回首个媒体条件匹配且具有下载路径的目录

        :param media: 待下载媒体信息
        :return: 可用的下载目录配置，无匹配时返回 None
        """
        media_type = media.type.value if media and media.type else None
        for directory in self.get_download_dirs():
            if not media_type or not directory.media_type:
                return directory
            if directory.media_type != media_type:
                continue
            if not directory.media_category or directory.media_category == media.category:
                return directory
        return None

    def get_local_download_dirs(self) -> List[schemas.TransferDirectoryConf]:
        """
        获取所有本地的可下载目录
        """
        return [d for d in self.get_download_dirs() if d.storage == "local"]

    @staticmethod
    def build_download_path(
        root_path: Path,
        dir_info: schemas.TransferDirectoryConf,
        media_info: Optional[MediaInfo],
    ) -> Path:
        """
        按下载目录配置拼接媒体类型与类别子目录。

        :param root_path: 下载根目录路径
        :param dir_info: 下载目录配置
        :param media_info: 媒体信息
        :return: 拼接后的媒体下载目录路径
        """
        return build_download_classification_path(
            root_path=root_path,
            dir_info=dir_info,
            media_info=media_info,
        )

    def get_shared_download_roots(
        self,
        file_path: Path,
        category_loader: Optional[Callable[[], Optional[Dict[str, Sequence[str]]]]] = None,
    ) -> Set[str]:
        """
        基于当前已配置的下载目录推算文件命中的共享下载根目录边界集合。

        :param file_path: 待检查文件路径
        :param category_loader: 可选的媒体分类惰性加载回调
        :return: 共享下载根目录 POSIX 路径集合
        """
        return collect_shared_download_roots(
            file_path=file_path,
            download_dirs=self.get_download_dirs(),
            category_loader=category_loader,
        )

    def get_download_dir_by_save_path(
            self,
            media: Optional[MediaInfo],
            save_path: str,
    ) -> Optional[schemas.TransferDirectoryConf]:
        """
        按媒体信息和精确保存根路径匹配下载目录配置。

        仅配置根目录本身继承自动分类规则；根目录下的自定义子目录保持调用方指定的完整路径。

        :param media: 媒体信息
        :param save_path: 已选择的下载保存目录，支持本地路径或远端 FileURI
        :return: 匹配的下载目录配置
        """
        value = str(save_path or "").strip()
        try:
            storage, raw_path = _split_file_uri(value)
            target_style, target_path = _normalize_download_path(raw_path, storage)
        except ValueError:
            return None

        media_type = media.type.value if media else None
        for dir_info in self.get_download_dirs():
            root = _normalize_download_root(dir_info)
            if not root:
                continue
            root_storage, root_style, root_path = root
            if storage != root_storage or target_style != root_style or target_path != root_path:
                continue
            if not media_type or not dir_info.media_type:
                return dir_info
            if dir_info.media_type == media_type and not dir_info.media_category:
                return dir_info
            if dir_info.media_type == media_type and dir_info.media_category == media.category:
                return dir_info
        return None

    def get_library_dirs(self) -> List[schemas.TransferDirectoryConf]:
        """
        获取所有媒体库目录
        """
        return sorted([d for d in self.get_dirs() if d.library_path], key=lambda x: x.priority or 0)

    def get_local_library_dirs(self) -> List[schemas.TransferDirectoryConf]:
        """
        获取所有本地的媒体库目录
        """
        return [d for d in self.get_library_dirs() if d.library_storage == "local"]

    def get_dir(self, media: Optional[MediaInfo], include_unsorted: Optional[bool] = False,
                storage: Optional[str] = None, src_path: Path = None,
                target_storage: Optional[str] = None, dest_path: Path = None
                ) -> Optional[schemas.TransferDirectoryConf]:
        """
        根据媒体信息获取下载目录、媒体库目录配置
        :param media: 媒体信息
        :param include_unsorted: 包含不整理目录
        :param storage: 源存储类型
        :param target_storage: 目标存储类型
        :param src_path: 源目录，有值时直接匹配
        :param dest_path: 目标目录，有值时直接匹配
        """
        # 电影/电视剧
        media_type = media.type.value if media else None
        dirs = self.get_dirs()

        # 如果存在源目录，并源目录为任一下载目录的子目录时，则进行源目录匹配，否则，允许源目录按同盘优先的逻辑匹配
        matching_dirs = [
            d for d in dirs if d.download_path and src_path.is_relative_to(d.download_path)
        ] if src_path else []
        # 根据是否有匹配的源目录，决定要考虑的目录集合
        dirs_to_consider = matching_dirs if matching_dirs else dirs

        # 已匹配的目录
        matched_dirs: List[schemas.TransferDirectoryConf] = []
        # 按照配置顺序查找
        for d in dirs_to_consider:
            # 没有启用整理的目录
            if not d.monitor_type and not include_unsorted:
                continue
            # 源存储类型不匹配
            if storage and d.storage != storage:
                continue
            # 目标存储类型不匹配
            if target_storage and d.library_storage != target_storage:
                continue
            # 有目标目录时，目标目录不匹配媒体库目录
            if dest_path and (not d.library_path or dest_path != Path(d.library_path)):
                continue
            # 目录类型为全部的，符合条件
            if not media_type or not d.media_type:
                matched_dirs.append(d)
                continue
            # 目录类型相等，目录类别为全部，符合条件
            if d.media_type == media_type and not d.media_category:
                matched_dirs.append(d)
                continue
            # 目录类型相等，目录类别相等，符合条件
            if d.media_type == media_type and d.media_category == media.category:
                matched_dirs.append(d)
                continue
        if matched_dirs:
            if src_path:
                # 优先源目录同盘
                for matched_dir in matched_dirs:
                    if not matched_dir.download_path:
                        continue
                    matched_path = Path(matched_dir.download_path)
                    if self._is_same_source((src_path, storage or "local"), (matched_path, matched_dir.library_storage)):
                        return matched_dir
            return matched_dirs[0]
        return None

    @staticmethod
    def _is_same_source(src: Tuple[Path, str],  tar: Tuple[Path, str]) -> bool:
        """
        判断源目录和目标目录是否在同一存储盘

        :param src: 源目录路径和存储类型
        :param tar: 目标目录路径和存储类型
        :return: 是否在同一存储盘
        """
        src_path, src_storage = src
        tar_path, tar_storage = tar
        if "local" == tar_storage == src_storage:
            return SystemUtils.is_same_disk(src_path, tar_path)
        # 网络存储，直接比较类型
        return src_storage == tar_storage

    @staticmethod
    def get_media_root_path(rename_format: str, rename_path: Path) -> Optional[Path]:
        """
        获取重命名后的媒体文件根路径

        :param rename_format: 重命名格式
        :param rename_path: 重命名后的路径
        :return: 媒体文件根路径
        """
        if not rename_format:
            logger.error("重命名格式不能为空")
            return None
        # 计算重命名中的文件夹层数
        rename_list = rename_format.split("/")
        rename_format_level = len(rename_list) - 1
        # 反向查找标题参数所在层
        for level, name in enumerate(reversed(rename_list)):
            if level == 0:
                # 跳过文件名的标题参数
                continue
            matchs = JINJA2_VAR_PATTERN.findall(name)
            if not matchs:
                continue
            # 处理特例，有的人重命名的第一层是年份、分辨率
            if (any("title" in m for m in matchs)
                and not any("season" in m for m in matchs)):
                # 找出最后一层含有标题且不含季参数的目录作为媒体根目录
                rename_format_level = level
                break
        else:
            # 假定第一层目录是媒体根目录
            logger.warn(f"重命名格式 {rename_format} 缺少标题目录")
        if rename_format_level > len(rename_path.parents):
            # 通常因为路径以/结尾，被Path规范化删除了
            logger.error(f"路径 {rename_path} 不匹配重命名格式 {rename_format}")
            return None
        if rename_format_level <= 0:
            # 所有媒体文件都存在一个目录内的特殊需求
            rename_format_level = 1
        # 媒体根路径
        media_root = rename_path.parents[rename_format_level - 1]
        return media_root


def _split_file_uri(value: str) -> Tuple[str, str]:
    """
    拆分 FileURI 字符串，保留原始路径用于安全校验。
    """
    for storage in StorageSchema:
        protocol = f"{storage.value}:"
        if value.startswith(protocol):
            return storage.value, value[len(protocol):]
    return "local", value


def _normalize_safe_posix_path(raw_path: str) -> PurePosixPath:
    """
    规范化保存目录路径，并拒绝跨目录或跨平台歧义写法。
    """
    if not raw_path:
        raise ValueError("保存路径不能为空")
    if "\\" in raw_path:
        raise ValueError("保存路径不能包含反斜杠")
    if raw_path.startswith("//"):
        raise ValueError("保存路径不能使用 UNC 路径")
    if WINDOWS_DRIVE_PATTERN.match(raw_path):
        raise ValueError("保存路径不能使用 Windows 盘符路径")
    if not raw_path.startswith("/"):
        raise ValueError("保存路径必须是绝对路径")

    path = PurePosixPath(raw_path)
    parts = [part for part in path.parts if part != "/"]
    if ".." in parts:
        raise ValueError("保存路径不能包含上级目录")
    if parts and re.fullmatch(r"[A-Za-z]:", parts[0]):
        raise ValueError("保存路径不能使用 Windows 盘符路径")
    return path


def _normalize_safe_windows_path(raw_path: str) -> PureWindowsPath:
    """
    按 Windows 语义规范化盘符绝对路径，两种分隔符均参与已配置下载根的范围校验。

    不依赖 MoviePilot 宿主操作系统；UNC、盘符相对路径和上级目录仍不允许。
    """
    if not raw_path:
        raise ValueError("保存路径不能为空")
    if raw_path.startswith(("//", "\\\\")):
        raise ValueError("保存路径不能使用 UNC 路径")
    if not WINDOWS_DRIVE_PATTERN.match(raw_path):
        raise ValueError("保存路径必须是 Windows 绝对路径")

    path = PureWindowsPath(raw_path)
    if ".." in path.parts:
        raise ValueError("保存路径不能包含上级目录")
    return path


def _normalize_download_path(raw_path: str, storage: str) -> Tuple[str, PurePath]:
    """
    按存储类型解析下载路径，本地允许 POSIX 或已配置的 Windows drive，远端保持 FileURI POSIX 语义。
    """
    path_value = str(raw_path or "").strip()
    if storage == "local" and WINDOWS_DRIVE_PREFIX_PATTERN.match(path_value):
        return "windows", _normalize_safe_windows_path(path_value)
    return "posix", _normalize_safe_posix_path(path_value)


def _download_path_uri(storage: str, path: PurePath) -> str:
    """
    生成可传给下载器的 save_path，保持 /download/paths 暴露的本地和远端路径风格。
    """
    path_value = path.as_posix()
    if storage == "local":
        return path_value
    return schemas.FileURI(storage=storage, path=path_value).uri


def _normalize_download_root(dir_info: schemas.TransferDirectoryConf) -> Optional[Tuple[str, str, PurePath]]:
    """
    读取下载目录配置中的根路径；无效配置不参与用户 save_path allowlist。
    """
    if not dir_info.download_path:
        return None
    storage = dir_info.storage or "local"
    try:
        path_style, root_path = _normalize_download_path(dir_info.download_path, storage)
        return storage, path_style, root_path
    except ValueError as err:
        logger.warning(f"跳过无效下载目录配置：{str(err)}")
        return None


def validate_download_save_path(save_path: str) -> str:
    """
    校验用户传入的下载保存目录，/download/paths 暴露的下载目录配置是允许写入的公共合同。

    :param save_path: 下载保存目录，支持本地 /path、远端 <storage>:/path 和旧版订阅中的无前缀远程路径
    :return: 可直接传给下载接口的规范化保存目录
    """
    value = str(save_path or "").strip()
    if not value:
        raise ValueError("保存路径不能为空")
    has_storage_prefix = any(value.startswith(f"{item.value}:") for item in StorageSchema)
    storage, raw_path = _split_file_uri(value)
    if not str(raw_path or "").strip():
        raise ValueError("保存路径不能为空")
    target_style, target_path = _normalize_download_path(raw_path, storage)

    download_roots = []
    for dir_info in DirectoryHelper().get_download_dirs():
        root = _normalize_download_root(dir_info)
        if root:
            download_roots.append(root)

    for root_storage, root_style, root_path in download_roots:
        if storage != root_storage:
            continue
        if target_style != root_style:
            continue
        if target_path == root_path or target_path.is_relative_to(root_path):
            return _download_path_uri(storage, target_path)

    # 旧版订阅界面只持久化 download_path，需要从已配置根目录恢复远程存储类型。
    if (not has_storage_prefix
            and storage == StorageSchema.Local.value
            and target_style == "posix"):
        for root_storage, root_style, root_path in download_roots:
            if root_storage == StorageSchema.Local.value or target_style != root_style:
                continue
            if target_path == root_path or target_path.is_relative_to(root_path):
                return _download_path_uri(root_storage, target_path)

    raise ValueError("保存路径不在允许的下载目录范围内")

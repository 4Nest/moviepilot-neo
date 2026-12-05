from abc import ABCMeta, abstractmethod
from pathlib import Path, PurePosixPath
from typing import Optional, List, Dict, Tuple, Callable, Union
from urllib.parse import urlparse

from tqdm import tqdm

from app import schemas
from app.helper.progress import ProgressHelper
from app.helper.storage import StorageHelper
from app.log import logger
from app.schemas.exception import StorageQueryError
from app.utils.crypto import HashUtils

__all__ = ["StorageBase", "StorageQueryError", "transfer_process"]


def transfer_process(path: str) -> Callable[[int | float], None]:
    """
    传输进度回调
    """
    pbar = tqdm(total=100, desc="进度", unit="%")
    progress = ProgressHelper(HashUtils.md5(path))
    progress.start()
    closed = False

    def update_progress(percent: Union[int, float]) -> None:
        """
        更新进度百分比（重复调用 100 时保持幂等）
        """
        nonlocal closed
        if closed:
            return
        percent_value = round(percent, 2) if isinstance(percent, float) else percent
        pbar.n = percent_value
        # 更新进度
        pbar.refresh()
        progress.update(value=percent_value, text=f"{path} 进度：{percent_value}%")
        # 完成时结束
        if percent_value >= 100:
            closed = True
            progress.end()
            pbar.close()

    return update_progress


class StorageBase(metaclass=ABCMeta):
    """
    存储基类
    """
    schema = None
    transtype = {}
    snapshot_check_folder_modtime = True

    def __init__(self):
        self.storagehelper = StorageHelper()

    @abstractmethod
    def init_storage(self):
        """
        初始化
        """
        pass

    def generate_qrcode(self, *args, **kwargs) -> Optional[Tuple[dict, str]]:
        pass

    def generate_auth_url(self, *args, **kwargs) -> Optional[Tuple[dict, str]]:
        """
        生成 OAuth2 授权 URL
        """
        return {}, "此存储不支持 OAuth2 授权"

    def check_login(self, *args, **kwargs) -> Optional[Dict[str, str]]:
        pass

    def get_config(self) -> Optional[schemas.StorageConf]:
        """
        获取配置
        """
        return self.storagehelper.get_storage(self.schema.value)

    def get_conf(self) -> dict:
        """
        获取配置
        """
        conf = self.get_config()
        return conf.config if conf else {}

    def set_config(self, conf: dict):
        """
        设置配置
        """
        self.storagehelper.set_storage(self.schema.value, conf)
        self.init_storage()

    def support_transtype(self) -> dict:
        """
        支持的整理方式
        """
        return self.transtype

    def is_support_transtype(self, transtype: str) -> bool:
        """
        是否支持整理方式
        """
        return transtype in self.transtype

    def reset_config(self):
        """
        重置置配置
        """
        self.storagehelper.reset_storage(self.schema.value)
        self.init_storage()

    @staticmethod
    def _is_safe_single_name(name: Optional[str]) -> bool:
        """
        校验文件名或目录名是否为单一安全名称，拒绝空名、路径分隔符与目录穿越段。
        """
        if not name or not isinstance(name, str):
            return False
        if name in (".", ".."):
            return False
        if "/" in name or "\\" in name or "\x00" in name:
            return False
        return True

    @staticmethod
    def _is_same_origin(url: str, base_url: str) -> bool:
        """
        判断目标下载 URL 与存储服务基础 URL 是否同源，防止向第三方 CDN/直链泄露鉴权头。
        """
        if not url or not base_url:
            return False
        parsed_url = urlparse(url)
        parsed_base = urlparse(base_url)
        if not parsed_url.scheme or not parsed_url.hostname:
            return False
        if not parsed_base.scheme or not parsed_base.hostname:
            return False

        def _effective_port(parsed) -> Optional[int]:
            if parsed.port is not None:
                return parsed.port
            if parsed.scheme.lower() == "https":
                return 443
            if parsed.scheme.lower() == "http":
                return 80
            return None

        return (
            parsed_url.scheme.lower() == parsed_base.scheme.lower()
            and parsed_url.hostname.lower() == parsed_base.hostname.lower()
            and _effective_port(parsed_url) == _effective_port(parsed_base)
        )

    @staticmethod
    def _safe_download_name(name: Optional[str]) -> Optional[str]:
        """
        提取可安全落盘的文件名。
        """
        if not name:
            return None

        safe_name = PurePosixPath(str(name).replace("\\", "/")).name
        if safe_name in ("", ".", ".."):
            return None
        return safe_name

    def _build_download_path(
        self, fileitem: schemas.FileItem, path: Path
    ) -> Optional[Path]:
        """
        构造本地下载路径，避免远端文件名携带目录片段时越过目标目录。
        """
        safe_name = self._safe_download_name(fileitem.name)
        if not safe_name:
            logger.error(f"【存储】下载文件名无效：{fileitem.name}")
            return None

        local_path = path / safe_name
        try:
            local_path.resolve().relative_to(path.resolve())
        except ValueError:
            logger.error(f"【存储】下载路径越界：{fileitem.name} -> {local_path}")
            return None
        return local_path

    @abstractmethod
    def check(self) -> bool:
        """
        检查存储是否可用
        """
        pass

    @abstractmethod
    def list(self, fileitem: schemas.FileItem) -> List[schemas.FileItem]:
        """
        浏览文件
        """
        pass

    @abstractmethod
    def create_folder(self, fileitem: schemas.FileItem, name: str) -> Optional[schemas.FileItem]:
        """
        创建目录
        :param fileitem: 父目录
        :param name: 目录名
        """
        pass

    @abstractmethod
    def get_folder(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取目录，如目录不存在则创建
        """
        pass

    @abstractmethod
    def get_item(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，不存在返回None
        """
        pass

    def get_item_strict(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，确认不存在返回None；无法确认状态时抛出 StorageQueryError。
        默认实现不区分「不存在」与「查询失败」，由具体存储按需覆写。
        """
        return self.get_item(path)

    def get_parent(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取父目录
        """
        return self.get_item(Path(fileitem.path).parent)

    @abstractmethod
    def delete(self, fileitem: schemas.FileItem) -> bool:
        """
        删除文件
        """
        pass

    def supports_rename_move(self, source_path: Path, target_path: Path) -> bool:
        """
        判断两个存储内路径能否通过原生改名移动而不复制文件数据。

        适配器只有确认两条路径位于同一原生改名范围时才返回 True；默认不启用该优化。

        :param source_path: 存储内的源文件路径
        :param target_path: 存储内的目标文件路径
        :return: 能确认由原生改名完成移动时为 True
        """
        del source_path, target_path
        return False

    @abstractmethod
    def rename(self, fileitem: schemas.FileItem, name: str) -> bool:
        """
        重命名文件
        """
        pass

    @abstractmethod
    def download(self, fileitem: schemas.FileItem, path: Path = None) -> Path:
        """
        下载文件，保存到本地，返回本地临时文件地址
        :param fileitem: 文件项
        :param path: 文件保存路径
        """
        pass

    @abstractmethod
    def upload(self, fileitem: schemas.FileItem, path: Path,
               new_name: Optional[str] = None) -> Optional[schemas.FileItem]:
        """
        上传文件
        :param fileitem: 上传目录项
        :param path: 本地文件路径
        :param new_name: 上传后文件名
        """
        pass

    @abstractmethod
    def detail(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取文件详情
        """
        pass

    @abstractmethod
    def copy(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        复制文件
        :param fileitem: 文件项
        :param path: 目标目录
        :param new_name: 新文件名
        """
        pass

    @abstractmethod
    def move(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        移动文件
        :param fileitem: 文件项
        :param path: 目标目录
        :param new_name: 新文件名
        """
        pass

    @abstractmethod
    def link(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        硬链接文件
        """
        pass

    @abstractmethod
    def softlink(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        软链接文件
        """
        pass

    @abstractmethod
    def usage(self) -> Optional[schemas.StorageUsage]:
        """
        存储使用情况
        """
        pass

    def snapshot(
        self, path: Path, last_snapshot_time: float = None, max_depth: int = 5
    ) -> Optional[Dict[str, Dict]]:
        """
        快照文件系统，输出所有层级文件信息（不含目录）。
        根路径不可达或遍历出错时返回 None，避免调用方把失败结果误当作空目录基线。
        :param path: 路径
        :param last_snapshot_time: 上次快照时间，用于增量快照
        :param max_depth: 最大递归深度，避免过深遍历
        """
        files_info: Dict[str, Dict] = {}

        def __snapshot_file(_fileitm: schemas.FileItem, current_depth: int = 0) -> None:
            """
            递归获取文件信息
            """
            if _fileitm.type == "dir":
                # 检查递归深度限制
                if current_depth >= max_depth:
                    return

                # 增量检查：如果目录修改时间早于上次快照，跳过
                if (
                    self.snapshot_check_folder_modtime
                    and last_snapshot_time
                    and _fileitm.modify_time
                    and _fileitm.modify_time <= last_snapshot_time
                ):
                    return

                # 遍历子文件
                sub_files = self.list(_fileitm)
                for sub_file in sub_files:
                    __snapshot_file(sub_file, current_depth + 1)
            else:
                # 记录文件的完整信息用于比对（始终包含所有文件，由 compare_snapshots 负责检测变化）
                files_info[_fileitm.path] = {
                    'size': _fileitm.size or 0,
                    'modify_time': getattr(_fileitm, 'modify_time', 0),
                    'type': _fileitm.type,
                }

        try:
            fileitem = self.get_item_strict(path)
            if not fileitem:
                logger.warn(f"Snapshot target unavailable for {path}")
                return None

            __snapshot_file(fileitem)
            return files_info
        except Exception as e:
            logger.warn(f"Snapshot error for {path}: {e}")
            return None

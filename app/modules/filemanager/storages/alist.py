import hashlib
import json
import posixpath
import time
from datetime import datetime
from pathlib import Path
from typing import Optional, List, Tuple

from app import schemas
from app.core.cache import cached
from app.core.config import settings, global_vars
from app.log import logger
from app.modules.filemanager.storages import StorageBase, StorageQueryError, transfer_process
from app.schemas.exception import OperationInterrupted
from app.schemas.types import StorageSchema
from app.utils.http import RequestUtils
from app.utils.singleton import WeakSingleton
from app.utils.url import UrlUtils


# OpenList/AList 在 per_page<=0 时会退回后端默认 200，显式指定最大页大小避免大目录被截断。
OPENLIST_MAX_LIST_PAGE_SIZE = 500


class Alist(StorageBase, metaclass=WeakSingleton):
    """
    Openlist相关操作

    API 文档：https://fox.oplist.org/
    """

    # 存储类型
    schema = StorageSchema.Alist

    # 支持的整理方式
    transtype = {
        "copy": "复制",
        "move": "移动",
    }

    # 快照检查目录修改时间
    snapshot_check_folder_modtime = settings.OPENLIST_SNAPSHOT_CHECK_FOLDER_MODTIME

    def __init__(self):
        super().__init__()
        self._last_login_cache_key: Optional[tuple] = None

    def _invalidate_login_token(self) -> None:
        """
        清除当前实例缓存的临时登录令牌（同时清理旧配置键与当前配置键，不影响其他子类实例）。
        """
        last_key = getattr(self, "_last_login_cache_key", None)
        if last_key:
            self.__login_token.cache_delete(self, *last_key)  # noqa
            self._last_login_cache_key = None
        conf = self.get_conf()
        self.__login_token.cache_delete(  # noqa
            self, self.__get_base_url, conf.get("username"), conf.get("password")
        )

    def init_storage(self):
        """
        初始化
        """
        self._invalidate_login_token()

    @staticmethod
    def _format_item_path(path: Path, is_dir: bool) -> str:
        """
        规范化 FileItem 路径，根目录统一为 '/'（避免拼出 '//'），非根目录项以 '/' 结尾。
        """
        path_str = posixpath.normpath(path.as_posix())
        if path_str.startswith("//"):
            path_str = "/" + path_str.lstrip("/")
        if not path_str.startswith("/"):
            path_str = f"/{path_str}"
        if is_dir:
            return "/" if path_str == "/" else f"{path_str.rstrip('/')}/"
        return path_str

    @staticmethod
    def _has_parent_traversal(raw_path: Optional[str]) -> bool:
        if not raw_path:
            return False
        return any(part == ".." for part in str(raw_path).replace("\\", "/").split("/"))

    def _delay_get_item(
        self, path: Path, /, refresh: bool = False
    ) -> Optional[schemas.FileItem]:
        """
        自动延迟重试 get_item 模块

        :param path: 文件路径
        :param refresh: 是否刷新
        :return: 文件项
        """
        for _ in range(2):
            time.sleep(2)
            fileitem = self.get_item(path=path, refresh=refresh)
            if fileitem:
                return fileitem
        return None

    def __build_transfer_item(
            self, source_item: schemas.FileItem, target_path: Path
    ) -> schemas.FileItem:
        """
        根据目标路径构造文件项，用于 OpenList 操作成功但元数据短时间不可见的场景。
        目录项路径需要遵循 FileItem 以斜杠结尾的约定。
        """
        target_path_str = self._format_item_path(target_path, source_item.type == "dir")

        return schemas.FileItem(
            storage=self.schema.value,
            type=source_item.type,
            path=target_path_str,
            name=target_path.name,
            basename=target_path.stem,
            extension=target_path.suffix[1:] if source_item.type != "dir" else None,
            size=getattr(source_item, "size", None),
            modify_time=getattr(source_item, "modify_time", None),
            thumbnail=getattr(source_item, "thumbnail", None),
        )

    @property
    def __get_base_url(self) -> str:
        """
        获取基础URL
        """
        url = self.get_conf().get("url")
        if url is None:
            return ""
        return UrlUtils.standardize_base_url(self.get_conf().get("url"))

    def __get_api_url(self, path: str) -> str:
        """
        获取API URL

        :param path: API路径
        :return: API URL
        """
        return UrlUtils.adapt_request_url(self.__get_base_url, path)

    @property
    def __get_valuable_toke(self) -> str:
        """
        获取一个可用的token
        如果设置永久令牌则返回永久令牌
        否则使用账号密码生成临时令牌
        """
        return self.__generate_token()

    def __generate_token(self) -> str:
        """
        如果设置永久令牌则返回永久令牌，否则使用账号密码生成一个临时 token
        """
        conf = self.get_conf()
        token = conf.get("token")
        if token:
            return str(token)
        cache_key = (self.__get_base_url, conf.get("username"), conf.get("password"))
        self._last_login_cache_key = cache_key
        return self.__login_token(*cache_key)

    @cached(maxsize=8, ttl=60 * 60 * 24 * 2 - 60 * 5, skip_empty=True)
    def __login_token(
        self, base_url: str, username: Optional[str], password: Optional[str]
    ) -> str:
        """
        使用账号密码生成一个临时 token
        缓存2天，提前5分钟更新
        """
        resp = RequestUtils(headers={"Content-Type": "application/json"}).post_res(
            UrlUtils.adapt_request_url(base_url, "/api/auth/login"),
            data=json.dumps(
                {
                    "username": username,
                    "password": password,
                }
            ),
        )

        if resp is None:
            logger.warning("【OpenList】请求登录失败，无法连接alist服务")
            return ""

        if resp.status_code != 200:
            logger.warning(
                f"【OpenList】更新令牌请求发送失败，状态码：{resp.status_code}"
            )
            return ""

        try:
            result = resp.json()
        except ValueError as err:
            logger.warning(f"【OpenList】更新令牌响应解析失败：{err}")
            return ""

        if not isinstance(result, dict) or result.get("code") != 200:
            logger.critical(
                f"【OpenList】更新令牌，错误信息：{result.get('message') if isinstance(result, dict) else result}"
            )
            return ""

        token_data = result.get("data")
        if not isinstance(token_data, dict) or not token_data.get("token"):
            logger.critical("【OpenList】更新令牌响应缺少 token 字段")
            return ""

        logger.debug("【OpenList】AList获取令牌成功")
        return token_data["token"]

    def __get_header_with_token(self) -> dict:
        """
        获取带有token的header
        """
        return {"Authorization": self.__get_valuable_toke}

    def _uses_permanent_token(self) -> bool:
        return bool((self.get_conf() or {}).get("token"))

    def _post_api(self, endpoint: str, payload: dict) -> Tuple[Optional[object], Optional[dict]]:
        """
        调用 OpenList POST API；使用临时登录令牌遇到 HTTP 401 或业务 code=401 时失效缓存并重试一次。
        """
        for attempt in range(2):
            resp = RequestUtils(headers=self.__get_header_with_token()).post_res(
                self.__get_api_url(endpoint),
                json=payload,
            )
            if resp is None:
                return None, None
            if resp.status_code == 401 and attempt == 0 and not self._uses_permanent_token():
                logger.info("【OpenList】临时令牌已失效(HTTP 401)，尝试刷新令牌后重试")
                self._invalidate_login_token()
                continue
            if resp.status_code != 200:
                return resp, None
            try:
                result = resp.json()
            except ValueError as err:
                logger.warn(f"【OpenList】接口 {endpoint} 响应 JSON 解析失败：{err}")
                return resp, None
            if not isinstance(result, dict):
                return resp, None
            if result.get("code") == 401 and attempt == 0 and not self._uses_permanent_token():
                logger.info("【OpenList】临时令牌已失效(code=401)，尝试刷新令牌后重试")
                self._invalidate_login_token()
                continue
            return resp, result
        return None, None

    def check(self) -> bool:
        """
        检查存储是否可用
        """
        return True if self.__generate_token() else False

    def list(
        self,
        fileitem: schemas.FileItem,
        password: Optional[str] = "",
        page: int = 1,
        per_page: int = 0,
        refresh: bool = False,
    ) -> List[schemas.FileItem]:
        """
        浏览文件；网络失败、HTTP 非 200 或业务错误码时抛出 StorageQueryError，绝不伪装为空目录。
        :param fileitem: 文件项
        :param password: 路径密码
        :param page: 页码
        :param per_page: 每页数量
        :param refresh: 是否刷新
        :return: 文件列表
        """
        if fileitem.type == "file":
            item = self.get_item_strict(Path(fileitem.path))
            if item:
                return [item]
            return []
        items = []
        current_page = page
        auto_page = per_page <= 0
        effective_per_page = OPENLIST_MAX_LIST_PAGE_SIZE if auto_page else per_page
        while True:
            resp, result = self._post_api(
                "/api/fs/list",
                {
                    "path": fileitem.path,
                    "password": password,
                    "page": current_page,
                    "per_page": effective_per_page,
                    "refresh": refresh,
                },
            )

            if resp is None:
                logger.warn(
                    f"【OpenList】请求获取目录 {fileitem.path} 的文件列表失败，无法连接alist服务"
                )
                raise StorageQueryError(
                    f"【OpenList】请求获取目录 {fileitem.path} 失败，无法连接服务"
                )
            if resp.status_code != 200:
                logger.warn(
                    f"【OpenList】请求获取目录 {fileitem.path} 的文件列表失败，状态码：{resp.status_code}"
                )
                raise StorageQueryError(
                    f"【OpenList】请求获取目录 {fileitem.path} 失败，状态码：{resp.status_code}"
                )
            if not isinstance(result, dict):
                raise StorageQueryError(
                    f"【OpenList】获取目录 {fileitem.path} 响应格式异常"
                )
            if result.get("code") != 200:
                logger.warn(
                    f"【OpenList】获取目录 {fileitem.path} 的文件列表失败，错误信息：{result.get('message')}"
                )
                raise StorageQueryError(
                    f"【OpenList】获取目录 {fileitem.path} 失败：{result.get('code')} {result.get('message')}"
                )

            page_data = result.get("data")
            if not isinstance(page_data, dict):
                raise StorageQueryError(
                    f"【OpenList】获取目录 {fileitem.path} 返回数据异常"
                )
            page_content = page_data.get("content") or []
            items.extend(
                [
                    schemas.FileItem(
                        storage=self.schema.value,
                        type="dir" if item["is_dir"] else "file",
                        path=self._format_item_path(
                            Path(fileitem.path) / item["name"],
                            bool(item["is_dir"]),
                        ),
                        name=item["name"],
                        basename=Path(item["name"]).stem,
                        extension=Path(item["name"]).suffix[1:] if not item["is_dir"] else None,
                        size=item["size"] if not item["is_dir"] else None,
                        modify_time=self.__parse_timestamp(item.get("modified")),
                        thumbnail=item.get("thumb"),
                    )
                    for item in page_content
                ]
            )

            if not auto_page:
                return items

            total = page_data.get("filtered_total") or page_data.get("total") or 0
            pages_total = page_data.get("pages_total") or 0
            has_more = page_data.get("has_more")
            if not page_content or len(items) >= total:
                return items
            if has_more is False or (pages_total and current_page >= pages_total):
                return items

            current_page += 1

    def create_folder(
        self, fileitem: schemas.FileItem, name: str
    ) -> Optional[schemas.FileItem]:
        """
        创建目录
        :param fileitem: 父目录
        :param name: 目录名
        :return: 目录项
        """
        if not self._is_safe_single_name(name):
            logger.warn(f"【OpenList】拒绝创建非法目录名：{name}")
            return None
        path = Path(fileitem.path) / name
        resp, result = self._post_api("/api/fs/mkdir", {"path": path.as_posix()})
        if resp is None:
            logger.warn(f"【OpenList】请求创建目录 {path} 失败，无法连接alist服务")
            return None
        if resp.status_code != 200:
            logger.warn(
                f"【OpenList】请求创建目录 {path} 失败，状态码：{resp.status_code}"
            )
            return None
        if not isinstance(result, dict) or result.get("code") != 200:
            logger.warn(
                f"【OpenList】创建目录 {path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else '响应异常'}"
            )
            return None

        return self._delay_get_item(
            path, refresh=True
        ) or self.__build_transfer_item(
            schemas.FileItem(
                storage=self.schema.value,
                type="dir",
                path=fileitem.path,
                name=name,
                basename=Path(name).stem,
            ),
            path,
        )

    def get_folder(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取目录，如目录不存在则创建

        :param path: 目录路径
        :return: 目录项
        """
        folder = self.get_item(path)
        if folder:
            return folder
        if not folder:
            folder = self.create_folder(
                schemas.FileItem(
                    storage=self.schema.value,
                    type="dir",
                    path=path.parent.as_posix(),
                    name=path.name,
                    basename=path.stem,
                ),
                path.name,
            )
        return folder

    def __get_item_internal(
        self,
        path: Path,
        password: Optional[str] = "",
        page: int = 1,
        per_page: int = 0,
        refresh: bool = False,
    ) -> Optional[schemas.FileItem]:
        """
        获取文件或目录；确认不存在返回 None，网络或服务端错误抛出 StorageQueryError。
        """
        resp, result = self._post_api(
            "/api/fs/get",
            {
                "path": path.as_posix(),
                "password": password,
                "page": page,
                "per_page": per_page,
                "refresh": refresh,
            },
        )
        if resp is None:
            logger.warn(f"【OpenList】请求获取文件 {path} 失败，无法连接alist服务")
            raise StorageQueryError(f"【OpenList】请求获取文件 {path} 失败，无法连接服务")
        if resp.status_code != 200:
            logger.warn(
                f"【OpenList】请求获取文件 {path} 失败，状态码：{resp.status_code}"
            )
            raise StorageQueryError(
                f"【OpenList】请求获取文件 {path} 失败，状态码：{resp.status_code}"
            )
        if not isinstance(result, dict):
            raise StorageQueryError(f"【OpenList】获取文件 {path} 响应格式异常")
        code = result.get("code")
        if code != 200:
            message = str(result.get("message") or "")
            logger.debug(f"【OpenList】获取文件 {path} 失败，错误信息：{message}")
            if code == 404 or "not found" in message.lower() or "no such file" in message.lower():
                return None
            raise StorageQueryError(f"【OpenList】获取文件 {path} 失败：{code} {message}")

        data = result.get("data")
        if not isinstance(data, dict):
            raise StorageQueryError(f"【OpenList】获取文件 {path} 返回数据异常")
        is_dir = bool(data.get("is_dir"))
        name = data.get("name") or path.name
        return schemas.FileItem(
            storage=self.schema.value,
            type="dir" if is_dir else "file",
            path=self._format_item_path(path, is_dir),
            name=name,
            basename=Path(name).stem if name else "",
            extension=Path(name).suffix[1:] if (name and not is_dir) else None,
            size=data.get("size") if not is_dir else None,
            modify_time=self.__parse_timestamp(data.get("modified")),
            thumbnail=data.get("thumb"),
        )

    def get_item(
        self,
        path: Path,
        password: Optional[str] = "",
        page: int = 1,
        per_page: int = 0,
        refresh: bool = False,
    ) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，不存在返回None
        :param path: 文件路径
        :param password: 路径密码
        :param page: 页码
        :param per_page: 每页数量
        :param refresh: 是否刷新
        :return: 文件项
        """
        try:
            return self.__get_item_internal(
                path,
                password=password,
                page=page,
                per_page=per_page,
                refresh=refresh,
            )
        except Exception as err:
            logger.debug(f"【OpenList】获取文件 {path} 异常：{err}")
            return None

    def get_item_strict(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取文件或目录，确认不存在返回 None，无法确认状态时抛出 StorageQueryError。
        """
        return self.__get_item_internal(path)

    def get_parent(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取父目录（仅查询，避免不存在时反向创建目录）

        :param fileitem: 文件项
        :return: 父目录项
        """
        return self.get_item(Path(fileitem.path).parent)

    def delete(self, fileitem: schemas.FileItem) -> bool:
        """
        删除文件或目录

        :param fileitem: 文件项
        :return: 是否删除成功
        """
        if not fileitem or not fileitem.path or self._has_parent_traversal(fileitem.path):
            logger.warn(f"【OpenList】删除路径 {getattr(fileitem, 'path', None)} 非法")
            return False
        normalized = posixpath.normpath(str(fileitem.path).replace("\\", "/"))
        if normalized.startswith("//"):
            normalized = "/" + normalized.lstrip("/")
        if normalized in ("/", ".", ".."):
            logger.warn(f"【OpenList】不允许删除根目录：{fileitem.path}")
            return False
        path = Path(normalized)
        name = fileitem.name or path.name
        if not name or not self._is_safe_single_name(name):
            logger.warn(f"【OpenList】删除路径 {fileitem.path} 无效")
            return False

        resp, result = self._post_api(
            "/api/fs/remove",
            {
                "dir": path.parent.as_posix(),
                "names": [name],
            },
        )
        if resp is None:
            logger.warn(
                f"【OpenList】请求删除文件 {fileitem.path} 失败，无法连接alist服务"
            )
            return False
        if resp.status_code != 200:
            logger.warn(
                f"【OpenList】请求删除文件 {fileitem.path} 失败，状态码：{resp.status_code}"
            )
            return False
        if not isinstance(result, dict) or result.get("code") != 200:
            logger.warn(
                f"【OpenList】删除文件 {fileitem.path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else '响应异常'}"
            )
            return False
        return True

    def rename(self, fileitem: schemas.FileItem, name: str) -> bool:
        """
        重命名文件

        :param fileitem: 文件项
        :param name: 新文件名
        :return: 是否重命名成功
        """
        if not fileitem or not fileitem.path or not self._is_safe_single_name(name):
            logger.warn(f"【OpenList】重命名参数非法：{getattr(fileitem, 'path', None)} -> {name}")
            return False
        resp, result = self._post_api(
            "/api/fs/rename",
            {
                "name": name,
                "path": fileitem.path,
            },
        )
        if not resp:
            logger.warn(
                f"【OpenList】请求重命名文件 {fileitem.path} 失败，无法连接alist服务"
            )
            return False
        if resp.status_code != 200:
            logger.warn(
                f"【OpenList】请求重命名文件 {fileitem.path} 失败，状态码：{resp.status_code}"
            )
            return False
        if not isinstance(result, dict) or result.get("code") != 200:
            logger.warn(
                f"【OpenList】重命名文件 {fileitem.path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else '响应异常'}"
            )
            return False

        return True

    def download(
        self,
        fileitem: schemas.FileItem,
        path: Path = None,
        password: Optional[str] = "",
    ) -> Optional[Path]:
        """
        下载文件，保存到本地，返回本地临时文件地址；
        使用安全落盘路径，异常/取消清理残片并返回 None，异源直链剥离 Authorization 头。
        """
        local_path = self._build_download_path(fileitem, path or settings.TEMP_PATH)
        if not local_path:
            return None

        resp, result = self._post_api(
            "/api/fs/get",
            {
                "path": fileitem.path,
                "password": password,
                "page": 1,
                "per_page": 0,
                "refresh": False,
            },
        )
        if not resp:
            logger.warn(f"【OpenList】请求获取文件 {fileitem.path} 失败，无法连接alist服务")
            return None
        if resp.status_code != 200:
            logger.warn(
                f"【OpenList】请求获取文件 {fileitem.path} 失败，状态码：{resp.status_code}"
            )
            return None
        if not isinstance(result, dict) or result.get("code") != 200:
            logger.warn(
                f"【OpenList】获取文件 {fileitem.path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else '响应异常'}"
            )
            return None

        data = result.get("data") or {}
        if data.get("raw_url"):
            download_url = data["raw_url"]
        else:
            download_url = UrlUtils.adapt_request_url(
                self.__get_base_url, f"/d{fileitem.path}"
            )
            if data.get("sign"):
                download_url = download_url + "?sign=" + data["sign"]

        # 仅当下载目标与 OpenList 服务同源时携带 Authorization，异源直链/CDN 剥离认证头
        download_headers = (
            self.__get_header_with_token()
            if self._is_same_origin(download_url, self.__get_base_url)
            else {}
        )
        request_utils = RequestUtils(headers=download_headers)
        local_path.parent.mkdir(parents=True, exist_ok=True)
        cancelled = False
        completed = False
        try:
            with request_utils.get_stream(download_url, raise_exception=True) as r:
                r.raise_for_status()
                with open(local_path, "wb") as f:
                    for chunk in r.iter_content(chunk_size=8192):
                        if global_vars.is_transfer_stopped(fileitem.path):
                            logger.info(f"【OpenList】{fileitem.path} 下载已取消！")
                            cancelled = True
                            break
                        if chunk:
                            f.write(chunk)
            if cancelled:
                return None
            completed = True
            return local_path
        except Exception as e:
            logger.error(f"【OpenList】下载文件 {fileitem.path} 失败：{e}")
            return None
        finally:
            if not completed and local_path.exists():
                try:
                    local_path.unlink()
                except OSError:
                    pass

    def upload(
        self,
        fileitem: schemas.FileItem,
        path: Path,
        new_name: Optional[str] = None,
        task: bool = False,
    ) -> Optional[schemas.FileItem]:
        """
        上传文件（带进度）
        :param fileitem: 上传目录项
        :param path: 本地文件路径
        :param new_name: 上传后文件名
        :param task: 是否为任务，默认为False避免未完成上传时对文件进行操作
        :return: 上传后的文件项
        """
        progress_callback = None
        try:
            # 获取文件大小
            target_name = new_name or path.name
            if not self._is_safe_single_name(target_name):
                logger.warn(f"【OpenList】上传文件名非法：{target_name}")
                return None
            target_path = Path(fileitem.path) / target_name
            stat = path.stat()

            # 初始化进度回调
            progress_callback = transfer_process(path.as_posix())

            # 准备上传请求
            encoded_path = UrlUtils.quote(target_path.as_posix())
            headers = self.__get_header_with_token()
            headers.setdefault("Content-Type", "application/octet-stream")
            headers.setdefault("As-Task", str(task).lower())
            headers.setdefault("File-Path", encoded_path)
            headers.setdefault("Content-Length", str(stat.st_size))
            headers.setdefault("Last-Modified", str(int(stat.st_mtime * 1000)))
            headers.update(self.__get_upload_hash_headers(path))

            # 创建自定义的文件流，支持进度回调
            class ProgressFileReader:
                def __init__(self, file_path: Path, callback):
                    self.file = open(file_path, "rb")
                    self.callback = callback
                    self.uploaded_size = 0
                    self.file_size = file_path.stat().st_size

                def __len__(self) -> int:
                    return self.file_size

                def read(self, size=-1):
                    if global_vars.is_transfer_stopped(path.as_posix()):
                        logger.info(f"【OpenList】{path} 上传已取消！")
                        raise OperationInterrupted(f"Upload cancelled: {path}")
                    chunk = self.file.read(size)
                    if chunk:
                        self.uploaded_size += len(chunk)
                        if self.callback and self.file_size > 0:
                            percent = (self.uploaded_size * 100) / self.file_size
                            self.callback(percent)
                    return chunk

                def close(self):
                    self.file.close()

            # 使用自定义文件流上传
            progress_reader = ProgressFileReader(path, progress_callback)
            try:
                resp = RequestUtils(headers=headers, timeout=6000).put_res(
                    self.__get_api_url("/api/fs/put"),
                    data=progress_reader,
                )
            except OperationInterrupted:
                return None
            finally:
                progress_reader.close()

            if resp is None:
                logger.warn(f"【OpenList】请求上传文件 {path} 失败")
                return None
            if resp.status_code == 401 and not self._uses_permanent_token():
                self._invalidate_login_token()
            if resp.status_code != 200:
                logger.warn(
                    f"【OpenList】请求上传文件 {path} 失败，状态码：{resp.status_code}"
                )
                return None

            try:
                result = resp.json()
            except ValueError as err:
                logger.warn(f"【OpenList】上传文件 {path} 响应解析失败：{err}")
                return None
            if not isinstance(result, dict) or result.get("code") != 200:
                if isinstance(result, dict) and result.get("code") == 401 and not self._uses_permanent_token():
                    self._invalidate_login_token()
                logger.warn(
                    f"【OpenList】上传文件 {path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else result}"
                )
                return None

            # 获取上传后的文件项（File-Path 已直接使用 target_name，无需重复自改名）
            return self._delay_get_item(target_path, refresh=True)

        except Exception as e:
            logger.error(f"【OpenList】上传文件 {path} 失败：{e}")
            return None
        finally:
            if progress_callback:
                progress_callback(100)

    @staticmethod
    def __get_upload_hash_headers(path: Path) -> dict:
        """
        计算 OpenList 秒传所需的文件哈希请求头。
        """
        md5_hash = hashlib.md5()
        sha1_hash = hashlib.sha1()
        sha256_hash = hashlib.sha256()
        with open(path, "rb") as file_handler:
            while True:
                chunk = file_handler.read(1024 * 1024)
                if not chunk:
                    break
                md5_hash.update(chunk)
                sha1_hash.update(chunk)
                sha256_hash.update(chunk)
        return {
            "X-File-Md5": md5_hash.hexdigest(),
            "X-File-Sha1": sha1_hash.hexdigest(),
            "X-File-Sha256": sha256_hash.hexdigest(),
        }

    def detail(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取文件详情
        """
        return self.get_item(Path(fileitem.path))

    def copy(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        复制文件
        :param fileitem: 文件项
        :param path: 目标目录
        :param new_name: 新文件名
        :return: 是否复制成功
        """
        if not self._is_safe_single_name(new_name):
            logger.warn(f"【OpenList】复制目标文件名非法：{new_name}")
            return False
        resp, result = self._post_api(
            "/api/fs/copy",
            {
                "src_dir": Path(fileitem.path).parent.as_posix(),
                "dst_dir": path.as_posix(),
                "names": [fileitem.name],
            },
        )
        if resp is None:
            logger.warn(
                f"【OpenList】请求复制文件 {fileitem.path} 失败，无法连接alist服务"
            )
            return False
        if resp.status_code != 200:
            logger.warn(
                f"【OpenList】请求复制文件 {fileitem.path} 失败，状态码：{resp.status_code}"
            )
            return False
        if not isinstance(result, dict) or result.get("code") != 200:
            logger.warn(
                f"【OpenList】复制文件 {fileitem.path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else '响应异常'}"
            )
            return False
        # 重命名
        if fileitem.name != new_name:
            new_item = self._delay_get_item(path / fileitem.name, refresh=True)
            if new_item and not self.rename(new_item, new_name):
                logger.warn(f"【OpenList】复制后重命名失败：{new_item.path} -> {new_name}")
                return False
        return True

    def copy_item(
            self, fileitem: schemas.FileItem, path: Path, new_name: str
    ) -> Optional[schemas.FileItem]:
        """
        复制文件并返回目标文件项，兼容 OpenList 成功响应不携带目标对象的格式。
        """
        if not self.copy(fileitem=fileitem, path=path, new_name=new_name):
            return None
        target_path = path / new_name
        target_item = self._delay_get_item(target_path, refresh=True)
        if target_item:
            return target_item
        if fileitem.name == new_name:
            return self.__build_transfer_item(fileitem, target_path)

        copied_item = self._delay_get_item(path / fileitem.name, refresh=True)
        if copied_item and self.rename(copied_item, new_name):
            return self._delay_get_item(
                target_path, refresh=True
            ) or self.__build_transfer_item(fileitem, target_path)
        return None

    def move(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        移动文件；若需先重命名，重命名失败立即中止防止误移同名无关文件，移动失败则回滚原名。
        :param fileitem: 文件项
        :param path: 目标目录
        :param new_name: 新文件名
        :return: 是否移动成功
        """
        if not self._is_safe_single_name(new_name):
            logger.warn(f"【OpenList】移动目标文件名非法：{new_name}")
            return False
        src_dir = Path(fileitem.path).parent
        renamed = False
        if fileitem.name != new_name:
            if not self.rename(fileitem, new_name):
                logger.warn(
                    f"【OpenList】移动前重命名失败，取消移动：{fileitem.path} -> {new_name}"
                )
                return False
            renamed = True

        resp, result = self._post_api(
            "/api/fs/move",
            {
                "src_dir": src_dir.as_posix(),
                "dst_dir": path.as_posix(),
                "names": [new_name],
            },
        )
        move_ok = (
            resp is not None
            and resp.status_code == 200
            and isinstance(result, dict)
            and result.get("code") == 200
        )
        if not move_ok:
            if resp is None:
                logger.warn(
                    f"【OpenList】请求移动文件 {fileitem.path} 失败，无法连接alist服务"
                )
            elif resp.status_code != 200:
                logger.warn(
                    f"【OpenList】请求移动文件 {fileitem.path} 失败，状态码：{resp.status_code}"
                )
            else:
                logger.warn(
                    f"【OpenList】移动文件 {fileitem.path} 失败，错误信息：{result.get('message') if isinstance(result, dict) else '响应异常'}"
                )
            if renamed and fileitem.name:
                renamed_path = self._format_item_path(src_dir / new_name, fileitem.type == "dir")
                renamed_item = schemas.FileItem(
                    storage=self.schema.value,
                    type=fileitem.type,
                    path=renamed_path,
                    name=new_name,
                )
                if not self.rename(renamed_item, fileitem.name):
                    logger.warn(
                        f"【OpenList】移动失败后回滚文件名失败：{renamed_path} -> {fileitem.name}"
                    )
            return False
        return True

    def move_item(
            self, fileitem: schemas.FileItem, path: Path, new_name: str
    ) -> Optional[schemas.FileItem]:
        """
        移动文件并返回目标文件项，兼容 OpenList 成功响应不携带目标对象的格式。
        """
        if not self.move(fileitem=fileitem, path=path, new_name=new_name):
            return None
        target_path = path / new_name
        return self._delay_get_item(target_path, refresh=True) or self.__build_transfer_item(
            fileitem, target_path
        )

    def link(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        硬链接文件
        """
        pass

    def softlink(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        """
        软链接文件
        """
        pass

    def usage(self) -> Optional[schemas.StorageUsage]:
        """
        存储使用情况
        """
        pass

    @staticmethod
    def __parse_timestamp(time_str: Optional[str]) -> Optional[float]:
        """
        直接使用 ISO 8601 格式解析时间，空串或格式错误返回 None
        """
        if not time_str:
            return None
        try:
            return datetime.fromisoformat(str(time_str).replace("Z", "+00:00")).timestamp()
        except (ValueError, TypeError):
            return None

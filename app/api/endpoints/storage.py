import fnmatch
import math
import mimetypes
import posixpath
import re
from pathlib import Path
from typing import Any, Iterator, List, Optional

from fastapi import APIRouter, Depends, HTTPException
from starlette.background import BackgroundTask
from starlette.responses import FileResponse, StreamingResponse

from app import schemas
from app.chain.media import MediaChain
from app.chain.storage import StorageChain
from app.chain.transfer import TransferChain
from app.core.config import settings
from app.db.models import User
from app.db.user_oper import get_current_admin, get_current_admin_async
from app.helper.progress import ProgressHelper
from app.log import logger
from app.schemas.types import ProgressKey, StorageSchema
from app.utils.string import StringUtils

router = APIRouter()

# 图片预览最大允许体积（20MB），避免大文件整块读入引发 OOM
_MAX_IMAGE_PREVIEW_BYTES = 20 * 1024 * 1024
_STREAM_CHUNK_SIZE = 64 * 1024
_WINDOWS_DRIVE_ROOT_RE = re.compile(r"^[A-Za-z]:/?$")


def _cleanup_temp_file(path: Optional[Path]) -> None:
    """
    安全清理远程存储下载产生的本地临时文件。
    """
    if not path:
        return
    try:
        if path.exists() and path.is_file():
            path.unlink()
    except OSError as err:
        logger.debug(f"清理临时文件失败 {path}: {err}")


def _iter_file_chunks(path: Path, cleanup: bool) -> Iterator[bytes]:
    """
    分块流式读取文件内容，结束后按需清理临时文件。
    """
    try:
        with open(path, "rb") as file_handler:
            while True:
                chunk = file_handler.read(_STREAM_CHUNK_SIZE)
                if not chunk:
                    break
                yield chunk
    finally:
        if cleanup:
            _cleanup_temp_file(path)


def _validate_delete_path(raw_path: Optional[str]) -> Optional[str]:
    """
    校验删除接口传入路径，拦截空路径、目录穿越段及根目录删除请求。
    """
    if not raw_path or not str(raw_path).strip():
        return "路径不能为空"
    normalized_raw = str(raw_path).replace("\\", "/")
    raw_parts = [part for part in normalized_raw.split("/") if part]
    if any(part == ".." for part in raw_parts):
        return "路径包含非法上级目录引用，禁止删除"
    if _WINDOWS_DRIVE_ROOT_RE.match(normalized_raw.strip()):
        return "不允许删除根目录"
    collapsed = re.sub(r"/+", "/", normalized_raw)
    normalized = posixpath.normpath(collapsed)
    if normalized in ("/", "//", ".", "..") or _WINDOWS_DRIVE_ROOT_RE.match(normalized):
        return "不允许删除根目录"
    return None


@router.get("/qrcode/{name}", summary="生成二维码内容", response_model=schemas.Response)
def qrcode(name: str, _: User = Depends(get_current_admin)) -> Any:
    """
    生成二维码
    """
    result = StorageChain().generate_qrcode(name)
    if not result:
        return schemas.Response(success=False, message=f"不支持 {name} 的二维码生成")
    qrcode_data, errmsg = result
    if qrcode_data:
        return schemas.Response(success=True, data=qrcode_data, message=errmsg)
    return schemas.Response(success=False, message=errmsg)


@router.get(
    "/auth_url/{name}", summary="获取 OAuth2 授权 URL", response_model=schemas.Response
)
def auth_url(name: str, _: User = Depends(get_current_admin)) -> Any:
    """
    获取 OAuth2 授权 URL
    """
    result = StorageChain().generate_auth_url(name)
    if not result:
        return schemas.Response(success=False, message=f"不支持 {name} 的 OAuth2 授权")
    auth_data, errmsg = result
    if auth_data:
        return schemas.Response(success=True, data=auth_data)
    return schemas.Response(success=False, message=errmsg)


@router.get("/check/{name}", summary="二维码登录确认", response_model=schemas.Response)
def check(
    name: str,
    ck: Optional[str] = None,
    t: Optional[str] = None,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    二维码登录确认
    """
    storage_chain = StorageChain()
    if ck or t:
        try:
            result = storage_chain.check_login(name, ck=ck, t=t)
        except TypeError:
            result = storage_chain.check_login(name)
    else:
        result = storage_chain.check_login(name)
    if not result:
        return schemas.Response(success=False, message=f"不支持 {name} 的登录确认")
    data, errmsg = result
    if data:
        return schemas.Response(success=True, data=data)
    return schemas.Response(success=False, message=errmsg)


@router.post("/save/{name}", summary="保存存储配置", response_model=schemas.Response)
def save(name: str, conf: dict, _: User = Depends(get_current_admin)) -> Any:
    """
    保存存储配置
    """
    StorageChain().save_config(name, conf)
    return schemas.Response(success=True)


@router.get("/reset/{name}", summary="重置存储配置", response_model=schemas.Response)
def reset(name: str, _: User = Depends(get_current_admin)) -> Any:
    """
    重置存储配置
    """
    StorageChain().reset_config(name)
    return schemas.Response(success=True)


@router.post("/list", summary="所有目录和文件", response_model=List[schemas.FileItem])
def list_files(
    fileitem: schemas.FileItem,
    sort: Optional[str] = "updated_at",
    keyword: Optional[str] = None,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    查询当前目录下所有目录和文件
    :param fileitem: 文件项
    :param sort: 排序方式，name:按名称排序，time:按修改时间排序
    :param keyword: 通配符过滤，支持 * 和 ?，如 *.mkv、movie?.*
    :param _: token
    :return: 所有目录和文件
    """
    file_list = StorageChain().list_files(fileitem)
    if not file_list:
        return []
    if keyword:
        _pat = re.compile(fnmatch.translate(keyword), re.IGNORECASE)
        file_list = [f for f in file_list if _pat.match(f.name or "")]
    if sort == "name":
        file_list.sort(key=lambda x: StringUtils.natural_sort_key(x.name or ""))
    else:
        file_list.sort(key=lambda x: x.modify_time or -math.inf, reverse=True)
    return file_list


@router.post("/mkdir", summary="创建目录", response_model=schemas.Response)
def mkdir(
    fileitem: schemas.FileItem,
    name: str,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    创建目录
    :param fileitem: 文件项
    :param name: 目录名称
    :param _: token
    """
    if not name:
        return schemas.Response(success=False)
    result = StorageChain().create_folder(fileitem, name)
    if result:
        return schemas.Response(success=True)
    return schemas.Response(success=False)


@router.post("/delete", summary="删除文件或目录", response_model=schemas.Response)
def delete(
    fileitem: schemas.FileItem, _: User = Depends(get_current_admin)
) -> Any:
    """
    删除文件或目录
    :param fileitem: 文件项
    :param _: token
    """
    err_msg = _validate_delete_path(fileitem.path)
    if err_msg:
        return schemas.Response(success=False, message=err_msg)
    result = StorageChain().delete_file(fileitem)
    if result:
        return schemas.Response(success=True)
    return schemas.Response(success=False)


@router.post("/download", summary="下载文件")
def download(
    fileitem: schemas.FileItem, _: User = Depends(get_current_admin)
) -> Any:
    """
    下载文件或目录
    :param fileitem: 文件项
    :param _: token
    """
    # 临时目录
    is_temp = (fileitem.storage or StorageSchema.Local.value) != StorageSchema.Local.value
    tmp_file = StorageChain().download_file(fileitem)
    if not tmp_file or not tmp_file.exists() or not tmp_file.is_file():
        if is_temp:
            _cleanup_temp_file(tmp_file)
        return schemas.Response(success=False, message="文件不存在或下载失败")
    background = BackgroundTask(_cleanup_temp_file, tmp_file) if is_temp else None
    return FileResponse(
        path=tmp_file,
        filename=fileitem.name or tmp_file.name,
        background=background,
    )


@router.post("/image", summary="预览图片")
def image(
    fileitem: schemas.FileItem, _: User = Depends(get_current_admin)
) -> Any:
    """
    下载文件或目录
    :param fileitem: 文件项
    :param _: token
    """
    # 临时目录
    is_temp = (fileitem.storage or StorageSchema.Local.value) != StorageSchema.Local.value
    tmp_file = StorageChain().download_file(fileitem)
    if not tmp_file or not tmp_file.exists() or not tmp_file.is_file():
        if is_temp:
            _cleanup_temp_file(tmp_file)
        raise HTTPException(status_code=404, detail="图片不存在或读取出错")
    try:
        file_size = tmp_file.stat().st_size
    except OSError as err:
        if is_temp:
            _cleanup_temp_file(tmp_file)
        raise HTTPException(status_code=500, detail="图片读取出错") from err
    if file_size > _MAX_IMAGE_PREVIEW_BYTES:
        if is_temp:
            _cleanup_temp_file(tmp_file)
        raise HTTPException(status_code=413, detail="图片文件过大，超过预览限制")
    media_type, _ = mimetypes.guess_type(fileitem.name or tmp_file.name)
    if not media_type or not media_type.startswith("image/"):
        media_type = "image/jpeg"
    return StreamingResponse(
        _iter_file_chunks(tmp_file, cleanup=is_temp),
        media_type=media_type,
        headers={"Content-Length": str(file_size)},
    )


@router.post("/rename", summary="重命名文件或目录", response_model=schemas.Response)
def rename(
    fileitem: schemas.FileItem,
    new_name: str,
    recursive: Optional[bool] = False,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    重命名文件或目录
    :param fileitem: 文件项
    :param new_name: 新名称
    :param recursive: 是否递归修改
    :param _: token
    """
    if not new_name:
        return schemas.Response(success=False, message="新名称为空")

    # 重命名目录内文件
    if recursive:
        transferchain = TransferChain()
        media_exts = settings.RMT_MEDIAEXT + settings.RMT_SUBEXT + settings.RMT_AUDIOEXT
        # 递归修改目录内文件（智能识别命名）
        sub_files: Optional[List[schemas.FileItem]] = StorageChain().list_files(fileitem)
        if sub_files:
            # 开始进度
            progress = ProgressHelper(ProgressKey.BatchRename)
            progress.start()
            try:
                total = len(sub_files)
                handled = 0
                for sub_file in sub_files:
                    handled += 1
                    progress.update(
                        value=handled / total * 100, text=f"正在处理 {sub_file.name} ..."
                    )
                    if sub_file.type == "dir":
                        continue
                    if not sub_file.extension:
                        continue
                    if f".{sub_file.extension.lower()}" not in media_exts:
                        continue
                    sub_path = (
                        Path(sub_file.path)
                        if sub_file.path
                        else Path(fileitem.path) / (sub_file.name or "")
                    )
                    context = MediaChain().recognize_by_path(
                        sub_path,
                        obtain_images=False,
                    )
                    if not context or not context.media_info:
                        return schemas.Response(
                            success=False, message=f"{sub_path.name} 未识别到媒体信息"
                        )
                    new_path = transferchain.recommend_name(
                        meta=context.meta_info, mediainfo=context.media_info
                    )
                    if not new_path:
                        return schemas.Response(
                            success=False, message=f"{sub_path.name} 未识别到新名称"
                        )
                    ret: schemas.Response = rename(
                        fileitem=sub_file, new_name=Path(new_path).name, recursive=False
                    )
                    if not ret.success:
                        return schemas.Response(
                            success=False, message=f"{sub_path.name} 重命名失败！"
                        )
            finally:
                progress.end()
    # 重命名自己
    result = StorageChain().rename_file(fileitem, new_name)
    if result:
        return schemas.Response(success=True)
    return schemas.Response(success=False)


@router.get(
    "/usage/{name}", summary="存储空间信息", response_model=schemas.StorageUsage
)
def usage(name: str, _: User = Depends(get_current_admin)) -> Any:
    """
    查询存储空间
    """
    ret = StorageChain().storage_usage(name)
    if ret:
        return ret
    return schemas.StorageUsage()


@router.get(
    "/transtype/{name}",
    summary="支持的整理方式获取",
    response_model=schemas.StorageTransType,
)
async def transtype(
    name: str, _: User = Depends(get_current_admin_async)
) -> Any:
    """
    查询支持的整理方式
    """
    ret = StorageChain().support_transtype(name)
    if ret:
        return schemas.StorageTransType(transtype=ret)
    return schemas.StorageTransType()

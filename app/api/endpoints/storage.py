from copy import deepcopy
import fnmatch
import math
import mimetypes
import posixpath
import re
from pathlib import Path
from typing import Any, Dict, Iterator, List, Optional, Tuple

from fastapi import APIRouter, Depends, HTTPException
from starlette.background import BackgroundTask
from starlette.responses import FileResponse, StreamingResponse

from app import schemas
from app.chain import transfer as transfer_chain_mod
from app.chain.media import MediaChain
from app.chain.storage import StorageChain
from app.chain.transfer import TransferChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models import User
from app.db.user_oper import get_current_admin, get_current_admin_async
from app.helper.directory import DirectoryHelper
from app.helper.mediainfo_probe import is_mediainfo_probe_enabled
from app.helper.progress import ProgressHelper
from app.log import logger
from app.modules.filemanager.transhandler import TransHandler
from app.schemas.types import ProgressKey, StorageSchema
from app.utils.media import resolve_media_identity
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
        media_exts = {ext.lower() for ext in (settings.RMT_MEDIAEXT or ())}
        sub_exts = {ext.lower() for ext in (settings.RMT_SUBEXT or ())}
        audio_exts = {ext.lower() for ext in (settings.RMT_AUDIOEXT or ())}
        # 递归修改目录内文件（智能识别命名）
        sub_files: Optional[List[schemas.FileItem]] = StorageChain().list_files(fileitem)
        if sub_files:
            # 开始进度
            progress = ProgressHelper(ProgressKey.BatchRename)
            progress.start()
            try:
                total = len(sub_files)
                handled = 0
                mediainfo_probe_enabled = is_mediainfo_probe_enabled()
                download_history_meta_cache: Dict[
                    Tuple[str, str, Tuple[str, ...]], Optional[MetaBase]
                ] = {}
                try:
                    downloadhis: Optional[DownloadHistoryOper] = DownloadHistoryOper()
                except Exception as err:
                    logger.debug(f"初始化 DownloadHistoryOper 失败，跳过 L1 补齐：{err}")
                    downloadhis = None

                # 分类待处理条目并确保先处理主视频/本地 BDMV，再处理伴随字幕与外挂音轨
                rename_entries: List[Tuple[int, str, schemas.FileItem, Path]] = []
                for sub_file in sub_files:
                    sub_path = (
                        Path(sub_file.path)
                        if sub_file.path
                        else Path(fileitem.path) / (sub_file.name or "")
                    )
                    effective_storage = str(
                        sub_file.storage or fileitem.storage or StorageSchema.Local.value
                    ).strip().lower()
                    if sub_file.type == "dir":
                        if (
                            effective_storage == StorageSchema.Local.value
                            and transfer_chain_mod.TransferChain.is_local_bluray_dir(sub_path)
                        ):
                            rename_entries.append((0, "bluray_dir", sub_file, sub_path))
                        else:
                            handled += 1
                            progress.update(
                                value=handled / total * 100,
                                text=f"正在处理 {sub_file.name} ...",
                            )
                        continue

                    raw_ext = (
                        f".{sub_file.extension.lstrip('.').lower()}"
                        if sub_file.extension
                        else sub_path.suffix.lower()
                    )
                    if not raw_ext:
                        handled += 1
                        progress.update(
                            value=handled / total * 100,
                            text=f"正在处理 {sub_file.name} ...",
                        )
                        continue
                    if raw_ext in media_exts or raw_ext == ".webm":
                        rename_entries.append((0, "media", sub_file, sub_path))
                    elif raw_ext in sub_exts:
                        rename_entries.append((1, "subtitle", sub_file, sub_path))
                    elif raw_ext in audio_exts:
                        rename_entries.append((1, "audio", sub_file, sub_path))
                    else:
                        handled += 1
                        progress.update(
                            value=handled / total * 100,
                            text=f"正在处理 {sub_file.name} ...",
                        )

                rename_entries.sort(key=lambda entry: entry[0])
                enriched_mains_by_dir: Dict[
                    str, List[Tuple[schemas.FileItem, MetaBase, MediaInfo]]
                ] = {}

                for _, entry_kind, sub_file, sub_path in rename_entries:
                    handled += 1
                    progress.update(
                        value=handled / total * 100, text=f"正在处理 {sub_file.name} ..."
                    )
                    resolved_item = schemas.FileItem(
                        storage=sub_file.storage or fileitem.storage or StorageSchema.Local.value,
                        type="dir" if entry_kind == "bluray_dir" else "file",
                        path=sub_path.as_posix(),
                        name=sub_file.name or sub_path.name,
                        basename=sub_file.basename or (
                            sub_path.name if entry_kind == "bluray_dir" else sub_path.stem
                        ),
                        extension=(
                            None
                            if entry_kind == "bluray_dir"
                            else (sub_file.extension or sub_path.suffix.lstrip(".") or None)
                        ),
                    )
                    dir_key = sub_path.parent.as_posix()

                    if entry_kind in {"media", "bluray_dir"}:
                        context = MediaChain().recognize_by_path(
                            sub_path,
                            obtain_images=False,
                        )
                        if not context or not context.media_info:
                            return schemas.Response(
                                success=False, message=f"{sub_path.name} 未识别到媒体信息"
                            )
                        if context.meta_info and hasattr(transferchain, "enrich_local_path_meta"):
                            transferchain.enrich_local_path_meta(
                                meta=context.meta_info,
                                file_path=sub_path,
                                fileitem=resolved_item,
                                mediainfo=context.media_info,
                                filetype="dir" if entry_kind == "bluray_dir" else "file",
                                download_history_oper=downloadhis,
                                download_history_meta_cache=download_history_meta_cache,
                                mediainfo_probe_enabled=mediainfo_probe_enabled,
                                sync_sibling_main=False,
                            )
                        if entry_kind == "media" and context.meta_info:
                            enriched_mains_by_dir.setdefault(dir_key, []).append(
                                (resolved_item, deepcopy(context.meta_info), context.media_info)
                            )
                        new_path = transferchain.recommend_name(
                            meta=context.meta_info, mediainfo=context.media_info
                        )
                        if not new_path:
                            return schemas.Response(
                                success=False, message=f"{sub_path.name} 未识别到新名称"
                            )
                        if entry_kind == "bluray_dir":
                            media_root = DirectoryHelper.get_media_root_path(
                                rename_format=settings.RENAME_FORMAT(context.media_info.type),
                                rename_path=Path(new_path),
                            )
                            if media_root:
                                target_name = media_root.name
                            else:
                                parents = Path(new_path).parents
                                target_name = (
                                    parents[1].name
                                    if len(parents) > 2
                                    else (parents[0].name if parents else Path(new_path).name)
                                )
                        else:
                            target_name = Path(new_path).name
                    else:
                        # 伴随字幕/外挂音轨：优先同步同目录已补全主视频的权威技术字段
                        dir_mains = enriched_mains_by_dir.get(dir_key, [])
                        matched_main_tuple: Optional[
                            Tuple[schemas.FileItem, MetaBase, MediaInfo]
                        ] = None
                        matched_by_stem = False
                        if dir_mains:
                            matched_main_item = (
                                transfer_chain_mod.TransferChain.match_related_main_fileitem(
                                    extra_fileitem=resolved_item,
                                    main_fileitems=[m[0] for m in dir_mains],
                                )
                            )
                            if matched_main_item:
                                matched_main_tuple = next(
                                    (
                                        entry
                                        for entry in dir_mains
                                        if entry[0].path == matched_main_item.path
                                    ),
                                    None,
                                )
                                matched_by_stem = matched_main_tuple is not None

                        context = MediaChain().recognize_by_path(
                            sub_path,
                            obtain_images=False,
                        )
                        if not matched_main_tuple and dir_mains and context and context.meta_info:
                            same_media_matches = [
                                entry
                                for entry in dir_mains
                                if transfer_chain_mod.TransferChain.is_same_media_meta(
                                    entry[1], context.meta_info
                                )
                            ]
                            if len(same_media_matches) == 1:
                                matched_main_tuple = same_media_matches[0]
                            elif context.media_info:
                                # 中英文异名字幕（如 沙丘.mkv 配 Dune.2021.en.srt）：按已识别媒体身份 + 兼容季集回退匹配
                                sub_identity = resolve_media_identity(media=context.media_info)
                                if sub_identity and sub_identity[1]:
                                    identity_matches = []
                                    for entry in dir_mains:
                                        if resolve_media_identity(media=entry[2]) != sub_identity:
                                            continue
                                        m_ep = getattr(entry[1], "begin_episode", None)
                                        s_ep = getattr(context.meta_info, "begin_episode", None)
                                        if (m_ep is None) != (s_ep is None) or (
                                            m_ep is not None and int(m_ep) != int(s_ep)
                                        ):
                                            continue
                                        m_se = getattr(entry[1], "begin_season", None)
                                        s_se = getattr(context.meta_info, "begin_season", None)
                                        if (
                                            (m_se is None and s_se in (None, 1))
                                            or (s_se is None and m_se in (None, 1))
                                            or (
                                                m_se is not None
                                                and s_se is not None
                                                and int(m_se) == int(s_se)
                                            )
                                        ):
                                            identity_matches.append(entry)
                                    if len(identity_matches) == 1:
                                        matched_main_tuple = identity_matches[0]

                        if matched_main_tuple:
                            _, main_meta, main_mediainfo = matched_main_tuple
                            sub_mediainfo = (
                                context.media_info
                                if (context and context.media_info)
                                else main_mediainfo
                            )
                            if matched_by_stem or not (context and context.meta_info):
                                sub_meta = deepcopy(main_meta)
                            else:
                                sub_meta = transfer_chain_mod.TransferChain.sync_companion_meta(
                                    context.meta_info, main_meta
                                )
                            # 保留伴随文件自身文件名，确保 recommend_name 提取到正确扩展名
                            sub_meta.title = sub_path.name
                        else:
                            if not context or not context.media_info:
                                return schemas.Response(
                                    success=False, message=f"{sub_path.name} 未识别到媒体信息"
                                )
                            sub_meta = context.meta_info
                            sub_mediainfo = context.media_info
                            if sub_meta and hasattr(transferchain, "enrich_local_path_meta"):
                                transferchain.enrich_local_path_meta(
                                    meta=sub_meta,
                                    file_path=sub_path,
                                    fileitem=resolved_item,
                                    mediainfo=sub_mediainfo,
                                    filetype="file",
                                    download_history_oper=downloadhis,
                                    download_history_meta_cache=download_history_meta_cache,
                                    mediainfo_probe_enabled=False,
                                    sync_sibling_main=False,
                                )

                        new_path = transferchain.recommend_name(
                            meta=sub_meta, mediainfo=sub_mediainfo
                        )
                        if not new_path:
                            return schemas.Response(
                                success=False, message=f"{sub_path.name} 未识别到新名称"
                            )
                        if entry_kind == "subtitle":
                            target_name = TransHandler.rename_subtitle_path(
                                resolved_item, Path(new_path)
                            ).name
                        else:
                            target_name = Path(new_path).name

                    ret: schemas.Response = rename(
                        fileitem=sub_file, new_name=target_name, recursive=False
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

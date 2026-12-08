from copy import deepcopy
import re
from pathlib import Path
from typing import Any, Dict, List, Annotated, Optional, Tuple

from fastapi import APIRouter, Depends
from sqlalchemy.orm import Session

from app import schemas
from app.chain import transfer as transfer_chain_mod
from app.chain.media import MediaChain
from app.chain.transfer import TransferChain
from app.core.config import settings, global_vars
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfo, MetaInfoPath
from app.core.security import verify_token, verify_apitoken
from app.db import get_db
from app.db.models import User
from app.db.models.transferhistory import TransferHistory
from app.db.user_oper import get_current_admin
from app.helper.directory import DirectoryHelper, build_media_library_path
from app.helper.format import FormatParser
from app.log import logger
from app.schemas import (
    MediaType,
    FileItem,
    ManualTransferItem,
    EpisodeFormatRecommendItem,
    TransferNamePreviewData,
)
from app.utils.media import normalize_media_source

router = APIRouter()


@router.get("/name", summary="查询整理后的名称", response_model=schemas.Response)
def query_name(
    path: str, filetype: str, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    查询整理后的名称
    :param path: 文件路径
    :param filetype: 文件类型
    :param _: Token校验
    """
    context = MediaChain().recognize_by_path(
        path,
        obtain_images=False,
    )
    if not context or not context.media_info:
        return schemas.Response(success=False, message="未识别到媒体信息")
    transferchain = TransferChain()
    if context.meta_info and path and hasattr(transferchain, "enrich_local_path_meta"):
        transferchain.enrich_local_path_meta(
            meta=context.meta_info,
            file_path=Path(path),
            mediainfo=context.media_info,
            filetype=filetype,
            sync_sibling_main=True,
        )
    new_path = transferchain.recommend_name(
        meta=context.meta_info, mediainfo=context.media_info
    )
    if not new_path:
        return schemas.Response(success=False, message="未识别到新名称")
    if filetype == "dir":
        media_path = DirectoryHelper.get_media_root_path(
            rename_format=settings.RENAME_FORMAT(context.media_info.type),
            rename_path=Path(new_path),
        )
        if media_path:
            new_name = media_path.name
        else:
            # fallback
            parents = Path(new_path).parents
            if len(parents) > 2:
                new_name = parents[1].name
            else:
                new_name = parents[0].name
    else:
        new_name = Path(new_path).name
    return schemas.Response(success=True, data={"name": new_name})


def _build_preview_metainfo(
    title: str,
    subtitle: Optional[str],
    custom_words: Optional[str],
) -> tuple[MetaBase, Optional[Path]]:
    """
    按与标题识别接口一致的口径构建整理预览元数据及可选源路径。

    :param title: 种子名、文件名或完整路径
    :param subtitle: 可选副标题
    :param custom_words: 可选临时识别词（按行分隔）
    :return: 解析后的元数据对象及路径形式输入的源路径
    """
    custom_word_list = custom_words.split("\n") if custom_words else None
    has_path_sep = ("/" in title or "\\" in title) and "://" not in title
    normalized_title = title.replace("\\", "/")
    title_path = Path(normalized_title)
    src_path = title_path if has_path_sep else None

    known_extensions = {
        ext.lower()
        for ext in (
            *(settings.RMT_MEDIAEXT or ()),
            *(settings.RMT_AUDIOEXT or ()),
            *(settings.RMT_SUBEXT or ()),
            ".webm",
        )
    }
    is_existing_dir = False
    if has_path_sep:
        try:
            is_existing_dir = title_path.is_dir()
        except OSError:
            is_existing_dir = False

    if has_path_sep and (title_path.suffix.lower() in known_extensions or is_existing_dir):
        metainfo: MetaBase = MetaInfoPath(
            title_path,
            custom_words=custom_word_list,
        )
        metainfo.title = title_path.name if is_existing_dir else title
    else:
        metainfo = MetaInfo(title, subtitle, custom_words=custom_word_list)
    return metainfo, src_path


def _resolve_preview_target_dir(
    new_path: str,
    media_type: Optional[MediaType],
) -> Optional[str]:
    """
    从重命名相对路径中推导媒体目标根目录名称。

    :param new_path: 按当前重命名模板生成的相对路径
    :param media_type: 已识别媒体类型
    :return: 目标根目录路径文本；无目录层级时返回 None
    """
    rename_path = Path(new_path)
    if media_type is not None:
        media_path = DirectoryHelper.get_media_root_path(
            rename_format=settings.RENAME_FORMAT(media_type),
            rename_path=rename_path,
        )
        if media_path:
            normalized = media_path.as_posix()
            if normalized and normalized != ".":
                return normalized
    parents = rename_path.parents
    fallback = parents[1].name if len(parents) > 2 else (parents[0].name if parents else "")
    return fallback or None


def _resolve_preview_library_path(
    dir_helper: DirectoryHelper,
    mediainfo: MediaInfo,
    src_path: Optional[Path],
) -> Optional[str]:
    """
    根据当前整理目录配置解析命中的媒体库目标父目录。

    :param dir_helper: 目录配置与分类路径助手
    :param mediainfo: 已识别的媒体信息
    :param src_path: 输入为文件路径时的源路径；种子名场景为空
    :return: 包含类型和分类子目录的媒体库父目录文本；未配置匹配整理目录时返回 None
    """
    matched_dir = dir_helper.get_dir(media=mediainfo, src_path=src_path)
    if not matched_dir or not matched_dir.library_path:
        return None
    return build_media_library_path(
        matched_dir,
        mediainfo,
    ).as_posix()


@router.get(
    "/name/preview",
    summary="预览整理后的名称与目标目录",
    response_model=schemas.Response,
)
def preview_name(
    title: str,
    subtitle: Optional[str] = None,
    custom_words: Optional[str] = None,
    media_source: Optional[str] = None,
    media_id: Optional[str] = None,
    mtype: Optional[MediaType] = None,
    music_type: Optional[str] = None,
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    按当前重命名模板和分类、目录配置预览识别结果整理后的目录与文件名。

    支持与标题识别测试相同的副标题、临时识别词与数据源参数；传入已识别的
    ``media_source`` 与 ``media_id`` 时直接复用对应媒体身份，保证与识别结果一致。

    :param title: 种子名、发布标题、文件名或完整文件路径
    :param subtitle: 可选副标题
    :param custom_words: 可选临时识别词（每行一条规则），仅用于本次预览
    :param media_source: 可选请求级识别数据源
    :param media_id: 可选已识别的原生媒体 ID，须与 ``media_source`` 配套使用
    :param mtype: 可选已识别媒体类型
    :param music_type: 可选音乐实体类型（保留参数以兼容前端契约）
    :param _: Token 校验载荷
    :return: 包含分类路径、目标目录名、最终文件名及完整目标路径的预览响应
    """
    _ = music_type
    metainfo, src_path = _build_preview_metainfo(
        title=title,
        subtitle=subtitle,
        custom_words=custom_words,
    )
    normalized_source = normalize_media_source(media_source)
    media_chain = MediaChain()
    if normalized_source and media_id:
        mediainfo = media_chain.recognize_media(
            meta=metainfo,
            mtype=mtype,
            source=normalized_source,
            mediaid=media_id,
        )
        if mediainfo and not mediainfo.category and mediainfo.source != "themoviedb":
            mediainfo = media_chain.supplement_tmdb_info(mediainfo, metainfo) or mediainfo
    else:
        mediainfo = media_chain.recognize_by_meta(
            metainfo,
            source=normalized_source,
        )
    if not mediainfo:
        return schemas.Response(success=False, message="未识别到媒体信息")

    category_path = (mediainfo.category or "").strip() or None
    transferchain = TransferChain()
    if src_path and hasattr(transferchain, "enrich_local_path_meta"):
        try:
            src_exists = src_path.exists()
        except OSError:
            src_exists = False
        if src_exists:
            custom_word_list = custom_words.split("\n") if custom_words else None
            transferchain.enrich_local_path_meta(
                meta=metainfo,
                file_path=src_path,
                mediainfo=mediainfo,
                custom_words=custom_word_list,
                sync_sibling_main=True,
            )
    try:
        new_path = transferchain.recommend_name(
            meta=metainfo,
            mediainfo=mediainfo,
        )
    except Exception as err:
        logger.warning(f"预览整理名称失败：{err}")
        return schemas.Response(
            success=False,
            message=f"重命名模板渲染失败：{err}",
        )
    if not new_path:
        return schemas.Response(success=False, message="未识别到新名称")

    normalized_rename_path = Path(new_path).as_posix()
    file_name = Path(normalized_rename_path).name or None
    target_dir = _resolve_preview_target_dir(normalized_rename_path, mediainfo.type)
    library_path = _resolve_preview_library_path(DirectoryHelper(), mediainfo, src_path)
    full_path = (
        (Path(library_path) / normalized_rename_path).as_posix()
        if library_path
        else None
    )
    return schemas.Response(
        success=True,
        data=TransferNamePreviewData(
            category=category_path,
            target_dir=target_dir,
            file_name=file_name,
            rename_path=normalized_rename_path,
            library_path=library_path,
            full_path=full_path,
            content_variant=getattr(metainfo, "content_variant", None) or None,
        ),
    )


@router.get("/queue", summary="查询整理队列", response_model=List[schemas.TransferJob])
async def query_queue(_: User = Depends(get_current_admin)) -> Any:
    """
    查询整理队列
    :param _: 管理员校验
    """
    return TransferChain().get_queue_tasks()


@router.delete(
    "/queue/all", summary="批量停止并清空整理队列", response_model=schemas.Response
)
async def clear_queue(_: User = Depends(get_current_admin)) -> Any:
    """
    批量取消所有尚未开始的待整理任务，并向运行中整理任务发送停止信号。
    :param _: 管理员校验
    """
    result = TransferChain().clear_queue()
    cancelled = int(result.get("cancelled", 0))
    stopping = int(result.get("stopping", 0))
    if cancelled == 0 and stopping == 0:
        message = "当前没有可停止的整理任务"
    elif stopping > 0 and cancelled > 0:
        message = f"已取消 {cancelled} 个待整理任务，并向 {stopping} 个运行中任务发送停止信号"
    elif stopping > 0:
        message = f"已向 {stopping} 个运行中整理任务发送停止信号"
    else:
        message = f"已停止并清空 {cancelled} 个待整理任务"
    return schemas.Response(
        success=True,
        message=message,
        data={"cancelled": cancelled, "stopping": stopping},
    )


@router.delete(
    "/queue", summary="从整理队列中删除任务", response_model=schemas.Response
)
async def remove_queue(
    fileitem: schemas.FileItem, _: User = Depends(get_current_admin)
) -> Any:
    """
    从整理队列中删除任务
    :param fileitem: 文件项
    :param _: 管理员校验
    """
    TransferChain().remove_from_queue(fileitem)
    # 取消整理
    global_vars.stop_transfer(fileitem.path)
    return schemas.Response(success=True)


def _parse_history_season(raw_season: Any) -> Optional[int]:
    """
    安全解析历史记录季号字段（兼容 S01、S01-S02、纯数字及脏值）。
    """
    if raw_season is None:
        return None
    match = re.search(r"(\d+)", str(raw_season))
    if not match:
        return None
    return int(match.group(1))


def _parse_history_episodes(raw_episodes: Any) -> Optional[str]:
    """
    安全解析历史记录集数字段（兼容 E01、E01-E03、E01,E03、E01-E03,E05 等格式）。
    """
    if not raw_episodes:
        return None
    text = str(raw_episodes).strip()
    if not text:
        return None
    # 兼容单一简单格式 E01 -> "01"
    if "," not in text and "-" not in text:
        cleaned = re.sub(r"^[Ee]+", "", text).strip()
        return cleaned if cleaned.isdigit() else None
    episodes: list[int] = []
    for part in text.split(","):
        token = part.strip()
        if not token:
            continue
        if "-" in token:
            bounds = token.split("-", 1)
            start_match = re.search(r"(\d+)", bounds[0])
            end_match = re.search(r"(\d+)", bounds[1])
            if not start_match or not end_match:
                continue
            start_ep = int(start_match.group(1))
            end_ep = int(end_match.group(1))
            if end_ep < start_ep or (end_ep - start_ep) > 2000:
                continue
            episodes.extend(range(start_ep, end_ep + 1))
        else:
            ep_match = re.search(r"(\d+)", token)
            if ep_match:
                episodes.append(int(ep_match.group(1)))
    if not episodes:
        return None
    return ",".join(str(ep) for ep in episodes)


def _get_history_source_fileitem(history: TransferHistory) -> Optional[FileItem]:
    """
    根据整理历史推导重新整理的源文件项：成功移动的记录使用目的文件，其余使用原始源文件。
    """
    mode = str(getattr(history, "mode", None) or "")
    dest_fileitem = getattr(history, "dest_fileitem", None)
    if history.status and ("move" in mode) and isinstance(dest_fileitem, dict):
        return FileItem(**dest_fileitem)
    src_fileitem = getattr(history, "src_fileitem", None)
    if isinstance(src_fileitem, dict):
        return FileItem(**src_fileitem)
    raw_src = getattr(history, "src", None)
    if raw_src:
        src_path = Path(str(raw_src))
        return FileItem(
            storage=getattr(history, "src_storage", None) or "local",
            path=src_path.as_posix(),
            name=src_path.name,
            basename=src_path.stem,
            type="file",
            extension=src_path.suffix.lstrip(".") or None,
        )
    return None


def _resolve_manual_transfer_source_fileitems(
    transer_item: ManualTransferItem, db: Session
) -> tuple[List[FileItem], Optional[str]]:
    """
    从手动整理请求中解析源文件项。
    """
    if transer_item.logids:
        fileitems: List[FileItem] = []
        for logid in transer_item.logids:
            history: TransferHistory = TransferHistory.get(db, logid)
            if not history:
                return [], f"整理记录不存在，ID：{logid}"
            resolved_item = _get_history_source_fileitem(history)
            if not resolved_item:
                return [], f"整理记录缺少源文件信息，ID：{logid}"
            fileitems.append(resolved_item)
        return fileitems, None

    if transer_item.logid:
        history: TransferHistory = TransferHistory.get(db, transer_item.logid)
        if not history:
            return [], f"整理记录不存在，ID：{transer_item.logid}"
        resolved_item = _get_history_source_fileitem(history)
        if not resolved_item:
            return [], f"整理记录缺少源文件信息，ID：{transer_item.logid}"
        return [resolved_item], None

    if transer_item.fileitems:
        return [fileitem for fileitem in transer_item.fileitems if fileitem], None
    if transer_item.fileitem:
        return [transer_item.fileitem], None
    return [], None


def _get_manual_transfer_histories(
    transer_item: ManualTransferItem, db: Session
) -> tuple[List[TransferHistory], Optional[str]]:
    """
    按请求中的 logids（优先）或 logid 批量查询整理历史记录，任一记录不存在时返回错误信息。
    """
    logids = transer_item.logids or ([transer_item.logid] if transer_item.logid else [])
    histories: List[TransferHistory] = []
    for logid in logids:
        history: TransferHistory = TransferHistory.get(db, logid)
        if not history:
            return [], f"整理记录不存在，ID：{logid}"
        histories.append(history)
    return histories, None


def _build_manual_transfer_options(
    transer_item: ManualTransferItem, history: Optional[TransferHistory] = None
) -> dict:
    """
    生成单个整理源的识别与下载上下文。

    未携带历史记录时直接使用请求参数；携带历史记录时，只在复用历史识别信息的情况下
    用历史记录覆盖媒体、季集与下载器信息，并在非预览、非重新整理时记录需清理的旧目的文件。
    """
    options: dict = {
        "downloader": None,
        "download_hash": None,
        "cleanup_dest_fileitem": None,
        "type_name": transer_item.type_name,
        "tmdbid": transer_item.tmdbid,
        "doubanid": transer_item.doubanid,
        "bangumiid": transer_item.bangumiid,
        "anilistid": transer_item.anilistid,
        "media_source": transer_item.media_source,
        "media_id": transer_item.media_id,
        "season": transer_item.season,
        "episode_group": transer_item.episode_group,
        "episode_detail": transer_item.episode_detail,
    }
    if history is None:
        return options

    # 仅对成功且非移动模式的历史记录安排旧目标清理，严禁在 status=0 失败记录上删除目标文件
    history_mode = str(getattr(history, "mode", None) or "")
    if (
        history.status
        and not ("move" in history_mode)
        and isinstance(history.dest_fileitem, dict)
        and not transer_item.preview
        and not transer_item.reorganize
    ):
        options["cleanup_dest_fileitem"] = FileItem(**history.dest_fileitem)

    if not transer_item.from_history:
        return options

    # 下载器与 Hash 是同一组下载上下文，重新识别时由当前文件路径重新匹配。
    options["downloader"] = history.downloader
    options["download_hash"] = history.download_hash
    options["type_name"] = history.type if history.type else transer_item.type_name
    try:
        options["tmdbid"] = int(history.tmdbid) if history.tmdbid else transer_item.tmdbid
    except (TypeError, ValueError):
        options["tmdbid"] = transer_item.tmdbid
    options["doubanid"] = (
        str(history.doubanid) if history.doubanid else transer_item.doubanid
    )
    options["bangumiid"] = history.bangumiid or transer_item.bangumiid
    options["anilistid"] = history.anilistid or transer_item.anilistid
    options["media_source"] = history.media_source or transer_item.media_source
    options["media_id"] = history.media_id or transer_item.media_id
    parsed_season = _parse_history_season(history.seasons)
    options["season"] = parsed_season if parsed_season is not None else transer_item.season
    options["episode_group"] = history.episode_group or transer_item.episode_group
    parsed_episodes = _parse_history_episodes(history.episodes)
    if parsed_episodes is not None:
        options["episode_detail"] = parsed_episodes
    return options


def _deduplicate_fileitems(fileitems: List[FileItem]) -> List[FileItem]:
    """
    按存储和路径去重文件项。
    """
    dedup_fileitems: List[FileItem] = []
    seen_paths = set()
    for current_fileitem in fileitems:
        storage = current_fileitem.storage or "local"
        path = current_fileitem.path
        if not path:
            continue
        key = (storage, path)
        if key in seen_paths:
            continue
        seen_paths.add(key)
        dedup_fileitems.append(current_fileitem)
    return dedup_fileitems


def _build_manual_transfer_target_path(
    directory: Optional[schemas.TransferDirectoryConf] = None,
) -> schemas.ManualTransferTargetPath:
    """
    根据目录配置生成手动整理目的路径响应。
    """
    if not directory or not directory.library_path:
        return schemas.ManualTransferTargetPath()

    return schemas.ManualTransferTargetPath(
        target_storage=directory.library_storage or "local",
        target_path=directory.library_path,
        transfer_type=directory.transfer_type,
        scrape=directory.scraping or False,
        library_type_folder=directory.library_type_folder or False,
        library_category_folder=directory.library_category_folder or False,
    )


def _get_manual_transfer_target_key(
    directory: schemas.TransferDirectoryConf,
) -> tuple[Optional[str], Optional[str]]:
    """
    生成目的目录唯一键。
    """
    return (
        directory.library_storage or "local",
        Path(directory.library_path).as_posix() if directory.library_path else None,
    )


@router.post(
    "/manual/target-path",
    summary="匹配手动转移目的路径",
    response_model=schemas.Response,
)
def match_manual_transfer_target_path(
    transer_item: ManualTransferItem,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    根据源文件匹配手动整理目的路径。

    :param transer_item: 手工整理项
    :param db: 数据库
    :param _: Token校验
    """
    src_fileitems, error_message = _resolve_manual_transfer_source_fileitems(
        transer_item=transer_item,
        db=db,
    )
    if error_message:
        return schemas.Response(success=False, message=error_message)

    matched_directories: List[schemas.TransferDirectoryConf] = []
    target_storage = transer_item.target_storage or None
    for src_fileitem in _deduplicate_fileitems(src_fileitems):
        directory = DirectoryHelper().get_dir(
            media=None,
            storage=src_fileitem.storage or "local",
            src_path=Path(src_fileitem.path),
            target_storage=target_storage,
        )
        if not directory or not directory.library_path:
            return schemas.Response(
                success=True,
                data=schemas.ManualTransferTargetPath().model_dump(),
            )
        matched_directories.append(directory)

    if not matched_directories:
        return schemas.Response(
            success=True,
            data=schemas.ManualTransferTargetPath().model_dump(),
        )

    first_directory = matched_directories[0]
    first_key = _get_manual_transfer_target_key(first_directory)
    if any(
        _get_manual_transfer_target_key(directory) != first_key
        for directory in matched_directories[1:]
    ):
        return schemas.Response(
            success=True,
            data=schemas.ManualTransferTargetPath().model_dump(),
        )

    return schemas.Response(
        success=True,
        data=_build_manual_transfer_target_path(first_directory).model_dump(),
    )


@router.post(
    "/manual/history",
    summary="查询手动转移成功历史",
    response_model=schemas.Response,
)
def query_manual_transfer_history(
    transer_item: ManualTransferItem,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    查询文件或目录命中的成功整理记录。

    :param transer_item: 手工整理项
    :param db: 数据库
    :param _: Token校验
    """
    src_fileitems, error_message = _resolve_manual_transfer_source_fileitems(
        transer_item=transer_item,
        db=db,
    )
    if error_message:
        return schemas.Response(success=False, message=error_message)

    histories = TransferChain().get_manual_transfer_histories(
        _deduplicate_fileitems(src_fileitems)
    )
    history_info = schemas.ManualTransferHistoryInfo(
        reorganize=bool(histories),
        history_count=len(histories),
    )
    return schemas.Response(success=True, data=history_info.model_dump())


@router.post("/manual", summary="手动转移", response_model=schemas.Response)
def manual_transfer(
    transer_item: ManualTransferItem,
    background: Optional[bool] = False,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    手动转移，文件或历史记录，支持自定义剧集识别格式
    :param transer_item: 手工整理项
    :param background: 后台运行
    :param db: 数据库
    :param _: Token校验
    """
    target_path = Path(transer_item.target_path) if transer_item.target_path else None

    # 每个整理源携带各自的识别上下文（历史记录来源会带上自己的媒体、季集与下载信息）
    sources: List[dict] = []
    if transer_item.logids or transer_item.logid:
        histories, error_message = _get_manual_transfer_histories(transer_item, db)
        if error_message:
            return schemas.Response(success=False, message=error_message)
        for history in histories:
            resolved_item = _get_history_source_fileitem(history)
            if not resolved_item:
                return schemas.Response(
                    success=False,
                    message=f"整理记录缺少源文件信息，ID：{getattr(history, 'id', '')}",
                )
            sources.append(
                {
                    "fileitem": resolved_item,
                    # 历史记录来源强制转移
                    "force": True,
                    "options": _build_manual_transfer_options(transer_item, history),
                }
            )
    else:
        src_fileitems, _error = _resolve_manual_transfer_source_fileitems(
            transer_item=transer_item, db=db
        )
        for src_fileitem in src_fileitems:
            sources.append(
                {
                    "fileitem": src_fileitem,
                    "force": False,
                    "options": _build_manual_transfer_options(transer_item),
                }
            )

    # 按存储和路径去重，保留首次出现的整理源
    dedup_sources: List[dict] = []
    seen_paths = set()
    for source in sources:
        current_fileitem = source["fileitem"]
        storage = current_fileitem.storage or "local"
        path = current_fileitem.path
        if not path:
            continue
        key = (storage, path)
        if key in seen_paths:
            continue
        seen_paths.add(key)
        dedup_sources.append(source)
    sources = dedup_sources
    if not sources:
        return schemas.Response(success=False, message="缺少参数")

    # 逐个整理源解析媒体类型与自定义格式，发现非法参数时在执行任何整理前返回
    for source in sources:
        options = source["options"]
        # 类型（“自动/auto/none”按未指定处理）
        mtype = None
        type_name = str(options["type_name"]).strip() if options["type_name"] else ""
        if type_name and type_name.lower() not in {"自动", "auto", "none"}:
            try:
                mtype = MediaType(type_name)
            except ValueError:
                return schemas.Response(
                    success=False, message=f"不支持的媒体类型：{type_name}"
                )
        # 自定义格式
        epformat = None
        if (
            transer_item.episode_offset
            or transer_item.episode_part
            or options["episode_detail"]
            or transer_item.episode_format
        ):
            epformat = schemas.EpisodeFormat(
                format=transer_item.episode_format,
                detail=options["episode_detail"],
                part=transer_item.episode_part,
                offset=transer_item.episode_offset,
            )
        source["mtype"] = mtype
        source["epformat"] = epformat

    def _run_chain_manual_transfer(
        source: dict,
        sync_extra_files: bool,
        meta: Optional[MetaBase] = None,
    ):
        """
        按整理源自身的上下文调用整理链手动整理。
        """
        options = source["options"]
        call_kwargs: Dict[str, Any] = {
            "fileitem": source["fileitem"],
            "target_storage": transer_item.target_storage,
            "target_path": target_path,
            "tmdbid": options["tmdbid"],
            "doubanid": options["doubanid"],
            "bangumiid": options["bangumiid"],
            "anilistid": options["anilistid"],
            "media_source": options["media_source"],
            "media_id": options["media_id"],
            "mtype": source["mtype"],
            "season": options["season"],
            "episode_group": options["episode_group"],
            "transfer_type": transer_item.transfer_type,
            "epformat": source["epformat"],
            "min_filesize": transer_item.min_filesize,
            "scrape": transer_item.scrape,
            "library_type_folder": transer_item.library_type_folder,
            "library_category_folder": transer_item.library_category_folder,
            "force": source["force"],
            "background": background,
            "downloader": options["downloader"],
            "download_hash": options["download_hash"],
            "preview": transer_item.preview,
            "reorganize": transer_item.reorganize,
            "sync_extra_files": sync_extra_files,
            "cleanup_dest_fileitem": options["cleanup_dest_fileitem"],
        }
        if meta is not None:
            call_kwargs["meta"] = meta
        return TransferChain().manual_transfer(**call_kwargs)

    explicit_selected_files = bool(transer_item.fileitems)
    # 前端显式选择的文件或多条历史记录需要逐个处理并汇总结果
    batch_mode = explicit_selected_files or len(sources) > 1

    def _source_ext(item: FileItem) -> str:
        """提取文件项小写扩展名（含前导点）。"""
        if not item or item.type != "file":
            return ""
        if item.extension:
            return f".{item.extension.lstrip('.').lower()}"
        return Path(item.path).suffix.lower() if item.path else ""

    def _source_parent_key(item: FileItem) -> Tuple[str, str]:
        """生成批量同目录归属键。"""
        storage = str(item.storage or "local").strip().lower()
        parent = Path(str(item.path).replace("\\", "/")).parent.as_posix().rstrip("/") or "/"
        return storage, parent

    def _apply_source_overrides(target_meta: MetaBase, source: dict) -> MetaBase:
        """应用手动整理季号与自定义集数格式覆盖。"""
        options = source["options"]
        if options.get("season") is not None:
            target_meta.begin_season = options["season"]
        epformat = source.get("epformat")
        if epformat:
            formatter = FormatParser(
                eformat=epformat.format,
                details=epformat.detail,
                part=epformat.part,
                offset=epformat.offset,
            )
            begin_ep, end_ep, part = formatter.split_episode(
                file_name=Path(source["fileitem"].path).name,
                file_meta=target_meta,
            )
            if begin_ep is not None:
                target_meta.begin_episode = begin_ep
            if part is not None:
                target_meta.part = part
            if end_ep is not None:
                target_meta.end_episode = end_ep
        return target_meta

    def _build_failure_preview_item(file_item: FileItem, message: str) -> dict:
        """
        构造手动整理预览失败项。
        """
        return {
            "source": file_item.path if file_item else None,
            "target": None,
            "target_dir": None,
            "success": False,
            "message": message,
            "type": None,
            "title": None,
            "season": None,
            "episode": None,
            "episode_end": None,
            "part": None,
            "org_string": None,
            "apply_words": [],
            "resource_team": None,
            "customization": None,
            "content_variant": None,
        }

    def _merge_messages(messages: List[str]) -> str:
        """
        合并手动整理批量预览提示信息。
        """
        valid_messages = [msg for msg in messages if msg]
        if not valid_messages:
            return ""
        return "、".join(valid_messages[:2]) + (
            f"，等{len(valid_messages)}条消息" if len(valid_messages) > 2 else ""
        )

    # 批量处理：显式文件列表按选中的文件逐个处理，避免将目录整体展开；历史记录按各自上下文逐条处理。
    if batch_mode:
        preview_items: List[dict] = []
        error_messages: List[str] = []
        all_success = True
        media_exts = {ext.lower() for ext in (settings.RMT_MEDIAEXT or ())}
        extra_exts = {
            ext.lower()
            for ext in (*(settings.RMT_SUBEXT or ()), *(settings.RMT_AUDIOEXT or ()))
        }
        batch_sources = list(sources)
        cached_main_metas_by_dir: Dict[
            Tuple[str, str], List[Tuple[FileItem, MetaBase]]
        ] = {}

        # 当显式多选同时包含同目录主视频和伴随字幕/音轨时，先整理主视频并在 move 前预热缓存其补全后的 meta，
        # 防止先移走主视频后紧接着整理的伴随字幕失去参照而缺参失配。
        if explicit_selected_files:
            main_dirs = {
                _source_parent_key(src["fileitem"])
                for src in batch_sources
                if _source_ext(src["fileitem"]) in media_exts
                or _source_ext(src["fileitem"]) == ".webm"
            }
            paired_dirs = {
                _source_parent_key(src["fileitem"])
                for src in batch_sources
                if _source_ext(src["fileitem"]) in extra_exts
                and _source_parent_key(src["fileitem"]) in main_dirs
            }
            if paired_dirs:
                batch_sources.sort(
                    key=lambda src: (
                        1 if _source_ext(src["fileitem"]) in extra_exts else 0
                    )
                )
                enrich_chain = TransferChain()
                download_history_meta_cache: Dict[
                    Tuple[str, str, Tuple[str, ...]], Optional[MetaBase]
                ] = {}
                for src in batch_sources:
                    src_item = src["fileitem"]
                    src_ext = _source_ext(src_item)
                    if src_ext not in media_exts and src_ext != ".webm":
                        continue
                    dir_key = _source_parent_key(src_item)
                    if dir_key not in paired_dirs:
                        continue
                    main_path = Path(src_item.path)
                    main_meta = MetaInfoPath(main_path)
                    if not main_meta:
                        continue
                    _apply_source_overrides(main_meta, src)
                    if hasattr(enrich_chain, "enrich_local_path_meta"):
                        known_formats = (
                            [settings.RENAME_FORMAT(src["mtype"])]
                            if src.get("mtype")
                            else None
                        )
                        enrich_chain.enrich_local_path_meta(
                            meta=main_meta,
                            file_path=main_path,
                            fileitem=src_item,
                            filetype="file",
                            download_hash=src["options"].get("download_hash"),
                            download_history_meta_cache=download_history_meta_cache,
                            rename_formats=known_formats,
                            sync_sibling_main=False,
                        )
                    cached_main_metas_by_dir.setdefault(dir_key, []).append(
                        (src_item, main_meta)
                    )

        for source in batch_sources:
            src_fileitem = source["fileitem"]
            companion_meta: Optional[MetaBase] = None
            if (
                explicit_selected_files
                and cached_main_metas_by_dir
                and _source_ext(src_fileitem) in extra_exts
            ):
                dir_mains = cached_main_metas_by_dir.get(
                    _source_parent_key(src_fileitem), []
                )
                if dir_mains:
                    matched_main_item = (
                        transfer_chain_mod.TransferChain.match_related_main_fileitem(
                            extra_fileitem=src_fileitem,
                            main_fileitems=[m[0] for m in dir_mains],
                        )
                    )
                    if matched_main_item:
                        matched_main_meta = next(
                            (
                                m_meta
                                for m_item, m_meta in dir_mains
                                if m_item.path == matched_main_item.path
                            ),
                            None,
                        )
                        if matched_main_meta:
                            companion_meta = deepcopy(matched_main_meta)
                    else:
                        extra_meta = MetaInfoPath(Path(src_fileitem.path))
                        if extra_meta:
                            _apply_source_overrides(extra_meta, source)
                            same_media_metas = [
                                m_meta
                                for _, m_meta in dir_mains
                                if transfer_chain_mod.TransferChain.is_same_media_meta(
                                    m_meta, extra_meta
                                )
                            ]
                            if len(same_media_metas) == 1:
                                companion_meta = (
                                    transfer_chain_mod.TransferChain.sync_companion_meta(
                                        extra_meta,
                                        same_media_metas[0],
                                    )
                                )
                            elif len(dir_mains) == 1:
                                # 同目录本次仅显式选中 1 个主视频（如中英文异名 沙丘.mkv + Dune.2021.en.srt）：
                                # 校验无季集/明确年份冲突后，按该唯一主视频同步技术参数
                                only_main_meta = dir_mains[0][1]
                                main_year = getattr(only_main_meta, "year", None)
                                extra_year = getattr(extra_meta, "year", None)
                                year_conflict = bool(
                                    main_year and extra_year and str(main_year) != str(extra_year)
                                )
                                main_ep = getattr(only_main_meta, "begin_episode", None)
                                extra_ep = getattr(extra_meta, "begin_episode", None)
                                ep_compatible = (
                                    (main_ep is None and extra_ep is None)
                                    or (
                                        main_ep is not None
                                        and extra_ep is not None
                                        and int(main_ep) == int(extra_ep)
                                    )
                                )
                                main_season = getattr(only_main_meta, "begin_season", None)
                                extra_season = getattr(extra_meta, "begin_season", None)
                                season_compatible = (
                                    (main_season is None and extra_season is None)
                                    or (main_season is None and extra_season == 1)
                                    or (extra_season is None and main_season == 1)
                                    or (
                                        main_season is not None
                                        and extra_season is not None
                                        and int(main_season) == int(extra_season)
                                    )
                                )
                                has_explicit_media = any(
                                    source["options"].get(k)
                                    for k in (
                                        "tmdbid",
                                        "doubanid",
                                        "bangumiid",
                                        "anilistid",
                                        "media_id",
                                    )
                                )
                                both_movies = (
                                    only_main_meta.type == MediaType.MOVIE
                                    and extra_meta.type == MediaType.MOVIE
                                )
                                if (
                                    not year_conflict
                                    and ep_compatible
                                    and season_compatible
                                    and (has_explicit_media or both_movies)
                                ):
                                    companion_meta = (
                                        transfer_chain_mod.TransferChain.sync_companion_meta(
                                            extra_meta,
                                            only_main_meta,
                                        )
                                    )

            state, errormsg = _run_chain_manual_transfer(
                source,
                sync_extra_files=not explicit_selected_files,
                meta=companion_meta,
            )
            if transer_item.preview:
                if isinstance(errormsg, dict):
                    preview_items.extend(errormsg.get("items") or [])
                    if errormsg.get("message"):
                        error_messages.append(errormsg.get("message"))
                    if not state:
                        all_success = False
                else:
                    if errormsg:
                        error_messages.append(str(errormsg))
                    preview_items.append(
                        _build_failure_preview_item(src_fileitem, str(errormsg))
                    )
                    all_success = False
            elif not state:
                all_success = False
                if isinstance(errormsg, list):
                    error_messages.extend([str(msg) for msg in errormsg if msg])
                elif errormsg:
                    error_messages.append(str(errormsg))

        if transer_item.preview:
            merged_preview_items: List[dict] = []
            seen_sources = set()
            for preview_item in preview_items:
                source_path = preview_item.get("source")
                if source_path in seen_sources:
                    continue
                seen_sources.add(source_path)
                merged_preview_items.append(preview_item)
            merged_message = _merge_messages(error_messages)
            preview_data = {
                "summary": {
                    "total": len(merged_preview_items),
                    "success": len(
                        [item for item in merged_preview_items if item.get("success")]
                    ),
                    "failed": len(
                        [item for item in merged_preview_items if not item.get("success")]
                    ),
                },
                "items": merged_preview_items,
                "message": merged_message,
            }
            return schemas.Response(
                success=True,
                message=merged_message or None,
                data=preview_data,
            )

        if not all_success:
            return schemas.Response(
                success=False,
                message=_merge_messages(error_messages),
            )
        return schemas.Response(success=True)

    # 开始转移
    state, errormsg = _run_chain_manual_transfer(sources[0], sync_extra_files=True)
    # 失败
    if not state:
        if isinstance(errormsg, list):
            errormsg = f"整理完成，{len(errormsg)} 个文件转移失败！"
        if isinstance(errormsg, dict):
            return schemas.Response(
                success=True,
                message=errormsg.get("message"),
                data=errormsg,
            )
        return schemas.Response(success=False, message=errormsg)
    # 成功
    if transer_item.preview:
        return schemas.Response(success=True, data=errormsg or {})
    return schemas.Response(success=True)


@router.post(
    "/episode-format/recommend",
    summary="推荐集数定位模板",
    response_model=schemas.Response,
)
def recommend_episode_format(
    recommend_item: EpisodeFormatRecommendItem,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    根据目录样本推荐集数定位模板
    :param recommend_item: 推荐请求
    :param _: Token校验
    """
    target_path = recommend_item.fileitem.path if recommend_item.fileitem else None
    logger.info(f"开始推荐集数定位模板：{target_path}")
    state, errmsg, data = TransferChain().recommend_episode_format(
        fileitem=recommend_item.fileitem,
        fileitems=recommend_item.fileitems,
    )
    if not state:
        logger.warn(f"推荐集数定位模板失败：{target_path} - {errmsg}")
        return schemas.Response(success=False, message=errmsg)
    logger.info(
        f"推荐集数定位模板成功：{target_path} - 规则 {data.get('rule_name') if data else None}"
    )
    return schemas.Response(success=True, data=data)


@router.get("/now", summary="立即执行下载器文件整理", response_model=schemas.Response)
def now(_: Annotated[str, Depends(verify_apitoken)]) -> Any:
    """
    立即执行下载器文件整理 API_TOKEN认证（?token=xxx）
    """
    TransferChain().process()
    return schemas.Response(success=True)

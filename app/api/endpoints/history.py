from pathlib import Path
from typing import List, Any, Optional

from fastapi import APIRouter, Depends, HTTPException, Query
from sqlalchemy import delete as sqlalchemy_delete, func, select
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app import schemas
from app.chain.storage import StorageChain
from app.core.event import eventmanager
from app.core.plugin import PluginManager
from app.core.security import verify_token
from app.db import get_async_db, get_db
from app.db.models import User
from app.db.models.downloadhistory import DownloadHistory, DownloadFiles
from app.db.models.transferhistory import TransferHistory
from app.db.user_oper import get_current_admin, get_current_admin_async
from app.log import logger
from app.schemas.types import EventType
from app.utils.jieba import cut as jieba_cut

router = APIRouter()


@router.get(
    "/download",
    summary="查询下载历史记录",
    response_model=List[schemas.DownloadHistory],
)
async def download_history(
    page: int = Query(1, ge=1),
    count: int = Query(30, ge=1, le=200),
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    按下载时间倒序查询下载历史记录
    """
    if page is None or page < 1 or count is None or count < 1 or count > 200:
        raise HTTPException(status_code=422, detail="分页参数无效")
    return await DownloadHistory.async_list_by_page(db, page, count)


@router.delete("/download", summary="删除下载历史记录", response_model=schemas.Response)
async def delete_download_history(
    history_in: schemas.DownloadHistory,
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    删除下载历史记录并清理失去父记录的关联下载文件
    """
    if history_in.id is None:
        return schemas.Response(success=False, message="记录ID不能为空")
    history = await DownloadHistory.async_get(db, history_in.id)
    if not history:
        return schemas.Response(success=False, message="记录不存在")
    download_hash = history.download_hash
    await DownloadHistory.async_delete(db, history_in.id)
    if download_hash:
        hash_variants = list({download_hash, download_hash.lower(), download_hash.upper()})
        remaining = (
            await db.execute(
                select(func.count(DownloadHistory.id)).where(
                    DownloadHistory.download_hash.in_(hash_variants)
                )
            )
        ).scalar() or 0
        if remaining == 0:
            await db.execute(
                sqlalchemy_delete(DownloadFiles).where(
                    DownloadFiles.download_hash.in_(hash_variants)
                )
            )
            await db.commit()
    return schemas.Response(success=True)


def _glob_to_like(pattern: str) -> str:
    """
    将 glob 通配符模式转换为 SQL LIKE 模式（使用 \\ 作为转义字符）
    """
    result = pattern.replace("\\", "\\\\").replace("%", "\\%").replace("_", "\\_")
    return result.replace("*", "%").replace("?", "_")


def _enrich_transfer_history_strm(items: List[dict]) -> List[dict]:
    """
    调用已运行插件的 resolve_transfer_strm_paths 方法，为整理历史记录批量补齐 STRM 路径及可选云盘路径。

    插件返回字典支持按记录 ID（int 或 str）或目标路径 dest 索引，值可为字符串（直接作为 strm_path）
    或包含 strm_path / cloud_path 的字典。任意插件执行异常均会被捕获并跳过，不影响整理历史接口正常返回。
    """
    if not items:
        return items

    try:
        running_plugins = PluginManager().running_plugins
    except Exception as err:
        logger.warning(f"获取已运行插件列表失败，跳过整理历史 STRM 路径补齐：{err}")
        return items

    if not isinstance(running_plugins, dict) or not running_plugins:
        return items

    for plugin in running_plugins.values():
        resolver = getattr(plugin, "resolve_transfer_strm_paths", None)
        if not callable(resolver):
            continue
        try:
            resolved = resolver(items)
        except Exception as err:
            logger.warning(
                f"插件 {plugin.__class__.__name__} 解析整理历史 STRM 路径失败：{err}"
            )
            continue

        if not isinstance(resolved, dict) or not resolved:
            continue

        for item in items:
            if not isinstance(item, dict):
                continue
            item_id = item.get("id")
            dest = item.get("dest")
            entry = None
            if item_id is not None and item_id in resolved:
                entry = resolved[item_id]
            elif item_id is not None and str(item_id) in resolved:
                entry = resolved[str(item_id)]
            elif dest and dest in resolved:
                entry = resolved[dest]

            if not entry:
                continue

            strm_path: Optional[str] = None
            cloud_path: Optional[str] = None
            if isinstance(entry, str):
                strm_path = entry.strip()
            elif isinstance(entry, dict):
                raw_strm = entry.get("strm_path")
                raw_cloud = entry.get("cloud_path")
                if isinstance(raw_strm, str):
                    strm_path = raw_strm.strip()
                if isinstance(raw_cloud, str):
                    cloud_path = raw_cloud.strip()

            if strm_path and not item.get("strm_path"):
                item["strm_path"] = strm_path
            if cloud_path and not item.get("cloud_path"):
                item["cloud_path"] = cloud_path

    return items


@router.get("/transfer", summary="查询整理记录", response_model=schemas.Response)
async def transfer_history(
    title: Optional[str] = None,
    page: Optional[int] = 1,
    count: Optional[int] = 30,
    status: Optional[bool] = None,
    db: AsyncSession = Depends(get_async_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    查询整理记录，title 支持通配符 * 和 ?（如 *.mkv、*2024*）
    """
    if title == "失败":
        title = None
        status = False
    elif title == "成功":
        title = None
        status = True

    if title:
        if "*" in title or "?" in title:
            like_pattern = _glob_to_like(title)
            total = await TransferHistory.async_count_by_title(
                db, title=like_pattern, status=status, wildcard=True
            )
            result = await TransferHistory.async_list_by_title(
                db, title=like_pattern, page=page, count=count, status=status, wildcard=True
            )
        else:
            words = jieba_cut(title, HMM=False)
            like_pattern = "%".join(words)
            total = await TransferHistory.async_count_by_title(
                db, title=like_pattern, status=status
            )
            result = await TransferHistory.async_list_by_title(
                db, title=like_pattern, page=page, count=count, status=status
            )
    else:
        result = await TransferHistory.async_list_by_page(
            db, page=page, count=count, status=status
        )
        total = await TransferHistory.async_count(db, status=status)

    items = _enrich_transfer_history_strm([item.to_dict() for item in result])

    return schemas.Response(
        success=True,
        data={
            "list": items,
            "total": total,
        },
    )


@router.delete("/transfer", summary="删除整理记录", response_model=schemas.Response)
def delete_transfer_history(
    history_in: schemas.TransferHistory,
    deletesrc: Optional[bool] = False,
    deletedest: Optional[bool] = False,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    删除整理记录
    """
    history: TransferHistory = TransferHistory.get(db, history_in.id)
    if not history:
        return schemas.Response(success=False, message="记录不存在")
    # 册除媒体库文件
    if deletedest and history.dest_fileitem:
        dest_fileitem = schemas.FileItem(**history.dest_fileitem)
        StorageChain().delete_media_file(dest_fileitem)

    # 删除源文件
    if deletesrc and history.src_fileitem:
        src_fileitem = schemas.FileItem(**history.src_fileitem)
        state = StorageChain().delete_media_file(src_fileitem)
        if not state:
            return schemas.Response(
                success=False, message=f"{src_fileitem.path} 删除失败"
            )
        # 删除下载记录中关联的文件
        DownloadFiles.delete_by_fullpath(db, Path(src_fileitem.path).as_posix())
        # 发送事件
        eventmanager.send_event(
            EventType.DownloadFileDeleted,
            {"src": history.src, "hash": history.download_hash},
        )
    # 删除记录
    TransferHistory.delete(db, history_in.id)
    return schemas.Response(success=True)




@router.delete("/empty/transfer", summary="清空整理记录", response_model=schemas.Response)
async def empty_transfer_history(
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    清空整理记录（仅删除记录，不影响已整理的文件）
    """
    deleted = await TransferHistory.async_truncate(db)
    return schemas.Response(success=True, data={"deleted": deleted})

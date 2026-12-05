import copy
from typing import Optional

from fastapi import APIRouter, Depends

from app import schemas
from app.chain.download import DownloadChain
from app.chain.media import MediaChain
from app.chain.torrents import (
    TorrentsChain,
    async_torrents_cache_lock,
    build_legacy_torrent_cache_hash,
    build_torrent_cache_hash,
    slim_mediainfo_for_cache,
)
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo
from app.db.models import User
from app.db.user_oper import (
    get_current_admin,
    get_current_admin_async,
)
from app.log import logger
from app.utils.media import resolve_media_identity

router = APIRouter()


def _find_matching_cache_index(contexts: list, torrent_hash: str) -> Optional[int]:
    """
    优先按包含 enclosure/size 的精确哈希定位单条缓存，未命中时再向后兼容旧版 title+description 哈希。
    """
    for idx, context in enumerate(contexts):
        if build_torrent_cache_hash(context.torrent_info) == torrent_hash:
            return idx
    for idx, context in enumerate(contexts):
        if build_legacy_torrent_cache_hash(context.torrent_info) == torrent_hash:
            return idx
    return None


@router.get("/cache", summary="获取种子缓存", response_model=schemas.Response)
async def torrents_cache(_: User = Depends(get_current_admin_async)):
    """
    获取当前种子缓存数据
    """
    torrents_chain = TorrentsChain()

    # 获取spider和rss两种缓存
    if settings.SUBSCRIBE_MODE == "rss":
        cache_info = await torrents_chain.async_get_torrents("rss")
    else:
        cache_info = await torrents_chain.async_get_torrents("spider")

    # 统计信息
    torrent_count = sum(len(torrents) for torrents in cache_info.values())

    # 转换为前端需要的格式
    torrent_data = []
    for domain, contexts in cache_info.items():
        for context in contexts:
            torrent_hash = build_torrent_cache_hash(context.torrent_info)
            torrent_data.append(
                {
                    "hash": torrent_hash,
                    "domain": domain,
                    "title": context.torrent_info.title,
                    "description": context.torrent_info.description,
                    "size": context.torrent_info.size,
                    "pubdate": context.torrent_info.pubdate,
                    "site_name": context.torrent_info.site_name,
                    "media_name": context.media_info.title
                    if context.media_info
                    else "",
                    "media_year": context.media_info.year if context.media_info else "",
                    "media_type": context.media_info.type if context.media_info else "",
                    "season_episode": context.meta_info.season_episode
                    if context.meta_info
                    else "",
                    "resource_term": context.meta_info.resource_term
                    if context.meta_info
                    else "",
                    "enclosure": context.torrent_info.enclosure,
                    "page_url": context.torrent_info.page_url,
                    "poster_path": context.media_info.get_poster_image()
                    if context.media_info
                    else "",
                    "backdrop_path": context.media_info.get_backdrop_image()
                    if context.media_info
                    else "",
                }
            )

    return schemas.Response(
        success=True,
        data={"count": torrent_count, "sites": len(cache_info), "data": torrent_data},
    )


@router.delete(
    "/cache/{domain}/{torrent_hash}",
    summary="删除指定种子缓存",
    response_model=schemas.Response,
)
async def delete_cache(
    domain: str,
    torrent_hash: str,
    _: User = Depends(get_current_admin_async),
):
    """
    删除指定的种子缓存
    :param domain: 站点域名
    :param torrent_hash: 种子hash（使用title+description的md5）
    :param _: 当前用户，必须是超级用户
    """

    torrents_chain = TorrentsChain()

    try:
        async with async_torrents_cache_lock():
            # 持锁获取并更新当前缓存，防止与定时 refresh() 并发互相覆盖
            cache_data = await torrents_chain.async_get_torrents()

            if domain not in cache_data:
                return schemas.Response(success=False, message=f"站点 {domain} 缓存不存在")

            # 查找并仅删除命中的目标种子，避免同标题不同版本被连坐误删
            domain_contexts = list(cache_data[domain])
            target_idx = _find_matching_cache_index(domain_contexts, torrent_hash)
            if target_idx is None:
                return schemas.Response(success=False, message="未找到指定的种子")

            domain_contexts.pop(target_idx)
            cache_data[domain] = domain_contexts

            # 保存更新后的缓存
            await torrents_chain.async_save_cache(cache_data, torrents_chain.cache_file)

        return schemas.Response(success=True, message="种子删除成功")
    except Exception as e:
        return schemas.Response(success=False, message=f"删除失败：{str(e)}")


@router.delete("/cache", summary="清理种子缓存", response_model=schemas.Response)
async def clear_cache(_: User = Depends(get_current_admin_async)):
    """
    清理所有种子缓存
    """
    torrents_chain = TorrentsChain()

    try:
        await torrents_chain.async_clear_torrents()
        return schemas.Response(success=True, message="种子缓存清理完成")
    except Exception as e:
        return schemas.Response(success=False, message=f"清理失败：{str(e)}")


@router.post("/cache/refresh", summary="刷新种子缓存", response_model=schemas.Response)
def refresh_cache(_: User = Depends(get_current_admin)):
    """
    刷新种子缓存
    """
    from app.chain.torrents import TorrentsChain

    torrents_chain = TorrentsChain()

    try:
        result = torrents_chain.refresh()

        # 统计刷新结果
        total_count = sum(len(torrents) for torrents in result.values())
        sites_count = len(result)

        return schemas.Response(
            success=True,
            message=f"缓存刷新完成，共刷新 {sites_count} 个站点，{total_count} 个种子",
        )
    except Exception as e:
        return schemas.Response(success=False, message=f"刷新失败：{str(e)}")


@router.post(
    "/cache/reidentify/{domain}/{torrent_hash}",
    summary="重新识别种子",
    response_model=schemas.Response,
)
async def reidentify_cache(
    domain: str,
    torrent_hash: str,
    tmdbid: Optional[int] = None,
    doubanid: Optional[str] = None,
    bangumiid: Optional[int] = None,
    anilistid: Optional[int] = None,
    media_source: Optional[str] = None,
    media_id: Optional[str] = None,
    _: User = Depends(get_current_admin_async),
):
    """
    重新识别指定的种子
    :param domain: 站点域名
    :param torrent_hash: 种子hash（使用title+description的md5）
    :param tmdbid: 手动指定的TMDB ID
    :param doubanid: 手动指定的豆瓣ID
    :param bangumiid: 手动指定的 Bangumi ID
    :param anilistid: 手动指定的 AniList ID
    :param media_source: 媒体数据源
    :param media_id: 数据源原生 ID
    :param _: 当前用户，必须是超级用户
    """

    torrents_chain = TorrentsChain()
    media_chain = MediaChain()

    try:
        # 先在锁保护下定位目标种子信息（将耗时远端识别放到锁外执行）
        async with async_torrents_cache_lock():
            cache_snapshot = await torrents_chain.async_get_torrents()
            if domain not in cache_snapshot:
                return schemas.Response(success=False, message=f"站点 {domain} 缓存不存在")
            target_idx = _find_matching_cache_index(cache_snapshot[domain], torrent_hash)
            if target_idx is None:
                return schemas.Response(success=False, message="未找到指定的种子")
            target_snapshot = cache_snapshot[domain][target_idx]
            target_title = target_snapshot.torrent_info.title
            target_description = target_snapshot.torrent_info.description
            target_exact_hash = build_torrent_cache_hash(target_snapshot.torrent_info)

        # 重新识别
        meta = MetaInfo(
            title=target_title,
            subtitle=target_description,
        )
        if tmdbid or doubanid or bangumiid or anilistid or media_source or media_id:
            # 手动指定媒体信息
            mediainfo = await media_chain.async_recognize_media(
                meta=meta,
                tmdbid=tmdbid,
                doubanid=doubanid,
                bangumiid=bangumiid,
                anilistid=anilistid,
                source=media_source,
                mediaid=media_id,
            )
        else:
            # 自动重新识别
            mediainfo = await media_chain.async_recognize_by_meta(meta)

        if not mediainfo:
            # 创建空的媒体信息
            mediainfo = MediaInfo()
        else:
            # 裁剪重字段但保留 production_countries/genres/spoken_languages 等过滤规则字段
            mediainfo = slim_mediainfo_for_cache(mediainfo)

        media_source_value, recognized_id = resolve_media_identity(media=mediainfo)
        recognized = bool(media_source_value and recognized_id)

        # 持锁重新读取最新缓存合并写回，避免覆盖并发 refresh() 写入的新种子
        try:
            async with async_torrents_cache_lock():
                cache_data = await torrents_chain.async_get_torrents()
                if domain not in cache_data:
                    return schemas.Response(success=False, message=f"站点 {domain} 缓存不存在")
                latest_idx = _find_matching_cache_index(cache_data[domain], target_exact_hash)
                if latest_idx is None:
                    latest_idx = _find_matching_cache_index(cache_data[domain], torrent_hash)
                if latest_idx is None:
                    return schemas.Response(success=False, message="未找到指定的种子")
                target_context = cache_data[domain][latest_idx]
                # 保存修改前上下文快照，以便同步清除前后身份对应的普通下载失败冷却
                original_context = copy.copy(target_context)
                # 更新上下文中的媒体信息及识别状态
                target_context.meta_info = meta
                target_context.media_info = mediainfo
                target_context.match_source = str(media_source_value) if recognized else "unknown"
                target_context.candidate_recognized = recognized
                target_context.media_info_is_target = False
                target_context.media_recognize_fail_count = 0 if recognized else 1
                await torrents_chain.async_save_cache(cache_data, torrents_chain.cache_file)
        except Exception as save_err:
            logger.error(f"重新识别后保存种子缓存失败：{save_err}")
            return schemas.Response(success=False, message="种子缓存保存失败，请稍后重试")

        if recognized:
            try:
                await DownloadChain().async_clear_download_failure(
                    [original_context, target_context]
                )
            except Exception as reset_err:
                logger.error(f"重新识别后清除资源下载失败记录失败：{reset_err}")
                return schemas.Response(
                    success=False,
                    message="重新识别已保存，但清除下载失败记录失败，请重试",
                )

        return schemas.Response(
            success=True,
            message="重新识别完成",
            data={
                "media_name": mediainfo.title if mediainfo else "",
                "media_year": mediainfo.year if mediainfo else "",
                "media_type": mediainfo.type.value
                if mediainfo and mediainfo.type
                else "",
            },
        )
    except Exception as e:
        return schemas.Response(success=False, message=f"重新识别失败：{str(e)}")

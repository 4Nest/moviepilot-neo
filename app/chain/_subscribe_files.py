"""订阅相关下载与媒体库文件统计及剧集分桶聚合子模块。"""

from pathlib import Path
from typing import Any, Dict, List, Optional

from app import schemas
from app.chain._subscribe_state import (
    _build_fallback_subscribe_mediainfo,
    _build_valid_subscribe_meta,
    _extract_media_id_map,
    _subscribe_recognize_kwargs,
    filter_subscribe_download_histories,
)
from app.chain.mediaserver import MediaServerChain
from app.chain.tmdb import TmdbChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.core import metainfo as _metainfo_module
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models.subscribe import Subscribe
from app.helper.mediaserver import MediaServerHelper
from app.log import logger
from app.schemas.types import MediaType
from app.utils.media import normalize_media_source


def build_subscribe_episodes(
    subscribe: Subscribe,
    *,
    is_tv: bool,
    tmdb_chain_cls: Any = TmdbChain,
) -> Dict[int, schemas.SubscribeEpisodeInfo]:
    """构造订阅文件统计的分集骨架；TMDB 分集拉取失败或为空时回退到订阅集数范围。"""
    episodes: Dict[int, schemas.SubscribeEpisodeInfo] = {}
    if not is_tv:
        info = schemas.SubscribeEpisodeInfo()
        info.title = subscribe.name
        episodes[0] = info
        return episodes

    tmdb_id = subscribe.tmdbid
    if (
        not tmdb_id
        and normalize_media_source(subscribe.media_source) == "themoviedb"
        and subscribe.media_id
        and str(subscribe.media_id).isdigit()
    ):
        tmdb_id = int(subscribe.media_id)

    if tmdb_id:
        season = subscribe.season if subscribe.season is not None else 1
        tmdb_episodes = tmdb_chain_cls().tmdb_episodes(
            tmdbid=tmdb_id,
            season=season,
            episode_group=subscribe.episode_group,
        )
        for episode in tmdb_episodes or []:
            if episode.episode_number is None:
                continue
            info = schemas.SubscribeEpisodeInfo()
            info.title = episode.name
            info.description = episode.overview
            info.backdrop = settings.TMDB_IMAGE_URL(episode.still_path, "w500")
            episodes[int(episode.episode_number)] = info

    if not episodes:
        # 非 TMDB 来源或 TMDB 分集接口暂时不可用时，按订阅起止集补齐分集槽位（保留 start_episode=0 的 E00 槽位）。
        total_episode = subscribe.total_episode or 0
        start_episode = (
            max(int(subscribe.start_episode), 0)
            if subscribe.start_episode is not None
            else 1
        )
        for i in range(start_episode, total_episode + 1):
            info = schemas.SubscribeEpisodeInfo()
            info.title = f"第 {i} 集"
            episodes[i] = info

    if subscribe.start_episode == 0 and 0 not in episodes:
        info = schemas.SubscribeEpisodeInfo()
        info.title = "第 0 集"
        episodes = {0: info, **episodes}

    return episodes


def match_episode_bucket(
    subscribe: Subscribe,
    episodes: Dict[int, schemas.SubscribeEpisodeInfo],
    filepath: str,
    *,
    is_tv: bool,
) -> List[schemas.SubscribeEpisodeInfo]:
    """根据文件路径解析季集并返回匹配的分集条目列表；支持 E00 与多集连播归入全部集桶，禁止跨季混入。"""
    if not is_tv:
        target = episodes.get(0)
        return [target] if target is not None else []
    meta_path_fn = getattr(_metainfo_module, "MetaInfoPath", None)
    file_meta = meta_path_fn(Path(filepath)) if callable(meta_path_fn) else _metainfo_module.MetaInfo(filepath)
    season_list = list(getattr(file_meta, "season_list", None) or [])
    season_number = file_meta.begin_season
    if subscribe.season is not None:
        if season_number is not None:
            if season_list:
                if subscribe.season not in season_list:
                    return []
            elif season_number != subscribe.season:
                return []
        else:
            # 文件未显式标注季号（begin_season is None）时禁止跨季混入，仅允许默认第一季（season == 1）匹配
            if subscribe.season != 1:
                return []
    raw_episodes = list(getattr(file_meta, "episode_list", None) or [])
    if not raw_episodes and file_meta.begin_episode is not None:
        raw_episodes = [file_meta.begin_episode]
    matched: List[schemas.SubscribeEpisodeInfo] = []
    seen: set[int] = set()
    for ep in raw_episodes:
        if ep is None or isinstance(ep, bool):
            continue
        try:
            ep_num = int(ep)
        except (TypeError, ValueError):
            continue
        if ep_num in seen:
            continue
        seen.add(ep_num)
        bucket = episodes.get(ep_num)
        if bucket is not None:
            matched.append(bucket)
    return matched


def append_subscribe_download_files(
    subscribe: Subscribe,
    episodes: Dict[int, schemas.SubscribeEpisodeInfo],
    *,
    is_tv: bool,
    download_history_oper_cls: Any = DownloadHistoryOper,
) -> None:
    """将下载历史中尚未删除的文件记录归并到对应集号，并严格校验类型与媒体身份防串台。"""
    downloadhis = download_history_oper_cls()
    download_his = downloadhis.get_by_mediaid(
        tmdbid=subscribe.tmdbid,
        doubanid=subscribe.doubanid,
        bangumiid=subscribe.bangumiid,
        anilistid=subscribe.anilistid,
        media_source=subscribe.media_source,
        media_id=subscribe.media_id,
    )
    used_subscribe_fallback = False
    if (
        not download_his
        and getattr(subscribe, "id", None)
        and not _extract_media_id_map(subscribe)
        and hasattr(downloadhis, "list_by_subscribe")
    ):
        fallback_records = downloadhis.list_by_subscribe(subscribe.id)
        if isinstance(fallback_records, (list, tuple)):
            download_his = list(fallback_records)
            used_subscribe_fallback = True
    download_his = filter_subscribe_download_histories(
        download_his,
        subscribe,
        allow_empty_stub=not used_subscribe_fallback,
    )
    for his in download_his or []:
        if not his.download_hash:
            continue
        files = downloadhis.get_files_by_hash(his.download_hash, state=1)
        for file in files or []:
            if not file.filepath:
                continue
            file_info = schemas.SubscribeDownloadFileInfo(
                torrent_title=his.torrent_name,
                site_name=his.torrent_site,
                downloader=file.downloader,
                hash=his.download_hash,
                file_path=file.fullpath,
            )
            target_episodes = match_episode_bucket(
                subscribe, episodes, file.filepath, is_tv=is_tv
            )
            for target_episode in target_episodes:
                downloads = target_episode.download or []
                target_episode.download = downloads
                downloads.append(file_info)


def resolve_subscribe_files_mediainfo(
    chain: Any,
    subscribe: Subscribe,
    meta: MetaBase,
) -> MediaInfo:
    """查询用于本地库与媒体服务器匹配的媒体信息；远端识别失败时返回订阅降级媒体对象。"""
    mediainfo: MediaInfo = chain.recognize_media(
        meta=meta,
        mtype=meta.type,
        **_subscribe_recognize_kwargs(subscribe),
        episode_group=subscribe.episode_group,
        cache=True,
    )
    if mediainfo:
        return mediainfo
    logger.warn(
        f"未识别到媒体信息，将使用订阅基础信息降级展示文件统计，标题：{subscribe.name}，"
        f"tmdbid：{subscribe.tmdbid}，doubanid：{subscribe.doubanid}"
    )
    return _build_fallback_subscribe_mediainfo(subscribe, meta)


def append_subscribe_library_files(
    chain: Any,
    subscribe: Subscribe,
    mediainfo: MediaInfo,
    episodes: Dict[int, schemas.SubscribeEpisodeInfo],
    *,
    is_tv: bool,
) -> None:
    """将本地或网盘媒体库扫描到的文件归并到对应集号。"""
    library_fileitems = chain.media_files(mediainfo)
    for fileitem in library_fileitems or []:
        if not fileitem.path:
            continue
        file_info = schemas.SubscribeLibraryFileInfo(
            storage=fileitem.storage,
            file_path=fileitem.path,
        )
        target_episodes = match_episode_bucket(
            subscribe, episodes, fileitem.path, is_tv=is_tv
        )
        for target_episode in target_episodes:
            library = target_episode.library or []
            target_episode.library = library
            library.append(file_info)


def _has_server_entry(
    library_list: List[schemas.SubscribeLibraryFileInfo],
    server_name: Optional[str],
    server_type: Optional[str],
) -> bool:
    """判断剧集媒体库列表中是否已存在同一媒体服务器的条目。"""
    for info in library_list or []:
        if info.server and server_name and info.server == server_name:
            return True
        if (
            info.server_type
            and server_type
            and info.server_type == server_type
            and info.server == server_name
            and (not info.file_path or str(info.file_path).startswith(("http://", "https://")))
        ):
            return True
    return False


def append_subscribe_media_servers(
    chain: Any,
    subscribe: Subscribe,
    mediainfo: MediaInfo,
    episodes: Dict[int, schemas.SubscribeEpisodeInfo],
    *,
    is_tv: bool,
    mediaserver_chain_cls: Any = MediaServerChain,
    mediaserver_helper_cls: Any = MediaServerHelper,
) -> None:
    """合并所有媒体服务器已存在条目（逐台查询，不只取第一个命中）。"""
    mediaserver_chain = mediaserver_chain_cls()
    server_names = list(mediaserver_helper_cls().get_services().keys())

    for server_name in server_names:
        exists_media = chain.media_exists(mediainfo=mediainfo, server=server_name)
        # 仅合并真实媒体服务器结果，跳过本地 FileManager 兜底（已由 media_files 覆盖）
        if not exists_media or not (exists_media.server or exists_media.server_type):
            continue

        resolved_server = exists_media.server or server_name
        server_storage = exists_media.server_type or resolved_server
        server_itemid = str(exists_media.itemid) if exists_media.itemid is not None else None
        series_detail_url = None
        if resolved_server and exists_media.itemid is not None:
            series_detail_url = mediaserver_chain.get_play_url(
                server=resolved_server,
                item_id=exists_media.itemid,
            )

        if is_tv:
            season_number = subscribe.season if subscribe.season is not None else 1
            exist_episodes = (exists_media.seasons or {}).get(season_number) or []
            episode_item_ids: Dict[int, str] = {}
            if resolved_server and exists_media.itemid is not None:
                episode_item_ids = mediaserver_chain.get_season_episode_ids(
                    server=resolved_server,
                    item_id=exists_media.itemid,
                    season=season_number,
                )
            for episode_number in exist_episodes:
                episode_info = episodes.get(episode_number)
                if not episode_info:
                    continue
                if _has_server_entry(episode_info.library, resolved_server, exists_media.server_type):
                    continue
                episode_itemid = episode_item_ids.get(episode_number) or server_itemid
                detail_url = series_detail_url
                if resolved_server and episode_item_ids.get(episode_number):
                    detail_url = (
                        mediaserver_chain.get_play_url(
                            server=resolved_server,
                            item_id=episode_itemid,
                        )
                        or series_detail_url
                    )
                library = episode_info.library or []
                episode_info.library = library
                library.append(
                    schemas.SubscribeLibraryFileInfo(
                        storage=server_storage,
                        file_path=detail_url,
                        server=resolved_server,
                        server_type=exists_media.server_type,
                        itemid=str(episode_itemid) if episode_itemid is not None else None,
                    )
                )
        else:
            episode_info = episodes.get(0)
            if episode_info and not _has_server_entry(
                episode_info.library, resolved_server, exists_media.server_type
            ):
                library = episode_info.library or []
                episode_info.library = library
                library.append(
                    schemas.SubscribeLibraryFileInfo(
                        storage=server_storage,
                        file_path=series_detail_url,
                        server=resolved_server,
                        server_type=exists_media.server_type,
                        itemid=server_itemid,
                    )
                )


def build_subscribe_files_info(
    chain: Any,
    subscribe: Subscribe,
    *,
    tmdb_chain_cls: Any = TmdbChain,
    download_history_oper_cls: Any = DownloadHistoryOper,
    mediaserver_chain_cls: Any = MediaServerChain,
    mediaserver_helper_cls: Any = MediaServerHelper,
    subscribe_model_cls: Any = Subscribe,
) -> Optional[schemas.SubscrbieInfo]:
    """
    查询订阅相关的下载与媒体库文件统计详情。

    详情页属于只读展示入口，优先复用媒体识别缓存；当远端元数据源暂时不可用导致
    分集查询或媒体识别失败时，退化为订阅记录自身的集数与身份信息，继续展示订阅概览、
    下载记录及可匹配的媒体库条目，避免整页误显示为空数据。
    """
    if not subscribe:
        return None

    subscribe_info = schemas.SubscrbieInfo()
    meta = _build_valid_subscribe_meta(subscribe)
    if meta is None:
        return subscribe_info

    is_tv = meta.type == MediaType.TV
    episodes = build_subscribe_episodes(
        subscribe, is_tv=is_tv, tmdb_chain_cls=tmdb_chain_cls
    )
    append_subscribe_download_files(
        subscribe,
        episodes,
        is_tv=is_tv,
        download_history_oper_cls=download_history_oper_cls,
    )

    mediainfo = resolve_subscribe_files_mediainfo(chain, subscribe, meta)
    append_subscribe_library_files(chain, subscribe, mediainfo, episodes, is_tv=is_tv)
    append_subscribe_media_servers(
        chain,
        subscribe,
        mediainfo,
        episodes,
        is_tv=is_tv,
        mediaserver_chain_cls=mediaserver_chain_cls,
        mediaserver_helper_cls=mediaserver_helper_cls,
    )

    subscribe_info.subscribe = subscribe_model_cls(**subscribe.to_dict())
    subscribe_info.episodes = episodes
    return subscribe_info

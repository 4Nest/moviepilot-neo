import re
from typing import Annotated, Any, List, Dict, Optional

from fastapi import APIRouter, Depends, HTTPException, Query, status
from sqlalchemy.ext.asyncio import AsyncSession

from app import schemas
from app.chain.download import DownloadChain
from app.chain.mediaserver import MediaServerChain, strip_url_credentials
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo
from app.core.security import verify_token
from app.db import get_async_db
from app.db.mediaserver_oper import MediaServerOper
from app.db.models import MediaServerItem
from app.db.systemconfig_oper import SystemConfigOper
from app.helper.mediaserver import MediaServerHelper
from app.schemas import MediaType, NotExistMediaInfo
from app.schemas.types import SystemConfigKey
from app.utils.media import build_media_key, resolve_media_identity

router = APIRouter()

_SINGLE_SEGMENT_ITEM_ID_RE = re.compile(r"^[A-Za-z0-9._-]+$")
_PLEX_METADATA_ITEM_ID_RE = re.compile(
    r"^/?library/metadata/[A-Za-z0-9_-]+(?:/[A-Za-z0-9_-]+)?$"
)
_MIN_LIST_COUNT = 1
_MAX_LIST_COUNT = 200


def _validate_play_item_id(itemid: Optional[str]) -> Optional[str]:
    """
    严格校验在线播放接口传入的 itemid，阻断路径穿越、查询参数注入及非法路径段。
    """
    if not itemid or not isinstance(itemid, str):
        return None
    if any(ch in itemid for ch in ("?", "#", "\\", "%", "\r", "\n", "\x00")) or "://" in itemid:
        return None
    cleaned = itemid.strip()
    if not cleaned or cleaned != itemid:
        return None
    segments = [seg for seg in cleaned.split("/") if seg]
    if not segments or any(seg in (".", "..") for seg in segments):
        return None
    if "/" not in cleaned:
        return cleaned if _SINGLE_SEGMENT_ITEM_ID_RE.fullmatch(cleaned) else None
    return cleaned if _PLEX_METADATA_ITEM_ID_RE.fullmatch(cleaned) else None


def _validate_list_count(count: Optional[int], default: int) -> int:
    """
    校验 /latest 与 /playing 列表查询数量边界，兼容 HTTP 查询参数与直接函数调用。
    """
    if count is None:
        return default
    if isinstance(count, bool) or not isinstance(count, int) or count < _MIN_LIST_COUNT or count > _MAX_LIST_COUNT:
        raise HTTPException(
            status_code=status.HTTP_422_UNPROCESSABLE_CONTENT,
            detail=f"count 必须在 {_MIN_LIST_COUNT} 到 {_MAX_LIST_COUNT} 之间",
        )
    return count


def _require_mediaserver_result(result: Optional[List[Any]]) -> List[Any]:
    """
    保留媒体服务器成功空列表，并把提供方失败转换为明确的网关错误。
    """
    if result is None:
        raise HTTPException(
            status_code=status.HTTP_502_BAD_GATEWAY,
            detail="媒体服务器请求失败",
        )
    return result


@router.get("/play/{itemid:path}", summary="在线播放")
def play_item(
    itemid: str,
    server: Optional[str] = None,
    _: schemas.TokenPayload = Depends(verify_token),
) -> schemas.Response:
    """
    获取媒体服务器播放页面地址；校验 itemid 防路径穿越，并支持按 server 精准定向查询。
    """
    safe_itemid = _validate_play_item_id(itemid)
    if not safe_itemid:
        return schemas.Response(success=False, message="参数错误")
    configs = MediaServerHelper().get_configs()
    if not configs:
        return schemas.Response(success=False, message="未配置媒体服务器")
    if server:
        if server not in configs:
            return schemas.Response(success=False, message="未找到指定的媒体服务器")
        target_servers = [server]
    else:
        target_servers = list(configs.keys())
    media_chain = MediaServerChain()
    for name in target_servers:
        item = media_chain.iteminfo(server=name, item_id=safe_itemid)
        if item:
            play_url = media_chain.get_play_url(server=name, item_id=safe_itemid)
            if play_url:
                return schemas.Response(
                    success=True,
                    data={
                        "url": strip_url_credentials(play_url),
                        "item_id": item.item_id or safe_itemid,
                        "server_id": item.server_id,
                        "server_type": item.server,
                    },
                )
    return schemas.Response(success=False, message="未找到播放地址")


@router.get(
    "/exists", summary="查询本地是否存在（数据库）", response_model=schemas.Response
)
async def exists_local(
    title: Optional[str] = None,
    year: Optional[str] = None,
    mtype: Optional[str] = None,
    tmdbid: Optional[int] = None,
    season: Optional[int] = None,
    media_source: Optional[str] = None,
    media_id: Optional[str] = None,
    db: AsyncSession = Depends(get_async_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    判断本地是否存在；支持透传非 TMDB 媒体身份并在原来源未命中时复用已知 TMDB 映射回查
    """
    meta = MetaInfo(title) if title else None
    if season is None and meta:
        season = meta.begin_season
    # 返回对象
    ret_info = {}
    # 本地数据库是否存在
    exist: MediaServerItem = await MediaServerOper(db).async_exists(
        title=meta.name if meta else None,
        year=year,
        mtype=mtype,
        tmdbid=tmdbid,
        season=season,
        media_source=media_source,
        media_id=media_id,
    )
    if exist:
        ret_info = {"id": exist.item_id}
        # 条目标识只在所属服务器内唯一，服务器必须与 ID 取自同一条缓存记录。
        if exist.server:
            ret_info["server"] = exist.server
    return schemas.Response(success=True if exist else False, data={"item": ret_info})


def _resolve_mapped_remote_exists(
    media_in: schemas.MediaInfo,
    mediainfo: MediaInfo,
) -> tuple[Optional[schemas.ExistMediaInfo], Optional[int]]:
    """
    原来源未命中远端媒体库时，复用本地已知的非 TMDB 到 TMDB 映射复查远端媒体库。

    仅传递目标 TMDB ID、目标类型与目标季号（保留第 0 季），不带入来源标题与年份。
    """
    if mediainfo.tmdb_id:
        return None, media_in.season
    source, media_id = resolve_media_identity(
        source=(
            media_in.source
            or media_in.mediaid_prefix
            or getattr(mediainfo, "source", None)
        ),
        media_id=media_in.media_id or getattr(mediainfo, "media_id", None),
        doubanid=mediainfo.douban_id,
        bangumiid=mediainfo.bangumi_id,
        anilistid=mediainfo.anilist_id,
    )
    if not source or str(source) == "themoviedb" or not media_id:
        return None, media_in.season
    raw_type = media_in.type or (mediainfo.type.value if mediainfo.type else None)
    oper = MediaServerOper()
    mapping = oper.resolve_tmdb_mapping(
        str(source),
        str(media_id),
        mtype=raw_type,
    )
    if not mapping or not mapping.get("tmdbid"):
        return None, media_in.season
    target_type_val = mapping.get("mtype") or raw_type
    if target_type_val in (MediaType.MOVIE.value, "movie"):
        target_type = MediaType.MOVIE
    elif target_type_val in (MediaType.TV.value, "tv"):
        target_type = MediaType.TV
    else:
        target_type = mediainfo.type
    target_season = (
        None
        if target_type == MediaType.MOVIE
        else (mapping.get("season") if mapping.get("season") is not None else media_in.season)
    )
    mapped_tmdbid = int(mapping["tmdbid"])
    # 先查本地缓存补齐映射后目标的 server/item_id/title/year，不带入来源标题与年份
    cached_item = oper.exists(
        tmdbid=mapped_tmdbid,
        mtype=target_type.value if target_type else target_type_val,
        season=target_season,
    )
    if not cached_item and target_season is not None:
        cached_item = oper.exists(
            tmdbid=mapped_tmdbid,
            mtype=target_type.value if target_type else target_type_val,
        )
    cached_server = cached_item.server if cached_item and cached_item.server else None
    cached_item_id = str(cached_item.item_id) if cached_item and cached_item.item_id else None
    cached_title = cached_item.title if cached_item and cached_item.title else None
    cached_year = (
        str(cached_item.year)
        if cached_item and cached_item.year is not None and str(cached_item.year).strip()
        else None
    )
    mapped_media = MediaInfo(
        tmdb_id=mapped_tmdbid,
        type=target_type,
        season=target_season,
        title=cached_title,
        year=cached_year,
    )
    media_chain = MediaServerChain()
    if cached_item_id or cached_server:
        result = media_chain.media_exists(
            mediainfo=mapped_media,
            itemid=cached_item_id,
            server=cached_server,
        )
        if result or not cached_server:
            return result, target_season
    return media_chain.media_exists(mediainfo=mapped_media), target_season


@router.post(
    "/exists_remote",
    summary="查询已存在的剧集信息（媒体服务器）",
    response_model=Dict[int, list],
)
def exists(
    media_in: schemas.MediaInfo, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    根据媒体信息查询媒体库已存在的剧集信息；非 TMDB 来源未命中时复用已知 TMDB 映射复查
    """
    # 转化为媒体信息对象
    mediainfo = MediaInfo()
    mediainfo.from_dict(media_in.model_dump())
    existsinfo: Optional[schemas.ExistMediaInfo] = MediaServerChain().media_exists(
        mediainfo=mediainfo
    )
    query_season = media_in.season
    if not existsinfo:
        existsinfo, mapped_season = _resolve_mapped_remote_exists(media_in, mediainfo)
        if mapped_season is not None:
            query_season = mapped_season
    if not existsinfo:
        return {}
    if query_season is not None:
        return {query_season: existsinfo.seasons.get(query_season) or []}
    return existsinfo.seasons


@router.post(
    "/notexists",
    summary="查询媒体库缺失信息（媒体服务器）",
    response_model=List[schemas.NotExistMediaInfo],
)
def not_exists(
    media_in: schemas.MediaInfo, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    根据媒体信息查询缺失电影/剧集
    """
    # 媒体信息
    meta = MetaInfo(title=media_in.title)
    try:
        mtype = MediaType(media_in.type) if media_in.type else None
    except ValueError as err:
        raise HTTPException(
            status_code=status.HTTP_400_BAD_REQUEST,
            detail=f"无效的媒体类型: {media_in.type}",
        ) from err
    if mtype:
        meta.type = mtype
    if media_in.season is not None:
        meta.begin_season = media_in.season
        meta.type = MediaType.TV
    if media_in.year:
        meta.year = media_in.year
    # 转化为媒体信息对象
    mediainfo = MediaInfo()
    mediainfo.from_dict(media_in.model_dump())
    try:
        exist_flag, no_exists = DownloadChain().get_no_exists_info(
            meta=meta,
            mediainfo=mediainfo,
            raise_on_query_failure=True,
        )
    except schemas.MediaServerQueryError as err:
        raise HTTPException(
            status_code=status.HTTP_502_BAD_GATEWAY,
            detail="媒体服务器请求失败",
        ) from err
    media_source, media_id = resolve_media_identity(media=mediainfo)
    mediakey = build_media_key(media_source, media_id)
    if mediainfo.type == MediaType.MOVIE:
        # 电影已存在时返回空列表，不存在时返回空对像列表
        return [] if exist_flag else [NotExistMediaInfo()]
    elif no_exists and no_exists.get(mediakey):
        # 电视剧返回缺失的剧集
        return list(no_exists.get(mediakey).values())
    return []


@router.get(
    "/latest", summary="最新入库条目", response_model=List[schemas.MediaServerPlayItem]
)
def latest(
    server: str,
    count: Annotated[Optional[int], Query(ge=_MIN_LIST_COUNT, le=_MAX_LIST_COUNT)] = 20,
    userinfo: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    获取媒体服务器最新入库条目
    """
    validated_count = _validate_list_count(count, default=20)
    return _require_mediaserver_result(
        MediaServerChain().latest(
            server=server,
            count=validated_count,
            username=userinfo.username,
        )
    )


@router.get(
    "/playing", summary="正在播放条目", response_model=List[schemas.MediaServerPlayItem]
)
def playing(
    server: str,
    count: Annotated[Optional[int], Query(ge=_MIN_LIST_COUNT, le=_MAX_LIST_COUNT)] = 12,
    userinfo: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    获取媒体服务器正在播放条目
    """
    validated_count = _validate_list_count(count, default=12)
    return _require_mediaserver_result(
        MediaServerChain().playing(
            server=server,
            count=validated_count,
            username=userinfo.username,
        )
    )


@router.get(
    "/library", summary="媒体库列表", response_model=List[schemas.MediaServerLibrary]
)
def library(
    server: str,
    hidden: Optional[bool] = False,
    userinfo: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    获取媒体服务器媒体库列表
    """
    return _require_mediaserver_result(
        MediaServerChain().librarys(
            server=server,
            username=userinfo.username,
            hidden=hidden,
        )
    )


@router.get("/clients", summary="查询可用媒体服务器", response_model=List[dict])
async def clients(_: schemas.TokenPayload = Depends(verify_token)) -> Any:
    """
    查询可用媒体服务器
    """
    mediaservers: List[dict] = SystemConfigOper().get(SystemConfigKey.MediaServers)
    if mediaservers:
        return [
            {"name": d.get("name"), "type": d.get("type")}
            for d in mediaservers
            if d.get("enabled")
        ]
    return []

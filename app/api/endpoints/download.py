import base64
from copy import deepcopy
import re
from typing import Any, List, Annotated, Literal, Optional, Tuple
from urllib.parse import parse_qs, unquote, urlsplit

from fastapi import APIRouter, Depends, Body, HTTPException
from torrentool.api import Torrent

from app import schemas
from app.chain.download import DownloadChain
from app.chain.media import MediaChain
from app.core.config import settings
from app.core.context import MediaInfo, Context, TorrentInfo
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfo
from app.core.security import verify_token
from app.db.models.user import User
from app.db.systemconfig_oper import SystemConfigOper
from app.db.user_oper import get_current_admin
from app.helper.directory import DirectoryHelper
from app.log import logger
from app.schemas.types import MediaType, SystemConfigKey
from app.utils.media import normalize_media_source, resolve_media_identity

router = APIRouter()
MediaSource = Literal["themoviedb", "douban", "bangumi", "anilist"]
_IMDB_ID_PATTERN = re.compile(r"^tt\d+$", re.IGNORECASE)
_TORRENT_HASH_PATTERN = re.compile(r"^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$")


def _validate_torrent_hash(hash_string: str) -> str:
    """校验单个下载任务 InfoHash，拒绝 all、| 拼接及任意非十六进制输入。"""
    normalized = (hash_string or "").strip()
    if (
        not normalized
        or normalized.lower() == "all"
        or "|" in normalized
        or not _TORRENT_HASH_PATTERN.fullmatch(normalized)
    ):
        raise HTTPException(status_code=400, detail="无效的任务 Hash")
    return normalized


def _prepare_manual_torrent(
    torrent_in: schemas.TorrentInfo,
) -> Tuple[Optional[bytes], Optional[str]]:
    """
    解码手动上传的种子并补全识别标题与文件大小。

    :param torrent_in: 请求中的种子信息，处理成功后原地补全
    :return: 种子文件内容与错误消息，无需解码时文件内容为 None
    """
    torrent_bytes = None
    if torrent_in.torrent_content:
        encoded_content = torrent_in.torrent_content
        if encoded_content.startswith("data:") and ";base64," in encoded_content:
            encoded_content = encoded_content.split(";base64,", 1)[1]
        try:
            torrent_bytes = base64.b64decode(encoded_content, validate=True)
            parsed_torrent = Torrent.from_string(torrent_bytes)
        except Exception as err:
            logger.warning(f"手动种子内容解析失败：{str(err)}")
            return None, "种子数据有误，请确认链接是否正确"
        if not (torrent_in.title and torrent_in.title.strip()):
            torrent_in.title = parsed_torrent.name
        if not torrent_in.size and parsed_torrent.total_size:
            torrent_in.size = float(parsed_torrent.total_size)

    if torrent_bytes is None and torrent_in.enclosure:
        enclosure = torrent_in.enclosure.strip()
        torrent_in.enclosure = enclosure
        has_title = bool(torrent_in.title and torrent_in.title.strip())
        if enclosure.startswith("magnet:") and not has_title:
            query = parse_qs(urlsplit(enclosure).query)
            display_name = next(
                (name.strip() for name in query.get("dn", []) if name.strip()),
                "",
            )
            if display_name:
                torrent_in.title = display_name
            else:
                infohash = next(
                    (
                        value.removeprefix("urn:btih:")
                        for value in query.get("xt", [])
                        if value.startswith("urn:btih:")
                        and value.removeprefix("urn:btih:")
                    ),
                    "",
                )
                torrent_in.title = infohash or enclosure
        elif enclosure.startswith(("http://", "https://")) and not has_title:
            filename = unquote(urlsplit(enclosure).path.rsplit("/", 1)[-1])
            title = filename.removesuffix(".torrent") if filename.endswith(".torrent") else ""
            torrent_in.title = title or enclosure

    if (
        torrent_bytes is None
        and not (torrent_in.enclosure and torrent_in.enclosure.strip())
        and not (torrent_in.title and torrent_in.title.strip())
    ):
        return None, "下载内容为空"
    return torrent_bytes, None


def _build_unrecognized_mediainfo(metainfo: MetaInfo, torrent: schemas.TorrentInfo) -> MediaInfo:
    """
    基于种子标题解析结果构造未识别资源的最小媒体信息。

    仅使用标题解析得到的名称、年份和可用的电影/电视剧类型，不携带任何数据源身份。

    :param metainfo: 种子标题解析出的元数据
    :param torrent: 请求中的种子信息
    :return: 可用于下载上下文的最小媒体信息
    """
    mediainfo = MediaInfo()
    mediainfo.title = metainfo.name or torrent.title
    mediainfo.year = metainfo.year
    mediainfo.type = (
        metainfo.type
        if metainfo.type in (MediaType.MOVIE, MediaType.TV)
        else MediaType.UNKNOWN
    )
    return mediainfo


def _is_tmdb_recognize_source() -> bool:
    """判断当前系统全局识别源配置是否为 TMDB。"""
    return normalize_media_source(settings.RECOGNIZE_SOURCE) == "themoviedb"


def _normalize_imdb_id(imdbid: Optional[str]) -> Optional[str]:
    """规范化 IMDb ID，非法或空值返回 None。"""
    text = str(imdbid or "").strip().lower()
    return text if _IMDB_ID_PATTERN.fullmatch(text) else None


def _coerce_tmdb_media_type(raw_type: Any) -> Optional[MediaType]:
    """将 TMDB 映射结果中的媒体类型字段统一转换为 MediaType。"""
    if isinstance(raw_type, MediaType):
        return raw_type if raw_type in (MediaType.MOVIE, MediaType.TV) else None
    text = str(raw_type or "").strip().casefold()
    if text in ("movie", "电影"):
        return MediaType.MOVIE
    if text in ("tv", "电视剧"):
        return MediaType.TV
    return None


def _project_add_media_to_tmdb(
    media_chain: Any,
    metainfo: MetaBase,
    *,
    media_source: Optional[str],
    media_id: Optional[str],
    imdbid: Optional[str],
) -> Tuple[MetaBase, Optional[MediaInfo]]:
    """
    在全局识别源为 TMDB 时，尝试将 IMDb 或非 TMDB 源身份投影为 TMDB 主身份并识别。

    投影或识别失败时保持原元数据不被污染，交由调用方回退至原有识别路径。
    """
    resolve_fn = getattr(media_chain, "resolve_tmdb_identity", None)
    if not callable(resolve_fn):
        return metainfo, None

    hint_mtype = (
        metainfo.type
        if getattr(metainfo, "type", None) in (MediaType.MOVIE, MediaType.TV)
        else None
    )
    tmdbinfo = resolve_fn(
        media_source=media_source,
        media_id=media_id,
        imdbid=imdbid,
        mtype=hint_mtype,
    )
    if not isinstance(tmdbinfo, dict):
        return metainfo, None

    raw_tmdb_id = tmdbinfo.get("id")
    if isinstance(raw_tmdb_id, bool) or not raw_tmdb_id:
        return metainfo, None
    try:
        projected_tmdbid = int(raw_tmdb_id)
    except (TypeError, ValueError):
        return metainfo, None
    if projected_tmdbid <= 0:
        return metainfo, None

    projected_mtype = _coerce_tmdb_media_type(tmdbinfo.get("media_type")) or hint_mtype
    candidate_meta = deepcopy(metainfo)
    projected_season = tmdbinfo.get("season")
    if (
        projected_mtype == MediaType.TV
        and getattr(candidate_meta, "begin_season", None) is None
        and isinstance(projected_season, int)
        and not isinstance(projected_season, bool)
        and projected_season >= 0
    ):
        candidate_meta.begin_season = projected_season

    converted = media_chain.recognize_media(
        meta=candidate_meta,
        mtype=projected_mtype,
        source="themoviedb",
        mediaid=str(projected_tmdbid),
        tmdbid=projected_tmdbid,
    )
    if not converted:
        return metainfo, None

    # 保留原始外部标识，便于下载与整理记录追溯来源。
    if imdbid and not getattr(converted, "imdb_id", None):
        converted.imdb_id = imdbid
    if media_source == "douban" and media_id and not getattr(converted, "douban_id", None):
        converted.douban_id = str(media_id)
    elif media_source == "bangumi" and media_id and str(media_id).isdigit() and not getattr(converted, "bangumi_id", None):
        converted.bangumi_id = int(media_id)
    elif media_source == "anilist" and media_id and str(media_id).isdigit() and not getattr(converted, "anilist_id", None):
        converted.anilist_id = int(media_id)
    return candidate_meta, converted


@router.get("/", summary="正在下载", response_model=List[schemas.DownloaderTorrent])
def current(
    name: Optional[str] = None, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    查询正在下载的任务
    """
    return DownloadChain().downloading(name)


@router.post("/", summary="添加下载（含媒体信息）", response_model=schemas.Response)
def download(
    media_in: schemas.MediaInfo,
    torrent_in: schemas.TorrentInfo,
    downloader: Annotated[str | None, Body()] = None,
    save_path: Annotated[str | None, Body()] = None,
    current_user: User = Depends(get_current_admin),
) -> Any:
    """
    添加下载任务（含媒体信息）
    """
    # 元数据
    metainfo = MetaInfo(title=torrent_in.title, subtitle=torrent_in.description)
    # 媒体信息
    mediainfo = MediaInfo()
    mediainfo.from_dict(media_in.model_dump())
    # 种子信息
    torrentinfo = TorrentInfo()
    torrentinfo.from_dict(torrent_in.model_dump())
    # 上下文
    context = Context(
        meta_info=metainfo, media_info=mediainfo, torrent_info=torrentinfo
    )
    did = DownloadChain().download_single(
        context=context,
        username=current_user.name,
        downloader=downloader,
        save_path=save_path,
        source="Manual",
    )
    if not did:
        return schemas.Response(success=False, message="任务添加失败")
    return schemas.Response(success=True, data={"download_id": did})


@router.post(
    "/add", summary="添加下载（不含媒体信息）", response_model=schemas.Response
)
def add(
    torrent_in: schemas.TorrentInfo,
    tmdbid: Annotated[int | None, Body()] = None,
    doubanid: Annotated[str | None, Body()] = None,
    bangumiid: Annotated[int | None, Body()] = None,
    anilistid: Annotated[int | None, Body()] = None,
    media_source: Annotated[MediaSource | None, Body()] = None,
    media_id: Annotated[str | None, Body()] = None,
    downloader: Annotated[str | None, Body()] = None,
    # 保存路径, 支持<storage>:<path>, 如rclone:/MP, smb:/server/share/Movies等
    save_path: Annotated[str | None, Body()] = None,
    allow_unrecognized: Annotated[bool, Body()] = False,
    current_user: User = Depends(get_current_admin),
) -> Any:
    """
    添加下载任务（不含媒体信息）。

    媒体识别失败且 allow_unrecognized 为 False 时，返回 success=false 并附带
    data.requires_confirmation=true，调用方确认后携带 allow_unrecognized=true 重试同一请求；
    此时基于种子标题解析结果（名称、年份、电影/电视剧类型）构造最小媒体信息继续下载。
    其他业务失败不携带确认标记。
    """
    torrent_bytes, err_msg = _prepare_manual_torrent(torrent_in)
    if err_msg:
        return schemas.Response(success=False, message=err_msg)
    # 元数据
    metainfo = MetaInfo(title=torrent_in.title, subtitle=torrent_in.description)
    media_chain = MediaChain()
    normalized_imdbid = _normalize_imdb_id(torrent_in.imdbid)
    resolved_source, resolved_id = resolve_media_identity(
        source=media_source,
        media_id=media_id,
        tmdbid=tmdbid,
        doubanid=doubanid,
        bangumiid=bangumiid,
        anilistid=anilistid,
    )
    mediainfo = None
    # 媒体信息：全局识别源为 TMDB 且缺少 tmdbid 时，优先经 IMDb/跨源映射投影为 TMDB 主身份
    if tmdbid or doubanid or bangumiid or anilistid or media_id:
        if (
            _is_tmdb_recognize_source()
            and not tmdbid
            and resolved_source != "themoviedb"
            and (normalized_imdbid or (resolved_source and resolved_id))
        ):
            metainfo, mediainfo = _project_add_media_to_tmdb(
                media_chain,
                metainfo,
                media_source=resolved_source,
                media_id=resolved_id,
                imdbid=normalized_imdbid,
            )
        if not mediainfo:
            mediainfo = media_chain.recognize_media(
                meta=metainfo,
                source=media_source,
                mediaid=media_id,
                tmdbid=tmdbid,
                doubanid=doubanid,
                bangumiid=bangumiid,
                anilistid=anilistid,
            )
    else:
        requested_source = normalize_media_source(media_source)
        if (
            normalized_imdbid
            and _is_tmdb_recognize_source()
            and (not requested_source or requested_source == "themoviedb")
        ):
            metainfo, mediainfo = _project_add_media_to_tmdb(
                media_chain,
                metainfo,
                media_source=None,
                media_id=None,
                imdbid=normalized_imdbid,
            )
        if not mediainfo:
            mediainfo = media_chain.recognize_by_meta(
                metainfo,
                source=media_source,
                obtain_images=False,
            )
    if not mediainfo:
        if not allow_unrecognized:
            return schemas.Response(
                success=False,
                message="无法识别媒体信息",
                data={"requires_confirmation": True},
            )
        mediainfo = _build_unrecognized_mediainfo(metainfo, torrent_in)
    # 种子信息
    torrentinfo = TorrentInfo()
    torrentinfo.from_dict(torrent_in.model_dump())
    # 上下文
    context = Context(
        meta_info=metainfo, media_info=mediainfo, torrent_info=torrentinfo
    )

    did = DownloadChain().download_single(
        context=context,
        username=current_user.name,
        downloader=downloader,
        save_path=save_path,
        source="Manual",
        torrent_content=torrent_bytes,
    )
    if not did:
        return schemas.Response(success=False, message="任务添加失败")
    return schemas.Response(success=True, data={"download_id": did})


@router.get("/start/{hashString}", summary="开始任务", response_model=schemas.Response)
def start(
    hashString: str,
    name: Optional[str] = None,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    开始下载任务
    """
    validated_hash = _validate_torrent_hash(hashString)
    ret = DownloadChain().set_downloading(validated_hash, "start", name=name)
    return schemas.Response(success=bool(ret))


@router.get("/stop/{hashString}", summary="暂停任务", response_model=schemas.Response)
def stop(
    hashString: str,
    name: Optional[str] = None,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    暂停下载任务
    """
    validated_hash = _validate_torrent_hash(hashString)
    ret = DownloadChain().set_downloading(validated_hash, "stop", name=name)
    return schemas.Response(success=bool(ret))


@router.get("/clients", summary="查询可用下载器", response_model=List[dict])
async def clients(_: schemas.TokenPayload = Depends(verify_token)) -> Any:
    """
    查询可用下载器
    """
    downloaders: List[dict] = SystemConfigOper().get(SystemConfigKey.Downloaders)
    if downloaders:
        return [
            {"name": d.get("name"), "type": d.get("type")}
            for d in downloaders
            if d.get("enabled")
        ]
    return []


@router.get(
    "/paths", summary="查询可用下载路径", response_model=List[schemas.DownloadDirectory]
)
def paths(_: schemas.TokenPayload = Depends(verify_token)) -> Any:
    """
    查询可直接用于下载接口 save_path 参数的下载路径
    """
    return [
        schemas.DownloadDirectory(
            name=dir_info.name,
            storage=dir_info.storage or "local",
            download_path=dir_info.download_path,
            save_path=schemas.FileURI(
                storage=dir_info.storage or "local",
                path=dir_info.download_path,
            ).uri,
            priority=dir_info.priority,
            media_type=dir_info.media_type,
            media_category=dir_info.media_category,
        )
        for dir_info in DirectoryHelper().get_download_dirs()
        if dir_info.download_path
    ]


@router.delete("/{hashString}", summary="删除下载任务", response_model=schemas.Response)
def delete(
    hashString: str,
    name: Optional[str] = None,
    _: User = Depends(get_current_admin),
) -> Any:
    """
    删除下载任务
    """
    validated_hash = _validate_torrent_hash(hashString)
    ret = DownloadChain().remove_downloading(validated_hash, name=name)
    return schemas.Response(success=bool(ret))

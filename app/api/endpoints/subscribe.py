"""订阅相关 HTTP API 入口层（仅负责鉴权、参数校验、调用 Chain/Oper 与响应序列化）。"""

import re
from typing import Annotated, Any, List, Optional

from fastapi import APIRouter, BackgroundTasks, Depends, Header, HTTPException, Request
from fastapi.concurrency import run_in_threadpool
from pydantic import ValidationError
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app import schemas
from app.chain._subscribe_state import normalize_subscribe_media_type
from app.chain.subscribe import SubscribeChain
from app.core.config import settings
from app.core.event import eventmanager
from app.core.security import verify_apitoken
from app.db import get_async_db, get_db
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.models.user import User
from app.db.subscribe_oper import SubscribeOper
from app.db.systemconfig_oper import SystemConfigOper
from app.db.user_oper import (
    get_current_active_user_async,
    get_current_admin,
    get_current_admin_async,
)
from app.helper.server import MoviePilotServerHelper
from app.log import logger
from app.scheduler import Scheduler
from app.schemas.types import MediaType, SystemConfigKey
from app.utils.media import parse_media_key

router = APIRouter()


def start_subscribe_add(
    title: str,
    year: str,
    mtype: MediaType,
    tmdbid: int,
    season: int,
    username: str,
):
    """启动后台订阅新增任务。"""
    SubscribeChain().add(
        title=title,
        year=year,
        mtype=mtype,
        tmdbid=tmdbid,
        season=season,
        username=username,
    )


def build_subscribe_event_payload(subscribe: Subscribe) -> dict:
    """从 ORM 已加载字段构造订阅事件快照，避免异步接口里属性懒加载触发隐式 IO。"""
    return SubscribeChain.build_subscribe_event_payload(subscribe)


async def list_subscribes_by_media_key(
    db: AsyncSession,
    media_key: str,
    season: Optional[int] = None,
    mtype: Optional[str] = None,
    episode_group: Optional[str] = None,
) -> List[Subscribe]:
    """按统一媒体键、类型、季号与可选剧集组查询候选订阅。"""
    return await SubscribeChain.async_list_subscribes_by_media_key(
        db, media_key, season=season, mtype=mtype, episode_group=episode_group
    )


async def _find_subscribes_by_title_fallback(
    db: AsyncSession,
    title: str,
    season: Optional[int] = None,
    mtype: Optional[str] = None,
    episode_group: Optional[str] = None,
) -> List[Subscribe]:
    """按标题、类型、季号及可选剧集组回退查询候选订阅。"""
    return await SubscribeChain.async_find_subscribes_by_title_fallback(
        db, title=title, season=season, mtype=mtype, episode_group=episode_group
    )


def _is_canonical_admin(current_user: User | None) -> bool:
    """判断当前用户是否为系统唯一的规范超级管理员（与 get_current_admin 口径一致）。"""
    if not current_user:
        return False
    is_active = getattr(current_user, "is_active", True)
    return bool(
        is_active
        and getattr(current_user, "is_superuser", False)
        and getattr(current_user, "name", None) == settings.SUPERUSER
    )


def can_access_subscribe(
    subscribe: Subscribe | SubscribeHistory | None,
    current_user: User,
) -> bool:
    """判断当前登录用户是否有权查看或管理指定订阅记录。"""
    if not subscribe or not current_user or not getattr(current_user, "is_active", True):
        return False
    if _is_canonical_admin(current_user):
        return True
    return bool(subscribe.username) and subscribe.username == current_user.name


async def get_accessible_subscribe(
    db: AsyncSession,
    subscribe_id: int,
    current_user: User,
) -> Subscribe | None:
    """按订阅 ID 获取当前用户有权访问的订阅对象。"""
    if not subscribe_id:
        return None
    subscribe = await SubscribeOper(db).async_get(subscribe_id)
    if not can_access_subscribe(subscribe, current_user):
        return None
    return subscribe


def select_accessible_subscribe(
    subscribes: List[Subscribe],
    current_user: User,
) -> Subscribe | None:
    """从候选订阅列表中选择当前用户可见的第一条订阅。"""
    for subscribe in subscribes or []:
        if can_access_subscribe(subscribe, current_user):
            return subscribe
    return None


def _serialize_subscribe_items(
    items: List[Subscribe | SubscribeHistory],
    *,
    scene: str,
    reset_tv_history_episodes: bool = False,
) -> List[schemas.Subscribe]:
    """逐条校验并序列化订阅/订阅历史列表，避免单条异常历史记录导致整页 500。"""
    result: List[schemas.Subscribe] = []
    for item in items or []:
        try:
            validated = schemas.Subscribe.model_validate(item, from_attributes=True)
        except (ValidationError, ValueError, re.error) as err:
            logger.warning(
                f"{scene} 记录 {getattr(item, 'id', '?')} 序列化校验失败，已跳过：{err}"
            )
            continue
        if reset_tv_history_episodes and validated.type == MediaType.TV.value:
            validated.total_episode = 0
            validated.lack_episode = 0
        result.append(validated)
    return result


def _serialize_subscribe_share_items(
    items: Any,
    *,
    scene: str,
) -> List[dict]:
    """逐条校验并序列化订阅分享列表，避免单条非法正则或脏分享打挂整页 500。"""
    result: List[dict] = []
    for item in items or []:
        try:
            validated = schemas.SubscribeShare.model_validate(item, from_attributes=True)
        except (ValidationError, ValueError, re.error) as err:
            item_id = item.get("id", "?") if isinstance(item, dict) else getattr(item, "id", "?")
            logger.warning(f"{scene} 记录 {item_id} 序列化校验失败，已跳过：{err}")
            continue
        result.append(validated.model_dump())
    return result


async def _clear_subscribe_progress(subid: int, db: AsyncSession) -> schemas.Response:
    """清空订阅运行事实并封装标准响应。"""
    success, message = await SubscribeChain().async_clear_subscribe_progress(
        subid, db, event_mgr=eventmanager
    )
    return schemas.Response(success=success, message=message)


@router.get("/", summary="查询所有订阅", response_model=List[schemas.Subscribe])
async def read_subscribes(
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """查询所有订阅（管理员返回全部用户订阅，普通用户仅返回个人订阅）。"""
    oper = SubscribeOper(db)
    if _is_canonical_admin(current_user):
        subscribes = await oper.async_list()
    else:
        subscribes = await oper.async_list_by_username(current_user.name)
    return _serialize_subscribe_items(subscribes, scene="订阅列表")


@router.get(
    "/list", summary="查询所有订阅（API_TOKEN）", response_model=List[schemas.Subscribe]
)
async def list_subscribes(_: Annotated[str, Depends(verify_apitoken)]) -> Any:
    """查询所有订阅 API_TOKEN 认证（?token=xxx）。"""
    subscribes = await SubscribeOper().async_list()
    return _serialize_subscribe_items(subscribes, scene="订阅列表")


async def _create_subscribe_with_meta(
    subscribe_in: schemas.Subscribe,
    current_user: User,
) -> tuple[schemas.Response, dict]:
    """执行公共新增订阅编排并返回标准响应及结果元信息。"""
    is_admin = _is_canonical_admin(current_user)
    try:
        mtype, title, year, subscribe_dict = SubscribeChain.prepare_create_payload(
            subscribe_in,
            is_superuser=is_admin,
            username=current_user.name,
        )
    except ValueError as err:
        return schemas.Response(success=False, message=str(err)), {}

    result_meta: dict = {}
    sid, message = await SubscribeChain().async_add(
        mtype=mtype,
        title=title,
        year=year,
        exist_ok=True,
        owner_scope=not is_admin,
        _result_meta=result_meta,
        **subscribe_dict,
    )
    if result_meta.get("pending_approval"):
        return (
            schemas.Response(
                success=True,
                message=message,
                data={
                    "id": None,
                    "pending_approval": True,
                    "request_id": result_meta.get("request_id"),
                },
            ),
            result_meta,
        )
    return (
        schemas.Response(success=bool(sid), message=message, data={"id": sid}),
        result_meta,
    )


@router.post("/", summary="新增订阅", response_model=schemas.Response)
async def create_subscribe(
    *,
    subscribe_in: schemas.Subscribe,
    current_user: User = Depends(get_current_active_user_async),
) -> schemas.Response:
    """新增订阅。"""
    response, _ = await _create_subscribe_with_meta(subscribe_in, current_user)
    return response


@router.put("/", summary="更新订阅", response_model=schemas.Response)
async def update_subscribe(
    *,
    subscribe_in: schemas.Subscribe,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """更新订阅信息。"""
    _ = current_user
    success, message = await SubscribeChain().async_update_subscribe(
        subscribe_in, db, event_mgr=eventmanager
    )
    return schemas.Response(success=success, message=message)


@router.put("/status/{subid}", summary="更新订阅状态", response_model=schemas.Response)
async def update_subscribe_status(
    subid: int,
    state: str,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """更新订阅状态。"""
    success, message = await SubscribeChain().async_update_subscribe_status(
        subid,
        state,
        db,
        accessible_loader=lambda: get_accessible_subscribe(db, subid, current_user),
        event_mgr=eventmanager,
    )
    return schemas.Response(success=success, message=message)


@router.get("/media/{mediaid}", summary="查询订阅", response_model=schemas.Subscribe)
async def subscribe_mediaid(
    mediaid: str,
    season: Optional[int] = None,
    title: Optional[str] = None,
    type: Optional[str] = None,
    mtype: Optional[str] = None,
    episode_group: Optional[str] = None,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """根据 TMDB、豆瓣、Bangumi、AniList 或插件媒体键查询订阅，支持按媒体类型、季号与剧集组隔离。"""
    resolved_type = type or mtype
    subscribes = await list_subscribes_by_media_key(
        db, mediaid, season, mtype=resolved_type, episode_group=episode_group
    )
    result = select_accessible_subscribe(subscribes, current_user)
    source, _ = parse_media_key(mediaid)
    if not result and title and source != "themoviedb":
        subscribes = await _find_subscribes_by_title_fallback(
            db, title=title, season=season, mtype=resolved_type, episode_group=episode_group
        )
        result = select_accessible_subscribe(subscribes, current_user)
    return result if result else Subscribe()


@router.get("/refresh", summary="刷新订阅", response_model=schemas.Response)
def refresh_subscribes(
    current_user: User = Depends(get_current_admin),
) -> Any:
    """刷新所有订阅。"""
    _ = current_user
    Scheduler().start("subscribe_refresh")
    return schemas.Response(success=True)


@router.post("/{subid}/clear-progress", summary="清空订阅进度", response_model=schemas.Response)
async def clear_subscribe_progress(
    subid: int,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """清空下载事实、版本进度和完成状态。"""
    _ = current_user
    return await _clear_subscribe_progress(subid, db)


@router.post("/{subid}/recompute-progress", summary="重新计算订阅进度", response_model=schemas.Response)
async def recompute_subscribe_progress(
    subid: int,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """根据媒体库与下载事实重新计算进度，不清空任何事实。"""
    _ = current_user
    subscribe = await SubscribeOper(db).async_get(subid)
    if not subscribe:
        return schemas.Response(success=False, message="订阅不存在")
    summary = await run_in_threadpool(
        SubscribeChain().refresh_subscribe_progress,
        subscribe,
        scene="manual_recompute",
    )
    return schemas.Response(
        success=summary.get("reason")
        in (
            "updated",
            "unchanged",
            "no_enabled_versions",
            "unsupported_subscribe_type",
        ),
        data=summary,
    )


@router.post("/{subid}/force-search", summary="强制搜索一次", response_model=schemas.Response)
async def force_search_subscribe(
    subid: int,
    background_tasks: BackgroundTasks,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> schemas.Response:
    """本次忽略媒体库已有判断执行搜索，不修改订阅持久设置。"""
    _ = current_user
    subscribe = await SubscribeOper(db).async_get(subid)
    if not subscribe:
        return schemas.Response(success=False, message="订阅不存在")
    if getattr(subscribe, "state", None) == "S":
        return schemas.Response(success=False, message="无效的订阅状态")
    background_tasks.add_task(
        Scheduler().start,
        job_id="subscribe_search",
        **{"sid": subid, "state": None, "manual": True, "force_search": True},
    )
    return schemas.Response(success=True)


@router.get("/check", summary="刷新订阅 TMDB 信息", response_model=schemas.Response)
def check_subscribes(
    current_user: User = Depends(get_current_admin),
) -> Any:
    """刷新订阅 TMDB 信息。"""
    _ = current_user
    Scheduler().start("subscribe_tmdb")
    return schemas.Response(success=True)


@router.get("/search", summary="搜索所有订阅", response_model=schemas.Response)
async def search_subscribes(
    background_tasks: BackgroundTasks,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """搜索所有订阅。"""
    _ = (db, current_user)
    background_tasks.add_task(
        Scheduler().start,
        job_id="subscribe_search",
        **{"sid": None, "state": "R", "manual": True},
    )
    return schemas.Response(success=True)


@router.get(
    "/search/{subscribe_id}", summary="搜索订阅", response_model=schemas.Response
)
async def search_subscribe(
    subscribe_id: int,
    background_tasks: BackgroundTasks,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """根据订阅编号搜索订阅。"""
    _ = current_user
    subscribe = await SubscribeOper(db).async_get(subscribe_id)
    if not subscribe:
        return schemas.Response(success=False, message="订阅不存在")
    if getattr(subscribe, "state", None) == "S":
        return schemas.Response(success=False, message="无效的订阅状态")
    background_tasks.add_task(
        Scheduler().start,
        job_id="subscribe_search",
        **{"sid": subscribe_id, "state": None, "manual": True},
    )
    return schemas.Response(success=True)


@router.delete("/media/{mediaid}", summary="删除订阅", response_model=schemas.Response)
async def delete_subscribe_by_mediaid(
    mediaid: str,
    season: Optional[int] = None,
    title: Optional[str] = None,
    type: Optional[str] = None,
    mtype: Optional[str] = None,
    episode_group: Optional[str] = None,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """根据任意媒体数据源 ID 删除订阅，支持按媒体类型、季号与剧集组隔离，非 TMDB 来源支持标题+季号对称回退查找。"""
    resolved_type = type or mtype
    candidates = await list_subscribes_by_media_key(
        db, mediaid, season, mtype=resolved_type, episode_group=episode_group
    )
    delete_subscribes = [
        subscribe
        for subscribe in candidates
        if can_access_subscribe(subscribe, current_user)
    ]
    source, _ = parse_media_key(mediaid)
    if not delete_subscribes and title and source != "themoviedb":
        fallback_candidates = await _find_subscribes_by_title_fallback(
            db, title=title, season=season, mtype=resolved_type, episode_group=episode_group
        )
        delete_subscribes = [
            subscribe
            for subscribe in fallback_candidates
            if can_access_subscribe(subscribe, current_user)
        ]
    await SubscribeChain().async_delete_subscribes(
        delete_subscribes,
        db,
        payload_builder=build_subscribe_event_payload,
        event_mgr=eventmanager,
        report_done=False,
    )
    return schemas.Response(success=True)


@router.post(
    "/seerr", summary="OverSeerr/JellySeerr通知订阅", response_model=schemas.Response
)
async def seerr_subscribe(
    request: Request,
    background_tasks: BackgroundTasks,
    authorization: Annotated[str | None, Header()] = None,
) -> Any:
    """Jellyseerr/Overseerr 网络钩子通知订阅。"""
    if not authorization or authorization != settings.API_TOKEN:
        raise HTTPException(
            status_code=400,
            detail="授权失败",
        )
    try:
        req_json = await request.json()
    except Exception as err:
        raise HTTPException(
            status_code=400,
            detail="请求参数不正确",
        ) from err
    if not req_json:
        raise HTTPException(
            status_code=400,
            detail="报文内容为空",
        )
    if not isinstance(req_json, dict):
        raise HTTPException(
            status_code=422,
            detail="请求参数不正确",
        )
    raw_media = req_json.get("media")
    if raw_media is not None and not isinstance(raw_media, dict):
        raise HTTPException(
            status_code=422,
            detail="请求参数不正确",
        )
    raw_extra = req_json.get("extra")
    if raw_extra is not None and (
        not isinstance(raw_extra, list)
        or any(not isinstance(item, dict) for item in raw_extra)
    ):
        raise HTTPException(
            status_code=422,
            detail="请求参数不正确",
        )
    # 唯一账号体系下，通知来源的订阅统一归属 canonical admin
    ok, message, tasks = SubscribeChain.parse_seerr_subscribe_payload(
        req_json, username=settings.SUPERUSER
    )
    if not ok:
        return schemas.Response(success=False, message=message)
    for task_kwargs in tasks:
        background_tasks.add_task(start_subscribe_add, **task_kwargs)
    return schemas.Response(success=True)


@router.get(
    "/history/{mtype}", summary="查询订阅历史", response_model=List[schemas.Subscribe]
)
async def subscribe_history(
    mtype: str,
    page: Optional[int] = 1,
    count: Optional[int] = 30,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """查询电影/电视剧订阅历史。"""
    oper = SubscribeOper(db)
    histories = await oper.async_list_history_by_type(
        mtype=mtype,
        page=page,
        count=count,
        username=None if _is_canonical_admin(current_user) else current_user.name,
    )
    return _serialize_subscribe_items(
        histories,
        scene="订阅历史",
        reset_tv_history_episodes=True,
    )


@router.delete(
    "/history/{history_id}", summary="删除订阅历史", response_model=schemas.Response
)
async def delete_subscribe_history(
    history_id: int,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """删除订阅历史。"""
    oper = SubscribeOper(db)
    history = await oper.async_get_history(history_id)
    if history and can_access_subscribe(history, current_user):
        await oper.async_delete_history(history_id)
    return schemas.Response(success=True)


@router.get(
    "/popular",
    summary="热门订阅（基于用户共享数据）",
    response_model=List[schemas.MediaInfo],
)
async def popular_subscribes(
    stype: str,
    page: Optional[int] = 1,
    count: Optional[int] = 30,
    min_sub: Optional[int] = None,
    genre_id: Optional[int] = None,
    min_rating: Optional[float] = None,
    max_rating: Optional[float] = None,
    sort_type: Optional[str] = None,
    _: User = Depends(get_current_active_user_async),
) -> Any:
    """查询热门订阅。"""
    subscribes = await MoviePilotServerHelper.async_get_subscribe_statistic(
        stype=stype,
        page=page,
        count=count,
        genre_id=genre_id,
        min_rating=min_rating,
        max_rating=max_rating,
        sort_type=sort_type,
    )
    return SubscribeChain.build_popular_media_items(subscribes, min_sub=min_sub)


@router.get(
    "/files/{subscribe_id}",
    summary="订阅相关文件信息",
    response_model=schemas.SubscrbieInfo,
)
def subscribe_files(
    subscribe_id: int,
    db: Session = Depends(get_db),
    current_user: User = Depends(get_current_admin),
) -> Any:
    """订阅相关文件信息。"""
    _ = current_user
    subscribe = SubscribeOper(db).get(subscribe_id)
    if subscribe:
        return SubscribeChain().subscribe_files_info(subscribe)
    return schemas.SubscrbieInfo()


@router.post("/share", summary="分享订阅", response_model=schemas.Response)
async def subscribe_share(
    sub: schemas.SubscribeShare,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """分享订阅。"""
    _ = current_user
    subscribe = await SubscribeOper(db).async_get(sub.subscribe_id)
    if not subscribe:
        return schemas.Response(success=False, message="订阅不存在")
    state, errmsg = await MoviePilotServerHelper.async_sub_share(
        subscribe_id=sub.subscribe_id,
        share_title=sub.share_title,
        share_comment=sub.share_comment,
        share_user=sub.share_user,
    )
    return schemas.Response(success=state, message=errmsg)


@router.delete("/share/{share_id}", summary="删除分享", response_model=schemas.Response)
async def subscribe_share_delete(
    share_id: int,
    share_uid: Optional[str] = None,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """删除订阅分享。"""
    state, errmsg = await MoviePilotServerHelper.async_share_delete(
        share_id=share_id, share_uid=share_uid
    )
    return schemas.Response(success=state, message=errmsg)


@router.post("/fork", summary="复用订阅", response_model=schemas.Response)
async def subscribe_fork(
    sub: schemas.SubscribeShare,
    current_user: User = Depends(get_current_admin_async),
) -> Any:
    """复用订阅，仅在真实新建订阅且存在有效 share_id 时上报复用计数。"""
    sub_dict = sub.model_dump(exclude_unset=True)
    sub_dict.pop("id", None)
    # 丢弃过时总集数与不应从远端分享继承的私有字段，让新建订阅按实时数据源与本机策略初始化
    for stripped_field in ("total_episode", "filter_groups", "save_path", "best_version", "best_version_full"):
        sub_dict.pop(stripped_field, None)
    if "type" in sub_dict and sub_dict["type"] is not None:
        sub_dict["type"] = normalize_subscribe_media_type(sub_dict["type"])
    for key in list(sub_dict.keys()):
        if key not in schemas.Subscribe.model_fields:
            sub_dict.pop(key)
    result, result_meta = await _create_subscribe_with_meta(
        subscribe_in=schemas.Subscribe(**sub_dict),
        current_user=current_user,
    )
    if (
        result.success
        and sub.id is not None
        and result_meta.get("created") is not False
        and result_meta.get("existed") is not True
        and result_meta.get("pending_approval") is not True
        and result.message != "订阅已存在"
    ):
        await MoviePilotServerHelper.async_sub_fork(share_id=sub.id)
    return result


@router.get("/follow", summary="查询已Follow的订阅分享人", response_model=List[str])
async def followed_subscribers(_: User = Depends(get_current_admin_async)) -> Any:
    """查询已 Follow 的订阅分享人（仅管理员可访问）。"""
    return SystemConfigOper().get(SystemConfigKey.FollowSubscribers) or []


@router.post("/follow", summary="Follow订阅分享人", response_model=schemas.Response)
async def follow_subscriber(
    share_uid: Optional[str] = None,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """Follow 订阅分享人。"""
    subscribers = SystemConfigOper().get(SystemConfigKey.FollowSubscribers) or []
    if share_uid and share_uid not in subscribers:
        subscribers.append(share_uid)
        await SystemConfigOper().async_set(
            SystemConfigKey.FollowSubscribers, subscribers
        )
    return schemas.Response(success=True)


@router.delete(
    "/follow", summary="取消Follow订阅分享人", response_model=schemas.Response
)
async def unfollow_subscriber(
    share_uid: Optional[str] = None,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """取消 Follow 订阅分享人。"""
    subscribers = SystemConfigOper().get(SystemConfigKey.FollowSubscribers) or []
    if share_uid and share_uid in subscribers:
        subscribers.remove(share_uid)
        await SystemConfigOper().async_set(
            SystemConfigKey.FollowSubscribers, subscribers
        )
    return schemas.Response(success=True)


@router.get(
    "/shares", summary="查询分享的订阅", response_model=List[schemas.SubscribeShare]
)
async def subscribe_shares(
    name: Optional[str] = None,
    page: Optional[int] = 1,
    count: Optional[int] = 30,
    genre_id: Optional[int] = None,
    min_rating: Optional[float] = None,
    max_rating: Optional[float] = None,
    sort_type: Optional[str] = None,
    share_user: Optional[str] = None,
    share_uid: Optional[str] = None,
    mine: Optional[bool] = False,
    _: User = Depends(get_current_active_user_async),
) -> Any:
    """查询分享的订阅，支持关键字、分享人、归属与多维筛选。"""
    effective_uid = (share_uid or "").strip() or None
    if mine and not effective_uid:
        effective_uid = MoviePilotServerHelper.get_user_uuid() or None
        if not effective_uid:
            return []
    raw_shares = await MoviePilotServerHelper.async_get_subscribe_shares(
        name=name,
        page=page,
        count=count,
        genre_id=genre_id,
        min_rating=min_rating,
        max_rating=max_rating,
        sort_type=sort_type,
        share_user=share_user,
        share_uid=effective_uid,
    )
    return _serialize_subscribe_share_items(raw_shares, scene="订阅分享列表")


@router.get(
    "/share/statistics",
    summary="查询订阅分享统计",
    response_model=List[schemas.SubscribeShareStatistics],
)
async def subscribe_share_statistics(
    _: User = Depends(get_current_active_user_async),
) -> Any:
    """查询订阅分享统计，返回每个分享人分享的媒体数量以及总的复用人次。"""
    return await MoviePilotServerHelper.async_get_subscribe_share_statistics()


@router.get("/{subscribe_id}", summary="订阅详情", response_model=schemas.Subscribe)
async def read_subscribe(
    subscribe_id: int,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """根据订阅编号查询订阅信息。"""
    if not subscribe_id:
        return Subscribe()
    subscribe = await get_accessible_subscribe(db, subscribe_id, current_user)
    return subscribe if subscribe else Subscribe()


@router.delete("/{subscribe_id}", summary="删除订阅", response_model=schemas.Response)
async def delete_subscribe(
    subscribe_id: int,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """删除订阅信息。"""
    subscribe = await get_accessible_subscribe(db, subscribe_id, current_user)
    if subscribe:
        await SubscribeChain().async_delete_subscribes(
            [subscribe],
            db,
            payload_builder=build_subscribe_event_payload,
            event_mgr=eventmanager,
            report_done=True,
        )
    return schemas.Response(success=True)

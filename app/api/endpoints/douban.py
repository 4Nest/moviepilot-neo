from typing import Annotated, Any, List, Optional

from fastapi import APIRouter, Depends, HTTPException, Query

from app import schemas
from app.chain.douban import DoubanChain
from app.core.context import MediaInfo
from app.core.security import verify_token
from app.schemas import MediaType

router = APIRouter()
PageParam = Annotated[int, Query(ge=1)]


def _parse_media_type(type_name: str) -> MediaType:
    """校验并解析媒体类型枚举，非法值返回 HTTP 400。"""
    try:
        return MediaType(type_name)
    except ValueError as err:
        raise HTTPException(
            status_code=400, detail=f"无效的媒体类型：{type_name}"
        ) from err


@router.get(
    "/person/{person_id}",
    summary="人物详情",
    response_model=Optional[schemas.MediaPerson],
)
async def douban_person(
    person_id: int, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    根据人物ID查询人物详情
    """
    return await DoubanChain().async_person_detail(person_id=person_id)


@router.get(
    "/person/credits/{person_id}",
    summary="人物参演作品",
    response_model=List[schemas.MediaInfo],
)
async def douban_person_credits(
    person_id: int,
    page: PageParam = 1,
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    根据人物ID查询人物参演作品
    """
    medias = await DoubanChain().async_person_credits(person_id=person_id, page=page)
    if medias:
        return [media.to_dict() for media in medias]
    return []


@router.get(
    "/credits/{doubanid}/{type_name}",
    summary="豆瓣演员阵容",
    response_model=List[schemas.MediaPerson],
)
async def douban_credits(
    doubanid: str, type_name: str, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    根据豆瓣ID查询演员阵容，type_name: 电影/电视剧
    """
    mediatype = _parse_media_type(type_name)
    if mediatype == MediaType.MOVIE:
        return (await DoubanChain().async_movie_credits(doubanid=doubanid)) or []
    elif mediatype == MediaType.TV:
        return (await DoubanChain().async_tv_credits(doubanid=doubanid)) or []
    return []


@router.get(
    "/recommend/{doubanid}/{type_name}",
    summary="豆瓣推荐电影/电视剧",
    response_model=List[schemas.MediaInfo],
)
async def douban_recommend(
    doubanid: str, type_name: str, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    根据豆瓣ID查询推荐电影/电视剧，type_name: 电影/电视剧
    """
    mediatype = _parse_media_type(type_name)
    if mediatype == MediaType.MOVIE:
        medias = await DoubanChain().async_movie_recommend(doubanid=doubanid)
    elif mediatype == MediaType.TV:
        medias = await DoubanChain().async_tv_recommend(doubanid=doubanid)
    else:
        return []
    if medias:
        return [media.to_dict() for media in medias]
    return []


@router.get("/{doubanid}", summary="查询豆瓣详情", response_model=schemas.MediaInfo)
async def douban_info(
    doubanid: str, _: schemas.TokenPayload = Depends(verify_token)
) -> Any:
    """
    根据豆瓣ID查询豆瓣媒体信息
    """
    doubaninfo = await DoubanChain().async_douban_info(doubanid=doubanid)
    if doubaninfo:
        return MediaInfo(douban_info=doubaninfo).to_dict()
    else:
        return schemas.MediaInfo()

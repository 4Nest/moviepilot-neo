from asyncio import Lock
from typing import Any, Dict, List, Optional

from fastapi import APIRouter, Depends, HTTPException
from fastapi.concurrency import run_in_threadpool
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session
from starlette.background import BackgroundTasks

from app import schemas
from app.api.endpoints.plugin import register_plugin_api
from app.chain.site import SiteChain
from app.chain.torrents import TorrentsChain
from app.command import Command
from app.core.config import settings
from app.core.event import eventmanager
from app.core.plugin import PluginManager
from app.core.security import verify_token
from app.db import get_db, get_async_db
from app.db.models import User
from app.db.models.site import Site
from app.db.models.siteicon import SiteIcon
from app.db.models.sitestatistic import SiteStatistic
from app.db.models.siteuserdata import SiteUserData
from app.db.site_oper import SiteOper
from app.db.systemconfig_oper import SystemConfigOper
from app.db.user_oper import (
    get_current_active_user_async,
    get_current_admin,
    get_current_admin_async,
)
from app.helper.site import SiteHealthSentinel, SitesHelper
from app.log import logger
from app.scheduler import Scheduler
from app.schemas.event import ConfigChangeEventData
from app.schemas.types import EventType, SystemConfigKey
from app.utils.string import StringUtils

router = APIRouter()
_cookiecloud_blacklist_lock = Lock()
# 复制粘贴站点配置时容易带入首尾空白，直接参与请求头或地址构造的字段在入库前统一裁剪。
_SITE_TRIMMED_STRING_FIELDS = frozenset({"url", "ua", "cookie", "rss", "apikey", "token"})


def _trim_site_fields(site_in: schemas.Site) -> None:
    """裁剪站点配置中易受复制空白影响的请求头与地址字段。"""
    for field in _SITE_TRIMMED_STRING_FIELDS:
        value = getattr(site_in, field, None)
        if isinstance(value, str):
            setattr(site_in, field, value.strip())


def _merge_site_health(statistic: Any, domain: str) -> schemas.SiteStatistic:
    """将内存中的实时熔断状态合并到统计响应，不修改数据库模型。"""
    result = schemas.SiteStatistic.model_validate(statistic)
    return result.model_copy(update=SiteHealthSentinel.get_status(domain))


def _is_super_admin(current_user: Optional[User]) -> bool:
    """判断当前登录用户是否为具备完整站点凭据访问权限的超级管理员。"""
    if not current_user:
        return False
    if not getattr(current_user, "is_active", True):
        return False
    if not getattr(current_user, "is_superuser", False):
        return False
    username = getattr(current_user, "name", None)
    return not username or username == settings.SUPERUSER


def _project_readable_site(site: Any, current_user: Optional[User]) -> schemas.Site:
    """
    按当前用户权限投影可读站点信息。

    超级管理员返回完整站点配置；非超级管理员仅保留前端展示所需非敏感字段，
    严格清空 cookie、apikey、token、rss、ua、proxy 等敏感凭据与管理配置。

    :param site: 站点 ORM 对象或配置模型
    :param current_user: 当前已激活登录用户
    :return: 按权限裁剪后的站点模型
    """
    validated = schemas.Site.model_validate(site)
    if _is_super_admin(current_user):
        return validated
    return schemas.Site(
        id=validated.id,
        name=validated.name,
        domain=validated.domain,
        url=validated.url,
        pri=validated.pri,
        is_active=validated.is_active,
        public=validated.public,
        note=validated.note,
        rss=None,
        cookie=None,
        ua=None,
        apikey=None,
        token=None,
        proxy=0,
        filter=None,
        render=0,
        timeout=None,
        limit_interval=None,
        limit_count=None,
        limit_seconds=None,
        downloader=None,
    )


@router.get("/", summary="所有站点", response_model=List[schemas.Site])
async def read_sites(
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> List[dict]:
    """
    获取站点列表
    """
    return await Site.async_list_order_by_pri(db)


@router.post("/", summary="新增站点", response_model=schemas.Response)
async def add_site(
    *,
    db: AsyncSession = Depends(get_async_db),
    site_in: schemas.Site,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    新增站点
    """
    _trim_site_fields(site_in)
    if not site_in.url:
        return schemas.Response(success=False, message="站点地址不能为空")
    if SitesHelper().auth_level < 2:
        return schemas.Response(
            success=False, message="用户未通过认证，无法使用站点功能！"
        )
    domain = StringUtils.get_url_domain(site_in.url)
    site_info = await SitesHelper().async_get_indexer(domain)
    if not site_info:
        return schemas.Response(
            success=False, message="该站点不支持，请检查站点域名是否正确"
        )
    if await Site.async_get_by_domain(db, domain):
        return schemas.Response(success=False, message=f"{domain} 站点己存在")
    # 保存站点信息
    site_in.domain = domain
    # 校正地址格式
    _scheme, _netloc = StringUtils.get_url_netloc(site_in.url)
    site_in.url = f"{_scheme}://{_netloc}/"
    site_in.name = site_info.get("name")
    site_in.id = None
    site_in.public = 1 if site_info.get("public") else 0
    site = Site(**site_in.model_dump())
    await site.async_create(db)
    # 通知站点更新
    await eventmanager.async_send_event(EventType.SiteUpdated, {"domain": domain})
    return schemas.Response(success=True)


@router.put("/", summary="更新站点", response_model=schemas.Response)
async def update_site(
    *,
    db: AsyncSession = Depends(get_async_db),
    site_in: schemas.Site,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    更新站点信息
    """
    _trim_site_fields(site_in)
    site = await Site.async_get(db, site_in.id)
    if not site:
        return schemas.Response(success=False, message="站点不存在")
    old_domain = site.domain
    # 校正地址格式
    _scheme, _netloc = StringUtils.get_url_netloc(site_in.url)
    site_in.url = f"{_scheme}://{_netloc}/"
    site_in.domain = StringUtils.get_url_domain(site_in.url)
    credentials_changed = (
        (site.url or "") != (site_in.url or "")
        or (site.domain or "") != (site_in.domain or "")
        or (site.cookie or "") != (site_in.cookie or "")
        or (site.apikey or "") != (site_in.apikey or "")
        or (site.token or "") != (site_in.token or "")
        or (site.ua or "") != (site_in.ua or "")
        or int(site.proxy or 0) != int(site_in.proxy or 0)
        or int(site.render or 0) != int(site_in.render or 0)
        or bool(site.is_active) != bool(site_in.is_active)
    )
    await site.async_update(db, site_in.model_dump())
    if old_domain and site_in.domain and old_domain != site_in.domain:
        await SiteOper(db).async_migrate_domain(
            old_domain=old_domain, new_domain=site_in.domain
        )
    # 通知站点更新
    await eventmanager.async_send_event(
        EventType.SiteUpdated,
        {
            "site_id": site_in.id,
            "domain": site_in.domain,
            "name": site_in.name,
            "site_url": site_in.url,
            "credentials_changed": credentials_changed,
        },
    )
    return schemas.Response(success=True)

@router.post(
    "/{site_id}/cookiecloud-blacklist",
    summary="将站点加入CookieCloud同步域名黑名单",
    response_model=schemas.Response,
)
async def add_site_to_cookiecloud_blacklist(
    site_id: int,
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """将已保存站点的规范域名原子追加到 CookieCloud 同步黑名单。"""
    site = await Site.async_get(db, site_id)
    if not site:
        return schemas.Response(success=False, message="站点不存在")

    domain = StringUtils.get_url_domain(site.url).strip().lower()
    if not domain:
        return schemas.Response(success=False, message="站点域名无效")

    async with _cookiecloud_blacklist_lock:
        blacklist = [
            item.strip()
            for item in str(settings.COOKIECLOUD_BLACKLIST or "").split(",")
            if item.strip()
        ]
        exists = any(
            StringUtils.get_url_domain(item).strip().lower() == domain
            for item in blacklist
        )
        if exists:
            return schemas.Response(
                success=True,
                message=f"{domain} 已在 CookieCloud 同步域名黑名单中",
                data={
                    "added": False,
                    "domain": domain,
                    "value": ",".join(blacklist),
                },
            )

        blacklist.append(domain)
        value = ",".join(blacklist)
        success, message = settings.update_setting("COOKIECLOUD_BLACKLIST", value)
        if success is False:
            return schemas.Response(success=False, message=message)

    await eventmanager.async_send_event(
        etype=EventType.ConfigChanged,
        data=ConfigChangeEventData(
            key="COOKIECLOUD_BLACKLIST",
            value=value,
            change_type="update",
        ),
    )
    return schemas.Response(
        success=True,
        message=f"已将 {domain} 加入 CookieCloud 同步域名黑名单",
        data={"added": True, "domain": domain, "value": value},
    )


@router.get("/cookiecloud", summary="CookieCloud同步", response_model=schemas.Response)
async def cookie_cloud_sync(
    background_tasks: BackgroundTasks,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    运行CookieCloud同步站点信息
    """
    background_tasks.add_task(Scheduler().start, job_id="cookiecloud")
    return schemas.Response(success=True, message="CookieCloud同步任务已启动！")


@router.get("/reset", summary="重置站点", response_model=schemas.Response)
def reset(
    db: AsyncSession = Depends(get_db), _: User = Depends(get_current_admin)
) -> Any:
    """
    清空所有站点数据并重新同步CookieCloud站点信息
    """
    Site.reset(db)
    SystemConfigOper().set(SystemConfigKey.IndexerSites, [])
    SystemConfigOper().set(SystemConfigKey.RssSites, [])
    # 启动定时服务
    Scheduler().start("cookiecloud", manual=True)
    # 插件站点删除
    eventmanager.send_event(EventType.SiteDeleted, {"site_id": "*"})
    return schemas.Response(success=True, message="站点已重置！")


@router.post(
    "/priorities", summary="批量更新站点优先级", response_model=schemas.Response
)
async def update_sites_priority(
    priorities: List[dict],
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    批量更新站点优先级
    """
    for priority in priorities:
        site = await Site.async_get(db, priority.get("id"))
        if site:
            await site.async_update(db, {"pri": priority.get("pri")})
    return schemas.Response(success=True)


def _update_site_cookie(
    site_id: int,
    username: str,
    password: str,
    code: Optional[str],
    db: Session,
) -> schemas.Response:
    """
    执行站点 Cookie 与 UA 更新。

    :param site_id: 站点编号
    :param username: 站点登录用户名
    :param password: 站点登录密码
    :param code: 二步验证码或密钥
    :param db: 数据库会话
    :return: 更新结果
    """
    site_info = Site.get(db, site_id)
    if not site_info:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在！",
        )
    logger.info(f"开始更新站点【{site_info.name}】Cookie&UA")
    state, message = SiteChain().update_cookie(
        site_info=site_info, username=username, password=password, two_step_code=code
    )
    if state:
        logger.info(f"站点【{site_info.name}】Cookie&UA更新成功")
    else:
        logger.error(f"站点【{site_info.name}】Cookie&UA更新失败：{message}")
    return schemas.Response(success=state, message=message)


@router.post(
    "/cookie/{site_id}", summary="更新站点Cookie&UA", response_model=schemas.Response
)
def update_cookie_by_body(
    site_id: int,
    site_cookie_update: schemas.SiteCookieUpdate,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    使用请求体中的用户密码更新站点Cookie
    """
    return _update_site_cookie(
        site_id=site_id,
        username=site_cookie_update.username,
        password=site_cookie_update.password,
        code=site_cookie_update.code,
        db=db,
    )


@router.get(
    "/cookie/{site_id}", summary="更新站点Cookie&UA", response_model=schemas.Response
)
def update_cookie(
    site_id: int,
    username: str,
    password: str,
    code: Optional[str] = None,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    使用用户密码更新站点Cookie
    """
    return _update_site_cookie(
        site_id=site_id,
        username=username,
        password=password,
        code=code,
        db=db,
    )


@router.post(
    "/userdata/{site_id}", summary="更新站点用户数据", response_model=schemas.Response
)
def refresh_userdata(
    site_id: int,
    db: Session = Depends(get_db),
    _: User = Depends(get_current_admin),
) -> Any:
    """
    刷新站点用户数据
    """
    site = Site.get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    indexer = SitesHelper().get_indexer(site.domain)
    if not indexer:
        return schemas.Response(
            success=False, message="站点不支持索引或未通过用户认证！"
        )
    user_data = SiteChain().refresh_userdata(site=indexer) or {}
    return schemas.Response(success=True, data=user_data)


@router.get(
    "/userdata/latest",
    summary="查询所有站点最新用户数据",
    response_model=List[schemas.SiteUserData],
)
async def read_userdata_latest(
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    查询所有站点最新用户数据
    """
    user_datas = await SiteUserData.async_get_latest(db)
    if not user_datas:
        return []
    return [user_data.to_dict() for user_data in user_datas]


@router.get(
    "/userdata/{site_id}", summary="查询某站点用户数据", response_model=schemas.Response
)
async def read_userdata(
    site_id: int,
    workdate: Optional[str] = None,
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    查询站点用户数据
    """
    site = await Site.async_get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    user_datas = await SiteUserData.async_get_by_domain(
        db, domain=site.domain, workdate=workdate
    )
    if not user_datas:
        return schemas.Response(success=False, data=[])
    return schemas.Response(success=True, data=[data.to_dict() for data in user_datas])


@router.get("/test/{site_id}", summary="连接测试", response_model=schemas.Response)
def test_site(
    site_id: int,
    db: Session = Depends(get_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    测试站点是否可用
    """
    site = Site.get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    site_chain = SiteChain()
    status, message = site_chain.test(site.domain)
    if status:
        site_chain.clear_site_icon_cooldown(site.domain)
        site_chain.ensure_site_icon(site.domain)
    return schemas.Response(success=status, message=message)


@router.get("/icon/{site_id}", summary="站点图标", response_model=schemas.Response)
async def site_icon(
    site_id: int,
    db: AsyncSession = Depends(get_async_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    获取站点图标：base64或者url
    """
    site = await Site.async_get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    icon = await SiteIcon.async_get_by_domain(db, site.domain)
    if icon and icon.base64:
        return schemas.Response(success=True, data={"icon": icon.base64})
    resolved_icon = await run_in_threadpool(SiteChain().ensure_site_icon, site.domain)
    if resolved_icon:
        return schemas.Response(success=True, data={"icon": resolved_icon})
    if icon and icon.url:
        return schemas.Response(success=True, data={"icon": icon.url})
    return schemas.Response(success=False, message="站点图标不存在！")


@router.get(
    "/category/{site_id}", summary="站点分类", response_model=List[schemas.SiteCategory]
)
async def site_category(
    site_id: int,
    db: AsyncSession = Depends(get_async_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    获取站点分类
    """
    site = await Site.async_get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    indexer = await SitesHelper().async_get_indexer(site.domain)
    if not indexer:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site.domain} 不支持",
        )
    category: Dict[str, List[dict]] = indexer.get("category") or []
    if not category:
        return []
    result = []
    for cats in category.values():
        if not isinstance(cats, list):
            continue
        for cat in cats:
            if isinstance(cat, dict) and cat not in result:
                result.append(cat)
    return result


@router.get(
    "/resource/{site_id}", summary="站点资源", response_model=List[schemas.TorrentInfo]
)
async def site_resource(
    site_id: int,
    keyword: Optional[str] = None,
    cat: Optional[str] = None,
    page: Optional[int] = 0,
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    浏览站点资源
    """
    site = await Site.async_get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    torrents = await TorrentsChain().async_browse(
        domain=site.domain, keyword=keyword, cat=cat, page=page
    )
    if not torrents:
        return []
    return [torrent.to_dict() for torrent in torrents]


@router.get("/domain/{site_url}", summary="站点详情", response_model=schemas.Site)
async def read_site_by_domain(
    site_url: str,
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> Any:
    """
    通过域名获取站点信息，非超级管理员仅返回去凭据投影
    """
    domain = StringUtils.get_url_domain(site_url)
    site = await Site.async_get_by_domain(db, domain)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {domain} 不存在",
        )
    return _project_readable_site(site, current_user)


@router.get(
    "/statistic/{site_url}",
    summary="特定站点统计信息",
    response_model=schemas.SiteStatistic,
)
async def read_statistic_by_domain(
    site_url: str,
    db: AsyncSession = Depends(get_async_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    通过域名获取站点统计信息
    """
    domain = StringUtils.get_url_domain(site_url)
    sitestatistic = await SiteStatistic.async_get_by_domain(db, domain)
    if sitestatistic:
        return _merge_site_health(sitestatistic, domain)
    return _merge_site_health(schemas.SiteStatistic(domain=domain), domain)


@router.get(
    "/statistic", summary="所有站点统计信息", response_model=List[schemas.SiteStatistic]
)
async def read_statistics(
    db: AsyncSession = Depends(get_async_db),
    _: schemas.TokenPayload = Depends(verify_token),
) -> Any:
    """
    获取所有站点统计信息
    """
    statistics = await SiteStatistic.async_list(db)
    result = [
        _merge_site_health(statistic, StringUtils.get_url_domain(statistic.domain))
        for statistic in statistics
    ]
    seen_domains = {StringUtils.get_url_domain(item.domain) for item in result if item.domain}
    for domain in SiteHealthSentinel.active_domains():
        if domain not in seen_domains:
            result.append(_merge_site_health(schemas.SiteStatistic(domain=domain), domain))
    return result


@router.post("/circuit/reset", summary="解除站点熔断状态", response_model=schemas.Response)
async def reset_site_circuit(
    domain: Optional[str] = None,
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    手动解除指定站点或全部站点的健康哨兵熔断与异常计数状态（仅管理员）。

    :param domain: 可选站点域名或地址；留空时解除全部站点熔断状态
    :return: 操作结果响应
    """
    if domain and domain.strip():
        normalized = StringUtils.get_url_domain(domain.strip()) or domain.strip().lower()
        SiteHealthSentinel.record_success(normalized)
        return schemas.Response(
            success=True,
            message=f"已解除 {normalized} 的熔断与异常状态",
            data={"domain": normalized, "cleared": 1},
        )
    cleared = SiteHealthSentinel.reset_all()
    return schemas.Response(
        success=True,
        message=f"已解除全部站点熔断与异常状态（共 {cleared} 个）" if cleared else "当前没有处于熔断或异常状态的站点",
        data={"cleared": cleared},
    )


@router.get("/rss", summary="所有订阅站点", response_model=List[schemas.Site])
async def read_rss_sites(
    db: AsyncSession = Depends(get_async_db),
    current_user: User = Depends(get_current_active_user_async),
) -> List[schemas.Site]:
    """
    获取订阅站点列表，非超级管理员仅返回去凭据投影
    """
    # 选中的rss站点
    selected_sites = SystemConfigOper().get(SystemConfigKey.RssSites) or []

    # 所有站点
    all_site = await Site.async_list_order_by_pri(db)
    if not selected_sites:
        return [_project_readable_site(site, current_user) for site in all_site if site]

    # 选中的rss站点
    rss_sites = [site for site in all_site if site and site.id in selected_sites]
    return [_project_readable_site(site, current_user) for site in rss_sites]


@router.get("/auth", summary="查询认证站点", response_model=dict)
async def read_auth_sites(_: schemas.TokenPayload = Depends(verify_token)) -> dict:
    """
    获取可认证站点列表
    """
    return SitesHelper().get_authsites()


@router.post("/auth", summary="用户站点认证", response_model=schemas.Response)
def auth_site(
    auth_info: schemas.SiteAuth, _: User = Depends(get_current_admin)
) -> Any:
    """
    用户站点认证
    """
    if not auth_info or not auth_info.site or not auth_info.params:
        return schemas.Response(success=False, message="请输入认证站点和认证参数")
    status, msg = SitesHelper().check_user(auth_info.site, auth_info.params)
    if status:
        SystemConfigOper().set(SystemConfigKey.UserSiteAuthParams, auth_info.model_dump())
        # 认证成功后，重新初始化插件
        PluginManager().init_config()
        Scheduler().init_plugin_jobs()
        Command().init_commands()
        register_plugin_api()
    return schemas.Response(success=status, message=msg)


@router.get(
    "/mapping", summary="获取站点域名到名称的映射", response_model=schemas.Response
)
async def site_mapping(_: User = Depends(get_current_admin_async)):
    """
    获取站点域名到名称的映射关系
    """
    try:
        sites = await SiteOper().async_list()
        mapping = {}
        for site in sites:
            mapping[site.domain] = site.name
        return schemas.Response(success=True, data=mapping)
    except Exception as e:
        return schemas.Response(success=False, message=f"获取映射失败：{str(e)}")


@router.get("/supporting", summary="获取支持的站点列表", response_model=dict)
async def support_sites(_: User = Depends(get_current_admin_async)):
    """
    获取支持的站点列表
    """
    return SitesHelper().get_indexsites()


@router.get("/{site_id}", summary="站点详情", response_model=schemas.Site)
async def read_site(
    site_id: int,
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    通过ID获取站点信息
    """
    site = await Site.async_get(db, site_id)
    if not site:
        raise HTTPException(
            status_code=404,
            detail=f"站点 {site_id} 不存在",
        )
    return site


@router.delete("/{site_id}", summary="删除站点", response_model=schemas.Response)
async def delete_site(
    site_id: int,
    db: AsyncSession = Depends(get_async_db),
    _: User = Depends(get_current_admin_async),
) -> Any:
    """
    删除站点
    """
    await Site.async_delete(db, site_id)
    # 插件站点删除
    await eventmanager.async_send_event(EventType.SiteDeleted, {"site_id": site_id})
    return schemas.Response(success=True)

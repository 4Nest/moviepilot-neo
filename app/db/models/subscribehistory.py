from typing import Optional

from sqlalchemy import Column, Integer, String, Float, JSON, Index, select
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app.db import db_query, Base, get_id_column, async_db_query

class SubscribeHistory(Base):
    """
    订阅历史表
    """
    id = get_id_column()
    # 标题
    name = Column(String, nullable=False, index=True)
    # 年份
    year = Column(String)
    # 类型
    type = Column(String)
    # 搜索关键字
    keyword = Column(String)
    tmdbid = Column(Integer, index=True)
    imdbid = Column(String)
    tvdbid = Column(Integer)
    doubanid = Column(String, index=True)
    bangumiid = Column(Integer, index=True)
    anilistid = Column(Integer, index=True)
    mediaid = Column(String, index=True)
    media_source = Column(String, index=True)
    media_id = Column(String, index=True)
    # 季号
    season = Column(Integer)
    # 海报
    poster = Column(String)
    # 背景图
    backdrop = Column(String)
    # 评分，float
    vote = Column(Float)
    # 简介
    description = Column(String)
    # 过滤规则
    filter = Column(String)
    # 包含
    include = Column(String)
    # 排除
    exclude = Column(String)
    # 质量
    quality = Column(String)
    # 分辨率
    resolution = Column(String)
    # 特效
    effect = Column(String)
    # 总集数
    total_episode = Column(Integer)
    # 开始集数
    start_episode = Column(Integer)
    # 订阅完成时间
    date = Column(String)
    # 订阅用户
    username = Column(String)
    # 订阅站点
    sites = Column(JSON)
    # 是否洗版
    best_version = Column(Integer, default=0)
    # 是否只洗全集整包，开启后电视剧洗版不按单集下载
    best_version_full = Column(Integer, default=0)
    # 洗版时已下载剧集的优先级状态，格式：{"1": 90, "2": 100}
    episode_priority = Column(JSON)
    # 多版本订阅完整规则快照及独立运行事实
    version_rules = Column(JSON, nullable=True, default=list)
    version_progress = Column(JSON, nullable=True, default=dict)
    version_mode = Column(
        String,
        nullable=True,
        default=lambda context: "all" if context.get_current_parameters().get("version_rules") else "any",
    )
    # 保存路径
    save_path = Column(String)
    # 是否使用 imdbid 搜索
    search_imdbid = Column(Integer, default=0)
    # 自定义识别词
    custom_words = Column(String)
    # 自定义媒体类别
    media_category = Column(String)
    # 过滤规则组
    filter_groups = Column(JSON, default=list)
    # 剧集组
    episode_group = Column(String)

    __table_args__ = (
        Index('ix_subscribehistory_type_date', 'type', 'date'),
        Index('ix_subscribehistory_media_identity', 'media_source', 'media_id'),
    )

    @classmethod
    @db_query
    def list_by_type(cls, db: Session, mtype: str, page: Optional[int] = 1, count: Optional[int] = 30):
        """按媒体类型倒序分页查询订阅历史。"""
        return db.query(cls).filter(
            cls.type == mtype
        ).order_by(
            cls.date.desc()
        ).offset((page - 1) * count).limit(count).all()

    @classmethod
    @async_db_query
    async def async_list_by_type(cls, db: AsyncSession, mtype: str, page: Optional[int] = 1, count: Optional[int] = 30):
        """异步按媒体类型倒序分页查询订阅历史。"""
        result = await db.execute(
            select(cls).filter(
                cls.type == mtype
            ).order_by(
                cls.date.desc()
            ).offset((page - 1) * count).limit(count)
        )
        return result.scalars().all()

    @classmethod
    @async_db_query
    async def async_list_by_type_and_username(
            cls, db: AsyncSession, mtype: str, username: str,
            page: Optional[int] = 1, count: Optional[int] = 30,
    ):
        """异步按媒体类型和用户名分页查询订阅历史。"""
        if not username:
            return []
        result = await db.execute(
            select(cls).filter(
                cls.type == mtype,
                cls.username == username,
            ).order_by(
                cls.date.desc()
            ).offset((page - 1) * count).limit(count)
        )
        return result.scalars().all()

    @classmethod
    def _identity_condition(
            cls,
            media_source: Optional[str] = None,
            media_id: Optional[str] = None,
            tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None,
    ):
        """按统一媒体身份优先级构造订阅历史查询条件。"""
        if media_source and media_id:
            return (cls.media_source == media_source) & (cls.media_id == str(media_id))
        if tmdbid is not None:
            return cls.tmdbid == tmdbid
        if doubanid:
            return cls.doubanid == doubanid
        if bangumiid is not None:
            return cls.bangumiid == bangumiid
        if anilistid is not None:
            return cls.anilistid == anilistid
        return None

    @staticmethod
    def _normalize_episode_group(episode_group: Optional[str]) -> Optional[str]:
        """将空字符串或空白剧集组统一归一化为 None。"""
        if episode_group is None:
            return None
        normalized = str(episode_group).strip()
        return normalized or None

    @staticmethod
    def _normalize_media_type(mtype: Optional[str]) -> Optional[str]:
        """将枚举、英文或中文媒体类型归一化为入库口径。"""
        if mtype is None:
            return None
        value = mtype.value if hasattr(mtype, "value") else str(mtype)
        normalized = value.strip()
        if not normalized:
            return None
        lowered = normalized.casefold()
        if lowered in ("movie", "电影"):
            return "电影"
        if lowered in ("tv", "电视剧"):
            return "电视剧"
        return normalized

    @classmethod
    def _episode_group_condition(cls, episode_group: Optional[str]):
        """构造剧集组匹配条件，将历史空串与 NULL 视为同一默认分组。"""
        normalized = cls._normalize_episode_group(episode_group)
        if normalized is None:
            return cls.episode_group.is_(None) | (cls.episode_group == "")
        return cls.episode_group == normalized

    @classmethod
    @db_query
    def exists(
            cls, db: Session, tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None, bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None, media_source: Optional[str] = None,
            media_id: Optional[str] = None, season: Optional[int] = None,
            episode_group: Optional[str] = None, mtype: Optional[str] = None,
    ):
        """按媒体身份、类型、季号及可选剧集组查询订阅历史。"""
        condition = cls._identity_condition(
            media_source, media_id, tmdbid, doubanid, bangumiid, anilistid
        )
        if condition is None:
            return None
        query = db.query(cls).filter(condition)
        resolved_mtype = cls._normalize_media_type(mtype)
        if resolved_mtype:
            query = query.filter(cls.type == resolved_mtype)
        if season is not None:
            query = query.filter(cls.season == season)
        else:
            query = query.filter(cls.season.is_(None))
        query = query.filter(cls._episode_group_condition(episode_group))
        return query.first()

    @classmethod
    @async_db_query
    async def async_exists(
            cls, db: AsyncSession, tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None, bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None, media_source: Optional[str] = None,
            media_id: Optional[str] = None, season: Optional[int] = None,
            episode_group: Optional[str] = None, mtype: Optional[str] = None,
    ):
        """异步按媒体身份、类型、季号及可选剧集组查询订阅历史。"""
        condition = cls._identity_condition(
            media_source, media_id, tmdbid, doubanid, bangumiid, anilistid
        )
        if condition is None:
            return None
        query = select(cls).filter(condition)
        resolved_mtype = cls._normalize_media_type(mtype)
        if resolved_mtype:
            query = query.filter(cls.type == resolved_mtype)
        if season is not None:
            query = query.filter(cls.season == season)
        else:
            query = query.filter(cls.season.is_(None))
        query = query.filter(cls._episode_group_condition(episode_group))
        result = await db.execute(query)
        return result.scalars().first()

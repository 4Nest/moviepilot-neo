import time
from typing import Any, Optional

from sqlalchemy import Column, Integer, String, Float, JSON, Index, delete as sqlalchemy_delete, or_, select
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app.db import db_query, db_update, get_id_column, Base, async_db_query, async_db_update
from app.utils.media import normalize_media_source

_UNSET = object()


class Subscribe(Base):
    """
    订阅表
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
    # 缺失集数
    lack_episode = Column(Integer)
    # 附加信息
    note = Column(JSON)
    # 状态：N-新建 R-订阅中 P-待定 S-暂停
    state = Column(String, nullable=False, index=True, default='N')
    # 最后更新时间
    last_update = Column(String)
    # 创建时间
    date = Column(String)
    # 订阅用户
    username = Column(String, index=True)
    # 订阅站点
    sites = Column(JSON, default=list)
    # 下载器
    downloader = Column(String)
    # 是否洗版
    best_version = Column(Integer, default=0)
    # 是否只洗全集整包，开启后电视剧洗版不按单集下载
    best_version_full = Column(Integer, default=0)
    # 当前优先级
    current_priority = Column(Integer)
    # 洗版时已下载剧集的优先级状态，格式：{"1": 90, "2": 100}
    episode_priority = Column(JSON)
    # 多版本订阅完整规则快照及独立运行事实
    version_rules = Column(JSON, nullable=True, default=list)
    version_progress = Column(JSON, nullable=True, default=dict)
    # 最近一次搜索判定摘要（只读运行事实）
    decision_summary = Column(JSON, nullable=True)
    version_mode = Column(
        String,
        nullable=True,
        default=lambda context: "all" if context.get_current_parameters().get("version_rules") else "any",
    )
    # 保存路径
    save_path = Column(String)
    # 是否使用 imdbid 搜索
    search_imdbid = Column(Integer, default=0)
    # 是否跳过媒体库存在检测 0否 1是(开启后媒体库已有集也视为缺失,重新搜索下载)
    skip_library_check = Column(Integer, default=0)
    # 是否包含衍生内容（加更、纯享、抢鲜、花絮等） 0否(默认仅追正片) 1是
    include_variants = Column(Integer, default=0)
    # 允许的衍生内容类型白名单（JSON 列表，如 ["Plus", "Special"]；空列表/NULL 表示开启包含衍生时全收）
    include_variant_types = Column(JSON, nullable=True, default=list)
    # 是否手动修改过总集数 0否 1是
    manual_total_episode = Column(Integer, default=0)
    # 自定义识别词
    custom_words = Column(String)
    # 自定义媒体类别
    media_category = Column(String)
    # 过滤规则组
    filter_groups = Column(JSON, default=list)
    # 选择的剧集组
    episode_group = Column(String)

    __table_args__ = (
        Index('ix_subscribe_type_date', 'type', 'date'),
        Index('ix_subscribe_media_identity', 'media_source', 'media_id'),
        {"sqlite_autoincrement": True},
    )

    @classmethod
    def _normalize_identity_values(
            cls,
            media_source: Optional[str] = None,
            media_id: Optional[str] = None,
            tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None,
    ) -> dict[str, Any]:
        """提取并规范化全部有效的媒体身份字段，打通跨数据源主身份查询。"""
        norm_source = normalize_media_source(media_source) if media_source else None
        norm_media_id = (
            str(media_id).strip()
            if media_id is not None and str(media_id).strip() not in ("", "0")
            else None
        )
        norm_tmdb = (
            int(tmdbid)
            if tmdbid is not None and not isinstance(tmdbid, bool) and str(tmdbid).strip() not in ("", "0")
            else None
        )
        norm_douban = (
            str(doubanid).strip()
            if doubanid is not None and str(doubanid).strip() not in ("", "0")
            else None
        )
        norm_bangumi = (
            int(bangumiid)
            if bangumiid is not None and not isinstance(bangumiid, bool) and str(bangumiid).strip() not in ("", "0")
            else None
        )
        norm_anilist = (
            int(anilistid)
            if anilistid is not None and not isinstance(anilistid, bool) and str(anilistid).strip() not in ("", "0")
            else None
        )

        if norm_source == "themoviedb" and norm_media_id and norm_media_id.lstrip("-").isdigit() and norm_tmdb is None:
            norm_tmdb = int(norm_media_id)
        elif norm_source == "douban" and norm_media_id and norm_douban is None:
            norm_douban = norm_media_id
        elif norm_source == "bangumi" and norm_media_id and norm_media_id.lstrip("-").isdigit() and norm_bangumi is None:
            norm_bangumi = int(norm_media_id)
        elif norm_source == "anilist" and norm_media_id and norm_media_id.lstrip("-").isdigit() and norm_anilist is None:
            norm_anilist = int(norm_media_id)

        return {
            "media_source": norm_source,
            "media_id": norm_media_id,
            "raw_media_source": str(media_source).strip() if media_source else None,
            "tmdbid": norm_tmdb,
            "doubanid": norm_douban,
            "bangumiid": norm_bangumi,
            "anilistid": norm_anilist,
        }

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
        """按多源联合身份构造订阅查询条件，兼顾跨数据源 TMDB/豆瓣/Bangumi/AniList 主身份查重。"""
        values = cls._normalize_identity_values(
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )
        conditions = []
        if values["media_source"] and values["media_id"]:
            conditions.append(
                (cls.media_source == values["media_source"])
                & (cls.media_id == values["media_id"])
            )
            if values["raw_media_source"] and values["raw_media_source"] != values["media_source"]:
                conditions.append(
                    (cls.media_source == values["raw_media_source"])
                    & (cls.media_id == values["media_id"])
                )
        if values["tmdbid"] is not None:
            conditions.append(cls.tmdbid == values["tmdbid"])
            conditions.append(
                (cls.media_source == "themoviedb")
                & (cls.media_id == str(values["tmdbid"]))
            )
        if values["doubanid"]:
            conditions.append(cls.doubanid == values["doubanid"])
            conditions.append(
                (cls.media_source == "douban")
                & (cls.media_id == values["doubanid"])
            )
        if values["bangumiid"] is not None:
            conditions.append(cls.bangumiid == values["bangumiid"])
            conditions.append(
                (cls.media_source == "bangumi")
                & (cls.media_id == str(values["bangumiid"]))
            )
        if values["anilistid"] is not None:
            conditions.append(cls.anilistid == values["anilistid"])
            conditions.append(
                (cls.media_source == "anilist")
                & (cls.media_id == str(values["anilistid"]))
            )
        if not conditions:
            return None
        return or_(*conditions)

    @classmethod
    def _pick_non_conflicting_candidate(
            cls,
            records: list,
            *,
            media_source: Optional[str] = None,
            media_id: Optional[str] = None,
            tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None,
    ):
        """从联合身份命中的候选中过滤与显式传入源冲突的记录，返回首条匹配订阅。"""
        if not records:
            return None
        values = cls._normalize_identity_values(
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )
        for record in records:
            if (
                values["tmdbid"] is not None
                and getattr(record, "tmdbid", None) is not None
                and int(record.tmdbid) != values["tmdbid"]
            ):
                continue
            if (
                values["doubanid"]
                and getattr(record, "doubanid", None)
                and str(record.doubanid).strip() != values["doubanid"]
            ):
                continue
            if (
                values["bangumiid"] is not None
                and getattr(record, "bangumiid", None) is not None
                and int(record.bangumiid) != values["bangumiid"]
            ):
                continue
            if (
                values["anilistid"] is not None
                and getattr(record, "anilistid", None) is not None
                and int(record.anilistid) != values["anilistid"]
            ):
                continue
            rec_source = normalize_media_source(getattr(record, "media_source", None))
            rec_id = str(getattr(record, "media_id", "") or "").strip()
            if (
                values["media_source"]
                and values["media_id"]
                and rec_source == values["media_source"]
                and rec_id
                and rec_id != values["media_id"]
            ):
                continue
            return record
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
        """按媒体身份、类型、季号与剧集组查询已有订阅。"""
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
        return cls._pick_non_conflicting_candidate(
            query.all(),
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    @classmethod
    @async_db_query
    async def async_exists(
            cls, db: AsyncSession, tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None, bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None, media_source: Optional[str] = None,
            media_id: Optional[str] = None, season: Optional[int] = None,
            episode_group: Optional[str] = None, mtype: Optional[str] = None,
    ):
        """异步按媒体身份、类型、季号与剧集组查询已有订阅。"""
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
        return cls._pick_non_conflicting_candidate(
            list(result.scalars().all()),
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    @classmethod
    @db_query
    def exists_by_username(
            cls, db: Session, username: str, tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None, bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None, media_source: Optional[str] = None,
            media_id: Optional[str] = None, season: Optional[int] = None,
            episode_group: Optional[str] = None, mtype: Optional[str] = None,
    ):
        """按用户名、媒体身份、类型、季号与剧集组查询已有订阅。"""
        if not username:
            return None
        condition = cls._identity_condition(
            media_source, media_id, tmdbid, doubanid, bangumiid, anilistid
        )
        if condition is None:
            return None
        query = db.query(cls).filter(condition, cls.username == username)
        resolved_mtype = cls._normalize_media_type(mtype)
        if resolved_mtype:
            query = query.filter(cls.type == resolved_mtype)
        if season is not None:
            query = query.filter(cls.season == season)
        else:
            query = query.filter(cls.season.is_(None))
        query = query.filter(cls._episode_group_condition(episode_group))
        return cls._pick_non_conflicting_candidate(
            query.all(),
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    @classmethod
    @async_db_query
    async def async_exists_by_username(
            cls, db: AsyncSession, username: str, tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None, bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None, media_source: Optional[str] = None,
            media_id: Optional[str] = None, season: Optional[int] = None,
            episode_group: Optional[str] = None, mtype: Optional[str] = None,
    ):
        """异步按用户名、媒体身份、类型、季号与剧集组查询已有订阅。"""
        if not username:
            return None
        condition = cls._identity_condition(
            media_source, media_id, tmdbid, doubanid, bangumiid, anilistid
        )
        if condition is None:
            return None
        query = select(cls).filter(condition, cls.username == username)
        resolved_mtype = cls._normalize_media_type(mtype)
        if resolved_mtype:
            query = query.filter(cls.type == resolved_mtype)
        if season is not None:
            query = query.filter(cls.season == season)
        else:
            query = query.filter(cls.season.is_(None))
        query = query.filter(cls._episode_group_condition(episode_group))
        result = await db.execute(query)
        return cls._pick_non_conflicting_candidate(
            list(result.scalars().all()),
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    @classmethod
    @db_query
    def list_by_username(
            cls, db: Session, username: str, state: Optional[str] = None,
            mtype: Optional[str] = None,
    ):
        """按用户名查询订阅列表，支持按状态和媒体类型过滤。"""
        if not username:
            return []
        query = db.query(cls).filter(cls.username == username)
        if state:
            query = query.filter(cls.state.in_(state.split(',')))
        if mtype:
            query = query.filter(cls.type == mtype)
        return query.all()

    @classmethod
    @async_db_query
    async def async_list_by_username(
            cls, db: AsyncSession, username: str, state: Optional[str] = None,
            mtype: Optional[str] = None,
    ):
        """异步按用户名查询订阅列表，支持按状态和媒体类型过滤。"""
        if not username:
            return []
        query = select(cls).filter(cls.username == username)
        if state:
            query = query.filter(cls.state.in_(state.split(',')))
        if mtype:
            query = query.filter(cls.type == mtype)
        result = await db.execute(query)
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by_state(cls, db: Session, state: str):
        """按订阅状态（支持逗号分隔多状态）查询订阅列表。"""
        # 如果 state 为空或 None，返回所有订阅
        if not state:
            return db.query(cls).all()
        else:
            # 如果传入的状态不为空，拆分成多个状态
            return db.query(cls).filter(cls.state.in_(state.split(','))).all()

    @classmethod
    @async_db_query
    async def async_get_by_state(cls, db: AsyncSession, state: str):
        """异步按订阅状态（支持逗号分隔多状态）查询订阅列表。"""
        # 如果 state 为空或 None，返回所有订阅
        if not state:
            result = await db.execute(select(cls))
        else:
            # 如果传入的状态不为空，拆分成多个状态
            result = await db.execute(
                select(cls).filter(cls.state.in_(state.split(',')))
            )
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by_title(cls, db: Session, title: str, season: Optional[int] = None):
        """按标题与可选季号查询首条匹配订阅。"""
        if season is not None:
            return db.query(cls).filter(cls.name == title,
                                        cls.season == season).first()
        return db.query(cls).filter(cls.name == title).first()

    @classmethod
    @async_db_query
    async def async_get_by_title(cls, db: AsyncSession, title: str, season: Optional[int] = None):
        """异步按标题与可选季号查询首条匹配订阅。"""
        if season is not None:
            result = await db.execute(
                select(cls).filter(cls.name == title, cls.season == season)
            )
        else:
            result = await db.execute(
                select(cls).filter(cls.name == title)
            )
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_list_by_title(cls, db: AsyncSession, title: str, season: Optional[int] = None):
        """
        异步按标题查询候选订阅列表。
        """
        if season is not None:
            result = await db.execute(
                select(cls).filter(cls.name == title, cls.season == season)
            )
        else:
            result = await db.execute(
                select(cls).filter(cls.name == title)
            )
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by_tmdbid(cls, db: Session, tmdbid: int, season: Optional[int] = None):
        """按 TMDB ID 与可选季号查询订阅列表。"""
        if season is not None:
            return db.query(cls).filter(cls.tmdbid == tmdbid,
                                        cls.season == season).all()
        else:
            return db.query(cls).filter(cls.tmdbid == tmdbid).all()

    @classmethod
    @async_db_query
    async def async_get_by_tmdbid(cls, db: AsyncSession, tmdbid: int, season: Optional[int] = None):
        """异步按 TMDB ID 与可选季号查询订阅列表。"""
        if season is not None:
            result = await db.execute(
                select(cls).filter(cls.tmdbid == tmdbid, cls.season == season)
            )
        else:
            result = await db.execute(
                select(cls).filter(cls.tmdbid == tmdbid)
            )
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by_doubanid(cls, db: Session, doubanid: str):
        """按豆瓣 ID 查询首条匹配订阅。"""
        return db.query(cls).filter(cls.doubanid == doubanid).first()

    @classmethod
    @async_db_query
    async def async_get_by_doubanid(cls, db: AsyncSession, doubanid: str):
        """异步按豆瓣 ID 查询首条匹配订阅。"""
        result = await db.execute(
            select(cls).filter(cls.doubanid == doubanid)
        )
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_list_by_doubanid(cls, db: AsyncSession, doubanid: str):
        """
        异步按豆瓣 ID 查询候选订阅列表。
        """
        result = await db.execute(
            select(cls).filter(cls.doubanid == doubanid)
        )
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by_bangumiid(cls, db: Session, bangumiid: int):
        """按 Bangumi ID 查询首条匹配订阅。"""
        return db.query(cls).filter(cls.bangumiid == bangumiid).first()

    @classmethod
    @async_db_query
    async def async_get_by_bangumiid(cls, db: AsyncSession, bangumiid: int):
        """异步按 Bangumi ID 查询首条匹配订阅。"""
        result = await db.execute(
            select(cls).filter(cls.bangumiid == bangumiid)
        )
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_list_by_bangumiid(cls, db: AsyncSession, bangumiid: int):
        """
        异步按 Bangumi ID 查询候选订阅列表。
        """
        result = await db.execute(
            select(cls).filter(cls.bangumiid == bangumiid)
        )
        return result.scalars().all()

    @classmethod
    @async_db_query
    async def async_list_by_anilistid(cls, db: AsyncSession, anilistid: int):
        """异步按 AniList ID 查询候选订阅列表。"""
        result = await db.execute(
            select(cls).filter(cls.anilistid == anilistid)
        )
        return result.scalars().all()

    @classmethod
    @async_db_query
    async def async_list_by_media_identity(
            cls, db: AsyncSession, media_source: str, media_id: str,
    ):
        """异步按统一媒体身份查询候选订阅列表。"""
        result = await db.execute(
            select(cls).filter(
                cls.media_source == media_source,
                cls.media_id == str(media_id),
            )
        )
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by_mediaid(cls, db: Session, mediaid: str):
        """按自定义媒体 ID 查询首条匹配订阅。"""
        return db.query(cls).filter(cls.mediaid == mediaid).first()

    @classmethod
    @async_db_query
    async def async_get_by_mediaid(cls, db: AsyncSession, mediaid: str):
        """异步按自定义媒体 ID 查询首条匹配订阅。"""
        result = await db.execute(
            select(cls).filter(cls.mediaid == mediaid)
        )
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_list_by_mediaid(cls, db: AsyncSession, mediaid: str):
        """
        异步按自定义媒体 ID 查询候选订阅列表。
        """
        result = await db.execute(
            select(cls).filter(cls.mediaid == mediaid)
        )
        return result.scalars().all()

    @classmethod
    @db_query
    def get_by(
            cls, db: Session, type: str, season: Optional[str] = None,
            tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
            episode_group: Any = _UNSET,
    ):
        """
        根据条件查询订阅，显式提供 episode_group 时按剧集组精准隔离。
        """
        condition = cls._identity_condition(
            media_source, media_id, tmdbid, doubanid, bangumiid, anilistid
        )
        if condition is None:
            return None
        query = db.query(cls).filter(condition, cls.type == type)
        if season is not None:
            query = query.filter(cls.season == season)
        if episode_group is not _UNSET:
            query = query.filter(cls._episode_group_condition(episode_group))
        return cls._pick_non_conflicting_candidate(
            query.all(),
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    @classmethod
    @async_db_query
    async def async_get_by(
            cls, db: AsyncSession, type: str, season: Optional[str] = None,
            tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
            episode_group: Any = _UNSET,
    ):
        """
        异步根据条件查询订阅，显式提供 episode_group 时按剧集组精准隔离。
        """
        condition = cls._identity_condition(
            media_source, media_id, tmdbid, doubanid, bangumiid, anilistid
        )
        if condition is None:
            return None
        query = select(cls).filter(condition, cls.type == type)
        if season is not None:
            query = query.filter(cls.season == season)
        if episode_group is not _UNSET:
            query = query.filter(cls._episode_group_condition(episode_group))
        result = await db.execute(query)
        return cls._pick_non_conflicting_candidate(
            list(result.scalars().all()),
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
        )

    @classmethod
    @db_update
    def delete_by_tmdbid(cls, db: Session, tmdbid: int, season: Optional[int] = None):
        """按 TMDB ID 与可选季号在单事务内原子删除匹配订阅。"""
        stmt = sqlalchemy_delete(cls).where(cls.tmdbid == tmdbid)
        if season is not None:
            stmt = stmt.where(cls.season == season)
        db.execute(stmt)
        return True

    @classmethod
    @async_db_update
    async def async_delete_by_tmdbid(cls, db: AsyncSession, tmdbid: int, season: Optional[int] = None):
        """异步按 TMDB ID 与可选季号在单事务内原子删除匹配订阅。"""
        stmt = sqlalchemy_delete(cls).where(cls.tmdbid == tmdbid)
        if season is not None:
            stmt = stmt.where(cls.season == season)
        await db.execute(stmt)
        return True

    @classmethod
    @db_update
    def delete_by_doubanid(cls, db: Session, doubanid: str):
        """按豆瓣 ID 在单事务内原子删除匹配订阅。"""
        db.execute(sqlalchemy_delete(cls).where(cls.doubanid == doubanid))
        return True

    @classmethod
    @async_db_update
    async def async_delete_by_doubanid(cls, db: AsyncSession, doubanid: str):
        """异步按豆瓣 ID 在单事务内原子删除匹配订阅。"""
        await db.execute(sqlalchemy_delete(cls).where(cls.doubanid == doubanid))
        return True

    @classmethod
    @db_update
    def delete_by_mediaid(cls, db: Session, mediaid: str):
        """按自定义媒体 ID 在单事务内原子删除匹配订阅。"""
        db.execute(sqlalchemy_delete(cls).where(cls.mediaid == mediaid))
        return True

    @classmethod
    @async_db_update
    async def async_delete_by_mediaid(cls, db: AsyncSession, mediaid: str):
        """异步按自定义媒体 ID 在单事务内原子删除匹配订阅。"""
        await db.execute(sqlalchemy_delete(cls).where(cls.mediaid == mediaid))
        return True

    @classmethod
    @db_query
    def list_by_type(cls, db: Session, mtype: str, days: int):
        """按媒体类型查询近指定天内创建的订阅列表。"""
        return db.query(cls) \
            .filter(cls.type == mtype,
                    cls.date >= time.strftime("%Y-%m-%d %H:%M:%S",
                                              time.localtime(time.time() - 86400 * int(days)))
                    ).all()

    @classmethod
    @async_db_query
    async def async_list_by_type(cls, db: AsyncSession, mtype: str, days: int):
        """异步按媒体类型查询近指定天内创建的订阅列表。"""
        result = await db.execute(
            select(cls).filter(
                cls.type == mtype,
                cls.date >= time.strftime("%Y-%m-%d %H:%M:%S",
                                          time.localtime(time.time() - 86400 * int(days)))
            )
        )
        return result.scalars().all()

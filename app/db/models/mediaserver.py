from datetime import datetime
from typing import Optional, List

from sqlalchemy import Column, Integer, String, JSON, Index, or_
from sqlalchemy import select
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app.db import db_query, db_update, get_id_column, async_db_query, Base


class MediaServerItem(Base):
    """
    媒体服务器媒体条目表
    """
    id = get_id_column()
    # 服务器类型
    server = Column(String)
    # 媒体库ID
    library = Column(String)
    # ID
    item_id = Column(String, index=True)
    # 类型
    item_type = Column(String)
    # 标题
    title = Column(String, index=True)
    # 原标题
    original_title = Column(String)
    # 年份
    year = Column(String)
    # TMDBID
    tmdbid = Column(Integer)
    # IMDBID
    imdbid = Column(String, index=True)
    # TVDBID
    tvdbid = Column(String, index=True)
    # 路径
    path = Column(String)
    # 季集
    seasoninfo = Column(JSON, default=dict)
    # 备注
    note = Column(JSON)
    # 同步时间
    lst_mod_date = Column(String, default=datetime.now().strftime("%Y-%m-%d %H:%M:%S"))

    __table_args__ = (
        Index('ux_mediaserveritem_server_item_id', 'server', 'item_id', unique=True),
        Index('ix_mediaserveritem_tmdbid_item_type', 'tmdbid', 'item_type'),
    )

    @classmethod
    @db_query
    def get_by_itemid(cls, db: Session, item_id: str):
        return db.query(cls).filter(cls.item_id == item_id).first()

    @classmethod
    @db_query
    def get_by_server_itemid(cls, db: Session, server: str, item_id: str):
        return db.query(cls).filter(cls.server == server,
                                    cls.item_id == item_id).first()

    @classmethod
    @db_update
    def empty(cls, db: Session, server: Optional[str] = None):
        if server is None:
            db.query(cls).delete(synchronize_session=False)
        else:
            db.query(cls).filter(cls.server == server).delete(synchronize_session=False)

    @classmethod
    @db_update
    def delete_stale(cls, db: Session, server: str, sync_time: str):
        return db.query(cls).filter(cls.server == server,
                                    or_(cls.lst_mod_date.is_(None),
                                        cls.lst_mod_date != sync_time)).delete(synchronize_session=False)

    @classmethod
    @db_update
    def delete_excluded_servers(cls, db: Session, servers: List[str]):
        if not servers:
            return db.query(cls).delete(synchronize_session=False)
        return db.query(cls).filter(or_(cls.server.is_(None),
                                        ~cls.server.in_(servers))).delete(synchronize_session=False)

    @classmethod
    @db_query
    def list_by_tmdbid(
        cls,
        db: Session,
        tmdbid: int,
        mtype: str,
        server: Optional[str] = None,
    ) -> List["MediaServerItem"]:
        """按 TMDB ID、媒体类型及可选服务器名称查询全部匹配缓存条目。"""
        query = db.query(cls).filter(cls.tmdbid == tmdbid, cls.item_type == mtype)
        if server:
            query = query.filter(cls.server == server)
        return query.all()

    @classmethod
    @db_query
    def exist_by_tmdbid(
        cls,
        db: Session,
        tmdbid: int,
        mtype: str,
        server: Optional[str] = None,
    ):
        query = db.query(cls).filter(cls.tmdbid == tmdbid, cls.item_type == mtype)
        if server:
            query = query.filter(cls.server == server)
        return query.first()

    @classmethod
    @db_query
    def list_by_title(
        cls,
        db: Session,
        title: str,
        mtype: Optional[str],
        year: Optional[str],
        server: Optional[str] = None,
    ) -> List["MediaServerItem"]:
        """按标题、可选类型、年份及服务器名称查询全部匹配缓存条目。"""
        query = db.query(cls).filter(cls.title == title)
        if mtype:
            query = query.filter(cls.item_type == mtype)
        if year:
            query = query.filter(cls.year == str(year))
        if server:
            query = query.filter(cls.server == server)
        return query.all()

    @classmethod
    @db_query
    def exists_by_title(
        cls,
        db: Session,
        title: str,
        mtype: str,
        year: str,
        server: Optional[str] = None,
    ):
        query = db.query(cls).filter(cls.title == title)
        if mtype:
            query = query.filter(cls.item_type == mtype)
        if year:
            query = query.filter(cls.year == str(year))
        if server:
            query = query.filter(cls.server == server)
        return query.first()

    @classmethod
    @async_db_query
    async def async_get_by_itemid(cls, db: AsyncSession, item_id: str):
        result = await db.execute(select(cls).filter(cls.item_id == item_id).limit(1))
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_get_by_server_itemid(cls, db: AsyncSession, server: str, item_id: str):
        result = await db.execute(
            select(cls).filter(cls.server == server, cls.item_id == item_id).limit(1)
        )
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_list_by_tmdbid(
        cls,
        db: AsyncSession,
        tmdbid: int,
        mtype: str,
        server: Optional[str] = None,
    ) -> List["MediaServerItem"]:
        """异步按 TMDB ID、媒体类型及可选服务器名称查询全部匹配缓存条目。"""
        stmt = select(cls).filter(cls.tmdbid == tmdbid, cls.item_type == mtype)
        if server:
            stmt = stmt.filter(cls.server == server)
        result = await db.execute(stmt)
        return list(result.scalars().all())

    @classmethod
    @async_db_query
    async def async_exist_by_tmdbid(
        cls,
        db: AsyncSession,
        tmdbid: int,
        mtype: str,
        server: Optional[str] = None,
    ):
        stmt = select(cls).filter(cls.tmdbid == tmdbid, cls.item_type == mtype)
        if server:
            stmt = stmt.filter(cls.server == server)
        result = await db.execute(stmt.limit(1))
        return result.scalars().first()

    @classmethod
    @async_db_query
    async def async_list_by_title(
        cls,
        db: AsyncSession,
        title: str,
        mtype: Optional[str],
        year: Optional[str],
        server: Optional[str] = None,
    ) -> List["MediaServerItem"]:
        """异步按标题、可选类型、年份及服务器名称查询全部匹配缓存条目。"""
        stmt = select(cls).filter(cls.title == title)
        if mtype:
            stmt = stmt.filter(cls.item_type == mtype)
        if year:
            stmt = stmt.filter(cls.year == str(year))
        if server:
            stmt = stmt.filter(cls.server == server)
        result = await db.execute(stmt)
        return list(result.scalars().all())

    @classmethod
    @async_db_query
    async def async_exists_by_title(
        cls,
        db: AsyncSession,
        title: str,
        mtype: str,
        year: str,
        server: Optional[str] = None,
    ):
        stmt = select(cls).filter(cls.title == title)
        if mtype:
            stmt = stmt.filter(cls.item_type == mtype)
        if year:
            stmt = stmt.filter(cls.year == str(year))
        if server:
            stmt = stmt.filter(cls.server == server)
        result = await db.execute(stmt.limit(1))
        return result.scalars().first()

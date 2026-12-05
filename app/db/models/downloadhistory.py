import time
from typing import List, Optional

from sqlalchemy import Column, Integer, String, JSON, Index, exists, select, func, or_
from sqlalchemy.ext.asyncio import AsyncSession
from sqlalchemy.orm import Session

from app.db import db_query, db_update, get_id_column, Base, async_db_query
from app.utils.media import normalize_media_source


def _title_like(column, title: str):
    """构造跨数据库大小写不敏感的标题匹配条件。"""
    return column.ilike(f"%{title}%")


def _normalize_download_hash(download_hash: Optional[str]) -> Optional[str]:
    """将下载任务 InfoHash 归一化为小写字符串。"""
    if download_hash is None:
        return None
    normalized = str(download_hash).strip().lower()
    return normalized or None


def _hash_lookup_variants(download_hash: Optional[str]) -> List[str]:
    """返回兼容历史大小写入库的 InfoHash 查询变体列表。"""
    if not download_hash:
        return []
    raw = str(download_hash).strip()
    if not raw:
        return []
    return list(dict.fromkeys((raw, raw.lower(), raw.upper())))


def _sanitize_page_params(page: Optional[int], count: Optional[int]) -> tuple[int, int]:
    """规范化分页参数，防止非正数页码导致负 offset 报错。"""
    safe_page = max(int(page) if page is not None else 1, 1)
    safe_count = max(int(count) if count is not None else 30, 1)
    return safe_page, safe_count


class DownloadHistory(Base):
    """
    下载历史记录
    """

    id = get_id_column()
    # 保存路径
    path = Column(String, nullable=False, index=True)
    # 类型 电影/电视剧
    type = Column(String, nullable=False)
    # 标题
    title = Column(String, nullable=False)
    # 年份
    year = Column(String)
    tmdbid = Column(Integer, index=True)
    imdbid = Column(String)
    tvdbid = Column(Integer)
    doubanid = Column(String)
    bangumiid = Column(Integer, index=True)
    anilistid = Column(Integer, index=True)
    media_source = Column(String, index=True)
    media_id = Column(String, index=True)
    # Sxx
    seasons = Column(String)
    # Exx
    episodes = Column(String)
    # 背景图
    image = Column(String)
    # 海报
    poster = Column(String)
    # 下载器
    downloader = Column(String)
    # 下载任务Hash
    download_hash = Column(String)
    # 种子名称
    torrent_name = Column(String)
    # 种子描述
    torrent_description = Column(String)
    # 种子站点
    torrent_site = Column(String)
    # 下载用户
    userid = Column(String)
    # 下载用户名/插件名
    username = Column(String)
    # 下载渠道
    channel = Column(String)
    # 创建时间
    date = Column(String)
    # 附加信息
    note = Column(JSON)
    # 多版本订阅关联及下载时完整设置快照
    subscribe_id = Column(Integer, nullable=True, index=True)
    version_rule_id = Column(String, nullable=True, index=True)
    version_settings = Column(JSON, nullable=True)
    # 自定义媒体类别
    media_category = Column(String)
    # 剧集组
    episode_group = Column(String)
    # 自定义识别词（用于整理时应用）
    custom_words = Column(String)

    __table_args__ = (
        Index('ix_downloadhistory_download_hash_date', 'download_hash', 'date'),
        Index('ix_downloadhistory_date_id', 'date', 'id'),
        Index('ix_downloadhistory_media_identity', 'media_source', 'media_id'),
    )

    @classmethod
    @db_query
    def get_by_hash(cls, db: Session, download_hash: str):
        variants = _hash_lookup_variants(download_hash)
        if not variants:
            return None
        return (
            db.query(DownloadHistory)
            .filter(DownloadHistory.download_hash.in_(variants))
            .order_by(DownloadHistory.date.desc(), DownloadHistory.id.desc())
            .first()
        )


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
    @db_query
    def list_by_subscribe(
        cls,
        db: Session,
        subscribe_id: int,
        mtype: Optional[str] = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
    ):
        """
        按订阅 ID 查询其下载历史，并支持可选媒体类型与多源媒体身份过滤。

        当提供媒体类型或任意媒体身份 ID 时，拦截因存量 SQLite 主键复用混入的其他作品记录。
        """
        query = db.query(DownloadHistory).filter(
            DownloadHistory.subscribe_id == subscribe_id
        )
        resolved_mtype = cls._normalize_media_type(mtype)
        if resolved_mtype:
            query = query.filter(DownloadHistory.type == resolved_mtype)

        identity_filters = []
        norm_media_source = str(media_source).strip() if media_source else None
        norm_media_id = (
            str(media_id).strip()
            if media_id is not None and str(media_id).strip() not in ("", "0")
            else None
        )
        if norm_media_source and norm_media_id:
            identity_filters.append(
                (DownloadHistory.media_source == norm_media_source)
                & (DownloadHistory.media_id == norm_media_id)
            )
        if tmdbid is not None and not isinstance(tmdbid, bool) and int(tmdbid) != 0:
            identity_filters.append(DownloadHistory.tmdbid == int(tmdbid))
        norm_doubanid = str(doubanid).strip() if doubanid else None
        if norm_doubanid and norm_doubanid != "0":
            identity_filters.append(DownloadHistory.doubanid == norm_doubanid)
        if bangumiid is not None and not isinstance(bangumiid, bool) and int(bangumiid) != 0:
            identity_filters.append(DownloadHistory.bangumiid == int(bangumiid))
        if anilistid is not None and not isinstance(anilistid, bool) and int(anilistid) != 0:
            identity_filters.append(DownloadHistory.anilistid == int(anilistid))

        if identity_filters:
            query = query.filter(or_(*identity_filters))

        records = query.all()
        if not identity_filters:
            return records

        # 剔除与传入其它明确身份源显式冲突的记录，避免跨源碰撞
        filtered = []
        for record in records:
            if (
                norm_media_source
                and norm_media_id
                and record.media_source == norm_media_source
                and record.media_id
                and str(record.media_id).strip() != norm_media_id
            ):
                continue
            if (
                tmdbid is not None
                and not isinstance(tmdbid, bool)
                and int(tmdbid) != 0
                and record.tmdbid
                and int(record.tmdbid) != int(tmdbid)
            ):
                continue
            if (
                norm_doubanid
                and norm_doubanid != "0"
                and record.doubanid
                and str(record.doubanid).strip() != norm_doubanid
            ):
                continue
            if (
                bangumiid is not None
                and not isinstance(bangumiid, bool)
                and int(bangumiid) != 0
                and record.bangumiid
                and int(record.bangumiid) != int(bangumiid)
            ):
                continue
            if (
                anilistid is not None
                and not isinstance(anilistid, bool)
                and int(anilistid) != 0
                and record.anilistid
                and int(record.anilistid) != int(anilistid)
            ):
                continue
            filtered.append(record)
        return filtered
    @classmethod
    @db_query
    def get_by_hashes(cls, db: Session, download_hashes: List[str]):
        """
        批量查询多个下载任务的最新历史记录（大小写不敏感兼容历史记录），避免在上层形成 N+1 查询。
        """
        ordered_lower_hashes: List[str] = []
        seen_lower: set[str] = set()
        query_variants: List[str] = []
        seen_variants: set[str] = set()
        for download_hash in download_hashes or []:
            lowered = _normalize_download_hash(download_hash)
            if not lowered or lowered in seen_lower:
                continue
            seen_lower.add(lowered)
            ordered_lower_hashes.append(lowered)
            for variant in _hash_lookup_variants(download_hash):
                if variant not in seen_variants:
                    seen_variants.add(variant)
                    query_variants.append(variant)

        if not ordered_lower_hashes:
            return []

        histories = (
            db.query(DownloadHistory)
            .filter(DownloadHistory.download_hash.in_(query_variants))
            .order_by(DownloadHistory.date.desc(), DownloadHistory.id.desc())
            .all()
        )
        latest_histories = {}
        for history in histories:
            lowered = _normalize_download_hash(history.download_hash)
            if lowered and lowered not in latest_histories:
                latest_histories[lowered] = history

        return [
            latest_histories[lowered]
            for lowered in ordered_lower_hashes
            if lowered in latest_histories
        ]

    @classmethod
    @db_query
    def get_by_mediaid(
            cls, db: Session, tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None, bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None, media_source: Optional[str] = None,
            media_id: Optional[str] = None,
    ):
        """按多源联合身份查询下载历史，兼容存量仅写专用 ID（media_source 为空）的历史记录。"""
        raw_media_source = str(media_source).strip() if media_source else None
        norm_media_source = normalize_media_source(media_source) if media_source else None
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

        if norm_media_source == "themoviedb" and norm_media_id and norm_media_id.lstrip("-").isdigit() and norm_tmdb is None:
            norm_tmdb = int(norm_media_id)
        elif norm_media_source == "douban" and norm_media_id and norm_douban is None:
            norm_douban = norm_media_id
        elif norm_media_source == "bangumi" and norm_media_id and norm_media_id.lstrip("-").isdigit() and norm_bangumi is None:
            norm_bangumi = int(norm_media_id)
        elif norm_media_source == "anilist" and norm_media_id and norm_media_id.lstrip("-").isdigit() and norm_anilist is None:
            norm_anilist = int(norm_media_id)

        identity_filters = []
        if norm_media_source and norm_media_id:
            identity_filters.append(
                (DownloadHistory.media_source == norm_media_source)
                & (DownloadHistory.media_id == norm_media_id)
            )
            if raw_media_source and raw_media_source != norm_media_source:
                identity_filters.append(
                    (DownloadHistory.media_source == raw_media_source)
                    & (DownloadHistory.media_id == norm_media_id)
                )
        if norm_tmdb is not None:
            identity_filters.append(DownloadHistory.tmdbid == norm_tmdb)
        if norm_douban:
            identity_filters.append(DownloadHistory.doubanid == norm_douban)
        if norm_bangumi is not None:
            identity_filters.append(DownloadHistory.bangumiid == norm_bangumi)
        if norm_anilist is not None:
            identity_filters.append(DownloadHistory.anilistid == norm_anilist)

        if not identity_filters:
            return []

        records = db.query(DownloadHistory).filter(or_(*identity_filters)).all()
        filtered = []
        for record in records:
            rec_source = normalize_media_source(record.media_source) if record.media_source else None
            if (
                norm_media_source
                and norm_media_id
                and rec_source == norm_media_source
                and record.media_id
                and str(record.media_id).strip() != norm_media_id
            ):
                continue
            if norm_tmdb is not None and record.tmdbid and int(record.tmdbid) != norm_tmdb:
                continue
            if norm_douban and record.doubanid and str(record.doubanid).strip() != norm_douban:
                continue
            if norm_bangumi is not None and record.bangumiid and int(record.bangumiid) != norm_bangumi:
                continue
            if norm_anilist is not None and record.anilistid and int(record.anilistid) != norm_anilist:
                continue
            filtered.append(record)
        return filtered

    @classmethod
    @db_query
    def list_by_page(
        cls, db: Session, page: Optional[int] = 1, count: Optional[int] = 30
    ):
        safe_page, safe_count = _sanitize_page_params(page, count)
        return (
            db.query(DownloadHistory)
            .order_by(DownloadHistory.date.desc(), DownloadHistory.id.desc())
            .offset((safe_page - 1) * safe_count)
            .limit(safe_count)
            .all()
        )

    @classmethod
    @async_db_query
    async def async_list_by_page(
        cls, db: AsyncSession, page: Optional[int] = 1, count: Optional[int] = 30
    ):
        safe_page, safe_count = _sanitize_page_params(page, count)
        result = await db.execute(
            select(cls)
            .order_by(cls.date.desc(), cls.id.desc())
            .offset((safe_page - 1) * safe_count)
            .limit(safe_count)
        )
        return result.scalars().all()

    @classmethod
    @async_db_query
    async def async_list_by_title(
        cls,
        db: AsyncSession,
        title: str,
        page: Optional[int] = 1,
        count: Optional[int] = 30,
    ):
        safe_page, safe_count = _sanitize_page_params(page, count)
        query = (
            select(cls).filter(_title_like(cls.title, title)).order_by(cls.date.desc())
        )
        query = query.offset((safe_page - 1) * safe_count).limit(safe_count)
        result = await db.execute(query)
        return result.scalars().all()

    @classmethod
    @async_db_query
    async def async_count(cls, db: AsyncSession):
        result = await db.execute(select(func.count(cls.id)))
        return result.scalar()

    @classmethod
    @async_db_query
    async def async_count_by_title(cls, db: AsyncSession, title: str):
        result = await db.execute(
            select(func.count(cls.id)).filter(_title_like(cls.title, title))
        )
        return result.scalar()

    @classmethod
    @db_query
    def get_by_path(cls, db: Session, path: str):
        return db.query(DownloadHistory).filter(DownloadHistory.path == path).first()

    @classmethod
    @db_query
    def get_last_by(
        cls,
        db: Session,
        mtype: Optional[str] = None,
        title: Optional[str] = None,
        year: Optional[str] = None,
        season: Optional[str] = None,
        episode: Optional[str] = None,
        tmdbid: Optional[int] = None,
    ):
        """
        据tmdbid、season、season_episode查询下载记录
        tmdbid + mtype 或 title + year
        """
        # TMDBID + 类型
        if tmdbid and mtype:
            # 电视剧某季某集
            if season is not None and episode:
                return (
                    db.query(DownloadHistory)
                    .filter(
                        DownloadHistory.tmdbid == tmdbid,
                        DownloadHistory.type == mtype,
                        DownloadHistory.seasons == season,
                        DownloadHistory.episodes == episode,
                    )
                    .order_by(DownloadHistory.id.desc())
                    .all()
                )
            # 电视剧某季
            elif season is not None:
                return (
                    db.query(DownloadHistory)
                    .filter(
                        DownloadHistory.tmdbid == tmdbid,
                        DownloadHistory.type == mtype,
                        DownloadHistory.seasons == season,
                    )
                    .order_by(DownloadHistory.id.desc())
                    .all()
                )
            else:
                # 电视剧所有季集/电影
                return (
                    db.query(DownloadHistory)
                    .filter(
                        DownloadHistory.tmdbid == tmdbid, DownloadHistory.type == mtype
                    )
                    .order_by(DownloadHistory.id.desc())
                    .all()
                )
        # 标题 + 年份
        elif title and year:
            # 电视剧某季某集
            if season is not None and episode:
                return (
                    db.query(DownloadHistory)
                    .filter(
                        DownloadHistory.title == title,
                        DownloadHistory.year == year,
                        DownloadHistory.seasons == season,
                        DownloadHistory.episodes == episode,
                    )
                    .order_by(DownloadHistory.id.desc())
                    .all()
                )
            # 电视剧某季
            elif season is not None:
                return (
                    db.query(DownloadHistory)
                    .filter(
                        DownloadHistory.title == title,
                        DownloadHistory.year == year,
                        DownloadHistory.seasons == season,
                    )
                    .order_by(DownloadHistory.id.desc())
                    .all()
                )
            else:
                # 电视剧所有季集/电影
                return (
                    db.query(DownloadHistory)
                    .filter(
                        DownloadHistory.title == title, DownloadHistory.year == year
                    )
                    .order_by(DownloadHistory.id.desc())
                    .all()
                )

        return []

    @classmethod
    @db_query
    def list_by_user_date(cls, db: Session, date: str, username: Optional[str] = None):
        """
        查询某用户某时间之后的下载历史
        """
        if username:
            return (
                db.query(DownloadHistory)
                .filter(
                    DownloadHistory.date < date, DownloadHistory.username == username
                )
                .order_by(DownloadHistory.id.desc())
                .all()
            )
        else:
            return (
                db.query(DownloadHistory)
                .filter(DownloadHistory.date < date)
                .order_by(DownloadHistory.id.desc())
                .all()
            )

    @classmethod
    @db_query
    def list_by_date(
        cls,
        db: Session,
        date: str,
        type: str,
        tmdbid: str,
        seasons: Optional[str] = None,
    ):
        """
        查询某时间之后的下载历史
        """
        if seasons:
            return (
                db.query(DownloadHistory)
                .filter(
                    DownloadHistory.date > date,
                    DownloadHistory.type == type,
                    DownloadHistory.tmdbid == tmdbid,
                    DownloadHistory.seasons == seasons,
                )
                .order_by(DownloadHistory.id.desc())
                .all()
            )
        else:
            return (
                db.query(DownloadHistory)
                .filter(
                    DownloadHistory.date > date,
                    DownloadHistory.type == type,
                    DownloadHistory.tmdbid == tmdbid,
                )
                .order_by(DownloadHistory.id.desc())
                .all()
            )

    @classmethod
    @db_query
    def list_by_type(cls, db: Session, mtype: str, days: int):
        return (
            db.query(DownloadHistory)
            .filter(
                DownloadHistory.type == mtype,
                DownloadHistory.date
                >= time.strftime(
                    "%Y-%m-%d %H:%M:%S", time.localtime(time.time() - 86400 * int(days))
                ),
            )
            .all()
        )

    @classmethod
    @db_update
    def delete_before(
        cls,
        db: Session,
        before_time: str,
        limit: Optional[int] = 500,
    ) -> int:
        """
        分批删除指定时间之前的下载历史，按 ``(date, id)`` 排序以对齐联合索引。
        """
        ids = [
            row[0]
            for row in db.query(cls.id)
            .filter(cls.date < before_time)
            .order_by(cls.date.asc(), cls.id.asc())
            .limit(limit)
            .all()
        ]
        if not ids:
            return 0
        return (
            db.query(cls)
            .filter(cls.id.in_(ids))
            .delete(synchronize_session=False)
        )


class DownloadFiles(Base):
    """
    下载文件记录
    """

    id = get_id_column()
    # 下载器
    downloader = Column(String)
    # 下载任务Hash
    download_hash = Column(String)
    # 完整路径
    fullpath = Column(String)
    # 保存路径
    savepath = Column(String, index=True)
    # 文件相对路径/名称
    filepath = Column(String)
    # 种子名称
    torrentname = Column(String)
    # 状态 0-已删除 1-正常
    state = Column(Integer, nullable=False, default=1)

    __table_args__ = (
        Index('ix_downloadfiles_download_hash_state', 'download_hash', 'state'),
        Index('ix_downloadfiles_fullpath_id', 'fullpath', 'id'),
    )

    @classmethod
    @db_query
    def get_by_hash(cls, db: Session, download_hash: str, state: Optional[int] = None):
        variants = _hash_lookup_variants(download_hash)
        if not variants:
            return []
        if state is not None:
            return (
                db.query(cls)
                .filter(cls.download_hash.in_(variants), cls.state == state)
                .all()
            )
        return db.query(cls).filter(cls.download_hash.in_(variants)).all()

    @classmethod
    @db_query
    def get_by_fullpath(cls, db: Session, fullpath: str, all_files: bool = False):
        if not all_files:
            return (
                db.query(cls)
                .filter(cls.fullpath == fullpath)
                .order_by(cls.id.desc())
                .first()
            )
        else:
            return (
                db.query(cls)
                .filter(cls.fullpath == fullpath)
                .order_by(cls.id.desc())
                .all()
            )

    @classmethod
    @db_query
    def get_by_savepath(cls, db: Session, savepath: str):
        return db.query(cls).filter(cls.savepath == savepath).all()

    @classmethod
    @db_update
    def delete_by_fullpath(cls, db: Session, fullpath: str):
        db.query(cls).filter(cls.fullpath == fullpath, cls.state == 1).update(
            {"state": 0}
        )

    @classmethod
    @db_update
    def delete_orphans(
        cls,
        db: Session,
        limit: Optional[int] = 500,
    ) -> int:
        """
        分批删除已找不到父下载历史的文件记录。

        downloadfiles 没有时间字段，无法安全地按时间直接裁剪，
        因此使用 ``NOT EXISTS`` 反连接只清理明确失去父记录的孤儿数据。
        """
        parent_exists = exists(
            select(DownloadHistory.id).where(
                func.lower(DownloadHistory.download_hash) == func.lower(cls.download_hash)
            )
        )
        ids = [
            row[0]
            for row in db.query(cls.id)
            .filter(~parent_exists)
            .order_by(cls.id.asc())
            .limit(limit)
            .all()
        ]
        if not ids:
            return 0
        return (
            db.query(cls)
            .filter(cls.id.in_(ids))
            .delete(synchronize_session=False)
        )

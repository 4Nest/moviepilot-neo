from contextlib import contextmanager
import re
from typing import Dict, Iterator, List, Optional, Set

from sqlalchemy.orm import Session

from app.db import DbOper, ScopedSession
from app.db.models.downloadhistory import (
    DownloadHistory,
    DownloadFiles,
    _hash_lookup_variants,
    _normalize_download_hash,
)
from app.utils.string import StringUtils

_EPISODE_TOKEN_RE = re.compile(r"E?(\d+)(?:\s*-\s*E?(\d+))?", re.IGNORECASE)


def _parse_episode_numbers(episodes_text: Optional[str]) -> Optional[Set[int]]:
    """解析下载历史中的 episodes 文本为集号集合；无法解析时返回 None。"""
    if not episodes_text or not str(episodes_text).strip():
        return set()
    parsed: Set[int] = set()
    parts = [part.strip() for part in re.split(r"[,，\s]+", str(episodes_text)) if part.strip()]
    if not parts:
        return set()
    for part in parts:
        match = _EPISODE_TOKEN_RE.fullmatch(part)
        if not match:
            return None
        start = int(match.group(1))
        end = int(match.group(2)) if match.group(2) is not None else start
        if end < start or end - start > 3000:
            return None
        parsed.update(range(start, end + 1))
    return parsed


def _merge_episodes_text(existing_text: Optional[str], new_text: Optional[str]) -> Optional[str]:
    """合并同一任务追加选集时的 episodes 描述，避免覆盖先前已选集号。"""
    if not existing_text or not str(existing_text).strip():
        return new_text
    if not new_text or not str(new_text).strip():
        return existing_text
    old_eps = _parse_episode_numbers(existing_text)
    new_eps = _parse_episode_numbers(new_text)
    if old_eps is not None and new_eps is not None:
        merged = sorted(old_eps | new_eps)
        return StringUtils.format_ep(merged) if merged else existing_text
    parts: List[str] = []
    for text in (str(existing_text).strip(), str(new_text).strip()):
        for piece in re.split(r"[,，]+", text):
            cleaned = piece.strip()
            if cleaned and cleaned not in parts:
                parts.append(cleaned)
    return ",".join(parts) if parts else existing_text


class DownloadHistoryOper(DbOper):
    """
    下载历史管理
    """

    def get_by_path(self, path: str) -> DownloadHistory:
        """
        按路径查询下载记录
        :param path: 数据key
        """
        return DownloadHistory.get_by_path(self._db, path)

    def get_by_hash(self, download_hash: str) -> DownloadHistory:
        """
        按Hash查询下载记录
        :param download_hash: 数据key
        """
        return DownloadHistory.get_by_hash(self._db, download_hash)

    def list_by_subscribe(
        self,
        subscribe_id: int,
        mtype: Optional[str] = None,
        tmdbid: Optional[int] = None,
        doubanid: Optional[str] = None,
        bangumiid: Optional[int] = None,
        anilistid: Optional[int] = None,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
    ) -> List[DownloadHistory]:
        """
        按订阅 ID 查询其下载历史，支持可选媒体类型与多源媒体身份过滤。

        :param subscribe_id: 订阅 ID
        :param mtype: 可选媒体类型（电影/电视剧）
        :param tmdbid: 可选 TMDB ID
        :param doubanid: 可选豆瓣 ID
        :param bangumiid: 可选 Bangumi ID
        :param anilistid: 可选 AniList ID
        :param media_source: 可选统一媒体数据源
        :param media_id: 可选统一数据源原生 ID
        :return: 匹配的下载历史列表
        """
        return DownloadHistory.list_by_subscribe(
            self._db,
            subscribe_id,
            mtype=mtype,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
            media_source=media_source,
            media_id=media_id,
        )

    def get_by_hashes(self, download_hashes: List[str]) -> Dict[str, DownloadHistory]:
        """
        批量按 Hash 查询下载记录，并返回以 Hash 为键的映射（兼容大小写索引）。
        """
        histories = DownloadHistory.get_by_hashes(self._db, download_hashes)
        by_lower: Dict[str, DownloadHistory] = {}
        result: Dict[str, DownloadHistory] = {}
        for history in histories:
            if history and history.download_hash:
                result[history.download_hash] = history
                by_lower[history.download_hash.strip().lower()] = history
        for req_hash in download_hashes or []:
            if not req_hash:
                continue
            matched = by_lower.get(str(req_hash).strip().lower())
            if matched is not None:
                result[req_hash] = matched
        return result

    def get_by_mediaid(
            self, tmdbid: Optional[int] = None, doubanid: Optional[str] = None,
            bangumiid: Optional[int] = None, anilistid: Optional[int] = None,
            media_source: Optional[str] = None, media_id: Optional[str] = None,
    ) -> List[DownloadHistory]:
        """
        按媒体ID查询下载记录
        :param tmdbid: tmdbid
        :param doubanid: doubanid
        :param bangumiid: Bangumi ID
        :param anilistid: AniList ID
        :param media_source: 媒体数据源
        :param media_id: 数据源原生 ID
        """
        return DownloadHistory.get_by_mediaid(
            self._db,
            tmdbid=tmdbid,
            doubanid=doubanid,
            bangumiid=bangumiid,
            anilistid=anilistid,
            media_source=media_source,
            media_id=media_id,
        )

    @contextmanager
    def _write_session(self) -> Iterator[Session]:
        """复用外部注入的会话；无参构造（self._db 为 None）时按 @db_update 约定自动借用并关闭 ScopedSession。"""
        db = self._db
        close_db = False
        if db is None:
            db = ScopedSession()
            close_db = True
        try:
            yield db
            db.commit()
        except Exception:
            db.rollback()
            raise
        finally:
            if close_db:
                db.close()

    def _upsert_history_in_session(self, db: Session, kwargs: dict) -> DownloadHistory:
        """在当前会话内写入或合并同 Hash 下载历史（不主动提交）。"""
        payload = dict(kwargs)
        norm_hash = _normalize_download_hash(payload.get("download_hash"))
        if norm_hash:
            payload["download_hash"] = norm_hash
            variants = _hash_lookup_variants(norm_hash)
            existing = (
                db.query(DownloadHistory)
                .filter(DownloadHistory.download_hash.in_(variants))
                .order_by(DownloadHistory.date.desc(), DownloadHistory.id.desc())
                .first()
            )
            if existing is not None:
                merged_episodes = _merge_episodes_text(existing.episodes, payload.get("episodes"))
                existing.download_hash = norm_hash
                if merged_episodes is not None:
                    existing.episodes = merged_episodes
                for field_name, value in payload.items():
                    if field_name in ("download_hash", "episodes", "id"):
                        continue
                    if value is not None and hasattr(existing, field_name):
                        setattr(existing, field_name, value)
                return existing
        record = DownloadHistory(**payload)
        db.add(record)
        return record

    def _upsert_files_in_session(self, db: Session, file_items: List[dict]) -> None:
        """在当前会话内按 (download_hash, filepath) 去重写入下载文件记录（不主动提交）。"""
        if not file_items:
            return
        normalized_items: List[dict] = []
        hashes_to_query: List[str] = []
        seen_variants: Set[str] = set()
        for raw_item in file_items:
            item = dict(raw_item)
            norm_hash = _normalize_download_hash(item.get("download_hash"))
            if norm_hash:
                item["download_hash"] = norm_hash
                for variant in _hash_lookup_variants(norm_hash):
                    if variant not in seen_variants:
                        seen_variants.add(variant)
                        hashes_to_query.append(variant)
            normalized_items.append(item)

        existing_map: Dict[tuple[str, str], DownloadFiles] = {}
        if hashes_to_query:
            existing_files = (
                db.query(DownloadFiles)
                .filter(DownloadFiles.download_hash.in_(hashes_to_query))
                .all()
            )
            for row in existing_files:
                key_hash = _normalize_download_hash(row.download_hash) or ""
                key_path = row.filepath or ""
                existing_map[(key_hash, key_path)] = row

        seen_batch: Set[tuple[str, str]] = set()
        for item in normalized_items:
            key = (item.get("download_hash") or "", item.get("filepath") or "")
            if key in seen_batch:
                continue
            seen_batch.add(key)
            existing_row = existing_map.get(key)
            if existing_row is not None:
                if item.get("download_hash"):
                    existing_row.download_hash = item["download_hash"]
                if existing_row.state == 0:
                    existing_row.state = 1
                if item.get("fullpath"):
                    existing_row.fullpath = item["fullpath"]
                if item.get("savepath"):
                    existing_row.savepath = item["savepath"]
                if item.get("downloader"):
                    existing_row.downloader = item["downloader"]
                if item.get("torrentname"):
                    existing_row.torrentname = item["torrentname"]
                continue
            db.add(DownloadFiles(**item))

    def add(self, **kwargs):
        """
        新增或按同 Hash 合并更新下载历史
        """
        with self._write_session() as db:
            self._upsert_history_in_session(db, kwargs)

    def add_files(self, file_items: List[dict]):
        """
        批量去重新增下载历史文件（单事务提交）
        """
        if not file_items:
            return
        with self._write_session() as db:
            self._upsert_files_in_session(db, file_items)

    def add_with_files(self, history_kwargs: dict, file_items: Optional[List[dict]] = None):
        """
        在单事务内原子写入/合并下载历史及其关联下载文件，防止重复记录与部分提交。
        """
        with self._write_session() as db:
            self._upsert_history_in_session(db, history_kwargs)
            if file_items:
                self._upsert_files_in_session(db, file_items)

    def truncate_files(self):
        """
        清空下载历史文件记录
        """
        DownloadFiles.truncate(self._db)

    def get_files_by_hash(self, download_hash: str, state: Optional[int] = None) -> List[DownloadFiles]:
        """
        按Hash查询下载文件记录
        :param download_hash: 数据key
        :param state: 删除状态
        """
        return DownloadFiles.get_by_hash(self._db, download_hash, state)

    def get_file_by_fullpath(self, fullpath: str) -> DownloadFiles:
        """
        按fullpath查询下载文件记录
        :param fullpath: 数据key
        """
        return DownloadFiles.get_by_fullpath(self._db, fullpath=fullpath, all_files=False)

    def get_files_by_fullpath(self, fullpath: str) -> List[DownloadFiles]:
        """
        按fullpath查询下载文件记录
        :param fullpath: 数据key
        """
        return DownloadFiles.get_by_fullpath(self._db, fullpath=fullpath, all_files=True)

    def get_files_by_savepath(self, fullpath: str) -> List[DownloadFiles]:
        """
        按savepath查询下载文件记录
        :param fullpath: 数据key
        """
        return DownloadFiles.get_by_savepath(self._db, fullpath)

    def delete_file_by_fullpath(self, fullpath: str):
        """
        按fullpath删除下载文件记录
        :param fullpath: 数据key
        """
        DownloadFiles.delete_by_fullpath(self._db, fullpath)

    def get_hash_by_fullpath(self, fullpath: str) -> str:
        """
        按fullpath查询下载文件记录hash
        :param fullpath: 数据key
        """
        fileinfo: DownloadFiles = DownloadFiles.get_by_fullpath(self._db, fullpath=fullpath, all_files=False)
        if fileinfo:
            return fileinfo.download_hash
        return ""

    def list_by_page(self, page: Optional[int] = 1, count: Optional[int] = 30) -> List[DownloadHistory]:
        """
        分页查询下载历史
        """
        return DownloadHistory.list_by_page(self._db, page, count)

    async def async_delete_history(self, historyid: int):
        """
        异步删除下载记录。
        """
        await DownloadHistory.async_delete(self._db, historyid)

    def truncate(self):
        """
        清空下载记录
        """
        DownloadHistory.truncate(self._db)

    def get_last_by(self, mtype=None, title: Optional[str] = None, year: Optional[str] = None,
                    season: Optional[str] = None, episode: Optional[str] = None, tmdbid=None) -> List[DownloadHistory]:
        """
        按类型、标题、年份、季集查询下载记录
        tmdbid + mtype 或 title + year
        """
        return DownloadHistory.get_last_by(db=self._db,
                                           mtype=mtype,
                                           title=title,
                                           year=year,
                                           season=season,
                                           episode=episode,
                                           tmdbid=tmdbid)

    def list_by_user_date(self, date: str, username: Optional[str] = None) -> List[DownloadHistory]:
        """
        查询某用户某时间之前的下载历史
        """
        return DownloadHistory.list_by_user_date(db=self._db,
                                                 date=date,
                                                 username=username)

    def list_by_date(self, date: str, type: str, tmdbid: str, seasons: Optional[str] = None) -> List[DownloadHistory]:
        """
        查询某时间之后的下载历史
        """
        return DownloadHistory.list_by_date(db=self._db,
                                            date=date,
                                            type=type,
                                            tmdbid=tmdbid,
                                            seasons=seasons)

    def list_by_type(self, mtype: str, days: Optional[int] = 7) -> List[DownloadHistory]:
        """
        获取指定类型的下载历史
        """
        return DownloadHistory.list_by_type(db=self._db,
                                            mtype=mtype,
                                            days=days)

    def delete_history(self, historyid):
        """
        删除下载记录
        """
        DownloadHistory.delete(self._db, historyid)

    def delete_downloadfile(self, downloadfileid):
        """
        删除下载文件记录
        """
        DownloadFiles.delete(self._db, downloadfileid)

    def delete_before(
            self,
            before_time: str,
            limit: Optional[int] = 500,
    ) -> int:
        """
        分批删除指定时间之前的下载历史记录。

        :param before_time: 截止时间字符串（早于该时间的记录将被清理）
        :param limit: 单批最大删除条数
        :return: 本批实际删除记录数
        """
        return DownloadHistory.delete_before(
            db=self._db,
            before_time=before_time,
            limit=limit,
        )

    def delete_orphan_files(self, limit: Optional[int] = 500) -> int:
        """
        分批删除已失去主下载历史关联的孤儿下载文件记录。

        :param limit: 单批最大删除条数
        :return: 本批实际删除记录数
        """
        return DownloadFiles.delete_orphans(
            db=self._db,
            limit=limit,
        )

import asyncio
import inspect
import json
import queue
import re
import threading
import traceback
import uuid
from copy import copy, deepcopy
from pathlib import Path
from time import monotonic
from typing import List, Optional, Tuple, Union, Dict, Callable, Any

import requests

from app import schemas
from app.chain import ChainBase
from app.chain.media import MediaChain
from app.chain.storage import StorageChain
from app.chain.tmdb import TmdbChain
from app.core.config import settings, global_vars
from app.core.context import MediaInfo
from app.core.event import eventmanager
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfoPath
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models.downloadhistory import DownloadHistory, DownloadFiles
from app.db.models.transferhistory import TransferHistory
from app.db.subscribe_oper import SubscribeOper
from app.db.systemconfig_oper import SystemConfigOper
from app.db.transferhistory_oper import TransferHistoryOper
from app.helper.directory import DirectoryHelper, collect_shared_download_roots
from app.helper.format import EpisodeFormatRuleHelper, FormatParser
from app.helper import mediainfo_probe as mediainfo_probe_helper
from app.helper.mediainfo_probe import (
    copy_missing_tech_meta,
    enrich_meta_from_download_history,
    enrich_meta_from_mediainfo,
    is_mediainfo_probe_enabled,
    sync_companion_tech_meta,
)
from app.helper.progress import ProgressHelper
from app.helper.words import WordsHelper
from app.log import logger
from app.schemas import StorageOperSelectionEventData
from app.schemas import (
    TransferInfo,
    Notification,
    EpisodeFormat,
    FileItem,
    TransferDirectoryConf,
    TransferTask,
    TransferQueue,
    TransferJob,
    TransferJobTask,
    TmdbEpisode,
)
from app.schemas.exception import OperationInterrupted, StorageQueryError
from app.schemas.types import (
    TorrentStatus,
    EventType,
    MediaType,
    ProgressKey,
    NotificationType,
    MessageChannel,
    SystemConfigKey,
    ChainEventType,
    ContentType,
)
from app.utils.mixins import ConfigReloadMixin
from app.utils.media import normalize_media_source, parse_media_key, resolve_media_identity
from app.utils.singleton import Singleton
from app.utils.string import StringUtils
from app.utils.system import SystemUtils

# 下载器锁
downloader_lock = threading.Lock()
# 作业锁（可重入，保证 migrate_task 等组合操作在同一锁作用域内原子执行）
job_lock = threading.RLock()
# 任务锁
task_lock = threading.Lock()
# 测试兼容注入点：生产运行保持 None，旧下载历史直接通过 SubscribeOper 反查，避免顶层强耦合 SubscribeChain
SubscribeChain: Optional[Any] = None

# 字幕文件常见的语言/默认/强制标记，整理同名字幕时只允许剥离这些字幕专属尾缀。
SUBTITLE_STEM_TAGS = {
    "big5",
    "cc",
    "chi",
    "chinese",
    "chs",
    "chs&eng",
    "chs&jpn",
    "chs-eng",
    "chs-jpn",
    "chs_eng",
    "chs_jpn",
    "cht",
    "cht&eng",
    "cht&jpn",
    "cht-eng",
    "cht-jpn",
    "cht_eng",
    "cht_jpn",
    "cn",
    "cn&en",
    "cn-en",
    "cn_en",
    "default",
    "en",
    "en&cn",
    "en-au",
    "en-ca",
    "en-gb",
    "en-us",
    "en_au",
    "en_ca",
    "en_gb",
    "en_us",
    "eng",
    "eng&chs",
    "eng&cht",
    "eng-chs",
    "eng-cht",
    "eng-gb",
    "eng-us",
    "eng_chs",
    "eng_cht",
    "english",
    "forced",
    "gb",
    "gb2312",
    "hans",
    "hant",
    "hi",
    "hk",
    "ja",
    "ja-en",
    "ja-jp",
    "ja_jp",
    "jap",
    "japanese",
    "jp",
    "jp-en",
    "jp-sc",
    "jp-tc",
    "jp_sc",
    "jp_tc",
    "jpn",
    "jpn&chs",
    "jpn&cht",
    "jpsc",
    "jptc",
    "ko",
    "kor",
    "korean",
    "kr",
    "sc",
    "sc&eng",
    "sc&jp",
    "sc-eng",
    "sc_jp",
    "sdh",
    "tc",
    "tc&eng",
    "tc&jp",
    "tc-eng",
    "tc_jp",
    "tw",
    "und",
    "zh",
    "zh&en",
    "zh-cn",
    "zh-en",
    "zh-hans",
    "zh-hant",
    "zh-hk",
    "zh-mo",
    "zh-sg",
    "zh-tw",
    "zh_cn",
    "zh_en",
    "zh_hans",
    "zh_hant",
    "zh_hk",
    "zh_mo",
    "zh_sg",
    "zh_tw",
    "zho",
    "chs&cht",
    "chs-cht",
    "chs_cht",
    "sc_eng",
    "sc-jp",
    "tc_eng",
    "tc-jp",
    "中文",
    "中英",
    "中字",
    "中文字幕",
    "中英双字",
    "中英双语",
    "双语",
    "双语字幕",
    "简",
    "简中",
    "简日",
    "简繁",
    "简英",
    "简体",
    "简体中文",
    "简体中字",
    "繁",
    "繁中",
    "繁日",
    "繁英",
    "繁体",
    "繁体中文",
    "繁体中字",
    "日本語",
    "日語",
}
# 动漫/野生字幕常见的括号语言尾缀（支持方括号、圆括号及中文全角括号）
_SUBTITLE_BRACKET_TAIL_RE = re.compile(
    r"[\s._\-]*(?:\[([^\[\]]+)\]|\(([^()]+)\)|【([^【】]+)】|（([^（）]+)）)\s*$"
)
# 短横线分隔时仅剥离无歧义字幕专属标记，避免误伤 "-HK"/"-CN" 或制作组名
_SUBTITLE_HYPHEN_TAGS = frozenset({
    "big5",
    "chs",
    "chs&cht",
    "chs&eng",
    "chs&jpn",
    "chs-cht",
    "chs-eng",
    "chs-jpn",
    "chs_cht",
    "chs_eng",
    "chs_jpn",
    "cht",
    "cht&eng",
    "cht&jpn",
    "cht-eng",
    "cht-jpn",
    "cht_eng",
    "cht_jpn",
    "default",
    "forced",
    "jpsc",
    "jptc",
    "sc",
    "sc&eng",
    "sc&jp",
    "sc-eng",
    "sc-jp",
    "sc_eng",
    "sc_jp",
    "tc",
    "tc&eng",
    "tc&jp",
    "tc-eng",
    "tc-jp",
    "tc_eng",
    "tc_jp",
    "zh-cn",
    "zh-hans",
    "zh-hant",
    "zh-hk",
    "zh-mo",
    "zh-sg",
    "zh-tw",
    "zh_cn",
    "zh_hans",
    "zh_hant",
    "zh_hk",
    "zh_mo",
    "zh_sg",
    "zh_tw",
    "中文",
    "中英",
    "中字",
    "中文字幕",
    "中英双字",
    "中英双语",
    "双语",
    "双语字幕",
    "简中",
    "简日",
    "简繁",
    "简英",
    "简体",
    "简体中文",
    "简体中字",
    "繁中",
    "繁日",
    "繁英",
    "繁体",
    "繁体中文",
    "繁体中字",
    "日本語",
    "日語",
})


def _sync_companion_tech_meta(
    target: MetaBase,
    source: MetaBase,
    *,
    override_physical: bool = True,
) -> List[str]:
    """
    调用共享契约将主视频物理/发行/变体字段同步到伴随字幕或外挂音轨；
    优先调用 ``sync_companion_tech_meta`` 覆盖冲突物理字段，兼容回退 ``copy_missing_tech_meta``。
    """
    sync_fn = getattr(mediainfo_probe_helper, "sync_companion_tech_meta", sync_companion_tech_meta)
    if callable(sync_fn):
        return sync_fn(target, source, override_physical=override_physical)
    return copy_missing_tech_meta(target, source)


class JobManager:
    """
    作业管理器
    task任务负责一个文件的整理，job作业负责一个媒体的整理
    """

    # 整理中的作业
    _job_view: Dict[Tuple, TransferJob] = {}
    # 汇总季集清单
    _season_episodes: Dict[Tuple, List[int]] = {}
    # 记录从 meta 作业迁移到 media 作业的关系，用于清理提前失败后残留的 media 作业
    _meta_to_media_ids: Dict[Tuple, set[Tuple]] = {}
    # 记录任务最近一次状态心跳，供外部异步接管任务的失活检测使用
    _task_state_changed_at: Dict[Tuple[str, str], float] = {}
    # 记录仍由主程序整理线程直接执行的任务，避免把阻塞中的本地任务误判为失活
    _active_executions: set[Tuple[str, str]] = set()

    def __init__(self):
        self._job_view = {}
        self._season_episodes = {}
        self._meta_to_media_ids = {}
        self._task_state_changed_at = {}
        self._active_executions = set()
        # 原子领奖集合：确保同作业末两文件并发完成时只触发一次作业通知与一次移动清理
        self._notified_jobs: set[Tuple] = set()
        self._cleaned_jobs: set[Tuple] = set()

    @staticmethod
    def __get_meta_id(meta: MetaBase = None, season: Optional[int] = None) -> Tuple:
        """
        获取元数据ID
        """
        return meta.name, season

    @staticmethod
    def __get_media_id(media: MediaInfo = None, season: Optional[int] = None) -> Tuple:
        """
        获取媒体ID
        """
        if not media:
            return None, season
        source, media_id = resolve_media_identity(media=media)
        return (source, media_id), season

    @staticmethod
    def __get_file_key(fileitem: FileItem) -> Optional[Tuple[str, str]]:
        """
        获取源文件唯一键，用于跨媒体作业识别同一个整理任务。
        """
        if not fileitem or not fileitem.path:
            return None
        normalized_path = (
            Path(str(fileitem.path).replace("\\", "/")).as_posix().rstrip("/") or "/"
        )
        return fileitem.storage or "local", normalized_path

    def __get_id(self, task: TransferTask = None) -> Tuple:
        """
        获取作业ID
        """
        if task.mediainfo:
            return self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )
        else:
            return self.__get_meta_id(meta=task.meta, season=task.meta.begin_season)

    @staticmethod
    def __get_media(task: TransferTask) -> schemas.MediaInfo:
        """
        获取媒体信息
        """
        if task.mediainfo:
            # 有媒体信息
            mediainfo = deepcopy(task.mediainfo)
            mediainfo.clear()
            return schemas.MediaInfo(**mediainfo.to_dict())
        else:
            # 没有媒体信息
            meta: MetaBase = task.meta
            return schemas.MediaInfo(
                title=meta.name,
                year=meta.year,
                title_year=f"{meta.name} ({meta.year})",
                type=meta.type.value if meta.type else None,
            )

    @staticmethod
    def __get_meta(task: TransferTask) -> schemas.MetaInfo:
        """
        获取元数据
        """
        return schemas.MetaInfo(**task.meta.to_dict())

    def add_task(self, task: TransferTask, state: Optional[str] = "waiting") -> bool:
        """
        添加整理任务，自动分组到对应的作业中
        :return: True表示任务已添加，False表示任务无效或已存在（重复）
        """
        if not all([task, task.meta, task.fileitem]):
            return False
        file_key = self.__get_file_key(task.fileitem)
        if not file_key:
            return False
        with job_lock:
            __mediaid__ = self.__get_id(task)
            # 同一个源文件可能在识别前后落入不同作业，必须跨作业去重。
            if any(
                    self.__get_file_key(t.fileitem) == file_key
                    for job in self._job_view.values()
                    for t in job.tasks
            ):
                logger.debug(f"任务 {task.fileitem.name} 已存在，跳过重复添加")
                return False
            if __mediaid__ not in self._job_view:
                self._notified_jobs.discard(__mediaid__)
                self._cleaned_jobs.discard(__mediaid__)
                self._job_view[__mediaid__] = TransferJob(
                    media=self.__get_media(task),
                    season=task.meta.begin_season,
                    tasks=[
                        TransferJobTask(
                            fileitem=task.fileitem,
                            meta=self.__get_meta(task),
                            downloader=task.downloader,
                            download_hash=task.download_hash,
                            state=state,
                        )
                    ],
                )
            else:
                # 不重复添加任务
                if any(
                        [
                            self.__get_file_key(t.fileitem) == file_key
                            for t in self._job_view[__mediaid__].tasks
                        ]
                ):
                    logger.debug(f"任务 {task.fileitem.name} 已存在，跳过重复添加")
                    return False
                self._job_view[__mediaid__].tasks.append(
                    TransferJobTask(
                        fileitem=task.fileitem,
                        meta=self.__get_meta(task),
                        downloader=task.downloader,
                        download_hash=task.download_hash,
                        state=state,
                    )
                )
            self._task_state_changed_at[file_key] = monotonic()
            # 添加季集信息
            if self._season_episodes.get(__mediaid__):
                self._season_episodes[__mediaid__].extend(task.meta.episode_list)
                self._season_episodes[__mediaid__] = list(
                    set(self._season_episodes[__mediaid__])
                )
            else:
                self._season_episodes[__mediaid__] = task.meta.episode_list
            return True

    def migrate_task(self, task: TransferTask) -> bool:
        """
        将任务从 meta 作业迁移到 media 作业（单次持锁原子完成，消除并发无锁间隙）
        """
        with job_lock:
            curr_task, source_job_id = self.__remove_task_with_job_id(
                task.fileitem, preserve_execution=True
            )
            if not self.add_task(task, state=curr_task.state if curr_task else "waiting"):
                return False
            if curr_task and task.mediainfo:
                metaid = self.__get_meta_id(
                    meta=task.meta, season=task.meta.begin_season
                )
                mediaid = self.__get_id(task)
                if source_job_id == metaid and mediaid != metaid:
                    self._meta_to_media_ids.setdefault(metaid, set()).add(mediaid)
            return True

    def has_task(self, fileitem: FileItem) -> bool:
        """
        检查指定文件对应的整理任务是否仍在作业视图中。
        """
        file_key = self.__get_file_key(fileitem)
        if not file_key:
            return False
        with job_lock:
            return any(
                self.__get_file_key(t.fileitem) == file_key
                for job in self._job_view.values()
                for t in job.tasks
            )

    def __is_job_done(self, job_id: Tuple) -> bool:
        """
        检查指定作业是否已完成
        """
        if job_id not in self._job_view:
            return True
        return all(
            task.state in ["completed", "failed"]
            for task in self._job_view[job_id].tasks
        )

    def __pop_job(self, job_id: Tuple):
        """
        移除指定作业和对应季集缓存
        """
        job = self._job_view.pop(job_id, None)
        self._season_episodes.pop(job_id, None)
        if not job:
            return
        for task in job.tasks:
            file_key = self.__get_file_key(task.fileitem)
            if file_key:
                self._task_state_changed_at.pop(file_key, None)
                self._active_executions.discard(file_key)

    def __remove_done_job_groups(self, job_ids: set[Tuple]):
        """
        清理已进入终态的独立作业或关联作业组。
        """
        candidates = set(job_ids)
        for metaid, mediaids in list(self._meta_to_media_ids.items()):
            related_ids = {metaid, *mediaids}
            if not related_ids.intersection(candidates):
                continue
            if all(self.__is_job_done(job_id) for job_id in related_ids):
                for job_id in related_ids:
                    self.__pop_job(job_id)
                self._meta_to_media_ids.pop(metaid, None)
                candidates.difference_update(related_ids)

        referenced_ids = {
            job_id
            for metaid, mediaids in self._meta_to_media_ids.items()
            for job_id in {metaid, *mediaids}
        }
        for job_id in candidates - referenced_ids:
            if self.__is_job_done(job_id):
                self.__pop_job(job_id)

    def start_execution(self, task: TransferTask):
        """
        标记任务仍由主程序整理线程直接执行。

        :param task: 整理任务
        """
        if not task or not task.fileitem:
            return
        file_key = self.__get_file_key(task.fileitem)
        if not file_key:
            return
        with job_lock:
            self._active_executions.add(file_key)

    def finish_execution(self, task: TransferTask):
        """
        结束主程序整理线程对任务的直接执行标记。

        :param task: 整理任务
        """
        if not task or not task.fileitem:
            return
        file_key = self.__get_file_key(task.fileitem)
        if not file_key:
            return
        with job_lock:
            self._active_executions.discard(file_key)

    def expire_stale_running_tasks(
            self, timeout_seconds: int
    ) -> List[Tuple[FileItem, int]]:
        """
        将外部接管后长期无心跳的运行中任务标记失败并清理作业视图。

        主程序整理线程仍在直接执行的任务不会被清理，以免把阻塞中的真实任务
        误报为已终止。外部接管方可重复调用 ``running_task`` 刷新状态心跳。

        :param timeout_seconds: 失活超时秒数，小于等于 0 时禁用
        :return: 已失活任务及其无心跳秒数
        """
        if timeout_seconds <= 0:
            return []

        current_time = monotonic()
        expired: List[Tuple[FileItem, int]] = []
        affected_job_ids: set[Tuple] = set()
        with job_lock:
            for mediaid, job in self._job_view.items():
                for task in job.tasks:
                    file_key = self.__get_file_key(task.fileitem)
                    if (
                            not file_key
                            or task.state != "running"
                            or file_key in self._active_executions
                    ):
                        continue
                    updated_at = self._task_state_changed_at.get(file_key, current_time)
                    inactive_seconds = current_time - updated_at
                    if inactive_seconds < timeout_seconds:
                        continue
                    task.state = "failed"
                    self._task_state_changed_at[file_key] = current_time
                    episodes = getattr(task.meta, "episode_list", None) or []
                    if mediaid in self._season_episodes:
                        self._season_episodes[mediaid] = list(
                            set(self._season_episodes[mediaid]) - set(episodes)
                        )
                    expired.append((task.fileitem, int(inactive_seconds)))
                    affected_job_ids.add(mediaid)

            self.__remove_done_job_groups(affected_job_ids)
        return expired

    def running_task(self, task: TransferTask):
        """
        设置任务为运行中，并刷新外部异步任务的状态心跳。
        """
        target_key = self.__get_file_key(task.fileitem) if task else None
        if not target_key:
            return
        with job_lock:
            __mediaid__ = self.__get_id(task)
            if __mediaid__ not in self._job_view:
                return
            # 按归一化文件键匹配，避免路径尾斜杠或字段变化导致状态卡死
            for t in self._job_view[__mediaid__].tasks:
                if self.__get_file_key(t.fileitem) == target_key:
                    t.state = "running"
                    self._task_state_changed_at[target_key] = monotonic()
                    break

    def finish_task(self, task: TransferTask):
        """
        设置任务为完成/成功
        """
        target_key = self.__get_file_key(task.fileitem) if task else None
        if not target_key:
            return
        with job_lock:
            __mediaid__ = self.__get_id(task)
            if __mediaid__ not in self._job_view:
                return
            # 按归一化文件键匹配，避免路径尾斜杠或字段变化导致状态卡死
            for t in self._job_view[__mediaid__].tasks:
                if self.__get_file_key(t.fileitem) == target_key:
                    t.state = "completed"
                    self._task_state_changed_at[target_key] = monotonic()
                    break

    def fail_task(self, task: TransferTask):
        """
        设置任务为失败
        """
        target_key = self.__get_file_key(task.fileitem) if task else None
        if not target_key:
            return
        with job_lock:
            __mediaid__ = self.__get_id(task)
            if __mediaid__ not in self._job_view:
                return
            # 按归一化文件键匹配，避免路径尾斜杠或字段变化导致状态卡死
            for t in self._job_view[__mediaid__].tasks:
                if self.__get_file_key(t.fileitem) == target_key:
                    t.state = "failed"
                    self._task_state_changed_at[target_key] = monotonic()
                    break
            # 移除剧集信息
            if __mediaid__ in self._season_episodes:
                self._season_episodes[__mediaid__] = list(
                    set(self._season_episodes[__mediaid__])
                    - set(task.meta.episode_list)
                )

    def fail_unfinished_task(self, task: TransferTask):
        """
        将指定任务视图中的非终态任务标记为失败
        """
        if not task or not task.fileitem:
            return
        file_key = self.__get_file_key(task.fileitem)
        if not file_key:
            return
        with job_lock:
            for mediaid, job in self._job_view.items():
                for job_task in job.tasks:
                    if self.__get_file_key(job_task.fileitem) != file_key:
                        continue
                    if job_task.state not in ["completed", "failed"]:
                        job_task.state = "failed"
                        self._task_state_changed_at[file_key] = monotonic()
                        if mediaid in self._season_episodes:
                            self._season_episodes[mediaid] = list(
                                set(self._season_episodes[mediaid])
                                - set(task.meta.episode_list)
                            )
                    return

    def remove_task(self, fileitem: FileItem) -> Optional[TransferJobTask]:
        """
        根据文件项移除任务
        """
        task, _ = self.__remove_task_with_job_id(fileitem)
        return task

    def __remove_task_with_job_id(
            self,
            fileitem: FileItem,
            preserve_execution: bool = False,
    ) -> Tuple[Optional[TransferJobTask], Optional[Tuple]]:
        """
        根据文件项移除任务，并返回任务所在的作业ID
        """
        file_key = self.__get_file_key(fileitem)
        if not file_key:
            return None, None
        with job_lock:
            for mediaid in list(self._job_view):
                job = self._job_view[mediaid]
                for task in job.tasks:
                    if self.__get_file_key(task.fileitem) == file_key:
                        job.tasks.remove(task)
                        self._task_state_changed_at.pop(file_key, None)
                        if not preserve_execution:
                            self._active_executions.discard(file_key)
                        # 如果没有作业了，则移除作业
                        if not job.tasks:
                            self._job_view.pop(mediaid)
                        # 移除季集信息
                        if mediaid in self._season_episodes:
                            self._season_episodes[mediaid] = list(
                                set(self._season_episodes[mediaid])
                                - set(task.meta.episode_list)
                            )
                        return task, mediaid
            return None, None

    def remove_job(self, task: TransferTask) -> Optional[TransferJob]:
        """
        移除任务对应的作业（强制，线程不安全）
        """
        with job_lock:
            __mediaid__ = self.__get_id(task)
            if __mediaid__ in self._job_view:
                job = self._job_view[__mediaid__]
                self.__pop_job(__mediaid__)
                return job
            return None

    def try_remove_job(self, task: TransferTask):
        """
        尝试移除任务对应的作业（严格检查未完成作业，线程安全）
        """
        with job_lock:
            __metaid__ = self.__get_meta_id(
                meta=task.meta, season=task.meta.begin_season
            )
            __mediaid__ = self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )

            related_media_ids = set(self._meta_to_media_ids.get(__metaid__, set()))
            if task.mediainfo:
                related_media_ids.add(__mediaid__)

            meta_done = self.__is_job_done(__metaid__)
            media_done = all(
                self.__is_job_done(mediaid) for mediaid in related_media_ids
            )

            if meta_done and media_done:
                remove_ids = {__metaid__, self.__get_id(task), *related_media_ids}
                for job_id in remove_ids:
                    self.__pop_job(job_id)
                self._meta_to_media_ids.pop(__metaid__, None)

    def is_done(self, task: TransferTask) -> bool:
        """
        检查任务对应的作业是否整理完成（不管成功还是失败）
        """
        with job_lock:
            __metaid__ = self.__get_meta_id(
                meta=task.meta, season=task.meta.begin_season
            )
            __mediaid__ = self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )
            if __metaid__ in self._job_view:
                meta_done = all(
                    task.state in ["completed", "failed"]
                    for task in self._job_view[__metaid__].tasks
                )
            else:
                meta_done = True
            if __mediaid__ in self._job_view:
                media_done = all(
                    task.state in ["completed", "failed"]
                    for task in self._job_view[__mediaid__].tasks
                )
            else:
                media_done = True
            return meta_done and media_done

    def is_finished(self, task: TransferTask) -> bool:
        """
        检查任务对应的作业是否已完成且有成功的记录
        """
        with job_lock:
            __metaid__ = self.__get_meta_id(
                meta=task.meta, season=task.meta.begin_season
            )
            __mediaid__ = self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )
            if __metaid__ in self._job_view:
                meta_finished = all(
                    task.state in ["completed", "failed"]
                    for task in self._job_view[__metaid__].tasks
                )
            else:
                meta_finished = True
            if __mediaid__ in self._job_view:
                tasks = self._job_view[__mediaid__].tasks
                media_finished = all(
                    task.state in ["completed", "failed"] for task in tasks
                ) and any(task.state == "completed" for task in tasks)
            else:
                media_finished = True
            return meta_finished and media_finished

    def is_success(self, task: TransferTask) -> bool:
        """
        检查任务对应的作业是否全部成功
        """
        with job_lock:
            __metaid__ = self.__get_meta_id(
                meta=task.meta, season=task.meta.begin_season
            )
            __mediaid__ = self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )
            if __metaid__ in self._job_view:
                meta_success = all(
                    task.state in ["completed"]
                    for task in self._job_view[__metaid__].tasks
                )
            else:
                meta_success = True
            if __mediaid__ in self._job_view:
                media_success = all(
                    task.state in ["completed"]
                    for task in self._job_view[__mediaid__].tasks
                )
            else:
                media_success = True
            return meta_success and media_success

    def claim_job_finish(self, task: TransferTask) -> Optional[Dict[str, Any]]:
        """
        原子领奖作业完成通知权，消除多线程并发完成最后两文件时的 TOCTOU 双通知竞态。

        :param task: 当前刚结束的整理任务
        :return: 抢占成功时返回作业汇总快照（文件数、总大小、季集清单），否则返回 None
        """
        with job_lock:
            job_key = self.__get_id(task)
            notified_jobs = getattr(self, "_notified_jobs", None)
            if notified_jobs is None:
                notified_jobs = set()
                self._notified_jobs = notified_jobs
            if job_key in notified_jobs:
                return None

            __metaid__ = self.__get_meta_id(
                meta=task.meta, season=task.meta.begin_season
            )
            __mediaid__ = self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )
            if __metaid__ in self._job_view:
                meta_finished = all(
                    t.state in ["completed", "failed"]
                    for t in self._job_view[__metaid__].tasks
                )
            else:
                meta_finished = True
            if __mediaid__ in self._job_view:
                tasks = self._job_view[__mediaid__].tasks
                media_finished = all(
                    t.state in ["completed", "failed"] for t in tasks
                ) and any(t.state == "completed" for t in tasks)
            else:
                media_finished = False
            if not (meta_finished and media_finished):
                return None

            notified_jobs.add(job_key)
            completed_tasks = [
                t for t in self._job_view[__mediaid__].tasks
                if t.state == "completed"
            ]
            total_size = sum(
                t.fileitem.size
                if t.fileitem.size is not None
                else (
                    SystemUtils.get_directory_size(Path(t.fileitem.path))
                    if t.fileitem.storage == "local"
                    else 0
                )
                for t in completed_tasks
            )
            return {
                "file_count": len(completed_tasks),
                "total_size": total_size,
                "season_episodes": list(self._season_episodes.get(__mediaid__) or []),
            }

    def claim_job_cleanup(
            self, task: TransferTask
    ) -> Optional[List[TransferJobTask]]:
        """
        原子领奖移动模式作业收尾清理权（删种与删空目录），防止并发双删种。

        :param task: 当前刚结束的整理任务
        :return: 抢占成功且作业全部成功时返回成功任务快照列表，否则返回 None
        """
        with job_lock:
            job_key = self.__get_id(task)
            cleaned_jobs = getattr(self, "_cleaned_jobs", None)
            if cleaned_jobs is None:
                cleaned_jobs = set()
                self._cleaned_jobs = cleaned_jobs
            if job_key in cleaned_jobs:
                return None

            __metaid__ = self.__get_meta_id(
                meta=task.meta, season=task.meta.begin_season
            )
            __mediaid__ = self.__get_media_id(
                media=task.mediainfo, season=task.meta.begin_season
            )
            if __metaid__ in self._job_view:
                meta_success = all(
                    t.state == "completed"
                    for t in self._job_view[__metaid__].tasks
                )
            else:
                meta_success = True
            if __mediaid__ in self._job_view:
                tasks = self._job_view[__mediaid__].tasks
                media_success = bool(tasks) and all(
                    t.state == "completed" for t in tasks
                )
            else:
                media_success = False
            if not (meta_success and media_success):
                return None

            cleaned_jobs.add(job_key)
            return [
                t for t in self._job_view[__mediaid__].tasks
                if t.state == "completed"
            ]

    def get_all_torrent_hashes(self) -> set[str]:
        """
        获取所有种子的哈希值集合
        """
        with job_lock:
            return {
                task.download_hash
                for job in self._job_view.values()
                for task in job.tasks
            }

    def is_torrent_done(self, download_hash: str) -> bool:
        """
        检查指定种子的所有任务是否都已完成
        """
        with job_lock:
            if any(
                    task.state not in {"completed", "failed"}
                    for job in self._job_view.values()
                    for task in job.tasks
                    if task.download_hash == download_hash
            ):
                return False
            return True

    def is_torrent_success(self, download_hash: str) -> bool:
        """
        检查指定种子的所有任务是否都已成功
        """
        with job_lock:
            if any(
                    task.state != "completed"
                    for job in self._job_view.values()
                    for task in job.tasks
                    if task.download_hash == download_hash
            ):
                return False
            return True

    def has_tasks(
            self,
            meta: MetaBase,
            mediainfo: Optional[MediaInfo] = None,
            season: Optional[int] = None,
    ) -> bool:
        """
        判断作业是否还有任务正在处理
        """
        with job_lock:
            if mediainfo:
                __mediaid__ = self.__get_media_id(media=mediainfo, season=season)
                if __mediaid__ in self._job_view:
                    return True

            __metaid__ = self.__get_meta_id(meta=meta, season=season)
            return (
                    __metaid__ in self._job_view
                    and len(self._job_view[__metaid__].tasks) > 0
            )

    def success_tasks(
            self, media: MediaInfo, season: Optional[int] = None
    ) -> List[TransferJobTask]:
        """
        获取作业中所有成功的任务
        """
        with job_lock:
            __mediaid__ = self.__get_media_id(media=media, season=season)
            if __mediaid__ not in self._job_view:
                return []
            return [
                task
                for task in self._job_view[__mediaid__].tasks
                if task.state == "completed"
            ]

    def all_tasks(
            self, media: MediaInfo, season: Optional[int] = None
    ) -> List[TransferJobTask]:
        """
        获取作业中全部任务
        """
        with job_lock:
            __mediaid__ = self.__get_media_id(media=media, season=season)
            if __mediaid__ not in self._job_view:
                return []
            return self._job_view[__mediaid__].tasks

    def count(self, media: MediaInfo, season: Optional[int] = None) -> int:
        """
        获取作业中成功总数
        """
        with job_lock:
            __mediaid__ = self.__get_media_id(media=media, season=season)
            if __mediaid__ not in self._job_view:
                return 0
            return len(
                [
                    task
                    for task in self._job_view[__mediaid__].tasks
                    if task.state == "completed"
                ]
            )

    def size(self, media: MediaInfo, season: Optional[int] = None) -> int:
        """
        获取作业中所有成功文件总大小
        """
        with job_lock:
            __mediaid__ = self.__get_media_id(media=media, season=season)
            if __mediaid__ not in self._job_view:
                return 0
            return sum(
                [
                    task.fileitem.size
                    if task.fileitem.size is not None
                    else (
                        SystemUtils.get_directory_size(Path(task.fileitem.path))
                        if task.fileitem.storage == "local"
                        else 0
                    )
                    for task in self._job_view[__mediaid__].tasks
                    if task.state == "completed"
                ]
            )

    def total(self) -> int:
        """
        获取所有任务总数
        """
        with job_lock:
            return sum([len(job.tasks) for job in self._job_view.values()])

    def list_jobs(self) -> List[TransferJob]:
        """
        获取所有作业的任务列表
        """
        with job_lock:
            return list(self._job_view.values())

    def season_episodes(
            self, media: MediaInfo, season: Optional[int] = None
    ) -> List[int]:
        """
        获取作业的季集清单
        """
        with job_lock:
            __mediaid__ = self.__get_media_id(media=media, season=season)
            return self._season_episodes.get(__mediaid__) or []



class TransferChain(ChainBase, ConfigReloadMixin, metaclass=Singleton):
    """
    文件整理处理链
    """

    CONFIG_WATCH = {
        "TRANSFER_THREADS",
    }
    # 瞬态可重试错误的最大退避重试次数（未耗尽前不打已整理标签，耗尽后转永久终态失败）
    TRANSIENT_MAX_RETRIES: int = 3
    # 瞬态错误指数退避基础间隔（秒）
    TRANSIENT_RETRY_BACKOFF_BASE: float = 60.0
    # 永久性文件系统异常（属于 OSError 子类，绝不可按瞬态错误退避重试）
    _NON_TRANSIENT_ERROR_TYPES = (
        FileNotFoundError,
        PermissionError,
        IsADirectoryError,
        NotADirectoryError,
        FileExistsError,
    )
    _TRANSIENT_ERROR_TYPES = (
        TimeoutError,
        ConnectionError,
        OSError,
        StorageQueryError,
        requests.exceptions.Timeout,
        requests.exceptions.ConnectionError,
    )
    _TRANSIENT_ERROR_KEYWORDS = (
        "timed out",
        "timeout",
        "超时",
        "connection",
        "连接失败",
        "连接中断",
        "temporarily unavailable",
        "resource temporarily unavailable",
        "temporary",
        "临时不可达",
        "无法确认目标文件状态",
        "state not recoverable",
        "input/output error",
        "broken pipe",
        "reset by peer",
        "network is unreachable",
        "host unreachable",
        "unreachable",
        "不可达",
        "bad gateway",
        "service unavailable",
        "gateway timeout",
        "too many requests",
        "rate limit",
        "限流",
        "http 502",
        "http 503",
        "http 504",
        "http 429",
    )

    @classmethod
    def is_transient_transfer_error(
            cls,
            message: Optional[str] = None,
            error: Optional[BaseException] = None,
    ) -> bool:
        """
        判断整理失败是否属于网络超时、连接中断或存储临时不可达等瞬态可重试错误。

        :param message: 失败结果中的错误消息
        :param error: 捕获到的异常对象
        :return: 是否为瞬态可重试错误
        """
        if error is not None:
            if isinstance(error, cls._NON_TRANSIENT_ERROR_TYPES):
                return False
            if isinstance(error, cls._TRANSIENT_ERROR_TYPES):
                return True
        if not message:
            return False
        lowered = str(message).lower()
        return any(keyword in lowered for keyword in cls._TRANSIENT_ERROR_KEYWORDS)

    def _get_transient_retry_states(self) -> Dict[Tuple[str, str], Dict[str, Any]]:
        """
        惰性获取瞬态错误退避状态表，兼容测试中跳过 __init__ 构造的 TransferChain 实例。
        """
        states = getattr(self, "_transient_retry_states", None)
        if states is None:
            states = {}
            self._transient_retry_states = states
        return states

    @staticmethod
    def _normalize_transient_file_key(
            fileitem: Optional[FileItem],
    ) -> Optional[Tuple[str, str]]:
        """
        归一化源文件键用于索引瞬态重试状态。
        """
        if not fileitem or not fileitem.path:
            return None
        normalized_path = (
            Path(str(fileitem.path).replace("\\", "/")).as_posix().rstrip("/") or "/"
        )
        return fileitem.storage or "local", normalized_path

    def _get_cancelled_file_keys(self) -> set[Tuple[str, str]]:
        """
        惰性获取已取消排队文件键集合，兼容测试跳过 __init__ 构造的实例。
        """
        cancelled = getattr(self, "_cancelled_file_keys", None)
        if cancelled is None:
            cancelled = set()
            self._cancelled_file_keys = cancelled
        return cancelled

    def _mark_file_cancelled(self, fileitem: Optional[FileItem]) -> None:
        """
        标记指定文件的排队任务已取消。
        """
        file_key = self._normalize_transient_file_key(fileitem)
        if not file_key:
            return
        with job_lock:
            self._get_cancelled_file_keys().add(file_key)

    def _clear_file_cancelled(self, fileitem: Optional[FileItem]) -> None:
        """
        清除指定文件的排队取消标记。
        """
        file_key = self._normalize_transient_file_key(fileitem)
        if not file_key:
            return
        with job_lock:
            self._get_cancelled_file_keys().discard(file_key)
        if fileitem and fileitem.path and fileitem.path in global_vars.EMERGENCY_STOP_TRANSFER:
            try:
                global_vars.EMERGENCY_STOP_TRANSFER.remove(fileitem.path)
            except ValueError:
                pass

    def _is_file_cancelled(self, fileitem: Optional[FileItem]) -> bool:
        """
        检查指定文件的排队任务是否已被取消。
        """
        if not fileitem:
            return False
        file_key = self._normalize_transient_file_key(fileitem)
        cancelled_in_queue = False
        if file_key:
            with job_lock:
                cancelled_in_queue = file_key in self._get_cancelled_file_keys()
        if cancelled_in_queue:
            return True
        return bool(fileitem.path and global_vars.is_transfer_stopped(fileitem.path))

    def _get_pending_dest_cleanups(self) -> Dict[Tuple[str, str], FileItem]:
        """
        惰性获取后台整理待清理旧目标映射（仅在新转移真正成功后才执行清理）。
        """
        pending = getattr(self, "_pending_dest_cleanups", None)
        if pending is None:
            pending = {}
            self._pending_dest_cleanups = pending
        return pending

    def _register_pending_dest_cleanup(
        self, fileitem: Optional[FileItem], dest_fileitem: Optional[FileItem]
    ) -> None:
        """
        登记后台整理成功后才执行的旧目标清理项。
        """
        file_key = self._normalize_transient_file_key(fileitem)
        if not file_key or not dest_fileitem:
            return
        with job_lock:
            self._get_pending_dest_cleanups()[file_key] = dest_fileitem

    def _pop_pending_dest_cleanup(
        self, fileitem: Optional[FileItem]
    ) -> Optional[FileItem]:
        """
        弹出并返回指定源文件关联的待清理旧目标。
        """
        file_key = self._normalize_transient_file_key(fileitem)
        if not file_key:
            return None
        with job_lock:
            return self._get_pending_dest_cleanups().pop(file_key, None)

    @staticmethod
    def _is_same_fileitem_target(
        item_a: Optional[FileItem], item_b: Optional[FileItem]
    ) -> bool:
        """
        判断两个 FileItem 是否指向同一存储下的同一规范化路径。
        """
        if not item_a or not item_b or not item_a.path or not item_b.path:
            return False
        storage_a = item_a.storage or "local"
        storage_b = item_b.storage or "local"
        if storage_a != storage_b:
            return False
        path_a = Path(str(item_a.path).replace("\\", "/")).as_posix().rstrip("/") or "/"
        path_b = Path(str(item_b.path).replace("\\", "/")).as_posix().rstrip("/") or "/"
        return path_a == path_b

    def _record_transient_retry(
            self,
            task: TransferTask,
            message: str,
    ) -> Tuple[bool, int, float]:
        """
        记录一次瞬态整理失败并计算指数退避时间。

        :param task: 整理任务
        :param message: 本次失败原因
        :return: (是否尚未耗尽可继续重试, 累计瞬态失败次数, 下次重试退避秒数)
        """
        file_key = self._normalize_transient_file_key(task.fileitem)
        if not file_key:
            return False, 0, 0.0
        with job_lock:
            states = self._get_transient_retry_states()
            prev = states.get(file_key) or {}
            fail_count = int(prev.get("count") or 0) + 1
            if fail_count <= self.TRANSIENT_MAX_RETRIES:
                delay = max(
                    float(self.TRANSIENT_RETRY_BACKOFF_BASE) * (2 ** (fail_count - 1)),
                    0.0,
                )
                entry: Dict[str, Any] = {
                    "count": fail_count,
                    "next_retry_at": monotonic() + delay,
                    "download_hash": task.download_hash,
                    "message": message,
                }
                # 非下载器后台任务保存任务副本，供后台整理线程到期自动重投，避免落入重试黑洞
                if not task.download_hash and task.background:
                    entry["retry_task"] = task.model_copy(deep=False)
                states[file_key] = entry
                return True, fail_count, delay
            states.pop(file_key, None)
            return False, fail_count, 0.0

    def _requeue_due_transient_retries(self) -> int:
        """
        扫描并重新投递已到期退避的非下载器瞬态重试任务。

        :return: 本次重新入队的任务数量
        """
        now = monotonic()
        due_tasks: List[TransferTask] = []
        with job_lock:
            states = self._get_transient_retry_states()
            for state in states.values():
                retry_task = state.get("retry_task")
                if not retry_task:
                    continue
                if now < float(state.get("next_retry_at") or 0.0):
                    continue
                # 取出一次后清空 retry_task 防止同轮重复入队；若本次重投再次瞬态失败会由 _record_transient_retry 刷新
                state["retry_task"] = None
                due_tasks.append(retry_task)
        requeued = 0
        for retry_task in due_tasks:
            if self.put_to_queue(retry_task):
                requeued += 1
                logger.info(
                    f"瞬态退避到期，自动重新入队整理：{retry_task.fileitem.path}"
                )
        return requeued

    def _clear_transient_retry(self, fileitem: Optional[FileItem]) -> None:
        """
        清理指定文件已记录的瞬态重试状态。
        """
        file_key = self._normalize_transient_file_key(fileitem)
        if not file_key:
            return
        with job_lock:
            self._get_transient_retry_states().pop(file_key, None)

    def _is_in_transient_backoff(self, fileitem: Optional[FileItem]) -> bool:
        """
        判断指定文件是否正处于瞬态重试退避冷却窗口内。
        """
        file_key = self._normalize_transient_file_key(fileitem)
        if not file_key:
            return False
        with job_lock:
            state = self._get_transient_retry_states().get(file_key)
            if not state:
                return False
            return monotonic() < float(state.get("next_retry_at") or 0.0)

    def _has_pending_transient_retry(self, download_hash: Optional[str]) -> bool:
        """
        判断指定下载种子下是否仍存在未耗尽的瞬态待重试文件。
        """
        if not download_hash:
            return False
        with job_lock:
            return any(
                state.get("download_hash") == download_hash
                for state in self._get_transient_retry_states().values()
            )

    @staticmethod
    def _requires_automatic_category(task: TransferTask) -> bool:
        """
        判断当前整理任务是否需要根据媒体识别结果自动创建类别目录。

        :param task: 整理任务
        :return: 是否必须具备自动分类结果
        """
        target_directory = task.target_directory
        if target_directory and target_directory.media_category:
            return False
        if task.library_category_folder is not None:
            return bool(task.library_category_folder)
        return bool(
            target_directory and target_directory.library_category_folder
        )

    def __init__(self):
        """初始化文件整理处理链。"""
        super().__init__()
        # 主要媒体文件后缀
        self._media_exts = settings.RMT_MEDIAEXT
        # 字幕文件后缀
        self._subtitle_exts = settings.RMT_SUBEXT
        # 音频文件后缀
        self._audio_exts = settings.RMT_AUDIOEXT
        # 可处理的文件后缀（视频文件、字幕、音频文件）
        self._allowed_exts = self._media_exts + self._audio_exts + self._subtitle_exts
        # 待整理任务队列
        self._queue = queue.Queue()
        # 文件整理线程
        self._transfer_threads = []
        # 队列间隔时间（秒）
        self._transfer_interval = 15
        # 事件管理器
        self.jobview = JobManager()
        # 转移成功的文件清单
        self._success_target_files: Dict[str, List[str]] = {}
        # 批次级刮削缓冲，避免同一批多文件入库重复触发目录刮削
        self._scrape_batches: Dict[str, Dict[str, Any]] = {}
        # 瞬态可重试失败的退避状态表
        self._transient_retry_states: Dict[Tuple[str, str], Dict[str, Any]] = {}
        # 已取消的排队整理任务文件键集合
        self._cancelled_file_keys: set[Tuple[str, str]] = set()
        # 后台整理成功后才执行的旧目标清理映射
        self._pending_dest_cleanups: Dict[Tuple[str, str], FileItem] = {}
        # 整理进度进度
        self._progress = ProgressHelper(ProgressKey.FileTransfer)
        # 队列相关状态
        self._threads = []
        self._queue_active = False
        self._active_tasks = 0
        self._processed_num = 0
        self._fail_num = 0
        self._total_num = 0
        # 启动整理任务
        self.__init()

    def __init(self):
        """
        启动文件整理线程
        """
        self._queue_active = True
        for i in range(settings.TRANSFER_THREADS):
            logger.info(f"启动文件整理线程 {i + 1} ...")
            thread = threading.Thread(
                target=self.__start_transfer, name=f"transfer-{i}", daemon=True
            )
            self._threads.append(thread)
            thread.start()

    def __stop(self):
        """
        停止文件整理进程
        """
        self._queue_active = False
        for thread in self._threads:
            thread.join()
        self._threads = []
        logger.info("文件整理线程已停止")

    def on_config_changed(self):
        """配置变更时重启文件整理线程。"""
        self.__stop()
        self.__init()

    def __is_subtitle_file(self, fileitem: FileItem) -> bool:
        """
        判断是否为字幕文件
        """
        if not fileitem.extension:
            return False
        return (
            True if f".{fileitem.extension.lower()}" in self._subtitle_exts else False
        )

    def __is_audio_file(self, fileitem: FileItem) -> bool:
        """
        判断是否为音频文件
        """
        if not fileitem.extension:
            return False
        return True if f".{fileitem.extension.lower()}" in self._audio_exts else False

    def __is_media_file(self, fileitem: FileItem) -> bool:
        """
        判断是否为主要媒体文件
        """
        if fileitem.type == "dir":
            # 蓝光原盘判断
            return StorageChain().is_bluray_folder(fileitem)
        if not fileitem.extension:
            return False
        return True if f".{fileitem.extension.lower()}" in self._media_exts else False

    def __is_allowed_file(self, fileitem: FileItem) -> bool:
        """
        判断是否允许的扩展名
        """
        if not fileitem.extension:
            return False
        return True if f".{fileitem.extension.lower()}" in self._allowed_exts else False

    @staticmethod
    def __is_allow_filesize(fileitem: FileItem, min_filesize: int) -> bool:
        """
        判断是否满足最小文件大小
        """
        return (
            True
            if not min_filesize or (fileitem.size or 0) > min_filesize * 1024 * 1024
            else False
        )

    @staticmethod
    def __is_hidden_or_recycle_path(file_path: Optional[str]) -> bool:
        """
        判断是否隐藏或回收站路径
        """
        if not file_path:
            return False
        normalized_path = file_path.replace("\\", "/")
        return (
            "/@Recycle/" in normalized_path
            or "/#recycle/" in normalized_path
            or "/." in normalized_path
            or "/@eaDir" in normalized_path
        )

    @staticmethod
    def __should_delete_empty_source_directories(
            task: TransferTask,
            delete_mounted_local_disk_empty_dirs: bool,
            mounted_filesystem_cache: Dict[Path, bool],
    ) -> bool:
        """
        判断移动整理后是否应删除源空目录。

        仅在关闭挂载盘空目录清理且源存储为本地时检测文件系统，
        避免默认流程产生额外系统调用。
        """
        if delete_mounted_local_disk_empty_dirs:
            return True
        if task.fileitem.storage != "local":
            return True

        source_directory = (
            Path(task.target_directory.download_path)
            if task.target_directory and task.target_directory.download_path
            else Path(task.fileitem.path).parent
        )
        if source_directory not in mounted_filesystem_cache:
            mounted_filesystem_cache[source_directory] = (
                SystemUtils.is_network_filesystem(
                    source_directory, include_local_fuse=True
                )
            )
        return not mounted_filesystem_cache[source_directory]

    def __default_callback(
            self, task: TransferTask, transferinfo: TransferInfo, /
    ) -> Tuple[bool, str]:
        """
        整理完成后处理
        """
        # 状态
        ret_status = True
        # 错误信息
        ret_message = ""

        def __notify(finish_snapshot: Dict[str, Any]):
            """
            完成时发送消息、移除任务等
            """
            # 更新文件数量
            transferinfo.file_count = finish_snapshot.get("file_count") or 1
            # 更新文件大小
            transferinfo.total_size = (
                finish_snapshot.get("total_size") or task.fileitem.size
            )
            # 发送通知，实时手动整理时不发
            if transferinfo.need_notify and (task.background or not task.manual):
                se_str = None
                if task.mediainfo.type == MediaType.TV:
                    season_episodes = finish_snapshot.get("season_episodes") or []
                    if season_episodes:
                        se_str = f"{task.meta.season} {StringUtils.format_ep(season_episodes)}"
                    else:
                        se_str = f"{task.meta.season}"
                # 发送入库成功消息
                self.send_transfer_message(
                    meta=task.meta,
                    mediainfo=task.mediainfo,
                    transferinfo=transferinfo,
                    season_episode=se_str,
                    episodes_info=task.episodes_info,
                    username=task.username,
                )

        transferhis = TransferHistoryOper()
        target_dir_path = self.__get_transfer_target_dir_path(transferinfo)

        # 转移失败
        if not transferinfo.success:
            err_message = transferinfo.message or ""
            is_intentional_skip = (
                transferinfo.need_notify is False
                and (
                    "跳过正片集数整理" in err_message
                    or "已跳过以避免误覆盖" in err_message
                    or "已跳过以避免衍生文件误覆盖正片" in err_message
                )
            )
            is_existing_overwrite_skip = (
                "当前覆盖模式为不覆盖" in err_message
                or "插件决定不覆盖已有文件" in err_message
                or "按大覆盖小模式跳过覆盖" in err_message
            )
            if transferinfo.is_transient is True:
                is_transient_error = True
            elif transferinfo.is_transient is False:
                is_transient_error = False
            else:
                is_transient_error = self.is_transient_transfer_error(
                    message=transferinfo.message
                )
            # 仅对可被下载器轮询重入或可由后台整理线程到期重投的任务启用静默退避，避免无主任务落入黑洞
            can_schedule_transient_retry = bool(task.download_hash) or (
                bool(task.background) and bool(getattr(self, "_queue_active", False))
            )
            if (
                not task.manual
                and not task.preview
                and is_transient_error
                and can_schedule_transient_retry
            ):
                can_retry, retry_count, delay = self._record_transient_retry(
                    task,
                    transferinfo.message or "",
                )
                if can_retry:
                    logger.warn(
                        f"{task.fileitem.name} 发生瞬态整理错误（第 {retry_count}/"
                        f"{self.TRANSIENT_MAX_RETRIES} 次），将在 {delay:.0f}s 后退避重试，"
                        f"暂不设置已整理标签：{transferinfo.message}"
                    )
                    self.jobview.fail_task(task)
                    return False, transferinfo.message or ""
                logger.warn(
                    f"{task.fileitem.name} 瞬态整理错误重试已耗尽"
                    f"（{self.TRANSIENT_MAX_RETRIES} 次），转为永久终态失败：{transferinfo.message}"
                )
            else:
                self._clear_transient_retry(task.fileitem)
            # 失败时绝不删除旧目标，直接清理待办清理记录
            self._pop_pending_dest_cleanup(task.fileitem)
            logger.warn(f"{task.fileitem.name} 入库失败：{transferinfo.message}")

            # 新增转移失败历史记录
            history = transferhis.add_fail(
                fileitem=task.fileitem,
                mode=transferinfo.transfer_type if transferinfo else "",
                downloader=task.downloader,
                download_hash=task.download_hash,
                meta=task.meta,
                mediainfo=task.mediainfo,
                transferinfo=transferinfo,
            )

            # 特典/样片跳过与媒体库已存在同名文件的策略性跳过，不发 TransferFailed 避免误回滚订阅
            if not is_intentional_skip and not is_existing_overwrite_skip:
                # 整理失败事件
                if self.__is_media_file(task.fileitem):
                    # 主要媒体文件整理失败事件
                    self.eventmanager.send_event(
                        EventType.TransferFailed,
                        {
                            "fileitem": task.fileitem,
                            "meta": task.meta,
                            "mediainfo": task.mediainfo,
                            "transferinfo": transferinfo,
                            "downloader": task.downloader,
                            "download_hash": task.download_hash,
                            "download_history": task.download_history,
                            "transfer_history_id": history.id if history else None,
                        },
                    )
                elif self.__is_subtitle_file(task.fileitem):
                    # 字幕整理失败事件
                    self.eventmanager.send_event(
                        EventType.SubtitleTransferFailed,
                        {
                            "fileitem": task.fileitem,
                            "meta": task.meta,
                            "mediainfo": task.mediainfo,
                            "transferinfo": transferinfo,
                            "downloader": task.downloader,
                            "download_hash": task.download_hash,
                            "transfer_history_id": history.id if history else None,
                        },
                    )
                elif self.__is_audio_file(task.fileitem):
                    # 音频文件整理失败事件
                    self.eventmanager.send_event(
                        EventType.AudioTransferFailed,
                        {
                            "fileitem": task.fileitem,
                            "meta": task.meta,
                            "mediainfo": task.mediainfo,
                            "transferinfo": transferinfo,
                            "downloader": task.downloader,
                            "download_hash": task.download_hash,
                            "transfer_history_id": history.id if history else None,
                        },
                    )

            # 发送失败消息（显式静默跳过的特典/样片不推送失败通知）
            if not is_intentional_skip:
                self.post_message(
                    Notification(
                        mtype=NotificationType.Manual,
                        title=f"{task.mediainfo.title_year} {task.meta.season_episode} 入库失败！",
                        text="\n".join(
                            [
                                f"原因：{transferinfo.message or '未知'}",
                                (
                                    f"如果按钮不可用，可回复：\n```\n/redo {history.id}\n```"
                                    if history
                                    else ""
                                ),
                            ]
                        ).strip(),
                        image=task.mediainfo.get_message_image(),
                        username=task.username,
                        link=settings.MP_DOMAIN("#/history"),
                        buttons=self.build_failed_transfer_buttons(
                            history.id if history else None
                        ),
                    )
                )

            # 设置任务失败
            self.jobview.fail_task(task)

            # 返回失败
            ret_status = False
            ret_message = transferinfo.message

        else:
            # 转移成功，清除该文件的瞬态失败重试状态
            self._clear_transient_retry(task.fileitem)
            is_size_overwrite_skip = (
                transferinfo.target_item is None
                and not transferinfo.file_list_new
                and "已跳过覆盖" in (transferinfo.message or "")
            )
            logger.info(f"{task.fileitem.name} 入库成功：{target_dir_path or ''}")

            # 新增task转移成功历史记录（size 策略性跳过时 target_item 为 None，绝不污染 dest_fileitem）
            history = transferhis.add_success(
                fileitem=task.fileitem,
                mode=transferinfo.transfer_type if transferinfo else "",
                downloader=task.downloader,
                download_hash=task.download_hash,
                meta=task.meta,
                mediainfo=task.mediainfo,
                transferinfo=transferinfo,
            )

            if is_size_overwrite_skip:
                # 策略性跳过未新建或改动目标文件，不误发入库完成/刮削事件，也不删旧目标
                self._pop_pending_dest_cleanup(task.fileitem)
                self.jobview.finish_task(task)
            else:
                # 新转移已真实成功落盘，若存在后台待清理旧目标且路径与新目标不同，安全清理旧产物
                pending_cleanup = self._pop_pending_dest_cleanup(task.fileitem)
                if pending_cleanup and not self._is_same_fileitem_target(
                    pending_cleanup, transferinfo.target_item
                ):
                    try:
                        StorageChain().delete_media_file(pending_cleanup)
                    except Exception as cleanup_err:
                        logger.warn(
                            f"清理旧整理目标失败（新文件已入库）：{pending_cleanup.path} - {cleanup_err}"
                        )

                # task整理完成事件
                if self.__is_media_file(task.fileitem):
                    # 主要媒体文件整理完成事件
                    self.eventmanager.send_event(
                        EventType.TransferComplete,
                        {
                            "fileitem": task.fileitem,
                            "meta": task.meta,
                            "mediainfo": task.mediainfo,
                            "transferinfo": transferinfo,
                            "downloader": task.downloader,
                            "download_hash": task.download_hash,
                            "transfer_history_id": history.id if history else None,
                        },
                    )
                elif self.__is_subtitle_file(task.fileitem):
                    # 字幕整理完成事件
                    self.eventmanager.send_event(
                        EventType.SubtitleTransferComplete,
                        {
                            "fileitem": task.fileitem,
                            "meta": task.meta,
                            "mediainfo": task.mediainfo,
                            "transferinfo": transferinfo,
                            "downloader": task.downloader,
                            "download_hash": task.download_hash,
                            "transfer_history_id": history.id if history else None,
                        },
                    )
                elif self.__is_audio_file(task.fileitem):
                    # 音频文件整理完成事件
                    self.eventmanager.send_event(
                        EventType.AudioTransferComplete,
                        {
                            "fileitem": task.fileitem,
                            "meta": task.meta,
                            "mediainfo": task.mediainfo,
                            "transferinfo": transferinfo,
                            "downloader": task.downloader,
                            "download_hash": task.download_hash,
                            "transfer_history_id": history.id if history else None,
                        },
                    )

                # task登记转移成功文件清单
                target_files = list(transferinfo.file_list_new or [])
                if target_dir_path:
                    with job_lock:
                        if self._success_target_files.get(target_dir_path):
                            self._success_target_files[target_dir_path].extend(target_files)
                        else:
                            self._success_target_files[target_dir_path] = list(target_files)

                # 设置任务成功
                self.jobview.finish_task(task)

                # 登记批次级刮削目标
                self.__record_scrape_target(task, transferinfo)
                # 立即模式下每个主媒体任务成功结算即发送刮削事件，不等整批或同作业剩余任务结束（#7415）
                if self.__should_scrape_immediately(task):
                    self.__send_metadata_scrape_event(task, transferinfo)

        # 全部整理完成且有成功的任务时，通过原子领奖确保只发送一次完成通知
        finish_snapshot = self.jobview.claim_job_finish(task)
        if finish_snapshot is not None:
            # 更新文件清单
            with job_lock:
                if target_dir_path:
                    transferinfo.file_list_new = self._success_target_files.pop(
                        target_dir_path, []
                    )
                else:
                    transferinfo.file_list_new = transferinfo.file_list_new or []
            __notify(finish_snapshot)

        # 只要该种子的所有任务都已整理完成且无瞬态待重试文件，则设置种子状态为已整理
        self.__mark_torrent_completed_if_done(task.download_hash, task.downloader)

        # 移动模式，全部成功时通过原子领奖确保只删除一次空目录和种子文件
        if transferinfo.transfer_type in ["move"]:
            tasks = self.jobview.claim_job_cleanup(task)
            if tasks:
                system_config_oper = SystemConfigOper()
                # 获取整理屏蔽词(本地 + 远程同步追加)
                transfer_exclude_words = WordsHelper.get_merged_words(
                    SystemConfigKey.TransferExcludeWords
                )
                # 挂载盘空目录清理默认开启
                delete_mounted_local_disk_empty_dirs = system_config_oper.get(
                    SystemConfigKey.MountedLocalDiskDeleteEmptyDirs
                ) is not False
                mounted_filesystem_cache: Dict[Path, bool] = {}
                processed_hashes = set()
                for t in tasks:
                    if t.download_hash and t.download_hash not in processed_hashes:
                        # 检查该种子的所有任务（跨作业）是否都已成功
                        if (
                            self.jobview.is_torrent_success(t.download_hash)
                            and not self._has_pending_transient_retry(t.download_hash)
                        ):
                            processed_hashes.add(t.download_hash)
                            if self._can_delete_torrent(
                                    t.download_hash, t.downloader, transfer_exclude_words
                            ):
                                # 移除种子及文件
                                if self.remove_torrents(
                                        t.download_hash, downloader=t.downloader
                                ):
                                    logger.info(
                                        f"移动模式删除种子成功：{t.download_hash}"
                                    )
                    if (
                            not t.download_hash
                            and t.fileitem
                            and self.__should_delete_empty_source_directories(
                                t,
                                delete_mounted_local_disk_empty_dirs,
                                mounted_filesystem_cache,
                            )
                    ):
                        # 删除剩余空目录
                        StorageChain().delete_media_file(t.fileitem, delete_self=False)

        return ret_status, ret_message

    def __get_transfer_target_dir_path(
            self, transferinfo: Optional[TransferInfo]
    ) -> Optional[str]:
        """
        获取整理目标目录路径，兼容 OpenList 等成功后目录项短时间不可见的存储。
        """
        if not transferinfo:
            return None
        if transferinfo.target_diritem and transferinfo.target_diritem.path:
            return transferinfo.target_diritem.path
        if transferinfo.target_item and transferinfo.target_item.path:
            return Path(transferinfo.target_item.path).parent.as_posix()
        if transferinfo.file_list_new:
            return Path(transferinfo.file_list_new[0]).parent.as_posix()
        return None

    def put_to_queue(self, task: TransferTask) -> bool:
        """
        添加到待整理队列
        :param task: 任务信息
        :return: True表示任务已添加到队列，False表示任务无效或已存在（重复）
        """
        if not task:
            return False
        # 新入队时清除历史取消标记，避免重新提交同文件被误拦
        self._clear_file_cancelled(task.fileitem)
        # 维护整理任务视图，如果任务已存在则不添加到队列
        if not self.__put_to_jobview(task):
            return False
        self.__register_scrape_batch_task(task)
        # 添加到队列
        self._queue.put(TransferQueue(task=task, callback=self.__default_callback))
        return True

    def __put_to_jobview(self, task: TransferTask) -> bool:
        """
        添加到作业视图
        :return: True表示任务已添加，False表示任务无效或已存在（重复）
        """
        return self.jobview.add_task(task)

    def __mark_torrent_completed_if_done(
            self,
            download_hash: Optional[str],
            downloader: Optional[str],
            history_exists: bool = True,
    ):
        """
        当同一种子的任务都已结束且种子已完成下载时，回写下载器已整理标签。
        """
        if (
                not history_exists
                or not download_hash
                or self._has_pending_transient_retry(download_hash)
                or not self.jobview.is_torrent_done(download_hash)
        ):
            return
        # 作业视图只包含已登记的整理任务；多集种子部分文件先下载完成时，
        # 剩余文件尚未产生任务，此时打已整理标签会使下载器轮询永久跳过
        # 剩余文件（#6009），因此必须确认种子已整体下载完成。
        if not self.__is_torrent_download_completed(download_hash, downloader):
            logger.debug(
                f"种子 {download_hash} 尚未下载完成或状态未知，暂不设置已整理标签"
            )
            return
        if not self.jobview.is_torrent_done(download_hash):
            logger.debug(
                f"种子 {download_hash} 存在新登记的整理任务，暂不设置已整理标签"
            )
            return
        self.transfer_completed(hashs=download_hash, downloader=downloader)

    def __is_torrent_download_completed(
            self, download_hash: str, downloader: Optional[str]
    ) -> bool:
        """
        检查种子在下载器中是否已完成下载；查询不到或查询失败时视为未完成，
        留待下载器定时轮询兜底，避免误打已整理标签。
        """
        try:
            torrents = self.list_torrents(hashs=download_hash, downloader=downloader)
            if not torrents:
                return False
            return all((torrent.progress or 0) >= 100 for torrent in torrents)
        except Exception as e:
            logger.error(f"检查种子 {download_hash} 下载进度失败：{e}")
            return False

    @staticmethod
    def __scrape_batch_aggregation_enabled() -> bool:
        """
        判断是否启用批次级刮削聚合。
        默认关闭（逐主媒体文件入库后立即发送刮削事件），显式开启时整批结束后统一发送。
        """
        return bool(getattr(settings, "TRANSFER_SCRAPE_BATCH_AGGREGATION", False))

    def __should_scrape_immediately(self, task: TransferTask) -> bool:
        """
        判断任务完成后是否立即发送刮削事件。
        非批次任务始终立即发送；批次任务仅在关闭批次聚合（默认）时立即发送。
        """
        return (
            not task
            or not task.transfer_batch_id
            or not self.__scrape_batch_aggregation_enabled()
        )

    def __send_metadata_scrape_event(
            self, task: TransferTask, transferinfo: TransferInfo
    ):
        """
        发送元数据刮削事件，保持对外事件载荷兼容。
        """
        if (
                not task
                or not transferinfo
                or not transferinfo.need_scrape
                or not self.__is_media_file(task.fileitem)
        ):
            return

        target_diritem = transferinfo.target_diritem
        if not target_diritem:
            return

        self.eventmanager.send_event(
            EventType.MetadataScrape,
            {
                "meta": task.meta,
                "mediainfo": task.mediainfo,
                "fileitem": target_diritem,
                "file_list": list(transferinfo.file_list_new or []),
                "overwrite": False,
            },
        )

    def __register_scrape_batch_task(self, task: TransferTask):
        """
        登记批次任务。刮削事件只在批次关闭且任务全部完成后统一发送。
        """
        if not task or not task.transfer_batch_id:
            return
        with job_lock:
            batch = self._scrape_batches.setdefault(
                task.transfer_batch_id,
                {
                    "pending": set(),
                    "targets": {},
                    "closed": False,
                },
            )
            batch["pending"].add(task.fileitem.path)

    def __close_scrape_batch(self, batch_id: Optional[str]):
        """
        标记批次不再接收新任务，并尝试发送已聚合的刮削事件。
        """
        if not batch_id:
            return
        with job_lock:
            batch = self._scrape_batches.setdefault(
                batch_id,
                {
                    "pending": set(),
                    "targets": {},
                    "closed": False,
                },
            )
            batch["closed"] = True
        self.__flush_scrape_batch_if_ready(batch_id)

    def __record_scrape_target(self, task: TransferTask, transferinfo: TransferInfo):
        """
        记录批次内需要刮削的目标文件，按目标媒体根目录聚合。
        """
        if (
                not task
                or not task.transfer_batch_id
                or not transferinfo
                or not transferinfo.need_scrape
                or not self.__is_media_file(task.fileitem)
        ):
            return

        # 默认逐文件立即发送，不再登记批次汇总目标，避免批次收尾重复发送
        if not self.__scrape_batch_aggregation_enabled():
            return

        target_diritem = transferinfo.target_diritem
        if not target_diritem:
            return

        target_files = transferinfo.file_list_new or []
        target_key = (target_diritem.storage, target_diritem.path)
        with job_lock:
            batch = self._scrape_batches.setdefault(
                task.transfer_batch_id,
                {
                    "pending": set(),
                    "targets": {},
                    "closed": False,
                },
            )
            target = batch["targets"].setdefault(
                target_key,
                {
                    "fileitem": target_diritem,
                    "meta": task.meta,
                    "mediainfo": task.mediainfo,
                    "files": [],
                    "overwrite": False,
                },
            )
            if not target.get("meta"):
                target["meta"] = task.meta
            if not target.get("mediainfo"):
                target["mediainfo"] = task.mediainfo
            for target_file in target_files:
                if target_file and target_file not in target["files"]:
                    target["files"].append(target_file)

    def __finish_scrape_batch_task(self, task: TransferTask):
        """
        标记批次内单个任务已结束。
        """
        if not task or not task.transfer_batch_id:
            return
        with job_lock:
            batch = self._scrape_batches.get(task.transfer_batch_id)
            if not batch:
                return
            batch["pending"].discard(task.fileitem.path)
        self.__flush_scrape_batch_if_ready(task.transfer_batch_id)

    def __flush_scrape_batch_if_ready(self, batch_id: Optional[str]):
        """
        批次任务全部结束后发送聚合后的刮削事件。
        """
        if not batch_id:
            return

        with job_lock:
            batch = self._scrape_batches.get(batch_id)
            if (
                    not batch
                    or not batch.get("closed")
                    or batch.get("pending")
            ):
                return
            targets = list(batch.get("targets", {}).values())
            self._scrape_batches.pop(batch_id, None)

        for target in targets:
            fileitem = target.get("fileitem")
            if not fileitem:
                continue
            file_list = list(dict.fromkeys(target.get("files") or []))
            self.eventmanager.send_event(
                EventType.MetadataScrape,
                {
                    "meta": target.get("meta"),
                    "mediainfo": target.get("mediainfo"),
                    "fileitem": fileitem,
                    "file_list": file_list,
                    "overwrite": target.get("overwrite", False),
                },
            )

    def remove_from_queue(self, fileitem: FileItem):
        """
        从待整理队列移除并标记取消，阻止工作线程继续执行已出队/排队中的旧任务
        """
        if not fileitem:
            return
        self._mark_file_cancelled(fileitem)
        self._pop_pending_dest_cleanup(fileitem)
        self.jobview.remove_task(fileitem)

    def clear_queue(self) -> Dict[str, int]:
        """
        批量停止并清空整理队列：移除所有待整理（waiting）任务，并向运行中（running）任务发送停止信号。
        """
        jobs = self.get_queue_tasks()
        cancelled = 0
        stopping = 0
        seen_keys: set[Tuple[str, str]] = set()
        for job in jobs or []:
            for task in list(getattr(job, "tasks", None) or []):
                fileitem = getattr(task, "fileitem", None)
                if not fileitem:
                    continue
                file_key = self._normalize_transient_file_key(fileitem)
                if file_key:
                    if file_key in seen_keys:
                        continue
                    seen_keys.add(file_key)
                state = getattr(task, "state", None)
                if state == "waiting":
                    self._mark_file_cancelled(fileitem)
                    self._pop_pending_dest_cleanup(fileitem)
                    self.jobview.remove_task(fileitem)
                    if fileitem.path:
                        global_vars.stop_transfer(fileitem.path)
                    cancelled += 1
                elif state == "running":
                    self._mark_file_cancelled(fileitem)
                    self._pop_pending_dest_cleanup(fileitem)
                    if fileitem.path:
                        global_vars.stop_transfer(fileitem.path)
                    stopping += 1
        return {
            "cancelled": cancelled,
            "stopping": stopping,
        }

    def __start_job_execution(self, task: TransferTask):
        """在作业视图支持执行租约时标记主程序任务开始执行。"""
        marker = getattr(self.jobview, "start_execution", None)
        if marker:
            marker(task)

    def __finish_job_execution(self, task: TransferTask):
        """在作业视图支持执行租约时标记主程序任务结束执行。"""
        marker = getattr(self.jobview, "finish_execution", None)
        if marker:
            marker(task)

    def __expire_stale_transfer_tasks(self):
        """清理外部接管后失去状态心跳的运行中整理任务。"""
        timeout_minutes = max(int(settings.TRANSFER_TASK_TIMEOUT), 0)
        expire_tasks = getattr(self.jobview, "expire_stale_running_tasks", None)
        expired_tasks = (
            expire_tasks(timeout_seconds=timeout_minutes * 60)
            if expire_tasks
            else []
        )
        for fileitem, inactive_seconds in expired_tasks:
            logger.error(
                f"整理任务 {fileitem.path} 已连续 {inactive_seconds // 60} 分钟无状态心跳，"
                "已标记失败并从整理队列视图清理"
            )

    def __fail_transfer_task(self, task: TransferTask):
        """
        标记异常整理任务失败并清理作业视图
        """
        self.jobview.fail_unfinished_task(task)
        self.jobview.try_remove_job(task)
        self.__finish_scrape_batch_task(task)

    def __start_transfer(self):
        """
        处理队列
        """
        while not global_vars.is_system_stopped and self._queue_active:
            try:
                item: TransferQueue = self._queue.get(
                    block=True, timeout=self._transfer_interval
                )
                if not item:
                    continue

                task = item.task
                if not task:
                    self._queue.task_done()
                    continue

                # 文件信息
                fileitem = task.fileitem
                # 取出后立即检查取消标记与作业视图存在性，确保已从队列删除的任务不会再执行
                has_in_jobview = (
                    self.jobview.has_task(fileitem)
                    if hasattr(self.jobview, "has_task")
                    else True
                )
                if self._is_file_cancelled(fileitem) or not has_in_jobview:
                    logger.info(f"整理任务已取消或移出队列，跳过执行：{fileitem.path}")
                    self._clear_file_cancelled(fileitem)
                    self._pop_pending_dest_cleanup(fileitem)
                    self.jobview.remove_task(fileitem)
                    self.__finish_scrape_batch_task(task)
                    self._queue.task_done()
                    continue

                with task_lock:
                    # 获取当前最新总数
                    current_total = self.jobview.total()
                    # 更新总数，取当前总数和当前已处理+运行中+队列中的最大值
                    self._total_num = max(self._total_num, current_total)

                    # 如果当前没有在运行的任务且处理数为0，说明是一个新序列的开始
                    if self._active_tasks == 0 and self._processed_num == 0:
                        logger.info("开始整理队列处理...")
                        # 启动进度
                        self._progress.start()
                        # 重置计数
                        self._processed_num = 0
                        self._fail_num = 0
                        __process_msg = (
                            f"开始整理队列处理，当前共 {self._total_num} 个文件 ..."
                        )
                        logger.info(__process_msg)
                        self._progress.update(value=0, text=__process_msg)
                    # 增加运行中的任务数
                    self._active_tasks += 1

                try:
                    self.__start_job_execution(task)
                    # 更新进度
                    __process_msg = f"正在整理 {fileitem.name} ..."
                    logger.info(__process_msg)
                    with task_lock:
                        self._progress.update(
                            value=(self._processed_num / self._total_num * 100)
                            if self._total_num
                            else 0,
                            text=__process_msg,
                        )
                    # 整理
                    state, err_msg = self.__handle_transfer(
                        task=task, callback=item.callback
                    )

                    with task_lock:
                        if not state:
                            # 任务失败
                            self._fail_num += 1
                        # 更新进度
                        self._processed_num += 1
                        __process_msg = f"{fileitem.name} 整理完成"
                        logger.info(__process_msg)
                        self._progress.update(
                            value=(self._processed_num / self._total_num * 100)
                            if self._total_num
                            else 100,
                            text=__process_msg,
                        )
                except Exception as e:
                    logger.error(
                        f"{fileitem.name} 整理任务处理出现错误：{e} - {traceback.format_exc()}"
                    )
                    self.__fail_transfer_task(task)
                    with task_lock:
                        self._processed_num += 1
                        self._fail_num += 1
                finally:
                    self.__finish_job_execution(task)
                    self._queue.task_done()
                    with task_lock:
                        # 减少运行中的任务数
                        self._active_tasks -= 1
                        # 检查是否所有任务都已完成且队列为空
                        if self._active_tasks == 0 and self._queue.empty():
                            # 结束进度
                            __end_msg = f"整理队列处理完成，共整理 {self._processed_num} 个文件，失败 {self._fail_num} 个"
                            logger.info(__end_msg)
                            self._progress.update(value=100, text=__end_msg)
                            self._progress.end()
                            # 重置计数，_total_num 一并归零，否则会作为历史最大值一直
                            # 累积，令后续批次的「当前共 N 个文件」与进度百分比失真
                            self._total_num = 0
                            self._processed_num = 0
                            self._fail_num = 0

            except queue.Empty:
                # 即使队列空了，如果还有任务在运行，也不应该结束进度
                # 这部分逻辑已经在 finally 的 active_tasks == 0 中处理了
                self.__expire_stale_transfer_tasks()
                self._requeue_due_transient_retries()
                continue
            except Exception as e:
                logger.error(f"整理队列处理出现错误：{e} - {traceback.format_exc()}")

    @staticmethod
    def _create_preview_cache() -> Dict[str, Dict[Any, Any]]:
        """创建单次预览请求作用域内的临时缓存容器。"""
        return {
            "download_history": {},
            "subscribe_custom_words": {},
            "mediainfo": {},
            "supplement_mediainfo": {},
            "transfer_history": {},
            "tmdb_episodes": {},
            "target_directory": {},
            "storage_oper": {},
            "opers": {},
        }

    @staticmethod
    def _clone_preview_mediainfo(
            mediainfo: Optional[MediaInfo],
    ) -> Optional[MediaInfo]:
        """拷贝媒体信息浅副本，避免预览缓存对象在多集间被原地修改。"""
        return copy(mediainfo) if mediainfo is not None else None

    @staticmethod
    def _build_preview_media_cache_key(
            task: TransferTask,
            history_year_conflict: bool,
    ) -> Tuple[Any, ...]:
        """构造预览模式媒体识别缓存键，确保不同标题/年份/来源独立识别。"""
        download_history = task.download_history
        if download_history:
            download_history_key: Any = (
                history_year_conflict,
                getattr(download_history, "type", None),
                getattr(download_history, "media_id", None),
                getattr(download_history, "tmdbid", None),
                getattr(download_history, "doubanid", None),
                getattr(download_history, "bangumiid", None),
                getattr(download_history, "anilistid", None),
                getattr(download_history, "media_source", None),
                getattr(download_history, "episode_group", None),
                getattr(download_history, "media_category", None),
            )
        else:
            download_history_key = None

        return (
            getattr(task.meta, "name", None),
            getattr(task.meta, "year", None),
            getattr(task.meta, "type", None),
            task.media_source,
            getattr(task.meta, "tmdbid", None),
            getattr(task.meta, "doubanid", None),
            getattr(task.meta, "bangumiid", None),
            getattr(task.meta, "anilistid", None),
            download_history_key,
        )

    @staticmethod
    def _build_preview_supplement_cache_key(
            mediainfo: MediaInfo,
            meta: Optional[MetaBase],
    ) -> Tuple[Any, ...]:
        """构造预指定媒体在预览模式下的 TMDB 辅助补充缓存键。"""
        return (
            getattr(mediainfo, "source", None),
            getattr(mediainfo, "type", None),
            getattr(mediainfo, "tmdb_id", None),
            getattr(mediainfo, "douban_id", None),
            getattr(mediainfo, "bangumi_id", None),
            getattr(mediainfo, "media_id", None),
            getattr(mediainfo, "season", None),
            getattr(mediainfo, "episode_group", None),
            getattr(meta, "type", None),
            getattr(meta, "year", None),
        )

    @staticmethod
    def _build_preview_directory_cache_key(task: TransferTask) -> Tuple[Any, ...]:
        """构造预览模式目标目录匹配缓存键。"""
        media = task.mediainfo
        media_key = (
            getattr(media, "type", None),
            getattr(media, "category", None),
            getattr(media, "tmdb_id", None),
            getattr(media, "douban_id", None),
            getattr(media, "bangumi_id", None),
            getattr(media, "media_id", None),
        )
        src_path = Path(task.fileitem.path)
        src_scope = (
            src_path.as_posix()
            if task.fileitem.type == "dir"
            else src_path.parent.as_posix()
        )
        target_path_key = (
            task.target_path.as_posix()
            if isinstance(task.target_path, Path)
            else task.target_path
        )
        return (
            media_key,
            task.fileitem.storage,
            src_scope,
            target_path_key,
            task.target_storage,
        )

    @staticmethod
    def _select_storage_oper(
            storage: Optional[str],
            preview_cache: Optional[Dict[str, Any]] = None,
    ) -> Any:
        """广播存储操作器选择事件，预览模式下按存储名称复用单次请求缓存。"""
        storage_oper_cache = (
            preview_cache.setdefault("storage_oper", {})
            if preview_cache is not None
            else None
        )
        if storage_oper_cache is not None and storage in storage_oper_cache:
            return storage_oper_cache[storage]

        oper = None
        event_data = StorageOperSelectionEventData(storage=storage)
        event = eventmanager.send_event(
            ChainEventType.StorageOperSelection, event_data
        )
        if event and event.event_data:
            event_data = event.event_data
            if event_data.storage_oper:
                oper = event_data.storage_oper

        if storage_oper_cache is not None:
            storage_oper_cache[storage] = oper
        return oper

    @staticmethod
    def _supports_preview_cache(handler: Callable) -> bool:
        """检查处理函数是否接收 preview_cache 参数，兼容测试替身签名。"""
        try:
            sig = inspect.signature(handler)
            return "preview_cache" in sig.parameters or any(
                param.kind == inspect.Parameter.VAR_KEYWORD
                for param in sig.parameters.values()
            )
        except (TypeError, ValueError):
            return False

    @staticmethod
    def _has_history_media_identity(
            download_history: Optional[DownloadHistory],
    ) -> bool:
        """
        判断下载历史记录是否携带可直接用于精准识别的媒体 ID。
        """
        if not download_history:
            return False
        return bool(
            download_history.media_id
            or download_history.tmdbid
            or download_history.doubanid
            or download_history.bangumiid
            or download_history.anilistid
        )

    @staticmethod
    def _resolve_history_media_type(
            download_history: DownloadHistory,
            *,
            default: Optional[MediaType] = MediaType.TV,
    ) -> Optional[MediaType]:
        """
        安全解析下载历史中记录的媒体类型，异常或缺失时回退默认值。
        """
        try:
            return MediaType(download_history.type)
        except (TypeError, ValueError):
            return default

    def _resolve_mediainfo_from_download_history(
            self,
            download_history: Optional[DownloadHistory],
            *,
            meta: Optional[MetaBase] = None,
            file_name: Optional[str] = None,
            media_source: Optional[str] = None,
            preview: bool = False,
            fallback_to_meta: bool = True,
            history_year_conflict: Optional[bool] = None,
    ) -> Tuple[Optional[MediaInfo], Optional[str]]:
        """
        统一协调下载历史与元数据识别媒体信息，并完成补图、自定义类别与下载用户回填。

        同时服务于下载器批量整理（process）和单任务整理（__handle_transfer），
        避免两处维护独立回填逻辑导致的类型容错、补图时机和分类覆盖分叉。
        """
        username = (
            download_history.username
            if download_history and download_history.username
            else None
        )
        if history_year_conflict is None:
            history_year_conflict = (
                self._is_movie_year_conflict(meta, download_history)
                if download_history and meta
                else False
            )

        mediainfo: Optional[MediaInfo] = None
        need_obtain_images = False
        if (
                download_history
                and self._has_history_media_identity(download_history)
                and not history_year_conflict
        ):
            # 下载记录中已存在识别信息
            mediainfo = self.recognize_media(
                mtype=self._resolve_history_media_type(download_history),
                tmdbid=download_history.tmdbid,
                doubanid=download_history.doubanid,
                bangumiid=download_history.bangumiid,
                anilistid=download_history.anilistid,
                source=download_history.media_source,
                mediaid=download_history.media_id,
                episode_group=download_history.episode_group,
            )
            need_obtain_images = not preview
        elif fallback_to_meta and meta is not None:
            if history_year_conflict and download_history:
                logger.info(
                    f"{file_name or ''} 文件年份 {meta.year} 与下载记录年份 "
                    f"{download_history.year} 不一致，按文件名重新识别"
                )
            recognize_kwargs: Dict[str, Any] = {"obtain_images": not preview}
            if media_source:
                recognize_kwargs["source"] = media_source
            mediainfo = MediaChain().recognize_by_meta(meta, **recognize_kwargs)

        # 按名称识别时已在识别链路补图，这里只补齐显式 ID 识别的场景。
        if mediainfo and need_obtain_images and not preview:
            self.obtain_images(mediainfo=mediainfo)

        if mediainfo and download_history and download_history.media_category:
            mediainfo.category = download_history.media_category

        if mediainfo and media_source:
            mediainfo.scrape_source = media_source

        return mediainfo, username

    def __handle_transfer(
            self,
            task: TransferTask,
            callback: Optional[Callable] = None,
            preview_cache: Optional[Dict[str, Any]] = None,
    ) -> Optional[Tuple[bool, str]]:
        """
        处理整理任务
        """
        try:
            if not task.preview and self._is_file_cancelled(task.fileitem):
                logger.info(f"整理任务已取消，终止处理：{task.fileitem.path}")
                self._clear_file_cancelled(task.fileitem)
                self._pop_pending_dest_cleanup(task.fileitem)
                self.jobview.remove_task(task.fileitem)
                return False, f"{task.fileitem.name} 已取消"
            # 识别
            if preview_cache is not None:
                opers_cache = preview_cache.setdefault("opers", {})
                transferhis = opers_cache.get("transferhis")
                if transferhis is None:
                    transferhis = TransferHistoryOper()
                    opers_cache["transferhis"] = transferhis
            else:
                transferhis = TransferHistoryOper()
            mediainfo = task.mediainfo
            mediainfo_changed = False
            supplemented_from_cache = False
            # 无论 mediainfo 是否预载，均从下载历史补全任务归属用户，保障个人订阅整理通知隔离
            if not task.username and task.download_history and task.download_history.username:
                task.username = task.download_history.username
            media_cache = (
                preview_cache.setdefault("mediainfo", {})
                if preview_cache is not None
                else None
            )
            media_cache_key: Optional[Tuple[Any, ...]] = None
            if not mediainfo:
                download_history = task.download_history
                history_year_conflict = (
                    self._is_movie_year_conflict(task.meta, download_history)
                    if download_history
                    else False
                )
                # 下载用户
                if download_history:
                    task.username = download_history.username

                if media_cache is not None:
                    media_cache_key = self._build_preview_media_cache_key(
                        task, history_year_conflict
                    )
                    if media_cache_key in media_cache:
                        cached_media = media_cache[media_cache_key]
                        if cached_media is None:
                            return False, "未识别到媒体信息"
                        mediainfo = self._clone_preview_mediainfo(cached_media)
                        mediainfo_changed = True
                        supplemented_from_cache = True

                if not mediainfo:
                    mediainfo, resolved_username = self._resolve_mediainfo_from_download_history(
                        download_history,
                        meta=task.meta,
                        file_name=task.fileitem.name,
                        media_source=task.media_source,
                        preview=bool(task.preview),
                        fallback_to_meta=True,
                        history_year_conflict=history_year_conflict,
                    )
                    if resolved_username and not task.username:
                        task.username = resolved_username

                    if not mediainfo:
                        if media_cache is not None and media_cache_key is not None:
                            media_cache[media_cache_key] = None
                        if task.preview:
                            return False, "未识别到媒体信息"
                        # 新增整理失败历史记录
                        his = transferhis.add_fail(
                            fileitem=task.fileitem,
                            mode=task.transfer_type,
                            meta=task.meta,
                            downloader=task.downloader,
                            download_hash=task.download_hash,
                        )
                        # 存在关联下载历史且携带媒体身份时，补发整理失败事件以便订阅撤回已完成标记
                        if (
                            self.__is_media_file(task.fileitem)
                            and download_history
                            and self._has_history_media_identity(download_history)
                        ):
                            event_mgr = getattr(self, "eventmanager", None)
                            if event_mgr is not None:
                                event_mgr.send_event(
                                    EventType.TransferFailed,
                                    {
                                        "fileitem": task.fileitem,
                                        "meta": task.meta,
                                        "mediainfo": None,
                                        "transferinfo": TransferInfo(
                                            success=False,
                                            fileitem=task.fileitem,
                                            transfer_type=task.transfer_type,
                                            message="未识别到媒体信息",
                                            is_transient=False,
                                        ),
                                        "downloader": task.downloader,
                                        "download_hash": task.download_hash,
                                        "download_history": download_history,
                                        "transfer_history_id": his.id if his else None,
                                    },
                                )
                        self.post_message(
                            Notification(
                                mtype=NotificationType.Manual,
                                title=f"{task.fileitem.name} 未识别到媒体信息，无法入库！",
                                text=(
                                    "原因：未识别到媒体信息\n"
                                    "如果按钮不可用，可回复：\n"
                                    f"```\n/redo {his.id}\n/redo {his.id} [tmdbid]|[类型]\n```\n"
                                    "自动重试或手动识别整理。"
                                ),
                                username=task.username,
                                link=settings.MP_DOMAIN("#/history"),
                                buttons=self.build_failed_transfer_buttons(
                                    his.id if his else None
                                ),
                            )
                        )
                        # 任务失败，直接移除task
                        self.jobview.remove_task(task.fileitem)
                        self.__mark_torrent_completed_if_done(
                            task.download_hash, task.downloader
                        )

                        return False, "未识别到媒体信息"

                    mediainfo_changed = True

            # TMDB 仅作为辅助信息合并，不能改变原识别源的主身份和标题。
            if not supplemented_from_cache:
                if media_cache is not None and media_cache_key is not None:
                    mediainfo = MediaChain().supplement_tmdb_info(mediainfo, task.meta)
                    media_cache[media_cache_key] = self._clone_preview_mediainfo(
                        mediainfo
                    )
                elif preview_cache is not None:
                    supplement_cache = preview_cache.setdefault(
                        "supplement_mediainfo", {}
                    )
                    supplement_key = self._build_preview_supplement_cache_key(
                        mediainfo, task.meta
                    )
                    if supplement_key in supplement_cache:
                        mediainfo = self._clone_preview_mediainfo(
                            supplement_cache[supplement_key]
                        )
                    else:
                        mediainfo = MediaChain().supplement_tmdb_info(
                            mediainfo, task.meta
                        )
                        supplement_cache[supplement_key] = (
                            self._clone_preview_mediainfo(mediainfo)
                        )
                else:
                    mediainfo = MediaChain().supplement_tmdb_info(mediainfo, task.meta)
            task.mediainfo = mediainfo

            # 只有 TMDB 主源沿用历史 TMDB 标题，避免辅助 ID 改写其它识别源标题。
            if (
                    not settings.SCRAP_FOLLOW_TMDB
                    and normalize_media_source(mediainfo.source) == "themoviedb"
            ):
                if preview_cache is not None:
                    transfer_his_cache = preview_cache.setdefault(
                        "transfer_history", {}
                    )
                    transfer_his_key = (mediainfo.tmdb_id, mediainfo.type.value)
                    if transfer_his_key in transfer_his_cache:
                        transfer_history = transfer_his_cache[transfer_his_key]
                    else:
                        transfer_history = transferhis.get_by_type_tmdbid(
                            tmdbid=mediainfo.tmdb_id, mtype=mediainfo.type.value
                        )
                        transfer_his_cache[transfer_his_key] = transfer_history
                else:
                    transfer_history = transferhis.get_by_type_tmdbid(
                        tmdbid=mediainfo.tmdb_id, mtype=mediainfo.type.value
                    )
                if transfer_history and mediainfo.title != transfer_history.title:
                    mediainfo.title = transfer_history.title
                    mediainfo_changed = True

            if mediainfo_changed:
                # 更新任务信息
                task.mediainfo = mediainfo
                # 更新队列任务
                if not self.jobview.migrate_task(task):
                    logger.info(f"{task.fileitem.name} 已存在整理任务，跳过重复处理")
                    return False, f"{task.fileitem.name} 已在整理队列中"

            # 获取集数据
            if (
                    task.mediainfo.type == MediaType.TV
                    and task.mediainfo.tmdb_id
                    and not task.episodes_info
            ):
                # 多季合集下优先使用单文件自身的 task.meta.season_seq（兼容 S00 特别篇）
                season_num = None
                if task.meta and getattr(task.meta, "season_seq", None):
                    season_seq = str(task.meta.season_seq).strip()
                    if season_seq.isdigit():
                        season_num = int(season_seq)
                if season_num is None and task.meta and getattr(task.meta, "begin_season", None) is not None:
                    season_num = int(task.meta.begin_season)
                if season_num is None:
                    season_num = task.mediainfo.season
                # 默认值1
                if season_num is None:
                    season_num = 1
                if preview_cache is not None:
                    episodes_cache = preview_cache.setdefault("tmdb_episodes", {})
                    episodes_key = (
                        task.mediainfo.tmdb_id,
                        season_num,
                        task.mediainfo.episode_group,
                    )
                    if episodes_key in episodes_cache:
                        cached_episodes = episodes_cache[episodes_key]
                        task.episodes_info = (
                            list(cached_episodes)
                            if cached_episodes is not None
                            else None
                        )
                    else:
                        episodes_info = TmdbChain().tmdb_episodes(
                            tmdbid=task.mediainfo.tmdb_id,
                            season=season_num,
                            episode_group=task.mediainfo.episode_group,
                        )
                        episodes_cache[episodes_key] = episodes_info
                        task.episodes_info = (
                            list(episodes_info) if episodes_info is not None else None
                        )
                else:
                    task.episodes_info = TmdbChain().tmdb_episodes(
                        tmdbid=task.mediainfo.tmdb_id,
                        season=season_num,
                        episode_group=task.mediainfo.episode_group,
                    )

            # 查询整理目标目录
            if not task.target_directory:
                if preview_cache is not None:
                    dir_cache = preview_cache.setdefault("target_directory", {})
                    dir_cache_key = self._build_preview_directory_cache_key(task)
                    if dir_cache_key in dir_cache:
                        task.target_directory = dir_cache[dir_cache_key]
                    else:
                        if task.target_path:
                            # 指定目标路径，`手动整理`场景下使用，忽略源目录匹配，使用指定目录匹配
                            target_dir = DirectoryHelper().get_dir(
                                media=task.mediainfo,
                                dest_path=task.target_path,
                                target_storage=task.target_storage,
                            )
                        else:
                            # 启用源目录匹配时，根据源目录匹配下载目录，否则按源目录同盘优先原则，如无源目录，则根据媒体信息获取目标目录
                            target_dir = DirectoryHelper().get_dir(
                                media=task.mediainfo,
                                storage=task.fileitem.storage,
                                src_path=Path(task.fileitem.path),
                                target_storage=task.target_storage,
                            )
                        dir_cache[dir_cache_key] = target_dir
                        task.target_directory = target_dir
                elif task.target_path:
                    # 指定目标路径，`手动整理`场景下使用，忽略源目录匹配，使用指定目录匹配
                    task.target_directory = DirectoryHelper().get_dir(
                        media=task.mediainfo,
                        dest_path=task.target_path,
                        target_storage=task.target_storage,
                    )
                else:
                    # 启用源目录匹配时，根据源目录匹配下载目录，否则按源目录同盘优先原则，如无源目录，则根据媒体信息获取目标目录
                    task.target_directory = DirectoryHelper().get_dir(
                        media=task.mediainfo,
                        storage=task.fileitem.storage,
                        src_path=Path(task.fileitem.path),
                        target_storage=task.target_storage,
                    )
            if not task.target_storage and task.target_directory:
                task.target_storage = task.target_directory.library_storage

            if self._requires_automatic_category(task) and not task.mediainfo.category:
                if task.mediainfo.tmdb_id:
                    error_message = "TMDB 信息未匹配到媒体分类，无法按媒体类别整理"
                else:
                    error_message = "未识别到 TMDB 辅助信息，无法按媒体类别整理"
                logger.error(f"{task.fileitem.name} {error_message}")
                if callback:
                    return callback(
                        task,
                        TransferInfo(
                            success=False,
                            fileitem=task.fileitem,
                            transfer_type=task.transfer_type,
                            message=error_message,
                        ),
                    )
                return False, error_message

            # 正在处理
            self.jobview.running_task(task)

            # 广播事件，请示额外的源存储支持
            source_oper = self._select_storage_oper(
                storage=task.fileitem.storage,
                preview_cache=preview_cache,
            )

            # 广播事件，请示额外的目标存储支持
            target_oper = self._select_storage_oper(
                storage=task.target_storage,
                preview_cache=preview_cache,
            )

            # 执行整理，对底层抛出的瞬态异常转交统一瞬态退避与终态失败闭环
            try:
                transferinfo: TransferInfo = self.transfer(
                    fileitem=task.fileitem,
                    meta=task.meta,
                    mediainfo=task.mediainfo,
                    target_directory=task.target_directory,
                    target_storage=task.target_storage,
                    target_path=task.target_path,
                    transfer_type=task.transfer_type,
                    episodes_info=task.episodes_info,
                    scrape=task.scrape,
                    library_type_folder=task.library_type_folder,
                    library_category_folder=task.library_category_folder,
                    source_oper=source_oper,
                    target_oper=target_oper,
                    preview=task.preview,
                )
            except Exception as err:
                if not task.preview and self.is_transient_transfer_error(error=err):
                    err_text = f"{type(err).__name__}: {err}" if str(err) else type(err).__name__
                    logger.warn(f"{task.fileitem.name} 整理时触发瞬态异常：{err_text}")
                    transient_info = TransferInfo(
                        success=False,
                        fileitem=task.fileitem,
                        transfer_type=task.transfer_type,
                        message=err_text,
                        is_transient=True,
                    )
                    if callback:
                        return callback(task, transient_info)
                    return self.__default_callback(task, transient_info)
                raise
            if not transferinfo:
                logger.error("文件整理模块运行失败")
                self.jobview.fail_task(task)
                return False, "文件整理模块运行失败"

            # 回调，位置传参：任务、整理结果
            if callback:
                return callback(task, transferinfo)

            if not task.preview:
                if transferinfo.success:
                    self.jobview.finish_task(task)
                else:
                    self.jobview.fail_task(task)
            return transferinfo.success, transferinfo.message

        finally:
            # 移除已完成的任务
            self.jobview.try_remove_job(task)
            self.__finish_scrape_batch_task(task)

    def get_queue_tasks(self) -> List[TransferJob]:
        """
        获取整理任务列表
        """
        self.__expire_stale_transfer_tasks()
        return self.jobview.list_jobs()

    def recommend_name(self, meta: MetaBase, mediainfo: MediaInfo) -> Optional[str]:
        """
        获取重命名后的名称
        :param meta: 元数据
        :param mediainfo: 媒体信息
        :return: 重命名后的名称（含目录）
        """
        return self.run_module("recommend_name", meta=meta, mediainfo=mediainfo)

    def recommend_episode_format(
            self,
            fileitem: FileItem,
            fileitems: Optional[List[FileItem]] = None,
    ) -> Tuple[bool, str, Optional[dict]]:
        """
        根据目录样本推荐集数定位模板
        """
        if not fileitem and not fileitems:
            logger.warn("推荐集数定位模板失败：缺少目录参数")
            return False, "缺少目录参数", None

        rules = self.__get_episode_format_rules()
        if fileitems:
            state, errmsg, sample_files = self.__get_selected_episode_format_sample_files(
                fileitems
            )
            if not state:
                logger.warn(f"推荐集数定位模板失败：{errmsg}")
                return False, errmsg, None
            target_path = sample_files[0].path if sample_files else None
        else:
            if not fileitem or not fileitem.path:
                logger.warn("推荐集数定位模板失败：缺少目录参数")
                return False, "缺少目录参数", None
            directory = self.__resolve_episode_format_directory(fileitem)
            if not directory or directory.type != "dir":
                logger.warn(f"推荐集数定位模板失败：目录不存在 - {fileitem.path}")
                return False, "目录不存在", None
            sample_files = self.__get_episode_format_sample_files(directory)
            target_path = directory.path
        logger.info(
            f"开始匹配集数定位规则：{target_path}，规则数 {len(rules)}，样本数 {len(sample_files)}"
        )
        state, errmsg, data = EpisodeFormatRuleHelper().recommend(
            rules=rules,
            sample_files=sample_files,
        )
        if not state:
            logger.warn(f"集数定位模板推荐失败：{target_path} - {errmsg}")
            return state, errmsg, data
        logger.info(
            f"集数定位模板推荐成功：{target_path} - 规则 {data.get('rule_name') if data else None}"
        )
        return state, errmsg, data

    @staticmethod
    def __get_episode_format_rules() -> List[schemas.EpisodeFormatRule]:
        """
        获取启用的集数定位规则
        """
        rule_items = SystemConfigOper().get(SystemConfigKey.EpisodeFormatRuleTable) or []
        rules: List[schemas.EpisodeFormatRule] = []
        for item in rule_items:
            if not isinstance(item, dict):
                continue
            try:
                rule = schemas.EpisodeFormatRule(**item)
            except Exception as err:
                logger.warn(f"忽略无效的集数定位规则：{err}")
                continue
            if rule.enabled:
                rules.append(rule)
        return sorted(rules, key=lambda item: item.order)

    def __resolve_episode_format_directory(
            self, fileitem: FileItem
    ) -> Optional[FileItem]:
        """
        将文件或目录入参归一化为目录对象
        """
        storage_chain = StorageChain()
        if fileitem.type == "dir":
            return storage_chain.get_item(fileitem)
        source_path = Path(fileitem.path)
        parent_item = FileItem(
            storage=fileitem.storage,
            path=source_path.parent.as_posix(),
            type="dir",
            name=source_path.parent.name,
        )
        return storage_chain.get_item(parent_item)

    def __get_selected_episode_format_sample_files(
            self, fileitems: List[FileItem]
    ) -> Tuple[bool, str, List[FileItem]]:
        """
        获取当前选择文件中可参与模板推荐的样本文件。
        """
        if not fileitems:
            return False, "没有可用于识别的样本文件", []

        expected_dir_key: Optional[Tuple[str, str]] = None
        selected_files: List[FileItem] = []
        seen_files = set()
        for item in fileitems:
            if not item or not item.path or item.type != "file":
                return False, "当前选择不满足智能识别条件", []

            dir_key = (
                item.storage or "local",
                Path(item.path).parent.as_posix(),
            )
            if expected_dir_key is None:
                expected_dir_key = dir_key
            elif dir_key != expected_dir_key:
                return False, "当前选择不满足智能识别条件", []

            file_key = (item.storage or "local", item.path)
            if file_key in seen_files:
                continue
            seen_files.add(file_key)

            if not (
                    self.__is_media_file(item)
                    or self.__is_subtitle_file(item)
                    or self.__is_audio_file(item)
            ):
                continue
            if self.__is_hidden_or_recycle_path(item.path):
                continue
            selected_files.append(item)

        if not selected_files:
            return False, "没有可用于识别的样本文件", []
        return True, "", selected_files

    def __get_episode_format_sample_files(
            self, directory: FileItem
    ) -> List[FileItem]:
        """
        获取目录下可参与模板推荐的样本文件。

        推荐结果最终会在手动整理链路中作为 `episode_format`
        交由 `FormatParser` 过滤主视频、字幕和外挂音频，因此这里需要把
        同目录下的主视频、字幕和外挂音频一起纳入推荐流程。
        """
        file_items = StorageChain().list_files(directory, recursion=False) or []
        sample_files: List[FileItem] = []
        for item in file_items:
            if not item or item.type != "file":
                continue
            if not (
                    self.__is_media_file(item)
                    or self.__is_subtitle_file(item)
                    or self.__is_audio_file(item)
            ):
                continue
            if self.__is_hidden_or_recycle_path(item.path):
                continue
            sample_files.append(item)
        return sample_files

    def process(self, progress_callback: Optional[Callable[..., None]] = None) -> bool:
        """
        获取下载器中的种子列表，并执行整理

        :param progress_callback: 定时服务进度更新回调
        """
        # 全局锁，避免定时服务重复
        with downloader_lock:
            # 获取下载器监控目录
            download_dirs = DirectoryHelper().get_download_dirs()

            # 如果没有下载器监控的目录则不处理
            if not any(
                    dir_info.monitor_type == "downloader" and dir_info.storage == "local"
                    for dir_info in download_dirs
            ):
                if progress_callback:
                    progress_callback(value=100, text="未配置下载器监控目录，跳过整理")
                return True

            logger.info("开始整理下载器中已经完成下载的文件 ...")
            if progress_callback:
                progress_callback(value=0, text="正在查询已完成下载任务 ...")

            # 从下载器获取种子列表
            if torrents_list := self.list_torrents(status=TorrentStatus.TRANSFER):
                seen = set()
                existing_hashes = self.jobview.get_all_torrent_hashes()
                torrents = [
                    torrent
                    for torrent in torrents_list
                    if (h := torrent.hash) not in existing_hashes
                       # 排除多下载器返回的重复种子
                       and (h not in seen and (seen.add(h) or True))
                ]
            else:
                torrents = []

            if not torrents:
                logger.info("没有已完成下载但未整理的任务")
                if progress_callback:
                    progress_callback(value=100, text="没有已完成下载但未整理的任务")
                return False

            logger.info(f"获取到 {len(torrents)} 个已完成的下载任务")
            if progress_callback:
                progress_callback(
                    value=0,
                    text=f"获取到 {len(torrents)} 个已完成下载任务",
                    data={"total": len(torrents), "finished": 0},
                )

            try:
                total_num = len(torrents)
                for index, torrent in enumerate(torrents, start=1):
                    if global_vars.is_system_stopped:
                        break
                    if progress_callback:
                        torrent_name = (
                            getattr(torrent, "title", None)
                            or getattr(torrent, "name", None)
                            or torrent.hash
                        )
                        progress_callback(
                            value=(index - 1) / total_num * 100,
                            text=f"正在整理下载任务（{index}/{total_num}）{torrent_name} ...",
                            data={
                                "total": total_num,
                                "finished": index - 1,
                                "current": torrent.hash,
                            },
                        )

                    # 文件路径
                    file_path = torrent.path
                    if not file_path.exists():
                        logger.warn(f"文件不存在：{file_path}")
                        continue

                    # 检查是否为下载器监控目录中的文件
                    is_downloader_monitor = False
                    for dir_info in download_dirs:
                        if dir_info.monitor_type != "downloader":
                            continue
                        if not dir_info.download_path:
                            continue
                        if file_path.is_relative_to(Path(dir_info.download_path)):
                            is_downloader_monitor = True
                            break
                    if not is_downloader_monitor:
                        logger.debug(
                            f"文件 {file_path} 不在下载器监控目录中，不通过下载器进行整理"
                        )
                        continue

                    # 查询下载记录并复用统一历史识别协调路径
                    downloadhis: DownloadHistory = DownloadHistoryOper().get_by_hash(
                        torrent.hash
                    )
                    mediainfo, _ = self._resolve_mediainfo_from_download_history(
                        downloadhis,
                        preview=False,
                        fallback_to_meta=False,
                    )

                    # 执行异步整理，匹配源目录
                    self.do_transfer(
                        fileitem=FileItem(
                            storage="local",
                            path=file_path.as_posix()
                                 + ("/" if file_path.is_dir() else ""),
                            type="dir" if not file_path.is_file() else "file",
                            name=file_path.name,
                            size=file_path.stat().st_size,
                            extension=file_path.suffix.lstrip("."),
                        ),
                        mediainfo=mediainfo,
                            downloader=torrent.downloader,
                            download_hash=torrent.hash,
                        )
                    if progress_callback:
                        progress_callback(
                            value=index / total_num * 100,
                            text=f"下载任务（{index}/{total_num}）整理处理完成",
                            data={"total": total_num, "finished": index},
                        )

            finally:
                torrents.clear()
                del torrents

            return True

    def __get_trans_fileitems(
            self,
            fileitem: FileItem,
            predicate: Optional[Callable[[FileItem, bool], bool]],
            verify_file_exists: bool = True,
    ) -> List[Tuple[FileItem, bool]]:
        """
        获取待整理文件项列表

        :param fileitem: 源文件项
        :param predicate: 用于筛选目录或文件项
            该函数接收两个参数：

            - `file_item`: 需要判断的文件项（类型为 `FileItem`）
            - `is_bluray_dir`: 表示该项是否为蓝光原盘目录（布尔值）

            函数应返回 `True` 表示保留该项，`False` 表示过滤掉

            若 `predicate` 为 `None`，则默认保留所有项
        :param verify_file_exists: 验证目录或文件是否存在，默认值为 `True`
        """
        if global_vars.is_system_stopped:
            raise OperationInterrupted()

        storagechain = StorageChain()

        def __is_bluray_sub(_path: str) -> bool:
            """
            判断是否蓝光原盘目录内的子目录或文件
            """
            return (
                True if re.search(r"BDMV[/\\]STREAM", _path, re.IGNORECASE) else False
            )

        def __get_bluray_dir(_storage: str, _path: Path) -> Optional[FileItem]:
            """
            获取蓝光原盘BDMV目录的上级目录
            """
            for p in _path.parents:
                if p.name == "BDMV":
                    return storagechain.get_file_item(storage=_storage, path=p.parent)
            return None

        def _apply_predicate(
                file_item: FileItem, is_bluray_dir: bool
        ) -> List[Tuple[FileItem, bool]]:
            if predicate is None or predicate(file_item, is_bluray_dir):
                return [(file_item, is_bluray_dir)]
            return []

        if verify_file_exists:
            latest_fileitem = storagechain.get_item(fileitem)
            if not latest_fileitem:
                logger.warn(f"目录或文件不存在：{fileitem.path}")
                return []
            # 确保从历史记录重新整理时 能获得最新的源文件大小、修改日期等
            fileitem = latest_fileitem

        # 是否蓝光原盘子目录或文件
        if __is_bluray_sub(fileitem.path):
            if bluray_dir := __get_bluray_dir(fileitem.storage, Path(fileitem.path)):
                # 返回该文件所在的原盘根目录
                return _apply_predicate(bluray_dir, True)

        # 单文件
        if fileitem.type == "file":
            return _apply_predicate(fileitem, False)

        # 是否蓝光原盘根目录
        sub_items = storagechain.list_files(fileitem, recursion=False) or []
        if storagechain.contains_bluray_subdirectories(sub_items):
            # 当前目录是原盘根目录，不需要递归
            return _apply_predicate(fileitem, True)

        # 不是原盘根目录 递归获取目录内需要整理的文件项列表
        return [
            item
            for sub_item in sub_items
            for item in (
                self.__get_trans_fileitems(
                    sub_item, predicate, verify_file_exists=False
                )
                if sub_item.type == "dir"
                else _apply_predicate(sub_item, False)
            )
        ]

    @staticmethod
    def _get_shared_download_roots(file_path: Path) -> set[str]:
        """
        获取当前文件所在的共享下载根目录边界。

        父目录兜底回查只应在种子自身目录内进行，不能越过共享下载根目录，
        否则历史中的单文件/无子目录任务会污染同级其它文件的识别结果。
        """
        return collect_shared_download_roots(
            file_path=file_path,
            download_dirs=DirectoryHelper().get_download_dirs(),
            category_loader=lambda: MediaChain().media_category(),
        )

    @staticmethod
    def _match_download_file(
            download_file: DownloadFiles,
            file_path: Path,
            save_path: Path,
    ) -> bool:
        """
        判断下载文件记录是否明确对应当前文件。
        """
        if download_file.fullpath == file_path.as_posix():
            return True

        filepath = download_file.filepath
        if not filepath:
            return False

        try:
            return (save_path / Path(filepath)).as_posix() == file_path.as_posix()
        except (TypeError, ValueError):
            return False

    def _resolve_history_from_download_files(
            self,
            downloadhis: DownloadHistoryOper,
            download_files: List[DownloadFiles],
            file_path: Optional[Path] = None,
            save_path: Optional[Path] = None,
    ) -> Optional[DownloadHistory]:
        """
        从下载文件记录中解析唯一的下载历史。
        """
        if file_path and save_path:
            download_files = [
                download_file
                for download_file in download_files
                if self._match_download_file(
                    download_file=download_file,
                    file_path=file_path,
                    save_path=save_path,
                )
            ]

        download_hashes = {
            download_file.download_hash
            for download_file in download_files
            if download_file.download_hash
        }
        if len(download_hashes) == 1:
            return downloadhis.get_by_hash(next(iter(download_hashes)))
        return None

    def _resolve_download_history(
            self,
            downloadhis: DownloadHistoryOper,
            file_path: Path,
            bluray_dir: bool = False,
            download_hash: Optional[str] = None,
    ) -> Optional[DownloadHistory]:
        """
        根据显式 hash、文件路径或种子根目录回查下载历史。
        """
        if download_hash:
            return downloadhis.get_by_hash(download_hash)

        if bluray_dir:
            return downloadhis.get_by_path(file_path.as_posix())

        download_file = downloadhis.get_file_by_fullpath(file_path.as_posix())
        if download_file:
            return downloadhis.get_by_hash(download_file.download_hash)

        # 多文件种子里的字幕/附加文件可能没有稳定的 fullpath 记录，
        # 退回到父目录和 savepath 继续查找，尽量补齐同一种子的关联信息。
        shared_download_roots = self._get_shared_download_roots(file_path)

        for parent_path in file_path.parents:
            parent_posix = parent_path.as_posix()
            download_files = downloadhis.get_files_by_savepath(parent_posix) or []

            if parent_posix in shared_download_roots:
                # 共享下载根目录只能接受有明确文件记录的匹配，
                # 避免单文件/磁力任务把整个根目录污染成同一媒体。
                history = self._resolve_history_from_download_files(
                    downloadhis=downloadhis,
                    download_files=download_files,
                    file_path=file_path,
                    save_path=parent_path,
                )
                if history:
                    return history
                break

            download_history = downloadhis.get_by_path(parent_posix)
            if download_history:
                return download_history

            history = self._resolve_history_from_download_files(
                downloadhis=downloadhis,
                download_files=download_files,
            )
            if history:
                return history

        return None

    @staticmethod
    def _is_movie_year_conflict(
            file_meta: MetaBase, media: Union[DownloadHistory, MediaInfo]
    ) -> bool:
        """
        判断文件名年份是否与已识别电影年份冲突。

        多电影合集只保存一条下载历史，不能把合集首部电影的媒体 ID 套用到其它年份的文件；
        电视剧季包仍应继续复用同一条下载历史。
        """
        file_year = getattr(file_meta, "year", None)
        media_year = getattr(media, "year", None)
        if not file_meta or not media or not file_year or not media_year:
            return False
        media_type = getattr(media, "type", None)
        if not isinstance(media_type, MediaType):
            try:
                media_type = MediaType(media_type)
            except (TypeError, ValueError):
                return False
        return (
            media_type == MediaType.MOVIE
            and str(file_year) != str(media_year)
        )

    @staticmethod
    def __optional_attr_equal(
            source: MetaBase,
            target: MetaBase,
            attr: str,
            normalizer: Callable = None,
    ) -> bool:
        """
        比较可选识别字段。

        字段两边都没有识别到时不参与判断；只要任意一边识别到了，就要求两边值一致，
        避免把同名不同年份或不同季集的附加文件误归到当前主视频。
        """
        source_value = getattr(source, attr, None)
        target_value = getattr(target, attr, None)
        if source_value is None and target_value is None:
            return True
        if source_value is None or target_value is None:
            return False
        if normalizer:
            source_value = normalizer(source_value)
            target_value = normalizer(target_value)
        return source_value == target_value

    @staticmethod
    def __season_attr_compatible(source: MetaBase, target: MetaBase) -> bool:
        """
        比较起始季号；无显式季号（None）默认按第 1 季与 ``begin_season=1`` 兼容，
        但绝不与第 2 季及以上或第 0 季（SP）混配。
        """
        source_season = getattr(source, "begin_season", None)
        target_season = getattr(target, "begin_season", None)
        if source_season is None and target_season is None:
            return True
        if source_season is None:
            return int(target_season) == 1
        if target_season is None:
            return int(source_season) == 1
        return int(source_season) == int(target_season)

    def __is_same_media_meta(
            self, source_meta: MetaBase, target_meta: MetaBase
    ) -> bool:
        """
        判断两个文件识别出的媒体身份是否一致。
        """
        return self.is_same_media_meta(source_meta, target_meta)

    @classmethod
    def is_same_media_meta(
            cls, source_meta: MetaBase, target_meta: MetaBase
    ) -> bool:
        """
        判断两个文件识别出的媒体身份是否一致（无显式季号默认与第 1 季兼容）。
        """
        if not source_meta or not target_meta:
            return False
        if source_meta.type != target_meta.type:
            return False
        if StringUtils.clear_upper(source_meta.name) != StringUtils.clear_upper(
                target_meta.name
        ):
            return False
        if not cls.__optional_attr_equal(source_meta, target_meta, "year", str):
            return False
        if not cls.__season_attr_compatible(source_meta, target_meta):
            return False
        for attr in (
                "end_season",
                "begin_episode",
                "end_episode",
        ):
            if not cls.__optional_attr_equal(source_meta, target_meta, attr, int):
                return False
        return True

    @staticmethod
    def sync_companion_meta(
            extra_meta: MetaBase,
            main_meta: MetaBase,
    ) -> MetaBase:
        """
        以主视频为权威来源同步伴随字幕或外挂音轨的技术/发行/变体字段，
        同时保留伴随文件自身的 ``title``/``org_string``/``apply_words``，确保落盘与主视频 100% 同前缀。
        """
        synced_extra_meta = deepcopy(extra_meta)
        _sync_companion_tech_meta(
            synced_extra_meta,
            main_meta,
            override_physical=True,
        )
        # 对所有参与重命名模板的技术/发行/变体字段，均以主视频为唯一权威口径（含清除字幕自身误标字段）
        for attr in (
                "resource_type",
                "resource_pix",
                "resource_effect",
                "video_encode",
                "video_bit",
                "audio_encode",
                "fps",
                "web_source",
                "customization",
                "content_variant",
        ):
            if hasattr(main_meta, attr) or hasattr(synced_extra_meta, attr):
                setattr(synced_extra_meta, attr, getattr(main_meta, attr, None))
        if hasattr(main_meta, "resource_team") or hasattr(synced_extra_meta, "resource_team"):
            main_team = getattr(main_meta, "resource_team", None)
            synced_extra_meta.resource_team = main_team
            if main_team:
                synced_extra_meta._release_group_source = (
                    getattr(main_meta, "_release_group_source", None)
                    or getattr(main_meta, "org_string", None)
                    or getattr(main_meta, "title", None)
                )
            elif hasattr(synced_extra_meta, "_release_group_source"):
                synced_extra_meta._release_group_source = None
        # 若主视频与字幕因 begin_season=None vs 1 兼容匹配，对齐季号使季目录与 SxxExx 渲染一致
        main_season = getattr(main_meta, "begin_season", None)
        extra_season = getattr(synced_extra_meta, "begin_season", None)
        if main_season is not None and extra_season is None:
            synced_extra_meta.begin_season = main_season
        elif main_season is None and extra_season == 1:
            synced_extra_meta.begin_season = None
        return synced_extra_meta

    @staticmethod
    def __get_file_key(fileitem: FileItem) -> Tuple[str, str]:
        """
        获取文件缓存键。
        """
        normalized_path = Path(str(fileitem.path).replace("\\", "/")).as_posix()
        return fileitem.storage or "local", normalized_path

    @staticmethod
    def __get_file_stem(fileitem: FileItem) -> str:
        """
        获取文件主干名，用于判断同名附加文件。
        """
        file_name = fileitem.name or Path(fileitem.path).name
        return Path(file_name).stem.lower()

    @classmethod
    def _strip_one_subtitle_tail_tag(cls, stem: str) -> Optional[str]:
        """
        从字幕主干最右侧剥离一层合法的语言/轨道尾缀；支持点分隔、动漫括号（如 [CHS]/[简日]/[GB]/[BIG5]）、
        下划线（如 _sc/_tc/_chs/_cht/_sc_jp）及无歧义短横线尾缀。
        """
        if not stem:
            return None

        # 1. 点分隔尾缀（如 .zh-cn / .default / .chi / .chs&eng）
        media_stem, separator, suffix = stem.rpartition(".")
        if separator and media_stem and suffix in SUBTITLE_STEM_TAGS:
            return media_stem

        # 2. 括号尾缀（如 [CHS] / [CHT] / [简日] / [繁日] / [GB] / [BIG5] / (SC) / 【中字】）
        bracket_match = _SUBTITLE_BRACKET_TAIL_RE.search(stem)
        if bracket_match and bracket_match.start() > 0:
            bracket_content = next(
                (grp for grp in bracket_match.groups() if grp is not None),
                "",
            ).strip().lower()
            if bracket_content in SUBTITLE_STEM_TAGS:
                stripped = stem[: bracket_match.start()]
                if stripped:
                    return stripped

        # 3. 下划线尾缀：优先尝试双段组合（如 _sc_jp / _zh_cn / _chs_eng），再尝试单段（如 _sc / _tc / _chs / _cht）
        prefix_1, sep_1, seg_2 = stem.rpartition("_")
        if sep_1 and prefix_1:
            prefix_2, sep_2, seg_1 = prefix_1.rpartition("_")
            if sep_2 and prefix_2 and f"{seg_1}_{seg_2}" in SUBTITLE_STEM_TAGS:
                return prefix_2
            if seg_2 in SUBTITLE_STEM_TAGS:
                return prefix_1

        # 4. 短横线无歧义字幕专属尾缀（如 -zh-cn / -chs / -cht / -sc / -tc / -简日）
        h_prefix_1, h_sep_1, h_seg_2 = stem.rpartition("-")
        if h_sep_1 and h_prefix_1:
            h_prefix_2, h_sep_2, h_seg_1 = h_prefix_1.rpartition("-")
            if h_sep_2 and h_prefix_2 and f"{h_seg_1}-{h_seg_2}" in _SUBTITLE_HYPHEN_TAGS:
                return h_prefix_2
            if h_seg_2 in _SUBTITLE_HYPHEN_TAGS:
                return h_prefix_1

        return None

    @classmethod
    def _iter_subtitle_candidate_stems(cls, subtitle_fileitem: FileItem) -> List[str]:
        """
        生成字幕从完整 stem 到彻底剥离尾缀的候选主干列表（从长到短去重），
        既保留带地区/双字母片名的精确匹配，又覆盖多层语言标记剥离。
        """
        current_stem = cls.__get_file_stem(subtitle_fileitem)
        if not current_stem:
            return []
        candidates = [current_stem]
        while True:
            stripped = cls._strip_one_subtitle_tail_tag(current_stem)
            if not stripped or stripped == current_stem:
                break
            candidates.append(stripped)
            current_stem = stripped
        return candidates

    @classmethod
    def __get_subtitle_media_stem(cls, subtitle_fileitem: FileItem) -> str:
        """
        获取字幕对应主视频的候选主干名。
        """
        candidates = cls._iter_subtitle_candidate_stems(subtitle_fileitem)
        return candidates[-1] if candidates else ""

    @classmethod
    def get_subtitle_media_stem(cls, subtitle_fileitem: FileItem) -> str:
        """
        获取字幕剥离语言/默认/强制及常见动漫非点分隔尾缀后的主视频主干名。
        """
        return cls.__get_subtitle_media_stem(subtitle_fileitem)

    def __get_extra_media_stem(self, extra_fileitem: FileItem) -> str:
        """
        获取附加文件对应主视频的候选主干名。
        """
        if self.__is_subtitle_file(extra_fileitem):
            return self.__get_subtitle_media_stem(extra_fileitem)
        return self.__get_file_stem(extra_fileitem)

    @classmethod
    def _is_subtitle_ext_file(
            cls,
            fileitem: FileItem,
            subtitle_exts: Optional[List[str]] = None,
    ) -> bool:
        """
        按扩展名集合判断是否为字幕文件（兼容静态调用）。
        """
        ext = (
            f".{fileitem.extension.lstrip('.').lower()}"
            if fileitem and fileitem.extension
            else (Path(fileitem.path).suffix.lower() if fileitem and fileitem.path else "")
        )
        if not ext:
            return False
        exts = subtitle_exts if subtitle_exts is not None else (settings.RMT_SUBEXT or [])
        return ext in {e.lower() for e in exts}

    @classmethod
    def _is_audio_ext_file(
            cls,
            fileitem: FileItem,
            audio_exts: Optional[List[str]] = None,
    ) -> bool:
        """
        按扩展名集合判断是否为外挂音频文件（兼容静态调用）。
        """
        ext = (
            f".{fileitem.extension.lstrip('.').lower()}"
            if fileitem and fileitem.extension
            else (Path(fileitem.path).suffix.lower() if fileitem and fileitem.path else "")
        )
        if not ext:
            return False
        exts = audio_exts if audio_exts is not None else (settings.RMT_AUDIOEXT or [])
        return ext in {e.lower() for e in exts}

    @classmethod
    def match_related_main_fileitem(
            cls,
            extra_fileitem: FileItem,
            main_fileitems: List[FileItem],
            *,
            subtitle_exts: Optional[List[str]] = None,
            audio_exts: Optional[List[str]] = None,
    ) -> Optional[FileItem]:
        """
        在候选主视频列表中查找与附加文件（字幕/外挂音轨）主干精确匹配的唯一主视频；
        字幕按“原始完整 stem -> 逐层剥离尾缀”优先级匹配，防止误伤自带地区/语言词片名。
        """
        is_subtitle = cls._is_subtitle_ext_file(extra_fileitem, subtitle_exts=subtitle_exts)
        is_audio = cls._is_audio_ext_file(extra_fileitem, audio_exts=audio_exts)
        if not (is_subtitle or is_audio):
            return None

        candidate_stems = (
            cls._iter_subtitle_candidate_stems(extra_fileitem)
            if is_subtitle
            else [cls.__get_file_stem(extra_fileitem)]
        )
        for candidate_stem in candidate_stems:
            if not candidate_stem:
                continue
            matched_items = [
                main_fileitem
                for main_fileitem in main_fileitems
                if cls.__get_file_stem(main_fileitem) == candidate_stem
            ]
            if len(matched_items) == 1:
                return matched_items[0]
            if len(matched_items) > 1:
                return None
        return None

    def __get_related_main_file_key(
            self,
            extra_fileitem: FileItem,
            main_fileitems: List[FileItem],
    ) -> Optional[Tuple[str, str]]:
        """
        获取与附加文件名完全匹配的主视频键。
        """
        matched = self.match_related_main_fileitem(
            extra_fileitem=extra_fileitem,
            main_fileitems=main_fileitems,
            subtitle_exts=self._subtitle_exts,
            audio_exts=self._audio_exts,
        )
        return self.__get_file_key(matched) if matched else None

    @staticmethod
    def is_local_bluray_dir(target_path: Path) -> bool:
        """
        判断本地路径是否为包含 BDMV 子目录的蓝光原盘目录。
        """
        try:
            if not target_path.is_dir():
                return False
            if (target_path / "BDMV").is_dir():
                return True
            return any(
                child.is_dir() and child.name.upper() == "BDMV"
                for child in target_path.iterdir()
            )
        except OSError:
            return False

    def enrich_local_path_meta(
            self,
            meta: MetaBase,
            file_path: Path,
            *,
            fileitem: Optional[FileItem] = None,
            mediainfo: Optional[MediaInfo] = None,
            filetype: Optional[str] = None,
            download_hash: Optional[str] = None,
            custom_words: Optional[List[str]] = None,
            download_history_oper: Optional[DownloadHistoryOper] = None,
            download_history_meta_cache: Optional[
                Dict[Tuple[str, str, Tuple[str, ...]], Optional[MetaBase]]
            ] = None,
            mediainfo_probe_enabled: Optional[bool] = None,
            rename_formats: Optional[List[str]] = None,
            enable_download_history: bool = True,
            sync_sibling_main: bool = False,
    ) -> List[str]:
        """
        为本地路径（单文件、蓝光 BDMV 目录或伴随字幕）统一执行 L1 下载历史回填与 L2 MediaInfo 探针补齐，
        供 ``/storage/rename``、``/transfer/name``、``/transfer/name/preview``、多选批量整理与目录监控共享。
        """
        if not meta or not file_path:
            return []

        storage = str((fileitem.storage if fileitem else None) or "local").strip().lower()
        is_local = storage == "local"
        try:
            is_bluray_dir = (
                is_local
                and filetype != "file"
                and (not fileitem or fileitem.type != "file")
                and self.is_local_bluray_dir(file_path)
            )
        except OSError:
            is_bluray_dir = False

        try:
            is_local_file = is_local and not is_bluray_dir and file_path.is_file()
        except OSError:
            is_local_file = False

        filled: List[str] = []
        history_cache = (
            download_history_meta_cache
            if download_history_meta_cache is not None
            else {}
        )
        if enable_download_history:
            try:
                oper = download_history_oper or DownloadHistoryOper()
                download_history = self._resolve_download_history(
                    downloadhis=oper,
                    file_path=file_path,
                    bluray_dir=is_bluray_dir,
                    download_hash=download_hash,
                )
            except Exception as err:
                logger.debug(f"反查下载历史失败，跳过 L1 补齐（{file_path}）：{err}")
                download_history = None
            if download_history:
                effective_custom_words = (
                    custom_words
                    if custom_words is not None
                    else self._get_subscribe_custom_words(download_history)
                )
                filled.extend(
                    enrich_meta_from_download_history(
                        meta,
                        download_history,
                        custom_words=effective_custom_words,
                        cache=history_cache,
                    )
                )

        probe_on = (
            is_mediainfo_probe_enabled()
            if mediainfo_probe_enabled is None
            else bool(mediainfo_probe_enabled)
        )
        if not is_local or (not is_bluray_dir and not is_local_file):
            return filled

        target_formats = rename_formats
        if target_formats is None and mediainfo and getattr(mediainfo, "type", None):
            target_formats = [settings.RENAME_FORMAT(mediainfo.type)]

        ext = file_path.suffix.lower()
        media_exts = {e.lower() for e in (settings.RMT_MEDIAEXT or [])}
        sub_exts = {e.lower() for e in (settings.RMT_SUBEXT or [])}
        audio_exts = {e.lower() for e in (settings.RMT_AUDIOEXT or [])}

        # 本地伴随字幕/外挂音轨单路径查询：尝试匹配同目录主视频并同步其 L1+L2 权威技术字段
        if sync_sibling_main and is_local_file and (ext in sub_exts or ext in audio_exts):
            try:
                sibling_mains = [
                    FileItem(
                        storage="local",
                        type="file",
                        path=sibling.as_posix(),
                        name=sibling.name,
                        basename=sibling.stem,
                        extension=sibling.suffix.lstrip("."),
                    )
                    for sibling in file_path.parent.iterdir()
                    if sibling.is_file()
                    and (sibling.suffix.lower() in media_exts or sibling.suffix.lower() == ".webm")
                ]
            except OSError:
                sibling_mains = []
            if sibling_mains:
                current_extra_item = FileItem(
                    storage="local",
                    type="file",
                    path=file_path.as_posix(),
                    name=file_path.name,
                    basename=file_path.stem,
                    extension=file_path.suffix.lstrip("."),
                )
                matched_main = self.match_related_main_fileitem(
                    extra_fileitem=current_extra_item,
                    main_fileitems=sibling_mains,
                )
                if not matched_main:
                    same_media_mains: List[FileItem] = []
                    for candidate in sibling_mains:
                        candidate_meta = MetaInfoPath(
                            Path(candidate.path),
                            custom_words=custom_words,
                        )
                        if self.is_same_media_meta(candidate_meta, meta):
                            same_media_mains.append(candidate)
                    if len(same_media_mains) == 1:
                        matched_main = same_media_mains[0]
                if matched_main:
                    main_path = Path(matched_main.path)
                    main_meta = MetaInfoPath(main_path, custom_words=custom_words)
                    if main_meta:
                        self.enrich_local_path_meta(
                            main_meta,
                            main_path,
                            fileitem=matched_main,
                            mediainfo=mediainfo,
                            filetype="file",
                            download_hash=download_hash,
                            custom_words=custom_words,
                            download_history_oper=download_history_oper,
                            download_history_meta_cache=history_cache,
                            mediainfo_probe_enabled=probe_on,
                            rename_formats=target_formats,
                            enable_download_history=enable_download_history,
                            sync_sibling_main=False,
                        )
                        synced = self.sync_companion_meta(meta, main_meta)
                        for attr in (
                                "resource_type",
                                "resource_pix",
                                "resource_effect",
                                "video_encode",
                                "video_bit",
                                "audio_encode",
                                "fps",
                                "web_source",
                                "customization",
                                "content_variant",
                                "resource_team",
                                "_release_group_source",
                                "begin_season",
                        ):
                            if hasattr(synced, attr):
                                setattr(meta, attr, getattr(synced, attr, None))
                        filled.append("companion_sync")
            return filled

        if not probe_on:
            return filled

        if is_bluray_dir:
            probe_item = FileItem(
                storage="local",
                type="dir",
                path=file_path.as_posix(),
                name=file_path.name,
                basename=file_path.name,
            )
            filled.extend(
                enrich_meta_from_mediainfo(
                    meta,
                    probe_item,
                    is_bluray_dir=True,
                    rename_formats=target_formats,
                    enabled=True,
                )
            )
            return filled

        if ext in {".strm", ".iso"} or (ext not in media_exts and ext != ".webm"):
            return filled

        probe_item = FileItem(
            storage="local",
            type="file",
            path=file_path.as_posix(),
            name=file_path.name,
            basename=file_path.stem,
            extension=file_path.suffix.lstrip("."),
        )
        filled.extend(
            enrich_meta_from_mediainfo(
                meta,
                probe_item,
                is_bluray_dir=False,
                rename_formats=target_formats,
                enabled=True,
            )
        )
        return filled

    @staticmethod
    def __normalize_dir_path(dir_path: Union[str, Path]) -> str:
        """
        归一化目录路径，用于同一父目录候选缓存。
        """
        normalized = Path(dir_path).as_posix().rstrip("/")
        return normalized or "/"

    def __get_dir_key(self, dir_item: FileItem) -> Tuple[str, str]:
        """
        获取目录缓存键。
        """
        return dir_item.storage, self.__normalize_dir_path(dir_item.path)

    def __get_file_parent_key(self, current_item: FileItem) -> Tuple[str, str]:
        """
        获取文件父目录缓存键。
        """
        return (
            current_item.storage,
            self.__normalize_dir_path(Path(current_item.path).parent),
        )

    _SUBSCRIBE_LOOKUP_FIELDS = (
        "type",
        "season",
        "tmdbid",
        "doubanid",
        "bangumiid",
        "anilistid",
        "media_source",
        "media_id",
        "episode_group",
    )

    @staticmethod
    def _parse_subscribe_source(source: Optional[str]) -> Optional[Dict[str, Any]]:
        """
        解析下载记录中的订阅来源字符串（格式：``Subscribe|{...}``）。
        """
        if not source or not isinstance(source, str) or not source.startswith("Subscribe|"):
            return None
        try:
            payload = json.loads(source.split("|", 1)[1])
        except (IndexError, json.JSONDecodeError, TypeError) as err:
            logger.error(f"解析订阅来源关键字失败: {err}")
            return None
        return payload if isinstance(payload, dict) else None

    @classmethod
    def _lookup_subscribe_by_source(cls, source: Optional[str]):
        """
        按下载来源反查订阅记录，直接走 SubscribeOper 避免顶层循环依赖 SubscribeChain。
        """
        if not source:
            return None
        if SubscribeChain is not None:
            return SubscribeChain().get_subscribe_by_source(source)
        source_keyword = cls._parse_subscribe_source(source)
        if not source_keyword:
            return None
        valid_fields = {
            key: value
            for key, value in source_keyword.items()
            if key in cls._SUBSCRIBE_LOOKUP_FIELDS
        }
        if not valid_fields.get("type"):
            return None
        oper = SubscribeOper()
        try:
            return oper.get_by(**valid_fields)
        except TypeError:
            # 兼容尚未接受 episode_group 参数的 SubscribeOper.get_by 签名
            valid_fields.pop("episode_group", None)
            return oper.get_by(**valid_fields)

    @staticmethod
    def _get_subscribe_custom_words(
            history_record: Optional[DownloadHistory],
    ) -> Optional[List[str]]:
        """
        获取整理用自定义识别词：优先使用下载时保存的快照，无快照（历史旧记录）时再按来源实时反查订阅。

        快照优先可避免整理阶段因订阅季号漂移、来源解析失败或订阅完成被删导致识别词丢失，从而原样入库到偏移前的季集。
        """
        if not history_record:
            return None
        # 下载时保存的完整订阅识别词快照优先
        if history_record.custom_words:
            return history_record.custom_words.split("\n")
        # 兜底：历史旧记录无快照时，按下载来源通过 SubscribeOper 实时反查订阅
        if not isinstance(history_record.note, dict):
            return None
        subscribe = TransferChain._lookup_subscribe_by_source(
            history_record.note.get("source")
        )
        return (
            subscribe.custom_words.split("\n")
            if subscribe and subscribe.custom_words
            else None
        )

    @staticmethod
    def _is_successful_move_history(history: Optional[TransferHistory]) -> bool:
        """判断历史记录是否为已成功完成的移动类整理。"""
        return bool(
            history
            and history.status
            and history.mode
            and "move" in history.mode
        )

    def _get_manual_transfer_history(
            self,
            fileitem: FileItem,
            transfer_history_oper: TransferHistoryOper,
            include_move_dest: bool = False,
    ) -> Optional[TransferHistory]:
        """查询文件源路径历史，并兼容从成功移动后的目标现址重新整理。"""
        history = transfer_history_oper.get_by_src(
            fileitem.path,
            storage=fileitem.storage,
        )
        if history or not include_move_dest:
            return history

        get_by_dest = getattr(transfer_history_oper, "get_by_dest", None)
        history = (
            get_by_dest(
                fileitem.path,
                storage=fileitem.storage,
            )
            if callable(get_by_dest)
            else None
        )
        return history if self._is_successful_move_history(history) else None

    def get_manual_transfer_histories(
            self,
            fileitems: List[FileItem],
    ) -> List[TransferHistory]:
        """
        查询文件或目录命中的成功整理记录，供手动整理界面显示重整状态。

        :param fileitems: 待查询的文件或目录项
        :return: 去重后的成功整理记录
        """
        transfer_history_oper = TransferHistoryOper()
        histories: Dict[int, TransferHistory] = {}
        for fileitem in fileitems or []:
            if not fileitem or not fileitem.path:
                continue
            storage = fileitem.storage or "local"
            if fileitem.type == "dir":
                matched_histories = transfer_history_oper.list_success_by_src(
                    fileitem.path,
                    storage=storage,
                    recursive=True,
                )
                matched_histories.extend(
                    transfer_history_oper.list_success_move_by_dest(
                        fileitem.path,
                        storage=storage,
                        recursive=True,
                    )
                )
            else:
                history = self._get_manual_transfer_history(
                    fileitem=fileitem,
                    transfer_history_oper=transfer_history_oper,
                    include_move_dest=True,
                )
                matched_histories = [history] if history and history.status else []

            for history in matched_histories:
                histories[history.id] = history
        return list(histories.values())

    @staticmethod
    def _delete_manual_transfer_history(
            history: TransferHistory,
            transfer_history_oper: TransferHistoryOper,
    ) -> Tuple[bool, str]:
        """删除手动重整历史；仅对成功且非移动的历史记录清理旧目标，严禁在 status=0 记录上删除 dest_fileitem。"""
        if (
                history.status
                and history.dest_fileitem
                and not TransferChain._is_successful_move_history(history)
        ):
            dest_fileitem = FileItem(**history.dest_fileitem)
            storage_chain = StorageChain()
            if (
                    storage_chain.exists(dest_fileitem)
                    and not storage_chain.delete_media_file(dest_fileitem)
            ):
                return False, f"{dest_fileitem.path} 删除失败"
        transfer_history_oper.delete(history.id)
        return True, ""

    def do_transfer(
            self,
            fileitem: FileItem,
            meta: MetaBase = None,
            mediainfo: MediaInfo = None,
            media_source: Optional[str] = None,
            target_directory: TransferDirectoryConf = None,
            target_storage: Optional[str] = None,
            target_path: Path = None,
            transfer_type: Optional[str] = None,
            scrape: Optional[bool] = None,
            library_type_folder: Optional[bool] = None,
            library_category_folder: Optional[bool] = None,
            season: Optional[int] = None,
            epformat: EpisodeFormat = None,
            min_filesize: Optional[int] = 0,
            downloader: Optional[str] = None,
            download_hash: Optional[str] = None,
            force: Optional[bool] = False,
            background: Optional[bool] = True,
            manual: Optional[bool] = False,
            preview: Optional[bool] = False,
            sync_extra_files: Optional[bool] = False,
            cleanup_dest_fileitem: Optional[FileItem] = None,
            continue_callback: Callable = None,
            reorganize: Optional[bool] = False,
    ) -> Tuple[bool, Union[str, dict]]:
        """
        执行一个复杂目录的整理操作
        :param fileitem: 文件项
        :param meta: 元数据
        :param mediainfo: 媒体信息
        :param media_source: 请求级识别与刮削数据源
        :param target_directory:  目标目录配置
        :param target_storage: 目标存储器
        :param target_path: 目标路径
        :param transfer_type: 整理类型
        :param scrape: 是否刮削元数据
        :param library_type_folder: 媒体库类型子目录
        :param library_category_folder: 媒体库类别子目录
        :param season: 季
        :param epformat: 剧集格式
        :param min_filesize: 最小文件大小(MB)
        :param downloader: 下载器
        :param download_hash: 下载记录hash
        :param force: 是否强制整理
        :param background: 是否后台运行
        :param manual: 是否手动整理
        :param preview: 是否仅预览
        :param reorganize: 是否清理已有成功记录后重新整理
        :param sync_extra_files: 是否在整理主视频文件时同步整理同媒体附加文件
        :param cleanup_dest_fileitem: 确认存在待整理任务后需要清理的旧目标文件
        :param continue_callback: 继续处理回调
        返回：成功标识，错误信息
        """
        # 是否全部成功
        all_success = True
        transfer_batch_id = str(uuid.uuid4())
        if preview:
            # 预览模式始终同步执行，避免进入异步队列
            background = False
        # 自定义格式
        has_episode_format_template = bool(epformat and epformat.format)
        formaterHandler = (
            FormatParser(
                eformat=epformat.format,
                details=epformat.detail,
                part=epformat.part,
                offset=epformat.offset,
            )
            if epformat
            else None
        )

        # 整理屏蔽词(本地 + 远程同步追加)
        transfer_exclude_words = WordsHelper.get_merged_words(
            SystemConfigKey.TransferExcludeWords
        )
        # 汇总错误信息
        err_msgs: List[str] = []
        matched_episode_format_template = False
        # 批次级缓存：L1 下载历史解析缓存与 L2 MediaInfo 探针开关快照
        download_history_meta_cache: Dict[
            Tuple[str, str, Tuple[str, ...]], Optional[MetaBase]
        ] = {}
        mediainfo_probe_enabled = is_mediainfo_probe_enabled()
        known_rename_formats: Optional[List[str]] = (
            [settings.RENAME_FORMAT(mediainfo.type)]
            if mediainfo and getattr(mediainfo, "type", None)
            else None
        )

        def _enrich_file_meta(
                built_meta: MetaBase,
                *,
                custom_word_list: Optional[List[str]] = None,
                file_download_history: Optional[DownloadHistory] = None,
                current_file_item: Optional[FileItem] = None,
                is_bluray_dir: bool = False,
        ) -> MetaBase:
            """
            先用下载历史种子名/副标题做 L1 空位回填，若开启开关且模板仍缺物理参数，再按需做 L2 MediaInfo 本地探针补齐。
            """
            if file_download_history:
                enrich_meta_from_download_history(
                    built_meta,
                    file_download_history,
                    custom_words=custom_word_list,
                    cache=download_history_meta_cache,
                )
            if (
                    mediainfo_probe_enabled
                    and current_file_item
                    and (is_bluray_dir or self.__is_media_file(current_file_item))
            ):
                enrich_meta_from_mediainfo(
                    built_meta,
                    current_file_item,
                    is_bluray_dir=is_bluray_dir,
                    rename_formats=known_rename_formats,
                    enabled=True,
                )
            return built_meta

        def _build_file_meta(
                source_path: Path,
                custom_word_list: Optional[List[str]] = None,
                *,
                file_download_history: Optional[DownloadHistory] = None,
                current_file_item: Optional[FileItem] = None,
                is_bluray_dir: bool = False,
        ) -> Optional[MetaBase]:
            """
            构建整理任务使用的文件元数据，并应用手动季集/自定义格式覆盖及 L1/L2 缺参补全。
            """
            built_meta = deepcopy(meta) if meta else _build_path_meta(
                source_path, custom_word_list=custom_word_list
            )
            if not built_meta:
                return None
            if meta:
                built_meta = _apply_meta_overrides(built_meta, source_path)
            if not built_meta:
                return None
            return _enrich_file_meta(
                built_meta,
                custom_word_list=custom_word_list,
                file_download_history=file_download_history,
                current_file_item=current_file_item,
                is_bluray_dir=is_bluray_dir,
            )

        def _build_path_meta(
                source_path: Path,
                custom_word_list: Optional[List[str]] = None,
        ) -> Optional[MetaBase]:
            """
            从文件路径识别媒体信息，用于判断附加文件是否属于当前主视频。
            """
            path_meta = MetaInfoPath(
                source_path, custom_words=custom_word_list
            )
            if not path_meta:
                return None
            return _apply_meta_overrides(path_meta, source_path)

        def _apply_meta_overrides(
                current_meta: MetaBase, source_path: Path
        ) -> Optional[MetaBase]:
            """
            应用手动传入的季集覆盖和自定义识别格式。
            """
            # 合并季
            if season is not None:
                current_meta.begin_season = season

            # 自定义识别
            if formaterHandler:
                # 开始集、结束集、PART
                begin_ep, end_ep, part = formaterHandler.split_episode(
                    file_name=source_path.name, file_meta=current_meta
                )
                if begin_ep is not None:
                    current_meta.begin_episode = begin_ep
                if part is not None:
                    current_meta.part = part
                if end_ep is not None:
                    current_meta.end_episode = end_ep

            return current_meta

        def _is_allowed_transfer_item(item: FileItem, is_bluray_dir: bool) -> bool:
            """
            判断候选文件项是否允许进入整理规划。

            :return: True 表示保留，False 表示排除
            """
            nonlocal matched_episode_format_template
            if continue_callback and not continue_callback():
                raise OperationInterrupted()
            # 存在集数定位模板时，模板匹配结果作为手动整理的硬过滤条件。
            if has_episode_format_template and formaterHandler:
                if not formaterHandler.match(item.name):
                    return False
                matched_episode_format_template = True
            # 过滤后缀和大小（蓝光目录、附加文件不过滤）
            if (
                    not is_bluray_dir
                    and not self.__is_subtitle_file(item)
                    and not self.__is_audio_file(item)
            ):
                if not self.__is_media_file(item):
                    return False
                if not self.__is_allow_filesize(item, min_filesize):
                    return False
            # 回收站及隐藏的文件不处理
            if (
                    item.path.find("/@Recycle/") != -1
                    or item.path.find("/#recycle/") != -1
                    or item.path.find("/.") != -1
                    or item.path.find("/@eaDir") != -1
            ):
                logger.debug(f"{item.path} 是回收站或隐藏的文件")
                return False
            # 整理屏蔽词不处理
            if self._is_blocked_by_exclude_words(
                    item.path, transfer_exclude_words
            ):
                return False
            return True

        def _keep_candidate_item(item: FileItem, is_bluray_dir: bool) -> bool:
            """
            收集候选文件时仅检查中断状态，不套用整理业务过滤。
            """
            if continue_callback and not continue_callback():
                raise OperationInterrupted()
            return True

        def _collect_candidate_file_items() -> List[Tuple[FileItem, bool]]:
            """
            收集来源下的候选文件项，不在此阶段套用整理业务过滤。
            """
            return self.__get_trans_fileitems(fileitem, predicate=_keep_candidate_item)

        def _filter_allowed_file_items(
                candidates: List[Tuple[FileItem, bool]]
        ) -> List[Tuple[FileItem, bool]]:
            """
            将候选文件项筛选为本轮允许整理的文件项。
            """
            return [
                (candidate_item, candidate_bluray_dir)
                for candidate_item, candidate_bluray_dir in candidates
                if _is_allowed_transfer_item(candidate_item, candidate_bluray_dir)
            ]

        preview_cache: Optional[Dict[str, Any]] = (
            self._create_preview_cache() if preview else None
        )

        def _get_download_history_oper() -> DownloadHistoryOper:
            """预览模式复用单个 DownloadHistoryOper 实例，非预览保持原样创建。"""
            if preview_cache is None:
                return DownloadHistoryOper()
            opers_cache = preview_cache.setdefault("opers", {})
            download_oper = opers_cache.get("downloadhis")
            if download_oper is None:
                download_oper = DownloadHistoryOper()
                opers_cache["downloadhis"] = download_oper
            return download_oper

        def _resolve_cached_download_history(
                downloadhis: DownloadHistoryOper,
                target_file_path: Path,
                is_bluray_dir: bool,
                target_download_hash: Optional[str],
        ) -> Optional[DownloadHistory]:
            """预览模式按目录/蓝光标记/hash 复用下载历史查询结果。"""
            if preview_cache is None:
                return self._resolve_download_history(
                    downloadhis=downloadhis,
                    file_path=target_file_path,
                    bluray_dir=is_bluray_dir,
                    download_hash=target_download_hash,
                )
            history_cache = preview_cache.setdefault("download_history", {})
            scope_path = (
                target_file_path.as_posix()
                if is_bluray_dir
                else target_file_path.parent.as_posix()
            )
            cache_key = (scope_path, is_bluray_dir, target_download_hash)
            if cache_key not in history_cache:
                history_cache[cache_key] = self._resolve_download_history(
                    downloadhis=downloadhis,
                    file_path=target_file_path,
                    bluray_dir=is_bluray_dir,
                    download_hash=target_download_hash,
                )
            return history_cache[cache_key]

        def _get_cached_subscribe_custom_words(
                history_record: Optional[DownloadHistory],
        ) -> Optional[List[str]]:
            """预览模式复用同一下载历史的自定义识别词查询结果。"""
            if preview_cache is None:
                return self._get_subscribe_custom_words(history_record)
            if not history_record:
                return None
            words_cache = preview_cache.setdefault("subscribe_custom_words", {})
            note = getattr(history_record, "note", None)
            note_source = note.get("source") if isinstance(note, dict) else None
            cache_key = (
                getattr(history_record, "id", None),
                getattr(history_record, "download_hash", None),
                getattr(history_record, "custom_words", None),
                note_source,
            )
            if cache_key not in words_cache:
                words_cache[cache_key] = self._get_subscribe_custom_words(
                    history_record
                )
            cached_words = words_cache[cache_key]
            return list(cached_words) if cached_words is not None else None

        def _build_main_meta(
                main_fileitem: FileItem,
                main_bluray_dir: bool,
                download_history_oper: DownloadHistoryOper,
        ) -> Optional[MetaBase]:
            """
            构建主视频元数据。
            """
            main_path = Path(main_fileitem.path)
            main_download_history = _resolve_cached_download_history(
                downloadhis=download_history_oper,
                target_file_path=main_path,
                is_bluray_dir=main_bluray_dir,
                target_download_hash=download_hash,
            )
            return _build_file_meta(
                main_path,
                custom_word_list=_get_cached_subscribe_custom_words(
                    main_download_history
                ),
                file_download_history=main_download_history,
                current_file_item=main_fileitem,
                is_bluray_dir=main_bluray_dir,
            )

        def _append_item(
                planned_items: List[Tuple[FileItem, bool]],
                seen_file_keys: set[Tuple[str, str]],
                item: FileItem,
                is_bluray_dir: bool,
        ) -> bool:
            """
            添加待整理文件项并去重。
            """
            file_key = self.__get_file_key(item)
            if file_key in seen_file_keys:
                return False
            planned_items.append((item, is_bluray_dir))
            seen_file_keys.add(file_key)
            return True

        def _build_directory_index(
                items: List[Tuple[FileItem, bool]]
        ) -> Tuple[
            Dict[Tuple[str, str], List[FileItem]],
            Dict[Tuple[str, str], List[Tuple[FileItem, bool]]],
        ]:
            """
            基于已遍历结果构建同目录主视频和附加文件索引。
            """
            main_items_by_dir: Dict[Tuple[str, str], List[FileItem]] = {}
            extra_items_by_dir: Dict[Tuple[str, str], List[Tuple[FileItem, bool]]] = {}
            for item, is_bluray_dir in items:
                if not item or item.type != "file":
                    continue
                dir_key = self.__get_file_parent_key(item)
                if not is_bluray_dir and self.__is_media_file(item):
                    main_items_by_dir.setdefault(dir_key, []).append(item)
                elif self.__is_subtitle_file(item) or self.__is_audio_file(item):
                    extra_items_by_dir.setdefault(dir_key, []).append((item, is_bluray_dir))
            return main_items_by_dir, extra_items_by_dir

        def _get_single_file_sibling_items(
                current_fileitem: FileItem,
        ) -> Tuple[List[FileItem], List[Tuple[FileItem, bool]]]:
            """
            单文件整理时只额外读取一次父目录，收集同目录主视频和附加文件。
            """
            storagechain = StorageChain()
            if not hasattr(storagechain, "get_parent_item") or not hasattr(
                    storagechain, "list_files"
            ):
                return [], []
            parent_item = storagechain.get_parent_item(current_fileitem)
            if not parent_item:
                return [], []
            main_fileitems: List[FileItem] = []
            extra_items: List[Tuple[FileItem, bool]] = []
            for item in storagechain.list_files(parent_item, recursion=False) or []:
                if not item or item.type != "file":
                    continue
                if self.__is_media_file(item):
                    main_fileitems.append(item)
                    continue
                if not (self.__is_subtitle_file(item) or self.__is_audio_file(item)):
                    continue
                if not _is_allowed_transfer_item(item, False):
                    continue
                extra_items.append((item, False))
            return main_fileitems, extra_items

        def _plan_file_items(
                items: List[Tuple[FileItem, bool]]
        ) -> Tuple[List[Tuple[FileItem, bool]], Dict[Tuple[str, str], MetaBase]]:
            """
            生成最终整理顺序：主视频优先，同名附加文件跟随，剩余附加文件最后处理。
            """
            if not items:
                return [], {}

            download_history_oper = _get_download_history_oper()
            inherited_map: Dict[Tuple[str, str], MetaBase] = {}
            main_items_by_dir, extra_items_by_dir = _build_directory_index(items)
            main_items = [
                (item, is_bluray_dir)
                for item, is_bluray_dir in items
                if item
                and (is_bluray_dir or (item.type == "file" and self.__is_media_file(item)))
            ]

            single_file_mode = len(items) == 1 and fileitem.type == "file"
            if single_file_mode:
                current_item, current_bluray_dir = items[0]
                if current_item.type == "file":
                    current_dir_key = self.__get_file_parent_key(current_item)
                    if not current_bluray_dir and self.__is_media_file(current_item):
                        # sync_extra_files=False 时严禁扫描并附带未选中的同目录伴随字幕/音轨
                        if not sync_extra_files:
                            return list(items), inherited_map
                        _, sibling_extra_items = _get_single_file_sibling_items(
                            current_item
                        )
                        main_items = [(current_item, current_bluray_dir)]
                        main_items_by_dir[current_dir_key] = [current_item]
                        extra_items_by_dir[current_dir_key] = sibling_extra_items
                    elif self.__is_subtitle_file(current_item) or self.__is_audio_file(current_item):
                        sibling_main_items, _ = _get_single_file_sibling_items(
                            current_item
                        )
                        related_main_file_key = self.__get_related_main_file_key(
                            extra_fileitem=current_item,
                            main_fileitems=sibling_main_items,
                        )
                        related_main_fileitem = next(
                            (
                                main_item
                                for main_item in sibling_main_items
                                if self.__get_file_key(main_item) == related_main_file_key
                            ),
                            None,
                        )
                        if related_main_fileitem:
                            main_meta = _build_main_meta(
                                related_main_fileitem,
                                False,
                                download_history_oper,
                            )
                            if main_meta:
                                inherited_map[self.__get_file_key(current_item)] = deepcopy(main_meta)
                        elif sibling_main_items:
                            # 严格/非点剥离 stem 未命中时，回退按同媒体身份匹配同目录唯一主视频
                            current_path = Path(current_item.path)
                            current_download_history = _resolve_cached_download_history(
                                downloadhis=download_history_oper,
                                target_file_path=current_path,
                                is_bluray_dir=False,
                                target_download_hash=download_hash,
                            )
                            current_custom_words = _get_cached_subscribe_custom_words(
                                current_download_history
                            )
                            extra_meta = _build_path_meta(
                                current_path,
                                custom_word_list=current_custom_words,
                            )
                            if extra_meta:
                                matched_main_items: List[FileItem] = []
                                for sibling_main in sibling_main_items:
                                    sibling_path_meta = _build_path_meta(
                                        Path(sibling_main.path),
                                        custom_word_list=current_custom_words,
                                    )
                                    if self.__is_same_media_meta(sibling_path_meta, extra_meta):
                                        matched_main_items.append(sibling_main)
                                if len(matched_main_items) == 1:
                                    main_meta = _build_main_meta(
                                        matched_main_items[0],
                                        False,
                                        download_history_oper,
                                    )
                                    if main_meta:
                                        inherited_map[self.__get_file_key(current_item)] = (
                                            self.sync_companion_meta(extra_meta, main_meta)
                                        )
                        return list(items), inherited_map

            if not main_items:
                return list(items), inherited_map

            planned_items: List[Tuple[FileItem, bool]] = []
            seen_file_keys: set[Tuple[str, str]] = set()
            extra_meta_cache: Dict[Tuple[str, Tuple[str, ...]], Optional[MetaBase]] = {}

            def _get_cached_extra_meta(
                    extra_path: Path,
                    custom_word_list: Optional[List[str]],
            ) -> Optional[MetaBase]:
                """
                同一组识别词下的附加文件只解析一次。
                """
                custom_words_key = tuple(custom_word_list or [])
                cache_key = (extra_path.as_posix(), custom_words_key)
                if cache_key not in extra_meta_cache:
                    extra_meta_cache[cache_key] = _build_path_meta(
                        extra_path,
                        custom_word_list=list(custom_words_key) or None,
                    )
                return extra_meta_cache[cache_key]

            for main_item, main_bluray_dir in main_items:
                _append_item(planned_items, seen_file_keys, main_item, main_bluray_dir)
                if main_bluray_dir or not self.__is_media_file(main_item):
                    continue

                main_path = Path(main_item.path)
                main_download_history = _resolve_cached_download_history(
                    downloadhis=download_history_oper,
                    target_file_path=main_path,
                    is_bluray_dir=main_bluray_dir,
                    target_download_hash=download_hash,
                )
                subscribe_custom_words = _get_cached_subscribe_custom_words(
                    main_download_history
                )
                main_meta = _build_file_meta(
                    main_path,
                    custom_word_list=subscribe_custom_words,
                    file_download_history=main_download_history,
                    current_file_item=main_item,
                    is_bluray_dir=main_bluray_dir,
                )
                if not main_meta:
                    continue

                dir_key = self.__get_file_parent_key(main_item)
                main_fileitems = main_items_by_dir.get(dir_key) or [main_item]
                main_file_key = self.__get_file_key(main_item)
                # 缓存已补全的主视频元数据，主循环直接复用避免重复探针
                inherited_map[main_file_key] = deepcopy(main_meta)
                for extra_item, extra_bluray_dir in extra_items_by_dir.get(dir_key, []):
                    if self.__get_file_key(extra_item) in seen_file_keys:
                        continue
                    related_main_file_key = self.__get_related_main_file_key(
                        extra_fileitem=extra_item,
                        main_fileitems=main_fileitems,
                    )
                    if related_main_file_key:
                        if related_main_file_key == main_file_key:
                            if _append_item(
                                    planned_items,
                                    seen_file_keys,
                                    extra_item,
                                    extra_bluray_dir,
                            ):
                                inherited_map[self.__get_file_key(extra_item)] = deepcopy(main_meta)
                        continue

                    if single_file_mode:
                        continue

                    extra_meta = _get_cached_extra_meta(
                        Path(extra_item.path),
                        subscribe_custom_words,
                    )
                    matched_same_media = self.__is_same_media_meta(main_meta, extra_meta)
                    # 外部显式传入 meta 整理单主视频目录时，将同目录未认领伴随字幕也同步绑定到该唯一主视频
                    if not matched_same_media and not (
                            meta is not None and len(main_fileitems) == 1
                    ):
                        continue
                    if _append_item(
                            planned_items,
                            seen_file_keys,
                            extra_item,
                            extra_bluray_dir,
                    ):
                        if meta is not None:
                            inherited_map[self.__get_file_key(extra_item)] = deepcopy(main_meta)
                        else:
                            inherited_map[self.__get_file_key(extra_item)] = (
                                self.sync_companion_meta(extra_meta, main_meta)
                            )

            for item, is_bluray_dir in items:
                _append_item(planned_items, seen_file_keys, item, is_bluray_dir)

            return planned_items, inherited_map

        candidate_file_items: List[Tuple[FileItem, bool]] = []
        try:
            candidate_file_items = _collect_candidate_file_items()
            file_items = _filter_allowed_file_items(candidate_file_items)
        except OperationInterrupted:
            return False, f"{fileitem.name} 已取消"
        finally:
            candidate_file_items.clear()

        if not file_items:
            if not preview and download_hash:
                self.__mark_torrent_completed_if_done(download_hash, downloader)
            if has_episode_format_template and not matched_episode_format_template:
                logger.info(f"{fileitem.path} 未匹配到集数定位模板，跳过整理")
                if preview:
                    return True, {
                        "summary": {"total": 0, "success": 0, "failed": 0},
                        "items": [],
                        "message": "",
                    }
                return True, ""
            logger.warn(f"{fileitem.path} 没有找到可整理的媒体文件")
            return False, f"{fileitem.name} 没有找到可整理的媒体文件"

        file_items, inherited_meta_map = _plan_file_items(file_items)

        planned_file_count = len(file_items)
        # 旧目标清理延后到新转移真实成功后执行，避免新整理失败/中断导致旧文件提前被删
        pending_cleanup_dest: Optional[FileItem] = (
            cleanup_dest_fileitem
            if (cleanup_dest_fileitem and planned_file_count and not preview)
            else None
        )
        pending_cleanup_registered = False

        if preview:
            logger.info(f"正在预览 {planned_file_count} 个文件的整理路径...")
        else:
            logger.info(f"正在计划整理 {planned_file_count} 个文件...")

        # 整理所有文件
        transfer_tasks: List[TransferTask] = []
        queued_count = 0
        skipped_history_count = 0
        skipped_torrents: Dict[str, Optional[str]] = {}
        try:
            for file_item, bluray_dir in file_items:
                if global_vars.is_system_stopped:
                    raise OperationInterrupted()
                if continue_callback and not continue_callback():
                    raise OperationInterrupted()
                file_path = Path(file_item.path)

                # 自动整理继续按全部历史去重；手动整理可清理失败记录，或按用户确认清理成功记录。
                if (not force or reorganize) and not preview:
                    transfer_history_oper = TransferHistoryOper()
                    transferd = self._get_manual_transfer_history(
                        fileitem=file_item,
                        transfer_history_oper=transfer_history_oper,
                        include_move_dest=manual,
                    )
                    if transferd:
                        should_reorganize = manual and (
                            reorganize or not transferd.status
                        )
                        if should_reorganize:
                            state, message = self._delete_manual_transfer_history(
                                history=transferd,
                                transfer_history_oper=transfer_history_oper,
                            )
                            if not state:
                                all_success = False
                                logger.error(message)
                                err_msgs.append(message)
                                continue
                            logger.info(
                                f"{file_item.path} 已清理旧整理记录，继续重新整理。"
                            )
                            transferd = None
                    if transferd:
                        skipped_history_count += 1
                        if not transferd.status:
                            all_success = False
                        candidate_hash = download_hash or transferd.download_hash
                        candidate_downloader = downloader or transferd.downloader
                        if candidate_hash and not skipped_torrents.get(candidate_hash):
                            skipped_torrents[candidate_hash] = candidate_downloader
                        logger.info(
                            f"{file_item.path} 已整理过，如需重新处理，请删除整理记录。"
                        )
                        err_msgs.append(f"{file_item.name} 已整理过")
                        continue

                # 处于瞬态错误退避冷却窗口的自动整理任务，本轮跳过入队且不补打已整理标签
                if (
                    not manual
                    and not force
                    and not preview
                    and self._is_in_transient_backoff(file_item)
                ):
                    all_success = False
                    logger.debug(
                        f"{file_item.path} 处于瞬态整理错误退避冷却期，跳过本轮整理等待下次重试"
                    )
                    continue

                # 提前获取下载历史，以便获取自定义识别词
                downloadhis = _get_download_history_oper()
                download_history = _resolve_cached_download_history(
                    downloadhis=downloadhis,
                    target_file_path=file_path,
                    is_bluray_dir=bluray_dir,
                    target_download_hash=download_hash,
                )

                # 统一优先复用规划阶段已同步/补全的元数据（含外部显式传 meta 时的目录伴随字幕同步）
                inherited_meta = inherited_meta_map.get(
                    self.__get_file_key(file_item)
                )
                if inherited_meta:
                    file_meta = deepcopy(inherited_meta)
                else:
                    file_meta = _build_file_meta(
                        file_path,
                        custom_word_list=_get_cached_subscribe_custom_words(
                            download_history
                        ),
                        file_download_history=download_history,
                        current_file_item=file_item,
                        is_bluray_dir=bluray_dir,
                    )

                if not file_meta:
                    all_success = False
                    candidate_hash = download_hash or (
                        download_history.download_hash if download_history else None
                    )
                    candidate_downloader = downloader or (
                        download_history.downloader if download_history else None
                    )
                    if candidate_hash and not skipped_torrents.get(candidate_hash):
                        skipped_torrents[candidate_hash] = candidate_downloader
                    logger.error(f"{file_path.name} 无法识别有效信息")
                    err_msgs.append(f"{file_path.name} 无法识别有效信息")
                    continue

                # 获取下载Hash
                if download_history and (not downloader or not download_hash):
                    _downloader = download_history.downloader
                    _download_hash = download_history.download_hash
                else:
                    _downloader = downloader
                    _download_hash = download_hash

                # 自动整理预载的媒体信息来自整条下载历史；电影合集内文件年份冲突时逐文件识别。
                task_mediainfo = mediainfo
                if (
                        not manual
                        and self._is_movie_year_conflict(file_meta, task_mediainfo)
                ):
                    task_mediainfo = None

                # 后台整理
                transfer_task = TransferTask(
                    fileitem=file_item,
                    meta=file_meta,
                    mediainfo=task_mediainfo,
                    media_source=media_source,
                    target_directory=target_directory,
                    target_storage=target_storage,
                    target_path=target_path,
                    transfer_type=transfer_type,
                    scrape=scrape,
                    library_type_folder=library_type_folder,
                    library_category_folder=library_category_folder,
                    username=download_history.username if download_history else None,
                    downloader=_downloader,
                    download_hash=_download_hash,
                    download_history=download_history,
                    transfer_batch_id=transfer_batch_id,
                    manual=manual,
                    background=background,
                    preview=preview,
                )
                if background:
                    if self.put_to_queue(task=transfer_task):
                        if pending_cleanup_dest and not pending_cleanup_registered:
                            self._register_pending_dest_cleanup(
                                transfer_task.fileitem, pending_cleanup_dest
                            )
                            pending_cleanup_registered = True
                        queued_count += 1
                        logger.info(f"{file_path.name} 已添加到整理队列")
                    else:
                        logger.debug(f"{file_path.name} 已在整理队列中，跳过")
                else:
                    # 加入列表
                    if self.__put_to_jobview(transfer_task):
                        self.__register_scrape_batch_task(transfer_task)
                        transfer_tasks.append(transfer_task)
                        queued_count += 1
                    else:
                        logger.debug(f"{file_path.name} 已在整理列表中，跳过")
        except OperationInterrupted:
            for remaining_task in transfer_tasks:
                self.jobview.remove_task(remaining_task.fileitem)
                self.jobview.try_remove_job(remaining_task)
                self.__finish_scrape_batch_task(remaining_task)
            transfer_tasks.clear()
            return False, f"{fileitem.name} 已取消"
        finally:
            file_items.clear()
            del file_items
            self.__close_scrape_batch(transfer_batch_id)

        # 实时整理
        preview_items: List[dict] = []

        def _preview_callback(task: TransferTask, transferinfo: TransferInfo) -> Tuple[bool, str]:
            item_meta = task.meta
            item_media = task.mediainfo
            preview_items.append(
                {
                    "source": task.fileitem.path,
                    "target": transferinfo.target_item.path if transferinfo.target_item else None,
                    "target_dir": transferinfo.target_diritem.path if transferinfo.target_diritem else None,
                    "success": transferinfo.success,
                    "message": transferinfo.message,
                    "type": item_media.type.value if item_media and item_media.type else None,
                    "title": item_media.title_year if item_media else None,
                    "season": item_meta.begin_season if item_meta else None,
                    "episode": item_meta.begin_episode if item_meta else None,
                    "episode_end": item_meta.end_episode if item_meta else None,
                    "part": item_meta.part if item_meta else None,
                    "org_string": item_meta.org_string if item_meta else None,
                    "apply_words": item_meta.apply_words if item_meta else [],
                    "resource_team": item_meta.resource_team if item_meta else None,
                    "customization": item_meta.customization if item_meta else None,
                    "content_variant": getattr(item_meta, "content_variant", None) if item_meta else None,
                }
            )
            return transferinfo.success, transferinfo.message

        if transfer_tasks:
            # 总数量
            total_num = len(transfer_tasks)
            # 已处理数量
            processed_num = 0
            # 失败数量
            fail_num = 0
            # 已完成文件
            finished_files = []
            # 记录本次同步整理实际产出的目标文件，避免同路径覆盖后误删刚落盘的新文件
            produced_target_items: List[FileItem] = []
            handled_task_indices: set[int] = set()
            interrupted = False

            def _sync_default_callback(
                task: TransferTask, transferinfo: TransferInfo
            ) -> Tuple[bool, str]:
                if transferinfo and transferinfo.success and transferinfo.target_item:
                    produced_target_items.append(transferinfo.target_item)
                return self.__default_callback(task, transferinfo)

            progress = None
            if not preview:
                # 启动进度
                progress = ProgressHelper(ProgressKey.FileTransfer)
                progress.start()
                __process_msg = f"开始整理，共 {total_num} 个文件 ..."
                logger.info(__process_msg)
                progress.update(value=0, text=__process_msg)
            pass_preview_cache = (
                preview_cache is not None
                and self._supports_preview_cache(self.__handle_transfer)
            )
            try:
                for task_idx, transfer_task in enumerate(transfer_tasks):
                    if global_vars.is_system_stopped:
                        interrupted = True
                        break
                    if continue_callback and not continue_callback():
                        interrupted = True
                        break
                    handled_task_indices.add(task_idx)
                    if not preview:
                        # 更新进度
                        __process_msg = f"正在整理 （{processed_num + fail_num + 1}/{total_num}）{transfer_task.fileitem.name} ..."
                        logger.info(__process_msg)
                        progress.update(
                            value=(processed_num + fail_num) / total_num * 100,
                            text=__process_msg,
                            data={
                                "current": Path(transfer_task.fileitem.path).as_posix(),
                                "finished": finished_files,
                            },
                        )
                    try:
                        self.__start_job_execution(transfer_task)
                        handle_kwargs: Dict[str, Any] = {
                            "task": transfer_task,
                            "callback": (
                                _preview_callback
                                if preview
                                else _sync_default_callback
                            ),
                        }
                        if pass_preview_cache:
                            handle_kwargs["preview_cache"] = preview_cache
                        state, err_msg = self.__handle_transfer(**handle_kwargs)
                    except Exception as e:
                        logger.error(
                            f"{transfer_task.fileitem.name} 整理任务处理出现错误："
                            f"{e} - {traceback.format_exc()}"
                        )
                        if not preview:
                            self.__fail_transfer_task(transfer_task)
                        state, err_msg = False, str(e)
                    finally:
                        self.__finish_job_execution(transfer_task)
                    if not state:
                        all_success = False
                        logger.warn(f"{transfer_task.fileitem.name} {err_msg}")
                        err_msgs.append(f"{transfer_task.fileitem.name} {err_msg}")
                        if preview:
                            # 预览模式不走默认回调，这里需要手动收敛任务状态，避免残留 running
                            self.jobview.fail_task(transfer_task)
                            self.jobview.try_remove_job(transfer_task)
                        if preview and (not preview_items or preview_items[-1].get("source") != transfer_task.fileitem.path):
                            preview_items.append(
                                {
                                    "source": transfer_task.fileitem.path,
                                    "target": None,
                                    "target_dir": None,
                                    "success": False,
                                    "message": err_msg,
                                    "type": None,
                                    "title": None,
                                    "season": transfer_task.meta.begin_season if transfer_task.meta else None,
                                    "episode": transfer_task.meta.begin_episode if transfer_task.meta else None,
                                    "episode_end": transfer_task.meta.end_episode if transfer_task.meta else None,
                                    "part": transfer_task.meta.part if transfer_task.meta else None,
                                    "org_string": transfer_task.meta.org_string if transfer_task.meta else None,
                                    "apply_words": transfer_task.meta.apply_words if transfer_task.meta else [],
                                    "resource_team": transfer_task.meta.resource_team if transfer_task.meta else None,
                                    "customization": transfer_task.meta.customization if transfer_task.meta else None,
                                    "content_variant": getattr(transfer_task.meta, "content_variant", None) if transfer_task.meta else None,
                                }
                            )
                        fail_num += 1
                    else:
                        if preview:
                            # 预览模式手动标记完成，确保可重复预览
                            self.jobview.finish_task(transfer_task)
                            self.jobview.try_remove_job(transfer_task)
                        processed_num += 1
                    # 记录已完成
                    finished_files.append(Path(transfer_task.fileitem.path).as_posix())
            finally:
                # 同步循环因中断提前退出时，必须回收未执行任务的队列视图、已终态作业与刮削批次计数
                for task_idx, remaining_task in enumerate(transfer_tasks):
                    if task_idx in handled_task_indices:
                        continue
                    self.jobview.remove_task(remaining_task.fileitem)
                    self.jobview.try_remove_job(remaining_task)
                    self.__finish_scrape_batch_task(remaining_task)
                transfer_tasks.clear()
                del transfer_tasks

            # 整理结束
            if not preview:
                __end_msg = (
                    f"整理队列处理完成，共整理 {total_num} 个文件，失败 {fail_num} 个"
                )
                logger.info(__end_msg)
                progress.update(value=100, text=__end_msg, data={})
                progress.end()

            # 同步模式仅在全部新整理成功且未中断后，再清理不同的旧目标文件
            if (
                pending_cleanup_dest
                and not background
                and not interrupted
                and all_success
                and processed_num > 0
                and not any(
                    self._is_same_fileitem_target(pending_cleanup_dest, produced_item)
                    for produced_item in produced_target_items
                )
            ):
                cleanup_state = StorageChain().delete_media_file(pending_cleanup_dest)
                if not cleanup_state:
                    return False, f"{pending_cleanup_dest.path} 删除失败"

        # 下载器任务在这一轮可能因为全部命中历史或无法识别元数据而没有实际入队，
        # 这里补打一遍已整理标签，避免同一种子被重复扫描（#6909）。
        if not preview and queued_count == 0:
            if download_hash and not skipped_torrents.get(download_hash):
                skipped_torrents[download_hash] = downloader
            for skipped_hash, skipped_downloader in skipped_torrents.items():
                logger.info(f"补充设置下载任务已整理标签：{skipped_hash}")
                self.__mark_torrent_completed_if_done(
                    skipped_hash, skipped_downloader
                )

        all_history_skipped = (
            manual
            and all_success
            and planned_file_count > 0
            and skipped_history_count == planned_file_count
            and len(err_msgs) > 2
            and all(message.endswith("已整理过") for message in err_msgs)
        )
        error_msg = "、".join(err_msgs[:2]) + (
            f"，等{len(err_msgs)}个文件已整理过" if all_history_skipped
            else f"，等{len(err_msgs)}个文件错误！" if len(err_msgs) > 2 else ""
        )
        if preview:
            return all_success, {
                "summary": {
                    "total": len(preview_items),
                    "success": len([item for item in preview_items if item.get("success")]),
                    "failed": len([item for item in preview_items if not item.get("success")]),
                },
                "items": preview_items,
                "message": error_msg,
            }
        return all_success, error_msg

    def remote_transfer(
            self,
            arg_str: str,
            channel: MessageChannel,
            userid: Union[str, int] = None,
            source: Optional[str] = None,
    ):
        """
        远程重新整理，参数 历史记录ID 来源前缀:媒体ID|类型
        """

        def args_error():
            self.post_message(
                Notification(
                    channel=channel,
                    source=source,
                    title="请输入正确的命令格式：/redo [id] 或 /redo [id] [来源前缀:媒体ID]|[类型]，"
                          "[id] 为整理记录编号",
                    userid=userid,
                    save_history=False,
                )
            )

        if not arg_str:
            args_error()
            return
        arg_strs = str(arg_str).split()
        if len(arg_strs) not in (1, 2):
            args_error()
            return
        # 历史记录ID
        logid = arg_strs[0]
        if not logid.isdigit():
            args_error()
            return
        if len(arg_strs) == 1:
            state, errmsg = self.redo_transfer_history(int(logid))
            if not state:
                self.post_message(
                    Notification(
                        channel=channel,
                        title="手动整理失败",
                        source=source,
                        text=errmsg,
                        userid=userid,
                        link=settings.MP_DOMAIN("#/history"),
                        save_history=False,
                    )
                )
            return
        # 带来源前缀的媒体 ID；旧格式继续兼容纯数字 TMDB ID 和非数字豆瓣 ID。
        id_strs = arg_strs[1].split("|")
        media_id = id_strs[0]
        if not logid.isdigit():
            args_error()
            return
        # 类型
        type_str = id_strs[1] if len(id_strs) > 1 else None
        if not type_str or type_str not in [MediaType.MOVIE.value, MediaType.TV.value]:
            args_error()
            return
        state, errmsg = self.__re_transfer(
            logid=int(logid), mtype=MediaType(type_str), mediaid=media_id
        )
        if not state:
            self.post_message(
                Notification(
                    channel=channel,
                    title="手动整理失败",
                    source=source,
                    text=errmsg,
                    userid=userid,
                    link=settings.MP_DOMAIN("#/history"),
                    save_history=False,
                )
            )
            return

    @staticmethod
    def build_failed_transfer_buttons(
            history_id: Optional[int],
    ) -> Optional[List[List[dict]]]:
        """
        构建整理失败通知的操作按钮。
        """
        if not history_id:
            return None
        return [
            [{"text": "重新整理", "callback_data": f"transfer_retry_{history_id}", "style": "primary"}]
        ]

    def redo_transfer_history(self, history_id: int) -> Tuple[bool, str]:
        """
        按历史记录直接重新整理，自动重新识别媒体信息。
        """
        return self.__re_transfer(logid=history_id)

    def __re_transfer(
            self, logid: int, mtype: MediaType = None, mediaid: Optional[str] = None
    ) -> Tuple[bool, str]:
        """
        根据历史记录，重新识别整理，只支持简单条件
        :param logid: 历史记录ID
        :param mtype: 媒体类型
        :param mediaid: 带来源前缀的媒体 ID，或旧格式 TMDB/豆瓣 ID
        """
        # 查询历史记录
        history: TransferHistory = TransferHistoryOper().get(logid)
        if not history:
            logger.error(f"整理记录不存在，ID：{logid}")
            return False, "整理记录不存在"
        # 按源存储统一校验源文件/目录存在性（兼容本地、网盘、SMB、Alist、Rclone）
        src_fileitem_data = getattr(history, "src_fileitem", None)
        if isinstance(src_fileitem_data, dict):
            src_fileitem = FileItem(**src_fileitem_data)
        elif getattr(history, "src", None):
            raw_src_path = Path(history.src)
            src_fileitem = FileItem(
                storage=getattr(history, "src_storage", None) or "local",
                path=raw_src_path.as_posix(),
                name=raw_src_path.name,
                basename=raw_src_path.stem,
                type="file",
                extension=raw_src_path.suffix.lstrip(".") or None,
            )
        else:
            return False, "历史记录缺少源文件信息"
        src_path = Path(src_fileitem.path)
        exists_result = StorageChain().exists(src_fileitem)
        if exists_result is None and (src_fileitem.storage or "local") == "local":
            exists_result = src_path.exists()
        if not exists_result:
            return False, f"源目录不存在：{src_path}"
        # 查询媒体信息
        if mtype and mediaid:
            media_source, source_media_id = parse_media_key(mediaid)
            if media_source and source_media_id:
                mediainfo = self.recognize_media(
                    mtype=mtype,
                    source=media_source,
                    mediaid=source_media_id,
                    episode_group=history.episode_group,
                )
            else:
                mediainfo = self.recognize_media(
                    mtype=mtype,
                    tmdbid=int(mediaid) if str(mediaid).isdigit() else None,
                    doubanid=mediaid if not str(mediaid).isdigit() else None,
                    episode_group=history.episode_group,
                )
            if mediainfo:
                # 更新媒体图片
                self.obtain_images(mediainfo=mediainfo)
        else:
            recognize_context = MediaChain().recognize_by_path(
                str(src_path),
                episode_group=history.episode_group,
                obtain_images=True,
            )
            mediainfo = recognize_context.media_info if recognize_context else None
        if not mediainfo:
            if mtype or mediaid:
                mtype_str = mtype.value if isinstance(mtype, MediaType) else (mtype or "未知")
                return False, f"未识别到媒体信息，类型：{mtype_str}，id：{mediaid}"
            return False, f"未识别到媒体信息：{src_path.name}"
        # 重新执行整理
        logger.info(f"{src_path.name} 识别为：{mediainfo.title_year}")

        # 仅在历史记录成功且非移动模式时，将旧目标交给 do_transfer 在新整理成功后安全清理；
        # 严禁在 status=0 失败记录上或新整理执行前直接删除 dest_fileitem。
        cleanup_dest_fileitem: Optional[FileItem] = None
        if (
            getattr(history, "status", None)
            and not self._is_successful_move_history(history)
            and isinstance(getattr(history, "dest_fileitem", None), dict)
        ):
            cleanup_dest_fileitem = FileItem(**history.dest_fileitem)

        # 强制整理
        state, errmsg = self.do_transfer(
            fileitem=src_fileitem,
            mediainfo=mediainfo,
            downloader=history.downloader,
            download_hash=history.download_hash,
            force=True,
            background=False,
            manual=True,
            cleanup_dest_fileitem=cleanup_dest_fileitem,
        )
        if not state:
            return False, errmsg

        return True, ""

    def manual_transfer(
            self,
            fileitem: FileItem,
            target_storage: Optional[str] = None,
            target_path: Path = None,
            tmdbid: Optional[int] = None,
            doubanid: Optional[str] = None,
            media_source: Optional[str] = None,
            media_id: Optional[str] = None,
            mtype: MediaType = None,
            season: Optional[int] = None,
            episode_group: Optional[str] = None,
            transfer_type: Optional[str] = None,
            epformat: EpisodeFormat = None,
            min_filesize: Optional[int] = 0,
            scrape: Optional[bool] = None,
            library_type_folder: Optional[bool] = None,
            library_category_folder: Optional[bool] = None,
            force: Optional[bool] = False,
            background: Optional[bool] = False,
            downloader: Optional[str] = None,
            download_hash: Optional[str] = None,
            preview: Optional[bool] = False,
            sync_extra_files: Optional[bool] = True,
            cleanup_dest_fileitem: Optional[FileItem] = None,
            bangumiid: Optional[int] = None,
            anilistid: Optional[int] = None,
            reorganize: Optional[bool] = False,
            meta: MetaBase = None,
    ) -> Tuple[bool, Union[str, dict]]:
        """
        手动整理，支持复杂条件，带进度显示
        :param fileitem: 文件项
        :param target_storage: 目标存储
        :param target_path: 目标路径
        :param tmdbid: TMDB ID
        :param doubanid: 豆瓣ID
        :param bangumiid: Bangumi ID
        :param anilistid: AniList ID
        :param media_source: 媒体数据源
        :param media_id: 数据源原生ID
        :param mtype: 媒体类型
        :param season: 季度
        :param episode_group: 剧集组
        :param transfer_type: 整理类型
        :param epformat: 剧集格式
        :param min_filesize: 最小文件大小(MB)
        :param scrape: 是否刮削元数据
        :param library_type_folder: 是否按类型建立目录
        :param library_category_folder: 是否按类别建立目录
        :param force: 是否强制整理
        :param background: 是否后台运行
        :param downloader: 下载器名称
        :param download_hash: 下载任务哈希
        :param preview: 是否仅预览
        :param reorganize: 是否清理已有成功记录后重新整理
        :param sync_extra_files: 是否同步整理同媒体附加文件
        :param cleanup_dest_fileitem: 确认存在待整理任务后需要清理的旧目标文件
        """
        logger.info(f"手动整理：{fileitem.path} ...")
        if tmdbid or doubanid or bangumiid or anilistid or media_id:
            # 有输入媒体ID时单个识别
            # 识别媒体信息
            mediainfo: MediaInfo = MediaChain().recognize_media(
                tmdbid=tmdbid,
                doubanid=doubanid,
                bangumiid=bangumiid,
                anilistid=anilistid,
                source=media_source,
                mediaid=media_id,
                mtype=mtype,
                episode_group=episode_group,
            )
            if not mediainfo:
                return (
                    False,
                    f"媒体信息识别失败，source：{media_source}，media_id：{media_id}，"
                    f"tmdbid：{tmdbid}，doubanid：{doubanid}，"
                    f"type: {mtype.value if mtype else None}",
                )
            else:
                if media_source:
                    mediainfo.scrape_source = media_source
                # 更新媒体图片
                self.obtain_images(mediainfo=mediainfo)

            # 开始整理
            state, errmsg = self.do_transfer(
                fileitem=fileitem,
                meta=meta,
                target_storage=target_storage,
                target_path=target_path,
                mediainfo=mediainfo,
                media_source=media_source,
                transfer_type=transfer_type,
                season=season,
                epformat=epformat,
                min_filesize=min_filesize,
                scrape=scrape,
                library_type_folder=library_type_folder,
                library_category_folder=library_category_folder,
                force=force,
                background=background,
                manual=True,
                downloader=downloader,
                download_hash=download_hash,
                preview=preview,
                reorganize=reorganize,
                sync_extra_files=sync_extra_files,
                cleanup_dest_fileitem=cleanup_dest_fileitem,
            )
            if not state:
                return False, errmsg

            logger.info(f"{fileitem.path} 整理完成")
            return True, errmsg if preview else ""
        else:
            # 没有输入TMDBID时，按文件识别
            state, errmsg = self.do_transfer(
                fileitem=fileitem,
                meta=meta,
                target_storage=target_storage,
                target_path=target_path,
                media_source=media_source,
                transfer_type=transfer_type,
                season=season,
                epformat=epformat,
                min_filesize=min_filesize,
                scrape=scrape,
                library_type_folder=library_type_folder,
                library_category_folder=library_category_folder,
                force=force,
                background=background,
                manual=True,
                downloader=downloader,
                download_hash=download_hash,
                preview=preview,
                reorganize=reorganize,
                sync_extra_files=sync_extra_files,
                cleanup_dest_fileitem=cleanup_dest_fileitem,
            )
            return state, errmsg

    def send_transfer_message(
            self,
            meta: MetaBase,
            mediainfo: MediaInfo,
            transferinfo: TransferInfo,
            season_episode: Optional[str] = None,
            episodes_info: Optional[List[TmdbEpisode]] = None,
            username: Optional[str] = None,
    ):
        """
        发送入库成功的消息
        :param meta: 文件元数据
        :param mediainfo: 识别的媒体信息
        :param transferinfo: 文件整理信息
        :param season_episode: 已入库季集文本
        :param episodes_info: 当前季的全部集信息
        :param username: 用户名
        """
        self.post_message(
            Notification(
                mtype=NotificationType.Organize,
                ctype=ContentType.OrganizeSuccess,
                image=mediainfo.get_message_image(),
                username=username,
                link=settings.MP_DOMAIN("#/history"),
            ),
            meta=meta,
            mediainfo=mediainfo,
            transferinfo=transferinfo,
            season_episode=season_episode,
            episodes_info=episodes_info,
            username=username,
        )

    @staticmethod
    def _is_blocked_by_exclude_words(file_path: str, exclude_words: list) -> bool:
        """
        检查文件是否被整理屏蔽词阻止处理
        :param file_path: 文件路径
        :param exclude_words: 整理屏蔽词列表
        :return: 如果被屏蔽返回True，否则返回False
        """
        if not exclude_words:
            return False

        for keyword in exclude_words:
            if keyword and re.search(r"%s" % keyword, file_path, re.IGNORECASE):
                logger.warn(f"{file_path} 命中屏蔽词 {keyword}")
                return True
        return False

    def _can_delete_torrent(
            self, download_hash: str, downloader: str, transfer_exclude_words
    ) -> bool:
        """
        检查是否可以删除种子文件
        :param download_hash: 种子Hash
        :param downloader: 下载器名称
        :param transfer_exclude_words: 整理屏蔽词
        :return: 如果可以删除返回True，否则返回False
        """
        try:
            # 获取种子信息
            torrents = self.list_torrents(hashs=download_hash, downloader=downloader)
            if not torrents:
                return False

            # 未下载完成
            if torrents[0].progress < 100:
                return False

            # 获取种子文件列表
            torrent_files = self.torrent_files(download_hash, downloader)
            if not torrent_files:
                return False

            if not isinstance(torrent_files, list):
                torrent_files = torrent_files.data

            # 检查是否有媒体文件未被屏蔽且存在
            allowed_exts = {ext.lower() for ext in (self._allowed_exts or [])}
            save_path = torrents[0].path.parent
            for file in torrent_files:
                file_path = save_path / file.name
                # 如果存在未被屏蔽的媒体文件（不区分大小写，防 .MKV/.MP4 误删），则不删除种子
                if (
                        file_path.suffix.lower() in allowed_exts
                        and not self._is_blocked_by_exclude_words(
                    file_path.as_posix(), transfer_exclude_words
                )
                        and file_path.exists()
                ):
                    return False

            # 所有媒体文件都被屏蔽或不存在，可以删除种子
            return True

        except Exception as e:
            logger.error(f"检查种子 {download_hash} 是否需要删除失败：{e}")
            return False

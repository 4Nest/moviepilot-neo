import asyncio
from contextlib import nullcontext
import gc
import hashlib
import inspect
import json
import multiprocessing
import threading
import traceback
from datetime import datetime, timedelta
from typing import Callable, Optional, Dict, Any, List

import pytz
from apscheduler.executors.pool import ThreadPoolExecutor
from apscheduler.jobstores.base import JobLookupError
from apscheduler.schedulers.background import BackgroundScheduler
from apscheduler.triggers.cron import CronTrigger

from app import schemas
from app.chain import ChainBase
from app.chain.mediaserver import MediaServerChain
from app.chain.words import WordsSyncChain
from app.chain.recommend import RecommendChain
from app.chain.site import SiteChain
from app.chain.subscribe import SubscribeChain
from app.chain.transfer import TransferChain
from app.chain.workflow import WorkflowChain
from app.core.config import settings, global_vars
from app.core.event import Event, eventmanager
from app.core.plugin import PluginManager
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.message_oper import MessageOper
from app.db.schedulerhistory_oper import SchedulerHistoryOper
from app.db.site_oper import SiteOper
from app.db.systemconfig_oper import SystemConfigOper
from app.db.transferhistory_oper import TransferHistoryOper
from app.helper.image import WallpaperHelper
from app.helper.message import MessageHelper
from app.helper.progress import ProgressHelper
from app.helper.resource import ResourceHelper
from app.helper.server import MoviePilotServerHelper
from app.helper.service import ServiceConfigHelper
from app.helper.sites import SitesHelper  # noqa
from app.log import get_log_context, log_context, logger, new_trace_id
from app.schemas import Notification, NotificationType, Workflow
from app.schemas.types import EventType, LogScope, SystemConfigKey
from app.utils.gc import get_memory_usage
from app.utils.mixins import ConfigReloadMixin
from app.utils.singleton import SingletonClass
from app.utils.timer import TimerUtils

SCHEDULER_PROGRESS_PREFIX = "scheduler"
DEFAULT_SUBSCRIBE_SEARCH_INTERVAL = 24
# 测试兼容注入点：生产运行保持 None，数据清理统一通过各 *_oper.py 自管数据库会话
SessionFactory: Optional[Callable[[], Any]] = None


class _SchedulerHistoryProxy:
    """
    调度执行历史持久化的兼容代理，实际写入全部收口至 SchedulerHistoryOper。
    """

    @staticmethod
    def record(**kwargs):
        """通过 SchedulerHistoryOper 写入定时任务执行历史。"""
        return SchedulerHistoryOper().record(**kwargs)


# 兼容旧测试对 app.scheduler.SchedulerHistory.record 的 monkeypatch 靶点
SchedulerHistory = _SchedulerHistoryProxy


class SchedulerChain(ChainBase):
    """
    定时任务链，负责执行各类定时任务，包括数据清理等
    """
    # 每批处理的记录数，避免一次性删除过多数据导致性能问题
    DEFAULT_BATCH_SIZE = 500

    def cleanup(
            self,
            batch_size: Optional[int] = None,
            progress_callback: Optional[Callable[..., None]] = None,
    ) -> Dict[str, Any]:
        """
        按配置保留期执行分批清理。
        """
        started_at = datetime.now()
        batch_size = batch_size or self.DEFAULT_BATCH_SIZE
        if batch_size <= 0:
            batch_size = self.DEFAULT_BATCH_SIZE

        report: Dict[str, Any] = {
            "started_at": started_at.strftime("%Y-%m-%d %H:%M:%S"),
            "batch_size": batch_size,
            "enabled": bool(settings.DATA_CLEANUP_ENABLE),
            "tables": {},
            "total_deleted": 0,
        }

        if not settings.DATA_CLEANUP_ENABLE:
            report["skipped_reason"] = "disabled"
            logger.info("数据表清理总开关未开启，跳过执行")
            return report

        errors = []
        if progress_callback:
            progress_callback(value=0, text="开始清理数据表 ...")

        session_ctx = SessionFactory() if SessionFactory is not None else nullcontext(None)
        with session_ctx as db:
            plans = self._build_cleanup_plans(
                started_at=started_at,
                batch_size=batch_size,
                db=db,
            )
            total_plans = len(plans)
            for plan_index, plan in enumerate(plans):
                name = plan["name"]
                retention_days = plan["retention_days"]
                if retention_days <= 0:
                    report["tables"][name] = {
                        "deleted": 0,
                        "batches": 0,
                        "cutoff": None,
                        "retention_days": retention_days,
                        "skipped": True,
                        "reason": "retention_days<=0",
                    }
                    if progress_callback:
                        progress_callback(
                            value=(plan_index + 1) / total_plans * 100,
                            text=f"数据表 {name} 跳过清理",
                        )
                    continue

                try:
                    if progress_callback:
                        progress_callback(
                            value=plan_index / total_plans * 100,
                            text=f"正在清理数据表 {name} ...",
                        )
                    table_report = self._cleanup_in_batches(
                        table_name=name,
                        delete_batch=plan["handler"],
                    )
                    table_report["cutoff"] = plan["cutoff"]
                    table_report["retention_days"] = retention_days
                    report["tables"][name] = table_report
                    report["total_deleted"] += table_report["deleted"]
                except Exception as err:
                    errors.append(f"{name}: {str(err)}")
                    logger.error(f"数据表 {name} 清理失败：{str(err)}")
                    report["tables"][name] = {
                        "deleted": 0,
                        "batches": 0,
                        "cutoff": plan["cutoff"],
                        "retention_days": retention_days,
                        "error": str(err),
                    }
                finally:
                    if progress_callback:
                        progress_callback(
                            value=(plan_index + 1) / total_plans * 100,
                            text=f"数据表 {name} 清理处理完成",
                        )

        if errors:
            report["errors"] = errors
            logger.error(
                f"数据表清理部分失败：{json.dumps(report, ensure_ascii=False)}"
            )
            raise RuntimeError("；".join(errors))

        logger.info(f"数据表清理完成：{json.dumps(report, ensure_ascii=False)}")
        return report

    @staticmethod
    def _normalize_retention_days(retention_days: Any) -> int:
        """规范化数据表保留天数配置，非法或负值统一归零。"""
        try:
            normalized_days = int(retention_days or 0)
        except (TypeError, ValueError):
            return 0
        return max(normalized_days, 0)

    def _build_cleanup_plans(
            self,
            started_at: datetime,
            batch_size: int,
            db: Optional[Any] = None,
    ) -> List[Dict[str, Any]]:
        """
        构造各历史数据表的分批清理计划，全部通过对应 Oper 执行持久化删除。
        """
        message_days = self._normalize_retention_days(settings.DATA_CLEANUP_MESSAGE_DAYS)
        download_history_days = self._normalize_retention_days(
            settings.DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS
        )
        site_userdata_days = self._normalize_retention_days(
            settings.DATA_CLEANUP_SITE_USERDATA_DAYS
        )
        transfer_history_days = self._normalize_retention_days(
            settings.DATA_CLEANUP_TRANSFER_HISTORY_DAYS
        )

        message_cutoff = (
                started_at - timedelta(days=message_days)
        ).strftime("%Y-%m-%d")
        download_history_cutoff = (
                started_at - timedelta(days=download_history_days)
        ).strftime("%Y-%m-%d")
        site_userdata_cutoff = (
                started_at - timedelta(days=site_userdata_days)
        ).strftime("%Y-%m-%d")
        transfer_history_cutoff = (
                started_at - timedelta(days=transfer_history_days)
        ).strftime("%Y-%m-%d")

        message_oper = MessageOper(db)
        download_history_oper = DownloadHistoryOper(db)
        site_oper = SiteOper(db)
        transfer_history_oper = TransferHistoryOper(db)

        return [
            {
                "name": "message",
                "retention_days": message_days,
                "cutoff": message_cutoff,
                "handler": lambda: message_oper.delete_before(
                    before_time=message_cutoff,
                    limit=batch_size,
                ),
            },
            {
                "name": "downloadhistory",
                "retention_days": download_history_days,
                "cutoff": download_history_cutoff,
                "handler": lambda: download_history_oper.delete_before(
                    before_time=download_history_cutoff,
                    limit=batch_size,
                ),
            },
            {
                "name": "downloadfiles",
                "retention_days": download_history_days,
                "cutoff": "follow-parent-history",
                "handler": lambda: download_history_oper.delete_orphan_files(
                    limit=batch_size,
                ),
            },
            {
                "name": "siteuserdata",
                "retention_days": site_userdata_days,
                "cutoff": site_userdata_cutoff,
                "handler": lambda: site_oper.delete_userdata_before(
                    before_day=site_userdata_cutoff,
                    limit=batch_size,
                ),
            },
            {
                "name": "transferhistory",
                "retention_days": transfer_history_days,
                "cutoff": transfer_history_cutoff,
                "handler": lambda: transfer_history_oper.delete_before(
                    before_time=transfer_history_cutoff,
                    limit=batch_size,
                ),
            },
        ]

    @staticmethod
    def _cleanup_in_batches(
            table_name: str,
            delete_batch: Callable[[], int],
    ) -> Dict[str, int]:
        """
        循环执行单表分批删除，直到没有可删除数据。
        """
        total_deleted = 0
        batches = 0

        while True:
            deleted = delete_batch() or 0
            if deleted <= 0:
                break
            batches += 1
            total_deleted += deleted
            logger.info(
                f"数据表 {table_name} 清理第 {batches} 批完成，删除 {deleted} 条记录"
            )

        return {
            "deleted": total_deleted,
            "batches": batches,
        }


class Scheduler(ConfigReloadMixin, metaclass=SingletonClass):
    """
    定时任务管理
    """

    CONFIG_WATCH = {
        "DEV",
        "COOKIECLOUD_INTERVAL",
        # 凭据或本地开关变更时重建任务，避免未配置时定时任务空跑。
        "COOKIECLOUD_HOST",
        "COOKIECLOUD_KEY",
        "COOKIECLOUD_PASSWORD",
        "COOKIECLOUD_ENABLE_LOCAL",
        "MEDIASERVER_SYNC_INTERVAL",
        SystemConfigKey.MediaServers.value,
        "SUBSCRIBE_SEARCH",
        "SUBSCRIBE_SEARCH_INTERVAL",
        "SUBSCRIBE_MODE",
        "SUBSCRIBE_RSS_INTERVAL",
        "SITEDATA_REFRESH_INTERVAL",
        "DATA_CLEANUP_ENABLE",
        "DATA_CLEANUP_MESSAGE_DAYS",
        "DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS",
        "DATA_CLEANUP_SITE_USERDATA_DAYS",
        "DATA_CLEANUP_TRANSFER_HISTORY_DAYS",
        "USAGE_STATISTIC_SHARE",
    }

    def __init__(self):
        # 定时服务
        self._scheduler = None
        # 退出事件
        self._event = threading.Event()
        # 任务状态锁（仅保护内存字典与调度器句柄摘取，绝不持锁执行 shutdown 等待）
        self._lock = threading.RLock()
        # 串行化 init/stop 生命周期切换的独立锁，避免 init() 持 _lock 调 stop() 引发 AB-BA 死锁
        self._lifecycle_lock = threading.RLock()
        # 后台协程 Task/Future 强引用集合，防止 GC 提前回收导致任务运行态永久卡死
        self._background_tasks: set[Any] = set()
        self._tasks_lock = threading.Lock()
        # 各服务的运行状态
        self._jobs = {}
        # 用户认证失败次数
        self._auth_count = 0
        # 用户认证失败消息发送
        self._auth_message = False
        # 初始化
        self.init()

    def on_config_changed(self) -> None:
        """
        配置变更后重新初始化定时服务。
        """
        self.init()

    def get_reload_name(self) -> str:
        """
        获取配置重载日志中的服务名称。
        """
        return "定时服务"

    @staticmethod
    def _is_cookiecloud_configured() -> bool:
        """
        判断 CookieCloud 定时同步所需的来源与凭据配置是否完整。
        """
        key = str(settings.COOKIECLOUD_KEY or "").strip()
        password = str(settings.COOKIECLOUD_PASSWORD or "").strip()
        host = str(settings.COOKIECLOUD_HOST or "").strip()
        return bool(key and password and (host or settings.COOKIECLOUD_ENABLE_LOCAL))

    @staticmethod
    def _get_mediaserver_sync_interval(
            mediaserver: schemas.MediaServerConf,
            default_interval: Optional[int],
    ) -> Optional[int]:
        """
        获取媒体服务器的有效同步间隔，未设置时回退旧全局配置。
        """
        interval = mediaserver.sync_interval
        if interval is None:
            interval = default_interval
        try:
            interval = int(interval)
        except (TypeError, ValueError):
            return None
        return interval if interval > 0 else None

    @classmethod
    def _build_mediaserver_sync_schedules(
            cls,
            mediaservers: List[schemas.MediaServerConf],
            default_interval: Optional[int],
    ) -> List[dict]:
        """
        构建已启用媒体服务器的独立自动同步任务描述。
        """
        schedules = []
        job_ids = set()
        for mediaserver in mediaservers:
            if not mediaserver or not mediaserver.enabled or not mediaserver.name:
                continue
            interval = cls._get_mediaserver_sync_interval(
                mediaserver=mediaserver,
                default_interval=default_interval,
            )
            if not interval:
                continue
            digest = hashlib.sha256(mediaserver.name.encode("utf-8")).hexdigest()[:12]
            job_id = f"mediaserver_sync_{digest}"
            if job_id in job_ids:
                continue
            job_ids.add(job_id)
            schedules.append(
                {
                    "id": job_id,
                    "name": f"同步媒体服务器 - {mediaserver.name}",
                    "server": mediaserver.name,
                    "interval": interval,
                }
            )
        return schedules

    @staticmethod
    def _get_progress_key(job_id: str) -> str:
        """
        获取定时服务进度缓存键。
        """
        return f"{SCHEDULER_PROGRESS_PREFIX}:{job_id}"

    @staticmethod
    def _format_time(value: Optional[datetime] = None) -> str:
        """
        格式化进度事件时间。
        """
        return (value or datetime.now()).strftime("%Y-%m-%d %H:%M:%S")

    @staticmethod
    def _resolve_subscribe_search_interval(raw_interval: Any) -> int:
        """
        校验订阅搜索补全间隔（小时），非正数或非法配置时告警并回退默认值。
        """
        try:
            interval = int(raw_interval)
            if interval <= 0:
                raise ValueError("间隔必须大于 0")
            return interval
        except (TypeError, ValueError):
            logger.warning(
                f"订阅搜索间隔 SUBSCRIBE_SEARCH_INTERVAL 配置无效"
                f"（{raw_interval!r}），已回退为默认 {DEFAULT_SUBSCRIBE_SEARCH_INTERVAL} 小时"
            )
            return DEFAULT_SUBSCRIBE_SEARCH_INTERVAL

    @staticmethod
    def _preserve_running_job_state(
            target_job: dict,
            running_snapshot: Optional[dict],
    ) -> None:
        """
        在热重载重建任务表时恢复正在运行任务的运行态与起始时间，防止重入并发。
        """
        if not running_snapshot or not running_snapshot.get("running"):
            return
        target_job["running"] = True
        if running_snapshot.get("last_started_at") is not None:
            target_job["last_started_at"] = running_snapshot.get("last_started_at")
        target_job["last_finished_at"] = None
        target_job["last_error"] = None

    def _track_background_task(self, task: Any) -> None:
        """持有后台异步 Task/Future 强引用并在完成后自动移除，避免被 GC 提前回收。"""
        tasks = getattr(self, "_background_tasks", None)
        if tasks is None:
            tasks = set()
            self._background_tasks = tasks
        tasks_lock = getattr(self, "_tasks_lock", None)
        if tasks_lock is None:
            tasks_lock = threading.Lock()
            self._tasks_lock = tasks_lock

        with tasks_lock:
            tasks.add(task)

        def _cleanup(done_task: Any) -> None:
            with tasks_lock:
                tasks.discard(done_task)

        if hasattr(task, "add_done_callback"):
            task.add_done_callback(_cleanup)

    def init(self) -> None:
        """
        初始化定时服务
        """
        lifecycle_lock = getattr(self, "_lifecycle_lock", None)
        if lifecycle_lock is None:
            lifecycle_lock = threading.RLock()
            self._lifecycle_lock = lifecycle_lock
        with lifecycle_lock:
            # 在获取 self._lock 前停止旧调度器，避免工作线程 __finish_job 抢 self._lock 产生 AB-BA 死锁
            self.stop()
            self._init_scheduler_locked()

    def _init_scheduler_locked(self) -> None:
        """在持有 self._lock 状态下重建任务表与 APScheduler 实例。"""
        with self._lock:
            if settings.DEV:
                return

            # 清除上次 stop 设置的退出事件，保障热重载后运行态正常
            self._event.clear()

            # 快照热重载前仍在运行的任务状态，避免被重写为 running=False 引发并发重入
            running_jobs = {
                job_id: dict(service)
                for job_id, service in (self._jobs or {}).items()
                if service.get("running")
            }

            # 各服务的运行状态
            mediaserver_chain = MediaServerChain()
            self._jobs = {
                "cookiecloud": {
                    "name": "同步CookieCloud站点",
                    "func": SiteChain().sync_cookies,
                    "running": False,
                },
                "mediaserver_sync": {
                    "name": "同步媒体服务器",
                    "func": mediaserver_chain.sync,
                    "running": False,
                },
                "subscribe_tmdb": {
                    "name": "订阅元数据更新",
                    "func": SubscribeChain().check,
                    "running": False,
                },
                "subscribe_search": {
                    "name": "订阅搜索补全",
                    "func": SubscribeChain().search,
                    "running": False,
                    "kwargs": {"state": "R"},
                },
                "new_subscribe_search": {
                    "name": "新增订阅搜索",
                    "func": SubscribeChain().search,
                    "running": False,
                    "kwargs": {"state": "N"},
                },
                "subscribe_refresh": {
                    "name": "订阅刷新",
                    "func": SubscribeChain().refresh,
                    "running": False,
                },
                "subscribe_follow": {
                    "name": "关注的订阅分享",
                    "func": SubscribeChain().follow,
                    "running": False,
                },
                "transfer": {
                    "name": "下载文件整理",
                    "func": TransferChain().process,
                    "running": False,
                },
                "clear_cache": {
                    "name": "缓存清理",
                    "func": self.clear_cache,
                    "running": False,
                },
                "words_sync": {
                    "name": "词表远程同步",
                    "func": WordsSyncChain().auto_sync,
                    "running": False,
                },
                "data_cleanup": {
                    "name": "数据表清理",
                    "func": SchedulerChain().cleanup,
                    "running": False,
                },
                "user_auth": {
                    "name": "用户认证检查",
                    "func": self.user_auth,
                    "running": False,
                },
                "scheduler_job": {
                    "name": "公共定时服务",
                    "func": SchedulerChain().scheduler_job,
                    "running": False,
                },
                "random_wallpager": {
                    "name": "壁纸缓存",
                    "func": WallpaperHelper().get_wallpapers,
                    "running": False,
                },
                "sitedata_refresh": {
                    "name": "站点数据刷新",
                    "func": SiteChain().refresh_userdatas,
                    "running": False,
                },
                "recommend_refresh": {
                    "name": "推荐缓存",
                    "func": RecommendChain().refresh_recommend,
                    "running": False,
                },
                "plugin_market_refresh": {
                    "name": "插件市场缓存",
                    "func": PluginManager().async_get_online_plugins,
                    "running": False,
                    "kwargs": {"force": True},
                },
                "resource_update": {
                    "name": "站点资源包更新",
                    "func": ResourceHelper.check_and_update,
                    "running": False,
                },
                "subscribe_calendar_cache": {
                    "name": "订阅日历缓存",
                    "func": SubscribeChain().cache_calendar,
                    "running": False,
                },
                "full_gc": {
                    "name": "主动内存回收",
                    "func": self.full_gc,
                    "running": False,
                },
                "usage_report": {
                    "name": "安装版本统计上报",
                    "func": MoviePilotServerHelper.report_usage,
                    "running": False,
                },
            }

            # 创建定时服务
            self._scheduler = BackgroundScheduler(
                timezone=settings.TZ,
                executors={"default": ThreadPoolExecutor(settings.CONF.scheduler)},
            )

            # CookieCloud定时同步（仅在来源与凭据完整时注册，手动同步入口保持不变）
            if (
                    self._is_cookiecloud_configured()
                    and settings.COOKIECLOUD_INTERVAL
                    and str(settings.COOKIECLOUD_INTERVAL).isdigit()
            ):
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="cookiecloud",
                    name="同步CookieCloud站点",
                    minutes=int(settings.COOKIECLOUD_INTERVAL),
                    next_run_time=datetime.now(pytz.timezone(settings.TZ)) + timedelta(minutes=5),
                    kwargs={"job_id": "cookiecloud"},
                )

            # 按媒体服务器分别注册自动同步任务
            mediaserver_schedules = self._build_mediaserver_sync_schedules(
                mediaservers=ServiceConfigHelper.get_mediaserver_configs(),
                default_interval=settings.MEDIASERVER_SYNC_INTERVAL,
            )
            for mediaserver_schedule in mediaserver_schedules:
                job_id = mediaserver_schedule["id"]
                self._jobs[job_id] = {
                    "name": mediaserver_schedule["name"],
                    "func": mediaserver_chain.sync,
                    "running": False,
                    "kwargs": {"server": mediaserver_schedule["server"]},
                }
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id=job_id,
                    name=mediaserver_schedule["name"],
                    hours=mediaserver_schedule["interval"],
                    next_run_time=datetime.now(pytz.timezone(settings.TZ)) + timedelta(minutes=10),
                    kwargs={"job_id": job_id},
                )

            # 新增订阅时搜索（5分钟检查一次）
            self._scheduler.add_job(
                self.start,
                "interval",
                id="new_subscribe_search",
                name="新增订阅搜索",
                minutes=5,
                kwargs={"job_id": "new_subscribe_search"},
            )

            # 检查更新订阅TMDB数据（每隔6小时）
            self._scheduler.add_job(
                self.start,
                "interval",
                id="subscribe_tmdb",
                name="订阅元数据更新",
                hours=6,
                kwargs={"job_id": "subscribe_tmdb"},
            )

            # 远程词表同步(每6小时检查一次,到期才真正拉取)
            self._scheduler.add_job(
                self.start,
                "interval",
                id="words_sync",
                name="词表远程同步",
                hours=6,
                kwargs={"job_id": "words_sync"},
            )

            # 订阅状态每隔指定小时搜索一次，非法间隔自动回退默认 24 小时
            if settings.SUBSCRIBE_SEARCH:
                search_interval = self._resolve_subscribe_search_interval(
                    settings.SUBSCRIBE_SEARCH_INTERVAL
                )
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="subscribe_search",
                    name="订阅搜索补全",
                    hours=search_interval,
                    kwargs={"job_id": "subscribe_search"},
                )

            if settings.SUBSCRIBE_MODE == "spider":
                # 站点首页种子定时刷新模式
                triggers = TimerUtils.random_scheduler(num_executions=32)
                for trigger in triggers:
                    self._scheduler.add_job(
                        self.start,
                        "cron",
                        id=f"subscribe_refresh|{trigger.hour}:{trigger.minute}",
                        name="订阅刷新",
                        hour=trigger.hour,
                        minute=trigger.minute,
                        kwargs={"job_id": "subscribe_refresh"},
                    )
            else:
                # RSS订阅模式
                if (
                        not settings.SUBSCRIBE_RSS_INTERVAL
                        or not str(settings.SUBSCRIBE_RSS_INTERVAL).isdigit()
                ):
                    settings.SUBSCRIBE_RSS_INTERVAL = 30
                elif int(settings.SUBSCRIBE_RSS_INTERVAL) < 5:
                    settings.SUBSCRIBE_RSS_INTERVAL = 5
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="subscribe_refresh",
                    name="RSS订阅刷新",
                    minutes=int(settings.SUBSCRIBE_RSS_INTERVAL),
                    kwargs={"job_id": "subscribe_refresh"},
                )

            # 关注订阅分享（每1小时）
            self._scheduler.add_job(
                self.start,
                "interval",
                id="subscribe_follow",
                name="关注的订阅分享",
                hours=1,
                kwargs={"job_id": "subscribe_follow"},
            )

            # 下载器文件转移（每5分钟）
            self._scheduler.add_job(
                self.start,
                "interval",
                id="transfer",
                name="下载文件整理",
                minutes=5,
                kwargs={"job_id": "transfer"},
            )

            # 后台刷新TMDB壁纸
            self._scheduler.add_job(
                self.start,
                "interval",
                id="random_wallpager",
                name="壁纸缓存",
                minutes=30,
                next_run_time=datetime.now(pytz.timezone(settings.TZ)) + timedelta(seconds=1),
                kwargs={"job_id": "random_wallpager"},
            )

            # 公共定时服务
            self._scheduler.add_job(
                self.start,
                "interval",
                id="scheduler_job",
                name="公共定时服务",
                minutes=10,
                kwargs={"job_id": "scheduler_job"},
            )

            # 数据表清理服务，每天凌晨执行一次
            if settings.DATA_CLEANUP_ENABLE:
                self._scheduler.add_job(
                    self.start,
                    "cron",
                    id="data_cleanup",
                    name="数据表清理",
                    hour=3,
                    minute=30,
                    kwargs={"job_id": "data_cleanup"},
                )

            # 定时检查用户认证，每隔10分钟
            self._scheduler.add_job(
                self.start,
                "interval",
                id="user_auth",
                name="用户认证检查",
                minutes=10,
                kwargs={"job_id": "user_auth"},
            )

            # 站点数据刷新
            if settings.SITEDATA_REFRESH_INTERVAL:
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="sitedata_refresh",
                    name="站点数据刷新",
                    minutes=settings.SITEDATA_REFRESH_INTERVAL * 60,
                    kwargs={"job_id": "sitedata_refresh"},
                )

            # 推荐缓存
            self._scheduler.add_job(
                self.start,
                "interval",
                id="recommend_refresh",
                name="推荐缓存",
                hours=24,
                next_run_time=datetime.now(pytz.timezone(settings.TZ)) + timedelta(seconds=5),
                kwargs={"job_id": "recommend_refresh"},
            )

            # 插件市场缓存
            self._scheduler.add_job(
                self.start,
                "interval",
                id="plugin_market_refresh",
                name="插件市场缓存",
                minutes=30,
                kwargs={"job_id": "plugin_market_refresh"},
            )

            # 站点资源包自动检查与热更新（每6小时）
            if settings.AUTO_UPDATE_RESOURCE:
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="resource_update",
                    name="站点资源包更新",
                    hours=6,
                    kwargs={"job_id": "resource_update"},
                )

            # 订阅日历缓存
            self._scheduler.add_job(
                self.start,
                "interval",
                id="subscribe_calendar_cache",
                name="订阅日历缓存",
                hours=6,
                next_run_time=datetime.now(pytz.timezone(settings.TZ)) + timedelta(minutes=2),
                kwargs={"job_id": "subscribe_calendar_cache"},
            )

            # 主动内存回收
            if settings.MEMORY_GC_INTERVAL:
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="full_gc",
                    name="主动内存回收",
                    minutes=settings.MEMORY_GC_INTERVAL,
                    kwargs={"job_id": "full_gc"},
                )

            # 安装版本统计上报
            if settings.USAGE_STATISTIC_SHARE:
                self._scheduler.add_job(
                    self.start,
                    "interval",
                    id="usage_report",
                    name="安装版本统计上报",
                    hours=12,
                    kwargs={"job_id": "usage_report"},
                )

            # 初始化工作流服务
            self.init_workflow_jobs()

            # 初始化插件服务
            self.init_plugin_jobs()

            # 恢复热重载前仍在运行中的任务状态
            for job_id, running_snapshot in running_jobs.items():
                if job_id in self._jobs:
                    self._preserve_running_job_state(self._jobs[job_id], running_snapshot)
                else:
                    self._jobs[job_id] = running_snapshot

            # 启动定时服务
            self._scheduler.start()

    def __prepare_job(self, job_id: str) -> Optional[dict]:
        """
        准备定时任务
        """
        started_at = self._format_time()
        with self._lock:
            job = self._jobs.get(job_id)
            if not job:
                return None
            if job.get("running"):
                logger.warning(f"定时任务 {job_id} - {job.get('name')} 正在运行 ...")
                return None
            self._jobs[job_id]["running"] = True
            self._jobs[job_id]["last_started_at"] = started_at
            self._jobs[job_id]["last_finished_at"] = None
            self._jobs[job_id]["last_error"] = None
        progress = ProgressHelper(self._get_progress_key(job_id))
        progress.start()
        progress.update(
            value=0,
            text=f"{job.get('name') or job_id} 开始执行 ...",
            data={
                "id": job_id,
                "name": job.get("name"),
                "provider": job.get("provider_name", "[系统]"),
                "status": "running",
                "success": None,
                "started_at": started_at,
                "finished_at": None,
                "error": None,
            },
        )
        return job

    def __finish_job(
            self,
            job_id: str,
            success: bool = True,
            error: Optional[str] = None,
    ) -> None:
        """
        完成定时任务
        """
        finished_at = self._format_time()
        job = None
        with self._lock:
            job = self._jobs.get(job_id)
            if job:
                job["running"] = False
                job["last_finished_at"] = finished_at
                job["last_error"] = error
        try:
            SchedulerHistory.record(
                job_id=job_id,
                name=job.get("name") if job else job_id,
                provider=job.get("provider_name", "[系统]") if job else None,
                success=success,
                started_at=job.get("last_started_at") if job else None,
                finished_at=finished_at,
                error=error,
            )
        except Exception as err:
            logger.error(f"保存定时任务 {job_id} 执行历史失败：{str(err)}")
        job_name = job.get("name") if job else job_id
        progress = ProgressHelper(self._get_progress_key(job_id))
        current_progress = progress.get() or {}
        progress_value = 100 if success else current_progress.get("value", 0)
        progress.end(
            text=f"{job_name} {'执行完成' if success else '执行失败'}",
            data={
                "id": job_id,
                "name": job_name,
                "provider": job.get("provider_name", "[系统]") if job else None,
                "status": "success" if success else "failed",
                "success": success,
                "finished_at": finished_at,
                "error": error,
            },
            value=progress_value,
        )

    def get_progress(self, job_id: str) -> Optional[schemas.ScheduleProgress]:
        """
        查询指定定时服务的执行进度。
        """
        if not job_id:
            return None
        with self._lock:
            job = self._jobs.get(job_id)
            job_name = job.get("name") if job else job_id
            provider_name = job.get("provider_name", "[系统]") if job else None
            running = bool(job.get("running")) if job else False
            last_started_at = job.get("last_started_at") if job else None
            last_finished_at = job.get("last_finished_at") if job else None
            last_error = job.get("last_error") if job else None
        detail = ProgressHelper(self._get_progress_key(job_id)).get() or {}
        if not job and not detail:
            return None
        data = detail.get("data") or {}
        value = detail.get("value", 0)
        try:
            value = float(value)
        except (TypeError, ValueError):
            value = 0.0
        return schemas.ScheduleProgress(
            id=job_id,
            name=data.get("name") or job_name,
            provider=data.get("provider") or provider_name,
            enable=bool(detail.get("enable", running)),
            value=max(min(value, 100), 0),
            text=detail.get("text"),
            status=data.get("status") or ("running" if running else "waiting"),
            success=data.get("success"),
            started_at=data.get("started_at") or last_started_at,
            finished_at=data.get("finished_at") or last_finished_at,
            error=data.get("error") or last_error,
            data=data,
        )

    @staticmethod
    def __handle_job_error(job_id: str, job: dict, error: Exception) -> None:
        """
        记录定时任务执行异常并发送系统错误事件。
        """
        logger.error(
            f"定时任务 {job.get('name')} 执行失败：{str(error)} - {traceback.format_exc()}"
        )
        MessageHelper().put(
            title=f"{job.get('name')} 执行失败", message=str(error), role="system"
        )
        eventmanager.send_event(
            EventType.SystemError,
            {
                "type": "scheduler",
                "scheduler_id": job_id,
                "scheduler_name": job.get("name"),
                "error": str(error),
                "traceback": traceback.format_exc(),
            },
        )

    def __build_progress_callback(self, job_id: str, job: dict) -> Callable[..., None]:
        """
        构建传递给定时任务内部的进度更新回调。
        """

        def update_progress(
                value: Optional[float] = None,
                text: Optional[str] = None,
                data: Optional[dict] = None,
        ) -> None:
            """
            更新当前定时任务进度。
            """
            progress_data = {
                "id": job_id,
                "name": job.get("name"),
                "provider": job.get("provider_name", "[系统]"),
                "status": "running",
                "success": None,
            }
            if data:
                progress_data.update(data)
            ProgressHelper(self._get_progress_key(job_id)).update(
                value=value,
                text=text,
                data=progress_data,
            )

        return update_progress

    @staticmethod
    def __supports_progress_callback(func: Callable[..., Any]) -> bool:
        """
        判断定时任务函数是否显式支持进度回调参数。
        """
        try:
            parameters = inspect.signature(func).parameters
        except (TypeError, ValueError):
            return False
        return "progress_callback" in parameters

    @staticmethod
    def __get_result_error(result: Any) -> Optional[str]:
        """
        从定时任务标准失败返回值中提取错误信息。
        """
        if (
                isinstance(result, tuple)
                and result
                and isinstance(result[0], bool)
                and result[0] is False
        ):
            return str(result[1]) if len(result) > 1 and result[1] else "定时任务返回失败"
        return None

    @staticmethod
    def _resolve_job_log_scope(job_id: str, job: dict) -> tuple[LogScope, Optional[str]]:
        """根据定时任务 ID 与注册元数据解析目标日志板块与插件 ID。"""
        plugin_id = job.get("pid")
        if plugin_id:
            return LogScope.PLUGIN, str(plugin_id)
        if job_id.startswith("workflow-"):
            return LogScope.WORKFLOW, None
        if job_id.startswith("subscribe") or job_id == "new_subscribe_search":
            return LogScope.SUBSCRIBE, None
        if job_id == "transfer":
            return LogScope.TRANSFER, None
        if job_id.startswith("mediaserver_sync"):
            return LogScope.MEDIASERVER, None
        if job_id in {"cookiecloud", "sitedata_refresh", "resource_update"}:
            return LogScope.SEARCH, None
        if job_id in {"words_sync", "recommend_refresh", "random_wallpager"}:
            return LogScope.METADATA, None
        if job_id == "plugin_market_refresh":
            return LogScope.PLUGIN, None
        if job_id in {"clear_cache", "data_cleanup", "user_auth", "full_gc", "usage_report"}:
            return LogScope.SYSTEM, None
        return LogScope.WORKFLOW, None

    async def __run_coro_job(
        self,
        coro,
        job_id: str,
        job: dict,
        *,
        job_scope: LogScope,
        job_trace_id: str,
        job_plugin_id: Optional[str] = None,
    ) -> None:
        """
        在当前事件循环内绑定日志上下文执行协程定时任务，并在真实完成后收敛状态。
        """
        success = True
        error = None
        with log_context(
            scope=job_scope,
            job_id=job_id,
            trace_id=job_trace_id,
            plugin_id=job_plugin_id,
        ):
            try:
                result = await coro
                error = self.__get_result_error(result)
                success = error is None
            except Exception as err:
                success = False
                error = str(err)
                self.__handle_job_error(job_id=job_id, job=job, error=err)
            finally:
                self.__finish_job(job_id=job_id, success=success, error=error)

    def start(self, job_id: str, *args, **kwargs) -> None:
        """
        启动定时服务，并按 job_id 绑定对应的日志范围板块与链路追踪 ID。
        """
        # 获取定时任务
        job = self.__prepare_job(job_id)
        if not job:
            return
        job_scope, job_plugin_id = self._resolve_job_log_scope(job_id, job)
        job_trace_id = get_log_context().trace_id or new_trace_id()

        def __start_coro(coro) -> tuple[bool, Any]:
            """
            启动协程，返回 (是否由异步回调自行收敛任务状态, 同步回退分支的返回值)。
            """
            coro_runner = self.__run_coro_job(
                coro=coro,
                job_id=job_id,
                job=job,
                job_scope=job_scope,
                job_trace_id=job_trace_id,
                job_plugin_id=job_plugin_id,
            )
            try:
                running_loop = asyncio.get_running_loop()
            except RuntimeError:
                running_loop = None
            target_loop = global_vars.loop
            if running_loop:
                task = asyncio.create_task(coro_runner)
                self._track_background_task(task)
                return True, None
            if target_loop and target_loop.is_running():
                future = asyncio.run_coroutine_threadsafe(
                    coro_runner,
                    target_loop,
                )
                self._track_background_task(future)
                return True, None
            coro_runner.close()
            result = asyncio.run(coro)
            return False, result

        success = True
        error = None
        deferred_finish = False
        # 开始运行
        with log_context(
            scope=job_scope,
            job_id=job_id,
            trace_id=job_trace_id,
            plugin_id=job_plugin_id,
        ):
            try:
                # 合并默认 kwargs 与本次显式传入的覆盖参数，避免额外入参覆盖丢失默认参数（如 workflow_id）
                default_kwargs = dict(job.get("kwargs") or {})
                kwargs = {**default_kwargs, **kwargs} if kwargs else default_kwargs
                func = job.get("func")
                if not func:
                    return
                # 是否多进程运行
                run_in_process = job.get("run_in_process", False)
                if (
                    not run_in_process
                    and self.__supports_progress_callback(func)
                    and "progress_callback" not in kwargs
                ):
                    kwargs["progress_callback"] = self.__build_progress_callback(
                        job_id=job_id, job=job
                    )
                if inspect.iscoroutinefunction(func):
                    # 协程函数
                    deferred_finish, coro_result = __start_coro(func(*args, **kwargs))
                    if not deferred_finish:
                        error = self.__get_result_error(coro_result)
                        success = error is None
                elif run_in_process:
                    # 多进程运行并校验子进程退出码，非零退出码标记失败并记录错误
                    p = multiprocessing.Process(target=func, args=args, kwargs=kwargs)
                    p.start()
                    p.join()
                    if p.exitcode != 0:
                        success = False
                        error = f"子进程异常退出，退出码：{p.exitcode}"
                        self.__handle_job_error(
                            job_id=job_id,
                            job=job,
                            error=RuntimeError(error),
                        )
                else:
                    # 普通函数
                    result = func(*args, **kwargs)
                    error = self.__get_result_error(result)
                    success = error is None
            except Exception as e:
                success = False
                error = str(e)
                self.__handle_job_error(job_id=job_id, job=job, error=e)
            finally:
                if not deferred_finish:
                    # 运行结束
                    self.__finish_job(job_id=job_id, success=success, error=error)


    def init_plugin_jobs(self):
        """
        初始化插件定时服务
        """
        for pid in PluginManager().get_running_plugin_ids():
            self.update_plugin_job(pid)

    @eventmanager.register(EventType.PluginReload)
    def on_plugin_reload(self, event: Event) -> None:
        """插件重载后按当前实例重新注册全部定时服务"""
        plugin_id = event.event_data.get("plugin_id")
        if not plugin_id:
            return
        self.update_plugin_job(plugin_id)

    def init_workflow_jobs(self):
        """
        初始化工作流定时服务
        """
        for workflow in WorkflowChain().get_timer_workflows() or []:
            self.update_workflow_job(workflow)

    def remove_workflow_job(self, workflow: Workflow):
        """
        移除工作流服务
        """
        if not self._scheduler:
            return
        with self._lock:
            job_id = f"workflow-{workflow.id}"
            service = self._jobs.pop(job_id, {})
            if not service:
                return
            try:
                # 在调度器中查找并移除对应的 job
                job_removed = False
                for job in list(self._scheduler.get_jobs()):
                    if job_id == job.id:
                        try:
                            self._scheduler.remove_job(job.id)
                            job_removed = True
                        except JobLookupError:
                            pass
                        break
                if job_removed:
                    logger.info(f"移除工作流服务：{service.get('name')}")
            except Exception as e:
                logger.error(f"移除工作流服务失败：{str(e)} - {job_id}: {service}")
                SchedulerChain().messagehelper.put(
                    title=f"工作流 {workflow.name} 服务移除失败",
                    message=str(e),
                    role="system",
                )

    def remove_plugin_job(self, pid: str, job_id: Optional[str] = None):
        """
        移除定时服务，可以是单个服务（包括默认服务）或整个插件的所有服务
        :param pid: 插件 ID
        :param job_id: 可选，指定要移除的单个服务的 job_id。如果不提供，则移除该插件的所有服务，当移除单个服务时，默认服务也包含在内
        """
        if not self._scheduler:
            return
        with self._lock:
            if job_id:
                # 移除单个服务
                service = self._jobs.pop(job_id, None)
                if not service:
                    return
                jobs_to_remove = [(job_id, service)]
            else:
                # 移除插件的所有服务
                jobs_to_remove = [
                    (job_id, service)
                    for job_id, service in self._jobs.items()
                    if service.get("pid") == pid
                ]
                for job_id, _ in jobs_to_remove:
                    self._jobs.pop(job_id, None)
            if not jobs_to_remove:
                return
            plugin_name = PluginManager().get_plugin_attr(pid, "plugin_name")
            # 遍历移除任务
            for job_id, service in jobs_to_remove:
                try:
                    # 在调度器中查找并移除对应的 job
                    job_removed = False
                    for job in list(self._scheduler.get_jobs()):
                        job_id_from_service = job.id.split("|")[0]
                        if job_id == job_id_from_service:
                            try:
                                self._scheduler.remove_job(job.id)
                                job_removed = True
                            except JobLookupError:
                                pass
                    if job_removed:
                        logger.info(
                            f"移除插件服务({plugin_name})：{service.get('name')}"
                        )  # noqa
                except Exception as e:
                    logger.error(f"移除插件服务失败：{str(e)} - {job_id}: {service}")
                    SchedulerChain().messagehelper.put(
                        title=f"插件 {plugin_name} 服务移除失败",
                        message=str(e),
                        role="system",
                    )

    def update_workflow_job(self, workflow: Workflow):
        """
        更新工作流定时服务
        """
        if not self._scheduler:
            return
        with self._lock:
            job_id = f"workflow-{workflow.id}"
            prev_job = dict(self._jobs.get(job_id) or {})
            # 移除该工作流的全部服务
            self.remove_workflow_job(workflow)
            # 添加工作流服务
            try:
                job_entry = {
                    "func": WorkflowChain().process,
                    "name": workflow.name,
                    "provider_name": "工作流",
                    "kwargs": {"workflow_id": workflow.id},
                    "running": False,
                }
                self._preserve_running_job_state(job_entry, prev_job)
                self._jobs[job_id] = job_entry
                self._scheduler.add_job(
                    self.start,
                    trigger=CronTrigger.from_crontab(workflow.timer),
                    id=job_id,
                    name=workflow.name,
                    kwargs={"job_id": job_id, "workflow_id": workflow.id},
                    replace_existing=True,
                )
                logger.info(f"注册工作流服务：{workflow.name} - {workflow.timer}")
            except Exception as e:
                logger.error(f"注册工作流服务失败：{workflow.name} - {str(e)}")
                SchedulerChain().messagehelper.put(
                    title=f"工作流 {workflow.name} 服务注册失败",
                    message=str(e),
                    role="system",
                )

    def update_plugin_job(self, pid: str):
        """
        更新插件定时服务
        """
        if not self._scheduler or not pid:
            return
        with self._lock:
            prev_running = {
                job_id: dict(service)
                for job_id, service in self._jobs.items()
                if service.get("pid") == pid and service.get("running")
            }
            # 移除该插件的全部服务
            self.remove_plugin_job(pid)
            # 获取插件服务列表
            plugin_manager = PluginManager()
            try:
                plugin_services = plugin_manager.get_plugin_services(pid=pid)
            except Exception as e:
                logger.error(
                    f"运行插件 {pid} 服务失败：{str(e)} - {traceback.format_exc()}"
                )
                return
            # 获取插件名称
            plugin_name = plugin_manager.get_plugin_attr(pid, "plugin_name")
            # 开始注册插件服务
            for service in plugin_services:
                try:
                    sid = f"{pid}_{service['id']}"
                    job_id = sid.split("|")[0]
                    self.remove_plugin_job(pid, job_id)
                    job_entry = {
                        "func": service["func"],
                        "name": service["name"],
                        "pid": pid,
                        "provider_name": plugin_name,
                        "kwargs": service.get("func_kwargs") or {},
                        "running": False,
                    }
                    self._preserve_running_job_state(job_entry, prev_running.get(job_id))
                    self._jobs[job_id] = job_entry
                    self._scheduler.add_job(
                        self.start,
                        service["trigger"],
                        id=sid,
                        name=service["name"],
                        **(service.get("kwargs") or {}),
                        kwargs={"job_id": job_id},
                        replace_existing=True,
                    )
                    logger.info(
                        f"注册插件{plugin_name}服务：{service['name']} - {service['trigger']}"
                    )
                except Exception as e:
                    logger.error(f"注册插件{plugin_name}服务失败：{str(e)} - {service}")
                    SchedulerChain().messagehelper.put(
                        title=f"插件 {plugin_name} 服务注册失败",
                        message=str(e),
                        role="system",
                    )

    def list(self) -> List[schemas.ScheduleInfo]:
        """
        当前所有任务
        """
        if not self._scheduler:
            return []
        with self._lock:
            # 返回计时任务
            schedulers = []
            # 去重
            added = []
            # 避免_scheduler.shutdown()处于阻塞状态导致的死锁
            if not self._scheduler or not self._scheduler.running:
                return []
            jobs = self._scheduler.get_jobs()
            # 按照下次运行时间排序（兼容暂停任务 next_run_time=None，将其排在末尾）
            jobs.sort(key=lambda x: (x.next_run_time is None, x.next_run_time))
            # 将正在运行的任务提取出来 (保障一次性任务正常显示)
            for job_id, service in self._jobs.items():
                name = service.get("name")
                provider_name = service.get("provider_name")
                if service.get("running") and name and provider_name:
                    if job_id not in added:
                        added.append(job_id)
                    progress = self.get_progress(job_id)
                    schedulers.append(
                        schemas.ScheduleInfo(
                            id=job_id,
                            name=name,
                            provider=provider_name,
                            status="正在运行",
                            progress=progress.value if progress else 0,
                            progress_text=progress.text if progress else None,
                            progress_enable=progress.enable if progress else False,
                            progress_detail=progress,
                        )
                    )
            # 获取其他待执行任务
            for job in jobs:
                job_id = job.id.split("|")[0]
                if job_id not in added:
                    added.append(job_id)
                else:
                    continue
                service = self._jobs.get(job_id)
                if not service:
                    continue
                # 任务状态
                status = "正在运行" if service.get("running") else "等待"
                # 下次运行时间（暂停任务 next_run_time 可能为 None）
                next_run = (
                    TimerUtils.time_difference(job.next_run_time)
                    if job.next_run_time is not None
                    else ""
                )
                progress = self.get_progress(job_id)
                schedulers.append(
                    schemas.ScheduleInfo(
                        id=job_id,
                        name=job.name,
                        provider=service.get("provider_name", "[系统]"),
                        status=status,
                        next_run=next_run,
                        progress=progress.value if progress else 0,
                        progress_text=progress.text if progress else None,
                        progress_enable=progress.enable if progress else False,
                        progress_detail=progress,
                    )
                )
            return schedulers

    def stop(self):
        """
        关闭定时服务。

        仅在持有 self._lock 期间原子摘取调度器引用并置位退出事件，
        在释放 self._lock 后再移除任务与执行 shutdown(wait=True)，
        彻底消除与工作线程 __finish_job() / __prepare_job() 之间的 AB-BA 死锁。
        """
        scheduler = None
        with self._lock:
            if self._scheduler:
                logger.info("正在停止定时任务...")
                self._event.set()
                scheduler = self._scheduler
                self._scheduler = None
        if scheduler is not None:
            try:
                scheduler.remove_all_jobs()
                if scheduler.running:
                    scheduler.shutdown(wait=True)
                logger.info("定时任务停止完成")
            except Exception as e:
                logger.error(f"停止定时任务失败：：{str(e)} - {traceback.format_exc()}")

    @staticmethod
    def clear_cache():
        """
        清理缓存
        """
        SchedulerChain().clear_cache()

    @staticmethod
    def full_gc():
        """
        主动内存回收
        """
        memory_before = get_memory_usage()
        collected = gc.collect()
        memory_after = get_memory_usage()
        memory_freed = memory_before - memory_after
        logger.info(
            f"主动内存回收完成，回收对象数: {collected}，释放内存: {memory_freed:.2f} MB"
        )


    def user_auth(self):
        """
        用户认证检查
        """
        if SitesHelper().auth_level >= 2:
            return
        # 最大重试次数
        __max_try__ = 30
        if self._auth_count > __max_try__:
            if not self._auth_message:
                SchedulerChain().messagehelper.put(
                    title=f"用户认证失败",
                    message="用户认证失败次数过多，将不再尝试认证！",
                    role="system",
                )
                self._auth_message = True
            return
        logger.info("用户未认证，正在尝试认证...")
        auth_conf = SystemConfigOper().get(SystemConfigKey.UserSiteAuthParams)
        if auth_conf:
            status, msg = SitesHelper().check_user(**auth_conf)
        else:
            status, msg = SitesHelper().check_user()
        if status:
            self._auth_count = 0
            logger.info(f"{msg} 用户认证成功")
            SchedulerChain().post_message(
                Notification(
                    mtype=NotificationType.Manual,
                    title="MoviePilot用户认证成功",
                    text=f"使用站点：{msg}，如有插件使用异常，请重启MoviePilot。",
                    link=settings.MP_DOMAIN("#/site"),
                )
            )
            # 认证通过后重新初始化插件
            PluginManager().init_config()
            self.init_plugin_jobs()

        else:
            self._auth_count += 1
            logger.error(f"用户认证失败，{msg}，共失败 {self._auth_count} 次")
            if self._auth_count >= __max_try__:
                logger.error("用户认证失败次数过多，将不再尝试认证！")

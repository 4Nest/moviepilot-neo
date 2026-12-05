from typing import List, Optional

from app.db import DbOper
from app.db.models.schedulerhistory import SchedulerHistory


class SchedulerHistoryOper(DbOper):
    """
    后台任务执行历史数据管理
    """

    def record(
        self,
        *,
        job_id: str,
        name: Optional[str],
        provider: Optional[str],
        success: bool,
        started_at: Optional[str],
        finished_at: str,
        error: Optional[str],
        keep_per_job: int = 20,
    ) -> SchedulerHistory:
        """
        记录一次定时任务执行结果，并按任务保留最近执行历史。

        :param job_id: 定时任务标识
        :param name: 定时任务名称
        :param provider: 任务提供方名称
        :param success: 本次执行是否成功
        :param started_at: 开始执行时间字符串
        :param finished_at: 结束执行时间字符串
        :param error: 失败原因
        :param keep_per_job: 每个任务保留的历史条数上限
        :return: 写入后的执行历史记录
        """
        return SchedulerHistory.record(
            self._db,
            job_id=job_id,
            name=name,
            provider=provider,
            success=success,
            started_at=started_at,
            finished_at=finished_at,
            error=error,
            keep_per_job=keep_per_job,
        )

    def list_recent(
        self,
        limit: int = 100,
        failed_only: bool = False,
    ) -> List[SchedulerHistory]:
        """
        按完成时间倒序查询最近的定时任务执行历史。

        :param limit: 返回条数上限
        :param failed_only: 是否仅返回失败记录
        :return: 执行历史记录列表
        """
        return SchedulerHistory.list_recent(
            self._db,
            limit=limit,
            failed_only=failed_only,
        )

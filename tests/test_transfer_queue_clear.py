"""整理队列批量停止（TransferChain.clear_queue 与 DELETE /transfer/queue/all）回归测试。"""

import asyncio
from types import SimpleNamespace
from unittest.mock import patch

from app.api.endpoints import transfer as transfer_endpoint
from app.chain.transfer import JobManager, TransferChain
from app.core.config import global_vars
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo
from app.schemas import FileItem, TransferTask
from app.schemas.types import MediaType


def _make_task(path: str, title: str = "测试剧集", ep: int = 1) -> TransferTask:
    fileitem = FileItem(storage="local", type="file", path=path, name=path.rsplit("/", 1)[-1], size=1024)
    meta = MetaInfo(f"{title}.S01E{ep:02d}.1080p.mkv")
    media = MediaInfo(type=MediaType.TV, title=title, year="2026", tmdb_id=7633)
    return TransferTask(fileitem=fileitem, meta=meta, mediainfo=media)


def test_transfer_chain_clear_queue_cancels_waiting_and_signals_running():
    """clear_queue 应移除所有 waiting 任务并向 running 任务发送停止信号，不影响 completed 任务。"""
    chain = object.__new__(TransferChain)
    chain.jobview = JobManager()
    chain._cancelled_file_keys = set()
    chain._pending_dest_cleanups = {}
    chain._TransferChain__expire_stale_transfer_tasks = lambda: None

    t_done = _make_task("/downloads/show/ep01.mkv", ep=1)
    t_run = _make_task("/downloads/show/ep02.mkv", ep=2)
    t_wait1 = _make_task("/downloads/show/ep03.mkv", ep=3)
    t_wait2 = _make_task("/downloads/show/ep04.mkv", ep=4)

    for task in (t_done, t_run, t_wait1, t_wait2):
        chain.jobview.add_task(task)
    chain.jobview.finish_task(t_done)
    chain.jobview.running_task(t_run)

    try:
        result = chain.clear_queue()
        assert result == {"cancelled": 2, "stopping": 1}

        # waiting 任务已从队列移除，running 与 completed 保留当前视图供状态反馈
        remaining_paths = {
            t.fileitem.path
            for job in chain.jobview.list_jobs()
            for t in job.tasks
        }
        assert "/downloads/show/ep03.mkv" not in remaining_paths
        assert "/downloads/show/ep04.mkv" not in remaining_paths
        assert "/downloads/show/ep01.mkv" in remaining_paths
        assert "/downloads/show/ep02.mkv" in remaining_paths

        # waiting 与 running 均已标记取消并写入停止信号，completed 不受影响
        assert chain._is_file_cancelled(t_wait1.fileitem)
        assert chain._is_file_cancelled(t_wait2.fileitem)
        assert chain._is_file_cancelled(t_run.fileitem)
        assert not chain._is_file_cancelled(t_done.fileitem)
        assert global_vars.is_transfer_stopped("/downloads/show/ep02.mkv")
        assert global_vars.is_transfer_stopped("/downloads/show/ep03.mkv")
        assert not global_vars.is_transfer_stopped("/downloads/show/ep01.mkv")
    finally:
        for p in (
            "/downloads/show/ep01.mkv",
            "/downloads/show/ep02.mkv",
            "/downloads/show/ep03.mkv",
            "/downloads/show/ep04.mkv",
        ):
            while p in global_vars.EMERGENCY_STOP_TRANSFER:
                global_vars.EMERGENCY_STOP_TRANSFER.remove(p)


def test_clear_queue_endpoint_formats_all_summary_branches():
    """DELETE /transfer/queue/all 应正确汇总空队列、仅待整理、仅运行中及混合场景文案。"""
    cases = [
        ({"cancelled": 0, "stopping": 0}, "当前没有可停止的整理任务"),
        ({"cancelled": 3, "stopping": 0}, "已停止并清空 3 个待整理任务"),
        ({"cancelled": 0, "stopping": 2}, "已向 2 个运行中整理任务发送停止信号"),
        ({"cancelled": 4, "stopping": 1}, "已取消 4 个待整理任务，并向 1 个运行中任务发送停止信号"),
    ]
    admin = SimpleNamespace(is_superuser=True)
    for mock_result, expected_msg in cases:
        with patch.object(transfer_endpoint, "TransferChain") as mock_chain_cls:
            mock_chain_cls.return_value.clear_queue.return_value = mock_result
            resp = asyncio.run(transfer_endpoint.clear_queue(admin))
        assert resp.success is True
        assert resp.message == expected_msg
        assert resp.data == mock_result

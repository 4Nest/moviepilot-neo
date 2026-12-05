"""Wave 1 文件整理核心链路、文件管理器、整理历史与 Fanart 修复专项测试。"""

import queue
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

import pytest
from jinja2.exceptions import SecurityError

from app.api.endpoints.transfer import (
    _build_manual_transfer_options,
    _get_history_source_fileitem,
    query_queue,
    remove_queue,
    router as transfer_router,
)
from app.chain.transfer import JobManager, TransferChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo
from app.db.transferhistory_oper import TransferHistoryOper
from app.db.user_oper import get_current_admin
from app.modules.fanart import FanartModule
from app.modules.filemanager import FileManagerModule
from app.modules.filemanager.storages.local import LocalStorage
from app.modules.filemanager.transhandler import TransHandler
from app.schemas import (
    FileItem,
    ManualTransferItem,
    TransferInfo,
    TransferQueue,
    TransferTask,
)
from app.schemas.exception import StorageQueryError
from app.schemas.types import EventType, MediaType
from app.utils.system import SystemUtils


def _local_item(path: Path, item_type: str = "file") -> FileItem:
    """构造本地文件或目录 FileItem。"""
    return FileItem(
        storage="local",
        path=path.as_posix(),
        name=path.name,
        basename=path.stem,
        type=item_type,
        extension=path.suffix.lstrip(".") if item_type == "file" else None,
        size=path.stat().st_size if (item_type == "file" and path.exists()) else 0,
    )


def _bare_transfer_chain() -> TransferChain:
    """构造不启动后台线程的最小 TransferChain 实例。"""
    chain = object.__new__(TransferChain)
    chain.jobview = JobManager()
    chain._media_exts = list(settings.RMT_MEDIAEXT)
    chain._subtitle_exts = list(settings.RMT_SUBEXT)
    chain._audio_exts = list(settings.RMT_AUDIOEXT)
    chain._allowed_exts = chain._media_exts + chain._audio_exts + chain._subtitle_exts
    chain._success_target_files = {}
    chain._scrape_batches = {}
    chain._transient_retry_states = {}
    chain._cancelled_file_keys = set()
    chain._pending_dest_cleanups = {}
    chain._queue = queue.Queue()
    chain._queue_active = False
    chain._active_tasks = 0
    chain._processed_num = 0
    chain._fail_num = 0
    chain._total_num = 0
    chain._transfer_interval = 0.05
    chain.eventmanager = MagicMock()
    chain.post_message = MagicMock()
    chain.transfer_completed = MagicMock()
    return chain


# ---------------------------------------------------------------------------
# 1. P0: Jinja2 SSTI 沙箱隔离与 P1 #14 路径穿越防护
# ---------------------------------------------------------------------------


def test_rename_template_uses_immutable_sandbox_and_blocks_ssti(tmp_path):
    """重命名模板必须拒绝 dunder 访问、高危 globals 与 __meta__ 内部对象。"""
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        with pytest.raises(SecurityError):
            TransHandler.get_rename_path(
                template_string="{{ ''.__class__.__mro__[1].__subclasses__() }}",
                rename_dict={"title": "Demo"},
                path=tmp_path,
            )

        # lipsum 已从沙箱 globals 移除，__meta__ 被过滤不会暴露原始对象
        rendered = TransHandler.get_rename_path(
            template_string="{{ title }}{{ __meta__ }}{{ lipsum }}",
            rename_dict={"title": "SafeMovie", "__meta__": object()},
            path=tmp_path,
        )
        assert rendered == tmp_path / "SafeMovie"


def test_get_rename_path_blocks_absolute_override_and_traversal(tmp_path):
    """绝对路径前导斜杠必须剥离落在媒体库内，'..' 目录穿越与盘符必须抛出 ValueError。"""
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        abs_path = TransHandler.get_rename_path(
            template_string="/etc/passwd",
            rename_dict={},
            path=tmp_path,
        )
        assert abs_path.resolve(strict=False).is_relative_to(tmp_path.resolve(strict=False))
        assert abs_path == tmp_path / "etc" / "passwd"

        with pytest.raises(ValueError):
            TransHandler.get_rename_path(
                template_string="../../escape/movie.mkv",
                rename_dict={},
                path=tmp_path,
            )

        with pytest.raises(ValueError):
            TransHandler.get_rename_path(
                template_string="C:/Windows/movie.mkv",
                rename_dict={},
                path=tmp_path,
            )


# ---------------------------------------------------------------------------
# 2. P0 #1: 覆盖保护不写 dest_fileitem，status=0 与失败重整绝不误删正片
# ---------------------------------------------------------------------------


def test_overwrite_never_and_size_skip_never_populate_target_item_or_delete_protected(tmp_path):
    """never 失败与 size 跳过绝不将已有受保护正片写入 target_item 或 History.dest_fileitem。"""
    src_file = tmp_path / "downloads" / "Hero.2025.mkv"
    src_file.parent.mkdir(parents=True)
    src_file.write_bytes(b"small-new")

    lib_dir = tmp_path / "library"
    protected_file = lib_dir / "Hero (2025)" / "Hero (2025).mkv"
    protected_file.parent.mkdir(parents=True)
    protected_file.write_bytes(b"protected-high-quality-movie")

    storage = LocalStorage()
    media = MediaInfo(type=MediaType.MOVIE, title="Hero", year="2025", tmdb_id=501)

    with (
        patch.object(TransHandler, "get_rename_path", return_value=protected_file),
        patch(
            "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
            return_value=protected_file.parent,
        ),
        patch(
            "app.modules.filemanager.transhandler.eventmanager.send_event",
            return_value=None,
        ),
    ):
        never_res = TransHandler().transfer_media(
            fileitem=_local_item(src_file),
            in_meta=MetaInfo("Hero.2025.mkv"),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
            overwrite_mode="never",
        )
        size_res = TransHandler().transfer_media(
            fileitem=_local_item(src_file),
            in_meta=MetaInfo("Hero.2025.mkv"),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
            overwrite_mode="size",
        )

    assert never_res.success is False
    assert never_res.target_item is None

    assert size_res.success is True
    assert size_res.target_item is None
    assert size_res.file_list_new == []
    assert size_res.need_scrape is False
    assert protected_file.read_bytes() == b"protected-high-quality-movie"

    # 验证 TransferChain.__default_callback 对 size 跳过不触发 TransferComplete 与 MetadataScrape
    chain = _bare_transfer_chain()
    task = TransferTask(
        fileitem=_local_item(src_file),
        meta=MetaInfo("Hero.2025.mkv"),
        mediainfo=media,
        manual=False,
        background=False,
    )
    chain.jobview.add_task(task)
    saved_success_kwargs = {}
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(
            add_success=lambda **kw: saved_success_kwargs.update(kw) or SimpleNamespace(id=1)
        ),
    ):
        chain._TransferChain__default_callback(task, size_res)

    assert saved_success_kwargs["transferinfo"].target_item is None
    chain.eventmanager.send_event.assert_not_called()


def test_failed_status_zero_history_never_deletes_dest_across_manual_and_redo(tmp_path):
    """status=0 历史（即便含遗留 dest_fileitem）在手动重整、清理历史与 /redo 时绝不删目标文件。"""
    src_file = tmp_path / "downloads" / "Demo.2025.mkv"
    src_file.parent.mkdir(parents=True)
    src_file.write_bytes(b"source-file")
    protected = tmp_path / "library" / "Demo (2025).mkv"
    protected.parent.mkdir(parents=True)
    protected.write_bytes(b"protected-main-movie")

    legacy_failed_history = SimpleNamespace(
        id=99,
        status=0,
        mode="copy",
        src=src_file.as_posix(),
        src_storage="local",
        src_fileitem=_local_item(src_file).model_dump(),
        dest_fileitem=_local_item(protected).model_dump(),
        downloader=None,
        download_hash=None,
        type="电影",
        tmdbid=None,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source=None,
        media_id=None,
        seasons=None,
        episodes=None,
        episode_group=None,
    )

    # 1. API 手动整理选项：status=0 绝不生成 cleanup_dest_fileitem
    opts = _build_manual_transfer_options(ManualTransferItem(logid=99), legacy_failed_history)
    assert opts["cleanup_dest_fileitem"] is None

    # 2. _delete_manual_transfer_history：只删历史记录，不删受保护目标
    deleted_ids = []
    ok, _ = TransferChain._delete_manual_transfer_history(
        legacy_failed_history,
        SimpleNamespace(delete=lambda hid: deleted_ids.append(hid)),
    )
    assert ok is True
    assert deleted_ids == [99]
    assert protected.exists()

    # 3. /redo (__re_transfer)：status=0 不删除 dest_fileitem
    chain = _bare_transfer_chain()
    captured = {}
    chain.do_transfer = lambda **kw: captured.update(kw) or (True, "")
    fake_media = SimpleNamespace(title_year="Demo (2025)")
    with (
        patch(
            "app.chain.transfer.TransferHistoryOper",
            return_value=SimpleNamespace(get=lambda _id: legacy_failed_history),
        ),
        patch(
            "app.chain.transfer.MediaChain",
            return_value=SimpleNamespace(
                recognize_by_path=lambda *a, **k: SimpleNamespace(media_info=fake_media)
            ),
        ),
        patch(
            "app.chain.transfer.StorageChain",
            return_value=SimpleNamespace(exists=lambda _item: True),
        ),
    ):
        state, errmsg = chain.redo_transfer_history(99)
    assert state is True
    assert errmsg == ""
    assert captured["cleanup_dest_fileitem"] is None
    assert protected.exists()


def test_cleanup_dest_fileitem_deferred_until_new_transfer_succeeds(monkeypatch):
    """status=1 重整传 cleanup_dest_fileitem 时，新整理失败绝不删旧目标。"""
    chain = _bare_transfer_chain()
    src_item = _local_item(Path("/downloads/Show.S01E01.mkv"))
    old_dest = _local_item(Path("/library/Old/Show.S01E01.mkv"))
    deleted = []

    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [(src_item, False)],
    )
    monkeypatch.setattr(chain, "_TransferChain__handle_transfer", lambda task, callback=None: (False, "disk full"))
    monkeypatch.setattr(
        "app.chain.transfer.TransferHistoryOper",
        lambda: SimpleNamespace(get_by_src=lambda src, storage=None: None),
    )
    monkeypatch.setattr(
        "app.chain.transfer.DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda _h: None,
            get_file_by_fullpath=lambda _p: None,
            get_files_by_savepath=lambda _p: [],
            get_by_path=lambda _p: None,
        ),
    )
    monkeypatch.setattr(
        "app.chain.transfer.SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _k: None),
    )
    monkeypatch.setattr(
        "app.chain.transfer.StorageChain",
        lambda: SimpleNamespace(delete_media_file=lambda item: deleted.append(item.path) or True),
    )
    monkeypatch.setattr("app.chain.transfer.MetaInfoPath", lambda _p, custom_words=None: MetaInfo("Show.S01E01.mkv"))

    state, _ = chain.do_transfer(
        fileitem=src_item,
        background=False,
        cleanup_dest_fileitem=old_dest,
    )
    assert state is False
    assert deleted == []


# ---------------------------------------------------------------------------
# 3. P0 #2: 本地同路径自覆盖防自毁 + 失败回滚 + 远程同共享回滚
# ---------------------------------------------------------------------------


def test_local_same_path_overwrite_preserves_source_and_failed_overwrite_rolls_back(tmp_path):
    """本地同路径 copy 不得 unlink 自毁；异路径覆盖失败必须回滚恢复旧目标文件。"""
    storage = LocalStorage()
    handler = TransHandler()
    media = MediaInfo(type=MediaType.MOVIE, title="Alpha", year="2025", tmdb_id=601)

    # 1. 同路径自覆盖
    same_file = tmp_path / "Alpha (2025).mkv"
    same_file.write_bytes(b"precious-movie")
    with (
        patch.object(TransHandler, "get_rename_path", return_value=same_file),
        patch(
            "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
            return_value=tmp_path,
        ),
        patch(
            "app.modules.filemanager.transhandler.eventmanager.send_event",
            return_value=None,
        ),
    ):
        res = handler.transfer_media(
            fileitem=_local_item(same_file),
            in_meta=MetaInfo("Alpha.2025.mkv"),
            mediainfo=media,
            target_storage="local",
            target_path=tmp_path,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
            overwrite_mode="always",
        )
    assert res.success is True
    assert same_file.exists()
    assert same_file.read_bytes() == b"precious-movie"

    # 2. 异路径覆盖失败 -> 旧目标必须通过备份回滚恢复
    new_src = tmp_path / "downloads" / "Alpha.2025.4K.mkv"
    new_src.parent.mkdir()
    new_src.write_bytes(b"new-4k-data")
    dest_file = tmp_path / "lib" / "Alpha (2025).mkv"
    dest_file.parent.mkdir()
    dest_file.write_bytes(b"existing-1080p-data")

    failing_storage = LocalStorage()
    with (
        patch.object(failing_storage, "copy", return_value=False),
        patch.object(TransHandler, "get_rename_path", return_value=dest_file),
        patch(
            "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
            return_value=dest_file.parent,
        ),
        patch(
            "app.modules.filemanager.transhandler.eventmanager.send_event",
            return_value=None,
        ),
    ):
        fail_res = handler.transfer_media(
            fileitem=_local_item(new_src),
            in_meta=MetaInfo("Alpha.2025.4K.mkv"),
            mediainfo=media,
            target_storage="local",
            target_path=tmp_path / "lib",
            transfer_type="copy",
            source_oper=failing_storage,
            target_oper=failing_storage,
            overwrite_mode="always",
        )
    assert fail_res.success is False
    assert dest_file.exists()
    assert dest_file.read_bytes() == b"existing-1080p-data"
    assert not list(dest_file.parent.glob(".mp_bak_*"))


def test_remote_same_share_overwrite_failure_rolls_back_backup():
    """远程同共享改名覆盖失败时，应把 .mp_bak_* 改回原名恢复旧目标。"""
    handler = TransHandler()
    src_item = FileItem(storage="smb", path="/share/downloads/a.mkv", name="a.mkv", type="file", size=100)
    target_path = Path("/share/library/a.mkv")
    existing_item = FileItem(storage="smb", path="/share/library/a.mkv", name="a.mkv", type="file", size=90)

    state = {"backup_name": None, "restored_name": None}

    class FakeSmbOper:
        def is_support_transtype(self, _t):
            return True

        def supports_rename_move(self, _s, _d):
            return True

        def get_item(self, p: Path):
            if p == target_path and state["backup_name"] is None:
                return existing_item
            if state["backup_name"] and p == target_path.parent / state["backup_name"]:
                return FileItem(storage="smb", path=p.as_posix(), name=p.name, type="file", size=90)
            return None

        def get_folder(self, p: Path):
            return FileItem(storage="smb", path=p.as_posix(), name=p.name, type="dir")

        def rename(self, _item, new_name: str):
            if state["backup_name"] is None:
                state["backup_name"] = new_name
                return True
            state["restored_name"] = new_name
            state["backup_name"] = None
            return True

        def move(self, *_args, **_kwargs):
            return False

        def delete(self, *_args, **_kwargs):
            return True

    oper = FakeSmbOper()
    new_item, _ = handler._TransHandler__transfer_single_file_with_overwrite(
        fileitem=src_item,
        target_storage="smb",
        source_oper=oper,
        target_oper=oper,
        target_file=target_path,
        transfer_type="move",
        over_flag=True,
    )
    assert new_item is None
    assert state["restored_name"] == "a.mkv"


# ---------------------------------------------------------------------------
# 4. P0 #3: 网盘到本地 move 先 mkdir + 校验 move 返回码与大小后再删源
# ---------------------------------------------------------------------------


def test_remote_to_local_move_validates_move_and_size_before_deleting_source(tmp_path):
    """网盘到本地 move 必须先建父目录，且 move 失败或大小不匹配时绝不删远端源。"""
    target_file = tmp_path / "deep" / "sub" / "Movie (2025).mkv"
    remote_item = FileItem(
        storage="alist",
        path="/remote/Movie.2025.mkv",
        name="Movie.2025.mkv",
        type="file",
        size=12,
    )

    # 1. SystemUtils.move 返回失败 -> 绝不 delete 远端源
    source_oper_fail = MagicMock()
    downloaded_tmp = tmp_path / "dl.tmp"
    downloaded_tmp.write_bytes(b"123456789012")
    parent_existed_at_download = []

    def fake_download(fileitem, path):
        parent_existed_at_download.append(path.exists())
        return downloaded_tmp

    source_oper_fail.download.side_effect = fake_download
    with patch.object(SystemUtils, "move", return_value=(-1, "io error")):
        new_item, errmsg = TransHandler._TransHandler__transfer_command(
            fileitem=remote_item,
            target_storage="local",
            source_oper=source_oper_fail,
            target_oper=LocalStorage(),
            target_file=target_file,
            transfer_type="move",
        )
    assert parent_existed_at_download == [True]
    assert new_item is None
    assert "失败" in errmsg
    source_oper_fail.delete.assert_not_called()

    # 2. 下载残片大小不匹配 -> 删除残片且绝不 delete 远端源
    source_oper_trunc = MagicMock()
    trunc_tmp = tmp_path / "trunc.tmp"
    trunc_tmp.write_bytes(b"short")
    source_oper_trunc.download.return_value = trunc_tmp
    new_item2, errmsg2 = TransHandler._TransHandler__transfer_command(
        fileitem=remote_item,
        target_storage="local",
        source_oper=source_oper_trunc,
        target_oper=LocalStorage(),
        target_file=target_file,
        transfer_type="move",
    )
    assert new_item2 is None
    assert "大小不匹配" in errmsg2
    assert not target_file.exists()
    source_oper_trunc.delete.assert_not_called()

    # 3. 完整落盘后才 delete 远端源
    source_oper_ok = MagicMock()
    ok_tmp = tmp_path / "ok.tmp"
    ok_tmp.write_bytes(b"123456789012")
    source_oper_ok.download.return_value = ok_tmp
    new_item3, errmsg3 = TransHandler._TransHandler__transfer_command(
        fileitem=remote_item,
        target_storage="local",
        source_oper=source_oper_ok,
        target_oper=LocalStorage(),
        target_file=target_file,
        transfer_type="move",
    )
    assert new_item3 is not None
    assert errmsg3 == ""
    assert target_file.read_bytes() == b"123456789012"
    source_oper_ok.delete.assert_called_once_with(remote_item)


# ---------------------------------------------------------------------------
# 5. P0 #4: _can_delete_torrent 大小写后缀不敏感防误删 .MKV/.MP4 种子
# ---------------------------------------------------------------------------


def test_can_delete_torrent_is_case_insensitive_for_uppercase_extensions(tmp_path):
    """未整理的大写后缀 .MKV 文件存在时，绝不能判定可删除种子。"""
    video = tmp_path / "Show.S01E01.MKV"
    video.write_bytes(b"video")
    chain = _bare_transfer_chain()
    chain.list_torrents = lambda **kwargs: [
        SimpleNamespace(progress=100, path=tmp_path / "Show.S01E01.MKV")
    ]
    chain.torrent_files = lambda h, d: [SimpleNamespace(name="Show.S01E01.MKV")]

    assert chain._can_delete_torrent("hash1", "qbittorrent", []) is False


# ---------------------------------------------------------------------------
# 6. P0 #8: FileManagerModule.any_files/list_files 捕获 StorageQueryError 返 None
# ---------------------------------------------------------------------------


def test_filemanager_any_files_and_list_files_return_none_on_storage_query_error():
    """底层 list() 抛 StorageQueryError 时，any_files 与 list_files 均须返回 None 阻断删父目录。"""
    fm = object.__new__(FileManagerModule)
    fm._support_storages = ["alist"]

    sub_dir = FileItem(storage="alist", path="/tv/Show/Season 1", name="Season 1", type="dir")
    root_dir = FileItem(storage="alist", path="/tv/Show", name="Show", type="dir")

    class BrokenListOper:
        def list(self, item: FileItem):
            if item.path == root_dir.path:
                return [sub_dir]
            raise StorageQueryError("network timeout")

    fm._FileManagerModule__get_storage_oper = lambda _s: BrokenListOper()

    assert fm.any_files(root_dir, extensions=[".mkv"]) is None
    assert fm.list_files(sub_dir, recursion=False) is None


# ---------------------------------------------------------------------------
# 7. P1 #13: 240B 安全截断预算保证 SystemUtils.link 追加 .mp 不触发 Errno 63
# ---------------------------------------------------------------------------


def test_long_filename_truncation_leaves_headroom_for_hardlink_temp_suffix(tmp_path):
    """超长文件名截断后必须预留 .mp 临时后缀空间，真实硬链不得触发 Errno 63。"""
    src_file = tmp_path / "src.mkv"
    src_file.write_bytes(b"video-bytes")
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        dest_file = TransHandler.get_rename_path(
            template_string="{{title}}{{fileExt}}",
            rename_dict={"title": "A" * 300, "fileExt": ".mkv"},
            path=tmp_path / "lib",
        )
    assert len(dest_file.name.encode("utf-8")) <= 240
    dest_file.parent.mkdir(parents=True, exist_ok=True)
    code, errmsg = SystemUtils.link(src_file, dest_file)
    assert code == 0, errmsg
    assert dest_file.exists()


# ---------------------------------------------------------------------------
# 8. P1 #15: GET/DELETE /transfer/queue 鉴权与 remove_from_queue 拦截执行
# ---------------------------------------------------------------------------


def test_transfer_queue_endpoints_require_admin_and_cancel_blocks_execution():
    """查询与删除队列端点均须依赖 get_current_admin，且已移除的排队任务不再执行。"""
    route_deps = {}
    for route in transfer_router.routes:
        if getattr(route, "path", None) == "/queue":
            for method in route.methods:
                deps = [dep.call for dep in route.dependant.dependencies]
                route_deps[method] = deps
    assert get_current_admin in route_deps["GET"]
    assert get_current_admin in route_deps["DELETE"]
    assert query_queue and remove_queue

    chain = _bare_transfer_chain()
    fileitem = _local_item(Path("/downloads/Cancel.S01E01.mkv"))
    task = TransferTask(fileitem=fileitem, meta=MetaInfo("Cancel.S01E01.mkv"))
    assert chain.put_to_queue(task) is True
    chain.remove_from_queue(fileitem)
    assert chain.jobview.has_task(fileitem) is False

    # 模拟工作线程取出该任务，调用 __handle_transfer 必须直接跳过取消
    state, msg = chain._TransferChain__handle_transfer(task)
    assert state is False
    assert "已取消" in msg


# ---------------------------------------------------------------------------
# 9. P1 #16: JobManager 归一化状态更新与 do_transfer 中断清理
# ---------------------------------------------------------------------------


def test_job_manager_normalizes_file_key_on_state_updates_and_cleans_on_interrupt(monkeypatch):
    """running/finish/fail_task 按归一化 file_key 匹配；do_transfer 中断必须清理剩余任务。"""
    jm = JobManager()
    item_with_slash = FileItem(storage="local", path="/downloads/Show/E01.mkv/", name="E01.mkv", type="file")
    item_clean = FileItem(storage="local", path="/downloads/Show/E01.mkv", name="E01.mkv", type="file", size=123)
    meta = MetaInfo("Show.S01E01.mkv")
    task_add = TransferTask(fileitem=item_with_slash, meta=meta)
    task_upd = TransferTask(fileitem=item_clean, meta=meta)

    assert jm.add_task(task_add) is True
    jm.running_task(task_upd)
    assert jm.list_jobs()[0].tasks[0].state == "running"
    jm.finish_task(task_upd)
    assert jm.list_jobs()[0].tasks[0].state == "completed"

    # do_transfer 中断后不留卡死任务与泄漏刮削批次
    chain = _bare_transfer_chain()
    f1 = _local_item(Path("/downloads/Show.S01E01.mkv"))
    f2 = _local_item(Path("/downloads/Show.S01E02.mkv"))
    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [(f1, False), (f2, False)],
    )
    monkeypatch.setattr(
        "app.chain.transfer.TransferHistoryOper",
        lambda: SimpleNamespace(get_by_src=lambda src, storage=None: None),
    )
    monkeypatch.setattr(
        "app.chain.transfer.DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda _h: None,
            get_file_by_fullpath=lambda _p: None,
            get_files_by_savepath=lambda _p: [],
            get_by_path=lambda _p: None,
        ),
    )
    monkeypatch.setattr(
        "app.chain.transfer.SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _k: None),
    )

    handled = []

    def fake_handle(task, callback=None):
        handled.append(task.fileitem.path)
        chain.jobview.finish_task(task)
        chain.jobview.try_remove_job(task)
        chain._TransferChain__finish_scrape_batch_task(task)
        return True, ""

    def stop_after_first():
        # 第一个文件处理完毕后触发取消中断，验证第二个未执行任务被彻底清理
        return len(handled) < 1

    chain._TransferChain__handle_transfer = fake_handle
    chain.do_transfer(
        fileitem=FileItem(storage="local", path="/downloads", name="downloads", type="dir"),
        background=False,
        continue_callback=stop_after_first,
    )
    assert handled == [f1.path]
    assert chain.jobview.list_jobs() == []
    assert chain._scrape_batches == {}
    # 确认后续同文件可重新入队，不会永久卡死
    assert chain.jobview.add_task(TransferTask(fileitem=f2, meta=MetaInfo("Show.S01E02.mkv"))) is True


# ---------------------------------------------------------------------------
# 10. P1 #17: sync_extra_files=False、多条同语言字幕碰撞、三集连播保留 E01-E03
# ---------------------------------------------------------------------------


def test_sync_extra_files_false_skips_sibling_subtitle(monkeypatch):
    """sync_extra_files=False 时绝不自动扫描并附带未选中的同名字幕。"""
    chain = _bare_transfer_chain()
    video = _local_item(Path("/downloads/Movie.2024.mkv"))
    sub = _local_item(Path("/downloads/Movie.2024.srt"))
    parent = FileItem(storage="local", path="/downloads", name="downloads", type="dir")
    planned = []

    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [(video, False)],
    )
    monkeypatch.setattr(
        chain,
        "_TransferChain__handle_transfer",
        lambda task, callback=None: planned.append(task.fileitem.path) or (True, ""),
    )
    monkeypatch.setattr(
        "app.chain.transfer.TransferHistoryOper",
        lambda: SimpleNamespace(get_by_src=lambda src, storage=None: None),
    )
    monkeypatch.setattr(
        "app.chain.transfer.DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda _h: None,
            get_file_by_fullpath=lambda _p: None,
            get_files_by_savepath=lambda _p: [],
            get_by_path=lambda _p: None,
        ),
    )
    monkeypatch.setattr(
        "app.chain.transfer.SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _k: None),
    )
    monkeypatch.setattr(
        "app.chain.transfer.StorageChain",
        lambda: SimpleNamespace(
            get_parent_item=lambda _f: parent,
            list_files=lambda _d, recursion=False: [video, sub],
        ),
    )

    state, _ = chain.do_transfer(fileitem=video, background=False, sync_extra_files=False)
    assert state is True
    assert planned == [video.path]


def test_multiple_same_language_subtitles_and_three_episode_file_preserved(tmp_path):
    """多条同语言字幕应分配区分后缀保留全部轨道；单文件三集连播保留 E01-E03。"""
    storage = LocalStorage()
    handler = TransHandler()
    lib_dir = tmp_path / "lib"

    # 1. 多条同语言字幕不互覆
    sub1 = tmp_path / "src" / "Movie.2024.chs.ass"
    sub2 = tmp_path / "src" / "Movie.2024.zh-cn.ass"
    sub1.parent.mkdir(parents=True)
    sub1.write_text("sub-content-1", encoding="utf-8")
    sub2.write_text("sub-content-2", encoding="utf-8")
    movie_media = MediaInfo(type=MediaType.MOVIE, title="Movie", year="2024", tmdb_id=701)

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        r1 = handler.transfer_media(
            fileitem=_local_item(sub1),
            in_meta=MetaInfo("Movie.2024.chs.ass"),
            mediainfo=movie_media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
        )
        r2 = handler.transfer_media(
            fileitem=_local_item(sub2),
            in_meta=MetaInfo("Movie.2024.zh-cn.ass"),
            mediainfo=movie_media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
        )

    assert r1.success is True and r2.success is True
    assert r1.target_item.path != r2.target_item.path
    assert Path(r1.target_item.path).read_text(encoding="utf-8") == "sub-content-1"
    assert Path(r2.target_item.path).read_text(encoding="utf-8") == "sub-content-2"

    # 2. 三集连播保留 E01-E03
    ep_file = tmp_path / "src" / "Show.S01E01-E03.mkv"
    ep_file.write_bytes(b"3-eps")
    tv_media = MediaInfo(type=MediaType.TV, title="Show", year="2024", tmdb_id=702)
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        ep_res = handler.transfer_media(
            fileitem=_local_item(ep_file),
            in_meta=MetaInfo("Show.S01E01-E03.mkv"),
            mediainfo=tv_media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
        )
    assert ep_res.success is True
    assert "E01-E03" in ep_res.target_item.name


# ---------------------------------------------------------------------------
# 11. P1 #18: 原盘覆盖策略、is_transient 透传、非下载器瞬态不入黑洞、远端 /redo
# ---------------------------------------------------------------------------


def test_bluray_dir_respects_overwrite_never_and_transhandler_preserves_is_transient(tmp_path):
    """原盘目录整理遵循 overwrite_mode='never'；transhandler 瞬态异常保留 is_transient=True。"""
    src_bd = tmp_path / "src" / "MovieBD"
    (src_bd / "BDMV" / "STREAM").mkdir(parents=True)
    (src_bd / "BDMV" / "STREAM" / "00001.m2ts").write_bytes(b"new-bd")

    lib_dir = tmp_path / "lib"
    dest_bd = lib_dir / "MovieBD (2025)"
    (dest_bd / "BDMV" / "STREAM").mkdir(parents=True)
    (dest_bd / "BDMV" / "STREAM" / "00001.m2ts").write_bytes(b"existing-bd")

    storage = LocalStorage()
    media = MediaInfo(type=MediaType.MOVIE, title="MovieBD", year="2025", tmdb_id=801)

    with (
        patch.object(TransHandler, "get_rename_path", return_value=dest_bd / "MovieBD (2025).mkv"),
        patch(
            "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
            return_value=dest_bd,
        ),
        patch(
            "app.modules.filemanager.transhandler.eventmanager.send_event",
            return_value=None,
        ),
    ):
        res = TransHandler().transfer_media(
            fileitem=_local_item(src_bd, item_type="dir"),
            in_meta=MetaInfo("MovieBD.2025"),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
            overwrite_mode="never",
        )
    assert res.success is False
    assert res.target_item is None
    assert (dest_bd / "BDMV" / "STREAM" / "00001.m2ts").read_bytes() == b"existing-bd"

    # 瞬态异常透传 is_transient=True
    broken_oper = MagicMock()
    broken_oper.get_folder.side_effect = TimeoutError("remote timeout")
    src_file = tmp_path / "a.mkv"
    src_file.write_bytes(b"x")
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        err_res = TransHandler().transfer_media(
            fileitem=_local_item(src_file),
            in_meta=MetaInfo("MovieBD.2025.mkv"),
            mediainfo=media,
            target_storage="alist",
            target_path=Path("/remote/lib"),
            transfer_type="copy",
            source_oper=storage,
            target_oper=broken_oper,
        )
    assert err_res.success is False
    assert err_res.is_transient is True


def test_non_downloader_transient_retry_requeues_in_background_and_does_not_blackhole_sync():
    """无 download_hash 任务在后台队列可自动到期重投；同步模式直接落失败历史不入黑洞。"""
    media = MediaInfo(type=MediaType.MOVIE, title="DirMon", year="2025", tmdb_id=802)
    fileitem = _local_item(Path("/watch/DirMon.2025.mkv"))

    # 1. 同步无 hash 任务：不静默吞掉，立即写失败历史
    sync_chain = _bare_transfer_chain()
    sync_chain._queue_active = False
    fail_logs = []
    sync_task = TransferTask(
        fileitem=fileitem,
        meta=MetaInfo("DirMon.2025.mkv"),
        mediainfo=media,
        background=False,
        manual=False,
    )
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(add_fail=lambda **kw: fail_logs.append(kw) or SimpleNamespace(id=1)),
    ):
        sync_chain._TransferChain__default_callback(
            sync_task,
            TransferInfo(success=False, fileitem=fileitem, message="timeout", is_transient=True),
        )
    assert len(fail_logs) == 1

    # 2. 后台队列无 hash 任务：记录 retry_task 并在到期后由 _requeue_due_transient_retries 重投
    bg_chain = _bare_transfer_chain()
    bg_chain._queue_active = True
    bg_chain.TRANSIENT_RETRY_BACKOFF_BASE = 0.0
    bg_task = TransferTask(
        fileitem=fileitem,
        meta=MetaInfo("DirMon.2025.mkv"),
        mediainfo=media,
        background=True,
        manual=False,
    )
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(add_fail=lambda **kw: SimpleNamespace(id=1)),
    ):
        bg_chain._TransferChain__default_callback(
            bg_task,
            TransferInfo(success=False, fileitem=fileitem, message="timeout", is_transient=True),
        )
    requeued = bg_chain._requeue_due_transient_retries()
    assert requeued == 1
    assert isinstance(bg_chain._queue.get_nowait(), TransferQueue)


def test_retransfer_uses_storage_chain_exists_for_remote_storage():
    """/redo 必须按 src_storage 通过 StorageChain.exists 校验远端源文件。"""
    chain = _bare_transfer_chain()
    remote_item = FileItem(storage="u115", path="/cloud/Remote.2025.mkv", name="Remote.2025.mkv", type="file")
    history = SimpleNamespace(
        id=55,
        status=0,
        mode="copy",
        src=remote_item.path,
        src_storage="u115",
        src_fileitem=remote_item.model_dump(),
        dest_fileitem=None,
        downloader=None,
        download_hash=None,
        episode_group=None,
    )
    exists_checked = []
    chain.do_transfer = lambda **kw: (True, "")
    fake_media = SimpleNamespace(title_year="Remote (2025)")

    with (
        patch(
            "app.chain.transfer.TransferHistoryOper",
            return_value=SimpleNamespace(get=lambda _id: history),
        ),
        patch(
            "app.chain.transfer.StorageChain",
            return_value=SimpleNamespace(exists=lambda item: exists_checked.append((item.storage, item.path)) or True),
        ),
        patch(
            "app.chain.transfer.MediaChain",
            return_value=SimpleNamespace(
                recognize_by_path=lambda *a, **k: SimpleNamespace(media_info=fake_media)
            ),
        ),
    ):
        state, errmsg = chain.redo_transfer_history(55)
    assert state is True
    assert errmsg == ""
    assert exists_checked == [("u115", "/cloud/Remote.2025.mkv")]


# ---------------------------------------------------------------------------
# 12. P1 #19: TransferHistoryOper.add_force 按 src_storage 隔离
# ---------------------------------------------------------------------------


def test_transfer_history_add_force_isolates_by_src_storage():
    """同一 src 路径在不同 src_storage 下写入历史不得互相删除。"""
    oper = TransferHistoryOper()
    same_src = "/wave1-test/storage-isolation/Movie.2025.mkv"
    h_local = oper.add_force(src=same_src, src_storage="local", status=True)
    h_u115 = oper.add_force(src=same_src, src_storage="u115", status=True)
    try:
        assert oper.get_by_src(same_src, storage="local") is not None
        assert oper.get_by_src(same_src, storage="u115") is not None
        assert oper.get_by_src(same_src, storage="local").id != oper.get_by_src(same_src, storage="u115").id
    finally:
        if h_local:
            oper.delete(h_local.id)
        if h_u115:
            oper.delete(h_u115.id)


# ---------------------------------------------------------------------------
# 13. P1 #21: Fanart 季图优选、过滤 season='all'/''、likes=None、QueryString 清洗
# ---------------------------------------------------------------------------


def test_fanart_season_images_clean_query_filter_invalid_and_handle_none_likes():
    """Fanart 应清洗 URL QueryString、过滤非数字季号、按语言/赞数优选且兼容 likes=None。"""
    module = FanartModule()
    media = MediaInfo(type=MediaType.TV, tmdb_id=9001, title="TestTV", year="2025")
    payload = {
        "seasonposter": [
            {"url": "https://img.example/all.jpg?token=1", "season": "all", "lang": "zh", "likes": "99"},
            {"url": "https://img.example/empty.jpg", "season": "", "lang": "zh", "likes": "99"},
            {"url": "https://img.example/s1_en.jpg?token=abc", "season": "1", "lang": "en", "likes": "10"},
            {"url": "https://img.example/s1_zh.jpg?token=xyz", "season": "1", "lang": "zh", "likes": None},
            {"url": "https://img.example/s0.png?v=2", "season": "00", "lang": "en", "likes": None},
        ],
        "tvposter": [
            {"url": "https://img.example/poster.webp?sig=1", "lang": "zh", "likes": None},
        ],
    }
    extracted = module._FanartModule__extract_images(media, payload)
    assert extracted is not None
    assert "seasonall-poster.jpg" not in extracted
    assert "season00-poster.png" not in extracted
    assert extracted["season01-poster.jpg"] == "https://img.example/s1_zh.jpg?token=xyz"
    assert extracted["season-specials-poster.png"] == "https://img.example/s0.png?v=2"
    assert extracted["poster.webp"] == "https://img.example/poster.webp?sig=1"


# ---------------------------------------------------------------------------
# 14. P2 #31: endpoints/transfer.py 与 FileManagerModule 边界空值与 E00/多集
# ---------------------------------------------------------------------------


def test_endpoints_transfer_handles_dirty_history_fields_without_500():
    """mode=None、dest_fileitem=None、seasons='S01-S02'、episodes='E01,E03' 均不抛异常。"""
    dirty_history = SimpleNamespace(
        id=101,
        status=1,
        mode=None,
        src="/downloads/Show.S01E01.mkv",
        src_storage="local",
        src_fileitem=None,
        dest_fileitem=None,
        downloader=None,
        download_hash=None,
        type="电视剧",
        tmdbid="not-int",
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source=None,
        media_id=None,
        seasons="S01-S02",
        episodes="E01,E03",
        episode_group=None,
    )
    item = _get_history_source_fileitem(dirty_history)
    assert item is not None
    assert item.path == "/downloads/Show.S01E01.mkv"

    opts = _build_manual_transfer_options(
        ManualTransferItem(logid=101, from_history=True),
        dirty_history,
    )
    assert opts["season"] == 1
    assert opts["episode_detail"] == "1,3"
    assert opts["tmdbid"] is None


def test_filemanager_module_handles_missing_transfer_type_none_ext_and_e00_multi_ep(tmp_path, monkeypatch):
    """FileManagerModule.transfer 缺 target_directory 与 transfer_type 不崩；media_exists 保留 E00 与多集。"""
    fm = object.__new__(FileManagerModule)
    src_file = tmp_path / "Demo.mkv"
    src_file.write_bytes(b"ok")
    media = MediaInfo(type=MediaType.MOVIE, title="Demo", year="2025")

    res = fm.transfer(
        fileitem=_local_item(src_file),
        meta=MetaInfo("Demo.2025.mkv"),
        mediainfo=media,
        target_directory=None,
        target_path=tmp_path / "dest",
        transfer_type=None,
    )
    assert res.success is False
    assert "未设置整理方式" in res.message

    # media_exists 保留 E00 与多集 E01-E03
    tv_media = MediaInfo(type=MediaType.TV, title="MultiShow", year="2025")
    monkeypatch.setattr(settings, "LOCAL_EXISTS_SEARCH", True)
    fm.media_files = lambda _m: [
        FileItem(storage="local", path="/lib/MultiShow.S00E00.mkv", name="MultiShow.S00E00.mkv", basename="MultiShow.S00E00", extension="mkv", type="file"),
        FileItem(storage="local", path="/lib/MultiShow.S01E01-E03.mkv", name="MultiShow.S01E01-E03.mkv", basename="MultiShow.S01E01-E03", extension="mkv", type="file"),
    ]
    exist = fm.media_exists(tv_media)
    assert exist is not None
    assert exist.seasons[0] == [0]
    assert exist.seasons[1] == [1, 2, 3]

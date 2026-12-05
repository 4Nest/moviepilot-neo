"""
Wave 1 存储驱动与存储接口 P0/P1/P2 修复回归测试套件。
覆盖：
- 跨模块契约 StorageQueryError 复用导出
- P0 #5/#6/#7/#8/#9
- P1 #22/#23/#24/#25（不含 app/helper/storage.py）
- P2 #32/#33
"""

import hashlib
import inspect
import os
import subprocess
import sys
import threading
import time
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, PropertyMock, patch

import httpx
import pytest
import requests
from fastapi import HTTPException
from smbprotocol.exceptions import SMBException

from app import schemas
from app.api.endpoints import storage as storage_endpoint
from app.chain import storage as storage_chain_module
from app.chain.storage import StorageChain
from app.core.config import settings
from app.db.user_oper import get_current_admin
from app.modules.filemanager.storages import StorageBase, StorageQueryError, transfer_process
from app.modules.filemanager.storages import alist as alist_module
from app.modules.filemanager.storages import local as local_module
from app.modules.filemanager.storages import rclone as rclone_module
from app.modules.filemanager.storages import smb as smb_module
from app.modules.filemanager.storages import u115 as u115_module
from app.modules.filemanager.storages.alipan import AliPan
from app.modules.filemanager.storages.alist import Alist
from app.modules.filemanager.storages.local import LocalStorage
from app.modules.filemanager.storages.rclone import Rclone
from app.modules.filemanager.storages.smb import SMB
from app.modules.filemanager.storages.u115 import U115Pan
from app.schemas.exception import StorageQueryError as SchemaStorageQueryError


# ---------------------------------------------------------------------------
# 跨模块契约
# ---------------------------------------------------------------------------


def test_storage_query_error_reexport_identity():
    """storages/__init__.py 导出的 StorageQueryError 必须与 app.schemas.exception 中的类一致。"""
    assert StorageQueryError is SchemaStorageQueryError
    assert issubclass(StorageQueryError, Exception)


# ---------------------------------------------------------------------------
# P0 #5 & P2 #32: endpoints/storage.py 鉴权与边界
# ---------------------------------------------------------------------------


def test_p0_5_storage_oauth_endpoints_require_admin():
    """/qrcode、/auth_url、/check 路由均必须依赖 get_current_admin 而非 verify_token。"""
    for fn in (storage_endpoint.qrcode, storage_endpoint.auth_url, storage_endpoint.check):
        sig = inspect.signature(fn)
        dep_param = sig.parameters["_"]
        assert dep_param.default.dependency is get_current_admin


def test_p0_8_endpoint_delete_guards_root_and_traversal(monkeypatch):
    """POST /storage/delete 必须拒绝根目录、空路径与含 .. 的路径穿越请求。"""
    called = []
    monkeypatch.setattr(
        storage_endpoint.StorageChain,
        "delete_file",
        lambda self, fi: called.append(fi.path) or True,
    )

    for bad_path in ("", " ", "/", "//", "\\", ".", "..", "/a/..", "/movies/../../etc", "C:/", "C:"):
        res = storage_endpoint.delete(schemas.FileItem(storage="local", type="dir", path=bad_path))
        assert res.success is False, f"应拒绝路径: {bad_path!r}"
    assert called == []

    ok_res = storage_endpoint.delete(schemas.FileItem(storage="local", type="file", path="/movies/a.mkv"))
    assert ok_res.success is True
    assert called == ["/movies/a.mkv"]


def test_p2_32_check_login_compat_and_list_none_handling(monkeypatch):
    """/check/{name} 兼容无参 check_login 与不支持存储；/list 遇 None 返回 []。"""
    # 模拟不支持 ck/t 参数的 check_login
    def _no_arg_check_login(self, name: str, **kwargs):
        if kwargs:
            raise TypeError("unexpected keyword argument")
        return {"status": "WaitLogin"}, ""

    monkeypatch.setattr(storage_endpoint.StorageChain, "check_login", _no_arg_check_login)
    res = storage_endpoint.check("alipan", ck="123", t="456")
    assert res.success is True
    assert res.data == {"status": "WaitLogin"}

    # 不支持的存储返回 None 时不抛 TypeError 500
    monkeypatch.setattr(storage_endpoint.StorageChain, "check_login", lambda self, name, **kw: None)
    res_none = storage_endpoint.check("unknown")
    assert res_none.success is False

    # AliPan / U115Pan 本身也接受多余参数
    alipan = object.__new__(AliPan)
    alipan._auth_state = {}
    assert alipan.check_login(ck="x", t="y") == ({}, "生成二维码失败")
    u115 = object.__new__(U115Pan)
    u115._auth_state = {}
    assert u115.check_login(ck="x", t="y") == ({}, "生成二维码失败")

    # /list 后端返回 None 时应返回 [] 而非 None
    monkeypatch.setattr(storage_endpoint.StorageChain, "list_files", lambda self, fi: None)
    assert storage_endpoint.list_files(schemas.FileItem(storage="unknown", path="/")) == []


def test_p2_32_download_and_image_temp_cleanup_and_size_limit(tmp_path, monkeypatch):
    """/download 和 /image 应清理远程临时文件、保留本地源文件，且 /image 限制大小并流式输出。"""
    # 1. /download 远程临时文件挂 BackgroundTask 清理
    remote_tmp = tmp_path / "remote_dl.bin"
    remote_tmp.write_bytes(b"hello-world")
    monkeypatch.setattr(storage_endpoint.StorageChain, "download_file", lambda self, fi: remote_tmp)
    resp = storage_endpoint.download(schemas.FileItem(storage="alist", type="file", path="/a.bin", name="a.bin"))
    assert resp.background is not None
    # 执行后台清理任务后临时文件被移除
    resp.background.func(*resp.background.args, **resp.background.kwargs)
    assert not remote_tmp.exists()

    # 2. /download 本地文件不挂清理任务，源文件保留
    local_file = tmp_path / "local_src.bin"
    local_file.write_bytes(b"keep-me")
    monkeypatch.setattr(storage_endpoint.StorageChain, "download_file", lambda self, fi: local_file)
    resp_local = storage_endpoint.download(schemas.FileItem(storage="local", type="file", path=local_file.as_posix(), name="local_src.bin"))
    assert resp_local.background is None
    assert local_file.exists()

    # 3. /image 流式输出并在结束后自动清理远程临时文件
    remote_img = tmp_path / "poster.jpg"
    remote_img.write_bytes(b"\xff\xd8\xff\xe0test-jpeg")
    monkeypatch.setattr(storage_endpoint.StorageChain, "download_file", lambda self, fi: remote_img)
    img_resp = storage_endpoint.image(schemas.FileItem(storage="u115", type="file", path="/poster.jpg", name="poster.jpg"))
    # 消费流式 body_iterator
    chunks = list(img_resp.body_iterator) if hasattr(img_resp.body_iterator, "__iter__") else []
    if not chunks:
        import asyncio

        async def _drain():
            out = []
            async for chunk in img_resp.body_iterator:
                out.append(chunk)
            return out

        chunks = asyncio.run(_drain())
    assert b"".join(chunks) == b"\xff\xd8\xff\xe0test-jpeg"
    assert not remote_img.exists()

    # 4. /image 超过大小上限返回 413 并立即清理临时文件
    huge_img = tmp_path / "huge.jpg"
    huge_img.write_bytes(b"0" * 128)
    monkeypatch.setattr(storage_endpoint, "_MAX_IMAGE_PREVIEW_BYTES", 64)
    monkeypatch.setattr(storage_endpoint.StorageChain, "download_file", lambda self, fi: huge_img)
    with pytest.raises(HTTPException) as exc_info:
        storage_endpoint.image(schemas.FileItem(storage="alist", type="file", path="/huge.jpg", name="huge.jpg"))
    assert exc_info.value.status_code == 413
    assert not huge_img.exists()


def test_p2_32_recursive_rename_path_join_and_progress_finally(monkeypatch):
    """/rename 递归模式应对无尾斜杠父路径正确拼 /，且中途失败时仍执行 progress.end()。"""
    recognized_paths = []
    ended = []

    class _FakeProgress:
        def __init__(self, _key):
            pass

        def start(self):
            pass

        def update(self, **_kwargs):
            pass

        def end(self):
            ended.append(True)

    sub_item = schemas.FileItem(
        storage="local",
        type="file",
        path="",  # 强制走父路径拼接分支
        name="ep01.mkv",
        extension="mkv",
    )
    monkeypatch.setattr(storage_endpoint, "ProgressHelper", _FakeProgress)
    monkeypatch.setattr(storage_endpoint.StorageChain, "list_files", lambda self, fi: [sub_item])
    monkeypatch.setattr(
        storage_endpoint.MediaChain,
        "recognize_by_path",
        lambda self, p, obtain_images=False: recognized_paths.append(p) or None,
    )

    res = storage_endpoint.rename(
        fileitem=schemas.FileItem(storage="local", type="dir", path="/media/dir"),
        new_name="dir_new",
        recursive=True,
    )
    assert res.success is False
    assert recognized_paths == [Path("/media/dir/ep01.mkv")]
    assert ended == [True]


# ---------------------------------------------------------------------------
# P0 #6, P0 #8, P1 #22, P2 #33: Rclone
# ---------------------------------------------------------------------------


def test_p0_6_rclone_set_config_validation(tmp_path, monkeypatch):
    """Rclone.set_config 应校验 filepath 非空、拒绝 .. 与越界目录，合法配置路径正常写入。"""
    config_root = tmp_path / "mp_config"
    config_root.mkdir()

    storage = Rclone()
    super_calls = []
    monkeypatch.setattr(StorageBase, "set_config", lambda self, conf: super_calls.append(conf))

    with patch.object(type(settings), "CONFIG_PATH", new_callable=PropertyMock, return_value=config_root):
        # 1. 空 / None 缺参直接 return 不崩
        storage.set_config({"filepath": "", "content": "[MP]"})
        storage.set_config({"filepath": None, "content": "[MP]"})
        storage.set_config({})
        assert super_calls == []

        # 2. 越界绝对路径 & 包含 .. 的穿越路径被拒绝
        outside = tmp_path / "outside.conf"
        storage.set_config({"filepath": str(outside), "content": "evil"})
        assert not outside.exists()
        traversal = str(config_root / ".." / "outside.conf")
        storage.set_config({"filepath": traversal, "content": "evil"})
        assert not outside.exists()
        assert super_calls == []

        # 3. 允许目录内合法路径成功写入（含 content=None 兜底）
        safe_conf = config_root / "rclone.conf"
        storage.set_config({"filepath": str(safe_conf), "content": "[MP]\ntype = local\n"})
        assert safe_conf.read_text(encoding="utf-8") == "[MP]\ntype = local\n"
        assert len(super_calls) == 1


def test_p0_8_rclone_list_raises_on_failure_and_returns_empty_on_empty_dir(monkeypatch):
    """Rclone.list 失败抛 StorageQueryError，正常空目录返回 []。"""
    storage = Rclone()
    dir_item = schemas.FileItem(storage="rclone", type="dir", path="/Movies/")

    with patch(
        "app.modules.filemanager.storages.rclone.subprocess.run",
        return_value=SimpleNamespace(returncode=1, stdout=b"", stderr=b"network error"),
    ):
        with pytest.raises(StorageQueryError):
            storage.list(dir_item)

    with patch(
        "app.modules.filemanager.storages.rclone.subprocess.run",
        side_effect=subprocess.TimeoutExpired(cmd=["rclone"], timeout=60),
    ):
        with pytest.raises(StorageQueryError):
            storage.list(dir_item)

    with patch(
        "app.modules.filemanager.storages.rclone.subprocess.run",
        return_value=SimpleNamespace(returncode=0, stdout=b"[]", stderr=b""),
    ):
        assert storage.list(dir_item) == []


def test_p1_22_rclone_progress_parser_and_pipe_no_deadlock(tmp_path, monkeypatch):
    """文件名含 100% 不误判，且大量输出超过管道缓冲区（>200KB）不死锁。"""
    parse = Rclone._Rclone__parse_rclone_progress
    assert parse(" * Movie 100% Uncut.mkv: 0% /10G") is None
    assert parse("Checking: 100%") is None
    assert parse("Transferred: 1.234 MiB / 5.678 MiB, 22%, 1.234 MiB/s, ETA 2m3s") == 22.0
    assert parse("Transferred: 5.678 MiB / 5.678 MiB, 100%, 0 B/s, ETA -") == 100.0

    # 用真实 python 子进程模拟 rclone：先输出 100% 汇总行，再继续向 stdout 倾倒 300KB 数据
    script = (
        "import sys\n"
        "print(' * Movie 100% Uncut.mkv: 0% /10G', flush=True)\n"
        "print('Transferred: 10 MiB / 10 MiB, 100%, 10 MiB/s, ETA 0s', flush=True)\n"
        "for _ in range(300):\n"
        "    sys.stdout.write('X' * 1024 + '\\n')\n"
        "sys.stdout.flush()\n"
    )
    storage = Rclone()
    progress_events = []
    monkeypatch.setattr(rclone_module, "transfer_process", lambda _k: progress_events.append)
    monkeypatch.setattr(rclone_module.global_vars, "is_transfer_stopped", lambda _k: False)

    real_popen = subprocess.Popen

    def _spawn_real_script(cmd, **kwargs):
        assert "--" in cmd
        return real_popen([sys.executable, "-c", script], **kwargs)

    with patch("app.modules.filemanager.storages.rclone.subprocess.Popen", side_effect=_spawn_real_script):
        ok = storage.copy(
            schemas.FileItem(storage="rclone", type="file", path="/a.mkv", name="a.mkv"),
            Path("/dst"),
            "b.mkv",
        )
    assert ok is True
    assert 100 in progress_events or 100.0 in progress_events


def test_p1_22_rclone_cancel_and_timeout_kills_process_and_delete_dir(tmp_path, monkeypatch):
    """Rclone 取消/超时会终止子进程并结束进度条；delete 目录用 purge/rmdir 且拒删根目录。"""
    storage = Rclone()
    progress_events = []
    monkeypatch.setattr(rclone_module, "transfer_process", lambda _k: progress_events.append)

    real_popen = subprocess.Popen

    def _spawn_sleeper(cmd, **kwargs):
        return real_popen([sys.executable, "-c", "import time; time.sleep(30)"], **kwargs)

    # 超时强杀并清理残片
    storage.transfer_timeout = 1
    monkeypatch.setattr(rclone_module.global_vars, "is_transfer_stopped", lambda _k: False)
    with patch("app.modules.filemanager.storages.rclone.subprocess.Popen", side_effect=_spawn_sleeper):
        t0 = time.monotonic()
        res = storage.download(
            schemas.FileItem(storage="rclone", type="file", path="/slow.mkv", name="slow.mkv"),
            path=tmp_path,
        )
        elapsed = time.monotonic() - t0
    assert res is None
    assert elapsed < 5.0
    assert 100 in progress_events

    # delete 目录使用 purge，失败回退 rmdir；根目录拒绝
    cmds = []

    def _fake_run(cmd, **_kwargs):
        cmds.append(cmd)
        if "purge" in cmd:
            return SimpleNamespace(returncode=1)
        return SimpleNamespace(returncode=0)

    with patch("app.modules.filemanager.storages.rclone.subprocess.run", side_effect=_fake_run):
        assert storage.delete(schemas.FileItem(storage="rclone", type="dir", path="/")) is False
        assert storage.delete(schemas.FileItem(storage="rclone", type="dir", path="/a/..")) is False
        assert storage.delete(schemas.FileItem(storage="rclone", type="dir", path="/Movies/Empty/")) is True
    assert any("purge" in c and "--" in c for c in cmds)
    assert any("rmdir" in c and "--" in c for c in cmds)


def test_p2_33_rclone_root_item_double_slash_empty_detail_and_config_flag(tmp_path, monkeypatch):
    """Rclone get_item('/') 非 None、一级目录无双斜杠、detail 空目录不崩、命令带 --config。"""
    config_root = tmp_path / "cfg"
    config_root.mkdir()
    conf_file = config_root / "rclone.conf"
    conf_file.write_text("[MP]\ntype = local\n", encoding="utf-8")

    storage = Rclone()
    monkeypatch.setattr(storage, "get_conf", lambda: {"filepath": str(conf_file)})

    with patch.object(type(settings), "CONFIG_PATH", new_callable=PropertyMock, return_value=config_root):
        root = storage.get_item(Path("/"))
        assert root is not None and root.path == "/" and root.type == "dir"

        captured_cmds = []

        def _fake_run(cmd, **_kwargs):
            captured_cmds.append(cmd)
            return SimpleNamespace(
                returncode=0,
                stdout=b'[{"Name": "Movies", "IsDir": true, "Size": -1, "ModTime": "2025-01-01T00:00:00Z"}]',
                stderr=b"",
            )

        with patch("app.modules.filemanager.storages.rclone.subprocess.run", side_effect=_fake_run):
            item = storage.get_item(Path("/Movies"))
            detail = storage.detail(schemas.FileItem(storage="rclone", type="dir", path="/Movies/"))
        assert item is not None and item.path == "/Movies/"
        assert detail is not None and detail.path == "/Movies/"
        assert "--config" in captured_cmds[0] and str(conf_file) in captured_cmds[0]

        # 空目录 detail 不抛 IndexError
        with patch(
            "app.modules.filemanager.storages.rclone.subprocess.run",
            return_value=SimpleNamespace(returncode=0, stdout=b"[]", stderr=b""),
        ):
            assert storage.detail(schemas.FileItem(storage="rclone", type="dir", path="/Empty/")) is None


# ---------------------------------------------------------------------------
# P0 #7, P0 #8, P1 #24, P2 #33: Alist
# ---------------------------------------------------------------------------


class _DummyResp:
    def __init__(self, status_code=200, payload=None, json_err=False):
        self.status_code = status_code
        self._payload = payload
        self._json_err = json_err

    def raise_for_status(self):
        if self.status_code >= 400:
            req = httpx.Request("GET", "https://proapi.115.com/test")
            resp = httpx.Response(self.status_code, request=req)
            raise httpx.HTTPStatusError("http error", request=req, response=resp)

    def json(self):
        if self._json_err:
            raise ValueError("invalid json")
        return self._payload


def test_p0_7_alist_download_safe_path_strip_auth_and_cleanup(tmp_path, monkeypatch):
    """Alist download 防目录穿越、异源 raw_url 剥离 Authorization、异常与取消删残片返 None。"""
    storage = Alist()
    monkeypatch.setattr(Alist, "get_conf", lambda self: {"url": "https://alist.local:5244", "token": "SECRET_TOK"})
    monkeypatch.setattr(alist_module.global_vars, "is_transfer_stopped", lambda _k: False)

    # 1. 异源 raw_url 剥离 Authorization，且 ../escaped.txt 落盘在 tmp_path 内
    captured_headers = []

    class _StreamOk:
        def raise_for_status(self):
            pass

        def iter_content(self, chunk_size=8192):
            yield b"payload-data"

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return None

    class _FakeRU:
        def __init__(self, headers=None, **_kw):
            self.headers = headers or {}

        def post_res(self, *_a, **_kw):
            return _DummyResp(200, {"code": 200, "data": {"raw_url": "https://cdn.thirdparty.example/file.mkv", "sign": ""}})

        def get_stream(self, url, **_kw):
            captured_headers.append((url, dict(self.headers)))
            return _StreamOk()

    monkeypatch.setattr(alist_module, "RequestUtils", _FakeRU)
    out = storage.download(
        schemas.FileItem(storage="alist", type="file", path="/dir/file.mkv", name="../escaped.txt"),
        path=tmp_path,
    )
    assert out == tmp_path / "escaped.txt"
    assert out.read_bytes() == b"payload-data"
    assert not (tmp_path.parent / "escaped.txt").exists()
    assert "Authorization" not in captured_headers[0][1]

    # 2. 同源 raw_url 保留 Authorization
    captured_headers.clear()

    class _FakeRUSameOrigin(_FakeRU):
        def post_res(self, *_a, **_kw):
            return _DummyResp(200, {"code": 200, "data": {"raw_url": "https://alist.local:5244/d/dir/file.mkv", "sign": ""}})

    monkeypatch.setattr(alist_module, "RequestUtils", _FakeRUSameOrigin)
    out2 = storage.download(
        schemas.FileItem(storage="alist", type="file", path="/dir/file.mkv", name="same.mkv"),
        path=tmp_path,
    )
    assert out2 == tmp_path / "same.mkv"
    assert captured_headers[0][1].get("Authorization") == "SECRET_TOK"

    # 3. 流中断异常删除半截文件并返回 None
    class _StreamFail:
        def raise_for_status(self):
            pass

        def iter_content(self, chunk_size=8192):
            yield b"partial-bytes"
            raise ConnectionError("broken pipe")

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return None

    class _FakeRUFail(_FakeRU):
        def get_stream(self, url, **_kw):
            return _StreamFail()

    monkeypatch.setattr(alist_module, "RequestUtils", _FakeRUFail)
    out3 = storage.download(
        schemas.FileItem(storage="alist", type="file", path="/dir/broken.mkv", name="broken.mkv"),
        path=tmp_path,
    )
    assert out3 is None
    assert not (tmp_path / "broken.mkv").exists()

    # 4. 取消下载删除残片并返回 None
    class _StreamCancel:
        def raise_for_status(self):
            pass

        def iter_content(self, chunk_size=8192):
            yield b"part1"
            yield b"part2"

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return None

    stop_flags = iter([False, True])
    monkeypatch.setattr(alist_module.global_vars, "is_transfer_stopped", lambda _k: next(stop_flags, True))

    class _FakeRUCancel(_FakeRU):
        def get_stream(self, url, **_kw):
            return _StreamCancel()

    monkeypatch.setattr(alist_module, "RequestUtils", _FakeRUCancel)
    out4 = storage.download(
        schemas.FileItem(storage="alist", type="file", path="/dir/cancel.mkv", name="cancel.mkv"),
        path=tmp_path,
    )
    assert out4 is None
    assert not (tmp_path / "cancel.mkv").exists()


def test_p0_8_alist_list_raises_storage_query_error(monkeypatch):
    """Alist.list 网络失败、非 200 及业务非 200 均抛 StorageQueryError。"""
    storage = Alist()
    monkeypatch.setattr(Alist, "get_conf", lambda self: {"url": "http://alist.test", "token": "tok"})
    dir_item = schemas.FileItem(storage="alist", type="dir", path="/Shows/")

    for fake_resp in (None, _DummyResp(500, {}), _DummyResp(200, {"code": 500, "message": "err"})):
        ru = MagicMock()
        ru.post_res.return_value = fake_resp
        with patch.object(alist_module, "RequestUtils", return_value=ru):
            with pytest.raises(StorageQueryError):
                storage.list(dir_item)


def test_p1_24_alist_upload_code_check_no_dup_rename_and_move_rollback(tmp_path, monkeypatch):
    """Alist upload 校验 JSON code==200 且不重复自改名；move 校 rename 并在 move 失败时回滚。"""
    storage = Alist()
    monkeypatch.setattr(Alist, "get_conf", lambda self: {"url": "http://alist.test", "token": "tok"})
    monkeypatch.setattr(alist_module, "transfer_process", lambda _p: (lambda _pct: None))
    monkeypatch.setattr(alist_module.global_vars, "is_transfer_stopped", lambda _k: False)

    src_file = tmp_path / "orig.mkv"
    src_file.write_bytes(b"video")
    upload_dir = schemas.FileItem(storage="alist", type="dir", path="/Movies/")

    # upload HTTP 200 但业务 code=500 -> 返回 None
    ru_fail = MagicMock()
    ru_fail.put_res.return_value = _DummyResp(200, {"code": 500, "message": "storage full"})
    with patch.object(alist_module, "RequestUtils", return_value=ru_fail):
        assert storage.upload(upload_dir, src_file, new_name="renamed.mkv") is None

    # upload 成功带 new_name 不再调用 rename
    ru_ok = MagicMock()
    ru_ok.put_res.return_value = _DummyResp(200, {"code": 200, "message": "success"})
    uploaded_item = schemas.FileItem(storage="alist", type="file", path="/Movies/renamed.mkv", name="renamed.mkv")
    with (
        patch.object(alist_module, "RequestUtils", return_value=ru_ok),
        patch.object(storage, "_delay_get_item", return_value=uploaded_item),
        patch.object(storage, "rename", side_effect=AssertionError("不应重复自改名")),
    ):
        assert storage.upload(upload_dir, src_file, new_name="renamed.mkv") == uploaded_item

    # move: rename 失败时绝不调用 /api/fs/move
    file_item = schemas.FileItem(storage="alist", type="file", path="/dl/old.mkv", name="old.mkv")
    with (
        patch.object(storage, "rename", return_value=False),
        patch.object(alist_module, "RequestUtils") as ru_cls,
    ):
        assert storage.move(file_item, Path("/lib"), "existing_other.mkv") is False
        ru_cls.assert_not_called()

    # move: rename 成功但 /api/fs/move 失败 -> 自动回滚改回原名
    rename_calls = []

    def _fake_rename(fi, name):
        rename_calls.append((fi.path, name))
        return True

    ru_move_fail = MagicMock()
    ru_move_fail.post_res.return_value = _DummyResp(200, {"code": 500, "message": "move failed"})
    with (
        patch.object(storage, "rename", side_effect=_fake_rename),
        patch.object(alist_module, "RequestUtils", return_value=ru_move_fail),
    ):
        assert storage.move(file_item, Path("/lib"), "new.mkv") is False
    assert rename_calls == [("/dl/old.mkv", "new.mkv"), ("/dl/new.mkv", "old.mkv")]


def test_p2_33_alist_cache_invalidation_401_refresh_get_parent_and_timestamp(monkeypatch):
    """Alist init_storage 清旧键、401 刷临时令牌重试、get_parent 不建目录、空时间戳不崩、根目录无 //。"""
    Alist._Alist__login_token.cache_clear()
    storage = Alist()
    conf_holder = {"url": "http://old.alist.test", "username": "u1", "password": "p1"}
    monkeypatch.setattr(Alist, "get_conf", lambda self: dict(conf_holder))

    # 首次登录拿到旧 token
    login_tokens = iter(["tok-old", "tok-new", "tok-refreshed"])
    post_calls = []

    def _fake_post(url, **kwargs):
        post_calls.append((url, kwargs))
        if url.endswith("/api/auth/login"):
            return _DummyResp(200, {"code": 200, "data": {"token": next(login_tokens)}})
        if url.endswith("/api/fs/get"):
            # 第一次遇到 401，刷新后成功返回根目录
            if len([c for c in post_calls if c[0].endswith("/api/fs/get")]) == 1:
                return _DummyResp(200, {"code": 401, "message": "token expired"})
            return _DummyResp(
                200,
                {
                    "code": 200,
                    "data": {
                        "name": "",
                        "is_dir": True,
                        "size": 0,
                        "modified": "",
                        "thumb": "",
                    },
                },
            )
        return _DummyResp(200, {"code": 200, "data": {}})

    ru = MagicMock()
    ru.post_res.side_effect = _fake_post
    with patch.object(alist_module, "RequestUtils", return_value=ru):
        assert storage._Alist__generate_token() == "tok-old"
        # 切换配置后 init_storage 应清除旧配置键
        conf_holder["url"] = "http://new.alist.test"
        storage.init_storage()
        # 切回旧配置也应重新登录而非命中旧缓存
        conf_holder["url"] = "http://old.alist.test"
        assert storage._Alist__generate_token() == "tok-new"

        # 401 自动失效缓存并刷新重试，且根目录路径为 "/"、空 modified 返回 None
        root_item = storage.get_item(Path("/"))
        assert root_item is not None
        assert root_item.path == "/"
        assert root_item.modify_time is None

    # get_parent 应调用 get_item 而不是 get_folder
    with (
        patch.object(storage, "get_folder", side_effect=AssertionError("不应调用 get_folder 建目录")),
        patch.object(storage, "get_item", return_value=schemas.FileItem(storage="alist", type="dir", path="/Movies/")),
    ):
        parent = storage.get_parent(schemas.FileItem(storage="alist", type="file", path="/Movies/a.mkv"))
        assert parent is not None and parent.path == "/Movies/"

    Alist._Alist__login_token.cache_clear()


# ---------------------------------------------------------------------------
# P0 #8, P2 #33: SMB
# ---------------------------------------------------------------------------


def _make_offline_smb() -> SMB:
    storage = object.__new__(SMB)
    storage._connected = True
    storage._host = "nas.local"
    storage._port = 445
    storage._username = "user"
    storage._password = "pwd"
    storage._server_path = r"\\nas.local\media"
    storage._reconnect_after = 0.0
    storage._connection_generation = 1
    storage.get_conf = MagicMock(
        return_value={"host": "nas.local", "port": 445, "username": "user", "password": "pwd", "share": "media"}
    )
    return storage


def test_p0_8_smb_list_raises_and_blocks_root_delete_and_traversal(monkeypatch):
    """SMB.list 失败抛 StorageQueryError；禁止删共享根 / 与含 .. 路径。"""
    storage = _make_offline_smb()

    monkeypatch.setattr(smb_module.smbclient, "listdir", MagicMock(side_effect=SMBException("boom")))
    with pytest.raises(StorageQueryError):
        storage.list(schemas.FileItem(storage="smb", type="dir", path="/Shows/"))

    # _normalize_path 拦截 .. 且消除尾随反斜杠
    with pytest.raises(ValueError):
        storage._normalize_path("/Shows/../../etc")
    assert storage._normalize_path("/Shows/Season 1/") == r"\\nas.local\media\Shows\Season 1"

    # delete 禁止删共享根 / 与含 .. 路径
    with patch.object(storage, "_recursive_delete", side_effect=AssertionError("禁止清空共享根")):
        assert storage.delete(schemas.FileItem(storage="smb", type="dir", path="/")) is False
        assert storage.delete(schemas.FileItem(storage="smb", type="dir", path="///")) is False
        assert storage.delete(schemas.FileItem(storage="smb", type="dir", path="/a/..")) is False

    # _recursive_delete 自身也有共享根守卫
    with pytest.raises(ValueError):
        storage._recursive_delete(r"\\nas.local\media")


def test_p2_33_smb_copy_cleanup_create_fileitem_error_and_init_session_cleanup(tmp_path, monkeypatch):
    """SMB copy 异常清理临时文件；_create_fileitem 异常不伪造 file；测连失败清理已注册会话；get_folder 并发安全。"""
    storage = _make_offline_smb()

    # 1. copy 提前返回（目标目录不存在）与 upload 异常均清理临时文件
    temp_f = tmp_path / "smb_tmp.mkv"
    temp_f.write_bytes(b"big-file")
    with (
        patch.object(storage, "download", return_value=temp_f),
        patch.object(storage, "get_item", return_value=None),
    ):
        assert storage.copy(schemas.FileItem(storage="smb", type="file", path="/a.mkv"), Path("/missing"), "b.mkv") is False
    assert not temp_f.exists()

    # 2. _create_fileitem 异常不伪造 type="file"
    monkeypatch.setattr(smb_module.smbclient.path, "isdir", MagicMock(side_effect=PermissionError("denied")))
    with pytest.raises(PermissionError):
        storage._create_fileitem(SimpleNamespace(st_mtime=100), r"\\nas.local\media\dir", "dir")

    # 3. _init_connection 注册会话后 _test_connection 失败应调用 delete_session 清理
    deleted_sessions = []
    monkeypatch.setattr(smb_module, "ClientConfig", lambda **_kw: None)
    monkeypatch.setattr(smb_module, "register_session", lambda *_a, **_kw: None)
    monkeypatch.setattr(smb_module, "delete_session", lambda host, port=445, timeout=5: deleted_sessions.append((host, port)))
    monkeypatch.setattr(smb_module.smbclient, "listdir", MagicMock(side_effect=SMBException("auth failed")))
    storage._init_connection()
    assert storage._connected is False
    assert deleted_sessions == [("nas.local", 445)]

    # 4. get_folder 并发创建共享父目录加锁串行化
    storage._connected = True
    storage._server_path = r"\\nas.local\media"
    existing = {"/"}
    mkdir_calls = []
    state_lock = threading.Lock()
    barrier = threading.Barrier(2)

    def _fake_get_item(p: Path):
        key = p.as_posix().rstrip("/") or "/"
        with state_lock:
            if key in existing:
                return schemas.FileItem(storage="smb", type="dir", path="/" if key == "/" else f"{key}/", name=p.name)
        return None

    def _fake_create_folder(parent, name):
        key = f"{parent.path.rstrip('/')}/{name}"
        with state_lock:
            mkdir_calls.append(key)
            existing.add(key)
        return schemas.FileItem(storage="smb", type="dir", path=f"{key}/", name=name)

    results = []

    def _worker():
        barrier.wait(timeout=2)
        results.append(storage.get_folder(Path("/Show/Season 1")))

    with (
        patch.object(storage, "get_item", side_effect=_fake_get_item),
        patch.object(storage, "create_folder", side_effect=_fake_create_folder),
    ):
        t1 = threading.Thread(target=_worker)
        t2 = threading.Thread(target=_worker)
        t1.start()
        t2.start()
        t1.join(timeout=3)
        t2.join(timeout=3)
    assert len(results) == 2 and all(r and r.path == "/Show/Season 1/" for r in results)
    assert mkdir_calls.count("/Show") == 1
    assert mkdir_calls.count("/Show/Season 1") == 1


# ---------------------------------------------------------------------------
# P0 #9, P1 #23, P1 #25: AliPan
# ---------------------------------------------------------------------------


def test_p0_9_alipan_refresh_token_preserves_drive_id_and_handles_errors():
    """AliPan 刷新 token 保留原 drive_id；错误 JSON 或网络失败返 None 不覆写配置且不崩溃。"""
    alipan = object.__new__(AliPan)
    alipan._auth_state = {}
    alipan.session = MagicMock()
    alipan.session.headers = {}

    stored = {
        "access_token": "old-atk",
        "refresh_token": "old-rtk",
        "expires_in": 3600,
        "refresh_time": int(time.time()) - 7200,
        "resource_drive_id": "res-drive-1",
        "default_drive_id": "def-drive-1",
    }
    saved_confs = []
    alipan.get_conf = lambda: dict(stored)
    alipan.set_config = lambda conf: (saved_confs.append(dict(conf)), stored.update(conf))

    # 1. 业务错误 JSON（TooManyRequests）-> 返回 None 且不覆写配置
    alipan.session.post.return_value = _DummyResp(200, {"code": "TooManyRequests", "message": "rate limit"})
    assert alipan.access_token is None
    assert saved_confs == []
    assert stored["refresh_token"] == "old-rtk"
    assert stored["resource_drive_id"] == "res-drive-1"

    # 2. 网络失败（RequestException / None）-> 返回 None 不崩溃不覆写配置
    alipan.session.post.side_effect = requests.exceptions.ConnectionError("timeout")
    assert alipan.access_token is None
    assert saved_confs == []
    alipan.session.post.side_effect = None
    alipan.session.post.return_value = None
    assert alipan.access_token is None
    assert saved_confs == []

    # 3. 正常刷新（响应不含 drive_id）-> 合并保留原 resource_drive_id / default_drive_id
    alipan.session.post.return_value = _DummyResp(
        200,
        {"access_token": "new-atk", "refresh_token": "new-rtk", "expires_in": 7200},
    )
    assert alipan.access_token == "new-atk"
    assert len(saved_confs) == 1
    assert stored["resource_drive_id"] == "res-drive-1"
    assert stored["default_drive_id"] == "def-drive-1"
    assert alipan._default_drive_id == "res-drive-1"


def test_p1_23_25_alipan_pagination_rate_limit_delete_copy_and_cdn_strip(tmp_path, monkeypatch):
    """AliPan 按 next_marker 分页防死循环/漏项；429 限次与时间戳相对上限；502 HTML 兜底；delete/copy 校错判空；下载剥离 CDN Authorization。"""
    alipan = object.__new__(AliPan)
    alipan._auth_state = {}
    alipan.chunk_size = 8192
    alipan.session = MagicMock()
    alipan.session.headers = {}
    alipan.get_conf = lambda: {"resource_drive_id": "drv-1"}

    # 1. list 分页：整百 + 空 marker 退出不死循环；<100 + 非空 marker 继续拉取不漏项
    page_calls = []

    def _fake_req_exact_100(_m, _ep, **_kw):
        page_calls.append(_kw["json"].get("marker"))
        return {
            "items": [{"file_id": f"id-{i}", "name": f"f{i}.mkv", "type": "file", "drive_id": "drv-1"} for i in range(100)],
            "next_marker": "",
        }

    with patch.object(alipan, "_request_api", side_effect=_fake_req_exact_100):
        items = alipan.list(schemas.FileItem(storage="alipan", type="dir", path="/", fileid="root", drive_id="drv-1"))
    assert len(items) == 100
    assert len(page_calls) == 1

    responses = iter(
        [
            {"items": [{"file_id": "1", "name": "a.mkv", "type": "file", "drive_id": "drv-1"}], "next_marker": "m2"},
            {"items": [{"file_id": "2", "name": "b.mkv", "type": "file", "drive_id": "drv-1"}], "next_marker": ""},
        ]
    )
    with patch.object(alipan, "_request_api", side_effect=lambda *_a, **_kw: next(responses)):
        items2 = alipan.list(schemas.FileItem(storage="alipan", type="dir", path="/", fileid="root", drive_id="drv-1"))
    assert [i.name for i in items2] == ["a.mkv", "b.mkv"]

    # 2. _request_api: Unix 时间戳 X-RateLimit-Reset 钳制上限、429 有限重试不死循环、502 非 JSON 不崩
    sleeps = []
    monkeypatch.setattr("app.modules.filemanager.storages.alipan.time.sleep", sleeps.append)
    future_ts = str(int(time.time()) + 3600)
    resp_429 = MagicMock(status_code=429, headers={"X-RateLimit-Reset": future_ts})
    alipan.session.request.return_value = resp_429
    with patch.object(alipan, "_check_session", return_value=None):
        assert alipan._request_api("POST", "/test", max_retries=2) is None
    assert len(sleeps) == 2
    assert all(1.0 <= s <= 60.0 for s in sleeps)
    assert alipan.session.request.call_args.kwargs["timeout"] == alipan.request_timeout

    # 502 HTML 响应兜底返回 None
    alipan.session.request.return_value = _DummyResp(502, json_err=True)
    with patch.object(alipan, "_check_session", return_value=None):
        assert alipan._request_api("POST", "/test") is None

    # 3. delete 校错防 None / code
    with patch.object(alipan, "_request_api", return_value={"code": "Forbidden", "message": "no"}):
        assert alipan.delete(schemas.FileItem(storage="alipan", type="file", path="/a.mkv", fileid="f1", drive_id="drv-1")) is False
    with patch.object(alipan, "_request_api", return_value=None):
        assert alipan.delete(schemas.FileItem(storage="alipan", type="file", path="/a.mkv", fileid="f1", drive_id="drv-1")) is False
    assert alipan.delete(schemas.FileItem(storage="alipan", type="file", path="/", fileid="root", drive_id="drv-1")) is False

    # 4. copy 判空并校验 rename 结果
    src_item = schemas.FileItem(storage="alipan", type="file", path="/src/a.mkv", name="a.mkv", fileid="f1", drive_id="drv-1")
    dst_dir = schemas.FileItem(storage="alipan", type="dir", path="/dst/", name="dst", fileid="d1", drive_id="drv-1")
    with (
        patch.object(alipan, "get_item", return_value=dst_dir),
        patch.object(alipan, "_request_api", return_value={}),
        patch.object(alipan, "_delay_get_item", return_value=None),
    ):
        assert alipan.copy(src_item, Path("/dst"), "b.mkv") is False

    # 5. download 剥离第三方 CDN Authorization 头
    captured_headers = []

    class _FakeStream:
        def raise_for_status(self):
            pass

        def iter_content(self, chunk_size=8192):
            yield b"ok"

        def __enter__(self):
            return self

        def __exit__(self, *args):
            return None

    class _CaptureRU:
        def __init__(self, headers=None, **_kw):
            captured_headers.append(dict(headers or {}))

        def get_stream(self, _url, **_kw):
            return _FakeStream()

    with (
        patch.object(alipan, "_request_api", return_value={"url": "https://cn-beijing-data.aliyundrive.net/dl?sig=1"}),
        patch.object(AliPan, "access_token", new_callable=PropertyMock, return_value="SECRET_ALIPAN_TOKEN"),
        patch("app.modules.filemanager.storages.alipan.transfer_process", return_value=lambda _p: None),
        patch("app.modules.filemanager.storages.alipan.global_vars.is_transfer_stopped", return_value=False),
        patch("app.modules.filemanager.storages.alipan.RequestUtils", _CaptureRU),
    ):
        downloaded = alipan.download(src_item, path=tmp_path)
    assert downloaded == tmp_path / "a.mkv"
    assert "Authorization" not in captured_headers[0]


# ---------------------------------------------------------------------------
# P1 #23, P1 #25, P2 #33: U115Pan
# ---------------------------------------------------------------------------


def test_p1_23_25_u115_sha1_stream_root_upload_zero_byte_abort_and_no_secret_log(tmp_path, monkeypatch):
    """U115 流式 SHA1、根目录补 cid='0'、0 字节单次上传、分片失败 abort、不打明文 AccessKeyId。"""
    # 1. 流式计算 SHA1 正确且不整块 128MB 读入
    sample = tmp_path / "sample.bin"
    data = b"A" * (2 * 1024 * 1024 + 123)
    sample.write_bytes(data)
    assert U115Pan._calc_sha1(sample) == hashlib.sha1(data).hexdigest()
    assert U115Pan._calc_sha1(sample, 1024 * 1024 + 17) == hashlib.sha1(data[: 1024 * 1024 + 17]).hexdigest()

    # 2. 根目录上传补 cid='0' + 0 字节文件使用 put_object + 日志不含明文 AccessKeyId
    empty_file = tmp_path / "empty.srt"
    empty_file.write_bytes(b"")
    init_payloads = []
    put_calls = []
    debug_logs = []

    def _fake_api(_method, endpoint, *_a, **kwargs):
        if endpoint == "/open/upload/init":
            init_payloads.append(dict(kwargs.get("data") or {}))
            return {
                "state": True,
                "data": {
                    "bucket": "bkt",
                    "object": "obj",
                    "callback": {"callback": "cb", "callback_var": "var"},
                    "pick_code": "pc",
                    "status": 1,
                },
            }
        if endpoint == "/open/upload/get_token":
            return {
                "endpoint": "https://oss.example.com",
                "AccessKeyId": "SECRET_AK_ID_999",
                "AccessKeySecret": "SECRET_AK_SECRET_999",
                "SecurityToken": "SECRET_STS_TOKEN_999",
            }
        return None

    class _ZeroBucket:
        def __init__(self, *_a, **_kw):
            pass

        def put_object(self, key, body, headers=None):
            put_calls.append((key, body, headers))
            return SimpleNamespace(status=200, resp=SimpleNamespace(response=SimpleNamespace(json=lambda: {"state": True})))

        def init_multipart_upload(self, *_a, **_kw):
            raise AssertionError("0 字节文件不应走分片上传")

    u115 = object.__new__(U115Pan)
    u115._request_api = _fake_api
    u115.get_item = lambda _p: None

    with (
        patch("app.modules.filemanager.storages.u115.oss2.StsAuth", return_value=object()),
        patch("app.modules.filemanager.storages.u115.oss2.Bucket", _ZeroBucket),
        patch("app.modules.filemanager.storages.u115.transfer_process", return_value=lambda _p: None),
        patch.object(u115_module.logger, "debug", side_effect=debug_logs.append),
    ):
        res = u115.upload(schemas.FileItem(storage="u115", type="dir", path="/", fileid=None), empty_file)

    assert res is not None and res.size == 0
    assert init_payloads[0]["target"] == "U_1_0"
    assert len(put_calls) == 1 and put_calls[0][1] == b""
    joined_logs = "\n".join(str(m) for m in debug_logs)
    assert "SECRET_AK_ID_999" not in joined_logs
    assert "SECRET_AK_SECRET_999" not in joined_logs
    assert "SECRET_STS_TOKEN_999" not in joined_logs

    # 3. 分片上传中途失败时自动 abort_multipart_upload
    non_empty = tmp_path / "video.mkv"
    non_empty.write_bytes(b"video-data")
    aborted = []

    class _AbortBucket:
        def __init__(self, *_a, **_kw):
            pass

        def init_multipart_upload(self, *_a, **_kw):
            return SimpleNamespace(upload_id="uid-123")

        def upload_part(self, *_a, **_kw):
            raise RuntimeError("network reset")

        def abort_multipart_upload(self, obj, uid):
            aborted.append((obj, uid))

    with (
        patch("app.modules.filemanager.storages.u115.oss2.StsAuth", return_value=object()),
        patch("app.modules.filemanager.storages.u115.oss2.Bucket", _AbortBucket),
        patch("app.modules.filemanager.storages.u115.transfer_process", return_value=lambda _p: None),
    ):
        assert u115.upload(schemas.FileItem(storage="u115", type="dir", path="/Movies", fileid="100"), non_empty) is None
    assert aborted == [("obj", "uid-123")]


def test_p1_23_25_p2_33_u115_api_401_cooldown_delete_copy_move_download_and_root(tmp_path, monkeypatch):
    """U115 401 刷新重试不盲等 56s、先检风控冷却再耗限流、delete/copy/move 判空校错、下载剥离 CDN 头与空 dict 防越界、根目录无 //。"""
    u115 = object.__new__(U115Pan)
    u115.chunk_size = 8192
    u115._auth_state = {}
    u115._download_limiter = MagicMock()
    u115._api_limiter = MagicMock()
    u115._rate_stats = MagicMock()
    u115._limit_lock = threading.Lock()
    u115._limit_until = time.time() + 600
    u115.session = MagicMock()
    u115.session.headers = {"Authorization": "Bearer U115_SECRET"}

    # 1. 风控冷却期直接返回 None，绝不先消耗 limiter 或记录 rate_stats
    with patch.object(u115, "_check_session", return_value=None):
        assert u115._request_api("GET", "/open/ufile/files") is None
    u115._api_limiter.acquire.assert_not_called()
    u115._rate_stats.record.assert_not_called()

    # 2. 401 强制刷新一次 token 立即重试，不调用 time.sleep
    u115._limit_until = 0.0
    sleeps = []
    monkeypatch.setattr("app.modules.filemanager.storages.u115.time.sleep", sleeps.append)
    u115.session.request.side_effect = [
        _DummyResp(401, {"code": 401}),
        _DummyResp(200, {"code": 0, "data": {"ok": True}}),
    ]
    with (
        patch.object(u115, "_check_session", return_value=None),
        patch.object(u115, "_force_refresh_access_token", return_value="NEW_TOKEN") as refresh_mock,
    ):
        data = u115._request_api("GET", "/open/ufile/files", "data")
    assert data == {"ok": True}
    refresh_mock.assert_called_once()
    assert sleeps == []

    # 3. delete 缺 fileid 不抛 TypeError，且接口返回失败时返 False
    with patch.object(u115, "get_item", return_value=None):
        assert u115.delete(schemas.FileItem(storage="u115", type="file", path="/missing.mkv", fileid=None)) is False
    with patch.object(u115, "_request_api", return_value={"state": False}):
        assert u115.delete(schemas.FileItem(storage="u115", type="file", path="/a.mkv", fileid="12")) is False
    with patch.object(u115, "_request_api", return_value=None):
        assert u115.delete(schemas.FileItem(storage="u115", type="file", path="/a.mkv", fileid="12")) is False

    # 4. copy / move: fileid=None 且 get_item 返回 None 不抛 AttributeError
    with patch.object(u115, "get_item", return_value=None):
        assert u115.copy(schemas.FileItem(storage="u115", type="file", path="/gone.mkv", fileid=None), Path("/dst"), "b.mkv") is False
        assert u115.move(schemas.FileItem(storage="u115", type="file", path="/gone.mkv", fileid=None), Path("/dst"), "b.mkv") is False

    # 5. download: 空 dict 不抛 IndexError；第三方 CDN 剥离 Authorization
    with (
        patch.object(u115, "get_item", return_value=schemas.FileItem(pickcode="pc1", size=10)),
        patch.object(u115, "_request_api", return_value={}),
    ):
        assert u115.download(schemas.FileItem(storage="u115", type="file", path="/a.mkv", name="a.mkv"), path=tmp_path) is None

    seen_cdn_headers = []

    def _cdn_transport(request: httpx.Request) -> httpx.Response:
        seen_cdn_headers.append(dict(request.headers))
        return httpx.Response(200, content=b"cdn-bytes")

    real_client = httpx.Client(headers={"Authorization": "Bearer U115_SECRET", "User-Agent": "W115Storage/2.0"})
    u115.session = real_client

    def _fake_httpx_stream(method, url, headers=None, **_kw):
        seen_cdn_headers.append(dict(headers or {}))

        class _RespCtx:
            def raise_for_status(self):
                pass

            def iter_bytes(self, chunk_size=8192):
                yield b"cdn-bytes"

            def close(self):
                pass

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return None

        return _RespCtx()

    with (
        patch.object(u115, "get_item", return_value=schemas.FileItem(pickcode="pc1", size=9)),
        patch.object(u115, "_request_api", return_value={"1": {"url": {"url": "https://cdnfhnfile.115cdn.net/dl"}}}),
        patch("app.modules.filemanager.storages.u115.httpx.stream", side_effect=_fake_httpx_stream),
        patch("app.modules.filemanager.storages.u115.transfer_process", return_value=lambda _p: None),
        patch("app.modules.filemanager.storages.u115.global_vars.is_transfer_stopped", return_value=False),
    ):
        dl_path = u115.download(schemas.FileItem(storage="u115", type="file", path="/a.mkv", name="a.mkv"), path=tmp_path)
    real_client.close()
    assert dl_path == tmp_path / "a.mkv"
    assert dl_path.read_bytes() == b"cdn-bytes"
    assert all("authorization" not in {k.lower() for k in h} for h in seen_cdn_headers)

    # 6. 根目录 get_item 返回 "/" 而非 "//"
    with patch.object(
        u115,
        "_request_api",
        return_value={
            "code": 0,
            "data": {
                "file_id": "0",
                "file_category": "0",
                "file_name": "",
                "pick_code": "",
                "size_byte": 0,
                "utime": 100,
            },
        },
    ):
        root = u115.get_item(Path("/"))
    assert root is not None and root.path == "/"


# ---------------------------------------------------------------------------
# P1 #24, P2 #32, P2 #33: LocalStorage
# ---------------------------------------------------------------------------


def test_p1_24_p2_32_33_local_storage_fixes(tmp_path, monkeypatch):
    """LocalStorage 软链/失败删除、禁 ../、同文件 upload 防自毁、取消清残片、download 判存在、detail 目录标 dir、__should_show_progress 测父目录。"""
    storage = object.__new__(LocalStorage)

    # 1. 悬空软链与目录软链均可正确删除且不破坏目标目录
    real_dir = tmp_path / "real_dir"
    real_dir.mkdir()
    keep_file = real_dir / "keep.txt"
    keep_file.write_text("safe", encoding="utf-8")

    dir_link = tmp_path / "dir_link"
    dir_link.symlink_to(real_dir, target_is_directory=True)
    dangling_link = tmp_path / "dangling_link"
    dangling_link.symlink_to(tmp_path / "does_not_exist")

    assert storage.delete(schemas.FileItem(storage="local", type="dir", path=dir_link.as_posix())) is True
    assert not dir_link.is_symlink()
    assert keep_file.exists()

    assert storage.delete(schemas.FileItem(storage="local", type="file", path=dangling_link.as_posix())) is True
    assert not dangling_link.is_symlink()

    # 删除失败（rmtree 报错）必须返回 False 而非因 ignore_errors 谎报 True
    locked_dir = tmp_path / "locked"
    locked_dir.mkdir()
    with patch("app.modules.filemanager.storages.local.shutil.rmtree", side_effect=PermissionError("read-only")):
        assert storage.delete(schemas.FileItem(storage="local", type="dir", path=locked_dir.as_posix())) is False

    # 2. create_folder / rename 拒绝 ../
    sub = tmp_path / "sub"
    sub.mkdir()
    assert storage.create_folder(schemas.FileItem(storage="local", type="dir", path=sub.as_posix()), "../escape") is None
    assert not (tmp_path / "escape").exists()

    f1 = sub / "a.txt"
    f1.write_text("1", encoding="utf-8")
    assert storage.rename(schemas.FileItem(storage="local", type="file", path=f1.as_posix()), "../hijack.txt") is False
    assert f1.exists() and not (tmp_path / "hijack.txt").exists()

    # 3. upload 同文件不自毁
    monkeypatch.setattr(local_module, "transfer_process", lambda _p: (lambda _pct: None))
    monkeypatch.setattr(local_module.global_vars, "is_transfer_stopped", lambda _k: False)
    res_same = storage.upload(schemas.FileItem(storage="local", type="dir", path=sub.as_posix()), f1, new_name="a.txt")
    assert res_same is not None
    assert f1.exists() and f1.read_text(encoding="utf-8") == "1"

    # 4. _copy_with_progress 取消时清理残片
    big_src = sub / "big.bin"
    big_src.write_bytes(b"0123456789" * 100)
    partial_dst = sub / "partial.bin"
    storage.chunk_size = 100
    cancel_seq = iter([False, True])
    monkeypatch.setattr(local_module.global_vars, "is_transfer_stopped", lambda _k: next(cancel_seq, True))
    assert storage._copy_with_progress(big_src, partial_dst) is False
    assert not partial_dst.exists()

    # 5. download 校验存在性
    assert storage.download(schemas.FileItem(storage="local", type="file", path=(sub / "missing.mkv").as_posix())) is None
    assert storage.download(schemas.FileItem(storage="local", type="file", path=f1.as_posix())) == f1

    # 6. detail() 对目录标 type="dir"
    dir_detail = storage.detail(schemas.FileItem(storage="local", type="dir", path=sub.as_posix()))
    assert dir_detail is not None and dir_detail.type == "dir"

    # 7. __should_show_progress 对不存在的 dest 探测其已存在父目录
    non_existent_dest = sub / "not_yet_created.mkv"
    probed = []
    monkeypatch.setattr(
        local_module.SystemUtils,
        "is_network_filesystem",
        lambda p: probed.append(p) or True,
    )
    monkeypatch.setattr(
        local_module.SystemUtils,
        "is_same_disk",
        lambda a, b: a.exists() and b.exists(),
    )
    assert storage._LocalStorage__should_show_progress(f1, non_existent_dest) is True
    assert sub in probed


# ---------------------------------------------------------------------------
# P0 #8, P1 #25: StorageChain.delete_media_file + StorageBase.snapshot
# ---------------------------------------------------------------------------


def test_p0_8_p1_25_storage_chain_delete_media_file_guards_and_bluray(tmp_path, monkeypatch):
    """delete_media_file 拦截 ..、分类前导 / 不丢 root、list/any_files 失败阻断删父目录、蓝光目录不双删。"""
    chain = object.__new__(StorageChain)
    deleted = []
    chain.delete_file = lambda fi: deleted.append(fi.path) or True
    chain.is_bluray_folder = lambda _fi: False

    # 1. /a/.. 禁止删除
    assert chain.delete_media_file(schemas.FileItem(storage="local", type="dir", path="/a/..")) is False
    assert deleted == []

    # 2. 分类名带前导 / ("/华语电影") 不得令 joinpath 丢弃 root
    lib_root = tmp_path / "media" / "Movies"
    cat_dir = lib_root / "华语电影"
    movie_dir = cat_dir / "Film (2025)"
    movie_dir.mkdir(parents=True)
    movie_file = movie_dir / "Film.mkv"
    movie_file.write_bytes(b"v")

    dirs = [
        schemas.TransferDirectoryConf(
            name="电影库",
            storage="local",
            library_storage="local",
            library_path=lib_root.as_posix(),
            library_type_folder=False,
            library_category_folder=True,
            media_category="/华语电影",
        )
    ]
    monkeypatch.setattr(storage_chain_module.DirectoryHelper, "get_dirs", staticmethod(lambda: dirs))
    chain.media_category = lambda: {"电影": ["/华语电影"]}
    chain.get_parent_item = lambda fi: schemas.FileItem(
        storage="local", type="dir", path=Path(fi.path).parent.as_posix()
    )
    chain.any_files = lambda fi, extensions=None: False
    chain.list_files = lambda fi, recursion=False: []

    assert chain.delete_media_file(schemas.FileItem(storage="local", type="file", path=movie_file.as_posix())) is True
    assert cat_dir.as_posix() not in deleted
    assert movie_dir.as_posix() in deleted

    # 3. 无 associated_dir 时 list_files 返回 None（或 any_files 返回 None/抛异常）必须阻断删父目录
    deleted.clear()
    monkeypatch.setattr(storage_chain_module.DirectoryHelper, "get_dirs", staticmethod(lambda: []))
    chain.list_files = lambda fi, recursion=False: None
    chain.any_files = lambda fi, extensions=None: False
    assert chain.delete_media_file(schemas.FileItem(storage="alist", type="file", path="/Shows/S1/E01.mkv")) is True
    assert deleted == ["/Shows/S1/E01.mkv"]

    deleted.clear()
    chain.list_files = lambda fi, recursion=False: []
    chain.any_files = lambda fi, extensions=None: None
    assert chain.delete_media_file(schemas.FileItem(storage="alist", type="file", path="/Shows/S1/E01.mkv")) is True
    assert deleted == ["/Shows/S1/E01.mkv"]

    # 4. 蓝光目录删除自身后 dir_item 取父目录防双删
    deleted.clear()
    bluray_dir = schemas.FileItem(storage="local", type="dir", path="/media/Collection/MovieBD")
    chain.is_bluray_folder = lambda fi: fi.path == bluray_dir.path
    chain.list_files = lambda fi, recursion=False: []
    chain.any_files = lambda fi, extensions=None: False
    assert chain.delete_media_file(bluray_dir) is True
    assert deleted.count("/media/Collection/MovieBD") == 1
    assert "/media/Collection" in deleted


def test_p2_33_storage_base_snapshot_returns_none_on_error_and_transfer_process_idempotent(monkeypatch):
    """StorageBase.snapshot 根不可达或遍历出错返回 None；transfer_process 重复调 100 幂等。"""

    class _FailingStorage(StorageBase):
        schema = schemas.types.StorageSchema.Alist

        def __init__(self):
            pass

        def init_storage(self):
            pass

        def check(self):
            return True

        def list(self, fileitem):
            raise StorageQueryError("network down")

        def create_folder(self, fileitem, name):
            return None

        def get_folder(self, path):
            return None

        def get_item(self, path):
            return schemas.FileItem(storage="alist", type="dir", path=path.as_posix())

        def delete(self, fileitem):
            return False

        def rename(self, fileitem, name):
            return False

        def download(self, fileitem, path=None):
            return None

        def upload(self, fileitem, path, new_name=None):
            return None

        def detail(self, fileitem):
            return None

        def copy(self, fileitem, path, new_name):
            return False

        def move(self, fileitem, path, new_name):
            return False

        def link(self, fileitem, target_file):
            return False

        def softlink(self, fileitem, target_file):
            return False

        def usage(self):
            return None

    st = _FailingStorage()
    assert st.snapshot(Path("/Shows")) is None

    st.get_item = lambda _p: None
    assert st.snapshot(Path("/Missing")) is None

    # transfer_process 多次调 100 只关闭一次
    end_calls = []
    close_calls = []

    class _FakePbar:
        n = 0

        def refresh(self):
            pass

        def close(self):
            close_calls.append(True)

    class _FakeProgressHelper:
        def __init__(self, _k):
            pass

        def start(self):
            pass

        def update(self, **_kw):
            pass

        def end(self):
            end_calls.append(True)

    monkeypatch.setattr("app.modules.filemanager.storages.tqdm", lambda **_kw: _FakePbar())
    monkeypatch.setattr("app.modules.filemanager.storages.ProgressHelper", _FakeProgressHelper)
    cb = transfer_process("/demo.mkv")
    cb(50)
    cb(100)
    cb(100)
    assert len(end_calls) == 1
    assert len(close_calls) == 1

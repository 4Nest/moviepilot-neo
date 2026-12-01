import errno
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

import pytest
from smbprotocol.exceptions import SMBConnectionClosed, SMBException, SMBResponseException
from smbprotocol.header import NtStatus

from app import schemas
from app.modules.filemanager.storages import StorageBase
from app.modules.filemanager.storages import smb as smb_module
from app.modules.filemanager.transhandler import TransHandler


def _make_smb():
    """
    构造不依赖外部配置的离线 SMB 实例。
    """
    storage = object.__new__(smb_module.SMB)
    storage._connected = True
    storage._host = "nas.local"
    storage._port = 445
    storage._username = "user"
    storage._password = "pwd"
    storage._server_path = r"\\nas.local\media"
    storage._reconnect_after = 0.0
    storage._connection_generation = 1
    storage.get_conf = Mock(return_value={
        "host": "nas.local",
        "port": 445,
        "username": "user",
        "password": "pwd",
        "share": "media",
    })
    return storage


def test_is_connection_error_classifies_network_and_business_errors():
    """
    识别断线、超时、会话失效与 credits 耗尽，不误判普通业务异常。
    """
    assert smb_module.SMB._is_connection_error(SMBConnectionClosed("closed"))
    assert smb_module.SMB._is_connection_error(ConnectionResetError(errno.ECONNRESET, "reset"))
    assert smb_module.SMB._is_connection_error(TimeoutError("timeout"))
    assert smb_module.SMB._is_connection_error(smb_module.SMBConnectionError("wrapped")) is False

    wrapped = smb_module.SMBConnectionError("wrapped")
    wrapped.__cause__ = SMBConnectionClosed("closed")
    assert smb_module.SMB._is_connection_error(wrapped)

    nt_err = SimpleNamespace(ntstatus=NtStatus.STATUS_USER_SESSION_DELETED)
    assert smb_module.SMB._is_connection_error(nt_err)  # type: ignore[arg-type]

    credits_err = SMBException("Request requires 1 credits but only 0 credits are available")
    assert smb_module.SMB._is_connection_error(credits_err)

    timeout_err = SMBException("Connection timeout of 60 seconds exceeded while waiting for a response from the server")
    assert smb_module.SMB._is_connection_error(timeout_err)

    assert smb_module.SMB._is_connection_error(FileNotFoundError(errno.ENOENT, "missing")) is False
    assert smb_module.SMB._is_connection_error(PermissionError(errno.EACCES, "denied")) is False


def test_read_operation_recovers_stale_session_and_retries_once(monkeypatch):
    """
    只读查询遇到失效会话时应删除旧会话、重建连接并重试一次。
    """
    storage = _make_smb()
    deleted_sessions: list[tuple[str, int]] = []
    registered: list[str] = []
    exists_calls = {"count": 0}

    def fake_exists(_path: str) -> bool:
        exists_calls["count"] += 1
        if exists_calls["count"] == 1:
            raise SMBConnectionClosed("stale session")
        return True

    stat_obj = SimpleNamespace(st_mtime=1700000000, st_size=1234)
    monkeypatch.setattr(smb_module, "delete_session", lambda host, port=445, timeout=5: deleted_sessions.append((host, port)))
    monkeypatch.setattr(smb_module, "ClientConfig", lambda **kwargs: None)
    monkeypatch.setattr(smb_module, "register_session", lambda host, **kwargs: registered.append(host))
    monkeypatch.setattr(smb_module.smbclient, "listdir", lambda _path: [])
    monkeypatch.setattr(smb_module.smbclient.path, "exists", fake_exists)
    monkeypatch.setattr(smb_module.smbclient.path, "isdir", lambda _path: False)
    monkeypatch.setattr(smb_module.smbclient, "stat", lambda _path: stat_obj)

    item = storage.get_item(Path("/movies/demo.mkv"))

    assert item is not None
    assert item.name == "demo.mkv"
    assert exists_calls["count"] == 2
    assert deleted_sessions == [("nas.local", 445)]
    assert registered == ["nas.local"]
    assert storage._connected is True
    assert storage._connection_generation == 2


def test_write_operation_does_not_replay_on_connection_failure(monkeypatch):
    """
    写操作中途断线时只失效连接并进入退避期，不得自动重放。
    """
    storage = _make_smb()
    rename_calls = {"count": 0}

    def failing_rename(_src: str, _dst: str) -> None:
        rename_calls["count"] += 1
        raise SMBConnectionClosed("dropped during rename")

    monkeypatch.setattr(smb_module.smbclient, "rename", failing_rename)
    fileitem = schemas.FileItem(storage="smb", type="file", path="/movies/a.mkv", name="a.mkv")

    assert storage.rename(fileitem, "b.mkv") is False
    assert rename_calls["count"] == 1
    assert storage._connected is False
    assert storage._reconnect_after > 0.0


def test_reconnect_backoff_prevents_repeated_reconnect_attempts(monkeypatch):
    """
    重连失败后在退避窗口内不再重复触发 delete_session 和重连。
    """
    storage = _make_smb()
    storage._connected = False
    clock = {"now": 100.0}
    delete_calls = {"count": 0}

    monkeypatch.setattr(smb_module.time, "monotonic", lambda: clock["now"])
    monkeypatch.setattr(smb_module, "delete_session", lambda *args, **kwargs: delete_calls.__setitem__("count", delete_calls["count"] + 1))
    monkeypatch.setattr(smb_module, "ClientConfig", lambda **kwargs: None)
    monkeypatch.setattr(smb_module, "register_session", lambda *args, **kwargs: (_ for _ in ()).throw(SMBConnectionClosed("down")))

    with pytest.raises(smb_module.SMBConnectionError):
        storage._check_connection()
    assert delete_calls["count"] == 1

    # 退避期内不再尝试重连
    clock["now"] = 110.0
    with pytest.raises(smb_module.SMBConnectionError):
        storage._check_connection()
    assert delete_calls["count"] == 1

    # 退避期满后再次尝试
    clock["now"] = 131.0
    with pytest.raises(smb_module.SMBConnectionError):
        storage._check_connection()
    assert delete_calls["count"] == 2


def test_stale_generation_error_does_not_clear_recovered_connection(monkeypatch):
    """
    旧代请求的迟到断线异常不能清除已经重建的新代连接。
    """
    storage = _make_smb()

    def stale_op():
        # 模拟并发请求已经重建并推进代数
        storage._connection_generation = 2
        storage._connected = True
        raise SMBConnectionClosed("late failure from gen 1")

    with pytest.raises(SMBConnectionClosed):
        storage._call_smb(stale_op, retry=False)

    assert storage._connected is True
    assert storage._connection_generation == 2


def test_smb_supports_rename_move_and_uses_server_side_rename(monkeypatch):
    """
    同共享 SMB 移动直接调用服务端 rename，不走本地下载上传。
    """
    storage = _make_smb()
    renamed: list[tuple[str, str]] = []
    monkeypatch.setattr(smb_module.smbclient, "rename", lambda src, dst: renamed.append((src, dst)))
    storage.copy = Mock(side_effect=AssertionError("同共享移动不应触发 copy"))
    storage.delete = Mock(side_effect=AssertionError("同共享移动不应触发 delete"))

    assert storage.supports_rename_move(Path("/downloads/a.mkv"), Path("/library/b.mkv")) is True
    fileitem = schemas.FileItem(storage="smb", type="file", path="/downloads/a.mkv", name="a.mkv")
    assert storage.move(fileitem, Path("/library"), "b.mkv") is True
    assert renamed == [(r"\\nas.local\media\downloads\a.mkv", r"\\nas.local\media\library\b.mkv")]

    storage._server_path = None
    assert storage.supports_rename_move(Path("/downloads/a.mkv"), Path("/library/b.mkv")) is False


def test_transhandler_same_share_smb_overwrite_backups_then_renames_then_cleans(monkeypatch):
    """
    同共享 SMB 覆盖移动应先备份旧目标再原生改名移动，成功后删除备份；移动失败时保留源和备份。
    """
    events: list[str] = []
    files: dict[str, schemas.FileItem] = {
        "/downloads/source.mkv": schemas.FileItem(
            storage="smb", type="file", path="/downloads/source.mkv", name="source.mkv", size=200
        ),
        "/library/Movie.2026.mkv": schemas.FileItem(
            storage="smb", type="file", path="/library/Movie.2026.mkv", name="Movie.2026.mkv", size=100
        ),
    }

    class _FakeSmbOper(StorageBase):
        schema = schemas.types.StorageSchema.SMB
        transtype = {"move": "移动", "copy": "复制"}
        fail_move = False

        def init_storage(self):
            pass

        def check(self) -> bool:
            return True

        def list(self, fileitem):
            return []

        def create_folder(self, fileitem, name):
            return None

        def get_folder(self, path: Path):
            return schemas.FileItem(storage="smb", type="dir", path=path.as_posix(), name=path.name)

        def get_item(self, path: Path):
            return files.get(path.as_posix())

        def detail(self, fileitem):
            return files.get(fileitem.path)

        def supports_rename_move(self, source_path: Path, target_path: Path) -> bool:
            return True

        def rename(self, fileitem, name: str) -> bool:
            events.append(f"rename:{fileitem.path}->{name}")
            old_path = Path(fileitem.path)
            new_path = old_path.parent / name
            item = files.pop(old_path.as_posix())
            files[new_path.as_posix()] = schemas.FileItem(
                storage="smb", type="file", path=new_path.as_posix(), name=name, size=item.size
            )
            return True

        def move(self, fileitem, path: Path, new_name: str) -> bool:
            if self.fail_move:
                events.append("move_failed")
                return False
            events.append(f"move:{fileitem.path}->{path / new_name}")
            item = files.pop(fileitem.path)
            dst = (path / new_name).as_posix()
            files[dst] = schemas.FileItem(
                storage="smb", type="file", path=dst, name=new_name, size=item.size
            )
            return True

        def delete(self, fileitem) -> bool:
            events.append(f"delete:{fileitem.path}")
            files.pop(fileitem.path, None)
            return True

        def download(self, fileitem, path=None):
            return None

        def upload(self, fileitem, path, new_name=None):
            return None

        def copy(self, fileitem, path, new_name):
            return False

        def link(self, fileitem, target_file):
            return False

        def softlink(self, fileitem, target_file):
            return False

        def usage(self):
            return None

    handler = TransHandler()
    oper = _FakeSmbOper()
    result = schemas.TransferInfo()
    source_item = files["/downloads/source.mkv"]

    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        new_item, err = handler._TransHandler__transfer_file(
            fileitem=source_item,
            meta=None,
            mediainfo=Mock(),
            source_oper=oper,
            target_oper=oper,
            target_storage="smb",
            target_file=Path("/library/Movie.2026.mkv"),
            transfer_type="move",
            result=result,
            over_flag=True,
        )

    assert err == ""
    assert new_item is not None
    assert new_item.path == "/library/Movie.2026.mkv"
    assert len(events) == 3
    assert events[0].startswith("rename:/library/Movie.2026.mkv->.Movie.2026.mkv.mp_overwrite_")
    assert events[1] == "move:/downloads/source.mkv->/library/Movie.2026.mkv"
    assert events[2].startswith("delete:/library/.Movie.2026.mkv.mp_overwrite_")
    assert list(files.keys()) == ["/library/Movie.2026.mkv"]

    # 模拟移动失败：应保留源文件与旧目标备份，不能提前删除旧目标
    events.clear()
    files.clear()
    files["/downloads/source2.mkv"] = schemas.FileItem(
        storage="smb", type="file", path="/downloads/source2.mkv", name="source2.mkv", size=200
    )
    files["/library/Movie2.2026.mkv"] = schemas.FileItem(
        storage="smb", type="file", path="/library/Movie2.2026.mkv", name="Movie2.2026.mkv", size=100
    )
    oper.fail_move = True
    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        new_item, err = handler._TransHandler__transfer_file(
            fileitem=files["/downloads/source2.mkv"],
            meta=None,
            mediainfo=Mock(),
            source_oper=oper,
            target_oper=oper,
            target_storage="smb",
            target_file=Path("/library/Movie2.2026.mkv"),
            transfer_type="move",
            result=schemas.TransferInfo(),
            over_flag=True,
        )

    assert new_item is None
    assert "失败" in err
    assert "/downloads/source2.mkv" in files
    assert any(path.startswith("/library/.Movie2.2026.mkv.mp_overwrite_") for path in files)
    assert not any(ev.startswith("delete:") for ev in events)

import importlib.util
import sys
import types
from enum import Enum
from pathlib import Path
from unittest.mock import call, MagicMock, patch

import pytest


from app.modules import _DownloaderBase as ProductionDownloaderBase


def _load_qbittorrent_modules():
    repo_root = Path(__file__).resolve().parents[1]

    app_module = types.ModuleType("app")
    app_module.__path__ = []
    core_module = types.ModuleType("app.core")
    core_module.__path__ = []
    utils_module = types.ModuleType("app.utils")
    utils_module.__path__ = []
    modules_module = types.ModuleType("app.modules")
    modules_module.__path__ = []
    qbittorrent_package_module = types.ModuleType("app.modules.qbittorrent")
    qbittorrent_package_module.__path__ = []
    log_module = types.ModuleType("app.log")
    cache_module = types.ModuleType("app.core.cache")
    config_module = types.ModuleType("app.core.config")
    metainfo_module = types.ModuleType("app.core.metainfo")
    schemas_module = types.ModuleType("app.schemas")
    schema_types_module = types.ModuleType("app.schemas.types")
    string_module = types.ModuleType("app.utils.string")
    torrentool_module = types.ModuleType("torrentool")
    torrentool_module.__path__ = []
    torrentool_torrent_module = types.ModuleType("torrentool.torrent")
    qbittorrentapi_module = types.ModuleType("qbittorrentapi")
    qbittorrentapi_client_module = types.ModuleType("qbittorrentapi.client")
    qbittorrentapi_transfer_module = types.ModuleType("qbittorrentapi.transfer")

    class _Logger:
        def info(self, *_args, **_kwargs):
            pass

        def warn(self, *_args, **_kwargs):
            pass

        def warning(self, *_args, **_kwargs):
            pass

        def error(self, *_args, **_kwargs):
            pass

    class _StringUtils:
        @staticmethod
        def get_domain_address(address, prefix=False):
            return address, 8080

        @staticmethod
        def is_magnet_link(value):
            if isinstance(value, bytes):
                return value.startswith(b"magnet:")
            return isinstance(value, str) and value.startswith("magnet:")

        @staticmethod
        def generate_random_str(_length):
            return "tmp-tag-01"

        @staticmethod
        def str_filesize(value):
            return str(value)

        @staticmethod
        def str_secends(value):
            return str(value)

    class _FileCache:
        def get(self, *_args, **_kwargs):
            return None

    class _MetaInfo:
        def __init__(self, name):
            self.name = name
            self.year = None
            self.season_episode = ""
            self.episode_list = []

    class _ModuleBase:
        pass

    class _DownloaderBase:
        _discard_failed_selection = staticmethod(ProductionDownloaderBase._discard_failed_selection)

        def __class_getitem__(cls, _item):
            return cls

    class _Torrent:
        @staticmethod
        def from_string(content):
            return types.SimpleNamespace(name="test", total_size=len(content))

    class _DownloaderTorrent:
        def __init__(self, **kwargs):
            self.__dict__.update(kwargs)

    class TorrentStatus(Enum):
        TRANSFER = "transfer"
        DOWNLOADING = "downloading"

    class TorrentQueryStatus(Enum):
        ALL = "all"
        TRANSFER = "transfer"
        DOWNLOADING = "downloading"
        COMPLETED = "completed"
        PAUSED = "paused"

    class DownloadTaskState(Enum):
        DOWNLOADING = "downloading"
        PAUSED = "paused"
        COMPLETED = "completed"

    class ModuleType(Enum):
        Downloader = "Downloader"

    class DownloaderType(Enum):
        Qbittorrent = "Qbittorrent"

    log_module.logger = _Logger()
    cache_module.FileCache = _FileCache
    config_module.settings = types.SimpleNamespace(
        TORRENT_TAG="moviepilot-tag",
        RMT_MEDIAEXT=[".mkv", ".mp4"],
    )
    metainfo_module.MetaInfo = _MetaInfo
    schemas_module.DownloaderInfo = object
    schemas_module.TransferTorrent = object
    schemas_module.DownloadingTorrent = object
    schemas_module.DownloaderTorrent = _DownloaderTorrent
    schema_types_module.TorrentStatus = TorrentStatus
    schema_types_module.TorrentQueryStatus = TorrentQueryStatus
    schema_types_module.DownloadTaskState = DownloadTaskState
    schema_types_module.ModuleType = ModuleType
    schema_types_module.DownloaderType = DownloaderType
    string_module.StringUtils = _StringUtils
    modules_module._ModuleBase = _ModuleBase
    modules_module._DownloaderBase = _DownloaderBase
    torrentool_torrent_module.Torrent = _Torrent
    qbittorrentapi_module.TorrentDictionary = dict
    qbittorrentapi_module.TorrentFilesList = list
    qbittorrentapi_module.LoginFailed = type("LoginFailed", (Exception,), {})
    qbittorrentapi_module.Forbidden403Error = type("Forbidden403Error", (Exception,), {})
    qbittorrentapi_module.Unauthorized401Error = type("Unauthorized401Error", (Exception,), {})
    qbittorrentapi_module.Client = object
    qbittorrentapi_client_module.Client = object
    qbittorrentapi_transfer_module.TransferInfoDictionary = dict

    app_module.core = core_module
    app_module.log = log_module
    app_module.modules = modules_module
    app_module.schemas = schemas_module
    app_module.utils = utils_module
    core_module.cache = cache_module
    core_module.config = config_module
    core_module.metainfo = metainfo_module
    utils_module.string = string_module
    schemas_module.types = schema_types_module
    modules_module.qbittorrent = qbittorrent_package_module
    torrentool_module.torrent = torrentool_torrent_module

    from app.helper.torrent import EpisodeSelection, select_torrent_files

    helper_module = types.ModuleType("app.helper")
    helper_torrent_module = types.ModuleType("app.helper.torrent")
    helper_torrent_module.EpisodeSelection = EpisodeSelection
    helper_torrent_module.select_torrent_files = select_torrent_files
    helper_module.torrent = helper_torrent_module
    app_module.helper = helper_module

    stub_modules = {
        "app": app_module,
        "app.core": core_module,
        "app.core.cache": cache_module,
        "app.core.config": config_module,
        "app.core.metainfo": metainfo_module,
        "app.helper": helper_module,
        "app.helper.torrent": helper_torrent_module,
        "app.log": log_module,
        "app.modules": modules_module,
        "app.modules.qbittorrent": qbittorrent_package_module,
        "app.schemas": schemas_module,
        "app.schemas.types": schema_types_module,
        "app.utils": utils_module,
        "app.utils.string": string_module,
        "qbittorrentapi": qbittorrentapi_module,
        "qbittorrentapi.client": qbittorrentapi_client_module,
        "qbittorrentapi.transfer": qbittorrentapi_transfer_module,
        "torrentool": torrentool_module,
        "torrentool.api": torrentool_torrent_module,
        "torrentool.torrent": torrentool_torrent_module,
    }

    for stub_module in stub_modules.values():
        stub_module._qbittorrent_test_stub = True

    qbittorrent_path = repo_root / "app" / "modules" / "qbittorrent" / "qbittorrent.py"
    qbittorrent_spec = importlib.util.spec_from_file_location(
        "app.modules.qbittorrent.qbittorrent",
        qbittorrent_path,
    )
    qbittorrent_module = importlib.util.module_from_spec(qbittorrent_spec)
    assert qbittorrent_spec and qbittorrent_spec.loader

    module_path = repo_root / "app" / "modules" / "qbittorrent" / "__init__.py"
    qbittorrent_module_spec = importlib.util.spec_from_file_location(
        "_test_qbittorrent_module",
        module_path,
    )
    module_package = importlib.util.module_from_spec(qbittorrent_module_spec)
    assert qbittorrent_module_spec and qbittorrent_module_spec.loader

    with patch.dict(sys.modules, stub_modules):
        sys.modules[qbittorrent_spec.name] = qbittorrent_module
        qbittorrent_spec.loader.exec_module(qbittorrent_module)
        qbittorrent_package_module.qbittorrent = qbittorrent_module
        qbittorrent_module_spec.loader.exec_module(module_package)

    return qbittorrent_module, module_package


qbittorrent_module, qbittorrent_package_module = _load_qbittorrent_modules()
Qbittorrent = qbittorrent_module.Qbittorrent
QbittorrentModule = qbittorrent_package_module.QbittorrentModule


def test_login_uses_api_key_header_without_auth_login():
    """API Key 登录时应透传原生 api_key 并跳过用户名密码登录，防止 403 回退 auth_log_in。"""
    fake_client = MagicMock()
    fake_client.app_version.return_value = "v5.2.0"

    with patch.object(qbittorrent_module.qbittorrentapi, "Client", return_value=fake_client) as client_cls:
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, apikey="secret-token")

    assert downloader.qbc is fake_client
    fake_client.auth_log_in.assert_not_called()
    fake_client.app_version.assert_called_once_with()
    assert client_cls.call_args.kwargs["api_key"] == "secret-token"
    assert "EXTRA_HEADERS" not in client_cls.call_args.kwargs


def test_login_enables_incomplete_file_suffix_by_default():
    """
    登录成功后默认开启未完成文件后缀，避免下载中的媒体文件被提前整理。
    """
    fake_client = MagicMock()
    fake_client.app_preferences.return_value = {"incomplete_files_ext": False}

    with patch.object(qbittorrent_module.qbittorrentapi, "Client", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    assert downloader.qbc is fake_client
    fake_client.app_set_preferences.assert_called_once_with({"incomplete_files_ext": True})


def test_login_disables_incomplete_file_suffix_when_configured():
    """
    用户关闭配置后应同步关闭 qBittorrent 未完成文件后缀偏好。
    """
    fake_client = MagicMock()
    fake_client.app_preferences.return_value = {"incomplete_files_ext": True}

    with patch.object(qbittorrent_module.qbittorrentapi, "Client", return_value=fake_client):
        downloader = Qbittorrent(
            host="http://127.0.0.1",
            port=8080,
            username="admin",
            password="adminadmin",
            incomplete_files_ext=False,
        )

    assert downloader.qbc is fake_client
    fake_client.app_set_preferences.assert_called_once_with({"incomplete_files_ext": False})


def test_login_skips_incomplete_file_suffix_when_already_matches():
    """
    远端未完成文件后缀状态已匹配配置时不重复写入全局偏好。
    """
    fake_client = MagicMock()
    fake_client.app_preferences.return_value = {"incomplete_files_ext": True}

    with patch.object(qbittorrent_module.qbittorrentapi, "Client", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    assert downloader.qbc is fake_client
    fake_client.app_set_preferences.assert_not_called()


def test_completed_status_includes_qbittorrent_finished_upload_states():
    """
    qBittorrent 按完成状态查询时应包含非下载中、非暂停的上传侧状态。
    """
    server = MagicMock()
    server.get_torrents.return_value = (
        [
            {
                "name": "QB Done",
                "content_path": "/downloads/QB Done",
                "hash": "hash-qb",
                "total_size": 1024,
                "completed": 1024,
                "progress": 1,
                "state": "stalledUP",
                "tags": "moviepilot-tag",
                "dlspeed": 0,
                "upspeed": 128,
            },
            {
                "name": "QB Downloading",
                "content_path": "/downloads/QB Downloading",
                "hash": "hash-downloading",
                "total_size": 2048,
                "completed": 1024,
                "progress": 0.5,
                "state": "queuedDL",
                "tags": "moviepilot-tag",
                "dlspeed": 64,
                "upspeed": 0,
            },
        ],
        False,
    )
    module = QbittorrentModule.__new__(QbittorrentModule)
    module.get_instances = MagicMock(return_value={"qb": server})
    module.normalize_return_path = MagicMock(side_effect=lambda path, _name: str(path))

    torrents = module.list_torrents(status="completed")

    assert [torrent.hash for torrent in torrents] == ["hash-qb"]
    assert torrents[0].state == "completed"
    server.get_torrents.assert_called_once_with(tags="moviepilot-tag")


def test_get_completed_torrents_includes_finished_stopped_tasks():
    """
    已完成但不再做种的 qBittorrent 任务仍应进入待整理列表。
    """
    fake_client = MagicMock()
    fake_client.torrents_info.return_value = [
        {
            "hash": "hash-stalled-up",
            "progress": 1,
            "amount_left": 0,
            "state": "stalledUP",
        },
        {
            "hash": "hash-stopped-up",
            "progress": 1,
            "amount_left": 0,
            "state": "stoppedUP",
        },
        {
            "hash": "hash-moving",
            "progress": 1,
            "amount_left": 0,
            "state": "moving",
        },
        {
            "hash": "hash-metadata",
            "progress": 0,
            "amount_left": 0,
            "state": "metaDL",
        },
        {
            "hash": "hash-download-left",
            "progress": 0.9,
            "amount_left": 1024,
            "state": "stalledDL",
        },
    ]

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    torrents = downloader.get_completed_torrents()

    assert [torrent["hash"] for torrent in torrents] == ["hash-stalled-up", "hash-stopped-up"]
    fake_client.torrents_info.assert_called_once_with(torrent_hashes=None, status_filter="completed")


def test_list_torrents_include_all_tags_removes_builtin_tag_filter():
    """
    显式扩大查询范围时，qBittorrent 查询应取消内置标签过滤。
    """
    server = MagicMock()
    server.get_torrents.return_value = (
        [
            {
                "name": "External Task",
                "content_path": "/downloads/External Task",
                "hash": "hash-external",
                "total_size": 1024,
                "completed": 1024,
                "progress": 1,
                "state": "stalledUP",
                "tags": "external",
                "dlspeed": 0,
                "upspeed": 0,
            }
        ],
        False,
    )
    module = QbittorrentModule.__new__(QbittorrentModule)
    module.get_instances = MagicMock(return_value={"qb": server})
    module.normalize_return_path = MagicMock(side_effect=lambda path, _name: str(path))

    torrents = module.list_torrents(include_all_tags=True)

    assert [torrent.hash for torrent in torrents] == ["hash-external"]
    server.get_torrents.assert_called_once_with(tags=None)


def test_add_torrent_accepts_structured_success_response():
    """新版 qBittorrent API 结构化成功响应应返回新增种子 ID。"""
    fake_client = MagicMock()
    fake_client.torrents_add.return_value = {
        "success_count": 1,
        "failure_count": 0,
        "pending_count": 0,
        "added_torrent_ids": ["abc123"],
    }

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    success, added_torrent_ids = downloader.add_torrent(content="https://example.com/test.torrent")
    assert success
    assert added_torrent_ids == ["abc123"]


def test_add_torrent_accepts_pending_success_response_without_ids():
    """新版 qBittorrent API 待处理成功响应没有 ID 时仍应视为添加成功。"""
    fake_client = MagicMock()
    fake_client.torrents_add.return_value = {
        "success_count": 0,
        "failure_count": 0,
        "pending_count": 1,
        "added_torrent_ids": [],
    }

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    success, added_torrent_ids = downloader.add_torrent(content="https://example.com/test.torrent")
    assert success
    assert added_torrent_ids == []


def test_add_torrent_uses_cookie_api_for_qbittorrent_52():
    """qBittorrent 5.2 对应 Web API 应通过 Cookie API 同步站点 Cookie。"""
    fake_client = MagicMock()
    fake_client.app_web_api_version.return_value = "2.11.3"
    fake_client.app_cookies.return_value = [
        {
            "domain": "old.example.com",
            "path": "/",
            "name": "old",
            "value": "cookie",
        }
    ]
    fake_client.torrents_add.return_value = "Ok."

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    success, added_torrent_ids = downloader.add_torrent(
        content="https://tracker.example.com/download?id=1",
        cookie="uid=1; passkey=abc",
    )
    assert success
    assert added_torrent_ids == []
    set_cookie_call = fake_client.app_set_cookies.call_args.kwargs["cookies"]
    assert {
        "domain": "tracker.example.com",
        "path": "/",
        "name": "uid",
        "value": "1",
    } in set_cookie_call
    assert {
        "domain": "tracker.example.com",
        "path": "/",
        "name": "passkey",
        "value": "abc",
    } in set_cookie_call
    assert fake_client.torrents_add.call_args.kwargs["cookie"] is None


def test_add_torrent_keeps_legacy_cookie_param_for_old_webapi():
    """旧版 qBittorrent Web API 不支持 Cookie API 时保留添加种子 Cookie 参数。"""
    fake_client = MagicMock()
    fake_client.app_web_api_version.return_value = "2.11.2"
    fake_client.torrents_add.return_value = "Ok."

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    success, added_torrent_ids = downloader.add_torrent(
        content="https://tracker.example.com/download?id=1",
        cookie="uid=1",
    )
    assert success
    assert added_torrent_ids == []
    fake_client.app_set_cookies.assert_not_called()
    assert fake_client.torrents_add.call_args.kwargs["cookie"] == "uid=1"


def _build_module(server):
    """构造仅包含下载所需方法的 QbittorrentModule 测试实例。"""
    module = QbittorrentModule.__new__(QbittorrentModule)
    module.get_instance = MagicMock(return_value=server)
    module.normalize_path = MagicMock(side_effect=lambda path, _downloader: path)
    module.get_default_config_name = MagicMock(return_value="default-qb")
    return module


def test_download_prefers_added_torrent_ids_before_tag_lookup():
    """添加任务响应包含种子 ID 时应优先使用响应值。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, ["abc123"])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    result = module.download(
        content="magnet:?xt=urn:btih:123",
        download_dir=Path("/downloads"),
        cookie="",
        downloader="qb",
    )

    assert result == ("qb", "abc123", "Original", "添加下载成功")
    fake_server.delete_torrents_tag.assert_called_once_with("abc123", "tmp-tag-01")
    fake_server.get_torrent_id_by_tag.assert_not_called()
    assert fake_server.add_torrent.call_args.kwargs["tag"] == ["tmp-tag-01", "moviepilot-tag"]
    assert fake_server.mock_calls.index(
        call.delete_torrents_tag("abc123", "tmp-tag-01")
    ) < fake_server.mock_calls.index(call.get_content_layout())


def test_download_falls_back_to_tag_lookup_when_added_ids_missing():
    """添加任务响应缺少种子 ID 时应回退到临时标签查询。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.get_torrent_id_by_tag.return_value = "def456"
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    result = module.download(
        content="magnet:?xt=urn:btih:456",
        download_dir=Path("/downloads"),
        cookie="",
        downloader="qb",
    )

    assert result == ("qb", "def456", "Original", "添加下载成功")
    fake_server.delete_torrents_tag.assert_not_called()
    fake_server.get_torrent_id_by_tag.assert_called_once_with(tags="tmp-tag-01")


def test_download_removes_temporary_tag_from_existing_torrent():
    """重复添加任务时应从已存在的种子中删除本次临时标签。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (False, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.get_torrents.return_value = ([{
        "name": "test",
        "total_size": len(b"torrent-content"),
        "hash": "existing123",
        "tags": None,
    }], None)

    module = _build_module(fake_server)
    result = module.download(
        content=b"torrent-content",
        download_dir=Path("/downloads"),
        cookie="",
        downloader="qb",
    )

    assert result == ("qb", "existing123", "Original", "下载任务已存在")
    fake_server.delete_torrents_tag.assert_called_once_with(None, "tmp-tag-01")
    assert fake_server.mock_calls.index(
        call.delete_torrents_tag(None, "tmp-tag-01")
    ) < fake_server.mock_calls.index(call.get_content_layout())


def test_delete_torrents_tag_uses_supported_qbittorrent_api_arguments():
    """全局删除标签无需种子 Hash，也无需先从任务单独移除。"""
    fake_client = MagicMock()
    downloader = Qbittorrent.__new__(Qbittorrent)
    downloader.qbc = fake_client

    assert downloader.delete_torrents_tag("abc123", "tmp-tag-01")
    fake_client.torrents_remove_tags.assert_not_called()
    fake_client.torrents_delete_tags.assert_called_once_with(tags="tmp-tag-01")


@pytest.mark.parametrize("content", [b"torrent-content", "magnet:?xt=urn:btih:123"])
@pytest.mark.parametrize("query_result", [
    ([], False),
    ([{"name": "unrelated", "hash": "other123", "total_size": 1}], False),
    ([], True),
])
def test_download_cleans_temporary_tag_after_add_failure(content, query_result):
    """添加失败后，无论查询为空、未匹配或连接异常，都应清除本次临时标签。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (False, [])
    fake_server.get_torrents.return_value = ([dict(item) for item in query_result[0]], query_result[1])

    result = _build_module(fake_server).download(
        content=content, download_dir=Path("/downloads"), cookie="", downloader="qb",
    )

    assert result[:3] == (None, None, None)
    fake_server.delete_torrents_tag.assert_called_once_with(None, "tmp-tag-01")


@pytest.mark.parametrize("outcome", ["added-id", "lookup", "timeout", "rejected", "query-error"])
@pytest.mark.parametrize("label", [None, "custom-tag"])
def test_download_removes_only_its_temporary_tag(outcome, label):
    """下载各出口都应清除临时标签，保留业务、自定义及其他任务的标签。"""
    permanent_tags = {"moviepilot-tag", "custom-tag", "已整理", "bYy97mXkDx"}
    global_tags = set(permanent_tags)
    torrent_tags = set(permanent_tags)
    fake_client = MagicMock()

    def add_torrent(**kwargs):
        global_tags.update(kwargs["tags"])
        if outcome != "rejected":
            torrent_tags.update(kwargs["tags"])
        if outcome == "added-id":
            return {"added_torrent_ids": ["abc123"]}
        return "Fails." if outcome == "rejected" else "Ok."

    def get_torrents(**_kwargs):
        if outcome == "query-error":
            raise ConnectionError("查询暂时失败")
        if outcome in {"timeout", "rejected"}:
            return []
        return [{"hash": "abc123", "tags": ", ".join(torrent_tags)}]

    def remove_tags(*, torrent_hashes, tags):
        assert torrent_hashes == "abc123"
        torrent_tags.discard(tags)

    def delete_tags(*, tags):
        # qBittorrent 的全局删除接口同时移除任务上的标签。
        global_tags.discard(tags)
        torrent_tags.discard(tags)

    fake_client.torrents_add.side_effect = add_torrent
    fake_client.torrents_info.side_effect = get_torrents
    fake_client.torrents_remove_tags.side_effect = remove_tags
    fake_client.torrents_delete_tags.side_effect = delete_tags
    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080)
    with patch.object(qbittorrent_module.time, "sleep"), \
            patch.object(downloader, "get_content_layout", return_value="Original"):
        result = _build_module(downloader).download(
            content=b"torrent-content", download_dir=Path("/downloads"),
            cookie="", downloader="qb", label=label,
        )

    if outcome in {"added-id", "lookup"}:
        assert result == ("qb", "abc123", "Original", "添加下载成功")
    else:
        assert result[:3] == (None, None, None)
    assert global_tags == permanent_tags
    assert torrent_tags == permanent_tags


def test_tag_lookup_cleans_temporary_tag_when_interrupted():
    """等待任务信息意外中断时也应执行临时标签清理。"""
    downloader = Qbittorrent.__new__(Qbittorrent)
    downloader.qbc = MagicMock()

    with patch.object(qbittorrent_module.time, "sleep", side_effect=RuntimeError("查询中断")):
        with pytest.raises(RuntimeError, match="查询中断"):
            downloader.get_torrent_id_by_tag("tmp-tag-01")

    downloader.qbc.torrents_delete_tags.assert_called_once_with(tags="tmp-tag-01")


def test_delete_torrents_tag_does_not_depend_on_task_removal():
    """任务移除接口失败不应阻止全局标签清理。"""
    downloader = Qbittorrent.__new__(Qbittorrent)
    downloader.qbc = MagicMock()
    downloader.qbc.torrents_remove_tags.side_effect = ConnectionError("任务已不存在")

    assert downloader.delete_torrents_tag("missing123", "tmp-tag-01")
    downloader.qbc.torrents_delete_tags.assert_called_once_with(tags="tmp-tag-01")


@pytest.mark.parametrize("failure_count", [1, 2, 3])
def test_delete_torrents_tag_retries_transient_errors_with_a_limit(failure_count):
    """瞬时失败应重试，持续失败应有界退出并返回失败。"""
    downloader = Qbittorrent.__new__(Qbittorrent)
    downloader.qbc = MagicMock()
    downloader.qbc.torrents_delete_tags.side_effect = [ConnectionError("临时不可用")] * failure_count + [None]

    with patch.object(qbittorrent_module.time, "sleep"):
        result = downloader.delete_torrents_tag(None, "tmp-tag-01")

    assert result is (failure_count < 3)
    assert downloader.qbc.torrents_delete_tags.call_count == min(failure_count + 1, 3)


def test_tag_lookup_ignores_torrents_without_tags():
    """列表中的空标签不应中断查找刚添加的任务。"""
    downloader = Qbittorrent.__new__(Qbittorrent)
    downloader.qbc = MagicMock()
    downloader.qbc.torrents_info.return_value = [
        {"hash": "untagged", "tags": None},
        {"hash": "abc123", "tags": "moviepilot-tag, tmp-tag-01"},
    ]

    torrents, error = downloader.get_torrents(tags="tmp-tag-01")

    assert not error
    assert [torrent["hash"] for torrent in torrents] == ["abc123"]


def test_get_files_retries_until_qbittorrent_files_available():
    """qBittorrent 添加任务后文件列表短暂未就绪时应重试。"""
    torrent_files = [{"id": 12, "name": "Show.S01E12.mkv"}]
    fake_client = MagicMock()
    fake_client.torrents_files.side_effect = [
        Exception("Torrent hash(es): abc123"),
        torrent_files,
    ]

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    with patch.object(qbittorrent_module.time, "sleep") as sleep:
        result = downloader.get_files("abc123", retry=2, interval=1)

    assert result == torrent_files
    assert fake_client.torrents_files.call_count == 2
    fake_client.torrents_files.assert_called_with(torrent_hash="abc123")
    sleep.assert_called_once_with(1)


def test_download_episode_selection_retries_file_list_after_add():
    """按集选择下载时应等待 qBittorrent 刚添加的任务文件列表。"""

    class _EpisodeMetaInfo:
        """测试用集数识别对象。"""

        def __init__(self, name):
            self.episode_list = [12] if "E12" in name else [1]

    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, ["abc123"])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.get_files.return_value = [
        {"id": 1, "name": "Show.S01E01.mkv"},
        {"id": 12, "name": "Show.S01E12.mkv"},
    ]
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    with patch.object(qbittorrent_package_module, "MetaInfo", _EpisodeMetaInfo):
        result = module.download(
            content=b"torrent-content",
            download_dir=Path("/downloads"),
            cookie="",
            episodes={12},
            downloader="qb",
        )

    assert result == ("qb", "abc123", "Original", "添加下载成功，已选择集数：[12]")
    fake_server.get_files.assert_called_once_with("abc123", retry=5, interval=1)
    fake_server.set_files.assert_called_once_with(torrent_hash="abc123", file_ids=[1], priority=0)
    fake_server.start_torrents.assert_called_once_with("abc123")


def test_set_speed_limit_allows_single_direction_limit():
    """
    设置全局限速时允许只传一个方向，未传方向按不限速处理。
    """
    fake_client = MagicMock()

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(host="http://127.0.0.1", port=8080, username="admin", password="adminadmin")

    assert downloader.set_speed_limit(download_limit=1024)
    assert fake_client.transfer.download_limit == 1024 * 1024
    assert fake_client.transfer.upload_limit == 0


def test_torrents_set_force_start_returns_boolean_status():
    """torrents_set_force_start 应按客户端状态与 API 调用结果返回明确的布尔值。"""
    fake_client = MagicMock()

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        disabled = Qbittorrent(
            host="http://127.0.0.1",
            port=8080,
            username="admin",
            password="adminadmin",
            force_resume=False,
        )
        enabled = Qbittorrent(
            host="http://127.0.0.1",
            port=8080,
            username="admin",
            password="adminadmin",
            force_resume=True,
        )

    assert disabled.torrents_set_force_start("hash-1") is False
    fake_client.torrents_set_force_start.assert_not_called()

    assert enabled.torrents_set_force_start("hash-1") is True
    fake_client.torrents_set_force_start.assert_called_once_with(enable=True, torrent_hashes="hash-1")

    fake_client.torrents_set_force_start.side_effect = RuntimeError("qb api error")
    assert enabled.torrents_set_force_start("hash-2") is False

    enabled.qbc = None
    assert enabled.torrents_set_force_start("hash-3") is False


def test_download_episode_selection_with_real_force_start_succeeds():
    """真实 Qbittorrent 实例开启 force_resume 时，选集后强制启动成功不应被误判失败或移除任务。"""

    class _EpisodeMetaInfo:
        """测试用集数识别对象。"""

        def __init__(self, name):
            self.episode_list = [6] if "E06" in name else [5]

    fake_client = MagicMock()
    fake_client.torrents_files.return_value = [
        {"id": 0, "name": "Show.S01E05.mkv"},
        {"id": 1, "name": "Show.S01E06.mkv"},
    ]

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(
            host="http://127.0.0.1",
            port=8080,
            username="admin",
            password="adminadmin",
            force_resume=True,
        )

    downloader.add_torrent = MagicMock(return_value=(True, ["hash-ok"]))
    downloader.get_content_layout = MagicMock(return_value="Original")
    downloader.delete_torrents = MagicMock(return_value=True)
    downloader.stop_torrents = MagicMock(return_value=True)

    module = _build_module(downloader)
    with patch.object(qbittorrent_package_module, "MetaInfo", _EpisodeMetaInfo):
        result = module.download(
            content=b"torrent-content",
            download_dir=Path("/downloads"),
            cookie="",
            episodes={6},
            downloader="qb",
        )

    assert result == ("qb", "hash-ok", "Original", "添加下载成功，已选择集数：[6]")
    fake_client.torrents_file_priority.assert_called_once_with(torrent_hash="hash-ok", file_ids=[0], priority=0)
    fake_client.torrents_set_force_start.assert_called_once_with(enable=True, torrent_hashes="hash-ok")
    downloader.stop_torrents.assert_not_called()
    downloader.delete_torrents.assert_not_called()


def test_download_episode_selection_with_real_force_start_error_stops_and_discards():
    """真实 Qbittorrent 实例开启 force_resume 且强制启动抛异常时，应暂停并移除新增任务（保留文件）。"""

    class _EpisodeMetaInfo:
        """测试用集数识别对象。"""

        def __init__(self, name):
            self.episode_list = [6] if "E06" in name else [5]

    fake_client = MagicMock()
    fake_client.torrents_files.return_value = [
        {"id": 0, "name": "Show.S01E05.mkv"},
        {"id": 1, "name": "Show.S01E06.mkv"},
    ]
    fake_client.torrents_set_force_start.side_effect = RuntimeError("force start failed")

    with patch.object(Qbittorrent, "_Qbittorrent__login_qbittorrent", return_value=fake_client):
        downloader = Qbittorrent(
            host="http://127.0.0.1",
            port=8080,
            username="admin",
            password="adminadmin",
            force_resume=True,
        )

    downloader.add_torrent = MagicMock(return_value=(True, ["hash-err"]))
    downloader.get_content_layout = MagicMock(return_value="Original")
    downloader.delete_torrents = MagicMock(return_value=True)
    downloader.stop_torrents = MagicMock(return_value=True)

    module = _build_module(downloader)
    with patch.object(qbittorrent_package_module, "MetaInfo", _EpisodeMetaInfo):
        result = module.download(
            content=b"torrent-content",
            download_dir=Path("/downloads"),
            cookie="",
            episodes={6},
            downloader="qb",
        )

    assert result is not None
    assert result[0] is None
    assert result[1] is None
    assert "启动任务未确认" in result[3]
    fake_client.torrents_set_force_start.assert_called_once_with(enable=True, torrent_hashes="hash-err")
    downloader.stop_torrents.assert_called_once_with("hash-err")
    downloader.delete_torrents.assert_called_once_with(delete_file=False, ids="hash-err")


def test_download_torrent_file_with_info_hash_skips_temp_tag_and_uses_expected_hash():
    """种子文件自带 info_hash 时不生成随机临时标签，added_torrent_ids 为空时直接使用预知 Hash。"""
    expected_hash = "abcdef0123456789abcdef0123456789abcdef01"
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    torrent_with_hash = types.SimpleNamespace(
        name="Show.S01",
        total_size=1024,
        info_hash=f"  {expected_hash.upper()}  ",
    )
    with patch.object(qbittorrent_package_module.Torrent, "from_string", return_value=torrent_with_hash):
        result = module.download(
            content=b"torrent-bytes",
            download_dir=Path("/downloads"),
            cookie="",
            downloader="qb",
        )

    assert result == ("qb", expected_hash, "Original", "添加下载成功")
    assert fake_server.add_torrent.call_args.kwargs["tag"] == ["moviepilot-tag"]
    fake_server.get_torrent_id_by_tag.assert_not_called()
    fake_server.delete_torrents_tag.assert_not_called()


def test_download_episode_selection_with_info_hash_skips_temp_tag_when_added_ids_empty():
    """种子文件自带 info_hash 且 added_torrent_ids 为空时，选集下载直接用预知 Hash 拉取文件列表。"""

    class _EpisodeMetaInfo:
        """测试用集数识别对象。"""

        def __init__(self, name):
            self.episode_list = [12] if "E12" in name else [1]

    expected_hash = "1234567890abcdef1234567890abcdef12345678"
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.get_files.return_value = [
        {"id": 1, "name": "Show.S01E01.mkv"},
        {"id": 12, "name": "Show.S01E12.mkv"},
    ]
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    torrent_with_hash = types.SimpleNamespace(
        name="Show.S01",
        total_size=2048,
        info_hash=expected_hash,
    )
    with patch.object(qbittorrent_package_module.Torrent, "from_string", return_value=torrent_with_hash), \
            patch.object(qbittorrent_package_module, "MetaInfo", _EpisodeMetaInfo):
        result = module.download(
            content=b"torrent-bytes",
            download_dir=Path("/downloads"),
            cookie="",
            episodes={12},
            downloader="qb",
        )

    assert result == ("qb", expected_hash, "Original", "添加下载成功，已选择集数：[12]")
    assert fake_server.add_torrent.call_args.kwargs["tag"] == ["moviepilot-tag"]
    fake_server.get_torrent_id_by_tag.assert_not_called()
    fake_server.delete_torrents_tag.assert_not_called()
    fake_server.get_files.assert_called_once_with(expected_hash, retry=5, interval=1)
    fake_server.set_files.assert_called_once_with(torrent_hash=expected_hash, file_ids=[1], priority=0)
    fake_server.start_torrents.assert_called_once_with(expected_hash)


@pytest.mark.parametrize(
    ("magnet", "expected_hash"),
    [
        (
            "magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF01&dn=Test",
            "abcdef0123456789abcdef0123456789abcdef01",
        ),
        (
            b"magnet:?dn=Test&xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
            "0123456789abcdef0123456789abcdef01234567",
        ),
        (
            "magnet:?xt=urn:btih:VPU66AJFIVP66AJFIVP66AJFIVP66AJF&dn=Base32",
            "abe9ef0125455fef0125455fef0125455fef0125",
        ),
        (
            b"magnet:?xt=urn:btih:vpu66ajfivp66ajfivp66ajfivp66ajf",
            "abe9ef0125455fef0125455fef0125455fef0125",
        ),
        (
            "magnet:?xt=urn:btmh:1220FEDCBA9876543210FEDCBA9876543210FEDCBA9876543210FEDCBA9876543210&dn=V2",
            "fedcba9876543210fedcba9876543210fedcba98",
        ),
    ],
)
def test_download_magnet_links_skip_temp_tag_and_extract_expected_hash(magnet, expected_hash):
    """40 位 hex、32 位 Base32 与 v2 btmh 磁力链接应直接解析 Hash 且不生成随机临时标签。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    result = module.download(
        content=magnet,
        download_dir=Path("/downloads"),
        cookie="",
        label=" custom-a , custom-b ",
        downloader="qb",
    )

    assert result == ("qb", expected_hash, "Original", "添加下载成功")
    assert fake_server.add_torrent.call_args.kwargs["tag"] == ["custom-a", "custom-b", "moviepilot-tag"]
    fake_server.get_torrent_id_by_tag.assert_not_called()
    fake_server.delete_torrents_tag.assert_not_called()


def test_download_expected_hash_with_no_tags_passes_none():
    """无自定义标签且未配置内置标签、同时可预知 Hash 时，应传 None 且不生成临时标签。"""
    expected_hash = "abcdef0123456789abcdef0123456789abcdef01"
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    with patch.object(qbittorrent_package_module.settings, "TORRENT_TAG", ""):
        result = module.download(
            content=f"magnet:?xt=urn:btih:{expected_hash}",
            download_dir=Path("/downloads"),
            cookie="",
            downloader="qb",
        )

    assert result == ("qb", expected_hash, "Original", "添加下载成功")
    assert fake_server.add_torrent.call_args.kwargs["tag"] is None
    fake_server.get_torrent_id_by_tag.assert_not_called()
    fake_server.delete_torrents_tag.assert_not_called()


def test_download_unknown_hash_falls_back_to_temp_tag_and_cleans_up():
    """无法预知 Hash 时应回退使用临时标签，并在完成后清理。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, ["fallback-id"])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False

    module = _build_module(fake_server)
    result = module.download(
        content="magnet:?dn=missing-xt",
        download_dir=Path("/downloads"),
        cookie="",
        downloader="qb",
    )

    assert result == ("qb", "fallback-id", "Original", "添加下载成功")
    assert fake_server.add_torrent.call_args.kwargs["tag"] == ["tmp-tag-01", "moviepilot-tag"]
    fake_server.delete_torrents_tag.assert_called_once_with("fallback-id", "tmp-tag-01")
    fake_server.get_torrent_id_by_tag.assert_not_called()


@pytest.mark.parametrize("force_resume", [False, True])
def test_download_existing_torrent_appends_new_episodes_without_disabling_existing(force_resume):
    """已有整季包追加新集数时应仅启用未下载目标文件并启动任务，不关闭旧集数文件。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (False, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = force_resume
    fake_server.set_files.return_value = True
    fake_server.start_torrents.return_value = True
    fake_server.torrents_set_force_start.return_value = True
    fake_server.get_torrents.return_value = ([{
        "name": "test",
        "total_size": len(b"torrent-content"),
        "hash": "existing-pack-hash",
        "tags": "moviepilot-tag, 已整理",
    }], False)
    fake_server.get_files.return_value = [
        {"id": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"id": 1, "name": "Show.S01E02.mkv", "priority": 1},
        {"id": 2, "name": "Show.S01E03.mkv", "priority": 0},
        {"id": 3, "name": "Show.S01E04.mkv", "priority": 0},
    ]

    module = _build_module(fake_server)
    result = module.download(
        content=b"torrent-content",
        download_dir=Path("/downloads"),
        cookie="",
        episodes={3},
        downloader="qb",
    )

    assert result == ("qb", "existing-pack-hash", "Original", "下载任务已存在，已追加选择集数：[3]")
    fake_server.set_files.assert_called_once_with(
        torrent_hash="existing-pack-hash", file_ids=[2], priority=1
    )
    if force_resume:
        fake_server.torrents_set_force_start.assert_called_once_with("existing-pack-hash")
        fake_server.start_torrents.assert_not_called()
    else:
        fake_server.start_torrents.assert_called_once_with("existing-pack-hash")
        fake_server.torrents_set_force_start.assert_not_called()
    fake_server.remove_torrents_tag.assert_called_once_with(
        ids="existing-pack-hash", tag=["已整理"]
    )
    fake_server.stop_torrents.assert_not_called()
    fake_server.delete_torrents.assert_not_called()


def test_download_existing_torrent_returned_ok_by_add_appends_without_disabling_existing():
    """qBittorrent add_torrent 对已有选集任务返回成功时，应识别跳过文件并严格追加选集。"""
    expected_hash = "abcdef0123456789abcdef0123456789abcdef01"
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (True, [expected_hash])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False
    fake_server.set_files.return_value = True
    fake_server.start_torrents.return_value = True
    fake_server.get_files.return_value = [
        {"index": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"index": 1, "name": "Show.S01E02.mkv", "priority": 1},
        {"index": 2, "name": "Show.S01E03.mkv", "priority": 0},
    ]

    module = _build_module(fake_server)
    result = module.download(
        content=f"magnet:?xt=urn:btih:{expected_hash}",
        download_dir=Path("/downloads"),
        cookie="",
        episodes={3},
        downloader="qb",
    )

    assert result == ("qb", expected_hash, "Original", "下载任务已存在，已追加选择集数：[3]")
    fake_server.set_files.assert_called_once_with(
        torrent_hash=expected_hash, file_ids=[2], priority=1
    )
    fake_server.start_torrents.assert_called_once_with(expected_hash)
    fake_server.delete_torrents.assert_not_called()


def test_download_existing_torrent_already_enabled_episodes_keeps_compat():
    """已有任务中目标集文件本就已启用下载时，不重复改优先级也不强制重启任务。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (False, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.get_torrents.return_value = ([{
        "name": "test",
        "total_size": len(b"torrent-content"),
        "hash": "existing-enabled",
        "tags": "moviepilot-tag",
    }], False)
    fake_server.get_files.return_value = [
        {"id": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"id": 1, "name": "Show.S01E02.mkv", "priority": 1},
        {"id": 2, "name": "Show.S01E03.mkv", "priority": 0},
    ]

    module = _build_module(fake_server)
    result = module.download(
        content=b"torrent-content",
        download_dir=Path("/downloads"),
        cookie="",
        episodes={1, 2},
        downloader="qb",
    )

    assert result == ("qb", "existing-enabled", "Original", "下载任务已存在")
    fake_server.set_files.assert_not_called()
    fake_server.start_torrents.assert_not_called()
    fake_server.torrents_set_force_start.assert_not_called()
    fake_server.delete_torrents.assert_not_called()


def test_download_existing_torrent_append_failures_return_error_without_deleting():
    """已有任务追加选集在目标集缺失、优先级设置失败或启动失败时应报错且不删任务。"""
    fake_server = MagicMock()
    fake_server.add_torrent.return_value = (False, [])
    fake_server.get_content_layout.return_value = "Original"
    fake_server.is_force_resume.return_value = False
    existing_list = ([{
        "name": "test",
        "total_size": len(b"torrent-content"),
        "hash": "existing-err",
        "tags": "moviepilot-tag, 已整理",
    }], False)
    module = _build_module(fake_server)

    # 1. 目标集缺失
    fake_server.get_torrents.return_value = ([dict(existing_list[0][0])], False)
    fake_server.get_files.return_value = [
        {"id": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"id": 1, "name": "Show.S01E02.mkv", "priority": 0},
    ]
    res_missing = module.download(
        content=b"torrent-content",
        download_dir=Path("/downloads"),
        cookie="",
        episodes={9},
        downloader="qb",
    )
    assert res_missing[:3] == (None, None, None)
    assert "未找到目标集数" in res_missing[3]
    fake_server.remove_torrents_tag.assert_not_called()
    fake_server.delete_torrents.assert_not_called()

    # 2. 优先级设置失败
    fake_server.get_torrents.return_value = ([dict(existing_list[0][0])], False)
    fake_server.get_files.return_value = [
        {"id": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"id": 1, "name": "Show.S01E02.mkv", "priority": 0},
    ]
    fake_server.set_files.return_value = False
    res_set_fail = module.download(
        content=b"torrent-content",
        download_dir=Path("/downloads"),
        cookie="",
        episodes={2},
        downloader="qb",
    )
    assert res_set_fail[:3] == (None, None, None)
    assert "文件优先级设置未确认" in res_set_fail[3]
    fake_server.start_torrents.assert_not_called()
    fake_server.delete_torrents.assert_not_called()

    # 3. 启动任务失败
    fake_server.get_torrents.return_value = ([dict(existing_list[0][0])], False)
    fake_server.get_files.return_value = [
        {"id": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"id": 1, "name": "Show.S01E02.mkv", "priority": 0},
    ]
    fake_server.set_files.return_value = True
    fake_server.start_torrents.return_value = False
    res_start_fail = module.download(
        content=b"torrent-content",
        download_dir=Path("/downloads"),
        cookie="",
        episodes={2},
        downloader="qb",
    )
    assert res_start_fail[:3] == (None, None, None)
    assert "启动任务未确认" in res_start_fail[3]
    fake_server.stop_torrents.assert_not_called()
    fake_server.delete_torrents.assert_not_called()

"""上游高价值缺陷移植回归测试：TrimeMedia 外网图片 Cookie、手动整理重复目录防呆与订阅巡检异常隔离。"""

from contextlib import contextmanager
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock

import pytest

from app.chain.download import DownloadChain
from app.chain.subscribe import SubscribeChain
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo
from app.modules.filemanager import FileManagerModule
from app.modules.filemanager.transhandler import TransHandler
from app.modules.trimemedia.trimemedia import TrimeMedia
from app.schemas import DownloaderTorrent, FileItem, TransferDirectoryConf
from app.schemas.types import MediaType


# ----------------------------------------------------------------------
# 1. TrimeMedia (飞牛影视) 外网 play_host 同源图片 Cookie 校验 (#7687)
# ----------------------------------------------------------------------


def _build_trimemedia(host: str, playhost: str | None = None, access_code: str | None = None) -> TrimeMedia:
    """构造仅填充鉴权与地址字段的 TrimeMedia 实例，跳过真实登录请求。"""
    client = object.__new__(TrimeMedia)
    client._api = SimpleNamespace(
        host=host,
        token="fn-secret-token",
        cookies={"fn_access": "code-ok"},
    )
    client._playhost = playhost
    client._access_code = access_code
    client.is_authenticated = lambda: True  # type: ignore[method-assign]
    return client


def test_trimemedia_get_image_cookies_allows_host_and_playhost_same_origin():
    """飞牛影视图片代理应同时为严格同源的内网 host 与外网 play_host 返回鉴权 Cookies。"""
    client = _build_trimemedia(
        host="http://192.168.1.10:5666",
        playhost="https://fnos.example.com:8443",
        access_code="1234",
    )

    inner_cookies = client.get_image_cookies("http://192.168.1.10:5666/api/v1/sys/img/poster.webp")
    outer_cookies = client.get_image_cookies("https://fnos.example.com:8443/api/v1/sys/img/poster.webp?w=256")

    assert inner_cookies == {"Trim-MC-token": "fn-secret-token", "fn_access": "code-ok"}
    assert outer_cookies == {"Trim-MC-token": "fn-secret-token", "fn_access": "code-ok"}


@pytest.mark.parametrize("bad_url", [
    "http://fnos.example.com:8443/api/v1/sys/img/poster.webp",       # 协议不匹配
    "https://fnos.example.com:9443/api/v1/sys/img/poster.webp",      # 端口不匹配
    "https://evil.fnos.example.com:8443/api/v1/sys/img/poster.webp", # 子域伪造
    "https://user:pass@fnos.example.com:8443/api/v1/sys/img/a.webp", # 带 userinfo
    "https://other.example.org/api/v1/sys/img/poster.webp",          # 无关外域
    "",
])
def test_trimemedia_get_image_cookies_rejects_cross_origin_urls(bad_url: str):
    """跨协议、跨端口、子域伪造或带 userinfo 的图片地址必须拒绝泄露 Trim-MC-token。"""
    client = _build_trimemedia(
        host="http://192.168.1.10:5666",
        playhost="https://fnos.example.com:8443",
    )
    assert client.get_image_cookies(bad_url) is None


# ----------------------------------------------------------------------
# 2. 手动整理显式 target_path 与重命名模板目录重复嵌套防呆 (#7765)
# ----------------------------------------------------------------------


@pytest.mark.parametrize("explicit_dir,expected_overlap", [
    ("/media/国漫/吞噬星空 (2020)/Season 1", "吞噬星空 (2020)/Season 1"),
    ("/media/国漫/吞噬星空 (2020)/Season 01", "吞噬星空 (2020)/Season 1"),
    ("/media/国漫/吞噬星空 (2020)", "吞噬星空 (2020)"),
])
@pytest.mark.parametrize("preview", [True, False])
def test_manual_transfer_rejects_nested_tv_target_path(
    monkeypatch,
    tmp_path: Path,
    explicit_dir: str,
    expected_overlap: str,
    preview: bool,
):
    """手动整理显式 target_path 已含剧名或季目录时，预览与执行阶段均应明确拒绝避免重复嵌套。"""
    src_file = tmp_path / "Swallowed.Star.S01E236.2020.2160p.WEB-DL.mkv"
    src_file.write_bytes(b"video")

    monkeypatch.setattr(
        "app.modules.filemanager.transhandler.settings.TV_RENAME_FORMAT",
        "{{title}} ({{year}})/Season {{season}}/{{title}} - {{season_episode}}{{fileExt}}",
    )
    monkeypatch.setattr(
        "app.modules.filemanager.transhandler.settings.MOVIE_RENAME_FORMAT",
        "{{title}} ({{year}})/{{title}} ({{year}}){{fileExt}}",
    )

    source_oper = MagicMock()
    target_oper = MagicMock()
    fileitem = FileItem(
        storage="local",
        type="file",
        path=src_file.as_posix(),
        name=src_file.name,
        basename=src_file.stem,
        extension="mkv",
        size=5,
    )
    meta = MetaInfo(src_file.name)
    mediainfo = MediaInfo(title="吞噬星空", year="2020", type=MediaType.TV, tmdb_id=114695, category="国漫")

    module = FileManagerModule()
    result = module.transfer(
        fileitem=fileitem,
        meta=meta,
        mediainfo=mediainfo,
        target_storage="local",
        target_path=Path(explicit_dir),
        transfer_type="move",
        source_oper=source_oper,
        target_oper=target_oper,
        preview=preview,
        library_category_folder=False,
    )

    assert result.success is False
    assert expected_overlap in (result.message or "")
    assert "媒体库根目录" in (result.message or "")
    target_oper.get_folder.assert_not_called()
    target_oper.move.assert_not_called()


def test_manual_transfer_allows_library_root_and_rejects_nested_movie_dir(monkeypatch, tmp_path: Path):
    """传入媒体库根目录可正常预览；电影显式目标路径已含片名目录时应被拦截。"""
    src_file = tmp_path / "Dune.Part.Two.2024.2160p.WEB-DL.mkv"
    src_file.write_bytes(b"video")

    monkeypatch.setattr(
        "app.modules.filemanager.transhandler.settings.MOVIE_RENAME_FORMAT",
        "{{title}} ({{year}})/{{title}} ({{year}}){{fileExt}}",
    )

    fileitem = FileItem(
        storage="local",
        type="file",
        path=src_file.as_posix(),
        name=src_file.name,
        basename=src_file.stem,
        extension="mkv",
        size=5,
    )
    meta = MetaInfo(src_file.name)
    mediainfo = MediaInfo(title="沙丘2", year="2024", type=MediaType.MOVIE, tmdb_id=693134)

    module = FileManagerModule()
    ok_res = module.transfer(
        fileitem=fileitem,
        meta=meta,
        mediainfo=mediainfo,
        target_storage="local",
        target_path=Path("/media/电影"),
        transfer_type="move",
        source_oper=MagicMock(),
        target_oper=MagicMock(),
        preview=True,
    )
    assert ok_res.success is True
    assert ok_res.target_item is not None
    assert ok_res.target_item.path.endswith("/media/电影/沙丘2 (2024)/沙丘2 (2024).mkv")

    dup_res = module.transfer(
        fileitem=fileitem,
        meta=meta,
        mediainfo=mediainfo,
        target_storage="local",
        target_path=Path("/media/电影/沙丘2 (2024)"),
        transfer_type="move",
        source_oper=MagicMock(),
        target_oper=MagicMock(),
        preview=True,
    )
    assert dup_res.success is False
    assert "沙丘2 (2024)" in (dup_res.message or "")


def test_detect_nested_target_overlap_catches_raw_explicit_path_with_category_suffix():
    """显式目标路径叠加分类子目录后，仍应根据原始显式路径检测重复层级。"""
    overlap = TransHandler._detect_nested_target_overlap(
        target_path=Path("/media/国漫/吞噬星空 (2020)/Season 1/国漫"),
        relative_dirs=("吞噬星空 (2020)", "Season 1"),
        explicit_target_path=Path("/media/国漫/吞噬星空 (2020)/Season 1"),
    )
    assert overlap == (Path("/media/国漫/吞噬星空 (2020)/Season 1"), "吞噬星空 (2020)/Season 1")


def test_manual_transfer_rejects_nested_bluray_directory_target(monkeypatch, tmp_path: Path):
    """蓝光原盘目录手动整理时，显式 target_path 已含剧名或季目录同样必须拦截。"""
    src_dir = tmp_path / "Swallowed.Star.S01.2020.BDMV"
    src_dir.mkdir()

    monkeypatch.setattr(
        "app.modules.filemanager.transhandler.settings.TV_RENAME_FORMAT",
        "{{title}} ({{year}})/Season {{season}}/{{title}} - {{season_episode}}{{fileExt}}",
    )

    fileitem = FileItem(
        storage="local",
        type="dir",
        path=src_dir.as_posix(),
        name=src_dir.name,
        basename=src_dir.name,
    )
    meta = MetaInfo("Swallowed.Star.S01.2020.BDMV")
    mediainfo = MediaInfo(title="吞噬星空", year="2020", type=MediaType.TV, tmdb_id=114695)

    module = FileManagerModule()
    result = module.transfer(
        fileitem=fileitem,
        meta=meta,
        mediainfo=mediainfo,
        target_storage="local",
        target_path=Path("/media/国漫/吞噬星空 (2020)/Season 1"),
        transfer_type="move",
        source_oper=MagicMock(),
        target_oper=MagicMock(),
        preview=True,
        library_category_folder=False,
    )

    assert result.success is False
    assert "吞噬星空 (2020)/Season 1" in (result.message or "")


def test_configured_target_directory_is_not_blocked_by_explicit_nesting_guard(monkeypatch, tmp_path: Path):
    """已匹配媒体库目录配置（target_directory）时，沿用目录配置路径合同不触发显式路径拦截。"""
    src_file = tmp_path / "Dune.Part.Two.2024.2160p.WEB-DL.mkv"
    src_file.write_bytes(b"video")

    monkeypatch.setattr(
        "app.modules.filemanager.transhandler.settings.MOVIE_RENAME_FORMAT",
        "{{title}} ({{year}})/{{title}} ({{year}}){{fileExt}}",
    )

    fileitem = FileItem(
        storage="local",
        type="file",
        path=src_file.as_posix(),
        name=src_file.name,
        basename=src_file.stem,
        extension="mkv",
        size=5,
    )
    meta = MetaInfo(src_file.name)
    mediainfo = MediaInfo(title="沙丘2", year="2024", type=MediaType.MOVIE, tmdb_id=693134)
    target_dir = TransferDirectoryConf(
        name="电影库",
        library_storage="local",
        library_path="/media/电影/沙丘2 (2024)",
        transfer_type="move",
        renaming=True,
        scraping=False,
        notify=False,
        overwrite_mode="never",
    )

    module = FileManagerModule()
    result = module.transfer(
        fileitem=fileitem,
        meta=meta,
        mediainfo=mediainfo,
        target_directory=target_dir,
        source_oper=MagicMock(),
        target_oper=MagicMock(),
        preview=True,
    )
    assert result.success is True


def test_manual_transfer_checks_nested_overlap_after_plugin_rename(monkeypatch, tmp_path: Path):
    """插件改写重命名路径后，防目录嵌套校验应基于插件改写后的实际相对路径生效。"""
    src_file = tmp_path / "Dune.Part.Two.2024.2160p.WEB-DL.mkv"
    src_file.write_bytes(b"video")

    monkeypatch.setattr(
        "app.modules.filemanager.transhandler.settings.MOVIE_RENAME_FORMAT",
        "{{title}} ({{year}})/{{title}} ({{year}}){{fileExt}}",
    )
    monkeypatch.setattr(
        TransHandler,
        "get_rename_path",
        lambda self, path, **_kw: Path(path) / "自定义片名 (2024)" / "自定义片名 (2024).mkv",
    )

    fileitem = FileItem(
        storage="local",
        type="file",
        path=src_file.as_posix(),
        name=src_file.name,
        basename=src_file.stem,
        extension="mkv",
        size=5,
    )
    meta = MetaInfo(src_file.name)
    mediainfo = MediaInfo(title="沙丘2", year="2024", type=MediaType.MOVIE, tmdb_id=693134)

    module = FileManagerModule()
    result = module.transfer(
        fileitem=fileitem,
        meta=meta,
        mediainfo=mediainfo,
        target_storage="local",
        target_path=Path("/media/电影/自定义片名 (2024)"),
        transfer_type="move",
        source_oper=MagicMock(),
        target_oper=MagicMock(),
        preview=True,
    )
    assert result.success is False
    assert "自定义片名 (2024)" in (result.message or "")


# ----------------------------------------------------------------------
# 4. 下载列表隐藏内部任务标识标签 (#7789)
# ----------------------------------------------------------------------


def test_downloading_hides_internal_task_reference_tags(monkeypatch):
    """下载列表应隐藏 mp-task-<32hex> 内部标识标签、原序保留用户标签，且不调用下载器改签操作。"""
    ref_lower = "mp-task-0123456789abcdef0123456789abcdef"
    ref_upper = "mp-task-ABCDEF0123456789ABCDEF0123456789"
    raw_torrents = [
        DownloaderTorrent(
            hash="h1",
            downloader="qb",
            tags=f"moviepilot, {ref_lower}, 动画, {ref_upper}",
        ),
        DownloaderTorrent(
            hash="h2",
            downloader="qb",
            tags=ref_lower,
        ),
        DownloaderTorrent(
            hash="h3",
            downloader="qb",
            tags=f"mp-task-short, {ref_lower}-extra, my-{ref_lower}, moviepilot",
        ),
        DownloaderTorrent(
            hash="h4",
            downloader="qb",
            tags=None,
        ),
    ]

    chain = object.__new__(DownloadChain)
    set_tag_mock = MagicMock()
    monkeypatch.setattr(chain, "list_torrents", lambda **_kw: raw_torrents)
    monkeypatch.setattr(chain, "_attach_download_history", lambda _torrents: None)
    monkeypatch.setattr(chain, "set_torrents_tag", set_tag_mock)

    visible = chain.downloading(name="qb")

    assert [item.tags for item in visible] == [
        "moviepilot, 动画",
        "",
        f"mp-task-short, {ref_lower}-extra, my-{ref_lower}, moviepilot",
        None,
    ]
    set_tag_mock.assert_not_called()


# ----------------------------------------------------------------------
# 3. 订阅元数据巡检 _check_subscribes 单条异常隔离 (#7744)
# ----------------------------------------------------------------------


def test_check_subscribes_isolates_single_item_exception_and_finishes_batch(monkeypatch):
    """单条订阅在巡检期间抛未预期异常时，应记录日志并跳过，继续更新后续订阅至 100%。"""
    sub1 = SimpleNamespace(
        id=1, name="剧集一", year="2026", type=MediaType.TV.value, state="R",
        tmdbid=101, doubanid=None, bangumiid=None, anilistid=None,
        media_source=None, media_id=None, season=1, episode_group=None,
        manual_total_episode=0, total_episode=10, lack_episode=2,
        best_version=0, version_rules=None, version_progress=None,
    )
    sub2 = SimpleNamespace(
        id=2, name="异常剧集二", year="2026", type=MediaType.TV.value, state="R",
        tmdbid=102, doubanid=None, bangumiid=None, anilistid=None,
        media_source=None, media_id=None, season=1, episode_group=None,
        manual_total_episode=0, total_episode=10, lack_episode=2,
        best_version=0, version_rules=None, version_progress=None,
    )
    sub3 = SimpleNamespace(
        id=3, name="剧集三", year="2026", type=MediaType.TV.value, state="R",
        tmdbid=103, doubanid=None, bangumiid=None, anilistid=None,
        media_source=None, media_id=None, season=1, episode_group=None,
        manual_total_episode=0, total_episode=10, lack_episode=2,
        best_version=0, version_rules=None, version_progress=None,
    )

    updated_ids: list[int] = []
    progress_events: list[float] = []

    class _FakeSubscribeOper:
        def list(self):
            return [sub1, sub2, sub3]

        def update(self, sid, _data):
            updated_ids.append(sid)

    chain = object.__new__(SubscribeChain)

    @contextmanager
    def _fake_lock(_sid):
        yield True

    def _fake_recognize(*, meta=None, mtype=None, **kwargs):
        if kwargs.get("tmdbid") == 102:
            raise RuntimeError("模拟远端识别或状态冲突异常")
        return MediaInfo(title=meta.name, year="2026", type=MediaType.TV, tmdb_id=kwargs.get("tmdbid"))

    monkeypatch.setattr("app.chain.subscribe.SubscribeOper", lambda *_a, **_kw: _FakeSubscribeOper())
    monkeypatch.setattr(chain, "subscribe_lock", _fake_lock)
    monkeypatch.setattr(chain, "recognize_media", _fake_recognize)
    monkeypatch.setattr(chain, "_reload_subscribe_for_write", lambda _oper, sub: sub)

    error_logs: list[str] = []
    monkeypatch.setattr("app.chain.subscribe.logger.error", lambda msg: error_logs.append(str(msg)))

    chain._check_subscribes(progress_callback=lambda value=0, **_kw: progress_events.append(value))

    assert updated_ids == [1, 3]
    assert progress_events[-1] == 100
    assert any("异常剧集二" in msg and "ID=2" in msg for msg in error_logs)

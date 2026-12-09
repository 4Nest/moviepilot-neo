from pathlib import Path
from types import SimpleNamespace
from typing import Optional
from unittest.mock import MagicMock

import pytest

import app.chain.download as download_module
from app.chain.download import DownloadChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.schemas import DownloaderConf, DownloaderTorrent, NotExistMediaInfo, TransferDirectoryConf
from app.schemas.types import MediaType


@pytest.fixture(autouse=True)
def _mock_tmdb_supplement(monkeypatch):
    """隔离下载用例中的 TMDB 辅助识别外部边界。"""

    class _NoopMediaChain:
        """保持原媒体对象不变的 TMDB 辅助识别替身。"""

        @staticmethod
        def supplement_tmdb_info(media, _meta):
            """返回原媒体对象。"""
            return media

    monkeypatch.setattr(download_module, "MediaChain", _NoopMediaChain)


class _FakeDownloadHistoryOper:
    """
    避免单元测试写入真实下载历史，只验证下载链路的控制流。
    """

    def add(self, **_kwargs):
        pass

    def add_files(self, _files):
        pass


class _FakeTorrentHelper:
    """
    避免解析真实种子内容，让测试聚焦下载成功后的后台处理。
    """

    def get_fileinfo_from_torrent_content(self, _torrent_content):
        return "", []


def _download_dirs():
    """
    构造下载成功路径测试使用的允许下载目录配置。
    """
    return [
        TransferDirectoryConf(
            name="本地下载",
            priority=1,
            storage="local",
            download_path="/downloads",
        ),
    ]


def _bt_download_context(site_public: Optional[bool]) -> Context:
    """构造指定站点公开属性的下载上下文。"""
    return Context(
        meta_info=MetaInfo("Demo Movie 2024"),
        media_info=MediaInfo(
            type=MediaType.MOVIE,
            title="Demo Movie",
            year="2024",
            tmdb_id=1,
            genre_ids=[18],
        ),
        torrent_info=TorrentInfo(
            title="Demo Movie 2024",
            enclosure="https://example.com/demo.torrent",
            site_name="BtSite",
            site_public=site_public,
        ),
    )


def _patch_bt_download_env(monkeypatch):
    """隔离下载目录与下载器配置,聚焦下载器选择逻辑。"""
    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: _download_dirs(),
    )
    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_dir",
        lambda _self, _media, include_unsorted=True: _download_dirs()[0],
    )
    monkeypatch.setattr(download_module, "DownloadHistoryOper", _FakeDownloadHistoryOper)
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeTorrentHelper)
    monkeypatch.setattr(
        download_module.ServiceConfigHelper,
        "get_downloader_configs",
        staticmethod(lambda: [
            DownloaderConf(name="qb-pt", type="qbittorrent", enabled=True, default=True),
            DownloaderConf(name="qb-bt", type="qbittorrent", enabled=True, bt_default=True,
                           bt_save_path="/media/Raw/AnimeBT"),
        ]),
    )


def _bt_download_chain():
    """构造最小可用的下载链测试实例。"""
    chain = DownloadChain.__new__(DownloadChain)
    chain.download = MagicMock(return_value=("qb-bt", "hash123", "Original", "添加下载成功"))
    chain.eventmanager = MagicMock()
    chain.eventmanager.send_event.return_value = None
    chain.post_message = MagicMock()
    return chain


def test_download_single_uses_bt_default_downloader_for_public_site(monkeypatch):
    """BT(公开)站点资源未指定下载器时,应回退到配置的 BT 默认下载器。"""
    _patch_bt_download_env(monkeypatch)
    chain = _bt_download_chain()

    result = chain.download_single(
        context=_bt_download_context(site_public=True),
        torrent_content=b"torrent-content",
        save_path="/downloads",
        username="tester",
    )

    assert result == "hash123"
    assert chain.download.call_args.kwargs["downloader"] == "qb-bt"


def test_download_single_bt_default_downloader_respects_priority(monkeypatch):
    """显式与站点级下载器优先于 BT 默认;非 BT 站点不应用 BT 默认。"""
    _patch_bt_download_env(monkeypatch)
    chain = _bt_download_chain()

    site_context = _bt_download_context(site_public=True)
    site_context.torrent_info.site_downloader = "site-dl"
    chain.download_single(
        context=site_context,
        torrent_content=b"torrent-content",
        save_path="/downloads",
        username="tester",
    )
    assert chain.download.call_args.kwargs["downloader"] == "site-dl"

    chain.download_single(
        context=_bt_download_context(site_public=True),
        torrent_content=b"torrent-content",
        save_path="/downloads",
        username="tester",
        downloader="explicit-dl",
    )
    assert chain.download.call_args.kwargs["downloader"] == "explicit-dl"

    chain.download_single(
        context=_bt_download_context(site_public=False),
        torrent_content=b"torrent-content",
        save_path="/downloads",
        username="tester",
    )
    assert chain.download.call_args.kwargs["downloader"] is None


def test_download_single_uses_bt_save_path_for_public_site(monkeypatch):
    """BT(公开)站点资源未指定保存路径时,应使用 BT 默认下载器配置的下载路径。"""
    _patch_bt_download_env(monkeypatch)
    chain = _bt_download_chain()

    result = chain.download_single(
        context=_bt_download_context(site_public=True),
        torrent_content=b"torrent-content",
        username="tester",
    )

    assert result == "hash123"
    assert chain.download.call_args.kwargs["downloader"] == "qb-bt"
    assert chain.download.call_args.kwargs["download_dir"] == Path("/media/Raw/AnimeBT")


def test_download_single_bt_save_path_respects_explicit_save_path(monkeypatch):
    """显式保存路径优先于 BT 默认下载路径;非 BT 站点不应用 BT 路径。"""
    _patch_bt_download_env(monkeypatch)
    chain = _bt_download_chain()

    chain.download_single(
        context=_bt_download_context(site_public=True),
        torrent_content=b"torrent-content",
        save_path="/downloads",
        username="tester",
    )
    assert chain.download.call_args.kwargs["download_dir"] == Path("/downloads")

    chain.download_single(
        context=_bt_download_context(site_public=False),
        torrent_content=b"torrent-content",
        username="tester",
    )
    assert chain.download.call_args.kwargs["download_dir"] == Path("/downloads")

def test_download_single_supplements_category_before_download_event(monkeypatch):
    """下载事件和目录选择前应已有 TMDB 分类，同时保留原识别源身份。"""
    captured = {}

    class _FakeMediaChain:
        """模拟 TMDB 辅助识别并记录调用。"""

        @staticmethod
        def supplement_tmdb_info(media, _meta):
            """给原媒体对象补充下载分类。"""
            media.tmdb_id = 12345
            media.category = "日本动画"
            return media

    def cancel_download(_event_type, event_data):
        """捕获下载事件后取消，避免进入真实下载流程。"""
        captured["event_data"] = event_data
        event_data.cancel = True
        return SimpleNamespace(event_data=event_data)

    monkeypatch.setattr(download_module, "MediaChain", _FakeMediaChain)
    monkeypatch.setattr(download_module.eventmanager, "send_event", cancel_download)
    media = MediaInfo(
        source="bangumi",
        media_id="40000",
        bangumi_id=40000,
        type=MediaType.TV,
        title="测试动画",
    )
    context = Context(
        meta_info=MetaInfo("测试动画 S01"),
        media_info=media,
        torrent_info=TorrentInfo(title="测试动画 S01"),
    )

    result = DownloadChain.__new__(DownloadChain).download_single(
        context=context,
        torrent_content="magnet:?xt=urn:btih:test",
        return_detail=True,
    )

    assert result == (None, "下载被事件取消")
    assert captured["event_data"].options["media_category"] == "日本动画"
    assert context.media_info.source == "bangumi"
    assert context.media_info.media_id == "40000"
    assert context.media_info.tmdb_id == 12345


def test_download_single_persists_custom_words_snapshot(monkeypatch):
    """下载成功登记历史时，应把传入的订阅识别词原样存入快照，供整理时原样复现识别。"""
    captured = {}

    class _CapturingDownloadHistoryOper:
        """捕获写入下载历史的字段，验证识别词快照确实落库。"""

        def add(self, **kwargs):
            """捕获下载历史字段。"""
            captured.update(kwargs)

        def add_files(self, _files):
            """忽略与当前断言无关的下载文件记录。"""
            pass

    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: _download_dirs(),
    )
    monkeypatch.setattr(download_module, "DownloadHistoryOper", _CapturingDownloadHistoryOper)
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeTorrentHelper)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download = MagicMock(return_value=("qb", "hash123", "Original", "添加下载成功"))
    chain.eventmanager = MagicMock()
    chain.eventmanager.send_event.return_value = None
    chain.post_message = MagicMock()

    context = Context(
        meta_info=MetaInfo("Demo Show 2024"),
        media_info=MediaInfo(
            type=MediaType.TV,
            title="Demo Show",
            year="2024",
            tmdb_id=1,
            genre_ids=[18],
            poster_path="https://images.example.com/original/poster.jpg",
            backdrop_path="https://images.example.com/original/backdrop.jpg",
        ),
        torrent_info=TorrentInfo(
            title="Demo Show 2024",
            enclosure="https://example.com/demo.torrent",
            site_cookie="uid=1",
            site_name="TestSite",
        ),
    )

    custom_words = "S04 => S01\n第 <> 集 >> EP+66"
    result = chain.download_single(
        context=context,
        torrent_content=b"torrent-content",
        save_path="/downloads",
        username="tester",
        custom_words=custom_words,
    )

    assert result == "hash123"
    assert captured["custom_words"] == custom_words
    assert captured["poster"] == "https://images.example.com/w500/poster.jpg"
    assert captured["image"] == "https://images.example.com/w500/backdrop.jpg"


class _FakeBatchTorrentHelper:
    """
    为批量下载测试提供稳定排序和种子文件集数解析。
    """

    episodes = []

    def sort_torrents(self, contexts):
        """
        保持测试输入顺序，避免依赖真实站点优先级配置。
        """
        return contexts

    def sort_group_torrents(self, contexts):
        """
        模拟真实提前控重行为，回归时会丢掉同一媒体季集的后续候选。
        """
        results = []
        added = set()
        for context in contexts:
            media = context.media_info
            meta = context.meta_info
            if media.type == MediaType.TV:
                media_name = f"{media.title_year}{meta.season_episode}"
            else:
                media_name = media.title_year
            if media_name in added:
                continue
            added.add(media_name)
            results.append(context)
        return results

    def get_torrent_episodes(self, _files, custom_words=None, episode_selection=None):
        """
        接受临时识别词与冻结季集依据，并返回预设剧集编号的副本。
        """
        _ = (custom_words, episode_selection)
        return list(self.episodes)


def _build_tv_context(episode_list=None):
    """
    构造标题未显式标集数的单季电视剧候选。
    """
    episodes = episode_list or []
    meta = SimpleNamespace(
        season_list=[1],
        season_episode="S01E01",
        episode_list=episodes,
        title="Test Show",
        org_string="Test Show S01 2160p",
        set_episodes=lambda begin, end: None,
    )

    def set_episode_list(parsed_episodes):
        """记录种子文件解析出的真实离散集号。"""
        meta.episode_list = sorted(set(parsed_episodes))

    meta.set_episode_list = set_episode_list
    return SimpleNamespace(
        media_info=SimpleNamespace(
            type=MediaType.TV,
            title_year="Test Show (2026)",
            tmdb_id=1,
            douban_id=None,
            bangumi_id=None,
            anilist_id=None,
        ),
        meta_info=meta,
        torrent_info=SimpleNamespace(title="Test Show S01 2160p", description=None, site_name="TestSite"),
        allowed_episodes=None,
        confirmed_full_coverage=False,
    )


def test_batch_download_rejects_complete_coverage_when_files_do_not_cover_target(monkeypatch):
    """
    完整覆盖要求不能让 1-13 这种局部包冒充 1-143 的目标范围。
    """
    _FakeBatchTorrentHelper.episodes = list(range(1, 14))
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context()
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=143,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == []
    assert lefts == no_exists
    assert context.confirmed_full_coverage is False
    chain.download_single.assert_not_called()


def test_batch_download_preserves_special_season_zero(monkeypatch):
    """特别季整季需求必须以季 0 匹配候选，不能回退成第 1 季。"""
    _FakeBatchTorrentHelper.episodes = list(range(1, 7))
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context()
    context.meta_info.season_list = [0]
    context.meta_info.season_episode = "S00"
    context.meta_info.org_string = "Test Show S00 2160p"
    context.torrent_info.title = "Test Show S00 2160p"
    no_exists = {
        1: {
            0: NotExistMediaInfo(
                season=0,
                episodes=[],
                total_episode=6,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == [context]
    assert lefts == {}
    chain.download_single.assert_called_once()


def test_batch_download_rejects_complete_coverage_when_only_missing_episodes_match(monkeypatch):
    """
    完整覆盖要求目标范围全集，不能只覆盖当前缺口集。
    """
    _FakeBatchTorrentHelper.episodes = [4, 5]
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context()
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[4, 5],
                total_episode=5,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == []
    assert lefts == no_exists
    assert context.confirmed_full_coverage is False
    chain.download_single.assert_not_called()


def test_batch_download_tries_next_episode_candidate_when_first_download_fails(monkeypatch):
    """
    同一季集的首个候选下载失败时，应继续尝试排序后的下一个候选资源。
    """
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_single = MagicMock(side_effect=[None, "hash"])

    first_context = _build_tv_context(episode_list=[1])
    first_context.torrent_info.title = "Test Show S01E01 First"
    second_context = _build_tv_context(episode_list=[1])
    second_context.torrent_info.title = "Test Show S01E01 Second"
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[1],
                total_episode=1,
                start_episode=1,
            )
        }
    }

    downloads, lefts = chain.batch_download(
        contexts=[first_context, second_context],
        no_exists=no_exists,
    )

    assert downloads == [second_context]
    assert lefts == {}
    assert chain.download_single.call_count == 2
    assert chain.download_single.call_args_list[0].args[0] is first_context
    assert chain.download_single.call_args_list[1].args[0] is second_context


def test_batch_download_does_not_download_duplicate_movie_after_success(monkeypatch):
    """
    电影保留失败重试能力，但同一影片成功一次后不应继续添加后续候选。
    """
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_single = MagicMock(return_value="hash")

    first_context = SimpleNamespace(
        media_info=SimpleNamespace(type=MediaType.MOVIE, title_year="Demo Movie (2026)"),
        meta_info=SimpleNamespace(season_episode=""),
        torrent_info=SimpleNamespace(title="Demo Movie First"),
    )
    second_context = SimpleNamespace(
        media_info=SimpleNamespace(type=MediaType.MOVIE, title_year="Demo Movie (2026)"),
        meta_info=SimpleNamespace(season_episode=""),
        torrent_info=SimpleNamespace(title="Demo Movie Second"),
    )

    downloads, lefts = chain.batch_download(contexts=[first_context, second_context])

    assert downloads == [first_context]
    assert lefts is None
    chain.download_single.assert_called_once()
    assert chain.download_single.call_args.args[0] is first_context


def test_batch_download_threads_custom_words_to_download_single(monkeypatch):
    """订阅识别词须经 batch_download 透传到 download_single，作为整理快照随下载存档。"""
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_single = MagicMock(return_value="hash")

    context = SimpleNamespace(
        media_info=SimpleNamespace(type=MediaType.MOVIE, title_year="Demo Movie (2026)"),
        meta_info=SimpleNamespace(season_episode=""),
        torrent_info=SimpleNamespace(title="Demo Movie"),
    )

    custom_words = "S04 => S01\n第 <> 集 >> EP+66"
    downloads, _lefts = chain.batch_download(contexts=[context], custom_words=custom_words)

    assert downloads == [context]
    chain.download_single.assert_called_once()
    assert chain.download_single.call_args.kwargs["custom_words"] == custom_words


def test_download_single_records_failure_cooldown_when_downloader_rejects(monkeypatch):
    """
    下载器拒绝种子且没有返回 hash 时，应记录资源级失败冷却。
    """
    captured = {}

    class _CapturingDownloadFailureOper:
        """
        捕获下载失败冷却记录，避免测试写入数据库。
        """

        def record_failure(self, **kwargs: object) -> SimpleNamespace:
            """
            保存写入字段供断言使用。
            """
            captured.update(kwargs)
            return SimpleNamespace(id=1)

    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: _download_dirs(),
    )
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeTorrentHelper)
    monkeypatch.setattr(download_module, "DownloadFailureOper", _CapturingDownloadFailureOper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    error_msg = "添加种子任务失败：无法读取种子文件"
    chain.download = MagicMock(return_value=("qb", None, "Original", error_msg))
    chain.post_message = MagicMock()

    context = Context(
        meta_info=MetaInfo("Demo Movie 2026"),
        media_info=MediaInfo(
            type=MediaType.MOVIE,
            title="Demo Movie",
            year="2026",
            tmdb_id=1,
            genre_ids=[18],
        ),
        torrent_info=TorrentInfo(
            site=12,
            site_name="AGSVPT",
            title="Demo Movie 2026 1080p",
            enclosure="https://example.com/download.php?id=484660",
            size=1024,
        ),
    )

    download_id, returned_error = chain.download_single(
        context=context,
        torrent_content=b"torrent-content",
        save_path="/downloads",
        source="Subscribe|{}",
        return_detail=True,
    )

    assert download_id is None
    assert returned_error == error_msg
    assert captured["fingerprint"] == DownloadChain._build_download_failure_fingerprint(context)
    assert captured["torrent_id"] == "example.com:id=484660"
    assert captured["site"] == 12
    assert captured["error_message"] == error_msg
    assert captured["next_retry_at"] > captured["now_time"]


def test_download_failure_fingerprint_distinguishes_special_season_zero():
    """失败冷却指纹应区分特别季与未指定季，避免错误共享冷却状态。"""
    def build_context(season):
        return SimpleNamespace(
            media_info=SimpleNamespace(
                type=MediaType.TV,
                title="Demo Show",
                year="2026",
                tmdb_id=1,
                season=None,
            ),
            meta_info=SimpleNamespace(season=season, episode=None, episode_list=[]),
            torrent_info=SimpleNamespace(
                site=12,
                title="Demo Show Specials",
                torrent_id="484660",
            ),
        )

    special_fingerprint = DownloadChain._build_download_failure_fingerprint(build_context(0))
    unspecified_fingerprint = DownloadChain._build_download_failure_fingerprint(build_context(None))

    assert special_fingerprint
    assert unspecified_fingerprint
    assert special_fingerprint != unspecified_fingerprint


def test_batch_download_skips_failed_subscription_resource_and_tries_next(monkeypatch):
    """
    订阅自动下载应跳过冷却中的失败资源，但继续尝试同媒体的后续候选。
    """
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    first_context = SimpleNamespace(
        media_info=SimpleNamespace(
            type=MediaType.MOVIE,
            title="Demo Movie",
            year="2026",
            title_year="Demo Movie (2026)",
            tmdb_id=1,
            douban_id=None,
        ),
        meta_info=SimpleNamespace(season=None, episode=None, episode_list=[], season_episode=""),
        torrent_info=SimpleNamespace(
            site=12,
            site_name="AGSVPT",
            title="Demo Movie Bad",
            torrent_id="484660",
            size=1024,
        ),
    )
    second_context = SimpleNamespace(
        media_info=SimpleNamespace(
            type=MediaType.MOVIE,
            title="Demo Movie",
            year="2026",
            title_year="Demo Movie (2026)",
            tmdb_id=1,
            douban_id=None,
        ),
        meta_info=SimpleNamespace(season=None, episode=None, episode_list=[], season_episode=""),
        torrent_info=SimpleNamespace(
            site=13,
            site_name="OtherSite",
            title="Demo Movie Good",
            torrent_id="999999",
            size=2048,
        ),
    )
    failed_fingerprint = DownloadChain._build_download_failure_fingerprint(first_context)

    class _ActiveDownloadFailureOper:
        """
        返回第一个候选的活跃失败冷却记录。
        """

        def get_active_by_fingerprints(self, fingerprints: list[str], now_time: str) -> dict:
            """
            模拟数据库批量查询活跃失败记录。
            """
            assert now_time
            assert failed_fingerprint in fingerprints
            return {failed_fingerprint: SimpleNamespace(fingerprint=failed_fingerprint)}

    monkeypatch.setattr(download_module, "DownloadFailureOper", _ActiveDownloadFailureOper)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_single = MagicMock(return_value="hash")

    downloads, lefts = chain.batch_download(
        contexts=[first_context, second_context],
        source="Subscribe|{}",
    )

    assert downloads == [second_context]
    assert lefts is None
    chain.download_single.assert_called_once()
    assert chain.download_single.call_args.args[0] is second_context


def test_batch_download_accepts_complete_coverage_when_files_cover_target_range(monkeypatch):
    """
    自定义起始集场景按目标范围覆盖判断，100-143 可满足 start=100、total=143。
    """
    _FakeBatchTorrentHelper.episodes = list(range(100, 144))
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context()
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=143,
                start_episode=100,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == [context]
    assert lefts == {}
    assert context.confirmed_full_coverage is True
    chain.download_single.assert_called_once()


def test_batch_download_rejects_complete_coverage_when_files_have_same_count_but_wrong_range(monkeypatch):
    """
    完整覆盖按目标集号集合判断，不能让同数量的偏移局部包通过。
    """
    _FakeBatchTorrentHelper.episodes = list(range(1, 45))
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context()
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=143,
                start_episode=100,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == []
    assert lefts == no_exists
    assert context.confirmed_full_coverage is False
    chain.download_single.assert_not_called()


def test_batch_download_accepts_complete_coverage_when_title_episodes_cover_target(monkeypatch):
    """
    显式标出完整范围的候选也可满足完整覆盖任务。
    """
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock()
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context(episode_list=list(range(1, 144)))
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=143,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == [context]
    assert lefts == {}
    assert context.confirmed_full_coverage is True
    chain.download_torrent.assert_not_called()
    chain.download_single.assert_called_once()


def test_batch_download_rejects_complete_coverage_when_title_episodes_are_partial(monkeypatch):
    """
    显式标出局部范围的候选不能满足完整覆盖任务。
    """
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock()
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context(episode_list=list(range(1, 14)))
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=143,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == []
    assert lefts == no_exists
    assert context.confirmed_full_coverage is False
    chain.download_torrent.assert_not_called()
    chain.download_single.assert_not_called()


def test_batch_download_complete_coverage_ignores_allowed_episode_narrowing(monkeypatch):
    """
    完整覆盖任务不能因候选允许集裁剪而把局部包误判为覆盖目标范围。
    """
    _FakeBatchTorrentHelper.episodes = []
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock()
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context(episode_list=[1, 2])
    context.allowed_episodes = {1, 2}
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=12,
                start_episode=1,
                require_complete_coverage=True,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == []
    assert lefts == no_exists
    assert context.confirmed_full_coverage is False
    chain.download_torrent.assert_not_called()
    chain.download_single.assert_not_called()


def test_batch_download_keeps_count_check_without_complete_coverage(monkeypatch):
    """
    普通整季缺失仍沿用数量判断，避免完整覆盖语义影响非严格场景。
    """
    _FakeBatchTorrentHelper.episodes = list(range(2, 145))
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)

    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")

    context = _build_tv_context()
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[],
                total_episode=143,
                start_episode=1,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == [context]
    assert lefts == {}
    assert context.confirmed_full_coverage is False
    chain.download_single.assert_called_once()


def test_downloading_includes_media_type_and_source_site(monkeypatch):
    """
    正在下载任务应从下载历史回填媒体类型和来源站点。
    """
    torrent = DownloaderTorrent(hash="download-hash", title="Demo.Release")
    history = SimpleNamespace(
        episodes="E02",
        image="https://images.example.com/backdrop.jpg",
        poster="https://images.example.com/poster.jpg",
        seasons="S01",
        title="示例剧集",
        tmdbid=1001,
        torrent_site="示例站点",
        type="电视剧",
        userid="user-1",
        username="tester",
    )
    chain = DownloadChain.__new__(DownloadChain)
    monkeypatch.setattr(chain, "list_torrents", lambda **_kwargs: [torrent])
    monkeypatch.setattr(
        download_module,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(get_by_hashes=lambda _hashes: {torrent.hash: history}),
    )

    result = chain.downloading(name="qb-main")

    assert result == [torrent]
    assert torrent.media["type"] == "电视剧"
    assert torrent.media["image"] == "https://images.example.com/poster.jpg"
    assert torrent.media["poster"] == "https://images.example.com/poster.jpg"
    assert torrent.media["backdrop"] == "https://images.example.com/backdrop.jpg"
    assert torrent.site_name == "示例站点"
    assert torrent.userid == "user-1"
    assert torrent.username == "tester"


def test_meta_episode_list_preserves_gaps_until_range_is_reset():
    """离散集号应去重排序，重新设置连续范围后恢复区间展开。"""
    meta = MetaInfo("Test.Show.S01")

    meta.set_episode_list([29, 26, 28, 26])

    assert meta.episode_list == [26, 28, 29]
    assert meta.begin_episode == 26
    assert meta.end_episode == 29
    assert meta.total_episode == 3

    meta.set_episodes(begin=1, end=3)
    assert meta.episode_list == [1, 2, 3]


def test_batch_download_preserves_gapped_torrent_episode_list(monkeypatch):
    """断档合集入库后不得把未包含的中间集记为已下载。"""
    _FakeBatchTorrentHelper.episodes = [26, 28, 29]
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeBatchTorrentHelper)
    monkeypatch.setattr(download_module.eventmanager, "send_event", lambda *args, **kwargs: None)
    chain = DownloadChain.__new__(DownloadChain)
    chain.download_torrent = MagicMock(return_value=(b"torrent-content", "", ["demo.mkv"]))
    chain.download_single = MagicMock(return_value="hash")
    context = _build_tv_context()
    no_exists = {
        1: {
            1: NotExistMediaInfo(
                season=1,
                episodes=[26, 27, 28, 29],
                total_episode=29,
                start_episode=1,
            )
        }
    }

    downloads, lefts = chain.batch_download(contexts=[context], no_exists=no_exists)

    assert downloads == [context]
    assert context.meta_info.episode_list == [26, 28, 29]
    assert lefts[1][1].episodes == [27]


def test_download_torrent_hydrates_site_auth_for_bare_pt_url(monkeypatch):
    """手动/MCP 传入已配置 PT 站裸下载链接时，应自动补齐站点 Cookie、UA、代理与站点元数据。"""
    audiences_site = SimpleNamespace(
        id=12,
        name="观众",
        domain="audiences.me",
        url="https://audiences.me/",
        cookie="c_secure_uid=123; c_secure_pass=secret",
        ua="Audiences-UA/1.0",
        proxy=1,
        pri=3,
        downloader="qb-pt",
        public=0,
    )

    class _FakeSiteOper:
        def get(self, _sid):
            return None

        def get_by_domain(self, domain):
            return audiences_site if domain == "audiences.me" else None

    captured = {}

    class _FakeTorrentHelper:
        def download_torrent(self, **kwargs):
            captured.update(kwargs)
            return Path("a.torrent"), b"d4:infod4:name4:demoee", "demo", ["demo.mkv"], ""

    monkeypatch.setattr(download_module, "SiteOper", _FakeSiteOper)
    monkeypatch.setattr(download_module, "TorrentHelper", _FakeTorrentHelper)

    chain = DownloadChain.__new__(DownloadChain)
    torrent = TorrentInfo(
        title="药屋少女的呢喃 S01E58",
        enclosure="https://audiences.me/download.php?id=754276",
    )

    content, folder, files = chain.download_torrent(torrent, notify=False)

    assert content == b"d4:infod4:name4:demoee"
    assert folder == "demo"
    assert files == ["demo.mkv"]
    assert captured["cookie"] == "c_secure_uid=123; c_secure_pass=secret"
    assert captured["ua"] == "Audiences-UA/1.0"
    assert captured["proxy"] is True
    assert torrent.site == 12
    assert torrent.site_name == "观众"
    assert torrent.site_downloader == "qb-pt"
    assert torrent.site_public is False


def test_hydrate_site_auth_supports_subdomain_and_indirect_expression(monkeypatch):
    """子域名直链（如 pt.keepfrds.com）与间接换票表达式应命中主域已配置站点。"""
    sites = {
        "keepfrds.com": SimpleNamespace(
            id=5,
            name="朋友",
            domain="keepfrds.com",
            url="https://pt.keepfrds.com/",
            cookie="frds_cookie=ok",
            ua="FRDS-UA/1.0",
            proxy=0,
            pri=2,
            downloader=None,
            public=0,
        ),
        "m-team.cc": SimpleNamespace(
            id=8,
            name="馒头",
            domain="m-team.cc",
            url="https://kp.m-team.cc/",
            cookie="mt_cookie=ok",
            ua="MT-UA/1.0",
            proxy=1,
            pri=1,
            downloader="qb-mt",
            public=0,
        ),
    }

    class _FakeSiteOper:
        def get(self, _sid):
            return None

        def get_by_domain(self, domain):
            return sites.get(domain)

    monkeypatch.setattr(download_module, "SiteOper", _FakeSiteOper)

    frds_torrent = TorrentInfo(
        title="Signal.S01E01",
        enclosure="https://pt.keepfrds.com/download.php?id=1001",
    )
    DownloadChain._hydrate_torrent_site_auth(frds_torrent)
    assert frds_torrent.site_cookie == "frds_cookie=ok"
    assert frds_torrent.site_ua == "FRDS-UA/1.0"
    assert frds_torrent.site_name == "朋友"

    mt_torrent = TorrentInfo(
        title="Demo.S01E01",
        enclosure="[eyJjb29raWUiOiB0cnVlfQ==]https://api.m-team.cc/api/torrent/genDlToken?id=99",
    )
    DownloadChain._hydrate_torrent_site_auth(mt_torrent)
    assert mt_torrent.site_cookie == "mt_cookie=ok"
    assert mt_torrent.site_proxy is True
    assert mt_torrent.site_downloader == "qb-mt"


@pytest.mark.parametrize(
    "bad_url,explicit_site_id",
    [
        ("https://audiences.me.evil.com/download.php?id=1", None),
        ("https://evil.com/download.php?ref=audiences.me", None),
        ("http://audiences.me/download.php?id=1", None),
        ("https://user:pass@audiences.me/download.php?id=1", None),
        ("https://evil.com/steal.torrent", 12),
    ],
)
def test_hydrate_site_auth_rejects_cross_site_downgrade_and_spoofed_site_id(
    monkeypatch,
    bad_url: str,
    explicit_site_id: int | None,
):
    """跨站伪造、HTTPS->HTTP 降级、带 userinfo 或伪造 site ID 均严禁泄露站点 Cookie。"""
    audiences_site = SimpleNamespace(
        id=12,
        name="观众",
        domain="audiences.me",
        url="https://audiences.me/",
        cookie="c_secure_pass=secret",
        ua="Audiences-UA/1.0",
        proxy=1,
        pri=1,
        downloader="qb-pt",
        public=0,
    )

    class _FakeSiteOper:
        def get(self, sid):
            return audiences_site if sid == 12 else None

        def get_by_domain(self, domain):
            return audiences_site if domain == "audiences.me" else None

    monkeypatch.setattr(download_module, "SiteOper", _FakeSiteOper)

    torrent = TorrentInfo(
        site=explicit_site_id,
        title="Untrusted.Release",
        enclosure=bad_url,
    )
    DownloadChain._hydrate_torrent_site_auth(torrent)

    assert torrent.site_cookie is None
    assert torrent.site_ua is None
    assert not torrent.site_proxy


@pytest.mark.parametrize("status_code,expect_blacklisted", [
    (401, False),
    (403, False),
    (404, True),
])
def test_torrent_helper_does_not_blacklist_auth_401_403_errors(
    monkeypatch,
    status_code: int,
    expect_blacklisted: bool,
):
    """401/403 认证权限拒绝不得写入 24h 无效种子黑名单，404 资源不存在仍照常拉黑。"""
    from app.helper.torrent import TorrentHelper

    helper = TorrentHelper()
    helper.add_invalid = MagicMock()
    monkeypatch.setattr(
        "app.helper.torrent.FileCache",
        lambda *_a, **_kw: SimpleNamespace(get=lambda *_ga, **_gkw: None),
    )
    monkeypatch.setattr(
        helper,
        "_request_torrent",
        lambda **_kw: SimpleNamespace(status_code=status_code, content=b"", text="", headers={}),
    )

    _, content, _, _, error_msg = helper.download_torrent(
        url=f"https://audiences.me/download.php?id={status_code}",
        cache_invalid=True,
    )

    assert content is None
    assert str(status_code) in (error_msg or "")
    if expect_blacklisted:
        helper.add_invalid.assert_called_once()
    else:
        helper.add_invalid.assert_not_called()

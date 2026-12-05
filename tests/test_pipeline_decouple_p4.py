"""Phase 4 后端跨链去重与越层依赖清除的架构边界断言与功能回归测试。"""

import ast
import asyncio
from datetime import datetime, timedelta
from pathlib import Path
import re
from types import SimpleNamespace
from typing import List, Set, Tuple

from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker

import app.chain.download as download_module
import app.chain.search as search_module
import app.chain.transfer as transfer_module
import app.scheduler as scheduler_module
from app.chain.download import DownloadChain
from app.chain.search import SearchChain
from app.chain.transfer import TransferChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo
from app.db import Base
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.message_oper import MessageOper
from app.db.models.downloadhistory import DownloadFiles, DownloadHistory
from app.db.models.message import Message
from app.db.models.siteuserdata import SiteUserData
from app.db.models.transferhistory import TransferHistory
from app.db.schedulerhistory_oper import SchedulerHistoryOper
from app.db.site_oper import SiteOper
from app.db.transferhistory_oper import TransferHistoryOper
from app.helper.directory import (
    DirectoryHelper,
    build_download_classification_path,
    collect_shared_download_roots,
)
from app.schemas import FileItem, TransferDirectoryConf, TransferInfo, TransferTask
from app.schemas.types import MediaType
from app.scheduler import SchedulerChain

PROJECT_ROOT = Path(__file__).resolve().parent.parent


def _parse_module_ast(relative_path: str) -> ast.Module:
    """读取项目源码并解析为 AST 语法树。"""
    source = (PROJECT_ROOT / relative_path).read_text(encoding="utf-8")
    return ast.parse(source, filename=relative_path)


def _is_type_checking_guard(node: ast.If) -> bool:
    """判断 if 条件是否为 typing.TYPE_CHECKING 静态类型检查守卫。"""
    test = node.test
    if isinstance(test, ast.Name):
        return test.id == "TYPE_CHECKING"
    if isinstance(test, ast.Attribute):
        return test.attr == "TYPE_CHECKING"
    return False


def _collect_runtime_imports(tree: ast.Module) -> List[Tuple[str, Set[str]]]:
    """收集模块中所有非 TYPE_CHECKING 分支内的运行时导入（含局部导入）。"""
    imports: List[Tuple[str, Set[str]]] = []

    def _visit(node: ast.AST) -> None:
        if isinstance(node, ast.If) and _is_type_checking_guard(node):
            for else_stmt in node.orelse:
                _visit(else_stmt)
            return
        if isinstance(node, ast.Import):
            for alias in node.names:
                imports.append((alias.name, {alias.asname or alias.name}))
        elif isinstance(node, ast.ImportFrom):
            module_name = node.module or ""
            imported_names = {alias.name for alias in node.names}
            imports.append((module_name, imported_names))
        for child in ast.iter_child_nodes(node):
            _visit(child)

    _visit(tree)
    return imports


def test_ast_chain_base_has_no_runtime_downloader_client_imports():
    """ChainBase 不得在运行时导入 qbittorrentapi 或 transmission_rpc 客户端库。"""
    tree = _parse_module_ast("app/chain/__init__.py")
    runtime_imports = _collect_runtime_imports(tree)

    forbidden_prefixes = ("qbittorrentapi", "transmission_rpc")
    offenders = [
        module_name
        for module_name, _ in runtime_imports
        if module_name.startswith(forbidden_prefixes)
    ]
    assert offenders == []


def test_ast_download_chain_has_no_fluxtorrent_spider_import():
    """DownloadChain 不得直接导入具体索引器爬虫 fluxtorrent。"""
    tree = _parse_module_ast("app/chain/download.py")
    runtime_imports = _collect_runtime_imports(tree)

    offenders = [
        (module_name, names)
        for module_name, names in runtime_imports
        if "fluxtorrent" in module_name.lower()
        or any("fluxtorrent" in name.lower() for name in names)
    ]
    assert offenders == []


def test_ast_transfer_chain_has_no_subscribe_chain_import():
    """TransferChain 不得在顶层或运行时导入 SubscribeChain，切断重型链循环依赖。"""
    tree = _parse_module_ast("app/chain/transfer.py")
    runtime_imports = _collect_runtime_imports(tree)

    offenders = [
        (module_name, names)
        for module_name, names in runtime_imports
        if module_name == "app.chain.subscribe" or "SubscribeChain" in names
    ]
    assert offenders == []


def test_ast_scheduler_has_no_session_factory_or_orm_model_imports():
    """scheduler.py 不得导入 SessionFactory、SQLAlchemy 或 ORM 模型，也不得直接发起 .query() 查询。"""
    tree = _parse_module_ast("app/scheduler.py")
    runtime_imports = _collect_runtime_imports(tree)

    forbidden_modules = [
        (module_name, names)
        for module_name, names in runtime_imports
        if module_name.startswith("sqlalchemy")
        or module_name.startswith("app.db.models")
        or (module_name == "app.db" and "SessionFactory" in names)
    ]
    assert forbidden_modules == []

    direct_orm_queries = [
        node.lineno
        for node in ast.walk(tree)
        if isinstance(node, ast.Call)
        and isinstance(node.func, ast.Attribute)
        and node.func.attr == "query"
    ]
    assert direct_orm_queries == []


def test_ast_directory_helper_has_no_chain_imports():
    """helper 层不得逆向依赖 app.chain 层，确保单向架构流向。"""
    tree = _parse_module_ast("app/helper/directory.py")
    runtime_imports = _collect_runtime_imports(tree)

    offenders = [
        module_name
        for module_name, _ in runtime_imports
        if module_name == "app.chain" or module_name.startswith("app.chain.")
    ]
    assert offenders == []


def test_ast_p4_new_public_interfaces_have_chinese_docstrings():
    """Phase 4 新增的公开类、方法与函数必须全部具备中文 docstring。"""
    chinese_pattern = re.compile(r"[\u4e00-\u9fff]")
    targets = {
        "app/helper/directory.py": {
            "build_download_classification_path",
            "collect_shared_download_roots",
            "DirectoryHelper.build_download_path",
            "DirectoryHelper.get_shared_download_roots",
        },
        "app/db/schedulerhistory_oper.py": {
            "SchedulerHistoryOper",
            "SchedulerHistoryOper.record",
            "SchedulerHistoryOper.list_recent",
        },
        "app/db/message_oper.py": {"MessageOper.delete_before"},
        "app/db/downloadhistory_oper.py": {
            "DownloadHistoryOper.delete_before",
            "DownloadHistoryOper.delete_orphan_files",
        },
        "app/db/site_oper.py": {"SiteOper.delete_userdata_before"},
        "app/db/transferhistory_oper.py": {"TransferHistoryOper.delete_before"},
    }

    missing = []
    for relative_path, symbols in targets.items():
        tree = _parse_module_ast(relative_path)
        found = {}
        for node in tree.body:
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                found[node.name] = ast.get_docstring(node) or ""
                if isinstance(node, ast.ClassDef):
                    for item in node.body:
                        if isinstance(item, (ast.FunctionDef, ast.AsyncFunctionDef)):
                            found[f"{node.name}.{item.name}"] = ast.get_docstring(item) or ""
        for symbol in symbols:
            doc = found.get(symbol, "")
            if not chinese_pattern.search(doc):
                missing.append(f"{relative_path}:{symbol}")

    assert missing == []


def test_download_chain_resolves_browser_ua_without_spider_coupling():
    """DownloadChain 应通过通用协议特征解析兼容层浏览器 UA，同时保留显式自定义 UA。"""
    compat_url = "https://www.hxpt.org/api/v1/compat/nexusphp/download.php?id=99&apikey=demo"
    normal_url = "https://example.com/download.php?id=99"

    assert (
        DownloadChain._resolve_download_user_agent(compat_url, None)
        == str(settings.NORMAL_USER_AGENT)
    )
    assert (
        DownloadChain._resolve_download_user_agent(compat_url, settings.USER_AGENT)
        == str(settings.NORMAL_USER_AGENT)
    )
    assert (
        DownloadChain._resolve_download_user_agent(compat_url, "Custom-UA/2.0")
        == "Custom-UA/2.0"
    )
    assert (
        DownloadChain._resolve_download_user_agent(
            normal_url, None, fallback_ua=settings.USER_AGENT
        )
        == settings.USER_AGENT
    )
    assert (
        DownloadChain._resolve_download_user_agent(normal_url, None)
        is None
    )


def test_unified_download_classification_and_shared_roots_alignment(monkeypatch):
    """DownloadChain 目录拼装与 TransferChain 共享根目录推算应复用统一 helper 口径。"""
    dir_conf = TransferDirectoryConf(
        name="自动分类下载",
        priority=1,
        storage="local",
        download_path="/downloads",
        download_type_folder=True,
        download_category_folder=True,
    )
    media = MediaInfo(
        type=MediaType.TV,
        title="测试番剧",
        category="动漫/季度新番",
    )

    helper_path = build_download_classification_path(
        root_path=Path("/downloads"),
        dir_info=dir_conf,
        media_info=media,
    )
    download_chain_path = DownloadChain._append_download_classification(
        root_path=Path("/downloads"),
        dir_info=dir_conf,
        media_info=media,
    )
    directory_helper_path = DirectoryHelper.build_download_path(
        root_path=Path("/downloads"),
        dir_info=dir_conf,
        media_info=media,
    )

    expected_dir = Path("/downloads/电视剧/动漫/季度新番")
    assert helper_path == expected_dir
    assert download_chain_path == expected_dir
    assert directory_helper_path == expected_dir

    loader_calls = {"count": 0}

    def _load_categories():
        loader_calls["count"] += 1
        return {"电影": [], "电视剧": ["动漫/季度新番"]}

    file_in_torrent_dir = expected_dir / "Show.S01.Pack" / "Show.S01E01.mkv"
    roots = collect_shared_download_roots(
        file_path=file_in_torrent_dir,
        download_dirs=[dir_conf],
        category_loader=_load_categories,
    )
    assert loader_calls["count"] == 1
    assert roots == {
        "/downloads",
        "/downloads/电视剧",
        "/downloads/电视剧/动漫",
        "/downloads/电视剧/动漫/季度新番",
    }
    assert (expected_dir / "Show.S01.Pack").as_posix() not in roots

    monkeypatch.setattr(
        "app.chain.transfer.DirectoryHelper.get_download_dirs",
        lambda _self: [dir_conf],
    )
    monkeypatch.setattr(
        "app.chain.transfer.MediaChain.media_category",
        lambda _self: {"电影": [], "电视剧": ["动漫/季度新番"]},
    )
    assert TransferChain._get_shared_download_roots(file_in_torrent_dir) == roots


def test_transfer_custom_words_uses_subscribe_oper_without_subscribe_chain(monkeypatch):
    """默认生产路径下 TransferChain 应直接通过 SubscribeOper 反查旧记录识别词，不依赖 SubscribeChain。"""
    assert transfer_module.SubscribeChain is None
    captured_query = {}

    class _FakeSubscribeOper:
        """模拟订阅数据库操作层。"""

        def get_by(self, **kwargs):
            captured_query.update(kwargs)
            return SimpleNamespace(custom_words="S02 => S01\nEP-12")

    monkeypatch.setattr(transfer_module, "SubscribeOper", _FakeSubscribeOper)

    history = SimpleNamespace(
        custom_words=None,
        note={
            "source": 'Subscribe|{"type": "电视剧", "tmdbid": 8848, "season": 2, "ignored": "x"}'
        },
    )
    words = TransferChain._get_subscribe_custom_words(history)

    assert words == ["S02 => S01", "EP-12"]
    assert captured_query == {"type": "电视剧", "tmdbid": 8848, "season": 2}

    # 缺少 type 字段的残缺旧来源应安全返回 None，不触发 TypeError
    assert (
        TransferChain._get_subscribe_custom_words(
            SimpleNamespace(custom_words=None, note={"source": "Subscribe|{}"})
        )
        is None
    )


def test_transfer_unified_history_recognition_for_process_and_handle_transfer(
    tmp_path, monkeypatch
):
    """TransferChain.process 与 __handle_transfer 应复用同一历史识别、补图、分类与用户回填逻辑。"""
    chain = object.__new__(TransferChain)
    chain.jobview = SimpleNamespace(
        try_remove_job=lambda _task: None,
        get_all_torrent_hashes=lambda: set(),
        migrate_task=lambda _task: True,
        running_task=lambda _task: None,
    )

    recognize_calls = []
    obtain_image_calls = []

    def _fake_recognize_media(**kwargs):
        recognize_calls.append(kwargs)
        return MediaInfo(
            type=kwargs["mtype"],
            title="统一识别剧集",
            year="2025",
            tmdb_id=kwargs["tmdbid"],
        )

    chain.recognize_media = _fake_recognize_media
    chain.obtain_images = lambda mediainfo: obtain_image_calls.append(mediainfo.title)

    history = SimpleNamespace(
        id=1,
        type="非法类型占位",
        tmdbid=9527,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="9527",
        episode_group="grp-1",
        media_category="国漫",
        username="alice",
        year="2025",
    )

    # 1. process() 真实入口调用：经由统一历史识别路径，非法 MediaType 安全回退 TV，补图并覆盖分类
    download_root = tmp_path / "downloads"
    download_root.mkdir()
    media_file = download_root / "Test.Show.S01E01.mkv"
    media_file.write_bytes(b"video")

    dispatched = []
    chain.list_torrents = lambda **_kw: [
        SimpleNamespace(
            hash="hash-p4",
            path=media_file,
            downloader="qb",
            title="Test.Show.S01E01.mkv",
        )
    ]
    chain.do_transfer = lambda **kwargs: dispatched.append(kwargs)
    monkeypatch.setattr(
        "app.chain.transfer.DirectoryHelper.get_download_dirs",
        lambda _self: [
            TransferDirectoryConf(
                name="下载监控",
                storage="local",
                monitor_type="downloader",
                download_path=download_root.as_posix(),
            )
        ],
    )
    monkeypatch.setattr(
        transfer_module,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(get_by_hash=lambda _h: history),
    )

    assert chain.process() is True
    assert len(dispatched) == 1
    media_from_process = dispatched[0]["mediainfo"]
    assert media_from_process is not None
    assert media_from_process.type == MediaType.TV
    assert media_from_process.category == "国漫"
    assert recognize_calls[-1]["episode_group"] == "grp-1"
    assert len(obtain_image_calls) == 1

    # 2. __handle_transfer() 预览路径（preview=True）：不触发补图，但回填 username 与自定义分类并透传至 transfer
    captured_transfer = []
    monkeypatch.setattr(
        transfer_module,
        "TransferHistoryOper",
        lambda: SimpleNamespace(),
    )
    monkeypatch.setattr(
        transfer_module,
        "MediaChain",
        lambda: SimpleNamespace(
            supplement_tmdb_info=lambda media, _meta: media,
            recognize_by_meta=lambda *_a, **_kw: None,
        ),
    )
    monkeypatch.setattr(
        transfer_module,
        "TmdbChain",
        lambda: SimpleNamespace(tmdb_episodes=lambda **_kw: []),
    )
    chain.transfer = lambda **kwargs: (
        captured_transfer.append(kwargs)
        or TransferInfo(
            success=True,
            fileitem=kwargs["fileitem"],
            target_item=FileItem(
                storage="local",
                path="/library/Test.Show.S01E01.mkv",
                type="file",
                name="Test.Show.S01E01.mkv",
            ),
            file_list=[kwargs["fileitem"].path],
            file_list_new=["/library/Test.Show.S01E01.mkv"],
        )
    )
    task = TransferTask(
        fileitem=FileItem(
            storage="local",
            path=media_file.as_posix(),
            type="file",
            name=media_file.name,
            extension="mkv",
            size=2048,
        ),
        meta=MetaInfo("Test.Show.S01E01.mkv"),
        download_history=history,
        target_directory=TransferDirectoryConf(
            library_storage="local",
            library_path="/library",
            library_category_folder=True,
        ),
        library_category_folder=True,
        preview=True,
    )

    state, message = chain._TransferChain__handle_transfer(task)
    assert state is True
    assert not message
    assert task.username == "alice"
    assert len(captured_transfer) == 1
    assert captured_transfer[0]["mediainfo"].tmdb_id == 9527
    assert captured_transfer[0]["mediainfo"].category == "国漫"
    # 预览模式下不得再增加 obtain_images 调用次数
    assert len(obtain_image_calls) == 1

    # 3. 电影年份冲突时应跳过历史 ID 并回退按文件名元数据识别，同时保留自定义分类
    fallback_called = []
    monkeypatch.setattr(
        transfer_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda meta, **kwargs: (
                fallback_called.append((meta.year, kwargs))
                or MediaInfo(type=MediaType.MOVIE, title="新版电影", year="2024", tmdb_id=2024)
            )
        ),
    )
    conflict_history = SimpleNamespace(
        type=MediaType.MOVIE.value,
        tmdbid=1999,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="1999",
        episode_group=None,
        media_category="动作电影",
        username="bob",
        year="1999",
    )
    conflict_media, conflict_user = chain._resolve_mediainfo_from_download_history(
        conflict_history,
        meta=MetaInfo("New.Movie.2024.1080p.mkv"),
        file_name="New.Movie.2024.1080p.mkv",
        media_source="themoviedb",
        preview=False,
        fallback_to_meta=True,
    )
    assert conflict_media is not None
    assert conflict_media.tmdb_id == 2024
    assert conflict_media.category == "动作电影"
    assert conflict_media.scrape_source == "themoviedb"
    assert conflict_user == "bob"
    assert fallback_called == [("2024", {"obtain_images": True, "source": "themoviedb"})]


def test_scheduler_cleanup_and_history_oper_without_direct_session_factory(
    tmp_path, monkeypatch
):
    """SchedulerChain.cleanup 在 SessionFactory 为 None 时应完全经由各 *_oper.py 执行清理，且 SchedulerHistoryOper 正常工作。"""
    db_path = tmp_path / "p4_oper_cleanup.db"
    engine = create_engine(f"sqlite:///{db_path}")
    local_session_factory = sessionmaker(bind=engine)
    Base.metadata.create_all(bind=engine)

    try:
        now = datetime.now()
        old_ts = (now - timedelta(days=400)).strftime("%Y-%m-%d %H:%M:%S")
        keep_ts = (now - timedelta(days=2)).strftime("%Y-%m-%d %H:%M:%S")
        old_day = (now - timedelta(days=400)).strftime("%Y-%m-%d")
        keep_day = (now - timedelta(days=2)).strftime("%Y-%m-%d")
        old_transfer_ts = (now - timedelta(days=1200)).strftime("%Y-%m-%d %H:%M:%S")

        with local_session_factory() as db:
            db.add_all([
                Message(reg_time=old_ts, title="old-msg"),
                Message(reg_time=keep_ts, title="keep-msg"),
                DownloadHistory(
                    path="/downloads/old",
                    type="电影",
                    title="old",
                    download_hash="h-old",
                    date=old_ts,
                ),
                DownloadHistory(
                    path="/downloads/keep",
                    type="电影",
                    title="keep",
                    download_hash="h-keep",
                    date=keep_ts,
                ),
                DownloadFiles(
                    download_hash="h-old",
                    fullpath="/downloads/old/a.mkv",
                    savepath="/downloads/old",
                    filepath="a.mkv",
                ),
                DownloadFiles(
                    download_hash="h-keep",
                    fullpath="/downloads/keep/b.mkv",
                    savepath="/downloads/keep",
                    filepath="b.mkv",
                ),
                SiteUserData(domain="old.site", name="old", updated_day=old_day),
                SiteUserData(domain="keep.site", name="keep", updated_day=keep_day),
                TransferHistory(src="/src/old.mkv", title="old", date=old_transfer_ts),
                TransferHistory(src="/src/keep.mkv", title="keep", date=keep_ts),
            ])
            db.commit()

        # 验证 SchedulerHistoryOper 写入与查询收口
        with local_session_factory() as db:
            history_oper = SchedulerHistoryOper(db)
            history_oper.record(
                job_id="p4-demo",
                name="清理测试任务",
                provider="[系统]",
                success=False,
                started_at=keep_ts,
                finished_at=keep_ts,
                error="demo-err",
            )
            recent = history_oper.list_recent(limit=10, failed_only=True)
            assert len(recent) == 1
            assert recent[0].job_id == "p4-demo"
            assert recent[0].error == "demo-err"

        # 确认默认 SessionFactory 钩子为 None，仅通过绑定到临时库的 Oper 完成清理
        assert scheduler_module.SessionFactory is None
        with local_session_factory() as db:
            monkeypatch.setattr(scheduler_module, "MessageOper", lambda _db=None: MessageOper(db))
            monkeypatch.setattr(
                scheduler_module,
                "DownloadHistoryOper",
                lambda _db=None: DownloadHistoryOper(db),
            )
            monkeypatch.setattr(scheduler_module, "SiteOper", lambda _db=None: SiteOper(db))
            monkeypatch.setattr(
                scheduler_module,
                "TransferHistoryOper",
                lambda _db=None: TransferHistoryOper(db),
            )
            monkeypatch.setattr(settings, "DATA_CLEANUP_ENABLE", True)
            monkeypatch.setattr(settings, "DATA_CLEANUP_MESSAGE_DAYS", 90)
            monkeypatch.setattr(settings, "DATA_CLEANUP_DOWNLOAD_HISTORY_DAYS", 180)
            monkeypatch.setattr(settings, "DATA_CLEANUP_SITE_USERDATA_DAYS", 180)
            monkeypatch.setattr(settings, "DATA_CLEANUP_TRANSFER_HISTORY_DAYS", 365 * 3)

            report = SchedulerChain().cleanup(batch_size=2)

        assert report["tables"]["message"]["deleted"] == 1
        assert report["tables"]["downloadhistory"]["deleted"] == 1
        assert report["tables"]["downloadfiles"]["deleted"] == 1
        assert report["tables"]["siteuserdata"]["deleted"] == 1
        assert report["tables"]["transferhistory"]["deleted"] == 1
        assert report["total_deleted"] == 5
    finally:
        engine.dispose()


def test_search_chain_converged_helpers_behavior(monkeypatch):
    """SearchChain 收敛后的媒体清理、关键词回退、站点过滤与进度收尾辅助函数应保持契约一致。"""
    chain = object.__new__(SearchChain)

    # 1. 非 TMDB 标题清理不改写原对象，且缺失别名时自动补全
    original = MediaInfo(
        source="douban",
        media_id="30001",
        douban_id="30001",
        type=MediaType.TV,
        title="葬送的芙莉莲 第二季",
    )
    enriched = MediaInfo(
        source="douban",
        media_id="30001",
        douban_id="30001",
        type=MediaType.TV,
        title="葬送的芙莉莲",
        names=["葬送的芙莉莲", "Frieren"],
        season=2,
    )
    chain.recognize_media = lambda **_kwargs: enriched

    async def _async_recognize(**_kwargs):
        return enriched

    chain.async_recognize_media = _async_recognize

    resolved_sync = chain._resolve_search_mediainfo(original)
    resolved_async = asyncio.run(chain._async_resolve_search_mediainfo(original))
    assert original.title == "葬送的芙莉莲 第二季"
    assert resolved_sync is enriched
    assert resolved_async is enriched

    # 2. IMDB 关键词解析与回退
    assert SearchChain._resolve_site_search_keyword(
        "imdbid", "回退词", MediaInfo(title="演示", imdb_id="tt1234567")
    ) == ("tt1234567", False)
    assert SearchChain._resolve_site_search_keyword(
        "imdbid", "回退词", MediaInfo(title="演示")
    ) == ("回退词", False)
    assert SearchChain._resolve_site_search_keyword(
        "imdbid", "", MediaInfo(title="演示")
    ) == (None, True)

    # 3. 站点过滤聚合
    monkeypatch.setattr(
        search_module.SystemConfigOper,
        "get",
        lambda _self, _key: [1, 2],
    )
    all_indexers = [
        {"id": 1, "name": "SiteA"},
        {"id": 2, "name": "SiteB"},
        {"id": 3, "name": "SiteC"},
    ]
    assert [s["id"] for s in SearchChain._filter_indexer_sites(all_indexers)] == [1, 2]
    assert [
        s["id"]
        for s in SearchChain._filter_indexer_sites(all_indexers, sites=[3])
    ] == [3]

    # 4. 进度收尾统一汇报
    updates = []
    fake_progress = SimpleNamespace(
        update=lambda **kwargs: updates.append(kwargs)
    )
    SearchChain._finish_search_progress(
        fake_progress,
        start_time=datetime.now(),
        result_count=7,
        label="站点搜索",
        item_label="有效资源数",
    )
    assert len(updates) == 1
    assert updates[0]["value"] == 100
    assert "站点搜索完成，有效资源数：7" in updates[0]["text"]

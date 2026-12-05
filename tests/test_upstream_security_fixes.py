"""
上游安全越权、媒体库防清空、存储清理、日志脱敏、跨源映射与 6 项小修回归测试。
"""

import asyncio
import inspect
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, patch

import pytest
from sqlalchemy import create_engine
from sqlalchemy.ext.asyncio import AsyncSession, async_sessionmaker, create_async_engine
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.api.endpoints import download as download_endpoint
from app.api.endpoints import mediaserver as mediaserver_endpoint
from app.api.endpoints import message as message_endpoint
from app.api.endpoints import site as site_endpoint
from app.chain import media as media_chain_module
from app.chain import mediaserver as mediaserver_chain_module
from app.chain import storage as storage_chain_module
from app.chain.media import MediaChain
from app.chain.mediaserver import MediaServerChain
from app.chain.storage import StorageChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.db import Base
from app.db.mediaserver_oper import MediaServerOper
from app.db.models.mediaserver import MediaServerItem
from app.db.models.subscribe import Subscribe
from app.db.models.transferhistory import TransferHistory
from app.db.user_oper import get_current_active_user_async
from app.helper import redis as redis_helper_module
from app.helper.image import ImageHelper
from app.helper.redis import AsyncRedisHelper, RedisHelper
from app.modules.emby import emby as emby_module
from app.modules.emby.emby import Emby
from app.modules.jellyfin import jellyfin as jellyfin_module
from app.modules.jellyfin.jellyfin import Jellyfin
from app.modules.plex.plex import Plex
from app.modules.qbittorrent.qbittorrent import Qbittorrent
from app.modules.themoviedb.tmdbv3api import objs as tmdb_objs_pkg
from app.modules.themoviedb.tmdbv3api.tmdb import TMDb
from app.scheduler import Scheduler
from app.schemas.types import MediaType


def _dependency_of(func, parameter_name: str):
    """读取 FastAPI 端点参数声明的依赖函数。"""
    return inspect.signature(func).parameters[parameter_name].default.dependency


class _FakeHttpResponse:
    """模拟最小 HTTP 响应对象，支持 status_code、json 与 close。"""

    def __init__(self, payload, status_code: int = 200):
        """保存模拟响应载荷与状态码。"""
        self._payload = payload
        self.status_code = status_code
        self.closed = False

    def json(self):
        """返回预设 JSON 载荷。"""
        if isinstance(self._payload, Exception):
            raise self._payload
        return self._payload

    def close(self):
        """标记响应已关闭。"""
        self.closed = True


@pytest.fixture
def isolated_sync_db(tmp_path):
    """创建包含完整表结构的隔离同步 SQLite 测试数据库。"""
    engine = create_engine(f"sqlite:///{tmp_path / 'upstream_sync.db'}")
    session_factory = sessionmaker(bind=engine)
    Base.metadata.create_all(bind=engine)
    MediaServerOper.clear_tmdb_mapping_cache()
    yield session_factory
    MediaServerOper.clear_tmdb_mapping_cache()
    engine.dispose()


@pytest.fixture
def isolated_async_db_url(tmp_path):
    """创建包含完整表结构的隔离异步 SQLite 数据库地址。"""
    db_path = tmp_path / "upstream_async.db"
    sync_engine = create_engine(f"sqlite:///{db_path}")
    Base.metadata.create_all(bind=sync_engine)
    sync_engine.dispose()
    MediaServerOper.clear_tmdb_mapping_cache()
    yield f"sqlite+aiosqlite:///{db_path}"
    MediaServerOper.clear_tmdb_mapping_cache()


# ---------------------------------------------------------------------------
# [UP-01 P0] 站点详情与 RSS 列表权限与去凭据投影
# ---------------------------------------------------------------------------


def _sample_site_record(site_id: int = 1, domain: str = "secret.pt") -> SimpleNamespace:
    """构造带完整敏感凭据的模拟站点记录。"""
    return SimpleNamespace(
        id=site_id,
        name="SecretPT",
        domain=domain,
        url=f"https://{domain}/",
        pri=5,
        rss=f"https://{domain}/torrentrss.php?passkey=TOP_SECRET_PASSKEY",
        cookie="uid=1; pass=TOP_SECRET_COOKIE",
        ua="Custom-Secret-UA/1.0",
        apikey="TOP_SECRET_APIKEY",
        token="TOP_SECRET_TOKEN",
        proxy=1,
        filter="secret-filter",
        render=1,
        public=0,
        note={"tag": "private"},
        timeout=30,
        limit_interval=60,
        limit_count=10,
        limit_seconds=5,
        is_active=True,
        downloader="qb-main",
    )


def test_up01_site_endpoints_require_active_user():
    """read_site_by_domain 与 read_rss_sites 必须依赖活跃用户鉴权而非裸 verify_token。"""
    assert (
        _dependency_of(site_endpoint.read_site_by_domain, "current_user")
        is get_current_active_user_async
    )
    assert (
        _dependency_of(site_endpoint.read_rss_sites, "current_user")
        is get_current_active_user_async
    )


def test_up01_non_super_admin_gets_sanitized_site_by_domain(monkeypatch):
    """普通用户读取站点详情时不得泄露 cookie/apikey/token/rss/ua/proxy 等凭据。"""
    raw_site = _sample_site_record()
    monkeypatch.setattr(
        site_endpoint.Site,
        "async_get_by_domain",
        AsyncMock(return_value=raw_site),
    )

    normal_user = SimpleNamespace(name="alice", is_active=True, is_superuser=False)
    projected = asyncio.run(
        site_endpoint.read_site_by_domain(
            site_url="https://secret.pt/details.php",
            db=object(),
            current_user=normal_user,
        )
    )

    assert isinstance(projected, schemas.Site)
    assert projected.id == 1
    assert projected.name == "SecretPT"
    assert projected.domain == "secret.pt"
    assert projected.url == "https://secret.pt/"
    assert projected.pri == 5
    assert projected.is_active is True
    assert projected.public == 0
    assert projected.note == {"tag": "private"}
    assert projected.cookie is None
    assert projected.apikey is None
    assert projected.token is None
    assert projected.rss is None
    assert projected.ua is None
    assert projected.proxy == 0
    assert projected.filter is None
    assert projected.downloader is None
    # 原对象本身未被原地清空，防止污染 ORM Session。
    assert raw_site.cookie == "uid=1; pass=TOP_SECRET_COOKIE"


def test_up01_non_canonical_superuser_is_also_redacted(monkeypatch):
    """非 canonical 超级管理员账号不得获取站点明文凭据。"""
    raw_site = _sample_site_record()
    monkeypatch.setattr(
        site_endpoint.Site,
        "async_get_by_domain",
        AsyncMock(return_value=raw_site),
    )

    fake_admin = SimpleNamespace(name="not-canonical-admin", is_active=True, is_superuser=True)
    projected = asyncio.run(
        site_endpoint.read_site_by_domain(
            site_url="secret.pt",
            db=object(),
            current_user=fake_admin,
        )
    )

    assert projected.cookie is None
    assert projected.apikey is None
    assert projected.token is None
    assert projected.rss is None


def test_up01_super_admin_gets_full_site_and_rss_sites(monkeypatch):
    """超级管理员读取站点详情与 RSS 列表时保持返回完整站点凭据。"""
    site_a = _sample_site_record(1, "alpha.pt")
    site_b = _sample_site_record(2, "beta.pt")
    monkeypatch.setattr(
        site_endpoint.Site,
        "async_get_by_domain",
        AsyncMock(return_value=site_a),
    )
    monkeypatch.setattr(
        site_endpoint.Site,
        "async_list_order_by_pri",
        AsyncMock(return_value=[site_a, site_b]),
    )

    class _FakeSysConfigOper:
        """返回选定 RSS 站点列表的配置桩。"""

        @staticmethod
        def get(_key):
            """仅选中站点 2。"""
            return [2]

    monkeypatch.setattr(site_endpoint, "SystemConfigOper", _FakeSysConfigOper)

    super_admin = SimpleNamespace(
        name=settings.SUPERUSER, is_active=True, is_superuser=True
    )
    normal_user = SimpleNamespace(name="bob", is_active=True, is_superuser=False)

    full_detail = asyncio.run(
        site_endpoint.read_site_by_domain(
            site_url="alpha.pt",
            db=object(),
            current_user=super_admin,
        )
    )
    assert full_detail.cookie == site_a.cookie
    assert full_detail.apikey == site_a.apikey
    assert full_detail.token == site_a.token
    assert full_detail.rss == site_a.rss
    assert full_detail.proxy == 1

    admin_rss = asyncio.run(
        site_endpoint.read_rss_sites(db=object(), current_user=super_admin)
    )
    assert len(admin_rss) == 1
    assert admin_rss[0].id == 2
    assert admin_rss[0].rss == site_b.rss
    assert admin_rss[0].cookie == site_b.cookie

    user_rss = asyncio.run(
        site_endpoint.read_rss_sites(db=object(), current_user=normal_user)
    )
    assert len(user_rss) == 1
    assert user_rss[0].id == 2
    assert user_rss[0].name == "SecretPT"
    assert user_rss[0].cookie is None
    assert user_rss[0].apikey is None
    assert user_rss[0].token is None
    assert user_rss[0].rss is None
    assert user_rss[0].ua is None
    assert user_rss[0].proxy == 0


# ---------------------------------------------------------------------------
# [UP-02 P0] 媒体服务器枚举中途异常向上抛错 & sync 严禁调用 delete_stale
# ---------------------------------------------------------------------------


def test_up02_emby_get_items_raises_on_mid_page_error(monkeypatch):
    """Emby.get_items 在分页中途遇到网络错误或非 200 响应时必须向上抛出异常。"""
    client = Emby.__new__(Emby)
    client._host = "http://emby.local/"
    client._apikey = "secret-key"
    client.user = "admin-uid"

    page_1 = _FakeHttpResponse(
        {
            "Items": [
                {"Id": "m-1", "Name": "电影1", "Type": "Movie", "ParentId": "lib-1"}
            ],
            "TotalRecordCount": 2,
        },
        status_code=200,
    )
    page_2_err = _FakeHttpResponse({}, status_code=503)

    req_instance = MagicMock()
    req_instance.get_res.side_effect = [page_1, page_2_err]
    monkeypatch.setattr(emby_module, "RequestUtils", lambda: req_instance)

    gen = client.get_items(parent="lib-1")
    first = next(gen)
    assert first.item_id == "m-1"
    with pytest.raises(ConnectionError):
        next(gen)
    assert page_2_err.closed is True

    # 模拟连接异常中途抛出
    req_instance.get_res.side_effect = [page_1, ConnectionError("timeout")]
    gen2 = client.get_items(parent="lib-1")
    assert next(gen2).item_id == "m-1"
    with pytest.raises(ConnectionError, match="timeout"):
        next(gen2)


def test_up02_jellyfin_get_items_raises_on_mid_page_error(monkeypatch):
    """Jellyfin.get_items 在分页中途失败时必须向上抛出异常，不得静默截断。"""
    client = Jellyfin.__new__(Jellyfin)
    client._host = "http://jellyfin.local/"
    client._apikey = "secret-key"
    client.user = "admin-uid"

    page_1 = _FakeHttpResponse(
        {
            "Items": [
                {"Id": "j-1", "Name": "剧集1", "Type": "Series", "ParentId": "lib-1"}
            ],
            "TotalRecordCount": 2,
        },
        status_code=200,
    )
    req_instance = MagicMock()
    req_instance.get_res.side_effect = [page_1, None]
    monkeypatch.setattr(client, "_request", lambda: req_instance)

    gen = client.get_items(parent="lib-1")
    assert next(gen).item_id == "j-1"
    with pytest.raises(ConnectionError):
        next(gen)


def test_up02_plex_get_items_raises_on_enumeration_error():
    """Plex.get_items 在媒体库不存在或分页迭代中途异常时必须向上抛出异常。"""
    client = Plex.__new__(Plex)
    client._plex = None
    with pytest.raises(ConnectionError):
        list(client.get_items(parent="1"))

    def _broken_iter():
        yield SimpleNamespace(
            librarySectionID="1",
            key="/library/metadata/1",
            type="movie",
            title="正常电影",
            originalTitle="Movie",
            year=2025,
            guids=[],
            locations=["/media/movie.mkv"],
            viewCount=0,
            viewOffset=0,
            duration=1000,
            lastViewedAt=None,
        )
        raise RuntimeError("plex socket reset")

    section = SimpleNamespace(all=lambda **_kwargs: _broken_iter())
    client._plex = SimpleNamespace(
        library=SimpleNamespace(sectionByID=lambda _section_id: section)
    )

    gen = client.get_items(parent="1")
    first = next(gen)
    assert first.item_id == "/library/metadata/1"
    with pytest.raises(RuntimeError, match="plex socket reset"):
        next(gen)


def test_up02_mediaserver_sync_preserves_cache_when_enumeration_fails(isolated_sync_db):
    """任一目标库枚举中断时，MediaServerChain.sync 严禁调用 delete_stale 清空缓存。"""
    old_sync_time = "2026-01-01 00:00:00"
    with isolated_sync_db() as db:
        db.add_all(
            [
                MediaServerItem(
                    server="EmbyMain",
                    library="lib-movies",
                    item_id="keep-1",
                    item_type="电影",
                    title="缓存电影1",
                    tmdbid=101,
                    lst_mod_date=old_sync_time,
                ),
                MediaServerItem(
                    server="EmbyMain",
                    library="lib-movies",
                    item_id="keep-2",
                    item_type="电影",
                    title="缓存电影2",
                    tmdbid=102,
                    lst_mod_date=old_sync_time,
                ),
                MediaServerItem(
                    server="PlexHealthy",
                    library="lib-tv",
                    item_id="stale-1",
                    item_type="电影",
                    title="应清理的旧条目",
                    tmdbid=999,
                    lst_mod_date=old_sync_time,
                ),
            ]
        )
        db.commit()

    chain = object.__new__(MediaServerChain)
    chain.librarys = lambda server: (
        [
            SimpleNamespace(id="lib-movies", name="电影库"),
            SimpleNamespace(id="lib-shows", name="剧集库"),
        ]
        if server == "EmbyMain"
        else [SimpleNamespace(id="lib-tv", name="健康库")]
    )
    chain.media_count = lambda _server: None
    chain.items_count = lambda **_kwargs: 1
    chain.episodes = lambda *_args, **_kwargs: []

    def _fake_items(server: str, library_id: str, **_kwargs):
        if server == "EmbyMain" and library_id == "lib-movies":
            yield schemas.MediaServerItem(
                server="emby",
                library="lib-movies",
                item_id="keep-1",
                item_type="Movie",
                title="缓存电影1",
                tmdbid=101,
            )
            raise ConnectionError("page 2 network timeout")
        if server == "EmbyMain" and library_id == "lib-shows":
            yield schemas.MediaServerItem(
                server="emby",
                library="lib-shows",
                item_id="new-show",
                item_type="Series",
                title="新剧集",
                tmdbid=202,
            )
        if server == "PlexHealthy":
            yield schemas.MediaServerItem(
                server="plex",
                library="lib-tv",
                item_id="healthy-1",
                item_type="Movie",
                title="健康电影",
                tmdbid=303,
            )

    chain.items = _fake_items

    with patch("app.db.ScopedSession", isolated_sync_db), patch.object(
        mediaserver_chain_module.ServiceConfigHelper,
        "get_mediaserver_configs",
        return_value=[
            SimpleNamespace(name="EmbyMain", enabled=True, sync_libraries=["all"]),
            SimpleNamespace(name="PlexHealthy", enabled=True, sync_libraries=["all"]),
        ],
    ):
        chain.sync()

    with isolated_sync_db() as db:
        emby_ids = {
            row.item_id
            for row in db.query(MediaServerItem)
            .filter(MediaServerItem.server == "EmbyMain")
            .all()
        }
        plex_ids = {
            row.item_id
            for row in db.query(MediaServerItem)
            .filter(MediaServerItem.server == "PlexHealthy")
            .all()
        }

    # EmbyMain 因 lib-movies 枚举中断跳过 delete_stale，保留 keep-2 并写入 keep-1/new-show。
    assert emby_ids == {"keep-1", "keep-2", "new-show"}
    # PlexHealthy 枚举完整，正常清理旧条目 stale-1，并按配置名写入 healthy-1。
    assert plex_ids == {"healthy-1"}


# ---------------------------------------------------------------------------
# [UP-09 P1] delete_media_file 保护共享类型目录与一级分类目录
# ---------------------------------------------------------------------------


def _build_local_storage_chain(
    dirs: list[schemas.TransferDirectoryConf],
    categories: dict | None = None,
) -> tuple[StorageChain, list[str]]:
    """构造在真实 tmp 目录上运行的 StorageChain 桩并记录删除路径。"""
    deleted_paths: list[str] = []
    chain = object.__new__(StorageChain)

    def _delete_file(fileitem: schemas.FileItem) -> bool:
        target = Path(fileitem.path)
        deleted_paths.append(target.as_posix())
        if target.is_dir():
            target.rmdir()
        elif target.exists():
            target.unlink()
        return True

    def _get_parent_item(fileitem: schemas.FileItem):
        parent = Path(fileitem.path).parent
        if parent == Path(fileitem.path):
            return None
        return schemas.FileItem(
            storage=fileitem.storage,
            type="dir",
            path=parent.as_posix(),
            name=parent.name,
        )

    def _any_files(fileitem: schemas.FileItem, extensions=None) -> bool:
        target = Path(fileitem.path)
        if not target.exists():
            return False
        ext_set = {ext.lower() for ext in (extensions or [])}
        for child in target.rglob("*"):
            if child.is_file() and (not ext_set or child.suffix.lower() in ext_set):
                return True
        return False

    def _list_files(fileitem: schemas.FileItem, recursion: bool = False):
        target = Path(fileitem.path)
        if not target.exists():
            return []
        entries = list(target.rglob("*") if recursion else target.iterdir())
        return [
            schemas.FileItem(
                storage=fileitem.storage,
                type="dir" if p.is_dir() else "file",
                path=p.as_posix(),
                name=p.name,
            )
            for p in entries
        ]

    chain.delete_file = _delete_file
    chain.get_parent_item = _get_parent_item
    chain.any_files = _any_files
    chain.list_files = _list_files
    chain.is_bluray_folder = lambda _item: False
    chain.media_category = lambda: categories or {}
    return chain, deleted_paths


def test_up09_delete_media_file_preserves_shared_category_directory(tmp_path, monkeypatch):
    """开启自动分类时，删空分类下最后一部电影不得误删共享分类目录。"""
    lib_root = tmp_path / "media" / "Movies"
    cat_dir = lib_root / "华语电影"
    movie_dir = cat_dir / "测试电影 (2025)"
    movie_dir.mkdir(parents=True)
    movie_file = movie_dir / "测试电影 (2025).mkv"
    movie_file.write_bytes(b"video")

    dirs = [
        schemas.TransferDirectoryConf(
            name="电影库",
            storage="local",
            library_storage="local",
            library_path=lib_root.as_posix(),
            library_type_folder=False,
            library_category_folder=True,
        )
    ]
    chain, deleted = _build_local_storage_chain(
        dirs, categories={"电影": ["华语电影", "外语电影"]}
    )
    monkeypatch.setattr(
        storage_chain_module.DirectoryHelper, "get_dirs", staticmethod(lambda: dirs)
    )

    ok = chain.delete_media_file(
        schemas.FileItem(storage="local", type="file", path=movie_file.as_posix())
    )

    assert ok is True
    assert not movie_file.exists()
    assert not movie_dir.exists()
    assert cat_dir.exists()
    assert lib_root.exists()
    assert cat_dir.as_posix() not in deleted


def test_up09_delete_media_file_preserves_type_and_nested_category_dirs(
    tmp_path, monkeypatch
):
    """同时开启类型目录与多级分类目录时，向上清理仅删影片与季目录，保留共享边界。"""
    lib_root = tmp_path / "media"
    cat_dir = lib_root / "电视剧" / "动画" / "日漫"
    season_dir = cat_dir / "测试番剧 (2025)" / "Season 1"
    season_dir.mkdir(parents=True)
    ep_file = season_dir / "S01E01.mkv"
    ep_file.write_bytes(b"video")

    dirs = [
        schemas.TransferDirectoryConf(
            name="综合库",
            storage="local",
            library_storage="local",
            library_path=lib_root.as_posix(),
            library_type_folder=True,
            library_category_folder=True,
        )
    ]
    chain, _deleted = _build_local_storage_chain(
        dirs, categories={"电视剧": ["动画/日漫", "国产剧"]}
    )
    monkeypatch.setattr(
        storage_chain_module.DirectoryHelper, "get_dirs", staticmethod(lambda: dirs)
    )

    ok = chain.delete_media_file(
        schemas.FileItem(storage="local", type="file", path=ep_file.as_posix())
    )

    assert ok is True
    assert not season_dir.exists()
    assert not (cat_dir / "测试番剧 (2025)").exists()
    assert cat_dir.exists()
    assert (lib_root / "电视剧").exists()
    assert lib_root.exists()


def test_up09_delete_media_file_removes_movie_dir_when_category_disabled(
    tmp_path, monkeypatch
):
    """未开启类型和分类目录时，应正常清理空的影片目录并止于 library_path。"""
    lib_root = tmp_path / "media" / "Movies"
    movie_dir = lib_root / "孤片 (2025)"
    movie_dir.mkdir(parents=True)
    movie_file = movie_dir / "孤片 (2025).mkv"
    movie_file.write_bytes(b"video")

    dirs = [
        schemas.TransferDirectoryConf(
            name="扁平电影库",
            storage="local",
            library_storage="local",
            library_path=lib_root.as_posix(),
            library_type_folder=False,
            library_category_folder=False,
        )
    ]
    chain, _deleted = _build_local_storage_chain(dirs)
    monkeypatch.setattr(
        storage_chain_module.DirectoryHelper, "get_dirs", staticmethod(lambda: dirs)
    )

    ok = chain.delete_media_file(
        schemas.FileItem(storage="local", type="file", path=movie_file.as_posix())
    )

    assert ok is True
    assert not movie_dir.exists()
    assert lib_root.exists()


def test_up09_delete_media_file_conservatively_keeps_removed_category_dir(
    tmp_path, monkeypatch
):
    """分类策略已删除或改名导致无法匹配配置名称时，仍应保守保留紧邻库根的一级分类目录。"""
    lib_root = tmp_path / "media" / "Movies"
    stale_cat = lib_root / "历史旧分类"
    movie_dir = stale_cat / "老电影 (2020)"
    movie_dir.mkdir(parents=True)
    movie_file = movie_dir / "老电影 (2020).mkv"
    movie_file.write_bytes(b"video")

    dirs = [
        schemas.TransferDirectoryConf(
            name="电影库",
            storage="local",
            library_storage="local",
            library_path=lib_root.as_posix(),
            library_type_folder=False,
            library_category_folder=True,
        )
    ]
    chain, _deleted = _build_local_storage_chain(dirs, categories={})
    monkeypatch.setattr(
        storage_chain_module.DirectoryHelper, "get_dirs", staticmethod(lambda: dirs)
    )

    ok = chain.delete_media_file(
        schemas.FileItem(storage="local", type="file", path=movie_file.as_posix())
    )

    assert ok is True
    assert not movie_dir.exists()
    assert stale_cat.exists()


# ---------------------------------------------------------------------------
# [UP-12 P1] 日志明文凭据脱敏（回调日志 + Redis 故障日志）
# ---------------------------------------------------------------------------


def test_up12_incoming_verify_does_not_log_api_token(monkeypatch):
    """消息回调验证日志不得输出明文 token 参数。"""
    messages: list[str] = []
    monkeypatch.setattr(message_endpoint.logger, "info", messages.append)

    res = message_endpoint.incoming_verify(
        token="MY_SECRET_API_TOKEN_12345",
        echostr="echo-ok",
        msg_signature=None,
        timestamp="1700000000",
        nonce="abc",
    )

    assert res == "OK"
    assert len(messages) == 1
    assert "MY_SECRET_API_TOKEN_12345" not in messages[0]
    assert "token=" not in messages[0]
    assert "echostr=echo-ok" in messages[0]


def test_up12_redis_helper_masks_credentials_in_error_logs(monkeypatch):
    """RedisHelper 与 AsyncRedisHelper 故障与连接日志必须对凭据脱敏。"""
    logged_errors: list[str] = []
    logged_warns: list[str] = []
    monkeypatch.setattr(redis_helper_module.logger, "error", logged_errors.append)
    monkeypatch.setattr(redis_helper_module.logger, "warn", logged_warns.append)

    secret_key = (
        "https://api.themoviedb.org/3/movie/550"
        "?api_key=SECRET_TMDB_KEY_777&token=SECRET_TOK_888"
        "&passkey=SECRET_PK_999&cookie=SECRET_CK_111"
        "&password=SECRET_PWD_222&language=zh-CN"
    )
    secrets = (
        "SECRET_TMDB_KEY_777",
        "SECRET_TOK_888",
        "SECRET_PK_999",
        "SECRET_CK_111",
        "SECRET_PWD_222",
    )

    helper = RedisHelper.__new__(RedisHelper)
    helper.redis_url = "redis://:REDIS_PW_999@127.0.0.1:6379/0"
    helper.client = MagicMock()
    helper.client.set.side_effect = RuntimeError("redis down")
    helper.client.exists.side_effect = RuntimeError("redis down")
    helper.client.get.side_effect = RuntimeError("redis down")
    helper.client.getdel.side_effect = RuntimeError("redis down")
    helper.client.delete.side_effect = RuntimeError("redis down")
    helper._connect = lambda: None

    helper.set(secret_key, "val", region="tmdb")
    helper.exists(secret_key, region="tmdb")
    helper.get(secret_key, region="tmdb")
    helper.pop(secret_key, region="tmdb")
    helper.delete(secret_key, region="tmdb")
    # 触发 __get_original_key 异常路径（非字符串/字节对象触发 split AttributeError）
    bad_encoded = (
        b"\xffregion:tmdb:key:https%3A//api.themoviedb.org/3/movie/1%3Fapi_key%3DSECRET_TMDB_KEY_777"
    )
    RedisHelper._RedisHelper__get_original_key(bad_encoded)

    assert len(logged_errors) == 5
    assert len(logged_warns) == 1
    for line in logged_errors + logged_warns:
        for secret in secrets:
            assert secret not in line
        assert "<REDACTED>" in line
    assert "language=zh-CN" in logged_errors[0]

    # 验证异步助手同样脱敏
    async_errors: list[str] = []
    monkeypatch.setattr(redis_helper_module.logger, "error", async_errors.append)
    async_helper = AsyncRedisHelper.__new__(AsyncRedisHelper)
    async_helper.redis_url = "redis://:REDIS_PW_999@127.0.0.1:6379/0"
    async_helper.client = MagicMock()
    async_helper.client.set = AsyncMock(side_effect=RuntimeError("async down"))
    async_helper.client.exists = AsyncMock(side_effect=RuntimeError("async down"))
    async_helper.client.get = AsyncMock(side_effect=RuntimeError("async down"))
    async_helper.client.delete = AsyncMock(side_effect=RuntimeError("async down"))
    async_helper._connect = AsyncMock(return_value=async_helper.client)
    async_helper._record_async_get_failure = lambda _id: None
    async_helper._clear_async_get_failure = lambda _id: None
    async_helper._read_tasks = {}
    async_helper._read_failures = {}
    async_helper._state_lock = MagicMock()

    async def _exercise_async():
        await async_helper.set(secret_key, "v", region="tmdb")
        await async_helper.exists(secret_key, region="tmdb")
        await async_helper._read_async(secret_key, "tmdb", ("region:tmdb", secret_key))
        await async_helper.delete(secret_key, region="tmdb")

    asyncio.run(_exercise_async())
    assert len(async_errors) == 4
    for line in async_errors:
        for secret in secrets:
            assert secret not in line
        assert "<REDACTED>" in line


# ---------------------------------------------------------------------------
# [UP-14 P1] /mediaserver/exists 非 TMDB -> TMDB 映射反查
# ---------------------------------------------------------------------------


def test_up14_exists_local_resolves_cached_non_tmdb_mapping(isolated_async_db_url):
    """推荐页 Bangumi/AniList 卡片无 tmdbid 且标题差异时，应通过已有 TMDB 映射反查命中本地库。"""

    async def _run():
        engine = create_async_engine(isolated_async_db_url)
        session_maker = async_sessionmaker(engine, class_=AsyncSession, expire_on_commit=False)
        try:
            async with session_maker() as db:
                db.add(
                    MediaServerItem(
                        server="EmbyMain",
                        library="anime",
                        item_id="emby-frieren-1",
                        item_type="电视剧",
                        title="葬送的芙莉莲",
                        year="2023",
                        tmdbid=209867,
                        seasoninfo={"0": [1], "1": [1, 2, 3]},
                    )
                )
                await db.commit()

                MediaServerOper.cache_tmdb_mapping(
                    "bangumi",
                    "425998",
                    209867,
                    mtype="电视剧",
                    season=1,
                )

                # 标题不同且无 tmdbid，携带 media_source/media_id 应通过映射命中第 1 季
                resp_hit = await mediaserver_endpoint.exists_local(
                    title="Sousou no Frieren",
                    year="2023",
                    mtype="电视剧",
                    media_source="bangumi",
                    media_id="425998",
                    db=db,
                )
                assert resp_hit.success is True
                assert resp_hit.data == {
                    "item": {"id": "emby-frieren-1", "server": "EmbyMain"}
                }

                # 验证第 0 季（特别篇）有效季号约束
                MediaServerOper.cache_tmdb_mapping(
                    "bangumi",
                    "999000",
                    209867,
                    mtype="电视剧",
                    season=0,
                )
                resp_special = await mediaserver_endpoint.exists_local(
                    title="Frieren Special",
                    mtype="电视剧",
                    media_source="bangumi",
                    media_id="999000",
                    db=db,
                )
                assert resp_special.success is True
                assert resp_special.data["item"]["id"] == "emby-frieren-1"

                # 映射指向本地尚未入库的第 2 季时不得误报存在
                MediaServerOper.cache_tmdb_mapping(
                    "bangumi",
                    "999002",
                    209867,
                    mtype="电视剧",
                    season=2,
                )
                resp_miss = await mediaserver_endpoint.exists_local(
                    title="Frieren Season 2",
                    mtype="电视剧",
                    media_source="bangumi",
                    media_id="999002",
                    db=db,
                )
                assert resp_miss.success is False
        finally:
            await engine.dispose()

    asyncio.run(_run())


def test_up14_exists_resolves_persisted_db_mapping_sync_and_async(
    isolated_sync_db, isolated_async_db_url
):
    """未写入内存缓存时，应从本地 Subscribe/TransferHistory 已有映射反查本地媒体库。"""
    # 同步验证（TransferHistory 存有 anilist -> tmdb 映射）
    with isolated_sync_db() as db:
        db.add(
            MediaServerItem(
                server="JellyfinMain",
                library="anime",
                item_id="jf-item-77",
                item_type="电视剧",
                title="药屋少女的呢喃",
                tmdbid=220542,
                seasoninfo={"1": [1, 2]},
            )
        )
        db.add(
            TransferHistory(
                src="/dl/kusuriya.mkv",
                dest="/media/kusuriya.mkv",
                type="电视剧",
                title="药屋少女的呢喃",
                tmdbid=220542,
                anilistid=161645,
                media_source="anilist",
                media_id="161645",
                status=True,
            )
        )
        db.commit()

        found = MediaServerOper(db).exists(
            title="The Apothecary Diaries",
            mtype="电视剧",
            season=1,
            media_source="anilist",
            media_id="161645",
        )
        assert found is not None
        assert found.item_id == "jf-item-77"

    # 异步验证（Subscribe 存有 douban -> tmdb 电影映射）
    async def _run_async():
        engine = create_async_engine(isolated_async_db_url)
        session_maker = async_sessionmaker(engine, class_=AsyncSession, expire_on_commit=False)
        try:
            async with session_maker() as db:
                db.add(
                    MediaServerItem(
                        server="EmbyMain",
                        library="movies",
                        item_id="emby-movie-9",
                        item_type="电影",
                        title="铃芽之旅",
                        tmdbid=916224,
                    )
                )
                db.add(
                    Subscribe(
                        name="铃芽之旅",
                        type="电影",
                        tmdbid=916224,
                        doubanid="35700395",
                        media_source="douban",
                        media_id="35700395",
                        state="R",
                    )
                )
                await db.commit()

                resp = await mediaserver_endpoint.exists_local(
                    title="Suzume no Tojimari",
                    mtype="电影",
                    media_source="douban",
                    media_id="35700395",
                    db=db,
                )
                assert resp.success is True
                assert resp.data == {
                    "item": {"id": "emby-movie-9", "server": "EmbyMain"}
                }
        finally:
            await engine.dispose()

    asyncio.run(_run_async())


# ---------------------------------------------------------------------------
# [UP-15b P1] /download/add 读取 torrent_in.imdbid 并投影 TMDB 主身份
# ---------------------------------------------------------------------------


def test_up15b_download_add_projects_imdbid_to_tmdb_primary_identity(monkeypatch):
    """RECOGNIZE_SOURCE=themoviedb 时，/download/add 应使用 torrent_in.imdbid 投影为 TMDB 主身份。"""
    captured = {}
    projected_media = MediaInfo(
        tmdb_info={
            "id": 603,
            "title": "黑客帝国",
            "release_date": "1999-03-31",
            "media_type": MediaType.MOVIE,
        }
    )

    class _FakeMediaChain:
        """模拟支持 IMDb -> TMDB 投影的媒体链。"""

        def resolve_tmdb_identity(self, **kwargs):
            """记录 IMDb 投影调用并返回 TMDB 电影身份。"""
            captured["resolve"] = kwargs
            return {"id": 603, "media_type": MediaType.MOVIE}

        def recognize_media(self, **kwargs):
            """记录按投影后的 TMDB ID 识别。"""
            captured["recognize"] = kwargs
            return projected_media

        def recognize_by_meta(self, *_args, **_kwargs):
            """投影命中时不应回退按标题盲搜。"""
            pytest.fail("IMDb 投影已命中 TMDB，不应回退 recognize_by_meta")

    class _FakeDownloadChain:
        """记录最终提交下载的上下文。"""

        def download_single(self, **kwargs):
            """保存下载上下文并返回任务 ID。"""
            captured["download"] = kwargs
            return "did-imdb-1"

    monkeypatch.setattr(download_endpoint.settings, "RECOGNIZE_SOURCE", "themoviedb")
    monkeypatch.setattr(download_endpoint, "MediaChain", _FakeMediaChain)
    monkeypatch.setattr(download_endpoint, "DownloadChain", _FakeDownloadChain)

    resp = download_endpoint.add(
        torrent_in=schemas.TorrentInfo(
            title="The.Matrix.1999.1080p.BluRay",
            imdbid="TT0133093",
        ),
        current_user=SimpleNamespace(name="admin"),
    )

    assert resp.success is True
    assert resp.data == {"download_id": "did-imdb-1"}
    assert captured["resolve"]["imdbid"] == "tt0133093"
    assert captured["recognize"]["source"] == "themoviedb"
    assert captured["recognize"]["tmdbid"] == 603
    assert captured["recognize"]["mediaid"] == "603"
    assert captured["download"]["context"].media_info.tmdb_id == 603
    assert captured["download"]["context"].media_info.imdb_id == "tt0133093"


def test_up15b_download_add_projects_non_tmdb_source_and_falls_back_cleanly(monkeypatch):
    """显式非 TMDB 源在 TMDB 模式下尝试投影为主身份，投影失败时无污染回退原来源。"""
    captured = {"recognize_calls": []}
    fallback_media = MediaInfo(title="原始豆瓣片", type=MediaType.TV, douban_id="123456")

    class _FallbackMediaChain:
        """投影返回 None，验证回退原来源识别且不污染 metainfo。"""

        def resolve_tmdb_identity(self, **kwargs):
            """记录投影参数并模拟未找到映射。"""
            captured["resolve"] = kwargs
            return None

        def recognize_media(self, **kwargs):
            """保存回退后的识别参数。"""
            captured["recognize_calls"].append(kwargs)
            return fallback_media

    class _FakeDownloadChain:
        """记录下载上下文。"""

        @staticmethod
        def download_single(**kwargs):
            """返回固定下载 ID。"""
            captured["download"] = kwargs
            return "did-fallback-1"

    monkeypatch.setattr(download_endpoint.settings, "RECOGNIZE_SOURCE", "themoviedb")
    monkeypatch.setattr(download_endpoint, "MediaChain", _FallbackMediaChain)
    monkeypatch.setattr(download_endpoint, "DownloadChain", _FakeDownloadChain)

    resp = download_endpoint.add(
        torrent_in=schemas.TorrentInfo(title="测试剧集 2025"),
        doubanid="123456",
        current_user=SimpleNamespace(name="admin"),
    )

    assert resp.success is True
    assert captured["resolve"]["media_source"] == "douban"
    assert captured["resolve"]["media_id"] == "123456"
    assert len(captured["recognize_calls"]) == 1
    assert captured["recognize_calls"][0]["doubanid"] == "123456"
    assert captured["download"]["context"].media_info is fallback_media


def test_up15b_media_chain_get_tmdbinfo_by_imdbid(monkeypatch):
    """MediaChain.get_tmdbinfo_by_imdbid 应经 TMDB Find 接口精确解析电影/剧集并拦截非法 ID。"""
    closed = {"flag": False}

    class _FakeFind:
        """模拟 tmdbv3api Find 客户端。"""

        def __init__(self, language=None):
            self.language = language

        def find_by_imdb_id(self, imdb_id: str):
            """返回固定 IMDb 查找结果。"""
            if imdb_id == "tt0944947":
                return {
                    "movie_results": [],
                    "tv_results": [{"id": 1399, "name": "权力的游戏"}],
                }
            return {"movie_results": [], "tv_results": []}

        def close(self):
            """标记关闭会话。"""
            closed["flag"] = True

    from app.modules.themoviedb.tmdbv3api.objs import find as find_module

    monkeypatch.setattr(find_module, "Find", _FakeFind)
    chain = object.__new__(MediaChain)

    assert chain.get_tmdbinfo_by_imdbid("invalid-id") is None
    tv_info = chain.get_tmdbinfo_by_imdbid("TT0944947", mtype=MediaType.TV)
    assert tv_info is not None
    assert tv_info["id"] == 1399
    assert tv_info["media_type"] == MediaType.TV
    assert closed["flag"] is True
    assert tmdb_objs_pkg is not None


# ---------------------------------------------------------------------------
# [UP-16~21 P2] 6 项上游高价值小修
# ---------------------------------------------------------------------------


def test_up16_image_cache_path_keys_by_full_url_and_handles_root():
    """ImageHelper._prepare_cache_path 应按完整 URL 哈希防串图，且根路径不抛 ValueError。"""
    path_a = ImageHelper._prepare_cache_path("https://site-a.example.com/poster.jpg?id=1")
    path_b = ImageHelper._prepare_cache_path("https://site-b.example.com/poster.jpg?id=2")
    path_c = ImageHelper._prepare_cache_path("https://site-a.example.com/poster.jpg?id=2")
    root_path = ImageHelper._prepare_cache_path("https://img.example.com/")
    png_path = ImageHelper._prepare_cache_path("https://cdn.example.com/cover.png?v=3")

    assert path_a != path_b
    assert path_a != path_c
    assert path_a.startswith("proxy_") and path_a.endswith(".jpg")
    assert root_path.startswith("proxy_") and root_path.endswith(".jpg")
    assert png_path.startswith("proxy_") and png_path.endswith(".png")


def test_up17_douban_image_download_attaches_referer(monkeypatch):
    """下载 doubanio.com 图片时自动附加豆瓣 Referer，非豆瓣域名不附加。"""
    captured_kwargs: list[dict] = []

    class _FakeStreamCtx:
        """模拟返回 404 的流式上下文，仅用于捕获 RequestUtils 构造参数。"""

        def __enter__(self):
            return SimpleNamespace(status_code=404)

        def __exit__(self, *_args):
            return False

    class _FakeRequestUtils:
        """记录 RequestUtils 初始化参数。"""

        def __init__(self, **kwargs):
            captured_kwargs.append(kwargs)

        @staticmethod
        def get_stream(url: str):
            """返回空流上下文。"""
            return _FakeStreamCtx()

    monkeypatch.setattr(media_chain_module, "RequestUtils", _FakeRequestUtils)
    chain = object.__new__(MediaChain)
    fileitem = schemas.FileItem(storage="local", type="dir", path="/media/movie")

    chain._download_and_save_image(
        fileitem=fileitem,
        path=Path("/media/movie/poster.jpg"),
        url="https://img9.doubanio.com/view/photo/l/public/p12345.jpg",
    )
    chain._download_and_save_image(
        fileitem=fileitem,
        path=Path("/media/movie/backdrop.jpg"),
        url="https://image.tmdb.org/t/p/original/abc.jpg",
    )

    assert captured_kwargs[0]["referer"] == "https://movie.douban.com/"
    assert "referer" not in captured_kwargs[1]


def test_up18_tmdb_passes_15s_timeout_to_sync_and_async_clients():
    """TMDb 声明的 15 秒超时必须透传到同步 RequestUtils 与异步 AsyncRequestUtils。"""
    client = TMDb()
    try:
        assert client._timeout == 15
        assert client._req._timeout == 15
        assert client._async_req._timeout == 15
    finally:
        client.close()


def test_up19_jellyfin_get_user_skips_deprecated_folders_probe(monkeypatch):
    """Jellyfin.get_user 选管理员时不得再调用已废弃的 get_jellyfin_folders()。"""
    client = Jellyfin.__new__(Jellyfin)
    client._host = "http://jellyfin.local:8096/"
    client._apikey = "secret-key"
    client.user = None

    payload = [
        {"Id": "admin-full", "Name": "root", "Policy": {"IsAdministrator": True, "EnableAllFolders": True}},
    ]
    req = MagicMock()
    req.get_res.return_value = _FakeHttpResponse(payload)
    monkeypatch.setattr(client, "_request", lambda: req)
    monkeypatch.setattr(
        client,
        "get_jellyfin_folders",
        lambda: pytest.fail("不得调用已废弃的 get_jellyfin_folders()"),
    )

    assert client.get_user() == "admin-full"


def test_up20_qbittorrent_add_torrent_populates_seed_mode():
    """Qbittorrent.add_torrent 在传入 is_skip_checking 时应同步补充 seedMode。"""
    client = Qbittorrent.__new__(Qbittorrent)
    client.qbc = MagicMock()
    client.qbc.torrents_add.return_value = "Ok."
    client._category = False
    client._sequentail = False
    client._first_last_piece = False

    ok, _ = client.add_torrent(
        content=b"dummy-torrent",
        is_skip_checking=True,
    )
    assert ok is True
    call_kwargs = client.qbc.torrents_add.call_args.kwargs
    assert call_kwargs["is_skip_checking"] is True
    assert call_kwargs["seedMode"] is True

    client.qbc.torrents_add.reset_mock()
    client.add_torrent(
        content=b"dummy-torrent",
        is_skip_checking=False,
    )
    call_kwargs_false = client.qbc.torrents_add.call_args.kwargs
    assert call_kwargs_false["is_skip_checking"] is False
    assert call_kwargs_false["seedMode"] is False

    client.qbc.torrents_add.reset_mock()
    client.add_torrent(content=b"dummy-torrent")
    assert "seedMode" not in client.qbc.torrents_add.call_args.kwargs


@pytest.mark.parametrize(
    ("host", "key", "password", "enable_local", "expected"),
    [
        ("https://movie-pilot.org/cookiecloud", "", "", False, False),
        ("https://movie-pilot.org/cookiecloud", "uuid", "", False, False),
        ("https://movie-pilot.org/cookiecloud", " ", "pwd", False, False),
        ("", "uuid", "pwd", False, False),
        ("", "uuid", "pwd", True, True),
        ("https://movie-pilot.org/cookiecloud", "uuid", "pwd", False, True),
        ("", "", "", True, False),
    ],
)
def test_up21_scheduler_cookiecloud_configuration_guard(
    monkeypatch, host, key, password, enable_local, expected
):
    """未配置完整 CookieCloud 来源与凭据时应跳过定时注册，并监听凭据配置热重载。"""
    assert Scheduler.CONFIG_WATCH.issuperset(
        {
            "COOKIECLOUD_INTERVAL",
            "COOKIECLOUD_HOST",
            "COOKIECLOUD_KEY",
            "COOKIECLOUD_PASSWORD",
            "COOKIECLOUD_ENABLE_LOCAL",
        }
    )
    monkeypatch.setattr(settings, "COOKIECLOUD_HOST", host)
    monkeypatch.setattr(settings, "COOKIECLOUD_KEY", key)
    monkeypatch.setattr(settings, "COOKIECLOUD_PASSWORD", password)
    monkeypatch.setattr(settings, "COOKIECLOUD_ENABLE_LOCAL", enable_local)

    assert Scheduler._is_cookiecloud_configured() is expected


@pytest.mark.parametrize("configured", [False, True])
def test_up21_scheduler_init_skips_cookiecloud_job_when_unconfigured(
    monkeypatch, configured
):
    """Scheduler.init() 在 CookieCloud 未配置完整时只保留手动任务表项，不注册定时触发器。"""
    import threading
    from app import scheduler as scheduler_module

    fake_bg = MagicMock()
    monkeypatch.setattr(scheduler_module, "BackgroundScheduler", lambda **_kw: fake_bg)
    monkeypatch.setattr(scheduler_module.settings, "DEV", False)
    monkeypatch.setattr(scheduler_module.settings, "COOKIECLOUD_INTERVAL", 60)
    monkeypatch.setattr(
        scheduler_module.settings,
        "COOKIECLOUD_HOST",
        "https://cookie.example.com" if configured else "",
    )
    monkeypatch.setattr(
        scheduler_module.settings,
        "COOKIECLOUD_KEY",
        "demo-uuid" if configured else "",
    )
    monkeypatch.setattr(
        scheduler_module.settings,
        "COOKIECLOUD_PASSWORD",
        "demo-pwd" if configured else "",
    )
    monkeypatch.setattr(scheduler_module.settings, "COOKIECLOUD_ENABLE_LOCAL", False)
    monkeypatch.setattr(
        scheduler_module.ServiceConfigHelper,
        "get_mediaserver_configs",
        staticmethod(lambda: []),
    )

    sched = Scheduler.__new__(Scheduler)
    sched._scheduler = None
    sched._event = threading.Event()
    sched._lock = threading.RLock()
    sched._jobs = {}
    sched.stop = lambda: None
    sched.init_plugin_jobs = lambda: None
    sched.init_workflow_jobs = lambda: None
    sched._register_data_cleanup_job = lambda: None

    sched.init()

    assert "cookiecloud" in sched._jobs
    registered_ids = [call.kwargs.get("id") for call in fake_bg.add_job.call_args_list]
    assert ("cookiecloud" in registered_ids) is configured


def test_up15b_download_add_skips_tmdb_projection_when_recognize_source_is_douban(
    monkeypatch,
):
    """当全局 RECOGNIZE_SOURCE 不是 themoviedb 时，不强行将请求投影为 TMDB。"""
    captured = {}
    douban_media = MediaInfo(title="豆瓣电影", type=MediaType.MOVIE, douban_id="999")

    class _FakeMediaChain:
        """断言不调用 resolve_tmdb_identity，直接按原识别链路运行。"""

        def resolve_tmdb_identity(self, **_kwargs):
            """非 TMDB 全局识别源不应触发 TMDB 投影。"""
            pytest.fail("RECOGNIZE_SOURCE=douban 时不应强制投影 TMDB")

        def recognize_by_meta(self, metainfo, **kwargs):
            """记录按标题识别。"""
            captured["by_meta"] = kwargs
            return douban_media

    class _FakeDownloadChain:
        """模拟下载提交。"""

        @staticmethod
        def download_single(**_kwargs):
            """返回固定下载 ID。"""
            return "did-douban-1"

    monkeypatch.setattr(download_endpoint.settings, "RECOGNIZE_SOURCE", "douban")
    monkeypatch.setattr(download_endpoint, "MediaChain", _FakeMediaChain)
    monkeypatch.setattr(download_endpoint, "DownloadChain", _FakeDownloadChain)

    resp = download_endpoint.add(
        torrent_in=schemas.TorrentInfo(title="Some Movie 2024", imdbid="tt0133093"),
        current_user=SimpleNamespace(name="admin"),
    )

    assert resp.success is True
    assert "by_meta" in captured

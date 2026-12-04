import asyncio
from pathlib import Path

from sqlalchemy.ext.asyncio import async_sessionmaker, create_async_engine

from app import schemas
from app.api.endpoints import history as history_endpoint
from app.db import Base
from app.db.models.transferhistory import TransferHistory


class _FakePluginManager:
    """测试用插件管理器替身。"""

    def __init__(self, plugins: dict):
        self._running_plugins = plugins

    @property
    def running_plugins(self):
        return self._running_plugins


class _PlainPlugin:
    """未实现 resolve_transfer_strm_paths 的普通插件。"""


class _StrmResolverPlugin:
    """支持按 int id、str id 和 dest 批量解析 STRM 路径的插件。"""

    def resolve_transfer_strm_paths(self, items):
        return {
            1: "/strm/movies/Avatar.strm",
            "2": {
                "strm_path": "/strm/tv/Show/S01E01.strm",
                "cloud_path": "/115/tv/Show/S01E01.mkv",
            },
            "/media/DestKey.mkv": {
                "strm_path": "/strm/movies/DestKey.strm",
                "cloud_path": "  ",
            },
            4: "   ",
        }


class _BrokenPlugin:
    """调用 resolve_transfer_strm_paths 时抛出异常的插件。"""

    def resolve_transfer_strm_paths(self, items):
        raise RuntimeError("plugin failure")


def test_transfer_history_schema_accepts_optional_strm_and_cloud_paths():
    """TransferHistory Schema 应支持可选的 strm_path 和 cloud_path 字段。"""
    default_item = schemas.TransferHistory(id=1)
    assert default_item.strm_path is None
    assert default_item.cloud_path is None

    enriched_item = schemas.TransferHistory(
        id=2,
        strm_path="/strm/Movie.strm",
        cloud_path="/115/Movie.mkv",
    )
    assert enriched_item.strm_path == "/strm/Movie.strm"
    assert enriched_item.cloud_path == "/115/Movie.mkv"


def test_enrich_transfer_history_strm_batch_resolution(monkeypatch):
    """应通过已运行插件批量补齐 strm_path 和 cloud_path，支持 int id / str id / dest 键。"""
    monkeypatch.setattr(
        history_endpoint,
        "PluginManager",
        lambda: _FakePluginManager({"plain": _PlainPlugin(), "strm": _StrmResolverPlugin()}),
    )

    items = [
        {"id": 1, "dest": "/media/Avatar.mkv"},
        {"id": 2, "dest": "/media/Show/S01E01.mkv"},
        {"id": 3, "dest": "/media/DestKey.mkv"},
        {"id": 4, "dest": "/media/Blank.mkv"},
        {"id": 5, "dest": "/media/Unmatched.mkv"},
    ]

    result = history_endpoint._enrich_transfer_history_strm(items)

    assert result[0]["strm_path"] == "/strm/movies/Avatar.strm"
    assert "cloud_path" not in result[0]
    assert result[1]["strm_path"] == "/strm/tv/Show/S01E01.strm"
    assert result[1]["cloud_path"] == "/115/tv/Show/S01E01.mkv"
    assert result[2]["strm_path"] == "/strm/movies/DestKey.strm"
    assert "cloud_path" not in result[2]
    assert "strm_path" not in result[3]
    assert "strm_path" not in result[4]


def test_enrich_transfer_history_strm_without_plugins(monkeypatch):
    """无已运行插件或输入为空时应原样返回。"""
    monkeypatch.setattr(
        history_endpoint,
        "PluginManager",
        lambda: _FakePluginManager({}),
    )

    assert history_endpoint._enrich_transfer_history_strm([]) == []

    items = [{"id": 1, "dest": "/media/Avatar.mkv"}]
    result = history_endpoint._enrich_transfer_history_strm(items)
    assert result == [{"id": 1, "dest": "/media/Avatar.mkv"}]


def test_enrich_transfer_history_strm_isolates_plugin_exception(monkeypatch):
    """单个插件抛出异常时应跳过该插件，不影响后续插件与接口返回。"""
    monkeypatch.setattr(
        history_endpoint,
        "PluginManager",
        lambda: _FakePluginManager({"broken": _BrokenPlugin(), "strm": _StrmResolverPlugin()}),
    )

    items = [{"id": 1, "dest": "/media/Avatar.mkv"}]
    result = history_endpoint._enrich_transfer_history_strm(items)

    assert result[0]["strm_path"] == "/strm/movies/Avatar.strm"


def test_transfer_history_endpoint_enriches_strm_paths(tmp_path: Path, monkeypatch):
    """查询整理历史接口应在返回 list 前合并插件补齐的 strm_path 和 cloud_path。"""

    class _EndpointPlugin:
        def resolve_transfer_strm_paths(self, items):
            return {
                item["id"]: {
                    "strm_path": f"/strm/{item['title']}.strm",
                    "cloud_path": f"/115/{item['title']}.mkv",
                }
                for item in items
            }

    monkeypatch.setattr(
        history_endpoint,
        "PluginManager",
        lambda: _FakePluginManager({"strm": _EndpointPlugin()}),
    )

    async def run_case():
        engine = create_async_engine(f"sqlite+aiosqlite:///{tmp_path / 'history_strm.db'}")
        SessionFactory = async_sessionmaker(bind=engine)
        try:
            async with engine.begin() as conn:
                await conn.run_sync(Base.metadata.create_all)

            async with SessionFactory() as db:
                db.add(
                    TransferHistory(
                        src="/downloads/Dune.mkv",
                        dest="/media/Dune.mkv",
                        title="Dune",
                        status=True,
                        date="2026-06-01 00:00:00",
                    )
                )
                await db.commit()

            async with SessionFactory() as db:
                return await history_endpoint.transfer_history(db=db, _=None)
        finally:
            await engine.dispose()

    response = asyncio.run(run_case())

    assert response.success is True
    assert response.data["total"] == 1
    assert response.data["list"][0]["strm_path"] == "/strm/Dune.strm"
    assert response.data["list"][0]["cloud_path"] == "/115/Dune.mkv"

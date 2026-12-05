"""订阅分享服务端检索（分享人、说明、我的分享、多维筛选与缓存）测试。"""

import asyncio
from unittest.mock import AsyncMock, Mock

import pytest

from app.api.endpoints.subscribe import subscribe_shares as subscribe_shares_endpoint
from app.core.config import settings
from app.helper.server import MoviePilotServerHelper


def _json_resp(payload, status_code: int = 200):
    """构造带 JSON 返回值的 HTTP 响应替身。"""
    resp = Mock(status_code=status_code)
    resp.json.return_value = payload
    return resp


def _sample_catalog():
    """构造跨页、多分享人、多评分的订阅分享目录样本。"""
    return [
        {
            "id": 101,
            "share_title": "葬送的芙莉莲 S01",
            "name": "葬送的芙莉莲",
            "share_comment": "简日双语高码洗版",
            "share_user": "NEST",
            "share_uid": "uid-nest-1",
            "vote": 9.2,
            "count": 88,
            "date": "2026-12-01 10:00:00",
            "description": "勇者一行冒险结束后",
        },
        {
            "id": 102,
            "share_title": "NEST 特别篇",
            "name": "NEST Special",
            "share_comment": "普通字幕",
            "share_user": "Alice",
            "share_uid": "uid-alice",
            "vote": 7.5,
            "count": 120,
            "date": "2026-12-03 10:00:00",
            "description": "标题包含 NEST 但作者不是 NEST",
        },
        {
            "id": 103,
            "share_title": "迷宫饭 S01",
            "name": "迷宫饭",
            "share_comment": "BD Remux 收藏",
            "share_user": "ft4072163",
            "share_uid": "uid-ft",
            "vote": 8.9,
            "count": 210,
            "date": "2026-12-02 10:00:00",
            "description": "地下城美食冒险",
        },
        {
            "id": 104,
            "share_title": "孤独摇滚 S01",
            "name": "孤独摇滚",
            "share_comment": "高码无损音轨",
            "share_user": "nest",
            "share_uid": "uid-current-device",
            "vote": 9.5,
            "count": 45,
            "date": "2026-12-04 10:00:00",
            "description": "社恐吉他手组乐队",
        },
    ]


@pytest.fixture(autouse=True)
def _reset_share_cache(monkeypatch):
    """每条用例前后清空订阅分享缓存并开启共享开关。"""
    monkeypatch.setattr(settings, "SUBSCRIBE_STATISTIC_SHARE", True)
    MoviePilotServerHelper._clear_subscribe_share_cache()
    yield
    MoviePilotServerHelper._clear_subscribe_share_cache()


def test_default_browse_keeps_direct_upstream_passthrough(monkeypatch):
    """未携带关键字、分享人或归属筛选时应直接透传上游单页查询。"""
    sample = _sample_catalog()[:2]
    mock_fetch = AsyncMock(return_value=_json_resp(sample))
    monkeypatch.setattr(MoviePilotServerHelper, "async_subscribe_shares", mock_fetch)

    result = asyncio.run(
        MoviePilotServerHelper.async_get_subscribe_shares(page=2, count=30, sort_type="count")
    )

    assert result == sample
    assert mock_fetch.await_count == 1
    assert mock_fetch.await_args.args[0] == {
        "page": 2,
        "count": 30,
        "sort_type": "count",
        "name": None,
    }


def test_share_user_exact_filter_excludes_title_only_collisions(monkeypatch):
    """点击分享达人按 share_user 筛选时应大小写不敏感精确匹配作者，不混入同名标题。"""
    catalog = _sample_catalog()
    mock_fetch = AsyncMock(return_value=_json_resp(catalog))
    monkeypatch.setattr(MoviePilotServerHelper, "async_subscribe_shares", mock_fetch)

    result = asyncio.run(
        MoviePilotServerHelper.async_get_subscribe_shares(
            name="NEST",
            share_user="NEST",
            sort_type="rating",
        )
    )

    assert [item["id"] for item in result] == [104, 101]
    assert mock_fetch.await_count == 1


def test_keyword_search_matches_title_comment_sharer_and_description(monkeypatch):
    """自由关键字搜索应覆盖分享标题、片名、说明、分享人昵称与简介。"""
    catalog = _sample_catalog()
    mock_fetch = AsyncMock(return_value=_json_resp(catalog))
    monkeypatch.setattr(MoviePilotServerHelper, "async_subscribe_shares", mock_fetch)

    by_user = asyncio.run(MoviePilotServerHelper.async_get_subscribe_shares(name="ft4072163"))
    assert [item["id"] for item in by_user] == [103]

    by_comment = asyncio.run(MoviePilotServerHelper.async_get_subscribe_shares(name="高码"))
    assert [item["id"] for item in by_comment] == [104, 101]

    by_desc = asyncio.run(MoviePilotServerHelper.async_get_subscribe_shares(name="社恐吉他手"))
    assert [item["id"] for item in by_desc] == [104]

    # 全量目录已被缓存，多次不同关键字检索不重复打中心端
    assert mock_fetch.await_count == 1


def test_mine_endpoint_resolves_current_uid_and_supports_pagination_and_filters(monkeypatch):
    """GET /subscribe/shares?mine=true 应自动用当前实例 UUID 跨页检索并支持评分与排序。"""
    page1 = [
        {"id": idx, "share_title": f"他人 {idx}", "share_user": "Other", "share_uid": "other", "vote": 8.0}
        for idx in range(1, 101)
    ]
    page2 = [
        {
            "id": 201,
            "share_title": "我的高分分享",
            "share_user": "NEST",
            "share_uid": "uid-current-device",
            "vote": 9.1,
            "count": 50,
            "date": "2026-12-01 00:00:00",
        },
        {
            "id": 202,
            "share_title": "我的低分分享",
            "share_user": "NEST",
            "share_uid": "uid-current-device",
            "vote": 6.0,
            "count": 10,
            "date": "2026-12-02 00:00:00",
        },
    ]
    seen_params = []

    async def fake_async_shares(params):
        seen_params.append(dict(params))
        if params["page"] == 1:
            return _json_resp(page1)
        if params["page"] == 2:
            return _json_resp(page2)
        return _json_resp([])

    monkeypatch.setattr(MoviePilotServerHelper, "async_subscribe_shares", fake_async_shares)
    monkeypatch.setattr(MoviePilotServerHelper, "get_user_uuid", classmethod(lambda cls: "uid-current-device"))

    all_mine = asyncio.run(
        subscribe_shares_endpoint(mine=True, page=1, count=1, sort_type="count", _=None)
    )
    assert [item["id"] for item in all_mine] == [201]

    page2_mine = asyncio.run(
        subscribe_shares_endpoint(mine=True, page=2, count=1, sort_type="count", _=None)
    )
    assert [item["id"] for item in page2_mine] == [202]

    high_rated = asyncio.run(
        subscribe_shares_endpoint(mine=True, min_rating=8.0, genre_id=16, _=None)
    )
    assert [item["id"] for item in high_rated] == [201]
    assert any(p.get("genre_id") == 16 for p in seen_params)


def test_mine_endpoint_returns_empty_when_user_uuid_missing(monkeypatch):
    """无法获取当前实例 UUID 时，mine=true 必须返回空列表而非误返回全站分享。"""
    mock_fetch = AsyncMock(return_value=_json_resp(_sample_catalog()))
    monkeypatch.setattr(MoviePilotServerHelper, "async_subscribe_shares", mock_fetch)
    monkeypatch.setattr(MoviePilotServerHelper, "get_user_uuid", classmethod(lambda cls: ""))

    result = asyncio.run(subscribe_shares_endpoint(mine=True, _=None))

    assert result == []
    assert mock_fetch.await_count == 0


def test_truncated_catalog_merges_upstream_name_matches_and_sync_works(monkeypatch):
    """当目录触达页数上限时，自由搜索应合并上游 name 查询结果并按 ID 去重。"""
    monkeypatch.setattr(MoviePilotServerHelper, "_SUBSCRIBE_SHARE_CATALOG_PAGE_SIZE", 2)
    monkeypatch.setattr(MoviePilotServerHelper, "_SUBSCRIBE_SHARE_CATALOG_MAX_PAGES", 1)

    def fake_sync_shares(params):
        if params.get("name") == "冷门神作":
            return _json_resp([
                {
                    "id": 999,
                    "share_title": "冷门神作 S01",
                    "share_user": "OldSharer",
                    "share_uid": "u-old",
                    "vote": 8.8,
                    "count": 3,
                    "date": "2025-01-01 00:00:00",
                }
            ])
        return _json_resp(_sample_catalog()[:2])

    monkeypatch.setattr(MoviePilotServerHelper, "subscribe_shares", fake_sync_shares)

    result = MoviePilotServerHelper.get_subscribe_shares(name="冷门神作")
    assert [item["id"] for item in result] == [999]

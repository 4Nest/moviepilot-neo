import json
from types import SimpleNamespace

import httpx
import pytest
from fastapi import FastAPI

from app.api.endpoints import download as download_endpoint
from app.api.endpoints import mcp as mcp_endpoint
from app.chain.download import DownloadChain
from app.chain.subscribe import SubscribeChain
from app.core.config import settings
from app.core.context import MediaInfo
from app.core.event import eventmanager
from app.db.subscribe_oper import SubscribeOper
from app.schemas.types import MediaType
from app.schemas.transfer import DownloaderTorrent

pytestmark = pytest.mark.anyio

TEST_API_KEY = "mcp-test-api-key"


@pytest.fixture()
def anyio_backend():
    return "asyncio"


@pytest.fixture()
def mcp_app(monkeypatch):
    monkeypatch.setattr(settings, "API_TOKEN", TEST_API_KEY)

    app = FastAPI()
    app.include_router(mcp_endpoint.router, prefix="/mcp")
    return app


@pytest.fixture()
def auth_headers():
    return {"X-API-KEY": TEST_API_KEY}


def make_client(app):
    return httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app),
        base_url="http://testserver",
    )


def make_rpc(method, params=None, request_id=1):
    body = {"jsonrpc": "2.0", "method": method, "id": request_id}
    if params is not None:
        body["params"] = params
    return body


class _FakeColumn:
    def __init__(self, name):
        self.name = name


class _FakeSubscribe:
    """模拟订阅 ORM 实例，提供 _model_to_dict 所需的最小结构"""

    __table__ = SimpleNamespace(columns=[_FakeColumn("id"), _FakeColumn("name"), _FakeColumn("state")])

    def __init__(self, sid=1, name="测试剧集", state="R"):
        self.id = sid
        self.name = name
        self.state = state


async def test_initialize_negotiates_supported_version(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("initialize", {
                "protocolVersion": "2024-11-05",
                "clientInfo": {"name": "test-client"},
            }),
        )
    assert response.status_code == 200
    result = response.json()["result"]
    assert result["protocolVersion"] == "2024-11-05"
    assert result["serverInfo"]["name"] == "MoviePilot"
    assert result["capabilities"]["tools"]["listChanged"] is False


async def test_initialize_falls_back_to_default_version(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("initialize", {"protocolVersion": "1900-01-01"}),
        )
    assert response.status_code == 200
    assert response.json()["result"]["protocolVersion"] == mcp_endpoint.MCP_PROTOCOL_VERSION


async def test_initialized_notification_returns_204(mcp_app, auth_headers):
    body = {"jsonrpc": "2.0", "method": "notifications/initialized"}
    async with make_client(mcp_app) as client:
        response = await client.post("/mcp", headers=auth_headers, json=body)
    assert response.status_code == 204


async def test_tools_list_returns_registered_tools(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp", headers=auth_headers, json=make_rpc("tools/list")
        )
    assert response.status_code == 200
    tools = response.json()["result"]["tools"]
    names = {tool["name"] for tool in tools}
    assert names == {tool.name for tool in mcp_endpoint.MCP_TOOLS}
    for tool in tools:
        assert tool["description"]
        assert tool["inputSchema"]["type"] == "object"


async def test_tools_call_subscribe_list(mcp_app, auth_headers, monkeypatch):
    monkeypatch.setattr(
        SubscribeOper, "list",
        lambda self, state=None: [_FakeSubscribe(sid=7, state=state or "R")],
    )
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "subscribe.list", "arguments": {"state": "P"}}),
        )
    assert response.status_code == 200
    result = response.json()["result"]
    assert "isError" not in result
    payload = json.loads(result["content"][0]["text"])
    assert payload == [{"id": 7, "name": "测试剧集", "state": "P"}]


async def test_tools_call_subscribe_add(mcp_app, auth_headers, monkeypatch):
    captured = {}

    async def fake_async_add(self, **kwargs):
        captured.update(kwargs)
        return 42, "添加订阅成功"

    monkeypatch.setattr(SubscribeChain, "async_add", fake_async_add)
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "subscribe.add",
                "arguments": {"title": "庆余年", "season": 2, "tmdbid": 106379},
            }),
        )
    assert response.status_code == 200
    result = response.json()["result"]
    payload = json.loads(result["content"][0]["text"])
    assert payload == {"success": True, "id": 42, "message": "添加订阅成功"}
    assert captured["title"] == "庆余年"
    assert captured["season"] == 2
    assert captured["tmdbid"] == 106379
    assert captured["exist_ok"] is True
    assert captured["username"] == settings.SUPERUSER


async def test_tools_call_subscribe_delete_sends_event(mcp_app, auth_headers, monkeypatch):
    events = []
    monkeypatch.setattr(SubscribeOper, "get", lambda self, sid: _FakeSubscribe(sid=sid))
    monkeypatch.setattr(SubscribeOper, "delete", lambda self, sid: None)

    async def fake_send_event(etype, data):
        events.append((etype, data))

    monkeypatch.setattr(eventmanager, "async_send_event", fake_send_event)
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "subscribe.delete", "arguments": {"id": 9}}),
        )
    assert response.status_code == 200
    payload = json.loads(response.json()["result"]["content"][0]["text"])
    assert payload == {"success": True, "id": 9}
    assert len(events) == 1
    assert events[0][1]["subscribe_id"] == 9


async def test_tools_call_download_list(mcp_app, auth_headers, monkeypatch):
    monkeypatch.setattr(
        DownloadChain, "downloading",
        lambda self, name=None: [DownloaderTorrent(hash="abc", title="测试种子", progress=50.0)],
    )
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "download.list", "arguments": {}}),
        )
    assert response.status_code == 200
    payload = json.loads(response.json()["result"]["content"][0]["text"])
    assert payload[0]["hash"] == "abc"
    assert payload[0]["progress"] == 50.0


async def test_tools_call_download_control_validates_action(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "download.control",
                "arguments": {"hash": "abc", "action": "explode"},
            }),
        )
    assert response.status_code == 400
    assert response.json()["error"]["code"] == -32602


async def test_tools_call_download_add(mcp_app, auth_headers, monkeypatch):
    captured = {}

    class FakeMediaChain:
        """返回固定剧集识别结果。"""

        def recognize_by_meta(self, metainfo, **kwargs):
            """记录自动提取的磁力链标题。"""
            captured["metainfo"] = metainfo
            return MediaInfo(title="Frieren", type=MediaType.TV)

    class FakeDownloadChain:
        """模拟 MCP 手动下载任务提交。"""

        def download_single(self, **kwargs):
            """记录下载用户并返回任务ID。"""
            captured["download"] = kwargs
            return "download-mcp"

    monkeypatch.setattr(download_endpoint, "MediaChain", FakeMediaChain)
    monkeypatch.setattr(download_endpoint, "DownloadChain", FakeDownloadChain)
    magnet = (
        "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
        "&dn=Frieren.S01E01.1080p"
    )
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "download.add",
                "arguments": {"enclosure": magnet},
            }),
        )

    assert response.status_code == 200
    result = response.json()["result"]
    assert "isError" not in result
    payload = json.loads(result["content"][0]["text"])
    assert payload == {
        "success": True,
        "message": None,
        "data": {"download_id": "download-mcp"},
    }
    assert captured["metainfo"].org_string == "Frieren.S01E01.1080p"
    assert captured["download"]["username"] == settings.SUPERUSER


async def test_tools_call_download_add_passes_site_metadata_for_pt_url(
    mcp_app, auth_headers, monkeypatch
):
    """MCP download.add 应支持透传可选站点元数据供后端同站认证回填，同时不要求客户端传递 Cookie。"""
    captured = {}

    class FakeMediaChain:
        def recognize_by_meta(self, metainfo, **kwargs):
            return MediaInfo(title="药屋少女的呢喃", type=MediaType.TV)

    class FakeDownloadChain:
        def download_single(self, **kwargs):
            captured["context"] = kwargs["context"]
            return "download-audiences"

    monkeypatch.setattr(download_endpoint, "MediaChain", FakeMediaChain)
    monkeypatch.setattr(download_endpoint, "DownloadChain", FakeDownloadChain)

    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "download.add",
                "arguments": {
                    "enclosure": "https://audiences.me/download.php?id=754276",
                    "title": "药屋少女的呢喃 S01E58",
                    "site": 12,
                    "site_name": "观众",
                    "page_url": "https://audiences.me/details.php?id=754276",
                },
            }),
        )

    assert response.status_code == 200
    payload = json.loads(response.json()["result"]["content"][0]["text"])
    assert payload["success"] is True
    assert payload["data"] == {"download_id": "download-audiences"}
    torrent = captured["context"].torrent_info
    assert torrent.site == 12
    assert torrent.site_name == "观众"
    assert torrent.page_url == "https://audiences.me/details.php?id=754276"
    assert torrent.enclosure == "https://audiences.me/download.php?id=754276"


async def test_tools_call_download_add_requires_content(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "download.add", "arguments": {}}),
        )

    assert response.status_code == 400
    error = response.json()["error"]
    assert error["code"] == -32602
    assert "enclosure 与 torrent_content 至少提供一个" in error["data"]


async def test_tools_call_unknown_tool_returns_invalid_params(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "no.such.tool", "arguments": {}}),
        )
    assert response.status_code == 400
    assert response.json()["error"]["code"] == -32602


async def test_tools_call_handler_error_returns_is_error(mcp_app, auth_headers, monkeypatch):
    def boom(self, name=None):
        raise RuntimeError("下载器连接失败")

    monkeypatch.setattr(DownloadChain, "downloading", boom)
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "download.list", "arguments": {}}),
        )
    assert response.status_code == 200
    result = response.json()["result"]
    assert result["isError"] is True
    assert "下载器连接失败" in result["content"][0]["text"]


async def test_unknown_method_returns_method_not_found(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp", headers=auth_headers, json=make_rpc("unknown/method")
        )
    assert response.status_code == 200
    error = response.json()["error"]
    assert error["code"] == -32601


async def test_invalid_jsonrpc_envelope_rejected(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp", headers=auth_headers, json={"method": "tools/list"}
        )
    assert response.status_code == 400
    assert response.json()["error"]["code"] == -32600


async def test_mcp_requires_api_key(mcp_app):
    async with make_client(mcp_app) as client:
        response = await client.post("/mcp", json=make_rpc("ping"))
    assert response.status_code == 401


async def test_ping(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post("/mcp", headers=auth_headers, json=make_rpc("ping"))
    assert response.status_code == 200
    assert response.json()["result"] == {}


async def test_rest_tools_and_call(mcp_app, auth_headers, monkeypatch):
    monkeypatch.setattr(SubscribeOper, "list", lambda self, state=None: [])
    async with make_client(mcp_app) as client:
        tools_response = await client.get("/mcp/tools", headers=auth_headers)
        assert tools_response.status_code == 200
        assert any(tool["name"] == "subscribe.list" for tool in tools_response.json())

        call_response = await client.post(
            "/mcp/tools/call",
            headers=auth_headers,
            json={"tool_name": "subscribe.list", "arguments": {}},
        )
    assert call_response.status_code == 200
    body = call_response.json()
    assert body["success"] is True
    assert json.loads(body["data"]["result"]) == []


async def test_rest_call_unknown_tool_fails_gracefully(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        response = await client.post(
            "/mcp/tools/call",
            headers=auth_headers,
            json={"tool_name": "no.such.tool", "arguments": {}},
        )
    assert response.status_code == 200
    assert response.json()["success"] is False


async def test_auth_supports_bearer_and_query_param_and_rejects_empty_token(mcp_app, monkeypatch):
    async with make_client(mcp_app) as client:
        r_bearer = await client.post(
            "/mcp",
            headers={"Authorization": f"Bearer {TEST_API_KEY}"},
            json=make_rpc("ping"),
        )
        assert r_bearer.status_code == 200
        assert r_bearer.json()["result"] == {}

        r_query = await client.post(f"/mcp?apikey={TEST_API_KEY}", json=make_rpc("ping"))
        assert r_query.status_code == 200

        r_bad = await client.post(
            "/mcp",
            headers={"Authorization": "Bearer wrong-key"},
            json=make_rpc("ping"),
        )
        assert r_bad.status_code == 401

        r_get = await client.get("/mcp", headers={"Authorization": f"Bearer {TEST_API_KEY}"})
        assert r_get.status_code == 405
        assert "POST" in r_get.headers.get("allow", "")

        monkeypatch.setattr(settings, "API_TOKEN", "")
        r_empty = await client.post("/mcp", headers={"X-API-KEY": ""}, json=make_rpc("ping"))
        assert r_empty.status_code == 401


async def test_generic_notifications_return_204_and_id_rejected(mcp_app, auth_headers):
    async with make_client(mcp_app) as client:
        r_ok = await client.post(
            "/mcp",
            headers=auth_headers,
            json={"jsonrpc": "2.0", "method": "notifications/cancelled", "params": {"requestId": 1}},
        )
        assert r_ok.status_code == 204

        r_bad = await client.post(
            "/mcp",
            headers=auth_headers,
            json={"jsonrpc": "2.0", "id": 9, "method": "notifications/cancelled"},
        )
        assert r_bad.status_code == 400
        assert r_bad.json()["error"]["code"] == -32600


async def test_tools_annotations_and_underscore_alias(mcp_app, auth_headers, monkeypatch):
    monkeypatch.setattr(SubscribeOper, "list", lambda self, state=None: [_FakeSubscribe(sid=3)])
    async with make_client(mcp_app) as client:
        resp = await client.post("/mcp", headers=auth_headers, json=make_rpc("tools/list"))
        tools = {t["name"]: t for t in resp.json()["result"]["tools"]}
        assert len(tools) >= 22
        assert tools["media.recognize"]["annotations"]["readOnlyHint"] is True
        assert tools["subscribe.delete"]["annotations"]["destructiveHint"] is True
        assert tools["download.control"]["annotations"]["destructiveHint"] is True

        # 下划线别名在 JSON-RPC 和 REST 均透明兼容
        alias_rpc = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "subscribe_list", "arguments": {"compact": True}}),
        )
        assert alias_rpc.status_code == 200
        assert json.loads(alias_rpc.json()["result"]["content"][0]["text"])[0]["id"] == 3

        alias_rest = await client.get("/mcp/tools/media_recognize", headers=auth_headers)
        assert alias_rest.status_code == 200
        assert alias_rest.json()["name"] == "media.recognize"


async def test_media_recognize_exists_and_torrent_search(mcp_app, auth_headers, monkeypatch):
    from app.chain.media import MediaChain
    from app.chain.search import SearchChain
    from app.core.context import Context, TorrentInfo
    from app.core.metainfo import MetaInfo
    from app.schemas.mediaserver import ExistMediaInfo

    sample_media = MediaInfo(title="现在就出发", year="2023", type=MediaType.TV, tmdb_id=231620)
    monkeypatch.setattr(MediaChain, "recognize_by_meta", lambda self, meta, source=None: sample_media)
    monkeypatch.setattr(MediaChain, "recognize_media", lambda self, **kw: sample_media)
    monkeypatch.setattr(
        MediaChain,
        "media_exists",
        lambda self, mediainfo, server=None: ExistMediaInfo(
            type=MediaType.TV, seasons={4: [1, 2, 3]}, server="Emby", server_type="emby", itemid="item-1"
        ),
    )
    sample_meta = MetaInfo("Natural High S04E14 Plus 2026 1080p TX WEB-DL H265 AAC-ADWeb")
    sample_torrent = TorrentInfo(
        site=1,
        site_name="观众",
        title=sample_meta.org_string,
        description="现在就出发 第四季 加更",
        size=1024 * 1024 * 300,
        seeders=50,
        downloadvolumefactor=0.5,
        uploadvolumefactor=1.0,
        enclosure="https://example.com/1.torrent",
        page_url="https://example.com/details/1",
    )
    monkeypatch.setattr(
        SearchChain,
        "search_by_id",
        lambda self, **kw: [Context(meta_info=sample_meta, media_info=sample_media, torrent_info=sample_torrent)],
    )

    async with make_client(mcp_app) as client:
        r_rec = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "media.recognize",
                "arguments": {"title": sample_meta.org_string},
            }),
        )
        assert r_rec.status_code == 200
        rec_body = r_rec.json()["result"]["structuredContent"]
        assert rec_body["recognized"] is True
        assert rec_body["meta"]["content_variant"] == "Plus"
        assert rec_body["media"]["tmdb_id"] == 231620

        r_ex = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "media.exists",
                "arguments": {"tmdbid": 231620, "type": "电视剧", "season": 4},
            }),
        )
        assert r_ex.status_code == 200
        ex_body = r_ex.json()["result"]["structuredContent"]
        assert ex_body["exists"] is True
        assert ex_body["seasons"] == {"4": [1, 2, 3]}

        r_ts = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "torrent.search",
                "arguments": {"tmdbid": 231620, "type": "电视剧", "season": 4, "limit": 10},
            }),
        )
        assert r_ts.status_code == 200
        ts_body = r_ts.json()["result"]["structuredContent"]
        assert ts_body["returned"] == 1
        assert ts_body["items"][0]["content_variant"] == "Plus"
        assert ts_body["items"][0]["site_name"] == "观众"


async def test_subscribe_add_update_and_search_with_variants(mcp_app, auth_headers, monkeypatch):
    captured_add = {}
    captured_update = {}
    events = []

    async def fake_async_add(self, **kwargs):
        captured_add.update(kwargs)
        return 88, "添加成功"

    class _FullFakeSub:
        __table__ = SimpleNamespace(
            columns=[
                _FakeColumn(c)
                for c in ("id", "name", "year", "type", "season", "tmdbid", "state", "include_variants", "include_variant_types")
            ]
        )

        def __init__(self, sid=88, state="R", include_variants=1, include_variant_types=None):
            self.id = sid
            self.name = "现在就出发"
            self.year = "2023"
            self.type = "电视剧"
            self.season = 4
            self.tmdbid = 231620
            self.state = state
            self.include_variants = include_variants
            self.include_variant_types = include_variant_types or ["Plus"]

    monkeypatch.setattr(SubscribeChain, "async_add", fake_async_add)
    monkeypatch.setattr(SubscribeOper, "get", lambda self, sid: _FullFakeSub(sid=sid))
    monkeypatch.setattr(SubscribeOper, "update", lambda self, sid, data: captured_update.update({"sid": sid, "data": data}))
    monkeypatch.setattr(eventmanager, "async_send_event", lambda etype, data: _async_append(events, (etype, data)))
    monkeypatch.setattr(mcp_endpoint, "_spawn_background_task", lambda coro, label: coro.close())

    async with make_client(mcp_app) as client:
        r_add = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "subscribe.add",
                "arguments": {
                    "title": "现在就出发",
                    "type": "电视剧",
                    "season": 4,
                    "tmdbid": 231620,
                    "include_variants": True,
                    "include_variant_types": ["Plus", "plus", "Special"],
                },
            }),
        )
        assert r_add.status_code == 200
        assert captured_add["include_variants"] == 1
        assert captured_add["include_variant_types"] == ["Plus", "Special"]

        r_upd = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "subscribe.update",
                "arguments": {"id": 88, "state": "P", "include_variant_types": ["Plus", "Pilot"]},
            }),
        )
        assert r_upd.status_code == 200
        assert captured_update["sid"] == 88
        assert captured_update["data"]["state"] == "P"
        assert captured_update["data"]["include_variant_types"] == ["Plus", "Pilot"]
        assert len(events) == 1

        # 非白名单字段被安全拒绝
        r_bad_field = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "subscribe.update",
                "arguments": {"id": 88, "username": "hacker"},
            }),
        )
        assert r_bad_field.status_code == 400
        assert r_bad_field.json()["error"]["code"] == -32602

        r_search = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {
                "name": "subscribe.search",
                "arguments": {"id": 88, "force_search": True},
            }),
        )
        assert r_search.status_code == 200
        assert r_search.json()["result"]["structuredContent"]["triggered"] is True


async def _async_append(lst, item):
    lst.append(item)


async def test_transfer_site_workflow_logs_resources_and_prompts(mcp_app, auth_headers, monkeypatch):
    from app import schemas
    from app.api.endpoints import transfer as transfer_ep
    from app.chain.transfer import TransferChain
    from app.chain.workflow import WorkflowChain
    from app.db.downloadhistory_oper import DownloadHistoryOper
    from app.db.site_oper import SiteOper
    from app.db.transferhistory_oper import TransferHistoryOper
    from app.db.workflow_oper import WorkflowOper
    from app.helper.log import LogHelper

    monkeypatch.setattr(
        transfer_ep,
        "preview_name",
        lambda **kw: schemas.Response(
            success=True,
            data={"rename_path": "现在就出发 (2023) {tmdb-231620}/Season 04/现在就出发 - S04E14 - 1080p [Plus].mkv", "content_variant": "Plus"},
        ),
    )

    async def fake_th_page(self, page=1, count=30, status=None):
        return [{"id": 1, "title": "现在就出发", "status": False, "errmsg": "文件已存在"}]

    monkeypatch.setattr(TransferHistoryOper, "async_list_by_page", fake_th_page)
    monkeypatch.setattr(DownloadHistoryOper, "list_by_page", lambda self, page=1, count=30: [{"id": 2, "title": "现在就出发"}])
    monkeypatch.setattr(
        SiteOper,
        "list",
        lambda self: [{
            "id": 1,
            "name": "观众",
            "domain": "audiences.me",
            "is_active": True,
            "pri": 1,
            "cookie": "SUPER_SECRET_COOKIE=xyz",
            "apikey": "SECRET_KEY",
            "token": "SECRET_TOK",
        }],
    )
    monkeypatch.setattr(SiteOper, "list_active", lambda self: [{"id": 1, "name": "观众", "domain": "audiences.me", "is_active": True}])
    monkeypatch.setattr(WorkflowOper, "list", lambda self: [{"id": 5, "name": "自动补全", "state": "W"}])
    monkeypatch.setattr(WorkflowOper, "get", lambda self, wid: SimpleNamespace(id=wid, name="自动补全"))
    monkeypatch.setattr(WorkflowChain, "process", staticmethod(lambda workflow_id, from_begin=True: (True, "执行完成")))
    monkeypatch.setattr(SubscribeOper, "list", lambda self, state=None: [_FakeSubscribe(sid=1, state="R")])
    monkeypatch.setattr(DownloadChain, "downloading", lambda self, name=None: [])
    monkeypatch.setattr(TransferChain, "get_queue_tasks", lambda self: [])

    async def fake_logs(self, **kw):
        return schemas.LogQueryResponse(
            scope=kw.get("scope") or "all",
            has_more=False,
            items=[
                schemas.LogRecordItem(
                    seq=1,
                    timestamp="2026-12-07 15:00:00,000",
                    epoch_ms=1796626800000,
                    level="ERROR",
                    scope="transfer",
                    source="transhandler.py",
                    message="测试错误",
                    raw="ERROR: 2026-12-07 15:00:00,000 transhandler.py - 测试错误",
                )
            ],
        )

    monkeypatch.setattr(LogHelper, "async_query", fake_logs)

    async with make_client(mcp_app) as client:
        # transfer.preview + history + queue + download.history
        r_prev = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "transfer.preview", "arguments": {"title": "Natural High S04E14 Plus"}}),
        )
        assert r_prev.json()["result"]["structuredContent"]["data"]["content_variant"] == "Plus"

        r_th = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "transfer.history", "arguments": {"status": False}}),
        )
        assert r_th.json()["result"]["structuredContent"]["items"][0]["errmsg"] == "文件已存在"

        r_dh = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "download.history", "arguments": {"page": 1, "count": 5}}),
        )
        assert r_dh.json()["result"]["structuredContent"]["count"] == 1

        # site.list 必须严格脱敏，不含任何 cookie / apikey / token 原文
        r_site = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "site.list", "arguments": {}}),
        )
        site_raw_text = r_site.json()["result"]["content"][0]["text"]
        assert "SUPER_SECRET_COOKIE" not in site_raw_text
        assert "SECRET_KEY" not in site_raw_text
        assert "SECRET_TOK" not in site_raw_text
        assert json.loads(site_raw_text)["sites"][0]["cookie_configured"] is True

        # workflow.list & workflow.run & system.logs
        r_wf = await client.post("/mcp", headers=auth_headers, json=make_rpc("tools/call", {"name": "workflow.run", "arguments": {"id": 5}}))
        assert r_wf.json()["result"]["structuredContent"]["success"] is True

        r_logs = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("tools/call", {"name": "system.logs", "arguments": {"scope": "transfer", "level": "ERROR"}}),
        )
        assert r_logs.json()["result"]["structuredContent"]["items"][0]["message"] == "测试错误"
        assert r_logs.json()["result"]["structuredContent"]["items"][0]["source"] == "transhandler.py"

        # resources/list & resources/read & REST /resources
        r_res_list = await client.post("/mcp", headers=auth_headers, json=make_rpc("resources/list"))
        uris = {r["uri"] for r in r_res_list.json()["result"]["resources"]}
        assert "moviepilot://system/status" in uris
        assert "moviepilot://sites/status" in uris

        r_res_read = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("resources/read", {"uri": "moviepilot://sites/status"}),
        )
        res_text = r_res_read.json()["result"]["contents"][0]["text"]
        assert "SUPER_SECRET_COOKIE" not in res_text

        # prompts/list & prompts/get & REST /prompts
        r_pr_list = await client.post("/mcp", headers=auth_headers, json=make_rpc("prompts/list"))
        pnames = {p["name"] for p in r_pr_list.json()["result"]["prompts"]}
        assert {"diagnose_subscribe", "search_and_subscribe", "check_transfer_failures"} <= pnames

        r_pr_get = await client.post(
            "/mcp",
            headers=auth_headers,
            json=make_rpc("prompts/get", {"name": "diagnose_subscribe", "arguments": {"title": "现在就出发"}}),
        )
        assert "现在就出发" in r_pr_get.json()["result"]["messages"][0]["content"]["text"]

        # initialize 声明完整 capabilities
        r_init = await client.post("/mcp", headers=auth_headers, json=make_rpc("initialize", {"protocolVersion": "2025-11-25"}))
        caps = r_init.json()["result"]["capabilities"]
        assert "tools" in caps and "resources" in caps and "prompts" in caps

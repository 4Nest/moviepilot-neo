import asyncio
import json
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, Mock, patch

import pytest
from fastapi import HTTPException
from sqlalchemy import create_engine
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.api.endpoints import mediaserver as mediaserver_api
from app.chain.mediaserver import MediaServerChain, strip_url_credentials
from app.core.context import MediaInfo
from app.db import Base
from app.db.mediaserver_oper import MediaServerOper
from app.db.models.mediaserver import MediaServerItem as MediaServerItemModel
from app.modules.emby import EmbyModule
from app.modules.emby.emby import Emby
from app.modules.jellyfin import JellyfinModule
from app.modules.jellyfin.jellyfin import Jellyfin
from app.modules.plex import PlexModule
from app.modules.plex.plex import Plex
from app.modules.trimemedia import TrimeMediaModule
from app.modules.trimemedia.api import Api as TrimeApi
from app.modules.trimemedia.api import Item as TrimeItem
from app.modules.trimemedia.api import Type as TrimeType
from app.modules.trimemedia.trimemedia import TrimeMedia
from app.modules.ugreen import UgreenModule
from app.modules.ugreen.api import Api as UgreenApi
from app.modules.ugreen.crypto import UgreenCrypto
from app.modules.ugreen.ugreen import Ugreen
from app.modules.vyo import VyoModule
from app.modules.vyo.api import Api as VyoApi
from app.modules.vyo.api import Result as VyoResult
from app.modules.vyo.vyo import Vyo
from app.modules.zspace import ZSpaceModule
from app.modules.zspace.zspace import ZSpace
from app.schemas import MediaType
from app.utils.security import SecurityUtils


# ---------------------------------------------------------------------------
# P0 #10: 图片与播放 URL 剥离静态管理凭据 & 代理加签验签
# ---------------------------------------------------------------------------


def test_p0_10_strip_url_credentials_and_sign_verify():
    raw_query_url = (
        "http://emby.local:8096/emby/Items/123/Images/Backdrop"
        "?tag=abc&api_key=secret-key&AccessToken=tok&X-Plex-Token=plex-tok"
    )
    cleaned = strip_url_credentials(raw_query_url)
    assert cleaned == "http://emby.local:8096/emby/Items/123/Images/Backdrop?tag=abc"
    for leak in ("api_key", "secret-key", "AccessToken", "X-Plex-Token", "plex-tok"):
        assert leak not in cleaned

    frag_url = "http://emby.local:8096/web/index.html#!/item?id=123&serverId=s1&api_key=admin-secret"
    cleaned_frag = strip_url_credentials(frag_url)
    assert cleaned_frag == "http://emby.local:8096/web/index.html#!/item?id=123&serverId=s1"
    assert "admin-secret" not in cleaned_frag

    signed = MediaServerChain._sign_image_url(raw_query_url)
    assert signed and "secret-key" not in signed and "api_key" not in signed
    assert SecurityUtils.verify_signed_url(signed) == cleaned


def test_p0_10_chain_and_clients_never_leak_admin_credentials():
    # Emby / Jellyfin / ZSpace 背景图与本地图
    emby = Emby.__new__(Emby)
    emby._host = "http://emby.local/"
    emby._playhost = "http://play.emby.local/"
    emby._apikey = "emby-secret"
    emby_bg = emby.get_backdrop_url("100", "tag1")
    assert "emby-secret" not in emby_bg and "api_key" not in emby_bg

    jf = Jellyfin.__new__(Jellyfin)
    jf._host = "http://jf.local/"
    jf._playhost = "http://play.jf.local/"
    jf._apikey = "jf-secret"
    jf_bg = jf.get_backdrop_url("200", "tag2")
    assert "jf-secret" not in jf_bg and "api_key" not in jf_bg

    zs = ZSpace.__new__(ZSpace)
    zs._host = "http://zs.local/"
    zs._playhost = "http://play.zs.local/"
    zs._apikey = "zs-secret"
    zs_bg = zs.get_backdrop_url("300", "tag3")
    zs_local = zs._ZSpace__get_local_image_by_id("300")
    assert "zs-secret" not in zs_bg and "api_key" not in zs_bg
    assert "zs-secret" not in zs_local and "api_key" not in zs_local

    # Plex 图片与播放地址
    plex = Plex.__new__(Plex)
    plex._host = "http://plex.local:32400/"
    plex._playhost = None
    plex._token = "plex-secret"
    plex._plex = SimpleNamespace(machineIdentifier="mach-1")
    plex_item = SimpleNamespace(thumb="/library/metadata/1/thumb/2", art="/library/metadata/1/art/2")
    plex_local = plex._Plex__build_local_image_url(plex_item, "Poster")
    plex_play = plex.get_play_url("12345")
    assert plex_local == "http://plex.local:32400/library/metadata/1/thumb/2"
    assert "plex-secret" not in plex_local and "X-Plex-Token" not in plex_local
    assert "plex-secret" not in plex_play and "X-Plex-Token" not in plex_play

    # Ugreen 图片流与外链解析
    ug = Ugreen.__new__(Ugreen)
    ug._api = SimpleNamespace(host="http://ugreen.local:9999", token="ug-secret", is_ugk=True)
    stream_url = ug._Ugreen__build_image_stream_url("https://img.example/a.jpg")
    assert stream_url and "ug-secret" not in stream_url and "token=" not in stream_url and "ugk=" not in stream_url
    expired = "https://scraper.ugnas.com/poster.jpg?auth_key=1000000000-abc-0-def"
    assert ug._Ugreen__resolve_image(expired) is None

    # MediaServerChain 兜底剥离库/播放链接与加签
    chain = MediaServerChain.__new__(MediaServerChain)
    libs = [
        schemas.MediaServerLibrary(
            server="emby",
            id="1",
            name="电影",
            image="http://emby.local/Items/1/Images/Primary?api_key=leaked",
            image_list=["http://emby.local/Items/2/Images/Primary?api_key=leaked"],
            link="http://emby.local/web/index.html#!/videos?api_key=leaked",
        )
    ]
    signed_libs = chain._sign_library_images(libs)
    assert "leaked" not in signed_libs[0].image
    assert "leaked" not in signed_libs[0].image_list[0]
    assert "leaked" not in signed_libs[0].link
    assert SecurityUtils.verify_signed_url(signed_libs[0].image) == "http://emby.local/Items/1/Images/Primary"

    items = [
        schemas.MediaServerPlayItem(
            id="10",
            title="Movie",
            image="http://plex.local/thumb/1?X-Plex-Token=leaked",
            link="http://plex.local/web#!/details?X-Plex-Token=leaked",
        )
    ]
    signed_items = chain._sign_play_item_images(items)
    assert "leaked" not in signed_items[0].image
    assert "leaked" not in signed_items[0].link
    assert SecurityUtils.verify_signed_url(signed_items[0].image) == "http://plex.local/thumb/1"

    with patch.object(chain, "run_module", return_value="http://emby.local/play?id=1&api_key=leaked"):
        assert chain.get_play_url("emby", "1") == "http://emby.local/play?id=1"


# ---------------------------------------------------------------------------
# P0 #11: 不完整拉取抛错保缓存 & episodes() 失败保留旧 seasoninfo
# ---------------------------------------------------------------------------


def test_p0_11_clients_get_items_raise_on_disconnect_or_failure():
    # ZSpace 未连接或 HTTP 失败
    zs = ZSpace.__new__(ZSpace)
    zs._host = None
    zs._apikey = None
    zs._user = None
    with pytest.raises(ConnectionError):
        list(zs.get_items("lib-1"))

    zs._host = "http://zs.local/"
    zs._apikey = "k"
    zs._user = "u"
    with patch("app.modules.zspace.zspace.RequestUtils") as req_cls:
        req_cls.return_value.get_res.return_value = SimpleNamespace(status_code=500)
        with pytest.raises(ConnectionError):
            list(zs.get_items("lib-1"))

    # TrimeMedia 未认证或分页返回 None
    tm = TrimeMedia.__new__(TrimeMedia)
    tm._host = "http://trim.local"
    tm._username = "u"
    tm._password = "p"
    tm._api = None
    tm._userinfo = None
    with pytest.raises(ConnectionError):
        list(tm.get_items("lib-1"))

    tm._api = MagicMock(token="tok")
    tm._userinfo = {"uid": 1}
    tm._api.item_list.return_value = None
    with pytest.raises(ConnectionError):
        list(tm.get_items("lib-1"))

    # Ugreen 未认证或分页返回 None
    ug = Ugreen.__new__(Ugreen)
    ug._host = "http://ug.local"
    ug._username = "u"
    ug._password = "p"
    ug._api = None
    ug._userinfo = None
    with pytest.raises(ConnectionError):
        list(ug.get_items("1"))

    ug._api = MagicMock(token="tok")
    ug._userinfo = {"uid": 1}
    ug._library_paths = {"1": "/vol1/movies"}
    ug._api.poster_wall_get_folder.return_value = None
    with pytest.raises(ConnectionError):
        list(ug.get_items("1"))

    # Vyo 未配置或请求失败
    vyo = Vyo.__new__(Vyo)
    vyo._host = None
    vyo._apikey = None
    vyo._api = MagicMock()
    with pytest.raises(ConnectionError):
        list(vyo.get_items("lib-1"))


def test_p0_11_sync_preserves_cache_and_seasoninfo_on_partial_failure():
    # 场景 1: items() 中途抛出 ConnectionError -> 绝不调用 delete_stale
    fake_cfg = SimpleNamespace(name="emby-1", enabled=True, sync_libraries=["all"])
    fake_dboper = MagicMock()
    chain = MediaServerChain.__new__(MediaServerChain)
    chain.librarys = MagicMock(
        return_value=[schemas.MediaServerLibrary(server="emby-1", id="lib-1", name="电影", type="电影")]
    )
    chain.media_count = MagicMock(return_value=1)
    chain.items_count = MagicMock(return_value=1)

    def broken_items(*_args, **_kwargs):
        yield schemas.MediaServerItem(server="emby-1", library="lib-1", item_id="m1", item_type="Movie", title="A")
        raise ConnectionError("network reset")

    chain.items = MagicMock(side_effect=broken_items)
    chain.episodes = MagicMock(return_value=[])

    with (
        patch("app.chain.mediaserver.ServiceConfigHelper.get_configs", return_value=[fake_cfg]),
        patch("app.chain.mediaserver.MediaServerOper", return_value=fake_dboper),
        patch("app.chain.mediaserver.global_vars", SimpleNamespace(is_system_stopped=False)),
    ):
        chain.sync()

    fake_dboper.delete_stale.assert_not_called()
    fake_dboper.upsert.assert_called_once()

    # 场景 2: 剧集 episodes() 返回 None -> 保留旧 seasoninfo，且跳过 delete_stale
    fake_dboper2 = MagicMock()
    fake_dboper2.get_by_server_itemid.return_value = SimpleNamespace(seasoninfo={1: [1, 2, 3]})
    chain2 = MediaServerChain.__new__(MediaServerChain)
    chain2.librarys = MagicMock(
        return_value=[schemas.MediaServerLibrary(server="emby-1", id="lib-tv", name="剧集", type="电视剧")]
    )
    chain2.media_count = MagicMock(return_value=1)
    chain2.items_count = MagicMock(return_value=1)
    tv_item = schemas.MediaServerItem(
        server="emby-1",
        library="lib-tv",
        item_id="tv-1",
        item_type="Series",
        title="Test Show",
        seasoninfo={},
    )
    chain2.items = MagicMock(return_value=iter([tv_item]))
    chain2.episodes = MagicMock(return_value=None)

    with (
        patch("app.chain.mediaserver.ServiceConfigHelper.get_configs", return_value=[fake_cfg]),
        patch("app.chain.mediaserver.MediaServerOper", return_value=fake_dboper2),
        patch("app.chain.mediaserver.global_vars", SimpleNamespace(is_system_stopped=False)),
    ):
        chain2.sync()

    fake_dboper2.delete_stale.assert_not_called()
    upsert_kwargs = fake_dboper2.upsert.call_args.kwargs
    assert upsert_kwargs["seasoninfo"] == {1: [1, 2, 3]}


@pytest.mark.parametrize(
    "module_cls",
    [EmbyModule, JellyfinModule, ZSpaceModule, PlexModule, TrimeMediaModule, UgreenModule, VyoModule],
)
def test_p0_11_all_modules_tv_episodes_return_none_on_query_failure(module_cls):
    mod = module_cls.__new__(module_cls)
    fake_server = MagicMock()
    fake_server.get_tv_episodes.return_value = (None, None)
    mod.get_instance = MagicMock(return_value=fake_server)
    assert mod.mediaserver_tv_episodes("srv", "item-1") is None


# ---------------------------------------------------------------------------
# P0 #12: 绿联 _iter_library_videos 空页退出与页上限保护
# ---------------------------------------------------------------------------


def test_p0_12_ugreen_iter_library_videos_stops_on_empty_and_caps_pages():
    ug = Ugreen.__new__(Ugreen)
    ug._host = "http://ug.local"
    ug._username = "u"
    ug._password = "p"
    ug._userinfo = {"uid": 1}

    # 空页即使 is_last_page=False 也立即退出，不死循环
    ug._api = MagicMock(token="tok")
    ug._api.poster_wall_get_folder.return_value = {
        "video_arr": [],
        "folder_arr": [],
        "is_last_page": False,
    }
    assert list(ug._iter_library_videos("/vol1/movies", page_size=10)) == []
    assert ug._api.poster_wall_get_folder.call_count == 1

    # 持续非空页超过 LIBRARY_VIDEO_PAGE_LIMIT 时抛 RuntimeError 中止同步
    ug._api = MagicMock(token="tok")
    ug._api.poster_wall_get_folder.return_value = {
        "video_arr": [{"ug_video_info_id": 1, "name": "dup"}],
        "folder_arr": [],
        "is_last_page": False,
    }
    with patch.object(Ugreen, "LIBRARY_VIDEO_PAGE_LIMIT", 3):
        with pytest.raises(RuntimeError):
            list(ug._iter_library_videos("/vol1/movies", page_size=1))
    assert ug._api.poster_wall_get_folder.call_count == 3


# ---------------------------------------------------------------------------
# P1 #16: Emby/Jellyfin/Plex/ZSpace Webhook 畸形载荷防御
# ---------------------------------------------------------------------------


def test_p1_16_webhook_parsers_handle_malformed_payloads():
    emby = Emby.__new__(Emby)
    emby._host = "http://emby.local/"
    emby._apikey = "k"
    assert emby.get_webhook_message({"data": "[]"}, {}) is None
    assert emby.get_webhook_message({"data": "not-json"}, {}) is None
    info = emby.get_webhook_message(
        {"data": json.dumps({"Event": "item.added", "Item": "not-a-dict", "Session": [], "User": "bad"})},
        {},
    )
    assert isinstance(info, schemas.WebhookEventInfo)
    assert info.event == "item.added"

    jf = Jellyfin.__new__(Jellyfin)
    jf._host = "http://jf.local/"
    jf._apikey = "k"
    assert jf.get_webhook_message(b"[]") is None
    jf_info = jf.get_webhook_message(
        json.dumps(
            {
                "NotificationType": "PlaybackProgress",
                "ItemType": "Episode",
                "PlaybackPositionTicks": 100,
                "RunTimeTicks": 0,
                "Name": "Ep1",
            }
        ).encode("utf-8")
    )
    assert isinstance(jf_info, schemas.WebhookEventInfo)
    assert jf_info.percentage is None or jf_info.percentage == 0

    zs = ZSpace.__new__(ZSpace)
    zs._host = "http://zs.local/"
    zs._apikey = "k"
    assert zs.get_webhook_message({"data": "[]"}, {}) is None
    zs_info = zs.get_webhook_message(
        {"data": json.dumps({"Event": "playback.start", "Item": [], "Session": None, "User": 123})},
        {},
    )
    assert isinstance(zs_info, schemas.WebhookEventInfo)

    plex = Plex.__new__(Plex)
    plex._host = "http://plex.local/"
    plex._token = "tok"
    plex._plex = None
    assert plex.get_webhook_message({"payload": json.dumps([1, 2, 3])}) is None
    plex_payload = {
        "event": "library.new",
        "Metadata": {"type": "movie", "title": "Matrix", "summary": None, "ratingKey": "9"},
        "Player": "bad-player",
        "Account": ["bad-account"],
    }
    plex_info = plex.get_webhook_message({"payload": json.dumps(plex_payload)})
    assert isinstance(plex_info, schemas.WebhookEventInfo)
    assert "Matrix" in (plex_info.item_name or "")


# ---------------------------------------------------------------------------
# P1 #26: MediaServerOper server 隔离、多库分季合并 & media_exists 校验与失败传播
# ---------------------------------------------------------------------------


def test_p1_26_mediaserver_oper_server_isolation_and_multi_library_season_merge():
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(engine)
    SessionLocal = sessionmaker(bind=engine)
    db = SessionLocal()
    try:
        oper = MediaServerOper(db)
        oper.upsert(
            server="emby-a",
            library="lib-1",
            item_id="a-s1",
            item_type="电视剧",
            title="分季剧",
            year="2024",
            tmdbid=5555,
            seasoninfo={"1": [1, 2]},
        )
        oper.upsert(
            server="emby-a",
            library="lib-2",
            item_id="a-s2",
            item_type="电视剧",
            title="分季剧",
            year="2024",
            tmdbid=5555,
            seasoninfo={"2": [1, 2, 3]},
        )
        oper.upsert(
            server="emby-b",
            library="lib-9",
            item_id="b-s1",
            item_type="电视剧",
            title="分季剧",
            year="2024",
            tmdbid=5555,
            seasoninfo={"1": [1]},
        )

        # 按 server 隔离查询
        item_b = oper.exists(tmdbid=5555, mtype="电视剧", server="emby-b")
        assert item_b is not None
        assert item_b.server == "emby-b"
        assert item_b.item_id == "b-s1"
        assert oper.exists(tmdbid=5555, mtype="电视剧", season=2, server="emby-b") is None

        # 同服跨库分季合并，且能精准命中第 2 季
        merged_a = oper.exists(tmdbid=5555, mtype="电视剧", server="emby-a")
        assert merged_a is not None
        assert merged_a.seasoninfo == {"1": [1, 2], "2": [1, 2, 3]}

        season2_hit = oper.exists(tmdbid=5555, mtype="电视剧", season=2, server="emby-a")
        assert season2_hit is not None
        assert season2_hit.item_id == "a-s2"

        # 确认原 ORM 行未被合并修改污染
        db.expire_all()
        raw_s1 = oper.get_by_server_itemid("emby-a", "a-s1")
        assert raw_s1.seasoninfo == {"1": [1, 2]}
    finally:
        db.close()
        engine.dispose()


def test_p1_26_mediaserver_oper_async_server_isolation_and_merge():
    row_s1 = MediaServerItemModel(
        server="emby-a",
        item_id="a-1",
        item_type="电视剧",
        title="Show",
        tmdbid=888,
        seasoninfo={"1": [1, 2]},
    )
    row_s2 = MediaServerItemModel(
        server="emby-a",
        item_id="a-2",
        item_type="电视剧",
        title="Show",
        tmdbid=888,
        seasoninfo={"2": [1]},
    )

    async def _run():
        oper = MediaServerOper(MagicMock())
        with patch.object(
            MediaServerItemModel,
            "async_list_by_tmdbid",
            return_value=[row_s1, row_s2],
        ) as mock_list:
            hit = await oper.async_exists(tmdbid=888, mtype="电视剧", season=2, server="emby-a")
            assert hit is not None
            assert hit.item_id == "a-2"
            assert hit.seasoninfo == {"1": [1, 2], "2": [1]}
            assert mock_list.call_args.kwargs.get("server") == "emby-a"

    asyncio.run(_run())


@pytest.mark.parametrize(
    "module_cls",
    [EmbyModule, JellyfinModule, ZSpaceModule, PlexModule, TrimeMediaModule, UgreenModule, VyoModule],
)
def test_p1_26_media_exists_validates_movie_itemid_propagates_failure_and_keeps_itemid(module_cls):
    mod = module_cls.__new__(module_cls)

    # 1) 电影 itemid 命中剧集或不同 tmdbid 时拒绝误判，且 get_movies 失败返回 query_failed / 抛错
    s1 = MagicMock()
    s1.get_iteminfo.return_value = schemas.MediaServerItem(
        server="s1", item_id="wrong-tv", item_type="Series", title="Wrong", tmdbid=999
    )
    s1.get_movies.return_value = None
    mod.get_instances = MagicMock(return_value={"s1": s1})
    mod.get_instance = MagicMock(return_value=s1)

    movie_info = MediaInfo(title="Inception", year="2010", tmdb_id=27205, type=MediaType.MOVIE)
    res = mod.media_exists(movie_info, itemid="wrong-tv")
    assert res is not None and res.query_failed is True
    with pytest.raises(schemas.MediaServerQueryError):
        mod.media_exists(movie_info, itemid="wrong-tv", raise_on_query_failure=True)

    # 2) 多实例剧集循环不覆写入参 itemid
    srv_a = MagicMock()
    srv_b = MagicMock()
    srv_a.get_tv_episodes.return_value = ("srv-a-resolved-id", {1: [1]})
    srv_b.get_tv_episodes.return_value = ("srv-b-resolved-id", {1: [2]})
    mod.get_instances = MagicMock(return_value={"a": srv_a, "b": srv_b})

    tv_info = MediaInfo(title="Show", year="2024", tmdb_id=12345, type=MediaType.TV)
    merged = mod.media_exists(tv_info, itemid="orig-id", raise_on_query_failure=True)
    assert merged is not None
    assert merged.seasons == {1: [1, 2]}
    # 第二台服务器收到的仍是原始入参 orig-id，未被第一台的 srv-a-resolved-id 覆写
    assert srv_b.get_tv_episodes.call_args.kwargs.get("item_id") == "orig-id"


# ---------------------------------------------------------------------------
# P1 #27: 映射回查补齐缓存、空值误匹配、类型归一化与重名候选遍历
# ---------------------------------------------------------------------------


def test_p1_27_resolve_mapped_remote_exists_hydrates_cached_target_fields():
    media_in = schemas.MediaInfo(
        title="豆瓣源标题",
        year="2020",
        type="电视剧",
        source="douban",
        media_id="db-100",
        season=1,
    )
    mediainfo = MediaInfo()
    mediainfo.from_dict(media_in.model_dump())

    fake_cached = SimpleNamespace(
        server="emby-main",
        item_id="emby-item-42",
        title="目标TMDB标题",
        year="2024",
    )
    captured = {}

    class _FakeOper:
        def resolve_tmdb_mapping(self, *_args, **_kwargs):
            return {"tmdbid": 7777, "mtype": "电视剧", "season": 2}

        def exists(self, **kwargs):
            captured["oper_kwargs"] = kwargs
            return fake_cached

    class _FakeChain:
        def media_exists(self, **kwargs):
            captured["chain_kwargs"] = kwargs
            return schemas.ExistMediaInfo(
                type=MediaType.TV, seasons={2: [1, 2]}, server="emby-main", itemid="emby-item-42"
            )

    with (
        patch.object(mediaserver_api, "MediaServerOper", return_value=_FakeOper()),
        patch.object(mediaserver_api, "MediaServerChain", return_value=_FakeChain()),
    ):
        res, season = mediaserver_api._resolve_mapped_remote_exists(media_in, mediainfo)

    assert season == 2
    assert res is not None and res.seasons == {2: [1, 2]}
    mapped_media = captured["chain_kwargs"]["mediainfo"]
    assert mapped_media.tmdb_id == 7777
    assert mapped_media.title == "目标TMDB标题"
    assert mapped_media.year == "2024"
    assert captured["chain_kwargs"]["itemid"] == "emby-item-42"
    assert captured["chain_kwargs"]["server"] == "emby-main"


def test_p1_27_trimemedia_none_guard_type_normalization_and_duplicate_candidates():
    tm = TrimeMedia.__new__(TrimeMedia)
    tm._host = "http://trim.local"
    tm._username = "u"
    tm._password = "p"
    tm._userinfo = {"uid": 1}
    tm._api = MagicMock(token="tok")

    # 两部重名电影：第一条 tmdb_id=None，不应与 tmdb_id=None 误命中，也不应误命中其它 tmdb_id
    item_no_tmdb = TrimeItem(guid="g-none", title="同名片", type=TrimeType.MOVIE, release_date="2024-01-01", trim_id="")
    item_wrong_tmdb = TrimeItem(guid="g-wrong", title="同名片", type=TrimeType.MOVIE, release_date="2024-01-01", trim_id="tm111")
    item_right_tmdb = TrimeItem(guid="g-right", title="同名片", type=TrimeType.MOVIE, release_date="2024-05-01", trim_id="tm222")
    tm._api.search_list.return_value = [item_no_tmdb, item_wrong_tmdb, item_right_tmdb]
    tm._api.item.side_effect = lambda guid: {"g-none": item_no_tmdb, "g-wrong": item_wrong_tmdb, "g-right": item_right_tmdb}[guid]

    # year 传 int，tmdb_id 传 str，也能归一化匹配到 g-right
    movies = tm.get_movies(title="同名片", year=2024, tmdb_id="222")
    assert movies is not None and len(movies) == 1 and movies[0].item_id == "g-right"

    # tmdb_id=None 且年份不匹配时绝不因为 None == None 误命中
    assert tm.get_movies(title="同名片", year=1999, tmdb_id=None) == []


def test_p1_27_emby_and_plex_duplicate_series_candidates_and_ugreen_s00_and_category0():
    # Emby 同名候选：第一条 tmdbid 冲突，继续遍历全部候选命中第二条
    emby = Emby.__new__(Emby)
    emby._host = "http://emby.local/"
    emby._apikey = "k"
    emby._user = "u"
    emby._sync_libraries = []
    emby.get_iteminfo = MagicMock(
        side_effect=lambda sid: {
            "s-wrong": schemas.MediaServerItem(server="emby", item_id="s-wrong", item_type="Series", title="同名剧", tmdbid=111),
            "s-right": schemas.MediaServerItem(server="emby", item_id="s-right", item_type="Series", title="同名剧", tmdbid=222),
        }.get(sid)
    )
    emby._Emby__get_emby_series_id_by_name = MagicMock(return_value="s-wrong")
    search_items_resp = SimpleNamespace(
        status_code=200,
        json=lambda: {
            "Items": [
                {"Id": "s-wrong", "Name": "同名剧", "ProductionYear": 2024, "ProviderIds": {"Tmdb": "111"}},
                {"Id": "s-right", "Name": "同名剧", "ProductionYear": 2024, "ProviderIds": {"Tmdb": "222"}},
            ]
        },
    )
    episodes_resp = SimpleNamespace(
        status_code=200,
        json=lambda: {"Items": [{"ParentIndexNumber": 1, "IndexNumber": 5}]},
    )

    def _emby_fake_get(url, *_args, **_kwargs):
        if "/Episodes" in url:
            return episodes_resp
        return search_items_resp

    with patch("app.modules.emby.emby.RequestUtils") as req_cls:
        req_cls.return_value.get_res.side_effect = _emby_fake_get
        sid, eps = emby.get_tv_episodes(title="同名剧", year=2024, tmdb_id="222")
    assert sid == "s-right"
    assert eps == {1: [5]}

    # Plex 重名候选遍历且跳过 seasonNumber/index 为 None 的集
    plex = Plex.__new__(Plex)
    plex._host = "http://plex.local:32400/"
    plex._token = "tok"
    ep_none = SimpleNamespace(seasonNumber=None, index=1)
    ep_ok = SimpleNamespace(seasonNumber=1, index=3)
    show_wrong = SimpleNamespace(
        key="/library/metadata/10",
        title="Show",
        originalTitle=None,
        year=2024,
        guids=[SimpleNamespace(id="tmdb://111")],
        episodes=lambda: [],
    )
    show_right = SimpleNamespace(
        key="/library/metadata/20",
        title="Show",
        originalTitle=None,
        year=2024,
        guids=[SimpleNamespace(id="tmdb://222")],
        episodes=lambda: [ep_none, ep_ok],
    )
    plex._plex = MagicMock()
    plex._plex.library.search.return_value = [show_wrong, show_right]
    p_sid, p_eps = plex.get_tv_episodes(title="Show", year="2024", tmdb_id="222")
    assert p_sid == "/library/metadata/20"
    assert p_eps == {1: [3]}

    # Ugreen: category_id=0 不被吞掉 & 第 0 季（S00）保持在 key=0 而非误归第 1 季
    ug = Ugreen.__new__(Ugreen)
    ug._host = "http://ug.local"
    ug._username = "u"
    ug._password = "p"
    ug._userinfo = {"uid": 1}
    ug._api = MagicMock(token="tok")
    ug.get_iteminfo = MagicMock(
        return_value=schemas.MediaServerItem(
            server="ugreen", item_id="100", item_type="Series", title="OVA Show", tmdbid=333
        )
    )
    ug._api.get_tv.return_value = {
        "season_info": [{"category_id": 0, "season_num": 0}],
        "tv_info": [
            {"category_id": 0, "episode": 1},
            {"category_id": 0, "episode": 2},
        ],
    }
    u_sid, u_eps = ug.get_tv_episodes(item_id="100", tmdb_id=333)
    assert u_sid == "100"
    assert u_eps == {0: [1, 2]}
    assert 1 not in u_eps


# ---------------------------------------------------------------------------
# P1 #28: Emby & ZSpace 增量刷新修复
# ---------------------------------------------------------------------------


def test_p1_28_emby_and_zspace_refresh_movie_enum_and_exact_category_segment():
    for cls in (Emby, ZSpace):
        client = cls.__new__(cls)
        client._host = "http://media.local/"
        client._apikey = "k"
        client._user = "u"
        client.folders = [
            {
                "Name": "电视剧",
                "Id": "lib-tv",
                "SubFolders": [{"Path": "/media/电视剧"}],
            },
            {
                "Name": "电影",
                "Id": "lib-mv",
                "SubFolders": None,
            },
            {
                "Name": "动画电影",
                "Id": "lib-anime",
                "SubFolders": [{"Path": "/media/movies/动画[未完结"}],
            },
        ]
        # 未在库中命中时，回落到路径/分类匹配
        client.get_movies = MagicMock(return_value=[])
        if cls is Emby:
            get_lib = client._Emby__get_emby_library_id_by_item
            refresh_attr = "_Emby__refresh_emby_library_by_id"
        else:
            get_lib = client._ZSpace__get_library_id_by_item
            refresh_attr = "_ZSpace__refresh_library_by_id"

        # 1) 分类为空串不误命中首库，返回根目录 "/"
        assert (
            get_lib(schemas.RefreshMediaItem(title="X", year="2024", type=MediaType.MOVIE, category="", target_path=None))
            == "/"
        )
        # 2) 分类 "剧" 不应子串误匹配 "电视剧"
        assert (
            get_lib(schemas.RefreshMediaItem(title="X", year="2024", type=MediaType.MOVIE, category="剧", target_path=None))
            == "/"
        )
        # 3) 分类含正则元字符 '[' 不抛 re.error 且按路径段精确命中 lib-anime
        assert (
            get_lib(
                schemas.RefreshMediaItem(
                    title="X", year="2024", type=MediaType.MOVIE, category="动画[未完结", target_path=None
                )
            )
            == "lib-anime"
        )
        # 4) 路径前缀碰撞防误判（/media/电视剧2 不应命中 /media/电视剧）
        assert (
            get_lib(
                schemas.RefreshMediaItem(
                    title="X", year="2024", type=MediaType.MOVIE, category=None, target_path=Path("/media/电视剧2/a.mkv")
                )
            )
            == "/"
        )

        # 5) 电影洗版（MediaType.MOVIE 枚举 + target_path=None）刷新已存在的电影条目 ID
        client.get_movies = MagicMock(
            return_value=[schemas.MediaServerItem(server="s", item_id="mv-99", item_type="Movie", title="Movie")]
        )
        refresh_mock = MagicMock(return_value=True)
        setattr(client, refresh_attr, refresh_mock)
        refresh_item = schemas.RefreshMediaItem(
            title="Movie",
            year="2024",
            type=MediaType.MOVIE,
            category="动画[未完结",
            target_path=None,
        )
        assert client.refresh_library_by_items([refresh_item]) is True
        called_ids = [call.args[0] for call in refresh_mock.call_args_list]
        assert called_ids == ["mv-99"]


# ---------------------------------------------------------------------------
# P1 #29: /play/{itemid:path} 与客户端 item_id 路径穿越防御
# ---------------------------------------------------------------------------


def test_p1_29_play_endpoint_and_clients_reject_path_traversal():
    token = SimpleNamespace(username="admin")
    for bad_id in (
        "../System/Configuration",
        "../../etc/passwd",
        "123?api_key=1",
        "123#frag",
        "123%2f..",
        "library/metadata/../../secret",
    ):
        resp = mediaserver_api.play_item(itemid=bad_id, _=token)
        assert resp.success is False
        assert resp.message == "参数错误"

    # 指定 server 定向查询，且支持合法 Plex metadata 路径
    fake_configs = {"srv-1": object(), "srv-2": object()}
    fake_chain = MagicMock()
    fake_chain.iteminfo.return_value = schemas.MediaServerItem(
        server="plex", item_id="/library/metadata/88", server_id="m1"
    )
    fake_chain.get_play_url.return_value = "http://plex.local/web#!/details?X-Plex-Token=secret"
    with (
        patch.object(mediaserver_api.MediaServerHelper, "get_configs", return_value=fake_configs),
        patch.object(mediaserver_api, "MediaServerChain", return_value=fake_chain),
    ):
        resp = mediaserver_api.play_item(itemid="/library/metadata/88", server="srv-2", _=token)
    assert resp.success is True
    assert resp.data["url"] == "http://plex.local/web#!/details"
    fake_chain.iteminfo.assert_called_once_with(server="srv-2", item_id="/library/metadata/88")

    # 客户端层 URL 注入防御：绝不发出 HTTP 请求
    for cls in (Emby, Jellyfin, ZSpace):
        c = cls.__new__(cls)
        c._host = "http://srv.local/"
        c._apikey = "k"
        c._user = "u"
        assert c.get_iteminfo("../System/Configuration") is None
        assert not c.get_play_url("../System/Configuration")

    plex = Plex.__new__(Plex)
    plex._host = "http://plex.local:32400/"
    plex._token = "tok"
    plex._plex = MagicMock()
    assert plex.get_iteminfo("../../prefs") is None
    assert plex.get_iteminfo("/:/prefs") is None
    assert not plex.get_play_url("../../prefs")
    assert not plex.get_play_url("/:/prefs")
    plex._plex.fetchItem.assert_not_called()

    t_api = TrimeApi.__new__(TrimeApi)
    t_api._host = "http://trim.local"
    t_api._token = "tok"
    with patch.object(TrimeApi, "request") as t_req:
        assert t_api.item("../admin") is None
        t_req.assert_not_called()

    v_api = VyoApi.__new__(VyoApi)
    v_api._host = "http://vyo.local"
    v_api._apikey = "k"
    assert not v_api.image_url("../secret", "primary")
    vyo = Vyo.__new__(Vyo)
    vyo._host = "http://vyo.local"
    vyo._apikey = "k"
    vyo._api = MagicMock()
    assert vyo.get_iteminfo("../secret") is None
    vyo._api.request.assert_not_called()


# ---------------------------------------------------------------------------
# P1 #30: 绿联加解密与损坏持久化会话容错
# ---------------------------------------------------------------------------


def test_p1_30_ugreen_decrypt_and_corrupted_session_cache_recovery():
    # 1) AES-GCM 解密畸形输入抛 ValueError，且 Api.request 捕获后返回 None
    with pytest.raises(ValueError):
        UgreenCrypto.aes_gcm_decrypt("not-valid-base64!!!", b"0" * 32)

    api = UgreenApi("http://ug.local")
    api._token = "tok"
    api._crypto = MagicMock()
    api._crypto.build_encrypted_request.return_value = SimpleNamespace(
        url="http://ug.local/ugreen/test",
        headers={},
        params={},
        json=None,
        aes_key=b"0" * 32,
    )
    api._crypto.decrypt_response.side_effect = ValueError("InvalidTag")
    with patch.object(UgreenApi, "_request_json", return_value={"encrypt_resp_body": "corrupted"}):
        res = api.request("/test")
    assert res.success is False
    assert "解密失败" in res.msg

    # 2) import_session_state 面对损坏公钥 PEM 返回 False，不污染实例状态
    bad_api = UgreenApi("http://ug.local")
    assert bad_api.import_session_state({"token": "tok", "public_key": "BROKEN-PEM"}) is False
    assert bad_api.token is None

    # 3) Ugreen.reconnect() 遇到坏缓存清理后正常重登
    ug = Ugreen.__new__(Ugreen)
    ug._host = "http://ug.local"
    ug._username = "admin"
    ug._password = "secret"
    ug._verify_ssl = True
    ug._api = None
    ug._userinfo = None
    ug._libraries = {}
    ug._library_paths = {}

    cache_key = ug._Ugreen__session_cache_key()
    pwd_digest = ug._Ugreen__password_digest()
    fake_store = {
        cache_key: {
            "token": "stale-tok",
            "public_key": "CORRUPTED-PEM",
            "password_digest": pwd_digest,
        }
    }

    fake_new_api = MagicMock()
    fake_new_api.login.return_value = "fresh-tok"
    fake_new_api.current_user.return_value = {"uid": 1}
    fake_new_api.export_session_state.return_value = {"token": "fresh-tok", "public_key": "ok"}

    with (
        patch.object(Ugreen, "_Ugreen__load_all_session_cache", side_effect=lambda: dict(fake_store)),
        patch.object(
            Ugreen,
            "_Ugreen__save_all_session_cache",
            side_effect=lambda d: (fake_store.clear(), fake_store.update(d)),
        ),
        patch("app.modules.ugreen.ugreen.Api") as api_cls,
    ):
        bad_restore_api = UgreenApi("http://ug.local")
        api_cls.side_effect = [bad_restore_api, fake_new_api]
        assert ug.reconnect() is True
        assert ug._api is fake_new_api
        assert fake_store[cache_key]["token"] == "fresh-tok"


# ---------------------------------------------------------------------------
# P2 #34: 全量健壮性与边界修复
# ---------------------------------------------------------------------------


def test_p2_34_datetime_tmdb_whitelist_and_emby_serverid_refresh():
    for cls in (Emby, Jellyfin, ZSpace):
        client = cls.__new__(cls)
        client._host = "http://srv.local/"
        client._apikey = "k"
        client._user = "u"
        client._sync_libraries = ["all"]

        # 整秒 LastPlayedDate + 非数字 Tmdb 不崩
        fmt = (
            client._Emby__format_item_info
            if cls is Emby
            else client._Jellyfin__format_item_info
            if cls is Jellyfin
            else client._ZSpace__format_item_info
        )
        parsed = fmt(
            {
                "Id": "10",
                "Name": "Movie",
                "Type": "Movie",
                "ProviderIds": {"Tmdb": "not-a-number", "Imdb": "tt1234"},
                "UserData": {"LastPlayedDate": "2024-05-01T12:00:00Z"},
            }
        )
        assert parsed.tmdbid is None
        assert parsed.item_id == "10"

        # 路径白名单防前缀碰撞
        assert cls._is_path_in_folders("/media/tv2/show.mkv", ["/media/tv"]) is False
        assert cls._is_path_in_folders("/media/tv/show.mkv", ["/media/tv"]) is True

    # Emby.reconnect() 同步刷新 serverid
    emby = Emby.__new__(Emby)
    emby._host = "http://emby.local/"
    emby._apikey = "k"
    emby._username = "admin"
    emby.user = None
    emby.serverid = "old-id"
    emby.folders = []
    emby.get_user = MagicMock(return_value="u1")
    emby.get_server_id = MagicMock(return_value="new-id")
    emby.get_emby_folders = MagicMock(return_value=[])
    emby.reconnect()
    assert emby.serverid == "new-id"


def test_p2_34_jellyfin_plex_trimemedia_ugreen_vyo_and_api_endpoints():
    # Jellyfin: server=None 时的 mediaserver_latest_images、host_type=False、refresh_root_library 返 False
    jf_mod = JellyfinModule.__new__(JellyfinModule)
    jf_mod.get_instance = MagicMock(return_value=None)
    assert jf_mod.mediaserver_latest_images(server=None) == []

    jf = Jellyfin.__new__(Jellyfin)
    jf._host = "http://jf.local/"
    jf._playhost = None
    jf._apikey = "k"
    jf.get_itemId_ancestors = MagicMock(return_value=None)
    with patch.object(jf, "_request") as jf_req:
        jf_req.return_value.get_res.return_value = SimpleNamespace(
            status_code=200, url="http://jf.local/Items/1/Images/Primary"
        )
        assert jf.generate_image_link("1", "Primary", host_type=False) == "http://jf.local/Items/1/Images/Primary"
    jf._host = None
    assert jf.generate_image_link("1", "Primary", host_type=False) is None
    jf._host = "http://jf.local/"
    with patch("app.modules.jellyfin.jellyfin.RequestUtils") as req_cls:
        req_cls.return_value.post_res.return_value = None
        assert jf.refresh_root_library() is False

    # Plex: 未配置 is_inactive 不抛 AttributeError、get_latest 无跨库重复且 num=None 可用、refresh 返 bool
    plex_unconf = Plex.__new__(Plex)
    assert plex_unconf.is_inactive() is False

    plex = Plex.__new__(Plex)
    plex._host = "http://plex.local:32400/"
    plex._playhost = None
    plex._token = "tok"
    plex._sync_libraries = []
    plex._plex = MagicMock()
    plex._plex.machineIdentifier = "m1"
    plex.get_librarys = MagicMock(
        return_value=[schemas.MediaServerLibrary(id="1", name="电影", type="电影")]
    )
    m1 = SimpleNamespace(
        key="/library/metadata/1",
        TYPE="movie",
        title="M1",
        year=2024,
        addedAt=100,
        posterUrl="http://plex.local:32400/thumb/1?X-Plex-Token=tok",
    )
    m2 = SimpleNamespace(
        key="/library/metadata/2",
        TYPE="movie",
        title="M2",
        year=2024,
        addedAt=200,
        posterUrl="http://plex.local:32400/thumb/2?X-Plex-Token=tok",
    )
    hub_p1 = SimpleNamespace(items=lambda: [m1])
    hub_p2 = SimpleNamespace(items=lambda: [m1, m2])
    plex._plex.fetchItems.side_effect = [[hub_p1], [hub_p2], []]
    latest_items = plex.get_latest(num=None)
    assert len(latest_items) == 2
    assert {i.id for i in latest_items} == {"/library/metadata/1", "/library/metadata/2"}
    assert all("X-Plex-Token" not in (i.image or "") for i in latest_items)
    plex._plex.library.update.side_effect = RuntimeError("fail")
    assert plex.refresh_root_library() is False

    # TrimeMedia: authenticate 透传 _access_code、dirty trim_id、poster=None、start_index 分页偏移
    dirty_item = TrimeItem(guid="g1", title="T", trim_id="tm_not_int")
    assert dirty_item.tmdb_id is None

    tm = TrimeMedia.__new__(TrimeMedia)
    tm._host = "http://trim.local"
    tm._username = "u"
    tm._password = "p"
    tm._access_code = "access-123"
    tm._userinfo = {"uid": 1}
    tm._api = MagicMock(token="tok")
    tm._api.host = "http://trim.local"
    fake_created = SimpleNamespace(api=MagicMock())
    fake_created.api.login.return_value = "user-tok"
    tm._playhost = None
    with patch.object(tm, "_TrimeMedia__create_api", return_value=fake_created) as mock_create:
        assert tm.authenticate("alice", "pw") == "user-tok"
        mock_create.assert_called_once_with("http://trim.local", "access-123")
    play_no_poster = tm._TrimeMedia__build_media_server_play_item(
        TrimeItem(guid="g1", title="M", type=TrimeType.MOVIE, poster=None)
    )
    assert play_no_poster.image is None

    tm._api.item_list.return_value = [
        TrimeItem(guid=f"g{i}", title=f"M{i}", type=TrimeType.MOVIE) for i in range(5)
    ]
    sliced = list(tm.get_items("lib-1", start_index=2, limit=2))
    assert [x.item_id for x in sliced] == ["g2", "g3"]

    # Ugreen: 多目录库路径全部保留、refresh_root_library 空库返 False
    ug = Ugreen.__new__(Ugreen)
    ug._host = "http://ug.local"
    ug._username = "u"
    ug._password = "p"
    ug._userinfo = {"uid": 1}
    ug._api = MagicMock(token="tok")
    ug._libraries = {}
    ug._library_paths = {}
    ug._api.poster_wall_get_folder.return_value = {
        "folder_arr": [
            {"media_lib_set_id": 7, "path": "/vol1/movies"},
            {"media_lib_set_id": 7, "path": "/vol2/movies"},
        ],
        "is_last_page": True,
    }
    paths_map = ug._Ugreen__load_library_paths()
    assert paths_map["7"] == ["/vol1/movies", "/vol2/movies"]
    ug._library_paths = paths_map
    assert ug._Ugreen__match_library_id_by_path(Path("/vol2/movies/a.mkv")) == "7"

    ug._libraries = {}
    ug._api.media_list.return_value = []
    assert ug.refresh_root_library() is False

    # Vyo: is_inactive 活跃态探测失败复位 _active & 展示接口按 _sync_libraries 过滤
    vyo = Vyo.__new__(Vyo)
    vyo._host = "http://vyo.local"
    vyo._playhost = None
    vyo._apikey = "k"
    vyo._active = True
    vyo._sync_libraries = ["lib-allowed"]
    vyo._api = MagicMock()
    vyo._api.request.return_value = VyoResult(False, status_code=401)
    assert vyo.is_inactive() is True
    assert vyo.is_authenticated() is False

    vyo._api.image_url.side_effect = lambda item_id, image_type="primary": f"http://vyo.local/img/{item_id}/{image_type}"
    vyo._api.request.return_value = VyoResult(
        True,
        {
            "items": [
                {"id": "1", "library_id": "lib-allowed", "title": "OK", "kind": "Movie"},
                {"id": "2", "library_id": "lib-blocked", "title": "NO", "kind": "Movie"},
            ]
        },
    )
    latest_vyo = vyo.get_latest(num=10)
    assert [i.id for i in latest_vyo] == ["1"]

    # endpoints/mediaserver.py: /notexists 非法类型 400、空剧集返回 [] 不误报 502、查询失败 502、count 越界 422
    token = SimpleNamespace(username="admin")
    with pytest.raises(HTTPException) as exc_400:
        mediaserver_api.not_exists(schemas.MediaInfo(title="X", type="invalid_type"), _=token)
    assert exc_400.value.status_code == 400

    with patch.object(mediaserver_api, "DownloadChain") as dl_cls:
        dl_cls.return_value.get_no_exists_info.return_value = (False, {})
        assert mediaserver_api.not_exists(schemas.MediaInfo(title="Show", type="电视剧", tmdb_id=1), _=token) == []

        dl_cls.return_value.get_no_exists_info.side_effect = schemas.MediaServerQueryError("down")
        with pytest.raises(HTTPException) as exc_502:
            mediaserver_api.not_exists(schemas.MediaInfo(title="Show", type="电视剧", tmdb_id=1), _=token)
        assert exc_502.value.status_code == 502

    with pytest.raises(HTTPException) as exc_cnt_low:
        mediaserver_api.latest(server="s1", count=0, userinfo=token)
    assert exc_cnt_low.value.status_code == 422

    with pytest.raises(HTTPException) as exc_cnt_high:
        mediaserver_api.playing(server="s1", count=201, userinfo=token)
    assert exc_cnt_high.value.status_code == 422


if __name__ == "__main__":
    unittest.main()

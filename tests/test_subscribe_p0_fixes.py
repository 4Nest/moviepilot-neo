"""订阅核心 Phase 1 P0/P1 修复回归测试（纯离线 pytest-native）。"""

import asyncio
from copy import deepcopy
from threading import RLock
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch

import pytest
from pydantic import ValidationError
from sqlalchemy import create_engine
from sqlalchemy.ext.asyncio import AsyncSession, async_sessionmaker, create_async_engine
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.api.endpoints import subscribe as subscribe_endpoint
from app.chain import subscribe as subscribe_module
from app.chain.subscribe import (
    SubscribeChain,
    _media_identities_match,
    _sanitize_path_segment,
    build_subscribe_meta,
    build_subscribe_version_view,
)
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event
from app.core.metainfo import MetaInfo
from app.db import Base
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.subscribe_oper import SubscribeOper
from app.schemas import TransferDirectoryConf, TransferInfo
from app.schemas.subscribe import Subscribe as SubscribeSchema, SubscribeVersionRule
from app.schemas.types import ContentType, EventType, MediaType, SystemConfigKey


def _memory_session_factory():
    """创建隔离的内存 SQLite 会话工厂，避免触碰真实 user.db。"""
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(engine)
    return engine, sessionmaker(bind=engine)


def _build_subscribe_obj(**overrides):
    """构造带完整属性的 Subscribe ORM 内存实例。"""
    values = {
        "id": 1,
        "name": "测试作品",
        "year": "2026",
        "type": MediaType.TV.value,
        "tmdbid": 100,
        "doubanid": None,
        "bangumiid": None,
        "anilistid": None,
        "media_source": "themoviedb",
        "media_id": "100",
        "season": 1,
        "start_episode": 1,
        "total_episode": 12,
        "lack_episode": 12,
        "note": [],
        "state": "R",
        "username": "admin",
        "best_version": 0,
        "best_version_full": 0,
        "skip_library_check": 0,
        "manual_total_episode": 0,
        "current_priority": None,
        "episode_priority": {},
        "version_rules": [],
        "version_progress": {},
        "version_mode": "any",
        "sites": [],
        "filter_groups": [],
        "episode_group": None,
        "save_path": None,
    }
    values.update(overrides)
    return Subscribe(**values)


# ---------------------------------------------------------------------------
# S-P0-1: match() 与下载事实多源身份比对
# ---------------------------------------------------------------------------


def test_media_identities_match_matrix():
    """统一多源身份比对必须拦截纯异源/同源异 ID，且不因额外次级 ID 误拒主 ID 一致资源。"""
    tmdb_sub = _build_subscribe_obj(tmdbid=100, media_source="themoviedb", media_id="100")
    bgm_sub = _build_subscribe_obj(
        tmdbid=None, bangumiid=100, media_source="bangumi", media_id="100"
    )
    ani_sub = _build_subscribe_obj(
        tmdbid=None, anilistid=555, media_source="anilist", media_id="555"
    )
    plugin_sub = _build_subscribe_obj(
        tmdbid=None, media_source="custom_plugin", media_id="item-1"
    )

    assert _media_identities_match(tmdb_sub, MediaInfo(type=MediaType.MOVIE, bangumi_id=999)) is False
    assert _media_identities_match(tmdb_sub, MediaInfo(type=MediaType.TV, anilist_id=999)) is False
    assert _media_identities_match(bgm_sub, MediaInfo(type=MediaType.TV, bangumi_id=999)) is False
    assert _media_identities_match(bgm_sub, MediaInfo(type=MediaType.TV, bangumi_id=100)) is True
    assert _media_identities_match(ani_sub, MediaInfo(type=MediaType.TV, anilist_id=666)) is False
    assert _media_identities_match(ani_sub, MediaInfo(type=MediaType.TV, anilist_id=555)) is True
    assert _media_identities_match(
        plugin_sub, MediaInfo(type=MediaType.TV, source="custom_plugin", media_id="item-2")
    ) is False
    assert _media_identities_match(
        plugin_sub, MediaInfo(type=MediaType.TV, source="custom_plugin", media_id="item-1")
    ) is True
    # 候选额外携带次级 douban_id 时，主 TMDB ID 一致不得误拒
    assert _media_identities_match(
        tmdb_sub, MediaInfo(type=MediaType.TV, tmdb_id=100, douban_id="26387939")
    ) is True
    # 共同源冲突必须拒绝
    dual_sub = _build_subscribe_obj(tmdbid=100, doubanid="111")
    assert _media_identities_match(
        dual_sub, MediaInfo(type=MediaType.TV, tmdb_id=100, douban_id="222")
    ) is False


def test_match_blocks_pure_bangumi_movie_from_tmdb_movie_subscribe(monkeypatch):
    """纯 Bangumi 电影种子不得穿透 match() 错配 TMDB 电影订阅。"""
    sub = _build_subscribe_obj(
        id=10,
        name="正牌电影",
        type=MediaType.MOVIE.value,
        tmdbid=100,
        media_source="themoviedb",
        media_id="100",
        season=None,
        total_episode=None,
        lack_episode=None,
    )
    target_media = MediaInfo(title="正牌电影", year="2026", type=MediaType.MOVIE, tmdb_id=100)
    wrong_bangumi_media = MediaInfo(
        title="异源番剧剧场版", year="2026", type=MediaType.MOVIE, bangumi_id=999
    )
    torrent_ctx = Context(
        meta_info=MetaInfo("Wrong.Anime.Movie.2026.1080p"),
        media_info=wrong_bangumi_media,
        torrent_info=TorrentInfo(title="Wrong.Anime.Movie.2026.1080p", site=1, site_name="S1"),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "global_vars", SimpleNamespace(is_system_stopped=False))
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value={})))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=[])))
    monkeypatch.setattr(chain, "get_sub_sites", Mock(return_value=[]))
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=target_media))
    monkeypatch.setattr(chain, "check_and_handle_existing_media", Mock(return_value=(False, {})))
    monkeypatch.setattr(chain, "filter_torrents", Mock(return_value=[torrent_ctx.torrent_info]))
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())
    download_mock = Mock(return_value=([], {}))
    monkeypatch.setattr(chain, "_SubscribeChain__download_best_version_with_full_pack_first", download_mock)

    chain.match({"example.test": [torrent_ctx]})

    download_mock.assert_not_called()


def test_match_accepts_tmdb_movie_with_extra_secondary_douban_id(monkeypatch):
    """种子额外携带订阅未记录的次级豆瓣 ID 时，主 TMDB ID 一致仍应正常匹配。"""
    sub = _build_subscribe_obj(
        id=11,
        name="正牌电影",
        type=MediaType.MOVIE.value,
        tmdbid=100,
        media_source="themoviedb",
        media_id="100",
        season=None,
        total_episode=None,
        lack_episode=None,
    )
    target_media = MediaInfo(title="正牌电影", year="2026", type=MediaType.MOVIE, tmdb_id=100)
    candidate_media = MediaInfo(
        title="正牌电影", year="2026", type=MediaType.MOVIE, tmdb_id=100, douban_id="26387939"
    )
    torrent_ctx = Context(
        meta_info=MetaInfo("Valid.Movie.2026.1080p"),
        media_info=candidate_media,
        torrent_info=TorrentInfo(title="Valid.Movie.2026.1080p", site=1, site_name="S1"),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "global_vars", SimpleNamespace(is_system_stopped=False))
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value={})))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=[])))
    monkeypatch.setattr(chain, "get_sub_sites", Mock(return_value=[]))
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=target_media))
    monkeypatch.setattr(chain, "check_and_handle_existing_media", Mock(return_value=(False, {})))
    monkeypatch.setattr(chain, "filter_torrents", Mock(return_value=[torrent_ctx.torrent_info]))
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())
    download_mock = Mock(return_value=([torrent_ctx], {}))
    monkeypatch.setattr(chain, "_SubscribeChain__download_best_version_with_full_pack_first", download_mock)

    chain.match({"example.test": [torrent_ctx]})

    download_mock.assert_called_once()


def test_record_download_facts_rejects_mismatched_bangumi_and_anilist(monkeypatch):
    """下载事实写回必须拒绝异源或不同 ID 的 Bangumi/AniList 资源。"""
    sub = _build_subscribe_obj(
        tmdbid=None, bangumiid=100, media_source="bangumi", media_id="100", total_episode=12
    )
    wrong_download = SimpleNamespace(
        media_info=MediaInfo(type=MediaType.TV, bangumi_id=999),
        meta_info=SimpleNamespace(episode_list=[1]),
        selected_episodes=[1],
        torrent_info=SimpleNamespace(pri_order=90),
        confirmed_full_coverage=False,
    )
    chain = object.__new__(SubscribeChain)
    oper = Mock()
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    snapshot = chain._SubscribeChain__record_subscribe_download_facts(
        sub,
        mediainfo=MediaInfo(title="番剧", type=MediaType.TV, bangumi_id=100),
        downloads=[wrong_download],
    )

    assert snapshot["episodes"] == []
    oper.update.assert_not_called()


# ---------------------------------------------------------------------------
# S-P0-2: type 与 episode_group 隔离
# ---------------------------------------------------------------------------


def test_subscribe_and_history_exists_isolate_movie_tv_and_normalize_episode_group():
    """同 TMDB ID 的电影与电视剧不得互斥，episode_group 空串须归一化为 None。"""
    engine, session_local = _memory_session_factory()
    try:
        with session_local() as db:
            oper = SubscribeOper(db)
            tv_media = MediaInfo(title="同名剧集", year="2026", type=MediaType.TV, tmdb_id=100)
            movie_media = MediaInfo(title="同名电影", year="2026", type=MediaType.MOVIE, tmdb_id=100)

            tv_sid, tv_msg = oper.add(tv_media, season=1, episode_group="")
            assert tv_msg == "新增订阅成功"
            assert oper.get(tv_sid).episode_group is None

            # 同 tmdbid 的电影（season=None）必须允许创建，不得命中 TV 记录
            movie_sid, movie_msg = oper.add(movie_media, season=None, episode_group="   ")
            assert movie_msg == "新增订阅成功"
            assert movie_sid != tv_sid
            assert oper.get(movie_sid).episode_group is None

            # 空串与 None 视为同一分组，不能重复创建
            dup_sid, dup_msg = oper.add(tv_media, season=1, episode_group=None)
            assert dup_sid == tv_sid
            assert dup_msg == "订阅已存在"

            # 独立 episode_group 可共存
            eg_sid, eg_msg = oper.add(tv_media, season=1, episode_group="grp-1")
            assert eg_msg == "新增订阅成功"
            assert eg_sid != tv_sid

            # Subscribe.exists 查电影(season=None)不命中 TV(season=1)
            assert Subscribe.exists(db, tmdbid=100, season=None).id == movie_sid
            assert Subscribe.exists(db, tmdbid=100, season=None, mtype=MediaType.MOVIE.value).id == movie_sid
            assert Subscribe.exists(db, tmdbid=100, season=1, mtype=MediaType.TV.value).id == tv_sid
            assert Subscribe.exists(db, tmdbid=100, season=1, mtype=MediaType.MOVIE.value) is None

            # SubscribeHistory.exists 同样按 type、season 与归一化 episode_group 隔离
            oper.add_history(
                name="同名剧集", type=MediaType.TV.value, tmdbid=100,
                media_source="themoviedb", media_id="100", season=1, episode_group="",
            )
            assert oper.exist_history(tmdbid=100, season=None, mtype=MediaType.MOVIE.value) is False
            assert oper.exist_history(tmdbid=100, season=None) is False
            assert oper.exist_history(tmdbid=100, season=1, episode_group=None, mtype=MediaType.TV.value) is True
            assert oper.exist_history(tmdbid=100, season=1, episode_group="", mtype=MediaType.TV.value) is True
    finally:
        engine.dispose()


def test_media_endpoint_get_and_delete_isolate_movie_and_tv_same_tmdbid():
    """GET/DELETE /media/{mediaid} 在 season=None 时不得命中或误删带季号的 TV 订阅。"""
    async def _run():
        engine = create_async_engine("sqlite+aiosqlite:///:memory:")
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        async_session = async_sessionmaker(engine, expire_on_commit=False, class_=AsyncSession)
        admin = SimpleNamespace(name="admin", is_superuser=True)
        try:
            async with async_session() as db:
                tv_row = Subscribe(
                    name="同名剧", type=MediaType.TV.value, tmdbid=100,
                    media_source="themoviedb", media_id="100", season=1,
                    state="R", username="admin",
                )
                movie_row = Subscribe(
                    name="同名片", type=MediaType.MOVIE.value, tmdbid=100,
                    media_source="themoviedb", media_id="100", season=None,
                    state="R", username="admin",
                )
                db.add_all([tv_row, movie_row])
                await db.commit()
                await db.refresh(tv_row)
                await db.refresh(movie_row)

                # GET 无 season 时仅返回电影，不命中 TV S01
                got_movie = await subscribe_endpoint.subscribe_mediaid(
                    mediaid="tmdb:100", season=None, db=db, current_user=admin
                )
                assert got_movie.id == movie_row.id

                # GET 显式按 type=电视剧 查到 TV
                got_tv = await subscribe_endpoint.subscribe_mediaid(
                    mediaid="tmdb:100", season=1, type="电视剧", db=db, current_user=admin
                )
                assert got_tv.id == tv_row.id

                # DELETE /media/tmdb:100 无 season 仅删除电影，保留 TV S01
                with patch(
                    "app.api.endpoints.subscribe.eventmanager.async_send_event",
                    new=AsyncMock(),
                ):
                    resp = await subscribe_endpoint.delete_subscribe_by_mediaid(
                        mediaid="tmdb:100", season=None, db=db, current_user=admin
                    )
                assert resp.success is True
                assert await Subscribe.async_get(db, movie_row.id) is None
                assert await Subscribe.async_get(db, tv_row.id) is not None
        finally:
            await engine.dispose()

    asyncio.run(_run())


# ---------------------------------------------------------------------------
# S-P0-3: 多版本 decision_summary 保留 + 电影多版本洗版 current_priority 更新
# ---------------------------------------------------------------------------


def test_version_view_and_record_facts_preserve_decision_summary(monkeypatch):
    """build_subscribe_version_view 与 __record_version_download_facts 不得自擦 decision_summary。"""
    v1_summary = {
        "target": "S01E01-E12",
        "searched": 3,
        "matched": 1,
        "downloaded": 1,
        "result": "downloaded",
        "reason": None,
        "updated_at": "2026-12-04 10:00:00",
    }
    v2_summary = {
        "target": "S01E01-E12",
        "searched": 2,
        "matched": 0,
        "downloaded": 0,
        "result": "filtered",
        "reason": "未通过制作组",
        "updated_at": "2026-12-04 09:00:00",
    }
    parent = _build_subscribe_obj(
        version_mode="all",
        version_rules=[
            {"id": "v1", "name": "版本1", "enabled": True, "settings": {"best_version": 0}},
            {"id": "v2", "name": "版本2", "enabled": True, "settings": {"best_version": 0}},
        ],
        version_progress={
            "v1": {"note": [], "lack_episode": 12, "decision_summary": deepcopy(v1_summary)},
            "v2": {"note": [], "lack_episode": 12, "decision_summary": deepcopy(v2_summary)},
        },
    )
    view_v1 = build_subscribe_version_view(parent, parent.version_rules[0])
    assert view_v1.decision_summary == v1_summary

    media = MediaInfo(title="双版本剧", type=MediaType.TV, tmdb_id=100)
    download = SimpleNamespace(
        version_rule_id="v1",
        media_info=media,
        selected_episodes=[1],
        meta_info=SimpleNamespace(episode_list=[1]),
        torrent_info=SimpleNamespace(pri_order=80),
        confirmed_full_coverage=False,
    )
    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: Mock())

    chain._SubscribeChain__record_version_download_facts(
        parent, media, [download], no_exists={}, runtime_view=view_v1
    )

    assert parent.version_progress["v1"]["decision_summary"] == v1_summary
    assert parent.version_progress["v2"]["decision_summary"] == v2_summary


def test_movie_multi_version_best_version_updates_current_priority(monkeypatch):
    """电影多版本洗版下载时必须更新 current_priority，达到 100 时标记完成。"""
    parent = _build_subscribe_obj(
        name="洗版电影",
        type=MediaType.MOVIE.value,
        season=None,
        total_episode=None,
        lack_episode=None,
        version_mode="all",
        version_rules=[
            {"id": "m1", "name": "4K洗版", "enabled": True, "settings": {"best_version": 1}},
        ],
        version_progress={},
    )
    media = MediaInfo(title="洗版电影", type=MediaType.MOVIE, tmdb_id=100)
    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: Mock())

    # 首轮下载 pri_order=80 -> 尚未完成
    dl_80 = SimpleNamespace(
        version_rule_id="m1",
        media_info=media,
        meta_info=SimpleNamespace(episode_list=[]),
        torrent_info=SimpleNamespace(pri_order=80),
    )
    chain._SubscribeChain__record_version_download_facts(parent, media, [dl_80])
    assert parent.version_progress["m1"]["current_priority"] == 80
    assert parent.version_progress["m1"]["completed"] is False

    # 二轮下载 pri_order=100 -> 完成
    dl_100 = SimpleNamespace(
        version_rule_id="m1",
        media_info=media,
        meta_info=SimpleNamespace(episode_list=[]),
        torrent_info=SimpleNamespace(pri_order=100),
    )
    chain._SubscribeChain__record_version_download_facts(parent, media, [dl_100])
    assert parent.version_progress["m1"]["current_priority"] == 100
    assert parent.version_progress["m1"]["completed"] is True


# ---------------------------------------------------------------------------
# S-P0-4: add / async_add 查重与防重复通知
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("exist_ok", [False, True])
def test_add_duplicate_never_sends_added_notification_event_or_stats(monkeypatch, exist_ok):
    """重复调用 SubscribeChain.add 时绝不重复发送新增通知、SubscribeAdded 事件和统计上报。"""
    engine, session_local = _memory_session_factory()
    try:
        with session_local() as db:
            media = MediaInfo(
                title="重复测试电影", year="2026", type=MediaType.MOVIE, tmdb_id=7777
            )
            chain = object.__new__(SubscribeChain)
            monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: SubscribeOper(db))
            monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
            monkeypatch.setattr(chain, "obtain_images", Mock())
            monkeypatch.setattr(chain, "_SubscribeChain__get_category_rule", Mock(return_value=None))
            monkeypatch.setattr(chain, "_SubscribeChain__get_default_kwargs", Mock(return_value={}))
            post_msg = Mock()
            send_event = Mock(return_value=None)
            sub_reg = Mock()
            monkeypatch.setattr(chain, "post_message", post_msg)
            monkeypatch.setattr(subscribe_module.eventmanager, "send_event", send_event)
            monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_reg_async", sub_reg)

            first_sid, first_msg = chain.add(
                title="重复测试电影", year="2026", mtype=MediaType.MOVIE,
                tmdbid=7777, exist_ok=exist_ok, _skip_subscribe_intercept=True,
            )
            assert first_sid is not None
            assert first_msg == "新增订阅成功"
            assert post_msg.call_count == 1
            assert send_event.call_count == 1
            assert sub_reg.call_count == 1

            post_msg.reset_mock()
            send_event.reset_mock()
            sub_reg.reset_mock()

            second_sid, second_msg = chain.add(
                title="重复测试电影", year="2026", mtype=MediaType.MOVIE,
                tmdbid=7777, exist_ok=exist_ok, _skip_subscribe_intercept=True,
            )
            assert second_msg == "订阅已存在"
            if exist_ok:
                assert second_sid == first_sid
                post_msg.assert_not_called()
            else:
                assert second_sid is None
                # exist_ok=False 可发失败提示，但绝不得发送 SubscribeAdded 通知
                assert all(
                    call.args[0].ctype != ContentType.SubscribeAdded
                    for call in post_msg.call_args_list
                )
            send_event.assert_not_called()
            sub_reg.assert_not_called()
    finally:
        engine.dispose()


@pytest.mark.parametrize("exist_ok", [False, True])
def test_async_add_duplicate_suppresses_added_side_effects(monkeypatch, exist_ok):
    """重复调用 SubscribeChain.async_add 时绝不重复发送新增通知、事件和统计上报。"""
    media = MediaInfo(title="异步重复片", year="2026", type=MediaType.MOVIE, tmdb_id=8888)
    chain = object.__new__(SubscribeChain)
    oper = Mock()

    async def _fake_async_add(**kwargs):
        meta = kwargs.get("_result_meta")
        if isinstance(meta, dict):
            meta["created"] = False
            meta["existed"] = True
        return 42, "订阅已存在"

    oper.async_add = AsyncMock(side_effect=_fake_async_add)
    oper.async_get = AsyncMock(return_value=SimpleNamespace(poster=None))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(chain, "async_recognize_media", AsyncMock(return_value=media))
    monkeypatch.setattr(chain, "async_obtain_images", AsyncMock())
    monkeypatch.setattr(chain, "_SubscribeChain__get_category_rule", Mock(return_value=None))
    monkeypatch.setattr(chain, "_SubscribeChain__get_default_kwargs", Mock(return_value={}))
    async_post = AsyncMock()
    async_event = AsyncMock(return_value=None)
    async_reg = AsyncMock()
    monkeypatch.setattr(chain, "async_post_message", async_post)
    monkeypatch.setattr(subscribe_module.eventmanager, "async_send_event", async_event)
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "async_sub_reg", async_reg)

    sid, msg = asyncio.run(
        chain.async_add(
            title="异步重复片", year="2026", mtype=MediaType.MOVIE,
            tmdbid=8888, exist_ok=exist_ok, _skip_subscribe_intercept=True,
        )
    )
    assert msg == "订阅已存在"
    assert sid == (42 if exist_ok else None)
    assert all(
        call.args[0].ctype != ContentType.SubscribeAdded
        for call in async_post.await_args_list
    )
    async_event.assert_not_awaited()
    async_reg.assert_not_awaited()


# ---------------------------------------------------------------------------
# S-P0-5: 缺失集计算高危修复
# ---------------------------------------------------------------------------


def test_skip_library_check_respects_manual_and_effective_total_episode():
    """skip_library_check=1 时必须尊重 manual_total_episode 扩展与缩减。"""
    chain = object.__new__(SubscribeChain)
    media = MediaInfo(
        title="长番", type=MediaType.TV, tmdb_id=100, seasons={1: list(range(1, 13))}
    )
    meta = MetaInfo("长番")
    meta.type = MediaType.TV
    meta.begin_season = 1

    # 手动扩展到 24 集，仅下载 1..12，不得误判完成
    sub_expanded = _build_subscribe_obj(
        skip_library_check=1,
        manual_total_episode=1,
        total_episode=24,
        note=list(range(1, 13)),
    )
    exist_flag, no_exists = chain.resolve_subscribe_missing(sub_expanded, meta, media)
    assert exist_flag is False
    assert no_exists["tmdb:100"][1].episodes == list(range(13, 25))
    assert no_exists["tmdb:100"][1].total_episode == 24

    # 手动缩减到 6 集且 1..6 已下载 -> 正常完成
    sub_shrunk = _build_subscribe_obj(
        skip_library_check=1,
        manual_total_episode=1,
        total_episode=6,
        note=list(range(1, 7)),
    )
    exist_flag2, no_exists2 = chain.resolve_subscribe_missing(sub_shrunk, meta, media)
    assert exist_flag2 is True
    assert no_exists2 == {}


def test_start_episode_greater_than_total_never_completes():
    """start_episode > total_episode 在所有缺集分支均须拦截，禁止误判完成归档。"""
    chain = object.__new__(SubscribeChain)
    media = MediaInfo(
        title="错配范围剧", type=MediaType.TV, tmdb_id=100, seasons={1: list(range(1, 13))}
    )
    meta = MetaInfo("错配范围剧")
    meta.type = MediaType.TV
    meta.begin_season = 1

    # 1. __get_subscribe_no_exits 整季与部分缺失
    for episodes in ([], [1, 2, 3]):
        no_exists = {
            "tmdb:100": {
                1: schemas.NotExistMediaInfo(
                    season=1, episodes=episodes, total_episode=12, start_episode=1
                )
            }
        }
        flag, left = SubscribeChain._SubscribeChain__get_subscribe_no_exits(
            subscribe_name="错配范围剧 S01",
            no_exists=no_exists,
            mediakey="tmdb:100",
            begin_season=1,
            total_episode=12,
            start_episode=15,
        )
        assert flag is False
        assert left == {}

    # 2. skip_library_check=1
    sub_skip = _build_subscribe_obj(
        skip_library_check=1, manual_total_episode=1, total_episode=12, start_episode=15
    )
    assert chain.resolve_subscribe_missing(sub_skip, meta, media) == (False, {})

    # 3. 多版本视图
    parent = _build_subscribe_obj(
        manual_total_episode=1,
        total_episode=12,
        start_episode=15,
        version_rules=[
            {"id": "v1", "name": "A", "enabled": True, "settings": {"total_episode": 12, "start_episode": 15, "manual_total_episode": 1}},
            {"id": "v2", "name": "B", "enabled": True, "settings": {}},
        ],
    )
    view = build_subscribe_version_view(parent, parent.version_rules[0])
    assert chain.resolve_subscribe_missing(view, meta, media) == (False, {})

    # 4. 分集洗版
    sub_bv = _build_subscribe_obj(
        best_version=1, manual_total_episode=1, total_episode=12, start_episode=15
    )
    assert chain.resolve_subscribe_missing(sub_bv, meta, media) == (False, {})


def test_get_subscribe_no_exists_none_bounds_and_missing_season_safe():
    """begin_season=None 或缺失字典不含目标季时不得 TypeError 也不得凭空造缺集。"""
    # 整剧订阅 begin_season=None + total_episode=None + downloaded_episodes=[1]
    whole_show_no_exists = {
        "tmdb:100": {
            1: schemas.NotExistMediaInfo(season=1, episodes=[1, 2], total_episode=12, start_episode=1)
        }
    }
    flag, left = SubscribeChain._SubscribeChain__get_subscribe_no_exits(
        subscribe_name="整剧",
        no_exists=deepcopy(whole_show_no_exists),
        mediakey="tmdb:100",
        begin_season=None,
        total_episode=None,
        start_episode=None,
        downloaded_episodes=[1],
    )
    assert flag is False
    assert None not in left["tmdb:100"]

    # 单季 begin_season=1 不在 no_exists[mediakey] 中（媒体库本已完整）-> 不凭空造 1 季缺集
    other_season_only = {
        "tmdb:100": {
            2: schemas.NotExistMediaInfo(season=2, episodes=[1], total_episode=12, start_episode=1)
        }
    }
    flag2, left2 = SubscribeChain._SubscribeChain__get_subscribe_no_exits(
        subscribe_name="第一季",
        no_exists=deepcopy(other_season_only),
        mediakey="tmdb:100",
        begin_season=1,
        total_episode=12,
        start_episode=1,
        downloaded_episodes=[1],
    )
    assert flag2 is False
    assert 1 not in left2["tmdb:100"]

    # start/total 为 None 的整季缺失也不崩溃
    none_bounds = {
        "tmdb:100": {
            1: schemas.NotExistMediaInfo(season=1, episodes=[], total_episode=None, start_episode=None)
        }
    }
    flag3, left3 = SubscribeChain._SubscribeChain__get_subscribe_no_exits(
        subscribe_name="空范围",
        no_exists=none_bounds,
        mediakey="tmdb:100",
        begin_season=1,
        total_episode=None,
        start_episode=None,
        downloaded_episodes=[1],
    )
    assert flag3 is False
    assert left3 == {}


# ---------------------------------------------------------------------------
# S-P0-6: 多版本总集数不覆写父行 DB
# ---------------------------------------------------------------------------


def test_refresh_total_episode_before_completion_does_not_overwrite_parent_db(monkeypatch):
    """独立剧集组版本刷新总集数时仅写版本进度，不得覆写父行 DB total_episode。"""
    parent = _build_subscribe_obj(
        id=55,
        total_episode=12,
        lack_episode=12,
        episode_group=None,
        manual_total_episode=0,
        version_rules=[
            {
                "id": "v1",
                "name": "剧集组A",
                "enabled": True,
                "settings": {"episode_group": "grpA", "total_episode": 12, "manual_total_episode": 0},
            },
            {
                "id": "v2",
                "name": "主分组",
                "enabled": True,
                "settings": {"episode_group": None, "total_episode": 12, "manual_total_episode": 0},
            },
        ],
        version_progress={},
    )
    view_v1 = build_subscribe_version_view(parent, parent.version_rules[0])
    media = MediaInfo(title="测试剧", type=MediaType.TV, tmdb_id=100, seasons={1: list(range(1, 25))})
    updates = []
    oper = Mock()
    oper.update.side_effect = lambda sid, payload: updates.append((sid, deepcopy(payload)))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))

    chain = object.__new__(SubscribeChain)
    chain._SubscribeChain__refresh_total_episode_before_completion(
        subscribe=view_v1, mediainfo=media, meta=build_subscribe_meta(view_v1), mediakey="tmdb:100"
    )

    assert view_v1.total_episode == 24
    assert parent.total_episode == 12
    assert parent.lack_episode == 12
    assert parent.version_progress["v1"]["total_episode"] == 24
    assert parent.version_progress["v1"]["episode_group"] == "grpA"
    assert updates
    assert all(set(payload.keys()) == {"version_progress"} for _, payload in updates)


# ---------------------------------------------------------------------------
# S-P0-7: update_subscribe exclude_unset 保护 + 首次升级多版本进度迁移
# ---------------------------------------------------------------------------


def test_update_subscribe_partial_put_preserves_name_and_total_episode():
    """部分 PUT 仅更新显式传入字段，不会清空 total_episode 或误置 manual_total_episode=1。"""
    async def _run():
        engine = create_async_engine("sqlite+aiosqlite:///:memory:")
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        async_session = async_sessionmaker(engine, expire_on_commit=False, class_=AsyncSession)
        admin = SimpleNamespace(name="admin", is_superuser=True)
        try:
            async with async_session() as db:
                row = Subscribe(
                    name="原始剧名",
                    type=MediaType.TV.value,
                    tmdbid=501,
                    season=1,
                    total_episode=12,
                    lack_episode=4,
                    manual_total_episode=0,
                    state="R",
                    username="admin",
                )
                db.add(row)
                await db.commit()
                await db.refresh(row)

                with patch(
                    "app.api.endpoints.subscribe.eventmanager.async_send_event",
                    new=AsyncMock(),
                ):
                    resp = await subscribe_endpoint.update_subscribe(
                        subscribe_in=SubscribeSchema(id=row.id, keyword="custom-kw"),
                        db=db,
                        current_user=admin,
                    )
                assert resp.success is True
                updated = await Subscribe.async_get(db, row.id)
                assert updated.name == "原始剧名"
                assert updated.keyword == "custom-kw"
                assert updated.total_episode == 12
                assert updated.lack_episode == 4
                assert updated.manual_total_episode == 0
        finally:
            await engine.dispose()

    asyncio.run(_run())


def test_update_subscribe_migrates_legacy_progress_on_first_multi_version_upgrade():
    """旧单订阅首次保存非空 version_rules 时，自动将父行进度迁移到首个版本且不覆盖既有进度。"""
    async def _run():
        engine = create_async_engine("sqlite+aiosqlite:///:memory:")
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        async_session = async_sessionmaker(engine, expire_on_commit=False, class_=AsyncSession)
        admin = SimpleNamespace(name="admin", is_superuser=True)
        try:
            async with async_session() as db:
                row = Subscribe(
                    name="升级多版本剧",
                    type=MediaType.TV.value,
                    tmdbid=502,
                    season=1,
                    total_episode=12,
                    lack_episode=9,
                    note=[1, 2, 3],
                    episode_priority={"1": 80, "2": 90},
                    current_priority=80,
                    state="R",
                    username="admin",
                    version_rules=[],
                    version_progress={},
                )
                db.add(row)
                await db.commit()
                await db.refresh(row)

                rules_payload = [
                    {
                        "id": "v1",
                        "name": "主版本",
                        "enabled": True,
                        "settings": {"best_version": 0},
                    },
                    {
                        "id": "v2",
                        "name": "精校版",
                        "enabled": True,
                        "settings": {"best_version": 0},
                    },
                ]
                with patch(
                    "app.api.endpoints.subscribe.eventmanager.async_send_event",
                    new=AsyncMock(),
                ):
                    resp = await subscribe_endpoint.update_subscribe(
                        subscribe_in=SubscribeSchema(id=row.id, version_rules=rules_payload),
                        db=db,
                        current_user=admin,
                    )
                assert resp.success is True
                updated = await Subscribe.async_get(db, row.id)
                assert updated.version_mode == "all"
                assert "v1" in updated.version_progress
                assert updated.version_progress["v1"]["note"] == [1, 2, 3]
                assert updated.version_progress["v1"]["lack_episode"] == 9
                assert updated.version_progress["v1"]["episode_priority"] == {"1": 80, "2": 90}
                assert updated.version_progress["v1"]["current_priority"] == 80
                assert "v2" not in updated.version_progress

                # 再次更新 version_rules 不得覆盖已有的 v1 进度
                updated.version_progress["v1"]["note"] = [1, 2, 3, 4]
                await updated.async_update(db, {"version_progress": dict(updated.version_progress)})
                with patch(
                    "app.api.endpoints.subscribe.eventmanager.async_send_event",
                    new=AsyncMock(),
                ):
                    resp2 = await subscribe_endpoint.update_subscribe(
                        subscribe_in=SubscribeSchema(id=row.id, version_rules=rules_payload),
                        db=db,
                        current_user=admin,
                    )
                assert resp2.success is True
                reloaded = await Subscribe.async_get(db, row.id)
                assert reloaded.version_progress["v1"]["note"] == [1, 2, 3, 4]
        finally:
            await engine.dispose()

    asyncio.run(_run())


# ---------------------------------------------------------------------------
# P1-1 & P1-7: recompute-progress unchanged + 正则 422 与列表容错
# ---------------------------------------------------------------------------


def test_recompute_progress_returns_success_when_unchanged():
    """进度一致返回 reason='unchanged' 时，recompute-progress 接口必须返回 success=True。"""
    sub = _build_subscribe_obj(id=99)
    with patch(
        "app.api.endpoints.subscribe.Subscribe.async_get",
        new=AsyncMock(return_value=sub),
    ), patch(
        "app.api.endpoints.subscribe.SubscribeChain.refresh_subscribe_progress",
        return_value={"scene": "manual_recompute", "updated": False, "fields": [], "reason": "unchanged"},
    ):
        resp = asyncio.run(
            subscribe_endpoint.recompute_subscribe_progress(
                subid=99,
                db=object(),
                current_user=SimpleNamespace(name="admin", is_superuser=True),
            )
        )
    assert resp.success is True
    assert resp.data["reason"] == "unchanged"


def test_invalid_release_group_raises_validation_error_and_list_skips_dirty_row():
    """非法 release_group 正则必须转成 Pydantic ValidationError(422)，列表序列化安全跳过脏行。"""
    with pytest.raises(ValidationError):
        SubscribeVersionRule(id="v1", name="坏正则", release_group="[abc", settings={})

    good_row = _build_subscribe_obj(id=1, name="正常订阅")
    dirty_row = _build_subscribe_obj(
        id=2,
        name="历史脏正则订阅",
        version_mode="all",
        version_rules=[{"id": "bad", "name": "坏规则", "release_group": "[unclosed", "settings": {}}],
    )
    items = subscribe_endpoint._serialize_subscribe_items([good_row, dirty_row], scene="订阅列表")
    assert [item.id for item in items] == [1]


# ---------------------------------------------------------------------------
# S-P0-10: check_transfer_complete 加固 + TransferFailed 撤回
# ---------------------------------------------------------------------------


def test_check_transfer_complete_supports_p_anilist_range_and_skips_isolated(monkeypatch):
    """整理完成回调应持锁、支持 P 态与 AniList、过滤 start_episode 范围并跳过隔离模式订阅。"""
    sub_p_anilist = _build_subscribe_obj(
        id=1,
        name="AniList追更",
        tmdbid=None,
        anilistid=4200,
        media_source="anilist",
        media_id="4200",
        state="P",
        start_episode=13,
        total_episode=24,
        lack_episode=12,
        note=[],
    )
    sub_skip_lib = _build_subscribe_obj(
        id=2, tmdbid=None, anilistid=4200, media_source="anilist", media_id="4200",
        skip_library_check=1, note=[],
    )
    sub_best_ver = _build_subscribe_obj(
        id=3, tmdbid=None, anilistid=4200, media_source="anilist", media_id="4200",
        best_version=1, note=[],
    )
    sub_multi_ver = _build_subscribe_obj(
        id=4, tmdbid=None, anilistid=4200, media_source="anilist", media_id="4200",
        version_rules=[{"id": "v1", "name": "A", "enabled": True, "settings": {}}], note=[],
    )

    meta = MetaInfo("Test.Anime.S01E01")
    meta.begin_season = 1
    # E05 在 start_episode=13 范围外，E13 在范围内
    meta.set_episode_list([5, 13])
    event = Event(
        EventType.TransferComplete,
        {
            "mediainfo": MediaInfo(title="AniList追更", type=MediaType.TV, anilist_id=4200),
            "meta": meta,
            "transferinfo": TransferInfo(success=True),
        },
    )

    chain = object.__new__(SubscribeChain)
    lock_events = []

    class _TrackingLock:
        """记录加锁/释放行为的测试锁替身。"""

        def acquire(self, **_kwargs):
            lock_events.append("acquire")
            return True

        def release(self):
            lock_events.append("release")

    chain._rlock = _TrackingLock()
    oper = Mock()
    oper.list.side_effect = lambda state=None: (
        [sub_p_anilist, sub_skip_lib, sub_best_ver, sub_multi_ver] if state == "R,N,P" else []
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock())

    chain.check_transfer_complete(event)

    assert lock_events == ["acquire", "release"]
    oper.update.assert_called_once()
    assert oper.update.call_args.args[0] == 1
    assert oper.update.call_args.args[1]["note"] == [13]
    assert oper.update.call_args.args[1]["lack_episode"] == 11


def test_check_transfer_failed_rolls_back_note_and_lack_for_single_and_versioned(monkeypatch):
    """TransferFailed 应加锁撤回命中集号的已完成标记并重算 lack_episode。"""
    sub_single = _build_subscribe_obj(
        id=10,
        name="普通剧",
        tmdbid=900,
        media_source="themoviedb",
        media_id="900",
        state="R",
        start_episode=1,
        total_episode=12,
        lack_episode=9,
        note=[1, 2, 3],
    )
    sub_versioned = _build_subscribe_obj(
        id=11,
        name="多版本剧",
        tmdbid=900,
        media_source="themoviedb",
        media_id="900",
        state="P",
        total_episode=12,
        version_rules=[
            {"id": "v1", "name": "组1", "enabled": True, "settings": {}},
            {"id": "v2", "name": "组2", "enabled": True, "settings": {}},
        ],
        version_progress={
            "v1": {"note": [1, 2, 3], "lack_episode": 9, "total_episode": 12, "completed": True},
            "v2": {"note": [1, 2, 3], "lack_episode": 9, "total_episode": 12, "completed": False},
        },
    )

    meta = MetaInfo("Show.S01E03")
    meta.begin_season = 1
    meta.set_episode_list([3])
    event = Event(
        EventType.TransferFailed,
        {
            "mediainfo": MediaInfo(title="普通剧", type=MediaType.TV, tmdb_id=900),
            "meta": meta,
            "transferinfo": TransferInfo(success=False, message="文件损坏"),
            "download_hash": "hash-v1",
        },
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    oper = Mock()
    oper.list.side_effect = lambda state=None: [sub_single, sub_versioned] if state == "R,N,P" else []
    dh_oper = Mock()
    dh_oper.get_by_hash.return_value = SimpleNamespace(version_rule_id="v1")
    send_event = Mock()
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "DownloadHistoryOper", lambda: dh_oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", send_event)

    chain.check_transfer_failed(event)

    assert sub_single.note == [1, 2]
    assert sub_single.lack_episode == 10
    assert sub_versioned.version_progress["v1"]["note"] == [1, 2]
    assert sub_versioned.version_progress["v1"]["lack_episode"] == 10
    assert sub_versioned.version_progress["v1"]["completed"] is False
    # 通过 download_hash 精确关联 v1，不误撤回 v2
    assert sub_versioned.version_progress["v2"]["note"] == [1, 2, 3]
    assert send_event.call_count == 2


# ---------------------------------------------------------------------------
# S-P0-12: save_path 空白归一化、{name} 净化与保存前预校验
# ---------------------------------------------------------------------------


def test_save_path_sanitization_normalization_and_prevalidation(monkeypatch):
    """save_path 空白归一化为 None，{name} 净化路径非法字符，非法路径保存前即拦截。"""
    assert _sanitize_path_segment("A/B\\..:C*D? (2026)") == "A B C D (2026)"
    assert _sanitize_path_segment("孤独摇滚 (2022)") == "孤独摇滚 (2022)"

    # 分类规则 {name} 替换净化
    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(
        subscribe_module,
        "SystemConfigOper",
        lambda: Mock(get=Mock(return_value={})),
    )
    defaults = chain._SubscribeChain__get_default_kwargs(
        MediaType.TV,
        category_rule={"save_path": "/downloads/anime/{name}"},
        media_name="../../bad/Show:Name (2026)",
    )
    assert defaults["save_path"] == "/downloads/anime/bad Show Name (2026)"

    # 空白 save_path 归一化为 None
    blank_defaults = chain._SubscribeChain__get_default_kwargs(
        MediaType.TV, save_path="   "
    )
    assert blank_defaults["save_path"] is None

    # 配置允许下载目录 /downloads 后，越界路径在 create_subscribe / update_subscribe / add 全部被拒绝
    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: [
            TransferDirectoryConf(name="本地", priority=1, storage="local", download_path="/downloads")
        ],
    )
    admin = SimpleNamespace(name="admin", is_superuser=True)

    resp_create = asyncio.run(
        subscribe_endpoint.create_subscribe(
            subscribe_in=SubscribeSchema(
                name="测试片", type=MediaType.MOVIE.value, save_path="/etc/shadow"
            ),
            current_user=admin,
        )
    )
    assert resp_create.success is False
    assert "保存路径" in resp_create.message

    # update_subscribe 同样预校验越界路径，空白则归一化为 None
    existing = _build_subscribe_obj(id=77, save_path="/downloads/tv")
    existing.async_update = AsyncMock()
    with patch(
        "app.api.endpoints.subscribe.Subscribe.async_get",
        new=AsyncMock(side_effect=[existing, existing]),
    ), patch(
        "app.api.endpoints.subscribe.eventmanager.async_send_event",
        new=AsyncMock(),
    ):
        bad_upd = asyncio.run(
            subscribe_endpoint.update_subscribe(
                subscribe_in=SubscribeSchema(id=77, save_path="/outside/dir"),
                db=object(),
                current_user=admin,
            )
        )
        assert bad_upd.success is False
        assert "保存路径" in bad_upd.message
        existing.async_update.assert_not_awaited()

    with patch(
        "app.api.endpoints.subscribe.Subscribe.async_get",
        new=AsyncMock(side_effect=[existing, existing]),
    ), patch(
        "app.api.endpoints.subscribe.eventmanager.async_send_event",
        new=AsyncMock(),
    ):
        blank_upd = asyncio.run(
            subscribe_endpoint.update_subscribe(
                subscribe_in=SubscribeSchema(id=77, save_path="   "),
                db=object(),
                current_user=admin,
            )
        )
        assert blank_upd.success is True
        assert existing.async_update.await_args.args[1]["save_path"] is None

    # SubscribeChain.add / async_add 直接传入越界 save_path 也应在落库前拒绝
    media = MediaInfo(title="路径测试片", year="2026", type=MediaType.MOVIE, tmdb_id=6666)
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
    monkeypatch.setattr(chain, "async_recognize_media", AsyncMock(return_value=media))
    monkeypatch.setattr(chain, "obtain_images", Mock())
    monkeypatch.setattr(chain, "async_obtain_images", AsyncMock())
    monkeypatch.setattr(chain, "_SubscribeChain__get_category_rule", Mock(return_value=None))
    oper_mock = Mock()
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper_mock)

    sid_sync, msg_sync = chain.add(
        title="路径测试片", year="2026", mtype=MediaType.MOVIE, tmdbid=6666,
        save_path="/var/tmp/forbidden", _skip_subscribe_intercept=True,
    )
    assert sid_sync is None
    assert "保存路径无效" in msg_sync
    oper_mock.add.assert_not_called()

    sid_async, msg_async = asyncio.run(
        chain.async_add(
            title="路径测试片", year="2026", mtype=MediaType.MOVIE, tmdbid=6666,
            save_path="/var/tmp/forbidden", _skip_subscribe_intercept=True,
        )
    )
    assert sid_async is None
    assert "保存路径无效" in msg_async
    oper_mock.async_add.assert_not_called()


# ---------------------------------------------------------------------------
# 跨模块契约: SubscribeChain.get_params 映射 size 并保留原键
# ---------------------------------------------------------------------------


def test_get_params_maps_size_by_subscribe_type_and_preserves_legacy_keys(monkeypatch):
    """get_params 应按订阅类型映射 tv_size/movie_size 到 size，同时保留全部原键。"""
    monkeypatch.setattr(
        subscribe_module,
        "SystemConfigOper",
        lambda: Mock(
            get=Mock(
                return_value={
                    "tv_size": "1-10",
                    "movie_size": "5-50",
                    "min_seeders": 5,
                    "min_seeders_time": 12,
                }
            )
        ),
    )
    tv_sub = _build_subscribe_obj(type=MediaType.TV.value)
    tv_params = SubscribeChain.get_params(tv_sub)
    assert tv_params["size"] == "1-10"
    assert tv_params["tv_size"] == "1-10"
    assert tv_params["movie_size"] == "5-50"
    assert tv_params["min_seeders"] == 5
    assert tv_params["min_seeders_time"] == 12

    movie_sub = _build_subscribe_obj(type=MediaType.MOVIE.value)
    movie_params = SubscribeChain.get_params(movie_sub)
    assert movie_params["size"] == "5-50"
    assert movie_params["movie_size"] == "5-50"


def test_subscribe_shares_tolerates_single_invalid_regex_record(monkeypatch):
    """GET /subscribe/shares 存在单条非法正则或 ReDoS 分享时跳过坏数据，不打挂整页 500。"""
    raw_shares = [
        {"id": 1, "share_title": "正常分享", "name": "好剧", "type": "电视剧", "include": "ADWeb"},
        {"id": 2, "share_title": "坏正则分享", "name": "坏剧", "type": "电视剧", "include": "[unclosed"},
        {"id": 3, "share_title": "ReDoS分享", "name": "慢剧", "type": "电影", "quality": "(a+)+$"},
        {"id": 4, "share_title": "正常电影", "name": "好片", "type": "电影", "resolution": "4K|2160p|x2160"},
    ]
    monkeypatch.setattr(
        subscribe_endpoint.MoviePilotServerHelper,
        "async_get_subscribe_shares",
        AsyncMock(return_value=raw_shares),
    )
    user = SimpleNamespace(name="member", is_active=True, is_superuser=False)
    items = asyncio.run(subscribe_endpoint.subscribe_shares(_=user))
    assert [item["id"] for item in items] == [1, 4]
    # 同步通过 FastAPI response_model 端到端校验不抛 500 ResponseValidationError
    from fastapi import FastAPI
    from fastapi.testclient import TestClient
    from app.db.user_oper import get_current_active_user_async

    app = FastAPI()
    app.include_router(subscribe_endpoint.router, prefix="/api/v1/subscribe")
    app.dependency_overrides[get_current_active_user_async] = lambda: user
    with TestClient(app) as client:
        resp = client.get("/api/v1/subscribe/shares")
    assert resp.status_code == 200
    assert [row["id"] for row in resp.json()] == [1, 4]


def test_movie_add_and_async_add_clear_tv_exclusive_fields(monkeypatch):
    """电影创建（同步与异步）强清 total_episode/start_episode/episode_group/best_version_full。"""
    captured_sync: dict = {}
    captured_async: dict = {}

    def _fake_add(mediainfo, season=None, username=None, **kwargs):
        captured_sync.update({"season": season, **kwargs})
        return 101, "成功"

    async def _fake_async_add(mediainfo, season=None, username=None, **kwargs):
        captured_async.update({"season": season, **kwargs})
        return 102, "成功"

    fake_oper = Mock()
    fake_oper.add.side_effect = _fake_add
    fake_oper.get.return_value = None
    fake_oper.async_add = AsyncMock(side_effect=_fake_async_add)
    fake_oper.async_get = AsyncMock(return_value=None)
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: fake_oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value={})))
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))
    monkeypatch.setattr(subscribe_module.eventmanager, "async_send_event", AsyncMock(return_value=None))
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_reg_async", Mock())
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "async_sub_reg", AsyncMock())

    movie_info = MediaInfo(title="电影测试", year="2026", type=MediaType.MOVIE, tmdb_id=7788)
    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=movie_info))
    monkeypatch.setattr(chain, "async_recognize_media", AsyncMock(return_value=movie_info))
    monkeypatch.setattr(chain, "obtain_images", Mock())
    monkeypatch.setattr(chain, "async_obtain_images", AsyncMock())
    monkeypatch.setattr(chain, "post_message", Mock())
    monkeypatch.setattr(chain, "async_post_message", AsyncMock())

    sid_sync, _ = chain.add(
        title="电影测试",
        year="2026",
        mtype=MediaType.MOVIE,
        tmdbid=7788,
        season=2,
        episode_group="dirty-group",
        total_episode=24,
        start_episode=3,
        best_version=1,
        best_version_full=1,
        message=False,
        _skip_subscribe_intercept=True,
    )
    sid_async, _ = asyncio.run(
        chain.async_add(
            title="电影测试",
            year="2026",
            mtype=MediaType.MOVIE,
            tmdbid=7788,
            season=2,
            episode_group="dirty-group",
            total_episode=24,
            start_episode=3,
            best_version=1,
            best_version_full=1,
            message=False,
            _skip_subscribe_intercept=True,
        )
    )
    assert sid_sync == 101
    assert sid_async == 102
    for captured in (captured_sync, captured_async):
        assert captured["season"] is None
        assert captured["total_episode"] is None
        assert captured["start_episode"] is None
        assert captured["episode_group"] is None
        assert captured["best_version_full"] == 0

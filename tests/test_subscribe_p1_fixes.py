"""Phase 2 订阅核心状态机、并发锁、多版本隔离与权限边界 P1/P2 回归测试。"""

import asyncio
import copy
from datetime import datetime, timedelta
import inspect
import threading
import time
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch

import pytest
from fastapi import FastAPI
from fastapi.testclient import TestClient

from app import schemas
from app.api.endpoints import subscribe as subscribe_endpoint
from app.chain import subscribe as subscribe_module
from app.chain.subscribe import (
    SubscribeChain,
    _recognition_candidates,
    build_subscribe_decision_summary,
)
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event
from app.core.metainfo import MetaInfo
from app.db.user_oper import get_current_admin_async, get_current_user_async
from app.schemas import MediaServerQueryError, TransferInfo
from app.schemas.subscribe import Subscribe as SubscribeSchema
from app.schemas.types import ChainEventType, EventType, MediaType


def _make_subscribe(**overrides) -> SimpleNamespace:
    """构造带完整默认字段的订阅测试替身。"""
    data = {
        "id": 101,
        "name": "测试剧集",
        "year": "2026",
        "type": MediaType.TV.value,
        "keyword": None,
        "tmdbid": 1001,
        "imdbid": "tt1001",
        "tvdbid": 2001,
        "doubanid": "35001",
        "bangumiid": 4001,
        "anilistid": 5001,
        "mediaid": "tmdb:1001",
        "media_source": "themoviedb",
        "media_id": "1001",
        "season": 1,
        "poster": None,
        "backdrop": None,
        "vote": 8.0,
        "description": "简介",
        "filter": None,
        "include": None,
        "exclude": None,
        "quality": None,
        "resolution": None,
        "effect": None,
        "total_episode": 12,
        "start_episode": 1,
        "lack_episode": 12,
        "note": [],
        "state": "R",
        "last_update": None,
        "date": (datetime.now() - timedelta(hours=1)).strftime("%Y-%m-%d %H:%M:%S"),
        "username": "admin",
        "sites": [],
        "downloader": None,
        "best_version": 0,
        "best_version_full": 0,
        "current_priority": None,
        "episode_priority": {},
        "version_rules": None,
        "version_progress": None,
        "decision_summary": None,
        "version_mode": "any",
        "save_path": None,
        "search_imdbid": 0,
        "skip_library_check": 0,
        "manual_total_episode": 0,
        "custom_words": None,
        "media_category": None,
        "filter_groups": [],
        "episode_group": None,
    }
    data.update(overrides)
    sub = SimpleNamespace(**data)
    sub.to_dict = lambda: {
        k: v for k, v in sub.__dict__.items() if k != "to_dict" and not k.startswith("_")
    }
    return sub


# ---------------------------------------------------------------------------
# 1. 状态机 N -> R 严谨化 + 细粒度写锁 + check() 保留次级 ID (P1-3, P1-10, P1-18)
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("skip_reason", ["recognize_none", "media_query_error", "tv_no_missing"])
def test_search_keeps_state_n_when_skipped_before_effective_check(monkeypatch, skip_reason):
    """识别失败、媒体库查库异常或 TV 缺集查询失败跳过时，不得把新建态 N 覆写为 R。"""
    sub = _make_subscribe(id=201, state="N")
    updates = []
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    oper.update.side_effect = lambda sid, payload: updates.append((sid, copy.deepcopy(payload)))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    if skip_reason == "recognize_none":
        monkeypatch.setattr(chain, "recognize_media", Mock(return_value=None))
    else:
        media = MediaInfo(title="测试剧集", year="2026", type=MediaType.TV, tmdb_id=1001)
        monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
        if skip_reason == "media_query_error":
            monkeypatch.setattr(
                chain,
                "check_and_handle_existing_media",
                Mock(side_effect=MediaServerQueryError("媒体库超时")),
            )
        else:
            monkeypatch.setattr(
                chain,
                "check_and_handle_existing_media",
                Mock(return_value=(False, {})),
            )

    chain.search(state="N", manual=False)

    assert not any(payload.get("state") == "R" for _, payload in updates)
    assert sub.state == "N"


@pytest.mark.parametrize("concurrent_state", ["S", "P", None])
def test_search_finally_reloads_db_and_never_overwrites_concurrent_state_change(
    monkeypatch, concurrent_state
):
    """搜索期间若用户将订阅改为 S/P 或删除归档，finally 锁内重查后绝不强覆写为 R。"""
    sub = _make_subscribe(id=202, type=MediaType.MOVIE.value, season=None, state="N")
    db_record = {"row": copy.copy(sub)}
    updates = []

    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.side_effect = lambda _sid: db_record["row"]
    oper.update.side_effect = lambda sid, payload: updates.append((sid, copy.deepcopy(payload)))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(
        subscribe_module,
        "SystemConfigOper",
        lambda: Mock(get=Mock(return_value=None)),
    )

    def _search_and_mutate(**_kwargs):
        if concurrent_state is None:
            db_record["row"] = None
        else:
            db_record["row"].state = concurrent_state
        return []

    monkeypatch.setattr(
        subscribe_module,
        "SearchChain",
        lambda: SimpleNamespace(process=_search_and_mutate),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    media = MediaInfo(title="测试电影", year="2026", type=MediaType.MOVIE, tmdb_id=1001)
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
    monkeypatch.setattr(chain, "check_and_handle_existing_media", Mock(return_value=(False, {})))
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())

    chain.search(state="N", manual=False)

    assert not any(payload.get("state") == "R" for _, payload in updates)


def test_check_preserves_secondary_ids_and_skips_paused_subscriptions(monkeypatch):
    """check() 识别返回空次级 ID 时不得清空既有绑定 ID，且不修改暂停态 S 订阅的进度。"""
    active_sub = _make_subscribe(
        id=301,
        state="R",
        tmdbid=1001,
        imdbid="tt1001",
        tvdbid=2001,
        doubanid="35001",
        bangumiid=4001,
        anilistid=5001,
        total_episode=12,
        lack_episode=6,
    )
    paused_sub = _make_subscribe(
        id=302,
        state="S",
        tmdbid=1002,
        total_episode=12,
        lack_episode=6,
    )
    paused_during_io = _make_subscribe(
        id=303,
        state="R",
        tmdbid=1003,
        total_episode=12,
        lack_episode=6,
    )
    db_rows = {
        301: copy.copy(active_sub),
        302: copy.copy(paused_sub),
        303: copy.copy(paused_during_io),
    }
    updates = {}

    oper = Mock()
    oper.list.return_value = [active_sub, paused_sub, paused_during_io]
    oper.get.side_effect = lambda sid: db_rows.get(sid)
    oper.update.side_effect = lambda sid, payload: updates.setdefault(sid, []).append(
        copy.deepcopy(payload)
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    def _recognize(**kwargs):
        if kwargs.get("tmdbid") == 1003:
            # 模拟外部识别 IO 期间用户将订阅暂停
            db_rows[303].state = "S"
        return MediaInfo(
            source="themoviedb",
            media_id=str(kwargs.get("tmdbid")),
            type=MediaType.TV,
            title="新标题",
            year="2026",
            tmdb_id=kwargs.get("tmdbid"),
            imdb_id="tt9999",
            tvdb_id=None,
            douban_id=None,
            bangumi_id=None,
            anilist_id=None,
            seasons={1: list(range(1, 13))},
        )

    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(chain, "recognize_media", _recognize)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))

    chain.check()

    assert 301 in updates
    written = updates[301][-1]
    assert written["tmdbid"] == 1001
    assert written["imdbid"] == "tt9999"
    for preserved_key in ("tvdbid", "doubanid", "bangumiid", "anilistid"):
        assert preserved_key not in written
    # 暂停态与识别期间变为暂停态的订阅均不得写回
    assert 302 not in updates
    assert 303 not in updates


def test_cache_calendar_skips_paused_subscriptions(monkeypatch):
    """cache_calendar() 应跳过暂停态 S 订阅，不对暂停订阅发起识别。"""
    active = _make_subscribe(id=311, state="R", tmdbid=111, type=MediaType.MOVIE.value, season=None)
    paused = _make_subscribe(id=312, state="S", tmdbid=222, type=MediaType.MOVIE.value, season=None)
    oper = Mock()
    oper.async_list = AsyncMock(return_value=[active, paused])
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    chain = object.__new__(SubscribeChain)
    recognized_ids = []

    async def _async_recognize(**kwargs):
        recognized_ids.append(kwargs.get("tmdbid"))
        return MediaInfo(source="themoviedb", media_id="111", type=MediaType.MOVIE, title="A", tmdb_id=111)

    monkeypatch.setattr(chain, "async_recognize_media", _async_recognize)

    asyncio.run(chain.cache_calendar())

    assert recognized_ids == [111]


def test_fine_grained_sync_and_async_subscribe_lock_coordinates_without_deadlock():
    """同订阅 ID 的同步与异步细粒度写锁应严格互斥，不同订阅 ID 互不阻塞。"""
    timeline = []
    sync_holding = threading.Event()

    def _sync_worker():
        with SubscribeChain.subscribe_lock(9903, timeout=3) as locked:
            assert locked is True
            timeline.append("sync_enter")
            sync_holding.set()
            time.sleep(0.08)
            timeline.append("sync_exit")

    worker = threading.Thread(target=_sync_worker)
    worker.start()
    assert sync_holding.wait(2)

    async def _async_worker():
        other_ok = False
        async with SubscribeChain.async_subscribe_lock(9904, timeout=1) as locked_other:
            other_ok = locked_other
        async with SubscribeChain.async_subscribe_lock(9903, timeout=3) as locked_same:
            assert locked_same is True
            timeline.append("async_enter")
            await asyncio.sleep(0.01)
            timeline.append("async_exit")
        return other_ok

    assert asyncio.run(_async_worker()) is True
    worker.join(timeout=3)
    assert timeline == ["sync_enter", "sync_exit", "async_enter", "async_exit"]


def test_update_subscribe_and_status_hold_fine_grained_lock_until_commit(monkeypatch):
    """update_subscribe 与 update_subscribe_status 写库期间持有细粒度锁，发事件前已释放。"""
    sub = _make_subscribe(id=9910, name="锁测试剧", state="R")
    lock_states = []

    async def _fake_update(_db, payload):
        # 在另一线程探测同订阅写锁，确认写库期间确实被持有
        probe = []

        def _check():
            rlock = SubscribeChain.get_subscribe_lock(9910)
            got = rlock.acquire(blocking=False)
            probe.append(got)
            if got:
                rlock.release()

        t = threading.Thread(target=_check)
        t.start()
        t.join(timeout=2)
        lock_states.append(("during_update", probe[0]))
        sub.__dict__.update(payload)

    async def _fake_send_event(_etype, _payload):
        probe = []

        def _check():
            rlock = SubscribeChain.get_subscribe_lock(9910)
            got = rlock.acquire(blocking=False)
            probe.append(got)
            if got:
                rlock.release()

        t = threading.Thread(target=_check)
        t.start()
        t.join(timeout=2)
        lock_states.append(("during_event", probe[0]))

    sub.async_update = _fake_update
    admin = SimpleNamespace(name="admin", is_superuser=True)
    monkeypatch.setattr(subscribe_endpoint.Subscribe, "async_get", AsyncMock(return_value=sub))
    monkeypatch.setattr(subscribe_endpoint.eventmanager, "async_send_event", _fake_send_event)

    resp_upd = asyncio.run(
        subscribe_endpoint.update_subscribe(
            subscribe_in=SubscribeSchema(id=9910, name="新名称"),
            db=object(),
            current_user=admin,
        )
    )
    resp_status = asyncio.run(
        subscribe_endpoint.update_subscribe_status(
            subid=9910,
            state="S",
            db=object(),
            current_user=admin,
        )
    )

    assert resp_upd.success is True
    assert resp_status.success is True
    assert lock_states == [
        ("during_update", False),
        ("during_event", True),
        ("during_update", False),
        ("during_event", True),
    ]


def test_match_runs_pre_recognition_outside_global_lock_and_persists_fail_count(monkeypatch):
    """match() 预识别 IO 应在释放全局 _rlock 后执行，并将失败计数通过 update_cache_contexts 写回缓存。"""
    sub = _make_subscribe(id=401, state="R", tmdbid=4010, season=1)
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[])))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=[])))

    lock_free_during_recognize = []
    cache_updates = []

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()

    def _fake_recognize_by_meta(_meta, **_kwargs):
        # 在另一线程检测全局 _rlock 是否已释放
        result = []

        def _probe():
            got = chain._rlock.acquire(blocking=False)
            result.append(got)
            if got:
                chain._rlock.release()

        probe = threading.Thread(target=_probe)
        probe.start()
        probe.join(timeout=2)
        lock_free_during_recognize.append(result[0])
        return None

    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=_fake_recognize_by_meta),
    )
    monkeypatch.setattr(
        subscribe_module,
        "TorrentsChain",
        lambda: SimpleNamespace(
            update_cache_contexts=lambda **kwargs: cache_updates.append(kwargs)
        ),
    )
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=None))

    ctx = Context(
        meta_info=MetaInfo("Unknown.Show.S01E01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Unknown.Show.S01E01.1080p", site=1, site_name="site1"),
    )
    ctx.media_recognize_fail_count = 0
    torrents = {"a.example": [ctx]}

    chain.match(torrents)

    assert lock_free_during_recognize == [True]
    assert ctx.media_recognize_fail_count == 1
    assert len(cache_updates) == 1
    assert cache_updates[0]["torrents"] == {"a.example": [ctx]}


def test_match_pre_recognition_slims_copy_without_mutating_shared_mediainfo(monkeypatch):
    """match() 预识别与自定义词重识别必须使用轻量副本，严禁原地 clear() 破坏共享缓存或 TMDB 过滤字段。"""
    sub = _make_subscribe(
        id=402,
        name="跨链保护剧",
        state="R",
        tmdbid=4020,
        season=1,
        sites=[1],
        custom_words="别名词 => 正名词",
    )
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[1])))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=["a.example"])))
    monkeypatch.setattr(subscribe_module, "TorrentHelper", lambda: SimpleNamespace(filter_torrent=lambda **_kw: True))

    shared_re_media = MediaInfo(
        source="themoviedb",
        media_id="4020",
        type=MediaType.TV,
        title="跨链保护剧",
        tmdb_id=4020,
        seasons={1: [1, 2, 3]},
        production_countries=[{"iso_3166_1": "JP", "name": "Japan"}],
        genres=[{"id": 16, "name": "动画"}],
        spoken_languages=[{"iso_639_1": "ja", "name": "日本語"}],
        original_language="ja",
    )
    shared_re_media.tmdb_info = {"id": 4020, "overview": "heavy"}
    shared_custom_media = copy.deepcopy(shared_re_media)
    recognize_seq = [shared_re_media, shared_custom_media]

    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=lambda *_a, **_kw: recognize_seq.pop(0)),
    )
    monkeypatch.setattr(
        subscribe_module,
        "TorrentsChain",
        subscribe_module.TorrentsChain,
    )
    monkeypatch.setattr(
        subscribe_module.TorrentsChain,
        "update_cache_contexts",
        Mock(),
    )

    seen_filter_media = []
    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=copy.deepcopy(shared_re_media)))
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        Mock(return_value=(False, {"tmdb:4020": {1: schemas.NotExistMediaInfo(season=1, episodes=[1], total_episode=12)}})),
    )
    monkeypatch.setattr(chain, "get_params", Mock(return_value={}))
    monkeypatch.setattr(
        chain,
        "filter_torrents",
        lambda **kw: (seen_filter_media.append(kw["mediainfo"]) or kw["torrent_list"]),
    )
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())
    monkeypatch.setattr(
        SubscribeChain,
        "_SubscribeChain__download_best_version_with_full_pack_first",
        lambda _self, **kw: ([], {}),
    )

    ctx = Context(
        meta_info=MetaInfo("Unknown.别名词.S01E01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Unknown.别名词.S01E01.1080p", site=1, site_name="site1"),
    )
    ctx.media_recognize_fail_count = 0

    chain.match({"a.example": [ctx]})

    # 1. 共享 MediaInfo 均未被原地 clear()
    assert shared_re_media.seasons == {1: [1, 2, 3]}
    assert shared_re_media.tmdb_info == {"id": 4020, "overview": "heavy"}
    assert shared_custom_media.seasons == {1: [1, 2, 3]}
    assert shared_custom_media.tmdb_info == {"id": 4020, "overview": "heavy"}
    # 2. 缓存上下文挂载的是轻量副本且保留 FilterModule.__match_tmdb 依赖字段
    assert ctx.media_info is not shared_re_media
    assert ctx.media_info.seasons == {}
    assert ctx.media_info.production_countries == [{"iso_3166_1": "JP", "name": "Japan"}]
    assert ctx.media_info.genres == [{"id": 16, "name": "动画"}]
    assert ctx.media_info.spoken_languages == [{"iso_639_1": "ja", "name": "日本語"}]
    assert ctx.media_info.original_language == "ja"
    # 3. 传给 filter_torrents 的媒体对象同样完整保留 TMDB 过滤字段
    assert len(seen_filter_media) == 1
    assert seen_filter_media[0].production_countries == [{"iso_3166_1": "JP", "name": "Japan"}]
    assert seen_filter_media[0].genres == [{"id": 16, "name": "动画"}]
    assert seen_filter_media[0].spoken_languages == [{"iso_639_1": "ja", "name": "日本語"}]


def test_match_routes_cache_writeback_by_context_resource_source(monkeypatch):
    """match() 必须按上下文 resource_source（rss/spider，其余回退 SUBSCRIBE_MODE）分组回写，杜绝跨模式串写。"""
    sub = _make_subscribe(id=403, state="R", tmdbid=4030, season=1)
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[])))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=[])))
    monkeypatch.setattr(subscribe_module.settings, "SUBSCRIBE_MODE", "spider")
    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=lambda *_a, **_kw: None),
    )

    writebacks = {}

    def _capture_update(stype=None, torrents=None):
        writebacks[stype] = torrents

    monkeypatch.setattr(
        subscribe_module,
        "TorrentsChain",
        lambda: SimpleNamespace(update_cache_contexts=_capture_update),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=None))

    ctx_rss = Context(
        meta_info=MetaInfo("Unknown.Rss.S01E01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Unknown.Rss.S01E01.1080p", site=1, site_name="s1"),
        resource_source="rss",
    )
    ctx_spider = Context(
        meta_info=MetaInfo("Unknown.Spider.S01E01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Unknown.Spider.S01E01.1080p", site=1, site_name="s1"),
        resource_source="spider",
    )
    ctx_unknown = Context(
        meta_info=MetaInfo("Unknown.Fallback.S01E01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Unknown.Fallback.S01E01.1080p", site=1, site_name="s1"),
        resource_source="unknown",
    )

    chain.match({"a.example": [ctx_rss, ctx_spider, ctx_unknown]})

    assert set(writebacks.keys()) == {"rss", "spider"}
    assert writebacks["rss"] == {"a.example": [ctx_rss]}
    assert writebacks["spider"] == {"a.example": [ctx_spider, ctx_unknown]}
    assert ctx_rss.media_recognize_fail_count == 1
    assert ctx_spider.media_recognize_fail_count == 1
    assert ctx_unknown.media_recognize_fail_count == 1


# ---------------------------------------------------------------------------
# 2. 60s 冷静期与手动搜索语义修正 (P1-9)
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("kwargs", [{"manual": True}, {"force_search": True}])
def test_search_manual_or_force_bypasses_60s_cooldown_and_no_sleep_on_manual(monkeypatch, kwargs):
    """manual=True 或 force_search=True 绕过 60 秒冷静期，且 manual=True 全量搜索不执行随机休眠。"""
    just_created = _make_subscribe(
        id=501,
        state="R",
        date=datetime.now().strftime("%Y-%m-%d %H:%M:%S"),
    )
    oper = Mock()
    oper.list.return_value = [just_created]
    oper.get.return_value = just_created
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    sleep_called = []
    monkeypatch.setattr(subscribe_module.time, "sleep", lambda sec: sleep_called.append(sec))

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    chain.messagehelper = Mock()
    recognize = Mock(return_value=None)
    monkeypatch.setattr(chain, "recognize_media", recognize)

    if kwargs.get("manual"):
        chain.search(sid=None, state="R", manual=True)
        assert sleep_called == []
    else:
        chain.search(sid=501, state=None, force_search=True)

    recognize.assert_called_once()


def test_search_bad_date_does_not_abort_batch(monkeypatch):
    """单条订阅存在非法 date 格式时仅忽略冷静期继续处理，不中断整批循环。"""
    sub_bad = _make_subscribe(id=502, name="脏日期剧", state="N", date="not-a-valid-date")
    sub_ok = _make_subscribe(
        id=503,
        name="正常剧",
        state="N",
        date=(datetime.now() - timedelta(minutes=5)).strftime("%Y-%m-%d %H:%M:%S"),
    )
    oper = Mock()
    oper.list.return_value = [sub_bad, sub_ok]
    oper.get.side_effect = lambda sid: sub_bad if sid == 502 else sub_ok
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    seen_names = []
    monkeypatch.setattr(
        chain,
        "recognize_media",
        lambda **kwargs: seen_names.append(kwargs["meta"].org_string) and None,
    )

    chain.search(state="N", manual=False)

    assert seen_names == ["脏日期剧", "正常剧"]


# ---------------------------------------------------------------------------
# 3. 多版本站点、隔离、预识别候选、多版本进度与入库归档 (P1-5, P1-8, P1-11, P1-12)
# ---------------------------------------------------------------------------


def test_get_subscribed_sites_and_remove_site_cover_version_rules(monkeypatch):
    """get_subscribed_sites 与 remove_site 均须完整覆盖 version_rules[*].settings.sites。"""
    sub = _make_subscribe(
        id=601,
        state="R",
        sites=[1],
        version_rules=[
            {"id": "v1", "name": "版本1", "enabled": True, "settings": {"sites": [2, 3]}},
            {"id": "v2", "name": "停用版本", "enabled": False, "settings": {"sites": [4]}},
        ],
    )
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    updates = []
    oper.update.side_effect = lambda sid, payload: updates.append((sid, copy.deepcopy(payload)))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    cfg_store = {"rss": [1, 2, 3, 4]}
    cfg = Mock()
    cfg.get.side_effect = lambda _key: list(cfg_store["rss"])
    cfg.set.side_effect = lambda _key, val: cfg_store.__setitem__("rss", list(val))
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: cfg)

    chain = object.__new__(SubscribeChain)
    sites = chain.get_subscribed_sites()
    assert sorted(sites) == [2, 3]

    # 删除站点 2：同步从 version_rules 中移除
    chain.remove_site(Event(EventType.SiteDeleted, {"site_id": 2}))
    assert updates[-1][0] == 601
    assert updates[-1][1]["version_rules"][0]["settings"]["sites"] == [3]

    # 通配重置 "*"：同步清空顶层与多版本站点
    sub.version_rules = updates[-1][1]["version_rules"]
    chain.remove_site(Event(EventType.SiteDeleted, {"site_id": "*"}))
    assert updates[-1][1]["sites"] == []
    assert updates[-1][1]["version_rules"][0]["settings"]["sites"] == []


def test_match_shallow_copies_torrent_and_meta_to_prevent_cross_subscribe_pollution(monkeypatch):
    """match() 须浅拷贝 torrent_info 与 meta_info，杜绝 pri_order 跨订阅污染与 meta 原地改写。"""
    sub_a = _make_subscribe(id=611, name="剧A", state="R", tmdbid=6100, season=1, sites=[1])
    sub_b = _make_subscribe(id=612, name="剧B", state="R", tmdbid=6100, season=1, sites=[1])

    cached_meta = MetaInfo("Shared.Show.S01E01.1080p")
    cached_torrent = TorrentInfo(
        title="Shared.Show.S01E01.1080p",
        site=1,
        site_name="site1",
        pri_order=0,
    )
    cached_media = MediaInfo(source="themoviedb", media_id="6100", type=MediaType.TV, title="剧", tmdb_id=6100)
    cached_ctx = Context(meta_info=cached_meta, media_info=cached_media, torrent_info=cached_torrent)

    oper = Mock()
    oper.list.return_value = [sub_a, sub_b]
    oper.get.side_effect = lambda sid: sub_a if sid == 611 else sub_b
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[1])))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=["a.example"])))
    monkeypatch.setattr(subscribe_module, "TorrentHelper", lambda: SimpleNamespace(filter_torrent=lambda **_kw: True))

    seen_pri_before_filter = []

    def _filter_torrents(**kwargs):
        t = kwargs["torrent_list"][0]
        seen_pri_before_filter.append(t.pri_order)
        t.pri_order = 88
        return [t]

    def _download(self, **kwargs):
        ctx = kwargs["contexts"][0]
        ctx.meta_info.set_episode_list([99])
        return [], {}

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=copy.copy(cached_media)))
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        Mock(return_value=(False, {"tmdb:6100": {1: schemas.NotExistMediaInfo(season=1, episodes=[1], total_episode=12)}})),
    )
    monkeypatch.setattr(chain, "get_params", Mock(return_value={}))
    monkeypatch.setattr(chain, "filter_torrents", _filter_torrents)
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())
    monkeypatch.setattr(SubscribeChain, "_SubscribeChain__download_best_version_with_full_pack_first", _download)

    chain.match({"a.example": [cached_ctx]})

    # 两次匹配看到的初始 pri_order 均为 0，原始缓存 torrent_info 和 meta_info 零污染
    assert seen_pri_before_filter == [0, 0]
    assert cached_torrent.pri_order == 0
    assert cached_meta.episode_list == [1]


def test_recognition_candidates_preserves_episode_group_and_theatrical_candidates():
    """_recognition_candidates 不得误杀剧集组跨季候选或电影/剧场版的无季号、S00 候选。"""
    tv_s2 = Context(
        meta_info=MetaInfo("Anime.S02E01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Anime.S02E01.1080p"),
    )
    seasonless_ep = Context(
        meta_info=MetaInfo("Anime.Movie.01.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Anime.Movie.01.1080p"),
    )
    s00_theatrical = Context(
        meta_info=MetaInfo("Anime.S00E01.剧场版.1080p"),
        media_info=None,
        torrent_info=TorrentInfo(title="Anime.S00E01.剧场版.1080p"),
    )
    torrents = {"site.example": [tv_s2, seasonless_ep, s00_theatrical]}

    # 带 episode_group 的 TV 订阅应保留全部候选（含 S02）
    sub_eg = _make_subscribe(type=MediaType.TV.value, season=1, episode_group="eg-abs", custom_words=None)
    assert _recognition_candidates(torrents, [sub_eg]) == torrents

    # 电影/剧场版订阅应保留无季号初判 TV 与 S00 剧场版候选，裁剪明确常规 S02 正片
    sub_movie = _make_subscribe(type=MediaType.MOVIE.value, season=None, episode_group=None, custom_words=None)
    kept = _recognition_candidates(torrents, [sub_movie])["site.example"]
    assert seasonless_ep in kept
    assert s00_theatrical in kept
    assert tv_s2 not in kept


def test_completed_episode_and_decision_summary_derivation_for_multi_version():
    """多版本进度按各启用版本真实推进最小值折算，且顶层 decision_summary 为空时从启用版本最新摘要派生。"""
    sub = SubscribeSchema(
        name="双版本番剧",
        type=MediaType.TV.value,
        total_episode=12,
        start_episode=1,
        version_rules=[
            {"id": "v1", "name": "版本A", "enabled": True, "settings": {"best_version": 0}},
            {"id": "v2", "name": "版本B", "enabled": True, "settings": {"best_version": 0}},
            {"id": "v3", "name": "停用版", "enabled": False, "settings": {"best_version": 0}},
        ],
        version_progress={
            "v1": {
                "note": [1, 2, 3, 4, 5, 6],
                "decision_summary": {
                    "target": "S01E01-E12",
                    "result": "no_results",
                    "updated_at": "2026-12-01 10:00:00",
                },
            },
            "v2": {
                "note": [7, 8, 9, 10, 11, 12],
                "decision_summary": {
                    "target": "S01E01-E12",
                    "result": "downloaded",
                    "downloaded": 6,
                    "updated_at": "2026-12-01 12:00:00",
                },
            },
            "v3": {
                "note": list(range(1, 13)),
                "decision_summary": {
                    "target": "S01E01-E12",
                    "result": "satisfied",
                    "updated_at": "2026-12-01 15:00:00",
                },
            },
        },
    )
    # 两个启用版本各完成 6/12，不得取并集伪造成 12/12
    assert sub.completed_episode == 6
    # 顶层 decision_summary 从启用版本中取最新（忽略更晚的停用版本 v3）
    assert sub.decision_summary is not None
    assert sub.decision_summary.result == "downloaded"
    assert sub.decision_summary.updated_at == "2026-12-01 12:00:00"

    # 其中一版全下完、另一版 0/12 时，整体完成集应为 0
    sub_skew = SubscribeSchema(
        name="不均衡双版本",
        type=MediaType.TV.value,
        total_episode=12,
        start_episode=1,
        version_rules=[
            {"id": "v1", "name": "版本A", "enabled": True, "settings": {}},
            {"id": "v2", "name": "版本B", "enabled": True, "settings": {}},
        ],
        version_progress={
            "v1": {"note": list(range(1, 13))},
            "v2": {"note": []},
        },
    )
    assert sub_skew.completed_episode == 0


def test_check_transfer_complete_archives_ordinary_subscription_when_total_confirmed(monkeypatch):
    """普通非洗版非 P 态单订阅入库完最后一集且总集数权威确认时，应触发完成守卫并原子归档。"""
    sub_r = _make_subscribe(
        id=651, state="R", tmdbid=6510, season=1, total_episode=3, lack_episode=1, note=[1, 2]
    )
    sub_p = _make_subscribe(
        id=652, state="P", tmdbid=6510, season=1, total_episode=3, lack_episode=1, note=[1, 2]
    )
    oper = Mock()
    oper.list.return_value = [sub_r, sub_p]
    oper.get.side_effect = lambda sid: sub_r if sid == 651 else sub_p
    oper.complete.return_value = True
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    events = []
    monkeypatch.setattr(
        subscribe_module.eventmanager,
        "send_event",
        lambda etype, data: events.append((etype, data)) and None,
    )
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_done_async", Mock())

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    monkeypatch.setattr(chain, "post_message", Mock())

    meta = MetaInfo("Final.Show.S01E03.1080p")
    meta.begin_season = 1
    meta.set_episode_list([3])
    media = MediaInfo(
        title="完结剧",
        year="2026",
        type=MediaType.TV,
        tmdb_id=6510,
        seasons={1: [1, 2, 3]},
    )
    event = Event(
        EventType.TransferComplete,
        {"mediainfo": media, "meta": meta, "transferinfo": TransferInfo(success=True)},
    )

    chain.check_transfer_complete(event)

    # R 态触发了完结守卫与原子归档，P 态不归档
    oper.complete.assert_called_once()
    assert oper.complete.call_args.args[0] == 651
    assert any(et == ChainEventType.SubscribeCompletionCheck for et, _ in events)
    assert any(et == EventType.SubscribeComplete for et, _ in events)


# ---------------------------------------------------------------------------
# 4. 默认值、电影洗版、分享、权限边界与 P2 边界 (P1-6, P1-13~17, P2-1, P2-2)
# ---------------------------------------------------------------------------


def test_create_subscribe_exclude_unset_inherits_skip_library_and_allows_zero_imdbid(monkeypatch):
    """create_subscribe 用 exclude_unset：未传继承全局 skip_library_check=1，显式传 search_imdbid=0 保留 0。"""
    admin = SimpleNamespace(name="admin", is_superuser=True)
    captured = {}

    async def _fake_async_add(self, **kwargs):
        captured.update(kwargs)
        return 1, "新增订阅成功"

    monkeypatch.setattr(SubscribeChain, "async_add", _fake_async_add)

    # 未传 skip_library_check、显式传 search_imdbid=0、未传 year
    resp = asyncio.run(
        subscribe_endpoint.create_subscribe(
            subscribe_in=SubscribeSchema(
                name="测试新剧",
                type=MediaType.TV.value,
                season=1,
                search_imdbid=0,
            ),
            current_user=admin,
        )
    )
    assert resp.success is True
    assert "skip_library_check" not in captured
    assert captured["search_imdbid"] == 0
    assert captured["year"] is None

    # 验证 __get_default_kwargs 真正继承 skip_library_check=1 且尊重显式 search_imdbid=0
    chain = object.__new__(SubscribeChain)
    with patch.object(
        SubscribeChain,
        "_SubscribeChain__get_default_subscribe_config",
        side_effect=lambda _mtype, key: 1 if key in ("skip_library_check", "search_imdbid") else None,
    ):
        defaults = chain._SubscribeChain__get_default_kwargs(
            MediaType.TV,
            search_imdbid=0,
        )
    assert defaults["skip_library_check"] == 1
    assert defaults["search_imdbid"] == 0


def test_movie_best_version_priority_zero_and_query_failure_protection(monkeypatch):
    """电影洗版 current_priority==0 禁止同级重复下载；电影媒体库检测开启 raise_on_query_failure=True。"""
    movie_sub = _make_subscribe(
        id=701,
        name="洗版电影",
        type=MediaType.MOVIE.value,
        season=None,
        tmdbid=7010,
        best_version=1,
        current_priority=0,
    )
    media = MediaInfo(source="themoviedb", media_id="7010", type=MediaType.MOVIE, title="洗版电影", tmdb_id=7010)
    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    chain.messagehelper = Mock()

    # 1. 电影普通订阅查媒体库时必须传 raise_on_query_failure=True
    normal_movie = _make_subscribe(
        id=702, name="普通电影", type=MediaType.MOVIE.value, season=None, tmdbid=7010, best_version=0
    )
    dl = Mock()
    dl.get_no_exists_info.side_effect = MediaServerQueryError("电影媒体库瞬断")
    monkeypatch.setattr(subscribe_module, "DownloadChain", lambda: dl)
    with pytest.raises(MediaServerQueryError):
        chain.resolve_subscribe_missing(
            subscribe=normal_movie,
            meta=MetaInfo("普通电影"),
            mediainfo=media,
            mediakey="tmdb:7010",
        )
    assert dl.get_no_exists_info.call_args.kwargs["raise_on_query_failure"] is True

    # 2. 电影洗版 current_priority==0：pri_order==0 被拒，pri_order==50 放行
    oper = Mock()
    oper.get.return_value = movie_sub
    oper.list.return_value = [movie_sub]
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[])))
    ctx_pri0 = Context(
        meta_info=MetaInfo("洗版电影 2026"),
        media_info=copy.copy(media),
        torrent_info=TorrentInfo(title="Movie.P0", pri_order=0),
    )
    ctx_pri50 = Context(
        meta_info=MetaInfo("洗版电影 2026"),
        media_info=copy.copy(media),
        torrent_info=TorrentInfo(title="Movie.P50", pri_order=50),
    )
    monkeypatch.setattr(
        subscribe_module,
        "SearchChain",
        lambda: SimpleNamespace(process=lambda **_kw: [ctx_pri0, ctx_pri50]),
    )
    downloaded_titles = []
    monkeypatch.setattr(
        SubscribeChain,
        "_SubscribeChain__download_best_version_with_full_pack_first",
        lambda _self, **kw: (
            downloaded_titles.extend(c.torrent_info.title for c in kw["contexts"]) or [],
            {},
        ),
    )
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
    monkeypatch.setattr(chain, "check_and_handle_existing_media", Mock(return_value=(False, {})))
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())

    chain.search(sid=701, manual=True)
    assert downloaded_titles == ["Movie.P50"]


def test_follow_forwards_all_filter_fields_and_isolates_single_item_error(monkeypatch):
    """follow() 补齐传递过滤与集数字段，单条脏数据异常不中断后续有效分享处理。"""
    shares = [
        {"share_uid": "u1", "name": "坏数据", "type": "非法类型"},
        {
            "share_uid": "u1",
            "name": "好剧集",
            "year": "2026",
            "type": MediaType.TV.value,
            "tmdbid": 8080,
            "season": 1,
            "keyword": "GoodShow",
            "include": "简日",
            "exclude": "720p",
            "quality": "BluRay",
            "resolution": "1080p",
            "effect": "DV",
            "total_episode": 24,
        },
    ]
    oper = Mock()
    oper.exists.return_value = False
    oper.exist_history.return_value = False
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=["u1"])))
    monkeypatch.setattr(
        subscribe_module.MoviePilotServerHelper,
        "get_subscribe_shares",
        staticmethod(lambda: shares),
    )
    added = []
    monkeypatch.setattr(SubscribeChain, "add", lambda _self, **kw: (added.append(kw) or 1, "ok"))

    SubscribeChain.follow()

    assert len(added) == 1
    assert added[0]["keyword"] == "GoodShow"
    assert added[0]["include"] == "简日"
    assert added[0]["exclude"] == "720p"
    assert added[0]["quality"] == "BluRay"
    assert added[0]["resolution"] == "1080p"
    assert added[0]["effect"] == "DV"
    assert added[0]["total_episode"] == 24


def test_authorization_boundaries_follow_privileged_fields_and_chat_delete_event(monkeypatch):
    """验证 follow 管理员鉴权、非超管敏感写字段裁剪及聊天删除补发 SubscribeDeleted 事件。"""
    # 1. POST/DELETE /follow 绑定 get_current_admin_async
    assert (
        inspect.signature(subscribe_endpoint.follow_subscriber).parameters["_"].default.dependency
        is get_current_admin_async
    )
    assert (
        inspect.signature(subscribe_endpoint.unfollow_subscriber).parameters["_"].default.dependency
        is get_current_admin_async
    )

    app = FastAPI()
    app.include_router(subscribe_endpoint.router, prefix="/api/v1/subscribe")
    normal_user = SimpleNamespace(name="member", is_active=True, is_superuser=False)
    app.dependency_overrides[get_current_user_async] = lambda: normal_user
    with TestClient(app) as client:
        assert client.post("/api/v1/subscribe/follow?share_uid=u1").status_code == 403
        assert client.delete("/api/v1/subscribe/follow?share_uid=u1").status_code == 403

    # 2. 非超管 create_subscribe 剥离 5 个新增特权字段
    captured = {}

    async def _fake_async_add(self, **kwargs):
        captured.update(kwargs)
        return 1, "ok"

    monkeypatch.setattr(SubscribeChain, "async_add", _fake_async_add)
    asyncio.run(
        subscribe_endpoint.create_subscribe(
            subscribe_in=SubscribeSchema(
                name="普通用户剧",
                type=MediaType.TV.value,
                season=1,
                best_version=1,
                best_version_full=1,
                search_imdbid=1,
                episode_group="eg-hack",
                keyword="secret-kw",
            ),
            current_user=normal_user,
        )
    )
    for field in ("best_version", "best_version_full", "search_imdbid", "episode_group", "keyword"):
        assert field not in captured

    # 3. 聊天 _delete_subscribes 与 remote_delete 均补发 EventType.SubscribeDeleted（需合法绑定的管理员/归属用户）
    sub = _make_subscribe(id=888, name="待删剧")
    oper = Mock()
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_done_async", Mock())
    bot_user_oper = Mock()
    bot_user_oper.get_name.return_value = "admin"
    bot_user_oper.get_by_name.return_value = SimpleNamespace(
        name="admin", is_superuser=True, is_active=True, settings={"telegram_userid": "u1"}
    )
    bot_user_oper.list.return_value = [bot_user_oper.get_by_name.return_value]
    monkeypatch.setattr(subscribe_module._subscribe_interaction, "UserOper", lambda: bot_user_oper)
    sent = []
    monkeypatch.setattr(
        subscribe_module.eventmanager,
        "send_event",
        lambda etype, payload: sent.append((etype, payload)),
    )

    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(chain, "remote_list", Mock())
    monkeypatch.setattr(chain, "post_message", Mock())
    ok, _msg = chain._delete_subscribes("888")
    assert ok is True
    chain.remote_delete("888", channel=subscribe_module.MessageChannel.Telegram, userid="u1")

    deleted_events = [payload for etype, payload in sent if etype == EventType.SubscribeDeleted]
    assert len(deleted_events) == 2
    assert all(ev["subscribe_id"] == 888 and ev["subscribe_info"]["name"] == "待删剧" for ev in deleted_events)


def test_media_get_and_delete_support_three_state_episode_group(monkeypatch):
    """GET/DELETE /media/{mediaid} 支持三态 episode_group：None 不限、'' 仅默认组、'<id>' 仅指定组。"""
    sub_default = _make_subscribe(id=901, name="主季", tmdbid=9000, season=1, episode_group=None)
    sub_group = _make_subscribe(id=902, name="分组季", tmdbid=9000, season=1, episode_group="eg-1")
    admin = SimpleNamespace(name="admin", is_superuser=True)

    monkeypatch.setattr(
        subscribe_endpoint.Subscribe,
        "async_list_by_media_identity",
        AsyncMock(return_value=[sub_default, sub_group]),
    )
    monkeypatch.setattr(
        subscribe_endpoint.Subscribe,
        "async_get_by_tmdbid",
        AsyncMock(return_value=[sub_default, sub_group]),
    )

    # GET: 指定 episode_group="eg-1" 精准命中 sub_group
    res_group = asyncio.run(
        subscribe_endpoint.subscribe_mediaid(
            mediaid="tmdb:9000", season=1, type="电视剧", episode_group="eg-1",
            db=object(), current_user=admin,
        )
    )
    assert res_group.id == 902

    # GET: 指定 episode_group="" 精准命中默认剧集组 sub_default
    res_default = asyncio.run(
        subscribe_endpoint.subscribe_mediaid(
            mediaid="tmdb:9000", season=1, type="电视剧", episode_group="",
            db=object(), current_user=admin,
        )
    )
    assert res_default.id == 901

    # DELETE: 仅删 episode_group="" 时不误删 eg-1
    deleted_rows = []
    db = SimpleNamespace(
        delete=AsyncMock(side_effect=lambda obj: deleted_rows.append(obj)),
        commit=AsyncMock(),
        rollback=AsyncMock(),
    )
    monkeypatch.setattr(
        subscribe_endpoint,
        "build_subscribe_event_payload",
        lambda sub: {"id": sub.id, "episode_group": sub.episode_group},
    )
    monkeypatch.setattr(subscribe_endpoint.eventmanager, "async_send_event", AsyncMock())

    asyncio.run(
        subscribe_endpoint.delete_subscribe_by_mediaid(
            mediaid="tmdb:9000", season=1, type="电视剧", episode_group="",
            db=db, current_user=admin,
        )
    )
    assert [row.id for row in deleted_rows] == [901]


def test_seerr_seasons_clear_progress_state_and_search_version_rule_short_circuit(monkeypatch):
    """验证 seerr 季号解析、_clear_subscribe_progress 保留 S/P、以及 search() 提前过滤版本规则。"""
    # 1. seerr_subscribe 兼容 "1,2" 和 " 1, 2 "
    monkeypatch.setattr(subscribe_endpoint.settings, "API_TOKEN", "secret-token")
    for raw_seasons in ("1,2", " 1, 2 "):
        bg = SimpleNamespace(tasks=[])
        bg.add_task = lambda fn, **kw: bg.tasks.append(kw)
        req = SimpleNamespace(
            json=AsyncMock(
                return_value={
                    "notification_type": "MEDIA_APPROVED",
                    "subject": "测试剧",
                    "media": {"media_type": "tv", "tmdbId": 555},
                    "extra": [{"name": "Requested Seasons", "value": raw_seasons}],
                }
            )
        )
        resp = asyncio.run(
            subscribe_endpoint.seerr_subscribe(
                request=req, background_tasks=bg, authorization="secret-token"
            )
        )
        assert resp.success is True
        assert [task["season"] for task in bg.tasks] == [1, 2]

    # 2. _clear_subscribe_progress 保留 S/P，N 转 R
    monkeypatch.setattr(subscribe_endpoint.eventmanager, "async_send_event", AsyncMock())
    for initial, expected in (("S", "S"), ("P", "P"), ("N", "R")):
        sub = _make_subscribe(id=911, state=initial, total_episode=10, lack_episode=2, note=[1, 2])
        sub.async_update = AsyncMock(side_effect=lambda _db, payload, s=sub: s.__dict__.update(payload))
        monkeypatch.setattr(subscribe_endpoint.Subscribe, "async_get", AsyncMock(return_value=sub))
        resp = asyncio.run(subscribe_endpoint._clear_subscribe_progress(911, db=object()))
        assert resp.success is True
        assert sub.state == expected

    # 3. search() 多版本 match_version_rule 过滤为空时不空跑 batch_download([])
    sub = _make_subscribe(
        id=921,
        state="R",
        tmdbid=9210,
        version_rules=[
            {"id": "v1", "name": "指定组", "enabled": True, "release_group": "ExactGroup", "settings": {}}
        ],
        version_progress={},
    )
    oper = Mock()
    oper.get.return_value = sub
    oper.list.return_value = [sub]
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[])))
    media = MediaInfo(source="themoviedb", media_id="9210", type=MediaType.TV, title="剧", tmdb_id=9210)
    wrong_group_ctx = Context(
        meta_info=MetaInfo("Show.S01E01-OtherGroup"),
        media_info=copy.copy(media),
        torrent_info=TorrentInfo(title="Show.S01E01-OtherGroup"),
    )
    monkeypatch.setattr(
        subscribe_module,
        "SearchChain",
        lambda: SimpleNamespace(process=lambda **_kw: [wrong_group_ctx]),
    )
    dl_mock = Mock()
    monkeypatch.setattr(SubscribeChain, "_SubscribeChain__download_best_version_with_full_pack_first", dl_mock)

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    chain.messagehelper = Mock()
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        Mock(return_value=(False, {"tmdb:9210": {1: schemas.NotExistMediaInfo(season=1, episodes=[1], total_episode=12)}})),
    )
    chain.search(sid=921, manual=True)
    dl_mock.assert_not_called()
    assert sub.version_progress["v1"]["decision_summary"]["result"] == "filtered"


def test_season_zero_e00_multi_episode_bucket_and_custom_words_subtitle_source(monkeypatch):
    """验证 S0 决策摘要、E00 与多集连播集桶匹配、禁止无季号跨季混入及 custom_words 副标题与 source 透传。"""
    # 1. season=0 决策摘要
    sub_s0 = _make_subscribe(season=0, start_episode=1, total_episode=5)
    summary = build_subscribe_decision_summary(sub_s0, result="no_results")
    assert summary["target"] == "S00E01-E05"

    # 2. _match_episode_bucket: E00、多集连播、禁止无季号跨季混入
    episodes = {
        0: schemas.SubscribeEpisodeInfo(title="SP0"),
        1: schemas.SubscribeEpisodeInfo(title="EP1"),
        2: schemas.SubscribeEpisodeInfo(title="EP2"),
    }
    assert SubscribeChain._match_episode_bucket(
        sub_s0, episodes, "Show.S00E00.mkv", is_tv=True
    ) == [episodes[0]]
    sub_s1 = _make_subscribe(season=1)
    assert SubscribeChain._match_episode_bucket(
        sub_s1, episodes, "Show.S01E01-E02.mkv", is_tv=True
    ) == [episodes[1], episodes[2]]
    # 无季号文件禁止跨季混入 S02 / S00，仅 S01 允许
    sub_s2 = _make_subscribe(season=2)
    assert SubscribeChain._match_episode_bucket(
        sub_s2, episodes, "Show.E01.mkv", is_tv=True
    ) == []
    assert SubscribeChain._match_episode_bucket(
        sub_s0, episodes, "Show.E01.mkv", is_tv=True
    ) == []
    assert SubscribeChain._match_episode_bucket(
        sub_s1, episodes, "Show.E01.mkv", is_tv=True
    ) == [episodes[1]]

    # 3. match() custom_words 同步检查副标题，并向 recognize_by_meta 透传订阅主源 source
    bgm_sub = _make_subscribe(
        id=951,
        name="番剧",
        state="R",
        tmdbid=None,
        bangumiid=778899,
        media_source="bangumi",
        media_id="778899",
        season=1,
        custom_words="原副标题词 => 替换词",
        sites=[1],
    )
    bgm_media = MediaInfo(
        source="bangumi",
        media_id="778899",
        type=MediaType.TV,
        title="番剧",
        bangumi_id=778899,
    )
    oper = Mock()
    oper.list.return_value = [bgm_sub]
    oper.get.return_value = bgm_sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: Mock(get=Mock(return_value=[1])))
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: Mock(get_domains_by_ids=Mock(return_value=["a.example"])))
    monkeypatch.setattr(subscribe_module, "TorrentHelper", lambda: SimpleNamespace(filter_torrent=lambda **_kw: True))

    recognize_calls = []

    def _recognize_by_meta(meta, **kwargs):
        recognize_calls.append((meta, kwargs))
        return copy.copy(bgm_media)

    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=_recognize_by_meta),
    )

    cached_ctx = Context(
        meta_info=MetaInfo("Plain.Title.S01E01.1080p"),
        media_info=MediaInfo(source="themoviedb", media_id="999", type=MediaType.TV, title="错配", tmdb_id=999),
        torrent_info=TorrentInfo(
            title="Plain.Title.S01E01.1080p",
            description="包含 原副标题词 的副标题",
            site=1,
            site_name="site1",
            pri_order=10,
        ),
    )
    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=copy.copy(bgm_media)))
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        Mock(return_value=(False, {"bangumi:778899": {1: schemas.NotExistMediaInfo(season=1, episodes=[1], total_episode=12)}})),
    )
    monkeypatch.setattr(chain, "get_params", Mock(return_value={}))
    monkeypatch.setattr(chain, "filter_torrents", lambda **kw: kw["torrent_list"])
    monkeypatch.setattr(chain, "finish_subscribe_or_not", Mock())
    monkeypatch.setattr(
        SubscribeChain,
        "_SubscribeChain__download_best_version_with_full_pack_first",
        lambda _self, **kw: (kw["contexts"], {}),
    )

    chain.match({"a.example": [cached_ctx]})

    assert len(recognize_calls) == 1
    assert recognize_calls[0][1]["source"] == "bangumi"


def test_build_subscribe_decision_summary_preserves_start_episode_zero():
    """start_episode=0 时决策摘要应准确格式化为 E00 而非误回退为 E01。"""
    sub_s0_e00 = _make_subscribe(season=0, start_episode=0, total_episode=2)
    assert build_subscribe_decision_summary(sub_s0_e00, result="no_results")["target"] == "S00E00-E02"

    sub_s0_zero_total = _make_subscribe(season=0, start_episode=0, total_episode=0)
    assert build_subscribe_decision_summary(sub_s0_zero_total, result="no_results")["target"] == "S00E00-E00"

    sub_default_start = _make_subscribe(season=0, start_episode=None, total_episode=5)
    assert build_subscribe_decision_summary(sub_default_start, result="no_results")["target"] == "S00E01-E05"


def test_check_transfer_failed_falls_back_to_download_history_when_mediainfo_is_none(monkeypatch):
    """整理失败事件 mediainfo=None 时，应从 download_history / meta 兜底解析身份与集号并撤回订阅 note。"""
    sub_tv_tmdb = _make_subscribe(
        id=961,
        name="不可识别TV",
        type=MediaType.TV.value,
        tmdbid=9610,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="9610",
        season=1,
        start_episode=1,
        total_episode=12,
        lack_episode=10,
        note=[1, 3],
    )
    sub_tv_bgm = _make_subscribe(
        id=962,
        name="不可识别番剧",
        type=MediaType.TV.value,
        tmdbid=None,
        doubanid=None,
        bangumiid=9620,
        anilistid=None,
        media_source="bangumi",
        media_id="9620",
        season=1,
        start_episode=1,
        total_episode=12,
        lack_episode=10,
        note=[1, 3],
    )
    sub_tv_versioned = _make_subscribe(
        id=963,
        name="多版本不可识别TV",
        type=MediaType.TV.value,
        tmdbid=9610,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="9610",
        season=1,
        total_episode=12,
        version_rules=[
            {"id": "v1", "name": "版本1", "enabled": True, "settings": {}},
            {"id": "v2", "name": "版本2", "enabled": True, "settings": {}},
        ],
        version_progress={
            "v1": {"note": [1, 3], "lack_episode": 10, "total_episode": 12, "completed": False},
            "v2": {"note": [1, 3], "lack_episode": 10, "total_episode": 12, "completed": False},
        },
    )
    sub_movie = _make_subscribe(
        id=964,
        name="不可识别电影",
        type=MediaType.MOVIE.value,
        tmdbid=9640,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="9640",
        season=None,
        note=[1],
        best_version=1,
        current_priority=50,
    )

    all_subs = [sub_tv_tmdb, sub_tv_bgm, sub_tv_versioned, sub_movie]
    sub_map = {sub.id: sub for sub in all_subs}
    oper = Mock()
    oper.list.side_effect = lambda state=None: list(all_subs) if state == "R,N,P" else []
    oper.get.side_effect = lambda sid: sub_map.get(sid)
    send_event = Mock()

    dh_by_hash = {
        "hash-v1-only": SimpleNamespace(
            type=MediaType.TV.value,
            title="不可识别TV",
            year="2026",
            tmdbid=9610,
            media_source="themoviedb",
            media_id="9610",
            seasons="S01",
            episodes="E03",
            version_rule_id="v1",
        ),
    }
    dh_oper = Mock()
    dh_oper.get_by_hash.side_effect = lambda h: dh_by_hash.get(h)

    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "DownloadHistoryOper", lambda: dh_oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", send_event)

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()

    # 1. 事件仅带 download_hash + meta（mediainfo=None），通过下载历史回退精准撤回单订阅与多版本 v1
    meta_e03 = MetaInfo("Show.S01E03.mkv")
    meta_e03.begin_season = 1
    meta_e03.set_episode_list([3])
    chain.check_transfer_failed(
        Event(
            EventType.TransferFailed,
            {
                "mediainfo": None,
                "meta": meta_e03,
                "transferinfo": TransferInfo(success=False, message="未识别到媒体信息"),
                "download_hash": "hash-v1-only",
            },
        )
    )
    assert sub_tv_tmdb.note == [1]
    assert sub_tv_tmdb.lack_episode == 11
    assert sub_tv_versioned.version_progress["v1"]["note"] == [1]
    assert sub_tv_versioned.version_progress["v1"]["lack_episode"] == 11
    assert sub_tv_versioned.version_progress["v2"]["note"] == [1, 3]

    # 2. 事件无 meta（或无集号）时，直接从 event_data.download_history 解析 Bangumi 身份与多集号
    chain.check_transfer_failed(
        Event(
            EventType.TransferFailed,
            {
                "mediainfo": None,
                "meta": None,
                "transferinfo": TransferInfo(success=False, message="未识别到媒体信息"),
                "download_history": SimpleNamespace(
                    type=MediaType.TV.value,
                    title="不可识别番剧",
                    bangumiid=9620,
                    media_source="bangumi",
                    media_id="9620",
                    seasons="S01",
                    episodes="E01,E03",
                ),
            },
        )
    )
    assert sub_tv_bgm.note == []
    assert sub_tv_bgm.lack_episode == 12

    # 3. 电影场景 mediainfo=None + download_history 撤回 note 与洗版优先级
    chain.check_transfer_failed(
        Event(
            EventType.TransferFailed,
            {
                "mediainfo": None,
                "meta": None,
                "transferinfo": TransferInfo(success=False, message="未识别到媒体信息"),
                "download_history": SimpleNamespace(
                    type=MediaType.MOVIE.value,
                    title="不可识别电影",
                    tmdbid=9640,
                    media_source="themoviedb",
                    media_id="9640",
                ),
            },
        )
    )
    assert sub_movie.note == []
    assert sub_movie.current_priority is None

    # 4. 既无 mediainfo 又无有效媒体身份的 download_history 时安全忽略
    updates_before = oper.update.call_count
    chain.check_transfer_failed(
        Event(
            EventType.TransferFailed,
            {
                "mediainfo": None,
                "meta": meta_e03,
                "transferinfo": TransferInfo(success=False, message="未识别到媒体信息"),
                "download_history": SimpleNamespace(type=MediaType.TV.value, title="无身份"),
            },
        )
    )
    assert oper.update.call_count == updates_before


def test_subscribe_oper_normalizes_version_rules_filter_aliases_without_mutating_input():
    """SubscribeOper._normalize_integer_flags 深拷贝 version_rules 并展开版本 settings 短标签。"""
    from app.db.subscribe_oper import _normalize_integer_flags

    raw_rules = [
        {
            "id": "v1",
            "name": "4K版",
            "enabled": True,
            "settings": {
                "resolution": "4K",
                "quality": "WEB-DL",
                "effect": "HDR",
                "best_version": True,
                "save_path": "   ",
                "episode_group": " ",
            },
        }
    ]
    payload = {"resolution": "1080p", "version_rules": raw_rules}
    normalized = _normalize_integer_flags(payload)

    assert normalized["resolution"] == "1080[pi]|x1080"
    assert normalized["version_mode"] == "all"
    v1_settings = normalized["version_rules"][0]["settings"]
    assert v1_settings["resolution"] == "4K|2160p|x2160"
    assert v1_settings["quality"] == "WEB-?DL|WEB-?RIP"
    assert v1_settings["effect"] == r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"
    assert v1_settings["best_version"] == 1
    assert v1_settings["save_path"] is None
    assert v1_settings["episode_group"] is None
    # 原输入对象不得被原地修改
    assert raw_rules[0]["settings"]["resolution"] == "4K"
    assert raw_rules[0]["settings"]["best_version"] is True


def test_check_preserves_non_empty_metadata_normalizes_non_tmdb_and_updates_same_group_versions(monkeypatch):
    """check() 仅非空覆写元数据、剥离非 TMDB 季号，并同步刷新同剧集组未锁定多版本总集数。"""
    sub = _make_subscribe(
        id=9701,
        name="旧标题",
        year="2025",
        state="R",
        tmdbid=None,
        doubanid="35999",
        media_source="douban",
        media_id="35999",
        season=2,
        total_episode=12,
        lack_episode=6,
        episode_group=None,
        manual_total_episode=0,
        version_rules=[
            {
                "id": "v1",
                "name": "自动同步版",
                "enabled": True,
                "settings": {"episode_group": None, "total_episode": 12, "manual_total_episode": 0},
            },
            {
                "id": "v2",
                "name": "手动锁定版",
                "enabled": True,
                "settings": {"episode_group": None, "total_episode": 12, "manual_total_episode": 1},
            },
        ],
        version_progress={
            "v1": {"note": [1, 2], "total_episode": 12, "lack_episode": 10, "episode_group": None},
            "v2": {"note": [1], "total_episode": 12, "lack_episode": 11, "episode_group": None},
        },
    )
    updates: list[dict] = []
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = copy.copy(sub)
    oper.update.side_effect = lambda _sid, payload: updates.append(copy.deepcopy(payload))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    # 模拟识别降级：poster/backdrop/year/overview 为空，且豆瓣标题带第二季
    degraded_media = MediaInfo(
        source="douban",
        media_id="35999",
        douban_id="35999",
        type=MediaType.TV,
        title="某番剧 第二季",
        year=None,
        poster_path=None,
        backdrop_path=None,
        overview=None,
        vote_average=0.0,
        seasons={2: list(range(1, 25))},
    )
    chain = object.__new__(SubscribeChain)
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=degraded_media))
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))

    chain.check()

    assert updates
    written = updates[-1]
    assert written["name"] == "某番剧"
    for empty_col in ("year", "poster", "backdrop", "description", "vote"):
        assert empty_col not in written
    assert written["total_episode"] == 24
    assert written["version_progress"]["v1"]["total_episode"] == 24
    assert written["version_progress"]["v1"]["lack_episode"] == 22
    assert written["version_progress"]["v2"]["total_episode"] == 12


def test_build_subscribe_version_view_does_not_leak_missing_non_inherited_parent_fields():
    """build_subscribe_version_view 对版本 settings 缺失的非继承键须重置默认空态，不泄漏父行旧值。"""
    from app.chain import _subscribe_state

    parent = _make_subscribe(
        id=9702,
        keyword="父关键词",
        include="ParentInclude",
        exclude="ParentExclude",
        quality="Remux",
        resolution="4K|2160p|x2160",
        effect=r"[\s.]+HDR[\s.]+|HDR10|HDR10\+",
        sites=[1, 2],
        filter_groups=["父规则组"],
        downloader="qb-parent",
        save_path="/downloads/parent",
        custom_words="parent => word",
        media_category="日番",
        search_imdbid=1,
        manual_total_episode=1,
        start_episode=2,
        skip_library_check=1,
        total_episode=12,
        version_rules=[
            {"id": "v1", "name": "空白版本", "enabled": True, "settings": {}},
        ],
    )
    view = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[0])
    # 非继承字段全部清为空默认态
    assert view.include is None
    assert view.exclude is None
    assert view.quality is None
    assert view.resolution is None
    assert view.effect is None
    assert view.sites == []
    assert view.filter_groups == []
    assert view.downloader is None
    assert view.save_path is None
    assert view.custom_words is None
    assert view.media_category is None
    assert view.search_imdbid == 0
    assert view.manual_total_episode == 0
    # 显式继承字段保持父行值
    assert view.keyword == "父关键词"
    assert view.start_episode == 2
    assert view.skip_library_check == 1


def test_follow_and_subscribe_fork_strip_private_or_stale_fields_and_normalize_english_type(monkeypatch):
    """follow() 屏蔽远端私有字段且兼容英文 type；subscribe_fork 丢弃过时 total_episode 并归一化 type。"""
    from app.api.endpoints import subscribe as subscribe_endpoint

    # 1. follow() 屏蔽 filter_groups / save_path / best_version，且兼容英文 type="tv"
    share_item = {
        "share_uid": "uid-1",
        "name": "远端番剧",
        "year": "2026",
        "type": "tv",
        "tmdbid": 88001,
        "season": 1,
        "include": "ADWeb",
        "filter_groups": ["他人私有组"],
        "save_path": "/etc/passwd",
        "best_version": 1,
        "best_version_full": 1,
    }
    fake_oper = Mock()
    fake_oper.exists.return_value = False
    fake_oper.exist_history.return_value = False
    add_calls: list[dict] = []

    def _capture_add(_self, **kwargs):
        add_calls.append(kwargs)
        return 501, "成功"

    monkeypatch.setattr(
        subscribe_module,
        "SystemConfigOper",
        lambda: Mock(get=Mock(return_value=["uid-1"])),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: fake_oper)
    monkeypatch.setattr(
        subscribe_module.MoviePilotServerHelper,
        "get_subscribe_shares",
        Mock(return_value=[share_item]),
    )
    monkeypatch.setattr(SubscribeChain, "add", _capture_add)

    SubscribeChain.follow()

    assert len(add_calls) == 1
    assert add_calls[0]["mtype"] == MediaType.TV
    assert "filter_groups" not in add_calls[0]
    assert "save_path" not in add_calls[0]
    assert "best_version" not in add_calls[0]
    assert fake_oper.exists.call_args.kwargs["mtype"] == MediaType.TV.value

    # 2. subscribe_fork 丢弃过时 total_episode 并归一化英文 type="tv"
    captured_fork: list[SubscribeSchema] = []

    async def _fake_create_with_meta(subscribe_in, current_user):
        _ = current_user
        captured_fork.append(subscribe_in)
        return schemas.Response(success=True, message="添加成功", data={"id": 601}), {"created": True}

    fork_report = AsyncMock()
    monkeypatch.setattr(subscribe_endpoint, "_create_subscribe_with_meta", _fake_create_with_meta)
    monkeypatch.setattr(subscribe_endpoint.MoviePilotServerHelper, "async_sub_fork", fork_report)
    admin = SimpleNamespace(name="admin", is_active=True, is_superuser=True)
    share_model = schemas.SubscribeShare(
        id=99,
        name="复用的剧",
        type="tv",
        tmdbid=88002,
        season=1,
        total_episode=12,
        include="ADWeb",
    )
    res = asyncio.run(subscribe_endpoint.subscribe_fork(share_model, current_user=admin))
    assert res.success is True
    assert len(captured_fork) == 1
    assert captured_fork[0].type == MediaType.TV.value
    assert "total_episode" not in captured_fork[0].model_fields_set
    fork_report.assert_awaited_once_with(share_id=99)


def test_system_setting_validates_subscribe_autofill_configs(monkeypatch):
    """POST /system/setting/{key} 对分类规则/默认规则/下载回填拦截非法正则、越权路径与未知字段。"""
    from fastapi import HTTPException
    from app.api.endpoints import system as system_endpoint
    from app.schemas import TransferDirectoryConf
    from app.schemas.types import SystemConfigKey

    monkeypatch.setattr(
        "app.helper.directory.DirectoryHelper.get_download_dirs",
        lambda _self: [
            TransferDirectoryConf(name="本地", priority=1, storage="local", download_path="/downloads")
        ],
    )

    # 1. 合法配置全部放行并保留 {name} 模板
    valid_rules = system_endpoint._validate_setting_value(
        SystemConfigKey.SubscribeCategoryRules.value,
        [
            {
                "type": "tv",
                "categories": ["日番"],
                "resolution": "4K",
                "include": "ADWeb",
                "save_path": "/downloads/anime/{name}",
            }
        ],
    )
    assert valid_rules[0]["type"] == MediaType.TV.value
    assert valid_rules[0]["save_path"] == "/downloads/anime/{name}"

    valid_backfill = system_endpoint._validate_setting_value(
        SystemConfigKey.SubscribeDownloadBackfill.value,
        ["resolution", "quality", "include", "sites", "resolution"],
    )
    assert valid_backfill == ["resolution", "quality", "include", "sites"]

    # 2. 非法正则与 ReDoS 全部 422 拦截
    for key, bad_val in (
        (SystemConfigKey.SubscribeCategoryRules.value, [{"type": "电视剧", "include": "[unclosed"}]),
        (SystemConfigKey.SubscribeCategoryRules.value, [{"type": "电视剧", "quality": "(a+)+"}]),
        (SystemConfigKey.DefaultTvSubscribeConfig.value, {"exclude": "(a|aa)+$"}),
        (SystemConfigKey.DefaultMovieSubscribeConfig.value, {"resolution": "[bad"}),
    ):
        with pytest.raises(HTTPException) as exc_info:
            system_endpoint._validate_setting_value(key, bad_val)
        assert exc_info.value.status_code == 422

    # 3. 越权 save_path 与未知回填字段全部 422 拦截
    for key, bad_val in (
        (SystemConfigKey.SubscribeCategoryRules.value, [{"type": "电视剧", "save_path": "/etc/passwd"}]),
        (SystemConfigKey.DefaultTvSubscribeConfig.value, {"save_path": "/downloads/../../etc/shadow"}),
        (SystemConfigKey.SubscribeDownloadBackfill.value, ["resolution", "unknown_field"]),
        (SystemConfigKey.SubscribeDownloadBackfill.value, "not-a-list"),
    ):
        with pytest.raises(HTTPException) as exc_info:
            system_endpoint._validate_setting_value(key, bad_val)
        assert exc_info.value.status_code == 422

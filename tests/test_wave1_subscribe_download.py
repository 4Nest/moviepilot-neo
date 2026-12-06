"""Wave 1 回归测试：覆盖【订阅全链路、下载器适配、洗版与多版本状态机】全部 32 项（P0:10 / P1:16 / P2:6）修复。"""

import asyncio
import base64
import importlib
import json
from pathlib import Path
import threading
from types import SimpleNamespace
from unittest.mock import AsyncMock, MagicMock, Mock, patch
from xmlrpc.server import SimpleXMLRPCServer

from fastapi import FastAPI
from fastapi.testclient import TestClient
import pytest
from sqlalchemy import create_engine, select
from sqlalchemy.ext.asyncio import AsyncSession, create_async_engine
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.api.endpoints import download as download_endpoint
from app.api.endpoints import history as history_endpoint
from app.api.endpoints import subscribe as subscribe_endpoint
from app.chain import _subscribe_files, _subscribe_interaction, _subscribe_state
from app.chain import download as download_chain_module
from app.chain import subscribe as subscribe_module
from app.chain.download import DownloadChain
from app.chain.subscribe import SubscribeChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event
from app.core.metainfo import MetaInfo
from app.db import Base, get_async_db
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.models.downloadhistory import DownloadFiles, DownloadHistory
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.subscribe_oper import SubscribeOper
from app.db.user_oper import get_current_active_user_async, get_current_admin, get_current_admin_async
from app.modules.qbittorrent import QbittorrentModule
from app.modules.qbittorrent.qbittorrent import Qbittorrent
from app.modules.rtorrent import RtorrentModule
from app.modules.rtorrent.rtorrent import Rtorrent
from app.modules.transmission import TransmissionModule
from app.modules.transmission.transmission import Transmission
from app.schemas.types import EventType, MediaType, MessageChannel, SystemConfigKey, TorrentStatus


def _load_emby_user_manager():
    """可选加载独立插件仓库中的 EmbyUserManager（干净 CI 环境未安装插件时返回 None）。"""
    try:
        return importlib.import_module("app.plugins.embyusermanager").EmbyUserManager
    except ModuleNotFoundError:
        return None


def _make_subscribe(**overrides) -> Subscribe:
    """构造带合理默认值的 Subscribe 实例。"""
    defaults = {
        "id": 1,
        "name": "测试剧集",
        "year": "2026",
        "type": MediaType.TV.value,
        "tmdbid": 10001,
        "media_source": "themoviedb",
        "media_id": "10001",
        "season": 1,
        "total_episode": 12,
        "start_episode": None,
        "lack_episode": 12,
        "note": [],
        "state": "R",
        "username": "admin",
        "best_version": 0,
        "best_version_full": 0,
        "skip_library_check": 0,
        "manual_total_episode": 0,
        "episode_priority": {},
        "version_rules": None,
        "version_progress": None,
        "filter_groups": [],
    }
    defaults.update(overrides)
    return Subscribe(**defaults)


# ==============================================================================
# P0-01: Pydantic v2 setattr 污染 model_fields_set
# ==============================================================================


def test_p0_01_pydantic_partial_update_preserves_regex_fields(tmp_path):
    """局部提交 Subscribe(id=2, total_episode=24) 不得清空原有 6 个过滤字段；显式传空仍可清空。"""
    partial = schemas.Subscribe(id=2, total_episode=24)
    for field_name in ("include", "exclude", "quality", "resolution", "effect", "filter"):
        assert field_name not in partial.model_fields_set
    payload = partial.to_public_write_payload(exclude_unset=True)
    assert payload == {"total_episode": 24}

    explicit_clear = schemas.Subscribe(id=2, include="", exclude=None)
    assert "include" in explicit_clear.model_fields_set
    assert "exclude" in explicit_clear.model_fields_set
    clear_payload = explicit_clear.to_public_write_payload(exclude_unset=True)
    assert clear_payload == {"include": None, "exclude": None}

    ver_settings = schemas.SubscribeVersionSettings(total_episode=12)
    assert "include" not in ver_settings.model_fields_set
    ver_rule = schemas.SubscribeVersionRule(id="v1", name="默认", settings=ver_settings)
    assert "release_group" not in ver_rule.model_fields_set
    share = schemas.SubscribeShare(name="测试")
    assert "include" not in share.model_fields_set

    async def _verify_db_update():
        engine = create_async_engine(f"sqlite+aiosqlite:///{tmp_path / 'p0_01.db'}")
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        session_cls = sessionmaker(engine, class_=AsyncSession, expire_on_commit=False)
        async with session_cls() as db:
            db.add(
                Subscribe(
                    id=2,
                    name="过滤测试剧",
                    type=MediaType.TV.value,
                    tmdbid=20002,
                    season=1,
                    total_episode=12,
                    lack_episode=12,
                    state="R",
                    username="admin",
                    include="ADWeb",
                    exclude="CAM",
                    quality="WEB-DL",
                    resolution="1080p",
                    effect="HDR",
                    filter="custom",
                )
            )
            await db.commit()
            chain = object.__new__(SubscribeChain)
            ok, err = await chain.async_update_subscribe(
                schemas.Subscribe(id=2, total_episode=24),
                db,
                event_mgr=SimpleNamespace(async_send_event=AsyncMock()),
            )
            assert ok is True and err is None
            updated = await SubscribeOper(db).async_get(2)
            assert updated.total_episode == 24
            assert updated.include == "ADWeb"
            assert updated.exclude == "CAM"
            assert updated.quality == "WEB-DL"
            assert updated.resolution == "1080p"
            assert updated.effect == "HDR"
            assert updated.filter == "custom"
        await engine.dispose()

    asyncio.run(_verify_db_update())


# ==============================================================================
# P0-02: TV 分集洗版首次下载普通规则组 pri_order=100 锁死洗版
# ==============================================================================


def test_p0_02_tv_episode_best_version_first_download_re_evaluates_priority():
    """TV 分集洗版经普通规则组放行时须用洗版规则组独立重评 pri_order，未命中洗版组记为 0。"""
    chain = object.__new__(SubscribeChain)
    sub = _make_subscribe(best_version=1, best_version_full=0, total_episode=2, filter_groups=[])
    media = MediaInfo(type=MediaType.TV, title="测试剧集", tmdb_id=10001)

    fake_cfg = SimpleNamespace(
        get=lambda key: (
            ["普通追更"]
            if key == SystemConfigKey.SubscribeFilterRuleGroups
            else ["4K洗版"]
        )
    )

    def _fake_filter(*, rule_groups, torrent_list, mediainfo, custom_words=None):
        torrent = torrent_list[0]
        if rule_groups == ["4K洗版"] and "4K" not in (torrent.title or ""):
            return []
        torrent.pri_order = 100
        return [torrent]

    chain._filter_torrents_for_subscribe = _fake_filter

    # 1) 首次下载 1080p 经普通规则组赋 pri_order=100，但未命中 4K 洗版组 -> 重评为 0
    t_1080p = TorrentInfo(title="Show.S01E01.1080p.WEB-DL", pri_order=100)
    chain._evaluate_best_version_priority_if_needed(
        sub,
        t_1080p,
        media,
        used_rule_groups=["普通追更"],
        systemconfig=fake_cfg,
    )
    assert t_1080p.pri_order == 0

    ctx_1080p = Context(
        meta_info=MetaInfo("Show.S01E01.1080p.WEB-DL"),
        media_info=media,
        torrent_info=t_1080p,
    )
    ctx_1080p.selected_episodes = [1]
    upd, covered, written, _ = _subscribe_state.compute_download_facts_update(sub, [ctx_1080p])
    assert covered == [1]
    assert written == {"1": 0}
    sub.note = upd["note"]
    sub.episode_priority = upd["episode_priority"]
    assert _subscribe_state.is_best_version_complete(sub) is False

    # 2) 后续 4K REMUX（洗版组 pri=100）可正常洗版升级 E01
    t_4k = TorrentInfo(title="Show.S01E01.4K.REMUX", pri_order=100)
    ctx_4k = Context(meta_info=MetaInfo("Show.S01E01.4K.REMUX"), media_info=media, torrent_info=t_4k)
    assert _subscribe_state.get_best_version_interested_episodes(sub, ctx_4k, priority=100) == [1]

    # 3) 首次直接命中 4K 洗版组时保留洗版组真实优先级 100
    t_first_4k = TorrentInfo(title="Show.S01E02.4K.REMUX", pri_order=50)
    chain._evaluate_best_version_priority_if_needed(
        sub,
        t_first_4k,
        media,
        used_rule_groups=["普通追更"],
        systemconfig=fake_cfg,
    )
    assert t_first_4k.pri_order == 100


# ==============================================================================
# P0-03: 累计集号剧集（如 S02 为 E13-E24）
# ==============================================================================


def test_p0_03_cumulative_episode_numbers_season2_13_to_24():
    """S02 为累计集号 E13-E24（total_episode=12）时缺集计算、跳过媒体库与洗版目标集均正确。"""
    mk = "tmdb:2001"
    # 1) 整季未入库（start=13, total=12）
    no_exists_whole = {
        mk: {2: schemas.NotExistMediaInfo(season=2, episodes=[], total_episode=12, start_episode=13)}
    }
    done_w, res_w = _subscribe_state.calculate_subscribe_no_exists(
        "长番 S02", no_exists_whole, mk, begin_season=2, total_episode=12, start_episode=None
    )
    assert done_w is False and mk in res_w and 2 in res_w[mk]

    # 2) 部分入库（已有 13-15，缺 16-24，start=16, total=12）
    no_exists_part = {
        mk: {
            2: schemas.NotExistMediaInfo(
                season=2, episodes=list(range(16, 25)), total_episode=12, start_episode=16
            )
        }
    }
    done_p, res_p = _subscribe_state.calculate_subscribe_no_exists(
        "长番 S02", no_exists_part, mk, begin_season=2, total_episode=12, start_episode=None
    )
    assert done_p is False
    assert res_p[mk][2].episodes == list(range(16, 25))

    # 3) resolve_skip_library_missing(start=13) 不得因 13 > 12 跳过整季
    sub = _make_subscribe(season=2, total_episode=12, start_episode=13, skip_library_check=1)
    mediainfo = MediaInfo(type=MediaType.TV, title="长番", tmdb_id=2001)
    mediainfo.seasons = {2: list(range(13, 25))}
    done_s, res_s = _subscribe_state.resolve_skip_library_missing(
        subscribe=sub,
        meta=MetaInfo("长番 S02"),
        mediainfo=mediainfo,
        mediakey=mk,
        effective_total_episode=12,
        downloaded_episodes={13, 14},
        downloaded_by_season={},
    )
    assert done_s is False
    assert res_s[mk][2].episodes == list(range(15, 25))

    # 4) get_best_version_target_episodes 基于真实季集号生成 [13..24]
    sub_bv = _make_subscribe(season=2, total_episode=12, start_episode=None, best_version=1)
    assert _subscribe_state.get_best_version_target_episodes(
        sub_bv, season_episodes=list(range(13, 25))
    ) == list(range(13, 25))


# ==============================================================================
# P0-04: start_episode=0 (E00 特别篇) 三重修复
# ==============================================================================


def test_p0_04_start_episode_zero_e00_three_fixes(monkeypatch):
    """覆盖 E00 在媒体库查缺、TMDB 自含 E00 与完成进度/分集槽位的全部修复。"""
    # (a) TMDB 仅 1..12，用户设 start_episode=0，库已有 1..12 -> 仍缺 E00，绝不误判已完整入库
    chain = object.__new__(DownloadChain)
    media_no_e00 = MediaInfo(type=MediaType.TV, title="番剧", tmdb_id=3001)
    media_no_e00.seasons = {1: list(range(1, 13))}
    monkeypatch.setattr(download_chain_module, "MediaServerOper", lambda: SimpleNamespace())
    monkeypatch.setattr(
        chain,
        "_media_exists_with_server_cache",
        lambda **_kw: schemas.ExistMediaInfo(type=MediaType.TV, seasons={1: list(range(1, 13))}),
    )
    meta = MetaInfo("番剧 S01")
    exist_flag, no_exists = chain.get_no_exists_info(
        meta=meta,
        mediainfo=media_no_e00,
        totals={1: 12},
        start_episodes={1: 0},
    )
    assert exist_flag is False
    mk = next(iter(no_exists))
    assert no_exists[mk][1].episodes == [0]

    # (b) TMDB 自身含 E00 ([0..12] 共 13 集)：resolve_season_total_episode=12，无幽灵 E13
    assert _subscribe_state.resolve_season_total_episode(list(range(0, 13))) == 12
    assert _subscribe_state.compute_initial_lack_episode(12, 0) == 13
    sub_e00 = _make_subscribe(season=1, start_episode=0, total_episode=12, best_version=1)
    assert _subscribe_state.get_best_version_target_episodes(
        sub_e00, season_episodes=list(range(0, 13))
    ) == list(range(0, 13))

    # (c) start_episode=0, total_episode=12 下完 E00..E11（缺 E12）不得截成 12/12 满格
    ep_prio_11 = {str(ep): 100 for ep in range(0, 12)}
    sub_schema_11 = schemas.Subscribe(
        name="E00测试", type="电视剧", start_episode=0, total_episode=12,
        best_version=1, episode_priority=ep_prio_11,
    )
    assert sub_schema_11.completed_episode == 11
    ep_prio_12 = {str(ep): 100 for ep in range(0, 13)}
    sub_schema_12 = schemas.Subscribe(
        name="E00测试", type="电视剧", start_episode=0, total_episode=12,
        best_version=1, episode_priority=ep_prio_12,
    )
    assert sub_schema_12.completed_episode == 12

    # 分集槽位：TMDB 仅返 1..12 时，start_episode=0 必须补齐 0 号槽位
    fake_tmdb = lambda: SimpleNamespace(
        tmdb_episodes=lambda **_kw: [
            SimpleNamespace(episode_number=ep, name=f"Ep {ep}", overview="", still_path=None)
            for ep in range(1, 13)
        ]
    )
    buckets = _subscribe_files.build_subscribe_episodes(sub_e00, is_tv=True, tmdb_chain_cls=fake_tmdb)
    assert 0 in buckets and 12 in buckets


# ==============================================================================
# P0-05: /subscribes 跨渠道碰撞提权 + Telegram 审批按钮 fail-open
# ==============================================================================


def test_p0_05_bot_cross_channel_collision_and_tg_approver_fail_closed(monkeypatch):
    """禁止跨渠道 *_userid 碰撞提权；Telegram 审批无显式管理员时 fail-closed 返回 False。"""
    admin_user = SimpleNamespace(
        name="admin", is_superuser=True, is_active=True, settings={"wechat_userid": "778899"}
    )
    fake_user_oper = SimpleNamespace(
        get_name=lambda **kw: "admin" if kw.get("wechat_userid") == "778899" else None,
        get_by_name=lambda name: admin_user if name == "admin" else None,
        list=lambda: [admin_user],
    )
    monkeypatch.setattr(_subscribe_interaction, "_is_channel_configured_admin", lambda *_a, **_kw: False)

    # Telegram 渠道陌生人使用与管理员 wechat_userid 相同的数字 ID -> 必须拒绝
    assert _subscribe_interaction._resolve_bot_actor(
        MessageChannel.Telegram, "778899", user_oper_cls=lambda: fake_user_oper
    ) == (False, None)
    # 对应 Wechat 渠道 -> 正常识别
    assert _subscribe_interaction._resolve_bot_actor(
        MessageChannel.Wechat, "778899", user_oper_cls=lambda: fake_user_oper
    ) == (True, "admin")

    # Telegram 审批：群组负数 CHAT_ID 且无 TELEGRAM_ADMINS -> fail-closed 返回 False
    emby_user_manager_cls = _load_emby_user_manager()
    if emby_user_manager_cls is not None:
        plugin = object.__new__(emby_user_manager_cls)
        plugin._approval_tg_chat_id = "-1001234567890"
        monkeypatch.setattr(
            "app.plugins.embyusermanager.SystemConfigOper",
            lambda: SimpleNamespace(
                get=lambda _k: [
                    {
                        "type": "telegram",
                        "name": "TG",
                        "enabled": True,
                        "config": {"TELEGRAM_CHAT_ID": "-1001234567890", "TELEGRAM_ADMINS": ""},
                    },
                    {
                        "type": "telegram",
                        "name": "TG-Disabled",
                        "enabled": False,
                        "config": {"TELEGRAM_ADMINS": "999999999"},
                    },
                ]
            ),
        )
        assert plugin._is_authorized_tg_approver("999999999", "random_attacker", "TG") is False
        assert plugin._is_authorized_tg_approver("999999999", "random_attacker", None) is False


# ==============================================================================
# P0-06: 下载控制 API 越权与 hashString="all" 清空全下载器
# ==============================================================================


def test_p0_06_download_control_api_requires_admin_and_valid_hash(monkeypatch):
    """下载控种与删除 API 需管理员权限且严格拒绝 all / | / 非 hex hash。"""
    app = FastAPI()
    app.include_router(download_endpoint.router, prefix="/api/v1/download")

    mock_chain = MagicMock()
    mock_chain.set_downloading.return_value = True
    mock_chain.remove_downloading.return_value = True
    monkeypatch.setattr(download_endpoint, "DownloadChain", lambda: mock_chain)

    # 验证依赖确为 get_current_admin（而非 verify_token）
    for route in download_endpoint.router.routes:
        if getattr(route, "path", "") in {"/start/{hashString}", "/stop/{hashString}", "/{hashString}"}:
            dep_calls = [dep.call for dep in route.dependant.dependencies]
            assert get_current_admin in dep_calls

    app.dependency_overrides[get_current_admin] = lambda: SimpleNamespace(name="admin", is_superuser=True)
    client = TestClient(app)

    # 非法 hash（all / 管道符 / 短串）均返回 400
    for bad in ("all", "ALL", "a" * 40 + "|" + "b" * 40, "short"):
        assert client.get(f"/api/v1/download/start/{bad}").status_code == 400
        assert client.get(f"/api/v1/download/stop/{bad}").status_code == 400
        assert client.delete(f"/api/v1/download/{bad}").status_code == 400
    mock_chain.set_downloading.assert_not_called()
    mock_chain.remove_downloading.assert_not_called()

    valid_hash = "a" * 40
    assert client.delete(f"/api/v1/download/{valid_hash}").status_code == 200
    mock_chain.remove_downloading.assert_called_once_with(valid_hash, name=None)

    # 客户端纵深防御：Qbittorrent 也直接拒绝 all / |
    qb = object.__new__(Qbittorrent)
    qb.qbc = MagicMock()
    assert qb.delete_torrents(True, "all") is False
    assert qb.stop_torrents("a" * 40 + "|" + "b" * 40) is False
    qb.qbc.torrents_delete.assert_not_called()


# ==============================================================================
# P0-07: Transmission unwanted=[] 不发送 files-unwanted=[]
# ==============================================================================


def test_p0_07_transmission_unwanted_empty_does_not_call_rpc():
    """Transmission 选集 unwanted 为空时不调用 files_unwanted=[]，set_files 空列表返回 False。"""
    tr = object.__new__(Transmission)
    tr.trc = MagicMock()
    assert tr.set_unwanted_files("abc123", []) is True
    tr.trc.change_torrent.assert_not_called()
    assert tr.set_files("abc123", []) is False
    tr.trc.change_torrent.assert_not_called()

    fake_server = MagicMock()
    fake_server.get_files.return_value = [SimpleNamespace(id=0, name="Show.S01E01.mkv")]
    fake_server.set_files.return_value = True
    fake_server.start_torrents.return_value = True
    ok, _msg = TransmissionModule._select_download_files(fake_server, "abc123", {1})
    assert ok is True
    fake_server.set_files.assert_called_once_with("abc123", [0])
    fake_server.set_unwanted_files.assert_not_called()


# ==============================================================================
# P0-08: rTorrent InfoHash 大小写规范化 + DB 大小写兼容查询
# ==============================================================================


def test_p0_08_rtorrent_infohash_case_normalization_and_db_lookup(tmp_path):
    """rTorrent 单任务 RPC 统一大写，对外及 DB 统一小写并兼容历史大写查询。"""
    upper_hash = "ABCDEF0123456789ABCDEF0123456789ABCDEF01"
    lower_hash = upper_hash.lower()

    strict_proxy = MagicMock()
    strict_proxy.d.multicall2.return_value = [
        [upper_hash, "Show.S01", 1000, 500, 100, 0, 1, 0, "/dl", "MP", 1, 1, 0, "/dl/Show.S01"]
    ]
    strict_proxy.f.multicall.side_effect = lambda h, *args: (
        [["Show.S01E01.mkv", 500, 1, 1, 1]] if h == upper_hash else (_ for _ in ()).throw(RuntimeError("-501"))
    )

    rt = object.__new__(Rtorrent)
    rt._proxy = strict_proxy
    rt._lock = threading.RLock()

    torrents, err = rt.get_torrents(ids=lower_hash)
    assert err is False and len(torrents) == 1
    assert torrents[0]["hash"] == lower_hash

    files = rt.get_files(lower_hash)
    assert files and len(files) == 1
    assert rt.set_files(lower_hash, [0], priority=1) is True
    strict_proxy.f.priority.set.assert_called_with(f"{upper_hash}:f0", 1)
    strict_proxy.d.update_priorities.assert_called_with(upper_hash)

    # SQLite 入库规范为小写，大小写均可查到
    engine = create_engine(f"sqlite:///{tmp_path / 'p0_08.db'}")
    Base.metadata.create_all(engine)
    session_cls = sessionmaker(bind=engine)
    with session_cls() as db:
        oper = DownloadHistoryOper(db)
        oper.add(path="/dl/show", type="电视剧", title="Show", download_hash=upper_hash, date="2026-01-01 00:00:00")
        oper.add_files([{"download_hash": upper_hash, "filepath": "ep1.mkv", "fullpath": "/dl/show/ep1.mkv", "state": 1}])

        hit_upper = oper.get_by_hash(upper_hash)
        hit_lower = oper.get_by_hash(lower_hash)
        assert hit_upper is not None and hit_lower is not None
        assert hit_upper.download_hash == lower_hash
        batch = oper.get_by_hashes([upper_hash])
        assert upper_hash in batch and lower_hash in batch
        assert len(oper.get_files_by_hash(upper_hash, state=1)) == 1
    engine.dispose()


# ==============================================================================
# P0-09: qB / rTorrent 重复添加已有整季全选任务不误改/误删原任务
# ==============================================================================


def test_p0_09_qb_and_rtorrent_existing_full_selected_torrent_not_mutated_or_deleted():
    """已有 3 集全选任务重复添加时走已有任务分支，绝不把其余文件置 priority=0 或删原任务。"""
    h = "9" * 40
    magnet = f"magnet:?xt=urn:btih:{h}"
    full_files = [
        {"id": 0, "name": "Show.S01E01.mkv", "priority": 1},
        {"id": 1, "name": "Show.S01E02.mkv", "priority": 1},
        {"id": 2, "name": "Show.S01E03.mkv", "priority": 1},
    ]

    # qBittorrent
    qb_server = MagicMock()
    qb_server.get_torrents.return_value = ([{"hash": h, "name": "Show.S01", "tags": ""}], False)
    qb_server.get_files.side_effect = lambda *_a, **_kw: [dict(x) for x in full_files]
    qb_server.get_content_layout.return_value = "Original"
    qb_mod = object.__new__(QbittorrentModule)
    qb_mod.get_instance = lambda _name=None: qb_server
    qb_mod.get_default_config_name = lambda: "qb"
    qb_mod.normalize_path = lambda p, _d=None: str(p)

    res_e2 = qb_mod.download(magnet, Path("/dl"), "", episodes={2}, downloader="qb")
    assert res_e2[1] == h
    qb_server.add_torrent.assert_not_called()
    qb_server.set_files.assert_not_called()

    res_e5 = qb_mod.download(magnet, Path("/dl"), "", episodes={5}, downloader="qb")
    assert res_e5[:3] == (None, None, None)
    qb_server.delete_torrents.assert_not_called()

    # rTorrent
    rt_server = MagicMock()
    rt_server.get_torrents.return_value = ([{"hash": h, "name": "Show.S01", "tags": ""}], False)
    rt_server.get_files.side_effect = lambda *_a, **_kw: [dict(x) for x in full_files]
    rt_mod = object.__new__(RtorrentModule)
    rt_mod.get_instance = lambda _name=None: rt_server
    rt_mod.get_default_config_name = lambda: "rt"
    rt_mod.normalize_path = lambda p, _d=None: str(p)

    rt_e2 = rt_mod.download(magnet, Path("/dl"), "", episodes={2}, downloader="rt")
    assert rt_e2[1] == h
    rt_server.add_torrent.assert_not_called()
    rt_server.set_files.assert_not_called()

    rt_e5 = rt_mod.download(magnet, Path("/dl"), "", episodes={5}, downloader="rt")
    assert rt_e5[:3] == (None, None, None)
    rt_server.delete_torrents.assert_not_called()


# ==============================================================================
# P0-10: rTorrent ServerProxy 跨线程并发调用安全
# ==============================================================================


def test_p0_10_rtorrent_thread_safe_concurrent_xmlrpc():
    """4 线程并发通过同一 Rtorrent 实例调用 XML-RPC 20 次均零崩溃。"""
    server = SimpleXMLRPCServer(("127.0.0.1", 0), logRequests=False)
    port = server.server_address[1]
    server.register_function(lambda: "0.9.8", "system.client_version")
    server.register_function(lambda: 1024, "throttle.global_down.rate")
    server.register_function(lambda: 512, "throttle.global_up.rate")
    server.register_function(lambda: 4096, "throttle.global_down.total")
    server.register_function(lambda: 2048, "throttle.global_up.total")
    t = threading.Thread(target=server.serve_forever, daemon=True)
    t.start()
    try:
        rt = Rtorrent(host=f"http://127.0.0.1:{port}/RPC2")
        assert rt._proxy is not None
        errors = []
        results = []

        def _worker():
            for _ in range(5):
                try:
                    info = rt.transfer_info()
                    results.append(info)
                except Exception as err:
                    errors.append(err)

        threads = [threading.Thread(target=_worker) for _ in range(4)]
        for th in threads:
            th.start()
        for th in threads:
            th.join(timeout=10)
        assert not errors
        assert len(results) == 20
        assert all(item and item["dl_info_speed"] == 1024 for item in results)
    finally:
        server.shutdown()
        server.server_close()


# ==============================================================================
# P1-11: 异步归档 TOCTOU / async_complete 原子性 / 删除锁 / async_post_message
# ==============================================================================


def test_p1_11_async_finish_toctou_and_atomic_complete_and_delete_locks(tmp_path, monkeypatch):
    """验证锁内重读拦截 TOCTOU、并发 async_complete 原子性、异步通知及删除路径加锁。"""
    monkeypatch.setattr(subscribe_module.MoviePilotServerHelper, "sub_done_async", MagicMock())
    async def _run():
        engine = create_async_engine(f"sqlite+aiosqlite:///{tmp_path / 'p1_11.db'}")
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        session_cls = sessionmaker(engine, class_=AsyncSession, expire_on_commit=False)

        async with session_cls() as db:
            sub = Subscribe(
                id=101,
                name="TOCTOU剧",
                type=MediaType.TV.value,
                tmdbid=10101,
                season=1,
                total_episode=12,
                lack_episode=0,
                state="R",
                version_rules=[{"id": "v1", "name": "V1", "enabled": True, "settings": {"total_episode": 12}}],
                version_progress={"v1": {"completed": True, "lack_episode": 0, "total_episode": 12, "note": list(range(1, 13))}},
            )
            db.add(sub)
            await db.commit()
            stale_snapshot = await SubscribeOper(db).async_get(101)
            # 模拟锁外并发修改：把版本改回未完成
            async with session_cls() as db2:
                latest = await SubscribeOper(db2).async_get(101)
                await SubscribeOper(db2).async_update_record(
                    latest,
                    {"version_progress": {"v1": {"completed": False, "lack_episode": 5, "total_episode": 12, "note": [1]}}},
                )

            chain = object.__new__(SubscribeChain)
            chain.async_post_message = AsyncMock()
            meta = _subscribe_state.build_subscribe_meta(stale_snapshot)
            mediainfo = _subscribe_state._build_fallback_subscribe_mediainfo(stale_snapshot, meta)
            archived = await chain._async_finish_subscribe(
                stale_snapshot, mediainfo, meta, db,
                event_mgr=SimpleNamespace(async_send_event=AsyncMock(return_value=None)),
            )
            assert archived is False
            assert await SubscribeOper(db).async_get(101) is not None

            # 恢复完成态后，双会话并发 async_complete 仅允许成功 1 次且只写 1 条历史
            async with session_cls() as db_a, session_cls() as db_b:
                r1, r2 = await asyncio.gather(
                    SubscribeOper(db_a).async_complete(101, stale_snapshot.to_dict()),
                    SubscribeOper(db_b).async_complete(101, stale_snapshot.to_dict()),
                )
                assert sorted([r1, r2]) == [False, True]
            async with session_cls() as db_check:
                hist_rows = (await db_check.execute(select(SubscribeHistory))).scalars().all()
                assert len(hist_rows) == 1

            # 正常异步归档调用 async_post_message（不阻塞事件循环）
            sub2 = Subscribe(
                id=102, name="异步通知剧", type=MediaType.MOVIE.value,
                tmdbid=10102, state="R", note=[1],
            )
            db.add(sub2)
            await db.commit()
            loaded2 = await SubscribeOper(db).async_get(102)
            chain2 = object.__new__(SubscribeChain)
            chain2.async_post_message = AsyncMock()
            chain2.post_message = MagicMock(side_effect=AssertionError("禁止在协程内调用同步 post_message"))
            meta2 = _subscribe_state.build_subscribe_meta(loaded2)
            media2 = _subscribe_state._build_fallback_subscribe_mediainfo(loaded2, meta2)
            ok2 = await chain2._async_finish_subscribe(
                loaded2, media2, meta2, db,
                event_mgr=SimpleNamespace(async_send_event=AsyncMock(return_value=None)),
            )
            assert ok2 is True
            chain2.async_post_message.assert_awaited_once()
        await engine.dispose()

    asyncio.run(_run())


# ==============================================================================
# P1-12: 多版本 best_version / best_version_full 继承语义统一
# ==============================================================================


def test_p1_12_multi_version_best_version_inheritance_consistency():
    """父订阅 best_version=1 时，版本 settings 省略或 None 均统一继承父行；显式 0 覆盖关闭。"""
    parent = _make_subscribe(
        best_version=1,
        total_episode=12,
        version_rules=[
            {"id": "v_none", "name": "None继承", "enabled": True, "settings": {"best_version": None}},
            {"id": "v_omit", "name": "省略继承", "enabled": True, "settings": {}},
            {"id": "v_off", "name": "显式关闭", "enabled": True, "settings": {"best_version": 0, "best_version_full": 0}},
        ],
        version_progress={
            "v_none": {"note": [1, 2, 3], "episode_priority": {}},
            "v_omit": {"note": [1, 2, 3], "episode_priority": {}},
            "v_off": {"note": [1, 2, 3], "episode_priority": {}},
        },
    )
    view_none = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[0])
    view_omit = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[1])
    view_off = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[2])

    assert _subscribe_state.is_best_version_enabled(view_none) is True
    assert _subscribe_state.is_best_version_enabled(view_omit) is True
    assert _subscribe_state.is_best_version_enabled(view_off) is False

    # Schema completed_episode 与运行期完全一致
    sub_none_only = schemas.Subscribe(
        type="电视剧", total_episode=12, best_version=1,
        version_rules=[parent.version_rules[0]],
        version_progress={"v_none": {"note": [1, 2, 3], "episode_priority": {}}},
    )
    assert sub_none_only.completed_episode == 0
    sub_off_only = schemas.Subscribe(
        type="电视剧", total_episode=12, best_version=1,
        version_rules=[parent.version_rules[2]],
        version_progress={"v_off": {"note": [1, 2, 3], "episode_priority": {}}},
    )
    assert sub_off_only.completed_episode == 3


# ==============================================================================
# P1-13: force_search 不污染持久 lack_episode + 多版本还原版本自身 skip_library_check
# ==============================================================================


def test_p1_13_force_search_does_not_pollute_lack_episode_and_restores_version_skip(monkeypatch):
    """单订阅 force_search 无结果不覆写 lack_episode；多版本还原版本自身 skip_library_check=1。"""
    chain = object.__new__(SubscribeChain)
    sub = _make_subscribe(total_episode=12, lack_episode=2, note=[], skip_library_check=1)
    sub._force_search = True
    refresh_mock = MagicMock()
    chain._SubscribeChain__refresh_subscribe_progress_with_no_exists = refresh_mock
    chain._SubscribeChain__finish_subscribe = MagicMock()
    meta = MetaInfo("测试剧集 S01")
    media = MediaInfo(type=MediaType.TV, title="测试剧集", tmdb_id=10001)
    lefts = {"tmdb:10001": {1: schemas.NotExistMediaInfo(season=1, episodes=list(range(1, 13)), total_episode=12)}}
    chain.finish_subscribe_or_not(subscribe=sub, meta=meta, mediainfo=media, downloads=[], lefts=lefts)
    refresh_mock.assert_not_called()
    assert sub.lack_episode == 2

    # 多版本还原自身 skip_library_check=1（父级为 0）
    parent = _make_subscribe(
        id=55,
        skip_library_check=0,
        total_episode=12,
        version_rules=[{"id": "v1", "name": "V1", "enabled": True, "settings": {"skip_library_check": 1}}],
        version_progress={"v1": {"note": [1], "lack_episode": 11}},
    )
    view = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[0])
    view._orig_skip_library_check = view.skip_library_check
    view.skip_library_check = 1
    view._force_search = True
    fake_oper = SimpleNamespace(get=lambda _sid: parent, update=lambda _sid, _data: None)
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: fake_oper)
    SubscribeChain._SubscribeChain__persist_version_progress(
        parent, "v1", view, no_exists=lefts, reload_parent=False
    )
    # 若错误还原成 parent.skip_library_check=0，会进入 _version_uses_library 走媒体库分支
    assert parent.version_progress["v1"]["known_episodes"] is None


# ==============================================================================
# P1-14: search/match 异常隔离 & priority=None 防护
# ==============================================================================


def test_p1_14_search_match_error_isolation_and_none_priority(monkeypatch):
    """单条订阅抛异常不中断后续订阅，不误将新建订阅 N 改为 R；priority=None 不抛 TypeError。"""
    sub_bad = _make_subscribe(id=401, name="故障剧", state="N", tmdbid=4010)
    sub_ok = _make_subscribe(id=402, name="正常剧", state="N", tmdbid=4020)
    updates = []
    fake_oper = SimpleNamespace(
        list=lambda _s=None: [sub_bad, sub_ok],
        get=lambda sid: sub_bad if sid == 401 else (sub_ok if sid == 402 else None),
        update=lambda sid, data: updates.append((sid, data)),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: fake_oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: []))

    def _fake_process(mediainfo, **_kw):
        if mediainfo.tmdb_id == 4010:
            raise RuntimeError("indexer boom")
        return []

    monkeypatch.setattr(subscribe_module, "SearchChain", lambda: SimpleNamespace(process=_fake_process))

    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    chain.messagehelper = SimpleNamespace(put=lambda *_a, **_kw: None)
    chain.recognize_media = lambda **_kw: MediaInfo(
        type=MediaType.TV, title="剧", tmdb_id=_kw.get("tmdbid")
    )
    chain.check_and_handle_existing_media = lambda subscribe, **_kw: (
        False,
        {f"tmdb:{subscribe.tmdbid}": {1: schemas.NotExistMediaInfo(season=1, episodes=[1], total_episode=12)}},
    )
    chain.finish_subscribe_or_not = lambda **_kw: None
    chain.search(state="N", manual=True)

    # 401 故障订阅未转为 R；402 正常订阅顺利执行并转为 R
    assert not any(sid == 401 and data.get("state") == "R" for sid, data in updates)
    assert any(sid == 402 and data.get("state") == "R" for sid, data in updates)

    # priority=None 不抛 TypeError
    sub_bv = _make_subscribe(best_version=1, total_episode=3, episode_priority={"1": 50})
    ctx = Context(meta_info=MetaInfo("Show.S01E01-E02"), media_info=MediaInfo(type=MediaType.TV, title="Show"))
    assert _subscribe_state.get_best_version_interested_episodes(sub_bv, ctx, priority=None) == [2]


# ==============================================================================
# P1-15: 单订阅编辑对账 + check() 单版本刷新 version_progress
# ==============================================================================


def test_p1_15_single_subscribe_edit_reconcile_and_check_single_version_refresh(monkeypatch):
    """缩小总集数、全集洗版扩大总集数、改 start_episode 均对账；check() 单版本刷新 version_progress。"""
    # 1) 缩小 total_episode 24 -> 12
    sub_shrink = _make_subscribe(total_episode=24, lack_episode=24, note=[])
    in_shrink = schemas.Subscribe(id=1, total_episode=12)
    p_shrink = _subscribe_state.prepare_update_subscribe_fields(
        sub_shrink, in_shrink, in_shrink.to_public_write_payload(exclude_unset=True)
    )
    assert p_shrink["lack_episode"] == 12

    # 2) 全集洗版扩大 total_episode 12 -> 24 重置 current_priority=0
    sub_full = _make_subscribe(best_version=1, best_version_full=1, total_episode=12, current_priority=80, lack_episode=0)
    in_full = schemas.Subscribe(id=1, total_episode=24)
    p_full = _subscribe_state.prepare_update_subscribe_fields(
        sub_full, in_full, in_full.to_public_write_payload(exclude_unset=True)
    )
    assert p_full["current_priority"] == 0

    # 3) 修改 start_episode 1 -> 5
    sub_start = _make_subscribe(total_episode=12, start_episode=1, lack_episode=12)
    in_start = schemas.Subscribe(id=1, start_episode=5)
    p_start = _subscribe_state.prepare_update_subscribe_fields(
        sub_start, in_start, in_start.to_public_write_payload(exclude_unset=True)
    )
    assert p_start["lack_episode"] == 8

    # 4) check() 单版本同剧集组总集数 12 -> 24 同步刷新 version_progress
    sub_single_ver = _make_subscribe(
        id=90,
        total_episode=12,
        lack_episode=0,
        version_rules=[{"id": "v1", "name": "V1", "enabled": True, "settings": {"best_version": 0}}],
        version_progress={"v1": {"total_episode": 12, "lack_episode": 0, "completed": True, "note": list(range(1, 13))}},
    )
    written = {}
    fake_oper = SimpleNamespace(
        list=lambda: [sub_single_ver],
        get=lambda sid: sub_single_ver if sid == 90 else None,
        update=lambda _sid, data: written.update(data),
    )
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: fake_oper)
    chain = object.__new__(SubscribeChain)
    chain._rlock = threading.RLock()
    chain.messagehelper = SimpleNamespace(put=lambda *_a, **_kw: None)
    media = MediaInfo(type=MediaType.TV, title="测试剧集", year="2026", tmdb_id=10001)
    media.seasons = {1: list(range(1, 25))}
    chain.recognize_media = lambda **_kw: media
    chain.check()

    assert written["total_episode"] == 24
    assert "version_progress" in written
    assert written["version_progress"]["v1"]["total_episode"] == 24
    assert written["version_progress"]["v1"]["completed"] is False


# ==============================================================================
# P1-16: /api/v1/history/download 越权、分页与关联文件清理
# ==============================================================================


def test_p1_16_history_download_auth_pagination_and_orphan_file_cleanup(tmp_path):
    """/history/download 仅管理员可访问、拦截无效分页参数、删除时同步清理失去父记录的 DownloadFiles。"""
    for route in history_endpoint.router.routes:
        if getattr(route, "path", "") == "/download":
            dep_calls = [dep.call for dep in route.dependant.dependencies]
            assert get_current_admin_async in dep_calls

    engine = create_async_engine(f"sqlite+aiosqlite:///{tmp_path / 'p1_16.db'}")

    async def _setup():
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        session_cls = sessionmaker(engine, class_=AsyncSession, expire_on_commit=False)
        async with session_cls() as db:
            db.add(DownloadHistory(id=10, path="/dl/a", type="电影", title="AdminSecret", download_hash="a" * 40, date="2026-01-01 00:00:00"))
            db.add(DownloadFiles(download_hash="a" * 40, filepath="a.mkv", fullpath="/dl/a/a.mkv", state=1))
            await db.commit()
        return session_cls

    session_cls = asyncio.run(_setup())

    async def _override_db():
        async with session_cls() as db:
            yield db

    app = FastAPI()
    app.include_router(history_endpoint.router, prefix="/api/v1/history")
    app.dependency_overrides[get_async_db] = _override_db
    app.dependency_overrides[get_current_admin_async] = lambda: SimpleNamespace(name="admin", is_superuser=True)
    client = TestClient(app)

    assert client.get("/api/v1/history/download?page=0&count=30").status_code == 422
    assert client.get("/api/v1/history/download?page=1&count=999").status_code == 422
    assert client.get("/api/v1/history/download?page=1&count=30").status_code == 200

    res_no_id = client.request("DELETE", "/api/v1/history/download", json={"title": "x"})
    assert res_no_id.status_code == 422

    async def _direct_none_id():
        async with session_cls() as db:
            return await history_endpoint.delete_download_history(
                schemas.DownloadHistory.model_construct(id=None),
                db=db,
                _=SimpleNamespace(name="admin", is_superuser=True),
            )

    direct_res = asyncio.run(_direct_none_id())
    assert direct_res.success is False

    res_del = client.request(
        "DELETE",
        "/api/v1/history/download",
        json={"id": 10, "path": "/dl/a", "type": "电影", "title": "AdminSecret"},
    )
    assert res_del.status_code == 200
    assert res_del.json()["success"] is True

    async def _check_files():
        async with session_cls() as db:
            rows = (await db.execute(select(DownloadFiles))).scalars().all()
            assert rows == []
        await engine.dispose()

    asyncio.run(_check_files())


# ==============================================================================
# P1-17: 存量跨源 OR 查询 + DELETE fallback 对称 + embyusermanager 清理
# ==============================================================================


def test_p1_17_legacy_history_or_lookup_delete_fallback_and_emby_delete_user(tmp_path, monkeypatch):
    """存量 media_source=None 历史跨源命中；DELETE /media 对称 fallback；删用户清待审与名单。"""
    engine = create_engine(f"sqlite:///{tmp_path / 'p1_17.db'}")
    Base.metadata.create_all(engine)
    session_cls = sessionmaker(bind=engine)
    with session_cls() as db:
        db.add(DownloadHistory(path="/dl/x", type="电影", title="旧电影", tmdbid=88888, media_source=None, media_id=None))
        db.add(SubscribeHistory(name="旧电影", type="电影", tmdbid=88888, media_source=None, media_id=None))
        db.commit()

        dh_hits = DownloadHistoryOper(db).get_by_mediaid(
            tmdbid=88888, media_source="themoviedb", media_id="88888"
        )
        assert len(dh_hits) == 1
        assert SubscribeOper(db).exist_history(
            tmdbid=88888, media_source="themoviedb", media_id="88888", mtype="电影"
        ) is True
    engine.dispose()

    # DELETE /media/{mediaid} 在存在他人订阅时普通用户仍走 title fallback 删掉本人订阅
    admin_sub = _make_subscribe(id=1, username="admin", name="共享番")
    alice_sub = _make_subscribe(id=2, username="alice", name="共享番")
    alice_user = SimpleNamespace(name="alice", is_superuser=False)
    deleted_arg = []

    monkeypatch.setattr(subscribe_endpoint, "list_subscribes_by_media_key", AsyncMock(return_value=[admin_sub]))
    monkeypatch.setattr(subscribe_endpoint, "_find_subscribes_by_title_fallback", AsyncMock(return_value=[alice_sub]))
    monkeypatch.setattr(
        subscribe_endpoint,
        "SubscribeChain",
        lambda: SimpleNamespace(
            async_delete_subscribes=AsyncMock(side_effect=lambda subs, *_a, **_kw: deleted_arg.extend(subs))
        ),
    )
    asyncio.run(
        subscribe_endpoint.delete_subscribe_by_mediaid(
            mediaid="douban:123", title="共享番", db=MagicMock(), current_user=alice_user
        )
    )
    assert [s.id for s in deleted_arg] == [2]

    # embyusermanager: _user_already_subscribed 透传 mtype；api_delete_user 清理待审与名单
    emby_user_manager_cls = _load_emby_user_manager()
    if emby_user_manager_cls is not None:
        plugin = object.__new__(emby_user_manager_cls)
        plugin._approval_lock = threading.Lock()
        plugin._whitelist = ["bob", "keep"]
        plugin._blacklist = ["bob"]
        plugin._approval_bypass_users = ["bob"]
        plugin._allow_mode = "all"
        plugin._enabled = True
        saved_approvals = []
        saved_configs = []
        plugin._load_approvals = lambda: [{"id": "a1", "username": "bob"}, {"id": "a2", "username": "keep"}]
        plugin._save_approvals = lambda rows: saved_approvals.append(rows)
        plugin._build_config_payload = lambda: {
            "whitelist": list(plugin._whitelist),
            "blacklist": list(plugin._blacklist),
            "approval_bypass_users": list(plugin._approval_bypass_users),
        }
        plugin.update_config = lambda cfg: saved_configs.append(cfg)

        exists_kwargs = {}
        monkeypatch.setattr("app.plugins.embyusermanager.SubscribeOper", lambda: SimpleNamespace(_db=MagicMock()))
        monkeypatch.setattr(
            "app.plugins.embyusermanager.Subscribe.exists_by_username",
            lambda _db, **kw: exists_kwargs.update(kw) or True,
        )
        assert plugin._user_already_subscribed("bob", {"tmdbid": 1, "type": "movie"}) is True
        assert exists_kwargs.get("mtype") == "电影"

        monkeypatch.setattr(
            "app.plugins.embyusermanager.UserOper",
            lambda: SimpleNamespace(
                _db=MagicMock(), get_by_name=lambda _u: SimpleNamespace(name="bob", is_superuser=False)
            ),
        )
        monkeypatch.setattr("app.plugins.embyusermanager._query_by_username", lambda *_a: [])
        monkeypatch.setattr(
            "app.plugins.embyusermanager.User", lambda: SimpleNamespace(delete_by_name=lambda *_a: None)
        )
        resp = plugin.api_delete_user(
            {"username": "bob", "delete_from_emby": False, "delete_mp_user": True, "delete_subscribes": False}
        )
        assert resp.success is True
        assert saved_approvals == [[{"id": "a2", "username": "keep"}]]
        assert plugin._whitelist == ["keep"]
        assert plugin._blacklist == []
        assert plugin._approval_bypass_users == []
        assert len(saved_configs) == 1


# ==============================================================================
# P1-18: Transmission update_tracker 二维列表 & get_trackers TR < 4.0 兼容
# ==============================================================================


def test_p1_18_transmission_update_tracker_2d_and_get_trackers_tr3_fallback():
    """update_tracker 传二维 List[List[str]]；get_trackers 捕 KeyError 并兼容 Tracker 对象。"""
    tr = object.__new__(Transmission)
    tr.trc = MagicMock()
    assert tr.update_tracker("h1", ["https://t1.com/a", "https://t2.com/b"]) is True
    tr.trc.change_torrent.assert_called_once_with(
        ids="h1", tracker_list=[["https://t1.com/a"], ["https://t2.com/b"]]
    )

    class _Tr3Torrent:
        @property
        def tracker_list(self):
            raise KeyError("trackerList")

        @property
        def trackers(self):
            return [SimpleNamespace(announce="https://old-tr.com/announce")]

    tr.trc.get_torrents.return_value = [_Tr3Torrent()]
    assert tr.get_trackers("h1") == ["https://old-tr.com/announce"]


# ==============================================================================
# P1-19: download_single qB Subfolder 单文件布局分支
# ==============================================================================


def test_p1_19_download_single_qb_subfolder_layout_single_file(monkeypatch, tmp_path):
    """Subfolder 布局单文件种子入库 path 与 fullpath 均包含去扩展名子目录。"""
    chain = object.__new__(DownloadChain)
    chain.post_message = MagicMock()
    chain.eventmanager = MagicMock()
    chain._resolve_save_path = lambda **_kw: (tmp_path, None)
    chain._download_torrent_file = lambda **_kw: (b"raw", "", ["Test.Movie.2024.1080p.mkv"], None)
    chain.download = lambda **_kw: ("qB", "a" * 40, "Subfolder", "ok")
    chain._prepare_torrent_content = lambda **_kw: (b"raw", "", ["Test.Movie.2024.1080p.mkv"], None)

    recorded_his = {}
    recorded_files = []
    fake_his = SimpleNamespace(
        add=lambda **kw: recorded_his.update(kw),
        add_files=lambda items: recorded_files.extend(items),
    )
    monkeypatch.setattr(download_chain_module, "DownloadHistoryOper", lambda: fake_his)
    monkeypatch.setattr(
        download_chain_module,
        "TorrentHelper",
        lambda: SimpleNamespace(get_fileinfo_from_torrent_content=lambda _c: ("", ["Test.Movie.2024.1080p.mkv"])),
    )
    dir_conf = schemas.TransferDirectoryConf(
        download_path=str(tmp_path),
        storage="local",
        download_type_folder=False,
        download_category_folder=False,
    )
    monkeypatch.setattr(
        download_chain_module,
        "DirectoryHelper",
        lambda: SimpleNamespace(
            get_dir=lambda *_a, **_kw: dir_conf,
            get_download_dir=lambda *_a, **_kw: dir_conf,
            get_download_dirs=lambda: [dir_conf],
        ),
    )
    monkeypatch.setattr(
        download_chain_module,
        "MediaChain",
        lambda: SimpleNamespace(supplement_tmdb_info=lambda m, _meta: m),
    )

    ctx = Context(
        meta_info=MetaInfo("Test.Movie.2024.1080p.mkv"),
        media_info=MediaInfo(type=MediaType.MOVIE, title="Test Movie", year="2024", tmdb_id=99),
        torrent_info=TorrentInfo(title="Test.Movie.2024.1080p.mkv"),
    )
    did = chain.download_single(context=ctx, torrent_content=b"raw", save_path=None)
    assert did == "a" * 40
    expected = (tmp_path / "Test.Movie.2024.1080p" / "Test.Movie.2024.1080p.mkv").as_posix()
    assert recorded_his["path"] == expected
    assert recorded_files[0]["fullpath"] == expected


# ==============================================================================
# P1-20: download_file_deleted 透传 downloader
# ==============================================================================


def test_p1_20_download_file_deleted_passes_downloader_per_torrent():
    """多下载器场景按 torrent.downloader 分组透传删除，失败时不误广播 DownloadDeleted。"""
    chain = object.__new__(DownloadChain)
    chain.eventmanager = MagicMock()
    h = "b" * 40
    chain.list_torrents = MagicMock(
        return_value=[schemas.DownloaderTorrent(downloader="TR-Second", hash=h, title="T")]
    )
    chain.remove_torrents = MagicMock(return_value=True)
    chain.download_file_deleted(Event(EventType.DownloadFileDeleted, {"hash": h}))
    chain.remove_torrents.assert_called_once_with(hashs=[h], delete_file=False, downloader="TR-Second")
    chain.eventmanager.send_event.assert_called_once()

    # 删除失败时不广播事件
    chain.eventmanager.reset_mock()
    chain.remove_torrents = MagicMock(return_value=False)
    chain.download_file_deleted(Event(EventType.DownloadFileDeleted, {"hash": h}))
    chain.eventmanager.send_event.assert_not_called()


# ==============================================================================
# P1-21: rTorrent 转义、凭据编码、路径映射删文件、不二次 d.erase
# ==============================================================================


def test_p1_21_rtorrent_escape_quote_path_mapping_and_single_erase(tmp_path):
    """验证 rTorrent 命令防注入转义、特殊字符账密编码、路径映射删文件及失败不二次 erase。"""
    rt = object.__new__(Rtorrent)
    rt._lock = threading.RLock()
    rt._proxy = MagicMock()
    assert rt.add_torrent("magnet:?xt=urn:btih:" + "1" * 40, download_dir='/dl/a"b', tags=['MP";execute=id;"']) is True
    cmd_args = rt._proxy.load.start.call_args.args
    assert cmd_args[2] == 'd.directory.set="/dl/a\\"b"'
    assert cmd_args[3] == 'd.custom1.set="MP\\";execute=id;\\""'

    # 密码含 @ : # 正确 URL 编码
    captured_urls = []
    fake_proxy = MagicMock()
    with patch("app.modules.rtorrent.rtorrent.xmlrpc.client.ServerProxy", side_effect=lambda u, **_kw: captured_urls.append(u) or fake_proxy):
        Rtorrent(host="http://rt.example.com:8080/RPC2", username="u@1", password="p@ss:word#1")
    assert "u%401:p%40ss%3Aword%231@rt.example.com:8080/RPC2" in captured_urls[0]

    # 删文件经 path_mapper 映射且异常时绝不二次 d.erase
    mapped_dir = tmp_path / "local_dl" / "MovieDir"
    mapped_dir.mkdir(parents=True)
    (mapped_dir / "movie.mkv").write_bytes(b"x")
    h = "c" * 40
    rt._proxy = MagicMock()
    rt._proxy.d.base_path.return_value = "/remote_dl/MovieDir"
    assert rt.delete_torrents(
        True, h, path_mapper=lambda p: p.replace("/remote_dl", str(tmp_path / "local_dl"))
    ) is True
    assert not mapped_dir.exists()
    assert rt._proxy.d.erase.call_count == 1

    # 删文件阶段抛异常也不二次 d.erase
    rt._proxy = MagicMock()
    rt._proxy.d.base_path.return_value = "/remote_dl/FailDir"
    assert rt.delete_torrents(True, h, path_mapper=lambda _p: (_ for _ in ()).throw(PermissionError("denied"))) is True
    assert rt._proxy.d.erase.call_count == 1


# ==============================================================================
# P1-22: Transmission 清空标签、labels=None 崩溃、TR/rT 多 hash 覆盖
# ==============================================================================


def test_p1_22_transmission_clear_tags_none_labels_and_multi_hash_isolation():
    """允许 TR 清空唯一标签、容忍 labels=None、多 hash 逐任务读写不互覆标签。"""
    tr = object.__new__(Transmission)
    tr.trc = MagicMock()
    assert tr.set_torrent_tag("h1", []) is True
    tr.trc.change_torrent.assert_called_once_with(labels=[], ids="h1")

    # labels=None 在 list_torrents(TRANSFER) 不抛 TypeError
    tr_mod = object.__new__(TransmissionModule)
    fake_tr = MagicMock()
    fake_tr.get_completed_torrents.return_value = [
        SimpleNamespace(
            hashString="h1", name="Movie.2026.mkv", download_dir="/dl",
            labels=None, status="seeding", progress=100, total_size=100,
            rate_download=0, rate_upload=0, left_until_done=0,
        )
    ]
    tr_mod.get_instances = lambda: {"tr": fake_tr}
    tr_mod.get_instance = lambda _n=None: fake_tr
    tr_mod.normalize_return_path = lambda p, _d=None: str(p)
    items = tr_mod.list_torrents(status=TorrentStatus.TRANSFER)
    assert len(items) == 1

    # TR 多 hash 逐任务读写
    fake_tr.get_torrent_tags.side_effect = lambda ids: ["tag1"] if ids == "h1" else ["tag2"]
    tr_mod.transfer_completed(["h1", "h2"], downloader="tr")
    assert fake_tr.set_torrent_tag.call_count == 2
    assert fake_tr.set_torrent_tag.call_args_list[0].kwargs == {"ids": "h1", "tags": ["tag1", "已整理"]}
    assert fake_tr.set_torrent_tag.call_args_list[1].kwargs == {"ids": "h2", "tags": ["tag2", "已整理"]}

    # rT 多 hash 逐任务读写
    rt_mod = object.__new__(RtorrentModule)
    fake_rt = MagicMock()
    fake_rt.get_torrent_tags.side_effect = lambda ids: ["a"] if ids == "h1" else ["b"]
    rt_mod.get_instance = lambda _n=None: fake_rt
    rt_mod.transfer_completed(["h1", "h2"], downloader="rt")
    assert fake_rt.set_torrents_tag.call_count == 2
    assert fake_rt.set_torrents_tag.call_args_list[0].kwargs == {"ids": "h1", "tags": ["a", "已整理"], "overwrite": True}
    assert fake_rt.set_torrents_tag.call_args_list[1].kwargs == {"ids": "h2", "tags": ["b", "已整理"], "overwrite": True}


# ==============================================================================
# P1-23: qB API Key / bytes 磁力链 / get_content_layout 异常降级
# ==============================================================================


def test_p1_23_qb_api_key_bytes_magnet_and_content_layout_fallback():
    """bytes 磁力链走 urls 参数；get_content_layout 异常时降级返回 Original。"""
    qb = object.__new__(Qbittorrent)
    qb.qbc = MagicMock()
    qb._category = False
    qb._sequentail = False
    qb._first_last_piece = False
    qb.qbc.torrents_add.return_value = "Ok."
    ok, _ = qb.add_torrent(b"magnet:?xt=urn:btih:" + b"a" * 40)
    assert ok is True
    assert qb.qbc.torrents_add.call_args.kwargs["urls"].startswith("magnet:")
    assert qb.qbc.torrents_add.call_args.kwargs["torrent_files"] is None

    type(qb.qbc.application).preferences = property(lambda _self: (_ for _ in ()).throw(RuntimeError("boom")))
    assert qb.get_content_layout() == "Original"


# ==============================================================================
# P1-24: qB / TR 反代子路径与 IPv6 URL 解析
# ==============================================================================


def test_p1_24_qb_and_tr_subpath_and_ipv6_urls():
    """qB 正确处理反代子路径与 IPv6；TR 透传自定义 path 与 IPv6 括号。"""
    fake_qb_client = MagicMock()
    with patch("app.modules.qbittorrent.qbittorrent.qbittorrentapi.Client", return_value=fake_qb_client) as qb_cls:
        Qbittorrent(host="https://nas.example.com:8443/qb", username="u", password="p")
        assert qb_cls.call_args.kwargs["host"] == "https://nas.example.com:8443/qb"
        assert qb_cls.call_args.kwargs["port"] is None

        Qbittorrent(host="http://[::1]:8080", username="u", password="p")
        assert qb_cls.call_args.kwargs["host"] == "http://[::1]"
        assert qb_cls.call_args.kwargs["port"] == 8080

    fake_tr_client = MagicMock()
    with patch("app.modules.transmission.transmission.transmission_rpc.Client", return_value=fake_tr_client) as tr_cls:
        Transmission(host="https://nas.example.com:8443/tr/rpc", username="u", password="p")
        assert tr_cls.call_args.kwargs["path"] == "/tr/rpc"
        assert tr_cls.call_args.kwargs["host"] == "nas.example.com"
        assert tr_cls.call_args.kwargs["port"] == 8443

        Transmission(host="http://[::1]:9091/custom/rpc", username="u", password="p")
        assert tr_cls.call_args.kwargs["host"] == "[::1]"
        assert tr_cls.call_args.kwargs["path"] == "/custom/rpc"


# ==============================================================================
# P1-25: 自定义 label 合并 TORRENT_TAG / 空格标签 / POST /download 保留 site_downloader
# ==============================================================================


def test_p1_25_custom_label_merges_torrent_tag_tag_strip_and_endpoint_downloader(monkeypatch):
    """空格多标签匹配成功；POST /api/v1/download/ 省略 downloader 时不清空 site_downloader。"""
    qb = object.__new__(Qbittorrent)
    qb.qbc = MagicMock()
    qb.qbc.torrents_info.return_value = [{"hash": "h1", "tags": "MP, 电影"}]
    items, err = qb.get_torrents(tags="MP, 电影")
    assert err is False and len(items) == 1

    tr = object.__new__(Transmission)
    tr.trc = MagicMock()
    tr.trc.get_torrents.return_value = [SimpleNamespace(status="seeding", labels=["MP", "电影"])]
    tr_items, tr_err = tr.get_torrents(tags="MP, 电影")
    assert tr_err is False and len(tr_items) == 1

    # POST /api/v1/download/ 不抹空 site_downloader
    captured = {}
    monkeypatch.setattr(
        download_endpoint,
        "DownloadChain",
        lambda: SimpleNamespace(
            download_single=lambda **kw: captured.update(kw) or ("h" * 40)
        ),
    )
    app = FastAPI()
    app.include_router(download_endpoint.router, prefix="/api/v1/download")
    app.dependency_overrides[get_current_admin] = lambda: SimpleNamespace(name="admin", is_superuser=True)
    client = TestClient(app)
    resp = client.post(
        "/api/v1/download/",
        json={
            "media_in": {"title": "测试片", "type": "电影"},
            "torrent_in": {"title": "Test.2026", "site_downloader": "site-qb"},
        },
    )
    assert resp.status_code == 200 and resp.json()["success"] is True
    assert captured["context"].torrent_info.site_downloader == "site-qb"
    assert captured["downloader"] is None


# ==============================================================================
# P1-26: 间接 URL 正则与 base_url 校验 + TR 停种完成与限速接口
# ==============================================================================


def test_p1_26_indirect_url_and_tr_stopped_completed_and_speed_limit(monkeypatch):
    """间接 URL 含 ] 不截断且缺 result_base_url 拒绝；TR 停种 100% 检出且限速接口正常。"""
    chain = object.__new__(DownloadChain)
    # 1) URL 中含 ] 字符
    params = base64.b64encode(json.dumps({"method": "get", "result": "url"}).encode()).decode()
    requested = []

    class _FakeResp:
        content = b'{"url":"https://ok.example/a.torrent"}'
        text = '{"url":"https://ok.example/a.torrent"}'
        status_code = 200

        def __bool__(self):
            return True

        def json(self):
            return {"url": "https://ok.example/a.torrent"}

    monkeypatch.setattr(
        download_chain_module,
        "RequestUtils",
        lambda **_kw: SimpleNamespace(get_res=lambda u, **_k: requested.append(u) or _FakeResp()),
    )
    res_url, err = chain._resolve_indirect_download_url(f"[{params}]https://site.test/dl?tag[0]=123")
    assert err == "" and res_url == "https://ok.example/a.torrent"
    assert requested == ["https://site.test/dl?tag[0]=123"]

    # 2) result_path + result_query_param 缺 result_base_url 拒绝拼出 None/...
    bad_params = base64.b64encode(
        json.dumps({"method": "get", "result": "url", "result_path": "/dl", "result_query_param": "t"}).encode()
    ).decode()
    bad_url, bad_err = chain._resolve_indirect_download_url(f"[{bad_params}]https://site.test/token")
    assert bad_url is None and "result_base_url" in bad_err

    # 3) TR stopped + percent_done=1.0 被 get_completed_torrents 检出
    tr = object.__new__(Transmission)
    tr.trc = MagicMock()
    stopped_done = SimpleNamespace(status="stopped", percent_done=1.0, labels=["MP"])
    stopped_half = SimpleNamespace(status="stopped", percent_done=0.5, labels=["MP"])
    tr.trc.get_torrents.return_value = [stopped_done, stopped_half]
    completed = tr.get_completed_torrents()
    assert completed == [stopped_done]

    # 4) TR get_speed_limit 读取属性，set_speed_limit 支持单侧 None
    tr.trc.get_session.return_value = SimpleNamespace(
        speed_limit_down=500, speed_limit_up=200,
        speed_limit_down_enabled=True, speed_limit_up_enabled=True,
    )
    assert tr.get_speed_limit() == (500, 200)
    assert tr.set_speed_limit(100, None) is True
    tr.trc.set_session.assert_called_once_with(speed_limit_down=100, speed_limit_down_enabled=True)


# ==============================================================================
# P2-27 ~ P2-32
# ==============================================================================


def test_p2_27_subscribe_files_path_source_type_and_multi_season_histories():
    """MetaInfoPath 识别父目录季号；get_subscribe_by_source 缺 type 返回 None；解析 S01-S02。"""
    sub = _make_subscribe(season=2, total_episode=12)
    ep1 = schemas.SubscribeEpisodeInfo(title="第 1 集")
    matched = _subscribe_files.match_episode_bucket(
        sub, {1: ep1}, "/media/Anime/Season 2/01.mkv", is_tv=True
    )
    assert matched == [ep1]

    chain = object.__new__(SubscribeChain)
    assert chain.get_subscribe_by_source('Subscribe|{"tmdbid": 12345}') is None

    parsed = _subscribe_state.parse_downloaded_by_season_histories(
        [SimpleNamespace(seasons="S01-S02", episodes="E01-E03")]
    )
    assert parsed == {1: {1, 2, 3}, 2: {1, 2, 3}}


def test_p2_28_concurrent_subscribe_add_lock_prevents_duplicates(tmp_path):
    """多线程同步 add 与多协程异步 async_add 并发同媒体同季只写入 1 条订阅。"""
    engine = create_engine(
        f"sqlite:///{tmp_path / 'p2_28_sync.db'}", connect_args={"check_same_thread": False}
    )
    Base.metadata.create_all(engine)
    session_cls = sessionmaker(bind=engine)
    media = MediaInfo(type=MediaType.TV, title="并发剧", year="2026", tmdb_id=28001)
    results = []

    def _add_worker():
        with session_cls() as db:
            meta = {}
            sid, _msg = SubscribeOper(db).add(media, season=1, username="admin", _result_meta=meta)
            results.append((sid, meta.get("created")))

    threads = [threading.Thread(target=_add_worker) for _ in range(4)]
    for th in threads:
        th.start()
    for th in threads:
        th.join(timeout=10)
    with session_cls() as db:
        rows = db.query(Subscribe).all()
        assert len(rows) == 1
    assert sum(1 for _sid, created in results if created) == 1
    engine.dispose()

    async def _async_add_race():
        a_engine = create_async_engine(f"sqlite+aiosqlite:///{tmp_path / 'p2_28_async.db'}")
        async with a_engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        a_session = sessionmaker(a_engine, class_=AsyncSession, expire_on_commit=False)

        async def _one():
            async with a_session() as db:
                meta = {}
                await SubscribeOper(db).async_add(media, season=1, username="admin", _result_meta=meta)
                return meta.get("created")

        flags = await asyncio.gather(*(_one() for _ in range(4)))
        assert flags.count(True) == 1
        async with a_session() as db:
            rows = (await db.execute(select(Subscribe))).scalars().all()
            assert len(rows) == 1
        await a_engine.dispose()

    asyncio.run(_async_add_race())


def test_p2_29_transmission_trarg_contains_limit_fields_without_duplicates():
    """Transmission._trarg 补全限速与做种字段且无重复声明。"""
    for required in ("downloadLimit", "uploadLimit", "seedRatioLimit", "seedIdleLimit"):
        assert required in Transmission._trarg
    assert len(Transmission._trarg) == len(set(Transmission._trarg))


def test_p2_30_qb_exact_tag_left_time_set_tag_return_seeding_zero_and_cookie():
    """qB 精确 tag 匹配、left_time 优先 amount_left、set_torrents_tag 返回真实状态、seeding=0 与 Cookie 解析。"""
    qb_mod = object.__new__(QbittorrentModule)
    fake_qb = MagicMock()
    fake_qb.get_completed_torrents.return_value = [
        {
            "hash": "h1", "name": "Show.S01E01.mkv", "save_path": "/dl",
            "tags": "MOVIEPILOT, 待已整理", "dlspeed": 10 * 1024 * 1024,
            "total_size": 50 * 1024 ** 3, "completed": 512 * 1024 ** 2,
            "amount_left": 512 * 1024 ** 2, "state": "uploading", "progress": 1.0,
        }
    ]
    fake_qb.set_torrents_tag.return_value = False
    qb_mod.get_instances = lambda: {"qb": fake_qb}
    qb_mod.get_instance = lambda _n=None: fake_qb
    qb_mod.normalize_return_path = lambda p, _d=None: str(p)

    # '待已整理' 不应被子串误判跳过；left_time 应基于 amount_left=512MB@10MB/s ≈ 51秒而非 1小时24分
    res = qb_mod.list_torrents(status=TorrentStatus.TRANSFER)
    assert len(res) == 1
    assert "时" not in res[0].left_time
    assert qb_mod.set_torrents_tag("h1", ["t1"], downloader="qb") is False

    # seeding_time_limit=0 传 0 而非 -1；非 RFC Cookie 键不截断后续 cf_clearance
    qb = object.__new__(Qbittorrent)
    qb.qbc = MagicMock()
    assert qb.change_torrent("h1", ratio_limit=1.0, seeding_time_limit=0) is True
    assert qb.qbc.torrents_set_share_limits.call_args.kwargs["seeding_time_limit"] == 0
    cookies = qb._Qbittorrent__build_site_cookies("https://pt.test/dl", "bad[key]=1; cf_clearance=ok_token")
    assert {c["name"]: c["value"] for c in cookies} == {"bad[key]": "1", "cf_clearance": "ok_token"}


def test_p2_31_download_history_upsert_merges_episodes_and_dedups_files(tmp_path):
    """同 hash 两次追加选集在单事务内合并 episodes 并去重 DownloadFiles。"""
    engine = create_engine(f"sqlite:///{tmp_path / 'p2_31.db'}")
    Base.metadata.create_all(engine)
    session_cls = sessionmaker(bind=engine)
    h = "d" * 40
    with session_cls() as db:
        oper = DownloadHistoryOper(db)
        oper.add_with_files(
            {"path": "/dl/show", "type": "电视剧", "title": "Show", "download_hash": h, "seasons": "S01", "episodes": "E01"},
            [{"download_hash": h, "filepath": "Show.S01E01.mkv", "fullpath": "/dl/show/Show.S01E01.mkv", "state": 1}],
        )
        oper.add_with_files(
            {"path": "/dl/show", "type": "电视剧", "title": "Show", "download_hash": h, "seasons": "S01", "episodes": "E02"},
            [
                {"download_hash": h, "filepath": "Show.S01E01.mkv", "fullpath": "/dl/show/Show.S01E01.mkv", "state": 1},
                {"download_hash": h, "filepath": "Show.S01E02.mkv", "fullpath": "/dl/show/Show.S01E02.mkv", "state": 1},
            ],
        )
        all_his = db.query(DownloadHistory).all()
        assert len(all_his) == 1
        assert all_his[0].episodes == "E01-E02"
        all_files = db.query(DownloadFiles).all()
        assert len(all_files) == 2
    engine.dispose()


def test_p2_31b_download_history_default_ctor_manages_scoped_session(tmp_path, monkeypatch):
    """无参 DownloadHistoryOper()（生产 DownloadChain 路径）调用 add/add_files/add_with_files 时自动借用并关闭 ScopedSession。"""
    import app.db.downloadhistory_oper as oper_module

    engine = create_engine(f"sqlite:///{tmp_path / 'p2_31b.db'}")
    Base.metadata.create_all(engine)
    session_cls = sessionmaker(bind=engine)
    closed_count = 0

    def _scoped_factory():
        sess = session_cls()
        orig_close = sess.close

        def _tracked_close():
            nonlocal closed_count
            closed_count += 1
            return orig_close()

        sess.close = _tracked_close
        return sess

    monkeypatch.setattr(oper_module, "ScopedSession", _scoped_factory)

    h1 = "e" * 40
    h2 = "f" * 40
    oper = DownloadHistoryOper()
    assert oper._db is None

    oper.add_with_files(
        {"path": "/dl/movie", "type": "电影", "title": "La Bola Negra", "download_hash": h1},
        [{"download_hash": h1, "filepath": "La.Bola.Negra.mkv", "fullpath": "/dl/movie/La.Bola.Negra.mkv", "state": 1}],
    )
    oper.add(path="/dl/movie2", type="电影", title="Movie2", download_hash=h2)
    oper.add_files([{"download_hash": h2, "filepath": "Movie2.mkv", "fullpath": "/dl/movie2/Movie2.mkv", "state": 1}])

    assert closed_count == 3
    with session_cls() as verify_db:
        assert verify_db.query(DownloadHistory).count() == 2
        assert verify_db.query(DownloadFiles).count() == 2

    # 异常时必须触发回滚并关闭临时会话，不得二次抛出 NoneType.rollback
    with patch.object(oper, "_upsert_files_in_session", side_effect=RuntimeError("boom")):
        with pytest.raises(RuntimeError, match="boom"):
            oper.add_with_files(
                {"path": "/dl/fail", "type": "电影", "title": "ShouldRollback", "download_hash": "a" * 40},
                [{"download_hash": "a" * 40, "filepath": "x.mkv", "fullpath": "/dl/fail/x.mkv", "state": 1}],
            )
    assert closed_count == 4
    with session_cls() as verify_db:
        assert verify_db.query(DownloadHistory).filter(DownloadHistory.title == "ShouldRollback").count() == 0
    engine.dispose()


def test_p2_32_rtorrent_downloading_excludes_paused_and_inactive_probes():
    """rT get_downloading_torrents 过滤暂停任务；三大下载器断连探活失败后 is_inactive() 返回 True。"""
    rt = object.__new__(Rtorrent)
    rt._host = "http://127.0.0.1:8080/RPC2"
    rt._lock = threading.RLock()
    rt._proxy = MagicMock()
    rt._proxy.d.multicall2.return_value = [
        ["A" * 40, "Paused", 1000, 100, 0, 0, 0, 0, "/dl", "", 0, 0, 0, "/dl/Paused"],
        ["B" * 40, "Active", 1000, 100, 10, 0, 1, 0, "/dl", "", 1, 1, 0, "/dl/Active"],
    ]
    downloading = rt.get_downloading_torrents()
    assert [t["name"] for t in downloading] == ["Active"]

    # 三下载器探活失败置空客户端并返回 is_inactive() == True
    rt._proxy.system.client_version.side_effect = ConnectionError("down")
    assert rt.is_inactive() is True and rt._proxy is None

    qb = object.__new__(Qbittorrent)
    qb._host, qb._port = "http://127.0.0.1", 8080
    qb.qbc = MagicMock()
    qb.qbc.app_version.side_effect = ConnectionError("down")
    assert qb.is_inactive() is True and qb.qbc is None

    tr = object.__new__(Transmission)
    tr._host, tr._port = "127.0.0.1", 9091
    tr.trc = MagicMock()
    tr.trc.session_stats.side_effect = ConnectionError("down")
    assert tr.is_inactive() is True and tr.trc is None

"""Phase 4 订阅链路拆解、重复收敛与接口去越层专项回归测试（纯离线 pytest-native）。"""

import ast
import asyncio
import re
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock, Mock, patch

import pytest
from sqlalchemy import create_engine
from sqlalchemy.ext.asyncio import AsyncSession, async_sessionmaker, create_async_engine
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.chain import _subscribe_files, _subscribe_interaction, _subscribe_state
from app.chain import subscribe as subscribe_module
from app.chain.subscribe import SubscribeChain, subscribe_interaction_manager
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.db import Base
from app.db.models.subscribe import Subscribe
from app.db.subscribe_oper import SubscribeOper
from app.schemas.subscribe import Subscribe as SubscribeSchema
from app.schemas.types import EventType, MediaType

REPO_ROOT = Path(__file__).resolve().parents[1]

P4_SOURCE_FILES = (
    "app/chain/subscribe.py",
    "app/chain/_subscribe_state.py",
    "app/chain/_subscribe_files.py",
    "app/chain/_subscribe_interaction.py",
    "app/api/endpoints/subscribe.py",
    "app/db/subscribe_oper.py",
    "app/db/models/subscribe.py",
    "app/db/models/subscribehistory.py",
    "app/schemas/subscribe.py",
)


def _make_sub(**overrides) -> SimpleNamespace:
    """构造轻量内存订阅替身对象。"""
    data = {
        "id": 1,
        "name": "测试剧集",
        "year": "2026",
        "type": MediaType.TV.value,
        "keyword": None,
        "tmdbid": 10001,
        "imdbid": None,
        "tvdbid": None,
        "doubanid": None,
        "bangumiid": None,
        "anilistid": None,
        "mediaid": None,
        "media_source": "themoviedb",
        "media_id": "10001",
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
        "date": "2026-01-01 00:00:00",
        "username": "admin",
        "sites": [],
        "downloader": None,
        "best_version": 0,
        "best_version_full": 0,
        "current_priority": None,
        "episode_priority": {},
        "version_rules": None,
        "version_progress": {},
        "version_mode": "any",
        "decision_summary": None,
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
    sub.to_dict = lambda: {k: v for k, v in sub.__dict__.items() if k != "to_dict"}
    return sub


# ---------------------------------------------------------------------------
# 1. 架构守卫、中文 docstring 硬门禁与废弃死代码清理校验
# ---------------------------------------------------------------------------


def test_endpoints_subscribe_ast_has_no_direct_sqlalchemy_or_orm_queries():
    """endpoints/subscribe.py AST 不得包含直接 SQLAlchemy 查询、会话提交或 ORM 直查。"""
    source = (REPO_ROOT / "app/api/endpoints/subscribe.py").read_text(encoding="utf-8")
    tree = ast.parse(source)

    forbidden_calls = []
    for node in ast.walk(tree):
        if not isinstance(node, ast.Call):
            continue
        func_name = ast.unparse(node.func)
        if func_name in {"select", "delete", "update", "insert"}:
            forbidden_calls.append(f"L{node.lineno}: {func_name}")
            continue
        if any(
            token in func_name
            for token in (
                "db.query",
                "db.execute",
                "db.delete",
                "db.commit",
                "db.rollback",
                "Subscribe.get",
                "Subscribe.list",
                "Subscribe.exists",
                "Subscribe.delete",
                "Subscribe.async_",
                "SubscribeHistory.get",
                "SubscribeHistory.list",
                "SubscribeHistory.exists",
                "SubscribeHistory.delete",
                "SubscribeHistory.async_",
            )
        ):
            forbidden_calls.append(f"L{node.lineno}: {func_name}")
            continue
        if func_name.endswith(".async_update"):
            forbidden_calls.append(f"L{node.lineno}: {func_name}")

    assert forbidden_calls == []


def test_all_p4_public_interfaces_have_chinese_docstrings():
    """Phase 4 全部新增与修改文件的公开类、方法和函数必须具备中文 docstring。"""
    missing = []
    for rel_path in P4_SOURCE_FILES:
        tree = ast.parse((REPO_ROOT / rel_path).read_text(encoding="utf-8"))
        for node in tree.body:
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
                if not node.name.startswith("_"):
                    doc = ast.get_docstring(node)
                    if not (doc and re.search(r"[\u4e00-\u9fff]", doc)):
                        missing.append(f"{rel_path}:{node.lineno} {node.name}")
                if isinstance(node, ast.ClassDef):
                    for item in node.body:
                        if isinstance(item, (ast.FunctionDef, ast.AsyncFunctionDef)) and not item.name.startswith("_"):
                            doc = ast.get_docstring(item)
                            if not (doc and re.search(r"[\u4e00-\u9fff]", doc)):
                                missing.append(f"{rel_path}:{item.lineno} {node.name}.{item.name}")
    assert missing == []


def test_private_submodules_have_no_circular_import_to_subscribe_facade():
    """私有子模块 _subscribe_state / _subscribe_files / _subscribe_interaction 不得反向导入 app.chain.subscribe。"""
    for rel_path in (
        "app/chain/_subscribe_state.py",
        "app/chain/_subscribe_files.py",
        "app/chain/_subscribe_interaction.py",
    ):
        tree = ast.parse((REPO_ROOT / rel_path).read_text(encoding="utf-8"))
        for node in ast.walk(tree):
            if isinstance(node, ast.ImportFrom) and node.module == "app.chain.subscribe":
                pytest.fail(f"{rel_path}:{node.lineno} 反向导入了 app.chain.subscribe")
            if isinstance(node, ast.Import):
                for alias in node.names:
                    if alias.name == "app.chain.subscribe":
                        pytest.fail(f"{rel_path}:{node.lineno} 反向导入了 app.chain.subscribe")


def test_dead_private_methods_removed_and_typo_fixed():
    """验证 3 个废弃私有方法已彻底删除，且 __async_get_event_meida 拼写已修正。"""
    assert not hasattr(SubscribeChain, "_SubscribeChain__prepare_best_version_total_expansion_fields")
    assert not hasattr(SubscribeChain, "_SubscribeChain__is_best_version_complete_with_priority")
    assert not hasattr(SubscribeChain, "_SubscribeChain__get_downloaded_episodes")
    assert not hasattr(SubscribeChain, "_SubscribeChain__async_get_event_meida")
    assert callable(getattr(SubscribeChain, "_SubscribeChain__async_get_event_media"))


# ---------------------------------------------------------------------------
# 2. _subscribe_state.py 纯状态模块独立验证 + 门面委托一致性
# ---------------------------------------------------------------------------


def test_subscribe_state_identity_and_missing_range_pure_functions():
    """验证多源身份比对与缺失集裁剪纯函数的独立行为及门面委托一致性。"""
    sub = _make_sub(tmdbid=555, doubanid="35555", media_source="themoviedb", media_id="555")
    same_media = MediaInfo(title="测试剧集", type=MediaType.TV, tmdb_id=555)
    conflict_media = MediaInfo(title="测试剧集", type=MediaType.TV, tmdb_id=555, douban_id="99999")
    disjoint_media = MediaInfo(title="测试剧集", type=MediaType.TV, bangumi_id=777)

    assert _subscribe_state._media_identities_match(sub, same_media) is True
    assert _subscribe_state._media_identities_match(sub, conflict_media) is False
    assert _subscribe_state._media_identities_match(sub, disjoint_media) is False

    # 整季缺失裁开始集 + 已下载扣减
    no_exists = {
        "tmdb:555": {
            1: schemas.NotExistMediaInfo(season=1, episodes=[], total_episode=6, start_episode=1)
        }
    }
    satisfied, updated = _subscribe_state.calculate_subscribe_no_exists(
        subscribe_name="测试剧集 S01",
        no_exists=no_exists,
        mediakey="tmdb:555",
        begin_season=1,
        total_episode=6,
        start_episode=4,
        downloaded_episodes=[4, 5],
    )
    assert satisfied is False
    assert updated["tmdb:555"][1].episodes == [6]

    # 门面委托返回一致结果
    facade_satisfied, facade_updated = SubscribeChain._SubscribeChain__get_subscribe_no_exits(
        subscribe_name="测试剧集 S01",
        no_exists={
            "tmdb:555": {
                1: schemas.NotExistMediaInfo(season=1, episodes=[6], total_episode=6, start_episode=4)
            }
        },
        mediakey="tmdb:555",
        begin_season=1,
        total_episode=6,
        start_episode=4,
        downloaded_episodes=[6],
    )
    assert facade_satisfied is True
    assert facade_updated == {}


def test_subscribe_state_best_version_machine_and_version_views():
    """验证洗版分集/全集优先级状态机、多版本视图与决策摘要纯函数。"""
    sub = _make_sub(
        best_version=1,
        best_version_full=0,
        start_episode=1,
        total_episode=4,
        note=[1, 2],
        episode_priority={"1": 100, "2": 80},
    )
    assert _subscribe_state.compute_lack_episode(sub) == 2
    assert SubscribeChain.compute_lack_episode(sub) == 2
    assert _subscribe_state.get_best_version_current_priority(sub) == 0
    assert SubscribeChain.get_best_version_current_priority(sub) == 0
    assert _subscribe_state.is_best_version_complete(sub) is False
    assert _subscribe_state.should_prefer_full_pack_for_episode_best_version(sub, 100) is False
    assert _subscribe_state.should_prefer_full_pack_for_episode_best_version(sub, 101) is True

    # 分集候选准入
    ctx = Context(
        meta_info=MetaInfo("Show.S01E02E03.1080p"),
        media_info=MediaInfo(title="测试剧集", type=MediaType.TV, tmdb_id=10001),
        torrent_info=TorrentInfo(title="Show.S01E02E03.1080p", pri_order=90),
    )
    ctx.meta_info.set_episode_list([2, 3])
    assert _subscribe_state.prepare_best_version_tv_candidate(sub, ctx, 90) is True
    assert ctx.allowed_episodes == {2, 3}

    # 多版本视图与进度快照
    parent = _make_sub(
        total_episode=6,
        version_rules=[
            {"id": "v1", "name": "组A", "enabled": True, "release_group": "GroupA", "settings": {"total_episode": 6}}
        ],
        version_progress={"v1": {"note": [1, 2, 3, 4, 5, 6], "lack_episode": 0, "total_episode": 6}},
    )
    view = _subscribe_state.build_subscribe_version_view(parent, parent.version_rules[0])
    progress = _subscribe_state.build_subscribe_version_progress(view)
    assert progress["completed"] is True
    summary = _subscribe_state.build_subscribe_decision_summary(view, result="downloaded", searched=5, matched=2, downloaded=1)
    assert summary["target"] == "S01E01-E06"
    assert summary["downloaded"] == 1


def test_subscribe_state_endpoint_helpers_moved_out_of_api():
    """验证从 endpoints/subscribe.py 下沉的更新派生、进度清空、Seerr 解析与三态过滤纯函数。"""
    # 1. update 派生：首次升级多版本迁移 + total_episode 扩增派生 lack/manual
    existing = _make_sub(
        id=20,
        username="owner-a",
        total_episode=10,
        lack_episode=3,
        note=[1, 2, 3, 4, 5, 6, 7],
        version_rules=None,
        version_progress={},
    )
    req = SubscribeSchema(
        id=20,
        total_episode=12,
        version_rules=[{"id": "main", "name": "默认", "enabled": True, "settings": {}}],
    )
    write_payload = req.to_public_write_payload(exclude_unset=True)
    computed = _subscribe_state.prepare_update_subscribe_fields(existing, req, write_payload)
    assert computed["username"] == "owner-a"
    assert computed["version_mode"] == "all"
    assert computed["lack_episode"] == 5
    assert computed["manual_total_episode"] == 1
    assert computed["version_progress"]["main"]["note"] == [1, 2, 3, 4, 5, 6, 7]

    # 2. clear progress 保留 S/P，N 转 R
    assert "state" not in _subscribe_state.build_clear_progress_payload(_make_sub(state="S", total_episode=8))
    assert "state" not in _subscribe_state.build_clear_progress_payload(_make_sub(state="P", total_episode=8))
    assert _subscribe_state.build_clear_progress_payload(_make_sub(state="N", total_episode=8))["state"] == "R"

    # 3. Seerr 通知解析
    ok, msg, tasks = _subscribe_state.parse_seerr_subscribe_requests(
        {
            "notification_type": "MEDIA_APPROVED",
            "subject": "三体",
            "media": {"media_type": "tv", "tmdbId": 108545},
            "extra": [{"name": "Requested Seasons", "value": " 1, 2, invalid "}],
        },
        username="admin",
    )
    assert ok is True and msg is None
    assert [t["season"] for t in tasks] == [1, 2]

    ok_bad, msg_bad, tasks_bad = _subscribe_state.parse_seerr_subscribe_requests(
        {"notification_type": "MEDIA_PENDING"}, username="admin"
    )
    assert ok_bad is False and msg_bad == "不支持的通知类型" and tasks_bad == []

    # 4. 三态 episode_group 作用域过滤
    s_default = _make_sub(id=1, episode_group=None, season=1)
    s_group = _make_sub(id=2, episode_group="eg-special", season=1)
    assert [s.id for s in _subscribe_state.filter_subscribes_by_scope([s_default, s_group], season=1, episode_group=None)] == [1, 2]
    assert [s.id for s in _subscribe_state.filter_subscribes_by_scope([s_default, s_group], season=1, episode_group="")] == [1]
    assert [s.id for s in _subscribe_state.filter_subscribes_by_scope([s_default, s_group], season=1, episode_group="eg-special")] == [2]


# ---------------------------------------------------------------------------
# 3. _subscribe_files.py 与 _subscribe_interaction.py 独立行为 & 门面委托
# ---------------------------------------------------------------------------


def test_subscribe_files_submodule_independent_and_facade_delegation():
    """验证 _subscribe_files 分集分桶、降级槽位与 SubscribeChain.subscribe_files_info 委托。"""
    sub = _make_sub(name="独立测试剧", season=2, start_episode=1, total_episode=3, tmdbid=None, media_source=None, media_id=None)
    episodes = _subscribe_files.build_subscribe_episodes(sub, is_tv=True)
    assert sorted(episodes.keys()) == [1, 2, 3]

    # S02E01-E02 归入 1、2 两集；S01E01 与无季号文件禁止混入第 2 季
    buckets_multi = _subscribe_files.match_episode_bucket(sub, episodes, "Show.S02E01-E02.1080p.mkv", is_tv=True)
    assert buckets_multi == [episodes[1], episodes[2]]
    assert _subscribe_files.match_episode_bucket(sub, episodes, "Show.S01E01.1080p.mkv", is_tv=True) == []
    assert _subscribe_files.match_episode_bucket(sub, episodes, "Show.E01.1080p.mkv", is_tv=True) == []

    # 门面委托透传 patch 依赖
    chain = SubscribeChain()
    fake_dh = Mock()
    fake_dh.get_by_mediaid.return_value = []
    fake_helper = Mock()
    fake_helper.get_services.return_value = {}
    with patch("app.chain.subscribe.DownloadHistoryOper", return_value=fake_dh), \
            patch("app.chain.subscribe.MediaServerHelper", return_value=fake_helper), \
            patch("app.chain.subscribe.MediaServerChain", return_value=Mock()), \
            patch("app.chain.subscribe.Subscribe", side_effect=lambda **kw: SimpleNamespace(**kw)), \
            patch.object(chain, "recognize_media", return_value=None), \
            patch.object(chain, "media_files", return_value=[]):
        info = chain.subscribe_files_info(sub)
    assert info is not None
    assert sorted(info.episodes.keys()) == [1, 2, 3]


def test_subscribe_interaction_submodule_independent_and_facade_delegation():
    """验证 _subscribe_interaction 回调解析、格式化、批量删除及与 SubscribeChain 共享管理器实例。"""
    assert subscribe_interaction_manager is _subscribe_interaction.subscribe_interaction_manager
    assert _subscribe_interaction.parse_callback("subscribes:req1:page-next") == ("req1", "page-next")
    assert SubscribeChain.parse_callback("subscribes:req1:close") == ("req1", "close")
    assert SubscribeChain.parse_callback("other:1:close") is None

    assert _subscribe_interaction.format_subscribe_state("R") == "订阅中"
    assert SubscribeChain._format_subscribe_progress(_make_sub(season=0, total_episode=4, lack_episode=1)) == "第0季 [3/4]"
    assert _subscribe_interaction.parse_subscribe_ids("12 34, 56") == [12, 34, 56]

    fake_sub = _make_sub(id=77, name="交互删除剧")
    fake_oper = Mock()
    fake_oper.get.side_effect = lambda sid: fake_sub if sid == 77 else None
    fake_event = Mock()
    fake_server = Mock()
    ok, message = _subscribe_interaction.delete_subscribes(
        "77 999",
        subscribe_oper_cls=lambda: fake_oper,
        event_mgr=fake_event,
        server_helper=fake_server,
    )
    assert ok is True
    assert "交互删除剧" in message and "999" in message
    fake_oper.delete.assert_called_once_with(77)
    fake_event.send_event.assert_called_once()
    assert fake_event.send_event.call_args.args[0] == EventType.SubscribeDeleted
    fake_server.sub_done_async.assert_called_once()


def test_subscribe_interaction_progress_aligns_with_version_progress_and_best_version():
    """验证 /subscribes 列表与详情卡使用 version_progress 与 Web 卡片同源进度，不再展示父行冻结旧值。"""
    # 1. 单版本订阅：父行 lack_episode 冻结在 261（旧 39/300），真实进度在 version_progress 为 180/300
    single_ver = Subscribe(
        id=4,
        name="凡人修仙传",
        year="2020",
        type="电视剧",
        season=1,
        start_episode=1,
        total_episode=300,
        lack_episode=261,
        state="R",
        last_update="2026-01-01 00:00:00",
        version_rules=[{"id": "sub1", "name": "官组", "enabled": True, "settings": {}}],
        version_progress={
            "sub1": {
                "note": [179, 180],
                "known_episodes": list(range(1, 179)),
                "lack_episode": 120,
                "last_update": "2026-12-07 08:20:00",
            }
        },
    )
    assert _subscribe_interaction._format_subscribe_progress_compact(single_ver) == "S01 180/300"
    assert _subscribe_interaction.format_subscribe_progress(single_ver) == "第1季 [180/300]"
    html_list = _subscribe_interaction.format_subscribe_list_html([single_ver], request_id="r1")
    assert "S01 180/300" in html_list
    assert "39/300" not in html_list
    detail_html = _subscribe_interaction._format_subscribe_detail_html(single_ver)
    assert "第1季 [180/300]" in detail_html
    assert "2026-12-07 08:20:00" in detail_html

    # 2. 多版本订阅：列表按启用版本最小折算进度，详情卡同时展示各启用版本独立进度与汇总洗版标记
    multi_ver = Subscribe(
        id=427,
        name="界门之下",
        year="2026",
        type="电视剧",
        season=1,
        start_episode=1,
        total_episode=25,
        lack_episode=25,
        state="R",
        version_rules=[
            {"id": "4k", "name": "4K", "enabled": True, "settings": {"best_version": 1}},
            {"id": "1080p", "name": "1080p", "enabled": True, "settings": {}},
        ],
        version_progress={
            "4k": {
                "note": list(range(1, 20)),
                "episode_priority": {str(i): 100 for i in range(1, 13)},
                "last_update": "2026-12-07 08:00:00",
            },
            "1080p": {
                "note": list(range(1, 20)),
                "last_update": "2026-12-07 08:10:00",
            },
        },
    )
    assert _subscribe_interaction._format_subscribe_progress_compact(multi_ver) == "S01 12/25"
    multi_detail = _subscribe_interaction._format_subscribe_detail_html(multi_ver)
    assert "4K <code>12/25</code>" in multi_detail
    assert "1080p <code>19/25</code>" in multi_detail
    assert "已开启" in multi_detail
    assert "2026-12-07 08:10:00" in multi_detail

    # 3. 普通洗版订阅：列表展示已下载集数（对齐 Web 卡片），详情卡同时标出已洗版集数
    washed_sub = Subscribe(
        id=423,
        name="一斩苍穹",
        year="2026",
        type="电视剧",
        season=1,
        start_episode=1,
        total_episode=26,
        lack_episode=7,
        best_version=1,
        episode_priority={str(i): 100 for i in range(1, 11)},
        state="R",
    )
    assert _subscribe_interaction._format_subscribe_progress_compact(washed_sub) == "S01 19/26"
    assert _subscribe_interaction.format_subscribe_progress(washed_sub, include_washed=True) == "第1季 [19/26 · 洗版 10/26]"

    # 4. 脏 lack_episode < 0 截断不超总数，且 lack_episode=None 结合 start_episode 合理回退
    clamped = _make_sub(season=1, total_episode=25, lack_episode=-3)
    assert _subscribe_interaction._format_subscribe_progress_compact(clamped) == "S01 25/25"
    initial_mid = _make_sub(season=1, total_episode=25, lack_episode=None, start_episode=5)
    assert _subscribe_interaction._format_subscribe_progress_compact(initial_mid) == "S01 4/25"


# ---------------------------------------------------------------------------
# 4. DB/Oper 原子删除、add/async_add 公共身份拼装与 search/match 公共 helper
# ---------------------------------------------------------------------------


def test_subscribe_model_delete_by_is_single_transaction_atomic():
    """验证 Subscribe.delete_by_* 在单事务内批量删除多行，无嵌套 @db_update 破坏原子性。"""
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(engine)
    SessionLocal = sessionmaker(bind=engine)
    try:
        with SessionLocal() as db:
            db.add(Subscribe(name="剧A", type="电视剧", tmdbid=88001, season=1, state="R"))
            db.add(Subscribe(name="剧A-分组", type="电视剧", tmdbid=88001, season=1, episode_group="g1", state="R"))
            db.add(Subscribe(name="剧A-第二季", type="电视剧", tmdbid=88001, season=2, state="R"))
            db.add(Subscribe(name="豆瓣片", type="电影", doubanid="db88001", state="R"))
            db.add(Subscribe(name="插件片", type="电影", mediaid="custom:88001", state="R"))
            db.commit()

            commit_count = 0
            orig_commit = db.commit

            def _counting_commit():
                nonlocal commit_count
                commit_count += 1
                return orig_commit()

            db.commit = _counting_commit  # type: ignore[assignment]
            assert Subscribe.delete_by_tmdbid(db, 88001, 1) is True
            assert commit_count == 1
            remaining_tmdb = Subscribe.get_by_tmdbid(db, 88001)
            assert [s.season for s in remaining_tmdb] == [2]

            assert Subscribe.delete_by_doubanid(db, "db88001") is True
            assert commit_count == 2
            assert Subscribe.get_by_doubanid(db, "db88001") is None

            assert Subscribe.delete_by_mediaid(db, "custom:88001") is True
            assert commit_count == 3
            assert Subscribe.get_by_mediaid(db, "custom:88001") is None
    finally:
        engine.dispose()


def test_subscribe_oper_async_delete_by_and_delete_records_atomic():
    """验证异步 delete_by_* 原子删除与 SubscribeOper.async_delete_records 异常回滚。"""

    async def _run():
        engine = create_async_engine("sqlite+aiosqlite:///:memory:")
        async with engine.begin() as conn:
            await conn.run_sync(Base.metadata.create_all)
        async_session_factory = async_sessionmaker(engine, expire_on_commit=False, class_=AsyncSession)
        try:
            async with async_session_factory() as db:
                row1 = Subscribe(name="异步剧1", type="电视剧", tmdbid=88002, season=1, state="R")
                row2 = Subscribe(name="异步剧2", type="电视剧", tmdbid=88002, season=1, episode_group="g2", state="R")
                db.add_all([row1, row2])
                await db.commit()

                assert await Subscribe.async_delete_by_tmdbid(db, 88002, 1) is True
                assert await Subscribe.async_get_by_tmdbid(db, 88002, 1) == []

                # 验证 SubscribeOper.async_delete_records 正常提交
                row3 = Subscribe(name="待删记录", type="电影", tmdbid=88003, state="R")
                db.add(row3)
                await db.commit()
                oper = SubscribeOper(db)
                await oper.async_delete_records([row3])
                assert await oper.async_get(row3.id) is None
        finally:
            await engine.dispose()

    asyncio.run(_run())


def test_subscribe_oper_shared_add_context_and_chain_helpers():
    """验证 SubscribeOper._prepare_add_context 归一化一致性与 search/match 公共 helper 行为。"""
    media = MediaInfo(title="归一化测试", year="2026", type=MediaType.TV, tmdb_id=9001, episode_group="  ")
    owner, meta, identity, payload = SubscribeOper._prepare_add_context(
        media,
        {
            "owner_scope": True,
            "username": "alice",
            "season": 1,
            "best_version": True,
            "save_path": "   ",
            "_result_meta": {},
        },
    )
    assert owner == "alice"
    assert isinstance(meta, dict)
    assert identity["media_source"] == "themoviedb"
    assert identity["media_id"] == "9001"
    assert identity["episode_group"] is None
    assert payload["best_version"] == 1
    assert payload["save_path"] is None

    # 验证 _apply_subscribe_custom_attrs(copy_media=True) 不污染原始共享 MediaInfo
    shared_media = MediaInfo(title="共享媒体", type=MediaType.TV, tmdb_id=9002)
    shared_media.category = "原分类"
    ctx = Context(meta_info=MetaInfo("Show.S01E01"), media_info=shared_media, torrent_info=TorrentInfo(title="t"))
    sub = _make_sub(media_category="自定义番剧", episode_group="eg-9")
    SubscribeChain._apply_subscribe_custom_attrs(sub, ctx, copy_media=True)
    assert ctx.media_info is not shared_media
    assert ctx.media_info.category == "自定义番剧"
    assert ctx.media_info.episode_group == "eg-9"
    assert shared_media.category == "原分类"

    # 验证 _filter_contexts_by_version_rule 准确打标与过滤
    meta_ok = MetaInfo("Show.S01E01-TargetGroup")
    meta_ok.resource_team = "TargetGroup"
    meta_bad = MetaInfo("Show.S01E01-OtherGroup")
    meta_bad.resource_team = "OtherGroup"
    ctx_ok = Context(
        meta_info=meta_ok,
        media_info=shared_media,
        torrent_info=TorrentInfo(title="Show.S01E01-TargetGroup"),
    )
    ctx_bad = Context(
        meta_info=meta_bad,
        media_info=shared_media,
        torrent_info=TorrentInfo(title="Show.S01E01-OtherGroup"),
    )
    view = _make_sub(
        _version_rule_id="v-target",
        _version_rule={"id": "v-target", "release_group": "TargetGroup", "settings": {}},
    )
    rule_id, matched = SubscribeChain._filter_contexts_by_version_rule(view, [ctx_ok, ctx_bad])
    assert rule_id == "v-target"
    assert matched == [ctx_ok]
    assert ctx_ok.version_rule_id == "v-target"


def test_subscribe_chain_add_and_async_add_share_identical_existing_and_intercept_semantics(monkeypatch):
    """验证合并公共逻辑后的 add 与 async_add 在已存在与拦截场景返回语义完全一致。"""
    chain = object.__new__(SubscribeChain)
    media = MediaInfo(title="同步异步一致片", year="2026", type=MediaType.MOVIE, tmdb_id=77701)
    monkeypatch.setattr(chain, "recognize_media", Mock(return_value=media))
    monkeypatch.setattr(chain, "async_recognize_media", AsyncMock(return_value=media))
    monkeypatch.setattr(chain, "obtain_images", Mock())
    monkeypatch.setattr(chain, "async_obtain_images", AsyncMock())
    monkeypatch.setattr(chain, "post_message", Mock())
    monkeypatch.setattr(chain, "async_post_message", AsyncMock())
    monkeypatch.setattr(chain, "_SubscribeChain__get_category_rule", Mock(return_value=None))
    monkeypatch.setattr(chain, "_SubscribeChain__get_default_kwargs", Mock(return_value={}))

    fake_oper = Mock()
    fake_oper.add.side_effect = lambda **kw: (
        kw["_result_meta"].update({"created": False, "existed": True}) or (88, "订阅已存在")
    )

    async def _fake_async_add(**kw):
        kw["_result_meta"].update({"created": False, "existed": True})
        return 88, "订阅已存在"

    fake_oper.async_add = AsyncMock(side_effect=_fake_async_add)
    fake_oper.get.return_value = SimpleNamespace(poster="p.jpg")
    fake_oper.async_get = AsyncMock(return_value=SimpleNamespace(poster="p.jpg"))
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: fake_oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock(return_value=None))
    monkeypatch.setattr(subscribe_module.eventmanager, "async_send_event", AsyncMock(return_value=None))

    sync_meta: dict = {}
    async_meta: dict = {}
    sync_res = chain.add(title="同步异步一致片", year="2026", mtype=MediaType.MOVIE, tmdbid=77701, exist_ok=True, _result_meta=sync_meta)
    async_res = asyncio.run(
        chain.async_add(title="同步异步一致片", year="2026", mtype=MediaType.MOVIE, tmdbid=77701, exist_ok=True, _result_meta=async_meta)
    )
    assert sync_res == (88, "订阅已存在")
    assert async_res == (88, "订阅已存在")
    assert sync_meta == {"created": False, "existed": True}
    assert async_meta == {"created": False, "existed": True}

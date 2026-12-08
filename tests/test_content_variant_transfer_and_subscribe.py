"""
内容变体整理覆盖隔离、latest 四元组清理、订阅双保险（选种过滤 + 入库同步隔离）、
Alembic 迁移与 #7755 并发进度安全合并回归测试。
"""

from copy import deepcopy
from pathlib import Path
from threading import RLock
from types import SimpleNamespace
from unittest.mock import Mock

import pytest
import sqlalchemy as sa
from alembic import command
from alembic.config import Config
from alembic.script import ScriptDirectory
from pydantic import ValidationError
from sqlalchemy.orm import sessionmaker

from app import schemas
from app.chain import _subscribe_state
from app.chain import subscribe as subscribe_module
from app.chain.subscribe import SubscribeChain
from app.chain.torrents import slim_mediainfo_for_cache
from app.core.config import settings
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.event import Event
from app.core.meta import variant as variant_module
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.metainfo import MetaInfo, MetaInfoPath, clear_rust_parse_options_cache
from app.helper.message import TemplateHelper
from app.db.models.subscribe import Subscribe
from app.db.models.subscribehistory import SubscribeHistory
from app.db.subscribe_oper import SubscribeOper
from app.modules.filemanager.storages.local import LocalStorage
from app.modules.filemanager.transhandler import TransHandler
from app.schemas import FileItem, NotExistMediaInfo, TransferInfo
from app.schemas.subscribe import Subscribe as SubscribeSchema, SubscribeVersionSettings
from app.schemas.types import EventType, MediaType, SystemConfigKey


def _file_item(path: str, size: int = 1000) -> FileItem:
    p = Path(path)
    return FileItem(
        storage="local",
        path=p.as_posix(),
        type="file",
        name=p.name,
        basename=p.stem,
        extension=p.suffix.lstrip("."),
        size=size,
    )


def _make_subscribe(**overrides):
    values = {
        "id": 1,
        "name": "奔跑吧",
        "year": "2014",
        "type": MediaType.TV.value,
        "tmdbid": 66778,
        "imdbid": None,
        "tvdbid": None,
        "doubanid": None,
        "bangumiid": None,
        "anilistid": None,
        "mediaid": None,
        "media_source": "themoviedb",
        "media_id": "66778",
        "season": 14,
        "state": "R",
        "total_episode": 12,
        "start_episode": 1,
        "lack_episode": 11,
        "note": [1],
        "include": None,
        "exclude": None,
        "include_variants": 0,
        "include_variant_types": [],
        "best_version": 0,
        "best_version_full": 0,
        "skip_library_check": 0,
        "current_priority": None,
        "episode_priority": {},
        "version_rules": None,
        "version_progress": None,
        "episode_group": None,
        "sites": [],
        "filter_groups": [],
        "custom_words": None,
        "keyword": None,
        "search_imdbid": 0,
        "downloader": None,
        "save_path": None,
        "username": "admin",
        "media_category": None,
        "quality": None,
        "resolution": None,
        "effect": None,
        "filter": None,
        "date": None,
    }
    values.update(overrides)
    sub = SimpleNamespace(**values)
    sub.to_dict = lambda: {k: getattr(sub, k) for k in values}
    return sub


# ----------------------------------------------------------------------
# 1. 整理覆盖隔离与 latest 四元组版本清理
# ----------------------------------------------------------------------


def test_latest_version_cleanup_isolates_variants_and_preserves_same_variant_upgrade() -> None:
    """按 (season, episode, part, content_variant) 四元组隔离 latest 旧版清理，同变体正常洗版删旧。"""
    season_dir = "/media/奔跑吧 (2014)/Season 14"
    main_1080 = _file_item(f"{season_dir}/奔跑吧 S14E01 1080p.WEB-DL.x264-ADWeb.mkv")
    main_4k = Path(f"{season_dir}/奔跑吧 S14E01 2160p.WEB-DL.x265-ADWeb.mkv")
    plus_1080 = _file_item(f"{season_dir}/奔跑吧 S14E01 1080p.WEB-DL.x264.Plus-ADWeb.mkv")
    plus_4k = Path(f"{season_dir}/奔跑吧 S14E01 2160p.WEB-DL.x265.Plus-ADWeb.mkv")
    pure_4k = _file_item(f"{season_dir}/奔跑吧 S14E01 2160p.WEB-DL.x265.Pure-ADWeb.mkv")
    extra_4k = _file_item(f"{season_dir}/奔跑吧 S14E01 2160p.WEB-DL.x265.Extra-ADWeb.mkv")
    all_files = [main_1080, _file_item(main_4k.as_posix()), plus_1080, _file_item(plus_4k.as_posix()), pure_4k, extra_4k]

    # 正片 4K 入库：仅删旧正片 1080p，绝不删 Plus / Pure / Extra
    matched_main = TransHandler._iter_matching_version_files(
        all_files, main_4k, MetaInfoPath(main_4k), source_variant=None
    )
    assert [item.name for item in matched_main] == [main_1080.name]

    # Plus 4K 入库：仅删旧 Plus 1080p，绝不删正片、Pure、Extra
    matched_plus = TransHandler._iter_matching_version_files(
        all_files, plus_4k, MetaInfoPath(plus_4k), source_variant="Plus"
    )
    assert [item.name for item in matched_plus] == [plus_1080.name]

    # 模板未含 {{variant}} 时，依赖 source_variant 保护目录中已有正片不被删除
    plus_no_suffix = Path(f"{season_dir}/奔跑吧 S14E01 1080p.WEB-DL.x265-ADWeb.mkv")
    assert (
        TransHandler._iter_matching_version_files(
            [main_1080, _file_item(main_4k.as_posix())],
            plus_no_suffix,
            MetaInfoPath(plus_no_suffix),
            source_variant="Plus",
        )
        == []
    )


@pytest.mark.parametrize("overwrite_mode", ["always", "latest", "size"])
@pytest.mark.parametrize("direction", ["variant_over_main", "variant_over_other_variant"])
def test_cross_variant_same_path_overwrite_is_blocked_with_variant_hint(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    overwrite_mode: str,
    direction: str,
) -> None:
    """模板未含 {{variant}} 导致衍生源撞上同名正片或不同变体时，拦截覆盖并提示加入 {{variant}}。"""
    storage = LocalStorage()
    src_dir = tmp_path / "src"
    lib_dir = tmp_path / "lib"
    src_dir.mkdir()
    lib_dir.mkdir()

    if direction == "variant_over_main":
        src_file = src_dir / "奔跑吧.加更.Keep.Running.S14E01.Plus.2026.2160p.WEB-DL-ADWeb.mkv"
        existing_rel = Path("奔跑吧 (2014)/Season 14/奔跑吧 - S14E01.mkv")
        expected_label = "Plus"
    else:
        src_file = src_dir / "奔跑吧.加更.Keep.Running.S14E01.Plus.2026.2160p.WEB-DL-ADWeb.mkv"
        existing_rel = Path("奔跑吧 (2014)/Season 14/奔跑吧 - S14E01 - Pure.mkv")
        expected_label = "Plus"

    src_file.write_bytes(b"new-content-larger-payload")
    existing_target = lib_dir / existing_rel
    existing_target.parent.mkdir(parents=True, exist_ok=True)
    existing_target.write_bytes(b"old-target")

    handler = TransHandler()
    monkeypatch.setattr(
        handler,
        "get_rename_path",
        staticmethod(lambda *_args, **_kwargs: existing_target),
    )

    in_meta = MetaInfo(src_file.name)
    media = MediaInfo(type=MediaType.TV, title="奔跑吧", year="2014", tmdb_id=66778)
    result = handler.transfer_media(
        fileitem=_file_item(src_file.as_posix(), size=src_file.stat().st_size),
        in_meta=in_meta,
        mediainfo=media,
        target_storage="local",
        target_path=lib_dir,
        transfer_type="copy",
        overwrite_mode=overwrite_mode,
        source_oper=storage,
        target_oper=storage,
        need_notify=True,
    )

    assert result.success is False
    assert "{{variant}}" in (result.message or "")
    assert expected_label in (result.message or "")
    assert existing_target.read_bytes() == b"old-target"


@pytest.mark.parametrize("overwrite_mode", ["always", "latest", "size"])
@pytest.mark.parametrize(
    ("src_name", "target_rel"),
    [
        ("Dark.S01E01.2017.2160p.NF.WEB-DL.H265-FLUX.mkv", "暗黑 (2017)/Season 1/暗黑 - S01E01 - Secrets.mkv"),
        ("Breaking.Bad.S01E01.2008.2160p.BluRay.x265-WiKi.mkv", "绝命毒师 (2008)/Season 1/绝命毒师 - S01E01 - Pilot.mkv"),
    ],
)
def test_perf_e2e_05_main_episode_with_english_title_upgrade_succeeds(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    overwrite_mode: str,
    src_name: str,
    target_rel: str,
) -> None:
    """[P1 PERF-E2E-05] 正片洗版含英文单集名的同名在库文件（如 Secrets/Pilot），三种覆盖模式均正常成功。"""
    storage = LocalStorage()
    src_dir = tmp_path / "src"
    lib_dir = tmp_path / "lib"
    src_dir.mkdir()
    lib_dir.mkdir()

    src_file = src_dir / src_name
    src_file.write_bytes(b"new-2160p-larger-payload")
    existing_target = lib_dir / target_rel
    existing_target.parent.mkdir(parents=True, exist_ok=True)
    existing_target.write_bytes(b"old-1080p")

    handler = TransHandler()
    monkeypatch.setattr(
        handler,
        "get_rename_path",
        staticmethod(lambda *_args, **_kwargs: existing_target),
    )

    in_meta = MetaInfo(src_file.name)
    assert in_meta.content_variant is None
    media = MediaInfo(type=MediaType.TV, title="暗黑", year="2017", tmdb_id=70523)
    result = handler.transfer_media(
        fileitem=_file_item(src_file.as_posix(), size=src_file.stat().st_size),
        in_meta=in_meta,
        mediainfo=media,
        target_storage="local",
        target_path=lib_dir,
        transfer_type="copy",
        overwrite_mode=overwrite_mode,
        source_oper=storage,
        target_oper=storage,
        need_notify=False,
    )

    assert result.success is True
    assert existing_target.read_bytes() == b"new-2160p-larger-payload"


# ----------------------------------------------------------------------
# 2. 订阅内容变体双保险（选种过滤 + 入库同步隔离）
# ----------------------------------------------------------------------


@pytest.mark.parametrize(
    ("sub_kwargs", "variant", "source_title", "expected"),
    [
        # 正片始终放行
        ({"include_variants": 0, "include": None}, None, "Keep.Running.S14E01.2026-ADWeb", True),
        # 默认仅追正片：无 include 拦截衍生
        ({"include_variants": 0, "include": None}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", False),
        ({"include_variants": 0, "include": None}, "Pilot", "Singer.S06E00.2026.2160p-ADWeb", False),
        # 显式开启 include_variants=1 放行全部衍生
        ({"include_variants": 1, "include": None}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", True),
        ({"include_variants": 1, "include": None}, "FriendNight", "Show S01E18 Friend Night 2026 2160p WEB-DL", True),
        # 普通制作组/画质/泛化通配 include 严禁误放行衍生！
        ({"include_variants": 0, "include": "ADWeb"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026.2160p-ADWeb", False),
        ({"include_variants": 0, "include": "2160p|4K"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026.2160p-ADWeb", False),
        ({"include_variants": 0, "include": ".*"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026.2160p-ADWeb", False),
        ({"include_variants": 0, "include": ".+"}, "Extra", "奔跑吧.花絮.S14E01.Extra.2026-ADWeb", False),
        ({"include_variants": 0, "include": r"\w+"}, "Pure", "奔跑吧.纯享.S14E01.Pure.2026-ADWeb", False),
        # 显式命中目标变体（英文标签、边界点、中文衍生词、联合正则）精准放行
        ({"include_variants": 0, "include": "Plus"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", True),
        ({"include_variants": 0, "include": r"\.Plus\."}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", True),
        ({"include_variants": 0, "include": "加更|纯享"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", True),
        ({"include_variants": 0, "include": "Plus.*ADWeb"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", True),
        ({"include_variants": 0, "include": "(?=.*ADWeb)(?=.*加更)"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", True),
        # 变体之间互相隔离：追 Pure 的订阅不收 Plus
        ({"include_variants": 0, "include": "Pure|纯享"}, "Plus", "奔跑吧.加更.S14E01.Plus.2026-ADWeb", False),
        # start_episode=0 显式追 E00 订阅放行 Pilot
        ({"include_variants": 0, "include": None, "start_episode": 0}, "Pilot", "Special.S00E00.1080p.mkv", True),
    ],
)
def test_subscription_allows_content_variant_matrix(
    sub_kwargs: dict,
    variant: str | None,
    source_title: str,
    expected: bool,
) -> None:
    """校验订阅变体放行判定：防 ADWeb/2160p/.* 误触发，支持显式标签与联合条件放行。"""
    sub = _make_subscribe(**sub_kwargs)
    assert (
        _subscribe_state.subscription_allows_content_variant(
            sub,
            content_variant=variant,
            source_title=source_title,
        )
        is expected
    )


def test_subscription_allows_custom_variant_rule_include_token(monkeypatch: pytest.MonkeyPatch) -> None:
    """配置自定义内容变体映射（万事屋 => House）时，订阅 include 写「万事屋」或「House」均可放行。"""
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: ["万事屋 => House"])
    clear_rust_parse_options_cache()
    title = "开始推理吧.万事屋.The.Truth.S03E03.2025.2160p-ADWeb"
    meta = MetaInfo(title)
    assert meta.content_variant == "House"

    assert _subscribe_state.subscription_allows_content_variant(
        _make_subscribe(include="ADWeb"), content_variant=meta.content_variant, source_title=title
    ) is False
    assert _subscribe_state.subscription_allows_content_variant(
        _make_subscribe(include="万事屋"), content_variant=meta.content_variant, source_title=title
    ) is True
    assert _subscribe_state.subscription_allows_content_variant(
        _make_subscribe(include="House"), content_variant=meta.content_variant, source_title=title
    ) is True


@pytest.mark.parametrize(
    ("include_variants", "include_rule", "expected_titles"),
    [
        (0, "ADWeb", ["奔跑吧.Keep.Running.S14E02.2026.2160p.WEB-DL-ADWeb"]),
        (1, "ADWeb", [
            "奔跑吧.Keep.Running.S14E02.2026.2160p.WEB-DL-ADWeb",
            "奔跑吧.加更.Keep.Running.S14E02.Plus.2026.2160p.WEB-DL-ADWeb",
        ]),
        (0, "Plus|加更", ["奔跑吧.加更.Keep.Running.S14E02.Plus.2026.2160p.WEB-DL-ADWeb"]),
    ],
)
def test_subscribe_match_filters_variant_torrents(
    monkeypatch: pytest.MonkeyPatch,
    include_variants: int,
    include_rule: str,
    expected_titles: list[str],
) -> None:
    """验证 SubscribeChain.match() 选种过滤对衍生种子的默认拦截与显式放行。"""
    sub = _make_subscribe(include_variants=include_variants, include=include_rule)
    media = MediaInfo(type=MediaType.TV, title="奔跑吧", year="2014", tmdb_id=66778)
    main_title = "奔跑吧.Keep.Running.S14E02.2026.2160p.WEB-DL-ADWeb"
    plus_title = "奔跑吧.加更.Keep.Running.S14E02.Plus.2026.2160p.WEB-DL-ADWeb"
    contexts = [
        Context(
            meta_info=MetaInfo(main_title),
            media_info=media,
            torrent_info=TorrentInfo(title=main_title, site=1, site_name="TestSite"),
        ),
        Context(
            meta_info=MetaInfo(plus_title),
            media_info=media,
            torrent_info=TorrentInfo(title=plus_title, site=1, site_name="TestSite"),
        ),
    ]

    downloaded_batches: list[list[str]] = []
    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()

    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: SimpleNamespace(get_domains_by_ids=lambda _ids: []))
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: []))
    monkeypatch.setattr(chain, "recognize_media", lambda **_kw: media)
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        lambda **_kw: (
            False,
            {"tmdb:66778": {14: NotExistMediaInfo(season=14, episodes=[2, 3], total_episode=12, start_episode=1)}},
        ),
    )
    monkeypatch.setattr(chain, "_filter_torrents_for_subscribe", lambda **kw: kw["torrent_list"])
    monkeypatch.setattr(
        chain,
        "_download_for_subscribe",
        lambda **kw: (downloaded_batches.append([c.torrent_info.title for c in kw["contexts"]]) or [], kw["no_exists"]),
    )
    monkeypatch.setattr(chain, "_finalize_download_outcome", lambda **_kw: None)
    monkeypatch.setattr(chain, "finish_subscribe_or_not", lambda **_kw: None)

    chain.match({"test.site": contexts})

    assert downloaded_batches == [expected_titles]


def test_subscribe_search_filters_variant_torrents(monkeypatch: pytest.MonkeyPatch) -> None:
    """验证 SubscribeChain.search() 在默认模式下拦截衍生种子、放行正片种子。"""
    sub = _make_subscribe(include_variants=0, include="ADWeb")
    media = MediaInfo(type=MediaType.TV, title="奔跑吧", year="2014", tmdb_id=66778)
    main_title = "奔跑吧.Keep.Running.S14E02.2026.2160p.WEB-DL-ADWeb"
    plus_title = "奔跑吧.加更.Keep.Running.S14E02.Plus.2026.2160p.WEB-DL-ADWeb"
    search_contexts = [
        Context(
            meta_info=MetaInfo(plus_title),
            media_info=media,
            torrent_info=TorrentInfo(title=plus_title, site=1, site_name="TestSite"),
        ),
        Context(
            meta_info=MetaInfo(main_title),
            media_info=media,
            torrent_info=TorrentInfo(title=main_title, site=1, site_name="TestSite"),
        ),
    ]

    downloaded_titles: list[str] = []
    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    oper = Mock()
    oper.get.return_value = sub
    oper.list.return_value = [sub]
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: []))
    monkeypatch.setattr(chain, "recognize_media", lambda **_kw: media)
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        lambda **_kw: (
            False,
            {"tmdb:66778": {14: NotExistMediaInfo(season=14, episodes=[2], total_episode=12, start_episode=1)}},
        ),
    )
    monkeypatch.setattr(
        subscribe_module,
        "SearchChain",
        lambda: SimpleNamespace(process=lambda **_kw: list(search_contexts)),
    )
    monkeypatch.setattr(
        chain,
        "_download_for_subscribe",
        lambda **kw: (downloaded_titles.extend(c.torrent_info.title for c in kw["contexts"]) or [], kw["no_exists"]),
    )
    monkeypatch.setattr(chain, "_finalize_download_outcome", lambda **_kw: None)

    chain.search(sid=sub.id, state="R")

    assert downloaded_titles == [main_title]


def test_check_transfer_complete_isolates_variant_from_main_subscription(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """衍生单期入库不污染正片订阅（含 include='ADWeb'），开启 include_variants 或显式 include 才同步。"""
    main_sub = _make_subscribe(id=10, include_variants=0, include="ADWeb", note=[1], total_episode=3, lack_episode=2)
    all_var_sub = _make_subscribe(id=11, include_variants=1, include=None, note=[1], total_episode=3, lack_episode=2)
    plus_sub = _make_subscribe(id=12, include_variants=0, include="Plus", note=[1], total_episode=3, lack_episode=2)
    subs = {10: main_sub, 11: all_var_sub, 12: plus_sub}

    updated_calls: list[tuple[int, dict]] = []
    oper = Mock()
    oper.list.side_effect = lambda state=None: list(subs.values()) if state == "R,N,P" else []
    oper.get.side_effect = lambda sid: subs.get(sid)
    oper.update.side_effect = lambda sid, data: updated_calls.append((sid, deepcopy(data)))

    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module.eventmanager, "send_event", Mock())

    meta = MetaInfo("奔跑吧.加更.Keep.Running.S14E02.Plus.2026.2160p.WEB-DL-ADWeb.mkv")
    assert meta.content_variant == "Plus"
    event = Event(
        EventType.TransferComplete,
        {
            "mediainfo": MediaInfo(title="奔跑吧", type=MediaType.TV, tmdb_id=66778),
            "meta": meta,
            "transferinfo": TransferInfo(success=True),
        },
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    chain.check_transfer_complete(event)

    assert main_sub.note == [1]
    assert main_sub.lack_episode == 2
    # 双通道隔离：include_variants=1 的伴随衍生入库不扣减正片 note 与 lack_episode
    assert all_var_sub.note == [1]
    assert all_var_sub.lack_episode == 2
    # 纯衍生订阅（include_variants=0 且 include="Plus"）仍正常推进自身进度
    assert plus_sub.note == [1, 2]
    assert plus_sub.lack_episode == 1
    assert [sid for sid, _ in updated_calls] == [12]


# ----------------------------------------------------------------------
# 3. Alembic 迁移与 Schema / SubscribeOper / SubscribeHistory 序列化校验
# ----------------------------------------------------------------------


def test_alembic_single_head_and_include_variants_migration_idempotency(tmp_path: Path) -> None:
    """验证 Alembic 单头线性衔接至最新 head（c6d7e8f9a0b1），且迁移 upgrade/downgrade 均幂等。"""
    cfg = Config()
    cfg.set_main_option("script_location", "database")
    script = ScriptDirectory.from_config(cfg)
    assert script.get_heads() == ["c6d7e8f9a0b1"]

    db_path = tmp_path / "migration_test.db"
    engine = sa.create_engine(f"sqlite:///{db_path}")
    with engine.begin() as conn:
        conn.execute(sa.text("CREATE TABLE subscribe (id INTEGER PRIMARY KEY, name VARCHAR NOT NULL)"))
        conn.execute(sa.text("INSERT INTO subscribe (id, name) VALUES (1, '测试综艺')"))

    # 直接以独立连接运行新迁移 upgrade/重跑幂等/downgrade
    import importlib

    mig = importlib.import_module("database.versions.e2f3a4b5c6d7_add_subscribe_include_variants")
    from alembic.migration import MigrationContext
    from alembic.operations import Operations

    with engine.begin() as conn:
        ctx = MigrationContext.configure(conn)
        with Operations.context(ctx):
            mig.upgrade()
            # 重复执行幂等无异常
            mig.upgrade()
        cols = {col["name"] for col in sa.inspect(conn).get_columns("subscribe")}
        assert "include_variants" in cols
        val = conn.execute(sa.text("SELECT include_variants FROM subscribe WHERE id = 1")).scalar_one()
        assert val == 0

        # 验证 NULL 回填 0
        conn.execute(sa.text("UPDATE subscribe SET include_variants = NULL WHERE id = 1"))
        with Operations.context(ctx):
            mig.upgrade()
        assert conn.execute(sa.text("SELECT include_variants FROM subscribe WHERE id = 1")).scalar_one() == 0

        # 验证 downgrade 与再次 upgrade
        with Operations.context(ctx):
            mig.downgrade()
        cols_after_down = {col["name"] for col in sa.inspect(conn).get_columns("subscribe")}
        assert "include_variants" not in cols_after_down
        with Operations.context(ctx):
            mig.upgrade()
        cols_reup = {col["name"] for col in sa.inspect(conn).get_columns("subscribe")}
        assert "include_variants" in cols_reup


def test_subscribe_schema_oper_and_history_serialization_with_include_variants() -> None:
    """验证 include_variants 仅位于 Subscribe 顶层（不进 SubscribeVersionSettings），且落库/历史归档无报错。"""
    # #227 契约：SubscribeVersionSettings 严格 extra="forbid" 且不含 include_variants
    with pytest.raises(ValidationError):
        SubscribeVersionSettings(include_variants=1)

    sub_schema = SubscribeSchema(name="奔跑吧", type=MediaType.TV.value, include_variants=1)
    assert sub_schema.include_variants == 1
    assert SubscribeSchema(name="奔跑吧", type=MediaType.TV.value).include_variants == 0

    engine = sa.create_engine("sqlite:///:memory:")
    Subscribe.__table__.create(bind=engine)
    SubscribeHistory.__table__.create(bind=engine)
    SessionLocal = sessionmaker(bind=engine)

    with SessionLocal() as db:
        oper = SubscribeOper(db)
        media = MediaInfo(type=MediaType.TV, title="奔跑吧", year="2014", tmdb_id=66778)
        sid, msg = oper.add(media, season=14, include_variants=True)
        assert sid and "成功" in msg
        row = oper.get(sid)
        assert row.include_variants == 1
        assert SubscribeSchema.model_validate(row).include_variants == 1

        # 归档至 SubscribeHistory 不应因 SubscribeHistory 无 include_variants 列而报错
        assert oper.complete(sid, row.to_dict()) is True
        history_row = db.query(SubscribeHistory).first()
        assert history_row is not None
        assert SubscribeSchema.model_validate(history_row).include_variants == 0


# ----------------------------------------------------------------------
# 4. #7755 并发进度安全合并回归测试
# ----------------------------------------------------------------------


def test_7755_download_facts_rebase_preserves_concurrent_note_and_higher_priority(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """#7755：基于旧快照写第 4 集下载事实时，锁内重读最新行并集 note 且优先级单调不降。"""
    stale = _make_subscribe(
        id=201,
        note=[1, 2],
        best_version=1,
        current_priority=85,
        episode_priority={"1": 90, "2": 90},
        total_episode=6,
        lack_episode=4,
    )
    # 模拟并发线程已向 DB 提交第 3 集与更高的第 5 集优先级、以及更高整体优先级
    db_row = deepcopy(stale)
    db_row.note = [1, 2, 3, 5]
    db_row.episode_priority = {"1": 90, "2": 90, "3": 95, "5": 99}
    db_row.current_priority = 95

    oper = Mock()
    oper.get.side_effect = lambda _sid: deepcopy(db_row)

    def _apply_db(_sid, payload):
        for k, v in payload.items():
            setattr(db_row, k, deepcopy(v))

    oper.update.side_effect = _apply_db
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    media = MediaInfo(type=MediaType.TV, title="奔跑吧", tmdb_id=66778)
    d4 = Context(
        meta_info=MetaInfo("奔跑吧.S14E04.2026.2160p"),
        media_info=media,
        torrent_info=TorrentInfo(title="奔跑吧.S14E04", pri_order=100),
    )
    d5 = Context(
        meta_info=MetaInfo("奔跑吧.S14E05.2026.1080p"),
        media_info=media,
        torrent_info=TorrentInfo(title="奔跑吧.S14E05", pri_order=80),
    )

    chain = object.__new__(SubscribeChain)
    result = chain._SubscribeChain__record_subscribe_download_facts(
        subscribe=stale,
        mediainfo=media,
        downloads=[d4, d5],
        persist=True,
    )

    assert result["updated"] is True
    assert db_row.note == [1, 2, 3, 4, 5]
    assert db_row.episode_priority == {"1": 90, "2": 90, "3": 95, "4": 100, "5": 99}
    assert db_row.current_priority == 95
    assert stale.note == [1, 2, 3, 4, 5]
    assert stale.episode_priority == {"1": 90, "2": 90, "3": 95, "4": 100, "5": 99}


def test_7755_progress_refresh_rebase_excludes_concurrently_completed_episodes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """#7755：刷新缺集前若并发线程已补齐最后一集，锁内重算 lack_episode=0 而非旧快照缺集或整季总数。"""
    stale = _make_subscribe(
        id=202,
        note=[1, 2],
        total_episode=3,
        lack_episode=1,
        best_version=0,
    )
    # 锁前另一线程已把第 3 集写入 DB
    db_row = deepcopy(stale)
    db_row.note = [1, 2, 3]
    db_row.lack_episode = 1  # 假设尚未清零，检验本次刷新应清零为 0

    oper = Mock()
    oper.get.side_effect = lambda _sid: deepcopy(db_row)

    def _apply_db(_sid, payload):
        for k, v in payload.items():
            setattr(db_row, k, deepcopy(v))

    oper.update.side_effect = _apply_db
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    # 旧 no_exists 仍认为第 3 集缺失
    stale_no_exists = {
        "tmdb:66778": {
            14: NotExistMediaInfo(season=14, episodes=[3], total_episode=3, start_episode=1)
        }
    }
    chain = object.__new__(SubscribeChain)
    summary = chain._SubscribeChain__refresh_subscribe_progress_with_no_exists(
        subscribe=stale,
        no_exists=stale_no_exists,
        touch_last_update=False,
        scene="download",
        persist=True,
    )

    assert summary["updated"] is True
    assert db_row.lack_episode == 0
    assert stale.lack_episode == 0


def test_7755_backfill_rebase_preserves_concurrent_episodes_and_priorities(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """#7755：backfill_existing_episodes 锁内合并最新行，不丢失并发写入的集号与高优先级。"""
    stale = _make_subscribe(
        id=203,
        note=[1],
        best_version=1,
        total_episode=4,
        lack_episode=3,
        episode_priority={"1": 80},
    )
    db_row = deepcopy(stale)
    db_row.note = [1, 2]
    db_row.episode_priority = {"1": 80, "2": 100}

    oper = Mock()
    oper.get.side_effect = lambda _sid: deepcopy(db_row)

    def _apply_db(_sid, payload):
        for k, v in payload.items():
            setattr(db_row, k, deepcopy(v))

    oper.update.side_effect = _apply_db
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)

    chain = object.__new__(SubscribeChain)
    summary = chain.backfill_existing_episodes(stale, [2, 3], priority=85)

    assert summary["updated"] is True
    assert db_row.note == [1, 2, 3]
    # 第 2 集已有更高优先级 100，不被 85 降级；第 3 集写入 85
    assert db_row.episode_priority == {"1": 80, "2": 100, "3": 85}


# ----------------------------------------------------------------------
# 5. Phase 3 全站 P0/P1 修复与 PERF-E2E-01/10bit 去重回归测试
# ----------------------------------------------------------------------


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_perf_e2e_01_latest_preserves_renamed_slot_and_custom_variants(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    rust_enabled: bool,
) -> None:
    """[P0 PERF-E2E-01] latest 入库 2160p 正片时只删 1080p 正片，绝不误删已重命名的槽位与自定义变体。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: ["万事屋 => House"])
    clear_rust_parse_options_cache()

    season_dir = tmp_path / "我家那闺女 (2019)" / "Season 5"
    season_dir.mkdir(parents=True)

    old_main = season_dir / "我家那闺女 - S05E01 - 1080p.mkv"
    friend_night = season_dir / "我家那闺女 - S05E01 - FriendNight - 2160p.mkv"
    airport = season_dir / "我家那闺女 - S05E01 - Airport - 2160p.mkv"
    custom_house = season_dir / "我家那闺女 - S05E01 - House - 2160p.mkv"
    num_100 = season_dir / "声生不息 - S05E01 - 100 - 2160p.mkv"
    for fp in (old_main, friend_night, airport, custom_house, num_100):
        fp.write_bytes(b"data")

    assert MetaInfoPath(friend_night).content_variant == "FriendNight"
    assert MetaInfoPath(airport).content_variant == "Airport"
    assert MetaInfoPath(custom_house).content_variant == "House"
    assert MetaInfoPath(num_100).content_variant == "100"
    assert MetaInfoPath(old_main).content_variant is None

    new_main_path = season_dir / "我家那闺女 - S05E01 - 2160p.mkv"
    all_files = [_file_item(p.as_posix()) for p in (old_main, friend_night, airport, custom_house, num_100)]
    matched_main = TransHandler._iter_matching_version_files(
        all_files,
        new_main_path,
        MetaInfoPath(new_main_path),
        source_variant=None,
    )
    assert [item.name for item in matched_main] == ["我家那闺女 - S05E01 - 1080p.mkv"]

    # 同时验证已重命名的 FriendNight 路径传入订阅入库同步不会被当成正片放行
    sub = _make_subscribe(id=301, name="我家那闺女", season=5, include_variants=0, include=None)
    fn_meta = MetaInfoPath(friend_night)
    assert _subscribe_state.subscription_allows_content_variant(
        sub,
        content_variant=fn_meta.content_variant,
        source_title=friend_night.name,
    ) is False


def test_template_video_codec_and_bit_dedup_without_breaking_meta() -> None:
    """[P1] 同时使用 {{videoCodec}} 与 {{videoBit}} 时模板层去重双 10bit，单用 {{videoCodec}} 保持兼容。"""
    meta = MetaInfo("The 355 2022 BluRay 1080p DTS-HD MA5.1 X265.10bit-BeiTai")
    assert meta.video_encode == "x265 10bit"
    assert meta.video_bit == "10bit"

    ctx = TemplateHelper().builder.build(meta=meta, file_extension=".mkv")
    assert ctx["videoCodec"] == "x265 10bit"
    assert ctx["videoBit"] == "10bit"

    # 同时引用两者时去重
    both_rendered = TemplateHelper.render_with_context("{{name}} - {{videoCodec}} {{videoBit}}", ctx)
    assert both_rendered == "The 355 - x265 10bit"

    rename_path = TransHandler.get_rename_path(
        template_string="{{name}} - {{videoCodec}}.{{videoBit}}{{fileExt}}",
        rename_dict=ctx,
    )
    assert rename_path.name == "The 355 - x265.10bit.mkv"

    # 仅引用 videoCodec 时保留 x265 10bit
    single_rendered = TemplateHelper.render_with_context("{{name}} - {{videoCodec}}", ctx)
    assert single_rendered == "The 355 - x265 10bit"


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_phase3_catalog_p0_p1_recognition_fixes_dual_end(
    monkeypatch: pytest.MonkeyPatch,
    rust_enabled: bool,
) -> None:
    """Phase 3 观众站全量压测 P0/P1 核心识别缺陷双端（Rust & Python）一致性回归矩阵。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: ())
    clear_rust_parse_options_cache()

    # 1. 裸 DISC 释放 Discovery Channel，不污染 part
    disc_meta = MetaInfo("Beat Bobby Flay S45E02 1080p DISC WEB-DL AAC 2.0 H.264-RAWR", custom_words=["#"])
    assert disc_meta.part is None
    assert disc_meta.web_source == "Discovery Channel"
    assert disc_meta.resource_team == "RAWR"

    # 2. is_anime() 不劫持标准 SxxExx 美剧单集名中的 " - 8 "
    chosen = MetaInfo(
        "The Chosen S06E06E07 00am - 8 30am 2160p AMZN WEB-DL DDP 5.1 H.265-FLUX",
        custom_words=["#"],
    )
    assert chosen.type == MediaType.TV
    assert chosen.begin_season == 6
    assert chosen.begin_episode == 6
    assert chosen.end_episode == 7
    assert chosen.web_source == "Amazon"
    assert chosen.audio_encode == "DDP 5.1"

    # 3. 电影副标题「星球大战第四集：新希望」不转 TV
    sw = MetaInfo(
        "Star Wars 1977 2160p DSNP WEB-DL DDP 5.1 Atmos H.265-FLUX",
        subtitle="星球大战 / 星球大战第四集：新希望 / Star Wars",
        custom_words=["#"],
    )
    assert sw.type != MediaType.TV
    assert sw.begin_episode is None

    # 4. 日版 BD Vol.1-9 Fin 不误判为 E01-E09
    bd_vol = MetaInfo(
        "Re Zero S01 2016 1080p BluRay AVC FLAC-U2",
        subtitle="从零开始的异世界生活 第一季 | Vol.1-9 Fin + CDx2",
        custom_words=["#"],
    )
    assert bd_vol.begin_season == 1
    assert bd_vol.begin_episode is None
    assert bd_vol.resource_team == "U2"

    # 5. 全季包星号备注 *第25集为1080p* 不劫持全103期
    pack_note = MetaInfo(
        "Only You S2025 2010 2160p WEB-DL H265 AAC-ADWeb",
        subtitle="非你莫属 2025年度 全103期 *第25集为1080p* *酷喵TV*",
        custom_words=["#"],
    )
    assert pack_note.begin_season == 2025
    assert pack_note.begin_episode is None
    assert pack_note.total_episode == 103

    # 6. 音轨/技术区裸数字不猜集 + DDP 5.1H.264 拆离
    la_bola = MetaInfo("La bola negra 2026 1080p WEB-DL x26 DD+ 5.14-BAPTISTERIO", custom_words=["#"])
    assert la_bola.type != MediaType.TV
    assert la_bola.begin_episode is None

    devils = MetaInfo("The Devils Plan S01 1080p NF WEB-DL DDP 5.1H.264-MARK", custom_words=["#"])
    assert devils.begin_season == 1
    assert devils.begin_episode is None
    assert devils.video_encode == "H264"
    assert devils.audio_encode == "DDP 5.1"

    # 7. 4 位年度季号紧贴变体词 + end_episode 不误吞无连接符数字与跨词数字
    h6 = MetaInfo("H!6 S2026E37Planning 2026 2160p WEB-DL H265 AAC-ADWeb", custom_words=["#"])
    assert h6.begin_season == 2026
    assert h6.begin_episode == 37
    assert h6.content_variant == "Planning"

    inf100 = MetaInfo("Infinity and Beyond S06E01 100 2026 2160p MGTV WEB-DL H264 AAC-ADWeb", custom_words=["#"])
    assert inf100.begin_season == 6
    assert inf100.begin_episode == 1
    assert inf100.end_episode is None
    assert inf100.content_variant == "100"

    voice = MetaInfo("The Voice 2011 S30E12 Live Top 13 1080p AMZN WEB-DL DDP 5.1 H.264-RAWR", custom_words=["#"])
    assert voice.begin_episode == 12
    assert voice.end_episode is None

    rescue = MetaInfo("Mike Judges Beavis and Butt-Head S04E20 Rescue 69-1-1 1080p HULU WEB-DL AAC 2.0 H.264-NTb", custom_words=["#"])
    assert rescue.begin_episode == 20
    assert rescue.end_episode is None

    # 8. 片名不削空（14TH & ZJTV-4K / CCTV-4K）与副标题分类前缀过滤
    m14 = MetaInfo("14TH 2026 1080p NF WEB-DL DDP 5.1 H.264-FLUX", custom_words=["#"])
    assert m14.en_name == "14th"

    zjtv = MetaInfo("ZJTV-4K Irreplaceable 2026 S01 Complete 2160p WEB-DL H265-ADWeb", custom_words=["#"])
    assert zjtv.en_name == "Irreplaceable"
    assert zjtv.resource_pix == "2160p"

    feizhi = MetaInfo(
        "Fei Zhi Bai Ke S01E180 2026 1080p WEB-DL H264 AAC-ADWeb",
        subtitle="[连载] 肥志百科 / Fei Zhi Bai Ke 第180集",
        custom_words=["#"],
    )
    assert feizhi.cn_name == "肥志百科"

    running = MetaInfo(
        "Running Man S01 2020 1080p friDay WEB-DL H264 AAC-DramaS@ADWeb",
        subtitle="韩综 Running Man / 런닝맨 20220123期-20240107期",
        custom_words=["#"],
    )
    assert running.cn_name is None
    assert running.en_name == "Running Man"

    # 9. resource_type 大小写与 UHD BluRay REMUX 规范词序
    assert MetaInfo("Movie 2026 2160p UHD Blu-ray HEVC TrueHD 7.1-WiKi", custom_words=["#"]).resource_type == "UHD BluRay"
    assert MetaInfo("Movie 2026 2160p BluRay Remux UHD HEVC TrueHD 7.1-WiKi", custom_words=["#"]).resource_type == "UHD BluRay REMUX"
    assert MetaInfo("Movie 2026 2160p BluRay UHD Remux HEVC TrueHD 7.1-WiKi", custom_words=["#"]).resource_type == "UHD BluRay REMUX"
    assert MetaInfo("Movie 2026 1080p Bluray x264-WiKi", custom_words=["#"]).resource_type == "BluRay"
    assert MetaInfo("Movie 2026 1080p WEBRip x265-WiKi", custom_words=["#"]).resource_type == "WebRip"
    assert MetaInfo("Movie 2026 1080p web h264-WiKi", custom_words=["#"]).resource_type == "WEB"

    # 10. Season N SxxExx 保留真实季号且剥离尾随 Season + 保护 Cherry Season
    gp = MetaInfo("Good Partner Season 2 S01E05 2026 1080p friDay WEB-DL H264 AAC-DramaS@ADWeb", custom_words=["#"])
    assert gp.begin_season == 2
    assert gp.en_name == "Good Partner"

    wp = MetaInfo("Whenever Possible Season 5 S05E01 2026 1080p WEB-DL H264 AAC-ADWeb", custom_words=["#"])
    assert wp.begin_season == 5
    assert wp.en_name == "Whenever Possible"

    cs = MetaInfo("Cherry Season S01 2014 2160p 60fps WEB-DL H265 AAC-XXX", custom_words=["#"])
    assert cs.en_name == "Cherry Season"

    # 11. Episode II-VI 罗马数字不蒸发 & 4K Remastered 1080p 不误判 4K
    sw6 = MetaInfo("Star Wars: Episode VI - Return of the Jedi 1983 1080p BluRay x264-WiKi", custom_words=["#"])
    assert "Vi" in (sw6.en_name or "")

    rem = MetaInfo("A Better Tomorrow 1986 4K Remastered 1080p Blu-ray AVC DTS-HD 7.1-HDSky", custom_words=["#"])
    assert rem.resource_pix == "1080p"

    # 12. 音轨、动态范围、制作组与流媒体
    assert MetaInfo("Show S01E01 2026 2160p ATVP WEB-DL DDPA 5.1 H.265-FLUX", custom_words=["#"]).audio_encode == "DDPA 5.1"
    assert MetaInfo("Movie 2024 2160p UHD BluRay HEVC DTS:X 7.1-WiKi", custom_words=["#"]).audio_encode == "DTS:X 7.1"
    assert MetaInfo("Movie 2024 2160p UHD BluRay HEVC DTS-X 7.1-WiKi", custom_words=["#"]).audio_encode == "DTS-X 7.1"
    assert MetaInfo("Roots 1977 1080p Blu-ray AVC DTS-HDMA 2.0-CHDBits", custom_words=["#"]).audio_encode == "DTS-HDMA 2.0"
    assert MetaInfo("Movie 2024 1080p Blu-ray AVC DTS-HDMA5.1-CHDBits", custom_words=["#"]).audio_encode == "DTS-HDMA 5.1"
    assert MetaInfo("Movie 1970 1080p BluRay AVC PCM 1.0-WiKi", custom_words=["#"]).audio_encode == "PCM 1.0"
    assert MetaInfo("Movie 2026 1080p HDTV H264 MP2 2.0-OurTV", custom_words=["#"]).audio_encode == "MP2 2.0"
    assert MetaInfo("Movie 2026 2160p WEB-DL DVHDR10+ H265-ADWeb", custom_words=["#"]).resource_effect == "HDR10+ DV"
    assert MetaInfo("Movie 2026 1080p BluRay 2D+3D AVC-WiKi", custom_words=["#"]).resource_effect == "3D"
    assert MetaInfo("Show S01E01 2026 1080p ATV WEB-DL H264-playWEB", custom_words=["#"]).web_source == "Apple TV"
    assert MetaInfo("Show S01E01 2026 1080p JHS WEB-DL H264-VARYG", custom_words=["#"]).web_source == "JioHotstar"
    assert MetaInfo("Show S01E01 2026 1080p KCW WEB-DL H264-EDITH", custom_words=["#"]).web_source == "Kocowa"
    assert ReleaseGroupsMatcher.original_at_group("Movie 1986 1080p BluRay-blucook#1117@CHDBits", "CHDBits") == "blucook#1117@CHDBits"
    assert ReleaseGroupsMatcher.original_at_group("Anime 2026 1080p BluRay-7³ACG@OurBits", "OurBits") == "7³ACG@OurBits"

    # 13. PERF-E2E-05 已重命名中文剧名 + 单英文词单集名不误判变体（Rust & Python 双端一致）
    for normal_ep_path in (
        "/media/暗黑 (2017)/Season 1/暗黑 - S01E01 - Secrets.mkv",
        "/media/绝命毒师 (2008)/Season 5/绝命毒师 - S05E14 - Ozymandias.mkv",
        "/media/绝命毒师 (2008)/Season 3/绝命毒师 - S03E10 - Fly - 1080p.mkv",
        "/media/权力的游戏 (2011)/Season 2/权力的游戏 - S02E09 - Blackwater - 2160p.mkv",
    ):
        assert MetaInfoPath(Path(normal_ep_path)).content_variant is None
    for variant_ep_path, expected_var in (
        ("/media/花儿与少年/Season 8/花儿与少年 - S08E01 - Airport - 2160p.mkv", "Airport"),
        ("/media/不想睡的星期五/Season 1/不想睡的星期五 - S01E01 - FriendNight - 2160p.mkv", "FriendNight"),
        ("/media/声生不息/Season 6/声生不息 - S06E01 - 100 - 2160p.mkv", "100"),
        ("/media/大侦探/Season 10/大侦探 - S10E01 - Airport 2160p MGTV WEB-DL H265 DDP-ADWeb.mkv", "Airport"),
        ("/media/大侦探/Season 10/大侦探 - S10E01 - Airport [2160p] MGTV.WEB-DL.H265.DDP-ADWeb.mkv", "Airport"),
        ("/media/大侦探/Season 10/大侦探 - S10E01 - ShortDrama 2160p MGTV WEB-DL H265 DDP-ADWeb.mkv", "ShortDrama"),
        ("/media/五十公里桃花坞/Season 05/五十公里桃花坞 - S05E01 - [100] 2025 2160p TX WEB-DL H265 DDP-ADWeb.mkv", "100"),
        ("/media/五十公里桃花坞/Season 05/五十公里桃花坞 - S05E01 - [100] [2160p] TX.WEB-DL.H265.DDP-ADWeb.mkv", "100"),
    ):
        assert MetaInfoPath(Path(variant_ep_path)).content_variant == expected_var

    # 14. 整季合集父目录（全18期+加更）不污染正片子文件，纯衍生目录仍正常继承
    assert MetaInfoPath(
        Path("/downloads/现在就出发 S04 全18期+加更 2160p-ADWeb/Natural High S04E01 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb.mkv")
    ).content_variant is None
    assert MetaInfoPath(
        Path("/downloads/现在就出发 S04 全18期+加更 2160p-ADWeb/Natural High S04E01 Plus 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb.mkv")
    ).content_variant == "Plus"
    assert MetaInfoPath(
        Path("/downloads/现在就出发 S04 加更版 全16期 2160p-ADWeb/Natural High S04E01 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb.mkv")
    ).content_variant == "Plus"


# ----------------------------------------------------------------------
# 4. 方案 B：正片主轨 + 衍生伴随轨双通道隔离 & include_variant_types 白名单
# ----------------------------------------------------------------------


def test_include_variant_types_filtering_and_schema_isolation(tmp_path: Path) -> None:
    """验证 include_variant_types 白名单归一化、中英/自由栏目匹配、不泄漏至多版本及迁移幂等。"""
    with pytest.raises(ValidationError):
        SubscribeVersionSettings(include_variant_types=["Plus"])

    schema = SubscribeSchema(
        name="现在就出发",
        type=MediaType.TV.value,
        include_variants=1,
        include_variant_types=["Plus", "Special"],
    )
    assert schema.include_variant_types == ["Plus", "Special"]

    # 白名单为空时全放行；非空时仅放行指定类型（支持中文简称与自由栏目名）
    all_sub = _make_subscribe(include_variants=1, include_variant_types=[])
    filtered_sub = _make_subscribe(include_variants=1, include_variant_types=["Plus", "特辑", "Airport"])
    assert _subscribe_state.subscription_allows_content_variant(
        all_sub, content_variant="Pure", source_title="Natural High S04E20 Pure 2026 2160p-ADWeb"
    ) is True
    assert _subscribe_state.subscription_allows_content_variant(
        filtered_sub, content_variant="Plus", source_title="Natural High S04E01 Plus 2026 2160p-ADWeb"
    ) is True
    assert _subscribe_state.subscription_allows_content_variant(
        filtered_sub, content_variant="Special", source_title="Natural High S04E02 Special 2026 2160p-ADWeb"
    ) is True
    assert _subscribe_state.subscription_allows_content_variant(
        filtered_sub, content_variant="Airport", source_title="Show S10E01 Airport 2025 2160p-ADWeb"
    ) is True
    assert _subscribe_state.subscription_allows_content_variant(
        filtered_sub, content_variant="Pure", source_title="Natural High S04E20 Pure 2026 2160p-ADWeb"
    ) is False

    # 校验 f3a4b5c6d7e8 迁移幂等与 downgrade
    import importlib
    from alembic.migration import MigrationContext
    from alembic.operations import Operations

    db_path = tmp_path / "variant_types_mig.db"
    engine = sa.create_engine(f"sqlite:///{db_path}")
    with engine.begin() as conn:
        conn.execute(sa.text("CREATE TABLE subscribe (id INTEGER PRIMARY KEY, name VARCHAR NOT NULL)"))
        conn.execute(sa.text("INSERT INTO subscribe (id, name) VALUES (1, '现在就出发')"))
        mig = importlib.import_module("database.versions.f3a4b5c6d7e8_add_subscribe_include_variant_types")
        ctx = MigrationContext.configure(conn)
        with Operations.context(ctx):
            mig.upgrade()
            mig.upgrade()
        assert "include_variant_types" in {c["name"] for c in sa.inspect(conn).get_columns("subscribe")}
        with Operations.context(ctx):
            mig.downgrade()
        assert "include_variant_types" not in {c["name"] for c in sa.inspect(conn).get_columns("subscribe")}
        with Operations.context(ctx):
            mig.upgrade()
        assert "include_variant_types" in {c["name"] for c in sa.inspect(conn).get_columns("subscribe")}


def test_dual_track_companion_prevents_episode_swallowing_and_premature_archive(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """
    还原《现在就出发 第四季》实战场景：
    1) 空库缺 [1..37] 时，正片 E01~E02 与同集 Plus/Special/Pilot/Egg 与超范围 Pure E19~E20 全部独立下载、互不吞噬；
    2) Pure E19~E20 绝不扣减正片 lefts，不写入正片 note，不触发提前归档；
    3) 开启 include_variant_types 排除 Pure 后，仅下 Plus/Special/Pilot/Egg；
    4) 第二轮刷新命中本订阅下载历史，衍生 0 重复下载。
    """
    media = MediaInfo(type=MediaType.TV, title="现在就出发", year="2023", tmdb_id=231620)
    raw_torrents = [
        ("Natural High S04E01 2026 1080p TX WEB-DL H265 AAC-ADWeb", 200),
        ("Natural High S04E02 2026 1080p TX WEB-DL H265 AAC-ADWeb", 190),
        ("Natural High S04E01 Plus 2026 1080p TX WEB-DL H265 AAC-ADWeb", 150),
        ("Natural High S04E01 Plus 2026 1080p TX WEB-DL H265 AAC-ADWeb", 80),  # 同槽低做种重复
        ("Natural High S04E02 Special 2026 1080p TX WEB-DL H265 AAC-ADWeb", 120),
        ("Natural High S04E01 Prologue 2026 1080p TX WEB-DL H265 AAC-ADWeb", 110),
        ("Natural High S04E01 Eggs 2026 1080p TX WEB-DL H265 AAC-ADWeb", 100),
        ("Natural High S04E01 Pure 2026 1080p TX WEB-DL H265 AAC-ADWeb", 90),
        ("Natural High S04E19 Pure 2026 1080p TX WEB-DL H265 AAC-ADWeb", 95),
        ("Natural High S04E20 Pure 2026 1080p TX WEB-DL H265 AAC-ADWeb", 92),
    ]

    def _build_contexts() -> list[Context]:
        return [
            Context(
                meta_info=MetaInfo(title),
                media_info=media,
                torrent_info=TorrentInfo(title=title, site=3, site_name="观众", seeders=seeders, pri_order=10),
            )
            for title, seeders in raw_torrents
        ]

    # 场景 A：全收模式（include_variant_types=[]），空库缺 [1, 2, 19, 20]
    sub_all = _make_subscribe(
        id=101,
        name="现在就出发",
        season=4,
        tmdbid=231620,
        media_id="231620",
        include_variants=1,
        include_variant_types=[],
        total_episode=20,
        lack_episode=4,
        note=[],
    )
    main_downloaded: list[str] = []
    variant_downloaded: list[str] = []
    fake_history_rows: list[SimpleNamespace] = []

    def _fake_batch_download(**kw):
        no_ex = deepcopy(kw["no_exists"])
        need_eps = list(no_ex["tmdb:231620"][4].episodes)
        dls = []
        for ctx in kw["contexts"]:
            eps = set(ctx.meta_info.episode_list or [])
            if eps and eps.issubset(set(need_eps)):
                main_downloaded.append(ctx.torrent_info.title)
                dls.append(ctx)
                need_eps = [ep for ep in need_eps if ep not in eps]
        if need_eps:
            no_ex["tmdb:231620"][4].episodes = need_eps
        else:
            no_ex.pop("tmdb:231620", None)
        return dls, no_ex

    def _fake_download_single(ctx, **_kw):
        variant_downloaded.append(ctx.torrent_info.title)
        fake_history_rows.append(
            SimpleNamespace(
                subscribe_id=sub_all.id,
                type=MediaType.TV.value,
                tmdbid=231620,
                media_source="themoviedb",
                media_id="231620",
                seasons="S04",
                episodes=",".join(f"E{ep:02d}" for ep in (ctx.meta_info.episode_list or [])),
                torrent_name=ctx.torrent_info.title,
                torrent_description="",
            )
        )
        return f"hash-{len(variant_downloaded)}"

    monkeypatch.setattr(
        subscribe_module,
        "DownloadChain",
        lambda: SimpleNamespace(batch_download=_fake_batch_download, download_single=_fake_download_single),
    )
    monkeypatch.setattr(
        subscribe_module,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(list_by_subscribe=lambda _sid: list(fake_history_rows)),
    )
    monkeypatch.setattr(
        subscribe_module,
        "TransferHistoryOper",
        lambda: SimpleNamespace(get_by=lambda **_kw: []),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    initial_no_exists = {
        "tmdb:231620": {4: NotExistMediaInfo(season=4, episodes=[1, 2, 19, 20], total_episode=20, start_episode=1)}
    }
    downloads, lefts = chain._download_for_subscribe(
        subscribe=sub_all,
        contexts=_build_contexts(),
        no_exists=initial_no_exists,
        mediakey="tmdb:231620",
        version_rule_id=None,
        mediainfo=media,
    )

    # 正片下齐 E01~E02，剩余正片缺集仍完整保留 [19, 20]，绝不被 Pure E19/E20 扣光！
    assert len(main_downloaded) == 2
    assert lefts["tmdb:231620"][4].episodes == [19, 20]
    # 7 个独立衍生槽位全部下载（同槽低做种 Plus 自动去重）
    assert len(variant_downloaded) == 7
    assert len(downloads) == 9
    # 仅正片进 main_downloads 过滤结果
    assert [c.torrent_info.title for c in chain._filter_main_downloads(sub_all, downloads)] == main_downloaded

    # 第二轮刷新（模拟 30 分钟后重搜）：历史去重生效，衍生 0 重复下载
    variant_downloaded.clear()
    main_downloaded.clear()
    downloads_round2, lefts_round2 = chain._download_for_subscribe(
        subscribe=sub_all,
        contexts=_build_contexts(),
        no_exists={"tmdb:231620": {4: NotExistMediaInfo(season=4, episodes=[19, 20], total_episode=20, start_episode=1)}},
        mediakey="tmdb:231620",
        version_rule_id=None,
        mediainfo=media,
    )
    assert downloads_round2 == []
    assert variant_downloaded == []
    assert lefts_round2["tmdb:231620"][4].episodes == [19, 20]

    # 场景 B：白名单排除 Pure + 媒体库已有全部正片（exist_flag=True）时，先补拉衍生再归档
    sub_filtered = _make_subscribe(
        id=102,
        name="现在就出发",
        season=4,
        tmdbid=231620,
        media_id="231620",
        include_variants=1,
        include_variant_types=["Plus", "Special", "Pilot", "Egg"],
        total_episode=18,
        lack_episode=0,
        note=list(range(1, 19)),
    )
    fake_history_rows.clear()
    variant_downloaded.clear()
    finished_flags: list[bool] = []
    search_received_no_exists: list[dict] = []

    oper = Mock()
    oper.get.return_value = sub_filtered
    oper.list.return_value = [sub_filtered]
    oper.update.return_value = None
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: []))
    monkeypatch.setattr(chain, "recognize_media", lambda **_kw: media)
    monkeypatch.setattr(chain, "check_and_handle_existing_media", lambda **_kw: (True, {}))
    monkeypatch.setattr(
        subscribe_module,
        "SearchChain",
        lambda: SimpleNamespace(
            process=lambda **kw: (search_received_no_exists.append(deepcopy(kw["no_exists"])) or _build_contexts())
        ),
    )
    monkeypatch.setattr(chain, "finish_subscribe_or_not", lambda **kw: finished_flags.append(bool(not kw.get("lefts"))))

    chain.search(sid=sub_filtered.id, state="R")

    # 搜索阶段放宽为整季，不因正片已满提前退出；精准拉齐 4 个非 Pure 衍生后正常归档
    assert search_received_no_exists[0]["tmdb:231620"][4].episodes == []
    assert len(variant_downloaded) == 4
    assert all("Pure" not in title for title in variant_downloaded)
    assert finished_flags == [True]


def test_subscribe_match_allows_variant_when_main_episode_already_in_library(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """RSS match() 场景：正片 E01~E18 已在库（缺 [19..37]），新发布的 S04E17 Plus 不被正片缺集拦截。"""
    sub = _make_subscribe(
        id=103,
        name="现在就出发",
        season=4,
        tmdbid=231620,
        media_id="231620",
        include="ADWeb",
        include_variants=1,
        include_variant_types=["Plus"],
        total_episode=37,
    )
    media = MediaInfo(type=MediaType.TV, title="现在就出发", year="2023", tmdb_id=231620)
    plus_17 = "Natural High S04E17 Plus 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb"
    pure_20 = "Natural High S04E20 Pure 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb"
    main_17 = "Natural High S04E17 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb"
    contexts = [
        Context(meta_info=MetaInfo(t), media_info=media, torrent_info=TorrentInfo(title=t, site=3, site_name="观众"))
        for t in (plus_17, pure_20, main_17)
    ]

    matched_titles: list[str] = []
    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    oper = Mock()
    oper.list.return_value = [sub]
    oper.get.return_value = sub
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: SimpleNamespace(get_domains_by_ids=lambda _ids: []))
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: []))
    monkeypatch.setattr(chain, "recognize_media", lambda **_kw: media)
    monkeypatch.setattr(
        chain,
        "check_and_handle_existing_media",
        lambda **_kw: (
            False,
            {"tmdb:231620": {4: NotExistMediaInfo(season=4, episodes=list(range(19, 38)), total_episode=37, start_episode=19)}},
        ),
    )
    monkeypatch.setattr(chain, "_filter_torrents_for_subscribe", lambda **kw: kw["torrent_list"])
    monkeypatch.setattr(
        chain,
        "_download_for_subscribe",
        lambda **kw: (matched_titles.extend(c.torrent_info.title for c in kw["contexts"]) or [], kw["no_exists"]),
    )
    monkeypatch.setattr(chain, "_finalize_download_outcome", lambda **_kw: None)
    monkeypatch.setattr(chain, "finish_subscribe_or_not", lambda **_kw: None)

    chain.match({"audiences.me": contexts})

    # 已有正片 E17 被正片缺集过滤，Pure E20 被白名单过滤，唯有 E17 Plus 穿过拦截成功命中！
    assert matched_titles == [plus_17]


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_neo_minimal_default_rename_format_render_roundtrip_and_latest_isolation(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    rust_enabled: bool,
) -> None:
    """验证 Neo 最简默认重命名格式（电影/剧集）满足 AST 安全审计、全媒体库多版本规范、双端 [Variant] 反解析与 latest 隔离。"""
    import re
    from app.api.endpoints.system import _validate_jinja2_template_safety
    from app.core.config import Settings

    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: ())
    clear_rust_parse_options_cache()

    movie_fmt = Settings.model_fields["MOVIE_RENAME_FORMAT"].default
    tv_fmt = Settings.model_fields["TV_RENAME_FORMAT"].default

    # 1. 两个默认模板均通过后端 Jinja2 AST 安全审计，且剧集默认模板开箱包含 {{variant}}
    _validate_jinja2_template_safety(movie_fmt, "电影重命名格式")
    _validate_jinja2_template_safety(tv_fmt, "电视剧重命名格式")
    assert any(
        re.search(r"\bvariant\b", expr)
        for expr in re.findall(r"\{\{([^}]+)\}\}", tv_fmt)
    )

    # 2. 电影默认模板：2160p 与 1080p 目录和文件名均严格共享 `{tmdb-ID}` 前缀（Emby/Jellyfin 自动合并硬要求）
    movie_media = MediaInfo(type=MediaType.MOVIE, title="流浪地球", year="2019", tmdb_id=535167)
    movie_2160 = TransHandler.get_rename_path(
        template_string=movie_fmt,
        rename_dict=TemplateHelper().builder.build(
            meta=MetaInfo("The.Wandering.Earth.2019.2160p.BluRay.H265-ADWeb"),
            mediainfo=movie_media,
            file_extension=".mkv",
        ),
    )
    movie_1080 = TransHandler.get_rename_path(
        template_string=movie_fmt,
        rename_dict=TemplateHelper().builder.build(
            meta=MetaInfo("The.Wandering.Earth.2019.1080p.BluRay.H264-ADWeb"),
            mediainfo=movie_media,
            file_extension=".mkv",
        ),
    )
    assert movie_2160.as_posix() == "流浪地球 (2019) {tmdb-535167}/流浪地球 (2019) {tmdb-535167} - 2160p.mkv"
    assert movie_1080.as_posix() == "流浪地球 (2019) {tmdb-535167}/流浪地球 (2019) {tmdb-535167} - 1080p.mkv"
    assert movie_2160.name.startswith(f"{movie_2160.parent.name} - ")
    assert movie_1080.name.startswith(f"{movie_1080.parent.name} - ")
    assert str(MetaInfoPath(tmp_path / movie_2160).tmdbid) == "535167"

    # 3. 剧集默认模板：正片、内置衍生（Plus/Special）、自由槽位（Airport/100）、无分辨率、分卷 Part1 渲染与双端反解析
    tv_media = MediaInfo(type=MediaType.TV, title="大侦探", year="2016", tmdb_id=71546)
    cases = [
        ("Who's the Murderer S10E01 2025 2160p MGTV WEB-DL H265 DDP2.0-ADWeb", "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 2160p.mkv", None),
        ("Who's the Murderer S10E01 Plus 2025 2160p MGTV WEB-DL H265 DDP2.0-ADWeb", "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 2160p [Plus].mkv", "Plus"),
        ("Who's the Murderer S10E01 Special 2025 2160p MGTV WEB-DL H265 DDP2.0-ADWeb", "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 2160p [Special].mkv", "Special"),
        ("Who's the Murderer S10E01 Airport 2025 2160p MGTV WEB-DL H265 DDP2.0-ADWeb", "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 2160p [Airport].mkv", "Airport"),
        ("Who's the Murderer S10E01 100 2025 2160p MGTV WEB-DL H265 DDP2.0-ADWeb", "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 2160p [100].mkv", "100"),
    ]
    created_paths: list[Path] = []
    for raw_title, expected_rel, expected_variant in cases:
        rel_path = TransHandler.get_rename_path(
            template_string=tv_fmt,
            rename_dict=TemplateHelper().builder.build(
                meta=MetaInfo(raw_title),
                mediainfo=tv_media,
                file_extension=".mkv",
            ),
        )
        assert rel_path.as_posix() == expected_rel
        abs_path = tmp_path / rel_path
        abs_path.parent.mkdir(parents=True, exist_ok=True)
        abs_path.write_bytes(b"data")
        created_paths.append(abs_path)
        reparsed = MetaInfoPath(abs_path)
        assert str(reparsed.tmdbid) == "71546"
        assert reparsed.begin_season == 10
        assert reparsed.begin_episode == 1
        assert reparsed.end_episode is None
        assert reparsed.content_variant == expected_variant

    # 无分辨率与分卷 -Part1 以及 0day 完整规格预设末尾 `[Variant].MGTV...` 均正确还原
    no_res = tmp_path / "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 [Airport].mkv"
    with_part = tmp_path / "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 2160p [Plus]-Part1.mkv"
    collector_plus = tmp_path / "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - [2160p] [Plus].MGTV.WEB-DL.H265.10bit.DV.DDP.5.1-ADWeb.mkv"
    assert MetaInfoPath(no_res).content_variant == "Airport"
    assert MetaInfoPath(with_part).content_variant == "Plus"
    assert MetaInfoPath(collector_plus).content_variant == "Plus"

    # 防误杀：普通英文词、字幕组名、位深方括号绝不被当成 content_variant
    for safe_name in (
        "绝命毒师 (2008) {tmdb-1396}/Season 01/绝命毒师 - S01E01 - 2160p [Secrets].mkv",
        "某番剧 (2024) {tmdb-99999}/Season 01/某番剧 - S01E01 - 1080p [LoliHouse].mkv",
        "某剧集 (2024) {tmdb-99998}/Season 01/某剧集 - S01E01 - 2160p [10bit].mkv",
    ):
        assert MetaInfoPath(tmp_path / safe_name).content_variant is None

    # 4. latest 洗版隔离：新入库 2160p 正片只清理旧 1080p 正片，绝不误删 [Plus]/[Special]/[Airport]/[100]
    old_main_1080 = tmp_path / "大侦探 (2016) {tmdb-71546}/Season 10/大侦探 - S10E01 - 1080p.mkv"
    old_main_1080.write_bytes(b"old")
    all_items = [_file_item(p.as_posix()) for p in (*created_paths[1:], old_main_1080)]
    new_main_2160 = created_paths[0]
    matched = TransHandler._iter_matching_version_files(
        all_items,
        new_main_2160,
        MetaInfoPath(new_main_2160),
        source_variant=None,
    )
    assert [item.name for item in matched] == ["大侦探 - S10E01 - 1080p.mkv"]


# ----------------------------------------------------------------------
# 6. 实盘综艺订阅链路 P0 / P1 / P2 回归测试（#267）
# ----------------------------------------------------------------------


def test_subscribe_match_preserves_mediainfo_names_for_alias_and_english_variety(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """
    [P0] RSS match() 匹配阶段必须完整保留 mediainfo.names 供 TorrentHelper.match_torrent 复核：
    1) 无副标题纯英文发布名综艺与中文别名综艺均 100% 命中，异作 0 误匹配；
    2) 重字段（tmdb_info/seasons/actors/episode_groups）仍被裁剪且不原地修改原 MediaInfo；
    3) 磁盘缓存落盘路径 slim_mediainfo_for_cache 默认清空 names，预识别缓存回写不膨胀。
    """
    keep_running_media = MediaInfo(
        type=MediaType.TV,
        title="奔跑吧·特别篇",
        original_title="奔跑吧·特别篇",
        year="2020",
        tmdb_id=239870,
        names=["Keep Running Special", "奔跑吧特别季"],
        season_years={7: "2025"},
        seasons={7: [1, 2, 3]},
        actors=[{"name": "Heavy Actor"}],
        directors=[{"name": "Heavy Director"}],
        episode_groups=[{"id": "grp1"}],
    )
    keep_running_media.tmdb_info = {"id": 239870, "overview": "heavy payload"}
    detective_media = MediaInfo(
        type=MediaType.TV,
        title="明星大侦探",
        original_title="明星大侦探",
        year="2016",
        tmdb_id=74561,
        names=["大侦探", "Who's the Murderer", "Who Is The Murderer"],
        season_years={10: "2025"},
        seasons={10: [1, 2]},
    )
    detective_media.tmdb_info = {"id": 74561}

    # 1. 瘦身副本行为校验：match 保留 names 浅拷贝；cache 落盘默认清空 names
    slim_for_match = _subscribe_state._slim_mediainfo_for_match(keep_running_media)
    assert slim_for_match is not keep_running_media
    assert slim_for_match.names == ["Keep Running Special", "奔跑吧特别季"]
    assert slim_for_match.names is not keep_running_media.names
    assert slim_for_match.seasons == {}
    assert slim_for_match.actors == []
    assert slim_for_match.directors == []
    assert slim_for_match.episode_groups == []
    assert slim_for_match.tmdb_info == {}
    # 原对象未被原地修改
    assert keep_running_media.seasons == {7: [1, 2, 3]}
    assert keep_running_media.actors == [{"name": "Heavy Actor"}]

    slim_for_cache = slim_mediainfo_for_cache(keep_running_media)
    assert slim_for_cache.names == []
    assert slim_mediainfo_for_cache(keep_running_media, keep_names=True).names == [
        "Keep Running Special",
        "奔跑吧特别季",
    ]

    # 2. 端到端 SubscribeChain.match() 真实调用 TorrentHelper.match_torrent
    sub_kr = _make_subscribe(
        id=501,
        name="奔跑吧·特别篇",
        year="2020",
        tmdbid=239870,
        media_id="239870",
        season=7,
        total_episode=3,
        lack_episode=3,
        note=[],
    )
    sub_det = _make_subscribe(
        id=502,
        name="明星大侦探",
        year="2016",
        tmdbid=74561,
        media_id="74561",
        season=10,
        total_episode=26,
        lack_episode=26,
        note=[],
    )
    media_by_tmdb = {239870: keep_running_media, 74561: detective_media}

    # 无副标题纯英文发布名、带别名副标题、以及异作混淆种子（全部未预识别出目标 ID）
    kr_no_sub_title = "Keep Running Special S07E03 2025 2160p WEB-DL H265 AAC-ADWeb"
    det_no_sub_title = "Who Is The Murderer S10E01 2025 2160p WEB-DL H265 AAC-ADWeb"
    det_alias_sub_title = "Mystery Show S10E02 2025 2160p WEB-DL H265 AAC-ADWeb"
    unrelated_poirot = "Poirot S10E01 2025 1080p WEB-DL H264-TEST"
    unrelated_rm = "Running Man S07E03 2025 1080p WEB-DL H264-TEST"

    rss_contexts = [
        Context(
            meta_info=MetaInfo(kr_no_sub_title),
            media_info=None,
            torrent_info=TorrentInfo(title=kr_no_sub_title, description="", site=1, site_name="观众"),
            media_recognize_fail_count=3,
        ),
        Context(
            meta_info=MetaInfo(det_no_sub_title),
            media_info=None,
            torrent_info=TorrentInfo(title=det_no_sub_title, description="", site=1, site_name="观众"),
            media_recognize_fail_count=3,
        ),
        Context(
            meta_info=MetaInfo(det_alias_sub_title, subtitle="大侦探 第十季 第2期"),
            media_info=None,
            torrent_info=TorrentInfo(
                title=det_alias_sub_title,
                description="大侦探 第十季 第2期",
                site=1,
                site_name="观众",
            ),
            media_recognize_fail_count=3,
        ),
        Context(
            meta_info=MetaInfo(unrelated_poirot),
            media_info=None,
            torrent_info=TorrentInfo(title=unrelated_poirot, description="", site=1, site_name="观众"),
            media_recognize_fail_count=3,
        ),
        Context(
            meta_info=MetaInfo(unrelated_rm),
            media_info=None,
            torrent_info=TorrentInfo(title=unrelated_rm, description="", site=1, site_name="观众"),
            media_recognize_fail_count=3,
        ),
    ]
    # 再附加一条同季会触发预识别写回缓存的上下文，确认写回缓存时 names 仍被裁剪为空
    re_rec_title = "Some Prerecognized Show S07E01 2025 1080p WEB-DL-TEST"
    re_rec_ctx = Context(
        meta_info=MetaInfo(re_rec_title),
        media_info=None,
        torrent_info=TorrentInfo(title=re_rec_title, description="", site=1, site_name="观众"),
        media_recognize_fail_count=0,
    )
    rss_contexts.append(re_rec_ctx)

    re_rec_media = MediaInfo(
        type=MediaType.TV,
        title="其他剧集",
        year="2025",
        tmdb_id=999999,
        names=["Other Show Alias"],
    )
    cache_written: list[Context] = []

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()
    oper = Mock()
    oper.list.return_value = [sub_kr, sub_det]
    oper.get.side_effect = lambda sid: sub_kr if sid == 501 else sub_det
    monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
    monkeypatch.setattr(subscribe_module, "SiteOper", lambda: SimpleNamespace(get_domains_by_ids=lambda _ids: []))
    monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: SimpleNamespace(get=lambda _k: []))
    monkeypatch.setattr(
        subscribe_module,
        "MediaChain",
        lambda: SimpleNamespace(recognize_by_meta=lambda *_a, **_kw: re_rec_media),
    )
    monkeypatch.setattr(
        subscribe_module,
        "TorrentsChain",
        lambda: SimpleNamespace(
            update_cache_contexts=lambda stype=None, torrents=None: cache_written.extend(
                c for ctxs in (torrents or {}).values() for c in ctxs
            )
        ),
    )
    monkeypatch.setattr(chain, "recognize_media", lambda **kw: deepcopy(media_by_tmdb[kw["tmdbid"]]))

    def _fake_check_existing(**kw):
        sub = kw["subscribe"]
        key = kw["mediakey"]
        return (
            False,
            {
                key: {
                    sub.season: NotExistMediaInfo(
                        season=sub.season,
                        episodes=list(range(1, sub.total_episode + 1)),
                        total_episode=sub.total_episode,
                        start_episode=1,
                    )
                }
            },
        )

    matched_by_sub: dict[int, list[str]] = {}
    monkeypatch.setattr(chain, "check_and_handle_existing_media", _fake_check_existing)
    monkeypatch.setattr(chain, "_filter_torrents_for_subscribe", lambda **kw: kw["torrent_list"])
    monkeypatch.setattr(
        chain,
        "_download_for_subscribe",
        lambda **kw: (
            matched_by_sub.setdefault(kw["subscribe"].id, []).extend(
                c.torrent_info.title for c in kw["contexts"]
            )
            or [],
            kw["no_exists"],
        ),
    )
    monkeypatch.setattr(chain, "_finalize_download_outcome", lambda **_kw: None)
    monkeypatch.setattr(chain, "finish_subscribe_or_not", lambda **_kw: None)

    chain.match({"audiences.me": rss_contexts})

    assert matched_by_sub[501] == [kr_no_sub_title]
    assert matched_by_sub[502] == [det_no_sub_title, det_alias_sub_title]
    # 预识别回写缓存的上下文清空了 names，且不污染源对象
    assert len(cache_written) == 1
    assert cache_written[0].media_info.names == []
    assert re_rec_media.names == ["Other Show Alias"]


def test_best_version_companion_variant_uses_normal_rule_groups_in_search_and_match(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """
    [P1] best_version=1 + include_variants=1 联动下，伴随轨衍生绝不套用 BestVersionFilterRuleGroups：
    1) _resolve_filter_rule_groups 在分集已下集、全季待洗版、全集洗版均对伴随轨回退普通规则组；
    2) 有订阅级 filter_groups 时正片与衍生均遵循订阅级规则组；
    3) search() 与 match() 双通道在 split_best_groups 与全季待洗版下均放行 1080p 衍生且严格拦截 1080p 已下正片。
    """
    fake_cfg = SimpleNamespace(
        get=lambda key: (
            ["普通规则组"]
            if key == SystemConfigKey.SubscribeFilterRuleGroups
            else ["4K洗版组"]
            if key == SystemConfigKey.BestVersionFilterRuleGroups
            else []
        )
    )

    # 1. _resolve_filter_rule_groups 规则解析矩阵
    sub_split = _make_subscribe(
        id=601,
        name="现在就出发",
        season=4,
        tmdbid=231620,
        media_id="231620",
        best_version=1,
        best_version_full=0,
        include_variants=1,
        include_variant_types=[],
        filter_groups=[],
        total_episode=2,
        lack_episode=1,
        note=[1],
        episode_priority={"1": 99},
    )
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_split, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=False
    ) == ["4K洗版组"]
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_split, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=True
    ) == ["普通规则组"]

    sub_all_downloaded = _make_subscribe(
        id=602,
        name="现在就出发",
        season=4,
        tmdbid=231620,
        media_id="231620",
        best_version=1,
        best_version_full=0,
        include_variants=1,
        filter_groups=[],
        total_episode=2,
        lack_episode=0,
        note=[1, 2],
        episode_priority={"1": 99, "2": 99},
    )
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_all_downloaded, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=False
    ) == ["4K洗版组"]
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_all_downloaded, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=True
    ) == ["普通规则组"]

    sub_full_best = _make_subscribe(
        id=603,
        name="现在就出发",
        season=4,
        tmdbid=231620,
        media_id="231620",
        best_version=1,
        best_version_full=1,
        include_variants=1,
        filter_groups=[],
        total_episode=2,
        note=[],
    )
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_full_best, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=False
    ) == ["4K洗版组"]
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_full_best, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=True
    ) == ["普通规则组"]

    sub_custom_group = _make_subscribe(
        id=604,
        best_version=1,
        include_variants=1,
        filter_groups=["订阅专属组"],
        note=[1],
        total_episode=2,
    )
    assert SubscribeChain._resolve_filter_rule_groups(
        sub_custom_group, systemconfig=fake_cfg, candidate_episodes=[1], is_companion_variant=True
    ) == ["订阅专属组"]

    # 模拟规则组过滤：4K洗版组仅收 2160p（pri=100）；普通规则组收 2160p（pri=100）与 1080p（pri=99）
    def _fake_filter_torrents(*, rule_groups=None, torrent_list=None, **_kw):
        groups = list(rule_groups or [])
        out = []
        for t in torrent_list or []:
            item = deepcopy(t)
            is_4k = "2160p" in (item.title or "")
            if groups == ["4K洗版组"]:
                if is_4k:
                    item.pri_order = 100
                    out.append(item)
            elif groups == ["普通规则组"]:
                item.pri_order = 100 if is_4k else 99
                out.append(item)
            else:
                out.append(item)
        return out

    media = MediaInfo(type=MediaType.TV, title="现在就出发", year="2023", tmdb_id=231620)
    e01_main_1080 = "Natural High S04E01 2026 1080p TX WEB-DL H264 AAC-ADWeb"
    e01_main_4k = "Natural High S04E01 2026 2160p TX WEB-DL H265 AAC-ADWeb"
    e01_plus_1080 = "Natural High S04E01 Plus 2026 1080p TX WEB-DL H264 AAC-ADWeb"
    e02_main_1080 = "Natural High S04E02 2026 1080p TX WEB-DL H264 AAC-ADWeb"

    def _make_candidates() -> list[Context]:
        return [
            Context(
                meta_info=MetaInfo(title),
                media_info=media,
                torrent_info=TorrentInfo(title=title, site=3, site_name="观众"),
            )
            for title in (e01_main_1080, e01_main_4k, e01_plus_1080, e02_main_1080)
        ]

    # 2. search() 通道：验证 split_best_groups=True 与全季已下待洗版（split_best_groups=False）两种状态
    for sub_case, expected_titles in (
        (sub_split, [e01_main_4k, e01_plus_1080, e02_main_1080]),
        (sub_all_downloaded, [e01_main_4k, e01_plus_1080]),
    ):
        search_passed_groups: list[list[str]] = []
        downloaded_titles: list[str] = []

        chain = object.__new__(SubscribeChain)
        chain._rlock = RLock()
        oper = Mock()
        oper.get.return_value = sub_case
        oper.list.return_value = [sub_case]
        monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
        monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: fake_cfg)
        monkeypatch.setattr(chain, "recognize_media", lambda **_kw: media)
        monkeypatch.setattr(
            chain,
            "check_and_handle_existing_media",
            lambda **_kw: (
                False,
                {
                    "tmdb:231620": {
                        4: NotExistMediaInfo(season=4, episodes=[1, 2], total_episode=2, start_episode=1)
                    }
                },
            ),
        )
        monkeypatch.setattr(
            subscribe_module,
            "SearchChain",
            lambda: SimpleNamespace(
                process=lambda **kw: (
                    search_passed_groups.append(list(kw.get("rule_groups") or []))
                    or _make_candidates()
                )
            ),
        )
        monkeypatch.setattr(chain, "_filter_torrents_for_subscribe", _fake_filter_torrents)
        monkeypatch.setattr(
            chain,
            "_download_for_subscribe",
            lambda **kw: (
                downloaded_titles.extend(c.torrent_info.title for c in kw["contexts"]) or [],
                kw["no_exists"],
            ),
        )
        monkeypatch.setattr(chain, "_finalize_download_outcome", lambda **_kw: None)

        chain.search(sid=sub_case.id, state="R")

        # 两种场景搜索阶段均不得一刀切传 4K 洗版组提前杀掉 1080p 衍生
        assert search_passed_groups == [[]]
        assert downloaded_titles == expected_titles

    # 3. match() 通道：验证分集洗版与全季待洗版均放行 1080p 衍生、拦截 1080p 已下正片
    for sub_case, expected_titles in (
        (sub_split, [e01_main_4k, e01_plus_1080, e02_main_1080]),
        (sub_all_downloaded, [e01_main_4k, e01_plus_1080]),
    ):
        matched_titles: list[str] = []
        chain = object.__new__(SubscribeChain)
        chain._rlock = RLock()
        oper = Mock()
        oper.list.return_value = [sub_case]
        oper.get.return_value = sub_case
        monkeypatch.setattr(subscribe_module, "SubscribeOper", lambda: oper)
        monkeypatch.setattr(subscribe_module, "SiteOper", lambda: SimpleNamespace(get_domains_by_ids=lambda _ids: []))
        monkeypatch.setattr(subscribe_module, "SystemConfigOper", lambda: fake_cfg)
        monkeypatch.setattr(chain, "recognize_media", lambda **_kw: media)
        monkeypatch.setattr(
            chain,
            "check_and_handle_existing_media",
            lambda **_kw: (
                False,
                {
                    "tmdb:231620": {
                        4: NotExistMediaInfo(season=4, episodes=[1, 2], total_episode=2, start_episode=1)
                    }
                },
            ),
        )
        monkeypatch.setattr(chain, "_filter_torrents_for_subscribe", _fake_filter_torrents)
        monkeypatch.setattr(
            chain,
            "_download_for_subscribe",
            lambda **kw: (
                matched_titles.extend(c.torrent_info.title for c in kw["contexts"]) or [],
                kw["no_exists"],
            ),
        )
        monkeypatch.setattr(chain, "_finalize_download_outcome", lambda **_kw: None)
        monkeypatch.setattr(chain, "finish_subscribe_or_not", lambda **_kw: None)

        chain.match({"audiences.me": _make_candidates()})

        assert matched_titles == expected_titles


def test_download_variant_companions_dedups_season_pack_and_episodes(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """
    [P2] _download_variant_companions 整季衍生合集包与单期衍生互通去重与排序防双下：
    1) 本轮同时存在同优先级整季纯享包（低做种）与单期纯享（高做种）时，优先下整季包并跳过同变体单期，不同变体不受影响；
    2) 历史已有整季衍生通配键 (season, -1, variant) 时，跳过同季同变体单期/多期衍生；
    3) 本轮存在高优先级单期 + 低优先级整季包时，仅下高优先级单期，避免同轮双倍下载；
    4) 整季包下载失败时安全回退下载单期衍生。
    """
    media = MediaInfo(type=MediaType.TV, title="声生不息", year="2022", tmdb_id=197906)
    sub = _make_subscribe(
        id=701,
        name="声生不息",
        season=6,
        tmdbid=197906,
        media_id="197906",
        include_variants=1,
        include_variant_types=[],
        total_episode=4,
    )

    pack_pure = "Infinity and Beyond Stage Pure Version 2026 S06 Complete 2160p MGTV WEB-DL H265 AAC-ADWeb"
    ep1_pure = "Infinity and Beyond S06E01 Pure 2026 2160p MGTV WEB-DL H265 AAC-ADWeb"
    ep2_pure = "Infinity and Beyond S06E02 Pure 2026 2160p MGTV WEB-DL H265 AAC-ADWeb"
    ep12_pure = "Infinity and Beyond S06E01-E02 Pure 2026 2160p MGTV WEB-DL H265 AAC-ADWeb"
    ep1_plus = "Infinity and Beyond S06E01 Plus 2026 2160p MGTV WEB-DL H265 AAC-ADWeb"
    pack_pure_1080 = "Infinity and Beyond Stage Pure Version 2026 S06 Complete 1080p MGTV WEB-DL H264 AAC-ADWeb"

    pack_meta = MetaInfo(pack_pure)
    assert pack_meta.content_variant == "Pure"
    assert pack_meta.episode_list == []
    assert pack_meta.season_list == [6]

    def _ctx(title: str, *, pri_order: int = 10, seeders: int = 50, size: int = 1000) -> Context:
        return Context(
            meta_info=MetaInfo(title),
            media_info=media,
            torrent_info=TorrentInfo(
                title=title,
                site=3,
                site_name="观众",
                pri_order=pri_order,
                seeders=seeders,
                size=size,
            ),
        )

    history_rows: list[SimpleNamespace] = []
    downloaded_titles: list[str] = []
    fail_titles: set[str] = set()

    def _fake_download_single(ctx, **_kw):
        title = ctx.torrent_info.title
        if title in fail_titles:
            return None
        downloaded_titles.append(title)
        return f"hash-{len(downloaded_titles)}"

    monkeypatch.setattr(
        subscribe_module,
        "DownloadChain",
        lambda: SimpleNamespace(download_single=_fake_download_single),
    )
    monkeypatch.setattr(
        subscribe_module,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(list_by_subscribe=lambda _sid: list(history_rows)),
    )
    monkeypatch.setattr(
        subscribe_module,
        "TransferHistoryOper",
        lambda: SimpleNamespace(get_by=lambda **_kw: []),
    )

    chain = object.__new__(SubscribeChain)
    chain._rlock = RLock()

    # 场景 1：本轮整季包（做种 20）与高做种单期（做种 200/180）并存 -> 仅下整季纯享包 + 异变体 Plus
    res1 = chain._download_variant_companions(
        subscribe=sub,
        contexts=[
            _ctx(ep1_pure, pri_order=10, seeders=200),
            _ctx(ep2_pure, pri_order=10, seeders=180),
            _ctx(pack_pure, pri_order=10, seeders=20, size=50000),
            _ctx(ep1_plus, pri_order=10, seeders=50),
        ],
        mediainfo=media,
    )
    assert [c.torrent_info.title for c in res1] == [pack_pure, ep1_plus]
    assert downloaded_titles == [pack_pure, ep1_plus]

    # 场景 2：历史已有整季纯享包 (6, -1, 'pure') -> 跳过同季同变体单期/多期，放行异变体 Plus
    downloaded_titles.clear()
    history_rows.append(
        SimpleNamespace(
            subscribe_id=sub.id,
            type=MediaType.TV.value,
            tmdbid=197906,
            media_source="themoviedb",
            media_id="197906",
            seasons="S06",
            episodes="",
            torrent_name=pack_pure,
            torrent_description="",
        )
    )
    res2 = chain._download_variant_companions(
        subscribe=sub,
        contexts=[
            _ctx(ep1_pure, pri_order=10, seeders=200),
            _ctx(ep2_pure, pri_order=10, seeders=180),
            _ctx(ep12_pure, pri_order=10, seeders=150),
            _ctx(ep1_plus, pri_order=10, seeders=50),
        ],
        mediainfo=media,
    )
    assert [c.torrent_info.title for c in res2] == [ep1_plus]

    # 场景 3：本轮高优先级单期（4K, pri=100）+ 低优先级整季包（1080p, pri=99）-> 仅下高优单期，不双倍下载整季包
    history_rows.clear()
    downloaded_titles.clear()
    res3 = chain._download_variant_companions(
        subscribe=sub,
        contexts=[
            _ctx(ep1_pure, pri_order=100, seeders=80),
            _ctx(ep2_pure, pri_order=100, seeders=70),
            _ctx(pack_pure_1080, pri_order=99, seeders=300),
        ],
        mediainfo=media,
    )
    assert [c.torrent_info.title for c in res3] == [ep1_pure, ep2_pure]

    # 场景 4：整季包下载失败 -> 安全回退至单期衍生下载
    downloaded_titles.clear()
    fail_titles.add(pack_pure)
    res4 = chain._download_variant_companions(
        subscribe=sub,
        contexts=[
            _ctx(pack_pure, pri_order=10, seeders=20),
            _ctx(ep1_pure, pri_order=10, seeders=200),
            _ctx(ep2_pure, pri_order=10, seeders=180),
        ],
        mediainfo=media,
    )
    assert [c.torrent_info.title for c in res4] == [ep1_pure, ep2_pure]


def test_describe_variant_skip_reason_and_notification_variant_rendering() -> None:
    """校验衍生跳过日志文案精准区分白名单与默认模式，以及通知模板中 {{ variant }} 渲染与转译。"""
    from app.helper.notification_template_editor import transpile_plain_template_to_rich_html

    sub_default = _make_subscribe(include_variants=0, include_variant_types=[])
    sub_whitelist = _make_subscribe(include_variants=1, include_variant_types=["Plus", "Special"])
    assert _subscribe_state.describe_variant_skip_reason(sub_default) == "默认仅追正片"
    assert _subscribe_state.describe_variant_skip_reason(sub_whitelist) == "未命中衍生白名单（Plus/Special）"

    plain_tpl = (
        "{\n"
        "    'title': '{{ title_year }}{% if season_episode %} {{ season_episode }}{% endif %}"
        "{% if variant %} [{{ variant }}]{% endif %} 开始下载',\n"
        "    'text': '站点：{{ site_name }}'\n"
        "}"
    )
    rich_html = transpile_plain_template_to_rich_html(plain_tpl)
    assert "{% if variant %} [{{ variant | e }}]{% endif %}" in rich_html

    media = MediaInfo(type=MediaType.TV, title="现在就出发", year="2023", tmdb_id=231620)
    plus_meta = MetaInfo("Natural High S04E14 Plus 2026 1080p TX WEB-DL H265 AAC-ADWeb")
    main_meta = MetaInfo("Natural High S04E14 2026 1080p TX WEB-DL H265 AAC-ADWeb")

    rendered_plus = TemplateHelper().render(
        template_content=plain_tpl,
        meta=plus_meta,
        mediainfo=media,
        torrentinfo=TorrentInfo(title=plus_meta.org_string, site_name="观众"),
    )
    rendered_main = TemplateHelper().render(
        template_content=plain_tpl,
        meta=main_meta,
        mediainfo=media,
        torrentinfo=TorrentInfo(title=main_meta.org_string, site_name="观众"),
    )
    assert rendered_plus["title"] == "现在就出发 (2023) S04E14 [Plus] 开始下载"
    assert rendered_main["title"] == "现在就出发 (2023) S04E14 开始下载"

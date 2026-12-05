"""上游 v3 高价值性能与稳定性优化回归测试（#7745/#7746/#7747/#7603/#7732）。"""

import asyncio
import time
from types import SimpleNamespace
from unittest.mock import MagicMock

from sqlalchemy import create_engine, event as sa_event
from sqlalchemy.orm import sessionmaker

from app.api.endpoints import mediaserver as mediaserver_endpoint
from app.core.event import Event, EventManager, is_handling_system_error
from app.core.meta import words as words_module
from app.core.meta.words import WordsMatcher, clear_custom_words_cache
from app.db import Base
from app.db.mediaserver_oper import MediaServerOper
from app.db.models.downloadhistory import DownloadFiles, DownloadHistory
from app.db.models.mediaserver import MediaServerItem
from app.db.models.message import Message
from app.db.models.siteuserdata import SiteUserData
from app.db.models.transferhistory import TransferHistory
from app.schemas import ExistMediaInfo, MediaInfo as MediaInfoSchema
from app.schemas.types import EventType, MediaType


def _make_memory_session():
    """构建内存 SQLite 数据库会话并建表，返回 (engine, session)。"""
    engine = create_engine("sqlite:///:memory:")
    Base.metadata.create_all(engine)
    session = sessionmaker(bind=engine)()
    return engine, session


# ---------------------------------------------------------------------------
# 1. #7745: 预编译自定义识别词规则束与字面量预过滤
# ---------------------------------------------------------------------------


def test_words_matcher_prefilter_and_large_rule_bundle_avoid_lru_thrashing(monkeypatch):
    """超过 1024 条自定义识别词时，规则束缓存与字面量预检应消除反复编译并保持主副标题替换准确。"""
    clear_custom_words_cache()
    monkeypatch.setattr(words_module.WordsHelper, "get_merged_words", lambda _key: [])

    # 构造 1300 条不命中的自定义词 + 3 条真实命中规则（含忽略大小写、分支、副标题替换）
    rules = [f"UnrelatedShowToken{i:04d} => Replaced{i:04d}" for i in range(1300)]
    rules.append(r"(?i)(?:Frieren|葬送) => 葬送的芙莉莲")
    rules.append("SubOnlyTag => 副标题已替换")
    rules.append(r"\[BD\]")

    compile_calls = []
    real_compile = words_module.re.compile

    def spy_compile(pattern, *args, **kwargs):
        compile_calls.append(pattern)
        return real_compile(pattern, *args, **kwargs)

    monkeypatch.setattr(words_module.re, "compile", spy_compile)

    matcher = WordsMatcher()
    t1, s1, applied1 = matcher.prepare_with_subtitle(
        "[BD] frieren S01E01",
        "SubOnlyTag 第01集",
        custom_words=rules,
    )
    assert t1 == " 葬送的芙莉莲 S01E01"
    assert s1 == "副标题已替换 第01集"
    assert len(applied1) == 3

    first_compile_count = len(compile_calls)
    assert first_compile_count > 1300

    # 后续识别不同标题应直接复用预编译规则束，零新增正则编译
    t2, s2, applied2 = matcher.prepare_with_subtitle(
        "frieren S01E02",
        "普通副标题",
        custom_words=rules,
    )
    assert t2 == "葬送的芙莉莲 S01E02"
    assert s2 == "普通副标题"
    assert applied2 == [r"(?i)(?:Frieren|葬送) => 葬送的芙莉莲"]
    assert len(compile_calls) == first_compile_count


def test_words_matcher_prefilter_skips_unsafe_regex_syntax_and_keeps_error_logging(monkeypatch):
    """regex 专属模糊语法不启用预检避免误跳过，非法规则每次执行仍保持容错不进纯缓存。"""
    clear_custom_words_cache()
    monkeypatch.setattr(words_module.WordsHelper, "get_merged_words", lambda _key: [])

    # regex 独有模糊匹配语法 {e<=1} 应放弃预检，正确匹配错拼词
    required, _ = words_module._required_literals_for_pattern(r"(?:Frieren){e<=1}")
    assert required is None
    prepared, applied = WordsMatcher().prepare(
        "Freren S01E01",
        custom_words=[r"(?:Frieren){e<=1} => Frieren"],
    )
    assert prepared == "Frieren S01E01"
    assert len(applied) == 1

    # 非法正则规则不缓存纯结果，每次执行都会触发告警日志而不抛异常
    warn_messages = []
    monkeypatch.setattr(words_module.logger, "warn", lambda msg: warn_messages.append(str(msg)))
    WordsMatcher().prepare("Demo S01E01", custom_words=["[unclosed => X"])
    WordsMatcher().prepare("Demo S01E01", custom_words=["[unclosed => X"])
    assert len(warn_messages) == 2


# ---------------------------------------------------------------------------
# 2. #7746 & #7747: 月度统计范围边界/列投影 + 清理查询索引对齐与反连接
# ---------------------------------------------------------------------------


def test_monthly_media_statistics_uses_indexable_bounds_and_column_projection():
    """月度统计应使用半开区间 [月初, 下月初) 且仅投影必要列，统计跨年 12 月边界正确。"""
    assert TransferHistory._current_month_date_bounds(
        time.strptime("2026-12-05", "%Y-%m-%d")
    ) == ("2026-12-01", "2027-01-01")
    assert TransferHistory._current_month_date_bounds(
        time.strptime("2026-02-15", "%Y-%m-%d")
    ) == ("2026-02-01", "2026-03-01")

    engine, session = _make_memory_session()
    try:
        month_start, next_month_start = TransferHistory._current_month_date_bounds()
        session.add_all([
            TransferHistory(
                src="/a.mkv", dest="/lib/a.mkv", type=MediaType.MOVIE.value,
                title="Movie A", year="2026", tmdbid=1, status=True,
                date=f"{month_start} 08:00:00",
            ),
            TransferHistory(
                src="/b.mkv", dest="/lib/b.mkv", type=MediaType.TV.value,
                title="Show B", year="2026", tmdbid=2, status=True,
                episodes="E01-E03", date=f"{month_start} 12:00:00",
            ),
            # 下月边界不应计入
            TransferHistory(
                src="/c.mkv", dest="/lib/c.mkv", type=MediaType.MOVIE.value,
                title="Movie Next", year="2026", tmdbid=3, status=True,
                date=f"{next_month_start} 00:00:00",
            ),
            # 失败记录不应计入
            TransferHistory(
                src="/d.mkv", dest="/lib/d.mkv", type=MediaType.MOVIE.value,
                title="Movie Fail", year="2026", tmdbid=4, status=False,
                date=f"{month_start} 09:00:00",
            ),
        ])
        session.commit()

        executed_sql = []

        @sa_event.listens_for(engine, "before_cursor_execute")
        def _capture_sql(_conn, _cursor, statement, *_args):
            executed_sql.append(statement)

        movies, tvs, episodes = TransferHistory.monthly_media_statistics(session)
        assert (movies, tvs, episodes) == (1, 1, 3)
        assert executed_sql
        sql = executed_sql[-1].lower()
        assert "like" not in sql
        assert "transferhistory.date >=" in sql and "transferhistory.date <" in sql
        # 仅投影统计列，不包含大 JSON 字段 src_fileitem / dest_fileitem
        assert "src_fileitem" not in sql and "dest_fileitem" not in sql
    finally:
        session.close()
        engine.dispose()


def test_cleanup_queries_align_with_composite_indexes_and_use_not_exists_for_orphans():
    """清理查询应按 (time, id) 对齐联合索引，且 DownloadFiles 孤儿清理使用 NOT EXISTS。"""
    engine, session = _make_memory_session()
    try:
        session.add_all([
            TransferHistory(src="/old.mkv", date="2025-01-01 00:00:00", status=True),
            TransferHistory(src="/new.mkv", date="2026-12-01 00:00:00", status=True),
            DownloadHistory(
                path="/d1", type="电影", title="Old", download_hash="h-old", date="2025-01-01 00:00:00"
            ),
            DownloadHistory(
                path="/d2", type="电影", title="Keep", download_hash="h-keep", date="2026-12-01 00:00:00"
            ),
            DownloadFiles(download_hash="h-keep", fullpath="/d2/a.mkv", state=1),
            DownloadFiles(download_hash="h-orphan", fullpath="/orphan/a.mkv", state=1),
            Message(reg_time="2025-01-01 00:00:00", title="old msg"),
            Message(reg_time="2026-12-01 00:00:00", title="new msg"),
            SiteUserData(domain="example.com", updated_day="2025-01-01"),
            SiteUserData(domain="example.com", updated_day="2026-12-01"),
        ])
        session.commit()

        executed_sql = []

        @sa_event.listens_for(engine, "before_cursor_execute")
        def _capture_sql(_conn, _cursor, statement, *_args):
            executed_sql.append(statement)

        assert TransferHistory.delete_before(session, "2026-01-01 00:00:00", limit=10) == 1
        assert DownloadHistory.delete_before(session, "2026-01-01 00:00:00", limit=10) == 1
        assert DownloadFiles.delete_orphans(session, limit=10) == 1
        assert Message.delete_before(session, "2026-01-01 00:00:00", limit=10) == 1
        assert SiteUserData.delete_before(session, "2026-01-01", limit=10) == 1

        joined = "\n".join(executed_sql).lower()
        assert "order by transferhistory.date asc, transferhistory.id asc" in joined
        assert "order by downloadhistory.date asc, downloadhistory.id asc" in joined
        assert "order by message.reg_time asc, message.id asc" in joined
        assert "order by siteuserdata.updated_day asc, siteuserdata.id asc" in joined
        assert "not (exists" in joined
        assert "left outer join" not in joined
    finally:
        session.close()
        engine.dispose()


# ---------------------------------------------------------------------------
# 3. #7603: 抑制 SystemError 处理器失败导致的递归广播风暴
# ---------------------------------------------------------------------------


def test_system_error_handler_failure_stops_recursive_broadcast(monkeypatch):
    """SystemError 处理器自身报错或内部二次发送 SystemError 时，应停止递归入队；普通事件异常仍正常广播。"""
    mgr = EventManager.__new__(EventManager)
    mgr._EventManager__disabled_handlers = set()
    mgr._EventManager__disabled_classes = set()
    queued = []
    mgr._EventManager__event_queue = SimpleNamespace(put=lambda item: queued.append(item))

    # 屏蔽消息中心真实写库
    monkeypatch.setattr("app.helper.message.MessageHelper.put", lambda *_a, **_kw: None)
    monkeypatch.setattr("app.core.plugin.PluginManager.get_plugin_ids", lambda _self: [])
    monkeypatch.setattr("app.core.module.ModuleManager.get_module_ids", lambda _self: [])

    seen_flags = []

    def broken_error_notifier(_event):
        seen_flags.append(is_handling_system_error())
        # 模拟错误通知渠道失败后内部再次发送 SystemError
        mgr.send_event(EventType.SystemError, {"error": "channel down"})
        # 随后自身也抛出异常触发 __handle_event_error
        raise RuntimeError("notifier crashed")

    # 模拟模块级全局函数处理器（__qualname__ 不含类名前缀）
    broken_error_notifier.__qualname__ = "broken_error_notifier"

    # 1. SystemError 处理器执行失败 -> 两次递归 SystemError 均被拦截，队列保持为空
    mgr._EventManager__safe_invoke_handler(
        broken_error_notifier,
        Event(EventType.SystemError, {"error": "initial"}),
    )
    assert seen_flags == [True]
    assert queued == []
    assert is_handling_system_error() is False

    # 2. 异步 SystemError 处理器同样拦截递归广播
    async def async_broken_notifier(_event):
        assert is_handling_system_error() is True
        mgr.send_event(EventType.SystemError, {"error": "async channel down"})
        raise RuntimeError("async notifier crashed")

    async_broken_notifier.__qualname__ = "async_broken_notifier"

    asyncio.run(
        mgr._EventManager__safe_invoke_handler_async(
            async_broken_notifier,
            Event(EventType.SystemError, {"error": "initial async"}),
        )
    )
    assert queued == []
    assert is_handling_system_error() is False

    # 3. 普通事件处理器失败仍正常广播 SystemError
    def broken_normal_handler(_event):
        assert is_handling_system_error() is False
        raise RuntimeError("normal failure")

    broken_normal_handler.__qualname__ = "broken_normal_handler"

    mgr._EventManager__safe_invoke_handler(
        broken_normal_handler,
        Event(EventType.DownloadAdded, {"hash": "abc"}),
    )
    assert len(queued) == 1
    assert queued[0][1].event_type == EventType.SystemError


# ---------------------------------------------------------------------------
# 4. #7732: 跨源 TMDB 映射复查媒体库（含插件源、第 0 季与 exists_remote）
# ---------------------------------------------------------------------------


def test_mediaserver_oper_and_remote_exists_resolve_known_tmdb_mappings(monkeypatch):
    """原来源未命中时应复用已知来源->TMDB 映射复查本地库与远端媒体库，保留目标类型与第 0 季。"""
    MediaServerOper.clear_tmdb_mapping_cache()
    engine, session = _make_memory_session()
    try:
        # 模拟本地媒体库以 TMDB 存有一部含第 0 季（SP）的剧集
        session.add(
            MediaServerItem(
                server="emby",
                library="动漫",
                item_id="emby-sp-1",
                item_type="电视剧",
                title="葬送的芙莉莲",
                tmdbid=209867,
                seasoninfo={"0": [1, 2], "1": [1, 2, 3]},
            )
        )
        # 模拟本地整理历史中存在插件自定义来源到 TMDB 第 0 季的映射
        session.add(
            TransferHistory(
                src="/sp.mkv",
                dest="/lib/sp.mkv",
                type="电视剧",
                title="芙莉莲特别篇",
                tmdbid=209867,
                media_source="custom_plugin",
                media_id="sp-99",
                seasons="S00",
                status=True,
            )
        )
        session.commit()

        oper = MediaServerOper(session)
        # 1. 本地库通过插件自定义源复查命中 TMDB 第 0 季
        hit = oper.exists(
            title="完全不同的外源标题",
            mtype="电视剧",
            media_source="custom_plugin",
            media_id="sp-99",
        )
        assert hit is not None
        assert hit.item_id == "emby-sp-1"

        # 2. POST /mediaserver/exists_remote 在原来源未命中时复用已知映射复查，
        # 从本地媒体库缓存补齐目标 server/item_id/title/year，不带入来源标题/年份
        queried_medias = []
        queried_kwargs = []

        class _FakeChain:
            def media_exists(self, mediainfo, **kwargs):
                queried_medias.append(mediainfo)
                queried_kwargs.append(kwargs)
                if mediainfo.tmdb_id == 209867:
                    return ExistMediaInfo(
                        type=MediaType.TV,
                        seasons={0: [1, 2], 1: [1, 2, 3]},
                    )
                return None

        monkeypatch.setattr(mediaserver_endpoint, "MediaServerChain", _FakeChain)
        monkeypatch.setattr(mediaserver_endpoint, "MediaServerOper", lambda: oper)

        remote_result = mediaserver_endpoint.exists(
            MediaInfoSchema(
                title="Bangumi Special Title",
                year="2024",
                type="电视剧",
                source="custom_plugin",
                media_id="sp-99",
            ),
            _=MagicMock(),
        )
        assert remote_result == {0: [1, 2]}
        assert len(queried_medias) == 2
        assert queried_medias[1].tmdb_id == 209867
        assert queried_medias[1].season == 0
        assert queried_medias[1].title == "葬送的芙莉莲"
        assert queried_medias[1].year is None
        assert queried_kwargs[1] == {"itemid": "emby-sp-1", "server": "emby"}
        assert queried_medias[1].year is None
    finally:
        MediaServerOper.clear_tmdb_mapping_cache()
        session.close()
        engine.dispose()

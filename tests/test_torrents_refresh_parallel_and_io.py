"""
验证 TorrentsChain.refresh 有界并发与无变化跳过写盘（#7752 + #7762）：
- 多站并发抓取与识别，保持结果顺序与进度回调串行
- 共享线程池饱和时由本线程独立完成并取消未启动队列任务，绝不死锁
- 同站点并发互斥防重入
- SiteHealthSentinel 熔断预检与多线程半开令牌闭环隔离
- 缓存无变更跳过 save_cache，新增/失效清理/免缓存清空/容量裁剪/并发失败计数合并准确落盘
"""

import threading
import time
from concurrent.futures import Future
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from app.chain import torrents as torrents_module
from app.chain.torrents import TorrentsChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper.site import SiteHealthSentinel
from app.schemas.types import MediaType


SITES = [
    {"id": idx, "name": f"站点{idx}", "domain": f"https://site{idx}.example/", "rss": f"https://site{idx}.example/rss"}
    for idx in range(1, 6)
]


class _ThreadPoolStub:
    """在真实后台线程执行提交任务的轻量线程池替身。"""

    def submit(self, func, *args, **kwargs):
        future: Future = Future()

        def _run():
            if not future.set_running_or_notify_cancel():
                return
            try:
                future.set_result(func(*args, **kwargs))
            except BaseException as err:  # pragma: no cover - 测试辅助
                future.set_exception(err)

        threading.Thread(target=_run, daemon=True).start()
        return future


class _SaturatedPoolStub:
    """模拟彻底饱和的共享线程池：提交的 Future 永远停留在 pending 队列中不执行。"""

    def __init__(self):
        self.futures: list[Future] = []

    def submit(self, _func, *_args, **_kwargs):
        future: Future = Future()
        self.futures.append(future)
        return future


def _make_torrent(site_id: int, idx: int, title_prefix: str = "Show") -> TorrentInfo:
    """构造带稳定链接与发布时间的测试种子。"""
    return TorrentInfo(
        site=site_id,
        site_name=f"站点{site_id}",
        title=f"{title_prefix}.S01E{idx:02d}.1080p",
        description=f"第{idx}集",
        enclosure=f"https://site{site_id}.example/dl/{idx}.torrent",
        size=1024 * idx,
        pubdate=f"2026-12-06 10:{idx:02d}:00",
    )


def _make_context(torrent: TorrentInfo, tmdb_id: int = 1001, fail_count: int = 0) -> Context:
    """构造完整新版字段的缓存上下文，避免触发旧缓存兼容迁移写入。"""
    recognized = bool(tmdb_id)
    media = (
        MediaInfo(
            type=MediaType.TV,
            title="Test Show",
            tmdb_id=tmdb_id,
            source="themoviedb",
            media_id=str(tmdb_id),
        )
        if recognized
        else MediaInfo()
    )
    ctx = Context(
        meta_info=MetaInfo(title=torrent.title, subtitle=torrent.description),
        media_info=media,
        torrent_info=torrent,
        resource_source="rss",
        match_source="tmdbid" if recognized else "unknown",
        candidate_recognized=recognized,
        media_info_is_target=False,
    )
    ctx.media_recognize_fail_count = fail_count
    return ctx


class _MemoryTorrentsChain(TorrentsChain):
    """以内存字典替代磁盘缓存并记录 save_cache 调用次数的测试链。"""

    def __init__(self):
        self.store: dict[str, dict[str, list[Context]]] = {}
        self.save_calls: list[tuple[str, dict[str, list[Context]]]] = []

    def load_cache(self, filename: str):
        return self.store.get(filename) or {}

    def save_cache(self, cache, filename: str):
        self.store[filename] = cache
        self.save_calls.append((filename, cache))


@pytest.fixture(autouse=True)
def _reset_sentinel_and_stop(monkeypatch):
    """隔离 SiteHealthSentinel、全局停止标志与单站防重入集合。"""
    SiteHealthSentinel.reset_for_tests()
    monkeypatch.setattr(torrents_module, "global_vars", SimpleNamespace(is_system_stopped=False))
    monkeypatch.setattr(torrents_module.settings, "NO_CACHE_SITE_KEY", "m-team")
    with torrents_module._refresh_sites_lock:
        torrents_module._refreshing_sites.clear()
    yield
    SiteHealthSentinel.reset_for_tests()
    with torrents_module._refresh_sites_lock:
        torrents_module._refreshing_sites.clear()


def test_parallel_sites_run_concurrently_and_preserve_order(monkeypatch):
    """多站刷新应真正并发执行（通过 Barrier 验证），同时保持结果站点顺序与最终进度 100%。"""
    chain = _MemoryTorrentsChain()
    monkeypatch.setattr(torrents_module, "ThreadHelper", lambda: _ThreadPoolStub())
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: list(SITES)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [s["id"] for s in SITES]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda _meta, **_kw: MediaInfo(
                type=MediaType.TV, title="Parallel Show", tmdb_id=777, source="themoviedb", media_id="777"
            )
        ),
    )

    barrier = threading.Barrier(2, timeout=5)
    worker_threads: set[str] = set()
    threads_lock = threading.Lock()

    def _fake_rss(domain: str):
        with threads_lock:
            worker_threads.add(threading.current_thread().name)
        idx = int(domain.removeprefix("site").split(".")[0])
        if idx in (1, 2):
            barrier.wait()
        return [_make_torrent(idx, 1)]

    chain.rss = _fake_rss
    progress = Mock()

    result = chain.refresh(stype="rss", progress_callback=progress)

    assert list(result.keys()) == [f"site{i}.example" for i in range(1, 6)]
    assert len(worker_threads) >= 2
    assert len(chain.save_calls) == 1
    assert progress.call_args_list[0].kwargs["value"] == 0
    assert progress.call_args_list[-1].kwargs["value"] == 100
    assert progress.call_args_list[-1].kwargs["data"] == {"total": 5, "finished": 5}


def test_saturated_threadpool_cannot_deadlock_and_cancels_pending_futures(monkeypatch):
    """共享线程池彻底满载、后台任务永不启动时，当前线程仍独立完成全部站点并取消未启动 Future。"""
    chain = _MemoryTorrentsChain()
    saturated_pool = _SaturatedPoolStub()
    monkeypatch.setattr(torrents_module, "ThreadHelper", lambda: saturated_pool)
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: list(SITES)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [s["id"] for s in SITES]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda _meta, **_kw: MediaInfo(
                type=MediaType.TV, title="Safe Show", tmdb_id=888, source="themoviedb", media_id="888"
            )
        ),
    )
    chain.rss = lambda domain: [_make_torrent(int(domain.removeprefix("site").split(".")[0]), 1)]

    result = chain.refresh(stype="rss")

    assert list(result.keys()) == [f"site{i}.example" for i in range(1, 6)]
    assert saturated_pool.futures
    assert all(future.cancelled() for future in saturated_pool.futures)


def test_same_site_concurrent_refresh_is_prevented_from_reentry(monkeypatch):
    """同一站点绝不并发重入抓取；并发请求到来时跳过重入，前一次结束后锁自动释放。"""
    chain = _MemoryTorrentsChain()
    dup_sites = [
        {"id": 1, "name": "同站A", "domain": "https://dup.example/"},
        {"id": 2, "name": "同站B", "domain": "https://dup.example/"},
    ]
    monkeypatch.setattr(torrents_module, "ThreadHelper", lambda: _ThreadPoolStub())
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: list(dup_sites)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1, 2]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda _meta, **_kw: MediaInfo(
                type=MediaType.TV, title="Dup Show", tmdb_id=123, source="themoviedb", media_id="123"
            )
        ),
    )

    entered = threading.Event()
    release = threading.Event()
    in_flight = {"count": 0, "max": 0, "total": 0}
    lock = threading.Lock()

    def _fake_rss(domain: str):
        assert domain == "dup.example"
        with lock:
            in_flight["count"] += 1
            in_flight["total"] += 1
            in_flight["max"] = max(in_flight["max"], in_flight["count"])
        entered.set()
        release.wait(timeout=0.3)
        with lock:
            in_flight["count"] -= 1
        return [_make_torrent(1, 1)]

    chain.rss = _fake_rss

    # 稍后放行第一个站点，确保第二个同域名站点在其进行期间到达并触发防重入跳过
    def _unblock():
        entered.wait(timeout=2)
        time.sleep(0.05)
        release.set()

    threading.Thread(target=_unblock, daemon=True).start()
    result = chain.refresh(stype="rss")

    assert in_flight["max"] == 1
    assert in_flight["total"] == 1
    assert len(result["dup.example"]) == 1
    assert not torrents_module._refreshing_sites


def test_parallel_rss_preserves_circuit_breaker_and_thread_local_half_open_isolation(monkeypatch):
    """多站并发 RSS 刷新时，熔断跳过、半开成功恢复、半开异常重开与空结果释放互不串扰。"""
    chain = _MemoryTorrentsChain()
    sites = [
        {"id": 1, "name": "熔断站", "domain": "https://open.example/"},
        {"id": 2, "name": "恢复站", "domain": "https://recover.example/"},
        {"id": 3, "name": "故障站", "domain": "https://fail.example/"},
        {"id": 4, "name": "空结果站", "domain": "https://empty.example/"},
    ]

    # 1. open.example 处于活跃熔断期
    for _ in range(SiteHealthSentinel.get_threshold()):
        SiteHealthSentinel.record_failure("open.example", "502")

    # 2/3/4 处于冷却到期等待半开试探状态
    for dom in ("recover.example", "fail.example", "empty.example"):
        for _ in range(SiteHealthSentinel.get_threshold()):
            SiteHealthSentinel.record_failure(dom, "timeout")
        with SiteHealthSentinel._lock:
            SiteHealthSentinel._states[SiteHealthSentinel._normalize_domain(dom)][
                "circuit_until_ts"
            ] = time.time() - 1

    monkeypatch.setattr(torrents_module, "ThreadHelper", lambda: _ThreadPoolStub())
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: list(sites)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1, 2, 3, 4]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda _meta, **_kw: MediaInfo(
                type=MediaType.TV, title="Recovered", tmdb_id=202, source="themoviedb", media_id="202"
            )
        ),
    )

    def _fake_rss(domain: str):
        if domain == "open.example":
            raise AssertionError("熔断站点不得执行 RSS 抓取")
        if domain == "recover.example":
            return [_make_torrent(2, 1)]
        if domain == "fail.example":
            raise RuntimeError("rss 503")
        return []

    chain.rss = _fake_rss

    result = chain.refresh(stype="rss")

    assert "recover.example" in result
    assert SiteHealthSentinel.is_circuit_open("open.example", consume_half_open=False)[0] is True
    assert SiteHealthSentinel.get_status("recover.example")["consecutive_fails"] == 0
    assert SiteHealthSentinel.is_circuit_open("fail.example", consume_half_open=False)[0] is True
    empty_state = SiteHealthSentinel._states.get(SiteHealthSentinel._normalize_domain("empty.example"))
    assert empty_state is not None
    assert empty_state["half_open_in_flight"] is False


def test_unchanged_refresh_skips_save_cache_and_changes_trigger_save(monkeypatch):
    """无变化轮次跳过 save_cache；新增、清理失效、免缓存清空、容量裁剪均精确触发写盘。"""
    chain = _MemoryTorrentsChain()
    site1 = {"id": 1, "name": "普通站", "domain": "https://normal.example/"}
    no_cache_site = {"id": 2, "name": "M-Team", "domain": "https://kp.m-team.cc/"}

    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: [site1]),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1]),
    )
    invalid_urls: set[str] = set()
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda url: url in invalid_urls),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda _meta, **_kw: MediaInfo(
                type=MediaType.TV, title="Normal Show", tmdb_id=301, source="themoviedb", media_id="301"
            )
        ),
    )
    t1 = _make_torrent(1, 1)
    chain.rss = lambda domain: [t1]

    # 第 1 轮：新增种子 -> 写盘 1 次
    res1 = chain.refresh(stype="rss", sites=[1])
    assert len(res1["normal.example"]) == 1
    assert len(chain.save_calls) == 1

    # 第 2 轮：相同种子无变化 -> 跳过写盘（仍为 1 次）
    res2 = chain.refresh(stype="rss", sites=[1])
    assert len(res2["normal.example"]) == 1
    assert len(chain.save_calls) == 1

    # 第 3 轮：已有种子被标记失效 -> 清理失效种子触发写盘（变为 2 次）
    invalid_urls.add(t1.enclosure)
    chain.rss = lambda domain: []
    res3 = chain.refresh(stype="rss", sites=[1])
    assert res3["normal.example"] == []
    assert len(chain.save_calls) == 2

    # 第 4 轮：容量上限缩小触发裁剪 -> 触发写盘（变为 3 次）
    invalid_urls.clear()
    t2, t3 = _make_torrent(1, 2), _make_torrent(1, 3)
    chain.store[chain._rss_file] = {
        "normal.example": [_make_context(t3), _make_context(t2), _make_context(t1)],
    }
    monkeypatch.setattr(
        type(torrents_module.settings),
        "CONF",
        property(lambda _self: SimpleNamespace(torrents=2, refresh=10, threadpool=4)),
    )
    res4 = chain.refresh(stype="rss", sites=[1])
    assert len(res4["normal.example"]) == 2
    assert len(chain.save_calls) == 3

    # 第 5 轮：NO_CACHE_SITE_KEY 免缓存站点清空旧缓存 -> 触发写盘（变为 4 次）
    old_mt = _make_torrent(2, 1)
    chain.store[chain._rss_file]["m-team.cc"] = [_make_context(old_mt)]
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: [no_cache_site]),
    )
    # 刷到缺少 enclosure 的种子时仅清空旧缓存，不再写入新条目
    chain.rss = lambda domain: [TorrentInfo(site=2, title="NoLink.Show", enclosure="")]
    res5 = chain.refresh(stype="rss", sites=[2])
    assert res5["m-team.cc"] == []
    assert len(chain.save_calls) == 4


def test_refresh_preserves_concurrent_update_cache_contexts_fail_count(monkeypatch):
    """刷新抓取期间通过 update_cache_contexts 并发回写的失败计数与其他站数据不得被覆盖丢失。"""
    chain = _MemoryTorrentsChain()
    t_old = _make_torrent(1, 1)
    t_new = _make_torrent(1, 2)
    other_torrent = _make_torrent(9, 1, title_prefix="Other")
    chain.store[chain._rss_file] = {
        "site1.example": [_make_context(t_old, tmdb_id=0, fail_count=1)],
    }

    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: [SITES[0]]),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [1]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )
    monkeypatch.setattr(
        torrents_module,
        "MediaChain",
        lambda: SimpleNamespace(
            recognize_by_meta=lambda _meta, **_kw: MediaInfo(
                type=MediaType.TV, title="New Show", tmdb_id=401, source="themoviedb", media_id="401"
            )
        ),
    )

    def _rss_with_concurrent_write(domain: str):
        assert domain == "site1.example"
        # 模拟刷新进行期间订阅匹配回写旧种子 fail_count=3，并写入其他站点数据
        updated_old = _make_context(t_old, tmdb_id=0, fail_count=3)
        chain.update_cache_contexts(
            stype="rss",
            torrents={
                "site1.example": [updated_old],
                "other.example": [_make_context(other_torrent, tmdb_id=909)],
            },
        )
        return [t_new, t_old]

    chain.rss = _rss_with_concurrent_write

    result = chain.refresh(stype="rss", sites=[1])

    assert [ctx.torrent_info.title for ctx in result["site1.example"]] == [t_new.title, t_old.title]
    assert result["site1.example"][1].media_recognize_fail_count == 3
    # 完整缓存中并发写入的其他站点数据必须无损保留
    assert "other.example" in chain.store[chain._rss_file]
    assert chain.store[chain._rss_file]["other.example"][0].torrent_info.title == other_torrent.title


def test_stop_signal_prevents_claiming_remaining_sites(monkeypatch):
    """收到系统停止信号后，工作池不再领取后续未开始的站点。"""
    chain = _MemoryTorrentsChain()
    stop_state = SimpleNamespace(is_system_stopped=False)
    monkeypatch.setattr(torrents_module, "global_vars", stop_state)
    monkeypatch.setattr(
        type(torrents_module.settings),
        "CONF",
        property(lambda _self: SimpleNamespace(torrents=100, refresh=50, threadpool=1)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SitesHelper",
        lambda: SimpleNamespace(get_indexers=lambda: list(SITES)),
    )
    monkeypatch.setattr(
        torrents_module,
        "SystemConfigOper",
        lambda: SimpleNamespace(get=lambda _key: [s["id"] for s in SITES]),
    )
    monkeypatch.setattr(
        torrents_module,
        "TorrentHelper",
        lambda: SimpleNamespace(is_invalid=lambda _url: False),
    )

    visited: list[str] = []

    def _rss_then_stop(domain: str):
        visited.append(domain)
        stop_state.is_system_stopped = True
        return []

    chain.rss = _rss_then_stop
    chain.refresh(stype="rss")

    assert visited == ["site1.example"]
    assert chain.save_calls == []

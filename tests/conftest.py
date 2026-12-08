"""pytest 全局引导：隔离 CONFIG_DIR、补 sites 垫片、建表、装载网络守卫。

引导与网络守卫均复用 ``app/testing`` 的共享 harness（与插件仓 conftest 同源），
引导逻辑只在 ``app/testing`` 维护一处。
"""
import sys

# 必须早于首个 import app.db（其在 import 期即按 CONFIG_PATH 连库）：prepare_backend 内部
# 先隔离 CONFIG_DIR、补 app.helper.sites 垫片，再建表。app/testing 仅依赖标准库、import 不连库，
# 故此处先 import 再调用是安全的。
from app.testing.bootstrap import prepare_backend

prepare_backend()

# 复用共享 autouse 网络守卫；同一实现亦供各插件仓 conftest import 复用，避免逐仓维护
from app.testing.network_guard import block_real_network  # noqa: E402,F401
import pytest  # noqa: E402


@pytest.fixture(autouse=True)
def _reset_site_health_sentinel():
    """隔离每个测试前后的站点健康哨兵、通知测试冷却状态与热更注册表缓存，避免跨用例状态泄漏。"""
    from app.api.endpoints import system as system_endpoint
    from app.api.endpoints.plugin import reset_plugin_metrics_cache_for_tests
    from app.chain import ChainBase
    from app.chain.site import SiteChain
    from app.chain.torrents import reset_rss_renew_state_for_tests
    from app.helper.plugin import PluginHelper
    from app.helper.site import SiteHealthSentinel, SiteResourceRegistry
    from app.modules.indexer.spider.fluxtorrent import reset_fluxtorrent_throttle_for_tests
    from app.utils.singleton import Singleton, SingletonClass

    def _clear_runtime_caches() -> None:
        SiteHealthSentinel.reset_for_tests()
        SiteResourceRegistry.reset_for_tests()
        reset_plugin_metrics_cache_for_tests()
        reset_fluxtorrent_throttle_for_tests()
        reset_rss_renew_state_for_tests()
        SiteChain.clear_site_icon_cooldown()
        PluginHelper.clear_repo_failures()
        with system_endpoint._notification_test_lock:
            system_endpoint._notification_test_last_attempts.clear()
        # 清理前序用例在 mock ChainBase.__init__ 期间缓存的半初始化残缺单例，避免跨用例污染
        for singleton_cache in (Singleton._instances, SingletonClass._instances):
            for cache_key in list(singleton_cache.keys()):
                instance = singleton_cache.get(cache_key)
                if isinstance(instance, ChainBase) and not (
                    hasattr(instance, "pluginmanager") and hasattr(instance, "modulemanager")
                ):
                    singleton_cache.pop(cache_key, None)

    _clear_runtime_caches()
    yield
    _clear_runtime_caches()

def _report_session_cleanup_error(session, name: str, err: Exception) -> None:
    """记录收尾错误；原测试绿色时将会话标记为失败。"""
    sys.stderr.write(f"\npytest session cleanup failed: {name}: {err!r}\n")
    if session.exitstatus == 0:
        session.exitstatus = 1


def pytest_sessionfinish(session, exitstatus):
    """释放测试过程中按需创建的全局后台资源，避免解释器退出时等待非 daemon worker。"""

    try:
        from app.helper.thread import ThreadHelper

        helper = ThreadHelper.get_existing_instance()
        if helper:
            helper.shutdown()
    except Exception as err:
        _report_session_cleanup_error(session, "thread helper", err)

    try:
        from app.helper.message import stop_message

        stop_message()
    except Exception as err:
        _report_session_cleanup_error(session, "message service", err)

    try:
        from app.log import LoggerManager

        LoggerManager.shutdown()
    except Exception as err:
        _report_session_cleanup_error(session, "logger manager", err)

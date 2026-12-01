from __future__ import annotations

import unittest
from unittest.mock import Mock, patch

from app.helper.server import MoviePilotServerHelper


class MoviePilotServerHelperTests(unittest.TestCase):
    """
    MoviePilot 服务端请求辅助工具测试。
    """

    def setUp(self) -> None:
        """
        清理安装用户 ID 与中心端权限缓存，避免不同用例之间互相影响。
        """
        MoviePilotServerHelper._user_uid = None
        MoviePilotServerHelper._github_user = None
        MoviePilotServerHelper.clear_user_permissions_cache()

    def test_server_request_adds_user_uid_header(self):
        """
        发往 MoviePilot 服务端的请求会自动携带安装用户 ID。
        """
        with patch.object(MoviePilotServerHelper, "get_user_uid", return_value="uid-1"), \
                patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"):
            headers = MoviePilotServerHelper.build_headers(
                "https://movie-pilot.org/plugin/install",
                headers={"Content-Type": "application/json"},
            )

        self.assertEqual(headers["X-MoviePilot-User-Uid"], "uid-1")
        self.assertEqual(headers["Content-Type"], "application/json")

    def test_non_server_request_does_not_add_user_uid_header(self):
        """
        发往其他域名的请求不会携带安装用户 ID。
        """
        with patch.object(MoviePilotServerHelper, "get_user_uid", return_value="uid-1"), \
                patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"):
            headers = MoviePilotServerHelper.build_headers(
                "https://example.com/plugin/install",
                headers={"Content-Type": "application/json"},
            )

        self.assertNotIn("X-MoviePilot-User-Uid", headers)

    def test_existing_user_uid_header_is_preserved(self):
        """
        调用方显式传入的安装用户 ID 请求头不被覆盖。
        """
        with patch.object(MoviePilotServerHelper, "get_user_uid", return_value="uid-1"), \
                patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"):
            headers = MoviePilotServerHelper.build_headers(
                "https://movie-pilot.org/plugin/install",
                headers={
                    "Content-Type": "application/json",
                    "X-MoviePilot-User-Uid": "custom-uid",
                },
            )

        self.assertEqual(headers["X-MoviePilot-User-Uid"], "custom-uid")

    def test_existing_user_uid_header_is_detected_case_insensitively(self):
        """
        调用方使用不同大小写的安装用户 ID 请求头时不会重复注入。
        """
        with patch.object(MoviePilotServerHelper, "get_user_uid", return_value="uid-1"), \
                patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"):
            headers = MoviePilotServerHelper.build_headers(
                "https://movie-pilot.org/plugin/install",
                headers={
                    "Content-Type": "application/json",
                    "x-moviepilot-user-uid": "custom-uid",
                },
            )

        self.assertNotIn("X-MoviePilot-User-Uid", headers)
        self.assertEqual(headers["x-moviepilot-user-uid"], "custom-uid")

    def test_content_type_can_be_added(self):
        """
        构建 JSON 请求头时会补充 Content-Type。
        """
        with patch.object(MoviePilotServerHelper, "get_user_uid", return_value="uid-1"), \
                patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"):
            headers = MoviePilotServerHelper.build_headers(
                "https://movie-pilot.org/plugin/install",
                content_type="application/json",
            )

        self.assertEqual(headers["Content-Type"], "application/json")

    def test_subscribe_fork_uses_fork_endpoint(self):
        """
        订阅复用请求使用服务端 fork 接口。
        """
        with patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"), \
                patch.object(MoviePilotServerHelper, "_get", return_value=None) as request:
            MoviePilotServerHelper.subscribe_fork(9)

        request.assert_called_once_with(
            "https://movie-pilot.org/subscribe/fork/9",
            timeout=5,
        )

    def test_workflow_fork_uses_fork_endpoint(self):
        """
        工作流复用请求使用服务端 fork 接口。
        """
        with patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"), \
                patch.object(MoviePilotServerHelper, "_get", return_value=None) as request:
            MoviePilotServerHelper.workflow_fork(9)

        request.assert_called_once_with(
            "https://movie-pilot.org/workflow/fork/9",
            timeout=5,
        )

    def test_user_permissions_uses_server_endpoint(self):
        """
        用户权限请求使用服务端权限接口。
        """
        with patch("app.helper.server.settings.MP_SERVER_HOST", "https://movie-pilot.org"), \
                patch.object(MoviePilotServerHelper, "_get", return_value=None) as request:
            MoviePilotServerHelper.user_permissions("jxxghp")

        request.assert_called_once_with(
            "https://movie-pilot.org/user/permissions",
            params={"github_user": "jxxghp"},
            include_user_uid=False,
            timeout=5,
        )

    def test_is_admin_user_uses_server_permissions(self):
        """
        共享管理权限由服务端权限结果决定。
        """
        response = Mock(status_code=200)
        response.json.return_value = {"is_admin": True}
        with patch.object(MoviePilotServerHelper, "get_github_user", return_value="jxxghp"), \
                patch.object(MoviePilotServerHelper, "user_permissions", return_value=response):
            self.assertTrue(MoviePilotServerHelper.is_admin_user())

    def test_is_admin_user_returns_false_without_server_permission(self):
        """
        服务端未返回管理权限时不授予共享管理权限。
        """
        response = Mock(status_code=200)
        response.json.return_value = {"is_admin": False}
        with patch.object(MoviePilotServerHelper, "get_github_user", return_value="user"), \
                patch.object(MoviePilotServerHelper, "user_permissions", return_value=response):
            self.assertFalse(MoviePilotServerHelper.is_admin_user())

    def test_workflow_shares_cache_uses_ttl_and_retains_multiple_queries(self):
        """
        工作流分享列表缓存应配置有限 TTL 且支持多组查询参数共存，不因 maxsize=1 互相驱逐。
        """
        import asyncio

        sync_calls = 0
        async_calls = 0

        def fake_sync(params):
            nonlocal sync_calls
            sync_calls += 1
            resp = Mock(status_code=200)
            resp.json.return_value = [{"id": sync_calls, "params": dict(params)}]
            return resp

        async def fake_async(params):
            nonlocal async_calls
            async_calls += 1
            resp = Mock(status_code=200)
            resp.json.return_value = [{"id": async_calls, "params": dict(params)}]
            return resp

        with patch("app.helper.server.settings.WORKFLOW_STATISTIC_SHARE", True), \
                patch.object(MoviePilotServerHelper, "workflow_shares", side_effect=fake_sync), \
                patch.object(MoviePilotServerHelper, "async_workflow_shares", side_effect=fake_async):
            MoviePilotServerHelper.get_workflow_shares.cache_clear()
            first_sync = MoviePilotServerHelper.get_workflow_shares("", 1, 30)
            second_sync = MoviePilotServerHelper.get_workflow_shares("demo", 1, 30)
            repeat_sync = MoviePilotServerHelper.get_workflow_shares("", 1, 30)
            self.assertEqual(first_sync, repeat_sync)
            self.assertNotEqual(first_sync, second_sync)
            self.assertEqual(sync_calls, 2)

            async def _run_async():
                await MoviePilotServerHelper.async_get_workflow_shares.cache_clear()
                first_async = await MoviePilotServerHelper.async_get_workflow_shares("", 1, 30)
                second_async = await MoviePilotServerHelper.async_get_workflow_shares("demo", 1, 30)
                repeat_async = await MoviePilotServerHelper.async_get_workflow_shares("", 1, 30)
                self.assertEqual(first_async, repeat_async)
                self.assertNotEqual(first_async, second_async)
                self.assertEqual(async_calls, 2)

            asyncio.run(_run_async())

        def _extract_cached_backend(fn):
            cur = getattr(fn, "__func__", fn)
            while hasattr(cur, "__wrapped__"):
                for cell in getattr(cur, "__closure__", ()) or ():
                    val = cell.cell_contents
                    if hasattr(val, "cache_type") or hasattr(val, "_backend"):
                        return getattr(val, "_backend", val)
                cur = cur.__wrapped__
            raise AssertionError("cached backend not found")

        sync_backend = _extract_cached_backend(MoviePilotServerHelper.get_workflow_shares)
        async_backend = _extract_cached_backend(MoviePilotServerHelper.async_get_workflow_shares)
        self.assertEqual(getattr(sync_backend, "cache_type", None), "ttl")
        self.assertGreater(getattr(sync_backend, "ttl", 0), 0)
        self.assertEqual(getattr(async_backend, "cache_type", None), "ttl")
        self.assertGreater(getattr(async_backend, "ttl", 0), 0)

    def test_workflow_delete_clears_async_workflow_shares_cache(self):
        """
        删除工作流分享后，异步工作流分享列表缓存也必须被清空。
        """
        import asyncio

        shares_calls = 0

        async def fake_async_shares(params):
            nonlocal shares_calls
            shares_calls += 1
            resp = Mock(status_code=200)
            resp.json.return_value = [{"id": shares_calls, "params": dict(params)}]
            return resp

        async def fake_async_delete(_share_id, _uid):
            resp = Mock(status_code=200)
            resp.json.return_value = {"success": True}
            return resp

        async def _run():
            with patch("app.helper.server.settings.WORKFLOW_STATISTIC_SHARE", True), \
                    patch.object(MoviePilotServerHelper, "get_user_uuid", return_value="uid-1"), \
                    patch.object(MoviePilotServerHelper, "async_workflow_shares", side_effect=fake_async_shares), \
                    patch.object(MoviePilotServerHelper, "async_workflow_share_delete", side_effect=fake_async_delete):
                MoviePilotServerHelper.get_workflow_shares.cache_clear()
                await MoviePilotServerHelper.async_get_workflow_shares.cache_clear()
                before = await MoviePilotServerHelper.async_get_workflow_shares("", 1, 30)
                self.assertEqual(before[0]["id"], 1)
                ok, _ = await MoviePilotServerHelper.async_workflow_share_delete_by_id(1)
                self.assertTrue(ok)
                after = await MoviePilotServerHelper.async_get_workflow_shares("", 1, 30)
                self.assertEqual(shares_calls, 2)
                self.assertEqual(after[0]["id"], 2)

        asyncio.run(_run())

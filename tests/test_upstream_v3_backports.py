# -*- coding: utf-8 -*-
"""上游 v3 高价值性能与功能补丁移植回归测试（#7729/#7728/#7727/#7733/#7709）。"""

from pathlib import Path
from types import SimpleNamespace

from app.core.meta import MetaBase
from app.helper.directory import _normalize_safe_windows_path
from app.modules import _DownloaderBase
from app.modules.apppush import AppPushModule
from app.modules.filemanager.transhandler import TransHandler
from app.modules.themoviedb import TheMovieDbModule
from app.plugins import _PluginBase
from app.schemas import Notification
from app.schemas.types import MediaType


def test_transhandler_single_episode_prefilter_skips_other_episodes():
    """#7729: latest 覆盖扫描应通过标准 SxxEyy 预检快速跳过不同季/集候选，保留同集与模糊形态。"""
    target_meta = MetaBase(title="Show S01E05")
    target_meta.begin_season = 1
    target_meta.begin_episode = 5
    target_meta.end_season = None
    target_meta.end_episode = None

    assert TransHandler._can_skip_version_candidate_by_name(target_meta, "Show.S01E06.2160p") is True
    assert TransHandler._can_skip_version_candidate_by_name(target_meta, "Show.S02E05.2160p") is True
    assert TransHandler._can_skip_version_candidate_by_name(target_meta, "Show.S01E05.1080p") is False
    # 含范围或多集标记或自定义覆盖标签时不得跳过，必须回退完整 MetaInfoPath
    assert TransHandler._can_skip_version_candidate_by_name(target_meta, "Show.S01E05-E06.2160p") is False
    assert TransHandler._can_skip_version_candidate_by_name(target_meta, "Show.{[tmdbid=1]}.S01E06") is False


def test_tmdb_search_by_name_preserves_confirmed_empty_dict_vs_network_none():
    """#7728: 名称识别全部确认无结果时返回 {} 启用短 TTL 负缓存，存在网络错误时返回 None。"""
    mod = object.__new__(TheMovieDbModule)
    meta = MetaBase(title="Unknown Movie 2026")
    meta.type = MediaType.MOVIE
    meta.year = "2026"
    meta.begin_season = None

    mod.tmdb = SimpleNamespace(
        match=lambda **kw: {},
        match_multi=lambda **kw: {},
    )
    assert mod._search_by_name("Unknown Movie", meta, []) == {}

    mod.tmdb = SimpleNamespace(
        match=lambda **kw: {},
        match_multi=lambda **kw: None,
    )
    assert mod._search_by_name("Unknown Movie", meta, []) is None


def test_windows_save_path_and_downloader_prefix_mapping():
    """#7733: 远程 Windows 保存路径允许反斜杠，且前缀替换保留映射目标根目录。"""
    win_path = _normalize_safe_windows_path(r"D:\Downloads\Movies")
    assert win_path.as_posix() == "D:/Downloads/Movies"

    replaced = _DownloaderBase._DownloaderBase__replace_path_prefix(
        r"D:\Downloads\Movies\Sub\demo.mkv",
        r"d:/downloads",
        "/mnt/downloads",
    )
    assert replaced == "/mnt/downloads/Movies/Sub/demo.mkv"


def test_apppush_notification_icon_validation_and_plugin_reference():
    """#7709: AppPush 仅接受合法 site:/plugin:/无凭据 HTTP(S) 图标引用，插件可生成规范引用。"""
    assert AppPushModule._notification_icon(Notification(icon="site:12")) == "site:12"
    assert AppPushModule._notification_icon(Notification(icon="plugin:Demo_Icon.png")) == "plugin:Demo_Icon.png"
    assert AppPushModule._notification_icon(Notification(icon="https://cdn.example.com/a.png")) == "https://cdn.example.com/a.png"
    assert AppPushModule._notification_icon(Notification(icon="https://user:pass@example.com/a.png")) is None
    assert AppPushModule._notification_icon(Notification(icon="plugin:../secret.png")) is None

    assert _PluginBase._plugin_notification_icon_reference("icons/my_plugin.png") == "plugin:my_plugin.png"
    assert _PluginBase._plugin_notification_icon_reference("https://example.com/icon.png") == "https://example.com/icon.png"
    assert _PluginBase._plugin_notification_icon_reference("") is None

# -*- coding: utf-8 -*-
"""
Telegram 官方 Rich Message（Bot API 10.1+）、彩色按钮与 Bot 交互面板专项单测。
"""

from __future__ import annotations

import contextlib
from types import SimpleNamespace
from unittest.mock import MagicMock, Mock, patch

import pytest

from app.api.endpoints.system import _send_test_notification
from app.chain import _subscribe_interaction
from app.chain.site import SiteChain, site_interaction_manager
from app.chain.subscribe import SubscribeChain
from app.core.context import Context, MediaInfo, TorrentInfo
from app.core.metainfo import MetaInfo
from app.helper.interaction import SlashInteractionManager
from app.modules.telegram import TelegramModule
from app.modules.telegram.rich import (
    build_inline_keyboard_dict,
    build_medias_rich_message,
    build_rich_message,
    build_torrents_rich_message,
    downgrade_rich_html_to_legacy_html,
    embed_buttons_into_rich_message,
    split_rich_message_payload,
)
from app.modules.telegram.telegram import Telegram, _resolve_transport_request
from app.schemas import NotificationConf
from app.schemas.system import TelegramNotificationConfig
from app.schemas.types import MediaType, MessageChannel


@contextlib.contextmanager
def _make_rich_telegram(**extra_kwargs):
    """创建已启用 Rich Message 且全程打桩 TeleBot / ImageHelper 的 Telegram 上下文。"""
    with patch("app.modules.telegram.telegram.TeleBot") as mock_telebot_cls, \
            patch("app.modules.telegram.telegram.ImageHelper") as mock_image_cls:
        bot = MagicMock()
        bot.get_me.return_value = MagicMock(username="rich_bot")
        bot.infinity_polling = lambda *args, **kwargs: None
        bot.stop_polling = lambda *args, **kwargs: None
        mock_telebot_cls.return_value = bot
        mock_image_cls.return_value.fetch_image.return_value = b"\x89PNG\r\n\x1a\nfake-png"
        tg = Telegram(
            TELEGRAM_TOKEN="123456:rich_token",
            TELEGRAM_CHAT_ID="998877",
            TELEGRAM_RICH_MESSAGE=True,
            **extra_kwargs,
        )
        try:
            yield tg
        finally:
            tg.stop()


# ---------------------------------------------------------------------------
# 1. Rich Message 渲染引擎（通知卡片 / 表格 / 折叠 / 媒体与种子 / 按钮）
# ---------------------------------------------------------------------------


def test_build_rich_message_renders_kv_notification_card_with_cover():
    """入库通知多行标题 + Emoji 键值应渲染为封面图 + 无衬线粗体标题 + 4 列紧凑网格表。"""
    payload, files = build_rich_message(
        title="📁 已入库1个文件\n现在就出发 (2023)",
        text=(
            "📺 集数： S04 E18\n"
            "🎭 类别： 综艺\n"
            "👥 小组： ADWeb\n"
            "⭐ 质量： TX  WEB-DL 2160p DDP 2.0\n"
            "💾 大小： 2.57G"
        ),
        image_bytes=b"\x89PNG\r\n\x1a\npayload",
    )

    html = payload["html"]
    assert html.startswith('<img src="tg://photo?id=cover"/>')
    assert "<p><b>📁 已入库1个文件</b><br><b>现在就出发 (2023)</b></p>" in html
    assert "<h3" not in html and "<h6" not in html
    assert "<table bordered striped compact>" in html
    assert "<code>S04 E18</code>" in html
    assert "<code>ADWeb</code>" in html
    assert '<td colspan="3"><code>TX WEB-DL 2160p DDP 2.0</code></td>' in html
    assert "<b>2.57G</b>" in html
    assert payload["media"] == [
        {"id": "cover", "media": {"type": "photo", "media": "attach://cover"}}
    ]
    assert files == {"cover": ("cover.png", b"\x89PNG\r\n\x1a\npayload", "image/png")}


def test_build_rich_message_expands_long_torrent_name_and_moves_time_to_footer():
    """超长跨行种子名应默认展开（无粉红 blockquote），普通时间戳下沉为 <footer>。"""
    payload, files = build_rich_message(
        title="📥 开始下载\n唐朝诡事录 (2022) S03E31-E32",
        text=(
            "\n🕒 时间： 2025-11-21 18:14:51\n"
            "🎭 类别： 国产剧\n"
            "🌐 站点： 天空\n"
            "🌟 质量： WEB-DL 2160p\n"
            "💾 大小： 1.68G\n"
            "📛 名称： \n"
            "Strange Tales of Tang Dynasty S03E31-E32 2025 2160p WEB-DL DDP5.1 H265-Pure@HDSWEB [内封简繁英字幕]"
        ),
    )

    assert files is None
    html = payload["html"]
    assert "<table bordered striped compact>" in html
    assert "<details>" not in html
    assert "<blockquote>" not in html
    assert "<hr/>\n<p><b>📛 名称</b>：<code>Strange Tales" in html
    assert "<footer>🕒 时间：2025-11-21 18:14:51</footer>" in html


def test_build_rich_message_download_card_expands_torrent_and_description_with_grid():
    """标准下载通知应把发布/免费时间放入表格，并在表格下方紧凑呈现「种子（超链接）→ 描述」。"""
    payload, _ = build_rich_message(
        title="国家宝藏 (2004) 开始下载",
        text=(
            "站点：观众\n"
            "质量：UHD BluRay DIY HDR 2160p\n"
            "大小：89.51G\n"
            "种子：National Treasure 2025 2160p UHD BluRay HEVC HDR TrueHD 7.1 Atmos-Nest@Audies\n"
            "发布时间：2026-12-04 21:35:10\n"
            "免费时间：2天12小时\n"
            "做种数：91\n"
            "促销：50%\n"
            "Hit&Run：否\n"
            "标签：官方 中字 官字组 DIY HDR10\n"
            "描述：国宝 / Kokuho / National Treasure【日版原盘 DIY / 中日双语字幕】【IG 菜单新增按钮】"
        ),
        torrent_link="https://audiences.me/details.php?id=9527",
    )

    html = payload["html"]
    assert "<details>" not in html
    assert "<h3" not in html and "<h6" not in html
    assert "<blockquote>" not in html
    assert "<footer>" not in html
    assert "<p><b>📥 国家宝藏 (2004)</b> · 开始下载</p>" in html
    assert "<table bordered striped compact>" in html
    assert "<tr><td>站点</td><td><b>观众</b></td><td>大小</td><td><b>89.51G</b></td></tr>" in html
    assert "<tr><td>免费时间</td><td>2天12小时</td><td>做种数</td><td><b>91</b></td></tr>" in html
    assert "<tr><td>促销</td><td><b>50%</b></td><td>Hit&amp;Run</td><td>否</td></tr>" in html
    assert '<tr><td>质量</td><td colspan="3"><code>UHD BluRay DIY HDR 2160p</code></td></tr>' in html
    assert '<tr><td>发布时间</td><td colspan="3">2026-12-04 21:35:10</td></tr>' in html
    assert (
        '<tr><td>标签</td><td colspan="3"><code>官方</code> <code>中字</code> <code>官字组</code> <code>DIY</code> <code>HDR10</code></td></tr>'
        in html
    )
    assert (
        '<hr/>\n<p><b>种子</b>：<a href="https://audiences.me/details.php?id=9527">'
        'National Treasure 2025 2160p UHD BluRay HEVC HDR TrueHD 7.1 Atmos-Nest@Audies</a>'
        '<br><b>描述</b>：国宝 / Kokuho / National Treasure【日版原盘 DIY / 中日双语字幕】【IG 菜单新增按钮】</p>'
        in html
    )
    # 表格在最前，紧接着是种子（超链接），描述位于种子正下方
    assert html.index("<table ") < html.index("<b>种子</b>：") < html.index("<b>描述</b>：")

    # 降级至经典 Telegram HTML 时 4 列行与种子超链接应保留可读输出
    legacy = downgrade_rich_html_to_legacy_html(html)
    assert "站点：<b>观众</b> · 大小：<b>89.51G</b>" in legacy
    assert "发布时间：2026-12-04 21:35:10" in legacy
    assert '<a href="https://audiences.me/details.php?id=9527">National Treasure' in legacy

    # Hit&Run 为「是」时应高亮警示，路径/错误字段仍折叠
    hr_payload, _ = build_rich_message(
        title="测试影片 (2025) 开始下载",
        text=(
            "站点：天空\n大小：12G\n做种数：5\nHit&Run：是\n"
            "保存路径：/downloads/movies/2025/very-long-directory-name-for-test"
        ),
    )
    assert "<b>⚠️ 是</b>" in hr_payload["html"]
    assert "<details><summary>保存路径</summary>" in hr_payload["html"]


def test_build_rich_message_parses_default_comma_organize_template():
    """默认单行逗号分隔入库模板应升级为结构化网格表并把失败文件收入详情块。"""
    payload, _ = build_rich_message(
        title="星际穿越 (2014) 已入库",
        text="评分：8.7，类型：电影，类别：科幻，质量：4K REMUX，共2个文件，大小：52.3G，以下文件处理失败：bonus.mkv",
    )

    html = payload["html"]
    assert "<p><b>🎬 星际穿越 (2014)</b> · 已入库</p>" in html
    assert "<table striped compact>" in html or "<table bordered striped compact>" in html
    assert "<b>8.7</b>" in html
    assert "<code>4K REMUX</code>" in html
    assert "<details><summary>⚠️ 处理失败</summary><p>bonus.mkv</p></details>" in html


def test_build_rich_message_upgrades_markdown_table_to_native_html_table():
    """含 Markdown 表格的消息应直接转为 Telegram 原生 <table> 而非等宽代码块。"""
    md_text = (
        "| ID | 名称 | 状态 |\n"
        "| :---: | :--- | ---: |\n"
        "| 499 | 心迷宫之三重罪 | 订阅中 |\n\n"
        "第 1/13 页，共 74 个订阅"
    )
    payload, _ = build_rich_message(title="订阅管理", text=md_text)

    html = payload["html"]
    assert '<table bordered striped compact>' in html
    assert '<th align="center">ID</th>' in html
    assert '<td align="left">心迷宫之三重罪</td>' in html
    assert "<footer>第 1/13 页，共 74 个订阅</footer>" in html


def test_build_rich_message_routes_freeform_markdown_and_explicit_html():
    """自由 Markdown 走原生 markdown 模式，显式 HTML 保留标签并转义标题。"""
    md_payload, _ = build_rich_message(
        title="AI 推荐",
        text="## 本周片单\n- **绝命毒师** — 评分 9.5\n- `4K HDR` 收藏推荐",
    )
    assert "markdown" in md_payload
    assert "**AI 推荐**" in md_payload["markdown"]

    html_payload, _ = build_rich_message(
        title="告警 <重要>",
        text="<blockquote>内容</blockquote><b>强调</b>",
        parse_mode="HTML",
    )
    assert "html" in html_payload
    assert "<p><b>告警 &lt;重要&gt;</b></p>" in html_payload["html"]
    assert "<blockquote>内容</blockquote><b>强调</b>" in html_payload["html"]


def test_build_medias_and_torrents_rich_messages():
    """媒体列表与种子列表应渲染原生 Rich HTML 对比表格并保留可点击外链。"""
    media = MediaInfo(type=MediaType.MOVIE, title="沙丘2", year="2024", tmdb_id=693134)
    media.vote_average = 8.4
    m_payload, m_files = build_medias_rich_message(
        "找到 1 部影片", [media], image_bytes=b"\xff\xd8\xff\xe0jpeg"
    )
    assert '<table bordered striped compact>' in m_payload["html"]
    assert "沙丘2 (2024)" in m_payload["html"]
    assert "⭐ 8.4" in m_payload["html"]
    assert m_files["cover"][0] == "cover.jpg"

    torrent = TorrentInfo(
        site_name="观众",
        title="Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.Atmos-ADWeb",
        page_url="https://example.com/details/1",
        size=18 * 1024**3,
        seeders=120,
        uploadvolumefactor=1.0,
        downloadvolumefactor=0.0,
    )
    ctx = Context(media_info=media, torrent_info=torrent, meta_info=MetaInfo(torrent.title))
    t_payload, _ = build_torrents_rich_message("资源列表", [ctx])
    assert '<table bordered striped compact>' in t_payload["html"]
    assert "观众" in t_payload["html"]
    assert "https://example.com/details/1" in t_payload["html"]
    assert "120↑" in t_payload["html"]


def test_split_rich_message_payload_keeps_balanced_html_and_single_media():
    """超长 Rich HTML 切分后每段不超过上限、标签闭合且仅首段带附件。"""
    long_html = "<h3>长报告</h3>\n" + "".join(f"<p>第 {i} 行内容：{'A' * 80}</p>\n" for i in range(60))
    payload = {
        "html": '<img src="tg://photo?id=cover"/>\n' + long_html,
        "media": [{"id": "cover", "media": {"type": "photo", "media": "attach://cover"}}],
    }
    files = {"cover": ("cover.jpg", b"img", "image/jpeg")}
    segments = split_rich_message_payload(payload, files, max_chars=1200)

    assert len(segments) >= 4
    assert segments[0][1] is files
    assert segments[0][0].get("media")
    for idx, (seg_payload, seg_files) in enumerate(segments):
        assert len(seg_payload["html"]) <= 1200
        assert seg_payload["html"].count("<p>") == seg_payload["html"].count("</p>")
        if idx > 0:
            assert seg_files is None
            assert "media" not in seg_payload


def test_build_inline_keyboard_dict_styles_copy_text_and_fallback():
    """InlineKeyboard 应透传合法 style/copy_text/disabled，并在降级模式下安全剥离。"""
    buttons = [
        [
            {"text": "搜索", "callback_data": "cb:search", "style": "primary"},
            {"text": "删除", "callback_data": "cb:del", "style": "danger"},
            {"text": "非法样式", "callback_data": "cb:other", "style": "rainbow"},
        ],
        [
            {"text": "复制 ID", "copy_text": {"text": "499"}, "callback_data": "cb:copy"},
            {"text": "仅复制", "copy_text": "only-copy"},
            {"text": "1 / 3", "disabled": True},
        ],
    ]

    full = build_inline_keyboard_dict(buttons, allow_extended=True)["inline_keyboard"]
    assert full[0][0]["style"] == "primary"
    assert full[0][1]["style"] == "danger"
    assert "style" not in full[0][2]
    assert full[1][0]["copy_text"] == {"text": "499"}
    assert full[1][1]["copy_text"] == {"text": "only-copy"}
    assert full[1][2] == {"text": "1 / 3", "disabled": {}}

    degraded = build_inline_keyboard_dict(buttons, allow_extended=False)["inline_keyboard"]
    assert all("style" not in btn and "copy_text" not in btn and "disabled" not in btn for row in degraded for btn in row)
    # 带备用 callback_data 的 copy_text 按钮优雅退化为 callback 按钮，纯 copy_text/disabled 被跳过
    assert [btn["text"] for btn in degraded[1]] == ["复制 ID"]
    assert degraded[1][0]["callback_data"] == "cb:copy"


# ---------------------------------------------------------------------------
# 2. Telegram 客户端 Rich API 传输、原地编辑、自动降级与 429 恢复
# ---------------------------------------------------------------------------


def test_telegram_module_enables_rich_message_by_default_and_respects_opt_out():
    """TelegramModule._create_client 默认开启 Rich Message，显式设 False 可关闭。"""
    with patch("app.modules.telegram.telegram.TeleBot") as mock_telebot:
        bot = MagicMock()
        bot.get_me.return_value = MagicMock(username="mp_bot")
        bot.infinity_polling = lambda *a, **kw: None
        mock_telebot.return_value = bot

        default_client = TelegramModule._create_client(
            NotificationConf(
                name="tg-default",
                type="telegram",
                enabled=True,
                config={"TELEGRAM_TOKEN": "1:tok1", "TELEGRAM_CHAT_ID": "100"},
            )
        )
        opted_out_client = TelegramModule._create_client(
            NotificationConf(
                name="tg-classic",
                type="telegram",
                enabled=True,
                config={
                    "TELEGRAM_TOKEN": "2:tok2",
                    "TELEGRAM_CHAT_ID": "100",
                    "TELEGRAM_RICH_MESSAGE": False,
                },
            )
        )
        try:
            assert default_client.rich_message_enabled is True
            assert opted_out_client.rich_message_enabled is False
        finally:
            default_client.stop()
            opted_out_client.stop()


def test_telegram_send_and_edit_rich_message_via_post_body():
    """开启 Rich Message 时，send_msg 与 edit_msg 走 POST body 并正确上传 attach://cover。"""
    with _make_rich_telegram() as tg:
        captured_calls = []

        def fake_call(method_name, payload, files=None):
            captured_calls.append((method_name, payload, files))
            return {"message_id": 701, "chat": {"id": 998877}}

        with patch.object(tg, "_call_telegram_api", side_effect=fake_call):
            sent = tg.send_msg(
                title="📁 已入库1个文件\n现在就出发 (2023)",
                text="📺 集数：S04 E18\n💾 大小：2.57G",
                image="https://image.tmdb.org/t/p/w500/demo.jpg",
                buttons=[[{"text": "重试", "callback_data": "retry", "style": "primary"}]],
            )
            edited = tg.edit_msg(
                chat_id="998877",
                message_id=701,
                title="📋 订阅管理",
                text="<table bordered striped compact><tr><td>499</td></tr></table>",
                parse_mode="HTML",
                buttons=[[{"text": "关闭", "callback_data": "close", "style": "danger"}]],
            )

        assert sent == {"success": True, "message_id": 701, "chat_id": 998877}
        assert edited is True
        assert captured_calls[0][0] == "sendRichMessage"
        # Rich HTML 模式下按钮应以内置 <tg-button-row> 胶囊嵌入气泡，不再外挂大块 reply_markup
        assert "reply_markup" not in captured_calls[0][1]
        assert '<tg-button-row><tg-button type="callback_data" style="primary" data="retry">重试</tg-button></tg-button-row>' in captured_calls[0][1]["rich_message"]["html"]
        assert "cover" in captured_calls[0][2]
        assert captured_calls[1][0] == "editMessageText"
        assert "rich_message" in captured_calls[1][1]
        assert "text" not in captured_calls[1][1]
        assert "reply_markup" not in captured_calls[1][1]
        assert '<tg-button-row><tg-button type="callback_data" style="danger" data="close">关闭</tg-button></tg-button-row>' in captured_calls[1][1]["rich_message"]["html"]
        tg.bot.send_photo.assert_not_called()
        tg.bot.send_message.assert_not_called()


def test_embed_buttons_and_downgrade_rich_html_to_legacy():
    """内置胶囊按钮应插入 <footer> 之前；降级至经典 HTML 时应安全剥离 table/tg-button 等专属标签。"""
    base = {
        "html": (
            '<h3>订阅管理</h3>\n'
            '<table bordered striped compact><tr><th>ID</th><th>名称</th></tr>'
            '<tr><td><code>1</code></td><td><tg-button type="callback_data" style="link" data="subscribes:r1:detail:1">谷雨</tg-button></td></tr></table>\n'
            '<footer>第 1 / 1 页</footer>'
        )
    }
    embedded, ok = embed_buttons_into_rich_message(
        base,
        [[{"text": "全量搜索", "callback_data": "subscribes:r1:search-all", "style": "primary"}]],
    )
    assert ok is True
    html_out = embedded["html"]
    assert html_out.index("<tg-button-row>") < html_out.index("<footer>")

    legacy = downgrade_rich_html_to_legacy_html(html_out)
    assert "<table" not in legacy
    assert "<tg-button" not in legacy
    assert "<footer" not in legacy
    assert "<b>订阅管理</b>" in legacy
    assert "<b>谷雨</b>" in legacy
    assert "<i>第 1 / 1 页</i>" in legacy


def test_telegram_rich_message_404_falls_back_to_classic_and_enters_cooldown():
    """旧版 Bot API 返回 404 时应自动降级传统发送并进入冷却，不再重复试探 404。"""
    with _make_rich_telegram() as tg:
        tg.bot.send_message.return_value = SimpleNamespace(
            message_id=88, chat=SimpleNamespace(id="998877")
        )
        api_mock = Mock(side_effect=RuntimeError("Error code: 404. Description: Not Found: method not found"))
        with patch.object(tg, "_call_telegram_api", api_mock):
            res1 = tg.send_msg(title="标题1", text="正文1")
            res2 = tg.send_msg(title="标题2", text="正文2")

        assert res1 == {"success": True, "message_id": 88, "chat_id": "998877"}
        assert res2 == {"success": True, "message_id": 88, "chat_id": "998877"}
        # 仅首条试探一次 sendRichMessage，第二条在冷却期内直接走传统接口
        assert api_mock.call_count == 1
        assert tg.bot.send_message.call_count == 2


def test_telegram_rich_message_image_rejection_retries_without_media():
    """Rich Message 内嵌图片被拒时，应剥离图片后重试纯富文本而非直接退回传统模式。"""
    with _make_rich_telegram() as tg:
        calls = []

        def fake_call(method_name, payload, files=None):
            calls.append((method_name, payload, files))
            if files:
                raise RuntimeError("Bad Request: PHOTO_INVALID_DIMENSIONS")
            return {"message_id": 91, "chat": {"id": 998877}}

        with patch.object(tg, "_call_telegram_api", side_effect=fake_call):
            res = tg.send_msg(
                title="入库成功",
                text="📺 集数：S01E01\n💾 大小：2.1G",
                image="https://example.com/bad.jpg",
            )

        assert res == {"success": True, "message_id": 91, "chat_id": 998877}
        assert len(calls) == 2
        assert calls[0][2] is not None
        assert calls[1][2] is None
        assert "<img " not in calls[1][1]["rich_message"]["html"]
        tg.bot.send_message.assert_not_called()


def test_telegram_rich_message_429_recovers_and_does_not_double_fallback():
    """Rich Message 遇预算内 429 时按 retry_after 等待恢复；超预算时直接返回失败不重复打传统通道。"""
    with _make_rich_telegram() as tg:
        now = [100.0]
        slept = []

        def fake_sleep(sec):
            slept.append(sec)
            now[0] += sec

        with patch.object(
            tg,
            "_call_telegram_api",
            side_effect=[
                RuntimeError("Error code: 429. Description: Too Many Requests: retry after 4"),
                {"message_id": 99, "chat": {"id": 998877}},
            ],
        ), patch("app.modules.telegram.telegram.time.monotonic", side_effect=lambda: now[0]), patch(
            "app.modules.telegram.telegram.time.sleep", side_effect=fake_sleep
        ):
            res = tg.send_msg(title="恢复测试", text="内容")

        assert res == {"success": True, "message_id": 99, "chat_id": 998877}
        assert slept == [4.0]
        tg.bot.send_message.assert_not_called()


def test_telegram_operations_preserve_token_transport_config():
    """回归：调用 edit_msg / answer_callback_query / register_commands 不得误删 token 专属 API_URL。"""
    with _make_rich_telegram(API_URL="https://custom-tg.example") as tg:
        tg._rich_message_enabled = False
        tg.bot.edit_message_text.return_value = True
        tg.edit_msg(chat_id="998877", message_id=10, text="hi")
        tg.answer_callback_query(callback_query_id="cb1")
        tg.register_commands({"/subscribes": {"description": "订阅管理"}})

        resolved_url, resolved_proxy = _resolve_transport_request(
            "https://api.telegram.org/bot123456:rich_token/sendMessage", {"http": "x"}
        )
        assert resolved_url == "https://custom-tg.example/bot123456:rich_token/sendMessage"
        assert resolved_proxy is None


# ---------------------------------------------------------------------------
# 3. /subscribes & /sites 原生 Rich Table 与单条点选交互状态机
# ---------------------------------------------------------------------------


def test_subscribe_rich_interaction_detail_toggle_search_delete_and_acl(monkeypatch):
    """验证 /subscribes 原生表格、点选详情、暂停恢复、单条搜索、二次确认删除及普通用户越权拦截。"""
    sub_admin = SimpleNamespace(
        id=499,
        name="心迷宫之三重罪",
        year="2026",
        type=MediaType.MOVIE.value,
        season=None,
        total_episode=None,
        lack_episode=None,
        state="R",
        username="admin",
        best_version=0,
        backdrop="https://image.tmdb.org/t/p/w780/demo.jpg",
        poster=None,
        description="悬疑电影简介",
        include="2160p",
        exclude="HDR",
        quality=None,
        resolution="2160p",
        effect=None,
        keyword=None,
        last_update="2026-12-06",
        tmdbid=1,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="1",
        to_dict=lambda: {"id": 499, "name": "心迷宫之三重罪"},
    )
    sub_bob = SimpleNamespace(
        id=501,
        name="Bob的剧集",
        year="2025",
        type=MediaType.TV.value,
        season=2,
        total_episode=12,
        lack_episode=4,
        state="R",
        username="bob",
        best_version=1,
        backdrop=None,
        poster="https://image.tmdb.org/t/p/w500/bob.jpg",
        description=None,
        include=None,
        exclude=None,
        quality=None,
        resolution=None,
        effect=None,
        keyword=None,
        last_update=None,
        tmdbid=2,
        doubanid=None,
        bangumiid=None,
        anilistid=None,
        media_source="themoviedb",
        media_id="2",
        to_dict=lambda: {"id": 501, "name": "Bob的剧集"},
    )
    store = {499: sub_admin, 501: sub_bob}

    class _StubSubOper:
        def list(self):
            return list(store.values())

        def list_by_username(self, uname):
            return [s for s in store.values() if s.username == uname]

        def get(self, sid):
            return store.get(sid)

        def update(self, sid, payload):
            if sid in store and "state" in payload:
                store[sid].state = payload["state"]
            return store.get(sid)

        def delete(self, sid):
            store.pop(sid, None)

    class _StubUserOper:
        def get_name(self, **kw):
            uid = str(kw.get("telegram_userid") or "")
            return {"10001": "admin", "20002": "bob"}.get(uid)

        def get_by_name(self, name):
            if name == "admin":
                return SimpleNamespace(name="admin", is_superuser=True, is_active=True, settings={})
            if name == "bob":
                return SimpleNamespace(name="bob", is_superuser=False, is_active=True, settings={})
            return None

        def list(self):
            return []

    monkeypatch.setattr(_subscribe_interaction, "subscribe_interaction_manager", SlashInteractionManager())
    monkeypatch.setattr(_subscribe_interaction, "UserOper", _StubUserOper)
    monkeypatch.setattr(_subscribe_interaction.settings, "SUPERUSER", "admin")
    monkeypatch.setattr(
        _subscribe_interaction,
        "eventmanager",
        SimpleNamespace(send_event=Mock()),
    )
    monkeypatch.setattr(
        _subscribe_interaction,
        "MoviePilotServerHelper",
        SimpleNamespace(sub_done_async=Mock()),
    )

    rendered = []
    monkeypatch.setattr(
        _subscribe_interaction,
        "update_or_post_message",
        lambda **kwargs: rendered.append(SimpleNamespace(**kwargs)),
    )

    chain = object.__new__(SubscribeChain)
    chain.post_message = Mock()
    chain.search = Mock()
    chain.refresh = Mock()
    chain.check = Mock()

    # 1) 管理员打开 /subscribes：渲染原生 HTML 表格（名称行内可点）+ 极简克制胶囊按钮
    _subscribe_interaction.remote_list(
        chain, channel=MessageChannel.Telegram, userid="10001", source="tg", subscribe_oper_cls=_StubSubOper
    )
    list_msg = rendered[-1]
    assert list_msg.parse_mode == "HTML"
    assert '<table bordered striped compact>' in list_msg.text
    assert "心迷宫之三重罪" in list_msg.text
    assert "S02 8/12" in list_msg.text
    req = _subscribe_interaction.subscribe_interaction_manager.get_by_user("10001")
    assert f'<tg-button type="callback_data" style="link" data="subscribes:{req.request_id}:detail:499">心迷宫之三重罪</tg-button>' in list_msg.text
    all_btns = [btn for row in list_msg.buttons for btn in row]
    assert any(b.get("style") == "primary" for b in all_btns)
    assert any(b.get("style") == "danger" for b in all_btns)
    assert not any(b.get("style") == "success" for b in all_btns)

    # 2) 点选条目进入详情页：内嵌封面图 + copy_text 复制 ID + 折叠规则简介
    handled = _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:detail:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    assert handled is True
    detail_msg = rendered[-1]
    assert detail_msg.image == "https://image.tmdb.org/t/p/w780/demo.jpg"
    assert "<details><summary>规则与简介</summary>" in detail_msg.text
    detail_btns = [btn for row in detail_msg.buttons for btn in row]
    assert any(b.get("copy_text") == {"text": "499"} for b in detail_btns)

    # 3) 一键暂停再恢复 + 原地反馈
    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:item-toggle:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    assert store[499].state == "S"
    assert "已暂停订阅" in rendered[-1].text

    # 暂停态点击搜索应友好阻断
    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:item-search:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    chain.search.assert_not_called()
    assert "已暂停" in rendered[-1].text

    # 恢复后搜索生效
    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:item-toggle:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    assert store[499].state == "R"
    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:item-search:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    chain.search.assert_called_once_with(sid=499, manual=True)

    # 4) 普通用户 bob 伪造回调越权访问/删除管理员订阅 499 必须被阻断
    _subscribe_interaction.remote_list(
        chain, channel=MessageChannel.Telegram, userid="20002", source="tg", subscribe_oper_cls=_StubSubOper
    )
    bob_req = _subscribe_interaction.subscribe_interaction_manager.get_by_user("20002")
    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{bob_req.request_id}:item-cfmdel:499",
        MessageChannel.Telegram,
        "tg",
        "20002",
        "bob",
        original_message_id=20,
        original_chat_id="20002",
        subscribe_oper_cls=_StubSubOper,
    )
    assert 499 in store
    assert "无操作权限" in rendered[-1].text

    # 5) 管理员执行二次确认删除
    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:item-askdel:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    assert "确认删除" in rendered[-1].text
    assert 499 in store

    _subscribe_interaction.handle_callback_interaction(
        chain,
        f"subscribes:{req.request_id}:item-cfmdel:499",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=10,
        original_chat_id="10001",
        subscribe_oper_cls=_StubSubOper,
    )
    assert 499 not in store
    assert "已删除订阅：心迷宫之三重罪" in rendered[-1].text


def test_site_rich_interaction_detail_and_one_click_toggle(monkeypatch):
    """验证 /sites 原生 Rich 表格、站点详情卡与一键启停回调。"""
    site_store = {
        1: SimpleNamespace(
            id=1, name="观众", is_active=True, cookie="c=1", render=False, domain="audiences.me", url="https://audiences.me"
        ),
    }

    class _StubSiteOper:
        def list(self):
            return list(site_store.values())

        def get(self, sid):
            return site_store.get(sid)

        def update(self, sid, payload):
            if sid in site_store and "is_active" in payload:
                site_store[sid].is_active = payload["is_active"]
            return site_store.get(sid)

    site_interaction_manager.clear()
    monkeypatch.setattr("app.chain.site.SiteOper", _StubSiteOper)
    rendered = []
    monkeypatch.setattr(
        "app.chain.site.update_or_post_message",
        lambda **kwargs: rendered.append(SimpleNamespace(**kwargs)),
    )

    chain = SiteChain.__new__(SiteChain)
    chain._button_page_size = 6
    chain._text_page_size = 10
    chain.post_message = Mock()
    chain.remote_list(channel=MessageChannel.Telegram, userid="10001", source="tg")

    assert rendered[-1].parse_mode == "HTML"
    assert '<table bordered striped compact>' in rendered[-1].text
    req = site_interaction_manager.get_by_user("10001")
    chain.handle_callback_interaction(
        f"sites:{req.request_id}:detail:1",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=30,
        original_chat_id="10001",
    )
    assert "观众" in rendered[-1].title

    chain.handle_callback_interaction(
        f"sites:{req.request_id}:toggle:1",
        MessageChannel.Telegram,
        "tg",
        "10001",
        "admin",
        original_message_id=30,
        original_chat_id="10001",
    )
    assert site_store[1].is_active is False
    assert "已禁用站点：观众" in rendered[-1].text
    site_interaction_manager.clear()


# ---------------------------------------------------------------------------
# 4. 配置 Schema 与系统测试通知 Rich Message 降级验证
# ---------------------------------------------------------------------------


def test_telegram_notification_config_and_test_endpoint_rich_fallback():
    """TelegramNotificationConfig 默认开启 Rich Message；测试通知遇 404 自动回退 sendMessage。"""
    cfg_default = TelegramNotificationConfig(TELEGRAM_TOKEN="1:abc", TELEGRAM_CHAT_ID="123")
    assert cfg_default.TELEGRAM_RICH_MESSAGE is True
    cfg_off = TelegramNotificationConfig(
        TELEGRAM_TOKEN="1:abc", TELEGRAM_CHAT_ID="123", TELEGRAM_RICH_MESSAGE=False
    )
    assert cfg_off.TELEGRAM_RICH_MESSAGE is False

    conf = NotificationConf(
        name="测试TG",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "1:abc", "TELEGRAM_CHAT_ID": "123", "TELEGRAM_RICH_MESSAGE": True},
    )

    # 1) sendRichMessage 直接成功
    rich_ok_resp = SimpleNamespace(
        ok=True, status_code=200, content=b'{"ok":true}', json=lambda: {"ok": True}
    )
    with patch("app.api.endpoints.system.requests.post", return_value=rich_ok_resp) as post_mock:
        ok, err = _send_test_notification(conf)
    assert ok is True and err is None
    assert post_mock.call_args.args[0].endswith("/sendRichMessage")

    # 2) sendRichMessage 404 时自动回退 sendMessage 并成功
    rich_404 = SimpleNamespace(
        ok=False, status_code=404, content=b'{"ok":false}', json=lambda: {"ok": False}
    )
    classic_ok = SimpleNamespace(
        ok=True, status_code=200, content=b'{"ok":true}', json=lambda: {"ok": True}
    )
    with patch(
        "app.api.endpoints.system.requests.post", side_effect=[rich_404, classic_ok]
    ) as post_mock:
        ok, err = _send_test_notification(conf)
    assert ok is True and err is None
    assert post_mock.call_args_list[0].args[0].endswith("/sendRichMessage")
    assert post_mock.call_args_list[1].args[0].endswith("/sendMessage")


def test_subscribe_added_legacy_template_repair_and_rich_summary_rendering():
    """历史仅含 title 的默认 subscribeAdded 模板自动补全正文，用户自定义模板不被覆盖；简介以引用块直接呈现。"""
    from app.helper.message import MessageTemplateHelper, TemplateHelper

    legacy = {
        "subscribeAdded": "{'title': '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅'}"
    }
    repaired, changed = MessageTemplateHelper.repair_legacy_templates(legacy)
    assert changed is True
    assert "'text':" in repaired["subscribeAdded"]

    # 用户自定义精简模板不得被覆盖
    custom = {"subscribeAdded": "{'title': '自定义 {{ title_year }}'}"}
    unchanged, changed_custom = MessageTemplateHelper.repair_legacy_templates(custom)
    assert changed_custom is False
    assert unchanged["subscribeAdded"] == custom["subscribeAdded"]

    # 用补全后的模板渲染订阅通知并转换为 Rich Message，验证类型/评分/来自用户/演员在表内、简介直接引用展示
    rendered = TemplateHelper().render(
        template_content=repaired["subscribeAdded"],
        title_year="悲惨世界 (2026)",
        type="电影",
        category="欧美电影",
        vote_average=8.4,
        username="admin",
        actors="文森特·林顿、塔哈·拉希姆",
        overview="改编自雨果同名传世名著，讲述冉·阿让在动荡年代里的救赎与抗争。",
    )
    assert isinstance(rendered, dict)
    assert rendered["title"] == "悲惨世界 (2026) 已添加订阅"
    assert "类型：电影" in rendered["text"]
    assert "简介：改编自雨果" in rendered["text"]

    payload, _ = build_rich_message(title=rendered["title"], text=rendered["text"])
    html = payload["html"]
    assert "<p><b>📌 悲惨世界 (2026)</b> · 已添加订阅</p>" in html
    assert "<table bordered striped compact>" in html
    assert "<td>类型</td><td><b>电影</b></td>" in html
    assert "<b>8.4</b>" in html
    assert "<hr/>\n<p><b>简介</b><br>改编自雨果同名传世名著，讲述冉·阿让在动荡年代里的救赎与抗争。</p>" in html

    # subscribeComplete 首行逗号双键值也能正常拆分渲染为网格卡片
    complete_payload, _ = build_rich_message(
        title="沙丘2 (2024) 已完成订阅",
        text="评分：8.5，来自用户：admin\n演员：提莫西·查拉梅、赞达亚\n简介：保罗与弗雷曼人联手反击。",
    )
    assert "<p><b>✅ 沙丘2 (2024)</b> · 已完成订阅</p>" in complete_payload["html"]
    assert "<td>评分</td><td><b>8.5</b></td>" in complete_payload["html"]
    assert "<td>来自用户</td><td><b>admin</b></td>" in complete_payload["html"]
    assert "<hr/>\n<p><b>简介</b><br>保罗与弗雷曼人联手反击。</p>" in complete_payload["html"]

    # 超长简介（>360 字）仍自动收入 <details> 折叠
    long_overview = "这是一段非常长的剧情简介。" * 35
    payload_long, _ = build_rich_message(
        title="长简介电影 (2026) 已添加订阅",
        text=f"类型：电影\n来自用户：admin\n简介：{long_overview}",
    )
    assert "<details><summary>简介</summary>" in payload_long["html"]


def test_custom_telegram_rich_html_template_validation_render_and_dispatch():
    """通知模板支持 telegram_rich_html / telegram_rich_markdown 字段白名单校验、渲染并原样发送至 Telegram。"""
    from app.api.endpoints import system as system_endpoint
    from app.helper.message import MessageTemplateHelper
    from app.schemas.message import Notification
    from app.schemas.types import ContentType, SystemConfigKey

    tpl_content = (
        "{\n"
        "    'title': '{{ title_year }} 开始下载',\n"
        "    'text': '站点：{{ site_name }}\\n种子：{{ torrent_title }}',\n"
        "    'telegram_rich_html': '<p><b>{{ title_year | e }}</b></p>'\n"
        "                          '<p>站点：<b>{{ site_name | e }}</b></p>'\n"
        "                          '<hr/><p><code>{{ torrent_title | e }}</code></p>'\n"
        "}"
    )

    # 1) 系统设置保存校验允许 telegram_rich_html / telegram_rich_markdown / parse_mode
    validated = system_endpoint._validate_setting_value(
        SystemConfigKey.NotificationTemplates.value,
        {"downloadAdded": tpl_content},
    )
    assert validated == {"downloadAdded": tpl_content}

    # 2) MessageTemplateHelper 渲染后同时保留纯文本 title/text 与 telegram_rich_html
    notice = Notification(ctype=ContentType.DownloadAdded)
    with patch.object(MessageTemplateHelper, "_get_template", return_value=tpl_content):
        rendered_notice = MessageTemplateHelper.render(
            notice,
            title_year="胡迪尼 (2014) S01",
            site_name="观众",
            torrent_title="Houdini <2014> & DIY@Audies",
        )
    assert rendered_notice.title == "胡迪尼 (2014) S01 开始下载"
    assert "站点：观众" in rendered_notice.text
    assert rendered_notice.telegram_rich_html == (
        "<p><b>胡迪尼 (2014) S01</b></p>"
        "<p>站点：<b>观众</b></p>"
        "<hr/><p><code>Houdini &lt;2014&gt; &amp; DIY@Audies</code></p>"
    )

    # 3) build_rich_message 原样采用 rich_html（自动前置封面图、不叠加 <h3> 或改写表格）
    payload, files = build_rich_message(
        title=rendered_notice.title,
        text=rendered_notice.text,
        image_bytes=b"\x89PNG\r\n\x1a\nfake",
        rich_html=rendered_notice.telegram_rich_html,
    )
    assert payload["html"] == '<img src="tg://photo?id=cover"/>\n' + rendered_notice.telegram_rich_html
    assert files is not None

    # 若用户模板自行放置了 <img>，不再重复追加顶部封面图
    custom_img_html = '<figure><img src="tg://photo?id=cover"/><figcaption>自定义</figcaption></figure>'
    payload_custom_img, _ = build_rich_message(
        title="忽略标题",
        text="忽略纯文本",
        image_bytes=b"\x89PNG\r\n\x1a\nfake",
        rich_html=custom_img_html,
    )
    assert payload_custom_img["html"] == custom_img_html

    # 4) Telegram.send_msg 发送自定义 rich_html 时直接透传 sendRichMessage
    with _make_rich_telegram() as tg:
        with patch.object(tg, "_call_telegram_api", return_value={"message_id": 88, "chat": {"id": 998877}}) as api_mock:
            res = tg.send_msg(
                title=rendered_notice.title,
                text=rendered_notice.text,
                rich_html=rendered_notice.telegram_rich_html,
            )
    assert res and res["success"] is True
    assert api_mock.call_args.args[0] == "sendRichMessage"
    assert api_mock.call_args.args[1]["rich_message"]["html"] == rendered_notice.telegram_rich_html


def test_notification_template_dual_editor_and_movie_tv_test_dispatch():
    """双模板拆分/合并无损往返，测试通知支持电影（天气之子）与剧集（四月是你的谎言）及普通/Rich 双模式。"""
    from app.api.endpoints import system as system_endpoint
    from app.helper.notification_template_editor import (
        merge_notification_template_parts,
        render_template_test_preview,
        send_template_test_to_telegram,
        split_notification_template_parts,
    )

    plain_tpl = (
        "{\n"
        "    'title': '{{ title_year }}{% if season_episode %} {{ season_episode }}{% endif %} 开始下载',\n"
        "    'text': '站点：{{ site_name }}\\n种子：{{ torrent_title }}'\n"
        "}"
    )
    rich_tpl = "<p><b>📥 {{ title_year | e }}</b></p><p><code>{{ torrent_title | e }}</code></p>"

    # 1) 合并与拆分无损往返；清空 rich_html 时完全保留普通模板原文本
    merged = merge_notification_template_parts(
        plain_tpl,
        rich_tpl,
        safety_validator=system_endpoint._validate_jinja2_template_safety,
    )
    split_plain, split_rich = split_notification_template_parts(merged)
    assert split_rich == rich_tpl
    assert "telegram_rich_html" not in split_plain
    assert merge_notification_template_parts(plain_tpl, "") == plain_tpl

    # 2) 电影与剧集样本均使用脱敏样例，并从本地 TMDB 缓存随机获取海报/剧照
    fake_tmdb_items = [
        {
            "key": "movie-1",
            "tmdb_id": 1001,
            "title": "缓存电影A",
            "year": "2024",
            "media_type": "movie",
            "backdrop_path": "/cached_movie_bg_1.jpg",
            "poster_path": "/cached_movie_poster_1.jpg",
        },
        {
            "key": "movie-2",
            "tmdb_id": 1002,
            "title": "缓存电影B",
            "year": "2025",
            "media_type": "movie",
            "backdrop_path": "/cached_movie_bg_2.jpg",
            "poster_path": "/cached_movie_poster_2.jpg",
        },
        {
            "key": "tv-1",
            "tmdb_id": 2001,
            "title": "缓存剧集A",
            "year": "2024",
            "media_type": "tv",
            "backdrop_path": "/cached_tv_bg_1.jpg",
            "poster_path": "/cached_tv_poster_1.jpg",
        },
    ]
    with patch("app.modules.themoviedb.tmdb_cache.TmdbCache.list_items", return_value=fake_tmdb_items), \
            patch("app.helper.notification_template_editor.random.choice", side_effect=lambda seq: seq[-1]):
        movie_preview = render_template_test_preview(
            "downloadAdded",
            plain_tpl,
            rich_tpl,
            media_kind="movie",
            mode="rich",
            safety_validator=system_endpoint._validate_jinja2_template_safety,
        )
        tv_preview = render_template_test_preview(
            "downloadAdded",
            plain_tpl,
            rich_tpl,
            media_kind="tv",
            mode="plain",
            safety_validator=system_endpoint._validate_jinja2_template_safety,
        )

    assert movie_preview["sample_label"] == "示例电影 (2024)"
    assert "示例电影 (2024)" in movie_preview["title"]
    assert "示例站点" in movie_preview["text"]
    assert "观众" not in movie_preview["text"]
    assert "cached_movie_bg_2.jpg" in movie_preview["image"]
    assert "Sample.Movie.2024" in movie_preview["telegram_rich_html"]
    assert "Audies" not in movie_preview["telegram_rich_html"]
    assert movie_preview["torrent_link"] == "https://example.com/sample/movie"
    assert not MetaInfo("Sample.Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.HDR").resource_term.startswith(" ")

    assert tv_preview["sample_label"] == "示例剧集 (2024)"
    assert "示例剧集 (2024)" in tv_preview["title"]
    assert "S01E01-E12" in tv_preview["title"]
    assert "示例站点" in tv_preview["text"]
    assert "观众" not in tv_preview["text"]
    assert "cached_tv_bg_1.jpg" in tv_preview["image"]
    assert "VCB-Studio" not in tv_preview["text"]
    assert tv_preview["torrent_link"] == "https://example.com/sample/tv"
    assert tv_preview["telegram_rich_html"] is None

    # 3) Rich 模式走 sendRichMessage，普通模式走 sendPhoto / sendMessage
    tg_conf = NotificationConf(
        name="TG测试",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "1:abc", "TELEGRAM_CHAT_ID": "123"},
    )
    ok_resp = SimpleNamespace(ok=True, status_code=200, content=b'{"ok":true}', json=lambda: {"ok": True})
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", return_value=ok_resp) as post_mock:
        ok_rich, err_rich = send_template_test_to_telegram(tg_conf, movie_preview, mode="rich")
        assert ok_rich is True and err_rich is None
        assert post_mock.call_args.args[0].endswith("/sendRichMessage")

        ok_plain, err_plain = send_template_test_to_telegram(tg_conf, tv_preview, mode="plain")
        assert ok_plain is True and err_plain is None
        assert post_mock.call_args.args[0].endswith("/sendPhoto")

    # 4) 直接端到端校验 FastAPI get/save_notification_template 路由函数（防止 SystemConfigOper 方法误用）
    import asyncio

    store: dict = {"downloadAdded": plain_tpl}

    class _FakeSystemConfigOper:
        def get(self, key):
            return dict(store)

        async def async_set(self, key, value):
            store.clear()
            store.update(value)
            return True

    with patch("app.api.endpoints.system.SystemConfigOper", _FakeSystemConfigOper):
        # 未自定义 Rich HTML 时默认不留空，按普通模板实时转译并标记 rich_is_generated=True
        got = asyncio.run(system_endpoint.get_notification_template("downloadAdded", _=None))
        assert got.success is True
        assert got.data["plain_template"] == plain_tpl
        assert got.data["rich_is_generated"] is True
        assert "<a href=\"{{ page_url | e }}\">" in got.data["rich_html"]

        transpiled = asyncio.run(
            system_endpoint.transpile_notification_template(
                system_endpoint.NotificationTemplateTranspilePayload(
                    template_type="downloadAdded",
                    plain_template=plain_tpl,
                ),
                _=None,
            )
        )
        assert transpiled.success is True
        assert transpiled.data["rich_html"] == got.data["rich_html"]

        saved = asyncio.run(
            system_endpoint.save_notification_template(
                "downloadAdded",
                system_endpoint.NotificationTemplateSavePayload(
                    plain_template=plain_tpl,
                    rich_html=rich_tpl,
                ),
                _=None,
            )
        )
        assert saved.success is True
        got_after = asyncio.run(system_endpoint.get_notification_template("downloadAdded", _=None))
        assert got_after.data["rich_html"] == rich_tpl
        assert got_after.data["rich_is_generated"] is False
        assert "telegram_rich_html" not in got_after.data["plain_template"]


# ---------------------------------------------------------------------------
# 5. 通知模板权威语法检测引擎（Telegram Rich HTML 白名单、AST 安全、双样例渲染与接口门禁）
# ---------------------------------------------------------------------------


def test_validate_telegram_rich_html_whitelist_nesting_protocols_warnings_and_limit():
    """validate_telegram_rich_html 应严格校验白名单标签、闭合配对、表格单元格块级嵌套、href 协议与 32KB 上限。"""
    from app.helper.notification_template_editor import (
        TELEGRAM_RICH_HTML_MAX_CHARS,
        validate_telegram_rich_html,
    )

    # 1) 合法 Rich HTML（覆盖行内/块级/自闭合/表格行内换行/6 种合法 href 协议）
    valid_html = (
        '<img src="tg://photo?id=cover"/>\n'
        '<p><b>📥 天气之子 (2019)</b> · <i>开始下载</i></p>\n'
        '<table bordered striped compact>\n'
        '  <tr><th>字段</th><th>值</th></tr>\n'
        '  <tr><td>站点</td><td><b>观众</b><br><code>UHD</code></td></tr>\n'
        '</table>\n'
        '<hr/>\n'
        '<p>'
        '<a href="https://example.com/1">https</a> '
        '<a href="http://example.com/2">http</a> '
        '<a href="mailto:test@example.com">mail</a> '
        '<a href="tel:+8610086">tel</a> '
        '<a href="tg://user?id=123">tg</a> '
        '<a href="#top">anchor</a>'
        '</p>\n'
        '<details><summary>更多</summary><p><tg-spoiler>剧透</tg-spoiler></p></details>\n'
        '<tg-button-row><tg-button type="callback_data" data="ok">确认</tg-button></tg-button-row>\n'
        '<footer>完成</footer>'
    )
    errors, warnings = validate_telegram_rich_html(valid_html)
    assert errors == []
    assert warnings == []

    # 2) 不支持的标签（<div> / <span> / <tbody>）带精确行列
    err_div, _ = validate_telegram_rich_html("<p>ok</p>\n  <div>bad</div>\n<span>bad2</span>")
    assert len(err_div) == 2
    assert err_div[0]["line"] == 2 and err_div[0]["column"] == 3
    assert "<div>" in err_div[0]["message"] and err_div[0]["severity"] == "error"
    assert err_div[1]["line"] == 3 and err_div[1]["column"] == 1
    assert "<span>" in err_div[1]["message"]

    # 3) 未闭合与错位闭合标签
    err_unclosed, _ = validate_telegram_rich_html("<p>第1行</p>\n<b>未闭合")
    assert len(err_unclosed) == 1
    assert err_unclosed[0]["line"] == 2 and err_unclosed[0]["column"] == 1
    assert "<b>" in err_unclosed[0]["message"]

    err_misaligned, _ = validate_telegram_rich_html("<p>\n<b><i>错位</b></i>\n</p>")
    assert any("闭合错位" in item["message"] or "错位" in item["message"] for item in err_misaligned)
    assert err_misaligned[0]["line"] == 2

    # 4) <td> / <th> 内嵌套块级标签被拒绝
    err_td_block, _ = validate_telegram_rich_html(
        "<table>\n<tr><td><p>禁止块级</p></td><th><hr/></th></tr>\n</table>"
    )
    assert len(err_td_block) == 2
    assert err_td_block[0]["line"] == 2 and "<td>" in err_td_block[0]["message"] and "<p>" in err_td_block[0]["message"]
    assert err_td_block[1]["line"] == 2 and "<th>" in err_td_block[1]["message"] and "<hr>" in err_td_block[1]["message"]

    # 5) <a href> 非法协议（含实体编码绕过与空 href）被拦截
    err_href, _ = validate_telegram_rich_html(
        '<p><a href="javascript:alert(1)">js</a></p>\n'
        '<p><a href="&#106;avascript:alert(2)">entity</a></p>\n'
        '<p><a href="ftp://example.com/a">ftp</a></p>\n'
        '<p><a href="">empty</a></p>'
    )
    assert len(err_href) == 4
    assert [item["line"] for item in err_href] == [1, 2, 3, 4]

    # 6) <h1>-<h6> 仅产生轻度 warning，不阻断校验
    err_h, warn_h = validate_telegram_rich_html("<h3>标题</h3>\n<p>内容</p>")
    assert err_h == []
    assert len(warn_h) == 1
    assert warn_h[0]["line"] == 1 and warn_h[0]["column"] == 1
    assert warn_h[0]["severity"] == "warning"
    assert "<h3>" in warn_h[0]["message"]

    # 7) 超过 32,768 字符上限被拦截
    over_html = "<p>" + ("A" * TELEGRAM_RICH_HTML_MAX_CHARS) + "</p>"
    err_over, _ = validate_telegram_rich_html(over_html)
    assert any("32768" in item["message"] for item in err_over)


def test_validate_notification_template_draft_covers_plain_rich_ssti_and_dual_samples(monkeypatch):
    """validate_notification_template_draft 应全面覆盖字典/Jinja2/字段/SSTI/双样例渲染与条件分支 Rich HTML。"""
    from app.api.endpoints import system as system_endpoint
    from app.db.v3_migration import _NEO_DEFAULT_NOTIFICATION_TEMPLATES
    from app.helper.message import MessageTemplateHelper
    from app.helper.notification_template_editor import (
        transpile_plain_template_to_rich_html,
        validate_notification_template_draft,
    )
    from app.modules.themoviedb.tmdb_cache import TmdbCache

    monkeypatch.setattr(TmdbCache, "list_items", lambda self: [])
    safety_fn = system_endpoint._validate_jinja2_template_safety

    # 1) 4 套默认模板 + 自动转译 Rich HTML 双样例渲染全部 0 错 0 告警通过
    default_templates = {
        **_NEO_DEFAULT_NOTIFICATION_TEMPLATES,
        "subscribeAdded": MessageTemplateHelper.DEFAULT_SUBSCRIBE_ADDED_TEMPLATE,
        "subscribeComplete": (
            "{\n"
            "    'title': '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 已完成{{ msgstr }}',\n"
            "    'text': '{% if vote_average %}评分：{{ vote_average }}{% endif %}"
            "{% if username %}，来自用户：{{ username }}{% endif %}"
            "{% if actors %}\\n演员：{{ actors }}{% endif %}"
            "{% if overview %}\\n简介：{{ overview }}{% endif %}'\n"
            "}"
        ),
    }
    for ttype, plain_tpl in default_templates.items():
        rich_tpl = transpile_plain_template_to_rich_html(plain_tpl, ttype)
        res = validate_notification_template_draft(
            ttype, plain_tpl, rich_tpl, safety_validator=safety_fn
        )
        assert res["valid"] is True, f"{ttype} 应通过校验: {res}"
        assert res["plain_errors"] == []
        assert res["rich_errors"] == []
        assert res["warnings"] == []

    valid_plain = (
        "{\n"
        "    'title': '{{ title_year }} 开始下载',\n"
        "    'text': '站点：{{ site_name }}\\n种子：{{ torrent_title }}'\n"
        "}"
    )

    # 2) Python 字典语法错精确带行号与列号
    bad_py = "{\n    'title': '{{ title_year }}',\n    'text': '未闭合引号\n}"
    res_py = validate_notification_template_draft("downloadAdded", bad_py, safety_validator=safety_fn)
    assert res_py["valid"] is False
    assert res_py["plain_errors"][0]["line"] == 3
    assert res_py["plain_errors"][0]["column"] >= 1
    assert res_py["plain_errors"][0]["severity"] == "error"

    # 3) Jinja2 语法错带精确行号
    bad_j2 = "{\n    'title': '{{ title_year }}',\n    'text': '{{ site_name }'\n}"
    res_j2 = validate_notification_template_draft("downloadAdded", bad_j2, safety_validator=safety_fn)
    assert res_j2["valid"] is False
    assert res_j2["plain_errors"][0]["line"] == 3
    assert "Jinja2" in res_j2["plain_errors"][0]["message"]

    # 4) 非法字典字段带精确行号列号
    bad_field = "{\n    'title': '{{ title_year }}',\n    'secret_field': 'leak'\n}"
    res_field = validate_notification_template_draft("downloadAdded", bad_field, safety_validator=safety_fn)
    assert res_field["valid"] is False
    assert res_field["plain_errors"][0]["line"] == 3
    assert res_field["plain_errors"][0]["column"] == 5
    assert "secret_field" in res_field["plain_errors"][0]["message"]

    # 5) SSTI 载荷（含 dunder 属性与十六进制转义绕过）在普通模板与 Rich HTML 中均被拦截
    ssti_plain = "{\n    'title': '{{ title_year }}',\n    'text': '{{ \"\".__class__.__mro__ }}'\n}"
    res_ssti = validate_notification_template_draft("downloadAdded", ssti_plain, safety_validator=safety_fn)
    assert res_ssti["valid"] is False
    assert res_ssti["plain_errors"][0]["line"] == 3

    ssti_escaped = "{\n    'title': 'ok',\n    'text': '\\x7b\\x7b \"\".__class__ \\x7d\\x7d'\n}"
    res_ssti_esc = validate_notification_template_draft("downloadAdded", ssti_escaped, safety_validator=safety_fn)
    assert res_ssti_esc["valid"] is False
    assert res_ssti_esc["plain_errors"][0]["line"] == 3

    ssti_rich = "<p>ok</p>\n<p>{{ x | attr('__class__') }}</p>"
    res_ssti_rich = validate_notification_template_draft(
        "downloadAdded", valid_plain, ssti_rich, safety_validator=safety_fn
    )
    assert res_ssti_rich["valid"] is False
    assert res_ssti_rich["rich_errors"][0]["line"] == 2

    # 6) 普通模板运行期异常（未定义过滤器与类型错）通过双样例实测渲染捕获
    bad_filter = "{\n    'title': '{{ title_year }}',\n    'text': '{{ site_name | missing_filter }}'\n}"
    res_filter = validate_notification_template_draft("downloadAdded", bad_filter, safety_validator=safety_fn)
    assert res_filter["valid"] is False
    assert res_filter["plain_errors"][0]["line"] == 3
    assert "missing_filter" in res_filter["plain_errors"][0]["message"]

    bad_type = "{\n    'title': '{{ title_year }}',\n    'text': '{{ vote_average + \"分\" }}'\n}"
    res_type = validate_notification_template_draft("downloadAdded", bad_type, safety_validator=safety_fn)
    assert res_type["valid"] is False
    assert res_type["plain_errors"][0]["line"] == 3

    # 7) Rich HTML 条件分支在电影或剧集单侧拼出的坏 HTML 也能被渲染校验捕获
    branch_unbalanced = "{% if season %}<b>{% endif %}标题</b>"
    res_branch_unbalanced = validate_notification_template_draft(
        "downloadAdded", valid_plain, branch_unbalanced, safety_validator=safety_fn
    )
    assert res_branch_unbalanced["valid"] is False
    assert any("示例电影" in item["message"] and "</b>" in item["message"] for item in res_branch_unbalanced["rich_errors"])

    branch_bad_tag = '{% if season %}{{ "<div" ~ ">仅剧集触发</div>" }}{% else %}<p>ok</p>{% endif %}'
    res_branch_tag = validate_notification_template_draft(
        "downloadAdded", valid_plain, branch_bad_tag, safety_validator=safety_fn
    )
    assert res_branch_tag["valid"] is False
    assert any("示例剧集" in item["message"] and "<div>" in item["message"] for item in res_branch_tag["rich_errors"])

    dynamic_js_href = '<p><a href="{{ \'javascript:alert(1)\' }}">点我</a></p>'
    res_dyn_href = validate_notification_template_draft(
        "downloadAdded", valid_plain, dynamic_js_href, safety_validator=safety_fn
    )
    assert res_dyn_href["valid"] is False
    assert any("javascript:alert(1)" in item["message"] for item in res_dyn_href["rich_errors"])

    over_limit_rich = "<p>{{ overview * 1200 }}</p>"
    res_over = validate_notification_template_draft(
        "downloadAdded", valid_plain, over_limit_rich, safety_validator=safety_fn
    )
    assert res_over["valid"] is False
    assert len(res_over["rich_errors"]) == 1
    assert "32768" in res_over["rich_errors"][0]["message"]

    # 8) Rich HTML 使用 <h3> 仅产生 warning 且 valid=True
    res_warn = validate_notification_template_draft(
        "downloadAdded", valid_plain, "<h3>{{ title_year | e }}</h3>", safety_validator=safety_fn
    )
    assert res_warn["valid"] is True
    assert res_warn["plain_errors"] == []
    assert res_warn["rich_errors"] == []
    assert len(res_warn["warnings"]) == 1
    assert res_warn["warnings"][0]["target"] == "rich"
    assert res_warn["warnings"][0]["severity"] == "warning"


def test_notification_template_validate_save_and_test_api_gates(monkeypatch):
    """POST /notification/template/validate 不与 /{template_type} 冲突；save 与 test 对坏模板返回明确中文 422。"""
    from fastapi import FastAPI, HTTPException
    from fastapi.testclient import TestClient
    from app.api.endpoints import system as system_endpoint
    from app.modules.themoviedb.tmdb_cache import TmdbCache

    monkeypatch.setattr(TmdbCache, "list_items", lambda self: [])

    app = FastAPI()
    app.include_router(system_endpoint.router)
    app.dependency_overrides[system_endpoint.get_current_admin_async] = lambda: SimpleNamespace(
        id=1, name="admin", is_superuser=True
    )
    client = TestClient(app)

    valid_plain = (
        "{\n"
        "    'title': '{{ title_year }} 开始下载',\n"
        "    'text': '站点：{{ site_name }}\\n种子：{{ torrent_title }}'\n"
        "}"
    )
    valid_rich = "<p><b>📥 {{ title_year | e }}</b></p><p><code>{{ torrent_title | e }}</code></p>"

    store: dict = {"downloadAdded": valid_plain}

    class _FakeSystemConfigOper:
        def get(self, key):
            if str(key) == "SystemConfigKey.Notifications":
                return []
            return dict(store)

        async def async_set(self, key, value):
            store.clear()
            store.update(value)
            return True

    # 1) POST /notification/template/validate 路由命中且返回约定的 JSON 结构（含双样例可视化预览数据）
    ok_resp = client.post(
        "/notification/template/validate",
        json={
            "template_type": "downloadAdded",
            "plain_template": valid_plain,
            "rich_html": valid_rich,
        },
    )
    assert ok_resp.status_code == 200
    ok_body = ok_resp.json()
    assert ok_body["success"] is True
    assert ok_body["data"]["valid"] is True
    assert ok_body["data"]["plain_errors"] == []
    assert ok_body["data"]["rich_errors"] == []
    assert ok_body["data"]["warnings"] == []
    assert set(ok_body["data"]["previews"].keys()) == {"movie", "tv"}
    assert ok_body["data"]["previews"]["movie"]["sample_label"] == "示例电影 (2024)"
    assert "示例电影 (2024)" in ok_body["data"]["previews"]["movie"]["plain_title"]
    assert "示例站点" in ok_body["data"]["previews"]["movie"]["plain_text"]
    assert "Sample.Movie.2024" in ok_body["data"]["previews"]["movie"]["rich_html"]
    assert ok_body["data"]["previews"]["tv"]["sample_label"] == "示例剧集 (2024)"
    assert "示例剧集 (2024)" in ok_body["data"]["previews"]["tv"]["plain_title"]
    assert "Sample.Series.S01.2024" in ok_body["data"]["previews"]["tv"]["rich_html"]

    # 未传入独立 rich_html 时，validate 仍自动经 build_rich_message 生成预览 Rich HTML
    auto_rich_resp = client.post(
        "/notification/template/validate",
        json={
            "template_type": "downloadAdded",
            "plain_template": valid_plain,
            "rich_html": "",
        },
    )
    assert auto_rich_resp.status_code == 200
    auto_previews = auto_rich_resp.json()["data"]["previews"]
    assert "示例站点" in auto_previews["movie"]["rich_html"]
    assert "示例站点" in auto_previews["tv"]["rich_html"]

    bad_resp = client.post(
        "/notification/template/validate",
        json={
            "template_type": "downloadAdded",
            "plain_template": "{\n'title': '{{ title_year }}',\n'unknown_key': 'x'\n}",
            "rich_html": "<table>\n<tr><td><p>非法块级</p></td></tr>\n</table>",
        },
    )
    assert bad_resp.status_code == 200
    bad_data = bad_resp.json()["data"]
    assert bad_data["valid"] is False
    assert bad_data["plain_errors"][0]["line"] == 3
    assert "unknown_key" in bad_data["plain_errors"][0]["message"]
    assert bad_data["rich_errors"][0]["line"] == 2
    assert "<td>" in bad_data["rich_errors"][0]["message"]

    # 2) save_notification_template 拒绝坏普通模板与坏 Rich HTML（返回 422 且不覆写库）
    with patch("app.api.endpoints.system.SystemConfigOper", _FakeSystemConfigOper):
        bad_save_rich = client.post(
            "/notification/template/downloadAdded",
            json={
                "plain_template": valid_plain,
                "rich_html": "<div>不被支持</div>",
            },
        )
        assert bad_save_rich.status_code == 422
        assert "Rich Message" in bad_save_rich.json()["detail"]
        assert "<div>" in bad_save_rich.json()["detail"]
        assert store["downloadAdded"] == valid_plain

        bad_save_plain = client.post(
            "/notification/template/downloadAdded",
            json={
                "plain_template": "{'title': '{{ title_year | unknown_filter }}'}",
                "rich_html": "",
            },
        )
        assert bad_save_plain.status_code == 422
        assert "普通模板" in bad_save_plain.json()["detail"]
        assert store["downloadAdded"] == valid_plain

        # 含 <h3> 轻度告警但不含错误时允许保存
        warn_save = client.post(
            "/notification/template/downloadAdded",
            json={
                "plain_template": valid_plain,
                "rich_html": "<h3>{{ title_year | e }}</h3>",
            },
        )
        assert warn_save.status_code == 200
        assert warn_save.json()["success"] is True
        assert "telegram_rich_html" in store["downloadAdded"]

    # 3) _send_template_test_across_channels 在 Rich 测试拒绝坏 Rich HTML，普通测试拒绝坏普通模板但不受 Rich 草稿牵连
    with pytest.raises(HTTPException) as rich_test_exc:
        system_endpoint._send_template_test_across_channels(
            system_endpoint.NotificationTemplateTestPayload(
                template_type="downloadAdded",
                plain_template=valid_plain,
                rich_html='<p><a href="javascript:alert(1)">bad</a></p>',
                media_kind="movie",
                mode="rich",
            )
        )
    assert rich_test_exc.value.status_code == 422
    assert "Rich Message" in str(rich_test_exc.value.detail)

    with pytest.raises(HTTPException) as plain_test_exc:
        system_endpoint._send_template_test_across_channels(
            system_endpoint.NotificationTemplateTestPayload(
                template_type="downloadAdded",
                plain_template="{'title': '{{ title_year }'}",
                rich_html="",
                media_kind="tv",
                mode="plain",
            )
        )
    assert plain_test_exc.value.status_code == 422
    assert "普通模板" in str(plain_test_exc.value.detail)

    # plain 模式下即使 rich_html 有非法标签，只要 plain_template 合法就不阻断普通模式测试
    with patch("app.api.endpoints.system.SystemConfigOper") as mock_oper_cls:
        mock_oper_cls.return_value.get.return_value = []
        ok, msg, _ = system_endpoint._send_template_test_across_channels(
            system_endpoint.NotificationTemplateTestPayload(
                template_type="downloadAdded",
                plain_template=valid_plain,
                rich_html="<div>未完成草稿</div>",
                media_kind="movie",
                mode="plain",
            )
        )
        assert ok is False
        assert "未找到已启用的通知渠道" in msg


# ---------------------------------------------------------------------------
# 6. 通知全链路 P0/P1 回归防线单测（覆盖 #212 / #213 / #215 全部修复项）
# ---------------------------------------------------------------------------


def test_p0_non_telegram_channel_template_test_and_apppush_route_scope():
    """P0-1：非 Telegram 渠道模板测试走 SystemChain.run_module 并设 channel/route_scope，无设备不静默假成功。"""
    from app.api.endpoints import system as system_endpoint

    valid_plain = "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}"
    channels = [
        {
            "name": "企业微信",
            "type": "wechat",
            "enabled": True,
            "config": {"WECHAT_CORPID": "cid", "WECHAT_APP_SECRET": "sec", "WECHAT_APP_ID": "1"},
        },
        {
            "name": "AppPush",
            "type": "apppush",
            "enabled": True,
            "config": {"PUSH_SERVER_URL": "https://push.example.com", "PUSH_RELAY_KEY": "k1"},
        },
    ]
    dispatched: list = []

    def _fake_run_module(self, method, **kwargs):
        assert method == "post_message"
        assert kwargs.get("raise_exception") is True
        dispatched.append(kwargs["message"])

    with patch("app.api.endpoints.system.SystemConfigOper") as mock_oper, \
            patch.object(system_endpoint.ModuleManager, "get_running_module", return_value=None), \
            patch.object(system_endpoint.SystemChain, "run_module", _fake_run_module):
        mock_oper.return_value.get.return_value = channels
        ok, msg, data = system_endpoint._send_template_test_across_channels(
            system_endpoint.NotificationTemplateTestPayload(
                template_type="downloadAdded",
                plain_template=valid_plain,
                rich_html="",
                media_kind="movie",
                mode="plain",
            )
        )

    assert ok is True
    assert data["sent_channels"] == ["企业微信", "AppPush"]
    assert len(dispatched) == 2
    assert dispatched[0].channel == MessageChannel.Wechat
    assert dispatched[0].source == "企业微信"
    assert dispatched[0].notification_route_scope == "all"
    assert dispatched[0].save_history is False
    assert dispatched[1].channel == MessageChannel.AppPush
    assert dispatched[1].source == "AppPush"
    assert dispatched[1].notification_route_scope == "all"

    # AppPush 运行模块无任何绑定设备时明确报错，绝不静默假报成功
    fake_apppush_mod = SimpleNamespace(_notification_owners=lambda _msg: ())
    with patch("app.api.endpoints.system.SystemConfigOper") as mock_oper, \
            patch.object(system_endpoint.ModuleManager, "get_running_module", return_value=fake_apppush_mod), \
            patch.object(system_endpoint.SystemChain, "run_module") as run_mock:
        mock_oper.return_value.get.return_value = [channels[1]]
        ok2, msg2, _ = system_endpoint._send_template_test_across_channels(
            system_endpoint.NotificationTemplateTestPayload(
                template_type="downloadAdded",
                plain_template=valid_plain,
                rich_html="",
                media_kind="movie",
                mode="plain",
            )
        )
    assert ok2 is False
    assert "暂无已绑定的 AppPush 接收设备" in msg2
    run_mock.assert_not_called()


def test_p0_escaped_quotes_and_transpiled_download_template_roundtrip_without_422(monkeypatch):
    """P0-2：含转义引号的普通模板与转译后合并落库的默认 downloadAdded 模板往返校验/保存/转译均不报 422。"""
    import asyncio
    from app.api.endpoints import system as system_endpoint
    from app.db.v3_migration import _NEO_DEFAULT_NOTIFICATION_TEMPLATES
    from app.helper.notification_template_editor import (
        merge_notification_template_parts,
        split_notification_template_parts,
        transpile_plain_template_to_rich_html,
        validate_notification_template_draft,
    )
    from app.modules.themoviedb.tmdb_cache import TmdbCache
    from app.schemas.types import SystemConfigKey

    monkeypatch.setattr(TmdbCache, "list_items", lambda self: [])
    safety = system_endpoint._validate_jinja2_template_safety

    # 1) 含 \' 转义单引号的合法模板在 validate / merge / setting / transpile 均通过
    escaped_tpl = (
        "{\n"
        "    'title': '{{ title_year }} 开始下载',\n"
        "    'text': '站点：{{ site_name | default(\\'未知\\') }}\\n种子：{{ torrent_title }}'\n"
        "}"
    )
    val_res = validate_notification_template_draft("downloadAdded", escaped_tpl, safety_validator=safety)
    assert val_res["valid"] is True, val_res
    assert system_endpoint._validate_setting_value(
        SystemConfigKey.NotificationTemplates.value,
        {"downloadAdded": escaped_tpl},
    ) == {"downloadAdded": escaped_tpl}
    trans_resp = asyncio.run(
        system_endpoint.transpile_notification_template(
            system_endpoint.NotificationTemplateTranspilePayload(
                template_type="downloadAdded",
                plain_template=escaped_tpl,
            ),
            _=None,
        )
    )
    assert trans_resp.success is True
    assert trans_resp.data["rich_html"]

    # 2) 默认 downloadAdded 自动转译 Rich HTML 含 colspan="3" 与 '-' 合并 repr() 后经整表校验与二次拆装零报错
    default_plain = _NEO_DEFAULT_NOTIFICATION_TEMPLATES["downloadAdded"]
    rich_html = transpile_plain_template_to_rich_html(default_plain, "downloadAdded")
    merged = merge_notification_template_parts(default_plain, rich_html, safety_validator=safety)
    assert "\\'-\\'" in merged or "'-'" in merged
    assert system_endpoint._validate_setting_value(
        SystemConfigKey.NotificationTemplates.value,
        {"downloadAdded": merged},
    ) == {"downloadAdded": merged}
    split_p, split_r = split_notification_template_parts(merged)
    recheck = validate_notification_template_draft("downloadAdded", split_p, split_r, safety_validator=safety)
    assert recheck["valid"] is True, recheck


def test_p0_classic_telegram_long_html_downgrade_and_photo_filename():
    """P0-3：经典模式长 HTML 先降级再算长度与切分（含膨胀超 1024 防护）；长 MarkdownV2 图片补真文件名。"""
    with _make_rich_telegram() as tg:
        tg._rich_message_enabled = False
        tg.bot.send_photo.return_value = SimpleNamespace(message_id=11, chat=SimpleNamespace(id="998877"))
        tg.bot.send_message.return_value = SimpleNamespace(message_id=12, chat=SimpleNamespace(id="998877"))

        # 1) 超长 Rich HTML（带 table/h3/tg-button）经经典路径必须全部降级
        long_table = (
            "<h3>订阅列表</h3>"
            "<table bordered striped compact>"
            + "".join(
                f'<tr><td><code>{i}</code></td><td><tg-button type="callback_data" data="d:{i}">剧目名称_{i}_{"A" * 80}</tg-button></td></tr>'
                for i in range(60)
            )
            + "</table>"
        )
        res = tg.send_msg(title="", text=long_table, parse_mode="HTML")
        assert res and res["success"] is True
        assert tg.bot.send_message.call_count >= 2
        for call in tg.bot.send_message.call_args_list:
            sent_text = call.kwargs["text"]
            assert len(sent_text) <= 4096
            assert "<table" not in sent_text
            assert "<td" not in sent_text
            assert "<h3" not in sent_text
            assert "<tg-button" not in sent_text

        # 2) 原始 <=1024 但降级膨胀 >1024 的带图 HTML 必须走长消息切分且首段 <=1024
        tg.bot.send_photo.reset_mock()
        tg.bot.send_message.reset_mock()
        expanding_html = "".join(f"<details><summary>项{i}</summary>内容{i}说明文本</details>" for i in range(20))
        assert len(expanding_html) <= 1024
        assert len(downgrade_rich_html_to_legacy_html(expanding_html)) > 1024
        res_exp = tg.send_msg(
            title="",
            text=expanding_html,
            image="https://example.com/cover.png",
            parse_mode="HTML",
        )
        assert res_exp and res_exp["success"] is True
        assert tg.bot.send_photo.call_count == 1
        assert len(tg.bot.send_photo.call_args.kwargs["caption"]) <= 1024
        assert "<details" not in tg.bot.send_photo.call_args.kwargs["caption"]
        assert tg.bot.send_message.call_count >= 1

        # 3) __send_long_message 上传图片当 item 无 file_name 时使用 detect_image_meta 补真实文件名
        tg.bot.send_photo.reset_mock()
        tg.bot.send_message.reset_mock()
        long_md = "\n".join(f"第 {i} 行内容：{'测试说明' * 20}" for i in range(20))
        res_md = tg.send_msg(
            title="长文标题",
            text=long_md,
            image="https://example.com/cover.png",
        )
        assert res_md and res_md["success"] is True
        assert tg.bot.send_photo.call_count == 1
        photo_arg = tg.bot.send_photo.call_args.kwargs["photo"]
        assert isinstance(photo_arg, tuple) and photo_arg[0] == "cover.png"


def test_p0_template_test_plain_markdownv2_no_double_asterisk_and_resilient_errors():
    """P0-4：模板测试普通模式无双星号、支持 4096 分段、发图 400 自动降级文本、网络与非 JSON 不抛 500。"""
    import requests
    from app.helper.notification_template_editor import send_template_test_to_telegram

    tg_conf = NotificationConf(
        name="TG测试",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "1:abc", "TELEGRAM_CHAT_ID": "123"},
    )
    ok_resp = SimpleNamespace(ok=True, status_code=200, content=b'{"ok":true}', json=lambda: {"ok": True})
    bad_photo_resp = SimpleNamespace(
        ok=False, status_code=400, content=b'{"ok":false,"description":"PHOTO_INVALID"}',
        json=lambda: {"ok": False, "description": "PHOTO_INVALID"},
    )

    # 1) MarkdownV2 普通模式不发非法双星号 **，且 sendPhoto 400 时自动降级 sendMessage
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", side_effect=[bad_photo_resp, ok_resp]) as post_mock:
        ok, err = send_template_test_to_telegram(
            tg_conf,
            {"title": "天气之子 (2019) 开始下载", "text": "站点：观众", "image": "https://example.com/c.png"},
            mode="plain",
        )
    assert ok is True and err is None
    assert post_mock.call_count == 2
    assert post_mock.call_args_list[0].args[0].endswith("/sendPhoto")
    sent_caption = post_mock.call_args_list[0].kwargs["data"]["caption"]
    assert "**" not in sent_caption
    assert "*天气之子 \\(2019\\) 开始下载*" in sent_caption
    assert post_mock.call_args_list[1].args[0].endswith("/sendMessage")

    # 2) 无图超 4096 自动分段发送
    long_text = "\n".join(f"行{i}：{'内容' * 40}" for i in range(80))
    with patch("requests.post", return_value=ok_resp) as post_long:
        ok_long, err_long = send_template_test_to_telegram(
            tg_conf,
            {"title": "超长测试", "text": long_text, "image": None},
            mode="plain",
        )
    assert ok_long is True and err_long is None
    assert post_long.call_count >= 2
    for call in post_long.call_args_list:
        assert len(call.kwargs["json"]["text"]) <= 4096

    # 3) 反代 502 HTML 非 JSON 响应与 ReadTimeout 返回稳定错误码不抛 500
    bad_json_resp = SimpleNamespace(
        ok=False, status_code=502, content=b"<html>502 Bad Gateway</html>",
        json=Mock(side_effect=ValueError("No JSON")),
    )
    with patch("requests.post", return_value=bad_json_resp):
        ok_502, err_502 = send_template_test_to_telegram(
            tg_conf, {"title": "测试", "text": "正文", "image": None}, mode="rich"
        )
    assert ok_502 is False and err_502 == "BAD_RESPONSE"

    with patch("requests.post", side_effect=requests.exceptions.ReadTimeout("timeout")):
        ok_to, err_to = send_template_test_to_telegram(
            tg_conf, {"title": "测试", "text": "正文", "image": None}, mode="rich"
        )
    assert ok_to is False and err_to == "NETWORK_TIMEOUT"


def test_p0_p1_transpile_hardening_all_six_scenarios(monkeypatch):
    """P0-5 & P1-5：transpile 跨行 join、空白控制、分支标题、空表守卫、安全 page_url 与条件守卫全部稳健。"""
    from app.api.endpoints import system as system_endpoint
    from app.helper.message import TemplateHelper
    from app.helper.notification_template_editor import (
        transpile_plain_template_to_rich_html,
        validate_notification_template_draft,
    )
    from app.modules.themoviedb.tmdb_cache import TmdbCache

    monkeypatch.setattr(TmdbCache, "list_items", lambda self: [])
    safety = system_endpoint._validate_jinja2_template_safety

    # 1) 社区拼行模板 {{ lines | join("\n") }} 不被拦腰拆断且通过权威校验
    community_tpl = (
        "{'title': '{{ title_year }} 已添加订阅', "
        "'text': '{% set lines = [] %}"
        "{% if type %}{% set _ = lines.append(\"类型：\" ~ type) %}{% endif %}"
        "{{ lines | join(\"\\n\") }}'}"
    )
    rich_comm = transpile_plain_template_to_rich_html(community_tpl, "subscribeAdded")
    assert "&quot;<br>&quot;" not in rich_comm
    assert validate_notification_template_draft("subscribeAdded", community_tpl, rich_comm, safety_validator=safety)["valid"] is True

    # 2) 条件分支标题不切入 {% if %}...{% elif %} 内部，双分支均闭合合法
    branch_title_tpl = "{'title': '{{ title_year }}{% if season %} 开始下载{% elif type %} 已入库{% endif %}', 'text': '站点：{{ site_name }}'}"
    rich_branch = transpile_plain_template_to_rich_html(branch_title_tpl, "downloadAdded")
    assert validate_notification_template_draft("downloadAdded", branch_title_tpl, rich_branch, safety_validator=safety)["valid"] is True

    # 3) {%- if -%} 空白控制正常解析 + 全可选表格全空时不产出空 <table></table>
    trim_tpl = (
        "{\n"
        "    'title': '{{ title_year }} 开始下载',\n"
        "    'text': '{%- if site_name -%}站点：{{ site_name }}{%- endif -%}"
        "{%- if size -%}\\n大小：{{ size }}{%- endif -%}"
        "{%- if torrent_title -%}\\n种子：{{ torrent_title }}{%- endif -%}'\n"
        "}"
    )
    rich_trim = transpile_plain_template_to_rich_html(trim_tpl, "downloadAdded")
    assert "<table " in rich_trim
    rendered_empty = TemplateHelper.render_with_context(rich_trim, {"title_year": "测试片"})
    assert "<table" not in rendered_empty

    # 4) page_url 非 http(s)（如 javascript: 或相对路径）不入 <a href>，安全退化为 <code>
    rendered_xss = TemplateHelper.render_with_context(
        rich_trim,
        {"title_year": "测试片", "torrent_title": "Demo.2025", "page_url": 'javascript:alert("xss")'},
    )
    assert "javascript:" not in rendered_xss
    assert "<code>Demo.2025</code>" in rendered_xss
    rendered_rel = TemplateHelper.render_with_context(
        rich_trim,
        {"title_year": "测试片", "torrent_title": "Demo.2025", "page_url": "/details/1"},
    )
    assert "<a href=" not in rendered_rel
    assert "<code>Demo.2025</code>" in rendered_rel

    # 5) 配对单元格含复杂条件表达式时保留 {% if cond %}，不因同行另一字段非空触发 TypeError
    guarded_tpl = (
        "{\n"
        "    'title': '{{ title_year }}',\n"
        "    'text': '{% if site_name %}站点：{{ site_name }}{% endif %}"
        "{% if vote_average %}\\n评分：{{ \"高\" if vote_average > 8 else \"中\" }}{% endif %}"
        "{% if size %}\\n大小：{{ size }}{% endif %}"
        "{% if seeders %}\\n做种数：{{ seeders }}{% endif %}'\n"
        "}"
    )
    rich_guarded = transpile_plain_template_to_rich_html(guarded_tpl, "downloadAdded")
    rendered_none = TemplateHelper.render_with_context(
        rich_guarded,
        {"title_year": "测试片", "site_name": "观众", "vote_average": None, "size": "10G", "seeders": 5},
    )
    assert "<td>-</td>" in rendered_none or "<b>-</b>" in rendered_none

    # 6) 含 or 条件与 and 拼接时加括号，避免优先级错导致前导 <br>
    or_cond_tpl = (
        "{\n"
        "    'title': '{{ title_year }}',\n"
        "    'text': '{% if torrent_title %}种子：{{ torrent_title }}{% endif %}"
        "{% if description or overview %}\\n描述：{{ description or overview }}{% endif %}'\n"
        "}"
    )
    rich_or = transpile_plain_template_to_rich_html(or_cond_tpl, "downloadAdded")
    rendered_only_overview = TemplateHelper.render_with_context(
        rich_or, {"title_year": "测试片", "overview": "仅简介"}
    )
    assert "<p><br>" not in rendered_only_overview


def test_p1_template_save_security_event_and_test_rate_limit(monkeypatch):
    """P1-6：模板保存需交互会话且广播 ConfigChanged；模板测试电影/剧集不互撞冷却、同目标 5s 内限流 429。"""
    import asyncio
    from fastapi import FastAPI
    from fastapi.testclient import TestClient
    from app.api.endpoints import system as system_endpoint
    from app.core.config import settings
    from app.schemas.types import EventType, SystemConfigKey

    # 1) API_TOKEN 非交互会话被 POST /notification/template/{template_type} 拦截返回 403
    monkeypatch.setattr(settings, "API_TOKEN", "api_token_template_guard_test_12345")
    app = FastAPI()
    app.include_router(system_endpoint.router, prefix="/system")
    client = TestClient(app)
    resp_403 = client.post(
        "/system/notification/template/downloadAdded",
        json={"plain_template": "{'title': 'ok', 'text': 'ok'}", "rich_html": ""},
        headers={"X-API-KEY": "api_token_template_guard_test_12345"},
    )
    assert resp_403.status_code == 403

    # 2) save_notification_template 成功后广播 ConfigChanged
    store: dict = {}

    class _FakeOper:
        def get(self, key):
            return dict(store)

        async def async_set(self, key, value):
            store.clear()
            store.update(value)
            return True

    events = []

    async def _fake_send_event(etype, data):
        events.append((etype, data))

    with patch("app.api.endpoints.system.SystemConfigOper", _FakeOper), \
            patch.object(system_endpoint.eventmanager, "async_send_event", side_effect=_fake_send_event):
        saved = asyncio.run(
            system_endpoint.save_notification_template(
                "downloadAdded",
                system_endpoint.NotificationTemplateSavePayload(
                    plain_template="{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}",
                    rich_html="",
                ),
                _=None,
            )
        )
    assert saved.success is True
    assert len(events) == 1
    assert events[0][0] == EventType.ConfigChanged
    assert SystemConfigKey.NotificationTemplates.value in events[0][1].key

    # 3) test_notification_template 按 (type, media_kind, mode) 冷却：电影+剧集连续发不互撞，同目标连发 429
    system_endpoint._notification_test_last_attempts.clear()
    admin = SimpleNamespace(id=7788)
    valid_plain = "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}"
    with patch.object(
        system_endpoint,
        "_send_template_test_across_channels",
        return_value=(True, "已发送", {"sent_channels": ["TG"]}),
    ), patch.object(system_endpoint.time, "monotonic", return_value=500.0):
        r_movie = asyncio.run(
            system_endpoint.test_notification_template(
                system_endpoint.NotificationTemplateTestPayload(
                    template_type="downloadAdded", plain_template=valid_plain, media_kind="movie", mode="rich"
                ),
                _=admin,
            )
        )
        r_tv = asyncio.run(
            system_endpoint.test_notification_template(
                system_endpoint.NotificationTemplateTestPayload(
                    template_type="downloadAdded", plain_template=valid_plain, media_kind="tv", mode="rich"
                ),
                _=admin,
            )
        )
        r_movie_dup = asyncio.run(
            system_endpoint.test_notification_template(
                system_endpoint.NotificationTemplateTestPayload(
                    template_type="downloadAdded", plain_template=valid_plain, media_kind="movie", mode="rich"
                ),
                _=admin,
            )
        )
    assert r_movie.success is True
    assert r_tv.success is True
    assert r_movie_dup.status_code == 429
    assert b'"reason":"RATE_LIMITED"' in r_movie_dup.body


def test_p1_context_null_safety_empty_notification_guard_and_userid_str():
    """P1-7：TemplateContextBuilder 空安全、空字段不覆写 image/link、空消息不入库推送、userid 转 str。"""
    import asyncio
    from app.chain import ChainBase
    from app.db.message_oper import MessageOper
    from app.helper.message import MessageTemplateHelper, TemplateContextBuilder
    from app.schemas.message import Notification
    from app.schemas.types import ContentType

    # 1) TemplateContextBuilder 空安全
    media = MediaInfo()
    media.type = None
    media.title = "空安全片"
    media.actors = [{"no_name": "x"}, {"name": "演员甲"}, None]
    torrent = TorrentInfo(title="T1", labels=None)
    ctx = TemplateContextBuilder().build(mediainfo=media, torrentinfo=torrent)
    assert "type" not in ctx
    assert ctx["actors"] == "演员甲"
    assert ctx["labels"] == ""

    torrent_with_none = TorrentInfo(title="T2", labels=["官方", None, "中字"])
    ctx2 = TemplateContextBuilder().build(torrentinfo=torrent_with_none)
    assert ctx2["labels"] == "官方 中字"

    # 2) 模板渲染出空 image/link 不覆写原有有效值
    notice = Notification(
        ctype=ContentType.DownloadAdded,
        image="https://example.com/keep.jpg",
        link="https://example.com/keep",
    )
    with patch.object(
        MessageTemplateHelper,
        "_get_template",
        return_value="{'title': 'ok', 'text': 'body', 'image': '', 'link': '   '}",
    ):
        rendered = MessageTemplateHelper.render(notice, title_year="片名")
    assert rendered.image == "https://example.com/keep.jpg"
    assert rendered.link == "https://example.com/keep"

    # 3) 模板渲染失败导致空 Notification 时，ChainBase.post_message 与 async_post_message 均跳过入库与推送
    chain = object.__new__(ChainBase)
    chain.messageoper = SimpleNamespace(add=Mock(), async_add=Mock())
    chain.eventmanager = SimpleNamespace(send_event=Mock())
    chain.messagequeue = SimpleNamespace(send_message=Mock(), async_send_message=Mock())

    empty_notice = Notification(ctype=ContentType.DownloadAdded)
    with patch.object(MessageTemplateHelper, "_get_template", return_value="{'title': '{{ 1 / 0 }}'}"):
        chain.post_message(message=empty_notice, title_year="片名")
        asyncio.run(chain.async_post_message(message=Notification(ctype=ContentType.DownloadAdded), title_year="片名"))
    chain.messageoper.add.assert_not_called()
    chain.messageoper.async_add.assert_not_called()
    chain.eventmanager.send_event.assert_not_called()
    chain.messagequeue.send_message.assert_not_called()

    # 4) MessageOper.add / async_add 将整型 userid 转为 str
    captured_models = []

    class _FakeMessage:
        __table__ = SimpleNamespace(columns={"channel": 1, "source": 1, "mtype": 1, "title": 1, "text": 1, "image": 1, "link": 1, "userid": 1, "action": 1, "reg_time": 1, "note": 1})

        def __init__(self, **kw):
            captured_models.append(kw)

        def create_and_to_dict(self, _db):
            return captured_models[-1]

        async def async_create(self, _db):
            return captured_models[-1]

    oper = object.__new__(MessageOper)
    oper._db = None
    with patch("app.db.message_oper.Message", _FakeMessage):
        oper.add(title="t", userid=998877)
        asyncio.run(oper.async_add(title="t", userid=112233))
    assert captured_models[0]["userid"] == "998877" and isinstance(captured_models[0]["userid"], str)
    assert captured_models[1]["userid"] == "112233" and isinstance(captured_models[1]["userid"], str)


def test_p1_rich_segment_button_fallback_downgrade_media_kv_and_direct_passthrough():
    """P1-8 & P1-9：超长分段按钮降级不超 32KB、外链图不附冗余附件、完整降级、details 续块 summary、KV 与透传。"""
    from app.modules.telegram.rich import (
        RICH_MESSAGE_MAX_CHARS,
        strip_rich_message_media,
    )
    from app.schemas.message import Notification

    # 1) 35KB Rich 消息带扩展按钮，段 0 遇按钮扩展被拒时不把未切分全文塞回（每段均 <= 32768）
    with _make_rich_telegram() as tg:
        big_html = "<p>开头</p>\n" + "".join(f"<p>第 {i} 段：{'A' * 600}</p>\n" for i in range(60))
        assert len(big_html) > 35000
        calls = []

        def _fake_api(method_name, payload, files=None):
            calls.append((method_name, payload["rich_message"]["html"]))
            if len(calls) == 1:
                raise RuntimeError("Bad Request: BUTTON_STYLE_INVALID")
            return {"message_id": 500 + len(calls), "chat": {"id": 998877}}

        with patch.object(tg, "_call_telegram_api", side_effect=_fake_api):
            sent, fallback = tg._send_rich_payload(
                chat_id="998877",
                rich_message={"html": big_html},
                buttons=[[{"text": "操作", "callback_data": "op:1", "style": "primary"}]],
            )
        assert fallback is False and sent is not None
        assert len(calls) >= 3
        for _, html_sent in calls:
            assert len(html_sent) <= RICH_MESSAGE_MAX_CHARS
        # 按钮落在尾段且已自动剥离 style="primary"
        assert 'style="primary"' not in calls[-1][1]
        assert '<tg-button type="callback_data" data="op:1">操作</tg-button>' in calls[-1][1]

    # 2) custom_rich_html 使用外部 <img>（未引用 tg://photo?id=cover）时不附带无用 media/files
    payload_ext, files_ext = build_rich_message(
        image_bytes=b"\x89PNG\r\n\x1a\nfake",
        rich_html='<figure><img src="https://example.com/ext.jpg"/><figcaption>外链图</figcaption></figure>',
    )
    assert "media" not in payload_ext
    assert files_ext is None

    # 3) downgrade_rich_html_to_legacy_html 全标签覆盖（含纯 <br>、列表、figure/aside/mark/small、带属性/无 summary details）
    assert downgrade_rich_html_to_legacy_html("<b>第一行</b><br>第二行") == "<b>第一行</b>\n第二行"
    complex_rich = (
        "<figure><figcaption>图注</figcaption></figure>"
        "<ul><li>苹果</li><li>香蕉</li></ul>"
        "<ol><li>一</li><li>二</li></ol>"
        "<aside>边注</aside>"
        "<p><mark>重点</mark><small>附注</small><tg-spoiler>剧透</tg-spoiler></p>"
        '<details><summary class="s">带属性</summary>内容A</details>'
        "<details>无标题内容B</details>"
    )
    legacy = downgrade_rich_html_to_legacy_html(complex_rich)
    for forbidden in ("<figure", "<figcaption", "<ul", "<ol", "<li", "<aside", "<mark", "<small", "<details", "<summary"):
        assert forbidden not in legacy
    assert "• 苹果" in legacy and "1. 一" in legacy and "<tg-spoiler>剧透</tg-spoiler>" in legacy
    assert "<b>带属性</b>" in legacy and "<blockquote expandable>无标题内容B</blockquote>" in legacy

    # 4) 超长 <details> 切分后次段自动补 <summary>续</summary>
    long_details = "<details><summary>日志</summary><p>" + ("X" * 1500) + "</p></details>"
    segs = split_rich_message_payload({"html": long_details}, max_chars=700)
    assert len(segs) >= 3
    for idx, (seg_payload, _) in enumerate(segs):
        if idx > 0:
            assert seg_payload["html"].startswith("<details><summary>续</summary>")

    # 5) strip_rich_message_media 兼容单引号、大小写与多属性 <img>
    stripped = strip_rich_message_media(
        {"html": "<IMG alt='封面' src='tg://photo?id=cover'/><img class=\"c\" src=\"tg://photo?id=cover\"><p>正文</p>", "media": [1]}
    )
    assert stripped == {"html": "<p>正文</p>"}

    # 6) KV 解析：多行 err_msg 入库与无评分 subscribeComplete 前导全角逗号
    org_payload, _ = build_rich_message(
        title="星际穿越 (2014) 已入库",
        text="评分：8.7，类型：电影，类别：科幻，质量：4K REMUX，共2个文件，大小：52.3G，以下文件处理失败：a.mkv\nb.mkv",
    )
    assert "<table " in org_payload["html"]
    assert "<details><summary>⚠️ 处理失败</summary>" in org_payload["html"]

    sub_payload, _ = build_rich_message(
        title="沙丘2 (2024) 已完成订阅",
        text="，来自用户：admin\n演员：提莫西·查拉梅\n简介：剧情内容",
    )
    assert "<td>来自用户</td>" in sub_payload["html"]
    assert "<td>，来自用户</td>" not in sub_payload["html"]

    # 7) TelegramModule.send_direct_message 透传 buttons/rich_html/rich_markdown/torrent_link
    mod = TelegramModule()
    fake_client = Mock()
    fake_client.send_msg.return_value = {"success": True, "message_id": 77, "chat_id": "100"}
    fake_conf = SimpleNamespace(name="TG主渠道")
    with patch.object(mod, "get_configs", return_value={"TG主渠道": fake_conf}), \
            patch.object(mod, "check_message", return_value=True), \
            patch.object(mod, "get_instance", return_value=fake_client):
        msg = Notification(
            channel=MessageChannel.Telegram,
            source="TG主渠道",
            userid="100",
            title="标题",
            text="正文",
            buttons=[[{"text": "点我", "callback_data": "cb"}]],
            telegram_rich_html="<p>自定义</p>",
            telegram_rich_markdown="**md**",
            torrent_link="https://example.com/t/1",
        )
        direct_resp = mod.send_direct_message(msg)
    assert direct_resp and direct_resp.success is True
    call_kw = fake_client.send_msg.call_args.kwargs
    assert call_kw["buttons"] == msg.buttons
    assert call_kw["rich_html"] == "<p>自定义</p>"
    assert call_kw["rich_markdown"] == "**md**"
    assert call_kw["torrent_link"] == "https://example.com/t/1"


def test_template_test_sample_sanitization_and_tmdb_cache_random_image():
    """测试推送样例必须彻底脱敏，并优先从本地 TMDB 缓存按类型随机抽取海报/剧照。"""
    from app.helper.notification_template_editor import (
        build_template_test_sample,
        validate_notification_template_draft,
    )

    # 1) 缓存为空时返回空图且测试上下文全字段脱敏
    with patch("app.modules.themoviedb.tmdb_cache.TmdbCache.list_items", return_value=[]):
        for media_kind in ("movie", "tv"):
            kwargs, image_url, sample_label = build_template_test_sample("downloadAdded", media_kind=media_kind)
            assert image_url == ""
            assert sample_label in {"示例电影 (2024)", "示例剧集 (2024)"}
            assert kwargs["username"] == "示例用户"
            assert kwargs["torrentinfo"].site_name == "示例站点"
            assert kwargs["torrentinfo"].page_url.startswith("https://example.com/sample/")
            assert kwargs["meta"].resource_team == "SampleGroup"
            assert "观众" not in kwargs["torrentinfo"].description
            assert "官字组" not in kwargs["torrentinfo"].labels

    # 2) 同类型缓存优先、backdrop 优先、跨类型与 poster_path 自动回退、完整 URL 原样兼容
    cache_items = [
        {"key": "a", "tmdb_id": 0, "media_type": "movie", "backdrop_path": "/ignored.jpg", "poster_path": ""},
        {"key": "b", "tmdb_id": 10, "media_type": "movie", "backdrop_path": "", "poster_path": "/movie_poster_only.jpg"},
        {"key": "c", "tmdb_id": 11, "media_type": "movie", "backdrop_path": "/movie_bg_1.jpg", "poster_path": "/m1.jpg"},
        {
            "key": "d",
            "tmdb_id": 12,
            "media_type": "movie",
            "backdrop_path": "https://cdn.example.org/custom_bg.jpg",
            "poster_path": "/m2.jpg",
        },
        {"key": "e", "tmdb_id": 20, "media_type": "tv", "backdrop_path": "", "poster_path": "/tv_poster_only.jpg"},
    ]
    with patch("app.modules.themoviedb.tmdb_cache.TmdbCache.list_items", return_value=cache_items):
        # 稳定模式（用于编辑器打字防闪烁）固定取首个带 backdrop 的同类型项
        _, stable_movie_img, _ = build_template_test_sample("downloadAdded", media_kind="movie", randomize_image=False)
        assert stable_movie_img.endswith("/movie_bg_1.jpg")

        # 剧集无 backdrop 时回退同类型 poster_path
        _, tv_poster_img, _ = build_template_test_sample("downloadAdded", media_kind="tv", randomize_image=False)
        assert tv_poster_img.endswith("/tv_poster_only.jpg")

        # 随机模式支持抽中完整 URL 缓存项且不重复拼接域名
        with patch("app.helper.notification_template_editor.random.choice", side_effect=lambda seq: seq[-1]):
            _, random_movie_img, _ = build_template_test_sample(
                "downloadAdded", media_kind="movie", randomize_image=True
            )
            assert random_movie_img == "https://cdn.example.org/custom_bg.jpg"

        # validate_notification_template_draft 支持 randomize_image 参数透传
        plain_tpl = "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}"
        with patch("app.helper.notification_template_editor.random.choice", side_effect=lambda seq: seq[-1]):
            res_rand = validate_notification_template_draft(
                "downloadAdded", plain_tpl, "<p><b>{{ title_year | e }}</b></p>", randomize_image=True
            )
        assert res_rand["previews"]["movie"]["image"] == "https://cdn.example.org/custom_bg.jpg"
        assert res_rand["previews"]["tv"]["image"].endswith("/tv_poster_only.jpg")

    # 3) 仅存在电影缓存时，剧集测试优雅回退到可用缓存图片
    movie_only_cache = [
        {"key": "m", "tmdb_id": 99, "media_type": "movie", "backdrop_path": "/fallback_bg.jpg", "poster_path": ""},
    ]
    with patch("app.modules.themoviedb.tmdb_cache.TmdbCache.list_items", return_value=movie_only_cache):
        _, tv_fallback_img, _ = build_template_test_sample("downloadAdded", media_kind="tv", randomize_image=True)
        assert tv_fallback_img.endswith("/fallback_bg.jpg")


def test_telegram_rich_message_backward_compatibility_fallbacks():
    """验证旧网关 404/501、非 JSON 响应、无图权限与语法错误区分等全部向下兼容分支。"""
    from app.api.endpoints import system as system_endpoint
    from app.helper.notification_template_editor import send_template_test_to_telegram
    from app.modules.telegram.telegram import _is_rich_method_unsupported_error

    # 1) _is_rich_method_unsupported_error 覆盖 404/501/not implemented/rich_message unsupported
    assert _is_rich_method_unsupported_error(RuntimeError("HTTP 501 Not Implemented")) is True
    assert _is_rich_method_unsupported_error(RuntimeError("Bad Request: rich_message is not supported")) is True
    assert _is_rich_method_unsupported_error(RuntimeError("BOT_RICH_MESSAGES_UNAVAILABLE")) is True
    assert _is_rich_method_unsupported_error(RuntimeError("Bad Request: can't parse rich HTML tag")) is False

    tg_conf = NotificationConf(
        name="TG兼容测试",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "1:abc", "TELEGRAM_CHAT_ID": "123", "TELEGRAM_RICH_MESSAGE": True},
    )
    rendered = {
        "title": "示例电影 (2024) 开始下载",
        "text": "站点：示例站点",
        "image": "https://example.com/cover.png",
        "telegram_rich_html": "<p><b>示例电影 (2024)</b></p><p>站点：<b>示例站点</b></p>",
    }

    # 2) 渠道测试连接：sendRichMessage 返回非 JSON 404 文本页时，安全降级到 sendMessage 成功
    non_json_404 = SimpleNamespace(
        ok=False,
        status_code=404,
        content=b"<html>404 Not Found</html>",
        json=Mock(side_effect=ValueError("not json")),
    )
    ok_resp = SimpleNamespace(ok=True, status_code=200, content=b'{"ok":true}', json=lambda: {"ok": True})
    with patch("app.api.endpoints.system.requests.post", side_effect=[non_json_404, ok_resp]) as sys_post:
        ok_conn, err_conn = system_endpoint._send_test_notification(tg_conf)
    assert ok_conn is True and err_conn is None
    assert sys_post.call_count == 2
    assert sys_post.call_args_list[0].args[0].endswith("/sendRichMessage")
    assert sys_post.call_args_list[1].args[0].endswith("/sendMessage")

    # 3) 模板测试 mode="rich"：旧版 Local Bot API 返回 404 时自动降级经典 sendPhoto 并返回 FALLBACK_PLAIN
    not_found_rich = SimpleNamespace(
        ok=False,
        status_code=404,
        content=b'{"ok":false,"description":"Not Found"}',
        json=lambda: {"ok": False, "description": "Not Found"},
    )
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", side_effect=[not_found_rich, ok_resp]) as tpl_post:
        ok_fb, reason_fb = send_template_test_to_telegram(tg_conf, rendered, mode="rich")
    assert ok_fb is True and reason_fb == "FALLBACK_PLAIN"
    assert tpl_post.call_args_list[0].args[0].endswith("/sendRichMessage")
    assert tpl_post.call_args_list[1].args[0].endswith("/sendPhoto")

    # 4) 模板测试 mode="rich"：带封面图被 400 拒收时先去图重试纯 Rich Message 并成功
    photo_denied = SimpleNamespace(
        ok=False,
        status_code=400,
        content=b'{"ok":false,"description":"Bad Request: not enough rights to send photos"}',
        json=lambda: {"ok": False, "description": "Bad Request: not enough rights to send photos"},
    )
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", side_effect=[photo_denied, ok_resp]) as retry_post:
        ok_strip, err_strip = send_template_test_to_telegram(tg_conf, rendered, mode="rich")
    assert ok_strip is True and err_strip is None
    assert retry_post.call_count == 2
    assert retry_post.call_args_list[0].kwargs.get("files") is not None
    assert retry_post.call_args_list[1].kwargs.get("files") is None

    # 5) 真正的 Rich HTML 语法拒绝仍如实返回错误，不静默吞错
    bad_html_resp = SimpleNamespace(
        ok=False,
        status_code=400,
        content=b'{"ok":false,"description":"Bad Request: invalid rich HTML tag"}',
        json=lambda: {"ok": False, "description": "Bad Request: invalid rich HTML tag"},
    )
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=None), \
            patch("requests.post", return_value=bad_html_resp):
        ok_bad, err_bad = send_template_test_to_telegram(tg_conf, rendered, mode="rich")
    assert ok_bad is False
    assert err_bad == "Telegram 拒绝了 Rich HTML：Bad Request: invalid rich HTML tag"


def test_audit_hardening_merge_keys_send_test_gaps_security_tmdb_and_preview(monkeypatch):
    """覆盖 P0-6 / P1-13 / P1-17 / P1-18 / P2-8 / P2-11 全部回归用例。"""
    from app.api.endpoints import system as system_endpoint
    from app.helper.notification_template_editor import (
        _normalize_tmdb_image_url,
        _pick_tmdb_cached_images,
        merge_notification_template_parts,
        render_template_test_preview,
        send_template_test_to_telegram,
        transpile_plain_template_to_rich_html,
        validate_notification_template_draft,
    )
    from app.modules.themoviedb import tmdb_cache as tmdb_cache_module
    from app.modules.themoviedb.tmdb_cache import TmdbCache

    # 1) [P0-6] merge_notification_template_parts 拒绝非字符串键，不抛 TypeError
    for bad_tpl in ("{1: 'a'}", "{1: 'a', 'unknown': 'b'}"):
        with pytest.raises(ValueError, match="字符串"):
            merge_notification_template_parts(bad_tpl, "")

    tg_conf = NotificationConf(
        name="TG加固",
        type="telegram",
        enabled=True,
        config={"TELEGRAM_TOKEN": "1:abc", "TELEGRAM_CHAT_ID": "123"},
    )
    ok_resp = SimpleNamespace(ok=True, status_code=200, content=b'{"ok":true}', json=lambda: {"ok": True})

    # 2) [P1-13a] mode="rich" 超 32,768 字符走 split_rich_message_payload 逐段发送
    huge_rich = "".join(f"<p>第 {i} 行内容：{'X' * 500}</p>\n" for i in range(80))
    assert len(huge_rich) > 32768
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", return_value=ok_resp) as post_split:
        ok_s, err_s = send_template_test_to_telegram(
            tg_conf,
            {"title": "", "text": "", "image": "https://example.com/c.png", "telegram_rich_html": huge_rich},
            mode="rich",
        )
    assert ok_s is True and err_s is None
    assert post_split.call_count >= 2
    assert post_split.call_args_list[0].kwargs.get("files") is not None
    assert post_split.call_args_list[1].kwargs.get("files") is None

    # 3) [P1-13b] mode="plain" 超长 MarkdownV2 复用 Telegram._build_long_markdown_segments
    long_md = "\n".join(f"第 {i} 行 **加粗(测试)**：`代码_{i}` " + ("A" * 80) for i in range(60))
    with patch.object(
        Telegram,
        "_build_long_markdown_segments",
        wraps=Telegram._build_long_markdown_segments,
    ) as build_seg_spy, patch("requests.post", return_value=ok_resp) as post_md:
        ok_md, err_md = send_template_test_to_telegram(
            tg_conf,
            {"title": "长文测试", "text": long_md, "image": None},
            mode="plain",
        )
    assert ok_md is True and err_md is None
    build_seg_spy.assert_called_once()
    assert post_md.call_count >= 2

    # 4) [P1-13c] HTTP 403 区分无发图权限（先去图重试）与真实鉴权/封禁/禁聊（直接 AUTH_FAILED）
    photo_403 = SimpleNamespace(
        ok=False,
        status_code=403,
        content=b'{"ok":false,"description":"Forbidden: not enough rights to send photos to the chat"}',
        json=lambda: {"ok": False, "description": "Forbidden: not enough rights to send photos to the chat"},
    )
    blocked_403 = SimpleNamespace(
        ok=False,
        status_code=403,
        content=b'{"ok":false,"description":"Forbidden: bot was blocked by the user"}',
        json=lambda: {"ok": False, "description": "Forbidden: bot was blocked by the user"},
    )
    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", side_effect=[photo_403, ok_resp]) as post_rich_403:
        ok_r403, err_r403 = send_template_test_to_telegram(
            tg_conf,
            {"title": "标题", "text": "正文", "image": "https://example.com/c.png"},
            mode="rich",
        )
    assert ok_r403 is True and err_r403 is None
    assert post_rich_403.call_count == 2
    assert post_rich_403.call_args_list[1].kwargs.get("files") is None

    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", side_effect=[photo_403, ok_resp]) as post_plain_403:
        ok_p403, err_p403 = send_template_test_to_telegram(
            tg_conf,
            {"title": "标题", "text": "正文", "image": "https://example.com/c.png"},
            mode="plain",
        )
    assert ok_p403 is True and err_p403 is None
    assert post_plain_403.call_args_list[0].args[0].endswith("/sendPhoto")
    assert post_plain_403.call_args_list[1].args[0].endswith("/sendMessage")

    with patch("app.helper.image.ImageHelper.fetch_image", return_value=b"\x89PNG\r\n\x1a\nfake"), \
            patch("requests.post", return_value=blocked_403) as post_blocked:
        ok_blk, err_blk = send_template_test_to_telegram(
            tg_conf,
            {"title": "标题", "text": "正文", "image": "https://example.com/c.png"},
            mode="rich",
        )
    assert ok_blk is False and err_blk == "AUTH_FAILED"
    assert post_blocked.call_count == 1

    # 5) [P1-13d] 仅含 telegram_rich_html 的模板在 mode="plain" 下保留降级正文，绝不发出 "-"
    rich_only_tpl = "{'telegram_rich_html': '<p><b>仅富文本 {{ title_year | e }}</b></p>'}"
    with patch("app.modules.themoviedb.tmdb_cache.TmdbCache.list_items", return_value=[]):
        rich_only_rendered = render_template_test_preview(
            "downloadAdded",
            rich_only_tpl,
            rich_html="",
            media_kind="movie",
            mode="plain",
            safety_validator=system_endpoint._validate_jinja2_template_safety,
        )
    assert rich_only_rendered["telegram_rich_html"]
    with patch("requests.post", return_value=ok_resp) as post_rich_only:
        ok_ro, err_ro = send_template_test_to_telegram(tg_conf, rich_only_rendered, mode="plain")
    assert ok_ro is True and err_ro is None
    sent_plain_body = post_rich_only.call_args.kwargs["json"]["text"]
    assert sent_plain_body != "-"
    assert "仅富文本" in sent_plain_body

    # 6) [P1-17] 模板草稿校验器同步拦截 range、乘法膨胀、循环倍增、动态下标与属性类过滤器
    safety = system_endpoint._validate_jinja2_template_safety
    valid_plain = "{'title': '{{ title_year }}', 'text': '站点：{{ site_name }}'}"
    with patch.object(TmdbCache, "list_items", return_value=[]):
        for dangerous_rich in (
            "<p>{{ range(10) }}</p>",
            "<p>{{ 'A' * 100000000 }}</p>",
            "<p>{% set a = 'A' * 100 %}{% set b = a * 100 %}{{ b }}</p>",
            "<p>{{ 'A' * (10 ** 8) }}</p>",
            "<p>{% set a = ['X'] %}{% for i in [1,2,3] %}{% set _ = a.extend(a) %}{% endfor %}</p>",
            "<p>{% set a = ['X'] %}{% set _ = a.extend(a) %}</p>",
            "<p>{{ title['_' ~ '_class_' ~ '_'] }}</p>",
            "<p>{{ actors | selectattr('__class__') }}</p>",
            "<p>{{ actors | sort(attribute='__class__') }}</p>",
        ):
            res_bad = validate_notification_template_draft(
                "downloadAdded", valid_plain, dangerous_rich, safety_validator=safety
            )
            assert res_bad["valid"] is False, f"应拦截危险 Rich 模板: {dangerous_rich}"
            assert res_bad["rich_errors"]

        # 合法静态下标/切片、小倍率乘法放行，且函数 min/max 通过静态安全审计（不误伤为过滤器）
        safety("{{ min(1, 2) }} {{ max(1, 2) }}", "测试")
        res_safe = validate_notification_template_draft(
            "downloadAdded",
            "{'title': '{{ title_year[:20] }}', 'text': '评分：{{ vote_average * 10 }}'}",
            "<p>{{ title_year[:20] | e }}</p>",
            safety_validator=safety,
        )
        assert res_safe["valid"] is True, res_safe

    # 7) [P1-18] URL 规范化、字符串 "0" 负缓存过滤、单次校验仅调 1 次 list_items、英文 media_type 与只读 __del__ 不落盘
    assert _normalize_tmdb_image_url("/") == ""
    assert _normalize_tmdb_image_url("///") == ""
    assert _normalize_tmdb_image_url("//") == ""
    assert (
        _normalize_tmdb_image_url("//image.tmdb.org/t/p/original/rel.jpg")
        == "https://image.tmdb.org/t/p/original/rel.jpg"
    )
    edge_items = [
        {"key": "neg_str", "tmdb_id": "0", "media_type": "movie", "backdrop_path": "/neg.jpg", "poster_path": ""},
        {"key": "slash_only", "tmdb_id": 100, "media_type": "movie", "backdrop_path": "/", "poster_path": "/ok_poster.jpg"},
        {"key": "proto_rel", "tmdb_id": 101, "media_type": "tv", "backdrop_path": "//cdn.example.org/tv.jpg", "poster_path": ""},
    ]
    m_bg, m_poster = _pick_tmdb_cached_images("movie", randomize=False, cached_items=edge_items)
    assert m_bg == "" and m_poster.endswith("/ok_poster.jpg")
    t_bg, _ = _pick_tmdb_cached_images("tv", randomize=False, cached_items=edge_items)
    assert t_bg == "https://cdn.example.org/tv.jpg"

    list_items_spy = Mock(return_value=edge_items)
    with patch.object(TmdbCache, "list_items", list_items_spy):
        validate_notification_template_draft("downloadAdded", valid_plain, "", safety_validator=safety)
    assert list_items_spy.call_count == 1

    # TmdbCache.list_items() 识别英文 "movie"/"tv"，只读恢复过期项 __del__ 不写盘
    import pickle

    class _FakeMemCache:
        def __init__(self):
            self.data = {}

        @staticmethod
        def is_redis():
            return False

        def set(self, key, value, ttl=None):
            self.data[key] = value

        def items(self):
            return self.data.items()

    class _FakeFileCache:
        def __init__(self, content=None):
            self.content = content
            self.writes = 0

        def get(self, key, region):
            return self.content

        def set(self, key, value, region):
            self.writes += 1

        def delete(self, key, region):
            self.writes += 1

    persisted_bytes = pickle.dumps(
        {
            "version": tmdb_cache_module.PERSISTENCE_VERSION,
            "items": {
                "en_movie": {"value": {"id": 10, "title": "M", "type": "movie"}, "expires_at": 2000},
                "en_tv": {"value": {"id": 20, "title": "T", "type": "tv"}, "expires_at": 2000},
                "expired": {"value": {"id": 30, "title": "Old", "type": "movie"}, "expires_at": 500},
            },
        }
    )
    fake_file = _FakeFileCache(persisted_bytes)
    fake_mem = _FakeMemCache()
    monkeypatch.setattr(tmdb_cache_module, "time", lambda: 1000)
    monkeypatch.setattr(tmdb_cache_module, "TTLCache", lambda **kw: fake_mem)
    monkeypatch.setattr(tmdb_cache_module, "FileCache", lambda **kw: fake_file)
    cache_inst = object.__new__(TmdbCache)
    cache_inst.__init__()
    listed = cache_inst.list_items()
    by_key = {item["key"]: item["media_type"] for item in listed}
    assert by_key == {"en_movie": "movie", "en_tv": "tv"}
    assert cache_inst._dirty is True
    cache_inst.__del__()
    assert fake_file.writes == 0

    # 8) [P2-8] 转译器保留多行 Jinja2 表达式合法换行，不破坏语法
    multiline_expr_tpl = (
        "{\n"
        "    'title': '{{\\n    title_year\\n    or title\\n}} 开始下载',\n"
        "    'text': '站点：{{\\n    site_name\\n    or \"未知\"\\n}}'\n"
        "}"
    )
    rich_multi = transpile_plain_template_to_rich_html(multiline_expr_tpl, "downloadAdded")
    assert "\\n    or" not in rich_multi
    monkeypatch.setattr(TmdbCache, "list_items", lambda self: [])
    res_multi = validate_notification_template_draft(
        "downloadAdded", multiline_expr_tpl, rich_multi, safety_validator=safety
    )
    assert res_multi["valid"] is True, res_multi

    # 9) [P2-11] validate_notification_template_draft 预览兼容自由 Markdown 模式并安全转义 HTML
    free_md_tpl = (
        "{\n"
        "    'title': '{{ title_year }}',\n"
        "    'text': '## 推荐片单\\n- **{{ site_name }}** — `4K HDR`\\n- <script>alert(1)</script>'\n"
        "}"
    )
    res_md_preview = validate_notification_template_draft(
        "downloadAdded", free_md_tpl, "", safety_validator=safety
    )
    assert res_md_preview["valid"] is True, res_md_preview
    movie_md_html = res_md_preview["previews"]["movie"]["rich_html"]
    assert movie_md_html
    assert "<b>推荐片单</b>" in movie_md_html
    assert "<b>示例站点</b>" in movie_md_html
    assert "<code>4K HDR</code>" in movie_md_html
    assert "<script>" not in movie_md_html
    assert "&lt;script&gt;" in movie_md_html


def test_site_comment_message_renders_embedded_url_button_in_rich_and_legacy_modes(monkeypatch):
    """站点新评论消息在 Rich Message 中应内嵌可点击直达按钮，在经典模式保留 Inline URL 按钮。"""
    sent_notifications = []
    chain = object.__new__(SiteChain)
    chain.messageoper = SimpleNamespace(exists_by_source=lambda _source: False)
    monkeypatch.setattr(chain, "post_message", sent_notifications.append)
    chain._post_site_messages(
        site={"name": "观众", "url": "https://audiences.me/"},
        userdata=SimpleNamespace(
            message_unread=1,
            message_unread_contents=[(
                "新评论",
                "2026-12-08 11:36:14",
                "你发布的种子收到了新评论 Tales of Qin Mu S01E112 2024 2160p Bilibili WEB-DL SDRE H264 AAC-ADWeb.\n\n"
                "评论者：匿名\n评论内容：\n麻烦问下大佬，这个SDRE和那个有啥区别呢？搜了半天没找到 [em11]",
                None,
                "https://audiences.me/details.php?id=729762#22431",
            )],
        ),
    )
    assert len(sent_notifications) == 1
    note = sent_notifications[0]
    assert note.buttons == [[{
        "text": "查看评论",
        "url": "https://audiences.me/details.php?id=729762#22431",
    }]]

    # 1) Rich Message 模式：内嵌 <tg-button-row> 胶囊按钮，位于表格后、<footer> 前
    captured_rich = []
    with _make_rich_telegram() as tg:
        def _fake_api(method_name, payload, files=None):
            captured_rich.append((method_name, payload, files))
            return {"message_id": 501, "chat": {"id": 998877}}

        tg._call_telegram_api = _fake_api  # type: ignore[method-assign]
        res = tg.send_msg(
            title=note.title,
            text=note.text,
            link=note.link,
            buttons=note.buttons,
        )
    assert res and res["success"] is True
    assert len(captured_rich) == 1
    method_name, payload, _ = captured_rich[0]
    assert method_name == "sendRichMessage"
    assert "reply_markup" not in payload
    html_out = payload["rich_message"]["html"]
    expected_btn = (
        '<tg-button-row><tg-button type="url" '
        'url="https://audiences.me/details.php?id=729762#22431">查看评论</tg-button></tg-button-row>'
    )
    assert expected_btn in html_out
    assert html_out.index("</table>") < html_out.index(expected_btn) < html_out.index("<footer>时间：2026-12-08 11:36:14</footer>")

    # 2) 经典模式降级：保留 InlineKeyboardMarkup URL 按钮，不恢复正文「查看详情」
    captured_legacy = []
    with _make_rich_telegram() as tg_legacy:
        tg_legacy._rich_message_enabled = False
        tg_legacy._bot.send_message.side_effect = (
            lambda **kw: captured_legacy.append(kw) or SimpleNamespace(message_id=502, chat=SimpleNamespace(id=998877))
        )
        res_legacy = tg_legacy.send_msg(
            title=note.title,
            text=note.text,
            link=note.link,
            buttons=note.buttons,
        )
    assert res_legacy and res_legacy["success"] is True
    assert len(captured_legacy) == 1
    assert "查看详情" not in captured_legacy[0]["text"]
    markup = captured_legacy[0]["reply_markup"]
    assert markup is not None
    assert markup.keyboard[0][0].text == "查看评论"
    assert markup.keyboard[0][0].url == "https://audiences.me/details.php?id=729762#22431"


def test_rich_url_button_rejects_unsafe_schemes_and_allows_http_and_tg():
    """URL 按钮序列化器应拦截 javascript:/file: 等非法协议，仅放行 http/https/tg://。"""
    buttons = [[
        {"text": "坏链接", "url": "javascript:alert(1)"},
        {"text": "好链接", "url": "https://audiences.me/details.php?id=1#2"},
        {"text": "TG链接", "url": "tg://user?id=777000"},
    ]]
    embedded, ok = embed_buttons_into_rich_message({"html": "<p>测试</p>"}, buttons)
    assert ok is True
    assert "javascript:" not in embedded["html"]
    assert 'url="https://audiences.me/details.php?id=1#2"' in embedded["html"]
    assert 'url="tg://user?id=777000"' in embedded["html"]

    kb = build_inline_keyboard_dict(buttons)
    assert kb == {
        "inline_keyboard": [[
            {"text": "好链接", "url": "https://audiences.me/details.php?id=1#2"},
            {"text": "TG链接", "url": "tg://user?id=777000"},
        ]]
    }

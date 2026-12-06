"""正式版 Telegram 公告（Rich Message + 经典降级）的内容、长度与发送确认测试；全程不连接 Telegram。"""

import json
from html.parser import HTMLParser
from pathlib import Path
from typing import Any

import pytest

from app.helper.notification_template_editor import validate_telegram_rich_html
from scripts.telegram_release import (
    RICH_MAX_HTML_LENGTH,
    build_release_payload,
    build_rich_release_payload,
    main,
    should_fallback_to_legacy,
    validate_telegram_response,
)


def _display_text(markup: str) -> str:
    parser = HTMLParser(convert_charrefs=True)
    parts = []
    parser.handle_data = parts.append
    parser.feed(markup)
    return "".join(parts)


def test_announcement_preserves_notes_with_readable_layout() -> None:
    """经典降级公告具有标题、条目间距、等宽镜像命令、双架构标签和链接按钮，资源标签仍按原文显示。"""
    notes = '- 修复 <CHS>、A&B 和 [资源] 识别。\n- 支持 "引号" 与 `latest`。\n'
    payload = build_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")
    assert payload["chat_id"] == "@MoviePilot_NEO"
    assert payload["text"].startswith("🎬 <b>MoviePilot NEO</b> <code>v2.16.23</code>\n<b>正式版发布</b>\n\n")
    assert '• 修复 <CHS>、A&B 和 [资源] 识别。\n\n• 支持 "引号" 与 `latest`。' in _display_text(payload["text"])
    assert "<CHS>" not in payload["text"]
    assert "<code>docker pull 4nest/moviepilot-neo:latest</code>" in payload["text"]
    assert "<b>🏷 标签</b> <code>latest</code> · <code>v2.16.23</code> · amd64 · arm64" in payload["text"]
    assert payload["parse_mode"] == "HTML"
    assert payload["link_preview_options"] == {"is_disabled": True}
    assert payload["reply_markup"]["inline_keyboard"] == [[
        {"text": "📄 完整更新日志", "url": "https://github.com/4Nest/moviepilot-neo/releases/tag/v2.16.23"},
        {"text": "🐳 Docker Hub", "url": "https://hub.docker.com/r/4nest/moviepilot-neo"},
        {"text": "🏠 项目主页", "url": "https://github.com/4Nest/moviepilot-neo"},
    ]]


def test_rich_announcement_uses_rich_html_features_and_passes_strict_validator() -> None:
    """Rich Message 公告启用标题、规格表、主题加粗列表、一键复制与语义按钮及页脚，并通过官方白名单校验。"""
    notes = (
        "- 全面支持 Telegram Rich Message：新增双栏编辑与 `sendRichMessage` 自动降级。\n"
        "- 修复 <CHS>、A&B 与 \"引号\" 识别。\n"
    )
    payload = build_rich_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")
    assert payload["chat_id"] == "@MoviePilot_NEO"
    rich_html = payload["rich_message"]["html"]

    errors, warnings = validate_telegram_rich_html(rich_html)
    assert errors == []
    assert warnings == []

    assert "<p><b>🎬 MoviePilot NEO</b> <code>v2.16.23</code> · <mark>正式版发布</mark></p>" in rich_html
    assert "<table bordered striped compact>" in rich_html
    assert "<code>amd64 · arm64</code>" in rich_html
    assert "<li><b>全面支持 Telegram Rich Message</b>：新增双栏编辑与 <code>sendRichMessage</code> 自动降级。</li>" in rich_html
    assert "<CHS>" not in rich_html
    assert '<tg-button type="copy_text" text="docker pull 4nest/moviepilot-neo:latest">📋 复制 Docker Hub</tg-button>' in rich_html
    assert '<tg-button type="copy_text" text="docker pull ghcr.io/4nest/moviepilot-neo:latest">📋 复制 GHCR</tg-button>' in rich_html
    assert '<tg-button type="url" style="primary" url="https://github.com/4Nest/moviepilot-neo/releases/tag/v2.16.23">📄 完整更新日志</tg-button>' in rich_html
    assert "<footer>MoviePilot NEO · latest · v2.16.23 · linux/amd64 &amp; linux/arm64</footer>" in rich_html


@pytest.mark.parametrize("count,collapsed", [(1, False), (6, False), (7, True), (15, True)])
def test_long_lists_can_expand_without_losing_entries(count: int, collapsed: bool) -> None:
    """短公告直接展示，长公告在经典与 Rich 两种模式均支持折叠且保留全部条目。"""
    notes = "\n".join(f"- 修复第 {index} 项问题。" for index in range(count))
    markup = build_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")["text"]
    assert ("<blockquote expandable>" in markup) is collapsed
    entries = [line for line in _display_text(markup).splitlines() if line.startswith("• ")]
    assert entries == [f"• 修复第 {index} 项问题。" for index in range(count)]

    rich_html = build_rich_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")["rich_message"]["html"]
    assert ("<details><summary>" in rich_html) is collapsed
    errors, warnings = validate_telegram_rich_html(rich_html)
    assert errors == []
    assert warnings == []
    for index in range(count):
        assert f"修复第 {index} 项问题。" in _display_text(rich_html)


def test_html_in_notes_and_version_cannot_inject_formatting_or_links() -> None:
    """版本与说明中的 HTML 必须只显示原文，不能在经典或 Rich 公告中插入标签、链接或打断结构。"""
    version = 'v2.16.23<beta>&"'
    note = '</blockquote><a href="https://example.com">内容</a>'
    payload = build_release_payload(version, f"- {note}", "4Nest/moviepilot-neo")
    assert version in _display_text(payload["text"])
    assert note in _display_text(payload["text"])
    assert '<a href=' not in payload["text"]
    assert '</blockquote>' not in payload["text"]
    assert payload["reply_markup"]["inline_keyboard"][0][0]["url"].endswith('v2.16.23%3Cbeta%3E%26%22')

    rich_payload = build_rich_release_payload(version, f"- {note}", "4Nest/moviepilot-neo")
    rich_html = rich_payload["rich_message"]["html"]
    assert version in _display_text(rich_html)
    assert note in _display_text(rich_html)
    assert '<a href="https://example.com">' not in rich_html
    errors, warnings = validate_telegram_rich_html(rich_html)
    assert errors == []
    assert warnings == []


def test_escaped_characters_do_not_prematurely_truncate_notes() -> None:
    """转义后 HTML 超过 4096 字符但显示文本未超限时，不能丢弃完整条目。"""
    note = "&<>" * 400
    payload = build_release_payload("v2.16.23", f"- {note}", "4Nest/moviepilot-neo")
    assert len(payload["text"]) > 4096
    assert f"• {note}" in _display_text(payload["text"])
    assert "更多改动" not in payload["text"]
    assert "<blockquote expandable>" in payload["text"]


def test_oversized_version_is_rejected() -> None:
    """仅版本标题就超限时两种载荷都必须失败，不能提交必然被 Telegram 拒绝的消息。"""
    with pytest.raises(ValueError, match="版本号过长"):
        build_release_payload("v" * 4096, "- 修复问题。", "4Nest/moviepilot-neo")
    with pytest.raises(ValueError, match="版本号过长"):
        build_rich_release_payload("v" * 4096, "- 修复问题。", "4Nest/moviepilot-neo")


@pytest.mark.parametrize("notes", ["", "\n", "# 自动生成记录", "- 一项修复\n不符合说明格式"])
def test_announcement_rejects_missing_or_invalid_notes(notes: str) -> None:
    """缺少维护好的改动说明时，不应向频道发送空公告或任意文本。"""
    with pytest.raises(ValueError, match="无序列表"):
        build_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")
    with pytest.raises(ValueError, match="无序列表"):
        build_rich_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")


@pytest.mark.parametrize("line", ["- " + "修复" * 40, "- " + "🚀" * 40, "- " + "长" * 5000],
                         ids=["many_bullets", "emoji", "oversized_bullet"])
def test_long_announcement_keeps_complete_bullets_and_release_link(line: str) -> None:
    """超长说明压缩为单条合法消息，不能截断条目、Unicode 字符或发布链接。"""
    notes = "\n".join([line] * 100)
    payload = build_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")
    text = _display_text(payload["text"])
    assert len(text.encode("utf-16-le")) // 2 <= 4096
    assert "更多改动请查看完整更新日志" in text
    assert payload["reply_markup"]["inline_keyboard"][0][0]["url"].endswith("/releases/tag/v2.16.23")
    assert all(item == f"• {line[2:]}" for item in text.splitlines() if item.startswith("• "))

    rich_html = build_rich_release_payload("v2.16.23", notes, "4Nest/moviepilot-neo")["rich_message"]["html"]
    assert len(rich_html) <= RICH_MAX_HTML_LENGTH
    assert "/releases/tag/v2.16.23" in rich_html
    errors, warnings = validate_telegram_rich_html(rich_html)
    assert errors == []
    assert warnings == []


def test_success_requires_a_message_in_the_target_channel() -> None:
    """只接受目标频道返回的有效消息编号，频道用户名比较不区分大小写。"""
    assert validate_telegram_response({
        "ok": True,
        "result": {"message_id": 123, "chat": {"type": "channel", "username": "moviepilot_neo"}},
    }) == 123


@pytest.mark.parametrize("response", [
    None, [], {}, {"ok": False, "description": "Forbidden"},
    {"ok": "true"}, {"ok": True, "result": True},
    {"ok": True, "result": {"message_id": 0}},
    {"ok": True, "result": {"message_id": True}},
    {"ok": True, "result": {"message_id": 123, "chat": {"type": "private", "username": "MoviePilot_NEO"}}},
    {"ok": True, "result": {"message_id": 123, "chat": {"type": "channel", "username": "another"}}},
])
def test_invalid_or_failed_response_is_not_reported_as_success(response: Any) -> None:
    """网络层成功、业务失败或错误频道不能让发布任务误报通知成功。"""
    with pytest.raises(ValueError):
        validate_telegram_response(response)


def test_should_fallback_only_on_explicit_non_auth_business_rejection() -> None:
    """仅当 Telegram 明确返回非鉴权/非限流业务拒收时允许降级经典发送，避免超时双发或掩盖权限错误。"""
    assert should_fallback_to_legacy({"ok": False, "error_code": 404, "description": "Not Found"}) is True
    assert should_fallback_to_legacy({"ok": False, "error_code": 400, "description": "Bad Request"}) is True
    assert should_fallback_to_legacy({"ok": False, "error_code": 501, "description": "Not Implemented"}) is True
    assert should_fallback_to_legacy({"ok": False, "error_code": 401, "description": "Unauthorized"}) is False
    assert should_fallback_to_legacy({"ok": False, "error_code": 403, "description": "Forbidden"}) is False
    assert should_fallback_to_legacy({"ok": False, "error_code": 429, "description": "Too Many Requests"}) is False
    assert should_fallback_to_legacy({"ok": True, "result": {"message_id": 1}}) is False
    assert should_fallback_to_legacy(None) is False


def test_prepare_and_check_cli_support_rich_and_fallback(tmp_path: Path, capsys) -> None:
    """工作流准备命令同时产出经典与 Rich 载荷，并正确校验成功与降级决策。"""
    notes_file = tmp_path / "notes.md"
    notes_file.write_text("- 修复订阅时间。\n", encoding="utf-8")
    output = tmp_path / "payload.json"
    rich_output = tmp_path / "payload-rich.json"
    assert main([
        "prepare", "--version", "v2.16.23", "--repository", "4Nest/moviepilot-neo",
        "--notes-file", str(notes_file), "--output", str(output), "--rich-output", str(rich_output),
    ]) == 0
    payload = json.loads(output.read_text(encoding="utf-8"))
    assert _display_text(payload["text"]).startswith("🎬 MoviePilot NEO")
    assert payload["parse_mode"] == "HTML"

    rich_payload = json.loads(rich_output.read_text(encoding="utf-8"))
    assert rich_payload["chat_id"] == "@MoviePilot_NEO"
    assert "<p><b>🎬 MoviePilot NEO</b> <code>v2.16.23</code> · <mark>正式版发布</mark></p>" in rich_payload["rich_message"]["html"]

    response_file = tmp_path / "response.json"
    response_file.write_text(json.dumps({
        "ok": True,
        "result": {"message_id": 456, "chat": {"type": "channel", "username": "MoviePilot_NEO"}},
    }), encoding="utf-8")
    assert main(["check", "--mode", "rich", "--response-file", str(response_file)]) == 0
    assert "正式版公告已发送（Rich Message）：https://t.me/MoviePilot_NEO/456" in capsys.readouterr().out

    response_file.write_text(json.dumps({
        "ok": False, "error_code": 404, "description": "Not Found: method not found",
    }), encoding="utf-8")
    assert main(["should-fallback", "--response-file", str(response_file)]) == 0

    response_file.write_text("<html>Bad Gateway</html>", encoding="utf-8")
    assert main(["check", "--response-file", str(response_file)]) == 1
    assert main(["should-fallback", "--response-file", str(response_file)]) == 1
    assert "已发送" not in capsys.readouterr().out

from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from app.chain.site import SiteChain
from app.schemas import SiteUserData


@pytest.mark.parametrize("metadata, expected_link", [
    ((), "https://audiences.me/"),
    (("message:1",), "https://audiences.me/"),
    ((None, "https://audiences.me/details.php?id=729762#22431"),
     "https://audiences.me/details.php?id=729762#22431"),
])
def test_site_notification_uses_optional_link_without_changing_body(monkeypatch, metadata, expected_link):
    """站点通知透传可选跳转链接，同时兼容原有三元和四元消息。"""
    sent = []
    chain = object.__new__(SiteChain)
    chain.messageoper = SimpleNamespace(exists_by_source=lambda _source: False)
    monkeypatch.setattr(chain, "post_message", sent.append)
    chain._post_site_messages(
        site={"name": "Audiences", "url": "https://audiences.me/"},
        userdata=SimpleNamespace(message_unread=1, message_unread_contents=[(
            "新评论", "2026-10-09 08:58:44", "原通知正文", *metadata,
        )]),
    )
    assert len(sent) == 1
    assert sent[0].link == expected_link
    assert sent[0].source == (metadata[0] if metadata else None)
    assert sent[0].text == "时间：2026-10-09 08:58:44\n标题：新评论\n内容：\n原通知正文"
    expected_button_text = "查看评论" if "#22431" in expected_link else "前往站点"
    assert sent[0].buttons == [[{"text": expected_button_text, "url": expected_link}]]


@pytest.mark.parametrize("head, message_link, site_url, expected_buttons", [
    (
        "新评论",
        "https://audiences.me/details.php?id=729762#22431",
        "https://audiences.me/",
        [[{"text": "查看评论", "url": "https://audiences.me/details.php?id=729762#22431"}]],
    ),
    (
        "新评论",
        "https://audiences.me/details.php?id=729762",
        "https://audiences.me/",
        [[{"text": "查看种子", "url": "https://audiences.me/details.php?id=729762"}]],
    ),
    (
        "系统通知",
        "https://hdarea.club/messages.php?action=viewmessage&id=88",
        "https://hdarea.club/",
        [[{"text": "查看消息", "url": "https://hdarea.club/messages.php?action=viewmessage&id=88"}]],
    ),
    (
        "系统通知",
        "https://hdarea.club/",
        "https://hdarea.club/",
        [[{"text": "前往站点", "url": "https://hdarea.club/"}]],
    ),
    (
        "系统通知",
        "https://example.com/notice/42",
        "https://example.com/",
        [[{"text": "查看详情", "url": "https://example.com/notice/42"}]],
    ),
    (
        "新评论",
        "javascript:alert(1)",
        "https://audiences.me/",
        [[{"text": "前往站点", "url": "https://audiences.me/"}]],
    ),
    (
        "新评论",
        "javascript:alert(1)",
        "/relative-only",
        None,
    ),
])
def test_site_notification_builds_safe_jump_buttons(
    monkeypatch, head, message_link, site_url, expected_buttons
):
    """站点消息应按链接类型生成安全的直达 URL 按钮，并过滤非法协议。"""
    sent = []
    chain = object.__new__(SiteChain)
    chain.messageoper = SimpleNamespace(exists_by_source=lambda _source: False)
    monkeypatch.setattr(chain, "post_message", sent.append)
    chain._post_site_messages(
        site={"name": "观众", "url": site_url},
        userdata=SimpleNamespace(
            message_unread=1,
            message_unread_contents=[(head, "2026-12-08 11:36:14", "正文", None, message_link)],
        ),
    )
    assert len(sent) == 1
    assert sent[0].buttons == expected_buttons


def test_site_unread_summary_notification_includes_site_button(monkeypatch):
    """无正文列表的未读汇总提醒也应附带前往站点按钮。"""
    sent = []
    chain = object.__new__(SiteChain)
    chain.messageoper = SimpleNamespace(exists_by_source=lambda _source: False)
    monkeypatch.setattr(chain, "post_message", sent.append)
    chain._post_site_messages(
        site={"name": "观众", "url": "https://audiences.me/"},
        userdata=SimpleNamespace(message_unread=3, message_unread_contents=[]),
    )
    assert len(sent) == 1
    assert sent[0].link == "https://audiences.me/"
    assert sent[0].buttons == [[{"text": "前往站点", "url": "https://audiences.me/"}]]


@pytest.mark.parametrize("domain, url, ratio, user_level, expected_warning", [
    ("colapt.com", "https://www.colapt.com/", 0.13293872859055073, "User", True),
    ("https://www.colapt.com/", "https://www.colapt.com/", 0.5, "User", True),
    (None, "https://www.colapt.com/", None, "User", False),
    ("m-team.cc", "https://kp.m-team.cc/", 0.5, "User", True),
    ("colapt.com.invalid", "https://colapt.com.invalid/", 0.5, "User", True),
    ("m-team.cc", "https://kp.m-team.cc/", 1.0, "User", False),
    ("m-team.cc", "https://kp.m-team.cc/", 0.5, "VIP", False),
    ("m-team.cc", "https://kp.m-team.cc/", None, "User", False),
])
def test_site_ratio_warning_respects_traffic_basis(
    monkeypatch, domain, url, ratio, user_level, expected_warning,
):
    """计费口径分享率低于 1 且非 VIP 时触发预警，空分享率/VIP/达标不触发，数据保存与站内信正常。"""
    userdata = SiteUserData(
        upload=1821130752, download=13699023387, ratio=ratio, user_level=user_level,
        message_unread=1, message_unread_contents=[("新消息", "2026-10-19", "正文")],
    )
    site = {"id": 42, "name": "Cola", "domain": domain, "url": url}
    oper = Mock()
    monkeypatch.setattr("app.chain.site.SiteOper", lambda: oper)
    monkeypatch.setattr("app.chain.site.eventmanager.send_event", Mock())
    chain = object.__new__(SiteChain)
    monkeypatch.setattr(chain, "run_module", Mock(return_value=userdata))
    sent = []
    monkeypatch.setattr(chain, "post_message", sent.append)

    assert chain.refresh_userdata(site) is userdata

    oper.update_userdata.assert_called_once()
    assert oper.update_userdata.call_args.kwargs["payload"] == userdata.model_dump()
    assert sent[0].title == "【站点 Cola 消息】"
    assert sent[0].text == "时间：2026-10-19\n标题：新消息\n内容：\n正文"
    warnings = [message for message in sent if message.title == "【站点分享率低预警】"]
    assert bool(warnings) is expected_warning
    assert len(sent) == 1 + int(expected_warning)

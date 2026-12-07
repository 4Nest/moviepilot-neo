"""RSS 工作流和站点订阅的描述传递回归测试。"""
from datetime import datetime
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from app.chain import torrents as torrents_module
from app.chain.torrents import TorrentsChain
from app.core.context import MediaInfo, TorrentInfo
from app.helper.message import TemplateContextBuilder, TemplateHelper
from app.schemas import ActionContext
from app.workflow.actions import fetch_rss as rss_module
from app.workflow.actions.fetch_rss import FetchRssAction


@pytest.fixture
def rss_items():
    """构造名称和描述已分开的 RSS 条目。"""
    return [{
        "title": "Beyond Time's Gaze S01E43 2025 2160p WEB-DL H265 AAC-ADWeb",
        "description": "国创连载 光阴之外 第43集 [玄机科技出品]",
        "enclosure": "https://example.com/example.torrent",
        "link": "https://example.com/details",
        "size": 1024,
        "pubdate": datetime(2026, 5, 19, 8, 30, 0),
    }]


@pytest.mark.parametrize("match_media", [False, True])
def test_execute_preserves_rss_description_for_recognition_and_notification(monkeypatch, rss_items, match_media):
    """工作流使用 core 种子对象并传递描述，识别和通知均可读取副标题。"""
    rss = Mock()
    rss.parse.return_value = rss_items
    media = Mock()
    media.recognize_by_meta.return_value = MediaInfo(title="光阴之外", year="2025")
    monkeypatch.setattr(rss_module, "RssHelper", lambda: rss)
    monkeypatch.setattr(rss_module, "MediaChain", lambda: media)
    monkeypatch.setattr(rss_module.global_vars, "is_workflow_stopped", lambda _: False)
    context = FetchRssAction("fetch-rss").execute(
        workflow_id=1, params={"url": "https://example.com/rss.xml", "match_media": match_media},
        context=ActionContext(),
    )
    torrent_info = context.torrents[0].torrent_info
    assert isinstance(torrent_info, TorrentInfo)
    assert torrent_info.category is None
    assert callable(torrent_info.to_dict)
    assert torrent_info.pubdate == "2026-05-19 08:30:00"
    assert torrent_info.description == rss_items[0]["description"]
    assert context.torrents[0].meta_info.subtitle == rss_items[0]["description"]
    if match_media:
        assert media.recognize_by_meta.call_args.args[0].subtitle == rss_items[0]["description"]
    template_context = TemplateContextBuilder().build(torrentinfo=torrent_info)
    rendered = TemplateHelper.render_with_context(
        "名称：{{ torrent_title }}\n描述：{{ description }}", template_context,
    )
    assert rendered == f"名称：{rss_items[0]['title']}\n描述：{rss_items[0]['description']}"


def test_site_rss_preserves_description(monkeypatch, rss_items):
    """站点 RSS 刷新与工作流应一致地保留独立描述。"""
    rss = Mock()
    rss.parse.return_value = rss_items
    site = {"id": 1, "name": "测试站点", "rss": "https://example.com/rss.xml"}
    monkeypatch.setattr(torrents_module, "RssHelper", lambda: rss)
    monkeypatch.setattr(torrents_module, "SitesHelper", lambda: SimpleNamespace(get_indexer=lambda _: site))
    torrents = object.__new__(TorrentsChain).rss("example.com")
    assert len(torrents) == 1
    assert torrents[0].title == "Beyond Time's Gaze S01E43 2025 2160p WEB-DL H265 AAC-ADWeb"
    assert torrents[0].description == "国创连载 光阴之外 第43集 [玄机科技出品]"
    assert torrents[0].site_name == "测试站点"


@pytest.mark.parametrize("use_proxy", [False, True])
def test_execute_propagates_proxy_to_torrent_info(monkeypatch, rss_items, use_proxy):
    """工作流获取 RSS 的代理开关应透传到产出的 TorrentInfo.site_proxy。"""
    captured = {}

    class _FakeRssHelper:
        def parse(self, **kwargs):
            captured.update(kwargs)
            return rss_items

    monkeypatch.setattr(rss_module, "RssHelper", _FakeRssHelper)
    monkeypatch.setattr(rss_module.global_vars, "is_workflow_stopped", lambda _: False)
    monkeypatch.setattr(
        rss_module,
        "settings",
        SimpleNamespace(PROXY={"https": "http://proxy.local:7890"}),
    )

    context = FetchRssAction("fetch-rss").execute(
        workflow_id=1,
        params={"url": "https://example.com/rss.xml", "proxy": use_proxy},
        context=ActionContext(),
    )

    expected_proxy = {"https": "http://proxy.local:7890"} if use_proxy else None
    assert captured["proxy"] == expected_proxy
    assert context.torrents[0].torrent_info.site_proxy is use_proxy


def test_rss_labels_propagate_to_torrent_filter_and_notification(monkeypatch):
    """RSS 分离出的站点标签应完整透传至 TorrentInfo、规则过滤与通知模板渲染。"""
    from app.helper.torrent import TorrentHelper
    from app.modules.telegram.rich import build_rich_message

    parsed_item = {
        "title": "Swallowed Star S07E253 2026 2160p WEB-DL H265 DDP2.0-ADWeb",
        "description": "[国创连载] 吞噬星空 第七季 第253集",
        "labels": ["国语", "中字", "动画", "官方"],
        "enclosure": "https://audiences.me/download.php?id=1",
        "link": "https://audiences.me/details.php?id=1",
        "size": 2018634629,
        "pubdate": datetime(2026, 12, 7, 19, 32, 18),
    }
    rss = Mock()
    rss.parse.side_effect = lambda *_args, **_kwargs: [dict(parsed_item)]
    site = {"id": 1, "name": "观众", "rss": "https://audiences.me/torrentrss.php?icat=1&ismalldescr=1&isize=1&itags=1"}
    monkeypatch.setattr(torrents_module, "RssHelper", lambda: rss)
    monkeypatch.setattr(torrents_module, "SitesHelper", lambda: SimpleNamespace(get_indexer=lambda _: site))

    # 1. 站点 RSS 链路
    site_torrents = object.__new__(TorrentsChain).rss("audiences.me")
    assert len(site_torrents) == 1
    site_torrent = site_torrents[0]
    assert site_torrent.title == parsed_item["title"]
    assert site_torrent.description == parsed_item["description"]
    assert site_torrent.labels == ["国语", "中字", "动画", "官方"]

    # 2. 工作流 RSS 链路
    monkeypatch.setattr(rss_module, "RssHelper", lambda: rss)
    monkeypatch.setattr(rss_module.global_vars, "is_workflow_stopped", lambda _: False)
    wf_ctx = FetchRssAction("fetch-rss").execute(
        workflow_id=1,
        params={"url": site["rss"], "match_media": False},
        context=ActionContext(),
    )
    assert wf_ctx.torrents[0].torrent_info.labels == ["国语", "中字", "动画", "官方"]

    # 3. 过滤规则与通知模板均可独立读取 labels / description / torrent_title
    assert TorrentHelper().filter_torrent(site_torrent, {"include": "官方"}) is True
    assert TorrentHelper().filter_torrent(site_torrent, {"exclude": "国语"}) is False
    tpl_ctx = TemplateContextBuilder().build(torrentinfo=site_torrent)
    rendered = TemplateHelper.render_with_context(
        "站点：{{ site_name }}\n标签：{{ labels }}\n名称：{{ torrent_title }}\n描述：{{ description }}",
        tpl_ctx,
    )
    assert "标签：国语 中字 动画 官方" in rendered
    assert "名称：Swallowed Star S07E253 2026 2160p WEB-DL H265 DDP2.0-ADWeb" in rendered
    assert "描述：[国创连载] 吞噬星空 第七季 第253集" in rendered
    rich_msg, _files = build_rich_message(
        title="吞噬星空 (2020) S01E253 开始下载",
        text=rendered,
        torrent_link=site_torrent.page_url,
    )
    rich_html = rich_msg["html"]
    assert "<code>国语</code> <code>中字</code> <code>动画</code> <code>官方</code>" in rich_html
    assert "[国创连载] 吞噬星空 第七季 第253集" in rich_html

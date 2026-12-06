# -*- coding: utf-8 -*-
from urllib.parse import parse_qs, urlsplit

import pytest

from app.modules.indexer.parser.nexus_php import NexusPhpSiteUserInfo


def _build_parser() -> NexusPhpSiteUserInfo:
    """
    构造 NexusPHP 解析器测试实例。
    """
    return NexusPhpSiteUserInfo(
        site_name="NexusPHP",
        url="https://example.com/",
        site_cookie="",
        apikey=None,
        token=None,
    )


def test_nexus_php_seeding_next_page_stops_when_userid_missing():
    """
    userid 未识别且下一页也缺少 userid 时应停止翻页而不是抛出异常。
    """
    parser = _build_parser()
    html_text = """
    <html>
      <body>
        <table class="torrents">
          <tr><td>标题</td><td>大小</td><td>在做种</td></tr>
        </table>
        <a href="getusertorrentlistajax.php?page=2">下一页</a>
      </body>
    </html>
    """

    next_page = parser._parse_user_torrent_seeding_info(html_text, multi_page=True)

    assert next_page is None


def test_nexus_php_seeding_next_page_checks_userid_parameter_name():
    """
    下一页链接缺少 userid 参数时，即使链接中包含用户 ID 字符串也应补齐 userid。
    """
    parser = _build_parser()
    parser.userid = "12"
    html_text = """
    <html>
      <body>
        <table class="torrents">
          <tr><td>标题</td><td>大小</td><td>在做种</td></tr>
        </table>
        <a href="getusertorrentlistajax.php?page=12&type=seeding">下一页</a>
      </body>
    </html>
    """

    next_page = parser._parse_user_torrent_seeding_info(html_text, multi_page=True)
    query_params = parse_qs(urlsplit(next_page).query)

    assert query_params["page"] == ["12"]
    assert query_params["type"] == ["seeding"]
    assert query_params["userid"] == ["12"]



@pytest.mark.parametrize("detail, expected", [
    ("<table><tr><td>等级</td><td>(士兵)User</td></tr></table>", "User"),
    ('<table><tr><td>等级</td><td><img title=" (军官) Elite User "></td></tr></table>', "Elite User"),
    ('<a href="userdetails.php?id=12">[(士兵)User]</a>', "User"),
    ("<table><tr><td>等级</td><td>Power User</td></tr></table>", "Power User"),
    ("<table><tr><td>等级</td><td>(士兵)  </td></tr></table>", "(士兵)"),
    ("<table><tr><td>等级</td><td>User (士兵)</td></tr></table>", "User (士兵)"),
])
def test_nexus_php_detail_user_level_group_prefix(detail: str, expected: str) -> None:
    """
    详情页等级仅在组名前缀和等级并存时移除组名。
    """
    parser = _build_parser()
    parser._parse_user_detail_info(detail)

    assert parser.user_level == expected


def test_nexus_php_traffic_info_skips_html_tag_attributes_with_digits() -> None:
    """
    TTG 等站点在上传/下载量链接标签中携带 data-noop="1" 等含数字属性时，应跳过标签并正确解析流量与分享率。
    """
    parser = _build_parser()
    html_text = (
        '<font color=1900D1>分享率 :</font> <font color=#000000>6.718</font>&nbsp;&nbsp;'
        '<font color=green>上传量 : </font> <font color=black>'
        '<a href="#" data-noop="1" title="15,041,684.39 MB">14.345 TB</a></font>&nbsp;&nbsp;'
        '<font color=darkred>下载量 :</font> <font color=black>'
        '<a href="#" data-noop="1" title="2,239,019.50 MB">2.135 TB</a></font>'
    )

    parser._parse_user_traffic_info(html_text)

    assert parser.upload == parser.num_filesize("14.345 TB")
    assert parser.download == parser.num_filesize("2.135 TB")
    assert parser.ratio == pytest.approx(6.718)


def test_nexus_php_traffic_info_keeps_standard_html_and_ignores_total_prefix() -> None:
    """
    常规 NexusPHP 页面正常解析，且不会误匹配“总上传量/总下载量”。
    """
    parser = _build_parser()
    html_text = (
        "<span>总上传量: 999 TB</span>"
        "<span>总下载量: 888 TB</span>"
        "<font class='color_ratio'>分享率:</font> 12.345 "
        "<font class='color_uploaded'>上传量:</font> 5.50 TiB "
        "<font class='color_downloaded'>下载量:</font> 512.00 GiB"
    )

    parser._parse_user_traffic_info(html_text)

    assert parser.upload == parser.num_filesize("5.50 TiB")
    assert parser.download == parser.num_filesize("512.00 GiB")
    assert parser.ratio == pytest.approx(12.345)


def test_nexus_php_traffic_info_parses_split_inline_unit_span_like_dstudio() -> None:
    """
    Depth Studio 等新版卡片式 NexusPHP 将数值与单位拆为相邻 span 时，应正确提取上传量、下载量与分享率。
    """
    parser = _build_parser()
    html_text = """
    <div class="info-card-stats">
      <span class="info-stat info-stat-ratio">
        <span class="info-stat-copy">
          <span class="info-stat-label color_ratio">分享率</span>
          <span class="info-stat-value">245,950.741</span>
        </span>
      </span>
      <span class="info-stat info-stat-uploaded">
        <span class="info-stat-copy">
          <span class="info-stat-label color_uploaded">上传量</span>
          <span class="info-stat-value">1.521 <span class="info-stat-unit">TB</span></span>
        </span>
      </span>
      <span class="info-stat info-stat-downloaded">
        <span class="info-stat-copy">
          <span class="info-stat-label color_downloaded">下载量</span>
          <span class="info-stat-value">6.48 <span class="info-stat-unit">MB</span></span>
        </span>
      </span>
    </div>
    """

    parser._parse_user_traffic_info(html_text)

    assert parser.upload == parser.num_filesize("1.521 TB")
    assert parser.download == parser.num_filesize("6.48 MB")
    assert parser.ratio == pytest.approx(245950.741)


def test_nexus_php_detail_transfer_row_fallbacks_upload_download_without_actual_prefix() -> None:
    """
    首页流量缺失时，详情页「传输」行应兜底补齐上传/下载量与分享率，且不被「实际上传量/实际下载量」覆盖。
    """
    parser = _build_parser()
    detail_html = """
    <table>
      <tr>
        <td>传输</td>
        <td>
          <table>
            <tr><td><strong>分享率</strong>: <font>245,950.740</font>（<strong>实际分享率</strong>：3.775）</td></tr>
            <tr><td><strong>上传量</strong>: 1.521 TB</td><td><strong>下载量</strong>: 6.48 MB</td></tr>
            <tr><td><strong>实际上传量</strong>: 9.999 TB</td><td><strong>实际下载量</strong>: 412.48 GB</td></tr>
          </table>
        </td>
      </tr>
    </table>
    """

    parser._parse_user_detail_info(detail_html)

    assert parser.upload == parser.num_filesize("1.521 TB")
    assert parser.download == parser.num_filesize("6.48 MB")
    assert parser.ratio == pytest.approx(245950.740)


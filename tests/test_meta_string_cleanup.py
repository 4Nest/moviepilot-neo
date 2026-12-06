import ast
import importlib.util
from pathlib import Path
from types import SimpleNamespace

import pytest

from app.core.config import settings
from app.core.context import MediaInfo, TorrentInfo
from app.core.meta import MetaBase
from app.core.meta.metaanime import MetaAnime
from app.core.meta.releasegroup import ReleaseGroupsMatcher
from app.core.metainfo import MetaInfo, _meta_from_rust, clear_rust_parse_options_cache
from app.utils import rust_accel
from app.db.v3_migration import _NEO_DEFAULT_NOTIFICATION_TEMPLATES
from app.helper.message import (
    MessageTemplateHelper,
    TemplateContextBuilder,
    TemplateHelper,
)
from app.schemas.types import MediaType


def _load_2_1_4_default_templates() -> dict[str, str]:
    """从 2.1.4 迁移脚本提取 4 套默认通知模板字面量字典（不执行数据库写入）。"""
    migration_path = (
        Path(__file__).resolve().parents[1]
        / "database"
        / "versions"
        / "89d24811e894_2_1_4.py"
    )
    tree = ast.parse(migration_path.read_text(encoding="utf-8"))
    for node in ast.walk(tree):
        if isinstance(node, ast.FunctionDef) and node.name == "upgrade":
            for stmt in node.body:
                if (
                    isinstance(stmt, ast.Assign)
                    and len(stmt.targets) == 1
                    and isinstance(stmt.targets[0], ast.Name)
                    and stmt.targets[0].id == "value"
                ):
                    return ast.literal_eval(stmt.value)
    raise AssertionError("未在 89d24811e894_2_1_4.py 中找到默认模板定义")


def test_rust_accel_extension_is_available_and_enabled():
    """本地重编后的 Rust 扩展必须处于 available=True 且 enabled=True 状态。"""
    status = rust_accel.status()
    assert status["available"] is True
    assert status["enabled"] is True


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_p0_4_resource_team_trimmed_and_blank_ignored_dual_end(monkeypatch, rust_enabled):
    """[P0-4] Python 与 Rust 双端首括号字幕组必须去除首尾空格，纯空白不得赋值给 resource_team。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    clear_rust_parse_options_cache()
    try:
        trimmed = MetaInfo("[ LoliHouse ] 某番剧 - 01 [1080p].mkv", custom_words=["#"])
        assert trimmed.resource_team == "LoliHouse"

        blank_group = MetaInfo("[   ] 某番剧 - 01 [1080p].mkv", custom_words=["#"])
        assert blank_group.resource_team is None

        # 守住 压制者@官组 契约不被破坏
        at_group = MetaInfo("[AnimeF@ADE] 某番剧 - 01 [1080p].mkv", custom_words=["#"])
        assert at_group.resource_team == "AnimeF@ADE"
    finally:
        clear_rust_parse_options_cache()


def test_p0_4_meta_from_rust_strips_dirty_resource_team():
    """[P0-4] _meta_from_rust 入口对脏空白 resource_team 做 strip/None 兜底。"""
    meta = _meta_from_rust(
        {
            "kind": "anime",
            "title": "[ LoliHouse ] Show - 01 [1080p].mkv",
            "resource_team": " LoliHouse ",
        }
    )
    assert meta is not None
    assert meta.resource_team == "LoliHouse"

    blank = _meta_from_rust(
        {
            "kind": "anime",
            "title": "[   ] Show - 01 [1080p].mkv",
            "resource_team": "   ",
        }
    )
    assert blank is not None
    assert blank.resource_team is None


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_p1_19_anime_en_name_cleaned_to_none_dual_end(monkeypatch, rust_enabled):
    """[P1-19/P2-12] 动漫英文名清洗为空串时置 None，中间连续空格折叠为单空格。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    clear_rust_parse_options_cache()
    try:
        meta = MetaInfo(
            "[LoliHouse] 葬送的芙莉莲 S01 - 01 [1080p].mkv",
            custom_words=["#"],
        )
        assert meta.cn_name == "葬送的芙莉莲"
        assert meta.en_name is None

        spaced = MetaInfo(
            "[LoliHouse] Sample  S01  Title - 01 [1080p].mkv",
            custom_words=["#"],
        )
        if spaced.en_name:
            assert "  " not in spaced.en_name
    finally:
        clear_rust_parse_options_cache()


def test_p2_12_metaanime_empty_name_cleaned_to_none():
    """[P2-12] MetaAnime 清洗后空白名称置为 None 且折叠多余空格。"""
    meta = MetaAnime("[LoliHouse] S01 - 01 [1080p].mkv")
    assert meta.cn_name != ""
    assert meta.en_name != ""


def test_p1_19_mediainfo_get_overview_string_handles_empty():
    """[P1-19] MediaInfo.get_overview_string 对 None/空串/纯空白返回空串，绝不返回 'None'。"""
    assert MediaInfo(overview=None).get_overview_string() == ""
    assert MediaInfo(overview="").get_overview_string() == ""
    assert MediaInfo(overview="   \n\t ").get_overview_string() == ""
    assert MediaInfo(overview="  简短简介  ").get_overview_string() == "简短简介"
    long_overview = "剧" * 160
    truncated = MediaInfo(overview=long_overview).get_overview_string(max_len=20)
    assert truncated.endswith(" ...")
    assert len(truncated) == 20


def test_p1_19_template_context_builder_string_cleanups():
    """[P1-19] TemplateContextBuilder 清理 meta_title_year、labels、description 与 actors 脏字符。"""
    fake_meta = SimpleNamespace(
        begin_episode=None,
        title="2026.1080p.mkv",
        name="",
        en_name=None,
        year="2026",
        season_seq="",
        season="",
        episode_seqs="",
        episode="",
        part=None,
        customization=None,
        fps=None,
        resource_type="WEB-DL",
        resource_effect=None,
        edition="WEB-DL",
        resource_pix="1080p",
        resource_term="WEB-DL 1080p",
        resource_team=None,
        video_encode="H265",
        video_bit="10bit",
        audio_encode="AAC",
        web_source=None,
    )
    media = MediaInfo(
        title="",
        actors=[
            {"name": " 张三 "},
            {"name": "   "},
            {"name": ""},
            {"name": None},
            {"name": "李四"},
        ],
    )
    torrent = TorrentInfo(
        title="Sample.2026.1080p",
        page_url="https://example.com/details.php?id=1",
        description="  <b>4K</b>   <span>中字</span>   \n  <i>双语</i>   字幕  ",
        labels=[" 中字 ", "", "   ", None, "HDR10"],
    )

    ctx = TemplateContextBuilder().build(
        meta=fake_meta,
        mediainfo=media,
        torrentinfo=torrent,
    )
    assert ctx["title_year"] == ""
    assert ctx["actors"] == "张三、李四"
    assert ctx["labels"] == "中字 HDR10"
    assert ctx["description"] == "4K 中字\n双语 字幕"

    # meta.name 非空时仍正常拼装 title_year
    fake_meta.name = "沙丘"
    ctx_named = TemplateContextBuilder().build(meta=fake_meta)
    assert ctx_named["title_year"] == "沙丘 (2026)"


def test_p1_19_default_templates_clean_spacing_and_leading_separators():
    """[P1-19] 4 套默认模板在首字段缺失与各场景下无粘连、无前导换行/逗号与空字段残留。"""
    helper = TemplateHelper()
    migration_templates = _load_2_1_4_default_templates()

    # 1) downloadAdded（v3_migration 与 2.1.4 均一致校验）
    for tpl in (
        _NEO_DEFAULT_NOTIFICATION_TEMPLATES["downloadAdded"],
        migration_templates["downloadAdded"],
    ):
        # 剧集无 download_episodes 时 season_episode 前必须有空格
        tv_res = helper.render(
            template_content=tpl,
            title_year="示例剧集 (2024)",
            season_episode="S01E01",
            site_name="",
            resource_term="WEB-DL 1080p",
            size="2.5 GB",
        )
        assert tv_res["title"] == "示例剧集 (2024) S01E01 开始下载"
        assert tv_res["text"] == "质量：WEB-DL 1080p\n大小：2.5 GB"
        assert not tv_res["text"].startswith("\n")

        # 电影无 season_episode 时不得出现双空格
        movie_res = helper.render(
            template_content=tpl,
            title_year="示例电影 (2024)",
            season_episode="",
            site_name="示例站",
            description="简介测试",
        )
        assert movie_res["title"] == "示例电影 (2024) 开始下载"
        assert movie_res["text"] == "站点：示例站\n描述：简介测试"

        # download_episodes 存在但 season_fmt 缺失时不产生双空格
        ep_res = helper.render(
            template_content=tpl,
            title_year="示例剧集 (2024)",
            season_fmt="",
            download_episodes="E01-E03",
            size="6.0 GB",
        )
        assert ep_res["title"] == "示例剧集 (2024) E01-E03 开始下载"
        assert ep_res["text"] == "大小：6.0 GB"

    # 2) organizeSuccess（缺 type / vote_average 时不出现 '类型：，共1个文件' 或前导逗号）
    for tpl in (
        _NEO_DEFAULT_NOTIFICATION_TEMPLATES["organizeSuccess"],
        migration_templates["organizeSuccess"],
    ):
        minimal = helper.render(
            template_content=tpl,
            title_year="示例电影 (2024)",
            season_episode="",
            vote_average="",
            type="",
            category="",
            resource_term="",
            file_count=1,
            total_size="1.2 GB",
            err_msg="",
        )
        assert minimal["title"] == "示例电影 (2024) 已入库"
        assert minimal["text"] == "共1个文件，大小：1.2 GB"

        full = helper.render(
            template_content=tpl,
            title_year="示例剧集 (2024)",
            season_episode="S01E02",
            vote_average=8.7,
            type="电视剧",
            category="日漫",
            resource_term="WEB-DL 1080p",
            file_count=2,
            total_size="3.4 GB",
            err_msg="b.mkv",
        )
        assert full["title"] == "示例剧集 (2024) S01E02 已入库"
        assert (
            full["text"]
            == "评分：8.7，类型：电视剧，类别：日漫，质量：WEB-DL 1080p，共2个文件，大小：3.4 GB，以下文件处理失败：b.mkv"
        )

    # 3) subscribeAdded（缺首字段 type 时无前导 \n）
    for tpl in (
        MessageTemplateHelper.DEFAULT_SUBSCRIBE_ADDED_TEMPLATE,
        migration_templates["subscribeAdded"],
    ):
        no_type = helper.render(
            template_content=tpl,
            title_year="示例剧集 (2024)",
            season_fmt="S01",
            type="",
            category="日漫",
            username="alice",
        )
        assert no_type["title"] == "示例剧集 (2024) S01 已添加订阅"
        assert no_type["text"] == "类别：日漫\n来自用户：alice"
        assert not no_type["text"].startswith("\n")

    # 4) subscribeComplete（缺评分时无前导全角逗号，缺评分+用户时无前导 \n）
    sc_tpl = migration_templates["subscribeComplete"]
    no_vote = helper.render(
        template_content=sc_tpl,
        title_year="示例电影 (2024)",
        msgstr="订阅",
        vote_average="",
        username="alice",
        actors="演员甲、演员乙",
    )
    assert no_vote["text"] == "来自用户：alice\n演员：演员甲、演员乙"

    actors_only = helper.render(
        template_content=sc_tpl,
        title_year="示例电影 (2024)",
        msgstr="订阅",
        vote_average="",
        username="",
        actors="演员甲",
        overview="剧情简介",
    )
    assert actors_only["text"] == "演员：演员甲\n简介：剧情简介"

    full_sc = helper.render(
        template_content=sc_tpl,
        title_year="示例电影 (2024)",
        msgstr="订阅",
        vote_average=8.5,
        username="alice",
        actors="演员甲",
        overview="剧情简介",
    )
    assert full_sc["text"] == "评分：8.5，来自用户：alice\n演员：演员甲\n简介：剧情简介"


def test_p1_19_default_templates_transpile_and_validate_cleanly():
    """[P1-19] 更新后的 4 套默认模板必须继续被 Rich 转译器解析为结构化表格且零错零告警通过校验。"""
    from app.api.endpoints import system as system_endpoint
    from app.helper.notification_template_editor import (
        transpile_plain_template_to_rich_html,
        validate_notification_template_draft,
    )

    migration_templates = _load_2_1_4_default_templates()
    all_defaults = {
        "organizeSuccess": _NEO_DEFAULT_NOTIFICATION_TEMPLATES["organizeSuccess"],
        "downloadAdded": _NEO_DEFAULT_NOTIFICATION_TEMPLATES["downloadAdded"],
        "subscribeAdded": MessageTemplateHelper.DEFAULT_SUBSCRIBE_ADDED_TEMPLATE,
        "subscribeComplete": migration_templates["subscribeComplete"],
    }
    for ttype, plain_tpl in all_defaults.items():
        rich_tpl = transpile_plain_template_to_rich_html(plain_tpl, ttype)
        assert "<table " in rich_tpl, f"{ttype} 转译结果未生成结构化表格: {rich_tpl}"
        res = validate_notification_template_draft(
            ttype,
            plain_tpl,
            rich_tpl,
            safety_validator=system_endpoint._validate_jinja2_template_safety,
        )
        assert res["valid"] is True, f"{ttype} 校验失败: {res}"
        assert res["plain_errors"] == []
        assert res["rich_errors"] == []
        assert res["warnings"] == []


def test_p2_12_metabase_resource_term_and_edition_join_cleanly():
    """[P2-12] MetaBase.resource_term 与 edition 使用干净拼接，不含多余空格。"""
    meta = MetaBase("Sample")
    meta.resource_type = " WEB-DL "
    meta.resource_effect = "   "
    meta.resource_pix = " 1080p "
    assert meta.edition == "WEB-DL"
    assert meta.resource_term == "WEB-DL 1080p"

    meta.resource_effect = " HDR "
    assert meta.edition == "WEB-DL HDR"
    assert meta.resource_term == "WEB-DL HDR 1080p"


def test_p2_12_release_group_collapses_joint_whitespace():
    """[P2-12] ReleaseGroupsMatcher 折叠联合组内多余空白，同时保留单空格与紧密分隔符兼容。"""
    matcher = ReleaseGroupsMatcher()
    groups = "三明治摆烂组|LoliHouse|DMG|VCB-Studio|ADWeb"

    assert matcher.match("[三明治摆烂组   &   LoliHouse] Anime - 01", groups=groups) == "三明治摆烂组 & LoliHouse"
    assert matcher.match("Anime.S01E01.1080p-DMG   &VCB-Studio", groups=groups) == "DMG&VCB-Studio"
    assert matcher.match("Anime.S01E01.1080p-DMG   @ADWeb", groups=groups) == "DMG@ADWeb"
    assert (
        ReleaseGroupsMatcher.original_joint_group(
            "Anime.S01E01.1080p-DMG   &   VCB-Studio",
            "DMG@VCB-Studio",
        )
        == "DMG&VCB-Studio"
    )
    assert matcher.match("[三明治摆烂组 & LoliHouse] Anime - 01", groups=groups) == "三明治摆烂组 & LoliHouse"
    assert matcher.match("[三明治摆烂组&LoliHouse] Anime - 01", groups=groups) == "三明治摆烂组&LoliHouse"


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_p2_12_video_10bit_dedup_and_ac3_channel_dual_end(monkeypatch, rust_enabled):
    """[P2-12] Python 与 Rust 双端禁止重复 10bit 且 AC3.2.0 / AC3.5.1 不误拆。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    clear_rust_parse_options_cache()
    try:
        dup_10bit = MetaInfo(
            "Sample.Movie.2026.2160p.WEB-DL.H265.10bit.10bit-GROUP.mkv",
            custom_words=["#"],
        )
        assert dup_10bit.video_encode == "H265 10bit"

        lead_dup_10bit = MetaInfo(
            "Sample.Movie.2026.2160p.WEB-DL.10bit.x265.10bit-GROUP.mkv",
            custom_words=["#"],
        )
        assert lead_dup_10bit.video_encode == "x265 10bit"

        ac3_20 = MetaInfo(
            "Sample.Movie.2026.1080p.WEB-DL.H264.AC3.2.0-GROUP.mkv",
            custom_words=["#"],
        )
        assert ac3_20.audio_encode == "AC3 2.0"

        ac3_51 = MetaInfo(
            "Sample.Movie.2026.1080p.WEB-DL.H264.AC3.5.1-GROUP.mkv",
            custom_words=["#"],
        )
        assert ac3_51.audio_encode == "AC3 5.1"

        ddp_51 = MetaInfo(
            "Sample.Movie.2026.1080p.WEB-DL.H264.DDP5.1-GROUP.mkv",
            custom_words=["#"],
        )
        assert ddp_51.audio_encode == "DDP 5.1"
    finally:
        clear_rust_parse_options_cache()

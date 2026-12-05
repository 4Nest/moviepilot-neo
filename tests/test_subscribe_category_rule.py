# -*- coding: utf-8 -*-
"""二级分类订阅规则与电视剧订阅下载回填。"""
from types import SimpleNamespace
from unittest.mock import patch

from app.helper.torrent import normalize_filter_pattern, resolve_runtime_filter_pattern
from app.schemas.types import MediaType, SystemConfigKey
import tests.test_subscribe_chain as subscribe_chain_test

# 以模块属性访问，避免把 TestCase 类导入本模块全局而被 pytest 重复收集
SUBSCRIBE_CHAIN_MODULE = subscribe_chain_test.SUBSCRIBE_CHAIN_MODULE
SUBSCRIBE_STATE_MODULE = SUBSCRIBE_CHAIN_MODULE._subscribe_state
SubscribeChain = subscribe_chain_test.SubscribeChain
match_rule = SUBSCRIBE_CHAIN_MODULE.match_subscribe_category_rule
build_backfill = SUBSCRIBE_CHAIN_MODULE.build_subscribe_backfill

_ANIME_RULE = {
    "type": "电视剧", "categories": ["日番", "国漫"],
    "include": "ADWeb", "sites": [3], "save_path": "/media/anime/{name}",
}


def _system_config(values: dict):
    """按配置键返回固定值的 SystemConfigOper 替身。"""

    class _SystemConfigOper:
        def get(self, key, *args, **kwargs):
            return values.get(key.value if hasattr(key, "value") else key)

    return _SystemConfigOper


def test_match_rule_by_type_and_category():
    """按媒体类型与分类名匹配，停用规则跳过，多条命中取第一条。"""
    movie_rule = {"type": "电影", "categories": ["日番"], "include": "movie"}
    disabled = {"type": "电视剧", "categories": ["日番"], "include": "off", "enabled": False}
    rules = [movie_rule, disabled, _ANIME_RULE, {"type": "电视剧", "categories": ["日番"], "include": "later"}]

    assert match_rule(MediaType.TV, "日番", rules) is _ANIME_RULE
    assert match_rule(MediaType.MOVIE, "日番", rules) is movie_rule
    assert match_rule(MediaType.TV, "国产剧", rules) is None
    assert match_rule(MediaType.TV, None, rules) is None
    assert match_rule(MediaType.TV, "日番", None) is None


def test_default_kwargs_precedence_explicit_then_rule_then_default():
    """显式传入 > 二级分类规则 > 电视剧默认规则，保存路径中的 {name} 替换为媒体名称。"""
    defaults = {SystemConfigKey.DefaultTvSubscribeConfig.value: {
        "include": "default-include", "exclude": "default-exclude", "resolution": "1080[pi]|x1080",
    }}
    chain = SubscribeChain()
    with (
        patch.object(SUBSCRIBE_CHAIN_MODULE, "SystemConfigOper", _system_config(defaults)),
        patch.object(
            SUBSCRIBE_CHAIN_MODULE,
            "normalize_filter_pattern",
            side_effect=normalize_filter_pattern,
        ),
    ):
        result = chain._SubscribeChain__get_default_kwargs(
            MediaType.TV, category_rule=_ANIME_RULE, media_name="孤独摇滚 (2022)",
            resolution="4K|2160p|x2160",
        )

    assert result["resolution"] == "4K|2160p|x2160"          # 显式传入
    assert result["include"] == "ADWeb"                       # 分类规则覆盖默认
    assert result["sites"] == [3]
    assert result["save_path"] == "/media/anime/孤独摇滚 (2022)"
    assert result["exclude"] == "default-exclude"             # 规则未设置，沿用默认


def test_default_kwargs_without_rule_uses_type_default():
    """未命中规则时行为与原来一致。"""
    defaults = {SystemConfigKey.DefaultTvSubscribeConfig.value: {"include": "default-include"}}
    chain = SubscribeChain()
    with (
        patch.object(SUBSCRIBE_CHAIN_MODULE, "SystemConfigOper", _system_config(defaults)),
        patch.object(
            SUBSCRIBE_CHAIN_MODULE,
            "normalize_filter_pattern",
            side_effect=normalize_filter_pattern,
        ),
    ):
        result = chain._SubscribeChain__get_default_kwargs(MediaType.TV)

    assert result["include"] == "default-include"
    assert result["save_path"] is None


def _download(
    pix="2160p",
    rtype="WEB-DL",
    effect="DV HDR",
    team="ADWeb",
    customization=None,
    web_source=None,
    title=None,
    site=3,
):
    return SimpleNamespace(
        meta_info=SimpleNamespace(
            resource_pix=pix,
            resource_type=rtype,
            resource_effect=effect,
            resource_team=team,
            customization=customization,
            web_source=web_source,
            title=title,
        ),
        torrent_info=SimpleNamespace(site=site, title=title),
    )


def _subscribe(**overrides):
    fields = {"resolution": None, "quality": None, "effect": None, "include": None, "sites": []}
    fields.update(overrides)
    return SimpleNamespace(**fields)


def test_backfill_maps_resource_to_subscribe_option_values():
    """回填值与订阅编辑页下拉选项取值一致。"""
    update = build_backfill(_subscribe(), _download(), list(SUBSCRIBE_CHAIN_MODULE.SUBSCRIBE_BACKFILL_FIELDS), [3])

    assert update == {
        "resolution": "4K|2160p|x2160",
        "quality": "WEB-?DL|WEB-?RIP",
        "effect": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+",
        "include": "ADWeb",
        "sites": [3],
    }


def test_backfill_only_fills_enabled_empty_fields():
    """只回填启用且为空的字段，不覆盖用户已有设置。"""
    subscribe = _subscribe(include="MyTeam", resolution="720[pi]|x720")

    update = build_backfill(subscribe, _download(), ["resolution", "include", "quality"], [])

    assert update == {"quality": "WEB-?DL|WEB-?RIP"}
    assert build_backfill(subscribe, _download(), [], []) == {}


def test_backfill_site_limited_to_rss_sites_and_team_escaped():
    """站点须在全局订阅站点内；制作组按字面匹配转义。"""
    download = _download(team="CHD+", customization="HDR10", site=5)

    update = build_backfill(_subscribe(), download, ["include", "sites"], [3])
    assert update == {"include": r"HDR10.+CHD\+"}

    update = build_backfill(_subscribe(), download, ["sites"], [])
    assert update == {"sites": [5]}


def test_backfill_quality_prefers_specific_types():
    """Remux 优先于蓝光；无法识别的属性不回填。"""
    update = build_backfill(_subscribe(), _download(pix="480p", rtype="UHD BluRay Remux", effect=None),
                            ["resolution", "quality", "effect"], [])

    assert update == {"quality": "Remux"}


def test_backfill_web_source_maps_platform_to_pt_short_code_and_combines_with_team():
    """流媒体平台回填应映射为种子标题短码（如 iQIYI、TX、NF、DSNP），并可与制作组组合。"""
    assert build_backfill(_subscribe(), _download(web_source="Netflix", team="ADWeb"), ["web_source"], []) == {
        "include": "NF"
    }
    assert build_backfill(_subscribe(), _download(web_source="Disney+", team="ADWeb"), ["web_source"], []) == {
        "include": "DSNP"
    }
    assert build_backfill(_subscribe(), _download(web_source="iQIYI", team="ADWeb"), ["web_source", "include"], []) == {
        "include": "iQIYI.+ADWeb"
    }
    assert build_backfill(
        _subscribe(),
        _download(
            web_source="iQIYI",
            team="ADWeb",
            title="Show.S01E01.2026.2160p.IQ.WEB-DL.H265-ADWeb",
        ),
        ["web_source", "include"],
        [],
    ) == {"include": "IQ.+ADWeb"}
    assert build_backfill(_subscribe(), _download(web_source="TX", team=None), ["web_source", "include"], []) == {
        "include": "TX"
    }


def test_backfill_guards_against_invalid_or_self_mismatched_values():
    """防止 HDRVivid/2160i/裸WEB/跨位置合成组/反序平台组 造成回填错值导致后续断更。"""
    # 1. HDRVivid / Vivid HDR / 2160i 不误映射为不匹配自身的下拉选项；DolbyVision/Dolby-Vision 兼容杜比视界
    assert build_backfill(
        _subscribe(),
        _download(pix="2160i", rtype="WEB-DL", effect="HDRVivid", team=None),
        ["resolution", "effect"],
        [],
    ) == {}
    assert build_backfill(
        _subscribe(),
        _download(
            pix="2160p",
            rtype="WEB-DL",
            effect="Vivid HDR",
            team=None,
            title="Test.Show.S01E01.2026.2160p.WEB-DL.H265.HDR.Vivid-ADWeb",
        ),
        ["effect"],
        [],
    ) == {}
    with patch.object(
        SUBSCRIBE_STATE_MODULE,
        "resolve_runtime_filter_pattern",
        side_effect=resolve_runtime_filter_pattern,
    ):
        assert build_backfill(
            _subscribe(),
            _download(
                pix="2160p",
                rtype="WEB-DL",
                effect="DolbyVision",
                team=None,
                title="Test.Show.S01E01.2026.2160p.WEB-DL.H265.DolbyVision-ADWeb",
            ),
            ["effect"],
            [],
        ) == {"effect": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+"}
        assert build_backfill(
            _subscribe(),
            _download(
                pix="2160p",
                rtype="WEB-DL",
                effect="Dolby-Vision",
                team=None,
                title="Test.Show.S01E01.2026.2160p.WEB-DL.H265.Dolby-Vision-ADWeb",
            ),
            ["effect"],
            [],
        ) == {"effect": r"Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+"}

    # 2. 裸 WEB 标题（无 -DL/-RIP）时，自洽校验自动跳过不匹配原标题的 WEB-DL 质量回填
    bare_web = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        team="ADWeb",
        title="Show.S01E01.2026.2160p.NF.WEB.H265-ADWeb",
    )
    assert build_backfill(_subscribe(), bare_web, ["resolution", "quality", "include"], []) == {
        "resolution": "4K|2160p|x2160",
        "include": "ADWeb",
    }

    # 3. 真实存在于标题中的「压制者@官组」完整保留；跨位置误拼的虚假前缀按最长真实后缀剥离
    for valid_team in (
        "Ansgwrt@ADWeb",
        "Nest@ADWeb",
        "AnimeF@ADE",
        "Fusae@ADE",
        "LINGMENG@CHDWEB",
        "sh@CHDBits",
    ):
        real_at_team = _download(
            pix="1080p",
            rtype="WEB-DL",
            effect=None,
            team=valid_team,
            title=f"Show.S01E01.2026.1080p.WEB-DL.H265-{valid_team}",
        )
        assert build_backfill(_subscribe(), real_at_team, ["include"], []) == {"include": valid_team}

    ghost_team = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        team="Zone@ADWeb",
        title="Show.Twilight-Zone.S01E01.2026.2160p.WEB-DL.H265-ADWeb",
    )
    assert build_backfill(_subscribe(), ghost_team, ["include"], []) == {"include": "ADWeb"}

    ghost_prefix_with_real_at = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        team="Zone@Nest@ADWeb",
        title="Show.Twilight-Zone.S01E01.2026.2160p.WEB-DL.H265-Nest@ADWeb",
    )
    assert build_backfill(_subscribe(), ghost_prefix_with_real_at, ["include"], []) == {
        "include": "Nest@ADWeb"
    }

    # 4. 制作组在流媒体平台之前时，按标题中实际出现顺序拼接；连字符 `-` 不再被丑陋转义
    reversed_order = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        web_source="Netflix",
        team="VCB-Studio",
        title="[VCB-Studio] Show S01E01 2160p NF WEB-DL H265",
    )
    assert build_backfill(_subscribe(), reversed_order, ["web_source", "include"], []) == {
        "include": "VCB-Studio.+NF",
    }

    # 5. 重复词去重且非正整数/布尔站点 ID 不回填
    dup_and_bad_site = _download(
        pix="1080p",
        rtype="WEB-DL",
        effect=None,
        customization="ADWeb",
        team="ADWeb",
        site=True,
        title="Show.S01E01.1080p.WEB-DL-ADWeb",
    )
    assert build_backfill(_subscribe(), dup_and_bad_site, ["include", "sites"], []) == {
        "include": "ADWeb",
    }


def test_default_kwargs_sanitizes_blank_values_invalid_regex_and_dirty_lists():
    """自动填充配置中的纯空白、非法正则、脏站点 ID 与短标签在合并时应被安全清洗。"""
    bad_rule = {
        "type": "电视剧",
        "categories": ["日番"],
        "include": "[unclosed",
        "exclude": "   ",
        "resolution": "4K",
        "sites": [True, 0, -1, "bad", 3, 3, "5"],
        "filter_groups": ["  ", "国产剧", "国产剧"],
    }
    defaults = {
        SystemConfigKey.DefaultTvSubscribeConfig.value: {
            "include": "FallbackGroup",
            "exclude": "DefaultExclude",
            "quality": "WEB-DL",
        }
    }
    chain = SubscribeChain()
    with (
        patch.object(SUBSCRIBE_CHAIN_MODULE, "SystemConfigOper", _system_config(defaults)),
        patch.object(
            SUBSCRIBE_CHAIN_MODULE,
            "normalize_filter_pattern",
            side_effect=lambda field, val: {
                ("resolution", "4K"): "4K|2160p|x2160",
                ("quality", "WEB-DL"): "WEB-?DL|WEB-?RIP",
            }.get((field, val), val),
        ),
    ):
        result = chain._SubscribeChain__get_default_kwargs(
            MediaType.TV, category_rule=bad_rule, media_name="测试剧 (2026)"
        )

    assert result["include"] == "FallbackGroup"
    assert result["exclude"] == "DefaultExclude"
    assert result["resolution"] == "4K|2160p|x2160"
    assert result["quality"] == "WEB-?DL|WEB-?RIP"
    assert result["sites"] == [3, 5]
    assert result["filter_groups"] == ["国产剧"]


def test_backfill_resolves_true_team_position_and_restores_encoder_at_group():
    """真组在前+假组在后保留真组；原标题真实 压制者@官组 完整还原；排除 DIY 与技术词。"""
    # 1. 真组在开头方括号、假组在片名/副标题中
    front_adweb = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        team="ADWeb@Zone",
        title="[ADWeb] War-Zone S01E01 2026 2160p WEB-DL H265",
    )
    assert build_backfill(_subscribe(), front_adweb, ["include"], []) == {"include": "ADWeb"}

    front_lolihouse = _download(
        pix="1080p",
        rtype="WEBRip",
        effect=None,
        team="LoliHouse@Lee",
        title="[LoliHouse] Show Name - 01 - The-Lee [1080p][WebRip].mkv",
    )
    assert build_backfill(_subscribe(), front_lolihouse, ["include"], []) == {"include": "LoliHouse"}

    # 2. 即使压制者未注册，单官组或误拼前缀均应还原真实紧邻的 压制者@官组
    for group_only, full_at in (
        ("ADE", "AnimeF@ADE"),
        ("ADWeb", "Ansgwrt@ADWeb"),
        ("CHDWEB", "LINGMENG@CHDWEB"),
        ("CHDBits", "sh@CHDBits"),
        ("ADE", "Fusae@ADE"),
        ("ADWeb", "Nest@ADWeb"),
    ):
        restored = _download(
            pix="1080p",
            rtype="WEB-DL",
            effect=None,
            team=group_only,
            title=f"Show.S01E01.2026.1080p.WEB-DL.H265-{full_at}.mkv",
        )
        assert build_backfill(_subscribe(), restored, ["include"], []) == {"include": full_at}

    ghost_and_unregistered_encoder = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        team="Zone@ADWeb",
        title="Show.Twilight-Zone.S01E01.2026.2160p.WEB-DL.H265-Ansgwrt@ADWeb",
    )
    assert build_backfill(_subscribe(), ghost_and_unregistered_encoder, ["include"], []) == {
        "include": "Ansgwrt@ADWeb"
    }

    # 3. 排除 DIY@、编码/分辨率词以及官组在左的 CMCT@制作者
    for title, team, expected in (
        ("Show.S01E01.2026.2160p.BluRay.DIY@ADE", "ADE", "ADE"),
        ("Show.S01E01.2026.2160p.WEB-DL.H265@ADWeb", "ADWeb", "ADWeb"),
        ("Show.S01E01.2026.1080p@ADWeb", "ADWeb", "ADWeb"),
        ("Show.S01E01.2026.1080p.WEB-DL-CMCT@制作者", "CMCT", "CMCT"),
    ):
        dl = _download(pix="1080p", rtype="WEB-DL", effect=None, team=team, title=title)
        assert build_backfill(_subscribe(), dl, ["include"], []) == {"include": expected}

    # 4. match_version_rule 同步支持未注册压制者的 压制者@官组，且保留纯官组匹配与 DIY 排除
    match_ver = SUBSCRIBE_CHAIN_MODULE.match_version_rule
    ctx_animef = SimpleNamespace(
        meta_info=SimpleNamespace(resource_team="ADE", title="Witch Hat Atelier - 01 [AnimeF@ADE].mkv"),
        torrent_info=None,
    )
    ctx_ansgwrt = SimpleNamespace(
        meta_info=SimpleNamespace(
            resource_team="ADWeb",
            title="Show.S01E01.2026.1080p.WEB-DL.H265-Ansgwrt@ADWeb.mkv",
        ),
        torrent_info=None,
    )
    assert match_ver(ctx_animef, {"release_group": "AnimeF@ADE"}) is True
    assert match_ver(ctx_animef, {"release_group": "ADE"}) is True
    assert match_ver(ctx_animef, {"release_group": "ADE@AnimeF"}) is False
    assert match_ver(ctx_ansgwrt, {"release_group": "Ansgwrt@ADWeb"}) is True
    assert match_ver(ctx_ansgwrt, {"release_group": "ADWeb"}) is True


def test_backfill_word_boundary_order_overlap_dedupe_custom_split_ctrl_and_uhd_bluray():
    """覆盖词边界排序、子串重叠去重、多占位符拆分、控制字符清洗、字符串站点 ID、HDR 边界与 UHD BluRay。"""
    # 1. 词边界防 Infinite 内部命中 NF 导致顺序倒置；Mad.Max 多命中优先 WEB-DL 邻近位置
    inf_dl = _download(
        pix="1080p",
        rtype="WEB-DL",
        effect=None,
        web_source="Netflix",
        team="ADWeb",
        title="Infinite.S01E01.[ADWeb].1080p.NF.WEB-DL.H265",
    )
    assert build_backfill(_subscribe(), inf_dl, ["web_source", "include"], []) == {
        "include": "ADWeb.+NF"
    }
    mad_max_dl = _download(
        pix="1080p",
        rtype="WEB-DL",
        effect=None,
        web_source="Max",
        team="ADWeb",
        title="Mad.Max.S01E01.[ADWeb].1080p.Max.WEB-DL.H265",
    )
    assert build_backfill(_subscribe(), mad_max_dl, ["web_source", "include"], []) == {
        "include": "ADWeb.+Max"
    }

    # 2. customization 与 team 子串重叠不整串误杀；多自定义占位符 @ 拆开保留
    overlap_dl = _download(
        pix="2160p",
        rtype="WEB-DL",
        effect=None,
        web_source="TX",
        customization="AD",
        team="ADWeb",
        title="Show.S01E01.2026.2160p.TX.WEB-DL.H265-ADWeb",
    )
    assert build_backfill(_subscribe(), overlap_dl, ["web_source", "include"], []) == {
        "include": "TX.+ADWeb"
    }
    multi_custom_dl = _download(
        pix="1080p",
        rtype="WEB-DL",
        effect=None,
        customization="HQ@60fps",
        team="ADWeb",
        title="Show.S01E01.2026.1080p.HQ.60fps.WEB-DL-ADWeb",
    )
    assert build_backfill(_subscribe(), multi_custom_dl, ["include"], []) == {
        "include": "HQ.+60fps.+ADWeb"
    }

    # 3. 控制字符清洗不透传 \t/\r/\n；字符串站点 ID 与字符串 rss_sites 兼容
    ctrl_dl = _download(
        pix="1080p",
        rtype="WEB-DL",
        effect="[HDR]",
        team="Sub\tGroup",
        site="3",
        title="[Sub\tGroup] Show - 01 [1080p][WEB-DL][HDR]",
    )
    with patch.object(
        SUBSCRIBE_STATE_MODULE,
        "resolve_runtime_filter_pattern",
        side_effect=resolve_runtime_filter_pattern,
    ):
        res_ctrl = build_backfill(_subscribe(), ctrl_dl, ["effect", "include", "sites"], ["3"])
    assert "include" not in res_ctrl
    assert res_ctrl["effect"] == r"[\s.]+HDR[\s.]+|HDR10|HDR10\+"
    assert res_ctrl["sites"] == [3]

    # 4. UHD BluRay 优先回填 Blu-?Ray；UHD BluRay Remux 仍优先 Remux；纯 UHD 回填 UHD|UltraHD
    uhd_bd = _download(
        pix="2160p",
        rtype="UHD BluRay",
        effect=None,
        team=None,
        title="Show.S01E01.2160p.UHD.BluRay.x265",
    )
    assert build_backfill(_subscribe(), uhd_bd, ["quality"], []) == {"quality": "Blu-?Ray"}
    uhd_only = _download(
        pix="2160p",
        rtype="UHD",
        effect=None,
        team=None,
        title="Show.S01E01.2160p.UHD.x265",
    )
    assert build_backfill(_subscribe(), uhd_only, ["quality"], []) == {"quality": "UHD|UltraHD"}


def test_default_subscribe_config_and_kwargs_hardening():
    """验证 __get_default_subscribe_config 防崩溃与 __get_default_kwargs 正则/开关/列表/路径护栏。"""
    chain = SubscribeChain()

    # 1. 非 TV/MOVIE 或损坏非 dict 配置安全返回 None，且不吞显式 0
    with patch.object(
        SUBSCRIBE_CHAIN_MODULE,
        "SystemConfigOper",
        _system_config({SystemConfigKey.DefaultTvSubscribeConfig.value: "corrupted-string"}),
    ):
        assert chain._SubscribeChain__get_default_subscribe_config(MediaType.UNKNOWN, "include") is None
        assert chain._SubscribeChain__get_default_subscribe_config(None, "include") is None
        assert chain._SubscribeChain__get_default_subscribe_config(MediaType.TV, "include") is None

    with patch.object(
        SUBSCRIBE_CHAIN_MODULE,
        "SystemConfigOper",
        _system_config({SystemConfigKey.DefaultTvSubscribeConfig.value: {"best_version": 0}}),
    ):
        assert chain._SubscribeChain__get_default_subscribe_config(MediaType.TV, "best_version") == 0

    # 2. 规则/默认/显式非法 quality/resolution/effect/include/exclude 均拦截；脏列表与开关规范化；路径模板安全
    defaults = {
        SystemConfigKey.DefaultTvSubscribeConfig.value: {
            "quality": "(a+)+",
            "resolution": "1080p",
            "effect": "[unclosed",
            "best_version": 1,
            "best_version_full": 1,
            "search_imdbid": "true",
            "skip_library_check": "invalid_flag",
            "save_path": "/media/tv/{name}",
        }
    }
    with (
        patch.object(SUBSCRIBE_CHAIN_MODULE, "SystemConfigOper", _system_config(defaults)),
        patch.object(
            SUBSCRIBE_CHAIN_MODULE,
            "normalize_filter_pattern",
            side_effect=normalize_filter_pattern,
        ),
    ):
        tv_result = chain._SubscribeChain__get_default_kwargs(
            MediaType.TV,
            media_name=None,
            quality="[bad",
            include="[unclosed_explicit",
            best_version=0,
            sites=[None, -1, 0, True, "bad", "5", 5],
            filter_groups=["", "  ", None, "组A", "组A"],
        )
        explicit_path_result = chain._SubscribeChain__get_default_kwargs(
            MediaType.TV,
            media_name="测试剧 (2026)",
            save_path="/custom/{name}",
        )
        movie_result = chain._SubscribeChain__get_default_kwargs(
            MediaType.MOVIE,
            best_version=1,
            best_version_full=1,
        )

    assert tv_result["quality"] is None
    assert tv_result["resolution"] == "1080[pi]|x1080"
    assert tv_result["effect"] is None
    assert tv_result["include"] is None
    assert tv_result["best_version"] == 0
    assert tv_result["best_version_full"] == 0
    assert tv_result["search_imdbid"] == 1
    assert tv_result["skip_library_check"] is None
    assert tv_result["sites"] == [5]
    assert tv_result["filter_groups"] == ["组A"]
    assert tv_result["save_path"] is None
    assert explicit_path_result["save_path"] == "/custom/测试剧 (2026)"
    assert movie_result["best_version_full"] == 0

"""
内容变体识别（ContentVariantMatcher）、副标题安全兜底、Rust/Python 双端一致性、
Jinja 模板 {{variant}} 与接口透出完整单元测试。
"""

import asyncio
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import AsyncMock

import pytest

from app import schemas
from app.api.endpoints import media as media_endpoint
from app.api.endpoints import transfer as transfer_endpoint
from app.chain.words import WordsSyncChain
from app.core.context import MediaInfo
from app.core.meta import variant as variant_module
from app.core.meta.metaanime import MetaAnime
from app.core.meta.metavideo import MetaVideo
from app.core.meta.variant import (
    ContentVariantMatcher,
    clear_content_variant_cache,
    match_subtitle_safe,
    normalize_content_variant_key,
)
from app.core.metainfo import (
    MetaInfo,
    MetaInfoPath,
    _meta_from_rust,
    _rust_default_parse_options,
    clear_rust_parse_options_cache,
)
from app.db.systemconfig_oper import SystemConfigOper
from app.helper.message import TemplateHelper
from app.modules.filter import FilterModule
from app.schemas.types import MediaType, SystemConfigKey


@pytest.mark.parametrize(
    ("title", "expected"),
    [
        # 常规 PT 综艺正片与衍生样本（ADWeb / UBWEB / OurTV / CMCTV）
        ("奔跑吧.Keep.Running.S10E01.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", ""),
        ("奔跑吧.加更.Keep.Running.S10E01.Plus.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Plus"),
        ("奔跑吧.纯享.Keep.Running.S10E01.Pure.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Pure"),
        ("奔跑吧.跑男的料.Keep.Running.S10E01.Extra.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Extra"),
        ("后会友期.抢鲜.I.Miss.You.S01E03.Preview.2026.1080p.MGTV.WEB-DL.H265.AAC-ADWeb.mkv", "Preview"),
        ("[20261023][后会友期 加更版 第01期].I.Miss.You.Extra.Version.2026.S01E01.2160p.WEB-DL.H264.AAC-UBWEB.mp4", "Plus"),
        ("[20261023][后会友期 抢鲜版 第01期].I.Miss.You.Advanced.Bonus.Scene.2026.S01E01.2160p.WEB-DL.H264.AAC-UBWEB.mp4", "Preview"),
        ("音乐缘计划.歌手集结.Melody.Journey.S03E03.Gathering.2026.2160p.iQIYI.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Gathering"),
        ("Call Me By Fire S06E06 Viewing Room 2026 2160p WEB-DL H.265 AAC 2.0-ADWeb", "ViewingRoom"),
        ("Call Me By Fire 2026 S06E14 Warm-Up 2160p WEB-DL H.265 AAC 2.0-ADWeb", "WarmUp"),
        ("Wow The World S02E01 Benefit 2026 2160p WEB-DL H.265 AAC 2.0-ADWeb", "Benefit"),
        ("Who Is The Murderer S11E02 Vlog 2026 2160p WEB-DL H.264 AAC-ADWeb", "Vlog"),
        ("Back To Field S03 Plus 1080p WEB-DL H264-OurTV", "Plus"),
        ("再见爱人.沉浸版.See.You.Again.S04E01.Immersive.2024.2160p.WEB-DL.H265-ADWeb.mkv", "Immersive"),
        ("[哈哈哈哈哈 第四季 村超特辑].Ha.Ha.Ha.Ha.Ha.Special.2024.S04E01.WEB-DL.4K.EDR.HEVC.AAC-CMCTV.mp4", "Special"),
        ("奔跑吧 S14E01 2160p.WEB-DL.x265.DDP 2.0.Plus-ADWeb.mkv", "Plus"),
        ("奔跑吧 S14E01 2160p.WEB-DL.x265.DDP 2.0.Extra-ADWeb.mkv", "Extra"),
        ("奔跑吧 S14E01 2160p.WEB-DL.x265.DDP 2.0-ADWeb.mkv", ""),
        # 修复上游 pos=tail_start 遇 ^ 锚点失效的紧贴无空格写法
        ("I.Miss.You.S01E04Preview.2026.1080p.MGTV.WEB-DL.H265-ADWeb.mkv", "Preview"),
        ("Show.Name.S01E12Plus.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "Plus"),
        ("Show.Name.S01E08Immersive.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "Immersive"),
        ("Show.Name.S08E05Extra.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "Extra"),
        ("Show.Name.S02E05VIP.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "VIP"),
        ("Show.Name.S03E01Documentary.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "Documentary"),
        # 完整英文规范化词典映射（独立栏目不再过度折叠）
        ("Show.S01E02.Plus.Version.2026.1080p", "Plus"),
        ("Show.S01E02.SVIP.2026.2160p.WEB-DL", "VIP"),
        ("Show.S01E02.Member.2026.1080p.WEB-DL", "VIP"),
        ("Show.S01E02.Opening.2026.1080p.MGTV", "Opening"),
        ("Show.S01E02.Open.2026.1080p.TX", "Opening"),
        ("Show.S01E02.Peek.2026.720p.YK", "Peek"),
        ("Show.First.Look.S01E02.2026.1080p.WEB-DL", "FirstLook"),
        ("Show.S01E02.Coming.2026.WEB-DL", "Preview"),
        ("Show.Pure.Version.S01E02.2026.1080p", "Pure"),
        ("Show.S01E02.Fancam.2026.2160p.iQIYI", "Pure"),
        ("Show.Side.Story.S01E02.2026.1080p", "SideStory"),
        ("Show.S01E02.Bonus.2026.2160p.WEB-DL", "Bonus"),
        ("Black.Hawk.Down.Bonus.Disc.2001.480i.DVD", "Extra"),
        ("Show.S01E02.Egg.2026.2160p.WEB-DL", "Egg"),
        ("Show.S01E02.Eggs.2026.2160p.WEB-DL", "Egg"),
        ("Show.S01E02.Behind.the.Scenes.2026.2160p.WEB-DL", "Backstage"),
        ("Show.Backstage.Tour.S01E02.2026.2160p.WEB-DL", "Backstage"),
        ("Show.S01E02.Backstage.2026.2160p.WEB-DL", "Backstage"),
        ("Show.S01E02.Making.of.2026.2160p.WEB-DL", "Backstage"),
        ("Show.S01E02.Special.2026.2160p.WEB-DL", "Special"),
        ("Show.S01E02.Planning.2026.2160p.WEB-DL", "Planning"),
        ("Show.S01E02.Program.2026.2160p.WEB-DL", "Program"),
        ("Show.S01E02.Compilation.2026.2160p.WEB-DL", "Compilation"),
        ("Show.S01E02.Highlights.2026.2160p.WEB-DL", "Highlights"),
        ("Show.S01E02.Highlight.2026.2160p.WEB-DL", "Highlights"),
        ("Show.S01E02.Essence.2026.2160p.WEB-DL", "Essence"),
        ("My Little One S05E03 Binge 2026 2160p WEB-DL", "Binge"),
        ("Show.S01E02.Watch.2026.2160p.WEB-DL", "ViewingRoom"),
        ("Show.S01E02.Uncut.2026.2160p.WEB-DL", "Uncut"),
        ("Show.S01E02.Pilot.2026.2160p.WEB-DL", "Pilot"),
        ("Show.S01E02.Prologue.2026.2160p.WEB-DL", "Pilot"),
        ("Show.S01E02.Diary.2026.2160p.WEB-DL", "Diary"),
        ("Show.S01E02.Podcast.2026.2160p.WEB-DL", "Podcast"),
        ("Show.S01E02.Record.2026.2160p.WEB-DL", "Record"),
        ("Show.S01E02.Moments.2026.2160p.WEB-DL", "Moments"),
        ("Show.S01E02.Handpick.2026.2160p.WEB-DL", "Handpick"),
        ("Show.S01E02.Broadcast.2026.2160p.WEB-DL", "Broadcast"),
        ("Show.S01E02.Tape.2026.2160p.WEB-DL", "Tape"),
        ("Show.S01E02.Live.2026.2160p.WEB-DL", "Live"),
        # 结构化槽位识别（国产综艺专属衍生栏目，含无空格紧贴写法）
        ("Up All Friday Night S01E18 Friend Night 2026 2160p WEB-DL H265-ADWeb", "FriendNight"),
        ("Up All Friday Night S01E22Friend Night 2026 2160p WEB-DL H265 AAC-ADWeb", "FriendNight"),
        ("Show S01E02 Wish 2026 2160p MGTV WEB-DL H265-ADWeb", "Wish"),
        ("Divas Hit the Road S08E01 Airport 2026 2160p MGTV WEB-DL H265-ADWeb", "Airport"),
        ("Show S03E05 Party 2026 1080p WEB-DL H265-ADWeb", "Party"),
        ("Show S02E01 Loading 2026 2160p WEB-DL H265-ADWeb", "Loading"),
        ("Love Wins All S02E02 Islander 2026 1080p iQIYI WEB-DL H264-ADWeb", "Islander"),
        ("Infinity and Beyond S06E01 100 2026 2160p WEB-DL H265-ADWeb", "100"),
        # 已重命名中文路径槽位反解析（防 latest 误删）
        ("花儿与少年 - S08E01 - Airport - 2160p.mkv", "Airport"),
        ("不想睡的星期五 - S01E01 - FriendNight - 2160p.mkv", "FriendNight"),
        ("声生不息 - S06E01 - 100 - 2160p.mkv", "100"),
        ("奔跑吧 - S08E01 - Wish.mkv", "Wish"),
        # SxxE00 与裸 E00 兜底 Pilot（无更具体变体时生效，不覆盖已有变体）
        ("Singer S06E00 2026 2160p WEB-DL H265-ADWeb", "Pilot"),
        ("Show.E00.2025.1080p.WEB-DL.H264-ADWeb.mkv", "Pilot"),
        ("Show.S01E00.Plus.2026.1080p.WEB-DL-ADWeb", "Plus"),
        # 完整规格版 collector 末尾 [Variant] 反解析、英文路径、合理自由槽位与非 ASCII 自定义标签
        ("大侦探 - S10E01 - [2160p] [FriendNight].WeTV.WEB-DL.H265-ADWeb.mkv", "FriendNight"),
        ("大侦探 - S10E01 - [2160p] [Airport]-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport]-BiVerse@ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [100].10bit.10bit-ADWeb.mkv", "100"),
        ("大侦探 - S10E01 - [2160p] [Airport].Apple TV+.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].Discovery Channel.WEB-DL.H265-ADWeb.mkv", "Airport"),
        ("大侦探 - S10E01 - [2160p] [Airport].UHD.BluRay.AV1.10bit.TrueHD-ADWeb.mkv", "Airport"),
        ("Keep Running - S14E01 - 2160p [Airport].mkv", "Airport"),
        ("Keep Running - S14E01 - 2160p [FriendNight].mkv", "FriendNight"),
        ("Keep Running - S14E01 - 2160p [100].mkv", "100"),
        ("现在就出发 - S04E01 - 1080p [Camp].mkv", "Camp"),
        ("现在就出发 - S04E01 - 2160p [未播].mkv", "未播"),
        # 中文高确定性词典全覆盖
        ("综艺.特别加更.S01E03.2026.2160p", "Plus"),
        ("综艺.会员 Plus 版.S01E03.2026.2160p", "Plus"),
        ("综艺.加时版.S01E03.2026.2160p", "Plus"),
        ("综艺.加码.S01E03.2026.2160p", "Plus"),
        ("综艺.会员版.S01E03.2026.2160p", "VIP"),
        ("综艺.VIP版.S01E03.2026.2160p", "VIP"),
        ("综艺.抢先逛.S01E03.2026.2160p", "Peek"),
        ("综艺.超前营业.S01E03.2026.2160p", "Opening"),
        ("综艺.超前营夜.S01E03.2026.2160p", "Opening"),
        ("综艺.超前彩蛋.S01E03.2026.2160p", "Egg"),
        ("综艺.超前探班.S01E03.2026.2160p", "Backstage"),
        ("综艺.超前企划.S01E03.2026.2160p", "Planning"),
        ("综艺.超长营业.S01E03.2026.2160p", "Opening"),
        ("综艺.舞台纯享版.S01E03.2026.2160p", "Pure"),
        ("综艺.直拍.S01E03.2026.2160p", "Pure"),
        ("综艺.沉浸版.S01E03.2026.2160p", "Immersive"),
        ("综艺.预热直播.S01E03.2026.2160p", "WarmUp"),
        ("综艺.陪看.S01E03.2026.2160p", "ViewingRoom"),
        ("综艺.福利篇.S01E03.2026.2160p", "Benefit"),
        ("综艺.特别企划.S01E03.2026.2160p", "Planning"),
        ("综艺.重制企划.S01E03.2026.2160p", "Planning"),
        ("综艺.精编版.S01E03.2026.2160p", "Compilation"),
        ("综艺.精剪.S01E03.2026.2160p", "Compilation"),
        ("综艺.精华版.S01E03.2026.2160p", "Compilation"),
        ("综艺.会员精选.S01E03.2026.2160p", "Handpick"),
        ("综艺.一口气.S01E03.2026.2160p", "Binge"),
        ("综艺.先导片.S01E01.2026.2160p", "Pilot"),
        ("综艺.花絮.S01E03.2026.2160p", "Extra"),
        ("综艺.番外.S01E03.2026.2160p", "SideStory"),
        ("综艺.未播.S01E03.2026.2160p", "Extra"),
        ("综艺.彩蛋.S01E03.2026.2160p", "Egg"),
        ("综艺.全纪实.S01E03.2026.2160p", "Documentary"),
        ("综艺.全纪录.S01E03.2026.2160p", "Record"),
        ("综艺.长播客.S01E03.2026.2160p", "Podcast"),
    ],
)
def test_content_variant_matcher_positive_matrix(title: str, expected: str) -> None:
    """全面覆盖观众站实测综艺变体、紧贴写法、英文词典、结构槽位、中文词典与 SxxE00。"""
    assert ContentVariantMatcher().match(title, rules=()) == expected


@pytest.mark.parametrize(
    "title",
    [
        # 欧美剧片名与单集名防误伤
        "Special.Ops.Lioness.S01E01.2160p.PMTP.WEB-DL.DDP5.1.Atmos.H.265-NTb.mkv",
        "Pure.2019.S01E01.1080p.WEB-DL.H264-GROUP.mkv",
        "The.Gathering.S01E01.2024.1080p.WEB-DL.H264-GROUP.mkv",
        "Extraordinary.Attorney.Woo.S01E01.2160p.NF.WEB-DL.H265-GROUP.mkv",
        "The.Lincoln.Lawyer.S03E02.Special.Circumstances.2160p.NF.WEB-DL.H.265-CHDWEB.mkv",
        "Show.S01E04.Live.From.New.York.1080p.WEB-DL.H264-GRP.mkv",
        "Show.S01E04.Open.Season.1080p.WEB-DL.H264-GRP.mkv",
        # Phase 3 红队 P0 防误杀：欧美多词单集名末尾 Special、欧美日播日期单集名、欧美纪录片单集名
        "Strictly Come Dancing S24E17 Blackpool Special 1080p iP WEB-DL AAC 2.0 H.264-SAiNT",
        "Beyond the Gates S02E216 Monday November 23 2026 1080p AMZN WEB-DL DDP 2.0 H.264-ZdS",
        "Beyond the Gates S02E222 Thursday December 3 2026 1080p AMZN WEB-DL DDP 2.0 H.264-ZdS",
        "Frontline S2026E02 Crisis in Venezuela 2026 1080p AMZN WEB-DL DDP 2.0 H.264-RAWR",
        "Nova S53E03 Can Dogs Talk 2026 1080p AMZN WEB-DL DDP 2.0 H.264-RAWR",
        # 已重命名普通正片/英文剧/中文剧名+单英文词单集名/带组名路径不误触发槽位反解析（PERF-E2E-05）
        "The Bear - S01E01 - System - 2160p.mkv",
        "暗黑 - S01E01 - Secrets.mkv",
        "绝命毒师 - S05E14 - Ozymandias.mkv",
        "绝命毒师 - S03E10 - Fly - 1080p.mkv",
        "权力的游戏 - S02E09 - Blackwater - 2160p.mkv",
        "我家那闺女 - S05E01 - 2160p.mkv",
        "庆余年 - S01E01 - ADWeb.mkv",
        "庆余年 - S01E01 - Audies.mkv",
        "庆余年 - S01E01 - LoliHouse.mkv",
        # @ 子制作组防误伤
        "River.of.No.Return.S01E01.2026.2160p.IQ.WEB-DL.H.265.AAC.2.0-Pure@UBWEB.mkv",
        "Show.S01E01.2026.2160p.WEB-DL.H265-Nest@ADWeb.mkv",
        "What a Wonderful World S01E07 2025 2160p WEB-DL DDP5.1 H265-Pure@HDSWEB [在人间 第07集 | 【去头尾广告纯享版】]",
        "剧集.S01E01.2026.无广纯享版.2160p.mkv",
        "剧集.S01E01.2026.去广告纯享版.2160p.mkv",
        # HDR10+ / 流媒体平台 / Dolby Digital Plus 误判护栏
        "Lanterns.S01E04.2160p.HBOMax.WEB-DL.DDP5.1.Atmos.HDR10Plus.H.265-CHDWEB.mkv",
        "Reacher.S04E05.2160p.AMZN.WEB-DL.DDP5.1.Atmos.HDR10+.H.265-CHDWEB.mkv",
        "Andor.S02E01.2160p.Disney.Plus.WEB-DL.DDP5.1.H.265-FLUX.mkv",
        "Severance.S02E01.2160p.Apple.TV.Plus.WEB-DL.DDP5.1.H.265-FLUX.mkv",
        "Dolby.Digital.Plus.S01E01.2160p.WEB-DL.H265-GROUP.mkv",
        "Show.S01E01.2026.2160p.Dolby.Plus.WEB-DL-GRP.mkv",
        "我与超人的冒险 S03E03 1080p.WOW Presents Plus.WEB-DL.H264.AAC 2.0.mkv",
        # 中文收紧防误伤（沉浸式体验）
        "纪录片.沉浸式体验自然奇观.S01E01.2026.2160p.mkv",
        # 结构化槽位技术词/平台/分片/集数区间防误伤
        "Show.S01E01.REPACK.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.Complete.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.Part.1.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.Pt2.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.60fps.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.10bit.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.V2.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.E01-E25.2026.2160p.WEB-DL.H265-GRP.mkv",
        "Show.S01E01.Open.Matte.2026.2160p.WEB-DL.H265-GRP.mkv",
        # 非独立 E00（E001 或整季区间 S01E00-E12 / E00-E12）不误判为 Pilot
        "Show.S01E001.2026.1080p.WEB-DL-GRP.mkv",
        "Show.S01E00-E12.2026.1080p.WEB-DL-GRP.mkv",
        "Show.E00-E12.2026.1080p.WEB-DL-GRP.mkv",
        # 欧美剧常见单集名与复合短语防误杀（含国内蓝光/综合压制组 WiKi/FRDS/CMCT/BeiTai/Audies/ADE 与国内抓源欧美平台）
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x264-GROUP.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-WiKi.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-FRDS.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-CMCT.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-BeiTai.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-Audies.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-ADE.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-CHDWEB.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb.mkv",
        "Breaking.Bad.S01E01.Pilot.1080p.AMZN.WEB-DL.DDP5.1.H.264-CHDWEB.mkv",
        "The.Boys.S01E01.Live.1080p.AMZN.WEB-DL.DDP5.1.H.264-FLUX.mkv",
        "The.Boys.S01E01.Live.1080p.BluRay.x265-WiKi.mkv",
        "The.Boys.S01E01.Live.1080p.NF.WEB-DL.H.265-HDSWEB.mkv",
        "Lost.S01E01.Special.1080p.BluRay.x264-GROUP.mkv",
        "Lost.S01E01.Special.1080p.BluRay.x264-WiKi.mkv",
        "Lost.S01E01.Special.1080p.BluRay.x264-FRDS.mkv",
        "Lost.S01E01.Special.1080p.DSNP.WEB-DL.H.264-NTb.mkv",
        "Lost.S01E01.Special.1080p.DSNP.WEB-DL.H.264-HHWEB.mkv",
        "Show.S01E05.Plus.One.1080p.WEB-DL.H264-GROUP.mkv",
        "Show.S01E05.Pure.Evil.1080p.AMZN.WEB-DL.H264-NTb.mkv",
        "Show.S01E05.Extra.Credit.1080p.NF.WEB-DL.H264-FLUX.mkv",
        # Neo 末尾方括号严格防误杀（黑名单/字幕组/技术词）与父目录整季包护栏
        "暗黑 - S01E01 - 2160p [Secrets].mkv",
        "鬼灭之刃 - S01E01 - 1080p [LoliHouse].mkv",
        "鬼灭之刃 - S01E01 - 1080p [ANi].mkv",
        "鬼灭之刃 - S01E01 - 1080p [SweetSub].mkv",
        "剧名 - S01E01 - 2160p [10bit].mkv",
        "剧名 - S01E01 - 2160p [HDR].mkv",
        "剧名 - S01E01 - [2160p].mkv",
        "奔跑吧.S14.全集+加更版.2160p",
        "合集+花絮",
    ],
)
def test_content_variant_matcher_negative_guardrails(title: str) -> None:
    """所有正片、欧美剧集名、平台/HDR10+、@子制作组与技术词均不得误判为内容变体。"""
    assert ContentVariantMatcher().match(title, rules=()) == ""


@pytest.mark.parametrize(
    ("subtitle", "expected"),
    [
        # 1. 头部显式「正片」声明短路
        ("奔跑吧 第14季 第01期 正片：兄弟团幕后花絮彩蛋爆笑来袭", ""),
        ("乘风2026年度 正片 第03期 附加更预告", ""),
        ("歌手2025 第01期 正片 | 无广纯享版", ""),
        # 排除否定表述「非正片」
        ("奔跑吧 第14季 第01期 非正片 特别加更：趣味游戏", "Plus"),
        # 2. 整季包/原盘说明剥离附赠声明段
        ("繁花 全30集 含花絮彩蛋 4K高码率", ""),
        ("指环王 原盘DIY 附幕后花絮+导评", ""),
        ("XX综艺 第一季 合集（追加先导片+加更版）", ""),
        ("Show Complete S01 附带番外篇", ""),
        ("某综艺 全12期+全花絮", ""),
        # Phase 3 红队 P0 整季全集包与原盘 DIY 正片防误杀 + 保留独立花絮碟
        ("英雄本色【国版4K视频 全景声粤语+次世代国语 DIY国简粤繁+评论+花絮字幕 菜单修改】", ""),
        ("雷恩的女儿【IG菜单新增按钮】【华纳WAC版原盘DIY/简繁双语中字】【花絮中字】", ""),
        ("我的美食向导 第二季 全12期 共37集 *部分加更1080p* | 类型:纪录片", ""),
        ("BBC 非洲（全6集/花絮）/「磅礴穿越神奇非洲」", ""),
        ("五十公里桃花坞 | 第六季 全10集 + 加更 + 特辑 | 臻彩MAX+", ""),
        ("五十公里桃花坞2/五十公里桃花坞 第二季 全十期 含重逢篇+加更 *部分加更为1080p*", ""),
        ("奔跑吧 第八季 / 奔跑吧兄弟第十二季全十二期含加更| 导演: 姚译添", ""),
        ("声生不息·家年华/声生不息 第三季/先导片+全12期+超前营业+舞台纯享版+一镜到底版+特别版", ""),
        ("现在就出发 S04 加更版 全16期 2160p-ADWeb", "Plus"),
        ("辣手神探 【英版原盘】*花絮碟*", "Extra"),
        # 3. 截断第一个中文冒号后的剧情简介
        ("哈哈哈哈哈 第5季 第03期：邓超陈赫幕后花絮笑料不断", ""),
        ("奔跑吧 第14季 第01期 特别加更：未播爆笑游戏大放送", "Plus"),
        ("乘风2026 第02期 舞台纯享版：姐姐们高燃舞台合集", "Pure"),
        ("音乐缘计划 第03期 超前营业：后台花絮大揭秘", "Opening"),
        ("第01期 | 抢先版", "Preview"),
    ],
)
def test_match_subtitle_safe_guardrails(subtitle: str, expected: str) -> None:
    """验证副标题安全兜底的三大护栏（正片短路、整季包附赠剥离、冒号剧情截断）。"""
    assert match_subtitle_safe(subtitle, rules=()) == expected


def test_custom_rules_hot_reload_and_words_cache_invalidation(monkeypatch: pytest.MonkeyPatch) -> None:
    """验证 ContentVariantRules 映射语法、热更新、词表同步清缓存与 FilterModule 监听。"""
    assert SystemConfigKey.ContentVariantRules.value in FilterModule.CONFIG_WATCH

    rules_box = [["[invalid(", "万事屋 => House", r"(?i)\bSpinOff\b"]]
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: rules_box[0])
    clear_rust_parse_options_cache()

    matcher = ContentVariantMatcher()
    assert matcher.match("开始推理吧.万事屋.The.Truth.S03E03.2025.2160p.mkv") == "House"
    assert matcher.match("Show.S01E01.SpinOff.2026.mkv") == "SpinOff"

    # 规则变更后立刻命中新结果（含右值 Label 反解析与无空格箭头）
    assert matcher.match("我家那闺女 - S05E01 - House - 2160p.mkv") == "House"
    assert matcher.match("Show.S05E01.House.2160p.mkv") == "House"

    rules_box[0] = ["坞里都知道=>Inside"]
    assert matcher.match("五十公里桃花坞.坞里都知道.S05E01.mkv") == "Inside"
    assert matcher.match("五十公里桃花坞 - S05E01 - Inside - 2160p.mkv") == "Inside"
    assert matcher.match("开始推理吧.万事屋.The.Truth.S03E03.2025.2160p.mkv") == ""

    # P1 ReDoS 守卫：恶意指数/多项式回溯正则被静态拒绝，毫秒级安全返回
    import time

    evil_rules = [
        "(a+)+$ => Evil1",
        "(?=a)(a+)+$ => Evil2",
        "a.*a.*a.*a.*a.*a.*b => Evil3",
    ]
    payload = "Show S01E01 " + ("a" * 40) + "c 2026 2160p WEB-DL"
    t0 = time.perf_counter()
    assert matcher.match(payload, rules=evil_rules) == ""
    assert match_subtitle_safe("正片测试 " + ("a" * 40) + "c", rules=evil_rules) == ""
    assert (time.perf_counter() - t0) < 0.2

    # 验证 WordsSyncChain.save_sources 清理内容变体缓存与 Rust 解析选项缓存
    cache_clears: list[str] = []
    monkeypatch.setattr(variant_module, "clear_content_variant_cache", lambda: cache_clears.append("variant"))
    monkeypatch.setattr("app.core.metainfo.clear_rust_parse_options_cache", lambda: cache_clears.append("rust"))
    monkeypatch.setattr(SystemConfigOper, "set", lambda _self, _k, _v: True)
    monkeypatch.setattr(SystemConfigOper, "get", lambda _self, _k=None: None)

    WordsSyncChain.save_sources([])
    assert "variant" in cache_clears
    assert "rust" in cache_clears


def test_rust_and_python_metainfo_parity_including_subtitle_and_path(monkeypatch: pytest.MonkeyPatch) -> None:
    """验证 Rust 快路径、旧 Rust 回退路径与 Python 路径在主标题/副标题/路径上 100% 一致。"""
    clear_content_variant_cache()
    clear_rust_parse_options_cache()

    # 1. 验证 _rust_default_parse_options 透传 content_variant_rules
    monkeypatch.setattr(
        "app.helper.words.WordsHelper.get_merged_words",
        staticmethod(
            lambda key: ["万事屋 => House"] if key == SystemConfigKey.ContentVariantRules else []
        ),
    )
    clear_rust_parse_options_cache()
    options = _rust_default_parse_options()
    assert options["content_variant_rules"] == ["万事屋 => House"]

    # 2. 主标题 + 副标题双路径一致性
    parity_cases = [
        ("I.Miss.You.S01E04Preview.2026.1080p.MGTV.WEB-DL.H265-ADWeb.mkv", None, "Preview"),
        ("Up All Friday Night S01E18 Friend Night 2026 2160p WEB-DL H265-ADWeb", None, "FriendNight"),
        ("The.Lincoln.Lawyer.S03E02.Special.Circumstances.2160p.NF.WEB-DL.H.265-CHDWEB.mkv", None, None),
        ("Keep.Running.S14E01.2026.2160p.WEB-DL.H265-ADWeb.mkv", "奔跑吧 第14季 第01期 特别加更：未播片段", "Plus"),
        ("Keep.Running.S14E01.2026.2160p.WEB-DL.H265-ADWeb.mkv", "奔跑吧 第14季 第01期 正片：精彩花絮", None),
        ("Keep.Running.S14E01.2026.2160p.WEB-DL.H265-ADWeb.mkv", "奔跑吧 第14季 第01期：幕后花絮笑料不断", None),
    ]
    for title, subtitle, expected in parity_cases:
        rust_or_default = MetaInfo(title, subtitle=subtitle)
        stem = Path(title).stem if title.endswith(".mkv") else title
        py_video = MetaVideo(stem, subtitle=subtitle, isfile=title.endswith(".mkv"))
        assert rust_or_default.content_variant == expected, f"MetaInfo mismatch for {title!r} / {subtitle!r}"
        assert py_video.content_variant == expected, f"MetaVideo mismatch for {title!r} / {subtitle!r}"

    # 3. 动漫路径 MetaAnime 填充 content_variant
    anime = MetaAnime("[SubGroup] Demo Anime - 01 [1080p] 番外", subtitle=None)
    assert anime.content_variant == "SideStory"

    # 4. 旧版 Rust 未返回 content_variant 字段时的 Python 兜底 + 副标题兜底
    legacy_rust_main = _meta_from_rust(
        {
            "kind": "video",
            "title": "Keep.Running.S10E01.Plus.2026.mkv",
            "org_string": "Keep.Running.S10E01.Plus.2026",
            "type": MediaType.TV.value,
            "begin_season": 10,
            "begin_episode": 1,
        }
    )
    assert legacy_rust_main is not None
    assert legacy_rust_main.content_variant == "Plus"

    rust_with_sub = _meta_from_rust(
        {
            "kind": "video",
            "title": "Keep.Running.S10E01.2026.mkv",
            "org_string": "Keep.Running.S10E01.2026",
            "subtitle": "奔跑吧 第10季 第01期 舞台纯享版：歌曲合集",
            "type": MediaType.TV.value,
            "begin_season": 10,
            "begin_episode": 1,
            "content_variant": None,
        }
    )
    assert rust_with_sub is not None
    assert rust_with_sub.content_variant == "Pure"

    # 5. 路径识别透出
    path_meta = MetaInfoPath(Path("/media/Season 14/奔跑吧 S14E01 2160p.WEB-DL.x265.Pure-ADWeb.mkv"))
    assert path_meta.content_variant == "Pure"
    assert normalize_content_variant_key(path_meta.content_variant) == "pure"


def test_template_variant_variable_and_api_preview_exposure(monkeypatch: pytest.MonkeyPatch) -> None:
    """验证 Jinja 模板 {{variant}}（正片为空、衍生为标签）及 /media/recognize、/transfer/name/preview 透出。"""
    clear_rust_parse_options_cache()
    plus_meta = MetaInfo("奔跑吧.加更.Keep.Running.S10E01.Plus.2026.2160p.WEB-DL.H265-ADWeb.mkv")
    main_meta = MetaInfo("奔跑吧.Keep.Running.S10E01.2026.2160p.WEB-DL.H265-ADWeb.mkv")
    media = MediaInfo(title="奔跑吧", year="2014", type=MediaType.TV)

    plus_ctx = TemplateHelper().builder.build(meta=plus_meta, mediainfo=media, file_extension=".mkv")
    main_ctx = TemplateHelper().builder.build(meta=main_meta, mediainfo=media, file_extension=".mkv")
    assert plus_ctx["variant"] == "Plus"
    assert "variant" not in main_ctx

    # 验证 schemas.Context 序列化保留 meta_info.content_variant
    monkeypatch.setattr(
        media_endpoint.MediaChain,
        "async_recognize_by_meta",
        AsyncMock(return_value=media),
    )
    raw_resp = asyncio.run(
        media_endpoint.recognize(
            title="奔跑吧.加更.Keep.Running.S10E01.Plus.2026.2160p.WEB-DL.H265-ADWeb.mkv",
            subtitle=None,
            custom_words=None,
            source=None,
            _=SimpleNamespace(),
        )
    )
    validated_context = schemas.Context.model_validate(raw_resp)
    assert validated_context.meta_info is not None
    assert validated_context.meta_info.content_variant == "Plus"

    # 验证 /transfer/name/preview 透出 content_variant
    monkeypatch.setattr(
        transfer_endpoint.MediaChain,
        "recognize_by_meta",
        lambda _self, _meta, source=None: media,
    )
    monkeypatch.setattr(
        transfer_endpoint.TransferChain,
        "recommend_name",
        lambda _self, meta, mediainfo: "奔跑吧 (2014)/Season 10/奔跑吧 - S10E01 - Plus.mkv",
    )
    monkeypatch.setattr(
        transfer_endpoint.DirectoryHelper,
        "get_dir",
        lambda _self, media=None, src_path=None: None,
    )
    preview_resp = transfer_endpoint.preview_name(
        title="奔跑吧.加更.Keep.Running.S10E01.Plus.2026.2160p.WEB-DL.H265-ADWeb.mkv",
        _=SimpleNamespace(),
    )
    assert preview_resp.success is True
    assert preview_resp.data.content_variant == "Plus"

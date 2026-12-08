"""
验证整理重命名缺参补全（L1 下载历史回填 + L2 可开关按需 MediaInfo 本地探针）：
1. L1：从 DownloadHistory.torrent_name / torrent_description 安全补齐缺失技术、发行与变体字段，
   绝不覆写单集片名、季集、Part 与文件名已有参数，单集集号冲突时不误继承 content_variant，支持批次缓存；
2. L2：parse_mediainfo_json 对宽银幕分辨率、隔行扫描、HEVC/AVC/AV1/VC1、10bit、DoVi/HDR10+/HDR/HLG/Vivid/SDR、
   TrueHD Atmos/DDP Atmos/DDP/AC3/DTS-HD MA/DTS-X/AAC/FLAC/Opus、封面图与评论轨跳过、fps 归一化；
3. 开关与安全边界：默认关闭、远程存储与 .strm 跳过、参数已齐零调用、4K/10bit 漏标 HDR 触发、
   缺失 mediainfo / 超时静默降级、LRU 缓存复用；
4. 真实端到端：本地 ffmpeg 生成测试视频 + 真实 mediainfo CLI 走完 TransferChain.do_transfer(preview=True)，
   核验主视频与同名伴随字幕同步获得 L1 + L2 补全参数。
"""

from __future__ import annotations

from pathlib import Path
import shutil
import subprocess
from types import SimpleNamespace

import pytest

from app.chain.transfer import TransferChain
from app.core.context import MediaInfo
from app.core.metainfo import MetaInfo, MetaInfoPath
from app.db.downloadhistory_oper import DownloadHistoryOper
from app.db.systemconfig_oper import SystemConfigOper
from app.helper import mediainfo_probe as probe_mod
from app.helper.mediainfo_probe import (
    clear_mediainfo_probe_cache,
    copy_missing_tech_meta,
    enrich_meta_from_download_history,
    enrich_meta_from_mediainfo,
    is_mediainfo_probe_enabled,
    needs_mediainfo_probe,
    parse_mediainfo_json,
    probe_local_media,
    sync_companion_tech_meta,
)
from app.schemas.file import FileItem
from app.schemas.types import MediaType, SystemConfigKey


@pytest.fixture(autouse=True)
def _reset_probe_cache():
    clear_mediainfo_probe_cache()
    yield
    clear_mediainfo_probe_cache()


# ==================== L1 下载历史回填测试 ====================


def test_l1_backfills_missing_tech_and_variant_without_overwriting_episode():
    """单集文件只叫 E05.mkv 时，应从整季/单集下载历史回填编码、来源、分辨率、制作组与合理变体，但保留单集季集。"""
    file_meta = MetaInfoPath(Path("/downloads/SomeShow/Season 01/E05.mkv"))
    assert file_meta.begin_season == 1
    assert file_meta.begin_episode == 5
    assert not file_meta.resource_pix
    assert not file_meta.video_encode
    assert not file_meta.resource_team

    history = SimpleNamespace(
        torrent_name="SomeShow.S01.2024.2160p.NF.WEB-DL.DDP5.1.Atmos.DoVi.H265-ADWeb",
        torrent_description="某剧 第一季 全12集",
    )
    cache = {}
    filled = enrich_meta_from_download_history(file_meta, history, cache=cache)

    assert file_meta.begin_season == 1
    assert file_meta.begin_episode == 5
    assert file_meta.end_episode is None
    assert file_meta.resource_pix == "2160p"
    assert file_meta.web_source == "Netflix"
    assert file_meta.resource_type == "WEB-DL"
    assert file_meta.video_encode == "H265"
    assert file_meta.resource_team == "ADWeb"
    assert "DoVi" in (file_meta.resource_effect or "")
    assert len(cache) == 1
    assert "resource_pix" in filled

    # 已有字段绝不被下载历史覆盖
    file_meta_existing = MetaInfoPath(Path("/downloads/SomeShow/SomeShow.S01E05.1080p.H264-FRDS.mkv"))
    assert file_meta_existing.resource_pix == "1080p"
    assert file_meta_existing.video_encode == "H264"
    assert file_meta_existing.resource_team == "FRDS"
    enrich_meta_from_download_history(file_meta_existing, history, cache=cache)
    assert file_meta_existing.resource_pix == "1080p"
    assert file_meta_existing.video_encode == "H264"
    assert file_meta_existing.resource_team == "FRDS"
    # 但文件名缺失的 web_source / resource_type 仍可安全补齐
    assert file_meta_existing.web_source == "Netflix"
    assert file_meta_existing.resource_type == "WEB-DL"


def test_l1_variant_inheritance_respects_single_episode_match():
    """同集号单集衍生种子可继承 variant；不同集号的历史记录绝不误标 content_variant。"""
    ep14 = MetaInfoPath(Path("/downloads/Natural High/S04E14.mkv"))
    ep15 = MetaInfoPath(Path("/downloads/Natural High/S04E15.mkv"))
    plus_ep14_history = SimpleNamespace(
        torrent_name="Natural.High.S04E14.Plus.2026.1080p.TX.WEB-DL.H265.AAC-ADWeb",
        torrent_description="现在就出发 第四季 加更",
    )

    enrich_meta_from_download_history(ep14, plus_ep14_history)
    assert ep14.content_variant == "Plus"
    assert ep14.resource_pix == "1080p"

    enrich_meta_from_download_history(ep15, plus_ep14_history)
    # 集号不一致（S04E15 vs 历史 S04E14），技术参数仍可补但 content_variant 不误继承
    assert ep15.content_variant is None
    assert ep15.resource_pix == "1080p"


# ==================== L2 parse_mediainfo_json 规范化映射测试 ====================


def test_parse_mediainfo_json_widescreen_hevc_10bit_dovi_hdr10plus_atmos():
    """宽银幕 3840x1600 + HEVC 10bit + DoVi HDR10+ + TrueHD Atmos + 跳过封面图与导评轨。"""
    payload = {
        "media": {
            "track": [
                {"@type": "General", "Format": "Matroska"},
                {"@type": "Video", "Format": "MJPEG", "Width": "600", "Height": "900"},
                {
                    "@type": "Video",
                    "Default": "Yes",
                    "Format": "HEVC",
                    "Format_Profile": "Main 10",
                    "Width": "3840",
                    "Height": "1600",
                    "BitDepth": "10",
                    "FrameRate": "23.976",
                    "HDR_Format": "Dolby Vision / SMPTE ST 2094 App 4",
                    "HDR_Format_Commercial": "Dolby Vision / HDR10+",
                    "HDR_Format_Compatibility": "HDR10+ Profile B",
                },
                {
                    "@type": "Audio",
                    "Title": "Director's Commentary",
                    "Default": "Yes",
                    "Format": "AC-3",
                    "Channels": "2",
                },
                {
                    "@type": "Audio",
                    "Default": "No",
                    "Format": "MLP FBA",
                    "Format_Commercial_IfAny": "Dolby TrueHD with Dolby Atmos",
                    "Format_AdditionalFeatures": "16-ch",
                    "Channels": "8",
                    "ChannelLayout": "L R C LFE Ls Rs Lb Rb",
                },
            ]
        }
    }
    res = parse_mediainfo_json(payload)
    assert res.resource_pix == "2160p"
    assert res.video_encode == "H265"
    assert res.video_bit == "10bit"
    assert res.resource_effect == "HDR10+ DoVi"
    assert res.audio_encode == "TrueHD 7.1 Atmos"
    assert res.fps is None


@pytest.mark.parametrize(
    ("video_track", "audio_track", "expected"),
    [
        # 2.40:1 宽银幕 1920x800 不可误降档为 720p；普通 8bit / 24fps / SDR 均不污染命名
        (
            {"@type": "Video", "Format": "AVC", "Width": "1920", "Height": "800", "BitDepth": "8", "FrameRate": "23.976"},
            {"@type": "Audio", "Format": "E-AC-3", "Format_AdditionalFeatures": "JOC", "Channels": "6", "ChannelLayout": "L R C LFE Ls Rs"},
            ("1080p", "H264", None, None, "DDP 5.1 Atmos", None),
        ),
        # 隔行 1080i + DTS-HD MA 7.1（常规 29.97fps 返回 None）
        (
            {"@type": "Video", "Format": "VC-1", "Width": "1920", "Height": "1080", "ScanType": "Interlaced", "FrameRate": "29.970"},
            {"@type": "Audio", "Format": "DTS", "Format_AdditionalFeatures": "XLL", "Channels": "8", "ChannelLayout": "L R C LFE Ls Rs Lb Rb"},
            ("1080i", "VC1", None, None, "DTS-HD MA 7.1", None),
        ),
        # 单层 DoVi Profile 5（无 HDR10 兼容层）只标 DoVi；高帧率 59.940 -> 60；DTS:X
        (
            {"@type": "Video", "Format": "HEVC", "Width": "3840", "Height": "2160", "BitDepth": "10", "HDR_Format": "Dolby Vision", "FrameRate": "59.940"},
            {"@type": "Audio", "Format": "DTS", "Format_AdditionalFeatures": "XLL X", "Channels": "8"},
            ("2160p", "H265", "10bit", "DoVi", "DTS-X 7.1", 60),
        ),
        # AV1 + HLG + Opus 2.0（常规 25fps 返回 None）
        (
            {"@type": "Video", "Format": "AV1", "Width": "1280", "Height": "720", "BitDepth": "10", "transfer_characteristics": "HLG", "FrameRate": "25.000"},
            {"@type": "Audio", "Format": "Opus", "Channels": "2"},
            ("720p", "AV1", "10bit", "HLG", "Opus 2.0", None),
        ),
        # HDRVivid（无空格对齐 MetaVideo）+ FLAC 5.1
        (
            {"@type": "Video", "Format": "HEVC", "Width": "3840", "Height": "2160", "BitDepth": "10", "HDR_Format": "SMPTE ST 2094 App 4 / CUVA HDR Vivid"},
            {"@type": "Audio", "Format": "FLAC", "Channels": "6", "ChannelLayout": "L R C LFE Ls Rs"},
            ("2160p", "H265", "10bit", "HDRVivid", "FLAC 5.1", None),
        ),
    ],
)
def test_parse_mediainfo_json_matrix(video_track, audio_track, expected):
    res = parse_mediainfo_json({"media": {"track": [video_track, audio_track]}})
    assert (res.resource_pix, res.video_encode, res.video_bit, res.resource_effect, res.audio_encode, res.fps) == expected


# ==================== 开关、Lazy Probe 与安全边界测试 ====================


def test_needs_mediainfo_probe_lazy_rules():
    neo_tv_tpl = [
        "{{title}}{% if year %} ({{year}}){% endif %}/Season {{season}}/"
        "{{title}} - {{season_episode}}{% if videoFormat %} - {{videoFormat}}{% endif %}"
        "{% if effect %}.{{effect}}{% endif %}{% if videoCodec %}.{{videoCodec}}{% endif %}{{fileExt}}"
    ]
    # 1. 参数齐全的 1080p SDR 8bit → 不需要探测（0ms）
    complete_sdr = MetaInfo("Show.S01E01.1080p.WEB-DL.H264.AAC-Group.mkv")
    assert needs_mediainfo_probe(complete_sdr, rename_formats=neo_tv_tpl) is False

    # 2. 缺 videoCodec → 必须触发
    missing_codec = MetaInfo("Show.S01E01.1080p.mkv")
    assert needs_mediainfo_probe(missing_codec, rename_formats=neo_tv_tpl) is True

    # 3. 2160p 缺 effect 且模板引用了 effect → 触发核实 HDR/DoVi
    uhd_no_effect = MetaInfo("Show.S01E01.2160p.WEB-DL.H265.DDP5.1-Group.mkv")
    assert needs_mediainfo_probe(uhd_no_effect, rename_formats=neo_tv_tpl) is True

    # 4. 极简模板完全不引用技术变量 → 永远不触发
    minimal_tpl = ["{{title}}/Season {{season}}/{{title}} - {{season_episode}}{{fileExt}}"]
    bare = MetaInfo("Show.S01E01.mkv")
    assert needs_mediainfo_probe(bare, rename_formats=minimal_tpl) is False


def test_l2_toggle_off_remote_storage_strm_missing_bin_and_timeout(tmp_path, monkeypatch):
    video = tmp_path / "Show.S01E01.mkv"
    video.write_bytes(b"fake-video-content")
    strm = tmp_path / "Show.S01E02.strm"
    strm.write_text("https://example.com/video.mkv", encoding="utf-8")

    called = []
    monkeypatch.setattr(probe_mod, "probe_local_media", lambda p, timeout=3.0: called.append(p) or probe_mod.MediaInfoProbeResult(resource_pix="1080p"))
    tpl = ["{{title}} - {{season_episode}} - {{videoFormat}}.{{videoCodec}}{{fileExt}}"]

    # 1. 开关默认关闭（数据库未设置）→ 不触发
    monkeypatch.setattr(SystemConfigOper, "get", lambda self, key: None)
    assert is_mediainfo_probe_enabled() is False
    meta1 = MetaInfo("Show.S01E01.mkv")
    assert enrich_meta_from_mediainfo(meta1, FileItem(storage="local", type="file", path=str(video), name=video.name, extension="mkv"), rename_formats=tpl) == []
    assert called == []

    # 2. 远程存储（u115 / alist）即使开开关也严禁触发
    meta2 = MetaInfo("Show.S01E01.mkv")
    assert enrich_meta_from_mediainfo(
        meta2,
        FileItem(storage="u115", type="file", path=str(video), name=video.name, extension="mkv"),
        rename_formats=tpl,
        enabled=True,
    ) == []
    assert called == []

    # 3. .strm 文件严禁触发
    meta3 = MetaInfo("Show.S01E02.strm")
    assert enrich_meta_from_mediainfo(
        meta3,
        FileItem(storage="local", type="file", path=str(strm), name=strm.name, extension="strm"),
        rename_formats=tpl,
        enabled=True,
    ) == []
    assert called == []

    # 4. 本地视频开启开关后正常补全
    meta4 = MetaInfo("Show.S01E01.mkv")
    filled = enrich_meta_from_mediainfo(
        meta4,
        FileItem(storage="local", type="file", path=str(video), name=video.name, extension="mkv"),
        rename_formats=tpl,
        enabled=True,
    )
    assert filled == ["resource_pix"]
    assert meta4.resource_pix == "1080p"
    assert len(called) == 1


def test_probe_local_media_handles_missing_binary_and_timeout(tmp_path, monkeypatch):
    video = tmp_path / "sample.mkv"
    video.write_bytes(b"123456")

    # 缺失 mediainfo 二进制静默降级
    monkeypatch.setattr(shutil, "which", lambda name: None)
    assert probe_local_media(video).is_empty() is True

    # 超时静默降级且命中缓存不反复起进程
    clear_mediainfo_probe_cache()
    monkeypatch.setattr(shutil, "which", lambda name: "/usr/bin/mediainfo")
    run_calls = []

    def fake_timeout(*args, **kwargs):
        run_calls.append(args)
        raise subprocess.TimeoutExpired(cmd="mediainfo", timeout=0.1)

    monkeypatch.setattr(subprocess, "run", fake_timeout)
    assert probe_local_media(video, timeout=0.1).is_empty() is True
    assert probe_local_media(video, timeout=0.1).is_empty() is True
    assert len(run_calls) == 1


def test_copy_missing_tech_meta_syncs_companion_subtitle():
    main_meta = MetaInfo("Show.S01E01.mkv")
    main_meta.resource_pix = "1080p"
    main_meta.video_encode = "H265"
    main_meta.audio_encode = "DDP 5.1"
    main_meta.resource_team = "ADWeb"
    main_meta.content_variant = "Plus"

    sub_meta = MetaInfo("S01E01.zh.srt")
    filled = copy_missing_tech_meta(sub_meta, main_meta)
    assert set(filled) >= {"resource_pix", "video_encode", "audio_encode", "resource_team", "content_variant"}
    assert sub_meta.resource_pix == "1080p"
    assert sub_meta.video_encode == "H265"
    assert sub_meta.content_variant == "Plus"


# ==================== 真实 ffmpeg + mediainfo 端到端集成测试 ====================


@pytest.mark.skipif(
    not shutil.which("ffmpeg") or not shutil.which("mediainfo"),
    reason="需要本地 ffmpeg 与 mediainfo 执行真实视频探针端到端测试",
)
def test_real_ffmpeg_and_mediainfo_end_to_end_transfer_preview(tmp_path, monkeypatch):
    """生成参数缺失的真实 MKV + 同名中文字幕，验证关闭开关 vs 开启 L1+L2 后的预览重命名路径与字幕同步。"""
    src_dir = tmp_path / "downloads" / "BareShow"
    src_dir.mkdir(parents=True)
    mkv_path = src_dir / "Show.S01E01.mkv"
    srt_path = src_dir / "Show.S01E01.zh.srt"
    srt_path.write_text("1\n00:00:00,000 --> 00:00:01,000\nhello\n", encoding="utf-8")

    # 生成真实 1920x800 (宽银幕 1080p) + HEVC 10bit + E-AC-3 5.1 + 23.976fps 视频
    proc = subprocess.run(
        [
            "ffmpeg",
            "-hide_banner",
            "-loglevel",
            "error",
            "-f",
            "lavfi",
            "-i",
            "color=c=black:s=1920x800:r=24000/1001:d=0.2",
            "-f",
            "lavfi",
            "-i",
            "anullsrc=r=48000:cl=5.1",
            "-t",
            "0.2",
            "-c:v",
            "libx265",
            "-pix_fmt",
            "yuv420p10le",
            "-c:a",
            "eac3",
            "-y",
            str(mkv_path),
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert proc.returncode == 0, proc.stderr

    # 1. 直接验证真实 probe_local_media 输出（常规 23.976fps 返回 None 不污染）
    probed = probe_local_media(mkv_path)
    assert probed.resource_pix == "1080p"
    assert probed.video_encode == "H265"
    assert probed.video_bit == "10bit"
    assert probed.audio_encode == "DDP 5.1"
    assert probed.fps is None

    # 2. 端到端走 TransferChain.do_transfer(preview=True)：
    # 模拟下载历史只带了发行组与来源（WEB-DL / ADWeb），缺分辨率与视频/音频编码 → L1 + L2 协同补齐
    from app.chain.media import MediaChain
    from app.chain.tmdb import TmdbChain
    from app.core.config import settings as mp_settings
    from app.db.models.downloadhistory import DownloadHistory
    from app.schemas import TransferDirectoryConf

    target_dir = tmp_path / "library"
    target_dir.mkdir(parents=True)
    custom_tv_tpl = (
        "{{title}} ({{year}})/Season {{season}}/"
        "{{title}} - {{season_episode}}"
        "{% if videoFormat %} - {{videoFormat}}{% endif %}"
        "{% if resourceType %}.{{resourceType}}{% endif %}"
        "{% if videoCodec %}.{{videoCodec}}{% endif %}"
        "{% if videoBit %}.{{videoBit}}{% endif %}"
        "{% if audioCodec %}.{{audioCodec}}{% endif %}"
        "{% if releaseGroup %}-{{releaseGroup}}{% endif %}{{fileExt}}"
    )
    sample_media = MediaInfo(
        tmdb_info={
            "id": 999001,
            "name": "演示剧集",
            "first_air_date": "2024-01-01",
            "genre_ids": [18],
            "media_type": MediaType.TV.value,
        },
    )
    sample_media.title = "演示剧集"
    sample_media.year = "2024"
    sample_media.type = MediaType.TV
    sample_media.tmdb_id = 999001
    sample_media.genre_ids = [18]
    monkeypatch.setattr(mp_settings, "TV_RENAME_FORMAT", custom_tv_tpl)
    monkeypatch.setattr(MediaChain, "recognize_media", lambda self, **kw: sample_media)
    monkeypatch.setattr(TmdbChain, "tmdb_episodes", lambda self, **kw: [])
    monkeypatch.setattr(
        DownloadHistoryOper,
        "get_by_path",
        lambda self, p: DownloadHistory(
            id=1,
            path=str(src_dir),
            torrent_name="BareShow.S01.2024.WEB-DL-ADWeb",
            torrent_description="",
            type=MediaType.TV.value,
            tmdbid=999001,
            media_source="themoviedb",
            media_id="999001",
            username="admin",
            downloader="qbittorrent",
            download_hash="hash-bare-1",
            seasons="S01",
            episodes="",
        ),
    )

    tdir = TransferDirectoryConf(
        name="tv",
        storage="local",
        download_path=str(src_dir),
        library_storage="local",
        library_path=str(target_dir),
        transfer_type="copy",
        media_type=MediaType.TV.value,
        renaming=True,
        scraping=False,
        notify=False,
        library_type_folder=False,
        library_category_folder=False,
    )
    src_fileitem = FileItem(
        storage="local",
        type="file",
        path=str(mkv_path),
        name=mkv_path.name,
        basename=mkv_path.stem,
        extension="mkv",
        size=mkv_path.stat().st_size,
    )

    # 2a) 开关关闭：仅 L1 生效（WEB-DL-ADWeb），缺 1080p / H265 / 10bit / DDP 5.1
    monkeypatch.setattr(SystemConfigOper, "get", lambda self, key: False if key == SystemConfigKey.TransferMediaInfoProbe else None)
    ok_off, res_off = TransferChain().do_transfer(
        fileitem=src_fileitem,
        mediainfo=sample_media,
        target_directory=tdir,
        background=False,
        preview=True,
        sync_extra_files=True,
    )
    assert ok_off is True
    off_paths = {Path(item["source"]).name: Path(item["target"]).name for item in res_off["items"]}
    assert off_paths["Show.S01E01.mkv"] == "演示剧集 - S01E01.WEB-DL-ADWeb.mkv"
    assert off_paths["Show.S01E01.zh.srt"].startswith("演示剧集 - S01E01.WEB-DL-ADWeb.")
    assert off_paths["Show.S01E01.zh.srt"].endswith(".srt")

    # 2b) 开关开启：L1 + L2 协同补齐全部物理与发行参数，且主视频与伴随字幕前缀 100% 同步！
    monkeypatch.setattr(SystemConfigOper, "get", lambda self, key: True if key == SystemConfigKey.TransferMediaInfoProbe else None)
    ok_on, res_on = TransferChain().do_transfer(
        fileitem=src_fileitem,
        mediainfo=sample_media,
        target_directory=tdir,
        background=False,
        preview=True,
        sync_extra_files=True,
    )
    assert ok_on is True
    on_paths = {Path(item["source"]).name: Path(item["target"]).name for item in res_on["items"]}
    assert on_paths["Show.S01E01.mkv"] == "演示剧集 - S01E01 - 1080p.WEB-DL.H265.10bit.DDP 5.1-ADWeb.mkv"
    assert on_paths["Show.S01E01.zh.srt"].startswith(
        "演示剧集 - S01E01 - 1080p.WEB-DL.H265.10bit.DDP 5.1-ADWeb."
    )
    assert on_paths["Show.S01E01.zh.srt"].endswith(".srt")


# ==================== 扩充红队边界与多样例防误判矩阵 ====================


@pytest.mark.parametrize(
    ("width", "height", "scan_type", "expected_pix"),
    [
        ("7680", "4320", "Progressive", "4320p"),
        ("3840", "2160", "Progressive", "2160p"),
        ("3840", "1600", "Progressive", "2160p"),
        ("2880", "2160", "Progressive", "2160p"),
        ("2160", "3840", "Progressive", "2160p"),  # 竖屏 4K
        ("2560", "1440", "Progressive", "1440p"),
        ("1920", "1440", "Progressive", "1440p"),
        ("2560", "1080", "Progressive", "1080p"),  # 21:9 超宽 1080p 严禁误判 1440p
        ("1920", "1080", "Progressive", "1080p"),
        ("1920", "800", "Progressive", "1080p"),   # 2.40:1 宽银幕
        ("1916", "1076", "Progressive", "1080p"),  # 轻微裁边
        ("1440", "1080", "Progressive", "1080p"),  # 4:3 老片 1080p
        ("1080", "1920", "Progressive", "1080p"),  # 竖屏 1080p 严禁误判 2160p
        ("1920", "1080", "MBAFF", "1080i"),
        ("1280", "720", "Progressive", "720p"),
        ("1280", "534", "Progressive", "720p"),    # 2.39:1 720p
        ("960", "720", "Progressive", "720p"),     # 4:3 720p
        ("720", "1280", "Progressive", "720p"),    # 竖屏 720p 严禁误判 1080p
        ("800", "600", "Progressive", "576p"),     # SVGA 4:3 严禁误升 720p
        ("720", "576", "Progressive", "576p"),     # PAL DVD
        ("720", "576", "Interlaced", "576i"),
        ("720", "480", "Progressive", "480p"),     # NTSC DVD
        ("640", "480", "Progressive", "480p"),
        ("320", "240", "Progressive", None),       # 极低分辨率不乱标
    ],
)
def test_resolution_edge_matrix(width, height, scan_type, expected_pix):
    res = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Video", "Format": "AVC", "Width": width, "Height": height, "ScanType": scan_type}]}}
    )
    assert res.resource_pix == expected_pix


@pytest.mark.parametrize(
    ("video_extra", "expected_effect"),
    [
        # DoVi Profile 5 即使封装带 PQ / HLG 也不得误追加 HDR / HLG（含 Profile 05 前导零）
        ({"HDR_Format": "Dolby Vision", "HDR_Format_Profile": "dvhe.05", "transfer_characteristics": "PQ"}, "DoVi"),
        ({"HDR_Format": "Dolby Vision, Profile 05", "transfer_characteristics": "HLG"}, "DoVi"),
        # DoVi Profile 8.2 (SDR 兼容层) 只标 DoVi
        ({"HDR_Format": "Dolby Vision", "HDR_Format_Profile": "dvhe.08", "HDR_Format_Compatibility": "SDR"}, "DoVi"),
        # DoVi Profile 8.1 (HDR10 兼容层) 标 HDR DoVi（含仅在 HDR_Format 文本出现 HDR10 compatible）
        ({"HDR_Format": "Dolby Vision / SMPTE ST 2086", "HDR_Format_Profile": "dvhe.08", "HDR_Format_Compatibility": "HDR10 / HDR10"}, "HDR DoVi"),
        ({"HDR_Format": "Dolby Vision, Version 1.0, dvhe.08.06, BL+RPU, HDR10 compatible"}, "HDR DoVi"),
        # DoVi Profile 7 Blu-ray 标 HDR DoVi
        ({"HDR_Format": "Dolby Vision / SMPTE ST 2086", "HDR_Format_Profile": "dvhe.07", "HDR_Format_Compatibility": "Blu-ray / HDR10"}, "HDR DoVi"),
        # DoVi Profile 8.4 (HLG 兼容层) 标 HLG DoVi
        ({"HDR_Format": "Dolby Vision", "HDR_Format_Profile": "dvhe.08", "HDR_Format_Compatibility": "HLG"}, "HLG DoVi"),
        # DoVi + HDR10+ 标 HDR10+ DoVi
        ({"HDR_Format": "Dolby Vision / SMPTE ST 2094 App 4", "HDR_Format_Compatibility": "HDR10+ Profile B / HDR10"}, "HDR10+ DoVi"),
        # 纯 HDR10 / PQ（含大写 Transfer_Characteristics 与 transfer_characteristics_Original）
        ({"HDR_Format": "SMPTE ST 2086", "HDR_Format_Compatibility": "HDR10", "transfer_characteristics": "PQ"}, "HDR"),
        ({"transfer_characteristics": "SMPTE ST 2084"}, "HDR"),
        ({"Transfer_Characteristics": "PQ"}, "HDR"),
        ({"transfer_characteristics_Original": "SMPTE ST 2084"}, "HDR"),
        # 纯 HDR10+
        ({"HDR_Format": "SMPTE ST 2094 App 4", "HDR_Format_Compatibility": "HDR10+ Profile B"}, "HDR10+"),
        # 纯 HDRVivid（无空格）
        ({"HDR_Format": "SMPTE ST 2094 App 4 / CUVA HDR Vivid"}, "HDRVivid"),
        # 纯 HLG
        ({"transfer_characteristics": "HLG"}, "HLG"),
        ({"transfer_characteristics_Original": "HLG"}, "HLG"),
        # 普通 BT.709 SDR 必须为 None
        ({"colour_primaries": "BT.709", "transfer_characteristics": "BT.709"}, None),
    ],
)
def test_hdr_dovi_profile_matrix(video_extra, expected_effect):
    track = {"@type": "Video", "Format": "HEVC", "Width": "3840", "Height": "2160", "BitDepth": "10", **video_extra}
    res = parse_mediainfo_json({"media": {"track": [track]}})
    assert res.resource_effect == expected_effect


def test_dual_layer_audio_channels_and_audio_description_skip():
    """验证 MediaInfo 双层流多值声道（'8 / 6'、'Object Based'）与跳过盲人口述影像轨。"""
    # 1. TrueHD Atmos 双层 Channels: "8 / 6"
    r1 = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Audio",
                        "Format": "MLP FBA 16-ch",
                        "Format_Commercial_IfAny": "Dolby TrueHD with Dolby Atmos",
                        "Channels": "8 / 6",
                        "ChannelLayout": "L R C LFE Ls Rs Lb Rb",
                    }
                ]
            }
        }
    )
    assert r1.audio_encode == "TrueHD 7.1 Atmos"

    # 2. E-AC-3 JOC: Channels="Object Based", Channels_Original="6"
    r2 = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Audio",
                        "Format": "E-AC-3",
                        "Format_Commercial_IfAny": "Dolby Digital Plus with Dolby Atmos",
                        "Format_AdditionalFeatures": "JOC",
                        "Channels": "Object Based",
                        "Channels_Original": "6",
                        "ChannelLayout_Original": "L R C LFE Ls Rs",
                    }
                ]
            }
        }
    )
    assert r2.audio_encode == "DDP 5.1 Atmos"

    # 3. DTS:X Channels="Object Based / 8"
    r3 = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Audio",
                        "Format": "DTS",
                        "Format_AdditionalFeatures": "XLL X",
                        "Channels": "Object Based / 8",
                    }
                ]
            }
        }
    )
    assert r3.audio_encode == "DTS-X 7.1"

    # 4. 跳过 Audio Description 辅助音轨，选中正常主音轨；仅存评论轨时仍兜底不丢
    r4 = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {"@type": "Audio", "Title": "English Audio Description", "Default": "Yes", "Format": "AC-3", "Channels": "2"},
                    {"@type": "Audio", "Title": "English Main", "Default": "No", "Format": "E-AC-3", "Channels": "6"},
                ]
            }
        }
    )
    assert r4.audio_encode == "DDP 5.1"

    r5 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Title": "Director Commentary", "Format": "AC-3", "Channels": "2"}]}}
    )
    assert r5.audio_encode == "AC3 2.0"


def test_pure_bit_depth_placeholder_video_encode_gets_backfilled_cleanly(tmp_path, monkeypatch):
    """文件名只写 10bit 没写编码（MetaInfo 设 video_encode='10bit'）时，L1/L2 均应视同编码缺失并替换而不丢 10bit。"""
    from app.helper.message import TemplateHelper

    tpl = ["{{title}} - {{videoFormat}}.{{videoCodec}}.{{videoBit}}{{fileExt}}"]

    # L1 场景
    meta_l1 = MetaInfo("Movie.2024.1080p.10bit.mkv")
    assert meta_l1.video_encode == "10bit"
    assert meta_l1.video_bit == "10bit"
    assert needs_mediainfo_probe(meta_l1, rename_formats=tpl) is True
    hist = SimpleNamespace(torrent_name="Movie.2024.1080p.WEB-DL.H265.10bit-ADWeb", torrent_description="")
    enrich_meta_from_download_history(meta_l1, hist)
    assert meta_l1.video_encode == "H265 10bit"
    assert meta_l1.video_bit == "10bit"
    deduped_l1 = TemplateHelper.dedupe_video_codec_bit(
        tpl[0], {"videoCodec": meta_l1.video_encode, "videoBit": meta_l1.video_bit}
    )
    assert deduped_l1["videoCodec"] == "H265"
    assert deduped_l1["videoBit"] == "10bit"

    # L2 场景
    meta_l2 = MetaInfo("Movie.2024.1080p.10bit.mkv")
    dummy_mkv = tmp_path / "Movie.2024.1080p.10bit.mkv"
    dummy_mkv.write_bytes(b"0000")
    monkeypatch.setattr(
        probe_mod,
        "probe_local_media",
        lambda p, timeout=3.0: probe_mod.MediaInfoProbeResult(resource_pix="1080p", video_encode="H265", video_bit="10bit"),
    )
    filled = enrich_meta_from_mediainfo(
        meta_l2,
        FileItem(storage="local", type="file", path=str(dummy_mkv), name=dummy_mkv.name, extension="mkv"),
        rename_formats=tpl,
        enabled=True,
    )
    assert "video_encode" in filled
    assert meta_l2.video_encode == "H265 10bit"
    assert meta_l2.video_bit == "10bit"
    deduped = TemplateHelper.dedupe_video_codec_bit(tpl[0], {"videoCodec": meta_l2.video_encode, "videoBit": meta_l2.video_bit})
    assert deduped["videoCodec"] == "H265"
    assert deduped["videoBit"] == "10bit"


def test_l1_anime_pack_at_group_mixed_variety_and_movie_part():
    """覆盖动漫合集、压制者@官组还原、整季混装加更护栏与电影 Part1 保护。"""
    from app.modules.filemanager.transhandler import TransHandler

    # 1. 动漫整季合集种子 + 单集 01.mkv：补全参数且保留单集 E01
    anime_file = MetaInfoPath(Path("/downloads/Frieren/01.mkv"))
    anime_hist = SimpleNamespace(
        torrent_name="[LoliHouse] Sousou no Frieren - 01-28 [WebRip 1080p HEVC-10bit AAC]",
        torrent_description="葬送的芙莉莲 全28话",
    )
    enrich_meta_from_download_history(anime_file, anime_hist)
    assert anime_file.begin_episode == 1
    assert anime_file.end_episode is None
    assert anime_file.resource_pix == "1080p"
    assert anime_file.video_encode in ("HEVC", "H265", "HEVC 10bit")
    assert anime_file.audio_encode == "AAC"
    assert anime_file.resource_team == "LoliHouse"

    # 2. 压制者@官组（Nest@ADWeb）经 L1 回填后，重命名上下文 releaseGroup 必须完整还原 Nest@ADWeb
    movie_bare = MetaInfoPath(Path("/downloads/Dune/Dune.2024.mkv"))
    at_hist = SimpleNamespace(
        torrent_name="Dune.Part.Two.2024.2160p.WEB-DL.H265.DDP5.1.Atmos-Nest@ADWeb",
        torrent_description="",
    )
    enrich_meta_from_download_history(movie_bare, at_hist)
    naming = TransHandler.get_naming_dict(
        meta=movie_bare,
        mediainfo=MediaInfo(title="沙丘2", year="2024", type=MediaType.MOVIE),
        file_ext=".mkv",
    )
    assert naming["releaseGroup"] == "Nest@ADWeb"
    assert naming["videoFormat"] == "2160p"
    assert naming["videoCodec"] == "H265"

    # 3. 整季混装包（全10期+加更）：正片 E03 不得被误标 Plus，加更 E03 加更保留 Plus
    mixed_hist = SimpleNamespace(
        torrent_name="Natural.High.S04.2026.1080p.TX.WEB-DL.H265-ADWeb",
        torrent_description="现在就出发 第四季 全10期+加更",
    )
    main_ep = MetaInfoPath(Path("/downloads/Natural High/S04E03.mkv"))
    plus_ep = MetaInfoPath(Path("/downloads/Natural High/S04E03 加更.mkv"))
    enrich_meta_from_download_history(main_ep, mixed_hist)
    enrich_meta_from_download_history(plus_ep, mixed_hist)
    assert main_ep.content_variant is None
    assert main_ep.resource_pix == "1080p"
    assert main_ep.resource_team == "ADWeb"
    assert plus_ep.content_variant == "Plus"
    assert plus_ep.resource_pix == "1080p"

    # 4. 电影 Part1 不被种子覆写 Part，且完整继承技术参数
    movie_part = MetaInfoPath(Path("/downloads/LOTR/LOTR.2003.Part1.mkv"))
    movie_hist = SimpleNamespace(
        torrent_name="The.Lord.of.the.Rings.2003.Extended.2160p.BluRay.REMUX.HEVC.TrueHD.7.1.Atmos-WiKi",
        torrent_description="",
    )
    enrich_meta_from_download_history(movie_part, movie_hist)
    assert movie_part.part == "Part1"
    assert movie_part.resource_pix == "2160p"
    assert movie_part.resource_team == "WiKi"


@pytest.mark.skipif(
    not shutil.which("ffmpeg") or not shutil.which("mediainfo"),
    reason="需要本地 ffmpeg 与 mediainfo 执行多容器真实视频探针回归",
)
def test_real_ffmpeg_diverse_containers_and_edge_files(tmp_path):
    """用真实 ffmpeg + mediainfo 校验 9 类容器/分辨率/HDR/特殊文件名/损坏文件的识别准确度。"""
    def run_ff(args):
        p = subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", *args], capture_output=True, text=True, check=False)
        assert p.returncode == 0, p.stderr

    # 1. 4K 2.40:1 HDR10 + FLAC 2.0
    f_hdr = tmp_path / "hdr10_flac.mkv"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=3840x1600:r=24000/1001:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "0.1",
        "-c:v", "libx265", "-pix_fmt", "yuv420p10le",
        "-x265-params", "colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc:master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,1):max-cll=1000,400",
        "-c:a", "flac", "-y", str(f_hdr),
    ])
    r_hdr = probe_local_media(f_hdr)
    assert (r_hdr.resource_pix, r_hdr.video_encode, r_hdr.video_bit, r_hdr.resource_effect, r_hdr.audio_encode, r_hdr.fps) == (
        "2160p", "H265", "10bit", "HDR", "FLAC 2.0", None
    )

    # 2. HLG 50fps MP4 + AAC 2.0
    f_hlg = tmp_path / "hlg_aac.mp4"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=50:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "0.1",
        "-c:v", "libx265", "-pix_fmt", "yuv420p10le", "-tag:v", "hvc1",
        "-x265-params", "colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc",
        "-c:a", "aac", "-y", str(f_hlg),
    ])
    r_hlg = probe_local_media(f_hlg)
    assert (r_hlg.resource_pix, r_hlg.video_encode, r_hlg.video_bit, r_hlg.resource_effect, r_hlg.audio_encode, r_hlg.fps) == (
        "1080p", "H265", "10bit", "HLG", "AAC 2.0", 50
    )

    # 3. 竖屏 1080x1920 + Opus 2.0 → 必须是 1080p 绝非 2160p，8bit 与 30fps 均返回 None
    f_vert = tmp_path / "vertical_1080p.mkv"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1080x1920:r=30:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "0.1",
        "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "libopus", "-y", str(f_vert),
    ])
    r_vert = probe_local_media(f_vert)
    assert (r_vert.resource_pix, r_vert.video_encode, r_vert.video_bit, r_vert.resource_effect, r_vert.audio_encode, r_vert.fps) == (
        "1080p", "H264", None, None, "Opus 2.0", None
    )

    # 4. 隔行 1080i TS + AC3 5.1
    f_ts = tmp_path / "interlaced.ts"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=30000/1001:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=5.1", "-t", "0.1",
        "-c:v", "libx264", "-flags", "+ilme+ildct", "-c:a", "ac3", "-y", str(f_ts),
    ])
    r_ts = probe_local_media(f_ts)
    assert (r_ts.resource_pix, r_ts.video_encode, r_ts.audio_encode, r_ts.resource_effect) == (
        "1080i", "H264", "AC3 5.1", None
    )

    # 5. 4:3 老片 1440x1080 无音轨（常规 25fps 返回 None）
    f_43 = tmp_path / "classic_4x3.mkv"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1440x1080:r=25:d=0.1",
        "-c:v", "libx264", "-an", "-y", str(f_43),
    ])
    r_43 = probe_local_media(f_43)
    assert (r_43.resource_pix, r_43.video_encode, r_43.audio_encode, r_43.fps) == ("1080p", "H264", None, None)

    # 6. PAL DVD 720x576 MPEG2 + LPCM 2.0（常规 25fps 返回 None）
    f_dvd = tmp_path / "dvd_pal.mkv"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=720x576:r=25:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "0.1",
        "-c:v", "mpeg2video", "-c:a", "pcm_s16le", "-y", str(f_dvd),
    ])
    r_dvd = probe_local_media(f_dvd)
    assert (r_dvd.resource_pix, r_dvd.video_encode, r_dvd.audio_encode, r_dvd.fps) == ("576p", "MPEG2", "LPCM 2.0", None)

    # 7. 以短横线开头 + 特殊字符文件名（防参数注入；常规 24fps 返回 None）
    f_weird = tmp_path / "-leading-dash [字幕组] 'quote' & test.mp4"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1280x534:r=24:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "0.1",
        "-c:v", "libx264", "-c:a", "libmp3lame", "-y", str(f_weird),
    ])
    r_weird = probe_local_media(f_weird)
    assert (r_weird.resource_pix, r_weird.video_encode, r_weird.audio_encode, r_weird.fps) == ("720p", "H264", "MP3 2.0", None)

    # 8. 损坏/截断假视频文件安全降级返回空结果不崩溃
    f_bad = tmp_path / "corrupted.mkv"
    f_bad.write_bytes(b"corrupted non-video payload")
    assert probe_local_media(f_bad).is_empty() is True


def test_more_audio_dovi_fps_bitdepth_and_l1_l2_handoff_cases(tmp_path, monkeypatch):
    """补充 TrueHD 非 Atmos、DTS-ES 6.1、MP2、异常 1000fps 过滤、dvhe.05.06、Main 10 兜底与 L1→L2 协作边界。"""
    # 1. 普通 TrueHD 7.1（非 Atmos）绝不误加 Atmos
    r_thd = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "MLP FBA", "Format_Commercial_IfAny": "Dolby TrueHD", "Channels": "8", "ChannelLayout": "L R C LFE Ls Rs Lb Rb"}]}}
    )
    assert r_thd.audio_encode == "TrueHD 7.1"

    # 2. DTS-ES 6.1 & DTS-HD HR 5.1 & 日番 TS MP2 2.0
    r_dts_es = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "DTS", "Format_AdditionalFeatures": "ES XXCH", "Channels": "7", "ChannelLayout": "C L R Ls Rs Cs LFE"}]}}
    )
    assert r_dts_es.audio_encode == "DTS 6.1"

    r_dts_hr = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "DTS", "Format_AdditionalFeatures": "XBR", "Channels": "6"}]}}
    )
    assert r_dts_hr.audio_encode == "DTS-HD HR 5.1"

    r_mp2 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "MPEG Audio", "Format_Profile": "Layer 2", "Channels": "2"}]}}
    )
    assert r_mp2.audio_encode == "MP2 2.0"

    # 3. 异常 VFR 1000fps 必须过滤为 None；dvhe.05.06 即使带 PQ 仍只标 DoVi；缺 BitDepth 从 Main 10@L5.1 兜底
    r_weird = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Video",
                        "Format": "HEVC",
                        "Format_Profile": "Main 10@L5.1@High",
                        "Width": "3840",
                        "Height": "2160",
                        "FrameRate": "1000.000",
                        "HDR_Format": "Dolby Vision",
                        "HDR_Format_Profile": "dvhe.05.06",
                        "transfer_characteristics": "PQ",
                    }
                ]
            }
        }
    )
    assert r_weird.fps is None
    assert r_weird.video_bit == "10bit"
    assert r_weird.resource_effect == "DoVi"

    # 4. dvhe.08.06 + HDR10 兼容层 → HDR DoVi；dvhe.08.04 + HLG → HLG DoVi
    r_p81 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Video", "Format": "HEVC", "HDR_Format": "Dolby Vision", "HDR_Format_Profile": "dvhe.08.06", "HDR_Format_Compatibility": "HDR10"}]}}
    )
    assert r_p81.resource_effect == "HDR DoVi"

    r_p84 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Video", "Format": "HEVC", "HDR_Format": "Dolby Vision", "HDR_Format_Profile": "dvhe.08.04", "HDR_Format_Compatibility": "HLG"}]}}
    )
    assert r_p84.resource_effect == "HLG DoVi"

    # 5. L1 补齐所有物理字段后，L2 应 0 次调用 mediainfo
    probe_calls = []
    monkeypatch.setattr(probe_mod, "probe_local_media", lambda p, timeout=3.0: probe_calls.append(p) or probe_mod.MediaInfoProbeResult())
    f = tmp_path / "Show.S01E01.mkv"
    f.write_bytes(b"123")
    meta_both = MetaInfoPath(f)
    hist_complete = SimpleNamespace(
        torrent_name="Show.S01.2024.1080p.NF.WEB-DL.H264.AAC2.0-ADWeb",
        torrent_description="",
    )
    enrich_meta_from_download_history(meta_both, hist_complete)
    tpl_basic = ["{{title}} - {{season_episode}} - {{videoFormat}}.{{videoCodec}}.{{audioCodec}}-{{releaseGroup}}{{fileExt}}"]
    enrich_meta_from_mediainfo(
        meta_both,
        FileItem(storage="local", type="file", path=str(f), name=f.name, extension="mkv"),
        rename_formats=tpl_basic,
        enabled=True,
    )
    assert probe_calls == []
    assert meta_both.resource_pix == "1080p"
    assert meta_both.video_encode == "H264"
    assert meta_both.audio_encode == "AAC 2.0"

    # 6. 电影年份不同时，L1 不应误继承另一部电影的 content_variant（如导演剪辑版）
    movie_2024 = MetaInfo("SomeMovie.2024.mkv")
    other_movie_hist = SimpleNamespace(
        torrent_name="SomeMovie.2020.Directors.Cut.2160p.BluRay.H265-WiKi",
        torrent_description="某电影 导演剪辑版",
    )
    enrich_meta_from_download_history(movie_2024, other_movie_hist)
    assert movie_2024.content_variant is None




# ==================== 审计修复全覆盖回归测试 ====================


def test_resource_effect_idempotent_roundtrip_with_metainfo():
    """L2 产出的特效字符串（HDR DoVi / HDR10+ DoVi / HLG DoVi / HDRVivid）回写文件名后二次解析 100% 幂等。"""
    cases = [
        (
            {"HDR_Format": "Dolby Vision, Version 1.0, dvhe.08.06, BL+RPU, HDR10 compatible"},
            "HDR DoVi",
        ),
        (
            {"HDR_Format": "Dolby Vision / SMPTE ST 2094 App 4", "HDR_Format_Compatibility": "HDR10+ Profile B / HDR10"},
            "HDR10+ DoVi",
        ),
        (
            {"HDR_Format": "Dolby Vision", "HDR_Format_Profile": "dvhe.08.04", "HDR_Format_Compatibility": "HLG"},
            "HLG DoVi",
        ),
        (
            {"HDR_Format": "SMPTE ST 2094 App 4 / CUVA HDR Vivid"},
            "HDRVivid",
        ),
    ]
    for extra, expected in cases:
        res = parse_mediainfo_json(
            {"media": {"track": [{"@type": "Video", "Format": "HEVC", "Width": "3840", "Height": "2160", "BitDepth": "10", **extra}]}}
        )
        assert res.resource_effect == expected
        reparsed = MetaInfo(f"Dune.2024.2160p.WEB-DL.{res.resource_effect.replace(' ', '.')}.H265.10bit.DDP5.1-ADWeb.mkv")
        assert reparsed.resource_effect == expected


def test_atmos_object_channels_lfe_layout_extended_codecs_and_fps_fallback():
    """验证 Atmos 对象数跳过、LFE 声道布局、MediaInfoLib 真实字段、老编码扩展与 FrameRate='0' 兜底。"""
    # 1. Atmos "15 objects / 6" 与 "11 objects / 8" 绝不产 14.1 / 10.1
    r_joc = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Audio",
                        "Format": "E-AC-3 JOC",
                        "Channels": "15 objects / 6",
                        "ChannelLayout": "L R C LFE Ls Rs",
                    }
                ]
            }
        }
    )
    assert r_joc.audio_encode == "DDP 5.1 Atmos"

    r_thd_obj = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Audio",
                        "Format": "MLP FBA 16-ch",
                        "Channels": "11 objects / 8",
                        "ChannelLayout": "L R C LFE Ls Rs Lb Rb",
                    }
                ]
            }
        }
    )
    assert r_thd_obj.audio_encode == "TrueHD 7.1 Atmos"

    # 仅给 "15 objects" 时可从 ChannelLayout 计数兜底
    r_obj_only = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {
                        "@type": "Audio",
                        "Format": "E-AC-3 JOC",
                        "Channels": "15 objects",
                        "ChannelLayout": "L R C LFE Ls Rs",
                    }
                ]
            }
        }
    )
    assert r_obj_only.audio_encode == "DDP 5.1 Atmos"

    # 2. LFE 布局精确映射：4ch+LFE -> 3.1；6ch 无 LFE -> 6.0；6ch 3/2/0.1 -> 5.1
    r_31 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "FLAC", "Channels": "4", "ChannelLayout": "L R C LFE"}]}}
    )
    assert r_31.audio_encode == "FLAC 3.1"

    r_60 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "FLAC", "Channels": "6", "ChannelLayout": "L R C Ls Rs Cs"}]}}
    )
    assert r_60.audio_encode == "FLAC 6.0"

    r_51_pos = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Audio", "Format": "AC-3", "Channels": "6", "ChannelPositions": "3/2/0.1"}]}}
    )
    assert r_51_pos.audio_encode == "AC3 5.1"

    # 3. Format 前缀（DTS XLL / DTS XLL X / DTS XBR）与新增音频格式（AC-4 / WMA / AV3A）
    assert parse_mediainfo_json({"media": {"track": [{"@type": "Audio", "Format": "DTS XLL", "Channels": "8"}]}}).audio_encode == "DTS-HD MA 7.1"
    assert parse_mediainfo_json({"media": {"track": [{"@type": "Audio", "Format": "DTS XLL X", "Channels": "8"}]}}).audio_encode == "DTS-X 7.1"
    assert parse_mediainfo_json({"media": {"track": [{"@type": "Audio", "Format": "DTS XBR", "Channels": "6"}]}}).audio_encode == "DTS-HD HR 5.1"
    assert parse_mediainfo_json({"media": {"track": [{"@type": "Audio", "Format": "AC-4", "Format_Commercial_IfAny": "Dolby AC-4 with Dolby Atmos", "Channels": "6"}]}}).audio_encode == "AC4 5.1 Atmos"
    assert parse_mediainfo_json({"media": {"track": [{"@type": "Audio", "Format": "WMA", "Channels": "2"}]}}).audio_encode == "WMA 2.0"
    assert parse_mediainfo_json({"media": {"track": [{"@type": "Audio", "Format": "AV3A", "Channels": "6"}]}}).audio_encode == "AV3A 5.1"

    # 4. 视频编码扩展（XVID 大写、DIVX、RV40、WMV、AVS2、AVS3）与 XVID 二次解析幂等
    codec_cases = [
        ({"Format": "xvid", "CodecID": "xvid"}, "XVID"),
        ({"Format": "MPEG-4 Visual", "CodecID": "XVID"}, "XVID"),
        ({"Format": "MPEG-4 Visual", "CodecID": "DX50"}, "DIVX"),
        ({"Format": "RealVideo 4", "CodecID": "RV40"}, "RV40"),
        ({"Format": "WMV2", "CodecID": "WMV2"}, "WMV"),
        ({"Format": "AVS2"}, "AVS2"),
        ({"Format": "AVS3"}, "AVS3"),
    ]
    for track_extra, expected_codec in codec_cases:
        res = parse_mediainfo_json({"media": {"track": [{"@type": "Video", "Width": "1920", "Height": "1080", **track_extra}]}})
        assert res.video_encode == expected_codec
    assert MetaInfo("Movie.2005.DVDRip.XVID.avi").video_encode == "XVID"

    # 5. 视频轨 FrameRate="0" 不短路 general_track.FrameRate；高帧率 48/60/120 保留，24/25/30 返回 None
    r_fps_fallback = parse_mediainfo_json(
        {
            "media": {
                "track": [
                    {"@type": "General", "FrameRate": "59.940"},
                    {"@type": "Video", "Format": "HEVC", "Width": "1920", "Height": "1080", "FrameRate": "0"},
                ]
            }
        }
    )
    assert r_fps_fallback.fps == 60
    r_fps_48 = parse_mediainfo_json(
        {"media": {"track": [{"@type": "Video", "Format": "HEVC", "Width": "3840", "Height": "2160", "FrameRate": "47.952"}]}}
    )
    assert r_fps_48.fps == 48


def test_needs_mediainfo_probe_precision_and_zero_io_for_complete_sdr():
    """验证 1080p 齐全 SDR 与 4K 全齐 PT 在全参数模板下 0ms 零调用，同时不漏检 resource_term/H265/裸文件/占位编码。"""
    full_tpl = [
        "{{title}} - {{season_episode}} - {{videoFormat}}.{{edition}}.{{resource_term}}."
        "{{videoCodec}}.{{videoBit}}.{{audioCodec}}.{{fps}}{{fileExt}}"
    ]
    # 1. 1080p 齐全 SDR（H264 / x264）即使模板含 videoBit/fps/effect/edition/resource_term 必须返回 False
    assert needs_mediainfo_probe(
        MetaInfo("Interstellar.2014.1080p.BluRay.x264.DTS-HD.MA.5.1-BeiTai.mkv"),
        rename_formats=full_tpl,
    ) is False
    assert needs_mediainfo_probe(
        MetaInfo("Show.S01E01.1080p.WEB-DL.H264.AAC-ADWeb.mkv"),
        rename_formats=full_tpl,
    ) is False

    # 2. 4K 齐全标准 PT（含 10bit 与 HDR，仅缺常规 fps）在含 {{fps}} 模板下必须返回 False（0ms）
    assert needs_mediainfo_probe(
        MetaInfo("Oppenheimer.2023.2160p.UHD.BluRay.x265.10bit.HDR.TrueHD.7.1.Atmos-ADE.mkv"),
        rename_formats=full_tpl,
    ) is False

    # 3. 仅含 {{resource_term}} 的模板：4K 缺 effect 必须触发
    resource_term_tpl = ["{{title}} ({{year}})/{{title}} - {{resource_term}}{{fileExt}}"]
    assert needs_mediainfo_probe(
        MetaInfo("Dune.2024.2160p.WEB-DL.H265.10bit.DDP5.1-ADWeb.mkv"),
        rename_formats=resource_term_tpl,
    ) is True

    # 4. 1080p H265/HEVC/AV1/VP9 缺 effect/videoBit 时高概率触发（覆盖 1080p DoVi/HLG/10bit）
    effect_tpl = ["{{title}} - {{season_episode}} - {{effect}}{{fileExt}}"]
    for sample in (
        "Show.S01E01.1080p.WEB-DL.H265.DDP5.1-ADWeb.mkv",
        "Show.S01E01.1080p.WEB-DL.AV1.Opus-Group.mkv",
    ):
        assert needs_mediainfo_probe(MetaInfo(sample), rename_formats=effect_tpl) is True

    # 5. 无 pix 裸文件在仅含 {{effect}} / {{edition}} 模板下必须触发
    assert needs_mediainfo_probe(MetaInfo("流浪地球2.mkv"), rename_formats=effect_tpl) is True
    assert needs_mediainfo_probe(
        MetaInfo("流浪地球2.mkv"),
        rename_formats=["{{title}} - {{edition}}{{fileExt}}"],
    ) is True

    # 6. 占位编码（10-Bit / Hi10P / MP4）必须触发
    codec_tpl = ["{{title}} - {{season_episode}} - {{videoCodec}}{{fileExt}}"]
    for sample in (
        "[Yameii] Dandadan - 04 [CR WEB-DL 1080p] [10-Bit].mkv",
        "[VCB-Studio] Violet Evergarden [01][Hi10P_1080p].mkv",
        "[漫猫字幕组][死神 千年血战篇][27][1080P][MP4][简中].mp4",
    ):
        assert needs_mediainfo_probe(MetaInfo(sample), rename_formats=codec_tpl) is True


def test_placeholder_video_encode_replacement_and_dedupe_variants(tmp_path, monkeypatch):
    """验证 10-Bit / Hi10P / 8-bit / MP4 等占位编码的 L2 替换与 TemplateHelper.dedupe_video_codec_bit 去重。"""
    from app.helper.message import TemplateHelper

    # 1. dedupe_video_codec_bit 覆盖全部动漫位深写法，杜绝 10-Bit 10bit / Hi10P 10bit
    both_tpl = "{{title}} - {{videoCodec}} {{videoBit}}{{fileExt}}"
    for raw_vc, raw_vb, expected_vc in (
        ("10-Bit", "10bit", None),
        ("10-bit", "10bit", None),
        ("10_bit", "10bit", None),
        ("10bits", "10bit", None),
        ("Hi10P", "10bit", None),
        ("Hi10", "10bit", None),
        ("8-bit", "8bit", None),
        ("H265 10-Bit", "10bit", "H265"),
        ("H265_10_bit", "10bit", "H265"),
        ("HEVC 10bits", "10bit", "HEVC"),
        ("H264 Hi10P", "10bit", "H264"),
        ("H265 10bit", "10bit", "H265"),
    ):
        deduped = TemplateHelper.dedupe_video_codec_bit(
            both_tpl, {"videoCodec": raw_vc, "videoBit": raw_vb}
        )
        assert deduped.get("videoCodec") == expected_vc
        assert deduped["videoBit"] == raw_vb

    # 2. L2 替换 10-Bit / Hi10P 占位编码时按 MetaVideo 口径合并为 "H265 10bit"，替换 MP4（8bit）时不塞 8bit
    f_10bit = tmp_path / "ep1.mkv"
    f_10bit.write_bytes(b"1234")
    f_mp4 = tmp_path / "ep2.mp4"
    f_mp4.write_bytes(b"1234")

    monkeypatch.setattr(
        probe_mod,
        "probe_local_media",
        lambda p, timeout=3.0: (
            probe_mod.MediaInfoProbeResult(resource_pix="1080p", video_encode="H265", video_bit="10bit", audio_encode="AAC 2.0")
            if p.suffix == ".mkv"
            else probe_mod.MediaInfoProbeResult(resource_pix="1080p", video_encode="H264", video_bit=None, audio_encode="AAC 2.0")
        ),
    )

    tpl_codec_only = ["{{title}} - {{videoCodec}}{{fileExt}}"]
    meta_10bit = MetaInfo("[Yameii] Dandadan - 04 [CR WEB-DL 1080p] [10-Bit].mkv")
    assert meta_10bit.video_encode == "10-Bit"
    enrich_meta_from_mediainfo(
        meta_10bit,
        FileItem(storage="local", type="file", path=str(f_10bit), name=f_10bit.name, extension="mkv"),
        rename_formats=tpl_codec_only,
        enabled=True,
    )
    assert meta_10bit.video_encode == "H265 10bit"
    assert meta_10bit.video_bit == "10bit"

    meta_hi10p = MetaInfo("[VCB-Studio] Violet Evergarden [01][Hi10P_1080p].mkv")
    enrich_meta_from_mediainfo(
        meta_hi10p,
        FileItem(storage="local", type="file", path=str(f_10bit), name=f_10bit.name, extension="mkv"),
        rename_formats=tpl_codec_only,
        enabled=True,
    )
    assert meta_hi10p.video_encode == "H265 10bit"
    assert meta_hi10p.video_bit == "10bit"

    meta_mp4 = MetaInfo("[漫猫字幕组][死神 千年血战篇][27][1080P][MP4][简中].mp4")
    assert meta_mp4.video_encode == "MP4"
    enrich_meta_from_mediainfo(
        meta_mp4,
        FileItem(storage="local", type="file", path=str(f_mp4), name=f_mp4.name, extension="mp4"),
        rename_formats=tpl_codec_only,
        enabled=True,
    )
    assert meta_mp4.video_encode == "H264"
    assert meta_mp4.video_bit is None


def test_l1_cross_spec_guards_variant_locks_and_ad_team_filter():
    """验证 L1 跨规格冲突拦截、content_variant 跨季/混装包/枪版护栏与野生广告伪制作组过滤。"""
    # 1. EX20：1080p H264 文件 + 2160p H265 HDR DoVi 10bit 种子 → 拦截全部跨规格物理字段
    ex20 = MetaInfoPath(Path("/downloads/Show/Show.S01E01.1080p.H264.mkv"))
    h_uhd_web = SimpleNamespace(
        torrent_name="Show.S01.2024.2160p.NF.WEB-DL.H265.10bit.HDR.DoVi.DDP5.1.Atmos-ADWeb",
        torrent_description="",
    )
    enrich_meta_from_download_history(ex20, h_uhd_web)
    assert ex20.resource_pix == "1080p"
    assert ex20.video_encode == "H264"
    assert ex20.resource_effect is None
    assert ex20.video_bit is None
    assert ex20.audio_encode is None

    # 2. EX21：1080p BluRay 文件 + 2160p NF WEB-DL 种子 → 禁注 web_source='Netflix'
    ex21 = MetaInfoPath(Path("/downloads/Show/Show.S01E01.1080p.BluRay.mkv"))
    enrich_meta_from_download_history(ex21, h_uhd_web)
    assert ex21.resource_type == "BluRay"
    assert ex21.web_source is None
    assert ex21.resource_effect is None

    # 3. EX23 / EX24：1080p SDR 与 720p 文件 + 2160p UHD BluRay REMUX HDR10+ DoVi 种子 → 禁注 UHD 与 HDR/DoVi
    h_uhd_remux = SimpleNamespace(
        torrent_name="Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.10bit.HDR10+.DoVi.TrueHD.7.1.Atmos-WiKi",
        torrent_description="",
    )
    ex23 = MetaInfoPath(Path("/downloads/Movie/Movie.2024.1080p.SDR.mkv"))
    enrich_meta_from_download_history(ex23, h_uhd_remux)
    assert ex23.resource_type is None
    assert ex23.resource_effect == "SDR"
    assert ex23.video_encode is None

    ex24 = MetaInfoPath(Path("/downloads/Movie/Movie.2024.720p.mkv"))
    enrich_meta_from_download_history(ex24, h_uhd_remux)
    assert ex24.resource_type is None
    assert ex24.resource_effect is None
    assert ex24.video_bit is None

    # 4. AN11：720p 单集 + 1080p BDRIP HEVC 10bit FLAC 合集种子 → 禁注 BDRIP / 10bit / FLAC
    an11 = MetaInfoPath(Path("/downloads/Anime/Anime - 01 [720p].mkv"))
    h_bdrip = SimpleNamespace(
        torrent_name="[LoliHouse] Anime - 01-12 [BDRip 1080p HEVC-10bit FLAC]",
        torrent_description="",
    )
    enrich_meta_from_download_history(an11, h_bdrip)
    assert an11.resource_type is None
    assert an11.video_encode is None
    assert an11.video_bit is None
    assert an11.audio_encode is None

    # 5. content_variant 跨季校验：S01E01 vs S02E01.Plus 拒绝继承
    s1e1 = MetaInfoPath(Path("/downloads/Show/S01E01.mkv"))
    h_s2_plus = SimpleNamespace(
        torrent_name="Show.S02E01.Plus.2024.1080p.TX.WEB-DL.H265-ADWeb",
        torrent_description="某剧 第二季 第1集 加更",
    )
    enrich_meta_from_download_history(s1e1, h_s2_plus)
    assert s1e1.content_variant is None

    # 6. content_variant 整季/多集/混装包禁向单集继承
    for tor_name, tor_desc in (
        ("再见爱人4 全12期 含加更版/先导片 1080P WEB-DL", ""),
        ("Show.S01.2024.1080p.WEB-DL.H265-ADWeb", "某综艺 第一季 1-12期 + 纯享"),
        ("Show.S01E01-E12.2024.1080p.WEB-DL.H265-ADWeb", "某综艺 第一季 第1-12期 附先导片"),
    ):
        ep = MetaInfoPath(Path("/downloads/Variety/S01E05.mkv"))
        enrich_meta_from_download_history(ep, SimpleNamespace(torrent_name=tor_name, torrent_description=tor_desc))
        assert ep.content_variant is None, f"混装包误标正片：{tor_name} / {tor_desc}"

    # 7. 电影枪版 / 抢先源禁止注入 Preview
    movie_bare = MetaInfoPath(Path("/downloads/Film/Film.2024.mp4"))
    for cam_name in (
        "Film.2024.HDTC.抢先枪版.mp4",
        "Film.2024.TS.枪版.mp4",
    ):
        m = MetaInfoPath(Path("/downloads/Film/Film.2024.mp4"))
        enrich_meta_from_download_history(m, SimpleNamespace(torrent_name=cam_name, torrent_description=""))
        assert m.content_variant is None
    assert movie_bare.content_variant is None

    # 8. 野生 BT 域名广告站伪制作组过滤
    for ad_torrent in (
        "[BT之家btbtt12.com][周处除三害][HD-MP4/3.2G][国语中字][1080P].mp4",
        "[电影天堂dytt8.net][流浪地球2][1080P].mp4",
        "[动漫花园] Frieren - 01 [1080p].mkv",
        "[蜜柑计划] Frieren - 01 [1080p].mkv",
        "[阳光电影] Film.2024.1080p.mkv",
        "[飘花电影] Film.2024.1080p.mkv",
    ):
        m = MetaInfoPath(Path("/downloads/Test/Test.2024.mkv"))
        enrich_meta_from_download_history(m, SimpleNamespace(torrent_name=ad_torrent, torrent_description=""))
        assert m.resource_team is None, f"未过滤广告伪制作组：{ad_torrent} -> {m.resource_team}"


def test_l1_same_spec_half_tag_upgrades():
    """验证 L1 在无跨规格冲突前提下安全执行半标升级：4k/HDR/DDP/TrueHD/WEB/BluRay/同官组/E00 Pilot->Preview。"""
    from app.helper.message import TemplateContextBuilder

    # 1. 4k -> 2160p, HDR -> HDR DoVi, DDP -> DDP 5.1 Atmos, WEB -> WEB-DL, 同官组 ADWeb -> Nest@ADWeb
    half_ep = MetaInfoPath(Path("/downloads/Show/Show.S01E02.HDR.WEB.DDP-ADWeb.mkv"))
    half_ep.resource_pix = "4k"
    assert half_ep.resource_effect == "HDR"
    assert half_ep.resource_type == "WEB"
    assert half_ep.audio_encode == "DDP"
    assert half_ep.resource_team == "ADWeb"

    h_full = SimpleNamespace(
        torrent_name="Show.S01.2024.2160p.NF.WEB-DL.H265.10bit.HDR.DoVi.DDP5.1.Atmos-Nest@ADWeb",
        torrent_description="",
    )
    enrich_meta_from_download_history(half_ep, h_full)
    assert half_ep.resource_pix == "2160p"
    assert half_ep.resource_effect == "HDR DoVi"
    assert half_ep.resource_type == "WEB-DL"
    assert half_ep.audio_encode == "DDP 5.1 Atmos"
    assert half_ep.resource_team == "ADWeb"
    ctx = TemplateContextBuilder().build(meta=half_ep)
    assert ctx["releaseGroup"] == "Nest@ADWeb"

    # 2. 2160p BluRay + TrueHD -> UHD BluRay REMUX + TrueHD 7.1 Atmos + HDR10+ DoVi
    bd_4k = MetaInfoPath(Path("/downloads/Movie/Movie.2024.2160p.BluRay.HDR.TrueHD.mkv"))
    h_uhd_remux = SimpleNamespace(
        torrent_name="Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.10bit.HDR10+.DoVi.TrueHD.7.1.Atmos-WiKi",
        torrent_description="",
    )
    enrich_meta_from_download_history(bd_4k, h_uhd_remux)
    assert bd_4k.resource_type == "UHD BluRay REMUX"
    assert bd_4k.resource_effect == "HDR10+ DoVi"
    assert bd_4k.audio_encode == "TrueHD 7.1 Atmos"

    # 1080p BluRay 严禁升级为 UHD BluRay REMUX
    bd_1080 = MetaInfoPath(Path("/downloads/Movie/Movie.2024.1080p.BluRay.mkv"))
    enrich_meta_from_download_history(bd_1080, h_uhd_remux)
    assert bd_1080.resource_type == "BluRay"

    # 3. 裸 E00 兜底 Pilot 可升级为同集显式 Preview；文件显式写 Pilot/先导片 则绝不覆盖
    e00_bare = MetaInfoPath(Path("/downloads/Show/Show.S2026E00.mkv"))
    assert e00_bare.content_variant == "Pilot"
    h_e00_preview = SimpleNamespace(
        torrent_name="Show.S2026E00.Preview.1080p.WEB-DL.H265-ADWeb",
        torrent_description="",
    )
    enrich_meta_from_download_history(e00_bare, h_e00_preview)
    assert e00_bare.content_variant == "Preview"

    e00_explicit = MetaInfoPath(Path("/downloads/Show/Show.S2026E00.先导片.mkv"))
    assert e00_explicit.content_variant == "Pilot"
    enrich_meta_from_download_history(e00_explicit, h_e00_preview)
    assert e00_explicit.content_variant == "Pilot"


def test_l2_bluray_bdmv_dir_empty_storage_iso_exclusion_and_webm(tmp_path, monkeypatch):
    """验证本地蓝光 BDMV 目录探测（前 3 大 m2ts 顺延）、空 storage 归一化 local、排除 .iso、放行 .webm。"""
    tpl = ["{{title}} - {{resourceType}}.{{videoFormat}}.{{videoCodec}}.{{audioCodec}}{{fileExt}}"]

    # 1. 空 storage 归一化为 local + .iso 排除 + .webm 放行
    iso_file = tmp_path / "Movie.2024.iso"
    iso_file.write_bytes(b"iso-content")
    webm_file = tmp_path / "Clip.2024.webm"
    webm_file.write_bytes(b"webm-content")

    probed_paths = []
    monkeypatch.setattr(
        probe_mod,
        "probe_local_media",
        lambda p, timeout=3.0: probed_paths.append(p)
        or probe_mod.MediaInfoProbeResult(resource_pix="1080p", video_encode="VP9", video_bit="10bit", audio_encode="Opus 2.0"),
    )

    meta_iso = MetaInfo("Movie.2024.iso")
    assert enrich_meta_from_mediainfo(
        meta_iso,
        FileItem(storage="", type="file", path=str(iso_file), name=iso_file.name, extension="iso"),
        rename_formats=tpl,
        enabled=True,
    ) == []
    assert probed_paths == []

    meta_webm = MetaInfo("Clip.2024.webm")
    filled_webm = enrich_meta_from_mediainfo(
        meta_webm,
        FileItem(storage="", type="file", path=str(webm_file), name=webm_file.name, extension="webm"),
        rename_formats=tpl,
        enabled=True,
    )
    assert set(filled_webm) >= {"resource_pix", "video_encode", "video_bit", "audio_encode"}
    assert meta_webm.video_encode == "VP9 10bit"
    assert meta_webm.audio_encode == "Opus 2.0"
    assert probed_paths == [webm_file]

    # 2. 本地 BDMV 原盘目录（大小写不敏感 bdmv/stream + 4 个 .m2ts，最大流损坏时自动顺延第 2 大）
    bd_dir = tmp_path / "Avatar (2009)"
    stream_dir = bd_dir / "bdmv" / "stream"
    stream_dir.mkdir(parents=True)
    m_small = stream_dir / "00001.m2ts"
    m_mid = stream_dir / "00002.M2TS"
    m_main = stream_dir / "00003.m2ts"
    m_corrupt_largest = stream_dir / "00004.m2ts"
    m_small.write_bytes(b"x" * 100)
    m_mid.write_bytes(b"x" * 500)
    m_main.write_bytes(b"x" * 2000)
    m_corrupt_largest.write_bytes(b"x" * 3000)

    bd_probe_calls = []

    def fake_bd_probe(p, timeout=3.0):
        bd_probe_calls.append(p.name)
        if p.name == m_corrupt_largest.name:
            return probe_mod.MediaInfoProbeResult()
        return probe_mod.MediaInfoProbeResult(
            resource_pix="2160p",
            video_encode="H265",
            video_bit="10bit",
            audio_encode="TrueHD 7.1 Atmos",
            resource_effect="HDR DoVi",
        )

    monkeypatch.setattr(probe_mod, "probe_local_media", fake_bd_probe)

    meta_bd = MetaInfo("Avatar (2009)")
    filled_bd = enrich_meta_from_mediainfo(
        meta_bd,
        FileItem(storage="local", type="dir", path=str(bd_dir), name=bd_dir.name),
        is_bluray_dir=True,
        rename_formats=tpl,
        enabled=True,
    )
    assert "resource_type" in filled_bd
    assert meta_bd.resource_type == "BluRay"
    assert meta_bd.resource_pix == "2160p"
    assert meta_bd.video_encode == "H265 10bit"
    assert meta_bd.audio_encode == "TrueHD 7.1 Atmos"
    assert meta_bd.resource_effect == "HDR DoVi"
    # 仅探测最大（失败）与次大（成功即停），不扫描更小文件
    assert bd_probe_calls == ["00004.m2ts", "00003.m2ts"]

    # 模板仅引用 resourceType 时，BDMV 仅 0ms 补 BluRay，不调用 probe_local_media
    bd_probe_calls.clear()
    meta_bd_fast = MetaInfo("Avatar (2009)")
    filled_fast = enrich_meta_from_mediainfo(
        meta_bd_fast,
        FileItem(storage="local", type="dir", path=str(bd_dir), name=bd_dir.name),
        is_bluray_dir=True,
        rename_formats=["{{title}} - {{resourceType}}"],
        enabled=True,
    )
    assert filled_fast == ["resource_type"]
    assert meta_bd_fast.resource_type == "BluRay"
    assert bd_probe_calls == []


def test_sync_companion_tech_meta_overrides_physical_and_preserves_release():
    """验证 sync_companion_tech_meta 权威覆盖伴随字幕冲突物理字段，同时发行/变体仅补空位且兼容 copy_missing_tech_meta。"""
    main_meta = MetaInfo("Interstellar.2014.mkv")
    main_meta.resource_pix = "2160p"
    main_meta.video_encode = "H265 10bit"
    main_meta.video_bit = "10bit"
    main_meta.audio_encode = "TrueHD 7.1 Atmos"
    main_meta.resource_effect = "HDR DoVi"
    main_meta.fps = 60
    main_meta.resource_type = "WEB-DL"
    main_meta.resource_team = "ADWeb"
    main_meta.content_variant = "Plus"

    # 1. override_physical=True：冲突物理字段被主视频权威覆盖，已有发行字段 BluRay 保持不覆写
    sub_conflict = MetaInfo("Interstellar.2014.1080p.BluRay.AVC.AAC.chs.srt")
    updated = sync_companion_tech_meta(sub_conflict, main_meta, override_physical=True)
    assert set(updated) >= {"resource_pix", "video_encode", "video_bit", "audio_encode", "resource_effect", "fps", "resource_team", "content_variant"}
    assert sub_conflict.resource_pix == "2160p"
    assert sub_conflict.video_encode == "H265 10bit"
    assert sub_conflict.video_bit == "10bit"
    assert sub_conflict.audio_encode == "TrueHD 7.1 Atmos"
    assert sub_conflict.resource_effect == "HDR DoVi"
    assert sub_conflict.fps == 60
    assert sub_conflict.resource_type == "BluRay"  # 发行字段仅补空位
    assert sub_conflict.resource_team == "ADWeb"
    assert sub_conflict.content_variant == "Plus"

    # 2. 编码族切换且主视频为 8bit（video_bit=None）时，清理伴随字幕残留旧 10bit
    main_h264 = MetaInfo("Show.S01E01.1080p.H264.mkv")
    sub_hevc10 = MetaInfo("Show.S01E01.1080p.HEVC.10bit.ass")
    sync_companion_tech_meta(sub_hevc10, main_h264, override_physical=True)
    assert sub_hevc10.video_encode == "H264"
    assert sub_hevc10.video_bit is None

    # 3. copy_missing_tech_meta 兼容导出仍仅补空位不覆盖
    sub_compat = MetaInfo("Interstellar.2014.1080p.BluRay.AVC.chs.srt")
    copy_missing_tech_meta(sub_compat, main_meta)
    assert sub_compat.resource_pix == "1080p"
    assert sub_compat.video_encode == "AVC"
    assert sub_compat.audio_encode == "TrueHD 7.1 Atmos"


@pytest.mark.skipif(
    not shutil.which("ffmpeg") or not shutil.which("mediainfo"),
    reason="需要本地 ffmpeg 与 mediainfo 执行真实 WebM 与 BDMV .m2ts 探测验证",
)
def test_real_ffmpeg_webm_and_bdmv_m2ts_probe(tmp_path):
    """用真实 ffmpeg + mediainfo 校验 WebM（VP9+Opus）与本地 BDMV 目录（.m2ts）端到端探测。"""
    def run_ff(args):
        p = subprocess.run(["ffmpeg", "-hide_banner", "-loglevel", "error", *args], capture_output=True, text=True, check=False)
        assert p.returncode == 0, p.stderr

    # 1. 真实 .webm 文件（VP9 + Opus）经 enrich_meta_from_mediainfo 放行并补齐
    f_webm = tmp_path / "Sample.2024.webm"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=24:d=0.1",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "0.1",
        "-c:v", "libvpx-vp9", "-c:a", "libopus", "-y", str(f_webm),
    ])
    meta_webm = MetaInfo("Sample.2024.webm")
    filled_webm = enrich_meta_from_mediainfo(
        meta_webm,
        FileItem(storage="local", type="file", path=str(f_webm), name=f_webm.name, extension="webm"),
        rename_formats=["{{title}} - {{videoFormat}}.{{videoCodec}}.{{audioCodec}}{{fileExt}}"],
        enabled=True,
    )
    assert set(filled_webm) >= {"resource_pix", "video_encode", "audio_encode"}
    assert meta_webm.resource_pix == "1080p"
    assert meta_webm.video_encode == "VP9"
    assert meta_webm.audio_encode == "Opus 2.0"

    # 2. 真实本地 BDMV/STREAM/00000.m2ts 目录端到端补齐
    bd_root = tmp_path / "RealDisc (2024)"
    stream_dir = bd_root / "BDMV" / "STREAM"
    stream_dir.mkdir(parents=True)
    m2ts = stream_dir / "00000.m2ts"
    run_ff([
        "-f", "lavfi", "-i", "color=c=black:s=1920x1080:r=24000/1001:d=0.15",
        "-f", "lavfi", "-i", "anullsrc=r=48000:cl=5.1", "-t", "0.15",
        "-c:v", "libx265", "-pix_fmt", "yuv420p10le",
        "-c:a", "ac3", "-f", "mpegts", "-y", str(m2ts),
    ])
    meta_bd = MetaInfo("RealDisc (2024)")
    filled_bd = enrich_meta_from_mediainfo(
        meta_bd,
        FileItem(storage="local", type="dir", path=str(bd_root), name=bd_root.name),
        is_bluray_dir=True,
        rename_formats=["{{title}} - {{resourceType}}.{{videoFormat}}.{{videoCodec}}.{{audioCodec}}"],
        enabled=True,
    )
    assert "resource_type" in filled_bd
    assert meta_bd.resource_type == "BluRay"
    assert meta_bd.resource_pix == "1080p"
    assert meta_bd.video_encode == "H265 10bit"
    assert meta_bd.video_bit == "10bit"
    assert meta_bd.audio_encode == "AC3 5.1"

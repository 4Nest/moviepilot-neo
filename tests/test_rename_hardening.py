"""整理重命名链路、路径安全/智能截断、变体覆写保护、模板渲染与伴随字幕联动清理回归测试。"""

from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

import pytest

from app.chain.transfer import SUBTITLE_STEM_TAGS, TransferChain
from app.core.config import Settings, settings
from app.core.context import MediaInfo
from app.core.meta import MetaBase
from app.core.meta import variant as variant_module
from app.core.metainfo import MetaInfo, MetaInfoPath, clear_rust_parse_options_cache
from app.helper.message import TemplateContextBuilder, TemplateHelper
from app.modules.filemanager import FileManagerModule
from app.modules.filemanager.storages.local import LocalStorage
from app.modules.filemanager.transhandler import TransHandler
from app.schemas import FileItem, TransferDirectoryConf, TransferTask
from app.schemas.types import MediaType
from app.utils.system import SystemUtils

MOVIE_STD_FMT = Settings.model_fields["MOVIE_RENAME_FORMAT"].default
TV_STD_FMT = Settings.model_fields["TV_RENAME_FORMAT"].default
TV_COLLECTOR_FMT = (
    "{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}"
    "/Season {{(season|string).zfill(2)}}"
    "/{{title}} - {{season_episode}}{% if videoFormat %} - [{{videoFormat}}]{% endif %}"
    "{% if variant %} [{{variant}}]{% endif %}"
    "{% if webSource %}.{{webSource}}{% endif %}"
    "{% if resourceType %}.{{resourceType|replace(' ', '.')}}{% endif %}"
    "{% if videoCodec %}.{{videoCodec|replace(' ', '.')}}{% endif %}"
    "{% if videoBit %}.{{videoBit}}{% endif %}"
    "{% if effect %}.{{effect|replace(' ', '.')}}{% endif %}"
    "{% if audioCodec %}.{{audioCodec|replace(' ', '.')}}{% endif %}"
    "{% if customization %}.{{customization}}{% endif %}"
    "{% if releaseGroup %}-{{releaseGroup}}{% endif %}"
    "{% if part %}-{{part}}{% endif %}{{fileExt}}"
)


def _local_item(path: Path) -> FileItem:
    """根据本地路径构造 FileItem。"""
    return FileItem(
        storage="local",
        path=path.as_posix(),
        type="file",
        name=path.name,
        basename=path.stem,
        extension=path.suffix.lstrip("."),
        size=path.stat().st_size if path.exists() else 0,
    )


# ---------------------------------------------------------------------------
# 1. [P0] 单字母+冒号合法片名不崩溃 & 真实盘符拦截 & 控制字符/尾点清洗
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("is_windows", [False, True])
@pytest.mark.parametrize(
    "title,year,tmdbid",
    [
        ("L: Change the World", "2008", 14174),
        ("C: The Money of Soul and Possibility Control", "2011", 37412),
        ("V: The Final Battle", "1984", 18423),
    ],
)
def test_single_letter_colon_titles_do_not_crash_on_posix_or_windows(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    is_windows: bool,
    title: str,
    year: str,
    tmdbid: int,
) -> None:
    """L:/C:/V: 开头合法片名在 Linux/macOS 与 Windows 下均正常渲染，不触发盘符误杀。"""
    monkeypatch.setattr(SystemUtils, "is_windows", lambda: is_windows)
    meta = MetaInfo(f"{title}.{year}.1080p.BluRay.mkv")
    media = MediaInfo(type=MediaType.MOVIE, title=title, year=year, tmdb_id=tmdbid)

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        dest = TransHandler.get_rename_path(
            template_string=MOVIE_STD_FMT,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".mkv"
            ),
            path=tmp_path,
        )

    assert dest.is_relative_to(tmp_path)
    expected_prefix = title.replace(":", "：") if is_windows else title
    assert dest.parent.name.startswith(expected_prefix)
    assert dest.name.startswith(expected_prefix)
    assert dest.suffix == ".mkv"
    if not is_windows:
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(b"ok")
        assert dest.is_file()


def test_real_drive_prefixes_still_blocked_and_control_chars_trimmed(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """真实裸盘符段与盘符穿越仍抛 ValueError；控制字符、首尾空格与目录尾点被规范清洗。"""
    monkeypatch.setattr(SystemUtils, "is_windows", lambda: False)
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        for bad_tpl in (
            "C:/Windows/movie.mkv",
            r"D:\System32\movie.mkv",
            "subdir/E:/movie.mkv",
            "C:../escape/movie.mkv",
        ):
            with pytest.raises(ValueError, match="盘符"):
                TransHandler.get_rename_path(
                    template_string=bad_tpl,
                    rename_dict={},
                    path=tmp_path,
                )

        # Windows 模式下首段盘符相对路径也必须拦截
        monkeypatch.setattr(SystemUtils, "is_windows", lambda: True)
        with pytest.raises(ValueError, match="盘符"):
            TransHandler.get_rename_path(
                template_string="C:relative.mkv",
                rename_dict={},
                path=tmp_path,
            )

        # 控制字符（\t/\n/\r/\x00）与首尾空格及目录危险尾点被清洗
        monkeypatch.setattr(SystemUtils, "is_windows", lambda: False)
        media = MediaInfo(type=MediaType.MOVIE, title="  Dr.\tHouse\nSpecial...  ")
        ctx = TemplateContextBuilder().build(mediainfo=media, file_extension=".mkv")
        assert "\t" not in ctx["title"]
        assert "\n" not in ctx["title"]
        assert ctx["title"] == "Dr. House Special..."

        dest = TransHandler.get_rename_path(
            template_string="{{title}}/  {{title}}  .mkv",
            rename_dict=ctx,
            path=tmp_path,
        )
        assert not dest.parent.name.endswith(".")
        assert not dest.parent.name.startswith(" ")
        assert dest.parent.name == "Dr. House Special"
        assert dest.name == "Dr. House Special.mkv"


# ---------------------------------------------------------------------------
# 2. [P0] variant & customization 路径分隔符与 '..' 注入清洗
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "raw_variant,raw_custom",
    [
        ("../evil", "../escape"),
        ("加更/特别版", "DIY/特别版"),
        (r"加更\特别版", r"foo\..\bar"),
        ("..", ".."),
    ],
)
def test_variant_and_customization_sanitize_separators_and_traversal(
    tmp_path: Path,
    raw_variant: str,
    raw_custom: str,
) -> None:
    """variant / customization 含 '/'、'\\' 或 '..' 必须被清洗，严禁拆出子目录或绕过穿越拦截。"""
    meta = MetaInfo("现在就出发.S04E01.2026.2160p.WEB-DL-ADWeb.mkv")
    meta.content_variant = raw_variant
    meta.customization = raw_custom
    media = MediaInfo(type=MediaType.TV, title="现在就出发", year="2023", tmdb_id=231001)

    ctx = TemplateContextBuilder().build(meta=meta, mediainfo=media, file_extension=".mkv")
    for key in ("variant", "customization"):
        val = ctx.get(key)
        assert val is not None
        assert "/" not in val
        assert "\\" not in val
        assert ".." not in val

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        # 1. 经过 TemplateContextBuilder 正常链路
        dest_from_ctx = TransHandler.get_rename_path(
            template_string=TV_COLLECTOR_FMT,
            rename_dict=ctx,
            path=tmp_path,
        )
        # 2. 绕过 TemplateContextBuilder 直接往 get_rename_path 注入脏字段
        dirty_dict = dict(ctx)
        dirty_dict["variant"] = raw_variant
        dirty_dict["customization"] = raw_custom
        dest_from_dirty = TransHandler.get_rename_path(
            template_string=TV_COLLECTOR_FMT,
            rename_dict=dirty_dict,
            path=tmp_path,
        )

    for dest in (dest_from_ctx, dest_from_dirty):
        rel = dest.relative_to(tmp_path)
        assert len(rel.parts) == 3, f"不得拆分出额外子目录层：{rel}"
        assert rel.parts[1] == "Season 04"
        assert ".." not in rel.parts[2]
        assert dest.resolve(strict=False).is_relative_to(tmp_path.resolve(strict=False))


def test_traversal_segments_with_spaces_still_blocked(tmp_path: Path) -> None:
    """模板或事件直接引入 '..'（含首尾空格）仍必须抛出 ValueError。"""
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        for payload in ("../../escape/movie.mkv", "Season 01/ .. /evil.mkv"):
            with pytest.raises(ValueError, match=r"\.\."):
                TransHandler.get_rename_path(
                    template_string=payload,
                    rename_dict={},
                    path=tmp_path,
                )


# ---------------------------------------------------------------------------
# 3. [P0] 超长片名（>240B）智能保尾截断 + 伴随字幕主干 100% 对齐
# ---------------------------------------------------------------------------


def test_ultra_long_title_preserves_tmdb_episode_variant_and_coexists_in_latest(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """90 汉字超长片名在 latest 下连续入库 S01E01 / S01E02 / S01E01 [Plus] / Part1 必须保尾共存。"""
    monkeypatch.setattr(settings, "TV_RENAME_FORMAT", TV_STD_FMT)
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: ())
    clear_rust_parse_options_cache()

    long_title = "超长剧集测试标题名称" * 9  # 90 汉字 = 270 UTF-8 字节
    media = MediaInfo(type=MediaType.TV, title=long_title, year="2026", tmdb_id=888999)
    storage = LocalStorage()
    handler = TransHandler()
    src_dir = tmp_path / "downloads"
    lib_dir = tmp_path / "library"
    src_dir.mkdir()
    lib_dir.mkdir()

    samples = [
        ("Show.S01E01.2026.2160p.WEB-DL-ADWeb.mkv", 1, None, None),
        ("Show.S01E02.2026.2160p.WEB-DL-ADWeb.mkv", 2, None, None),
        ("Show.S01E01.Plus.2026.2160p.WEB-DL-ADWeb.mkv", 1, "Plus", None),
        ("Show.S01E01.Plus.2026.2160p.WEB-DL-ADWeb.Part1.mkv", 1, "Plus", "Part1"),
    ]
    transferred_paths: list[Path] = []

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        for fname, ep, expected_var, expected_part in samples:
            src_file = src_dir / fname
            src_file.write_bytes(f"payload-{fname}".encode())
            meta = MetaInfo(fname)
            assert meta.begin_episode == ep
            assert meta.content_variant == expected_var
            if expected_part:
                meta.part = expected_part
            res = handler.transfer_media(
                fileitem=_local_item(src_file),
                in_meta=meta,
                mediainfo=media,
                target_storage="local",
                target_path=lib_dir,
                transfer_type="copy",
                overwrite_mode="latest",
                source_oper=storage,
                target_oper=storage,
            )
            assert res.success is True, res.message
            assert res.target_item is not None
            dest = Path(res.target_item.path)
            assert dest.is_file()
            assert len(dest.name.encode("utf-8")) <= 240
            assert len(dest.parent.parent.name.encode("utf-8")) <= 240
            assert dest.parent.parent.name.endswith("(2026) {tmdb-888999}")
            transferred_paths.append(dest)

    # 4 个文件必须全部独立共存且可正确反解析
    assert len({p.as_posix() for p in transferred_paths}) == 4
    for p in transferred_paths:
        assert p.is_file()

    assert "S01E01" in transferred_paths[0].name
    assert "2160p" in transferred_paths[0].name
    assert "S01E02" in transferred_paths[1].name
    assert "[Plus]" in transferred_paths[2].name
    assert "[Plus]-Part1" in transferred_paths[3].name

    reparsed_ep1 = MetaInfoPath(transferred_paths[0])
    reparsed_ep2 = MetaInfoPath(transferred_paths[1])
    reparsed_plus = MetaInfoPath(transferred_paths[2])
    assert str(reparsed_ep1.tmdbid) == "888999"
    assert reparsed_ep1.begin_episode == 1
    assert reparsed_ep2.begin_episode == 2
    assert reparsed_plus.content_variant == "Plus"


def test_near_240b_video_and_compound_subtitle_share_exact_stem(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """临界 232B 主视频与 .default.chi.zh-cn.ass 伴随字幕必须共享严格一致的 stem。"""
    monkeypatch.setattr(settings, "TV_RENAME_FORMAT", TV_COLLECTOR_FMT)
    monkeypatch.setattr(settings, "DEFAULT_SUB", "zh-cn")

    # 构造未截断主视频文件名约 232B（加上 .default.chi.zh-cn.ass 会超过 240B）
    long_title = "测" * 52  # 156B，拼上 S01E01 与 collector 规格后约 232B
    media = MediaInfo(type=MediaType.TV, title=long_title, year="2026", tmdb_id=71546)
    storage = LocalStorage()
    handler = TransHandler()
    src_dir = tmp_path / "downloads"
    lib_dir = tmp_path / "library"
    src_dir.mkdir()
    lib_dir.mkdir()

    raw_base = "Show.S01E01.2026.2160p.MGTV.WEB-DL.H265.10bit.DDP.5.1-BiVerse@ADWeb"
    video_src = src_dir / f"{raw_base}.mkv"
    sub_src = src_dir / f"{raw_base}.zh-cn.ass"
    video_src.write_bytes(b"video-data")
    sub_src.write_bytes(b"subtitle-data")

    meta = MetaInfo(video_src.name)
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        v_res = handler.transfer_media(
            fileitem=_local_item(video_src),
            in_meta=meta,
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            overwrite_mode="latest",
            source_oper=storage,
            target_oper=storage,
        )
        s_res = handler.transfer_media(
            fileitem=_local_item(sub_src),
            in_meta=meta,
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            overwrite_mode="latest",
            source_oper=storage,
            target_oper=storage,
        )

    assert v_res.success is True and v_res.target_item is not None
    assert s_res.success is True and s_res.target_item is not None
    v_path = Path(v_res.target_item.path)
    s_path = Path(s_res.target_item.path)
    assert len(v_path.name.encode("utf-8")) <= 240
    assert len(s_path.name.encode("utf-8")) <= 240
    assert s_path.name == f"{v_path.stem}.default.chi.zh-cn.ass"
    assert v_path.name.endswith("-BiVerse@ADWeb.mkv")


def test_ultra_long_movie_preserves_year_tmdb_resolution_and_part(tmp_path: Path) -> None:
    """超长电影片名截断时保留目录 (year) {tmdb-ID} 与文件名版本/分卷尾缀。"""
    long_title = "超长电影片名测试" * 12  # 96 汉字 = 288B
    media = MediaInfo(type=MediaType.MOVIE, title=long_title, year="2025", tmdb_id=535167)
    meta = MetaInfo("Long.Movie.2025.2160p.BluRay.Part1.mkv")
    meta.part = "Part1"

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        dest = TransHandler.get_rename_path(
            template_string=MOVIE_STD_FMT,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".mkv"
            ),
            path=tmp_path,
        )

    assert len(dest.parent.name.encode("utf-8")) <= 240
    assert len(dest.name.encode("utf-8")) <= 240
    assert dest.parent.name.endswith("(2025) {tmdb-535167}")
    assert dest.name.endswith("(2025) {tmdb-535167} - 2160p-Part1.mkv")


# ---------------------------------------------------------------------------
# 4. [P0] 中文自定义变体 _resolve_content_variant 不二次匹配塌缩
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("rust_enabled", [False, True])
def test_custom_chinese_variant_does_not_collapse_into_builtin_extra_or_plus(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    rust_enabled: bool,
) -> None:
    """自定义变体 '未播花絮 => 未播' 在 latest 洗版时仅删旧 [未播]，绝不塌缩为 extra 误删 [Extra]。"""
    monkeypatch.setattr(settings, "RUST_ACCEL", rust_enabled)
    monkeypatch.setattr(settings, "TV_RENAME_FORMAT", TV_STD_FMT)
    monkeypatch.setattr(
        variant_module,
        "_content_variant_provider",
        lambda: ["未播花絮 => 未播", "特别加更 => 加更"],
    )
    clear_rust_parse_options_cache()

    assert TransHandler._resolve_content_variant("未播") == "未播"
    assert TransHandler._resolve_content_variant("加更") == "加更"

    src_dir = tmp_path / "downloads"
    lib_dir = tmp_path / "library"
    season_dir = lib_dir / "现在就出发 (2023) {tmdb-231001}" / "Season 04"
    src_dir.mkdir()
    season_dir.mkdir(parents=True)

    old_unbroadcast = season_dir / "现在就出发 - S04E01 - 1080p [未播].mkv"
    existing_extra = season_dir / "现在就出发 - S04E01 - 1080p [Extra].mkv"
    old_unbroadcast.write_bytes(b"old-unbroadcast")
    existing_extra.write_bytes(b"keep-extra")

    new_src = src_dir / "现在就出发.未播花絮.S04E01.2026.2160p.WEB-DL-ADWeb.mkv"
    new_src.write_bytes(b"new-4k-unbroadcast")

    storage = LocalStorage()
    media = MediaInfo(type=MediaType.TV, title="现在就出发", year="2023", tmdb_id=231001)
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        res = TransHandler().transfer_media(
            fileitem=_local_item(new_src),
            in_meta=MetaInfo(new_src.name),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            overwrite_mode="latest",
            source_oper=storage,
            target_oper=storage,
        )

    assert res.success is True
    assert not old_unbroadcast.exists()
    assert existing_extra.exists()
    assert existing_extra.read_bytes() == b"keep-extra"
    assert (season_dir / "现在就出发 - S04E01 - 2160p [未播].mkv").is_file()


# ---------------------------------------------------------------------------
# 5. [P0] 正片撞同名已有衍生文件双向覆写保护
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("overwrite_mode", ["always", "latest", "size"])
@pytest.mark.parametrize(
    "existing_rel,expected_target_label",
    [
        ("奔跑吧 (2014)/Season 14/奔跑吧 - S14E01 - Plus.mkv", "Plus"),
        ("奔跑吧 (2014)/Season 14/奔跑吧 - S14E01 - 2160p [Plus].mkv", "Plus"),
        ("奔跑吧 (2014)/Season 14/奔跑吧 - S14E01 - Pure.mkv", "Pure"),
        ("奔跑吧 (2014)/Season 14/奔跑吧 - S14E01 - 2160p [Pilot].mkv", "Pilot"),
        ("歌手 (2024)/Season 06/歌手 - S06E00 - Pilot.mkv", "Pilot"),
    ],
)
def test_main_episode_collision_with_existing_variant_is_blocked_bidirectionally(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    overwrite_mode: str,
    existing_rel: str,
    expected_target_label: str,
) -> None:
    """正片（source_variant=''）撞上同名已有衍生文件时必须双向阻断误覆写，且回调识别为策略跳过。"""
    storage = LocalStorage()
    src_dir = tmp_path / "src"
    lib_dir = tmp_path / "lib"
    src_dir.mkdir()
    lib_dir.mkdir()

    src_file = src_dir / "奔跑吧.Keep.Running.S14E01.2026.2160p.WEB-DL-ADWeb.mkv"
    src_file.write_bytes(b"new-main-episode-larger-payload")
    existing_target = lib_dir / existing_rel
    existing_target.parent.mkdir(parents=True, exist_ok=True)
    existing_target.write_bytes(b"existing-variant-data")

    handler = TransHandler()
    monkeypatch.setattr(
        handler,
        "get_rename_path",
        staticmethod(lambda *_args, **_kwargs: existing_target),
    )

    in_meta = MetaInfo(src_file.name)
    assert in_meta.content_variant is None
    media = MediaInfo(type=MediaType.TV, title="奔跑吧", year="2014", tmdb_id=66778)
    result = handler.transfer_media(
        fileitem=_local_item(src_file),
        in_meta=in_meta,
        mediainfo=media,
        target_storage="local",
        target_path=lib_dir,
        transfer_type="copy",
        overwrite_mode=overwrite_mode,
        source_oper=storage,
        target_oper=storage,
        need_notify=True,
    )

    assert result.success is False
    assert result.need_notify is False
    assert "{{variant}}" in (result.message or "")
    assert "正片" in (result.message or "")
    assert expected_target_label in (result.message or "")
    assert "已跳过以避免误覆盖" in (result.message or "")
    assert existing_target.read_bytes() == b"existing-variant-data"

    # 验证 TransferChain 回调将其视为 is_intentional_skip，不发 TransferFailed 也不发失败通知
    chain = object.__new__(TransferChain)
    chain._media_exts = [".mkv"]
    chain._subtitle_exts = [".srt"]
    chain._audio_exts = [".flac"]
    chain._success_target_files = {}
    chain.eventmanager = MagicMock()
    chain.post_message = MagicMock()
    chain.jobview = SimpleNamespace(
        fail_task=lambda _t: None,
        finish_task=lambda _t: None,
        claim_job_finish=lambda _t: None,
    )
    chain._clear_transient_retry = lambda _f: None
    chain._pop_pending_dest_cleanup = lambda _f: None
    chain.is_transient_transfer_error = lambda message=None: False
    task = TransferTask(
        fileitem=_local_item(src_file),
        meta=in_meta,
        mediainfo=media,
        manual=False,
        background=False,
    )
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(add_fail=lambda **_kw: SimpleNamespace(id=1)),
    ):
        chain._TransferChain__default_callback(task, result)
    chain.eventmanager.send_event.assert_not_called()
    chain.post_message.assert_not_called()


# ---------------------------------------------------------------------------
# 6. [P0] 无季号 TV 不静默落 Season 00 & 双短横空洞规整 & 纯点目录名不退化
# ---------------------------------------------------------------------------


def test_tv_without_season_falls_back_to_season_01_and_extracts_bluray_sxxdyy(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """无季号普通 TV 不静默落入 Season 00；SxxDyy 原盘提取准确季号；显式 S00/Specials 保留 Season 00。"""
    monkeypatch.setattr(settings, "TV_RENAME_FORMAT", TV_STD_FMT)

    # 1. BREAKING_BAD_S01D02 / S03D02 蓝光原盘目录（meta.begin_season=None）
    for dir_name, expected_season_dir in (
        ("BREAKING_BAD_S01D02", "Season 01"),
        ("BREAKING_BAD_S03D02", "Season 03"),
    ):
        src_bd = tmp_path / "downloads" / dir_name
        src_bd.mkdir(parents=True, exist_ok=True)
        meta = MetaBase(dir_name)
        meta.type = MediaType.UNKNOWN
        meta.begin_season = None
        media = MediaInfo(type=MediaType.TV, title="绝命毒师", year="2008", tmdb_id=1396)
        target_dir = TransferDirectoryConf(
            name="tv",
            transfer_type="copy",
            overwrite_mode="never",
            library_path=(tmp_path / "library").as_posix(),
            library_storage="local",
            renaming=True,
        )
        storage = LocalStorage()
        res = FileManagerModule().transfer(
            fileitem=FileItem(
                storage="local",
                path=src_bd.as_posix(),
                type="dir",
                name=dir_name,
                basename=dir_name,
            ),
            meta=meta,
            mediainfo=media,
            target_directory=target_dir,
            source_oper=storage,
            target_oper=storage,
            preview=True,
        )
        assert res.success is True
        assert res.target_item.path.endswith(
            f"/绝命毒师 (2008) {{tmdb-1396}}/{expected_season_dir}/Disc 2"
        )

    # 2. 无季号普通 TV 文件（非 S00/Specials）：兜底 Season 01，并清理 " -  - " 双短横空洞
    meta_no_se = MetaBase("某纪录片.2024.1080p.mkv")
    meta_no_se.resource_pix = "1080p"
    media_doc = MediaInfo(type=MediaType.TV, title="某纪录片", year="2024", tmdb_id=999001)
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        rendered_doc = TransHandler.get_rename_path(
            template_string=TV_STD_FMT,
            rename_dict=TemplateContextBuilder().build(
                meta=meta_no_se, mediainfo=media_doc, file_extension=".mkv"
            ),
        )
    assert rendered_doc.as_posix() == "某纪录片 (2024) {tmdb-999001}/Season 01/某纪录片 - 1080p.mkv"

    # 3. 显式 Specials 仍落 Season 00
    meta_sp = MetaBase("某番剧.Specials.1080p.mkv")
    meta_sp.resource_pix = "1080p"
    ctx_sp = TemplateContextBuilder().build(
        meta=meta_sp, mediainfo=media_doc, file_extension=".mkv"
    )
    assert ctx_sp["season"] == "0"
    assert ctx_sp["season_fmt"] == "S00"

    # 4. 纯整剧通知（未传 meta）不强行塞入 season_fmt
    ctx_notify = TemplateContextBuilder().build(mediainfo=media_doc)
    assert "season" not in ctx_notify
    assert "season_fmt" not in ctx_notify


def test_double_dash_gaps_and_dot_only_directory_names_normalized(tmp_path: Path) -> None:
    """season_episode 为空时的双短横/尾部悬空短横应清理；纯点 '.'/'...' 目录名不丢层。"""
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        p1 = TransHandler.get_rename_path(
            template_string="某剧/Season 01/某剧 -  - 1080p.mkv",
            rename_dict={},
            path=tmp_path,
        )
        assert p1.name == "某剧 - 1080p.mkv"

        p2 = TransHandler.get_rename_path(
            template_string="某剧/Season 01/某剧 - .mkv",
            rename_dict={},
            path=tmp_path,
        )
        assert p2.name == "某剧.mkv"

        p3 = TransHandler.get_rename_path(
            template_string="某剧/Season 01/某剧 - -Part1.mkv",
            rename_dict={},
            path=tmp_path,
        )
        assert p3.name == "某剧-Part1.mkv"

        # 纯点片名（经 TemplateContextBuilder 或直接渲染）均保留完整目录层
        for dot_title, expected_dot in ((".", "．"), ("...", "．．．")):
            media_dot = MediaInfo(type=MediaType.MOVIE, title=dot_title)
            meta_dot = MetaInfo("Dot.1080p.mkv")
            dest_dot = TransHandler.get_rename_path(
                template_string=MOVIE_STD_FMT,
                rename_dict=TemplateContextBuilder().build(
                    meta=meta_dot, mediainfo=media_dot, file_extension=".mkv"
                ),
                path=tmp_path,
            )
            rel = dest_dot.relative_to(tmp_path)
            assert len(rel.parts) == 2
            assert rel.parts[0] == expected_dot
            assert rel.parts[1] == f"{expected_dot} - 1080p.mkv"
            dest_dot.parent.mkdir(parents=True, exist_ok=True)
            dest_dot.write_bytes(b"ok")
            assert dest_dot.is_file()


# ---------------------------------------------------------------------------
# 7. [P1] dedupe_video_codec_bit 纯位深 .10bit.10bit 去重
# ---------------------------------------------------------------------------


def test_dedupe_video_codec_bit_handles_pure_bit_depth_without_breaking_single_var() -> None:
    """videoCodec == '10bit' 且同时引用 videoBit == '10bit' 时消除 .10bit.10bit，单用 videoCodec 保持不变。"""
    base_ctx = {
        "title": "花儿与少年",
        "season": "8",
        "season_episode": "S08E01",
        "videoFormat": "2160p",
        "variant": "Airport",
        "videoCodec": "10bit",
        "videoBit": "10bit",
        "releaseGroup": "ADWeb",
        "fileExt": ".mkv",
    }

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        rendered_collector = TransHandler.get_rename_path(
            template_string=TV_COLLECTOR_FMT,
            rename_dict=base_ctx,
        )
        assert ".10bit.10bit" not in rendered_collector.name
        assert rendered_collector.name.endswith("[Airport].10bit-ADWeb.mkv")
        assert base_ctx["videoCodec"] == "10bit"  # 原字典不被污染

        # 单用 videoCodec 时仍保留 "10bit"
        rendered_single = TransHandler.get_rename_path(
            template_string="{{title}} - {{videoCodec}}{{fileExt}}",
            rename_dict=base_ctx,
        )
        assert rendered_single.name == "花儿与少年 - 10bit.mkv"

    # 真实解析样本端到端回归
    meta = MetaInfo("Divas.Hit.the.Road.S08E01.Airport.2025.2160p.10bit-ADWeb.mkv")
    media = MediaInfo(type=MediaType.TV, title="花儿与少年", year="2014", tmdb_id=62511)
    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        rendered_real = TransHandler.get_rename_path(
            template_string=TV_COLLECTOR_FMT,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".mkv"
            ),
        )
    assert ".10bit.10bit" not in rendered_real.name


# ---------------------------------------------------------------------------
# 8. [P1] 伴随字幕语言标记保留、防片名误判、SUBTITLE_STEM_TAGS & latest 联动清理
# ---------------------------------------------------------------------------


@pytest.mark.parametrize(
    "sub_filename,expected_suffix",
    [
        ("Show.S01E01.1080p.en.srt", ".eng.srt"),
        ("Show.S01E01.1080p.en-us.srt", ".eng.srt"),
        ("Show.S01E01.1080p.en-gb.srt", ".eng.srt"),
        ("Show.S01E01.1080p.zh-hans.ass", ".default.chi.zh-cn.ass"),
        ("Show.S01E01.1080p.zh-hant.ass", ".zh-tw.ass"),
        ("Show.S01E01.1080p.chs&eng.ass", ".default.chi.zh-cn.ass"),
        ("Show.S01E01.1080p.default.ass", ".default.ass"),
        ("Show.S01E01.1080p.forced.en.srt", ".eng.forced.srt"),
        # 防片名误判：片名中含 HK / GB / CN / SC 绝不可污染语言判定
        ("Hong.Kong.HK.2024.1080p.WEB-DL.en.srt", ".eng.srt"),
        ("Great.Britain.GB.2024.1080p.eng.srt", ".eng.srt"),
        ("Movie.CN.2024.1080p.eng.srt", ".eng.srt"),
        ("Show.SC.2024.1080p.eng.srt", ".eng.srt"),
        ("Hong.Kong.HK.2024.1080p.WEB-DL.srt", ".srt"),
    ],
)
def test_rename_subtitles_preserves_language_tags_and_ignores_title_keywords(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    sub_filename: str,
    expected_suffix: str,
) -> None:
    """伴随字幕保留 .en/.en-us/.en-gb/.zh-hans/.zh-hant/.chs&eng/.default，且绝不误判片名内 HK/GB/CN/SC。"""
    monkeypatch.setattr(settings, "DEFAULT_SUB", "zh-cn")
    ext = sub_filename.rsplit(".", 1)[-1]
    target_base = Path(f"/library/Show (2024)/Show - S01E01 - 1080p.{ext}")

    # 1. 无同目录主视频场景（纯后缀段剥离）
    sub_item_detached = FileItem(
        storage="local",
        type="file",
        path=f"/nonexistent/{sub_filename}",
        name=sub_filename,
        extension=ext,
    )
    renamed_detached = TransHandler._TransHandler__rename_subtitles(
        sub_item_detached, target_base
    )
    assert renamed_detached.name == f"Show - S01E01 - 1080p{expected_suffix}"

    # 2. 同目录存在同名主视频场景（精确剥离主视频 stem 后仅扫描后缀段）
    src_dir = tmp_path / "src"
    src_dir.mkdir(exist_ok=True)
    # 取剥离最后一个或两个标签前的视频名作为真实同目录视频
    video_stem = sub_filename.rsplit(".", 1)[0]
    for tag in (".en-us", ".en-gb", ".zh-hans", ".zh-hant", ".chs&eng", ".forced.en", ".default", ".eng", ".en"):
        if video_stem.endswith(tag):
            video_stem = video_stem[: -len(tag)]
            break
    (src_dir / f"{video_stem}.mkv").write_bytes(b"video")
    local_sub = src_dir / sub_filename
    local_sub.write_bytes(b"sub")
    renamed_local = TransHandler._TransHandler__rename_subtitles(
        _local_item(local_sub), target_base
    )
    assert renamed_local.name == f"Show - S01E01 - 1080p{expected_suffix}"


@pytest.mark.parametrize(
    "sub_name",
    [
        "Show.S01E01.2026.en-us.srt",
        "Show.S01E01.2026.en-gb.srt",
        "Show.S01E01.2026.chs&eng.ass",
        "Show.S01E01.2026.cht&eng.ass",
        "Show.S01E01.2026.zh-hans.ass",
        "Show.S01E01.2026.zh-hant.ass",
        "Show.S01E01.2026.default.chi.zh-cn.ass",
    ],
)
def test_transfer_chain_subtitle_stem_tags_match_main_video(sub_name: str) -> None:
    """TransferChain SUBTITLE_STEM_TAGS 应剥离 en-us/en-gb/chs&eng 等后缀并精确关联主视频。"""
    for required_tag in ("en-us", "en-gb", "chs&eng", "cht&eng", "zh-hans", "zh-hant"):
        assert required_tag in SUBTITLE_STEM_TAGS

    sub_item = FileItem(
        storage="local",
        path=f"/downloads/{sub_name}",
        type="file",
        name=sub_name,
        extension=sub_name.rsplit(".", 1)[-1],
    )
    media_stem = TransferChain._TransferChain__get_subtitle_media_stem(sub_item)
    assert media_stem == "show.s01e01.2026"


def test_latest_overwrite_cleans_obsolete_subtitles_and_nfo_without_touching_variants(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """latest 洗版清理旧版本视频时同步删除其同主干旧字幕与 .nfo，绝不误删衍生 [Plus] 或其他集伴随文件。"""
    monkeypatch.setattr(settings, "TV_RENAME_FORMAT", TV_STD_FMT)
    monkeypatch.setattr(variant_module, "_content_variant_provider", lambda: ())
    clear_rust_parse_options_cache()

    src_dir = tmp_path / "downloads"
    lib_dir = tmp_path / "library"
    season_dir = lib_dir / "大侦探 (2016) {tmdb-71546}" / "Season 10"
    src_dir.mkdir()
    season_dir.mkdir(parents=True)

    # 旧 1080p 正片及其伴随字幕与 .nfo（应全部被联动清理）
    old_video = season_dir / "大侦探 - S10E01 - 1080p.mkv"
    old_sub_zh = season_dir / "大侦探 - S10E01 - 1080p.default.chi.zh-cn.ass"
    old_sub_en = season_dir / "大侦探 - S10E01 - 1080p.eng.srt"
    old_sub_plain = season_dir / "大侦探 - S10E01 - 1080p.srt"
    old_nfo = season_dir / "大侦探 - S10E01 - 1080p.nfo"
    for f in (old_video, old_sub_zh, old_sub_en, old_sub_plain, old_nfo):
        f.write_bytes(b"old-1080p")

    # 衍生 [Plus] 与其他集 S10E02 及目录元数据（必须 100% 完好保留）
    keep_files = [
        season_dir / "大侦探 - S10E01 - 1080p [Plus].mkv",
        season_dir / "大侦探 - S10E01 - 1080p [Plus].default.chi.zh-cn.ass",
        season_dir / "大侦探 - S10E01 - 1080p [Plus].nfo",
        season_dir / "大侦探 - S10E02 - 1080p.mkv",
        season_dir / "大侦探 - S10E02 - 1080p.default.chi.zh-cn.ass",
        season_dir / "大侦探 - S10E02 - 1080p.nfo",
        season_dir / "season.nfo",
        season_dir / "poster.jpg",
    ]
    for f in keep_files:
        f.write_bytes(b"keep-me")

    # 新 2160p 正片入库洗版
    new_src = src_dir / "Who's.the.Murderer.S10E01.2025.2160p.MGTV.WEB-DL.H265-ADWeb.mkv"
    new_src.write_bytes(b"new-2160p-video")
    storage = LocalStorage()
    media = MediaInfo(type=MediaType.TV, title="大侦探", year="2016", tmdb_id=71546)

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        res = TransHandler().transfer_media(
            fileitem=_local_item(new_src),
            in_meta=MetaInfo(new_src.name),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            overwrite_mode="latest",
            source_oper=storage,
            target_oper=storage,
        )

    assert res.success is True
    assert (season_dir / "大侦探 - S10E01 - 2160p.mkv").is_file()
    for removed in (old_video, old_sub_zh, old_sub_en, old_sub_plain, old_nfo):
        assert not removed.exists(), f"旧版本文件未被联动清理：{removed.name}"
    for kept in keep_files:
        assert kept.exists(), f"无关或衍生伴随文件被误删：{kept.name}"
        assert kept.read_bytes() == b"keep-me"


def test_latest_companion_cleanup_protects_dot_variant_and_same_stem_overwrite(
    tmp_path: Path,
) -> None:
    """短前缀旧视频洗版不误删同前缀衍生（.Plus.zh-cn.ass），同名覆写保留新视频同主干伴随文件。"""
    season_dir = tmp_path / "Season 10"
    season_dir.mkdir()

    old_plain = season_dir / "大侦探 - S10E01.mkv"
    old_plain_sub = season_dir / "大侦探 - S10E01.zh-cn.ass"
    old_plain_nfo = season_dir / "大侦探 - S10E01.nfo"
    dot_plus_video = season_dir / "大侦探 - S10E01.Plus.mkv"
    dot_plus_sub = season_dir / "大侦探 - S10E01.Plus.zh-cn.ass"
    new_4k = season_dir / "大侦探 - S10E01 - 2160p.mkv"
    new_4k_sub = season_dir / "大侦探 - S10E01 - 2160p.default.chi.zh-cn.ass"
    new_4k_nfo = season_dir / "大侦探 - S10E01 - 2160p.nfo"

    all_paths = [
        old_plain,
        old_plain_sub,
        old_plain_nfo,
        dot_plus_video,
        dot_plus_sub,
        new_4k,
        new_4k_sub,
        new_4k_nfo,
    ]
    for p in all_paths:
        p.write_bytes(b"data")

    media_files = [_local_item(p) for p in all_paths]
    companions = TransHandler._iter_obsolete_companion_files(
        media_files=media_files,
        obsolete_videos=[_local_item(old_plain)],
        path=new_4k,
        exclude_path=new_4k.as_posix(),
    )
    assert {c.name for c in companions} == {old_plain_sub.name, old_plain_nfo.name}

    # 同名覆写（obsolete_videos 为空或同 stem）：新视频伴随字幕与 .nfo 不在清理列表
    same_stem_companions = TransHandler._iter_obsolete_companion_files(
        media_files=media_files,
        obsolete_videos=[_local_item(new_4k)],
        path=new_4k,
        exclude_path=new_4k.as_posix(),
    )
    assert same_stem_companions == []


# ---------------------------------------------------------------------------
# 9. [P1] 新版 collector 缺 videoFormat 时规整 " - ." 与 " - -" 前导标点
# ---------------------------------------------------------------------------


def test_collector_missing_video_format_normalizes_leading_dot_and_hyphen(
    tmp_path: Path,
) -> None:
    """新版 collector 缺 videoFormat（且剧集无 variant）时规整 ' - .' 与 ' - -'，同时不破坏正常 -Part1 与 [variant]。"""
    movie_collector_v2 = (
        "{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}"
        "/{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}"
        "{% if videoFormat or webSource or resourceType or videoCodec or videoBit or effect or audioCodec or customization or releaseGroup %} - {% endif %}"
        "{% if videoFormat %}[{{videoFormat}}]{% endif %}"
        "{% if webSource %}.{{webSource|replace(' ', '.')}}{% endif %}"
        "{% if resourceType %}.{{resourceType|replace(' ', '.')}}{% endif %}"
        "{% if videoCodec %}.{{videoCodec|replace(' ', '.')}}{% endif %}"
        "{% if videoBit %}.{{videoBit}}{% endif %}"
        "{% if effect %}.{{effect|replace(' ', '.')}}{% endif %}"
        "{% if audioCodec %}.{{audioCodec|replace(' ', '.')}}{% endif %}"
        "{% if customization %}.{{customization}}{% endif %}"
        "{% if releaseGroup %}-{{releaseGroup}}{% endif %}"
        "{% if part %}-{{part}}{% endif %}{{fileExt}}"
    )
    tv_collector_v2 = (
        "{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}"
        "/Season {{(season|string).zfill(2)}}"
        "/{{title}} - {{season_episode}}"
        "{% if videoFormat or variant or webSource or resourceType or videoCodec or videoBit or effect or audioCodec or customization or releaseGroup %} - {% endif %}"
        "{% if videoFormat %}[{{videoFormat}}]{% endif %}"
        "{% if videoFormat and variant %} {% endif %}"
        "{% if variant %}[{{variant}}]{% endif %}"
        "{% if webSource %}.{{webSource|replace(' ', '.')}}{% endif %}"
        "{% if resourceType %}.{{resourceType|replace(' ', '.')}}{% endif %}"
        "{% if videoCodec %}.{{videoCodec|replace(' ', '.')}}{% endif %}"
        "{% if videoBit %}.{{videoBit}}{% endif %}"
        "{% if effect %}.{{effect|replace(' ', '.')}}{% endif %}"
        "{% if audioCodec %}.{{audioCodec|replace(' ', '.')}}{% endif %}"
        "{% if customization %}.{{customization}}{% endif %}"
        "{% if releaseGroup %}-{{releaseGroup}}{% endif %}"
        "{% if part %}-{{part}}{% endif %}{{fileExt}}"
    )

    movie_media = MediaInfo(type=MediaType.MOVIE, title="流浪地球", year="2019", tmdb_id=535167)
    tv_media = MediaInfo(type=MediaType.TV, title="庆余年", year="2019", tmdb_id=84958)

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        # 1. 电影缺分辨率有片源：消除 " - .BluRay"
        p_movie_bluray = TransHandler.get_rename_path(
            template_string=movie_collector_v2,
            rename_dict=TemplateContextBuilder().build(
                meta=MetaInfo("The.Wandering.Earth.2019.BluRay.x265.10bit-ADWeb.mkv"),
                mediainfo=movie_media,
                file_extension=".mkv",
            ),
            path=tmp_path,
        )
        assert (
            p_movie_bluray.relative_to(tmp_path).as_posix()
            == "流浪地球 (2019) {tmdb-535167}/流浪地球 (2019) {tmdb-535167} - BluRay.x265.10bit-ADWeb.mkv"
        )

        # 2. 电影仅制作组：消除 " - -ADWeb"
        p_movie_group = TransHandler.get_rename_path(
            template_string=movie_collector_v2,
            rename_dict=TemplateContextBuilder().build(
                meta=MetaInfo("The.Wandering.Earth.2019-ADWeb.mkv"),
                mediainfo=movie_media,
                file_extension=".mkv",
            ),
            path=tmp_path,
        )
        assert (
            p_movie_group.relative_to(tmp_path).as_posix()
            == "流浪地球 (2019) {tmdb-535167}/流浪地球 (2019) {tmdb-535167} - ADWeb.mkv"
        )

        # 3. 剧集缺分辨率且无变体有平台：消除 " - .MGTV"
        p_tv_mgtv = TransHandler.get_rename_path(
            template_string=tv_collector_v2,
            rename_dict=TemplateContextBuilder().build(
                meta=MetaInfo("Joy.of.Life.S01E01.MGTV.WEB-DL.H265-ADWeb.mkv"),
                mediainfo=tv_media,
                file_extension=".mkv",
            ),
            path=tmp_path,
        )
        assert (
            p_tv_mgtv.relative_to(tmp_path).as_posix()
            == "庆余年 (2019) {tmdb-84958}/Season 01/庆余年 - S01E01 - MGTV.WEB-DL.H265-ADWeb.mkv"
        )

        # 4. 剧集仅制作组：消除 " - -ADWeb"
        p_tv_group = TransHandler.get_rename_path(
            template_string=tv_collector_v2,
            rename_dict=TemplateContextBuilder().build(
                meta=MetaInfo("Joy.of.Life.S01E01-ADWeb.mkv"),
                mediainfo=tv_media,
                file_extension=".mkv",
            ),
            path=tmp_path,
        )
        assert (
            p_tv_group.relative_to(tmp_path).as_posix()
            == "庆余年 (2019) {tmdb-84958}/Season 01/庆余年 - S01E01 - ADWeb.mkv"
        )

        # 回归保护：正常 -Part1 与带 [variant] 不受影响
        meta_part = MetaInfo("The.Wandering.Earth.2019.BluRay.x265.10bit-ADWeb.Part1.mkv")
        meta_part.part = "Part1"
        p_movie_part = TransHandler.get_rename_path(
            template_string=movie_collector_v2,
            rename_dict=TemplateContextBuilder().build(
                meta=meta_part,
                mediainfo=movie_media,
                file_extension=".mkv",
            ),
            path=tmp_path,
        )
        assert p_movie_part.name == "流浪地球 (2019) {tmdb-535167} - BluRay.x265.10bit-ADWeb-Part1.mkv"

        meta_var = MetaInfo("Joy.of.Life.S01E01.Plus.MGTV.WEB-DL.H265-ADWeb.mkv")
        p_tv_var = TransHandler.get_rename_path(
            template_string=tv_collector_v2,
            rename_dict=TemplateContextBuilder().build(
                meta=meta_var,
                mediainfo=tv_media,
                file_extension=".mkv",
            ),
            path=tmp_path,
        )
        assert p_tv_var.name == "庆余年 - S01E01 - [Plus].MGTV.WEB-DL.H265-ADWeb.mkv"


"""识别引擎、自定义词集偏移、模板清洗与整理覆写红队缺陷回归测试。"""

import errno
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

import pytest

from app.chain.transfer import TransferChain
from app.core.context import MediaInfo
from app.core.meta.words import WordsMatcher
from app.core.metainfo import (
    MetaInfo,
    MetaInfoPath,
    _rust_parse_options,
    clear_rust_parse_options_cache,
)
from app.db.systemconfig_oper import SystemConfigOper
from app.helper.message import TemplateContextBuilder
from app.modules.filemanager.storages.local import LocalStorage
from app.modules.filemanager.transhandler import TransHandler
from app.schemas import FileItem, TmdbEpisode, TransferInfo, TransferTask
from app.schemas.types import EventType, MediaType, SystemConfigKey
from app.utils.string import StringUtils
from app.utils.system import SystemUtils


def _parse_both_modes(title: str, subtitle=None, custom_words=None, use_rust: bool = True):
    """按指定引擎模式调用 MetaInfo，覆盖 Rust 快路径与 Python 兜底路径。"""
    if use_rust:
        return MetaInfo(title, subtitle=subtitle, custom_words=custom_words)
    with (
        patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None),
        patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None),
    ):
        return MetaInfo(title, subtitle=subtitle, custom_words=custom_words)


def _parse_path_both_modes(path: Path, custom_words=None, use_rust: bool = True):
    """按指定引擎模式调用 MetaInfoPath，覆盖 Rust 与 Python 双路径。"""
    if use_rust:
        return MetaInfoPath(path, custom_words=custom_words)
    with (
        patch("app.core.metainfo.rust_accel.parse_metainfo_path", return_value=None),
        patch("app.core.metainfo.rust_accel.parse_metainfo", return_value=None),
        patch("app.core.metainfo.rust_accel.find_metainfo", return_value=None),
    ):
        return MetaInfoPath(path, custom_words=custom_words)


def _make_local_fileitem(path: Path) -> FileItem:
    """根据真实临时文件构造本地 FileItem。"""
    return FileItem(
        storage="local",
        path=path.as_posix(),
        name=path.name,
        basename=path.stem,
        type="file",
        extension=path.suffix.lstrip("."),
        size=path.stat().st_size if path.exists() else 0,
    )


def _patch_global_words(monkeypatch, global_words):
    """隔离全局自定义识别词配置，不触碰真实数据库或配置目录。"""
    values = {
        SystemConfigKey.CustomIdentifiers: list(global_words),
        SystemConfigKey.WordsSyncSources: [],
        SystemConfigKey.SyncedWords: {},
    }
    monkeypatch.setattr(SystemConfigOper, "get", lambda _self, key: values.get(key))
    clear_rust_parse_options_cache()


# ---------------------------------------------------------------------------
# 1. 扁平电影年份校验、衍生内容变体隔离、多版本标记、覆盖跳过、悬空软链与超长名
# ---------------------------------------------------------------------------


def test_flat_movie_latest_overwrite_checks_year_before_deleting():
    """扁平电影目录洗版必须校验年份，同名不同年份老片严禁被列入删除列表。"""
    dune_2021_new = Path("/movies/沙丘 (2021) 2160p.mkv")
    dune_1984_old = FileItem(
        storage="local",
        path="/movies/沙丘 (1984) 1080p.mkv",
        type="file",
        name="沙丘 (1984) 1080p.mkv",
        extension="mkv",
    )
    dune_2021_old = FileItem(
        storage="local",
        path="/movies/沙丘 (2021) 1080p.mkv",
        type="file",
        name="沙丘 (2021) 1080p.mkv",
        extension="mkv",
    )
    matched = TransHandler._iter_matching_version_files(
        [dune_1984_old, dune_2021_old],
        dune_2021_new,
        MetaInfoPath(dune_2021_new),
    )
    assert [item.name for item in matched] == ["沙丘 (2021) 1080p.mkv"]

    en_2021_new = Path("/movies/Dune (2021) 2160p.mkv")
    en_1984_old = FileItem(
        storage="local",
        path="/movies/Dune (1984) 1080p.mkv",
        type="file",
        name="Dune (1984) 1080p.mkv",
        extension="mkv",
    )
    matched_en = TransHandler._iter_matching_version_files(
        [en_1984_old],
        en_2021_new,
        MetaInfoPath(en_2021_new),
    )
    assert matched_en == []


@pytest.mark.parametrize(
    "variant_suffix",
    ["加更版", "纯享", "花絮", "彩蛋", "未播", "番外", "特辑", "先导片"],
)
def test_content_variant_latest_does_not_delete_main_episode(variant_suffix: str):
    """加更/纯享/花絮/彩蛋/未播/番外/特辑/先导片等衍生文件入库严禁删除同集正片。"""
    main_file = FileItem(
        storage="local",
        path="/tv/奔跑吧/Season 12/奔跑吧 - S12E01 - 第1期.mkv",
        type="file",
        name="奔跑吧 - S12E01 - 第1期.mkv",
        extension="mkv",
    )
    variant_path = Path(f"/tv/奔跑吧/Season 12/奔跑吧 - S12E01 - 第1期 {variant_suffix}.mkv")
    matched = TransHandler._iter_matching_version_files(
        [main_file],
        variant_path,
        MetaInfoPath(variant_path),
    )
    assert matched == []


def test_content_variant_same_domain_upgrade_and_title_word_safety():
    """同衍生变体域内允许洗版删旧，且片名自带 Interview 不误判为采访变体。"""
    old_extra = FileItem(
        storage="local",
        path="/tv/奔跑吧/Season 12/奔跑吧 - S12E01 - 第1期 加更版 1080p.mkv",
        type="file",
        name="奔跑吧 - S12E01 - 第1期 加更版 1080p.mkv",
        extension="mkv",
    )
    new_extra = Path("/tv/奔跑吧/Season 12/奔跑吧 - S12E01 - 第1期 加更版 2160p.mkv")
    matched = TransHandler._iter_matching_version_files(
        [old_extra],
        new_extra,
        MetaInfoPath(new_extra),
    )
    assert [item.name for item in matched] == [old_extra.name]
    assert (
        TransHandler.extract_content_variant(
            "Interview with the Vampire - S01E01 - 1080p",
            title_prefix="Interview with the Vampire",
        )
        == ""
    )


def test_multi_version_explicit_tags_preserved_while_dash_resolution_upgrades():
    """显式多版本标记 [2160p]/[1080p] 互不误删，而普通 - 2160p/- 1080p 正常洗版删旧。"""
    v1_4k = FileItem(
        storage="local",
        path="/tv/Show/Season 1/Show - S01E01 [2160p].mkv",
        type="file",
        name="Show - S01E01 [2160p].mkv",
        extension="mkv",
    )
    v2_1080p = Path("/tv/Show/Season 1/Show - S01E01 [1080p].mkv")
    assert (
        TransHandler._iter_matching_version_files(
            [v1_4k], v2_1080p, MetaInfoPath(v2_1080p)
        )
        == []
    )

    old_dash = FileItem(
        storage="local",
        path="/tv/Show/Season 1/Show - S01E01 - 1080p.mkv",
        type="file",
        name="Show - S01E01 - 1080p.mkv",
        extension="mkv",
    )
    new_dash = Path("/tv/Show/Season 1/Show - S01E01 - 2160p.mkv")
    matched_dash = TransHandler._iter_matching_version_files(
        [old_dash], new_dash, MetaInfoPath(new_dash)
    )
    assert [item.name for item in matched_dash] == ["Show - S01E01 - 1080p.mkv"]


def test_special_sample_skip_returns_false_without_notify_or_transfer_failed(tmp_path):
    """无集号样片/特典跳过时返回 success=False, need_notify=False，且回调不误发失败事件。"""
    src_file = tmp_path / "DemoShow.S01.Special.Sample.mkv"
    src_file.write_bytes(b"sample-video")
    fileitem = _make_local_fileitem(src_file)
    storage = LocalStorage()
    media = MediaInfo(type=MediaType.TV, title="DemoShow", year="2025", tmdb_id=101)
    in_meta = MetaInfo("DemoShow.S01.Special.Sample.mkv")
    in_meta.begin_episode = None

    result = TransHandler().transfer_media(
        fileitem=fileitem,
        in_meta=in_meta,
        mediainfo=media,
        target_storage="local",
        target_path=tmp_path / "library",
        transfer_type="copy",
        source_oper=storage,
        target_oper=storage,
    )

    assert result.success is False
    assert result.need_notify is False
    assert result.file_list_new == []

    # 校验 TransferChain 回调不误发 TransferFailed 与失败通知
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
    chain.is_transient_transfer_error = lambda message=None: False
    task = TransferTask(
        fileitem=fileitem,
        meta=in_meta,
        mediainfo=media,
        manual=False,
        background=True,
    )
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(add_fail=lambda **_kw: SimpleNamespace(id=1)),
    ):
        chain._TransferChain__default_callback(task, result)
    chain.eventmanager.send_event.assert_not_called()
    chain.post_message.assert_not_called()


def test_size_overwrite_skips_cleanly_when_target_is_larger(tmp_path):
    """overwrite_mode='size' 目标已有更大文件时按策略跳过成功收口，保留原文件。"""
    src_file = tmp_path / "src" / "Movie.2025.2160p.x265.mkv"
    src_file.parent.mkdir(parents=True)
    src_file.write_bytes(b"small-4k")

    lib_dir = tmp_path / "library"
    dest_file = lib_dir / "Movie (2025)" / "Movie (2025).mkv"
    dest_file.parent.mkdir(parents=True)
    dest_file.write_bytes(b"much-larger-existing-1080p-file")

    storage = LocalStorage()
    media = MediaInfo(type=MediaType.MOVIE, title="Movie", year="2025", tmdb_id=202)
    with (
        patch.object(TransHandler, "get_rename_path", return_value=dest_file),
        patch(
            "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
            return_value=dest_file.parent,
        ),
        patch(
            "app.modules.filemanager.transhandler.eventmanager.send_event",
            return_value=None,
        ),
    ):
        result = TransHandler().transfer_media(
            fileitem=_make_local_fileitem(src_file),
            in_meta=MetaInfo("Movie.2025.2160p.x265.mkv"),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
            overwrite_mode="size",
        )

    assert result.success is True
    assert result.need_notify is False
    assert result.fail_list == []
    assert dest_file.read_bytes() == b"much-larger-existing-1080p-file"


def test_never_overwrite_existing_target_does_not_emit_transfer_failed(tmp_path):
    """overwrite_mode='never' 因目标已存在跳过时，回调不误发 TransferFailed 回滚订阅。"""
    src_file = tmp_path / "src.mkv"
    src_file.write_bytes(b"new-version")
    target_file = tmp_path / "existing.mkv"
    target_file.write_bytes(b"old-version")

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
    chain.is_transient_transfer_error = lambda message=None: False
    chain.build_failed_transfer_buttons = lambda _hid: []

    fileitem = _make_local_fileitem(src_file)
    target_item = _make_local_fileitem(target_file)
    media = MediaInfo(type=MediaType.MOVIE, title="Demo", year="2025", tmdb_id=303)
    task = TransferTask(
        fileitem=fileitem,
        meta=MetaInfo("Demo.2025.mkv"),
        mediainfo=media,
    )
    transferinfo = TransferInfo(
        success=False,
        message="媒体库存在同名文件，当前覆盖模式为不覆盖",
        fileitem=fileitem,
        target_item=target_item,
        fail_list=[fileitem.path],
        need_notify=True,
    )
    with patch(
        "app.chain.transfer.TransferHistoryOper",
        return_value=SimpleNamespace(add_fail=lambda **_kw: SimpleNamespace(id=9)),
    ):
        chain._TransferChain__default_callback(task, transferinfo)

    for call in chain.eventmanager.send_event.call_args_list:
        assert call.args[0] != EventType.TransferFailed


def test_dangling_symlink_auto_cleaned_under_never_mode(tmp_path):
    """目标路径为悬空软链接时，即使 overwrite_mode='never' 也应自动清理并整理成功。"""
    src_file = tmp_path / "downloads" / "Demo.2025.mkv"
    src_file.parent.mkdir(parents=True)
    src_file.write_bytes(b"fresh-media")

    lib_dir = tmp_path / "library"
    dest_file = lib_dir / "Demo (2025)" / "Demo (2025).mkv"
    dest_file.parent.mkdir(parents=True)
    dest_file.symlink_to(tmp_path / "gone-target.mkv")
    assert dest_file.is_symlink() and not dest_file.exists()

    storage = LocalStorage()
    media = MediaInfo(type=MediaType.MOVIE, title="Demo", year="2025", tmdb_id=404)
    with (
        patch.object(TransHandler, "get_rename_path", return_value=dest_file),
        patch(
            "app.modules.filemanager.transhandler.DirectoryHelper.get_media_root_path",
            return_value=dest_file.parent,
        ),
        patch(
            "app.modules.filemanager.transhandler.eventmanager.send_event",
            return_value=None,
        ),
    ):
        result = TransHandler().transfer_media(
            fileitem=_make_local_fileitem(src_file),
            in_meta=MetaInfo("Demo.2025.mkv"),
            mediainfo=media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="copy",
            source_oper=storage,
            target_oper=storage,
            overwrite_mode="never",
        )

    assert result.success is True
    assert dest_file.exists() and not dest_file.is_symlink()
    assert dest_file.read_bytes() == b"fresh-media"


def test_long_utf8_and_ascii_rename_path_safely_truncated_for_real_fs(tmp_path):
    """超过 255 字节的中英文超长目录名和文件名应按 UTF-8 字节安全截断并保留扩展名与年份。"""
    long_cn_title = "超长剧集标题测试" * 20  # 160 字 = 480 UTF-8 字节
    long_ascii_title = "A" * 255
    template = "{{title_year}}/{{title}} - S01E01 - {{episode_title}}{{fileExt}}"

    with patch(
        "app.modules.filemanager.transhandler.eventmanager.send_event",
        return_value=None,
    ):
        cn_path = TransHandler.get_rename_path(
            template_string=template,
            rename_dict={
                "title_year": f"{long_cn_title} (2026)",
                "title": long_cn_title,
                "episode_title": "非常长的中文单集标题" * 15,
                "fileExt": ".mkv",
            },
            path=tmp_path,
        )
        ascii_path = TransHandler.get_rename_path(
            template_string="{{title_year}}/{{title}}{{fileExt}}",
            rename_dict={
                "title_year": f"{long_ascii_title} (2026)",
                "title": long_ascii_title,
                "fileExt": ".mkv",
            },
            path=tmp_path,
        )

    for path_obj in (cn_path, ascii_path):
        assert len(path_obj.parent.name.encode("utf-8")) <= 255
        assert len(path_obj.name.encode("utf-8")) <= 255
        assert path_obj.parent.name.endswith("(2026)")
        assert path_obj.suffix == ".mkv"
        path_obj.parent.mkdir(parents=True, exist_ok=True)
        path_obj.write_bytes(b"ok")
        assert path_obj.is_file()


def test_local_storage_move_prefers_atomic_rename_on_same_disk_network_fs(
    tmp_path, monkeypatch
):
    """同盘网络文件系统（NFS/SMB 挂载）移动优先尝试原子 rename，失败时再回退复制+删源。"""
    storage = LocalStorage()
    monkeypatch.setattr(SystemUtils, "is_network_filesystem", lambda _p: True)
    monkeypatch.setattr(SystemUtils, "is_same_disk", lambda _a, _b: True)

    src1 = tmp_path / "src1.mkv"
    src1.write_bytes(b"payload-1")
    dest_dir = tmp_path / "dest"
    dest_dir.mkdir()
    copy_spy = MagicMock(return_value=True)
    monkeypatch.setattr(storage, "_copy_with_progress", copy_spy)

    assert storage.move(_make_local_fileitem(src1), dest_dir, "moved1.mkv") is True
    assert not src1.exists()
    assert (dest_dir / "moved1.mkv").read_bytes() == b"payload-1"
    copy_spy.assert_not_called()

    # 模拟 rename 抛 EXDEV，验证平滑回退到 _copy_with_progress + unlink
    src2 = tmp_path / "src2.mkv"
    src2.write_bytes(b"payload-2")

    def _fake_rename(_self, _target):
        """模拟跨设备重命名抛出 EXDEV。"""
        raise OSError(errno.EXDEV, "Cross-device link")

    def _fake_copy(src: Path, dst: Path) -> bool:
        """模拟分块复制写入目标文件。"""
        dst.write_bytes(src.read_bytes())
        return True

    monkeypatch.setattr(Path, "rename", _fake_rename)
    monkeypatch.setattr(storage, "_copy_with_progress", _fake_copy)

    assert storage.move(_make_local_fileitem(src2), dest_dir, "moved2.mkv") is True
    assert not src2.exists()
    assert (dest_dir / "moved2.mkv").read_bytes() == b"payload-2"


# ---------------------------------------------------------------------------
# 2. WordsMatcher 全局词合并、集数偏移、_rust_parse_options、显式 ID 与副标题偏移
# ---------------------------------------------------------------------------


def test_custom_words_merges_with_global_and_empty_list_preserves_global(monkeypatch):
    """订阅传入非空/纯注释 custom_words 应与全局词合并生效，空列表不得清空全局词。"""
    _patch_global_words(monkeypatch, ["BADTAG => GOODTAG"])
    try:
        assert "BADTAG => GOODTAG" in _rust_parse_options(None)["custom_words"]
        assert "BADTAG => GOODTAG" in _rust_parse_options([])["custom_words"]
        merged_opts = _rust_parse_options(["SubAlias => Canonical"])
        assert merged_opts["custom_words"] == [
            "BADTAG => GOODTAG",
            "SubAlias => Canonical",
        ]

        prepared, applied = WordsMatcher().prepare(
            "BADTAG SubAlias S01E01",
            custom_words=["SubAlias => Canonical"],
        )
        assert prepared == "GOODTAG Canonical S01E01"
        assert applied == ["BADTAG => GOODTAG", "SubAlias => Canonical"]

        prepared_comment, applied_comment = WordsMatcher().prepare(
            "BADTAG S01E01",
            custom_words=["# only comment"],
        )
        assert prepared_comment == "GOODTAG S01E01"
        assert applied_comment == ["BADTAG => GOODTAG"]
    finally:
        clear_rust_parse_options_cache()


@pytest.mark.parametrize("use_rust", [True, False])
def test_custom_words_at_global_placeholder_ordering_and_dedup(monkeypatch, use_rust: bool):
    """验证 @global 占位符在 Python/Rust 双路径按声明位置展开、忽略大小写空白、重复仅展开一次且防自引用。"""
    _patch_global_words(
        monkeypatch,
        [
            "@global",
            "RAW => STEP2",
            "S01 <> 1080p >> EP+10",
        ],
    )
    try:
        # 1) 局部规则位于 @global 之前，可抢先改写命中全局规则链；重复 @global 不重复偏移集数
        custom_rules = [
            "ORIGIN => RAW",
            "  @GLOBAL  ",
            "STEP2 => FINAL",
            "@global",
        ]
        merged = _rust_parse_options(custom_rules)["custom_words"]
        assert merged == [
            "ORIGIN => RAW",
            "RAW => STEP2",
            "S01 <> 1080p >> EP+10",
            "STEP2 => FINAL",
        ]
        assert not any(w.strip().lower() == "@global" for w in merged)

        meta = _parse_both_modes(
            "ORIGIN S01E02 1080p",
            custom_words=custom_rules,
            use_rust=use_rust,
        )
        assert meta.name == "Final"
        assert meta.begin_season == 1
        assert meta.begin_episode == 12  # 仅偏移一次 +10，不会因第二个 @global 变成 22

        # 2) 默认词表也会剥离误写入全局的 @global，防止把标题里的 @global 误删
        default_opts = _rust_parse_options(None)
        assert "@global" not in default_opts["custom_words"]
        prepared_literal, _ = WordsMatcher().prepare("Show @global S01E01", custom_words=["@global"])
        assert "@global" in prepared_literal
    finally:
        clear_rust_parse_options_cache()


@pytest.mark.parametrize("use_rust", [True, False])
def test_episode_offset_preserves_year_pix_and_handles_ranges_and_non_positive(
    use_rust: bool,
):
    """集数偏移严格限定区间、单趟数值偏移不串号、保护年份/分辨率且不产出负集号。"""
    meta_span = _parse_both_modes(
        "[SubGroup][Show 2026][01][1080P]",
        custom_words=[r"\[ <> \] >> EP+12"],
        use_rust=use_rust,
    )
    assert meta_span.year == "2026"
    assert meta_span.resource_pix == "1080p"
    assert meta_span.begin_episode == 13

    meta_e1_10 = _parse_both_modes(
        "Show E1-E10 1080p",
        custom_words=["Show <> 1080p >> EP+1"],
        use_rust=use_rust,
    )
    assert meta_e1_10.episode_list == list(range(2, 12))

    meta_e1_10_plus9 = _parse_both_modes(
        "Show E1-E10 1080p",
        custom_words=["Show <> 1080p >> EP+9"],
        use_rust=use_rust,
    )
    assert meta_e1_10_plus9.episode_list == list(range(10, 20))

    meta_e8_9 = _parse_both_modes(
        "Show E8-E9 1080p",
        custom_words=["Show <> 1080p >> EP+1"],
        use_rust=use_rust,
    )
    assert meta_e8_9.episode_list == [9, 10]

    meta_s02 = _parse_both_modes(
        "Show S02E10-E11 1080p",
        custom_words=["S02 <> 1080p >> EP-1"],
        use_rust=use_rust,
    )
    assert meta_s02.episode_list == [9, 10]

    # 偏移结果为负数时严禁产出 E-11 误识为第 11 集
    prepared_neg, _ = WordsMatcher().prepare(
        "Show S01E01-E02 1080p",
        custom_words=["S01 <> 1080p >> EP-12"],
    )
    assert "E-11" not in prepared_neg
    meta_neg = _parse_both_modes(
        "Show S01E01-E02 1080p",
        custom_words=["S01 <> 1080p >> EP-12"],
        use_rust=use_rust,
    )
    assert meta_neg.episode_list != [11]

    # Rust/Python 偏移一致性：方括号区间与多集空格写法
    meta_bracket = _parse_both_modes(
        "Show [01-12] 1080p",
        custom_words=[r"\[ <> \] >> EP+24"],
        use_rust=use_rust,
    )
    assert meta_bracket.episode_list == list(range(25, 37))

    meta_spaced = _parse_both_modes(
        "Show S01E01 E10 1080p",
        custom_words=["S01 <> 1080p >> EP+1"],
        use_rust=use_rust,
    )
    assert meta_spaced.episode_list == list(range(2, 12))


@pytest.mark.parametrize("use_rust", [True, False])
def test_subtitle_episode_offset_works_in_both_paths(use_rust: bool):
    """主标题无集号仅副标题含集号时，Rust 与 Python 回退路径均应正确执行副标题偏移。"""
    meta = _parse_both_modes(
        "BLEACH.TYBW.2024.1080p",
        subtitle="死神 千年血战篇 第2季 第8集",
        custom_words=[r"BLEACH\.TYBW => BLEACH && BLEACH <> 1080p >> EP+40"],
        use_rust=use_rust,
    )
    assert meta.begin_season == 2
    assert meta.begin_episode == 48


@pytest.mark.parametrize("use_rust", [True, False])
@pytest.mark.parametrize(
    ("title", "attr_name", "expected_id"),
    [
        ("X 01 [anilist=154587] 1080p", "anilistid", 154587),
        ("Frieren {[anilistid=154587;type=tv;s=1]} E01", "anilistid", 154587),
        ("X 01 [bangumi=400602] 1080p", "bangumiid", 400602),
        ("葬送的芙莉莲 {[bangumiid=400602;type=tv;s=1]} E01", "bangumiid", 400602),
    ],
)
def test_explicit_anilist_and_bangumi_ids_populated_on_metabase(
    use_rust: bool, title: str, attr_name: str, expected_id: int
):
    """显式 [anilist=...] / [bangumi=...] 标签必须在 Rust+Python 双端写回强类型 ID。"""
    meta = _parse_both_modes(title, use_rust=use_rust)
    assert getattr(meta, attr_name) == expected_id


@pytest.mark.parametrize("use_rust", [True, False])
def test_metainfo_path_inherits_bangumi_id_field(use_rust: bool):
    """路径识别合并父目录时应同步继承 bangumiid / anilistid 强类型字段。"""
    meta = _parse_path_both_modes(
        Path("/anime/葬送的芙莉莲 [bangumi=400602]/Frieren.S01E01.mkv"),
        use_rust=use_rust,
    )
    assert meta.bangumiid == 400602


# ---------------------------------------------------------------------------
# 3. 奇葩标题、小数集、无前导零季号、千集长番、模板清洗与字符串归一化
# ---------------------------------------------------------------------------


@pytest.mark.parametrize("use_rust", [True, False])
@pytest.mark.parametrize(
    ("title", "expected_season", "expected_episode", "expected_name"),
    [
        ("Mushoku.Tensei.Season.2.E01.1080p.WEB-DL.mkv", 2, 1, "Mushoku Tensei"),
        ("Show.Name.Season.2.1080p.WEB-DL", 2, None, "Show Name"),
        ("Show.Name.Season 12 E01 1080p", 12, 1, "Show Name"),
        ("Mushoku.Tensei.Season.2.Cour.2.E01.1080p.mkv", 2, 1, "Mushoku Tensei"),
    ],
)
def test_plain_season_number_without_leading_zero_recognized(
    use_rust: bool, title: str, expected_season: int, expected_episode, expected_name: str
):
    """无前导零且无前置年份的 Season N 季号应在 Rust+Python 双端准确识别。"""
    meta = _parse_both_modes(title, use_rust=use_rust)
    assert meta.begin_season == expected_season
    assert meta.begin_episode == expected_episode
    assert meta.name == expected_name


@pytest.mark.parametrize("use_rust", [True, False])
@pytest.mark.parametrize(
    "title",
    [
        "Show.Name.S01E13.5.1080p.WEB-DL.mkv",
        "[SubGroup] Show Name - 08.5 [1080p].mkv",
        "Show.Name.EP13.5.1080p.mkv",
    ],
)
def test_decimal_recap_episodes_never_impersonate_integer_episodes(
    use_rust: bool, title: str
):
    """小数集/总集篇不得截断冒充正片整数集 E13 / E08。"""
    meta = _parse_both_modes(title, use_rust=use_rust)
    assert meta.begin_episode is None
    assert meta.episode_list == []


@pytest.mark.parametrize("use_rust", [True, False])
@pytest.mark.parametrize(
    ("path_str", "expected_name", "expected_year"),
    [
        ("/downloads/1917 (2019)/1917.mkv", "1917", "2019"),
        ("/downloads/2012 (2009)/2012.mkv", "2012", "2009"),
        ("/downloads/300 (2006)/300.mkv", "300", "2006"),
        ("/downloads/9 (2009)/9.mkv", "9", "2009"),
    ],
)
def test_numeric_movie_files_in_movie_parent_not_misclassified_as_tv(
    use_rust: bool, path_str: str, expected_name: str, expected_year: str
):
    """位于含年份电影父目录的纯数字电影文件不应被误判为电视剧第 N 集。"""
    meta = _parse_path_both_modes(Path(path_str), use_rust=use_rust)
    assert meta.type == MediaType.MOVIE
    assert meta.name == expected_name
    assert meta.year == expected_year
    assert meta.begin_episode is None


@pytest.mark.parametrize("use_rust", [True, False])
def test_weird_titles_remux_thousands_trilogy_and_resolution_guard(use_rust: bool):
    """覆盖 UHD BluRay REMUX、千集长番、连播、三部曲合集、首方括号片名、Steins;Gate 0 与分辨率防误吃。"""
    # UHD BluRay REMUX 双端保留 REMUX
    remux = _parse_both_modes(
        "Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.mkv", use_rust=use_rust
    )
    assert remux.resource_type == "UHD BluRay REMUX"

    # 千集长番方括号范围
    one_piece = _parse_both_modes("One Piece [1001-1150] 1080p", use_rust=use_rust)
    assert one_piece.begin_episode == 1001
    assert one_piece.end_episode == 1150
    assert one_piece.total_episode == 150
    assert one_piece.name == "One Piece"

    # E01+E02 不丢 E01，EP01~EP12 不污染片名，[1-12合集+OVA] 正确提取
    plus_ep = _parse_both_modes("Show E01+E02 1080p", use_rust=use_rust)
    assert plus_ep.episode_list == [1, 2]
    tilde_ep = _parse_both_modes("某番剧 EP01~EP12 1080p", use_rust=use_rust)
    assert tilde_ep.name == "某番剧"
    assert tilde_ep.episode_list == list(range(1, 13))
    pack_ep = _parse_both_modes("某番剧 [1-12合集+OVA] 1080p", use_rust=use_rust)
    assert pack_ep.type == MediaType.TV
    assert pack_ep.episode_list == list(range(1, 13))

    # 2001-2003 Trilogy 拦截为合集且不截断成 2001 单电影
    trilogy = _parse_both_modes(
        "The.Lord.of.the.Rings.2001-2003.Trilogy.Extended.1080p",
        use_rust=use_rust,
    )
    assert trilogy.type == MediaType.COLLECTION
    assert trilogy.year is None

    # [Oshi no Ko] S01E01 保留片名与分辨率；Steins;Gate 0 保留末尾 0
    oshi = _parse_both_modes("[Oshi no Ko] S01E01 1080p", use_rust=use_rust)
    assert oshi.name == "Oshi No Ko"
    assert oshi.begin_season == 1
    assert oshi.begin_episode == 1
    assert oshi.resource_pix == "1080p"

    steins = _parse_both_modes("Steins;Gate 0 S01E01 1080p", use_rust=use_rust)
    assert steins.en_name == "Steins Gate 0"

    # Show - S01E01 - 2160p / 1080p 不把分辨率数字吃进集号
    dash_4k = _parse_both_modes("Show - S01E01 - 2160p.mkv", use_rust=use_rust)
    assert dash_4k.episode_list == [1]
    assert dash_4k.resource_pix == "2160p"
    dash_hd = _parse_both_modes("Show - S01E01 - 1080p.mkv", use_rust=use_rust)
    assert dash_hd.episode_list == [1]
    assert dash_hd.resource_pix == "1080p"


def test_template_context_sanitizes_title_year_and_keeps_e00_episode_info():
    """TemplateContextBuilder 中 title_year 应清洗 '/' 防路径注入，E00 应保留集标题和首播日。"""
    mediainfo = MediaInfo(
        title="Fate/stay night [Heaven's Feel]",
        year="2017",
        type=MediaType.TV,
    )
    meta = MetaInfo("Fate.S00E00.1080p.mkv")
    meta.begin_season = 0
    meta.begin_episode = 0
    context = TemplateContextBuilder().build(
        meta=meta,
        mediainfo=mediainfo,
        episodes_info=[
            TmdbEpisode(episode_number=0, name="序章", air_date="2017-10-14")
        ],
    )
    assert "/" not in context["title_year"]
    assert "Fate／stay night" in context["title_year"]
    assert context["episode_title"] == "序章"
    assert context["episode_date"] == "2017-10-14"


def test_string_clear_upper_strips_latin_diacritics_zero_width_and_emoji():
    """clear_upper 应剥离拉丁变音符、零宽字符与 Emoji，同时保持日文假名浊音完整。"""
    assert StringUtils.clear_upper("Amélie") == StringUtils.clear_upper("Amelie") == "AMELIE"
    assert StringUtils.clear_upper("Léon") == StringUtils.clear_upper("Leon") == "LEON"
    assert StringUtils.clear_upper("Pokémon") == StringUtils.clear_upper("Pokemon") == "POKEMON"
    assert StringUtils.clear_upper("三\u200d\u2060体") == "三体"
    assert StringUtils.clear_upper("🔥电影名🎬") == "电影名"
    # 日文浊音假名不可被 NFKD 破坏
    assert StringUtils.clear_upper("オタクに優しいギャルはいない!?") == "オタクに優しいギャルはいない"

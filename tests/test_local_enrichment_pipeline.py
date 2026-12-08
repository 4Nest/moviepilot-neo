"""
本地全链路缺参补齐打通、伴随字幕同步与 TransHandler 命名边界综合回归测试。

覆盖范围：
1. TransferChain.do_transfer：
   - 本地蓝光 BDMV 原盘目录放行调用 enrich_meta_from_mediainfo(is_bluray_dir=True)；
   - 外部显式传 meta（do_transfer(meta=...)）整理目录时复用 inherited_meta_map 并同步伴随字幕与订阅自定义识别词；
   - 伴随字幕失配三类 P0：
     a) __is_same_media_meta 对 begin_season=None 与 1 视为兼容（拒绝 None vs 2 / 0）；
     b) 异名伴随字幕调用 sync_companion_tech_meta(..., override_physical=True) 覆盖冲突物理/发行标签，100% 同前缀；
     c) __get_subtitle_media_stem 兼容常见动漫非点分隔尾缀（[CHS]/[CHT]/[简日]/[繁日]/[GB]/[BIG5]/_sc/_tc/_chs/_cht 等），
        单字幕入口在严格 stem 未命中时回退 __is_same_media_meta 匹配同目录唯一主视频。
2. 本地三大未接入入口打通：
   - /storage/rename（recursive=True）：先处理主视频并执行 L1+L2 补齐，同步同目录伴随字幕（含多语不碰撞与本地 BDMV 子目录）；
   - /transfer/name 与 /transfer/name/preview：本地真实视频/BDMV/伴随字幕按需执行 L1+L2，预览与真实整理 100% 一致；
   - /transfer/manual 多选批量 move（视频+字幕，含反序与异名冲突字幕）：move 走主视频后伴随字幕仍与主视频 100% 同前缀。
3. app/monitor/dispatcher.py：
   - 本地监控触发主视频开启 sync_extra_files=True，且主视频 move 后延迟/异名伴随字幕可承接近期缓存元数据。
4. app/modules/filemanager/transhandler.py：
   - 无集号时 ``{{title}} - {{season_episode}} {{edition}}`` 不残留 `` -  `` 双空格；
   - 超长电影名（>208B）在 ``(year) HDR 2160p ...``（年份后空格/点分隔）完整模板下截断保尾，完整保留 (year) 与技术参数。
"""

from __future__ import annotations

from pathlib import Path
import shutil
import subprocess
from types import SimpleNamespace
from unittest.mock import patch

import pytest

from app.api.endpoints import storage as storage_endpoint
from app.api.endpoints import transfer as transfer_endpoint
from app.chain.transfer import JobManager, TransferChain
from app.core.config import settings
from app.core.context import Context, MediaInfo
from app.core.meta import MetaBase
from app.core.metainfo import MetaInfo, MetaInfoPath
from app.db.models.downloadhistory import DownloadHistory
from app.helper import mediainfo_probe as probe_mod
from app.helper.message import TemplateContextBuilder
from app.modules.filemanager.storages.local import LocalStorage
from app.modules.filemanager.transhandler import TransHandler
from app.monitor.dispatcher import TransferDispatcher
from app.schemas import FileItem, ManualTransferItem, TransferDirectoryConf
from app.schemas.types import MediaType

FULL_MOVIE_TPL = (
    "{{title}}{% if year %} ({{year}}){% endif %}"
    "/{{title}}{% if year %} ({{year}}){% endif %}"
    "{% if edition %} {{edition}}{% endif %}"
    "{% if videoFormat %} {{videoFormat}}{% endif %}"
    "{% if videoCodec %} {{videoCodec}}{% endif %}"
    "{% if audioCodec %} {{audioCodec}}{% endif %}"
    "{% if releaseGroup %}-{{releaseGroup}}{% endif %}{{fileExt}}"
)

FULL_TV_TPL = (
    "{{title}}{% if year %} ({{year}}){% endif %}/Season {{season}}"
    "/{{title}} - {{season_episode}}"
    "{% if edition %} {{edition}}{% endif %}"
    "{% if videoFormat %} {{videoFormat}}{% endif %}"
    "{% if videoCodec %} {{videoCodec}}{% endif %}"
    "{% if audioCodec %} {{audioCodec}}{% endif %}"
    "{% if releaseGroup %}-{{releaseGroup}}{% endif %}{{fileExt}}"
)


def _local_fileitem(path: Path, item_type: str = "file") -> FileItem:
    """根据本地路径构造 FileItem。"""
    is_dir = item_type == "dir"
    return FileItem(
        storage="local",
        path=path.as_posix(),
        type="dir" if is_dir else "file",
        name=path.name,
        basename=path.name if is_dir else path.stem,
        extension=None if is_dir else (path.suffix.lstrip(".") or None),
        size=0 if is_dir or not path.exists() else path.stat().st_size,
    )


def _make_chain() -> TransferChain:
    """构造不启动后台线程的轻量 TransferChain。"""
    chain = object.__new__(TransferChain)
    chain.jobview = JobManager()
    chain._media_exts = list(settings.RMT_MEDIAEXT or [])
    chain._subtitle_exts = list(settings.RMT_SUBEXT or [])
    chain._audio_exts = list(settings.RMT_AUDIOEXT or [])
    chain._allowed_exts = chain._media_exts + chain._audio_exts + chain._subtitle_exts
    chain._success_target_files = {}
    chain._scrape_batches = {}
    return chain


def _stub_empty_db_ops(monkeypatch: pytest.MonkeyPatch) -> None:
    """隔离测试中的数据库历史与系统配置查询。"""
    monkeypatch.setattr(
        "app.chain.transfer.TransferHistoryOper",
        lambda: SimpleNamespace(
            get_by_src=lambda src, storage=None: None,
            get_by_dest=lambda dest, storage=None: None,
            get_by_type_tmdbid=lambda **kw: None,
        ),
    )
    monkeypatch.setattr(
        "app.chain.transfer.DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda h: None,
            get_file_by_fullpath=lambda p: None,
            get_files_by_savepath=lambda p: [],
            get_by_path=lambda p: None,
        ),
    )
    monkeypatch.setattr(
        "app.chain.transfer.SystemConfigOper",
        lambda: SimpleNamespace(get=lambda key: None),
    )


# ==================== 1. TransferChain: BDMV 原盘放行与显式 meta 目录字幕 ====================


def test_do_transfer_allows_bluray_dir_to_invoke_mediainfo_probe(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """do_transfer 不得再因 not is_bluray_dir 拦掉本地 BDMV 原盘目录的 L2 探测调用。"""
    bdmv_root = tmp_path / "Avatar (2009)"
    stream_dir = bdmv_root / "BDMV" / "STREAM"
    stream_dir.mkdir(parents=True)
    (stream_dir / "00001.m2ts").write_bytes(b"fake-m2ts-data" * 16)

    chain = _make_chain()
    bdmv_item = _local_fileitem(bdmv_root, item_type="dir")
    _stub_empty_db_ops(monkeypatch)
    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [(bdmv_item, True)],
    )
    monkeypatch.setattr(chain, "_TransferChain__put_to_jobview", lambda task: True)
    monkeypatch.setattr(chain, "_TransferChain__register_scrape_batch_task", lambda task: None)
    monkeypatch.setattr(chain, "_TransferChain__close_scrape_batch", lambda batch_id: None)
    monkeypatch.setattr("app.chain.transfer.is_mediainfo_probe_enabled", lambda: True)

    probe_calls: list[tuple[str, bool]] = []

    def fake_enrich(meta, fileitem, *, is_bluray_dir=False, rename_formats=None, enabled=None, **_kw):
        probe_calls.append((fileitem.path, is_bluray_dir))
        meta.resource_type = "BluRay"
        meta.resource_pix = "2160p"
        meta.video_encode = "H265 10bit"
        meta.resource_effect = "HDR"
        return ["resource_type", "resource_pix", "video_encode", "resource_effect"]

    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_mediainfo", fake_enrich)

    captured_tasks = []
    monkeypatch.setattr(
        chain,
        "_TransferChain__handle_transfer",
        lambda task, callback=None, **_kw: captured_tasks.append(task) or (True, ""),
    )

    state, errmsg = chain.do_transfer(
        fileitem=bdmv_item,
        background=False,
    )
    assert state is True, errmsg
    assert probe_calls == [(bdmv_item.path, True)]
    assert len(captured_tasks) == 1
    assert captured_tasks[0].meta.resource_type == "BluRay"
    assert captured_tasks[0].meta.resource_pix == "2160p"
    assert captured_tasks[0].meta.resource_effect == "HDR"


def test_do_transfer_with_explicit_meta_syncs_dir_subtitles_and_custom_words(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """外部显式传 meta 整理目录时，伴随字幕须继承主视频 L1+L2 补全参数，且下载历史解析不漏订阅识别词。"""
    src_dir = tmp_path / "Dune"
    src_dir.mkdir()
    video_path = src_dir / "Dune.2021.mkv"
    same_sub_path = src_dir / "Dune.2021.chs.srt"
    diff_sub_path = src_dir / "Dune.2021.1080p.BluRay.cht.srt"
    for p in (video_path, same_sub_path, diff_sub_path):
        p.write_bytes(b"payload")

    dir_item = _local_fileitem(src_dir, item_type="dir")
    video_item = _local_fileitem(video_path)
    same_sub_item = _local_fileitem(same_sub_path)
    diff_sub_item = _local_fileitem(diff_sub_path)

    chain = _make_chain()
    _stub_empty_db_ops(monkeypatch)

    fake_history = DownloadHistory(
        id=10,
        path=src_dir.as_posix(),
        torrent_name="Dune.2021.WEB-DL-ADWeb",
        torrent_description="",
        custom_words="CUSTOM_TEST_WORD",
        download_hash="hash-explicit-meta",
    )
    monkeypatch.setattr(
        "app.chain.transfer.DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda h: fake_history,
            get_file_by_fullpath=lambda p: None,
            get_files_by_savepath=lambda p: [],
            get_by_path=lambda p: fake_history,
        ),
    )
    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [
            (video_item, False),
            (same_sub_item, False),
            (diff_sub_item, False),
        ],
    )
    monkeypatch.setattr(chain, "_TransferChain__put_to_jobview", lambda task: True)
    monkeypatch.setattr(chain, "_TransferChain__register_scrape_batch_task", lambda task: None)
    monkeypatch.setattr(chain, "_TransferChain__close_scrape_batch", lambda batch_id: None)
    monkeypatch.setattr("app.chain.transfer.is_mediainfo_probe_enabled", lambda: True)

    seen_custom_words: list[list[str] | None] = []
    probe_count = 0

    def fake_l1(meta, history, *, custom_words=None, cache=None):
        seen_custom_words.append(custom_words)
        meta.resource_type = "WEB-DL"
        meta.resource_team = "ADWeb"
        return ["resource_type", "resource_team"]

    def fake_l2(meta, fileitem, *, is_bluray_dir=False, rename_formats=None, enabled=None, **_kw):
        nonlocal probe_count
        probe_count += 1
        meta.resource_pix = "2160p"
        meta.resource_effect = "HDR"
        meta.video_encode = "H265 10bit"
        meta.audio_encode = "DDP 5.1"
        return ["resource_pix", "resource_effect", "video_encode", "audio_encode"]

    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_download_history", fake_l1)
    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_mediainfo", fake_l2)

    tasks_by_name: dict[str, MetaBase] = {}
    monkeypatch.setattr(
        chain,
        "_TransferChain__handle_transfer",
        lambda task, callback=None, **_kw: tasks_by_name.__setitem__(
            task.fileitem.name, task.meta
        )
        or (True, ""),
    )

    external_meta = MetaInfo("Dune.2021.mkv")
    state, errmsg = chain.do_transfer(
        fileitem=dir_item,
        meta=external_meta,
        background=False,
        sync_extra_files=False,
    )
    assert state is True, errmsg
    # 主视频仅探测一次，主循环直接复用 inherited_meta_map
    assert probe_count == 1
    assert seen_custom_words and all(w == ["CUSTOM_TEST_WORD"] for w in seen_custom_words)
    assert set(tasks_by_name.keys()) == {
        video_path.name,
        same_sub_path.name,
        diff_sub_path.name,
    }
    for name, task_meta in tasks_by_name.items():
        assert task_meta.resource_pix == "2160p", f"{name} 丢失 L2 分辨率"
        assert task_meta.resource_effect == "HDR", f"{name} 丢失 L2 特效"
        assert task_meta.video_encode == "H265 10bit", f"{name} 丢失 L2 编码"
        assert task_meta.resource_type == "WEB-DL", f"{name} 丢失 L1 来源"
        assert task_meta.resource_team == "ADWeb", f"{name} 丢失 L1 制作组"


# ==================== 2. 伴随字幕失配三类 P0 ====================


def test_is_same_media_meta_handles_implicit_season_one_compatibility() -> None:
    """begin_season=None（无显式季号）与 begin_season=1 视为兼容，但拒绝 None vs 2 / 0。"""
    anime_video = MetaInfo("[LoliHouse] Frieren - 01 [1080p].mkv")
    s01_sub = MetaInfo("Frieren - S01E01.chs.ass")
    s02_sub = MetaInfo("Frieren - S02E01.chs.ass")
    sp_sub = MetaInfo("Frieren - S00E01.chs.ass")

    assert anime_video.begin_season is None
    assert s01_sub.begin_season == 1
    assert TransferChain.is_same_media_meta(anime_video, s01_sub) is True
    assert TransferChain.is_same_media_meta(s01_sub, anime_video) is True
    assert TransferChain.is_same_media_meta(anime_video, s02_sub) is False
    assert TransferChain.is_same_media_meta(anime_video, sp_sub) is False


@pytest.mark.parametrize(
    ("video_name", "sub_name", "expected_stem"),
    [
        ("01.mkv", "01[简日].ass", "01"),
        (
            "[LoliHouse] Frieren - 01 [1080p].mkv",
            "[LoliHouse] Frieren - 01 [1080p][CHS].ass",
            "[lolihouse] frieren - 01 [1080p]",
        ),
        (
            "[LoliHouse] Frieren - 01 [1080p].mkv",
            "[LoliHouse] Frieren - 01 [1080p] [CHT].ass",
            "[lolihouse] frieren - 01 [1080p]",
        ),
        (
            "[LoliHouse] Frieren - 01 [1080p].mkv",
            "[LoliHouse] Frieren - 01 [1080p][繁日].ass",
            "[lolihouse] frieren - 01 [1080p]",
        ),
        (
            "[LoliHouse] Frieren - 01 [1080p].mkv",
            "[LoliHouse] Frieren - 01 [1080p][GB].ass",
            "[lolihouse] frieren - 01 [1080p]",
        ),
        (
            "[LoliHouse] Frieren - 01 [1080p].mkv",
            "[LoliHouse] Frieren - 01 [1080p][BIG5].ass",
            "[lolihouse] frieren - 01 [1080p]",
        ),
        ("Frieren - 01.mkv", "Frieren - 01_sc.ass", "frieren - 01"),
        ("Frieren - 01.mkv", "Frieren - 01_tc.ass", "frieren - 01"),
        ("Frieren - 01.mkv", "Frieren - 01_chs.ass", "frieren - 01"),
        ("Frieren - 01.mkv", "Frieren - 01_cht.ass", "frieren - 01"),
        ("Frieren - 01.mkv", "Frieren - 01_sc_jp.ass", "frieren - 01"),
        ("Frieren - 01.mkv", "Frieren - 01-chs.ass", "frieren - 01"),
        # 回归保护：片名自身带地区短横 -HK 且字幕同名时精确命中不误剥离
        ("Movie-HK.mkv", "Movie-HK.srt", "movie-hk"),
    ],
)
def test_anime_non_dot_subtitle_stem_matching(
    video_name: str, sub_name: str, expected_stem: str
) -> None:
    """__get_subtitle_media_stem 与 match_related_main_fileitem 应兼容常见动漫非点分隔字幕尾缀。"""
    video_item = _local_fileitem(Path("/downloads") / video_name)
    sub_item = _local_fileitem(Path("/downloads") / sub_name)

    assert TransferChain.get_subtitle_media_stem(sub_item) == expected_stem
    matched = TransferChain.match_related_main_fileitem(sub_item, [video_item])
    assert matched is not None
    assert matched.path == video_item.path


def test_conflict_subtitle_and_single_fallback_sync(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """
    1) 目录整理中异名冲突标签字幕（1080p.BluRay vs 主视频 L2 HDR 2160p H265）与不同季号/制作组动漫字幕
       均以主视频权威字段覆盖，落盘 100% 同前缀；
    2) 单字幕入口严格 stem 未命中时回退 __is_same_media_meta 匹配同目录唯一主视频并同步技术参数。
    """
    src_dir = tmp_path / "Interstellar"
    src_dir.mkdir()
    video_path = src_dir / "Interstellar.2014.mkv"
    conflict_sub_path = src_dir / "Interstellar.2014.1080p.BluRay.chs.srt"
    video_path.write_bytes(b"video")
    conflict_sub_path.write_bytes(b"sub")

    video_item = _local_fileitem(video_path)
    conflict_sub_item = _local_fileitem(conflict_sub_path)
    dir_item = _local_fileitem(src_dir, item_type="dir")

    chain = _make_chain()
    _stub_empty_db_ops(monkeypatch)
    monkeypatch.setattr("app.chain.transfer.is_mediainfo_probe_enabled", lambda: True)

    def fake_l2(meta, fileitem, *, is_bluray_dir=False, rename_formats=None, enabled=None, **_kw):
        meta.resource_pix = "2160p"
        meta.resource_effect = "HDR"
        meta.video_encode = "H265 10bit"
        meta.audio_encode = "DDP 5.1"
        return ["resource_pix", "resource_effect", "video_encode", "audio_encode"]

    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_mediainfo", fake_l2)
    monkeypatch.setattr(chain, "_TransferChain__put_to_jobview", lambda task: True)
    monkeypatch.setattr(chain, "_TransferChain__register_scrape_batch_task", lambda task: None)
    monkeypatch.setattr(chain, "_TransferChain__close_scrape_batch", lambda batch_id: None)

    # 场景 A：目录整理（sync_extra_files=False 仍应对目录内已纳入整理的异名字幕同步主视频技术字段）
    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [(video_item, False), (conflict_sub_item, False)],
    )
    dir_tasks: dict[str, MetaBase] = {}
    monkeypatch.setattr(
        chain,
        "_TransferChain__handle_transfer",
        lambda task, callback=None, **_kw: dir_tasks.__setitem__(
            task.fileitem.name, task.meta
        )
        or (True, ""),
    )

    state, errmsg = chain.do_transfer(
        fileitem=dir_item,
        background=False,
        sync_extra_files=False,
    )
    assert state is True, errmsg

    media = MediaInfo(type=MediaType.MOVIE, title="星际穿越", year="2014", tmdb_id=157336)
    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        v_rendered = TransHandler.get_rename_path(
            FULL_MOVIE_TPL,
            TemplateContextBuilder().build(
                meta=dir_tasks[video_path.name], mediainfo=media, file_extension=".mkv"
            ),
        )
        s_rendered = TransHandler.get_rename_path(
            FULL_MOVIE_TPL,
            TemplateContextBuilder().build(
                meta=dir_tasks[conflict_sub_path.name], mediainfo=media, file_extension=".srt"
            ),
        )
    assert v_rendered.stem == s_rendered.stem
    assert "BluRay" not in s_rendered.name
    assert "1080p" not in s_rendered.name
    assert "2160p" in s_rendered.name
    assert "HDR" in s_rendered.name

    # 场景 B：单字幕入口（仅传入异名冲突字幕），回退 __is_same_media_meta 匹配同目录主视频
    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: [(conflict_sub_item, False)],
    )
    monkeypatch.setattr(
        "app.chain.transfer.StorageChain",
        lambda: SimpleNamespace(
            get_parent_item=lambda fi: dir_item,
            list_files=lambda fi, recursion=False: [video_item, conflict_sub_item],
        ),
    )
    single_tasks: list[MetaBase] = []
    monkeypatch.setattr(
        chain,
        "_TransferChain__handle_transfer",
        lambda task, callback=None, **_kw: single_tasks.append(task.meta) or (True, ""),
    )
    state_single, err_single = chain.do_transfer(
        fileitem=conflict_sub_item,
        background=False,
        sync_extra_files=False,
    )
    assert state_single is True, err_single
    assert len(single_tasks) == 1
    assert single_tasks[0].resource_pix == "2160p"
    assert single_tasks[0].resource_effect == "HDR"
    assert single_tasks[0].resource_type is None

    # 场景 C：动漫季号 None vs 1 + 制作组/编码冲突字幕（[LoliHouse] vs [ANi][AVC]）
    anime_dir = tmp_path / "Frieren"
    anime_dir.mkdir()
    ep_video = anime_dir / "[LoliHouse] Frieren - 01 [1080p].mkv"
    ep_sub_s01 = anime_dir / "Frieren - S01E01.chs.ass"
    ep_sub_ani = anime_dir / "[ANi] Frieren - 01 [1080p][AVC].sc.ass"
    for p in (ep_video, ep_sub_s01, ep_sub_ani):
        p.write_bytes(b"anime")
    anime_items = [
        (_local_fileitem(ep_video), False),
        (_local_fileitem(ep_sub_s01), False),
        (_local_fileitem(ep_sub_ani), False),
    ]
    monkeypatch.setattr(
        chain,
        "_TransferChain__get_trans_fileitems",
        lambda fileitem, predicate: anime_items,
    )
    anime_tasks: dict[str, MetaBase] = {}
    monkeypatch.setattr(
        chain,
        "_TransferChain__handle_transfer",
        lambda task, callback=None, **_kw: anime_tasks.__setitem__(
            task.fileitem.name, task.meta
        )
        or (True, ""),
    )
    state_anime, err_anime = chain.do_transfer(
        fileitem=_local_fileitem(anime_dir, item_type="dir"),
        background=False,
        sync_extra_files=False,
    )
    assert state_anime is True, err_anime
    tv_media = MediaInfo(type=MediaType.TV, title="葬送的芙莉莲", year="2023", tmdb_id=209867)
    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        v_stem = TransHandler.get_rename_path(
            FULL_TV_TPL,
            TemplateContextBuilder().build(
                meta=anime_tasks[ep_video.name], mediainfo=tv_media, file_extension=".mkv"
            ),
        ).stem
        for sub_file in (ep_sub_s01, ep_sub_ani):
            s_stem = TransHandler.get_rename_path(
                FULL_TV_TPL,
                TemplateContextBuilder().build(
                    meta=anime_tasks[sub_file.name], mediainfo=tv_media, file_extension=".ass"
                ),
            ).stem
            assert s_stem == v_stem, f"{sub_file.name} 渲染前缀与主视频不一致：{s_stem} != {v_stem}"


# ==================== 3. /storage/rename (recursive=True) ====================


def test_storage_rename_recursive_enriches_video_and_syncs_subtitles_and_bdmv(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """
    /storage/rename recursive=True：
    1) 即使字幕排在主视频之前，也应先处理主视频并执行 L1+L2 补齐；
    2) 多语同名字幕、动漫非点分隔字幕、异名冲突字幕均同步主视频完整技术参数且保留语言后缀互不撞名；
    3) 本地 BDMV 子目录走 is_bluray_dir=True 补齐。
    """
    work_dir = tmp_path / "Dune"
    work_dir.mkdir()
    video_path = work_dir / "沙丘.mkv"
    zh_sub_path = work_dir / "沙丘.zh.srt"
    en_sub_path = work_dir / "沙丘.en.srt"
    anime_sub_path = work_dir / "沙丘[CHS].ass"
    conflict_sub_path = work_dir / "Dune.2021.1080p.BluRay.cht.srt"
    bdmv_dir = work_dir / "Avatar (2009)"
    (bdmv_dir / "BDMV" / "STREAM").mkdir(parents=True)
    (bdmv_dir / "BDMV" / "STREAM" / "00001.m2ts").write_bytes(b"bdmv")
    for p in (video_path, zh_sub_path, en_sub_path, anime_sub_path, conflict_sub_path):
        p.write_bytes(b"data")

    movie_media = MediaInfo(type=MediaType.MOVIE, title="沙丘", year="2021", tmdb_id=438631)
    bdmv_media = MediaInfo(type=MediaType.MOVIE, title="阿凡达", year="2009", tmdb_id=19995)

    monkeypatch.setattr(storage_endpoint.settings, "MOVIE_RENAME_FORMAT", FULL_MOVIE_TPL)
    monkeypatch.setattr(storage_endpoint.settings, "DEFAULT_SUB", "zh-cn")
    monkeypatch.setattr(storage_endpoint, "is_mediainfo_probe_enabled", lambda: True)
    monkeypatch.setattr("app.chain.transfer.is_mediainfo_probe_enabled", lambda: True)
    monkeypatch.setattr(
        storage_endpoint,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda h: None,
            get_file_by_fullpath=lambda p: None,
            get_files_by_savepath=lambda p: [],
            get_by_path=lambda p: DownloadHistory(
                id=1,
                path=work_dir.as_posix(),
                torrent_name="Dune.2021.WEB-DL-ADWeb",
                torrent_description="",
            )
            if p == work_dir.as_posix()
            else None,
        ),
    )

    bdmv_probe_seen: list[bool] = []

    def fake_l2(meta, fileitem, *, is_bluray_dir=False, rename_formats=None, enabled=None, **_kw):
        if is_bluray_dir:
            bdmv_probe_seen.append(True)
            meta.resource_type = "BluRay"
            meta.resource_pix = "2160p"
            return ["resource_type", "resource_pix"]
        meta.resource_pix = "2160p"
        meta.resource_effect = "HDR"
        meta.video_encode = "H265 10bit"
        meta.audio_encode = "DDP 5.1"
        return ["resource_pix", "resource_effect", "video_encode", "audio_encode"]

    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_mediainfo", fake_l2)

    def fake_recognize_by_path(self, path, obtain_images=False):
        p = Path(path)
        meta = MetaInfoPath(p)
        if "Avatar" in p.name:
            return Context(meta_info=meta, media_info=bdmv_media)
        meta.name = "Dune"
        meta.year = "2021"
        meta.type = MediaType.MOVIE
        return Context(meta_info=meta, media_info=movie_media)

    monkeypatch.setattr(storage_endpoint.MediaChain, "recognize_by_path", fake_recognize_by_path)

    # 刻意把字幕放在视频之前返回，验证排序先处理主视频
    listed_items = [
        _local_fileitem(zh_sub_path),
        _local_fileitem(en_sub_path),
        _local_fileitem(anime_sub_path),
        _local_fileitem(conflict_sub_path),
        _local_fileitem(video_path),
        _local_fileitem(bdmv_dir, item_type="dir"),
    ]
    renamed_map: dict[str, str] = {}
    rename_order: list[str] = []

    monkeypatch.setattr(
        storage_endpoint.StorageChain, "list_files", lambda self, fi: list(listed_items)
    )
    monkeypatch.setattr(
        storage_endpoint.StorageChain,
        "rename_file",
        lambda self, fi, new_name: (
            rename_order.append(fi.name),
            renamed_map.__setitem__(fi.name, new_name),
            True,
        )[-1],
    )

    class _NoopProgress:
        def __init__(self, _key):
            pass

        def start(self):
            pass

        def update(self, **_kw):
            pass

        def end(self):
            pass

    monkeypatch.setattr(storage_endpoint, "ProgressHelper", _NoopProgress)
    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        resp = storage_endpoint.rename(
            fileitem=_local_fileitem(work_dir, item_type="dir"),
            new_name="沙丘 (2021)",
            recursive=True,
        )

    assert resp.success is True, resp.message
    assert bdmv_probe_seen == [True]
    # 主视频必须先于所有伴随字幕完成重命名
    video_idx = rename_order.index("沙丘.mkv")
    for sub_name in (
        "沙丘.zh.srt",
        "沙丘.en.srt",
        "沙丘[CHS].ass",
        "Dune.2021.1080p.BluRay.cht.srt",
    ):
        assert video_idx < rename_order.index(sub_name)

    video_new_name = renamed_map["沙丘.mkv"]
    assert video_new_name == "沙丘 (2021) WEB-DL HDR 2160p H265 10bit DDP 5.1-ADWeb.mkv"
    video_stem = Path(video_new_name).stem

    # 全部伴随字幕 100% 共享主视频前缀，且保留语言标识互不撞名
    assert renamed_map["沙丘.zh.srt"] == f"{video_stem}.default.chi.zh-cn.srt"
    assert renamed_map["沙丘.en.srt"] == f"{video_stem}.eng.srt"
    assert renamed_map["沙丘[CHS].ass"] == f"{video_stem}.default.chi.zh-cn.ass"
    assert renamed_map["Dune.2021.1080p.BluRay.cht.srt"] == f"{video_stem}.zh-tw.srt"
    assert renamed_map["Avatar (2009)"] == "阿凡达 (2009)"


# ==================== 4. /transfer/name 与 /transfer/name/preview ====================


def test_transfer_name_and_preview_enrich_real_local_video_bdmv_and_subtitle(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """
    /transfer/name 与 /transfer/name/preview 在传入本地真实视频、BDMV 目录与伴随字幕时，
    按需执行 L2 补齐（关闭开关或虚拟路径时不探测），让预览与真实整理 100% 一致。
    """
    media_dir = tmp_path / "Dune"
    media_dir.mkdir()
    video_path = media_dir / "沙丘.mkv"
    sub_path = media_dir / "沙丘.zh.srt"
    video_path.write_bytes(b"video-content")
    sub_path.write_bytes(b"sub-content")

    bdmv_dir = tmp_path / "Avatar (2009)"
    (bdmv_dir / "BDMV" / "STREAM").mkdir(parents=True)
    (bdmv_dir / "BDMV" / "STREAM" / "00001.m2ts").write_bytes(b"m2ts")

    dune_media = MediaInfo(type=MediaType.MOVIE, title="沙丘", year="2021", tmdb_id=438631)
    avatar_media = MediaInfo(type=MediaType.MOVIE, title="阿凡达", year="2009", tmdb_id=19995)

    bdmv_dir_tpl = (
        "{{title}}{% if year %} ({{year}}){% endif %}"
        "{% if edition %} {{edition}}{% endif %}"
        "{% if videoFormat %} {{videoFormat}}{% endif %}"
        "/{{title}}{% if year %} ({{year}}){% endif %}"
        "{% if edition %} {{edition}}{% endif %}"
        "{% if videoFormat %} {{videoFormat}}{% endif %}"
        "{% if videoCodec %} {{videoCodec}}{% endif %}"
        "{% if audioCodec %} {{audioCodec}}{% endif %}{{fileExt}}"
    )
    monkeypatch.setattr(transfer_endpoint.settings, "MOVIE_RENAME_FORMAT", bdmv_dir_tpl)
    _stub_empty_db_ops(monkeypatch)
    monkeypatch.setattr(
        transfer_endpoint.DirectoryHelper,
        "get_dir",
        lambda self, media=None, src_path=None: None,
    )

    probe_toggle = {"enabled": True}
    probe_calls: list[tuple[str, bool]] = []
    monkeypatch.setattr(
        "app.chain.transfer.is_mediainfo_probe_enabled",
        lambda: probe_toggle["enabled"],
    )

    def fake_l2(meta, fileitem, *, is_bluray_dir=False, rename_formats=None, enabled=None, **_kw):
        probe_calls.append((fileitem.path, is_bluray_dir))
        if is_bluray_dir:
            meta.resource_type = "BluRay"
            meta.resource_pix = "2160p"
            meta.resource_effect = "HDR"
            return ["resource_type", "resource_pix", "resource_effect"]
        meta.resource_pix = "2160p"
        meta.resource_effect = "HDR"
        meta.video_encode = "H265 10bit"
        meta.audio_encode = "DDP 5.1"
        return ["resource_pix", "resource_effect", "video_encode", "audio_encode"]

    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_mediainfo", fake_l2)

    def fake_recognize_by_path(self, path, obtain_images=False):
        p = Path(path)
        meta = MetaInfoPath(p)
        if "Avatar" in p.name or "阿凡达" in p.name:
            return Context(meta_info=meta, media_info=avatar_media)
        return Context(meta_info=meta, media_info=dune_media)

    def fake_recognize_by_meta(self, meta, source=None):
        text = f"{meta.title or ''} {meta.name or ''}"
        if "Avatar" in text or "阿凡达" in text:
            return avatar_media
        return dune_media

    monkeypatch.setattr(transfer_endpoint.MediaChain, "recognize_by_path", fake_recognize_by_path)
    monkeypatch.setattr(transfer_endpoint.MediaChain, "recognize_by_meta", fake_recognize_by_meta)

    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        # 1) 开启开关：/transfer/name 对本地视频与伴随字幕均产出完整参数
        res_name_video = transfer_endpoint.query_name(path=video_path.as_posix(), filetype="file")
        assert res_name_video.success is True
        assert res_name_video.data["name"] == "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.mkv"

        res_name_sub = transfer_endpoint.query_name(path=sub_path.as_posix(), filetype="file")
        assert res_name_sub.success is True
        assert Path(res_name_sub.data["name"]).stem == Path(res_name_video.data["name"]).stem

        # 2) 开启开关：/transfer/name 对本地 BDMV 目录走 is_bluray_dir=True
        res_name_bdmv = transfer_endpoint.query_name(path=bdmv_dir.as_posix(), filetype="dir")
        assert res_name_bdmv.success is True
        assert res_name_bdmv.data["name"] == "阿凡达 (2009) BluRay HDR 2160p"

        # 3) 开启开关：/transfer/name/preview 与 /transfer/name 100% 一致
        res_preview_video = transfer_endpoint.preview_name(title=video_path.as_posix())
        assert res_preview_video.success is True
        assert res_preview_video.data.file_name == res_name_video.data["name"]

        res_preview_bdmv = transfer_endpoint.preview_name(title=bdmv_dir.as_posix())
        assert res_preview_bdmv.success is True
        assert res_preview_bdmv.data.target_dir == "阿凡达 (2009) BluRay HDR 2160p"

        # 3b) 回归 #309：/transfer/name/preview 对本地异名冲突伴随字幕、.webm 与本地 BDMV 目录
        # 均走 MetaInfoPath（不被父路径前缀污染），且异名冲突字幕预览与 /transfer/name 100% 一致
        deep_dir = tmp_path / "final_verify_worker" / "case51_name_preview"
        deep_dir.mkdir(parents=True)
        deep_video = deep_dir / "沙丘.mkv"
        deep_conflict_sub = deep_dir / "沙丘.1080p.BluRay.chs.srt"
        deep_video.write_bytes(b"video-content")
        deep_conflict_sub.write_bytes(b"sub-content")

        deep_webm_dir = tmp_path / "final_verify_worker" / "case51_webm"
        deep_webm_dir.mkdir(parents=True)
        deep_webm = deep_webm_dir / "沙丘.webm"
        deep_webm.write_bytes(b"webm-content")

        deep_bdmv = tmp_path / "final_verify_worker" / "阿凡达 (2009)"
        (deep_bdmv / "BDMV" / "STREAM").mkdir(parents=True)
        (deep_bdmv / "BDMV" / "STREAM" / "00001.m2ts").write_bytes(b"m2ts")

        sub_meta, sub_src = transfer_endpoint._build_preview_metainfo(
            title=deep_conflict_sub.as_posix(),
            subtitle=None,
            custom_words=None,
        )
        assert sub_src == deep_conflict_sub
        assert sub_meta.name == "沙丘"

        webm_meta, webm_src = transfer_endpoint._build_preview_metainfo(
            title=deep_webm.as_posix(),
            subtitle=None,
            custom_words=None,
        )
        assert webm_src == deep_webm
        assert webm_meta.name == "沙丘"

        bdmv_meta, bdmv_src = transfer_endpoint._build_preview_metainfo(
            title=deep_bdmv.as_posix(),
            subtitle=None,
            custom_words=None,
        )
        assert bdmv_src == deep_bdmv
        assert bdmv_meta.name == "阿凡达"
        assert bdmv_meta.year == "2009"

        res_name_conflict_sub = transfer_endpoint.query_name(
            path=deep_conflict_sub.as_posix(), filetype="file"
        )
        res_preview_conflict_sub = transfer_endpoint.preview_name(
            title=deep_conflict_sub.as_posix()
        )
        assert res_name_conflict_sub.success is True
        assert res_preview_conflict_sub.success is True
        assert res_name_conflict_sub.data["name"] == "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.srt"
        assert res_preview_conflict_sub.data.file_name == res_name_conflict_sub.data["name"]

        res_preview_webm = transfer_endpoint.preview_name(title=deep_webm.as_posix())
        assert res_preview_webm.success is True
        assert "HDR 2160p H265 10bit DDP 5.1" in (res_preview_webm.data.file_name or "")

        res_preview_deep_bdmv = transfer_endpoint.preview_name(title=deep_bdmv.as_posix())
        assert res_preview_deep_bdmv.success is True
        assert res_preview_deep_bdmv.data.target_dir == "阿凡达 (2009) BluRay HDR 2160p"

        # 4) 不存在的虚拟路径与关闭开关时绝不触发 L2 探针
        before_virtual = len(probe_calls)
        res_virtual = transfer_endpoint.preview_name(title="/not_exists/沙丘.mkv")
        assert res_virtual.success is True
        assert res_virtual.data.file_name == "沙丘 (2021).mkv"
        assert len(probe_calls) == before_virtual

        probe_toggle["enabled"] = False
        res_off = transfer_endpoint.query_name(path=video_path.as_posix(), filetype="file")
        assert res_off.success is True
        assert res_off.data["name"] == "沙丘 (2021).mkv"
        assert len(probe_calls) == before_virtual


# ==================== 5. /transfer/manual 多选批量 move（视频+字幕） ====================


def test_manual_transfer_batch_move_keeps_video_and_subtitle_prefix_identical(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """
    真实本地磁盘 /transfer/manual 多选批量 move（含反序 [字幕, 视频] 与异名冲突标签字幕）：
    主视频先被 move 移走后，伴随字幕仍拥有主视频完整 L2 技术参数，与主视频 100% 同前缀。
    """
    src_dir = tmp_path / "downloads" / "Dune"
    lib_dir = tmp_path / "library"
    src_dir.mkdir(parents=True)
    lib_dir.mkdir(parents=True)

    video_path = src_dir / "沙丘.mkv"
    same_sub_path = src_dir / "沙丘.zh.srt"
    conflict_sub_path = src_dir / "Dune.2021.1080p.BluRay.en.srt"
    video_path.write_bytes(b"real-video-bytes")
    same_sub_path.write_bytes(b"real-zh-sub")
    conflict_sub_path.write_bytes(b"real-en-sub")

    monkeypatch.setattr(settings, "MOVIE_RENAME_FORMAT", FULL_MOVIE_TPL)
    monkeypatch.setattr(settings, "DEFAULT_SUB", "zh-cn")
    monkeypatch.setattr("app.chain.transfer.is_mediainfo_probe_enabled", lambda: True)
    _stub_empty_db_ops(monkeypatch)

    dune_media = MediaInfo(type=MediaType.MOVIE, title="沙丘", year="2021", tmdb_id=438631)
    monkeypatch.setattr(
        "app.chain.transfer.MediaChain.recognize_media",
        lambda self, **kw: dune_media,
    )
    monkeypatch.setattr(
        "app.chain.transfer.MediaChain.recognize_by_meta",
        lambda self, meta, **kw: dune_media,
    )
    monkeypatch.setattr(
        "app.chain.transfer.MediaChain.supplement_tmdb_info",
        lambda self, mediainfo, meta: mediainfo,
    )

    def fake_l2(meta, fileitem, *, is_bluray_dir=False, rename_formats=None, enabled=None, **_kw):
        meta.resource_pix = "2160p"
        meta.resource_effect = "HDR"
        meta.video_encode = "H265 10bit"
        meta.audio_encode = "DDP 5.1"
        return ["resource_pix", "resource_effect", "video_encode", "audio_encode"]

    monkeypatch.setattr("app.chain.transfer.enrich_meta_from_mediainfo", fake_l2)

    local_storage = LocalStorage()
    handler = TransHandler()

    # 让 TransferChain().manual_transfer -> do_transfer -> 真实 LocalStorage + TransHandler.transfer_media 执行真实 move
    chain = _make_chain()
    chain.obtain_images = lambda mediainfo: None
    chain._requires_automatic_category = lambda task: False

    def fake_handle_transfer(task, callback=None, **_kw):
        tdir = TransferDirectoryConf(
            name="local-movies",
            storage="local",
            download_path=src_dir.as_posix(),
            library_storage="local",
            library_path=lib_dir.as_posix(),
            transfer_type="move",
            overwrite_mode="always",
            renaming=True,
            scraping=False,
            notify=False,
            library_type_folder=False,
            library_category_folder=False,
        )
        res = handler.transfer_media(
            fileitem=task.fileitem,
            in_meta=task.meta,
            mediainfo=dune_media,
            target_storage="local",
            target_path=lib_dir,
            transfer_type="move",
            overwrite_mode="always",
            source_oper=local_storage,
            target_oper=local_storage,
            preview=task.preview,
        )
        if callback:
            return callback(task, res)
        return res.success, res.message

    chain._TransferChain__handle_transfer = fake_handle_transfer
    chain._TransferChain__default_callback = lambda task, info: (info.success, info.message)
    chain._TransferChain__put_to_jobview = lambda task: True
    chain._TransferChain__register_scrape_batch_task = lambda task: None
    chain._TransferChain__close_scrape_batch = lambda batch_id: None
    chain._TransferChain__start_job_execution = lambda task: None
    chain._TransferChain__finish_job_execution = lambda task: None
    chain._TransferChain__finish_scrape_batch_task = lambda task: None
    chain._TransferChain__get_trans_fileitems = lambda fileitem, predicate: [(fileitem, False)]

    monkeypatch.setattr(transfer_endpoint, "TransferChain", lambda: chain)

    # 刻意把字幕排在视频前面传入 fileitems！
    selected = [
        _local_fileitem(same_sub_path),
        _local_fileitem(conflict_sub_path),
        _local_fileitem(video_path),
    ]

    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        # 1) 先验 preview=True 与后续真实 move 完全一致
        preview_resp = transfer_endpoint.manual_transfer(
            transer_item=ManualTransferItem(
                fileitems=selected,
                target_storage="local",
                target_path=lib_dir.as_posix(),
                transfer_type="move",
                tmdbid=438631,
                type_name="电影",
                preview=True,
            ),
            background=False,
            db=object(),
            _="token",
        )
        assert preview_resp.success is True
        preview_targets = {
            Path(item["source"]).name: Path(item["target"]).name
            for item in preview_resp.data["items"]
        }
        assert preview_targets["沙丘.mkv"] == "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.mkv"
        assert (
            preview_targets["沙丘.zh.srt"]
            == "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.default.chi.zh-cn.srt"
        )
        assert (
            preview_targets["Dune.2021.1080p.BluRay.en.srt"]
            == "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.eng.srt"
        )

        # 2) 执行真实 move（主视频先移离源目录，随后字幕紧跟着移入同目录且 100% 同前缀）
        move_resp = transfer_endpoint.manual_transfer(
            transer_item=ManualTransferItem(
                fileitems=selected,
                target_storage="local",
                target_path=lib_dir.as_posix(),
                transfer_type="move",
                tmdbid=438631,
                type_name="电影",
                preview=False,
            ),
            background=False,
            db=object(),
            _="token",
        )

    assert move_resp.success is True, move_resp.message
    assert not video_path.exists()
    assert not same_sub_path.exists()
    assert not conflict_sub_path.exists()

    dest_movie_dir = lib_dir / "沙丘 (2021)"
    dest_files = sorted(p.name for p in dest_movie_dir.iterdir())
    assert dest_files == [
        "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.default.chi.zh-cn.srt",
        "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.eng.srt",
        "沙丘 (2021) HDR 2160p H265 10bit DDP 5.1.mkv",
    ]


# ==================== 6. Monitor TransferDispatcher ====================


def test_monitor_dispatcher_enables_sync_extra_and_caches_moved_main_meta(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """
    本地目录监控 TransferDispatcher：
    1) 触发主视频整理时传 sync_extra_files=True；
    2) 主视频被 move 移走后，紧接着到达的同目录异名冲突字幕或延迟同名字幕，
       仍可从近期主视频缓存承接主视频 L1+L2 补齐的 meta，绝不缺参失配。
    """
    mon_dir = tmp_path / "monitor" / "Interstellar"
    mon_dir.mkdir(parents=True)
    video_path = mon_dir / "Interstellar.2014.mkv"
    conflict_sub_path = mon_dir / "Interstellar.2014.1080p.BluRay.chs.srt"
    late_same_sub_path = mon_dir / "Interstellar.2014.en.srt"
    video_path.write_bytes(b"video-data")
    conflict_sub_path.write_bytes(b"chs-sub")
    late_same_sub_path.write_bytes(b"en-sub")

    dispatcher = TransferDispatcher(all_exts=[".mkv", ".srt"], cache={})
    monkeypatch.setattr(dispatcher, "_has_transfer_history", lambda storage, src_path: False)

    recorded_calls: list[dict] = []

    class _FakeMonitorTransferChain:
        def enrich_local_path_meta(self, meta, file_path, **_kw):
            meta.resource_pix = "2160p"
            meta.resource_effect = "HDR"
            meta.video_encode = "H265 10bit"
            meta.audio_encode = "DDP 5.1"
            return ["resource_pix", "resource_effect", "video_encode", "audio_encode"]

        def do_transfer(self, **kwargs):
            recorded_calls.append(kwargs)
            # 模拟 move 整理将主视频移离源目录
            item = kwargs["fileitem"]
            if item.path == video_path.as_posix() and video_path.exists():
                video_path.unlink()
            return True, ""

        match_related_main_fileitem = TransferChain.match_related_main_fileitem
        is_same_media_meta = TransferChain.is_same_media_meta
        sync_companion_meta = TransferChain.sync_companion_meta

    monkeypatch.setattr("app.monitor.dispatcher.TransferChain", _FakeMonitorTransferChain)

    # 1) 主视频事件 -> sync_extra_files=True 且主视频随后被移走
    assert dispatcher.handle_file(storage="local", event_path=video_path, file_size=10) is True
    assert not video_path.exists()
    assert recorded_calls[0]["sync_extra_files"] is True
    assert recorded_calls[0]["fileitem"].path == video_path.as_posix()

    # 2) 主视频已离开源目录后，异名冲突字幕到达 -> 承接主视频缓存并覆盖 1080p/BluRay
    assert (
        dispatcher.handle_file(storage="local", event_path=conflict_sub_path, file_size=7)
        is True
    )
    conflict_meta = recorded_calls[1].get("meta")
    assert conflict_meta is not None
    assert conflict_meta.resource_pix == "2160p"
    assert conflict_meta.resource_effect == "HDR"
    assert conflict_meta.video_encode == "H265 10bit"
    assert conflict_meta.resource_type is None

    # 3) 延迟到达的同名字幕 -> 同样承接主视频完整缓存元数据
    assert (
        dispatcher.handle_file(storage="local", event_path=late_same_sub_path, file_size=6)
        is True
    )
    late_meta = recorded_calls[2].get("meta")
    assert late_meta is not None
    assert late_meta.resource_pix == "2160p"
    assert late_meta.resource_effect == "HDR"
    assert late_meta.audio_encode == "DDP 5.1"


# ==================== 7. TransHandler: 无集号双空格与超长电影名保尾截断 ====================


def test_transhandler_removes_double_space_after_dash_when_episode_missing(
    tmp_path: Path,
) -> None:
    """无集号时 ``{{title}} - {{season_episode}} {{edition}} ...`` 不得残留 `` -  `` 双空格。"""
    tpl = (
        "{{title}}/{{title}} - {{season_episode}} {{edition}} {{videoFormat}}"
        "{% if releaseGroup %}-{{releaseGroup}}{% endif %}{{fileExt}}"
    )
    media = MediaInfo(type=MediaType.TV, title="再见爱人", year="2024", tmdb_id=123456)
    meta = MetaInfo("再见爱人.2024.1080p.WEB-DL-ADWeb.mkv")
    meta.begin_season = None
    meta.begin_episode = None

    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        dest = TransHandler.get_rename_path(
            template_string=tpl,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".mkv"
            ),
            path=tmp_path,
        )

    assert " -  " not in dest.name
    assert dest.name == "再见爱人 - WEB-DL 1080p-ADWeb.mkv"

    # 若 edition 与 videoFormat 也为空，应清理尾部孤立短横线
    bare_meta = MetaInfo("再见爱人.mkv")
    bare_meta.begin_season = None
    bare_meta.begin_episode = None
    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        bare_dest = TransHandler.get_rename_path(
            template_string="{{title}}/{{title}} - {{season_episode}} {{edition}}{{fileExt}}",
            rename_dict=TemplateContextBuilder().build(
                meta=bare_meta, mediainfo=media, file_extension=".mkv"
            ),
            path=tmp_path,
        )
    assert bare_dest.name == "再见爱人.mkv"


def test_transhandler_ultra_long_movie_preserves_year_and_space_or_dot_tech_tail(
    tmp_path: Path,
) -> None:
    """
    超长电影名（>208B）在 ``(year) HDR 2160p ...``（年份后空格而非 `` - ``）及点分隔模板下截断时，
    必须保尾保留 ``(year)`` 与完整技术参数，且主视频与伴随复合后缀字幕严格共享同一截断前缀。
    """
    long_title = "超长野生电影标题测试名称" * 9  # 108 汉字 = 324 UTF-8 字节 > 208B
    media = MediaInfo(type=MediaType.MOVIE, title=long_title, year="2024", tmdb_id=555666)
    meta = MetaInfo("Long.Movie.2024.2160p.WEB-DL.HDR.H265.10bit.DDP5.1-ADWeb.mkv")

    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        # 1) 年份后空格分隔完整技术参数模板
        dest_space = TransHandler.get_rename_path(
            template_string=FULL_MOVIE_TPL,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".mkv"
            ),
            path=tmp_path,
        )
        # 同路径配复合语言后缀伴随字幕
        dest_sub = TransHandler.get_rename_path(
            template_string=FULL_MOVIE_TPL,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".default.chi.zh-cn.ass"
            ),
            path=tmp_path,
        )

        # 2) 点分隔模板 .(year).HDR.2160p...
        dot_tpl = (
            "{{title}}.({{year}})/{{title}}.({{year}})"
            ".{{edition|replace(' ', '.')}}.{{videoFormat}}.{{videoCodec|replace(' ', '.')}}{{fileExt}}"
        )
        dest_dot = TransHandler.get_rename_path(
            template_string=dot_tpl,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media, file_extension=".mkv"
            ),
            path=tmp_path,
        )

        # 3) 片名内部自带早期年份 (1999) + 真正末尾年份 (2024) + 空格技术参数
        media_inner_year = MediaInfo(
            type=MediaType.MOVIE,
            title=f"前传 (1999) {'超长副标题描述信息' * 11}",
            year="2024",
            tmdb_id=555667,
        )
        dest_inner = TransHandler.get_rename_path(
            template_string=FULL_MOVIE_TPL,
            rename_dict=TemplateContextBuilder().build(
                meta=meta, mediainfo=media_inner_year, file_extension=".mkv"
            ),
            path=tmp_path,
        )

    assert len(dest_space.name.encode("utf-8")) <= 240
    assert len(dest_sub.name.encode("utf-8")) <= 240
    assert "(2024) WEB-DL HDR 2160p H265 10bit DDP 5.1-ADWeb.mkv" in dest_space.name
    assert dest_sub.name == f"{dest_space.stem}.default.chi.zh-cn.ass"

    assert len(dest_dot.name.encode("utf-8")) <= 240
    assert dest_dot.name.endswith(".(2024).WEB-DL.HDR.2160p.H265.10bit.mkv")

    assert len(dest_inner.name.encode("utf-8")) <= 240
    assert dest_inner.name.endswith("(2024) WEB-DL HDR 2160p H265 10bit DDP 5.1-ADWeb.mkv")


def test_sync_companion_meta_respects_contract_override_physical(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """确认 TransferChain.sync_companion_meta 会调用 mediainfo_probe.sync_companion_tech_meta(..., override_physical=True)。"""
    called: list[bool] = []

    def fake_sync(target, source, *, override_physical=True):
        called.append(override_physical)
        return []

    monkeypatch.setattr(probe_mod, "sync_companion_tech_meta", fake_sync, raising=False)

    main_meta = MetaInfo("Interstellar.2014.2160p.HDR.H265.10bit.DDP5.1.mkv")
    extra_meta = MetaInfo("Interstellar.2014.1080p.BluRay.H264.chs.srt")
    synced = TransferChain.sync_companion_meta(extra_meta, main_meta)

    assert called == [True]
    assert synced.resource_pix == "2160p"
    assert synced.resource_effect == "HDR"
    assert synced.resource_type is None
    assert synced.title == extra_meta.title


# ==================== 8. 真实 ffmpeg + mediainfo 端到端集成验证 ====================


@pytest.mark.skipif(
    not shutil.which("ffmpeg") or not shutil.which("mediainfo"),
    reason="需要本地 ffmpeg 与 mediainfo 执行真实探针全链路端到端验证",
)
def test_real_ffmpeg_mediainfo_bdmv_and_preview_and_storage_rename_end_to_end(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """
    不 mock mediainfo 探针与 sync_companion_tech_meta：
    1) 真实 ffmpeg 生成 BDMV/STREAM/00001.m2ts，验证 do_transfer + /transfer/name + /transfer/name/preview
       全部补齐 BluRay + 1080p + H265 10bit + DDP 5.1；
    2) 真实 ffmpeg 生成裸 MKV + 异名冲突标签中文字幕（Interstellar.2014.1080p.BluRay.chs.srt -> 720p.H264 冲突），
       验证 /storage/rename recursive=True 与 /transfer/name/preview 100% 同步一致。
    """
    probe_mod.clear_mediainfo_probe_cache()

    # 1. 生成真实本地 BDMV 原盘目录
    bdmv_root = tmp_path / "Avatar (2009)"
    stream_dir = bdmv_root / "BDMV" / "STREAM"
    stream_dir.mkdir(parents=True)
    m2ts_path = stream_dir / "00001.m2ts"
    proc_bdmv = subprocess.run(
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
            "-f",
            "mpegts",
            "-y",
            str(m2ts_path),
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    assert proc_bdmv.returncode == 0, proc_bdmv.stderr

    # 2. 生成真实本地裸视频 + 中英文异名冲突字幕
    movie_dir = tmp_path / "DuneReal"
    movie_dir.mkdir()
    mkv_path = movie_dir / "沙丘.mkv"
    conflict_sub = movie_dir / "Dune.2021.720p.BluRay.H264.zh.srt"
    conflict_sub.write_text("1\n00:00:00,000 --> 00:00:01,000\n你好\n", encoding="utf-8")
    proc_mkv = subprocess.run(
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
    assert proc_mkv.returncode == 0, proc_mkv.stderr

    bdmv_full_tpl = (
        "{{title}}{% if year %} ({{year}}){% endif %}"
        "{% if edition %} {{edition}}{% endif %}"
        "{% if videoFormat %} {{videoFormat}}{% endif %}"
        "{% if videoCodec %} {{videoCodec}}{% endif %}"
        "{% if audioCodec %} {{audioCodec}}{% endif %}"
        "/{{title}}{% if year %} ({{year}}){% endif %}"
        "{% if edition %} {{edition}}{% endif %}"
        "{% if videoFormat %} {{videoFormat}}{% endif %}"
        "{% if videoCodec %} {{videoCodec}}{% endif %}"
        "{% if audioCodec %} {{audioCodec}}{% endif %}{{fileExt}}"
    )
    monkeypatch.setattr(settings, "MOVIE_RENAME_FORMAT", bdmv_full_tpl)
    monkeypatch.setattr(settings, "DEFAULT_SUB", "zh-cn")
    monkeypatch.setattr("app.chain.transfer.is_mediainfo_probe_enabled", lambda: True)
    monkeypatch.setattr(storage_endpoint, "is_mediainfo_probe_enabled", lambda: True)
    _stub_empty_db_ops(monkeypatch)
    monkeypatch.setattr(
        storage_endpoint,
        "DownloadHistoryOper",
        lambda: SimpleNamespace(
            get_by_hash=lambda h: None,
            get_file_by_fullpath=lambda p: None,
            get_files_by_savepath=lambda p: [],
            get_by_path=lambda p: None,
        ),
    )
    monkeypatch.setattr(
        transfer_endpoint.DirectoryHelper,
        "get_dir",
        lambda self, media=None, src_path=None: None,
    )

    avatar_media = MediaInfo(type=MediaType.MOVIE, title="阿凡达", year="2009", tmdb_id=19995)
    dune_media = MediaInfo(type=MediaType.MOVIE, title="沙丘", year="2021", tmdb_id=438631)

    def _rec_by_path(self, path, obtain_images=False):
        p = Path(path)
        meta = MetaInfoPath(p)
        if "Avatar" in p.as_posix():
            return Context(meta_info=meta, media_info=avatar_media)
        return Context(meta_info=meta, media_info=dune_media)

    def _rec_by_meta(self, meta, source=None):
        if "Avatar" in (meta.title or "") or "Avatar" in (meta.name or ""):
            return avatar_media
        return dune_media

    monkeypatch.setattr(transfer_endpoint.MediaChain, "recognize_by_path", _rec_by_path)
    monkeypatch.setattr(transfer_endpoint.MediaChain, "recognize_by_meta", _rec_by_meta)
    monkeypatch.setattr(storage_endpoint.MediaChain, "recognize_by_path", _rec_by_path)

    with patch("app.modules.filemanager.transhandler.eventmanager.send_event", return_value=None):
        # A. 真实 BDMV 走 /transfer/name 与 /transfer/name/preview
        res_bdmv_name = transfer_endpoint.query_name(path=bdmv_root.as_posix(), filetype="dir")
        assert res_bdmv_name.success is True
        assert res_bdmv_name.data["name"] == "阿凡达 (2009) BluRay 1080p H265 10bit DDP 5.1"

        res_bdmv_preview = transfer_endpoint.preview_name(title=bdmv_root.as_posix())
        assert res_bdmv_preview.success is True
        assert res_bdmv_preview.data.target_dir == res_bdmv_name.data["name"]

        # B. 真实 BDMV 走 TransferChain.do_transfer
        chain = _make_chain()
        bdmv_item = _local_fileitem(bdmv_root, item_type="dir")
        monkeypatch.setattr(
            chain,
            "_TransferChain__get_trans_fileitems",
            lambda fileitem, predicate: [(bdmv_item, True)],
        )
        monkeypatch.setattr(chain, "_TransferChain__put_to_jobview", lambda task: True)
        monkeypatch.setattr(chain, "_TransferChain__register_scrape_batch_task", lambda task: None)
        monkeypatch.setattr(chain, "_TransferChain__close_scrape_batch", lambda batch_id: None)
        captured_bdmv = []
        monkeypatch.setattr(
            chain,
            "_TransferChain__handle_transfer",
            lambda task, callback=None, **_kw: captured_bdmv.append(task.meta) or (True, ""),
        )
        ok_bdmv, err_bdmv = chain.do_transfer(
            fileitem=bdmv_item,
            mediainfo=avatar_media,
            background=False,
        )
        assert ok_bdmv is True, err_bdmv
        assert captured_bdmv[0].resource_type == "BluRay"
        assert captured_bdmv[0].resource_pix == "1080p"
        assert captured_bdmv[0].video_encode == "H265 10bit"
        assert captured_bdmv[0].audio_encode == "DDP 5.1"

        # C. 真实 MKV + 中英文异名冲突字幕走 /storage/rename recursive=True，并与 /transfer/name/preview 一致
        res_mkv_preview = transfer_endpoint.preview_name(title=mkv_path.as_posix())
        assert res_mkv_preview.success is True
        assert res_mkv_preview.data.file_name == "沙丘 (2021) 1080p H265 10bit DDP 5.1.mkv"

        renamed: dict[str, str] = {}
        monkeypatch.setattr(
            storage_endpoint.StorageChain,
            "list_files",
            lambda self, fi: [_local_fileitem(conflict_sub), _local_fileitem(mkv_path)],
        )
        monkeypatch.setattr(
            storage_endpoint.StorageChain,
            "rename_file",
            lambda self, fi, new_name: renamed.__setitem__(fi.name, new_name) or True,
        )

        class _NoopProgress:
            def __init__(self, _key):
                pass

            def start(self):
                pass

            def update(self, **_kw):
                pass

            def end(self):
                pass

        monkeypatch.setattr(storage_endpoint, "ProgressHelper", _NoopProgress)
        res_rename = storage_endpoint.rename(
            fileitem=_local_fileitem(movie_dir, item_type="dir"),
            new_name="沙丘 (2021)",
            recursive=True,
        )
        assert res_rename.success is True, res_rename.message
        assert renamed["沙丘.mkv"] == res_mkv_preview.data.file_name
        assert (
            renamed["Dune.2021.720p.BluRay.H264.zh.srt"]
            == "沙丘 (2021) 1080p H265 10bit DDP 5.1.default.chi.zh-cn.srt"
        )


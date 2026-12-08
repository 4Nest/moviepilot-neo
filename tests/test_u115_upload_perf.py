"""P1-1：u115 上传单遍摘要、页缓存回收、哈希复用、秒传短退避与分片断点续传回归测试。"""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
from threading import Lock
from types import SimpleNamespace
from typing import Any, Dict, List

import oss2
import pytest

from app import schemas
from app.modules.filemanager.storages import u115 as u115_module
from app.modules.filemanager.storages.u115 import (
    U115_RAPID_UPLOAD_CONFIRM_DELAYS,
    U115Pan,
)
from app.utils import fileio


class _MemoryCache:
    """进程内简单字典缓存，模拟 FileCache 的 get/set/delete 接口。"""

    def __init__(self) -> None:
        self.store: Dict[tuple, Any] = {}

    def get(self, key: str, region: str = "DEFAULT") -> Any:
        return self.store.get((region, key))

    def set(self, key: str, value: Any, ttl: int | None = None, region: str = "DEFAULT") -> None:
        _ = ttl
        self.store[(region, key)] = value

    def delete(self, key: str, region: str = "DEFAULT") -> None:
        self.store.pop((region, key), None)


def _make_u115(cache: _MemoryCache | None = None) -> U115Pan:
    """构造最小可用的 U115Pan 测试实例，不依赖真实网络和登录态。"""
    storage = object.__new__(U115Pan)
    storage._limit_until = 0.0
    storage._limit_lock = Lock()
    storage._upload_cache = cache if cache is not None else _MemoryCache()
    storage._upload_cache_lock = Lock()
    return storage


def test_drop_behind_reader_and_streaming_digests_fadvise(tmp_path: Path, monkeypatch) -> None:
    """验证单遍流式多摘要精确一致、只读前缀提前停止及 posix_fadvise 按页滞后回收。"""
    payload = os.urandom(96 * 1024) + b"TAIL-DATA"
    file_path = tmp_path / "sample.bin"
    file_path.write_bytes(payload)

    fadvise_calls: List[tuple] = []
    monkeypatch.setattr(fileio.os, "POSIX_FADV_SEQUENTIAL", 2, raising=False)
    monkeypatch.setattr(fileio.os, "POSIX_FADV_DONTNEED", 4, raising=False)
    monkeypatch.setattr(
        fileio.os,
        "posix_fadvise",
        lambda fd, offset, length, advice: fadvise_calls.append((fd, offset, length, advice)),
        raising=False,
    )

    full_h, prefix_h = fileio.streaming_digests(
        file_path,
        full_factories={"sha1": hashlib.sha1},
        prefix_factories={"pre": (32 * 1024, hashlib.sha1)},
        buffer_size=16 * 1024,
        drop_behind_bytes=16 * 1024,
    )
    assert full_h["sha1"].hexdigest() == hashlib.sha1(payload).hexdigest()
    assert prefix_h["pre"].hexdigest() == hashlib.sha1(payload[: 32 * 1024]).hexdigest()

    # 打开时发 SEQUENTIAL，读取过程中有页对齐 DONTNEED，关闭时整文件 DONTNEED
    assert any(advice == 2 and offset == 0 and length == 0 for _, offset, length, advice in fadvise_calls)
    dontneed_ranges = [(off, ln) for _, off, ln, adv in fadvise_calls if adv == 4 and ln > 0]
    assert dontneed_ranges
    for off, ln in dontneed_ranges:
        assert off % fileio._PAGE_SIZE == 0
        assert ln % fileio._PAGE_SIZE == 0
    assert fadvise_calls[-1][1:] == (0, 0, 4)

    # 仅计算前缀时读到前缀长度即止
    _, only_pre = fileio.streaming_digests(
        file_path,
        prefix_factories={"pre": (4096, hashlib.sha1)},
        buffer_size=8192,
    )
    assert only_pre["pre"].hexdigest() == hashlib.sha1(payload[:4096]).hexdigest()

    # seek 回退同步回退水位，且无 posix_fadvise 时安静退化
    with open(file_path, "rb") as raw_f, fileio.DropBehindReader(
        raw_f, drop_behind_bytes=4096
    ) as reader:
        reader.read(16384)
        reader.release_consumed()
        assert reader._dropped_until >= 16384
        reader.seek(4096)
        assert reader._dropped_until <= 4096

    monkeypatch.delattr(fileio.os, "posix_fadvise", raising=False)
    full_no_fadv, _ = fileio.streaming_digests(
        file_path,
        full_factories={"sha1": hashlib.sha1},
    )
    assert full_no_fadv["sha1"].hexdigest() == hashlib.sha1(payload).hexdigest()


def test_u115_hash_cache_reuse_invalidation_and_bounded_eviction(
    tmp_path: Path, monkeypatch
) -> None:
    """验证强身份哈希复用、文件变更失效、计算中变更不缓存以及 256 条有界淘汰。"""
    cache = _MemoryCache()
    storage = _make_u115(cache)

    sample = tmp_path / "movie.mkv"
    sample.write_bytes(b"hello-u115-content" * 200)

    calc_calls = 0
    orig_calc = U115Pan._calc_upload_sha1

    def spy_calc(cls, filepath: Path):
        nonlocal calc_calls
        calc_calls += 1
        return orig_calc(filepath)

    monkeypatch.setattr(U115Pan, "_calc_upload_sha1", classmethod(spy_calc))

    ident1, sha1_1, pre1 = storage._get_or_calc_upload_digests(sample)
    ident2, sha1_2, pre2 = storage._get_or_calc_upload_digests(sample)
    assert calc_calls == 1
    assert (ident1, sha1_1, pre1) == (ident2, sha1_2, pre2)

    # 修改文件内容后身份变化，缓存失效并重算
    sample.write_bytes(b"changed-u115-content" * 220)
    _, sha1_3, _ = storage._get_or_calc_upload_digests(sample)
    assert calc_calls == 2
    assert sha1_3 != sha1_1

    # 哈希计算期间文件被改写时，不写入缓存
    changing = tmp_path / "writing.mkv"
    changing.write_bytes(b"part1")

    def mutate_during_calc(cls, filepath: Path):
        res = orig_calc(filepath)
        filepath.write_bytes(b"part1-and-more")
        return res

    monkeypatch.setattr(U115Pan, "_calc_upload_sha1", classmethod(mutate_during_calc))
    storage._get_or_calc_upload_digests(changing)
    # 缓存中不应存在该写入中文件的旧身份条目
    assert not any(
        isinstance(v, str) and "writing.mkv" in v and "hash_" in k[1]
        for k, v in cache.store.items()
    )

    # 超过上限时淘汰最旧键
    monkeypatch.setattr(u115_module, "U115_HASH_CACHE_MAX_ENTRIES", 3)
    for i in range(5):
        storage._store_hash_cache_entry(f"hash_{i}", [f"/f{i}", 1, i, 10, 100], "a" * 40, "b" * 40)
    idx = storage._cache_get_json(u115_module.U115_HASH_INDEX_KEY)
    assert idx["keys"] == ["hash_2", "hash_3", "hash_4"]
    assert storage._cache_get_json("hash_0") is None
    assert storage._cache_get_json("hash_1") is None
    assert storage._cache_get_json("hash_4") is not None


def test_u115_rapid_upload_immediate_confirm_and_short_backoff(
    tmp_path: Path, monkeypatch
) -> None:
    """验证秒传首次即确认不 sleep、重试按短退避、缺 size 兜底补全、风控冷却跳过查询。"""
    local_file = tmp_path / "ep01.mkv"
    content = b"rapid-upload-bytes" * 64
    local_file.write_bytes(content)
    target_dir = schemas.FileItem(storage="u115", fileid="99", path="/TV", type="dir", name="TV")

    sleeps: List[float] = []
    monkeypatch.setattr(u115_module.time, "sleep", lambda s: sleeps.append(s))

    # 场景 1：首次立即确认成功 -> 0 次 sleep，1 次按 ID 确认 + 1 次按路径核验同 ID 副本
    storage = _make_u115()
    get_info_id_calls = 0
    get_info_path_calls = 0

    def fake_api_immediate(method, endpoint, result_key=None, **kwargs):
        nonlocal get_info_id_calls, get_info_path_calls
        if endpoint == "/open/upload/init":
            return {"state": True, "data": {"status": 2, "file_id": 777}}
        if endpoint == "/open/folder/get_info":
            params = kwargs.get("params") or {}
            if "file_id" in params:
                get_info_id_calls += 1
                return {
                    "file_id": "777",
                    "file_category": "1",
                    "file_name": "ep01.mkv",
                    "pick_code": "pc777",
                    "size_byte": len(content),
                    "utime": 1700000000,
                }
            get_info_path_calls += 1
            return {
                "state": True,
                "data": {
                    "file_id": "777",
                    "file_category": "1",
                    "file_name": "ep01.mkv",
                    "pick_code": "pc777",
                    "size_byte": len(content),
                    "utime": 1700000000,
                },
            }
        raise AssertionError(f"unexpected endpoint: {endpoint}")

    storage._request_api = fake_api_immediate
    item = storage.upload(target_dir, local_file)
    assert item is not None
    assert item.fileid == "777"
    assert item.size == len(content)
    assert sleeps == []
    assert get_info_id_calls == 1
    assert get_info_path_calls == 1

    # 场景 2：前 2 次返回不匹配/空，第 3 次确认成功 -> 只 sleep 前两段 (0.25, 0.5)
    sleeps.clear()
    attempts = 0

    def fake_api_retry(method, endpoint, result_key=None, **kwargs):
        nonlocal attempts
        if endpoint == "/open/upload/init":
            return {"state": True, "data": {"status": 2, "file_id": 888}}
        if endpoint == "/open/folder/get_info":
            attempts += 1
            if attempts == 1:
                return None
            if attempts == 2:
                # 大小不符继续重试
                return {"file_id": "888", "file_category": "1", "file_name": "ep01.mkv", "size_byte": 1}
            return {
                "file_id": "888",
                "file_category": "1",
                "file_name": "ep01.mkv",
                "pick_code": "pc888",
                "size_byte": len(content),
                "utime": 1700000001,
            }
        raise AssertionError(endpoint)

    storage._request_api = fake_api_retry
    item2 = storage.upload(target_dir, local_file)
    assert item2 is not None and item2.fileid == "888"
    assert sleeps == list(U115_RAPID_UPLOAD_CONFIRM_DELAYS[:2])

    # 场景 3：ID 与类型匹配但 size 未填充 -> 退避耗尽后以本地精确大小补全
    sleeps.clear()

    def fake_api_missing_size(method, endpoint, result_key=None, **kwargs):
        if endpoint == "/open/upload/init":
            return {"state": True, "data": {"status": 2, "file_id": 999}}
        if endpoint == "/open/folder/get_info":
            return {
                "file_id": "999",
                "file_category": "1",
                "file_name": "ep01.mkv",
                "pick_code": "pc999",
                "utime": 1700000002,
            }
        raise AssertionError(endpoint)

    storage._request_api = fake_api_missing_size
    item3 = storage.upload(target_dir, local_file)
    assert item3 is not None
    assert item3.fileid == "999"
    assert item3.size == len(content)
    assert sleeps == list(U115_RAPID_UPLOAD_CONFIRM_DELAYS)

    # 场景 4：风控冷却期不发确认查询也不 sleep，直接本地兜底
    sleeps.clear()
    storage._limit_until = u115_module.time.time() + 600
    called_get_info = False

    def fake_api_cooldown(method, endpoint, result_key=None, **kwargs):
        nonlocal called_get_info
        if endpoint == "/open/upload/init":
            return {"state": True, "data": {"status": 2, "file_id": 1001}}
        if endpoint == "/open/folder/get_info":
            called_get_info = True
        return None

    storage._request_api = fake_api_cooldown
    item4 = storage.upload(target_dir, local_file)
    assert item4 is not None
    assert item4.size == len(content)
    assert called_get_info is False
    assert sleeps == []


def test_u115_multipart_resume_skips_uploaded_parts_and_validates_safety(
    tmp_path: Path, monkeypatch
) -> None:
    """验证分片失败保留续传状态、重试跳过已传分片不重算哈希，以及远端不一致时安全回退。"""
    cache = _MemoryCache()
    storage = _make_u115(cache)

    part_size = 1024 * 1024  # 1 MiB
    data = b"A" * part_size + b"B" * part_size + b"C" * (512 * 1024)
    local_file = tmp_path / "big.mkv"
    local_file.write_bytes(data)
    target_dir = schemas.FileItem(storage="u115", fileid="50", path="/Movies", type="dir", name="Movies")

    monkeypatch.setattr(u115_module, "determine_part_size", lambda size, preferred_size=None: part_size)
    progress_events: List[float] = []
    monkeypatch.setattr(u115_module, "transfer_process", lambda _p: lambda pct: progress_events.append(pct))

    # 统计哈希计算次数
    hash_calls = 0
    orig_calc = U115Pan._calc_upload_sha1

    def spy_calc(cls, filepath: Path):
        nonlocal hash_calls
        hash_calls += 1
        return orig_calc(filepath)

    monkeypatch.setattr(U115Pan, "_calc_upload_sha1", classmethod(spy_calc))

    # 模拟 OSS Bucket 服务端状态
    oss_uploads: Dict[str, Dict[int, tuple]] = {}
    aborted_uploads: List[str] = []
    upload_part_calls: List[tuple] = []
    completed_payloads: List[tuple] = []
    fail_part_2_once = {"flag": True}

    class _FakeResp:
        def __init__(self, payload: dict) -> None:
            self._payload = payload

        def json(self) -> dict:
            return self._payload

    class _FakeBucket:
        def __init__(self, auth, endpoint, bucket_name) -> None:
            self.bucket_name = bucket_name

        def init_multipart_upload(self, key, params=None):
            uid = f"uid-{len(oss_uploads) + 1}"
            oss_uploads[uid] = {}
            return SimpleNamespace(upload_id=uid)

        def upload_part(self, key, upload_id, part_number, data):
            chunk = data.read()
            upload_part_calls.append((upload_id, part_number, len(chunk)))
            if part_number == 2 and fail_part_2_once["flag"]:
                fail_part_2_once["flag"] = False
                raise RuntimeError("simulated network drop on part 2")
            etag = f"etag-{upload_id}-{part_number}"
            oss_uploads[upload_id][part_number] = (etag, len(chunk), chunk)
            return SimpleNamespace(etag=etag)

        def list_parts(self, key, upload_id, marker=""):
            parts_dict = oss_uploads.get(upload_id, {})
            ordered = sorted(parts_dict.items())
            # 模拟分页：每页最多返回 1 个分片
            start_idx = int(marker) if marker else 0
            page = ordered[start_idx : start_idx + 1]
            items = [
                SimpleNamespace(part_number=num, etag=meta[0], size=meta[1])
                for num, meta in page
            ]
            has_more = start_idx + 1 < len(ordered)
            return SimpleNamespace(
                parts=items,
                is_truncated=has_more,
                next_marker=str(start_idx + 1) if has_more else "",
            )

        def complete_multipart_upload(self, key, upload_id, parts, headers=None):
            completed_payloads.append((upload_id, [(p.part_number, p.etag) for p in parts], headers))
            return SimpleNamespace(status=200, resp=SimpleNamespace(response=_FakeResp({"state": True})))

        def abort_multipart_upload(self, key, upload_id):
            aborted_uploads.append(upload_id)
            oss_uploads.pop(upload_id, None)

    monkeypatch.setattr(u115_module.oss2, "Bucket", _FakeBucket)

    init_counter = {"n": 0}
    resume_pick_codes: List[str] = []

    def fake_api(method, endpoint, result_key=None, **kwargs):
        if endpoint == "/open/upload/init":
            init_counter["n"] += 1
            return {
                "state": True,
                "data": {
                    "status": 1,
                    "bucket": "bkt-115",
                    "object": "obj-key-1",
                    "pick_code": f"pc-init-{init_counter['n']}",
                    "callback": {"callback": "cb-init", "callback_var": "cv-init"},
                },
            }
        if endpoint == "/open/upload/get_token":
            return {
                "endpoint": "https://oss.example.com",
                "AccessKeyId": "ak",
                "AccessKeySecret": "sk",
                "SecurityToken": "sts",
            }
        if endpoint == "/open/upload/resume":
            pc = kwargs["data"]["pick_code"]
            resume_pick_codes.append(pc)
            return {
                "bucket": "bkt-115",
                "object": "obj-key-1",
                "callback": {"callback": f"cb-fresh-{pc}", "callback_var": f"cv-fresh-{pc}"},
            }
        if endpoint == "/open/folder/get_info":
            return {"code": 0, "data": {}}
        raise AssertionError(endpoint)

    storage._request_api = fake_api

    # 第 1 次上传：第 1 片成功，第 2 片异常 -> 返回 None，保留续传记录且不 abort
    res1 = storage.upload(target_dir, local_file)
    assert res1 is None
    assert hash_calls == 1
    assert aborted_uploads == []
    assert [c[1] for c in upload_part_calls] == [1, 2]

    # 第 2 次重试：哈希命中缓存不重算；以旧 pick_code 调 resume；跳过第 1 片，只传 2、3 片
    upload_part_calls.clear()
    progress_events.clear()
    res2 = storage.upload(target_dir, local_file)
    assert res2 is not None
    assert hash_calls == 1  # 未重读文件计算哈希
    assert resume_pick_codes[-1] == "pc-init-1"  # 拿旧 pick_code 请求 resume
    assert [c[1] for c in upload_part_calls] == [2, 3]  # 跳过已传的第 1 片
    assert progress_events[0] == pytest.approx((part_size * 100) / len(data))
    assert completed_payloads[-1][0] == "uid-1"
    assert [p[0] for p in completed_payloads[-1][1]] == [1, 2, 3]
    # 合并字节内容与源文件完全一致
    reassembled = b"".join(oss_uploads["uid-1"][i][2] for i in (1, 2, 3))
    assert reassembled == data

    # 完成后续传记录应被清除
    identity = storage._file_identity(local_file)
    resume_key = storage._resume_cache_key(identity, "50", "big.mkv")
    assert storage._cache_get_json(resume_key) is None

    # 场景 2：当远端 ETag 与本地记录冲突时，应安全丢弃记录、abort 旧会话并回退全新上传
    oss_uploads["uid-bad"] = {1: ("tampered-etag", part_size, b"X" * part_size)}
    storage._cache_set_json(
        resume_key,
        {
            "version": u115_module.U115_RESUME_STATE_VERSION,
            "identity": identity,
            "file_sha1": hashlib.sha1(data).hexdigest(),
            "target_cid": "50",
            "target_name": "big.mkv",
            "pick_code": "pc-stale",
            "bucket": "bkt-115",
            "object": "obj-key-1",
            "upload_id": "uid-bad",
            "part_size": part_size,
            "parts": {"1": {"etag": "expected-etag", "size": part_size}},
        },
    )
    upload_part_calls.clear()
    aborted_uploads.clear()
    res3 = storage.upload(target_dir, local_file)
    assert res3 is not None
    assert "uid-bad" in aborted_uploads
    assert [c[1] for c in upload_part_calls] == [1, 2, 3]


def test_u115_rapid_upload_reconciles_duplicate_same_content_only(tmp_path: Path):
    """验证秒传双 ID 回执仅在同目录、同名、同大小且同 SHA1 全部一致时清理本次冗余副本，删除失败抛 StorageQueryError。"""
    from app.modules.filemanager.storages import StorageQueryError

    storage = _make_u115()
    payload = b"same-content-movie-stream" * 64
    local_file = tmp_path / "dup.mkv"
    local_file.write_bytes(payload)
    expected_sha1 = hashlib.sha1(payload).hexdigest().upper()
    target_dir = schemas.FileItem(storage="u115", type="dir", path="/movies/", name="movies", fileid="77")

    deleted_ids: list[str] = []
    files_listing: list[dict] = []
    delete_result = True

    def fake_api(method: str, endpoint: str, result_key=None, **kwargs):
        if endpoint == "/open/upload/init":
            return {"state": True, "data": {"status": 2, "file_id": "2002"}}
        if endpoint == "/open/folder/get_info":
            return {
                "file_id": "2002",
                "file_category": "1",
                "file_name": "dup.mkv",
                "size_byte": len(payload),
                "pick_code": "pc-2002",
                "utime": 1700000002,
            }
        if endpoint == "/open/ufile/files":
            return list(files_listing)
        raise AssertionError((method, endpoint, kwargs))

    retained_item = schemas.FileItem(
        storage="u115",
        type="file",
        path="/movies/dup.mkv",
        name="dup.mkv",
        fileid="1001",
        size=len(payload),
        pickcode="pc-1001",
    )

    def fake_delete(item: schemas.FileItem) -> bool:
        deleted_ids.append(str(item.fileid))
        return delete_result

    storage._request_api = fake_api
    storage.get_item = lambda _p: retained_item
    storage.get_item_strict = lambda _p: retained_item
    storage.delete = fake_delete

    # 1) 同目录、同名、同大小、同 SHA1 全部匹配 -> 删除冗余副本 2002，返回保留项 1001
    files_listing[:] = [
        {"fid": "1001", "fc": "1", "fn": "dup.mkv", "fs": str(len(payload)), "sha1": expected_sha1.lower()},
        {"fid": "2002", "fc": "1", "fn": "dup.mkv", "fs": str(len(payload)), "sha1": expected_sha1},
    ]
    res_ok = storage.upload(target_dir, local_file)
    assert res_ok is not None
    assert res_ok.fileid == "1001"
    assert deleted_ids == ["2002"]

    # 2) SHA1 不一致 -> 绝不删除，保留原秒传回执 2002
    deleted_ids.clear()
    files_listing[:] = [
        {"fid": "1001", "fc": "1", "fn": "dup.mkv", "fs": str(len(payload)), "sha1": "0" * 40},
        {"fid": "2002", "fc": "1", "fn": "dup.mkv", "fs": str(len(payload)), "sha1": expected_sha1},
    ]
    res_mismatch = storage.upload(target_dir, local_file)
    assert res_mismatch is not None
    assert res_mismatch.fileid == "2002"
    assert deleted_ids == []

    # 3) 删除接口失败 -> 抛出 StorageQueryError 阻止不确定结果静默通过
    delete_result = False
    files_listing[:] = [
        {"fid": "1001", "fc": "1", "fn": "dup.mkv", "fs": str(len(payload)), "sha1": expected_sha1},
        {"fid": "2002", "fc": "1", "fn": "dup.mkv", "fs": str(len(payload)), "sha1": expected_sha1},
    ]
    with pytest.raises(StorageQueryError):
        storage.upload(target_dir, local_file)
    assert deleted_ids == ["2002"]


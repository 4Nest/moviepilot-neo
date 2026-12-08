import base64
import hashlib
import inspect
import json
import math
import posixpath
import secrets
import time
from pathlib import Path
from threading import Lock
from typing import Any, Dict, List, Optional, Tuple, Union
from hashlib import sha256

import oss2
import httpx
from oss2 import SizedFileAdapter, determine_part_size
from oss2.models import PartInfo

from app import schemas
from app.core.cache import CacheBackend, FileCache
from app.core.config import settings, global_vars
from app.log import logger
from app.modules.filemanager import StorageBase
from app.modules.filemanager.storages import StorageQueryError, transfer_process
from app.schemas.types import StorageSchema
from app.utils.fileio import DropBehindReader, streaming_digests
from app.utils.singleton import WeakSingleton
from app.utils.string import StringUtils
from app.utils.limit import QpsRateLimiter, RateStats


lock = Lock()


MIN_U115_UPLOAD_PART_SIZE = 1 * 1024 * 1024
U115_UPLOAD_PART_COUNT_TARGET = 96
U115_PREID_BYTES = 128 * 1024 * 1024
U115_RAPID_UPLOAD_CONFIRM_DELAYS = (0.25, 0.5, 1.0)
U115_UPLOAD_CACHE_REGION = "u115_upload"
U115_UPLOAD_CACHE_TTL = 7 * 24 * 60 * 60
U115_HASH_CACHE_MAX_ENTRIES = 256
U115_HASH_INDEX_KEY = "hash_index_v1"
U115_RESUME_STATE_VERSION = 1
U115_DEFAULT_ACCEPTED_CODES = (0, 20004)
U115_GET_INFO_ACCEPTED_CODES = (*U115_DEFAULT_ACCEPTED_CODES, 430004)
U115_UPLOAD_PART_SIZE_STEPS = (
    10 * 1024 * 1024,
    16 * 1024 * 1024,
    32 * 1024 * 1024,
    64 * 1024 * 1024,
    128 * 1024 * 1024,
    256 * 1024 * 1024,
    512 * 1024 * 1024,
    1024 * 1024 * 1024,
)


class NoCheckInException(Exception):
    pass


class U115Pan(StorageBase, metaclass=WeakSingleton):
    """
    115相关操作
    """

    # 存储类型
    schema = StorageSchema.U115

    # 支持的整理方式
    transtype = {"move": "移动", "copy": "复制"}
    # 基础url
    base_url = "https://proapi.115.com"

    # 文件块大小，默认10MB
    chunk_size = 10 * 1024 * 1024

    # 下载接口单独限流
    download_endpoint = "/open/ufile/downurl"
    # 风控触发后休眠时间（秒）
    limit_sleep_seconds = 3600

    def __init__(self):
        super().__init__()
        self._auth_state = {}
        self.session = httpx.Client(follow_redirects=True, timeout=20.0)
        self._init_session()
        # 接口限流
        self._download_limiter = QpsRateLimiter(1)
        self._api_limiter = QpsRateLimiter(3)
        self._limit_until = 0.0
        self._limit_lock = Lock()
        # 总体 QPS/QPM/QPH 统计
        self._rate_stats = RateStats(source="115")
        self._usage_cache: Optional[schemas.StorageUsage] = None
        self._usage_cache_until = 0.0
        self._upload_cache: Optional[CacheBackend] = None
        self._upload_cache_lock = Lock()

    def _init_session(self):
        """
        初始化带速率限制的会话
        """
        self.session.headers.update(
            {
                "User-Agent": "W115Storage/2.0",
                "Accept-Encoding": "gzip, deflate",
                "Content-Type": "application/x-www-form-urlencoded",
            }
        )

    def _check_session(self):
        """
        检查会话是否过期
        """
        if not self.access_token:
            raise NoCheckInException("【115】请先扫码登录！")

    @property
    def access_token(self) -> Optional[str]:
        """
        访问token
        """
        with lock:
            conf = dict(self.get_conf() or {})
            refresh_token = conf.get("refresh_token")
            if not refresh_token:
                return None
            expires_in = conf.get("expires_in", 0)
            refresh_time = conf.get("refresh_time", 0)
            if expires_in and refresh_time + expires_in < int(time.time()):
                new_tokens = self.__refresh_access_token(refresh_token)
                if new_tokens and new_tokens.get("access_token"):
                    merged_conf = {
                        **conf,
                        **new_tokens,
                        "refresh_time": int(time.time()),
                    }
                    self.set_config(merged_conf)
                    conf = merged_conf
                else:
                    return None
            access_token = conf.get("access_token")
            if access_token:
                self.session.headers.update({"Authorization": f"Bearer {access_token}"})
            return access_token

    def _force_refresh_access_token(self) -> Optional[str]:
        """
        在接口返回 401 时强制刷新一次访问令牌并更新会话头。
        """
        with lock:
            conf = dict(self.get_conf() or {})
            refresh_token = conf.get("refresh_token")
            if not refresh_token:
                return None
            new_tokens = self.__refresh_access_token(refresh_token)
            if not new_tokens or not new_tokens.get("access_token"):
                return None
            merged_conf = {
                **conf,
                **new_tokens,
                "refresh_time": int(time.time()),
            }
            self.set_config(merged_conf)
            access_token = merged_conf["access_token"]
            self.session.headers.update({"Authorization": f"Bearer {access_token}"})
            return access_token

    def generate_auth_url(self) -> Tuple[dict, str]:
        """
        生成 OAuth2 授权 URL
        """
        try:
            resp = self.session.get(f"{settings.U115_AUTH_SERVER}/u115/auth_url")
            if resp is None:
                return {}, "无法连接到授权服务器"

            result = resp.json()
            if not result.get("success"):
                return {}, result.get("message", "获取授权URL失败")

            data = result.get("data", {})
            auth_url = data.get("auth_url")
            state = data.get("state")

            if not auth_url or not state:
                return {}, "授权服务器返回数据不完整"

            self._auth_state = {"state": state}

            return {"authUrl": auth_url, "state": state}, ""
        except Exception as e:
            logger.error(f"【115】获取授权 URL 失败: {str(e)}")
            return {}, f"获取授权 URL 失败: {str(e)}"

    def generate_qrcode(self) -> Tuple[dict, str]:
        """
        实现PKCE规范的设备授权二维码生成
        """
        # 生成PKCE参数
        code_verifier = secrets.token_urlsafe(96)[:128]
        code_challenge = base64.b64encode(
            sha256(code_verifier.encode("utf-8")).digest()
        ).decode("utf-8")
        # 请求设备码
        resp = self.session.post(
            "https://passportapi.115.com/open/authDeviceCode",
            data={
                "client_id": settings.U115_APP_ID,
                "code_challenge": code_challenge,
                "code_challenge_method": "sha256",
            },
        )
        if resp is None:
            return {}, "网络错误"
        result = resp.json()
        if result.get("code") != 0:
            return {}, result.get("message")
        # 持久化验证参数
        self._auth_state = {
            "code_verifier": code_verifier,
            "uid": result["data"]["uid"],
            "time": result["data"]["time"],
            "sign": result["data"]["sign"],
        }

        # 生成二维码内容
        return {"codeContent": result["data"]["qrcode"]}, ""

    def check_login(self, *_args, **_kwargs) -> Optional[Tuple[dict, str]]:
        """
        检查授权状态
        """
        if self._auth_state and self._auth_state.get("state"):
            return self.__check_oauth_login()

        if not self._auth_state:
            return {}, "生成二维码失败"
        try:
            resp = self.session.get(
                "https://qrcodeapi.115.com/get/status/",
                params={
                    "uid": self._auth_state["uid"],
                    "time": self._auth_state["time"],
                    "sign": self._auth_state["sign"],
                },
            )
            if resp is None:
                return {}, "网络错误"
            result = resp.json()
            if result.get("code") != 0 or not result.get("data"):
                return {}, result.get("message")
            if result["data"]["status"] == 2:
                tokens = self.__get_access_token()
                self.set_config({"refresh_time": int(time.time()), **tokens})
            return {
                "status": result["data"]["status"],
                "tip": result["data"]["msg"],
            }, ""
        except Exception as e:
            return {}, str(e)

    def __check_oauth_login(self) -> Tuple[dict, str]:
        """
        检查 OAuth2 授权状态
        """
        state = self._auth_state.get("state")
        if not state:
            return {}, "state为空"

        try:
            resp = self.session.get(
                f"{settings.U115_AUTH_SERVER}/u115/token", params={"state": state}
            )
            if resp is None:
                return {}, "无法连接到授权服务器"

            result = resp.json()
            status = result.get("status", "pending")

            if status == "completed":
                data = result.get("data", {})
                if data:
                    self.set_config(
                        {
                            "refresh_time": int(time.time()),
                            "access_token": data.get("access_token"),
                            "refresh_token": data.get("refresh_token"),
                            "expires_in": data.get("expires_in"),
                        }
                    )
                    self._auth_state = {}
                    return {"status": 2, "tip": "授权成功"}, ""
                return {}, "授权服务器返回数据不完整"
            elif status == "expired":
                self._auth_state = {}
                return {"status": -1, "tip": result.get("message", "授权已过期")}, ""
            else:
                return {"status": 0, "tip": "等待用户授权"}, ""
        except Exception as e:
            logger.error(f"【115】检查授权状态失败: {str(e)}")
            return {}, f"检查授权状态失败: {str(e)}"

    def __get_access_token(self) -> dict:
        """
        确认登录后，获取相关token
        """
        if not self._auth_state:
            raise Exception("【115】请先生成二维码")
        resp = self.session.post(
            "https://passportapi.115.com/open/deviceCodeToToken",
            data={
                "uid": self._auth_state["uid"],
                "code_verifier": self._auth_state["code_verifier"],
            },
        )
        if resp is None:
            raise Exception("获取 access_token 失败")
        result = resp.json()
        if result.get("code") != 0:
            raise Exception(result.get("message"))
        return result["data"]

    def __refresh_access_token(self, refresh_token: str) -> Optional[dict]:
        """
        刷新access_token
        """
        try:
            resp = self.session.post(
                "https://passportapi.115.com/open/refreshToken",
                data={"refresh_token": refresh_token},
            )
        except httpx.RequestError as e:
            logger.error(f"【115】刷新 access_token 网络错误：{e}")
            return None
        if resp is None:
            logger.error("【115】刷新 access_token 失败：无法连接认证服务")
            return None
        try:
            result = resp.json()
        except ValueError as e:
            logger.error(f"【115】刷新 access_token 响应解析失败：{e}")
            return None
        if not isinstance(result, dict) or result.get("code") != 0:
            logger.warn(
                f"【115】刷新 access_token 失败：{result.get('code') if isinstance(result, dict) else result} - {result.get('message') if isinstance(result, dict) else ''}！"
            )
            return None
        return result.get("data")

    def _request_api(
        self,
        method: str,
        endpoint: str,
        result_key: Optional[str] = None,
        *,
        accepted_codes: Tuple[int, ...] = U115_DEFAULT_ACCEPTED_CODES,
        **kwargs,
    ) -> Optional[Union[dict, list]]:
        """
        带错误处理和速率限制的API请求：
        先检风控冷却再消耗限流；401 强制刷新一次 token 立即重试，非重试 4xx 快速失败。

        :param accepted_codes: 当前接口可确认处理的业务码
        """
        # 检查会话
        self._check_session()

        # 错误日志标志
        no_error_log = kwargs.pop("no_error_log", False)
        # 重试次数
        retry_times = kwargs.pop("retry_limit", 3)
        # 401 刷新重试标记，避免死循环
        token_refreshed = kwargs.pop("_token_refreshed", False)

        # 风控冷却期间直接快速返回失败，不消耗限流令牌也不污染统计
        with self._limit_lock:
            wait_until = self._limit_until
        if wait_until > time.time():
            wait_secs = wait_until - time.time()
            logger.warning(
                f"【115】风控冷却中（剩余 {wait_secs:.0f} 秒），跳过本次请求 {endpoint}"
            )
            return None

        # 按接口类型限流
        if endpoint == self.download_endpoint:
            self._download_limiter.acquire()
        else:
            self._api_limiter.acquire()
        self._rate_stats.record()

        try:
            resp = self.session.request(method, f"{self.base_url}{endpoint}", **kwargs)
        except httpx.RequestError as e:
            logger.error(f"【115】{method} 请求 {endpoint} 网络错误: {str(e)}")
            return None

        if resp is None:
            logger.warn(f"【115】{method} 请求 {endpoint} 失败！")
            return None

        if resp.status_code == 401:
            if not token_refreshed and self._force_refresh_access_token():
                logger.info(f"【115】{endpoint} 返回 401，已刷新令牌立即重试一次")
                return self._request_api(
                    method,
                    endpoint,
                    result_key,
                    accepted_codes=accepted_codes,
                    retry_limit=retry_times,
                    no_error_log=no_error_log,
                    _token_refreshed=True,
                    **kwargs,
                )
            logger.warn(f"【115】{method} 请求 {endpoint} 鉴权失败(401)，停止重试")
            return None

        if resp.status_code == 429:
            self._rate_stats.log_stats("warning")
            with self._limit_lock:
                self._limit_until = max(
                    self._limit_until,
                    time.time() + self.limit_sleep_seconds,
                )
            logger.warning(
                f"【115】触发限流(429)，全体接口进入风控冷却 {self.limit_sleep_seconds} 秒，本次请求直接返回失败"
            )
            return None

        # 处理请求错误：仅对 5xx / 408 做指数退避重试，其他 4xx 快速失败
        try:
            resp.raise_for_status()
        except httpx.HTTPStatusError as e:
            status_code = resp.status_code
            retryable = status_code >= 500 or status_code == 408
            if not retryable or retry_times <= 0:
                logger.error(
                    f"【115】{method} 请求 {endpoint} 错误 {e}，终止请求"
                )
                return None
            sleep_duration = 2 ** (5 - retry_times + 1)
            logger.info(
                f"【115】{method} 请求 {endpoint} 错误 {e}，等待 {sleep_duration} 秒后重试..."
            )
            time.sleep(sleep_duration)
            return self._request_api(
                method,
                endpoint,
                result_key,
                accepted_codes=accepted_codes,
                retry_limit=retry_times - 1,
                no_error_log=no_error_log,
                _token_refreshed=token_refreshed,
                **kwargs,
            )

        # 返回数据
        try:
            ret_data = resp.json()
        except ValueError as e:
            logger.error(f"【115】{method} 请求 {endpoint} 响应非JSON: {e}")
            return None
        if not isinstance(ret_data, dict):
            logger.error(f"【115】{method} 请求 {endpoint} 返回异常数据结构")
            return None

        if ret_data.get("code") not in accepted_codes:
            error_msg = ret_data.get("message", "")
            if not no_error_log:
                logger.warn(f"【115】{method} 请求 {endpoint} 出错：{error_msg}")
            if "已达到当前访问上限" in error_msg:
                self._rate_stats.log_stats("warning")
                with self._limit_lock:
                    self._limit_until = max(
                        self._limit_until,
                        time.time() + self.limit_sleep_seconds,
                    )
                logger.warning(
                    f"【115】触发风控(访问上限)，全体接口进入风控冷却 {self.limit_sleep_seconds} 秒，本次请求直接返回失败"
                )
                return None
            return None

        if result_key:
            return ret_data.get(result_key)
        return ret_data

    @staticmethod
    def _new_sha1():
        """创建非密码学用途的 SHA1 摘要对象，兼容不同 OpenSSL/Python 构建。"""
        try:
            return hashlib.sha1(usedforsecurity=False)
        except TypeError:
            return hashlib.sha1()

    @classmethod
    def _calc_upload_sha1(cls, filepath: Path) -> Tuple[str, str]:
        """
        单遍流式计算 115 上传所需的完整 SHA1 与前 128 MiB preid，边读边回收页缓存。
        """
        full_hashers, prefix_hashers = streaming_digests(
            filepath,
            full_factories={"sha1": cls._new_sha1},
            prefix_factories={"preid": (U115_PREID_BYTES, cls._new_sha1)},
        )
        return full_hashers["sha1"].hexdigest(), prefix_hashers["preid"].hexdigest()

    @classmethod
    def _calc_sha1(cls, filepath: Path, size: Optional[int] = None) -> str:
        """
        流式分块计算文件 SHA1（符合 115 规范，边读边回收页缓存避免 OOM）。
        size: 前多少字节；None 表示计算全文件
        """
        if size is None:
            full_hashers, _ = streaming_digests(
                filepath,
                full_factories={"sha1": cls._new_sha1},
            )
            return full_hashers["sha1"].hexdigest()
        _, prefix_hashers = streaming_digests(
            filepath,
            prefix_factories={"sha1": (size, cls._new_sha1)},
        )
        return prefix_hashers["sha1"].hexdigest()

    @classmethod
    def _calc_range_sha1(cls, filepath: Path, start: int, end: int) -> str:
        """
        流式计算文件 [start, end] 闭区间内容的大写 SHA1，用于 115 上传二次认证。
        """
        sha1 = cls._new_sha1()
        buf_size = 1024 * 1024
        remaining = max(0, end - start + 1)
        with open(filepath, "rb") as raw_f, DropBehindReader(raw_f) as f:
            f.seek(start)
            while remaining > 0:
                chunk = f.read(min(buf_size, remaining))
                if not chunk:
                    break
                sha1.update(chunk)
                remaining -= len(chunk)
        return sha1.hexdigest().upper()

    def _is_in_cooldown(self) -> bool:
        """判断当前是否处于 115 共享风控冷却期内。"""
        limit_lock = getattr(self, "_limit_lock", None)
        if limit_lock is not None:
            with limit_lock:
                wait_until = getattr(self, "_limit_until", 0.0)
        else:
            wait_until = getattr(self, "_limit_until", 0.0)
        return wait_until > time.time()

    def _get_upload_cache(self) -> Optional[CacheBackend]:
        """惰性获取 115 上传状态缓存（JSON 序列化，不新增数据库迁移）。"""
        cache = getattr(self, "_upload_cache", None)
        if cache is not None:
            return cache
        cache_lock = getattr(self, "_upload_cache_lock", None)
        if cache_lock is None:
            cache_lock = Lock()
            self._upload_cache_lock = cache_lock
        with cache_lock:
            cache = getattr(self, "_upload_cache", None)
            if cache is None:
                try:
                    cache = FileCache(
                        base=settings.CACHE_PATH, ttl=U115_UPLOAD_CACHE_TTL
                    )
                    self._upload_cache = cache
                except Exception as err:
                    logger.debug(f"【115】初始化上传缓存失败，降级为无缓存模式: {err}")
                    return None
            return cache

    def _cache_get_json(self, key: str) -> Optional[dict]:
        """从上传缓存读取 JSON 对象，任何异常按未命中处理。"""
        cache = self._get_upload_cache()
        if cache is None:
            return None
        try:
            raw = cache.get(key, region=U115_UPLOAD_CACHE_REGION)
            if not raw:
                return None
            if isinstance(raw, bytes):
                raw = raw.decode("utf-8")
            if isinstance(raw, str):
                data = json.loads(raw)
                return data if isinstance(data, dict) else None
            return raw if isinstance(raw, dict) else None
        except Exception as err:
            logger.debug(f"【115】读取上传缓存 {key} 失败，忽略并按未命中处理: {err}")
            return None

    def _cache_set_json(self, key: str, payload: dict) -> None:
        """以 JSON 字符串写入上传缓存，异常仅记录日志不阻断上传。"""
        cache = self._get_upload_cache()
        if cache is None:
            return
        try:
            cache.set(
                key,
                json.dumps(payload, ensure_ascii=False, separators=(",", ":")),
                ttl=U115_UPLOAD_CACHE_TTL,
                region=U115_UPLOAD_CACHE_REGION,
            )
        except Exception as err:
            logger.debug(f"【115】写入上传缓存 {key} 失败: {err}")

    def _cache_delete(self, key: str) -> None:
        """删除上传缓存条目，异常静默记录。"""
        cache = self._get_upload_cache()
        if cache is None:
            return
        try:
            cache.delete(key, region=U115_UPLOAD_CACHE_REGION)
        except Exception as err:
            logger.debug(f"【115】清理上传缓存 {key} 失败: {err}")

    @staticmethod
    def _file_identity(local_path: Path) -> List[Any]:
        """构造本地文件的强身份元组：[绝对路径, st_dev, st_ino, st_size, st_mtime_ns]。"""
        resolved = str(local_path.resolve())
        st = local_path.stat()
        return [resolved, int(st.st_dev), int(st.st_ino), int(st.st_size), int(st.st_mtime_ns)]

    @staticmethod
    def _hash_cache_key(identity: List[Any]) -> str:
        raw = json.dumps(identity, ensure_ascii=False, separators=(",", ":"))
        return f"hash_{sha256(raw.encode('utf-8')).hexdigest()}"

    @staticmethod
    def _resume_cache_key(identity: List[Any], target_cid: str, target_name: str) -> str:
        raw = json.dumps(
            [identity, str(target_cid), str(target_name)],
            ensure_ascii=False,
            separators=(",", ":"),
        )
        return f"resume_{sha256(raw.encode('utf-8')).hexdigest()}"

    def _get_or_calc_upload_digests(
        self, local_path: Path
    ) -> Tuple[List[Any], str, str]:
        """
        获取或单遍计算本地文件上传摘要 (file_sha1, file_preid)。

        仅当文件强身份完全匹配时复用缓存；哈希计算后重新 stat，
        若计算期间文件发生变化则跳过写入缓存，避免缓存正在写入中的文件。
        """
        identity_before = self._file_identity(local_path)
        cache_key = self._hash_cache_key(identity_before)
        cached = self._cache_get_json(cache_key)
        if (
            cached
            and cached.get("identity") == identity_before
            and isinstance(cached.get("sha1"), str)
            and isinstance(cached.get("preid"), str)
            and len(cached["sha1"]) == 40
            and len(cached["preid"]) == 40
        ):
            logger.debug(f"【115】命中本地文件哈希缓存，跳过重复读取: {local_path.name}")
            return identity_before, cached["sha1"], cached["preid"]

        file_sha1, file_preid = self._calc_upload_sha1(local_path)
        try:
            identity_after = self._file_identity(local_path)
        except OSError:
            identity_after = []

        if identity_after == identity_before:
            self._store_hash_cache_entry(cache_key, identity_before, file_sha1, file_preid)
        else:
            logger.debug(
                f"【115】文件 {local_path.name} 在哈希计算期间发生变更，跳过写入哈希缓存"
            )
            identity_before = identity_after or identity_before
        return identity_before, file_sha1, file_preid

    def _store_hash_cache_entry(
        self, cache_key: str, identity: List[Any], file_sha1: str, file_preid: str
    ) -> None:
        """写入哈希缓存并维护最多 256 条的 FIFO/LRU 有界淘汰索引。"""
        self._cache_set_json(
            cache_key,
            {
                "identity": identity,
                "sha1": file_sha1,
                "preid": file_preid,
                "updated_at": int(time.time()),
            },
        )
        cache_lock = getattr(self, "_upload_cache_lock", None)
        if cache_lock is None:
            cache_lock = Lock()
            self._upload_cache_lock = cache_lock
        with cache_lock:
            idx_data = self._cache_get_json(U115_HASH_INDEX_KEY) or {}
            keys = [k for k in (idx_data.get("keys") or []) if isinstance(k, str) and k != cache_key]
            keys.append(cache_key)
            while len(keys) > U115_HASH_CACHE_MAX_ENTRIES:
                evict_key = keys.pop(0)
                self._cache_delete(evict_key)
            self._cache_set_json(U115_HASH_INDEX_KEY, {"keys": keys})

    @staticmethod
    def _has_parent_traversal(raw_path: Optional[str]) -> bool:
        if not raw_path:
            return False
        return any(part == ".." for part in str(raw_path).replace("\\", "/").split("/"))

    @staticmethod
    def _format_item_path(path: Path, is_dir: bool) -> str:
        path_str = posixpath.normpath(path.as_posix())
        if path_str.startswith("//"):
            path_str = "/" + path_str.lstrip("/")
        if not path_str.startswith("/"):
            path_str = f"/{path_str}"
        if is_dir:
            return "/" if path_str == "/" else f"{path_str.rstrip('/')}/"
        return path_str

    @staticmethod
    def __get_upload_part_size(file_size: int) -> int:
        """
        根据文件大小获取 115 OSS 上传分片大小。
        """
        if file_size <= 0:
            return U115_UPLOAD_PART_SIZE_STEPS[0]

        target_part_size = max(
            MIN_U115_UPLOAD_PART_SIZE,
            (file_size + U115_UPLOAD_PART_COUNT_TARGET - 1)
            // U115_UPLOAD_PART_COUNT_TARGET,
        )
        for part_size in U115_UPLOAD_PART_SIZE_STEPS:
            if target_part_size <= part_size:
                return part_size
        return U115_UPLOAD_PART_SIZE_STEPS[-1]

    def init_storage(self):
        pass

    def list(self, fileitem: schemas.FileItem) -> List[schemas.FileItem]:
        """
        目录遍历实现
        """

        if fileitem.type == "file":
            item = self.get_item_strict(Path(fileitem.path))
            if item:
                return [item]
            return []
        if fileitem.path == "/":
            cid = "0"
        else:
            cid = fileitem.fileid
            if not cid:
                _fileitem = self.get_item_strict(Path(fileitem.path))
                if not _fileitem:
                    logger.warn(f"【115】获取目录 {fileitem.path} 失败！")
                    return []
                cid = _fileitem.fileid

        items = []
        offset = 0

        while True:
            resp = self._request_api(
                "GET",
                "/open/ufile/files",
                "data",
                params={
                    "cid": int(cid),
                    "limit": 1000,
                    "offset": offset,
                    "cur": True,
                    "show_dir": 1,
                },
            )
            if resp is None:
                raise StorageQueryError(f"【115】{fileitem.path} 检索出错！")
            if not resp:
                break
            for item in resp:
                parent_path = Path(fileitem.path)  # noqa
                item_name = item["fn"]
                full_path = parent_path / item_name
                items.append(
                    schemas.FileItem(
                        storage=self.schema.value,
                        fileid=str(item["fid"]),
                        parent_fileid=cid,
                        name=item["fn"],
                        basename=Path(item["fn"]).stem,
                        extension=item["ico"] if item["fc"] == "1" else None,
                        type="dir" if item["fc"] == "0" else "file",
                        path=self._format_item_path(full_path, item["fc"] == "0"),
                        size=item["fs"] if item["fc"] == "1" else None,
                        modify_time=item["upt"],
                        pickcode=item["pc"],
                    )
                )

            if len(resp) < 1000:
                break
            offset += len(resp)

        return items

    def create_folder(
        self, parent_item: schemas.FileItem, name: str
    ) -> Optional[schemas.FileItem]:
        """
        创建目录
        """
        new_path = Path(parent_item.path) / name
        resp = self._request_api(
            "POST",
            "/open/folder/add",
            data={
                "pid": 0 if parent_item.path == "/" else int(parent_item.fileid or 0),
                "file_name": name,
            },
        )
        if not resp:
            return None
        if not resp.get("state"):
            if resp.get("code") == 20004:
                # 目录已存在
                return self.get_item(new_path)
            logger.warn(f"【115】创建目录失败: {resp.get('error')}")
            return None
        return schemas.FileItem(
            storage=self.schema.value,
            fileid=str(resp["data"]["file_id"]),
            path=new_path.as_posix() + "/",
            name=name,
            basename=name,
            type="dir",
            modify_time=int(time.time()),
        )

    def __fileitem_from_info(
        self,
        data: dict,
        path: Path,
        *,
        fallback_size: Optional[int] = None,
    ) -> schemas.FileItem:
        """由 115 `/open/folder/get_info` 响应构造标准 FileItem。"""
        is_dir = str(data.get("file_category")) == "0"
        file_name = data.get("file_name") or path.name
        size_val: Optional[int] = None
        if not is_dir:
            if data.get("size_byte") is not None:
                try:
                    size_val = int(data["size_byte"])
                except (TypeError, ValueError):
                    size_val = None
            elif data.get("size") not in (None, ""):
                try:
                    size_val = int(StringUtils.num_filesize(data["size"]))
                except (TypeError, ValueError):
                    size_val = None
            if size_val is None and fallback_size is not None:
                size_val = fallback_size
        return schemas.FileItem(
            storage=self.schema.value,
            fileid=str(data["file_id"]),
            path=self._format_item_path(path, is_dir),
            type="dir" if is_dir else "file",
            name=file_name,
            basename=Path(file_name).stem,
            extension=Path(file_name).suffix[1:] or None if not is_dir else None,
            pickcode=data.get("pick_code"),
            size=size_val,
            modify_time=data.get("utime"),
        )

    @staticmethod
    def __extract_exact_info_size(info_resp: dict) -> Optional[int]:
        """提取 get_info 返回的精确文件字节数（未填充时返回 None）。"""
        size_byte = info_resp.get("size_byte")
        if size_byte not in (None, ""):
            try:
                return int(size_byte)
            except (TypeError, ValueError):
                return None
        raw_size = info_resp.get("size")
        if raw_size not in (None, ""):
            if isinstance(raw_size, int) and not isinstance(raw_size, bool):
                return raw_size
            if isinstance(raw_size, str) and raw_size.strip().isdigit():
                return int(raw_size.strip())
            try:
                parsed = int(StringUtils.num_filesize(raw_size))
                return parsed if parsed > 0 else None
            except (TypeError, ValueError):
                return None
        return None

    def __confirm_rapid_upload(
        self,
        file_id: Any,
        target_path: Path,
        local_path: Path,
        file_size: int,
        *,
        target_cid: Optional[str] = None,
        file_sha1: Optional[str] = None,
    ) -> schemas.FileItem:
        """
        秒传成功后的立即确认与有界短退避，并按需收敛同内容重名副本。

        首次立即查询 `/open/folder/get_info`，未确认时按 (0.25, 0.5, 1.0) 秒退避重试；
        共享风控冷却期内跳过确认直接走兜底；确认失败时按路径查询或本地信息兜底。
        秒传回执与路径命中不同 ID 时，仅在同目录、同名、精确大小及 SHA1 均一致后清理本次冗余副本。
        """
        target_name = target_path.name
        if file_id and not self._is_in_cooldown():
            try:
                expected_id = str(int(file_id))
            except (TypeError, ValueError):
                expected_id = None

            if expected_id is not None:
                logger.debug(f"【115】{target_name} 使用秒传返回ID立即确认文件信息")
                size_missing_candidate: Optional[dict] = None
                total_attempts = 1 + len(U115_RAPID_UPLOAD_CONFIRM_DELAYS)
                for attempt in range(total_attempts):
                    if attempt > 0:
                        if self._is_in_cooldown():
                            break
                        time.sleep(U115_RAPID_UPLOAD_CONFIRM_DELAYS[attempt - 1])
                    if self._is_in_cooldown():
                        break
                    info_resp = self._request_api(
                        "GET",
                        "/open/folder/get_info",
                        "data",
                        params={"file_id": int(expected_id)},
                        no_error_log=True,
                    )
                    if (
                        isinstance(info_resp, dict)
                        and str(info_resp.get("file_id", "")) == expected_id
                        and str(info_resp.get("file_category", "")) == "1"
                    ):
                        remote_size = self.__extract_exact_info_size(info_resp)
                        if remote_size == file_size:
                            confirmed = self.__fileitem_from_info(
                                info_resp, target_path, fallback_size=file_size
                            )
                            return self.__reconcile_rapid_upload(
                                confirmed, target_cid=target_cid, file_sha1=file_sha1
                            )
                        if remote_size is None:
                            size_missing_candidate = info_resp

                if size_missing_candidate is not None:
                    confirmed = self.__fileitem_from_info(
                        size_missing_candidate, target_path, fallback_size=file_size
                    )
                    return self.__reconcile_rapid_upload(
                        confirmed, target_cid=target_cid, file_sha1=file_sha1
                    )

        uploaded_item = None if self._is_in_cooldown() else self.get_item(target_path)
        return uploaded_item or self.__build_uploaded_fileitem(
            target_path, local_path, file_size
        )

    def __reconcile_rapid_upload(
        self,
        uploaded: schemas.FileItem,
        *,
        target_cid: Optional[str],
        file_sha1: Optional[str],
    ) -> schemas.FileItem:
        """
        收敛秒传偶发的同内容重名副本，使回执与后续路径查询指向同一文件。

        正常情况只追加一次路径查询；两个 ID 不同时才分页核对目录内的同名、大小和 SHA1。
        仅删除本次秒传返回的冗余副本，保留路径命中项及其他既有文件；证据不足时沿用原回执。
        """
        if (
            not target_cid
            or not file_sha1
            or not uploaded.fileid
            or not uploaded.path
            or self._is_in_cooldown()
        ):
            return uploaded
        target_path = Path(uploaded.path)
        retained = self.get_item(target_path)
        if (
            retained is None
            or not retained.fileid
            or str(retained.fileid) == str(uploaded.fileid)
            or retained.type != "file"
            or retained.name != target_path.name
            or retained.size != uploaded.size
        ):
            return uploaded
        try:
            matched_ids = self.__rapid_upload_content_ids(
                target_cid=str(target_cid),
                target_name=target_path.name,
                expected_size=uploaded.size,
                file_sha1=file_sha1,
            )
            if not {str(uploaded.fileid), str(retained.fileid)}.issubset(matched_ids):
                return uploaded
            current = self.get_item_strict(target_path)
        except Exception as err:
            logger.warn(f"【115】{target_path} 重名副本核验失败，保留原秒传回执：{err}")
            return uploaded
        if (
            current is None
            or str(current.fileid) != str(retained.fileid)
            or current.type != "file"
            or current.name != target_path.name
            or current.size != uploaded.size
        ):
            return uploaded
        try:
            if not self.delete(uploaded):
                raise ValueError("删除接口未确认成功")
        except Exception as err:
            raise StorageQueryError(
                f"【115】{target_path} 秒传已完成，但冗余副本清理结果不确定，"
                f"请人工复核，禁止自动重传：{err}"
            ) from err
        logger.info(
            f"【115】{target_path} 已清理本次秒传冗余副本 {uploaded.fileid}，保留 {current.fileid}"
        )
        return current

    def __rapid_upload_content_ids(
        self,
        *,
        target_cid: str,
        target_name: str,
        expected_size: Optional[int],
        file_sha1: str,
    ) -> set[str]:
        """
        分页取得目标目录中与秒传内容完全匹配（同目录、同名、同大小、同 SHA1）的文件 ID 集合。
        """
        matched: set[str] = set()
        if expected_size is None:
            return matched
        try:
            cid_int = int(target_cid)
        except (TypeError, ValueError) as err:
            raise StorageQueryError(f"【115】目标目录 ID 非法：{target_cid}") from err
        offset = 0
        expected_sha1 = file_sha1.casefold()
        while True:
            entries = self._request_api(
                "GET",
                "/open/ufile/files",
                "data",
                params={
                    "cid": cid_int,
                    "limit": 1000,
                    "offset": offset,
                    "cur": True,
                    "show_dir": 1,
                },
            )
            if not isinstance(entries, list):
                raise StorageQueryError(f"【115】无法核验目录 {target_cid} 的重名文件")
            for entry in entries:
                if (
                    isinstance(entry, dict)
                    and entry.get("fid")
                    and str(entry.get("fc")) == "1"
                    and entry.get("fn") == target_name
                    and str(entry.get("fs")) == str(expected_size)
                    and isinstance(entry.get("sha1"), str)
                    and entry["sha1"].casefold() == expected_sha1
                ):
                    matched.add(str(entry["fid"]))
            if len(entries) < 1000:
                return matched
            offset += len(entries)

    @staticmethod
    def __expected_part_size(part_number: int, part_size: int, file_size: int) -> int:
        """计算第 part_number 片（1-based）的预期字节数。"""
        offset = (part_number - 1) * part_size
        return min(part_size, max(0, file_size - offset))

    def __negotiate_upload_session(
        self,
        local_path: Path,
        target_name: str,
        file_size: int,
        target_param: str,
        file_sha1: str,
        file_preid: str,
    ) -> Optional[dict]:
        """执行 115 Step 1 上传初始化与 Step 2 二次认证，返回整合后的会话元数据。"""
        init_data = {
            "file_name": target_name,
            "file_size": file_size,
            "target": target_param,
            "fileid": file_sha1,
            "preid": file_preid,
        }
        init_resp = self._request_api("POST", "/open/upload/init", data=init_data)
        if not init_resp:
            return None
        if not init_resp.get("state"):
            logger.warn(f"【115】初始化上传失败: {init_resp.get('error')}")
            return None
        init_result = init_resp.get("data") or {}
        logger.debug(f"【115】上传 Step 1 初始化结果: {init_result}")

        bucket_name = init_result.get("bucket")
        object_name = init_result.get("object")
        callback = init_result.get("callback")
        sign_check = init_result.get("sign_check")
        pick_code = init_result.get("pick_code")
        sign_key = init_result.get("sign_key")

        # Step 2: 处理二次认证
        if init_result.get("code") in [700, 701] and sign_check:
            sign_checks = sign_check.split("-")
            start = int(sign_checks[0])
            end = int(sign_checks[1])
            sign_val = self._calc_range_sha1(local_path, start, end)
            init_data.update(
                {"pick_code": pick_code, "sign_key": sign_key, "sign_val": sign_val}
            )
            init_resp = self._request_api("POST", "/open/upload/init", data=init_data)
            if not init_resp:
                return None
            if not init_resp.get("state"):
                logger.warn(f"【115】上传二次认证失败: {init_resp.get('error')}")
                return None
            init_result = init_resp.get("data") or {}
            logger.debug(f"【115】上传 Step 2 二次认证结果: {init_result}")
            pick_code = pick_code or init_result.get("pick_code")
            bucket_name = bucket_name or init_result.get("bucket")
            object_name = object_name or init_result.get("object")
            callback = callback or init_result.get("callback")

        return {
            "init_result": init_result,
            "bucket_name": bucket_name,
            "object_name": object_name,
            "callback": callback,
            "pick_code": pick_code,
        }

    @staticmethod
    def __safe_abort_multipart(bucket: Any, object_name: str, upload_id: str) -> None:
        """尽力中止失效的 OSS 分片上传会话。"""
        abort_fn = getattr(bucket, "abort_multipart_upload", None)
        if not callable(abort_fn):
            return
        try:
            abort_fn(object_name, upload_id)
        except Exception as abort_err:
            logger.debug(f"【115】中止分片上传失败: {abort_err}")

    def __list_authoritative_parts(
        self,
        bucket: Any,
        object_name: str,
        upload_id: str,
        total_parts: int,
        part_size: int,
        file_size: int,
        recorded_parts: Dict[str, dict],
    ) -> Optional[Dict[int, PartInfo]]:
        """
        分页查询 OSS `list_parts` 并与本地续传记录执行严格一致性校验。

        任一分片越界、重复、ETag 为空、大小与预期不符或与本地记录冲突时返回 None。
        """
        list_parts_fn = getattr(bucket, "list_parts", None)
        if not callable(list_parts_fn):
            return None
        verified: Dict[int, PartInfo] = {}
        marker = ""
        try:
            while True:
                res = list_parts_fn(object_name, upload_id, marker=marker)
                for part in getattr(res, "parts", None) or []:
                    part_num = getattr(part, "part_number", None)
                    etag = getattr(part, "etag", None)
                    size = getattr(part, "size", None)
                    if (
                        not isinstance(part_num, int)
                        or isinstance(part_num, bool)
                        or part_num < 1
                        or part_num > total_parts
                        or part_num in verified
                    ):
                        return None
                    if not isinstance(etag, str) or not etag.strip():
                        return None
                    expected_size = self.__expected_part_size(part_num, part_size, file_size)
                    if size != expected_size:
                        return None
                    rec = recorded_parts.get(str(part_num))
                    if not isinstance(rec, dict):
                        return None
                    rec_etag = str(rec.get("etag") or "").strip('"')
                    remote_etag = etag.strip('"')
                    if rec_etag != remote_etag or rec.get("size") != expected_size:
                        return None
                    verified[part_num] = PartInfo(part_num, etag)
                if not getattr(res, "is_truncated", False):
                    break
                next_marker = getattr(res, "next_marker", None)
                if not next_marker or str(next_marker) == str(marker):
                    break
                marker = str(next_marker)
        except Exception as err:
            logger.debug(f"【115】查询 OSS 已上传分片列表失败，回退全新上传: {err}")
            return None
        return verified

    def __try_restore_multipart(
        self,
        *,
        resume_key: str,
        identity: List[Any],
        file_sha1: str,
        file_size: int,
        target_cid: str,
        target_name: str,
        target_param: str,
        auth: oss2.StsAuth,
        endpoint: str,
        expected_part_size: int,
    ) -> Optional[Tuple[Any, str, str, str, dict, str, int, Dict[int, PartInfo]]]:
        """
        尝试基于本地续传记录恢复旧分片上传会话。

        成功返回 `(bucket, bucket_name, object_name, upload_id, callback, pick_code, part_size, uploaded_parts)`；
        任一校验不满足时自动清理记录并尝试中止旧 OSS 会话后返回 None。
        """
        state = self._cache_get_json(resume_key)
        if not state:
            return None
        saved_bucket = state.get("bucket")
        saved_object = state.get("object")
        saved_upload_id = state.get("upload_id")
        saved_pick_code = state.get("pick_code")
        saved_part_size = state.get("part_size")
        saved_parts = state.get("parts")

        valid_meta = (
            state.get("version") == U115_RESUME_STATE_VERSION
            and state.get("identity") == identity
            and state.get("file_sha1") == file_sha1
            and state.get("target_cid") == str(target_cid)
            and state.get("target_name") == target_name
            and isinstance(saved_bucket, str)
            and bool(saved_bucket)
            and isinstance(saved_object, str)
            and bool(saved_object)
            and isinstance(saved_upload_id, str)
            and bool(saved_upload_id)
            and isinstance(saved_pick_code, str)
            and bool(saved_pick_code)
            and isinstance(saved_part_size, int)
            and not isinstance(saved_part_size, bool)
            and saved_part_size == expected_part_size
            and isinstance(saved_parts, dict)
        )
        if not valid_meta:
            self._cache_delete(resume_key)
            return None

        old_bucket = oss2.Bucket(auth, endpoint, saved_bucket)  # noqa
        resume_resp = self._request_api(
            "POST",
            "/open/upload/resume",
            "data",
            data={
                "file_size": file_size,
                "target": target_param,
                "fileid": file_sha1,
                "pick_code": saved_pick_code,
            },
        )
        if not isinstance(resume_resp, dict):
            self._cache_delete(resume_key)
            self.__safe_abort_multipart(old_bucket, saved_object, saved_upload_id)
            return None

        resp_bucket = resume_resp.get("bucket") or saved_bucket
        resp_object = resume_resp.get("object") or saved_object
        fresh_callback = resume_resp.get("callback")
        if (
            resp_bucket != saved_bucket
            or resp_object != saved_object
            or not isinstance(fresh_callback, dict)
            or not fresh_callback.get("callback")
            or not fresh_callback.get("callback_var")
        ):
            self._cache_delete(resume_key)
            self.__safe_abort_multipart(old_bucket, saved_object, saved_upload_id)
            return None

        total_parts = math.ceil(file_size / saved_part_size)
        verified_parts = self.__list_authoritative_parts(
            old_bucket,
            saved_object,
            saved_upload_id,
            total_parts,
            saved_part_size,
            file_size,
            saved_parts,
        )
        if verified_parts is None:
            self._cache_delete(resume_key)
            self.__safe_abort_multipart(old_bucket, saved_object, saved_upload_id)
            return None

        logger.info(
            f"【115】{target_name} 命中分片断点续传，已验证 {len(verified_parts)}/{total_parts} 片"
        )
        return (
            old_bucket,
            saved_bucket,
            saved_object,
            saved_upload_id,
            fresh_callback,
            saved_pick_code,
            saved_part_size,
            verified_parts,
        )

    def upload(
        self,
        target_dir: schemas.FileItem,
        local_path: Path,
        new_name: Optional[str] = None,
    ) -> Optional[schemas.FileItem]:
        """
        实现带单遍哈希复用、秒传快速确认、二次认证与分片断点续传的文件上传。
        """

        def encode_callback(cb: str) -> str:
            """编码 115 OSS 回调参数。"""
            return oss2.utils.b64encode_as_string(cb)

        target_name = new_name or local_path.name
        target_path = Path(target_dir.path) / target_name
        # 单遍流式计算（或命中缓存复用）文件特征值，并同步获取本地文件强身份
        identity, file_sha1, file_preid = self._get_or_calc_upload_digests(local_path)
        file_size = int(identity[3])

        # 获取目标目录 CID（根目录补 "0"，缺 fileid 时按路径查询）
        target_cid = target_dir.fileid
        if not target_cid:
            if target_dir.path == "/":
                target_cid = "0"
            else:
                resolved_dir = self.get_item(Path(target_dir.path))
                if not resolved_dir or not resolved_dir.fileid:
                    logger.warn(f"【115】获取目标上传目录 {target_dir.path} 失败！")
                    return None
                target_cid = resolved_dir.fileid
        target_param = f"U_1_{target_cid}"
        resume_key = self._resume_cache_key(identity, str(target_cid), target_name)

        # Step 1 & Step 2: 初始化上传与二次认证
        session = self.__negotiate_upload_session(
            local_path=local_path,
            target_name=target_name,
            file_size=file_size,
            target_param=target_param,
            file_sha1=file_sha1,
            file_preid=file_preid,
        )
        if not session:
            return None
        init_result = session["init_result"]
        bucket_name = session["bucket_name"]
        object_name = session["object_name"]
        callback = session["callback"]
        pick_code = session["pick_code"]

        # Step 3: 秒传（立即确认 + 有界短退避 + 同内容重名副本收敛）
        if init_result.get("status") == 2:
            logger.info(f"【115】{target_name} 秒传成功")
            self._cache_delete(resume_key)
            return self.__confirm_rapid_upload(
                init_result.get("file_id"),
                target_path,
                local_path,
                file_size,
                target_cid=str(target_cid),
                file_sha1=file_sha1,
            )

        # Step 4: 获取上传凭证
        token_resp = self._request_api("GET", "/open/upload/get_token", "data")
        if not token_resp:
            logger.warn("【115】获取上传凭证失败")
            return None
        logger.debug(
            f"【115】上传 Step 4 获取上传凭证成功，endpoint={token_resp.get('endpoint')}"
        )
        endpoint = token_resp.get("endpoint")
        auth = oss2.StsAuth(
            access_key_id=token_resp.get("AccessKeyId"),
            access_key_secret=token_resp.get("AccessKeySecret"),
            security_token=token_resp.get("SecurityToken"),
        )

        # Step 5 & Step 6: 0 字节单次上传或分片断点续传
        progress_callback = transfer_process(local_path.as_posix())
        part_size = (
            determine_part_size(
                file_size, preferred_size=self.__get_upload_part_size(file_size)
            )
            if file_size > 0
            else 0
        )

        restored = None
        if file_size > 0:
            restored = self.__try_restore_multipart(
                resume_key=resume_key,
                identity=identity,
                file_sha1=file_sha1,
                file_size=file_size,
                target_cid=str(target_cid),
                target_name=target_name,
                target_param=target_param,
                auth=auth,
                endpoint=endpoint,
                expected_part_size=part_size,
            )

        if restored is not None:
            (
                bucket,
                bucket_name,
                object_name,
                upload_id,
                callback,
                pick_code,
                part_size,
                uploaded_parts,
            ) = restored
        else:
            # 未命中续传时，按当前会话的 pick_code 刷新回调并准备全新上传
            resume_resp = self._request_api(
                "POST",
                "/open/upload/resume",
                "data",
                data={
                    "file_size": file_size,
                    "target": target_param,
                    "fileid": file_sha1,
                    "pick_code": pick_code,
                },
            )
            if resume_resp:
                logger.debug(f"【115】上传 Step 5 断点续传结果: {resume_resp}")
                if resume_resp.get("callback"):
                    callback = resume_resp["callback"]
            bucket = oss2.Bucket(auth, endpoint, bucket_name)  # noqa
            upload_id = None
            uploaded_parts = {}

        headers = {
            "X-oss-callback": encode_callback(callback["callback"]),
            "x-oss-callback-var": encode_callback(callback["callback_var"]),
            "x-oss-forbid-overwrite": "false",
        }

        def _verify_oss_callback_result(oss_result) -> bool:
            if oss_result.status != 200:
                logger.warn(f"【115】{target_name} 上传失败，错误码: {oss_result.status}")
                return False
            try:
                callback_result = oss_result.resp.response.json()
            except Exception as parse_err:
                logger.error(f"【115】{target_name} 上传完成回调解析失败: {str(parse_err)}")
                return False
            logger.debug(f"【115】上传 Step 6 回调结果：{callback_result}")
            if not callback_result or not callback_result.get("state"):
                logger.warn(f"【115】{target_name} 上传完成回调失败: {callback_result}")
                return False
            logger.info(f"【115】{target_name} 上传成功")
            return True

        def _persist_resume_state(active_upload_id: str, parts_map: Dict[int, PartInfo]) -> None:
            serialized_parts = {
                str(num): {
                    "etag": info.etag,
                    "size": self.__expected_part_size(num, part_size, file_size),
                }
                for num, info in parts_map.items()
            }
            self._cache_set_json(
                resume_key,
                {
                    "version": U115_RESUME_STATE_VERSION,
                    "identity": identity,
                    "file_sha1": file_sha1,
                    "target_cid": str(target_cid),
                    "target_name": target_name,
                    "pick_code": pick_code,
                    "bucket": bucket_name,
                    "object": object_name,
                    "upload_id": active_upload_id,
                    "part_size": part_size,
                    "parts": serialized_parts,
                    "updated_at": int(time.time()),
                },
            )

        completing = False
        multipart_finished = False
        should_abort_on_exit = False
        try:
            if file_size == 0:
                logger.info(f"【115】开始单次上传空文件: {local_path} -> {target_path}")
                result = bucket.put_object(object_name, b"", headers=headers)
                self._cache_delete(resume_key)
                if not _verify_oss_callback_result(result):
                    return None
            else:
                total_parts = math.ceil(file_size / part_size)
                if not upload_id:
                    logger.info(
                        f"【115】开始上传: {local_path} -> {target_path}，分片大小：{StringUtils.str_filesize(part_size)}"
                    )
                    upload_id = bucket.init_multipart_upload(
                        object_name, params={"encoding-type": "url", "sequential": ""}
                    ).upload_id
                    _persist_resume_state(upload_id, uploaded_parts)

                uploaded_bytes = sum(
                    self.__expected_part_size(num, part_size, file_size)
                    for num in uploaded_parts
                )
                if uploaded_bytes > 0:
                    progress_callback((uploaded_bytes * 100) / file_size)

                with open(local_path, "rb") as raw_file, DropBehindReader(raw_file) as fileobj:
                    for part_number in range(1, total_parts + 1):
                        if part_number in uploaded_parts:
                            continue
                        if global_vars.is_transfer_stopped(local_path.as_posix()):
                            logger.info(f"【115】{local_path} 上传已取消（已保留分片续传进度）！")
                            return None
                        offset = (part_number - 1) * part_size
                        num_to_upload = self.__expected_part_size(
                            part_number, part_size, file_size
                        )
                        if fileobj.tell() != offset:
                            fileobj.seek(offset)
                        logger.info(
                            f"【115】开始上传 {target_name} 分片 {part_number}/{total_parts}: {offset} -> {offset + num_to_upload}"
                        )
                        part_result = bucket.upload_part(
                            object_name,
                            upload_id,
                            part_number,
                            data=SizedFileAdapter(fileobj, num_to_upload),
                        )
                        fileobj.release_consumed()
                        uploaded_parts[part_number] = PartInfo(
                            part_number, part_result.etag
                        )
                        _persist_resume_state(upload_id, uploaded_parts)
                        logger.info(
                            f"【115】{target_name} 分片 {part_number}/{total_parts} 上传完成"
                        )
                        uploaded_bytes += num_to_upload
                        progress_callback((uploaded_bytes * 100) / file_size)

                expected_part_nums = set(range(1, total_parts + 1))
                if set(uploaded_parts.keys()) != expected_part_nums:
                    logger.error(
                        f"【115】{target_name} 分片集合不完整，放弃合并并清理续传记录"
                    )
                    self._cache_delete(resume_key)
                    should_abort_on_exit = True
                    return None

                ordered_parts = [uploaded_parts[i] for i in range(1, total_parts + 1)]
                completing = True
                result = bucket.complete_multipart_upload(
                    object_name, upload_id, ordered_parts, headers=headers
                )
                multipart_finished = True
                self._cache_delete(resume_key)
                if not _verify_oss_callback_result(result):
                    return None
        except oss2.exceptions.OssError as e:
            if e.code == "FileAlreadyExists":
                multipart_finished = True
                self._cache_delete(resume_key)
                logger.warn(f"【115】{target_name} 已存在")
            else:
                if completing:
                    # 完成阶段 OssError（如会话已失效或分片损坏）清除续传状态并中止旧会话
                    self._cache_delete(resume_key)
                    should_abort_on_exit = True
                logger.error(
                    f"【115】{target_name} 上传失败: {e.status}, 错误码: {e.code}, 详情: {e.message}"
                )
                return None
        except Exception as e:
            logger.error(f"【115】{target_name} 上传异常: {e}")
            return None
        finally:
            # 尚无任何已确认分片时直接清理记录并中止空会话，避免 OSS 孤儿分片会话泄漏；
            # 已有分片确认时保留会话与记录供下次断点续传。
            if upload_id and not multipart_finished and (should_abort_on_exit or not uploaded_parts):
                self._cache_delete(resume_key)
                self.__safe_abort_multipart(bucket, object_name, upload_id)
            progress_callback(100)

        # 返回结果
        uploaded_item = self.get_item(target_path)
        if uploaded_item:
            return uploaded_item
        logger.warn(
            f"【115】{target_name} 上传已完成但元数据暂不可见，使用目标路径构造整理结果"
        )
        return self.__build_uploaded_fileitem(target_path, local_path, file_size)

    def __build_uploaded_fileitem(
        self, target_path: Path, local_path: Path, file_size: int
    ) -> schemas.FileItem:
        """
        构造已上传文件项，用于兼容 115 上传成功后目录索引延迟刷新。
        """
        return schemas.FileItem(
            storage=self.schema.value,
            path=target_path.as_posix(),
            type="file",
            name=target_path.name,
            basename=target_path.stem,
            extension=target_path.suffix[1:] or None,
            size=file_size,
            modify_time=local_path.stat().st_mtime if local_path.exists() else None,
        )

    def _open_download_stream(self, download_url: str):
        """
        打开下载流；对第三方 CDN 直链剥离 115 Bearer Authorization 头。
        """
        if self._is_same_origin(download_url, self.base_url):
            return self.session.stream("GET", download_url)

        clean_headers = {
            "User-Agent": "W115Storage/2.0",
            "Accept-Encoding": "gzip, deflate",
        }
        session_headers = getattr(self.session, "headers", None)
        if session_headers:
            for k, v in dict(session_headers).items():
                if str(k).lower() != "authorization":
                    clean_headers[k] = v

        if isinstance(self.session, httpx.Client):
            return httpx.stream(
                "GET",
                download_url,
                headers=clean_headers,
                follow_redirects=True,
                timeout=self.session.timeout,
            )

        # 兼容测试中仅定义 stream(method, url) 的伪造会话
        try:
            sig = inspect.signature(self.session.stream)
            if "headers" in sig.parameters or any(
                p.kind == inspect.Parameter.VAR_KEYWORD for p in sig.parameters.values()
            ):
                return self.session.stream("GET", download_url, headers=clean_headers)
        except (TypeError, ValueError):
            pass
        return self.session.stream("GET", download_url)

    def download(self, fileitem: schemas.FileItem, path: Path = None) -> Optional[Path]:
        """
        带实时进度显示的下载；防空 dict 越界、剥离第三方 CDN Authorization、取消/异常删残片。
        """
        detail = self.get_item(Path(fileitem.path))
        if not detail:
            logger.error(f"【115】获取文件详情失败: {fileitem.name}")
            return None

        download_info = self._request_api(
            "POST", "/open/ufile/downurl", "data", data={"pick_code": detail.pickcode}
        )
        if not isinstance(download_info, dict) or not download_info:
            logger.error(f"【115】获取下载链接失败: {fileitem.name}")
            return None

        first_entry = next(iter(download_info.values()), None)
        url_entry = first_entry.get("url") if isinstance(first_entry, dict) else None
        download_url = url_entry.get("url") if isinstance(url_entry, dict) else None
        if not download_url:
            logger.error(f"【115】下载链接为空: {fileitem.name}")
            return None

        local_path = self._build_download_path(fileitem, path or settings.TEMP_PATH)
        if not local_path:
            return None

        # 获取文件大小
        file_size = detail.size

        # 初始化进度条
        logger.info(f"【115】开始下载: {fileitem.name} -> {local_path}")
        progress_callback = transfer_process(Path(fileitem.path).as_posix())
        completed = False
        cancelled = False

        try:
            local_path.parent.mkdir(parents=True, exist_ok=True)
            with self._open_download_stream(download_url) as r:
                r.raise_for_status()
                downloaded_size = 0

                with open(local_path, "wb") as f:
                    for chunk in r.iter_bytes(chunk_size=self.chunk_size):
                        if global_vars.is_transfer_stopped(fileitem.path):
                            logger.info(f"【115】{fileitem.path} 下载已取消！")
                            cancelled = True
                            r.close()
                            break
                        if chunk:
                            f.write(chunk)
                            downloaded_size += len(chunk)
                            if file_size:
                                progress = (downloaded_size * 100) / file_size
                                progress_callback(progress)

            if cancelled:
                return None
            completed = True
            logger.info(f"【115】下载完成: {fileitem.name}")
            return local_path
        except httpx.RequestError as e:
            logger.error(f"【115】下载网络错误: {fileitem.name} - {str(e)}")
            return None
        except Exception as e:
            logger.error(f"【115】下载失败: {fileitem.name} - {str(e)}")
            return None
        finally:
            if not completed and local_path.exists():
                try:
                    local_path.unlink()
                except OSError:
                    pass
            progress_callback(100)

    def check(self) -> bool:
        return self.access_token is not None

    def delete(self, fileitem: schemas.FileItem) -> bool:
        """
        删除文件/目录；校验 fileid 非空防 TypeError，并严格校验接口返回值。
        """
        if not fileitem:
            return False
        if fileitem.path:
            if self._has_parent_traversal(fileitem.path):
                logger.warn(f"【115】拒绝删除非法路径：{fileitem.path}")
                return False
            normalized_del = posixpath.normpath(str(fileitem.path).replace("\\", "/"))
            if normalized_del.startswith("//"):
                normalized_del = "/" + normalized_del.lstrip("/")
            if normalized_del in ("/", ".", ".."):
                logger.warn(f"【115】不允许删除根目录：{fileitem.path}")
                return False
        file_id = fileitem.fileid
        if file_id is None and fileitem.path:
            resolved = self.get_item(Path(fileitem.path))
            if resolved:
                file_id = resolved.fileid
        if file_id is None:
            logger.warn(f"【115】删除失败：缺少 fileid ({fileitem.path})")
            return False
        try:
            fid_int = int(file_id)
        except (TypeError, ValueError):
            logger.warn(f"【115】删除失败：非法 fileid ({file_id})")
            return False
        try:
            resp = self._request_api(
                "POST", "/open/ufile/delete", data={"file_ids": fid_int}
            )
            if not isinstance(resp, dict) or not resp.get("state"):
                return False
            return True
        except (httpx.HTTPError, NoCheckInException):
            return False

    def rename(self, fileitem: schemas.FileItem, name: str) -> bool:
        """
        重命名文件/目录
        """
        if not fileitem or not self._is_safe_single_name(name):
            logger.warn(f"【115】重命名参数非法: {getattr(fileitem, 'path', None)} -> {name}")
            return False
        file_id = fileitem.fileid
        if file_id is None and fileitem.path:
            resolved = self.get_item(Path(fileitem.path))
            if resolved:
                file_id = resolved.fileid
        if file_id is None:
            logger.warn(f"【115】重命名失败：缺少 fileid ({fileitem.path})")
            return False
        try:
            fid_int = int(file_id)
        except (TypeError, ValueError):
            logger.warn(f"【115】重命名失败：非法 fileid ({file_id})")
            return False
        resp = self._request_api(
            "POST",
            "/open/ufile/update",
            data={"file_id": fid_int, "file_name": name},
        )
        if not isinstance(resp, dict):
            return False
        return bool(resp.get("state"))

    def __get_info_item(self, path: Path) -> Optional[schemas.FileItem]:
        """
        查询指定路径的文件/目录项，无法确认状态时抛出 StorageQueryError。
        接口业务码 20004（记录不存在）、430004（路径不存在）与 0 一样
        视为确认结果，其余错误（网络失败、限流重试用尽、未知业务错误）
        均无法确认目标状态。
        """
        resp = self._request_api(
            "POST",
            "/open/folder/get_info",
            data={"path": path.as_posix()},
            no_error_log=True,
            accepted_codes=U115_GET_INFO_ACCEPTED_CODES,
        )
        if resp is None:
            raise StorageQueryError(f"【115】无法确认文件状态（请求失败或接口错误）: {path}")
        data = resp.get("data") if isinstance(resp, dict) else None
        if not data or not data.get("file_id"):
            # 115 对记录不存在和路径不存在返回不同业务码，两者都可确认目标不存在
            return None
        return self.__fileitem_from_info(data, path)

    def get_item(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取指定路径的文件/目录项
        """
        try:
            return self.__get_info_item(path)
        except Exception as e:
            logger.debug(f"【115】获取文件信息失败: {str(e)}")
            return None

    def get_item_strict(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取指定路径的文件/目录项，无法确认状态时抛出 StorageQueryError。
        """
        try:
            return self.__get_info_item(path)
        except StorageQueryError:
            raise
        except Exception as e:
            raise StorageQueryError(f"【115】查询文件信息失败: {path} - {e}") from e

    def get_folder(self, path: Path) -> Optional[schemas.FileItem]:
        """
        获取指定路径的文件夹，如不存在则创建
        """

        def __find_dir(
            _fileitem: schemas.FileItem, _name: str
        ) -> Optional[schemas.FileItem]:
            """
            查找下级目录中匹配名称的目录
            """
            for sub_folder in self.list(_fileitem):
                if sub_folder.type != "dir":
                    continue
                if sub_folder.name == _name:
                    return sub_folder
            return None

        # 是否已存在
        folder = self.get_item(path)
        if folder:
            return folder
        # 逐级查找和创建目录
        fileitem = schemas.FileItem(storage=self.schema.value, path="/")
        for part in path.parts[1:]:
            dir_file = __find_dir(fileitem, part)
            if dir_file:
                fileitem = dir_file
            else:
                dir_file = self.create_folder(fileitem, part)
                if not dir_file:
                    logger.warn(f"【115】创建目录 {fileitem.path}{part} 失败！")
                    return None
                fileitem = dir_file
        return fileitem

    def detail(self, fileitem: schemas.FileItem) -> Optional[schemas.FileItem]:
        """
        获取文件/目录详细信息
        """
        return self.get_item(Path(fileitem.path))

    def copy(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        复制
        """
        if not fileitem or not self._is_safe_single_name(new_name):
            logger.warn(f"【115】复制参数非法: {getattr(fileitem, 'path', None)} -> {new_name}")
            return False
        orig_path = fileitem.path
        if fileitem.fileid is None:
            if not orig_path:
                return False
            resolved = self.get_item(Path(orig_path))
            if not resolved or resolved.fileid is None:
                logger.warn(f"【115】获取文件 {orig_path} 失败！")
                return False
            fileitem = resolved
        if path.as_posix() == "/":
            dest_cid = "0"
        else:
            dest_fileitem = self.get_item(path)
            if not dest_fileitem or dest_fileitem.type != "dir" or dest_fileitem.fileid is None:
                logger.warn(f"【115】目标路径 {path} 不是一个有效的目录！")
                return False
            dest_cid = dest_fileitem.fileid

        resp = self._request_api(
            "POST",
            "/open/ufile/copy",
            data={
                "file_id": int(fileitem.fileid),
                "pid": int(dest_cid),
            },
        )
        if not isinstance(resp, dict) or not resp.get("state"):
            return False
        if fileitem.name == new_name:
            return True
        new_path = Path(path) / fileitem.name
        new_item = self.get_item(new_path)
        if not new_item:
            return False
        return bool(self.rename(new_item, new_name))

    def move(self, fileitem: schemas.FileItem, path: Path, new_name: str) -> bool:
        """
        移动
        """
        if not fileitem or not self._is_safe_single_name(new_name):
            logger.warn(f"【115】移动参数非法: {getattr(fileitem, 'path', None)} -> {new_name}")
            return False
        orig_path = fileitem.path
        if fileitem.fileid is None:
            if not orig_path:
                return False
            resolved = self.get_item(Path(orig_path))
            if not resolved or resolved.fileid is None:
                logger.warn(f"【115】获取文件 {orig_path} 失败！")
                return False
            fileitem = resolved
        if path.as_posix() == "/":
            dest_cid = "0"
        else:
            dest_fileitem = self.get_item(path)
            if not dest_fileitem or dest_fileitem.type != "dir" or dest_fileitem.fileid is None:
                logger.warn(f"【115】目标路径 {path} 不是一个有效的目录！")
                return False
            dest_cid = dest_fileitem.fileid
        resp = self._request_api(
            "POST",
            "/open/ufile/move",
            data={
                "file_ids": int(fileitem.fileid),
                "to_cid": int(dest_cid),
            },
        )
        if not isinstance(resp, dict) or not resp.get("state"):
            return False
        if fileitem.name == new_name:
            return True
        new_path = Path(path) / fileitem.name
        new_file = self.get_item(new_path)
        if not new_file:
            return False
        return bool(self.rename(new_file, new_name))

    def link(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        pass

    def softlink(self, fileitem: schemas.FileItem, target_file: Path) -> bool:
        pass

    def usage(self) -> Optional[schemas.StorageUsage]:
        """
        查询账号容量，使用 300 秒短期缓存并在风控冷却期返回最后已知容量。

        :return: 以字节计的容量信息；未登录或无可用数据时返回 None
        """
        now = time.time()
        if self._usage_cache is not None and now < self._usage_cache_until:
            return self._usage_cache
        with self._limit_lock:
            if self._limit_until > now:
                return self._usage_cache
        try:
            resp = self._request_api("GET", "/open/user/info", "data")
            if not isinstance(resp, dict) or not resp:
                return self._usage_cache
            space = resp["rt_space_info"]
            usage = schemas.StorageUsage(
                total=space["all_total"]["size"], available=space["all_remain"]["size"]
            )
            self._usage_cache = usage
            self._usage_cache_until = now + 300.0
            return usage
        except NoCheckInException:
            return None

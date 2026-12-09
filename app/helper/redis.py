import asyncio
import hashlib
import hmac
import json
import pickle
import re
import threading
import time
import weakref
from collections import OrderedDict
from typing import Any, Optional, Generator, Tuple, AsyncGenerator, Union, TYPE_CHECKING
from urllib.parse import quote, unquote

from app.core.config import settings
from app.log import logger
from app.utils.mixins import ConfigReloadMixin
from app.utils.singleton import Singleton
from app.utils.url import mask_url_credentials

if TYPE_CHECKING:
    from redis.asyncio import Redis


def _load_redis_attr(name: str) -> Any:
    """
    按需导入 redis 客户端库，未启用 Redis 缓存时不加载（约省 5MB 常驻内存）。
    导入结果写回模块全局，外部仍可通过 app.helper.redis.redis / Redis / AsyncBlockingConnectionPool 访问或替换。
    """
    if name == "redis":
        import redis as value
    elif name == "Redis":
        from redis.asyncio import Redis as value
    elif name == "AsyncBlockingConnectionPool":
        from redis.asyncio import BlockingConnectionPool as value
    else:
        raise AttributeError(f"module {__name__!r} has no attribute {name!r}")
    globals()[name] = value
    return value


def __getattr__(name: str) -> Any:
    """模块级延迟属性（PEP 562），首次访问 redis 相关属性时才导入。"""
    return _load_redis_attr(name)


def _lazy(name: str) -> Any:
    """获取已加载（或已被替换）的 redis 属性，未加载时按需导入。"""
    return globals().get(name) or _load_redis_attr(name)

# 类型缓存集合，针对非容器简单类型
_complex_serializable_types = set()
_simple_serializable_types = set()

# 默认连接参数
_socket_timeout = 30
_socket_connect_timeout = 5
_health_check_interval = 60
# 异步缓存读取失败后的单键冷却时间，按失败次数指数增长并限制最大值。
_async_get_failure_base_seconds = 1.0
_async_get_failure_max_seconds = 30.0
_async_get_failure_state_limit = 1024
_INLINE_CREDENTIAL_PATTERN = re.compile(
    r"(?i)(\b(?:api_?key|access_?token|auth_?token|token|passkey|rsskey|cookie|password|passwd|pwd|secret|sign|signature)\s*=\s*)([^\s&,;#\"']+)"
)


def _mask_cache_key(key: Union[str, bytes], *, encoded: bool = False) -> str:
    """
    生成仅供日志输出的脱敏缓存键文本，遮盖键中 URL 凭据与敏感参数。

    缓存读写仍使用原始键，仅在日志输出前对 api_key、token、passkey、cookie、password 等
    凭据进行脱敏，保留主机、路径与非敏感结构以便排障。

    :param key: 原始缓存键或 Redis 编码键，允许字节串
    :param encoded: 为 True 时先对键内容做 URL 解码再脱敏
    :return: 脱敏后的键文本
    """
    text = key.decode("utf-8", errors="replace") if isinstance(key, bytes) else str(key)
    if encoded:
        if ":key:" in text:
            prefix, raw_tail = text.split(":key:", 1)
            text = f"{prefix}:key:{unquote(raw_tail)}"
        else:
            text = unquote(text)
    masked = mask_url_credentials(text)
    return _INLINE_CREDENTIAL_PATTERN.sub(r"\1<REDACTED>", masked)


_PICKLE_HMAC_PREFIX = b"PICKLE_HMAC"
_BYTES_HMAC_PREFIX = b"BYTES_HMAC"
_HMAC_DIGEST_SIZE = hashlib.sha256().digest_size
_PICKLE_HMAC_DIGEST_SIZE = _HMAC_DIGEST_SIZE


class _CachePayloadVerificationError(ValueError):
    """Redis 缓存载荷签名校验失败或格式不受信任/已废弃（不可恢复，应淘汰重建）。"""


def _sign_cache_payload(prefix: bytes, payload: bytes) -> bytes:
    """使用系统 SECRET_KEY 为带格式前缀的缓存载荷生成 HMAC-SHA256 签名，确保前缀间域分离并防共享 Redis 投毒。"""
    key = str(settings.SECRET_KEY or "").encode("utf-8")
    return hmac.new(key, prefix + b"\x00" + payload, hashlib.sha256).digest()


def _sign_pickle_payload(payload: bytes) -> bytes:
    """使用系统 SECRET_KEY 为 pickle 二进制载荷生成 HMAC-SHA256 签名，防共享 Redis 投毒 RCE。"""
    return _sign_cache_payload(_PICKLE_HMAC_PREFIX, payload)


def _serialize_signed_bytes(payload: bytes) -> bytes:
    """将原始 bytes 载荷封装为带 HMAC-SHA256 签名的 BYTES_HMAC 格式，避免图片等二进制数据额外走 pickle。"""
    signature = _sign_cache_payload(_BYTES_HMAC_PREFIX, payload)
    return _BYTES_HMAC_PREFIX + b"\x00" + signature + payload


def _serialize_signed_pickle(value: Any) -> bytes:
    """将复杂对象序列化为带 HMAC-SHA256 签名的 pickle 载荷。"""
    payload = pickle.dumps(value)
    signature = _sign_pickle_payload(payload)
    return _PICKLE_HMAC_PREFIX + b"\x00" + signature + payload


def serialize(value: Any) -> bytes:
    """
    将值序列化为二进制数据，根据序列化方式标识格式。

    原始 bytes 使用带 HMAC-SHA256 签名的 BYTES_HMAC 封装，复杂对象使用带签名的 PICKLE_HMAC 封装，
    防止未授权篡改共享 Redis 载荷导致反序列化 RCE。
    """

    def _is_container_type(t):
        """
        判断是否为容器类型
        """
        return t in (list, dict, tuple, set)

    vt = type(value)
    # 原始 bytes（如图片、种子二进制等）直走带签名的 BYTES_HMAC，免去额外 pickle 包装开销
    if vt is bytes:
        return _serialize_signed_bytes(value)
    # 针对非容器类型使用缓存策略
    if not _is_container_type(vt):
        # 如果已知需要复杂序列化
        if vt in _complex_serializable_types:
            return _serialize_signed_pickle(value)
        # 如果已知可以简单序列化
        if vt in _simple_serializable_types:
            json_data = json.dumps(value).encode("utf-8")
            return b"JSON" + b"\x00" + json_data
        # 对于未知的非容器类型，尝试简单序列化，如抛出异常，再使用复杂序列化
        try:
            json_data = json.dumps(value).encode("utf-8")
            _simple_serializable_types.add(vt)
            return b"JSON" + b"\x00" + json_data
        except TypeError:
            _complex_serializable_types.add(vt)
            return _serialize_signed_pickle(value)
    else:
        # 针对容器类型，每次尝试简单序列化，不使用缓存
        try:
            json_data = json.dumps(value).encode("utf-8")
            return b"JSON" + b"\x00" + json_data
        except TypeError:
            return _serialize_signed_pickle(value)


def deserialize(value: bytes) -> Any:
    """
    将二进制数据反序列化为原始值，根据格式标识区分序列化方式。

    严禁反序列化未签名的旧 PICKLE 载荷；BYTES_HMAC 与 PICKLE_HMAC 载荷必须通过恒定时间 HMAC 验签后方可解码。
    """
    if b"\x00" not in value:
        raise _CachePayloadVerificationError("Invalid cache payload format")
    format_marker, data = value.split(b"\x00", 1)
    if format_marker == b"JSON":
        return json.loads(data.decode("utf-8"))
    elif format_marker == _BYTES_HMAC_PREFIX:
        if len(data) < _HMAC_DIGEST_SIZE:
            raise _CachePayloadVerificationError("Invalid signed bytes payload length")
        signature = data[:_HMAC_DIGEST_SIZE]
        payload = data[_HMAC_DIGEST_SIZE:]
        expected_signature = _sign_cache_payload(_BYTES_HMAC_PREFIX, payload)
        if not hmac.compare_digest(signature, expected_signature):
            raise _CachePayloadVerificationError("Invalid HMAC signature for bytes cache payload")
        return payload
    elif format_marker == _PICKLE_HMAC_PREFIX:
        if len(data) <= _HMAC_DIGEST_SIZE:
            raise _CachePayloadVerificationError("Invalid signed pickle payload length")
        signature = data[:_HMAC_DIGEST_SIZE]
        payload = data[_HMAC_DIGEST_SIZE:]
        expected_signature = _sign_pickle_payload(payload)
        if not hmac.compare_digest(signature, expected_signature):
            raise _CachePayloadVerificationError("Invalid HMAC signature for pickled cache payload")
        return pickle.loads(payload)
    elif format_marker == b"PICKLE":
        raise _CachePayloadVerificationError("Unsigned pickle cache payload rejected")
    else:
        raise _CachePayloadVerificationError("Unknown serialization format")


class RedisHelper(ConfigReloadMixin, metaclass=Singleton):
    """
    Redis连接和操作助手类，单例模式

    特性：
    - 管理Redis连接池和客户端
    - 提供序列化和反序列化功能
    - 支持内存限制和淘汰策略设置
    - 提供键名生成和区域管理功能
    """
    CONFIG_WATCH = {
        "CACHE_BACKEND_TYPE",
        "CACHE_BACKEND_URL",
        "CACHE_REDIS_MAXMEMORY",
        "CACHE_REDIS_MAX_CONNECTIONS",
        "CACHE_REDIS_POOL_TIMEOUT",
    }

    def __init__(self):
        """
        初始化Redis助手实例
        """
        self.redis_url = settings.CACHE_BACKEND_URL
        self.client = None
        self._connect_lock = threading.RLock()

    def _connect(self):
        """
        建立Redis连接
        """
        if self.client is not None:
            return
        client = None
        try:
            with self._connect_lock:
                if self.client is not None:
                    return
                self.redis_url = settings.CACHE_BACKEND_URL
                connection_pool = _lazy("redis").BlockingConnectionPool.from_url(
                    self.redis_url,
                    decode_responses=False,
                    socket_timeout=_socket_timeout,
                    socket_connect_timeout=_socket_connect_timeout,
                    health_check_interval=_health_check_interval,
                    max_connections=settings.CACHE_REDIS_MAX_CONNECTIONS,
                    timeout=settings.CACHE_REDIS_POOL_TIMEOUT,
                )
                client = _lazy("redis").Redis(connection_pool=connection_pool)
                # 测试连接，确保Redis可用
                client.ping()
                self.client = client
                logger.info(
                    f"Successfully connected to Redis：{mask_url_credentials(self.redis_url)}"
                )
                self.set_memory_limit()
        except Exception as e:
            if client:
                client.close()
            logger.error(f"Failed to connect to Redis: {e}")
            self.client = None
            raise RuntimeError("Redis connection failed") from e

    def on_config_changed(self):
        with self._connect_lock:
            self.redis_url = settings.CACHE_BACKEND_URL
            self.close()
        self._connect()

    def get_reload_name(self):
        return "Redis"

    def set_memory_limit(self, policy: Optional[str] = "allkeys-lru"):
        """
        动态设置Redis最大内存和内存淘汰策略

        :param policy: 淘汰策略（如'allkeys-lru'）
        """
        try:
            # 如果有显式值，则直接使用，为0时说明不限制，如果未配置，开启BIG_MEMORY_MODE时为"1024mb"，未开启时为"256mb"
            maxmemory = settings.CACHE_REDIS_MAXMEMORY or ("1024mb" if settings.BIG_MEMORY_MODE else "256mb")
            self.client.config_set("maxmemory", maxmemory)
            self.client.config_set("maxmemory-policy", policy)
            logger.debug(f"Redis maxmemory set to {maxmemory}, policy: {policy}")
        except Exception as e:
            logger.error(f"Failed to set Redis maxmemory or policy: {e}")

    @staticmethod
    def __get_region(region: Optional[str] = None):
        """
        获取缓存的区（对 region 执行 URL 编码转义，防止 glob 通配符 * / ? / [ ] / : 注入）
        """
        if not region:
            return "region:DEFAULT"
        return f"region:{quote(str(region), safe='')}"

    def __make_redis_key(self, region: str, key: str) -> str:
        """
        获取缓存Key
        """
        # 使用region作为缓存键的一部分
        region = self.__get_region(region)
        return f"{region}:key:{quote(key)}"

    @staticmethod
    def __get_original_key(redis_key: Union[str, bytes]) -> str:
        """
        从Redis键中提取原始key
        """
        try:
            if isinstance(redis_key, bytes):
                redis_key = redis_key.decode("utf-8")
            parts = redis_key.split(":key:")
            return unquote(parts[-1])
        except Exception as e:
            logger.warn(
                f"Failed to parse redis key: {_mask_cache_key(redis_key, encoded=True)}, error: {e}"
            )
            return redis_key

    def set(self, key: str, value: Any, ttl: Optional[int] = None,
            region: Optional[str] = "DEFAULT", **kwargs) -> None:
        """
        设置缓存

        :param key: 缓存的键
        :param value: 缓存的值
        :param ttl: 缓存的存活时间，单位秒
        :param region: 缓存的区
        :param kwargs: 其他参数
        """
        try:
            self._connect()
            redis_key = self.__make_redis_key(region, key)
            # 对值进行序列化
            serialized_value = serialize(value)
            kwargs.pop("maxsize", None)
            self.client.set(redis_key, serialized_value, ex=ttl, **kwargs)
        except Exception as e:
            logger.error(
                f"Failed to set key: {_mask_cache_key(key)} in region: {region}, error: {e}"
            )

    def exists(self, key: str, region: Optional[str] = "DEFAULT") -> bool:
        """
        判断缓存键是否存在

        :param key: 缓存的键
        :param region: 缓存的区
        :return: 存在返回True，否则返回False
        """
        try:
            self._connect()
            redis_key = self.__make_redis_key(region, key)
            return self.client.exists(redis_key) == 1
        except Exception as e:
            logger.error(
                f"Failed to exists key: {_mask_cache_key(key)} region: {region}, error: {e}"
            )
            return False

    def _evict_invalid_key(
        self,
        redis_key: Union[str, bytes],
        display_key: Union[str, bytes],
        region: Optional[str],
        err: Exception,
        *,
        encoded: bool = False,
    ) -> None:
        """验签失败或遇到废弃载荷时降级告警并清理不可恢复的旧键，防止反复触发错误。"""
        logger.warning(
            f"Evicting invalid Redis cache key: "
            f"{_mask_cache_key(display_key, encoded=encoded)} in region: {region}, error: {err}"
        )
        delete_fn = getattr(self.client, "delete", None)
        if callable(delete_fn):
            try:
                delete_fn(redis_key)
            except Exception as del_err:
                logger.debug(
                    f"Failed to evict invalid Redis cache key: "
                    f"{_mask_cache_key(display_key, encoded=encoded)}, error: {del_err}"
                )

    def get(self, key: str, region: Optional[str] = "DEFAULT") -> Optional[Any]:
        """
        获取缓存的值

        :param key: 缓存的键
        :param region: 缓存的区
        :return: 返回缓存的值，如果缓存不存在返回None
        """
        try:
            self._connect()
            redis_key = self.__make_redis_key(region, key)
            value = self.client.get(redis_key)
            if value is not None:
                try:
                    return deserialize(value)
                except _CachePayloadVerificationError as err:
                    self._evict_invalid_key(redis_key, key, region, err)
                    return None
            return None
        except Exception as e:
            logger.error(
                f"Failed to get key: {_mask_cache_key(key)} in region: {region}, error: {e}"
            )
            return None

    def pop(self, key: str, region: Optional[str] = "DEFAULT") -> Optional[Any]:
        """原子读取并删除缓存值。"""
        try:
            self._connect()
            redis_key = self.__make_redis_key(region, key)
            value = self.client.getdel(redis_key)
            if value is None:
                return None
            try:
                return deserialize(value)
            except _CachePayloadVerificationError as err:
                logger.warning(
                    f"Discarded invalid Redis cache key on pop: "
                    f"{_mask_cache_key(key)} in region: {region}, error: {err}"
                )
                return None
        except Exception as e:
            logger.error(
                f"Failed to pop key: {_mask_cache_key(key)} in region: {region}, error: {e}"
            )
            return None

    def delete(self, key: str, region: Optional[str] = "DEFAULT") -> None:
        """
        删除缓存

        :param key: 缓存的键
        :param region: 缓存的区
        """
        try:
            self._connect()
            redis_key = self.__make_redis_key(region, key)
            self.client.delete(redis_key)
        except Exception as e:
            logger.error(
                f"Failed to delete key: {_mask_cache_key(key)} in region: {region}, error: {e}"
            )

    def clear(self, region: Optional[str] = None) -> None:
        """
        清除指定区域的缓存或全部本应用命名空间缓存（严禁调用 flushdb() 影响同库其他应用）

        :param region: 缓存的区
        """
        try:
            self._connect()
            if region:
                cache_region = self.__get_region(region)
                pattern = f"{cache_region}:key:*"
            else:
                pattern = "region:*:key:*"
            with self.client.pipeline() as pipe:
                for key in self.client.scan_iter(pattern):
                    pipe.delete(key)
                pipe.execute()
            if region:
                logger.debug(f"Cleared Redis cache for region: {region}")
            else:
                logger.info("Cleared all MoviePilot Redis cache entries")
        except Exception as e:
            logger.error(f"Failed to clear cache, region: {region}, error: {e}")

    def items(self, region: Optional[str] = None) -> Generator[Tuple[str, Any], None, None]:
        """
        获取指定区域的所有缓存键值对

        :param region: 缓存的区
        :return: 返回键值对生成器
        """
        try:
            self._connect()
            if region:
                cache_region = self.__get_region(region)
                pattern = f"{cache_region}:key:*"
            else:
                pattern = "region:*:key:*"
            for key in self.client.scan_iter(pattern):
                value = self.client.get(key)
                if value is None:
                    continue
                try:
                    deserialized = deserialize(value)
                except _CachePayloadVerificationError as err:
                    self._evict_invalid_key(key, key, region, err, encoded=True)
                    continue
                except ValueError as err:
                    logger.warning(
                        f"Skipping invalid Redis cache item: "
                        f"{_mask_cache_key(key, encoded=True)} in region: {region}, error: {err}"
                    )
                    continue
                yield self.__get_original_key(key), deserialized
        except Exception as e:
            logger.error(f"Failed to get items from Redis, region: {region}, error: {e}")

    def test(self) -> bool:
        """
        测试Redis连接性
        """
        try:
            self._connect()
            return True
        except Exception as e:
            logger.error(f"Redis connection test failed: {e}")
            return False

    def close(self) -> None:
        """
        关闭Redis客户端的连接池
        """
        with self._connect_lock:
            if self.client:
                self.client.close()
                self.client = None
                logger.debug("Redis connection closed")


class AsyncRedisHelper(ConfigReloadMixin, metaclass=Singleton):
    """
    异步Redis连接和操作助手类，单例模式

    特性：
    - 管理异步Redis连接池和客户端
    - 提供序列化和反序列化功能
    - 支持内存限制和淘汰策略设置
    - 提供键名生成和区域管理功能
    - 所有操作都是异步的
    """
    CONFIG_WATCH = {
        "CACHE_BACKEND_TYPE",
        "CACHE_BACKEND_URL",
        "CACHE_REDIS_MAXMEMORY",
        "CACHE_REDIS_MAX_CONNECTIONS",
        "CACHE_REDIS_POOL_TIMEOUT",
    }

    def __init__(self):
        """
        初始化异步Redis助手实例
        """
        self.redis_url = settings.CACHE_BACKEND_URL
        self.client: Optional["Redis"] = None
        self._loop: Optional[asyncio.AbstractEventLoop] = None
        self._connect_lock: Optional[asyncio.Lock] = None
        self._connect_lock_loop: Optional[asyncio.AbstractEventLoop] = None
        self._read_tasks: weakref.WeakKeyDictionary[
            asyncio.AbstractEventLoop,
            dict[tuple[str, str], asyncio.Task[Optional[Any]]],
        ] = weakref.WeakKeyDictionary()
        self._read_failures: weakref.WeakKeyDictionary[
            asyncio.AbstractEventLoop,
            OrderedDict[tuple[str, str], tuple[float, float]],
        ] = weakref.WeakKeyDictionary()
        self._state_lock = threading.RLock()

    def _get_async_read_task(
        self,
        key: str,
        region: Optional[str],
    ) -> Optional[asyncio.Task[Optional[Any]]]:
        """
        合并同一事件循环内相同区域和 key 的读取，并在冷却期内短路请求。
        """
        current_loop = asyncio.get_running_loop()
        identity = (self.__get_region(region), key)
        with self._state_lock:
            failures = self._read_failures.setdefault(current_loop, OrderedDict())
            failure = failures.get(identity)
            if failure is not None and time.monotonic() < failure[0]:
                return None
            tasks = self._read_tasks.setdefault(current_loop, {})
            task = tasks.get(identity)
            if task is None:
                task = current_loop.create_task(
                    self._read_async(key, region, identity)
                )
                tasks[identity] = task
            return task

    async def _evict_invalid_key_async(
        self,
        client: Any,
        redis_key: Union[str, bytes],
        display_key: Union[str, bytes],
        region: Optional[str],
        err: Exception,
        *,
        encoded: bool = False,
    ) -> None:
        """异步路径遇验签失败或废弃载荷时降级告警并清理旧键，不触发 Redis 连接故障退避。"""
        logger.warning(
            f"Evicting invalid Redis cache key (async): "
            f"{_mask_cache_key(display_key, encoded=encoded)} in region: {region}, error: {err}"
        )
        delete_fn = getattr(client, "delete", None)
        if callable(delete_fn):
            try:
                await delete_fn(redis_key)
            except Exception as del_err:
                logger.debug(
                    f"Failed to evict invalid Redis cache key (async): "
                    f"{_mask_cache_key(display_key, encoded=encoded)}, error: {del_err}"
                )

    async def _read_async(
        self,
        key: str,
        region: Optional[str],
        identity: tuple[str, str],
    ) -> Optional[Any]:
        """
        执行一次共享读取，成功时清除退避，失败时记录冷却并只记录一条错误。
        """
        try:
            current_client = await self._connect()
            client = (
                self.client
                if current_client is None or self.client is current_client
                else current_client
            )
            redis_key = self.__make_redis_key(region, key)
            value = await client.get(redis_key)
            if value is None:
                result = None
            else:
                try:
                    result = deserialize(value)
                except _CachePayloadVerificationError as err:
                    await self._evict_invalid_key_async(client, redis_key, key, region, err)
                    self._clear_async_get_failure(identity)
                    return None
            self._clear_async_get_failure(identity)
            return result
        except Exception as e:
            self._record_async_get_failure(identity)
            logger.error(
                f"Failed to get key (async): {_mask_cache_key(key)} in region: {region}, error: {e}"
            )
            return None
        finally:
            current_loop = asyncio.get_running_loop()
            current_task = asyncio.current_task()
            with self._state_lock:
                tasks = self._read_tasks.get(current_loop)
                if tasks is not None and tasks.get(identity) is current_task:
                    tasks.pop(identity, None)

    def _record_async_get_failure(self, identity: tuple[str, str]) -> None:
        """
        为失败的缓存 key 更新有界指数退避状态。
        """
        current_loop = asyncio.get_running_loop()
        with self._state_lock:
            failures = self._read_failures.setdefault(current_loop, OrderedDict())
            previous = failures.get(identity)
            retry_delay = min(
                previous[1] * 2 if previous else _async_get_failure_base_seconds,
                _async_get_failure_max_seconds,
            )
            failures[identity] = (time.monotonic() + retry_delay, retry_delay)
            failures.move_to_end(identity)
            while len(failures) > _async_get_failure_state_limit:
                failures.popitem(last=False)

    def _clear_async_get_failure(self, identity: tuple[str, str]) -> None:
        """
        缓存读写成功后清除该 key 的退避状态。
        """
        current_loop = asyncio.get_running_loop()
        with self._state_lock:
            failures = self._read_failures.get(current_loop)
            if failures is not None:
                failures.pop(identity, None)

    def _get_connect_lock(self, current_loop: asyncio.AbstractEventLoop) -> asyncio.Lock:
        """
        获取当前事件循环对应的异步连接锁
        """
        if self._connect_lock is None or self._connect_lock_loop is not current_loop:
            self._connect_lock = asyncio.Lock()
            self._connect_lock_loop = current_loop
        return self._connect_lock

    async def _connect(self):
        """
        建立异步Redis连接
        """
        current_loop = asyncio.get_running_loop()
        connect_lock = self._get_connect_lock(current_loop)
        client = None
        try:
            async with connect_lock:
                # 检测事件循环是否发生变化，如果变化则重新连接
                if self.client is not None and self._loop is not current_loop:
                    logger.debug("Event loop changed, reconnecting Redis (async)")
                    await self._close_client()
                if self.client is not None:
                    return
                self.redis_url = settings.CACHE_BACKEND_URL
                connection_pool = _lazy("AsyncBlockingConnectionPool").from_url(
                    self.redis_url,
                    decode_responses=False,
                    socket_timeout=_socket_timeout,
                    socket_connect_timeout=_socket_connect_timeout,
                    health_check_interval=_health_check_interval,
                    max_connections=settings.CACHE_REDIS_MAX_CONNECTIONS,
                    timeout=settings.CACHE_REDIS_POOL_TIMEOUT,
                )
                client = _lazy("Redis")(connection_pool=connection_pool)
                self._loop = current_loop
                # 测试连接，确保Redis可用
                await client.ping()
                self.client = client
                logger.info(
                    f"Successfully connected to Redis (async)：{mask_url_credentials(self.redis_url)}"
                )
                await self.set_memory_limit()
        except Exception as e:
            if client:
                await client.close()
            logger.error(f"Failed to connect to Redis (async): {e}")
            self.client = None
            self._loop = None
            raise RuntimeError("Redis async connection failed") from e

    async def _close_client(self):
        """
        关闭当前Redis客户端连接
        """
        if self.client:
            try:
                await self.client.close()
            except Exception:
                pass
            self.client = None
            self._loop = None

    async def on_config_changed(self):
        self.redis_url = settings.CACHE_BACKEND_URL
        await self._close_client()
        await self._connect()

    def get_reload_name(self):
        return "Redis (async)"

    async def set_memory_limit(self, policy: Optional[str] = "allkeys-lru"):
        """
        动态设置Redis最大内存和内存淘汰策略

        :param policy: 淘汰策略（如'allkeys-lru'）
        """
        try:
            # 如果有显式值，则直接使用，为0时说明不限制，如果未配置，开启BIG_MEMORY_MODE时为"1024mb"，未开启时为"256mb"
            maxmemory = settings.CACHE_REDIS_MAXMEMORY or ("1024mb" if settings.BIG_MEMORY_MODE else "256mb")
            await self.client.config_set("maxmemory", maxmemory)
            await self.client.config_set("maxmemory-policy", policy)
            logger.debug(f"Redis maxmemory set to {maxmemory}, policy: {policy} (async)")
        except Exception as e:
            logger.error(f"Failed to set Redis maxmemory or policy (async): {e}")

    @staticmethod
    def __get_region(region: Optional[str] = "DEFAULT"):
        """
        获取缓存的区（对 region 执行 URL 编码转义，防止 glob 通配符注入）
        """
        if not region:
            return "region:DEFAULT"
        return f"region:{quote(str(region), safe='')}"

    def __make_redis_key(self, region: str, key: str) -> str:
        """
        获取缓存Key
        """
        # 使用region作为缓存键的一部分
        region = self.__get_region(region)
        return f"{region}:key:{quote(key)}"

    @staticmethod
    def __get_original_key(redis_key: Union[str, bytes]) -> str:
        """
        从Redis键中提取原始key
        """
        try:
            if isinstance(redis_key, bytes):
                redis_key = redis_key.decode("utf-8")
            parts = redis_key.split(":key:")
            return unquote(parts[-1])
        except Exception as e:
            logger.warn(
                f"Failed to parse redis key: {_mask_cache_key(redis_key, encoded=True)}, error: {e}"
            )
            return redis_key

    async def set(self, key: str, value: Any, ttl: Optional[int] = None,
                  region: Optional[str] = "DEFAULT", **kwargs) -> None:
        """
        异步设置缓存

        :param key: 缓存的键
        :param value: 缓存的值
        :param ttl: 缓存的存活时间，单位秒
        :param region: 缓存的区
        :param kwargs: 其他参数
        """
        try:
            await self._connect()
            redis_key = self.__make_redis_key(region, key)
            # 对值进行序列化
            serialized_value = serialize(value)
            kwargs.pop("maxsize", None)
            await self.client.set(redis_key, serialized_value, ex=ttl, **kwargs)
            self._clear_async_get_failure((self.__get_region(region), key))
        except Exception as e:
            logger.error(
                f"Failed to set key (async): {_mask_cache_key(key)} in region: {region}, error: {e}"
            )

    async def exists(self, key: str, region: Optional[str] = "DEFAULT") -> bool:
        """
        异步判断缓存键是否存在

        :param key: 缓存的键
        :param region: 缓存的区
        :return: 存在返回True，否则返回False
        """
        try:
            await self._connect()
            redis_key = self.__make_redis_key(region, key)
            result = await self.client.exists(redis_key)
            self._clear_async_get_failure((self.__get_region(region), key))
            return result == 1
        except Exception as e:
            logger.error(
                f"Failed to exists key (async): {_mask_cache_key(key)} region: {region}, error: {e}"
            )
            return False

    async def get(self, key: str, region: Optional[str] = "DEFAULT") -> Optional[Any]:
        """
        异步获取缓存的值；同 key 并发读取共享请求，失败期间按指数退避并返回 None

        :param key: 缓存的键
        :param region: 缓存的区
        :return: 返回缓存的值，如果缓存不存在或发生故障返回 None
        """
        task = self._get_async_read_task(key, region)
        if task is None:
            return None
        return await asyncio.shield(task)

    async def delete(self, key: str, region: Optional[str] = "DEFAULT") -> None:
        """
        异步删除缓存

        :param key: 缓存的键
        :param region: 缓存的区
        """
        try:
            await self._connect()
            redis_key = self.__make_redis_key(region, key)
            await self.client.delete(redis_key)
            self._clear_async_get_failure((self.__get_region(region), key))
        except Exception as e:
            logger.error(
                f"Failed to delete key (async): {_mask_cache_key(key)} in region: {region}, error: {e}"
            )

    async def clear(self, region: Optional[str] = None) -> None:
        """
        异步清除指定区域的缓存或全部本应用命名空间缓存（严禁调用 flushdb() 影响同库其他应用）

        :param region: 缓存的区
        """
        try:
            await self._connect()
            if region:
                cache_region = self.__get_region(region)
                pattern = f"{cache_region}:key:*"
            else:
                pattern = "region:*:key:*"
            async with self.client.pipeline() as pipe:
                async for key in self.client.scan_iter(pattern):
                    await pipe.delete(key)
                await pipe.execute()
            if region:
                logger.debug(f"Cleared Redis cache for region (async): {region}")
            else:
                logger.info("Cleared all MoviePilot Redis cache entries (async)")
        except Exception as e:
            logger.error(f"Failed to clear cache (async), region: {region}, error: {e}")

    async def items(self, region: Optional[str] = None) -> AsyncGenerator[Tuple[str, Any], None]:
        """
        获取指定区域的所有缓存键值对

        :param region: 缓存的区
        :return: 返回键值对生成器
        """
        try:
            await self._connect()
            if region:
                cache_region = self.__get_region(region)
                pattern = f"{cache_region}:key:*"
            else:
                pattern = "region:*:key:*"
            async for key in self.client.scan_iter(pattern):
                value = await self.client.get(key)
                if value is None:
                    continue
                try:
                    deserialized = deserialize(value)
                except _CachePayloadVerificationError as err:
                    await self._evict_invalid_key_async(
                        self.client, key, key, region, err, encoded=True
                    )
                    continue
                except ValueError as err:
                    logger.warning(
                        f"Skipping invalid Redis cache item (async): "
                        f"{_mask_cache_key(key, encoded=True)} in region: {region}, error: {err}"
                    )
                    continue
                yield self.__get_original_key(key), deserialized
        except Exception as e:
            logger.error(f"Failed to get items from Redis, region: {region}, error: {e}")

    async def test(self) -> bool:
        """
        异步测试Redis连接性
        """
        try:
            await self._connect()
            return True
        except Exception as e:
            logger.error(f"Redis async connection test failed: {e}")
            return False

    async def close(self) -> None:
        """
        关闭异步Redis客户端的连接池
        """
        await self._close_client()
        logger.debug("Redis async connection closed")

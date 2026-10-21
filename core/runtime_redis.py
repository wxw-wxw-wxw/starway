"""Runtime 专用只读 Redis 客户端。"""

from collections.abc import Callable  # 为测试注入 Redis 客户端工厂。
from typing import Any, Protocol  # 定义 Runtime 只读缓存边界。

from core.runtime_config import AgentRuntimeMemorySettings


class RuntimeRedisConnection(Protocol):
    """只公开 Runtime 上下文缓存实际需要的 Redis 命令。"""

    async def get(self, key: str) -> bytes | str | None:
        """只读取单个缓存键。"""

    async def ping(self) -> bool:
        """检查 Redis 连接可用性。"""

    async def aclose(self) -> None:
        """异步关闭底层连接。"""


class RuntimeRedisAvailability:
    """保存 Redis 最近一次操作得到的可用状态。"""

    def __init__(self, status: str = "unavailable") -> None:
        self.status = status


class RuntimeRedisClient:
    """Redis 异步客户端的只读薄封装，并跟踪连接状态。"""

    def __init__(
        self,
        connection: RuntimeRedisConnection,
        *,
        availability: RuntimeRedisAvailability | None = None,
    ) -> None:
        self._connection = connection
        self.availability = availability or RuntimeRedisAvailability()

    async def get(self, key: str) -> bytes | str | None:
        """读取缓存；连接错误会记录为不可用并交由调用方回退数据库。"""
        try:
            value = await self._connection.get(key)
        except Exception:
            self.availability.status = "unavailable"
            raise
        self.availability.status = "available"
        return value

    async def ping(self) -> bool:
        """探测连接并更新依赖健康状态。"""
        try:
            available = bool(await self._connection.ping())
        except Exception:
            self.availability.status = "unavailable"
            raise
        self.availability.status = (
            "available" if available else "unavailable"
        )
        return available

    async def close(self) -> None:
        """释放底层 Redis 连接池。"""
        await self._connection.aclose()


def create_runtime_redis_client(
    settings: AgentRuntimeMemorySettings,
    *,
    redis_factory: Callable[..., Any] | None = None,
) -> RuntimeRedisClient:
    """按 Runtime 配置创建只读客户端，不在本模块导入时连接 Redis。"""
    if settings.redis_url is None:
        raise ValueError("Runtime Redis URL 未配置")

    if redis_factory is None:
        import redis.asyncio as redis  # 异步 Redis 驱动，仅在启用缓存时加载。

        redis_factory = redis.from_url

    connection = redis_factory(
        settings.redis_url.get_secret_value(),
        socket_connect_timeout=settings.redis_connect_timeout_seconds,
        socket_timeout=settings.redis_read_timeout_seconds,
        decode_responses=False,
    )
    return RuntimeRedisClient(connection)

"""
Runtime 专用 PostgreSQL 连接池生命周期封装。

本模块只在显式调用 create_runtime_database_pool 时导入 asyncpg，
因此导入 Runtime 应用或运行纯契约测试不会触发外部连接。
"""

from collections.abc import Awaitable, Callable
from typing import Any, Protocol

from core.runtime_config import AgentRuntimeDatabaseSettings


class RuntimeDatabasePool(Protocol):
    """只读上下文仓储所需的最小异步查询接口。"""

    async def fetchrow(
        self,
        query: str,
        *args: Any,
    ) -> Any:
        """读取一行数据库记录。"""

    async def fetch(
        self,
        query: str,
        *args: Any,
    ) -> list[Any]:
        """读取多行数据库记录。"""

    async def close(self) -> None:
        """关闭连接池。"""


class RuntimeDatabaseFactory(Protocol):
    """允许应用生命周期显式创建 Runtime 数据库连接池。"""

    def __call__(
        self,
        settings: AgentRuntimeDatabaseSettings,
    ) -> Awaitable[RuntimeDatabasePool]:
        """根据只读配置创建连接池。"""


async def create_runtime_database_pool(
    settings: AgentRuntimeDatabaseSettings,
    *,
    connect_pool: Callable[..., Awaitable[RuntimeDatabasePool]] | None = None,
) -> RuntimeDatabasePool:
    """
    按配置创建 PostgreSQL 连接池。

    connect_pool 仅供测试注入；生产默认路径延迟导入 asyncpg，
    并把查询超时作为连接级 command_timeout 传入驱动。
    """
    if connect_pool is None:
        import asyncpg  # 异步 PostgreSQL 驱动，运行时才加载。

        connect_pool = asyncpg.create_pool

    return await connect_pool(
        dsn=settings.database_url.get_secret_value(),
        min_size=settings.min_pool_size,
        max_size=settings.max_pool_size,
        command_timeout=settings.command_timeout_seconds,
    )


class RuntimeDatabaseLifecycle:
    """管理一次 Runtime 应用实例拥有的连接池。"""

    def __init__(self, pool: RuntimeDatabasePool):
        self._pool = pool

    @property
    def pool(self) -> RuntimeDatabasePool:
        """返回只读查询池，不暴露写事务接口。"""
        return self._pool

    async def close(self) -> None:
        """关闭连接池并释放所有数据库连接。"""
        await self._pool.close()

"""Runtime Redis 只读集成测试。"""

import asyncio  # 对真实 Redis 请求设置有界超时。
import json  # 仅解析预置缓存信封，不向 Redis 写入测试数据。
import os  # 从显式集成测试环境读取 Redis 连接和预置键。
from uuid import uuid4  # 生成不会与业务键冲突的未命中探测键。

import pytest

from core.runtime_config import (
    AGENT_RUNTIME_REDIS_URL_ENV,
    AgentRuntimeMemorySettings,
)
from core.runtime_redis import create_runtime_redis_client
from services.runtime_context_repository import (
    RuntimeContextRepository,
    _cached_turn_to_runtime,
    _MainRecentCacheValue,
    _runtime_context_cache_key,
    _RuntimeCacheEnvelope,
)


def _redis_settings() -> AgentRuntimeMemorySettings:
    """仅从进程环境构造 Redis 测试配置，不读取或打印凭据。"""
    redis_url = os.getenv(AGENT_RUNTIME_REDIS_URL_ENV)
    if not redis_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_REDIS_URL，跳过真实 Redis 集成测试"
        )
    return AgentRuntimeMemorySettings.from_environment(
        {AGENT_RUNTIME_REDIS_URL_ENV: redis_url}
    )


@pytest.mark.asyncio
async def test_runtime_redis_read_only_integration_ping_and_miss():
    """真实 Redis 应支持 PING 和安全 GET 未命中探测。"""
    settings = _redis_settings()
    client = create_runtime_redis_client(settings)
    timeout = (
        settings.redis_connect_timeout_seconds
        + settings.redis_read_timeout_seconds
    )
    try:
        assert await asyncio.wait_for(client.ping(), timeout=timeout)
        missing_key = (
            "starway:g7:context:v2:integration:miss:"
            f"{uuid4()}"
        )
        assert await asyncio.wait_for(
            client.get(missing_key),
            timeout=timeout,
        ) is None
    finally:
        await client.close()


@pytest.mark.asyncio
async def test_runtime_redis_read_only_integration_reads_go_seeded_cache():
    """可选读取 Go 预热的缓存键，确认真实缓存信封可跨语言解析。"""
    settings = _redis_settings()
    key = os.getenv("AGENT_RUNTIME_REDIS_INTEGRATION_KEY")
    if not key:
        pytest.skip(
            "未设置 AGENT_RUNTIME_REDIS_INTEGRATION_KEY，"
            "需要先由 Go 预热一个测试缓存键"
        )

    client = create_runtime_redis_client(settings)
    timeout = (
        settings.redis_connect_timeout_seconds
        + settings.redis_read_timeout_seconds
    )
    try:
        raw = await asyncio.wait_for(client.get(key), timeout=timeout)
        assert raw is not None, "Go 预热的 Redis 缓存键不存在"
        encoded = raw.encode("utf-8") if isinstance(raw, str) else bytes(raw)
        envelope = _RuntimeCacheEnvelope.model_validate(
            json.loads(encoded.decode("utf-8"))
        )
        assert envelope.schema_version == 2
        assert envelope.data_version >= 1
    finally:
        await client.close()


@pytest.mark.asyncio
async def test_runtime_redis_read_only_integration_reads_temporary_admin_seed():
    """用独立测试管理连接短暂预置值，再验证 Runtime 只读客户端命中。"""
    settings = _redis_settings()
    admin_url = os.getenv("AGENT_RUNTIME_REDIS_INTEGRATION_ADMIN_URL")
    if not admin_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_REDIS_INTEGRATION_ADMIN_URL，"
            "跳过真实 Redis 命中测试"
        )

    import redis.asyncio as redis  # 仅用独立测试管理连接预置并清理临时键。

    key = f"starway:g7:integration:readonly:{uuid4()}"
    payload = json.dumps(
        {
            "schema_version": 2,
            "data_version": 1,
            "user_id": "22222222-2222-4222-8222-222222222222",
            "resource_type": "main",
            "resource_id": "33333333-3333-4333-8333-333333333333",
            "conversation_id": "33333333-3333-4333-8333-333333333333",
            "cached_at": "2026-09-12T00:00:00+00:00",
            "data": {"history": []},
        }
    )
    admin = redis.from_url(
        admin_url,
        socket_connect_timeout=settings.redis_connect_timeout_seconds,
        socket_timeout=settings.redis_read_timeout_seconds,
        decode_responses=False,
    )
    client = create_runtime_redis_client(settings)
    timeout = (
        settings.redis_connect_timeout_seconds
        + settings.redis_read_timeout_seconds
    )
    try:
        await asyncio.wait_for(admin.set(key, payload, ex=30), timeout=timeout)
        raw = await asyncio.wait_for(client.get(key), timeout=timeout)
        assert raw is not None, "Runtime 只读客户端未命中测试缓存"
        encoded = raw.encode("utf-8") if isinstance(raw, str) else bytes(raw)
        envelope = _RuntimeCacheEnvelope.model_validate(
            json.loads(encoded.decode("utf-8"))
        )
        assert envelope.schema_version == 2
        assert envelope.data == {"history": []}
    finally:
        await client.close()
        try:
            await asyncio.wait_for(admin.delete(key), timeout=timeout)
        finally:
            await admin.aclose()


# --- 任务 13：真实 Redis 上的 Go/Python v2 双向命中 -------------------------

CROSS_LANGUAGE_USER_ID = "22222222-2222-4222-8222-222222222222"
CROSS_LANGUAGE_CONVERSATION_ID = "33333333-3333-4333-8333-333333333333"
CROSS_LANGUAGE_SIDE_THREAD_ID = "77777777-7777-4777-8777-777777777777"
CROSS_LANGUAGE_MAIN_KEY = (
    "starway:g7:context:v2:main:recent:"
    f"{CROSS_LANGUAGE_USER_ID}:{CROSS_LANGUAGE_CONVERSATION_ID}:"
    "before:20:limit:5:v:18"
)
CROSS_LANGUAGE_SIDE_KEY = (
    "starway:g7:context:v2:side:recent:"
    f"{CROSS_LANGUAGE_USER_ID}:{CROSS_LANGUAGE_CONVERSATION_ID}:"
    f"{CROSS_LANGUAGE_SIDE_THREAD_ID}:before:5:limit:3:v:4"
)
CROSS_LANGUAGE_PROJECTION = "视觉状态：sufficient\n题目：求角 A 的度数"
CROSS_LANGUAGE_SIDE_QUESTION = "Python 播种的旁线问题"
CROSS_LANGUAGE_SIDE_ANSWER = "Python 播种的旁线回答"


@pytest.mark.asyncio
async def test_runtime_redis_cross_language_reads_go_seeded_projection():
    """
    真实 Redis：Python 必须按自己的键与信封规则读到 Go 播种的视觉投影。

    这里刻意复用生产读取路径（键推导 + 信封校验 + 领域对象映射），
    而不是重新解析 JSON，否则只能证明 Python 自己自洽。

    只有编排脚本先跑过 Go 播种阶段才会放行：一旦放行，键不存在就是
    失败，不会被 Skip 掩盖。
    """
    if os.getenv("TEST_REDIS_CROSS_LANGUAGE_PHASE") != "read":
        pytest.skip(
            "未设置 TEST_REDIS_CROSS_LANGUAGE_PHASE=read，"
            "需要先由 Go 播种 v2 跨语言缓存键"
        )
    settings = _redis_settings()
    client = create_runtime_redis_client(settings)
    timeout = (
        settings.redis_connect_timeout_seconds
        + settings.redis_read_timeout_seconds
    )
    try:
        assert (
            _runtime_context_cache_key(
                kind="main:recent",
                user_id=CROSS_LANGUAGE_USER_ID,
                conversation_id=CROSS_LANGUAGE_CONVERSATION_ID,
                data_version=18,
                boundary=20,
                limit=5,
            )
            == CROSS_LANGUAGE_MAIN_KEY
        )
        repository = RuntimeContextRepository(
            None,  # type: ignore[arg-type]
            redis_client=client,  # type: ignore[arg-type]
        )
        cached = await asyncio.wait_for(
            repository._read_context_cache(
                kind="main:recent",
                user_id=CROSS_LANGUAGE_USER_ID,
                conversation_id=CROSS_LANGUAGE_CONVERSATION_ID,
                data_version=18,
                boundary=20,
                limit=5,
                payload_type=_MainRecentCacheValue,
            ),
            timeout=timeout,
        )
        assert cached is not None, "Go 播种的 v2 主线键没有被 Python 命中"
        turn = _cached_turn_to_runtime(cached.history[0])
        assert turn.user_message.content == "Go 播种的历史图片问题"
        assert turn.assistant_message.content == "Go 播种的历史回答"
        assert turn.vision_context is not None
        assert turn.vision_context.status == "sufficient"
        assert (
            turn.vision_context.compact_projection
            == CROSS_LANGUAGE_PROJECTION
        )
    finally:
        await client.close()


@pytest.mark.asyncio
async def test_runtime_redis_cross_language_writes_side_recent_for_go():
    """
    真实 Redis：Python 写出的 v2 旁线键必须能被 Go 读回。

    键由生产函数生成并与冻结字面量逐字符比对，用来证明资源段是
    conversation_id、side_thread_id 只追加一次。清理由 Go 侧验证阶段
    负责，这里额外加 TTL 兜底，避免异常中断留下测试键。
    """
    settings = _redis_settings()
    admin_url = os.getenv("AGENT_RUNTIME_REDIS_INTEGRATION_ADMIN_URL")
    if not admin_url:
        pytest.skip(
            "未设置 AGENT_RUNTIME_REDIS_INTEGRATION_ADMIN_URL，"
            "跳过跨语言写入测试"
        )

    import redis.asyncio as redis  # 仅用独立测试管理连接预置临时键。

    admin = redis.from_url(
        admin_url,
        socket_connect_timeout=settings.redis_connect_timeout_seconds,
        socket_timeout=settings.redis_read_timeout_seconds,
        decode_responses=False,
    )
    reader = create_runtime_redis_client(settings)
    timeout = (
        settings.redis_connect_timeout_seconds
        + settings.redis_read_timeout_seconds
    )
    try:
        key = _runtime_context_cache_key(
            kind="side:recent",
            user_id=CROSS_LANGUAGE_USER_ID,
            conversation_id=CROSS_LANGUAGE_CONVERSATION_ID,
            side_thread_id=CROSS_LANGUAGE_SIDE_THREAD_ID,
            data_version=4,
            boundary=5,
            limit=3,
        )
        assert key == CROSS_LANGUAGE_SIDE_KEY
        payload = json.dumps(
            {
                "schema_version": 2,
                "data_version": 4,
                "user_id": CROSS_LANGUAGE_USER_ID,
                "resource_type": "side",
                "resource_id": CROSS_LANGUAGE_SIDE_THREAD_ID,
                "conversation_id": CROSS_LANGUAGE_CONVERSATION_ID,
                "side_thread_id": CROSS_LANGUAGE_SIDE_THREAD_ID,
                "boundary": 5,
                "limit": 3,
                "cached_at": "2026-09-10T04:00:00+00:00",
                "data": {
                    "history": [
                        {
                            "turn_number": 3,
                            "question_content": (
                                CROSS_LANGUAGE_SIDE_QUESTION
                            ),
                            "answer_content": (
                                CROSS_LANGUAGE_SIDE_ANSWER
                            ),
                        }
                    ]
                },
            }
        )
        await asyncio.wait_for(
            admin.set(key, payload, ex=300),
            timeout=timeout,
        )
        raw = await asyncio.wait_for(reader.get(key), timeout=timeout)
        assert raw is not None, "Python 写出的 v2 旁线键无法被只读客户端读回"
        envelope = _RuntimeCacheEnvelope.model_validate(
            json.loads(bytes(raw).decode("utf-8"))
        )
        assert envelope.schema_version == 2
        assert envelope.resource_id == CROSS_LANGUAGE_SIDE_THREAD_ID
        assert envelope.conversation_id == CROSS_LANGUAGE_CONVERSATION_ID
    finally:
        await reader.close()
        await admin.aclose()

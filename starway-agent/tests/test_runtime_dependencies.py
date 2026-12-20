"""Runtime 真实依赖的降级和生命周期测试。"""

import asyncio
import json
from datetime import UTC, datetime

import pytest

from contracts.agent_runtime import AgentRuntimeRequest
from core.runtime_config import AgentRuntimeMemorySettings, AgentRuntimeSettings
from core.runtime_redis import create_runtime_redis_client  # 创建可注入的只读 Redis 客户端。
from services.runtime_context_repository import (  # 断言纯文字路径仍然接到真实仓储。
    RuntimeContextRepository,
)
from services.runtime_dependencies import (
    RUNTIME_DATABASE_HEALTH_QUERY,
    RuntimeDependencyFactory,
    RuntimeDependencyLifecycle,
    RuntimeHealthSnapshot,
)
from services.runtime_executor import (
    MainWorkflowDependencies,
    SideWorkflowDependencies,
)


VALID_SECRET = "test-runtime-secret-0123456789abcdef"


@pytest.mark.parametrize(
    ("value", "expected"),
    [
        (None, None),
        ("https://internal.example", "https://internal.example"),
        ("http://127.0.0.1:18080", "http://127.0.0.1:18080"),
        ("http://[::1]:18080/", "http://[::1]:18080"),
    ],
)
def test_internal_api_base_url_accepts_only_optional_secure_base(value, expected):
    env = {"AGENT_RUNTIME_SHARED_SECRET": VALID_SECRET}
    if value is not None:
        env["AGENT_RUNTIME_INTERNAL_API_BASE_URL"] = value
    settings = AgentRuntimeSettings.from_environment(env)
    assert settings.internal_api_base_url == expected


@pytest.mark.parametrize(
    "value",
    [
        "http://internal.example",
        "http://localhost.evil.example",
        "https://user:secret@internal.example",
        "https://internal.example/path",
        "https://internal.example?token=secret",
        "https://internal.example:not-a-port",
    ],
)
def test_internal_api_base_url_rejects_unsafe_or_malformed_values(value):
    settings = AgentRuntimeSettings.from_environment(
        {
            "AGENT_RUNTIME_SHARED_SECRET": VALID_SECRET,
            "AGENT_RUNTIME_INTERNAL_API_BASE_URL": value,
        }
    )
    assert settings.internal_api_base_url is None
    assert settings.internal_api_base_url_invalid is True
    # Direct construction remains strict; only environment loading isolates this
    # optional capability so the legacy application can still be assembled.
    with pytest.raises(ValueError, match="AGENT_RUNTIME_INTERNAL_API_BASE_URL"):
        AgentRuntimeSettings(
            shared_secret=VALID_SECRET,
            internal_api_base_url=value,
        )


@pytest.mark.parametrize(
    ("dual_path", "internal_api_url", "expected_status", "expected_url", "invalid"),
    [
        (None, "not-a-url", "disabled", None, True),
        ("true", "not-a-url", "unavailable", None, True),
        ("false", "https://internal.example", "disabled", "https://internal.example", False),
        ("false", None, "disabled", None, False),
    ],
)
def test_optional_internal_api_config_is_isolated_at_runtime_app_assembly(
    dual_path, internal_api_url, expected_status, expected_url, invalid
):
    """正式应用 lifespan 中非法可选图片配置只关闭双路径能力。"""
    from fastapi.testclient import TestClient

    from runtime_app import create_runtime_app

    environment = {
        "AGENT_RUNTIME_SHARED_SECRET": VALID_SECRET,
    }
    if dual_path is not None:
        environment["AGENT_DUAL_PATH_ENABLED"] = dual_path
    if internal_api_url is not None:
        environment["AGENT_RUNTIME_INTERNAL_API_BASE_URL"] = internal_api_url
    settings = AgentRuntimeSettings.from_environment(environment)
    assert settings.internal_api_base_url == expected_url
    assert settings.internal_api_base_url_invalid is invalid

    factory = RuntimeDependencyFactory(settings, environment=environment)
    app = create_runtime_app(settings, runtime_dependency_factory=factory)
    with TestClient(app) as client:
        assert app.state.runtime_stream_service is not None
        response = client.get(
            "/internal/v1/health",
            headers={"X-Starway-Internal-Token": VALID_SECRET},
        )
        assert response.status_code == 503  # core DB/model are intentionally absent
        assert response.json()["dual_path"]["status"] == expected_status


class FakeHealthPool:
    """为健康探测测试提供可控的只读查询池。"""

    def __init__(self):
        self.result = {"?column?": 1}
        self.error: Exception | None = None
        self.queries: list[str] = []

    async def fetchrow(self, query: str, *args):
        self.queries.append(query)
        if self.error is not None:
            raise self.error
        return self.result

    async def fetch(self, query: str, *args):
        return []

    async def close(self):
        return None


class FakeDependencies:
    async def close(self):
        return None


class FakeRedisClient:
    """模拟只读 Redis ping 和关闭生命周期。"""

    def __init__(self):
        self.error: Exception | None = None
        self.ping_count = 0
        self.closed = False

    async def get(self, key: str):
        return None

    async def ping(self):
        self.ping_count += 1
        if self.error is not None:
            raise self.error
        return True

    async def close(self):
        self.closed = True


class FakeRedisConnection:
    """模拟 redis.asyncio 底层连接，记录连接参数并控制失败。"""

    def __init__(self):
        self.error: Exception | None = None
        self.closed = False
        self.values: dict[str, bytes] = {}

    async def get(self, key: str):
        if self.error is not None:
            raise self.error
        return self.values.get(key)

    async def ping(self):
        if self.error is not None:
            raise self.error
        return True

    async def aclose(self):
        self.closed = True


def lifecycle_with_health_pool(pool: FakeHealthPool):
    return RuntimeDependencyLifecycle(
        dependencies=FakeDependencies(),  # type: ignore[arg-type]
        health=RuntimeHealthSnapshot(
            database="available",
            model="available",
            workflow="available",
            rag="disabled",
        ),
        stream_service=object(),  # type: ignore[arg-type]
        database_pool=pool,
        database_health_timeout_seconds=0.05,
    )


@pytest.mark.asyncio
async def test_runtime_health_probe_uses_read_only_query():
    """健康探测只执行 SELECT 1，并保持数据库可用。"""
    pool = FakeHealthPool()
    lifecycle = lifecycle_with_health_pool(pool)

    snapshot = await lifecycle.snapshot()

    assert snapshot.database == "available"
    assert pool.queries == [RUNTIME_DATABASE_HEALTH_QUERY]


def test_runtime_health_dual_path_is_optional_and_does_not_change_legacy_status():
    disabled = RuntimeHealthSnapshot(
        database="available",
        model="available",
        workflow="available",
        rag="disabled",
    )
    assert disabled.as_dict()["dual_path"]["status"] == "disabled"
    unavailable = RuntimeHealthSnapshot(
        database="available",
        model="available",
        workflow="available",
        rag="disabled",
        dual_path="unavailable",
        dual_path_assembly_version="dual-path-main-assembly-v1",
    )
    assert unavailable.status == "ok"
    assert unavailable.as_dict()["dual_path"] == {
        "status": "unavailable",
        "assembly_version": "dual-path-main-assembly-v1",
        "checked_at": None,
    }


def test_runtime_health_python_checked_at_golden_matches_go_parser_fixture():
    """固定时钟健康载荷与 Go 健康解析器的跨语言黄金字节一致。"""
    snapshot = RuntimeHealthSnapshot(
        database="available",
        model="available",
        workflow="available",
        rag="disabled",
        dual_path="available",
        dual_path_assembly_version="dual-path-main-assembly-v1",
        dual_path_checked_at=datetime(2020, 1, 2, 3, 4, 5, 123456, tzinfo=UTC),
    )
    payload = {
        "service": "starway-agent-runtime",
        "contract_version": "1.5",
        **snapshot.as_dict(),
    }
    expected = (
        '{"service":"starway-agent-runtime","contract_version":"1.5",'
        '"status":"ok","dependencies":{"database":"available",'
        '"model":"available","workflow":"available","rag":"disabled"},'
        '"dual_path":{"status":"available",'
        '"assembly_version":"dual-path-main-assembly-v1",'
        '"checked_at":"2020-01-02T03:04:05.123456+00:00"}}'
    )
    assert json.dumps(payload, separators=(",", ":"), ensure_ascii=False) == expected


@pytest.mark.asyncio
async def test_runtime_health_publishes_dual_path_timestamp_with_probe_snapshot():
    lifecycle = RuntimeDependencyLifecycle(
        dependencies=FakeDependencies(),  # type: ignore[arg-type]
        health=RuntimeHealthSnapshot(
            database="available",
            model="available",
            workflow="available",
            rag="disabled",
            dual_path="available",
            dual_path_assembly_version="dual-path-main-assembly-v1",
        ),
        stream_service=object(),  # type: ignore[arg-type]
        database_pool=FakeHealthPool(),
    )

    snapshot = await lifecycle.snapshot()
    payload = snapshot.as_dict()

    assert snapshot.dual_path_checked_at is not None
    assert snapshot.dual_path_checked_at.tzinfo is UTC
    assert payload["dual_path"]["status"] == "available"
    assert payload["dual_path"]["assembly_version"] == "dual-path-main-assembly-v1"
    assert datetime.fromisoformat(payload["dual_path"]["checked_at"]).tzinfo is not None
    assert payload["dependencies"]["database"] == snapshot.database


@pytest.mark.asyncio
async def test_shared_close_attempts_every_resource_and_retries_only_failures():
    class Closeable:
        def __init__(self, *, fail_once: bool = False):
            self.calls = 0
            self.fail_once = fail_once

        async def close(self):
            self.calls += 1
            if self.fail_once:
                self.fail_once = False
                raise RuntimeError("private close failure")

    first = Closeable()
    second = Closeable(fail_once=True)
    third = Closeable()
    dependencies = RuntimeDependencyFactory._build_unavailable_dependencies(
        message="unavailable",
        closeables=(first, second, third),
    )

    first_report = await dependencies.close()
    assert first_report.complete is False
    assert first_report.attempted == 3
    assert first_report.closed == 2
    assert first_report.failed_categories == ("resource_2",)
    assert (first.calls, second.calls, third.calls) == (1, 1, 1)

    retry_report = await dependencies.close()
    assert retry_report.complete is True
    assert retry_report.attempted == 1
    assert retry_report.closed == 1
    assert retry_report.failed_categories == ()
    assert (first.calls, second.calls, third.calls) == (1, 2, 1)


@pytest.mark.asyncio
async def test_shared_close_timeout_keeps_swallowing_task_registered_and_retries_remaining():
    entered = asyncio.Event()
    release = asyncio.Event()

    class BlockingClose:
        def __init__(self):
            self.calls = 0
            self.finished = asyncio.Event()

        async def close(self):
            self.calls += 1
            entered.set()
            try:
                await release.wait()
            except asyncio.CancelledError:
                # Model a dependency which swallows cancellation while closing.
                await release.wait()
            finally:
                self.finished.set()

    class CountingClose:
        def __init__(self):
            self.calls = 0

        async def close(self):
            self.calls += 1

    later = CountingClose()
    blocked = BlockingClose()
    dependencies = RuntimeDependencyFactory._build_unavailable_dependencies(
        message="unavailable",
        closeables=(later, blocked),
    )

    first = await dependencies.close(timeout_seconds=0.02)
    assert entered.is_set()
    assert first.complete is False
    assert first.failed_categories == ("close_incomplete",)
    assert (blocked.calls, later.calls) == (1, 0)

    release.set()
    await asyncio.wait_for(blocked.finished.wait(), timeout=1.0)
    second = await dependencies.close(timeout_seconds=0.2)
    assert second.complete is True
    assert (blocked.calls, later.calls) == (1, 1)


@pytest.mark.asyncio
async def test_runtime_health_probe_marks_database_unavailable_on_error():
    """数据库查询失败时只更新健康状态，不向调用方抛出异常。"""
    pool = FakeHealthPool()
    pool.error = RuntimeError("database offline")
    lifecycle = lifecycle_with_health_pool(pool)

    snapshot = await lifecycle.snapshot()

    assert snapshot.database == "unavailable"
    assert snapshot.status == "degraded"


@pytest.mark.asyncio
async def test_runtime_health_probe_recovers_after_database_returns():
    """数据库恢复后后续探测应恢复为可用。"""
    pool = FakeHealthPool()
    pool.error = RuntimeError("database offline")
    lifecycle = lifecycle_with_health_pool(pool)

    unavailable = await lifecycle.snapshot()
    pool.error = None
    available = await lifecycle.snapshot()

    assert unavailable.database == "unavailable"
    assert available.database == "available"
    assert available.status == "ok"


@pytest.mark.asyncio
async def test_runtime_health_probe_marks_timeout_unavailable():
    """查询超过健康超时后应安全标记为不可用。"""
    class SlowPool(FakeHealthPool):
        async def fetchrow(self, query: str, *args):
            self.queries.append(query)
            await asyncio.sleep(0.2)
            return self.result

    lifecycle = lifecycle_with_health_pool(SlowPool())
    snapshot = await lifecycle.snapshot()

    assert snapshot.database == "unavailable"


@pytest.mark.asyncio
async def test_runtime_health_probe_marks_redis_unavailable_and_recovers():
    """Redis 探测失败只降低健康状态；同一客户端恢复后健康随之恢复。"""
    redis_client = FakeRedisClient()
    redis_client.error = OSError("redis offline")
    lifecycle = RuntimeDependencyLifecycle(
        dependencies=FakeDependencies(),  # type: ignore[arg-type]
        health=RuntimeHealthSnapshot(
            database="available",
            model="available",
            workflow="available",
            rag="disabled",
            redis="unavailable",
        ),
        stream_service=object(),  # type: ignore[arg-type]
        redis_client=redis_client,  # type: ignore[arg-type]
    )

    unavailable = await lifecycle.snapshot()
    assert unavailable.redis == "unavailable"
    assert unavailable.status == "degraded"
    assert unavailable.as_dict()["dependencies"]["redis"] == "unavailable"

    redis_client.error = None
    recovered = await lifecycle.snapshot()
    assert recovered.redis == "available"
    assert recovered.status == "ok"
    assert redis_client.ping_count == 2


@pytest.mark.asyncio
async def test_dependency_factory_starts_degraded_when_redis_is_unavailable():
    """Redis 配置有效但服务离线时 Runtime 保持启动并记录可恢复降级。"""
    redis_client = FakeRedisClient()
    redis_client.error = OSError("redis offline")
    settings = AgentRuntimeSettings(
        shared_secret=VALID_SECRET,
    )
    lifecycle = await RuntimeDependencyFactory(
        settings,
        environment={
            "AGENT_RUNTIME_REDIS_URL": "redis://localhost:6379/0",
        },
        redis_client_factory=lambda _: redis_client,
    )()

    snapshot = await lifecycle.snapshot()
    assert snapshot.redis == "unavailable"
    assert snapshot.status == "degraded"
    assert redis_client.ping_count == 2

    await lifecycle.close()
    assert redis_client.closed is True


@pytest.mark.asyncio
async def test_runtime_redis_client_exposes_only_bounded_read_operations():
    """Redis 适配器只暴露 GET、PING 和关闭，并更新可用状态。"""
    connection = FakeRedisConnection()
    connection.values["cache-key"] = b"cached-value"
    captured = {}

    def fake_redis_factory(url: str, **options):
        captured["url"] = url
        captured["options"] = options
        return connection

    settings = AgentRuntimeMemorySettings(
        redis_url="redis://localhost:6379/0",
        redis_connect_timeout_seconds=0.2,
        redis_read_timeout_seconds=0.4,
    )
    client = create_runtime_redis_client(
        settings,
        redis_factory=fake_redis_factory,
    )

    assert captured == {
        "url": "redis://localhost:6379/0",
        "options": {
            "socket_connect_timeout": 0.2,
            "socket_timeout": 0.4,
            "decode_responses": False,
        },
    }
    assert not hasattr(client, "set")
    assert await client.get("cache-key") == b"cached-value"
    assert client.availability.status == "available"

    connection.error = OSError("redis offline")
    with pytest.raises(OSError):
        await client.get("cache-key")
    assert client.availability.status == "unavailable"

    connection.error = None
    assert await client.ping() is True
    assert client.availability.status == "available"
    await client.close()
    assert connection.closed is True


def test_dependency_factory_configures_model_client(
    monkeypatch,
):
    """模型客户端应使用显式超时并关闭 SDK 自动重试。"""
    captured_options = {}
    fake_client = object()

    def fake_async_openai(**options):
        captured_options.update(options)
        return fake_client

    monkeypatch.setattr(
        "openai.AsyncOpenAI",
        fake_async_openai,
    )

    settings = AgentRuntimeSettings(
        shared_secret=VALID_SECRET,
        model_api_key="model-key-for-test",
        model_base_url="https://model.example/v1",
        model_timeout_seconds=45.0,
    )

    client, status = RuntimeDependencyFactory(
        settings,
        environment={},
    )._build_model_client()

    assert client is fake_client
    assert status == "available"
    assert captured_options == {
        "api_key": "model-key-for-test",
        "base_url": "https://model.example/v1",
        "timeout": 45.0,
        "max_retries": 0,
    }

@pytest.mark.asyncio
async def test_dependency_factory_degrades_without_database():
    """缺少只读数据库时不建立连接，模型可用状态仍单独报告。"""
    settings = AgentRuntimeSettings(
        shared_secret=VALID_SECRET,
        model_api_key="model-key-for-test",
    )

    lifecycle = await RuntimeDependencyFactory(
        settings,
        environment={},
    )()

    snapshot = await lifecycle.snapshot()
    assert snapshot.status == "degraded"
    assert snapshot.database == "unavailable"
    assert snapshot.model == "available"
    assert snapshot.workflow == "unavailable"
    assert snapshot.rag == "disabled"
    assert lifecycle.learning_event_extractor is not None

    await lifecycle.close()
    await lifecycle.close()


@pytest.mark.asyncio
async def test_dependency_factory_marks_missing_model_and_database_safe():
    """核心依赖都缺失时仍返回可关闭的安全降级生命周期。"""
    settings = AgentRuntimeSettings(
        shared_secret=VALID_SECRET,
    )

    lifecycle = await RuntimeDependencyFactory(
        settings,
        environment={},
    )()

    snapshot = await lifecycle.snapshot()
    assert snapshot.as_dict() == {
        "status": "degraded",
        "dependencies": {
            "database": "unavailable",
            "model": "unavailable",
            "workflow": "unavailable",
            "rag": "disabled",
            # 核心依赖缺失时复习一定不可用，健康检查必须如实报告。
            "review": "unavailable",
        },
        "dual_path": {
            "status": "disabled",
            "assembly_version": "dual-path-main-assembly-v1",
            "checked_at": snapshot.dual_path_checked_at.astimezone(UTC).isoformat(),
        },
    }
    assert lifecycle.learning_event_extractor is None
    await lifecycle.close()

def test_dependency_factory_separates_streaming_strategies(
    monkeypatch,
):
    """主回答和旁路回答应使用不同的流式策略。"""

    created_clients = []

    class FakeStreamingClient:
        def __init__(
            self,
            client,
            **options,
        ):
            self.client = client
            self.options = options
            created_clients.append(self)

    monkeypatch.setattr(
        "agent.clients.llm_client."
        "OpenAICompatibleLLMClient",
        FakeStreamingClient,
    )

    model_client = object()
    settings = AgentRuntimeSettings(
        shared_secret=VALID_SECRET,
        model_api_key="model-key-for-test",
        main_model="main-test-model",
        side_model="side-test-model",
    )

    dependencies = RuntimeDependencyFactory(
        settings,
        environment={},
    )._build_workflow_dependencies(
        database_pool=FakeHealthPool(),
        model_client=model_client,
        vector_store=None,
        closeables=(),
    )

    assert len(created_clients) == 2

    main_client = created_clients[0]
    side_client = created_clients[1]

    assert main_client.client is model_client
    assert main_client.options == {
        "thinking_enabled": True,
        "reasoning_effort": "high",
    }

    assert side_client.client is model_client
    assert side_client.options == {
        "thinking_enabled": False,
    }

    assert (
        dependencies.main.llm_client
        is main_client
    )
    assert (
        dependencies.side.llm_client
        is side_client
    )


class FakeVisionHttpClient:
    """记录 aclose 次数的视觉专用 HTTP 客户端替身。"""

    def __init__(self, events: list[str] | None = None) -> None:
        self.close_count = 0
        self._events = events

    async def aclose(self) -> None:
        self.close_count += 1
        if self._events is not None:
            self._events.append("vision_http_client")


class FakeSharedModelClient:
    """共享模型客户端替身：只关心它有没有被关闭。"""

    def __init__(self, events: list[str] | None = None) -> None:
        self.close_count = 0
        self._events = events

    async def close(self) -> None:
        self.close_count += 1
        if self._events is not None:
            self._events.append("shared_model_client")


class RecordingHealthPool(FakeHealthPool):
    """在关闭时记录顺序的只读池替身。"""

    def __init__(self, events: list[str]) -> None:
        super().__init__()
        self._events = events

    async def close(self) -> None:
        self._events.append("database_pool")


class FakeReviewModelClient:
    """复习模型客户端替身：让复习维持可用且不产生额外副作用。"""

    async def close(self) -> None:
        return None


def build_image_request() -> AgentRuntimeRequest:
    """构造一个带一张图片的 main 请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "runtime-image-request",
            "run_id": (
                "11111111-1111-4111-8111-111111111111"
            ),
            "mode": "main",
            "user": {
                "id": (
                    "22222222-2222-4222-8222-222222222222"
                ),
                "role": "student",
            },
            "conversation": {
                "id": (
                    "33333333-3333-4333-8333-333333333333"
                ),
                "subject": "physics",
                "education_stage": "high",
            },
            "message": {
                "id": (
                    "44444444-4444-4444-8444-444444444444"
                ),
                "sequence_number": 11,
                "content": "请解释这道题。",
            },
            "context_policy": {
                "before_sequence": 11,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "locale": "zh-CN",
            "deadline_at": "2099-01-01T00:00:00+08:00",
            "images": [
                {
                    "id": (
                        "99999999-9999-4999-8999-999999999999"
                    ),
                    "ordinal": 1,
                    "mime_type": "image/png",
                    "size_bytes": 123456,
                    "width": 1600,
                    "height": 900,
                    "sha256": "0123456789abcdef" * 4,
                    "fetch_url": (
                        "https://objects.test/vision/one.png"
                        "?sig=fixed"
                    ),
                    "expires_at": (
                        "2099-01-01T00:00:00+08:00"
                    ),
                }
            ],
        }
    )


def build_available_factory(
    monkeypatch,
    *,
    vision_client_factory,
    shared_model_client,
    database_pool,
    environment=None,
):
    """
    构造一个核心依赖可用、但不连接真实数据库的工厂。

    只读池、模型客户端和视觉 HTTP 客户端都换成替身：
    装配路径与生产一致，但不建立任何真实连接。
    """
    monkeypatch.setattr(
        "openai.AsyncOpenAI",
        lambda **options: shared_model_client,
    )
    monkeypatch.setattr(
        "services.runtime_dependencies.create_vision_http_client",
        vision_client_factory,
    )

    factory = RuntimeDependencyFactory(
        AgentRuntimeSettings(
            shared_secret=VALID_SECRET,
            model_api_key="model-key-for-test",
        ),
        environment={} if environment is None else environment,
    )

    async def fake_build_database(environment):
        return database_pool, "available"

    monkeypatch.setattr(
        factory,
        "_build_database",
        fake_build_database,
    )

    # 复习模型的真实 SDK 客户端与本次断言无关：换成替身，
    # 让复习保持"可用"而不引入无关的第三方客户端对象。
    monkeypatch.setattr(
        factory,
        "_build_review_model_client",
        lambda: FakeReviewModelClient(),
    )

    return factory


def failing_vision_client_factory():
    """视觉 HTTP 客户端本身创建失败。"""
    raise RuntimeError("视觉 HTTP 客户端构造失败")


def working_vision_client_factory(client):
    """视觉 HTTP 客户端创建成功，返回指定替身。"""

    def factory(settings):
        return client

    return factory


@pytest.mark.asyncio
async def test_dependency_factory_keeps_text_runtime_after_vision_failure(
    monkeypatch,
):
    """
    视觉专用依赖构造失败时：只回滚视觉 HTTP 客户端，
    返回 vision_analysis_service=None，纯文字 main、side 和复习继续可用。
    """
    shared_model_client = FakeSharedModelClient()
    vision_client = FakeVisionHttpClient()

    def exploding_vision_service(**options):
        raise RuntimeError("视觉分析服务构造失败")

    monkeypatch.setattr(
        "services.runtime_dependencies.VisionAnalysisService",
        exploding_vision_service,
    )

    factory = build_available_factory(
        monkeypatch,
        vision_client_factory=(
            working_vision_client_factory(vision_client)
        ),
        shared_model_client=shared_model_client,
        database_pool=FakeHealthPool(),
    )

    lifecycle = await factory()

    assert lifecycle.dependencies.vision_analysis_service is None

    # 纯文字 Runtime 仍然接到真实仓储与真实流式客户端。
    assert isinstance(
        lifecycle.dependencies.context_repository,
        RuntimeContextRepository,
    )
    assert isinstance(
        lifecycle.dependencies.main,
        MainWorkflowDependencies,
    )
    assert isinstance(
        lifecycle.dependencies.side,
        SideWorkflowDependencies,
    )

    assert lifecycle.health.workflow == "available"
    assert lifecycle.health.model == "available"
    assert lifecycle.health.status == "ok"

    # 视觉专用客户端恰好关闭一次，共享模型客户端没有被降级路径关闭。
    assert vision_client.close_count == 1
    assert shared_model_client.close_count == 0

    await lifecycle.close()


@pytest.mark.asyncio
async def test_dependency_factory_installs_opted_in_dual_path_request_factory(
    monkeypatch,
):
    """正式 lifespan 工厂只在显式有效配置时安装真实请求工厂。"""
    from tests.test_dual_path_model_config import _enabled_environment

    model_client = FakeSharedModelClient()
    lifecycle = await build_available_factory(
        monkeypatch,
        vision_client_factory=failing_vision_client_factory,
        shared_model_client=model_client,
        database_pool=FakeHealthPool(),
        environment=_enabled_environment(),
    )()

    assert lifecycle.dependencies.dual_path is not None
    assert lifecycle.dependencies.dual_path.request_factory is not None
    assert lifecycle.health.dual_path == "available"
    assert lifecycle.health.status == "ok"

    report = await lifecycle.close()
    assert report.complete is True
    assert model_client.close_count == 1


@pytest.mark.asyncio
async def test_dependency_factory_never_closes_shared_model_client_on_vision_failure(
    monkeypatch,
):
    """
    视觉降级路径不得关闭仍由核心 Runtime 使用的共享模型客户端。

    这里同时证明这个零值不是因为共享客户端从未登记：
    正常生命周期关闭时它会被释放恰好一次。
    """
    shared_model_client = FakeSharedModelClient()
    vision_client = FakeVisionHttpClient()

    factory = build_available_factory(
        monkeypatch,
        vision_client_factory=(
            working_vision_client_factory(vision_client)
        ),
        shared_model_client=shared_model_client,
        database_pool=FakeHealthPool(),
    )

    def exploding_vision_service(**options):
        raise RuntimeError("视觉分析服务构造失败")

    monkeypatch.setattr(
        "services.runtime_dependencies.VisionAnalysisService",
        exploding_vision_service,
    )

    lifecycle = await factory()

    # 降级路径只回滚了视觉专用客户端。
    assert vision_client.close_count == 1
    assert shared_model_client.close_count == 0

    # 共享模型客户端仍然在册：正常关闭时才被释放，且只释放一次。
    await lifecycle.close()
    assert shared_model_client.close_count == 1


@pytest.mark.asyncio
async def test_dependency_factory_returns_fixed_error_for_image_request(
    monkeypatch,
):
    """
    视觉降级后，带图片请求得到固定的可重试错误。
    """
    factory = build_available_factory(
        monkeypatch,
        vision_client_factory=failing_vision_client_factory,
        shared_model_client=FakeSharedModelClient(),
        database_pool=FakeHealthPool(),
    )

    lifecycle = await factory()

    assert lifecycle.dependencies.vision_analysis_service is None

    events = [
        json.loads(line)
        async for line in lifecycle.stream_service.stream(
            build_image_request()
        )
    ]

    assert events[0]["type"] == "progress"
    assert events[0]["stage"] == "analyzing_images"

    assert events[-1]["type"] == "error"
    assert (
        events[-1]["code"]
        == "vision_dependency_unavailable"
    )
    assert events[-1]["retryable"] is True
    assert (
        events[-1]["message"]
        == "图片分析服务暂时不可用，请稍后重试"
    )

    await lifecycle.close()


@pytest.mark.asyncio
async def test_dependency_factory_closes_vision_client_exactly_once(
    monkeypatch,
):
    """
    正常生命周期里视觉专用 HTTP 客户端只登记一次，
    重复关闭仍然保持幂等。
    """
    vision_client = FakeVisionHttpClient()
    shared_model_client = FakeSharedModelClient()

    factory = build_available_factory(
        monkeypatch,
        vision_client_factory=(
            working_vision_client_factory(vision_client)
        ),
        shared_model_client=shared_model_client,
        database_pool=FakeHealthPool(),
    )

    lifecycle = await factory()

    assert vision_client.close_count == 0

    await lifecycle.close()
    assert vision_client.close_count == 1
    assert shared_model_client.close_count == 1

    # 第二次关闭不改写任何计数：关闭序列整体幂等。
    await lifecycle.close()
    assert vision_client.close_count == 1
    assert shared_model_client.close_count == 1


@pytest.mark.asyncio
async def test_dependency_factory_closes_registered_resources_in_reverse(
    monkeypatch,
):
    """
    视觉依赖已经构造成功、而后续 Runtime 工厂装配失败时：
    按逆序关闭所有已经登记的资源后重新抛出，防止启动失败泄漏连接。
    """
    events: list[str] = []

    vision_client = FakeVisionHttpClient(events)
    shared_model_client = FakeSharedModelClient(events)
    database_pool = RecordingHealthPool(events)

    factory = build_available_factory(
        monkeypatch,
        vision_client_factory=(
            working_vision_client_factory(vision_client)
        ),
        shared_model_client=shared_model_client,
        database_pool=database_pool,
    )

    def exploding_stream_service(*args, **kwargs):
        raise RuntimeError("流服务装配失败")

    monkeypatch.setattr(
        "services.runtime_dependencies.RuntimeStreamService",
        exploding_stream_service,
    )

    with pytest.raises(RuntimeError):
        await factory()

    # 登记顺序是 pool → model → vision，释放必须严格逆序。
    assert events == [
        "vision_http_client",
        "shared_model_client",
        "database_pool",
    ]

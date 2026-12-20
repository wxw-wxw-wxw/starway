"""请求级工厂与异步阶段所有权的承重测试。"""

from __future__ import annotations

import asyncio
from dataclasses import replace
from datetime import UTC, datetime, timedelta
from types import SimpleNamespace
from typing import Any
from uuid import uuid4

import pytest

from contracts.agent_runtime import (
    AgentRuntimeContinuationContext,
    AgentRuntimeRequest,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeContext,
    RuntimeMessage,
    RuntimeTurn,
)
from agent.dual_path.runtime_factory import DualPathRequestFactory
from agent.dual_path.tool_adapters import ModelAttemptSettlement
from agent.dual_path.usage import TokenCharge


def _request(**updates) -> AgentRuntimeRequest:
    now = datetime.now(UTC)
    payload = {
            "contract_version": "1.5",
            "request_id": f"factory-{uuid4().hex}",
            "run_id": str(uuid4()),
            "mode": "main",
            "user": {"id": str(uuid4()), "role": "student"},
            "conversation": {
                "id": str(uuid4()),
                "subject": "math",
                "education_stage": "high",
            },
            "message": {
                "id": str(uuid4()),
                "sequence_number": 1,
                "content": "计算 2+3",
            },
            "context_policy": {
                "before_sequence": 1,
                "history_turn_limit": 5,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "locale": "zh-CN",
            "deadline_at": (now + timedelta(minutes=2)).isoformat(),
            "execution_selection": "dual_path",
            "answer_mode": "deep",
        }
    payload.update(updates)
    return AgentRuntimeRequest.model_validate(payload)


@pytest.mark.asyncio
async def test_request_session_owns_context_preparation_task_until_exit():
    request = _request()
    holder: dict[str, DualPathRequestFactory] = {}
    observed: list[asyncio.Task[object] | None] = []

    async def load_context(_request: AgentRuntimeRequest) -> RuntimeContext:
        task = asyncio.current_task()
        session = holder["factory"].session_for(request.run_id, request)
        observed.append(task)
        assert session.current_task_is_owned is True
        return RuntimeContext(main=MainRuntimeContext(history=()))

    async def run_domain(_session, _prepared, _on_step):
        return object()

    factory = DualPathRequestFactory(
        context_loader=load_context,
        runner=run_domain,
        enabled=True,
        bind_authorized=lambda session, _prepared: session.bind_run_objects(
            binding=object(), release_revoker=lambda: None
        ),
    )
    holder["factory"] = factory
    session = factory.begin(request)

    prepared = await session.prepare_context()
    assert observed == [asyncio.current_task()]
    assert session.current_task_is_owned is False
    session.bind_authorized_context(prepared)
    await session.run(on_step=lambda _step: None)
    report = await session.aclose("completed", timeout_seconds=0.1)

    assert report.complete is True
    with pytest.raises(RuntimeError, match="dual_path_binding_mismatch"):
        factory.session_for(request.run_id)


@pytest.mark.asyncio
async def test_request_close_owns_resources_continues_after_failure_and_isolates_runs():
    events: list[str] = []

    class Closeable:
        def __init__(self, name: str, *, fail_once: bool = False) -> None:
            self.name = name
            self.fail_once = fail_once
            self.calls = 0

        async def aclose(self) -> None:
            self.calls += 1
            events.append(self.name)
            if self.fail_once:
                self.fail_once = False
                raise RuntimeError("controlled-close-failure")

    resources: dict[str, Closeable] = {}

    def bind(session, _prepared):
        prefix = str(session.run_id)[-1]
        executor = Closeable(f"executor-{prefix}", fail_once=prefix == "1")
        client = Closeable(f"client-{prefix}")
        resources[prefix] = executor
        clients = SimpleNamespace(clients={"solver": client})
        session.bind_run_objects(
            binding=object(),
            release_revoker=lambda: None,
            runtime_objects=SimpleNamespace(executor=executor, clients=clients),
        )

    async def load(_request):
        return RuntimeContext(main=MainRuntimeContext(history=()))

    async def run(_session, _prepared, _on_step):
        return object()

    factory = DualPathRequestFactory(
        context_loader=load, runner=run, enabled=True, bind_authorized=bind
    )
    session_a = factory.begin(_request(run_id="00000000-0000-4000-8000-000000000001"))
    session_b = factory.begin(_request(run_id="00000000-0000-4000-8000-000000000002"))
    for session in (session_a, session_b):
        prepared = await session.prepare_context()
        session.bind_authorized_context(prepared)
        await session.run(on_step=lambda _step: None)

    first = await session_a.aclose("completed", 0.2)
    assert first.complete is False
    assert session_b.state.value != "closed"
    assert resources["1"].calls == 1
    assert "client-1" in events

    second = await session_a.aclose("completed", 0.2)
    assert second.complete is True
    assert resources["1"].calls == 2
    assert resources["2"].calls == 0
    assert (await session_b.aclose("completed", 0.2)).complete


@pytest.mark.asyncio
async def test_request_close_timeout_keeps_swallowing_close_task_registered_until_exit():
    entered = asyncio.Event()
    release = asyncio.Event()
    asyncio.get_running_loop().call_later(5.0, release.set)
    resource_calls: list[str] = []

    class SwallowingClose:
        async def aclose(self) -> None:
            resource_calls.append("entered")
            entered.set()
            try:
                await release.wait()
            except asyncio.CancelledError:
                await release.wait()
            resource_calls.append("exited")

    resource = SwallowingClose()

    async def load(_request):
        return RuntimeContext(main=MainRuntimeContext(history=()))

    async def run(_session, _prepared, _on_step):
        return object()

    def bind(session, _prepared):
        session.bind_run_objects(
            binding=object(),
            release_revoker=lambda: None,
            runtime_objects=SimpleNamespace(executor=resource, clients=None),
        )

    factory = DualPathRequestFactory(
        context_loader=load, runner=run, enabled=True, bind_authorized=bind
    )
    session = factory.begin(_request())
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)
    await session.run(on_step=lambda _step: None)

    report = await session.aclose("completed", 0.01)
    assert entered.is_set()
    assert report.complete is False
    assert report.timed_out is True
    assert report.active_owned_tasks == 1
    factory_report = await factory.close(timeout_seconds=0.01)
    assert factory_report.complete is False
    assert factory_report.active_sessions == 1

    release.set()
    for _ in range(20):
        if resource_calls[-1:] == ["exited"]:
            break
        await asyncio.sleep(0)
    assert resource_calls == ["entered", "exited"]
    assert (await session.aclose("completed", 0.1)).complete is True
    assert (await factory.close(timeout_seconds=0.1)).complete is True


@pytest.mark.asyncio
async def test_factory_and_lifecycle_wait_for_real_loop_owned_task_before_shared_close():
    """A real AgentLoop child keeps request/factory incomplete and blocks shared close."""
    from tests.test_dual_path_agent_loop import (
        _harness as loop_harness,
        _loop as build_loop,
        _stubborn_dependency,
    )
    from agent.dual_path.budget import RunBudgetError
    from services.runtime_dependencies import RuntimeDependencyLifecycle

    entered = asyncio.Event()
    release = asyncio.Event()
    asyncio.get_running_loop().call_later(5.0, release.set)
    cancelled = asyncio.Event()
    resumed: list[str] = []
    captured: dict[str, Any] = {}

    async def load(_request):
        return RuntimeContext(main=MainRuntimeContext(history=()))

    async def run(session, _prepared, _on_step):
        loop = captured["loop"]
        return await asyncio.wait_for(loop.run(), timeout=3.0)

    def bind(session, _prepared):
        harness = loop_harness(
            budget=session.budget,
            run_id=session.run_id,
        )
        harness.executor.snapshot_loaded_skills = _stubborn_dependency(
            entered, release, resumed, cancelled, give_up_after=20.0
        )
        loop = build_loop(harness, mode="deep")
        captured.update(harness=harness, loop=loop, session=session)
        session.bind_run_objects(
            binding=object(),
            release_revoker=lambda: None,
            runtime_objects=SimpleNamespace(executor=harness.executor, clients=None),
        )
        session.register_owned_resource("agent_loop", loop)

    factory = DualPathRequestFactory(
        context_loader=load,
        runner=run,
        enabled=True,
        bind_authorized=bind,
        max_runtime_seconds=0.2,
    )
    session = factory.begin(_request())
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)
    with pytest.raises(RunBudgetError) as run_error:
        await session.run(on_step=lambda _step: None)
    assert run_error.value.code == "deadline_reached"
    assert entered.is_set()
    loop = captured["loop"]
    assert loop.active_owned_tasks == 1

    class SharedResources:
        def __init__(self):
            self.close_calls = 0

        async def close(self):
            self.close_calls += 1

    shared = SharedResources()

    class LifecycleDependencies:
        def __init__(self):
            self.dual_path = SimpleNamespace(request_factory=factory)

        async def close(self, *, timeout_seconds):
            await shared.close()
            from services.runtime_executor import SharedResourceCloseReport
            return SharedResourceCloseReport(True, 1, 1)

    lifecycle = RuntimeDependencyLifecycle(
        dependencies=LifecycleDependencies(),  # type: ignore[arg-type]
        health=SimpleNamespace(),
        stream_service=SimpleNamespace(),
    )

    request_report = await session.aclose("runtime_error", 0.05)
    assert loop.active_owned_tasks == 1
    assert request_report.complete is False
    factory_report = await factory.close(timeout_seconds=0.05)
    assert factory_report.complete is False
    assert factory_report.active_sessions == 1
    lifecycle_report = await lifecycle.close()
    assert lifecycle_report.complete is False
    assert lifecycle_report.shared_resources_closed is False
    assert shared.close_calls == 0

    release.set()
    for _ in range(100):
        if loop.active_owned_tasks == 0:
            break
        await asyncio.sleep(0.01)
    assert loop.active_owned_tasks == 0
    assert resumed == ["released"]
    final_report = await lifecycle.close()
    assert final_report.complete is True
    assert final_report.shared_resources_closed is True
    assert shared.close_calls == 1


def test_effective_question_keeps_current_prompt_without_requiring_it_from_history():
    from agent.dual_path.runtime_factory import _effective_question

    request = _request()
    vision = SimpleNamespace(
        status="sufficient",
        model_dump_json=lambda **_kwargs: '{"status":"sufficient","observation":"shape"}',
    )
    question, required = _effective_question(request, vision)
    assert request.message.content in question
    assert '"observation":"shape"' in question
    assert required == ()


def test_prepared_context_safe_repr_hides_question_fingerprint_and_history(caplog):
    import logging
    import warnings

    from agent.dual_path.runtime_factory import PreparedDualPathContext

    canary = "SENSITIVE_PREPARED_PROMPT_CANARY"
    prepared = PreparedDualPathContext(
        run_id=uuid4(),
        request_fingerprint=(canary,),
        main_context=MainRuntimeContext(history=()),
        personalization_enabled=False,
        _owner_nonce=object(),
    )
    assert canary not in repr(prepared)
    assert canary not in str(prepared)
    assert canary not in str(RuntimeError(prepared))
    assert canary not in str(SimpleNamespace(prepared=prepared))
    with caplog.at_level(logging.WARNING):
        logging.getLogger("task16.safe-display").warning("prepared=%r", prepared)
    with warnings.catch_warnings(record=True) as captured:
        warnings.simplefilter("always")
        warnings.warn(prepared)
    displayed = "\n".join((caplog.text, *(str(item.message) for item in captured)))
    assert canary not in displayed
    assert prepared.personalization_enabled is False


def test_request_session_converts_settled_tool_fact_without_recharging():
    request = _request()
    async def load_context(_request):
        return RuntimeContext(main=MainRuntimeContext(history=()))

    async def run_domain(_session, _prepared, _on_step):
        return object()

    factory = DualPathRequestFactory(
        context_loader=load_context, runner=run_domain, enabled=True
    )
    session = factory.begin(request)
    charge = TokenCharge(
        charged_tokens=37,
        source="conservative",
        anomalies=("usage_inclusion_unknown",),
    )
    fact = ModelAttemptSettlement(
        operation="memory_embedding",
        outcome="completed",
        charge=charge,
        attempt_number=1,
        duration_seconds=0.01,
    )

    session.record_settled_tool_attempt(fact)

    assert len(session.call_records) == 1
    record = session.call_records[0]
    assert record.role == "memory_embedding"
    assert record.charge is charge
    assert record.usage_diagnostics == charge.anomalies
    assert session.budget.snapshot().model_requests_started == 0


@pytest.mark.asyncio
async def test_production_assembly_runs_deep_through_real_domain_controller():
    """正式装配用共享假 SDK 跑真实 AgentLoop、核查器与领域释放。"""
    from tests.test_dual_path_revision_controller import (
        _approved_response,
        _candidate_payload,
        _json,
        _response,
    )
    from tests.test_dual_path_runtime_adapters import _base_snapshot
    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly

    class FakeCompletions:
        def __init__(self, sdk):
            self.sdk = sdk

        async def create(self, **kwargs):
            self.sdk.requests.append(kwargs)
            if len(self.sdk.requests) == 1:
                return _response(content=_json(_candidate_payload()))
            return _approved_response()

    class SharedSdk:
        def __init__(self):
            self.requests = []
            self.chat = SimpleNamespace(completions=FakeCompletions(self))

        def with_options(self, **_options):
            return self

    class ContextRepository:
        async def load(self, _request):
            return RuntimeContext(main=MainRuntimeContext(history=()))

    sdk = SharedSdk()
    assembly = RuntimeDualPathAssembly(
        enabled=True,
        snapshot=_base_snapshot(),
        sdk_client=sdk,
        context_repository=ContextRepository(),
        database_pool=object(),
        embedding_service=None,
        memory_embedding_timeout_seconds=2.0,
        vision_service=None,
        runtime_settings=SimpleNamespace(
            vision_prompt_version="vision-prompt.1",
            vision_schema_version="vision-schema.1",
        ),
    )
    factory = assembly.build_factory()
    request = _request()
    session = factory.begin(request)
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)

    observed_steps = []
    result = await session.run(on_step=observed_steps.append)
    assert type(result).__name__ == "ControllerRelease"
    assert len(sdk.requests) == 2
    assert [record.role for record in session.call_records] == ["solver", "checker"]
    snapshot = session.budget.snapshot()
    assert snapshot.model_requests_started == 2
    assert snapshot.in_flight_tokens == 0
    assert all(record.charge is not None for record in session.call_records)
    assert [
        (step.role, step.stage, step.status) for step in observed_steps
    ] == [
        ("solver", "generating_candidate", "started"),
        ("solver", "generating_candidate", "succeeded"),
        ("checker", "checking", "started"),
        ("checker", "checking", "succeeded"),
    ]

    report = await session.aclose("completed", timeout_seconds=0.2)
    assert report.complete is True
    factory_report = await factory.close(timeout_seconds=0.2)
    assert factory_report.complete is True


@pytest.mark.asyncio
async def test_production_assembly_wires_configured_observe_image_adapters():
    """A valid internal API base wires the real access/download/vision/estimate adapters."""
    import httpx
    from pydantic import SecretStr

    from tests.test_dual_path_runtime_adapters import _base_snapshot
    from agent.dual_path.image_observation import (
        ConservativeImageTokenEstimator,
        HttpImageAccessProvider,
        VisionLoaderDownloader,
    )
    from agent.dual_path.model_config import RunModelConfigSnapshot
    from agent.dual_path.model_transport import VisionModelBridge
    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly

    class SharedSdk:
        def with_options(self, **_options):
            return self

        chat = SimpleNamespace(completions=object())

    class ContextRepository:
        async def load(self, _request):
            return RuntimeContext(main=MainRuntimeContext(history=()))

    base = _base_snapshot()
    vision_settings = replace(
        base.settings_for("solver"),
        role="vision",
        mode="chat",
        thinking_enabled=False,
        reasoning_effort=None,
        response_format_json=True,
    )
    snapshot = RunModelConfigSnapshot(
        enabled=True,
        _roles={**base.roles, "vision": vision_settings},
        _policies=base._policies,
        _versions=base.versions,
    )
    client = httpx.AsyncClient(
        transport=httpx.MockTransport(
            lambda request: httpx.Response(503, request=request)
        ),
        trust_env=False,
        follow_redirects=False,
    )
    settings = SimpleNamespace(
        vision_prompt_version="vision-prompt.1",
        vision_schema_version="vision-schema.1",
        internal_api_base_url="http://127.0.0.1:18080",
        shared_secret=SecretStr("test-internal-only-secret"),
    )
    assembly = RuntimeDualPathAssembly(
        enabled=True,
        snapshot=snapshot,
        sdk_client=SharedSdk(),
        context_repository=ContextRepository(),
        database_pool=object(),
        embedding_service=None,
        memory_embedding_timeout_seconds=2.0,
        vision_service=None,
        vision_loader=object(),
        image_access_http_client=client,
        runtime_settings=settings,
    )
    factory = assembly.build_factory()
    session = factory.begin(_request())
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)
    dependencies = session.runtime_objects.executor._dependencies
    assert type(dependencies.image_access_provider) is HttpImageAccessProvider
    assert dependencies.image_access_provider.base_url == "http://127.0.0.1:18080"
    assert type(dependencies.image_downloader) is VisionLoaderDownloader
    assert type(dependencies.image_vision_dependency) is VisionModelBridge
    assert type(dependencies.image_token_estimator) is ConservativeImageTokenEstimator
    report = await session.aclose("runtime_error", timeout_seconds=0.2)
    assert report.complete is True
    await factory.close(timeout_seconds=0.2)
    await client.aclose()


@pytest.mark.parametrize("clarification", [False, True], ids=["ordinary", "clarification_continuation"])
@pytest.mark.asyncio
async def test_production_session_executes_observe_image_with_trusted_directory_and_real_metering(clarification):
    """正式工厂、请求会话和真实执行器共同执行受限图片观察。"""
    import asyncio
    import json
    import uuid
    from types import SimpleNamespace

    import httpx
    from agent.dual_path.image_observation import OBSERVATION_PROMPT_VERSION
    from agent.dual_path.model_config import RunModelConfigSnapshot, frozen_capability
    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
    from agent.dual_path.types import ToolCallIntent
    from services.dual_path_runtime_bridge import StepRecorder
    from services.runtime_context_repository import MainRuntimeContext, RuntimeContext
    from services.vision_analysis_service import VisionAnalysisService
    from services.vision_image_loader import LoadedVisionImage
    from tests.test_dual_path_runtime_adapters import _base_snapshot
    from tests.test_vision_analysis_service import (
        CONTENT_ONE,
        CONTENT_TWO,
        CONTENT_THREE,
        IMAGE_ID_ONE,
        IMAGE_ID_TWO,
        IMAGE_ID_THREE,
        analysis_json,
        clarification_context,
        image_payload,
        request_payload,
        settings as vision_runtime_settings,
    )

    image_id = IMAGE_ID_ONE
    image_bytes_by_id = {
        IMAGE_ID_ONE: CONTENT_ONE,
        IMAGE_ID_TWO: CONTENT_TWO,
        IMAGE_ID_THREE: CONTENT_THREE,
    }
    source_images = (
        image_payload(1, IMAGE_ID_ONE, CONTENT_ONE),
        image_payload(2, IMAGE_ID_TWO, CONTENT_TWO),
    )
    payload = request_payload(
        images=list(source_images),
        question=(
            "题干最后一行写的是求角 ABC 的度数。"
            if clarification
            else "如图，求 x 的度数。"
        ),
        clarification=(
            clarification_context((IMAGE_ID_ONE, IMAGE_ID_TWO))
            if clarification
            else None
        ),
    )
    if clarification:
        payload["request_id"] = "clarification-observe-request"
        payload["run_id"] = str(uuid4())
        payload["message"] = {
            "id": str(uuid4()),
            "sequence_number": 8,
            "content": "题干最后一行写的是求角 ABC 的度数。",
        }
        payload["context_policy"]["before_sequence"] = 8
    payload["execution_selection"] = "dual_path"
    payload["answer_mode"] = "deep"
    request = AgentRuntimeRequest.model_validate(payload)
    if clarification:
        assert request.clarification_context is not None
        assert request.message is not None
        assert request.clarification_context.source_message_id != str(request.message.id)

    runtime_settings = vision_runtime_settings(
        vision_model="deepseek-flash",
        internal_api_base_url="http://127.0.0.1:18080",
        vision_model_timeout_seconds=5.0,
    )
    base = _base_snapshot()
    vision_capability = frozen_capability(runtime_settings.vision_model, "chat")
    assert vision_capability is not None
    vision_role = replace(
        base.settings_for("solver"),
        role="vision",
        model=runtime_settings.vision_model,
        mode="chat",
        thinking_enabled=False,
        reasoning_effort=None,
        response_format_json=True,
        capability=vision_capability,
    )
    snapshot = RunModelConfigSnapshot(
        enabled=True,
        _roles={**base.roles, "vision": vision_role},
        _policies=base._policies,
        _versions=base.versions,
    )

    class ContextRepository:
        async def load(self, _request):
            if not clarification:
                return RuntimeContext(main=MainRuntimeContext(history=()))
            from services.runtime_context_repository import RuntimeMessage, RuntimeTurn

            source = request.clarification_context
            assert source is not None
            return RuntimeContext(
                main=MainRuntimeContext(
                    history=(
                        RuntimeTurn(
                            user_message=RuntimeMessage(
                                id=uuid.UUID(source.source_message_id),
                                sequence_number=1,
                                role="user",
                                content=source.source_question_content,
                                status="completed",
                                created_at=datetime.now(UTC),
                            ),
                            assistant_message=RuntimeMessage(
                                id=uuid.UUID(source.id),
                                sequence_number=2,
                                role="assistant",
                                content=source.clarification_question,
                                status="completed",
                                created_at=datetime.now(UTC),
                            ),
                        ),
                    )
                )
            )

    class LeafImageLoader:
        def __init__(self):
            self.calls = []

        async def load(self, descriptors):
            batch = tuple(descriptors)
            self.calls.append(batch)
            return tuple(
                LoadedVisionImage(
                    id=item.id,
                    ordinal=item.ordinal,
                    mime_type=item.mime_type,
                    width=item.width,
                    height=item.height,
                    content=image_bytes_by_id[item.id],
                )
                for item in batch
            )

    loader = LeafImageLoader()
    model_requests = []
    initial_analysis_queue = [
        analysis_json(image_ids=(IMAGE_ID_ONE, IMAGE_ID_TWO)),
        analysis_json(image_ids=(IMAGE_ID_THREE,)),
        analysis_json(image_ids=(IMAGE_ID_ONE, IMAGE_ID_TWO)),
    ]

    class FakeCompletions:
        async def create(self, **kwargs):
            model_requests.append(kwargs)
            system_text = kwargs["messages"][0]["content"]
            if "图片细节观察助手" in system_text:
                content = json.dumps(
                    {
                        "images": [
                            {
                                "image_id": image_id,
                                "explicit_marks": ["AB 与 CD 上有平行标记"],
                                "inferences": [],
                                "uncertainties": [],
                            }
                        ]
                    },
                    ensure_ascii=False,
                )
            else:
                content = initial_analysis_queue.pop(0)
            return SimpleNamespace(
                choices=[
                    SimpleNamespace(
                        message=SimpleNamespace(
                            content=content, tool_calls=None, refusal=None
                        ),
                        finish_reason="stop",
                    )
                ],
                usage=SimpleNamespace(
                    prompt_tokens=32,
                    completion_tokens=24,
                    total_tokens=56,
                    completion_tokens_details=None,
                ),
            )

    class SharedSdk:
        def __init__(self):
            self.chat = SimpleNamespace(completions=FakeCompletions())

        def with_options(self, **_options):
            return self

    access_payloads = []
    image_metadata = {
        item["id"]: item
        for item in (
            *source_images,
            image_payload(1, IMAGE_ID_THREE, CONTENT_THREE),
        )
    }

    def access_handler(http_request):
        body = json.loads(http_request.content)
        access_payloads.append(body)
        if (
            body["user_id"] != str(request.user.id)
            or body["conversation_id"] != str(request.conversation.id)
            or body["run_id"] != str(request.run_id)
            or body["request_id"] != request.request_id
            or body["message_id"] != str(request.message.id)
        ):
            return httpx.Response(
                403,
                json={"code": "image_access_denied"},
                request=http_request,
            )
        grants = []
        for selected_id in body["image_ids"]:
            metadata = image_metadata[selected_id]
            grants.append(
                {
                    "image_id": selected_id,
                    "ordinal": metadata["ordinal"],
                    "state": "accessible",
                    "sha256": metadata["sha256"],
                    "mime_type": metadata["mime_type"],
                    "size_bytes": metadata["size_bytes"],
                    "width": metadata["width"],
                    "height": metadata["height"],
                    "fetch_url": (
                        f"https://objects.test/signed/{selected_id}.png?sig=test"
                        if body["renew"]
                        else None
                    ),
                    "url_expires_at": (
                        "2099-01-01T00:00:00Z" if body["renew"] else None
                    ),
                }
            )
        payload_bytes = json.dumps(
            {
                "observed_at": "2026-10-14T12:00:00Z",
                "images": grants,
            },
            ensure_ascii=False,
        ).encode("utf-8")
        return httpx.Response(
            200,
            stream=httpx.ByteStream(payload_bytes),
            headers={"Content-Type": "application/json"},
            request=http_request,
        )

    access_client = httpx.AsyncClient(
        transport=httpx.MockTransport(access_handler),
        trust_env=False,
        follow_redirects=False,
    )
    vision_service = VisionAnalysisService(
        settings=runtime_settings,
        loader=loader,  # type: ignore[arg-type]
        client=SimpleNamespace(),  # only the per-request measured client is used
    )
    assembly = RuntimeDualPathAssembly(
        enabled=True,
        snapshot=snapshot,
        sdk_client=SharedSdk(),
        context_repository=ContextRepository(),
        database_pool=object(),
        embedding_service=None,
        memory_embedding_timeout_seconds=2.0,
        vision_service=vision_service,
        vision_loader=loader,
        image_access_http_client=access_client,
        runtime_settings=runtime_settings,
    )
    factory = assembly.build_factory()
    session = factory.begin(request)
    actions = []
    # Capture the real executor's action fact; the production StepRecorder below
    # performs the same closed tool-name-to-stage mapping used by the bridge.
    session.observe_tool_action = actions.append  # type: ignore[method-assign]
    initial_result = await asyncio.wait_for(session.analyze_initial_images(), 10)
    assert initial_result.analysis.status == "sufficient"
    baseline = session.budget.snapshot()
    assert baseline.model_requests_started == 1
    assert baseline.in_flight_tokens == 0
    assert len(session.call_records) == 1
    prepared = await session.prepare_context(vision=initial_result)
    session.bind_authorized_context(prepared)

    executor = session.runtime_objects.executor
    directory = executor._context.images
    if directory is not None:
        assert directory.user_id == request.user.id
        assert directory.conversation_id == request.conversation.id
        assert directory.run_id == request.run_id
        assert directory.request_id == request.request_id
        assert tuple(str(item.image_id) for item in directory.images) == (
            IMAGE_ID_ONE,
            IMAGE_ID_TWO,
        )
        assert tuple(item.ordinal for item in directory.images) == (1, 2)
        assert tuple(
            (
                str(reference.image_id),
                reference.ordinal,
                reference.mime_type,
                reference.size_bytes,
                reference.width,
                reference.height,
                reference.sha256,
            )
            for reference in directory.images
        ) == tuple(
            (
                image.id,
                image.ordinal,
                image.mime_type,
                image.size_bytes,
                image.width,
                image.height,
                image.sha256,
            )
            for image in request.images
        )
    assert executor._dependencies.image_access_provider is not None
    assert executor._dependencies.image_downloader is not None
    assert executor._dependencies.image_vision_dependency is not None
    assert executor._dependencies.image_token_estimator is not None
    from agent.dual_path.image_observation import vision_dependency_precheck
    assert vision_dependency_precheck(executor._dependencies.image_vision_dependency) is None
    if directory is not None:
        assert executor._observation_input_tokens(
            parsed=executor._parse_arguments(
                "observe_image", {"image_ids": [image_id], "target": "检查图中的平行标记"}
            ),
            selected=directory.images,
        ) is not None

    observation = await executor.execute(
        ToolCallIntent(
            tool_name="observe_image",
            arguments={"image_ids": [image_id], "target": "确认图中的平行标记"},
        ),
        purpose="work",
    )
    after = session.budget.snapshot()
    assert access_payloads, "图片观察必须到达访问复核接口"
    assert all(
        body["message_id"] == str(request.message.id)
        for body in access_payloads
    ), "访问复核必须使用当前运行的 UserMessage.ID"
    assert observation.status == "ok", (
        observation,
        len(access_payloads),
        len(loader.calls),
        len(model_requests),
        len(session.call_records),
    )
    assert directory is not None
    assert directory.source_message == request.message.id
    if clarification:
        assert request.clarification_context.source_message_id != str(
            directory.source_message
        )
        assert request.clarification_context.source_question_content in prepared.main_context.history[0].user_message.content
        assert request.clarification_context.clarification_question == prepared.main_context.history[0].assistant_message.content
    assert observation.evidence_id is not None
    assert after.tool_calls_started - baseline.tool_calls_started == 1
    assert after.model_requests_started - baseline.model_requests_started == 1
    assert after.in_flight_tokens == 0
    assert after.model_requests_reserved == 0
    assert after.tool_calls_reserved == 0
    assert len(access_payloads) == 3
    assert all(
        item["user_id"] == str(request.user.id)
        and item["conversation_id"] == str(request.conversation.id)
        and item["run_id"] == str(request.run_id)
        and item["request_id"] == request.request_id
        and item["message_id"] == str(request.message.id)
        and item["image_ids"] == [image_id]
        for item in access_payloads
    )
    assert len(loader.calls) == 2  # one initial read and one detail download
    assert len(model_requests) == 2
    observation_request = model_requests[1]
    assert observation_request["messages"][0]["content"].find(
        OBSERVATION_PROMPT_VERSION
    ) >= 0

    records = session.call_records
    assert len(records) == 2
    initial_record, observation_record = records
    assert initial_record.prompt_version == runtime_settings.vision_prompt_version
    assert initial_record.schema_version == runtime_settings.vision_schema_version
    assert observation_record.prompt_version == OBSERVATION_PROMPT_VERSION
    assert observation_record.schema_version is None
    assert observation_record.charge is not None
    assert after.charged_tokens - baseline.charged_tokens == (
        observation_record.charge.charged_tokens
    )
    assert initial_record.charge is not None
    assert baseline.charged_tokens == initial_record.charge.charged_tokens

    evidence = await executor.read_evidence(observation.evidence_id)
    assert evidence.tool_name == "observe_image"
    assert evidence.sources[0].identifier == image_id
    assert "AB 与 CD 上有平行标记" in evidence.excerpt
    assert len(actions) == 1
    step = StepRecorder().record_action(actions[0])
    assert step is not None
    assert (step.role, step.stage, step.action, step.status) == (
        "solver", "observing_image", "call_tool", "succeeded"
    )
    assert step.evidence_refs == (observation.evidence_id,)

    # Unknown and another run's image are rejected before access, download or model.
    foreign_payload = request_payload(
        images=[image_payload(1, IMAGE_ID_THREE, CONTENT_THREE)]
    )
    foreign_payload.update(
        request_id="foreign-image-request",
        run_id="aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
        user={"id": "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "role": "student"},
        conversation={
            "id": "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
            "subject": "physics",
            "education_stage": "high",
        },
        message={
            "id": "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
            "sequence_number": 7,
            "content": "看这张图",
        },
        execution_selection="dual_path",
        answer_mode="deep",
    )
    foreign_request = AgentRuntimeRequest.model_validate(foreign_payload)
    foreign_session = factory.begin(foreign_request)
    foreign_initial = await foreign_session.analyze_initial_images()
    foreign_prepared = await foreign_session.prepare_context(vision=foreign_initial)
    foreign_session.bind_authorized_context(foreign_prepared)
    assert tuple(
        str(item.image_id)
        for item in foreign_session.runtime_objects.executor._context.images.images
    ) == (IMAGE_ID_THREE,)
    before_denials = session.budget.snapshot()
    access_count_before = len(access_payloads)
    model_count_before = len(model_requests)
    loader_count_before = len(loader.calls)
    for denied_id in (
        "77777777-7777-4777-8777-777777777777",
        IMAGE_ID_THREE,
    ):
        denied = await executor.execute(
            ToolCallIntent(
                tool_name="observe_image",
                arguments={"image_ids": [denied_id], "target": "检查细节"},
            ),
            purpose="work",
        )
        assert denied.status == "error" and denied.code == "tool_access_denied"
    assert len(access_payloads) == access_count_before
    assert len(model_requests) == model_count_before
    assert len(loader.calls) == loader_count_before
    after_denials = session.budget.snapshot()
    assert after_denials.tool_calls_started == before_denials.tool_calls_started
    assert after_denials.model_requests_started == before_denials.model_requests_started
    assert after_denials.tool_calls_reserved == before_denials.tool_calls_reserved
    assert after_denials.model_requests_reserved == before_denials.model_requests_reserved
    assert after_denials.in_flight_tokens == before_denials.in_flight_tokens

    # Missing internal API configuration preserves the image directory but disables
    # the operation before any request forwarding or budget reservation.
    no_config_settings = vision_runtime_settings(
        vision_model="deepseek-flash",
        internal_api_base_url=None,
        vision_model_timeout_seconds=5.0,
    )
    no_config_service = VisionAnalysisService(
        settings=no_config_settings,
        loader=loader,  # type: ignore[arg-type]
        client=SimpleNamespace(),
    )
    no_config_assembly = RuntimeDualPathAssembly(
        enabled=True,
        snapshot=snapshot,
        sdk_client=SharedSdk(),
        context_repository=ContextRepository(),
        database_pool=object(),
        embedding_service=None,
        memory_embedding_timeout_seconds=2.0,
        vision_service=no_config_service,
        vision_loader=loader,
        image_access_http_client=None,
        runtime_settings=no_config_settings,
    )
    no_config_factory = no_config_assembly.build_factory()
    no_config_session = no_config_factory.begin(request)
    no_config_initial = await no_config_session.analyze_initial_images()
    no_config_prepared = await no_config_session.prepare_context(
        vision=no_config_initial
    )
    no_config_session.bind_authorized_context(no_config_prepared)
    assert no_config_session.runtime_objects.executor._context.images is not None
    assert tuple(
        str(item.image_id)
        for item in no_config_session.runtime_objects.executor._context.images.images
    ) == (IMAGE_ID_ONE, IMAGE_ID_TWO)
    no_config_before = no_config_session.budget.snapshot()
    access_count_before = len(access_payloads)
    unavailable = await no_config_session.runtime_objects.executor.execute(
        ToolCallIntent(
            tool_name="observe_image",
            arguments={"image_ids": [image_id], "target": "检查细节"},
        ),
        purpose="work",
    )
    assert unavailable.status == "unavailable"
    assert unavailable.code == "tool_dependency_unavailable"
    assert len(access_payloads) == access_count_before
    no_config_after = no_config_session.budget.snapshot()
    assert no_config_after.tool_calls_started == no_config_before.tool_calls_started
    assert no_config_after.model_requests_started == no_config_before.model_requests_started
    assert no_config_after.tool_calls_reserved == no_config_before.tool_calls_reserved
    assert no_config_after.model_requests_reserved == no_config_before.model_requests_reserved
    assert no_config_after.in_flight_tokens == no_config_before.in_flight_tokens

    for active_session, active_factory in (
        (no_config_session, no_config_factory),
        (foreign_session, factory),
        (session, factory),
    ):
        assert (await active_session.aclose("runtime_error", 0.2)).complete
    assert (await no_config_factory.close(timeout_seconds=0.2)).complete
    assert (await factory.close(timeout_seconds=0.2)).complete
    await access_client.aclose()


@pytest.mark.asyncio
async def test_production_assembly_runs_classifier_simple_and_signed_clarification():
    """auto 真实分类后走简化答案；澄清仅用分类记录签发，不生成第二次。"""
    import json

    from tests.test_dual_path_classifier import (
        _clarification_payload,
        _route_payload,
    )
    from tests.test_dual_path_revision_controller import _response
    from tests.test_dual_path_simple_workflow import _candidate_payload
    from tests.test_dual_path_runtime_adapters import _base_snapshot
    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly

    class FakeCompletions:
        def __init__(self, sdk):
            self.sdk = sdk

        async def create(self, **kwargs):
            self.sdk.requests.append(kwargs)
            response = self.sdk.responses.pop(0)
            return _response(content=json.dumps(response, ensure_ascii=False))

    class SharedSdk:
        def __init__(self, responses):
            self.responses = list(responses)
            self.requests = []
            self.chat = SimpleNamespace(completions=FakeCompletions(self))

        def with_options(self, **_options):
            return self

    class ContextRepository:
        async def load(self, _request):
            return RuntimeContext(main=MainRuntimeContext(history=()))

    sdk = SharedSdk(
        [
            _route_payload(
                task_type="concept_explanation",
                reason_codes=["standard_concept"],
            ),
            _candidate_payload(content="全等三角形能完全重合。"),
            _clarification_payload(),
        ]
    )
    factory = RuntimeDualPathAssembly(
        enabled=True,
        snapshot=_base_snapshot(),
        sdk_client=sdk,
        context_repository=ContextRepository(),
        database_pool=object(),
        embedding_service=None,
        memory_embedding_timeout_seconds=2.0,
        vision_service=None,
        runtime_settings=SimpleNamespace(
            vision_prompt_version="vision-prompt.1",
            vision_schema_version="vision-schema.1",
        ),
    ).build_factory()

    answer_session = factory.begin(_request(answer_mode="auto"))
    answer_prepared = await answer_session.prepare_context()
    answer_session.bind_authorized_context(answer_prepared)
    answer = await answer_session.run(on_step=lambda _step: None)
    assert type(answer).__name__ == "CheckedCandidateResult"
    assert [record.role for record in answer_session.call_records] == [
        "classifier",
        "simple_generator",
    ]
    assert answer_session.budget.snapshot().model_requests_started == 2
    assert len(sdk.requests) == 2
    assert (await answer_session.aclose("completed", 0.2)).complete

    clarification_session = factory.begin(_request(answer_mode="concise"))
    clarification_prepared = await clarification_session.prepare_context()
    clarification_session.bind_authorized_context(clarification_prepared)
    clarification = await clarification_session.run(on_step=lambda _step: None)
    assert type(clarification).__name__ == "ClarificationResult"
    assert len(clarification.call_records) == 1
    assert clarification_session.call_records == clarification.call_records
    assert clarification_session.budget.snapshot().model_requests_started == 1
    assert len(sdk.requests) == 3
    assert (await clarification_session.aclose("completed", 0.2)).complete
    assert (await factory.close(timeout_seconds=0.2)).complete


@pytest.mark.asyncio
@pytest.mark.parametrize("mode", ["concise", "deep"])
@pytest.mark.parametrize("uses_previous_turn", [True, False])
async def test_production_assembly_passes_previous_turn_to_the_role_that_needs_it(mode, uses_previous_turn):
    import json

    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
    from tests.test_dual_path_classifier import _route_payload
    from tests.test_dual_path_revision_controller import _approved_response, _candidate_payload, _response
    from tests.test_dual_path_runtime_adapters import _base_snapshot
    from tests.test_dual_path_simple_workflow import _candidate_payload as simple_candidate

    now = datetime.now(UTC)
    older = RuntimeTurn(
        RuntimeMessage(uuid4(), 1, "user", "无关历史问题。", "completed", now),
        RuntimeMessage(uuid4(), 2, "assistant", "无关历史回答。", "completed", now),
    )
    previous = RuntimeTurn(
        RuntimeMessage(uuid4(), 3, "user", "正方向向东，合力向西。来源标记：青竹。", "completed", now),
        RuntimeMessage(uuid4(), 4, "assistant", "已记录这一组方向。来源标记：雾塔。", "completed", now),
    )

    class ContextRepository:
        async def load(self, _request):
            return RuntimeContext(main=MainRuntimeContext(history=(older, previous)))

    class SharedSdk:
        def __init__(self, responses):
            self.responses = iter(responses)
            self.requests = []
            self.chat = SimpleNamespace(completions=self)

        def with_options(self, **_options):
            return self

        async def create(self, **kwargs):
            self.requests.append(kwargs["messages"])
            return next(self.responses)

    if mode == "concise":
        responses = [
            _response(content=json.dumps(_route_payload(
                task_type="concept_explanation", reason_codes=["standard_concept"],
            ))),
            _response(content=json.dumps(simple_candidate(content="答题结果。"), ensure_ascii=False)),
        ]
    else:
        responses = [
            _response(content=json.dumps(_candidate_payload(content="答题结果。"), ensure_ascii=False)),
            _approved_response(),
        ]
    sdk = SharedSdk(responses)
    factory = RuntimeDualPathAssembly(
        enabled=True, snapshot=_base_snapshot(), sdk_client=sdk,
        context_repository=ContextRepository(), database_pool=object(), embedding_service=None,
        memory_embedding_timeout_seconds=2.0, vision_service=None, runtime_settings=SimpleNamespace(),
    ).build_factory()
    question = (
        "根据我们上一轮的记录，再判断加速度方向。"
        if uses_previous_turn else "二分法如何用上一轮迭代得到的区间？"
    )
    request = _request(
        answer_mode=mode, message={"id": str(uuid4()), "sequence_number": 5, "content": question},
        context_policy={"before_sequence": 5, "history_turn_limit": 5, "memory_enabled": False},
    )
    session = factory.begin(request)
    try:
        prepared = await session.prepare_context()
        session.bind_authorized_context(prepared)
        await session.run(on_step=lambda _step: None)
        assert [record.role for record in session.call_records] == (
            ["classifier", "simple_generator"] if mode == "concise" else ["solver", "checker"]
        )
        assert previous.user_message.content in [message["content"] for message in sdk.requests[0]]
        downstream = [message["content"] for message in sdk.requests[-1]]
        assert (previous.user_message.content in downstream) is uses_previous_turn
        assert (previous.assistant_message.content in downstream) is uses_previous_turn
        assert older.user_message.content not in downstream
    finally:
        assert (await session.aclose("completed", 1.0)).complete
        assert (await factory.close(timeout_seconds=1.0)).complete


@pytest.mark.asyncio
async def test_production_assembly_delivers_required_continuation_source_to_sdk():
    """必要来源必须穿过正式工厂与 builder 到真实 SDK 消息。"""
    import json

    from tests.test_dual_path_revision_controller import (
        _approved_response,
        _candidate_payload,
        _response,
    )
    from tests.test_dual_path_runtime_adapters import _base_snapshot
    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly

    source_user_id = uuid4()
    clarification_id = uuid4()
    source_turn = RuntimeTurn(
        user_message=RuntimeMessage(
            id=source_user_id,
            sequence_number=1,
            role="user",
            content="原题：证明三角形 ABC 是等腰三角形。",
            status="completed",
            created_at=datetime.now(UTC),
        ),
        assistant_message=RuntimeMessage(
            id=clarification_id,
            sequence_number=2,
            role="assistant",
            content="补问：请说明 AB 与 AC 的关系。原答来源细节标记：依据已知角平分线定理。",
            status="completed",
            created_at=datetime.now(UTC),
        ),
    )

    noise_turns = tuple(
        RuntimeTurn(
            user_message=RuntimeMessage(
                id=uuid4(),
                sequence_number=3 + index * 2,
                role="user",
                content=f"较新的无关长问题 {index}：" + ("无关材料。" * 350),
                status="completed",
                created_at=datetime.now(UTC),
            ),
            assistant_message=RuntimeMessage(
                id=uuid4(),
                sequence_number=4 + index * 2,
                role="assistant",
                content=f"较新的无关长回答 {index}：" + ("无关解释。" * 350),
                status="completed",
                created_at=datetime.now(UTC),
            ),
        )
        for index in range(8)
    )

    class FakeCompletions:
        def __init__(self, sdk):
            self.sdk = sdk

        async def create(self, **kwargs):
            self.sdk.requests.append(kwargs)
            return self.sdk.responses.pop(0)

    class SharedSdk:
        def __init__(self):
            self.requests = []
            self.responses = [
                _response(content=json.dumps(_candidate_payload(), ensure_ascii=False)),
                _approved_response(),
            ]
            self.chat = SimpleNamespace(completions=FakeCompletions(self))

        def with_options(self, **_options):
            return self

    class ContextRepository:
        async def load(self, _request):
            return RuntimeContext(
                main=MainRuntimeContext(history=(source_turn, *noise_turns))
            )

    sdk = SharedSdk()
    factory = RuntimeDualPathAssembly(
        enabled=True,
        snapshot=_base_snapshot(),
        sdk_client=sdk,
        context_repository=ContextRepository(),
        database_pool=object(),
        embedding_service=None,
        memory_embedding_timeout_seconds=2.0,
        vision_service=None,
        runtime_settings=SimpleNamespace(
            vision_prompt_version="vision-prompt.1",
            vision_schema_version="vision-schema.1",
        ),
    ).build_factory()
    continuation = AgentRuntimeContinuationContext(
        source_run_id=str(uuid4()),
        source_message_id=str(source_user_id),
        source_question_content="原题：证明三角形 ABC 是等腰三角形。",
        clarification_question="补问：请说明 AB 与 AC 的关系。",
        answer_content="AB = AC",
        required_message_ids=(str(clarification_id),),
    )
    request = _request(
        answer_mode="deep",
        message={
            "id": str(uuid4()),
            "sequence_number": 3,
            "content": "AB = AC",
        },
        continuation_context=continuation,
    )
    session = factory.begin(request)
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)

    result = await session.run(on_step=lambda _step: None)
    assert type(result).__name__ == "ControllerRelease"
    solver_messages = sdk.requests[0]["messages"]
    solver_text = "\n".join(
        str(message.get("content", "")) for message in solver_messages
    )
    assert "原题：证明三角形 ABC 是等腰三角形。" in solver_text
    assert "补问：请说明 AB 与 AC 的关系。" in solver_text
    assert "原答来源细节标记：依据已知角平分线定理。" in solver_text
    assert "AB = AC" in solver_text
    assert (await session.aclose("completed", 0.2)).complete
    assert (await factory.close(timeout_seconds=0.2)).complete

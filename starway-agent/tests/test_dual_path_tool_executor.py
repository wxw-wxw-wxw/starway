"""双路径任务 3：只读工具执行入口的授权、计量、复用、证据与串行边界。

假只读池只暴露 fetch/fetchrow；假嵌入依赖只按受控失败类报错；真实数学链使用既有
安全实现。所有用例不发网络、不读环境、不写数据库。
"""

import ast
import asyncio
import json
import pathlib
from datetime import datetime, timedelta, timezone
from uuid import UUID, uuid4

import pytest

from agent.dual_path.budget import (
    RunBudget,
    RunBudgetError,
    RunBudgetLimits,
    VerificationReserve,
)
from agent.dual_path.image_observation import (
    ConservativeImageTokenEstimator,
    ImageAccessBatch,
    ImageAccessGrant,
    ImageAccessRequest,
    ImageObservationAccessDenied,
    ImageObservationAccessTimeout,
    ImageObservationDownloadFailed,
    ImageObservationDownloadTimeout,
    ImageObservationUnavailable,
    VisionObservationAttemptTransient,
    VisionObservationAttemptTimeout,
    VisionObservationCapability,
    VisionObservationContractViolation,
    build_observation_prompt_text,
)
from agent.dual_path.skills import (
    LoadedSkill,
    RunSkillState,
    SkillLoadRejected,
    skill_definition,
)
from agent.dual_path.tool_adapters import (
    EmbeddingAttemptTransient,
    ModelAttemptSettlement,
)
from agent.dual_path.tool_executor import (
    ReadOnlyToolExecutor,
    RunBinding,
    ToolDependencies,
    ToolExecutionStats,
    _DeterministicAttemptFailure,
    _KeyRecord,
)
from agent.dual_path.tool_types import (
    MAX_TOOL_EXCERPT_CHARACTERS,
    ToolReadError,
    ToolSource,
    TrustedImageDirectory,
    TrustedImageReference,
    TrustedToolContext,
)
from agent.dual_path.types import ToolCallIntent
from agent.dual_path.usage import ModelTokenEstimate, ReportedModelUsage
from agent.verifiers.base import CalculationVerificationOutcome
from services.token_budget import estimate_text_tokens
from services.vision_image_loader import LoadedVisionImage

import agent.dual_path.tool_executor as tool_executor_module


# ---------------------------------------------------------------------------
# 共同构造
# ---------------------------------------------------------------------------


def _context(**overrides: object) -> TrustedToolContext:
    values: dict[str, object] = {
        "user_id": uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-0100",
        "personalization_enabled": True,
        "memory_search_mode": "auto",
        "subject": "math",
        "education_stage": "junior",
        "excluded_source_ids": (),
        "excluded_ranges": (),
        "authorized_course_ids": frozenset(),
    }
    values.update(overrides)
    return TrustedToolContext(**values)  # type: ignore[arg-type]


def _budget(*, deadline: float = 1000.0, **limit_overrides: int) -> RunBudget:
    limits: dict[str, int] = {
        "max_solver_turns": 12,
        "max_model_requests": 18,
        "max_tool_calls": 20,
        "max_verification_turns": 3,
        "max_total_tokens": 120_000,
    }
    limits.update(limit_overrides)
    return RunBudget(
        deadline=deadline,
        limits=RunBudgetLimits(**limits),  # type: ignore[arg-type]
        monotonic_clock=lambda: 0.0,
    )


def _intent(tool_name: str, arguments: dict[str, object]) -> ToolCallIntent:
    return ToolCallIntent(tool_name=tool_name, arguments=arguments)  # type: ignore[arg-type]


class _ScriptedPool:
    """按调用顺序给出响应的假只读池；只暴露 fetch/fetchrow。"""

    def __init__(
        self,
        script: list[tuple[str, object]],
        *,
        on_fetch: object = None,
    ) -> None:
        self._script = list(script)
        self.calls: list[tuple[str, str, tuple[object, ...]]] = []
        self.on_fetch = on_fetch

    async def _handle(self, method: str, query: str, args: tuple[object, ...]) -> object:
        self.calls.append((method, query, args))
        if callable(self.on_fetch):
            self.on_fetch(len(self.calls))
        if not self._script:
            raise AssertionError("未预期的数据库调用")
        expected, value = self._script.pop(0)
        assert expected == method, f"期望 {expected}，实得 {method}"
        if isinstance(value, Exception):
            raise value
        if callable(value):
            return value()
        return value

    async def fetch(self, query: str, *args: object) -> object:
        return await self._handle("fetch", query, args)

    async def fetchrow(self, query: str, *args: object) -> object:
        return await self._handle("fetchrow", query, args)


class _FakeEmbedding:
    def __init__(
        self,
        *,
        errors: list[Exception | None] | None = None,
        timeout_seconds: float | None = None,
        max_input_tokens: int | None = None,
        delay: float = 0.0,
        on_call: object = None,
    ) -> None:
        self.calls = 0
        self.texts: list[str] = []
        self._errors = list(errors or [])
        self._timeout_seconds = timeout_seconds
        self._max_input_tokens = max_input_tokens
        self._delay = delay
        self._on_call = on_call
        self.release = asyncio.Event()

    @property
    def timeout_seconds(self) -> float | None:
        return self._timeout_seconds

    @property
    def max_input_tokens(self) -> int | None:
        return self._max_input_tokens

    async def embed_query(self, text: str) -> tuple[float, ...]:
        self.calls += 1
        self.texts.append(text)
        if self._delay:
            await asyncio.sleep(self._delay)
        if callable(self._on_call):
            self._on_call()
        if self._errors:
            error = self._errors.pop(0)
            if error is not None:
                raise error
        return tuple(0.1 for _ in range(1024))


class _WaitEmbedding(_FakeEmbedding):
    """第一次调用阻塞在事件上，供串行与取消用例使用。"""

    def __init__(self) -> None:
        super().__init__()
        self.block = True

    async def embed_query(self, text: str) -> tuple[float, ...]:
        self.calls += 1
        self.texts.append(text)
        if self.block:
            await self.release.wait()
        return tuple(0.1 for _ in range(1024))


class _FakeCourseDep:
    def __init__(
        self,
        *,
        uses_query_embedding: bool = False,
        items: tuple[object, ...] = (),
        items_factory: object = None,
        behavior: str = "ok",
        error: Exception | None = None,
    ) -> None:
        self.uses_query_embedding = uses_query_embedding
        self.requests: list[object] = []
        self._items = items
        self._items_factory = items_factory
        self._behavior = behavior
        self._error = error

    async def search(self, request: object, *, embedding: object) -> object:
        from agent.dual_path.tool_types import CourseSearchResponse

        self.requests.append(request)
        if self._behavior == "raise":
            assert self._error is not None
            raise self._error
        if self._behavior == "no_embedding":
            return CourseSearchResponse(items=tuple(self._items))  # type: ignore[arg-type]
        if self._behavior == "swallow_second_call":
            from agent.dual_path.tool_adapters import EmbeddingContractViolation

            assert embedding is not None
            await embedding.embed_query(request.query)  # type: ignore[attr-defined]
            try:
                await embedding.embed_query(request.query)  # type: ignore[attr-defined]
            except EmbeddingContractViolation:
                pass
        elif self._behavior == "embed_then_raise":
            assert embedding is not None
            await embedding.embed_query(request.query)  # type: ignore[attr-defined]
            assert self._error is not None
            raise self._error
        elif embedding is not None:
            await embedding.embed_query(request.query)  # type: ignore[attr-defined]
        items = self._items
        if callable(self._items_factory):
            items = self._items_factory()
        return CourseSearchResponse(items=tuple(items))


class _BlockedPool:
    """fetch/fetchrow 阻塞在事件上的假只读池：记录调用次数，供等待上限用例。"""

    def __init__(self) -> None:
        self.calls = 0
        self.release = asyncio.Event()

    async def fetch(self, query: str, *args: object) -> object:
        self.calls += 1
        await self.release.wait()
        return []

    async def fetchrow(self, query: str, *args: object) -> object:
        self.calls += 1
        await self.release.wait()
        return None


class _BlockedCourseDep:
    """search 阻塞在事件上的假课程依赖：记录转发次数，供等待上限用例。"""

    def __init__(
        self, *, uses_query_embedding: bool = False, embed_first: bool = False
    ) -> None:
        self.uses_query_embedding = uses_query_embedding
        self._embed_first = embed_first
        self.requests = 0
        self.release = asyncio.Event()

    async def search(self, request: object, *, embedding: object) -> object:
        from agent.dual_path.tool_types import CourseSearchResponse

        self.requests += 1
        if self._embed_first and embedding is not None:
            await embedding.embed_query(request.query)  # type: ignore[attr-defined]
        await self.release.wait()
        return CourseSearchResponse(items=())


class _FakeVerifier:
    """只计数与记录表达式、不实际计算的假核对器。"""

    def __init__(self, *, delay: float = 0.0) -> None:
        self.calls = 0
        self.expressions: list[str] = []
        self._delay = delay

    async def verify(self, *, task: object, claimed_expression: str) -> CalculationVerificationOutcome:
        self.calls += 1
        expression = task.expression  # type: ignore[attr-defined]
        self.expressions.append(expression)
        if self._delay:
            await asyncio.sleep(self._delay)
        return CalculationVerificationOutcome(
            matched=True,
            computed_expression=expression,
            applicability_domain="real",
            verified_domain="real",
        )


def _event_row(
    *,
    memory_id: UUID | None = None,
    summary: str = "一次求导练习",
    distance: float = 0.2,
) -> dict[str, object]:
    return {
        "id": memory_id or uuid4(),
        "summary": summary,
        "confidence": None,
        "source_type": "main",
        "source_id": None,
        "conversation_id": None,
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 10, 7, tzinfo=timezone.utc),
        "distance": distance,
    }


def _search_script(
    *, events: list[object] | None = None, summaries: list[object] | None = None
) -> list[tuple[str, object]]:
    return [("fetch", events if events is not None else []), ("fetch", summaries or [])]


def _executor(
    *,
    context: TrustedToolContext | None = None,
    budget: RunBudget | None = None,
    pool: object = None,
    embedding: object = None,
    course: object = None,
    verifier: object = None,
    image_provider: object = None,
    image_downloader: object = None,
    image_vision: object = None,
    image_estimator: object = None,
    skill_state: object = None,
    settlement_observer: object = None,
) -> ReadOnlyToolExecutor:
    return ReadOnlyToolExecutor(
        context=context or _context(),
        budget=budget or _budget(),
        dependencies=ToolDependencies(
            memory_pool=pool,
            embedding_dependency=embedding,
            course_search_dependency=course,
            calculation_verifier=verifier,
            image_access_provider=image_provider,
            image_downloader=image_downloader,
            image_vision_dependency=image_vision,
            image_token_estimator=image_estimator,
            skill_state=skill_state,
        ),
        settlement_observer=settlement_observer,  # type: ignore[arg-type]
    )


async def _wait_until(predicate: object, *, limit: int = 200) -> None:
    for _ in range(limit):
        if predicate():  # type: ignore[operator]
            return
        await asyncio.sleep(0)
    raise AssertionError("等待条件超时")


# ---------------------------------------------------------------------------
# 白名单与严格参数
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_fabricated_tool_names_are_rejected_without_any_forwarding() -> None:
    # model_construct 绕过构造期校验伪造白名单外名字：入口独立重校验先于一切预留与转发。
    budget = _budget()
    embedding = _FakeEmbedding()
    executor = _executor(budget=budget, embedding=embedding)
    intent = ToolCallIntent.model_construct(
        tool_name="delete_everything", arguments={"anything": 1}
    )
    observation = await executor.execute(intent, purpose="work")
    # 零转发断言先于状态码断言：删重校验时必须先因实际转发计数转红。
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert embedding.calls == 0
    assert executor.stats().evidence_count == 0
    assert observation.status == "error"
    assert observation.code == "tool_arguments_invalid"
    assert observation.replayed is False


@pytest.mark.asyncio
async def test_load_skill_without_wiring_is_unavailable_without_forwarding() -> None:
    # 合法 load_skill 但未接线加载状态：预检拒绝，零预留零转发。
    budget = _budget()
    embedding = _FakeEmbedding()
    executor = _executor(budget=budget, embedding=embedding)
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert embedding.calls == 0
    assert executor.stats().evidence_count == 0
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"
    assert observation.replayed is False


def test_unknown_tool_name_cannot_even_be_constructed() -> None:
    from pydantic import ValidationError

    with pytest.raises(ValidationError):
        _intent("delete_everything", {})


@pytest.mark.asyncio
async def test_invalid_arguments_are_rejected_without_forwarding() -> None:
    budget = _budget()
    embedding = _FakeEmbedding()
    executor = _executor(budget=budget, embedding=embedding)
    observation = await executor.execute(
        _intent("memory_search", {"query": "查询", "limit": True}), purpose="work"
    )
    assert budget.snapshot().tool_calls_started == 0
    assert embedding.calls == 0
    assert observation.code == "tool_arguments_invalid"

    empty_batch = await executor.execute(_intent("calculate", {"tasks": []}), purpose="work")
    assert empty_batch.code == "tool_arguments_invalid"


# ---------------------------------------------------------------------------
# 数学（本地、无模型）
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_calculate_success_counts_only_tool_boundary() -> None:
    budget = _budget()
    executor = _executor(budget=budget)
    observation = await executor.execute(
        _intent("calculate", {"tasks": [{"operation": "simplify", "expression": "x**2+2*x+1"}]}),
        purpose="work",
    )
    assert observation.status == "ok"
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    evidence = await executor.read_evidence(observation.evidence_id or "")
    payload = json.loads(evidence.payload_json)
    assert payload["items"][0]["exact_result"] == "x**2 + 2*x + 1"


@pytest.mark.asyncio
async def test_calculate_conditions_land_in_payload() -> None:
    executor = _executor()
    observation = await executor.execute(
        _intent(
            "calculate",
            {
                "tasks": [
                    {
                        "operation": "definite_integral",
                        "expression": "x",
                        "variable": "x",
                        "lower_bound": "0",
                        "upper_bound": "2",
                    }
                ]
            },
        ),
        purpose="work",
    )
    evidence = await executor.read_evidence(observation.evidence_id or "")
    item = json.loads(evidence.payload_json)["items"][0]
    assert item["lower_bound"] == "0"
    assert item["upper_bound"] == "2"
    assert item["exact_result"] == "2"


@pytest.mark.asyncio
async def test_calculate_mismatched_claim_is_valid_observation() -> None:
    executor = _executor()
    observation = await executor.execute(
        _intent(
            "calculate",
            {
                "tasks": [
                    {
                        "operation": "simplify",
                        "expression": "x**2+2*x+1",
                        "claimed_expression": "x+1",
                    }
                ]
            },
        ),
        purpose="work",
    )
    assert observation.status == "ok"
    assert observation.code is None
    evidence = await executor.read_evidence(observation.evidence_id or "")
    assert json.loads(evidence.payload_json)["items"][0]["matched"] is False
    assert "不一致" in (observation.excerpt or "")


@pytest.mark.asyncio
async def test_calculate_failed_item_is_error_and_not_reexecuted() -> None:
    budget = _budget()
    executor = _executor(budget=budget)
    intent = _intent(
        "calculate", {"tasks": [{"operation": "simplify", "expression": "2x +"}]}
    )
    observation = await executor.execute(intent, purpose="work")
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert observation.excerpt is not None
    assert "失败 1 项" in observation.excerpt
    stats_after_first = executor.stats()
    assert stats_after_first.real_attempts == 1
    evidence = await executor.read_evidence(observation.evidence_id or "")
    item = json.loads(evidence.payload_json)["items"][0]
    assert item["succeeded"] is False
    assert "error" not in item

    replay = await executor.execute(intent, purpose="work")
    assert replay.replayed is True
    assert replay.code == "tool_execution_failed"
    assert executor.stats().real_attempts == 1  # 确定性错误不重复执行
    assert budget.snapshot().tool_calls_started == 1


@pytest.mark.asyncio
async def test_calculate_mixed_batch_is_unified_error_result() -> None:
    executor = _executor()
    observation = await executor.execute(
        _intent(
            "calculate",
            {
                "tasks": [
                    {"operation": "simplify", "expression": "x+1"},
                    {"operation": "simplify", "expression": "2x +"},
                ]
            },
        ),
        purpose="work",
    )
    assert observation.status == "error"
    assert observation.excerpt is not None
    assert "成功 1 项，失败 1 项" in observation.excerpt
    evidence = await executor.read_evidence(observation.evidence_id or "")
    payload = json.loads(evidence.payload_json)
    assert payload["failed_items"] == 1
    assert [item["succeeded"] for item in payload["items"]] == [True, False]


@pytest.mark.asyncio
async def test_calculate_scope_failure_allows_a_different_requested_domain() -> None:
    executor = _executor()
    task = {
        "operation": "simplify", "expression": "x/x", "variable": "x",
        "claimed_expression": "1", "requested_domain": "real",
    }
    wide = await executor.execute(_intent("calculate", {"tasks": [task]}), purpose="work")
    assert wide.status == "error"
    assert "scope_unproven" in (wide.excerpt or "")

    restricted = await executor.execute(
        _intent("calculate", {"tasks": [{**task, "requested_domain": "nonzero"}]}),
        purpose="work",
    )
    assert restricted.status == "ok"
    evidence = await executor.read_evidence(restricted.evidence_id or "")
    result = json.loads(evidence.payload_json)["items"][0]
    assert result["matched"] is True
    assert result["verified_domain"] == "nonzero"
    assert executor.stats().real_attempts == 2


@pytest.mark.asyncio
async def test_solver_scope_rejection_does_not_replace_checker_evidence() -> None:
    executor = _executor()
    scope_failure = {
        "operation": "simplify", "expression": "x/x", "variable": "x",
        "claimed_expression": "1", "requested_domain": "real",
    }
    mixed = _intent("calculate", {"tasks": [scope_failure, {"operation": "simplify", "expression": "2+2"}]})
    assert (await executor.execute(mixed, purpose="work")).evidence_id is not None

    single = _intent("calculate", {"tasks": [scope_failure]})
    repeated = await executor.execute(single, purpose="work")
    assert repeated.code == "tool_calculation_scope_repeated"
    assert repeated.evidence_id is None
    assert executor.stats().real_attempts == 1

    verification = await executor.execute(single, purpose="verification")
    assert verification.code == "tool_execution_failed"
    evidence = await executor.read_evidence(verification.evidence_id or "")
    assert json.loads(evidence.payload_json)["items"][0]["succeeded"] is False
    assert executor.stats().real_attempts == 2


@pytest.mark.asyncio
async def test_calculate_timeout_is_deterministic_without_restart() -> None:
    class _SlowVerifier:
        def __init__(self) -> None:
            self.calls = 0

        async def verify(self, *, task: object, claimed_expression: str) -> object:
            self.calls += 1
            await asyncio.sleep(0.3)

    verifier = _SlowVerifier()
    budget = _budget(deadline=0.05)  # 剩余时间短于计算耗时：必须由运行截止时间中断
    executor = _executor(budget=budget, verifier=verifier)
    observation = await executor.execute(
        _intent(
            "calculate",
            {
                "tasks": [
                    {
                        "operation": "simplify",
                        "expression": "x",
                        "claimed_expression": "x",
                    }
                ]
            },
        ),
        purpose="work",
    )
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert "超时" in (observation.excerpt or "")
    assert verifier.calls == 1  # 超时后不自动重启计算
    assert executor.stats().real_attempts == 1


# ---------------------------------------------------------------------------
# 记忆检索：真实服务 + 假只读池
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_memory_search_success_is_metered_and_sourced() -> None:
    user_id = uuid4()
    context = _context(user_id=user_id, subject="math")
    budget = _budget()
    memory_id = uuid4()
    pool = _ScriptedPool(_search_script(events=[_event_row(memory_id=memory_id)]))
    embedding = _FakeEmbedding()
    executor = _executor(context=context, budget=budget, pool=pool, embedding=embedding)

    observation = await executor.execute(
        _intent("memory_search", {"query": "求导方法", "limit": 3}), purpose="work"
    )

    assert observation.status == "ok"
    assert observation.evidence_id is not None
    assert observation.sources[0].identifier == str(memory_id)
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == estimate_text_tokens("求导方法")
    assert snapshot.in_flight_tokens == 0
    # 身份只来自可信上下文：SQL 第一个参数是上下文的 user_id。
    assert pool.calls[0][2][0] == user_id
    assert [call[0] for call in pool.calls] == ["fetch", "fetch"]
    evidence = await executor.read_evidence(observation.evidence_id)
    payload = json.loads(evidence.payload_json)
    assert payload["candidates"][0]["memory_id"] == str(memory_id)
    assert payload["candidates"][0]["source_type"] == "main"


@pytest.mark.asyncio
async def test_settlement_observer_receives_each_real_embedding_attempt_once() -> None:
    user_id = uuid4()
    context = _context(user_id=user_id, subject="math")
    budget = _budget()
    pool = _ScriptedPool(_search_script(events=[]))
    embedding = _FakeEmbedding(errors=[EmbeddingAttemptTransient("temporary"), None])
    observed: list[ModelAttemptSettlement] = []
    executor = _executor(
        context=context,
        budget=budget,
        pool=pool,
        embedding=embedding,
        settlement_observer=observed.append,
    )
    intent = _intent("memory_search", {"query": "求导方法", "limit": 3})

    first = await executor.execute(intent, purpose="work")
    second = await executor.execute(intent, purpose="work")

    assert first.status == "ok"
    assert second.replayed is True
    assert embedding.calls == 2
    assert len(observed) == 2
    assert [item.outcome for item in observed] == ["failed", "completed"]
    assert [item.attempt_number for item in observed] == [1, 2]
    assert all(type(item.charge.charged_tokens) is int for item in observed)
    assert budget.snapshot().charged_tokens == sum(
        item.charge.charged_tokens for item in observed
    )
    assert executor.observation_diagnostics() == ()


@pytest.mark.asyncio
async def test_settlement_observer_failure_is_diagnostic_and_never_retries_or_recharges() -> None:
    budget = _budget()
    pool = _ScriptedPool(_search_script(events=[]))
    embedding = _FakeEmbedding()
    executor = _executor(
        budget=budget,
        pool=pool,
        embedding=embedding,
        settlement_observer=lambda _fact: (_ for _ in ()).throw(RuntimeError("private")),
    )

    observation = await executor.execute(
        _intent("memory_search", {"query": "求导方法", "limit": 3}),
        purpose="work",
    )

    assert observation.status == "ok"
    assert embedding.calls == 1
    assert budget.snapshot().model_requests_started == 1
    assert budget.snapshot().charged_tokens == estimate_text_tokens("求导方法")
    assert executor.observation_diagnostics() == ("observation_callback_failed",)


@pytest.mark.asyncio
async def test_memory_search_denied_without_personalization_even_in_force_mode() -> None:
    for mode in ("off", "force"):
        embedding = _FakeEmbedding()
        pool = _ScriptedPool([])
        executor = _executor(
            context=_context(personalization_enabled=False, memory_search_mode=mode),
            pool=pool,
            embedding=embedding,
        )
        observation = await executor.execute(
            _intent("memory_search", {"query": "求导"}), purpose="work"
        )
        # 嵌入/PG 的真实转发零调用断言放在状态码之前。
        assert embedding.calls == 0
        assert pool.calls == []
        assert observation.code == "tool_access_denied"

    off_embedding = _FakeEmbedding()
    off_pool = _ScriptedPool([])
    executor_off = _executor(
        context=_context(memory_search_mode="off"),
        pool=off_pool,
        embedding=off_embedding,
    )
    observation = await executor_off.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert off_embedding.calls == 0
    assert off_pool.calls == []
    assert observation.code == "tool_access_denied"


@pytest.mark.asyncio
async def test_memory_search_missing_dependencies_are_unavailable() -> None:
    no_pool = _executor(embedding=_FakeEmbedding())
    observation = await no_pool.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"

    no_embedding = _executor(pool=_ScriptedPool([]))
    observation = await no_embedding.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.code == "tool_dependency_unavailable"


@pytest.mark.asyncio
async def test_memory_search_input_cap_rejected_before_any_boundary() -> None:
    budget = _budget()
    embedding = _FakeEmbedding(max_input_tokens=1)
    pool = _ScriptedPool([])
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    observation = await executor.execute(
        _intent("memory_search", {"query": "明显超过一个 token 的查询"}), purpose="work"
    )
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert embedding.calls == 0
    assert pool.calls == []
    assert observation.code == "tool_arguments_invalid"


@pytest.mark.asyncio
async def test_memory_search_empty_candidates_is_ok_with_evidence() -> None:
    executor = _executor(
        pool=_ScriptedPool(_search_script()),
        embedding=_FakeEmbedding(),
    )
    observation = await executor.execute(
        _intent("memory_search", {"query": "没有记忆的查询"}), purpose="work"
    )
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    assert "0 条候选" in (observation.excerpt or "")
    evidence = await executor.read_evidence(observation.evidence_id)
    assert json.loads(evidence.payload_json)["candidates"] == []


@pytest.mark.asyncio
async def test_memory_search_pool_failure_is_conservative_no_retry() -> None:
    budget = _budget()
    embedding = _FakeEmbedding()
    pool = _ScriptedPool([("fetch", RuntimeError("SENSITIVE-PG-MARKER"))])
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert "SENSITIVE-PG-MARKER" not in (observation.excerpt or "")
    assert embedding.calls == 1  # 未知失败不自动重试
    assert budget.snapshot().charged_tokens == estimate_text_tokens("求导")
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_memory_search_timeout_retries_once_then_stops() -> None:
    budget = _budget()
    embedding = _FakeEmbedding(timeout_seconds=0.01, delay=0.2)
    pool = _ScriptedPool([])
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    intent = _intent("memory_search", {"query": "求导"})
    observation = await executor.execute(intent, purpose="work")
    assert observation.status == "temporary_failure"
    assert observation.code == "tool_temporary_failure"
    assert observation.replayed is False
    assert embedding.calls == 2  # 最多两次真实尝试
    assert pool.calls == []  # 嵌入失败时不查库
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2
    assert snapshot.model_requests_started == 2
    assert snapshot.charged_tokens == 2 * estimate_text_tokens("求导")  # 每次尝试独立结算

    replay = await executor.execute(intent, purpose="work")
    assert replay.replayed is True
    assert replay.status == "temporary_failure"
    assert embedding.calls == 2  # 第三次调用零执行
    assert executor.stats().replay_returns == 1


@pytest.mark.asyncio
async def test_memory_search_transient_failure_retries_then_succeeds() -> None:
    budget = _budget()
    embedding = _FakeEmbedding(errors=[EmbeddingAttemptTransient("限流"), None])
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.status == "ok"
    assert embedding.calls == 2
    assert budget.snapshot().charged_tokens == 2 * estimate_text_tokens("求导")


@pytest.mark.asyncio
async def test_memory_search_unknown_embedding_failure_not_retried() -> None:
    budget = _budget()
    embedding = _FakeEmbedding(errors=[RuntimeError("SENSITIVE-DEP-MARKER")])
    executor = _executor(budget=budget, pool=_ScriptedPool([]), embedding=embedding)
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.code == "tool_execution_failed"
    assert embedding.calls == 1
    assert "SENSITIVE-DEP-MARKER" not in (observation.excerpt or "")
    assert budget.snapshot().charged_tokens == estimate_text_tokens("求导")


@pytest.mark.asyncio
async def test_budget_close_between_settle_and_delivery_blocks_pg_reads() -> None:
    """嵌入等待期间预算关闭：已开始请求结算一次，交付向量前的复查阻止一切 PG 读取。"""
    budget = _budget()
    embedding = _FakeEmbedding(on_call=budget.close)
    pool = _ScriptedPool([])
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    assert error.value.code == "budget_closed"
    assert embedding.calls == 1
    assert pool.calls == []  # 结算后的复查发生在向旧服务交付向量之前
    assert budget.snapshot().charged_tokens == estimate_text_tokens("求导")
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_pg_reads_stop_when_budget_closes_after_first_query() -> None:
    budget = _budget()
    embedding = _FakeEmbedding()
    pool = _ScriptedPool(
        _search_script(events=[_event_row()]),
        on_fetch=lambda _count: budget.close(),
    )
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    assert error.value.code == "budget_closed"
    assert len(pool.calls) == 1  # 第一条查询返回后不再启动第二条
    assert executor.stats().evidence_count == 0  # 没有登记证据
    assert budget.snapshot().charged_tokens == estimate_text_tokens("求导")


@pytest.mark.asyncio
async def test_result_not_registered_when_budget_closes_after_last_read() -> None:
    budget = _budget()
    embedding = _FakeEmbedding()

    def _close_on_second(count: int) -> None:
        if count == 2:
            budget.close()

    pool = _ScriptedPool(_search_script(events=[_event_row()]), on_fetch=_close_on_second)
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    assert error.value.code == "budget_closed"
    assert len(pool.calls) == 2
    assert executor.stats().evidence_count == 0


# ---------------------------------------------------------------------------
# 记忆详情
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_memory_detail_not_found_is_access_denied_with_context_identity() -> None:
    user_id = uuid4()
    executor = _executor(
        context=_context(user_id=user_id),
        pool=_ScriptedPool([("fetchrow", None), ("fetchrow", None)]),
    )
    observation = await executor.execute(
        _intent("memory_detail", {"memory_id": str(uuid4())}), purpose="work"
    )
    assert observation.code == "tool_access_denied"
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_memory_detail_pool_error_is_unavailable() -> None:
    executor = _executor(
        pool=_ScriptedPool([("fetchrow", RuntimeError("SENSITIVE-DETAIL-MARKER"))])
    )
    observation = await executor.execute(
        _intent("memory_detail", {"memory_id": str(uuid4())}), purpose="work"
    )
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"
    assert "SENSITIVE-DETAIL-MARKER" not in (observation.excerpt or "")


@pytest.mark.asyncio
async def test_memory_detail_success_uses_context_user_id_and_registers_evidence() -> None:
    user_id = uuid4()
    memory_id = uuid4()
    conversation_id = uuid4()
    event_row = {
        "id": memory_id,
        "summary": "一次求导练习",
        "source_type": "main",
        "source_id": uuid4(),
        "conversation_id": conversation_id,
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 10, 7, tzinfo=timezone.utc),
        "confidence": None,
    }
    source_row = {"sequence_number": 2, "conversation_id": conversation_id}
    range_rows = [
        {"role": "user", "sequence_number": 1, "content": "这道题怎么求导？"},
        {"role": "assistant", "sequence_number": 2, "content": "先用幂函数法则。"},
    ]
    pool = _ScriptedPool(
        [
            ("fetchrow", event_row),
            ("fetchrow", source_row),
            ("fetch", range_rows),
        ]
    )
    budget = _budget()
    executor = _executor(context=_context(user_id=user_id), budget=budget, pool=pool)
    observation = await executor.execute(
        _intent("memory_detail", {"memory_id": str(memory_id)}), purpose="work"
    )
    assert observation.status == "ok"
    assert observation.sources[0].identifier == str(memory_id)
    assert budget.snapshot().tool_calls_started == 1
    assert budget.snapshot().model_requests_started == 0
    # 身份定位只用上下文 user_id：前两条身份/来源查询的第一个参数必须是它。
    assert pool.calls[0][2][0] == user_id
    assert pool.calls[1][2][0] == user_id
    assert [call[0] for call in pool.calls] == ["fetchrow", "fetchrow", "fetch"]
    evidence = await executor.read_evidence(observation.evidence_id or "")
    payload = json.loads(evidence.payload_json)
    assert payload["fragments"][0]["user_content"] == "这道题怎么求导？"


@pytest.mark.asyncio
async def test_memory_detail_allowed_when_search_mode_off() -> None:
    """卡片语义：off 只禁个性化检索，不禁详情；详情不产生嵌入调用。"""
    memory_id = uuid4()
    conversation_id = uuid4()
    event_row = {
        "id": memory_id,
        "summary": "一次求导练习",
        "source_type": "main",
        "source_id": uuid4(),
        "conversation_id": conversation_id,
        "source_agent_run_id": None,
        "occurred_at": datetime(2026, 10, 7, tzinfo=timezone.utc),
        "confidence": None,
    }
    source_row = {"sequence_number": 2, "conversation_id": conversation_id}
    range_rows = [
        {"role": "user", "sequence_number": 1, "content": "这道题怎么求导？"},
        {"role": "assistant", "sequence_number": 2, "content": "先用幂函数法则。"},
    ]
    pool = _ScriptedPool(
        [
            ("fetchrow", event_row),
            ("fetchrow", source_row),
            ("fetch", range_rows),
        ]
    )
    embedding = _FakeEmbedding()
    executor = _executor(
        context=_context(memory_search_mode="off"), pool=pool, embedding=embedding
    )
    observation = await executor.execute(
        _intent("memory_detail", {"memory_id": str(memory_id)}), purpose="work"
    )
    assert observation.status == "ok"
    assert [call[0] for call in pool.calls] == ["fetchrow", "fetchrow", "fetch"]
    assert embedding.calls == 0  # 详情读取不增加嵌入调用


@pytest.mark.asyncio
async def test_memory_detail_denied_without_personalization_regardless_of_mode() -> None:
    """personalization_enabled=false 时，详情在任意检索模式下都拒绝且零查询。"""
    for mode in ("auto", "off"):
        pool = _ScriptedPool([])
        executor = _executor(
            context=_context(personalization_enabled=False, memory_search_mode=mode),
            pool=pool,
        )
        observation = await executor.execute(
            _intent("memory_detail", {"memory_id": str(uuid4())}), purpose="work"
        )
        assert pool.calls == []
        assert observation.code == "tool_access_denied"


# ---------------------------------------------------------------------------
# 课程检索
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_course_search_denied_without_scope_or_outside_scope() -> None:
    no_scope_dep = _FakeCourseDep()
    no_scope = _executor(context=_context(), course=no_scope_dep)
    observation = await no_scope.execute(
        _intent("course_search", {"query": "函数"}), purpose="work"
    )
    assert no_scope_dep.requests == []
    assert observation.code == "tool_access_denied"

    course_id = uuid4()
    outside_dep = _FakeCourseDep()
    outside = _executor(
        context=_context(authorized_course_ids=frozenset({uuid4()})),
        course=outside_dep,
    )
    observation = await outside.execute(
        _intent("course_search", {"query": "函数", "course_id": str(course_id)}),
        purpose="work",
    )
    assert outside_dep.requests == []
    assert observation.code == "tool_access_denied"


@pytest.mark.asyncio
async def test_course_search_missing_dependency_is_unavailable() -> None:
    executor = _executor(context=_context(authorized_course_ids=frozenset({uuid4()})))
    observation = await executor.execute(
        _intent("course_search", {"query": "函数"}), purpose="work"
    )
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"


@pytest.mark.asyncio
async def test_course_query_whitespace_and_newline_forwarded_verbatim() -> None:
    """query 口径与检索参数模型一致：去空白只用于判空，有效文本原样转发。"""
    course_id = uuid4()
    dependency = _FakeCourseDep(items=(_course_item(course_id),))
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
    )
    for query in (" 函数图像 ", "函数\n图像", " 函数\n图像 "):
        observation = await executor.execute(
            _intent("course_search", {"query": query}), purpose="work"
        )
        assert observation.status == "ok"
        assert dependency.requests[-1].query == query  # type: ignore[attr-defined]
    boundary = "甲" * 2000
    observation = await executor.execute(
        _intent("course_search", {"query": boundary}), purpose="work"
    )
    assert observation.status == "ok"
    assert dependency.requests[-1].query == boundary  # type: ignore[attr-defined]
    assert budget.snapshot().tool_calls_started == 4


@pytest.mark.asyncio
async def test_course_query_all_blank_and_overlong_rejected_before_forwarding() -> None:
    """全空白与超长为非法请求：在预留与转发前以固定观察拒绝，不泄漏原始异常。"""
    course_id = uuid4()
    dependency = _FakeCourseDep(uses_query_embedding=True, items=(_course_item(course_id),))
    embedding = _FakeEmbedding()
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
        embedding=embedding,
    )
    for query in ("", " ", "\n\t ", "甲" * 2001):
        observation = await executor.execute(
            _intent("course_search", {"query": query}), purpose="work"
        )
        assert dependency.requests == []
        assert embedding.calls == 0
        assert observation.status == "error"
        assert observation.code == "tool_arguments_invalid"
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert executor.stats().real_attempts == 0


@pytest.mark.asyncio
async def test_course_search_local_kind_success_with_scope_protocol() -> None:
    course_id = uuid4()
    item = _course_item(course_id)
    dependency = _FakeCourseDep(items=(item,))
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.status == "ok"
    assert observation.sources[0].kind == "course"
    request = dependency.requests[0]
    assert request.authorized_course_ids == frozenset({course_id})  # type: ignore[attr-defined]
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0


@pytest.mark.asyncio
async def test_course_search_out_of_scope_result_is_invalid() -> None:
    course_id = uuid4()
    dependency = _FakeCourseDep(items=(_course_item(uuid4()),))
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        course=dependency,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_result_invalid"
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_course_search_vector_kind_meters_embedding() -> None:
    course_id = uuid4()
    dependency = _FakeCourseDep(uses_query_embedding=True, items=(_course_item(course_id),))
    embedding = _FakeEmbedding()
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
        embedding=embedding,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.status == "ok"
    assert embedding.calls == 1
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == estimate_text_tokens("函数图像")


@pytest.mark.asyncio
async def test_course_search_vector_kind_without_embedding_call_is_invalid() -> None:
    course_id = uuid4()
    dependency = _FakeCourseDep(
        uses_query_embedding=True, items=(_course_item(course_id),), behavior="no_embedding"
    )
    embedding = _FakeEmbedding()
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
        embedding=embedding,
    )
    intent = _intent("course_search", {"query": "函数图像"})
    observation = await executor.execute(intent, purpose="work")
    assert observation.code == "tool_result_invalid"
    assert embedding.calls == 0
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 0
    assert snapshot.model_requests_reserved == 0  # 未开始的模型分量只释放
    assert snapshot.tool_calls_started == 1
    replay = await executor.execute(intent, purpose="work")
    assert replay.replayed is True
    assert len(dependency.requests) == 1


@pytest.mark.asyncio
async def test_course_search_swallowed_contract_violation_still_invalid() -> None:
    course_id = uuid4()
    dependency = _FakeCourseDep(
        uses_query_embedding=True,
        items=(_course_item(course_id),),
        behavior="swallow_second_call",
    )
    embedding = _FakeEmbedding()
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
        embedding=embedding,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.code == "tool_result_invalid"
    assert embedding.calls == 1  # 第二次调用在转发前被拒绝
    assert executor.stats().evidence_count == 0


def _course_item(course_id: UUID) -> object:
    from agent.dual_path.tool_types import CourseSearchItem

    return CourseSearchItem(
        course_id=course_id, chunk_id="chunk-1", content="函数内容", source_type="lesson"
    )


# ---------------------------------------------------------------------------
# 预算用途与跨资源
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_purpose_controls_cross_resource_protection() -> None:
    budget = RunBudget(
        deadline=1000.0,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=2,
            max_tool_calls=3,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        verification_reserve=VerificationReserve(
            model_requests=1, tool_calls=0, tokens=0
        ),
        monotonic_clock=lambda: 0.0,
    )
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=50, output_reserve_tokens=0)
    )
    budget.confirm(reservation)
    budget.settle_model_request(
        reservation, ReportedModelUsage(input_tokens=50, total_tokens=50)
    )
    embedding = _FakeEmbedding()
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    executor = _executor(budget=budget, pool=pool, embedding=embedding)

    with pytest.raises(RunBudgetError) as error:
        await executor.execute(
            _intent("memory_search", {"query": "工作侧模型"}), purpose="work"
        )
    assert embedding.calls == 0  # 准入失败零转发（先于错误码断言）
    assert error.value.code == "verification_reserve_protected"

    math_observation = await executor.execute(
        _intent("calculate", {"tasks": [{"operation": "simplify", "expression": "x+1"}]}),
        purpose="work",
    )
    assert math_observation.status == "ok"  # 本地工具不吃模型保护量

    verification = await executor.execute(
        _intent("memory_search", {"query": "核查侧检索"}), purpose="verification"
    )
    assert verification.status == "ok"
    assert embedding.calls == 1


@pytest.mark.asyncio
async def test_attempt_budget_is_shared_across_purposes_for_same_key() -> None:
    budget = _budget()
    embedding = _FakeEmbedding(timeout_seconds=0.01, delay=0.2)
    executor = _executor(budget=budget, pool=_ScriptedPool([]), embedding=embedding)
    intent = _intent("memory_search", {"query": "求导"})
    first = await executor.execute(intent, purpose="work")
    assert first.status == "temporary_failure"
    second = await executor.execute(intent, purpose="verification")
    assert second.replayed is True
    assert embedding.calls == 2  # work 与 verification 共享同一键计数


# ---------------------------------------------------------------------------
# 复用、快照与证据
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_success_is_replayed_without_new_execution() -> None:
    budget = _budget()
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    embedding = _FakeEmbedding()
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    intent = _intent("memory_search", {"query": "求导"})
    first = await executor.execute(intent, purpose="work")
    second = await executor.execute(intent, purpose="work")
    assert second.replayed is True
    assert second.evidence_id == first.evidence_id
    assert embedding.calls == 1
    assert len(pool.calls) == 2
    assert budget.snapshot().tool_calls_started == 1
    assert executor.stats().replay_returns == 1


@pytest.mark.asyncio
async def test_changed_arguments_produce_new_key_and_execution() -> None:
    pool = _ScriptedPool(
        _search_script(events=[_event_row()]) + _search_script(events=[_event_row()])
    )
    embedding = _FakeEmbedding()
    executor = _executor(pool=pool, embedding=embedding)
    await executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    await executor.execute(_intent("memory_search", {"query": "求导", "limit": 2}), purpose="work")
    assert embedding.calls == 2
    assert executor.stats().real_attempts == 2


@pytest.mark.asyncio
async def test_argument_snapshot_survives_original_mutation() -> None:
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    embedding = _WaitEmbedding()
    executor = _executor(pool=pool, embedding=embedding)
    arguments: dict[str, object] = {"query": "原始查询文本", "limit": 2}
    intent = _intent("memory_search", arguments)
    task = asyncio.create_task(executor.execute(intent, purpose="work"))
    await _wait_until(lambda: embedding.calls == 1)
    arguments["query"] = "执行期间被改写的文本"  # 原输入被修改不影响执行中快照
    embedding.release.set()
    observation = await task
    assert observation.status == "ok"
    assert embedding.texts == ["原始查询文本"]

    replay = await executor.execute(
        _intent("memory_search", {"query": "原始查询文本", "limit": 2}), purpose="work"
    )
    assert replay.replayed is True
    assert embedding.calls == 1

    changed = await executor.execute(
        _intent("memory_search", {"query": "执行期间被改写的文本", "limit": 2}),
        purpose="work",
    )
    assert changed.replayed is False  # 语义已变：新键、真实执行
    assert embedding.calls == 2


@pytest.mark.asyncio
async def test_legal_mutation_of_same_intent_produces_new_reuse_key() -> None:
    """同一请求对象原地改为合法新值：新语义键真实执行，再执行按键复用。"""
    pool = _ScriptedPool(_search_script(events=[_event_row()]) + _search_script(events=[]))
    embedding = _FakeEmbedding()
    executor = _executor(pool=pool, embedding=embedding)
    arguments: dict[str, object] = {"query": "第一问", "limit": 2}
    intent = _intent("memory_search", arguments)
    first = await executor.execute(intent, purpose="work")
    assert first.replayed is False
    intent.arguments["query"] = "第二问"  # 对请求对象字段的合法原地修改
    second = await executor.execute(intent, purpose="work")
    assert second.replayed is False
    assert embedding.texts == ["第一问", "第二问"]
    third = await executor.execute(intent, purpose="work")
    assert third.replayed is True
    assert embedding.calls == 2


@pytest.mark.asyncio
async def test_argument_snapshot_survives_nested_mutation_during_execution() -> None:
    """执行期间原对象（含嵌套容器）被改写：不影响已校验快照与在途执行。"""
    verifier = _FakeVerifier(delay=0.05)
    executor = _executor(verifier=verifier)
    tasks: list[dict[str, object]] = [
        {"operation": "simplify", "expression": "x+1", "claimed_expression": "x+1"}
    ]
    arguments: dict[str, object] = {"tasks": tasks}
    intent = _intent("calculate", arguments)
    execution = asyncio.create_task(executor.execute(intent, purpose="work"))
    await _wait_until(lambda: verifier.calls == 1)
    tasks[0]["expression"] = "执行期间被改写"  # 嵌套容器原地改写
    tasks.append({"operation": "simplify", "expression": "y+2"})  # 追加新任务
    observation = await execution
    assert observation.status == "ok"
    assert verifier.calls == 1
    assert verifier.expressions == ["x+1"]  # 改写与追加都不进入本次执行


@pytest.mark.asyncio
async def test_mutated_arguments_revalidated_at_entry_before_any_boundary() -> None:
    """执行入口对当前字段独立重跑严格校验：紧凑 JSON 超 8 KiB 在预留前拒绝。"""
    verifier = _FakeVerifier()
    budget = _budget()
    executor = _executor(budget=budget, verifier=verifier)
    tasks: list[dict[str, object]] = [{"operation": "simplify", "expression": "x+1"}]
    arguments: dict[str, object] = {"tasks": tasks}
    intent = _intent("calculate", arguments)
    # 构造后原地追加：单项仍满足工具模型（≤16 项），整体紧凑 JSON 超过入口 8 KiB 上限。
    long_expression = "x" + "+1" * 244
    filler = {
        "operation": "simplify",
        "expression": long_expression,
        "claimed_expression": long_expression,
    }
    while (
        len(json.dumps(arguments, ensure_ascii=False, separators=(",", ":")).encode("utf-8"))
        <= 8 * 1024
    ):
        tasks.append(dict(filler))
    before = budget.snapshot()
    observation = await executor.execute(intent, purpose="work")
    assert verifier.calls == 0  # 在任何预留与转发之前拒绝
    assert executor.stats().real_attempts == 0
    assert executor.stats().evidence_count == 0
    assert budget.snapshot() == before  # 预算快照不变
    assert observation.status == "error"
    assert observation.code == "tool_arguments_invalid"


@pytest.mark.asyncio
async def test_mutated_arguments_forbidden_key_rejected_at_entry() -> None:
    """构造后注入身份/下载地址字段：入口复核按同一严格规则拒绝且零转发。"""
    arguments: dict[str, object] = {"query": "求导"}
    intent = _intent("memory_search", arguments)
    intent.arguments["download_url"] = "https://example.invalid/x"  # 对请求对象字段原地注入
    embedding = _FakeEmbedding()
    pool = _ScriptedPool([])
    executor = _executor(pool=pool, embedding=embedding)
    observation = await executor.execute(intent, purpose="work")
    assert embedding.calls == 0
    assert pool.calls == []
    assert observation.code == "tool_arguments_invalid"


@pytest.mark.asyncio
async def test_evidence_read_is_bounded_and_never_truncates_items() -> None:
    long_summary = "长" * 4000
    executor = _executor(
        pool=_ScriptedPool(_search_script(events=[_event_row(summary=long_summary)])),
        embedding=_FakeEmbedding(),
    )
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.status == "ok"
    assert observation.excerpt_complete is False
    assert observation.omitted_items == 1
    assert observation.evidence_id is not None
    assert observation.evidence_id in (observation.excerpt or "")
    assert len(observation.excerpt or "") <= MAX_TOOL_EXCERPT_CHARACTERS
    assert long_summary[:8] not in (observation.excerpt or "")
    evidence = await executor.read_evidence(observation.evidence_id)
    assert json.loads(evidence.payload_json)["candidates"][0]["summary"] == long_summary


@pytest.mark.asyncio
async def test_evidence_unknown_and_cross_instance_reads_are_rejected() -> None:
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    executor = _executor(pool=pool, embedding=_FakeEmbedding())
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.evidence_id is not None
    with pytest.raises(ToolReadError) as error:
        await executor.read_evidence("ev-0000000000000000-000001")
    assert error.value.code == "tool_evidence_not_found"

    other = _executor(
        pool=_ScriptedPool(_search_script(events=[_event_row()])),
        embedding=_FakeEmbedding(),
    )
    with pytest.raises(ToolReadError) as cross_error:
        await other.read_evidence(observation.evidence_id)
    assert cross_error.value.code == "tool_evidence_not_found"
    # 另一实例自己的证据编号互不相等（实例级随机前缀：只降低碰撞概率，不是凭据）。
    second = await other.execute(
        _intent("memory_search", {"query": "另一个实例"}), purpose="work"
    )
    assert second.status == "ok"
    assert second.evidence_id != observation.evidence_id


@pytest.mark.asyncio
async def test_too_large_result_is_rejected_without_registration(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setattr(tool_executor_module, "MAX_TOOL_RESULT_JSON_BYTES", 100)
    executor = _executor(
        pool=_ScriptedPool(_search_script(events=[_event_row()])),
        embedding=_FakeEmbedding(),
    )
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_result_too_large"
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_cumulative_evidence_size_cap(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    pool = _ScriptedPool(
        _search_script(events=[_event_row()]) + _search_script(events=[_event_row()])
    )
    executor = _executor(pool=pool, embedding=_FakeEmbedding())
    first = await executor.execute(_intent("memory_search", {"query": "a"}), purpose="work")
    assert first.status == "ok"
    stored = executor.stats().stored_bytes
    monkeypatch.setattr(
        tool_executor_module, "MAX_STORED_EVIDENCE_JSON_BYTES", stored + 1
    )
    second = await executor.execute(_intent("memory_search", {"query": "b"}), purpose="work")
    assert second.code == "tool_result_too_large"
    assert executor.stats().evidence_count == 1


# ---------------------------------------------------------------------------
# 串行、取消与终态
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_executor_serializes_concurrent_calls() -> None:
    budget = _budget()
    dependency = _WaitEmbedding()
    pool = _ScriptedPool(
        _search_script(events=[_event_row()]) + _search_script(events=[_event_row()])
    )
    executor = _executor(budget=budget, pool=pool, embedding=dependency)
    first = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "A"}), purpose="work")
    )
    await _wait_until(lambda: dependency.calls == 1)
    second = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "B"}), purpose="work")
    )
    for _ in range(20):
        await asyncio.sleep(0)
    assert dependency.calls == 1  # B 在锁外等待，未开始转发
    assert dependency.texts == ["A"]
    dependency.release.set()
    first_observation = await first
    second_observation = await second
    assert first_observation.status == "ok"
    assert second_observation.status == "ok"
    assert dependency.texts == ["A", "B"]


@pytest.mark.asyncio
async def test_cancelled_waiter_never_forwards() -> None:
    dependency = _WaitEmbedding()
    executor = _executor(
        pool=_ScriptedPool(
            _search_script(events=[_event_row()]) + _search_script(events=[_event_row()])
        ),
        embedding=dependency,
    )
    first = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "A"}), purpose="work")
    )
    await _wait_until(lambda: dependency.calls == 1)
    second = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "B"}), purpose="work")
    )
    for _ in range(10):
        await asyncio.sleep(0)
    second.cancel()
    with pytest.raises(asyncio.CancelledError):
        await second
    assert dependency.calls == 1
    dependency.release.set()
    assert (await first).status == "ok"
    assert executor.stats().real_attempts == 1


@pytest.mark.asyncio
async def test_cancellation_during_embedding_settles_and_propagates() -> None:
    budget = _budget()
    dependency = _WaitEmbedding()
    executor = _executor(budget=budget, pool=_ScriptedPool([]), embedding=dependency)
    task = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    )
    await _wait_until(lambda: dependency.calls == 1)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == estimate_text_tokens("求导")  # 已开始请求结算一次
    assert snapshot.in_flight_tokens == 0
    assert snapshot.closed_reason == "closed"  # 整次运行取消：关闭同一预算
    assert executor.stats().evidence_count == 0  # 不登记结果
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    assert error.value.code == "budget_closed"  # 后续执行被拒绝


@pytest.mark.asyncio
async def test_cancelled_active_execution_closes_budget_and_blocks_next_calculate() -> None:
    """评审探针：取消活跃执行后预算必须有终态，且下一次计算不得开始。"""
    budget = _budget()
    dependency = _WaitEmbedding()
    executor = _executor(budget=budget, pool=_ScriptedPool([]), embedding=dependency)
    task = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work")
    )
    await _wait_until(lambda: dependency.calls == 1)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    assert budget.snapshot().closed_reason == "closed"
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(
            _intent(
                "calculate", {"tasks": [{"operation": "simplify", "expression": "x+1"}]}
            ),
            purpose="work",
        )
    assert error.value.code == "budget_closed"
    assert budget.snapshot().tool_calls_started == 1  # 不再增至 2
    assert executor.stats().real_attempts == 1


@pytest.mark.asyncio
async def test_pg_fetch_wait_is_bounded_by_remaining_time() -> None:
    """PG fetch 的等待受同一预算剩余时间约束；到期按 deadline_reached 结束。"""
    budget = _budget(deadline=0.05)
    pool = _BlockedPool()
    embedding = _FakeEmbedding()
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    with pytest.raises(RunBudgetError) as error:
        await asyncio.wait_for(
            executor.execute(_intent("memory_search", {"query": "求导"}), purpose="work"),
            timeout=1.0,
        )
    assert error.value.code == "deadline_reached"  # 不是普通临时故障
    assert pool.calls == 1  # 唯一一次转发被等待上限取消，没有第二条查询
    assert executor.stats().evidence_count == 0  # 迟到结果不登记
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == estimate_text_tokens("求导")  # 已开始模型恰结算一次
    assert snapshot.in_flight_tokens == 0
    pool.release.set()
    await asyncio.sleep(0.01)
    assert pool.calls == 1  # 退出后不转发


@pytest.mark.asyncio
async def test_course_dependency_wait_is_bounded_by_remaining_time() -> None:
    """课程依赖 search 的等待受同一预算剩余时间约束；到期按 deadline_reached 结束。"""
    course_id = uuid4()
    local = _BlockedCourseDep()
    local_budget = _budget(deadline=0.05)
    local_executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=local_budget,
        course=local,
    )
    with pytest.raises(RunBudgetError) as local_error:
        await asyncio.wait_for(
            local_executor.execute(
                _intent("course_search", {"query": "函数图像"}), purpose="work"
            ),
            timeout=1.0,
        )
    assert local_error.value.code == "deadline_reached"  # 不作为普通临时故障重试
    assert local.requests == 1
    assert local_executor.stats().real_attempts == 1
    assert local_executor.stats().evidence_count == 0
    local.release.set()
    await asyncio.sleep(0.01)
    assert local.requests == 1  # 退出后不转发

    vector = _BlockedCourseDep(uses_query_embedding=True, embed_first=True)
    embedding = _FakeEmbedding()
    vector_budget = _budget(deadline=0.05)
    vector_executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=vector_budget,
        course=vector,
        embedding=embedding,
    )
    with pytest.raises(RunBudgetError) as vector_error:
        await asyncio.wait_for(
            vector_executor.execute(
                _intent("course_search", {"query": "函数图像"}), purpose="work"
            ),
            timeout=1.0,
        )
    assert vector_error.value.code == "deadline_reached"
    assert vector.requests == 1
    assert embedding.calls == 1
    snapshot = vector_budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == estimate_text_tokens("函数图像")  # 已开始分量结算一次
    assert snapshot.in_flight_tokens == 0
    assert vector_executor.stats().evidence_count == 0


# ---------------------------------------------------------------------------
# 依赖自身的提前超时与等待到期必须区分（不得把前者伪装成总时限已到）
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_memory_search_pg_early_timeout_is_conservative_not_deadline() -> None:
    """PG 依赖自身提前抛 TimeoutError：走原有保守分类，不宣称总时限已到。"""
    budget = _budget()  # deadline=1000：预算仍有明显余量
    embedding = _FakeEmbedding()
    pool = _ScriptedPool([("fetch", TimeoutError("SENSITIVE-EARLY-TIMEOUT"))])
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    observation = await executor.execute(
        _intent("memory_search", {"query": "求导"}), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"  # 原有保守分类
    assert observation.evidence_id is None
    assert "SENSITIVE-EARLY-TIMEOUT" not in (observation.excerpt or "")
    assert len(pool.calls) == 1  # 不自动重复调用
    snapshot = budget.snapshot()
    assert snapshot.seconds_remaining == 1000.0  # 剩余时间未被宣称耗尽
    assert snapshot.closed_reason is None
    assert executor.stats().evidence_count == 0  # 不登记证据


@pytest.mark.asyncio
async def test_memory_detail_pg_early_timeout_is_conservative_not_deadline() -> None:
    """详情读取同样区分：依赖提前超时走原有分类，不伪装成总时限到期。"""
    budget = _budget()
    pool = _ScriptedPool([("fetchrow", TimeoutError("SENSITIVE-EARLY-TIMEOUT"))])
    executor = _executor(budget=budget, pool=pool)
    observation = await executor.execute(
        _intent("memory_detail", {"memory_id": str(uuid4())}), purpose="work"
    )
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"  # 原有保守分类
    assert observation.evidence_id is None
    assert len(pool.calls) == 1
    snapshot = budget.snapshot()
    assert snapshot.seconds_remaining == 1000.0
    assert snapshot.closed_reason is None
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_course_local_early_timeout_is_conservative_not_deadline() -> None:
    """非向量课程检索：依赖提前超时走原有保守分类，不宣称总时限已到。"""
    course_id = uuid4()
    dependency = _FakeCourseDep(
        behavior="raise", error=TimeoutError("SENSITIVE-EARLY-TIMEOUT")
    )
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert observation.evidence_id is None
    assert len(dependency.requests) == 1  # 不自动重复调用
    snapshot = budget.snapshot()
    assert snapshot.seconds_remaining == 1000.0
    assert snapshot.closed_reason is None
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_course_vector_early_timeout_releases_unstarted_model() -> None:
    """向量课程检索：依赖未调用嵌入就提前超时，模型分量只释放不结算。"""
    course_id = uuid4()
    dependency = _FakeCourseDep(
        uses_query_embedding=True,
        behavior="raise",
        error=TimeoutError("SENSITIVE-EARLY-TIMEOUT"),
    )
    embedding = _FakeEmbedding()
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
        embedding=embedding,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.code == "tool_execution_failed"
    assert embedding.calls == 0
    snapshot = budget.snapshot()
    assert snapshot.seconds_remaining == 1000.0
    assert snapshot.model_requests_started == 0
    assert snapshot.model_requests_reserved == 0  # 未开始只释放
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_course_vector_early_timeout_settles_started_model_once() -> None:
    """向量课程检索：嵌入已开始后依赖才提前超时，已开始分量恰结算一次。"""
    course_id = uuid4()
    dependency = _FakeCourseDep(
        uses_query_embedding=True,
        behavior="embed_then_raise",
        error=TimeoutError("SENSITIVE-EARLY-TIMEOUT"),
    )
    embedding = _FakeEmbedding()
    budget = _budget()
    executor = _executor(
        context=_context(authorized_course_ids=frozenset({course_id})),
        budget=budget,
        course=dependency,
        embedding=embedding,
    )
    observation = await executor.execute(
        _intent("course_search", {"query": "函数图像"}), purpose="work"
    )
    assert observation.code == "tool_execution_failed"
    assert embedding.calls == 1
    assert len(dependency.requests) == 1  # 不自动重复调用
    snapshot = budget.snapshot()
    assert snapshot.seconds_remaining == 1000.0
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == estimate_text_tokens("函数图像")  # 恰一次结算
    assert snapshot.in_flight_tokens == 0
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_memory_detail_pg_wait_is_bounded_by_remaining_time() -> None:
    """正向对照：详情读取的等待真正到期时仍按 deadline_reached 结束。"""
    budget = _budget(deadline=0.05)
    pool = _BlockedPool()
    executor = _executor(budget=budget, pool=pool)
    with pytest.raises(RunBudgetError) as error:
        await asyncio.wait_for(
            executor.execute(
                _intent("memory_detail", {"memory_id": str(uuid4())}), purpose="work"
            ),
            timeout=1.0,
        )
    assert error.value.code == "deadline_reached"
    assert pool.calls == 1
    assert executor.stats().real_attempts == 1
    assert executor.stats().evidence_count == 0
    pool.release.set()
    await asyncio.sleep(0.01)
    assert pool.calls == 1  # 退出后不转发


@pytest.mark.asyncio
async def test_queued_execution_leaves_at_deadline_without_forwarding() -> None:
    """排队等待执行锁的调用同样受剩余时间约束：到期退出、零转发、不登记。"""
    budget = _budget(deadline=0.05)
    dependency = _WaitEmbedding()
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    executor = _executor(budget=budget, pool=pool, embedding=dependency)
    first = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "A"}), purpose="work")
    )
    await _wait_until(lambda: dependency.calls == 1)
    second = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "B"}), purpose="work")
    )
    first_observation = await asyncio.wait_for(first, timeout=1.0)
    assert first_observation.code == "tool_temporary_failure"  # 首个执行嵌入等待两次超时
    with pytest.raises(RunBudgetError) as error:
        await asyncio.wait_for(second, timeout=1.0)
    assert error.value.code == "deadline_reached"
    assert dependency.texts == ["A", "A"]  # 排队者从未转发
    assert pool.calls == []
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_evidence_read_wait_is_bounded_by_remaining_time() -> None:
    """证据读取等待执行锁同样受剩余时间约束；到期以预算错误结束，不无限等待。"""
    budget = _budget(deadline=0.05)
    embedding = _FakeEmbedding(delay=0.15)  # 两次尝试各等 0.05 后超时：执行至少持锁 0.1s
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    executor = _executor(budget=budget, pool=pool, embedding=embedding)
    first = asyncio.create_task(
        executor.execute(_intent("memory_search", {"query": "A"}), purpose="work")
    )
    await _wait_until(lambda: embedding.calls == 1)
    with pytest.raises(RunBudgetError) as error:
        await asyncio.wait_for(
            executor.read_evidence("ev-0000000000000000-000001"), timeout=1.0
        )
    assert error.value.code == "deadline_reached"  # 到期即以预算错误结束
    first_observation = await asyncio.wait_for(first, timeout=1.0)
    assert first_observation.code == "tool_temporary_failure"
    assert embedding.texts == ["A", "A"]
    assert pool.calls == []  # 读取等待期间没有转发到只读池
    assert executor.stats().evidence_count == 0
    assert budget.snapshot().in_flight_tokens == 0


@pytest.mark.asyncio
async def test_closed_budget_blocks_execute_and_evidence_reads() -> None:
    budget = _budget()
    pool = _ScriptedPool(_search_script(events=[_event_row()]))
    executor = _executor(budget=budget, pool=pool, embedding=_FakeEmbedding())
    intent = _intent("memory_search", {"query": "求导"})
    observation = await executor.execute(intent, purpose="work")
    evidence_id = observation.evidence_id
    assert evidence_id is not None

    budget.close()
    with pytest.raises(RunBudgetError) as error:
        await executor.read_evidence(evidence_id)
    assert error.value.code == "budget_closed"
    with pytest.raises(RunBudgetError) as execute_error:
        await executor.execute(intent, purpose="work")  # 终态优先于缓存命中
    assert execute_error.value.code == "budget_closed"
    assert len(pool.calls) == 2  # 关闭后没有新的读取


@pytest.mark.asyncio
async def test_invalid_purpose_and_dependency_types_are_rejected() -> None:
    executor = _executor()
    with pytest.raises(ValueError):
        await executor.execute(_intent("calculate", {"tasks": []}), purpose="other")  # type: ignore[arg-type]
    with pytest.raises(ValueError):
        ReadOnlyToolExecutor(
            context=_context(),
            budget=_budget(),
            dependencies={},  # type: ignore[arg-type]
        )


# ---------------------------------------------------------------------------
# 模块纪律：无环境读取、日志或写能力
# ---------------------------------------------------------------------------


def test_tool_modules_have_no_environment_logging_or_write_imports() -> None:
    root = pathlib.Path(__file__).resolve().parents[1]
    expected: dict[str, set[str]] = {
        "tool_types.py": {
            "__future__",
            "uuid",
            "dataclasses",
            "typing",
            "pydantic",
            "agent.dual_path.types",
            "agent.schemas",
            "contracts.agent_runtime",
            "contracts.memory",
        },
        "tool_adapters.py": {
            "__future__",
            "asyncio",
            "json",
            "math",
                "time",
            "dataclasses",
            "typing",
            "uuid",
            "agent.dual_path.budget",
            "agent.dual_path.tool_types",
                "agent.dual_path.usage",
            "agent.schemas",
            "agent.calculation_contract",  # Fixed vocabulary only; no IO imports.
            "agent.tools.safe_sympy",
            "agent.tools.calculation_domain",
            "agent.verifiers.base",
            "agent.verifiers.sympy_step_verifier",
            "contracts.memory",
            "services.memory_detail_service",
            "services.memory_search_service",
            "services.memory_embedding_service",
            "services.token_budget",
        },
        "tool_executor.py": {
            "__future__",
            "asyncio",
            "copy",
            "dataclasses",
            "json",
            "secrets",
            "typing",
            "uuid",
            "pydantic",
            "agent.dual_path.budget",
            "agent.calculation_contract",
            "agent.dual_path.image_observation",
            "agent.dual_path.skills",
            "agent.dual_path.tool_adapters",
            "agent.dual_path.tool_types",
            "agent.dual_path.types",
            "agent.dual_path.usage",
            "agent.verifiers.sympy_step_verifier",
            "services.memory_detail_service",
            "services.token_budget",
        },
        "context_state.py": {
            "__future__",
            "asyncio",
            "dataclasses",
            "typing",
            "uuid",
            "agent.dual_path.budget",
            "agent.dual_path.tool_executor",
            "agent.dual_path.tool_types",
            "agent.dual_path.types",
            "services.token_budget",
        },
        "context_builder.py": {
            "__future__",
            "collections.abc",
            "dataclasses",
            "re",
            "typing",
            "uuid",
            "agent.dual_path.budget",
            "agent.dual_path.context_state",
            "agent.dual_path.skills",
            "agent.dual_path.tool_executor",
            "agent.dual_path.tool_types",
            "agent.dual_path.types",
            "agent.runtime_adapter",
            "services",
            "services.memory_context_builder",
            "services.runtime_context_repository",
            "services.token_budget",
        },
    }
    banned_top = {
        "os",
        "sys",
        "subprocess",
        "logging",
        "shutil",
        "socket",
        "requests",
        "httpx",
        "pathlib",
        "tempfile",
        "core",  # 其中 logger/配置读取不在允许导入面内
    }
    for filename, allowed in expected.items():
        tree = ast.parse(
            (root / "agent" / "dual_path" / filename).read_text(encoding="utf-8")
        )
        modules: set[str] = set()
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                for alias in node.names:
                    modules.add(alias.name)
            elif isinstance(node, ast.ImportFrom):
                if node.level == 0 and node.module:
                    modules.add(node.module)
        assert modules == allowed, f"{filename} 导入面变化：{modules ^ allowed}"
        assert not ({name.split('.')[0] for name in modules} & banned_top)

    # The new domain helper is pure math as well; do not let this allowed edge
    # silently introduce environment, network, logging or filesystem access.
    domain_tree = ast.parse(
        (root / "agent" / "tools" / "calculation_domain.py").read_text(encoding="utf-8")
    )
    domain_imports = set()
    for node in ast.walk(domain_tree):
        if isinstance(node, ast.Import):
            domain_imports.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom) and node.level == 0 and node.module:
            domain_imports.add(node.module)
    assert domain_imports == {
        "__future__", "ast", "typing", "sympy", "sympy.core.expr", "agent.schemas"
    }
    assert not ({name.split('.')[0] for name in domain_imports} & banned_top)


def test_stats_type_is_frozen() -> None:
    stats = ToolExecutionStats(
        evidence_count=0, stored_bytes=0, real_attempts=0, replay_returns=0
    )
    with pytest.raises(Exception):
        stats.evidence_count = 1  # type: ignore[misc]


# ---------------------------------------------------------------------------
# 图片细节观察（任务 4）：受控访问、字节复用、状态再检与生命周期
# ---------------------------------------------------------------------------


_IMAGE_TARGET = "确认 AB 与 CD 上标注的平行记号"

# 泄露断言用的合成标记：绝不能出现在错误文本、repr、证据或异常链里。
_SIGNED_URL_MARKER = "SENSITIVE-SIGNED-URL-MARKER"
_SECRET_MARKER = "SENSITIVE-SHARED-SECRET-MARKER"
_IMAGE_MAX_OUTPUT_TOKENS = 4096
_DEFAULT = object()


def _image_reference(
    *, ordinal: int, image_id: UUID | None = None
) -> TrustedImageReference:
    sha_letter = {1: "a", 2: "b", 3: "c"}[ordinal]
    return TrustedImageReference(
        image_id=image_id or uuid4(),
        ordinal=ordinal,
        mime_type="image/png",
        size_bytes=64,
        width=8,
        height=6,
        sha256=sha_letter * 64,
    )


def _image_directory(
    references: tuple[TrustedImageReference, ...] | None = None,
    **overrides: object,
) -> TrustedImageDirectory:
    values: dict[str, object] = {
        "user_id": uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-0100",
        "source_message": uuid4(),
        "images": references or (_image_reference(ordinal=1),),
    }
    values.update(overrides)
    return TrustedImageDirectory(**values)  # type: ignore[arg-type]


def _image_context(
    directory: TrustedImageDirectory, **overrides: object
) -> TrustedToolContext:
    values: dict[str, object] = {
        "user_id": directory.user_id,
        "conversation_id": directory.conversation_id,
        "run_id": directory.run_id,
        "request_id": directory.request_id,
        "images": directory,
    }
    values.update(overrides)
    return _context(**values)  # type: ignore[arg-type]


def _observe_intent(
    references: tuple[TrustedImageReference, ...],
    *,
    target: str = _IMAGE_TARGET,
) -> ToolCallIntent:
    return _intent(
        "observe_image",
        {"image_ids": [str(reference.image_id) for reference in references], "target": target},
    )


def _observation_output(*references: TrustedImageReference) -> str:
    return json.dumps(
        {
            "images": [
                {
                    "image_id": str(reference.image_id),
                    "explicit_marks": [f"图{reference.ordinal}上有平行记号"],
                    "inferences": [],
                    "uncertainties": [],
                }
                for reference in references
            ]
        },
        ensure_ascii=False,
    )


def _expected_observation_reserve(
    references: tuple[TrustedImageReference, ...],
    *,
    target: str = _IMAGE_TARGET,
) -> int:
    """预留口径：实际提示词文本估算 + 所选图片输入估算 + 输出预留（无独立推理项）。"""
    prompt_text = build_observation_prompt_text(
        target=target,
        labels=tuple((str(reference.image_id), reference.ordinal) for reference in references),
    )
    estimator = ConservativeImageTokenEstimator()
    image_tokens = sum(
        estimator.estimate_image_tokens(width=reference.width, height=reference.height)
        for reference in references
    )
    return estimate_text_tokens(prompt_text) + image_tokens + _IMAGE_MAX_OUTPUT_TOKENS


class _FakeImageProvider:
    """按目录生成访问事实的假端点；可脚本化故障、状态覆盖与整批替换。"""

    def __init__(
        self,
        directory: TrustedImageDirectory,
        *,
        script: list[object] | None = None,
        states: dict[str, str] | None = None,
        block_calls: tuple[int, ...] = (),
    ) -> None:
        self.directory = directory
        self.calls: list[ImageAccessRequest] = []
        self._script = list(script or [])
        self._states = dict(states or {})
        self._block_calls = tuple(block_calls)
        self.release = asyncio.Event()

    @property
    def renew_flags(self) -> list[bool]:
        return [call.renew for call in self.calls]

    async def check_access(self, request: ImageAccessRequest) -> ImageAccessBatch:
        self.calls.append(request)
        if len(self.calls) in self._block_calls:
            # 授权等待屏障：调用方在等待期间关闭执行器，返回后不得再启动 I/O。
            await self.release.wait()
        if self._script:
            item = self._script.pop(0)
            if item is _DEFAULT:
                return self._default_batch(request)
            if isinstance(item, Exception):
                raise item
            if callable(item):
                return item(request)
            return item  # type: ignore[return-value]
        return self._default_batch(request)

    def _default_batch(self, request: ImageAccessRequest) -> ImageAccessBatch:
        by_id = {str(reference.image_id): reference for reference in self.directory.images}
        now = datetime.now(timezone.utc)
        grants = []
        for text in request.image_ids:
            reference = by_id[text]
            state = self._states.get(text, "accessible")
            fetch_url = f"http://127.0.0.1:1/signed/{text}" if request.renew else None
            expires = now + timedelta(minutes=5) if request.renew else None
            grants.append(
                ImageAccessGrant(
                    image_id=reference.image_id,
                    ordinal=reference.ordinal,
                    state=state,  # type: ignore[arg-type]
                    sha256=reference.sha256,
                    mime_type=reference.mime_type,
                    size_bytes=reference.size_bytes,
                    width=reference.width,
                    height=reference.height,
                    fetch_url=fetch_url,
                    url_expires_at=expires,
                )
            )
        return ImageAccessBatch(observed_at=now, images=tuple(grants))


class _FakeImageDownloader:
    """假薄下载适配：记录引用与调用次数，可脚本化受控故障与阻塞。"""

    def __init__(
        self,
        *,
        content: bytes = b"fake-png-bytes",
        script: list[object] | None = None,
        block_calls: tuple[int, ...] = (),
    ) -> None:
        self.calls = 0
        self.references: list[TrustedImageReference] = []
        self._content = content
        self._script = list(script or [])
        self._block_calls = tuple(block_calls)
        self.release = asyncio.Event()

    async def fetch(
        self, *, reference: TrustedImageReference, grant: ImageAccessGrant
    ) -> LoadedVisionImage:
        self.calls += 1
        self.references.append(reference)
        if self.calls in self._block_calls:
            await self.release.wait()
        if self._script:
            item = self._script.pop(0)
            if item is _DEFAULT:
                pass
            elif isinstance(item, Exception):
                raise item
            else:
                return item  # type: ignore[return-value]
        return LoadedVisionImage(
            id=str(reference.image_id),
            ordinal=reference.ordinal,
            mime_type=reference.mime_type,
            width=reference.width,
            height=reference.height,
            content=self._content,
        )


class _FakeImageVision:
    """假单次视觉依赖：声明能力，按脚本返回文本或抛受控失败。"""

    def __init__(
        self,
        *,
        outputs: list[object] | None = None,
        block_calls: tuple[int, ...] = (),
        max_output_tokens: int = _IMAGE_MAX_OUTPUT_TOKENS,
        single_request_guaranteed: bool = True,
        output_limit_enforced: bool = True,
    ) -> None:
        self.capability = VisionObservationCapability(
            max_output_tokens=max_output_tokens,
            single_request_guaranteed=single_request_guaranteed,
            output_limit_enforced=output_limit_enforced,
        )
        self.calls = 0
        self.messages: list[list[object]] = []
        self._outputs = list(outputs or [])
        self._block_calls = tuple(block_calls)
        self.release = asyncio.Event()

    async def complete_observation(self, *, messages: list[object]) -> str:
        self.calls += 1
        self.messages.append(messages)
        if self.calls in self._block_calls:
            await self.release.wait()
        if not self._outputs:
            raise AssertionError("未预期的视觉调用")
        item = self._outputs.pop(0)
        if item is _DEFAULT:
            raise AssertionError("未预期的视觉调用")
        if isinstance(item, Exception):
            raise item
        return item  # type: ignore[return-value]


class _ImageStack:
    """一组受控图片依赖与执行器构造。"""

    def __init__(
        self,
        directory: TrustedImageDirectory,
        *,
        provider_script: list[object] | None = None,
        states: dict[str, str] | None = None,
        block_access_calls: tuple[int, ...] = (),
        downloader_script: list[object] | None = None,
        block_download_calls: tuple[int, ...] = (),
        vision_outputs: list[object] | None = None,
        block_vision_calls: tuple[int, ...] = (),
        max_output_tokens: int = _IMAGE_MAX_OUTPUT_TOKENS,
        single_request_guaranteed: bool = True,
        output_limit_enforced: bool = True,
        estimator: object = None,
    ) -> None:
        self.directory = directory
        self.provider = _FakeImageProvider(
            directory, script=provider_script, states=states, block_calls=block_access_calls
        )
        self.downloader = _FakeImageDownloader(
            script=downloader_script, block_calls=block_download_calls
        )
        self.vision = _FakeImageVision(
            outputs=vision_outputs,
            block_calls=block_vision_calls,
            max_output_tokens=max_output_tokens,
            single_request_guaranteed=single_request_guaranteed,
            output_limit_enforced=output_limit_enforced,
        )
        self.estimator = estimator or ConservativeImageTokenEstimator()

    def executor(
        self,
        *,
        context: TrustedToolContext | None = None,
        budget: RunBudget | None = None,
    ) -> ReadOnlyToolExecutor:
        return _executor(
            context=context or _image_context(self.directory),
            budget=budget,
            image_provider=self.provider,
            image_downloader=self.downloader,
            image_vision=self.vision,
            image_estimator=self.estimator,
        )


def _mismatched_grant(
    reference: TrustedImageReference, request: ImageAccessRequest
) -> ImageAccessBatch:
    """整批替换成与目录元数据不一致的事实（摘要不同）。"""
    return ImageAccessBatch(
        observed_at=datetime.now(timezone.utc),
        images=(
            ImageAccessGrant(
                image_id=reference.image_id,
                ordinal=reference.ordinal,
                state="accessible",
                sha256="f" * 64,
                mime_type=reference.mime_type,
                size_bytes=reference.size_bytes,
                width=reference.width,
                height=reference.height,
                fetch_url=(
                    f"http://127.0.0.1:1/signed/{reference.image_id}"
                    if request.renew
                    else None
                ),
                url_expires_at=(
                    datetime.now(timezone.utc) + timedelta(minutes=5)
                    if request.renew
                    else None
                ),
            ),
        ),
    )


def _state_batch(
    reference: TrustedImageReference, state: str, request: ImageAccessRequest
) -> ImageAccessBatch:
    return ImageAccessBatch(
        observed_at=datetime.now(timezone.utc),
        images=(
            ImageAccessGrant(
                image_id=reference.image_id,
                ordinal=reference.ordinal,
                state=state,  # type: ignore[arg-type]
                sha256=reference.sha256,
                mime_type=reference.mime_type,
                size_bytes=reference.size_bytes,
                width=reference.width,
                height=reference.height,
                fetch_url=None,
                url_expires_at=None,
            ),
        ),
    )


def _zero_forwarding_assertions(budget: RunBudget, stack: _ImageStack) -> None:
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert stack.provider.calls == []
    assert stack.downloader.calls == 0
    assert stack.vision.calls == 0


def _chain_texts(error: BaseException) -> list[str]:
    """递归收集异常链（__cause__/__context__）上每个异常的文本与属性 repr。

    只检查 str(error) 不足以发现 raise ... from None 仍保留的 __context__；
    这里沿链遍历并展开 args 与实例属性（如 JSONDecodeError.doc、httpx 的
    request），任何一段链上出现合成标记都算泄露。
    """
    seen: set[int] = set()
    pending = [error]
    texts: list[str] = []
    while pending:
        item = pending.pop()
        if id(item) in seen:
            continue
        seen.add(id(item))
        texts.append(str(item))
        texts.append(repr(item))
        texts.append(repr(getattr(item, "args", ())))
        for value in vars(item).values():
            texts.append(repr(value))
        for attribute in ("__cause__", "__context__"):
            linked = getattr(item, attribute, None)
            if isinstance(linked, BaseException):
                pending.append(linked)
    return texts


@pytest.mark.asyncio
async def test_observe_image_without_image_dependencies_fails_closed() -> None:
    directory = _image_directory()
    budget = _budget()
    # 目录存在但四项依赖皆未接线：失败关闭，且不预留、不转发。
    executor = _executor(context=_image_context(directory), budget=budget)
    observation = await executor.execute(
        _observe_intent(directory.images), purpose="work"
    )
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0

    # 纯文字上下文（未接图片目录）同样失败关闭。
    plain = _executor(context=_context(), budget=_budget())
    observation = await plain.execute(
        _observe_intent((_image_reference(ordinal=1),)), purpose="work"
    )
    assert observation.code == "tool_dependency_unavailable"


def test_observe_image_partial_dependency_configuration_is_rejected() -> None:
    with pytest.raises(ValueError):
        ToolDependencies(
            image_access_provider=object(),
            image_downloader=object(),
        )
    with pytest.raises(ValueError):
        ToolDependencies(image_vision_dependency=object())


@pytest.mark.asyncio
async def test_observe_image_rejects_ids_outside_directory_without_forwarding() -> None:
    directory = _image_directory()
    stack = _ImageStack(directory, vision_outputs=[])
    budget = _budget()
    executor = stack.executor(budget=budget)
    outside = _image_reference(ordinal=1)
    observation = await executor.execute(
        _observe_intent((outside,)), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_access_denied"
    _zero_forwarding_assertions(budget, stack)


@pytest.mark.asyncio
async def test_observe_image_rejects_out_of_order_ids_as_invalid() -> None:
    first = _image_reference(ordinal=1)
    second = _image_reference(ordinal=2)
    directory = _image_directory((first, second))
    stack = _ImageStack(directory, vision_outputs=[])
    budget = _budget()
    executor = stack.executor(budget=budget)
    observation = await executor.execute(
        _observe_intent((second, first)), purpose="work"
    )
    assert observation.code == "tool_arguments_invalid"
    _zero_forwarding_assertions(budget, stack)


@pytest.mark.asyncio
async def test_observe_image_rejects_directory_scope_mismatch() -> None:
    directory = _image_directory()
    stack = _ImageStack(directory, vision_outputs=[])
    budget = _budget()
    executor = stack.executor(
        context=_image_context(directory, run_id=uuid4()), budget=budget
    )
    observation = await executor.execute(
        _observe_intent(directory.images), purpose="work"
    )
    assert observation.code == "tool_access_denied"
    _zero_forwarding_assertions(budget, stack)

    # 请求编号与目录不一致同样拒绝（身份绑定是四项而非三项）。
    executor = stack.executor(
        context=_image_context(directory, request_id="req-9999"), budget=budget
    )
    observation = await executor.execute(
        _observe_intent(directory.images), purpose="work"
    )
    assert observation.code == "tool_access_denied"
    _zero_forwarding_assertions(budget, stack)


@pytest.mark.asyncio
async def test_observe_image_capability_or_estimate_failure_is_precheck_only() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)

    # 能力声明不达标：预检拒绝，端点与下载器零调用、零预留。
    stack = _ImageStack(directory, single_request_guaranteed=False, vision_outputs=[])
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_dependency_unavailable"
    _zero_forwarding_assertions(budget, stack)

    # 估算非法（返回 0）：同样只做预检。
    class _ZeroEstimator:
        def estimate_image_tokens(self, *, width: int, height: int) -> int:
            return 0

    stack = _ImageStack(directory, estimator=_ZeroEstimator(), vision_outputs=[])
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_dependency_unavailable"
    _zero_forwarding_assertions(budget, stack)

    # 未声明输出上限：同样拒绝。
    stack = _ImageStack(directory, output_limit_enforced=False, vision_outputs=[])
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_dependency_unavailable"
    _zero_forwarding_assertions(budget, stack)


@pytest.mark.asyncio
async def test_observe_image_success_meters_once_and_registers_evidence() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(directory, vision_outputs=[_observation_output(*references)])
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.status == "ok"
    assert observation.replayed is False
    assert observation.evidence_id is not None
    assert observation.excerpt_complete is True
    assert [source.kind for source in observation.sources] == ["image"]
    assert stack.vision.calls == 1  # 一次尝试最多一条视觉请求
    assert stack.downloader.calls == 1
    # 三次状态确认：初始（需要下载→renew）→ 发模型前 → 登记前（均不需再签名）。
    assert stack.provider.renew_flags == [True, False, False]
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == _expected_observation_reserve(references)
    assert snapshot.in_flight_tokens == 0
    assert snapshot.tool_calls_reserved == 0
    assert snapshot.model_requests_reserved == 0
    assert executor.stats().evidence_count == 1
    assert executor.stats().real_attempts == 1

    # 模型消息只含 data URL；证据载荷与摘录不含地址、摘要或字节。
    user_content = stack.vision.messages[0][1]["content"]  # type: ignore[index]
    image_part = [part for part in user_content if part["type"] == "image_url"][0]  # type: ignore[index]
    assert image_part["image_url"]["url"].startswith("data:image/png;base64,")
    evidence = await executor.read_evidence(observation.evidence_id)
    assert "signed" not in evidence.payload_json
    assert "data:image" not in evidence.payload_json
    assert "fake-png-bytes" not in evidence.payload_json
    assert references[0].sha256 not in evidence.excerpt
    assert references[0].sha256 not in evidence.payload_json


@pytest.mark.asyncio
async def test_observe_image_replay_returns_cached_without_second_attempt() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(directory, vision_outputs=[_observation_output(*references)])
    budget = _budget()
    executor = stack.executor(budget=budget)

    first = await executor.execute(_observe_intent(references), purpose="work")
    second = await executor.execute(_observe_intent(references), purpose="work")

    # 反证锚点（重放短路）：零增量计数断言必须排在重放标志之前——重放短路
    # 被摘掉时首个失败点是这里，而不是日志或结果文本。
    assert len(stack.provider.calls) == 3  # 授权零增量
    assert stack.downloader.calls == 1  # 下载零增量
    assert stack.vision.calls == 1  # 模型零增量
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 1
    assert second.replayed is True
    assert second.evidence_id == first.evidence_id
    assert executor.stats().replay_returns == 1


@pytest.mark.asyncio
async def test_observe_image_reuses_run_bytes_for_new_target_without_download() -> None:
    references = (_image_reference(ordinal=1), _image_reference(ordinal=2))
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        vision_outputs=[
            _observation_output(*references),
            json.dumps(
                {
                    "images": [
                        {
                            "image_id": str(reference.image_id),
                            "explicit_marks": [],
                            "inferences": [f"图{reference.ordinal}拟合为平行"],
                            "uncertainties": [],
                        }
                        for reference in references
                    ]
                },
                ensure_ascii=False,
            ),
        ],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    first = await executor.execute(_observe_intent(references), purpose="work")
    second = await executor.execute(
        _observe_intent(references, target="换一个目标再观察同一批图片"),
        purpose="work",
    )

    assert first.status == "ok" and second.status == "ok"
    # 第二次是新键、新尝试：重新做三次状态确认，但字节命中缓存不再下载。
    assert len(stack.provider.calls) == 6
    assert all(call.renew is False for call in stack.provider.calls[3:])
    assert stack.downloader.calls == 2  # 首次两张图各下载一次
    assert stack.vision.calls == 2
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2
    assert snapshot.model_requests_started == 2
    assert snapshot.charged_tokens == 2 * _expected_observation_reserve(references)


@pytest.mark.asyncio
async def test_observe_image_state_change_before_model_blocks_and_discards_bytes() -> None:
    """先成功缓存→图片失效→新目标：模型零增量且缓存字节被保守丢弃。

    反证锚点：模型调用零增量断言排在状态断言之前——绕过缓存命中时的当前
    状态校验会让“已删除图片的新目标”走到模型调用，首个失败点是这里的
    vision.calls 计数断言。
    """
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        provider_script=[
            _DEFAULT,  # 第一次观察：初始访问（需要下载）
            _DEFAULT,  # 第一次观察：发模型前再确认
            _DEFAULT,  # 第一次观察：登记前再确认
            # 第二次观察（新目标）：字节已缓存不再签名，但图片已失效。
            lambda request: _state_batch(references[0], "deleted", request),
            _DEFAULT,  # 第三次观察：缓存字节已丢弃，重新签名访问
            _DEFAULT,  # 第三次观察：发模型前再确认
            _DEFAULT,  # 第三次观察：登记前再确认
        ],
        vision_outputs=[
            _observation_output(*references),
            _observation_output(*references),
        ],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    warm = await executor.execute(_observe_intent(references), purpose="work")
    assert warm.status == "ok"
    assert stack.downloader.calls == 1
    before = budget.snapshot()
    vision_before = stack.vision.calls
    evidence_before = executor.stats().evidence_count

    observation = await executor.execute(
        _observe_intent(references, target="图片失效后的新目标"), purpose="work"
    )

    # 反证锚点（首个失败点）：失效图片的新目标不得触发任何模型调用或新证据。
    assert stack.vision.calls == vision_before
    assert budget.snapshot().model_requests_started == before.model_requests_started
    assert executor.stats().evidence_count == evidence_before
    assert observation.status == "error"
    assert observation.code == "tool_access_denied"
    assert stack.downloader.calls == 1  # 已缓存字节：失效检查不产生新下载
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == before.tool_calls_started + 1
    assert snapshot.charged_tokens == before.charged_tokens  # 模型未开始：只释放模型分量
    assert snapshot.in_flight_tokens == 0

    # 状态拒绝后清掉相关字节引用：下一次尝试必须重新下载。
    retry = await executor.execute(
        _observe_intent(references, target="状态拒绝后的重新观察"), purpose="work"
    )
    assert retry.status == "ok"
    assert stack.downloader.calls == 2


@pytest.mark.asyncio
async def test_observe_image_state_change_after_model_prevents_registration() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        provider_script=[
            _DEFAULT,
            _DEFAULT,
            lambda request: _state_batch(references[0], "delete_pending", request),
        ],
        vision_outputs=[_observation_output(*references)],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.status == "error"
    assert observation.code == "tool_access_denied"
    assert stack.vision.calls == 1  # 模型确实被调用过
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == _expected_observation_reserve(references)  # 已开始恰结算一次
    assert snapshot.in_flight_tokens == 0
    assert executor.stats().evidence_count == 0  # 模型已返回也不登记成功


@pytest.mark.asyncio
async def test_observe_image_access_and_dependency_errors_are_terminal() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)

    stack = _ImageStack(
        directory, provider_script=[ImageObservationAccessDenied("not bound")]
    )
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_access_denied"
    assert len(stack.provider.calls) == 1  # 确定性失败不重试
    assert budget.snapshot().tool_calls_started == 1
    assert budget.snapshot().charged_tokens == 0

    stack = _ImageStack(
        directory, provider_script=[ImageObservationUnavailable("endpoint down")]
    )
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.status == "unavailable"
    assert observation.code == "tool_dependency_unavailable"
    assert len(stack.provider.calls) == 1

    # 端点响应与目录逐项不一致（摘要不同）：按访问拒绝处理。
    stack = _ImageStack(
        directory,
        provider_script=[lambda request: _mismatched_grant(references[0], request)],
        vision_outputs=[],
    )
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_access_denied"
    assert stack.downloader.calls == 0
    assert stack.vision.calls == 0

    # renew=true 却没有签名地址：依赖不可用（防御性，端点契约本应整批保证）。
    stack = _ImageStack(
        directory,
        provider_script=[
            lambda request: ImageAccessBatch(
                observed_at=datetime.now(timezone.utc),
                images=(
                    ImageAccessGrant(
                        image_id=references[0].image_id,
                        ordinal=references[0].ordinal,
                        state="accessible",
                        sha256=references[0].sha256,
                        mime_type=references[0].mime_type,
                        size_bytes=references[0].size_bytes,
                        width=references[0].width,
                        height=references[0].height,
                        fetch_url=None,
                        url_expires_at=None,
                    ),
                ),
            )
        ],
        vision_outputs=[],
    )
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_dependency_unavailable"
    assert stack.downloader.calls == 0


@pytest.mark.asyncio
async def test_observe_image_download_transient_retries_and_then_succeeds() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        downloader_script=[
            ImageObservationDownloadTimeout("第一次超时"),
            _DEFAULT,
        ],
        vision_outputs=[_observation_output(*references)],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.status == "ok"
    assert stack.downloader.calls == 2
    # 尝试一在下载处中断（只做了一次初始确认），尝试二完整做三次状态确认。
    assert len(stack.provider.calls) == 4
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2  # 每次尝试独立计数工具分量
    assert snapshot.model_requests_started == 1  # 第一次尝试模型未开始
    assert snapshot.charged_tokens == _expected_observation_reserve(references)
    assert snapshot.in_flight_tokens == 0


@pytest.mark.asyncio
async def test_observe_image_download_transient_exhausts_two_attempts() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        downloader_script=[
            ImageObservationDownloadTimeout("第一次超时"),
            ImageObservationDownloadTimeout("第二次超时"),
            _DEFAULT,
        ],
        vision_outputs=[],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.status == "temporary_failure"
    assert observation.code == "tool_temporary_failure"
    assert stack.downloader.calls == 2
    assert stack.vision.calls == 0
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_observe_image_vision_transient_retries_with_second_real_attempt() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        vision_outputs=[
            VisionObservationAttemptTransient("供应商限流"),
            _observation_output(*references),
        ],
    )
    # 受控瞬时失败保留缓存：第二次尝试不再下载，但完整重做状态确认与计量。
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.status == "ok"
    assert stack.vision.calls == 2
    assert stack.downloader.calls == 1  # 受控瞬时失败不清字节缓存
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 2
    assert snapshot.charged_tokens == 2 * _expected_observation_reserve(references)
    assert snapshot.in_flight_tokens == 0


@pytest.mark.asyncio
async def test_observe_image_uncontrolled_failures_are_terminal() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)

    # 裸 TimeoutError：不得推定可重试。
    stack = _ImageStack(directory, vision_outputs=[TimeoutError("裸超时")])
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_execution_failed"
    assert stack.vision.calls == 1

    # 受控局部超时（本层总时限未到）：按受控瞬时故障重试，两次用尽。
    stack = _ImageStack(
        directory,
        vision_outputs=[
            VisionObservationAttemptTimeout("局部超时"),
            VisionObservationAttemptTimeout("局部超时"),
        ],
    )
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_temporary_failure"
    assert stack.vision.calls == 2

    # 下载校验失败（摘要不符等）：确定性失败。
    stack = _ImageStack(
        directory,
        downloader_script=[ImageObservationDownloadFailed("校验失败")],
        vision_outputs=[],
    )
    budget = _budget()
    observation = await stack.executor(budget=budget).execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.code == "tool_execution_failed"
    assert stack.downloader.calls == 1  # 不重试


@pytest.mark.asyncio
async def test_observe_image_invalid_model_output_is_terminal() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(directory, vision_outputs=["not-json", "also-not-json"])
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.code == "tool_result_invalid"
    assert stack.vision.calls == 1  # 输出非法是确定性失败，不重试
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == _expected_observation_reserve(references)
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_observe_image_contract_violation_is_not_registered() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory, vision_outputs=[VisionObservationContractViolation("两次请求")]
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.code == "tool_result_invalid"
    assert executor.stats().evidence_count == 0
    assert budget.snapshot().in_flight_tokens == 0


@pytest.mark.asyncio
async def test_observe_image_selection_preserves_subset_order() -> None:
    first = _image_reference(ordinal=1)
    third = _image_reference(ordinal=3)
    directory = _image_directory((first, third))
    stack = _ImageStack(
        directory, vision_outputs=[_observation_output(first, third)]
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(
        _observe_intent((first, third)), purpose="work"
    )

    assert observation.status == "ok"
    assert stack.provider.calls[0].image_ids == (
        str(first.image_id),
        str(third.image_id),
    )
    assert [reference.ordinal for reference in stack.downloader.references] == [1, 3]
    user_text = stack.vision.messages[0][1]["content"][0]["text"]  # type: ignore[index]
    assert user_text.index(str(first.image_id)) < user_text.index(str(third.image_id))


@pytest.mark.asyncio
async def test_observe_image_cancellation_settles_started_request_once() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        vision_outputs=[_observation_output(*references)],
        block_vision_calls=(1,),
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    task = asyncio.create_task(
        executor.execute(_observe_intent(references), purpose="work")
    )
    await _wait_until(lambda: stack.vision.calls == 1)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task

    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == _expected_observation_reserve(references)  # 恰一次结算
    assert snapshot.in_flight_tokens == 0
    assert snapshot.closed_reason == "closed"
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_observe_image_aclose_is_local_idempotent_and_blocks_late_results() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        vision_outputs=[_observation_output(*references)],
        block_vision_calls=(1,),
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    task = asyncio.create_task(
        executor.execute(_observe_intent(references), purpose="work")
    )
    await _wait_until(lambda: stack.vision.calls == 1)
    await executor.aclose()
    await executor.aclose()  # 幂等
    stack.vision.release.set()  # 迟到结果不得登记
    late = await task
    assert late.status == "error"
    assert late.code == "tool_execution_failed"  # 关闭后迟到的模型结果不登记
    assert stack.downloader.calls == 1
    assert executor.stats().evidence_count == 0
    assert executor.stats().stored_bytes == 0
    # 本地关闭不关闭共享预算：预算本身仍可用且未因 aclose 关闭。
    assert budget.snapshot().closed_reason is None
    # 关闭后不能重新执行，也不返回缓存证据。
    observation = await executor.execute(
        _observe_intent(references), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    with pytest.raises(ToolReadError) as read_error:
        await executor.read_evidence("ev-anything-000001")
    assert read_error.value.code == "tool_evidence_not_found"


@pytest.mark.asyncio
async def test_observe_image_aclose_during_download_discards_late_bytes() -> None:
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        block_download_calls=(1,),
        vision_outputs=[_observation_output(*references)],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    task = asyncio.create_task(
        executor.execute(_observe_intent(references), purpose="work")
    )
    await _wait_until(lambda: stack.downloader.calls == 1)
    await executor.aclose()
    stack.downloader.release.set()
    observation = await task  # 关闭后的迟到字节不登记、不重填缓存、不再做状态确认

    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert len(stack.provider.calls) == 1  # 关闭后没有任何后续访问
    assert stack.vision.calls == 0
    assert executor.stats().evidence_count == 0
    assert executor.stats().stored_bytes == 0
    assert budget.snapshot().closed_reason is None  # 本地关闭不影响共享预算


@pytest.mark.asyncio
async def test_observe_image_aclose_during_access_wait_blocks_new_io() -> None:
    """授权等待期间本地关闭：授权返回后不得启动新下载、模型调用或证据。

    事件屏障：访问调用被阻塞，关闭执行器后才放行返回值；授权返回后的
    关闭与运行终态检查点必须拦在下载与模型之前。
    """
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        block_access_calls=(1,),
        vision_outputs=[_observation_output(*references)],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    task = asyncio.create_task(
        executor.execute(_observe_intent(references), purpose="work")
    )
    await _wait_until(lambda: len(stack.provider.calls) == 1)
    await executor.aclose()
    stack.provider.release.set()  # 授权在关闭之后才返回
    observation = await task

    assert stack.downloader.calls == 0  # 关闭后不启动新下载
    assert stack.vision.calls == 0  # 关闭后不启动模型调用
    assert len(stack.provider.calls) == 1  # 关闭后不再发起任何访问
    assert executor.stats().evidence_count == 0
    assert executor.stats().stored_bytes == 0
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    # 未开始的模型预留正常释放；共享预算不因本地 aclose 被关闭。
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0
    assert snapshot.closed_reason is None


@pytest.mark.asyncio
async def test_observe_image_access_denied_discards_cached_bytes() -> None:
    """访问层直接拒绝（无逐图事实）：保守丢弃本次所选图片的缓存字节。"""
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        provider_script=[
            _DEFAULT,  # 第一次观察：初始访问
            _DEFAULT,  # 第一次观察：发模型前再确认
            _DEFAULT,  # 第一次观察：登记前再确认
            ImageObservationAccessDenied("not bound"),  # 新目标：访问层直接拒绝
            _DEFAULT,  # 第三次观察：缓存已丢弃，重新签名访问
            _DEFAULT,  # 第三次观察：发模型前再确认
            _DEFAULT,  # 第三次观察：登记前再确认
        ],
        vision_outputs=[
            _observation_output(*references),
            _observation_output(*references),
        ],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    warm = await executor.execute(_observe_intent(references), purpose="work")
    assert warm.status == "ok"
    assert stack.downloader.calls == 1
    assert executor.stats().evidence_count == 1

    denied = await executor.execute(
        _observe_intent(references, target="被拒绝的新目标"), purpose="work"
    )

    # 拒绝发生在模型与下载之前：两个计数零增量。
    assert stack.vision.calls == 1
    assert stack.downloader.calls == 1
    assert len(stack.provider.calls) == 4
    assert denied.status == "error"
    assert denied.code == "tool_access_denied"
    assert executor.stats().evidence_count == 1

    # 缓存字节已在拒绝时丢弃：下一个新目标必须重新下载。
    again = await executor.execute(
        _observe_intent(references, target="拒绝后的重新观察"), purpose="work"
    )
    assert again.status == "ok"
    assert stack.downloader.calls == 2
    assert executor.stats().evidence_count == 2


@pytest.mark.asyncio
async def test_observe_image_controlled_access_timeout_allows_one_retry() -> None:
    """受控局部超时按受控局部故障处理：最多两次真实尝试，每次独立计数。"""
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        provider_script=[
            ImageObservationAccessTimeout("local timeout"),
            _DEFAULT,  # 重试：初始访问
            _DEFAULT,  # 重试：发模型前再确认
            _DEFAULT,  # 重试：登记前再确认
        ],
        vision_outputs=[_observation_output(*references)],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert observation.status == "ok"
    assert len(stack.provider.calls) == 4  # 尝试一 1 次 + 尝试二 3 次状态确认
    assert stack.downloader.calls == 1
    assert stack.vision.calls == 1
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2  # 两次真实尝试各自重新准入
    assert snapshot.model_requests_started == 1


@pytest.mark.asyncio
async def test_observe_image_controlled_access_timeout_exhausts_attempts() -> None:
    """两次都局部超时：按尝试上限终止为临时失败，不进行第三次调用。"""
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        provider_script=[
            ImageObservationAccessTimeout("local timeout"),
            ImageObservationAccessTimeout("local timeout"),
            ImageObservationAccessTimeout("local timeout"),  # 不应被消费
        ],
        vision_outputs=[_observation_output(*references)],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)

    observation = await executor.execute(_observe_intent(references), purpose="work")

    assert len(stack.provider.calls) == 2  # 恰好两次真实尝试
    assert stack.downloader.calls == 0
    assert stack.vision.calls == 0
    assert observation.status == "temporary_failure"
    assert observation.code == "tool_temporary_failure"
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0


@pytest.mark.asyncio
async def test_observe_image_access_wait_shorter_than_local_limit_ends_at_deadline() -> None:
    """外层剩余总时间不足两秒：授权等待由运行截止时间中断，按 deadline_reached 结束。

    两秒总局部期限不是唯一计时器：剩余总时间更短时外层先到期，必须继续走既有
    deadline_reached（不是可重试的局部故障），且未开始的模型预留要释放。
    """
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(directory, block_access_calls=(1,))
    budget = _budget(deadline=0.3)  # 剩余 0.3 秒 < 两秒局部期限
    executor = stack.executor(budget=budget)

    with pytest.raises(RunBudgetError) as error:
        await asyncio.wait_for(
            executor.execute(_observe_intent(references), purpose="work"), timeout=2.0
        )
    assert error.value.code == "deadline_reached"  # 不是局部故障，也不是普通临时故障
    assert len(stack.provider.calls) == 1  # 唯一一次访问等待被截止时间取消，没有重试
    assert stack.downloader.calls == 0
    assert stack.vision.calls == 0
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0  # 未开始的模型预留已释放
    assert executor.stats().evidence_count == 0
    stack.provider.release.set()
    await asyncio.sleep(0.01)
    assert len(stack.provider.calls) == 1  # 退出后不再转发


@pytest.mark.asyncio
async def test_observe_image_cancellation_during_access_wait_propagates_without_retry() -> None:
    """外部取消发生在授权等待中：取消原样传播、不重试、未开始的模型预留释放。"""
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(directory, block_access_calls=(1,))
    budget = _budget()
    executor = stack.executor(budget=budget)

    task = asyncio.create_task(
        executor.execute(_observe_intent(references), purpose="work")
    )
    await _wait_until(lambda: len(stack.provider.calls) == 1)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task

    assert len(stack.provider.calls) == 1  # 取消不是可重试故障：没有第二次尝试
    assert stack.downloader.calls == 0
    assert stack.vision.calls == 0
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0  # 未开始的模型预留已释放
    assert executor.stats().evidence_count == 0
    stack.provider.release.set()
    await asyncio.sleep(0.01)
    assert len(stack.provider.calls) == 1  # 取消后不再转发


@pytest.mark.asyncio
async def test_observe_image_vision_boundary_error_chain_is_isolated() -> None:
    """视觉边界：依赖侧异常携带合成标记时，转换后的错误链不得残留标记。"""
    references = (_image_reference(ordinal=1),)
    directory = _image_directory(references)
    stack = _ImageStack(
        directory,
        vision_outputs=[
            RuntimeError(f"{_SIGNED_URL_MARKER} {_SECRET_MARKER}"),
        ],
    )
    budget = _budget()
    executor = stack.executor(budget=budget)
    intent = _observe_intent(references)
    parsed = executor._parse_arguments("observe_image", intent.arguments)

    with pytest.raises(_DeterministicAttemptFailure) as caught:
        await executor._run_observe_image(parsed, "work", record=_KeyRecord())

    assert caught.value.observation.code == "tool_execution_failed"
    for text in _chain_texts(caught.value):
        assert _SIGNED_URL_MARKER not in text
        assert _SECRET_MARKER not in text


# ---------------------------------------------------------------------------
# 按需加载（任务 5）：容量、共享预算与计量、升级、失败零占位
# ---------------------------------------------------------------------------


def _skill_executor(
    *,
    path: str = "simple_workflow",
    context: TrustedToolContext | None = None,
    budget: RunBudget | None = None,
    **overrides: object,
) -> tuple[ReadOnlyToolExecutor, RunSkillState]:
    chosen_context = context if context is not None else _context()
    state = RunSkillState(run_id=chosen_context.run_id, path=path)  # type: ignore[arg-type]
    executor = _executor(
        context=chosen_context,  # type: ignore[arg-type]
        budget=budget,
        skill_state=state,
        **overrides,
    )
    return executor, state


@pytest.mark.asyncio
async def test_first_skill_load_counts_exactly_one_tool_and_zero_models() -> None:
    budget = _budget()
    executor, state = _skill_executor(budget=budget)
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert observation.status == "ok"
    assert observation.code is None
    assert observation.replayed is False
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0
    stats = executor.stats()
    assert stats.evidence_count == 1
    assert stats.real_attempts == 1
    assert stats.replay_returns == 0
    assert state.loaded_count == 1
    loaded = state.loaded_skill("algebra")
    assert loaded is not None
    assert loaded.evidence_id == observation.evidence_id
    assert observation.excerpt_complete is True
    assert observation.omitted_items == 0
    assert observation.excerpt == loaded.rendered_text


@pytest.mark.asyncio
async def test_skill_replay_returns_same_evidence_with_zero_increments() -> None:
    budget = _budget()
    executor, state = _skill_executor(budget=budget)
    intent = _intent("load_skill", {"skill_id": "algebra"})
    first = await executor.execute(intent, purpose="work")
    second = await executor.execute(intent, purpose="work")
    assert second.replayed is True
    assert second.evidence_id == first.evidence_id
    assert second.status == "ok"
    assert second.sources == first.sources
    assert second.excerpt == first.excerpt
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    stats = executor.stats()
    assert stats.evidence_count == 1
    assert stats.real_attempts == 1
    assert stats.replay_returns == 1
    assert state.loaded_count == 1


@pytest.mark.asyncio
async def test_skill_load_payload_and_sources_mark_method_guidance() -> None:
    executor, state = _skill_executor()
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="work"
    )
    loaded = state.loaded_skill("geometry")
    assert loaded is not None
    assert observation.evidence_id is not None
    evidence = await executor.read_evidence(observation.evidence_id)
    payload = json.loads(evidence.payload_json)
    assert payload["is_factual_evidence"] is False
    assert payload["skill_id"] == "geometry"
    assert payload["version"] == "1"
    assert payload["rendered_text"] == loaded.rendered_text
    assert payload["estimated_tokens"] == loaded.estimated_tokens
    assert set(payload) == {
        "skill_id",
        "version",
        "rendered_text",
        "estimated_tokens",
        "is_factual_evidence",
    }
    assert evidence.sources == (
        ToolSource(
            kind="skill",
            identifier="geometry",
            source_type="skill_guidance",
            version="1",
        ),
    )
    assert evidence.tool_name == "load_skill"
    assert evidence.excerpt == loaded.rendered_text  # 完整摘录：只装一份正文
    assert executor.stats().stored_bytes == evidence.payload_bytes


@pytest.mark.asyncio
async def test_skill_load_touches_no_external_dependency() -> None:
    pool = _ScriptedPool([])  # 空脚本池：任何数据库调用都会立即断言失败
    embedding = _FakeEmbedding()
    budget = _budget()
    executor, state = _skill_executor(budget=budget, pool=pool, embedding=embedding)
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "physics_modeling"}), purpose="work"
    )
    assert observation.status == "ok"
    assert pool.calls == []
    assert embedding.calls == 0
    assert budget.snapshot().model_requests_started == 0
    assert state.loaded_count == 1


@pytest.mark.asyncio
async def test_agent_capacity_first_two_skills_load() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="agent", budget=budget)
    first = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    second = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="work"
    )
    assert first.status == "ok"
    assert second.status == "ok"
    assert state.loaded_count == 2
    assert state.is_loaded("algebra") is True
    assert state.is_loaded("geometry") is True
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 2
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert executor.stats().evidence_count == 2


@pytest.mark.asyncio
async def test_agent_capacity_third_skill_is_rejected_with_zero_increments() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="agent", budget=budget)
    await executor.execute(_intent("load_skill", {"skill_id": "algebra"}), purpose="work")
    await executor.execute(_intent("load_skill", {"skill_id": "geometry"}), purpose="work")
    assert state.loaded_count == 2  # 反证锚点①：先断言实际占槽数，再断言错误码
    stats_before = executor.stats()
    budget_before = budget.snapshot()
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "physics_modeling"}), purpose="work"
    )
    assert state.loaded_count == 2
    assert state.is_loaded("physics_modeling") is False
    assert executor.stats() == stats_before
    budget_after = budget.snapshot()
    assert budget_after.tool_calls_started == budget_before.tool_calls_started == 2
    assert budget_after.model_requests_started == 0
    assert observation.status == "error"
    assert observation.code == "tool_access_denied"
    assert observation.replayed is False


@pytest.mark.asyncio
async def test_simple_path_second_skill_refused_then_upgrade_recovers() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="simple_workflow", budget=budget)
    first = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert first.status == "ok"
    refused = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="work"
    )
    assert refused.status == "error"
    assert refused.code == "tool_access_denied"
    assert refused.replayed is False
    assert state.loaded_count == 1
    assert state.is_loaded("geometry") is False
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1  # 容量拒绝零预留
    assert snapshot.model_requests_started == 0
    stats_before = executor.stats()
    # 动态拒绝不缓存：同参数再次请求仍是拒绝而不是重放。
    repeated = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="work"
    )
    assert repeated.replayed is False
    assert repeated.code == "tool_access_denied"
    assert executor.stats() == stats_before
    # 可信升级：同一执行器、同一状态、同一预算；重复升级幂等。
    assert await executor.upgrade_execution_path("agent") == "agent"
    agent_snapshot = state.snapshot()
    assert await executor.upgrade_execution_path("agent") == "agent"
    assert state.snapshot() == agent_snapshot
    # 原加载对象与证据不变；升级不计工具与模型。
    original = state.loaded_skill("algebra")
    assert original is not None
    assert original.evidence_id == first.evidence_id
    assert budget.snapshot().tool_calls_started == 1
    second = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="work"
    )
    assert second.status == "ok"
    assert second.replayed is False
    assert second.evidence_id != first.evidence_id
    assert state.loaded_count == 2
    budget_after = budget.snapshot()
    assert budget_after.tool_calls_started == 2
    assert budget_after.model_requests_started == 0
    # 升级后总数上限是 2：第三份仍拒绝。
    third = await executor.execute(
        _intent("load_skill", {"skill_id": "physics_modeling"}), purpose="work"
    )
    assert third.code == "tool_access_denied"
    assert state.loaded_count == 2


@pytest.mark.asyncio
async def test_verification_purpose_does_not_add_slots_or_bypass_capacity() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="simple_workflow", budget=budget)
    first = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert first.status == "ok"
    # 同参数在核查用途下同键重放：零增量、不产生新证据。
    replay = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="verification"
    )
    assert replay.replayed is True
    assert replay.evidence_id == first.evidence_id
    # 核查用途不额外赠送策略槽位：第二份仍被容量拒绝且零计量。
    refused = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="verification"
    )
    assert refused.code == "tool_access_denied"
    assert state.loaded_count == 1
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0


@pytest.mark.asyncio
async def test_invalid_skill_arguments_are_rejected_without_increments() -> None:
    budget = _budget()
    embedding = _FakeEmbedding()
    executor, state = _skill_executor(budget=budget, embedding=embedding)
    cases: list[dict[str, object]] = [
        {"skill_id": "Algebra"},
        {"skill_id": " algebra"},
        {"skill_id": "algebra "},
        {"skill_id": "algebra.md"},
        {"skill_id": "math/algebra"},
        {"skill_id": "../algebra"},
        {"skill_id": "https://example.invalid/algebra"},
        {"skill_id": 1},
        {"skill_id": True},
        {"skill_id": None},
        {"skill_id": ["algebra"]},
        {"skill_id": ""},
        {},
        {"skill_id": "algebra", "path": "agent"},
        {"skill_id": "algebra", "version": "2"},
        {"skill_id": "algebra", "body": "x"},
        {"skill_id": "algebra", "max_skills": 2},
        {"skill_id": "algebra", "force": True},
        {"skill_id": "algebra", "reset": True},
    ]
    for arguments in cases:
        observation = await executor.execute(
            _intent("load_skill", arguments), purpose="work"
        )
        assert observation.code == "tool_arguments_invalid", arguments
        assert observation.replayed is False
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert embedding.calls == 0
    assert executor.stats().evidence_count == 0
    assert state.loaded_count == 0


@pytest.mark.asyncio
async def test_skill_registration_failure_keeps_confirmed_tool_count_and_no_slot(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    monkeypatch.setattr(tool_executor_module, "MAX_TOOL_RESULT_JSON_BYTES", 1)
    budget = _budget()
    executor, state = _skill_executor(budget=budget)
    intent = _intent("load_skill", {"skill_id": "algebra"})
    observation = await executor.execute(intent, purpose="work")
    assert observation.status == "error"
    assert observation.code == "tool_result_too_large"
    assert observation.replayed is False
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1  # 已确认执行：如实保留，不伪装零执行
    assert snapshot.model_requests_started == 0
    stats = executor.stats()
    assert stats.evidence_count == 0
    assert stats.stored_bytes == 0
    assert state.loaded_count == 0  # 登记失败不占槽
    assert executor._pending_skill_load is None
    replay = await executor.execute(intent, purpose="work")
    assert replay.replayed is True
    assert replay.code == "tool_result_too_large"
    assert state.loaded_count == 0
    assert budget.snapshot().tool_calls_started == 1


@pytest.mark.asyncio
async def test_validate_failure_is_deterministic_with_zero_residue() -> None:
    budget = _budget()
    context = _context()

    class _RejectingState(RunSkillState):
        def validate_load(self, loaded: LoadedSkill) -> None:
            super().validate_load(loaded)
            raise SkillLoadRejected("测试注入：目录外候选")

    state = _RejectingState(run_id=context.run_id, path="simple_workflow")
    executor = _executor(context=context, budget=budget, skill_state=state)
    intent = _intent("load_skill", {"skill_id": "algebra"})
    observation = await executor.execute(intent, purpose="work")
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert observation.replayed is False
    stats = executor.stats()
    assert stats.evidence_count == 0
    assert stats.stored_bytes == 0
    assert stats.replay_returns == 0
    assert state.loaded_count == 0
    assert executor._pending_skill_load is None
    assert budget.snapshot().tool_calls_started == 1  # 已确认开始：如实保留
    # 确定性失败进入同键终态缓存：重复请求是失败重放，不出现成功重放。
    replay = await executor.execute(intent, purpose="work")
    assert replay.replayed is True
    assert replay.code == "tool_execution_failed"
    assert state.loaded_count == 0
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_post_confirm_deadline_keeps_started_tool_count() -> None:
    tick = [0.0]
    budget = RunBudget(
        deadline=10.0,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        monotonic_clock=lambda: tick[0],
    )
    context = _context()

    class _AdvancingState(RunSkillState):
        def validate_load(self, loaded: LoadedSkill) -> None:
            super().validate_load(loaded)
            tick[0] = 20.0  # 确认开始之后确定性推过 deadline（无 sleep）

    state = _AdvancingState(run_id=context.run_id, path="simple_workflow")
    executor = _executor(context=context, budget=budget, skill_state=state)
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(
            _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
        )
    assert error.value.code == "deadline_reached"
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1  # 已开始的真实工具计数不撤销
    assert snapshot.model_requests_started == 0
    stats = executor.stats()
    assert stats.evidence_count == 0
    assert stats.stored_bytes == 0
    assert stats.replay_returns == 0
    assert state.loaded_count == 0
    assert executor._pending_skill_load is None


@pytest.mark.asyncio
async def test_skill_load_is_refused_when_executor_closed() -> None:
    budget = _budget()
    executor, state = _skill_executor(budget=budget)
    await executor.aclose()
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert observation.status == "error"
    assert observation.code == "tool_execution_failed"
    assert observation.replayed is False
    assert state.loaded_count == 0
    assert budget.snapshot().tool_calls_started == 0
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_skill_load_is_refused_by_budget_terminal_and_deadline() -> None:
    budget = _budget()
    executor, state = _skill_executor(budget=budget)
    budget.close()
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(
            _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
        )
    assert error.value.code == "budget_closed"
    assert state.loaded_count == 0
    assert executor.stats().evidence_count == 0

    deadline_budget = _budget(deadline=0.0)
    deadline_executor, deadline_state = _skill_executor(budget=deadline_budget)
    with pytest.raises(RunBudgetError) as deadline_error:
        await deadline_executor.execute(
            _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
        )
    assert deadline_error.value.code == "deadline_reached"
    assert deadline_state.loaded_count == 0
    assert deadline_executor.stats().evidence_count == 0
    assert deadline_budget.snapshot().tool_calls_started == 0


@pytest.mark.asyncio
async def test_skill_load_respects_verification_reserve_protection() -> None:
    budget = RunBudget(
        deadline=1000.0,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=1,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        verification_reserve=VerificationReserve(model_requests=1, tool_calls=1, tokens=0),
        monotonic_clock=lambda: 0.0,
    )
    executor, state = _skill_executor(path="agent", budget=budget)
    intent = _intent("load_skill", {"skill_id": "algebra"})
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(intent, purpose="work")
    assert error.value.code == "verification_reserve_protected"
    assert state.loaded_count == 0
    assert executor.stats().evidence_count == 0
    assert budget.snapshot().tool_calls_started == 0
    # 核查用途不使用工作侧受限额度：同键重新走完整执行并成功。
    observation = await executor.execute(intent, purpose="verification")
    assert observation.status == "ok"
    assert state.loaded_count == 1
    assert budget.snapshot().tool_calls_started == 1


@pytest.mark.asyncio
async def test_skill_load_refused_when_tool_limit_reached() -> None:
    budget = RunBudget(
        deadline=1000.0,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=0,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        verification_reserve=VerificationReserve(model_requests=0, tool_calls=0, tokens=0),
        monotonic_clock=lambda: 0.0,
    )
    executor, state = _skill_executor(budget=budget)
    with pytest.raises(RunBudgetError) as error:
        await executor.execute(
            _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
        )
    assert error.value.code == "tool_call_limit_reached"
    assert state.loaded_count == 0
    assert executor.stats().evidence_count == 0
    assert budget.snapshot().tool_calls_started == 0


@pytest.mark.asyncio
async def test_pending_skill_load_never_survives_a_request() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="agent", budget=budget)
    observation = await executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert observation.status == "ok"
    assert executor._pending_skill_load is None  # 成功后已消费清空
    stale = state.loaded_skill("algebra")
    assert stale is not None
    # 注入上一次请求的残留候选：后续任何登记都不得消费它。
    executor._pending_skill_load = stale
    calc = await executor.execute(
        _intent("calculate", {"tasks": [{"operation": "simplify", "expression": "x+1"}]}),
        purpose="work",
    )
    assert calc.status == "ok"
    assert state.loaded_count == 1
    assert state.is_loaded("geometry") is False
    assert executor._pending_skill_load is None
    # 关闭退出路径同样清空。
    executor._pending_skill_load = stale
    await executor.aclose()
    closed = await executor.execute(
        _intent("load_skill", {"skill_id": "geometry"}), purpose="work"
    )
    assert closed.code == "tool_execution_failed"
    assert executor._pending_skill_load is None
    assert state.loaded_count == 1


def test_skill_state_binding_guards_and_takeover() -> None:
    # 错类型：依赖层构造即拒绝。
    with pytest.raises(ValueError):
        ToolDependencies(skill_state={"run_id": "x"})
    # 错运行绑定：执行器构造即拒绝，且不占住状态。
    context = _context()
    bound = RunSkillState(run_id=context.run_id, path="simple_workflow")
    with pytest.raises(ValueError):
        ReadOnlyToolExecutor(
            context=_context(),  # 不同运行
            budget=_budget(),
            dependencies=ToolDependencies(skill_state=bound),
        )
    assert bound.loaded_count == 0
    # 正确绑定可以接管；一对一：第二个执行器构造被拒绝。
    executor = _executor(context=context, skill_state=bound)
    with pytest.raises(ValueError):
        _executor(context=context, skill_state=bound)
    assert bound.loaded_count == 0
    assert executor.stats().evidence_count == 0


@pytest.mark.asyncio
async def test_upgrade_execution_path_guards_and_zero_budget_increments() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="simple_workflow", budget=budget)
    before = state.snapshot()
    assert await executor.upgrade_execution_path("agent") == "agent"
    after = state.snapshot()
    assert after.path == "agent"
    assert after.loaded == before.loaded
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0  # 升级不算工具／模型请求
    assert snapshot.model_requests_started == 0
    # 非法与降级目标：拒绝且状态不变。
    frozen = state.snapshot()
    for target in ("simple_workflow", "unknown", 1, None):
        with pytest.raises(ValueError):
            await executor.upgrade_execution_path(target)  # type: ignore[arg-type]
        assert state.snapshot() == frozen
    # 未接线：拒绝。
    plain = _executor()
    with pytest.raises(ValueError):
        await plain.upgrade_execution_path("agent")
    # 已关闭：拒绝且状态不变。
    await executor.aclose()
    with pytest.raises(ValueError):
        await executor.upgrade_execution_path("agent")
    assert state.snapshot() == frozen
    # 预算终态与截止时间：以预算错误结束，状态不变。
    terminal_budget = _budget()
    terminal_executor, terminal_state = _skill_executor(budget=terminal_budget)
    terminal_budget.close()
    terminal_frozen = terminal_state.snapshot()
    with pytest.raises(RunBudgetError) as error:
        await terminal_executor.upgrade_execution_path("agent")
    assert error.value.code == "budget_closed"
    assert terminal_state.snapshot() == terminal_frozen

    deadline_budget = _budget(deadline=0.0)
    deadline_executor, deadline_state = _skill_executor(budget=deadline_budget)
    deadline_frozen = deadline_state.snapshot()
    with pytest.raises(RunBudgetError) as deadline_error:
        await deadline_executor.upgrade_execution_path("agent")
    assert deadline_error.value.code == "deadline_reached"
    assert deadline_state.snapshot() == deadline_frozen


@pytest.mark.asyncio
async def test_skill_capacity_is_isolated_per_executor_run() -> None:
    first_budget = _budget()
    first_executor, first_state = _skill_executor(budget=first_budget)
    second_budget = _budget()
    second_executor, second_state = _skill_executor(budget=second_budget)
    first_observation = await first_executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert first_observation.status == "ok"
    assert first_state.loaded_count == 1
    assert second_state.loaded_count == 0  # 无跨运行共享额度
    second_observation = await second_executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    assert second_observation.status == "ok"
    assert second_observation.evidence_id != first_observation.evidence_id
    assert first_state.loaded_count == 1
    assert second_state.loaded_count == 1
    assert first_budget.snapshot().tool_calls_started == 1
    assert second_budget.snapshot().tool_calls_started == 1


@pytest.mark.asyncio
async def test_skill_snapshot_aggregates_estimates_without_charging_tokens() -> None:
    budget = _budget()
    executor, state = _skill_executor(path="agent", budget=budget)
    await executor.execute(_intent("load_skill", {"skill_id": "algebra"}), purpose="work")
    await executor.execute(_intent("load_skill", {"skill_id": "geometry"}), purpose="work")
    snapshot = state.snapshot()
    assert [item.skill_id for item in snapshot.loaded] == ["algebra", "geometry"]
    assert snapshot.total_estimated_tokens == (
        skill_definition("algebra").estimated_tokens
        + skill_definition("geometry").estimated_tokens
    )
    budget_snapshot = budget.snapshot()
    assert budget_snapshot.charged_tokens == 0  # 加载不预扣虚构模型 token
    assert budget_snapshot.in_flight_tokens == 0


# ---------------------------------------------------------------------------
# 角色装配接线（任务 6）：只读运行绑定与加载状态快照
# ---------------------------------------------------------------------------


async def _hold_execution_lock(
    executor: ReadOnlyToolExecutor, release: asyncio.Event
) -> None:
    """占住执行锁直到放行：用于验证读取等待受剩余时限约束。"""
    async with executor._lock:
        await release.wait()


@pytest.mark.asyncio
async def test_trusted_run_binding_reports_identity_without_accounting() -> None:
    budget = _budget()
    context = _context()
    executor = _executor(context=context, budget=budget)
    binding = executor.trusted_run_binding()
    assert type(binding) is RunBinding
    assert binding.run_id == context.run_id
    assert binding.budget is budget  # 同一预算实例，不是副本
    assert binding.closed is False
    before = budget.snapshot()
    # 同步只读：持有执行锁时也能读出，不排队、不取锁、不做预留。
    await executor._lock.acquire()
    try:
        held = executor.trusted_run_binding()
        assert held.run_id == context.run_id
        assert held.budget is budget
        assert held.closed is False
    finally:
        executor._lock.release()
    assert budget.snapshot() == before  # 读取不改变任何台账计数
    # 本地关闭只反映在本视图：不关闭共享预算，身份字段不变。
    await executor.aclose()
    closed = executor.trusted_run_binding()
    assert closed.closed is True
    assert closed.run_id == context.run_id
    assert closed.budget is budget
    assert budget.snapshot() == before
    assert budget.snapshot().is_closed is False


@pytest.mark.asyncio
async def test_loaded_skill_snapshot_returns_none_when_unwired() -> None:
    budget = _budget()
    executor = _executor(budget=budget)
    # 未接线加载状态属于装配事实：如实返回 None，不是错误，也不新建状态。
    assert await executor.snapshot_loaded_skills() is None
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 0
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.in_flight_tokens == 0
    stats = executor.stats()
    assert stats.evidence_count == 0
    assert stats.real_attempts == 0


@pytest.mark.asyncio
async def test_loaded_skill_snapshot_matches_state_without_charging_tokens() -> None:
    budget = _budget()
    context = _context()
    executor, state = _skill_executor(context=context, path="agent", budget=budget)
    await executor.execute(_intent("load_skill", {"skill_id": "algebra"}), purpose="work")
    await executor.execute(_intent("load_skill", {"skill_id": "geometry"}), purpose="work")
    after_load = budget.snapshot()
    snapshot = await executor.snapshot_loaded_skills()
    assert snapshot is not None
    assert snapshot == state.snapshot()  # 与加载状态自身快照逐字段一致（冻结副本）
    assert snapshot.run_id == context.run_id
    assert snapshot.path == "agent"
    assert [item.skill_id for item in snapshot.loaded] == ["algebra", "geometry"]
    assert snapshot.total_estimated_tokens == (
        skill_definition("algebra").estimated_tokens
        + skill_definition("geometry").estimated_tokens
    )
    # 装配接线读取不计工具、不计模型、不预扣 token。
    assert budget.snapshot() == after_load
    # 本地关闭：不可再读；已加载状态与共享预算不受本地关闭影响。
    await executor.aclose()
    with pytest.raises(ValueError):
        await executor.snapshot_loaded_skills()
    assert state.loaded_count == 2
    assert budget.snapshot() == after_load


@pytest.mark.asyncio
async def test_loaded_skill_snapshot_terminal_guards_and_bounded_lock_wait() -> None:
    # 预算终态：以预算错误结束，不返回快照、不改变已加载状态。
    budget = _budget()
    executor, state = _skill_executor(budget=budget)
    await executor.execute(_intent("load_skill", {"skill_id": "algebra"}), purpose="work")
    budget.close()
    with pytest.raises(RunBudgetError) as error:
        await executor.snapshot_loaded_skills()
    assert error.value.code == "budget_closed"
    assert state.loaded_count == 1

    # 已到期：入口预检直接拒绝。
    deadline_executor, deadline_state = _skill_executor(budget=_budget(deadline=0.0))
    with pytest.raises(RunBudgetError) as deadline_error:
        await deadline_executor.snapshot_loaded_skills()
    assert deadline_error.value.code == "deadline_reached"
    assert deadline_state.loaded_count == 0
    assert deadline_executor.stats().evidence_count == 0

    # 锁等待受剩余时限：被占住时在到期后结束，不无限等待、不关闭预算、不留占锁。
    waiting_budget = _budget(deadline=0.05)
    waiting_executor, waiting_state = _skill_executor(budget=waiting_budget)
    await waiting_executor.execute(
        _intent("load_skill", {"skill_id": "algebra"}), purpose="work"
    )
    release = asyncio.Event()
    holder = asyncio.ensure_future(_hold_execution_lock(waiting_executor, release))
    await _wait_until(lambda: waiting_executor._lock.locked())
    try:
        with pytest.raises(RunBudgetError) as waiting_error:
            await waiting_executor.snapshot_loaded_skills()
        assert waiting_error.value.code == "deadline_reached"
    finally:
        release.set()
        await holder
    assert waiting_executor._lock.locked() is False
    assert waiting_state.loaded_count == 1
    assert waiting_budget.snapshot().is_closed is False
    assert waiting_budget.snapshot().tool_calls_started == 1  # 超时读取不新增工具调用

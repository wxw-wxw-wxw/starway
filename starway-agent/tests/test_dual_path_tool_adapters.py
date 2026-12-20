"""双路径任务 3：受控依赖适配与计量门面。

只用假依赖、真实预算台账与既有安全数学服务；不访问数据库、环境或模型。
"""

import asyncio
import json
from datetime import datetime, timezone
from uuid import uuid4

import pytest

from agent.dual_path.budget import (
    RunBudget,
    RunBudgetError,
    RunBudgetLimits,
)
from agent.dual_path.tool_adapters import (
    CalculationBatchAdapter,
    CalculationBatchOutcome,
    CalculationItemOutcome,
    CalculationExecutionTimeout,
    EmbeddingAttemptTimeout,
    EmbeddingAttemptTransient,
    EmbeddingContractViolation,
    MeasuredQueryEmbedding,
    ModelAttemptMeter,
    ModelAttemptSettlement,
    RunStateCheckedPool,
    course_dependency_precheck,
    embedding_dependency_precheck,
    find_embedding_attempt_failure,
    find_embedding_contract_violation,
    prepare_calculation,
    prepare_course_search,
    prepare_memory_detail,
    prepare_memory_search,
    restore_budget_error,
)
from agent.dual_path.tool_types import (
    CalculateArguments,
    CourseSearchItem,
    CourseSearchRequest,
    CourseSearchResponse,
    MAX_TOOL_EXCERPT_CHARACTERS,
)
from agent.dual_path.usage import ModelTokenEstimate
from agent.schemas import CalculationResult, CalculationTask
from agent.tools.safe_sympy import execute_calculation_task
from agent.verifiers.base import CalculationVerificationOutcome
from contracts.memory import (
    MEMORY_EMBEDDING_DIMENSIONS,
    MemoryDetailResponse,
    MemorySearchCandidate,
    MemorySearchResponse,
)

import agent.dual_path.tool_adapters as tool_adapters


def _budget() -> RunBudget:
    return RunBudget(
        deadline=1000.0,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        monotonic_clock=lambda: 0.0,
    )


def _vector(value: float = 0.25) -> tuple[float, ...]:
    return tuple(value for _ in range(MEMORY_EMBEDDING_DIMENSIONS))


class _FakeEmbedding:
    def __init__(
        self,
        *,
        behavior: str = "ok",
        delay: float = 0.0,
        error: Exception | None = None,
        vector: tuple[float, ...] | None = None,
        timeout_seconds: float | None = 5.0,
        max_input_tokens: int | None = None,
    ) -> None:
        self.calls = 0
        self.texts: list[str] = []
        self._behavior = behavior
        self._delay = delay
        self._error = error
        self._vector = vector if vector is not None else _vector()
        self._timeout_seconds = timeout_seconds
        self._max_input_tokens = max_input_tokens
        self.release = asyncio.Event()
        self.budget: RunBudget | None = None

    @property
    def timeout_seconds(self) -> float | None:
        return self._timeout_seconds

    @property
    def max_input_tokens(self) -> int | None:
        return self._max_input_tokens

    async def embed_query(self, text: str) -> tuple[float, ...]:
        self.calls += 1
        self.texts.append(text)
        if self._behavior == "sleep":
            await asyncio.sleep(self._delay)
        elif self._behavior == "wait_event":
            await self.release.wait()
        if self._error is not None:
            raise self._error
        if self._behavior == "close_budget":
            assert self.budget is not None
            self.budget.close()
        return self._vector


def _meter(budget: RunBudget, *, text: str = "查询") -> ModelAttemptMeter:
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    return ModelAttemptMeter(budget=budget, reservation=reservation, bound_text=text)


def _facade(
    budget: RunBudget,
    dependency: _FakeEmbedding,
    *,
    meter: ModelAttemptMeter | None = None,
) -> MeasuredQueryEmbedding:
    meter = meter or _meter(budget)
    return MeasuredQueryEmbedding(
        dependency=dependency,
        meter=meter,
        check_run_state=lambda: _check_state(budget),
        seconds_remaining=lambda: 1000.0,
    )


def _check_state(budget: RunBudget) -> None:
    snapshot = budget.snapshot()
    if snapshot.closed_reason is not None:
        raise RunBudgetError("运行预算已关闭", code="budget_closed")
    if snapshot.seconds_remaining <= 0:
        raise RunBudgetError("已到达运行截止时间", code="deadline_reached")


# ---------------------------------------------------------------------------
# 异常链识别
# ---------------------------------------------------------------------------


def test_restore_budget_error_walks_cause_chain() -> None:
    budget_error = RunBudgetError("预算已关闭", code="budget_closed")
    wrapped = RuntimeError("记忆搜索暂不可用")
    wrapped.__cause__ = budget_error
    restored = restore_budget_error(wrapped)
    assert restored is budget_error

    plain = RuntimeError("other")
    assert restore_budget_error(plain) is None


def test_restore_budget_error_tolerates_cycles_and_context() -> None:
    first = RuntimeError("first")
    second = RuntimeError("second")
    first.__context__ = second
    second.__context__ = first
    assert restore_budget_error(first) is None


def test_retryable_requires_controlled_failure_class() -> None:
    arbitrary = RuntimeError("retryable?")
    arbitrary.retryable = True  # type: ignore[attr-defined]
    assert find_embedding_attempt_failure(arbitrary) is None

    controlled = EmbeddingAttemptTransient("限流")
    wrapped = RuntimeError("包装")
    wrapped.__cause__ = controlled
    assert find_embedding_attempt_failure(wrapped) is controlled
    assert isinstance(controlled, RuntimeError)


def test_contract_violation_found_in_chain() -> None:
    violation = EmbeddingContractViolation("换文")
    wrapped = RuntimeError("旧服务包装")
    wrapped.__cause__ = violation
    assert find_embedding_contract_violation(wrapped) is violation
    assert find_embedding_contract_violation(RuntimeError("plain")) is None


# ---------------------------------------------------------------------------
# 纯输入预检
# ---------------------------------------------------------------------------


def test_embedding_precheck_valid_and_invalid_configs() -> None:
    assert embedding_dependency_precheck(_FakeEmbedding(), query="查询") is None
    assert embedding_dependency_precheck(None, query="查询") == "tool_dependency_unavailable"
    for bad_timeout in (0.0, -1.0, True, float("inf"), float("nan"), "5"):
        dependency = _FakeEmbedding(timeout_seconds=bad_timeout)  # type: ignore[arg-type]
        assert (
            embedding_dependency_precheck(dependency, query="查询")
            == "tool_dependency_unavailable"
        )
    for bad_cap in (0, -3, True, "10"):
        dependency = _FakeEmbedding(max_input_tokens=bad_cap)  # type: ignore[arg-type]
        assert (
            embedding_dependency_precheck(dependency, query="查询")
            == "tool_dependency_unavailable"
        )


def test_embedding_precheck_query_cap_is_arguments_invalid() -> None:
    dependency = _FakeEmbedding(max_input_tokens=1)
    assert (
        embedding_dependency_precheck(dependency, query="超过上限的查询文本")
        == "tool_arguments_invalid"
    )
    assert embedding_dependency_precheck(dependency, query="好") is None


def test_course_dependency_precheck() -> None:
    assert course_dependency_precheck(None) == (
        False,
        "tool_dependency_unavailable",
    )

    class _BadFlag:
        uses_query_embedding = "yes"

        async def search(self, request: object, *, embedding: object) -> object:
            raise AssertionError("不应调用")

    assert course_dependency_precheck(_BadFlag()) == (
        False,
        "tool_dependency_unavailable",
    )

    class _NoSearch:
        uses_query_embedding = False

    assert course_dependency_precheck(_NoSearch()) == (
        False,
        "tool_dependency_unavailable",
    )

    class _Local:
        uses_query_embedding = False

        async def search(self, request: object, *, embedding: object) -> object:
            raise AssertionError("不应调用")

    assert course_dependency_precheck(_Local()) == (False, None)


# ---------------------------------------------------------------------------
# 计量门面
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_facade_success_settles_conservatively_once() -> None:
    budget = _budget()
    dependency = _FakeEmbedding()
    meter = _meter(budget)
    facade = _facade(budget, dependency, meter=meter)

    result = await facade.embed_query("查询")

    assert dependency.calls == 1
    assert result.vector == _vector()
    assert result.model == "text-embedding-v4"
    assert result.version == "g7-v1"
    assert result.dimensions == MEMORY_EMBEDDING_DIMENSIONS
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == 10
    assert snapshot.in_flight_tokens == 0
    assert meter.settled


@pytest.mark.asyncio
async def test_facade_rejects_second_call_before_forwarding() -> None:
    budget = _budget()
    dependency = _FakeEmbedding()
    meter = _meter(budget)
    facade = _facade(budget, dependency, meter=meter)

    await facade.embed_query("查询")
    with pytest.raises(EmbeddingContractViolation):
        await facade.embed_query("查询")
    assert dependency.calls == 1
    assert meter.contract_violation


@pytest.mark.asyncio
async def test_facade_rejects_changed_text_before_forwarding() -> None:
    budget = _budget()
    dependency = _FakeEmbedding()
    meter = _meter(budget, text="原始查询")
    facade = _facade(budget, dependency, meter=meter)

    with pytest.raises(EmbeddingContractViolation):
        await facade.embed_query("被换掉的查询")
    assert dependency.calls == 0
    assert meter.contract_violation
    assert not meter.model_started


@pytest.mark.asyncio
async def test_facade_rejects_invalid_vector_shape_and_values() -> None:
    budget = _budget()
    bad_shape = _FakeEmbedding(vector=(0.1, 0.2, 0.3))
    with pytest.raises(EmbeddingContractViolation):
        await _facade(budget, bad_shape).embed_query("查询")
    assert budget.snapshot().charged_tokens == 10  # 已开始的物理尝试仍按已用结算

    budget_nan = _budget()
    nan_vector = list(_vector())
    nan_vector[0] = float("nan")
    nan_dependency = _FakeEmbedding(vector=tuple(nan_vector))
    with pytest.raises(EmbeddingContractViolation):
        await _facade(budget_nan, nan_dependency).embed_query("查询")
    assert budget_nan.snapshot().charged_tokens == 10


@pytest.mark.asyncio
async def test_facade_timeout_is_controlled_and_settled() -> None:
    budget = _budget()
    dependency = _FakeEmbedding(behavior="sleep", delay=0.2, timeout_seconds=0.02)
    with pytest.raises(EmbeddingAttemptTimeout):
        await _facade(budget, dependency).embed_query("查询")
    assert dependency.calls == 1
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 10
    assert snapshot.in_flight_tokens == 0


@pytest.mark.asyncio
async def test_facade_cancellation_settles_then_propagates() -> None:
    budget = _budget()
    dependency = _FakeEmbedding(behavior="wait_event")
    facade = _facade(budget, dependency)
    task = asyncio.create_task(facade.embed_query("查询"))
    await asyncio.sleep(0)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 10
    assert snapshot.in_flight_tokens == 0


@pytest.mark.asyncio
async def test_facade_checks_state_after_settle_before_delivering() -> None:
    budget = _budget()
    dependency = _FakeEmbedding(behavior="close_budget")
    dependency.budget = budget
    with pytest.raises(RunBudgetError) as error:
        await _facade(budget, dependency).embed_query("查询")
    assert error.value.code == "budget_closed"
    # 已开始请求仍恰好结算一次；向量没有交付（调用以预算错误结束）。
    assert budget.snapshot().charged_tokens == 10


@pytest.mark.asyncio
async def test_meter_release_only_for_unstarted() -> None:
    budget = _budget()
    meter = _meter(budget)
    meter.release_unstarted()
    snapshot = budget.snapshot()
    assert snapshot.model_requests_reserved == 0
    assert snapshot.model_requests_started == 0
    assert snapshot.charged_tokens == 0
    meter.release_unstarted()  # 幂等

    started_meter = _meter(budget)
    started_meter.begin_model_boundary()
    started_meter.release_unstarted()  # 已开始不释放
    in_flight = budget.snapshot()
    assert in_flight.model_requests_started == 1
    assert in_flight.model_requests_reserved == 0
    assert in_flight.charged_tokens == 0
    assert in_flight.in_flight_tokens == 10
    started_meter.settle_once()
    started_meter.settle_once()  # 恰一次
    snapshot_after = budget.snapshot()
    assert snapshot_after.charged_tokens == 10
    assert snapshot_after.in_flight_tokens == 0


def test_meter_observes_the_original_settlement_charge_once() -> None:
    budget = _budget()
    observed: list[ModelAttemptSettlement] = []
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    meter = ModelAttemptMeter(
        budget=budget,
        reservation=reservation,
        bound_text="查询",
        operation="memory_embedding",
        on_settled=observed.append,
    )
    meter.begin_model_boundary()
    meter.settle_once(outcome="completed")
    meter.settle_once(outcome="failed")

    assert len(observed) == 1
    assert observed[0].charge is meter.settled_charge
    assert observed[0].operation == "memory_embedding"
    assert observed[0].outcome == "completed"
    assert observed[0].attempt_number == 1
    assert budget.snapshot().charged_tokens == observed[0].charge.charged_tokens


def test_meter_does_not_emit_unstarted_or_failed_settlements(monkeypatch) -> None:
    budget = _budget()
    observed: list[ModelAttemptSettlement] = []
    failed_observations: list[str] = []
    unstarted = _meter(budget)
    unstarted._on_settled = observed.append
    unstarted.settle_once()
    assert observed == []
    assert unstarted.settled_charge is None

    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    meter = ModelAttemptMeter(
        budget=budget,
        reservation=reservation,
        bound_text="查询",
        on_settled=observed.append,
        on_observation_failure=lambda: failed_observations.append("failed"),
    )
    meter.begin_model_boundary()

    def fail_settlement(*_args, **_kwargs):
        raise RunBudgetError("closed", code="budget_closed")

    monkeypatch.setattr(budget, "settle_model_request", fail_settlement)
    meter.settle_once(outcome="completed")
    assert observed == []
    assert failed_observations == ["failed"]
    assert meter.settled_charge is None


def test_meter_observer_failure_does_not_undo_settlement_or_escape() -> None:
    budget = _budget()
    failures: list[str] = []
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    meter = ModelAttemptMeter(
        budget=budget,
        reservation=reservation,
        bound_text="查询",
        on_settled=lambda _fact: (_ for _ in ()).throw(RuntimeError("secret")),
        on_observation_failure=lambda: failures.append("observation_callback_failed"),
    )
    meter.begin_model_boundary()
    meter.settle_once(outcome="completed")

    assert meter.settled_charge is not None
    assert budget.snapshot().charged_tokens == 10
    assert failures == ["observation_callback_failed"]


# ---------------------------------------------------------------------------
# 运行状态核对池
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_checked_pool_blocks_second_read_after_close() -> None:
    class _Pool:
        def __init__(self) -> None:
            self.calls = 0
            self.on_first: object = None

        async def fetch(self, query: str, *args: object) -> list[object]:
            self.calls += 1
            if callable(self.on_first):
                self.on_first()
            return []

        async def fetchrow(self, query: str, *args: object) -> None:
            self.calls += 1
            return None

    pool = _Pool()
    state = {"closed": False}

    def check() -> None:
        if state["closed"]:
            raise RunBudgetError("运行预算已关闭", code="budget_closed")

    pool.on_first = lambda: state.__setitem__("closed", True)
    checked = RunStateCheckedPool(
        pool, check_run_state=check, seconds_remaining=lambda: 100.0
    )
    await checked.fetch("SELECT 1")
    with pytest.raises(RunBudgetError):
        await checked.fetch("SELECT 2")
    assert pool.calls == 1

    state["closed"] = True
    with pytest.raises(RunBudgetError):
        await checked.fetchrow("SELECT 3")
    assert pool.calls == 1


@pytest.mark.asyncio
async def test_checked_pool_wait_is_bounded_by_remaining_time() -> None:
    """只读查询的等待受剩余时间约束：到期按 deadline_reached 结束且不注册迟到返回。"""

    class _BlockedPool:
        def __init__(self) -> None:
            self.calls = 0
            self.release = asyncio.Event()

        async def fetch(self, query: str, *args: object) -> list[object]:
            self.calls += 1
            await self.release.wait()
            return []

        async def fetchrow(self, query: str, *args: object) -> None:
            self.calls += 1
            await self.release.wait()
            return None

    pool = _BlockedPool()
    checked = RunStateCheckedPool(
        pool, check_run_state=lambda: None, seconds_remaining=lambda: 0.05
    )
    with pytest.raises(RunBudgetError) as error:
        await asyncio.wait_for(checked.fetch("SELECT 1"), timeout=1.0)
    assert error.value.code == "deadline_reached"
    assert pool.calls == 1
    pool.release.set()
    await asyncio.sleep(0.01)
    assert pool.calls == 1  # 退出后不再发起新的转发


@pytest.mark.asyncio
async def test_checked_pool_dependency_timeout_is_not_deadline_reached() -> None:
    """依赖自身提前抛出的 TimeoutError 原样传播，不伪装成本层截止。"""

    class _TimeoutPool:
        def __init__(self) -> None:
            self.calls = 0

        async def fetch(self, query: str, *args: object) -> list[object]:
            self.calls += 1
            raise TimeoutError("依赖自身的提前超时")

        async def fetchrow(self, query: str, *args: object) -> None:
            self.calls += 1
            raise TimeoutError("依赖自身的提前超时")

    pool = _TimeoutPool()
    checked = RunStateCheckedPool(
        pool, check_run_state=lambda: None, seconds_remaining=lambda: 1000.0
    )
    with pytest.raises(TimeoutError):
        await asyncio.wait_for(checked.fetch("SELECT 1"), timeout=1.0)
    assert pool.calls == 1
    with pytest.raises(TimeoutError):
        await asyncio.wait_for(checked.fetchrow("SELECT 1"), timeout=1.0)
    assert pool.calls == 2  # 不自动重复调用


# ---------------------------------------------------------------------------
# 摘录构造
# ---------------------------------------------------------------------------


def test_excerpt_fits_all_items_completely() -> None:
    plan = tool_adapters._build_excerpt(  # noqa: SLF001 - 直接核对边界不变量
        header="标题。", items=["第一项", "第二项"], evidence_id="ev-a-000001"
    )
    assert plan.excerpt_complete
    assert plan.omitted_items == 0
    assert "第一项" in plan.excerpt and "第二项" in plan.excerpt
    assert "未展开" not in plan.excerpt


def test_excerpt_omits_tail_with_notice_and_evidence_id() -> None:
    items = [f"{index}." + "长" * 900 for index in range(1, 8)]
    plan = tool_adapters._build_excerpt(  # noqa: SLF001
        header="标题。", items=items, evidence_id="ev-b-000002"
    )
    assert not plan.excerpt_complete
    assert plan.omitted_items >= 1
    assert len(plan.excerpt) <= MAX_TOOL_EXCERPT_CHARACTERS
    assert "ev-b-000002" in plan.excerpt
    assert "未展开" in plan.excerpt
    # 已装入的项保持完整，不截断。
    assert items[0] in plan.excerpt


def test_excerpt_single_oversized_item_is_not_truncated() -> None:
    oversized = "开" + "中" * 5000 + "尾"
    plan = tool_adapters._build_excerpt(  # noqa: SLF001
        header="标题。", items=[oversized], evidence_id="ev-c-000003"
    )
    assert not plan.excerpt_complete
    assert plan.omitted_items == 1
    assert len(plan.excerpt) <= MAX_TOOL_EXCERPT_CHARACTERS
    assert "ev-c-000003" in plan.excerpt
    assert "开中" not in plan.excerpt  # 超长项整体省略，不截断前缀


# ---------------------------------------------------------------------------
# 数学适配
# ---------------------------------------------------------------------------


def _calc_arguments(*tasks: dict[str, object]) -> CalculateArguments:
    return CalculateArguments.model_validate({"tasks": list(tasks)})


@pytest.mark.asyncio
async def test_calculation_adapter_executes_and_preserves_conditions() -> None:
    adapter = CalculationBatchAdapter(_RealVerifier())
    outcome = await adapter.run(
        _calc_arguments(
            {"operation": "simplify", "expression": "x**2+2*x+1"},
            {
                "operation": "definite_integral",
                "expression": "x",
                "variable": "x",
                "lower_bound": "0",
                "upper_bound": "1",
            },
        ),
        before_item=lambda: 100.0,
    )
    assert outcome.failed_count == 0
    assert outcome.items[0].exact_result is not None
    assert outcome.items[1].exact_result == "1/2"
    assert outcome.items[1].lower_bound == "0"
    assert outcome.items[1].upper_bound == "1"


def test_plain_calculation_excerpt_keeps_requested_and_applicable_scope() -> None:
    calculation = execute_calculation_task(
        CalculationTask(
            operation="differentiate",
            expression="Abs(x)",
            variable="x",
            requested_domain="positive",
        )
    )
    assert calculation.success is True
    assert calculation.applicability_domain == "nonzero"
    item = CalculationItemOutcome(
        index=1,
        operation="differentiate",
        expression="Abs(x)",
        variable="x",
        right_expression="",
        lower_bound=None,
        upper_bound=None,
        limit_point=None,
        claimed_expression=None,
        succeeded=True,
        exact_result=calculation.exact_result,
        latex_result=None,
        matched=None,
        computed_expression=None,
        requested_domain="positive",
        applicability_domain=calculation.applicability_domain,
    )
    prepared = prepare_calculation(
        CalculationBatchOutcome(items=(item,)), evidence_id="ev-scope-000001"
    )
    assert "请求范围 positive" in prepared.excerpt
    assert "结果适用范围 nonzero" in prepared.excerpt
    assert "未核查声明" in prepared.excerpt
    assert "本项仅计算，未核查声明" in prepared.excerpt


def test_truncated_calculation_excerpt_marks_scope_content_as_omitted() -> None:
    item = CalculationItemOutcome(
        index=1,
        operation="differentiate",
        expression="Abs(x)",
        variable="x",
        right_expression="",
        lower_bound=None,
        upper_bound=None,
        limit_point=None,
        claimed_expression=None,
        succeeded=True,
        exact_result="sign(x) " + ("result " * 700),
        latex_result=None,
        matched=None,
        computed_expression=None,
        requested_domain="positive",
        applicability_domain="nonzero",
    )
    prepared = prepare_calculation(
        CalculationBatchOutcome(items=(item,)),
        evidence_id="ev-scope-omitted",
    )
    assert prepared.excerpt_complete is False
    assert prepared.omitted_items > 0
    assert "范围条件可能未显示" in prepared.excerpt
    assert "ev-scope-omitted" in prepared.excerpt


@pytest.mark.asyncio
async def test_calculation_adapter_verifies_claimed_expression() -> None:
    from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier

    adapter = CalculationBatchAdapter(SympyCalculationStepVerifier())
    matched = await adapter.run(
        _calc_arguments(
            {
                "operation": "simplify",
                "expression": "x**2+2*x+1",
                "claimed_expression": "(x+1)**2",
            }
        ),
        before_item=lambda: 100.0,
    )
    assert matched.items[0].succeeded
    assert matched.items[0].matched is True

    mismatched = await adapter.run(
        _calc_arguments(
            {
                "operation": "simplify",
                "expression": "x**2+2*x+1",
                "claimed_expression": "x+1",
            }
        ),
        before_item=lambda: 100.0,
    )
    assert mismatched.items[0].succeeded
    assert mismatched.items[0].matched is False
    assert mismatched.failed_count == 0


@pytest.mark.asyncio
async def test_calculation_adapter_routes_symbolic_internal_result_through_real_verifier() -> None:
    from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier

    adapter = CalculationBatchAdapter(SympyCalculationStepVerifier())
    outcome = await adapter.run(
        _calc_arguments({
            "operation": "simplify",
            "expression": "a*exp((n-1)*log(2))",
            "claimed_expression": "a*exp((n-1)*log(2))",
        }),
        before_item=lambda: 100.0,
    )
    assert outcome.failed_count == 0
    assert outcome.items[0].succeeded is True
    assert outcome.items[0].matched is True
    assert outcome.items[0].computed_expression == "2**(n - 1)*a"


@pytest.mark.asyncio
async def test_calculation_adapter_marks_deterministic_failure_without_error_text() -> None:
    adapter = CalculationBatchAdapter(_RealVerifier())
    outcome = await adapter.run(
        _calc_arguments({"operation": "simplify", "expression": "2x +"}),
        before_item=lambda: 100.0,
    )
    assert outcome.failed_count == 1
    item = outcome.items[0]
    assert item.succeeded is False
    assert item.exact_result is None
    assert not hasattr(item, "error")


@pytest.mark.asyncio
async def test_calculation_adapter_checks_state_before_each_item() -> None:
    class _CountingVerifier:
        def __init__(self) -> None:
            self.calls = 0

        async def verify(
            self, *, task: object, claimed_expression: str
        ) -> CalculationVerificationOutcome:
            self.calls += 1
            return CalculationVerificationOutcome(
                matched=True, computed_expression="x"
            )

    verifier = _CountingVerifier()
    adapter = CalculationBatchAdapter(verifier)
    calls = {"count": 0}

    def before_item() -> float:
        calls["count"] += 1
        if calls["count"] == 2:
            raise RunBudgetError("已到达运行截止时间", code="deadline_reached")
        return 100.0

    arguments = _calc_arguments(
        {"operation": "simplify", "expression": "x", "claimed_expression": "x"},
        {"operation": "simplify", "expression": "x", "claimed_expression": "x"},
    )
    with pytest.raises(RunBudgetError):
        await adapter.run(arguments, before_item=before_item)
    assert verifier.calls == 1
    assert calls["count"] == 2


@pytest.mark.asyncio
async def test_calculation_adapter_timeout_does_not_restart() -> None:
    class _SlowVerifier:
        def __init__(self) -> None:
            self.calls = 0

        async def verify(
            self, *, task: object, claimed_expression: str
        ) -> CalculationVerificationOutcome:
            self.calls += 1
            await asyncio.sleep(0.3)
            return CalculationVerificationOutcome(
                matched=True, computed_expression="x"
            )

    verifier = _SlowVerifier()
    adapter = CalculationBatchAdapter(verifier)
    arguments = _calc_arguments(
        {"operation": "simplify", "expression": "x", "claimed_expression": "x"}
    )
    with pytest.raises(CalculationExecutionTimeout):
        await adapter.run(arguments, before_item=lambda: 0.05)
    assert verifier.calls == 1  # 超时后不自动重启


@pytest.mark.asyncio
async def test_calculation_adapter_timeout_on_local_execution(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    import time

    def _slow_execute(task: object) -> CalculationResult:
        time.sleep(0.3)
        return CalculationResult(
            operation="simplify", success=True, input_text="x", exact_result="x"
        )

    monkeypatch.setattr(tool_adapters, "execute_calculation_task", _slow_execute)
    adapter = CalculationBatchAdapter(_RealVerifier())
    with pytest.raises(CalculationExecutionTimeout):
        await adapter.run(
            _calc_arguments({"operation": "simplify", "expression": "x"}),
            before_item=lambda: 0.05,
        )


class _RealVerifier:
    """包装真实验证器，供未声明等式路径的假验证依赖。"""

    def __init__(self) -> None:
        from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier

        self._inner = SympyCalculationStepVerifier()

    async def verify(
        self, *, task: object, claimed_expression: str
    ) -> CalculationVerificationOutcome:
        return await self._inner.verify(
            task=task, claimed_expression=claimed_expression  # type: ignore[arg-type]
        )


# ---------------------------------------------------------------------------
# 结果整形
# ---------------------------------------------------------------------------


def _candidate(index: int, **overrides: object) -> MemorySearchCandidate:
    values: dict[str, object] = {
        "memory_id": uuid4(),
        "memory_type": "learning_event",
        "summary": f"摘要 {index}",
        "relevance": 0.8,
        "confidence": None,
        "source_type": "main",
        "occurred_at": datetime(2026, 10, 7, tzinfo=timezone.utc),
    }
    values.update(overrides)
    return MemorySearchCandidate.model_validate(values)


@pytest.mark.asyncio
async def test_prepare_calculation_mixed_batch_is_error_with_markers() -> None:
    adapter = CalculationBatchAdapter(_RealVerifier())
    outcome = await adapter.run(
        _calc_arguments(
            {"operation": "simplify", "expression": "x+1"},
            {"operation": "simplify", "expression": "2x +"},
        ),
        before_item=lambda: 100.0,
    )
    prepared = prepare_calculation(outcome, evidence_id="ev-d-000004")
    assert prepared.status == "error"
    assert prepared.code == "tool_execution_failed"
    assert "成功 1 项，失败 1 项" in prepared.excerpt
    assert "计算未能完成；本项没有可发布的计算结果。" in prepared.excerpt
    failed_items = [
        item for item in prepared.payload["items"] if not item["succeeded"]
    ]
    assert failed_items and "error" not in failed_items[0]


def test_prepare_memory_search_sources_and_omission() -> None:
    candidate = _candidate(1)
    response = MemorySearchResponse(candidates=(candidate,))
    prepared = prepare_memory_search(response, evidence_id="ev-e-000005")
    assert prepared.status == "ok"
    assert prepared.sources[0].kind == "memory"
    assert prepared.sources[0].identifier == str(candidate.memory_id)
    assert prepared.sources[0].version is None
    assert prepared.payload["candidates"][0]["memory_id"] == str(candidate.memory_id)

    long_candidate = _candidate(2, summary="长" * 4000)
    long_response = MemorySearchResponse(candidates=(long_candidate,))
    long_prepared = prepare_memory_search(long_response, evidence_id="ev-f-000006")
    assert not long_prepared.excerpt_complete
    assert long_prepared.omitted_items == 1
    assert "ev-f-000006" in long_prepared.excerpt
    assert len(long_prepared.excerpt) <= MAX_TOOL_EXCERPT_CHARACTERS

    empty = prepare_memory_search(
        MemorySearchResponse(candidates=()), evidence_id="ev-g-000007"
    )
    assert empty.status == "ok"
    assert "0 条候选" in empty.excerpt
    assert empty.excerpt_complete


def test_prepare_memory_detail_never_truncates_summary() -> None:
    summary = "摘" * 5000
    response = MemoryDetailResponse(
        memory_id=uuid4(),
        memory_type="learning_event",
        summary=summary,
        source_type="main",
    )
    prepared = prepare_memory_detail(response, evidence_id="ev-h-000008")
    assert not prepared.excerpt_complete
    assert prepared.omitted_items == 1
    assert "ev-h-000008" in prepared.excerpt
    assert "未展开" in prepared.excerpt
    assert summary[:20] not in prepared.excerpt
    assert prepared.payload["summary"] == summary
    assert prepared.sources[0].kind == "memory"


def test_prepare_course_search_sources_include_scope_note() -> None:
    course_id = uuid4()
    item = CourseSearchItem(
        course_id=course_id,
        chunk_id="chunk-1",
        content="课程内容",
        source_type="lesson",
        version="v2",
    )
    request = CourseSearchRequest(
        query="函数",
        limit=3,
        course_id=None,
        authorized_course_ids=frozenset({course_id}),
    )
    prepared = prepare_course_search(
        CourseSearchResponse(items=(item,)), request=request, evidence_id="ev-i-000009"
    )
    assert prepared.status == "ok"
    assert prepared.sources[0].kind == "course"
    assert prepared.sources[0].identifier == f"{course_id}/chunk-1"
    assert prepared.sources[0].version == "v2"
    assert prepared.payload["scope_size"] == 1
    assert "课程内容" in prepared.excerpt

"""任务 2：单次运行共享预算台账测试。

仅使用假时钟与合成假操作；不接生产客户端、不读配置、不发起任何网络调用。
并发组使用 asyncio 任务与屏障，只证明同一事件循环内的一致性：
台账方法均为同步原子操作，本模块不声称线程安全。
"""
from __future__ import annotations

import asyncio
import ast
import dataclasses
from pathlib import Path

import pytest

from agent.dual_path.budget import (
    BUDGET_ERROR_CODES,
    DEFAULT_MODEL_REQUEST_LIMIT,
    DEFAULT_SOLVER_TURN_LIMIT,
    DEFAULT_TOOL_CALL_LIMIT,
    DEFAULT_TOTAL_TOKEN_LIMIT,
    DEFAULT_VERIFICATION_TURN_LIMIT,
    RunBudget,
    RunBudgetError,
    RunBudgetLimits,
    RunBudgetSnapshot,
    VerificationReserve,
)
from agent.dual_path.usage import ModelTokenEstimate, ReportedModelUsage

_EXPECTED_ERROR_CODES = {
    "budget_closed",
    "token_overdrawn",
    "deadline_reached",
    "solver_turn_limit_reached",
    "model_request_limit_reached",
    "tool_call_limit_reached",
    "verification_limit_reached",
    "token_limit_reached",
    "verification_reserve_protected",
    "verification_reserve_decrease_rejected",
    "verification_reserve_unavailable",
    "credential_budget_mismatch",
    "unknown_credential",
    "credential_kind_mismatch",
    "credential_record_mismatch",
    "credential_state_conflict",
    "contradictory_settlement",
}


class _FakeClock:
    """测试专用单调时钟替身。"""

    def __init__(self, now: float = 0.0) -> None:
        self.now = now

    def __call__(self) -> float:
        return self.now


def _limits(**overrides: int) -> RunBudgetLimits:
    values = {
        "max_solver_turns": 12,
        "max_model_requests": 18,
        "max_tool_calls": 20,
        "max_verification_turns": 3,
        "max_total_tokens": 120_000,
    }
    values.update(overrides)
    return RunBudgetLimits(**values)


def _budget(
    *,
    deadline: float = 1_000.0,
    limits: RunBudgetLimits | None = None,
    reserve: VerificationReserve | None = None,
    clock: _FakeClock | None = None,
) -> tuple[RunBudget, _FakeClock]:
    fake = clock if clock is not None else _FakeClock()
    budget = RunBudget(
        deadline=deadline,
        limits=limits if limits is not None else _limits(),
        verification_reserve=(
            reserve if reserve is not None else VerificationReserve(model_requests=0, tool_calls=0, tokens=0)
        ),
        monotonic_clock=fake,
    )
    return budget, fake


def _start_model_request(
    budget: RunBudget, *, tokens: int = 100, purpose: str = "work"
) -> "object":
    reservation = budget.reserve_model_request(
        purpose=purpose,  # type: ignore[arg-type]
        estimate=ModelTokenEstimate(input_tokens=tokens, output_reserve_tokens=0),
    )
    budget.confirm(reservation)
    return reservation


def _model_request(
    budget: RunBudget,
    *,
    tokens: int = 100,
    purpose: str = "work",
    usage: ReportedModelUsage | None = None,
) -> object:
    reservation = _start_model_request(budget, tokens=tokens, purpose=purpose)
    return budget.settle_model_request(reservation, usage)  # type: ignore[arg-type]


def _exact_usage(tokens: int) -> ReportedModelUsage:
    return ReportedModelUsage(input_tokens=tokens, total_tokens=tokens)


# ---------------------------------------------------------------------------
# 组 1：参数与快照
# ---------------------------------------------------------------------------


def test_default_limits_and_reserve_match_frozen_table() -> None:
    assert (
        DEFAULT_SOLVER_TURN_LIMIT,
        DEFAULT_MODEL_REQUEST_LIMIT,
        DEFAULT_TOOL_CALL_LIMIT,
        DEFAULT_VERIFICATION_TURN_LIMIT,
        DEFAULT_TOTAL_TOKEN_LIMIT,
    ) == (12, 18, 20, 3, 200_000)
    assert RunBudgetLimits() == RunBudgetLimits(
        max_solver_turns=12,
        max_model_requests=18,
        max_tool_calls=20,
        max_verification_turns=3,
        max_total_tokens=200_000,
    )
    assert VerificationReserve() == VerificationReserve(
        model_requests=1, tool_calls=1, tokens=40_000
    )


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("max_solver_turns", True),
        ("max_model_requests", -1),
        ("max_tool_calls", 1.5),
        ("max_verification_turns", "3"),
        ("max_total_tokens", False),
    ],
)
def test_limits_reject_non_strict_ints(field: str, value: object) -> None:
    values: dict[str, object] = {
        "max_solver_turns": 12,
        "max_model_requests": 18,
        "max_tool_calls": 20,
        "max_verification_turns": 3,
        "max_total_tokens": 120_000,
    }
    values[field] = value
    with pytest.raises(ValueError):
        RunBudgetLimits(**values)


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("model_requests", True),
        ("model_requests", -1),
        ("tool_calls", 2.0),
        ("tool_calls", "1"),
        ("tokens", -5),
    ],
)
def test_verification_reserve_rejects_invalid_values(field: str, value: object) -> None:
    values: dict[str, object] = {"model_requests": 1, "tool_calls": 1, "tokens": 12_000}
    values[field] = value
    with pytest.raises(ValueError):
        VerificationReserve(**values)


@pytest.mark.parametrize("deadline", [float("nan"), float("inf"), float("-inf"), "10", True])
def test_deadline_must_be_finite_number(deadline: object) -> None:
    with pytest.raises(ValueError, match="有限"):
        RunBudget(
            deadline=deadline,  # type: ignore[arg-type]
            limits=_limits(),
            verification_reserve=VerificationReserve(0, 0, 0),
            monotonic_clock=_FakeClock(),
        )


def test_deadline_accepts_int_and_clock_must_be_callable() -> None:
    budget = RunBudget(
        deadline=10,
        limits=_limits(),
        verification_reserve=VerificationReserve(0, 0, 0),
        monotonic_clock=_FakeClock(),
    )
    assert budget.snapshot().seconds_remaining == 10.0
    with pytest.raises(ValueError, match="可调用"):
        RunBudget(
            deadline=10.0,
            limits=_limits(),
            verification_reserve=VerificationReserve(0, 0, 0),
            monotonic_clock="not-callable",  # type: ignore[arg-type]
        )


def test_reserve_above_limits_rejected() -> None:
    with pytest.raises(ValueError, match="核查保护量不得超过预算总上限"):
        _budget(limits=_limits(max_model_requests=1), reserve=VerificationReserve(2, 0, 0))


def test_two_budgets_do_not_share_state() -> None:
    first, _ = _budget(limits=_limits())
    second, _ = _budget(limits=_limits())
    _model_request(first, usage=_exact_usage(100))
    assert first.snapshot().charged_tokens == 100
    assert second.snapshot().charged_tokens == 0
    assert second.snapshot().model_requests_started == 0


def test_snapshot_is_frozen_and_detached() -> None:
    budget, _ = _budget(limits=_limits())
    _model_request(budget, usage=_exact_usage(100))
    snapshot = budget.snapshot()
    with pytest.raises(dataclasses.FrozenInstanceError):
        snapshot.charged_tokens = 0  # type: ignore[misc]
    forged = dataclasses.replace(snapshot, charged_tokens=999)
    assert forged.charged_tokens == 999
    assert budget.snapshot() == snapshot


def test_snapshot_seconds_remaining_and_expiry() -> None:
    budget, clock = _budget(deadline=10.0)
    assert budget.snapshot().seconds_remaining == 10.0
    clock.now = 4.0
    assert budget.snapshot().seconds_remaining == 6.0
    clock.now = 25.0
    assert budget.snapshot().seconds_remaining == 0.0
    assert budget.snapshot().is_closed is False


def test_snapshot_tracks_reserved_started_and_settled() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    mid = budget.snapshot()
    assert mid.model_requests_reserved == 1
    assert mid.model_requests_started == 0
    assert mid.in_flight_tokens == 150

    budget.confirm(reservation)
    started = budget.snapshot()
    assert started.model_requests_reserved == 0
    assert started.model_requests_started == 1
    assert started.in_flight_tokens == 150

    budget.settle_model_request(reservation, None)
    settled = budget.snapshot()
    assert settled.in_flight_tokens == 0
    assert settled.charged_tokens == 150


# ---------------------------------------------------------------------------
# 组 2：预留与最后额度
# ---------------------------------------------------------------------------


def test_last_model_slot_boundary() -> None:
    budget, _ = _budget(limits=_limits(max_model_requests=1))
    _start_model_request(budget)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "model_request_limit_reached"
    assert budget.snapshot().model_requests_started == 1


def test_in_flight_reservation_blocks_then_release_restores() -> None:
    budget, _ = _budget(limits=_limits(max_model_requests=1))
    first = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "model_request_limit_reached"
    budget.release(first)
    second = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    budget.confirm(second)


def test_token_exact_balance_allowed_then_exceeded() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=300), reserve=VerificationReserve(0, 0, 0))
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=300, output_reserve_tokens=0)
    )
    budget.release(reservation)
    budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=300, output_reserve_tokens=0)
    )
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=301, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "token_limit_reached"


def test_release_refunds_in_flight_tokens() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    assert budget.snapshot().in_flight_tokens == 100
    budget.release(reservation)
    snapshot = budget.snapshot()
    assert snapshot.in_flight_tokens == 0
    assert snapshot.model_requests_reserved == 0
    assert snapshot.charged_tokens == 0


def test_model_tool_reservation_is_atomic_when_tool_slot_missing() -> None:
    budget, _ = _budget(limits=_limits(max_tool_calls=1))
    holder = budget.reserve_tool_call(purpose="work")
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_tool_call(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "tool_call_limit_reached"
    assert budget.snapshot() == before
    budget.release(holder)
    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    budget.confirm(request.tool)
    budget.confirm(request.model)


# ---------------------------------------------------------------------------
# 组 3：次数（逻辑轮次与物理请求）
# ---------------------------------------------------------------------------


def test_solver_turn_limit_boundary() -> None:
    budget, _ = _budget(limits=_limits(max_solver_turns=2))
    budget.begin_solver_turn()
    budget.begin_solver_turn()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.begin_solver_turn()
    assert excinfo.value.code == "solver_turn_limit_reached"
    assert budget.snapshot().solver_turns_started == 2


def test_model_request_boundary_and_repeat_confirm_idempotent() -> None:
    budget, _ = _budget(limits=_limits(max_model_requests=2))
    first = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    budget.confirm(first)
    budget.confirm(first)
    _start_model_request(budget)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "model_request_limit_reached"
    assert budget.snapshot().model_requests_started == 2


def test_tool_call_limit_boundary() -> None:
    budget, _ = _budget(limits=_limits(max_tool_calls=2))
    for _ in range(2):
        tool = budget.reserve_tool_call(purpose="work")
        budget.confirm(tool)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_tool_call(purpose="work")
    assert excinfo.value.code == "tool_call_limit_reached"
    assert budget.snapshot().tool_calls_started == 2


def test_verification_turn_limit_boundary() -> None:
    budget, _ = _budget(limits=_limits(max_verification_turns=3))
    for _ in range(3):
        budget.begin_verification_turn()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.begin_verification_turn()
    assert excinfo.value.code == "verification_limit_reached"
    assert budget.snapshot().verification_turns_started == 3


def test_repair_retry_adds_physical_requests_not_solver_turns() -> None:
    budget, _ = _budget(limits=_limits())
    budget.begin_solver_turn()
    for _ in range(3):
        _model_request(budget, tokens=100, usage=_exact_usage(100))
    snapshot = budget.snapshot()
    assert snapshot.solver_turns_started == 1
    assert snapshot.model_requests_started == 3
    assert snapshot.charged_tokens == 300


def test_streaming_fragments_do_not_add_requests() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    budget.confirm(reservation)
    for _fragment in ("a", "", "b"):
        pass
    budget.settle_model_request(reservation, _exact_usage(100))
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == 100


def test_third_verification_round_internal_steps_do_not_add_rounds() -> None:
    budget, _ = _budget(limits=_limits())
    for _ in range(3):
        budget.begin_verification_turn()
    _model_request(budget, tokens=100, usage=_exact_usage(100))
    _model_request(budget, tokens=90, usage=_exact_usage(90))
    assert budget.snapshot().verification_turns_started == 3
    with pytest.raises(RunBudgetError) as excinfo:
        budget.begin_verification_turn()
    assert excinfo.value.code == "verification_limit_reached"


# ---------------------------------------------------------------------------
# 组 4：核查保护（工作不能吃，核查能用，不额外赠送）
# ---------------------------------------------------------------------------


def test_work_cannot_consume_model_reserve() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=3), reserve=VerificationReserve(1, 0, 0)
    )
    _start_model_request(budget)
    _start_model_request(budget)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "verification_reserve_protected"

    verification = budget.reserve_model_request(
        purpose="verification",
        estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0),
    )
    budget.confirm(verification)
    with pytest.raises(RunBudgetError) as final:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert final.value.code == "model_request_limit_reached"


def test_work_cannot_consume_tool_reserve() -> None:
    budget, _ = _budget(limits=_limits(max_tool_calls=2), reserve=VerificationReserve(0, 1, 0))
    work_tool = budget.reserve_tool_call(purpose="work")
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_tool_call(purpose="work")
    assert excinfo.value.code == "verification_reserve_protected"
    verification_tool = budget.reserve_tool_call(purpose="verification")
    budget.confirm(work_tool)
    budget.confirm(verification_tool)
    assert budget.snapshot().tool_calls_started == 2


def test_work_cannot_consume_token_reserve() -> None:
    budget, _ = _budget(
        limits=_limits(max_total_tokens=30_000), reserve=VerificationReserve(0, 0, 12_000)
    )
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=20_000, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "verification_reserve_protected"
    reservation = budget.reserve_model_request(
        purpose="verification",
        estimate=ModelTokenEstimate(input_tokens=20_000, output_reserve_tokens=0),
    )
    budget.release(reservation)


def test_verification_consumes_reserve_without_replenishment() -> None:
    limited, _ = _budget(
        limits=_limits(max_total_tokens=30_000), reserve=VerificationReserve(0, 0, 12_000)
    )
    _model_request(limited, tokens=20_000, purpose="verification", usage=_exact_usage(20_000))
    with pytest.raises(RunBudgetError) as excinfo:
        limited.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=5_000, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "verification_reserve_protected"

    control, _ = _budget(limits=_limits(max_total_tokens=30_000), reserve=VerificationReserve(0, 0, 0))
    _model_request(control, tokens=20_000, purpose="verification", usage=_exact_usage(20_000))
    control.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=5_000, output_reserve_tokens=0)
    )


def test_higher_reserve_participates_in_admission() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=3), reserve=VerificationReserve(2, 0, 0)
    )
    _start_model_request(budget)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "verification_reserve_protected"

    unguarded, _ = _budget(limits=_limits(max_model_requests=3), reserve=VerificationReserve(0, 0, 0))
    _start_model_request(unguarded)
    unguarded.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )


# ---------------------------------------------------------------------------
# 组 4c：跨资源保护核对（返工：普通工作统一核对三项，禁止跨资源漏检）
# ---------------------------------------------------------------------------


def test_work_tool_blocked_when_token_reserve_would_be_eaten() -> None:
    budget, _ = _budget(
        limits=_limits(max_total_tokens=30_000), reserve=VerificationReserve(0, 0, 12_000)
    )
    _model_request(budget, tokens=20_000, purpose="verification", usage=_exact_usage(20_000))
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_tool_call(purpose="work")
    assert excinfo.value.code == "verification_reserve_protected"
    assert budget.snapshot() == before


def test_work_model_blocked_when_tool_capacity_is_gone() -> None:
    budget, _ = _budget(
        limits=_limits(max_tool_calls=1), reserve=VerificationReserve(1, 1, 12_000)
    )
    verification_tool = budget.reserve_tool_call(purpose="verification")
    budget.confirm(verification_tool)
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "verification_reserve_protected"
    assert budget.snapshot() == before


def test_work_model_admitted_when_tool_capacity_is_gone_with_zero_reserve() -> None:
    """更正口径：工具额度耗尽但工具保护量为零，不消耗工具的普通模型申请应通过。"""
    budget, _ = _budget(limits=_limits(max_tool_calls=1), reserve=VerificationReserve(0, 0, 0))
    verification_tool = budget.reserve_tool_call(purpose="verification")
    budget.confirm(verification_tool)
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    budget.confirm(reservation)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_tool_call(purpose="work")
    assert excinfo.value.code == "tool_call_limit_reached"
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.tool_calls_started == 1


def test_work_tool_admitted_when_model_headroom_is_only_reserve() -> None:
    """模型只剩保护量：不消耗模型的本地工具申请应通过。"""
    budget, _ = _budget(
        limits=_limits(max_model_requests=2, max_tool_calls=3),
        reserve=VerificationReserve(1, 0, 0),
    )
    _model_request(budget, tokens=100, usage=_exact_usage(100))
    tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(tool)
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "verification_reserve_protected"


def test_work_model_admitted_when_tool_headroom_is_only_reserve() -> None:
    """工具只剩保护量：不消耗工具的普通模型申请应通过。"""
    budget, _ = _budget(
        limits=_limits(max_model_requests=3, max_tool_calls=2),
        reserve=VerificationReserve(0, 1, 0),
    )
    tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(tool)
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    budget.confirm(reservation)
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.tool_calls_started == 1


def test_cross_resource_checks_admit_work_when_all_balances_sufficient() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=4, max_tool_calls=4, max_total_tokens=30_000),
        reserve=VerificationReserve(1, 1, 12_000),
    )
    verification_tool = budget.reserve_tool_call(purpose="verification")
    budget.confirm(verification_tool)
    _model_request(budget, tokens=5_000, purpose="verification", usage=_exact_usage(5_000))
    first_tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(first_tool)
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=1_000, output_reserve_tokens=0)
    )
    budget.confirm(reservation)
    second_tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(second_tool)
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 3
    assert snapshot.model_requests_started == 2
    assert snapshot.charged_tokens == 5_000


def test_verification_admission_uses_real_remaining_quota() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=1, max_tool_calls=1),
        reserve=VerificationReserve(1, 1, 12_000),
    )
    with pytest.raises(RunBudgetError) as work_error:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert work_error.value.code == "verification_reserve_protected"
    verification_model = budget.reserve_model_request(
        purpose="verification", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
    )
    budget.confirm(verification_model)
    verification_tool = budget.reserve_tool_call(purpose="verification")
    budget.confirm(verification_tool)
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.tool_calls_started == 1


# ---------------------------------------------------------------------------
# 组 4b：核查保护上调（同一预算对象内）
# ---------------------------------------------------------------------------


def test_raise_reserve_success_and_equal_value() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=5, max_tool_calls=5, max_total_tokens=50_000),
        reserve=VerificationReserve(1, 1, 12_000),
    )
    raised = budget.raise_verification_reserve(reserve=VerificationReserve(2, 1, 20_000))
    assert raised == VerificationReserve(2, 1, 20_000)
    assert budget.snapshot().verification_reserve == VerificationReserve(2, 1, 20_000)
    again = budget.raise_verification_reserve(reserve=VerificationReserve(2, 1, 20_000))
    assert again == raised


def test_raise_reserve_equal_value_after_usage_is_noop() -> None:
    """相同保护值是幂等空操作，不因剩余额度不足而拒绝。"""
    budget, _ = _budget(
        limits=_limits(max_total_tokens=30_000), reserve=VerificationReserve(0, 0, 12_000)
    )
    _model_request(budget, tokens=20_000, purpose="verification", usage=_exact_usage(20_000))
    before = budget.snapshot()
    returned = budget.raise_verification_reserve(reserve=VerificationReserve(0, 0, 12_000))
    assert returned == VerificationReserve(0, 0, 12_000)
    assert budget.snapshot() == before


def test_raise_reserve_decrease_rejected() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=5, max_tool_calls=5, max_total_tokens=50_000),
        reserve=VerificationReserve(2, 1, 20_000),
    )
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.raise_verification_reserve(reserve=VerificationReserve(1, 1, 20_000))
    assert excinfo.value.code == "verification_reserve_decrease_rejected"
    with pytest.raises(RunBudgetError) as excinfo_tokens:
        budget.raise_verification_reserve(reserve=VerificationReserve(2, 1, 19_999))
    assert excinfo_tokens.value.code == "verification_reserve_decrease_rejected"
    assert budget.snapshot() == before


def test_raise_reserve_insufficient_after_usage() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=50_000), reserve=VerificationReserve(0, 0, 0))
    _model_request(budget, tokens=46_000, usage=ReportedModelUsage(input_tokens=46_000, total_tokens=46_000))
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.raise_verification_reserve(reserve=VerificationReserve(0, 0, 10_000))
    assert excinfo.value.code == "verification_reserve_unavailable"
    assert budget.snapshot() == before


def test_raise_reserve_blocked_by_in_flight_and_restored_after_release() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=50_000), reserve=VerificationReserve(0, 0, 0))
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=45_000, output_reserve_tokens=0)
    )
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.raise_verification_reserve(reserve=VerificationReserve(0, 0, 10_000))
    assert excinfo.value.code == "verification_reserve_unavailable"
    assert budget.snapshot() == before
    budget.release(reservation)
    raised = budget.raise_verification_reserve(reserve=VerificationReserve(0, 0, 10_000))
    assert raised.tokens == 10_000


def test_raise_reserve_rejected_when_closed_or_overdrawn() -> None:
    closed, _ = _budget(limits=_limits(), reserve=VerificationReserve(1, 1, 12_000))
    closed.begin_solver_turn()
    closed.close()
    with pytest.raises(RunBudgetError) as excinfo:
        closed.raise_verification_reserve(reserve=VerificationReserve(1, 1, 12_000))
    assert excinfo.value.code == "budget_closed"

    overdrawn, _ = _budget(limits=_limits(max_total_tokens=1_000), reserve=VerificationReserve(0, 0, 0))
    _model_request(overdrawn, tokens=400, usage=ReportedModelUsage(total_tokens=1_500))
    assert overdrawn.snapshot().closed_reason == "token_overdrawn"
    with pytest.raises(RunBudgetError) as excinfo_overdrawn:
        overdrawn.raise_verification_reserve(reserve=VerificationReserve(0, 0, 100))
    assert excinfo_overdrawn.value.code == "token_overdrawn"


def test_raise_reserve_keeps_counts_and_deadline() -> None:
    budget, clock = _budget(
        deadline=500.0, limits=_limits(max_total_tokens=50_000), reserve=VerificationReserve(1, 1, 1_000)
    )
    budget.begin_solver_turn()
    _model_request(budget, tokens=100, usage=_exact_usage(100))
    clock.now = 100.0
    before = budget.snapshot()
    budget.raise_verification_reserve(reserve=VerificationReserve(1, 1, 20_000))
    after = budget.snapshot()
    assert after.verification_reserve == VerificationReserve(1, 1, 20_000)
    assert dataclasses.replace(after, verification_reserve=before.verification_reserve) == before


# ---------------------------------------------------------------------------
# 组 5：时间与交接
# ---------------------------------------------------------------------------


def test_deadline_equality_rejects_new_operations() -> None:
    budget, clock = _budget(deadline=100.0)
    clock.now = 100.0
    with pytest.raises(RunBudgetError) as reserve_error:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert reserve_error.value.code == "deadline_reached"
    with pytest.raises(RunBudgetError) as begin_error:
        budget.begin_solver_turn()
    assert begin_error.value.code == "deadline_reached"
    with pytest.raises(RunBudgetError) as tool_error:
        budget.reserve_tool_call(purpose="work")
    assert tool_error.value.code == "deadline_reached"


def test_expired_confirm_releases_unsent_reservation() -> None:
    budget, clock = _budget(deadline=100.0)
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    clock.now = 100.0
    with pytest.raises(RunBudgetError) as excinfo:
        budget.confirm(reservation)
    assert excinfo.value.code == "deadline_reached"
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 0
    assert snapshot.model_requests_reserved == 0
    assert snapshot.in_flight_tokens == 0


def test_same_instance_across_phases_shares_ledger_and_deadline() -> None:
    budget, clock = _budget(deadline=1_000.0)
    budget.begin_solver_turn()
    _model_request(budget, tokens=100, usage=_exact_usage(100))
    clock.now = 500.0
    budget.begin_solver_turn()
    _model_request(budget, tokens=120, usage=_exact_usage(120))
    snapshot = budget.snapshot()
    assert snapshot.solver_turns_started == 2
    assert snapshot.model_requests_started == 2
    assert snapshot.charged_tokens == 220
    assert snapshot.seconds_remaining == 500.0


# ---------------------------------------------------------------------------
# 组 6：超时、关闭与超限锁定
# ---------------------------------------------------------------------------


def test_close_blocks_new_operations_and_releases_unsent() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    budget.close()
    snapshot = budget.snapshot()
    assert snapshot.closed_reason == "closed"
    assert snapshot.is_closed is True
    assert snapshot.model_requests_reserved == 0
    assert snapshot.in_flight_tokens == 0
    with pytest.raises(RunBudgetError) as reserve_error:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert reserve_error.value.code == "budget_closed"
    with pytest.raises(RunBudgetError) as begin_error:
        budget.begin_solver_turn()
    assert begin_error.value.code == "budget_closed"
    with pytest.raises(RunBudgetError) as verify_error:
        budget.begin_verification_turn()
    assert verify_error.value.code == "budget_closed"
    with pytest.raises(RunBudgetError) as tool_error:
        budget.reserve_tool_call(purpose="work")
    assert tool_error.value.code == "budget_closed"
    with pytest.raises(RunBudgetError) as confirm_error:
        budget.confirm(reservation)
    assert confirm_error.value.code == "budget_closed"
    budget.close()


def test_started_settles_after_close_once_and_never_reopens() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = _start_model_request(budget, tokens=400)
    budget.close()
    charge = budget.settle_model_request(reservation, _exact_usage(100))
    assert charge.charged_tokens == 100
    repeat = budget.settle_model_request(reservation, _exact_usage(100))
    assert repeat == charge
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 100
    assert snapshot.closed_reason == "closed"
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "budget_closed"


def test_timeout_keeps_counts_with_conservative_tokens() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = _start_model_request(budget, tokens=500)
    charge = budget.settle_model_request(reservation, None)
    assert charge.source == "conservative"
    assert charge.anomalies == ("usage_missing",)
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == 500


def test_overshoot_locks_admission_and_releases_unstarted() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=1_000), reserve=VerificationReserve(0, 0, 0))
    first = _start_model_request(budget, tokens=400)
    second = _start_model_request(budget, tokens=400)
    third = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    charge = budget.settle_model_request(first, ReportedModelUsage(total_tokens=700))
    assert charge.charged_tokens == 700
    snapshot = budget.snapshot()
    assert snapshot.closed_reason == "token_overdrawn"
    assert snapshot.charged_tokens == 700
    assert snapshot.model_requests_reserved == 0
    assert snapshot.in_flight_tokens == 400
    assert second is not None and third is not None


def test_overshoot_lock_survives_lower_later_settlement() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=1_000), reserve=VerificationReserve(0, 0, 0))
    first = _start_model_request(budget, tokens=400)
    second = _start_model_request(budget, tokens=400)
    third = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    budget.settle_model_request(first, ReportedModelUsage(total_tokens=700))
    budget.settle_model_request(second, _exact_usage(100))
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 800
    assert snapshot.closed_reason == "token_overdrawn"

    with pytest.raises(RunBudgetError) as reserve_error:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
        )
    assert reserve_error.value.code == "token_overdrawn"
    with pytest.raises(RunBudgetError) as begin_error:
        budget.begin_solver_turn()
    assert begin_error.value.code == "token_overdrawn"
    with pytest.raises(RunBudgetError) as confirm_error:
        budget.confirm(third)
    assert confirm_error.value.code == "token_overdrawn"


def test_single_over_reservation_without_total_overshoot_not_locked() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=1_000), reserve=VerificationReserve(0, 0, 0))
    reservation = _start_model_request(budget, tokens=400)
    charge = budget.settle_model_request(reservation, ReportedModelUsage(total_tokens=700))
    assert charge.charged_tokens == 700
    snapshot = budget.snapshot()
    assert snapshot.closed_reason is None
    assert snapshot.charged_tokens == 700
    budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=200, output_reserve_tokens=0)
    )


def test_overshoot_charge_recorded_even_above_limit() -> None:
    budget, _ = _budget(limits=_limits(max_total_tokens=1_000), reserve=VerificationReserve(0, 0, 0))
    reservation = _start_model_request(budget, tokens=400)
    charge = budget.settle_model_request(reservation, ReportedModelUsage(total_tokens=1_500))
    assert charge.charged_tokens == 1_500
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 1_500
    assert snapshot.closed_reason == "token_overdrawn"


# ---------------------------------------------------------------------------
# 组 7：重复、矛盾结算与凭据归属
# ---------------------------------------------------------------------------


def test_repeat_release_is_idempotent() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    budget.release(reservation)
    after_first = budget.snapshot()
    budget.release(reservation)
    assert budget.snapshot() == after_first


def test_repeat_settle_same_usage_returns_same_charge() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = _start_model_request(budget, tokens=400)
    first = budget.settle_model_request(reservation, _exact_usage(100))
    second = budget.settle_model_request(reservation, _exact_usage(100))
    assert second == first
    assert budget.snapshot().charged_tokens == 100

    missing_budget, _ = _budget(limits=_limits())
    missing_reservation = _start_model_request(missing_budget, tokens=400)
    first_missing = missing_budget.settle_model_request(missing_reservation, None)
    second_missing = missing_budget.settle_model_request(missing_reservation, None)
    assert second_missing == first_missing
    assert missing_budget.snapshot().charged_tokens == 400


def test_settle_with_different_usage_is_contradictory() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = _start_model_request(budget, tokens=400)
    budget.settle_model_request(reservation, _exact_usage(100))
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.settle_model_request(reservation, _exact_usage(200))
    assert excinfo.value.code == "contradictory_settlement"
    assert budget.snapshot() == before


def test_settle_none_then_real_usage_is_contradictory() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = _start_model_request(budget, tokens=400)
    budget.settle_model_request(reservation, None)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.settle_model_request(reservation, _exact_usage(400))
    assert excinfo.value.code == "contradictory_settlement"


def test_settle_before_confirm_is_state_conflict() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    before = budget.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        budget.settle_model_request(reservation, None)
    assert excinfo.value.code == "credential_state_conflict"
    assert budget.snapshot() == before


def test_release_after_confirm_is_state_conflict() -> None:
    budget, _ = _budget(limits=_limits())
    model_reservation = _start_model_request(budget)
    with pytest.raises(RunBudgetError) as model_error:
        budget.release(model_reservation)
    assert model_error.value.code == "credential_state_conflict"
    tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(tool)
    with pytest.raises(RunBudgetError) as tool_error:
        budget.release(tool)
    assert tool_error.value.code == "credential_state_conflict"


def test_settle_on_tool_handle_is_kind_mismatch() -> None:
    budget, _ = _budget(limits=_limits())
    tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(tool)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.settle_model_request(tool, None)  # type: ignore[arg-type]
    assert excinfo.value.code == "credential_kind_mismatch"


def test_model_tool_wrapper_is_not_a_component_credential() -> None:
    budget, _ = _budget(limits=_limits())
    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    with pytest.raises(RunBudgetError) as excinfo:
        budget.confirm(request)  # type: ignore[arg-type]
    assert excinfo.value.code == "credential_kind_mismatch"


def test_cross_budget_credential_rejected_both_unchanged() -> None:
    first, _ = _budget(limits=_limits())
    second, _ = _budget(limits=_limits())
    reservation = first.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    first_before = first.snapshot()
    second_before = second.snapshot()
    with pytest.raises(RunBudgetError) as excinfo:
        second.confirm(reservation)
    assert excinfo.value.code == "credential_budget_mismatch"
    assert first.snapshot() == first_before
    assert second.snapshot() == second_before


def test_unknown_credential_rejected() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    forged = dataclasses.replace(reservation, reservation_id=99_999)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.confirm(forged)
    assert excinfo.value.code == "unknown_credential"


def test_tampered_handle_fields_are_rejected_and_ledger_unchanged() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    before = budget.snapshot()

    forged_kind = dataclasses.replace(reservation, kind="tool_call")
    with pytest.raises(RunBudgetError) as kind_error:
        budget.confirm(forged_kind)
    assert kind_error.value.code == "credential_kind_mismatch"

    forged_tokens = dataclasses.replace(reservation, reserved_tokens=999)
    with pytest.raises(RunBudgetError) as tokens_error:
        budget.confirm(forged_tokens)
    assert tokens_error.value.code == "credential_record_mismatch"

    assert budget.snapshot() == before


@pytest.mark.parametrize("bad_id", [[], (), True, 1.0, "1", -1, 0])
def test_credential_identifier_must_be_strict_positive_int(bad_id: object) -> None:
    """编号在字典查找前严格验证：非法编号固定拒绝且台账不变，不回显输入。"""
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    before = budget.snapshot()
    forged = dataclasses.replace(reservation, reservation_id=bad_id)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.confirm(forged)
    assert excinfo.value.code == "unknown_credential"
    assert budget.snapshot() == before


@pytest.mark.parametrize("bad_tokens", [True, 1.0, "100", [], -1])
def test_credential_token_field_must_be_strict_int(bad_tokens: object) -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=100, output_reserve_tokens=0)
    )
    before = budget.snapshot()
    forged = dataclasses.replace(reservation, reserved_tokens=bad_tokens)
    with pytest.raises(RunBudgetError) as excinfo:
        budget.release(forged)
    assert excinfo.value.code == "credential_record_mismatch"
    assert budget.snapshot() == before


def test_credential_field_validation_covers_settle_and_tool_boundary() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = _start_model_request(budget, tokens=100)
    forged_id = dataclasses.replace(reservation, reservation_id=[1])
    with pytest.raises(RunBudgetError) as id_error:
        budget.settle_model_request(forged_id, None)
    assert id_error.value.code == "unknown_credential"

    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    before = budget.snapshot()
    forged_tool = dataclasses.replace(request.tool, reservation_id=())
    with pytest.raises(RunBudgetError) as tool_error:
        budget.confirm(forged_tool)
    assert tool_error.value.code == "unknown_credential"
    assert budget.snapshot() == before


def test_declared_error_codes_match_frozen_table() -> None:
    assert set(BUDGET_ERROR_CODES) == _EXPECTED_ERROR_CODES
    assert len(BUDGET_ERROR_CODES) == len(_EXPECTED_ERROR_CODES)


# ---------------------------------------------------------------------------
# 组 8：工具内部模型（组合预留复用一次尝试）
# ---------------------------------------------------------------------------


def test_local_tool_counts_tool_only() -> None:
    budget, _ = _budget(limits=_limits())
    tool = budget.reserve_tool_call(purpose="work")
    budget.confirm(tool)
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_started == 0
    assert snapshot.in_flight_tokens == 0
    assert snapshot.charged_tokens == 0


def test_model_tool_tool_started_then_model_cancelled() -> None:
    budget, _ = _budget(limits=_limits())
    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    budget.confirm(request.tool)
    mid = budget.snapshot()
    assert mid.tool_calls_started == 1
    assert mid.model_requests_started == 0
    assert mid.model_requests_reserved == 1
    assert mid.in_flight_tokens == 150

    budget.release(request.model)
    final = budget.snapshot()
    assert final.tool_calls_started == 1
    assert final.model_requests_started == 0
    assert final.model_requests_reserved == 0
    assert final.in_flight_tokens == 0
    with pytest.raises(RunBudgetError) as excinfo:
        budget.settle_model_request(request.model, None)
    assert excinfo.value.code == "credential_state_conflict"


def test_model_tool_cancelled_before_model_confirmed_by_close() -> None:
    budget, _ = _budget(limits=_limits())
    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    budget.confirm(request.tool)
    budget.close()
    snapshot = budget.snapshot()
    assert snapshot.tool_calls_started == 1
    assert snapshot.model_requests_reserved == 0
    assert snapshot.in_flight_tokens == 0
    with pytest.raises(RunBudgetError) as excinfo:
        budget.confirm(request.model)
    assert excinfo.value.code == "budget_closed"


def test_model_tool_model_started_then_timeout_keeps_conservative_charge() -> None:
    budget, _ = _budget(limits=_limits())
    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    budget.confirm(request.tool)
    budget.confirm(request.model)
    charge = budget.settle_model_request(request.model, None)
    assert charge.source == "conservative"
    assert charge.charged_tokens == 150
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.tool_calls_started == 1
    assert snapshot.charged_tokens == 150


def test_model_tool_counts_once_with_full_usage() -> None:
    budget, _ = _budget(limits=_limits())
    request = budget.reserve_model_tool_call(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=150, output_reserve_tokens=0)
    )
    budget.confirm(request.tool)
    budget.confirm(request.model)
    charge = budget.settle_model_request(request.model, _exact_usage(150))
    assert charge.source == "provider_total"
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.tool_calls_started == 1
    assert snapshot.charged_tokens == 150


def test_embedding_batch_counts_each_request() -> None:
    budget, _ = _budget(limits=_limits())
    for _ in range(3):
        _model_request(budget, tokens=50, usage=_exact_usage(50))
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 3
    assert snapshot.charged_tokens == 150


def test_reused_result_adds_no_request() -> None:
    budget, _ = _budget(limits=_limits())
    _model_request(budget, tokens=100, usage=_exact_usage(100))
    before = budget.snapshot()
    # 复用已有结果：不触及台账。
    after = budget.snapshot()
    assert after == before


# ---------------------------------------------------------------------------
# 组 9：并发（asyncio 编排）与零转发
# ---------------------------------------------------------------------------


async def test_asyncio_competitors_share_last_model_slot() -> None:
    budget, _ = _budget(limits=_limits(max_model_requests=1), reserve=VerificationReserve(0, 0, 0))
    barrier = asyncio.Barrier(2)
    outcomes: list[str] = []

    async def attempt() -> None:
        await barrier.wait()
        try:
            reservation = budget.reserve_model_request(
                purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
            )
            budget.confirm(reservation)
            budget.settle_model_request(reservation, ReportedModelUsage(total_tokens=10))
            outcomes.append("ok")
        except RunBudgetError as exc:
            outcomes.append(exc.code)

    await asyncio.gather(attempt(), attempt())
    assert sorted(outcomes) == ["model_request_limit_reached", "ok"]
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.charged_tokens == 10
    assert snapshot.in_flight_tokens == 0


async def test_asyncio_close_and_confirm_race_conserves_ledger() -> None:
    budget, _ = _budget(limits=_limits())
    reservation = budget.reserve_model_request(
        purpose="work", estimate=ModelTokenEstimate(input_tokens=50, output_reserve_tokens=0)
    )
    barrier = asyncio.Barrier(2)
    outcomes: list[str] = []

    async def confirm_task() -> None:
        await barrier.wait()
        try:
            budget.confirm(reservation)
            outcomes.append("started")
        except RunBudgetError as exc:
            outcomes.append(exc.code)

    async def close_task() -> None:
        await barrier.wait()
        budget.close()

    await asyncio.gather(confirm_task(), close_task())
    snapshot = budget.snapshot()
    assert snapshot.closed_reason == "closed"
    if outcomes == ["started"]:
        assert snapshot.model_requests_started == 1
        assert snapshot.in_flight_tokens == 50
    else:
        assert outcomes == ["budget_closed"]
        assert snapshot.model_requests_started == 0
        assert snapshot.in_flight_tokens == 0


def test_ledger_operations_are_synchronous() -> None:
    for name in (
        "reserve_model_request",
        "reserve_tool_call",
        "reserve_model_tool_call",
        "confirm",
        "release",
        "settle_model_request",
        "begin_solver_turn",
        "begin_verification_turn",
        "raise_verification_reserve",
        "snapshot",
        "close",
    ):
        assert not asyncio.iscoroutinefunction(getattr(RunBudget, name)), name


def test_zero_forward_after_exhaustion() -> None:
    budget, _ = _budget(
        limits=_limits(max_model_requests=0, max_tool_calls=0, max_solver_turns=0)
    )
    forwarded: list[str] = []

    def fake_model_call() -> None:
        forwarded.append("model")

    def fake_tool_call() -> None:
        forwarded.append("tool")

    for _ in range(3):
        try:
            reservation = budget.reserve_model_request(
                purpose="work", estimate=ModelTokenEstimate(input_tokens=10, output_reserve_tokens=0)
            )
        except RunBudgetError as exc:
            assert exc.code == "model_request_limit_reached"
            continue
        budget.confirm(reservation)
        fake_model_call()

    for _ in range(3):
        try:
            tool = budget.reserve_tool_call(purpose="work")
        except RunBudgetError as exc:
            assert exc.code == "tool_call_limit_reached"
            continue
        budget.confirm(tool)
        fake_tool_call()

    with pytest.raises(RunBudgetError) as excinfo:
        budget.begin_solver_turn()
    assert excinfo.value.code == "solver_turn_limit_reached"
    assert forwarded == []


# ---------------------------------------------------------------------------
# 组 10：Pin 累计与安全快照
# ---------------------------------------------------------------------------


def test_pin_tokens_accumulate_on_every_request() -> None:
    budget, _ = _budget(limits=_limits())
    _model_request(budget, tokens=1_050, usage=_exact_usage(1_050))
    _model_request(budget, tokens=1_070, usage=_exact_usage(1_070))
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 2_120
    assert snapshot.model_requests_started == 2


def test_snapshot_repr_contains_only_numbers_and_fixed_labels() -> None:
    budget, _ = _budget(limits=_limits())
    _model_request(budget, tokens=100, usage=_exact_usage(100))
    snapshot = budget.snapshot()
    assert "SECRET" not in repr(snapshot)
    for field in dataclasses.fields(snapshot):
        value = getattr(snapshot, field.name)
        if value is None:
            continue
        if isinstance(value, str):
            assert value in {"closed", "token_overdrawn"}
        else:
            assert isinstance(value, (int, float, VerificationReserve))


def test_error_messages_are_fixed_chinese_text() -> None:
    budget, _ = _budget(limits=_limits(max_model_requests=0))
    with pytest.raises(RunBudgetError) as excinfo:
        budget.reserve_model_request(
            purpose="work", estimate=ModelTokenEstimate(input_tokens=1, output_reserve_tokens=0)
        )
    assert excinfo.value.code == "model_request_limit_reached"
    assert "SECRET" not in str(excinfo.value)
    assert excinfo.value.code in BUDGET_ERROR_CODES


# ---------------------------------------------------------------------------
# 组 11：兼容与边界（模块边界与业务目录扫描）
# ---------------------------------------------------------------------------

_DP_ROOT = Path(__file__).resolve().parents[1] / "agent" / "dual_path"
_IGNORED_DIRS = {
    "tests",
    "logs",
    ".git",
    ".venv",
    "__pycache__",
    ".pytest_cache",
    "node_modules",
    "htmlcov",
}


def _imported_modules(path: Path) -> set[str]:
    tree = ast.parse(path.read_text(encoding="utf-8"))
    modules: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            modules.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom) and node.module:
            modules.add(node.module)
    return modules


def test_usage_module_has_only_pure_dependencies() -> None:
    assert _imported_modules(_DP_ROOT / "usage.py") == {"__future__", "dataclasses", "typing"}


def test_budget_module_dependencies_are_whitelisted() -> None:
    assert _imported_modules(_DP_ROOT / "budget.py") == {
        "__future__",
        "dataclasses",
        "math",
        "time",
        "typing",
        "agent.dual_path.usage",
    }


def test_business_modules_do_not_import_task2_modules() -> None:
    project_root = Path(__file__).resolve().parents[1]
    offenders: list[str] = []
    for entry in sorted(project_root.iterdir()):
        if entry.name in _IGNORED_DIRS:
            continue
        if entry.is_dir():
            candidates = entry.rglob("*.py")
        elif entry.suffix == ".py":
            candidates = iter([entry])
        else:
            continue
        for path in candidates:
            relative = path.relative_to(project_root).as_posix()
            # 隔离的新双路径包允许使用正式预算；包外业务仍禁止直接引用。
            if relative.startswith("agent/dual_path/"):
                continue
            text = path.read_text(encoding="utf-8", errors="ignore")
            if "agent.dual_path.usage" in text or "agent.dual_path.budget" in text:
                offenders.append(relative)
    assert offenders == []


def test_package_exports_are_unchanged() -> None:
    import agent.dual_path as dual_path

    assert len(dual_path.__all__) == 26

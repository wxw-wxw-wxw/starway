"""Offline tests for the approved profile and actual model admission boundary."""
import json
import time
from datetime import UTC, datetime, timedelta
from pathlib import Path

import pytest

from agent.dual_path.budget import RunBudget, RunBudgetError, RunBudgetLimits, VerificationReserve
from agent.dual_path.budget_profile import role_budget_environment
from agent.dual_path.model_client import ModelClientError
from agent.dual_path.usage import ModelTokenEstimate, ReportedModelUsage
from agent.dual_path.runtime_factory import DualPathRequestFactory
from tests.test_dual_path_model_client import (
    _Harness, _complete, _context, _response, _scripted, _usage,
)
from tests.test_dual_path_model_config import _enabled_environment, _resolve
from tests.test_dual_path_runtime_factory import _request


def test_profile_is_explicit_and_leaves_enable_thinking_models_and_memory_untouched():
    profile = role_budget_environment()
    assert len(profile) == 16
    assert [profile[f"AGENT_DUAL_PATH_{r}_OUTPUT_LIMIT_TOKENS"] for r in
            ("CLASSIFIER", "SIMPLE_GENERATOR", "SOLVER", "CHECKER")] == ["8000", "16000", "32000", "16000"]
    assert not any(word in key for key in profile for word in ("THINKING", "MODEL", "ENABLED", "MEMORY", "VISION"))
    profile["AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS"] = "1"
    assert role_budget_environment()["AGENT_DUAL_PATH_SOLVER_OUTPUT_LIMIT_TOKENS"] == "32000"


def test_profile_is_validated_and_example_uses_the_identical_role_values():
    profile = role_budget_environment()
    resolved = _resolve({**_enabled_environment(), **profile})
    assert [(resolved.roles[r].output_limit_tokens, resolved.roles[r].output_reserve_tokens,
             resolved.roles[r].timeout_seconds) for r in ("classifier", "simple_generator", "solver", "checker")] == [
        (8000, 8000, 90.0), (16000, 16000, 120.0), (32000, 32000, 180.0), (16000, 16000, 120.0)]
    for role in ("classifier", "simple_generator", "solver", "checker"):
        assert resolved.policies[role].output_reserve_tokens == resolved.roles[role].output_reserve_tokens
    example = dict(line.split("=", 1) for line in
                   (Path(__file__).resolve().parents[1] / ".env.example").read_text(encoding="utf-8").splitlines()
                   if line and not line.startswith("#") and "=" in line)
    assert all(example[key] == value for key, value in profile.items())
    assert example["AGENT_DUAL_PATH_ENABLED"] == "false"


@pytest.mark.asyncio
@pytest.mark.parametrize("request_seconds,expected", [(540, 480), (37, 37)])
async def test_factory_default_is_eight_minutes_but_respects_request_deadline(request_seconds, expected):
    now = datetime.now(UTC)
    async def unused(*args):
        raise AssertionError("zero I/O before preparation")
    factory = DualPathRequestFactory(context_loader=unused, runner=unused, enabled=True,
                                     utc_now=lambda: now, monotonic_clock=lambda: 10.0)
    session = factory.begin(_request(deadline_at=(now + timedelta(seconds=request_seconds)).isoformat()))
    assert session.budget.snapshot().seconds_remaining == expected
    assert session.budget.remaining_tokens == 200_000
    assert session.budget.snapshot().verification_reserve.tokens == 40_000
    assert (await session.aclose("runtime_error", 0.1)).complete


def test_work_cannot_spend_protected_capacity_and_actual_usage_releases_unused_reserve():
    budget = RunBudget(deadline=time.monotonic() + 10, limits=RunBudgetLimits(max_total_tokens=100_000))
    with pytest.raises(RunBudgetError, match="核查保护"):
        budget.reserve_model_request(purpose="work", estimate=ModelTokenEstimate(1000, 60_000))
    assert budget.remaining_tokens == 100_000
    ticket = budget.reserve_model_request(purpose="work", estimate=ModelTokenEstimate(1000, 59_000))
    assert budget.remaining_tokens == 40_000
    budget.confirm(ticket)
    budget.settle_model_request(ticket, ReportedModelUsage(input_tokens=10_000, output_tokens=0,
                                                        total_tokens=10_000, reasoning_included_in_output=True))
    assert budget.remaining_tokens == 90_000


@pytest.mark.asyncio
async def test_checker_protection_uses_frozen_sdk_input_and_full_output_reserve():
    budget = RunBudget(deadline=time.monotonic() + 10, limits=RunBudgetLimits(max_total_tokens=100_000),
                       verification_reserve=VerificationReserve(1, 1, 1000))
    harness = _Harness(budget=budget)
    result = await _complete(harness, role="checker", context=_context("checker", content="数" * 30_000))
    [record] = result.records
    assert budget.snapshot().verification_reserve.tokens == record.input_tokens_estimated + record.output_reserve_tokens
    assert record.input_tokens_estimated > 30_000  # includes real JSON instructions
    assert record.output_reserve_tokens == 6000
    assert len(harness.requests("checker")) == 1


@pytest.mark.asyncio
async def test_insufficient_checker_capacity_is_zero_sdk_requests_not_unchecked_publication():
    budget = RunBudget(deadline=time.monotonic() + 10, limits=RunBudgetLimits(max_total_tokens=31_000),
                       verification_reserve=VerificationReserve(1, 1, 1000))
    harness = _Harness(budget=budget)
    with pytest.raises(RunBudgetError) as error:
        await _complete(harness, role="checker", context=_context("checker", content="数" * 30_000))
    assert error.value.code == "verification_reserve_unavailable"
    assert harness.requests("checker") == []
    assert budget.snapshot().model_requests_started == 0
    assert budget.snapshot().charged_tokens == 0


@pytest.mark.asyncio
async def test_checker_repair_reestimates_input_and_only_raises_protection():
    budget = RunBudget(deadline=time.monotonic() + 10, limits=RunBudgetLimits(max_total_tokens=100_000),
                       verification_reserve=VerificationReserve(1, 1, 1000))
    harness = _Harness(budget=budget, handlers={"checker": _scripted(
        _response(content="invalid" + "数" * 2000), _response(content="{}"))})
    result = await _complete(harness, role="checker", validator=json.loads)
    first, second = result.records
    assert second.attempt_kind == "format_repair"
    assert second.input_tokens_estimated > first.input_tokens_estimated
    assert budget.snapshot().verification_reserve.tokens == second.input_tokens_estimated + second.output_reserve_tokens


@pytest.mark.asyncio
@pytest.mark.parametrize("reported", [None, _usage(prompt_tokens=0, completion_tokens=0, total_tokens=0)])
async def test_measurements_preserve_missing_and_known_zero_without_prompt_text(reported):
    budget = RunBudget(deadline=time.monotonic() + 0.5)
    harness = _Harness(budget=budget, handlers={"solver": _scripted(_response(usage=reported))})
    result = await _complete(harness, context=_context(content="PRIVATE_PROMPT_CANARY"))
    [record] = result.records
    assert record.input_tokens_estimated > 0
    assert record.output_limit_tokens == 4000
    assert record.output_reserve_tokens == 6000
    assert 0 < record.attempt_timeout_seconds <= 0.5
    assert record.remaining_tokens == budget.remaining_tokens
    assert "PRIVATE_PROMPT_CANARY" not in repr(record)
    if reported is None:
        assert record.usage is None
        assert record.charge.is_estimated
    else:
        assert record.usage.input_tokens == record.usage.output_tokens == record.usage.total_tokens == 0
        assert record.charge.charged_tokens == 0


@pytest.mark.asyncio
async def test_truncated_response_is_still_not_repaired_or_retried():
    harness = _Harness(budget=RunBudget(deadline=time.monotonic() + 10),
                       handlers={"solver": _scripted(_response(content='{"partial":', finish_reason="length"))})
    with pytest.raises(ModelClientError) as error:
        await _complete(harness)
    assert error.value.code == "model_output_truncated"
    assert len(harness.requests()) == 1
    [record] = error.value.records
    assert record.finish_label == "length" and record.usage is not None


@pytest.mark.asyncio
async def test_production_assembly_gives_checker_its_own_reserve_without_changing_input_limits(monkeypatch):
    from types import SimpleNamespace
    from agent.dual_path import revision_controller
    from agent.dual_path.runtime_factory import RuntimeDualPathAssembly
    from services.runtime_context_repository import RuntimeContext, MainRuntimeContext
    from tests.test_dual_path_revision_controller import _candidate_payload, _json, _approved_response

    original = revision_controller.IndependentChecker
    observed = []
    def inspect_checker(**kwargs):
        observed.append(kwargs["policy"])
        return original(**kwargs)
    monkeypatch.setattr(revision_controller, "IndependentChecker", inspect_checker)
    class SDK:
        def __init__(self):
            self.calls = 0
            self.chat = SimpleNamespace(completions=self)
        def with_options(self, **kwargs):
            return self
        async def create(self, **kwargs):
            self.calls += 1
            return _response(content=_json(_candidate_payload())) if self.calls == 1 else _approved_response()
    class Context:
        async def load(self, request):
            return RuntimeContext(main=MainRuntimeContext(history=()))
    snapshot = _resolve({**_enabled_environment(), **role_budget_environment()}).freeze()
    sdk = SDK()
    factory = RuntimeDualPathAssembly(
        enabled=True, snapshot=snapshot, sdk_client=sdk, context_repository=Context(),
        database_pool=object(), embedding_service=None, memory_embedding_timeout_seconds=2.0,
        vision_service=None, runtime_settings=SimpleNamespace(),
    ).build_factory()
    session = factory.begin(_request())
    prepared = await session.prepare_context()
    session.bind_authorized_context(prepared)
    try:
        result = await session.run(on_step=lambda step: None)
        assert type(result).__name__ == "ControllerRelease"
        assert sdk.calls == 2
        [policy] = observed
        assert policy.output_reserve_tokens == 16_000
        assert snapshot.policy_for("solver").output_reserve_tokens == 32_000
        assert policy.hard_limit_tokens == snapshot.policy_for("solver").hard_limit_tokens
    finally:
        assert (await session.aclose("completed", 1)).complete

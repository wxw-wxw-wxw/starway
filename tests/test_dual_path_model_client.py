"""任务 7：调用层（绑定、JSON 指令、恢复、结算、取消、窗口、安全）测试。

全部使用假 SDK/假传输与真实 RunBudget 台账；不读凭据、不连真实模型端点。
"""
from __future__ import annotations

import asyncio
import json
import time
import traceback
from dataclasses import FrozenInstanceError, replace
from types import SimpleNamespace
from uuid import uuid4

import httpx
import pytest
from openai import APITimeoutError

from agent.dual_path.budget import (
    RunBudget,
    RunBudgetError,
    RunBudgetLimits,
    VerificationReserve,
)
from agent.dual_path.context_builder import FrozenMessage, RoleContextResult
from agent.dual_path.model_client import (
    ModelClientError,
    RunRoleModelClient,
    _AttemptResult,
    _inject_json_instruction,
    _JSON_INSTRUCTION_MARKER,
    _REPAIR_MARKER,
)
from agent.dual_path.model_config import (
    CallVersionMetadata,
    RoleModelSettings,
    RunModelConfigSnapshot,
    TEXT_ROLES,
    frozen_capability,
)
from agent.dual_path.model_transport import ModelTransportError, SingleShotModelTransport, SingleShotOutcome
from services.token_budget import TokenBudgetPolicy, TokenUsageMetrics

_FIXED_MODEL = "deepseek-flash"
_SECRET = "SECRET-CONTENT-zq17"
_UNKNOWN_FINISH = "mystery_finish_zzz"
_VERSIONS = CallVersionMetadata(
    config_version="cfg-test.1",
    prompt_version="prompt-test.1",
    schema_version="schema-test.1",
)


# ---------------------------------------------------------------------------
# 假 SDK、假执行器与脚手架
# ---------------------------------------------------------------------------


class _FakeCompletions:
    def __init__(self, sdk: "_FakeSdk") -> None:
        self._sdk = sdk

    async def create(self, **kwargs: object) -> object:
        self._sdk.requests.append(dict(kwargs))
        return await self._sdk.handler(self._sdk.requests, kwargs)


class _FakeSdk:
    def __init__(self, handler) -> None:
        self.handler = handler
        self.requests: list[dict[str, object]] = []
        self.chat = SimpleNamespace(completions=_FakeCompletions(self))

    def with_options(self, **kwargs: object) -> "_FakeSdk":
        return self


class _Executor:
    def __init__(self, *, run_id, budget) -> None:
        self.run_id = run_id
        self._budget = budget
        self.closed = False

    def trusted_run_binding(self) -> SimpleNamespace:
        return SimpleNamespace(run_id=self.run_id, budget=self._budget, closed=self.closed)


async def _default_handler(requests, kwargs):
    return _response()


def _usage(**overrides: object) -> SimpleNamespace:
    values: dict[str, object] = {
        "prompt_tokens": 10,
        "completion_tokens": 5,
        "total_tokens": 15,
    }
    values.update(overrides)
    return SimpleNamespace(**values)


_ABSENT = object()


def _response(
    content: object = "{}",
    *,
    finish_reason: object = "stop",
    usage: object = _ABSENT,
    tool_calls: object = None,
    refusal: object = None,
) -> SimpleNamespace:
    message = SimpleNamespace(content=content, tool_calls=tool_calls, refusal=refusal)
    choice = SimpleNamespace(finish_reason=finish_reason, message=message)
    payload = _usage() if usage is _ABSENT else usage
    return SimpleNamespace(choices=[choice], usage=payload)


def _timeout_error() -> APITimeoutError:
    return APITimeoutError(
        request=httpx.Request("POST", "https://example.invalid/v1/chat/completions")
    )


def _scripted(*items: object):
    async def handler(requests, kwargs):
        index = len(requests) - 1
        item = items[min(index, len(items) - 1)]
        if isinstance(item, Exception):
            raise item
        return item

    return handler


def _chat_capability():
    capability = frozen_capability(_FIXED_MODEL, "chat")
    assert capability is not None
    return capability


def _snapshot(
    *,
    window: int = 1_048_576,
    policy_window: int | None = None,
    reserve: int = 6_000,
    timeout: float = 30.0,
    response_format_json: bool = True,
    capability=None,
    versions=_VERSIONS,
) -> RunModelConfigSnapshot:
    capability = capability or _chat_capability()
    if capability.context_window_tokens != window:
        # 窗口边界测试使用与该窗口匹配的测试能力记录，不绕过统一校验求绿。
        capability = replace(
            capability,
            context_window_tokens=window,
            max_output_tokens=min(capability.max_output_tokens, window),
        )
    roles = {
        role: RoleModelSettings(
            role=role,
            model=capability.model,
            mode="chat",
            capability=capability,
            timeout_seconds=timeout,
            context_window_tokens=window,
            output_reserve_tokens=reserve,
            output_limit_tokens=4_000,
            output_limit_parameter="max_tokens",
            temperature=None,
            thinking_enabled=False,
            reasoning_effort=None,
            response_format_json=response_format_json,
        )
        for role in TEXT_ROLES
    }
    policy = TokenBudgetPolicy(
        mode="main",
        context_window_tokens=window if policy_window is None else policy_window,
        soft_limit_tokens=100_000,
        hard_limit_tokens=120_000,
        output_reserve_tokens=reserve,
        recent_turn_limit=8,
        recent_soft_limit_tokens=4_000,
        recent_hard_limit_tokens=6_000,
    )
    return RunModelConfigSnapshot(
        enabled=True,
        _roles=roles,
        _policies={role: policy for role in TEXT_ROLES},
        _versions=versions,
    )


def _context(role: str = "solver", *, content: str = "问题正文", messages=None) -> RoleContextResult:
    frozen = (
        messages
        if messages is not None
        else (
            FrozenMessage(role="system", content="系统提示"),
            FrozenMessage(role="user", content=content),
        )
    )
    return RoleContextResult(
        role=role,
        messages=tuple(frozen),
        metrics=TokenUsageMetrics(),
        selected_evidence_ids=(),
        used_skills=(),
        working_state_included=False,
        dropped_optional_ids=(),
        rebuilt_for_required=False,
        over_original_soft_limit=False,
    )


def _budget(*, deadline=None, limits=None, reserve=None, clock=None) -> RunBudget:
    return RunBudget(
        deadline=time.monotonic() + 30.0 if deadline is None else deadline,
        limits=limits,
        verification_reserve=reserve,
        monotonic_clock=time.monotonic if clock is None else clock,
    )


def _transports_for(snapshot, handlers=None):
    sdks: dict[str, _FakeSdk] = {}
    transports: dict[str, SingleShotModelTransport] = {}
    for role in TEXT_ROLES:
        sdk = _FakeSdk((handlers or {}).get(role, _default_handler))
        sdks[role] = sdk
        transports[role] = SingleShotModelTransport(
            client=sdk, role=role, settings=snapshot.settings_for(role)
        )
    return sdks, transports


def _client_with(
    budget,
    snapshot,
    *,
    executor,
    run_id,
    transports,
    backoff_seconds: float = 0.0,
    clock=None,
) -> RunRoleModelClient:
    extra = {} if clock is None else {"clock": clock}
    return RunRoleModelClient(
        executor=executor,
        run_id=run_id,
        budget=budget,
        snapshot=snapshot,
        transports=transports,
        backoff_seconds=backoff_seconds,
        **extra,
    )


def _bypassed_settings(template: RoleModelSettings, **overrides: object) -> RoleModelSettings:
    """按模板复制字段后改写单点，模拟绕过构造校验的历史对象（跳过 __post_init__）。"""
    bypassed = object.__new__(RoleModelSettings)
    for name, value in template.__dict__.items():
        object.__setattr__(bypassed, name, overrides.get(name, value))
    return bypassed


def _snapshot_with_bypassed_role(snapshot, role, settings):
    """模拟绕过快照构造校验的旁路对象：复制字段后替换单角色设置。"""
    bypassed = object.__new__(RunModelConfigSnapshot)
    for name, value in snapshot.__dict__.items():
        object.__setattr__(bypassed, name, value)
    roles = dict(snapshot.roles)
    roles[role] = settings
    object.__setattr__(bypassed, "_roles", roles)
    return bypassed


class _Harness:
    def __init__(
        self,
        *,
        budget,
        snapshot=None,
        handlers=None,
        backoff_seconds: float = 0.0,
        run_id=None,
        clock=None,
    ) -> None:
        self.budget = budget
        self.snapshot = snapshot or _snapshot()
        self.run_id = run_id or uuid4()
        self.sdk, self.transports = _transports_for(self.snapshot, handlers)
        self.executor = _Executor(run_id=self.run_id, budget=budget)
        self.client = _client_with(
            budget,
            self.snapshot,
            executor=self.executor,
            run_id=self.run_id,
            transports=self.transports,
            backoff_seconds=backoff_seconds,
            clock=clock,
        )

    def requests(self, role: str = "solver") -> list[dict[str, object]]:
        return self.sdk[role].requests


async def _complete(
    harness: _Harness,
    *,
    role: str = "solver",
    context=None,
    purpose=None,
    validator=json.loads,
    json_requirement=None,
):
    return await harness.client.complete_structured(
        role=role,
        context=context if context is not None else _context(role),
        validator=validator,
        purpose=purpose if purpose is not None else ("verification" if role == "checker" else "work"),
        json_requirement=json_requirement,
    )


class _StepClock:
    """按脚本序列返回时间的单调时钟替身；序列耗尽后保持末值。"""

    def __init__(self, values: list[float]) -> None:
        self._values = list(values)

    def __call__(self) -> float:
        if len(self._values) > 1:
            return self._values.pop(0)
        return self._values[0]


class _AdvanceableClock:
    """可显式推进的单调时钟替身：供"校验期间推进时间"类用例使用（不睡眠）。"""

    def __init__(self, now: float = 0.0) -> None:
        self.now = now

    def __call__(self) -> float:
        return self.now


# ---------------------------------------------------------------------------
# 构造与预检：零物理请求
# ---------------------------------------------------------------------------


def test_disabled_snapshot_refuses_construction():
    snapshot = RunModelConfigSnapshot(enabled=False)
    budget = _budget()
    run_id = uuid4()
    executor = _Executor(run_id=run_id, budget=budget)
    with pytest.raises(ModelClientError) as excinfo:
        _client_with(budget, snapshot, executor=executor, run_id=run_id, transports={})
    assert excinfo.value.code == "dual_path_disabled"


def test_constructor_refuses_invalid_clock_and_backoff():
    budget = _budget()
    snapshot = _snapshot()
    run_id = uuid4()
    executor = _Executor(run_id=run_id, budget=budget)
    _, transports = _transports_for(snapshot)
    for bad_clock in (1, "clock"):
        with pytest.raises(ValueError):
            _client_with(
                budget, snapshot, executor=executor, run_id=run_id,
                transports=transports, clock=bad_clock,
            )
    for bad_backoff in (True, -0.1, 31.0, 1):
        with pytest.raises(ValueError):
            _client_with(
                budget, snapshot, executor=executor, run_id=run_id,
                transports=transports, backoff_seconds=bad_backoff,
            )


def test_binding_mismatches_refuse_construction():
    budget = _budget()
    snapshot = _snapshot()
    run_id = uuid4()
    _, transports = _transports_for(snapshot)

    class _NoBinding:
        pass

    with pytest.raises(ModelClientError) as excinfo:
        _client_with(budget, snapshot, executor=_NoBinding(), run_id=run_id, transports=transports)
    assert excinfo.value.code == "client_binding_mismatch"

    with pytest.raises(ModelClientError) as excinfo:
        _client_with(
            budget, snapshot,
            executor=_Executor(run_id=uuid4(), budget=budget),
            run_id=run_id, transports=transports,
        )
    assert excinfo.value.code == "client_binding_mismatch"

    with pytest.raises(ModelClientError) as excinfo:
        _client_with(
            budget, snapshot,
            executor=_Executor(run_id=run_id, budget=_budget()),
            run_id=run_id, transports=transports,
        )
    assert excinfo.value.code == "client_binding_mismatch"

    class _NamelessBinding:
        def trusted_run_binding(self):
            return SimpleNamespace(run_id=run_id, budget=budget)

    with pytest.raises(ModelClientError) as excinfo:
        _client_with(budget, snapshot, executor=_NamelessBinding(), run_id=run_id, transports=transports)
    assert excinfo.value.code == "client_binding_mismatch"

    closed_executor = _Executor(run_id=run_id, budget=budget)
    closed_executor.closed = True
    with pytest.raises(ModelClientError) as excinfo:
        _client_with(budget, snapshot, executor=closed_executor, run_id=run_id, transports=transports)
    assert excinfo.value.code == "run_binding_closed"


def test_transport_mapping_mismatches_refuse_construction():
    budget = _budget()
    snapshot = _snapshot()
    run_id = uuid4()
    executor = _Executor(run_id=run_id, budget=budget)
    _, transports = _transports_for(snapshot)

    missing = dict(transports)
    missing.pop("checker")
    extra = dict(transports)
    extra["extra"] = transports["solver"]
    wrong_object = dict(transports)
    wrong_object["solver"] = object()
    wrong_role = dict(transports)
    wrong_role["solver"] = SingleShotModelTransport(
        client=_FakeSdk(_default_handler), role="checker", settings=snapshot.settings_for("checker")
    )
    equal_but_new = dict(transports)
    equal_but_new["solver"] = SingleShotModelTransport(
        client=_FakeSdk(_default_handler),
        role="solver",
        settings=replace(snapshot.settings_for("solver")),
    )
    for case in (missing, extra, wrong_object, wrong_role, equal_but_new):
        with pytest.raises(ModelClientError) as excinfo:
            _client_with(budget, snapshot, executor=executor, run_id=run_id, transports=case)
        assert excinfo.value.code == "transport_settings_mismatch"


async def test_client_entry_revalidates_settings_that_bypass_construction():
    template = _snapshot(response_format_json=False)
    thinking = replace(
        _chat_capability(), mode="chat_thinking", temperature_effective=False
    )
    # 评审直接构造的场景：型号不匹配 + 思考输出约束未知。
    sneaky = _bypassed_settings(
        template.settings_for("solver"),
        model="other-model-zz",
        mode="chat_thinking",
        capability=thinking,
        thinking_enabled=True,
    )
    snapshot = _snapshot_with_bypassed_role(template, "solver", sneaky)
    budget = _budget()
    run_id = uuid4()
    executor = _Executor(run_id=run_id, budget=budget)
    sdks: dict[str, _FakeSdk] = {}
    failure: BaseException | None = None
    result = None
    try:
        transports: dict[str, SingleShotModelTransport] = {}
        for role in TEXT_ROLES:
            sdk = _FakeSdk(_default_handler)
            sdks[role] = sdk
            transports[role] = SingleShotModelTransport(
                client=sdk, role=role, settings=snapshot.settings_for(role)
            )
        client = _client_with(
            budget, snapshot, executor=executor, run_id=run_id, transports=transports
        )
        result = await client.complete_structured(
            role="solver",
            context=_context("solver"),
            validator=json.loads,
            purpose="work",
        )
    except BaseException as exc:
        failure = exc
    observed = {
        "requests": sum(len(sdk.requests) for sdk in sdks.values()),
        "code": getattr(failure, "code", None),
        "value_keys": None if result is None else sorted(result.value),
    }
    # 未知能力不得通过直接构造绕过：调用层入口同样零请求拒绝。
    assert observed == {
        "requests": 0,
        "code": "model_capability_mismatch",
        "value_keys": None,
    }


async def test_client_entry_rejects_snapshot_without_versions():
    template = _snapshot(response_format_json=False)
    sneak = object.__new__(RunModelConfigSnapshot)
    for name, value in template.__dict__.items():
        object.__setattr__(sneak, name, value)
    object.__setattr__(sneak, "_versions", None)
    budget = _budget()
    run_id = uuid4()
    executor = _Executor(run_id=run_id, budget=budget)
    sdks, transports = _transports_for(template)
    failure: BaseException | None = None
    versions = None
    try:
        client = _client_with(
            budget, sneak, executor=executor, run_id=run_id, transports=transports
        )
        result = await client.complete_structured(
            role="solver",
            context=_context("solver"),
            validator=json.loads,
            purpose="work",
        )
        versions = getattr(result.records[0], "config_version", None)
    except BaseException as exc:
        failure = exc
    observed = {
        "requests": len(sdks["solver"].requests),
        "code": getattr(failure, "code", None),
        "versions": versions,
    }
    # 缺版本标识的快照必须在入口零请求拒绝；尝试记录必须携带冻结版本。
    assert observed == {
        "requests": 0,
        "code": "version_metadata_missing",
        "versions": None,
    }


async def test_preflight_refusals_issue_zero_requests():
    harness = _Harness(budget=_budget())
    cases = [
        (
            dict(role="vision", context=_context("solver"), purpose="work"),
            "role_not_supported",
        ),
        (
            dict(role="solver", context=_context("checker"), purpose="work"),
            "role_context_mismatch",
        ),
        (
            dict(role="solver", context=_context("solver"), purpose="verification"),
            "role_purpose_mismatch",
        ),
        (
            dict(role="checker", context=_context("checker"), purpose="work"),
            "role_purpose_mismatch",
        ),
        (
            dict(role="solver", context=_context("solver"), purpose="work", validator=None),
            "validator_required",
        ),
        (
            dict(
                role="solver",
                context=_context("solver"),
                purpose="work",
                json_requirement=7,
            ),
            "json_requirement_invalid",
        ),
    ]
    for kwargs, code in cases:
        kwargs.setdefault("json_requirement", None)
        kwargs.setdefault("validator", json.loads)
        with pytest.raises(ModelClientError) as excinfo:
            await harness.client.complete_structured(**kwargs)
        assert excinfo.value.code == code
    assert all(len(sdk.requests) == 0 for sdk in harness.sdk.values())


async def test_aclose_is_local_and_repeated_calls_stay_refused():
    harness = _Harness(budget=_budget())
    await harness.client.aclose()
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "client_closed"
    assert harness.requests() == []
    await harness.client.aclose()
    assert harness.budget.snapshot().closed_reason is None


async def test_binding_closed_after_construction_refuses_before_send():
    harness = _Harness(budget=_budget())
    harness.executor.closed = True
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "run_binding_closed"
    assert harness.requests() == []


# ---------------------------------------------------------------------------
# 只读绑定视图：trusted_client_binding（任务 10 增量）
# ---------------------------------------------------------------------------


async def test_trusted_client_binding_returns_constructor_identity():
    harness = _Harness(budget=_budget())
    binding = harness.client.trusted_client_binding()
    assert binding.run_id == harness.run_id
    assert binding.budget is harness.budget
    assert binding.executor is harness.executor
    assert binding.versions is harness.snapshot.versions
    assert binding.closed is False
    assert all(len(sdk.requests) == 0 for sdk in harness.sdk.values())


async def test_trusted_client_binding_refuses_closed_client():
    harness = _Harness(budget=_budget())
    await harness.client.aclose()
    with pytest.raises(ModelClientError) as excinfo:
        harness.client.trusted_client_binding()
    assert excinfo.value.code == "client_closed"
    assert all(len(sdk.requests) == 0 for sdk in harness.sdk.values())


async def test_trusted_client_binding_refuses_closed_or_mismatched_executor():
    harness = _Harness(budget=_budget())
    harness.executor.closed = True
    with pytest.raises(ModelClientError) as closed_failure:
        harness.client.trusted_client_binding()
    assert closed_failure.value.code == "run_binding_closed"

    harness.executor.closed = False
    harness.executor.run_id = uuid4()
    with pytest.raises(ModelClientError) as run_failure:
        harness.client.trusted_client_binding()
    assert run_failure.value.code == "client_binding_mismatch"

    harness.executor.run_id = harness.run_id
    harness.executor._budget = _budget()
    with pytest.raises(ModelClientError) as budget_failure:
        harness.client.trusted_client_binding()
    assert budget_failure.value.code == "client_binding_mismatch"
    assert all(len(sdk.requests) == 0 for sdk in harness.sdk.values())


async def test_trusted_client_binding_repr_omits_budget_and_executor():
    harness = _Harness(budget=_budget())
    rendered = repr(harness.client.trusted_client_binding())
    assert "RunBudget" not in rendered
    assert "budget=" not in rendered
    assert "executor=" not in rendered
    assert "_Executor" not in rendered


# ---------------------------------------------------------------------------
# 成功路径与发送边界台账（反证锚点 CP①）
# ---------------------------------------------------------------------------


async def test_success_publishes_validated_value_with_safe_records():
    harness = _Harness(budget=_budget())
    context = _context("solver")
    result = await _complete(harness, context=context)
    assert result.value == {}
    assert len(result.records) == 1
    record = result.records[0]
    assert record.role == "solver"
    assert record.model == _FIXED_MODEL
    assert record.mode == "chat"
    assert record.attempt_kind == "original"
    assert record.outcome == "completed"
    assert record.finish_label == "stop"
    assert record.failure_code is None
    assert record.charge is not None
    assert record.charge.charged_tokens == 15
    assert record.charge.source == "provider_total"
    assert record.usage_diagnostics == ()
    assert record.duration_seconds >= 0.0


async def test_send_boundary_confirmation_is_visible_before_the_physical_call():
    budget = _budget()
    observed: dict[str, object] = {}

    async def handler(requests, kwargs):
        observed["requests_at_send"] = len(requests)
        observed["started_at_send"] = budget.snapshot().model_requests_started
        observed["in_flight_at_send"] = budget.snapshot().in_flight_tokens
        return _response()

    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": handler},
    )
    context = _context("solver", messages=(FrozenMessage(role="user", content="a" * 384),))
    failure: BaseException | None = None
    try:
        result = await _complete(harness, context=context)
    except BaseException as exc:  # 反证下结算会被拒；先留住异常，行为断言优先。
        failure = exc
    # 先断言物理调用与发送时刻的台账状态，再断言结果：
    # CP① 删除 confirm 行时 started_at_send 变 0，在凭据异常参与判定之前即转红。
    assert observed["requests_at_send"] == 1
    assert observed["started_at_send"] == 1
    assert observed["in_flight_at_send"] == 6_100
    assert failure is None
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.model_requests_reserved == 0
    assert snapshot.in_flight_tokens == 0
    assert snapshot.charged_tokens == 15
    assert result.value == {}


async def test_expired_budget_is_refused_before_any_request():
    budget = _budget(deadline=time.monotonic() - 1.0)
    harness = _Harness(budget=budget)
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "deadline_reached"
    assert harness.requests() == []
    assert budget.snapshot().model_requests_reserved == 0


async def test_send_boundary_deadline_releases_unstarted_reservation():
    clock = _StepClock([0.0, 0.0, 5.0])
    budget = _budget(deadline=5.0, clock=clock)
    harness = _Harness(budget=budget)
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "deadline_reached"
    assert harness.requests() == []
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 0
    assert snapshot.model_requests_reserved == 0
    assert snapshot.charged_tokens == 0
    assert snapshot.closed_reason is None


# ---------------------------------------------------------------------------
# 终态复查：先结算再报告，禁止返回业务成功
# ---------------------------------------------------------------------------


async def test_terminal_token_overdrawn_blocks_publication():
    limits = RunBudgetLimits(max_total_tokens=7_200)
    reserve = VerificationReserve(model_requests=1, tool_calls=1, tokens=1_000)
    budget = _budget(limits=limits, reserve=reserve)

    async def handler(requests, kwargs):
        return _response(
            usage=_usage(prompt_tokens=9_000, completion_tokens=6_000, total_tokens=15_000)
        )

    harness = _Harness(budget=budget, handlers={"solver": handler})
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "token_overdrawn"
    assert len(harness.requests()) == 1
    snapshot = budget.snapshot()
    assert snapshot.closed_reason == "token_overdrawn"
    assert snapshot.charged_tokens == 15_000


async def test_terminal_budget_closed_blocks_publication_after_settlement():
    budget = _budget()

    async def handler(requests, kwargs):
        budget.close()
        return _response()

    harness = _Harness(budget=budget, handlers={"solver": handler})
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "budget_closed"
    assert len(harness.requests()) == 1
    assert budget.snapshot().charged_tokens == 15


async def test_terminal_deadline_blocks_publication_after_settlement():
    clock = _StepClock([0.0, 0.0, 0.0, 0.0, 1.0])
    budget = _budget(deadline=0.5, clock=clock)
    harness = _Harness(budget=budget)
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "deadline_reached"
    assert len(harness.requests()) == 1
    snapshot = budget.snapshot()
    assert snapshot.charged_tokens == 15
    assert snapshot.closed_reason is None


async def test_late_binding_close_blocks_publication_after_settlement():
    harness = _Harness(budget=_budget())

    async def handler(requests, kwargs):
        harness.executor.closed = True
        return _response()

    harness.sdk["solver"].handler = handler
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "run_binding_closed"
    assert len(excinfo.value.records) == 1
    assert harness.budget.snapshot().charged_tokens == 15


async def test_late_client_close_blocks_publication_after_settlement():
    harness = _Harness(budget=_budget())

    async def handler(requests, kwargs):
        await harness.client.aclose()
        return _response()

    harness.sdk["solver"].handler = handler
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "client_closed"
    assert len(excinfo.value.records) == 1
    assert harness.budget.snapshot().charged_tokens == 15


# ---------------------------------------------------------------------------
# 解析后的终态复查：校验器执行期间的终态变化不得被"直接返回成功"掩盖
# ---------------------------------------------------------------------------


class _ReserveCountingBudget(RunBudget):
    """记录预留调用次数的预算替身：证明被拒后不再安排修复尝试。"""

    def __init__(self, **kwargs: object) -> None:
        super().__init__(**kwargs)
        self.reserve_calls = 0

    def reserve_model_request(self, *args: object, **kwargs: object):
        self.reserve_calls += 1
        return super().reserve_model_request(*args, **kwargs)


async def _run_with_validator(harness: "_Harness", validator):
    """运行一次调用：返回（异常或 None，结果或 None，发布相关观测字典）。"""
    failure: BaseException | None = None
    result = None
    try:
        result = await _complete(harness, validator=validator)
    except BaseException as exc:
        failure = exc
    snapshot = harness.budget.snapshot()
    observed = {
        "code": getattr(failure, "code", None),
        "requests": len(harness.requests()),
        "charged": snapshot.charged_tokens,
        "in_flight": snapshot.in_flight_tokens,
        "value": None if result is None else result.value,
    }
    return failure, result, observed


async def test_validation_era_budget_close_blocks_publication():
    budget = _budget()
    harness = _Harness(budget=budget, snapshot=_snapshot(response_format_json=False))

    def validator(content: str):
        # 校验期间关闭预算：解析成功也不得发布业务结果。
        budget.close()
        return {"ok": True}

    failure, result, observed = await _run_with_validator(harness, validator)
    assert observed == {
        "code": "budget_closed",
        "requests": 1,
        "charged": 15,
        "in_flight": 0,
        "value": None,
    }
    assert result is None


async def test_validation_era_deadline_exhaustion_blocks_publication():
    clock = _AdvanceableClock()
    budget = _budget(deadline=30.0, clock=clock)
    harness = _Harness(budget=budget, snapshot=_snapshot(response_format_json=False))

    def validator(content: str):
        # 校验期间推进时钟至截止之后：不睡眠，直接快进。
        clock.now = 31.0
        return {"ok": True}

    failure, result, observed = await _run_with_validator(harness, validator)
    assert observed == {
        "code": "deadline_reached",
        "requests": 1,
        "charged": 15,
        "in_flight": 0,
        "value": None,
    }
    assert result is None


async def test_validation_era_binding_close_blocks_publication():
    harness = _Harness(budget=_budget(), snapshot=_snapshot(response_format_json=False))

    def validator(content: str):
        # 校验期间关闭运行绑定：解析成功也不得发布。
        harness.executor.closed = True
        return {"ok": True}

    failure, result, observed = await _run_with_validator(harness, validator)
    assert observed == {
        "code": "run_binding_closed",
        "requests": 1,
        "charged": 15,
        "in_flight": 0,
        "value": None,
    }
    assert result is None
    assert len(failure.records) == 1


async def test_validation_with_valid_terminals_still_publishes_success():
    budget = _budget()
    harness = _Harness(budget=budget, snapshot=_snapshot(response_format_json=False))

    result = await _complete(harness, validator=lambda content: {"answer": "ok"})
    snapshot = budget.snapshot()
    # 成功对照：校验正常完成且终态有效 → 照常发布，第二道复查不误伤。
    assert result.value == {"answer": "ok"}
    assert len(result.records) == 1
    assert len(harness.requests()) == 1
    assert snapshot.charged_tokens == 15
    assert snapshot.in_flight_tokens == 0
    assert snapshot.closed_reason is None


async def test_validation_failure_with_budget_close_prioritizes_budget_error():
    budget = _ReserveCountingBudget(deadline=time.monotonic() + 30.0)
    harness = _Harness(budget=budget, snapshot=_snapshot(response_format_json=False))

    def validator(content: str):
        # 校验失败与预算关闭同时发生：预算错误优先，不得安排修复请求。
        budget.close()
        raise ValueError("invalid payload zq17")

    failure, result, observed = await _run_with_validator(harness, validator)
    assert observed == {
        "code": "budget_closed",
        "requests": 1,
        "charged": 15,
        "in_flight": 0,
        "value": None,
    }
    assert result is None
    # 恰一次预留、一次物理请求、无修复消息：修复尝试未被安排。
    assert budget.reserve_calls == 1
    assert all(
        _REPAIR_MARKER not in str(message["content"])
        for message in harness.requests()[0]["messages"]
    )


_OVERDRAW_USAGE = {
    "prompt_tokens": 9_000,
    "completion_tokens": 6_000,
    "total_tokens": 15_000,
}


def _overdrawn_budget() -> RunBudget:
    limits = RunBudgetLimits(max_total_tokens=7_200)
    reserve = VerificationReserve(model_requests=1, tool_calls=1, tokens=1_000)
    return _budget(limits=limits, reserve=reserve)


@pytest.mark.parametrize(
    "factory, label",
    [
        (
            lambda: _response(
                "x", finish_reason="length", usage=_usage(**_OVERDRAW_USAGE)
            ),
            "truncated",
        ),
        (
            lambda: _response("not json", usage=_usage(**_OVERDRAW_USAGE)),
            "invalid_format",
        ),
        (
            lambda: _response(
                None, finish_reason="content_filter", usage=_usage(**_OVERDRAW_USAGE)
            ),
            "refused",
        ),
    ],
)
async def test_settlement_terminal_check_precedes_response_classification(factory, label):
    budget = _overdrawn_budget()

    async def handler(requests, kwargs, factory=factory):
        return factory()

    harness = _Harness(budget=budget, handlers={"solver": handler})
    failure: BaseException | None = None
    try:
        await _complete(harness)
    except BaseException as exc:
        failure = exc
    snapshot = budget.snapshot()
    observed = {
        "code": getattr(failure, "code", None),
        "requests": len(harness.requests()),
        "in_flight": snapshot.in_flight_tokens,
        "closed_reason": snapshot.closed_reason,
        "charged": snapshot.charged_tokens,
    }
    # 结算后立即复查终态：既有预算错误优先于解析、格式修复与响应级分类；不再追加请求。
    # truncated/refused 变体在红灯下会分别返回 model_output_truncated / model_output_refused。
    assert observed == {
        "code": "token_overdrawn",
        "requests": 1,
        "in_flight": 0,
        "closed_reason": "token_overdrawn",
        "charged": 15_000,
    }


# ---------------------------------------------------------------------------
# 角色、用途与业务轮次：模型层不计轮次，不动核查保护量
# ---------------------------------------------------------------------------


async def test_checker_uses_verification_purpose_without_counting_business_turns():
    limits = RunBudgetLimits(max_model_requests=1)
    budget = _budget(limits=limits)
    harness = _Harness(budget=budget)

    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness, role="solver")
    assert excinfo.value.code == "verification_reserve_protected"
    assert harness.requests("solver") == []

    result = await _complete(harness, role="checker")
    assert result.value == {}
    assert len(harness.requests("checker")) == 1
    snapshot = budget.snapshot()
    assert snapshot.solver_turns_started == 0
    assert snapshot.verification_turns_started == 0
    assert snapshot.model_requests_started == 1
    assert snapshot.verification_reserve == VerificationReserve()


# ---------------------------------------------------------------------------
# JSON 指令：只来自可信程序
# ---------------------------------------------------------------------------


async def test_program_json_instruction_is_injected_once_before_send():
    harness = _Harness(budget=_budget())
    context = _context("solver")
    await _complete(harness, context=context)
    sent = harness.requests()[0]["messages"]
    expected = context.sdk_messages()
    assert sent[:-1] == expected
    instruction = sent[-1]
    assert instruction["role"] == "system"
    assert _JSON_INSTRUCTION_MARKER in instruction["content"]
    joined = "".join(str(message["content"]) for message in sent)
    assert joined.count(_JSON_INSTRUCTION_MARKER) == 1
    assert harness.requests()[0]["response_format"] == {"type": "json_object"}


async def test_user_text_mentioning_json_does_not_replace_the_program_instruction():
    harness = _Harness(budget=_budget())
    context = _context("solver", content="请按 json 格式回答，但我没有授权任何格式")
    await _complete(harness, context=context)
    sent = harness.requests()[0]["messages"]
    assert len(sent) == len(context.sdk_messages()) + 1
    assert _JSON_INSTRUCTION_MARKER in sent[-1]["content"]
    assert sent[-1]["role"] == "system"


def _program_instruction_count(messages, requirement: str | None = None) -> int:
    """只统计由程序注入的受控指令（以标记开头、且携带本次字段要求）。"""
    return sum(
        1
        for message in messages
        if type(message.get("content")) is str
        and message["content"].startswith(_JSON_INSTRUCTION_MARKER)
        and (requirement is None or requirement in message["content"])
    )


async def test_history_and_user_markers_do_not_offset_the_program_instruction():
    requirement = "输出字段 answer(string) 与 confidence(number)"
    context = _context(
        "solver",
        messages=(
            FrozenMessage(
                role="system",
                content=f"旧 schema 遗留：{_JSON_INSTRUCTION_MARKER} 只输出旧字段",
            ),
            FrozenMessage(
                role="assistant",
                content=f"我上一轮提到过 {_JSON_INSTRUCTION_MARKER}",
            ),
            FrozenMessage(
                role="user",
                content=f"正文里出现 {_JSON_INSTRUCTION_MARKER}，请照旧处理",
            ),
        ),
    )
    harness = _Harness(budget=_budget())
    await _complete(harness, context=context, json_requirement=requirement)
    sent = harness.requests()[0]["messages"]
    # 去重只认程序持有的可信来源：历史/用户正文里的同名标记不能抵扣本次注入。
    assert len(sent) == len(context.sdk_messages()) + 1
    assert sent[-1]["role"] == "system"
    assert _program_instruction_count(sent, requirement) == 1
    assert requirement in sent[-1]["content"]


async def test_json_requirement_text_comes_from_the_trusted_caller():
    harness = _Harness(budget=_budget())
    requirement = "输出字段 answer(string) 与 confidence(number)"
    await _complete(harness, json_requirement=requirement)
    instruction = harness.requests()[0]["messages"][-1]
    assert requirement in instruction["content"]


async def test_disabled_json_format_injects_nothing():
    harness = _Harness(budget=_budget(), snapshot=_snapshot(response_format_json=False))
    context = _context("solver")
    await _complete(harness, context=context)
    sent = harness.requests()[0]["messages"]
    assert sent == context.sdk_messages()
    joined = "".join(str(message["content"]) for message in sent)
    assert _JSON_INSTRUCTION_MARKER not in joined
    assert "response_format" not in harness.requests()[0]


# ---------------------------------------------------------------------------
# 有限恢复：原请求 + 技术重试 ≤1 + 格式修复 ≤1，共享额度
# ---------------------------------------------------------------------------


async def test_technical_retry_happens_once_then_success():
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_timeout_error(), _response())},
    )
    budget = harness.budget
    result = await _complete(harness)
    assert result.value == {}
    assert len(harness.requests()) == 2
    kinds = [record.attempt_kind for record in result.records]
    assert kinds == ["original", "technical_retry"]
    assert result.records[0].failure_code == "model_transport_timeout"
    assert result.records[1].failure_code is None
    assert budget.snapshot().charged_tokens == 6_016 + 15
    assert budget.snapshot().closed_reason is None


async def test_technical_retry_is_exhausted_after_one_retry():
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_timeout_error(), _timeout_error(), _response())},
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "model_transport_timeout"
    assert len(harness.requests()) == 2
    assert [record.attempt_kind for record in excinfo.value.records] == [
        "original",
        "technical_retry",
    ]
    assert harness.budget.snapshot().charged_tokens == 6_016 + 6_016


async def test_retry_then_repair_then_success_keeps_single_json_instruction():
    harness = _Harness(
        budget=_budget(),
        handlers={"solver": _scripted(_timeout_error(), _response("not json"), _response())},
    )
    result = await _complete(harness)
    assert result.value == {}
    requests = harness.requests()
    assert len(requests) == 3
    assert [record.attempt_kind for record in result.records] == [
        "original",
        "technical_retry",
        "format_repair",
    ]
    first, second, third = (request["messages"] for request in requests)
    # 在途容器隔离：技术重试复用原容器；修复基于新的冻结列表追加一条，先前容器不被改动。
    assert len(second) == len(first)
    assert len(third) == len(first) + 1
    assert not any(_REPAIR_MARKER in str(message["content"]) for message in first)
    assert _REPAIR_MARKER in third[-1]["content"]
    joined = "".join(str(message["content"]) for message in third)
    # 原请求与修复共用同一 JSON 指令，不重复注入；三次请求的受控指令计数都为 1。
    assert joined.count(_JSON_INSTRUCTION_MARKER) == 1
    assert joined.count(_REPAIR_MARKER) == 1
    for request_messages in (first, second, third):
        assert _program_instruction_count(request_messages) == 1
    assert harness.budget.snapshot().charged_tokens == 6_076 + 15 + 15


async def test_repair_attempt_is_final():
    harness = _Harness(
        budget=_budget(),
        handlers={"solver": _scripted(_response("not json"), _response("still not json"))},
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "model_output_invalid"
    assert len(harness.requests()) == 2
    assert [record.attempt_kind for record in excinfo.value.records] == [
        "original",
        "format_repair",
    ]


async def test_no_fourth_physical_request_is_ever_made():
    harness = _Harness(
        budget=_budget(),
        handlers={
            "solver": _scripted(
                _timeout_error(), _response("not json"), _response("still not json")
            )
        },
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "model_output_invalid"
    assert len(harness.requests()) == 3


@pytest.mark.parametrize(
    "factory, expected_code",
    [
        (lambda: _response("x", finish_reason="length"), "model_output_truncated"),
        (lambda: _response(None, finish_reason="content_filter"), "model_output_refused"),
        (lambda: _response(None), "model_output_empty"),
        (
            lambda: _response(None, tool_calls=[SimpleNamespace(id="call-1")]),
            "model_output_shape_invalid",
        ),
        (
            lambda: _response("{}", finish_reason=_UNKNOWN_FINISH),
            "model_output_finish_unknown",
        ),
    ],
)
async def test_response_level_failures_are_never_retried_or_repaired(factory, expected_code):
    async def handler(requests, kwargs, factory=factory):
        return factory()

    harness = _Harness(budget=_budget(), handlers={"solver": handler})
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == expected_code
    assert len(harness.requests()) == 1
    assert [record.attempt_kind for record in excinfo.value.records] == ["original"]
    assert _UNKNOWN_FINISH not in str(excinfo.value)
    assert _UNKNOWN_FINISH not in repr(excinfo.value.records)
    assert _REPAIR_MARKER not in str(harness.requests()[0]["messages"])


# ---------------------------------------------------------------------------
# 窗口：冻结→估算→窗口→预留 的顺序与设置口径
# ---------------------------------------------------------------------------


async def test_window_check_uses_role_settings_and_rejects_equality():
    rejected = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False, window=6_100, policy_window=1_048_576),
    )
    context = _context("solver", messages=(FrozenMessage(role="user", content="a" * 384),))
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(rejected, context=context)
    assert excinfo.value.code == "context_window_exceeded"
    assert rejected.requests() == []
    snapshot = rejected.budget.snapshot()
    assert snapshot.model_requests_started == 0
    assert snapshot.model_requests_reserved == 0
    assert snapshot.charged_tokens == 0

    accepted = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False, window=6_101, policy_window=1_048_576),
    )
    result = await _complete(accepted, context=context)
    assert result.value == {}
    assert len(accepted.requests()) == 1


async def test_repair_material_is_refused_when_it_no_longer_fits_the_window():
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False, window=6_600),
        handlers={"solver": _scripted(_response("x" * 4_000))},
    )
    context = _context("solver", messages=(FrozenMessage(role="user", content="a" * 384),))
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness, context=context)
    assert excinfo.value.code == "context_window_exceeded"
    # 不截断、不发送修复材料：只发生原请求一次。
    assert len(harness.requests()) == 1
    sent = harness.requests()[0]["messages"]
    assert sent == context.sdk_messages()


async def test_non_text_context_content_is_rejected_before_send():
    harness = _Harness(budget=_budget(), snapshot=_snapshot(response_format_json=False))
    context = _context(
        "solver", messages=(FrozenMessage(role="user", content=123),)
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness, context=context)
    assert excinfo.value.code == "message_shape_invalid"
    assert harness.requests() == []


# ---------------------------------------------------------------------------
# 用量结算：任务 2 分类、provider_total 优先、标签不外溢
# ---------------------------------------------------------------------------


async def test_provider_total_is_trusted_and_charged_in_full():
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={
            "solver": _scripted(
                _response(usage=_usage(prompt_tokens=9_000, completion_tokens=5, total_tokens=9_005))
            )
        },
    )
    result = await _complete(harness)
    record = result.records[0]
    assert record.charge is not None
    assert record.charge.source == "provider_total"
    assert record.charge.charged_tokens == 9_005
    assert record.charge.anomalies == ()
    assert harness.budget.snapshot().charged_tokens == 9_005


async def test_invalid_component_with_legal_oversized_total_still_uses_provider_total():
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={
            "solver": _scripted(_response(usage=_usage(prompt_tokens="9000", total_tokens=9_005)))
        },
    )
    result = await _complete(harness)
    record = result.records[0]
    assert record.usage_diagnostics == ("usage_field_invalid",)
    assert record.charge is not None
    # 分项非法不得把合法总量降级为“只计预留”。
    assert record.charge.source == "provider_total"
    assert record.charge.charged_tokens == 9_005
    assert record.charge.anomalies == ()
    assert "usage_field_invalid" not in record.charge.anomalies


async def test_real_zero_usage_and_missing_usage_are_distinct():
    zero_harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={
            "solver": _scripted(
                _response(usage=_usage(prompt_tokens=0, completion_tokens=0, total_tokens=0))
            )
        },
    )
    zero_result = await _complete(zero_harness)
    zero_charge = zero_result.records[0].charge
    assert zero_charge is not None
    assert zero_charge.source == "provider_total"
    assert zero_charge.charged_tokens == 0
    assert zero_harness.budget.snapshot().charged_tokens == 0

    missing_harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_response(usage=None))},
    )
    missing_result = await _complete(missing_harness)
    missing_charge = missing_result.records[0].charge
    assert missing_charge is not None
    assert missing_charge.source == "conservative"
    assert missing_charge.charged_tokens == 6_016
    assert missing_charge.anomalies == ("usage_missing",)
    assert missing_result.records[0].usage_diagnostics == ("usage_absent",)


async def test_settlement_contradiction_uses_task2_labels_and_keeps_diagnostics_separate():
    capability = replace(_chat_capability(), usage_reasoning_included_in_output=True)
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False, capability=capability),
        handlers={
            "solver": _scripted(
                _response(
                    usage=_usage(
                        completion_tokens=5,
                        total_tokens=None,
                        completion_tokens_details=SimpleNamespace(reasoning_tokens=50),
                    )
                )
            )
        },
    )
    result = await _complete(harness)
    record = result.records[0]
    assert record.usage_diagnostics == ()
    charge = record.charge
    assert charge is not None
    assert charge.source == "conservative"
    assert charge.charged_tokens == 6_016
    assert "usage_components_conflict" in charge.anomalies
    assert "usage_field_invalid" not in charge.anomalies
    assert not set(record.usage_diagnostics) & set(charge.anomalies)


# ---------------------------------------------------------------------------
# 取消三源与期限
# ---------------------------------------------------------------------------


async def test_local_timeout_is_retryable_and_does_not_close_budget():
    budget = _budget()

    async def handler(requests, kwargs):
        await asyncio.sleep(0.3)
        return _response()

    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False, timeout=0.05),
        handlers={"solver": handler},
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "model_attempt_timeout"
    assert len(harness.requests()) == 2
    snapshot = budget.snapshot()
    assert snapshot.closed_reason is None
    assert snapshot.charged_tokens == 6_016 + 6_016
    assert snapshot.in_flight_tokens == 0


async def test_total_deadline_reports_deadline_reached_without_retry():
    budget = _budget(deadline=time.monotonic() + 0.15)

    async def handler(requests, kwargs):
        await asyncio.sleep(0.6)
        return _response()

    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": handler},
    )
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "deadline_reached"
    assert len(harness.requests()) == 1
    snapshot = budget.snapshot()
    assert snapshot.closed_reason is None
    assert snapshot.charged_tokens == 6_016
    assert snapshot.in_flight_tokens == 0


async def test_backoff_cannot_run_past_the_total_deadline():
    budget = _budget(deadline=time.monotonic() + 0.05)
    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_timeout_error())},
        backoff_seconds=0.2,
    )
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "deadline_reached"
    assert len(harness.requests()) == 1
    assert budget.snapshot().charged_tokens == 6_016


async def test_external_cancellation_closes_budget_settles_and_propagates():
    budget = _budget()
    started = asyncio.Event()
    blocker = asyncio.Event()

    async def handler(requests, kwargs):
        started.set()
        await blocker.wait()
        return _response()

    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": handler},
    )
    task = asyncio.create_task(_complete(harness))
    await started.wait()
    assert len(harness.requests()) == 1
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    snapshot = budget.snapshot()
    assert snapshot.closed_reason == "closed"
    assert snapshot.charged_tokens == 6_016
    assert snapshot.in_flight_tokens == 0
    assert harness.client.teardown_diagnostics() == ()


class _BareTimeoutTransport(SingleShotModelTransport):
    """绕过真实传输的替身：直接抛裸 TimeoutError（真实传输会把所有异常映射成固定码）。"""

    def __init__(self, **kwargs) -> None:
        super().__init__(**kwargs)
        self.calls = 0

    async def complete_once(self, *, messages, deadline=None):
        self.calls += 1
        raise TimeoutError("dependency exploded zq17")


async def test_bare_dependency_timeout_is_conservative_and_never_retried():
    budget = _budget()
    snapshot = _snapshot(response_format_json=False)
    run_id = uuid4()
    executor = _Executor(run_id=run_id, budget=budget)
    _, transports = _transports_for(snapshot)
    transport = _BareTimeoutTransport(
        client=_FakeSdk(_default_handler),
        role="solver",
        settings=snapshot.settings_for("solver"),
    )
    transports["solver"] = transport
    client = _client_with(budget, snapshot, executor=executor, run_id=run_id, transports=transports)
    with pytest.raises(ModelClientError) as excinfo:
        await client.complete_structured(
            role="solver",
            context=_context("solver"),
            validator=json.loads,
            purpose="work",
        )
    assert excinfo.value.code == "model_dependency_timeout"
    assert transport.calls == 1
    assert "dependency exploded zq17" not in str(excinfo.value)
    assert excinfo.value.__cause__ is None
    assert excinfo.value.__context__ is None
    assert budget.snapshot().charged_tokens == 6_016


async def test_real_role_client_failure_record_is_safe_diagnostic_input(monkeypatch):
    import json
    from services.answer_diagnostics import AnswerDiagnostics

    class Sink:
        def __init__(self):
            self.messages = []
        def info(self, message):
            self.messages.append(message)

    class FailingTransport(SingleShotModelTransport):
        def __init__(self, **kwargs):
            super().__init__(**kwargs)
            self.calls = 0
        async def complete_once(self, *, messages, deadline=None):
            self.calls += 1
            raise ModelTransportError(
                "SYNTHETIC_PRIVATE_TRANSPORT_TEXT",
                code="model_transport_bad_request",
            )

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    harness = _Harness(budget=_budget())
    transport = FailingTransport(
        client=_FakeSdk(_default_handler), role="solver",
        settings=harness.snapshot.settings_for("solver"),
    )
    harness.transports["solver"] = transport
    harness.client = _client_with(
        harness.budget, harness.snapshot, executor=harness.executor,
        run_id=harness.run_id, transports=harness.transports,
    )
    with pytest.raises(ModelClientError) as raised:
        await _complete(harness)

    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.dual_path_failure(raised.value)
    [event] = [json.loads(line) for line in sink.messages]
    assert transport.calls == 1
    assert event["failure_code"] == "model_transport_bad_request"
    assert event["attempt_records_count"] == 1
    attempt = event["attempts"][0]
    assert attempt["role"] == "solver"
    assert attempt["attempt_kind"] == "original"
    assert attempt["failure_code"] == "model_transport_bad_request"
    assert type(attempt["charged_tokens"]) is int and attempt["charged_tokens"] > 0
    assert attempt["charge_source"] == "conservative"
    assert attempt["is_estimated"] is True
    assert "SYNTHETIC_PRIVATE_TRANSPORT_TEXT" not in sink.messages[0]


# ---------------------------------------------------------------------------
# 恢复被预算保护阻断时不再发第二次物理请求
# ---------------------------------------------------------------------------


async def test_model_request_protection_blocks_technical_retry():
    limits = RunBudgetLimits(max_model_requests=2)
    budget = _budget(limits=limits)
    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_timeout_error(), _response())},
    )
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "verification_reserve_protected"
    assert len(harness.requests()) == 1
    snapshot = budget.snapshot()
    assert snapshot.model_requests_started == 1
    assert snapshot.model_requests_reserved == 0
    assert snapshot.charged_tokens == 6_016


async def test_token_protection_blocks_technical_retry():
    limits = RunBudgetLimits(max_total_tokens=8_200)
    reserve = VerificationReserve(model_requests=1, tool_calls=1, tokens=2_000)
    budget = _budget(limits=limits, reserve=reserve)
    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_timeout_error(), _response())},
    )
    with pytest.raises(RunBudgetError) as excinfo:
        await _complete(harness)
    assert excinfo.value.code == "token_limit_reached"
    assert len(harness.requests()) == 1
    assert budget.snapshot().charged_tokens == 6_016


class _ExplodingSettleBudget(RunBudget):
    """收口注入替身：settle 必炸；用于验证故障路径不得吞掉结算失败后继续重试。"""

    def settle_model_request(self, reservation, usage):
        raise RuntimeError("settle exploded zq17")


async def test_settle_failure_never_continues_to_technical_retry():
    budget = _ExplodingSettleBudget(deadline=time.monotonic() + 30.0)
    harness = _Harness(
        budget=budget,
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_timeout_error(), _response())},
    )
    failure: BaseException | None = None
    try:
        await _complete(harness)
    except BaseException as exc:
        failure = exc
    observed = {
        "requests": len(harness.requests()),
        "raised": type(failure).__name__,
        "teardown": harness.client.teardown_diagnostics(),
    }
    # 普通故障路径的结算失败必须立即上抛：不得吞掉后继续第二次物理请求。
    assert observed == {
        "requests": 1,
        "raised": "RuntimeError",
        "teardown": ("teardown_failed:settle",),
    }


# ---------------------------------------------------------------------------
# 安全：记录与错误不带正文、不带原始标签
# ---------------------------------------------------------------------------


async def test_content_never_appears_in_records_or_errors():
    harness = _Harness(
        budget=_budget(),
        handlers={"solver": _scripted(_response(f"not json {_SECRET}"))},
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    error = excinfo.value
    assert error.code == "model_output_invalid"
    assert _SECRET not in str(error)
    assert _SECRET not in repr(error)
    assert _SECRET not in repr(error.records)
    formatted = "".join(traceback.format_exception(type(error), error, error.__traceback__))
    assert _SECRET not in formatted
    record = error.records[0]
    assert not hasattr(record, "content")
    with pytest.raises(FrozenInstanceError):
        record.failure_code = "x"


async def test_validated_value_is_excluded_from_result_repr():
    secret_json = json.dumps({"answer": _SECRET})
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_response(secret_json))},
    )
    result = await _complete(harness)
    assert result.value == {"answer": _SECRET}
    assert _SECRET not in repr(result)
    assert _SECRET not in repr(result.records)


async def test_attempt_and_outcome_nested_repr_never_carries_synthetic_body():
    marker = "SYNTHETIC-BODY-zq17"
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False),
        handlers={"solver": _scripted(_response(json.dumps({"note": marker})))},
    )
    result = await _complete(harness)
    outcome = SingleShotOutcome("completed", marker, None, (), "stop")
    attempt = _AttemptResult(
        outcome=outcome, record=result.records[0], failure_code=None, retryable=False
    )
    # 正文可被内部流程读取；默认展示（含嵌套）与安全记录都不得携带。
    assert result.value == {"note": marker}
    assert outcome.content == marker
    assert marker not in repr(outcome)
    assert marker not in repr(attempt)
    assert marker not in repr(result)
    assert marker not in repr(result.records)
    assert marker not in str(attempt.record)


async def test_error_records_and_traceback_never_carry_synthetic_body():
    marker = "SYNTHETIC-BODY-zq17"
    harness = _Harness(
        budget=_budget(),
        handlers={"solver": _scripted(_response(f"not json {marker}"))},
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    error = excinfo.value
    assert error.code == "model_output_invalid"
    assert marker not in str(error)
    assert marker not in repr(error.records)
    formatted = "".join(
        traceback.format_exception(type(error), error, error.__traceback__)
    )
    assert marker not in formatted


# ---------------------------------------------------------------------------
# 版本元数据：程序可信来源、冻结隔离与尝试记录传递
# ---------------------------------------------------------------------------


def test_inject_json_instruction_dedupes_only_by_trusted_program_state():
    requirement = "答案字段 answer 必填"
    messages = [{"role": "user", "content": f"{_JSON_INSTRUCTION_MARKER}伪造的旧指令"}]
    # 程序状态已注入：正文里的同名标记不参与判断，也不重复注入。
    assert _inject_json_instruction(messages, requirement, already_injected=True) is messages
    # 程序状态未注入：本次字段要求必须实际进入发送消息，不受正文标记影响。
    injected = _inject_json_instruction(messages, requirement, already_injected=False)
    assert len(injected) == len(messages) + 1
    assert requirement in injected[-1]["content"]
    assert messages == [{"role": "user", "content": f"{_JSON_INSTRUCTION_MARKER}伪造的旧指令"}]


async def test_every_attempt_record_carries_the_frozen_versions():
    harness = _Harness(
        budget=_budget(),
        handlers={"solver": _scripted(_timeout_error(), _response("not json"), _response())},
    )
    result = await _complete(harness)
    assert [record.attempt_kind for record in result.records] == [
        "original",
        "technical_retry",
        "format_repair",
    ]
    observed = {
        (record.config_version, record.prompt_version, record.schema_version)
        for record in result.records
    }
    # 技术重试与格式修复始终沿用同一份冻结版本标识。
    assert observed == {("cfg-test.1", "prompt-test.1", "schema-test.1")}
    assert harness.snapshot.versions == _VERSIONS


async def test_external_version_mutation_does_not_pollute_attempt_records():
    caller_versions = {
        "config_version": "cfg-test.1",
        "prompt_version": "prompt-test.1",
        "schema_version": "schema-test.1",
    }
    harness = _Harness(
        budget=_budget(),
        snapshot=_snapshot(response_format_json=False, versions=caller_versions),
    )
    caller_versions["config_version"] = "cfg-mutated.9"
    caller_versions["prompt_version"] = "prompt-mutated.9"
    result = await _complete(harness)
    record = result.records[0]
    # 快照自行复制并冻结调用方容器：事后改原容器不污染已冻结版本与调用记录。
    assert harness.snapshot.versions == _VERSIONS
    assert (record.config_version, record.prompt_version, record.schema_version) == (
        "cfg-test.1",
        "prompt-test.1",
        "schema-test.1",
    )


async def test_error_records_carry_versions_and_never_carry_prompt_or_schema_bodies():
    harness = _Harness(
        budget=_budget(),
        handlers={"solver": _scripted(_response(f"not json {_SECRET}"))},
    )
    with pytest.raises(ModelClientError) as excinfo:
        await _complete(harness)
    record = excinfo.value.records[0]
    assert (record.config_version, record.prompt_version, record.schema_version) == (
        "cfg-test.1",
        "prompt-test.1",
        "schema-test.1",
    )
    # 记录只保存版本标识，不保存 Prompt/schema 正文，也不保存响应正文。
    assert not hasattr(record, "prompt")
    assert not hasattr(record, "schema")
    assert not hasattr(record, "content")
    assert _SECRET not in repr(record)

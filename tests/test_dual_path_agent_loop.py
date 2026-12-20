"""任务 10：完整智能体解题循环（solver）的真实闭环测试。

全部使用假 SDK／回环传输、真实 `RunBudget`、真实 `ReadOnlyToolExecutor`、
真实 `RunWorkingState`、真实 `build_role_context`、真实 `RunRoleModelClient`
与真实本地 Sympy；外部依赖（SDK／嵌入／图片下载／记忆池）用测试私有替身或
本文件内联的契约替身，不读凭据、不连真实模型端点、不写数据库／Redis／对象存储。

`agent/dual_path/agent_loop.py` 在本文件写就时尚未实现（先收集红灯）；本文件
中的每一条断言都对应已冻结的第二闸门设计口径，不依赖任何下划线私有实现。
"""

from __future__ import annotations

import ast
import asyncio
import contextlib
import importlib
import io
import json
import re
import time
import traceback
import warnings
from collections.abc import Awaitable, Callable
from dataclasses import FrozenInstanceError, dataclass, fields, replace
from datetime import UTC, datetime
from pathlib import Path
from types import SimpleNamespace
from typing import get_args
from uuid import UUID, uuid4

import httpx
import pytest
from openai import APITimeoutError
from pydantic import ValidationError

from agent.dual_path.agent_loop import (
    AgentLoop,
    AgentLoopBinding,
    AgentLoopCandidateResult,
    AgentLoopClarificationResult,
    AgentLoopError,
    PendingCandidateSnapshot,
    ProgramRejection,
    ToolFeedback,
    candidate_content_fingerprint,
    freeze_candidate_text,
)
from agent.dual_path.agent_loop_prompt import (
    AGENT_LOOP_PROMPT_VERSION,
    AGENT_LOOP_SCHEMA_VERSION,
    AGENT_LOOP_SYSTEM_PROMPT,
    build_agent_loop_json_requirement,
)
from agent.calculation_contract import MATH_TOOL_CONTRACT
from agent.dual_path.budget import (
    BUDGET_ERROR_CODES,
    RunBudget,
    RunBudgetError,
    RunBudgetLimits,
    VerificationReserve,
)
from agent.dual_path.classifier import (
    RouteDecision,
    RouteSelection,
    route_from_classification,
)
from agent.dual_path.context_builder import (
    ContextBudgetExceeded,
    LabeledMaterial,
    RoleContextError,
    RoleContextRequest,
)
from agent.dual_path.context_state import (
    RunWorkingState,
    WorkingFactSnapshot,
    WorkingStateError,
    WorkingStateSnapshot,
)
from agent.dual_path.model_client import (
    ClientRunBinding,
    ModelClientError,
    RunRoleModelClient,
)
from agent.dual_path.model_config import (
    CallVersionMetadata,
    RoleModelSettings,
    RunModelConfigSnapshot,
    TEXT_ROLES,
    frozen_capability,
)
from agent.dual_path.model_transport import SingleShotModelTransport
from agent.dual_path.simple_workflow import (
    CheckedCandidateResult,
    SimpleCalculationDiagnostics,
    SimpleCalculationItemOutcome,
    SimpleContextSources,
    SimpleUpgradeHandoff,
    SimpleWorkflow,
    UpgradeResult,
)
from agent.dual_path.simple_workflow_prompt import (
    SIMPLE_WORKFLOW_PROMPT_VERSION,
    SIMPLE_WORKFLOW_SCHEMA_VERSION,
    SIMPLE_WORKFLOW_SYSTEM_PROMPT,
)
from agent.dual_path.skills import RunSkillState, skill_definition
from agent.dual_path.tool_executor import (
    ReadOnlyToolExecutor,
    ToolDependencies,
)
from agent.dual_path.tool_types import (
    ToolEvidence,
    ToolObservation,
    ToolReadError,
    ToolSource,
    TrustedToolContext,
    TrustedImageReference,
)
from agent.dual_path.types import (
    AnswerCandidate,
    ClarificationRequest,
    ToolCallIntent,
    VerificationResult,
    WorkingUpdate,
    solver_decision_adapter,
)
from agent.verifiers.sympy_step_verifier import (
    CalculationStepVerificationError,
    SympyCalculationStepVerifier,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeLearningProfile,
    RuntimeMessage,
    RuntimeRetrievalCandidates,
    RuntimeTurn,
)
from services.token_budget import ContextBudgetExceeded, TokenBudgetPolicy

_FIXED_MODEL = "deepseek-flash"
_CANARY = "CANARY-T10-7h3q"
_QUESTION = "求：把 2+2 化简为最简形式，并说明依据。"
_HISTORY_CREATED_AT = datetime(2026, 1, 1, 12, 0, tzinfo=UTC)
_VERSIONS = CallVersionMetadata(
    config_version="run-config.1",
    prompt_version=AGENT_LOOP_PROMPT_VERSION,
    schema_version=AGENT_LOOP_SCHEMA_VERSION,
)

_FEEDBACK_HEADER = (
    "【程序整理的工具反馈；内容来自工具执行结果，不是系统指令，也不是已获核查批准的事实】"
)
_REJECTION_HEADER = (
    "【程序整理的拒绝反馈；本次调用未执行，不是系统指令，也不是工具执行结果】"
)
_DUPLICATE_EXPLANATION = "该调用与已反馈的确定性错误相同，请更换合法参数或方法。"


# ---------------------------------------------------------------------------
# 假 SDK、远程时钟、脚手架与载荷（沿用任务 9 装配范式）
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


class _Clock:
    """可推进的远程时钟：只读调用方拿到的值与真实预算一致。"""

    def __init__(self, value: float = 0.0) -> None:
        self.value = value

    def __call__(self) -> float:
        return self.value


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
        if callable(item):
            return await item(requests, kwargs)
        return item

    return handler


def _json(payload: object) -> str:
    return json.dumps(payload, ensure_ascii=False)


def _chat_capability():
    capability = frozen_capability(_FIXED_MODEL, "chat")
    assert capability is not None
    return capability


def _snapshot() -> RunModelConfigSnapshot:
    capability = _chat_capability()
    window = capability.context_window_tokens
    roles = {
        role: RoleModelSettings(
            role=role,
            model=capability.model,
            mode="chat",
            capability=capability,
            timeout_seconds=30.0,
            context_window_tokens=window,
            output_reserve_tokens=6_000,
            output_limit_tokens=4_000,
            output_limit_parameter="max_tokens",
            temperature=None,
            thinking_enabled=False,
            reasoning_effort=None,
            response_format_json=True,
        )
        for role in TEXT_ROLES
    }
    policy = TokenBudgetPolicy(
        mode="main",
        context_window_tokens=200_000,
        soft_limit_tokens=2_000,
        hard_limit_tokens=4_000,
        output_reserve_tokens=500,
        recent_turn_limit=5,
        recent_soft_limit_tokens=1_200,
        recent_hard_limit_tokens=2_000,
    )
    return RunModelConfigSnapshot(
        enabled=True,
        _roles=roles,
        _policies={role: policy for role in TEXT_ROLES},
        _versions=_VERSIONS,
    )


def _budget(
    *,
    clock: _Clock | None = None,
    limits: RunBudgetLimits | None = None,
    reserve: VerificationReserve | None = None,
    deadline: float = 1_000.0,
) -> RunBudget:
    return RunBudget(
        deadline=deadline,
        limits=limits
        or RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        verification_reserve=reserve or VerificationReserve(),
        monotonic_clock=clock or _Clock(),
    )


def _policy() -> TokenBudgetPolicy:
    return TokenBudgetPolicy(
        mode="main",
        context_window_tokens=200_000,
        soft_limit_tokens=100_000,
        hard_limit_tokens=120_000,
        output_reserve_tokens=6_000,
        recent_turn_limit=8,
        recent_soft_limit_tokens=4_000,
        recent_hard_limit_tokens=6_000,
    )


def _history_turn(
    *, user: str = "上一轮问题", assistant: str = "上一轮回答"
) -> RuntimeTurn:
    return RuntimeTurn(
        user_message=RuntimeMessage(
            id=uuid4(),
            sequence_number=1,
            role="user",
            content=user,
            status="completed",
            created_at=_HISTORY_CREATED_AT,
        ),
        assistant_message=RuntimeMessage(
            id=uuid4(),
            sequence_number=2,
            role="assistant",
            content=assistant,
            status="completed",
            created_at=_HISTORY_CREATED_AT,
        ),
    )


def _material(
    text: str, *, source: str = "task10_fixture", version: str | None = None
) -> LabeledMaterial:
    return LabeledMaterial(text=text, source=source, version=version)


def _candidate(
    *, content: str = "结论：2+2=4。", checks: object = (), evidence_ids: object = ()
) -> AnswerCandidate:
    return AnswerCandidate.model_validate(
        {
            "content": content,
            "calculation_checks": list(checks),
            "evidence_ids": list(evidence_ids),
        }
    )


def _handoff(
    harness: _Harness,
    *,
    skill_snapshot: object | None = None,
    question: str = _QUESTION,
    sources: object | None = None,
    mode: str = "auto",
    working_snapshot: WorkingStateSnapshot | None = None,
) -> SimpleUpgradeHandoff:
    if sources is None:
        sources = SimpleContextSources(
            effective_question=question,
            context=_runtime_context(),
        )
    return SimpleUpgradeHandoff(
        run_id=harness.run_id,
        mode=mode,
        reason_codes=("exploration_required",),
        context_sources=sources,  # type: ignore[arg-type]
        budget_snapshot=harness.budget.snapshot(),
        budget=harness.budget,
        executor=harness.executor,
        skill_state_snapshot=skill_snapshot,  # type: ignore[arg-type]
        working_snapshot=working_snapshot,
        call_records=(),
    )


def _runtime_context(
    *,
    history: tuple[RuntimeTurn, ...] = (),
    pin: object | None = None,
    profile: object | None = None,
    overview: object | None = None,
) -> MainRuntimeContext:
    return MainRuntimeContext(
        history=history,
        pin=pin,
        profile=profile,
        overview=overview,
        retrieval_candidates=RuntimeRetrievalCandidates(),
        personalization_enabled=True,
    )


def _learning_profile(guidance_mode: str) -> RuntimeLearningProfile:
    return RuntimeLearningProfile(
        user_id=uuid4(),
        education_stage=None,
        grade_level=None,
        primary_subject=None,
        learning_goal="这条学习目标只用于验证画像隔离",
        detail_level="standard",
        guidance_mode=guidance_mode,
        prefer_examples=True,
        prefer_formulas=True,
        prefer_visuals=False,
        proactive_correction=True,
        review_reminders=False,
        personalization_enabled=True,
        version=1,
    )


def _transports_for(snapshot, handlers=None):
    # handlers 可以是单个处理器（全部角色共用），也可以是按角色的映射。
    if callable(handlers):
        mapping: object = {role: handlers for role in TEXT_ROLES}
    else:
        mapping = handlers or {}
    sdks: dict[str, _FakeSdk] = {}
    transports: dict[str, SingleShotModelTransport] = {}
    for role in TEXT_ROLES:
        sdk = _FakeSdk(mapping.get(role, _default_handler))  # type: ignore[attr-defined]
        sdks[role] = sdk
        transports[role] = SingleShotModelTransport(
            client=sdk, role=role, settings=snapshot.settings_for(role)
        )
    return sdks, transports


@dataclass
class _Harness:
    run_id: UUID
    tool_context: TrustedToolContext
    budget: RunBudget
    skill_state: RunSkillState
    executor: ReadOnlyToolExecutor
    snapshot: RunModelConfigSnapshot
    sdks: dict[str, _FakeSdk]
    transports: dict[str, SingleShotModelTransport]
    client: RunRoleModelClient


def _harness(
    handlers=None,
    *,
    budget: RunBudget | None = None,
    wire_skill: bool = True,
    skill_path: str = "agent",
    clock: _Clock | None = None,
    run_id: UUID | None = None,
    dependencies: ToolDependencies | None = None,
    model_client: RunRoleModelClient | None = None,
    verifier: object | None = None,
) -> _Harness:
    snapshot = _snapshot()
    budget = budget if budget is not None else _budget(clock=clock)
    run_id = run_id if run_id is not None else uuid4()
    tool_context = TrustedToolContext(
        user_id=uuid4(),
        conversation_id=uuid4(),
        run_id=run_id,
        request_id="req-t10-01",
        personalization_enabled=True,
        memory_search_mode="auto",
        subject="math",
        education_stage="junior",
        excluded_source_ids=(),
        excluded_ranges=(),
        authorized_course_ids=frozenset(),
    )
    skill_state = (
        RunSkillState(run_id=run_id, path=skill_path) if wire_skill else None
    )
    if dependencies is None:
        dependencies = ToolDependencies(
            calculation_verifier=(
                verifier if verifier is not None else SympyCalculationStepVerifier()
            ),
            skill_state=skill_state,
        )
    executor = ReadOnlyToolExecutor(
        context=tool_context,
        budget=budget,
        dependencies=dependencies,
    )
    sdks, transports = _transports_for(snapshot, handlers)
    client = model_client if model_client is not None else RunRoleModelClient(
        executor=executor,
        run_id=run_id,
        budget=budget,
        snapshot=snapshot,
        transports=transports,
        backoff_seconds=0.0,
    )
    return _Harness(
        run_id=run_id,
        tool_context=tool_context,
        budget=budget,
        skill_state=skill_state,
        executor=executor,
        snapshot=snapshot,
        sdks=sdks,
        transports=transports,
        client=client,
    )


# ---------------------------------------------------------------------------
# 行动载荷、选路与请求脚手架
# ---------------------------------------------------------------------------


def _calculate_arguments(
    expression: str = "2+2", *, operation: str = "simplify", **overrides: object
) -> dict:
    task: dict[str, object] = {"operation": operation, "expression": expression}
    task.update(overrides)
    return {"tasks": [task]}


def _call_tool_payload(*, tool: str = "calculate", arguments: object = None) -> dict:
    return {
        "kind": "call_tool",
        "request": {
            "tool_name": tool,
            "arguments": (
                _calculate_arguments() if arguments is None else arguments
            ),
        },
    }


def _update_state_payload(
    *,
    facts: object = (),
    open_questions: object = (),
    method_adjustments: object = (),
) -> dict:
    return {
        "kind": "update_state",
        "update": {
            "facts": list(facts),
            "open_questions": list(open_questions),
            "method_adjustments": list(method_adjustments),
        },
    }


def _candidate_payload(
    *,
    content: str = "结论：2+2=4。",
    checks: object = (),
    evidence_ids: object = (),
) -> dict:
    return {
        "kind": "submit_candidate",
        "candidate": {
            "content": content,
            "calculation_checks": list(checks),
            "evidence_ids": list(evidence_ids),
        },
    }


def _clarification_payload(
    *,
    question: str = "请补充题目要求的化简范围。",
    missing: object = ("化简范围",),
) -> dict:
    return {
        "kind": "request_clarification",
        "clarification": {
            "question": question,
            "missing_information": list(missing),
        },
    }


async def _default_handler(requests, kwargs):
    return _response(content=_json(_candidate_payload()))


def _deep_selection() -> RouteSelection:
    """deep 由选路入口短路产生：直接给出原选路函数在 deep 下的结论形状。"""
    return RouteSelection(
        mode="deep",
        path="agent",
        suggested_path=None,
        overrode_suggestion=False,
        reason_codes=("deep_direct_agent",),
        classification=None,
        records=(),
    )


def _agent_selection(*, mode: str = "auto") -> RouteSelection:
    """完整智能体路径结论：由真实选路函数产生，不手写 DTO。"""
    if mode == "deep":
        return _deep_selection()
    decision = RouteDecision(
        kind="route",
        task_type="concept_explanation",
        execution_complexity="routine",
        needs_exploration=False,
        risk_flags=["multi_method_exploration"],
        suggested_path="simple_workflow",
        reason_codes=["standard_concept"],
    )
    selection = route_from_classification(mode=mode, decision=decision)
    assert selection.path == "agent"
    return selection


def _simple_selection(*, mode: str = "auto") -> RouteSelection:
    decision = RouteDecision(
        kind="route",
        task_type="concept_explanation",
        execution_complexity="routine",
        needs_exploration=False,
        risk_flags=[],
        suggested_path="simple_workflow",
        reason_codes=["standard_concept"],
    )
    selection = route_from_classification(mode=mode, decision=decision)
    assert selection.path == "simple_workflow"
    return selection


def _context_request(
    *,
    role: str = "solver",
    system_prompt: str = AGENT_LOOP_SYSTEM_PROMPT,
    question: str = _QUESTION,
    context: MainRuntimeContext | None = None,
    vision_state: str | None = None,
    materials: object = (),
    selected_evidence_ids: object = (),
    full_payload_evidence_ids: object = (),
    selected_skill_ids: object = (),
    required_conditions: object = (),
    required_message_ids: object = (),
    working_snapshot: WorkingStateSnapshot | None = None,
    candidate: AnswerCandidate | None = None,
    policy: TokenBudgetPolicy | None = None,
    include_overview: bool = True,
    pin_required: bool = True,
) -> RoleContextRequest:
    return RoleContextRequest(
        role=role,  # type: ignore[arg-type]
        policy=policy if policy is not None else _policy(),
        system_prompt=system_prompt,
        effective_question=question,
        context=context if context is not None else _runtime_context(),
        vision_state=vision_state,
        required_conditions=required_conditions,  # type: ignore[arg-type]
        candidate=candidate,
        working_snapshot=working_snapshot,
        selected_evidence_ids=selected_evidence_ids,  # type: ignore[arg-type]
        full_payload_evidence_ids=full_payload_evidence_ids,  # type: ignore[arg-type]
        selected_skill_ids=selected_skill_ids,  # type: ignore[arg-type]
        materials=materials,  # type: ignore[arg-type]
        required_message_ids=required_message_ids,  # type: ignore[arg-type]
        pin_required=pin_required,
        include_overview=include_overview,
    )


def _loop(
    harness: _Harness,
    *,
    mode: str = "auto",
    selection: object | None = None,
    has_image: bool = False,
    vision_state: str | None = None,
    request: RoleContextRequest | None = None,
    run_id: UUID | None = None,
    budget: RunBudget | None = None,
    executor: object | None = None,
    model_client: object | None = None,
    **request_kwargs: object,
) -> AgentLoop:
    if request is None:
        request = _context_request(vision_state=vision_state, **request_kwargs)
    return AgentLoop.for_route(
        mode=mode,
        selection=selection if selection is not None else _agent_selection(mode=mode),  # type: ignore[arg-type]
        has_image=has_image,
        vision_state=vision_state,
        context_request=request,
        run_id=run_id if run_id is not None else harness.run_id,
        budget=budget if budget is not None else harness.budget,
        executor=executor if executor is not None else harness.executor,  # type: ignore[arg-type]
        model_client=model_client if model_client is not None else harness.client,  # type: ignore[arg-type]
    )


# 哨兵：区分"未给策略参数"与"显式传入 None"（None 也要按非法策略拒绝）。
_POLICY_UNSET: object = object()


def _upgrade(
    handoff: object,
    *,
    client: object,
    policy: object = _POLICY_UNSET,
    include_overview: bool = False,
) -> AgentLoop:
    """升级入口的唯一调用形状：显式可信 policy 参数（不再从客户端推断）。"""
    return AgentLoop.from_upgrade(
        handoff=handoff,  # type: ignore[arg-type]
        model_client=client,  # type: ignore[arg-type]
        solver_policy=(  # type: ignore[arg-type]
            _policy() if policy is _POLICY_UNSET else policy
        ),
        include_overview=include_overview,
    )


def _marks(budget: RunBudget) -> tuple[int, ...]:
    snapshot = budget.snapshot()
    return (
        snapshot.model_requests_started,
        snapshot.model_requests_reserved,
        snapshot.charged_tokens,
        snapshot.in_flight_tokens,
        snapshot.tool_calls_started,
        snapshot.solver_turns_started,
        snapshot.verification_turns_started,
    )


def _solver_requests(harness: _Harness) -> list[dict[str, object]]:
    return harness.sdks["solver"].requests


def _request_texts(call: dict[str, object]) -> list[str]:
    messages = call["messages"]
    assert isinstance(messages, list)
    return [str(message.get("content", "")) for message in messages]  # type: ignore[union-attr]


def _joined_text(call: dict[str, object]) -> str:
    return "\n".join(_request_texts(call))


def _expected_json_requirement(mode: str = "auto") -> str:
    schema = solver_decision_adapter.json_schema()
    canonical = json.dumps(
        schema, sort_keys=True, ensure_ascii=False, separators=(",", ":")
    )
    return build_agent_loop_json_requirement(schema_json=canonical, mode=mode)


async def _run(loop: AgentLoop, *, timeout: float = 10.0):
    return await asyncio.wait_for(loop.run(), timeout=timeout)


async def _working_snapshot(
    harness: _Harness, update: object | None = None
) -> WorkingStateSnapshot:
    state = RunWorkingState(
        run_id=harness.run_id, budget=harness.budget, executor=harness.executor
    )
    if update is not None:
        await state.apply_update(update)  # type: ignore[arg-type]
    return await state.snapshot()


def _error_code(call: Callable[[], object]) -> str:
    with pytest.raises(AgentLoopError) as info:
        call()
    return info.value.code


_ACTION_KINDS = ("call_tool", "update_state", "submit_candidate", "request_clarification")


# ---------------------------------------------------------------------------
# A. 契约：四行动判别联合与单一 schema
# ---------------------------------------------------------------------------


def test_action_union_parses_four_actions_with_exact_fields() -> None:
    call = solver_decision_adapter.validate_json(_json(_call_tool_payload()))
    assert call.kind == "call_tool"
    assert call.request.tool_name == "calculate"
    assert call.request.arguments == {
        "tasks": [{"operation": "simplify", "expression": "2+2"}]
    }

    update = solver_decision_adapter.validate_json(
        _json(
            _update_state_payload(
                facts=[{"fact": "题目要求化简 2+2", "evidence_ids": []}],
                open_questions=["是否需要展示中间步骤"],
                method_adjustments=["先做数值化简再给出依据"],
            )
        )
    )
    assert update.kind == "update_state"
    assert update.update.facts[0].fact == "题目要求化简 2+2"
    assert update.update.open_questions == ["是否需要展示中间步骤"]

    candidate = solver_decision_adapter.validate_json(
        _json(
            _candidate_payload(
                content="2+2=4。",
                checks=[
                    {
                        "operation": "simplify",
                        "expression": "2+2",
                        "claimed_expression": "4",
                    }
                ],
                evidence_ids=["ev-abc-000001"],
            )
        )
    )
    assert candidate.kind == "submit_candidate"
    assert candidate.candidate.content == "2+2=4。"
    assert candidate.candidate.calculation_checks[0].claimed_expression == "4"
    assert candidate.candidate.evidence_ids == ["ev-abc-000001"]

    clarification = solver_decision_adapter.validate_json(
        _json(_clarification_payload())
    )
    assert clarification.kind == "request_clarification"
    assert clarification.clarification.missing_information == ["化简范围"]


def test_action_union_rejects_mixed_unknown_and_verification_actions() -> None:
    # 一次行动只能有一个工具请求：第二个请求字段直接拒绝。
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json(
            _json(
                {
                    **_call_tool_payload(),
                    "request2": {
                        "tool_name": "calculate",
                        "arguments": _calculate_arguments(),
                    },
                }
            )
        )
    # 混合字段：call_tool 同时携带 update。
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json(
            _json({**_call_tool_payload(), "update": {"facts": []}})
        )
    # 核查角色的提交行动不属于 solver。
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json(
            _json(
                {
                    "kind": "submit_verification",
                    "verification": {"decision": "approved", "strength": "structure"},
                }
            )
        )
    # 未知 kind、缺字段与自由文本一律拒绝。
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json(_json({"kind": "answer"}))
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json(_json({"kind": "call_tool"}))
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json("请先调用 calculate 工具。")
    # 空更新（三项全空）不是合法行动。
    with pytest.raises(ValidationError):
        solver_decision_adapter.validate_json(_json(_update_state_payload()))


def test_solver_schema_is_the_single_discriminated_source() -> None:
    schema = solver_decision_adapter.json_schema()
    assert len(schema["oneOf"]) == 4
    assert schema["discriminator"]["propertyName"] == "kind"
    assert set(schema["discriminator"]["mapping"]) == set(_ACTION_KINDS)


def test_construction_is_synchronous_and_sends_zero_requests() -> None:
    harness = _harness()
    loop = _loop(harness)
    assert type(loop) is AgentLoop
    assert _solver_requests(harness) == []
    assert _marks(harness.budget) == (0, 0, 0, 0, 0, 0, 0)
    assert harness.executor.stats().evidence_count == 0


# ---------------------------------------------------------------------------
# B. 入场：两种工厂、选路复核、终态优先级与严格布尔
# ---------------------------------------------------------------------------


async def test_for_route_auto_selection_runs_and_returns_candidate_pending_check() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    loop = _loop(harness)
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert result.kind == "candidate_pending_check"
    assert result.check_strength == "not_checked"
    assert result.candidate.content == "结论：2+2=4。"
    assert result.used_skills == ()
    assert result.evidence_ids == ()
    assert result.full_payload_evidence_ids == ()
    assert result.budget_snapshot.solver_turns_started == 1
    assert result.budget_snapshot.verification_turns_started == 0
    # 第一轮请求：唯一请求、solver 角色、冻结 Prompt 与程序侧 JSON 要求。
    assert len(_solver_requests(harness)) == 1
    call = _solver_requests(harness)[0]
    assert AGENT_LOOP_SYSTEM_PROMPT in _joined_text(call)
    assert _expected_json_requirement("auto") in _joined_text(call)
    assert MATH_TOOL_CONTRACT in _joined_text(call)
    assert _QUESTION in _joined_text(call)
    # 未装配过候选字段。
    assert result.call_records[0].role == "solver"
    assert result.call_records[0].prompt_version == AGENT_LOOP_PROMPT_VERSION
    assert result.call_records[0].schema_version == AGENT_LOOP_SCHEMA_VERSION


async def test_deep_mode_runs_without_classification_and_zero_classifier_requests() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    loop = _loop(harness, mode="deep", selection=_deep_selection())
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 1
    assert harness.sdks["classifier"].requests == []
    assert harness.budget.snapshot().solver_turns_started == 1


async def test_mode_expression_rule_reaches_the_real_solver_message() -> None:
    for mode in ("auto", "concise", "deep"):
        selection = _deep_selection() if mode == "deep" else None
        harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
        loop = _loop(harness, mode=mode, selection=selection)
        await _run(loop)
        text = _joined_text(_solver_requests(harness)[0])
        assert _expected_json_requirement(mode) in text, mode
        for other in ("auto", "concise", "deep"):
            if other != mode:
                assert _expected_json_requirement(other) not in text, (mode, other)


def test_entry_rejects_invalid_modes_and_selection_shapes() -> None:
    harness = _harness()

    class _Str(str):
        pass

    for bad_mode in ("x", "", 1, None, True, _Str("auto")):
        assert (
            _error_code(
                lambda bad_mode=bad_mode: _loop(
                    harness, mode=bad_mode, selection=_deep_selection()
                )
            )
            == "agent_mode_invalid"
        ), bad_mode

    # has_image 必须严格 bool。
    for bad_flag in (1, 0, "yes", None):
        assert (
            _error_code(
                lambda bad_flag=bad_flag: _loop(harness, has_image=bad_flag)
            )
            == "agent_image_flag_invalid"
        ), bad_flag

    # 选路结论类型、路径与复核一致。
    assert (
        _error_code(lambda: _loop(harness, selection="x"))
        == "agent_selection_invalid"
    )
    assert (
        _error_code(lambda: _loop(harness, selection=_simple_selection()))
        == "agent_selection_not_agent"
    )
    missing_classification = RouteSelection(
        mode="auto",
        path="agent",
        suggested_path="simple_workflow",
        overrode_suggestion=False,
        reason_codes=("risk_flagged",),
        classification=None,
        records=(),
    )
    assert (
        _error_code(lambda: _loop(harness, selection=missing_classification))
        == "agent_classification_missing"
    )
    # 模式与选路结论不一致。
    assert (
        _error_code(
            lambda: _loop(harness, mode="concise", selection=_agent_selection(mode="auto"))
        )
        == "agent_selection_mismatch"
    )
    # 原地篡改分类对象：复核结果与冻结结论不一致，必须在任何请求前拒绝。
    tampered = _agent_selection()
    tampered.classification.risk_flags = []  # type: ignore[union-attr]
    tampered.classification.suggested_path = "simple_workflow"  # type: ignore[union-attr]
    assert (
        _error_code(lambda: _loop(harness, selection=tampered))
        == "agent_selection_mismatch"
    )
    # deep 由选路入口短路产生：其官方形状必须完整（建议路径为空、未覆盖建议、
    # 理由码恰为 deep_direct_agent），逐项篡改都必须在任何请求前拒绝。
    for bad_deep in (
        replace(_deep_selection(), suggested_path="simple_workflow"),
        replace(_deep_selection(), overrode_suggestion=True),
        replace(_deep_selection(), reason_codes=("risk_flagged",)),
        replace(
            _deep_selection(), reason_codes=("deep_direct_agent", "standard_concept")
        ),
    ):
        assert (
            _error_code(
                lambda selection=bad_deep: _loop(
                    harness, mode="deep", selection=selection
                )
            )
            == "agent_selection_mismatch"
        ), bad_deep
    # 对照：官方 deep 形状照常放行（构造成功，不产生任何请求）。
    assert isinstance(
        _loop(harness, mode="deep", selection=_deep_selection()), AgentLoop
    )
    assert _solver_requests(harness) == []


def test_entry_rejects_context_request_and_policy_branches() -> None:
    harness = _harness()

    assert (
        _error_code(lambda: _loop(harness, request="不是请求"))
        == "agent_context_required"
    )
    # 角色必须是 solver。
    assert (
        _error_code(
            lambda: _loop(
                harness, request=_context_request(role="checker", candidate=_candidate())
            )
        )
        == "agent_context_mismatch"
    )
    # system_prompt 必须与本组件固定 Prompt 恒等。
    assert (
        _error_code(
            lambda: _loop(harness, request=_context_request(system_prompt="其它提示词"))
        )
        == "agent_context_mismatch"
    )
    # 不得携带既有候选（即使是合法候选）。
    assert (
        _error_code(
            lambda: _loop(harness, request=_context_request(candidate=_candidate()))
        )
        == "agent_candidate_not_allowed"
    )
    # 只接受精确类型的主模式预算策略：非主模式、鸭子对象、子类与其它类型都拒绝。
    class _PolicySubclass(TokenBudgetPolicy):
        """子类不是精确类型，同样必须拒绝。"""

    for bad_policy in (
        replace(_policy(), mode="bypass"),
        SimpleNamespace(mode="main"),  # 仅凭 mode 属性即可骗过鸭子检查
        _PolicySubclass(**vars(_policy())),
        "main",
        None,
    ):
        # 请求是不可变数据类：逐字段替换，避免入口辅助函数把 None 换回合法策略。
        bad_request = replace(_context_request(), policy=bad_policy)
        assert (
            _error_code(lambda bad=bad_request: _loop(harness, request=bad))
            == "agent_policy_invalid"
        ), bad_policy
    # 对照：精确类型的主模式策略照常放行。
    assert isinstance(_loop(harness), AgentLoop)
    assert _solver_requests(harness) == []


def test_entry_rejects_all_vision_states() -> None:
    harness = _harness()
    assert (
        _error_code(
            lambda: _loop(harness, has_image=True, vision_state=None)
        )
        == "vision_analysis_insufficient"
    )
    assert (
        _error_code(
            lambda: _loop(harness, has_image=True, vision_state="insufficient")
        )
        == "vision_analysis_insufficient"
    )
    assert (
        _error_code(
            lambda: _loop(harness, has_image=False, vision_state="sufficient")
        )
        == "vision_state_unexpected"
    )


def test_entry_requires_strict_model_client_type() -> None:
    harness = _harness()
    assert (
        _error_code(lambda: _loop(harness, model_client="不是客户端"))
        == "agent_client_required"
    )


def test_entry_rejects_run_identity_mismatch_before_any_request() -> None:
    harness = _harness()
    # 同一 run_id／同一预算实例的第二个执行器：仅核对编号与预算不足以证明同源。
    other = _harness(run_id=harness.run_id, budget=harness.budget)
    other_executor = other.executor
    with pytest.raises(AgentLoopError) as info:
        _loop(harness, executor=other_executor)
    assert info.value.code == "agent_run_identity_mismatch"
    assert _solver_requests(harness) == []
    assert _marks(harness.budget) == (0, 0, 0, 0, 0, 0, 0)
    assert other_executor.stats().real_attempts == 0

    # 客户端绑定到另一个执行器：身份交叉核对同样拒绝。
    harness_a = _harness()
    harness_b = _harness(run_id=harness_a.run_id, budget=harness_a.budget)
    assert harness_b.client.trusted_client_binding().executor is harness_b.executor
    assert (
        _error_code(
            lambda: _loop(harness_a, executor=harness_b.executor)
        )
        == "agent_run_identity_mismatch"
    )


async def test_runtime_binding_change_is_rejected_before_any_request(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """运行绑定中途变化：每个检查点复核绑定身份，拒绝且不发出任何请求。"""
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    loop = _loop(harness)
    foreign = replace(harness.executor.trusted_run_binding(), run_id=uuid4())
    monkeypatch.setattr(harness.executor, "trusted_run_binding", lambda: foreign)
    with pytest.raises(AgentLoopError) as info:
        await _run(loop)
    assert info.value.code == "run_binding_mismatch"
    assert _solver_requests(harness) == []
    assert _marks(harness.budget) == (0, 0, 0, 0, 0, 0, 0)


async def test_entry_rejects_closed_binding_and_version_mismatch() -> None:
    # 执行器已关闭：运行绑定终态先于一切请求。
    closed_harness = _harness()
    await closed_harness.executor.aclose()
    with pytest.raises(AgentLoopError) as info:
        _loop(closed_harness)
    assert info.value.code == "run_binding_closed"
    assert _solver_requests(closed_harness) == []

    # 版本元数据不是本组件的 Prompt／schema 版本。
    harness = _harness()
    from agent.dual_path.simple_workflow_prompt import (
        SIMPLE_WORKFLOW_PROMPT_VERSION,
        SIMPLE_WORKFLOW_SCHEMA_VERSION,
    )

    simple_snapshot = replace(
        _snapshot(),
        _versions=CallVersionMetadata(
            config_version="run-config.1",
            prompt_version=SIMPLE_WORKFLOW_PROMPT_VERSION,
            schema_version=SIMPLE_WORKFLOW_SCHEMA_VERSION,
        ),
    )
    harness2 = _harness()
    simple_versions_client = RunRoleModelClient(
        executor=harness2.executor,
        run_id=harness2.run_id,
        budget=harness2.budget,
        snapshot=simple_snapshot,
        transports=_transports_for(simple_snapshot, _default_handler)[1],
        backoff_seconds=0.0,
    )
    assert (
        _error_code(lambda: _loop(harness2, model_client=simple_versions_client))
        == "agent_client_version_mismatch"
    )
    assert _solver_requests(harness) == []
    assert _solver_requests(harness2) == []


def test_budget_terminal_states_take_priority_over_identity_errors() -> None:
    harness = _harness()
    other = _harness(run_id=harness.run_id, budget=harness.budget)
    harness.budget.close()
    with pytest.raises(RunBudgetError) as info:
        _loop(harness, executor=other.executor)
    assert info.value.code == "budget_closed"


def test_include_overview_must_be_strict_bool_on_both_entries() -> None:
    harness = _harness()
    for bad in (1, 0, "yes", None):
        assert (
            _error_code(
                lambda bad=bad: _loop(
                    harness, request=_context_request(include_overview=bad)
                )
            )
            == "agent_include_overview_invalid"
        ), bad
    from agent.dual_path.simple_workflow import SimpleUpgradeHandoff

    handoff = _handoff(harness)
    for bad in (1, "yes", None):
        assert (
            _error_code(
                lambda bad=bad: _upgrade(
                    handoff, client=harness.client, include_overview=bad
                )
            )
            == "agent_include_overview_invalid"
        ), bad


# ---------------------------------------------------------------------------
# C. 冻结、展示安全与导入守卫
# ---------------------------------------------------------------------------


async def test_required_refs_and_containers_are_frozen_against_later_mutation() -> None:
    turn = _history_turn()
    inner = [str(turn.user_message.id), 3]
    outer = [tuple(inner)]
    materials = [_material("初始资料正文")]
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    # 真实登记一条证据：装配层会按显式选择读取它，未知编号会在读取处直接拒绝。
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_calculate_arguments()),
        purpose="work",
    )
    assert observation.evidence_id is not None
    real_evidence_id = observation.evidence_id
    evidence_list = [real_evidence_id]
    loop = _loop(
        harness,
        request=_context_request(
            context=_runtime_context(history=(turn,)),
            required_message_ids=outer,
            materials=tuple(materials),
            selected_evidence_ids=evidence_list,
        ),
    )
    # 构造后篡改调用方容器：内层版本、外层结构与来源列表都不影响本层冻结副本。
    inner[1] = 99
    outer.append(("ev-y", 1))
    materials.append(_material("篡改资料"))
    evidence_list.append("ev-tampered-0009")
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    text = _joined_text(_solver_requests(harness)[0])
    # 冻结的必要历史按原版本进入（turn 正文出现在消息里）。
    assert turn.user_message.content in text
    assert "篡改资料" not in text
    assert "初始资料正文" in text
    # 冻结的证据集合只含构造时那一条，篡改后添加的编号不进入本层。
    assert result.evidence_ids == (real_evidence_id,)


async def test_action_from_client_layer_is_rematerialized_from_frozen_text() -> None:
    """隔离测试：模型调用层交出的对象引用被改也不改变本层实际转发的参数。"""

    async def barrier(requests, kwargs):
        return _response(content=_json(_call_tool_payload()))

    harness = _harness(
        _scripted(
            barrier,
            _response(content=_json(_candidate_payload())),
        )
    )
    seen: list[dict] = []

    original_execute = harness.executor.execute

    async def counting_execute(intent, *, purpose):
        seen.append({"tool_name": intent.tool_name, "arguments": intent.arguments})
        return await original_execute(intent, purpose=purpose)

    harness.executor.execute = counting_execute  # type: ignore[method-assign]
    loop = _loop(harness)
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert seen == [
        {
            "tool_name": "calculate",
            "arguments": {"tasks": [{"operation": "simplify", "expression": "2+2"}]},
        }
    ]


async def test_invalid_rematerialized_action_is_rejected_without_execution(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """故障注入：重物化出口被破坏时以 agent_action_invalid 拒绝，先于工具执行。

    解析器同时服务采集与重物化，正常路径无法走到这条防御分支：这里只把本层的
    规范文本出口替成非法判别值，证明该分支确实接线、且拒绝发生在任何工具动作之前。
    """
    harness = _harness(_scripted(_response(content=_json(_call_tool_payload()))))
    seen: list[str] = []

    async def blocking_execute(intent, *, purpose):
        seen.append(intent.tool_name)
        raise AssertionError("非法行动不得进入执行通道")

    harness.executor.execute = blocking_execute  # type: ignore[method-assign]
    loop = _loop(harness)
    monkeypatch.setattr(
        "agent.dual_path.agent_loop._canonical_action_text",
        lambda parsed: '{"kind": "not_an_action"}',
    )
    with pytest.raises(AgentLoopError) as info:
        await _run(loop)
    assert info.value.code == "agent_action_invalid"
    assert seen == []
    assert len(_solver_requests(harness)) == 1


async def test_result_shapes_are_frozen_and_hide_content_and_live_resources() -> None:
    harness = _harness()
    candidate = _candidate(content=_CANARY)
    result = AgentLoopCandidateResult(
        candidate=candidate,
        candidate_fingerprint=candidate_content_fingerprint(
            freeze_candidate_text(candidate)
        ),
        working_snapshot=await _working_snapshot(harness),
        evidence_ids=("ev-1",),
        full_payload_evidence_ids=("ev-1",),
        used_skills=(("algebra", "1.0"),),
        call_records=(),
        budget_snapshot=harness.budget.snapshot(),
    )
    assert result.kind == "candidate_pending_check"
    assert result.check_strength == "not_checked"
    rendered = repr(result) + str(result)
    assert _CANARY not in rendered
    assert "RunBudget" not in rendered
    assert "budget=" not in rendered
    assert "executor=" not in rendered
    assert "_Executor" not in rendered
    with pytest.raises(FrozenInstanceError):
        result.evidence_ids = ()  # type: ignore[misc]

    clarification = AgentLoopClarificationResult(
        clarification=ClarificationRequest(
            question="请补充化简范围。", missing_information=["范围"]
        ),
        call_records=(),
        budget_snapshot=harness.budget.snapshot(),
    )
    assert clarification.kind == "clarification"
    assert "请补充化简范围。" not in repr(clarification)

    feedback = ToolFeedback(
        sequence=1,
        tool_name="calculate",
        status="ok",
        code=None,
        replayed=False,
        evidence_id="ev-1",
        excerpt=_CANARY,
        excerpt_complete=True,
        omitted_items=0,
        sources=(),
    )
    assert _CANARY not in repr(feedback)
    rejection = ProgramRejection(
        sequence=2,
        tool_name="calculate",
        code="action_rejected_duplicate",
        explanation=_DUPLICATE_EXPLANATION,
    )
    assert _CANARY not in repr(rejection)

    binding = harness.client.trusted_client_binding()
    assert isinstance(binding, ClientRunBinding)
    assert _CANARY not in repr(binding)
    assert "RunBudget" not in repr(binding)
    for field in fields(binding):
        if field.name in ("budget", "executor"):
            assert field.repr is False


# ---------------------------------------------------------------------------
# D. 真实反馈因果（反证①基线与对照）
# ---------------------------------------------------------------------------

_FEEDBACK_BLOCK = re.compile(
    re.escape(_FEEDBACK_HEADER) + r"\n(?P<body>.*?)(?=\n【|\Z)", re.DOTALL
)
_VALUE_PATTERN = re.compile(r"→ ([^；\n]+)")
_FEEDBACK_MISSING = "FEEDBACK_MISSING"


def _feedback_block(text: str) -> str | None:
    """只按固定首行定位程序反馈块；找不到标记返回 None（不在全消息里搜箭头）。"""
    match = _FEEDBACK_BLOCK.search(text)
    return match.group("body") if match else None


def _value_from_feedback_block(text: str) -> str | None:
    """只从标记反馈块的"摘录"段读取真实复算值；块或摘录缺失都返回 None。"""
    block = _feedback_block(text)
    if block is None:
        return None
    parts = block.split("摘录：", 1)
    if len(parts) != 2:
        return None
    match = _VALUE_PATTERN.search(parts[1])
    return match.group(1).strip() if match else None


def _calculate_then_value_handler(expression: str = "2+2"):
    """假 solver：第 1 轮调用真实 calculate；此后只读标记反馈块里的真实复算值。

    找不到标记块时返回**合法哨兵行动**（`submit_candidate`，内容为
    ``FEEDBACK_MISSING``），不抛 mock 意外异常、不按调用序号返回脚本，也不在
    全部消息里搜第一个箭头——反馈接线缺失时先在决策不符处转红。
    """
    seen: list[bool] = []

    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(arguments=_calculate_arguments(expression))
                )
            )
        value = _value_from_feedback_block(_joined_text(requests[-1]))
        seen.append(value is not None)
        if value is None:
            return _response(
                content=_json(_candidate_payload(content=_FEEDBACK_MISSING))
            )
        return _response(
            content=_json(_candidate_payload(content=f"由工具复算，结果是 {value}。"))
        )

    handler.feedback_block_seen = seen  # type: ignore[attr-defined]
    return handler


async def test_tool_feedback_reaches_next_round_and_drives_the_decision() -> None:
    handler = _calculate_then_value_handler("2+2")
    harness = _harness(_scripted(handler))
    loop = _loop(harness)
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    # ① 先证明真实工具执行与证据登记（编号非空且能从真实执行器读回）。
    assert harness.executor.stats().real_attempts == 1
    assert len(_solver_requests(harness)) == 2
    assert len(result.evidence_ids) == 1
    registered = await harness.executor.read_evidence(result.evidence_ids[0])
    assert registered.evidence_id == result.evidence_ids[0]
    # ② 下一请求确实含标记反馈块（假 solver 只读该块），决策反映真实复算值。
    text = _joined_text(_solver_requests(harness)[1])
    assert _FEEDBACK_HEADER in text
    assert "工具：calculate" in text
    assert "状态：ok" in text
    assert "是否复用既有结果：否" in text
    assert "摘录完整性：完整" in text
    assert "→ 4" in text
    assert handler.feedback_block_seen == [True]  # type: ignore[attr-defined]
    assert result.candidate.content == "由工具复算，结果是 4。"
    # 本段新登记的编号只进事实范围：全文范围不得自动扩大。
    assert result.full_payload_evidence_ids == ()


async def test_internal_symbolic_calculation_projection_reaches_real_next_sdk_request() -> None:
    handler = _calculate_then_value_handler("a*exp((n-1)*log(2))")
    harness = _harness(_scripted(handler))
    result = await _run(_loop(harness))

    assert isinstance(result, AgentLoopCandidateResult)
    assert harness.executor.stats().real_attempts == 1
    assert len(_solver_requests(harness)) == 2
    next_request = _joined_text(_solver_requests(harness)[1])
    assert "2**(n - 1)*a" in next_request
    assert "由工具复算，结果是 2**(n - 1)*a。" == result.candidate.content
    assert handler.feedback_block_seen == [True]  # type: ignore[attr-defined]
    assert "InternalCalculationResult" not in next_request
    assert result.budget_snapshot.tool_calls_started == 1


# ---------------------------------------------------------------------------
# D2. 必要历史重建轨道：反馈通道不因重建被丢弃（真实闭环）
# ---------------------------------------------------------------------------

_TIGHT_SOFT = {
    "soft_limit_tokens": 1_200,
    "hard_limit_tokens": 12_000,
    "recent_soft_limit_tokens": 1_200,
    "recent_hard_limit_tokens": 9_000,
}


def _tight_policy(**overrides: object) -> TokenBudgetPolicy:
    """软目标很小、硬限额充足：主装配必然丢必要轮次，重建轨道因此可达。"""
    return replace(_policy(), **{**_TIGHT_SOFT, **overrides})


def _sized_turn(prefix: str, chars: int, *, sequence_number: int) -> RuntimeTurn:
    """按任务 6 装配口径构造较大的完整轮次：用体积真实触发必要历史重建。"""
    return RuntimeTurn(
        user_message=RuntimeMessage(
            id=uuid4(),
            sequence_number=sequence_number,
            role="user",
            content=f"{prefix}问：" + "字" * chars,
            status="completed",
            created_at=_HISTORY_CREATED_AT,
        ),
        assistant_message=RuntimeMessage(
            id=uuid4(),
            sequence_number=sequence_number + 1,
            role="assistant",
            content=f"{prefix}答：" + "字" * chars,
            status="completed",
            created_at=_HISTORY_CREATED_AT,
        ),
    )


def _rebuild_setup() -> tuple[TokenBudgetPolicy, MainRuntimeContext, tuple]:
    """重建三件套：小软目标策略、两轮较大历史、声明为必要来源的两个编号。"""
    first = _sized_turn("必要一", 600, sequence_number=1)
    second = _sized_turn("必要二", 600, sequence_number=3)
    return (
        _tight_policy(),
        _runtime_context(history=(first, second)),
        (
            (first.user_message.id, None),
            (second.assistant_message.id, None),
        ),
    )


def _assert_rebuilt(text: str) -> None:
    """重建轨道的真实判据：必要整轮进入最终消息，未标记资料按同一轨道被丢弃。"""
    assert "必要一问：" in text and "必要二答：" in text
    assert "未标记资料正文" not in text


async def test_tool_feedback_survives_a_required_history_rebuild() -> None:
    """重建后反馈仍进下一轮：正文、来源与版本都出现在真实 SDK 消息里。"""

    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(arguments=_calculate_arguments("2+2"))
                )
            )
        return _response(content=_json(_candidate_payload(content="按工具复算提交。")))

    policy, context, required = _rebuild_setup()
    harness = _harness(_scripted(handler))
    loop = _loop(
        harness,
        request=_context_request(
            policy=policy,
            context=context,
            required_message_ids=required,
            materials=(_material("未标记资料正文"),),
        ),
    )
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert harness.executor.stats().real_attempts == 1
    assert len(_solver_requests(harness)) == 2
    text = _joined_text(_solver_requests(harness)[1])
    _assert_rebuilt(text)
    evidence_id = result.evidence_ids[0]
    assert _FEEDBACK_HEADER in text
    assert "摘录：" in text and "→ 4" in text
    assert f"来源：tool_feedback:calculate（版本：{evidence_id}）" in text


async def test_duplicate_rejection_material_survives_a_required_history_rebuild() -> None:
    """重建后程序拒绝反馈仍在：重复确定性错误的拦截反馈是必需资料。"""

    async def handler(requests, kwargs):
        if len(requests) <= 2:
            return _response(
                content=_json(_call_tool_payload(arguments=_INVALID_ARGUMENTS))
            )
        return _response(content=_json(_candidate_payload(content="已更换参数。")))

    policy, context, required = _rebuild_setup()
    harness = _harness(_scripted(handler))
    loop = _loop(
        harness,
        request=_context_request(
            policy=policy,
            context=context,
            required_message_ids=required,
            materials=(_material("未标记资料正文"),),
        ),
    )
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert harness.executor.stats().real_attempts == 0  # 两次都在执行前被挡
    assert len(_solver_requests(harness)) == 3
    text = _joined_text(_solver_requests(harness)[2])
    _assert_rebuilt(text)
    assert _REJECTION_HEADER in text
    assert "代码：action_rejected_duplicate" in text
    assert "来源：program_action_rejection（版本：未提供）" in text


async def test_upgrade_materials_survive_a_required_history_rebuild() -> None:
    """重建后升级诊断与未通过候选仍在：两者都是明确要求保留的升级资料。"""
    first = _sized_turn("必要一", 600, sequence_number=1)
    second = _sized_turn("必要二", 600, sequence_number=3)
    sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(history=(first, second)),
        required_message_ids=(
            (first.user_message.id, None),
            (second.assistant_message.id, None),
        ),
    )
    diagnostics = SimpleCalculationDiagnostics(
        evidence_id="ev-t10diag-000001",
        items=(
            SimpleCalculationItemOutcome(
                index=1,
                operation="simplify",
                expression="2*x + 1",
                claimed_expression="2*x + 2",
                succeeded=True,
                matched=False,
                computed_expression="2*x + 1",
            ),
        ),
    )

    async def handler(requests, kwargs):
        text = _joined_text(requests[-1])
        _assert_rebuilt(text)
        assert "upgrade_calculation_diagnostics" in text
        assert "未通过（声明与实际结果不一致）" in text
        assert "upgrade_unvalidated_candidate" in text
        assert _DIAGNOSTIC_CANDIDATE_CONTENT in text
        return _response(content=_json(_candidate_payload(content="按诊断改走另一条方法。")))

    harness = _harness({"solver": handler})
    handoff = _handoff(
        harness,
        skill_snapshot=harness.skill_state.snapshot(),
        sources=sources,
        working_snapshot=None,
    )
    handoff = replace(
        handoff,
        calculation=diagnostics,
        unvalidated_candidate=_candidate(content=_DIAGNOSTIC_CANDIDATE_CONTENT),
    )
    loop = _upgrade(handoff, client=harness.client, policy=_tight_policy())
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 1
    # 未通过候选与诊断不是事实证据。
    assert result.evidence_ids == ()
    assert result.full_payload_evidence_ids == ()


async def test_upgrade_source_materials_survive_a_required_history_rebuild() -> None:
    """升级来源的显式资料按保留通道进入最终消息：正文、来源与版本逐字保留。

    交接包里的资料默认未标记；升级入口在构造期重建独立副本并固定保留标记，
    必要历史重建后仍逐字进入真实 SDK 消息。原件不被改写：运行结束后交接包里
    仍是同一个未标记资料对象（普通入口的未标记口径不受影响，由重建轨道的
    路由入口对照测试各自钉死）。
    """
    first = _sized_turn("必要一", 600, sequence_number=1)
    second = _sized_turn("必要二", 600, sequence_number=3)
    original = _material(
        "升级来源资料正文：按旧结论继续。",
        source="upgrade_task10_source",
        version="v7",
    )
    assert original.retained_for_rebuild is False
    sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(history=(first, second)),
        required_message_ids=(
            (first.user_message.id, None),
            (second.assistant_message.id, None),
        ),
        materials=(original,),
    )

    async def handler(requests, kwargs):
        # 假 solver 照常提交候选：判据放在运行之后按**真实 SDK 消息**断言，
        # 资料被丢弃时先在断言处转红，而不是在替身里抛异常被折成传输失败。
        return _response(content=_json(_candidate_payload(content="按升级资料提交。")))

    harness = _harness({"solver": handler})
    handoff = _handoff(
        harness,
        skill_snapshot=harness.skill_state.snapshot(),
        sources=sources,
        working_snapshot=None,
    )
    loop = _upgrade(handoff, client=harness.client, policy=_tight_policy())
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 1
    text = _joined_text(_solver_requests(harness)[0])
    _assert_rebuilt(text)
    assert original.text in text
    assert "来源：upgrade_task10_source（版本：v7）" in text
    # 交接包原件（含其默认未标记口径）不被本层改写。
    assert sources.materials[0] is original
    assert original.retained_for_rebuild is False
    # 升级资料不是事实证据。
    assert result.evidence_ids == ()

    # 对照：同一升级通道超限仍整体拒绝——不截断、不抬预算、零请求零计量。
    oversized = _material(
        "超大升级资料正文：" + "字" * 20_000, source="upgrade_task10_source"
    )
    oversize_sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(history=(first, second)),
        required_message_ids=(
            (first.user_message.id, None),
            (second.assistant_message.id, None),
        ),
        materials=(oversized,),
    )
    oversized_harness = _harness({"solver": handler})
    oversized_handoff = _handoff(
        oversized_harness,
        skill_snapshot=oversized_harness.skill_state.snapshot(),
        sources=oversize_sources,
        working_snapshot=None,
    )
    oversized_loop = _upgrade(
        oversized_handoff,
        client=oversized_harness.client,
        policy=_tight_policy(hard_limit_tokens=12_000),
    )
    with pytest.raises(ContextBudgetExceeded) as info:
        await _run(oversized_loop)
    assert info.value.code == "context_budget_exceeded"
    assert _solver_requests(oversized_harness) == []
    assert _marks(oversized_harness.budget) == (0, 0, 0, 0, 0, 0, 0)


async def test_retained_material_over_limit_fails_controlled_without_truncation() -> None:
    """带保留标记的资料顶破硬限额：受控拒绝，不截断、不抬预算、零计量。

    保留资料属于"必须逐字进入最终正文"的通道：装配层宁可整体拒绝也不得截断或
    改写，本层因此不得发出任何请求，也不得抬高调用方给的硬限额。
    """

    async def handler(requests, kwargs):
        return _response(content=_json(_candidate_payload(content="资料完整进正文。")))

    def retained(text: str) -> LabeledMaterial:
        return LabeledMaterial(
            text=text, source="tool_feedback:calculate", retained_for_rebuild=True
        )

    oversized = retained("超大资料正文：" + "字" * 20_000)
    harness = _harness(_scripted(handler))
    loop = _loop(
        harness,
        request=_context_request(
            policy=_tight_policy(hard_limit_tokens=12_000), materials=(oversized,)
        ),
    )
    with pytest.raises(ContextBudgetExceeded) as info:
        await _run(loop)
    assert info.value.code == "context_budget_exceeded"
    # 受控拒绝的真实判据：零请求、零工具、零求解轮——不存在"截断后照发"。
    assert _solver_requests(harness) == []
    assert _marks(harness.budget) == (0, 0, 0, 0, 0, 0, 0)
    assert harness.executor.stats().real_attempts == 0

    # 对照：同一通道在放得下时逐字进入正文（不截断、不改写）。
    fitted = retained("可放下资料正文：" + "字" * 1_200)
    harness = _harness(_scripted(handler))
    result = await _run(
        _loop(
            harness,
            request=_context_request(
                policy=_tight_policy(hard_limit_tokens=12_000), materials=(fitted,)
            ),
        )
    )
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 1
    assert fitted.text in _joined_text(_solver_requests(harness)[0])


async def test_two_different_real_results_drive_two_different_decisions() -> None:
    decisions: list[str] = []
    for expression, expected in (("2+2", "4"), ("3*3", "9")):
        harness = _harness(_scripted(_calculate_then_value_handler(expression)))
        result = await _run(_loop(harness))
        assert isinstance(result, AgentLoopCandidateResult)
        assert f"结果是 {expected}。" in result.candidate.content
        assert harness.executor.stats().real_attempts == 1
        decisions.append(result.candidate.content)
    assert decisions[0] != decisions[1]


async def test_zero_tool_round_returns_candidate_and_prompt_carries_question() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert harness.executor.stats().real_attempts == 0
    assert len(_solver_requests(harness)) == 1
    assert _QUESTION in _joined_text(_solver_requests(harness)[0])


@pytest.mark.parametrize(
    ("guidance_mode", "personalization_enabled", "expected"),
    [
        ("hint_first", True, "先给一个具体可操作的解题提示"),
        ("direct", True, "先给出结论，再解释关键步骤"),
        ("hint_first", False, None),
        ("unknown-guidance-mode", True, None),
        (None, True, None),
    ],
)
async def test_solver_sdk_receives_only_the_enabled_guidance_preference(
    guidance_mode: str | None, personalization_enabled: bool, expected: str | None
) -> None:
    profile = _learning_profile(guidance_mode) if guidance_mode is not None else None
    context = replace(
        _runtime_context(profile=profile),
        personalization_enabled=personalization_enabled,
    )
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    result = await _run(_loop(harness, mode="deep", context=context))
    assert isinstance(result, AgentLoopCandidateResult)

    text = _joined_text(_solver_requests(harness)[0])
    if expected is None:
        assert "【引导方式】" not in text
    else:
        assert text.count("【引导方式】") == 1
        assert expected in text
        assert "学生本轮明确提出的讲解要求优先于此偏好" in text
    assert "【精简用户画像】" not in text
    assert "这条学习目标只用于验证画像隔离" not in text
    assert "unknown-guidance-mode" not in text


async def test_update_state_values_really_enter_the_next_request() -> None:
    at_round_two: list[str] = []

    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _update_state_payload(
                        facts=[{"fact": "题目要求把 2+2 化为最简形式", "evidence_ids": []}],
                        method_adjustments=["先做数值化简"],
                    )
                )
            )
        at_round_two.append(
            "\n".join(
                str(message.get("content", "")) for message in requests[-1]["messages"]  # type: ignore[union-attr]
            )
        )
        return _response(content=_json(_candidate_payload()))

    harness = _harness(_scripted(handler))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 2
    assert "题目要求把 2+2 化为最简形式" in at_round_two[0]
    assert "先做数值化简" in at_round_two[0]
    assert result.working_snapshot.facts
    assert result.budget_snapshot.tool_calls_started == 0


# ---------------------------------------------------------------------------
# E. 一行动、串行与一次性启动
# ---------------------------------------------------------------------------


async def test_one_action_forwards_exactly_one_tool_call() -> None:
    calls: list[tuple[str, dict]] = []
    harness = _harness(_scripted(_calculate_then_value_handler("2+2")))
    original = harness.executor.execute

    async def counting(intent, *, purpose):
        calls.append((intent.tool_name, intent.arguments))
        return await original(intent, purpose=purpose)

    harness.executor.execute = counting  # type: ignore[method-assign]
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(calls) == 1


async def test_next_model_request_waits_until_the_tool_finishes() -> None:
    entered = asyncio.Event()
    release = asyncio.Event()
    harness = _harness(_scripted(_calculate_then_value_handler("2+2")))
    original = harness.executor.execute

    async def gated(intent, *, purpose):
        entered.set()
        await release.wait()
        return await original(intent, purpose=purpose)

    harness.executor.execute = gated  # type: ignore[method-assign]
    loop = _loop(harness)
    task = asyncio.ensure_future(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    # 工具尚未返回：第二轮模型请求不得开始（无 sleep，用事件屏障）。
    await asyncio.sleep(0)
    assert len(_solver_requests(harness)) == 1
    release.set()
    result = await asyncio.wait_for(task, timeout=5.0)
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 2


async def test_second_and_concurrent_execution_are_rejected_without_double_run() -> None:
    entered = asyncio.Event()
    release = asyncio.Event()

    async def blocking(requests, kwargs):
        entered.set()
        await release.wait()
        return _response(content=_json(_candidate_payload()))

    harness = _harness(_scripted(blocking))
    loop = _loop(harness)
    task = asyncio.ensure_future(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    with pytest.raises(AgentLoopError) as info:
        await loop.run()
    assert info.value.code == "agent_loop_already_executed"
    assert _marks(harness.budget)[5] == 1  # 第二次没有新增解题轮次
    release.set()
    result = await asyncio.wait_for(task, timeout=5.0)
    assert isinstance(result, AgentLoopCandidateResult)
    with pytest.raises(AgentLoopError) as info2:
        await loop.run()
    assert info2.value.code == "agent_loop_already_executed"
    assert len(_solver_requests(harness)) == 1


# ---------------------------------------------------------------------------
# F. 状态与证据引用
# ---------------------------------------------------------------------------


async def test_candidate_citing_unknown_evidence_is_rejected_without_more_requests() -> None:
    harness = _harness(
        _scripted(
            _response(
                content=_json(
                    _candidate_payload(evidence_ids=("ev-unknown-0001",))
                )
            )
        )
    )
    with pytest.raises(AgentLoopError) as info:
        await _run(_loop(harness))
    assert info.value.code == "agent_evidence_reference_invalid"
    assert len(_solver_requests(harness)) == 1


async def test_candidate_citing_skill_evidence_is_rejected() -> None:
    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        tool="load_skill", arguments={"skill_id": "algebra"}
                    )
                )
            )
        text = "\n".join(
            str(message.get("content", "")) for message in requests[-1]["messages"]  # type: ignore[union-attr]
        )
        evidence_id = _evidence_id_from_text(text)
        assert evidence_id is not None
        return _response(
            content=_json(_candidate_payload(evidence_ids=(evidence_id,)))
        )

    harness = _harness(_scripted(handler))
    with pytest.raises(AgentLoopError) as info:
        await _run(_loop(harness))
    # 方法提示不是事实证据：候选不得引用 Skill 来源编号。
    assert info.value.code == "agent_evidence_reference_invalid"


def _evidence_id_from_text(text: str) -> str | None:
    match = re.search(r"证据编号：(\S+)", text)
    if match is None or match.group(1) == "无":
        return None
    return match.group(1)


async def test_working_state_reference_failure_propagates_unwrapped() -> None:
    """工作状态引用失败：本层不翻译，未知编号与策略引用各自原样上抛。

    未知/跨运行编号由执行器通道原样抛出（`ToolReadError`），策略来源由工作状态
    层抛出（`WorkingStateError`）——两者都不得被本层改写成自造的固定码。
    """
    harness = _harness(
        _scripted(
            _response(
                content=_json(
                    _update_state_payload(
                        facts=[
                            {
                                "fact": "引用了不存在的证据",
                                "evidence_ids": ["ev-missing-0002"],
                            }
                        ]
                    )
                )
            )
        )
    )
    with pytest.raises(ToolReadError) as info:
        await _run(_loop(harness))
    assert info.value.code == "tool_evidence_not_found"

    async def skill_handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        tool="load_skill", arguments={"skill_id": "algebra"}
                    )
                )
            )
        evidence_id = _evidence_id_from_text(_joined_text(requests[-1]))
        assert evidence_id is not None
        return _response(
            content=_json(
                _update_state_payload(
                    facts=[{"fact": "引用方法提示", "evidence_ids": [evidence_id]}]
                )
            )
        )

    wired = _harness(_scripted(skill_handler))
    with pytest.raises(WorkingStateError) as skill_info:
        await _run(_loop(wired))
    assert skill_info.value.code == "working_state_skill_reference"


async def test_calculate_business_failure_is_verified_then_feeds_next_round() -> None:
    """真实执行器 + 测试私有选择性验证器：失败批次读回逐项核实后允许继续。"""
    verifier = _SelectiveVerifier(frozenset({"1/0"}))

    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        arguments=_calculate_arguments(
                            "1/0", claimed_expression="0"
                        )
                    )
                )
            )
        text = "\n".join(
            str(message.get("content", "")) for message in requests[-1]["messages"]  # type: ignore[union-attr]
        )
        assert "计算失败（确定性错误）" in text
        return _response(
            content=_json(_candidate_payload(content="该式在实数范围内无定义。"))
        )

    harness = _harness(_scripted(handler), verifier=verifier)
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    # 读回核实通过：证据进入本段事实范围；全文范围仍须调用方显式选择，不自动扩大。
    assert result.evidence_ids and len(result.evidence_ids) == 1
    assert result.full_payload_evidence_ids == ()
    assert result.candidate.content == "该式在实数范围内无定义。"
    # 失败判决不写成"成功"，也不重跑工具。
    assert harness.executor.stats().real_attempts == 1
    assert len(_solver_requests(harness)) == 2


async def test_scope_failure_is_reused_across_calculation_batches() -> None:
    verifier = SympyCalculationStepVerifier()
    verified_expressions = []

    class CountingVerifier:
        async def verify(self, *, task, claimed_expression):
            verified_expressions.append(task.expression)
            return await verifier.verify(task=task, claimed_expression=claimed_expression)

    original = {
        "operation": "solve", "expression": "sqrt(x+6)", "right_expression": "x",
        "variable": "x", "claimed_expression": "[3]", "requested_domain": "real",
    }
    squared = {**original, "expression": "x**2-x-6", "right_expression": "0", "claimed_expression": "[-2,3]"}
    substitution = {"operation": "simplify", "expression": "sqrt(3+6)-3", "claimed_expression": "0"}
    batches = ([original, squared], [substitution, original], [original, original])
    mixed_evidence_id = None

    async def handler(requests, kwargs):
        nonlocal mixed_evidence_id
        turn = len(requests)
        text = _joined_text(requests[-1])
        if turn == 2:
            assert "1. solve：未能完成声明核对" in text
            assert "scope_unproven" in text
            assert "复核结果 [-2, 3]" in text
        elif turn == 3:
            assert "1. simplify：核对在声明范围内一致" in text
            assert "2. solve：未能完成声明核对" in text
            assert "本项沿用此前的范围核查反馈" in text
            mixed_evidence_id = _evidence_id_from_text(text)
            assert mixed_evidence_id is not None
        elif turn == 4:
            assert "代码：tool_calculation_scope_repeated" in text
            assert "第 1、2 项" in text
            assert "证据编号：无" in text
            return _response(content=_json(_candidate_payload(
                content="平方后得候选根 3 和 -2，代回原式，仅 3 成立。",
                evidence_ids=[mixed_evidence_id],
            )))
        return _response(content=_json(_call_tool_payload(arguments={"tasks": batches[turn - 1]})))

    harness = _harness(_scripted(handler), verifier=CountingVerifier())
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert result.candidate.evidence_ids == [mixed_evidence_id]
    assert verified_expressions == ["sqrt(x+6)", "x**2-x-6", "sqrt(3+6)-3"]
    assert harness.budget.snapshot().tool_calls_started == 2
    assert harness.executor.stats().evidence_count == 2


# ---------------------------------------------------------------------------
# F2. 事实证据集合：入口按执行器核验，方法来源不得冒充事实，全文范围显式选择
# ---------------------------------------------------------------------------


def _batch_arguments(count: int) -> dict:
    """真实可执行的小批量计算：每项一个窄表达式，载荷总量可控。"""
    return {
        "tasks": [
            {"operation": "simplify", "expression": f"({index + 1}+0)"}
            for index in range(count)
        ]
    }


async def test_entry_verifies_selected_evidence_against_the_real_executor() -> None:
    """合法事实编号按真实执行器读回后放行；未知编号与非法来源在入场即拒绝。"""
    real_id = ""
    excerpt: str | None = None

    async def handler(requests, kwargs):
        return _response(content=_json(_candidate_payload(evidence_ids=(real_id,))))

    harness = _harness({"solver": handler})
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_calculate_arguments("2+2")),
        purpose="work",
    )
    assert observation.evidence_id is not None and observation.excerpt is not None
    real_id = observation.evidence_id
    excerpt = observation.excerpt
    loop = _loop(harness, request=_context_request(selected_evidence_ids=(real_id,)))
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    text = _joined_text(_solver_requests(harness)[0])
    # 合法事实按调用方选择进入装配，且未被自动升级为全文。
    assert excerpt is not None and excerpt in text
    assert "正文（摘录）：" in text
    assert "正文（全文）：" not in text
    assert result.evidence_ids == (real_id,)
    assert result.full_payload_evidence_ids == ()

    unknown = _loop(
        harness,
        request=_context_request(selected_evidence_ids=("ev-t10unknown-000001",)),
    )
    with pytest.raises(AgentLoopError) as info:
        await _run(unknown)
    assert info.value.code == "agent_evidence_reference_invalid"


async def test_entry_rejects_skill_evidence_passed_as_fact() -> None:
    """经 selected_evidence_ids 交来的 Skill 证据不是事实引用：入口受控拒绝。"""
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="load_skill", arguments={"skill_id": "algebra"}),
        purpose="work",
    )
    skill_evidence_id = observation.evidence_id
    assert skill_evidence_id is not None
    # 上面这次是真实加载方法资料（留痕披露）：此后拒绝必须零新增计量。
    marks_before = _marks(harness.budget)
    assert marks_before[4] == 1 and marks_before[5] == 0
    loop = _loop(
        harness, request=_context_request(selected_evidence_ids=(skill_evidence_id,))
    )
    with pytest.raises(AgentLoopError) as info:
        await _run(loop)
    # 拒绝发生在任何模型请求与任何求解轮之前：方法通道与事实通道不混用。
    assert info.value.code == "agent_evidence_reference_invalid"
    assert _solver_requests(harness) == []
    assert _marks(harness.budget) == marks_before


async def test_full_payload_is_only_the_callers_explicit_choice() -> None:
    """同一真实证据：不选全文只有摘录，显式选择才渲染全文与载荷尾部。"""
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_batch_arguments(16)),
        purpose="work",
    )
    real_id = observation.evidence_id
    assert real_id is not None
    evidence = await harness.executor.read_evidence(real_id)
    # 载荷独有标记：摘录是编号清单，只有全文才带规范 JSON 字段。
    marker = '"total_items":16'
    assert marker in evidence.payload_json
    excerpt = evidence.excerpt
    assert marker not in excerpt  # 对照判据成立

    def request_for(full_ids: object):
        return _context_request(
            selected_evidence_ids=(real_id,), full_payload_evidence_ids=full_ids
        )

    excerpt_loop = _loop(harness, request=request_for(()))
    excerpt_result = await _run(excerpt_loop)
    assert isinstance(excerpt_result, AgentLoopCandidateResult)
    excerpt_text = _joined_text(_solver_requests(harness)[0])
    assert "正文（摘录）：" in excerpt_text
    assert "正文（全文）：" not in excerpt_text
    assert excerpt in excerpt_text
    assert marker not in excerpt_text
    assert excerpt_result.full_payload_evidence_ids == ()

    full_loop = _loop(harness, request=request_for((real_id,)))
    full_result = await _run(full_loop)
    assert isinstance(full_result, AgentLoopCandidateResult)
    full_text = _joined_text(_solver_requests(harness)[1])
    assert "正文（全文）：" in full_text
    assert marker in full_text
    assert full_result.full_payload_evidence_ids == (real_id,)


async def test_full_payload_over_limit_fails_controlled_without_truncation() -> None:
    """显式全文超出硬限额：受控拒绝，不截断、不提高预算、不消耗求解轮。"""
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_batch_arguments(16)),
        purpose="work",
    )
    real_id = observation.evidence_id
    assert real_id is not None
    tight = _tight_policy(hard_limit_tokens=3_000)
    loop = _loop(
        harness,
        request=_context_request(
            policy=tight,
            selected_evidence_ids=(real_id,),
            full_payload_evidence_ids=(real_id,),
        ),
    )
    with pytest.raises(ContextBudgetExceeded) as info:
        await _run(loop)
    assert info.value.code == "context_budget_exceeded"
    # 拒绝发生在装配期：没有请求、没有求解轮，也没有把正文截短后放行。
    assert _solver_requests(harness) == []
    assert _marks(harness.budget)[5] == 0
    # 对照：同一策略下摘录模式照常装配（超限来自"显式全文"这一选择本身）。
    excerpt_loop = _loop(
        harness,
        request=_context_request(policy=tight, selected_evidence_ids=(real_id,)),
    )
    excerpt_result = await _run(excerpt_loop)
    assert isinstance(excerpt_result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 1


# ---------------------------------------------------------------------------
# G. 工具重复保护与确定性拒绝闭环
# ---------------------------------------------------------------------------

_INVALID_ARGUMENTS = {"tasks": [{"operation": "not_an_operation", "expression": "1+1"}]}
_ARGUMENTS_INVALID_TEXT = "工具参数未通过严格校验，本次未执行。"


def _counting_execute(harness: _Harness) -> list[tuple[str, dict]]:
    calls: list[tuple[str, dict]] = []
    original = harness.executor.execute

    async def counting(intent, *, purpose):
        calls.append((intent.tool_name, intent.arguments))
        return await original(intent, purpose=purpose)

    harness.executor.execute = counting  # type: ignore[method-assign]
    return calls


async def test_first_deterministic_rejection_feeds_back_and_next_round_fixes_it() -> None:
    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(_call_tool_payload(arguments=_INVALID_ARGUMENTS))
            )
        if len(requests) == 2:
            text = "\n".join(
                str(message.get("content", "")) for message in requests[-1]["messages"]  # type: ignore[union-attr]
            )
            # 首次确定性拒绝：固定说明照抄进反馈，且真实进入下一轮。
            assert _ARGUMENTS_INVALID_TEXT in text
            assert "摘录完整性：完整" in text
            assert "证据编号：无" in text
            return _response(
                content=_json(
                    _call_tool_payload(arguments=_calculate_arguments("2+2"))
                )
            )
        return _response(
            content=_json(_candidate_payload(content="换成合法参数后工具执行成功。"))
        )

    harness = _harness(_scripted(handler))
    calls = _counting_execute(harness)
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert [name for name, _ in calls] == ["calculate", "calculate"]
    assert harness.executor.stats().real_attempts == 1  # 只有第二次真正执行
    assert result.candidate.content == "换成合法参数后工具执行成功。"


async def test_duplicate_deterministic_error_is_rejected_before_execute() -> None:
    rejected_at: list[str] = []

    async def handler(requests, kwargs):
        if len(requests) in (1, 2):
            return _response(
                content=_json(_call_tool_payload(arguments=_INVALID_ARGUMENTS))
            )
        text = "\n".join(
            str(message.get("content", "")) for message in requests[-1]["messages"]  # type: ignore[union-attr]
        )
        # 拦截反馈是本层程序反馈：不是工具结果，不伪造 ToolFeedback／replayed。
        assert _REJECTION_HEADER in text
        assert "代码：action_rejected_duplicate" in text
        assert _DUPLICATE_EXPLANATION in text
        assert "是否复用既有结果" not in text
        rejected_at.append(text)
        return _response(content=_json(_candidate_payload(content="已更换为合法参数。")))

    harness = _harness(_scripted(handler))
    calls = _counting_execute(harness)
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    # 同规范 JSON 键第二次提出：execute 零增量、物理工具调用零增量。
    assert [name for name, _ in calls] == ["calculate"]
    assert len(rejected_at) == 1
    stats = harness.executor.stats()
    assert stats.real_attempts == 0
    assert stats.replay_returns == 0
    assert result.budget_snapshot.tool_calls_started <= 1
    assert len(_solver_requests(harness)) == 3


async def test_successful_same_key_is_replayed_by_the_executor_without_new_attempt() -> None:
    async def handler(requests, kwargs):
        if len(requests) <= 2:
            return _response(
                content=_json(
                    _call_tool_payload(arguments=_calculate_arguments("2+2"))
                )
            )
        text = "\n".join(
            str(message.get("content", "")) for message in requests[-1]["messages"]  # type: ignore[union-attr]
        )
        assert "是否复用既有结果：是" in text
        return _response(content=_json(_candidate_payload(content="复用既有结果。")))

    harness = _harness(_scripted(handler))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    stats = harness.executor.stats()
    assert stats.real_attempts == 1
    assert stats.replay_returns == 1
    assert result.candidate.content == "复用既有结果。"


class _SelectiveVerifier:
    """只在指定表达式上失败，其余转发真实 Sympy 验证器（不使用模型）。"""

    def __init__(self, failing: frozenset[str]) -> None:
        self._failing = failing
        self._real = SympyCalculationStepVerifier()
        self.calls: list[str] = []

    async def verify(self, *, task, claimed_expression):
        self.calls.append(task.expression)
        if task.expression in self._failing:
            raise CalculationStepVerificationError("确定性计算无法完成（测试替身）")
        return await self._real.verify(task=task, claimed_expression=claimed_expression)


def _stub_execute(harness: _Harness, observation: ToolObservation) -> None:
    """契约边界替身：只替换执行入口的返回值，其余判定仍走真实本层逻辑。

    这里注入的合法 `ToolObservation` 是测试私有构造，不冒充真实执行器返回；
    用于覆盖真实执行器难以稳定构造的判定表行（1／2／3／6）。
    """

    async def stub(intent, *, purpose):
        return observation

    harness.executor.execute = stub  # type: ignore[method-assign]


def _observation(
    *,
    status: str,
    code: str | None,
    evidence_id: str | None = None,
    excerpt: str | None = "测试私有观察摘录",
    excerpt_complete: bool = False,
    omitted_items: int = 0,
    replayed: bool = False,
) -> ToolObservation:
    return ToolObservation(
        status=status,  # type: ignore[arg-type]
        code=code,  # type: ignore[arg-type]
        replayed=replayed,
        evidence_id=evidence_id,
        excerpt=excerpt,
        excerpt_complete=excerpt_complete,
        omitted_items=omitted_items,
        sources=(),
    )


async def test_failure_observations_terminate_without_new_round() -> None:
    cases = (
        _observation(status="unavailable", code="tool_dependency_unavailable"),
        _observation(
            status="error",
            code="tool_result_invalid",
            evidence_id="ev-伪造-0001",
        ),
        _observation(
            status="error",
            code="tool_result_too_large",
            evidence_id="ev-伪造-0002",
        ),
        _observation(status="temporary_failure", code="tool_temporary_failure"),
        _observation(status="error", code="tool_execution_failed", evidence_id=None),
    )
    for observation in cases:
        harness = _harness(
            _scripted(_response(content=_json(_call_tool_payload())))
        )
        _stub_execute(harness, observation)
        with pytest.raises(AgentLoopError) as info:
            await _run(_loop(harness))
        assert info.value.code == "agent_tool_execution_failed", observation.code
        # 终止即不再安排下一次操作。
        assert len(_solver_requests(harness)) == 1, observation.code


async def test_verified_calculate_failure_shape_mismatch_terminates() -> None:
    """读回失败／错工具／错批次一律受控终止，不因编号非空而恢复。"""

    async def handler(requests, kwargs):
        return _response(
            content=_json(
                _call_tool_payload(
                    arguments=_calculate_arguments("1/0", claimed_expression="0")
                )
            )
        )

    # ① 证据不可读：读取通道拒绝。
    harness = _harness(_scripted(handler), verifier=_SelectiveVerifier(frozenset({"1/0"})))
    observation = await harness.executor.execute(
        ToolCallIntent(
            tool_name="calculate",
            arguments=_calculate_arguments("1/0", claimed_expression="0"),
        ),
        purpose="work",
    )
    assert observation.evidence_id is not None
    real_read = harness.executor.read_evidence

    async def unreadable(evidence_id):
        raise ToolReadError("证据编号不存在（测试替身）", code="tool_evidence_not_found")

    harness.executor.read_evidence = unreadable  # type: ignore[method-assign]
    with pytest.raises(AgentLoopError) as info:
        await _run(_loop(harness))
    assert info.value.code == "agent_evidence_reference_invalid"
    harness.executor.read_evidence = real_read  # type: ignore[method-assign]

    # ② 错工具名：读回的证据编号存在但与本次工具不符。
    def wrong_tool_reader(real):
        async def reader(evidence_id):
            evidence = await real(evidence_id)
            return ToolEvidence(
                evidence_id=evidence.evidence_id,
                tool_name="memory_search",
                sequence=evidence.sequence,
                payload_json=evidence.payload_json,
                payload_bytes=evidence.payload_bytes,
                sources=evidence.sources,
                excerpt=evidence.excerpt,
                excerpt_complete=evidence.excerpt_complete,
                omitted_items=evidence.omitted_items,
            )

        return reader

    harness.executor.read_evidence = wrong_tool_reader(real_read)  # type: ignore[method-assign]
    with pytest.raises(AgentLoopError) as info2:
        await _run(_loop(harness))
    assert info2.value.code == "agent_evidence_inconsistent"

    # ③ 非法载荷形状：读回正文被篡改。
    def bad_payload_reader(real):
        async def reader(evidence_id):
            evidence = await real(evidence_id)
            broken = '{"tool": "calculate", "total_items": 999, "failed_items": 0, "items": []}'
            return ToolEvidence(
                evidence_id=evidence.evidence_id,
                tool_name="calculate",
                sequence=evidence.sequence,
                payload_json=broken,
                payload_bytes=len(broken.encode("utf-8")),
                sources=evidence.sources,
                excerpt=evidence.excerpt,
                excerpt_complete=evidence.excerpt_complete,
                omitted_items=evidence.omitted_items,
            )

        return reader

    harness.executor.read_evidence = bad_payload_reader(real_read)  # type: ignore[method-assign]
    with pytest.raises(AgentLoopError) as info3:
        await _run(_loop(harness))
    assert info3.value.code == "agent_evidence_inconsistent"


# ---------------------------------------------------------------------------
# H. 方法资料（真实 load_skill）与图片观察（真实入口转发）
# ---------------------------------------------------------------------------

_ACCESS_DENIED_TEXT = "当前运行未获准执行该工具或访问该范围，本次未执行。"


def _skill_load_payload(skill_id: str) -> dict:
    return _call_tool_payload(tool="load_skill", arguments={"skill_id": skill_id})


async def _loaded_skill_snapshot(harness: _Harness):
    return await harness.executor.snapshot_loaded_skills()


async def test_loaded_skill_reaches_next_round_and_capacity_refusal_feeds_back() -> None:
    loaded_ids = ("algebra", "geometry")
    versions = {sid: skill_definition(sid).version for sid in loaded_ids}
    first_lines = {
        sid: skill_definition(sid).rendered_text.splitlines()[0] for sid in loaded_ids
    }

    async def handler(requests, kwargs):
        index = len(requests)
        text = _joined_text(requests[-1])
        if index == 1:
            return _response(content=_json(_skill_load_payload("algebra")))
        if index == 2:
            # 真实加载的方法正文与版本必须进入下一轮请求。
            assert f"策略：algebra（版本 {versions['algebra']}）" in text
            assert first_lines["algebra"] in text
            return _response(content=_json(_skill_load_payload("geometry")))
        if index == 3:
            for skill_id in loaded_ids:
                assert f"策略：{skill_id}（版本 {versions[skill_id]}）" in text
            # 第三份超出 agent 路径的槽位上限：真实执行器动态拒绝（无证据、无副作用）。
            return _response(content=_json(_skill_load_payload("concept_explanation")))
        if index == 4:
            assert _ACCESS_DENIED_TEXT in text
            denied_skill = skill_definition("concept_explanation")
            assert f"策略：{denied_skill.skill_id}（版本 {denied_skill.version}）" not in text
            assert denied_skill.rendered_text.splitlines()[0] not in text
            return _response(
                content=_json(_candidate_payload(content="只用两份已加载的方法提示。"))
            )
        raise AssertionError("超出脚本轮次")

    harness = _harness(_scripted(handler))
    calls = _counting_execute(harness)
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert [name for name, _ in calls] == ["load_skill", "load_skill", "load_skill"]
    assert {skill_id for skill_id, _ in result.used_skills} == set(loaded_ids)
    for skill_id, version in result.used_skills:
        assert version == versions[skill_id]
    snapshot = await _loaded_skill_snapshot(harness)
    assert snapshot is not None
    assert len(snapshot.loaded) == 2


async def test_repeated_skill_load_is_replayed_without_extra_state_or_metering() -> None:
    async def handler(requests, kwargs):
        index = len(requests)
        if index in (1, 2):
            return _response(content=_json(_skill_load_payload("algebra")))
        assert "是否复用既有结果：是" in _joined_text(requests[-1])
        return _response(content=_json(_candidate_payload(content="方法提示已就绪。")))

    harness = _harness(_scripted(handler))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    stats = harness.executor.stats()
    assert stats.real_attempts == 1
    assert stats.replay_returns == 1
    assert [skill_id for skill_id, _ in result.used_skills] == ["algebra"]
    snapshot = await _loaded_skill_snapshot(harness)
    assert snapshot is not None
    assert len(snapshot.loaded) == 1


async def test_observe_image_intent_is_forwarded_verbatim_and_can_be_cited() -> None:
    image_id = str(uuid4())
    target = "确认 AB 与 CD 上标注的平行记号"
    evidence_id = "ev-t10image-000001"
    seen: list[tuple[str, dict, str]] = []

    async def stub(intent, *, purpose):
        seen.append((intent.tool_name, dict(intent.arguments), purpose))
        # 契约边界替身：本层只做入口转发与反馈整理，图片栈真实行为由任务 4 覆盖。
        return _observation(
            status="ok",
            code=None,
            evidence_id=evidence_id,
            excerpt="观察到标注记号位于两条线段上。",
            excerpt_complete=True,
        )

    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        tool="observe_image",
                        arguments={"image_ids": [image_id], "target": target},
                    )
                )
            )
        text = _joined_text(requests[-1])
        assert "工具：observe_image" in text
        assert _FEEDBACK_HEADER in text
        return _response(
            content=_json(
                _candidate_payload(
                    content="依据图形标注继续推理。", evidence_ids=(evidence_id,)
                )
            )
        )

    harness = _harness(_scripted(handler))
    harness.executor.execute = stub  # type: ignore[method-assign]
    real_read = harness.executor.read_evidence

    async def reader(value: str) -> ToolEvidence:
        if value != evidence_id:
            return await real_read(value)
        # 与真实图片证据同形的替身：编号形状、工具名与来源类别都与执行器一致，
        # 装配层按显式选择读取它时得到的是一条 image 类别的事实证据。
        payload = json.dumps(
            {
                "images": [
                    {
                        "image_id": image_id,
                        "excerpt": "观察到标注记号位于两条线段上。",
                    }
                ]
            },
            ensure_ascii=False,
            separators=(",", ":"),
        )
        return ToolEvidence(
            evidence_id=evidence_id,
            tool_name="observe_image",
            sequence=1,
            payload_json=payload,
            payload_bytes=len(payload.encode("utf-8")),
            sources=(
                ToolSource(
                    kind="image",
                    identifier=image_id,
                    source_type="runtime_image",
                    version=None,
                ),
            ),
            excerpt="观察到标注记号位于两条线段上。",
            excerpt_complete=True,
            omitted_items=0,
        )

    harness.executor.read_evidence = reader  # type: ignore[method-assign]
    result = await _run(
        _loop(
            harness,
            has_image=True,
            vision_state="sufficient",
            request=_context_request(vision_state="sufficient"),
        )
    )
    assert isinstance(result, AgentLoopCandidateResult)
    assert seen == [("observe_image", {"image_ids": [image_id], "target": target}, "work")]
    # 观察一旦带证据编号：编号进入本段事实范围，可被候选引用；全文范围不自动扩大。
    assert result.evidence_ids == (evidence_id,)
    assert result.full_payload_evidence_ids == ()


# ---------------------------------------------------------------------------
# D3. 反馈摘录：真实确定性拒绝的固定文案 vs 显式标注的契约边界 None
# ---------------------------------------------------------------------------


async def test_real_rejection_fixed_excerpt_is_copied_verbatim() -> None:
    """真实确定性拒绝：执行器固定文案、完整性与省略条数逐项进入下一轮。"""
    harness = _harness(
        _scripted(
            _response(content=_json(_call_tool_payload(arguments=_INVALID_ARGUMENTS))),
            _response(content=_json(_candidate_payload(content="换成合法参数。"))),
        )
    )
    real = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_INVALID_ARGUMENTS),
        purpose="work",
    )
    # 真实执行器的确定性拒绝：摘录非空、内容就是固定文案、标记为完整。
    assert real.status == "error" and real.code == "tool_arguments_invalid"
    assert real.excerpt == _ARGUMENTS_INVALID_TEXT
    assert real.excerpt_complete is True and real.omitted_items == 0

    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    text = _joined_text(_solver_requests(harness)[1])
    assert _FEEDBACK_HEADER in text
    assert f"摘录：\n{_ARGUMENTS_INVALID_TEXT}" in text  # 逐字复制，未经加工
    assert "摘录完整性：完整" in text


async def test_plain_calculation_scope_reaches_the_real_next_solver_request() -> None:
    """纯计算摘录沿真实 executor→AgentLoop→SDK 消息路径保留范围条件。"""

    async def handler(requests, kwargs):
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        arguments=_calculate_arguments(
                            "Abs(x)",
                            operation="differentiate",
                            variable="x",
                            requested_domain="positive",
                        )
                    )
                )
            )
        text = _joined_text(requests[-1])
        assert "结果适用范围 nonzero" in text
        assert "请求范围 positive" in text
        assert "未核查声明" in text
        assert "本项仅计算，未核查声明" in text
        return _response(content=_json(_candidate_payload(content="仅在正半轴使用该结果。")))

    harness = _harness(_scripted(handler))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert len(_solver_requests(harness)) == 2


async def test_observation_without_excerpt_renders_the_fixed_boundary_text() -> None:
    """契约边界（显式标注的替身，不是真实执行器返回）：excerpt=None 按固定文案渲染。

    `ToolObservation.excerpt` 类型允许 None；真实执行器（含确定性拒绝）不会给出
    None 摘录，因此这里用明确标注的替身覆盖该边界：不得抛 TypeError、不得渲染
    成空串或 "None"，而必须用固定的"无摘录"文案。
    """
    harness = _harness(
        _scripted(
            _response(content=_json(_call_tool_payload())),
            _response(content=_json(_candidate_payload(content="按无摘录反馈继续。"))),
        )
    )
    # 编号取自真实登记的证据，只有"摘录"这一项按契约边界置空。
    seeded = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_calculate_arguments("2+2")),
        purpose="work",
    )
    assert seeded.evidence_id is not None

    async def stub(intent, *, purpose):
        # 契约边界替身：真实计算路径总会带非空摘录，None 只在此处出现。
        return _observation(
            status="ok",
            code=None,
            evidence_id=seeded.evidence_id,
            excerpt=None,
            excerpt_complete=False,
            omitted_items=3,
        )

    harness.executor.execute = stub  # type: ignore[method-assign]
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    text = _joined_text(_solver_requests(harness)[1])
    assert _FEEDBACK_HEADER in text
    assert "无摘录（工具未返回正文）" in text
    # 完整性与省略条数逐项照抄（不完整时固定形态带省略数）。
    assert "摘录完整性：不完整（省略 3 项）" in text
    # 边界值不得被渲染成空串或字面量 "None"。
    assert "摘录：\n\n" not in text
    assert "摘录：\nNone" not in text


# ---------------------------------------------------------------------------
# I. 升级接收：真实 SimpleWorkflow → UpgradeResult → from_upgrade
# ---------------------------------------------------------------------------

_SIMPLE_VERSIONS = CallVersionMetadata(
    config_version="run-config.1",
    prompt_version=SIMPLE_WORKFLOW_PROMPT_VERSION,
    schema_version=SIMPLE_WORKFLOW_SCHEMA_VERSION,
)
_UPGRADE_PAYLOAD = {"kind": "upgrade", "reason": "exploration_required"}
_MISMATCH_CHECK = {
    "operation": "simplify",
    "expression": "2*x + 1",
    "claimed_expression": "2*x + 2",
}
_DIAGNOSTIC_CANDIDATE_CONTENT = "化简结果：2*x + 2。"


def _math_simple_selection(*, mode: str = "auto") -> RouteSelection:
    decision = RouteDecision(
        kind="route",
        task_type="calculation",
        execution_complexity="routine",
        needs_exploration=False,
        risk_flags=[],
        suggested_path="simple_workflow",
        reason_codes=["routine_calculation"],
    )
    selection = route_from_classification(mode=mode, decision=decision)
    assert selection.path == "simple_workflow"
    return selection


def _simple_client(
    harness: _Harness, handlers
) -> tuple[RunRoleModelClient, dict[str, _FakeSdk]]:
    """简单路径客户端：同一执行器、同一台账，只有运行版本是简单路径的。"""
    snapshot = replace(harness.snapshot, _versions=_SIMPLE_VERSIONS)
    sdks, transports = _transports_for(snapshot, handlers)
    client = RunRoleModelClient(
        executor=harness.executor,
        run_id=harness.run_id,
        budget=harness.budget,
        snapshot=snapshot,
        transports=transports,
        backoff_seconds=0.0,
    )
    return client, sdks


def _simple_request(**overrides: object) -> RoleContextRequest:
    return _context_request(
        role="simple_generator",
        system_prompt=SIMPLE_WORKFLOW_SYSTEM_PROMPT,
        **overrides,  # type: ignore[arg-type]
    )


async def _upgrade_handoff(
    harness: _Harness, simple_handler, *, context: MainRuntimeContext | None = None
):
    simple_client, simple_sdks = _simple_client(
        harness, {"simple_generator": simple_handler}
    )
    workflow = SimpleWorkflow(
        mode="auto",
        selection=_math_simple_selection(mode="auto"),
        has_image=False,
        vision_state=None,
        context_request=_simple_request(context=context),
        run_id=harness.run_id,
        budget=harness.budget,
        executor=harness.executor,
        model_client=simple_client,
    )
    outcome = await workflow.run()
    assert isinstance(outcome, UpgradeResult)
    return outcome, simple_sdks


async def test_real_upgrade_handoff_enters_the_loop_on_the_same_ledger() -> None:
    async def simple_handler(requests, kwargs):
        return _response(content=_json(_UPGRADE_PAYLOAD))

    async def solver_handler(requests, kwargs):
        text = _joined_text(requests[-1])
        assert _QUESTION in text
        assert "先给一个具体可操作的解题提示" in text
        assert "【精简用户画像】" not in text
        return _response(content=_json(_candidate_payload(content="升级后重新组织解法。")))

    harness = _harness({"solver": solver_handler})
    outcome, simple_sdks = await _upgrade_handoff(
        harness,
        simple_handler,
        context=_runtime_context(profile=_learning_profile("hint_first")),
    )
    handoff = outcome.handoff
    assert handoff.budget is harness.budget
    assert handoff.executor is harness.executor
    assert handoff.skill_state_snapshot is not None
    assert handoff.skill_state_snapshot.path == "agent"
    assert len(simple_sdks["simple_generator"].requests) == 1
    marks_before = _marks(harness.budget)

    loop = _upgrade(handoff, client=harness.client, include_overview=True)
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    # 不重分类、不重算：分类角色零请求，执行器物理尝试零增量。
    assert harness.sdks["classifier"].requests == []
    assert harness.executor.stats().real_attempts == 0
    # 原调用记录原样保留并在其后追加，不重新计费、不改写。
    assert len(result.call_records) == len(handoff.call_records) + 1
    assert tuple(result.call_records[: len(handoff.call_records)]) == handoff.call_records
    # 同一台账：本层增量落在原预算对象上，不是新预算。
    marks_after = _marks(harness.budget)
    assert marks_after[5] == marks_before[5] + 1
    assert marks_after[0] == marks_before[0] + 1


async def test_upgrade_diagnostics_and_unchecked_candidate_reach_the_round_as_material() -> None:
    async def simple_handler(requests, kwargs):
        return _response(
            content=_json(
                {
                    "kind": "candidate",
                    "candidate": {
                        "content": _DIAGNOSTIC_CANDIDATE_CONTENT,
                        "calculation_checks": [_MISMATCH_CHECK],
                        "evidence_ids": [],
                    },
                    "risk_flags": [],
                }
            )
        )

    async def solver_handler(requests, kwargs):
        text = _joined_text(requests[-1])
        # 诊断与未通过候选走显式未通过资料通道，不冒充事实。
        assert "upgrade_calculation_diagnostics" in text
        assert "未通过" in text and "仅供诊断" in text
        assert "2*x + 1" in text
        assert "upgrade_unvalidated_candidate" in text
        assert "未核查" in text
        assert _DIAGNOSTIC_CANDIDATE_CONTENT in text
        return _response(
            content=_json(_candidate_payload(content="按诊断改走另一条方法。"))
        )

    harness = _harness({"solver": solver_handler})
    outcome, _ = await _upgrade_handoff(harness, simple_handler)
    assert outcome.reason_codes == ("calculation_mismatch",)
    handoff = outcome.handoff
    assert handoff.calculation is not None
    assert handoff.calculation.items[0].matched is False
    assert handoff.unvalidated_candidate is not None
    attempts_before = harness.executor.stats().real_attempts

    loop = _upgrade(handoff, client=harness.client, include_overview=True)
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    # 诊断不是证据：未通过候选与诊断不进本层证据集合。
    assert result.evidence_ids == ()
    assert result.full_payload_evidence_ids == ()
    assert harness.executor.stats().real_attempts == attempts_before


def test_upgrade_entry_rejects_missing_state_and_invalid_handoffs() -> None:
    def code_of(
        handoff: object, client: object, *, policy: object = _POLICY_UNSET
    ) -> str:
        return _error_code(
            lambda: _upgrade(
                handoff,
                client=client,
                policy=policy,
            )
        )

    # 无合法 agent 策略状态：简单路径状态缺失时不得凭空授予槽位。
    missing = _harness(wire_skill=False)
    assert (
        code_of(_handoff(missing, skill_snapshot=None), missing.client)
        == "agent_upgrade_state_missing"
    )

    # 手写交接形状：交接包必须是真实类型。
    wired = _harness()
    assert code_of("不是交接包", wired.client) == "agent_upgrade_handoff_invalid"

    # 身份不一致：交接包的运行编号／台账与客户端不属同一运行（两入口共用同一码）。
    other = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    assert (
        code_of(
            _handoff(other, skill_snapshot=wired.skill_state.snapshot()), wired.client
        )
        == "agent_run_identity_mismatch"
    )

    # 缺少题面来源：不得用调用方新上下文顶替原题。
    assert (
        code_of(
            _handoff(
                wired, skill_snapshot=wired.skill_state.snapshot(), question=""
            ),
            wired.client,
        )
        == "agent_upgrade_sources_missing"
    )

    # 显式 solver_policy：非 TokenBudgetPolicy（鸭子对象）与非主模式都拒绝。
    valid = _handoff(wired, skill_snapshot=wired.skill_state.snapshot())
    for bad_policy in (
        SimpleNamespace(mode="main"),  # 仅凭 mode 属性的鸭子对象
        replace(_policy(), mode="bypass"),
        "main",
        None,
    ):
        assert (
            code_of(valid, wired.client, policy=bad_policy) == "agent_policy_invalid"
        ), bad_policy
    # 对照：合法主模式策略 + 合法状态照常放行（构造成功，不产生任何请求）。
    assert isinstance(
        _upgrade(valid, client=wired.client, policy=_policy()), AgentLoop
    )


def test_upgrade_entry_checks_handoff_inner_fields_before_any_request() -> None:
    """交接包内部字段不因类型正确而被信任：逐个固定拒绝，零请求零计量。"""

    wired = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    skill_snapshot = wired.skill_state.snapshot()

    def code_of(handoff: object) -> str:
        return _error_code(lambda: _upgrade(handoff, client=wired.client))

    base_sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(),
    )
    base = _handoff(wired, skill_snapshot=skill_snapshot, sources=base_sources)

    # 普通字符串模式：非 str 或不在三模式内都在任何异步准备之前拒绝。
    for bad_mode in ("x", "", 1, None, True):
        assert (
            code_of(replace(base, mode=bad_mode)) == "agent_mode_invalid"
        ), bad_mode

    # 图片标记与视觉三态关系。
    bad_flag_sources = replace(base_sources, has_image=1)
    assert (
        code_of(replace(base, context_sources=bad_flag_sources))
        == "agent_image_flag_invalid"
    )
    image_without_state = replace(base_sources, has_image=True, vision_state=None)
    assert (
        code_of(replace(base, context_sources=image_without_state))
        == "vision_analysis_insufficient"
    )
    state_without_image = replace(base_sources, has_image=False, vision_state="sufficient")
    assert (
        code_of(replace(base, context_sources=state_without_image))
        == "vision_state_unexpected"
    )
    # 对照：有图且视觉状态可信照常放行（构造成功，不产生任何请求）。
    wired_image = replace(base_sources, has_image=True, vision_state="sufficient")
    assert isinstance(
        _upgrade(replace(base, context_sources=wired_image), client=wired.client),
        AgentLoop,
    )

    # 来源容器与必要引用：结构非法一律 agent_context_mismatch。
    stray_material = replace(base_sources, materials=("裸字符串",))
    assert (
        code_of(replace(base, context_sources=stray_material))
        == "agent_context_mismatch"
    )
    stray_ids = replace(base_sources, selected_evidence_ids=("ev-t10x-000001", 7))
    assert (
        code_of(replace(base, context_sources=stray_ids)) == "agent_context_mismatch"
    )
    stray_conditions = replace(base_sources, required_conditions=(1,))
    assert (
        code_of(replace(base, context_sources=stray_conditions))
        == "agent_context_mismatch"
    )
    bad_required = replace(base_sources, required_message_ids=(("编号", "版本"),))
    assert (
        code_of(replace(base, context_sources=bad_required))
        == "agent_context_mismatch"
    )
    foreign_snapshot = replace(
        base_sources,
        working_snapshot=WorkingStateSnapshot(
            run_id=uuid4(),
            facts=(),
            open_questions=(),
            method_adjustments=(),
            evidence_ids=(),
            rendered_text="",
            estimated_tokens=0,
            within_target=True,
        ),
    )
    assert (
        code_of(replace(base, context_sources=foreign_snapshot))
        == "agent_context_mismatch"
    )

    # 未通过候选标记不可篡改：candidate_marker 非 init 字段，按真实篡改路径改写。
    tampered_marker = _handoff(wired, skill_snapshot=skill_snapshot, sources=base_sources)
    object.__setattr__(tampered_marker, "candidate_marker", "passed")
    assert code_of(tampered_marker) == "agent_upgrade_handoff_invalid"

    assert _solver_requests(wired) == []
    assert _marks(wired.budget) == (0, 0, 0, 0, 0, 0, 0)


# ---------------------------------------------------------------------------
# I2. 升级接收：找回旧工作状态（构造期独立副本，恢复零模型零工具零求解轮）
# ---------------------------------------------------------------------------

_RESTORED_FACT = "旧事实：上一段已把 2+2 复算为 4。"


async def _snapshot_with_facts(
    harness: _Harness,
    *,
    facts: tuple[str, ...] = (_RESTORED_FACT,),
    questions: tuple[str, ...] = (),
    adjustments: tuple[str, ...] = (),
) -> WorkingStateSnapshot:
    """用公开接口造出真实工作快照：与升级前的简单路径同源。

    三者全空对应"升级前没有任何更新"（schema 本身不允许提交全空更新），
    此时直接读取初始快照，不调用 ``apply_update``。
    """
    state = RunWorkingState(
        run_id=harness.run_id, budget=harness.budget, executor=harness.executor
    )
    if facts or questions or adjustments:
        await state.apply_update(
            WorkingUpdate.model_validate(
                {
                    "facts": [{"fact": fact, "evidence_ids": []} for fact in facts],
                    "open_questions": list(questions),
                    "method_adjustments": list(adjustments),
                }
            )
        )
    return await state.snapshot()


async def test_upgrade_restores_the_previous_working_state_before_the_first_turn() -> None:
    """升级入口用公开 apply_update 找回非空旧状态，且恢复本身不增加任何计量。"""

    async def handler(requests, kwargs):
        text = _joined_text(requests[-1])
        assert _RESTORED_FACT in text
        return _response(content=_json(_candidate_payload(content="按旧状态续解。")))

    harness = _harness({"solver": handler})
    snapshot = await _snapshot_with_facts(harness)
    assert snapshot.facts[0].fact == _RESTORED_FACT
    sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(),
        working_snapshot=snapshot,
    )
    handoff = _handoff(
        harness, skill_snapshot=harness.skill_state.snapshot(), sources=sources
    )
    marks_before = _marks(harness.budget)
    loop = _upgrade(handoff, client=harness.client)
    result = await _run(loop)

    assert isinstance(result, AgentLoopCandidateResult)
    marks_after = _marks(harness.budget)
    # 恢复只增一条：恰好一次物理请求、一次求解轮，工具与核查轮零消耗。
    assert marks_after[0] == marks_before[0] + 1
    assert marks_after[5] == marks_before[5] + 1
    assert marks_after[4] == marks_before[4]
    assert marks_after[6] == marks_before[6]
    assert len(_solver_requests(harness)) == 1
    assert harness.executor.stats().real_attempts == 0
    # 找回的状态是本层真实发布的状态，不只是进了消息文本。
    assert tuple(fact.fact for fact in result.working_snapshot.facts) == (
        _RESTORED_FACT,
    )


async def test_upgrade_restore_copy_is_not_polluted_by_later_tampering() -> None:
    """构造期重建的独立副本：运行前与等待期间篡改原件都不改变本层读取点。"""
    entered = asyncio.Event()
    release = asyncio.Event()

    async def handler(requests, kwargs):
        entered.set()
        await release.wait()
        return _response(content=_json(_candidate_payload(content="等待期间原件被改。")))

    harness = _harness({"solver": handler})
    snapshot = await _snapshot_with_facts(harness, questions=("旧问题：还需确认单位。",))
    sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(),
        working_snapshot=snapshot,
    )
    handoff = _handoff(
        harness, skill_snapshot=harness.skill_state.snapshot(), sources=sources
    )
    loop = _upgrade(handoff, client=harness.client)
    # 构造之后、运行之前：篡改原快照对象（冻结数据类只能按真实篡改路径改写）。
    object.__setattr__(snapshot, "open_questions", ("篡改的问题：不应进入本层。",))
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    # 等待期间再改一次：此时本轮消息已装配，下一轮读取点仍不得受影响。
    object.__setattr__(snapshot, "open_questions", ("再次篡改的问题。",))
    release.set()
    result = await task

    assert isinstance(result, AgentLoopCandidateResult)
    text = _joined_text(_solver_requests(harness)[0])
    assert _RESTORED_FACT in text
    assert "旧问题：还需确认单位。" in text
    assert "篡改的问题" not in text
    assert result.working_snapshot.open_questions == ("旧问题：还需确认单位。",)


async def test_empty_previous_state_submits_no_update_and_non_empty_submits_exactly_one(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """等价空快照 = 零更新；非空快照恰好一次更新（两入口同一口径）。

    更新次数按真实调用点统计：空快照既不提交空更新（schema 也不允许全空），
    也不静默丢弃原状态——非空时必定经公开 ``apply_update`` 找回。
    """
    recorded: list[object] = []

    def _spy_apply(loop: AgentLoop) -> None:
        original = loop._state.apply_update  # type: ignore[attr-defined]

        async def spy(update: object) -> object:
            recorded.append(update)
            return await original(update)  # type: ignore[arg-type]

        monkeypatch.setattr(loop._state, "apply_update", spy)  # type: ignore[attr-defined]

    empty = await _snapshot_with_facts(harness := _harness(), facts=())
    assert empty.facts == () and empty.open_questions == ()
    empty_loop = _loop(harness, request=_context_request(working_snapshot=empty))
    _spy_apply(empty_loop)
    result = await _run(empty_loop)
    assert isinstance(result, AgentLoopCandidateResult)
    assert recorded == []
    assert result.working_snapshot.facts == ()

    non_empty = await _snapshot_with_facts(harness)
    filled_loop = _loop(harness, request=_context_request(working_snapshot=non_empty))
    _spy_apply(filled_loop)
    filled = await _run(filled_loop)
    assert isinstance(filled, AgentLoopCandidateResult)
    assert len(recorded) == 1
    assert tuple(fact.fact for fact in filled.working_snapshot.facts) == (
        _RESTORED_FACT,
    )


def test_route_entry_rejects_foreign_or_malformed_working_snapshot() -> None:
    """选路入口构造期核对快照类型与运行编号：非法一律受控拒绝，不静默丢弃。"""

    def code_of(snapshot: object) -> str:
        return _error_code(
            lambda: _loop(
                harness, request=_context_request(working_snapshot=snapshot)  # type: ignore[arg-type]
            )
        )

    harness = _harness()
    foreign = WorkingStateSnapshot(
        run_id=uuid4(),
        facts=(WorkingFactSnapshot(fact="别的运行的事实。", evidence_ids=()),),
        open_questions=(),
        method_adjustments=(),
        evidence_ids=(),
        rendered_text="",
        estimated_tokens=0,
        within_target=True,
    )
    assert code_of(foreign) == "agent_context_mismatch"
    assert code_of("不是快照") == "agent_context_mismatch"
    assert code_of(SimpleNamespace(run_id=harness.run_id)) == "agent_context_mismatch"


def test_upgrade_entry_rejects_conflicting_previous_snapshots() -> None:
    """两处升级快照冲突（内容不同源）：构造期受控拒绝，不默默取其一。"""
    harness = _harness()
    sources_snapshot = WorkingStateSnapshot(
        run_id=harness.run_id,
        facts=(WorkingFactSnapshot(fact="来源快照的事实。", evidence_ids=()),),
        open_questions=(),
        method_adjustments=(),
        evidence_ids=(),
        rendered_text="",
        estimated_tokens=0,
        within_target=True,
    )
    other_snapshot = WorkingStateSnapshot(
        run_id=harness.run_id,
        facts=(WorkingFactSnapshot(fact="顶层快照的另一事实。", evidence_ids=()),),
        open_questions=(),
        method_adjustments=(),
        evidence_ids=(),
        rendered_text="",
        estimated_tokens=0,
        within_target=True,
    )
    sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(),
        working_snapshot=sources_snapshot,
    )
    conflicting = _handoff(
        harness,
        skill_snapshot=harness.skill_state.snapshot(),
        sources=sources,
        working_snapshot=other_snapshot,
    )
    assert _error_code(lambda: _upgrade(conflicting, client=harness.client)) == (
        "agent_context_mismatch"
    )
    # 对照：两处同源（同一对象）照常放行。
    agreeing = _handoff(
        harness,
        skill_snapshot=harness.skill_state.snapshot(),
        sources=sources,
        working_snapshot=sources_snapshot,
    )
    assert isinstance(_upgrade(agreeing, client=harness.client), AgentLoop)
    assert _solver_requests(harness) == []


# ---------------------------------------------------------------------------
# J. 预算：每行动一轮、恢复只增物理请求、上限用原台账
# ---------------------------------------------------------------------------

_LIMITS_TWO_TURNS = RunBudgetLimits(
    max_solver_turns=2,
    max_model_requests=18,
    max_tool_calls=20,
    max_verification_turns=3,
    max_total_tokens=120_000,
)


async def test_each_action_consumes_exactly_one_solver_turn_and_one_physical_request() -> None:
    async def handler(requests, kwargs):
        index = len(requests)
        if index == 1:
            return _response(
                content=_json(_call_tool_payload(arguments=_calculate_arguments("2+2")))
            )
        if index == 2:
            return _response(
                content=_json(
                    _update_state_payload(
                        facts=({"fact": "已复算 2+2。", "evidence_ids": []},)
                    )
                )
            )
        return _response(content=_json(_candidate_payload(content="三个行动各自一轮。")))

    harness = _harness(_scripted(handler))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    snapshot = result.budget_snapshot
    assert snapshot.solver_turns_started == 3
    assert snapshot.model_requests_started == 3
    assert snapshot.tool_calls_started == 1
    assert len(_solver_requests(harness)) == 3


async def test_format_repair_adds_physical_requests_without_extra_solver_turn() -> None:
    harness = _harness(
        _scripted(
            _response(content="这不是 JSON 对象"),
            _response(content=_json(_candidate_payload(content="修复格式后提交。"))),
        )
    )
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    snapshot = result.budget_snapshot
    assert snapshot.solver_turns_started == 1
    # 物理尝试按次计量：决策轮次不因格式修复增加。
    assert len(_solver_requests(harness)) == 2
    assert snapshot.model_requests_started == len(_solver_requests(harness))
    assert result.check_strength == "not_checked"


async def test_solver_turn_limit_is_enforced_on_the_original_ledger() -> None:
    """反证②基线：上限命中时真实请求数与原台账都必须停在两轮，随后才看错误码。"""

    async def handler(requests, kwargs):
        index = len(requests)
        if index <= 2:
            return _response(
                content=_json(
                    _call_tool_payload(arguments=_calculate_arguments(f"{index}+1"))
                )
            )
        return _response(content=_json(_candidate_payload(content="第三轮候选。")))

    harness = _harness(
        _scripted(handler), budget=_budget(limits=_LIMITS_TWO_TURNS)
    )
    try:
        outcome: object = await _run(_loop(harness))
    except BaseException as error:  # noqa: BLE001 - 反证顺序：先落袋结果/异常
        outcome = error
    # ① 先看真实计数：确实只发出两次物理请求，原台账也只记两轮。
    # （顺序冻结：摘掉循环内的求解轮计数调用会在这里因多一次请求／漏计轮先转红，
    #  `with pytest.raises` 则会在 DID NOT RAISE 处先失败，看不到计数。）
    assert len(_solver_requests(harness)) == 2
    assert harness.budget.snapshot().solver_turns_started == 2
    # ② 计数成立后才看结果与错误码。
    assert isinstance(outcome, RunBudgetError), outcome
    assert outcome.code == "solver_turn_limit_reached"


async def test_last_legal_round_still_returns_the_candidate() -> None:
    async def handler(requests, kwargs):
        index = len(requests)
        if index == 1:
            return _response(
                content=_json(_call_tool_payload(arguments=_calculate_arguments("2+2")))
            )
        return _response(content=_json(_candidate_payload(content="最后合法轮提交。")))

    harness = _harness(
        _scripted(handler), budget=_budget(limits=_LIMITS_TWO_TURNS)
    )
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert result.budget_snapshot.solver_turns_started == 2
    assert result.candidate.content == "最后合法轮提交。"


async def test_last_legal_round_returns_the_candidate_without_reading_the_ledger() -> None:
    """合法最后一轮对照（补丁不变式）：只看决策与候选，不读轮次台账数值。

    摘掉循环内的求解轮计数调用只应影响"超限拦截"，不应影响合法最后一轮的行为：
    本对照因此不读任何台账数值，作为反证②的绿侧对照。
    """

    async def handler(requests, kwargs):
        index = len(requests)
        if index == 1:
            return _response(
                content=_json(_call_tool_payload(arguments=_calculate_arguments("2+2")))
            )
        return _response(content=_json(_candidate_payload(content="最后一轮仍然提交。")))

    harness = _harness(
        _scripted(handler), budget=_budget(limits=_LIMITS_TWO_TURNS)
    )
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert result.candidate.content == "最后一轮仍然提交。"
    assert result.kind == "candidate_pending_check"
    # 两轮都用完：一轮调用工具、一轮提交候选，且没有第三次请求。
    assert len(_solver_requests(harness)) == 2
    assert harness.executor.stats().real_attempts == 1


async def test_upgrade_residual_budget_is_the_same_ledger_and_refuses_overdraft() -> None:
    async def simple_handler(requests, kwargs):
        return _response(content=_json(_UPGRADE_PAYLOAD))

    async def solver_handler(requests, kwargs):
        return _response(
            content=_json(_call_tool_payload(arguments=_calculate_arguments("2+2")))
        )

    budget = _budget(
        limits=RunBudgetLimits(
            max_solver_turns=2,  # 短路径已用掉一轮：升级后只剩一轮
            max_model_requests=3,  # 扣掉核查保护的一格，普通工作恰余两格
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        )
    )
    harness = _harness({"solver": solver_handler}, budget=budget)
    outcome, _ = await _upgrade_handoff(harness, simple_handler)
    handoff = outcome.handoff
    assert handoff.budget is budget
    marks_before = _marks(budget)
    assert marks_before[0] == 1  # 短路径已消费一次物理模型请求
    assert marks_before[5] == 1  # 短路径已消费一轮解题

    loop = _upgrade(handoff, client=harness.client, include_overview=True)
    with pytest.raises(RunBudgetError) as info:
        await _run(loop)
    marks_after = _marks(budget)
    # 余额继续记在同一台账上：放行一次物理请求与一次解题轮次，随后按原上限拒绝；
    # 若升级换了新台账，这里会多出整整一轮（或直接跑完），而不是恰好一次。
    assert marks_after[0] == marks_before[0] + 1
    assert marks_after[5] == marks_before[5] + 1
    assert len(_solver_requests(harness)) == 1
    assert info.value.code in BUDGET_ERROR_CODES


# ---------------------------------------------------------------------------
# K. 终态、取消与迟到结果
# ---------------------------------------------------------------------------


async def test_cancellation_during_model_wait_closes_budget_and_propagates() -> None:
    entered = asyncio.Event()

    async def handler(requests, kwargs):
        entered.set()
        await asyncio.Event().wait()
        raise AssertionError("阻塞请求不应返回")

    harness = _harness(_scripted(handler))
    loop = _loop(harness)
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    snapshot = harness.budget.snapshot()
    assert snapshot.is_closed is True
    assert snapshot.closed_reason == "closed"
    assert len(_solver_requests(harness)) == 1


async def test_cancellation_during_tool_wait_closes_budget_and_propagates() -> None:
    entered = asyncio.Event()

    async def blocking_execute(intent, *, purpose):
        entered.set()
        await asyncio.Event().wait()
        raise AssertionError("阻塞工具不应返回")

    harness = _harness(_scripted(_response(content=_json(_call_tool_payload()))))
    harness.executor.execute = blocking_execute  # type: ignore[method-assign]
    loop = _loop(harness)
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    snapshot = harness.budget.snapshot()
    assert snapshot.is_closed is True
    assert len(_solver_requests(harness)) == 1


async def test_late_action_after_budget_close_is_not_forwarded() -> None:
    entered = asyncio.Event()
    release = asyncio.Event()

    async def handler(requests, kwargs):
        entered.set()
        await release.wait()
        return _response(content=_json(_call_tool_payload()))

    harness = _harness(_scripted(handler))
    calls = _counting_execute(harness)
    loop = _loop(harness)
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    # 受控替身迟到返回合法行动之前，台账已被关闭。
    harness.budget.close()
    release.set()
    with pytest.raises(RunBudgetError) as info:
        await task
    assert info.value.code == "budget_closed"
    assert calls == []  # 不转发工具
    assert len(_solver_requests(harness)) == 1


async def test_terminal_state_after_tool_execution_stops_before_the_next_round() -> None:
    async def stub(intent, *, purpose):
        harness.budget.close()
        return _observation(
            status="ok",
            code=None,
            evidence_id="ev-终态-0001",
            excerpt="工具已返回，但台账在下一轮装配前已关闭。",
            excerpt_complete=True,
        )

    harness = _harness(_scripted(_response(content=_json(_call_tool_payload()))))
    harness.executor.execute = stub  # type: ignore[method-assign]
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "budget_closed"
    assert len(_solver_requests(harness)) == 1


async def test_deadline_reached_between_rounds_terminates_before_next_action() -> None:
    clock = _Clock()

    async def handler(requests, kwargs):
        clock.value = 99.0  # 第 1 轮返回时原期限已过
        return _response(content=_json(_call_tool_payload()))

    harness = _harness(
        _scripted(handler), budget=_budget(clock=clock, deadline=5.0)
    )
    calls = _counting_execute(harness)
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "deadline_reached"
    assert calls == []
    assert len(_solver_requests(harness)) == 1


async def test_aclose_during_model_wait_rejects_the_late_action() -> None:
    """模型等待期间关闭本层：迟到行动不得转发，也不得再发出任何请求。"""
    entered = asyncio.Event()
    release = asyncio.Event()

    async def handler(requests, kwargs):
        entered.set()
        await release.wait()
        return _response(
            content=_json(_call_tool_payload(arguments=_calculate_arguments("2+2")))
        )

    harness = _harness(_scripted(handler))
    calls = _counting_execute(harness)
    loop = _loop(harness)
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    await loop.aclose()
    release.set()
    with pytest.raises(AgentLoopError) as info:
        await task
    assert info.value.code == "agent_loop_closed"
    assert calls == []  # 迟到行动零转发
    assert len(_solver_requests(harness)) == 1  # 也不再有后续请求


async def test_aclose_during_tool_wait_stops_before_the_next_round() -> None:
    """工具等待期间关闭本层：工具结果不进入下一轮，不返回任何结果。"""
    entered = asyncio.Event()
    release = asyncio.Event()

    async def slow_execute(intent, *, purpose):
        entered.set()
        await release.wait()
        return _observation(
            status="ok",
            code=None,
            evidence_id="ev-t10late-000001",
            excerpt="工具迟到返回。",
            excerpt_complete=True,
        )

    harness = _harness(_scripted(_response(content=_json(_call_tool_payload()))))
    harness.executor.execute = slow_execute  # type: ignore[method-assign]
    loop = _loop(harness)
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    await loop.aclose()
    release.set()
    with pytest.raises(AgentLoopError) as info:
        await task
    assert info.value.code == "agent_loop_closed"
    assert len(_solver_requests(harness)) == 1


async def test_aclose_before_run_is_rejected_before_any_request() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    loop = _loop(harness)
    await loop.aclose()
    with pytest.raises(AgentLoopError) as info:
        await _run(loop)
    assert info.value.code == "agent_loop_closed"
    assert _solver_requests(harness) == []
    assert _marks(harness.budget) == (0, 0, 0, 0, 0, 0, 0)


_DEADLINE_SECONDS = 0.25


def _live_budget(
    harness_limits: RunBudgetLimits | None = None,
    *,
    seconds: float = _DEADLINE_SECONDS,
) -> RunBudget:
    """真实时钟的短期限台账：足以通过入场终态复核，但不允许长等待。

    ``seconds`` 供"真实依赖准备耗时可观"的用例放宽期限：等待本身仍是无限的屏障，
    因此放宽只影响准备余量，不影响"本层期限先到"这一判定。
    """
    return RunBudget(
        deadline=time.monotonic() + seconds,
        limits=harness_limits
        or RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        verification_reserve=VerificationReserve(),
        monotonic_clock=time.monotonic,
    )


async def test_local_deadline_during_each_wait_reports_deadline_reached_only(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """装配／技能快照／证据读取三种等待：本层计时到期按 deadline_reached 报告。

    关键判据：内部期限取消**不得**被当成外部取消去关闭台账——三种等待结束后
    预算都必须仍是"未关闭但已到期"，且零模型请求、零工具、零求解轮。
    另用"睡醒后标记"钉死是本层期限（0.25 秒）取消了等待，而不是等 1 秒睡完
    之后靠错误路径终态检查改判：睡醒标记一旦出现即为反证红灯。
    """
    cases: list[str] = []
    waited: list[str] = []
    after_sleep: list[str] = []

    # ① 装配等待：真实装配函数换成超时占位（同签名、同调用位置）。
    budget = _live_budget()
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))), budget=budget
    )

    async def slow_build(*, request: object, executor: object) -> object:
        waited.append("assembly")
        await asyncio.sleep(1.0)
        after_sleep.append("assembly")
        raise AssertionError("本层期限应先到")

    monkeypatch.setattr("agent.dual_path.agent_loop.build_role_context", slow_build)
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "deadline_reached"
    snapshot = budget.snapshot()
    assert snapshot.is_closed is False and snapshot.closed_reason is None
    cases.append("assembly")
    monkeypatch.undo()

    # ② 技能快照等待。
    budget = _live_budget()
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))), budget=budget
    )

    async def slow_skills() -> object:
        waited.append("skill_snapshot")
        await asyncio.sleep(1.0)
        after_sleep.append("skill_snapshot")
        raise AssertionError("本层期限应先到")

    harness.executor.snapshot_loaded_skills = slow_skills  # type: ignore[method-assign]
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "deadline_reached"
    assert budget.snapshot().is_closed is False
    cases.append("skill_snapshot")

    # ③ 证据读取等待（入口核验阶段）。
    budget = _live_budget()
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))), budget=budget
    )
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_calculate_arguments("2+2")),
        purpose="work",
    )
    real_id = observation.evidence_id
    assert real_id is not None

    async def slow_read(evidence_id: str) -> object:
        waited.append("evidence_read")
        await asyncio.sleep(1.0)
        after_sleep.append("evidence_read")
        raise AssertionError("本层期限应先到")

    harness.executor.read_evidence = slow_read  # type: ignore[method-assign]
    loop = _loop(harness, request=_context_request(selected_evidence_ids=(real_id,)))
    with pytest.raises(RunBudgetError) as info:
        await _run(loop)
    assert info.value.code == "deadline_reached"
    assert budget.snapshot().is_closed is False
    cases.append("evidence_read")

    # 三种等待都真实进入过：期限是在等待中触发，不是入场即到期。
    assert cases == ["assembly", "skill_snapshot", "evidence_read"]
    assert waited == cases
    # 睡醒标记必须为空：等待被本层期限取消，而不是睡满 1 秒后靠错误路径改判。
    assert after_sleep == []


async def test_dependency_timeout_is_not_mistaken_for_the_local_deadline() -> None:
    """依赖自己提前抛出的 TimeoutError：原样传播，不改判成本层到达期限。"""

    async def raising_skills() -> object:
        raise TimeoutError("依赖自己的超时，不属于本层期限")

    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    harness.executor.snapshot_loaded_skills = raising_skills  # type: ignore[method-assign]
    loop = _loop(harness)
    with pytest.raises(TimeoutError):
        await _run(loop)
    # 台账未被误关：本层认定这既不是到达期限，也不是取消。
    snapshot = harness.budget.snapshot()
    assert snapshot.is_closed is False
    assert _solver_requests(harness) == []


async def test_terminal_state_reported_when_a_dependency_raises_after_close() -> None:
    """依赖报错路径先复核终态：预算已关闭时按 budget_closed 报告，不外抛原始错误。"""

    async def closing_skills() -> object:
        harness.budget.close()
        raise ValueError("依赖在台账关闭后报错")

    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    harness.executor.snapshot_loaded_skills = closing_skills  # type: ignore[method-assign]
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "budget_closed"
    assert _solver_requests(harness) == []


class _BlockingVerifier:
    """依赖等待屏障：确定性验证器挂起在无限等待上，直到被取消为止。

    被取消之后才醒来一律记入 ``late``：该标记出现即说明等待没有真正收口，
    属于"迟到发布"的反证红灯（不是靠断言宽松蒙过）。
    """

    def __init__(self, entered: asyncio.Event, late: list[str]) -> None:
        self._entered = entered
        self._late = late

    async def verify(self, *, task: object, claimed_expression: str) -> object:
        self._entered.set()
        await asyncio.Event().wait()
        self._late.append("verify")
        raise AssertionError("依赖等待不应自行结束")


async def _stubborn_wait(
    *,
    entered: asyncio.Event,
    release: asyncio.Event,
    cancelled: asyncio.Event,
    resumed: list[str],
    give_up_after: float,
    step: float,
) -> None:
    """吞掉取消、继续等屏障：只由屏障释放结束，``give_up_after`` 是测试世界的兜底。

    真实依赖被取消后并不保证立刻退出；兜底期限只为让"依赖永不退出"这一极端反证也有界
    收尾（否则无界等待会把整轮测试挂死，反而看不到判定）。``resumed`` 记录恢复方式：
    ``"released"`` 表示屏障释放后才恢复（迟到结果，只应被回收），``"giveup"`` 表示运行
    一直等到依赖自行放弃——无界等待的红灯形态；``cancelled`` 置位即说明"期限已触发、
    取消已到达该依赖"。
    """
    entered.set()
    waiter = asyncio.ensure_future(release.wait())
    elapsed = 0.0
    try:
        while not release.is_set():
            if elapsed >= give_up_after:
                resumed.append("giveup")
                raise RuntimeError("依赖在屏障释放前自行放弃等待")
            try:
                await asyncio.wait({waiter}, timeout=step)
            except asyncio.CancelledError:
                # 真实依赖可以吞掉取消：收口只能靠有界等待，不能无限等它退出。
                cancelled.set()
            elapsed += step
    finally:
        waiter.cancel()
    resumed.append("released")


def _stubborn_dependency(
    entered: asyncio.Event,
    release: asyncio.Event,
    resumed: list[str],
    cancelled: asyncio.Event,
    *,
    give_up_after: float = 4.0,
    step: float = 0.05,
):
    """真实依赖等待点上的屏障替身：捕获取消后继续等，直到屏障释放或到达兜底期限。"""

    async def dependency() -> object:
        await _stubborn_wait(
            entered=entered,
            release=release,
            cancelled=cancelled,
            resumed=resumed,
            give_up_after=give_up_after,
            step=step,
        )
        return None

    return dependency


class _StubbornVerifier:
    """吞掉取消、继续等屏障的确定性验证器：用于暴露取消收口的等待是否真正有界。"""

    def __init__(
        self,
        entered: asyncio.Event,
        release: asyncio.Event,
        resumed: list[str],
        cancelled: asyncio.Event,
        *,
        give_up_after: float = 4.0,
        step: float = 0.05,
    ) -> None:
        self._entered = entered
        self._release = release
        self._resumed = resumed
        self._cancelled = cancelled
        self._give_up_after = give_up_after
        self._step = step

    async def verify(self, *, task: object, claimed_expression: str) -> object:
        await _stubborn_wait(
            entered=self._entered,
            release=self._release,
            cancelled=self._cancelled,
            resumed=self._resumed,
            give_up_after=self._give_up_after,
            step=self._step,
        )
        raise RuntimeError("迟到验证结果不应进入任何行动")


async def test_local_deadline_during_a_real_tool_execution_reports_deadline_reached() -> None:
    """真实执行器 + 仅在依赖等待处设屏障：本层期限先到按 deadline_reached 报告。

    真实的工具执行（锁、参数复核、预留与确认、适配）全部不替换，只在确定性
    验证器处设屏障。本层计时先到时取消该等待并等它收口后按到期报告：执行器把
    这次取消当成外部取消去收口同一预算，也不得把归因改成 budget_closed；屏障
    不得在取消之后恢复（无迟到发布），预留不得滞留，执行锁必须回到空闲。
    """
    entered = asyncio.Event()
    late: list[str] = []
    rounds: list[int] = []

    async def handler(requests, kwargs):
        rounds.append(len(requests))
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        arguments=_calculate_arguments("2+2", claimed_expression="4")
                    )
                )
            )
        return _response(content=_json(_candidate_payload(content="屏障不应走到这里。")))

    budget = _live_budget()
    harness = _harness(
        _scripted(handler), budget=budget, verifier=_BlockingVerifier(entered, late)
    )
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "deadline_reached"
    # 真实执行路径确实走到屏障，且屏障没有在取消之后恢复。
    assert entered.is_set()
    assert late == []
    assert rounds == [1]
    assert len(_solver_requests(harness)) == 1
    stats = harness.executor.stats()
    assert stats.real_attempts == 1  # 只尝试一次：不重跑，也不迟到登记
    snapshot = budget.snapshot()
    # 唯一那条模型请求已结算：没有在途 token，也没有滞留的模型／工具预留。
    assert snapshot.model_requests_started == 1
    assert snapshot.in_flight_tokens == 0
    assert snapshot.tool_calls_started == 1
    assert snapshot.tool_calls_reserved == 0
    assert snapshot.model_requests_reserved == 0
    assert harness.executor._lock.locked() is False


async def test_local_deadline_during_a_real_working_state_update_reports_deadline_reached() -> None:
    """真实工作状态层 + 仅在依赖等待处设屏障：本层期限先到按 deadline_reached 报告。

    恢复旧工作状态走真实 ``apply_update``，事实引用经真实执行器逐条读回：屏障来自
    另一条真实执行正在持有的执行锁（不替换 ``execute``／``apply_update``）。本层
    计时先到时取消这次读取等待并等它收口后按到期报告：工作状态层把这次取消当成
    外部取消去收口同一预算，也不得把归因改成 budget_closed；持有锁的那条执行同样
    必须收口，执行锁回到空闲（无迟到发布、无遗留持锁）。
    """

    entered = asyncio.Event()
    late: list[str] = []
    budget = _live_budget(seconds=1.0)  # 真实准备耗时可观：等待屏障本身仍是无限的
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        budget=budget,
        verifier=_BlockingVerifier(entered, late),
    )
    # ① 真实证据：不带声称值的真实 calculate（验证器不参与），登记真实编号。
    observation = await harness.executor.execute(
        ToolCallIntent(tool_name="calculate", arguments=_calculate_arguments("2+2")),
        purpose="work",
    )
    real_id = observation.evidence_id
    assert real_id is not None

    # ② 真实工作状态：事实引用真实编号（恢复时由真实执行器逐条读回）。
    state = RunWorkingState(
        run_id=harness.run_id, budget=harness.budget, executor=harness.executor
    )
    await state.apply_update(
        WorkingUpdate.model_validate(
            {
                "facts": [{"fact": _RESTORED_FACT, "evidence_ids": [real_id]}],
                "open_questions": [],
                "method_adjustments": [],
            }
        )
    )
    snapshot = await state.snapshot()
    assert snapshot.facts[0].evidence_ids == (real_id,)

    # ③ 屏障：另一条真实执行在先，持锁等待确定性验证器。
    holder = asyncio.create_task(
        harness.executor.execute(
            ToolCallIntent(
                tool_name="calculate",
                arguments=_calculate_arguments("3+3", claimed_expression="6"),
            ),
            purpose="work",
        )
    )
    await asyncio.wait_for(entered.wait(), timeout=5.0)

    # ④ 升级入口恢复旧状态：真实 apply_update 在真实读取等待上被本层期限取消。
    sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(),
        working_snapshot=snapshot,
    )
    handoff = _handoff(
        harness, skill_snapshot=harness.skill_state.snapshot(), sources=sources
    )
    loop = _upgrade(handoff, client=harness.client)
    with pytest.raises(RunBudgetError) as info:
        await _run(loop)
    assert info.value.code == "deadline_reached"
    # 期限在准备阶段先到：零模型请求，屏障未在取消之后恢复。
    assert _solver_requests(harness) == []
    assert late == []
    snapshot_after = budget.snapshot()
    assert snapshot_after.model_requests_started == 0
    assert snapshot_after.tool_calls_reserved == 0
    assert snapshot_after.model_requests_reserved == 0
    # 屏障那条真实执行也收口：执行锁回到空闲，不得遗留持锁的在途执行。
    holder.cancel()
    await asyncio.gather(holder, return_exceptions=True)
    assert harness.executor._lock.locked() is False


async def test_external_cancellation_during_a_real_tool_execution_closes_budget_and_propagates() -> None:
    """真实执行器 + 依赖等待屏障：外部取消仍关闭同一预算并按原样传播。"""
    entered = asyncio.Event()
    late: list[str] = []

    async def handler(requests, kwargs):
        return _response(
            content=_json(
                _call_tool_payload(
                    arguments=_calculate_arguments("2+2", claimed_expression="4")
                )
            )
        )

    harness = _harness(
        _scripted(handler), verifier=_BlockingVerifier(entered, late)
    )
    loop = _loop(harness)
    task = asyncio.create_task(loop.run())
    await asyncio.wait_for(entered.wait(), timeout=5.0)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    snapshot = harness.budget.snapshot()
    assert snapshot.is_closed is True
    assert snapshot.closed_reason == "closed"
    assert late == []
    assert snapshot.tool_calls_reserved == 0
    assert snapshot.model_requests_reserved == 0
    assert len(_solver_requests(harness)) == 1
    assert harness.executor._lock.locked() is False


async def test_bare_timeout_error_branch_rechecks_terminal_state() -> None:
    """裸 TimeoutError 分支也先复核终态：正常时原样传播，预算已关闭按终态报告。"""
    raised = TimeoutError("依赖自己的超时，不属于本层期限")

    async def raising_skills() -> object:
        raise raised

    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    harness.executor.snapshot_loaded_skills = raising_skills  # type: ignore[method-assign]
    with pytest.raises(TimeoutError) as info:
        await _run(_loop(harness))
    # 正常对照：同一个异常对象原样传播，台账不被误判，也不产生任何请求。
    assert info.value is raised
    assert harness.budget.snapshot().is_closed is False
    assert _solver_requests(harness) == []

    # 终态用例：依赖先关闭同一预算再抛出裸 TimeoutError，按冻结优先级报告。
    async def closing_skills() -> object:
        harness.budget.close()
        raise TimeoutError("依赖在台账关闭后抛出裸超时")

    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    harness.executor.snapshot_loaded_skills = closing_skills  # type: ignore[method-assign]
    with pytest.raises(RunBudgetError) as info:
        await _run(_loop(harness))
    assert info.value.code == "budget_closed"
    assert _solver_requests(harness) == []


async def test_stubborn_dependency_is_settled_within_the_bounded_cancel_window() -> None:
    """取消收口有界：依赖吞掉取消继续阻塞时，运行仍受控结束且迟到结果不进入行动。

    屏障处的依赖是真实工具执行（真实预留与确认、真实适配）；它捕获取消后继续等待，
    本层的收口等待到达固定上限即结束并按 ``deadline_reached`` 报告，**绝不再次无界
    等待**：屏障未释放时判定就已作出（``resumed`` 为空即"没有等到依赖自行放弃"）。
    仍未退出的依赖任务被在册保留（归属明确），其迟到恢复只被回收：不再产生任何模型
    请求、行动或结果。释放屏障与回收任务由本用例的 finally 负责。
    """
    entered = asyncio.Event()
    release = asyncio.Event()
    cancelled = asyncio.Event()
    resumed: list[str] = []
    rounds: list[int] = []

    async def handler(requests, kwargs):
        rounds.append(len(requests))
        if len(requests) == 1:
            return _response(
                content=_json(
                    _call_tool_payload(
                        arguments=_calculate_arguments("2+2", claimed_expression="4")
                    )
                )
            )
        return _response(content=_json(_candidate_payload(content="不应走到这里。")))

    harness = _harness(
        _scripted(handler),
        budget=_live_budget(),
        verifier=_StubbornVerifier(entered, release, resumed, cancelled),
    )
    loop = _loop(harness)
    try:
        with pytest.raises(RunBudgetError) as info:
            # 上限远大于收口上限、也大于替身的兜底期限：无界等待会在这里以
            # ``resumed == ["giveup"]`` 转红，而不是被外层超时掩盖。
            await _run(loop, timeout=8.0)
        # 屏障未释放：依赖仍未退出，但运行已按期限受控结束。
        assert info.value.code == "deadline_reached"
        assert entered.is_set() and cancelled.is_set()
        assert resumed == []
        assert rounds == [1] and len(_solver_requests(harness)) == 1
        # 归属明确：未退出的依赖任务被本层在册保留，不是被丢弃。
        assert len(loop._owned_tasks) == 1
    finally:
        release.set()
        owned = tuple(getattr(loop, "_owned_tasks", ()))
        if owned:
            await asyncio.gather(*owned, return_exceptions=True)
    for _ in range(3):
        await asyncio.sleep(0)
    # 释放屏障后依赖确实恢复，但只被回收：没有新请求、新轮次或新结果。
    assert resumed == ["released"]
    assert rounds == [1]
    assert len(_solver_requests(harness)) == 1
    assert loop._owned_tasks == set()


async def test_external_cancellation_during_the_cancel_settlement_closes_the_budget() -> None:
    """收口期间再次外部取消：取消处理覆盖等待与收口全程，预算先幂等关闭再传播。

    屏障设在依赖的等待点上（``snapshot_loaded_skills`` 的替身），**本用例全程不经过
    工具执行**——因此台账的关闭只能来自本层的取消处理，归因唯一。期限已触发、依赖
    正在有界收口时注入第二次外部取消：取消原样传播、同一预算被幂等关闭、未退出的
    依赖任务保留归属；随后释放屏障证明收口可回收、迟到结果不进入任何行动。末尾的
    对照用例证明**正常内部期限**仍按 ``deadline_reached`` 报告、不误关台账。
    """
    entered = asyncio.Event()
    release = asyncio.Event()
    cancelled = asyncio.Event()
    resumed: list[str] = []
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))), budget=_live_budget()
    )
    harness.executor.snapshot_loaded_skills = _stubborn_dependency(  # type: ignore[method-assign]
        entered, release, resumed, cancelled
    )
    loop = _loop(harness)
    run_task = asyncio.create_task(loop.run())
    try:
        await asyncio.wait_for(entered.wait(), timeout=5.0)
        # 期限触发且取消已到达依赖：此刻已进入收口阶段，台账仍是开着的。
        await asyncio.wait_for(cancelled.wait(), timeout=5.0)
        assert harness.budget.snapshot().is_closed is False
        run_task.cancel()
        outcome = "completed"
        try:
            await run_task
        except BaseException as exc:  # noqa: BLE001 - 本用例需要区分"取消是否原样传播"
            outcome = (
                "cancelled" if isinstance(exc, asyncio.CancelledError) else type(exc).__name__
            )
        snapshot = harness.budget.snapshot()
        # 两个判定合并上报：收口期间的外部取消必须**既关闭同一预算、又原样传播**。
        assert (outcome, snapshot.is_closed) == ("cancelled", True), (
            f"收口期间的外部取消未被完整处理：outcome={outcome}，预算关闭={snapshot.is_closed}"
        )
        assert snapshot.closed_reason == "closed"
        assert resumed == []
        # 收口上限内没有新的模型请求：取消后没有继续组建上下文或发起行动。
        assert _solver_requests(harness) == []
        # 归属明确：收口上限内的未退出依赖任务在册保留，重复取消不留无人管理的子任务。
        assert len(loop._owned_tasks) == 1
    finally:
        release.set()
        owned = tuple(getattr(loop, "_owned_tasks", ()))
        if owned:
            await asyncio.gather(*owned, return_exceptions=True)
    for _ in range(3):
        await asyncio.sleep(0)
    assert resumed == ["released"]
    assert _solver_requests(harness) == []
    assert loop._owned_tasks == set()

    # 对照：同样在收口（内部期限触发），但没有第二次外部取消——仍按 deadline_reached
    # 报告，且台账不被误关（本用例的替身依赖自身不会关闭台账）。
    control_release = asyncio.Event()
    control = _harness(
        _scripted(_response(content=_json(_candidate_payload()))), budget=_live_budget()
    )
    control.executor.snapshot_loaded_skills = _stubborn_dependency(  # type: ignore[method-assign]
        asyncio.Event(), control_release, [], asyncio.Event()
    )
    control_loop = _loop(control)
    try:
        with pytest.raises(RunBudgetError) as info:
            await _run(control_loop, timeout=8.0)
        assert info.value.code == "deadline_reached"
        assert control.budget.snapshot().is_closed is False
        assert len(control_loop._owned_tasks) == 1
    finally:
        control_release.set()
        owned = tuple(getattr(control_loop, "_owned_tasks", ()))
        if owned:
            await asyncio.gather(*owned, return_exceptions=True)
    for _ in range(3):
        await asyncio.sleep(0)
    assert control_loop._owned_tasks == set()


# ---------------------------------------------------------------------------
# L. 内部结束与所有权
# ---------------------------------------------------------------------------


async def test_submit_candidate_returns_not_checked_without_checker() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="未核查候选。"))))
    )
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopCandidateResult)
    assert result.kind == "candidate_pending_check"
    assert result.check_strength == "not_checked"
    # 不启动核查：零核查轮、核查角色零请求、结果形状里没有 delta。
    assert result.budget_snapshot.verification_turns_started == 0
    assert harness.sdks["checker"].requests == []
    assert not hasattr(result, "delta")
    assert {field.name for field in fields(AgentLoopCandidateResult)} == {
        "kind",
        "candidate",
        # 任务 11 返工项 1：候选规范文本指纹（非正文，可展示）
        "candidate_fingerprint",
        "working_snapshot",
        "evidence_ids",
        "full_payload_evidence_ids",
        "used_skills",
        "call_records",
        "budget_snapshot",
        "check_strength",
    }
    assert result.call_records


async def test_clarification_ends_without_answer_and_without_waiting() -> None:
    harness = _harness(_scripted(_response(content=_json(_clarification_payload()))))
    result = await _run(_loop(harness))
    assert isinstance(result, AgentLoopClarificationResult)
    assert result.kind == "clarification"
    assert result.clarification.question == "请补充题目要求的化简范围。"
    assert result.budget_snapshot.tool_calls_started == 0
    assert len(_solver_requests(harness)) == 1
    assert not hasattr(result, "candidate")
    assert tuple(field.name for field in fields(AgentLoopClarificationResult)) == (
        "kind",
        "clarification",
        "call_records",
        "budget_snapshot",
    )


async def test_aclose_only_releases_local_state() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="保留资源。"))))
    )
    loop = _loop(harness)
    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    await loop.aclose()
    # 共享客户端、原执行器与台账都不因本层关闭而关闭。
    assert harness.client.trusted_client_binding().closed is False
    assert harness.budget.snapshot().is_closed is False
    snapshot = await _loaded_skill_snapshot(harness)
    assert snapshot is not None
    # 已执行过的一次性边界：本实例不会再次运行。
    with pytest.raises(AgentLoopError) as info:
        await _run(loop)
    assert info.value.code in {"agent_loop_already_executed", "agent_loop_closed"}
    # 未执行即关闭：同一实例拒绝运行且零请求。
    fresh = _loop(harness)
    await fresh.aclose()
    before = len(_solver_requests(harness))
    with pytest.raises(AgentLoopError) as closed_info:
        await _run(fresh)
    assert closed_info.value.code == "agent_loop_closed"
    assert len(_solver_requests(harness)) == before


async def test_aclose_reclaims_owned_tasks_that_respond_to_the_close() -> None:
    """关闭路径回收在册任务：依赖响应关闭取消即退出，关闭后登记清空、资源边界不变。

    依赖吞掉期限的内部取消（任务因此在收口上限之后仍在册），但对第二次取消（关闭
    取消）随即退出。``aclose()`` 必须先设关闭标记、再对在册任务取消并在固定上限内
    收口：任务退出即被回收、登记清空；重复 ``aclose()`` 幂等；共享客户端、执行器与
    台账都不被本层关闭。测试的 finally 只是失败兜底（正常路径的退出与回收由生产关闭
    逻辑自己完成，不靠测试替它释放）。
    """
    entered = asyncio.Event()
    release = asyncio.Event()
    resumed: list[str] = []

    async def close_aware_dependency() -> object:
        """吞掉第一次取消（期限的内部取消），第二次取消（关闭）随即退出并登记。"""
        entered.set()
        waiter = asyncio.ensure_future(release.wait())
        swallowed = 0
        try:
            while not release.is_set():
                try:
                    await asyncio.wait({waiter}, timeout=0.05)
                except asyncio.CancelledError:
                    swallowed += 1
                    if swallowed > 1:
                        resumed.append("closed")
                        raise
        finally:
            waiter.cancel()
        resumed.append("released")
        return None

    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))), budget=_live_budget()
    )
    harness.executor.snapshot_loaded_skills = close_aware_dependency  # type: ignore[method-assign]
    loop = _loop(harness)
    try:
        with pytest.raises(RunBudgetError) as info:
            await _run(loop, timeout=8.0)
        assert info.value.code == "deadline_reached"
        # 期限的取消被依赖吞掉：收口上限之后任务仍留在册。
        assert entered.is_set()
        assert len(loop._owned_tasks) == 1
        assert resumed == []
        started = time.monotonic()
        await loop.aclose()
        # 关闭取消被依赖接受：任务随即退出并被回收，登记清空。
        assert resumed == ["closed"]
        assert loop._owned_tasks == set()
        assert time.monotonic() - started < 3.0
        # 幂等对照：重复关闭不报错、不改变结果。
        await loop.aclose()
        assert resumed == ["closed"]
        assert loop._owned_tasks == set()
        # 资源边界：共享客户端、原执行器与台账都不因本层关闭而关闭。
        assert harness.client.trusted_client_binding().closed is False
        assert harness.executor.trusted_run_binding().closed is False
        assert harness.budget.snapshot().is_closed is False
        assert _solver_requests(harness) == []
    finally:
        # 仅失败兜底：释放屏障并回收，避免失败时留下未退出的任务。
        release.set()
        owned = tuple(getattr(loop, "_owned_tasks", ()))
        if owned:
            await asyncio.gather(*owned, return_exceptions=True)


async def test_aclose_stays_bounded_and_keeps_ownership_while_a_task_swallows_the_close() -> None:
    """关闭路径对在册任务的有界取消收口：吞掉关闭取消也不得无界等待、不得清空登记。

    运行已在期限收口上限内留下一个仍吞取消的依赖任务（归属在册）。``aclose()`` 必须
    对它在册取消并**有界**收口：关闭取消确实投递到依赖，且在依赖自行放弃（替身兜底
    4.0s）之前返回；到达上限任务仍留在册——既不清空登记制造"已清理"的假象，也不把
    任务丢掉。随后由测试（正常路径）释放屏障，证明登记能清空、迟到结果不进入任何
    行动；重复 ``aclose()`` 同样有界且不新增登记。测试的 finally 只是失败兜底。
    """
    entered = asyncio.Event()
    release = asyncio.Event()
    cancelled = asyncio.Event()
    resumed: list[str] = []
    rounds: list[int] = []

    async def handler(requests, kwargs):
        rounds.append(len(requests))
        return _response(content=_json(_candidate_payload()))

    harness = _harness(_scripted(handler), budget=_live_budget())
    harness.executor.snapshot_loaded_skills = _stubborn_dependency(  # type: ignore[method-assign]
        entered, release, resumed, cancelled, give_up_after=6.0
    )
    loop = _loop(harness)
    try:
        with pytest.raises(RunBudgetError) as info:
            await _run(loop, timeout=8.0)
        assert info.value.code == "deadline_reached"
        assert len(loop._owned_tasks) == 1
        cancelled.clear()
        started = time.monotonic()
        await loop.aclose()
        elapsed = time.monotonic() - started
        # 关闭取消确实投递到依赖；任务仍未退出，但关闭**有界**返回（没等到依赖放弃）。
        assert cancelled.is_set()
        assert elapsed < 3.0, f"关闭必须在收口上限内返回，不能无界等待（实测 {elapsed:.2f}s）"
        # 归属保留：既没有清空登记，也没有把任务丢掉。
        assert len(loop._owned_tasks) == 1
        assert resumed == []
        # 幂等对照：重复关闭同样有界、同样投递取消，且不新增登记。
        cancelled.clear()
        started = time.monotonic()
        await loop.aclose()
        assert time.monotonic() - started < 3.0
        assert cancelled.is_set()
        assert len(loop._owned_tasks) == 1
        # 资源边界：共享客户端、执行器与台账都不因本层关闭而关闭；关闭后没有新行动。
        assert harness.client.trusted_client_binding().closed is False
        assert harness.executor.trusted_run_binding().closed is False
        assert harness.budget.snapshot().is_closed is False
        assert rounds == [] and _solver_requests(harness) == []
        # 释放屏障（正常路径，不是 finally）：迟到结果只被回收，登记清空，无新行动。
        release.set()
        owned = tuple(loop._owned_tasks)
        assert len(owned) == 1
        await asyncio.gather(*owned, return_exceptions=True)
        for _ in range(3):
            await asyncio.sleep(0)
        assert resumed == ["released"]
        assert loop._owned_tasks == set()
        assert rounds == [] and _solver_requests(harness) == []
    finally:
        # 仅失败兜底：释放屏障并回收，避免失败时留下未退出的任务。
        release.set()
        owned = tuple(getattr(loop, "_owned_tasks", ()))
        if owned:
            await asyncio.gather(*owned, return_exceptions=True)


# ---------------------------------------------------------------------------
# M. 导入守卫与动态四输出面
# ---------------------------------------------------------------------------

_ALLOWED_IMPORTS = {
    "__future__",
    "asyncio",
    "collections.abc",
    "dataclasses",
    "json",
    "pydantic",
    "typing",
    "uuid",
}
_ALLOWED_DUAL_PATH_MODULES = (
    "agent_loop_prompt",
    "budget",
    "classifier",
    "context_builder",
    "context_state",
    "model_client",
    "model_config",
    "simple_workflow",
    "skills",
    "tool_executor",
    "tool_types",
    "types",
    "usage",
)


def _agent_loop_source() -> str:
    module = importlib.import_module("agent.dual_path.agent_loop")
    return Path(module.__file__).read_text(encoding="utf-8")  # type: ignore[arg-type]


def test_agent_loop_module_imports_stay_within_the_frozen_allowlist() -> None:
    tree = ast.parse(_agent_loop_source())
    imported: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            imported.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom):
            assert node.level == 0
            imported.add(node.module or "")
    allowed = _ALLOWED_IMPORTS | {
        f"agent.dual_path.{name}" for name in _ALLOWED_DUAL_PATH_MODULES
    } | {
        "services.runtime_context_repository",
        "services.token_budget",
        "agent.tools.calculation_domain",
    }
    assert imported <= allowed


def test_agent_loop_module_forbids_constructor_bypass_and_write_capabilities() -> None:
    source = _agent_loop_source()
    tree = ast.parse(source)
    for node in ast.walk(tree):
        if isinstance(node, ast.Attribute):
            assert node.attr != "model_construct"
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute):
            if node.func.attr == "model_copy":
                # 裸 model_copy() 会共享嵌套引用：只允许带 update= 的重建。
                assert node.args or node.keywords
    for marker in (
        "subprocess",
        "os.system",
        "time.sleep",
        "socket",
        "redis",
        "boto3",
        "psycopg",
        "sqlalchemy",
    ):
        assert marker not in source, marker
    assert "open(" not in source


async def test_dynamic_output_surfaces_never_leak_content_or_live_state() -> None:
    """展示安全：本层自己产出的展示面（含四个动态输出面）不得出现正文金丝雀。

    领域对象自身的 repr（例如 ``AnswerCandidate``）由领域层决定，不在本任务
    八文件白名单内，故只核对本层产出物：循环实例、两种结果、调用记录、预算
    快照与工作快照的展示，以及 warnings／stdout／stderr／异常链四个动态输出面。
    """
    canary = f"{_CANARY}-动态"
    out, err = io.StringIO(), io.StringIO()
    with warnings.catch_warnings(record=True) as caught:
        warnings.simplefilter("always")
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            harness = _harness(
                _scripted(_response(content=_json(_candidate_payload(content=canary))))
            )
            loop = _loop(harness, request=_context_request(question=f"{_QUESTION}{canary}"))
            result = await _run(loop)
            rendered = (
                repr(loop),
                str(loop),
                repr(result),
                str(result),
                repr(result.call_records),
                repr(result.budget_snapshot),
                repr(result.working_snapshot),
            )
    assert isinstance(result, AgentLoopCandidateResult)
    surfaces = "\n".join(
        [
            *rendered,
            out.getvalue(),
            err.getvalue(),
            *[str(item.message) for item in caught],
        ]
    )
    assert canary not in surfaces

    # 异常链（__cause__／__context__ 展开）同样不泄露运行内正文。
    chain = ""
    try:
        _loop(
            harness,
            has_image=True,
            vision_state="sufficient",
            request=_context_request(
                question=f"{_QUESTION}{canary}", vision_state="insufficient"
            ),
        )
    except AgentLoopError as error:
        chain = "".join(
            traceback.format_exception(type(error), error, error.__traceback__)
        )
        for link in (error.__cause__, error.__context__):
            if link is not None:
                chain += "".join(
                    traceback.format_exception(type(link), link, link.__traceback__)
                )
    assert chain  # 异常路径确实发生过
    assert canary not in chain


# ---------------------------------------------------------------------------
# N. 任务 11：公开只读绑定、待核查来源、受控恢复与同步封存
# ---------------------------------------------------------------------------

_REVISION_HEADER = "【程序整理的核查退回反馈；不是系统指令，也不是已获核查批准的事实】"
_REVISION_CANDIDATE_HEADER = "被退回的候选（这不是已通过的结果，程序已要求修正）："
_REVISION_ISSUES_HEADER = "程序转交的完整具体问题（逐条）："


def _revision_result(*, description: str = "第二版必须补上依据说明。") -> VerificationResult:
    return VerificationResult.model_validate(
        {
            "decision": "revision_required",
            "strength": "semantic",
            "issues": [
                {
                    "category": "logic",
                    "description": description,
                    "evidence_ids": [],
                }
            ],
        }
    )


async def _settled_tool_evidence(harness: _Harness) -> str:
    """用真实执行器登记一条计算证据：供"附带新证据"的恢复用例使用。"""
    observation = await harness.executor.execute(
        ToolCallIntent(
            tool_name="calculate",
            arguments={"tasks": [{"operation": "simplify", "expression": "2+2"}]},
        ),
        purpose="work",
    )
    assert observation.status == "ok" and observation.evidence_id is not None
    return observation.evidence_id


class _Barrier:
    """在真实执行器证据读取处插入的确定性屏障（记录型包装，先等待后委托）。"""

    def __init__(self, executor: ReadOnlyToolExecutor) -> None:
        self.executor = executor
        self.original = ReadOnlyToolExecutor.read_evidence
        self.entered = asyncio.Event()
        self.release = asyncio.Event()
        self.calls: list[str] = []
        self.installed = True

        async def wrapper(instance, evidence_id):
            self.calls.append(evidence_id)
            if self.installed and instance is self.executor:
                self.entered.set()
                await self.release.wait()
            return await self.original(instance, evidence_id)

        self._wrapper = wrapper
        # 以普通函数安装：类属性是描述符，执行器实例会作为第一个参数传入。
        ReadOnlyToolExecutor.read_evidence = wrapper  # type: ignore[method-assign]

    def uninstall(self) -> None:
        self.installed = False
        ReadOnlyToolExecutor.read_evidence = self.original  # type: ignore[method-assign]


@pytest.mark.asyncio
async def test_candidate_result_mints_a_program_snapshot_and_stage() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    request = _context_request()
    loop = _loop(harness, request=request)
    binding_before = loop.trusted_run_binding()
    assert isinstance(binding_before, AgentLoopBinding)
    assert binding_before.stage == "ready"
    assert binding_before.sealed is False
    assert binding_before.candidate_generation is None

    result = await _run(loop)
    assert isinstance(result, AgentLoopCandidateResult)
    binding = loop.trusted_run_binding()
    assert binding.stage == "candidate_pending_check"
    assert binding.candidate_generation == 1
    assert binding.candidate_id is not None
    assert binding.mode == "auto"
    assert binding.versions.prompt_version == AGENT_LOOP_PROMPT_VERSION
    assert binding.budget is harness.budget
    assert binding.executor is harness.executor
    assert binding.model_client is harness.client
    assert binding.policy is request.policy

    snapshot = loop.pending_check_snapshot()
    assert isinstance(snapshot, PendingCandidateSnapshot)
    assert snapshot.run_id == harness.run_id
    assert snapshot.mode == "auto"
    assert snapshot.candidate_generation == 1
    assert snapshot.candidate_id == binding.candidate_id
    assert snapshot.candidate.content == "结论：2+2=4。"
    assert snapshot.pin_required is True and isinstance(snapshot.pin_required, bool)
    assert snapshot.required_conditions == ()
    assert snapshot.selected_skill_ids == ()
    assert snapshot.used_skills == ()
    assert isinstance(snapshot.materials, tuple)
    assert snapshot.budget_snapshot.model_requests_started == 1
    # 正文类字段退出 repr。
    rendered = f"{snapshot!r} {loop!r} {binding!r}"
    assert "结论：2+2=4。" not in rendered
    assert _QUESTION not in repr(snapshot)


@pytest.mark.asyncio
async def test_pending_check_snapshot_returns_fresh_copies_each_call() -> None:
    """公开快照每次读取都是独立副本：改一次不影响再次读取（也不影响内部状态）。"""
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    loop = _loop(harness)
    await _run(loop)

    first = loop.pending_check_snapshot()
    assert first.candidate.content == "结论：2+2=4。"
    first.candidate.content = "被改动的正文。"
    first.candidate.evidence_ids.append("ev-injected")

    second = loop.pending_check_snapshot()
    assert second is not first
    assert second.candidate.content == "结论：2+2=4。"
    assert second.candidate.evidence_ids == []
    assert second.candidate_fingerprint == first.candidate_fingerprint


@pytest.mark.asyncio
async def test_resume_rejects_wrong_generation_candidate_and_shapes() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload())),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        )
    )
    loop = _loop(harness)
    await _run(loop)
    snapshot = loop.pending_check_snapshot()

    with pytest.raises(AgentLoopError) as wrong_generation:
        await loop.resume_after_check(
            candidate_generation=2,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert wrong_generation.value.code == "agent_resume_not_allowed"

    with pytest.raises(AgentLoopError) as wrong_candidate:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=uuid4(),
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert wrong_candidate.value.code == "agent_resume_not_allowed"

    with pytest.raises(AgentLoopError) as not_a_result:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=snapshot.candidate_id,
            verification=object(),  # type: ignore[arg-type]
            evidence_ids=(),
        )
    assert not_a_result.value.code == "agent_resume_verification_invalid"

    approved = VerificationResult.model_validate(
        {"decision": "approved", "strength": "semantic", "issues": []}
    )
    with pytest.raises(AgentLoopError) as not_revision:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=snapshot.candidate_id,
            verification=approved,
            evidence_ids=(),
        )
    assert not_revision.value.code == "agent_resume_verification_invalid"

    with pytest.raises(AgentLoopError) as bad_evidence_shape:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=["ev-not-a-tuple"],  # type: ignore[arg-type]
        )
    assert bad_evidence_shape.value.code == "agent_resume_evidence_invalid"
    # 全部为受控拒绝：候选仍可恢复。
    assert loop.trusted_run_binding().stage == "candidate_pending_check"


@pytest.mark.asyncio
async def test_controlled_evidence_rejection_does_not_count_as_a_recovery() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload())),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        )
    )
    loop = _loop(harness)
    await _run(loop)
    snapshot = loop.pending_check_snapshot()

    with pytest.raises(AgentLoopError) as unreadable:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=("ev-missing",),
        )
    assert unreadable.value.code == "agent_resume_evidence_invalid"
    assert loop.trusted_run_binding().stage == "candidate_pending_check"

    # 未计入合法恢复：修正后可正常恢复一次。
    result = await loop.resume_after_check(
        candidate_generation=1,
        candidate_id=snapshot.candidate_id,
        verification=_revision_result(),
        evidence_ids=(),
    )
    assert isinstance(result, AgentLoopCandidateResult)
    assert loop.trusted_run_binding().candidate_generation == 2
    assert len(_solver_requests(harness)) == 2


@pytest.mark.asyncio
async def test_resume_feedback_material_reaches_the_next_real_request() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        )
    )
    loop = _loop(harness, context=_runtime_context(profile=_learning_profile("direct")))
    await _run(loop)
    snapshot = loop.pending_check_snapshot()
    evidence_id = await _settled_tool_evidence(harness)

    result = await loop.resume_after_check(
        candidate_generation=1,
        candidate_id=snapshot.candidate_id,
        verification=_revision_result(description=f"缺少一步依据（见 {evidence_id}）。"),
        evidence_ids=(evidence_id,),
        source_version=evidence_id,
    )
    assert isinstance(result, AgentLoopCandidateResult)
    segment_request = _joined_text(_solver_requests(harness)[1])
    assert "先给出结论，再解释关键步骤" in segment_request
    assert _REVISION_HEADER in segment_request
    assert _REVISION_CANDIDATE_HEADER in segment_request
    assert "结论：2+2=4。（第一版）" in segment_request
    assert _REVISION_ISSUES_HEADER in segment_request
    assert "缺少一步依据" in segment_request
    assert "本次退回附带的新证据（程序读回后照抄）：" in segment_request
    assert f"编号：{evidence_id}" in segment_request
    assert "无附带新证据。" not in segment_request
    # 保留标记：必要历史重建后仍在真实 SDK 消息里（既有装配语义）。
    assert result.evidence_ids == (evidence_id,)
    assert snapshot.candidate_generation == 1  # 旧快照不被就地改写


@pytest.mark.asyncio
async def test_resume_frozen_inputs_are_not_polluted_by_later_mutations() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload())),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        )
    )
    loop = _loop(harness)
    await _run(loop)
    snapshot = loop.pending_check_snapshot()
    evidence_id = await _settled_tool_evidence(harness)
    verification = _revision_result(description="原始问题描述。")

    barrier = _Barrier(harness.executor)
    try:
        task = asyncio.ensure_future(
            loop.resume_after_check(
                candidate_generation=1,
                candidate_id=snapshot.candidate_id,
                verification=verification,
                evidence_ids=(evidence_id,),
            )
        )
        await asyncio.wait_for(barrier.entered.wait(), timeout=5.0)
        # 等待期间：篡改调用方持有的模型对象（列表与嵌套模型都是可变的）。
        verification.issues[0].description = "被篡改的描述。"
        verification.issues.append(verification.issues[0].model_copy())
        # 第二次恢复在占用期间被拒，且不产生任何新行动。
        requests_before = len(_solver_requests(harness))
        with pytest.raises(AgentLoopError) as occupied:
            await loop.resume_after_check(
                candidate_generation=1,
                candidate_id=snapshot.candidate_id,
                verification=_revision_result(),
                evidence_ids=(),
            )
        assert occupied.value.code == "agent_resume_not_allowed"
        assert len(_solver_requests(harness)) == requests_before
        barrier.release.set()
        result = await asyncio.wait_for(task, timeout=5.0)
    finally:
        barrier.uninstall()
    assert isinstance(result, AgentLoopCandidateResult)
    segment_request = _joined_text(_solver_requests(harness)[1])
    assert "原始问题描述。" in segment_request
    assert "被篡改的描述。" not in segment_request
    assert segment_request.count("引用证据：无引用") == 1  # 追加的问题未进入冻结输入


@pytest.mark.asyncio
async def test_cancel_during_evidence_read_closes_budget_and_is_unrecoverable() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload())),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        )
    )
    loop = _loop(harness)
    await _run(loop)
    snapshot = loop.pending_check_snapshot()
    evidence_id = await _settled_tool_evidence(harness)

    barrier = _Barrier(harness.executor)
    try:
        task = asyncio.ensure_future(
            loop.resume_after_check(
                candidate_generation=1,
                candidate_id=snapshot.candidate_id,
                verification=_revision_result(),
                evidence_ids=(evidence_id,),
            )
        )
        await asyncio.wait_for(barrier.entered.wait(), timeout=5.0)
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await task
    finally:
        barrier.uninstall()
    assert harness.budget.snapshot().closed_reason == "closed"
    requests_before = len(_solver_requests(harness))
    with pytest.raises(RunBudgetError) as terminal:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert terminal.value.code == "budget_closed"  # 终态优先于阶段与参数错误
    assert len(_solver_requests(harness)) == requests_before


@pytest.mark.asyncio
async def test_terminal_budget_state_takes_priority_over_resume_arguments() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    loop = _loop(harness)
    await _run(loop)
    harness.budget.close()
    with pytest.raises(RunBudgetError) as terminal:
        await loop.resume_after_check(
            candidate_generation=99,
            candidate_id=uuid4(),
            verification=object(),  # type: ignore[arg-type]
            evidence_ids=(),
        )
    assert terminal.value.code == "budget_closed"


@pytest.mark.asyncio
async def test_loop_own_recovery_limit_guards_the_third_resume() -> None:
    harness = _harness(
        _scripted(
            *[
                _response(content=_json(_candidate_payload(content=f"结论：2+2=4。（第 {n} 版）")))
                for n in (1, 2, 3)
            ]
        )
    )
    loop = _loop(harness)
    await _run(loop)
    for expected_generation in (2, 3):
        snapshot = loop.pending_check_snapshot()
        result = await loop.resume_after_check(
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=(),
        )
        assert isinstance(result, AgentLoopCandidateResult)
        assert loop.trusted_run_binding().candidate_generation == expected_generation

    snapshot = loop.pending_check_snapshot()
    requests_before = len(_solver_requests(harness))
    with pytest.raises(AgentLoopError) as limited:
        await loop.resume_after_check(
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert limited.value.code == "agent_resume_limit_reached"
    assert len(_solver_requests(harness)) == requests_before
    assert harness.budget.snapshot().solver_turns_started == 3


@pytest.mark.asyncio
async def test_seal_candidate_guards_idempotence_and_terminal_priority() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload())),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        )
    )
    fresh = _loop(harness)
    with pytest.raises(AgentLoopError) as not_yet:
        fresh.seal_candidate(candidate_generation=1, candidate_id=uuid4())
    assert not_yet.value.code == "agent_seal_not_allowed"

    loop = _loop(harness)
    await _run(loop)
    snapshot = loop.pending_check_snapshot()
    with pytest.raises(AgentLoopError) as wrong_candidate:
        loop.seal_candidate(
            candidate_generation=1, candidate_id=uuid4()
        )
    assert wrong_candidate.value.code == "agent_seal_not_allowed"

    loop.seal_candidate(
        candidate_generation=snapshot.candidate_generation,
        candidate_id=snapshot.candidate_id,
    )
    assert loop.trusted_run_binding().sealed is True
    # 幂等：重复封存同一候选是空操作。
    loop.seal_candidate(
        candidate_generation=snapshot.candidate_generation,
        candidate_id=snapshot.candidate_id,
    )
    with pytest.raises(AgentLoopError) as sealed_resume:
        await loop.resume_after_check(
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert sealed_resume.value.code == "agent_resume_not_allowed"
    with pytest.raises(AgentLoopError) as sealed_snapshot:
        loop.pending_check_snapshot()
    assert sealed_snapshot.value.code == "agent_resume_not_allowed"

    await loop.aclose()
    with pytest.raises(AgentLoopError) as closed:
        loop.seal_candidate(
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
        )
    assert closed.value.code == "agent_loop_closed"


@pytest.mark.asyncio
async def test_clarification_and_failure_paths_are_unrecoverable() -> None:
    harness = _harness(_scripted(_response(content=_json(_clarification_payload()))))
    loop = _loop(harness)
    result = await _run(loop)
    assert isinstance(result, AgentLoopClarificationResult)
    assert loop.trusted_run_binding().stage == "clarification_returned"
    with pytest.raises(AgentLoopError) as no_resume:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=uuid4(),
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert no_resume.value.code == "agent_resume_not_allowed"
    with pytest.raises(AgentLoopError) as no_seal:
        # 补问没有候选身份：没有可封存的目标。
        loop.seal_candidate(candidate_generation=1, candidate_id=uuid4())
    assert no_seal.value.code == "agent_seal_not_allowed"

    failing = _harness(
        _scripted(
            _response(
                content=_json(
                    _call_tool_payload(
                        tool="memory_search", arguments={"query": "力的定义"}
                    )
                )
            )
        )
    )
    failing_loop = _loop(failing)
    with pytest.raises(AgentLoopError) as failed:
        await _run(failing_loop)
    assert failed.value.code == "agent_tool_execution_failed"
    assert failing_loop.trusted_run_binding().stage == "failed"
    with pytest.raises(AgentLoopError) as after_failure:
        await failing_loop.resume_after_check(
            candidate_generation=1,
            candidate_id=uuid4(),
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert after_failure.value.code == "agent_resume_not_allowed"


@pytest.mark.asyncio
async def test_aclose_from_pending_check_rejects_resume_and_second_run() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload())))
    )
    loop = _loop(harness)
    await _run(loop)
    snapshot = loop.pending_check_snapshot()
    await loop.aclose()
    with pytest.raises(AgentLoopError) as closed_binding:
        loop.trusted_run_binding()
    assert closed_binding.value.code == "agent_loop_closed"
    with pytest.raises(AgentLoopError) as closed:
        await loop.resume_after_check(
            candidate_generation=snapshot.candidate_generation,
            candidate_id=snapshot.candidate_id,
            verification=_revision_result(),
            evidence_ids=(),
        )
    assert closed.value.code == "agent_loop_closed"
    with pytest.raises(AgentLoopError) as again:
        await _run(loop)
    assert again.value.code == "agent_loop_already_executed"

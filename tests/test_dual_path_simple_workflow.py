"""任务 9：简化工作流（simple_generator）与升级交接的真实闭环测试。

全部使用假 SDK/假传输、真实 RunBudget、真实 ReadOnlyToolExecutor、真实
`build_role_context` 与真实 Sympy 验证器；不读凭据、不连真实模型端点、
不写数据库或 Redis。反例与对照成对出现：业务缺口升级交接，技术故障原样
传播；候选隔离与取消责任由独立行为测试承担。
"""

from __future__ import annotations

import ast
import asyncio
import contextlib
import importlib
import io
import json
import traceback
import warnings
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

from agent.dual_path.budget import (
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
    LabeledMaterial,
    RoleContextRequest,
)
from agent.dual_path.context_state import WorkingStateSnapshot
from agent.dual_path.model_client import (
    ModelClientError,
    RunRoleModelClient,
    _JSON_INSTRUCTION_MARKER,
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
    MAX_UPGRADE_REASON_CODES,
    CandidateGeneration,
    CheckedCandidateResult,
    ClarificationGeneration,
    ClarificationResult,
    ProgramUpgradeReason,
    SimpleCalculationDiagnostics,
    SimpleCalculationItemOutcome,
    SimpleCheckReport,
    SimpleContextSources,
    SimpleUpgradeHandoff,
    SimpleWorkflow,
    SimpleWorkflowError,
    SimpleWorkflowResult,
    UpgradeGeneration,
    UpgradeResult,
    simple_generation_adapter,
)
from agent.dual_path.simple_workflow_prompt import (
    SIMPLE_WORKFLOW_PROMPT_VERSION,
    SIMPLE_WORKFLOW_SCHEMA_VERSION,
    SIMPLE_WORKFLOW_SYSTEM_PROMPT,
    build_simple_workflow_json_requirement,
)
from agent.calculation_contract import MATH_TOOL_CONTRACT
from agent.dual_path.skills import RunSkillState
from agent.dual_path.tool_adapters import CalculationExecutionTimeout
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
)
from agent.dual_path.types import (
    AnswerCandidate,
    CalculationCheck,
    ClarificationRequest,
    ToolCallIntent,
)
from agent.dual_path.usage import ModelTokenEstimate
from agent.verifiers.sympy_step_verifier import (
    CalculationStepVerificationError,
    SympyCalculationStepVerifier,
)
from agent.vision_context import (
    VISION_EVIDENCE_RULES,
    build_clarification_question,
    build_vision_question,
)
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeLearningProfile,
    RuntimeMessage,
    RuntimeRetrievalCandidates,
    RuntimeTurn,
    RuntimeVisionContext,
)
from services.token_budget import TokenBudgetPolicy

_FIXED_MODEL = "deepseek-flash"
_CANARY = "CANARY-T9-4k2m"
_QUESTION = "请用一句话说明什么是全等三角形。"
_VISION_ANALYSIS = {
    "status": "sufficient",
    "explicit_text": ["AB = AC"],
    "marker": ["角 A 为顶点"],
    "visual_layout": ["D 在 BC 上"],
    "inferred": ["三角形可能为等腰"],
}
_HISTORY_PROJECTION = "CANARY-T9-projection-77c1"
_VERSIONS = CallVersionMetadata(
    config_version="run-config.1",
    prompt_version=SIMPLE_WORKFLOW_PROMPT_VERSION,
    schema_version=SIMPLE_WORKFLOW_SCHEMA_VERSION,
)

# ---------------------------------------------------------------------------
# 假 SDK、远程时钟、脚手架与载荷（装配范式沿用任务 8）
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


async def _default_handler(requests, kwargs):
    return _response(content=_json(_candidate_payload()))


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


_HISTORY_CREATED_AT = datetime(2026, 1, 1, 12, 0, tzinfo=UTC)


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
    verifier: object | None = None,
    wire_skill: bool = True,
    calculation_verifier: object | None = None,
    clock: _Clock | None = None,
    run_id: UUID | None = None,
) -> _Harness:
    snapshot = _snapshot()
    budget = budget if budget is not None else _budget(clock=clock)
    run_id = run_id if run_id is not None else uuid4()
    tool_context = TrustedToolContext(
        user_id=uuid4(),
        conversation_id=uuid4(),
        run_id=run_id,
        request_id="req-t9-01",
        personalization_enabled=True,
        memory_search_mode="auto",
        subject="math",
        education_stage="junior",
        excluded_source_ids=(),
        excluded_ranges=(),
        authorized_course_ids=frozenset(),
    )
    skill_state = RunSkillState(run_id=run_id, path="simple_workflow") if wire_skill else None
    wired_verifier = calculation_verifier
    if wired_verifier is None and verifier is not None:
        wired_verifier = verifier
    if wired_verifier is None:
        wired_verifier = SympyCalculationStepVerifier()
    executor = ReadOnlyToolExecutor(
        context=tool_context,
        budget=budget,
        dependencies=ToolDependencies(
            calculation_verifier=wired_verifier,
            skill_state=skill_state,
        ),
    )
    sdks, transports = _transports_for(snapshot, handlers)
    client = RunRoleModelClient(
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
# 载荷与选择脚手架
# ---------------------------------------------------------------------------


def _check_payload(
    *,
    operation: str = "simplify",
    expression: str = "2*x + 1",
    claimed: str | None = "1 + 2*x",
    **overrides: object,
) -> dict:
    item: dict[str, object] = {"operation": operation, "expression": expression}
    if claimed is not None:
        item["claimed_expression"] = claimed
    item.update(overrides)
    return item


def _candidate_payload(
    *,
    content: str = "全等三角形是指能够完全重合的两个三角形。",
    checks: tuple[dict, ...] = (),
    evidence_ids: tuple[str, ...] = (),
    risk_flags: tuple[str, ...] = (),
) -> dict:
    return {
        "kind": "candidate",
        "candidate": {
            "content": content,
            "calculation_checks": list(checks),
            "evidence_ids": list(evidence_ids),
        },
        "risk_flags": list(risk_flags),
    }


def _clarification_payload(
    *,
    question: str = "请补充题目中『它』所指的对象。",
    missing: tuple[str, ...] = ("必要指代对象",),
) -> dict:
    return {
        "kind": "clarification",
        "clarification": {
            "question": question,
            "missing_information": list(missing),
        },
    }


def _upgrade_payload(*, reason: str = "exploration_required") -> dict:
    return {"kind": "upgrade", "reason": reason}


def _json(payload: object) -> str:
    return json.dumps(payload, ensure_ascii=False)


def _simple_selection(
    *, mode: str = "concise", task_type: str = "concept_explanation"
) -> RouteSelection:
    reason = "routine_calculation" if task_type == "calculation" else "standard_concept"
    decision = RouteDecision(
        kind="route",
        task_type=task_type,
        execution_complexity="routine",
        needs_exploration=False,
        risk_flags=[],
        suggested_path="simple_workflow",
        reason_codes=[reason],
    )
    return route_from_classification(mode=mode, decision=decision)


def _context_request(
    *,
    question: str = _QUESTION,
    context: MainRuntimeContext | None = None,
    system_prompt: str = SIMPLE_WORKFLOW_SYSTEM_PROMPT,
    role: str = "simple_generator",
    vision_state: str | None = None,
    materials: object = (),
    selected_evidence_ids: object = (),
    full_payload_evidence_ids: object = (),
    selected_skill_ids: object = (),
    required_conditions: object = (),
    required_message_ids: object = (),
    working_snapshot: WorkingStateSnapshot | None = None,
    candidate: AnswerCandidate | None = None,
) -> RoleContextRequest:
    return RoleContextRequest(
        role=role,  # type: ignore[arg-type]
        policy=_policy(),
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
    )


def _workflow(
    harness: _Harness,
    *,
    mode: str = "concise",
    selection: object | None = None,
    has_image: bool = False,
    vision_state: str | None = None,
    request: RoleContextRequest | None = None,
    question: str = _QUESTION,
    run_id: UUID | None = None,
    budget: RunBudget | None = None,
    executor: object | None = None,
    model_client: object | None = None,
    **request_kwargs: object,
) -> SimpleWorkflow:
    if request is None:
        request = _context_request(
            question=question, vision_state=vision_state, **request_kwargs
        )
    return SimpleWorkflow(
        mode=mode,
        selection=selection if selection is not None else _simple_selection(mode=mode),  # type: ignore[arg-type]
        has_image=has_image,
        vision_state=vision_state,
        context_request=request,
        run_id=run_id if run_id is not None else harness.run_id,
        budget=budget if budget is not None else harness.budget,
        executor=executor if executor is not None else harness.executor,  # type: ignore[arg-type]
        model_client=model_client if model_client is not None else harness.client,  # type: ignore[arg-type]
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


def _request_texts(call: dict[str, object]) -> list[str]:
    messages = call["messages"]
    assert isinstance(messages, list)
    return [str(message.get("content", "")) for message in messages]  # type: ignore[union-attr]


def _joined_text(call: dict[str, object]) -> str:
    return "\n".join(_request_texts(call))


def _expected_json_requirement(mode: str = "concise") -> str:
    schema = simple_generation_adapter.json_schema()
    canonical = json.dumps(schema, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    return build_simple_workflow_json_requirement(schema_json=canonical, mode=mode)


async def _load_skill(executor: ReadOnlyToolExecutor, skill_id: str = "algebra"):
    intent = ToolCallIntent(tool_name="load_skill", arguments={"skill_id": skill_id})
    return await executor.execute(intent, purpose="work")


async def _run(workflow: SimpleWorkflow, *, timeout: float = 10.0) -> SimpleWorkflowResult:
    return await asyncio.wait_for(workflow.run(), timeout=timeout)


def _raise_code(code: str) -> SimpleWorkflowError:
    with pytest.raises(SimpleWorkflowError) as info:
        _simple_selection()
    assert info.value.code != code  # 占位断言不可达，保留类型收窄语义
    return info.value


# ---------------------------------------------------------------------------
# 契约：模型三选一判别联合与解析
# ---------------------------------------------------------------------------


def test_candidate_clarification_and_upgrade_branches_parse_with_exact_fields() -> None:
    candidate = simple_generation_adapter.validate_json(
        _json(
            _candidate_payload(
                checks=(
                    _check_payload(),
                    _check_payload(expression="3*y", claimed="6*y - 3*y"),
                ),
                evidence_ids=("ev-abc-000001",),
                risk_flags=("units", "domain"),
            )
        )
    )
    assert type(candidate) is CandidateGeneration
    assert candidate.kind == "candidate"
    assert candidate.risk_flags == ["units", "domain"]
    assert candidate.candidate.evidence_ids == ["ev-abc-000001"]
    assert [item.claimed_expression for item in candidate.candidate.calculation_checks] == [
        "1 + 2*x",
        "6*y - 3*y",
    ]
    assert candidate.candidate.calculation_checks[0].expression == "2*x + 1"

    clarification = simple_generation_adapter.validate_json(_json(_clarification_payload()))
    assert type(clarification) is ClarificationGeneration
    assert clarification.clarification.question == "请补充题目中『它』所指的对象。"
    assert clarification.clarification.missing_information == ["必要指代对象"]

    upgrade = simple_generation_adapter.validate_json(
        _json(_upgrade_payload(reason="outside_simple_coverage"))
    )
    assert type(upgrade) is UpgradeGeneration
    assert upgrade.reason == "outside_simple_coverage"


def test_generation_branches_reject_unknown_kind_and_missing_or_extra_fields() -> None:
    with pytest.raises(ValidationError):
        simple_generation_adapter.validate_json(_json({"kind": "answer"}))
    with pytest.raises(ValidationError):
        simple_generation_adapter.validate_json(
            _json({"kind": "upgrade", "reason": "not_a_reason"})
        )
    with pytest.raises(ValidationError):
        simple_generation_adapter.validate_json(_json({"kind": "upgrade"}))
    with pytest.raises(ValidationError):
        simple_generation_adapter.validate_json(
            _json({**_candidate_payload(), "unexpected": 1})
        )
    # 判别联合字段缺失与形状错误的统一入口：clarification 缺 missing_information。
    with pytest.raises(ValidationError):
        simple_generation_adapter.validate_json(
            _json({"kind": "clarification", "clarification": {"question": "补问"}})
        )


def test_adapter_schema_is_three_way_discriminated_single_source() -> None:
    schema = simple_generation_adapter.json_schema()
    assert len(schema["oneOf"]) == 3
    # 判别联合的分支以 $ref 指向 $defs，kind 以 const 固定：逐分支解引用核对。
    discriminator = schema["discriminator"]
    assert discriminator["propertyName"] == "kind"
    refs = [branch["$ref"] for branch in schema["oneOf"]]
    assert len(set(refs)) == 3
    assert set(discriminator["mapping"]) == {"candidate", "clarification", "upgrade"}
    for kind, ref in discriminator["mapping"].items():
        assert ref in refs, kind
        definition = schema["$defs"][ref.rsplit("/", 1)[-1]]
        assert definition["properties"]["kind"]["const"] == kind
    canonical = json.dumps(schema, sort_keys=True, ensure_ascii=False, separators=(",", ":"))
    # 模块级 JSON 要求常量由程序侧规范化生成：两种模式各一份，文本一致即单一来源。
    import agent.dual_path.simple_workflow as module

    assert set(module._SIMPLE_JSON_REQUIREMENTS) == {"auto", "concise"}
    for mode in ("auto", "concise"):
        assert module._SIMPLE_JSON_REQUIREMENTS[
            mode
        ] == build_simple_workflow_json_requirement(schema_json=canonical, mode=mode)
    # 版本标识必须是简单路径自己的两个常量，不冒充分类版本。
    assert "simple-workflow-schema.2" not in canonical
    assert SIMPLE_WORKFLOW_SCHEMA_VERSION == "simple-workflow-schema.2"


def test_result_shapes_are_frozen_dataclasses_and_hide_content() -> None:
    report = SimpleCheckReport(
        strength="deterministic", calculation_evidence_id="ev-x-000001", checked_item_count=1
    )
    candidate = AnswerCandidate(
        content=f"候选正文 {_CANARY}", evidence_ids=[], calculation_checks=[]
    )
    checked = CheckedCandidateResult(
        kind="checked_candidate", candidate=candidate, report=report, call_records=()
    )
    assert checked.kind == "checked_candidate"
    assert _CANARY not in repr(checked)
    with pytest.raises(FrozenInstanceError):
        checked.kind = "upgrade"  # type: ignore[misc]

    clarification_value = ClarificationRequest(
        question=f"补问 {_CANARY}", missing_information=["条件缺失"]
    )
    clarified = ClarificationResult(
        kind="clarification", clarification=clarification_value, call_records=()
    )
    assert clarified.kind == "clarification"
    assert _CANARY not in repr(clarified)

    handoff = SimpleUpgradeHandoff(
        run_id=uuid4(),
        mode="concise",
        reason_codes=("outside_simple_coverage",),
        context_sources=SimpleContextSources(
            effective_question=f"题目 {_CANARY}", context=_runtime_context()
        ),
        budget_snapshot=_budget().snapshot(),
        budget=_budget(),
        executor=object(),
    )
    upgraded = UpgradeResult(
        kind="upgrade", reason_codes=("outside_simple_coverage",), handoff=handoff
    )
    assert upgraded.kind == "upgrade"
    assert _CANARY not in repr(upgraded)
    assert _CANARY not in repr(handoff)
    assert handoff.candidate_marker == "not_passed_for_diagnostics_only"
    with pytest.raises(FrozenInstanceError):
        handoff.reason_codes = ()  # type: ignore[misc]


def test_upgrade_handoff_carries_context_sources_diagnostics_and_no_publishable_candidate() -> None:
    context_sources = SimpleContextSources(
        effective_question=_QUESTION,
        context=_runtime_context(),
        materials=(),
        has_image=True,
        vision_state="sufficient",
        required_conditions=("仅回答概念定义",),
        required_message_ids=(),
        selected_evidence_ids=("ev-abc-000001",),
        full_payload_evidence_ids=("ev-abc-000001",),
        selected_skill_ids=("algebra",),
        working_snapshot=None,
    )
    diagnostics = SimpleCalculationDiagnostics(
        evidence_id="ev-abc-000002",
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
    handoff = SimpleUpgradeHandoff(
        run_id=uuid4(),
        mode="concise",
        reason_codes=("calculation_mismatch",),
        context_sources=context_sources,
        budget_snapshot=_budget().snapshot(),
        budget=_budget(),
        executor=object(),
        unvalidated_candidate=None,
        calculation=diagnostics,
        skill_state_snapshot=None,
        working_snapshot=None,
        call_records=(),
    )
    assert handoff.context_sources.effective_question == _QUESTION
    assert handoff.context_sources.has_image is True
    assert handoff.calculation.items[0].matched is False
    assert handoff.calculation.items[0].computed_expression == "2*x + 1"
    # 交接对象不提供可发布候选字段：只有诊断用的未通过候选。
    handoff_fields = {field.name for field in fields(type(handoff))}
    assert "candidate" not in handoff_fields
    assert "unvalidated_candidate" in handoff_fields
    result_fields = {field.name for field in fields(UpgradeResult)}
    assert "candidate" not in result_fields


# ---------------------------------------------------------------------------
# 入场固定拒绝（构造同步、零预算交互）
# ---------------------------------------------------------------------------


def _agent_selection() -> RouteSelection:
    decision = RouteDecision(
        kind="route",
        task_type="concept_explanation",
        execution_complexity="complex",
        needs_exploration=True,
        risk_flags=[],
        suggested_path="agent",
        reason_codes=["requires_derivation"],
    )
    return route_from_classification(mode="concise", decision=decision)


def _expect_entry_code(code: str, build) -> SimpleWorkflowError:
    with pytest.raises(SimpleWorkflowError) as info:
        build()
    assert info.value.code == code, info.value
    return info.value


def test_entry_rejects_invalid_answer_mode() -> None:
    harness = _harness()
    before = _marks(harness.budget)
    for bad_mode in ("deep", "x", 1, None):
        # 选择值本身合法：本用例只针对入口的 mode 校验，不从选择值构造。
        error = _expect_entry_code(
            "answer_mode_invalid",
            lambda bad=bad_mode: _workflow(
                harness, mode=bad, selection=_simple_selection(mode="concise")
            ),
        )
        # 固定中文消息：不回显调用方原始输入。
        assert "deep" not in str(error)
        assert "answer_mode_invalid" not in str(error)
    assert _marks(harness.budget) == before


def test_entry_rejects_non_boolean_image_flag() -> None:
    harness = _harness()
    for bad_flag in (1, 0, "true", None):
        _expect_entry_code(
            "image_flag_invalid",
            lambda bad=bad_flag: _workflow(harness, has_image=bad),
        )


def test_entry_requires_sufficient_vision_state_when_image_present() -> None:
    harness = _harness()
    _expect_entry_code(
        "vision_analysis_insufficient",
        lambda: _workflow(harness, has_image=True, vision_state=None),
    )
    _expect_entry_code(
        "vision_analysis_insufficient",
        lambda: _workflow(harness, has_image=True, vision_state="insufficient"),
    )


def test_entry_rejects_vision_state_without_image() -> None:
    harness = _harness()
    _expect_entry_code(
        "vision_state_unexpected",
        lambda: _workflow(harness, has_image=False, vision_state="sufficient"),
    )


def test_entry_rejects_selection_that_is_not_a_simple_route() -> None:
    harness = _harness()
    _expect_entry_code(
        "simple_selection_invalid", lambda: _workflow(harness, selection=object())
    )
    _expect_entry_code(
        "simple_selection_invalid",
        lambda: _workflow(harness, selection=_agent_selection()),
    )
    # 模式不一致：入口模式与选路结论必须同源。
    _expect_entry_code(
        "simple_selection_invalid",
        lambda: _workflow(
            harness, mode="auto", selection=_simple_selection(mode="concise")
        ),
    )
    # classification 为 None：简单路径必须能复核到原始判别对象。
    _expect_entry_code(
        "simple_selection_invalid",
        lambda: _workflow(
            harness,
            selection=replace(_simple_selection(), classification=None),
        ),
    )


def test_entry_rejects_classification_that_cannot_be_rematerialized() -> None:
    harness = _harness()
    forged = replace(_simple_selection(), classification=SimpleNamespace(kind="route"))
    _expect_entry_code(
        "classification_invalid", lambda: _workflow(harness, selection=forged)
    )


# 同类型对象原地篡改：纯选路函数不设防，必须由入口的严格重物化拒绝。
def _tamper_all_safe_decision(**overrides: object) -> RouteDecision:
    """在一个本来全部安全的判别对象上原地改写指定字段（不重建对象）。"""
    decision = _simple_selection().classification
    assert decision is not None
    for name, value in overrides.items():
        setattr(decision, name, value)
    return decision


def test_entry_rejects_in_place_mutation_of_the_same_classification_type() -> None:
    harness = _harness()
    tampered = _tamper_all_safe_decision(execution_complexity="extreme")
    # 反证前提：既有纯选路函数用 == 比较枚举，被篡改的同类型对象仍会判成简单路径。
    assert (
        route_from_classification(mode="concise", decision=tampered).path
        == "simple_workflow"
    )
    selection = replace(_simple_selection(), classification=tampered)
    before = _marks(harness.budget)
    error = _expect_entry_code(
        "classification_invalid", lambda: _workflow(harness, selection=selection)
    )
    # 固定消息不回显被篡改的取值，入口拒绝也不产生任何预算交互。
    assert "extreme" not in str(error)
    assert _marks(harness.budget) == before


def test_entry_rejects_tampered_task_type_risk_flags_and_reason_contradiction() -> None:
    harness = _harness()
    for overrides in (
        {"task_type": "not_a_task"},
        {"needs_exploration": 1},
        {"risk_flags": ["not_a_flag"]},
        {"suggested_path": "shortcut"},
        # 全部安全字段成立却携带保守侧理由：理由组合自相矛盾。
        {"reason_codes": ["exploration_required"]},
        {"reason_codes": []},
    ):
        tampered = _tamper_all_safe_decision(**overrides)
        selection = replace(_simple_selection(), classification=tampered)
        error = _expect_entry_code(
            "classification_invalid",
            lambda selection=selection: _workflow(harness, selection=selection),
        )
        assert "not_a_task" not in str(error)
        assert "shortcut" not in str(error)


def test_entry_routes_on_the_rematerialized_decision_not_the_caller_object() -> None:
    harness = _harness()
    # 篡改成合法但保守的取值：重物化成功，随后按重建结果走纯选路规则（拒绝简单路径）。
    for overrides in (
        {"needs_exploration": True},
        {"suggested_path": "agent"},
        {"risk_flags": ["domain"]},
        {"execution_complexity": "complex"},
        {"task_type": "proof"},
    ):
        tampered = _tamper_all_safe_decision(**overrides)
        selection = replace(_simple_selection(), classification=tampered)
        _expect_entry_code(
            "simple_selection_invalid",
            lambda selection=selection: _workflow(harness, selection=selection),
        )


# 动态输出面安全（收口轮）：篡改正文不得经序列化警告、标准输出/错误或异常展示泄漏。
_WARNING_CANARY = "<SYNTHETIC-CANARY-9f3a>"


@pytest.mark.parametrize(
    "overrides",
    (
        pytest.param({"needs_exploration": _WARNING_CANARY}, id="bool-field-text"),
        pytest.param({"risk_flags": _WARNING_CANARY}, id="list-field-text"),
        pytest.param(
            {"risk_flags": {"flag": _WARNING_CANARY}}, id="list-field-container"
        ),
    ),
)
def test_entry_rejects_tampered_classification_without_serializer_leak(
    overrides: dict,
) -> None:
    """同类型篡改：除固定拒绝外，四类动态输出面都不得携带被篡改的正文。"""
    harness = _harness()
    tampered = _tamper_all_safe_decision(**overrides)
    selection = replace(_simple_selection(), classification=tampered)
    before = _marks(harness.budget)
    captured_out, captured_err = io.StringIO(), io.StringIO()
    with (
        warnings.catch_warnings(record=True) as caught,
        contextlib.redirect_stdout(captured_out),
        contextlib.redirect_stderr(captured_err),
    ):
        warnings.simplefilter("always")
        with pytest.raises(SimpleWorkflowError) as info:
            _workflow(harness, selection=selection)
        rendered = "".join(traceback.format_exception(info.value))
    # 固定错误码、零预算交互、零模型/工具调用照旧成立。
    assert info.value.code == "classification_invalid"
    assert _marks(harness.budget) == before
    assert harness.sdks["simple_generator"].requests == []
    stats = harness.executor.stats()
    assert stats.real_attempts == 0
    assert stats.evidence_count == 0
    # 四类动态输出面都不得携带合成正文（不是只查固定错误文本）。
    surface = {
        "warnings": " | ".join(f"{w.category.__name__}: {w.message}" for w in caught),
        "stdout": captured_out.getvalue(),
        "stderr": captured_err.getvalue(),
        "exception": f"{info.value!s} | {info.value!r} | {rendered}",
    }
    for name, text in surface.items():
        assert _WARNING_CANARY not in text, name
    # 局部安全序列化之后，该路径不再产生任何警告（不是"被过滤掉"）。
    assert caught == []


def test_legal_classification_keeps_zero_warnings_and_normal_construction() -> None:
    """正向对照：合法输入零警告、零输出、正常构造，安全序列化不误伤合法路径。"""
    harness = _harness()
    captured_out, captured_err = io.StringIO(), io.StringIO()
    with (
        warnings.catch_warnings(record=True) as caught,
        contextlib.redirect_stdout(captured_out),
        contextlib.redirect_stderr(captured_err),
    ):
        warnings.simplefilter("always")
        workflow = _workflow(harness)
    assert isinstance(workflow, SimpleWorkflow)
    assert caught == []
    assert captured_out.getvalue() == ""
    assert captured_err.getvalue() == ""


def test_entry_requires_exact_role_context_request() -> None:
    harness = _harness()
    _expect_entry_code(
        "simple_context_required", lambda: _workflow(harness, request=object())
    )


def test_entry_rejects_context_mismatches_and_illegal_frozen_structure() -> None:
    harness = _harness()
    base = _context_request()
    _expect_entry_code(
        "simple_context_mismatch",
        lambda: _workflow(harness, request=replace(base, role="solver")),
    )
    _expect_entry_code(
        "simple_context_mismatch",
        lambda: _workflow(harness, request=replace(base, system_prompt="别的提示词")),
    )
    # 入口明确有图，而请求上下文声称无视觉状态：两侧不一致。
    _expect_entry_code(
        "simple_context_mismatch",
        lambda: _workflow(
            harness, has_image=True, vision_state="sufficient", request=base
        ),
    )
    _expect_entry_code(
        "simple_context_mismatch",
        lambda: _workflow(harness, request=replace(base, materials=(("裸元组",),))),
    )
    _expect_entry_code(
        "simple_context_mismatch",
        lambda: _workflow(harness, request=replace(base, selected_evidence_ids=["ev-1"])),
    )
    _expect_entry_code(
        "simple_context_mismatch",
        lambda: _workflow(
            harness, request=replace(base, working_snapshot=SimpleNamespace(run_id=uuid4()))
        ),
    )


def test_entry_rejects_candidate_in_context_request_without_touching_it() -> None:
    harness = _harness()
    candidate = AnswerCandidate(content="不应进入简单路径的候选", evidence_ids=[])
    request = replace(_context_request(), candidate=candidate)
    before = _marks(harness.budget)
    error = _expect_entry_code(
        "simple_candidate_not_allowed", lambda: _workflow(harness, request=request)
    )
    assert request.candidate is candidate
    assert candidate.content == "不应进入简单路径的候选"
    assert _marks(harness.budget) == before
    assert harness.sdks["simple_generator"].requests == []
    # 固定消息不复制候选正文。
    assert "不应进入简单路径的候选" not in str(error)


def test_entry_requires_strict_model_client_type() -> None:
    harness = _harness()

    class _LookalikeClient:
        async def complete_structured(self, **kwargs):  # pragma: no cover - 不应被调用
            raise AssertionError("严格类型检查必须先于任何调用")

    _expect_entry_code(
        "simple_client_required",
        lambda: _workflow(harness, model_client=_LookalikeClient()),
    )


def test_entry_rejects_run_binding_mismatch() -> None:
    harness = _harness()
    other_run = uuid4()
    _expect_entry_code(
        "run_binding_mismatch", lambda: _workflow(harness, run_id=other_run)
    )
    # 同一运行编号但换一个预算实例：仍是绑定不一致。
    _expect_entry_code(
        "run_binding_mismatch",
        lambda: _workflow(harness, budget=_budget()),
    )


@pytest.mark.asyncio
async def test_entry_rejects_closed_run_binding() -> None:
    harness = _harness()
    await harness.executor.aclose()
    with pytest.raises(SimpleWorkflowError) as info:
        _workflow(harness)
    assert info.value.code == "run_binding_closed"
    assert harness.sdks["simple_generator"].requests == []


@pytest.mark.asyncio
async def test_second_execution_is_rejected_without_budget_interaction() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    workflow = _workflow(harness)
    result = await _run(workflow)
    assert isinstance(result, CheckedCandidateResult)
    after_first = _marks(harness.budget)
    with pytest.raises(SimpleWorkflowError) as info:
        await workflow.run()
    assert info.value.code == "workflow_already_executed"
    assert _marks(harness.budget) == after_first
    assert len(harness.sdks["simple_generator"].requests) == 1


# ---------------------------------------------------------------------------
# 一次性边界：入口复核同步、丢弃协程不占位、并发第二次拒绝
# ---------------------------------------------------------------------------


def test_construction_is_synchronous_with_zero_await() -> None:
    harness = _harness()
    # 同步语境（无事件循环）即可完成全部入口复核与冻结。
    workflow = _workflow(harness)
    assert isinstance(workflow, SimpleWorkflow)
    assert not asyncio.iscoroutinefunction(SimpleWorkflow.__init__)
    assert asyncio.iscoroutinefunction(SimpleWorkflow.run)
    assert harness.sdks["simple_generator"].requests == []
    assert _marks(harness.budget) == _marks(_budget())


@pytest.mark.asyncio
async def test_discarded_coroutine_does_not_consume_the_single_execution() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    workflow = _workflow(harness)
    pending = workflow.run()
    pending.close()  # 仅创建、从未调度：不算一次执行
    result = await _run(workflow)
    assert isinstance(result, CheckedCandidateResult)
    assert len(harness.sdks["simple_generator"].requests) == 1


@pytest.mark.asyncio
async def test_concurrent_second_execution_is_rejected_and_budget_untouched() -> None:
    reached = asyncio.Event()
    release = asyncio.Event()

    async def blocking(requests, kwargs):
        reached.set()
        await release.wait()
        return _response(content=_json(_candidate_payload()))

    harness = _harness(_scripted(blocking))
    workflow = _workflow(harness)
    first = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not first.done()
        before = _marks(harness.budget)
        with pytest.raises(SimpleWorkflowError) as info:
            await workflow.run()
        assert info.value.code == "workflow_already_executed"
        assert _marks(harness.budget) == before
    finally:
        release.set()
        result = await asyncio.wait_for(first, timeout=5)
    assert isinstance(result, CheckedCandidateResult)


# ---------------------------------------------------------------------------
# 上下文装配：单一请求、固定 Prompt、冻结来源
# ---------------------------------------------------------------------------


def _single_call(harness: _Harness) -> dict[str, object]:
    requests = harness.sdks["simple_generator"].requests
    assert len(requests) == 1
    return requests[0]


@pytest.mark.asyncio
async def test_run_uses_one_simple_generator_request_with_frozen_prompt() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    result = await _run(_workflow(harness))
    assert isinstance(result, CheckedCandidateResult)
    call = _single_call(harness)
    assert call["model"] == _FIXED_MODEL
    assert "tools" not in call
    texts = _request_texts(call)
    assert SIMPLE_WORKFLOW_SYSTEM_PROMPT in texts[0]
    joined = _joined_text(call)
    assert joined.count(_QUESTION) == 1
    assert joined.count(_JSON_INSTRUCTION_MARKER) == 1
    assert texts[-1].endswith(_expected_json_requirement())
    assert MATH_TOOL_CONTRACT in joined
    assert '图片ID、消息ID、运行ID、知识点ID和资料来源ID都不是工具证据编号' in joined
    assert '`candidate.evidence_ids` 必须是空数组 `[]`' in joined
    # 其它角色的传输保持原样未被使用。
    for role in ("classifier", "solver", "checker"):
        assert harness.sdks[role].requests == []


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("guidance_mode", "personalization_enabled", "expected"),
    [
        ("hint_first", True, "先给一个具体可操作的解题提示"),
        ("direct", True, "先给出结论，再解释关键步骤"),
        ("hint_first", False, None),
    ],
)
async def test_saved_guidance_reaches_the_simple_generator_sdk(
    guidance_mode: str, personalization_enabled: bool, expected: str | None
) -> None:
    profile = RuntimeLearningProfile(
        user_id=uuid4(),
        education_stage=None,
        grade_level=None,
        primary_subject=None,
        learning_goal=None,
        detail_level="standard",
        guidance_mode=guidance_mode,
        prefer_examples=False,
        prefer_formulas=False,
        prefer_visuals=False,
        proactive_correction=False,
        review_reminders=False,
        personalization_enabled=True,
        version=1,
    )
    context = replace(
        _runtime_context(profile=profile),
        personalization_enabled=personalization_enabled,
    )
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    result = await _run(_workflow(harness, context=context))
    assert isinstance(result, CheckedCandidateResult)

    text = _joined_text(_single_call(harness))
    if expected is None:
        assert "【引导方式】" not in text
    else:
        assert text.count("【引导方式】") == 1
        assert expected in text
        assert "学生本轮明确提出的讲解要求优先于此偏好" in text
        assert "直接给出结论与关键步骤" not in text


@pytest.mark.asyncio
async def test_mode_expression_rule_reaches_the_real_model_message_in_both_modes() -> None:
    """表达偏好按程序固定规则进入真实 SDK 请求消息，而不只是 handoff.mode。"""
    from agent.dual_path.simple_workflow_prompt import (
        SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES,
    )

    observed: dict[str, str] = {}
    for mode in ("auto", "concise"):
        harness = _harness(
            _scripted(_response(content=_json(_candidate_payload()))),
        )
        result = await _run(_workflow(harness, mode=mode))
        assert isinstance(result, CheckedCandidateResult)
        call = _single_call(harness)
        joined = _joined_text(call)
        rule = SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES[mode]
        observed[mode] = joined
        assert rule in joined, mode
        # 另一模式的文案不得混入。
        for other_mode, other_rule in SIMPLE_WORKFLOW_MODE_EXPRESSION_RULES.items():
            if other_mode != mode:
                assert other_rule not in joined, (mode, other_mode)
        # 检查门槛、风险标记与升级规则不因模式改变：JSON 要求仍逐字节按模式单源生成。
        assert _request_texts(call)[-1].endswith(_expected_json_requirement(mode))
        assert SIMPLE_WORKFLOW_SYSTEM_PROMPT in _request_texts(call)[0]
    # 两种模式的消息确实不同，差异只来自表达偏好段。
    assert observed["auto"] != observed["concise"]


@pytest.mark.asyncio
async def test_same_mismatched_equation_upgrades_in_both_modes() -> None:
    for mode in ("auto", "concise"):
        payload = _candidate_payload(checks=(_check_payload(claimed="2*x + 2"),))
        harness = _math_harness(payload)
        result = await _run(
            _workflow(
                harness,
                mode=mode,
                selection=_simple_selection(mode=mode, task_type="calculation"),
            )
        )
        assert isinstance(result, UpgradeResult), mode
        assert result.reason_codes == ("calculation_mismatch",), mode
        assert result.handoff.mode == mode
        assert result.handoff.calculation is not None
        assert result.handoff.calculation.items[0].matched is False


@pytest.mark.asyncio
async def test_request_materials_and_required_conditions_reach_the_prompt() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    request = _context_request(
        materials=(
            LabeledMaterial(text=f"教材摘录 {_CANARY}", source="unit-3", version="v2"),
        ),
        required_conditions=("只使用初中几何定义",),
    )
    await _run(_workflow(harness, request=request))
    joined = _joined_text(_single_call(harness))
    assert _CANARY in joined
    assert "unit-3" in joined
    assert "只使用初中几何定义" in joined


@pytest.mark.asyncio
async def test_current_turn_vision_analysis_reaches_generation_with_empty_history() -> None:
    question = build_vision_question(_QUESTION, dict(_VISION_ANALYSIS))
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    request = _context_request(question=question, vision_state="sufficient")
    result = await _run(
        _workflow(
            harness,
            has_image=True,
            vision_state="sufficient",
            request=request,
            question=question,
        )
    )
    assert isinstance(result, CheckedCandidateResult)
    joined = _joined_text(_single_call(harness))
    assert _QUESTION in joined
    assert "AB = AC" in joined
    assert "三角形可能为等腰" in joined
    assert VISION_EVIDENCE_RULES[:20] in joined


@pytest.mark.asyncio
async def test_upgrade_handoff_keeps_current_turn_vision_question_verbatim() -> None:
    question = build_vision_question(_QUESTION, dict(_VISION_ANALYSIS))
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload(reason="exploration_required"))))
    )
    request = _context_request(
        question=question,
        vision_state="sufficient",
        required_conditions=("保持图形条件",),
    )
    result = await _run(
        _workflow(
            harness,
            has_image=True,
            vision_state="sufficient",
            request=request,
            question=question,
        )
    )
    assert isinstance(result, UpgradeResult)
    sources = result.handoff.context_sources
    assert sources.effective_question == question
    assert VISION_EVIDENCE_RULES in sources.effective_question
    assert "AB = AC" in sources.effective_question
    assert sources.has_image is True
    assert sources.vision_state == "sufficient"
    assert sources.required_conditions == ("保持图形条件",)

    # 澄清继续变体：既有 build_clarification_question 组装出的有效题目同样逐字到达本轮调用并原样保留。
    clarified = build_clarification_question(
        source_question=_QUESTION,
        answer=f"补充回答 {_CANARY}",
        compact_analysis=dict(_VISION_ANALYSIS),
    )
    clarified_harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload(reason="exploration_required"))))
    )
    clarified_result = await _run(
        _workflow(
            clarified_harness,
            has_image=True,
            vision_state="sufficient",
            request=_context_request(
                question=clarified,
                vision_state="sufficient",
                required_conditions=("保持图形条件",),
            ),
            question=clarified,
        )
    )
    assert isinstance(clarified_result, UpgradeResult)
    clarified_sources = clarified_result.handoff.context_sources
    assert clarified_sources.effective_question == clarified
    assert "用户补充的澄清回答：" in clarified_sources.effective_question
    assert VISION_EVIDENCE_RULES in clarified_sources.effective_question
    clarified_joined = _joined_text(_single_call(clarified_harness))
    assert clarified in clarified_joined


@pytest.mark.asyncio
async def test_sufficient_marker_and_history_projection_do_not_fabricate_analysis() -> None:
    # 本轮只传普通题干，但历史投影自称 sufficient：层内不得据此声称当前分析存在。
    history = (
        RuntimeTurn(
            user_message=RuntimeMessage(
                id=uuid4(),
                sequence_number=1,
                role="user",
                content="上一轮",
                status="completed",
                created_at=_HISTORY_CREATED_AT,
            ),
            assistant_message=RuntimeMessage(
                id=uuid4(),
                sequence_number=2,
                role="assistant",
                content="上一轮回答",
                status="completed",
                created_at=_HISTORY_CREATED_AT,
            ),
            vision_context=RuntimeVisionContext(
                status="sufficient", compact_projection=_HISTORY_PROJECTION
            ),
        ),
    )
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload(reason="outside_simple_coverage"))))
    )
    request = _context_request(
        question=_QUESTION,
        context=_runtime_context(history=history),
        vision_state="sufficient",
    )
    result = await _run(
        _workflow(harness, has_image=True, vision_state="sufficient", request=request)
    )
    assert isinstance(result, UpgradeResult)
    frozen_question = result.handoff.context_sources.effective_question
    assert frozen_question == _QUESTION
    assert VISION_EVIDENCE_RULES not in frozen_question
    assert _HISTORY_PROJECTION not in frozen_question


@pytest.mark.asyncio
async def test_run_never_downloads_images_or_queries_stores() -> None:
    question = build_vision_question(_QUESTION, dict(_VISION_ANALYSIS))
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    reads: list[str] = []
    original_read = harness.executor.read_evidence

    async def counting_read(evidence_id: str):
        reads.append(evidence_id)
        return await original_read(evidence_id)

    harness.executor.read_evidence = counting_read  # type: ignore[method-assign]
    before = _marks(harness.budget)
    result = await _run(
        _workflow(
            harness,
            has_image=True,
            vision_state="sufficient",
            question=question,
            request=_context_request(question=question, vision_state="sufficient"),
        )
    )
    assert isinstance(result, CheckedCandidateResult)
    after = _marks(harness.budget)
    assert after[4] == before[4]  # tool_calls_started 增量 0
    assert reads == []
    stats = harness.executor.stats()
    assert stats.real_attempts == 0
    assert stats.evidence_count == 0


# ---------------------------------------------------------------------------
# 本地数学检查：强度、理由收集与真实验证器
# ---------------------------------------------------------------------------


def _math_harness(payload: dict, **harness_kwargs) -> _Harness:
    return _harness(
        _scripted(_response(content=_json(payload))), **harness_kwargs
    )


def _math_workflow(harness: _Harness) -> SimpleWorkflow:
    return _workflow(harness, selection=_simple_selection(task_type="calculation"))


class _SelectiveVerifier:
    """只在指定表达式上失败，其余转发真实 Sympy 验证器（不使用模型）。"""

    def __init__(self, failing: frozenset[str], *, raise_timeout_on: frozenset[str] = frozenset()) -> None:
        self._failing = failing
        self._timeouts = raise_timeout_on
        self._real = SympyCalculationStepVerifier()
        self.calls: list[str] = []

    async def verify(self, *, task, claimed_expression):
        self.calls.append(task.expression)
        if task.expression in self._timeouts:
            raise CalculationExecutionTimeout("本地计算超出剩余时间（测试替身）")
        if task.expression in self._failing:
            raise CalculationStepVerificationError("确定性计算无法完成（测试替身）")
        return await self._real.verify(task=task, claimed_expression=claimed_expression)


@pytest.mark.asyncio
async def test_all_matching_checks_produce_deterministic_report_and_one_tool_call() -> None:
    payload = _candidate_payload(
        checks=(
            _check_payload(),
            _check_payload(expression="3*y", claimed="6*y - 3*y"),
        )
    )
    harness = _math_harness(payload)
    before = _marks(harness.budget)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, CheckedCandidateResult)
    assert result.report.strength == "deterministic"
    assert result.report.checked_item_count == 2
    assert result.report.calculation_evidence_id is not None
    after = _marks(harness.budget)
    assert after[4] == before[4] + 1
    stats = harness.executor.stats()
    assert stats.evidence_count == 1
    assert stats.real_attempts == 1
    assert len(result.call_records) == 1


@pytest.mark.asyncio
async def test_candidate_without_checks_is_structure_strength_without_tool_call() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    before = _marks(harness.budget)
    result = await _run(_workflow(harness))
    assert isinstance(result, CheckedCandidateResult)
    assert result.report.strength == "structure"
    assert result.report.checked_item_count == 0
    assert result.report.calculation_evidence_id is None
    assert _marks(harness.budget)[4] == before[4]
    assert harness.executor.stats().real_attempts == 0


@pytest.mark.asyncio
async def test_mismatched_check_upgrades_with_calculation_mismatch() -> None:
    payload = _candidate_payload(
        checks=(_check_payload(claimed="2*x + 2"),),
    )
    harness = _math_harness(payload)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("calculation_mismatch",)
    handoff = result.handoff
    assert handoff.calculation is not None
    assert len(handoff.calculation.items) == 1
    assert handoff.calculation.items[0].matched is False
    assert handoff.calculation.items[0].computed_expression == "2*x + 1"
    assert handoff.unvalidated_candidate is not None
    assert handoff.unvalidated_candidate.content == "全等三角形是指能够完全重合的两个三角形。"
    assert handoff.candidate_marker == "not_passed_for_diagnostics_only"
    stats = harness.executor.stats()
    assert stats.real_attempts == 1
    assert stats.evidence_count == 1


@pytest.mark.asyncio
async def test_calculation_mismatch_upgrades_after_reading_back_real_evidence() -> None:
    """行为反证①：先读回真实完整证据并证明 calculate 已执行且判定不一致，再断言必须升级。"""
    payload = _candidate_payload(checks=(_check_payload(claimed="2*x + 2"),))
    harness = _math_harness(payload)
    probe = await harness.executor.execute(
        ToolCallIntent(
            tool_name="calculate",
            arguments={"tasks": [_check_payload(claimed="2*x + 2")]},
        ),
        purpose="verification",
    )
    assert probe.status == "ok"
    assert probe.evidence_id is not None
    evidence = await harness.executor.read_evidence(probe.evidence_id)
    assert evidence.tool_name == "calculate"
    real_payload = json.loads(evidence.payload_json)
    assert real_payload["tool"] == "calculate"
    assert real_payload["total_items"] == 1 and real_payload["failed_items"] == 0
    item = real_payload["items"][0]
    assert set(item) == {
        "index",
        "operation",
        "expression",
        "variable",
        "right_expression",
        "lower_bound",
        "upper_bound",
        "limit_point",
        "claimed_expression",
        "succeeded",
        "exact_result",
        "latex_result",
        "matched",
        "computed_expression",
        "requested_domain",
        "applicability_domain",
        "verified_domain",
    }
    assert item["expression"] == "2*x + 1"
    assert item["claimed_expression"] == "2*x + 2"
    assert item["succeeded"] is True
    assert item["matched"] is False
    assert item["computed_expression"] == "2*x + 1"
    assert item["requested_domain"] is None
    assert item["applicability_domain"] == "real"
    assert item["verified_domain"] == "real"
    # 真实工具已经执行且判定不一致：此后必须升级为 agent，不能发布候选。
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("calculation_mismatch",)
    assert result.handoff.calculation is not None
    assert result.handoff.calculation.items[0].matched is False


@pytest.mark.asyncio
async def test_failed_item_upgrades_with_calculation_not_completed() -> None:
    payload = _candidate_payload(
        checks=(
            _check_payload(),
            _check_payload(expression="1/0", claimed="1"),
        )
    )
    verifier = _SelectiveVerifier(frozenset({"1/0"}))
    harness = _math_harness(payload, verifier=verifier)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("calculation_not_completed",)
    assert verifier.calls == ["2*x + 1", "1/0"]
    assert result.handoff.calculation is not None
    items = result.handoff.calculation.items
    assert [item.succeeded for item in items] == [True, False]
    assert items[1].matched is None
    # 失败项不是"不一致"，也不写成有效事实。
    assert items[0].matched is True


@pytest.mark.asyncio
@pytest.mark.parametrize('claim', ['x=2', '[x=2]', "__import__('os')"])
async def test_real_unsafe_solution_claim_is_unverified_not_plumbing_failure(claim) -> None:
    payload = _candidate_payload(checks=(_check_payload(
        operation='solve', expression='3*x+2', right_expression='8', variable='x', claimed=claim,
    ),))
    harness = _math_harness(payload)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ('calculation_not_completed',)
    item = result.handoff.calculation.items[0]
    assert item.succeeded is False and item.matched is None
    assert harness.executor.stats().real_attempts == 1


@pytest.mark.asyncio
async def test_calculation_checks_spend_verification_quota_when_work_quota_is_protected() -> None:
    """核查用途准入：普通工具工作被核查保护量拒绝时，本轮数学核查仍然可用。"""
    payload = _candidate_payload(checks=(_check_payload(),))
    budget = _budget(
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=2,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        reserve=VerificationReserve(model_requests=0, tool_calls=1, tokens=0),
    )
    harness = _math_harness(payload, budget=budget)
    # 先消耗一个普通工具额度（不同批次的普通工具工作）：此后只剩受保护的核查份额。
    first = await harness.executor.execute(
        ToolCallIntent(
            tool_name="calculate",
            arguments={
                "tasks": [_check_payload(expression="4*x", claimed="2*x + 2*x")]
            },
        ),
        purpose="work",
    )
    assert first.status == "ok"
    with pytest.raises(RunBudgetError) as protected:
        await harness.executor.execute(
            ToolCallIntent(
                tool_name="calculate", arguments={"tasks": [_check_payload()]}
            ),
            purpose="work",
        )
    assert protected.value.code == "verification_reserve_protected"
    before = _marks(budget)
    result = await _run(_math_workflow(harness))
    # 核查用途按真实剩余额度准入：本轮数学核查成功且是全项通过。
    assert isinstance(result, CheckedCandidateResult)
    assert result.report.strength == "deterministic"
    assert result.report.checked_item_count == 1
    after = _marks(budget)
    assert after[4] == before[4] + 1  # 恰一次工具计量
    assert after[6] == before[6]  # 零新增核查轮次
    assert harness.executor.stats().evidence_count == 2


@pytest.mark.asyncio
async def test_calculation_checks_are_rejected_when_hard_tool_limit_is_exhausted() -> None:
    """总硬上限耗尽时核查同样拒绝：核查额度不赠送、不突破硬上限。"""
    payload = _candidate_payload(checks=(_check_payload(),))
    budget = _budget(
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=1,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        # 保护量为 0：本用例只暴露硬上限本身，不让核查保护量在更早的模型请求处抢先拒绝。
        reserve=VerificationReserve(model_requests=0, tool_calls=0, tokens=0),
    )
    harness = _math_harness(payload, budget=budget)
    # 同一运行内核查额度已被同一用途占用：硬上限只剩 0 个工具调用。
    reservation = budget.reserve_tool_call(purpose="verification")
    budget.confirm(reservation)
    before = _marks(budget)
    with pytest.raises(RunBudgetError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "tool_call_limit_reached"
    assert not isinstance(info.value, SimpleWorkflowError)
    assert _marks(budget)[4] == before[4]
    assert harness.executor.stats().real_attempts == 0


def _tamper_calculation_evidence(
    harness: _Harness,
    *,
    mutate_payload: object | None = None,
    mutate_evidence: object | None = None,
) -> None:
    """只篡改读取通道交出的数学证据：真实工具仍执行，本层校验被单独暴露。"""
    original = harness.executor.read_evidence

    async def wrapper(evidence_id: str) -> ToolEvidence:
        evidence = await original(evidence_id)
        if evidence.tool_name != "calculate":
            return evidence
        if mutate_payload is not None:
            payload = json.loads(evidence.payload_json)
            mutate_payload(payload)  # type: ignore[operator]
            text = json.dumps(payload, ensure_ascii=False)
            evidence = replace(
                evidence, payload_json=text, payload_bytes=len(text.encode("utf-8"))
            )
        if mutate_evidence is not None:
            evidence = mutate_evidence(evidence)  # type: ignore[operator]
        return evidence

    harness.executor.read_evidence = wrapper  # type: ignore[method-assign]


def _drop_item_key(key: str):
    def mutate(payload: dict) -> None:
        del payload["items"][0][key]

    return mutate


def _set_item_field(key: str, value: object):
    def mutate(payload: dict) -> None:
        payload["items"][0][key] = value

    return mutate


def _set_payload_field(key: str, value: object):
    def mutate(payload: dict) -> None:
        payload[key] = value

    return mutate


_FORGED_RECEIPT_CASES = (
    pytest.param(
        {"mutate_payload": _drop_item_key("computed_expression")},
        id="missing-result-field",
    ),
    pytest.param({"mutate_payload": _drop_item_key("variable")}, id="missing-task-field"),
    pytest.param(
        {"mutate_payload": _set_item_field("note", "extra")}, id="extra-field"
    ),
    pytest.param({"mutate_payload": _set_item_field("index", True)}, id="bool-index"),
    pytest.param({"mutate_payload": _set_payload_field("total_items", 1.0)}, id="float-total"),
    pytest.param({"mutate_payload": _set_payload_field("failed_items", False)}, id="bool-failed"),
    pytest.param(
        {"mutate_payload": _set_payload_field("failed_items", 3)}, id="failed-count-mismatch"
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("expression", "3*y")}, id="wrong-task"
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("claimed_expression", None)},
        id="wrong-claimed",
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("computed_expression", None)},
        id="success-without-recompute",
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("computed_expression", "")},
        id="success-with-empty-recompute",
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("matched", "true")}, id="string-verdict"
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("succeeded", 1)}, id="int-success-flag"
    ),
    pytest.param(
        {"mutate_payload": _set_payload_field("tool", "observe_image")}, id="wrong-tool"
    ),
    pytest.param(
        {"mutate_payload": _set_item_field("exact_result", "2*x + 1")},
        id="mixed-result-shape",
    ),
    pytest.param(
        {"mutate_payload": lambda payload: payload.update({"items": []})},
        id="empty-receipt",
    ),
    pytest.param(
        {"mutate_evidence": lambda evidence: replace(evidence, tool_name="observe_image")},
        id="evidence-tool-mismatch",
    ),
    pytest.param(
        {
            "mutate_evidence": lambda evidence: replace(
                evidence, evidence_id="ev-forged-000001"
            )
        },
        id="evidence-id-mismatch",
    ),
)


@pytest.mark.parametrize("mutation", _FORGED_RECEIPT_CASES)
@pytest.mark.asyncio
async def test_forged_calculation_receipts_never_yield_checked_candidate(
    mutation: dict,
) -> None:
    """伪造/残缺回执一律固定拒绝：不得把部分回执当成功，也不回显正文。"""
    payload = _candidate_payload(checks=(_check_payload(),))
    harness = _math_harness(payload)
    _tamper_calculation_evidence(harness, **mutation)
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "calculation_evidence_invalid"
    assert _CANARY not in str(info.value)
    assert "2*x" not in str(info.value)


@pytest.mark.asyncio
async def test_failed_item_with_forged_verdict_is_rejected() -> None:
    payload = _candidate_payload(
        checks=(
            _check_payload(),
            _check_payload(expression="1/0", claimed="1"),
        )
    )
    verifier = _SelectiveVerifier(frozenset({"1/0"}))
    harness = _math_harness(payload, verifier=verifier)

    def mutate(receipt: dict) -> None:
        failed_item = receipt["items"][1]
        assert failed_item["succeeded"] is False
        failed_item["matched"] = True  # 失败项伪造判定
        failed_item["computed_expression"] = "1"

    _tamper_calculation_evidence(harness, mutate_payload=mutate)
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "calculation_evidence_invalid"


@pytest.mark.asyncio
async def test_oversized_calculation_batch_fails_fixed_without_tool_call_or_regeneration() -> None:
    """合法候选的整批参数超过 8 KiB：固定拒绝，不拆批、不截断、不重生成、不转升级。"""
    long_body = "x" + "+x" * 400
    checks = tuple(
        _check_payload(
            expression=f"{long_body} + {index}", claimed=f"{long_body} + {index}"
        )
        for index in range(16)
    )
    payload = _candidate_payload(checks=checks)
    harness = _math_harness(payload)
    before = _marks(harness.budget)
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "calculation_batch_too_large"
    assert type(info.value) is SimpleWorkflowError  # 不是裸 ValidationError
    # 没有拆批重发、没有重新生成、没有工具计量。
    assert _marks(harness.budget)[4] == before[4]
    assert harness.executor.stats().real_attempts == 0
    assert len(harness.sdks["simple_generator"].requests) == 1


@pytest.mark.asyncio
async def test_math_task_without_checks_upgrades_with_required_calculation_missing() -> None:
    harness = _math_harness(_candidate_payload())
    before = _marks(harness.budget)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("required_calculation_missing",)
    assert result.handoff.calculation is None
    assert result.handoff.unvalidated_candidate is not None
    assert _marks(harness.budget)[4] == before[4]


@pytest.mark.asyncio
async def test_semantic_risk_flags_upgrade_even_when_all_checks_match() -> None:
    payload = _candidate_payload(
        checks=(_check_payload(),), risk_flags=("units",)
    )
    harness = _math_harness(payload)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("semantic_risk_flagged",)
    # 数值全对不抵扣语义风险：diagnostics 保留真实结果但候选不发布。
    assert result.handoff.calculation is not None
    assert result.handoff.calculation.items[0].matched is True


@pytest.mark.asyncio
async def test_reason_codes_are_collected_in_fixed_order_unique_and_uncapped() -> None:
    payload = _candidate_payload(
        checks=(
            _check_payload(claimed="2*x + 2"),
            _check_payload(expression="1/0", claimed="1"),
        ),
        risk_flags=("domain", "reference_ambiguity"),
    )
    verifier = _SelectiveVerifier(frozenset({"1/0"}))
    harness = _math_harness(payload, verifier=verifier)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == (
        "calculation_mismatch",
        "calculation_not_completed",
        "semantic_risk_flagged",
    )
    assert len(set(result.reason_codes)) == len(result.reason_codes)
    assert MAX_UPGRADE_REASON_CODES == 6
    assert len(result.reason_codes) <= MAX_UPGRADE_REASON_CODES
    declared = get_args(ProgramUpgradeReason)
    assert set(result.reason_codes) <= set(declared)
    assert declared == (
        "exploration_required",
        "outside_simple_coverage",
        "required_calculation_missing",
        "calculation_mismatch",
        "calculation_not_completed",
        "semantic_risk_flagged",
    )
    # 交接理由与 result 顶层理由同源同序。
    assert result.handoff.reason_codes == result.reason_codes


@pytest.mark.asyncio
async def test_strength_is_deterministic_exactly_when_checks_present_and_all_pass() -> None:
    passing = _math_harness(_candidate_payload(checks=(_check_payload(),)))
    accepted_with_checks = await _run(_math_workflow(passing))
    concept = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    accepted_without_checks = await _run(_workflow(concept))
    assert isinstance(accepted_with_checks, CheckedCandidateResult)
    assert isinstance(accepted_without_checks, CheckedCandidateResult)
    for result in (accepted_with_checks, accepted_without_checks):
        is_deterministic = result.report.strength == "deterministic"
        assert is_deterministic == (result.report.checked_item_count > 0)
        if is_deterministic:
            assert result.report.calculation_evidence_id is not None
        else:
            assert result.report.calculation_evidence_id is None
    assert accepted_with_checks.report.strength == "deterministic"
    assert accepted_without_checks.report.strength == "structure"


# ---------------------------------------------------------------------------
# 证据引用与计算证据逐项核对
# ---------------------------------------------------------------------------


def _spy_read_evidence(harness: _Harness) -> list[str]:
    calls: list[str] = []
    original = harness.executor.read_evidence

    async def wrapper(evidence_id: str):
        calls.append(evidence_id)
        return await original(evidence_id)

    harness.executor.read_evidence = wrapper  # type: ignore[method-assign]
    return calls


def _synthetic_evidence(
    evidence_id: str, *, sources: tuple[ToolSource, ...] = ()
) -> ToolEvidence:
    """读取通道替身：不触碰真实登记表，按给定来源返回合成证据。"""
    return ToolEvidence(
        evidence_id=evidence_id,
        tool_name="calculate",
        sequence=1,
        payload_json="{}",
        payload_bytes=2,
        sources=sources,
        excerpt="合成证据",
        excerpt_complete=True,
        omitted_items=0,
    )


@pytest.mark.asyncio
async def test_evidence_reference_outside_frozen_selection_is_rejected_without_io() -> None:
    payload = _candidate_payload(evidence_ids=("ev-unknown-000001",))
    harness = _harness(_scripted(_response(content=_json(payload))))
    reads = _spy_read_evidence(harness)
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_workflow(harness))
    assert info.value.code == "evidence_reference_invalid"
    assert reads == []
    assert harness.executor.stats().real_attempts == 0


@pytest.mark.asyncio
async def test_evidence_reference_not_readable_is_rejected() -> None:
    # 装配期读取正常（证据在冻结集合内、可装配），候选引用核对时读取通道失效：
    # 可读性缺口必须在核对阶段以固定码拒绝，不冒充分类失败。
    payload = _candidate_payload(evidence_ids=("ev-frozen-000001",))
    harness = _harness(_scripted(_response(content=_json(payload))))
    reads: list[str] = []

    async def flaky_read(evidence_id: str):
        reads.append(evidence_id)
        if len(reads) > 1:
            raise ToolReadError(
                "证据编号不存在或不属于本次运行。", code="tool_evidence_not_found"
            )
        return _synthetic_evidence(evidence_id)

    harness.executor.read_evidence = flaky_read  # type: ignore[method-assign]
    request = _context_request(selected_evidence_ids=("ev-frozen-000001",))
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_workflow(harness, request=request))
    assert info.value.code == "evidence_reference_invalid"
    assert len(reads) == 2  # 装配期一次、候选引用核对一次


@pytest.mark.asyncio
async def test_skill_guidance_evidence_cannot_back_a_candidate_claim() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    observation = await _load_skill(harness.executor, "algebra")
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    payload = _candidate_payload(evidence_ids=(observation.evidence_id,))
    harness.sdks["simple_generator"].handler = _scripted(
        _response(content=_json(payload))
    )
    request = _context_request(selected_evidence_ids=(observation.evidence_id,))
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(
            _workflow(harness, request=request, selected_skill_ids=("algebra",))
        )
    assert info.value.code == "evidence_reference_invalid"


@pytest.mark.asyncio
async def test_readable_calculation_evidence_reference_is_accepted() -> None:
    harness = _math_harness(_candidate_payload())
    intent = ToolCallIntent(
        tool_name="calculate",
        arguments={"tasks": [{"operation": "simplify", "expression": "2*x + 1"}]},
    )
    observation = await harness.executor.execute(intent, purpose="work")
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    referenced = observation.evidence_id
    evidence = await harness.executor.read_evidence(referenced)
    assert evidence.tool_name == "calculate"

    payload = _candidate_payload(
        checks=(_check_payload(),), evidence_ids=(referenced,)
    )
    harness.sdks["simple_generator"].handler = _scripted(
        _response(content=_json(payload))
    )
    request = _context_request(selected_evidence_ids=(referenced,))
    result = await _run(_workflow(harness, request=request, selection=_simple_selection(task_type="calculation")))
    assert isinstance(result, CheckedCandidateResult)
    # 引用通过不改变本地核查：报表引用的是本次运行新产生的批次证据。
    assert result.report.strength == "deterministic"
    assert result.report.calculation_evidence_id is not None
    assert result.report.calculation_evidence_id != referenced


def _tampered_reader(harness: _Harness, transform):
    original = harness.executor.read_evidence

    async def wrapper(evidence_id: str):
        real = await original(evidence_id)
        payload = transform(json.loads(real.payload_json))
        text = json.dumps(payload, ensure_ascii=False)
        return ToolEvidence(
            evidence_id=real.evidence_id,
            tool_name=real.tool_name,
            sequence=real.sequence,
            payload_json=text,
            payload_bytes=len(text.encode("utf-8")),
            sources=real.sources,
            excerpt=real.excerpt,
            excerpt_complete=real.excerpt_complete,
            omitted_items=real.omitted_items,
        )

    harness.executor.read_evidence = wrapper  # type: ignore[method-assign]
    return original


@pytest.mark.asyncio
async def test_calculation_payload_items_are_checked_against_frozen_batch() -> None:
    def bump_index(payload: dict) -> dict:
        payload["items"][0]["index"] = 2
        return payload

    harness = _math_harness(_candidate_payload(checks=(_check_payload(),)))
    _tampered_reader(harness, bump_index)
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "calculation_evidence_invalid"


@pytest.mark.asyncio
async def test_unreadable_calculation_payload_is_reported_as_unreadable() -> None:
    harness = _math_harness(_candidate_payload(checks=(_check_payload(),)))
    original = harness.executor.read_evidence

    async def broken(evidence_id: str):
        real = await original(evidence_id)
        return ToolEvidence(
            evidence_id=real.evidence_id,
            tool_name=real.tool_name,
            sequence=real.sequence,
            payload_json="不是 JSON",
            payload_bytes=len("不是 JSON".encode("utf-8")),
            sources=real.sources,
            excerpt=real.excerpt,
            excerpt_complete=real.excerpt_complete,
            omitted_items=real.omitted_items,
        )

    harness.executor.read_evidence = broken  # type: ignore[method-assign]
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "calculation_evidence_unreadable"


@pytest.mark.asyncio
async def test_batch_timeout_and_unavailable_surface_distinct_codes() -> None:
    verifier = _SelectiveVerifier(
        frozenset(), raise_timeout_on=frozenset({"2*x + 1"})
    )
    harness = _math_harness(_candidate_payload(checks=(_check_payload(),)), verifier=verifier)
    before = _marks(harness.budget)
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_math_workflow(harness))
    assert info.value.code == "calculation_tool_failed"
    after = _marks(harness.budget)
    assert after[4] == before[4] + 1
    stats = harness.executor.stats()
    assert stats.real_attempts == 1
    assert stats.evidence_count == 0

    harness2 = _math_harness(_candidate_payload(checks=(_check_payload(),)))

    async def unavailable_execute(intent, *, purpose):
        return ToolObservation(
            status="unavailable",
            code="tool_dependency_unavailable",
            replayed=False,
            evidence_id=None,
            excerpt=None,
            excerpt_complete=True,
            omitted_items=0,
            sources=(),
        )

    harness2.executor.execute = unavailable_execute  # type: ignore[method-assign]
    with pytest.raises(SimpleWorkflowError) as info2:
        await _run(_math_workflow(harness2))
    assert info2.value.code == "calculation_tool_unavailable"


@pytest.mark.asyncio
async def test_skill_source_marker_is_detected_from_source_type_too() -> None:
    # 读取通道返回的来源即使 kind 不是 skill，source_type=skill_guidance 也必须拒绝。
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    identifier = "algebra"
    reads: list[str] = []

    async def staged_reader(evidence_id: str) -> ToolEvidence:
        reads.append(evidence_id)
        if len(reads) == 1:
            # 装配期：无来源的事实证据，正常装配。
            return _synthetic_evidence(evidence_id)
        return _synthetic_evidence(
            evidence_id,
            sources=(
                ToolSource(
                    kind="course", identifier=identifier, source_type="skill_guidance"
                ),
            ),
        )

    harness.executor.read_evidence = staged_reader  # type: ignore[method-assign]
    payload = _candidate_payload(evidence_ids=("ev-frozen-000001",))
    harness.sdks["simple_generator"].handler = _scripted(
        _response(content=_json(payload))
    )
    request = _context_request(selected_evidence_ids=("ev-frozen-000001",))
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_workflow(harness, request=request))
    assert info.value.code == "evidence_reference_invalid"
    assert len(reads) == 2  # 装配期一次、候选引用核对一次


# ---------------------------------------------------------------------------
# 计量：一次物理尝试一次计费、失败不留悬空预留
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_success_charges_reported_usage_once_and_balances_in_flight() -> None:
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    before = _marks(harness.budget)
    await _run(_workflow(harness))
    after = _marks(harness.budget)
    assert after[0] == before[0] + 1  # model_requests_started
    assert after[1] == before[1]  # 预留全部收口
    assert after[2] == before[2] + 15  # charged_tokens
    assert after[3] == 0  # in_flight_tokens
    assert after[5] == before[5] + 1  # solver_turns_started
    assert after[6] == before[6]  # 本层不开始核查轮


@pytest.mark.asyncio
async def test_repeated_timeouts_exhaust_retry_and_settle_without_leaking() -> None:
    harness = _harness(_scripted(_timeout_error()))
    before = _marks(harness.budget)
    with pytest.raises(ModelClientError) as info:
        await _run(_workflow(harness))
    assert not isinstance(info.value, SimpleWorkflowError)
    assert len(harness.sdks["simple_generator"].requests) == 2  # 恰一次技术重试
    # 校准单次超时尝试的结清量（不写死与提示词长度相关的估算值）：
    # 另跑「超时→成功」，扣掉成功尝试按报告用量计入的 15。
    calibration = _harness(
        _scripted(_timeout_error(), _response(content=_json(_candidate_payload())))
    )
    await _run(_workflow(calibration))
    single = _marks(calibration.budget)[2] - 15
    assert single > 0
    after = _marks(harness.budget)
    # 超时尝试按其输入估算结清一次（任务 7 结算，原样保留），且无预留/在途残留。
    assert after[2] == before[2] + 2 * single
    assert after[1] == before[1]
    assert after[3] == 0


@pytest.mark.asyncio
async def test_format_repair_charges_each_attempt_once_and_recovers() -> None:
    harness = _harness(
        _scripted(
            _response(content="不是 JSON"),
            _response(content=_json(_candidate_payload())),
        )
    )
    before = _marks(harness.budget)
    result = await _run(_workflow(harness))
    assert isinstance(result, CheckedCandidateResult)
    assert len(harness.sdks["simple_generator"].requests) == 2
    after = _marks(harness.budget)
    assert after[0] == before[0] + 2
    assert after[2] == before[2] + 30
    assert after[3] == 0
    assert after[5] == before[5] + 1  # 修复不新开解题轮


@pytest.mark.asyncio
async def test_technical_timeout_triggers_exactly_one_retry() -> None:
    harness = _harness(
        _scripted(
            _timeout_error(),
            _response(content=_json(_candidate_payload())),
        )
    )
    before = _marks(harness.budget)
    result = await _run(_workflow(harness))
    assert isinstance(result, CheckedCandidateResult)
    assert len(harness.sdks["simple_generator"].requests) == 2
    after = _marks(harness.budget)
    assert after[0] == before[0] + 2
    # 成功尝试按报告用量计 15；超时尝试另行按其输入估算结清（任务 7 结算，不是零结算）。
    settled = after[2] - before[2] - 15
    assert settled > 0
    assert after[1] == before[1]  # 预留全部收口
    assert after[3] == 0


@pytest.mark.asyncio
async def test_terminal_budget_states_propagate_unwrapped() -> None:
    closed = _harness()
    closed.budget.close()
    with pytest.raises(RunBudgetError) as info:
        await _run(_workflow(closed))
    assert info.value.code == "budget_closed"
    assert not isinstance(info.value, SimpleWorkflowError)
    assert closed.sdks["simple_generator"].requests == []

    clock = _Clock()
    expired = _harness(clock=clock)
    clock.value = 1_001.0
    with pytest.raises(RunBudgetError) as info2:
        await _run(_workflow(expired))
    assert info2.value.code == "deadline_reached"
    assert expired.sdks["simple_generator"].requests == []


@pytest.mark.asyncio
async def test_token_overdraft_surfaces_as_budget_error_after_charge() -> None:
    limits = RunBudgetLimits(
        max_solver_turns=12,
        max_model_requests=6,
        max_tool_calls=4,
        max_verification_turns=3,
        max_total_tokens=20_000,
    )
    budget = _budget(
        limits=limits,
        reserve=VerificationReserve(model_requests=0, tool_calls=0, tokens=0),
    )
    harness = _harness(
        _scripted(
            _response(
                content=_json(_candidate_payload()),
                usage=_usage(
                    prompt_tokens=55_000, completion_tokens=5_000, total_tokens=60_000
                ),
            )
        ),
        budget=budget,
    )
    with pytest.raises(RunBudgetError) as info:
        await _run(_workflow(harness))
    assert info.value.code == "token_overdrawn"
    assert not isinstance(info.value, SimpleWorkflowError)
    # 同一锁定预算上再叠加绑定关闭：预算终态仍然优先，不被绑定错误覆盖。
    _force_binding(harness, closed=True)
    with pytest.raises(RunBudgetError) as info2:
        _workflow(harness)
    assert info2.value.code == "token_overdrawn"
    assert not isinstance(info2.value, SimpleWorkflowError)


# ---------------------------------------------------------------------------
# 终态优先级：预算终态一律先于运行绑定终态
# ---------------------------------------------------------------------------


def _force_binding(
    harness: _Harness, *, closed: bool | None = None, run_id: UUID | None = None
) -> None:
    """只改执行器的只读绑定视图（不改预算终态）：用于构造两类终态同时成立。"""
    original = harness.executor.trusted_run_binding

    def wrapper():
        binding = original()
        return replace(
            binding,
            closed=binding.closed if closed is None else closed,
            run_id=binding.run_id if run_id is None else run_id,
        )

    harness.executor.trusted_run_binding = wrapper  # type: ignore[method-assign]


def test_entry_budget_closed_precedes_binding_closed_and_mismatch() -> None:
    budget = _budget()
    harness = _harness(budget=budget)
    budget.close()
    _force_binding(harness, closed=True)
    with pytest.raises(RunBudgetError) as closed_info:
        _workflow(harness)
    assert closed_info.value.code == "budget_closed"
    _force_binding(harness, closed=False, run_id=uuid4())
    with pytest.raises(RunBudgetError) as mismatch_info:
        _workflow(harness)
    assert mismatch_info.value.code == "budget_closed"


def test_entry_deadline_precedes_binding_closed() -> None:
    clock = _Clock()
    budget = _budget(clock=clock, deadline=10.0)
    harness = _harness(budget=budget, clock=clock)
    _force_binding(harness, closed=True)
    clock.value = 50.0
    with pytest.raises(RunBudgetError) as info:
        _workflow(harness)
    assert info.value.code == "deadline_reached"
    # 未过期时绑定关闭仍然如实报告（终态优先级不掩盖绑定终态）。
    clock.value = 1.0
    _expect_entry_code("run_binding_closed", lambda: _workflow(harness))


def test_binding_closed_still_reported_when_budget_is_live() -> None:
    harness = _harness()
    _force_binding(harness, closed=True)
    error = _expect_entry_code("run_binding_closed", lambda: _workflow(harness))
    assert type(error) is SimpleWorkflowError
    _force_binding(harness, closed=False, run_id=uuid4())
    _expect_entry_code("run_binding_mismatch", lambda: _workflow(harness))


@pytest.mark.asyncio
async def test_upgrade_wait_failure_prefers_terminal_state_closed_during_wait() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload()))), wire_skill=False
    )
    original = harness.executor.upgrade_execution_path

    async def closing_wrapper(target: str) -> str:
        try:
            return await original(target)
        except ValueError:
            # 等待失败的同时预算被关闭：终态必须优先于本层故障码。
            harness.budget.close()
            raise

    harness.executor.upgrade_execution_path = closing_wrapper  # type: ignore[method-assign]
    with pytest.raises(RunBudgetError) as info:
        await _run(_workflow(harness))
    assert info.value.code == "budget_closed"
    assert not isinstance(info.value, SimpleWorkflowError)


@pytest.mark.asyncio
async def test_unwired_upgrade_path_still_reports_its_own_fixed_code() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload()))), wire_skill=False
    )
    with pytest.raises(SimpleWorkflowError) as info:
        await _run(_workflow(harness))
    assert info.value.code == "upgrade_path_unavailable"
    assert not isinstance(info.value, RunBudgetError)


@pytest.mark.asyncio
async def test_evidence_read_failure_prefers_terminal_state_closed_during_read() -> None:
    """核对阶段读取失败且同时被关闭：终态必须优先于 evidence_reference_invalid。"""
    payload = _candidate_payload(evidence_ids=("ev-frozen-000001",))
    harness = _harness(_scripted(_response(content=_json(payload))))
    reads: list[str] = []

    async def closing_read(evidence_id: str):
        reads.append(evidence_id)
        if len(reads) > 1:
            # 装配期读取先成功；候选引用核对时的读取失败同时预算被关闭。
            harness.budget.close()
            raise ToolReadError(
                "证据编号不存在或不属于本次运行。", code="tool_evidence_not_found"
            )
        return _synthetic_evidence(evidence_id)

    harness.executor.read_evidence = closing_read  # type: ignore[method-assign]
    request = _context_request(selected_evidence_ids=("ev-frozen-000001",))
    with pytest.raises(RunBudgetError) as info:
        await _run(_workflow(harness, request=request))
    assert info.value.code == "budget_closed"
    assert not isinstance(info.value, SimpleWorkflowError)
    assert len(reads) == 2  # 装配期一次、候选引用核对一次


@pytest.mark.asyncio
async def test_context_assembly_read_failure_prefers_terminal_state_closed() -> None:
    """装配期读取失败且同时被关闭：终态同样优先，且不新增本层故障码。"""
    payload = _candidate_payload(evidence_ids=("ev-frozen-000001",))
    harness = _harness(_scripted(_response(content=_json(payload))))

    async def closing_read(evidence_id: str):
        harness.budget.close()
        raise ToolReadError(
            "证据编号不存在或不属于本次运行。", code="tool_evidence_not_found"
        )

    harness.executor.read_evidence = closing_read  # type: ignore[method-assign]
    request = _context_request(selected_evidence_ids=("ev-frozen-000001",))
    with pytest.raises(RunBudgetError) as info:
        await _run(_workflow(harness, request=request))
    assert info.value.code == "budget_closed"
    assert not isinstance(info.value, SimpleWorkflowError)


@pytest.mark.asyncio
async def test_context_assembly_read_failure_stays_the_assembly_failure() -> None:
    """非终态时本层不翻译装配层故障：原样保留 ToolReadError，不冒充满分固定码。"""
    payload = _candidate_payload(evidence_ids=("ev-frozen-000001",))
    harness = _harness(_scripted(_response(content=_json(payload))))

    async def broken_read(evidence_id: str):
        raise ToolReadError(
            "证据编号不存在或不属于本次运行。", code="tool_evidence_not_found"
        )

    harness.executor.read_evidence = broken_read  # type: ignore[method-assign]
    request = _context_request(selected_evidence_ids=("ev-frozen-000001",))
    with pytest.raises(ToolReadError) as info:
        await _run(_workflow(harness, request=request))
    assert info.value.code == "tool_evidence_not_found"
    assert not isinstance(info.value, (SimpleWorkflowError, RunBudgetError))


@pytest.mark.asyncio
async def test_calculation_evidence_read_failure_prefers_terminal_state_closed() -> None:
    payload = _candidate_payload(checks=(_check_payload(),))
    harness = _math_harness(payload)
    original = harness.executor.read_evidence
    closed = False

    async def closing_reader(evidence_id: str) -> ToolEvidence:
        nonlocal closed
        evidence = await original(evidence_id)
        if evidence.tool_name == "calculate" and not closed:
            closed = True
            # 读取通道失败的同时预算被关闭：终态必须优先于本层故障码。
            harness.budget.close()
            raise ToolReadError(
                "读取通道不可用（测试替身）", code="tool_evidence_not_found"
            )
        return evidence

    harness.executor.read_evidence = closing_reader  # type: ignore[method-assign]
    with pytest.raises(RunBudgetError) as info:
        await _run(_math_workflow(harness))
    assert closed is True
    assert info.value.code == "budget_closed"
    assert not isinstance(info.value, SimpleWorkflowError)


# ---------------------------------------------------------------------------
# 升级交接与所有权：同一预算/执行器、路径恰一次、快照冻结
# ---------------------------------------------------------------------------


def _spy_path_upgrade(harness: _Harness) -> list[str]:
    calls: list[str] = []
    original = harness.executor.upgrade_execution_path

    async def wrapper(target: str) -> str:
        calls.append(target)
        return await original(target)

    harness.executor.upgrade_execution_path = wrapper  # type: ignore[method-assign]
    return calls


@pytest.mark.asyncio
async def test_model_upgrade_rebinds_path_once_and_keeps_ownership() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload(reason="exploration_required"))))
    )
    observation = await _load_skill(harness.executor, "algebra")
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    first_evidence_id = observation.evidence_id
    first_evidence = await harness.executor.read_evidence(first_evidence_id)
    first_version = json.loads(first_evidence.payload_json)["version"]
    calls = _spy_path_upgrade(harness)
    result = await _run(_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("exploration_required",)
    handoff = result.handoff
    assert handoff.run_id == harness.run_id
    assert handoff.mode == "concise"
    assert handoff.budget is harness.budget
    assert handoff.executor is harness.executor
    assert handoff.unvalidated_candidate is None
    assert handoff.calculation is None
    # 升级后接收方必须能通过 handoff.executor 实际加载第二份不同 Skill：
    # 这是"升级确实发生"的行为断言，先于快照与任何代理计数断言。
    second = await _load_skill(handoff.executor, "geometry")
    assert second.status == "ok"
    assert second.evidence_id is not None
    snapshot = await handoff.executor.snapshot_loaded_skills()
    assert snapshot is not None and snapshot.path == "agent"
    assert [item.skill_id for item in snapshot.loaded] == ["algebra", "geometry"]
    # 原 Skill 的版本与证据保留：第一份的版本仍与快照一致、证据仍可读回。
    assert snapshot.loaded[0].skill_id == "algebra"
    assert snapshot.loaded[0].version == first_version
    assert snapshot.loaded[0].evidence_id == first_evidence_id
    reread = await harness.executor.read_evidence(first_evidence_id)
    assert json.loads(reread.payload_json) == json.loads(first_evidence.payload_json)
    # 交接包冻结升级当时的技能快照：不随后续加载改变，仍只有第一份。
    assert handoff.skill_state_snapshot is not None
    assert handoff.skill_state_snapshot.path == "agent"
    assert [item.skill_id for item in handoff.skill_state_snapshot.loaded] == ["algebra"]
    assert handoff.skill_state_snapshot.loaded[0].version == first_version
    # 代理计数断言放在行为断言之后：升级入口恰好调用一次且目标是 agent。
    assert calls == ["agent"]


@pytest.mark.asyncio
async def test_unupgraded_simple_path_still_rejects_the_second_skill() -> None:
    """未升级的简单路径仍只允许一份 Skill：第二份在容量处被拒。"""
    harness = _harness(_scripted(_response(content=_json(_candidate_payload()))))
    assert (await _load_skill(harness.executor, "algebra")).status == "ok"
    second = await _load_skill(harness.executor, "geometry")
    assert second.status != "ok"
    assert second.code == "tool_access_denied"
    snapshot = await harness.executor.snapshot_loaded_skills()
    assert snapshot is not None and snapshot.path == "simple_workflow"
    assert [item.skill_id for item in snapshot.loaded] == ["algebra"]


@pytest.mark.asyncio
async def test_handoff_budget_rejects_request_beyond_real_remaining_quota() -> None:
    """交接预算真实剩余额度：先消耗原额度，再申请超过剩余额度必须被拒。"""
    clock = _Clock()
    budget = _budget(
        clock=clock,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=1,
            max_tool_calls=1,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        reserve=VerificationReserve(model_requests=0, tool_calls=0, tokens=0),
    )
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload()))), budget=budget, clock=clock
    )
    result = await _run(_workflow(harness))
    assert isinstance(result, UpgradeResult)
    handoff = result.handoff
    assert handoff.budget is harness.budget
    before = handoff.budget.snapshot()
    assert before.model_requests_started == 1  # 原额度已被本次生成消耗
    with pytest.raises(RunBudgetError) as info:
        handoff.budget.reserve_model_request(
            purpose="work",
            estimate=ModelTokenEstimate(input_tokens=8, output_reserve_tokens=8),
        )
    assert info.value.code == "model_request_limit_reached"
    after = handoff.budget.snapshot()
    # 计数与 token 不归零、预留不残留、期限不重置。
    assert after.model_requests_started == before.model_requests_started
    assert after.tool_calls_started == before.tool_calls_started
    assert after.charged_tokens == before.charged_tokens
    assert after.model_requests_reserved == before.model_requests_reserved
    assert after.in_flight_tokens == 0
    clock.value += 10.0
    moved = handoff.budget.snapshot()
    assert moved.seconds_remaining == before.seconds_remaining - 10.0


@pytest.mark.asyncio
async def test_program_upgrade_freezes_snapshot_and_context_sources() -> None:
    payload = _candidate_payload(
        checks=(_check_payload(claimed="2*x + 2"),),
        evidence_ids=(),
    )
    harness = _math_harness(payload)
    request = _context_request(
        selected_evidence_ids=(),
        selected_skill_ids=(),
        materials=(LabeledMaterial(text="资料正文", source="unit-1"),),
        required_conditions=("必须说明定义域",),
    )
    result = await _run(
        _workflow(
            harness, request=request, selection=_simple_selection(task_type="calculation")
        )
    )
    assert isinstance(result, UpgradeResult)
    handoff = result.handoff
    assert handoff.reason_codes == ("calculation_mismatch",)
    assert handoff.budget_snapshot == harness.budget.snapshot()
    sources = handoff.context_sources
    assert sources.effective_question == _QUESTION
    assert sources.required_conditions == ("必须说明定义域",)
    assert [material.text for material in sources.materials] == ["资料正文"]
    assert sources.selected_evidence_ids == ()
    assert handoff.unvalidated_candidate is not None
    assert handoff.calculation is not None
    assert handoff.calculation.items[0].claimed_expression == "2*x + 2"
    # 升级不新建执行器：交接指向同一实例。
    assert handoff.executor is harness.executor


@pytest.mark.asyncio
async def test_clarification_returns_result_without_path_upgrade_or_candidate() -> None:
    harness = _harness(_scripted(_response(content=_json(_clarification_payload()))))
    calls = _spy_path_upgrade(harness)
    result = await _run(_workflow(harness))
    assert isinstance(result, ClarificationResult)
    assert result.clarification.question == "请补充题目中『它』所指的对象。"
    assert result.clarification.missing_information == ["必要指代对象"]
    assert calls == []
    assert len(result.call_records) == 1
    result_fields = {field.name for field in fields(ClarificationResult)}
    assert "candidate" not in result_fields


@pytest.mark.asyncio
async def test_upgrade_call_records_and_versions_are_frozen_identifiers() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload(reason="outside_simple_coverage"))))
    )
    result = await _run(_workflow(harness))
    assert isinstance(result, UpgradeResult)
    handoff = result.handoff
    assert len(handoff.call_records) == 1
    record = handoff.call_records[0]
    assert record.role == "simple_generator"
    assert record.model == _FIXED_MODEL
    assert record.prompt_version == SIMPLE_WORKFLOW_PROMPT_VERSION
    assert record.schema_version == SIMPLE_WORKFLOW_SCHEMA_VERSION
    assert record.config_version == "run-config.1"


# ---------------------------------------------------------------------------
# 取消责任：原样传播、恰一次关闭、不重复收口、不挂起
# ---------------------------------------------------------------------------


class _BudgetSpy:
    """记录预算公开方法的调用（按预留对象身份区分），不改预算语义。"""

    def __init__(self, budget: RunBudget) -> None:
        # 保活预留对象：不靠 id()（对象释放后地址可能被下一次预留复用）。
        self.calls: list[tuple[str, object]] = []
        self.confirm_ids: list[object] = []
        self.settle_release_ids: list[object] = []
        self.close_calls = 0
        self._budget = budget
        for name in ("confirm", "settle_model_request", "release"):
            original = getattr(budget, name)

            def make(original=original, name=name):
                def wrapper(*args, **kwargs):
                    reservation = args[0] if args else None
                    self.calls.append((name, reservation))
                    if name == "confirm":
                        self.confirm_ids.append(reservation)
                    else:
                        self.settle_release_ids.append(reservation)
                    return original(*args, **kwargs)

                return wrapper

            setattr(budget, name, make())
        close_original = budget.close

        def close_wrapper(*args, **kwargs):
            self.close_calls += 1
            return close_original(*args, **kwargs)

        budget.close = close_wrapper

    def in_flight_windings(self, reservation: object) -> int:
        return sum(
            1
            for name, held in self.calls
            if held is reservation and name != "confirm"
        )

    def confirms(self, reservation: object) -> int:
        return sum(
            1
            for name, held in self.calls
            if held is reservation and name == "confirm"
        )


def _assert_after_cancel(
    spy: _BudgetSpy,
    harness: _Harness,
    *,
    charged_at_cancel: int,
    in_flight_at_cancel: int,
    last_reservation: object,
) -> None:
    snapshot = harness.budget.snapshot()
    assert snapshot.is_closed is True
    # 已发生计量保留（不回退）；取消时在途的预留恰一次结清为已计量（任务 7 结算，原样保留）。
    assert snapshot.charged_tokens == charged_at_cancel + in_flight_at_cancel
    assert spy.confirms(last_reservation) == 1  # 本层不重复确认
    assert spy.in_flight_windings(last_reservation) <= 1  # 在途请求至多一次收口
    assert spy.close_calls == 1  # 本层恰一次关闭
    assert snapshot.in_flight_tokens == 0


@pytest.mark.asyncio
async def test_cancellation_during_model_request_propagates_and_closes_budget_once() -> None:
    reached = asyncio.Event()
    release = asyncio.Event()

    async def blocking(requests, kwargs):
        reached.set()
        await release.wait()
        return _response(content=_json(_candidate_payload()))

    harness = _harness(_scripted(_response(content="不是 JSON"), blocking))
    spy = _BudgetSpy(harness.budget)
    workflow = _workflow(harness)
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not task.done()  # 屏障到达点正面证明
        snapshot_at_cancel = harness.budget.snapshot()
        assert snapshot_at_cancel.charged_tokens == 15  # 前一次尝试的用量已计费
        assert snapshot_at_cancel.in_flight_tokens > 0  # 被取消的这次尝试仍在途
        last_reservation = spy.confirm_ids[-1]
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        await asyncio.gather(task, return_exceptions=True)
    assert len(harness.sdks["simple_generator"].requests) == 2
    _assert_after_cancel(
        spy,
        harness,
        charged_at_cancel=snapshot_at_cancel.charged_tokens,
        in_flight_at_cancel=snapshot_at_cancel.in_flight_tokens,
        last_reservation=last_reservation,
    )


@pytest.mark.asyncio
async def test_cancellation_while_queued_for_tool_lock_still_closes_budget() -> None:
    held = asyncio.Event()
    release = asyncio.Event()

    class _BlockingVerifier:
        def __init__(self) -> None:
            self._real = SympyCalculationStepVerifier()
            self.invocations: list[str] = []

        async def verify(self, *, task, claimed_expression):
            self.invocations.append(claimed_expression)
            held.set()
            await release.wait()
            return await self._real.verify(
                task=task, claimed_expression=claimed_expression
            )

    verifier = _BlockingVerifier()
    harness = _math_harness(
        _candidate_payload(checks=(_check_payload(),)), verifier=verifier
    )
    spy = _BudgetSpy(harness.budget)
    # 背景计算带声称表达式：替身在锁内被阻塞，执行锁确实由背景调用占住。
    background = asyncio.ensure_future(
        harness.executor.execute(
            ToolCallIntent(
                tool_name="calculate",
                arguments={
                    "tasks": [
                        {
                            "operation": "simplify",
                            "expression": "9*x",
                            "claimed_expression": "9*x",
                        }
                    ]
                },
            ),
            purpose="work",
        )
    )
    workflow = _workflow(harness, selection=_simple_selection(task_type="calculation"))
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(held.wait(), timeout=5)
        for _ in range(10):
            await asyncio.sleep(0)
        # 到达证明：锁的持有者是背景调用（替身收到的正是它的声称表达式）；
        # 工作流既未发出模型请求、也没有真实工具尝试 → 只能排队在锁等待上。
        assert not task.done()
        assert verifier.invocations == ["9*x"]
        assert harness.executor.stats().real_attempts == 1
        assert len(harness.sdks["simple_generator"].requests) == 0
        snapshot_at_cancel = harness.budget.snapshot()
        assert snapshot_at_cancel.charged_tokens == 0
        assert snapshot_at_cancel.in_flight_tokens == 0
        last_reservation = spy.confirm_ids[-1]
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        results = await asyncio.gather(task, background, return_exceptions=True)
    # 预算被关闭后，仍在执行的背景任务在下个检查点以预算错误收场（不挂起）。
    assert isinstance(results[1], RunBudgetError)
    _assert_after_cancel(
        spy,
        harness,
        charged_at_cancel=snapshot_at_cancel.charged_tokens,
        in_flight_at_cancel=snapshot_at_cancel.in_flight_tokens,
        last_reservation=last_reservation,
    )


@pytest.mark.asyncio
async def test_cancellation_while_waiting_for_evidence_read_closes_budget() -> None:
    reached = asyncio.Event()
    release = asyncio.Event()
    harness = _harness()
    # 真实可读证据：先由同一执行器产生，再同时作为冻结集合与候选引用。
    intent = ToolCallIntent(
        tool_name="calculate",
        arguments={"tasks": [{"operation": "simplify", "expression": "2*x + 1"}]},
    )
    observation = await harness.executor.execute(intent, purpose="work")
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    referenced = observation.evidence_id
    harness.sdks["simple_generator"].handler = _scripted(
        _response(content=_json(_candidate_payload(evidence_ids=(referenced,))))
    )
    original = harness.executor.read_evidence
    reads: list[str] = []

    async def blocking_read(evidence_id: str):
        reads.append(evidence_id)
        # 只有模型调用已经计费之后的读取才阻塞：装配期的读取原样放行。
        if harness.budget.snapshot().charged_tokens > 0:
            reached.set()
            await release.wait()
        return await original(evidence_id)

    harness.executor.read_evidence = blocking_read  # type: ignore[method-assign]
    request = _context_request(selected_evidence_ids=(referenced,))
    spy = _BudgetSpy(harness.budget)
    workflow = _workflow(harness, request=request)
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not task.done()  # 到达证明：阻塞发生在候选引用核对阶段
        snapshot_at_cancel = harness.budget.snapshot()
        assert snapshot_at_cancel.charged_tokens == 15  # 模型请求的用量已计费
        assert snapshot_at_cancel.in_flight_tokens == 0  # 该请求已结算，无在途
        assert reads.count(referenced) == 2  # 装配期一次、候选引用核对一次
        last_reservation = spy.confirm_ids[-1]
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        await asyncio.gather(task, return_exceptions=True)
    _assert_after_cancel(
        spy,
        harness,
        charged_at_cancel=snapshot_at_cancel.charged_tokens,
        in_flight_at_cancel=snapshot_at_cancel.in_flight_tokens,
        last_reservation=last_reservation,
    )


@pytest.mark.asyncio
async def test_cancellation_during_path_upgrade_closes_budget() -> None:
    reached = asyncio.Event()
    release = asyncio.Event()
    harness = _harness(
        _scripted(_response(content=_json(_upgrade_payload(reason="exploration_required"))))
    )
    original = harness.executor.upgrade_execution_path

    async def blocking_upgrade(target: str) -> str:
        reached.set()
        await release.wait()
        return await original(target)

    harness.executor.upgrade_execution_path = blocking_upgrade  # type: ignore[method-assign]
    spy = _BudgetSpy(harness.budget)
    workflow = _workflow(harness)
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not task.done()
        snapshot_at_cancel = harness.budget.snapshot()
        assert snapshot_at_cancel.charged_tokens == 15  # 模型请求的用量已计费
        assert snapshot_at_cancel.in_flight_tokens == 0  # 该请求已结算，无在途
        last_reservation = spy.confirm_ids[-1]
        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        await asyncio.gather(task, return_exceptions=True)
    _assert_after_cancel(
        spy,
        harness,
        charged_at_cancel=snapshot_at_cancel.charged_tokens,
        in_flight_at_cancel=snapshot_at_cancel.in_flight_tokens,
        last_reservation=last_reservation,
    )


# ---------------------------------------------------------------------------
# 候选隔离：屏障后突变不得影响结果
# ---------------------------------------------------------------------------


def _wrap_client_value_barrier(
    harness: _Harness, holder: list, reached: asyncio.Event, release: asyncio.Event
) -> None:
    original = harness.client.complete_structured

    async def wrapper(*args, **kwargs):
        result = await original(*args, **kwargs)
        holder.append(result.value)
        reached.set()
        await release.wait()
        return result

    harness.client.complete_structured = wrapper  # type: ignore[method-assign]


@pytest.mark.asyncio
async def test_accepted_candidate_is_isolated_from_model_value_mutation() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="原始候选正文"))))
    )
    holder: list = []
    reached = asyncio.Event()
    release = asyncio.Event()
    _wrap_client_value_barrier(harness, holder, reached, release)
    workflow = _workflow(harness)
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not task.done()
        retained = holder[0]
        retained.candidate.content = "屏障后突变正文"
        assert retained.candidate.content == "屏障后突变正文"  # 突变确实生效
        release.set()
        result = await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        await asyncio.gather(task, return_exceptions=True)
    assert isinstance(result, CheckedCandidateResult)
    assert result.candidate.content == "原始候选正文"
    assert result.candidate is not retained.candidate


@pytest.mark.asyncio
async def test_upgraded_diagnostics_are_isolated_from_model_value_mutation() -> None:
    payload = _candidate_payload(checks=(_check_payload(claimed="2*x + 2"),))
    harness = _math_harness(payload)
    holder: list = []
    reached = asyncio.Event()
    release = asyncio.Event()
    _wrap_client_value_barrier(harness, holder, reached, release)
    workflow = _math_workflow(harness)
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not task.done()
        retained = holder[0]
        retained.candidate.calculation_checks.append(
            CalculationCheck(
                operation="simplify", expression="5*x", claimed_expression="5*x"
            )
        )
        assert len(retained.candidate.calculation_checks) == 2  # 突变确实生效
        release.set()
        result = await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        await asyncio.gather(task, return_exceptions=True)
    assert isinstance(result, UpgradeResult)
    handoff = result.handoff
    assert handoff.calculation is not None
    assert len(handoff.calculation.items) == 1
    assert handoff.unvalidated_candidate is not None
    assert len(handoff.unvalidated_candidate.calculation_checks) == 1
    assert handoff.unvalidated_candidate is not retained.candidate


@pytest.mark.asyncio
async def test_request_snapshot_blocks_reference_mutation_before_and_during_wait() -> None:
    """必要引用的内层可变列表被篡改：模型收到的来源与交接来源都保持原值。"""
    turn = _history_turn(user=f"历史问题 {_CANARY}", assistant="历史回答")
    required_id = turn.user_message.id
    # 外层仍是元组（入口结构复核通过），但内层是调用方可变的二元素列表。
    directive: list[object] = [str(required_id), None]
    request = _context_request(
        context=_runtime_context(history=(turn,)),
        required_message_ids=(directive,),
    )
    harness = _harness(
        _scripted(
            _response(
                content=_json(_candidate_payload(risk_flags=("units",))),
            )
        )
    )
    holder: list = []
    reached = asyncio.Event()
    release = asyncio.Event()
    _wrap_client_value_barrier(harness, holder, reached, release)
    workflow = _workflow(harness, request=request)
    # 构造完成、任何 await 之前篡改原始内层列表：快照必须已独立于调用方对象。
    # 先只改版本、不动编号：装配仍能解析该轮次，红灯落在"来源必须是冻结值"的断言上。
    directive[1] = 99
    task = asyncio.ensure_future(workflow.run())
    try:
        await asyncio.wait_for(reached.wait(), timeout=5)
        assert not task.done()
        # 模型等待期间再篡改一次。
        directive[0] = "11111111-1111-1111-1111-111111111111"
        directive[1] = 12345
        release.set()
        result = await asyncio.wait_for(task, timeout=5)
    finally:
        release.set()
        await asyncio.gather(task, return_exceptions=True)
    assert isinstance(result, UpgradeResult)
    assert result.reason_codes == ("semantic_risk_flagged",)
    handoff = result.handoff
    assert handoff.context_sources.required_message_ids == ((str(required_id), None),)
    # 模型实际收到的来源是冻结值：该历史轮次正文进入了真实 SDK 请求消息。
    joined = _joined_text(_single_call(harness))
    assert f"历史问题 {_CANARY}" in joined
    # 交接返回后再改一次原列表，交接包不随之变化。
    directive[0] = "22222222-2222-2222-2222-222222222222"
    directive[1] = 7
    assert handoff.context_sources.required_message_ids == ((str(required_id), None),)
    assert f"历史问题 {_CANARY}" in joined


# ---------------------------------------------------------------------------
# 导入守卫与展示安全
# ---------------------------------------------------------------------------

_ALLOWED_IMPORTS = {
    "__future__",
    "asyncio",
    "collections.abc",
    "dataclasses",
    "json",
    "typing",
    "uuid",
    "pydantic",
    # 第四轮登记：释放签发台账用弱值字典登记，登记不构成长期强引用。
    "weakref",
}
_ALLOWED_DUAL_PATH_MODULES = {
    "types",
    "classifier",
    "classifier_prompt",
    "context_builder",
    "context_state",
    "model_client",
    "budget",
    "skills",
    "tool_executor",
    "tool_types",
    "simple_workflow_prompt",
}


def test_simple_workflow_module_imports_stay_within_the_frozen_allowlist() -> None:
    module = importlib.import_module("agent.dual_path.simple_workflow")
    source_path = Path(module.__file__)  # type: ignore[arg-type]
    tree = ast.parse(source_path.read_text(encoding="utf-8"))
    imported: set[str] = set()
    for node in ast.walk(tree):
        if isinstance(node, ast.Import):
            imported.update(alias.name for alias in node.names)
        elif isinstance(node, ast.ImportFrom):
            assert node.level == 0
            imported.add(node.module or "")
    assert imported <= _ALLOWED_IMPORTS | {
        f"agent.dual_path.{name}" for name in _ALLOWED_DUAL_PATH_MODULES
    } | {"services.runtime_context_repository", "agent.tools.calculation_domain"}


def test_simple_workflow_module_forbids_bypassing_constructors() -> None:
    module = importlib.import_module("agent.dual_path.simple_workflow")
    source_path = Path(module.__file__)  # type: ignore[arg-type]
    tree = ast.parse(source_path.read_text(encoding="utf-8"))
    for node in ast.walk(tree):
        if isinstance(node, ast.Attribute):
            assert node.attr != "model_construct"
        if isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute):
            if node.func.attr == "model_copy":
                # 裸 model_copy() 会共享嵌套引用：只允许带 update= 的重建。
                assert node.args or node.keywords


@pytest.mark.asyncio
async def test_repr_never_renders_prompt_content_after_mutation() -> None:
    canary = f"{_CANARY}-正文"
    payload = _candidate_payload(content=canary, checks=(_check_payload(claimed="2*x + 2"),))
    harness = _math_harness(payload)
    result = await _run(_math_workflow(harness))
    assert isinstance(result, UpgradeResult)
    assert canary not in repr(result)
    assert canary not in repr(result.handoff)
    assert canary not in repr(result.handoff.context_sources)
    assert canary not in repr(result.handoff.calculation)
    assert "2*x + 2" not in repr(result.handoff)
    flags = {field.name: field.repr for field in fields(SimpleUpgradeHandoff)}
    for name in (
        "context_sources",
        "budget",
        "executor",
        "unvalidated_candidate",
        "calculation",
        "working_snapshot",
    ):
        assert flags[name] is False, name
    result_flags = {field.name: field.repr for field in fields(UpgradeResult)}
    assert result_flags["handoff"] is False
    item_flags = {
        field.name: field.repr for field in fields(SimpleCalculationItemOutcome)
    }
    assert item_flags["expression"] is False
    assert item_flags["claimed_expression"] is False
    assert item_flags["computed_expression"] is False

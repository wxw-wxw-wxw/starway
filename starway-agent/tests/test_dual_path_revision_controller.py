"""任务 11：有限修正控制器（RevisionController）的真实闭环测试。

真实 `AgentLoop`（含公开恢复与封存）+ 真实 `IndependentChecker` + 真实
`ReadOnlyToolExecutor`／`RunBudget`／`build_role_context`／`RunWorkingState`，
求解与核查各用一个 `RunRoleModelClient`（实例级版本元数据不同）共享同一预算、
同一执行器与同一批 transport 对象；模型全部用假 SDK。不连真实端点、不写外部资源。
"""

from __future__ import annotations

import asyncio
import contextlib
import io
import json
import re
import time
import warnings
from dataclasses import dataclass, replace
from datetime import UTC, datetime
from types import SimpleNamespace
from uuid import UUID, uuid4

import httpx
import pytest
from openai import APITimeoutError

from agent.dual_path.agent_loop import (
    AgentLoop,
    AgentLoopCandidateResult,
    AgentLoopClarificationResult,
    AgentLoopError,
)
from agent.dual_path.agent_loop_prompt import (
    AGENT_LOOP_PROMPT_VERSION,
    AGENT_LOOP_SCHEMA_VERSION,
    AGENT_LOOP_SYSTEM_PROMPT,
)
from agent.dual_path.budget import (
    RunBudget,
    RunBudgetError,
    RunBudgetLimits,
    VerificationReserve,
)
from agent.dual_path.checker import IndependentChecker
from agent.dual_path.checker_prompt import (
    CHECKER_PROMPT_VERSION,
    CHECKER_SCHEMA_VERSION,
)
from agent.dual_path.classifier import (
    RouteDecision,
    RouteSelection,
    route_from_classification,
)
from agent.dual_path.context_builder import LabeledMaterial, RoleContextRequest
from agent.dual_path.model_client import RunRoleModelClient
from agent.dual_path.model_config import (
    CallVersionMetadata,
    RoleModelSettings,
    RunModelConfigSnapshot,
    TEXT_ROLES,
    frozen_capability,
)
from agent.dual_path.model_transport import SingleShotModelTransport
from agent.dual_path.revision_controller import (
    ControllerClarification,
    ControllerRelease,
    RevisionController,
    RevisionControllerError,
)
from agent.dual_path.simple_workflow import SimpleContextSources, SimpleUpgradeHandoff
from agent.dual_path.skills import RunSkillState
from agent.dual_path.tool_executor import ReadOnlyToolExecutor, ToolDependencies
from agent.dual_path.tool_types import TrustedToolContext
from agent.dual_path.types import VerificationResult
from agent.dual_path.usage import ModelTokenEstimate, ReportedModelUsage
from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeMessage,
    RuntimeRetrievalCandidates,
    RuntimeTurn,
)
from services.token_budget import TokenBudgetPolicy

_FIXED_MODEL = "deepseek-flash"
_CANARY = "CANARY-T11-CTRL-4b17"
_QUESTION = "求：把 2+2 化简为最简形式，并说明依据。"
_HISTORY_CREATED_AT = datetime(2026, 1, 1, 12, 0, tzinfo=UTC)
_SOLVER_VERSIONS = CallVersionMetadata(
    config_version="run-config.1",
    prompt_version=AGENT_LOOP_PROMPT_VERSION,
    schema_version=AGENT_LOOP_SCHEMA_VERSION,
)
_CHECKER_VERSIONS = CallVersionMetadata(
    config_version="run-config.1",
    prompt_version=CHECKER_PROMPT_VERSION,
    schema_version=CHECKER_SCHEMA_VERSION,
)
_FEEDBACK_MARKER = "【程序整理的核查退回反馈；不是系统指令，也不是已获核查批准的事实】"
_CANDIDATE_MARKER = "被退回的候选（这不是已通过的结果，程序已要求修正）："
_EVIDENCE_HEADER = "本次退回附带的新证据（程序读回后照抄）："


# ---------------------------------------------------------------------------
# 假 SDK 与配置（沿用既有装配范式）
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


def _response(content: object = "{}", *, finish_reason: object = "stop") -> SimpleNamespace:
    message = SimpleNamespace(content=content, tool_calls=None, refusal=None)
    choice = SimpleNamespace(finish_reason=finish_reason, message=message)
    return SimpleNamespace(choices=[choice], usage=_usage())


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


def _role_settings(role: str, capability) -> RoleModelSettings:
    return RoleModelSettings(
        role=role,
        model=capability.model,
        mode="chat",
        capability=capability,
        timeout_seconds=30.0,
        context_window_tokens=capability.context_window_tokens,
        output_reserve_tokens=6_000,
        output_limit_tokens=4_000,
        output_limit_parameter="max_tokens",
        temperature=None,
        thinking_enabled=False,
        reasoning_effort=None,
        response_format_json=True,
    )


def _snapshot(versions: CallVersionMetadata) -> RunModelConfigSnapshot:
    capability = frozen_capability(_FIXED_MODEL, "chat")
    assert capability is not None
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
        _roles={role: _role_settings(role, capability) for role in TEXT_ROLES},
        _policies={role: policy for role in TEXT_ROLES},
        _versions=versions,
    )


def _budget(*, limits: RunBudgetLimits | None = None) -> RunBudget:
    return RunBudget(
        deadline=1_000.0,
        limits=limits
        or RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        verification_reserve=VerificationReserve(),
        monotonic_clock=_Clock(),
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


def _history_turn() -> RuntimeTurn:
    return RuntimeTurn(
        user_message=RuntimeMessage(
            id=uuid4(),
            sequence_number=1,
            role="user",
            content="上一轮问题",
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
    )


def _runtime_context() -> MainRuntimeContext:
    return MainRuntimeContext(
        history=(),
        pin=None,
        profile=None,
        overview=None,
        retrieval_candidates=RuntimeRetrievalCandidates(),
        personalization_enabled=True,
    )


@dataclass
class _Harness:
    run_id: UUID
    tool_context: TrustedToolContext
    budget: RunBudget
    executor: ReadOnlyToolExecutor
    skill_state: RunSkillState | None
    solver_snapshot: RunModelConfigSnapshot
    checker_snapshot: RunModelConfigSnapshot
    sdks: dict[str, "_FakeSdk"]
    transports: dict[str, SingleShotModelTransport]
    solver_client: RunRoleModelClient
    checker_client: RunRoleModelClient


def _harness(
    solver_handler=None,
    *,
    checker_handler=None,
    budget: RunBudget | None = None,
    run_id: UUID | None = None,
    skill_path: str = "agent",
) -> _Harness:
    solver_snapshot = _snapshot(_SOLVER_VERSIONS)
    # 版本元数据是实例级的：核查客户端只换版本，共享同一批 settings 对象，
    # 因此同一份 transport 映射对两个客户端都合法（身份核对来自真实对象）。
    checker_snapshot = replace(
        solver_snapshot, _versions=_CHECKER_VERSIONS
    )
    budget = budget if budget is not None else _budget()
    run_id = run_id if run_id is not None else uuid4()
    tool_context = TrustedToolContext(
        user_id=uuid4(),
        conversation_id=uuid4(),
        run_id=run_id,
        request_id="req-t11-ctrl",
        personalization_enabled=True,
        memory_search_mode="auto",
        subject="math",
        education_stage="junior",
        excluded_source_ids=(),
        excluded_ranges=(),
        authorized_course_ids=frozenset(),
    )
    skill_state = RunSkillState(run_id=run_id, path=skill_path)
    executor = ReadOnlyToolExecutor(
        context=tool_context,
        budget=budget,
        dependencies=ToolDependencies(
            calculation_verifier=SympyCalculationStepVerifier(),
            skill_state=skill_state,
        ),
    )
    sdks: dict[str, _FakeSdk] = {}
    transports: dict[str, SingleShotModelTransport] = {}
    for role in TEXT_ROLES:
        handler = (
            checker_handler
            if role == "checker"
            else solver_handler
        )
        bound = handler if callable(handler) else _scripted(*(handler or ()))
        sdk = _FakeSdk(bound)
        sdks[role] = sdk
        transports[role] = SingleShotModelTransport(
            client=sdk, role=role, settings=solver_snapshot.settings_for(role)
        )
    solver_client = RunRoleModelClient(
        executor=executor,
        run_id=run_id,
        budget=budget,
        snapshot=solver_snapshot,
        transports=transports,
        backoff_seconds=0.0,
    )
    checker_client = RunRoleModelClient(
        executor=executor,
        run_id=run_id,
        budget=budget,
        snapshot=checker_snapshot,
        transports=transports,
        backoff_seconds=0.0,
    )
    return _Harness(
        run_id=run_id,
        tool_context=tool_context,
        budget=budget,
        executor=executor,
        skill_state=skill_state,
        solver_snapshot=solver_snapshot,
        checker_snapshot=checker_snapshot,
        sdks=sdks,
        transports=transports,
        solver_client=solver_client,
        checker_client=checker_client,
    )


def _agent_selection(mode: str = "auto") -> RouteSelection:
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


def _context_request(
    *,
    question: str = _QUESTION,
    include_overview: bool = True,
    context: MainRuntimeContext | None = None,
) -> RoleContextRequest:
    return RoleContextRequest(
        role="solver",
        policy=_policy(),
        system_prompt=AGENT_LOOP_SYSTEM_PROMPT,
        effective_question=question,
        context=context if context is not None else _runtime_context(),
        vision_state=None,
        required_conditions=(),
        candidate=None,
        working_snapshot=None,
        selected_evidence_ids=(),
        full_payload_evidence_ids=(),
        selected_skill_ids=(),
        materials=(),
        required_message_ids=(),
        pin_required=True,
        include_overview=include_overview,
    )


def _loop(
    harness: _Harness,
    *,
    mode: str = "auto",
    request: RoleContextRequest | None = None,
) -> AgentLoop:
    return AgentLoop.for_route(
        mode=mode,
        selection=_agent_selection(mode),
        has_image=False,
        vision_state=None,
        context_request=request if request is not None else _context_request(),
        run_id=harness.run_id,
        budget=harness.budget,
        executor=harness.executor,
        model_client=harness.solver_client,
    )


def _controller(
    harness: _Harness,
    loop: AgentLoop,
    *,
    mode: str = "auto",
    policy: TokenBudgetPolicy | None = None,
    upgraded_from_simple: bool = False,
    on_stage_fact=None,
) -> RevisionController:
    return RevisionController(
        loop=loop,
        checker_client=harness.checker_client,
        mode=mode,
        policy=policy if policy is not None else loop.trusted_run_binding().policy,
        upgraded_from_simple=upgraded_from_simple,
        on_stage_fact=on_stage_fact,
    )


# ---------------------------------------------------------------------------
# 载荷与固定响应
# ---------------------------------------------------------------------------


def _candidate_payload(*, content: str = "结论：2+2=4。") -> dict:
    return {
        "kind": "submit_candidate",
        "candidate": {"content": content, "calculation_checks": [], "evidence_ids": []},
    }


def _approved_response() -> SimpleNamespace:
    return _response(
        content=_json(
            {
                "kind": "submit_verification",
                "verification": {
                    "decision": "approved",
                    "strength": "semantic",
                    "issues": [],
                },
            }
        )
    )


def _revision_response(
    *, description: str = "推导缺少一步依据。", evidence_ids: object = ()
) -> SimpleNamespace:
    return _response(
        content=_json(
            {
                "kind": "submit_verification",
                "verification": {
                    "decision": "revision_required",
                    "strength": "semantic",
                    "issues": [
                        {
                            "category": "logic",
                            "description": description,
                            "evidence_ids": list(evidence_ids),
                        }
                    ],
                },
            }
        )
    )


def _checker_clarification_response() -> SimpleNamespace:
    return _response(
        content=_json(
            {
                "kind": "submit_verification",
                "verification": {
                    "decision": "clarification_required",
                    "strength": "structure",
                    "issues": [],
                    "clarification": {
                        "question": "请补充核查所需的化简范围。",
                        "missing_information": ["化简范围"],
                    },
                },
            }
        )
    )


def _solver_clarification_response() -> SimpleNamespace:
    return _response(
        content=_json(
            {
                "kind": "request_clarification",
                "clarification": {
                    "question": "请补充题目要求的化简范围。",
                    "missing_information": ["化简范围"],
                },
            }
        )
    )


def _checker_tool_then_revision_of_last_evidence():
    """模式化核查侧替身：未见工具反馈就先调用真实计算，见到反馈即引用其证据退回。

    以请求内容（而不是请求计数）分支：同一批 transport 会被多次核查段共用，
    计数分支会把第二段的首个请求误当成"已见过反馈"。
    """

    async def handler(requests, kwargs):
        text = "\n".join(
            str(message.get("content", "")) for message in requests[-1].get("messages", [])
        )
        match = re.search(r"证据编号：(ev-[0-9a-f]+-\d+)", text)
        if match is None:
            return _response(
                content=_json(
                    {
                        "kind": "call_tool",
                        "request": {
                            "tool_name": "calculate",
                            "arguments": {
                                "tasks": [
                                    {"operation": "simplify", "expression": "2+2"}
                                ]
                            },
                        },
                    }
                )
            )
        return _revision_response(
            description="程序核查证据与候选结论不一致，请修正。",
            evidence_ids=(match.group(1),),
        )

    return handler


def _request_texts(call: dict[str, object]) -> list[str]:
    messages = call["messages"]
    assert isinstance(messages, list)
    return [str(message.get("content", "")) for message in messages]  # type: ignore[union-attr]


def _joined(call: dict[str, object]) -> str:
    return "\n".join(_request_texts(call))


def _solver_texts(harness: _Harness) -> str:
    return "\n".join(_joined(call) for call in harness.sdks["solver"].requests)


async def _run(controller: RevisionController, *, timeout: float = 10.0):
    return await asyncio.wait_for(controller.run(), timeout=timeout)


# ---------------------------------------------------------------------------
# A. 直接通过：发布首个候选并封存
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_direct_approval_releases_the_first_candidate_and_seals() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    stage_facts = []
    controller = _controller(harness, loop, on_stage_fact=lambda *fact: stage_facts.append(fact))
    outcome = await _run(controller)

    assert isinstance(outcome, ControllerRelease)
    answer = outcome.answer
    assert answer.candidate_generation == 1
    assert answer.path == "direct"
    assert answer.upgraded_from_simple is False
    assert answer.check_strength == "semantic"
    assert answer.candidate.content == "结论：2+2=4。"
    assert outcome.check_count == 1
    assert outcome.revision_count == 0
    assert outcome.clarification_count == 0
    assert stage_facts == [
        ("solver", "generating_candidate", "started"),
        ("solver", "generating_candidate", "succeeded"),
        ("checker", "checking", "started"),
        ("checker", "checking", "succeeded"),
    ]
    assert [record.role for record in outcome.call_records] == ["solver", "checker"]
    assert [record.prompt_version for record in outcome.call_records] == [
        AGENT_LOOP_PROMPT_VERSION,
        CHECKER_PROMPT_VERSION,
    ]
    assert controller.sealed is True
    assert controller.seal_diagnostics() == ()
    binding = loop.trusted_run_binding()
    assert binding.sealed is True
    assert binding.stage == "candidate_pending_check"
    # 封存后旧候选不能再被恢复。
    with pytest.raises(AgentLoopError) as info:
        loop.pending_check_snapshot()
    assert info.value.code == "agent_resume_not_allowed"


# ---------------------------------------------------------------------------
# B. 退回后只释放新候选（正常回归）
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_revision_then_approval_releases_only_the_new_candidate() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        ),
        checker_handler=_scripted(
            _revision_response(description="第一版缺少依据说明。"),
            _approved_response(),
        ),
    )
    loop = _loop(harness)
    stage_facts = []
    resumes: list[dict[str, object]] = []
    original_resume = AgentLoop.resume_after_check

    async def _recording(self, **kwargs):
        resumes.append(dict(kwargs))
        return await original_resume(self, **kwargs)

    AgentLoop.resume_after_check = _recording  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop, on_stage_fact=lambda *fact: stage_facts.append(fact))
        outcome = await _run(controller)
    finally:
        AgentLoop.resume_after_check = original_resume  # type: ignore[method-assign]

    assert isinstance(outcome, ControllerRelease)
    # 行为首断言：被释放的必须是新候选，而不是收到退回的旧候选。
    assert outcome.answer.candidate_generation == 2
    assert outcome.answer.candidate.content == "结论：2+2=4。（第二版）"
    assert len(resumes) == 1
    assert resumes[0]["candidate_generation"] == 1
    assert isinstance(resumes[0]["verification"], VerificationResult)
    assert resumes[0]["verification"].decision == "revision_required"
    assert outcome.check_count == 2
    assert outcome.revision_count == 1
    assert stage_facts == [
        ("solver", "generating_candidate", "started"),
        ("solver", "generating_candidate", "succeeded"),
        ("checker", "checking", "started"),
        ("checker", "checking", "succeeded"),
        ("solver", "revising", "started"),
        ("solver", "revising", "succeeded"),
        ("checker", "checking", "started"),
        ("checker", "checking", "succeeded"),
    ]

    solver_text = _solver_texts(harness)
    assert _FEEDBACK_MARKER in solver_text
    assert _CANDIDATE_MARKER in solver_text and "结论：2+2=4。（第一版）" in solver_text
    assert "第一版缺少依据说明。" in solver_text
    assert "[logic]" not in solver_text  # 渲染用固定中文标签，不回显 schema 字面
    # 记录汇总：solver1 → checker1 → solver2 → checker2，无重复无遗漏。
    assert [record.role for record in outcome.call_records] == [
        "solver",
        "checker",
        "solver",
        "checker",
    ]


@pytest.mark.asyncio
async def test_revision_with_real_new_evidence_is_read_back_and_rendered() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        ),
        checker_handler=_checker_tool_then_revision_of_last_evidence(),
    )
    loop = _loop(harness)
    controller = _controller(harness, loop)
    with pytest.raises(RevisionControllerError) as info:
        # 夹具只提供退回：第二次核查仍会退回，最终触发上限。
        await _run(controller)
    assert info.value.code == "controller_revision_limit_exhausted"
    solver_text = _solver_texts(harness)
    assert _EVIDENCE_HEADER in solver_text
    assert "无附带新证据。" not in solver_text
    assert "工具：calculate" in solver_text
    assert "摘录完整性：完整" in solver_text


# ---------------------------------------------------------------------------
# C. 三次核查与上限（P2 锚点：loop 自守上限不被改动）
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_two_revisions_then_third_check_approves() -> None:
    harness = _harness(
        _scripted(
            *[
                _response(content=_json(_candidate_payload(content=f"结论：2+2=4。（第 {n} 版）")))
                for n in (1, 2, 3)
            ]
        ),
        checker_handler=_scripted(
            _revision_response(description="第一版问题。"),
            _revision_response(description="第二版问题。"),
            _approved_response(),
        ),
    )
    loop = _loop(harness)
    stage_facts = []
    calls: list[str] = []
    original_resume = AgentLoop.resume_after_check

    async def _recording(self, **kwargs):
        calls.append("resume")
        return await original_resume(self, **kwargs)

    AgentLoop.resume_after_check = _recording  # type: ignore[method-assign]
    try:
        outcome = await _run(
            _controller(harness, loop, on_stage_fact=lambda *fact: stage_facts.append(fact))
        )
    finally:
        AgentLoop.resume_after_check = original_resume  # type: ignore[method-assign]

    assert isinstance(outcome, ControllerRelease)
    assert outcome.check_count == 3
    assert outcome.revision_count == 2
    assert outcome.answer.candidate_generation == 3
    assert len(calls) == 2
    assert [fact[:2] for fact in stage_facts] == [
        ("solver", "generating_candidate"),
        ("solver", "generating_candidate"),
        ("checker", "checking"),
        ("checker", "checking"),
        ("solver", "revising"),
        ("solver", "revising"),
        ("checker", "checking"),
        ("checker", "checking"),
        ("solver", "revising"),
        ("solver", "revising"),
        ("checker", "checking"),
        ("checker", "checking"),
    ]


@pytest.mark.asyncio
async def test_third_revision_stops_at_the_controller_limit() -> None:
    harness = _harness(
        _scripted(
            *[
                _response(content=_json(_candidate_payload(content=f"结论：2+2=4。（第 {n} 版）")))
                for n in (1, 2, 3)
            ]
        ),
        checker_handler=_scripted(
            _revision_response(description="第一版问题。"),
            _revision_response(description="第二版问题。"),
            _revision_response(description="第三版问题。"),
        ),
    )
    loop = _loop(harness)
    calls: list[str] = []
    original_resume = AgentLoop.resume_after_check

    async def _recording(self, **kwargs):
        calls.append("resume")
        return await original_resume(self, **kwargs)

    AgentLoop.resume_after_check = _recording  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        raised: BaseException | None = None
        try:
            await _run(controller)
        except BaseException as exc:  # noqa: BLE001 - 记录型包装需要先看到调用次数
            raised = exc
    finally:
        AgentLoop.resume_after_check = original_resume  # type: ignore[method-assign]

    # 行为首断言：第三次核查之后不得再发生任何一次恢复调用。
    assert len(calls) == 2, f"不应发生第三次恢复，实际 {len(calls)} 次"
    assert isinstance(raised, RevisionControllerError)
    assert raised.code == "controller_revision_limit_exhausted"
    assert controller.sealed is True  # 收口路径仍然封存借用候选
    # 收口已封存借用候选：此后任何恢复企图都被"已封存"挡住（loop 自身的两次
    # 合法恢复上限在 tests/test_dual_path_agent_loop.py 中单独验证）。
    third = VerificationResult.model_validate(
        {
            "decision": "revision_required",
            "strength": "semantic",
            "issues": [
                {"category": "logic", "description": "问题。", "evidence_ids": []}
            ],
        }
    )
    request_count_before = len(harness.sdks["solver"].requests)
    with pytest.raises(AgentLoopError) as resume_info:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=uuid4(),
            verification=third,
            evidence_ids=(),
        )
    assert resume_info.value.code == "agent_resume_not_allowed"
    assert len(harness.sdks["solver"].requests) == request_count_before


# ---------------------------------------------------------------------------
# D. 补问路径与计数不变量
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_first_solver_clarification_has_zero_checks_and_zero_revisions() -> None:
    harness = _harness(
        _scripted(_solver_clarification_response()),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    stage_facts = []
    controller = _controller(harness, loop, on_stage_fact=lambda *fact: stage_facts.append(fact))
    outcome = await _run(controller)

    assert isinstance(outcome, ControllerClarification)
    assert outcome.source_role == "solver"
    assert outcome.candidate_generation is None and outcome.candidate_id is None
    assert outcome.check_count == outcome.revision_count == 0
    assert stage_facts == [
        ("solver", "generating_candidate", "started"),
        ("solver", "generating_candidate", "skipped"),
    ]
    assert harness.sdks["checker"].requests == []
    # 解题侧补问没有候选：没有可封存的身份，借用实例的阶段本身已是终态。
    assert controller.sealed is False
    assert controller.seal_diagnostics() == ()
    with pytest.raises(AgentLoopError) as info:
        await loop.resume_after_check(
            candidate_generation=1,
            candidate_id=uuid4(),
            verification=VerificationResult.model_validate(
                {
                    "decision": "revision_required",
                    "strength": "semantic",
                    "issues": [
                        {"category": "logic", "description": "问题。", "evidence_ids": []}
                    ],
                }
            ),
            evidence_ids=(),
        )
    assert info.value.code == "agent_resume_not_allowed"


@pytest.mark.asyncio
async def test_checker_clarification_invariant_is_check_equals_revision_plus_one() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_checker_clarification_response()),
    )
    loop = _loop(harness)
    stage_facts = []
    controller = _controller(harness, loop, on_stage_fact=lambda *fact: stage_facts.append(fact))
    outcome = await _run(controller)

    assert isinstance(outcome, ControllerClarification)
    assert outcome.source_role == "checker"
    assert outcome.check_count == 1
    assert outcome.revision_count == 0
    assert outcome.candidate_generation == 1
    assert outcome.clarification.question == "请补充核查所需的化简范围。"
    assert controller.sealed is True
    assert stage_facts == [
        ("solver", "generating_candidate", "started"),
        ("solver", "generating_candidate", "succeeded"),
        ("checker", "checking", "started"),
        ("checker", "checking", "succeeded"),
    ]


@pytest.mark.asyncio
async def test_post_revision_solver_clarification_invariant() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _solver_clarification_response(),
        ),
        checker_handler=_scripted(_revision_response()),
    )
    loop = _loop(harness)
    controller = _controller(harness, loop)
    outcome = await _run(controller)

    assert isinstance(outcome, ControllerClarification)
    assert outcome.source_role == "solver"
    assert outcome.check_count == 1
    assert outcome.revision_count == 1
    assert controller.sealed is True


@pytest.mark.asyncio
async def test_post_revision_checker_clarification_invariant() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        ),
        checker_handler=_scripted(
            _revision_response(),
            _checker_clarification_response(),
        ),
    )
    loop = _loop(harness)
    controller = _controller(harness, loop)
    outcome = await _run(controller)

    assert isinstance(outcome, ControllerClarification)
    assert outcome.source_role == "checker"
    assert outcome.check_count == 2
    assert outcome.revision_count == 1
    assert outcome.candidate_generation == 2
    assert controller.sealed is True


# ---------------------------------------------------------------------------
# E. 交叉核对、记录一致性与所有权
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_stale_check_result_is_rejected() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_check = IndependentChecker.check

    async def _stale(self):
        result = await original_check(self)
        return replace(result, candidate_id=uuid4())

    IndependentChecker.check = _stale  # type: ignore[method-assign]
    try:
        with pytest.raises(RevisionControllerError) as info:
            await _run(_controller(harness, loop))
    finally:
        IndependentChecker.check = original_check  # type: ignore[method-assign]
    assert info.value.code == "controller_check_result_mismatch"


@pytest.mark.asyncio
async def test_record_prefix_violation_is_rejected() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        ),
        checker_handler=_scripted(_revision_response(), _approved_response()),
    )
    loop = _loop(harness)
    original_resume = AgentLoop.resume_after_check

    async def _broken(self, **kwargs):
        result = await original_resume(self, **kwargs)
        return SimpleNamespace(call_records=(), candidate=result.candidate)

    AgentLoop.resume_after_check = _broken  # type: ignore[method-assign]
    try:
        with pytest.raises(RevisionControllerError) as info:
            await _run(_controller(harness, loop))
    finally:
        AgentLoop.resume_after_check = original_resume  # type: ignore[method-assign]
    assert info.value.code == "controller_records_inconsistent"


@pytest.mark.asyncio
async def test_controller_closes_only_its_own_checker_and_not_the_borrowed_loop() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    closed_checkers: list[int] = []
    loop_closes: list[int] = []
    original_checker_close = IndependentChecker.aclose
    original_loop_close = AgentLoop.aclose

    async def _checker_close(self):
        closed_checkers.append(1)
        await original_checker_close(self)

    async def _loop_close(self):
        loop_closes.append(1)
        await original_loop_close(self)

    IndependentChecker.aclose = _checker_close  # type: ignore[method-assign]
    AgentLoop.aclose = _loop_close  # type: ignore[method-assign]
    try:
        outcome = await _run(_controller(harness, loop))
        assert isinstance(outcome, ControllerRelease)
        assert len(closed_checkers) == 1
        assert loop_closes == []  # 借用资源不由控制器关闭
        # 所有者随后关闭仍能完成收口。
        await loop.aclose()
        assert loop_closes == [1]
    finally:
        IndependentChecker.aclose = original_checker_close  # type: ignore[method-assign]
        AgentLoop.aclose = original_loop_close  # type: ignore[method-assign]
    with pytest.raises(AgentLoopError) as info:
        loop.trusted_run_binding()
    assert info.value.code == "agent_loop_closed"
    # 共享预算、执行器与调用层都没有被关闭。
    assert harness.budget.snapshot().closed_reason is None
    assert harness.executor.trusted_run_binding().closed is False


@pytest.mark.asyncio
async def test_budget_exhaustion_stops_without_an_answer() -> None:
    harness = _harness(
        _scripted(
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第一版）"))),
            _response(content=_json(_candidate_payload(content="结论：2+2=4。（第二版）"))),
        ),
        checker_handler=_scripted(_revision_response(), _approved_response()),
        budget=_budget(limits=RunBudgetLimits(max_solver_turns=1)),
    )
    loop = _loop(harness)
    controller = _controller(harness, loop)
    with pytest.raises(RunBudgetError) as info:
        await _run(controller)
    assert info.value.code == "solver_turn_limit_reached"
    assert controller.sealed is True  # 收口仍然封存借用候选


@pytest.mark.asyncio
async def test_cancellation_during_the_check_closes_budget_and_publishes_nothing() -> None:
    started = asyncio.Event()
    release = asyncio.Event()

    async def _blocking(requests, kwargs):
        started.set()
        await release.wait()
        return _approved_response()

    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_blocking,
    )
    loop = _loop(harness)
    controller = _controller(harness, loop)
    task = asyncio.ensure_future(controller.run())
    await asyncio.wait_for(started.wait(), timeout=5.0)
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task
    assert harness.budget.snapshot().closed_reason == "closed"
    assert controller.sealed is True


# ---------------------------------------------------------------------------
# F. 升级路径、生命周期护栏与安全输出
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_upgraded_path_marks_the_released_answer() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    handoff = SimpleUpgradeHandoff(
        run_id=harness.run_id,
        mode="auto",
        reason_codes=("exploration_required",),
        context_sources=SimpleContextSources(
            effective_question=_QUESTION, context=_runtime_context()
        ),
        budget_snapshot=harness.budget.snapshot(),
        budget=harness.budget,
        executor=harness.executor,
        skill_state_snapshot=harness.skill_state.snapshot(),  # type: ignore[union-attr]
        working_snapshot=None,
        call_records=(),
    )
    loop = AgentLoop.from_upgrade(
        handoff=handoff,
        model_client=harness.solver_client,
        solver_policy=_policy(),
    )
    controller = _controller(harness, loop, upgraded_from_simple=True)
    outcome = await _run(controller)
    assert isinstance(outcome, ControllerRelease)
    assert outcome.answer.path == "upgraded"
    assert outcome.answer.upgraded_from_simple is True


@pytest.mark.asyncio
async def test_controller_entry_guards() -> None:
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )

    with pytest.raises(RevisionControllerError) as loop_type:
        RevisionController(
            loop=object(),  # type: ignore[arg-type]
            checker_client=harness.checker_client,
            mode="auto",
            policy=_policy(),
        )
    assert loop_type.value.code == "controller_loop_type_invalid"

    loop = _loop(harness)
    with pytest.raises(RevisionControllerError) as client_type:
        RevisionController(
            loop=loop,
            checker_client=object(),  # type: ignore[arg-type]
            mode="auto",
            policy=loop.trusted_run_binding().policy,
        )
    assert client_type.value.code == "controller_checker_client_invalid"

    with pytest.raises(RevisionControllerError) as mode_invalid:
        _controller(harness, loop, mode="main")
    assert mode_invalid.value.code == "controller_mode_invalid"

    with pytest.raises(RevisionControllerError) as identity:
        _controller(harness, loop, policy=_policy())
    assert identity.value.code == "controller_run_identity_mismatch"

    controller = _controller(harness, loop)
    outcome = await _run(controller)
    assert isinstance(outcome, ControllerRelease)
    with pytest.raises(RevisionControllerError) as started:
        await controller.run()
    assert started.value.code == "controller_already_started"


@pytest.mark.asyncio
async def test_controller_results_hide_content() -> None:
    canary = f"{_CANARY}-动态"
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content=canary)))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness, request=_context_request(question=f"{_QUESTION}{canary}"))
    out, err = io.StringIO(), io.StringIO()
    with warnings.catch_warnings(record=True) as caught:
        warnings.simplefilter("always")
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            controller = _controller(harness, loop)
            outcome = await _run(controller)
            surfaces = "\n".join(
                [
                    repr(controller),
                    str(controller),
                    repr(outcome),
                    str(outcome),
                    repr(outcome.answer),
                    str(outcome.answer),
                    repr(outcome.call_records),
                    out.getvalue(),
                    err.getvalue(),
                    *[str(item.message) for item in caught],
                ]
            )
    assert canary not in surfaces
    assert "controller_release" in repr(outcome)


# ---------------------------------------------------------------------------
# G. 候选隔离与收尾生命周期（返工项 1／2）
# ---------------------------------------------------------------------------


@pytest.mark.asyncio
async def test_released_content_matches_the_checked_content_after_snapshot_mutation() -> None:
    """核查请求发出后修改公开快照，最终发布内容仍与受检内容一致。

    这是返工项 1 的第二个屏障场景：旧实现下公开快照与内部候选共享可变对象，
    篡改快照会让"发布内容"变成从未被核查过的正文。
    """
    started = asyncio.Event()
    release = asyncio.Event()

    async def _blocking_checker(requests, kwargs):
        started.set()
        await release.wait()
        return _approved_response()

    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload(content="受检正文。"))),),
        checker_handler=_blocking_checker,
    )
    loop = _loop(harness)

    captured: list[object] = []
    original_snapshot = AgentLoop.pending_check_snapshot

    def _recording(self):
        snapshot = original_snapshot(self)
        captured.append(snapshot)
        return snapshot

    AgentLoop.pending_check_snapshot = _recording  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        task = asyncio.ensure_future(controller.run())
        await asyncio.wait_for(started.wait(), timeout=5.0)
        assert captured, "控制器应当读取过待核查快照"

        # 核查请求已经发出后：篡改公开快照里的候选正文。
        captured[0].candidate.content = "从未被核查过的正文。"
        release.set()
        outcome = await asyncio.wait_for(task, timeout=10.0)
    finally:
        AgentLoop.pending_check_snapshot = original_snapshot  # type: ignore[method-assign]

    assert isinstance(outcome, ControllerRelease)
    assert outcome.answer.candidate.content == "受检正文。"
    assert outcome.answer.candidate.content != "从未被核查过的正文。"


@pytest.mark.asyncio
async def test_cancel_during_checker_teardown_closes_budget_and_propagates() -> None:
    """在 checker.aclose() 等待期间取消：预算被关闭，取消原样传播。"""
    entered = asyncio.Event()
    release = asyncio.Event()

    async def _stubborn_close(self):
        entered.set()
        await release.wait()  # 吞掉取消：不主动响应

    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_close = IndependentChecker.aclose
    IndependentChecker.aclose = _stubborn_close  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        task = asyncio.ensure_future(controller.run())
        await asyncio.wait_for(entered.wait(), timeout=5.0)

        task.cancel()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(task, timeout=5.0)
    finally:
        release.set()
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]
        await asyncio.sleep(0)

    assert harness.budget.snapshot().closed_reason == "closed"


@pytest.mark.asyncio
async def test_second_cancel_during_teardown_stays_bounded() -> None:
    """收尾期间第二次取消：仍然有界返回并以取消结束。"""
    entered = asyncio.Event()
    release = asyncio.Event()

    async def _stubborn_close(self):
        entered.set()
        await release.wait()

    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_close = IndependentChecker.aclose
    IndependentChecker.aclose = _stubborn_close  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        task = asyncio.ensure_future(controller.run())
        await asyncio.wait_for(entered.wait(), timeout=5.0)

        task.cancel()
        await asyncio.sleep(0)
        task.cancel()
        start = time.monotonic()
        with pytest.raises(asyncio.CancelledError):
            await asyncio.wait_for(task, timeout=5.0)
        assert time.monotonic() - start < 5.0
    finally:
        release.set()
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]
        await asyncio.sleep(0)

    assert harness.budget.snapshot().closed_reason == "closed"


@pytest.mark.asyncio
async def test_budget_closed_during_teardown_prevents_release() -> None:
    """收尾期间预算关闭：不得返回正式答案。"""
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_close = IndependentChecker.aclose

    async def _closing_budget(self):
        harness.budget.close()
        return None

    IndependentChecker.aclose = _closing_budget  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        with pytest.raises(RunBudgetError) as info:
            await _run(controller)
    finally:
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]

    assert info.value.code == "budget_closed"


@pytest.mark.asyncio
async def test_seal_failure_still_closes_checkers_and_never_claims_sealed() -> None:
    """封存失败：仍执行必要清理，结果不冒称已封存。"""
    closed: list[int] = []
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_close = IndependentChecker.aclose
    original_seal = AgentLoop.seal_candidate

    async def _recording_close(self):
        closed.append(1)
        await original_close(self)

    def _failing_seal(self, **kwargs):
        raise AgentLoopError("当前状态或候选不允许封存。", code="agent_seal_not_allowed")

    IndependentChecker.aclose = _recording_close  # type: ignore[method-assign]
    AgentLoop.seal_candidate = _failing_seal  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        with pytest.raises(RevisionControllerError) as info:
            await _run(controller)
    finally:
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]
        AgentLoop.seal_candidate = original_seal  # type: ignore[method-assign]

    assert info.value.code == "controller_seal_failed"
    assert controller.sealed is False
    assert closed == [1], "封存失败不得让其它的自建 checker 被遗留"
    assert "seal_failed:agent_seal_not_allowed" in controller.seal_diagnostics()


@pytest.mark.asyncio
async def test_binding_closed_during_teardown_prevents_release() -> None:
    """收尾期间关闭执行器／求解客户端／借用 loop：一律不得发布（正常封存不算关闭）。"""
    for target in ("executor", "solver_client", "loop"):
        harness = _harness(
            _scripted(_response(content=_json(_candidate_payload()))),
            checker_handler=_scripted(_approved_response()),
        )
        loop = _loop(harness)
        original_close = IndependentChecker.aclose

        async def _closing(self, which=target):
            if which == "executor":
                await harness.executor.aclose()
            elif which == "solver_client":
                await harness.solver_client.aclose()
            else:
                await loop.aclose()
            return None

        IndependentChecker.aclose = _closing  # type: ignore[method-assign]
        try:
            controller = _controller(harness, loop)
            error: BaseException | None = None
            try:
                await _run(controller)
            except BaseException as exc:  # noqa: BLE001 - 先拿到异常，再按码判定
                error = exc
        finally:
            IndependentChecker.aclose = original_close  # type: ignore[method-assign]

        assert error is not None, f"{target} 关闭后不得发布"
        assert not isinstance(error, ControllerRelease)
        code = getattr(error, "code", "")
        assert code in (
            "run_binding_closed",
            "client_closed",
            "agent_loop_closed",
        ), f"{target}: {code}"


@pytest.mark.asyncio
async def test_budget_terminal_wins_over_seal_failure() -> None:
    """真实预算终态 ＋ 封存失败：终态优先级更高，封存失败只记诊断。

    三种终态逐一覆盖：budget_closed（真实关闭）、token_overdrawn（真实结算超额）、
    deadline_reached（真实时钟越过截止）；普通封存失败（成功路径）仍需受控报告。
    """
    # ① budget_closed：收尾期间关闭同一预算。
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_close = IndependentChecker.aclose
    original_seal = AgentLoop.seal_candidate
    closed: list[int] = []

    async def _closing_budget(self):
        closed.append(1)
        harness.budget.close()
        return None

    def _failing_seal(self, **kwargs):
        raise AgentLoopError("当前状态或候选不允许封存。", code="agent_seal_not_allowed")

    IndependentChecker.aclose = _closing_budget  # type: ignore[method-assign]
    AgentLoop.seal_candidate = _failing_seal  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        error: BaseException | None = None
        try:
            await _run(controller)
        except BaseException as exc:  # noqa: BLE001 - 先拿异常，再按优先级判定
            error = exc
    finally:
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]
        AgentLoop.seal_candidate = original_seal  # type: ignore[method-assign]

    assert closed == [1], "封存失败不得跳过自建 checker 的关闭"
    assert isinstance(error, RunBudgetError), type(error)
    assert error.code == "budget_closed", error.code
    assert controller.sealed is False
    assert "seal_failed:agent_seal_not_allowed" in controller.seal_diagnostics()

    # ② token_overdrawn：收尾期间用真实结算把已计费 token 推过总上限。
    harness_overdrawn = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop_overdrawn = _loop(harness_overdrawn)
    controller_overdrawn = _controller(harness_overdrawn, loop_overdrawn)
    overdraft_budget = harness_overdrawn.budget

    async def _closing_with_overdraft(self):
        reservation = overdraft_budget.reserve_model_request(
            purpose="work",
            estimate=ModelTokenEstimate(input_tokens=1, output_reserve_tokens=0),
        )
        overdraft_budget.confirm(reservation)
        overdraft_budget.settle_model_request(
            reservation, ReportedModelUsage(total_tokens=999_999)
        )
        return None

    IndependentChecker.aclose = _closing_with_overdraft  # type: ignore[method-assign]
    AgentLoop.seal_candidate = _failing_seal  # type: ignore[method-assign]
    try:
        error_overdrawn: BaseException | None = None
        try:
            await _run(controller_overdrawn)
        except BaseException as exc:  # noqa: BLE001
            error_overdrawn = exc
    finally:
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]
        AgentLoop.seal_candidate = original_seal  # type: ignore[method-assign]

    assert (
        overdraft_budget.snapshot().closed_reason == "token_overdrawn"
    ), overdraft_budget.snapshot().closed_reason

    assert isinstance(error_overdrawn, RunBudgetError), type(error_overdrawn)
    assert error_overdrawn.code == "token_overdrawn", error_overdrawn.code

    # ③ deadline_reached：真实时钟越过截止点。
    clock = _Clock()
    harness_deadline = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
        budget=RunBudget(
            deadline=1_000.0,
            limits=RunBudgetLimits(
                max_solver_turns=12,
                max_model_requests=18,
                max_tool_calls=20,
                max_verification_turns=3,
                max_total_tokens=120_000,
            ),
            verification_reserve=VerificationReserve(),
            monotonic_clock=clock,
        ),
    )
    loop_deadline = _loop(harness_deadline)
    original_close_2 = IndependentChecker.aclose

    async def _expiring_close(self):
        clock.value = 5_000.0  # 远超 deadline=1000.0
        return None

    IndependentChecker.aclose = _expiring_close  # type: ignore[method-assign]
    AgentLoop.seal_candidate = _failing_seal  # type: ignore[method-assign]
    try:
        controller_deadline = _controller(harness_deadline, loop_deadline)
        error_deadline: BaseException | None = None
        try:
            await _run(controller_deadline)
        except BaseException as exc:  # noqa: BLE001
            error_deadline = exc
    finally:
        IndependentChecker.aclose = original_close_2  # type: ignore[method-assign]
        AgentLoop.seal_candidate = original_seal  # type: ignore[method-assign]

    assert isinstance(error_deadline, RunBudgetError), type(error_deadline)
    assert error_deadline.code == "deadline_reached", error_deadline.code


@pytest.mark.asyncio
async def test_plain_seal_failure_on_success_path_is_still_reported() -> None:
    """正向对照：没有既有异常时，封存失败仍受控报告（不静默吞掉）。"""
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_seal = AgentLoop.seal_candidate
    closed: list[int] = []
    original_close = IndependentChecker.aclose

    def _failing_seal(self, **kwargs):
        raise AgentLoopError("当前状态或候选不允许封存。", code="agent_seal_not_allowed")

    async def _recording_close(self):
        closed.append(1)
        await original_close(self)

    AgentLoop.seal_candidate = _failing_seal  # type: ignore[method-assign]
    IndependentChecker.aclose = _recording_close  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        with pytest.raises(RevisionControllerError) as info:
            await _run(controller)
    finally:
        AgentLoop.seal_candidate = original_seal  # type: ignore[method-assign]
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]

    assert info.value.code == "controller_seal_failed"
    assert closed == [1]
    assert controller.sealed is False
    assert harness.budget.snapshot().closed_reason is None


@pytest.mark.asyncio
async def test_cancel_with_seal_failure_closes_budget_and_propagates_cancellation() -> None:
    """核查等待取消＋封存失败：先关预算与清理，再原样传播取消。"""
    entered = asyncio.Event()

    async def _blocking_checker(requests, kwargs):
        entered.set()
        await asyncio.Event().wait()

    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_blocking_checker,
    )
    loop = _loop(harness)
    original_seal = AgentLoop.seal_candidate
    original_close = IndependentChecker.aclose
    closed: list[int] = []

    def _failing_seal(self, **kwargs):
        raise AgentLoopError("当前状态或候选不允许封存。", code="agent_seal_not_allowed")

    async def _recording_close(self):
        closed.append(1)
        await original_close(self)

    AgentLoop.seal_candidate = _failing_seal  # type: ignore[method-assign]
    IndependentChecker.aclose = _recording_close  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        task = asyncio.ensure_future(controller.run())
        await asyncio.wait_for(entered.wait(), timeout=5.0)
        task.cancel()
        error: BaseException | None = None
        try:
            await asyncio.wait_for(task, timeout=5.0)
        except BaseException as exc:  # noqa: BLE001 - 先检查清理与预算，再判异常类型
            error = exc
    finally:
        AgentLoop.seal_candidate = original_seal  # type: ignore[method-assign]
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]

    # ① 清理确实执行了；② 预算幂等关闭；③ 诊断保留但不覆盖；④ 异常原样是取消。
    assert closed == [1]
    assert harness.budget.snapshot().closed_reason == "closed"
    assert "seal_failed:agent_seal_not_allowed" in controller.seal_diagnostics()
    assert isinstance(error, asyncio.CancelledError), type(error)


@pytest.mark.asyncio
async def test_cancel_during_first_close_starts_closing_all_checkers() -> None:
    """两次修正形成三个 checker：在第一个关闭等待处取消，三个都必须已启动关闭。"""
    harness = _harness(
        _scripted(
            *[
                _response(
                    content=_json(_candidate_payload(content=f"结论：2+2=4。（第 {n} 版）"))
                )
                for n in (1, 2, 3)
            ]
        ),
        checker_handler=_scripted(
            _revision_response(description="第一版问题。"),
            _revision_response(description="第二版问题。"),
            _approved_response(),
        ),
    )
    loop = _loop(harness)

    started: list[int] = []
    barrier = asyncio.Event()
    original_close = IndependentChecker.aclose

    async def _recording_close(self):
        index = len(started)
        started.append(index)
        if index == 0:
            await barrier.wait()  # 第一个关闭等待处设屏障
        await original_close(self)

    IndependentChecker.aclose = _recording_close  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        task = asyncio.ensure_future(controller.run())
        await asyncio.wait_for(
            _wait_until(lambda: len(started) >= 3, timeout=5.0), timeout=5.0
        )
        task.cancel()
        error: BaseException | None = None
        try:
            await asyncio.wait_for(task, timeout=5.0)
        except BaseException as exc:  # noqa: BLE001
            error = exc
        # 三个对象都已启动关闭；未完成的保留登记（等待有界）。
        assert len(started) == 3
        assert len(controller._owned_tasks) == 1  # noqa: SLF001 - 在册任务登记
        assert harness.budget.snapshot().closed_reason == "closed"
        assert isinstance(error, asyncio.CancelledError), type(error)

        # 释放屏障：迟到结果只被回收，不产生新行动。
        barrier.set()
        await asyncio.sleep(0)
        for _ in range(50):
            if not controller._owned_tasks:  # noqa: SLF001
                break
            await asyncio.sleep(0.02)
        assert controller._owned_tasks == set()  # noqa: SLF001
        assert len(harness.sdks["solver"].requests) == 3
        assert len(harness.sdks["checker"].requests) == 3
    finally:
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]


async def _wait_until(predicate, *, timeout: float) -> None:
    """有界轮询等待谓词成立（测试辅助，不用于生产逻辑）。"""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        await asyncio.sleep(0.01)
    raise AssertionError("等待条件未在期限内成立")


@pytest.mark.asyncio
async def test_teardown_that_swallows_cancellation_is_bounded() -> None:
    """吞取消的清理依赖有界返回；迟到结果不产生新行动。"""
    release = asyncio.Event()
    harness = _harness(
        _scripted(_response(content=_json(_candidate_payload()))),
        checker_handler=_scripted(_approved_response()),
    )
    loop = _loop(harness)
    original_close = IndependentChecker.aclose

    async def _never_returning_close(self):
        await release.wait()

    IndependentChecker.aclose = _never_returning_close  # type: ignore[method-assign]
    try:
        controller = _controller(harness, loop)
        start = time.monotonic()
        outcome = await _run(controller)
        elapsed = time.monotonic() - start
    finally:
        release.set()
        IndependentChecker.aclose = original_close  # type: ignore[method-assign]
        await asyncio.sleep(0)

    assert isinstance(outcome, ControllerRelease)
    assert elapsed < 5.0, f"收尾必须是有界等待，实际 {elapsed:.2f}s"
    assert "checker_close_bounded" in controller.seal_diagnostics()
    # 迟到结果只被回收：不产生新的模型或工具行动（恰好一轮解题 + 一次核查）。
    assert len(harness.sdks["solver"].requests) == 1
    assert len(harness.sdks["checker"].requests) == 1

"""双路径任务 6：分角色上下文装配（角色字段矩阵、必要来源、证据/策略通道、预算与终态）。

全部用例纯内存、无网络、无模型、不读环境、不写数据库。装配层完整调用既有
`build_memory_context`（本层不复制软/硬/物理窗口算法），证据来自真实执行器的
真实登记项（calculate/course_search/load_skill）。
"""

import asyncio
import warnings
from dataclasses import dataclass
from datetime import datetime, timezone
from uuid import UUID, uuid4

import pytest

from agent.dual_path import context_builder
from agent.dual_path.budget import RunBudget, RunBudgetError, RunBudgetLimits
from agent.dual_path.context_builder import (
    LabeledMaterial,
    RoleContextError,
    RoleContextRequest,
    RoleContextResult,
    build_role_context,
)
from agent.dual_path.context_state import (
    WorkingFactSnapshot,
    WorkingStateError,
    WorkingStateSnapshot,
)
from agent.dual_path.skills import RunSkillState, skill_definition
from agent.dual_path.tool_executor import ReadOnlyToolExecutor, ToolDependencies
from agent.dual_path.tool_types import (
    CourseSearchItem,
    CourseSearchResponse,
    ToolReadError,
    TrustedToolContext,
)
from agent.dual_path.types import AnswerCandidate, ToolCallIntent
from agent.runtime_adapter import VISION_PROJECTION_HEADER
from services.runtime_context_repository import (
    MainRuntimeContext,
    RuntimeLearningProfile,
    RuntimeMessage,
    RuntimeOverviewSummary,
    RuntimePinnedMemory,
    RuntimeRetrievalCandidate,
    RuntimeRetrievalCandidates,
    RuntimeTurn,
    RuntimeVisionContext,
)
from services.token_budget import (
    ContextBudgetExceeded,
    TokenBudgetPolicy,
    estimate_message_tokens,
    estimate_messages_tokens,
    estimate_text_tokens,
)

NOW = datetime(2026, 10, 8, 12, 0, tzinfo=timezone.utc)

MARKER_PROFILE = "【精简用户画像】"
MARKER_OVERVIEW = "【会话总览摘要】"
MARKER_PIN = "【当前会话固定记忆；完整保留】"
MARKER_EVIDENCE = "【本步选中工具证据】"
MARKER_WORKING = "【工作状态（模型自述，未经程序证明）】"
MARKER_CANDIDATE = "【待核查候选（未核查）】"
MARKER_SKILL = "【方法提示，非事实证据】"
MARKER_MATERIAL = "【显式选择的外部资料】"
MARKER_CONDITIONS = "【程序声明的必要条件】"

# ---------------------------------------------------------------------------
# 共同构造
# ---------------------------------------------------------------------------


class _FakeCourseDep:
    def __init__(self, *, items: tuple[CourseSearchItem, ...] = ()) -> None:
        self.uses_query_embedding = False
        self.requests: list[object] = []
        self._items = items

    async def search(self, request: object, *, embedding: object) -> CourseSearchResponse:
        self.requests.append(request)
        return CourseSearchResponse(items=self._items)


def _policy(**overrides: object) -> TokenBudgetPolicy:
    values: dict[str, object] = {
        "mode": "main",
        "context_window_tokens": 200_000,
        "soft_limit_tokens": 2_000,
        "hard_limit_tokens": 4_000,
        "output_reserve_tokens": 500,
        "recent_turn_limit": 5,
        "recent_soft_limit_tokens": 1_200,
        "recent_hard_limit_tokens": 2_000,
    }
    values.update(overrides)
    return TokenBudgetPolicy(**values)  # type: ignore[arg-type]


def _budget(
    *, deadline: float = 1_000.0, clock: object = None
) -> RunBudget:
    return RunBudget(
        deadline=deadline,
        limits=RunBudgetLimits(
            max_solver_turns=12,
            max_model_requests=18,
            max_tool_calls=20,
            max_verification_turns=3,
            max_total_tokens=120_000,
        ),
        monotonic_clock=clock if clock is not None else (lambda: 0.0),  # type: ignore[arg-type]
    )


def _message(
    role: str,
    content: str,
    *,
    sequence_number: int,
    status: str = "completed",
    message_id: UUID | None = None,
) -> RuntimeMessage:
    return RuntimeMessage(
        id=message_id or uuid4(),
        sequence_number=sequence_number,
        role=role,
        content=content,
        status=status,
        created_at=NOW,
    )


def _turn(
    user_content: str,
    assistant_content: str,
    *,
    sequence_number: int,
    user_status: str = "completed",
    assistant_status: str = "completed",
    vision: RuntimeVisionContext | None = None,
    user_id: UUID | None = None,
    assistant_id: UUID | None = None,
) -> RuntimeTurn:
    return RuntimeTurn(
        user_message=_message(
            "user",
            user_content,
            sequence_number=sequence_number,
            status=user_status,
            message_id=user_id,
        ),
        assistant_message=_message(
            "assistant",
            assistant_content,
            sequence_number=sequence_number + 1,
            status=assistant_status,
            message_id=assistant_id,
        ),
        vision_context=vision,
    )


def _pin(
    message_id: UUID,
    *,
    content: str = "固定记忆：本题规定使用统一单位 km/h。",
    message_version: int = 3,
    sequence_number: int = 2,
    version: int = 1,
) -> RuntimePinnedMemory:
    return RuntimePinnedMemory(
        id=uuid4(),
        conversation_id=uuid4(),
        message_id=message_id,
        message_version=message_version,
        message_content=content,
        version=version,
        message_sequence_number=sequence_number,
    )


def _profile() -> RuntimeLearningProfile:
    return RuntimeLearningProfile(
        user_id=uuid4(),
        education_stage="初中",
        grade_level="八年级",
        primary_subject="数学",
        learning_goal="提高解题能力",
        detail_level="标准",
        guidance_mode="引导式",
        prefer_examples=True,
        prefer_formulas=True,
        prefer_visuals=False,
        proactive_correction=True,
        review_reminders=False,
        personalization_enabled=True,
        version=2,
    )


def _overview(content: str = "总览摘要：本会话此前讨论了方程与不等式。", end_position: int = 4) -> RuntimeOverviewSummary:
    return RuntimeOverviewSummary(
        summary_type="overview",
        start_position=1,
        end_position=end_position,
        content=content,
        coverage_version=1,
        version=1,
    )


def _retrieval(content: str = "检索候选：此前答过同类题目。") -> RuntimeRetrievalCandidates:
    return RuntimeRetrievalCandidates(
        items=(
            RuntimeRetrievalCandidate(
                kind="segment_summary",
                id=uuid4(),
                content=content,
                score=0.5,
            ),
        )
    )


def _context(**overrides: object) -> MainRuntimeContext:
    values: dict[str, object] = {
        "history": (),
        "pin": None,
        "profile": None,
        "overview": None,
        "retrieval_candidates": RuntimeRetrievalCandidates(),
        "personalization_enabled": True,
    }
    values.update(overrides)
    return MainRuntimeContext(**values)  # type: ignore[arg-type]


def _tool_context(**overrides: object) -> TrustedToolContext:
    values: dict[str, object] = {
        "user_id": uuid4(),
        "conversation_id": uuid4(),
        "run_id": uuid4(),
        "request_id": "req-0601",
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


@dataclass(frozen=True)
class _Harness:
    tool_context: TrustedToolContext
    budget: RunBudget
    executor: ReadOnlyToolExecutor
    skill_state: RunSkillState | None


def _harness(
    *,
    course_id: UUID | None = None,
    course_items: tuple[CourseSearchItem, ...] = (),
    skill_path: str | None = None,
    budget: RunBudget | None = None,
) -> _Harness:
    tool_context = _tool_context(
        authorized_course_ids=frozenset({course_id}) if course_id else frozenset()
    )
    budget = budget if budget is not None else _budget()
    skill_state = (
        RunSkillState(run_id=tool_context.run_id, path=skill_path)
        if skill_path is not None
        else None
    )
    executor = ReadOnlyToolExecutor(
        context=tool_context,
        budget=budget,
        dependencies=ToolDependencies(
            course_search_dependency=(
                _FakeCourseDep(items=course_items) if course_id else None
            ),
            skill_state=skill_state,
        ),
    )
    return _Harness(
        tool_context=tool_context,
        budget=budget,
        executor=executor,
        skill_state=skill_state,
    )


def _intent(tool_name: str, arguments: dict[str, object]) -> ToolCallIntent:
    return ToolCallIntent(tool_name=tool_name, arguments=arguments)  # type: ignore[arg-type]


async def _register_evidence(
    executor: ReadOnlyToolExecutor, tool_name: str, arguments: dict[str, object]
) -> str:
    observation = await executor.execute(_intent(tool_name, arguments), purpose="work")
    assert observation.status == "ok"
    assert observation.evidence_id is not None
    return observation.evidence_id


async def _calc_evidence(executor: ReadOnlyToolExecutor, expression: str = "x+1") -> str:
    return await _register_evidence(
        executor, "calculate", {"tasks": [{"operation": "simplify", "expression": expression}]}
    )


async def _skill_evidence(executor: ReadOnlyToolExecutor, skill_id: str = "algebra") -> str:
    return await _register_evidence(executor, "load_skill", {"skill_id": skill_id})


def _working_snapshot(
    *,
    fact: str = "已确认 x = 1 是解；单位 km/h。",
    marker: str = "探索标记：试过直接开方",
    run_id: UUID | None = None,
) -> WorkingStateSnapshot:
    rendered = (
        "当前工作事实（模型主张，未经核查）\n"
        f"1. {fact}\n\n"
        f"方法与探索：\n1. {marker}"
    )
    tokens = estimate_text_tokens(rendered)
    return WorkingStateSnapshot(
        run_id=run_id if run_id is not None else uuid4(),
        facts=(WorkingFactSnapshot(fact=fact, evidence_ids=()),),
        open_questions=(),
        method_adjustments=(marker,),
        evidence_ids=(),
        rendered_text=rendered,
        estimated_tokens=tokens,
        within_target=tokens <= 2_000,
    )


def _candidate(content: str = "候选答案：x = 1 或 x = -1。") -> AnswerCandidate:
    return AnswerCandidate(content=content)


def _request(role: str, **overrides: object) -> RoleContextRequest:
    values: dict[str, object] = {
        "role": role,
        "policy": _policy(),
        "system_prompt": "你是受控的解题助手。",
        "effective_question": "请解答：解方程 x²-1=0。",
        "context": _context(),
    }
    values.update(overrides)
    return RoleContextRequest(**values)  # type: ignore[arg-type]


def _texts(result: RoleContextResult) -> str:
    return "\n\n".join(message.content for message in result.messages)


def _sdk_text(result: RoleContextResult) -> str:
    """实际发往 SDK 的消息正文（sdk_messages 是新鲜副本，逐条取 content）。"""
    return "\n\n".join(str(message["content"]) for message in result.sdk_messages())


# === 四角色正向组 ===


@pytest.mark.asyncio
async def test_classifier_role_fields() -> None:
    harness = _harness()
    older = _turn("历史问一：求导。", "历史答一：结果为 2x。", sequence_number=1)
    newest = _turn("历史问二：化简。", "历史答二：结果为 x。", sequence_number=3)
    pin = _pin(uuid4(), content="固定记忆：本会话只用整数解。")
    request = _request(
        "classifier",
        context=_context(
            history=(older, newest),
            pin=pin,
            profile=_profile(),
            overview=_overview(),
            retrieval_candidates=_retrieval(),
        ),
        required_conditions=("题目要求写出定义域",),
    )
    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)

    assert result.role == "classifier"
    assert "请解答：解方程 x²-1=0。" in text
    assert MARKER_CONDITIONS in text and "题目要求写出定义域" in text
    assert "历史问一：求导。" in text and "历史答一：结果为 2x。" in text
    assert "历史问二：化简。" in text and "历史答二：结果为 x。" in text
    # 未声明 pin_required：完整 Pin 不进入；画像/总览/检索候选整体禁入。
    assert MARKER_PIN not in text and pin.message_content not in text
    assert MARKER_PROFILE not in text and MARKER_OVERVIEW not in text
    assert "检索候选：此前答过同类题目。" not in text
    assert MARKER_EVIDENCE not in text and MARKER_WORKING not in text
    assert MARKER_SKILL not in text
    assert result.working_state_included is False
    assert result.selected_evidence_ids == ()
    assert result.used_skills == ()


@pytest.mark.asyncio
async def test_classifier_pin_required_includes_full_pin() -> None:
    harness = _harness()
    history = (_turn("历史问：化简。", "历史答：结果为 x。", sequence_number=1),)
    pin = _pin(uuid4(), content="固定记忆正文：以后答题统一用 km/h。")
    request = _request(
        "classifier",
        context=_context(history=history, pin=pin),
        pin_required=True,
    )
    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)

    assert MARKER_PIN in text
    assert text.count("固定记忆正文：以后答题统一用 km/h。") == 1


@pytest.mark.asyncio
async def test_simple_generator_role_fields() -> None:
    harness = _harness(skill_path="agent")
    evidence = await _calc_evidence(harness.executor)
    await _skill_evidence(harness.executor, "algebra")
    kept = _turn("必要问：解方程 x+1=0。", "必要答：x=-1。", sequence_number=1)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=3)
    pin = _pin(uuid4(), content="固定记忆：本会话只用整数解。")
    request = _request(
        "simple_generator",
        context=_context(
            history=(kept, optional),
            pin=pin,
            profile=_profile(),
            overview=_overview(end_position=1),
        ),
        required_message_ids=(
            (kept.user_message.id, None),
            (kept.assistant_message.id, None),
        ),
        include_overview=True,
        selected_evidence_ids=(evidence,),
        selected_skill_ids=("algebra",),
        materials=(LabeledMaterial(text="外部资料正文：单位换算表。", source="教材", version="2026.1"),),
    )
    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)
    definition = skill_definition("algebra")

    assert result.role == "simple_generator"
    assert "必要问：解方程 x+1=0。" in text and "必要答：x=-1。" in text
    assert "可选问：今天的题。" not in text  # 必要完整历史：非必要轮不进
    assert MARKER_OVERVIEW in text
    assert text.count(MARKER_PROFILE) == 1  # 精简单块
    assert MARKER_PIN in text and "本会话只用整数解" in text
    assert MARKER_MATERIAL in text
    assert "单位换算表。" in text and "教材" in text and "2026.1" in text
    assert MARKER_EVIDENCE in text and evidence in text
    assert MARKER_SKILL in text and definition.rendered_text in text
    assert result.used_skills == (("algebra", definition.version),)
    assert result.selected_evidence_ids == (evidence,)


@pytest.mark.asyncio
async def test_solver_role_fields() -> None:
    harness = _harness(skill_path="agent")
    chosen = await _calc_evidence(harness.executor, "x+1")
    unselected = await _calc_evidence(harness.executor, "y+2")
    await _skill_evidence(harness.executor, "algebra")
    await _skill_evidence(harness.executor, "geometry")
    first = _turn("历史问一：求导。", "历史答一：结果为 2x。", sequence_number=1)
    second = _turn("历史问二：化简。", "历史答二：结果为 x。", sequence_number=3)
    pin = _pin(uuid4(), content="固定记忆：本会话只用整数解。")
    request = _request(
        "solver",
        context=_context(
            history=(first, second),
            pin=pin,
            profile=_profile(),
            overview=_overview(),
            retrieval_candidates=_retrieval(),
        ),
        working_snapshot=_working_snapshot(run_id=harness.tool_context.run_id),
        include_overview=True,
        selected_evidence_ids=(chosen,),
        selected_skill_ids=("algebra", "geometry"),
    )
    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)

    assert result.role == "solver"
    assert "历史问一：求导。" in text and "历史答一：结果为 2x。" in text
    assert "历史问二：化简。" in text
    assert MARKER_OVERVIEW in text
    assert MARKER_PIN in text and "本会话只用整数解" in text
    assert MARKER_WORKING in text and "探索标记：试过直接开方" in text
    assert MARKER_EVIDENCE in text and chosen in text
    assert unselected not in text  # 未选择的证据不进
    assert text.count(MARKER_SKILL) == 2
    assert skill_definition("geometry").rendered_text in text
    assert MARKER_PROFILE not in text  # solver 不带画像
    assert MARKER_CANDIDATE not in text
    assert "检索候选：此前答过同类题目。" not in text  # 长期记忆候选不进 solver
    assert result.working_state_included is True
    assert result.used_skills == (("algebra", "1"), ("geometry", "1"))


@pytest.mark.asyncio
async def test_checker_role_fields() -> None:
    harness = _harness(skill_path="agent")
    check_evidence = await _calc_evidence(harness.executor, "x**2-1")
    skill_evidence_id = await _skill_evidence(harness.executor, "algebra")
    declared = _turn(
        "声明问：解方程 x²-1=0。", "声明答：x=1 或 x=-1。", sequence_number=1
    )
    unrelated = _turn("无关问：三角形面积。", "无关答：底乘高除二。", sequence_number=3)
    candidate = _candidate()
    request = _request(
        "checker",
        context=_context(
            history=(declared, unrelated),
            pin=_pin(uuid4(), content="固定记忆：本会话只用整数解。"),
            profile=_profile(),
            overview=_overview(),
            retrieval_candidates=_retrieval(),
        ),
        candidate=candidate,
        required_conditions=("必须核对增根",),
        required_message_ids=(
            (declared.user_message.id, None),
            (declared.assistant_message.id, None),
        ),
        selected_evidence_ids=(check_evidence, skill_evidence_id),
        selected_skill_ids=("algebra",),
    )
    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)
    definition = skill_definition("algebra")

    assert result.role == "checker"
    assert "请解答：解方程 x²-1=0。" in text  # 原题
    assert MARKER_CONDITIONS in text and "必须核对增根" in text
    assert MARKER_CANDIDATE in text and candidate.content in text
    assert "声明问：解方程 x²-1=0。" in text and "声明答：x=1 或 x=-1。" in text
    assert "无关问：三角形面积。" not in text  # 仅声明必要项
    assert MARKER_EVIDENCE in text and check_evidence in text
    # 策略经方法通道：核查清单逐条进入；不贴整份正文（不重复贴全文）。
    assert MARKER_SKILL in text
    for item in definition.checklist:
        assert item in text
    assert "常见错误：" not in text
    assert skill_evidence_id not in text
    # 未声明 pin_required / 非必要总览：整体不进。
    assert MARKER_PIN not in text and "只用整数解" not in text
    assert MARKER_PROFILE not in text and MARKER_OVERVIEW not in text
    assert result.working_state_included is False
    assert result.used_skills == (("algebra", definition.version),)


# === checker 静默隔离组（反证②锚点：单一守卫点） ===


def _anchored_checker_request(
    check_evidence: str, run_id: UUID
) -> RoleContextRequest:
    """带全部可选标记来源的 checker 请求：静默隔离证据用。"""
    declared = _turn(
        "声明问：解方程 x²-1=0。", "声明答：x=1 或 x=-1。", sequence_number=1
    )
    return _request(
        "checker",
        context=_context(
            history=(declared,),
            pin=_pin(uuid4(), content="固定记忆：本会话只用整数解。"),
            profile=_profile(),
            overview=_overview(),
            retrieval_candidates=_retrieval(),
        ),
        candidate=_candidate(),
        working_snapshot=_working_snapshot(run_id=run_id),
        # checker 只带声明的必要历史：锚点请求显式声明，避免依赖"空引用回退全量"。
        required_message_ids=(
            (declared.user_message.id, None),
            (declared.assistant_message.id, None),
        ),
        selected_evidence_ids=(check_evidence,),
    )


@pytest.mark.asyncio
async def test_checker_isolates_marked_sources_silently() -> None:
    harness = _harness(skill_path="agent")
    check_evidence = await _calc_evidence(harness.executor, "x**2-1")
    request = _anchored_checker_request(check_evidence, harness.tool_context.run_id)

    # 隔离而非拒绝：请求合法，整体成功，但标记来源整体不进最终 messages。
    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)

    assert MARKER_PROFILE not in text
    assert MARKER_OVERVIEW not in text
    assert "检索候选：此前答过同类题目。" not in text
    assert MARKER_WORKING not in text and "探索标记：试过直接开方" not in text
    assert result.working_state_included is False
    # 未声明 pin_required：Pin 同样不进。
    assert MARKER_PIN not in text and "只用整数解" not in text


@pytest.mark.asyncio
async def test_checker_isolation_keeps_required_channels() -> None:
    harness = _harness(skill_path="agent")
    check_evidence = await _calc_evidence(harness.executor, "x**2-1")
    request = _anchored_checker_request(check_evidence, harness.tool_context.run_id)

    result = await build_role_context(request=request, executor=harness.executor)
    text = _texts(result)

    # 对照：必备通道不得被隔离误伤。
    assert MARKER_CANDIDATE in text and "候选答案：x = 1 或 x = -1。" in text
    assert MARKER_EVIDENCE in text and check_evidence in text
    assert "声明问：解方程 x²-1=0。" in text


# === 角色字段拒绝组 ===


@pytest.mark.asyncio
async def test_classifier_rejects_candidate_evidence_and_skills() -> None:
    harness = _harness(skill_path="agent")
    evidence = await _calc_evidence(harness.executor)
    await _skill_evidence(harness.executor, "algebra")

    with pytest.raises(RoleContextError) as candidate_failure:
        await build_role_context(
            request=_request("classifier", candidate=_candidate()),
            executor=harness.executor,
        )
    assert candidate_failure.value.code == "role_field_not_allowed"

    with pytest.raises(RoleContextError) as evidence_failure:
        await build_role_context(
            request=_request("classifier", selected_evidence_ids=(evidence,)),
            executor=harness.executor,
        )
    assert evidence_failure.value.code == "role_field_not_allowed"

    with pytest.raises(RoleContextError) as skill_failure:
        await build_role_context(
            request=_request("classifier", selected_skill_ids=("algebra",)),
            executor=harness.executor,
        )
    assert skill_failure.value.code == "role_field_not_allowed"


@pytest.mark.asyncio
async def test_classifier_rejects_materials() -> None:
    """任务 11：资料通道只对求解与核查角色开放，其余角色仍然显式拒绝。"""
    harness = _harness()
    material = LabeledMaterial(text="外部资料正文：单位换算表。", source="教材")

    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("classifier", materials=(material,)),
            executor=harness.executor,
        )
    assert failure.value.code == "role_field_not_allowed"


@pytest.mark.asyncio
async def test_checker_materials_are_assembled_with_source_and_version() -> None:
    """任务 11：核查角色放开"显式必要资料与本段反馈"通道（其余隔离不变）。"""
    harness = _harness()
    result = await build_role_context(
        request=_request(
            "checker",
            candidate=_candidate(),
            materials=(
                LabeledMaterial(
                    text="核查必要资料：题目给定条件是整数解。", source="升级资料", version="v1"
                ),
                LabeledMaterial(
                    text="本段工具反馈：计算 2+2 得 4。",
                    source="tool_feedback:calculate",
                    version="ev-0123456789ab",
                ),
            ),
        ),
        executor=harness.executor,
    )
    text = _texts(result)
    sdk_text = _sdk_text(result)

    assert MARKER_MATERIAL in text
    for value in (
        "核查必要资料：题目给定条件是整数解。",
        "升级资料",
        "本段工具反馈：计算 2+2 得 4。",
        "tool_feedback:calculate",
        "ev-0123456789ab",
    ):
        assert value in text
        assert value in sdk_text
    # 隔离不变：画像、总览、工作块与检索候选仍不进入核查装配。
    assert MARKER_PROFILE not in text and MARKER_OVERVIEW not in text
    assert MARKER_WORKING not in text
    assert result.working_state_included is False


@pytest.mark.asyncio
async def test_solver_materials_are_assembled_with_source_and_version() -> None:
    """任务 10：solver 显式资料接通（来源与版本逐项进入真实消息正文）。"""
    harness = _harness()
    result = await build_role_context(
        request=_request(
            "solver",
            materials=(
                LabeledMaterial(
                    text="外部资料正文：单位换算表。", source="教材", version="2026.1"
                ),
                LabeledMaterial(
                    text="程序反馈正文：上次工具参数无效。",
                    source="tool_feedback:calculate",
                    version="ev-0123456789ab",
                ),
            ),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert MARKER_MATERIAL in text
    for value in (
        "外部资料正文：单位换算表。",
        "教材",
        "2026.1",
        "程序反馈正文：上次工具参数无效。",
        "tool_feedback:calculate",
        "ev-0123456789ab",
    ):
        assert value in text
        assert value in _sdk_text(result)


@pytest.mark.asyncio
async def test_solver_retained_material_survives_required_rebuild() -> None:
    """任务 10：保留标记的资料在必要历史重建后仍在实际 SDK 消息中。"""
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)
    material = LabeledMaterial(
        text="保留资料正文：上次工具反馈 2+2=4。",
        source="tool_feedback:calculate",
        version="ev-0123456789ab",
        retained_for_rebuild=True,
    )

    result = await build_role_context(
        request=_request(
            "solver",
            policy=policy,
            context=_context(history=(required_one, required_two, optional)),
            required_message_ids=(
                (required_one.user_message.id, None),
                (required_two.assistant_message.id, None),
            ),
            materials=(material,),
        ),
        executor=harness.executor,
    )
    text = _texts(result)
    sdk_text = _sdk_text(result)

    assert result.rebuilt_for_required is True
    for value in (
        "保留资料正文：上次工具反馈 2+2=4。",
        "tool_feedback:calculate",
        "ev-0123456789ab",
    ):
        assert value in text
        assert value in sdk_text
    assert "可选问：今天的题。" not in text  # 重建仍剔除未标记的可选历史


@pytest.mark.asyncio
async def test_solver_unmarked_material_is_dropped_by_required_rebuild() -> None:
    """默认 False 的既有材料在重建分支仍不保留（与既有行为一致）。"""
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)
    material = LabeledMaterial(text="未标记资料正文：历史草稿。", source="教材")

    result = await build_role_context(
        request=_request(
            "solver",
            policy=policy,
            context=_context(history=(required_one, required_two, optional)),
            required_message_ids=(
                (required_one.user_message.id, None),
                (required_two.assistant_message.id, None),
            ),
            materials=(material,),
        ),
        executor=harness.executor,
    )

    assert result.rebuilt_for_required is True
    assert "未标记资料正文：历史草稿。" not in _texts(result)


@pytest.mark.asyncio
async def test_checker_retained_material_survives_required_rebuild() -> None:
    """任务 11：核查角色的保留资料在必要历史重建后仍在真实 SDK 消息里。"""
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("核查必要一", 600, sequence_number=1)
    required_two = _sized_turn("核查必要二", 600, sequence_number=3)
    material = LabeledMaterial(
        text="核查保留资料：上次工具反馈 2+2=4。",
        source="tool_feedback:calculate",
        version="ev-0123456789ab",
        retained_for_rebuild=True,
    )

    result = await build_role_context(
        request=_request(
            "checker",
            candidate=_candidate(),
            policy=policy,
            context=_context(history=(required_one, required_two)),
            required_message_ids=(
                (required_one.user_message.id, None),
                (required_two.assistant_message.id, None),
            ),
            materials=(material,),
        ),
        executor=harness.executor,
    )
    text = _texts(result)
    sdk_text = _sdk_text(result)

    assert result.rebuilt_for_required is True
    for value in (
        "核查保留资料：上次工具反馈 2+2=4。",
        "tool_feedback:calculate",
        "ev-0123456789ab",
    ):
        assert value in text
        assert value in sdk_text


@pytest.mark.asyncio
async def test_checker_unmarked_material_is_dropped_by_required_rebuild() -> None:
    """未标记的核查资料在重建分支按既有口径丢弃（与求解角色一致）。"""
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("核查必要一", 600, sequence_number=1)
    required_two = _sized_turn("核查必要二", 600, sequence_number=3)
    material = LabeledMaterial(text="核查未标记资料：历史草稿。", source="教材")

    result = await build_role_context(
        request=_request(
            "checker",
            candidate=_candidate(),
            policy=policy,
            context=_context(history=(required_one, required_two)),
            required_message_ids=(
                (required_one.user_message.id, None),
                (required_two.assistant_message.id, None),
            ),
            materials=(material,),
        ),
        executor=harness.executor,
    )

    assert result.rebuilt_for_required is True
    assert "核查未标记资料：历史草稿。" not in _texts(result)


@pytest.mark.asyncio
async def test_retained_material_over_hard_limit_raises_controlled_error() -> None:
    """保留块使重建后越过限额：受控异常，不静默丢弃、不截断。

    真实链路的缺失项取决于装配层裁剪口径：保留块本身不参与裁剪，被裁掉的是
    较旧的必要轮次，因此该场景报 `required_source_dropped`（探针实测：保留资料
    2557 字仍在最终消息中，必要一缺席，non_pin 3789 ≤ 软限 4000）。三种受控码
    都满足"整体拒绝、零部分输出"的冻结要求，故都接受。
    """
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)
    huge = LabeledMaterial(
        text="超限资料正文：" + "字" * 2_500,
        source="tool_feedback:calculate",
        retained_for_rebuild=True,
    )

    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                policy=policy,
                context=_context(history=(required_one, required_two, optional)),
                required_message_ids=(
                    (required_one.user_message.id, None),
                    (required_two.assistant_message.id, None),
                ),
                materials=(huge,),
            ),
            executor=harness.executor,
        )
    assert failure.value.code in (
        "context_budget_exceeded",
        "required_source_dropped",
        "required_feedback_dropped",
    )


@pytest.mark.asyncio
async def test_retained_material_missing_after_rebuild_is_rejected(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """发布前复查接线：装配层若没把带保留标记的资料放进最终消息，本层整体拒绝。

    这是对守卫本身的接线测试（真实装配路径不会裁剪工具上下文，故平时不可达）：
    把"保留资料是否在最终消息里"的判定强制为否，必须得到 required_feedback_dropped，
    绝不静默放行。
    """
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)
    material = LabeledMaterial(
        text="保留资料正文：上次工具反馈 2+2=4。",
        source="tool_feedback:calculate",
        retained_for_rebuild=True,
    )

    monkeypatch.setattr(
        context_builder, "_retained_present", lambda materials, result: False
    )

    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                policy=policy,
                context=_context(history=(required_one, required_two, optional)),
                required_message_ids=(
                    (required_one.user_message.id, None),
                    (required_two.assistant_message.id, None),
                ),
                materials=(material,),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "required_feedback_dropped"


@pytest.mark.asyncio
async def test_material_retention_flag_must_be_strict_bool() -> None:
    harness = _harness()
    for bad in (1, 0, "true", None):
        with pytest.raises(RoleContextError) as failure:
            await build_role_context(
                request=_request(
                    "solver",
                    materials=(
                        LabeledMaterial(
                            text="资料正文。", source="教材", retained_for_rebuild=bad
                        ),
                    ),
                ),
                executor=harness.executor,
            )
        assert failure.value.code == "material_retention_invalid"


@pytest.mark.asyncio
async def test_retention_flag_is_limited_to_solver_and_checker() -> None:
    """任务 11：保留标记只对求解与核查角色有效；其余角色仍然显式拒绝。"""
    harness = _harness()
    flagged = LabeledMaterial(text="资料正文。", source="教材", retained_for_rebuild=True)

    for role in ("classifier", "simple_generator"):
        with pytest.raises(RoleContextError) as failure:
            await build_role_context(
                request=_request(role, materials=(flagged,)),
                executor=harness.executor,
            )
        assert failure.value.code == "role_field_not_allowed"

    result = await build_role_context(
        request=_request("checker", candidate=_candidate(), materials=(flagged,)),
        executor=harness.executor,
    )
    assert "资料正文。" in _texts(result)


@pytest.mark.asyncio
async def test_solver_rejects_candidate() -> None:
    harness = _harness()
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("solver", candidate=_candidate()),
            executor=harness.executor,
        )
    assert failure.value.code == "role_field_not_allowed"


@pytest.mark.asyncio
async def test_checker_requires_candidate() -> None:
    harness = _harness()
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("checker"), executor=harness.executor
        )
    assert failure.value.code == "candidate_required"
    assert "候选" in str(failure.value)


@pytest.mark.asyncio
async def test_vision_state_must_be_sufficient() -> None:
    harness = _harness()
    for state in ("needs_clarification", "needs_reupload"):
        with pytest.raises(RoleContextError) as failure:
            await build_role_context(
                request=_request("solver", vision_state=state),
                executor=harness.executor,
            )
        assert failure.value.code == "vision_analysis_insufficient"

    ok = await build_role_context(
        request=_request("solver", vision_state="sufficient"),
        executor=harness.executor,
    )
    assert ok.role == "solver"


@pytest.mark.asyncio
async def test_solver_full_payload_must_be_selected() -> None:
    harness = _harness()
    chosen = await _calc_evidence(harness.executor)
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request(
                "solver",
                selected_evidence_ids=(chosen,),
                full_payload_evidence_ids=("ev-0123456789ab",),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "full_payload_not_selected"


@pytest.mark.asyncio
async def test_checker_skill_must_be_loaded() -> None:
    harness = _harness(skill_path="agent")
    await _skill_evidence(harness.executor, "algebra")
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("checker", selected_skill_ids=("geometry",)),
            executor=harness.executor,
        )
    assert failure.value.code == "selected_not_loaded"


@pytest.mark.asyncio
async def test_simple_generator_skill_limit() -> None:
    harness = _harness(skill_path="agent")
    await _skill_evidence(harness.executor, "algebra")
    await _skill_evidence(harness.executor, "geometry")
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("simple_generator", selected_skill_ids=("algebra", "geometry")),
            executor=harness.executor,
        )
    assert failure.value.code == "skill_limit_exceeded"


# === 证据通道组 ===


def _course_harness() -> tuple[_Harness, UUID]:
    course_id = uuid4()
    item = CourseSearchItem(
        course_id=course_id,
        chunk_id="chunk-1",
        content="资料摘录正文：1 m/s = 3.6 km/h。",
        source_type="lesson",
        version="2026.1",
    )
    return _harness(course_id=course_id, course_items=(item,)), course_id


@pytest.mark.asyncio
async def test_evidence_excerpt_block_keeps_sources_and_completeness() -> None:
    harness, _ = _course_harness()
    evidence = await _register_evidence(
        harness.executor, "course_search", {"query": "单位换算"}
    )
    record = await harness.executor.read_evidence(evidence)
    source = record.sources[0]
    stats_before = harness.executor.stats()

    result = await build_role_context(
        request=_request("solver", selected_evidence_ids=(evidence,)),
        executor=harness.executor,
    )
    text = _texts(result)

    assert MARKER_EVIDENCE in text
    assert f"编号：{evidence}" in text
    assert record.excerpt in text
    assert f"摘录完整：{'是' if record.excerpt_complete else '否'}" in text
    assert f"省略条数：{record.omitted_items}" in text
    assert f"来源：{source.kind}/{source.identifier}" in text
    assert source.source_type in text and source.version in text
    assert record.payload_json not in text  # 默认摘录：完整载荷不进入
    assert result.selected_evidence_ids == (evidence,)
    assert harness.executor.stats() == stats_before  # 读取不重跑工具、不新增尝试


@pytest.mark.asyncio
async def test_full_payload_evidence_uses_entire_payload() -> None:
    harness, _ = _course_harness()
    evidence = await _register_evidence(
        harness.executor, "course_search", {"query": "单位换算"}
    )
    record = await harness.executor.read_evidence(evidence)

    result = await build_role_context(
        request=_request(
            "solver",
            selected_evidence_ids=(evidence,),
            full_payload_evidence_ids=(evidence,),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert MARKER_EVIDENCE in text
    assert record.payload_json in text  # 显式全文：整份规范 JSON 原样进入
    assert "正文（全文）" in text


@pytest.mark.asyncio
async def test_unknown_and_foreign_evidence_ids_rejected() -> None:
    harness = _harness()
    other = _harness()
    foreign = await _calc_evidence(other.executor)

    with pytest.raises(ToolReadError) as unknown:
        await build_role_context(
            request=_request("solver", selected_evidence_ids=("ev-0123456789ab",)),
            executor=harness.executor,
        )
    assert unknown.value.code == "tool_evidence_not_found"

    with pytest.raises(ToolReadError) as foreign_failure:
        await build_role_context(
            request=_request("solver", selected_evidence_ids=(foreign,)),
            executor=harness.executor,
        )
    assert foreign_failure.value.code == "tool_evidence_not_found"


# === 保真与视觉组 ===


@pytest.mark.asyncio
async def test_effective_question_keeps_image_conditions_verbatim() -> None:
    harness = _harness()
    question = (
        "请解答：解方程 x²-1=0。\n\n【本轮图片条件】图上标注 x 轴上限为 3，闭区间。"
    )
    result = await build_role_context(
        request=_request("solver", effective_question=question),
        executor=harness.executor,
    )
    text = _texts(result)

    assert question in text  # 唯一组装路径：逐字符保留，不做字符串去重
    assert VISION_PROJECTION_HEADER not in text  # 不注入独立初读块


@pytest.mark.asyncio
async def test_history_vision_projection_is_single_with_history() -> None:
    harness = _harness()
    turn = _turn(
        "历史问：图上三角形底边多长？",
        "历史答：底边 6 厘米。",
        sequence_number=1,
        vision=RuntimeVisionContext(
            status="sufficient", compact_projection="图上标注底边为 6 厘米。"
        ),
    )
    result = await build_role_context(
        request=_request("solver", context=_context(history=(turn,))),
        executor=harness.executor,
    )
    text = _texts(result)

    assert text.count(VISION_PROJECTION_HEADER) == 1  # 随历史追加一次，不重复
    assert "图上标注底边为 6 厘米。" in text
    assert "历史答：底边 6 厘米。" in text


# === Pin 与轮次组 ===


@pytest.mark.asyncio
async def test_classifier_keeps_only_recent_turns_in_pairs() -> None:
    harness = _harness()
    older = _turn("旧问：求导。", "旧答：2x。", sequence_number=1)
    newest = _turn("新问：化简。", "新答：x。", sequence_number=3)
    result = await build_role_context(
        request=_request(
            "classifier",
            policy=_policy(recent_turn_limit=1),
            context=_context(history=(older, newest)),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert "新问：化简。" in text and "新答：x。" in text
    assert "旧问：求导。" not in text and "旧答：2x。" not in text  # 成对裁剪，无孤儿


@pytest.mark.asyncio
async def test_solver_keeps_full_pin_content_once() -> None:
    harness = _harness()
    body = "固定记忆正文：" + "单位换算统一使用 km/h；" * 40
    pin = _pin(uuid4(), content=body)
    turn = _turn("历史问：化简。", "历史答：结果为 x。", sequence_number=1)
    result = await build_role_context(
        request=_request("solver", context=_context(history=(turn,), pin=pin)),
        executor=harness.executor,
    )
    text = _texts(result)

    assert MARKER_PIN in text
    assert text.count(body) == 1  # 完整保留且不重复


# === 必要历史组 ===

_TIGHT_SOFT = {
    "soft_limit_tokens": 1_200,
    "hard_limit_tokens": 4_000,
    "recent_soft_limit_tokens": 1_200,
    "recent_hard_limit_tokens": 3_000,
}


def _sized_turn(prefix: str, chars: int, *, sequence_number: int) -> RuntimeTurn:
    return _turn(
        f"{prefix}问：" + "字" * chars,
        f"{prefix}答：" + "字" * chars,
        sequence_number=sequence_number,
    )


def _turn_cost(turn: RuntimeTurn) -> int:
    """与既有助手 `_select_recent_history` 相同的成本口径（逐条消息求和）。"""
    return estimate_message_tokens(
        turn.user_message.content
    ) + estimate_message_tokens(turn.assistant_message.content)


@pytest.mark.asyncio
async def test_required_satisfied_by_plain_assembly() -> None:
    harness = _harness()
    newest = _turn("新问：化简。", "新答：x。", sequence_number=3)
    older = _turn("旧问：求导。", "旧答：2x。", sequence_number=1)
    result = await build_role_context(
        request=_request(
            "solver",
            context=_context(history=(older, newest)),
            required_message_ids=(
                (newest.user_message.id, None),
                (newest.assistant_message.id, None),
            ),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert "新问：化简。" in text and "新答：x。" in text
    assert result.rebuilt_for_required is False
    assert result.over_original_soft_limit is False


@pytest.mark.asyncio
async def test_required_rebuild_keeps_turn_and_drops_optional() -> None:
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)
    # 前提：两轮必要历史各自与合计都在 recent 硬预算内。
    assert _turn_cost(required_one) <= policy.recent_hard_limit_tokens
    assert (
        _turn_cost(required_one) + _turn_cost(required_two)
        <= policy.recent_hard_limit_tokens
    )
    assert (
        _turn_cost(required_one) + _turn_cost(required_two)
        > policy.soft_limit_tokens
    )

    result = await build_role_context(
        request=_request(
            "solver",
            policy=policy,
            context=_context(
                history=(required_one, required_two, optional),
                retrieval_candidates=_retrieval(),
            ),
            required_message_ids=(
                (required_one.user_message.id, None),
                (required_two.assistant_message.id, None),
            ),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert result.rebuilt_for_required is True
    assert "必要一问：" in text and "必要一答：" in text
    assert "必要二问：" in text and "必要二答：" in text
    assert "可选问：今天的题。" not in text  # B：可选历史去掉
    assert "检索候选：此前答过同类题目。" not in text
    assert result.over_original_soft_limit is True  # 按原软目标记录


@pytest.mark.asyncio
async def test_rebuild_only_relaxes_soft_targets(monkeypatch: pytest.MonkeyPatch) -> None:
    import services.memory_context_builder as memory_context_builder

    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)

    calls: list[tuple[object, TokenBudgetPolicy]] = []
    real = memory_context_builder.build_memory_context

    def _spy(request: object, policy_arg: TokenBudgetPolicy) -> object:
        calls.append((request, policy_arg))
        return real(request, policy_arg)  # type: ignore[arg-type]

    monkeypatch.setattr(memory_context_builder, "build_memory_context", _spy)

    result = await build_role_context(
        request=_request(
            "solver",
            policy=policy,
            context=_context(history=(required_one, required_two, optional)),
            required_message_ids=(
                (required_one.user_message.id, None),
                (required_two.user_message.id, None),
            ),
        ),
        executor=harness.executor,
    )

    assert result.rebuilt_for_required is True
    assert len(calls) == 2  # A 普通装配 + B 必要重建
    first_request, first_policy = calls[0]
    second_request, second_policy = calls[1]
    assert first_policy == policy  # A 原样
    # B 只放宽两个软目标；其余逐字段不变。
    assert second_policy.soft_limit_tokens == policy.hard_limit_tokens
    assert second_policy.recent_soft_limit_tokens == policy.recent_hard_limit_tokens
    assert second_policy.recent_turn_limit == policy.recent_turn_limit
    assert second_policy.hard_limit_tokens == policy.hard_limit_tokens
    assert second_policy.recent_hard_limit_tokens == policy.recent_hard_limit_tokens
    assert second_policy.context_window_tokens == policy.context_window_tokens
    assert second_policy.output_reserve_tokens == policy.output_reserve_tokens
    assert second_policy.mode == policy.mode
    # B 请求：仅必要轮次；可选历史/检索候选去除；未声明总览则为空。
    assert tuple(
        turn.user_message.id for turn in second_request.main_history  # type: ignore[attr-defined]
    ) == (str(required_one.user_message.id), str(required_two.user_message.id))
    # B 请求整体去掉检索候选：请求字段是序列（元组）而非仓库容器，故按空序列断言。
    assert not second_request.retrieval_candidates  # type: ignore[attr-defined]
    assert second_request.overview is None  # type: ignore[attr-defined]
    assert len(first_request.main_history) == 3  # type: ignore[attr-defined]


@pytest.mark.asyncio
async def test_required_turn_limit_exceeded() -> None:
    harness = _harness()
    policy = _policy(recent_turn_limit=1)
    first = _turn("第一问：求导。", "第一答：2x。", sequence_number=1)
    second = _turn("第二问：化简。", "第二答：x。", sequence_number=3)
    newest = _turn("第三问：代入。", "第三答：1。", sequence_number=5)

    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                policy=policy,
                context=_context(history=(first, second, newest)),
                required_message_ids=(
                    (first.user_message.id, None),
                    (second.user_message.id, None),
                ),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "required_history_turn_limit_exceeded"


@pytest.mark.asyncio
async def test_required_two_turns_each_under_hard_but_sum_over() -> None:
    harness = _harness()
    policy = _policy(**{**_TIGHT_SOFT, "recent_hard_limit_tokens": 2_000})
    required_one = _sized_turn("必要一", 600, sequence_number=1)
    required_two = _sized_turn("必要二", 600, sequence_number=3)
    optional = _turn("可选问：今天的题。", "可选答：略。", sequence_number=5)
    # 前提：各自未超硬限，合计超硬限。
    assert _turn_cost(required_one) <= policy.recent_hard_limit_tokens
    assert _turn_cost(required_two) <= policy.recent_hard_limit_tokens
    assert (
        _turn_cost(required_one) + _turn_cost(required_two)
        > policy.recent_hard_limit_tokens
    )

    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                policy=policy,
                context=_context(history=(required_one, required_two, optional)),
                required_message_ids=(
                    (required_one.user_message.id, None),
                    (required_two.user_message.id, None),
                ),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "recent_history_too_large"


@pytest.mark.asyncio
async def test_required_single_turn_over_hard_rejected() -> None:
    harness = _harness()
    policy = _policy(**_TIGHT_SOFT)
    huge = _sized_turn("超硬", 2_000, sequence_number=1)
    newest = _turn("新问：化简。", "新答：x。", sequence_number=3)
    assert _turn_cost(huge) > policy.recent_hard_limit_tokens

    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                policy=policy,
                context=_context(history=(huge, newest)),
                required_message_ids=((huge.user_message.id, None),),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "recent_history_too_large"


@pytest.mark.asyncio
async def test_required_pin_message_satisfied_by_assembled_pin() -> None:
    harness = _harness()
    pin_id = uuid4()
    pin = _pin(pin_id, message_version=3, sequence_number=9)
    turn = _turn("历史问：化简。", "历史答：x。", sequence_number=1)

    result = await build_role_context(
        request=_request(
            "solver",
            context=_context(history=(turn,), pin=pin),
            required_message_ids=((pin_id, 3),),
        ),
        executor=harness.executor,
    )
    text = _texts(result)
    assert MARKER_PIN in text
    assert result.rebuilt_for_required is False  # 普通装配即可满足

    # 版本都明确且不同：不抵扣。
    with pytest.raises(ContextBudgetExceeded) as version_failure:
        await build_role_context(
            request=_request(
                "solver",
                context=_context(history=(turn,), pin=pin),
                required_message_ids=((pin_id, 5),),
            ),
            executor=harness.executor,
        )
    assert version_failure.value.code == "required_source_missing"

    # 未装配 Pin 的角色（classifier 未 pin_required）：同一引用不满足。
    with pytest.raises(ContextBudgetExceeded) as unassembled:
        await build_role_context(
            request=_request(
                "classifier",
                context=_context(history=(turn,), pin=pin),
                required_message_ids=((pin_id, None),),
            ),
            executor=harness.executor,
        )
    assert unassembled.value.code == "required_source_missing"


@pytest.mark.asyncio
async def test_required_user_message_out_of_history_not_satisfied_by_pin() -> None:
    harness = _harness()
    pin_id = uuid4()
    pin = _pin(pin_id, message_version=3)
    turn = _turn("历史问：化简。", "历史答：x。", sequence_number=1)
    absent_user_id = uuid4()  # 历史中不存在、也不等于 Pin 助手消息 id

    # 对照：同一请求去掉必要声明可成功，且 Pin 确实已装配。
    control = await build_role_context(
        request=_request("solver", context=_context(history=(turn,), pin=pin)),
        executor=harness.executor,
    )
    assert MARKER_PIN in _texts(control)

    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                context=_context(history=(turn,), pin=pin),
                required_message_ids=((absent_user_id, None),),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "required_source_missing"  # Pin 不能代替用户消息


@pytest.mark.asyncio
async def test_required_pin_turn_user_message_in_history_succeeds() -> None:
    harness = _harness()
    policy = _policy(recent_turn_limit=1)
    pinned_turn = _turn(
        "被固定问：解方程 x²-1=0。", "被固定答：x=1 或 x=-1。", sequence_number=1
    )
    other = _turn("新问：化简。", "新答：x。", sequence_number=3)
    pin = _pin(
        pinned_turn.assistant_message.id,
        content=pinned_turn.assistant_message.content,
        message_version=3,
        sequence_number=2,
    )

    # 用户消息存在于合法历史中：必须由完整轮次保留满足（轮数上限内走 B 重建）。
    result = await build_role_context(
        request=_request(
            "solver",
            policy=policy,
            context=_context(history=(pinned_turn, other), pin=pin),
            required_message_ids=((pinned_turn.user_message.id, None),),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert result.rebuilt_for_required is True
    assert "被固定问：解方程 x²-1=0。" in text
    assert "被固定答：x=1 或 x=-1。" in text  # 成对保留
    assert "新问：化简。" not in text  # 轮数上限未提高，只保留必要轮


@pytest.mark.asyncio
async def test_required_mixed_and_illegal_entries_rejected() -> None:
    harness = _harness()
    resolvable = _turn("可解析问：化简。", "可解析答：x。", sequence_number=1)
    unfinished = _turn(
        "未完成问：求导。",
        "未完成答：2x。",
        sequence_number=3,
        assistant_status="in_progress",
    )

    with pytest.raises(ContextBudgetExceeded) as mixed_failure:
        await build_role_context(
            request=_request(
                "solver",
                context=_context(history=(resolvable,)),
                required_message_ids=(
                    (resolvable.user_message.id, None),
                    (uuid4(), None),
                ),
            ),
            executor=harness.executor,
        )
    assert mixed_failure.value.code == "required_source_missing"

    # 非 completed 的消息不构成合法历史，不得伪造成完整轮。
    with pytest.raises(ContextBudgetExceeded) as illegal_failure:
        await build_role_context(
            request=_request(
                "solver",
                context=_context(history=(unfinished,)),
                required_message_ids=((unfinished.user_message.id, None),),
            ),
            executor=harness.executor,
        )
    assert illegal_failure.value.code == "required_source_missing"


# === 预算与物理窗口组 ===


@pytest.mark.asyncio
async def test_hard_budget_exceeded_whole_rejected() -> None:
    harness = _harness()
    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request("solver", system_prompt="字" * 5_000),
            executor=harness.executor,
        )
    assert failure.value.code == "context_budget_exceeded"


@pytest.mark.asyncio
async def test_full_payload_not_fitting_stays_rejected() -> None:
    course_id = uuid4()
    item = CourseSearchItem(
        course_id=course_id,
        chunk_id="chunk-1",
        content="超长资料正文：" + "字" * 5_000,
        source_type="lesson",
        version="2026.1",
    )
    harness = _harness(course_id=course_id, course_items=(item,))
    evidence = await _register_evidence(
        harness.executor, "course_search", {"query": "超长资料"}
    )

    # 全文读取仍计输入预算：放不下整体拒绝，不自动退回摘录、不截断。
    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver",
                selected_evidence_ids=(evidence,),
                full_payload_evidence_ids=(evidence,),
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "context_budget_exceeded"


@pytest.mark.asyncio
async def test_physical_window_exceeded_propagates() -> None:
    harness = _harness()
    policy = _policy(
        context_window_tokens=500,
        output_reserve_tokens=100,
        soft_limit_tokens=100_000,
        hard_limit_tokens=100_000,
        recent_soft_limit_tokens=100_000,
        recent_hard_limit_tokens=100_000,
    )
    with pytest.raises(ContextBudgetExceeded) as failure:
        await build_role_context(
            request=_request(
                "solver", policy=policy, system_prompt="字" * 1_200
            ),
            executor=harness.executor,
        )
    assert failure.value.code == "context_window_exceeded"


# === 终态组 ===


@pytest.mark.asyncio
async def test_closed_executor_rejected_on_text_only_path() -> None:
    harness = _harness()
    await harness.executor.aclose()
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("solver"), executor=harness.executor
        )
    assert failure.value.code == "role_context_closed"


@pytest.mark.asyncio
async def test_closed_budget_rejected() -> None:
    harness = _harness()
    harness.budget.close()
    with pytest.raises(RunBudgetError) as failure:
        await build_role_context(
            request=_request("solver"), executor=harness.executor
        )
    assert failure.value.code == "budget_closed"


@pytest.mark.asyncio
async def test_expired_deadline_rejected() -> None:
    harness = _harness(budget=_budget(deadline=10.0, clock=lambda: 5_000.0))
    with pytest.raises(RunBudgetError) as failure:
        await build_role_context(
            request=_request("solver"), executor=harness.executor
        )
    assert failure.value.code == "deadline_reached"


@pytest.mark.asyncio
async def test_closed_budget_wins_over_expired_deadline() -> None:
    harness = _harness(budget=_budget(deadline=10.0, clock=lambda: 5_000.0))
    harness.budget.close()
    with pytest.raises(RunBudgetError) as failure:
        await build_role_context(
            request=_request("solver"), executor=harness.executor
        )
    assert failure.value.code == "budget_closed"  # 终态优先级：关闭先于期限


@pytest.mark.asyncio
async def test_close_during_evidence_read_is_not_published(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    harness = _harness()
    evidence = await _calc_evidence(harness.executor)
    executor_cls = type(harness.executor)
    real_read = executor_cls.read_evidence

    async def _read_then_close(self: object, evidence_id: str) -> object:
        record = await real_read(self, evidence_id)  # type: ignore[arg-type]
        await self.aclose()  # type: ignore[attr-defined]
        return record

    monkeypatch.setattr(executor_cls, "read_evidence", _read_then_close)

    # 证据读取完成之后才关闭 → 不发布结果。
    with pytest.raises(RoleContextError) as failure:
        await build_role_context(
            request=_request("solver", selected_evidence_ids=(evidence,)),
            executor=harness.executor,
        )
    assert failure.value.code == "role_context_closed"


@pytest.mark.asyncio
async def test_working_snapshot_run_binding_mismatch() -> None:
    harness = _harness()
    foreign = _working_snapshot()  # run_id 与执行器不同
    with pytest.raises(WorkingStateError) as failure:
        await build_role_context(
            request=_request("solver", working_snapshot=foreign),
            executor=harness.executor,
        )
    assert failure.value.code == "working_state_binding_mismatch"


# === 不可变与计量组 ===


@pytest.mark.asyncio
async def test_metrics_match_messages_and_sdk_copies_are_fresh() -> None:
    harness = _harness(skill_path="agent")
    evidence = await _calc_evidence(harness.executor)
    result = await build_role_context(
        request=_request(
            "solver",
            context=_context(
                history=(
                    _turn("历史问：化简。", "历史答：x。", sequence_number=1),
                ),
                pin=_pin(uuid4(), content="固定记忆：统一单位。"),
            ),
            selected_evidence_ids=(evidence,),
        ),
        executor=harness.executor,
    )

    sdk = result.sdk_messages()
    assert result.metrics.total_input_tokens == estimate_messages_tokens(sdk)
    assert isinstance(result.messages, tuple)
    assert all(
        message.to_sdk_message() == {"role": message.role, "content": message.content}
        for message in result.messages
    )

    sdk[0]["content"] = "被外部修改的正文"
    sdk[0]["role"] = "user"
    fresh = result.sdk_messages()
    assert fresh[0]["content"] != "被外部修改的正文"
    assert fresh[0]["role"] == "system"
    assert _texts(result) != "被外部修改的正文"


# === 安全组 ===


@pytest.mark.asyncio
async def test_error_messages_do_not_leak_content() -> None:
    harness = _harness()
    secret = "外部资料敏感正文：内部答案 42。"
    with pytest.raises(RoleContextError) as material_failure:
        await build_role_context(
            request=_request(
                "classifier",  # 任务 11：不改写资料通道的角色仍然显式拒绝
                materials=(LabeledMaterial(text=secret, source="内部题库"),),
            ),
            executor=harness.executor,
        )
    assert material_failure.value.code == "role_field_not_allowed"
    assert secret not in str(material_failure.value)
    assert "内部题库" not in str(material_failure.value)

    await harness.executor.aclose()
    question = "请解答：绝密题干 7x+3=10。"
    with pytest.raises(RoleContextError) as closed_failure:
        await build_role_context(
            request=_request("solver", effective_question=question),
            executor=harness.executor,
        )
    assert closed_failure.value.code == "role_context_closed"
    assert "绝密题干" not in str(closed_failure.value)


# === 第二闸门返工组 ===


@pytest.mark.asyncio
async def test_checker_without_declared_required_history_carries_no_history() -> None:
    """未声明必要历史：只带声明必要历史的角色必须为空，不回退全量历史。"""
    harness = _harness(skill_path="agent")
    check_evidence = await _calc_evidence(harness.executor, "x**2-1")
    unrelated = _turn("无关问：三角形面积。", "无关答：底乘高除二。", sequence_number=1)

    result = await build_role_context(
        request=_request(
            "checker",
            context=_context(history=(unrelated,)),
            candidate=_candidate(),
            selected_evidence_ids=(check_evidence,),
        ),
        executor=harness.executor,
    )
    text = _texts(result)

    assert "无关问：三角形面积。" not in text
    assert "无关答：底乘高除二。" not in text
    # 历史轮次成对进入：没有历史 ⇒ 结构上不应出现任何助手消息。
    roles = tuple(message.role for message in result.messages)
    assert "assistant" not in roles
    assert "请解答：解方程 x²-1=0。" in text  # 原题不因此丢失
    assert MARKER_EVIDENCE in text and check_evidence in text


@pytest.mark.asyncio
async def test_declared_required_refs_keep_original_history_order() -> None:
    """声明逆序 + 重复 + 缺半：轮次仍按原历史顺序成对输出，且不重复。"""
    harness = _harness(skill_path="agent")
    check_evidence = await _calc_evidence(harness.executor, "x**2-1")
    first = _turn("历史问一：解方程 x+1=0。", "历史答一：x=-1。", sequence_number=1)
    second = _turn("历史问二：解方程 x+2=0。", "历史答二：x=-2。", sequence_number=3)
    third = _turn("历史问三：解方程 x+3=0。", "历史答三：x=-3。", sequence_number=5)
    expected_pairs = [
        ("user", "历史问一：解方程 x+1=0。"),
        ("assistant", "历史答一：x=-1。"),
        ("user", "历史问二：解方程 x+2=0。"),
        ("assistant", "历史答二：x=-2。"),
    ]

    result = await build_role_context(
        request=_request(
            "checker",
            context=_context(history=(first, second)),
            candidate=_candidate(),
            selected_evidence_ids=(check_evidence,),
            required_message_ids=(
                (second.assistant_message.id, None),
                (first.user_message.id, None),
                (second.user_message.id, None),
                (first.assistant_message.id, None),
                (second.assistant_message.id, None),
            ),
        ),
        executor=harness.executor,
    )
    ordered = [(message.role, message.content) for message in result.messages]
    assert ordered[0][0] == "system"
    assert ordered[1:5] == expected_pairs
    assert ordered[5] == ("user", "请解答：解方程 x²-1=0。")

    # 必要重建路径同规则：逆序声明不许改变原历史顺序。
    # 近期轮数上限 2 装不下最早的必要轮次 → 触发重建，声明的两轮按原历史顺序进入。
    rebuilt = await build_role_context(
        request=_request(
            "solver",
            policy=_policy(recent_turn_limit=2),
            context=_context(history=(first, second, third)),
            required_message_ids=(
                (second.assistant_message.id, None),
                (first.assistant_message.id, None),
            ),
        ),
        executor=harness.executor,
    )
    assert rebuilt.rebuilt_for_required is True
    rebuilt_order = [(message.role, message.content) for message in rebuilt.messages]
    assert rebuilt_order[1:5] == expected_pairs
    assert "历史问三：解方程 x+3=0。" not in "".join(
        message.content for message in rebuilt.messages
    )  # 重建只带声明的必要轮次，不夹带未声明的近期轮次


@pytest.mark.asyncio
async def test_forged_or_tampered_candidate_rejected_without_echo() -> None:
    """伪造候选（model_construct／非法 model_copy／非候选类型）一律拒绝，不回显正文。"""
    harness = _harness()
    secret = "伪造候选敏感正文：内部答案 42。"

    forged = AnswerCandidate.model_construct(content=12345)  # 绕过构造期校验
    copied = _candidate(secret).model_copy(update={"content": 12345})  # 非法更新
    # 伪造对象在序列化阶段会触发 pydantic 自带的类型告警：本用例刻意非法，静音处理。
    with warnings.catch_warnings():
        warnings.simplefilter("ignore")
        with pytest.raises(RoleContextError) as forged_failure:
            await build_role_context(
                request=_request("checker", candidate=forged),
                executor=harness.executor,
            )
        assert forged_failure.value.code == "candidate_invalid"
        assert "12345" not in str(forged_failure.value)
        with pytest.raises(RoleContextError) as copied_failure:
            await build_role_context(
                request=_request("checker", candidate=copied),
                executor=harness.executor,
            )
        assert copied_failure.value.code == "candidate_invalid"
        assert secret not in str(copied_failure.value)

    with pytest.raises(RoleContextError) as type_failure:
        await build_role_context(
            request=_request("checker", candidate=secret),  # type: ignore[arg-type]
            executor=harness.executor,
        )
    assert type_failure.value.code == "candidate_invalid"
    assert secret not in str(type_failure.value)


@pytest.mark.asyncio
async def test_inputs_frozen_before_first_await(monkeypatch: pytest.MonkeyPatch) -> None:
    """首个等待期间改动可变输入：候选正文、证据列表、必要引用列表（含内层编号）都不影响结果。"""
    harness = _harness(skill_path="agent")
    chosen = await _calc_evidence(harness.executor, "x+1")
    later = await _calc_evidence(harness.executor, "y+2")
    declared = _turn("声明问：解方程 x+1=0。", "声明答：x=-1。", sequence_number=1)
    unrelated = _turn("无关问：三角形面积。", "无关答：底乘高除二。", sequence_number=3)
    candidate = _candidate()
    evidence_ids = [chosen]
    # 内层也用可变列表：入口冻结必须逐项重建 (message_id, version) 元组；
    # 只物化外层容器时，等待期间改内层编号会把必要轮次整轮换掉。
    required_ids = [
        [declared.user_message.id, None],
        [declared.assistant_message.id, None],
    ]

    started = asyncio.Event()
    release = asyncio.Event()
    original = harness.executor.read_evidence

    async def blocked(evidence_id: str) -> object:
        started.set()
        await release.wait()
        return await original(evidence_id)

    monkeypatch.setattr(harness.executor, "read_evidence", blocked)
    task = asyncio.create_task(
        build_role_context(
            request=_request(
                "checker",
                context=_context(history=(declared, unrelated)),
                candidate=candidate,
                required_message_ids=required_ids,
                selected_evidence_ids=evidence_ids,
            ),
            executor=harness.executor,
        )
    )
    await asyncio.wait_for(started.wait(), timeout=1.0)
    candidate.content = "等待期间篡改的候选正文。"
    evidence_ids[:] = [later]
    required_ids[0][0] = unrelated.user_message.id
    required_ids[1][0] = unrelated.assistant_message.id
    required_ids.clear()
    release.set()
    result = await task
    text = _texts(result)

    assert "候选答案：x = 1 或 x = -1。" in text  # 冻结的是入口时校验过的候选副本
    assert "等待期间篡改的候选正文。" not in text
    assert chosen in text and later not in text  # 冻结的是入口时的证据选择
    assert "声明问：解方程 x+1=0。" in text
    assert "声明答：x=-1。" in text
    assert "无关问：三角形面积。" not in text  # 冻结的必要引用，而非"空引用回退全量"


@pytest.mark.asyncio
async def test_illegal_required_version_is_rejected_not_silently_relaxed() -> None:
    """非法引用版本不得被静默放宽为"未声明版本"进而匹配任意版本。"""
    harness = _harness()
    declared = _turn("历史问：化简。", "历史答：结果为 x。", sequence_number=1)
    for illegal in ("3", 3.0, True):
        with pytest.raises(ContextBudgetExceeded) as failure:
            await build_role_context(
                request=_request(
                    "solver",
                    context=_context(history=(declared,)),
                    required_message_ids=((declared.user_message.id, illegal),),
                ),
                executor=harness.executor,
            )
        assert failure.value.code == "required_source_invalid"


@pytest.mark.asyncio
async def test_skill_only_evidence_enters_method_channel() -> None:
    """只选择策略证据：转入方法通道，不静默丢弃、也不冒充事实证据。"""
    harness = _harness(skill_path="agent")
    skill_evidence_id = await _skill_evidence(harness.executor, "algebra")
    definition = skill_definition("algebra")

    result = await build_role_context(
        request=_request("solver", selected_evidence_ids=(skill_evidence_id,)),
        executor=harness.executor,
    )
    text = _texts(result)

    assert MARKER_SKILL in text and definition.rendered_text in text
    assert skill_evidence_id not in text
    assert MARKER_EVIDENCE not in text
    assert result.selected_evidence_ids == ()
    assert result.used_skills == (("algebra", definition.version),)


@pytest.mark.asyncio
async def test_evidence_and_skill_sources_do_not_duplicate_body() -> None:
    """同时选择事实证据与策略来源：方法通道正文只出现一次（按来源去重）。"""
    harness = _harness(skill_path="agent")
    calc_evidence = await _calc_evidence(harness.executor, "x+1")
    skill_evidence_id = await _skill_evidence(harness.executor, "algebra")
    definition = skill_definition("algebra")

    transferred = await build_role_context(
        request=_request(
            "solver", selected_evidence_ids=(skill_evidence_id, calc_evidence)
        ),
        executor=harness.executor,
    )
    transferred_text = _texts(transferred)
    assert MARKER_EVIDENCE in transferred_text and calc_evidence in transferred_text
    assert transferred_text.count(MARKER_SKILL) == 1
    assert transferred_text.count(definition.rendered_text) == 1
    assert transferred.selected_evidence_ids == (calc_evidence,)
    assert transferred.used_skills == (("algebra", definition.version),)

    # 显式选择策略 + 同时选择同一策略的证据：两条路径合并，正文仍只出现一次。
    merged = await build_role_context(
        request=_request(
            "solver",
            selected_evidence_ids=(skill_evidence_id, calc_evidence),
            selected_skill_ids=("algebra",),
        ),
        executor=harness.executor,
    )
    merged_text = _texts(merged)
    assert merged_text.count(MARKER_SKILL) == 1
    assert merged_text.count(definition.rendered_text) == 1
    assert merged_text.count(calc_evidence) == 1
    assert merged.selected_evidence_ids == (calc_evidence,)
    assert merged.used_skills == (("algebra", definition.version),)
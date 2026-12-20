"""
复习出题工作流的上下文、提示词、预算和错误测试。

覆盖：首题与后续题、三档难度、来源上下文、重复题规避、
超长上下文裁剪、取消、超时、非法结构，以及不写业务状态。
"""

import asyncio  # 验证取消会传播到模型调用。
import json  # 解析提示词里的只读上下文对象。
import logging  # 用 caplog 确认日志不含正文。
from datetime import UTC, datetime, timedelta
from pathlib import Path
from uuid import UUID

import pytest

from agent.review.clients import (
    ReviewModelTimeoutError,
    ReviewModelUnavailableError,
    ReviewOutputInvalidError,
)
from agent.review.generate_workflow import (
    MAX_REVIEW_GENERATION_PROMPT_TOKENS,
    REVIEW_GENERATION_MAX_OUTPUT_TOKENS,
    ReviewGenerationStateError,
    _build_budgeted_generation_messages,
    run_review_generation_workflow,
    select_review_question_requirement,
)
from agent.review.prompts import (
    REVIEW_GENERATION_CONTEXT_PREFIX,
    REVIEW_GENERATION_TRIM_ORDER,
    ReviewQuestionRequirement,
    build_review_generation_messages,
)
from agent.review.schemas import ReviewGenerationCheckOutput, ReviewGenerationOutput
from contracts.agent_runtime import AgentRuntimeRequest
from services.review_context_repository import (
    ReviewCompletedItem,
    ReviewContext,
    ReviewEventSummary,
    ReviewKnowledgePoint,
    ReviewPlanContext,
    ReviewSessionContext,
    ReviewSourceExcerpt,
    ReviewTargetItem,
)
from services.runtime_context_repository import (
    RuntimeLearningProfile,
)
from services.token_budget import estimate_messages_tokens


USER_ID = UUID("60000000-0000-4000-8000-000000000001")

CONVERSATION_ID = UUID("20000000-0000-4000-8000-000000000001")

PLAN_ID = UUID("80000000-0000-4000-8000-000000000001")

SESSION_ID = UUID("90000000-0000-4000-8000-000000000001")

ITEM_ID = UUID("a0000000-0000-4000-8000-000000000001")

KNOWLEDGE_POINT_ID = UUID("b0000000-0000-4000-8000-000000000001")

EVENT_ID = UUID("10000000-0000-4000-8000-000000000001")

MEMORY_ID = UUID("11000000-0000-4000-8000-000000000001")

SECRET_MARKER = "内部推理与隐藏答案不能进入日志"


def review_request(
    *,
    mode: str = "review_generate",
) -> AgentRuntimeRequest:
    """构造一次复习出题请求。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "review-generate-1",
            "run_id": "11111111-1111-4111-8111-111111111111",
            "mode": mode,
            "user": {"id": str(USER_ID), "role": "student"},
            "conversation": {
                "id": str(CONVERSATION_ID),
                "subject": "math",
                "education_stage": "high",
            },
            "anchor_message_id": None,
            "review_session_id": str(SESSION_ID),
            "review_item_id": str(ITEM_ID),
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=2)
            ).isoformat(),
        }
    )


def generation_context(
    *,
    difficulty: str = "medium",
    stage: int = 2,
    item_count: int | None = None,
    ordinal: int = 1,
    status: str = "pending_generation",
    profile: RuntimeLearningProfile | None = None,
    learning_events: tuple[ReviewEventSummary, ...] = (),
    source_excerpts: tuple[ReviewSourceExcerpt, ...] = (),
    completed_items: tuple[ReviewCompletedItem, ...] = (),
    degrade_reasons: tuple[str, ...] = (),
) -> ReviewContext:
    """构造一份已经过仓储裁剪的只读复习上下文。

    默认题数与题号自洽：数据库里的题数是"已经正式出过的题数"，
    第一题出题时是 0，由 Go 在保存生成结果时推进。
    """
    if item_count is None:
        item_count = ordinal - 1

    return ReviewContext(
        system_rules=("只针对当前知识点出题。",),
        knowledge_point=ReviewKnowledgePoint(
            id=KNOWLEDGE_POINT_ID,
            canonical_key=(
                "math.high.equation.linear_equation_one_variable"
            ),
            display_name="一元一次方程",
            subject="math",
            education_stage="high",
            origin="catalog",
            status="canonical",
        ),
        plan=ReviewPlanContext(
            id=PLAN_ID,
            stage=stage,
            status="active",
            next_review_at=datetime(
                2026, 9, 15, tzinfo=UTC
            ),
            last_reviewed_at=None,
        ),
        session=ReviewSessionContext(
            id=SESSION_ID,
            status="generating",
            start_stage=stage,
            item_count=item_count,
            conversation_id=CONVERSATION_ID,
            plan_id=PLAN_ID,
        ),
        target_item=ReviewTargetItem(
            id=ITEM_ID,
            ordinal=ordinal,
            difficulty=difficulty,
            status=status,
        ),
        profile=profile,
        learning_events=learning_events,
        source_excerpts=source_excerpts,
        completed_items=completed_items,
        degrade_reasons=degrade_reasons,
    )


def learning_profile() -> RuntimeLearningProfile:
    """构造一份精简学习画像。"""
    return RuntimeLearningProfile(
        user_id=USER_ID,
        education_stage="high",
        grade_level="高一",
        primary_subject="math",
        learning_goal="掌握一元一次方程",
        detail_level="step_by_step",
        guidance_mode="socratic",
        prefer_examples=True,
        prefer_formulas=False,
        prefer_visuals=True,
        proactive_correction=True,
        review_reminders=True,
        personalization_enabled=True,
        version=3,
    )


def learning_event(
    *,
    summary: str = "学生在移项时漏掉符号变化。",
) -> ReviewEventSummary:
    """构造一条近期学习事件摘要。"""
    return ReviewEventSummary(
        id=EVENT_ID,
        summary=summary,
        event_type="mistake",
        evidence_direction="negative",
        evidence_strength="medium",
        source_type="main",
        source_id=None,
        occurred_at=datetime(2026, 9, 14, tzinfo=UTC),
    )


def source_excerpt(
    *,
    question: str = "解方程 2x + 3 = 7。",
) -> ReviewSourceExcerpt:
    """构造一条精确来源。"""
    return ReviewSourceExcerpt(
        memory_id=MEMORY_ID,
        memory_type="learning_event",
        source_type="main",
        position=1,
        question_content=question,
        answer_content="移项得 2x = 4，所以 x = 2。",
        student_answer="x = 2",
    )


def full_optional_context(
    *,
    multiplier: int = 1,
) -> ReviewContext:
    """构造四个可选区块都有内容的上下文。"""
    return generation_context(
        profile=learning_profile(),
        learning_events=tuple(
            learning_event(
                summary="学生在移项时漏掉符号变化。" * multiplier
            )
            for _ in range(2)
        ),
        source_excerpts=tuple(
            source_excerpt(
                question="解方程 2x + 3 = 7。" * multiplier
            )
            for _ in range(2)
        ),
        completed_items=(
            ReviewCompletedItem(
                ordinal=1,
                difficulty="basic",
                question_content=(
                    "解方程 2x + 3 = 7。" * multiplier
                ),
                student_answer="x = 2",
                public_feedback="解答正确，检验步骤完整。",
            ),
        ),
    )


def build_section_messages(
    *,
    requirement: ReviewQuestionRequirement,
    context: ReviewContext,
    sections: tuple[str, ...],
) -> list[dict[str, str]]:
    """按指定区块构建提示词，用于推算预算边界。"""
    return build_review_generation_messages(
        requirement=requirement,
        context=context,
        included_sections=sections,
    )


def generation_payload(
    *,
    difficulty: str = "medium",
    question: str = "解方程 3x - 4 = 11。",
    standard_answer: str = "x = 5",
) -> dict[str, object]:
    """构造一份合法的模型出题结构。"""
    return {
        "question_content": question,
        "question_type": "calculation",
        "difficulty": difficulty,
        "standard_answer": standard_answer,
        "grading_rules": {
            "version": 1,
            "items": [
                {"criterion": "移项正确", "points": 2},
                {"criterion": "结果正确", "points": 3},
            ],
        },
        "knowledge_points": ["一元一次方程"],
    }


class FakeReviewModel:
    """记录调用参数并返回固定出题结构。"""

    def __init__(
        self,
        *,
        payload: dict[str, object] | None = None,
        revised_payload: dict[str, object] | None = None,
        checks: tuple[dict[str, object], ...] = (),
        error: Exception | None = None,
        block: bool = False,
        block_checker: bool = False,
    ) -> None:
        self.calls: list[dict[str, object]] = []
        self._payload = payload
        self._revised_payload = revised_payload
        self._checks = iter(checks)
        self._error = error
        self._block = block
        self._block_checker = block_checker
        self.started = asyncio.Event()

    async def complete_structured(
        self,
        *,
        schema: type[ReviewGenerationOutput | ReviewGenerationCheckOutput],
        messages: list[dict[str, str]],
        model: str,
        max_output_tokens: int,
        timeout_seconds: float,
    ) -> ReviewGenerationOutput | ReviewGenerationCheckOutput:
        self.calls.append(
            {
                "schema": schema,
                "messages": messages,
                "model": model,
                "max_output_tokens": max_output_tokens,
                "timeout_seconds": timeout_seconds,
            }
        )
        self.started.set()
        if self._block or (self._block_checker and schema is ReviewGenerationCheckOutput):
            await asyncio.Event().wait()
        if self._error is not None:
            raise self._error
        if schema is ReviewGenerationCheckOutput:
            return schema.model_validate(next(self._checks, {
                "rubric_coverage": "关键得分条件完整", "verdict": "pass", "issues": [],
            }))
        if len(self.calls) == 3 and self._revised_payload is not None:
            return schema.model_validate(self._revised_payload)
        return schema.model_validate(
            self._payload
            if self._payload is not None
            else generation_payload()
        )


def prompt_payload(
    model: FakeReviewModel,
) -> dict[str, object]:
    """取出提示词里的只读上下文对象。"""
    content = str(model.calls[0]["messages"][1]["content"])
    assert content.startswith(
        REVIEW_GENERATION_CONTEXT_PREFIX
    )
    return json.loads(
        content[len(REVIEW_GENERATION_CONTEXT_PREFIX) :]
    )


async def run_workflow(
    *,
    context: ReviewContext,
    model: FakeReviewModel,
    mode: str = "review_generate",
    timeout_seconds: float = 120.0,
) -> object:
    """用固定参数执行一次出题工作流。"""
    return await run_review_generation_workflow(
        request=review_request(mode=mode),
        context=context,
        model_client=model,
        model="deepseek-flash",
        timeout_seconds=timeout_seconds,
    )


@pytest.mark.asyncio
async def test_review_generation_first_item_minimal_context() -> None:
    """首题只带固定要求与知识点，校验通过后才返回一道题。"""
    model = FakeReviewModel()

    result = await run_workflow(
        context=generation_context(),
        model=model,
    )

    assert len(model.calls) == 2
    call = model.calls[0]
    check = model.calls[1]
    assert check["schema"] is ReviewGenerationCheckOutput
    assert json.loads(check["messages"][1]["content"]) == {
        "question": result.output.question,
        "standard_answer": result.output.standard_answer,
        "grading_rules": result.output.grading_rules,
    }
    assert call["schema"] is ReviewGenerationOutput
    assert call["model"] == "deepseek-flash"
    assert (
        call["max_output_tokens"]
        == REVIEW_GENERATION_MAX_OUTPUT_TOKENS
    )
    assert call["timeout_seconds"] == 120.0
    assert len(call["messages"]) == 2
    assert call["messages"][0]["role"] == "system"
    # 题型和知识点只在内部使用，协议里只有题目、参考答案、评分规则和难度。
    assert result.output.question == "解方程 3x - 4 = 11。"
    assert result.output.standard_answer == "x = 5"
    assert result.output.difficulty == "medium"
    assert result.output.grading_rules == {
        "version": 1,
        "items": [
            {"criterion": "移项正确", "points": 2},
            {"criterion": "结果正确", "points": 3},
        ],
    }
    assert result.requirement.item_ordinal == 1
    assert result.requirement.stage_meaning == "短期稳定"
    assert result.requirement.stage_label() == "S2"

    payload = prompt_payload(model)
    assert payload == {
        "question_requirement": {
            "item_ordinal": 1,
            "generated_item_count": 0,
            "difficulty": "medium",
            "plan_stage": "S2",
            "plan_stage_meaning": "短期稳定",
        },
        "knowledge_point": {
            "name": "一元一次方程",
            "subject": "math",
            "education_stage": "high",
        },
    }
    # 内部编号和知识点文本键不进入提示词；模型只看到展示名称。
    for hidden in (
        str(ITEM_ID),
        str(SESSION_ID),
        str(KNOWLEDGE_POINT_ID),
        "math.high.equation",
    ):
        assert hidden not in str(call["messages"])


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("difficulty", "ordinal"),
    [
        ("basic", 1),
        ("medium", 2),
        ("advanced", 3),
    ],
)
async def test_review_generation_uses_persisted_difficulty(
    difficulty: str,
    ordinal: int,
) -> None:
    """难度只取数据库里的题目难度，模型回显必须一致。"""
    model = FakeReviewModel(
        payload=generation_payload(difficulty=difficulty)
    )

    result = await run_workflow(
        context=generation_context(
            difficulty=difficulty,
            ordinal=ordinal,
        ),
        model=model,
    )

    payload = prompt_payload(model)
    assert payload["question_requirement"] == {
        "item_ordinal": ordinal,
        "generated_item_count": ordinal - 1,
        "difficulty": difficulty,
        "plan_stage": "S2",
        "plan_stage_meaning": "短期稳定",
    }
    assert result.output.difficulty == difficulty


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("ordinal", "item_count"),
    [(1, 0), (2, 1), (3, 2)],
)
async def test_review_generation_accepts_persisted_running_item_count(
    ordinal: int,
    item_count: int,
) -> None:
    """数据库里的题数是"已经正式出过的题数"，必须与题号自洽。

    Go 在保存生成结果时才推进这个字段，真实第一题出题时它是 0：
    出题工作流不能要求一个 Python 无法知道的"本场计划题数"。
    """
    model = FakeReviewModel()

    result = await run_workflow(
        context=generation_context(
            ordinal=ordinal,
            item_count=item_count,
        ),
        model=model,
    )

    assert result.requirement.item_ordinal == ordinal
    assert (
        result.requirement.generated_item_count
        == item_count
    )
    assert len(model.calls) == 2


@pytest.mark.asyncio
async def test_review_generation_includes_optional_context() -> None:
    """画像、事件和来源按固定字段进入提示词，不夹带内部标识。"""
    model = FakeReviewModel()

    await run_workflow(
        context=generation_context(
            profile=learning_profile(),
            learning_events=(learning_event(),),
            source_excerpts=(source_excerpt(),),
        ),
        model=model,
    )

    payload = prompt_payload(model)
    assert payload["learner_profile"] == {
        "detail_level": "step_by_step",
        "guidance_mode": "socratic",
        "prefer_examples": True,
        "prefer_formulas": False,
        "prefer_visuals": True,
        "proactive_correction": True,
        "education_stage": "high",
        "grade_level": "高一",
        "primary_subject": "math",
        "learning_goal": "掌握一元一次方程",
    }
    assert payload["recent_learning_events"] == [
        {
            "event_type": "mistake",
            "evidence_direction": "negative",
            "evidence_strength": "medium",
            "summary": "学生在移项时漏掉符号变化。",
        }
    ]
    assert payload["source_excerpts"] == [
        {
            "question": "解方程 2x + 3 = 7。",
            "answer": "移项得 2x = 4，所以 x = 2。",
            "student_answer": "x = 2",
        }
    ]
    assert str(USER_ID) not in str(model.calls[0]["messages"])
    assert "review_reminders" not in payload["learner_profile"]
    assert "personalization_enabled" not in (
        payload["learner_profile"]
    )


@pytest.mark.asyncio
async def test_review_generation_lists_completed_items_for_dedupe() -> None:
    """已完成题目进入提示词，用于避免重复出题。"""
    model = FakeReviewModel()

    await run_workflow(
        context=generation_context(
            ordinal=2,
            completed_items=(
                ReviewCompletedItem(
                    ordinal=1,
                    difficulty="basic",
                    question_content="解方程 2x + 3 = 7。",
                    student_answer="x = 2",
                    public_feedback="解答正确，检验步骤完整。",
                ),
            ),
        ),
        model=model,
    )

    payload = prompt_payload(model)
    assert payload["completed_items"] == [
        {
            "ordinal": 1,
            "difficulty": "basic",
            "question": "解方程 2x + 3 = 7。",
            "student_answer": "x = 2",
            "public_feedback": "解答正确，检验步骤完整。",
        }
    ]
    system_prompt = str(model.calls[0]["messages"][0]["content"])
    assert "不得与本次复习已经出过的题目重复" in system_prompt
    assert "只是把数字换一换" in system_prompt


def test_review_generation_drops_sections_in_fixed_order() -> None:
    """超长上下文按固定顺序整段丢弃，固定字段始终保留。"""
    context = full_optional_context()
    requirement = select_review_question_requirement(context)

    # 预算刚好等于"只保留已完成题目"的体积：
    # 三个背景区块必须全部丢弃，用于去重的已完成题目必须保留。
    budget = estimate_messages_tokens(
        build_section_messages(
            requirement=requirement,
            context=context,
            sections=("completed_items",),
        )
    )

    messages, dropped = _build_budgeted_generation_messages(
        requirement=requirement,
        context=context,
        budget_tokens=budget,
    )

    assert dropped == REVIEW_GENERATION_TRIM_ORDER[:3]
    assert (
        estimate_messages_tokens(messages)
        <= MAX_REVIEW_GENERATION_PROMPT_TOKENS
    )
    payload = json.loads(
        str(messages[1]["content"])[
            len(REVIEW_GENERATION_CONTEXT_PREFIX) :
        ]
    )
    assert payload["question_requirement"]["difficulty"] == (
        "medium"
    )
    assert payload["knowledge_point"]["name"] == "一元一次方程"
    assert "learner_profile" not in payload
    assert "recent_learning_events" not in payload
    assert "source_excerpts" not in payload
    assert payload["completed_items"]


def test_review_generation_bounds_oversized_context() -> None:
    """上下文远超预算时丢光可选区块，提示词仍不超预算。"""
    context = full_optional_context(multiplier=1_000)
    requirement = select_review_question_requirement(context)

    messages, dropped = _build_budgeted_generation_messages(
        requirement=requirement,
        context=context,
    )

    # 丢弃顺序只能是固定顺序的前缀，不能跳着丢。
    assert list(dropped) == list(
        REVIEW_GENERATION_TRIM_ORDER
    )
    assert (
        estimate_messages_tokens(messages)
        <= MAX_REVIEW_GENERATION_PROMPT_TOKENS
    )
    payload = json.loads(
        str(messages[1]["content"])[
            len(REVIEW_GENERATION_CONTEXT_PREFIX) :
        ]
    )
    assert set(payload) == {
        "question_requirement",
        "knowledge_point",
    }


def test_review_generation_fails_when_fixed_part_is_too_long() -> None:
    """固定字段自身超预算时直接失败，不再调用模型。"""
    context = generation_context()
    requirement = select_review_question_requirement(context)

    with pytest.raises(ReviewGenerationStateError):
        _build_budgeted_generation_messages(
            requirement=requirement,
            context=context,
            budget_tokens=10,
        )


@pytest.mark.asyncio
async def test_review_generation_cancels_model_call() -> None:
    """取消会传播到模型调用，不会留下后台悬挂请求。"""
    model = FakeReviewModel(block=True)
    task = asyncio.create_task(
        run_workflow(
            context=generation_context(),
            model=model,
        )
    )
    await asyncio.wait_for(model.started.wait(), timeout=1.0)

    task.cancel()

    with pytest.raises(asyncio.CancelledError):
        await task
    assert len(model.calls) == 1


@pytest.mark.asyncio
@pytest.mark.parametrize("second_verdict", ["pass", "revise"])
async def test_review_generation_checks_one_revision_before_returning(second_verdict, caplog) -> None:
    detail = "待返修的内部内容标记"
    rejected = {"rubric_coverage": detail, "verdict": "revise",
                "issues": [{"kind": "rubric_mismatch", "detail": detail}]}
    accepted = {"rubric_coverage": "评分规则覆盖解法", "verdict": "pass", "issues": []}
    revised = {**generation_payload(), "question_content": "解方程 2x+1=9。", "standard_answer": "x=4"}
    model = FakeReviewModel(
        revised_payload=revised,
        checks=(rejected, accepted if second_verdict == "pass" else rejected),
    )

    caplog.set_level(logging.INFO, logger="agent.review.generate_workflow")
    if second_verdict == "pass":
        result = await run_workflow(context=generation_context(), model=model)
        assert result.output.question == revised["question_content"]
        assert result.output.standard_answer == revised["standard_answer"]
    else:
        with pytest.raises(ReviewOutputInvalidError, match="未通过检查"):
            await run_workflow(context=generation_context(), model=model)

    assert [call["schema"] for call in model.calls] == [ReviewGenerationOutput, ReviewGenerationCheckOutput] * 2
    feedback_prompt = model.calls[2]["messages"][1]["content"]
    assert json.loads(feedback_prompt.removeprefix(REVIEW_GENERATION_CONTEXT_PREFIX))["check_issues"] == rejected["issues"]
    assert json.loads(model.calls[3]["messages"][1]["content"])["question"] == revised["question_content"]
    assert detail not in caplog.text
    assert revised["question_content"] not in caplog.text


@pytest.mark.asyncio
async def test_review_generation_times_out_while_checking() -> None:
    model = FakeReviewModel(block_checker=True)

    with pytest.raises(ReviewModelTimeoutError):
        await run_workflow(context=generation_context(), model=model, timeout_seconds=0.05)

    assert [call["schema"] for call in model.calls] == [ReviewGenerationOutput, ReviewGenerationCheckOutput]


@pytest.mark.asyncio
async def test_review_generation_maps_model_failures() -> None:
    """超时、不可用和非法结构原样交给上层，不在这里重试。"""
    for error in (
        ReviewModelTimeoutError(),
        ReviewModelUnavailableError(),
        ReviewOutputInvalidError(),
    ):
        model = FakeReviewModel(error=error)

        with pytest.raises(type(error)) as raised:
            await run_workflow(
                context=generation_context(),
                model=model,
            )

        assert raised.value is error
        assert len(model.calls) == 1


@pytest.mark.asyncio
async def test_review_generation_rejects_difficulty_mismatch() -> None:
    """模型回显难度与要求不一致时按非法输出失败。"""
    model = FakeReviewModel(
        payload=generation_payload(difficulty="advanced")
    )

    with pytest.raises(ReviewOutputInvalidError):
        await run_workflow(
            context=generation_context(difficulty="basic"),
            model=model,
        )


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("context_kwargs", "message"),
    [
        ({"status": "awaiting_answer"}, "状态已经变化"),
        ({"difficulty": "impossible"}, "难度无效"),
        ({"stage": 9}, "阶段无效"),
        # 题号超过一场复习最多三题的上限。
        ({"ordinal": 4}, "题号无效"),
        # 第一题的题号是 1，数据库里不可能已经有出过的题。
        ({"item_count": 1}, "题数无效"),
        # 第二题要求前一题已经正式出过，题数不能还是 0。
        ({"item_count": 0, "ordinal": 2}, "题数无效"),
        # 题数领先于题号同样属于状态不一致。
        ({"item_count": 2, "ordinal": 2}, "题数无效"),
    ],
)
async def test_review_generation_rejects_invalid_state(
    context_kwargs: dict[str, object],
    message: str,
) -> None:
    """题目状态、难度、阶段和题号题数不合法时在调用模型前失败。"""
    model = FakeReviewModel()

    with pytest.raises(
        ReviewGenerationStateError
    ) as raised:
        await run_workflow(
            context=generation_context(**context_kwargs),
            model=model,
        )

    assert message in str(raised.value.safe_message)
    assert raised.value.code == "review_state_invalid"
    assert model.calls == []


def main_request() -> AgentRuntimeRequest:
    """构造一个主线请求，用于确认出题工作流不接受其他模式。"""
    return AgentRuntimeRequest.model_validate(
        {
            "contract_version": "1.5",
            "request_id": "review-generate-main",
            "run_id": "11111111-1111-4111-8111-111111111112",
            "mode": "main",
            "user": {"id": str(USER_ID), "role": "student"},
            "conversation": {
                "id": str(CONVERSATION_ID),
                "subject": "math",
                "education_stage": "high",
            },
            "message": {
                "id": "30000000-0000-4000-8000-000000000001",
                "sequence_number": 1,
                "content": "解方程。",
            },
            "context_policy": {
                "before_sequence": 1,
                "history_turn_limit": 10,
                "memory_enabled": False,
            },
            "anchor_message_id": None,
            "locale": "zh-CN",
            "deadline_at": (
                datetime.now(UTC) + timedelta(minutes=2)
            ).isoformat(),
        }
    )


@pytest.mark.asyncio
async def test_review_generation_rejects_other_modes() -> None:
    """出题工作流不接受 main 请求，也不会调用模型。"""
    model = FakeReviewModel()

    with pytest.raises(ValueError):
        await run_review_generation_workflow(
            request=main_request(),
            context=generation_context(),
            model_client=model,
            model="deepseek-flash",
            timeout_seconds=120.0,
        )

    assert model.calls == []


@pytest.mark.asyncio
async def test_review_generation_logs_metadata_without_content(
    caplog: pytest.LogCaptureFixture,
) -> None:
    """日志只记录编号、阶段、降级和结果枚举，不记录正文。"""
    model = FakeReviewModel(
        payload=generation_payload(
            question=f"题面正文 {SECRET_MARKER}",
            standard_answer=f"参考答案 {SECRET_MARKER}",
        )
    )

    with caplog.at_level(logging.INFO):
        await run_workflow(
            context=generation_context(
                learning_events=(
                    learning_event(
                        summary=f"事件摘要 {SECRET_MARKER}"
                    ),
                ),
                degrade_reasons=(
                    "vector_search_unavailable",
                ),
            ),
            model=model,
        )

    records = [
        record
        for record in caplog.records
        if record.name
        == "agent.review.generate_workflow"
    ]
    assert [record.getMessage() for record in records] == [
        "review generation checked", "review generation completed",
    ]
    checked, record = records
    assert checked.verdict == "pass"
    assert checked.issue_kinds == []
    assert record.mode == "review_generate"
    assert record.item_ordinal == 1
    assert record.plan_stage == 2
    assert record.difficulty == "medium"
    assert record.question_type == "calculation"
    assert record.review_item_id == str(ITEM_ID)
    assert record.degrade_reasons == [
        "vector_search_unavailable"
    ]
    assert record.prompt_tokens > 0
    assert SECRET_MARKER not in caplog.text


def test_review_generation_module_never_writes_state() -> None:
    """出题工作流与提示词模块都不包含任何写语句。"""
    for name in (
        "generate_workflow.py",
        "prompts.py",
    ):
        source = (
            Path(__file__).resolve().parents[1]
            / "agent"
            / "review"
            / name
        ).read_text(encoding="utf-8")
        for statement in (
            "INSERT INTO",
            "UPDATE ",
            "DELETE FROM",
        ):
            assert statement not in source

"""
EvalRunner 单元测试。

测试 Runner 自身的执行与结果收集逻辑，
不调用真实 Agent 或 OpenAI。
"""

import pytest

from evals.runner import (
    run_eval_case,
    run_eval_cases,
)
from evals.schemas import EvalCase,EvalExpectedBehavior

from agent.schemas import AgentExecutionTrace


def build_eval_case(
    *,
    case_id: str = "math_test_001",
    expected_behavior: (
        EvalExpectedBehavior | None
    ) = None,
) -> EvalCase:
    """
    创建 Runner 测试使用的固定 EvalCase。
    """
    return EvalCase(
        case_id=case_id,
        subject="math",
        education_stage="middle",
        question="解方程：2x + 3 = 7",
        knowledge_point="一元一次方程",
        expected_answer="x = 2",
        needs_calculation=True,
        expected_behavior=expected_behavior,
    )


async def fake_success_agent_stream(
    case: EvalCase,
    execution_trace: AgentExecutionTrace,
):
    """
    模拟 Agent 返回答案并记录执行轨迹。
    """
    assert case.question == (
        "解方程：2x + 3 = 7"
    )

    execution_trace.calculation_task_created = (
        True
    )

    execution_trace.calculation_extractor_used = (
        True
    )

    yield "方程的解为 "
    yield "x = 2"


async def fake_failing_agent_stream(
    case: EvalCase,
    execution_trace: AgentExecutionTrace,
):
    execution_trace.calculation_extractor_used = (
        True
    )

    raise RuntimeError(
        "模拟 Agent 失败"
    )

    yield ""


@pytest.mark.asyncio
async def test_run_eval_case_collects_stream_answer():
    """
    Runner 应将多个流式输出片段
    拼接成完整最终答案。
    """
    case = build_eval_case()

    result = await run_eval_case(
        case,
        agent_stream_factory=(
            fake_success_agent_stream
        ),
    )

    assert result.behavior_match is None
    assert result.status == "completed"

    assert result.actual_answer == (
        "方程的解为 x = 2"
    )

    assert result.case_id == case.case_id

    assert (
        result.expected_answer
        == "x = 2"
    )
    assert (
        result.observed_behavior
        .calculation_task_created
        is True
    )

    assert (
        result.observed_behavior
        .calculation_extractor_used
        is True
    )

@pytest.mark.asyncio
async def test_run_eval_case_records_agent_error():
    """
    Agent 执行失败时，
    Runner 应记录 error，
    而不是让整个 Eval 批次直接崩溃。
    """
    case = build_eval_case()

    result = await run_eval_case(
        case,
        agent_stream_factory=(
            fake_failing_agent_stream
        ),
    )

    assert result.status == "error"

    assert result.actual_answer == ""

    assert "模拟 Agent 失败" in (
        result.error_message
    )
    assert (
        result.observed_behavior
        .calculation_extractor_used
        is True
    )

@pytest.mark.asyncio
async def test_run_eval_cases_runs_multiple_cases():
    """
    Runner 应能够按顺序执行多个 Case。
    """
    cases = [
        build_eval_case(
            case_id="case_001"
        ),
        build_eval_case(
            case_id="case_002"
        ),
    ]

    results = await run_eval_cases(
        cases,
        agent_stream_factory=(
            fake_success_agent_stream
        ),
    )

    assert len(results) == 2

    assert results[0].case_id == "case_001"
    assert results[1].case_id == "case_002"

    assert all(
        result.status == "completed"
        for result in results
    )

@pytest.mark.asyncio
async def test_run_eval_case_marks_matching_behavior():
    """
    Agent 实际行为满足所有显式声明的
    expected_behavior 时，
    behavior_match 应为 True。
    """
    case = build_eval_case(
        expected_behavior=(
            EvalExpectedBehavior(
                calculation_task_created=True,
                calculation_extractor_used=True,
            )
        ),
    )

    result = await run_eval_case(
        case,
        agent_stream_factory=(
            fake_success_agent_stream
        ),
    )

    assert result.status == "completed"

    assert result.behavior_match is True

@pytest.mark.asyncio
async def test_run_eval_case_marks_mismatching_behavior():
    """
    Agent 实际行为与任一显式声明行为
    不一致时，
    behavior_match 应为 False。
    """
    case = build_eval_case(
        expected_behavior=(
            EvalExpectedBehavior(
                calculation_task_created=True,
                calculation_extractor_used=False,
            )
        ),
    )

    result = await run_eval_case(
        case,
        agent_stream_factory=(
            fake_success_agent_stream
        ),
    )

    assert result.status == "completed"

    assert result.behavior_match is False

@pytest.mark.asyncio
async def test_run_eval_case_ignores_unspecified_behavior_fields():
    """
    expected_behavior 中未声明的字段
    不应参与匹配。
    """
    case = build_eval_case(
        expected_behavior=(
            EvalExpectedBehavior(
                calculation_task_created=True,
            )
        ),
    )

    result = await run_eval_case(
        case,
        agent_stream_factory=(
            fake_success_agent_stream
        ),
    )

    assert result.behavior_match is True
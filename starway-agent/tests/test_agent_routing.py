"""
Agent 条件路由规则测试。

测试只验证 QuestionPlan 到路由结果的映射，
不访问 Chroma、Redis、数据库或大模型。
"""

import pytest

from agent.planners.fallback import (
    build_fallback_question_plan,
)
from agent.routing import should_retrieve_context,should_execute_calculation
from agent.schemas import AgentState, QuestionPlan


def test_should_retrieve_when_plan_is_missing():
    """
    没有问题计划时，应采用保守策略执行 RAG。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        plan=None,
    )

    assert should_retrieve_context(state) is True


def test_should_retrieve_when_plan_requires_retrieval():
    """
    计划明确需要教材资料时，应执行 RAG。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
        plan=QuestionPlan(
            question_type="concept",
            needs_retrieval=True,
            retrieval_target="concept",
            confidence=0.98,
        ),
    )

    assert should_retrieve_context(state) is True


def test_should_skip_when_high_confidence_plan_rejects_retrieval():
    """
    高置信度且明确不需要教材时，应跳过 RAG。
    """
    state = AgentState(
        username="student_a",
        question="计算 123×456，不查教材。",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            confidence=0.95,
        ),
    )

    assert should_retrieve_context(state) is False


def test_should_retrieve_when_confidence_is_low():
    """
    即使模型表示不需要检索，
    置信度较低时仍应保守执行 RAG。
    """
    state = AgentState(
        username="student_a",
        question="帮我看看这道题",
        plan=QuestionPlan(
            question_type="other",
            needs_retrieval=False,
            retrieval_target="none",
            confidence=0.45,
        ),
    )

    assert should_retrieve_context(state) is True


def test_fallback_plan_keeps_retrieval_enabled():
    """
    问题规划失败时生成的兜底计划必须继续执行 RAG。
    """
    state = AgentState(
        username="student_a",
        question="规划器失败测试",
        plan=build_fallback_question_plan(),
    )

    assert should_retrieve_context(state) is True


@pytest.mark.parametrize(
    "invalid_threshold",
    [
        -0.1,
        1.1,
    ],
)
def test_should_retrieve_rejects_invalid_threshold(
    invalid_threshold,
):
    """
    路由置信度阈值必须位于 0～1 之间。
    """
    state = AgentState(
        username="student_a",
        question="阈值测试",
    )

    with pytest.raises(
        ValueError,
        match="必须位于 0～1",
    ):
        should_retrieve_context(
            state,
            confidence_threshold=invalid_threshold,
        )

def test_should_execute_calculation_when_required():
    """
    计划明确需要计算时，应进入数学工具链。
    """
    state = AgentState(
        username="student_a",
        question="求 x³ 的导数",
        plan=QuestionPlan(
            question_type="calculation",
            needs_retrieval=False,
            retrieval_target="none",
            needs_calculation=True,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    assert should_execute_calculation(state) is True


def test_should_skip_calculation_when_not_required():
    """
    概念解释不需要确定性计算时，应跳过数学工具链。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
        plan=QuestionPlan(
            question_type="concept",
            needs_retrieval=True,
            retrieval_target="concept",
            needs_calculation=False,
            needs_verification=True,
            confidence=0.95,
        ),
    )

    assert should_execute_calculation(state) is False


def test_should_skip_calculation_without_plan():
    """
    没有 QuestionPlan 时不应盲目提取数学任务。
    """
    state = AgentState(
        username="student_a",
        question="测试缺少计划",
        plan=None,
    )

    assert should_execute_calculation(state) is False
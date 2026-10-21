"""
问题计划规范化规则测试。

这些测试验证系统级策略，
不调用真实模型。
"""

import pytest

from agent.planners.normalizer import (
    normalize_question_plan,
)
from agent.schemas import QuestionPlan


@pytest.mark.parametrize(
    "question_type",
    [
        "calculation",
        "proof",
        "practice",
        "error_analysis",
    ],
)
def test_normalizer_requires_verification_for_high_risk_tasks(
    question_type,
):
    """
    计算、证明、练习生成和错题分析必须执行答案验证。
    """
    raw_plan = QuestionPlan(
        question_type=question_type,
        needs_retrieval=False,
        retrieval_target="none",
        needs_calculation=False,
        needs_verification=False,
    )

    normalized = normalize_question_plan(raw_plan)

    assert normalized.needs_verification is True


def test_normalizer_requires_verification_for_retrieval():
    """
    使用知识库时，应验证回答是否有检索依据。
    """
    raw_plan = QuestionPlan(
        question_type="concept",
        needs_retrieval=True,
        retrieval_target="concept",
        needs_calculation=False,
        needs_verification=False,
    )

    normalized = normalize_question_plan(raw_plan)

    assert normalized.needs_verification is True


def test_normalizer_requires_verification_for_calculation_tool():
    """
    只要需要数学计算工具，就必须验证计算结果。
    """
    raw_plan = QuestionPlan(
        question_type="other",
        needs_retrieval=False,
        retrieval_target="none",
        needs_calculation=True,
        needs_verification=False,
    )

    normalized = normalize_question_plan(raw_plan)

    assert normalized.needs_verification is True


def test_normalizer_keeps_casual_chat_without_verification():
    """
    不检索、不计算的普通闲聊不需要验证。
    """
    raw_plan = QuestionPlan(
        question_type="other",
        needs_retrieval=False,
        retrieval_target="none",
        needs_calculation=False,
        needs_verification=False,
    )

    normalized = normalize_question_plan(raw_plan)

    assert normalized.needs_verification is False


def test_normalizer_does_not_modify_original_plan():
    """
    规范化函数不应原地修改大模型返回的原始计划。
    """
    raw_plan = QuestionPlan(
        question_type="calculation",
        needs_verification=False,
    )

    normalized = normalize_question_plan(raw_plan)

    assert raw_plan.needs_verification is False
    assert normalized.needs_verification is True
    assert normalized is not raw_plan
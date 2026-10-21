"""
Eval Metrics 聚合逻辑测试。

这里只测试纯统计逻辑，
不调用真实 Agent、数据库或模型 API。
"""

import pytest

from evals.metrics import (
    calculate_eval_summary,
)
from evals.schemas import (
    EvalCase,
    EvalResult,
    EvalTestCategory,
)


def build_case(
    *,
    case_id: str,
    test_category: EvalTestCategory,
) -> EvalCase:
    """
    构造 Metrics 测试使用的 EvalCase。
    """
    return EvalCase(
        case_id=case_id,
        subject="physics",
        education_stage="middle",
        question="测试问题",
        knowledge_point="测试知识点",
        expected_answer="测试答案",
        needs_calculation=False,
        test_category=test_category,
    )


def build_result(
    *,
    case_id: str,
    status: str,
    behavior_match: bool | None,
) -> EvalResult:
    """
    构造 Metrics 测试使用的 EvalResult。
    """
    return EvalResult(
        case_id=case_id,
        subject="physics",
        education_stage="middle",
        question="测试问题",
        expected_answer="测试答案",
        actual_answer="测试输出",
        status=status,
        behavior_match=behavior_match,
    )


def test_calculate_eval_summary_aggregates_overall_metrics():
    """
    应正确统计执行完成率、
    错误率和行为通过率。
    """
    cases = [
        build_case(
            case_id="basic_001",
            test_category="basic",
        ),
        build_case(
            case_id="boundary_001",
            test_category="boundary",
        ),
        build_case(
            case_id="concept_001",
            test_category="concept",
        ),
    ]

    results = [
        build_result(
            case_id="basic_001",
            status="completed",
            behavior_match=True,
        ),
        build_result(
            case_id="boundary_001",
            status="completed",
            behavior_match=False,
        ),
        build_result(
            case_id="concept_001",
            status="error",
            behavior_match=None,
        ),
    ]

    summary = calculate_eval_summary(
        cases=cases,
        results=results,
    )

    assert summary.total_cases == 3

    assert summary.completed_count == 2

    assert summary.completed_rate == (
        pytest.approx(2 / 3)
    )

    assert summary.error_count == 1

    assert summary.error_rate == (
        pytest.approx(1 / 3)
    )

    assert (
        summary.behavior_checked_count
        == 2
    )

    assert summary.behavior_pass_count == 1

    assert summary.behavior_pass_rate == (
        pytest.approx(0.5)
    )


def test_calculate_eval_summary_groups_by_category():
    """
    应按 test_category 独立统计。
    """
    cases = [
        build_case(
            case_id="basic_001",
            test_category="basic",
        ),
        build_case(
            case_id="basic_002",
            test_category="basic",
        ),
        build_case(
            case_id="fallback_001",
            test_category="fallback",
        ),
    ]

    results = [
        build_result(
            case_id="basic_001",
            status="completed",
            behavior_match=True,
        ),
        build_result(
            case_id="basic_002",
            status="error",
            behavior_match=None,
        ),
        build_result(
            case_id="fallback_001",
            status="completed",
            behavior_match=True,
        ),
    ]

    summary = calculate_eval_summary(
        cases=cases,
        results=results,
    )

    basic = summary.by_category[
        "basic"
    ]

    fallback = summary.by_category[
        "fallback"
    ]

    assert basic.total_cases == 2

    assert basic.completed_count == 1

    assert basic.error_count == 1

    assert (
        basic.behavior_checked_count == 1
    )

    assert basic.behavior_pass_count == 1

    assert fallback.total_cases == 1

    assert fallback.completed_count == 1

    assert (
        fallback.behavior_pass_rate
        == pytest.approx(1.0)
    )


def test_behavior_pass_rate_is_none_when_not_checked():
    """
    没有 case 声明行为检查时，
    行为通过率应为 None，
    而不是错误地显示为 0%。
    """
    cases = [
        build_case(
            case_id="concept_001",
            test_category="concept",
        ),
    ]

    results = [
        build_result(
            case_id="concept_001",
            status="completed",
            behavior_match=None,
        ),
    ]

    summary = calculate_eval_summary(
        cases=cases,
        results=results,
    )

    assert (
        summary.behavior_checked_count == 0
    )

    assert summary.behavior_pass_count == 0

    assert summary.behavior_pass_rate is None


def test_calculate_eval_summary_rejects_mismatched_case_order():
    """
    cases 与 results 不对应时，
    Metrics 不应静默生成错误统计。
    """
    cases = [
        build_case(
            case_id="case_a",
            test_category="basic",
        ),
    ]

    results = [
        build_result(
            case_id="case_b",
            status="completed",
            behavior_match=True,
        ),
    ]

    with pytest.raises(
        ValueError,
        match="顺序不一致",
    ):
        calculate_eval_summary(
            cases=cases,
            results=results,
        )
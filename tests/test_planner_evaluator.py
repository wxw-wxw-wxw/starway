"""
问题规划器评测模块测试。

测试使用 Fake Planner，
不会调用真实模型或访问网络。
"""

import json

from agent.evaluation.planner_evaluator import (
    PlannerEvaluationCase,
    evaluate_plan_against_expectation,
    evaluate_question_planner,
    load_planner_evaluation_cases,
)
from agent.schemas import QuestionPlan,SubjectType


class MappingQuestionPlanner:
    """
    根据问题文本返回预设计划的假规划器。
    """

    def __init__(
        self,
        plans: dict[str, QuestionPlan],
    ):
        self._plans = plans

    async def plan(
        self,
        *,
        question: str,
        subject:SubjectType
    ) -> QuestionPlan:
        return self._plans[question]


def test_load_planner_evaluation_cases(
    tmp_path,
):
    """
    评测集 JSON 应被转换为结构化评测样例。
    """
    file_path = (
        tmp_path
        / "planner_cases.json"
    )

    raw_cases = [
        {
            "id": "case-001",
            "question": "什么是导数？",
            "expected": {
                "question_types": [
                    "concept"
                ],
                "needs_retrieval": True,
                "retrieval_targets": [
                    "concept",
                    "general"
                ],
                "needs_calculation": False,
                "needs_verification": True
            }
        }
    ]

    file_path.write_text(
        json.dumps(
            raw_cases,
            ensure_ascii=False,
        ),
        encoding="utf-8",
    )

    cases = load_planner_evaluation_cases(
        file_path
    )

    assert len(cases) == 1
    assert cases[0].id == "case-001"
    assert cases[0].expected.needs_retrieval is True


def test_evaluate_plan_accepts_multiple_targets():
    """
    retrieval_targets 中任意一个目标匹配，
    都应认为检索目标判断正确。
    """
    case = PlannerEvaluationCase.model_validate(
        {
            "id": "case-001",
            "question": "参考例题讲解。",
            "expected": {
                "question_types": [
                    "calculation"
                ],
                "needs_retrieval": True,
                "retrieval_targets": [
                    "worked_example",
                    "solution_method"
                ],
                "needs_calculation": True,
                "needs_verification": True
            }
        }
    )

    plan = QuestionPlan(
        question_type="calculation",
        needs_retrieval=True,
        retrieval_target="solution_method",
        needs_calculation=True,
        needs_verification=True,
    )

    results = evaluate_plan_against_expectation(
        plan=plan,
        expected=case.expected,
    )

    assert all(results.values())


async def test_evaluate_question_planner_reports_dimension_accuracy():
    """
    评测报告应同时计算样例通过率和字段通过率。
    """
    first_question = "什么是导数？"
    second_question = "计算 1+1。"

    cases = [
        PlannerEvaluationCase.model_validate(
            {
                "id": "concept",
                "question": first_question,
                "expected": {
                    "question_types": [
                        "concept"
                    ],
                    "needs_retrieval": True,
                    "retrieval_targets": [
                        "concept"
                    ],
                    "needs_calculation": False,
                    "needs_verification": True
                }
            }
        ),
        PlannerEvaluationCase.model_validate(
            {
                "id": "calculation",
                "question": second_question,
                "expected": {
                    "question_types": [
                        "calculation"
                    ],
                    "needs_retrieval": False,
                    "retrieval_targets": [
                        "none"
                    ],
                    "needs_calculation": True,
                    "needs_verification": True
                }
            }
        ),
    ]

    planner = MappingQuestionPlanner(
        plans={
            first_question: QuestionPlan(
                question_type="concept",
                needs_retrieval=True,
                retrieval_target="concept",
                needs_calculation=False,
                needs_verification=True,
            ),
            second_question: QuestionPlan(
                question_type="calculation",
                # 故意模拟一个错误：
                # 简单计算被错误判断为需要检索。
                needs_retrieval=True,
                retrieval_target="none",
                needs_calculation=True,
                needs_verification=True,
            ),
        }
    )

    report = await evaluate_question_planner(
        planner=planner,
        cases=cases,
    )

    assert report.total_cases == 2
    assert report.passed_cases == 1
    assert report.failed_cases == 1
    assert report.case_accuracy == 0.5

    assert (
        report.dimension_accuracy[
            "question_type"
        ]
        == 1.0
    )

    assert (
        report.dimension_accuracy[
            "needs_retrieval"
        ]
        == 0.5
    )

    assert report.results[1].passed is False

    assert (
        report.results[1]
        .dimension_results["needs_retrieval"]
        is False
    )
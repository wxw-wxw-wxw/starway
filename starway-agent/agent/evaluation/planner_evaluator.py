"""
问题规划器离线评测模块。

该模块负责：
1. 从 JSON 文件加载固定评测样例；
2. 调用 QuestionPlanner 生成计划；
3. 比较关键规划字段；
4. 生成结构化评测报告。

评测不会严格比较：
- knowledge_points；
- confidence；
- reason；
- answer_style。

这些字段具有较强开放性，不适合作为第一阶段的硬性标准。
"""

import json
from pathlib import Path

from pydantic import BaseModel, Field

from agent.planners.base import QuestionPlanner
from agent.schemas import QuestionPlan


class PlannerExpectation(BaseModel):
    """
    单个问题期望得到的关键规划结果。

    question_types 和 retrieval_targets 使用列表，
    用于容纳多个可以接受的合理判断。
    """

    question_types: list[str]
    needs_retrieval: bool
    retrieval_targets: list[str]
    needs_calculation: bool
    needs_verification: bool


class PlannerEvaluationCase(BaseModel):
    """
    一条问题规划评测样例。
    """

    id: str
    question: str
    expected: PlannerExpectation


class PlannerCaseResult(BaseModel):
    """
    单条评测样例的执行结果。
    """

    id: str
    question: str

    passed: bool

    # 每个字段是否符合预期。
    dimension_results: dict[str, bool] = Field(
        default_factory=dict,
    )

    expected: PlannerExpectation
    actual: QuestionPlan | None = None

    # 规划器抛出异常时保存安全错误信息。
    error: str | None = None


class PlannerEvaluationReport(BaseModel):
    """
    完整问题规划器评测报告。
    """

    total_cases: int
    passed_cases: int
    failed_cases: int

    # 全部样例严格通过的比例。
    case_accuracy: float

    # 按字段维度计算的通过率。
    dimension_accuracy: dict[str, float] = Field(
        default_factory=dict,
    )

    results: list[PlannerCaseResult] = Field(
        default_factory=list,
    )


def load_planner_evaluation_cases(
    file_path: str | Path,
) -> list[PlannerEvaluationCase]:
    """
    从 JSON 文件加载问题规划评测样例。

    Args:
        file_path:
            评测集 JSON 文件路径。

    Returns:
        list[PlannerEvaluationCase]:
            经过 Pydantic 校验的评测样例。

    Raises:
        FileNotFoundError:
            评测文件不存在。

        json.JSONDecodeError:
            文件内容不是合法 JSON。

        pydantic.ValidationError:
            样例字段结构不符合要求。
    """
    path = Path(file_path)

    with path.open(
        "r",
        encoding="utf-8",
    ) as file:
        raw_cases = json.load(file)

    return [
        PlannerEvaluationCase.model_validate(case)
        for case in raw_cases
    ]


def evaluate_plan_against_expectation(
    plan: QuestionPlan,
    expected: PlannerExpectation,
) -> dict[str, bool]:
    """
    比较实际 QuestionPlan 与评测期望。

    Args:
        plan:
            规划器实际生成的计划。

        expected:
            当前评测样例的期望结果。

    Returns:
        dict[str, bool]:
            每个关键字段是否符合期望。
    """
    return {
        "question_type": (
            plan.question_type
            in expected.question_types
        ),
        "needs_retrieval": (
            plan.needs_retrieval
            == expected.needs_retrieval
        ),
        "retrieval_target": (
            plan.retrieval_target
            in expected.retrieval_targets
        ),
        "needs_calculation": (
            plan.needs_calculation
            == expected.needs_calculation
        ),
        "needs_verification": (
            plan.needs_verification
            == expected.needs_verification
        ),
    }


async def evaluate_question_planner(
    *,
    planner: QuestionPlanner,
    cases: list[PlannerEvaluationCase],
) -> PlannerEvaluationReport:
    """
    依次执行全部问题规划评测样例。

    当前使用串行执行，避免在真实模型评测时：
    - 瞬间触发大量 API 请求；
    - 遭遇供应商并发限制；
    - 让日志难以按问题对应。

    Args:
        planner:
            需要被评测的问题规划器。

        cases:
            固定的问题规划评测样例。

    Returns:
        PlannerEvaluationReport:
            包含样例通过率和字段维度通过率的报告。
    """
    results: list[PlannerCaseResult] = []

    dimension_names = [
        "question_type",
        "needs_retrieval",
        "retrieval_target",
        "needs_calculation",
        "needs_verification",
    ]

    dimension_pass_counts = {
        name: 0
        for name in dimension_names
    }

    for case in cases:
        try:
            plan = await planner.plan(
                question=case.question,
                subject="math"
            )

            dimension_results = (
                evaluate_plan_against_expectation(
                    plan=plan,
                    expected=case.expected,
                )
            )

            passed = all(
                dimension_results.values()
            )

            for name, is_correct in (
                dimension_results.items()
            ):
                if is_correct:
                    dimension_pass_counts[name] += 1

            results.append(
                PlannerCaseResult(
                    id=case.id,
                    question=case.question,
                    passed=passed,
                    dimension_results=dimension_results,
                    expected=case.expected,
                    actual=plan,
                )
            )

        except Exception as exc:
            # 评测中单个问题失败时继续执行剩余样例，
            # 避免一次模型异常导致整份报告丢失。
            results.append(
                PlannerCaseResult(
                    id=case.id,
                    question=case.question,
                    passed=False,
                    dimension_results={
                        name: False
                        for name in dimension_names
                    },
                    expected=case.expected,
                    actual=None,
                    error=(
                        f"{type(exc).__name__}: {exc}"
                    ),
                )
            )

    total_cases = len(cases)

    passed_cases = sum(
        1
        for result in results
        if result.passed
    )

    failed_cases = total_cases - passed_cases

    case_accuracy = (
        passed_cases / total_cases
        if total_cases
        else 0.0
    )

    dimension_accuracy = {
        name: (
            dimension_pass_counts[name]
            / total_cases
            if total_cases
            else 0.0
        )
        for name in dimension_names
    }

    return PlannerEvaluationReport(
        total_cases=total_cases,
        passed_cases=passed_cases,
        failed_cases=failed_cases,
        case_accuracy=case_accuracy,
        dimension_accuracy=dimension_accuracy,
        results=results,
    )


def format_planner_evaluation_report(
    report: PlannerEvaluationReport,
) -> str:
    """
    将结构化评测报告格式化为终端文本。

    Args:
        report:
            已经完成计算的规划器评测报告。

    Returns:
        str:
            适合直接打印到终端的报告。
    """
    lines = [
        "=" * 72,
        "Question Planner Evaluation Report",
        "=" * 72,
        f"Total cases: {report.total_cases}",
        f"Passed cases: {report.passed_cases}",
        f"Failed cases: {report.failed_cases}",
        (
            "Case accuracy: "
            f"{report.case_accuracy:.2%}"
        ),
        "",
        "Dimension accuracy:",
    ]

    for name, accuracy in (
        report.dimension_accuracy.items()
    ):
        lines.append(
            f"  {name}: {accuracy:.2%}"
        )

    lines.extend(
        [
            "",
            "Case details:",
        ]
    )

    for result in report.results:
        status = "PASS" if result.passed else "FAIL"

        lines.append(
            f"[{status}] {result.id}"
        )
        lines.append(
            f"  Question: {result.question}"
        )

        if result.error:
            lines.append(
                f"  Error: {result.error}"
            )
            continue

        assert result.actual is not None

        lines.append(
            "  Actual: "
            f"type={result.actual.question_type}, "
            f"retrieval="
            f"{result.actual.needs_retrieval}, "
            f"target="
            f"{result.actual.retrieval_target}, "
            f"calculation="
            f"{result.actual.needs_calculation}, "
            f"verification="
            f"{result.actual.needs_verification}"
        )

        failed_dimensions = [
            name
            for name, passed
            in result.dimension_results.items()
            if not passed
        ]

        if failed_dimensions:
            lines.append(
                "  Failed dimensions: "
                + ", ".join(failed_dimensions)
            )

    return "\n".join(lines)
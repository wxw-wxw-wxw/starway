"""
Agent Eval 聚合指标计算。

本模块只负责：
1. 聚合多个 EvalResult；
2. 计算执行完成率；
3. 计算行为契约通过率；
4. 按 test_category 分类统计。

本模块不负责：
- 执行 Agent；
- 判断最终答案是否正确；
- 输出 CLI 文本。
"""

from dataclasses import dataclass

from evals.schemas import (
    EvalCase,
    EvalResult,
    EvalTestCategory,
)


@dataclass(frozen=True)
class EvalCategorySummary:
    """
    单个测试分类的聚合指标。

    rate 字段统一使用 0～1 的比例表示。
    如果没有任何行为检查，
    behavior_pass_rate 使用 None。
    """

    total_cases: int

    completed_count: int

    completed_rate: float

    error_count: int

    error_rate: float

    behavior_checked_count: int

    behavior_pass_count: int

    behavior_pass_rate: float | None


@dataclass(frozen=True)
class EvalSummary:
    """
    一次完整 Eval Run 的聚合结果。
    """

    total_cases: int

    completed_count: int

    completed_rate: float

    error_count: int

    error_rate: float

    behavior_checked_count: int

    behavior_pass_count: int

    behavior_pass_rate: float | None

    by_category: dict[
        EvalTestCategory,
        EvalCategorySummary,
    ]


def _calculate_group_summary(
    results: list[EvalResult],
) -> EvalCategorySummary:
    """
    对一组 EvalResult 计算聚合指标。
    """
    total_cases = len(results)

    completed_count = sum(
        result.status == "completed"
        for result in results
    )

    error_count = sum(
        result.status == "error"
        for result in results
    )

    behavior_checked_results = [
        result
        for result in results
        if result.behavior_match is not None
    ]

    behavior_checked_count = len(
        behavior_checked_results
    )

    behavior_pass_count = sum(
        result.behavior_match is True
        for result in behavior_checked_results
    )

    if total_cases == 0:
        completed_rate = 0.0
        error_rate = 0.0
    else:
        completed_rate = (
            completed_count / total_cases
        )

        error_rate = (
            error_count / total_cases
        )

    if behavior_checked_count == 0:
        behavior_pass_rate = None
    else:
        behavior_pass_rate = (
            behavior_pass_count
            / behavior_checked_count
        )

    return EvalCategorySummary(
        total_cases=total_cases,
        completed_count=completed_count,
        completed_rate=completed_rate,
        error_count=error_count,
        error_rate=error_rate,
        behavior_checked_count=(
            behavior_checked_count
        ),
        behavior_pass_count=(
            behavior_pass_count
        ),
        behavior_pass_rate=(
            behavior_pass_rate
        ),
    )


def calculate_eval_summary(
    *,
    cases: list[EvalCase],
    results: list[EvalResult],
) -> EvalSummary:
    """
    根据 EvalCase 和对应 EvalResult
    计算一次 Eval Run 的聚合指标。

    cases 与 results 必须保持一一对应且顺序一致。
    如果数量或 case_id 不一致，
    说明 Eval 数据链路存在错误，
    此时直接拒绝生成统计结果。
    """
    if len(cases) != len(results):
        raise ValueError(
            "Eval cases 与 results 数量不一致"
        )

    for case, result in zip(
        cases,
        results,
    ):
        if case.case_id != result.case_id:
            raise ValueError(
                "Eval case 与 result 顺序不一致："
                f"{case.case_id} != "
                f"{result.case_id}"
            )

    overall = _calculate_group_summary(
        results
    )

    by_category: dict[
        EvalTestCategory,
        EvalCategorySummary,
    ] = {}

    categories = sorted({
        case.test_category
        for case in cases
    })

    for category in categories:
        category_results = [
            result
            for case, result in zip(
                cases,
                results,
            )
            if case.test_category
            == category
        ]

        by_category[category] = (
            _calculate_group_summary(
                category_results
            )
        )

    return EvalSummary(
        total_cases=overall.total_cases,
        completed_count=(
            overall.completed_count
        ),
        completed_rate=(
            overall.completed_rate
        ),
        error_count=overall.error_count,
        error_rate=overall.error_rate,
        behavior_checked_count=(
            overall.behavior_checked_count
        ),
        behavior_pass_count=(
            overall.behavior_pass_count
        ),
        behavior_pass_rate=(
            overall.behavior_pass_rate
        ),
        by_category=by_category,
    )
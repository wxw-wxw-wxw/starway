"""
结构化解答草稿的确定性步骤验证节点。

当前只验证 verification_type="calculation" 的步骤。

formula、logic、citation 和 none 类型步骤暂时记录为 skipped，
后续由 Verification Agent 继续检查。
"""

import logging

from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    StepVerificationResult,
    CalculationTask,
)
from agent.verifiers.base import CalculationStepVerifier


logger = logging.getLogger(__name__)


async def verify_solution_draft(
    state: AgentState,
    *,
    verifier: CalculationStepVerifier,
) -> AgentState:
    """
    对 SolutionDraft 中的 calculation 步骤逐个执行确定性验证。

    Args:
        state:
            已经生成 SolutionDraft 的 Agent 状态。

        verifier:
            实现 CalculationStepVerifier 协议的数学验证器。

    Returns:
        AgentState:
            存在结构化草稿时写入确定性验证报告；
            没有结构化草稿时保持报告为空。

    Notes:
        单个步骤验证失败或异常不会中断整个请求。
        所有步骤都会得到独立结果，便于后续统一修正。
    """
    # 每次执行前清除旧报告，避免工作流重试时误用旧结果。
    state.deterministic_verification_report = None

    if state.solution_draft is None:
        return state

    results: list[StepVerificationResult] = []

    for step in state.solution_draft.steps:
        if step.verification_type != "calculation":
            results.append(
                StepVerificationResult(
                    step_id=step.step_id,
                    verification_type=(
                        step.verification_type
                    ),
                    status="skipped",
                    message=(
                        "当前步骤不属于确定性计算验证范围"
                    ),
                    claimed_expression=(
                        step.expression_after
                    ),
                )
            )

            continue

        # SolutionStep Schema 已保证 calculation 步骤
        # 必须包含 operation 和前后表达式。
        if (
            step.operation is None
            or step.expression_before is None
            or step.expression_after is None
        ):
            results.append(
                StepVerificationResult(
                    step_id=step.step_id,
                    verification_type="calculation",
                    status="error",
                    message="计算步骤缺少必要验证字段",
                    claimed_expression=(
                        step.expression_after
                    ),
                )
            )

            continue

        try:
            task = CalculationTask(
                operation=step.operation,
                expression=step.expression_before,
                variable=step.variable,
                right_expression=step.right_expression,
                lower_bound=step.lower_bound,
                upper_bound=step.upper_bound,
                limit_point=step.limit_point,
            )
            
            outcome = await verifier.verify(
                task=task,
                claimed_expression=step.expression_after,
            )

        except Exception as exc:
            # 不把原始表达式、底层异常或内部堆栈
            # 写入报告中的用户可见消息。
            # 标准库 logging 的 logger.exception 会把异常原文写进回溯，
            # 表达式片段可能夹在其中，所以只记类型名。
            logger.error(
                "解答步骤确定性验证失败："
                "request_id=%s step_id=%d 错误类型=%s",
                getattr(state, "request_id", None),
                step.step_id,
                type(exc).__name__,
            )

            results.append(
                StepVerificationResult(
                    step_id=step.step_id,
                    verification_type="calculation",
                    status="error",
                    message="确定性数学验证执行失败",
                    claimed_expression=(
                        step.expression_after
                    ),
                )
            )

            continue

        if outcome.matched:
            results.append(
                StepVerificationResult(
                    step_id=step.step_id,
                    verification_type="calculation",
                    status="passed",
                    message="计算步骤验证通过",
                    claimed_expression=(
                        step.expression_after
                    ),
                    computed_expression=(
                        outcome.computed_expression
                    ),
                )
            )

        else:
            results.append(
                StepVerificationResult(
                    step_id=step.step_id,
                    verification_type="calculation",
                    status="failed",
                    message=(
                        "草稿结果与确定性数学工具结果不一致"
                    ),
                    claimed_expression=(
                        step.expression_after
                    ),
                    computed_expression=(
                        outcome.computed_expression
                    ),
                )
            )

    state.deterministic_verification_report = (
        DeterministicVerificationReport(
            results=results
        )
    )

    logger.info(
        "结构化解答确定性验证完成："
        "request_id=%s total_steps=%d "
        "calculation_steps=%d all_passed=%s",
        getattr(state, "request_id", None),
        len(results),
        len(
            state.deterministic_verification_report
            .calculation_results
        ),
        state.deterministic_verification_report
        .all_calculation_steps_passed,
    )

    return state
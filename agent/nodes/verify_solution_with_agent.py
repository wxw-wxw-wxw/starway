"""
Verification Agent 节点。

该节点负责将 SolutionDraft、确定性数学验证报告和
知识库上下文交给 Verification Agent 审查。

节点失败时只保存安全错误，
不直接修改 SolutionDraft。
"""

import logging

from agent.schemas import AgentState
from agent.verifiers.solution_agent_base import (
    SolutionVerificationAgent,
    SolutionVerificationError,
)
from services.token_budget import ContextBudgetExceeded


logger = logging.getLogger(__name__)


async def verify_solution_with_agent(
    state: AgentState,
    *,
    verifier: SolutionVerificationAgent,
) -> AgentState:
    """
    使用 Verification Agent 审查当前结构化解答。

    Args:
        state:
            已完成结构化草稿和确定性数学验证的状态。

        verifier:
            Verification Agent。

    Returns:
        AgentState:
            成功时写入 solution_verification_report；
            失败时写入 solution_verification_error。
    """
    # 清除旧报告，避免工作流重试时继续使用过期结果。
    state.solution_verification_report = None
    state.solution_verification_error = None

    if state.solution_draft is None:
        return state

    try:
        report = await verifier.verify(
            question=state.question,
            subject=state.subject,
            education_stage=state.education_stage,
            solution_draft=state.solution_draft,
            deterministic_report=(
                state.deterministic_verification_report
            ),
            knowledge_context=state.knowledge_context,
            conversation_state=state,
        )

    except ContextBudgetExceeded:
        raise

    except SolutionVerificationError as exc:
        state.solution_verification_error = str(exc)

        logger.warning(
            "Verification Agent 审查失败："
            "request_id=%s category=known_failure 错误类型=%s",
            getattr(state, "request_id", None),
            type(exc).__name__,
        )

        return state

    except Exception as exc:
        state.solution_verification_error = (
            "Verification Agent 发生未预期错误"
        )

        # 异常原文可能夹带模型输出；日志只记固定分类。
        logger.error(
            "Verification Agent 发生未预期错误："
            "request_id=%s category=unexpected_error 错误类型=%s",
            getattr(state, "request_id", None),
            type(exc).__name__,
        )

        return state

    state.solution_verification_report = report

    logger.info(
        "Verification Agent 审查完成："
        "request_id=%s decision=%s issues=%d",
        getattr(state, "request_id", None),
        report.decision,
        len(report.issues),
    )

    return state

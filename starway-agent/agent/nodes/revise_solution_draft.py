"""
Solution Revision 节点。

该节点只负责根据 Verification Agent 的结构化报告
调用 Revision Agent 修改当前 SolutionDraft。

当前设计最多允许一次自动 Revision。
"""

import logging

from agent.revisers.base import (
    SolutionRevisionAgent,
    SolutionRevisionError,
)
from agent.schemas import AgentState
from services.token_budget import ContextBudgetExceeded


logger = logging.getLogger(__name__)


MAX_AUTO_REVISION_COUNT = 1


async def revise_solution_draft(
    state: AgentState,
    *,
    reviser: SolutionRevisionAgent,
) -> AgentState:
    """
    根据 Verification Report 修正当前 SolutionDraft。

    Args:
        state:
            已经完成 Verification Agent 审查的状态。

        reviser:
            Revision Agent。

    Returns:
        AgentState:
            修正成功时替换 solution_draft，
            并将 revision_count 加一。

            不满足修正条件或发生错误时，
            保留当前 SolutionDraft。
    """
    # 每次进入节点都清理旧 Revision 错误，
    # 防止重试时携带过期状态。
    state.solution_revision_error = None

    if state.solution_draft is None:
        return state

    verification_report = (
        state.solution_verification_report
    )

    if verification_report is None:
        return state

    if (
        verification_report.decision
        != "revision_required"
    ):
        return state

    # 当前自动修正最多执行一次。
    if state.revision_count >= MAX_AUTO_REVISION_COUNT:
        logger.warning(
            "请求 %s 已达到自动 Revision 次数上限：%d",
            getattr(state, "request_id", None),
            state.revision_count,
        )

        return state

    try:
        revised_draft = await reviser.revise(
            question=state.question,
            subject=state.subject,
            education_stage=state.education_stage,
            solution_draft=state.solution_draft,
            verification_report=verification_report,
            deterministic_report=(
                state.deterministic_verification_report
            ),
            knowledge_context=state.knowledge_context,
            conversation_state=state,
        )

    except ContextBudgetExceeded:
        raise

    except SolutionRevisionError as exc:
        state.solution_revision_error = str(exc)

        logger.warning(
            "Revision Agent 修正失败："
            "request_id=%s category=known_failure 错误类型=%s",
            getattr(state, "request_id", None),
            type(exc).__name__,
        )

        return state

    except Exception as exc:
        state.solution_revision_error = (
            "Revision Agent 发生未预期错误"
        )

        # 异常原文可能夹带模型输出；日志只记固定分类。
        logger.error(
            "Revision Agent 发生未预期错误："
            "request_id=%s category=unexpected_error 错误类型=%s",
            getattr(state, "request_id", None),
            type(exc).__name__,
        )

        return state

    # Revision 成功后，
    # 当前 SolutionDraft 更新为新版本。
    state.solution_draft = revised_draft
    state.revision_count += 1

    # 原验证报告属于旧版本草稿，
    # 修改以后必须清除，禁止继续使用。
    state.deterministic_verification_report = None
    state.solution_verification_report = None
    state.solution_verification_error = None

    # 原渲染结果同样属于旧草稿。
    state.structured_answer_markdown = None
    state.solution_render_error = None

    logger.info(
        "Revision Agent 修正完成："
        "request_id=%s revision_count=%d",
        getattr(state, "request_id", None),
        state.revision_count,
    )

    return state

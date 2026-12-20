"""
结构化解答草稿生成节点。

该节点负责调用 SolutionDraftGenerator，
并将结果写入 AgentState.solution_draft。

生成失败属于非致命错误：
- 记录错误；
- 保持 solution_draft=None；
- 后续可以降级到原有自由文本回答。
"""
import logging

from agent.schemas import AgentState
from agent.solvers.base import (
    SolutionDraftGenerationError,
    SolutionDraftGenerator,
)
from core.logger import logger
from services.token_budget import ContextBudgetExceeded

logger = logging.getLogger(__name__)

async def generate_solution_draft(
    state: AgentState,
    *,
    generator: SolutionDraftGenerator,
) -> AgentState:
    """
    生成并保存结构化解答草稿。

    Args:
        state:
            已完成 Prompt 上下文构建的 AgentState。


        generator:
            实现 SolutionDraftGenerator 协议的生成器。

    Returns:
        AgentState:
            成功时写入 solution_draft；
            失败时写入 solution_generation_error。
    """
    state.solution_draft = None
    state.solution_generation_error = None

    logger.info(
        f"请求 {state.request_id} 开始生成结构化解答草稿"
    )

    try:
        draft = await generator.generate(
            question=state.question,
            subject=state.subject,
            education_stage=state.education_stage,
            memory_context=state.memory_context,
            knowledge_context=state.knowledge_context,
            physics_model_context=(
                state.physics_model_context
            ),
            calculation_context=(
                state.calculation_context
            ),
            conversation_state=state,
        )

    except ContextBudgetExceeded:
        raise

    except SolutionDraftGenerationError as exc:
        state.solution_generation_error = str(exc)

        logger.warning(
            "结构化解答草稿生成失败：request_id=%s category=known_failure",
            state.request_id,
        )

        return state

    except Exception as exc:
        state.solution_generation_error = (
            "结构化解答草稿生成发生未预期错误"
        )

        # 只记类型名：异常原文可能夹带模型输出，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} "
            f"结构化解答草稿生成发生未预期错误（category=unexpected_error, "
            f"错误类型={type(exc).__name__}）"
        )

        return state

    state.solution_draft = draft

    logger.info(
        f"请求 {state.request_id} 解答草稿生成完成："
        f"steps={len(draft.steps)}"
    )

    return state

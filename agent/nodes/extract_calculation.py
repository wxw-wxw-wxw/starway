"""
Agent 数学任务提取节点。

该节点根据 QuestionPlan 判断是否需要数学工具，
并将自然语言问题转换为 CalculationTask。

数学任务提取失败属于非致命错误：
- 记录错误；
- 跳过 SymPy；
- 继续执行回答生成流程。
"""

from agent.extractors.base import (
    MathTaskExtractionError,
    MathTaskExtractor,
)
from agent.schemas import AgentState
from core.logger import logger
from services.token_budget import ContextBudgetExceeded


async def extract_calculation_task(
    state: AgentState,
    extractor: MathTaskExtractor,
) -> AgentState:
    """
    从用户问题中提取结构化数学任务。

    Args:
        state:
            当前 Agent 状态，应包含 QuestionPlan。

        extractor:
            实现 MathTaskExtractor 协议的任务提取器。

    Returns:
        AgentState:
            提取成功时写入 calculation_task；
            不需要计算或提取失败时保持为 None。
    """
    # 每次执行节点前清理上一轮状态，避免复用状态时残留。
    state.calculation_task = None
    state.calculation_result = None
    state.calculation_error = None

    if (
        state.plan is None
        or not state.plan.needs_calculation
    ):
        logger.info(
            f"请求 {state.request_id} 不需要数学计算，"
            "跳过任务提取"
        )

        return state

    logger.info(
        f"请求 {state.request_id} 开始提取数学任务"
    )

    try:
        task = await extractor.extract(
            question=state.question,
            subject=state.subject,
            conversation_state=state,
        )

    except ContextBudgetExceeded:
        raise

    except MathTaskExtractionError as exc:
        # 这是预期内的可降级失败，例如模型返回非法 JSON。
        state.calculation_error = str(exc)

        logger.warning(
            f"请求 {state.request_id} 数学任务提取失败："
            f"{exc}"
        )

        return state

    except Exception as exc:
        # 未预期异常只记录到服务端，不向用户暴露内部信息。
        state.calculation_error = "数学任务提取发生未预期错误"

        # 只记类型名：异常原文可能夹带题目文本或模型输出，落盘即泄露。
        logger.error(
            f"请求 {state.request_id} 数学任务提取发生未预期错误"
            f"（错误类型={type(exc).__name__}）"
        )

        return state

    if task is None:
        logger.info(
            f"请求 {state.request_id} "
            "没有可直接执行的数学任务，"
            "跳过确定性数学工具"
        )
    
        return state

    state.calculation_task = task

    logger.info(
        f"请求 {state.request_id} 数学任务提取完成："
        f"operation={task.operation}"
    )

    return state

"""
Agent 确定性数学计算节点。

该节点负责：
1. 读取 AgentState.calculation_task；
2. 在线程中执行同步 SymPy 计算；
3. 将结果写入 AgentState.calculation_result。

当前节点尚未接入工作流。
下一阶段会先加入数学任务提取器，再根据
QuestionPlan.needs_calculation 条件调用该节点。
"""

import asyncio

from agent.schemas import AgentState
from agent.tools.safe_sympy import (
    execute_calculation_task,
)
from core.logger import logger


async def execute_calculation(
    state: AgentState,
) -> AgentState:
    """
    执行 AgentState 中的结构化数学任务。

    Args:
        state:
            当前 Agent 状态。
            calculation_task 为空时直接跳过。

    Returns:
        AgentState:
            已写入 calculation_result 的同一个状态对象。
    """
    if state.calculation_task is None:
        logger.info(
            f"请求 {state.request_id} 没有数学任务，"
            "跳过计算节点"
        )

        return state

    logger.info(
        f"请求 {state.request_id} 开始执行数学任务："
        f"{state.calculation_task.operation}"
    )

    # SymPy 是同步计算库，放到线程中执行，
    # 避免直接阻塞 FastAPI 的异步事件循环。
    result = await asyncio.to_thread(
        execute_calculation_task,
        state.calculation_task,
    )

    state.calculation_result = result

    logger.info(
        f"请求 {state.request_id} 数学任务执行完成："
        f"success={result.success}"
    )

    return state
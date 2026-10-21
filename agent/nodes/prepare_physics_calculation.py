"""
PhysicsModel 数学执行准备节点。

该节点负责：
1. 读取 AgentState.physics_model；
2. 使用确定性 Adapter 转换为 CalculationTask；
3. 将结果写回 AgentState。

该节点不调用 LLM，
也不执行最终数学计算。
"""

from agent.adapters.physics_model import (
    physics_model_to_calculation_task,
)
from agent.schemas import AgentState
from core.logger import logger


def prepare_physics_calculation(
    state: AgentState,
) -> AgentState:
    """
    根据 PhysicsModel 准备确定性数学任务。

    Args:
        state:
            当前 Agent 状态。

    Returns:
        AgentState:
            成功形成数学任务时写入 calculation_task；

            没有 PhysicsModel，
            或 PhysicsModel 尚不能形成安全数学任务时，
            calculation_task 保持 None。

    注意：
        CalculationTask 为 None 是合法状态，
        但具体语义取决于 PhysicsModel：

        - physics_model=None：
          当前没有建立可用物理模型，
          Workflow 可以尝试
          Calculation Extractor fallback；

        - physics_model!=None：
          物理模型已经建立，
          但当前没有安全可执行的数学任务，
          Workflow 不应使用 Extractor
          绕过该能力边界。
    """
    # 清理旧数学执行状态，避免状态复用时
    # 把之前的 CalculationTask 带入当前物理模型。
    state.calculation_task = None
    state.calculation_result = None
    state.calculation_error = None

    if state.physics_model is None:
        logger.info(
            f"请求 {state.request_id} 没有 PhysicsModel，"
            "无法直接准备物理数学任务"
        )

        return state

    task = physics_model_to_calculation_task(
        state.physics_model
    )

    if task is None:
        logger.info(
            f"请求 {state.request_id} PhysicsModel "
            "尚未形成可直接执行的数学表达式"
        )

        return state

    state.calculation_task = task

    logger.info(
        f"请求 {state.request_id} "
        "PhysicsModel 已转换为数学任务："
        f"operation={task.operation}, "
        f"expression={task.expression}"
    )

    return state
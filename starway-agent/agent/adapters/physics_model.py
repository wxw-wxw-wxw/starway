"""
PhysicsModel 到 CalculationTask 的确定性 Adapter。

该模块只负责在两个已经定义好的领域 Contract 之间
进行确定性转换。

它不负责：
- 选择物理规律；
- 理解自然语言题目；
- 执行数学计算；
- 进行单位换算；
- 调用 LLM；
- 修改 AgentState。
"""

from agent.schemas import (
    CalculationTask,
    PhysicsModel,
)


def physics_model_to_calculation_task(
    physics_model: PhysicsModel,
) -> CalculationTask | None:
    """
    将 PhysicsModel 转换为可执行的 CalculationTask。

    Args:
        physics_model:
            已经过 PhysicsModel Schema 校验的
            结构化物理模型。

    Returns:
        CalculationTask:
            当前 PhysicsModel 已经包含可以直接交给
            确定性数学工具执行的表达式。

        None:
            当前物理模型虽然建立成功，
            但尚未形成可安全执行的数学任务。

    注意：
        PhysicsModel v1 已要求目标物理量被隔离在
        substitution_expression 等号左侧。

        因此 calculation_expression 保存的就是
        目标方程右侧可以直接求值或化简的表达式，
        Adapter 不需要再次执行方程求解。
    """
    expression = (
        physics_model.calculation_expression
    )

    if expression is None:
        return None

    return CalculationTask(
        operation="simplify",
        expression=expression,
        variable=None,
    )
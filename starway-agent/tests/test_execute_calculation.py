"""
Agent 数学计算节点测试。
"""

from agent.nodes.execute_calculation import (
    execute_calculation,
)
from agent.schemas import AgentState, CalculationTask


async def test_execute_calculation_writes_result_to_state():
    """
    数学节点应将 SymPy 结果写入 AgentState。
    """
    state = AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        calculation_task=CalculationTask(
            operation="differentiate",
            expression="x^3 + 2*x",
            variable="x",
        ),
    )

    result = await execute_calculation(state)

    assert result is state
    assert result.calculation_result is not None
    assert result.calculation_result.success is True
    assert (
        result.calculation_result.exact_result
        == "3*x**2 + 2"
    )


async def test_execute_calculation_skips_when_task_is_missing():
    """
    没有结构化数学任务时，节点应安全跳过。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    result = await execute_calculation(state)

    assert result is state
    assert result.calculation_result is None
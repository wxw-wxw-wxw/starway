"""
Physics Calculation Preparation Node 测试。

这里只验证：
PhysicsModel
→ CalculationTask
→ AgentState

不调用 LLM 或 Safe SymPy。
"""

from agent.nodes.prepare_physics_calculation import (
    prepare_physics_calculation,
)
from agent.schemas import (
    AgentState,
    CalculationTask,
    PhysicsModel,
    PhysicsQuantity,
)


def build_average_speed_model(
    *,
    calculation_expression: str | None = "120 / 2",
) -> PhysicsModel:
    """
    构造测试使用的平均速度 PhysicsModel。
    """
    return PhysicsModel(
        known_quantities=[
            PhysicsQuantity(
                name="distance",
                symbol="s",
                value="120",
                unit="km",
            ),
            PhysicsQuantity(
                name="time",
                symbol="t",
                value="2",
                unit="h",
            ),
        ],
        target_quantity=PhysicsQuantity(
            name="average_speed",
            symbol="v",
            value=None,
            unit="km/h",
        ),
        law_name="average speed definition",
        law_expression="v = s / t",
        applicability_reason=(
            "已知总路程和总时间，"
            "可以使用平均速度定义。"
        ),
        substitution_expression="v = 120 / 2",
        calculation_expression=calculation_expression,
    )


def test_prepare_physics_calculation_writes_task_to_state():
    """
    可执行 PhysicsModel 应形成 simplify CalculationTask。
    """
    state = AgentState(
        username="student_a",
        question="求平均速度",
        subject="physics",
        physics_model=build_average_speed_model(),
    )

    result = prepare_physics_calculation(
        state
    )

    assert result is state

    assert isinstance(
        result.calculation_task,
        CalculationTask,
    )

    assert (
        result.calculation_task.operation
        == "simplify"
    )

    assert (
        result.calculation_task.expression
        == "120 / 2"
    )

    assert (
        result.calculation_task.variable
        is None
    )


def test_prepare_physics_calculation_accepts_missing_model():
    """
    没有 PhysicsModel 时应安全保持
    calculation_task=None。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        subject="physics",
    )

    result = prepare_physics_calculation(
        state
    )

    assert result.calculation_task is None
    assert result.calculation_error is None


def test_prepare_physics_calculation_accepts_model_without_executable_expression():
    """
    PhysicsModel 已建立但没有安全可执行表达式时，
    不应强行生成 CalculationTask。
    """
    state = AgentState(
        username="student_a",
        question="测试单位尚未兼容的问题",
        subject="physics",
        physics_model=(
            build_average_speed_model(
                calculation_expression=None,
            )
        ),
    )

    result = prepare_physics_calculation(
        state
    )

    assert result.calculation_task is None
    assert result.calculation_error is None


def test_prepare_physics_calculation_clears_stale_task():
    """
    Preparation Node 每次执行前应清理旧数学状态，
    避免复用 AgentState 时残留旧 CalculationTask。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        subject="physics",
        physics_model=None,
        calculation_task=CalculationTask(
            operation="differentiate",
            expression="x**2",
            variable="x",
        ),
        calculation_error="旧错误",
    )

    result = prepare_physics_calculation(
        state
    )

    assert result.calculation_task is None
    assert result.calculation_result is None
    assert result.calculation_error is None
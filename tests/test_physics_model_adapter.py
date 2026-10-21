"""
PhysicsModel → CalculationTask Adapter 测试。

这里只验证两个领域 Contract 之间的
确定性转换行为。

不调用：
- LLM；
- Workflow；
- Safe SymPy。
"""

from agent.adapters.physics_model import (
    physics_model_to_calculation_task,
)
from agent.schemas import (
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
        substitution_expression=(
            "v = 120 / 2"
        ),
        calculation_expression=(
            calculation_expression
        ),
    )


def test_physics_model_to_calculation_task_builds_simplify_task():
    """
    可直接计算的 PhysicsModel
    应转换为 simplify CalculationTask。
    """
    physics_model = (
        build_average_speed_model()
    )

    task = (
        physics_model_to_calculation_task(
            physics_model
        )
    )

    assert isinstance(
        task,
        CalculationTask,
    )

    assert task.operation == "simplify"
    assert task.expression == "120 / 2"
    assert task.variable is None
    assert task.right_expression == "0"


def test_physics_model_to_calculation_task_returns_none_without_expression():
    """
    calculation_expression=None 表示当前
    没有安全可执行的数学任务。

    Adapter 必须尊重该状态，
    不能自行从 substitution_expression
    推导 CalculationTask。
    """
    physics_model = (
        build_average_speed_model(
            calculation_expression=None,
        )
    )

    task = (
        physics_model_to_calculation_task(
            physics_model
        )
    )

    assert task is None


def test_physics_model_to_calculation_task_does_not_mutate_model():
    """
    Adapter 只读取 PhysicsModel，
    不应修改上游领域状态。
    """
    physics_model = (
        build_average_speed_model()
    )

    before = physics_model.model_dump()

    physics_model_to_calculation_task(
        physics_model
    )

    after = physics_model.model_dump()

    assert after == before
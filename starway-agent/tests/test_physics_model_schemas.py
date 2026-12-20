"""
Physics Modeling 结构化 Schema 测试。

这些测试只验证 PhysicsModel Contract，
不调用真实 LLM、SymPy 或 Workflow。
"""

import pytest
from pydantic import ValidationError

from agent.schemas import (
    AgentState,
    PhysicsModel,
    PhysicsQuantity,
)


def build_average_speed_model() -> PhysicsModel:
    """
    构造一个合法的平均速度 PhysicsModel。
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
        calculation_expression="120 / 2",
    )


def test_physics_model_accepts_valid_average_speed_model():
    """
    合法的单公式物理模型应通过 Schema 校验。
    """
    model = build_average_speed_model()

    assert model.target_quantity.symbol == "v"
    assert model.target_quantity.value is None

    assert (
        model.calculation_expression
        == "120 / 2"
    )

def test_physics_quantity_normalizes_integer_value_to_string():
    """
    Provider 使用 JSON number 表示整数物理量时，
    Schema 应统一规范化为内部字符串。
    """
    quantity = PhysicsQuantity.model_validate(
        {
            "name": "work",
            "symbol": "W",
            "value": 1200,
            "unit": "J",
        }
    )

    assert quantity.value == "1200"
    assert isinstance(
        quantity.value,
        str,
    )


def test_physics_quantity_normalizes_float_value_to_string():
    """
    Provider 使用 JSON number 表示小数物理量时，
    Schema 同样应统一规范化为内部字符串。
    """
    quantity = PhysicsQuantity.model_validate(
        {
            "name": "mass",
            "symbol": "m",
            "value": 2.5,
            "unit": "kg",
        }
    )

    assert quantity.value == "2.5"
    assert isinstance(
        quantity.value,
        str,
    )


def test_physics_model_accepts_numeric_known_quantity_values():
    """
    PhysicsModel 应接受真实 LLM 常见的 JSON number，
    并在进入领域模型后统一保存为字符串。
    """
    model = PhysicsModel.model_validate(
        {
            "known_quantities": [
                {
                    "name": "work",
                    "symbol": "W",
                    "value": 1200,
                    "unit": "J",
                },
                {
                    "name": "time",
                    "symbol": "t",
                    "value": 60,
                    "unit": "s",
                },
            ],
            "target_quantity": {
                "name": "power",
                "symbol": "P",
                "value": None,
                "unit": "W",
            },
            "law_name": "power definition",
            "law_expression": "P = W / t",
            "applicability_reason": (
                "已知做功和完成这些功所用时间。"
            ),
            "substitution_expression": (
                "P = 1200 / 60"
            ),
            "calculation_expression": (
                "1200 / 60"
            ),
        }
    )

    assert (
        model.known_quantities[0].value
        == "1200"
    )

    assert (
        model.known_quantities[1].value
        == "60"
    )


def test_physics_model_rejects_known_quantity_without_value():
    """
    known_quantities 中的物理量必须已经具有已知值。
    """
    with pytest.raises(
        ValidationError,
        match="必须提供 value",
    ):
        PhysicsModel(
            known_quantities=[
                PhysicsQuantity(
                    name="distance",
                    symbol="s",
                    value=None,
                    unit="km",
                ),
            ],
            target_quantity=PhysicsQuantity(
                name="speed",
                symbol="v",
            ),
            law_name="speed definition",
            law_expression="v = s / t",
            applicability_reason="测试",
            substitution_expression="v = 120 / 2",
            calculation_expression="120 / 2",
        )


def test_physics_model_rejects_target_value():
    """
    Physics Modeling Tool 不得提前写入最终目标值。
    """
    with pytest.raises(
        ValidationError,
        match="目标物理量不得提前提供 value",
    ):
        PhysicsModel(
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
                value="60",
                unit="km/h",
            ),
            law_name="average speed definition",
            law_expression="v = s / t",
            applicability_reason="测试",
            substitution_expression="v = 120 / 2",
            calculation_expression="120 / 2",
        )


def test_physics_model_requires_target_isolated_equation():
    """
    公式左侧必须是当前待求物理量。
    """
    with pytest.raises(
        ValidationError,
        match="左侧必须是目标物理量",
    ):
        PhysicsModel(
            known_quantities=[
                PhysicsQuantity(
                    name="distance",
                    symbol="s",
                    value="120",
                ),
                PhysicsQuantity(
                    name="time",
                    symbol="t",
                    value="2",
                ),
            ],
            target_quantity=PhysicsQuantity(
                name="average_speed",
                symbol="v",
            ),
            law_name="average speed definition",
            law_expression="s = v * t",
            applicability_reason="测试",
            substitution_expression="v = 120 / 2",
            calculation_expression="120 / 2",
        )


def test_physics_model_rejects_equation_as_calculation_expression():
    """
    calculation_expression 必须能够直接交给数学工具，
    因此不能继续包含等号。
    """
    model = build_average_speed_model()

    payload = model.model_dump()

    payload[
        "calculation_expression"
    ] = "v = 120 / 2"

    with pytest.raises(
        ValidationError,
        match="不能包含等号",
    ):
        PhysicsModel.model_validate(
            payload
        )


def test_physics_model_requires_calculation_expression_to_match_substitution():
    """
    可执行数学表达式必须与代入方程的右侧保持一致。
    """
    model = build_average_speed_model()

    payload = model.model_dump()

    payload[
        "calculation_expression"
    ] = "120 * 2"

    with pytest.raises(
        ValidationError,
        match="必须与 substitution_expression",
    ):
        PhysicsModel.model_validate(
            payload
        )


def test_agent_state_defaults_to_empty_physics_modeling_fields():
    """
    Physics Modeling 节点执行前，
    AgentState 应使用安全默认状态。
    """
    state = AgentState(
        username="student_a",
        question="什么是惯性？",
        subject="physics",
    )

    assert state.physics_model is None
    assert state.physics_modeling_error is None
    assert state.physics_model_context == ""
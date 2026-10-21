"""
Physics Modeling Prompt Contract 测试。

这里只验证 Prompt 是否持续表达
PhysicsModeler 的职责和输出约束，
不调用真实模型。
"""

from agent.prompts.physics_modeling import (
    build_physics_modeling_system_prompt,
)


def test_physics_modeling_prompt_contains_structured_contract():
    """
    Prompt 必须明确 PhysicsModel 的核心结构字段。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert "known_quantities" in prompt
    assert "target_quantity" in prompt
    assert "law_name" in prompt
    assert "law_expression" in prompt

    assert (
        "applicability_reason"
        in prompt
    )

    assert (
        "substitution_expression"
        in prompt
    )

    assert (
        "calculation_expression"
        in prompt
    )


def test_physics_modeling_prompt_forbids_final_calculation():
    """
    PhysicsModeler 必须只建模，
    不得提前执行最终数学计算。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert "不负责" in prompt
    assert "最终数学计算" in prompt
    assert "最终数值答案" in prompt

    assert (
        "target_quantity"
        in prompt
    )

    assert "value 必须为 null" in prompt


def test_physics_modeling_prompt_requires_target_isolated_formula():
    """
    law_expression 和 substitution_expression
    都必须把待求物理量隔离在左侧。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert (
        "放在等号左侧"
        in prompt
    )

    assert "v = s / t" in prompt
    assert "v = 120 / 2" in prompt


def test_physics_modeling_prompt_supports_no_model_state():
    """
    当前没有适合 v1 的模型时，
    Prompt 必须要求返回 JSON null。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert "无模型规则" in prompt
    assert "只返回" in prompt
    assert "null" in prompt

    assert (
        "所有字段都为 null"
        in prompt
    )


def test_physics_modeling_prompt_preserves_calculation_extractor_boundary():
    """
    已经存在明确数学关系时，
    PhysicsModeler 可以退出，
    不应抢占 Calculation Extractor 的职责。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert (
        "已经直接给出完整数学关系"
        in prompt
    )

    assert (
        "不需要额外物理公式选择"
        in prompt
    )


def test_physics_modeling_prompt_defers_unit_conversion():
    """
    v1 不负责单位自动换算；
    需要该能力时不得伪造可执行数学任务。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert "单位自动换算" in prompt

    assert (
        "calculation_expression"
        in prompt
    )

    assert (
        "返回 null"
        in prompt
    )


def test_physics_modeling_prompt_includes_subject_rules():
    """
    System Prompt 必须组合 Physics Modeling
    专用学科规则。
    """
    prompt = (
        build_physics_modeling_system_prompt()
    )

    assert "## 物理建模规则" in prompt

    assert (
        "物理建模正确和数学计算正确"
        in prompt
    )
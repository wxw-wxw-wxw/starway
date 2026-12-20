"""
Question Planner Prompt 组合测试。
"""

from agent.prompts.planner import (
    build_planner_system_prompt,
)


def test_planner_prompt_uses_math_rules():
    """
    math 模式应包含数学规划规则。
    """
    prompt = build_planner_system_prompt(
        subject="math",
    )

    assert "代数化简" in prompt
    assert "确定性数学工具" in prompt
    assert "物理建模" not in prompt

def test_planner_prompt_uses_physics_rules():
    """
    physics 模式应包含物理规划规则。
    """
    prompt = build_planner_system_prompt(
        subject="physics",
    )

    assert "物理建模" in prompt
    assert "数学计算" in prompt
    assert "物理模型" in prompt

def test_subject_rules_do_not_replace_planner_base_contract():
    """
    加入学科规则后，
    原有 QuestionPlan JSON 输出契约必须保留。
    """
    prompt = build_planner_system_prompt(
        subject="physics",
    )

    assert '"needs_retrieval"' in prompt
    assert '"needs_calculation"' in prompt
    assert '"reason"' in prompt


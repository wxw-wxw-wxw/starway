"""
Solution Agent Prompt 组合测试。

这里只测试 Prompt Builder 的确定性行为，
不调用 OpenAI Client。
"""

from agent.prompts.solution import (
    build_solution_system_prompt,
)


def test_build_solution_system_prompt_uses_math_rules():
    """
    math 模式应包含数学规则，
    且不能混入物理专属角色。
    """
    prompt = build_solution_system_prompt(
        "math"
    )

    assert "你当前负责解答数学问题" in prompt
    assert "代数变形" in prompt
    assert "定义域" in prompt

    assert (
        "你当前负责解答物理问题"
        not in prompt
    )


def test_build_solution_system_prompt_uses_physics_rules():
    """
    physics 模式应包含物理规则，
    且不能混入数学专属角色。
    """
    prompt = build_solution_system_prompt(
        "physics"
    )

    assert "你当前负责解答物理问题" in prompt
    assert "已知量" in prompt
    assert "物理规律" in prompt
    assert "适用条件" in prompt
    assert "单位" in prompt

    assert (
        "你当前负责解答数学问题"
        not in prompt
    )


def test_subject_rules_do_not_replace_base_prompt():
    """
    加入学科规则后，
    原有 SolutionDraft 结构化输出规则仍必须存在。
    """
    prompt = build_solution_system_prompt(
        "physics"
    )

    assert "steps" in prompt
    assert "step_id" in prompt
    assert "final_answer" in prompt
    assert "verification_type" in prompt
    assert "是一个且仅一个 JSON 对象" in prompt

def test_build_solution_system_prompt_uses_primary_stage_rules():
    """
    primary 模式应包含小学教学表达规则。
    """
    prompt = build_solution_system_prompt(
        subject="math",
        education_stage="primary",
    )

    assert "当前面向小学阶段学生" in prompt
    assert "简单、直接" in prompt
    assert "直观解释" in prompt

def test_build_solution_system_prompt_combines_physics_and_high_stage():
    """
    高中物理模式应同时包含物理规则和高中教学规则。
    """
    prompt = build_solution_system_prompt(
        subject="physics",
        education_stage="high",
    )

    assert "你当前负责解答物理问题" in prompt
    assert "物理规律" in prompt

    assert "当前面向高中阶段学生" in prompt
    assert "模型条件" in prompt

def test_build_solution_system_prompt_skips_stage_rules_when_stage_is_none():
    """
    education_stage=None 时，
    不应擅自注入小学、初中或高中规则。
    """
    prompt = build_solution_system_prompt(
        subject="math",
        education_stage=None,
    )

    assert "当前面向小学阶段学生" not in prompt
    assert "当前面向初中阶段学生" not in prompt
    assert "当前面向高中阶段学生" not in prompt

def test_solution_prompt_defines_optional_math_field_contract():
    """
    Prompt 应明确区分 calculation
    与非 calculation 步骤的数学参数。
    """
    prompt = build_solution_system_prompt(
        subject="physics",
        education_stage="middle",
    )

    assert "variable 必须为 null" in prompt
    assert "right_expression 必须为 null" in prompt

    assert (
        'operation="solve" 时必须填写实际方程右侧'
        in prompt
    )

    assert (
        '其他 calculation 操作使用 "0"'
        in prompt
    )

def test_solution_prompt_uses_operation_dependent_variable_contract():
    """
    Solution Prompt 应与 CalculationTask /
    SolutionStep 的 variable Contract 保持一致。
    """
    prompt = build_solution_system_prompt(
        subject="physics",
        education_stage="middle",
    )

    assert (
        'operation="simplify" 时'
        in prompt
    )

    assert (
        "variable 可以为 null"
        in prompt
    )

    assert (
        "以下 operation 必须提供 variable"
        in prompt
    )

    assert "differentiate" in prompt
    assert "integrate" in prompt
    assert "definite_integral" in prompt
    assert "limit" in prompt
    assert "solve" in prompt

    assert (
        "不得为了填充字段而虚构变量"
        in prompt
    )
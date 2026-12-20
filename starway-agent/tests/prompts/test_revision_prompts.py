"""
Revision Agent Prompt 构建测试。
"""

from agent.prompts.revision import (
    build_revision_system_prompt,
)


def test_revision_prompt_preserves_output_contract():
    """
    Prompt 迁移后，
    原有结构化 Revision 输出契约必须保留。
    """
    prompt = build_revision_system_prompt(
        subject="math",
        education_stage=None,
    )

    assert "steps" in prompt
    assert "step_id" in prompt
    assert "final_answer" in prompt


def test_revision_prompt_preserves_revision_constraints():
    """
    Prompt 迁移后，
    Revision Agent 仍必须受到定向修正规则约束。
    """
    prompt = build_revision_system_prompt(
        subject="math",
        education_stage=None,
    )

    assert "VerificationIssue" in prompt

def test_revision_prompt_uses_math_rules():
    """
    math 模式应加入数学专属修正规则。
    """
    prompt = build_revision_system_prompt(
        subject="math",
        education_stage="high",
    )

    assert "代数变形" in prompt
    assert "定义域" in prompt

    assert "物理模型" not in prompt

def test_revision_prompt_uses_physics_rules():
    """
    physics 模式应加入物理专属修正规则。
    """
    prompt = build_revision_system_prompt(
        subject="physics",
        education_stage="high",
    )

    assert "物理模型" in prompt
    assert "适用条件" in prompt
    assert "单位" in prompt
    assert "物理意义" in prompt

def test_revision_prompt_combines_physics_and_high_stage_rules():
    """
    高中物理 Revision Prompt
    应同时包含学科规则和学段规则。
    """
    prompt = build_revision_system_prompt(
        subject="physics",
        education_stage="high",
    )

    assert "物理模型" in prompt
    assert "当前面向高中阶段学生" in prompt
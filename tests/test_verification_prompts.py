"""
Verification Agent Prompt 组合测试。
"""

from agent.prompts.verification import (
    build_verification_system_prompt,
)


def test_verification_prompt_uses_math_rules():
    """
    math 模式应加入数学审查规则。
    """
    prompt = build_verification_system_prompt(
        subject="math",
        education_stage="high",
    )

    assert "代数变形" in prompt
    assert "定义域" in prompt

    assert "物理模型" not in prompt

def test_verification_prompt_uses_physics_rules():
    """
    physics 模式应加入物理审查规则。
    """
    prompt = build_verification_system_prompt(
        subject="physics",
        education_stage="high",
    )

    assert "物理模型" in prompt
    assert "适用" in prompt
    assert "单位" in prompt
    assert "物理意义" in prompt

def test_verification_subject_rules_do_not_replace_base_prompt():
    """
    学科规则不能覆盖原有结构化审查契约。
    """
    prompt = build_verification_system_prompt(
        subject="physics",
        education_stage="high",
    )

    assert "decision" in prompt
    assert "issues" in prompt
    assert "summary" in prompt
    assert "approved" in prompt
    assert "revision_required" in prompt
from agent.prompts.calculation_extractor import (
    build_calculation_extraction_system_prompt,
)


def test_calculation_extractor_prompt_uses_math_rules():
    """
    math 模式应包含数学计算任务提取规则。
    """
    prompt = (
        build_calculation_extraction_system_prompt(
            subject="math",
        )
    )

    assert "代数化简" in prompt
    assert "求导" in prompt
    assert "自然语言物理题" not in prompt

def test_calculation_extractor_prompt_uses_physics_rules():
    """
    physics 模式不得让 Extractor 越权承担物理建模。
    """
    prompt = (
        build_calculation_extraction_system_prompt(
            subject="physics",
        )
    )

    assert "物理模型" in prompt
    assert "不负责独立选择" in prompt
    assert "数学表达式" in prompt

def test_subject_rules_do_not_replace_extraction_contract():
    """
    学科规则不能破坏原有 CalculationTask 输出契约。
    """
    prompt = (
        build_calculation_extraction_system_prompt(
            subject="physics",
        )
    )

    # 用你真实 Base Prompt 中已经存在的字段。
    assert '"operation"' in prompt
    assert '"expression"' in prompt
    assert '"variable"' in prompt

def test_calculation_extractor_prompt_defines_variable_contract():
    """
    Prompt 应明确区分 simplify
    与其他需要数学变量的操作。
    """
    prompt = (
        build_calculation_extraction_system_prompt(
            subject="physics",
        )
    )

    assert (
        "simplify 不需要数学变量"
        in prompt
    )

    assert (
        "variable 必须为 null"
        in prompt
    )

    assert (
        "不要为了满足字段格式虚构"
        in prompt
    )

    assert '"expression": "120/2"' in prompt

def test_calculation_extractor_prompt_defines_no_task_contract():
    """
    Prompt 应明确允许返回 no-task，
    并使用 JSON null 表示。
    """
    prompt = (
        build_calculation_extraction_system_prompt(
            subject="physics",
        )
    )

    assert (
        "无任务规则"
        in prompt
    )

    assert (
        "只返回 JSON"
        in prompt
    )

    assert (
        "所有字段均为 null 的对象"
        in prompt
    )

    assert (
        "需要最终进行计算"
        in prompt
    )

    assert (
        "当前已经存在可直接提取的"
        in prompt
    )
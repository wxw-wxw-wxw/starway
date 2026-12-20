"""
问题计划规范化规则。

大模型负责理解用户意图，
本模块负责执行系统级的确定性安全策略。

例如：
- 数学计算结果必须验证；
- 证明和错题分析必须验证；
- 使用知识库内容时需要验证引用依据；
- 普通闲聊通常不需要验证。
"""

from agent.schemas import QuestionPlan


VERIFICATION_REQUIRED_TYPES = {
    "calculation",
    "proof",
    "practice",
    "error_analysis",
}


def normalize_question_plan(
    plan: QuestionPlan,
) -> QuestionPlan:
    """
    根据系统策略规范化问题计划。

    Args:
        plan:
            问题规划器生成并经过 Pydantic 校验的原始计划。

    Returns:
        QuestionPlan:
            已应用确定性验证策略的新计划对象。

    规则：
        1. 计算、证明、练习生成、错题分析必须验证；
        2. 使用知识库时，需要验证引用或知识依据；
        3. 不直接修改传入对象，避免隐藏副作用。
    """
    # 当前评测中的 practice 均表示生成带答案的数学练习，
    # 因此暂时强制需要计算或答案验证。
    #
    # 这是阶段性规则。后续应增加 needs_answer_generation
    # 或 calculation_scope 字段，以区分：
    # - 生成带答案的计算练习；
    # - 生成无需计算的概念练习。
    requires_calculation = (
        plan.needs_calculation
        or plan.question_type == "practice"
    )

    requires_verification = (
        plan.question_type
        in VERIFICATION_REQUIRED_TYPES
        or requires_calculation
        or plan.needs_retrieval
    )

    return plan.model_copy(
        update={
            "needs_calculation": requires_calculation,
            "needs_verification": requires_verification,
        }
    )
"""
问题规划失败时使用的保守兜底计划。

兜底计划的目标不是准确分类，而是保证：
1. 现有 RAG 问答流程仍然能够继续执行；
2. 不因规划失败而错误跳过知识库；
3. 不在没有确定依据时自动调用数学工具。
"""

from agent.schemas import QuestionPlan


def build_fallback_question_plan() -> QuestionPlan:
    """
    构建问题规划失败时使用的安全计划。

    Returns:
        QuestionPlan:
            默认继续进行通用知识库检索，
            但暂时不自动调用数学计算工具。

    注意：
        当前工作流尚未启用条件路由，所以该计划主要用于：
        - 保证 state.plan 始终存在；
        - 记录规划失败状态；
        - 为后续路由功能提供稳定输入。
    """
    return QuestionPlan(
        question_type="other",
        knowledge_points=[],
        needs_retrieval=True,
        retrieval_target="general",
        needs_calculation=False,
        needs_verification=True,
        answer_style="step_by_step",
        confidence=0.0,
        reason=(
            "问题规划失败，使用保守兜底计划："
            "继续检索知识库，不自动调用计算工具。"
        ),
    )
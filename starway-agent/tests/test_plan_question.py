"""
Agent 问题规划节点测试。

测试使用 FakeQuestionPlanner，
不会调用真实大模型或消耗 API。
"""

from agent.nodes.plan_question import plan_question
from agent.schemas import AgentState, QuestionPlan,SubjectType
from agent.planners.fallback import build_fallback_question_plan

class FakeQuestionPlanner:
    """
    返回固定 QuestionPlan 的假规划器。

    同时记录接收到的问题，
    用于验证节点是否正确传递用户输入。
    """

    def __init__(self, plan: QuestionPlan):
        self.plan_result = plan
        self.received_question: str | None = None
        self.received_subject = None
    async def plan(
        self,
        *,
        question: str,
        subject:SubjectType,
        conversation_state=None,
    ) -> QuestionPlan:
        self.received_question = question
        self.received_subject = subject
        return self.plan_result


async def test_plan_question_writes_plan_to_agent_state():
    """
    问题规划节点应将规划器结果写入 AgentState.plan。
    """
    expected_plan = QuestionPlan(
        question_type="concept",
        knowledge_points=[
            "导数",
            "瞬时变化率",
        ],
        needs_retrieval=True,
        retrieval_target="concept",
        needs_calculation=False,
        needs_verification=True,
        answer_style="detailed",
        confidence=0.92,
        reason="概念解释需要参考教材定义",
    )

    planner = FakeQuestionPlanner(expected_plan)

    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    result = await plan_question(
        state=state,
        planner=planner,
    )

    assert result is state
    assert result.plan == expected_plan
    assert planner.received_question == "什么是导数？"


async def test_calculation_question_can_require_retrieval():
    """
    计算问题可以同时需要 RAG 和数学工具。

    该测试固定“题型”和“能力需求”不是互斥关系，
    防止后续错误地把 calculation 直接等同于跳过 RAG。
    """
    expected_plan = QuestionPlan(
        question_type="calculation",
        knowledge_points=[
            "二次函数",
            "配方法",
            "函数最值",
        ],
        needs_retrieval=True,
        retrieval_target="worked_example",
        needs_calculation=True,
        needs_verification=True,
        answer_style="step_by_step",
        confidence=0.95,
        reason=(
            "需要检索配方法例题，"
            "并使用数学工具验证最终结果"
        ),
    )

    planner = FakeQuestionPlanner(expected_plan)

    state = AgentState(
        username="student_a",
        question=(
            "参考教材中的配方法例题，"
            "求 x²+2x+1 的最小值"
        ),
    )

    result = await plan_question(
        state=state,
        planner=planner,
    )

    assert result.plan is not None
    assert result.plan.question_type == "calculation"

    # 计算题仍然可以使用知识库。
    assert result.plan.needs_retrieval is True
    assert result.plan.retrieval_target == "worked_example"

    # 同时也需要确定性计算工具和答案验证。
    assert result.plan.needs_calculation is True
    assert result.plan.needs_verification is True


def test_question_plan_rejects_invalid_confidence():
    """
    confidence 必须位于 0～1 之间。
    Pydantic 应拒绝非法置信度。
    """
    import pytest
    from pydantic import ValidationError

    with pytest.raises(ValidationError):
        QuestionPlan(
            question_type="other",
            confidence=1.5,
        )

def test_fallback_question_plan_keeps_retrieval_enabled():
    """
    规划失败时应继续保留知识库检索能力，
    避免因为分类器异常而跳过现有 RAG。
    """
    plan = build_fallback_question_plan()

    assert plan.question_type == "other"
    assert plan.needs_retrieval is True
    assert plan.retrieval_target == "general"
    assert plan.needs_calculation is False
    assert plan.needs_verification is True
    assert plan.confidence == 0.0

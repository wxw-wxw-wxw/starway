"""
问题规划器统一协议。

Agent 节点只依赖 QuestionPlanner 协议，
不会直接依赖某个具体的大模型 SDK。

自动化测试可以使用 FakeQuestionPlanner，
生产环境后续再接入真实的大模型规划器。
"""

from typing import Protocol

from agent.schemas import AgentState, QuestionPlan,SubjectType


class QuestionPlanner(Protocol):
    """
    教学问题规划器协议。

    任何实现只要提供异步 plan() 方法，
    就可以被问题规划节点使用。
    """

    async def plan(
        self,
        *,
        question: str,
        subject: SubjectType,
        conversation_state: AgentState | None = None,
    ) -> QuestionPlan:
        """
        根据用户问题生成结构化执行计划。

        Args:
            question:
                用户本次提出的原始问题。

        Returns:
            QuestionPlan:
                经 Pydantic 校验后的执行计划。
        """
        ...

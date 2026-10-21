"""
结构化解答草稿生成器协议。

节点只依赖 SolutionDraftGenerator 协议，
不会直接依赖具体的大模型 SDK。
"""

from typing import Protocol

from agent.schemas import AgentState, SolutionDraft,SubjectType,EducationStage


class SolutionDraftGenerationError(RuntimeError):
    """
    结构化解答草稿生成失败。

    可能原因包括：
    - 模型调用失败；
    - 模型返回空内容；
    - JSON 格式非法；
    - SolutionDraft 校验失败。

    这是可降级错误，不应直接导致整个请求崩溃。
    """


class SolutionDraftGenerator(Protocol):
    """
    结构化解答草稿生成器协议。
    """

    async def generate(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None,
        memory_context: str,
        knowledge_context: str,
        physics_model_context: str,
        calculation_context: str,
        conversation_state: AgentState | None = None,
    ) -> SolutionDraft:
        """
        根据问题和上下文生成结构化解答草稿。

        Args:
            question:
                用户当前问题。

            subject:
                当前教学学科。

            education_stage:
                当前教育学段。

            memory_context:
                已整理的学生记忆上下文。

            knowledge_context:
                已整理的教材和知识库上下文。

            physics_model_context:
                前置 Physics Modeling 已建立的
                结构化物理建模结果。

            calculation_context:
                已整理的确定性数学工具结果。

        Returns:
            SolutionDraft:
                经过 Pydantic 校验的解答草稿。
        """
        ...

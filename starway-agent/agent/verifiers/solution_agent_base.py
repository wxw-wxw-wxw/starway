"""
Verification Agent 的公共协议。

工作流节点依赖该协议，
不直接依赖具体 OpenAI-compatible Client。
"""

from typing import Protocol

from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionVerificationReport,
    EducationStage,
    SubjectType,
)


class SolutionVerificationError(RuntimeError):
    """
    Verification Agent 调用、解析或 Schema 校验失败。
    """


class SolutionVerificationAgent(Protocol):
    """
    结构化解答审查 Agent 协议。
    """

    async def verify(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None,
        solution_draft: SolutionDraft,
        deterministic_report: (
            DeterministicVerificationReport | None
        ),
        knowledge_context: str,
        conversation_state: AgentState | None = None,
    ) -> SolutionVerificationReport:
        """
        审查当前结构化解答。

        Args:
            question:
                用户原始问题。

            education_stage:
                用户当前学段

            subject:
                用户当前学科
                    solution_draft:
            solution_draft:
                当前待审查的结构化解答草稿。

            deterministic_report:
                已完成的确定性数学验证结果。

            knowledge_context:
                当前 RAG 提供的教材或知识库资料。

        Returns:
            SolutionVerificationReport:
                approved 或 revision_required 的结构化报告。

        Raises:
            SolutionVerificationError:
                调用、解析或 Schema 校验失败。
        """
        ...

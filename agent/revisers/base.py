"""
Solution Revision Agent 公共协议。

Revision Agent 只负责根据已经确认的验证问题
修改当前 SolutionDraft。

工作流依赖该协议，
不直接依赖具体模型供应商实现。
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


class SolutionRevisionError(RuntimeError):
    """
    Revision Agent 调用、解析或结果校验失败。
    """


class SolutionRevisionAgent(Protocol):
    """
    结构化解答 Revision Agent 协议。
    """

    async def revise(
        self,
        *,
        question: str,
        subject: SubjectType,
        education_stage: EducationStage | None,
        solution_draft: SolutionDraft,
        verification_report: SolutionVerificationReport,
        deterministic_report: (
            DeterministicVerificationReport | None
        ),
        knowledge_context: str,
        conversation_state: AgentState | None = None,
    ) -> SolutionDraft:
        """
        根据验证报告修正当前结构化解答。

        Args:
            question:
                用户原始问题。

            subject:
                用户当前科目
            
            education_stage:
                用户当前学段
                
            solution_draft:
                当前需要修正的结构化解答。

            verification_report:
                Verification Agent 给出的结构化问题报告。

            deterministic_report:
                确定性数学验证结果。

            knowledge_context:
                当前教材或知识库上下文。

        Returns:
            SolutionDraft:
                修正后的完整结构化解答。

        Raises:
            SolutionRevisionError:
                Revision Agent 调用、解析或结果校验失败。
        """
        ...

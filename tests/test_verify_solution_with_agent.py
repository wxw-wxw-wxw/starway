"""
Verification Agent 节点测试。

测试使用 Fake Agent，不调用真实模型。
"""

import pytest

from agent.nodes.verify_solution_with_agent import (
    verify_solution_with_agent,
)
from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionStep,
    SolutionVerificationReport,
)
from agent.verifiers.solution_agent_base import (
    SolutionVerificationError,
)


def build_draft() -> SolutionDraft:
    """
    创建测试使用的结构化解答草稿。
    """
    return SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**2",
                expression_after="2*x",
                justification="幂函数求导公式",
                verification_type="calculation",
                variable="x",
                operation="differentiate",
            )
        ],
        final_answer="导数为 2*x。",
    )


class FakeSolutionVerificationAgent:
    """
    返回固定 approved 报告的 Fake Agent。
    """

    def __init__(self) -> None:
        self.call_count = 0

    async def verify(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionVerificationReport:
        self.call_count += 1

        return SolutionVerificationReport(
            decision="approved",
            issues=[],
            summary="当前解答通过审查。",
        )


class FailingSolutionVerificationAgent:
    """
    模拟已知 Verification Agent 错误。
    """

    async def verify(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionVerificationReport:
        raise SolutionVerificationError(
            "模型输出不是合法验证报告"
        )


@pytest.mark.asyncio
async def test_verification_agent_writes_report():
    """
    审查成功时应写入 AgentState。
    """
    verifier = FakeSolutionVerificationAgent()

    state = AgentState(
        username="student_a",
        question="求 x² 的导数",
        solution_draft=build_draft(),
        deterministic_verification_report=(
            DeterministicVerificationReport(
                results=[]
            )
        ),
        knowledge_context="幂函数求导公式。",
    )

    result = await verify_solution_with_agent(
        state,
        verifier=verifier,
    )

    assert verifier.call_count == 1
    assert result.solution_verification_report is not None

    assert (
        result.solution_verification_report.decision
        == "approved"
    )

    assert result.solution_verification_error is None


@pytest.mark.asyncio
async def test_verification_agent_skips_without_draft():
    """
    没有 SolutionDraft 时不应调用 Verification Agent。
    """
    verifier = FakeSolutionVerificationAgent()

    state = AgentState(
        username="student_a",
        question="测试问题",
    )

    result = await verify_solution_with_agent(
        state,
        verifier=verifier,
    )

    assert verifier.call_count == 0
    assert result.solution_verification_report is None


@pytest.mark.asyncio
async def test_verification_agent_records_known_error():
    """
    已知 Verification Agent 错误应安全写入状态。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=build_draft(),
    )

    result = await verify_solution_with_agent(
        state,
        verifier=FailingSolutionVerificationAgent(),
    )

    assert result.solution_verification_report is None

    assert result.solution_verification_error == (
        "模型输出不是合法验证报告"
    )


@pytest.mark.asyncio
async def test_verification_agent_clears_stale_report():
    """
    节点重新运行时不能继续使用旧报告。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=None,
        solution_verification_report=(
            SolutionVerificationReport(
                decision="approved",
                issues=[],
                summary="旧报告",
            )
        ),
        solution_verification_error="旧错误",
    )

    result = await verify_solution_with_agent(
        state,
        verifier=FakeSolutionVerificationAgent(),
    )

    assert result.solution_verification_report is None
    assert result.solution_verification_error is None

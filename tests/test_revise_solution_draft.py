"""
Solution Revision 节点测试。

测试使用 Fake Revision Agent，
不调用真实模型。
"""

import pytest

from agent.nodes.revise_solution_draft import (
    revise_solution_draft,
)
from agent.revisers.base import (
    SolutionRevisionError,
)
from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionStep,
    SolutionVerificationReport,
    StepVerificationResult,
    VerificationIssue,
)


def build_original_draft() -> SolutionDraft:
    """
    创建存在公式说明问题的原始草稿。
    """
    return SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**2",
                expression_after="2*x",
                justification="积分公式",
                verification_type="calculation",
                operation="differentiate",
                variable="x",
            )
        ],
        final_answer="导数为 2*x。",
    )


def build_revised_draft() -> SolutionDraft:
    """
    创建修正公式依据后的草稿。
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
                operation="differentiate",
                variable="x",
            )
        ],
        final_answer="导数为 2*x。",
    )


def build_revision_report(
) -> SolutionVerificationReport:
    """
    创建要求修正的 Verification Report。
    """
    return SolutionVerificationReport(
        decision="revision_required",
        issues=[
            VerificationIssue(
                step_id=1,
                issue_type="formula",
                message="公式依据描述错误",
                suggestion="将依据修改为幂函数求导公式",
            )
        ],
        summary="计算结果正确，但公式依据需要修正。",
    )


def build_deterministic_report(
) -> DeterministicVerificationReport:
    """
    创建已经通过数学验证的报告。
    """
    return DeterministicVerificationReport(
        results=[
            StepVerificationResult(
                step_id=1,
                verification_type="calculation",
                status="passed",
                message="计算步骤验证通过",
                claimed_expression="2*x",
                computed_expression="2*x",
            )
        ]
    )

class FakeSolutionRevisionAgent:
    """
    返回固定修正草稿的 Fake Revision Agent。
    """

    def __init__(self) -> None:
        self.call_count = 0
        self.received_arguments = None

    async def revise(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        verification_report,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionDraft:
        """
        记录调用参数并返回修正后的草稿。
        """
        self.call_count += 1

        self.received_arguments = {
            "question": question,
            "solution_draft": solution_draft,
            "verification_report": verification_report,
            "deterministic_report": deterministic_report,
            "knowledge_context": knowledge_context,
        }

        return build_revised_draft()


@pytest.mark.asyncio
async def test_revision_replaces_solution_draft():
    """
    revision_required 时应调用 Revision Agent
    并替换当前 SolutionDraft。
    """
    reviser = FakeSolutionRevisionAgent()

    state = AgentState(
        username="student_a",
        question="求 x² 的导数",
        solution_draft=build_original_draft(),
        deterministic_verification_report=(
            build_deterministic_report()
        ),
        solution_verification_report=(
            build_revision_report()
        ),
        knowledge_context="幂函数求导公式。",
    )

    result = await revise_solution_draft(
        state,
        reviser=reviser,
    )

    assert reviser.call_count == 1

    assert (
        result.solution_draft.steps[0].justification
        == "幂函数求导公式"
    )

    assert result.revision_count == 1
    assert result.solution_revision_error is None

@pytest.mark.asyncio
async def test_revision_passes_required_context():
    """
    Revision Agent 必须拿到原题、原草稿、
    Verification Report、确定性报告和知识上下文。
    """
    reviser = FakeSolutionRevisionAgent()

    original_draft = build_original_draft()
    verification_report = build_revision_report()
    deterministic_report = (
        build_deterministic_report()
    )

    state = AgentState(
        username="student_a",
        question="求 x² 的导数",
        solution_draft=original_draft,
        deterministic_verification_report=(
            deterministic_report
        ),
        solution_verification_report=(
            verification_report
        ),
        knowledge_context="测试教材内容",
    )

    await revise_solution_draft(
        state,
        reviser=reviser,
    )

    arguments = reviser.received_arguments

    assert arguments["question"] == "求 x² 的导数"

    assert (
        arguments["solution_draft"]
        is original_draft
    )

    assert (
        arguments["verification_report"]
        is verification_report
    )

    assert (
        arguments["deterministic_report"]
        is deterministic_report
    )

    assert (
        arguments["knowledge_context"]
        == "测试教材内容"
    )

@pytest.mark.asyncio
async def test_revision_invalidates_old_derived_state():
    """
    SolutionDraft 修改后，
    旧验证报告和旧渲染结果必须全部清除。
    """
    state = AgentState(
        username="student_a",
        question="求 x² 的导数",
        solution_draft=build_original_draft(),
        deterministic_verification_report=(
            build_deterministic_report()
        ),
        solution_verification_report=(
            build_revision_report()
        ),
        structured_answer_markdown="旧答案",
        solution_render_error="旧渲染错误",
    )

    result = await revise_solution_draft(
        state,
        reviser=FakeSolutionRevisionAgent(),
    )

    assert (
        result.deterministic_verification_report
        is None
    )

    assert (
        result.solution_verification_report
        is None
    )

    assert result.solution_verification_error is None
    assert result.structured_answer_markdown is None
    assert result.solution_render_error is None

@pytest.mark.asyncio
async def test_revision_skips_approved_report():
    """
    approved 状态不应调用 Revision Agent。
    """
    reviser = FakeSolutionRevisionAgent()

    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=build_original_draft(),
        solution_verification_report=(
            SolutionVerificationReport(
                decision="approved",
                issues=[],
                summary="当前答案通过审查。",
            )
        ),
    )

    result = await revise_solution_draft(
        state,
        reviser=reviser,
    )

    assert reviser.call_count == 0
    assert result.revision_count == 0

@pytest.mark.asyncio
async def test_revision_stops_after_max_revision_count():
    """
    达到自动 Revision 上限后，
    不得再次调用 Revision Agent。
    """
    reviser = FakeSolutionRevisionAgent()

    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=build_original_draft(),
        solution_verification_report=(
            build_revision_report()
        ),
        revision_count=1,
    )

    result = await revise_solution_draft(
        state,
        reviser=reviser,
    )

    assert reviser.call_count == 0
    assert result.revision_count == 1

class FailingSolutionRevisionAgent:
    """
    模拟已知 Revision Agent 错误。
    """

    async def revise(
        self,
        *,
        question,
        subject,
        education_stage,
        solution_draft,
        verification_report,
        deterministic_report,
        knowledge_context,
        conversation_state=None,
    ) -> SolutionDraft:
        raise SolutionRevisionError(
            "模型返回的修正草稿不合法"
        )

@pytest.mark.asyncio
async def test_revision_records_known_error():
    """
    已知 Revision Agent 错误应安全写入状态，
    并保留当前原始草稿。
    """
    original_draft = build_original_draft()

    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=original_draft,
        solution_verification_report=(
            build_revision_report()
        ),
    )

    result = await revise_solution_draft(
        state,
        reviser=FailingSolutionRevisionAgent(),
    )

    assert result.solution_draft is original_draft

    assert result.revision_count == 0

    assert result.solution_revision_error == (
        "模型返回的修正草稿不合法"
    )

@pytest.mark.asyncio
async def test_revision_skips_without_solution_draft():
    """
    没有 SolutionDraft 时无法执行 Revision。
    """
    reviser = FakeSolutionRevisionAgent()

    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_verification_report=(
            build_revision_report()
        ),
    )

    result = await revise_solution_draft(
        state,
        reviser=reviser,
    )

    assert reviser.call_count == 0
    assert result.revision_count == 0


@pytest.mark.asyncio
async def test_revision_skips_without_verification_report():
    """
    没有 Verification Report 时不得自行修改答案。
    """
    reviser = FakeSolutionRevisionAgent()

    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=build_original_draft(),
    )

    result = await revise_solution_draft(
        state,
        reviser=reviser,
    )

    assert reviser.call_count == 0
    assert result.revision_count == 0

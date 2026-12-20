"""
结构化解答草稿确定性验证节点测试。

测试使用 Fake CalculationStepVerifier，
不直接调用真实 SymPy。
"""

from typing import Any

import pytest

from agent.nodes.verify_solution_draft import (
    verify_solution_draft,
)
from agent.schemas import (
    AgentState,
    DeterministicVerificationReport,
    SolutionDraft,
    SolutionStep,
)
from agent.verifiers.base import (
    CalculationVerificationOutcome,
)


class FakeCalculationStepVerifier:
    """
    返回预设验证结果，并记录调用参数。
    """

    def __init__(
        self,
        *,
        outcomes: list[
            CalculationVerificationOutcome
        ],
    ) -> None:
        self._outcomes = outcomes
        self.calls: list[dict[str, Any]] = []

    async def verify(
        self,
        *,
        task,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        """
        记录完整数学任务，并按顺序返回预设结果。
        """
        self.calls.append(
            {
                "task": task,
                "claimed_expression": claimed_expression,
            }
        )

        return self._outcomes[
            len(self.calls) - 1
        ]


class FailingCalculationStepVerifier:
    """
    模拟底层数学验证器异常。
    """
    async def verify(
        self,
        *,
        task,
        claimed_expression: str,
    ) -> CalculationVerificationOutcome:
        raise RuntimeError(
            "包含内部实现细节的验证异常"
        )

def build_mixed_solution_draft() -> SolutionDraft:
    """
    创建包含逻辑步骤和计算步骤的测试草稿。
    """
    return SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="说明使用的求导规则",
                justification="使用幂函数求导公式",
                verification_type="formula",
            ),
            SolutionStep(
                step_id=2,
                description="计算多项式的导数",
                expression_before="x**3 + 2*x",
                expression_after="3*x**2 + 2",
                justification=(
                    "幂函数求导公式和和函数求导法则"
                ),
                verification_type="calculation",
                operation="differentiate",
                variable="x",
            ),
        ],
        final_answer="f'(x) = 3*x**2 + 2",
    )


@pytest.mark.asyncio
async def test_verify_solution_draft_records_passed_step():
    """
    重新计算结果一致时，应记录 passed。
    """
    verifier = FakeCalculationStepVerifier(
        outcomes=[
            CalculationVerificationOutcome(
                matched=True,
                computed_expression="3*x**2 + 2",
            )
        ]
    )

    state = AgentState(
        username="student_a",
        question="求 x³+2x 的导数",
        solution_draft=build_mixed_solution_draft(),
    )

    result = await verify_solution_draft(
        state,
        verifier=verifier,
    )

    report = result.deterministic_verification_report

    assert report is not None
    assert len(report.results) == 2

    assert report.results[0].status == "skipped"
    assert report.results[1].status == "passed"

    assert report.has_calculation_steps is True
    assert report.all_calculation_steps_passed is True

    assert len(verifier.calls) == 1

    call = verifier.calls[0]

    assert call["task"].operation == "differentiate"
    assert call["task"].expression == "x**3 + 2*x"
    assert call["task"].variable == "x"

    assert (
        call["claimed_expression"]
        == "3*x**2 + 2"
    )

    assert call["task"].right_expression == "0"
    assert call["task"].lower_bound is None
    assert call["task"].upper_bound is None
    assert call["task"].limit_point is None
    


@pytest.mark.asyncio
async def test_verify_solution_draft_records_mismatch():
    """
    重新计算结果不一致时，应记录 failed。
    """
    verifier = FakeCalculationStepVerifier(
        outcomes=[
            CalculationVerificationOutcome(
                matched=False,
                computed_expression="3*x**2 + 2",
            )
        ]
    )

    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**3 + 2*x",
                expression_after="2*x + 2",
                justification="幂函数求导公式",
                verification_type="calculation",
                variable="x",
                operation="differentiate",
            )
        ],
        final_answer="f'(x) = 2*x + 2",
    )

    state = AgentState(
        username="student_a",
        question="求函数的导数",
        solution_draft=draft,
    )

    result = await verify_solution_draft(
        state,
        verifier=verifier,
    )

    report = result.deterministic_verification_report

    assert report is not None
    assert report.results[0].status == "failed"

    assert report.results[0].claimed_expression == (
        "2*x + 2"
    )

    assert report.results[0].computed_expression == (
        "3*x**2 + 2"
    )

    assert report.all_calculation_steps_passed is False


@pytest.mark.asyncio
async def test_verify_solution_draft_records_safe_error():
    """
    验证器异常应转换为安全的 error 结果。
    """
    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=build_mixed_solution_draft(),
    )

    result = await verify_solution_draft(
        state,
        verifier=FailingCalculationStepVerifier(),
    )

    report = result.deterministic_verification_report

    assert report is not None

    calculation_result = report.results[1]

    assert calculation_result.status == "error"
    assert calculation_result.message == (
        "确定性数学验证执行失败"
    )

    assert "内部实现细节" not in (
        calculation_result.message
    )

    assert report.all_calculation_steps_passed is False


@pytest.mark.asyncio
async def test_verify_solution_draft_skips_without_draft():
    """
    没有结构化解答草稿时不应调用验证器。
    """
    verifier = FakeCalculationStepVerifier(
        outcomes=[]
    )

    state = AgentState(
        username="student_a",
        question="测试问题",
    )

    result = await verify_solution_draft(
        state,
        verifier=verifier,
    )

    assert (
        result.deterministic_verification_report
        is None
    )

    assert verifier.calls == []


@pytest.mark.asyncio
async def test_verify_solution_draft_clears_stale_report():
    """
    节点重新执行时应清除旧验证报告。
    """
    stale_report = DeterministicVerificationReport(
        results=[]
    )

    state = AgentState(
        username="student_a",
        question="测试问题",
        solution_draft=None,
        deterministic_verification_report=(
            stale_report
        ),
    )

    result = await verify_solution_draft(
        state,
        verifier=FakeCalculationStepVerifier(
            outcomes=[]
        ),
    )

    assert (
        result.deterministic_verification_report
        is None
    )


@pytest.mark.asyncio
async def test_verify_solution_draft_checks_every_calculation_step():
    """
    多个 calculation 步骤都必须被独立验证。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="计算导数",
                expression_before="x**3",
                expression_after="3*x**2",
                justification="幂函数求导公式",
                verification_type="calculation",
                operation="differentiate",
                variable="x",
            ),
            SolutionStep(
                step_id=2,
                description="化简表达式",
                expression_before="3*x**2 + 0",
                expression_after="3*x**2",
                justification="加法恒等式",
                verification_type="calculation",
                variable="x",
                operation="simplify",
            ),
        ],
        final_answer="结果为 3*x**2。",
    )

    verifier = FakeCalculationStepVerifier(
        outcomes=[
            CalculationVerificationOutcome(
                matched=True,
                computed_expression="3*x**2",
            ),
            CalculationVerificationOutcome(
                matched=True,
                computed_expression="3*x**2",
            ),
        ]
    )

    state = AgentState(
        username="student_a",
        question="测试多步骤验证",
        solution_draft=draft,
    )

    result = await verify_solution_draft(
        state,
        verifier=verifier,
    )

    report = result.deterministic_verification_report

    assert report is not None
    assert len(verifier.calls) == 2
    assert len(report.calculation_results) == 2
    assert report.all_calculation_steps_passed is True
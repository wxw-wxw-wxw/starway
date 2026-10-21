"""
结构化解答 Schema 测试。
"""

import pytest
from pydantic import ValidationError

from agent.schemas import (
    SolutionDraft,
    SolutionStep,
    AgentState,
    DeterministicVerificationReport,
    StepVerificationResult,
    SolutionVerificationReport,
    VerificationIssue,
)


def test_solution_draft_accepts_valid_continuous_steps():
    """
    合法且编号连续的结构化步骤应通过校验。
    """
    draft = SolutionDraft(
        steps=[
            SolutionStep(
                step_id=1,
                description="使用和函数求导法则",
                expression_before="x**3 + 2*x",
                expression_after="diff(x**3) + diff(2*x)",
                justification="和函数求导法则",
                verification_type="formula",
            ),
            SolutionStep(
                step_id=2,
                description="分别计算两项的导数",
                expression_before="x**3 + 2*x",
                expression_after="3*x**2 + 2",
                justification="幂函数求导公式",
                verification_type="calculation",
                variable="x",
                operation="differentiate",
            ),
        ],
        final_answer="f'(x)=3*x**2 + 2",
    )

    assert len(draft.steps) == 2
    assert draft.final_answer == "f'(x)=3*x**2 + 2"


def test_calculation_step_requires_operation():
    """
    calculation 类型步骤必须声明数学操作。
    """
    with pytest.raises(
        ValidationError,
        match="必须提供 operation",
    ):
        SolutionStep(
            step_id=1,
            description="计算导数",
            expression_before="x**3",
            expression_after="3*x**2",
            justification="幂函数求导公式",
            verification_type="calculation",
            variable="x",
            operation=None,
        )


def test_calculation_step_requires_expression_before():
    """
    calculation 类型步骤必须提供运算前表达式。
    """
    with pytest.raises(
        ValidationError,
        match="expression_before",
    ):
        SolutionStep(
            step_id=1,
            description="计算导数",
            expression_before=None,
            expression_after="3*x**2",
            justification="幂函数求导公式",
            verification_type="calculation",
            variable="x",
            operation="differentiate",
        )


def test_calculation_step_requires_expression_after():
    """
    calculation 类型步骤必须提供运算后表达式。
    """
    with pytest.raises(
        ValidationError,
        match="expression_after",
    ):
        SolutionStep(
            step_id=1,
            description="计算导数",
            expression_before="x**3",
            expression_after=None,
            justification="幂函数求导公式",
            verification_type="calculation",
            variable="x",
            operation="differentiate",
        )


def test_solution_draft_requires_continuous_step_ids():
    """
    步骤编号必须从 1 开始并保持连续。
    """
    with pytest.raises(
        ValidationError,
        match="必须从 1 开始并保持连续",
    ):
        SolutionDraft(
            steps=[
                SolutionStep(
                    step_id=1,
                    description="第一步",
                    justification="测试",
                    verification_type="logic",
                ),
                SolutionStep(
                    step_id=3,
                    description="第三步",
                    justification="测试",
                    verification_type="logic",
                ),
            ],
            final_answer="测试答案",
        )

def test_agent_state_defaults_to_empty_solution_fields():
    """
    结构化解答相关节点执行前，
    AgentState 应使用安全默认值。
    """
    state = AgentState(
        username="student_a",
        question="什么是导数？",
    )

    assert state.solution_draft is None
    assert state.solution_generation_error is None

    assert (
        state.deterministic_verification_report
        is None
    )

    assert state.solution_verification_report is None
    assert state.solution_verification_error is None

    assert state.revision_count == 0
    assert state.solution_revision_error is None

    assert state.structured_answer_markdown is None
    assert state.solution_render_error is None

def test_verification_report_without_calculation_is_not_passed():
    """
    没有 calculation 步骤时，
    不能声称所有计算步骤均已验证通过。
    """
    report = DeterministicVerificationReport(
        results=[
            StepVerificationResult(
                step_id=1,
                verification_type="logic",
                status="skipped",
                message="等待 Verification Agent 检查",
            )
        ]
    )

    assert report.has_calculation_steps is False
    assert report.all_calculation_steps_passed is False

def test_verification_report_detects_failed_calculation():
    """
    failed 计算步骤应被识别为结构化答案阻塞问题。
    """
    report = DeterministicVerificationReport(
        results=[
            StepVerificationResult(
                step_id=1,
                verification_type="calculation",
                status="failed",
                message="计算结果不一致",
                claimed_expression="2*x",
                computed_expression="3*x**2",
            )
        ]
    )

    assert report.has_calculation_steps is True
    assert report.all_calculation_steps_passed is False
    assert report.has_blocking_calculation_issue is True


def test_verification_report_detects_calculation_error():
    """
    error 计算步骤同样应阻止当前结构化答案直接展示。
    """
    report = DeterministicVerificationReport(
        results=[
            StepVerificationResult(
                step_id=1,
                verification_type="calculation",
                status="error",
                message="确定性数学验证执行失败",
                claimed_expression="2*x",
            )
        ]
    )

    assert report.has_blocking_calculation_issue is True


def test_verification_report_passed_calculation_is_not_blocking():
    """
    全部计算步骤通过时不应产生阻塞状态。
    """
    report = DeterministicVerificationReport(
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

    assert report.all_calculation_steps_passed is True
    assert report.has_blocking_calculation_issue is False

def test_approved_verification_report_has_no_issues():
    """
    approved 报告应允许空 issues。
    """
    report = SolutionVerificationReport(
        decision="approved",
        issues=[],
        summary="当前结构化解答可以继续使用。",
    )

    assert report.decision == "approved"
    assert report.issues == []


def test_revision_required_report_requires_issue():
    """
    revision_required 必须指出至少一个具体问题。
    """
    with pytest.raises(
        ValidationError,
        match="至少包含一个 issue",
    ):
        SolutionVerificationReport(
            decision="revision_required",
            issues=[],
            summary="需要修正。",
        )


def test_approved_report_rejects_unresolved_issue():
    """
    approved 状态不能同时存在未解决问题。
    """
    with pytest.raises(
        ValidationError,
        match="不能包含 unresolved issues",
    ):
        SolutionVerificationReport(
            decision="approved",
            issues=[
                VerificationIssue(
                    step_id=1,
                    issue_type="logic",
                    message="存在逻辑跳跃",
                    suggestion="补充中间推导",
                )
            ],
            summary="测试报告",
        )


def test_revision_required_accepts_structured_issue():
    """
    revision_required 应保留具体问题和修正建议。
    """
    report = SolutionVerificationReport(
        decision="revision_required",
        issues=[
            VerificationIssue(
                step_id=2,
                issue_type="formula",
                message="公式使用条件说明不完整",
                suggestion="补充公式适用条件",
            )
        ],
        summary="第二步需要修正。",
    )

    assert report.decision == "revision_required"
    assert report.issues[0].step_id == 2

def test_non_calculation_step_accepts_null_math_fields():
    """
    非 calculation 步骤的数学执行参数
    可以显式使用 None。
    """
    step = SolutionStep(
        step_id=1,
        description="根据牛顿第二定律列出物理关系",
        expression_before=None,
        expression_after=None,
        justification="牛顿第二定律 F = m*a",
        verification_type="formula",
        operation=None,
        variable=None,
        right_expression=None,
        lower_bound=None,
        upper_bound=None,
        limit_point=None,
    )

    assert step.variable is None
    assert step.right_expression is None
    assert step.operation is None

def test_simplify_calculation_step_accepts_null_variable():
    """
    simplify 不依赖特定变量时，
    calculation 步骤应允许 variable=None。
    """
    step = SolutionStep(
        step_id=1,
        description="计算平均速度对应的数值表达式",
        expression_before="120/2",
        expression_after="60",
        justification="执行确定性数值计算",
        verification_type="calculation",
        operation="simplify",
        variable=None,
    )

    assert step.operation == "simplify"
    assert step.variable is None

    # 非 solve calculation 步骤仍统一使用
    # right_expression="0"。
    assert step.right_expression == "0"


def test_simplify_calculation_step_normalizes_empty_variable_to_none():
    """
    LLM 显式返回空字符串时，
    simplify.variable 应规范化为 None。
    """
    step = SolutionStep(
        step_id=1,
        description="化简表达式",
        expression_before="2*x + 3*x",
        expression_after="5*x",
        justification="合并同类项",
        verification_type="calculation",
        operation="simplify",
        variable="",
    )

    assert step.variable is None


def test_variable_required_operation_rejects_missing_variable():
    """
    求导等依赖数学变量的 operation
    仍然必须提供 variable。
    """
    with pytest.raises(
        ValidationError,
        match="differentiate 计算步骤必须提供 variable",
    ):
        SolutionStep(
            step_id=1,
            description="计算导数",
            expression_before="x**3",
            expression_after="3*x**2",
            justification="幂函数求导公式",
            verification_type="calculation",
            operation="differentiate",
            variable=None,
        )
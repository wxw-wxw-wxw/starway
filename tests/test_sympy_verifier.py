"""
安全 SymPy 计算步骤验证器测试。
"""

import pytest

from agent.schemas import CalculationTask
from agent.verifiers.sympy_step_verifier import (
    CalculationStepVerificationError,
    SympyCalculationStepVerifier,
)


async def test_verifier_accepts_equivalent_derivative():
    """
    表达式顺序不同但数学等价时应通过验证。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="differentiate",
            expression="x^3 + 2*x",
            variable="x",
        ),
        claimed_expression="2 + 3*x**2",
    )

    assert outcome.matched is True
    assert outcome.computed_expression == (
        "3*x**2 + 2"
    )


async def test_verifier_rejects_wrong_derivative():
    """
    错误导数应返回 matched=False。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="differentiate",
            expression="x^3 + 2*x",
            variable="x",
        ),
        claimed_expression="2*x + 2",
    )

    assert outcome.matched is False


async def test_verifier_accepts_integral_constant():
    """
    不定积分结果允许与工具结果相差常数。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="integrate",
            expression="2*x*cos(x^2)",
            variable="x",
        ),
        claimed_expression="sin(x**2) + C",
    )

    assert outcome.matched is True
    assert outcome.computed_expression == (
        "sin(x**2)"
    )


async def test_verifier_checks_definite_integral():
    """
    定积分应使用上下限重新执行并比较结果。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="definite_integral",
            expression="x",
            variable="x",
            lower_bound="0",
            upper_bound="2",
        ),
        claimed_expression="2",
    )

    assert outcome.matched is True
    assert outcome.computed_expression == "2"


async def test_verifier_checks_limit():
    """
    极限步骤应使用 limit_point 重新执行。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="limit",
            expression="sin(x)/x",
            variable="x",
            limit_point="0",
        ),
        claimed_expression="1",
    )

    assert outcome.matched is True


async def test_verifier_accepts_reordered_solutions():
    """
    方程解的顺序不应影响验证结果。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="solve",
            expression="x^2 - 5*x + 6",
            right_expression="0",
            variable="x",
        ),
        claimed_expression="[3, 2]",
    )

    assert outcome.matched is True
    assert outcome.computed_expression == "[2, 3]"


async def test_verifier_rejects_incomplete_solution_set():
    """
    缺少方程解时应返回 matched=False。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="solve",
            expression="x^2 - 5*x + 6",
            right_expression="0",
            variable="x",
        ),
        claimed_expression="[2]",
    )

    assert outcome.matched is False


async def test_verifier_rejects_unsafe_claimed_expression():
    """
    声称结果也必须经过安全 AST 解析器。
    """
    verifier = SympyCalculationStepVerifier()

    with pytest.raises(Exception):
        await verifier.verify(
            task=CalculationTask(
                operation="differentiate",
                expression="x^2",
                variable="x",
            ),
            claimed_expression="x.__class__",
        )


async def test_verifier_raises_when_calculation_fails():
    """
    数学任务执行失败时不能返回 matched=True。
    """
    verifier = SympyCalculationStepVerifier()

    with pytest.raises(
        CalculationStepVerificationError,
        match="数学任务执行失败",
    ):
        await verifier.verify(
            task=CalculationTask(
                operation="simplify",
                expression="x.__class__",
            ),
            claimed_expression="x",
        )

async def test_verifier_accepts_equivalent_equation_after_transposition():
    """
    一元方程移项后解集不变，
    应被识别为等价方程变形。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="2*x + 3 = 7",
            variable="x",
        ),
        claimed_expression="2*x = 4",
    )

    assert outcome.matched is True

async def test_verifier_accepts_equivalent_equation_after_division():
    """
    方程两边同时除以非零系数后，
    解集不变，应通过验证。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="2*x = 4",
            variable="x",
        ),
        claimed_expression="x = 2",
    )

    assert outcome.matched is True

async def test_verifier_rejects_non_equivalent_equation():
    """
    方程变形导致解集发生变化时，
    应返回 matched=False。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="2*x = 4",
            variable="x",
        ),
        claimed_expression="x = 3",
    )

    assert outcome.matched is False

async def test_verifier_rejects_equation_to_expression_transition():
    """
    方程步骤不能直接变成普通表达式，
    避免结构化数学语义发生变化。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="2*x = 4",
            variable="x",
        ),
        claimed_expression="x - 2",
    )

    assert outcome.matched is False

async def test_verifier_infers_variable_for_equivalent_equation():
    """
    simplify 方程步骤没有显式 variable 时，
    Verifier 应从一元方程中确定性推断变量。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="2*x + 3 = 7",
            variable=None,
        ),
        claimed_expression="2*x = 4",
    )

    assert outcome.matched is True

async def test_verifier_infers_variable_and_rejects_wrong_equation():
    """
    variable 推断不能放松方程等价性判断；
    错误方程仍应返回 matched=False。
    """
    verifier = SympyCalculationStepVerifier()

    outcome = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="2*x + 3 = 7",
            variable=None,
        ),
        claimed_expression="2*x = 5",
    )

    assert outcome.matched is False

async def test_verifier_rejects_ambiguous_equation_variable():
    """
    方程包含多个自由变量且没有显式 variable 时，
    Verifier 不得自行猜测求解变量。
    """
    verifier = SympyCalculationStepVerifier()

    with pytest.raises(
        CalculationStepVerificationError,
        match="无法唯一确定方程验证变量",
    ):
        await verifier.verify(
            task=CalculationTask(
                operation="simplify",
                expression="x + y = 3",
                variable=None,
            ),
            claimed_expression="x = 3 - y",
        )
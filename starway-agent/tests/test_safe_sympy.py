"""
安全 SymPy 执行器测试。

测试覆盖：
- 化简；
- 求导；
- 积分；
- 极限；
- 方程求解；
- 恶意 Python 表达式拒绝。
"""

import pytest

from agent.schemas import CalculationTask
from agent.tools.safe_sympy import (
    SafeSympyExpressionParser,
    UnsafeMathExpressionError,
    execute_calculation_task,
)


def test_simplify_expression():
    """
    等价多项式相减后应化简为 0。
    """
    task = CalculationTask(
        operation="simplify",
        expression=(
            "(x + 1)^2 - "
            "(x^2 + 2*x + 1)"
        ),
    )

    result = execute_calculation_task(task)

    assert result.success is True
    assert result.exact_result == "0"


def test_differentiate_expression():
    """
    x³+2x 的导数应为 3x²+2。
    """
    task = CalculationTask(
        operation="differentiate",
        expression="x^3 + 2*x",
        variable="x",
    )

    result = execute_calculation_task(task)

    assert result.success is True
    assert result.exact_result == "3*x**2 + 2"


def test_integrate_expression():
    """
    2x cos(x²) 的不定积分应为 sin(x²)。

    SymPy 不会自动附加积分常数，
    最终教学回答阶段再补充 +C。
    """
    task = CalculationTask(
        operation="integrate",
        expression="2*x*cos(x^2)",
        variable="x",
    )

    result = execute_calculation_task(task)

    assert result.success is True
    assert result.exact_result == "sin(x**2)"


def test_limit_expression():
    """
    sin(x)/x 在 x→0 时的极限应为 1。
    """
    task = CalculationTask(
        operation="limit",
        expression="sin(x)/x",
        variable="x",
        limit_point="0",
    )

    result = execute_calculation_task(task)

    assert result.success is True
    assert result.exact_result == "1"


def test_solve_equation():
    """
    方程 x²-5x+6=0 的解应为 2 和 3。
    """
    task = CalculationTask(
        operation="solve",
        expression="x^2 - 5*x + 6",
        right_expression="0",
        variable="x",
    )

    result = execute_calculation_task(task)

    assert result.success is True
    assert result.exact_result == "[2, 3]"


@pytest.mark.parametrize(
    "unsafe_expression",
    [
        "__import__('os')",
        "x.__class__",
        "open('secret.txt')",
        "[x for x in range(10)]",
        "globals()",
    ],
)
def test_parser_rejects_unsafe_python_syntax(
    unsafe_expression: str,
):
    """
    表达式解析器必须拒绝任意 Python 调用和属性访问。
    """
    parser = SafeSympyExpressionParser()

    with pytest.raises(
        UnsafeMathExpressionError,
    ):
        parser.parse(unsafe_expression)


def test_executor_returns_failure_for_unsafe_expression():
    """
    工具层遇到非法表达式时，应返回失败结果而不是让异常逃逸。
    """
    task = CalculationTask(
        operation="simplify",
        expression="x.__class__",
    )

    result = execute_calculation_task(task)

    assert result.success is False
    assert result.exact_result is None
    assert result.error is not None

def test_simplify_numeric_expression_without_variable():
    """
    纯数值 simplify 不需要数学变量。

    该测试覆盖真实 Eval 中 120/2
    且 variable=None 的场景。
    """
    task = CalculationTask(
        operation="simplify",
        expression="120/2",
    )

    result = execute_calculation_task(task)

    assert result.success is True
    assert result.exact_result == "60"
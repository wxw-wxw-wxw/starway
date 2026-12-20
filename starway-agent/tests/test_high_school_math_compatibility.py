"""高中常见表达式的本地兼容性矩阵，不调用模型或真实依赖。

分别检查执行器的精确输出、验证器能否核对数学结果，以及自然数学写法的
明确拒绝。该矩阵不使用 xfail/skip 隐藏能力缺口。
积分、极限及反三角函数作为现有工具能力的补充回归，不表示高中必修范围。
"""

from dataclasses import dataclass
from typing import Any

import pytest
from sympy import (
    Abs, E, Rational, cos, diff, exp, log, pi, sign, sin, sqrt, sstr,
    symbols, tan,
)

from agent.schemas import CalculationTask
from agent.tools.safe_sympy import (
    SafeSympyExpressionParser,
    UnsafeMathExpressionError,
    execute_calculation_task,
)
from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier


x, a, b, n, d, q = symbols("x a b n d q", real=True)


@dataclass(frozen=True)
class MathCase:
    name: str
    task: dict[str, Any]
    expected: Any
    claim: str
    verification_incomplete: bool = False


def example(
    name: str,
    expression: str,
    expected: Any,
    claim: str,
    *,
    operation: str = "simplify",
    verification_incomplete: bool = False,
    **fields: str,
) -> MathCase:
    if operation != "simplify":
        fields.setdefault("variable", "x")
    return MathCase(
        name,
        {"operation": operation, "expression": expression, **fields},
        expected,
        claim,
        verification_incomplete,
    )


# 预期值由可信的测试代码直接构造，不用字符串 eval/sympify 充当参照解析器。
CASES = (
    example("exact_fraction", "1/3+1/6", Rational(1, 2), "1/2"),
    example("decimal", "0.5+0.25", Rational(3, 4), "3/4"),
    example("scientific_notation", "1e-3*1000", Rational(1), "1"),
    example("negative_power", "2**(-3)", Rational(1, 8), "1/8"),
    example("power_precedence", "-2**2", -4, "-4"),
    example("parenthesized_negative", "(-2)**2", 4, "4"),
    example("integer_caret_alias", "(x+1)^2-(x^2+2*x+1)", 0, "0"),
    example("polynomial_identity", "(x-1)*(x+1)-x**2", -1, "-1"),
    example("rational_expression", "(x**2-1)/(x-1)", x + 1, "x+1", verification_incomplete=True),
    example("radical_numeric", "sqrt(72)", 6 * sqrt(2), "6*sqrt(2)"),
    example("radical_product", "sqrt(2)*sqrt(8)", 4, "4"),
    example("root_of_real_square", "sqrt(x**2)", Abs(x), "Abs(x)"),
    example("absolute_value", "Abs(-3)+Abs(-x)", Abs(x) + 3, "Abs(x)+3"),
    example("natural_constant", "log(E)", 1, "1"),
    example("natural_exponential", "exp(0)+exp(log(2))", 3, "3"),
    example("log_change_base", "log(8)/log(2)", 3, "3"),
    example("common_log", "log(100)/log(10)", 2, "2"),
    example("log_of_real_exponential", "log(exp(x))", x, "x"),
    example("trig_pythagorean", "sin(x)**2+cos(x)**2", 1, "1"),
    example("trig_double_angle", "sin(2*x)-2*sin(x)*cos(x)", 0, "0"),
    example("trig_special_angles", "sin(pi/6)+cos(pi/3)", 1, "1"),
    example("trig_tangent_angle", "tan(pi/4)", 1, "1"),
    example("inverse_trig_constants", "asin(1)+acos(0)+atan(1)", 5*pi/4, "5*pi/4"),
    example("arithmetic_sequence", "a+(n-1)*d", a + d*(n-1), "a+(n-1)*d"),
    example("geometric_sequence_rewritten", "a*exp((n-1)*log(2))", 2**(n-1)*a, "a*exp((n-1)*log(2))"),
    example("geometric_sum_concrete_n", "a*(1-q**5)/(1-q)", a*(q**5-1)/(q-1), "a*(1-q**5)/(1-q)", verification_incomplete=True),
    example("derivative_parameter_polynomial", "a*x**2+b*x+1", 2*a*x+b, "2*a*x+b", operation="differentiate"),
    example("derivative_original_exam", "(x-1)*exp(x)-a*x**2+b", -2*a*x+(x-1)*exp(x)+exp(x), "x*exp(x)-2*a*x", operation="differentiate"),
    example("derivative_exponential", "exp(2*x)", 2*exp(2*x), "2*exp(2*x)", operation="differentiate"),
    example("derivative_general_exponential", "exp(x*log(2))", exp(x*log(2))*log(2), "exp(x*log(2))*log(2)", operation="differentiate"),
    example("derivative_natural_log", "log(x)", 1/x, "1/x", operation="differentiate"),
    example("derivative_base_two_log", "log(x)/log(2)", 1/(x*log(2)), "1/(x*log(2))", operation="differentiate"),
    example("derivative_sine", "sin(x)", cos(x), "cos(x)", operation="differentiate"),
    example("derivative_cosine", "cos(x)", -sin(x), "-sin(x)", operation="differentiate"),
    # 求导值可计算，但 tan 的带极点定义域不能由当前有限范围契约完整表达。
    example("derivative_tangent", "tan(x)", tan(x)**2+1, "1/cos(x)**2", operation="differentiate", verification_incomplete=True),
    example("derivative_reciprocal", "1/x", -1/x**2, "-1/x**2", operation="differentiate"),
    example("derivative_square_root", "sqrt(x)", 1/(2*sqrt(x)), "1/(2*sqrt(x))", operation="differentiate", requested_domain="positive"),
    example("derivative_three_halves", "x*sqrt(x)", 3*sqrt(x)/2, "3*sqrt(x)/2", operation="differentiate", requested_domain="positive"),
    example("derivative_absolute_value", "Abs(x)", sign(x), "sign(x)", operation="differentiate", requested_domain="nonzero"),
    example("integral_polynomial", "3*x**2+2", x**3+2*x, "x**3+2*x+C", operation="integrate"),
    example("integral_exponential", "exp(x)", exp(x), "exp(x)+C", operation="integrate"),
    example("integral_sine", "sin(x)", -cos(x), "-cos(x)+C", operation="integrate"),
    example("integral_square_root", "sqrt(x)", 2*x**Rational(3,2)/3, "2*x*sqrt(x)/3+C", operation="integrate"),
    example("integral_reciprocal", "1/x", log(x), "log(Abs(x))+C", operation="integrate", requested_domain="nonzero"),
    example("definite_integral_polynomial", "x**2", Rational(8,3), "8/3", operation="definite_integral", lower_bound="0", upper_bound="2"),
    example("definite_integral_radical", "sqrt(x)", Rational(16,3), "16/3", operation="definite_integral", lower_bound="0", upper_bound="4"),
    example("definite_integral_trig", "sin(x)", 2, "2", operation="definite_integral", lower_bound="0", upper_bound="pi"),
    example("limit_sine", "sin(x)/x", 1, "1", operation="limit", limit_point="0"),
    example("limit_exponential", "(exp(x)-1)/x", 1, "1", operation="limit", limit_point="0"),
    example("limit_rational_infinity", "(2*x**2+1)/(x**2+3)", 2, "2", operation="limit", limit_point="oo"),
    example("solve_quadratic", "x**2-5*x+6", [2,3], "[3,2]", operation="solve"),
    example("solve_irrational_roots", "x**2-2", [-sqrt(2),sqrt(2)], "[sqrt(2),-sqrt(2)]", operation="solve"),
    example("solve_shifted_right_hand_side", "2*x+1", [3], "[3]", operation="solve", right_expression="7"),
    example("solve_logarithmic", "log(x)", [E], "[E]", operation="solve", right_expression="1"),
    example("solve_exponential", "exp(x)", [log(2)], "[log(2)]", operation="solve", right_expression="2"),
    example("solve_absolute_value", "Abs(x)", [-2,2], "[-2,2]", operation="solve", right_expression="2"),
    example("solve_no_real_root", "x**2+1", [], "[]", operation="solve"),
)


@pytest.mark.parametrize("case", CASES, ids=lambda case: case.name)
def test_executor_exact_result(case: MathCase):
    result = execute_calculation_task(CalculationTask(**case.task))
    assert result.success is True, result.error
    assert result.exact_result == sstr(case.expected)


@pytest.mark.parametrize("case", CASES, ids=lambda case: case.name)
async def test_exact_result_can_be_verified(case: MathCase):
    outcome = await SympyCalculationStepVerifier().verify(
        task=CalculationTask(**case.task), claimed_expression=case.claim,
    )
    if case.verification_incomplete:
        assert outcome.succeeded is False
        assert outcome.matched is None
    else:
        assert outcome.matched is True


# 不接受的自然写法明确拒绝；不据此声称数学结论错误。
# 后续文档可推荐等价规范写法，但本测试绝不替生产工具自动重写或重试。
UNSUPPORTED = (
    ("natural_e_power", "e^x"),
    ("capital_E_power", "E**x"),
    ("general_exponential", "2**x"),
    ("fractional_power", "x**(1/2)"),
    ("cube_root_power", "x**(1/3)"),
    ("negative_fractional_power", "x**(-1/2)"),
    ("natural_log_alias", "ln(x)"),
    ("common_log_alias", "lg(x)"),
    ("base_ten_log_alias", "log10(x)"),
    ("two_argument_log", "log(x,2)"),
    ("lowercase_absolute_value", "abs(x)"),
    ("absolute_value_bars", "|x|"),
    ("inverse_sine_alias", "arcsin(x)"),
    ("cotangent", "cot(x)"),
    ("cube_root_function", "cbrt(x)"),
    ("implicit_numeric_multiplication", "2x+1"),
    ("implicit_parenthesis_multiplication", "2(x+1)"),
    ("implicit_trig_multiplication", "2sin(x)"),
    ("latex_fraction", r"\frac{1}{x}"),
    ("unicode_multiplication", "2×x"),
    ("unicode_division", "x÷2"),
    ("unicode_square", "x²"),
    ("unicode_root", "√(x)"),
    ("equation_in_expression_field", "x**2=1"),
    ("inequality", "x>0"),
    ("factorial_function", "factorial(5)"),
    ("combination_function", "binomial(5,2)"),
    ("factorial_notation", "5!"),
    ("piecewise_function", "Piecewise((x,x>0),(-x,True))"),
    ("attribute_access", "x.__class__"),
    ("subscript", "x[0]"),
    ("dynamic_import", "__import__('os')"),
    ("integer_power_limit", "x**21"),
    ("percent_notation", "20%"),
    ("trig_degree_symbol", "sin(30°)"),
    ("vector_tuple", "(1,2)+(3,4)"),
    ("complex_constructor", "complex(1,2)"),
)


@pytest.mark.parametrize("name,expression", UNSUPPORTED, ids=[c[0] for c in UNSUPPORTED])
def test_unsupported_notation_is_explicitly_rejected(name: str, expression: str):
    with pytest.raises(UnsafeMathExpressionError):
        SafeSympyExpressionParser().parse(expression)
    result = execute_calculation_task(
        CalculationTask(operation="simplify", expression=expression),
    )
    assert result.success is False
    assert result.exact_result is None


@pytest.mark.parametrize(
    "expression,expected_symbol",
    [("e", "e"), ("xy", "xy"), ("pii", "pii"), ("PI", "PI"), ("I", "I")],
)
def test_symbol_names_are_not_silent_aliases(expression: str, expected_symbol: str):
    value = SafeSympyExpressionParser().parse(expression)
    assert value.is_Symbol is True
    assert value.name == expected_symbol


async def test_computed_but_wrong_derivative_is_not_an_execution_failure():
    outcome = await SympyCalculationStepVerifier().verify(
        task=CalculationTask(
            operation="differentiate", expression="(x-1)*exp(x)-a*x**2+b", variable="x",
        ),
        claimed_expression="exp(x)-2*a*x",
    )
    assert outcome.matched is False


async def test_decimal_identity_is_exact_in_school_arithmetic():
    outcome = await SympyCalculationStepVerifier().verify(
        task=CalculationTask(operation="simplify", expression="0.1+0.2-0.3"),
        claimed_expression="0",
    )
    assert outcome.matched is True


def test_division_by_zero_is_not_reported_as_regular_success():
    result = execute_calculation_task(
        CalculationTask(operation="simplify", expression="1/0"),
    )
    assert result.success is False, f"exact_result={result.exact_result}"


def test_log_absolute_value_reference_on_nonzero_real_points():
    """独立的可信参照：不把 x=0（本来就无定义）强行纳入原函数断言。"""
    derivative = diff(log(Abs(x)), x)
    for point in (-3, -1, 1, 2):
        assert derivative.subs(x, point) == Rational(1, point)


def test_periodic_solve_list_is_not_a_complete_real_solution_set():
    """记录能力边界：当前 solve 列表不可用于声称三角方程全部实根。"""
    result = execute_calculation_task(
        CalculationTask(operation="solve", expression="sin(x)", variable="x"),
    )
    assert result.success is True
    assert result.exact_result == "[0, pi]"
    # 2*pi 也是解但不在这个有限输出里；这是边界观察，不是完备性通过。
    assert sin(2*pi) == 0


def test_identity_equation_and_no_solution_currently_share_empty_list():
    """记录能力边界：[] 不能一概翻译为无解。"""
    identity = execute_calculation_task(
        CalculationTask(operation="solve", expression="x", right_expression="x", variable="x"),
    )
    impossible = execute_calculation_task(
        CalculationTask(operation="solve", expression="x**2+1", variable="x"),
    )
    assert identity.success is True and impossible.success is True
    assert identity.exact_result == impossible.exact_result == "[]"

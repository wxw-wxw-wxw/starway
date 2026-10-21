"""内部 SymPy 结果只在本次核查中传递，不经展示文本反序列化。"""

from dataclasses import FrozenInstanceError

import pytest
from sympy import Integer, Pow, Rational, S, exp, log, sqrt, symbols

from agent.schemas import CalculationTask
import agent.tools.safe_sympy as safe_sympy
import agent.verifiers.sympy_step_verifier as verifier_module
from agent.tools.safe_sympy import (
    InternalCalculationResult,
    SafeSympyExpressionParser,
    UnsafeMathExpressionError,
    execute_calculation_task,
    execute_calculation_task_internal,
)
from agent.tools.calculation_domain import infer_internal_expression_domain
from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier


def _verify(task: CalculationTask, claimed: str):
    return SympyCalculationStepVerifier._verify_sync(task, claimed)


def test_hs_math_1_claim_is_verified_without_reparsing_internal_projection():
    outcome = _verify(
        CalculationTask(operation="simplify", expression="a*exp((n-1)*log(2))"),
        "a*exp((n-1)*log(2))",
    )
    assert outcome.succeeded is True and outcome.matched is True
    assert outcome.computed_expression == "2**(n - 1)*a"


def test_polynomial_control_remains_accepted():
    outcome = _verify(
        CalculationTask(operation="simplify", expression="x**2+2*x+1"),
        "(x+1)**2",
    )
    assert outcome.succeeded is True and outcome.matched is True


def test_symbolic_power_is_internal_but_public_projection_stays_serializable():
    task = CalculationTask(
        operation="simplify", expression="a*exp((n-1)*log(2))"
    )
    execution = execute_calculation_task_internal(task)

    assert isinstance(execution, InternalCalculationResult)
    assert execution.public_result.exact_result == "2**(n - 1)*a"
    assert execution.value == execution.parser.get_symbol("a") * 2 ** (
        execution.parser.get_symbol("n") - 1
    )
    with pytest.raises((FrozenInstanceError, AttributeError)):
        execution.value = None  # type: ignore[misc]
    assert execution.public_result.model_dump(mode="json")["exact_result"] == "2**(n - 1)*a"
    assert "InternalCalculationResult" not in repr(execution.public_result)


@pytest.mark.parametrize(
    ("task", "claim", "expected"),
    [
        (
            CalculationTask(operation="simplify", expression="a*exp((n-1)*log(2))"),
            "a*exp((n-1)*log(2))",
            True,
        ),
        (
            CalculationTask(operation="simplify", expression="a*exp((n-1)*log(2))"),
            "a*exp((n-1)*log(2))+1",
            False,
        ),
        (
            CalculationTask(operation="differentiate", expression="exp(x*log(2))", variable="x"),
            "log(2)*exp(x*log(2))",
            True,
        ),
        (
            CalculationTask(operation="differentiate", expression="exp(x*log(2))", variable="x"),
            "log(2)*exp(x*log(2))+1",
            False,
        ),
        (
            CalculationTask(operation="integrate", expression="sqrt(x)", variable="x"),
            "2*x*sqrt(x)/3+C",
            True,
        ),
        (
            CalculationTask(operation="solve", expression="x**3", right_expression="2", variable="x"),
            "[exp(log(2)/3)]",
            True,
        ),
        (
            CalculationTask(operation="solve", expression="x**3", right_expression="2", variable="x"),
            "[1]",
            False,
        ),
    ],
)
def test_verifier_compares_internal_values_to_strict_external_claims(task, claim, expected):
    outcome = _verify(task, claim)
    assert outcome.succeeded is True
    assert outcome.matched is expected


def test_external_symbolic_power_claim_is_still_rejected():
    task = CalculationTask(operation="simplify", expression="a*exp((n-1)*log(2))")
    with pytest.raises(UnsafeMathExpressionError):
        _verify(task, "a*2**(n-1)")
    for expression in ("E**x", "2**x", "x**0.5", "unknown(x)", "x.__class__"):
        with pytest.raises(UnsafeMathExpressionError):
            SafeSympyExpressionParser().parse(expression)


def test_original_domain_exclusion_still_blocks_a_full_real_claim():
    valid_on_original_scope = _verify(
        CalculationTask(operation="simplify", expression="x/x"), "1"
    )
    outside_original_scope = _verify(
        CalculationTask(
            operation="simplify", expression="x/x", requested_domain="real"
        ),
        "1",
    )
    assert valid_on_original_scope.succeeded is True
    assert valid_on_original_scope.matched is True
    assert valid_on_original_scope.applicability_domain == "nonzero"
    assert outside_original_scope.succeeded is False
    assert outside_original_scope.matched is None


def test_internal_output_is_never_reparsed_and_one_task_executes_once(monkeypatch):
    parsed_sources: list[str] = []
    original_parse_ast = SafeSympyExpressionParser._parse_ast

    def recording_parse_ast(self, text):
        parsed_sources.append(text)
        return original_parse_ast(self, text)

    monkeypatch.setattr(SafeSympyExpressionParser, "_parse_ast", recording_parse_ast)
    calls = 0
    original_execute = verifier_module.execute_calculation_task_internal

    def counting_execute(*args, **kwargs):
        nonlocal calls
        calls += 1
        return original_execute(*args, **kwargs)

    monkeypatch.setattr(verifier_module, "execute_calculation_task_internal", counting_execute)
    task = CalculationTask(operation="simplify", expression="a*exp((n-1)*log(2))")
    result = _verify(task, "a*exp((n-1)*log(2))")

    assert result.matched is True
    assert calls == 1
    assert task.expression in parsed_sources
    assert "a*exp((n-1)*log(2))" in parsed_sources
    assert all("2**(n - 1)*a" != source for source in parsed_sources)


def test_equation_step_keeps_two_real_solves_and_request_local_symbols(monkeypatch):
    calls = 0
    original_execute = verifier_module.execute_calculation_task_internal

    def counting_execute(*args, **kwargs):
        nonlocal calls
        calls += 1
        return original_execute(*args, **kwargs)

    monkeypatch.setattr(verifier_module, "execute_calculation_task_internal", counting_execute)
    task = CalculationTask(operation="simplify", expression="x**3=2")
    outcome = _verify(task, "x**3=2")
    assert outcome.matched is True
    assert calls == 2

    first = execute_calculation_task_internal(
        CalculationTask(operation="simplify", expression="a*exp((n-1)*log(2))")
    )
    second = execute_calculation_task_internal(
        CalculationTask(operation="simplify", expression="b*exp((m-1)*log(3))")
    )
    assert first.value.free_symbols == {first.parser.get_symbol("a"), first.parser.get_symbol("n")}
    assert second.value.free_symbols == {second.parser.get_symbol("b"), second.parser.get_symbol("m")}
    assert first.parser is not second.parser


def test_internal_result_complexity_and_solution_count_are_bounded(monkeypatch):
    monkeypatch.setattr(safe_sympy, "MAX_INTERNAL_RESULT_NODES", 1)
    limited_expression = execute_calculation_task(
        CalculationTask(operation="simplify", expression="x+1")
    )
    assert limited_expression.success is False
    assert limited_expression.error == "内部计算结果复杂度超过限制"

    monkeypatch.setattr(safe_sympy, "MAX_INTERNAL_RESULT_NODES", 500)
    monkeypatch.setattr(safe_sympy, "MAX_INTERNAL_SOLUTION_COUNT", 1)
    limited_solutions = execute_calculation_task(
        CalculationTask(operation="solve", expression="x**2-1", variable="x")
    )
    assert limited_solutions.success is False
    assert limited_solutions.error == "解的数量超过内部结果限制"


def test_internal_fractional_power_scope_does_not_expand_external_grammar():
    task = CalculationTask(operation="integrate", expression="sqrt(x)", variable="x")
    execution = execute_calculation_task_internal(task)
    assert execution.public_result.success
    assert execution.applicability_domain == "nonnegative"
    assert execution.value == Rational(2, 3) * execution.parser.get_symbol("x") ** Rational(3, 2)

    unknown_base_task = CalculationTask(operation="simplify", expression="sqrt(x)")
    unknown_base = execute_calculation_task_internal(unknown_base_task)
    assert unknown_base.public_result.success
    assert unknown_base.applicability_domain == "nonnegative"


def test_internal_power_domains_are_conservative_for_symbolic_and_negative_powers():
    x, a, b = symbols("x a b", real=True)

    assert infer_internal_expression_domain(Pow(x, a, evaluate=False), x) is None
    assert infer_internal_expression_domain(Pow(Integer(-2), x, evaluate=False), x) is None
    assert infer_internal_expression_domain(Pow(x, Rational(-1, 2)), x) == "positive"
    assert infer_internal_expression_domain(Pow(x, Rational(-3, 2)), x) == "positive"
    assert infer_internal_expression_domain(Pow(x, -1), x) == "nonzero"
    assert infer_internal_expression_domain(Pow(x, Rational(3, 2)), x) == "nonnegative"
    assert infer_internal_expression_domain(Pow(Integer(2), x, evaluate=False), x) == "real"
    assert infer_internal_expression_domain(Pow(a + b, -1, evaluate=False), None) is None


_x, _a, _b = symbols("x a b", real=True)


@pytest.mark.parametrize(
    ("expression", "variable", "expected"),
    [
        pytest.param(Pow(_x, Rational(1, 3), evaluate=False), _x, "nonnegative", id="cube_power"),
        pytest.param(Pow(_x, Rational(2, 3), evaluate=False), _x, "nonnegative", id="two_thirds_power"),
        pytest.param(Pow(_x, Rational(-1, 3), evaluate=False), _x, "positive", id="inverse_cube_power"),
        pytest.param(Pow(_x, Rational(-2, 3), evaluate=False), _x, "positive", id="inverse_two_thirds_power"),
        pytest.param(Pow(-_x, Rational(1, 3), evaluate=False), _x, "nonpositive", id="negated_variable_base"),
        pytest.param(Pow(-_x, Rational(-1, 3), evaluate=False), _x, "negative", id="inverse_negated_variable_base"),
        pytest.param(Pow(_x, Rational(1, 5), evaluate=False), _x, "nonnegative", id="fifth_power"),
        pytest.param(Pow(_x - 1, Rational(1, 3), evaluate=False), _x, None, id="unrepresented_shifted_base"),
        pytest.param(Pow(Integer(-8), Rational(1, 3), evaluate=False), None, None, id="negative_constant"),
        pytest.param(Pow(Integer(-8), Rational(1, 3), evaluate=False), _x, None, id="negative_constant_with_variable"),
        pytest.param(Pow(Integer(-8), Rational(2, 3), evaluate=False), None, None, id="negative_constant_two_thirds"),
        pytest.param(Pow(Integer(-8), Rational(-1, 3), evaluate=False), None, None, id="negative_constant_inverse"),
        pytest.param(Pow(Integer(8), Rational(1, 3), evaluate=False), None, "real", id="positive_constant"),
        pytest.param(Pow(Integer(0), Rational(1, 3), evaluate=False), None, "real", id="zero_positive_power"),
        pytest.param(Pow(Integer(-8), Integer(2), evaluate=False), None, "real", id="negative_constant_integer_power"),
        pytest.param(S.Infinity, None, "real", id="infinite_limit_control"),
        pytest.param(Pow(_a + _b, Rational(1, 3), evaluate=False), None, None, id="multivariate_unknown_base"),
        pytest.param(Pow(_a + _b, Rational(-1, 3), evaluate=False), None, None, id="multivariate_inverse_unknown_base"),
        pytest.param(Pow(_a**2 + _b**2 + 1, Rational(1, 3), evaluate=False), None, "real", id="multivariate_positive_base"),
        pytest.param(Pow(_a**2 + _b**2, Rational(1, 3), evaluate=False), None, "real", id="multivariate_nonnegative_base"),
        pytest.param(Pow(_a**2 + _b**2, Rational(-1, 3), evaluate=False), None, None, id="multivariate_unrepresented_zero"),
        pytest.param(Pow(_a**2 + _b**2 + 1, Rational(-1, 3), evaluate=False), None, "real", id="multivariate_positive_inverse_base"),
        pytest.param(_x + S.ImaginaryUnit, _x, None, id="nonreal_constant_in_univariate_tree"),
        pytest.param(_a + _b + S.ImaginaryUnit, None, None, id="nonreal_constant_in_multivariate_tree"),
        pytest.param(2 * _a + _b, None, "real", id="multivariate_polynomial_control"),
    ],
)
def test_principal_power_domains_do_not_use_real_root_semantics(expression, variable, expected):
    assert infer_internal_expression_domain(expression, variable) == expected


@pytest.mark.parametrize(
    ("source", "scope", "primitive", "derivative"),
    [
        ("exp(log(x)/3)", "positive", "3*x*exp(log(x)/3)/4", "exp(log(x)/3)/(3*x)"),
        ("exp(log(-x)/3)", "negative", "3*x*exp(log(-x)/3)/4", "exp(log(-x)/3)/(3*x)"),
    ],
)
@pytest.mark.parametrize("operation", ["integrate", "differentiate"])
def test_legal_exp_inputs_keep_principal_power_scope_in_actual_verification(
    source, scope, primitive, derivative, operation
):
    claim = primitive if operation == "integrate" else derivative
    task = CalculationTask(
        operation=operation, expression=source, variable="x", requested_domain=scope
    )
    good = _verify(task, claim)
    bad = _verify(task, f"2*({claim})")
    assert good.succeeded is True and good.matched is True
    assert good.verified_domain == scope
    assert bad.succeeded is True and bad.matched is False


def test_rational_projection_size_is_rejected_before_string_formatting(monkeypatch):
    # Each integer is below the per-component bit limit, but together the
    # exact fraction is over the public projection limit.
    numerator = 10**4095
    denominator = numerator + 1
    too_large = Rational(numerator, denominator)
    assert safe_sympy._internal_result_node_count(too_large) > safe_sympy.MAX_INTERNAL_RESULT_NODES

    ordinary_fraction = Rational(2, 3)
    below_limit = Rational(10**3999, 10**3999 + 1)
    assert safe_sympy._internal_result_node_count(ordinary_fraction) == 1
    assert safe_sympy._internal_result_node_count(below_limit) <= safe_sympy.MAX_INTERNAL_RESULT_NODES

    formatting_calls = 0
    original_sstr = safe_sympy.sstr

    def tracking_sstr(value):
        nonlocal formatting_calls
        formatting_calls += 1
        return original_sstr(value)

    monkeypatch.setattr(safe_sympy, "sstr", tracking_sstr)
    # This short expression evaluates to an oversized exact Rational.
    execution = execute_calculation_task_internal(
        CalculationTask(
            operation="simplify",
            expression="((1e100+1)**20)**2*(1e100+1)**2/(((1e100+3)**20)**2*(1e100+3)**2)",
        )
    )
    assert execution.public_result.success is False
    assert execution.public_result.error == "内部计算结果复杂度超过限制"
    assert formatting_calls == 0


def test_public_executor_keeps_existing_result_shape_for_failure_and_success(monkeypatch):
    calls = 0
    original_execute = safe_sympy.execute_calculation_task_internal

    def counting_execute(*args, **kwargs):
        nonlocal calls
        calls += 1
        return original_execute(*args, **kwargs)

    monkeypatch.setattr(safe_sympy, "execute_calculation_task_internal", counting_execute)
    success = execute_calculation_task(
        CalculationTask(operation="simplify", expression="sqrt(4)")
    )
    assert calls == 1
    failure = execute_calculation_task(
        CalculationTask(operation="simplify", expression="2**x")
    )
    assert success.model_dump().keys() == {
        "operation", "success", "input_text", "exact_result", "latex_result",
        "applicability_domain", "error",
    }
    assert success.success is True and success.exact_result == "2"
    assert calls == 2
    assert failure.success is False and failure.exact_result is None

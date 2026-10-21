"""本卡数学契约、范围证据与安全执行的离线承重测试。"""

from __future__ import annotations

import ast
import importlib
import json
from pathlib import Path

import pytest
from sympy import Rational

from agent.calculation_contract import MATH_TOOL_CONTRACT
from agent.dual_path.checker_prompt import build_checker_json_requirement
from agent.dual_path.simple_workflow import simple_generation_adapter
from agent.dual_path.simple_workflow_prompt import build_simple_workflow_json_requirement
from agent.dual_path.agent_loop import solver_decision_adapter
from agent.dual_path.agent_loop_prompt import build_agent_loop_json_requirement
from agent.dual_path.tool_types import CalculateArguments
from agent.schemas import CalculationTask
from agent.tools.safe_sympy import (
    MAX_NUMERIC_LITERAL_DIGITS,
    MAX_SCIENTIFIC_EXPONENT_ABS,
    SafeSympyExpressionParser,
    UnsafeMathExpressionError,
    execute_calculation_task,
)
from agent.verifiers.sympy_step_verifier import SympyCalculationStepVerifier


def _canonical(adapter: object) -> str:
    return json.dumps(
        adapter.json_schema(), sort_keys=True, ensure_ascii=False, separators=(",", ":")
    )  # type: ignore[attr-defined]


def test_shared_contract_is_embedded_in_all_three_actual_json_requirements() -> None:
    requirements = (
        build_agent_loop_json_requirement(
            schema_json=_canonical(solver_decision_adapter), mode="auto"
        ),
        build_checker_json_requirement(schema_json=_canonical(__import__(
            "agent.dual_path.types", fromlist=["checker_decision_adapter"]
        ).checker_decision_adapter)),
        build_simple_workflow_json_requirement(
            schema_json=_canonical(simple_generation_adapter), mode="concise"
        ),
    )
    for text in requirements:
        assert MATH_TOOL_CONTRACT in text
        assert "E**x" in text and "exp(x)" in text
        assert "未能验证" in text


def test_shared_contract_module_imports_only_standard_library() -> None:
    module = importlib.import_module("agent.calculation_contract")
    tree = ast.parse(Path(module.__file__).read_text(encoding="utf-8"))
    imports = {
        node.module or ""
        for node in ast.walk(tree)
        if isinstance(node, ast.ImportFrom)
    } | {
        alias.name
        for node in ast.walk(tree)
        if isinstance(node, ast.Import)
        for alias in node.names
    }
    assert imports <= {"__future__"}


def test_calculate_schema_carries_only_closed_domain_values() -> None:
    valid = CalculateArguments.model_validate(
        {
            "tasks": [
                {
                    "operation": "differentiate",
                    "expression": "Abs(x)",
                    "variable": "x",
                    "requested_domain": "nonzero",
                    "claimed_expression": "sign(x)",
                }
            ]
        }
    )
    assert valid.tasks[0].requested_domain == "nonzero"
    with pytest.raises(ValueError):
        CalculateArguments.model_validate(
            {
                "tasks": [
                    {
                        "operation": "differentiate",
                        "expression": "Abs(x)",
                        "variable": "x",
                        "requested_domain": "x > 0",
                        "claimed_expression": "sign(x)",
                    }
                ]
            }
        )


@pytest.mark.parametrize(
    ("expression", "expected"),
    [
        ("0.1+0.2-0.3", Rational(0)),
        (".25", Rational(1, 4)),
        ("1e-3", Rational(1, 1000)),
        ("0.123456789012345678901234567890123456789", Rational(123456789012345678901234567890123456789, 10**39)),
        ("2.0", Rational(2)),
    ],
)
def test_decimal_tokens_are_exact(expression: str, expected: Rational) -> None:
    assert SafeSympyExpressionParser().parse(expression) == expected


def test_numeric_token_limits_are_checked_before_sympy_construction() -> None:
    parser = SafeSympyExpressionParser()
    assert parser.parse("9" * MAX_NUMERIC_LITERAL_DIGITS).is_Integer
    with pytest.raises(UnsafeMathExpressionError, match="数字字面量超过长度限制"):
        parser.parse("9" * (MAX_NUMERIC_LITERAL_DIGITS + 1))
    assert parser.parse(f"1e{MAX_SCIENTIFIC_EXPONENT_ABS}").is_Integer
    with pytest.raises(UnsafeMathExpressionError, match="科学计数指数超过限制"):
        parser.parse(f"1e{MAX_SCIENTIFIC_EXPONENT_ABS + 1}")
    # 超大指数在转换为 Python 整数/有理数之前拒绝。
    with pytest.raises(UnsafeMathExpressionError):
        parser.parse("1e999999999999999999999999999999999999")


@pytest.mark.parametrize("expression", ["1/0", "0/0", "0**(-1)"])
def test_undefined_arithmetic_is_a_failed_calculation(expression: str) -> None:
    result = execute_calculation_task(
        CalculationTask(operation="simplify", expression=expression)
    )
    assert result.success is False
    assert result.exact_result is None
    assert result.error is not None


def test_unknown_symbolic_denominator_remains_supported() -> None:
    result = execute_calculation_task(
        CalculationTask(operation="simplify", expression="1/(a*x+1)")
    )
    assert result.success is True


def test_infinite_limit_is_allowed_but_divergent_integral_is_not_finite_success() -> None:
    limit_result = execute_calculation_task(
        CalculationTask(
            operation="limit", expression="exp(x)", variable="x", limit_point="oo"
        )
    )
    assert limit_result.success is True
    assert limit_result.exact_result == "oo"
    divergent = execute_calculation_task(
        CalculationTask(
            operation="definite_integral",
            expression="1/x",
            variable="x",
            lower_bound="-1",
            upper_bound="1",
        )
    )
    assert divergent.success is False


def test_abs_derivative_is_verified_only_away_from_nondifferentiable_zero() -> None:
    verifier = SympyCalculationStepVerifier()
    for domain in ("positive", "negative", "nonzero"):
        outcome = verifier._verify_sync(
            CalculationTask(
                operation="differentiate",
                expression="Abs(x)",
                variable="x",
                requested_domain=domain,
            ),
            "sign(x)",
        )
        assert outcome.succeeded is True and outcome.matched is True
        assert outcome.applicability_domain == "nonzero"
        assert outcome.verified_domain == domain
    whole_real = verifier._verify_sync(
        CalculationTask(
            operation="differentiate", expression="Abs(x)", variable="x"
        ),
        "sign(x)",
    )
    assert whole_real.succeeded is False and whole_real.matched is None
    wrong_negative_branch = verifier._verify_sync(
        CalculationTask(
            operation="differentiate",
            expression="Abs(x)",
            variable="x",
            requested_domain="negative",
        ),
        "1",
    )
    assert wrong_negative_branch.succeeded is True
    assert wrong_negative_branch.matched is False


def test_abs_of_square_is_differentiable_at_zero() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="differentiate", expression="Abs(x**2)", variable="x"
        ),
        "2*x",
    )
    assert outcome.succeeded is True and outcome.matched is True
    assert outcome.applicability_domain == "real"


@pytest.mark.parametrize("expression", ["sqrt(x**2)", "sqrt((-x)**2)"])
def test_abs_alias_derivative_preserves_its_nondifferentiable_zero(expression: str) -> None:
    verifier = SympyCalculationStepVerifier()
    whole_real = verifier._verify_sync(
        CalculationTask(
            operation="differentiate", expression=expression,
            variable="x", requested_domain="real",
        ),
        "sign(x)",
    )
    assert whole_real.succeeded is False and whole_real.matched is None
    for domain, claim in (("nonzero", "sign(x)"), ("positive", "1"), ("negative", "-1")):
        scoped = verifier._verify_sync(
            CalculationTask(
                operation="differentiate", expression=expression,
                variable="x", requested_domain=domain,
            ),
            claim,
        )
        assert scoped.succeeded is True and scoped.matched is True
        assert scoped.applicability_domain == "nonzero"
        assert scoped.verified_domain == domain


def test_abs_alias_keeps_original_cancellation_exclusion() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="differentiate", expression="(x/x)*sqrt(x**2)",
            variable="x", requested_domain="real",
        ),
        "sign(x)",
    )
    assert outcome.succeeded is False and outcome.matched is None


@pytest.mark.parametrize(
    "expression,claim",
    [("Abs(2*x)", "2*sign(x)"), ("Abs(x+1)", "sign(x+1)")],
)
def test_composite_abs_does_not_claim_real_differentiability(
    expression: str, claim: str
) -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        task=CalculationTask(
            operation="differentiate",
            expression=expression,
            variable="x",
            requested_domain="real",
        ),
        claimed_expression=claim,
    )
    assert outcome.succeeded is False and outcome.matched is None


@pytest.mark.parametrize("expression", ["tan(x)", "asin(x)"])
def test_unrepresented_function_domain_is_not_assumed_real(
    expression: str,
) -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        task=CalculationTask(operation="simplify", expression=expression, variable="x"),
        claimed_expression=expression,
    )
    assert outcome.succeeded is False and outcome.matched is None


def test_multivariable_interval_function_is_not_assumed_real() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(operation="simplify", expression="tan(x)+tan(y)"),
        "tan(x)+tan(y)",
    )
    assert outcome.succeeded is False and outcome.matched is None
    calculation = execute_calculation_task(
        CalculationTask(operation="simplify", expression="tan(x)+tan(y)")
    )
    assert calculation.success is True
    assert calculation.applicability_domain is None


def test_claim_original_domain_is_part_of_derivative_coverage() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        task=CalculationTask(
            operation="differentiate",
            expression="x",
            variable="x",
            requested_domain="real",
        ),
        claimed_expression="x/x",
    )
    assert outcome.succeeded is False and outcome.matched is None


@pytest.mark.parametrize(
    "expression,claim,operation",
    [
        ("Abs(x)", "1", "differentiate"),
        ("sqrt(x**2)", "x", "simplify"),
    ],
)
def test_equivalence_uses_requested_sign_domain(
    expression: str, claim: str, operation: str
) -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        task=CalculationTask(
            operation=operation,
            expression=expression,
            variable="x",
            requested_domain="positive",
        ),
        claimed_expression=claim,
    )
    assert outcome.succeeded is True and outcome.matched is True


def test_solve_filters_global_roots_to_requested_domain() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        task=CalculationTask(
            operation="solve",
            expression="x**2-1",
            variable="x",
            requested_domain="positive",
        ),
        claimed_expression="[1]",
    )
    assert outcome.succeeded is True and outcome.matched is True


@pytest.mark.parametrize(
    "expression,domain,claim",
    [
        ("x**2+1", "positive", "[-123]"),
        ("x**2-1", "positive", "[1,-123]"),
        ("x**2-1", "positive", "[-1,1]"),
        ("x**2-1", "negative", "[-1,123]"),
        ("x**2-1", "nonzero", "[-1,0,1]"),
        ("x**2+1", "real", "[sqrt(-1)]"),
    ],
)
def test_solve_rejects_invalid_claim_members_without_dropping_them(
    expression: str, domain: str, claim: str
) -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="solve", expression=expression,
            variable="x", requested_domain=domain,
        ),
        claim,
    )
    assert outcome.succeeded is True and outcome.matched is False


@pytest.mark.parametrize(
    "expression,domain,claim",
    [
        ("x**2+1", "positive", "[]"),
        ("x**2-1", "negative", "[-1]"),
        ("x**2-1", "nonzero", "[1,-1]"),
        # 默认自然范围是 nonnegative/nonpositive，零点仍是合法解。
        ("sqrt(x)", None, "[0]"),
        ("sqrt(-x)", None, "[0]"),
    ],
)
def test_solve_accepts_correct_scoped_solutions_including_domain_endpoints(
    expression: str, domain: str | None, claim: str
) -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="solve", expression=expression,
            variable="x", requested_domain=domain,
        ),
        claim,
    )
    assert outcome.succeeded is True and outcome.matched is True


def test_solve_unknown_claim_scope_remains_unverified() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="solve", expression="x**2-1",
            variable="x", requested_domain="positive",
        ),
        "[a]",
    )
    assert outcome.succeeded is False and outcome.matched is None


@pytest.mark.parametrize("before,after", [("x=1", "x**2=1"), ("x**2=1", "x=1")])
def test_equation_steps_compare_both_calculated_sets_on_the_requested_domain(
    before: str, after: str
) -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="simplify", expression=before,
            variable="x", requested_domain="positive",
        ),
        after,
    )
    assert outcome.succeeded is True and outcome.matched is True


def test_equation_step_that_changes_real_roots_is_still_rejected() -> None:
    outcome = SympyCalculationStepVerifier._verify_sync(
        CalculationTask(
            operation="simplify", expression="x=1",
            variable="x", requested_domain="real",
        ),
        "x**2=1",
    )
    assert outcome.succeeded is True and outcome.matched is False


async def test_reciprocal_antiderivative_is_checked_on_each_real_component() -> None:
    verifier = SympyCalculationStepVerifier()
    for domain in ("positive", "negative", "nonzero"):
        outcome = await verifier.verify(
            task=CalculationTask(
                operation="integrate",
                expression="1/x",
                variable="x",
                requested_domain=domain,
            ),
            claimed_expression="log(Abs(x))+C",
        )
        assert outcome.succeeded is True and outcome.matched is True
        if domain == "positive":
            assert outcome.computed_expression == "log(x)"
        else:
            assert outcome.computed_expression == "1/x"
        assert outcome.applicability_domain == "nonzero"
        assert outcome.verified_domain == domain
    negative_log_x = await verifier.verify(
        task=CalculationTask(
            operation="integrate",
            expression="1/x",
            variable="x",
            requested_domain="negative",
        ),
        claimed_expression="log(x)+C",
    )
    assert negative_log_x.succeeded is False and negative_log_x.matched is None
    wrong = await verifier.verify(
        task=CalculationTask(
            operation="integrate",
            expression="1/x",
            variable="x",
            requested_domain="nonzero",
        ),
        claimed_expression="log(Abs(x))+x+C",
    )
    assert wrong.succeeded is True and wrong.matched is False


async def test_cancelled_domain_and_original_exclusion_are_not_silently_lost() -> None:
    verifier = SympyCalculationStepVerifier()
    cancelled = await verifier.verify(
        task=CalculationTask(operation="simplify", expression="x/x"),
        claimed_expression="1",
    )
    assert cancelled.succeeded is True and cancelled.matched is True
    assert cancelled.applicability_domain == "nonzero"
    changed_scope = await verifier.verify(
        task=CalculationTask(
            operation="simplify",
            expression="x/x",
            requested_domain="real",
        ),
        claimed_expression="1",
    )
    assert changed_scope.succeeded is False and changed_scope.matched is None

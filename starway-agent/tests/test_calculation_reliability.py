"""Real local arithmetic and verifier regressions; no models or external services."""
import pytest
import ast
from pathlib import Path

from agent.calculation_contract import CALCULATION_FAILURE_MESSAGES
from agent.dual_path.tool_adapters import CalculationBatchAdapter, prepare_calculation
from agent.dual_path.tool_types import CalculateArguments
from agent.schemas import CalculationTask
from agent.verifiers.base import CalculationVerificationOutcome
from agent.verifiers.sympy_step_verifier import CalculationStepVerificationError, SympyCalculationStepVerifier


SCOPES=(None, "real", "positive", "negative", "nonzero")


def test_shared_failure_vocabulary_has_no_io_dependencies():
    source=Path(__file__).resolve().parents[1]/"agent/calculation_contract.py"
    tree=ast.parse(source.read_text(encoding="utf-8"))
    assert not any(isinstance(node,(ast.Import,ast.ImportFrom)) for node in ast.walk(tree))


@pytest.mark.parametrize("scope", SCOPES)
@pytest.mark.parametrize("claim,matched", [("4", True), ("2", False)])
def test_numeric_claim_does_not_need_an_invented_variable(scope, claim, matched):
    result=SympyCalculationStepVerifier._verify_sync(
        CalculationTask(operation="simplify", expression="2*2", requested_domain=scope),
        claim,
    )
    assert result.succeeded is True
    assert result.matched is matched
    assert result.applicability_domain=="real"
    assert result.verified_domain==(scope or "real")


@pytest.mark.parametrize("expression,claim", [("0.1+0.2", "0.3"), ("sqrt(4)", "2"), ("pi-pi", "0")])
def test_numeric_exact_arithmetic_with_real_scope(expression, claim):
    result=SympyCalculationStepVerifier._verify_sync(
        CalculationTask(operation="simplify", expression=expression, requested_domain="real"),
        claim,
    )
    assert result.succeeded is True and result.matched is True


@pytest.mark.parametrize("claim,matched", [("2*x", True), ("4", False)])
def test_derivative_function_is_not_silently_replaced_by_its_point_value(claim, matched):
    result=SympyCalculationStepVerifier._verify_sync(
        CalculationTask(operation="differentiate", expression="x**2", variable="x", requested_domain="real"),
        claim,
    )
    assert result.succeeded is True and result.matched is matched


@pytest.mark.parametrize("expression,claim", [("1/(x-2)", "1/(x-2)"), ("1/x", "1/x"), ("sqrt(-1)", "sqrt(-1)")])
def test_unknown_or_excluded_scope_is_not_made_real_to_hide_failure(expression, claim):
    result=SympyCalculationStepVerifier._verify_sync(
        CalculationTask(operation="simplify", expression=expression, requested_domain="real"),
        claim,
    )
    assert result.succeeded is False and result.matched is None


@pytest.mark.asyncio
async def test_derivative_then_point_value_passes_through_real_batch_adapter():
    arguments=CalculateArguments.model_validate({"tasks":[
        {"operation":"differentiate","expression":"x**2","variable":"x", "requested_domain":"real","claimed_expression":"2*x"},
        {"operation":"simplify","expression":"2*2","requested_domain":"real","claimed_expression":"4"},
    ]})
    outcome=await CalculationBatchAdapter(SympyCalculationStepVerifier()).run(arguments,before_item=lambda:10.0)
    prepared=prepare_calculation(outcome,evidence_id="ev-numeric-scope-000001")
    assert prepared.status=="ok" and prepared.code is None
    assert outcome.failed_count==0
    assert [item.matched for item in outcome.items]==[True, True]
    assert all(item["verified_domain"]=="real" for item in prepared.payload["items"])


@pytest.mark.parametrize("expression,claim", [("x/x", "1"), ("4", "4*x/x")])
def test_cancelled_symbols_do_not_erase_original_domain(expression, claim):
    result=SympyCalculationStepVerifier._verify_sync(
        CalculationTask(operation="simplify",expression=expression,requested_domain="real"),claim,
    )
    assert result.succeeded is False and result.matched is None


@pytest.mark.asyncio
@pytest.mark.parametrize("expression,claim,reason", [
    ("4", "x.__class__", "input_rejected"),
    ("1/x", "1/x", "scope_unproven"),
    ("a+b", "a+b", "variable_ambiguous"),
    ("1/0", "4", "execution_failed"),
])
async def test_real_failures_receive_fixed_actionable_feedback(expression, claim, reason):
    arguments=CalculateArguments.model_validate({"tasks":[{
        "operation":"simplify","expression":expression,"claimed_expression":claim,"requested_domain":"real",
    }]})
    outcome=await CalculationBatchAdapter(SympyCalculationStepVerifier()).run(arguments,before_item=lambda:10.0)
    prepared=prepare_calculation(outcome,evidence_id="ev-numeric-failure-000001")
    assert outcome.failed_count==1 and outcome.items[0].failure_code==reason
    assert prepared.status=="error" and prepared.code=="tool_execution_failed"
    assert f"原因分类：{reason}" in prepared.excerpt
    assert CALCULATION_FAILURE_MESSAGES[reason] in prepared.excerpt
    # Keep the evidence shape accepted by the checker's exact binding guard.
    assert "failure_code" not in prepared.payload["items"][0]
    assert prepared.payload["items"][0]["matched"] is None


@pytest.mark.asyncio
@pytest.mark.parametrize("bad_code", ["PRIVATE-CANARY-CODE", ["scope_unproven"], None])
async def test_unknown_failure_code_or_exception_body_cannot_leak_into_feedback(bad_code):
    class Fake:
        async def verify(self, **kwargs):
            if bad_code is None:
                raise CalculationStepVerificationError("PRIVATE-CANARY-EXCEPTION")
            return CalculationVerificationOutcome(
                matched=None,computed_expression=None,succeeded=False,failure_code=bad_code,
            )

    arguments=CalculateArguments.model_validate({"tasks":[{
        "operation":"simplify","expression":"2*2","claimed_expression":"4",
    }]})
    outcome=await CalculationBatchAdapter(Fake()).run(arguments,before_item=lambda:10.0)
    prepared=prepare_calculation(outcome,evidence_id="ev-numeric-failure-000002")
    assert "原因分类：verification_incomplete" in prepared.excerpt
    assert "PRIVATE-CANARY" not in prepared.excerpt
    assert prepared.status=="error" and prepared.payload["failed_items"]==1

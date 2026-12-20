"""Real checker -> metered client -> SDK boundary; no real model or IO."""
import json

import pytest

from agent.dual_path.model_client import ModelCallRecord, ModelClientError, _try_validate
from agent.dual_path.types import checker_decision_adapter
from agent.dual_path.checker_prompt import (
    CHECKER_SYSTEM_PROMPT, build_checker_json_requirement,
)
from services.answer_diagnostics import AnswerDiagnostics
from tests.test_answer_diagnostics import Sink, decode
from tests.test_dual_path_checker import (
    _harness, _candidate, _checker, _pending_snapshot, _response, _scripted, _timeout_error,
)


def submission(decision="approved"):
    result = {"decision": decision, "strength": "semantic", "issues": [], "clarification": None}
    if decision == "revision_required":
        result["issues"] = [{"category": "logic", "description": "真实推导缺少必要依据。", "evidence_ids": []}]
    if decision == "clarification_required":
        result["clarification"] = {"question": "请补充定义域。", "missing_information": ["定义域"]}
    return {"kind": "submit_verification", "verification": result}


def broken(case):
    value = submission()
    verification = value["verification"]
    if case == "invalid_json":
        return '{"PRIVATE_OUTPUT_SENTINEL":', "approved"
    if case == "missing_field":
        del verification["strength"]
    elif case == "invalid_enum":
        verification["strength"] = "PRIVATE_OUTPUT_SENTINEL"
    elif case == "unexpected_field":
        verification["PRIVATE_FIELD_SENTINEL"] = "PRIVATE_OUTPUT_SENTINEL"
    elif case == "checker_approved_has_issues":
        verification["issues"] = submission("revision_required")["verification"]["issues"]
    elif case == "checker_approved_has_clarification":
        verification["clarification"] = submission("clarification_required")["verification"]["clarification"]
    elif case == "checker_not_checked":
        verification["strength"] = "not_checked"
    elif case == "checker_revision_missing_issues":
        verification["decision"] = "revision_required"
    elif case == "checker_revision_has_clarification":
        value = submission("revision_required")
        value["verification"]["clarification"] = submission("clarification_required")["verification"]["clarification"]
    elif case == "checker_clarification_missing":
        verification["decision"] = "clarification_required"
    elif case == "checker_clarification_has_issues":
        value = submission("clarification_required")
        value["verification"]["issues"] = submission("revision_required")["verification"]["issues"]
    else:
        raise AssertionError(case)
    decision = value["verification"]["decision"]
    if case == "checker_approved_has_issues":
        decision = "revision_required"
    elif case == "checker_approved_has_clarification":
        decision = "clarification_required"
    return json.dumps(value, ensure_ascii=False), decision


CASES = (
    "invalid_json", "missing_field", "invalid_enum", "unexpected_field",
    "checker_approved_has_issues", "checker_approved_has_clarification", "checker_not_checked",
    "checker_revision_missing_issues", "checker_revision_has_clarification",
    "checker_clarification_missing", "checker_clarification_has_issues",
)


@pytest.mark.asyncio
@pytest.mark.parametrize("case", CASES)
async def test_checker_repairs_with_specific_feedback_but_keeps_independent_decision(case):
    invalid, decision = broken(case)
    original_candidate = _candidate(checks=())

    async def sdk(requests, kwargs):
        if len(requests) == 1:
            joined = "\n".join(message["content"] for message in kwargs["messages"])
            assert "【结论字段组合" in joined
            assert '"kind":"submit_verification"' in joined
            return _response(invalid)
        assert len(requests) == 2
        repair = kwargs["messages"][-1]["content"]
        assert case in repair
        assert "禁止为满足结构" in repair
        return _response(json.dumps(submission(decision), ensure_ascii=False))

    harness = _harness(handlers=sdk)
    snapshot = _pending_snapshot(harness, candidate=original_candidate)
    result = await _checker(harness, snapshot).check()
    assert result.kind == decision
    assert result.candidate_id == snapshot.candidate_id
    assert snapshot.candidate == original_candidate
    assert result.call_records[0].validation_errors == (case,)
    assert result.call_records[1].validation_errors == ()
    assert [record.attempt_kind for record in result.call_records] == ["original", "format_repair"]
    assert harness.budget.snapshot().model_requests_started == 2
    assert harness.budget.snapshot().verification_turns_started == 1
    assert harness.budget.snapshot().charged_tokens == 30


@pytest.mark.asyncio
async def test_twice_invalid_fails_closed_with_per_attempt_redacted_diagnostics(monkeypatch):
    invalid, _ = broken("checker_revision_missing_issues")
    harness = _harness(handlers=_scripted(_response(invalid), _response(invalid)))
    with pytest.raises(ModelClientError) as info:
        await _checker(harness, _pending_snapshot(harness, candidate=_candidate(checks=()))).check()
    error = info.value
    assert error.code == "model_output_invalid"
    assert len(harness.sdks["checker"].requests) == 2
    assert [record.validation_errors for record in error.records] == [("checker_revision_missing_issues",)] * 2
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(harness.run_id, harness.run_id, dual_path=True)
    diagnostics.dual_path_failure(error)
    row = decode(sink)[0]
    assert [a["validation_errors"] for a in row["attempts"]] == [["checker_revision_missing_issues"]] * 2
    assert row["attempt_records_count"] == 2
    assert "真实推导" not in json.dumps(row, ensure_ascii=False)


@pytest.mark.asyncio
async def test_technical_retry_plus_format_repair_still_uses_three_request_cap():
    invalid, _ = broken("checker_clarification_missing")
    harness = _harness(handlers=_scripted(
        _timeout_error(), _response(invalid), _response(json.dumps(submission("clarification_required"))),
    ))
    result = await _checker(harness, _pending_snapshot(harness, candidate=_candidate(checks=()))).check()
    assert result.kind == "clarification_required"
    assert [r.attempt_kind for r in result.call_records] == ["original", "technical_retry", "format_repair"]
    assert len(harness.sdks["checker"].requests) == 3
    assert result.call_records[1].validation_errors == ("checker_clarification_missing",)


def test_prompt_examples_pass_the_real_contract_and_all_combinations_stay_strict():
    requirement = build_checker_json_requirement(schema_json=json.dumps(checker_decision_adapter.json_schema()))
    examples = [json.loads(line) for line in requirement.splitlines() if line.startswith('{"kind":')]
    assert len(examples) == 3
    for example in examples:
        checker_decision_adapter.validate_python(example)
    for case in CASES:
        invalid, _ = broken(case)
        ok, _, reasons = _try_validate(checker_decision_adapter.validate_json, invalid)
        assert not ok and case in reasons
    assert "不能为格式合规而批准" in CHECKER_SYSTEM_PROMPT


def test_unknown_fields_values_and_exception_text_never_enter_validation_codes():
    for case in ("invalid_json", "invalid_enum", "unexpected_field"):
        invalid, _ = broken(case)
        ok, _, reasons = _try_validate(checker_decision_adapter.validate_json, invalid)
        assert not ok
        assert "PRIVATE_" not in repr(reasons)
    def broken_validator(_text):
        raise RuntimeError("PRIVATE_EXCEPTION_SENTINEL")
    assert _try_validate(broken_validator, "anything") == (False, None, ("validator_error",))


def test_validation_reason_projection_rejects_untrusted_extra_data():
    from dataclasses import replace
    record = ModelCallRecord(role="checker",model="offline",mode="chat",attempt_kind="original",
        outcome="completed",finish_label="stop",charge=None,usage_diagnostics=(),duration_seconds=0.1,failure_code=None)
    for invalid in [("PRIVATE_OUTPUT_SENTINEL",), ("invalid_json",)*9, ["invalid_json"], ({"raw":"PRIVATE_OUTPUT_SENTINEL"},)]:
        projected = AnswerDiagnostics._safe_attempt(replace(record,validation_errors=invalid))
        assert "validation_errors" not in projected
        assert projected["invalid_fields"] == ["validation_errors"]
        assert "PRIVATE_" not in json.dumps(projected)


def test_readable_validation_reasons_are_closed_and_do_not_echo_unknown_values():
    from core.diagnostic_display import _VALIDATION_ERRORS, render_event
    from agent.dual_path.model_client import STRUCTURED_VALIDATION_ERROR_MESSAGES
    from tests.test_diagnostic_display import failure_event
    assert set(_VALIDATION_ERRORS) == set(STRUCTURED_VALIDATION_ERROR_MESSAGES)
    event = failure_event()
    event["failure_code"] = "model_output_invalid"
    event["attempts"][0]["validation_errors"] = ["checker_revision_missing_issues", "PRIVATE_REASON_SENTINEL", {}]
    text = render_event(event)
    assert "退回却没有具体问题" in text
    assert "PRIVATE_REASON_SENTINEL" not in text

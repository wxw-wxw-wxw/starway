import json
import io
import logging
import importlib.util
from pathlib import Path
import contextlib
import sys
from types import SimpleNamespace
from uuid import UUID

from services.answer_diagnostics import AnswerDiagnostics, MAX_EVENTS_PER_REQUEST


class Sink:
    def __init__(self):
        self.messages = []

    def info(self, message):
        self.messages.append(message)


def test_simple_domain_failures_are_typed_redacted_and_not_model_attempts(monkeypatch):
    from agent.dual_path.simple_workflow import SimpleWorkflowError
    for code in ('evidence_reference_invalid', 'upgrade_path_unavailable', 'calculation_tool_failed', 'private-code', ['bad']):
        sink = Sink()
        monkeypatch.setattr('services.answer_diagnostics._LOG', sink)
        diagnostic = AnswerDiagnostics('10000000-0000-4000-8000-000000000001',
                                       '20000000-0000-4000-8000-000000000002')
        diagnostic.dual_path_failure(SimpleWorkflowError('PRIVATE_DOMAIN_PAYLOAD_SENTINEL', code=code))
        [row] = decode(sink)
        known = isinstance(code, str) and code in {'evidence_reference_invalid', 'upgrade_path_unavailable', 'calculation_tool_failed'}
        assert row['failure_kind'] == ('domain_error' if known else 'other_error')
        assert row['failure_code'] == (code if known else 'unclassified')
        assert row['attempt_records_available'] is False
        assert row['attempt_records_count'] is None and row['attempts'] == []
        assert 'PRIVATE_DOMAIN_PAYLOAD_SENTINEL' not in json.dumps(row)


def decode(sink):
    return [json.loads(message) for message in sink.messages]


def test_diagnostics_use_uuid_identity_and_closed_stage_fields(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(
        "10000000-0000-4000-8000-000000000001",
        UUID("20000000-0000-4000-8000-000000000002"),
    )

    diagnostics.record_stage(
        "semantic_verification", "succeeded", attempt=2,
        decision="approved", checks_total=3, checks_skipped=1, blocked=False,
    )

    [record] = decode(sink)
    assert record["request_id"] == "10000000-0000-4000-8000-000000000001"
    assert record["run_id"] == "20000000-0000-4000-8000-000000000002"
    assert record["seq"] == 1
    assert record["elapsed_ms"] >= 0
    assert record["stage"] == "semantic_verification"
    assert record["blocked"] is False
    assert "body" not in record


def test_invalid_identity_is_replaced_and_sensitive_values_never_enter(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics("problem text secret", "not-a-uuid-secret")
    diagnostics.outlet_selected("legacy_free_text", ("render_failed", "problem text secret"))

    [record] = decode(sink)
    assert record["request_id"] == "invalid"
    assert record["run_id"] is None
    assert record["fallback_reasons"] == ["render_failed"]
    assert "problem text secret" not in sink.messages[0]


def test_sensitive_sentinel_is_absent_from_console_and_jsonl(tmp_path):
    from services.answer_diagnostics import (
        AnswerDiagnostics,
        _SafeRotatingFileHandler,
        _SafeStreamHandler,
    )

    marker = "SYNTHETIC_PRIVATE_PROMPT_SENTINEL"
    console = io.StringIO()
    logger = logging.Logger("answer-diagnostic-sentinel-test")
    stream_handler = _SafeStreamHandler(console)
    stream_handler.setFormatter(logging.Formatter("answer_diagnostic %(message)s"))
    file_path = tmp_path / "answer_diagnostic.jsonl"
    file_handler = _SafeRotatingFileHandler(
        file_path, maxBytes=1024, backupCount=7, encoding="utf-8"
    )
    file_handler.setFormatter(logging.Formatter("%(message)s"))
    logger.addHandler(stream_handler)
    logger.addHandler(file_handler)
    try:
        diagnostics = AnswerDiagnostics(
            "10000000-0000-4000-8000-000000000001", None
        )
        diagnostics._logger = logger
        diagnostics.dual_path_result_prepared(SimpleNamespace(
            execution_path="agent", result_kind="answer",
            check_strength="semantic", termination_reason="answer_released",
            upgraded_from_simple=False, solver_turns_started=1,
            model_requests_started=1, tool_calls_started=0,
            verification_turns_started=1, revision_count=0,
            charged_tokens=12, usage_estimated=False,
            answer=marker, prompt=marker,
        ))
        file_handler.flush()

        for channel in (console.getvalue(), file_path.read_text(encoding="utf-8")):
            assert marker not in channel
            assert "dual_path_result_prepared" in channel
            assert "10000000-0000-4000-8000-000000000001" in channel
    finally:
        logger.removeHandler(stream_handler)
        logger.removeHandler(file_handler)
        stream_handler.close()
        file_handler.close()
        file_path.chmod(0o666)


def test_generation_end_is_once_and_closed_status_is_explicit(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.outlet_selected("legacy_structured")
    diagnostics.generation_end("closed")
    diagnostics.generation_end("finished")

    records = decode(sink)
    assert records[0]["event"] == "outlet_selected"
    record = records[-1]
    assert record["event"] == "generation_end"
    assert record["status"] == "closed"


def test_dual_path_projection_preserves_known_zero_and_false(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.dual_path_result_prepared(SimpleNamespace(
        execution_path="simple_workflow", result_kind="answer",
        check_strength="deterministic", termination_reason="answer_released",
        upgraded_from_simple=False, solver_turns_started=0,
        model_requests_started=0, tool_calls_started=0,
        verification_turns_started=0, revision_count=0,
        charged_tokens=0, usage_estimated=False, body="secret answer",
    ))

    [record] = decode(sink)
    assert record["execution_path"] == "simple_workflow"
    assert record["upgraded_from_simple"] is False
    assert record["charged_tokens"] == 0
    assert record["usage_estimated"] is False
    assert "secret answer" not in sink.messages[0]


def test_structure_check_strength_is_preserved_from_formal_contract(monkeypatch):
    from contracts.agent_runtime import AgentRuntimeMainResultOutput
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    result = AgentRuntimeMainResultOutput(
        run_id="20000000-0000-4000-8000-000000000002",
        result_kind="answer", answer_mode="concise", execution_path="simple_workflow",
        upgraded_from_simple=False, check_strength="structure", termination_reason="answer_released",
        body="safe synthetic", protocol_version="1.5",
    )
    diagnostics.dual_path_result_prepared(result)
    assert decode(sink)[0]["check_strength"] == "structure"


def test_invalid_scalar_facts_are_replaced_by_fixed_diagnostic(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    marker = "SYNTHETIC_PRIVATE_VALUE_SENTINEL"
    diagnostics.outlet_selected("legacy_structured")
    diagnostics.record_stage("deterministic_verification", "succeeded", attempt=True, checks_total=marker, blocked=marker)
    [record] = decode(sink)[1:]
    assert record["attempt"] == 1
    assert record["checks_total"] is None
    assert record["blocked"] is None
    assert set(record["invalid_fields"]) == {"attempt", "checks_total", "blocked"}
    assert marker not in sink.messages[1]


def test_invalid_dual_path_metrics_are_not_serialized(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    marker = "SYNTHETIC_PRIVATE_VALUE_SENTINEL"
    diagnostics.dual_path_result_prepared(SimpleNamespace(
        execution_path="agent", result_kind="answer", check_strength="semantic",
        termination_reason="answer_released", upgraded_from_simple=False,
        solver_turns_started=marker, model_requests_started=True,
        tool_calls_started=0, verification_turns_started=0, revision_count=0,
        charged_tokens=0, usage_estimated=False,
    ))
    encoded = sink.messages[0]
    record = json.loads(encoded)
    assert record["solver_turns_started"] is None
    assert record["model_requests_started"] is None
    assert set(record["invalid_fields"]) == {"solver_turns_started", "model_requests_started"}
    assert marker not in encoded


def test_request_event_limit_is_bounded(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    for _ in range(MAX_EVENTS_PER_REQUEST + 5):
        diagnostics.outlet_selected("legacy_structured")
    diagnostics.generation_end("finished")
    assert len(sink.messages) == MAX_EVENTS_PER_REQUEST
    assert decode(sink)[-1]["truncated"] is True


def test_dual_path_failure_projects_only_known_safe_attempt_facts(monkeypatch):
    from agent.dual_path.model_client import ModelCallRecord, ModelClientError
    from agent.dual_path.usage import TokenCharge

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(
        "10000000-0000-4000-8000-000000000001",
        "20000000-0000-4000-8000-000000000002",
    )
    diagnostics.record_dual_path_stage(SimpleNamespace(
        sequence=4, role="classifier", stage="classifying",
        status="failed", duration_ms=17, action=None,
    ))
    record = ModelCallRecord(
        role="classifier", model="private-model-name", mode="json",
        attempt_kind="technical_retry", outcome="truncated",
        finish_label="length",
        charge=TokenCharge(charged_tokens=123, source="conservative", anomalies=()),
        usage_diagnostics=(), duration_seconds=0.125,
        failure_code="model_output_truncated", config_version="private-version",
        prompt_version="private-prompt", schema_version="private-schema",
    )
    marker = "SYNTHETIC_PRIVATE_PROMPT_SENTINEL"
    original = ModelClientError(marker, code="model_output_invalid", records=(record,))
    diagnostics.dual_path_failure(original)

    events = decode(sink)
    assert [item["event"] for item in events] == ["dual_path_stage", "dual_path_failure"]
    failure = events[-1]
    assert failure["failure_kind"] == "model_client_error"
    assert failure["failure_code"] == "model_output_invalid"
    assert failure["last_observed_role"] == "classifier"
    assert failure["last_observed_stage"] == "classifying"
    assert failure["last_model_role"] == "classifier"
    assert failure["last_model_stage"] == "classifying"
    assert failure["last_model_status"] == "failed"
    assert failure["records_scope"] == "failed_operation"
    assert failure["attempt_records_available"] is True
    assert failure["attempt_records_count"] == 1
    assert failure["attempts"] == [{
        "role": "classifier", "attempt_kind": "technical_retry",
        "outcome": "truncated", "finish_label": "length",
        "failure_code": "model_output_truncated", "duration_ms": 125,
        "charged_tokens": 123, "charge_source": "conservative",
        "is_estimated": True,
    }]
    encoded = "".join(sink.messages)
    for secret in (marker, "private-model-name", "private-version", "private-prompt", "private-schema"):
        assert secret not in encoded


def test_dual_path_failure_unknown_code_and_records_are_not_fabricated(monkeypatch):
    from agent.dual_path.model_client import ModelClientError

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.dual_path_failure(ModelClientError(
        "SYNTHETIC_PRIVATE_SENTINEL", code="SYNTHETIC_PRIVATE_CODE", records=()
    ))
    event = decode(sink)[0]
    assert event["failure_code"] == "unclassified"
    assert event["attempt_records_available"] is True
    assert event["attempt_records_count"] == 0
    assert event["attempts"] == []
    assert "SYNTHETIC_PRIVATE" not in sink.messages[0]


def test_transport_generated_finish_labels_are_kept_by_diagnostic_projection(monkeypatch):
    from agent.dual_path.model_client import ModelCallRecord, ModelClientError
    from agent.dual_path.model_transport import _classify_response
    from agent.dual_path.model_config import frozen_capability
    from agent.dual_path.usage import TokenCharge

    capability = frozen_capability("deepseek-flash", "chat")
    assert capability is not None
    cases = [
        ("refusal", SimpleNamespace(choices=[SimpleNamespace(finish_reason="stop", message=SimpleNamespace(content="", refusal="no", tool_calls=None))], usage=None)),
        ("empty_content", SimpleNamespace(choices=[SimpleNamespace(finish_reason="stop", message=SimpleNamespace(content="", refusal=None, tool_calls=None))], usage=None)),
        ("shape_invalid", SimpleNamespace(choices=[], usage=None)),
    ]
    too_large = "x" * (1024 * 1024 + 1)
    cases.extend([
        ("content_too_large", SimpleNamespace(choices=[SimpleNamespace(finish_reason="stop", message=SimpleNamespace(content=too_large, refusal=None, tool_calls=None))], usage=None)),
        ("content_encoding_invalid", SimpleNamespace(choices=[SimpleNamespace(finish_reason="stop", message=SimpleNamespace(content="\ud800", refusal=None, tool_calls=None))], usage=None)),
    ])
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    observed = []
    for index, (expected, response) in enumerate(cases):
        outcome = _classify_response(response, capability=capability)
        assert outcome.finish_label == expected
        record = ModelCallRecord(
            role="classifier", model="private", mode="chat", attempt_kind="original",
            outcome=outcome.outcome, finish_label=outcome.finish_label,
            charge=TokenCharge(charged_tokens=0, source="provider_total", anomalies=()),
            usage_diagnostics=(), duration_seconds=0.0, failure_code="model_output_invalid",
        )
        diagnostics = AnswerDiagnostics(None, None)
        diagnostics.dual_path_failure(ModelClientError("safe", code="model_output_invalid", records=(record,)))
        observed.append(decode(sink)[-1]["attempts"][0]["finish_label"])
    assert observed == [label for label, _ in cases]


def test_failure_event_roundtrips_production_writer_container_and_host(tmp_path):
    from agent.dual_path.model_client import ModelClientError
    from services.answer_diagnostics import _SafeRotatingFileHandler

    root = Path(__file__).resolve().parents[2]
    request_id = "10000000-0000-4000-8000-000000000001"
    run_id = "20000000-0000-4000-8000-000000000002"
    log_path = tmp_path / "answer_diagnostic.jsonl"
    logger = logging.Logger("answer-diagnostic-roundtrip-test")
    handler = _SafeRotatingFileHandler(log_path, maxBytes=1024 * 1024, backupCount=1, encoding="utf-8")
    handler.setFormatter(logging.Formatter("%(message)s"))
    logger.addHandler(handler)
    diagnostics = AnswerDiagnostics(request_id, run_id)
    diagnostics._logger = logger
    diagnostics.record_dual_path_stage(SimpleNamespace(
        sequence=1, role="solver", stage="generating_candidate",
        status="failed", duration_ms=None, action=None,
    ))
    diagnostics.dual_path_failure(ModelClientError(
        "SYNTHETIC_PRIVATE_SENTINEL", code="model_output_truncated", records=()
    ))
    handler.flush()
    logger.removeHandler(handler)
    handler.close()
    log_path.chmod(0o666)

    spec = importlib.util.spec_from_file_location("inspect_run_roundtrip", root / "deploy" / "inspect_run.py")
    assert spec is not None and spec.loader is not None
    inspect_run = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(inspect_run)
    source = inspect_run._CONTAINER_READER.replace('Path("/app/logs")', f"Path({str(tmp_path)!r})")
    output = io.StringIO()
    with patch_sys_argv(["container-reader", "--run-id", run_id, "--request-id", request_id]), contextlib.redirect_stdout(output):
        exec(compile(source, "container-reader", "exec"), {})
    container_result = json.loads(output.getvalue())
    host_result = inspect_run._safe_result(container_result, run_id=run_id, request_id=request_id)
    assert host_result["scan_status"] == "complete_scan"
    assert [item["event"] for item in host_result["records"]] == ["dual_path_stage", "dual_path_failure"]
    failure = host_result["records"][-1]
    assert failure["failure_code"] == "model_output_truncated"
    assert failure["last_observed_role"] == "solver"
    assert failure["last_model_role"] == "solver"
    assert "SYNTHETIC_PRIVATE_SENTINEL" not in output.getvalue()


def test_failure_keeps_model_stage_separate_from_tool_and_solver_tool(monkeypatch):
    from agent.dual_path.model_client import ModelClientError

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    diagnostics = AnswerDiagnostics(None, None)
    steps = [
        SimpleNamespace(sequence=1, role="solver", stage="generating_candidate", status="succeeded", action=None, duration_ms=4),
        SimpleNamespace(sequence=2, role="solver", stage="calculating", status="succeeded", action="call_tool", duration_ms=2),
    ]
    for step in steps:
        diagnostics.record_dual_path_stage(step)
    diagnostics.dual_path_failure(ModelClientError("safe", code="model_output_invalid", records=()))
    failure = decode(sink)[-1]
    assert (failure["last_observed_role"], failure["last_observed_stage"], failure["last_observed_status"]) == ("solver", "calculating", "succeeded")
    assert (failure["last_model_role"], failure["last_model_stage"], failure["last_model_status"]) == ("solver", "generating_candidate", "succeeded")

    sink.messages.clear()
    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.record_dual_path_stage(SimpleNamespace(
        sequence=1, role="solver", stage="calculating", status="succeeded",
        action="call_tool", duration_ms=1,
    ))
    diagnostics.dual_path_failure(RuntimeError("preflight"))
    failure = decode(sink)[-1]
    assert failure["last_observed_role"] == "solver"
    assert failure["last_model_role"] is None
    assert failure["last_model_stage"] is None


def test_interleaved_failure_diagnostics_keep_per_request_model_stages(monkeypatch):
    from agent.dual_path.model_client import ModelClientError

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    first = AnswerDiagnostics("10000000-0000-4000-8000-000000000001", None, dual_path=True)
    second = AnswerDiagnostics("20000000-0000-4000-8000-000000000002", None, dual_path=True)
    first.record_dual_path_stage(SimpleNamespace(
        sequence=1, role="solver", stage="generating_candidate",
        status="succeeded", action=None, duration_ms=1,
    ))
    second.record_dual_path_stage(SimpleNamespace(
        sequence=1, role="checker", stage="checking",
        status="failed", action=None, duration_ms=2,
    ))
    first.dual_path_failure(ModelClientError("safe", code="model_output_invalid", records=()))
    second.dual_path_failure(ModelClientError("safe", code="model_output_invalid", records=()))
    failures = [event for event in decode(sink) if event["event"] == "dual_path_failure"]
    assert [(item["request_id"], item["last_model_role"], item["last_model_status"]) for item in failures] == [
        ("10000000-0000-4000-8000-000000000001", "solver", "succeeded"),
        ("20000000-0000-4000-8000-000000000002", "checker", "failed"),
    ]


def test_last_model_stage_accepts_only_the_role_stage_contract(monkeypatch):
    from agent.dual_path.model_client import ModelClientError

    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    cases = (
        ("classifier", "classifying", "classifier"),
        ("simple_generator", "generating_candidate", "simple_generator"),
        ("solver", "revising", "solver"),
        ("checker", "checking", "checker"),
        ("solver", "calculating", None),
    )
    for index, (role, stage, expected_role) in enumerate(cases, start=1):
        diagnostics = AnswerDiagnostics(None, None)
        diagnostics.record_dual_path_stage(SimpleNamespace(
            sequence=1, role=role, stage=stage, status="started",
            action=None, duration_ms=0,
        ))
        diagnostics.dual_path_failure(ModelClientError("safe", code="model_output_invalid", records=()))
        event = decode(sink)[-1]
        assert event["last_model_role"] == expected_role, index
        assert event["last_model_stage"] == (stage if expected_role else None), index

    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.record_dual_path_stage(SimpleNamespace(
        sequence=1, role="solver", stage="generating_candidate",
        status="succeeded", action="submit_candidate", duration_ms=0,
    ))
    diagnostics.dual_path_failure(ModelClientError("safe", code="model_output_invalid", records=()))
    assert decode(sink)[-1]["last_model_role"] == "solver"


@contextlib.contextmanager
def patch_sys_argv(argv):
    previous = sys.argv
    sys.argv = argv
    try:
        yield
    finally:
        sys.argv = previous


def test_interleaved_requests_keep_independent_sequence_and_identity(monkeypatch):
    sink = Sink()
    monkeypatch.setattr("services.answer_diagnostics._LOG", sink)
    first = AnswerDiagnostics("10000000-0000-4000-8000-000000000001", None)
    second = AnswerDiagnostics("20000000-0000-4000-8000-000000000002", None)
    first.outlet_selected("legacy_structured")
    second.outlet_selected("legacy_free_text", ("draft_unavailable",))
    first.generation_end("finished")
    second.generation_end("cancelled")

    records = decode(sink)
    assert [(record["request_id"], record["seq"]) for record in records] == [
        ("10000000-0000-4000-8000-000000000001", 1),
        ("20000000-0000-4000-8000-000000000002", 1),
        ("10000000-0000-4000-8000-000000000001", 2),
        ("20000000-0000-4000-8000-000000000002", 2),
    ]


def test_write_failure_does_not_escape(monkeypatch):
    class BrokenSink:
        def info(self, _message):
            raise OSError("sensitive path")

    messages = []
    monkeypatch.setattr("services.answer_diagnostics._LOG", BrokenSink())
    monkeypatch.setattr("services.answer_diagnostics.sys.stderr.write", messages.append)
    diagnostics = AnswerDiagnostics(None, None)
    diagnostics.outlet_selected("legacy_structured")
    diagnostics.generation_end("failed")
    assert messages == [
        "answer_diagnostic_write_failed\n",
        "answer_diagnostic_write_failed\n",
    ]


def test_diagnostic_file_rotation_is_bounded(tmp_path):
    from services.answer_diagnostics import _SafeRotatingFileHandler

    target = Path(tmp_path) / "answer_diagnostic.jsonl"
    handler = _SafeRotatingFileHandler(
        target, maxBytes=256, backupCount=7, encoding="utf-8"
    )
    try:
        for index in range(40):
            handler.emit(logging.LogRecord(
                "test", logging.INFO, __file__, 1, json.dumps({"seq": index, "pad": "x" * 80}), (), None
            ))
    finally:
        handler.close()
    files = list(Path(tmp_path).iterdir())
    for path in files:
        path.chmod(0o666)
    assert len(files) <= 8
    assert target.exists()
    assert all(path.stat().st_size <= 512 for path in files)

"""Bounded, redacted diagnostics for answer-outlet decisions.

This module deliberately has no workflow/runtime imports. Events are created
through closed methods rather than caller-provided dictionaries.
"""

from __future__ import annotations

import json
import logging
import math
import os
import sys
import time
from datetime import UTC, datetime
from logging.handlers import RotatingFileHandler
from pathlib import Path
from typing import Literal
from uuid import UUID

from core.diagnostic_display import render_json

SCHEMA_VERSION = 1
MAX_EVENT_BYTES = 8 * 1024
MAX_EVENTS_PER_REQUEST = 128
MAX_DIAGNOSTIC_FILE_BYTES = 10 * 1024 * 1024
DIAGNOSTIC_ARCHIVES = 7

Stage = Literal[
    "draft_generation",
    "deterministic_verification",
    "semantic_verification",
    "revision",
    "rendering",
]
Outcome = Literal["succeeded", "failed", "skipped", "not_run"]
Outlet = Literal["legacy_structured", "legacy_free_text"]
EndStatus = Literal["finished", "failed", "cancelled", "closed"]
_DECISIONS = {
    "approved",
    "revision_required",
    "rejected",
    "unavailable",
    "not_applicable",
}
_FALLBACK_REASONS = {
    "draft_unavailable",
    "deterministic_blocked",
    "semantic_not_approved",
    "semantic_unavailable",
    "revision_failed",
    "render_failed",
    "render_empty",
    "unclassified",
}
_CHECK_STRENGTHS = {"structure", "deterministic", "semantic"}
_DIAGNOSTIC_ROLES = {"classifier", "simple_generator", "solver", "checker", "system"}
_DIAGNOSTIC_STAGES = {
    "classifying", "retrieving", "observing_image", "calculating",
    "generating_candidate", "checking", "revising",
}
_DIAGNOSTIC_STATUSES = {"started", "succeeded", "failed", "skipped"}
_DIAGNOSTIC_ACTIONS = {
    "call_tool", "update_state", "submit_candidate",
    "request_clarification", "submit_verification",
}
_MODEL_STAGE_BY_ROLE = {
    "classifier": {"classifying"},
    "simple_generator": {"generating_candidate"},
    "solver": {"generating_candidate", "revising"},
    "checker": {"checking"},
}
_ATTEMPT_KINDS = {"original", "technical_retry", "format_repair"}
_ATTEMPT_OUTCOMES = {
    "completed", "truncated", "refused", "empty", "bad_shape",
    "unknown_finish_reason",
}
_FINISH_LABELS = {
    "stop", "length", "content_filter", "tool_calls_unsupported",
    "unknown_finish_reason", "refusal", "empty_content", "shape_invalid",
    "content_too_large", "content_encoding_invalid",
}
_CHARGE_SOURCES = {"provider_total", "provider_components", "conservative"}
_MAX_ATTEMPT_DURATION_MS = 600_000


def _optional_count(value: object) -> tuple[int | None, bool]:
    if value is None:
        return None, False
    if type(value) is int and value >= 0:
        return value, False
    return None, True


def _read_result_field(result: object, name: str) -> tuple[object, bool]:
    try:
        return getattr(result, name, None), False
    except Exception:
        return None, True


class _SafeRotatingFileHandler(RotatingFileHandler):
    """Restrictive file mode and fixed, non-recursive write-failure notice."""

    def _open(self):
        stream = super()._open()
        try:
            os.chmod(self.baseFilename, 0o600)
        except OSError:
            stream.close()
            raise
        return stream

    def handleError(self, record) -> None:  # noqa: N802 - stdlib hook name
        try:
            sys.stderr.write("answer_diagnostic_write_failed\n")
        except Exception:
            pass


class _SafeStreamHandler(logging.StreamHandler):
    def handleError(self, record) -> None:  # noqa: N802 - stdlib hook name
        try:
            sys.stderr.write("answer_diagnostic_write_failed\n")
        except Exception:
            pass


class _ReadableDiagnosticFormatter(logging.Formatter):
    def format(self, record: logging.LogRecord) -> str:
        # Only this handler's presentation changes. The file handler receives
        # the original JSON record, not this rendered string.
        return render_json(record.msg)


def _uuid_or_none(value: object) -> str | None:
    if isinstance(value, UUID):
        return str(value)
    if isinstance(value, str):
        try:
            return str(UUID(value))
        except (ValueError, AttributeError):
            return None
    return None


def _make_logger() -> logging.Logger:
    log = logging.getLogger("starway.answer_diagnostics")
    log.setLevel(logging.INFO)
    log.propagate = False
    if log.handlers:
        return log
    log_dir = Path(__file__).resolve().parents[1] / "logs"
    try:
        log_dir.mkdir(parents=True, exist_ok=True)
        handler = _SafeRotatingFileHandler(
            log_dir / "answer_diagnostic.jsonl",
            maxBytes=MAX_DIAGNOSTIC_FILE_BYTES,
            backupCount=DIAGNOSTIC_ARCHIVES,
            encoding="utf-8",
        )
        handler.setFormatter(logging.Formatter("%(message)s"))
        log.addHandler(handler)
    except OSError:
        # The per-event writer reports a fixed diagnostic; never expose paths.
        try:
            sys.stderr.write("answer_diagnostic_write_failed\n")
        except Exception:
            pass
    # stdout may carry NDJSON protocol output (cross-language probes / CLIs).
    # Diagnostics must never become protocol bytes.
    console = _SafeStreamHandler(sys.stderr)
    console.setFormatter(_ReadableDiagnosticFormatter())
    log.addHandler(console)
    return log


_LOG = _make_logger()


class AnswerDiagnostics:
    """One-request recorder containing only validated identities and facts."""

    __slots__ = (
        "request_id", "run_id", "_started", "_seq", "_ended",
        "_truncated", "_generation_started", "_logger", "_last_stage",
        "_last_model_stage",
        "_failure_recorded", "_dual_path",
    )

    def __init__(self, request_id: object, run_id: object, *, dual_path: bool = False) -> None:
        self.request_id = _uuid_or_none(request_id) or "invalid"
        self.run_id = _uuid_or_none(run_id)
        self._started = time.monotonic()
        self._seq = 0
        self._ended = False
        self._truncated = False
        self._generation_started = False
        self._logger = _LOG
        self._last_stage: tuple[str, str, str] | None = None
        self._last_model_stage: tuple[str, str, str] | None = None
        self._failure_recorded = False
        self._dual_path = dual_path is True

    @classmethod
    def for_runtime_request(cls, request: object) -> "AnswerDiagnostics":
        return cls(
            getattr(request, "request_id", None), getattr(request, "run_id", None),
            dual_path=getattr(request, "execution_selection", None) == "dual_path",
        )

    def _emit(self, event: str, **safe_fields: object) -> None:
        if self._seq >= MAX_EVENTS_PER_REQUEST:
            self._truncated = True
            return
        terminal = event in {"dual_path_failure", "generation_end"}
        reserved = 2 if self._dual_path else 1
        if self._seq >= MAX_EVENTS_PER_REQUEST - reserved and not terminal:
            self._truncated = True
            return
        self._seq += 1
        payload = {
            "schema_version": SCHEMA_VERSION,
            "timestamp": datetime.now(UTC).isoformat().replace("+00:00", "Z"),
            "request_id": self.request_id,
            "run_id": self.run_id,
            "seq": self._seq,
            "elapsed_ms": max(0, int((time.monotonic() - self._started) * 1000)),
            "event": event,
            **safe_fields,
        }
        try:
            line = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
            if len(line.encode("utf-8")) > MAX_EVENT_BYTES:
                self._truncated = True
                return
            self._logger.info(line)
        except Exception:
            try:
                sys.stderr.write("answer_diagnostic_write_failed\n")
            except Exception:
                pass

    def record_dual_path_stage(self, step: object) -> None:
        """Synchronously capture only a validated, registered protocol step."""
        try:
            sequence = getattr(step, "sequence", None)
            role = getattr(step, "role", None)
            stage = getattr(step, "stage", None)
            action = getattr(step, "action", None)
            status = getattr(step, "status", None)
            duration = getattr(step, "duration_ms", None)
            if (
                type(sequence) is not int or sequence < 1
                or type(role) is not str or role not in _DIAGNOSTIC_ROLES
                or type(stage) is not str or stage not in _DIAGNOSTIC_STAGES
                or (action is not None and (type(action) is not str or action not in _DIAGNOSTIC_ACTIONS))
                or type(status) is not str or status not in _DIAGNOSTIC_STATUSES
                or (duration is not None and (
                    type(duration) is not int or duration < 0
                    or duration > _MAX_ATTEMPT_DURATION_MS
                ))
            ):
                return
            self._last_stage = (role, stage, status)
            if action != "call_tool" and stage in _MODEL_STAGE_BY_ROLE.get(role, set()):
                self._last_model_stage = (role, stage, status)
            self._emit(
                "dual_path_stage", role=role, stage=stage, status=status,
                action=action, sequence=sequence, duration_ms=duration,
            )
        except Exception:
            # Diagnostics are observational and must not break registration.
            try:
                sys.stderr.write("answer_diagnostic_observer_failed\n")
            except Exception:
                pass

    @staticmethod
    def _known_model_client_failure(error: BaseException) -> tuple[bool, str]:
        try:
            from agent.dual_path.model_client import (
                MODEL_CLIENT_ERROR_CODES,
                ModelClientError,
            )
            if not isinstance(error, ModelClientError):
                return False, "unclassified"
            code = getattr(error, "code", None)
            if type(code) is str and code in MODEL_CLIENT_ERROR_CODES:
                return True, code
            return True, "unclassified"
        except Exception:
            return False, "unclassified"

    def record_calculation_failures(self, *, role: object, sequence: object,
                                    items: object, replayed: object) -> None:
        """Only closed scalar facts; no expressions, answers, or exception text."""
        from agent.calculation_contract import CALCULATION_FAILURE_MESSAGES
        operations = {"simplify", "differentiate", "integrate", "definite_integral", "limit", "solve"}
        if (type(role) is not str or role not in {"solver", "checker"}
            or type(sequence) is not int or sequence < 1 or type(replayed) is not bool
            or type(items) is not tuple or not 1 <= len(items) <= 16):
            return
        rows = []
        seen = set()
        for item in items:
            if type(item) is not tuple or len(item) != 3:
                return
            index, operation, reason = item
            if (type(index) is not int or not 1 <= index <= 16 or index in seen
                or type(operation) is not str or operation not in operations
                or type(reason) is not str or reason not in CALCULATION_FAILURE_MESSAGES):
                return
            seen.add(index)
            rows.append({"index": index, "operation": operation, "reason": reason})
        self._emit("calculation_failure", role=role, sequence=sequence,
                   replayed=replayed, items=rows)

    @classmethod
    def _safe_attempt(cls, record: object) -> dict[str, object]:
        from agent.dual_path.model_client import ModelCallRecord
        if not isinstance(record, ModelCallRecord):
            return {
                "role": None, "attempt_kind": None, "outcome": None,
                "finish_label": None, "failure_code": None,
                "duration_ms": None, "charged_tokens": None,
                "charge_source": None, "is_estimated": None,
                "invalid_fields": ["record"],
            }
        invalid: list[str] = []
        role = getattr(record, "role", None)
        if type(role) is not str or role not in {"classifier", "simple_generator", "solver", "checker"}:
            role = None; invalid.append("role")
        kind = getattr(record, "attempt_kind", None)
        if type(kind) is not str or kind not in _ATTEMPT_KINDS:
            kind = None; invalid.append("attempt_kind")
        outcome = getattr(record, "outcome", None)
        if outcome is not None and (type(outcome) is not str or outcome not in _ATTEMPT_OUTCOMES):
            outcome = None; invalid.append("outcome")
        finish = getattr(record, "finish_label", None)
        if finish is not None and (type(finish) is not str or finish not in _FINISH_LABELS):
            finish = None; invalid.append("finish_label")
        failure_code = getattr(record, "failure_code", None)
        if failure_code is not None:
            try:
                from agent.dual_path.model_client import MODEL_CLIENT_ERROR_CODES
                if type(failure_code) is not str or failure_code not in MODEL_CLIENT_ERROR_CODES:
                    failure_code = None; invalid.append("failure_code")
            except Exception:
                failure_code = None; invalid.append("failure_code")
        seconds = getattr(record, "duration_seconds", None)
        duration_ms = None
        if seconds is not None:
            if type(seconds) not in {int, float} or not math.isfinite(seconds) or seconds < 0 or seconds * 1000 > _MAX_ATTEMPT_DURATION_MS:
                invalid.append("duration_ms")
            else:
                duration_ms = int(seconds * 1000)
        charge = getattr(record, "charge", None)
        charged_tokens = charge_source = is_estimated = None
        if charge is not None:
            amount = getattr(charge, "charged_tokens", None)
            source = getattr(charge, "source", None)
            if type(amount) is int and amount >= 0 and type(source) is str and source in _CHARGE_SOURCES:
                charged_tokens = amount
                charge_source = source
                is_estimated = source == "conservative"
            else:
                invalid.append("charge")
        safe = {
            "role": role, "attempt_kind": kind, "outcome": outcome,
            "finish_label": finish, "failure_code": failure_code,
            "duration_ms": duration_ms, "charged_tokens": charged_tokens,
            "charge_source": charge_source, "is_estimated": is_estimated,
        }
        from agent.dual_path.model_client import STRUCTURED_VALIDATION_ERROR_MESSAGES
        validation = getattr(record, "validation_errors", ())
        if (type(validation) is not tuple or len(validation) > 8
            or any(type(code) is not str or code not in STRUCTURED_VALIDATION_ERROR_MESSAGES for code in validation)):
            invalid.append("validation_errors")
        elif validation:
            safe["validation_errors"] = list(validation)
        if invalid:
            safe["invalid_fields"] = invalid
        return safe

    def dual_path_failure(self, error: BaseException) -> None:
        """Write one bounded terminal failure fact, without affecting the error."""
        if self._failure_recorded:
            return
        self._failure_recorded = True
        is_model_error, code = self._known_model_client_failure(error)
        is_domain_error = False
        if not is_model_error:
            # Domain validation is not a model transport failure. Only typed,
            # fixed codes are observable; never serialize the exception text.
            try:
                from agent.dual_path.simple_workflow import SimpleWorkflowError
                domain_code = getattr(error, "code", None)
                if isinstance(error, SimpleWorkflowError) and type(domain_code) is str and domain_code in {
                    "evidence_reference_invalid", "upgrade_path_unavailable", "calculation_tool_failed",
                }:
                    is_domain_error, code = True, domain_code
            except Exception:
                pass
        available = False
        count: int | None = None
        attempts: list[dict[str, object]] = []
        attempts_truncated = False
        if is_model_error:
            try:
                records = getattr(error, "records", None)
                if type(records) is tuple:
                    available = True
                    count = len(records)
                    attempts_truncated = count > 3
                    attempts = [self._safe_attempt(item) for item in records[:3]]
            except Exception:
                available = False
                count = None
                attempts = []
        if attempts_truncated:
            self._truncated = True
        last = self._last_stage or (None, None, None)
        last_model = self._last_model_stage or (None, None, None)
        self._emit(
            "dual_path_failure",
            failure_kind=("model_client_error" if is_model_error else
                          "domain_error" if is_domain_error else "other_error"),
            failure_code=code,
            last_observed_role=last[0], last_observed_stage=last[1],
            last_observed_status=last[2], records_scope="failed_operation",
            last_model_role=last_model[0], last_model_stage=last_model[1],
            last_model_status=last_model[2],
            attempt_records_available=available, attempt_records_count=count,
            attempts=attempts, attempts_truncated=attempts_truncated,
            truncated=self._truncated,
        )

    def record_stage(
        self,
        stage: Stage,
        outcome: Outcome,
        *,
        attempt: int,
        decision: str | None = None,
        checks_total: int | None = None,
        checks_skipped: int | None = None,
        blocked: bool | None = None,
    ) -> None:
        invalid_enum_fields: list[str] = []
        if type(stage) is not str or stage not in {
            "draft_generation", "deterministic_verification",
            "semantic_verification", "revision", "rendering",
        }:
            invalid_enum_fields.append("stage")
        if type(outcome) is not str or outcome not in {"succeeded", "failed", "skipped", "not_run"}:
            invalid_enum_fields.append("outcome")
        if invalid_enum_fields:
            self._emit("input_rejected", invalid_fields=invalid_enum_fields)
            return
        if decision is not None and (type(decision) is not str or decision not in _DECISIONS):
            invalid_enum_fields.append("decision")
            decision = "unavailable"
        safe_attempt = attempt if type(attempt) is int and attempt >= 1 else 1
        invalid_fields: list[str] = list(invalid_enum_fields)
        if type(attempt) is not int or attempt < 1:
            invalid_fields.append("attempt")
        safe_total, bad_total = _optional_count(checks_total)
        safe_skipped, bad_skipped = _optional_count(checks_skipped)
        safe_blocked = blocked
        if blocked is not None and type(blocked) is not bool:
            safe_blocked = None
            invalid_fields.append("blocked")
        if bad_total:
            invalid_fields.append("checks_total")
        if bad_skipped:
            invalid_fields.append("checks_skipped")
        self._emit(
            "stage_result", stage=stage, outcome=outcome,
            attempt=safe_attempt, decision=decision,
            checks_total=safe_total, checks_skipped=safe_skipped,
            blocked=safe_blocked,
            invalid_fields=invalid_fields,
        )

    def outlet_selected(self, outlet: Outlet, fallback_reasons: tuple[str, ...] = ()) -> None:
        if type(outlet) is not str or outlet not in {"legacy_structured", "legacy_free_text"}:
            self._emit("input_rejected", invalid_fields=["outlet"])
            return
        if not isinstance(fallback_reasons, (tuple, list)) or len(fallback_reasons) > 8:
            fallback_reasons = ()
            invalid_reasons = True
        else:
            invalid_reasons = any(type(reason) is not str or reason not in _FALLBACK_REASONS for reason in fallback_reasons)
        reasons = tuple(reason for reason in fallback_reasons if type(reason) is str and reason in _FALLBACK_REASONS)
        self._generation_started = True
        self._emit("outlet_selected", outlet=outlet, fallback_reasons=list(reasons),
                   invalid_fields=["fallback_reasons"] if invalid_reasons else [])

    def generation_end(self, status: EndStatus) -> None:
        if (not self._generation_started or self._ended or type(status) is not str
                or status not in {"finished", "failed", "cancelled", "closed"}):
            return
        self._ended = True
        self._emit("generation_end", status=status, truncated=self._truncated)

    def dual_path_result_prepared(self, result: object) -> None:
        # `result` is the already-validated, frozen protocol projection. Only
        # its closed scalar vocabulary is copied; its body and sources never are.
        allowed = {
            "simple_workflow", "agent"
        }
        execution_path, bad_execution_path = _read_result_field(result, "execution_path")
        result_kind, bad_result_kind = _read_result_field(result, "result_kind")
        check_strength, bad_check_strength = _read_result_field(result, "check_strength")
        termination_reason, bad_termination = _read_result_field(result, "termination_reason")
        if (type(execution_path) is not str or execution_path not in allowed
                or type(result_kind) is not str or result_kind not in {"answer", "clarification"}):
            invalid = []
            if bad_execution_path or type(execution_path) is not str or execution_path not in allowed:
                invalid.append("execution_path")
            if bad_result_kind or type(result_kind) is not str or result_kind not in {"answer", "clarification"}:
                invalid.append("result_kind")
            self._emit("input_rejected", invalid_fields=invalid)
            return
        invalid_fields: list[str] = []
        if bad_check_strength:
            invalid_fields.append("check_strength")
        if check_strength is not None and (type(check_strength) is not str or check_strength not in _CHECK_STRENGTHS):
            if "check_strength" not in invalid_fields:
                invalid_fields.append("check_strength")
            check_strength = None
        if bad_termination or type(termination_reason) is not str or termination_reason not in {"answer_released", "clarification_released"}:
            invalid_fields.append("termination_reason")
            termination_reason = "unknown"
        count_fields = (
            "solver_turns_started", "model_requests_started", "tool_calls_started",
            "verification_turns_started", "revision_count", "charged_tokens",
        )
        safe_counts: dict[str, int | None] = {}
        for name in count_fields:
            value, read_failed = _read_result_field(result, name)
            safe_value, invalid = _optional_count(value)
            safe_counts[name] = safe_value
            if invalid or read_failed:
                invalid_fields.append(name)
        upgraded, upgraded_read_failed = _read_result_field(result, "upgraded_from_simple")
        if upgraded_read_failed or type(upgraded) is not bool:
            invalid_fields.append("upgraded_from_simple")
            upgraded = False
        estimated, estimated_read_failed = _read_result_field(result, "usage_estimated")
        if estimated_read_failed or (estimated is not None and type(estimated) is not bool):
            invalid_fields.append("usage_estimated")
            estimated = None
        self._emit(
            "dual_path_result_prepared",
            execution_path=execution_path,
            result_kind=result_kind,
            check_strength=check_strength,
            termination_reason=termination_reason,
            upgraded_from_simple=upgraded,
            **safe_counts,
            usage_estimated=estimated,
            invalid_fields=invalid_fields,
        )
